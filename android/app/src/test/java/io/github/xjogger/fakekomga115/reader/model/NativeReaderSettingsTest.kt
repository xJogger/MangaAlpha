package io.github.xjogger.fakekomga115.reader.model

import android.content.Context
import android.os.Looper
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.reader.ui.WaterRippleMode
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NativeReaderSettingsTest {
    private lateinit var api: ReaderApi
    private val settings = JSONObject()
    private val patches = mutableListOf<JSONObject>()
    private val deletedKeys = mutableListOf<String>()
    private val listRequests = AtomicInteger(0)
    @Volatile private var rejectEink = false

    @Before
    fun createApi() {
        RuntimeEnvironment.getApplication()
            .getSharedPreferences(SharedPreferencesSeriesOverrideStore.PREFS_NAME, Context.MODE_PRIVATE)
            .edit().clear().commit()
        deletedKeys.clear()
        seed("android.reader.global", """{"background":"GRAY","cropBorders":false,"mode":"LTR","flashEveryPages":2}""")
        seed("android.reader.series.series", """{"cropBordersPager":true}""")
        val client = OkHttpClient.Builder().addInterceptor { serve(it.request()) }.build()
        val origin = ServerOrigin.parse("https://manga.example.com")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=fixture-${UUID.randomUUID()}")
        api = ReaderApi(ReaderPreferences.Session(origin, false), foregroundClient = client)
        runBlocking { api.identify() }
    }

    @Test
    fun systemScalingDefaultsByModeAndExplicitFilterChoicesRoundTrip() {
        val regular = load(false)
        val eink = load(true)
        assertEquals(DownsampleFilter.MITCHELL, regular.snapshot().downsampleFilter)
        assertEquals(DownsampleFilter.OFF, eink.snapshot().downsampleFilter)

        regular.update("downsampleFilter", DownsampleFilter.OFF.name)
        eink.update("downsampleFilter", DownsampleFilter.MITCHELL.name)
        eink.update("downsampleFilter", DownsampleFilter.LANCZOS3.name, perSeries = true)
        awaitPatches(3)
        assertEquals(DownsampleFilter.OFF, load(false).snapshot().downsampleFilter)
        val savedEink = load(true)
        assertEquals(DownsampleFilter.MITCHELL, savedEink.snapshot(false).downsampleFilter)
        assertEquals(DownsampleFilter.LANCZOS3, savedEink.snapshot().downsampleFilter)
    }

    @Test
    fun waterRippleDefaultsToStandardOnlyOnSupportedDevicesInBothModes() {
        for (einkMode in listOf(false, true)) {
            assertEquals(WaterRippleMode.OFF, load(einkMode, waterRippleSupported = false).snapshot().waterRippleMode)
            assertEquals(WaterRippleMode.STANDARD, load(einkMode, waterRippleSupported = true).snapshot().waterRippleMode)
        }
    }

    @Test
    fun waterRippleWritesGoToEachModesGlobalSettingsEvenFromSeriesScope() {
        val regular = load(false, waterRippleSupported = true)
        val eink = load(true, waterRippleSupported = true)

        regular.update("waterRippleMode", WaterRippleMode.OFF, perSeries = true)
        awaitPatches(1)
        assertEquals(setOf(ReaderApi.globalKey(false)), patchKeys())

        eink.updateMany(
            mapOf("waterRippleMode" to WaterRippleMode.FAST, "downsampleFilter" to DownsampleFilter.LANCZOS3),
            perSeries = true,
        )
        awaitPatches(3)
        val seriesKey = ReaderApi.seriesKey("series", true)
        assertEquals(setOf(ReaderApi.globalKey(false), ReaderApi.globalKey(true), seriesKey), patchKeys())
        val savedSeries = JSONObject(settings.getJSONObject(seriesKey).getString("value"))
        assertFalse(savedSeries.has("waterRippleMode"))
        assertEquals(DownsampleFilter.LANCZOS3.name, savedSeries.getString("downsampleFilter"))
        assertEquals(WaterRippleMode.OFF, load(false, waterRippleSupported = true).snapshot(false).waterRippleMode)
        assertEquals(WaterRippleMode.FAST, load(true, waterRippleSupported = true).snapshot(false).waterRippleMode)
    }

    @Test
    fun legacySeriesWaterRippleIsIgnoredInBothScopes() {
        for (einkMode in listOf(false, true)) {
            seed(ReaderApi.seriesKey("series", einkMode), """{"waterRippleMode":"OFF"}""")
            seed(ReaderApi.globalKey(einkMode), """{"waterRippleMode":"unknown"}""")
            val preferences = load(einkMode, waterRippleSupported = true)

            assertEquals(WaterRippleMode.STANDARD, preferences.snapshot(true).waterRippleMode)
            assertEquals(WaterRippleMode.STANDARD, preferences.snapshot(false).waterRippleMode)
            assertFalse(preferences.hasOverride("waterRippleMode"))
            assertFalse(preferences.hasAnySeriesOverride())

            seed(ReaderApi.globalKey(einkMode), """{"waterRippleMode":"SLOW"}""")
            val saved = load(einkMode, waterRippleSupported = true)
            assertEquals(WaterRippleMode.SLOW, saved.snapshot(true).waterRippleMode)
            assertEquals(WaterRippleMode.SLOW, saved.snapshot(false).waterRippleMode)
        }
    }

    @Test
    fun defaultsAndOverridesAreIndependentAndWritesCoalesce() {
        val standard = load(false)
        assertEquals(ReaderBackground.GRAY, standard.snapshot().background)
        assertEquals(ReadingMode.LEFT_TO_RIGHT, standard.snapshot().globalMode)
        assertFalse(standard.snapshot(false).cropBordersPager)
        assertTrue(standard.snapshot().cropBordersPager)

        val eink = load(true)
        assertEquals(ReaderBackground.WHITE, eink.snapshot().background)
        assertEquals(ReadingMode.DEFAULT, eink.snapshot().globalMode)
        assertFalse(eink.snapshot().pageTransitions)
        assertEquals(5, eink.snapshot().flashEveryPages)
        assertFalse(eink.hasAnySeriesOverride())
        assertTrue(eink.snapshot().cropBordersPager)

        for (value in 1..10) eink.update("flashEveryPages", value)
        eink.update("cropBordersPager", false)
        eink.updateMany(mapOf("flashEveryPages" to 3, "cropBordersPager" to true), perSeries = true)
        assertEquals(3, eink.snapshot().flashEveryPages)
        assertEquals(10, eink.snapshot(false).flashEveryPages)
        awaitPatches(2)
        assertEquals(setOf("android.reader.eink.global", "android.reader.eink.series.series"), patchKeys())
        assertEquals(10, load(true).snapshot(false).flashEveryPages)
        assertEquals(3, load(true).snapshot().flashEveryPages)

        eink.clearSeriesOverride("cropBordersPager")
        assertFalse(eink.snapshot().cropBordersPager)
        assertFalse(eink.hasOverride("cropBordersPager"))
        awaitPatches(3)
        assertFalse(load(true).hasOverride("cropBordersPager"))

        eink.clearAllSeriesOverrides()
        awaitPatches(4)
        assertFalse(load(true).hasAnySeriesOverride())
        assertEquals(10, load(true).snapshot().flashEveryPages)
        assertEquals(2, load(false).snapshot().flashEveryPages)
        assertTrue(load(false).snapshot().cropBordersPager)

        standard.update("flashEveryPages", 8)
        awaitPatches(5)
        assertEquals(8, load(false).snapshot().flashEveryPages)
        assertEquals(10, load(true).snapshot().flashEveryPages)
    }

    @Test
    fun rejectedEinkPatchesKeepSessionEditsWithoutTouchingStandardSettings() {
        rejectEink = true
        val eink = load(true)
        val warnings = mutableListOf<Boolean>()
        eink.update("flashEveryPages", 7, onError = warnings::add)
        eink.update("cropBordersPager", false, perSeries = true, onError = warnings::add)
        awaitPatches(2)

        assertEquals(listOf(true), warnings)
        assertEquals(setOf("android.reader.eink.global", "android.reader.eink.series.series"), patchKeys())
        assertEquals(7, load(true).snapshot().flashEveryPages)
        assertFalse(load(true).snapshot().cropBordersPager)
        assertEquals(2, load(false).snapshot().flashEveryPages)
        assertTrue(load(false).snapshot().cropBordersPager)
    }

    @Test
    fun seriesDirectionOverrideTakesEffectImmediatelyOverServerMetadata() {
        val preferences = load(false)
        val direction = SeriesReadingDirection.fromMetadata(JSONObject().put("readingDirection", "RIGHT_TO_LEFT"), true)
        assertEquals(ReadingMode.DEFAULT, preferences.snapshot(perSeriesView = true).mode)
        assertEquals(ReadingMode.RIGHT_TO_LEFT, direction.resolve(preferences.snapshot(), inferredWebtoon = false))

        preferences.update("mode", ReadingMode.LEFT_TO_RIGHT.name, perSeries = true)
        assertEquals(ReadingMode.LEFT_TO_RIGHT, direction.resolve(preferences.snapshot(), inferredWebtoon = false))
        assertEquals(ReadingMode.RIGHT_TO_LEFT, direction.resolve(preferences.snapshot(), false, includeSeries = false))
        awaitPatches(1)
        assertEquals(setOf("android.reader.series.series"), patchKeys())
        assertEquals(ReadingMode.LEFT_TO_RIGHT, load(false).snapshot().seriesMode)
    }

    @Test
    fun tapLayoutsCombineHorizontalInversionWithRtlOnlyForNonDefaultPresets() {
        val menu = TapAction.MENU
        val next = TapAction.NEXT
        val previous = TapAction.PREVIOUS
        val sideLeft = TapAction.LEFT
        val sideRight = TapAction.RIGHT
        val layouts = mapOf(
            TapLayout.KINDLISH to listOf(listOf(menu, menu, menu), listOf(previous, next, next), listOf(previous, next, next)),
            TapLayout.L_SHAPED to listOf(listOf(previous, previous, previous), listOf(previous, menu, next), listOf(next, next, next)),
            TapLayout.DEFAULT to List(3) { listOf(sideLeft, menu, sideRight) },
            TapLayout.EDGE to listOf(listOf(next, menu, next), listOf(next, menu, next), listOf(next, previous, next)),
        )
        val coordinates = listOf(.16f, .5f, .84f)
        for ((layout, rows) in layouts) {
            for (rtl in listOf(false, true)) {
                for (invert in listOf(TapInvert.NONE, TapInvert.HORIZONTAL)) {
                    val mirrored = (invert == TapInvert.HORIZONTAL) xor (rtl && layout != TapLayout.DEFAULT)
                    val expected = rows.flatMap { if (mirrored) it.asReversed() else it }
                    val actual = coordinates.flatMap { y -> coordinates.map { x -> layout.action(x, y, invert, rtl) } }
                    assertEquals("$layout, rtl=$rtl, invert=$invert", expected, actual)
                }
            }
        }
        for (rtl in listOf(false, true)) {
            assertEquals(TapAction.MENU, TapLayout.EDGE.action(.665f, .2f, TapInvert.NONE, rtl))
            assertEquals(TapAction.PREVIOUS, TapLayout.EDGE.action(.665f, .8f, TapInvert.NONE, rtl))
        }
        assertEquals(TapAction.PREVIOUS, TapLayout.KINDLISH.action(.2f, .15f, TapInvert.BOTH, rtl = true))
    }

    @Test
    fun legacyDownsampleFilterMigratesLosslesslyAndRespectsEinkDefault() {
        // Direct migration mapping check for every legacy DownsampleFilter value.
        val off = migrateLegacyDownsampleFilter(DownsampleFilter.OFF)
        assertFalse(off.enabled)

        val mitchell = migrateLegacyDownsampleFilter(DownsampleFilter.MITCHELL)
        assertTrue(mitchell.enabled)
        assertEquals(ResizeInterpolationMode.MITCHELL, mitchell.interpolation)
        assertEquals(2, mitchell.interpolation.nativeCode)
        assertEquals(0, mitchell.descreen)
        assertFalse(mitchell.dotKeep)
        assertFalse(mitchell.sharpenEnabled)

        val area = migrateLegacyDownsampleFilter(DownsampleFilter.AREA)
        assertTrue(area.enabled)
        assertEquals(ResizeInterpolationMode.AREA, area.interpolation)
        assertEquals(5, area.interpolation.nativeCode)
        assertEquals(0, area.descreen)
        assertFalse(area.sharpenEnabled)

        val catmull = migrateLegacyDownsampleFilter(DownsampleFilter.CATMULL_ROM)
        assertTrue(catmull.enabled)
        assertEquals(ResizeInterpolationMode.BICUBIC, catmull.interpolation)
        assertEquals(3, catmull.interpolation.nativeCode)
        assertEquals(0, catmull.descreen)
        assertFalse(catmull.sharpenEnabled)

        val lanczos = migrateLegacyDownsampleFilter(DownsampleFilter.LANCZOS3)
        assertTrue(lanczos.enabled)
        assertEquals(ResizeInterpolationMode.LANCZOS3, lanczos.interpolation)
        assertEquals(0, lanczos.interpolation.nativeCode)
        assertEquals(0, lanczos.descreen)
        assertFalse(lanczos.sharpenEnabled)

        // Default regular mode migrates default DownsampleFilter.MITCHELL; e-ink defaults to antiMoire off.
        val regularDefault = load(false).snapshot()
        assertEquals(mitchell, regularDefault.mangaFilter.antiMoire)
        assertFalse(regularDefault.mangaFilter.hasActiveColorFilter())
        assertFalse(regularDefault.hasSeriesMangaFilter)

        val einkDefault = load(true).snapshot()
        assertFalse(einkDefault.mangaFilter.antiMoire.enabled)
        assertFalse(einkDefault.mangaFilter.hasActiveSpatialFilter())
        assertFalse(einkDefault.hasSeriesMangaFilter)

        // Stored legacy downsampleFilter migrates automatically when mangaFilter is absent.
        seed("android.reader.global", """{"downsampleFilter":"AREA"}""")
        seed("android.reader.series.series", """{"downsampleFilter":"CATMULL_ROM"}""")
        val migrated = load(false)
        assertEquals(area, migrated.snapshot(perSeriesView = false).mangaFilter.antiMoire)
        assertEquals(catmull, migrated.snapshot(perSeriesView = true).mangaFilter.antiMoire)
        assertTrue(migrated.snapshot().hasSeriesMangaFilter)
    }

    @Test
    fun sevenStandardPresetsAndEinkPresetRoundTripAndMatchGoldenFixture() {
        val golden = loadGoldenFixture()
        val goldenPresets = golden.getJSONObject("presets")
        val goldenSignatures = golden.getJSONObject("presetSignatures")

        assertEquals(7, MangaFilterPresetId.standardPresets.size)
        assertEquals(7, MangaFilterPresetId.presetsFor(einkMode = false).size)
        assertEquals(8, MangaFilterPresetId.presetsFor(einkMode = true).size)

        for (preset in MangaFilterPresetId.standardPresets) {
            val expectedJson = goldenPresets.getJSONObject(preset.wireId)
            val parsedGolden = ReaderMangaFilter.fromJson(expectedJson)
            val hasExplicitAdaptive = expectedJson.optJSONObject("antiMoire")?.has("scaleAdaptive") == true
            val expectedFilter = if (!hasExplicitAdaptive && preset == MangaFilterPresetId.STRONG_DESCREEN) {
                parsedGolden.copy(antiMoire = parsedGolden.antiMoire.copy(scaleAdaptive = false))
            } else {
                parsedGolden
            }
            assertEquals("Preset ${preset.wireId} must match golden JSON", expectedFilter, preset.filter)

            val rawGoldenSig = goldenSignatures.getString(preset.wireId)
            val expectedSignature = if (!hasExplicitAdaptive && preset == MangaFilterPresetId.STRONG_DESCREEN && !rawGoldenSig.contains(":fixed")) {
                if (rawGoldenSig.contains("|")) rawGoldenSig.replaceFirst("|", ":fixed|") else "$rawGoldenSig:fixed"
            } else {
                rawGoldenSig
            }
            assertEquals("Preset ${preset.wireId} signature must match golden", expectedSignature, preset.filter.signature())

            val roundTripped = ReaderMangaFilter.fromJson(preset.filter.toJson())
            assertEquals("Preset ${preset.wireId} JSON round-trip failed", preset.filter, roundTripped)
            assertEquals(preset, MangaFilterPresetId.match(roundTripped))
        }

        // Verify scaleAdaptive signature & preset defaults.
        assertTrue(MangaFilterPresetId.ANTI_MOIRE.filter.antiMoire.scaleAdaptive)
        assertFalse(MangaFilterPresetId.STRONG_DESCREEN.filter.antiMoire.scaleAdaptive)
        assertTrue(MangaFilterPresetId.STRONG_DESCREEN.filter.antiMoire.signature().endsWith(":fixed"))
        assertFalse(MangaFilterPresetId.ANTI_MOIRE.filter.antiMoire.signature().endsWith(":fixed"))
        val legacyWithoutAdaptive = ReaderAntiMoireFilter.fromJson(
            """{"enabled":true,"interpolation":"mitchell","descreen":25,"sharpenEnabled":true,"sharpenAmount":40}""",
        )
        assertTrue("Missing scaleAdaptive field must default to true", legacyWithoutAdaptive.scaleAdaptive)
        val explicitFixed = ReaderAntiMoireFilter.fromJson(
            """{"enabled":true,"interpolation":"mitchell","descreen":25,"scaleAdaptive":false}""",
        )
        assertFalse(explicitFixed.scaleAdaptive)
        assertTrue(explicitFixed.signature().endsWith(":fixed"))

        // Align :fixed boundary with web ReaderFilterTypes.ts: descreen==0 with active sharpen > 0 also appends :fixed.
        val sharpenOnlyFixed = ReaderAntiMoireFilter(
            enabled = true,
            interpolation = ResizeInterpolationMode.MITCHELL,
            descreen = 0,
            sharpenEnabled = true,
            sharpenAmount = 40,
            scaleAdaptive = false,
        )
        assertTrue(
            "descreen=0, sharpenEnabled=true, sharpenAmount=40, scaleAdaptive=false must append :fixed",
            sharpenOnlyFixed.signature().endsWith(":fixed"),
        )
        assertFalse(
            "descreen=0 with sharpenEnabled=false must not append :fixed",
            sharpenOnlyFixed.copy(sharpenEnabled = false).signature().endsWith(":fixed"),
        )
        assertFalse(
            "descreen=0 with sharpenAmount=0 must not append :fixed",
            sharpenOnlyFixed.copy(sharpenAmount = 0).signature().endsWith(":fixed"),
        )
        assertFalse(
            "scaleAdaptive=true must not append :fixed",
            sharpenOnlyFixed.copy(scaleAdaptive = true).signature().endsWith(":fixed"),
        )

        // E-ink dedicated quick preset check.
        val einkPreset = MangaFilterPresetId.EINK_CLEAN_CONTRAST
        assertTrue(einkPreset.einkOnly)
        assertEquals("einkCleanContrast", einkPreset.wireId)
        assertFalse(einkPreset.filter.hasActiveSpatialFilter())
        assertFalse(einkPreset.filter.antiMoire.enabled)
        assertEquals(0, einkPreset.filter.antiMoire.descreen)
        assertFalse(einkPreset.filter.antiMoire.sharpenEnabled)
        assertTrue(einkPreset.filter.hasActiveColorFilter())
        assertEquals(
            ReaderLevelFilter(enabled = true, black = 12, white = 88, center = 46, minimum = 0, maximum = 100),
            einkPreset.filter.level,
        )
        assertEquals("none", einkPreset.filter.spatialSignature())
        assertEquals("lv:12:88:46:0:100", einkPreset.filter.colorSignature())
        assertEquals(einkPreset.filter, ReaderMangaFilter.fromJson(einkPreset.filter.toJson()))
        assertNull(MangaFilterPresetId.match(einkPreset.filter, includeEink = false))
        assertEquals(einkPreset, MangaFilterPresetId.match(einkPreset.filter, includeEink = true))

        // SpatialFilterSpec ignores color-stage edits completely and collapses disabled antiMoire.
        val base = MangaFilterPresetId.ANTI_MOIRE.filter
        val recolored = base.copy(
            level = ReaderLevelFilter(enabled = true, black = 10, white = 90, center = 45),
            monochrome = ReaderMonochromeFilter(enabled = true, intensity = 80, tintColor = "#AABBCC"),
            hsv = ReaderHsvFilter(enabled = true, hue = 45, saturation = 20, value = -10),
        )
        assertEquals(base.spatialSpec(), recolored.spatialSpec())
        assertEquals(base.spatialSignature(), recolored.spatialSignature())
        assertEquals(
            SpatialFilterSpec.DISABLED,
            SpatialFilterSpec.from(ReaderAntiMoireFilter(enabled = false, descreen = 99, sharpenAmount = 200)),
        )

        // Sanitization guards all numeric ranges, gaps, NaN/Inf, and hex color normalization.
        val dirty = ReaderMangaFilter(
            antiMoire = ReaderAntiMoireFilter(
                enabled = true,
                interpolation = ResizeInterpolationMode.SPLINE36,
                descreen = 150,
                dotKeep = true,
                sharpenEnabled = true,
                sharpenAmount = 999,
                sharpenRadius = Float.NaN,
                sharpenThreshold = -5,
            ),
            level = ReaderLevelFilter(enabled = true, black = 95, white = 92, center = 120, minimum = 95, maximum = 5),
            monochrome = ReaderMonochromeFilter(enabled = true, intensity = -10, tintColor = "bad-hex"),
            colorTone = ReaderColorToneFilter(
                enabled = true,
                darkColor = "#ABCDEF",
                lightColor = "#12345",
                toneAmount = 200,
                desaturation = -5,
            ),
            hsv = ReaderHsvFilter(enabled = true, hue = 500, saturation = -200, value = 200),
            colorSelect = ReaderColorSelectFilter(enabled = true, hue = -10, range = 150, curve = 0),
        ).sanitize()
        assertEquals(100, dirty.antiMoire.descreen)
        assertEquals(200, dirty.antiMoire.sharpenAmount)
        assertEquals(1.2f, dirty.antiMoire.sharpenRadius, 0.0001f)
        assertEquals(0, dirty.antiMoire.sharpenThreshold)
        assertEquals(95, dirty.level.black)
        assertEquals(100, dirty.level.white)
        assertEquals(95, dirty.level.center)
        assertEquals(95, dirty.level.minimum)
        assertEquals(96, dirty.level.maximum)
        assertEquals(0, dirty.monochrome.intensity)
        assertEquals("#ffffff", dirty.monochrome.tintColor)
        assertEquals("#abcdef", dirty.colorTone.darkColor)
        assertEquals("#f3ead8", dirty.colorTone.lightColor)
        assertEquals(100, dirty.colorTone.toneAmount)
        assertEquals(0, dirty.colorTone.desaturation)
        assertEquals(180, dirty.hsv.hue)
        assertEquals(-100, dirty.hsv.saturation)
        assertEquals(100, dirty.hsv.value)
        assertEquals(0, dirty.colorSelect.hue)
        assertEquals(100, dirty.colorSelect.range)
        assertEquals(1, dirty.colorSelect.curve)
    }

    @Test
    fun levelCurveLut256MatchesGoldenFixtureByteForByte() {
        val golden = loadGoldenFixture()
        val cases = golden.getJSONArray("levelLutCases")
        assertTrue("Expected at least 3 golden Level LUT cases", cases.length() >= 3)

        for (caseIndex in 0 until cases.length()) {
            val item = cases.getJSONObject(caseIndex)
            val id = item.getString("id")
            val level = ReaderLevelFilter.fromJson(item.getJSONObject("level"))
            val expected = item.getJSONArray("lut")
            assertEquals(256, expected.length())

            val actual = level.computeLevelCurveLut256()
            assertEquals(256, actual.size)
            for (i in 0 until 256) {
                assertEquals(
                    "Level LUT mismatch for case=$id index=$i",
                    expected.getInt(i),
                    actual[i].toInt() and 0xFF,
                )
            }
        }

        // Disabled level filter yields identity 0..255.
        val identity = ReaderLevelFilter(enabled = false, black = 15, white = 85, center = 35).computeLevelCurveLut256()
        for (i in 0 until 256) {
            assertEquals(i, identity[i].toInt() and 0xFF)
        }
    }

    @Test
    fun mangaFilterPerSeriesOverrideGlobalSaveAndClearFollowGlobal() {
        val preferences = load(false)
        assertFalse(preferences.snapshot().hasSeriesMangaFilter)

        val globalFilter = MangaFilterPresetId.WARM_PAPER.filter
        preferences.saveGlobalMangaFilter(globalFilter)
        awaitPatches(1)
        assertEquals(setOf("android.reader.global"), patchKeys())
        assertEquals(globalFilter, preferences.snapshot(perSeriesView = false).mangaFilter)
        assertEquals(globalFilter, preferences.snapshot(perSeriesView = true).mangaFilter)
        assertFalse(preferences.snapshot().hasSeriesMangaFilter)

        val seriesFilter = MangaFilterPresetId.BW_CLEAN.filter
        preferences.updateSeriesMangaFilter(seriesFilter)
        awaitPatches(2)
        assertEquals(setOf("android.reader.global", "android.reader.series.series"), patchKeys())
        assertEquals(seriesFilter, preferences.snapshot(perSeriesView = true).mangaFilter)
        assertEquals(globalFilter, preferences.snapshot(perSeriesView = false).mangaFilter)
        assertTrue(preferences.snapshot().hasSeriesMangaFilter)

        // Verify persistence across reload and isolation from another series.
        val reloaded = load(false)
        assertEquals(seriesFilter, reloaded.snapshot(perSeriesView = true).mangaFilter)
        assertEquals(globalFilter, reloaded.snapshot(perSeriesView = false).mangaFilter)
        assertTrue(reloaded.snapshot().hasSeriesMangaFilter)
        val otherSeries = load(false, seriesId = "other-series")
        assertEquals(globalFilter, otherSeries.snapshot().mangaFilter)
        assertFalse(otherSeries.snapshot().hasSeriesMangaFilter)

        // Clearing series override removes mangaFilter (and any legacy downsampleFilter) and falls back to global.
        seed("android.reader.series.series", """{"downsampleFilter":"AREA","mangaFilter":${seriesFilter.toJson()}}""")
        val withLegacy = load(false)
        withLegacy.clearSeriesMangaFilter()
        awaitPatches(3)
        assertFalse(withLegacy.snapshot().hasSeriesMangaFilter)
        assertEquals(globalFilter, withLegacy.snapshot().mangaFilter)

        val afterClear = load(false)
        assertFalse(afterClear.snapshot().hasSeriesMangaFilter)
        assertEquals(globalFilter, afterClear.snapshot().mangaFilter)
    }

    @Test
    fun webSeriesMangaFilterExtractedWithZeroExtraRequestsAndImportedPerSeries() {
        val webPreset = MangaFilterPresetId.STRONG_DESCREEN.filter
        val webCustomFilterJson = JSONObject().put("mangaFilter", webPreset.toJson()).toString()
        val webSeriesPayload = JSONObject().put("webUI_customFilter", webCustomFilterJson).toString()
        seed("webui.reader.series.series", webSeriesPayload)

        val beforeListCalls = listRequests.get()
        val regular = load(false)
        assertEquals("load() must extract webSeriesMangaFilter without extra GET calls", beforeListCalls + 1, listRequests.get())

        val initial = regular.snapshot()
        assertEquals(webPreset, initial.webSeriesMangaFilter)
        assertFalse("Web series filter must not auto-overwrite Android series filter", initial.hasSeriesMangaFilter)
        assertEquals(migrateLegacyDownsampleFilter(DownsampleFilter.MITCHELL), initial.mangaFilter.antiMoire)

        // One-click import writes strictly to android.reader.series.series (never global or webui.*).
        val imported = regular.importWebSeriesMangaFilter()
        assertEquals(webPreset, imported)
        awaitPatches(1)
        assertEquals(setOf("android.reader.series.series"), patchKeys())
        assertEquals(beforeListCalls + 1, listRequests.get())
        assertEquals(webPreset, regular.snapshot().mangaFilter)
        assertTrue(regular.snapshot().hasSeriesMangaFilter)
        assertEquals(migrateLegacyDownsampleFilter(DownsampleFilter.MITCHELL), regular.snapshot(false).mangaFilter.antiMoire)

        // Also supports direct `mangaFilter` and nested `customFilter.mangaFilter` shapes via loadFrom().
        val directFilter = MangaFilterPresetId.NIGHT_SOFT.filter
        val directAll = JSONObject().put(
            "webui.reader.series.s-direct",
            JSONObject().put("value", JSONObject().put("mangaFilter", directFilter.toJson()).toString()),
        )
        val directSettings = NativeReaderSettings(api, "s-direct", einkMode = false)
        runBlocking { directSettings.loadFrom(directAll) }
        assertEquals(directFilter, directSettings.snapshot().webSeriesMangaFilter)

        val nestedFilter = MangaFilterPresetId.WARM_PAPER.filter
        val nestedAll = JSONObject().put(
            "webui.reader.series.s-nested",
            JSONObject().put(
                "value",
                JSONObject().put("customFilter", JSONObject().put("mangaFilter", nestedFilter.toJson())).toString(),
            ),
        )
        val nestedSettings = NativeReaderSettings(api, "s-nested", einkMode = false)
        runBlocking { nestedSettings.loadFrom(nestedAll) }
        assertEquals(nestedFilter, nestedSettings.snapshot().webSeriesMangaFilter)
    }

    @Test
    fun einkModeStrictlyIsolatesWebSeriesMangaFilterToNull() {
        val webPreset = MangaFilterPresetId.BW_CLEAN.filter
        val webPayload = JSONObject()
            .put("webUI_customFilter", JSONObject().put("mangaFilter", webPreset.toJson()).toString())
            .put("mangaFilter", webPreset.toJson())
            .toString()
        seed("webui.reader.series.series", webPayload)

        val eink = load(true)
        assertNull("einkMode must never expose webSeriesMangaFilter", eink.snapshot(perSeriesView = true).webSeriesMangaFilter)
        assertNull("einkMode global view must also keep webSeriesMangaFilter null", eink.snapshot(perSeriesView = false).webSeriesMangaFilter)
        assertNull("importWebSeriesMangaFilter must be no-op in einkMode", eink.importWebSeriesMangaFilter())
        assertEquals(0, synchronized(this) { patches.size })

        // Verify loadFrom() also enforces strict null isolation in einkMode.
        val einkFromAll = NativeReaderSettings(api, "series", einkMode = true)
        runBlocking { einkFromAll.loadFrom(settings) }
        assertNull(einkFromAll.snapshot().webSeriesMangaFilter)
    }

    @Test
    fun bubbleConfigDefaultsOffSanitizesAndIsolatesPerSeries() {
        val regular = load(false)
        val eink = load(true)

        for (snap in listOf(regular.snapshot(), eink.snapshot())) {
            assertEquals(ReaderBubbleConfig.DEFAULT, snap.bubbleConfig)
            assertFalse(snap.bubbleConfig.enabled)
            assertEquals(BubbleTriggerMode.TAP_WHEN_ENABLED, snap.bubbleConfig.triggerMode)
            assertEquals(BubbleDisplayStyle.NATURAL_STICKER, snap.bubbleConfig.displayStyle)
            assertEquals(0f, snap.bubbleConfig.zoom, 0.0001f)
            assertTrue(snap.bubbleConfig.isAutoZoom)
            assertEquals(1.95f, snap.bubbleConfig.effectiveZoom, 0.0001f)
            assertFalse(snap.bubbleConfig.showOutlines)
        }

        // Sanitization & JSON round-trip.
        assertEquals(0f, ReaderBubbleConfig(zoom = -2f).sanitize().zoom, 0.0001f)
        assertEquals(0f, ReaderBubbleConfig(zoom = Float.NaN).sanitize().zoom, 0.0001f)
        assertEquals(1.5f, ReaderBubbleConfig(zoom = 1.1f).sanitize().zoom, 0.0001f)
        assertEquals(3.0f, ReaderBubbleConfig(zoom = 4.8f).sanitize().zoom, 0.0001f)
        assertEquals(
            0f,
            ReaderBubbleConfig.fromJson(JSONObject().put("enabled", true).put("zoom", "auto")).zoom,
            0.0001f,
        )
        assertEquals(
            BubbleDisplayStyle.NATURAL_STICKER,
            ReaderBubbleConfig.fromJson(JSONObject().put("enabled", true).put("displayStyle", "UNKNOWN_STYLE")).displayStyle,
        )

        val seriesBubble = ReaderBubbleConfig(
            enabled = true,
            triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
            zoom = 2.5f,
            showOutlines = true,
            displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
        )
        assertEquals(seriesBubble, ReaderBubbleConfig.fromJson(seriesBubble.toJson()))

        // Per-series bubble config writes only to this series and does not leak to global, other series, or e-ink.
        regular.updateSeriesBubbleConfig(seriesBubble)
        awaitPatches(1)
        assertEquals(setOf("android.reader.series.series"), patchKeys())
        assertEquals(seriesBubble, load(false).snapshot().bubbleConfig)
        assertEquals(ReaderBubbleConfig.DEFAULT, load(false).snapshot(perSeriesView = false).bubbleConfig)
        assertEquals(ReaderBubbleConfig.DEFAULT, load(false, seriesId = "other-series").snapshot().bubbleConfig)
        assertEquals(ReaderBubbleConfig.DEFAULT, load(true).snapshot().bubbleConfig)

        val globalBubble = ReaderBubbleConfig(
            enabled = true,
            triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
            zoom = 0f,
            showOutlines = false,
        )
        regular.updateGlobalBubbleConfig(globalBubble)
        awaitPatches(2)
        assertEquals(seriesBubble, load(false).snapshot().bubbleConfig)
        assertEquals(globalBubble, load(false).snapshot(perSeriesView = false).bubbleConfig)
        assertEquals(globalBubble, load(false, seriesId = "other-series").snapshot().bubbleConfig)

        regular.clearSeriesBubbleConfig()
        awaitPatches(3)
        assertEquals(globalBubble, load(false).snapshot().bubbleConfig)
    }

    @Test
    fun revertingSeriesOverridesToGlobalDefaultPhysicallyDeletesFieldsAndEmptySeriesEntry() {
        val app = RuntimeEnvironment.getApplication()
        val prefs = app.getSharedPreferences(SharedPreferencesSeriesOverrideStore.PREFS_NAME, Context.MODE_PRIVATE)
        val overrideStore = SharedPreferencesSeriesOverrideStore(prefs)
        val scope = SeriesOverrideScope(progressOriginKey(api.origin, false), requireNotNull(api.userId), einkMode = false)

        val preferences = NativeReaderSettings(api, "series", einkMode = false, overrideStore = overrideStore).also {
            runBlocking { it.load() }
        }
        assertTrue(preferences.hasOverride("cropBordersPager"))
        assertEquals(1, overrideStore.count(scope))

        // Set multiple overrides distinct from global (global: background=GRAY, scaleType=FIT_SCREEN, cropBorders=false, mode=LTR).
        preferences.updateMany(
            mapOf(
                "scaleType" to ScaleType.FIT_WIDTH,
                "background" to ReaderBackground.WHITE,
                "mode" to ReadingMode.VERTICAL,
            ),
            perSeries = true,
        )
        preferences.updateSeriesMangaFilter(MangaFilterPresetId.BW_CLEAN.filter)
        awaitPatches(2)
        assertTrue(preferences.hasOverride("scaleType"))
        assertTrue(preferences.hasOverride("background"))
        assertTrue(preferences.hasOverride("mode"))
        assertTrue(preferences.snapshot().hasSeriesMangaFilter)

        // Revert scaleType back to global default (FIT_SCREEN) -> physically deleted, other overrides remain intact.
        preferences.update("scaleType", ScaleType.FIT_SCREEN, perSeries = true)
        awaitPatches(3)
        assertFalse("Reverted scaleType must be physically deleted", preferences.hasOverride("scaleType"))
        assertTrue("Unreverted background must remain", preferences.hasOverride("background"))
        assertEquals(1, overrideStore.count(scope))

        // Revert reading mode back to DEFAULT -> physically deleted.
        preferences.update("mode", ReadingMode.DEFAULT, perSeries = true)
        awaitPatches(4)
        assertFalse("Reverted mode=DEFAULT must be physically deleted", preferences.hasOverride("mode"))

        // Revert mangaFilter back to current global default -> physically deleted.
        val globalFilter = preferences.snapshot(perSeriesView = false).mangaFilter
        preferences.updateSeriesMangaFilter(globalFilter)
        awaitPatches(5)
        assertFalse("Reverted mangaFilter must be physically deleted", preferences.snapshot().hasSeriesMangaFilter)

        // Revert remaining overrides (background -> GRAY, cropBordersPager -> false) -> entire series entry physically deleted!
        preferences.updateMany(
            mapOf(
                "background" to ReaderBackground.GRAY,
                "cropBordersPager" to false,
            ),
            perSeries = true,
        )
        awaitPatches(6)
        assertFalse("Empty series must have zero overrides", preferences.hasAnySeriesOverride())
        assertEquals("Empty series entry must be physically deleted from MRU store", 0, overrideStore.count(scope))
        assertFalse(
            "Empty bucket key must be physically removed from SharedPreferences",
            prefs.contains(SharedPreferencesSeriesOverrideStore.bucketKey(scope)),
        )
        assertTrue(
            "Server must receive physical DELETE for emptied series key",
            synchronized(this) { deletedKeys.contains("android.reader.series.series") },
        )
        assertFalse("Server settings map must not retain empty shell", settings.has("android.reader.series.series"))

        // Writing a value that ALREADY matches global when no series override exists must be a no-op (zero empty shell).
        preferences.update("scaleType", ScaleType.FIT_SCREEN, perSeries = true)
        shadowOf(Looper.getMainLooper()).idle()
        assertEquals("Redundant default write must not create a patch or empty shell", 6, synchronized(this) { patches.size })
        assertEquals(0, overrideStore.count(scope))
    }

    @Test
    fun seriesOverrideStoreEnforcesMruCapacityCapAndIsolatesScopes() {
        assertEquals(256, MAX_SERIES_OVERRIDES)
        val app = RuntimeEnvironment.getApplication()
        val prefs = app.getSharedPreferences(SharedPreferencesSeriesOverrideStore.PREFS_NAME, Context.MODE_PRIVATE)
        val store = SharedPreferencesSeriesOverrideStore(prefs, maxEntries = 4)
        val scopeStd = SeriesOverrideScope(progressOriginKey(api.origin, false), "reader", einkMode = false)
        val scopeEink = SeriesOverrideScope(progressOriginKey(api.origin, false), "reader", einkMode = true)

        // Insert s1..s4 (LRU -> MRU: [s1, s2, s3, s4]).
        for (i in 1..4) {
            assertTrue(store.upsert(scopeStd, "s$i", JSONObject().put("scaleType", "FIT_WIDTH")).isEmpty())
        }
        assertEquals(listOf("s1", "s2", "s3", "s4"), store.orderedSeriesIds(scopeStd))

        // Touch s1 -> moves s1 to MRU tail ([s2, s3, s4, s1]).
        assertNotNull(store.touchAndRead(scopeStd, "s1"))
        assertEquals(listOf("s2", "s3", "s4", "s1"), store.orderedSeriesIds(scopeStd))

        // Insert s5 -> exceeds cap 4, evicts oldest LRU (s2), preserves recently accessed s1!
        val evicted = store.upsert(scopeStd, "s5", JSONObject().put("scaleType", "FIT_HEIGHT"))
        assertEquals(listOf("s2"), evicted)
        assertEquals(4, store.count(scopeStd))
        assertEquals(listOf("s3", "s4", "s1", "s5"), store.orderedSeriesIds(scopeStd))

        // Verify persistence across new store instance and isolation from e-ink scope.
        val reloadedStore = SharedPreferencesSeriesOverrideStore(prefs, maxEntries = 4)
        assertEquals(listOf("s3", "s4", "s1", "s5"), reloadedStore.orderedSeriesIds(scopeStd))
        assertEquals(0, reloadedStore.count(scopeEink))

        // Upserting an empty JSONObject physically removes the entry instead of keeping an empty shell.
        reloadedStore.upsert(scopeStd, "s1", JSONObject())
        assertEquals(listOf("s3", "s4", "s5"), reloadedStore.orderedSeriesIds(scopeStd))

        // End-to-end MRU eviction via NativeReaderSettings with cap = 3 triggers server DELETE for evicted series.
        val cappedStore = SharedPreferencesSeriesOverrideStore(prefs, maxEntries = 3)
        prefs.edit().clear().commit()
        settings.remove("android.reader.series.series")
        deletedKeys.clear()
        var expectedPatches = synchronized(this) { patches.size }
        for (sid in listOf("mru-a", "mru-b", "mru-c", "mru-d")) {
            val s = NativeReaderSettings(api, sid, einkMode = false, overrideStore = cappedStore).also {
                runBlocking { it.load() }
            }
            s.update("scaleType", ScaleType.FIT_WIDTH, perSeries = true)
            awaitPatches(++expectedPatches)
        }
        assertEquals(3, cappedStore.count(scopeStd))
        assertEquals(listOf("mru-b", "mru-c", "mru-d"), cappedStore.orderedSeriesIds(scopeStd))
        assertTrue(
            "Evicted LRU series mru-a must be deleted on server",
            synchronized(this) { deletedKeys.contains("android.reader.series.mru-a") },
        )
    }

    @Test
    fun clearDownsampleFilterOverrideCleansSynthesizedMangaFilterAndPreservesCustomSubFilters() {
        for (einkMode in listOf(false, true)) {
            // Scenario 1: Series only overrides downsampleFilter (+ synthesized mangaFilter) ->
            // clearing downsampleFilter must send null for BOTH fields and physically DELETE the series key.
            val sid1 = if (einkMode) "ds-clean-eink" else "ds-clean-std"
            val key1 = ReaderApi.seriesKey(sid1, einkMode)
            val s1 = load(einkMode, seriesId = sid1)
            val globalAntiMoire = s1.snapshot(perSeriesView = false).mangaFilter.antiMoire

            val beforePatches1 = synchronized(this) { patches.size }
            s1.update("downsampleFilter", DownsampleFilter.LANCZOS3.name, perSeries = true)
            s1.updateSeriesMangaFilter(
                s1.snapshot(perSeriesView = false).mangaFilter.copy(
                    antiMoire = migrateLegacyDownsampleFilter(DownsampleFilter.LANCZOS3),
                ),
            )
            // Standard mode sends 2 sequential patches; e-ink mode coalesces into 1 debounced patch.
            val afterSetPatches1 = beforePatches1 + if (einkMode) 1 else 2
            awaitPatches(afterSetPatches1)
            assertTrue("eink=$einkMode: downsampleFilter override should exist", s1.hasOverride("downsampleFilter"))
            assertTrue("eink=$einkMode: synthesized mangaFilter should exist", s1.snapshot().hasSeriesMangaFilter)

            s1.clearSeriesOverride("downsampleFilter")
            awaitPatches(afterSetPatches1 + 1)

            val clearPatch = synchronized(this) { patches.last() }
            val clearChanges = clearPatch.getJSONObject(key1).getJSONObject("changes")
            assertTrue("eink=$einkMode: PATCH must nullify downsampleFilter", clearChanges.has("downsampleFilter") && clearChanges.isNull("downsampleFilter"))
            assertTrue("eink=$einkMode: PATCH must nullify mangaFilter", clearChanges.has("mangaFilter") && clearChanges.isNull("mangaFilter"))
            assertFalse("eink=$einkMode: hasAnySeriesOverride must be false", s1.hasAnySeriesOverride())
            assertFalse("eink=$einkMode: hasSeriesMangaFilter must be false", s1.snapshot().hasSeriesMangaFilter)
            assertEquals(globalAntiMoire, s1.snapshot().mangaFilter.antiMoire)
            assertTrue(
                "eink=$einkMode: emptied series key must be physically DELETEd on server",
                synchronized(this) { deletedKeys.contains(key1) },
            )
            assertFalse("eink=$einkMode: server must not keep empty series shell", settings.has(key1))

            val reloaded1 = load(einkMode, seriesId = sid1)
            assertFalse("eink=$einkMode: reloaded series must have zero overrides", reloaded1.hasAnySeriesOverride())
            assertFalse("eink=$einkMode: reloaded series must not retain mangaFilter", reloaded1.snapshot().hasSeriesMangaFilter)

            // Scenario 2: Series customizes both a sibling mangaFilter sub-item (level) AND downsampleFilter ->
            // clearing downsampleFilter resets antiMoire back to global default while preserving level!
            val sid2 = if (einkMode) "ds-keep-sub-eink" else "ds-keep-sub-std"
            val key2 = ReaderApi.seriesKey(sid2, einkMode)
            val s2 = load(einkMode, seriesId = sid2)
            val customLevel = ReaderLevelFilter(enabled = true, black = 12, white = 88, center = 46, minimum = 0, maximum = 100)
            val beforePatches2 = synchronized(this) { patches.size }
            s2.update("downsampleFilter", DownsampleFilter.LANCZOS3.name, perSeries = true)
            s2.updateSeriesMangaFilter(
                ReaderMangaFilter(
                    antiMoire = migrateLegacyDownsampleFilter(DownsampleFilter.LANCZOS3),
                    level = customLevel,
                ),
            )
            val afterSetPatches2 = beforePatches2 + if (einkMode) 1 else 2
            awaitPatches(afterSetPatches2)
            assertEquals(customLevel, s2.snapshot().mangaFilter.level)
            assertEquals(migrateLegacyDownsampleFilter(DownsampleFilter.LANCZOS3), s2.snapshot().mangaFilter.antiMoire)

            s2.clearSeriesOverride("downsampleFilter")
            awaitPatches(afterSetPatches2 + 1)

            assertFalse("eink=$einkMode: downsampleFilter override must be cleared", s2.hasOverride("downsampleFilter"))
            assertEquals("eink=$einkMode: antiMoire must revert to global default", globalAntiMoire, s2.snapshot().mangaFilter.antiMoire)
            assertEquals("eink=$einkMode: custom level filter must be preserved", customLevel, s2.snapshot().mangaFilter.level)
            assertTrue("eink=$einkMode: series mangaFilter must remain while custom level is active", s2.snapshot().hasSeriesMangaFilter)
            assertFalse(
                "eink=$einkMode: series key with remaining custom filter must NOT be deleted",
                synchronized(this) { deletedKeys.contains(key2) },
            )

            val reloaded2 = load(einkMode, seriesId = sid2)
            assertFalse(reloaded2.hasOverride("downsampleFilter"))
            assertEquals(globalAntiMoire, reloaded2.snapshot().mangaFilter.antiMoire)
            assertEquals(customLevel, reloaded2.snapshot().mangaFilter.level)
        }
    }

    @Test
    fun promotingSeriesFilterOrBubbleToGlobalDefaultPhysicallyDeletesRedundantSeriesOverride() {
        val sid = "promote-global-clean"
        val seriesKey = ReaderApi.seriesKey(sid, false)
        val s = load(false, seriesId = sid)

        // 1. Series overrides mangaFilter (+ legacy downsampleFilter), then promotes that exact filter to global default.
        val promotedFilter = MangaFilterPresetId.BW_CLEAN.filter
        val beforePatches = synchronized(this) { patches.size }
        s.update("downsampleFilter", DownsampleFilter.LANCZOS3.name, perSeries = true)
        s.updateSeriesMangaFilter(promotedFilter)
        awaitPatches(beforePatches + 2)
        assertTrue(s.snapshot().hasSeriesMangaFilter)
        assertTrue(s.hasOverride("downsampleFilter"))

        s.saveGlobalMangaFilter(promotedFilter)
        awaitPatches(beforePatches + 4)
        assertFalse("Promoting matching series mangaFilter to global must clear series override", s.snapshot().hasSeriesMangaFilter)
        assertFalse("Legacy downsampleFilter must also be cleared when series mangaFilter becomes global", s.hasOverride("downsampleFilter"))
        assertFalse("Emptied series must have zero remaining overrides", s.hasAnySeriesOverride())
        assertTrue(
            "Emptied series key must be physically DELETEd on server",
            synchronized(this) { deletedKeys.contains(seriesKey) },
        )
        assertFalse("Server must not retain empty series shell", settings.has(seriesKey))

        // Subsequent global default change must automatically apply to this series.
        val nextGlobal = MangaFilterPresetId.WARM_PAPER.filter
        s.saveGlobalMangaFilter(nextGlobal)
        awaitPatches(beforePatches + 5)
        assertEquals(nextGlobal, load(false, seriesId = sid).snapshot().mangaFilter)

        // 2. Same guarantee for bubbleConfig when series override is promoted to global default.
        val promotedBubble = ReaderBubbleConfig(
            enabled = true,
            triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
            zoom = 2.2f,
            showOutlines = true,
        ).sanitize()
        deletedKeys.remove(seriesKey)
        s.updateSeriesBubbleConfig(promotedBubble)
        awaitPatches(beforePatches + 6)
        assertTrue(s.hasAnySeriesOverride())

        s.updateGlobalBubbleConfig(promotedBubble)
        awaitPatches(beforePatches + 8)
        assertFalse("Promoting matching series bubbleConfig to global must clear series override", s.hasAnySeriesOverride())
        assertTrue(synchronized(this) { deletedKeys.contains(seriesKey) })
    }

    private fun loadGoldenFixture(): JSONObject {
        var dir: File? = File(System.getProperty("user.dir") ?: ".").canonicalFile
        repeat(5) {
            val candidate = File(dir, "tests/fixtures/manga-filter-golden.json")
            if (candidate.isFile) {
                return JSONObject(candidate.readText(Charsets.UTF_8))
            }
            dir = dir?.parentFile
        }
        error("Unable to locate tests/fixtures/manga-filter-golden.json from ${System.getProperty("user.dir")}")
    }

    private fun load(einkMode: Boolean, waterRippleSupported: Boolean = false, seriesId: String = "series") =
        NativeReaderSettings(api, seriesId, einkMode, waterRippleSupported).also { runBlocking { it.load() } }

    private fun seed(key: String, value: String) {
        settings.put(key, JSONObject().put("value", value))
    }

    private fun serve(request: Request): Response = synchronized(this) {
        val response = when {
            request.url.encodedPath == "/api/v1/users/me" -> 200 to """{"id":"reader"}"""
            request.url.encodedPath.endsWith("/list") -> {
                listRequests.incrementAndGet()
                200 to settings.toString()
            }
            request.method == "PATCH" -> {
                val patch = JSONObject(Buffer().apply { requireNotNull(request.body).writeTo(this) }.readUtf8())
                val key = patch.keys().next()
                patches.add(patch)
                if (rejectEink && key.startsWith("android.reader.eink.")) {
                    400 to """{"error":"unsupported"}"""
                } else {
                    val value = JSONObject(settings.optJSONObject(key)?.getString("value") ?: "{}")
                    val changes = patch.getJSONObject(key).getJSONObject("changes")
                    for (field in changes.keys()) {
                        if (changes.isNull(field)) value.remove(field) else value.put(field, changes.get(field))
                    }
                    seed(key, value.toString())
                    204 to ""
                }
            }
            request.method == "DELETE" && request.url.encodedPath.endsWith("/client-settings/user") -> {
                val arr = JSONArray(Buffer().apply { requireNotNull(request.body).writeTo(this) }.readUtf8())
                for (i in 0 until arr.length()) {
                    val key = arr.getString(i)
                    deletedKeys.add(key)
                    settings.remove(key)
                }
                204 to ""
            }
            else -> 404 to ""
        }
        Response.Builder().request(request).protocol(Protocol.HTTP_1_1)
            .code(response.first).message("Fixture").body(response.second.toResponseBody()).build()
    }

    private fun patchKeys(): Set<String> = synchronized(this) {
        patches.flatMap { it.keys().asSequence().toList() }.toSet()
    }

    private fun awaitPatches(expected: Int) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        val looper = shadowOf(Looper.getMainLooper())
        while (System.nanoTime() < deadline) {
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            if (synchronized(this) { patches.size >= expected } && !ReaderWrites.settings.isLocked) break
            Thread.sleep(10)
        }
        assertEquals(expected, synchronized(this) { patches.size })
        assertFalse(ReaderWrites.settings.isLocked)
    }
}
