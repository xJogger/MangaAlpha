package io.github.xjogger.fakekomga115.reader.model

import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.ExportedPageImage
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException
import java.util.UUID

internal object PageActionsHelper {
    private const val MAX_SHARED_FILES = 8
    private const val SHARED_FILE_MAX_AGE_MS = 6 * 60 * 60 * 1000L

    suspend fun saveToGallery(context: Context, exported: ExportedPageImage, displayName: String): Uri =
        withContext(Dispatchers.IO) {
            val resolver = context.contentResolver
            val scopedStorage = Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q
            val values = ContentValues().apply {
                put(MediaStore.Images.Media.DISPLAY_NAME, fileName(displayName, exported.extension))
                put(MediaStore.Images.Media.MIME_TYPE, exported.mimeType)
                if (scopedStorage) {
                    put(MediaStore.Images.Media.RELATIVE_PATH, Environment.DIRECTORY_PICTURES + "/MangaAlpha")
                    put(MediaStore.Images.Media.IS_PENDING, 1)
                }
            }
            val uri = resolver.insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values)
                ?: throw IOException("无法创建相册图片")
            try {
                resolver.openOutputStream(uri)?.use { it.write(exported.bytes) }
                    ?: throw IOException("无法打开相册图片")
                ensureActive()
                if (scopedStorage) {
                    val published = ContentValues().apply { put(MediaStore.Images.Media.IS_PENDING, 0) }
                    if (resolver.update(uri, published, null, null) != 1) throw IOException("无法发布相册图片")
                }
                uri
            } catch (error: Throwable) {
                runCatching { resolver.delete(uri, null, null) }
                throw error
            }
        }

    suspend fun shareImage(context: Context, exported: ExportedPageImage, displayName: String): Intent {
        val uri = sharedUri(context, exported, displayName)
        return Intent.createChooser(Intent(Intent.ACTION_SEND).apply {
            type = exported.mimeType
            putExtra(Intent.EXTRA_STREAM, uri)
            clipData = ClipData.newUri(context.contentResolver, displayName, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }, AppStrings.tr("分享图片"))
    }

    suspend fun copyToClipboard(context: Context, exported: ExportedPageImage, displayName: String) {
        val uri = sharedUri(context, exported, displayName)
        withContext(Dispatchers.Main.immediate) {
            val clipboard = context.getSystemService(ClipboardManager::class.java)
                ?: throw IOException("无法访问剪贴板")
            clipboard.setPrimaryClip(ClipData.newUri(context.contentResolver, displayName, uri))
        }
    }

    suspend fun setAsBookCover(
        api: ReaderApi,
        store: ReaderPageStore,
        book: ReaderBook,
        page: ReaderPage,
        half: PageHalf,
        cropBorders: Boolean,
    ) {
        val exported = store.exportImage(book, page, half, cropBorders, forCover = true)
        api.uploadBookCover(book.id, exported.bytes, "cover.${exported.extension}", exported.mimeType)
    }

    @Synchronized
    fun pruneSharedPages(cacheDir: File) = pruneSharedPages(cacheDir, MAX_SHARED_FILES)

    private fun pruneSharedPages(cacheDir: File, maxFiles: Int) {
        val cutoff = System.currentTimeMillis() - SHARED_FILE_MAX_AGE_MS
        val files = File(cacheDir, "shared_pages").listFiles()?.filter { it.isFile } ?: return
        val remaining = files.sortedBy { it.lastModified() }.filterNot { file ->
            file.lastModified() < cutoff && file.delete()
        }
        var count = remaining.size
        for (file in remaining) {
            if (count <= maxFiles) break
            if (file.delete()) count--
        }
    }

    private suspend fun sharedUri(context: Context, exported: ExportedPageImage, displayName: String): Uri =
        withContext(Dispatchers.IO) {
            val name = fileName(displayName, exported.extension)
            synchronized(this@PageActionsHelper) {
                ensureActive()
                pruneSharedPages(context.cacheDir, maxFiles = MAX_SHARED_FILES - 1)
                val directory = File(context.cacheDir, "shared_pages")
                if (!directory.mkdirs() && !directory.isDirectory) {
                    throw IOException("无法创建图片缓存")
                }
                // A new URI keeps existing grants scoped to the specific image that was shared.
                val file = File(directory, "${UUID.randomUUID()}-$name")
                try {
                    file.writeBytes(exported.bytes)
                    ensureActive()
                    FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", file, name)
                } catch (error: Throwable) {
                    file.delete()
                    throw error
                }
            }
        }

    private fun fileName(displayName: String, extension: String): String {
        val name = displayName.trim().replace(Regex("[\\\\/:*?\"<>|\\p{Cntrl}]"), "_")
        val suffix = ".$extension"
        val stem = if (name.endsWith(suffix, ignoreCase = true)) name.dropLast(suffix.length) else name
        return stem.trim('.', ' ').take(60).ifBlank { "MangaAlpha" } + suffix
    }
}
