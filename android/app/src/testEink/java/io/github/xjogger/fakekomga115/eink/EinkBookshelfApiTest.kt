package io.github.xjogger.fakekomga115.eink

import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import javax.net.ssl.SSLHandshakeException

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [23])
class EinkBookshelfApiTest {
    private val origin = ServerOrigin.parse("https://eink-test.example.com:25600")

    private data class RecordedCall(
        val method: String,
        val path: String,
        val queryNamesAndValues: List<Pair<String, String?>>,
        val headers: Map<String, String>,
        val body: String,
    )

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.clearAll()
    }

    private fun buildClient(
        recorded: MutableList<RecordedCall>,
        responder: (Request, String) -> Response,
    ): OkHttpClient = OkHttpClient.Builder()
        .addInterceptor { chain ->
            val request = chain.request()
            val bodyText = request.body?.let { body ->
                val buf = Buffer()
                body.writeTo(buf)
                buf.readUtf8()
            }.orEmpty()
            val queryPairs = ArrayList<Pair<String, String?>>()
            for (i in 0 until request.url.querySize) {
                queryPairs.add(request.url.queryParameterName(i) to request.url.queryParameterValue(i))
            }
            val headerMap = LinkedHashMap<String, String>()
            for (i in 0 until request.headers.size) {
                headerMap[request.headers.name(i)] = request.headers.value(i)
            }
            recorded.add(
                RecordedCall(
                    method = request.method,
                    path = request.url.encodedPath,
                    queryNamesAndValues = queryPairs,
                    headers = headerMap,
                    body = bodyText,
                ),
            )
            responder(request, bodyText)
        }
        .build()

    private fun jsonResponse(
        request: Request,
        code: Int,
        json: String,
        setCookie: String? = null,
    ): Response {
        val builder = Response.Builder()
            .request(request)
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message(if (code in 200..299) "OK" else "ERR")
            .body(json.toResponseBody("application/json".toMediaType()))
        if (!setCookie.isNullOrBlank()) {
            builder.addHeader("Set-Cookie", setCookie)
        }
        return builder.build()
    }

    @Test
    fun authStatusLoginAndLogoutAttachHeadersAcceptCookiesAndRequireOrigin() = runBlocking {
        val recorded = ArrayList<RecordedCall>()
        var currentUserId = ""
        val client = buildClient(recorded) { request, body ->
            when (request.url.encodedPath) {
                "/admin/api/auth/status" -> jsonResponse(
                    request,
                    200,
                    """{"claimed":true,"authenticated":false,"userId":"","username":"","isAdmin":false,"version":""}""",
                )
                "/admin/api/auth/login" -> {
                    val obj = JSONObject(body)
                    if (obj.optString("password") == "wrong") {
                        jsonResponse(request, 401, """{"code":"INVALID_CREDENTIALS","message":"用户名或密码不正确"}""")
                    } else {
                        jsonResponse(
                            request,
                            200,
                            """{"userId":"u-42","username":"reader","isAdmin":true}""",
                            setCookie = "fk115_session=tok-abc; Path=/; HttpOnly",
                        )
                    }
                }
                "/admin/api/auth/logout" -> Response.Builder()
                    .request(request)
                    .protocol(Protocol.HTTP_1_1)
                    .code(204)
                    .message("No Content")
                    .addHeader("Set-Cookie", "fk115_session=; Path=/; Max-Age=0")
                    .body("".toResponseBody(null))
                    .build()
                else -> jsonResponse(request, 404, """{"message":"not found"}""")
            }
        }
        val api = EinkBookshelfApi(
            origin = origin,
            deviceId = "dev-eink-1",
            userIdProvider = { currentUserId },
            httpClient = client,
        )

        val status = api.authStatus()
        assertTrue(status.claimed)
        assertFalse(status.authenticated)
        assertEquals("1", recorded[0].headers["X-FK115-UI"])
        assertEquals("application/json", recorded[0].headers["Accept"])
        assertEquals("dev-eink-1", recorded[0].headers[ServerHttp.DEVICE_ID_HEADER])

        // Wrong password returns EinkHttpException(401), not session-expiry EinkUnauthorizedException
        try {
            api.login("reader", "wrong")
            fail("Expected EinkHttpException for wrong password")
        } catch (err: EinkHttpException) {
            assertEquals(401, err.statusCode)
            assertEquals("用户名或密码不正确", err.serverMessage)
        }

        val login = api.login("reader", "secret")
        assertEquals("u-42", login.userId)
        assertEquals("reader", login.username)
        assertTrue(login.isAdmin)
        val loginCall = recorded[2]
        assertEquals("POST", loginCall.method)
        assertEquals(origin.url, loginCall.headers["Origin"])
        val loginJson = JSONObject(loginCall.body)
        assertEquals("reader", loginJson.getString("username"))
        assertTrue(loginJson.getBoolean("remember"))
        assertEquals("fk115_session=tok-abc", PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/libraries"))

        currentUserId = login.userId
        api.logout()
        val logoutCall = recorded[3]
        assertEquals("POST", logoutCall.method)
        assertEquals(origin.url, logoutCall.headers["Origin"])
        assertEquals("u-42", logoutCall.headers["X-FK115-User-Id"])
        assertEquals("fk115_session=tok-abc", logoutCall.headers["Cookie"])
    }

    @Test
    fun librarySeriesAllFourSortsMergeBangumiAndHomeEndpointsMatchBackendContract() = runBlocking {
        val recorded = ArrayList<RecordedCall>()
        PlatformCookieStore.setCookie(origin.url, "fk115_session=live-session; Path=/")
        val client = buildClient(recorded) { request, _ ->
            when (request.url.encodedPath) {
                "/api/v1/libraries" -> jsonResponse(
                    request,
                    200,
                    """[{"id":"lib-1","name":"国漫","providerType":"local"},{"id":"lib-u","name":"联合总库","providerType":"union"}]""",
                )
                "/admin/api/bookshelf/series" -> jsonResponse(
                    request,
                    200,
                    """
                    {
                      "content": [
                        {
                          "id": "s-1",
                          "libraryId": "lib-1",
                          "name": "Raw Name",
                          "booksCount": 12,
                          "booksReadCount": 4,
                          "booksInProgressCount": 1,
                          "oneshot": false,
                          "metadata": {"title": "精选漫画", "summary": "简介"}
                        }
                      ],
                      "totalElements": 25,
                      "totalPages": 3,
                      "number": 1,
                      "size": 9
                    }
                    """.trimIndent(),
                )
                "/api/v1/books" -> jsonResponse(
                    request,
                    200,
                    """
                    {
                      "content": [
                        {
                          "id": "b-1",
                          "seriesId": "s-1",
                          "seriesTitle": "精选漫画",
                          "name": "vol01.cbz",
                          "epubLayout": "",
                          "fileDownloadUrl": "/api/v1/books/b-1/file",
                          "metadata": {"title": "第 1 卷", "number": "1"},
                          "media": {"pagesCount": 180, "mediaProfile": "DIVINA"},
                          "readProgress": {"page": 45, "completed": false, "lastModified": "2026-01-02T03:04:05Z"}
                        }
                      ],
                      "totalElements": 1,
                      "totalPages": 1,
                      "number": 0,
                      "size": 6
                    }
                    """.trimIndent(),
                )
                else -> jsonResponse(request, 404, "{}")
            }
        }
        val api = EinkBookshelfApi(
            origin = origin,
            deviceId = "dev-eink-2",
            userIdProvider = { "u-7" },
            httpClient = client,
        )

        val libs = api.libraries()
        assertEquals(2, libs.size)
        assertEquals("lib-1", libs[0].id)
        assertEquals("国漫", libs[0].name)
        assertEquals("union", libs[1].providerType)

        val recent = api.recentSeries(page = 1, size = 9, search = "海贼")
        assertEquals(1, recent.content.size)
        assertEquals("精选漫画", recent.content[0].title)
        assertEquals(25L, recent.totalElements)
        assertEquals(3, recent.totalPages)
        assertEquals(1, recent.number)
        val recentCall = recorded[1]
        assertEquals("/admin/api/bookshelf/series", recentCall.path)
        assertTrue(recentCall.queryNamesAndValues.contains("sort" to "createdDate,desc"))
        assertTrue(recentCall.queryNamesAndValues.contains("page" to "1"))
        assertTrue(recentCall.queryNamesAndValues.contains("size" to "9"))
        assertTrue(recentCall.queryNamesAndValues.contains("search" to "海贼"))
        assertEquals("1", recentCall.headers["X-FK115-UI"])
        assertEquals("u-7", recentCall.headers["X-FK115-User-Id"])

        val cont = api.continueReadingBooks(page = 0, size = 6)
        assertEquals(1, cont.content.size)
        assertEquals(45, cont.content[0].readProgress?.page)
        val contCall = recorded[2]
        assertEquals("/api/v1/books", contCall.path)
        assertTrue(contCall.queryNamesAndValues.contains("sort" to "readDate,desc"))
        assertTrue(contCall.queryNamesAndValues.contains("read_status" to "IN_PROGRESS"))

        val expectedSorts = listOf(
            EinkSeriesSort.LAST_MODIFIED to "lastModifiedDate,desc",
            EinkSeriesSort.CREATED_DATE to "createdDate,desc",
            EinkSeriesSort.TITLE to "metadata.titleSort,asc",
            EinkSeriesSort.BGM_RANK to "bgmRank,asc",
        )
        for ((sortEnum, expectedParam) in expectedSorts) {
            api.librarySeries(
                sort = sortEnum,
                page = 0,
                size = 12,
                libraryId = "lib-1",
                mergeBangumi = true,
                search = "冒险",
            )
            val call = recorded.last()
            assertEquals("/admin/api/bookshelf/series", call.path)
            assertTrue(call.queryNamesAndValues.contains("sort" to expectedParam))
            assertTrue(call.queryNamesAndValues.contains("library_id" to "lib-1"))
            assertTrue(call.queryNamesAndValues.contains("merge_bangumi" to "1"))
            assertTrue(call.queryNamesAndValues.contains("search" to "冒险"))
            assertEquals("1", call.headers["X-FK115-UI"])
            assertEquals("u-7", call.headers["X-FK115-User-Id"])
        }
    }

    @Test
    fun collectionsReadListsHistoryAndVersionsWithLibraryFieldAndEpubClassification() = runBlocking {
        val recorded = ArrayList<RecordedCall>()
        val client = buildClient(recorded) { request, _ ->
            when (request.url.encodedPath) {
                "/api/v1/collections" -> jsonResponse(
                    request,
                    200,
                    """{"content":[{"id":"col-1","name":"必看合集","seriesIds":["s-1","s-2"]}],"totalElements":1,"totalPages":1,"number":0,"size":9}""",
                )
                "/api/v1/collections/col-1" -> jsonResponse(
                    request,
                    200,
                    """{"id":"col-1","name":"必看合集","seriesIds":["s-1","s-2"]}""",
                )
                "/api/v1/collections/col-1/series" -> jsonResponse(
                    request,
                    200,
                    """{"content":[{"id":"s-1","name":"A","booksCount":3,"metadata":{"title":"作品A"}}],"totalElements":1,"totalPages":1,"number":0,"size":9}""",
                )
                "/api/v1/readlists" -> jsonResponse(
                    request,
                    200,
                    """{"content":[{"id":"rl-1","name":"周末清单","summary":"精选","bookIds":["b-1"]}],"totalElements":1,"totalPages":1,"number":0,"size":9}""",
                )
                "/api/v1/readlists/rl-1" -> jsonResponse(
                    request,
                    200,
                    """{"id":"rl-1","name":"周末清单","summary":"精选","bookIds":["b-1"]}""",
                )
                "/api/v1/readlists/rl-1/books" -> jsonResponse(
                    request,
                    200,
                    """{"content":[{"id":"b-1","seriesId":"s-1","name":"vol1.cbz","metadata":{"title":"第1卷"},"media":{"pagesCount":100,"mediaProfile":"DIVINA"}}],"totalElements":1,"totalPages":1,"number":0,"size":9}""",
                )
                "/api/v1/books" -> jsonResponse(
                    request,
                    200,
                    """{"content":[],"totalElements":0,"totalPages":0,"number":0,"size":9}""",
                )
                "/api/v1/series/s-1" -> jsonResponse(
                    request,
                    200,
                    """{"id":"s-1","name":"S1","booksCount":5,"booksReadCount":2,"metadata":{"title":"作品一","summary":"故事简介"}}""",
                )
                "/admin/api/bookshelf/versions/s-1" -> jsonResponse(
                    request,
                    200,
                    """
                    {
                      "versions": [
                        {"id":"s-1","name":"单行本","library":"本地库","provider":"local","booksCount":10},
                        {"id":"s-2","name":"完全版","library":"115网盘","provider":"115","booksCount":8}
                      ],
                      "lastRead": {"seriesId":"s-1","bookId":"b-3","page":27,"completed":false}
                    }
                    """.trimIndent(),
                )
                "/api/v1/series/s-1/books" -> jsonResponse(
                    request,
                    200,
                    """
                    {
                      "content": [
                        {"id":"b-reflow","seriesId":"s-1","name":"novel.epub","epubLayout":"reflow","fileDownloadUrl":"/api/v1/books/b-reflow/file","metadata":{"title":"轻小说"},"media":{"pagesCount":0,"mediaProfile":"EPUB"}},
                        {"id":"b-drm","seriesId":"s-1","name":"drm.epub","epubLayout":"drm","fileDownloadUrl":"/api/v1/books/b-drm/file","metadata":{"title":"加密书"},"media":{"pagesCount":0,"mediaProfile":"EPUB"}},
                        {"id":"b-epub-zero","seriesId":"s-1","name":"zero.epub","epubLayout":"PRE_PAGINATED","metadata":{"title":"零页"},"media":{"pagesCount":0,"mediaProfile":"EPUB"}},
                        {"id":"b-epub-pre","seriesId":"s-1","name":"comic.epub","epubLayout":"PRE_PAGINATED","metadata":{"title":"固定版漫画"},"media":{"pagesCount":120,"mediaProfile":"EPUB"}},
                        {"id":"b-cold-epub","seriesId":"s-1","name":"cold.epub","epubLayout":"unknown","metadata":{"title":"冷EPUB"},"media":{"pagesCount":0,"mediaProfile":"DIVINA"}},
                        {"id":"b-cbz","seriesId":"s-1","name":"vol1.cbz","epubLayout":"","metadata":{"title":"普通漫画"},"media":{"pagesCount":0,"mediaProfile":"DIVINA"}}
                      ],
                      "totalElements": 6,
                      "totalPages": 1,
                      "number": 0,
                      "size": 12
                    }
                    """.trimIndent(),
                )
                else -> jsonResponse(request, 404, "{}")
            }
        }
        val api = EinkBookshelfApi(origin = origin, userIdProvider = { "u-1" }, httpClient = client)

        val cols = api.collections(0, 9)
        assertEquals(1, cols.content.size)
        assertEquals(listOf("s-1", "s-2"), cols.content[0].seriesIds)
        assertEquals("必看合集", api.collection("col-1").name)
        assertEquals("作品A", api.collectionSeries("col-1", 0, 9).content[0].title)

        val rls = api.readLists(0, 9)
        assertEquals("精选", rls.content[0].summary)
        assertEquals("周末清单", api.readList("rl-1").name)
        assertEquals("第1卷", api.readListBooks("rl-1", 0, 9).content[0].title)

        api.historyBooks(0, 9)
        val historyCall = recorded.last()
        assertEquals("/api/v1/books", historyCall.path)
        assertTrue(historyCall.queryNamesAndValues.contains("read_status" to "IN_PROGRESS"))
        assertTrue(historyCall.queryNamesAndValues.contains("read_status" to "READ"))

        val series = api.series("s-1")
        assertEquals("作品一", series.title)
        assertEquals("故事简介", series.summary)

        val versions = api.seriesVersions("s-1")
        assertEquals(2, versions.versions.size)
        assertEquals("本地库", versions.versions[0].library)
        assertEquals("115网盘", versions.versions[1].library)
        assertEquals("115", versions.versions[1].provider)
        assertEquals(8, versions.versions[1].booksCount)
        assertNotNull(versions.lastRead)
        assertEquals("b-3", versions.lastRead?.bookId)
        assertEquals(27, versions.lastRead?.page)

        val books = api.seriesBooks("s-1", 0, 12).content
        assertEquals(6, books.size)
        assertTrue("reflow EPUB must be detected as non-comic", books[0].isTextOrDrmEpub)
        assertFalse(books[0].isDrmEpub)
        assertTrue("DRM EPUB must be detected as non-comic", books[1].isTextOrDrmEpub)
        assertTrue(books[1].isDrmEpub)
        assertTrue("EPUB with pagesCount<=0 must be detected as non-comic", books[2].isTextOrDrmEpub)
        assertFalse("PRE_PAGINATED EPUB with pagesCount>0 is comic", books[3].isTextOrDrmEpub)
        assertFalse("Cold DIVINA EPUB must stay comic to avoid implicit unpacking", books[4].isTextOrDrmEpub)
        assertFalse("Cold CBZ/DIVINA archive must stay comic", books[5].isTextOrDrmEpub)
    }

    @Test
    fun unauthorized401ThrowsDedicatedExceptionAndUnwrapsTofuCertError() = runBlocking {
        val unauthClient = buildClient(ArrayList()) { request, _ ->
            jsonResponse(request, 401, """{"code":"UNAUTHORIZED","message":"Authentication required."}""")
        }
        val unauthApi = EinkBookshelfApi(origin = origin, httpClient = unauthClient)
        try {
            unauthApi.libraries()
            fail("Expected EinkUnauthorizedException on 401")
        } catch (_: EinkUnauthorizedException) {
            // Expected
        }

        val expectedTofu = TofuCertificateUntrustedException(
            originUrl = origin.url,
            sha256Hex = "a".repeat(64),
            subjectDn = "CN=nas.local",
            issuerDn = "CN=nas.local",
            notBeforeMs = 1700000000000L,
            notAfterMs = 1800000000000L,
            fingerprintChanged = true,
        )
        val tofuClient = OkHttpClient.Builder()
            .addInterceptor {
                throw SSLHandshakeException("untrusted").apply { initCause(expectedTofu) }
            }
            .build()
        val tofuApi = EinkBookshelfApi(origin = origin, httpClient = tofuClient)
        try {
            tofuApi.authStatus()
            fail("Expected TofuCertificateUntrustedException")
        } catch (caught: TofuCertificateUntrustedException) {
            assertEquals(expectedTofu.sha256Hex, caught.sha256Hex)
            assertTrue(caught.fingerprintChanged)
        }
    }

    @Test
    fun conflict409UserContextMismatchThrowsUnauthorizedInApiAndEpubExporter() = runBlocking {
        val mismatchClient = buildClient(ArrayList()) { request, _ ->
            jsonResponse(
                request,
                409,
                """{"error":"USER_CONTEXT_MISMATCH","message":"Active session user changed; please reload."}""",
            )
        }
        val mismatchApi = EinkBookshelfApi(origin = origin, userIdProvider = { "u-stale" }, httpClient = mismatchClient)
        try {
            mismatchApi.libraries()
            fail("Expected EinkUnauthorizedException on 409 USER_CONTEXT_MISMATCH")
        } catch (_: EinkUnauthorizedException) {
            // Expected
        }

        // Other 409 conflict codes must still surface as EinkHttpException(409)
        val otherConflictClient = buildClient(ArrayList()) { request, _ ->
            jsonResponse(request, 409, """{"code":"JOB_ALREADY_RUNNING","message":"conflict"}""")
        }
        val otherConflictApi = EinkBookshelfApi(origin = origin, httpClient = otherConflictClient)
        try {
            otherConflictApi.libraries()
            fail("Expected EinkHttpException on non-mismatch 409")
        } catch (err: EinkHttpException) {
            assertEquals(409, err.statusCode)
            assertEquals("JOB_ALREADY_RUNNING", err.errorCode)
        }

        // EinkEpubExporter.downloadEpub must also treat 409 USER_CONTEXT_MISMATCH as EinkUnauthorizedException
        val book = EinkBookItem(
            id = "b-epub-409",
            seriesId = "s-1",
            name = "novel.epub",
            title = "轻小说",
            mediaProfile = "EPUB",
            epubLayout = "reflow",
            fileDownloadUrl = "/api/v1/books/b-epub-409/file",
        )
        try {
            EinkEpubExporter.downloadEpub(
                context = RuntimeEnvironment.getApplication(),
                origin = origin,
                book = book,
                deviceId = "dev-1",
                userId = "u-stale",
                onProgress = { _, _ -> },
                httpClient = mismatchClient,
            )
            fail("Expected EinkUnauthorizedException on EPUB 409 USER_CONTEXT_MISMATCH")
        } catch (_: EinkUnauthorizedException) {
            // Expected
        }
    }

    @Test
    fun resolveSeriesPrimaryActionSupportsSameVersionAndCrossVersionResume() {
        val books = listOf(
            EinkBookItem(
                id = "b-1",
                seriesId = "s-1",
                name = "Vol01.cbz",
                title = "第 1 卷",
                pagesCount = 120,
                mediaProfile = "DIVINA",
            ),
        )

        val sameVersionVersions = EinkVersionsResponse(
            versions = listOf(
                EinkSeriesVersion(id = "s-1", name = "单行本", library = "本地库", provider = "local", booksCount = 10),
                EinkSeriesVersion(id = "s-2", name = "完全版", library = "115网盘", provider = "115", booksCount = 8),
            ),
            lastRead = EinkVersionLastRead(seriesId = "s-1", bookId = "b-3", page = 27, completed = false),
        )
        val sameAction = resolveSeriesPrimaryAction("s-1", sameVersionVersions, books)
        assertNotNull(sameAction)
        assertEquals("继续阅读（第 27 页）", sameAction!!.label)
        assertEquals("s-1", sameAction.seriesId)
        assertEquals("b-3", sameAction.bookId)
        assertEquals(27, sameAction.page)
        assertFalse(sameAction.crossVersion)

        val crossVersionVersions = EinkVersionsResponse(
            versions = sameVersionVersions.versions,
            lastRead = EinkVersionLastRead(seriesId = "s-2", bookId = "b-9", page = 55, completed = false),
        )
        val crossAction = resolveSeriesPrimaryAction("s-1", crossVersionVersions, books)
        assertNotNull(crossAction)
        assertEquals("继续最近阅读（切换版本）", crossAction!!.label)
        assertEquals("s-2", crossAction.seriesId)
        assertEquals("b-9", crossAction.bookId)
        assertEquals(55, crossAction.page)
        assertTrue(crossAction.crossVersion)

        val completedCrossVersions = EinkVersionsResponse(
            versions = sameVersionVersions.versions,
            lastRead = EinkVersionLastRead(seriesId = "s-2", bookId = "b-9", page = 120, completed = true),
        )
        val fallbackAction = resolveSeriesPrimaryAction("s-1", completedCrossVersions, books)
        assertNotNull(fallbackAction)
        assertEquals("开始阅读", fallbackAction!!.label)
        assertEquals("s-1", fallbackAction.seriesId)
        assertEquals("b-1", fallbackAction.bookId)
        assertEquals(1, fallbackAction.page)
        assertFalse(fallbackAction.crossVersion)
    }

    @Test
    fun authStatusParsesEinkOffloadCapabilitiesAndSaveConfigPatchesGlobalKey() = runBlocking {
        val recorded = ArrayList<RecordedCall>()
        PlatformCookieStore.setCookie(origin.url, "fk115_session=caps-tok; Path=/")
        val client = buildClient(recorded) { request, _ ->
            when {
                request.url.encodedPath == "/admin/api/auth/status" -> jsonResponse(
                    request,
                    200,
                    """
                    {
                      "claimed": true,
                      "authenticated": true,
                      "userId": "u-9",
                      "username": "eink-user",
                      "isAdmin": false,
                      "version": "v4.9.0",
                      "capabilities": {
                        "koreader_settings": true,
                        "eink_offload_v1": {
                          "enabled": true,
                          "version": 1,
                          "presets": ["balanced", "crisp_bw", "fast", "custom"],
                          "max_edge": 3200,
                          "max_pixels": 40000000
                        }
                      }
                    }
                    """.trimIndent(),
                )
                request.url.encodedPath == "/api/v1/client-settings/user" && request.method == "PATCH" ->
                    Response.Builder()
                        .request(request)
                        .protocol(Protocol.HTTP_1_1)
                        .code(204)
                        .message("No Content")
                        .body("".toResponseBody(null))
                        .build()
                else -> jsonResponse(request, 404, "{}")
            }
        }
        val api = EinkBookshelfApi(
            origin = origin,
            deviceId = "dev-eink-caps",
            userIdProvider = { "u-9" },
            httpClient = client,
        )

        val status = api.authStatus()
        assertTrue(status.authenticated)
        assertNotNull(status.einkOffloadCapabilities)
        assertTrue(status.einkOffloadCapabilities!!.isSupportedAndEnabled)
        assertEquals(3200, status.einkOffloadCapabilities!!.maxEdge)
        assertEquals(40_000_000L, status.einkOffloadCapabilities!!.maxPixels)

        api.saveEinkOffloadConfig(EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW))
        val patchCall = recorded.last()
        assertEquals("PATCH", patchCall.method)
        assertEquals("/api/v1/client-settings/user", patchCall.path)
        assertEquals(origin.url, patchCall.headers["Origin"])
        assertEquals("u-9", patchCall.headers["X-FK115-User-Id"])
        val payload = JSONObject(patchCall.body)
        val global = payload.getJSONObject("android.reader.eink.global")
        assertFalse(global.getBoolean("allowUnauthenticated"))
        val offload = global.getJSONObject("changes").getJSONObject("einkOffload")
        assertTrue(offload.getBoolean("enabled"))
        assertEquals("crisp_bw", offload.getString("preset"))
    }
}
