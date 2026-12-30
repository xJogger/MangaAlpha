package io.github.xjogger.fakekomga115.reader.model

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.withByteProgress
import io.github.xjogger.fakekomga115.shell.DownloadFileNameResolver
import io.github.xjogger.fakekomga115.shell.PublicDownloadStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException
import java.util.Locale
import java.util.UUID
import kotlin.coroutines.coroutineContext

internal data class DownloadedEpub(
    val file: File,
    val displayName: String,
)

internal object EpubExportHelper {
    const val EPUB_MIME_TYPE = "application/epub+zip"
    private const val SHARED_BOOKS_DIR = "shared_books"
    private const val MAX_SHARED_BOOKS = 4
    private const val SHARED_BOOK_MAX_AGE_MS = 6 * 60 * 60 * 1000L
    private const val MAX_DOWNLOAD_BYTES = 1024L * 1024L * 1024L

    suspend fun downloadToShareCache(
        context: Context,
        api: ReaderApi,
        downloadPath: String,
        fallbackName: String,
        onProgress: (Long, Long) -> Unit = { _, _ -> },
    ): DownloadedEpub = withContext(Dispatchers.IO) {
        val directory = synchronized(this@EpubExportHelper) {
            pruneSharedBooks(context.cacheDir, maxFiles = MAX_SHARED_BOOKS - 1)
            File(context.cacheDir, SHARED_BOOKS_DIR).also {
                if (!it.mkdirs() && !it.isDirectory) {
                    throw IOException("无法创建 EPUB 临时目录")
                }
            }
        }
        val temporary = File.createTempFile("epub-", ".part", directory)
        var finalFile: File? = null
        try {
            val disposition = api.downloadFile(downloadPath) { input, length, contentDisposition ->
                if (length > MAX_DOWNLOAD_BYTES) throw IOException("EPUB 文件体积超出支持范围")
                val progressStream = input.withByteProgress(length, onProgress)
                temporary.outputStream().buffered().use { output ->
                    val buffer = ByteArray(32 * 1024)
                    var total = 0L
                    while (true) {
                        val count = progressStream.read(buffer)
                        if (count == -1) break
                        total += count
                        if (total > MAX_DOWNLOAD_BYTES) throw IOException("EPUB 文件体积超出支持范围")
                        output.write(buffer, 0, count)
                    }
                    if (length >= 0 && total != length) throw IOException("EPUB 下载不完整")
                    if (total == 0L) throw IOException("下载的 EPUB 文件为空")
                }
                contentDisposition
            }
            coroutineContext.ensureActive()
            if (!api.session.current()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
            val safeName = resolveEpubFileName(disposition, fallbackName)
            val destination = File(directory, "${UUID.randomUUID()}-$safeName")
            finalFile = destination
            if (!temporary.renameTo(destination)) {
                temporary.inputStream().use { input ->
                    destination.outputStream().use { output -> input.copyTo(output) }
                }
                temporary.delete()
            }
            DownloadedEpub(destination, safeName)
        } catch (error: Throwable) {
            temporary.delete()
            finalFile?.delete()
            throw error
        }
    }

    fun createViewIntent(context: Context, downloaded: DownloadedEpub): Intent {
        val uri = FileProvider.getUriForFile(
            context,
            "${context.packageName}.fileprovider",
            downloaded.file,
            downloaded.displayName,
        )
        return Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, EPUB_MIME_TYPE)
            clipData = ClipData.newUri(context.contentResolver, downloaded.displayName, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
    }

    fun externalViewerCount(context: Context, viewIntent: Intent): Int {
        val pm = context.packageManager
        val resolved = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            pm.queryIntentActivities(
                viewIntent,
                PackageManager.ResolveInfoFlags.of(PackageManager.MATCH_DEFAULT_ONLY.toLong()),
            )
        } else {
            @Suppress("DEPRECATION")
            pm.queryIntentActivities(viewIntent, PackageManager.MATCH_DEFAULT_ONLY)
        }
        return resolved.count { it.activityInfo?.packageName != context.packageName }
    }

    fun launchExternalViewer(context: Context, downloaded: DownloadedEpub): Boolean {
        val viewIntent = createViewIntent(context, downloaded)
        val count = externalViewerCount(context, viewIntent)
        if (count <= 0) return false
        val target = if (count > 1) Intent.createChooser(viewIntent, AppStrings.tr("选择电子书阅读器打开")) else viewIntent
        if (context !is Activity) target.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        return try {
            context.startActivity(target)
            true
        } catch (_: ActivityNotFoundException) {
            false
        } catch (_: SecurityException) {
            false
        }
    }

    suspend fun saveToDownloads(context: Context, downloaded: DownloadedEpub): Uri? =
        PublicDownloadStore.saveFile(
            context = context,
            sourceFile = downloaded.file,
            displayName = downloaded.displayName,
            mimeType = EPUB_MIME_TYPE,
        ).contentUri

    @Synchronized
    fun pruneSharedBooks(cacheDir: File, maxFiles: Int = MAX_SHARED_BOOKS) {
        val cutoff = System.currentTimeMillis() - SHARED_BOOK_MAX_AGE_MS
        val files = File(cacheDir, SHARED_BOOKS_DIR).listFiles()?.filter { it.isFile } ?: return
        val remaining = files.sortedBy { it.lastModified() }.filterNot { file ->
            file.lastModified() < cutoff && file.delete()
        }
        var count = remaining.size
        for (file in remaining) {
            if (count <= maxFiles) break
            if (file.delete()) count--
        }
    }

    fun formatDownloadProgress(loaded: Long, total: Long): String = when {
        total > 0 -> {
            val percent = ((loaded.coerceAtLeast(0) * 100L) / total).coerceIn(0L, 100L)
            "正在下载 EPUB… $percent%"
        }
        loaded > 0 -> {
            val megabytes = loaded / (1024.0 * 1024.0)
            String.format(Locale.US, "正在下载 EPUB… %.1f MiB", megabytes.coerceAtLeast(0.1))
        }
        else -> "正在下载 EPUB…"
    }

    fun resolveEpubFileName(contentDisposition: String?, fallbackName: String): String =
        DownloadFileNameResolver.resolveEpubFileName(contentDisposition, fallbackName)

    fun parseContentDispositionFileName(header: String?): String? =
        DownloadFileNameResolver.parseContentDispositionFileName(header)
}
