package io.github.xjogger.fakekomga115.reader.model

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.withByteProgress
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.nio.charset.StandardCharsets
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

    suspend fun saveToDownloads(context: Context, downloaded: DownloadedEpub): Uri = withContext(Dispatchers.IO) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val resolver = context.contentResolver
            val values = ContentValues().apply {
                put(MediaStore.Downloads.DISPLAY_NAME, downloaded.displayName)
                put(MediaStore.Downloads.MIME_TYPE, EPUB_MIME_TYPE)
                put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/MangaAlpha")
                put(MediaStore.Downloads.IS_PENDING, 1)
            }
            val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                ?: throw IOException("无法在系统下载目录创建 EPUB 文件")
            try {
                resolver.openOutputStream(uri)?.use { output ->
                    downloaded.file.inputStream().use { input -> input.copyTo(output) }
                } ?: throw IOException("无法写入系统下载目录")
                ensureActive()
                val published = ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }
                if (resolver.update(uri, published, null, null) != 1) {
                    throw IOException("无法完成系统下载文件发布")
                }
                uri
            } catch (error: Throwable) {
                runCatching { resolver.delete(uri, null, null) }
                throw error
            }
        } else {
            @Suppress("DEPRECATION")
            val downloads = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS)
            val directory = File(downloads, "MangaAlpha")
            if (!directory.mkdirs() && !directory.isDirectory) {
                throw IOException("无法创建下载目录")
            }
            val target = uniqueFile(directory, downloaded.displayName)
            try {
                downloaded.file.inputStream().use { input ->
                    target.outputStream().use { output -> input.copyTo(output) }
                }
                ensureActive()
                Uri.fromFile(target)
            } catch (error: Throwable) {
                target.delete()
                throw error
            }
        }
    }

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

    fun resolveEpubFileName(contentDisposition: String?, fallbackName: String): String {
        val candidate = parseContentDispositionFileName(contentDisposition)?.takeIf { it.isNotBlank() }
            ?: fallbackName
        val base = candidate.replace('\\', '/').substringAfterLast('/').trim()
            .replace(Regex("[\\\\/:*?\"<>|\\p{Cntrl}]"), "_")
        val lower = base.lowercase(Locale.ROOT)
        val suffix = when {
            lower.endsWith(".kepub.epub") -> ".kepub.epub"
            lower.endsWith(".epub") -> ".epub"
            else -> ".epub"
        }
        val rawStem = when {
            lower.endsWith(".kepub.epub") -> base.dropLast(".kepub.epub".length)
            lower.endsWith(".epub") -> base.dropLast(".epub".length)
            else -> base
        }
        val stem = rawStem.trim('.', ' ').take(80).ifBlank { "MangaAlpha" }
        return stem + suffix
    }

    fun parseContentDispositionFileName(header: String?): String? {
        if (header.isNullOrBlank()) return null
        val params = header.split(';')
        var fallback: String? = null
        for (part in params.drop(1)) {
            val eq = part.indexOf('=')
            if (eq <= 0) continue
            val key = part.substring(0, eq).trim().lowercase(Locale.ROOT)
            val rawValue = part.substring(eq + 1).trim()
            if (key == "filename*") {
                val unquoted = rawValue.removeSurrounding("\"")
                val firstQuote = unquoted.indexOf('\'')
                val secondQuote = if (firstQuote >= 0) unquoted.indexOf('\'', firstQuote + 1) else -1
                if (secondQuote >= 0) {
                    val decoded = decodePercentUtf8(unquoted.substring(secondQuote + 1))
                    if (decoded.isNotBlank()) return decoded
                }
            } else if (key == "filename" && fallback == null) {
                val unquoted = rawValue.removeSurrounding("\"").trim()
                if (unquoted.isNotBlank()) fallback = unquoted
            }
        }
        return fallback
    }

    private fun decodePercentUtf8(encoded: String): String {
        val out = ByteArrayOutputStream(encoded.length)
        var i = 0
        while (i < encoded.length) {
            val ch = encoded[i]
            if (ch == '%' && i + 2 < encoded.length) {
                val hi = Character.digit(encoded[i + 1], 16)
                val lo = Character.digit(encoded[i + 2], 16)
                if (hi >= 0 && lo >= 0) {
                    out.write((hi shl 4) or lo)
                    i += 3
                    continue
                }
            }
            val bytes = ch.toString().toByteArray(StandardCharsets.UTF_8)
            out.write(bytes)
            i++
        }
        return String(out.toByteArray(), StandardCharsets.UTF_8)
    }

    private fun uniqueFile(directory: File, displayName: String): File {
        val candidate = File(directory, displayName)
        if (!candidate.exists()) return candidate
        val lower = displayName.lowercase(Locale.ROOT)
        val suffix = if (lower.endsWith(".kepub.epub")) ".kepub.epub" else ".epub"
        val stem = displayName.dropLast(suffix.length)
        for (index in 1..999) {
            val numbered = File(directory, "$stem ($index)$suffix")
            if (!numbered.exists()) return numbered
        }
        return File(directory, "${UUID.randomUUID()}-$displayName")
    }
}
