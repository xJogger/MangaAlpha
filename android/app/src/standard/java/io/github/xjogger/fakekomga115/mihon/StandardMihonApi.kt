// INVARIANT(§3.7, §5.17, §6.12)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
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
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.nio.charset.StandardCharsets

/**
 * Standard-edition HTTP JSON API client for the Mihon 4-Tab native shell.
 *
 * Enforces same-origin containment, session-cookie authentication via [ServerHttp], `Origin` CSRF
 * headers on all writes, `X-FK115-User-Id` user-context pinning, `409 USER_CONTEXT_MISMATCH`
 * session invalidation, and zero implicit archive unpacking.
 */
class StandardMihonApi(
    val origin: ServerOrigin,
    private val isLocal: Boolean = false,
    private val deviceId: String = "",
    private val userIdProvider: () -> String = { "" },
    private val httpClient: OkHttpClient = ServerHttp.client(),
) {
    private val endpoint = EndpointSession(origin, isLocal)
    private val baseHttpUrl: HttpUrl = origin.url.toHttpUrl()

    suspend fun authStatus(): MihonAuthStatus {
        val url = urlBuilder("admin", "api", "auth", "status").build()
        val body = executeJson(
            method = "GET",
            url = url,
            jsonBody = null,
            treat401AsUnauthorized = false,
        )
        val obj = JSONObject(body)
        return MihonAuthStatus(
            claimed = obj.optBoolean("claimed", true),
            authenticated = obj.optBoolean("authenticated", false),
            userId = obj.optStringSafe("userId"),
            username = obj.optStringSafe("username"),
            isAdmin = obj.optBoolean("isAdmin", false),
            allowNsfw = obj.optBoolean("allowNsfw", false),
            showNsfw = obj.optBoolean("showNsfw", false),
            version = obj.optStringSafe("version"),
        )
    }

    suspend fun login(username: String, password: String): MihonAuthStatus {
        val url = urlBuilder("admin", "api", "auth", "login").build()
        val payload = JSONObject()
            .put("username", username.trim())
            .put("password", password)
            .put("remember", true)
            .toString()
        executeJson("POST", url, jsonBody = payload, treat401AsUnauthorized = false)
        return authStatus()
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

    suspend fun registerDevice(label: String) {
        val url = urlBuilder("admin", "api", "me", "devices", "register").build()
        val payload = JSONObject()
            .put("deviceId", deviceId)
            .put("label", label)
            .put("isEink", false)
            .toString()
        try {
            executeJson("POST", url, jsonBody = payload, treat401AsUnauthorized = false, allowNoContent = true)
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            // Best-effort device telemetry registration.
        }
    }

    suspend fun myAccount(): MihonAccountProfile {
        val url = urlBuilder("admin", "api", "me").build()
        val obj = JSONObject(executeJson("GET", url, jsonBody = null))
        val user = obj.optJSONObject("user")
        val prefs = obj.optJSONObject("preferences")
        val authLibsArr = obj.optJSONArray("authorizedLibraries")
        val authLibs = ArrayList<MihonAuthorizedLibrary>()
        if (authLibsArr != null) {
            for (i in 0 until authLibsArr.length()) {
                val item = authLibsArr.optJSONObject(i) ?: continue
                val id = item.optStringSafe("id")
                if (id.isEmpty()) continue
                authLibs.add(
                    MihonAuthorizedLibrary(
                        id = id,
                        name = item.optStringSafe("name").ifBlank { id },
                        providerType = item.optStringSafe("providerType"),
                        hidden = item.optBoolean("hidden", false),
                    ),
                )
            }
        }
        val hiddenIds = parseStringList(obj.optJSONArray("hiddenLibraryIds")).toSet()
        val lowBwRaw = prefs?.opt("lowBandwidthMode")
        val lowBwMode = if (lowBwRaw is Boolean) lowBwRaw else null
        return MihonAccountProfile(
            userId = user?.optStringSafe("id").orEmpty(),
            username = user?.optStringSafe("username").orEmpty(),
            isAdmin = obj.optBoolean("isAdmin", false),
            allowNsfw = prefs?.optBoolean("allowNsfw", false) ?: false,
            showNsfw = prefs?.optBoolean("showNsfw", false) ?: false,
            lowBandwidthMode = lowBwMode,
            lowBandwidthPolicy = prefs?.optStringSafe("lowBandwidthPolicy").orEmpty(),
            lowBandwidthEffective = prefs?.optBoolean("lowBandwidthEffective", false) ?: false,
            authorizedLibraries = authLibs,
            hiddenLibraryIds = hiddenIds,
        )
    }

    suspend fun updatePreferences(
        showNsfw: Boolean? = null,
        hiddenLibraryIds: List<String>? = null,
        lowBandwidthMode: Boolean? = null,
        clearLowBandwidthMode: Boolean = false,
    ) {
        val url = urlBuilder("admin", "api", "me", "preferences").build()
        val payload = JSONObject()
        if (showNsfw != null) payload.put("showNsfw", showNsfw)
        if (hiddenLibraryIds != null) {
            val arr = JSONArray()
            hiddenLibraryIds.forEach(arr::put)
            payload.put("hiddenLibraryIds", arr)
        }
        if (lowBandwidthMode != null) payload.put("lowBandwidthMode", lowBandwidthMode)
        if (clearLowBandwidthMode) payload.put("clearLowBandwidthMode", true)
        executeJson("PUT", url, jsonBody = payload.toString())
    }

    suspend fun libraries(): List<MihonLibrary> {
        val url = urlBuilder("api", "v1", "libraries").build()
        val array = JSONArray(executeJson("GET", url, jsonBody = null))
        val out = ArrayList<MihonLibrary>(array.length())
        for (i in 0 until array.length()) {
            val obj = array.optJSONObject(i) ?: continue
            val id = obj.optStringSafe("id")
            if (id.isEmpty()) continue
            out.add(
                MihonLibrary(
                    id = id,
                    name = obj.optStringSafe("name").ifBlank { id },
                    providerType = obj.optStringSafe("providerType"),
                ),
            )
        }
        return out
    }

    suspend fun continueReading(size: Int = 16, mergeBangumi: Boolean = false): List<MihonBook> {
        val builder = urlBuilder("admin", "api", "bookshelf", "continue-reading")
            .addQueryParameter("size", size.coerceIn(1, 50).toString())
        if (mergeBangumi) builder.addQueryParameter("merge_bangumi", "1")
        val obj = JSONObject(executeJson("GET", builder.build(), jsonBody = null))
        val content = obj.optJSONArray("content") ?: return emptyList()
        val out = ArrayList<MihonBook>(content.length())
        for (i in 0 until content.length()) {
            val entry = content.optJSONObject(i) ?: continue
            val primary = entry.optJSONObject("primary") ?: continue
            parseBook(primary)?.let(out::add)
        }
        return out
    }

    suspend fun seriesList(
        filter: MihonLibraryFilterState,
        page: Int,
        size: Int,
        canViewNsfw: Boolean,
    ): MihonPage<MihonSeries> {
        val url = buildSeriesListUrl(filter, page, size, canViewNsfw)
        val obj = JSONObject(executeJson("GET", url, jsonBody = null))
        return parsePage(obj, ::parseSeries)
    }

    internal fun buildSeriesListUrl(
        filter: MihonLibraryFilterState,
        page: Int,
        size: Int,
        canViewNsfw: Boolean,
    ): HttpUrl {
        val builder = urlBuilder("admin", "api", "bookshelf", "series")
            .addQueryParameter("sort", filter.sortQueryParam)
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
        filter.libraryId?.trim()?.takeIf { it.isNotEmpty() }?.let {
            builder.addQueryParameter("library_id", it)
        }
        filter.search.trim().takeIf { it.isNotEmpty() }?.let {
            builder.addQueryParameter("search", it)
        }
        filter.authorFilter.trim().takeIf { it.isNotEmpty() }?.let {
            builder.addQueryParameter("author", it)
        }
        filter.readFilter.queryParam?.let { builder.addQueryParameter("read_status", it) }
        filter.scrapeFilter.queryParam?.let { builder.addQueryParameter("scrape_status", it) }
        if (filter.mergeBangumi) builder.addQueryParameter("merge_bangumi", "1")
        filter.nsfwFilter.effectiveQueryParam(canViewNsfw)?.let {
            builder.addQueryParameter("nsfw", it)
        }
        filter.includedGenres().forEach { builder.addQueryParameter("genre_all", it) }
        filter.excludedGenres().forEach { builder.addQueryParameter("exclude_genre", it) }
        filter.includedTags().forEach { builder.addQueryParameter("tag_all", it) }
        filter.excludedTags().forEach { builder.addQueryParameter("exclude_tag", it) }
        return builder.build()
    }

    suspend fun taxonomyGenres(
        libraryId: String? = null,
        nsfwFilter: MihonNsfwFilter = MihonNsfwFilter.ALL,
        canViewNsfw: Boolean = false,
        limit: Int = 80,
    ): List<MihonTaxonomyStat> = fetchTaxonomy("genres", libraryId, nsfwFilter, canViewNsfw, limit)

    suspend fun taxonomyTags(
        libraryId: String? = null,
        nsfwFilter: MihonNsfwFilter = MihonNsfwFilter.ALL,
        canViewNsfw: Boolean = false,
        limit: Int = 60,
    ): List<MihonTaxonomyStat> = fetchTaxonomy("tags", libraryId, nsfwFilter, canViewNsfw, limit)

    private suspend fun fetchTaxonomy(
        segment: String,
        libraryId: String?,
        nsfwFilter: MihonNsfwFilter,
        canViewNsfw: Boolean,
        limit: Int,
    ): List<MihonTaxonomyStat> {
        val builder = urlBuilder("admin", "api", "bookshelf", segment)
            .addQueryParameter("limit", limit.coerceIn(1, 200).toString())
        libraryId?.trim()?.takeIf { it.isNotEmpty() }?.let { builder.addQueryParameter("library_id", it) }
        nsfwFilter.effectiveQueryParam(canViewNsfw)?.let { builder.addQueryParameter("nsfw", it) }
        val obj = JSONObject(executeJson("GET", builder.build(), jsonBody = null))
        val arr = obj.optJSONArray("items") ?: return emptyList()
        val out = ArrayList<MihonTaxonomyStat>(arr.length())
        for (i in 0 until arr.length()) {
            val item = arr.optJSONObject(i) ?: continue
            val name = item.optStringSafe("name")
            if (name.isNotEmpty()) {
                out.add(MihonTaxonomyStat(name = name, count = item.optInt("count", 0).coerceAtLeast(0)))
            }
        }
        return out
    }

    suspend fun seriesDetail(
        seriesId: String,
        booksLimit: Int = DEFAULT_DETAIL_BOOKS_LIMIT,
        booksOffset: Int = 0,
    ): MihonSeriesDetail {
        val safeLimit = booksLimit.coerceIn(1, 500)
        val safeOffset = booksOffset.coerceAtLeast(0)
        val url = urlBuilder("admin", "api", "series", seriesId, "detail")
            .addQueryParameter("booksLimit", safeLimit.toString())
            .addQueryParameter("booksOffset", safeOffset.toString())
            .addQueryParameter("includeMaint", "0")
            .build()
        val obj = JSONObject(executeJson("GET", url, jsonBody = null))
        val seriesObj = obj.optJSONObject("series")
            ?: throw IOException(MihonStrings.tr(MihonText.INVALID_SERIES_DATA))
        val series = parseSeries(seriesObj)
            ?: throw IOException(MihonStrings.tr(MihonText.INVALID_SERIES_DATA))
        val booksArr = obj.optJSONArray("books")
        val books = parseBookArray(booksArr)
        val booksTotal = obj.optLong("booksTotal", books.size.toLong()).coerceAtLeast(books.size.toLong())
        val hasMoreBooks = obj.optBoolean("hasMoreBooks", safeOffset.toLong() + books.size < booksTotal)
        val libObj = obj.optJSONObject("library")
        val startObj = obj.optJSONObject("startTarget")
        return MihonSeriesDetail(
            series = series,
            books = books,
            booksTotal = booksTotal,
            hasMoreBooks = hasMoreBooks,
            totalSize = obj.optStringSafe("totalSize"),
            libraryName = libObj?.optStringSafe("name").orEmpty(),
            libraryProvider = libObj?.optStringSafe("providerType").orEmpty(),
            startTargetBookId = startObj?.optStringSafe("bookId").orEmpty(),
            startTargetPage = startObj?.optInt("page", 1)?.coerceAtLeast(1) ?: 1,
            startTargetVirtualResumeChapterId = startObj?.optStringSafe("virtualResumeChapterId").orEmpty(),
            startTargetVirtualResumeChapterTitle = startObj?.optStringSafe("virtualResumeChapterTitle").orEmpty(),
        )
    }

    suspend fun seriesDetailBooksSlice(
        seriesId: String,
        booksOffset: Int,
        booksLimit: Int = DEFAULT_DETAIL_BOOKS_LIMIT,
    ): MihonSeriesBooksSlice {
        val safeLimit = booksLimit.coerceIn(1, 500)
        val safeOffset = booksOffset.coerceAtLeast(0)
        val url = urlBuilder("admin", "api", "series", seriesId, "detail")
            .addQueryParameter("booksOnly", "1")
            .addQueryParameter("booksLimit", safeLimit.toString())
            .addQueryParameter("booksOffset", safeOffset.toString())
            .build()
        val obj = JSONObject(executeJson("GET", url, jsonBody = null))
        val books = parseBookArray(obj.optJSONArray("books"))
        val booksTotal = obj.optLong("booksTotal", safeOffset.toLong() + books.size)
            .coerceAtLeast(safeOffset.toLong() + books.size)
        val hasMoreBooks = obj.optBoolean("hasMoreBooks", safeOffset.toLong() + books.size < booksTotal)
        return MihonSeriesBooksSlice(books = books, booksTotal = booksTotal, hasMoreBooks = hasMoreBooks)
    }

    suspend fun seriesBooksFlattened(seriesId: String, page: Int = 0, size: Int = 200): MihonPage<MihonBook> {
        val url = urlBuilder("api", "v1", "series", seriesId, "books")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 500).toString())
            .build()
        return parsePage(JSONObject(executeJson("GET", url, jsonBody = null)), ::parseBook)
    }

    suspend fun bookVirtualChapters(bookId: String): List<MihonBook> {
        val url = urlBuilder("api", "v1", "books", bookId, "virtual-chapters").build()
        val arr = JSONArray(executeJson("GET", url, jsonBody = null))
        return parseBookArray(arr)
    }

    suspend fun parseBookVirtualChapters(bookId: String, force: Boolean = false): List<MihonBook> {
        val builder = urlBuilder("api", "v1", "books", bookId, "virtual-chapters", "parse")
        if (force) builder.addQueryParameter("force", "true")
        val payload = JSONObject().put("force", force).toString()
        val obj = JSONObject(executeJson("POST", builder.build(), jsonBody = payload))
        return parseBookArray(obj.optJSONArray("chapters"))
    }

    suspend fun markSeriesRead(seriesId: String) {
        val url = urlBuilder("api", "v1", "series", seriesId, "read-progress").build()
        executeJson("POST", url, jsonBody = "", allowNoContent = true)
    }

    suspend fun markSeriesUnread(seriesId: String) {
        val url = urlBuilder("api", "v1", "series", seriesId, "read-progress").build()
        executeJson("DELETE", url, jsonBody = null, allowNoContent = true)
    }

    suspend fun deleteBookReadProgress(bookId: String) {
        val url = urlBuilder("api", "v1", "books", bookId, "read-progress").build()
        executeJson("DELETE", url, jsonBody = null, allowNoContent = true)
    }

    suspend fun collections(page: Int = 0, size: Int = 50, search: String = ""): MihonPage<MihonCollection> {
        val builder = urlBuilder("api", "v1", "collections")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
        search.trim().takeIf { it.isNotEmpty() }?.let { builder.addQueryParameter("search", it) }
        return parsePage(JSONObject(executeJson("GET", builder.build(), jsonBody = null)), ::parseCollection)
    }

    suspend fun collectionSeries(collectionId: String, page: Int = 0, size: Int = 40): MihonPage<MihonSeries> {
        val url = urlBuilder("api", "v1", "collections", collectionId, "series")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
            .build()
        return parsePage(JSONObject(executeJson("GET", url, jsonBody = null)), ::parseSeries)
    }

    suspend fun createCollection(name: String, seriesIds: List<String>): MihonCollection {
        val url = urlBuilder("api", "v1", "collections").build()
        val arr = JSONArray()
        seriesIds.forEach(arr::put)
        val payload = JSONObject()
            .put("name", name.trim())
            .put("ordered", false)
            .put("seriesIds", arr)
            .toString()
        val obj = JSONObject(executeJson("POST", url, jsonBody = payload))
        return parseCollection(obj) ?: throw IOException(MihonStrings.tr(MihonText.INVALID_COLLECTION_DATA))
    }

    suspend fun updateCollectionSeries(collectionId: String, seriesIds: List<String>) {
        val url = urlBuilder("api", "v1", "collections", collectionId).build()
        val arr = JSONArray()
        seriesIds.forEach(arr::put)
        val payload = JSONObject().put("seriesIds", arr).toString()
        executeJson("PATCH", url, jsonBody = payload, allowNoContent = true)
    }

    suspend fun readLists(page: Int = 0, size: Int = 50, search: String = ""): MihonPage<MihonReadList> {
        val builder = urlBuilder("api", "v1", "readlists")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
        search.trim().takeIf { it.isNotEmpty() }?.let { builder.addQueryParameter("search", it) }
        return parsePage(JSONObject(executeJson("GET", builder.build(), jsonBody = null)), ::parseReadList)
    }

    suspend fun readListBooks(readListId: String, page: Int = 0, size: Int = 50): MihonPage<MihonBook> {
        val url = urlBuilder("api", "v1", "readlists", readListId, "books")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
            .build()
        return parsePage(JSONObject(executeJson("GET", url, jsonBody = null)), ::parseBook)
    }

    suspend fun pageFavorites(page: Int = 0, size: Int = 48, search: String = ""): MihonPage<MihonPageFavorite> {
        val builder = urlBuilder("api", "v1", "page-favorites")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
        search.trim().takeIf { it.isNotEmpty() }?.let { builder.addQueryParameter("search", it) }
        return parsePage(JSONObject(executeJson("GET", builder.build(), jsonBody = null)), ::parsePageFavorite)
    }

    suspend fun deletePageFavorite(id: String) {
        val url = urlBuilder("api", "v1", "page-favorites", id).build()
        executeJson("DELETE", url, jsonBody = null, allowNoContent = true)
    }

    suspend fun downloadSameOriginBytes(relativePath: String, maxBytes: Int = MAX_IMAGE_BYTES): Pair<ByteArray, String> =
        withContext(Dispatchers.IO) {
            val resolved = baseHttpUrl.resolve(relativePath)
                ?: throw IOException(MihonStrings.tr(MihonText.INVALID_IMAGE_URL))
            val urlString = resolved.toString()
            if (!origin.contains(urlString)) {
                throw IOException(MihonStrings.tr(MihonText.ORIGIN_MISMATCH))
            }
            val builder = Request.Builder()
                .url(resolved)
                .header("Accept", "image/*")
                .header("X-FK115-UI", "1")
            attachAuthHeaders(builder, urlString)
            val call = httpClient.newCall(builder.build())
            call.executeCancellable { response ->
                ServerHttp.acceptCookies(endpoint, urlString, response.headers.toMultimap())
                if (response.code == 401) throw MihonUnauthorizedException()
                if (response.code !in 200..299) {
                    throw MihonHttpException(response.code, serverMessage = MihonStrings.trf(MihonText.HTTP_ERROR, response.code))
                }
                val body = response.body ?: throw IOException(MihonStrings.tr(MihonText.EMPTY_RESPONSE))
                val mime = response.header("Content-Type")?.substringBefore(';')?.trim().orEmpty()
                    .ifEmpty { "image/jpeg" }
                val out = ByteArrayOutputStream()
                val buf = ByteArray(16 * 1024)
                body.byteStream().use { input ->
                    while (true) {
                        val n = input.read(buf)
                        if (n == -1) break
                        if (out.size() + n > maxBytes) throw IOException(MihonStrings.tr(MihonText.IMAGE_TOO_LARGE))
                        out.write(buf, 0, n)
                    }
                }
                out.toByteArray() to mime
            }
        }

    suspend fun readingHistory(
        page: Int = 0,
        size: Int = 30,
        search: String = "",
        mergeBangumi: Boolean = false,
        tzOffsetMinutes: Int = 0,
    ): MihonPage<MihonHistoryEntry> {
        val builder = urlBuilder("admin", "api", "bookshelf", "history")
            .addQueryParameter("page", page.coerceAtLeast(0).toString())
            .addQueryParameter("size", size.coerceIn(1, 100).toString())
            .addQueryParameter("tz_offset", tzOffsetMinutes.toString())
        if (mergeBangumi) builder.addQueryParameter("merge_bangumi", "1")
        search.trim().takeIf { it.isNotEmpty() }?.let { builder.addQueryParameter("search", it) }
        val obj = JSONObject(executeJson("GET", builder.build(), jsonBody = null))
        val arr = obj.optJSONArray("content")
        val items = ArrayList<MihonHistoryEntry>()
        if (arr != null) {
            for (i in 0 until arr.length()) {
                val entry = arr.optJSONObject(i) ?: continue
                val primary = entry.optJSONObject("primary") ?: continue
                val book = parseBook(primary) ?: continue
                items.add(
                    MihonHistoryEntry(
                        groupKey = entry.optStringSafe("groupKey"),
                        dayKey = entry.optStringSafe("dayKey"),
                        seriesTitle = entry.optStringSafe("seriesTitle").ifBlank { book.seriesTitle },
                        book = book,
                    ),
                )
            }
        }
        return MihonPage(
            content = items,
            totalElements = obj.optLong("totalElements", items.size.toLong()).coerceAtLeast(0L),
            totalPages = obj.optInt("totalPages", 0).coerceAtLeast(0),
            number = obj.optInt("page", page).coerceAtLeast(0),
            size = obj.optInt("size", size).coerceAtLeast(1),
        )
    }

    private fun urlBuilder(vararg segments: String): HttpUrl.Builder {
        val builder = baseHttpUrl.newBuilder()
        for (segment in segments) builder.addPathSegment(segment)
        return builder
    }

    private fun attachAuthHeaders(builder: Request.Builder, urlString: String) {
        val cookie = ServerHttp.cookies(endpoint, urlString)
        if (cookie.isNotEmpty()) builder.header("Cookie", cookie)
        val cleanDevice = deviceId.trim()
        if (cleanDevice.isNotEmpty()) builder.header(ServerHttp.DEVICE_ID_HEADER, cleanDevice)
        val pinnedUser = userIdProvider().trim()
        if (pinnedUser.isNotEmpty()) builder.header("X-FK115-User-Id", pinnedUser)
    }

    private suspend fun executeJson(
        method: String,
        url: HttpUrl,
        jsonBody: String?,
        treat401AsUnauthorized: Boolean = true,
        allowNoContent: Boolean = false,
    ): String = withContext(Dispatchers.IO) {
        val urlString = url.toString()
        if (!origin.contains(urlString)) {
            throw IOException(MihonStrings.tr(MihonText.ORIGIN_MISMATCH))
        }
        val builder = Request.Builder()
            .url(url)
            .cacheControl(CacheControl.FORCE_NETWORK)
            .header("Accept", "application/json")
            .header("X-FK115-UI", "1")
        attachAuthHeaders(builder, urlString)

        val isWriteMethod = method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE"
        if (isWriteMethod) builder.header("Origin", origin.url)
        val requestBody: RequestBody? = when {
            jsonBody != null && jsonBody.isNotEmpty() ->
                jsonBody.toByteArray(StandardCharsets.UTF_8).toRequestBody(JSON_MEDIA_TYPE)
            isWriteMethod -> ByteArray(0).toRequestBody(null)
            else -> null
        }
        builder.method(method, requestBody)

        val call = httpClient.newCall(builder.build())
        try {
            call.executeCancellable { response ->
                ServerHttp.acceptCookies(endpoint, urlString, response.headers.toMultimap())
                val status = response.code
                if (status == 204 && allowNoContent) return@executeCancellable ""
                val rawBody = response.body?.let { body ->
                    ServerHttp.readText(body.byteStream(), MAX_JSON_BYTES)
                }.orEmpty()
                handleHttpStatus(status, rawBody, treat401AsUnauthorized)
                rawBody
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (tofu: TofuCertificateUntrustedException) {
            throw tofu
        } catch (error: Throwable) {
            TofuCertificateUntrustedException.findInCauseChain(error)?.let { throw it }
            throw error
        }
    }

    private fun handleHttpStatus(status: Int, rawBody: String, treat401AsUnauthorized: Boolean) {
        if (status in 200..299) return
        val (code, msg) = parseServerError(rawBody)
        if (status == 401) {
            if (treat401AsUnauthorized) throw MihonUnauthorizedException()
            throw MihonHttpException(
                statusCode = 401,
                errorCode = code,
                serverMessage = AppErrorMessages.resolveForApi(code, msg, MihonStrings.tr(MihonText.BAD_CREDENTIALS)),
            )
        }
        if (treat401AsUnauthorized && status == 409 && code.equals("USER_CONTEXT_MISMATCH", ignoreCase = true)) {
            throw MihonUnauthorizedException()
        }
        throw MihonHttpException(
            statusCode = status,
            errorCode = code,
            serverMessage = AppErrorMessages.resolveForApi(code, msg, MihonStrings.trf(MihonText.HTTP_ERROR, status)),
        )
    }

    private fun parseServerError(rawBody: String): Pair<String, String> {
        val trimmed = rawBody.trim()
        if (trimmed.isEmpty()) return "" to ""
        return runCatching {
            val obj = JSONObject(trimmed)
            val code = obj.optStringSafe("code").ifBlank { obj.optStringSafe("error") }
            val msg = obj.optStringSafe("message")
            code to msg
        }.getOrDefault("" to "")
    }

    private fun <T> parsePage(obj: JSONObject, parser: (JSONObject) -> T?): MihonPage<T> {
        val arr = obj.optJSONArray("content")
        val items = ArrayList<T>()
        if (arr != null) {
            for (i in 0 until arr.length()) {
                val itemObj = arr.optJSONObject(i) ?: continue
                parser(itemObj)?.let(items::add)
            }
        }
        return MihonPage(
            content = items,
            totalElements = obj.optLong("totalElements", items.size.toLong()).coerceAtLeast(0L),
            totalPages = obj.optInt("totalPages", 0).coerceAtLeast(0),
            number = obj.optInt("number", 0).coerceAtLeast(0),
            size = obj.optInt("size", items.size).coerceAtLeast(1),
        )
    }

    private fun parseBookArray(arr: JSONArray?): List<MihonBook> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<MihonBook>(arr.length())
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            parseBook(obj)?.let(out::add)
        }
        return out
    }

    internal fun parseSeries(obj: JSONObject): MihonSeries? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val name = obj.optStringSafe("name")
        val meta = obj.optJSONObject("metadata")
        val booksMeta = obj.optJSONObject("booksMetadata")
        val title = meta?.optStringSafe("title").orEmpty().ifBlank { name.ifBlank { id } }
        val summary = meta?.optStringSafe("summary").orEmpty()
            .ifBlank { booksMeta?.optStringSafe("summary").orEmpty() }
        val scoreRaw = obj.opt("bgmScore")
        val bgmScore = (scoreRaw as? Number)?.toDouble()?.takeIf { it.isFinite() && it > 0.0 }
        val rankRaw = obj.opt("bgmRank")
        val bgmRank = (rankRaw as? Number)?.toInt()?.takeIf { it > 0 }
        val authors = parseAuthors(booksMeta?.optJSONArray("authors"))
        val genres = parseStringList(meta?.optJSONArray("genres"))
        val tags = (parseStringList(meta?.optJSONArray("tags")) + parseStringList(booksMeta?.optJSONArray("tags"))).distinct()
        return MihonSeries(
            id = id,
            libraryId = obj.optStringSafe("libraryId"),
            name = name.ifBlank { title },
            title = title,
            summary = summary,
            status = meta?.optStringSafe("status").orEmpty(),
            publisher = meta?.optStringSafe("publisher").orEmpty(),
            releaseDate = booksMeta?.optStringSafe("releaseDate").orEmpty(),
            bgmScore = bgmScore,
            bgmRank = bgmRank,
            scrapeStatus = obj.optStringSafe("scrapeStatus"),
            isNsfw = obj.optBoolean("isNsfw", meta?.optBoolean("isNsfw", false) ?: false),
            booksCount = obj.optInt("booksCount", 0).coerceAtLeast(0),
            booksReadCount = obj.optInt("booksReadCount", 0).coerceAtLeast(0),
            booksUnreadCount = obj.optInt("booksUnreadCount", 0).coerceAtLeast(0),
            booksInProgressCount = obj.optInt("booksInProgressCount", 0).coerceAtLeast(0),
            oneshot = obj.optBoolean("oneshot", false),
            authors = authors,
            genres = genres,
            tags = tags,
            lastModified = obj.optStringSafe("lastModified").ifBlank { meta?.optStringSafe("lastModified").orEmpty() },
        )
    }

    internal fun parseBook(obj: JSONObject): MihonBook? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        val name = obj.optStringSafe("name")
        val meta = obj.optJSONObject("metadata")
        val media = obj.optJSONObject("media")
        val progress = obj.optJSONObject("readProgress")
        val title = meta?.optStringSafe("title").orEmpty().ifBlank { name.ifBlank { id } }
        val rawSort = meta?.opt("numberSort")
        val numberSort = when (rawSort) {
            is Number -> rawSort.toDouble().takeIf { it.isFinite() }
            is String -> rawSort.trim().toDoubleOrNull()?.takeIf { it.isFinite() }
            else -> null
        }
        return MihonBook(
            id = id,
            seriesId = obj.optStringSafe("seriesId"),
            seriesTitle = obj.optStringSafe("seriesTitle"),
            libraryId = obj.optStringSafe("libraryId"),
            name = name.ifBlank { title },
            title = title,
            number = meta?.optStringSafe("number").orEmpty(),
            numberSort = numberSort,
            pagesCount = media?.optInt("pagesCount", 0)?.coerceAtLeast(0) ?: 0,
            mediaProfile = media?.optStringSafe("mediaProfile").orEmpty(),
            epubLayout = obj.optStringSafe("epubLayout"),
            fileDownloadUrl = obj.optStringSafe("fileDownloadUrl"),
            sizeFormatted = obj.optStringSafe("size"),
            readPage = progress?.optInt("page", 0)?.coerceAtLeast(0) ?: 0,
            readCompleted = progress?.optBoolean("completed", false) ?: false,
            readLastModified = progress?.optStringSafe("lastModified").orEmpty(),
            lastModified = obj.optStringSafe("lastModified").ifBlank { meta?.optStringSafe("lastModified").orEmpty() },
            virtualChapter = obj.optBoolean("virtualChapter", false),
            parentBookId = obj.optStringSafe("parentBookId"),
            parentBookName = obj.optStringSafe("parentBookName"),
            packChapterIndex = obj.optInt("packChapterIndex", 0).coerceAtLeast(0),
            packChapterCount = obj.optInt("packChapterCount", 0).coerceAtLeast(0),
            isVirtualPack = obj.optBoolean("isVirtualPack", false),
            virtualPackParseState = obj.optStringSafe("virtualPackParseState"),
            virtualChapterCount = obj.optInt("virtualChapterCount", 0).coerceAtLeast(0),
            virtualChaptersReadCount = obj.optInt("virtualChaptersReadCount", 0).coerceAtLeast(0),
            virtualResumeChapterId = obj.optStringSafe("virtualResumeChapterId"),
            virtualResumeChapterTitle = obj.optStringSafe("virtualResumeChapterTitle"),
        )
    }

    private fun parseCollection(obj: JSONObject): MihonCollection? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        return MihonCollection(
            id = id,
            name = obj.optStringSafe("name").ifBlank { id },
            seriesIds = parseStringList(obj.optJSONArray("seriesIds")),
            lastModified = obj.optStringSafe("lastModifiedDate").ifBlank { obj.optStringSafe("lastModified") },
        )
    }

    private fun parseReadList(obj: JSONObject): MihonReadList? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        return MihonReadList(
            id = id,
            name = obj.optStringSafe("name").ifBlank { id },
            summary = obj.optStringSafe("summary"),
            bookIds = parseStringList(obj.optJSONArray("bookIds")),
            lastModified = obj.optStringSafe("lastModifiedDate").ifBlank { obj.optStringSafe("lastModified") },
        )
    }

    private fun parsePageFavorite(obj: JSONObject): MihonPageFavorite? {
        val id = obj.optStringSafe("id")
        if (id.isEmpty()) return null
        return MihonPageFavorite(
            id = id,
            bookId = obj.optStringSafe("bookId"),
            seriesId = obj.optStringSafe("seriesId"),
            pageNumber = obj.optInt("pageNumber", 1).coerceAtLeast(1),
            seriesTitle = obj.optStringSafe("seriesTitle"),
            bookTitle = obj.optStringSafe("bookTitle"),
            bookNumberLabel = obj.optStringSafe("bookNumberLabel"),
            isNsfw = obj.optBoolean("isNsfw", false),
            width = obj.optInt("width", 0).coerceAtLeast(0),
            height = obj.optInt("height", 0).coerceAtLeast(0),
            mimeType = obj.optStringSafe("mimeType").ifBlank { "image/jpeg" },
            sourceAvailable = obj.optBoolean("sourceAvailable", false),
            thumbnailUrl = obj.optStringSafe("thumbnailUrl").ifBlank { "/api/v1/page-favorites/$id/thumbnail" },
            imageUrl = obj.optStringSafe("imageUrl").ifBlank { "/api/v1/page-favorites/$id/image" },
            downloadUrl = obj.optStringSafe("downloadUrl").ifBlank { "/api/v1/page-favorites/$id/image?download=1" },
            createdAt = obj.optStringSafe("createdAt"),
        )
    }

    private fun parseAuthors(arr: JSONArray?): List<MihonAuthor> {
        if (arr == null || arr.length() == 0) return emptyList()
        val seen = LinkedHashSet<String>()
        val out = ArrayList<MihonAuthor>(arr.length())
        for (i in 0 until arr.length()) {
            val item = arr.optJSONObject(i) ?: continue
            val name = item.optStringSafe("name")
            if (name.isNotEmpty() && seen.add(name)) {
                out.add(MihonAuthor(name = name, role = item.optStringSafe("role")))
            }
        }
        return out
    }

    private fun parseStringList(arr: JSONArray?): List<String> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<String>(arr.length())
        for (i in 0 until arr.length()) {
            val raw = arr.opt(i)
            if (raw != null && raw != JSONObject.NULL) {
                val s = raw.toString().trim()
                if (s.isNotEmpty()) out.add(s)
            }
        }
        return out
    }

    companion object {
        const val DEFAULT_DETAIL_BOOKS_LIMIT = 200
        private const val MAX_JSON_BYTES = 8 * 1024 * 1024
        private const val MAX_IMAGE_BYTES = 32 * 1024 * 1024
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
    }
}

private fun JSONObject.optStringSafe(key: String): String {
    val raw = opt(key)
    if (raw == null || raw == JSONObject.NULL) return ""
    return raw.toString().trim()
}
