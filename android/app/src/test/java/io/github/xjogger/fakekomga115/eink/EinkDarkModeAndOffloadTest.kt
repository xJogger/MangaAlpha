package io.github.xjogger.fakekomga115.eink

import android.content.ComponentName
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Color as AndroidColor
import android.graphics.RectF
import android.os.Looper
import androidx.activity.ComponentActivity
import androidx.compose.material3.ColorScheme
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.core.view.WindowCompat
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.einkOffloadPageImagePath
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAntiMoire
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAvailability
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCropRect
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadDither
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadFit
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPart
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResampler
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResponseMeta
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadSharpen
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadSubrect
import io.github.xjogger.fakekomga115.reader.model.NativeReaderSettings
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ServerAuthCapabilities
import io.github.xjogger.fakekomga115.reader.model.readEinkDarkModePref
import io.github.xjogger.fakekomga115.reader.model.resolveEinkOffloadAvailability
import io.github.xjogger.fakekomga115.reader.ui.EinkModalSheet
import io.github.xjogger.fakekomga115.reader.ui.EinkOffloadSettingsPanel
import io.github.xjogger.fakekomga115.reader.ui.ReaderEinkDarkColors
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.reader.ui.einkOffloadSettingBlocks
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class EinkDarkModeAndOffloadTest {
    @get:Rule(order = 0)
    val registerTestActivity = object : ExternalResource() {
        override fun before() {
            val app = RuntimeEnvironment.getApplication()
            Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(
                ComponentName(app, ComponentActivity::class.java),
            )
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @get:Rule
    val tempFolder = TemporaryFolder()

    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        PlatformCookieStore.clearAll()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.clearAll()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
    }

    // -------------------------------------------------------------------------
    // 1. Pure B&W Dark Mode (Decision D1) Persistence, Palette & Decoupling
    // -------------------------------------------------------------------------

    @Test
    fun darkModePreferencePersistsAndMatchesMainReaderPrefReader() {
        assertFalse(EinkShelfPrefs.load(app).darkMode)
        assertFalse(EinkShelfPrefs.isDarkMode(app))
        assertFalse(readEinkDarkModePref(app))

        EinkShelfPrefs.save(app, EinkShelfPrefs(darkMode = true), "https://eink.example.com")
        assertTrue(EinkShelfPrefs.load(app, "https://eink.example.com").darkMode)
        assertTrue(EinkShelfPrefs.isDarkMode(app))
        assertTrue(readEinkDarkModePref(app))

        EinkShelfPrefs.setDarkMode(app, false)
        assertFalse(EinkShelfPrefs.load(app, "https://eink.example.com").darkMode)
        assertFalse(readEinkDarkModePref(app))
    }

    @Test
    fun darkMonochromeColorSchemesContainStrictlyOpaqueBlackAndWhiteWithZeroGreyOrAlpha() {
        assertStrictlyBinaryDarkScheme("EinkMonoDarkColorScheme", EinkMonoDarkColorScheme)
        assertStrictlyBinaryDarkScheme("ReaderEinkDarkColors", ReaderEinkDarkColors)
    }

    @Test
    fun darkModeIsStrictlyDecoupledFromMangaImageInvertAndOffloadInvertParam() {
        EinkShelfPrefs.setDarkMode(app, true)
        assertTrue(EinkShelfPrefs.isDarkMode(app))

        // Enabling UI darkMode MUST NOT flip reader's invertedColors or attach invert=1 to offload URL!
        val caps = EinkOffloadCapabilities(enabled = true, version = 1)
        val snapshot = ReaderConfigSnapshot(
            invertedColors = false,
            einkOffload = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
        )
        val reqNoInvert = EinkOffloadRequest.fromReaderConfig(
            config = snapshot,
            capabilities = caps,
            viewportWidth = 1072,
            viewportHeight = 1448,
            cropBorders = true,
        )
        assertNotNull(reqNoInvert)
        assertFalse("UI darkMode must never enable manga invert=1", reqNoInvert!!.toQueryParams().any { it.first == "invert" })

        // Only explicit manga invertedColors=true emits invert=1
        val reqWithInvert = EinkOffloadRequest.fromReaderConfig(
            config = snapshot.copy(invertedColors = true),
            capabilities = caps,
            viewportWidth = 1072,
            viewportHeight = 1448,
            cropBorders = true,
        )
        assertNotNull(reqWithInvert)
        assertTrue(reqWithInvert!!.toQueryParams().contains("invert" to "1"))
    }

    @Test
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Config(sdk = [34])
    fun coverLoaderFlattensTransparentPngOntoBlackInDarkModeAndIsolatesMemoryKeys() {
        val transparentPng = ByteArrayOutputStream().apply {
            val bmp = Bitmap.createBitmap(64, 96, Bitmap.Config.ARGB_8888)
            bmp.eraseColor(AndroidColor.TRANSPARENT)
            bmp.compress(Bitmap.CompressFormat.PNG, 100, this)
            bmp.recycle()
        }.toByteArray()

        val lightDecoded = EinkCoverLoader.decodeSampledRgb565(transparentPng, 64, 96, AndroidColor.WHITE)
        val darkDecoded = EinkCoverLoader.decodeSampledRgb565(transparentPng, 64, 96, AndroidColor.BLACK)
        assertNotNull(lightDecoded)
        assertNotNull(darkDecoded)
        try {
            assertEquals(AndroidColor.WHITE, lightDecoded!!.getPixel(0, 0))
            assertEquals(AndroidColor.BLACK, darkDecoded!!.getPixel(0, 0))
        } finally {
            lightDecoded?.recycle()
            darkDecoded?.recycle()
        }

        val lightKey = EinkCoverLoader.memoryKeyFor("disk-1", 120, 170, darkBackground = false)
        val darkKey = EinkCoverLoader.memoryKeyFor("disk-1", 120, 170, darkBackground = true)
        assertNotEquals("Light and dark flattened covers must not share a memory cache key", lightKey, darkKey)
    }

    // -------------------------------------------------------------------------
    // 2. EinkOffloadConfig Query Construction & Frozen Contract v1.2 §3.2 / §5.3
    // -------------------------------------------------------------------------

    @Test
    fun defaultOffloadConfigIsDisabledAndQueryBuilderRespectsPresetsAndContractRules() {
        assertFalse("Decision C1: offload must default to OFF", EinkOffloadConfig.DEFAULT.enabled)
        assertEquals(EinkOffloadPreset.BALANCED, EinkOffloadConfig.DEFAULT.preset)

        // Balanced preset with viewport & crop
        val balanced = EinkOffloadRequest(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            viewportWidth = 1072,
            viewportHeight = 1448,
            fit = EinkOffloadFit.CONTAIN,
            crop = true,
        )
        val balancedParams = balanced.toQueryParams().toMap()
        assertEquals("1", balancedParams["eink"])
        assertEquals("balanced", balancedParams["eink_preset"])
        assertEquals("1072", balancedParams["w"])
        assertEquals("1448", balancedParams["h"])
        assertEquals("contain", balancedParams["fit"])
        assertEquals("1", balancedParams["crop"])
        assertNull("Default B&W should not emit gray=0", balancedParams["gray"])
        assertNull("B&W must never emit anti_rainbow", balancedParams["anti_rainbow"])
        assertNull("Identity gamma 1.0 must be omitted", balancedParams["gamma"])
        assertNull("Invert false must be omitted", balancedParams["invert"])

        // Crisp B&W preset + explicit overrides
        val crisp = EinkOffloadRequest(
            config = EinkOffloadConfig(
                enabled = true,
                preset = EinkOffloadPreset.CRISP_BW,
                descreen = 45,
                resample = "lanczos3",
                usm = 40,
                dither = "floyd16",
                gray = true,
                antiRainbow = true, // MUST be stripped when gray=true
            ),
            viewportWidth = 5000, // Clamped to maxEdge=3200
            viewportHeight = 1872,
            crop = true,
            part = EinkOffloadPart.RIGHT,
            rotate = 90,
            gamma = 1.25f,
            invert = true,
        )
        val crispParams = crisp.toQueryParams().toMap()
        assertEquals("crisp_bw", crispParams["eink_preset"])
        assertEquals("3200", crispParams["w"])
        assertEquals("1872", crispParams["h"])
        assertEquals("right", crispParams["part"])
        assertEquals("90", crispParams["rotate"])
        assertEquals("45", crispParams["descreen"])
        assertEquals("lanczos3", crispParams["resample"])
        assertEquals("40", crispParams["usm"])
        assertEquals("floyd16", crispParams["dither"])
        assertEquals("1.25", crispParams["gamma"])
        assertEquals("1", crispParams["invert"])
        assertNull("B&W mode must ignore anti_rainbow", crispParams["anti_rainbow"])

        // Color Kaleido mode: gray=0 + anti_rainbow=1, dither strictly omitted!
        val colorReq = EinkOffloadRequest(
            config = EinkOffloadConfig(
                enabled = true,
                preset = EinkOffloadPreset.FAST,
                gray = false,
                antiRainbow = true,
                dither = "floyd16",
            ),
            viewportWidth = 1404,
            viewportHeight = 1872,
        )
        val colorParams = colorReq.toQueryParams().toMap()
        assertEquals("fast", colorParams["eink_preset"])
        assertEquals("0", colorParams["gray"])
        assertEquals("1", colorParams["anti_rainbow"])
        assertNull("Color Kaleido mode must omit dither", colorParams["dither"])

        // Subrect takes precedence over part (Contract §3.2)
        val subrectReq = EinkOffloadRequest(
            config = EinkOffloadConfig(enabled = true),
            part = EinkOffloadPart.RIGHT,
            subrect = EinkOffloadSubrect(0f, 0.25f, 1f, 0.5f),
        )
        val subrectParams = subrectReq.toQueryParams().toMap()
        assertEquals("0,0.25,1,0.5", subrectParams["subrect"])
        assertNull("subrect is mutually exclusive with part and takes precedence", subrectParams["part"])

        // Path construction must include updateProgress=false & eink=1 and omit low_bw (Contract §3.1)
        val path = einkOffloadPageImagePath("book-7", 3, balanced)
        assertTrue(path.startsWith("/api/v1/books/book-7/pages/3?updateProgress=false"))
        assertTrue(path.contains("eink=1"))
        assertTrue(path.contains("eink_preset=balanced"))
        assertFalse("eink=1 path must not emit low_bw", path.contains("low_bw="))
    }

    @Test
    fun contract53LevelsAvoidanceOmitsLevelsWhenLocalManualLevelToggleIsDisabled() {
        // Inactive local slider values (12, 88, 46) MUST NOT leak into URL and clobber server auto_levels=1!
        val disabledNonDefaultLevels = ReaderLevelFilter(
            enabled = false,
            black = 12,
            white = 88,
            center = 46,
        )
        val reqDisabled = EinkOffloadRequest(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            levelFilter = disabledNonDefaultLevels,
        )
        assertFalse(
            "Contract §5.3: disabled local manual levels MUST omit `levels` param",
            reqDisabled.toQueryParams().any { it.first == "levels" },
        )

        // Enabled but identity default (0, 100, 50) also omits `levels`
        val enabledIdentityLevels = ReaderLevelFilter(
            enabled = true,
            black = 0,
            white = 100,
            center = 50,
        )
        val reqIdentity = EinkOffloadRequest(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            levelFilter = enabledIdentityLevels,
        )
        assertFalse(
            "Identity levels (0,100,50) must be omitted so auto_levels stays intact",
            reqIdentity.toQueryParams().any { it.first == "levels" },
        )

        // Explicitly enabled non-default manual levels emits `levels=black,white,center`
        val enabledCustomLevels = ReaderLevelFilter(
            enabled = true,
            black = 12,
            white = 88,
            center = 46,
        )
        val reqCustom = EinkOffloadRequest(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            levelFilter = enabledCustomLevels,
        )
        assertTrue(reqCustom.toQueryParams().contains("levels" to "12,88,46"))
    }

    // -------------------------------------------------------------------------
    // 3. Capabilities Parsing & Golden Contract Alignment (§1, §3.5, §4, §5.2)
    // -------------------------------------------------------------------------

    @Test
    fun authStatusCapabilitiesGoldenVectorsParseAccuratelyAndGateOffloadRequests() {
        val goldenFile = locateContractFile("auth_status_capabilities.golden.json")
        val root = JSONObject(goldenFile.readText())

        val sessionCaps = ServerAuthCapabilities.fromAuthStatusJson(root.getJSONObject("authenticatedSession"))
        assertTrue(sessionCaps.authenticated)
        assertTrue(sessionCaps.koreaderSettings)
        assertNotNull(sessionCaps.einkOffload)
        assertTrue(sessionCaps.einkOffload!!.isSupportedAndEnabled)
        assertEquals(1, sessionCaps.einkOffload!!.version)
        assertEquals(3200, sessionCaps.einkOffload!!.maxEdge)
        assertEquals(40_000_000L, sessionCaps.einkOffload!!.maxPixels)
        assertEquals(EinkOffloadAvailability.AVAILABLE, resolveEinkOffloadAvailability(sessionCaps.einkOffload))

        val disabledCaps = ServerAuthCapabilities.fromAuthStatusJson(root.getJSONObject("authenticatedOffloadDisabled"))
        assertTrue(disabledCaps.authenticated)
        assertNotNull(disabledCaps.einkOffload)
        assertFalse(disabledCaps.einkOffload!!.enabled)
        assertFalse(disabledCaps.einkOffload!!.isSupportedAndEnabled)
        assertEquals(EinkOffloadAvailability.DISABLED_BY_ADMIN, resolveEinkOffloadAvailability(disabledCaps.einkOffload))

        val unauthCaps = ServerAuthCapabilities.fromAuthStatusJson(root.getJSONObject("unauthenticated"))
        assertFalse(unauthCaps.authenticated)
        assertNull(unauthCaps.einkOffload)

        // Legacy server (< v4.9.0) missing capabilities completely
        val legacyJson = JSONObject("""{"claimed":true,"authenticated":true,"userId":"u-1","username":"old","isAdmin":false,"version":"4.8.0"}""")
        val legacyCaps = ServerAuthCapabilities.fromAuthStatusJson(legacyJson)
        assertTrue(legacyCaps.authenticated)
        assertNull(legacyCaps.einkOffload)
        assertEquals(EinkOffloadAvailability.SERVER_UNSUPPORTED, resolveEinkOffloadAvailability(legacyCaps.einkOffload))

        // Disabled or legacy server MUST NEVER emit eink=1 requests even when user toggled offload ON!
        val enabledConfig = ReaderConfigSnapshot(einkOffload = EinkOffloadConfig(enabled = true))
        assertNull(
            "Admin-disabled server must suppress eink=1 request",
            EinkOffloadRequest.fromReaderConfig(enabledConfig, disabledCaps.einkOffload, 1072, 1448, true),
        )
        assertNull(
            "Legacy server lacking capabilities must suppress eink=1 request",
            EinkOffloadRequest.fromReaderConfig(enabledConfig, legacyCaps.einkOffload, 1072, 1448, true),
        )
        assertNotNull(
            "Enabled server must build eink=1 request when user enabled offload",
            EinkOffloadRequest.fromReaderConfig(enabledConfig, sessionCaps.einkOffload, 1072, 1448, true),
        )
    }

    @Test
    fun responseHeadersAndAppliedOpsParseGoldenVectorsAndEnforceFallbackSafety() {
        // Verify presets & query golden expectedHeaders
        val presetsGolden = JSONObject(locateContractFile("offload_presets_and_query.golden.json").readText())
        val cases = presetsGolden.getJSONArray("cases")
        assertTrue(cases.length() >= 6)
        for (i in 0 until cases.length()) {
            val item = cases.getJSONObject(i)
            val headers = item.getJSONObject("expectedHeaders")
            val meta = EinkOffloadResponseMeta.fromHeaders { name ->
                if (headers.has(name)) headers.getString(name) else null
            }
            assertFalse("${item.getString("name")} must not be fallback", meta.fallback)
            assertTrue("${item.getString("name")} must be cacheable", meta.isCacheableOffloadResult)
            assertNotNull("${item.getString("name")} origSize", meta.origSize)
            assertNotNull("${item.getString("name")} cropRect", meta.cropRect)
            assertNotNull("${item.getString("name")} outSize", meta.outSize)
            if (item.getString("name") == "landscape_rotate_90") {
                assertTrue(meta.appliedOps.cropped)
                assertTrue(meta.appliedOps.rotated)
                assertTrue(meta.appliedOps.filtered)
                assertTrue(meta.appliedOps.fitted)
                assertFalse(meta.appliedOps.dithered)
                assertEquals(PageSize(240, 120), meta.origSize)
                assertEquals(EinkOffloadCropRect(140, 10, 90, 100), meta.cropRect)
                assertEquals(PageSize(200, 180), meta.outSize)
            }
            if (item.getString("name") == "kobo_bw_crisp_split_gutter") {
                assertTrue(meta.appliedOps.cropped)
                assertFalse(meta.appliedOps.rotated)
                assertTrue(meta.appliedOps.filtered)
                assertTrue(meta.appliedOps.fitted)
                assertTrue(meta.appliedOps.dithered)
                assertTrue(meta.appliedOps.skipLocalScaleAndDither)
            }
        }

        // Verify fallback golden vectors: all 5 ops MUST be false and isCacheableOffloadResult == false
        val fallbackGolden = JSONObject(locateContractFile("offload_fallback_headers.golden.json").readText())
        val fallbackCases = fallbackGolden.getJSONArray("cases")
        assertTrue(fallbackCases.length() >= 6)
        for (i in 0 until fallbackCases.length()) {
            val item = fallbackCases.getJSONObject(i)
            val headers = item.getJSONObject("requiredHeaders")
            val meta = EinkOffloadResponseMeta.fromHeaders { name ->
                if (headers.has(name)) headers.getString(name) else null
            }
            assertTrue("${item.getString("name")} must mark fallback=true", meta.fallback)
            assertFalse("${item.getString("name")} must NOT be cacheable", meta.isCacheableOffloadResult)
            assertEquals(EinkOffloadAppliedOps.NONE, meta.appliedOps)
            assertFalse(meta.appliedOps.skipLocalCropAndSlice)
            assertFalse(meta.appliedOps.skipLocalRotate)
            assertFalse(meta.appliedOps.skipLocalColorAndAntiMoire)
            assertFalse(meta.appliedOps.skipLocalScaleAndDither)
        }

        // Even if a misbehaving proxy leaves tokens in X-MA-Applied-Ops alongside Fallback: 1, fallback wins!
        val contradictory = EinkOffloadResponseMeta.fromHeaders { name ->
            when (name) {
                EinkOffloadResponseMeta.HEADER_OFFLOAD_FALLBACK -> "1"
                EinkOffloadResponseMeta.HEADER_APPLIED_OPS -> "cropped,rotated,filtered,fitted,dithered"
                else -> null
            }
        }
        assertTrue(contradictory.fallback)
        assertEquals(EinkOffloadAppliedOps.NONE, contradictory.appliedOps)
        assertFalse(contradictory.isCacheableOffloadResult)

        // Missing headers (old server) -> all 5 false & uncacheable
        val empty = EinkOffloadResponseMeta.fromHeaders { null }
        assertFalse(empty.fallback)
        assertEquals(EinkOffloadAppliedOps.NONE, empty.appliedOps)
        assertFalse(empty.isCacheableOffloadResult)

        // Contract §5.4: inverse clockwise rotation mapping from rotated display box to pre-rotation cropRect
        val crop = EinkOffloadCropRect(100, 50, 200, 400)
        // Top-right quadrant [0.5, 0, 1, 0.5] on a CW-90° rotated image maps to [0, 0, 0.5, 0.5] pre-rotation
        val mapped = crop.mapDisplayBoxToOriginalPixels(RectF(0.5f, 0f, 1f, 0.5f), clockwiseRotateDegrees = 90)
        assertEquals(100f, mapped.left, 0.01f)
        assertEquals(50f, mapped.top, 0.01f)
        assertEquals(200f, mapped.right, 0.01f)
        assertEquals(250f, mapped.bottom, 0.01f)
    }

    // -------------------------------------------------------------------------
    // 4. ReaderPageStore End-to-End Cache Key Isolation, X-MA-Orig-Size & Fallback
    // -------------------------------------------------------------------------

    @Test
    fun readerPageStoreIsolatesOffloadCacheKeysPropagatesOrigSizeAndRefusesToCacheFallback() = runBlocking {
        val requests = CopyOnWriteArrayList<String>()
        val fallbackPageHits = AtomicInteger(0)
        val balancedBytes = "BALANCED-OFFLOAD-JPEG".toByteArray()
        val crispBytes = "CRISP-OFFLOAD-PNG".toByteArray()
        val regularBytes = "REGULAR-RAW-JPEG".toByteArray()
        val fallbackOrigBytes = "FALLBACK-ORIG-BYTES".toByteArray()

        val server = LocalTestHttpServer { req ->
            requests.add("${req.method} ${req.target}")
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"u-offload","roles":["USER"]}""")
                req.path == "/admin/api/auth/status" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body(
                        """
                        {
                          "claimed": true,
                          "authenticated": true,
                          "userId": "u-offload",
                          "username": "reader",
                          "isAdmin": false,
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
                req.path == "/api/v1/books/b-1/pages/1" && req.target.contains("eink_preset=balanced") ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/jpeg")
                        .setHeader("ETag", "\"abc123-eink-11111111\"")
                        .setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                        .setHeader("X-MA-Orig-Size", "1600x2400")
                        .setHeader("X-MA-Crop-Rect", "40,50,1520,2300")
                        .setHeader("X-MA-Out-Size", "1072x1448")
                        .setHeader("X-MA-Offload-Preset", "balanced")
                        .body(balancedBytes)
                req.path == "/api/v1/books/b-1/pages/1" && req.target.contains("eink_preset=crisp_bw") ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("ETag", "\"abc123-eink-22222222\"")
                        .setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted,dithered")
                        .setHeader("X-MA-Orig-Size", "1600x2400")
                        .setHeader("X-MA-Crop-Rect", "40,50,1520,2300")
                        .setHeader("X-MA-Out-Size", "1072x1448")
                        .setHeader("X-MA-Offload-Preset", "crisp_bw")
                        .body(crispBytes)
                req.path == "/api/v1/books/b-1/pages/1" ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/jpeg")
                        .body(regularBytes)
                req.path == "/api/v1/books/b-1/pages/2" -> {
                    fallbackPageHits.incrementAndGet()
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/jpeg")
                        .setHeader("Cache-Control", "private, no-store")
                        .setHeader("X-MA-Applied-Ops", "none")
                        .setHeader("X-MA-Offload-Fallback", "1")
                        .body(fallbackOrigBytes)
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }

        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        try {
            api.identify()
            val caps = api.fetchEinkOffloadCapabilities()
            assertNotNull(caps)
            assertTrue(caps!!.isSupportedAndEnabled)

            val book = ReaderBook("b-1", "s-1", "Vol 1", "1", 1)
            val coldPage1 = ReaderPage(1, initialSize = null)
            val reqBalanced = EinkOffloadRequest(
                config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
                viewportWidth = 1072,
                viewportHeight = 1448,
            )
            val reqCrisp = EinkOffloadRequest(
                config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW),
                viewportWidth = 1072,
                viewportHeight = 1448,
            )

            // 1. Fetch balanced offload -> caches under balanced key & sets cold page.size from X-MA-Orig-Size!
            val (firstBytes, firstMeta) = store.openWithOffload(book, coldPage1, reqBalanced).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(balancedBytes, firstBytes)
            assertTrue(firstMeta.appliedOps.cropped)
            assertTrue(firstMeta.appliedOps.filtered)
            assertTrue(firstMeta.appliedOps.fitted)
            assertFalse(firstMeta.appliedOps.dithered)
            assertEquals("balanced", firstMeta.preset)
            assertEquals(PageSize(1600, 2400), coldPage1.size)
            assertTrue(store.hasCachedOffload(book, coldPage1, reqBalanced))

            // Second open with same request hits local offload cache (zero additional HTTP requests)
            val reqsAfterFirst = requests.size
            val (cachedBytes, cachedMeta) = store.openWithOffload(book, coldPage1, reqBalanced).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(balancedBytes, cachedBytes)
            assertEquals(firstMeta.appliedOps, cachedMeta.appliedOps)
            assertEquals(reqsAfterFirst, requests.size)

            // 2. Switching preset to crisp_bw misses balanced cache and fetches crisp PNG cleanly!
            val (secondBytes, secondMeta) = store.openWithOffload(book, coldPage1, reqCrisp).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(crispBytes, secondBytes)
            assertTrue(secondMeta.appliedOps.dithered)
            assertEquals("crisp_bw", secondMeta.preset)
            assertTrue(store.hasCachedOffload(book, coldPage1, reqCrisp))

            // 3. Switching offload OFF (req = null) fetches regular page, never returning offloaded bytes!
            val (regBytes, regMeta) = store.openWithOffload(book, coldPage1, null).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(regularBytes, regBytes)
            assertEquals(EinkOffloadAppliedOps.NONE, regMeta.appliedOps)

            // 4. Server returns X-MA-Offload-Fallback: 1 -> seamlessly delivers original bytes,
            //    appliedOps all false, and strictly NEVER writes to offload persistent cache!
            val page2 = ReaderPage(2, initialSize = null)
            val (fbBytes1, fbMeta1) = store.openWithOffload(book, page2, reqBalanced).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(fallbackOrigBytes, fbBytes1)
            assertTrue(fbMeta1.fallback)
            assertEquals(EinkOffloadAppliedOps.NONE, fbMeta1.appliedOps)
            assertFalse(
                "Fallback response MUST NEVER be persisted in offload cache",
                store.hasCachedOffload(book, page2, reqBalanced),
            )
            assertEquals(1, fallbackPageHits.get())

            // Next open of page 2 re-fetches from server instead of being stuck on a cached fallback!
            val (fbBytes2, _) = store.openWithOffload(book, page2, reqBalanced).use {
                it.stream.readBytes() to it.offloadMeta
            }
            assertArrayEquals(fallbackOrigBytes, fbBytes2)
            assertEquals(2, fallbackPageHits.get())
            assertFalse(store.hasCachedOffload(book, page2, reqBalanced))
        } finally {
            store.close()
            server.close()
        }
    }

    @Test
    fun nativeReaderSettingsPersistsEinkOffloadAndDisablesItOutsideEinkMode() = runBlocking {
        val patchedPayloads = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"u-set","roles":["USER"]}""")
                req.path == "/api/v1/client-settings/user/list" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body(
                        """
                        {
                          "android.reader.eink.global": {
                            "value": {
                              "einkOffload": {
                                "enabled": true,
                                "preset": "crisp_bw",
                                "descreen": 40,
                                "resample": "lanczos3",
                                "usm": 35,
                                "dither": "floyd16",
                                "gray": true
                              }
                            }
                          }
                        }
                        """.trimIndent(),
                    )
                req.path == "/api/v1/client-settings/user" && req.method == "PATCH" -> {
                    patchedPayloads.add(req.body.toString(Charsets.UTF_8))
                    LocalTestHttpServer.Response(204, "No Content")
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        try {
            api.identify()
            val einkSettings = NativeReaderSettings(api, seriesId = "s-99", einkMode = true)
            einkSettings.load()
            val snap = einkSettings.snapshot()
            assertTrue(snap.einkOffload.enabled)
            assertEquals(EinkOffloadPreset.CRISP_BW, snap.einkOffload.preset)
            assertEquals(40, snap.einkOffload.descreen)
            assertEquals(EinkOffloadResampler.LANCZOS3, snap.einkOffload.effectiveResampler())
            assertEquals(EinkOffloadDither.FLOYD16, snap.einkOffload.effectiveDither())
            assertFalse(snap.hasSeriesEinkOffload)

            // Series override takes precedence and clears back to global
            einkSettings.updateSeriesEinkOffload(EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.FAST))
            assertEquals(EinkOffloadPreset.FAST, einkSettings.snapshot(perSeriesView = true).einkOffload.preset)
            assertTrue(einkSettings.snapshot(perSeriesView = true).hasSeriesEinkOffload)
            einkSettings.clearSeriesEinkOffload()
            assertEquals(EinkOffloadPreset.CRISP_BW, einkSettings.snapshot(perSeriesView = true).einkOffload.preset)
            assertFalse(einkSettings.snapshot(perSeriesView = true).hasSeriesEinkOffload)

            // Standard mode ignores einkOffload completely
            val stdSettings = NativeReaderSettings(api, seriesId = "s-99", einkMode = false)
            stdSettings.load()
            assertFalse(stdSettings.snapshot().einkOffload.enabled)
        } finally {
            server.close()
        }
    }

    // -------------------------------------------------------------------------
    // 5. Offload Settings Panel Availability & Disabled-State UX
    // -------------------------------------------------------------------------

    @Test
    fun offloadSettingsPanelDisablesToggleWithPlainHintWhenServerUnsupportedOrAdminDisabled() {
        val capsState = androidx.compose.runtime.mutableStateOf<EinkOffloadCapabilities?>(null)
        val configState = androidx.compose.runtime.mutableStateOf(EinkOffloadConfig.DEFAULT)

        compose.setContent {
            EinkMonoTheme {
                EinkOffloadSettingsPanel(
                    config = configState.value,
                    capabilities = capsState.value,
                    onConfigChange = { configState.value = it },
                )
            }
        }
        compose.waitForIdle()

        // Legacy server (capabilities == null) -> disabled button + plain explanation
        compose.onNodeWithText("服务端能力：不支持（旧版服务端）").assertIsDisplayed()
        compose.onNodeWithText("不可用").assertIsDisplayed().assertIsNotEnabled()

        // Admin disabled (`enabled == false`) -> disabled button + admin hint
        compose.runOnIdle {
            capsState.value = EinkOffloadCapabilities(enabled = false, version = 1)
        }
        compose.waitForIdle()
        compose.onNodeWithText("服务端能力：已关闭（后台禁用）").assertIsDisplayed()
        compose.onNodeWithText("不可用").assertIsDisplayed().assertIsNotEnabled()

        // Admin enabled -> user can toggle ON and select presets / expand advanced tuning
        compose.runOnIdle {
            capsState.value = EinkOffloadCapabilities(enabled = true, version = 1)
        }
        compose.waitForIdle()
        compose.onNodeWithText("服务端能力：可用（eink_offload_v1）").assertIsDisplayed()
        compose.onNodeWithText("已关闭").assertIsDisplayed().performClick()
        compose.waitForIdle()
        assertTrue(configState.value.enabled)
        compose.onNodeWithText("平衡").assertIsDisplayed()
        compose.onNodeWithText("锐利黑白").assertIsDisplayed().performClick()
        compose.waitForIdle()
        assertEquals(EinkOffloadPreset.CRISP_BW, configState.value.preset)
        compose.onNodeWithText("极速").assertIsDisplayed()
        compose.onNodeWithText("抗摩尔纹").assertIsDisplayed()
        compose.onNodeWithText("服务端抖动").assertIsDisplayed()
        compose.onNodeWithText("线条锐化").assertIsDisplayed()
    }

    @Test
    fun einkBookshelfActivityAppliesSystemBarAppearanceForLightAndDarkModes() {
        EinkShelfPrefs.save(app, EinkShelfPrefs(darkMode = true))
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            @Suppress("DEPRECATION")
            assertEquals(AndroidColor.BLACK, activity.window.statusBarColor)
            @Suppress("DEPRECATION")
            assertEquals(AndroidColor.BLACK, activity.window.navigationBarColor)
            val insetsCtrl = WindowCompat.getInsetsController(activity.window, activity.window.decorView)
            assertFalse("Dark mode must use light status bar icons (isAppearanceLightStatusBars=false)", insetsCtrl.isAppearanceLightStatusBars)

            val handlePrefs = EinkBookshelfActivity::class.java.getDeclaredMethod(
                "handlePrefsChange",
                EinkShelfPrefs::class.java,
            ).apply { isAccessible = true }
            handlePrefs.invoke(activity, EinkShelfPrefs(darkMode = false))
            @Suppress("DEPRECATION")
            assertEquals(AndroidColor.WHITE, activity.window.statusBarColor)
            @Suppress("DEPRECATION")
            assertEquals(AndroidColor.WHITE, activity.window.navigationBarColor)
            assertTrue("Light mode must use dark status bar icons (isAppearanceLightStatusBars=true)", insetsCtrl.isAppearanceLightStatusBars)
        }
    }

    @Test
    fun kaleidoColorOffloadHonorsReaderGrayscaleToggleAndRestoresColorWhenDisabled() {
        val caps = EinkOffloadCapabilities(enabled = true, version = 1)
        val kaleido = EinkOffloadConfig(
            enabled = true,
            preset = EinkOffloadPreset.BALANCED,
            gray = false,
            antiRainbow = true,
        )
        val colorSnap = ReaderConfigSnapshot(grayscale = false, einkOffload = kaleido)
        val graySnap = colorSnap.copy(grayscale = true)

        // 1. Kaleido color mode (grayscale = false) sends gray=0 & anti_rainbow=1
        val colorReq = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(colorSnap, caps, 1072, 1448, cropBorders = true),
        )
        val colorParams = colorReq.toQueryParams().toMap()
        assertFalse(colorReq.config.gray)
        assertTrue(colorReq.config.antiRainbow)
        assertEquals("0", colorParams["gray"])
        assertEquals("1", colorParams["anti_rainbow"])

        val colorViewerSpec = checkNotNull(
            EinkOffloadViewerSpec.fromReaderConfig(einkMode = true, config = colorSnap, capabilities = caps),
        )
        assertFalse(colorViewerSpec.config.gray)
        assertTrue(colorViewerSpec.config.antiRainbow)
        val colorViewerReq = checkNotNull(colorViewerSpec.buildRequest(1072, 1448, cropBorders = true))
        assertEquals(colorReq.canonicalKey(), colorViewerReq.canonicalKey())

        // 2. Enabling reader grayscale forces gray=true, antiRainbow=false (drops gray=0 & anti_rainbow=1, changes cache key)
        val forcedGrayReq = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(graySnap, caps, 1072, 1448, cropBorders = true),
        )
        val forcedGrayParams = forcedGrayReq.toQueryParams().toMap()
        assertTrue(forcedGrayReq.config.gray)
        assertFalse(forcedGrayReq.config.antiRainbow)
        assertNull("Forced grayscale must omit gray=0 so server executes gray=1", forcedGrayParams["gray"])
        assertNull("Forced grayscale must disable anti_rainbow", forcedGrayParams["anti_rainbow"])
        assertNotEquals(
            "Grayscale override must change offload canonical cache key",
            colorReq.canonicalKey(),
            forcedGrayReq.canonicalKey(),
        )

        val forcedGrayViewerSpec = checkNotNull(
            EinkOffloadViewerSpec.fromReaderConfig(einkMode = true, config = graySnap, capabilities = caps),
        )
        assertTrue(forcedGrayViewerSpec.config.gray)
        assertFalse(forcedGrayViewerSpec.config.antiRainbow)
        assertNotEquals(colorViewerSpec, forcedGrayViewerSpec)
        val forcedGrayViewerReq = checkNotNull(forcedGrayViewerSpec.buildRequest(1072, 1448, cropBorders = true))
        assertEquals(forcedGrayReq.canonicalKey(), forcedGrayViewerReq.canonicalKey())

        // 3. compareOriginal=true must NOT force grayscale override
        val compareReq = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(graySnap, caps, 1072, 1448, cropBorders = true, compareOriginal = true),
        )
        assertFalse(compareReq.config.gray)
        assertTrue(compareReq.config.antiRainbow)
        assertEquals("0", compareReq.toQueryParams().toMap()["gray"])

        val compareViewerSpec = checkNotNull(
            EinkOffloadViewerSpec.fromReaderConfig(
                einkMode = true,
                config = graySnap,
                capabilities = caps,
                compareOriginal = true,
            ),
        )
        assertFalse(compareViewerSpec.config.gray)
        assertTrue(compareViewerSpec.config.antiRainbow)

        // 4. Toggling reader grayscale back OFF restores Kaleido color offload & original cache key
        val restoredReq = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(graySnap.copy(grayscale = false), caps, 1072, 1448, cropBorders = true),
        )
        assertEquals(colorReq.canonicalKey(), restoredReq.canonicalKey())
        assertEquals("0", restoredReq.toQueryParams().toMap()["gray"])
        assertEquals("1", restoredReq.toQueryParams().toMap()["anti_rainbow"])
    }

    @Test
    fun einkOffloadSettingBlocksWorkInsideEinkModalSheetInDarkMode() {
        val configState = androidx.compose.runtime.mutableStateOf(EinkOffloadConfig(enabled = true))
        val expanded = androidx.compose.runtime.mutableStateOf(false)
        val caps = EinkOffloadCapabilities(enabled = true, version = 1)

        compose.setContent {
            ReaderTheme(einkMode = true, einkDarkMode = true) {
                val blocks = einkOffloadSettingBlocks(
                    config = configState.value,
                    capabilities = caps,
                    advancedExpanded = expanded.value,
                    onToggleAdvancedExpanded = { expanded.value = !expanded.value },
                    onConfigChange = { configState.value = it },
                )
                EinkModalSheet(
                    onDismiss = {},
                    title = "算力卸载",
                    blocks = blocks,
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("服务端实时算力卸载").assertIsDisplayed()
        compose.onNodeWithText("平衡").assertIsDisplayed()
        compose.onNodeWithText("锐利黑白").assertIsDisplayed().performClick()
        compose.waitForIdle()
        assertEquals(EinkOffloadPreset.CRISP_BW, configState.value.preset)
    }

    @Test
    fun protocol3ABidirectionalCompatibilityHandlesLegacyV1AndScaleAdaptiveV2Servers() {
        // 1. Parsing pipeline_rev, spline36/bilinear/bicubic alias, and atkinson16.
        assertEquals(EinkOffloadResampler.CATMULLROM, EinkOffloadResampler.fromWireOrNull("bicubic"))
        assertEquals(EinkOffloadResampler.SPLINE36, EinkOffloadResampler.fromWireOrNull("spline36"))
        assertEquals(EinkOffloadResampler.BILINEAR, EinkOffloadResampler.fromWireOrNull("bilinear"))
        assertEquals(EinkOffloadDither.ATKINSON16, EinkOffloadDither.fromWireOrNull("atkinson16"))

        val legacyCaps = checkNotNull(
            EinkOffloadCapabilities.fromJson(
                JSONObject("""{"enabled":true,"version":1,"dithers":["none","floyd16","bayer16"],"resamplers":["catmullrom","mitchell","lanczos3","area"]}"""),
            ),
        )
        assertEquals(1, legacyCaps.pipelineRev)
        assertFalse(legacyCaps.supportsScaleAdaptivePipeline)
        assertFalse(legacyCaps.supportsDither(EinkOffloadDither.ATKINSON16))
        assertFalse(legacyCaps.supportsResampler(EinkOffloadResampler.BILINEAR))

        val v2Caps = checkNotNull(
            EinkOffloadCapabilities.fromJson(
                JSONObject("""{"enabled":true,"version":1,"pipeline_rev":2,"dithers":["none","floyd16","atkinson16","bayer16"],"resamplers":["mitchell","catmullrom","lanczos3","spline36","bilinear","area"]}"""),
            ),
        )
        assertEquals(2, v2Caps.pipelineRev)
        assertTrue(v2Caps.supportsScaleAdaptivePipeline)
        assertTrue(v2Caps.supportsDither(EinkOffloadDither.ATKINSON16))
        assertTrue(v2Caps.supportsResampler(EinkOffloadResampler.SPLINE36))
        assertTrue(v2Caps.supportsResampler(EinkOffloadResampler.BILINEAR))

        // 2. Legacy server (pipeline_rev=1): 3A guard emits descreen=0, resample=mitchell, usm=0
        //    and downgrades atkinson16 -> floyd16!
        val autoAtkinsonCfg = EinkOffloadConfig(
            enabled = true,
            preset = EinkOffloadPreset.CRISP_BW,
            antiMoire = EinkOffloadAntiMoire.AUTO,
            sharpen = EinkOffloadSharpen.STANDARD,
            dither = EinkOffloadDither.ATKINSON16.wireValue,
        )
        val legacyReq = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(
                config = ReaderConfigSnapshot(einkOffload = autoAtkinsonCfg),
                capabilities = legacyCaps,
                viewportWidth = 1404,
                viewportHeight = 1872,
                cropBorders = true,
            ),
        )
        val legacyParams = legacyReq.toQueryParams().toMap()
        assertEquals("0", legacyParams["descreen"])
        assertEquals("mitchell", legacyParams["resample"])
        assertEquals("0", legacyParams["usm"])
        assertNull("Legacy server must not receive descreen_adaptive", legacyParams["descreen_adaptive"])
        assertEquals("floyd16", legacyParams["dither"])

        // 3. Scale-adaptive server (pipeline_rev=2): emits descreen_adaptive=1, descreen=25, usm=40, dither=atkinson16.
        val v2Req = checkNotNull(
            EinkOffloadRequest.fromReaderConfig(
                config = ReaderConfigSnapshot(einkOffload = autoAtkinsonCfg),
                capabilities = v2Caps,
                viewportWidth = 1404,
                viewportHeight = 1872,
                cropBorders = true,
            ),
        )
        val v2Params = v2Req.toQueryParams().toMap()
        assertEquals("25", v2Params["descreen"])
        assertEquals("1", v2Params["descreen_adaptive"])
        assertEquals("mitchell", v2Params["resample"])
        assertEquals("40", v2Params["usm"])
        assertEquals("atkinson16", v2Params["dither"])

        // 4. Semantic JSON round-trip and FlavorEinkHostBridge compile-time edition flag.
        val roundTripped = EinkOffloadConfig.fromJson(autoAtkinsonCfg.toJson())
        assertEquals(autoAtkinsonCfg.sanitize(), roundTripped)
        assertEquals(!BuildConfig.IS_EINK_EDITION, FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH)
    }

    // -------------------------------------------------------------------------
    // Helpers
    // -------------------------------------------------------------------------

    private fun assertStrictlyBinaryDarkScheme(name: String, scheme: ColorScheme) {
        assertEquals("$name.background must be pure black", Color.Black, scheme.background)
        assertEquals("$name.surface must be pure black", Color.Black, scheme.surface)
        assertEquals("$name.onBackground must be pure white", Color.White, scheme.onBackground)
        assertEquals("$name.onSurface must be pure white", Color.White, scheme.onSurface)
        assertEquals("$name.primary must be pure white", Color.White, scheme.primary)
        assertEquals("$name.onPrimary must be pure black", Color.Black, scheme.onPrimary)
        assertEquals("$name.outline must be pure white", Color.White, scheme.outline)
        val allColors = listOf(
            scheme.primary, scheme.onPrimary, scheme.primaryContainer, scheme.onPrimaryContainer,
            scheme.inversePrimary, scheme.secondary, scheme.onSecondary, scheme.secondaryContainer,
            scheme.onSecondaryContainer, scheme.tertiary, scheme.onTertiary, scheme.tertiaryContainer,
            scheme.onTertiaryContainer, scheme.background, scheme.onBackground, scheme.surface,
            scheme.onSurface, scheme.surfaceVariant, scheme.onSurfaceVariant, scheme.surfaceTint,
            scheme.inverseSurface, scheme.inverseOnSurface, scheme.outline, scheme.outlineVariant,
            scheme.error, scheme.onError, scheme.errorContainer, scheme.onErrorContainer, scheme.scrim,
        )
        for (c in allColors) {
            assertTrue(
                "$name color $c must be strictly opaque #000000 or #FFFFFF (zero alpha, zero grey)",
                c == Color.Black || c == Color.White,
            )
        }
    }

    private fun locateContractFile(fileName: String): File {
        val candidates = listOf(
            File("../tests/contracts/eink_offload/$fileName"),
            File("../../tests/contracts/eink_offload/$fileName"),
            File("tests/contracts/eink_offload/$fileName"),
        )
        return candidates.firstOrNull { it.isFile }
            ?: error("Unable to locate contract golden file $fileName from cwd=${File(".").absolutePath}")
    }
}
