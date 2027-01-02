package io.github.xjogger.fakekomga115.eink

import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.shell.executeCancellable
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.CacheControl
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.nio.charset.StandardCharsets

internal class EinkBookshelfApi(
    val origin: ServerOrigin,
    private val deviceId: String = "",
    private val userIdProvider: () -> String = { "" },
    private val httpClient: OkHttpClient = ServerHttp.client(),
    private val isLocal: Boolean = false,
) {
    private val endpoint = EndpointSession(origin, isLocal)
    private val baseHttpUrl: HttpUrl = origin.url.toHttpUrl()

    suspend fun authStatus(): EinkAuthStatus {
        val url = urlBuilder("admin", "api", "auth", "status").build()
        val body = executeJson("GET", url, jsonBody = null, treat401AsUnauthorized = false)
        val obj = JSONObject(body)
        return EinkAuthStatus(
            claimed = obj.optBoolean("claimed", true),
            authenticated = obj.optBoolean("authenticated", false),
            userId = obj.optStringSafe("userId"),
            username = obj.optStringSafe("username"),
            isAdmin = obj.optBoolean("isAdmin", false),
            version = obj.optStringSafe("version"),
            einkOffloadCapabilities = EinkOffloadCapabilities.fromAuthStatusJson(obj),
        )
    }

    /**
     * Persists global e-ink server offload config to `android.reader.eink.global` so opening
     * `NativeReaderActivity` sees the same preference immediately across devices.
     */
    suspend fun saveEinkOffloadConfig(config: EinkOffloadConfig) {
        val url = urlBuilder("api", "v1", "client-settings", "user").build()
        val changes = JSONObject().put("einkOffload", config.sanitize().toJson())
        val update = JSONObject()
            .put("allowUnauthenticated", false)
            .put("changes", changes)
        val payload = JSONObject().put(ReaderApi.globalKey(einkMode = true), update).toString()
        executeJson(
            method = "PATCH",
            url = url,
            jsonBody = payload,
            treat401AsUnauthorized = false,
            allowNoContent = true,
        )
    }

    suspend fun login(username: String, password: String): EinkLoginResult {
        val url = urlBuilder("admin", "api", "auth", "login").build()
        val payload = JSONObject()
            .put("username", username.trim())
            .put("password", password)
            .put("remember", true)
            .toString()
        val body = executeJson("POST", url, jsonBody = payload, treat401AsUnauthorized = false)
        val obj = JSONObject(body)
        return EinkLoginResult(
            userId = obj.optStringSafe("userId"),
            username = obj.optStringSafe("username").ifBlank { username.trim() },
            isAdmin = obj.optBoolean("isAdmin", false),
        )
    }

    suspend fun logout() {
        val url = urlBuilder("admin", "api", "auth", "logout").build()
        executeJson(
            method = "POST",
            url = url,
            jsonBody = "",
            treat401AsUnauthorized = false,
            allowNoContent = true,
        )
    }

    suspend fun libraries(): List<EinkLibrary> {
        val url = urlBuilder("api", "v1", "libraries").build()
        val body = executeJson("GET", url, jsonBody = null)
        val array = JSONArray(body)
        val out = ArrayList<EinkLibrary>(array.length())
        for (i in 0 until array.length()) {
            val obj = array.optJSONObject(i) ?: continue
            val id = obj.optStringSafe("id")
            if (id.isEmpty()) continue
            out.add(
                EinkLibrary(
                    id = id,
                    name = obj.optStringSafe("name").ifBlank { id },
                    providerType = obj.optStringSafe("providerType"),
                ),
            )
        }
        return out
    }

    suspend fun recentSeries(
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkSeriesItem> {
        val builder = urlBuilder("admin", "api", "bookshelf", "series")
            .addQueryParameter("sort", EinkSeriesSort.CREATED_DATE.queryParam)
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseSeries)
    }

    suspend fun continueReadingBooks(
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkBookItem> {
        val builder = urlBuilder("api", "v1", "books")
            .addQueryParameter("sort", "readDate,desc")
            .addQueryParameter("read_status", "IN_PROGRESS")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseBook)
    }

    suspend fun librarySeries(
        sort: EinkSeriesSort,
        page: Int,
        size: Int,
        libraryId: String? = null,
        mergeBangumi: Boolean = false,
        search: String = "",
    ): EinkPage<EinkSeriesItem> {
        val builder = urlBuilder("admin", "api", "bookshelf", "series")
            .addQueryParameter("sort", sort.queryParam)
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedLibrary = libraryId?.trim().orEmpty()
        if (trimmedLibrary.isNotEmpty()) {
            builder.addQueryParameter("library_id", trimmedLibrary)
        }
        if (mergeBangumi) {
            builder.addQueryParameter("merge_bangumi", "1")
        }
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseSeries)
    }

    suspend fun collections(
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkCollectionItem> {
        val builder = urlBuilder("api", "v1", "collections")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseCollection)
    }

    suspend fun collection(collectionId: String): EinkCollectionItem {
        val url = urlBuilder("api", "v1", "collections", collectionId).build()
        val body = executeJson("GET", url, jsonBody = null)
        return parseCollection(JSONObject(body)) ?: throw IOException(AppStrings.tr("收藏夹数据格式无效"))
    }

    suspend fun collectionSeries(
        collectionId: String,
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkSeriesItem> {
        val builder = urlBuilder("api", "v1", "collections", collectionId, "series")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseSeries)
    }

    suspend fun readLists(
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkReadListItem> {
        val builder = urlBuilder("api", "v1", "readlists")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseReadList)
    }

    suspend fun readList(readListId: String): EinkReadListItem {
        val url = urlBuilder("api", "v1", "readlists", readListId).build()
        val body = executeJson("GET", url, jsonBody = null)
        return parseReadList(JSONObject(body)) ?: throw IOException(AppStrings.tr("阅读列表数据格式无效"))
    }

    suspend fun readListBooks(
        readListId: String,
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkBookItem> {
        val builder = urlBuilder("api", "v1", "readlists", readListId, "books")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseBook)
    }

    suspend fun historyBooks(
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkBookItem> {
        val builder = urlBuilder("api", "v1", "books")
            .addQueryParameter("sort", "readDate,desc")
            .addQueryParameter("read_status", "IN_PROGRESS")
            .addQueryParameter("read_status", "READ")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseBook)
    }

    suspend fun series(seriesId: String): EinkSeriesItem {
        val url = urlBuilder("api", "v1", "series", seriesId).build()
        val body = executeJson("GET", url, jsonBody = null)
        return parseSeries(JSONObject(body)) ?: throw IOException(AppStrings.tr("作品数据格式无效"))
    }

    suspend fun seriesVersions(seriesId: String): EinkVersionsResponse {
        val url = urlBuilder("admin", "api", "bookshelf", "versions", seriesId).build()
        val body = executeJson("GET", url, jsonBody = null)
        return parseVersions(JSONObject(body))
    }

    suspend fun seriesBooks(
        seriesId: String,
        page: Int,
        size: Int,
        search: String = "",
    ): EinkPage<EinkBookItem> {
        val builder = urlBuilder("api", "v1", "series", seriesId, "books")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceAtLeast(1).toString())
        val trimmedSearch = search.trim()
        if (trimmedSearch.isNotEmpty()) {
            builder.addQueryParameter("search", trimmedSearch)
        }
        val body = executeJson("GET", builder.build(), jsonBody = null)
        return parsePage(JSONObject(body), ::parseBook)
    }

    private fun urlBuilder(vararg segments: String): HttpUrl.Builder {
        val builder = baseHttpUrl.newBuilder()
        for (segment in segments) {
            builder.addPathSegment(segment)
        }
        return builder
    }

    // Enforce origin containment, per-user X-FK115-User-Id header, same-origin CSRF Origin header
    // on write methods, 409 USER_CONTEXT_MISMATCH logout handling, and TOFU cause-chain propagation.
    // INVARIANT(§3.7, §5.14, §6.12)
    private suspend fun executeJson(
        method: String,
        url: HttpUrl,
        jsonBody: String?,
        treat401AsUnauthorized: Boolean = true,
        allowNoContent: Boolean = false,
    ): String = withContext(Dispatchers.IO) {
        val urlString = url.toString()
        if (!origin.contains(urlString)) {
            throw IOException(AppStrings.tr("服务器地址与当前连接不一致"))
        }
        val builder = Request.Builder()
            .url(url)
            .cacheControl(CacheControl.FORCE_NETWORK)
            .header("Accept", "application/json")
            .header("X-FK115-UI", "1")

        val cookie = ServerHttp.cookies(endpoint, urlString)
        if (cookie.isNotEmpty()) {
            builder.header("Cookie", cookie)
        }
        val trimmedDeviceId = deviceId.trim()
        if (trimmedDeviceId.isNotEmpty()) {
            builder.header(ServerHttp.DEVICE_ID_HEADER, trimmedDeviceId)
        }
        val pinnedUserId = userIdProvider().trim()
        if (pinnedUserId.isNotEmpty()) {
            builder.header("X-FK115-User-Id", pinnedUserId)
        }

        val isWriteMethod = method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE"
        if (isWriteMethod) {
            builder.header("Origin", origin.url)
        }
        val requestBody: RequestBody? = when {
            jsonBody != null && jsonBody.isNotEmpty() ->
                jsonBody.toByteArray(StandardCharsets.UTF_8).toRequestBody(JSON_MEDIA_TYPE)
            isWriteMethod ->
                ByteArray(0).toRequestBody(null)
            else -> null
        }
        builder.method(method, requestBody)

        val call = httpClient.newCall(builder.build())
        try {
            call.executeCancellable { response ->
                ServerHttp.acceptCookies(endpoint, urlString, response.headers.toMultimap())
                val status = response.code
                if (status == 204 && allowNoContent) {
                    return@executeCancellable ""
                }
                val rawBody = response.body?.let { body ->
                    ServerHttp.readText(body.byteStream(), MAX_JSON_BYTES)
                }.orEmpty()

                if (status == 401) {
                    if (treat401AsUnauthorized) {
                        throw EinkUnauthorizedException()
                    }
                    val parsedErr = parseServerError(rawBody)
                    throw EinkHttpException(
                        statusCode = 401,
                        errorCode = parsedErr.first,
                        serverMessage = AppErrorMessages.resolveForApi(
                            parsedErr.first,
                            parsedErr.second,
                            AppStrings.tr("用户名或密码不正确"),
                        ),
                    )
                }
                if (status !in 200..299) {
                    val parsedErr = parseServerError(rawBody)
                    if (treat401AsUnauthorized && status == 409 &&
                        parsedErr.first.equals("USER_CONTEXT_MISMATCH", ignoreCase = true)
                    ) {
                        throw EinkUnauthorizedException()
                    }
                    throw EinkHttpException(
                        statusCode = status,
                        errorCode = parsedErr.first,
                        serverMessage = AppErrorMessages.resolveForApi(
                            parsedErr.first,
                            parsedErr.second,
                            AppStrings.trf("请求失败（HTTP %d）", status),
                        ),
                    )
                }
                rawBody
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (tofu: TofuCertificateUntrustedException) {
            throw tofu
        } catch (error: Throwable) {
            val tofu = TofuCertificateUntrustedException.findInCauseChain(error)
            if (tofu != null) {
                throw tofu
            }
            throw error
        }
    }

    private fun parseServerError(rawBody: String): Pair<String, String> {
        val trimmed = rawBody.trim()
        if (trimmed.isEmpty()) return "" to ""
        return try {
            val obj = JSONObject(trimmed)
            val code = obj.optStringSafe("code").ifBlank { obj.optStringSafe("error") }
            val msg = obj.optStringSafe("message")
            code to msg
        } catch (_: Exception) {
            "" to ""
        }
    }

    private fun <T> parsePage(obj: JSONObject, parser: (JSONObject) -> T?): EinkPage<T> {
        val contentArray = obj.optJSONArray("content")
        val items = if (contentArray != null) {
            ArrayList<T>(contentArray.length()).apply {
                for (i in 0 until contentArray.length()) {
                    val itemObj = contentArray.optJSONObject(i) ?: continue
                    val parsed = parser(itemObj)
                    if (parsed != null) add(parsed)
                }
            }
        } else {
            emptyList()
        }
        return EinkPage(
            content = items,
            totalElements = obj.optLong("totalElements", items.size.toLong()).coerceAtLeast(0L),
            totalPages = obj.optInt("totalPages", 0).coerceAtLeast(0),
            number = obj.optInt("number", 0).coerceAtLeast(0),
            size = obj.optInt("size", items.size).coerceAtLeast(0),
        )
    }

    private fun parseSeries(obj: JSONObject): EinkSeriesItem? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val name = obj.optStringSafe("name")
        val metadata = obj.optJSONObject("metadata")
        val booksMeta = obj.optJSONObject("booksMetadata")
        val title = metadata?.optStringSafe("title").orEmpty().ifBlank { name.ifBlank { id } }
        val summary = metadata?.optStringSafe("summary").orEmpty()
            .ifBlank { booksMeta?.optStringSafe("summary").orEmpty() }
        return EinkSeriesItem(
            id = id,
            libraryId = obj.optStringSafe("libraryId"),
            name = name.ifBlank { title },
            title = title,
            summary = summary,
            booksCount = obj.optInt("booksCount", 0).coerceAtLeast(0),
            booksReadCount = obj.optInt("booksReadCount", 0).coerceAtLeast(0),
            booksInProgressCount = obj.optInt("booksInProgressCount", 0).coerceAtLeast(0),
            oneshot = obj.optBoolean("oneshot", false),
        )
    }

    private fun parseBook(obj: JSONObject): EinkBookItem? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val name = obj.optStringSafe("name")
        val metadata = obj.optJSONObject("metadata")
        val media = obj.optJSONObject("media")
        val progressObj = obj.optJSONObject("readProgress")
        val title = metadata?.optStringSafe("title").orEmpty().ifBlank { name.ifBlank { id } }
        val number = metadata?.optStringSafe("number").orEmpty()
        val rawNumberSort = metadata?.opt("numberSort")
        val numberSort = when (rawNumberSort) {
            is Number -> rawNumberSort.toDouble().takeIf { it.isFinite() }
            is String -> rawNumberSort.trim().toDoubleOrNull()?.takeIf { it.isFinite() }
            else -> null
        }
        val parentBookId = obj.optStringSafe("parentBookId")
        val progress = if (progressObj != null) {
            EinkReadProgress(
                page = progressObj.optInt("page", 1).coerceAtLeast(1),
                completed = progressObj.optBoolean("completed", false),
                lastModified = progressObj.optStringSafe("lastModified"),
            )
        } else {
            null
        }
        val rawDownload = obj.optStringSafe("fileDownloadUrl")
        val downloadUrl = rawDownload.ifBlank {
            urlBuilder("api", "v1", "books", id, "file").build().encodedPath
        }
        return EinkBookItem(
            id = id,
            seriesId = obj.optStringSafe("seriesId"),
            seriesTitle = obj.optStringSafe("seriesTitle"),
            name = name.ifBlank { title },
            title = title,
            number = number,
            pagesCount = media?.optInt("pagesCount", 0)?.coerceAtLeast(0) ?: 0,
            mediaProfile = media?.optStringSafe("mediaProfile").orEmpty(),
            epubLayout = obj.optStringSafe("epubLayout"),
            fileDownloadUrl = downloadUrl,
            readProgress = progress,
            numberSort = numberSort,
            parentBookId = parentBookId,
        )
    }

    private fun parseCollection(obj: JSONObject): EinkCollectionItem? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val seriesIds = parseStringList(obj.optJSONArray("seriesIds"))
        return EinkCollectionItem(
            id = id,
            name = obj.optStringSafe("name").ifBlank { id },
            seriesIds = seriesIds,
        )
    }

    private fun parseReadList(obj: JSONObject): EinkReadListItem? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val bookIds = parseStringList(obj.optJSONArray("bookIds"))
        return EinkReadListItem(
            id = id,
            name = obj.optStringSafe("name").ifBlank { id },
            summary = obj.optStringSafe("summary"),
            bookIds = bookIds,
        )
    }

    private fun parseVersions(obj: JSONObject): EinkVersionsResponse {
        val array = obj.optJSONArray("versions")
        val versions = if (array != null) {
            ArrayList<EinkSeriesVersion>(array.length()).apply {
                for (i in 0 until array.length()) {
                    val item = array.optJSONObject(i) ?: continue
                    val id = item.optStringSafe("id")
                    if (id.isEmpty()) continue
                    add(
                        EinkSeriesVersion(
                            id = id,
                            name = item.optStringSafe("name"),
                            library = item.optStringSafe("library"),
                            provider = item.optStringSafe("provider"),
                            booksCount = item.optInt("booksCount", 0).coerceAtLeast(0),
                        ),
                    )
                }
            }
        } else {
            emptyList()
        }
        val lastReadObj = obj.optJSONObject("lastRead")
        val lastRead = if (lastReadObj != null) {
            val sId = lastReadObj.optStringSafe("seriesId")
            val bId = lastReadObj.optStringSafe("bookId")
            if (sId.isNotEmpty() && bId.isNotEmpty()) {
                EinkVersionLastRead(
                    seriesId = sId,
                    bookId = bId,
                    page = lastReadObj.optInt("page", 1).coerceAtLeast(1),
                    completed = lastReadObj.optBoolean("completed", false),
                )
            } else {
                null
            }
        } else {
            null
        }
        return EinkVersionsResponse(versions = versions, lastRead = lastRead)
    }

    private fun parseStringList(array: JSONArray?): List<String> {
        if (array == null || array.length() == 0) return emptyList()
        val list = ArrayList<String>(array.length())
        for (i in 0 until array.length()) {
            val raw = array.opt(i)
            if (raw != null && raw != JSONObject.NULL) {
                val str = raw.toString().trim()
                if (str.isNotEmpty()) list.add(str)
            }
        }
        return list
    }

    companion object {
        private const val MAX_JSON_BYTES = 8 * 1024 * 1024
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
    }
}

private fun JSONObject.optStringSafe(key: String): String {
    val raw = opt(key)
    if (raw == null || raw == JSONObject.NULL) return ""
    return raw.toString().trim()
}
