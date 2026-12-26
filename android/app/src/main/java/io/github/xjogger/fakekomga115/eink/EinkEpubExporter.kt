package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.reader.model.EpubExportHelper
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.net.URI
import java.util.Locale
import java.util.UUID
import java.util.concurrent.TimeUnit
import kotlin.coroutines.coroutineContext

internal data class EinkDownloadedEpub(
    val file: File,
    val displayName: String,
)

internal sealed interface EinkEpubDialogState {
    data object Idle : EinkEpubDialogState
    data class Downloading(
        val loadedBytes: Long,
        val totalBytes: Long,
        val statusText: String,
    ) : EinkEpubDialogState
    data class Done(val message: String) : EinkEpubDialogState
    data class Error(val message: String) : EinkEpubDialogState
}

internal object EinkEpubExporter {
    const val EPUB_MIME_TYPE = "application/epub+zip"
    // Placed under `shared_books/` so it satisfies the configured FileProvider `<cache-path name="shared_books" path="shared_books/" />`.
    private const val SHARED_EPUBS_SUBDIR = "shared_books/shared-epubs"
    private const val MAX_SHARED_EPUBS = 4
    private const val MAX_SHARED_AGE_MS = 6L * 60L * 60L * 1000L
    private const val MAX_EPUB_BYTES = 1024L * 1024L * 1024L

    private val downloadClient: OkHttpClient by lazy {
        ServerHttp.client().newBuilder()
            .readTimeout(90, TimeUnit.SECONDS)
            .callTimeout(10, TimeUnit.MINUTES)
            .build()
    }

    internal var downloadClientOverrideForTest: OkHttpClient? = null

    fun resolveBookDownloadUrl(origin: ServerOrigin, book: EinkBookItem): String {
        val raw = book.fileDownloadUrl.trim()
        if (raw.isNotEmpty()) {
            val resolved = try {
                URI(origin.url + "/").resolve(raw).toString()
            } catch (_: Exception) {
                ""
            }
            if (resolved.isNotEmpty() && origin.contains(resolved)) {
                return resolved
            }
        }
        return origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(book.id)
            .addPathSegment("file")
            .build()
            .toString()
    }

