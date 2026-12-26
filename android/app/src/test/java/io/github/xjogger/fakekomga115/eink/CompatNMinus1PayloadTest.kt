package io.github.xjogger.fakekomga115.eink

import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.einkOffloadPageImagePath
import io.github.xjogger.fakekomga115.reader.data.parseReadingDirectionHint
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAntiMoire
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAvailability
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadDither
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadFit
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResampler
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResponseMeta
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadSharpen
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.model.ServerAuthCapabilities
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.resolveEinkOffloadAvailability
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File
import java.nio.charset.StandardCharsets
import java.security.MessageDigest

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26])
class CompatNMinus1PayloadTest {
    private val origin = ServerOrigin.parse("https://compat-test.example.com")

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

    private fun locateCompatContractsDir(): File {
        var dir: File? = File(".").canonicalFile
        repeat(8) {
            val current = dir ?: return@repeat
            val candidate = File(current, "tests/contracts/compat_n_minus_1")
            if (File(candidate, "schema_manifest.json").isFile) {
                return candidate
            }
            dir = current.parentFile
        }
        error("Unable to locate tests/contracts/compat_n_minus_1 from cwd=${File(".").canonicalPath}")
    }

    private fun sha256Hex(bytes: ByteArray): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
        val sb = StringBuilder(digest.size * 2)
        for (b in digest) {
            val v = b.toInt() and 0xFF
            sb.append(HEX_DIGITS[v ushr 4])
            sb.append(HEX_DIGITS[v and 0x0F])
        }
        return sb.toString()
    }

    private fun loadFixtureJson(fileName: String): JSONObject {
        val file = File(locateCompatContractsDir(), fileName)
        val rawBytes = file.readBytes()
        assertTrue("$fileName must end with trailing newline", rawBytes.isNotEmpty() && rawBytes.last() == '\n'.code.toByte())
        return JSONObject(String(rawBytes, StandardCharsets.UTF_8))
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
        body: String,
        headers: Map<String, String> = emptyMap(),
    ): Response {
        val builder = Response.Builder()
            .request(request)
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message(if (code in 200..299) "OK" else "ERR")
            .body(body.toResponseBody("application/json".toMediaType()))
        for ((k, v) in headers) {
            builder.header(k, v)
        }
        return builder.build()
    }

    @Test
    fun manifestIntegrityMatchesAllGoldenFilesSha256AndTrailingNewline() {
        val dir = locateCompatContractsDir()
        val manifestFile = File(dir, "schema_manifest.json")
        val manifestBytes = manifestFile.readBytes()
        assertTrue("schema_manifest.json must end with trailing newline", manifestBytes.isNotEmpty() && manifestBytes.last() == '\n'.code.toByte())

        val manifest = JSONObject(String(manifestBytes, StandardCharsets.UTF_8))
        assertEquals("v1.0", manifest.getString("contractVersion"))
        assertEquals("v4.10.0", manifest.getString("frozenFromBaseline"))
        val policy = manifest.getJSONObject("policy")
        assertEquals("tolerant_decode", policy.getString("responses"))
        assertEquals("strict_emit", policy.getString("requests"))

        val filesObj = manifest.getJSONObject("files")
        val diskGolden = dir.listFiles()
            ?.filter { it.isFile && it.name.endsWith(".golden.json") }
            ?.map { it.name }
            ?.sorted()
            .orEmpty()
        assertEquals(6, diskGolden.size)

        val manifestKeys = ArrayList<String>()
        val iter = filesObj.keys()
        while (iter.hasNext()) {
            manifestKeys.add(iter.next())
        }
        manifestKeys.sort()
        assertEquals(diskGolden, manifestKeys)

        for (fileName in diskGolden) {
            val file = File(dir, fileName)
            val bytes = file.readBytes()
            assertTrue("$fileName must end with trailing newline", bytes.isNotEmpty() && bytes.last() == '\n'.code.toByte())
            val actualSha = sha256Hex(bytes)
            assertEquals("SHA-256 mismatch for $fileName", filesObj.getString(fileName), actualSha)
            // Confirm valid JSON object
            assertNotNull(JSONObject(String(bytes, StandardCharsets.UTF_8)))
        }
    }

    @Test
    fun shelfSeriesAndBooksTolerantDecodeAcrossLegacyBaselineAndFuture() = runBlocking {
        val fixture = loadFixtureJson("shelf_series_and_books_page.golden.json")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=compat-shelf; Path=/")

        data class VariantExpectation(
            val key: String,
            val wantLibProvider: String,
            val wantSeriesTitle: String,
            val wantBooksCount: Int,
            val wantBookTitle: String,
            val wantBookPages: Int,
            val wantResumePage: Int,
            val wantDirection: ReadingMode?,
        )

        val variants = listOf(
            VariantExpectation(
                key = "v4_10_baseline",
                wantLibProvider = "local",
                wantSeriesTitle = "Sample Adventure Complete",
                wantBooksCount = 12,
                wantBookTitle = "Volume 01",
                wantBookPages = 180,
                wantResumePage = 42,
                wantDirection = ReadingMode.RIGHT_TO_LEFT,
            ),
            VariantExpectation(
                key = "v4_9_legacy_minimal",
                wantLibProvider = "",
                wantSeriesTitle = "Legacy Minimal Series",
                wantBooksCount = 3,
                wantBookTitle = "Legacy Vol 01",
                wantBookPages = 96,
                wantResumePage = 15,
                wantDirection = null,
            ),
            VariantExpectation(
                key = "v5_future_extended",
                wantLibProvider = "future_cloud_v9",
                wantSeriesTitle = "Future Horizon Definitive",
                wantBooksCount = 24,
                wantBookTitle = "Future Volume 01",
                wantBookPages = 210,
                wantResumePage = 77,
                wantDirection = null,
            ),
        )

        for (tc in variants) {
            val variantObj = fixture.getJSONObject(tc.key)
            val recorded = ArrayList<RecordedCall>()
            val client = buildClient(recorded) { req, _ ->
                when (req.url.encodedPath) {
                    "/api/v1/libraries" -> jsonResponse(req, 200, variantObj.getJSONArray("libraries").toString())
                    "/admin/api/bookshelf/series" -> jsonResponse(req, 200, variantObj.getJSONObject("seriesPage").toString())
                    "/api/v1/series/0SER000000001/books" -> jsonResponse(req, 200, variantObj.getJSONObject("booksPage").toString())
                    "/api/v1/books" -> jsonResponse(req, 200, variantObj.getJSONObject("continueReadingPage").toString())
                    else -> jsonResponse(req, 404, """{"error":"NOT_FOUND"}""")
                }
            }
            val api = EinkBookshelfApi(
                origin = origin,
                deviceId = "dev-compat-01",
                userIdProvider = { "u_compat_reader" },
                httpClient = client,
            )

            val libs = api.libraries()
            assertTrue("${tc.key} libraries must not be empty", libs.isNotEmpty())
            assertEquals("0LIB000000001", libs[0].id)
            assertEquals(tc.wantLibProvider, libs[0].providerType)

            val seriesPage = api.librarySeries(EinkSeriesSort.LAST_MODIFIED, page = 0, size = 20)
            assertEquals(1, seriesPage.content.size)
            assertEquals("0SER000000001", seriesPage.content[0].id)
            assertEquals(tc.wantSeriesTitle, seriesPage.content[0].title)
            assertEquals(tc.wantBooksCount, seriesPage.content[0].booksCount)

            val recentPage = api.recentSeries(page = 0, size = 20)
            assertEquals(tc.wantSeriesTitle, recentPage.content[0].title)

            val booksPage = api.seriesBooks("0SER000000001", page = 0, size = 20)
            assertEquals(1, booksPage.content.size)
            val book = booksPage.content[0]
            assertEquals("0BOK000000001", book.id)
            assertEquals(tc.wantBookTitle, book.title)
            assertEquals(tc.wantBookPages, book.pagesCount)
            assertEquals("/api/v1/books/0BOK000000001/file", book.fileDownloadUrl)
            assertFalse("${tc.key} DIVINA/future comic must not crash or misclassify as DRM EPUB", book.isDrmEpub)

            val continuePage = api.continueReadingBooks(page = 0, size = 10)
            assertEquals(1, continuePage.content.size)
            assertEquals(tc.wantResumePage, continuePage.content[0].resumePage)

            val rawSeriesMeta = variantObj.getJSONObject("seriesPage")
                .getJSONArray("content")
                .getJSONObject(0)
                .getJSONObject("metadata")
            val dir = SeriesReadingDirection.fromMetadata(
                metadata = rawSeriesMeta,
                explicitDirectionSupported = true,
            )
            assertEquals("${tc.key} SeriesReadingDirection.serverMode", tc.wantDirection, dir.serverMode)
            assertEquals(
                ReadingMode.RIGHT_TO_LEFT,
                dir.resolve(ReaderConfigSnapshot(), inferredWebtoon = false),
            )
        }
    }

    @Test
    fun einkOffloadRev2TolerantDecodeAcrossRev1Rev2AndFutureRev3() = runBlocking {
        val fixture = loadFixtureJson("eink_offload_rev2.golden.json")

        suspend fun fetchStatusFor(variantKey: String): Pair<EinkAuthStatus, JSONObject> {
            val variantObj = fixture.getJSONObject(variantKey)
            val authStatusJson = variantObj.getJSONObject("authStatus")
            val client = buildClient(ArrayList()) { req, _ ->
                if (req.url.encodedPath == "/admin/api/auth/status") {
                    jsonResponse(req, 200, authStatusJson.toString())
                } else {
                    jsonResponse(req, 404, "{}")
                }
            }
            val api = EinkBookshelfApi(
                origin = origin,
                deviceId = "dev-compat-01",
                userIdProvider = { "u_compat_reader" },
                httpClient = client,
            )
            return api.authStatus() to variantObj
        }

        // 1. v4.10 baseline (pipeline_rev=2)
        val (baselineStatus, baselineVariant) = fetchStatusFor("v4_10_baseline")
        val baselineCaps = checkNotNull(baselineStatus.einkOffloadCapabilities)
        assertTrue(baselineStatus.authenticated)
        assertTrue(baselineCaps.isSupportedAndEnabled)
        assertEquals(2, baselineCaps.pipelineRev)
        assertTrue(baselineCaps.supportsScaleAdaptivePipeline)
        assertTrue(baselineCaps.supportsDither(EinkOffloadDither.ATKINSON16))
        assertTrue(baselineCaps.supportsResampler(EinkOffloadResampler.SPLINE36))
        assertEquals(3200, baselineCaps.maxEdge)
        assertEquals(40_000_000L, baselineCaps.maxPixels)
        assertEquals(EinkOffloadAvailability.AVAILABLE, resolveEinkOffloadAvailability(baselineCaps))

        val baselineFallbackHeaders = baselineVariant.getJSONObject("fallbackHeaders")
        val fallbackMeta = EinkOffloadResponseMeta.fromHeaders { name ->
            if (baselineFallbackHeaders.has(name)) baselineFallbackHeaders.getString(name) else null
        }
        assertTrue(fallbackMeta.fallback)
        assertFalse(fallbackMeta.isCacheableOffloadResult)
        assertEquals(EinkOffloadAppliedOps.NONE, fallbackMeta.appliedOps)

        // 2. v4.9 legacy (pipeline_rev omitted -> defaults to 1, lacks atkinson16 & bilinear/spline36)
        val (legacyStatus, _) = fetchStatusFor("v4_9_legacy_rev1")
        val legacyCaps = checkNotNull(legacyStatus.einkOffloadCapabilities)
        assertTrue(legacyCaps.isSupportedAndEnabled)
        assertEquals(1, legacyCaps.pipelineRev)
        assertFalse(legacyCaps.supportsScaleAdaptivePipeline)
        assertFalse(legacyCaps.supportsDither(EinkOffloadDither.ATKINSON16))
        assertFalse(legacyCaps.supportsResampler(EinkOffloadResampler.BILINEAR))
        assertFalse(legacyCaps.supportsResampler(EinkOffloadResampler.SPLINE36))
        assertEquals(EinkOffloadAvailability.AVAILABLE, resolveEinkOffloadAvailability(legacyCaps))

        // 3. v5 future rev3 extended (unknown presets, formats, resamplers, dithers, nested objects)
        val (futureStatus, futureVariant) = fetchStatusFor("v5_future_rev3_extended")
        val futureCaps = checkNotNull(futureStatus.einkOffloadCapabilities)
        assertTrue(futureCaps.isSupportedAndEnabled)
        assertEquals(3, futureCaps.pipelineRev)
        assertTrue(futureCaps.supportsScaleAdaptivePipeline)
        assertTrue(futureCaps.presets.contains("future_hdr_eink"))
        assertTrue(futureCaps.formats.contains("jxl"))
        assertTrue(futureCaps.supportsPreset(EinkOffloadPreset.CRISP_BW))
        assertTrue(futureCaps.supportsDither(EinkOffloadDither.ATKINSON16))

        val serverCaps = ServerAuthCapabilities.fromAuthStatusJson(futureVariant.getJSONObject("authStatus"))
        assertTrue(serverCaps.authenticated)
        assertTrue(serverCaps.koreaderSettings)
        assertEquals(3, serverCaps.einkOffload?.pipelineRev)

        // Future config JSON with unknown enums + out-of-range values safely clamps and falls back
        val parsedFutureCfg = EinkOffloadConfig.fromJson(futureVariant.getJSONObject("futureConfigJson"))
        assertTrue(parsedFutureCfg.enabled)
        assertEquals(EinkOffloadPreset.BALANCED, parsedFutureCfg.preset)
        assertEquals(EinkOffloadConfig.MAX_DESCREEN, parsedFutureCfg.descreen)
        assertEquals(EinkOffloadConfig.MAX_USM, parsedFutureCfg.usm)
        assertNull("unknown resample must be dropped", parsedFutureCfg.resample)
        assertNull("unknown dither must be dropped", parsedFutureCfg.dither)
        assertNull("unknown antiMoire must be dropped", parsedFutureCfg.antiMoire)
        assertNull("unknown sharpen must be dropped", parsedFutureCfg.sharpen)
        assertFalse("gray=true must force antiRainbow=false", parsedFutureCfg.antiRainbow)

        // Future X-MA-Applied-Ops token ("future_superres") safely ignored while known tokens parse
        val futureHeaders = futureVariant.getJSONObject("offloadHeaders")
        val futureMeta = EinkOffloadResponseMeta.fromHeaders { name ->
            if (futureHeaders.has(name)) futureHeaders.getString(name) else null
        }
        assertFalse(futureMeta.fallback)
        assertTrue(futureMeta.isCacheableOffloadResult)
        assertTrue(futureMeta.appliedOps.cropped)
        assertTrue(futureMeta.appliedOps.filtered)
        assertTrue(futureMeta.appliedOps.fitted)
        assertFalse(futureMeta.appliedOps.dithered)
        assertEquals("future_hdr_eink", futureMeta.preset)
    }

    @Test
    fun enumParsersSafelyFallbackOnUnknownFutureWireValues() {
        val shelfFixture = loadFixtureJson("shelf_series_and_books_page.golden.json")
        val futureSort = shelfFixture.getJSONObject("v5_future_extended").getString("futureSortParam")

        assertEquals(EinkSeriesSort.LAST_MODIFIED, EinkSeriesSort.fromParam(futureSort))
        assertEquals(EinkSeriesSort.LAST_MODIFIED, EinkSeriesSort.fromParam(null))
        assertEquals(EinkOffloadPreset.BALANCED, EinkOffloadPreset.fromWire("future_hdr_eink"))
        assertEquals(EinkOffloadFit.CONTAIN, EinkOffloadFit.fromWire("future_fill_mode"))
        assertNull(EinkOffloadResampler.fromWireOrNull("future_lanczos5"))
        assertNull(EinkOffloadDither.fromWireOrNull("future_blue_noise16"))
        assertNull(EinkOffloadAntiMoire.fromWireOrNull("future_ai_moire"))
        assertNull(EinkOffloadSharpen.fromWireOrNull("future_edge"))
        assertEquals(ReadingMode.DEFAULT, ReadingMode.fromStored("SCROLL_3D_FUTURE"))
        assertEquals(SpreadCombineMode.AUTO, SpreadCombineMode.fromStored("TRIPLE_FUTURE"))
        assertEquals(ReaderBackground.BLACK, ReaderBackground.fromStored("SEPIA_FUTURE"))
        assertEquals(TapLayout.DEFAULT, TapLayout.fromStored("HEX_FUTURE"))
        assertNull(parseReadingDirectionHint("DIAGONAL_FUTURE"))
    }

    @Test
    fun bookPagesAndReadProgressTolerantDecodeViaReaderApi() = runBlocking {
        val manifestFixture = loadFixtureJson("book_manifest.golden.json")
        val progressFixture = loadFixtureJson("read_progress.golden.json")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=compat-reader-tok; Path=/")

        data class VariantCase(
            val key: String,
            val wantWidth: Int?,
            val wantDirectionHint: ReadingMode?,
            val wantResumePage: Int,
            val wantBookDirectionHint: ReadingMode?,
        )
        val cases = listOf(
            VariantCase("v4_10_baseline", 1200, ReadingMode.RIGHT_TO_LEFT, 42, ReadingMode.RIGHT_TO_LEFT),
            VariantCase("v4_9_legacy_minimal", null, null, 19, null),
            VariantCase("v5_future_extended", 1600, null, 77, null),
        )

        for (tc in cases) {
            val bmVariant = manifestFixture.getJSONObject(tc.key)
            val rpVariant = progressFixture.getJSONObject(tc.key)
            val pageHeadersObj = bmVariant.getJSONObject("headers")
            val pageHeaders = LinkedHashMap<String, String>()
            val hk = pageHeadersObj.keys()
            while (hk.hasNext()) {
                val key = hk.next()
                pageHeaders[key] = pageHeadersObj.getString(key)
            }

            val client = buildClient(ArrayList()) { req, _ ->
                when (req.url.encodedPath) {
                    "/api/v1/users/me" -> jsonResponse(req, 200, """{"id":"u_compat_reader","roles":["USER"]}""")
                    "/api/v1/books/0BOK000000001/pages" -> jsonResponse(
                        req,
                        200,
                        bmVariant.getJSONArray("pages").toString(),
                        headers = pageHeaders,
                    )
                    "/api/v1/books/0BOK000000001" -> jsonResponse(
                        req,
                        200,
                        rpVariant.getJSONObject("bookWithReadProgress").toString(),
                    )
                    else -> jsonResponse(req, 404, """{"error":"NOT_FOUND"}""")
                }
            }

            val readerApi = ReaderApi(
                session = ReaderPreferences.Session(origin, false),
                deviceId = "dev-compat-01",
                foregroundClient = client,
            )
            readerApi.identify()

            val pagesResp = readerApi.pages("0BOK000000001")
            assertEquals("${tc.key} pages count", 2, pagesResp.pages.size)
            assertEquals(1, pagesResp.pages[0].number)
            assertEquals(2, pagesResp.pages[1].number)
            assertEquals(tc.wantWidth, pagesResp.pages[0].initialSize?.width)
            assertEquals(tc.wantDirectionHint, pagesResp.readingDirectionHint)

            val book = readerApi.book("0BOK000000001")
            assertEquals("0BOK000000001", book.id)
            assertEquals("0SER000000001", book.seriesId)
            assertEquals(tc.wantResumePage, book.resumePage)
            assertEquals(tc.wantBookDirectionHint, book.readingDirectionHint)

            // Direct ReaderBook constructor check against read_progress fixture
            val directBook = ReaderBook(rpVariant.getJSONObject("bookWithReadProgress"), origin = origin)
            assertEquals(tc.wantResumePage, directBook.resumePage)
        }
    }

    @Test
    fun strictOutgoingRequestsForShelfOffloadAndReadProgress() = runBlocking {
        val shelfFixture = loadFixtureJson("shelf_series_and_books_page.golden.json")
        val progressFixture = loadFixtureJson("read_progress.golden.json")
        val offloadFixture = loadFixtureJson("eink_offload_rev2.golden.json")

        val shelfContract = shelfFixture.getJSONObject("strictRequestContract")
        val allowedShelfQueryKeys = jsonArrayToSet(shelfContract.getJSONArray("bookshelfSeriesAllowedQueryParams"))
        val allowedContinueKeys = jsonArrayToSet(shelfContract.getJSONArray("continueReadingAllowedQueryParams"))
        val patchContract = progressFixture.getJSONObject("strictRequestContract").getJSONObject("patchReadProgress")
        val allowedPatchBodyKeys = jsonArrayToSet(patchContract.getJSONArray("allowedBodyFields"))
        val orderRegex = Regex(progressFixture.getJSONObject("headers").getString("orderPattern"))
        val offloadContract = offloadFixture.getJSONObject("strictRequestContract")
        val allowedOffloadQueryKeys = jsonArrayToSet(offloadContract.getJSONArray("allowedQueryParams"))

        PlatformCookieStore.setCookie(origin.url, "fk115_session=compat-strict; Path=/")
        val recorded = ArrayList<RecordedCall>()
        val client = buildClient(recorded) { req, _ ->
            when {
                req.url.encodedPath == "/api/v1/users/me" ->
                    jsonResponse(req, 200, """{"id":"u_compat_reader","roles":["USER"]}""")
                req.url.encodedPath == "/admin/api/bookshelf/series" ->
                    jsonResponse(req, 200, shelfFixture.getJSONObject("v4_10_baseline").getJSONObject("seriesPage").toString())
                req.url.encodedPath == "/api/v1/books" ->
                    jsonResponse(req, 200, shelfFixture.getJSONObject("v4_10_baseline").getJSONObject("continueReadingPage").toString())
                req.url.encodedPath == "/api/v1/client-settings/user" && req.method == "PATCH" ->
                    Response.Builder()
                        .request(req)
                        .protocol(Protocol.HTTP_1_1)
                        .code(204)
                        .message("No Content")
                        .body("".toResponseBody(null))
                        .build()
                req.url.encodedPath == "/api/v1/books/0BOK000000001/read-progress" && req.method == "PATCH" ->
                    Response.Builder()
                        .request(req)
                        .protocol(Protocol.HTTP_1_1)
                        .code(204)
                        .message("No Content")
                        .body("".toResponseBody(null))
                        .build()
                else -> jsonResponse(req, 404, """{"error":"NOT_FOUND"}""")
            }
        }

        // 1. Strict shelf GET requests
        val shelfApi = EinkBookshelfApi(
            origin = origin,
            deviceId = "dev-compat-01",
            userIdProvider = { "u_compat_reader" },
            httpClient = client,
        )
        shelfApi.librarySeries(
            sort = EinkSeriesSort.BGM_RANK,
            page = 0,
            size = 12,
            libraryId = "0LIB000000001",
            mergeBangumi = true,
            search = "adventure",
        )
        val seriesCall = recorded.last()
        assertEquals("GET", seriesCall.method)
        assertEquals("/admin/api/bookshelf/series", seriesCall.path)
        assertEquals("application/json", seriesCall.headers["Accept"])
        assertEquals("1", seriesCall.headers["X-FK115-UI"])
        assertEquals("u_compat_reader", seriesCall.headers["X-FK115-User-Id"])
        assertEquals("dev-compat-01", seriesCall.headers[ServerHttp.DEVICE_ID_HEADER])
        assertNull("GET request must not emit Origin header", seriesCall.headers["Origin"])
        for ((k, _) in seriesCall.queryNamesAndValues) {
            assertTrue("Undocumented shelf query param: $k", allowedShelfQueryKeys.contains(k))
        }
        assertTrue(seriesCall.queryNamesAndValues.contains("sort" to "bgmRank,asc"))

        shelfApi.continueReadingBooks(page = 0, size = 10)
        val continueCall = recorded.last()
        assertEquals("GET", continueCall.method)
        assertEquals("/api/v1/books", continueCall.path)
        for ((k, _) in continueCall.queryNamesAndValues) {
            assertTrue("Undocumented continue-reading query param: $k", allowedContinueKeys.contains(k))
        }
        assertTrue(continueCall.queryNamesAndValues.contains("read_status" to "IN_PROGRESS"))

        // 2. Strict PATCH client-settings save sanitizes dirty offload inputs before emit
        shelfApi.saveEinkOffloadConfig(
            EinkOffloadConfig(
                enabled = true,
                preset = EinkOffloadPreset.CRISP_BW,
                descreen = 999,
                resample = "future_invalid_kernel",
                usm = 999,
                dither = "future_invalid_dither",
                gray = true,
                antiRainbow = true,
            ),
        )
        val saveCall = recorded.last()
        assertEquals("PATCH", saveCall.method)
        assertEquals("/api/v1/client-settings/user", saveCall.path)
        assertEquals(origin.url, saveCall.headers["Origin"])
        assertEquals("u_compat_reader", saveCall.headers["X-FK115-User-Id"])
        val saveRoot = JSONObject(saveCall.body)
        val expectedGlobalKey = offloadContract.getString("clientSettingsGlobalKey")
        assertEquals(setOf(expectedGlobalKey), jsonKeysToSet(saveRoot))
        val offloadPayload = saveRoot.getJSONObject(expectedGlobalKey)
            .getJSONObject("changes")
            .getJSONObject("einkOffload")
        assertEquals("crisp_bw", offloadPayload.getString("preset"))
        assertEquals(EinkOffloadConfig.MAX_DESCREEN, offloadPayload.getInt("descreen"))
        assertEquals(EinkOffloadConfig.MAX_USM, offloadPayload.getInt("usm"))
        assertFalse("gray=true must never emit antiRainbow=true", offloadPayload.getBoolean("antiRainbow"))
        assertFalse("invalid resample must be stripped before emit", offloadPayload.has("resample"))
        assertFalse("invalid dither must be stripped before emit", offloadPayload.has("dither"))

        // 3. Strict eink=1 page query emit (no low_bw, no identity levels, rev1 downgrade)
        val rev1Caps = checkNotNull(
            EinkOffloadCapabilities.fromAuthStatusJson(
                offloadFixture.getJSONObject("v4_9_legacy_rev1").getJSONObject("authStatus"),
            ),
        )
        val rev1Req = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(
                config = ReaderConfigSnapshot(
                    einkOffload = EinkOffloadConfig(
                        enabled = true,
                        preset = EinkOffloadPreset.CRISP_BW,
                        antiMoire = EinkOffloadAntiMoire.AUTO,
                        dither = EinkOffloadDither.ATKINSON16.wireValue,
                    ),
                ),
                capabilities = rev1Caps,
                viewportWidth = 1072,
                viewportHeight = 1448,
                cropBorders = true,
            ),
        )
        val offloadPath = einkOffloadPageImagePath("0BOK000000001", 1, rev1Req)
        val queryString = offloadPath.substringAfter('?')
        val emittedParams = LinkedHashMap<String, String>()
        for (pair in queryString.split('&')) {
            val k = pair.substringBefore('=')
            val v = pair.substringAfter('=')
            assertTrue("Undocumented offload query param: $k", allowedOffloadQueryKeys.contains(k))
            emittedParams[k] = v
        }
        assertEquals("false", emittedParams["updateProgress"])
        assertEquals("1", emittedParams["eink"])
        assertEquals("crisp_bw", emittedParams["eink_preset"])
        assertNull("eink=1 request must strictly omit low_bw", emittedParams["low_bw"])
        assertNull("default levels must be omitted", emittedParams["levels"])
        assertNull("rev1 server must not receive descreen_adaptive", emittedParams["descreen_adaptive"])
        assertEquals("floyd16", emittedParams["dither"])
        assertFalse(ReaderLevelFilter.DEFAULT.enabled)

        // 4. Strict PATCH read-progress emit via ReaderApi
        val readerApi = ReaderApi(
            session = ReaderPreferences.Session(origin, false),
            deviceId = "dev-compat-01",
            foregroundClient = client,
        )
        readerApi.identify()
        val orderToken = "0123456789abcdef0123456789abcdef:4"
        readerApi.progress(
            id = "0BOK000000001",
            page = 42,
            total = 180,
            completed = false,
            progressOrder = orderToken,
        )
        val patchCall = recorded.last()
        assertEquals("PATCH", patchCall.method)
        assertEquals("/api/v1/books/0BOK000000001/read-progress", patchCall.path)
        assertEquals(origin.url, patchCall.headers["Origin"])
        assertEquals("u_compat_reader", patchCall.headers["X-FK115-User-Id"])
        val emittedOrder = patchCall.headers[ReaderApi.PROGRESS_ORDER_HEADER].orEmpty()
        assertTrue("X-FK115-Progress-Order must match contract regex", orderRegex.matches(emittedOrder))
        val patchBody = JSONObject(patchCall.body)
        assertEquals(allowedPatchBodyKeys, jsonKeysToSet(patchBody))
        assertEquals(42, patchBody.getInt("page"))
        assertFalse(patchBody.getBoolean("completed"))
    }

    private fun jsonArrayToSet(array: org.json.JSONArray): Set<String> {
        val out = LinkedHashSet<String>(array.length())
        for (i in 0 until array.length()) {
            out.add(array.getString(i))
        }
        return out
    }

    private fun jsonKeysToSet(obj: JSONObject): Set<String> {
        val out = LinkedHashSet<String>()
        val iter = obj.keys()
        while (iter.hasNext()) {
            out.add(iter.next())
        }
        return out
    }

    companion object {
        private val HEX_DIGITS = charArrayOf(
            '0', '1', '2', '3', '4', '5', '6', '7',
            '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
        )
    }
}
