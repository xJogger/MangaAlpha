package io.github.xjogger.fakekomga115.reader.data

import android.graphics.Rect
import android.net.Uri
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResponseMeta
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ServerAuthCapabilities
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.sync.Mutex
import okhttp3.Call
import okhttp3.Callback
import okhttp3.Dispatcher
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.FilterInputStream
import java.io.IOException
import java.io.InputStream
import java.net.URI
import java.util.Locale
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

internal enum class EpubUnsupportedCode(val wireCode: String) {
    REFLOW("EPUB_REFLOW_UNSUPPORTED"),
    DRM("EPUB_DRM_UNSUPPORTED"),
    INVALID("INVALID_EPUB");

    companion object {
        fun fromCode(raw: String?): EpubUnsupportedCode? {
            val normalized = raw?.trim()?.uppercase(Locale.ROOT) ?: return null
            return entries.find { it.wireCode == normalized }
        }
    }
}

internal data class EpubUnsupportedInfo(
    val code: EpubUnsupportedCode,
    val serverMessage: String = "",
    val fileDownloadPath: String? = null,
    val fileDownloadUrl: String? = null,
)

internal class ReaderHttpError(
    val status: Int,
    val code: String,
    val serverMessage: String = "",
    val fileDownloadPath: String? = null,
    val fileDownloadUrl: String? = null,
) : IOException(serverMessage.ifBlank { code.ifBlank { "HTTP $status" } }) {
    val archiveLocked: Boolean
        get() = status == 423 || code in setOf(
            "ARCHIVE_LOCKED", "ARCHIVE_PASSWORD_REQUIRED", "ARCHIVE_PASSWORD_INVALID",
        )

    val epubUnsupported: EpubUnsupportedInfo?
        get() {
            if (status != 422) return null
            val epubCode = EpubUnsupportedCode.fromCode(code) ?: return null
            return EpubUnsupportedInfo(
                code = epubCode,
                serverMessage = serverMessage,
                fileDownloadPath = fileDownloadPath,
                fileDownloadUrl = fileDownloadUrl,
            )
        }
}

internal data class ProgressWriteAck(
    val stale: Boolean = false,
    val serverUpdatedAt: String? = null,
)

internal data class BookPageFavoriteItem(
    val id: String,
    val pageNumber: Int,
)

internal data class ReaderBook(
    val id: String,
    val seriesId: String,
    val title: String,
    val numberLabel: String,
    val resumePage: Int,
    val sizeBytes: Long = 0,
    val fileName: String = "",
    val epubLayout: String = "",
    val readingDirectionHint: ReadingMode? = null,
    val fileDownloadPath: String? = null,
    val remoteProgress: RemoteReadProgress? = null,
) {
    constructor(
        value: JSONObject,
        origin: ServerOrigin? = null,
        headerDirectionHint: ReadingMode? = null,
    ) : this(
        value.getString("id"),
        value.getString("seriesId"),
        value.optJSONObject("metadata")?.opt("title")?.let { it as? String }.orEmpty()
            .ifBlank { value.optString("name") },
        value.optJSONObject("metadata")?.opt("number")?.takeUnless { it == JSONObject.NULL }
            ?.toString().orEmpty().trim(),
        value.optJSONObject("readProgress")?.let {
            if (it.optBoolean("completed")) 1 else it.optInt("page", 1)
        } ?: 1,
        value.optLong("sizeBytes"),
        value.optString("name").trim(),
        value.optString("epubLayout").trim().lowercase(Locale.ROOT),
        parseReadingDirectionHint(value.optString("readingDirectionHint")) ?: headerDirectionHint,
        resolveBookDownloadPath(origin, value.optString("fileDownloadUrl")),
        parseRemoteReadProgress(value.optJSONObject("readProgress")),
    )
}

internal data class ReaderPagesResponse(
    val pages: List<ReaderPage>,
    val readingDirectionHint: ReadingMode? = null,
)

internal data class PageSize(val width: Int, val height: Int) {
    val wide: Boolean get() = width > height
    val ratio: Float get() = height.toFloat() / width
}