    suspend fun downloadEpub(
        context: Context,
        origin: ServerOrigin,
        book: EinkBookItem,
        deviceId: String,
        userId: String,
        onProgress: (loaded: Long, total: Long) -> Unit,
        httpClient: OkHttpClient = downloadClientOverrideForTest ?: downloadClient,
        isLocal: Boolean = false,
    ): EinkDownloadedEpub = withContext(Dispatchers.IO) {
        val url = resolveBookDownloadUrl(origin, book)
        if (!origin.contains(url)) {
            throw IOException(AppStrings.tr("EPUB 下载地址与当前服务器不一致"))
        }
        val dir = synchronized(this@EinkEpubExporter) {
            pruneSharedEpubs(context.cacheDir, maxFiles = MAX_SHARED_EPUBS - 1)
            File(context.cacheDir, SHARED_EPUBS_SUBDIR).also { target ->
                if (!target.exists() && !target.mkdirs()) {
                    throw IOException(AppStrings.tr("无法创建 EPUB 临时目录"))
                }
            }
        }

        val builder = Request.Builder()
            .url(url)
            .header("Accept", "$EPUB_MIME_TYPE, application/octet-stream")
            .header("X-FK115-UI", "1")
        val endpoint = EndpointSession(origin, isLocal)
        val cookie = ServerHttp.cookies(endpoint, url)
        if (cookie.isNotEmpty()) {
            builder.header("Cookie", cookie)
        }
        val cleanDevice = deviceId.trim()
        if (cleanDevice.isNotEmpty()) {
            builder.header(ServerHttp.DEVICE_ID_HEADER, cleanDevice)
        }
        val cleanUser = userId.trim()
        if (cleanUser.isNotEmpty()) {
            builder.header("X-FK115-User-Id", cleanUser)
        }

        val tempFile = File.createTempFile("eink-epub-", ".part", dir)
        var finalFile: File? = null
        val call = httpClient.newCall(builder.build())
        val cancelHandle = coroutineContext[Job]?.invokeOnCompletion { cause ->
            if (cause != null) call.cancel()
        }
        try {
            call.execute().use { response ->
                ServerHttp.acceptCookies(endpoint, url, response.headers.toMultimap())
                val status = response.code
                if (status == 401) {
                    throw EinkUnauthorizedException()
                }
                if (status == 409) {
                    val rawErr = response.body?.let { body ->
                        runCatching { ServerHttp.readText(body.byteStream(), 16 * 1024) }.getOrDefault("")
                    }.orEmpty()
                    if (isUserContextMismatch(rawErr)) {
                        throw EinkUnauthorizedException()
                    }
                    throw EinkHttpException(status, serverMessage = AppStrings.trf("下载 EPUB 失败（HTTP %d）", status))
                }
                if (status !in 200..299) {
                    throw EinkHttpException(status, serverMessage = AppStrings.trf("下载 EPUB 失败（HTTP %d）", status))
                }
                val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回 EPUB 内容"))
                val totalBytes = body.contentLength()
                if (totalBytes > MAX_EPUB_BYTES) {
                    throw IOException(AppStrings.tr("EPUB 文件体积超出限制"))
                }
                val disposition = response.header("Content-Disposition")
                var downloaded = 0L
                var lastReportNs = 0L
                val reportIntervalNs = TimeUnit.MILLISECONDS.toNanos(120L)

                body.byteStream().use { input ->
                    tempFile.outputStream().buffered().use { output ->
                        val buffer = ByteArray(32 * 1024)
                        while (true) {
                            coroutineContext.ensureActive()
                            val count = input.read(buffer)
                            if (count == -1) break
                            downloaded += count
                            if (downloaded > MAX_EPUB_BYTES) {
                                throw IOException(AppStrings.tr("EPUB 文件体积超出限制"))
                            }
                            output.write(buffer, 0, count)
                            val now = System.nanoTime()
                            if (now - lastReportNs >= reportIntervalNs) {
                                lastReportNs = now
                                onProgress(downloaded, totalBytes)
                            }
                        }
                    }
                }
                if (totalBytes >= 0L && downloaded != totalBytes) {
                    throw IOException(AppStrings.tr("EPUB 下载不完整"))
                }
                if (downloaded <= 0L) {
                    throw IOException(AppStrings.tr("下载的 EPUB 文件为空"))
                }
                onProgress(downloaded, totalBytes)

                val fallbackName = book.name.ifBlank { book.title.ifBlank { book.id } }
                val safeName = EpubExportHelper.resolveEpubFileName(disposition, fallbackName)
                val dest = File(dir, "${UUID.randomUUID()}-$safeName")
                finalFile = dest
                if (!tempFile.renameTo(dest)) {
                    tempFile.inputStream().use { input ->
                        dest.outputStream().use { output -> input.copyTo(output) }
                    }
                    tempFile.delete()
                }
                EinkDownloadedEpub(file = dest, displayName = safeName)
            }
        } catch (ce: CancellationException) {
            tempFile.delete()
            finalFile?.delete()
            throw ce
        } catch (error: Throwable) {
            tempFile.delete()
            finalFile?.delete()
            val tofu = TofuCertificateUntrustedException.findInCauseChain(error)
            if (tofu != null) throw tofu
            throw error
        } finally {
            cancelHandle?.dispose()
        }
    }

    private fun isUserContextMismatch(rawBody: String): Boolean {
        val trimmed = rawBody.trim()
        if (trimmed.isEmpty()) return false
        return try {
            val obj = JSONObject(trimmed)
            val code = obj.optString("code", "").ifBlank { obj.optString("error", "") }
            code.equals("USER_CONTEXT_MISMATCH", ignoreCase = true)
        } catch (_: Exception) {
            trimmed.contains("USER_CONTEXT_MISMATCH", ignoreCase = true)
        }
    }

