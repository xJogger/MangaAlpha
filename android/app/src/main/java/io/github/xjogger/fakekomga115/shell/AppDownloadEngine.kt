package io.github.xjogger.fakekomga115.shell

import android.content.Context
import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.i18n.AppStrings
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import okhttp3.CacheControl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.UUID
import java.util.concurrent.TimeUnit
import kotlin.coroutines.coroutineContext

/** Final commit target for a completed staged download file. */
interface DownloadDestination {
    suspend fun commit(
        context: Context,
        stagedFile: File,
        displayName: String,
        mimeType: String,
    ): SavedDownload
}

/** Default [DownloadDestination] saving into the system public `Download/MangaAlpha` folder. */
object PublicDownloadsDestination : DownloadDestination {
    override suspend fun commit(
        context: Context,
        stagedFile: File,
        displayName: String,
        mimeType: String,
    ): SavedDownload = PublicDownloadStore.saveFile(context, stagedFile, displayName, mimeType)
}

/** Fail-closed HTTP error thrown on non-2xx responses or unexpected HTML login pages. */
class DownloadHttpException(
    val statusCode: Int,
    message: String,
    val errorCode: String? = null,
) : IOException(message)

/**
 * Shared streaming download engine for `standard` and `eink` editions (API 23+).
 *
 * Enforces bounded concurrency (`Semaphore(2)`), same-origin URL & `<= 5` redirect hops
 * (rejecting cross-origin redirects with zero cookie leakage), `ServerHttp` TOFU & credential
 * isolation, atomic `cacheDir/downloads_staging/<uuid>.part` staging with orphan cleanup, and
 * `<= 10 Hz` progress throttling guaranteed to emit first and completion frames.
 */
