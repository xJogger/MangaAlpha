package io.github.xjogger.fakekomga115.i18n

import android.content.ComponentName
import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import io.github.xjogger.fakekomga115.eink.EinkGridDensity
import io.github.xjogger.fakekomga115.eink.EinkHomeView
import io.github.xjogger.fakekomga115.eink.EinkMainTab
import io.github.xjogger.fakekomga115.eink.EinkMonoTheme
import io.github.xjogger.fakekomga115.eink.EinkSeriesSort
import io.github.xjogger.fakekomga115.eink.EinkSettingsScreen
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.eink.EinkTextScale
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAntiMoire
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadDither
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResampler
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadSharpen
import io.github.xjogger.fakekomga115.reader.model.FlashColor
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.MangaFilterPresetId
import io.github.xjogger.fakekomga115.reader.model.NavBarMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderOrientation
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapInvert
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageAction
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingControls
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.reader.ui.WaterRippleMode
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.io.File
import java.nio.charset.StandardCharsets
import java.util.Locale

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AppI18nCompletenessAndOverflowTest {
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

    @Before
    fun setUp() {
        clearState()
    }

    @After
    fun tearDown() {
        clearState()
    }

    private fun clearState() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppLanguageRegistry.resetToBuiltInsForTest()
        AppErrorMessages.resetToBuiltInsForTest()
        AppStrings.resetForTest()
    }

    @Test
    fun allDirectProductionTranslationKeysExistInEnglishDictionary() {
        val repoRoot = resolveRepoRoot()
        val sourceRoots = listOf(
            File(repoRoot, "android/app/src/main/java"),
            File(repoRoot, "android/app/src/standard/java"),
            File(repoRoot, "android/app/src/eink/java"),
        )
        val skippedFiles = setOf(
            "AppStringsEn.kt",
            "AppErrorMessages.kt",
            "AppLanguageRegistry.kt",
            "AppStrings.kt",
        )
        val extracted = LinkedHashMap<String, MutableList<String>>()
        for (root in sourceRoots) {
            assertTrue("Expected source root: ${root.path}", root.isDirectory)
            root.walkTopDown()
                .filter { it.isFile && (it.name.endsWith(".kt") || it.name.endsWith(".java")) }
                .filter { it.name !in skippedFiles }
                .forEach { file ->
                    val rel = file.relativeTo(repoRoot).path
                    val keys = extractDirectTranslationKeys(
                        source = file.readText(StandardCharsets.UTF_8),
                        isKotlin = file.name.endsWith(".kt"),
                    )
                    for (key in keys) {
                        extracted.getOrPut(key) { mutableListOf() }.add(rel)
                    }
                }
        }
        assertTrue("Expected >= 600 direct Android UI keys, found ${extracted.size}", extracted.size >= 600)

        val dict = AppStringsEn.entries
        val missing = mutableListOf<String>()
        for ((key, files) in extracted) {
            val translated = dict[key]
            if (translated.isNullOrBlank()) {
                missing.add("$key (used in ${files.distinct().joinToString(", ")})")
            }
        }
        assertTrue(
            "Missing ${missing.size} English translations in AppStringsEn:\n${missing.joinToString("\n")}",
            missing.isEmpty(),
        )
    }

    @Test
    fun allUiEnumsTranslateToEnglishWithoutResidualCjk() {
        val enumLabels = mutableListOf<Pair<String, String>>()
        ReadingMode.entries.forEach { enumLabels.add("ReadingMode.${it.name}" to it.label) }
        ReaderOrientation.entries.forEach { enumLabels.add("ReaderOrientation.${it.name}" to it.label) }
        ScaleType.entries.forEach { enumLabels.add("ScaleType.${it.name}" to it.label) }
        ZoomStart.entries.forEach { enumLabels.add("ZoomStart.${it.name}" to it.label) }
        SpreadCombineMode.entries.forEach { enumLabels.add("SpreadCombineMode.${it.name}" to it.label) }
        ReaderBackground.entries.forEach { enumLabels.add("ReaderBackground.${it.name}" to it.label) }
        TapInvert.entries.forEach { enumLabels.add("TapInvert.${it.name}" to it.label) }
        TapLayout.entries.forEach { enumLabels.add("TapLayout.${it.name}" to it.label) }
        NavBarMode.entries.forEach { enumLabels.add("NavBarMode.${it.name}" to it.label) }
        FlashColor.entries.forEach { enumLabels.add("FlashColor.${it.name}" to it.label) }
        ColorFilterBlendMode.entries.forEach { enumLabels.add("ColorFilterBlendMode.${it.name}" to it.label) }
        DownsampleFilter.entries.forEach { enumLabels.add("DownsampleFilter.${it.name}" to it.label) }
        WaterRippleMode.entries.forEach { enumLabels.add("WaterRippleMode.${it.name}" to it.label) }
        MagnifierMode.entries.forEach { enumLabels.add("MagnifierMode.${it.name}" to it.label) }
        BubbleTriggerMode.entries.forEach { enumLabels.add("BubbleTriggerMode.${it.name}" to it.label) }
        BubbleDisplayStyle.entries.forEach { enumLabels.add("BubbleDisplayStyle.${it.name}" to it.label) }
        ResizeInterpolationMode.entries.forEach { enumLabels.add("ResizeInterpolationMode.${it.name}" to it.label) }
        MangaFilterPresetId.entries.forEach {
            enumLabels.add("MangaFilterPresetId.${it.name}.label" to it.label)
            it.description?.let { desc -> enumLabels.add("MangaFilterPresetId.${it.name}.desc" to desc) }
        }
        EinkOffloadPreset.entries.forEach {
            enumLabels.add("EinkOffloadPreset.${it.name}.label" to it.label)
            enumLabels.add("EinkOffloadPreset.${it.name}.desc" to it.description)
        }
        EinkOffloadResampler.entries.forEach { enumLabels.add("EinkOffloadResampler.${it.name}" to it.label) }
        EinkOffloadDither.entries.forEach { enumLabels.add("EinkOffloadDither.${it.name}" to it.label) }
        EinkOffloadAntiMoire.entries.forEach { enumLabels.add("EinkOffloadAntiMoire.${it.name}" to it.label) }
        EinkOffloadSharpen.entries.forEach { enumLabels.add("EinkOffloadSharpen.${it.name}" to it.label) }
        EinkGridDensity.entries.forEach { enumLabels.add("EinkGridDensity.${it.name}" to it.label) }
        EinkTextScale.entries.forEach { enumLabels.add("EinkTextScale.${it.name}" to it.label) }
        EinkMainTab.entries.forEach { enumLabels.add("EinkMainTab.${it.name}" to it.label) }
        EinkHomeView.entries.forEach { enumLabels.add("EinkHomeView.${it.name}" to it.label) }
        EinkSeriesSort.entries.forEach { enumLabels.add("EinkSeriesSort.${it.name}" to it.label) }
        EinkRefreshHelper.Strategy.entries.forEach { enumLabels.add("EinkRefreshHelper.${it.name}" to it.label) }
        ReaderPageAction.entries.forEach { enumLabels.add("ReaderPageAction.${it.name}" to it.label) }

        val untranslated = mutableListOf<String>()
        for ((tag, sourceLabel) in enumLabels) {
            val translated = AppStrings.trContext("en", "opt", sourceLabel)
            if (translated.isBlank() || containsCjk(translated)) {
                untranslated.add("$tag: '$sourceLabel' -> '$translated'")
            }
        }
        assertTrue(
            "Untranslated UI enum entries (${untranslated.size}):\n${untranslated.joinToString("\n")}",
            untranslated.isEmpty(),
        )

        // Context disambiguation for homograph "关闭": button -> "Close", option -> "Off", zh-CN unchanged.
        assertEquals("Close", AppStrings.tr("en", "关闭"))
        assertEquals("Off", AppStrings.trContext("en", "opt", "关闭"))
        assertEquals("关闭", AppStrings.tr("zh-CN", "关闭"))
        assertEquals("关闭", AppStrings.trContext("zh-CN", "opt", "关闭"))
    }

    @Test
    fun englishDictionaryPreservesFormatPlaceholderParityAndHasZeroStrayCjk() {
        val dict = AppStringsEn.entries
        assertTrue("Expected >= 800 English dictionary entries, found ${dict.size}", dict.size >= 800)

        val failures = mutableListOf<String>()
        for ((zhKey, enVal) in dict) {
            if (enVal.isBlank()) {
                failures.add("Blank translation for '$zhKey'")
                continue
            }
            if (zhKey != "语言 / Language" && containsCjk(enVal)) {
                failures.add("Stray CJK in English value: '$zhKey' -> '$enVal'")
            }
            val zhSpec = extractFormatSpecifiers(zhKey)
            val enSpec = extractFormatSpecifiers(enVal)
            if (zhSpec != enSpec) {
                failures.add("Format specifier mismatch for '$zhKey': zh=$zhSpec vs en=$enSpec ('$enVal')")
            }
        }
        assertTrue(
            "Dictionary integrity failures (${failures.size}):\n${failures.joinToString("\n")}",
            failures.isEmpty(),
        )
    }

    @Test
    fun errorMessagesMirrorAllActiveContractCodesAndResolveForApiWithoutLocaleBranching() {
        val repoRoot = resolveRepoRoot()
        val contractFile = File(repoRoot, "tests/contracts/error_codes/error_codes.json")
        assertTrue("Expected error_codes.json at ${contractFile.path}", contractFile.isFile)

        val root = JSONObject(contractFile.readText(StandardCharsets.UTF_8))
        val active = root.getJSONArray("active")
        assertTrue("Expected >= 250 active contract error codes", active.length() >= 250)

        val zhRegistered = AppErrorMessages.registeredCodesForLocale("zh-CN")
        val enRegistered = AppErrorMessages.registeredCodesForLocale("en")
        val mismatches = mutableListOf<String>()
        for (i in 0 until active.length()) {
            val item = active.getJSONObject(i)
            val code = item.getString("code")
            val messages = item.getJSONObject("messages")
            val expectedZh = messages.getString("zh-CN")
            val expectedEn = messages.getString("en")

            if (code !in zhRegistered) mismatches.add("Missing zh-CN code: $code")
            if (code !in enRegistered) mismatches.add("Missing en code: $code")
            val actualZh = AppErrorMessages.resolve("zh-CN", code, null)
            val actualEn = AppErrorMessages.resolve("en", code, null)
            if (actualZh != expectedZh) mismatches.add("zh-CN drift for $code: expected='$expectedZh', actual='$actualZh'")
            if (actualEn != expectedEn) mismatches.add("en drift for $code: expected='$expectedEn', actual='$actualEn'")
        }
        assertTrue(
            "AppErrorMessages contract drift (${mismatches.size}):\n${mismatches.take(20).joinToString("\n")}",
            mismatches.isEmpty(),
        )

        // Source locale preserves verbatim server message; non-source locale translates via error code.
        assertEquals(
            "用户名或密码不正确",
            AppErrorMessages.resolveForApi("zh-CN", "INVALID_CREDENTIALS", "用户名或密码不正确", "fallback"),
        )
        assertEquals(
            "Invalid username or password.",
            AppErrorMessages.resolveForApi("en", "INVALID_CREDENTIALS", "用户名或密码不正确", "fallback"),
        )
        assertEquals(
            "Upload failed (HTTP 502). Please try again.",
            AppErrorMessages.localizeProbeUploadMessage("en", 502, "上报失败（HTTP 502），请稍后重试"),
        )
        assertEquals(
            "上报失败（HTTP 502），请稍后重试",
            AppErrorMessages.localizeProbeUploadMessage("zh-CN", 502, "上报失败（HTTP 502），请稍后重试"),
        )
    }

    @Test
    fun zeroHardcodedBinaryLocaleBranchesInUiProductionCode() {
        val repoRoot = resolveRepoRoot()
        val sourceRoots = listOf(
            File(repoRoot, "android/app/src/main/java"),
            File(repoRoot, "android/app/src/standard/java"),
            File(repoRoot, "android/app/src/eink/java"),
        )
        val allowedBuiltInRegistries = setOf(
            "AppLanguageRegistry.kt",
            "AppErrorMessages.kt",
            "AppStringsEn.kt",
        )
        val forbiddenSnippets = listOf(
            "== \"en\"",
            "!= \"en\"",
            ".equals(\"en\")",
            ".equalsIgnoreCase(\"en\")",
            "\"en\".equals(",
            "\"en\".equalsIgnoreCase(",
            "== \"zh-CN\"",
            "!= \"zh-CN\"",
        )
        val violations = mutableListOf<String>()
        for (root in sourceRoots) {
            root.walkTopDown()
                .filter { it.isFile && (it.name.endsWith(".kt") || it.name.endsWith(".java")) }
                .filter { it.name !in allowedBuiltInRegistries }
                .forEach { file ->
                    val stripped = stripComments(file.readText(StandardCharsets.UTF_8))
                    val rel = file.relativeTo(repoRoot).path
                    stripped.lines().forEachIndexed { idx, line ->
                        for (snippet in forbiddenSnippets) {
                            if (line.contains(snippet)) {
                                violations.add("$rel:${idx + 1}: contains '$snippet'")
                            }
                        }
                    }
                }
        }
        assertTrue(
            "Found hardcoded binary locale branches:\n${violations.joinToString("\n")}",
            violations.isEmpty(),
        )
    }

    @Test
    fun compactUiLabelsRespectEnglishLengthBudgetFor130xScale() {
        // High-frequency narrow tabs, chips, and badges locked for 600dp @ 1.30x e-ink & 360dp phones.
        val compactBudgets = listOf(
            Triple("首页", "Home", 8),
            Triple("书库", "Library", 8),
            Triple("收藏", "Saved", 8),
            Triple("列表", "Lists", 8),
            Triple("历史", "History", 8),
            Triple("账户", "Account", 8),
            Triple("显示", "Display", 8),
            Triple("卸载", "Offload", 8),
            Triple("硬件", "Device", 8),
            Triple("更新", "Update", 8),
            Triple("阅读模式", "Mode", 8),
            Triple("常规", "General", 8),
            Triple("色彩滤镜", "Filter", 8),
            Triple("当前系列", "Series", 10),
            Triple("全局默认", "Global", 10),
            Triple("重置本系列覆盖", "Reset Series", 14),
            Triple("锐利黑白", "Crisp", 8),
            Triple("平衡", "Bal.", 8),
            Triple("极速", "Fast", 8),
            Triple("自定义", "Custom", 8),
            Triple("智能自适应", "Adaptive", 10),
            Triple("纯净重采样", "Pure", 8),
            Triple("强力去网", "Strong", 8),
            Triple("关", "Off", 6),
            Triple("标准", "Std", 6),
            Triple("柔和", "Soft", 6),
            Triple("增强", "Strong", 8),
            Triple("大图（2 列）", "Large 2c", 10),
            Triple("标准（3 列）", "Std 3c", 10),
            Triple("紧凑（4 列）", "Compact 4c", 12),
            Triple("大号", "Large", 8),
            Triple("超大", "XL", 6),
            Triple("每 3 页", "3p", 6),
            Triple("每 5 页", "5p", 6),
            Triple("每 10 页", "10p", 6),
            Triple("上一页", "Prev", 6),
            Triple("下一页", "Next", 6),
            Triple("✓ 已读", "✓ Read", 8),
            Triple("未读", "Unread", 8),
        )
        for ((zh, expectedEn, maxLen) in compactBudgets) {
            val actual = AppStrings.tr("en", zh)
            assertEquals("Unexpected compact English label for '$zh'", expectedEn, actual)
            assertTrue(
                "Compact label '$zh' -> '$actual' (${actual.length}) exceeds budget $maxLen",
                actual.length <= maxLen,
            )
        }
        assertEquals("✓ 12v", AppStrings.trfFor("en", "✓ %d卷", 12))
        assertEquals("24v", AppStrings.trfFor("en", "%d卷", 24))
        assertEquals("180p", AppStrings.trfFor("en", "%d页", 180))
        assertEquals("15", AppStrings.trfFor("en", "%d部", 15))
        assertEquals("8 bk", AppStrings.trfFor("en", "%d册", 8))
    }

    @Test
    @Config(qualifiers = "w600dp-h800dp-mdpi")
    fun einkSettingsAllFiveTabsRecomposeLiveAndFit130xNarrowViewportWithoutOverflow() {
        val app = RuntimeEnvironment.getApplication()
        val caps = EinkOffloadCapabilities(
            enabled = true,
            version = 1,
            pipelineRev = 2,
            endpoints = listOf("/api/v1/books/{id}/pages/{n}?eink=1"),
            presets = listOf("crisp_bw", "balanced", "fast", "custom"),
            resamplers = listOf("mitchell", "catmull_rom", "lanczos3", "spline36", "area", "bilinear"),
            dithers = listOf("floyd16", "atkinson16", "bayer4", "none"),
            maxEdge = 2400,
        )
        compose.setContent {
            EinkMonoTheme(textScale = EinkTextScale.EXTRA_LARGE) {
                EinkSettingsScreen(
                    originUrl = "https://manga.example.com",
                    username = "eink_reader",
                    prefs = EinkShelfPrefs(
                        textScale = EinkTextScale.EXTRA_LARGE,
                        offloadConfig = EinkOffloadConfig(enabled = true),
                    ),
                    offloadCapabilities = caps,
                    offloadConfig = EinkOffloadConfig(enabled = true),
                    onOffloadConfigChange = {},
                )
            }
        }
        compose.waitForIdle()

        // Default locale is strictly zh-CN.
        compose.onNodeWithText("账户").assertIsDisplayed()
        compose.onNodeWithText("显示").assertIsDisplayed()

        // Live switch to English at 1.30x scale; verify all 5 tabs fit within viewport without clipping.
        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()

        val rootRight = compose.onRoot().getBoundsInRoot().right
        val enTabs = listOf("Account", "Display", "Offload", "Device", "Update")
        for (tabLabel in enTabs) {
            val node = compose.onNodeWithText(tabLabel)
            node.assertIsDisplayed()
            val bounds = node.getBoundsInRoot()
            assertTrue(
                "E-Ink settings tab '$tabLabel' overflowed root right ($bounds vs rootRight=$rootRight)",
                bounds.right <= rootRight + androidx.compose.ui.unit.Dp(1f),
            )
            assertTrue("E-Ink settings tab '$tabLabel' had zero width: $bounds", bounds.right > bounds.left)
        }

        // Visit every tab in English and verify translated controls render cleanly.
        compose.onNodeWithText("Display").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("语言 / Language").assertIsDisplayed()
        compose.onNodeWithText("Shelf Grid Density").assertIsDisplayed()
        compose.onNodeWithText("UI Text Scale").assertIsDisplayed()

        compose.onNodeWithText("Offload").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("Enable Server Real-Time Offload").assertIsDisplayed()
        compose.onNodeWithText("Offload Preset").assertIsDisplayed()
        compose.onNodeWithText("Crisp").assertIsDisplayed()
        compose.onNodeWithText("Bal.").assertIsDisplayed()
        compose.onNodeWithText("Fast").assertIsDisplayed()

        compose.onNodeWithText("Device").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("Refresh Driver:").assertIsDisplayed()

        compose.onNodeWithText("Update").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("Check Updates").assertIsDisplayed()

        // Switch back to zh-CN and verify instant live recomposition.
        compose.runOnIdle { AppStrings.setLanguage(app, "zh-CN") }
        compose.waitForIdle()
        compose.onNodeWithText("账户").assertIsDisplayed()
        compose.onNodeWithText("检查更新").assertIsDisplayed()
    }

    @Test
    @Config(qualifiers = "w360dp-h640dp-mdpi")
    fun readerSettingsSheetAllThreeTabsRecomposeLiveInEnglishAndChineseWithoutOverflow() {
        val app = RuntimeEnvironment.getApplication()
        var selectedTab by mutableIntStateOf(0)
        compose.setContent {
            ReaderTheme(einkMode = true) {
                ReaderSettingsSheet(
                    config = ReaderConfigSnapshot(),
                    effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                    fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                    controls = ReaderSettingControls(
                        perSeries = true,
                        onScope = {},
                        hasOverride = { false },
                        hasAnyOverride = false,
                        onClear = {},
                        onReset = {},
                        onChange = { _, _, _ -> },
                        onPreview = { _, _ -> },
                    ),
                    selectedTab = selectedTab,
                    onTabChange = { selectedTab = it },
                    onDismiss = {},
                    showLowBandwidth = true,
                    lowBandwidthState = LowBandwidthState(),
                    onMangaFilterChange = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onAllNodesWithText("阅读模式")[0].assertIsDisplayed()
        compose.onNodeWithText("常规").assertIsDisplayed()
        compose.onNodeWithText("色彩滤镜").assertIsDisplayed()

        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()

        val rootRight = compose.onRoot().getBoundsInRoot().right
        for (tabLabel in listOf("Mode", "General", "Filter")) {
            val node = compose.onAllNodesWithText(tabLabel)[0]
            node.assertIsDisplayed()
            val bounds = node.getBoundsInRoot()
            assertTrue(
                "Reader tab '$tabLabel' overflowed 360dp viewport ($bounds vs rootRight=$rootRight)",
                bounds.right <= rootRight + androidx.compose.ui.unit.Dp(1f),
            )
        }

        compose.onNodeWithText("General").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("Show Page Number").assertIsDisplayed()

        compose.onNodeWithText("Filter").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("Original").assertIsDisplayed()

        compose.runOnIdle { AppStrings.setLanguage(app, "zh-CN") }
        compose.waitForIdle()
        compose.onAllNodesWithText("阅读模式")[0].assertIsDisplayed()
        compose.onNodeWithText("原图关闭").assertIsDisplayed()
    }

    private companion object {
        private val TRANSLATION_CALL_PREFIXES = listOf(
            "AppStrings.trfFor",
            "AppStrings.trContext",
            "AppStrings.trf",
            "AppStrings.tr",
            "ctrOption",
            "ctrf",
            "ctr",
        )

        private fun resolveRepoRoot(): File {
            var dir = File(System.getProperty("user.dir") ?: ".").canonicalFile
            repeat(6) {
                if (File(dir, "android/app/src/main/java").isDirectory &&
                    File(dir, "tests/contracts/error_codes/error_codes.json").isFile
                ) {
                    return dir
                }
                dir = dir.parentFile ?: return dir
            }
            return dir
        }

        private fun containsCjkOrFullwidth(text: String): Boolean {
            for (ch in text) {
                if (ch in '\u4E00'..'\u9FFF' || ch in '\uFF00'..'\uFFEF') return true
            }
            return false
        }

        private fun containsCjk(text: String): Boolean {
            for (ch in text) {
                if (ch in '\u4E00'..'\u9FFF') return true
            }
            return false
        }

        private fun isIdentifierChar(ch: Char): Boolean =
            ch.isLetterOrDigit() || ch == '_' || ch == '$'

        private fun stripComments(src: String): String {
            val out = StringBuilder(src.length)
            var i = 0
            val n = src.length
            var inString = false
            while (i < n) {
                val c = src[i]
                if (inString) {
                    out.append(c)
                    if (c == '\\' && i + 1 < n) {
                        out.append(src[i + 1])
                        i += 2
                        continue
                    }
                    if (c == '"') inString = false
                    i++
                } else if (c == '/' && i + 1 < n && src[i + 1] == '/') {
                    while (i < n && src[i] != '\n') {
                        out.append(' ')
                        i++
                    }
                } else if (c == '/' && i + 1 < n && src[i + 1] == '*') {
                    out.append("  ")
                    i += 2
                    while (i + 1 < n && !(src[i] == '*' && src[i + 1] == '/')) {
                        out.append(if (src[i] == '\n') '\n' else ' ')
                        i++
                    }
                    if (i + 1 < n) {
                        out.append("  ")
                        i += 2
                    }
                } else if (c == '"') {
                    inString = true
                    out.append(c)
                    i++
                } else {
                    out.append(c)
                    i++
                }
            }
            return out.toString()
        }

        private fun unescapeLiteral(raw: String, isKotlin: Boolean): String {
            val out = StringBuilder(raw.length)
            var i = 0
            val n = raw.length
            while (i < n) {
                if (raw[i] == '\\' && i + 1 < n) {
                    when (val nxt = raw[i + 1]) {
                        'n' -> out.append('\n')
                        't' -> out.append('\t')
                        'r' -> out.append('\r')
                        '"' -> out.append('"')
                        '\\' -> out.append('\\')
                        '$' -> if (isKotlin) out.append('$') else out.append("\\$")
                        else -> {
                            out.append('\\')
                            out.append(nxt)
                        }
                    }
                    i += 2
                } else {
                    out.append(raw[i])
                    i++
                }
            }
            return out.toString()
        }

        private fun extractDirectTranslationKeys(source: String, isKotlin: Boolean): List<String> {
            val clean = stripComments(source)
            val result = mutableListOf<String>()
            var i = 0
            val n = clean.length
            while (i < n) {
                if (clean[i] == '"') {
                    i = skipStringLiteral(clean, i)
                    continue
                }
                val matchedCall = matchCallPrefix(clean, i)
                if (matchedCall == null) {
                    i++
                    continue
                }
                var p = i + matchedCall.length
                while (p < n && clean[p].isWhitespace()) p++
                if (p >= n || clean[p] != '(') {
                    i += matchedCall.length
                    continue
                }
                p++ // skip '('
                var depth = 1
                val argsStrings = mutableListOf<MutableList<String>>(mutableListOf())
                while (p < n && depth > 0) {
                    val ch = clean[p]
                    if (ch == '"') {
                        val end = skipStringLiteral(clean, p)
                        val raw = clean.substring(p + 1, (end - 1).coerceAtLeast(p + 1))
                        argsStrings.last().add(unescapeLiteral(raw, isKotlin))
                        p = end
                        continue
                    }
                    when (ch) {
                        '(' -> depth++
                        ')' -> {
                            depth--
                            if (depth == 0) break
                        }
                        ',' -> if (depth == 1) argsStrings.add(mutableListOf())
                    }
                    p++
                }
                val targetIdx = when {
                    matchedCall == "AppStrings.trfFor" -> 1
                    matchedCall == "AppStrings.trContext" -> if (argsStrings.size >= 3) 2 else 1
                    matchedCall == "AppStrings.tr" && argsStrings.size >= 2 -> 1
                    else -> 0
                }
                if (targetIdx < argsStrings.size) {
                    for (literal in argsStrings[targetIdx]) {
                        if (containsCjkOrFullwidth(literal)) {
                            result.add(literal)
                        }
                    }
                }
                i = p + 1
            }
            return result
        }

        private fun matchCallPrefix(text: String, pos: Int): String? {
            if (pos > 0 && (isIdentifierChar(text[pos - 1]) || text[pos - 1] == '.')) return null
            for (prefix in TRANSLATION_CALL_PREFIXES) {
                if (text.regionMatches(pos, prefix, 0, prefix.length, ignoreCase = false)) {
                    val after = pos + prefix.length
                    if (after < text.length && isIdentifierChar(text[after])) continue
                    return prefix
                }
            }
            return null
        }

        private fun skipStringLiteral(text: String, startQuote: Int): Int {
            var i = startQuote + 1
            val n = text.length
            while (i < n) {
                val c = text[i]
                if (c == '\\' && i + 1 < n) {
                    i += 2
                    continue
                }
                if (c == '"') return i + 1
                i++
            }
            return n
        }

        private fun extractFormatSpecifiers(pattern: String): List<String> {
            val out = mutableListOf<String>()
            var i = 0
            val n = pattern.length
            while (i < n) {
                if (pattern[i] != '%') {
                    i++
                    continue
                }
                if (i + 1 >= n) break
                if (pattern[i + 1] == '%') {
                    i += 2
                    continue
                }
                var j = i + 1
                val argIdx = StringBuilder()
                var k = j
                while (k < n && pattern[k].isDigit()) {
                    argIdx.append(pattern[k])
                    k++
                }
                val posPart = if (k < n && pattern[k] == '$' && argIdx.isNotEmpty()) {
                    j = k + 1
                    "${argIdx}$"
                } else {
                    ""
                }
                while (j < n && pattern[j] in "-#+ 0,(") j++
                while (j < n && pattern[j].isDigit()) j++
                val precPart = if (j < n && pattern[j] == '.') {
                    val precStart = j
                    j++
                    while (j < n && pattern[j].isDigit()) j++
                    pattern.substring(precStart, j)
                } else {
                    ""
                }
                if (j < n && pattern[j].isLetter()) {
                    out.add("%$posPart$precPart${pattern[j].lowercaseChar()}")
                    i = j + 1
                } else {
                    i++
                }
            }
            return out
        }
    }
}