    fun openInExternalReader(activity: Activity, downloaded: EinkDownloadedEpub): Pair<Boolean, String> {
        val uri = FileProvider.getUriForFile(
            activity,
            "${activity.packageName}.fileprovider",
            downloaded.file,
            downloaded.displayName,
        )
        val viewIntent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, EPUB_MIME_TYPE)
            clipData = ClipData.newUri(activity.contentResolver, downloaded.displayName, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        val pm = activity.packageManager
        val resolved = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            pm.queryIntentActivities(
                viewIntent,
                PackageManager.ResolveInfoFlags.of(PackageManager.MATCH_DEFAULT_ONLY.toLong()),
            )
        } else {
            @Suppress("DEPRECATION")
            pm.queryIntentActivities(viewIntent, PackageManager.MATCH_DEFAULT_ONLY)
        }
        var externalCount = 0
        for (info in resolved) {
            if (info.activityInfo?.packageName != activity.packageName) {
                externalCount++
            }
        }
        if (externalCount <= 0) {
            return false to AppStrings.tr("未找到可用的 EPUB 阅读器，请改用「导出到本机文件」")
        }
        val target = if (externalCount > 1) {
            Intent.createChooser(viewIntent, AppStrings.tr("选择 EPUB 阅读器打开"))
        } else {
            viewIntent
        }
        return try {
            activity.startActivity(target)
            true to AppStrings.trf("已调用阅读器打开：%s", downloaded.displayName)
        } catch (_: ActivityNotFoundException) {
            false to AppStrings.tr("无法打开外部 EPUB 阅读器，请改用「导出到本机文件」")
        } catch (_: SecurityException) {
            false to AppStrings.tr("系统拒绝授权外部阅读器读取，请改用「导出到本机文件」")
        }
    }

    fun createSafDocumentIntent(displayName: String): Intent =
        Intent(Intent.ACTION_CREATE_DOCUMENT).apply {
            addCategory(Intent.CATEGORY_OPENABLE)
            type = EPUB_MIME_TYPE
            putExtra(Intent.EXTRA_TITLE, displayName)
        }

    fun hasSafDocumentPicker(context: Context, displayName: String): Boolean =
        createSafDocumentIntent(displayName).resolveActivity(context.packageManager) != null

    suspend fun copyToContentUri(
        context: Context,
        sourceFile: File,
        targetUri: Uri,
    ) = withContext(Dispatchers.IO) {
        val output = context.contentResolver.openOutputStream(targetUri)
            ?: throw IOException(AppStrings.tr("无法打开目标文件进行写入"))
        output.use { outStream ->
            sourceFile.inputStream().use { input ->
                val buffer = ByteArray(32 * 1024)
                while (true) {
                    coroutineContext.ensureActive()
                    val count = input.read(buffer)
                    if (count == -1) break
                    outStream.write(buffer, 0, count)
                }
            }
        }
    }

    suspend fun exportToPublicDownloads(
        context: Context,
        downloaded: EinkDownloadedEpub,
    ): String = withContext(Dispatchers.IO) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val resolver = context.contentResolver
            val values = ContentValues().apply {
                put(MediaStore.Downloads.DISPLAY_NAME, downloaded.displayName)
                put(MediaStore.Downloads.MIME_TYPE, EPUB_MIME_TYPE)
                put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/MangaAlpha")
                put(MediaStore.Downloads.IS_PENDING, 1)
            }
            val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                ?: throw IOException(AppStrings.tr("无法在系统下载目录创建 EPUB 文件"))
            try {
                copyToContentUri(context, downloaded.file, uri)
                val published = ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }
                if (resolver.update(uri, published, null, null) != 1) {
                    throw IOException(AppStrings.tr("无法完成系统下载目录文件发布"))
                }
                AppStrings.trf("已导出到 Downloads/MangaAlpha/%s", downloaded.displayName)
            } catch (error: Throwable) {
                runCatching { resolver.delete(uri, null, null) }
                throw error
            }
        } else {
            @Suppress("DEPRECATION")
            val downloadsRoot = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS)
            val targetDir = File(downloadsRoot, "MangaAlpha")
            if (!targetDir.exists() && !targetDir.mkdirs()) {
                throw IOException(AppStrings.tr("无法创建下载目录 Downloads/MangaAlpha"))
            }
            val targetFile = uniqueTargetFile(targetDir, downloaded.displayName)
            try {
                downloaded.file.inputStream().use { input ->
                    targetFile.outputStream().buffered().use { output ->
                        val buffer = ByteArray(32 * 1024)
                        while (true) {
                            coroutineContext.ensureActive()
                            val count = input.read(buffer)
                            if (count == -1) break
                            output.write(buffer, 0, count)
                        }
                    }
                }
            } catch (error: Throwable) {
                targetFile.delete()
                throw error
            }
            runCatching {
                MediaScannerConnection.scanFile(
                    context.applicationContext ?: context,
                    arrayOf(targetFile.absolutePath),
                    arrayOf(EPUB_MIME_TYPE),
                    null,
                )
            }
            AppStrings.trf("已导出到 Downloads/MangaAlpha/%s", targetFile.name)
        }
    }

    @Synchronized
    private fun pruneSharedEpubs(cacheDir: File, maxFiles: Int) {
        val dir = File(cacheDir, SHARED_EPUBS_SUBDIR)
        val listed = dir.listFiles() ?: return
        val cutoff = System.currentTimeMillis() - MAX_SHARED_AGE_MS
        val remaining = ArrayList<File>(listed.size)
        for (file in listed) {
            if (!file.isFile) continue
            if (file.lastModified() < cutoff) {
                if (!file.delete()) remaining.add(file)
            } else {
                remaining.add(file)
            }
        }
        remaining.sortBy { it.lastModified() }
        var count = remaining.size
        for (file in remaining) {
            if (count <= maxFiles) break
            if (file.delete()) count--
        }
    }

    private fun uniqueTargetFile(directory: File, displayName: String): File {
        val initial = File(directory, displayName)
        if (!initial.exists()) return initial
        val lower = displayName.lowercase(Locale.ROOT)
        val suffix = if (lower.endsWith(".kepub.epub")) ".kepub.epub" else ".epub"
        val stem = displayName.dropLast(suffix.length)
        for (index in 1..999) {
            val candidate = File(directory, "$stem ($index)$suffix")
            if (!candidate.exists()) return candidate
        }
        return File(directory, "${UUID.randomUUID()}-$displayName")
    }
}

