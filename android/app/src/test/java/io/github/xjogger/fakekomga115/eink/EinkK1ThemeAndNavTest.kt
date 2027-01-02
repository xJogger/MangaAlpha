package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.ComponentName
import android.content.Context
import android.graphics.Color as AndroidColor
import android.os.Looper
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsNotSelected
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsAndFilterController
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsHost
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderSeries
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderOrientation
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.ui.EinkReaderQuickSheetActions
import io.github.xjogger.fakekomga115.reader.ui.ReaderBottomBar
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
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
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class EinkK1ThemeAndNavTest {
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

    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        AppStrings.resetForTest()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        AppStrings.resetForTest()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
    }

    @Test
    fun grayscaleDayAndNightTokensMatchKopluginThemeTableByteForByte() {
        // Day 16-level grayscale (default: isDark=false, highContrastMono=false)
        val day = resolveEinkPaletteTokens(darkMode = false, highContrastMono = false)
        assertFalse(day.isDark)
        assertFalse(day.highContrastMono)
        assertEquals(0xFFFFFFFF.toInt(), day.surface.toArgb())
        assertEquals(0xFFFFFFFF.toInt(), day.background.toArgb())
        assertEquals(0xFFEEEEEE.toInt(), day.surfaceSubtle.toArgb())
        assertEquals(0xFFDDDDDD.toInt(), day.surfaceTint.toArgb())
        assertEquals(0xFFDDDDDD.toInt(), day.divider.toArgb())
        assertEquals(0xFFBBBBBB.toInt(), day.borderSubtle.toArgb())
        assertEquals(0xFF000000.toInt(), day.borderStrong.toArgb())
        assertEquals(0xFF555555.toInt(), day.inkMuted.toArgb())
        assertEquals(0xFF222222.toInt(), day.inkSecondary.toArgb())
        assertEquals(0xFF000000.toInt(), day.ink.toArgb())
        assertEquals(0xFF000000.toInt(), day.accentBg.toArgb())
        assertEquals(0xFFFFFFFF.toInt(), day.accentInk.toArgb())
        assertEquals(4.dp, day.subtleRadius)
        assertEquals(10.dp, day.pillRadius)
        assertEquals(3.dp, day.activeIndicatorHeight)
        assertAllAchromaticOpaque(day)

        // Night 16-level grayscale (isDark=true, highContrastMono=false)
        val night = resolveEinkPaletteTokens(darkMode = true, highContrastMono = false)
        assertTrue(night.isDark)
        assertFalse(night.highContrastMono)
        assertEquals(0xFF000000.toInt(), night.surface.toArgb())
        assertEquals(0xFF000000.toInt(), night.background.toArgb())
        assertEquals(0xFF111111.toInt(), night.surfaceSubtle.toArgb())
        assertEquals(0xFF222222.toInt(), night.surfaceTint.toArgb())
        assertEquals(0xFF333333.toInt(), night.divider.toArgb())
        assertEquals(0xFF555555.toInt(), night.borderSubtle.toArgb())
        assertEquals(0xFFFFFFFF.toInt(), night.borderStrong.toArgb())
        assertEquals(0xFFAAAAAA.toInt(), night.inkMuted.toArgb())
        assertEquals(0xFFDDDDDD.toInt(), night.inkSecondary.toArgb())
        assertEquals(0xFFFFFFFF.toInt(), night.ink.toArgb())
        assertEquals(0xFFFFFFFF.toInt(), night.accentBg.toArgb())
        assertEquals(0xFF000000.toInt(), night.accentInk.toArgb())
        assertEquals(4.dp, night.subtleRadius)
        assertEquals(10.dp, night.pillRadius)
        assertEquals(3.dp, night.activeIndicatorHeight)
        assertAllAchromaticOpaque(night)

        // High-Contrast Pure B&W Day & Night (strictly binary #000000/#FFFFFF, 0dp corners)
        val monoDay = resolveEinkPaletteTokens(darkMode = false, highContrastMono = true)
        val monoNight = resolveEinkPaletteTokens(darkMode = true, highContrastMono = true)
        assertEquals(0.dp, monoDay.subtleRadius)
        assertEquals(0.dp, monoDay.pillRadius)
        assertEquals(0.dp, monoNight.subtleRadius)
        assertEquals(0.dp, monoNight.pillRadius)
        assertStrictlyBinary(monoDay)
        assertStrictlyBinary(monoNight)
    }

    @Test
    fun prefsPersistHighContrastMonoAndBottomBarStyleAndSyncLiveToReaderTheme() {
        assertFalse(EinkShelfPrefs.load(app).highContrastMono)
        assertEquals(EinkBottomBarStyle.ICON_TEXT, EinkShelfPrefs.load(app).bottomBarStyle)
        assertEquals(EinkBottomBarStyle.ICON_TEXT, EinkBottomBarStyle.fromWire("unknown_value"))
        assertEquals(EinkBottomBarStyle.ICON_ONLY, EinkBottomBarStyle.fromWire("icon_only"))

        var observedHighContrast = false
        var observedStyle = EinkBottomBarStyle.ICON_TEXT
        compose.setContent {
            ReaderTheme(einkMode = true) {
                observedHighContrast = LocalEinkHighContrastMono.current
                observedStyle = LocalEinkBottomBarStyle.current
                Text("hc=$observedHighContrast,style=${observedStyle.wireValue}")
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("hc=false,style=icon_text").assertIsDisplayed()

        // Updating SharedPreferences via EinkShelfPrefs immediately recomposes ReaderTheme live!
        compose.runOnIdle {
            EinkShelfPrefs.setHighContrastMono(app, true)
            EinkShelfPrefs.setBottomBarStyle(app, EinkBottomBarStyle.ICON_ONLY)
        }
        compose.waitForIdle()
        compose.onNodeWithText("hc=true,style=icon_only").assertIsDisplayed()
        assertTrue(EinkShelfPrefs.load(app).highContrastMono)
        assertEquals(EinkBottomBarStyle.ICON_ONLY, EinkShelfPrefs.load(app).bottomBarStyle)
    }

    @Test
    fun pureKotlinIconsSixTabBottomNavAndFramelessPagerWorkInBothDisplayModes() {
        // Verify all pure Kotlin ImageVectors build with 24dp viewport and non-empty vector path nodes.
        val allIcons = listOf(
            EinkIcons.Home, EinkIcons.Library, EinkIcons.Favorites, EinkIcons.ReadLists,
            EinkIcons.History, EinkIcons.Settings, EinkIcons.Offline, EinkIcons.Search,
            EinkIcons.Sun, EinkIcons.Moon, EinkIcons.Back, EinkIcons.FullRefresh, EinkIcons.Contrast,
        )
        for (vec in allIcons) {
            assertEquals(24.dp, vec.defaultWidth)
            assertEquals(24.dp, vec.defaultHeight)
            assertTrue("Vector icon ${vec.name} must have path nodes", vec.root.size > 0)
        }

        var selectedTab by mutableStateOf(EinkMainTab.HOME)
        var barStyle by mutableStateOf(EinkBottomBarStyle.ICON_TEXT)
        var page by mutableStateOf(0)
        var jumpOpened = false

        compose.setContent {
            EinkMonoTheme(bottomBarStyle = barStyle) {
                Box(Modifier.fillMaxSize()) {
                    EinkShelfTopBar(
                        route = EinkRoute.Home(),
                        headerTitle = "首页",
                        activeSearch = "",
                        darkMode = false,
                        offlineCompletedCount = 3,
                        onSelectHomeView = {},
                        onBackSubPage = {},
                        onOpenSearchDialog = {},
                        onToggleDarkMode = {},
                        onOpenOfflineShelf = {},
                        modifier = Modifier.align(Alignment.TopCenter),
                    )
                    EinkPagerBar(
                        currentPage = page,
                        totalPages = 5,
                        totalElements = 42L,
                        loading = false,
                        onPrevious = { if (page > 0) page-- },
                        onNext = { if (page < 4) page++ },
                        onOpenJumpDialog = { jumpOpened = true },
                        onFirstPage = { page = 0 },
                        onLastPage = { page = 4 },
                        modifier = Modifier.align(Alignment.Center),
                    )
                    EinkBottomNavBar(
                        activeTab = selectedTab,
                        onSelectTab = { selectedTab = it },
                        style = barStyle,
                        hasUpdateBadge = true,
                        modifier = Modifier.align(Alignment.BottomCenter),
                    )
                }
            }
        }
        compose.waitForIdle()

        // Top bar shows lightweight capsules (Offline(3), Search, Dark) and ZERO frontlight button.
        compose.onNodeWithText("离线 (3)").assertIsDisplayed()
        compose.onNodeWithText("搜索").assertIsDisplayed()
        compose.onNodeWithText("夜间").assertIsDisplayed()
        compose.onAllNodesWithText("前光", substring = true).assertCountEquals(0)
        compose.onAllNodesWithText("亮度", substring = true).assertCountEquals(0)

        // All 6 tabs visible in icon_text mode; tapping Settings selects SETTINGS tab.
        assertEquals(6, EinkMainTab.entries.size)
        for (tab in EinkMainTab.entries) {
            compose.onNodeWithText(tab.label).assertIsDisplayed()
        }
        compose.onNodeWithText("设置").performClick()
        assertEquals(EinkMainTab.SETTINGS, selectedTab)
        compose.onNodeWithText("设置").assertIsSelected()

        // Switch to icon_only: text labels disappear, accessibility contentDescriptions stay clickable!
        compose.runOnIdle { barStyle = EinkBottomBarStyle.ICON_ONLY }
        compose.waitForIdle()
        compose.onAllNodesWithText("书库").assertCountEquals(0)
        compose.onNodeWithContentDescription("书库").assertIsDisplayed().performClick()
        assertEquals(EinkMainTab.LIBRARIES, selectedTab)

        // Compact frameless pager bar: « ‹ 1 / 5 › »
        compose.onNodeWithText("1 / 5").assertIsDisplayed()
        compose.onNodeWithTag("eink_pager_first").assertIsNotEnabled()
        compose.onNodeWithTag("eink_pager_prev").assertIsNotEnabled()
        compose.onNodeWithTag("eink_pager_next").performClick()
        assertEquals(1, page)
        compose.onNodeWithText("2 / 5").assertIsDisplayed()
        compose.onNodeWithTag("eink_pager_last").performClick()
        assertEquals(4, page)
        compose.onNodeWithText("5 / 5").assertIsDisplayed()
        compose.onNodeWithTag("eink_pager_first").performClick()
        assertEquals(0, page)
        compose.onNodeWithTag("eink_pager_jump").performClick()
        assertTrue(jumpOpened)
    }

    @Test
    fun einkReaderBottomBarSupportsDualModeAndAllFiveSemanticLongPressQuickSheets() {
        var pickedMode: Pair<ReadingMode, Boolean>? = null
        var pickedOrientation: ReaderOrientation? = null
        var pickedContrastPreset: EinkOffloadPreset? = null
        var fullRefreshClicks = 0
        var intervalUpdated = -1
        var settingsOpened = 0
        var cropToggled = 0

        val actions = EinkReaderQuickSheetActions(
            onSelectReadingMode = { m, dbl -> pickedMode = m to dbl },
            onSelectOrientation = { pickedOrientation = it },
            onToggleCrop = { cropToggled++ },
            onSelectContrastPreset = { pickedContrastPreset = it },
            onFullRefresh = { fullRefreshClicks++ },
            onRefreshIntervalChange = { intervalUpdated = it },
            onOpenFullSettings = { settingsOpened++ },
        )

        compose.setContent {
            ReaderTheme(einkMode = true) {
                Box(Modifier.fillMaxSize()) {
                    Box(Modifier.align(Alignment.BottomCenter)) {
                        ReaderBottomBar(
                            cropBorders = false,
                            onMode = {},
                            onOrientation = {},
                            onCrop = { cropToggled++ },
                            onSettings = { settingsOpened++ },
                            quickSheetActions = actions,
                        )
                    }
                }
            }
        }
        compose.waitForIdle()

        // Default icon_text shows 5 concise labels (no bubble -> Full Refresh in slot 4).
        for (label in listOf("模式", "旋转", "裁边", "全刷", "设置")) {
            compose.onNodeWithText(label).assertIsDisplayed()
        }

        // 1. Long-press Mode -> Reading Mode quick sheet
        compose.onNodeWithTag("eink_reader_key_mode").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("阅读模式速切").assertIsDisplayed()
        compose.onNodeWithText("双页模式").performClick()
        compose.waitForIdle()
        assertEquals(ReadingMode.RIGHT_TO_LEFT to true, pickedMode)
        compose.onAllNodesWithText("阅读模式速切").assertCountEquals(0)

        // 2. Long-press Rotation -> 4-way Rotation quick sheet
        compose.onNodeWithTag("eink_reader_key_rotation").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("四向旋转直选").assertIsDisplayed()
        compose.onNodeWithText("横屏左").performClick()
        compose.waitForIdle()
        assertEquals(ReaderOrientation.LOCKED_LANDSCAPE, pickedOrientation)

        // 3. Long-press Crop -> Contrast & Levels quick sheet
        compose.onNodeWithTag("eink_reader_key_crop").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("对比度与色阶速调").assertIsDisplayed()
        compose.onNodeWithText("高对比锐化").performClick()
        compose.waitForIdle()
        assertEquals(EinkOffloadPreset.CRISP_BW, pickedContrastPreset)
        compose.onNodeWithText("关闭").performClick()
        compose.waitForIdle()

        // 4. Long-press Full Refresh -> Full Refresh quick sheet
        compose.onNodeWithTag("eink_reader_key_refresh").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("全刷消残影").assertIsDisplayed()
        compose.onNodeWithText("立即全刷清残影").performClick()
        compose.onNodeWithText("每 3 页").performClick()
        compose.waitForIdle()
        assertEquals(1, fullRefreshClicks)
        assertEquals(3, intervalUpdated)
        assertEquals(
            "Reader full-refresh quick sheet must never mutate bookshelf autoFullRefreshEveryPages",
            EinkShelfPrefs.DEFAULT_AUTO_FULL_REFRESH_PAGES,
            EinkShelfPrefs.getAutoFullRefreshEveryPages(app),
        )
        compose.onAllNodesWithText("关闭")[0].performClick()
        compose.waitForIdle()

        // 5. Long-press Settings -> Quick Tools sheet (toggle icon_only & highContrastMono live!)
        compose.onNodeWithTag("eink_reader_key_settings").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("快捷工具与外观").assertIsDisplayed()
        compose.onNodeWithText("仅图标").performClick()
        compose.onNodeWithText("高对比纯黑白").performClick()
        compose.waitForIdle()
        assertEquals(EinkBottomBarStyle.ICON_ONLY, EinkShelfPrefs.loadBottomBarStyle(app))
        assertTrue(EinkShelfPrefs.isHighContrastMono(app))
        compose.onNodeWithText("打开完整阅读设置").performClick()
        compose.waitForIdle()
        assertEquals(1, settingsOpened)
        // Bottom bar live-switched to icon_only: short text labels removed while contentDescriptions remain!
        compose.onAllNodesWithText("模式").assertCountEquals(0)
        compose.onNodeWithContentDescription("阅读模式").assertIsDisplayed()
    }

    @Test
    fun standardColorReaderBottomBarRemainsIsolatedFromEinkK1LabelsAndQuickSheets() {
        compose.setContent {
            ReaderTheme(einkMode = false) {
                ReaderBottomBar(
                    cropBorders = false,
                    onMode = {},
                    onOrientation = {},
                    onCrop = {},
                    onSettings = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithContentDescription("阅读模式").assertIsDisplayed()
        compose.onNodeWithContentDescription("阅读设置").assertIsDisplayed()
        // Standard color reader never renders e-ink K1 bar tag or e-ink short text labels.
        compose.onAllNodesWithText("模式").assertCountEquals(0)
        compose.onAllNodesWithText("全刷").assertCountEquals(0)
    }

    @Test
    fun einkReaderQuickSheetReflectsLiveActionStateUpdatesWhileOpen() {
        var cropState by mutableStateOf(false)
        var invertState by mutableStateOf(false)
        var offloadState by mutableStateOf(EinkOffloadConfig.DEFAULT.copy(enabled = false))
        var intervalState by mutableIntStateOf(0)

        compose.setContent {
            ReaderTheme(einkMode = true) {
                Box(Modifier.fillMaxSize()) {
                    Box(Modifier.align(Alignment.BottomCenter)) {
                        ReaderBottomBar(
                            cropBorders = cropState,
                            onMode = {},
                            onOrientation = {},
                            onCrop = { cropState = !cropState },
                            onSettings = {},
                            quickSheetActions = EinkReaderQuickSheetActions(
                                cropBorders = cropState,
                                invertedColors = invertState,
                                einkOffloadConfig = offloadState,
                                refreshIntervalPages = intervalState,
                                onToggleCrop = { cropState = !cropState },
                                onToggleInvert = { invertState = !invertState },
                                onSelectContrastPreset = { preset ->
                                    offloadState = if (preset != null) {
                                        offloadState.clearAdvancedOverrides().copy(enabled = true, preset = preset)
                                    } else {
                                        offloadState.copy(enabled = false)
                                    }
                                },
                                onRefreshIntervalChange = { intervalState = it },
                            ),
                        )
                    }
                }
            }
        }
        compose.waitForIdle()

        // Open Contrast & Levels sheet and toggle controls while sheet remains open: selection updates live.
        compose.onNodeWithTag("eink_reader_key_crop").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("自动裁切白边").assertIsNotSelected().performClick()
        compose.waitForIdle()
        compose.onNodeWithText("自动裁切白边").assertIsSelected()
        compose.onNodeWithText("反色显示").assertIsNotSelected().performClick()
        compose.waitForIdle()
        compose.onNodeWithText("反色显示").assertIsSelected()
        compose.onNodeWithText("高对比锐化").assertIsNotSelected().performClick()
        compose.waitForIdle()
        compose.onNodeWithText("高对比锐化").assertIsSelected()
        compose.onNodeWithText("关闭").performClick()
        compose.waitForIdle()

        // Open Full Refresh sheet and verify live interval selection without mutating bookshelf prefs.
        compose.onNodeWithTag("eink_reader_key_refresh").performTouchInput { longClick() }
        compose.waitForIdle()
        compose.onNodeWithText("每 3 页").assertIsNotSelected().performClick()
        compose.waitForIdle()
        compose.onNodeWithText("每 3 页").assertIsSelected()
        assertEquals(EinkShelfPrefs.DEFAULT_AUTO_FULL_REFRESH_PAGES, EinkShelfPrefs.getAutoFullRefreshEveryPages(app))
    }

    @Test
    fun buildEinkQuickSheetActionsWiresNativeReaderSettingsAndHostAppearance() {
        ServerHttp.init(app)
        PlatformCookieStore.clearAll()
        val server = LocalTestHttpServer {
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/json")
                .body("{}")
        }
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val origin = ServerOrigin.parse(server.url())
            PlatformCookieStore.setCookie(origin.url, "fk115_session=k1-test; Path=/")
            val session = ReaderPreferences.Session(origin, false)
            val api = ReaderApi(session)
            api.seedIdentity("u-k1", admin = false, rolesKnown = true)
            val activity = Robolectric.buildActivity(ComponentActivity::class.java).setup().get()
            var applyAppearanceCalls = 0
            var renderViewerCalls = 0
            var flashChangedCalls = 0
            var colorSettingsOpened = 0
            var fullRefreshCalls = 0
            lateinit var controller: ReaderSettingsAndFilterController

            val host = object : ReaderSettingsHost {
                override val activity: Activity get() = activity
                override val readerScope: CoroutineScope get() = scope
                override val api: ReaderApi get() = api
                override val seriesId: String get() = "s-k1"
                override val isEinkMode: Boolean get() = true
                override val isClosing: Boolean get() = false
                override val isDestroyed: Boolean get() = false
                override val isResumed: Boolean get() = true
                override val isReady: Boolean get() = true
                override val isStatusVisible: Boolean get() = false
                override val book: ReaderBook? get() = null
                override val page: Int get() = 1
                override val selectedPage: Int? get() = 1
                override val hasPrefetchJob: Boolean get() = false
                override val effectiveMode: ReadingMode
                    get() = controller.config?.mode?.takeIf { it != ReadingMode.DEFAULT } ?: ReadingMode.LEFT_TO_RIGHT
                override val readingDirection: SeriesReadingDirection get() = SeriesReadingDirection()
                override val bookReadingDirectionHint: ReadingMode? get() = null
                override fun onSeriesTitleLoaded(title: String) = Unit
                override fun onReadingDirectionLoaded(direction: SeriesReadingDirection) = Unit
                override fun onBackgroundSettingChanged() = Unit
                override fun onShowGuideChanged(visible: Boolean) = Unit
                override fun onFlashSettingChanged() { flashChangedCalls++ }
                override fun onCancelInspecting() = Unit
                override fun onConfigRefreshedForMagnifier(updated: ReaderConfigSnapshot) = Unit
                override fun onApplyBrightness() = Unit
                override fun onApplyAppearance() { applyAppearanceCalls++ }
                override fun onRenderViewer() { renderViewerCalls++ }
                override fun onSyncFreeLoupeHost() = Unit
                override fun onInspectWebtoon() = Unit
                override fun onPrefetchNext() = Unit
                override fun toast(message: String) = Unit
            }

            controller = ReaderSettingsAndFilterController(host)
            runBlocking {
                controller.applyConfiguration(
                    ReaderSeries(JSONObject("""{"id":"s-k1","name":"K1"}"""), explicitDirectionSupported = false),
                    JSONObject(),
                )
            }
            fun buildActions(doublePages: Boolean = false) = controller.buildEinkQuickSheetActions(
                doublePages = doublePages,
                onFullRefresh = { fullRefreshCalls++ },
                onOpenMode = {},
                onOpenOrientation = {},
                onOpenColorSettings = { colorSettingsOpened++ },
                onOpenFullSettings = {},
            )

            // 1. Reading mode + spreadCombine
            val beforeRender = renderViewerCalls
            buildActions().onSelectReadingMode!!.invoke(ReadingMode.RIGHT_TO_LEFT, true)
            assertEquals(ReadingMode.RIGHT_TO_LEFT, controller.config?.mode)
            assertEquals(SpreadCombineMode.ALWAYS, controller.config?.spreadCombine)
            assertTrue(renderViewerCalls > beforeRender)
            buildActions(doublePages = true).onSelectReadingMode!!.invoke(ReadingMode.LEFT_TO_RIGHT, false)
            assertEquals(ReadingMode.LEFT_TO_RIGHT, controller.config?.mode)
            assertEquals(SpreadCombineMode.NONE, controller.config?.spreadCombine)

            // 2. Orientation
            buildActions().onSelectOrientation!!.invoke(ReaderOrientation.LOCKED_LANDSCAPE)
            assertEquals(ReaderOrientation.LOCKED_LANDSCAPE, controller.config?.orientation)
            assertEquals(ReaderOrientation.LOCKED_LANDSCAPE, buildActions().currentOrientation)

            // 3. Crop & Invert (triggers appearance & redraw)
            val initialCrop = controller.config?.cropBordersPager == true
            assertEquals(initialCrop, buildActions().cropBorders)
            val beforeInvertApply = applyAppearanceCalls
            buildActions().onToggleCrop!!.invoke()
            assertEquals(!initialCrop, controller.config?.cropBordersPager)
            assertEquals(!initialCrop, buildActions().cropBorders)
            buildActions().onToggleInvert!!.invoke()
            assertTrue(controller.config?.invertedColors == true)
            assertTrue(applyAppearanceCalls > beforeInvertApply)
            assertTrue(buildActions().invertedColors)

            // 4. Offload preset updates NativeReaderSettings & redraws immediately
            val beforeOffloadRender = renderViewerCalls
            buildActions().onSelectContrastPreset!!.invoke(EinkOffloadPreset.CRISP_BW)
            assertTrue(controller.config?.einkOffload?.enabled == true)
            assertEquals(EinkOffloadPreset.CRISP_BW, controller.config?.einkOffload?.preset)
            assertTrue(renderViewerCalls > beforeOffloadRender)
            buildActions().onSelectContrastPreset!!.invoke(null)
            assertFalse(controller.config?.einkOffload?.enabled == true)

            // 5. Reader flashOnPageChange / flashEveryPages (zero pollution of bookshelf prefs)
            val beforeFlash = flashChangedCalls
            buildActions().onRefreshIntervalChange!!.invoke(3)
            assertTrue(controller.config?.flashOnPageChange == true)
            assertEquals(3, controller.config?.flashEveryPages)
            assertEquals(3, buildActions().refreshIntervalPages)
            assertTrue(flashChangedCalls > beforeFlash)
            assertEquals(EinkShelfPrefs.DEFAULT_AUTO_FULL_REFRESH_PAGES, EinkShelfPrefs.getAutoFullRefreshEveryPages(app))
            buildActions().onRefreshIntervalChange!!.invoke(0)
            assertFalse(controller.config?.flashOnPageChange == true)
            assertEquals(0, buildActions().refreshIntervalPages)

            // 6. Dark mode -> host.onApplyAppearance, plus full refresh & color settings tab
            val beforeDarkApply = applyAppearanceCalls
            buildActions().onDarkModeChange!!.invoke(true)
            assertEquals(beforeDarkApply + 1, applyAppearanceCalls)
            buildActions().onFullRefresh!!.invoke()
            assertEquals(1, fullRefreshCalls)
            buildActions().onOpenColorSettings!!.invoke()
            assertEquals(1, colorSettingsOpened)
        } finally {
            scope.cancel()
            server.close()
            PlatformCookieStore.clearAll()
        }
    }

    @Suppress("DEPRECATION")
    @Test
    fun einkBookshelfOnResumeSyncsDiskPrefsRefreshesSystemBarsAndLayoutEpoch() {
        app.getSharedPreferences("fk115_mobile", Context.MODE_PRIVATE).edit().clear().commit()
        val base = EinkShelfPrefs(
            darkMode = false,
            highContrastMono = false,
            bottomBarStyle = EinkBottomBarStyle.ICON_TEXT,
            pinnedUserId = "u-keep",
            pinnedUsername = "reader",
        )
        val synced = base.syncFromDiskPreservingIdentity(
            EinkShelfPrefs(
                darkMode = true,
                highContrastMono = true,
                bottomBarStyle = EinkBottomBarStyle.ICON_ONLY,
                pinnedUserId = "",
                pinnedUsername = "",
            ),
        )
        assertTrue(synced.darkMode)
        assertTrue(synced.highContrastMono)
        assertEquals(EinkBottomBarStyle.ICON_ONLY, synced.bottomBarStyle)
        assertEquals("u-keep", synced.pinnedUserId)
        assertTrue(base.affectsShelfLayoutComparedTo(synced))

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).use { controller ->
            val activity = controller.setup().get()
            Shadows.shadowOf(Looper.getMainLooper()).idle()
            val getShelfPrefs = EinkBookshelfActivity::class.java.getDeclaredMethod("getShelfPrefs").apply { isAccessible = true }
            val getLayoutEpoch = EinkBookshelfActivity::class.java.getDeclaredMethod("getLayoutEpoch").apply { isAccessible = true }
            val initialEpoch = getLayoutEpoch.invoke(activity) as Int
            val initialPrefs = getShelfPrefs.invoke(activity) as EinkShelfPrefs
            assertFalse(initialPrefs.darkMode)
            assertFalse(initialPrefs.highContrastMono)
            assertEquals(EinkBottomBarStyle.ICON_TEXT, initialPrefs.bottomBarStyle)

            // Simulate reader quick-tools mutating EinkShelfPrefs on disk while bookshelf is paused.
            controller.pause()
            EinkShelfPrefs.setDarkMode(app, true)
            EinkShelfPrefs.setHighContrastMono(app, true)
            EinkShelfPrefs.setBottomBarStyle(app, EinkBottomBarStyle.ICON_ONLY)
            controller.resume()
            Shadows.shadowOf(Looper.getMainLooper()).idle()

            val updatedPrefs = getShelfPrefs.invoke(activity) as EinkShelfPrefs
            assertTrue("onResume must sync darkMode from disk", updatedPrefs.darkMode)
            assertTrue("onResume must sync highContrastMono from disk", updatedPrefs.highContrastMono)
            assertEquals(EinkBottomBarStyle.ICON_ONLY, updatedPrefs.bottomBarStyle)
            assertEquals("bottomBarStyle change must bump layoutEpoch", initialEpoch + 1, getLayoutEpoch.invoke(activity) as Int)
            assertEquals(AndroidColor.BLACK, activity.window.statusBarColor)

            // Subsequent bookshelf save must not clobber reader-updated prefs with stale pre-pause state.
            val handlePrefs = EinkBookshelfActivity::class.java.getDeclaredMethod("handlePrefsChange", EinkShelfPrefs::class.java)
                .apply { isAccessible = true }
            handlePrefs.invoke(activity, updatedPrefs.copy(mergeBangumi = true))
            val persisted = EinkShelfPrefs.load(app)
            assertTrue(persisted.darkMode)
            assertTrue(persisted.highContrastMono)
            assertEquals(EinkBottomBarStyle.ICON_ONLY, persisted.bottomBarStyle)
            assertTrue(persisted.mergeBangumi)
        }
    }

    private fun assertAllAchromaticOpaque(tokens: EinkPaletteTokens) {
        val colors = listOf(
            tokens.surface, tokens.background, tokens.surfaceSubtle, tokens.surfaceTint,
            tokens.divider, tokens.borderSubtle, tokens.borderStrong, tokens.inkMuted,
            tokens.inkSecondary, tokens.ink, tokens.accentBg, tokens.accentInk,
        )
        for (c in colors) {
            val argb = c.toArgb()
            val a = (argb ushr 24) and 0xFF
            val r = (argb ushr 16) and 0xFF
            val g = (argb ushr 8) and 0xFF
            val b = argb and 0xFF
            assertEquals("Alpha must be 0xFF for $c", 0xFF, a)
            assertEquals("R must equal G for $c", r, g)
            assertEquals("G must equal B for $c", g, b)
        }
    }

    private fun assertStrictlyBinary(tokens: EinkPaletteTokens) {
        val colors = listOf(
            tokens.surface, tokens.background, tokens.surfaceSubtle, tokens.surfaceTint,
            tokens.divider, tokens.borderSubtle, tokens.borderStrong, tokens.inkMuted,
            tokens.inkSecondary, tokens.ink, tokens.accentBg, tokens.accentInk,
        )
        for (c in colors) {
            assertTrue("High-contrast token $c must be strictly Black or White", c == Color.Black || c == Color.White)
        }
    }
}