class AppDownloadEngine @JvmOverloads constructor(
    httpClient: OkHttpClient? = null,
    private val destination: DownloadDestination = PublicDownloadsDestination,
    maxConcurrentDownloads: Int = MAX_CONCURRENT_DOWNLOADS,
    private val clockNanos: () -> Long = System::nanoTime,
    private val wallClockMs: () -> Long = System::currentTimeMillis,
    private val stagingMaxAgeMs: Long = DEFAULT_STAGING_MAX_AGE_MS,
) {
    private val client: OkHttpClient = resolveSafeClient(httpClient)
    private val semaphore = Semaphore(permits = maxConcurrentDownloads.coerceAtLeast(1))

    private data class RequestSpec(
        val session: EndpointSession,
        val method: String,
        val pathOrUrl: String,
        val jsonBody: String?,
        val fallbackFileName: String?,
        val fallbackMimeType: String?,
        val deviceId: String?,
        val userId: String?,
        val allowEmptyBody: Boolean,
        val allowHtmlResponse: Boolean,
        val maxBytes: Long,
        val onProgress: (loadedBytes: Long, totalBytes: Long) -> Unit,
    )

    suspend fun downloadGet(
        context: Context,
        session: EndpointSession,
        pathOrUrl: String,
        fallbackFileName: String? = null,
        fallbackMimeType: String? = null,
        deviceId: String? = null,
        userId: String? = null,
        allowEmptyBody: Boolean = false,
        allowHtmlResponse: Boolean = false,
        maxBytes: Long = Long.MAX_VALUE,
        onProgress: (loadedBytes: Long, totalBytes: Long) -> Unit = { _, _ -> },
    ): SavedDownload = executeDownload(
        context,
        RequestSpec(
            session, "GET", pathOrUrl, null, fallbackFileName, fallbackMimeType,
            deviceId, userId, allowEmptyBody, allowHtmlResponse, maxBytes, onProgress,
        ),
    )

    suspend fun downloadPost(
        context: Context,
        session: EndpointSession,
        pathOrUrl: String,
        jsonBody: String = "{}",
        fallbackFileName: String? = null,
        fallbackMimeType: String? = null,
        deviceId: String? = null,
        userId: String? = null,
        allowEmptyBody: Boolean = false,
        allowHtmlResponse: Boolean = false,
        maxBytes: Long = Long.MAX_VALUE,
        onProgress: (loadedBytes: Long, totalBytes: Long) -> Unit = { _, _ -> },
    ): SavedDownload = executeDownload(
        context,
        RequestSpec(
            session, "POST", pathOrUrl, jsonBody, fallbackFileName, fallbackMimeType,
            deviceId, userId, allowEmptyBody, allowHtmlResponse, maxBytes, onProgress,
        ),
    )

    suspend fun commitStagedFile(
        context: Context,
        stagedFile: File,
        fallbackFileName: String?,
        mimeType: String? = null,
        allowEmptyBody: Boolean = false,
        deleteStagedFile: Boolean = true,
    ): SavedDownload = withContext(Dispatchers.IO) {
        try {
            if (!stagedFile.isFile) throw IOException(AppStrings.tr("待保存的临时文件不存在"))
            if (!allowEmptyBody && stagedFile.length() <= 0L) throw IOException(AppStrings.tr("下载的文件为空"))
            val resolvedMime = normalizeMime(mimeType).ifEmpty { DEFAULT_MIME_TYPE }
            val displayName = DownloadFileNameResolver.resolveFileName(
                contentDisposition = null,
                fallbackName = fallbackFileName,
                urlPath = null,
                mimeType = resolvedMime,
            )
            destination.commit(context, stagedFile, displayName, resolvedMime)
        } finally {
            if (deleteStagedFile) runCatching { stagedFile.delete() }
        }
    }

    fun createStagingFile(context: Context): File {
        val dir = File(context.cacheDir, STAGING_DIR_NAME)
        if (!dir.exists() && !dir.mkdirs() && !dir.isDirectory) {
            throw IOException(AppStrings.tr("无法创建下载临时目录"))
        }
        pruneStaleStagingFiles(dir, wallClockMs())
        return File(dir, "${UUID.randomUUID()}.part")
    }

    fun pruneStaleStagingFiles(context: Context, nowMs: Long = wallClockMs()): Int =
        pruneStaleStagingFiles(File(context.cacheDir, STAGING_DIR_NAME), nowMs)

    private fun pruneStaleStagingFiles(dir: File, nowMs: Long): Int {
        if (!dir.isDirectory) return 0
        val files = dir.listFiles() ?: return 0
        var deleted = 0
        for (file in files) {
            if (file.isFile && file.name.endsWith(".part") && (nowMs - file.lastModified()) >= stagingMaxAgeMs) {
                if (runCatching { file.delete() }.getOrDefault(false)) deleted++
            }
        }
        return deleted
    }

    private suspend fun executeDownload(context: Context, spec: RequestSpec): SavedDownload =
        semaphore.withPermit {
            withContext(Dispatchers.IO) {
                val initialUrl = spec.session.resolveUrl(spec.pathOrUrl)
                if (!spec.session.origin.contains(initialUrl)) {
                    throw IOException(AppStrings.tr("下载地址与当前服务器不一致"))
                }
                val stagedFile = createStagingFile(context)
                try {
                    executeRedirectLoop(context, spec, initialUrl, stagedFile)
                } catch (ce: CancellationException) {
                    throw ce
                } catch (error: Throwable) {
                    if (!coroutineContext.isActive) {
                        throw CancellationException("Download cancelled").apply { initCause(error) }
                    }
                    TofuCertificateUntrustedException.findInCauseChain(error)?.let { throw it }
                    throw error
                } finally {
                    runCatching { stagedFile.delete() }
                }
            }
        }

    private suspend fun executeRedirectLoop(
        context: Context,
        spec: RequestSpec,
        initialUrl: String,
        stagedFile: File,
    ): SavedDownload {
        var currentUrl = initialUrl
        var method = spec.method
        var bodyPayload = spec.jsonBody

        for (hop in 0..MAX_REDIRECTS) {
            coroutineContext.ensureActive()
            val call = client.newCall(buildRequest(spec, currentUrl, method, bodyPayload))
            val cancelHandle = coroutineContext[Job]?.invokeOnCompletion { cause ->
                if (cause != null) call.cancel()
            }
            try {
                call.execute().use { response ->
                    ServerHttp.acceptCookies(spec.session, currentUrl, response.headers.toMultimap())
                    val status = response.code
                    if (!isRedirectStatus(status)) {
                        return handleFinalResponse(context, spec, response, currentUrl, stagedFile)
                    }
                    if (hop >= MAX_REDIRECTS) throw IOException(AppStrings.tr("下载重定向次数过多"))
                    val location = response.header("Location")?.trim().orEmpty()
                    val nextUrl = if (location.isNotEmpty()) currentUrl.toHttpUrl().resolve(location)?.toString() else null
                    if (nextUrl == null) throw DownloadHttpException(status, AppStrings.tr("重定向地址无效"))
                    if (!spec.session.origin.contains(nextUrl)) {
                        throw IOException(AppStrings.tr("已拦截跨源下载重定向"))
                    }
                    if (status == 303 || ((status == 301 || status == 302) && method == "POST")) {
                        method = "GET"
                        bodyPayload = null
                    }
                    currentUrl = nextUrl
                }
            } finally {
                cancelHandle?.dispose()
            }
        }
        throw IOException(AppStrings.tr("下载重定向次数过多"))
    }

    private suspend fun handleFinalResponse(
        context: Context,
        spec: RequestSpec,
        response: Response,
        finalUrl: String,
        stagedFile: File,
    ): SavedDownload {
        val status = response.code
        if (status !in 200..299) throw buildHttpError(status, response)
        val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回文件内容"))
        val disposition = response.header("Content-Disposition")
        val responseMime = normalizeMime(response.header("Content-Type"))
        if (isUnexpectedHtmlResponse(responseMime, disposition, spec.allowHtmlResponse)) {
            throw DownloadHttpException(status, AppStrings.tr("服务器返回了网页而非下载文件，请检查登录状态"))
        }

        val totalBytes = body.contentLength()
        if (totalBytes > spec.maxBytes) throw IOException(AppStrings.tr("下载文件体积超出限制"))

        streamResponseToFile(body.byteStream(), stagedFile, totalBytes, spec)

        val resolvedMime = responseMime
            .ifEmpty { normalizeMime(spec.fallbackMimeType) }
            .ifEmpty { DEFAULT_MIME_TYPE }
        val urlPath = runCatching { finalUrl.toHttpUrl().encodedPath }.getOrNull()
        val displayName = DownloadFileNameResolver.resolveFileName(
            contentDisposition = disposition,
            fallbackName = spec.fallbackFileName,
            urlPath = urlPath,
            mimeType = resolvedMime,
        )
        return destination.commit(context, stagedFile, displayName, resolvedMime)
    }

    private suspend fun streamResponseToFile(
        input: InputStream,
        stagedFile: File,
        totalBytes: Long,
        spec: RequestSpec,
    ): Long {
        var downloaded = 0L
        var lastReportNs = clockNanos()
        var lastReportedBytes = 0L
        spec.onProgress(0L, totalBytes)

        input.use { source ->
            stagedFile.outputStream().buffered().use { output ->
                val buffer = ByteArray(STREAM_BUFFER_BYTES)
                while (true) {
                    coroutineContext.ensureActive()
                    val count = source.read(buffer)
                    if (count == -1) break
                    downloaded += count
                    if (downloaded > spec.maxBytes) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                    output.write(buffer, 0, count)
                    val nowNs = clockNanos()
                    if (nowNs - lastReportNs >= PROGRESS_MIN_INTERVAL_NS) {
                        lastReportNs = nowNs
                        lastReportedBytes = downloaded
                        spec.onProgress(downloaded, totalBytes)
                    }
                }
                output.flush()
            }
        }
        coroutineContext.ensureActive()
        if (totalBytes >= 0L && downloaded != totalBytes) throw IOException(AppStrings.tr("下载的文件不完整"))
        if (!spec.allowEmptyBody && downloaded <= 0L) throw IOException(AppStrings.tr("下载的文件为空"))
        if (lastReportedBytes != downloaded) spec.onProgress(downloaded, totalBytes)
        return downloaded
    }

    private fun buildRequest(spec: RequestSpec, url: String, method: String, jsonBody: String?): Request {
        val builder = Request.Builder()
            .url(url)
            .cacheControl(CacheControl.FORCE_NETWORK)
            .header("X-FK115-UI", "1")
        val cookie = ServerHttp.cookies(spec.session, url)
        if (cookie.isNotEmpty()) builder.header("Cookie", cookie)
        spec.deviceId?.trim()?.takeIf { it.isNotEmpty() }?.let { builder.header(ServerHttp.DEVICE_ID_HEADER, it) }
        spec.userId?.trim()?.takeIf { it.isNotEmpty() }?.let { builder.header("X-FK115-User-Id", it) }
        if (method == "POST") {
            builder.header("Origin", spec.session.origin.url)
            builder.post((jsonBody ?: "{}").toByteArray(StandardCharsets.UTF_8).toRequestBody(JSON_MEDIA_TYPE))
        } else {
            builder.get()
        }
        return builder.build()
    }

    private fun buildHttpError(status: Int, response: Response): DownloadHttpException {
        val rawSnippet = response.body?.let { body ->
            runCatching { readBoundedUtf8(body.byteStream(), MAX_ERROR_BODY_BYTES) }.getOrDefault("")
        }.orEmpty().trim()
        var errorCode: String? = null
        var serverMessage: String? = null
        if (rawSnippet.startsWith("{")) {
            runCatching {
                val obj = JSONObject(rawSnippet)
                errorCode = obj.optString("code", "").trim().ifEmpty {
                    obj.optString("errorCode", "").trim().ifEmpty { null }
                }
                serverMessage = obj.optString("message", "").trim().ifEmpty {
                    obj.optString("error", "").trim().ifEmpty { null }
                }
            }
        }
        val fallback = defaultHttpErrorMessage(status)
        val message = when {
            !errorCode.isNullOrEmpty() -> AppErrorMessages.resolveForApi(
                AppStrings.currentLanguage(), errorCode, serverMessage, fallback,
            )
            !serverMessage.isNullOrEmpty() -> serverMessage!!
            else -> fallback
        }
        return DownloadHttpException(statusCode = status, message = message, errorCode = errorCode)
    }

    private fun defaultHttpErrorMessage(status: Int): String = when (status) {
        401 -> AppStrings.tr("未登录或会话已失效，请返回书架登录后重试")
        403 -> AppStrings.tr("当前账号没有操作权限。")
        404 -> AppStrings.tr("要下载的文件不存在")
        409 -> AppStrings.tr("登录账号已变更，请返回书架刷新后重试")
        else -> AppStrings.trf("下载失败（HTTP %d）", status)
    }

    private fun isUnexpectedHtmlResponse(normalizedMime: String, disposition: String?, allowHtml: Boolean): Boolean {
        if (allowHtml) return false
        if (normalizedMime != "text/html" && normalizedMime != "application/xhtml+xml") return false
        return disposition?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT) != "attachment"
    }

    private fun isRedirectStatus(status: Int): Boolean =
        status == 301 || status == 302 || status == 303 || status == 307 || status == 308

    private fun normalizeMime(raw: String?): String =
        raw?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT).orEmpty()

    private fun readBoundedUtf8(input: InputStream, maxBytes: Int): String = input.use { source ->
        val out = ByteArrayOutputStream(minOf(maxBytes, 4096))
        val buffer = ByteArray(4096)
        var remaining = maxBytes
        while (remaining > 0) {
            val read = source.read(buffer, 0, minOf(buffer.size, remaining))
            if (read == -1) break
            out.write(buffer, 0, read)
            remaining -= read
        }
        String(out.toByteArray(), StandardCharsets.UTF_8)
    }

    companion object {
        const val STAGING_DIR_NAME = "downloads_staging"
        const val MAX_CONCURRENT_DOWNLOADS = 2
        const val MAX_REDIRECTS = 5
        const val MAX_ERROR_BODY_BYTES = 16 * 1024
        const val PROGRESS_MIN_INTERVAL_MS = 100L
        const val PROGRESS_MIN_INTERVAL_NS = PROGRESS_MIN_INTERVAL_MS * 1_000_000L
        const val DEFAULT_STAGING_MAX_AGE_MS = 6L * 60L * 60L * 1000L

        private const val STREAM_BUFFER_BYTES = 32 * 1024
        private const val DEFAULT_MIME_TYPE = "application/octet-stream"
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()

        private val defaultClient: OkHttpClient by lazy {
            ServerHttp.client().newBuilder()
                .readTimeout(90, TimeUnit.SECONDS)
                .writeTimeout(60, TimeUnit.SECONDS)
                .callTimeout(0, TimeUnit.MILLISECONDS)
                .followRedirects(false)
                .followSslRedirects(false)
                .build()
        }

        @JvmStatic
        val shared: AppDownloadEngine by lazy { AppDownloadEngine() }

        @JvmStatic
        fun defaultHttpClient(): OkHttpClient = defaultClient

        private fun resolveSafeClient(httpClient: OkHttpClient?): OkHttpClient {
            if (httpClient == null) return defaultClient
            return if (httpClient.followRedirects || httpClient.followSslRedirects) {
                httpClient.newBuilder().followRedirects(false).followSslRedirects(false).build()
            } else {
                httpClient
            }
        }
    }
}