@Composable
internal fun EinkEpubActionDialog(
    book: EinkBookItem,
    state: EinkEpubDialogState,
    onDownloadAndOpen: () -> Unit,
    onDownloadAndExport: () -> Unit,
    onDismiss: () -> Unit,
) {
    EinkDialog(
        onDismissRequest = onDismiss,
        title = if (book.isDrmEpub) ctr("DRM EPUB 书籍") else ctr("文本 EPUB 书籍"),
    ) {
        val colors = MaterialTheme.colorScheme
        Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(
                text = book.title,
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )

            when (state) {
                EinkEpubDialogState.Idle -> {
                    Text(
                        text = if (book.isDrmEpub) {
                            ctr("该 EPUB 受 DRM 保护，无法直接作为漫画浏览。您可以下载后使用本机授权阅读器打开或导出到本机文件。")
                        } else {
                            ctr("该书籍为文本流式 EPUB，建议调用本机电纸书阅读器打开或导出到本机书架。")
                        },
                        style = MaterialTheme.typography.bodyMedium,
                        color = colors.onSurface,
                    )
                    EinkMonoButton(
                        label = ctr("下载并打开阅读器"),
                        onClick = onDownloadAndOpen,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("导出到本机文件"),
                        onClick = onDownloadAndExport,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("取消"),
                        onClick = onDismiss,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                is EinkEpubDialogState.Downloading -> {
                    Text(
                        text = ctr(state.statusText),
                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                        color = colors.onSurface,
                    )
                    val fraction = if (state.totalBytes > 0L) {
                        (state.loadedBytes.toFloat() / state.totalBytes.toFloat()).coerceIn(0f, 1f)
                    } else {
                        0f
                    }
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(14.dp)
                            .background(colors.surface)
                            .border(1.dp, colors.outline),
                    ) {
                        if (fraction > 0f) {
                            Box(
                                modifier = Modifier
                                    .fillMaxHeight()
                                    .fillMaxWidth(fraction)
                                    .background(colors.primary),
                            )
                        }
                    }
                    EinkMonoButton(
                        label = ctr("取消下载"),
                        onClick = onDismiss,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                is EinkEpubDialogState.Done -> {
                    Text(
                        text = state.message,
                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                        color = colors.onSurface,
                    )
                    EinkMonoButton(
                        label = ctr("完成"),
                        onClick = onDismiss,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                is EinkEpubDialogState.Error -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .border(2.dp, colors.outline)
                            .padding(10.dp),
                    ) {
                        Text(
                            text = state.message,
                            style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                            color = colors.onSurface,
                        )
                    }
                    EinkMonoButton(
                        label = ctr("导出到本机文件"),
                        onClick = onDownloadAndExport,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("关闭"),
                        onClick = onDismiss,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
        }
    }
}
