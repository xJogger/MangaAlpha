package io.github.xjogger.fakekomga115.shell

import android.Manifest
import android.content.ContentResolver
import android.content.ContentValues
import android.content.Context
import android.content.pm.PackageManager
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.provider.OpenableColumns
import androidx.annotation.RequiresApi
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.i18n.AppStrings
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException
import java.util.UUID
import kotlin.coroutines.coroutineContext

/**
 * Immutable receipt returned once a file has been atomically committed to the public
 * `Download/MangaAlpha` directory.
 */
data class SavedDownload(
    val uri: Uri,
    val displayName: String,
    val mimeType: String,
    val bytesWritten: Long,
    val relativePath: String = PublicDownloadStore.PUBLIC_RELATIVE_PATH,
)

/**
 * Atomic public download persistence layer shared across `standard` and `eink` editions
 * (API 23+). Writes to `MediaStore.Downloads` with `IS_PENDING = 1 -> 0` on API 29+ and
 * to `Download/MangaAlpha` via hidden `.part` temp rename + `FileProvider` URI on API 23–28.
 */
object PublicDownloadStore {
    const val SUBDIR_NAME = "MangaAlpha"
    const val PUBLIC_RELATIVE_PATH = "Download/MangaAlpha"
    private const val COPY_BUFFER_BYTES = 32 * 1024
    private const val DEFAULT_MIME_TYPE = "application/octet-stream"

    private val legacyDirLock = Any()