internal data class ReaderSeries(
    val data: JSONObject,
    val explicitDirectionSupported: Boolean,
    val readingDirectionLock: Boolean = data.optJSONObject("metadata")?.optBoolean("readingDirectionLock") == true,
)

internal data class LowBandwidthState(
    val policy: String = "off",
    val userPreference: Boolean? = null,
    val effective: Boolean = false,
)

internal class ReaderPage(val number: Int, val initialSize: PageSize?, val sizeBytes: Long = 0) {
    // Original aspect ratio, shared by spread planning and reading-mode detection.
    @Volatile var size = initialSize
    val splitRegions = mutableMapOf<Pair<PageHalf, Boolean>, Rect>() // Guarded by inspectLock.
    var cacheRevision = 0 // Guarded by the page store cache lock.
    val inspectLock = Mutex()
    val transfer = MutableStateFlow<PageTransfer?>(null)
}

internal class ReaderApi(
    val session: ReaderPreferences.Session,
    private val deviceId: String? = null,
    private val foregroundClient: OkHttpClient = client,
) {
    val origin: ServerOrigin = requireNotNull(session.origin)
    private val downloadClient: OkHttpClient by lazy {
        foregroundClient.newBuilder()
            .callTimeout(10, TimeUnit.MINUTES)
            .readTimeout(90, TimeUnit.SECONDS)
            .build()
    }
    @Volatile var userId: String? = null
        private set
    @Volatile var isAdmin: Boolean = false
        private set
    @Volatile var identified: Boolean = false
        private set

    fun seedUserId(knownUserId: String?) {
        val candidate = knownUserId?.trim().orEmpty()
        if (userId == null && candidate.isNotEmpty() && session.current()) {
            userId = candidate
        }
    }

    fun seedIdentity(knownUserId: String?, admin: Boolean, rolesKnown: Boolean) {
        val candidate = knownUserId?.trim().orEmpty()
        if (candidate.isEmpty() || !session.current()) return
        if (userId == null) userId = candidate
        if (rolesKnown && !identified && userId == candidate) {
            isAdmin = admin
            identified = true
        }
    }

    suspend fun identify() {
        val identity = getObject("/api/v1/users/me")
        val id = identity.getString("id")
        if (id.isBlank()) throw IOException("Missing user ID")
        val roles = identity.optJSONArray("roles")
        isAdmin = roles != null && (0 until roles.length()).any {
            val role = roles.optString(it)
            role.equals("ADMIN", ignoreCase = true) || role.equals("ROLE_ADMIN", ignoreCase = true)
        }
        userId = id
        identified = true
        ReaderPreferences.noteIdentity(session, id, isAdmin, roles != null)
    }

    suspend fun book(id: String): ReaderBook = request(bookPath(id)) { response ->
        val body = JSONObject(readText(response, MAX_JSON_BYTES))
        val headerHint = parseReadingDirectionHint(response.header(READING_DIRECTION_HEADER))
        ReaderBook(body, origin = origin, headerDirectionHint = headerHint)
    }

    suspend fun series(id: String): ReaderSeries = request("/api/v1/series/${Uri.encode(id)}") { response ->
        val body = JSONObject(readText(response, MAX_JSON_BYTES))
        val locked = body.optJSONObject("metadata")?.optBoolean("readingDirectionLock") == true
        ReaderSeries(
            data = body,
            explicitDirectionSupported = response.header("X-FK115-Reading-Direction-Explicit") == "1",
            readingDirectionLock = locked,
        )
    }

    suspend fun pages(id: String): ReaderPagesResponse = request(bookPath(id) + "/pages") { response ->
        val directionHint = parseReadingDirectionHint(response.header(READING_DIRECTION_HEADER))
        val payload = JSONArray(readText(response, MAX_JSON_BYTES))
        val items = List(payload.length()) { index ->
            val row = payload.getJSONObject(index)
            val number = row.getInt("number")
            if (number != index + 1) throw IOException("Invalid page order")
            val width = row.optInt("width")
            val height = row.optInt("height")
            ReaderPage(number, if (width > 0 && height > 0) PageSize(width, height) else null, row.optLong("sizeBytes"))
        }
        ReaderPagesResponse(items, directionHint)
    }

    suspend fun sibling(book: ReaderBook, next: Boolean): ReaderBook? {
        val path = bookPath(book.id) + if (next) "/next" else "/previous"
        return try {
            request(path) { response ->
                val body = JSONObject(readText(response, MAX_JSON_BYTES))
                val headerHint = parseReadingDirectionHint(response.header(READING_DIRECTION_HEADER))
                ReaderBook(body, origin = origin, headerDirectionHint = headerHint)
            }.takeIf { it.seriesId == book.seriesId && it.id != book.id }
        } catch (error: ReaderHttpError) {
            if (error.status == 404) null else throw error
        }
    }

    suspend fun unlock(id: String, password: String) {
        json("/admin/api/books/${Uri.encode(id)}/unlock", "POST", JSONObject().put("password", password))
    }

    suspend fun readProgress(id: String): RemoteReadProgress? = try {
        request(bookPath(id) + "/read-progress", background = true) { response ->
            if (response.code == 204) return@request null
            val raw = readText(response, 16 * 1024).trim()
            if (raw.isEmpty() || raw.equals("null", ignoreCase = true)) return@request null
            val payload = runCatching { JSONObject(raw) }.getOrNull() ?: return@request null
            parseRemoteReadProgress(payload)
        }
    } catch (error: ReaderHttpError) {
        if (error.status == 404) null else throw error
    }

    suspend fun progress(
        id: String,
        page: Int,
        total: Int,
        completed: Boolean = page >= total,
        progressOrder: String? = null,
        clientUpdatedAt: String? = null,
        baselineUpdatedAt: String? = null,
    ): ProgressWriteAck {
        val body = JSONObject().put("page", page).put("completed", completed)
        val headers = linkedMapOf<String, String>()
        if (progressOrder != null) headers[PROGRESS_ORDER_HEADER] = progressOrder
        if (!clientUpdatedAt.isNullOrBlank()) headers[PROGRESS_CLIENT_UPDATED_AT_HEADER] = clientUpdatedAt
        if (!baselineUpdatedAt.isNullOrBlank()) headers[PROGRESS_BASELINE_UPDATED_AT_HEADER] = baselineUpdatedAt
        return request(
            path = bookPath(id) + "/read-progress",
            method = "PATCH",
            body = body.toString().toRequestBody(jsonType),
            extraHeaders = headers,
        ) { response ->
            val stale = response.header(PROGRESS_STALE_HEADER)?.trim() == "1"
            val updatedAt = if (stale) null else response.header(PROGRESS_UPDATED_AT_HEADER)?.trim()?.takeIf { it.isNotEmpty() }
            ProgressWriteAck(stale = stale, serverUpdatedAt = updatedAt)
        }
    }

    private fun parseLowBandwidthState(payload: JSONObject?): LowBandwidthState? {
        val preferences = payload?.optJSONObject("preferences") ?: payload ?: return null
        val effective = preferences.opt("lowBandwidthEffective") as? Boolean ?: return null
        return LowBandwidthState(
            policy = preferences.optString("lowBandwidthPolicy", "off"),
            userPreference = preferences.opt("lowBandwidthMode") as? Boolean,
            effective = effective,
        )
    }

    suspend fun fetchLowBandwidthState(): LowBandwidthState? {
        val preferences = try {
            getObject(ACCOUNT).optJSONObject("preferences")
        } catch (error: ReaderHttpError) {
            if (error.status == 404) return null
            throw error
        }
        return parseLowBandwidthState(preferences)
    }

    /**
     * Queries `GET /admin/api/auth/status` for server capability discovery (Frozen Contract v1.2 §1).
     * Gracefully degrades to [ServerAuthCapabilities.UNSUPPORTED] on legacy servers lacking `capabilities`.
     */
    suspend fun fetchCapabilities(): ServerAuthCapabilities = try {
        ServerAuthCapabilities.fromAuthStatusJson(getObject(AUTH_STATUS))
    } catch (error: ReaderHttpError) {
        if (error.status == 404 || error.status == 401 || error.status == 403) {
            ServerAuthCapabilities.UNSUPPORTED
        } else {
            throw error
        }
    }

    suspend fun fetchEinkOffloadCapabilities(): EinkOffloadCapabilities? =
        fetchCapabilities().einkOffload

    suspend fun updateLowBandwidthMode(enabled: Boolean): LowBandwidthState? {
        val raw = json("$ACCOUNT/preferences", "PUT", JSONObject().put("lowBandwidthMode", enabled))
        val parsed = raw.takeIf { it.isNotBlank() }?.let { runCatching { JSONObject(it) }.getOrNull() }
        return parseLowBandwidthState(parsed) ?: fetchLowBandwidthState()
    }

    suspend fun settings(): JSONObject = getObject("$SETTINGS/list")

    suspend fun changeSettings(key: String, changes: JSONObject) {
        val update = JSONObject().put("allowUnauthenticated", false).put("changes", changes)
        json(SETTINGS, "PATCH", JSONObject().put(key, update))
    }

    suspend fun deleteSettings(keys: List<String>) {
        if (keys.isEmpty()) return
        val payload = JSONArray()
        for (key in keys) {
            if (key.isNotBlank()) payload.put(key)
        }
        if (payload.length() == 0) return
        request(
            path = SETTINGS,
            method = "DELETE",
            body = payload.toString().toRequestBody(jsonType),
        ) { }
    }

    suspend fun uploadBookCover(
        bookId: String,
        imageBytes: ByteArray,
        fileName: String = "cover.jpg",
        mimeType: String = "image/jpeg",
    ) {
        val body = MultipartBody.Builder().setType(MultipartBody.FORM)
            .addFormDataPart("file", fileName, imageBytes.toRequestBody(mimeType.toMediaType()))
            .build()
        request("/admin/api/books/${Uri.encode(bookId)}/cover", "POST", body) { }
    }

    suspend fun listBookPageFavorites(bookId: String): List<BookPageFavoriteItem> =
        request("${bookPath(bookId)}/page-favorites") { response ->
            if (response.code == 204) return@request emptyList()
            val raw = readText(response, MAX_JSON_BYTES).trim()
            if (raw.isEmpty()) return@request emptyList()
            val items = JSONObject(raw).optJSONArray("items") ?: return@request emptyList()
            buildList(items.length()) {
                for (index in 0 until items.length()) {
                    val row = items.optJSONObject(index) ?: continue
                    val pageNumber = row.optInt("pageNumber", -1)
                    if (pageNumber >= 1) {
                        add(BookPageFavoriteItem(id = row.optString("id").trim(), pageNumber = pageNumber))
                    }
                }
            }
        }

    suspend fun addBookPageFavorite(bookId: String, pageNumber: Int): BookPageFavoriteItem {
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        val payload = JSONObject().put("pageNumber", pageNumber)
        return request(
            path = "${bookPath(bookId)}/page-favorites",
            method = "POST",
            body = payload.toString().toRequestBody(jsonType),
        ) { response ->
            val raw = readText(response, MAX_JSON_BYTES).trim()
            val body = if (raw.isEmpty()) null else runCatching { JSONObject(raw) }.getOrNull()
            val resolvedPage = body?.optInt("pageNumber", pageNumber)?.takeIf { it >= 1 } ?: pageNumber
            BookPageFavoriteItem(
                id = body?.optString("id").orEmpty().trim(),
                pageNumber = resolvedPage,
            )
        }
    }

    suspend fun removeBookPageFavorite(bookId: String, pageNumber: Int) {
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        request(
            path = "${bookPath(bookId)}/page-favorites/$pageNumber",
            method = "DELETE",
        ) { }
    }

    suspend fun loadStatus(bookId: String, page: Int? = null): BookLoadStatus? = try {
        val path = bookPath(bookId) + "/load-status" + (page?.let { "?page=$it" } ?: "")
        request(path, loadStatus = true) { response ->
            BookLoadStatus(JSONObject(readText(response, 16 * 1024))).takeIf { it.bookId == bookId }
        }
    } catch (_: IOException) {
        null
    } catch (_: JSONException) {
        null
    }

    suspend fun <T> image(
        id: String, page: Int, background: Boolean, lowBw: Boolean,
        transfer: (InputStream, Long) -> T,
    ): T = requestImage(pageImagePath(id, page, lowBw), background, allowResampling = lowBw, transfer)

    /**
     * Fetches a page via `eink_offload_v1` (`eink=1`, skipping `low_bw` per Contract §3.1) and
     * exposes authoritative [EinkOffloadResponseMeta] parsed strictly from the actual HTTP headers.
     */
    suspend fun <T> einkOffloadImage(
        id: String,
        page: Int,
        background: Boolean,
        offloadRequest: EinkOffloadRequest,
        transfer: (InputStream, Long, EinkOffloadResponseMeta) -> T,
    ): T = request(
        path = einkOffloadPageImagePath(id, page, offloadRequest),
        accept = PAGE_ACCEPT,
        background = background,
    ) { response ->
        val meta = EinkOffloadResponseMeta.fromHeaders { name -> response.header(name) }
        val body = response.body ?: throw IOException("Missing page body")
        transfer(body.byteStream(), body.contentLength(), meta)
    }

    suspend fun <T> originalImage(
        id: String, page: Int, transfer: (InputStream, Long) -> T,
    ): T = withOriginalPagePath(id, page) { path ->
        requestImage(path, background = false, allowResampling = false, transfer)
    }

    suspend fun <T> downloadFile(
        rawPathOrUrl: String,
        accept: String = EPUB_ACCEPT,
        transfer: (InputStream, Long, String?) -> T,
    ): T {
        val path = resolveSameOriginPath(origin, rawPathOrUrl)
            ?: throw ReaderHttpError(400, "INVALID_DOWNLOAD_URL")
        return request(path, accept = accept, fileDownload = true) { response ->
            val body = response.body ?: throw IOException("Missing file body")
            transfer(body.byteStream(), body.contentLength(), response.header("Content-Disposition"))
        }
    }

    private suspend fun <T> requestImage(
        path: String, background: Boolean, allowResampling: Boolean, transfer: (InputStream, Long) -> T,
    ): T = request(path, accept = PAGE_ACCEPT, background = background) { response ->
        if (!allowResampling && response.header("X-FK115-Low-Bandwidth") == "1") {
            throw IOException("Expected original page")
        }
        val body = response.body ?: throw IOException("Missing page body")
        transfer(body.byteStream(), body.contentLength())
    }

    private suspend fun getObject(path: String) = JSONObject(json(path))

    private suspend fun json(
        path: String,
        method: String = "GET",
        body: JSONObject? = null,
        extraHeaders: Map<String, String> = emptyMap(),
    ): String =
        request(path, method, body?.toString()?.toRequestBody(jsonType), extraHeaders = extraHeaders) { response ->
            if (response.code == 204) "" else readText(response, MAX_JSON_BYTES)
        }

    private suspend fun <T> request(
        path: String,
        method: String = "GET",
        body: RequestBody? = null,
        accept: String = "application/json",
        background: Boolean = false,
        loadStatus: Boolean = false,
        fileDownload: Boolean = false,
        extraHeaders: Map<String, String> = emptyMap(),
        consume: (Response) -> T,
    ): T {
        val address = origin.url + path
        if (!origin.contains(address) || !session.current()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
        val cookie = session.cookie(path)
        if (cookie.isEmpty() || !session.current()) throw ReaderHttpError(401, "UNAUTHORIZED")
        val request = Request.Builder().url(address)
            .header("Accept", accept)
            .header("Cookie", cookie)
            .header("X-FK115-UI", "1")
        deviceId?.let { request.header(ServerHttp.DEVICE_ID_HEADER, it) }
        for ((name, value) in extraHeaders) {
            request.header(name, value)
        }
        val isWriteMethod = body != null || method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE"
        if (isWriteMethod) {
            request.header("Origin", origin.url)
                .header("X-FK115-User-Id", requireNotNull(userId))
        } else {
            userId?.let { request.header("X-FK115-User-Id", it) }
        }
        val transport = when {
            loadStatus -> loadStatusClient
            fileDownload -> downloadClient
            background -> backgroundClient
            else -> foregroundClient
        }
        val call = transport.newCall(request.method(method, body).build())
        if (method == "PATCH") call.timeout().timeout(6, TimeUnit.SECONDS)
        return suspendCancellableCoroutine { waiting ->
            waiting.invokeOnCancellation { call.cancel() }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    waiting.resumeWithException(e)
                }

                override fun onResponse(call: Call, response: Response) {
                    val result = runCatching {
                        response.use {
                            if (!it.isSuccessful) {
                                val parsed = runCatching {
                                    JSONObject(readText(it, 16 * 1024))
                                }.getOrNull()
                                val code = parsed?.let { payload ->
                                    payload.optString("code").trim().ifEmpty { payload.optString("error").trim() }
                                }.orEmpty()
                                val serverMessage = parsed?.optString("message").orEmpty().trim()
                                val rawDownload = parsed?.optString("fileDownloadUrl").orEmpty().trim()
                                val downloadPath = resolveSameOriginPath(origin, rawDownload)
                                val downloadUrl = downloadPath?.let { safePath -> origin.url + safePath }
                                throw ReaderHttpError(
                                    status = it.code,
                                    code = code,
                                    serverMessage = serverMessage,
                                    fileDownloadPath = downloadPath,
                                    fileDownloadUrl = downloadUrl,
                                )
                            }
                            if (!session.current()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
                            val value = consume(it)
                            if (!session.current()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
                            value
                        }
                    }
                    waiting.resumeWith(result)
                }
            })
        }
    }

    private fun readText(response: Response, limit: Int): String {
        val body = response.body ?: throw IOException("Missing response body")
        return ServerHttp.readText(body.byteStream(), limit)
    }

    companion object {
        const val GLOBAL = "android.reader.global"
        fun globalKey(einkMode: Boolean) = if (einkMode) "android.reader.eink.global" else GLOBAL
        fun seriesKey(id: String, einkMode: Boolean) =
            if (einkMode) "android.reader.eink.series.$id" else "android.reader.series.$id"
        const val READING_DIRECTION_HEADER = "X-FK115-Reading-Direction"
        const val PROGRESS_ORDER_HEADER = "X-FK115-Progress-Order"
        const val PROGRESS_CLIENT_UPDATED_AT_HEADER = "X-FK115-Progress-Client-Updated-At"
        const val PROGRESS_BASELINE_UPDATED_AT_HEADER = "X-FK115-Progress-Baseline-Updated-At"
        const val PROGRESS_UPDATED_AT_HEADER = "X-FK115-Progress-Updated-At"
        const val PROGRESS_STALE_HEADER = "X-FK115-Progress-Stale"
        private const val PAGE_ACCEPT = "image/*, application/octet-stream"
        private const val EPUB_ACCEPT = "application/epub+zip, application/octet-stream"
        private const val ACCOUNT = "/admin/api/me"
        private const val AUTH_STATUS = "/admin/api/auth/status"
        private const val SETTINGS = "/api/v1/client-settings/user"
        private const val MAX_JSON_BYTES = 8 * 1024 * 1024
        private val jsonType = "application/json; charset=utf-8".toMediaType()
        private val client = ServerHttp.client().newBuilder()
            .addNetworkInterceptor { chain ->
                val request = chain.request()
                val response = chain.proceed(request)
                // OkHttp follows a 503 with Retry-After: 0 automatically.
                if (response.code == 503 && (request.method == "PATCH" || request.header("Accept") == PAGE_ACCEPT)) {
                    response.newBuilder().removeHeader("Retry-After").build()
                } else {
                    response
                }
            }
            .followRedirects(false)
            .followSslRedirects(false)
            .connectTimeout(12, TimeUnit.SECONDS)
            .readTimeout(90, TimeUnit.SECONDS)
            .callTimeout(120, TimeUnit.SECONDS)
            .build()
        private val backgroundClient = client.newBuilder().dispatcher(Dispatcher()).build()
        private val loadStatusClient = client.newBuilder().dispatcher(Dispatcher())
            .callTimeout(5, TimeUnit.SECONDS).build()
    }
}

