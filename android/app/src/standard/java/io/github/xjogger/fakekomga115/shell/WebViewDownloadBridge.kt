// INVARIANT(§6.4, §6.8)

package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.net.Uri
import android.util.Base64
import android.webkit.DownloadListener
import io.github.xjogger.fakekomga115.i18n.AppStrings
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import java.io.BufferedOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Standard-edition WebView download orchestrator backing `MainActivity$MangaAlphaAndroid`
 * and `WebView.setDownloadListener`.
 *
 * Security & threading contracts:
 * - Never calls `WebView.getUrl()` from `JavaBridge`; reads `@Volatile` [currentPageUrl] and
 *   [currentSession] snapshots updated by `MainActivity` on the main thread.
 * - Rejects cross-origin pages, cross-origin targets, and non-HTTP(S) schemes before I/O;
 *   reconciles `CookieManager` before every same-origin HTTP download.
 * - Cross-origin `DownloadListener` triggers delegate to `onExternalFallback` with zero cookies.
 * - Stages chunked Blobs in `cacheDir/downloads_staging/` (`.part` files, `<= 512 KiB`/chunk,
 *   `<= 64 MiB`/file, `<= 4` concurrent sessions) and deletes `.part` on abort, overflow, or [cleanup].
 */
class WebViewDownloadBridge @JvmOverloads constructor(
    context: Context,
    private val requestStoragePermission: () -> Unit,
    private val engine: AppDownloadEngine = AppDownloadEngine.shared,
    private val presenter: DownloadNotificationPresenter = DownloadNotificationPresenter(context),
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val requiresLegacyStoragePermission: (Context) -> Boolean =
        PublicDownloadStore::requiresLegacyStoragePermission,
    private val cookieReconciler: (String) -> Unit = PlatformCookieStore::reconcileWithCookieManager,
) {
    private val appContext: Context = context.applicationContext ?: context
    private val scope = CoroutineScope(SupervisorJob() + ioDispatcher)
    private val closed = AtomicBoolean(false)

    @Volatile private var currentPageUrl: String? = null
    @Volatile private var currentSession: EndpointSession? = null
    @Volatile private var currentDeviceId: String? = null

    private class BlobSession(
        val file: File,
        val output: BufferedOutputStream,
        val fileName: String?,
        val mimeType: String?,
        var totalBytes: Long = 0L,
        var closed: Boolean = false,
    )

    private sealed interface PendingDownload {
        data class Get(val session: EndpointSession, val resolvedUrl: String, val fallbackFilename: String?, val fallbackMimeType: String?, val deviceId: String?, val source: String) : PendingDownload
        data class Post(val session: EndpointSession, val resolvedUrl: String, val jsonBody: String, val fallbackFilename: String?, val deviceId: String?, val userId: String?) : PendingDownload
        data class CommitBlob(val stagedFile: File, val fallbackFilename: String?, val mimeType: String?) : PendingDownload
    }

    private val blobLock = Any()
    private val blobSessions = ConcurrentHashMap<String, BlobSession>()
    private val pendingLock = Any()
    private val pendingDownloads = ArrayList<PendingDownload>(4)
    private var permissionRequestInFlight = false

    fun updateSession(session: EndpointSession?, deviceId: String?) {
        currentSession = session
        currentDeviceId = cleanOptional(deviceId)
    }

    fun updateCurrentPageUrl(url: String?) {
        currentPageUrl = url
    }

    fun clearSession() {
        currentSession = null
        currentPageUrl = null
        abortAllBlobSessions()
    }

    fun downloadGet(pathOrUrl: String?, fallbackFilename: String?): Boolean {
        if (closed.get()) return false
        val session = validatedSessionForCurrentPage() ?: return false
        val resolvedUrl = resolveSameOriginUrl(session, pathOrUrl) ?: return false
        reconcileCookiesSafely(session.origin.url)
        return dispatchOrQueueForPermission(
            PendingDownload.Get(session, resolvedUrl, cleanOptional(fallbackFilename), null, currentDeviceId, "js_get"),
        )
    }

    fun downloadPost(path: String?, jsonBody: String?, fallbackFilename: String?, userId: String?): Boolean {
        if (closed.get()) return false
        val session = validatedSessionForCurrentPage() ?: return false
        val resolvedUrl = resolveSameOriginUrl(session, path) ?: return false
        val body = jsonBody?.takeIf { it.isNotEmpty() } ?: "{}"
        reconcileCookiesSafely(session.origin.url)
        return dispatchOrQueueForPermission(
            PendingDownload.Post(session, resolvedUrl, body, cleanOptional(fallbackFilename), currentDeviceId, cleanOptional(userId)),
        )
    }

    fun beginBlobDownload(filename: String?, mimeType: String?): String {
        if (closed.get() || validatedSessionForCurrentPage() == null) return ""
        synchronized(blobLock) {
            if (closed.get() || blobSessions.size >= MAX_ACTIVE_BLOB_SESSIONS) return ""
            val stagedFile = runCatching { engine.createStagingFile(appContext) }.getOrNull() ?: return ""
            val stream = try {
                BufferedOutputStream(FileOutputStream(stagedFile), BLOB_WRITE_BUFFER_BYTES)
            } catch (_: IOException) {
                runCatching { stagedFile.delete() }
                return ""
            }
            val token = UUID.randomUUID().toString()
            blobSessions[token] = BlobSession(stagedFile, stream, cleanOptional(filename), cleanOptional(mimeType))
            return token
        }
    }

    fun appendBlobChunk(token: String?, base64Chunk: String?): Boolean {
        if (closed.get() || token.isNullOrBlank() || base64Chunk == null) return false
        if (validatedSessionForCurrentPage() == null) return false
        val session = blobSessions[token] ?: return false
        if (base64Chunk.isEmpty()) return true
        if (base64Chunk.length > MAX_BASE64_CHUNK_CHARS) {
            abortBlobSession(token, "CHUNK_TOO_LARGE")
            return false
        }
        val decoded = decodeStrictBase64(base64Chunk)
        if (decoded == null) {
            abortBlobSession(token, "INVALID_BASE64")
            return false
        }
        if (decoded.size > MAX_BLOB_CHUNK_BYTES) {
            abortBlobSession(token, "CHUNK_TOO_LARGE")
            return false
        }
        return writeBlobChunk(token, session, decoded)
    }

    private fun writeBlobChunk(token: String, session: BlobSession, decoded: ByteArray): Boolean = synchronized(session) {
        if (session.closed || closed.get()) return@synchronized false
        if (session.totalBytes + decoded.size > MAX_BLOB_TOTAL_BYTES) {
            abortBlobSessionLocked(token, session, "BLOB_TOO_LARGE")
            return@synchronized false
        }
        try {
            session.output.write(decoded)
            session.totalBytes += decoded.size
            true
        } catch (_: IOException) {
            abortBlobSessionLocked(token, session, "WRITE_ERROR")
            false
        }
    }

    private fun decodeStrictBase64(raw: String): ByteArray? {
        var padCount = 0
        for (i in 0 until raw.length) {
            val ch = raw[i]
            if (ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n') continue
            if (ch == '=') {
                if (++padCount > 2) return null
                continue
            }
            if (padCount > 0) return null
            val ok = (ch in 'A'..'Z') || (ch in 'a'..'z') || (ch in '0'..'9') || ch == '+' || ch == '/'
            if (!ok) return null
        }
        return runCatching { Base64.decode(raw, Base64.DEFAULT) }.getOrNull()
    }

    fun finishBlobDownload(token: String?): Boolean {
        if (closed.get() || token.isNullOrBlank()) return false
        val validOrigin = validatedSessionForCurrentPage() != null
        val session = synchronized(blobLock) { blobSessions.remove(token) } ?: return false
        if (!validOrigin) {
            closeAndDeleteBlobSession(session)
            return false
        }
        if (!flushAndCloseBlobSession(session)) return false
        if (requiresLegacyStoragePermission(appContext)) {
            val queued = queuePendingForPermission(PendingDownload.CommitBlob(session.file, session.fileName, session.mimeType))
            if (!queued) runCatching { session.file.delete() }
            return queued
        }
        val downloadId = presenter.nextDownloadId()
        return try {
            val saved = runBlocking(ioDispatcher) {
                engine.commitStagedFile(appContext, session.file, session.fileName, session.mimeType, allowEmptyBody = true)
            }
            presenter.onCompleted(downloadId, saved)
            logSuccess("blob", saved)
            true
        } catch (error: Throwable) {
            runCatching { session.file.delete() }
            presenter.onFailed(downloadId, error)
            logFailure("blob", session.fileName, error)
            false
        }
    }

    fun abortBlobDownload(token: String?) {
        if (!token.isNullOrBlank()) abortBlobSession(token, null)
    }

    fun createDownloadListener(onExternalFallback: (String) -> Unit): DownloadListener =
        DownloadListener { url, _, contentDisposition, mimetype, _ ->
            if (closed.get() || url.isNullOrBlank()) return@DownloadListener
            val uri = runCatching { Uri.parse(url) }.getOrNull() ?: return@DownloadListener
            if (!ServerOrigin.isHttp(uri)) return@DownloadListener
            val session = currentSession
            if (session != null && session.origin.contains(url)) {
                reconcileCookiesSafely(session.origin.url)
                val name = DownloadFileNameResolver.parseContentDispositionFileName(contentDisposition)
                dispatchOrQueueForPermission(
                    PendingDownload.Get(session, url, cleanOptional(name), cleanOptional(mimetype), currentDeviceId, "listener"),
                )
            } else {
                onExternalFallback(url)
            }
        }

    fun onStoragePermissionResult(granted: Boolean) {
        val drained = synchronized(pendingLock) {
            permissionRequestInFlight = false
            ArrayList(pendingDownloads).also { pendingDownloads.clear() }
        }
        if (drained.isEmpty()) return
        if (!granted || closed.get()) {
            cleanupPendingBlobFiles(drained)
            if (!granted) presenter.showToast(AppStrings.tr("未授予存储写入权限，无法保存到 Download/MangaAlpha/"))
            return
        }
        for (item in drained) launchPending(item)
    }

    fun cleanup() {
        if (!closed.compareAndSet(false, true)) return
        currentSession = null
        currentPageUrl = null
        abortAllBlobSessions()
        val drained = synchronized(pendingLock) {
            permissionRequestInFlight = false
            ArrayList(pendingDownloads).also { pendingDownloads.clear() }
        }
        cleanupPendingBlobFiles(drained)
        presenter.cancelAllActive()
        scope.cancel()
    }

    private fun dispatchOrQueueForPermission(item: PendingDownload): Boolean {
        if (requiresLegacyStoragePermission(appContext)) return queuePendingForPermission(item)
        launchPending(item)
        return true
    }

    private fun queuePendingForPermission(item: PendingDownload): Boolean {
        val shouldRequest: Boolean
        synchronized(pendingLock) {
            if (closed.get() || pendingDownloads.size >= MAX_PENDING_PERMISSION_QUEUE) return false
            pendingDownloads.add(item)
            shouldRequest = !permissionRequestInFlight
            if (shouldRequest) permissionRequestInFlight = true
        }
        if (shouldRequest) {
            presenter.showToast(AppStrings.tr("请授予存储写入权限以保存到 Download/MangaAlpha/"))
            requestStoragePermission()
        }
        return true
    }

    private fun launchPending(item: PendingDownload) = when (item) {
        is PendingDownload.Get -> {
            val label = initialDisplayLabel(item.fallbackFilename, item.resolvedUrl, item.fallbackMimeType)
            launchTracked(item.source, label, announceStart = true) { id ->
                engine.downloadGet(
                    appContext, item.session, item.resolvedUrl, item.fallbackFilename, item.fallbackMimeType, item.deviceId,
                ) { loaded, total -> presenter.onProgress(id, label, loaded, total) }
            }
        }
        is PendingDownload.Post -> {
            val label = initialDisplayLabel(item.fallbackFilename, item.resolvedUrl, null)
            launchTracked("js_post", label, announceStart = true) { id ->
                engine.downloadPost(
                    appContext, item.session, item.resolvedUrl, item.jsonBody, item.fallbackFilename, null, item.deviceId, item.userId,
                ) { loaded, total -> presenter.onProgress(id, label, loaded, total) }
            }
        }
        is PendingDownload.CommitBlob -> {
            launchTracked("blob", item.fallbackFilename, announceStart = false, onFailureCleanup = {
                runCatching { item.stagedFile.delete() }
            }) {
                engine.commitStagedFile(appContext, item.stagedFile, item.fallbackFilename, item.mimeType, allowEmptyBody = true)
            }
        }
    }

    private fun launchTracked(
        action: String,
        label: String?,
        announceStart: Boolean,
        onFailureCleanup: (() -> Unit)? = null,
        execute: suspend (downloadId: Int) -> SavedDownload,
    ) {
        val downloadId = presenter.nextDownloadId()
        if (announceStart) presenter.onStart(downloadId, label)
        scope.launch {
            try {
                val saved = execute(downloadId)
                presenter.onCompleted(downloadId, saved)
                logSuccess(action, saved)
            } catch (ce: CancellationException) {
                onFailureCleanup?.invoke()
                presenter.onCancelled(downloadId, notifyUser = false)
                throw ce
            } catch (error: Throwable) {
                onFailureCleanup?.invoke()
                presenter.onFailed(downloadId, error)
                logFailure(action, label, error)
            }
        }
    }

    private fun flushAndCloseBlobSession(session: BlobSession): Boolean = synchronized(session) {
        if (session.closed) return@synchronized false
        session.closed = true
        try {
            session.output.flush()
            session.output.close()
            true
        } catch (_: IOException) {
            runCatching { session.output.close() }
            runCatching { session.file.delete() }
            false
        }
    }

    private fun validatedSessionForCurrentPage(): EndpointSession? {
        val session = currentSession ?: return null
        val pageUrl = currentPageUrl ?: return null
        return if (pageUrl.isNotBlank() && session.origin.contains(pageUrl)) session else null
    }

    private fun reconcileCookiesSafely(originUrl: String) {
        runCatching { cookieReconciler(originUrl) }
    }

    private fun abortBlobSession(token: String, reasonCode: String?) {
        val session = synchronized(blobLock) { blobSessions.remove(token) } ?: return
        closeAndDeleteBlobSession(session)
        if (reasonCode != null) logBlobAbort(session, reasonCode)
    }

    private fun abortBlobSessionLocked(token: String, session: BlobSession, reasonCode: String) {
        blobSessions.remove(token, session)
        session.closed = true
        runCatching { session.output.close() }
        runCatching { session.file.delete() }
        logBlobAbort(session, reasonCode)
    }

    private fun logBlobAbort(session: BlobSession, reasonCode: String) {
        DiagnosticsLog.append(appContext, "warn", "android_download", "blob_abort", reasonCode, "file=${safeLogName(session.fileName)} bytes=${session.totalBytes}")
    }

    private fun abortAllBlobSessions() {
        val sessions = synchronized(blobLock) {
            ArrayList(blobSessions.values).also { blobSessions.clear() }
        }
        for (session in sessions) closeAndDeleteBlobSession(session)
    }

    private fun closeAndDeleteBlobSession(session: BlobSession) {
        synchronized(session) {
            session.closed = true
            runCatching { session.output.close() }
            runCatching { session.file.delete() }
        }
    }

    private fun cleanupPendingBlobFiles(items: List<PendingDownload>) {
        for (item in items) {
            if (item is PendingDownload.CommitBlob) runCatching { item.stagedFile.delete() }
        }
    }

    private fun initialDisplayLabel(fallbackName: String?, resolvedUrl: String, mimeType: String?): String =
        DownloadFileNameResolver.resolveFileName(null, fallbackName, resolvedUrl.toHttpUrlOrNull()?.encodedPath, mimeType)

    private fun logSuccess(action: String, saved: SavedDownload) {
        DiagnosticsLog.append(
            appContext, "info", "android_download", action, "OK",
            "file=${safeLogName(saved.displayName)} bytes=${saved.bytesWritten} mime=${saved.mimeType}",
        )
    }

    private fun logFailure(action: String, fileName: String?, error: Throwable) {
        val code = if (error is DownloadHttpException) "HTTP_${error.statusCode}" else error.javaClass.simpleName
        DiagnosticsLog.append(
            appContext, "warn", "android_download", action, code,
            "file=${safeLogName(fileName)} err=${error.javaClass.simpleName}",
        )
    }

    private fun safeLogName(raw: String?): String =
        raw?.replace('\\', '/')?.substringAfterLast('/')?.trim().orEmpty().take(120).ifEmpty { "unknown" }

    private fun cleanOptional(raw: String?): String? = raw?.trim()?.takeIf { it.isNotEmpty() }

    companion object {
        const val REQUEST_CODE_STORAGE_PERMISSION = 13
        const val MAX_BLOB_CHUNK_BYTES = 512 * 1024
        const val MAX_BLOB_TOTAL_BYTES = 64L * 1024L * 1024L
        const val MAX_ACTIVE_BLOB_SESSIONS = 4
        private const val MAX_PENDING_PERMISSION_QUEUE = 8
        private const val BLOB_WRITE_BUFFER_BYTES = 32 * 1024
        private const val MAX_BASE64_CHUNK_CHARS = 800_000

        @JvmStatic
        internal fun resolveSameOriginUrl(session: EndpointSession, pathOrUrl: String?): String? {
            val raw = pathOrUrl?.trim().orEmpty()
            if (raw.isEmpty()) return null
            val originUrl = session.origin.url.toHttpUrlOrNull() ?: return null
            val resolved = originUrl.resolve(raw)?.toString() ?: return null
            return if (session.origin.contains(resolved)) resolved else null
        }
    }
}