    /**
     * Returns `true` on Android 6–9 (API 23–28) when `WRITE_EXTERNAL_STORAGE` has not yet
     * been granted. Always `false` on Android 10+ (API 29+) where scoped `MediaStore.Downloads`
     * writes require no runtime storage permission.
     */
    @JvmStatic
    fun requiresLegacyStoragePermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) return false
        return ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.WRITE_EXTERNAL_STORAGE,
        ) != PackageManager.PERMISSION_GRANTED
    }

    /**
     * Atomically copies [sourceFile] into the public `Download/MangaAlpha` directory.
     * Any failure or coroutine cancellation cleans up pending MediaStore entries or `.part` files.
     */
    suspend fun saveFile(
        context: Context,
        sourceFile: File,
        displayName: String,
        mimeType: String,
    ): SavedDownload = withContext(Dispatchers.IO) {
        if (!sourceFile.isFile) {
            throw IOException(AppStrings.tr("待保存的临时文件不存在"))
        }
        val safeMime = mimeType.substringBefore(';').trim().ifBlank { DEFAULT_MIME_TYPE }
        val safeName = sanitizeDisplayName(displayName, safeMime)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            saveViaMediaStore(context, sourceFile, safeName, safeMime)
        } else {
            saveViaLegacyExternalDownloads(context, sourceFile, safeName, safeMime)
        }
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private suspend fun saveViaMediaStore(
        context: Context,
        sourceFile: File,
        displayName: String,
        mimeType: String,
    ): SavedDownload {
        val resolver = context.contentResolver
        val relativePath = Environment.DIRECTORY_DOWNLOADS + "/" + SUBDIR_NAME
        val values = ContentValues().apply {
            put(MediaStore.Downloads.DISPLAY_NAME, displayName)
            put(MediaStore.Downloads.MIME_TYPE, mimeType)
            put(MediaStore.Downloads.RELATIVE_PATH, relativePath)
            put(MediaStore.Downloads.IS_PENDING, 1)
        }
        val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
            ?: throw IOException(AppStrings.tr("无法在系统下载目录创建文件"))
        try {
            val written = copyFileToContentUri(resolver, sourceFile, uri)
            coroutineContext.ensureActive()
            val published = ContentValues().apply {
                put(MediaStore.Downloads.IS_PENDING, 0)
            }
            if (resolver.update(uri, published, null, null) != 1) {
                throw IOException(AppStrings.tr("无法完成系统下载文件发布"))
            }
            val actualName = queryDisplayName(resolver, uri) ?: displayName
            return SavedDownload(
                uri = uri,
                displayName = actualName,
                mimeType = mimeType,
                bytesWritten = written,
                relativePath = PUBLIC_RELATIVE_PATH,
            )
        } catch (error: Throwable) {
            runCatching { resolver.delete(uri, null, null) }
            throw error
        }
    }

    private suspend fun saveViaLegacyExternalDownloads(
        context: Context,
        sourceFile: File,
        displayName: String,
        mimeType: String,
    ): SavedDownload {
        @Suppress("DEPRECATION")
        val downloadsRoot = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS)
        val targetDir = File(downloadsRoot, SUBDIR_NAME)
        if (!targetDir.exists() && !targetDir.mkdirs() && !targetDir.isDirectory) {
            throw IOException(AppStrings.tr("无法创建下载目录 Download/MangaAlpha"))
        }

        val partFile = File(targetDir, ".${UUID.randomUUID()}.part")
        var publishedFile: File? = null
        try {
            val written = copyFileToLocalFile(sourceFile, partFile)
            coroutineContext.ensureActive()

            val target = synchronized(legacyDirLock) {
                val dest = DownloadFileNameResolver.uniqueFile(targetDir, displayName)
                publishedFile = dest
                if (partFile.renameTo(dest)) {
                    dest
                } else {
                    null
                }
            }
            val finalFile = if (target != null) {
                target
            } else {
                val dest = requireNotNull(publishedFile)
                copyFileToLocalFile(partFile, dest)
                coroutineContext.ensureActive()
                partFile.delete()
                dest
            }

            runCatching {
                MediaScannerConnection.scanFile(
                    context.applicationContext ?: context,
                    arrayOf(finalFile.absolutePath),
                    arrayOf(mimeType),
                    null,
                )
            }

            val contentUri = resolveLegacyDownloadUri(context, finalFile)
            return SavedDownload(
                uri = contentUri,
                displayName = finalFile.name,
                mimeType = mimeType,
                bytesWritten = written,
                relativePath = PUBLIC_RELATIVE_PATH,
            )
        } catch (error: Throwable) {
            runCatching { partFile.delete() }
            runCatching { publishedFile?.delete() }
            throw error
        }
    }

    private suspend fun copyFileToContentUri(
        resolver: ContentResolver,
        sourceFile: File,
        targetUri: Uri,
    ): Long {
        val output = resolver.openOutputStream(targetUri)
            ?: throw IOException(AppStrings.tr("无法写入系统下载目录"))
        var total = 0L
        output.use { outStream ->
            sourceFile.inputStream().use { input ->
                val buffer = ByteArray(COPY_BUFFER_BYTES)
                while (true) {
                    coroutineContext.ensureActive()
                    val count = input.read(buffer)
                    if (count == -1) break
                    outStream.write(buffer, 0, count)
                    total += count
                }
                outStream.flush()
            }
        }
        return total
    }

    private suspend fun copyFileToLocalFile(sourceFile: File, targetFile: File): Long {
        var total = 0L
        sourceFile.inputStream().use { input ->
            targetFile.outputStream().buffered().use { output ->
                val buffer = ByteArray(COPY_BUFFER_BYTES)
                while (true) {
                    coroutineContext.ensureActive()
                    val count = input.read(buffer)
                    if (count == -1) break
                    output.write(buffer, 0, count)
                    total += count
                }
                output.flush()
            }
        }
        return total
    }

    private fun queryDisplayName(resolver: ContentResolver, uri: Uri): String? = runCatching {
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) {
                val index = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                if (index >= 0) cursor.getString(index)?.takeIf { it.isNotBlank() } else null
            } else {
                null
            }
        }
    }.getOrNull()

    private fun resolveLegacyDownloadUri(context: Context, target: File): Uri {
        if (!isInsideExternalStorageRoot(target)) {
            return Uri.fromFile(target)
        }
        val authority = "${context.packageName}.fileprovider"
        return try {
            FileProvider.getUriForFile(context, authority, target, target.name)
        } catch (_: IllegalArgumentException) {
            Uri.fromFile(target)
        } catch (_: NullPointerException) {
            Uri.fromFile(target)
        }
    }

    private fun isInsideExternalStorageRoot(target: File): Boolean = runCatching {
        @Suppress("DEPRECATION")
        val externalRoot = Environment.getExternalStorageDirectory() ?: return@runCatching false
        val rootCanonical = externalRoot.canonicalPath.trimEnd(File.separatorChar) + File.separator
        target.canonicalPath.startsWith(rootCanonical)
    }.getOrDefault(false)

    private fun sanitizeDisplayName(displayName: String, mimeType: String): String {
        val cleaned = displayName.replace('\\', '/').substringAfterLast('/').trim()
        if (cleaned.isNotEmpty() && cleaned != "." && cleaned != "..") {
            return cleaned
        }
        return DownloadFileNameResolver.resolveFileName(
            contentDisposition = null,
            fallbackName = null,
            urlPath = null,
            mimeType = mimeType,
        )
    }
}
