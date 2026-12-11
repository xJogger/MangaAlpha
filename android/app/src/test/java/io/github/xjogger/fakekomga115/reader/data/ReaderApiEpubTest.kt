package io.github.xjogger.fakekomga115.reader.data

import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.util.UUID

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReaderApiEpubTest {
    private lateinit var origin: ServerOrigin

    @Before
    fun setUp() {
        origin = ServerOrigin.parse("https://manga.example.com")
        PlatformCookieStore.clearAll()
    }

    @Test
    fun parses422EpubReflowDrmAndInvalidErrorsWithResolvedDownloadUrl() = runBlocking {
        val cases = listOf(
            Triple("EPUB_REFLOW_UNSUPPORTED", EpubUnsupportedCode.REFLOW, "/api/v1/books/book-reflow/file"),
            Triple("EPUB_DRM_UNSUPPORTED", EpubUnsupportedCode.DRM, "/api/v1/books/book-drm/file"),
            Triple("INVALID_EPUB", EpubUnsupportedCode.INVALID, "/api/v1/books/book-bad/file"),
        )
        for ((wireCode, expectedCode, downloadPath) in cases) {
            val api = createApi { request ->
                when (request.url.encodedPath) {
                    "/api/v1/users/me" -> response(request, 200, """{"id":"user-1"}""")
                    "/api/v1/books/b1/pages" -> response(
                        request,
                        422,
                        """{"error":"$wireCode","code":"$wireCode","message":"raw english detail","fileDownloadUrl":"$downloadPath"}""",
                    )
                    else -> response(request, 404, """{"error":"NOT_FOUND"}""")
                }
            }
            api.identify()
            val error = runCatching { api.pages("b1") }.exceptionOrNull() as? ReaderHttpError
            assertNotNull("Expected ReaderHttpError for $wireCode", error)
            error!!
            assertEquals(422, error.status)
            assertEquals(wireCode, error.code)
            assertEquals("raw english detail", error.serverMessage)
            assertEquals(downloadPath, error.fileDownloadPath)
            assertEquals("${origin.url}$downloadPath", error.fileDownloadUrl)
            val info = error.epubUnsupported
            assertNotNull("Expected structured epubUnsupported for $wireCode", info)
            assertEquals(expectedCode, info!!.code)
            assertEquals("raw english detail", info.serverMessage)
            assertEquals(downloadPath, info.fileDownloadPath)
            assertEquals("${origin.url}$downloadPath", info.fileDownloadUrl)
        }
    }

    @Test
    fun rejectsCrossOriginFileDownloadUrlIn422AndBookDto() = runBlocking {
        val api = createApi { request ->
            when (request.url.encodedPath) {
                "/api/v1/users/me" -> response(request, 200, """{"id":"user-1"}""")
                "/api/v1/books/evil-book" -> response(
                    request,
                    200,
                    """{
                        "id":"evil-book",
                        "seriesId":"s1",
                        "name":"novel.epub",
                        "epubLayout":"reflow",
                        "fileDownloadUrl":"https://evil.example.net/steal.epub"
                    }""",
                )
                "/api/v1/books/evil-book/pages" -> response(
                    request,
                    422,
                    """{"code":"EPUB_REFLOW_UNSUPPORTED","message":"reflow","fileDownloadUrl":"//evil.example.net/steal.epub"}""",
                )
                else -> response(request, 404, "{}")
            }
        }
        api.identify()
        val book = api.book("evil-book")
        assertNull(book.fileDownloadPath)
        val err = runCatching { api.pages("evil-book") }.exceptionOrNull() as ReaderHttpError
        assertNotNull(err.epubUnsupported)
        assertNull(err.fileDownloadPath)
        assertNull(err.fileDownloadUrl)
    }

    @Test
    fun parsesReadingDirectionHeaderOnColdEpubPagesAndBookDto() = runBlocking {
        val api = createApi { request ->
            when (request.url.encodedPath) {
                "/api/v1/users/me" -> response(request, 200, """{"id":"user-1"}""")
                "/api/v1/books/cold-rtl" -> response(
                    request,
                    200,
                    """{
                        "id":"cold-rtl",
                        "seriesId":"s1",
                        "name":"Vol01.epub",
                        "epubLayout":"unknown",
                        "readingDirectionHint":"",
                        "fileDownloadUrl":"/api/v1/books/cold-rtl/file",
                        "metadata":{"title":"第一卷","number":"1"}
                    }""",
                )
                "/api/v1/books/cold-rtl/pages" -> response(
                    request,
                    200,
                    """[{"number":1,"fileName":"01.jpg","mediaType":"image/jpeg","sizeBytes":1024}]""",
                    headers = mapOf(ReaderApi.READING_DIRECTION_HEADER to "rtl"),
                )
                "/api/v1/books/warm-ltr" -> response(
                    request,
                    200,
                    """{
                        "id":"warm-ltr",
                        "seriesId":"s1",
                        "name":"Vol02.kepub.epub",
                        "epubLayout":"comic",
                        "readingDirectionHint":"ltr",
                        "fileDownloadUrl":"/api/v1/books/warm-ltr/file"
                    }""",
                )
                "/api/v1/books/warm-ltr/pages" -> response(
                    request,
                    200,
                    """[{"number":1,"fileName":"01.jpg","mediaType":"image/jpeg","sizeBytes":1024}]""",
                    headers = mapOf(ReaderApi.READING_DIRECTION_HEADER to "ltr"),
                )
                else -> response(request, 404, "{}")
            }
        }
        api.identify()

        val coldBook = api.book("cold-rtl")
        assertEquals("unknown", coldBook.epubLayout)
        assertEquals("Vol01.epub", coldBook.fileName)
        assertNull(coldBook.readingDirectionHint)
        assertEquals("/api/v1/books/cold-rtl/file", coldBook.fileDownloadPath)

        val coldPages = api.pages("cold-rtl")
        assertEquals(1, coldPages.pages.size)
        assertEquals(ReadingMode.RIGHT_TO_LEFT, coldPages.readingDirectionHint)

        val warmBook = api.book("warm-ltr")
        assertEquals("comic", warmBook.epubLayout)
        assertEquals(ReadingMode.LEFT_TO_RIGHT, warmBook.readingDirectionHint)
        val warmPages = api.pages("warm-ltr")
        assertEquals(ReadingMode.LEFT_TO_RIGHT, warmPages.readingDirectionHint)
    }

    @Test
    fun parses422EpubErrorOnSinglePageImageRequest() = runBlocking {
        val api = createApi { request ->
            when (request.url.encodedPath) {
                "/api/v1/users/me" -> response(request, 200, """{"id":"user-1"}""")
                "/api/v1/books/b1/pages/1" -> response(
                    request,
                    422,
                    """{"error":"EPUB_DRM_UNSUPPORTED","code":"EPUB_DRM_UNSUPPORTED","message":"drm","fileDownloadUrl":"/api/v1/books/b1/file"}""",
                )
                else -> response(request, 404, "{}")
            }
        }
        api.identify()
        val error = runCatching {
            api.image("b1", 1, background = false, lowBw = false) { _, _ -> Unit }
        }.exceptionOrNull() as? ReaderHttpError
        assertNotNull(error)
        assertEquals(EpubUnsupportedCode.DRM, error!!.epubUnsupported?.code)
        assertEquals("/api/v1/books/b1/file", error.fileDownloadPath)
    }

    @Test
    fun downloadFileSendsSessionCookieOnlyInRemoteAndIncludesGuardInLocalMode() = runBlocking {
        val capturedCookies = mutableListOf<String>()
        val capturedUserIds = mutableListOf<String?>()
        val remoteApi = createApi(local = false) { request ->
            if (request.url.encodedPath == "/api/v1/users/me") {
                return@createApi response(request, 200, """{"id":"remote-user"}""")
            }
            capturedCookies += request.header("Cookie").orEmpty()
            capturedUserIds += request.header("X-FK115-User-Id")
            response(
                request,
                200,
                "PK-EPUB-DATA",
                headers = mapOf("Content-Disposition" to """attachment; filename="book.epub"; filename*=UTF-8''%E7%89%B9%E5%85%B8.epub"""),
            )
        }
        remoteApi.identify()
        val remotePayload = remoteApi.downloadFile("/api/v1/books/b1/file") { stream, _, disposition ->
            stream.readBytes().decodeToString() to disposition
        }
        assertEquals("PK-EPUB-DATA", remotePayload.first)
        assertTrue(remotePayload.second.orEmpty().contains("filename*=UTF-8''"))
        assertTrue(capturedCookies.single().contains("fk115_session="))
        assertTrue(!capturedCookies.single().contains(ServerHttp.GUARD))
        assertEquals("remote-user", capturedUserIds.single())

        val localOrigin = ServerOrigin.parse("http://127.0.0.1:18080")
        PlatformCookieStore.setCookie(
            localOrigin.url,
            "fk115_session=local-sess-${UUID.randomUUID()}",
        )
        PlatformCookieStore.setCookie(
            localOrigin.url,
            "${ServerHttp.GUARD}=guard-token",
        )
        val localCookies = mutableListOf<String>()
        val localClient = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            if (req.url.encodedPath == "/api/v1/users/me") {
                response(req, 200, """{"id":"local-admin"}""")
            } else {
                localCookies += req.header("Cookie").orEmpty()
                response(req, 200, "LOCAL-EPUB")
            }
        }.build()
        val localApi = ReaderApi(ReaderPreferences.Session(localOrigin, true), foregroundClient = localClient)
        localApi.identify()
        val localBytes = localApi.downloadFile("/api/v1/books/b2/file") { stream, _, _ ->
            stream.readBytes().decodeToString()
        }
        assertEquals("LOCAL-EPUB", localBytes)
        assertTrue(localCookies.single().contains("${ServerHttp.GUARD}=guard-token"))
        assertTrue(localCookies.single().contains("fk115_session="))
    }

    @Test
    fun parsesSeriesReadingDirectionLockAndPropagatesPriorityToSeriesReadingDirection() = runBlocking {
        val api = createApi { request ->
            when (request.url.encodedPath) {
                "/api/v1/users/me" -> response(request, 200, """{"id":"user-1"}""")
                "/api/v1/series/unlocked-rtl" -> response(
                    request,
                    200,
                    """{"id":"unlocked-rtl","name":"Unlocked","metadata":{"readingDirection":"RIGHT_TO_LEFT","readingDirectionLock":false}}""",
                    headers = mapOf("X-FK115-Reading-Direction-Explicit" to "1"),
                )
                "/api/v1/series/locked-rtl" -> response(
                    request,
                    200,
                    """{"id":"locked-rtl","name":"Locked","metadata":{"readingDirection":"RIGHT_TO_LEFT","readingDirectionLock":true}}""",
                    headers = mapOf("X-FK115-Reading-Direction-Explicit" to "1"),
                )
                else -> response(request, 404, "{}")
            }
        }
        api.identify()

        val unlocked = api.series("unlocked-rtl")
        assertTrue(unlocked.explicitDirectionSupported)
        assertTrue(!unlocked.readingDirectionLock)
        val unlockedDir = SeriesReadingDirection.fromMetadata(
            metadata = unlocked.data.getJSONObject("metadata"),
            explicitDirectionSupported = unlocked.explicitDirectionSupported,
            readingDirectionLock = unlocked.readingDirectionLock,
        )
        assertEquals(
            ReadingMode.LEFT_TO_RIGHT,
            unlockedDir.resolve(ReaderConfigSnapshot(), inferredWebtoon = false, bookHint = ReadingMode.LEFT_TO_RIGHT),
        )

        val locked = api.series("locked-rtl")
        assertTrue(locked.explicitDirectionSupported)
        assertTrue(locked.readingDirectionLock)
        val lockedDir = SeriesReadingDirection.fromMetadata(
            metadata = locked.data.getJSONObject("metadata"),
            explicitDirectionSupported = locked.explicitDirectionSupported,
            readingDirectionLock = locked.readingDirectionLock,
        )
        assertEquals(
            ReadingMode.RIGHT_TO_LEFT,
            lockedDir.resolve(ReaderConfigSnapshot(), inferredWebtoon = false, bookHint = ReadingMode.LEFT_TO_RIGHT),
        )
    }

    private fun createApi(local: Boolean = false, handler: (Request) -> Response): ReaderApi {
        val cookieValue = "fk115_session=test-${UUID.randomUUID()}"
        PlatformCookieStore.setCookie(origin.url, cookieValue)
        PlatformCookieStore.setCookie(origin.url, "${ServerHttp.GUARD}=should-strip-in-remote")
        val client = OkHttpClient.Builder().addInterceptor { handler(it.request()) }.build()
        return ReaderApi(ReaderPreferences.Session(origin, local), foregroundClient = client)
    }

    private fun response(
        request: Request,
        code: Int,
        body: String,
        headers: Map<String, String> = emptyMap(),
    ): Response {
        val builder = Response.Builder()
            .request(request)
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message("Fixture")
            .body(body.toResponseBody())
        headers.forEach { (k, v) -> builder.header(k, v) }
        return builder.build()
    }
}