private fun bookPath(id: String) = "/api/v1/books/${Uri.encode(id)}"

internal fun parseReadingDirectionHint(raw: String?): ReadingMode? =
    when (raw?.trim()?.lowercase(Locale.ROOT)) {
        "rtl", "right_to_left" -> ReadingMode.RIGHT_TO_LEFT
        "ltr", "left_to_right" -> ReadingMode.LEFT_TO_RIGHT
        else -> null
    }

internal fun resolveSameOriginPath(origin: ServerOrigin, raw: String?): String? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    val resolved = try {
        URI(origin.url + "/").resolve(trimmed)
    } catch (_: IllegalArgumentException) {
        return null
    }
    if (!origin.contains(resolved.toString())) return null
    val rawPath = resolved.rawPath?.takeIf { it.startsWith("/") } ?: return null
    val rawQuery = resolved.rawQuery
    return if (rawQuery.isNullOrEmpty()) rawPath else "$rawPath?$rawQuery"
}

private fun resolveBookDownloadPath(origin: ServerOrigin?, raw: String?): String? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    if (origin != null) return resolveSameOriginPath(origin, trimmed)
    return trimmed.takeIf { it.startsWith("/") && !it.startsWith("//") }
}

// Visible pages report progress separately. This flag also protects prefetch and incognito reads.
internal fun pageImagePath(id: String, page: Int, lowBw: Boolean): String =
    "${bookPath(id)}/pages/$page?updateProgress=false&low_bw=${if (lowBw) 1 else 0}"

