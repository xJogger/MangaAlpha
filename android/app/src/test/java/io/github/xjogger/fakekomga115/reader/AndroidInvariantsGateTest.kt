package io.github.xjogger.fakekomga115.reader

import android.graphics.Bitmap
import android.graphics.Color
import android.os.Looper
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.ColorPipelineMode
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.model.MangaFilterPresetId
import io.github.xjogger.fakekomga115.reader.model.NativeReaderSettings
import io.github.xjogger.fakekomga115.reader.model.ReaderAntiMoireFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderColorSelectFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderColorToneFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderHsvFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMonochromeFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderWrites
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.resolveColorPipelineMode
import io.github.xjogger.fakekomga115.resolveEffectiveMangaFilter
import io.github.xjogger.fakekomga115.resolveTransitionAppearance
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.zip.CRC32

/**
 * Architectural invariants & contract gate suite for Android v4.3.0 manga filter
 * pipeline and speech-bubble magnifier.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AndroidInvariantsGateTest {

    @Test
    fun chapterTransitionAppearanceNeverInvertsUnderBitmapLutAndInvertsUnderViewportEffect() {
        // API 26-32: bitmap/tile-level PrecomputedColorLut handles inversion on page pixels only;
        // ReaderTransitionView is NOT inverted by the viewport, so invertedColors MUST stay false!
        val api28Mode = resolveColorPipelineMode(
            sdkInt = 28,
            hasColorEffect = true,
            agslApplied = false,
            lutAvailable = true,
        )
        assertEquals(ColorPipelineMode.BITMAP_LUT, api28Mode)
        val api28Appearance = resolveTransitionAppearance(Color.BLACK, invertedColors = true, pipelineMode = api28Mode)
        assertFalse(
            "API 26-32 bitmap LUT path must set ChapterTransitionAppearance.invertedColors=false to prevent black-on-black transition text",
            api28Appearance.invertedColors,
        )

        // API 33+ AGSL RenderEffect applies to the entire viewport (including ReaderTransitionView),
        // so invertedColors MUST be true when inversion is enabled.
        val api34AgslMode = resolveColorPipelineMode(
            sdkInt = 34,
            hasColorEffect = true,
            agslApplied = true,
            lutAvailable = false,
        )
        assertEquals(ColorPipelineMode.VIEWPORT_AGSL, api34AgslMode)
        assertTrue(
            resolveTransitionAppearance(Color.BLACK, invertedColors = true, pipelineMode = api34AgslMode).invertedColors,
        )
        assertFalse(
            resolveTransitionAppearance(Color.BLACK, invertedColors = false, pipelineMode = api34AgslMode).invertedColors,
        )

        // Hardware ColorMatrix fallback also inverts viewport children -> invertedColors MUST be true.
        val matrixFallbackMode = resolveColorPipelineMode(
            sdkInt = 29,
            hasColorEffect = true,
            agslApplied = false,
            lutAvailable = false,
        )
        assertEquals(ColorPipelineMode.VIEWPORT_MATRIX, matrixFallbackMode)
        assertTrue(
            resolveTransitionAppearance(Color.WHITE, invertedColors = true, pipelineMode = matrixFallbackMode).invertedColors,
        )

        // Inactive color pipeline always keeps invertedColors=false.
        val noneMode = resolveColorPipelineMode(
            sdkInt = 34,
            hasColorEffect = false,
            agslApplied = false,
            lutAvailable = false,
        )
        assertEquals(ColorPipelineMode.NONE, noneMode)
        assertFalse(
            resolveTransitionAppearance(Color.BLACK, invertedColors = true, pipelineMode = noneMode).invertedColors,
        )
    }

    @Test
    fun einkEffectiveFilterStrictlyStripsColorGradingDescreenAndSharpen() {
        val fullColorFilter = ReaderMangaFilter(
            antiMoire = ReaderAntiMoireFilter(
                enabled = true,
                interpolation = ResizeInterpolationMode.LANCZOS3,
                descreen = 40,
                dotKeep = true,
                sharpenEnabled = true,
                sharpenAmount = 90,
                sharpenRadius = 1.6f,
                sharpenThreshold = 5,
            ),
            level = ReaderLevelFilter(enabled = true, black = 12, white = 88, center = 46),
            monochrome = ReaderMonochromeFilter(enabled = true, intensity = 80, tintColor = "#f3ead8"),
            colorTone = ReaderColorToneFilter(enabled = true, toneAmount = 60, desaturation = 80),
            hsv = ReaderHsvFilter(enabled = true, hue = 25, saturation = 30, value = 10),
            colorSelect = ReaderColorSelectFilter(enabled = true, hue = 120, range = 20, curve = 10),
        )

        val einkResolved = resolveEffectiveMangaFilter(fullColorFilter, einkMode = true, compareOriginal = false)
        assertTrue(einkResolved.antiMoire.enabled)
        assertEquals(ResizeInterpolationMode.LANCZOS3, einkResolved.antiMoire.interpolation)
        assertEquals(0, einkResolved.antiMoire.descreen)
        assertFalse(einkResolved.antiMoire.sharpenEnabled)
        assertEquals(fullColorFilter.level, einkResolved.level)
        assertFalse(einkResolved.monochrome.enabled)
        assertFalse(einkResolved.colorTone.enabled)
        assertFalse(einkResolved.hsv.enabled)
        assertFalse(einkResolved.colorSelect.enabled)

        // Compare-original bypasses all spatial and color stages cleanly.
        assertEquals(
            ReaderMangaFilter.DEFAULT,
            resolveEffectiveMangaFilter(fullColorFilter, einkMode = false, compareOriginal = true),
        )
    }

    @Test
    @Config(sdk = [26])
    fun api26ClassLoadingIsolatesAgslFromNativeReaderActivityAndLut() {
        // Loading NativeReaderActivity class metadata and methods on API 26 must NEVER trigger VerifyError/NoClassDefFoundError.
        val activityClass = NativeReaderActivity::class.java
        assertNotNull(activityClass.declaredMethods.firstOrNull { it.name == "applyAppearance" })

        val mode = resolveColorPipelineMode(
            sdkInt = android.os.Build.VERSION.SDK_INT,
            hasColorEffect = true,
            agslApplied = false,
            lutAvailable = true,
        )
        assertEquals(ColorPipelineMode.BITMAP_LUT, mode)

        val lut = PrecomputedColorLut.build(MangaFilterPresetId.WARM_PAPER.filter, invertedColors = true)
        val bmp = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
        try {
            assertTrue(lut.applyInPlace(bmp))
            assertTrue(Color.red(bmp.getPixel(1, 1)) < 128)
        } finally {
            bmp.recycle()
        }
    }

    @Test
    fun nativeReaderSettingsIsolatesEinkAndProtectsWebAndGlobalKeysOnImport() {
        val settingsStore = JSONObject()
        val patches = mutableListOf<JSONObject>()
        val webPreset = MangaFilterPresetId.WARM_PAPER.filter
        val webPayload = JSONObject()
            .put("webUI_customFilter", JSONObject().put("mangaFilter", webPreset.toJson()).toString())
            .toString()
        settingsStore.put("webui.reader.series.gate-series", JSONObject().put("value", webPayload))

        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val (code, body) = synchronized(settingsStore) {
                when {
                    request.url.encodedPath == "/api/v1/users/me" -> 200 to """{"id":"gate-user"}"""
                    request.url.encodedPath.endsWith("/list") -> 200 to settingsStore.toString()
                    request.method == "PATCH" -> {
                        val raw = Buffer().apply { requireNotNull(request.body).writeTo(this) }.readUtf8()
                        val patch = JSONObject(raw)
                        patches.add(patch)
                        val key = patch.keys().next()
                        val existing = JSONObject(settingsStore.optJSONObject(key)?.getString("value") ?: "{}")
                        val changes = patch.getJSONObject(key).getJSONObject("changes")
                        for (field in changes.keys()) {
                            if (changes.isNull(field)) existing.remove(field) else existing.put(field, changes.get(field))
                        }
                        settingsStore.put(key, JSONObject().put("value", existing.toString()))
                        204 to ""
                    }
                    else -> 404 to ""
                }
            }
            Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message("OK")
                .body(body.toResponseBody())
                .build()
        }.build()

        val origin = ServerOrigin.parse("https://gate.example.com")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=gate-${UUID.randomUUID()}")
        val api = ReaderApi(ReaderPreferences.Session(origin, false), foregroundClient = client)
        runBlocking { api.identify() }

        // 1. E-ink mode strictly returns null and performs zero writes.
        val eink = NativeReaderSettings(api, "gate-series", einkMode = true)
        runBlocking { eink.load() }
        assertNull(eink.snapshot().webSeriesMangaFilter)
        assertNull(eink.importWebSeriesMangaFilter())
        assertEquals(0, patches.size)

        // 2. Color mode imports ONLY to android.reader.series.gate-series without touching global or webui.*.
        val color = NativeReaderSettings(api, "gate-series", einkMode = false)
        runBlocking { color.load() }
        assertEquals(webPreset, color.snapshot().webSeriesMangaFilter)
        assertEquals(webPreset, color.importWebSeriesMangaFilter())

        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        while (System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idleFor(20, TimeUnit.MILLISECONDS)
            if (patches.size >= 1 && !ReaderWrites.settings.isLocked) break
            Thread.sleep(10)
        }
        assertEquals(1, patches.size)
        val patchedKeys = patches.flatMap { it.keys().asSequence().toList() }.toSet()
        assertEquals(setOf("android.reader.series.gate-series"), patchedKeys)
        assertEquals(webPayload, settingsStore.getJSONObject("webui.reader.series.gate-series").getString("value"))
        assertFalse(settingsStore.has("android.reader.global"))
    }

    @Test
    fun bubbleCoordinatorZeroNetworkBoundaryAndAndroidMkExplicitSixSourcesGate() {
        // 1. Reflection gate on BubbleDetectionCoordinator constructors: must NEVER accept ReaderApi or OkHttpClient.
        for (ctor in BubbleDetectionCoordinator::class.java.declaredConstructors) {
            for (param in ctor.parameterTypes) {
                assertFalse(
                    "BubbleDetectionCoordinator must not depend on ${param.name}",
                    param == ReaderApi::class.java || param == OkHttpClient::class.java,
                )
            }
        }

        val androidRoot = locateAndroidDir()

        // 2. Source-level gate across Android bubble module: strictly zero network or uncached archive fetches.
        val bubbleSources = listOf(
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt",
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectorNative.kt",
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectorSpi.kt",
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleGeometry.kt",
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/ReaderBubbleMagnifierOverlay.kt",
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/NaturalBubbleStickerOverlay.kt",
        )
        val forbiddenTokens = listOf("ReaderApi", "OkHttpClient", "HttpURLConnection", "api.image(", "store.open(", "fetchPage")
        for (rel in bubbleSources) {
            val file = File(androidRoot, rel)
            assertTrue("Missing bubble source file: ${file.absolutePath}", file.isFile)
            val content = file.readText(Charsets.UTF_8)
            for (token in forbiddenTokens) {
                assertFalse("Forbidden network/fetch reference '$token' found in $rel", content.contains(token))
            }
        }

        // 3. NDK Android.mk & Application.mk lock gate: explicit 6 .cpp list, zero wildcard, APP_STL := none, 16KB page alignment.
        val androidMk = File(androidRoot, "app/src/main/jni/Android.mk")
        assertTrue(androidMk.isFile)
        val mkText = androidMk.readText(Charsets.UTF_8)
        assertFalse("Android.mk must not use wildcard for JNI sources", mkText.contains("wildcard"))
        val expectedCppSources = listOf(
            "manga_resample_jni.cpp",
            "spatial_filter_core.cpp",
            "color_lut_core.cpp",
            "bubble_detector_core.cpp",
            "bubble_micro_unet_core.cpp",
            "bubble_detector_jni.cpp",
        )
        for (src in expectedCppSources) {
            assertTrue("Android.mk must explicitly list $src", mkText.contains(src))
        }
        val listedCpp = Regex("""\b[a-zA-Z0-9_]+\.cpp\b""").findAll(mkText).map { it.value }.toList()
        assertEquals("Android.mk must list exactly 6 explicit .cpp files", expectedCppSources.size, listedCpp.size)
        assertTrue("Android.mk must enforce 16KB ELF page alignment", mkText.contains("max-page-size=16384"))

        val appMk = File(androidRoot, "app/src/main/jni/Application.mk")
        assertTrue(appMk.isFile)
        assertTrue("Application.mk must lock APP_STL := none", appMk.readText(Charsets.UTF_8).contains("APP_STL := none"))

        // 4. Zero-STL & Cortex-A9 safety gate on bubble_micro_unet_core.{h,cpp}: no STL/JNI/Android headers and zero vfmaq_f32.
        val forbiddenCoreHeaders = listOf("<vector>", "<string>", "<algorithm>", "<jni.h>", "<android/")
        for (coreName in listOf("bubble_micro_unet_core.h", "bubble_micro_unet_core.cpp")) {
            val coreFile = File(androidRoot, "app/src/main/jni/$coreName")
            assertTrue("Missing $coreName", coreFile.isFile)
            val codeOnly = stripCLikeComments(coreFile.readText(Charsets.UTF_8))
            for (hdr in forbiddenCoreHeaders) {
                assertFalse("$coreName must forbid $hdr", codeOnly.contains(hdr))
            }
            assertFalse("$coreName must forbid vfmaq_f32 for ARMv7 Cortex-A9 safety", codeOnly.contains("vfmaq_f32"))
        }

        // 5. E-ink flavor & shared main assets MUST contain zero .mabm weights; standard flavor owns a valid arch=2/3 .mabm.
        assertEquals("bubble_micro_unet_v2.mabm", BubbleDetectorNative.MICRO_UNET_ASSET_NAME)
        assertEquals(64, BubbleDetectorNative.MICRO_UNET_MIN_BYTES)
        assertTrue(
            "MICRO_UNET_MAX_BYTES must accommodate both arch=2 and arch=3 models",
            BubbleDetectorNative.MICRO_UNET_MAX_BYTES >= 221_508,
        )
        val standardMabm = File(androidRoot, "app/src/standard/assets/bubble_micro_unet_v2.mabm")
        assertTrue("standard flavor must bundle bubble_micro_unet_v2.mabm", standardMabm.isFile)
        val mabmBytes = standardMabm.readBytes()
        assertTrue(
            "standard .mabm size ${mabmBytes.size} out of bounds [${BubbleDetectorNative.MICRO_UNET_MIN_BYTES}, ${BubbleDetectorNative.MICRO_UNET_MAX_BYTES}]",
            mabmBytes.size in BubbleDetectorNative.MICRO_UNET_MIN_BYTES..BubbleDetectorNative.MICRO_UNET_MAX_BYTES,
        )
        validateMabmAssetHeaderAndCrc(mabmBytes, standardMabm.name)
        // Exercise the dynamic arch=3 (320x320, dual-head) and arch=4 (384x384 W8A32, 256x256 FP16,
        // v4-Web-Fast S=320 cb=416, & v4-App-Pro S=384 cb=624) header + CRC32 validators.
        validateMabmAssetHeaderAndCrc(buildSyntheticArch3Mabm(inputSize = 320, nBot = 4, outChannels = 2), "synthetic_arch3_320")
        val synthArch4W8 = buildSyntheticArch4Mabm(inputSize = 384, quantMode = 1)
        assertEquals("Default arch=4 W8A32 file size must be exact 588,078 B", 588_078, synthArch4W8.size)
        validateMabmAssetHeaderAndCrc(synthArch4W8, "synthetic_arch4_384_w8a32")
        validateMabmAssetHeaderAndCrc(
            buildSyntheticArch4Mabm(inputSize = 256, dAttn = 0, numHeads = 0, quantMode = 0),
            "synthetic_arch4_256_fp16_nomhsa",
        )
        val synthWebFast = buildSyntheticArch4Mabm(
            inputSize = 320,
            c0 = 24,
            c1 = 36,
            c2 = 80,
            c3 = 176,
            cb = 416,
            nBot = 4,
            cr = 24,
            outChannels = 3,
            inChannels = 5,
            dAttn = 96,
            numHeads = 4,
            quantMode = 1,
        )
        assertTrue(
            "v4-Web-Fast S=320 cb=416 must fit within 1.5 MiB budget, got ${synthWebFast.size}",
            synthWebFast.size <= 1_572_864,
        )
        validateMabmAssetHeaderAndCrc(synthWebFast, "synthetic_v4_web_fast_320_cb416")
        val synthAppPro = buildSyntheticArch4Mabm(
            inputSize = 384,
            c0 = 28,
            c1 = 48,
            c2 = 112,
            c3 = 256,
            cb = 624,
            nBot = 4,
            cr = 32,
            outChannels = 3,
            inChannels = 5,
            dAttn = 128,
            numHeads = 8,
            quantMode = 1,
        )
        assertTrue(
            "v4-App-Pro S=384 cb=624 must fit within 3.0 MiB budget, got ${synthAppPro.size}",
            synthAppPro.size <= 3_145_728,
        )
        validateMabmAssetHeaderAndCrc(synthAppPro, "synthetic_v4_app_pro_384_cb624")
        val badCbOverCap = buildSyntheticArch4Mabm(
            inputSize = 384,
            c0 = 28,
            c1 = 48,
            c2 = 112,
            c3 = 256,
            cb = 772,
            nBot = 4,
            cr = 32,
            outChannels = 3,
            inChannels = 5,
            dAttn = 128,
            numHeads = 8,
            quantMode = 1,
        )
        assertTrue(
            "arch=4 validator must reject cb=772 (> 768)",
            runCatching { validateMabmAssetHeaderAndCrc(badCbOverCap, "bad_arch4_cb772") }.isFailure,
        )
        // Verify arch=4 validator strictly rejects non-zero reserved byte [56..63] and mismatched scaleCount.
        val badReserved = synthArch4W8.copyOf().also { it[63] = 1 }
        assertTrue(
            "arch=4 validator must reject non-zero reserved byte [63]",
            runCatching { validateMabmAssetHeaderAndCrc(badReserved, "bad_arch4_reserved") }.isFailure,
        )
        val badScaleCount = synthArch4W8.copyOf().also {
            ByteBuffer.wrap(it, 0, 64).order(ByteOrder.LITTLE_ENDIAN).putInt(52, 0)
        }
        assertTrue(
            "arch=4 validator must reject mismatched scaleCount",
            runCatching { validateMabmAssetHeaderAndCrc(badScaleCount, "bad_arch4_scale_count") }.isFailure,
        )
        // Exercise dynamic arch=5 (StripDW 15x1/1x15, even channels, quantMode in {1, 2}) validator.
        val synthArch5Unified = buildSyntheticArch5Mabm(
            inputSize = 384,
            c0 = 20,
            c1 = 36,
            c2 = 80,
            c3 = 176,
            cb = 400,
            nBot = 4,
            cr = 24,
            outChannels = 3,
            inChannels = 5,
            dAttn = 96,
            numHeads = 4,
            quantMode = 2,
        )
        validateMabmAssetHeaderAndCrc(synthArch5Unified, "synthetic_arch5_unified_384_w8a8")
        val spec4Match = computeArch4MabmSpec(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 1)
        val spec5Match = computeArch5MabmSpec(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 2)
        assertEquals(spec4Match.weights + 30L * (36L + 80L), spec5Match.weights)
        assertEquals(spec4Match.biases + 2L * (36L + 80L), spec5Match.biases)
        assertEquals(spec5Match.biases, spec5Match.scales)

        val synthArch5Even22 = buildSyntheticArch5Mabm(
            inputSize = 384,
            c0 = 22,
            c1 = 40,
            c2 = 92,
            c3 = 208,
            cb = 480,
            nBot = 4,
            cr = 24,
            outChannels = 3,
            inChannels = 5,
            dAttn = 96,
            numHeads = 4,
            quantMode = 2,
        )
        validateMabmAssetHeaderAndCrc(synthArch5Even22, "synthetic_arch5_c0_22_384_w8a8")
        val synthArch5Q1 = buildSyntheticArch5Mabm(
            inputSize = 320,
            c0 = 20,
            c1 = 32,
            c2 = 72,
            c3 = 160,
            cb = 400,
            nBot = 4,
            cr = 20,
            outChannels = 3,
            inChannels = 5,
            dAttn = 96,
            numHeads = 4,
            quantMode = 1,
        )
        validateMabmAssetHeaderAndCrc(synthArch5Q1, "synthetic_arch5_320_w8a32")
        assertTrue(
            "arch=5 validator must reject quantMode=0",
            runCatching {
                validateMabmAssetHeaderAndCrc(
                    buildSyntheticArch5Mabm(inputSize = 384, quantMode = 0),
                    "bad_arch5_q0",
                )
            }.isFailure,
        )
        assertTrue(
            "arch=5 validator must reject odd channel c0=21",
            runCatching {
                validateMabmAssetHeaderAndCrc(
                    buildSyntheticArch5Mabm(inputSize = 384, c0 = 21, quantMode = 2),
                    "bad_arch5_odd_c0",
                )
            }.isFailure,
        )
        val badArch5Reserved = synthArch5Unified.copyOf().also { it[63] = 1 }
        assertTrue(
            "arch=5 validator must reject non-zero reserved byte [63]",
            runCatching { validateMabmAssetHeaderAndCrc(badArch5Reserved, "bad_arch5_reserved") }.isFailure,
        )
        val badArch5WeightCount = synthArch5Unified.copyOf().also {
            ByteBuffer.wrap(it, 0, 64).order(ByteOrder.LITTLE_ENDIAN).putInt(16, spec5Match.weights.toInt() - 1)
        }
        assertTrue(
            "arch=5 validator must reject mismatched weightCount",
            runCatching { validateMabmAssetHeaderAndCrc(badArch5WeightCount, "bad_arch5_weight_count") }.isFailure,
        )
        val badArch5Crc = synthArch5Unified.copyOf().also { it[64] = (it[64].toInt() xor 0xFF).toByte() }
        assertTrue(
            "arch=5 validator must reject corrupted payload CRC32",
            runCatching { validateMabmAssetHeaderAndCrc(badArch5Crc, "bad_arch5_crc") }.isFailure,
        )
        val legacyV1Mabm = File(androidRoot, "app/src/standard/assets/bubble_micro_unet_v1.mabm")
        assertFalse("legacy bubble_micro_unet_v1.mabm must be removed", legacyV1Mabm.exists())
        for (forbiddenDirRel in listOf("app/src/eink/assets", "app/src/main/assets")) {
            val dir = File(androidRoot, forbiddenDirRel)
            val mabmFiles = if (dir.isDirectory) {
                dir.walkTopDown().filter { it.isFile && it.name.endsWith(".mabm", ignoreCase = true) }.toList()
            } else {
                emptyList()
            }
            assertTrue("$forbiddenDirRel must not contain any .mabm weight files, found: $mabmFiles", mabmFiles.isEmpty())
        }

        // 5b. Rev44-P2-4 / 3A-P2-2 / 3A-P2-3 JNI arena lifecycle release & pre-lock cancelGen sampling gate:
        val jniFile = File(androidRoot, "app/src/main/jni/bubble_detector_jni.cpp")
        assertTrue(jniFile.isFile)
        val jniCode = stripCLikeComments(jniFile.readText(Charsets.UTF_8))
        assertTrue(
            "bubble_detector_jni.cpp must export releaseMicroUNetArenaNative",
            jniCode.contains("releaseMicroUNetArenaNative") && jniCode.contains("bubbleMicroUNetArenaFree"),
        )
        val predictFnStart = jniCode.indexOf("predictBubbleMaskNative(")
        val cutoutFnStart = jniCode.indexOf("applyGuidedStickerCutoutNative(")
        assertTrue("Missing predictBubbleMaskNative in bubble_detector_jni.cpp", predictFnStart >= 0 && cutoutFnStart > predictFnStart)
        val predictBody = jniCode.substring(predictFnStart, cutoutFnStart)
        val sampleCancelGenIdx = predictBody.indexOf("expectedCancelGen = __atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE)")
        val firstMutexLockIdx = predictBody.indexOf("pthread_mutex_lock(&gMicroUNetMutex)")
        val unlockIdx = predictBody.indexOf("locked.unlock()")
        val lastUnlockIdx = predictBody.lastIndexOf("locked.unlock()")
        assertTrue(
            "predictBubbleMaskNative must sample expectedCancelGen with __ATOMIC_ACQUIRE strictly BEFORE acquiring gMicroUNetMutex (3A-P2-2)",
            sampleCancelGenIdx >= 0 && firstMutexLockIdx > sampleCancelGenIdx,
        )
        assertTrue(
            "predictBubbleMaskNative must release AndroidBitmap_lockPixels via locked.unlock() strictly BEFORE acquiring gMicroUNetMutex (§6.11)",
            unlockIdx >= 0 && firstMutexLockIdx > unlockIdx && firstMutexLockIdx > lastUnlockIdx,
        )

        // 5c. Track B3F-P2-2 / v4.4.3 / v4.5.0 JNI physical-page *Clipped API boundary gate
        //     (Out-of-page probability zeroing and 384->256 classic fallback behavior are verified
        //      directly at pixel level in host_bubble_detector_test.cpp).
        assertTrue(
            "predictBubbleMaskNative must call bubbleMicroUNetForwardV4(",
            predictBody.contains("bubbleMicroUNetForwardV4("),
        )
        assertTrue(
            "predictBubbleMaskNative must call predictClassicBubbleMask256Clipped(",
            predictBody.contains("predictClassicBubbleMask256Clipped("),
        )
        assertTrue(
            "predictBubbleMaskNative must prepare 384/320 -> 256 classic fallback via core helper",
            predictBody.contains("bubblePrepareClassicFallback256("),
        )
        assertFalse(
            "predictBubbleMaskNative must not call unclipped predictClassicBubbleMask256(",
            predictBody.contains("predictClassicBubbleMask256("),
        )
        assertTrue(
            "predictBubbleMaskNative must call extractTightBubbleBoundsWithBarrierV4(",
            predictBody.contains("extractTightBubbleBoundsWithBarrierV4("),
        )
        assertFalse(
            "predictBubbleMaskNative must not call unclipped extractTightBubbleBoundsWithBarrier256(",
            predictBody.contains("extractTightBubbleBoundsWithBarrier256("),
        )
        assertFalse(
            "predictBubbleMaskNative must not call unclipped extractTightBubbleBounds256(",
            predictBody.contains("extractTightBubbleBounds256("),
        )
        assertTrue(
            "bubble_detector_jni.cpp must export getMicroUNetInChannelsNative",
            jniCode.contains("getMicroUNetInChannelsNative"),
        )

        val nextExternAfterCutout = jniCode.indexOf("extern \"C\"", cutoutFnStart)
        val cutoutBody = if (nextExternAfterCutout > cutoutFnStart) {
            jniCode.substring(cutoutFnStart, nextExternAfterCutout)
        } else {
            jniCode.substring(cutoutFnStart)
        }
        assertTrue(
            "applyGuidedStickerCutoutNative must call applyGuidedStickerCutoutRgbaDualClipped(",
            cutoutBody.contains("applyGuidedStickerCutoutRgbaDualClipped("),
        )
        assertFalse(
            "applyGuidedStickerCutoutNative must not call unclipped applyGuidedStickerCutoutRgba(",
            cutoutBody.contains("applyGuidedStickerCutoutRgba("),
        )

        val activityFile = File(androidRoot, "app/src/main/java/io/github/xjogger/fakekomga115/NativeReaderActivity.kt")
        assertTrue(activityFile.isFile)
        val activityCode = stripCLikeComments(activityFile.readText(Charsets.UTF_8))
        assertTrue(
            "NativeReaderActivity must call releaseMicroUNetArena() onTrimMemory and onDestroy",
            activityCode.contains("TRIM_MEMORY_RUNNING_LOW") &&
                activityCode.contains("BubbleDetectorNative.releaseMicroUNetArena()"),
        )

        val coordFile = File(
            androidRoot,
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt",
        )
        assertTrue(coordFile.isFile)
        val coordCode = stripCLikeComments(coordFile.readText(Charsets.UTF_8))
        val onPageChangedMatch = Regex("""fun\s+onPageChanged\s*\(\s*\)\s*\{([^}]*)\}""").find(coordCode)
        assertNotNull("BubbleDetectionCoordinator.kt must define onPageChanged()", onPageChangedMatch)
        assertTrue(
            "onPageChanged() must synchronously release JNI MicroUNet arena (3A-P2-3 / §6.11)",
            onPageChangedMatch!!.groupValues[1].contains("BubbleDetectorNative.releaseMicroUNetArena()"),
        )
        val tripBreakerBody = extractBalancedBlockAfter(coordCode, "fun tripCircuitBreaker(")
        assertTrue(
            "tripCircuitBreaker() must synchronously release JNI MicroUNet arena (§6.11)",
            tripBreakerBody.contains("BubbleDetectorNative.releaseMicroUNetArena()"),
        )

        // 5d. ProGuard SSIV keep rule (ColorFilteredRegionDecoder 5-field reflection) & PagerViewer SSIV TilesInitTask OOM/LinkageError guard (§6.10).
        val proguardFile = File(androidRoot, "app/proguard-rules.pro")
        assertTrue("Missing proguard-rules.pro", proguardFile.isFile)
        val proguardText = proguardFile.readText(Charsets.UTF_8)
        assertTrue(
            "proguard-rules.pro must retain -keep class com.davemorrissey.labs.subscaleview.** { *; } for ColorFilteredRegionDecoder reflection",
            proguardText.contains("-keep class com.davemorrissey.labs.subscaleview.** { *; }"),
        )

        val pagerViewerFile = File(
            androidRoot,
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/PagerViewer.kt",
        )
        assertTrue("Missing PagerViewer.kt", pagerViewerFile.isFile)
        val pagerViewerCode = stripCLikeComments(pagerViewerFile.readText(Charsets.UTF_8))
        val setExecutorBlock = extractBalancedBlockAfter(pagerViewerCode, ".setExecutor")
        assertTrue(
            "PagerViewer.kt .setExecutor must catch OutOfMemoryError to prevent SSIV TilesInitTask OOM crash (§6.10)",
            setExecutorBlock.contains("OutOfMemoryError"),
        )
        assertTrue(
            "PagerViewer.kt .setExecutor must catch LinkageError to prevent SSIV native decoder crash (§6.10)",
            setExecutorBlock.contains("LinkageError"),
        )

        // 6. NaturalBubbleStickerOverlay dual-layer anti-halo gate: shadowBitmap Image MUST NOT attach agslImageModifier!
        val stickerOverlayFile = File(
            androidRoot,
            "app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/NaturalBubbleStickerOverlay.kt",
        )
        assertTrue(stickerOverlayFile.isFile)
        val overlayCode = stripCLikeComments(stickerOverlayFile.readText(Charsets.UTF_8))
        val shadowBlockMatch = Regex("""if\s*\(\s*shadowBitmap\s*!=\s*null\s*\)\s*\{([^}]*)\}""").find(overlayCode)
        assertNotNull("NaturalBubbleStickerOverlay must render dedicated shadowBitmap block", shadowBlockMatch)
        val shadowBlock = shadowBlockMatch!!.groupValues[1]
        assertTrue("shadowBitmap block must draw shadowImageBitmap", shadowBlock.contains("shadowImageBitmap"))
        assertFalse(
            "shadowBitmap layer must NEVER attach agslImageModifier (causes inverted white halo on API 33+)",
            shadowBlock.contains("agslImageModifier") || shadowBlock.contains("renderEffect"),
        )
        assertTrue(
            "foreground layer must attach agslImageModifier",
            overlayCode.contains(".then(agslImageModifier)"),
        )
    }

    @Test
    fun v442BubbleStickerContractAndAntiBleedInvariantsGate() {
        val androidRoot = locateAndroidDir()

        // 1. Channel-4 v2.2 hybrid cavity-aware prior constants in bubble_micro_unet_core.h
        val unetH = stripCLikeComments(File(androidRoot, "app/src/main/jni/bubble_micro_unet_core.h").readText(Charsets.UTF_8))
        assertTrue("Expected BUBBLE_MABM_TAP_SIGMA_NEAR = 14.0f", unetH.contains("BUBBLE_MABM_TAP_SIGMA_NEAR = 14.0f"))
        assertTrue("Expected BUBBLE_MABM_TAP_SIGMA_FAR = 56.0f", unetH.contains("BUBBLE_MABM_TAP_SIGMA_FAR = 56.0f"))
        assertTrue("Expected BUBBLE_MABM_TAP_WEIGHT_NEAR = 0.28f", unetH.contains("BUBBLE_MABM_TAP_WEIGHT_NEAR = 0.28f"))
        assertTrue("Expected BUBBLE_MABM_TAP_WEIGHT_FAR = 0.42f", unetH.contains("BUBBLE_MABM_TAP_WEIGHT_FAR = 0.42f"))
        assertTrue("Expected BUBBLE_MABM_TAP_WEIGHT_CAV = 0.30f", unetH.contains("BUBBLE_MABM_TAP_WEIGHT_CAV = 0.30f"))
        assertTrue("Expected BUBBLE_MABM_CAV_PULL_ALPHA = 0.45f", unetH.contains("BUBBLE_MABM_CAV_PULL_ALPHA = 0.45f"))
        assertTrue("Expected BUBBLE_MABM_CAV_WHITE_LUMA_MIN = 192u", unetH.contains("BUBBLE_MABM_CAV_WHITE_LUMA_MIN = 192u"))
        assertTrue("Expected BUBBLE_MABM_ARCH_V4_ID = 4u", unetH.contains("BUBBLE_MABM_ARCH_V4_ID = 4u"))
        assertTrue("Expected BUBBLE_MABM_ARCH_V5_ID = 5u", unetH.contains("BUBBLE_MABM_ARCH_V5_ID = 5u"))
        assertTrue("Expected BUBBLE_MABM_MAX_INPUT_SIZE = 384u", unetH.contains("BUBBLE_MABM_MAX_INPUT_SIZE = 384u"))
        assertTrue(
            "bubble_micro_unet_core.h must declare arch=4 and arch=5 C APIs",
            unetH.contains("bubbleComputeArch4ParamCounts(") &&
                unetH.contains("bubbleComputeArch5ParamCounts(") &&
                unetH.contains("bubbleComputeCornerSafeGeodesicCh4(") &&
                unetH.contains("bubbleBuildMicroUNetInputRgbaV4(") &&
                unetH.contains("bubbleMicroUNetForwardV4(") &&
                unetH.contains("extractTightBubbleBoundsWithBarrierV4("),
        )

        // 2. bubble_micro_unet_core.cpp: compile pragma, SIMD/pthread platform guards, and zero-libm ABI contract
        //    (Stage-3/Stage-4 pixel-level algorithm behavior is verified in host_bubble_detector_test.cpp).
        val unetCpp = stripCLikeComments(File(androidRoot, "app/src/main/jni/bubble_micro_unet_core.cpp").readText(Charsets.UTF_8))
        assertTrue(
            "bubble_micro_unet_core.cpp must disable clang FP contraction (#pragma clang fp contract(off)) for cross-platform parity",
            unetCpp.contains("#if defined(__clang__)") &&
                unetCpp.contains("#pragma clang fp contract(off)"),
        )
        assertTrue(
            "bubble_micro_unet_core.cpp must support WASM SIMD128 and restrict Android pthread pool to arm64 only",
            unetCpp.contains("#elif defined(__wasm_simd128__)") &&
                unetCpp.contains("#if (defined(__ANDROID__) && defined(__aarch64__)) || defined(BUBBLE_ENABLE_PTHREAD_POOL)"),
        )
        assertTrue(
            "bubble_micro_unet_core.cpp must forbid vfmaq_f32 and libm sinf/cosf/powf calls for deterministic cross-arch ABI parity",
            !unetCpp.contains("vfmaq_f32") &&
                !Regex("""\b(sinf|cosf|powf)\s*\(""").containsMatchIn(unetCpp),
        )
        assertTrue(
            "bubble_micro_unet_core.cpp must implement bubbleDownsampleSquareRgbaTo256 & bubblePrepareClassicFallback256",
            unetCpp.contains("bubbleDownsampleSquareRgbaTo256(") && unetCpp.contains("bubblePrepareClassicFallback256("),
        )

        // 3. Public C header config defaults & JNI delegation boundary (algorithm internals tested in host_bubble_detector_test.cpp).
        val detH = stripCLikeComments(File(androidRoot, "app/src/main/jni/bubble_detector_core.h").readText(Charsets.UTF_8))
        assertTrue(
            "bubbleLocalConfigDefault must expand to minRadius=280, maxRadius=720, radiusRatio=0.65f",
            detH.contains("cfg.minRadius = 280;") &&
                detH.contains("cfg.maxRadius = 720;") &&
                detH.contains("cfg.radiusRatio = 0.65f;"),
        )
        val detJni = stripCLikeComments(File(androidRoot, "app/src/main/jni/bubble_detector_jni.cpp").readText(Charsets.UTF_8))
        assertTrue(
            "detectLocalNative must reuse bubbleLocalConfigDefault() without hardcoded legacy radius overrides",
            detJni.contains("bubbleLocalConfigDefault()") &&
                !detJni.contains("cfg.minRadius") &&
                !detJni.contains("cfg.maxRadius") &&
                !detJni.contains("cfg.radiusRatio"),
        )

        // 4. Kotlin architectural constants & UI/coordinator entrypoints (geometry & R6/R8-c behaviors
        //    are verified dynamically in BubbleGeometryTest and BubbleDetectionCoordinatorTest).
        val coordKt = stripCLikeComments(
            File(androidRoot, "app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt").readText(Charsets.UTF_8),
        )
        assertTrue(
            "BubbleDetectionCoordinator must keep 3686 MiB standard gate, 2-hop cap, and R6/R8-c contract constants",
            coordKt.contains("STANDARD_MIN_RAM_BYTES: Long = 3686L * 1024L * 1024L") &&
                coordKt.contains("MAX_WALL_HIT_EXPANSION_HOPS: Int = 2") &&
                coordKt.contains("SINGLE_TAP_TIER2_RESCUE_MIN_SCORE: Float = 0.34f") &&
                coordKt.contains("BubbleGeometry.computeStickerSeed(") &&
                coordKt.contains("BubbleGeometry.computeAdaptiveStickerRoi("),
        )

        // 5. Rev441-P1-4 & 4 GiB UI gate in NativeReaderActivity.kt
        val activityKt = stripCLikeComments(
            File(androidRoot, "app/src/main/java/io/github/xjogger/fakekomga115/NativeReaderActivity.kt").readText(Charsets.UTF_8),
        )
        assertTrue(
            "NativeReaderActivity must handle Rev441-P1-4 backdrop long-press dismissal and 4 GiB UI unavailable reason",
            activityKt.contains("dispatchBubbleBackdropLongPress(") &&
                activityKt.contains("resolveBubbleUnavailableReason("),
        )
    }

    @Test
    fun productionSourcesForbidHttpUrlConnectionAndOpenConnection() {
        val androidRoot = locateAndroidDir()
        val prodRoots = listOf(
            File(androidRoot, "app/src/main/java"),
            File(androidRoot, "app/src/standard/java"),
            File(androidRoot, "app/src/eink/java"),
        )
        val httpUrlConnRegex = Regex("""\bHttpURLConnection\b""")
        val openConnRegex = Regex("""\.openConnection\s*\(""")
        val violations = mutableListOf<String>()
        var scannedCount = 0

        for (root in prodRoots) {
            assertTrue("Missing Android production source root: ${root.absolutePath}", root.isDirectory)
            root.walkTopDown()
                .filter { it.isFile && (it.name.endsWith(".java") || it.name.endsWith(".kt")) }
                .forEach { file ->
                    scannedCount++
                    val rel = file.relativeTo(androidRoot).path.replace('\\', '/')
                    val codeOnly = stripCLikeComments(file.readText(Charsets.UTF_8))
                    if (httpUrlConnRegex.containsMatchIn(codeOnly)) {
                        violations.add("$rel: forbidden HttpURLConnection reference")
                    }
                    if (openConnRegex.containsMatchIn(codeOnly)) {
                        violations.add("$rel: forbidden URL.openConnection() call")
                    }
                }
        }

        assertTrue("Expected production Android sources to be scanned", scannedCount >= 30)
        assertTrue(
            "All Android production networking must use OkHttpClient via ServerHttp:\n${violations.joinToString("\n")}",
            violations.isEmpty(),
        )
    }

    private fun validateMabmAssetHeaderAndCrc(bytes: ByteArray, label: String) {
        assertTrue("$label must be at least 64 bytes", bytes.size >= 64)
        assertEquals("$label magic[0] must be 'M'", 'M'.code.toByte(), bytes[0])
        assertEquals("$label magic[1] must be 'A'", 'A'.code.toByte(), bytes[1])
        assertEquals("$label magic[2] must be 'B'", 'B'.code.toByte(), bytes[2])
        assertEquals("$label magic[3] must be 'M'", 'M'.code.toByte(), bytes[3])

        val header = ByteBuffer.wrap(bytes, 0, 64).order(ByteOrder.LITTLE_ENDIAN)
        val version = header.getInt(4).toLong() and 0xFFFF_FFFFL
        val archId = header.getInt(8).toLong() and 0xFFFF_FFFFL
        val inputSize = header.getInt(12).toLong() and 0xFFFF_FFFFL
        val weightCount = header.getInt(16).toLong() and 0xFFFF_FFFFL
        val biasCount = header.getInt(20).toLong() and 0xFFFF_FFFFL
        val headerCrc32 = header.getInt(24).toLong() and 0xFFFF_FFFFL

        assertEquals("$label must use MABM version 2", 2L, version)

        val crc = CRC32().apply { update(bytes, 64, bytes.size - 64) }.value
        assertEquals("$label payload CRC32 mismatch", headerCrc32, crc)

        when (archId) {
            2L -> {
                assertEquals("$label arch=2 inputSize must be 256", 256L, inputSize)
                assertEquals("$label arch=2 weightCount mismatch", 106_512L, weightCount)
                assertEquals("$label arch=2 biasCount mismatch", 2_105L, biasCount)
                assertEquals("$label arch=2 exact file length must be 221,508 B", 221_508L, bytes.size.toLong())
            }
            3L -> {
                assertTrue(
                    "$label arch=3 inputSize must be 256 or 320, got $inputSize",
                    inputSize == 256L || inputSize == 320L,
                )
                val c0 = header.getShort(28).toInt() and 0xFFFF
                val c1 = header.getShort(30).toInt() and 0xFFFF
                val c2 = header.getShort(32).toInt() and 0xFFFF
                val c3 = header.getShort(34).toInt() and 0xFFFF
                val cb = header.getShort(36).toInt() and 0xFFFF
                val nBot = header.getShort(38).toInt() and 0xFFFF
                val cr = header.getShort(40).toInt() and 0xFFFF
                val outChannels = header.getShort(42).toInt() and 0xFFFF
                for (i in 44 until 64) {
                    assertEquals("$label arch=3 reserved header byte[$i] must be 0", 0.toByte(), bytes[i])
                }
                for (ch in listOf(c0, c1, c2, c3, cb, cr)) {
                    assertTrue("$label arch=3 invalid channel width $ch", ch in 2..1024 && (ch and 1) == 0)
                }
                assertTrue("$label arch=3 nBot must be 3 or 4, got $nBot", nBot == 3 || nBot == 4)
                assertTrue("$label arch=3 outChannels must be 1 or 2, got $outChannels", outChannels == 1 || outChannels == 2)

                val (expectedW, expectedB, expectedBytes) = computeArch3MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels)
                assertEquals("$label arch=3 weightCount mismatch", expectedW, weightCount)
                assertEquals("$label arch=3 biasCount mismatch", expectedB, biasCount)
                assertEquals("$label arch=3 dynamic byte length mismatch", expectedBytes, bytes.size.toLong())
            }
            4L -> {
                assertTrue(
                    "$label arch=4 inputSize must be 256, 320, or 384, got $inputSize",
                    (inputSize == 256L || inputSize == 320L || inputSize == 384L) && (inputSize and 15L) == 0L,
                )
                val c0 = header.getShort(28).toInt() and 0xFFFF
                val c1 = header.getShort(30).toInt() and 0xFFFF
                val c2 = header.getShort(32).toInt() and 0xFFFF
                val c3 = header.getShort(34).toInt() and 0xFFFF
                val cb = header.getShort(36).toInt() and 0xFFFF
                val nBot = header.getShort(38).toInt() and 0xFFFF
                val cr = header.getShort(40).toInt() and 0xFFFF
                val outChannels = header.getShort(42).toInt() and 0xFFFF
                val inChannels = header.getShort(44).toInt() and 0xFFFF
                val dAttn = header.getShort(46).toInt() and 0xFFFF
                val numHeads = header.getShort(48).toInt() and 0xFFFF
                val quantMode = header.getShort(50).toInt() and 0xFFFF
                val scaleCount = header.getInt(52).toLong() and 0xFFFF_FFFFL
                for (i in 56 until 64) {
                    assertEquals("$label arch=4 reserved header byte[$i] must be 0", 0.toByte(), bytes[i])
                }
                for (ch in listOf(c0, c1, c2, c3, cb)) {
                    assertTrue("$label arch=4 invalid channel width $ch", ch in 8..768 && (ch and 3) == 0)
                }
                assertTrue("$label arch=4 nBot must be in 1..4, got $nBot", nBot in 1..4)
                assertTrue("$label arch=4 cr must be in 8..128 & %4==0, got $cr", cr in 8..128 && (cr and 3) == 0)
                assertTrue("$label arch=4 outChannels must be in 1..3, got $outChannels", outChannels in 1..3)
                assertEquals("$label arch=4 inChannels must be 5", 5, inChannels)
                if (dAttn == 0) {
                    assertEquals("$label arch=4 numHeads must be 0 when dAttn==0", 0, numHeads)
                } else {
                    assertTrue("$label arch=4 dAttn must be in 16..128 & %4==0, got $dAttn", dAttn in 16..128 && (dAttn and 3) == 0)
                    assertTrue("$label arch=4 numHeads must be in {1,2,4,8}, got $numHeads", numHeads in setOf(1, 2, 4, 8))
                    assertEquals("$label arch=4 dAttn must be divisible by numHeads", 0, dAttn % numHeads)
                }
                assertTrue("$label arch=4 quantMode must be 0 or 1, got $quantMode", quantMode == 0 || quantMode == 1)

                val spec4 = computeArch4MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, quantMode)
                assertEquals("$label arch=4 weightCount mismatch", spec4.weights, weightCount)
                assertEquals("$label arch=4 biasCount mismatch", spec4.biases, biasCount)
                assertEquals("$label arch=4 scaleCount mismatch", spec4.scales, scaleCount)
                assertEquals("$label arch=4 dynamic byte length mismatch", spec4.fileBytes, bytes.size.toLong())
            }
            5L -> {
                assertTrue(
                    "$label arch=5 inputSize must be 256, 320, or 384, got $inputSize",
                    (inputSize == 256L || inputSize == 320L || inputSize == 384L) && (inputSize and 15L) == 0L,
                )
                val c0 = header.getShort(28).toInt() and 0xFFFF
                val c1 = header.getShort(30).toInt() and 0xFFFF
                val c2 = header.getShort(32).toInt() and 0xFFFF
                val c3 = header.getShort(34).toInt() and 0xFFFF
                val cb = header.getShort(36).toInt() and 0xFFFF
                val nBot = header.getShort(38).toInt() and 0xFFFF
                val cr = header.getShort(40).toInt() and 0xFFFF
                val outChannels = header.getShort(42).toInt() and 0xFFFF
                val inChannels = header.getShort(44).toInt() and 0xFFFF
                val dAttn = header.getShort(46).toInt() and 0xFFFF
                val numHeads = header.getShort(48).toInt() and 0xFFFF
                val quantMode = header.getShort(50).toInt() and 0xFFFF
                val scaleCount = header.getInt(52).toLong() and 0xFFFF_FFFFL
                for (i in 56 until 64) {
                    assertEquals("$label arch=5 reserved header byte[$i] must be 0", 0.toByte(), bytes[i])
                }
                for (ch in listOf(c0, c1, c2, c3, cb)) {
                    assertTrue("$label arch=5 invalid even channel width $ch", ch in 8..768 && (ch and 1) == 0)
                }
                assertTrue("$label arch=5 nBot must be in 1..4, got $nBot", nBot in 1..4)
                assertTrue("$label arch=5 cr must be in 8..128 & %2==0, got $cr", cr in 8..128 && (cr and 1) == 0)
                assertTrue("$label arch=5 outChannels must be in 1..3, got $outChannels", outChannels in 1..3)
                assertEquals("$label arch=5 inChannels must be 5", 5, inChannels)
                if (dAttn == 0) {
                    assertEquals("$label arch=5 numHeads must be 0 when dAttn==0", 0, numHeads)
                } else {
                    assertTrue("$label arch=5 dAttn must be in 16..128 & %4==0, got $dAttn", dAttn in 16..128 && (dAttn and 3) == 0)
                    assertTrue("$label arch=5 numHeads must be in {1,2,4,8}, got $numHeads", numHeads in setOf(1, 2, 4, 8))
                    assertEquals("$label arch=5 dAttn must be divisible by numHeads", 0, dAttn % numHeads)
                }
                assertTrue("$label arch=5 quantMode must be 1 or 2, got $quantMode", quantMode == 1 || quantMode == 2)

                val spec5 = computeArch5MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, quantMode)
                assertEquals("$label arch=5 weightCount mismatch", spec5.weights, weightCount)
                assertEquals("$label arch=5 biasCount mismatch", spec5.biases, biasCount)
                assertEquals("$label arch=5 scaleCount mismatch", spec5.scales, scaleCount)
                assertEquals("$label arch=5 dynamic byte length mismatch", spec5.fileBytes, bytes.size.toLong())
            }
            else -> error("$label unsupported MABM archId=$archId (expected 2, 3, 4, or 5)")
        }
    }

    private data class Arch4MabmSpecCounts(
        val weights: Long,
        val biases: Long,
        val scales: Long,
        val fileBytes: Long,
    )

    private fun computeArch4MabmSpec(
        c0: Int,
        c1: Int,
        c2: Int,
        c3: Int,
        cb: Int,
        nBot: Int,
        cr: Int,
        outChannels: Int,
        inChannels: Int,
        dAttn: Int,
        quantMode: Int,
    ): Arch4MabmSpecCounts {
        var w = inChannels.toLong() * c0.toLong() * 9L
        var b = c0.toLong()
        fun dsConv(ic: Int, oc: Int) {
            w += ic.toLong() * (9L + oc.toLong())
            b += ic.toLong() + oc.toLong()
        }
        fun dsRes(ch: Int) {
            w += ch.toLong() * (9L + ch.toLong())
            b += 2L * ch.toLong()
        }
        dsRes(c0)
        dsConv(c0, c1)
        dsRes(c1)
        dsConv(c1, c2)
        dsRes(c2)
        dsConv(c2, c3)
        dsRes(c3)
        dsConv(c3, cb)
        repeat(nBot) { dsRes(cb) }
        if (dAttn > 0) {
            w += 3L * dAttn.toLong() * cb.toLong()
            b += 3L * dAttn.toLong()
            w += cb.toLong() * dAttn.toLong()
            b += cb.toLong()
        }
        dsConv(cb + c3, c3)
        dsConv(c3 + c2, c2)
        dsConv(c2 + c1, c1)
        w += (c1 + c0 + inChannels).toLong() * cr.toLong()
        b += cr.toLong()
        dsRes(cr)
        dsRes(cr)
        w += cr.toLong() * outChannels.toLong()
        b += outChannels.toLong()
        val scales = if (quantMode == 1) b else 0L
        val fileBytes = if (quantMode == 1) {
            64L + scales * 2L + w + b * 4L
        } else {
            64L + w * 2L + b * 4L
        }
        return Arch4MabmSpecCounts(weights = w, biases = b, scales = scales, fileBytes = fileBytes)
    }

    private fun buildSyntheticArch4Mabm(
        inputSize: Int = 384,
        c0: Int = 20,
        c1: Int = 32,
        c2: Int = 64,
        c3: Int = 128,
        cb: Int = 320,
        nBot: Int = 3,
        cr: Int = 24,
        outChannels: Int = 3,
        inChannels: Int = 5,
        dAttn: Int = 64,
        numHeads: Int = 4,
        quantMode: Int = 1,
    ): ByteArray {
        val spec = computeArch4MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, quantMode)
        val out = ByteArray(spec.fileBytes.toInt())
        out[0] = 'M'.code.toByte()
        out[1] = 'A'.code.toByte()
        out[2] = 'B'.code.toByte()
        out[3] = 'M'.code.toByte()
        val buf = ByteBuffer.wrap(out).order(ByteOrder.LITTLE_ENDIAN)
        buf.putInt(4, 2)
        buf.putInt(8, 4)
        buf.putInt(12, inputSize)
        buf.putInt(16, spec.weights.toInt())
        buf.putInt(20, spec.biases.toInt())
        buf.putShort(28, c0.toShort())
        buf.putShort(30, c1.toShort())
        buf.putShort(32, c2.toShort())
        buf.putShort(34, c3.toShort())
        buf.putShort(36, cb.toShort())
        buf.putShort(38, nBot.toShort())
        buf.putShort(40, cr.toShort())
        buf.putShort(42, outChannels.toShort())
        buf.putShort(44, inChannels.toShort())
        buf.putShort(46, dAttn.toShort())
        buf.putShort(48, numHeads.toShort())
        buf.putShort(50, quantMode.toShort())
        buf.putInt(52, spec.scales.toInt())
        val crc = CRC32().apply { update(out, 64, out.size - 64) }.value
        buf.putInt(24, crc.toInt())
        return out
    }

    private fun computeArch5MabmSpec(
        c0: Int,
        c1: Int,
        c2: Int,
        c3: Int,
        cb: Int,
        nBot: Int,
        cr: Int,
        outChannels: Int,
        inChannels: Int,
        dAttn: Int,
        quantMode: Int,
    ): Arch4MabmSpecCounts {
        var w = inChannels.toLong() * c0.toLong() * 9L
        var b = c0.toLong()
        fun dsConv(ic: Int, oc: Int) {
            w += ic.toLong() * (9L + oc.toLong())
            b += ic.toLong() + oc.toLong()
        }
        fun dsRes(ch: Int) {
            w += ch.toLong() * (9L + ch.toLong())
            b += 2L * ch.toLong()
        }
        fun dsResWithStrip(ch: Int) {
            w += ch.toLong() * (9L + 15L + 15L + ch.toLong())
            b += 4L * ch.toLong()
        }
        dsRes(c0)
        dsConv(c0, c1)
        dsResWithStrip(c1)
        dsConv(c1, c2)
        dsResWithStrip(c2)
        dsConv(c2, c3)
        dsRes(c3)
        dsConv(c3, cb)
        repeat(nBot) { dsRes(cb) }
        if (dAttn > 0) {
            w += 3L * dAttn.toLong() * cb.toLong()
            b += 3L * dAttn.toLong()
            w += cb.toLong() * dAttn.toLong()
            b += cb.toLong()
        }
        dsConv(cb + c3, c3)
        dsConv(c3 + c2, c2)
        dsConv(c2 + c1, c1)
        w += (c1 + c0 + inChannels).toLong() * cr.toLong()
        b += cr.toLong()
        dsRes(cr)
        dsRes(cr)
        w += cr.toLong() * outChannels.toLong()
        b += outChannels.toLong()
        val scales = if (quantMode == 1 || quantMode == 2) b else 0L
        val fileBytes = if (quantMode == 1 || quantMode == 2) {
            64L + scales * 2L + w + b * 4L
        } else {
            64L + w * 2L + b * 4L
        }
        return Arch4MabmSpecCounts(weights = w, biases = b, scales = scales, fileBytes = fileBytes)
    }

    private fun buildSyntheticArch5Mabm(
        inputSize: Int = 384,
        c0: Int = 20,
        c1: Int = 36,
        c2: Int = 80,
        c3: Int = 176,
        cb: Int = 400,
        nBot: Int = 4,
        cr: Int = 24,
        outChannels: Int = 3,
        inChannels: Int = 5,
        dAttn: Int = 96,
        numHeads: Int = 4,
        quantMode: Int = 2,
    ): ByteArray {
        val spec = computeArch5MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, quantMode)
        val out = ByteArray(spec.fileBytes.toInt())
        out[0] = 'M'.code.toByte()
        out[1] = 'A'.code.toByte()
        out[2] = 'B'.code.toByte()
        out[3] = 'M'.code.toByte()
        val buf = ByteBuffer.wrap(out).order(ByteOrder.LITTLE_ENDIAN)
        buf.putInt(4, 2)
        buf.putInt(8, 5)
        buf.putInt(12, inputSize)
        buf.putInt(16, spec.weights.toInt())
        buf.putInt(20, spec.biases.toInt())
        buf.putShort(28, c0.toShort())
        buf.putShort(30, c1.toShort())
        buf.putShort(32, c2.toShort())
        buf.putShort(34, c3.toShort())
        buf.putShort(36, cb.toShort())
        buf.putShort(38, nBot.toShort())
        buf.putShort(40, cr.toShort())
        buf.putShort(42, outChannels.toShort())
        buf.putShort(44, inChannels.toShort())
        buf.putShort(46, dAttn.toShort())
        buf.putShort(48, numHeads.toShort())
        buf.putShort(50, quantMode.toShort())
        buf.putInt(52, spec.scales.toInt())
        val crc = CRC32().apply { update(out, 64, out.size - 64) }.value
        buf.putInt(24, crc.toInt())
        return out
    }

    private fun computeArch3MabmSpec(
        c0: Int,
        c1: Int,
        c2: Int,
        c3: Int,
        cb: Int,
        nBot: Int,
        cr: Int,
        outChannels: Int,
    ): Triple<Long, Long, Long> {
        var w = 4L * c0 * 9L
        var b = c0.toLong()
        fun dsConv(ic: Int, oc: Int) {
            w += ic.toLong() * (9L + oc.toLong())
            b += ic.toLong() + oc.toLong()
        }
        fun dsRes(ch: Int) {
            w += ch.toLong() * (9L + ch.toLong())
            b += 2L * ch.toLong()
        }
        dsRes(c0)
        dsConv(c0, c1)
        dsRes(c1)
        dsConv(c1, c2)
        dsRes(c2)
        dsConv(c2, c3)
        dsRes(c3)
        dsConv(c3, cb)
        repeat(nBot) { dsRes(cb) }
        dsConv(cb + c3, c3)
        dsConv(c3 + c2, c2)
        dsConv(c2 + c1, c1)
        w += (c1 + c0 + 4).toLong() * cr.toLong()
        b += cr.toLong()
        dsRes(cr)
        dsRes(cr)
        w += cr.toLong() * outChannels.toLong()
        b += outChannels.toLong()
        val fileBytes = 64L + w * 2L + b * 4L
        return Triple(w, b, fileBytes)
    }

    private fun buildSyntheticArch3Mabm(
        inputSize: Int,
        c0: Int = 16,
        c1: Int = 24,
        c2: Int = 48,
        c3: Int = 96,
        cb: Int = 128,
        nBot: Int = 3,
        cr: Int = 24,
        outChannels: Int = 2,
    ): ByteArray {
        val (w, b, totalBytes) = computeArch3MabmSpec(c0, c1, c2, c3, cb, nBot, cr, outChannels)
        val out = ByteArray(totalBytes.toInt())
        out[0] = 'M'.code.toByte()
        out[1] = 'A'.code.toByte()
        out[2] = 'B'.code.toByte()
        out[3] = 'M'.code.toByte()
        val buf = ByteBuffer.wrap(out).order(ByteOrder.LITTLE_ENDIAN)
        buf.putInt(4, 2)
        buf.putInt(8, 3)
        buf.putInt(12, inputSize)
        buf.putInt(16, w.toInt())
        buf.putInt(20, b.toInt())
        buf.putShort(28, c0.toShort())
        buf.putShort(30, c1.toShort())
        buf.putShort(32, c2.toShort())
        buf.putShort(34, c3.toShort())
        buf.putShort(36, cb.toShort())
        buf.putShort(38, nBot.toShort())
        buf.putShort(40, cr.toShort())
        buf.putShort(42, outChannels.toShort())
        val crc = CRC32().apply { update(out, 64, out.size - 64) }.value
        buf.putInt(24, crc.toInt())
        return out
    }

    @Test
    fun commentStripperAndBalancedBlockLexerHandlesStringsUrlsAndBraces() {
        val sample = """
            // top-level line comment with { unmatched brace
            /* block comment
               with } unmatched brace and "fake string */
            fun tripCircuitBreaker(reason: String) {
                val url = "https://example.com/path // not a comment { }"
                val escaped = "quote \" // still string }"
                val raw = ${"\"\"\""}https://raw.example.com // keep
            /* also keep } */
            ${"\"\"\""}
                val ch = '}'
                val interp = "prefix ${"$"}{fmt("https://a.b // }")} // tail"
                // real trailing comment with }
                if (reason.isNotEmpty()) {
                    BubbleDetectorNative.releaseMicroUNetArena()
                }
            }
            fun after() {}
        """.trimIndent()

        val stripped = stripCLikeComments(sample)
        assertTrue("double-quoted URL with // must survive stripping", stripped.contains("https://example.com/path // not a comment { }"))
        assertTrue("escaped quote string with // must survive stripping", stripped.contains("""quote \" // still string }"""))
        assertTrue("triple-quoted raw string with // and /* */ must survive stripping", stripped.contains("https://raw.example.com // keep") && stripped.contains("/* also keep } */"))
        assertTrue("char literal must survive stripping", stripped.contains("val ch = '}'"))
        assertTrue("interpolated string with nested string URL must survive stripping", stripped.contains("https://a.b // }"))
        assertFalse("real line comment must be stripped", stripped.contains("real trailing comment"))
        assertFalse("real block comment must be stripped", stripped.contains("fake string"))

        val extracted = extractBalancedBlockAfter(sample, "fun tripCircuitBreaker(")
        assertTrue("extracted block must include releaseMicroUNetArena()", extracted.contains("BubbleDetectorNative.releaseMicroUNetArena()"))
        assertTrue("extracted block must preserve URL string inside body", extracted.contains("https://example.com/path // not a comment { }"))
        assertFalse("extracted block must stop before fun after()", extracted.contains("fun after()"))

        val cppSample = """
            const char* a = "https://example.com // keep";
            const char* b = u8R"(// keep raw { })";
            int n = 1'000; // strip me
            void f() { const char* log = "{}"; return; }
        """.trimIndent()
        val cppStripped = stripCLikeComments(cppSample)
        assertTrue("C++ raw string with // must survive stripping", cppStripped.contains("// keep raw { }"))
        assertTrue("C++14 digit separator must not break comment stripping", cppStripped.contains("int n = 1'000;") && !cppStripped.contains("strip me"))
        val cppBody = extractBalancedBlockAfter(cppSample, "void f()")
        assertTrue("C++ balanced block must not close early on \"{}\" string literal", cppBody.contains("return;"))
    }

    private data class InterpFrame(val triple: Boolean, var braceDepth: Int)

    private fun isHexDigit(c: Char): Boolean =
        (c in '0'..'9') || (c in 'a'..'f') || (c in 'A'..'F')

    private fun isIdentPart(c: Char): Boolean =
        (c in 'a'..'z') || (c in 'A'..'Z') || (c in '0'..'9') || c == '_' || c == '$'

    private fun isCppDigitSeparator(src: String, quoteIdx: Int): Boolean {
        if (quoteIdx <= 0 || quoteIdx + 1 >= src.length) return false
        if (!isHexDigit(src[quoteIdx - 1]) || !isHexDigit(src[quoteIdx + 1])) return false
        var j = quoteIdx - 1
        while (j > 0 && (isIdentPart(src[j - 1]) || src[j - 1] == '\'')) {
            j--
        }
        return src[j] in '0'..'9'
    }

    private fun tryConsumeCppRawString(src: String, start: Int, out: StringBuilder?): Int {
        // Called when src[start] == 'R' && start + 1 < src.length && src[start + 1] == '"'.
        val n = src.length
        if (start > 0 && isIdentPart(src[start - 1])) {
            val prefixOk = when {
                start >= 2 && src[start - 2] == 'u' && src[start - 1] == '8' &&
                    (start == 2 || !isIdentPart(src[start - 3])) -> true
                (src[start - 1] == 'u' || src[start - 1] == 'U' || src[start - 1] == 'L') &&
                    (start == 1 || !isIdentPart(src[start - 2])) -> true
                else -> false
            }
            if (!prefixOk) return -1
        }
        var j = start + 2
        val delimStart = j
        while (j < n && src[j] != '(') {
            val c = src[j]
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ')' || c == '\\' || j - delimStart > 16) {
                return -1
            }
            j++
        }
        if (j >= n || src[j] != '(') return -1
        val closing = ")" + src.substring(delimStart, j) + "\""
        var k = j + 1
        while (k < n) {
            if (src.startsWith(closing, k)) {
                val end = k + closing.length
                out?.append(src, start, end)
                return end
            }
            k++
        }
        out?.append(src, start, n)
        return n
    }

    private fun scanStringBody(
        src: String,
        startIdx: Int,
        triple: Boolean,
        interpStack: ArrayDeque<InterpFrame>,
        out: StringBuilder?,
    ): Int {
        val n = src.length
        var i = startIdx
        while (i < n) {
            val ch = src[i]
            if (!triple && ch == '\\') {
                out?.append(ch)
                i++
                if (i < n) {
                    out?.append(src[i])
                    i++
                }
                continue
            }
            if (ch == '$' && i + 1 < n && src[i + 1] == '{') {
                out?.append("\${")
                i += 2
                interpStack.addLast(InterpFrame(triple = triple, braceDepth = 1))
                return i
            }
            if (triple) {
                if (ch == '"' && i + 2 < n && src[i + 1] == '"' && src[i + 2] == '"') {
                    while (i + 3 < n && src[i + 3] == '"') {
                        out?.append(src[i])
                        i++
                    }
                    out?.append("\"\"\"")
                    return i + 3
                }
                out?.append(ch)
                i++
            } else {
                out?.append(ch)
                i++
                if (ch == '"' || ch == '\n') {
                    return i
                }
            }
        }
        return i
    }

    private fun stripCLikeComments(src: String): String {
        val n = src.length
        val out = StringBuilder(n)
        val interpStack = ArrayDeque<InterpFrame>()
        var i = 0
        while (i < n) {
            val ch = src[i]
            // Line comment // ... (preserve trailing newline)
            if (ch == '/' && i + 1 < n && src[i + 1] == '/') {
                i += 2
                while (i < n && src[i] != '\n') {
                    i++
                }
                continue
            }
            // Block comment /* ... */ (preserve embedded newlines)
            if (ch == '/' && i + 1 < n && src[i + 1] == '*') {
                i += 2
                while (i < n) {
                    if (src[i] == '*' && i + 1 < n && src[i + 1] == '/') {
                        i += 2
                        break
                    }
                    if (src[i] == '\n') {
                        out.append('\n')
                    }
                    i++
                }
                continue
            }
            // C++ raw string R"delim(...)delim" (with optional u8/u/U/L prefix)
            if (ch == 'R' && i + 1 < n && src[i + 1] == '"') {
                val next = tryConsumeCppRawString(src, i, out)
                if (next >= 0) {
                    i = next
                    continue
                }
            }
            // Kotlin triple-quoted raw string """..."""
            if (ch == '"' && i + 2 < n && src[i + 1] == '"' && src[i + 2] == '"') {
                out.append("\"\"\"")
                i = scanStringBody(src, i + 3, triple = true, interpStack = interpStack, out = out)
                continue
            }
            // Double-quoted string literal "..."
            if (ch == '"') {
                out.append('"')
                i = scanStringBody(src, i + 1, triple = false, interpStack = interpStack, out = out)
                continue
            }
            // Single-quoted char literal '...' (skipping C++14 digit separators such as 1'000)
            if (ch == '\'') {
                out.append('\'')
                if (isCppDigitSeparator(src, i)) {
                    i++
                    continue
                }
                i++
                while (i < n) {
                    val c = src[i]
                    out.append(c)
                    i++
                    if (c == '\\' && i < n) {
                        out.append(src[i])
                        i++
                    } else if (c == '\'' || c == '\n') {
                        break
                    }
                }
                continue
            }
            // Kotlin string template interpolation braces ${ ... }
            if (ch == '{' && interpStack.isNotEmpty()) {
                interpStack.last().braceDepth += 1
                out.append(ch)
                i++
                continue
            }
            if (ch == '}' && interpStack.isNotEmpty()) {
                out.append(ch)
                i++
                val top = interpStack.last()
                top.braceDepth -= 1
                if (top.braceDepth == 0) {
                    interpStack.removeLast()
                    i = scanStringBody(src, i, triple = top.triple, interpStack = interpStack, out = out)
                }
                continue
            }
            out.append(ch)
            i++
        }
        return out.toString()
    }

    private fun extractBalancedBlockAfter(src: String, anchor: String): String {
        val anchorIdx = src.indexOf(anchor)
        assertTrue("Missing anchor '$anchor'", anchorIdx >= 0)
        val n = src.length
        val interpStack = ArrayDeque<InterpFrame>()
        var openBrace = -1
        var depth = 0
        var i = anchorIdx + anchor.length
        while (i < n) {
            val ch = src[i]
            if (ch == '/' && i + 1 < n && src[i + 1] == '/') {
                i += 2
                while (i < n && src[i] != '\n') i++
                continue
            }
            if (ch == '/' && i + 1 < n && src[i + 1] == '*') {
                i += 2
                while (i < n) {
                    if (src[i] == '*' && i + 1 < n && src[i + 1] == '/') {
                        i += 2
                        break
                    }
                    i++
                }
                continue
            }
            if (ch == 'R' && i + 1 < n && src[i + 1] == '"') {
                val next = tryConsumeCppRawString(src, i, null)
                if (next >= 0) {
                    i = next
                    continue
                }
            }
            if (ch == '"' && i + 2 < n && src[i + 1] == '"' && src[i + 2] == '"') {
                i = scanStringBody(src, i + 3, triple = true, interpStack = interpStack, out = null)
                continue
            }
            if (ch == '"') {
                i = scanStringBody(src, i + 1, triple = false, interpStack = interpStack, out = null)
                continue
            }
            if (ch == '\'') {
                if (isCppDigitSeparator(src, i)) {
                    i++
                    continue
                }
                i++
                while (i < n) {
                    val c = src[i]
                    i++
                    if (c == '\\' && i < n) {
                        i++
                    } else if (c == '\'' || c == '\n') {
                        break
                    }
                }
                continue
            }
            if (ch == '{') {
                if (interpStack.isNotEmpty()) {
                    interpStack.last().braceDepth += 1
                } else {
                    if (openBrace < 0) openBrace = i
                    depth += 1
                }
                i++
                continue
            }
            if (ch == '}') {
                i++
                if (interpStack.isNotEmpty()) {
                    val top = interpStack.last()
                    top.braceDepth -= 1
                    if (top.braceDepth == 0) {
                        interpStack.removeLast()
                        i = scanStringBody(src, i, triple = top.triple, interpStack = interpStack, out = null)
                    }
                    continue
                }
                if (openBrace >= 0) {
                    depth -= 1
                    if (depth == 0) {
                        return src.substring(openBrace, i)
                    }
                }
                continue
            }
            i++
        }
        assertTrue("Missing '{' after anchor '$anchor'", openBrace >= 0)
        error("Unbalanced braces after anchor '$anchor'")
    }

    private fun locateAndroidDir(): File {
        var dir: File? = File(System.getProperty("user.dir") ?: ".").canonicalFile
        repeat(5) {
            val direct = File(dir, "app/src/main/jni/Android.mk")
            if (direct.isFile) return dir!!
            val nested = File(dir, "android/app/src/main/jni/Android.mk")
            if (nested.isFile) return File(dir, "android")
            dir = dir?.parentFile
        }
        error("Unable to locate android directory from ${System.getProperty("user.dir")}")
    }
}