// Contract §3.1: `eink=1` takes over from `low_bw` and omits `low_bw` completely while preserving `updateProgress=false`.
internal fun einkOffloadPageImagePath(id: String, page: Int, offloadRequest: EinkOffloadRequest): String {
    val sb = StringBuilder(128)
    sb.append(bookPath(id)).append("/pages/").append(page).append("?updateProgress=false")
    for ((name, value) in offloadRequest.toQueryParams()) {
        sb.append('&').append(Uri.encode(name)).append('=').append(Uri.encode(value))
    }
    return sb.toString()
}

internal suspend fun <T> withOriginalPagePath(id: String, page: Int, fetch: suspend (String) -> T): T =
    try {
        fetch("${bookPath(id)}/pages/$page/raw?updateProgress=false")
    } catch (error: ReaderHttpError) {
        if (error.status != 404) throw error
        fetch(pageImagePath(id, page, lowBw = false))
    }

internal fun InputStream.withByteProgress(length: Long, onProgress: (Long, Long) -> Unit): InputStream =
    object : FilterInputStream(this) {
        private var bytes = 0L
        private val interval = TimeUnit.MILLISECONDS.toNanos(120)
        private var lastReport = System.nanoTime() - interval
        private var reportedEof = false

        override fun read(): Int = `in`.read().also { report(if (it < 0) -1 else 1) }

        override fun read(buffer: ByteArray, offset: Int, count: Int): Int =
            `in`.read(buffer, offset, count).also(::report)

        private fun report(count: Int) {
            if (count < 0 && reportedEof) return
            bytes += count.coerceAtLeast(0)
            val now = System.nanoTime()
            if (count < 0 || bytes == length || now - lastReport >= interval) {
                reportedEof = count < 0 || bytes == length
                lastReport = now
                onProgress(bytes, length)
            }
        }
    }
