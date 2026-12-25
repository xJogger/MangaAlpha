package io.github.xjogger.fakekomga115.reader.ui

import android.content.ComponentName
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color as AndroidColor
import android.graphics.Paint
import android.graphics.Rect as AndroidRect
import android.view.View
import android.view.WindowInsets
import android.view.WindowInsetsController
import android.view.inspector.WindowInspector
import android.widget.Button
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxScope
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsNotSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.click
import androidx.compose.ui.test.doubleClick
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.core.graphics.ColorUtils
import com.github.takahirom.roborazzi.ExperimentalRoborazziApi
import com.github.takahirom.roborazzi.captureRoboImage
import com.github.takahirom.roborazzi.captureScreenRoboImage
import io.github.xjogger.fakekomga115.reader.bubble.BubbleCandidate
import io.github.xjogger.fakekomga115.reader.bubble.BubbleGeometry
import io.github.xjogger.fakekomga115.reader.bubble.BubbleKind
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupState
import io.github.xjogger.fakekomga115.reader.bubble.InPlaceStickerPlacement
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.BookLoadStatus
import io.github.xjogger.fakekomga115.readerHidesSystemBars
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.data.loadProgressDisplay
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.MangaFilterPresetId
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderOrientation
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionAppearance
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionInfo
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.ReaderTransitionView
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import java.io.File
import kotlin.math.ceil
import kotlin.math.floor
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w393dp-h820dp-notnight-mdpi")
@OptIn(ExperimentalRoborazziApi::class)
class ReaderUiScreenshotTest {
    @get:Rule(order = 0)
    val registerTestActivity = object : ExternalResource() {
        override fun before() {
            // The test Activity is only declared by the debug manifest dependency.
            val app = RuntimeEnvironment.getApplication()
            Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @Test
    fun darkChromeHasReadableForegrounds() = checkChrome(dark)

    @Test
    fun lightChromeHasReadableForegrounds() = checkChrome(light)

    @Test
    fun einkChromeHasOpaqueBlackAndWhiteContrastAndDarkSystemIcons() {
        val visible = mutableStateOf(true)
        lateinit var scheme: ColorScheme
        compose.setContent {
            ReaderTheme(einkMode = true) {
                val view = LocalView.current
                val colors = MaterialTheme.colorScheme
                SideEffect {
                    scheme = colors
                    applyReaderSystemBarAppearance((view.context as ComponentActivity).window, view, lightBars = true)
                }
                Box(Modifier.fillMaxSize().background(pageColor)) {
                    ReaderTopBar(visible.value, seriesTitle, bookTitle, false, {}, null, Modifier.align(Alignment.TopCenter))
                    if (visible.value) Column(Modifier.align(Alignment.BottomCenter)) {
                        ReaderBottomBar(false, {}, {}, {}, {})
                    }
                }
            }
        }
        val file = screenshot("eink-bars")
        compose.onRoot().captureRoboImage(file)
        val image = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
        assertEquals(AndroidColor.WHITE, image.getPixel(image.width - 4, 10))
        assertEquals(AndroidColor.WHITE, image.getPixel(image.width - 4, image.height - 10))
        for (title in listOf(seriesTitle, bookTitle)) {
            assertReadable(image, compose.onNodeWithText(title), AndroidColor.WHITE, title, minimumContrast = 7.0)
        }
        for (label in listOf("返回", "阅读模式", "阅读设置")) {
            assertReadable(image, compose.onNodeWithContentDescription(label), AndroidColor.WHITE, label, minimumContrast = 7.0)
        }
        image.recycle()
        assertEquals(Color.White, scheme.background)
        assertEquals(Color.Black, scheme.onSurface)
        for ((foreground, background) in listOf(
            scheme.onSurface to scheme.surface, scheme.onBackground to scheme.background,
            scheme.onPrimary to scheme.primary, scheme.onSecondaryContainer to scheme.secondaryContainer,
            scheme.onSurface to scheme.surfaceContainerHigh,
        )) {
            assertTrue(ColorUtils.calculateContrast(foreground.toArgb(), background.toArgb()) >= 7.0)
        }
        val bars = WindowInspector.getGlobalWindowViews().last().windowInsetsController?.systemBarsAppearance ?: 0
        val mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
        assertEquals(mask, bars and mask)

        val changeAt = compose.mainClock.currentTime
        compose.runOnIdle { visible.value = false }
        compose.onNodeWithText(seriesTitle).assertDoesNotExist()
        assertTrue(compose.mainClock.currentTime - changeAt < 200)
        compose.runOnIdle { visible.value = true }
        compose.onNodeWithText(seriesTitle).assertIsDisplayed()
    }

    @Test
    fun einkQuickSettingsShareTheActivityWindowAndBackDismissesImmediately() {
        val open = mutableStateOf(false)
        lateinit var activity: ComponentActivity
        compose.setContent {
            ReaderTheme(einkMode = true) {
                val view = LocalView.current
                SideEffect {
                    activity = view.context as ComponentActivity
                    applyReaderSystemBarAppearance(activity.window, view, lightBars = true)
                }
                Box(Modifier.fillMaxSize().background(pageColor)) {
                    if (open.value) {
                        ReaderQuickSettingsSheet(
                            ReaderQuickSetting.ORIENTATION, config, ReadingMode.RIGHT_TO_LEFT,
                            config.orientation, ReadingMode.RIGHT_TO_LEFT, controls, { open.value = false },
                        )
                    }
                }
            }
        }
        val windows = WindowInspector.getGlobalWindowViews()
        compose.runOnIdle { open.value = true }
        compose.onNodeWithText("屏幕旋转").assertIsDisplayed()
        compose.onNodeWithText("关闭").assertIsDisplayed()
        assertEquals(windows, WindowInspector.getGlobalWindowViews())
        val file = screenshot("eink-orientation")
        compose.onRoot().captureRoboImage(file)
        val image = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
        assertReadable(image, compose.onNodeWithText("屏幕旋转"), AndroidColor.WHITE, "屏幕旋转", minimumContrast = 7.0)
        image.recycle()
        compose.runOnIdle { activity.onBackPressedDispatcher.onBackPressed() }
        compose.onNodeWithText("屏幕旋转").assertDoesNotExist()
        assertEquals(windows, WindowInspector.getGlobalWindowViews())
    }

    @Test
    fun einkImmersionKeepsSystemBarsIndependentOfChromeAndStatus() {
        for (fullscreen in listOf(false, true)) {
            for (chrome in listOf(false, true)) {
                for (status in listOf(false, true)) {
                    assertEquals(fullscreen, readerHidesSystemBars(true, fullscreen, chrome, status))
                    assertEquals(fullscreen && !chrome && !status, readerHidesSystemBars(false, fullscreen, chrome, status))
                }
            }
        }
    }

    @Test
    fun einkSettingsPaginateAtLargeFontAndKeepTheColorPreviewTransparent() {
        val tab = mutableIntStateOf(0)
        var change: Pair<String, Any>? = null
        var edited by mutableStateOf(config.copy(flashOnPageChange = true, flashEveryPages = 1))
        var perSeries by mutableStateOf(true)
        var open by mutableStateOf(true)
        var pageTaps = 0
        lateinit var view: View
        compose.setContent {
            ReaderTheme(einkMode = true) {
                view = LocalView.current
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale = 1.6f)) {
                    Box(Modifier.size(380.dp, 300.dp)) {
                        Box(Modifier.matchParentSize().background(pageColor).clickable { pageTaps++ })
                        if (open) {
                            ReaderSettingsSheet(
                                edited, ReadingMode.RIGHT_TO_LEFT, ReadingMode.RIGHT_TO_LEFT,
                                ReaderSettingControls(perSeries, { perSeries = it }, { false }, false, {}, {}, { key, value, _ ->
                                    change = key to value
                                    when (key) {
                                        "flashEveryPages" -> edited = edited.copy(flashEveryPages = value as Int)
                                        "customBrightnessValue" -> edited = edited.copy(customBrightnessValue = value as Int)
                                    }
                                }, { _, _ -> }),
                                tab.intValue, { tab.intValue = it }, { open = false },
                                showLowBandwidth = true, lowBandwidthState = LowBandwidthState(),
                            )
                        }
                    }
                }
            }
        }
        compose.runOnIdle {
            view.dispatchApplyWindowInsets(
                WindowInsets.Builder()
                    .setInsetsIgnoringVisibility(WindowInsets.Type.statusBars(), android.graphics.Insets.of(0, 22, 0, 0))
                    .setInsetsIgnoringVisibility(WindowInsets.Type.navigationBars(), android.graphics.Insets.of(0, 0, 48, 32))
                    .build(),
            )
        }
        val seriesScope = compose.onNodeWithText("当前系列")
        val globalScope = compose.onNodeWithText("全局默认")
        seriesScope.assertFullyDisplayed().assertIsSelected()
        globalScope.assertFullyDisplayed().assertIsNotSelected()
        assertEquals(seriesScope.getBoundsInRoot().top, globalScope.getBoundsInRoot().top)
        globalScope.performClick().assertIsSelected()
        seriesScope.assertIsNotSelected().performClick().assertIsSelected()
        turnTo("双向翻转")
        compose.onNodeWithText("下一页").assertIsNotEnabled()

        compose.onNodeWithText("常规").performClick().assertIsSelected()
        compose.onNodeWithText("上一页").assertIsNotEnabled()
        turnTo("反转音量键").performTouchInput { click(center) }
        assertEquals("invertVolumeKeys" to true, change)
        turnTo("全刷间隔")
        compose.onNodeWithText("1 页").assertFullyDisplayed()
        compose.onNodeWithText("-1").assertIsNotEnabled()
        compose.onNodeWithText("+1").performClick()
        compose.onNodeWithText("2 页").assertFullyDisplayed()
        assertEquals("flashEveryPages" to 2, change)
        compose.runOnIdle { edited = edited.copy(flashEveryPages = 10) }
        compose.onNodeWithText("+1").assertIsNotEnabled()
        turnTo("账号级同步，适用于两种模式")
        assertStaticControls()

        val panel = compose.onNode(SemanticsMatcher.expectValue(SemanticsProperties.PaneTitle, "阅读设置"))
        val bounds = panel.fetchSemanticsNode().boundsInRoot
        assertTrue("sheet clears the bottom navigation bar", bounds.bottom <= 300f - 32f)
        assertTrue("sheet clears side navigation", bounds.right <= 380f - 48f)
        compose.onNodeWithText("关闭").performClick()
        panel.assertDoesNotExist()

        compose.runOnIdle {
            tab.intValue = ReaderColorTab
            edited = edited.copy(customBrightness = true, colorFilterEnabled = true)
            open = true
        }
        turnTo("反色模式").performTouchInput { click(center) }
        assertEquals("invertedColors" to true, change)
        turnTo("亮度")
        compose.onNodeWithText("-10").performClick()
        compose.onNodeWithText("-10%").assertFullyDisplayed()
        assertEquals("customBrightnessValue" to -10, change)
        turnTo(io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode.entries.last().label)
        compose.onNodeWithText("下一页").assertIsNotEnabled()
        val file = screenshot("eink-color-preview")
        compose.onRoot().captureRoboImage(file)
        val preview = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
        assertEquals(pageColor.toArgb(), preview.getPixel(12, 12))
        preview.recycle()
        compose.onRoot().performTouchInput { click(Offset(12f, 12f)) }
        panel.assertDoesNotExist()
        assertEquals(0, pageTaps)
    }

    @Test
    fun einkSettingsKeepAllTabsReachableAt220DpWithLargeTextAndInsets() {
        var tab by mutableIntStateOf(0)
        var flash by mutableStateOf(true)
        var viewportHeight by mutableIntStateOf(220)
        lateinit var view: View
        compose.setContent {
            ReaderTheme(einkMode = true) {
                view = LocalView.current
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale = 1.6f)) {
                    Box(Modifier.size(380.dp, viewportHeight.dp).background(pageColor)) {
                        ReaderSettingsSheet(
                            config.copy(flashOnPageChange = flash, customBrightness = true, colorFilterEnabled = true),
                            ReadingMode.RIGHT_TO_LEFT, ReadingMode.RIGHT_TO_LEFT,
                            ReaderSettingControls(true, {}, { true }, true, {}, {}, { _, _, _ -> }, { _, _ -> }),
                            tab, { tab = it }, {},
                            showLowBandwidth = true, lowBandwidthState = LowBandwidthState(policy = "force_on"),
                        )
                    }
                }
            }
        }
        compose.runOnIdle {
            view.dispatchApplyWindowInsets(
                WindowInsets.Builder()
                    .setInsetsIgnoringVisibility(WindowInsets.Type.statusBars(), android.graphics.Insets.of(0, 22, 0, 0))
                    .setInsetsIgnoringVisibility(WindowInsets.Type.navigationBars(), android.graphics.Insets.of(0, 0, 48, 32))
                    .build(),
            )
        }

        compose.onNodeWithText("双向翻转").assertDoesNotExist()
        turnTo("双向翻转")
        compose.onNodeWithText("常规").performClick()
        turnTo("全刷间隔")
        turnTo("管理员已全服强制开启")
        turnTo("气泡点击放大")
        compose.onNodeWithText("下一页").assertIsNotEnabled()
        assertVisibleSettings()
        compose.onRoot().captureRoboImage(screenshot("eink-short-general"))

        compose.runOnIdle {
            flash = false
            viewportHeight = 300
        }
        assertVisibleSettings()
        compose.onNodeWithText("下一页").assertIsNotEnabled()
        compose.onNodeWithText("色彩滤镜").performClick()
        compose.onNodeWithText("上一页").assertIsNotEnabled()
        turnTo("反色模式")
        turnTo(io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode.entries.last().label)
        compose.onNodeWithText("下一页").assertIsNotEnabled()
    }

    @Test
    fun einkQuickSettingsAndPageActionsCanActivateTheirLastItemsInAShortViewport() {
        val pageActions = mutableStateOf(false)
        var selected: Any? = null
        compose.setContent {
            ReaderTheme(einkMode = true) {
                Box(Modifier.size(380.dp, 220.dp)) {
                    if (pageActions.value) {
                        ReaderPageActionsSheet(LongPressPageTarget(2, 3), true, {}, { action, page -> selected = action to page })
                    } else {
                        ReaderQuickSettingsSheet(
                            ReaderQuickSetting.ORIENTATION, config, ReadingMode.RIGHT_TO_LEFT,
                            config.orientation, ReadingMode.RIGHT_TO_LEFT,
                            ReaderSettingControls(false, {}, { false }, false, {}, {}, { _, value, _ ->
                                selected = value
                            }, { _, _ -> }), {},
                        )
                    }
                }
            }
        }
        val orientation = ReaderOrientation.entries.last()
        turnTo(orientation.label).performClick()
        assertEquals(orientation.name, selected)
        compose.runOnIdle { pageActions.value = true }
        compose.onNodeWithText("第 3 页").performClick()
        val cover = turnTo(ReaderPageAction.COVER.label)
        compose.onRoot().captureRoboImage(screenshot("eink-short-page-actions"))
        cover.performClick()
        assertEquals(ReaderPageAction.COVER to 3, selected)
    }

    @Test
    fun einkNavigationStepsInReadingOrderAndJumpsInTheSameWindow() {
        var page by mutableIntStateOf(3)
        var total by mutableIntStateOf(25)
        var rtl by mutableStateOf(true)
        var side by mutableStateOf(false)
        var jump by mutableStateOf(false)
        var volume: Boolean? = null
        lateinit var activity: ComponentActivity
        compose.setContent {
            ReaderTheme(einkMode = true) {
                activity = LocalView.current.context as ComponentActivity
                Box(Modifier.fillMaxSize()) {
                    val step: (Int) -> Unit = { page = it }
                    val changeVolume: (Boolean) -> Unit = { volume = it }
                    if (side) {
                        VerticalChapterNavigator(page, total, true, true, step, changeVolume,
                            Modifier.align(Alignment.CenterEnd).height(330.dp), onJump = { jump = true })
                    } else {
                        ChapterNavigator(page, total, rtl, true, true, step, changeVolume,
                            Modifier.align(Alignment.BottomCenter), onJump = { jump = true })
                    }
                    if (jump) ReaderPageJumpOverlay(page, total, { jump = false }, step)
                }
            }
        }
        val windows = WindowInspector.getGlobalWindowViews()
        val previous = compose.onNodeWithText("-1")
        val next = compose.onNodeWithText("+1")
        assertTrue(next.getBoundsInRoot().left < previous.getBoundsInRoot().left)
        next.performClick()
        assertEquals(4, page)
        compose.onNodeWithContentDescription("下一卷").performClick()
        assertEquals(true, volume)
        compose.runOnIdle { rtl = false }
        assertTrue(previous.getBoundsInRoot().left < next.getBoundsInRoot().left)
        assertStaticControls()
        compose.onNodeWithText("第 4 / 25 页").performClick()
        assertEquals(windows, WindowInspector.getGlobalWindowViews())
        compose.onRoot().captureRoboImage(screenshot("eink-page-jump"))
        val input = compose.onNodeWithContentDescription("页码")
        val confirm = compose.onNodeWithText("确认")
        input.performTextReplacement("26")
        confirm.assertIsNotEnabled()
        input.performTextReplacement("0")
        confirm.assertIsNotEnabled()
        input.performTextReplacement("12")
        confirm.assertIsEnabled().performClick()
        assertEquals(12, page)

        compose.runOnIdle { side = true }
        assertTrue(previous.getBoundsInRoot().top < next.getBoundsInRoot().top)
        previous.performClick()
        assertEquals(11, page)
        assertStaticControls()
        compose.onNodeWithText("11/25").performClick()
        compose.runOnIdle { activity.onBackPressedDispatcher.onBackPressed() }
        confirm.assertDoesNotExist()
        compose.onNodeWithText("11/25").performClick()
        compose.onRoot().performTouchInput { click(Offset(8f, 8f)) }
        confirm.assertDoesNotExist()

        compose.runOnIdle {
            page = 1
            total = 1
        }
        previous.assertIsNotEnabled()
        next.assertIsNotEnabled()
        compose.onNodeWithText("1/1").performClick()
        compose.onNodeWithText("取消").performClick()
        confirm.assertDoesNotExist()
    }

    @Test
    fun seriesModeSelectionImmediatelyReversesProgressLabelsAndTrack() {
        val direction = SeriesReadingDirection.fromMetadata(JSONObject().put("readingDirection", "RIGHT_TO_LEFT"), true)
        var perSeries by mutableStateOf(true)
        var seriesMode by mutableStateOf<ReadingMode?>(null)
        var globalMode by mutableStateOf(ReadingMode.DEFAULT)
        var settingsOpen by mutableStateOf(false)
        var seekPage = 0
        setThemedContent(light) {
            val snapshot = config.copy(seriesMode = seriesMode, globalMode = globalMode)
            val effectiveMode = direction.resolve(snapshot, inferredWebtoon = false)
            Column(Modifier.align(Alignment.BottomCenter), horizontalAlignment = Alignment.CenterHorizontally) {
                ChapterNavigator(2, 180, effectiveMode == ReadingMode.RIGHT_TO_LEFT, true, true, { seekPage = it }, {})
                ReaderBottomBar(false, { settingsOpen = true }, {}, {}, {})
            }
            if (settingsOpen) {
                ReaderQuickSettingsSheet(
                    ReaderQuickSetting.MODE, snapshot.copy(mode = if (perSeries) seriesMode ?: ReadingMode.DEFAULT else globalMode),
                    effectiveMode, ReaderOrientation.DEFAULT, direction.resolve(snapshot, false, includeSeries = false),
                    ReaderSettingControls(
                        perSeries, { perSeries = it }, { seriesMode != null }, seriesMode != null,
                        { seriesMode = null }, { seriesMode = null }, { field, value, useSeries ->
                            assertEquals("mode", field)
                            if (useSeries) seriesMode = ReadingMode.fromStored(value as String)
                            else globalMode = ReadingMode.fromStored(value as String)
                        }, { _, _ -> },
                    ),
                    { settingsOpen = false },
                )
            }
        }

        val currentPage = compose.onNodeWithText("2")
        val totalPages = compose.onNodeWithText("180")
        val slider = compose.onNodeWithContentDescription("跳转页码")
        assertTrue(totalPages.getBoundsInRoot().right < currentPage.getBoundsInRoot().left)
        compose.onRoot().captureRoboImage(screenshot("series-progress-rtl"))
        slider.performTouchInput { click(Offset(width * .2f, center.y)) }
        compose.runOnIdle { assertTrue("RTL left seek: $seekPage", seekPage in 130..180) }
        slider.performTouchInput { click(Offset(width * .8f, center.y)) }
        compose.runOnIdle { assertTrue("RTL right seek: $seekPage", seekPage in 1..50) }

        compose.onNodeWithContentDescription("阅读模式").performClick()
        compose.onNodeWithText("当前：从右向左").assertIsDisplayed()
        compose.onNodeWithText("当前系列").assertIsSelected()
        compose.onNodeWithText("全局默认").assertIsNotSelected()
        compose.onNodeWithText("从左向右").performClick()
        assertEquals(ReadingMode.LEFT_TO_RIGHT, seriesMode)
        assertEquals(ReadingMode.DEFAULT, globalMode)
        assertTrue(currentPage.getBoundsInRoot().right < totalPages.getBoundsInRoot().left)
        compose.runOnIdle { seekPage = 0 }
        slider.performTouchInput { click(Offset(width * .2f, center.y)) }
        compose.runOnIdle { assertTrue("LTR left seek: $seekPage", seekPage in 1..50) }
        slider.performTouchInput { click(Offset(width * .8f, center.y)) }
        compose.runOnIdle { assertTrue("LTR right seek: $seekPage", seekPage in 130..180) }
        compose.onRoot().captureRoboImage(screenshot("series-progress-ltr"))
    }

    private fun turnTo(label: String): SemanticsNodeInteraction {
        repeat(60) {
            assertVisibleSettings()
            val matches = compose.onAllNodesWithText(label)
            if (matches.fetchSemanticsNodes().isNotEmpty()) return matches[0].assertFullyDisplayed()
            compose.onNodeWithText("下一页").assertIsEnabled().performClick()
        }
        error("Setting did not appear: $label")
    }

    private fun assertVisibleSettings() {
        assertStaticControls()
        val text = compose.onAllNodes(SemanticsMatcher.keyIsDefined(SemanticsProperties.Text))
        text.fetchSemanticsNodes().indices.forEach { text[it].assertFullyDisplayed() }
    }

    private fun assertStaticControls() {
        compose.onAllNodes(
            SemanticsMatcher.keyIsDefined(SemanticsActions.SetProgress) or
                SemanticsMatcher.keyIsDefined(SemanticsActions.ScrollBy) or
                SemanticsMatcher.keyIsDefined(SemanticsProperties.VerticalScrollAxisRange),
            useUnmergedTree = true,
        ).assertCountEquals(0)
    }

    private fun checkChrome(theme: Theme) {
        val vertical = mutableStateOf(false)
        val background = mutableStateOf(pageColor)
        compose.setContent {
            ReaderTheme(theme.colors, theme.isDark) {
                Box(Modifier.fillMaxSize().background(background.value)) {
                    ReaderTopBar(true, seriesTitle, bookTitle, false, {}, {}, Modifier.align(Alignment.TopCenter))
                    if (vertical.value) {
                        VerticalChapterNavigator(
                            2, 180, true, false, {}, {},
                            Modifier.align(Alignment.CenterEnd).height(340.dp),
                        )
                    }
                    Column(Modifier.align(Alignment.BottomCenter), horizontalAlignment = Alignment.CenterHorizontally) {
                        if (!vertical.value) ChapterNavigator(2, 180, true, false, true, {}, {})
                        ReaderBottomBar(vertical.value, {}, {}, {}, {})
                    }
                }
            }
        }

        for (direction in listOf("horizontal", "vertical")) {
            val underlay = if (theme.isDark) Color.White else Color.Black
            compose.runOnIdle {
                vertical.value = direction == "vertical"
                background.value = underlay
            }
            val file = screenshot("${theme.name}-bars-$direction")
            compose.onRoot().captureRoboImage(file)
            val image = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
            val chromeBackground = ColorUtils.compositeColors(
                readerBarBackgroundColor(theme.colors, theme.isDark).toArgb(), underlay.toArgb(),
            )
            for (title in listOf(seriesTitle, bookTitle, "2", "180")) {
                assertReadable(image, compose.onNodeWithText(title), chromeBackground, title)
            }
            for (label in listOf("返回", "在网页阅读器中打开", "阅读模式", "屏幕旋转", "自动裁切白边", "阅读设置")) {
                assertReadable(image, compose.onNodeWithContentDescription(label), chromeBackground, label)
            }
            for (label in listOf("上一卷", "下一卷")) {
                val bounds = compose.onNodeWithContentDescription(label).fetchSemanticsNode().boundsInRoot
                val center = AndroidRect(
                    bounds.center.x.toInt() - 12, bounds.center.y.toInt() - 12,
                    bounds.center.x.toInt() + 12, bounds.center.y.toInt() + 12,
                )
                assertReadable(image, center, chromeBackground, label)
            }
            image.recycle()
        }
    }

    @Test
    fun darkSettingsTabs() = checkSettingsTabs(dark)

    @Test
    fun lightSettingsTabs() = checkSettingsTabs(light)

    private fun checkSettingsTabs(theme: Theme) {
        val tab = mutableIntStateOf(0)
        setThemedContent(theme) {
            ReaderSettingsSheet(
                config, ReadingMode.RIGHT_TO_LEFT, ReadingMode.RIGHT_TO_LEFT, controls,
                tab.intValue, { tab.intValue = it }, {},
                showLowBandwidth = true, lowBandwidthState = LowBandwidthState(policy = "force_on", effective = true),
            )
        }
        val tabs = listOf("阅读模式", "常规", "色彩滤镜", "当前系列", "全局默认")
        captureSheet(theme, "settings-reading-mode", tabs + "缩放类型")

        compose.onNodeWithText("常规").performClick()
        compose.onNodeWithText("省流模式（压缩至 1280px）").assertIsNotEnabled()
        captureSheet(
            theme, "settings-general",
            tabs + listOf(
                "背景颜色", "缩放采样", "关闭（系统原生）", "区域平均", "Catmull-Rom", "Lanczos3",
                "翻页平滑动画", "管理员已全服强制开启",
            ),
        )

        compose.onNodeWithText("色彩滤镜").performClick()
        captureSheet(theme, "settings-color-filter", tabs + "反色模式")
    }

    @Test
    fun generalSettingsShowRippleOnlyOnSupportedHorizontalDevices() {
        var supported by mutableStateOf(false)
        var mode by mutableStateOf(ReadingMode.LEFT_TO_RIGHT)
        var change: Triple<String, Any, Boolean>? = null
        val seriesControls = controls.copy(
            perSeries = true,
            hasOverride = { it == "waterRippleMode" },
            onChange = { field, value, perSeries -> change = Triple(field, value, perSeries) },
        )
        setThemedContent(light) {
            ReaderSettingsSheet(
                config, mode, ReadingMode.RIGHT_TO_LEFT, seriesControls, 1, {}, {}, waterRippleSupported = supported,
            )
        }
        compose.onNodeWithText("水波纹翻页").assertDoesNotExist()
        compose.runOnIdle { supported = true }
        captureSheet(light, "settings-water-ripple", listOf("水波纹翻页", "关闭", "慢", "标准", "快"))
        compose.onNodeWithText("沿用全局").assertDoesNotExist()
        compose.onNodeWithText("快").performClick()
        compose.runOnIdle { assertEquals(Triple("waterRippleMode", WaterRippleMode.FAST.name, false), change) }
        for (verticalMode in listOf(ReadingMode.VERTICAL, ReadingMode.WEBTOON, ReadingMode.CONTINUOUS_VERTICAL)) {
            compose.runOnIdle { mode = verticalMode }
            compose.onNodeWithText("水波纹翻页").assertDoesNotExist()
        }
        compose.runOnIdle { mode = ReadingMode.RIGHT_TO_LEFT }
        compose.onNodeWithText("水波纹翻页").assertIsDisplayed()
    }

    @Test
    fun einkGeneralSettingsShowHardwareProbeButtonsWhenCallbacksProvided() {
        var baselineClicks = 0
        var reportClicks = 0
        var baselineMarked by mutableStateOf(false)
        compose.setContent {
            ReaderTheme(einkMode = true) {
                Box(Modifier.size(380.dp, 420.dp)) {
                    ReaderSettingsSheet(
                        config, ReadingMode.RIGHT_TO_LEFT, ReadingMode.RIGHT_TO_LEFT,
                        controls, 1, {}, {},
                        onMarkEinkProbeBaseline = {
                            baselineClicks++
                            baselineMarked = true
                        },
                        onReportEinkProbe = { reportClicks++ },
                        einkProbeBaselineMarked = baselineMarked,
                    )
                }
            }
        }
        turnTo("记录基线（翻页前点）").performClick()
        assertEquals(1, baselineClicks)
        turnTo("探测并上报硬件信息").performClick()
        assertEquals(1, reportClicks)
    }

    @Test
    fun splitPageBadgesAreShownInTheIndicatorAndProgressNavigator() {
        var page by mutableIntStateOf(1)
        var half by mutableStateOf<Int?>(1)
        setThemedContent(dark) {
            ReaderPageIndicator(page, 3, Modifier.align(Alignment.Center), halfNumber = half)
            ChapterNavigator(page, 3, false, true, true, {}, {}, Modifier.align(Alignment.BottomCenter), halfNumber = half)
        }
        for ((number, part) in listOf(1 to 1, 1 to 2, 2 to null, 1 to 2)) {
            compose.runOnIdle {
                page = number
                half = part
            }
            val expected = when (part) {
                1 -> "1①"
                2 -> "1②"
                else -> "2"
            }
            compose.onNodeWithText("$expected / 3").assertIsDisplayed()
            compose.onNodeWithText(expected).assertIsDisplayed()
        }
        compose.onRoot().captureRoboImage(screenshot("split-page-indicator-and-progress"))
    }

    @Test
    fun darkQuickSettings() = checkQuickSettings(dark)

    @Test
    fun lightQuickSettings() = checkQuickSettings(light)

    private fun checkQuickSettings(theme: Theme) {
        setThemedContent(theme) {
            ReaderQuickSettingsSheet(
                ReaderQuickSetting.MODE, config, ReadingMode.RIGHT_TO_LEFT, ReaderOrientation.DEFAULT,
                ReadingMode.RIGHT_TO_LEFT, controls, {},
            )
        }
        captureSheet(
            theme, "quick-settings",
            listOf("阅读模式", "当前：从右向左", "当前系列", "全局默认") + ReadingMode.entries.drop(1).map { it.label },
            selectedChip = "默认（当前：从右向左）",
        )
    }

    @Test
    fun darkPageActions() = checkPageActions(dark)

    @Test
    fun lightPageActions() = checkPageActions(light)

    private fun checkPageActions(theme: Theme) {
        setThemedContent(theme) { ReaderPageActionsSheet(LongPressPageTarget(2, 3), true, {}, { _, _ -> }) }
        captureSheet(theme, "page-actions", ReaderPageAction.entries.map { it.label } + "第 3 页", selectedChip = "第 2 页")
    }

    @Test
    fun darkStatusAcrossReaderBackgrounds() = checkStatusAcrossBackgrounds(dark, loading = false)

    @Test
    fun lightStatusAcrossReaderBackgrounds() = checkStatusAcrossBackgrounds(light, loading = false)

    @Test
    fun bookLoadingProgressIsReadableAcrossReaderBackgrounds() = checkStatusAcrossBackgrounds(dark, loading = true)

    @Test
    fun lightBookLoadingProgressIsReadableAcrossReaderBackgrounds() = checkStatusAcrossBackgrounds(light, loading = true)

    @Test
    fun epubUnsupportedCardRendersChineseCopyActionsAndReadableContrastAcrossThemes() {
        var code by mutableStateOf(EpubUnsupportedCode.REFLOW)
        var hasNext by mutableStateOf(true)
        var canDownload by mutableStateOf(true)
        var downloading by mutableStateOf(false)
        var downloadProgress by mutableStateOf<String?>(null)
        var activeTheme by mutableStateOf<Theme?>(dark)
        var skipped = 0
        var downloaded = 0
        var returned = 0

        compose.setContent {
            val theme = activeTheme
            val content: @Composable () -> Unit = {
                Box(Modifier.fillMaxSize().background(if (theme == null) Color.White else Color.Black)) {
                    ReaderStatusOverlay(
                        status = ReaderStatus(
                            message = code.wireCode,
                            loading = false,
                            epubUnsupported = EpubUnsupportedUiState(
                                code = code,
                                bookTitle = "特典小説.epub",
                                canDownload = canDownload,
                                nextBookTitle = if (hasNext) "第 4 卷" else null,
                                downloading = downloading,
                                downloadProgress = downloadProgress,
                            ),
                        ),
                        onBack = { returned++ },
                        modifier = Modifier.align(Alignment.Center),
                        onSkipNextVolume = if (hasNext) ({ skipped++ }) else null,
                        onDownloadOrOpenEpub = if (canDownload) ({ downloaded++ }) else null,
                    )
                }
            }
            if (theme == null) {
                ReaderTheme(einkMode = true, content = content)
            } else {
                ReaderTheme(theme.colors, theme.isDark, content = content)
            }
        }

        val reflowBody = "该文件为重排文字版电子书，不支持按漫画页面阅读。可下载原 EPUB 文件使用电子书阅读器打开，或通过 Kobo 无线同步阅读。"
        for ((name, theme, minimumContrast) in listOf(
            Triple("dark", dark, 4.5),
            Triple("light", light, 4.5),
            Triple("eink", null, 7.0),
        )) {
            compose.runOnIdle { activeTheme = theme }
            compose.onNodeWithText("文字排版型 EPUB").assertIsDisplayed()
            compose.onNodeWithText("特典小説.epub").assertIsDisplayed()
            compose.onNodeWithText(reflowBody).assertIsDisplayed()
            compose.onNodeWithText("跳过此卷，阅读下一卷").assertIsDisplayed()
            compose.onNodeWithText("下载 / 外部打开 EPUB").assertIsDisplayed()
            compose.onNodeWithText("返回详情页").assertIsDisplayed()

            val file = screenshot("$name-epub-reflow")
            compose.onRoot().captureRoboImage(file)
            val bitmap = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
            val scheme = theme?.colors ?: ReaderEinkColors
            assertReadable(bitmap, compose.onNodeWithText("文字排版型 EPUB"), scheme.surfaceContainerHigh.toArgb(), "$name epub title", minimumContrast)
            assertReadable(bitmap, compose.onNodeWithText(reflowBody), scheme.surfaceContainerHigh.toArgb(), "$name epub body", minimumContrast)
            assertReadable(bitmap, compose.onNodeWithText("跳过此卷，阅读下一卷"), scheme.primary.toArgb(), "$name epub skip", minimumContrast)
            val downloadFill = if (theme == null) AndroidColor.WHITE else scheme.secondaryContainer.toArgb()
            assertReadable(bitmap, compose.onNodeWithText("下载 / 外部打开 EPUB"), downloadFill, "$name epub download", minimumContrast)
            assertReadable(bitmap, compose.onNodeWithText("返回详情页"), scheme.surfaceContainerHigh.toArgb(), "$name epub back", minimumContrast)
            bitmap.recycle()
        }

        // Verify button callbacks & downloading state.
        compose.onNodeWithText("跳过此卷，阅读下一卷").performClick()
        compose.onNodeWithText("下载 / 外部打开 EPUB").performClick()
        compose.onNodeWithText("返回详情页").performClick()
        assertEquals(1, skipped)
        assertEquals(1, downloaded)
        assertEquals(1, returned)

        compose.runOnIdle {
            downloading = true
            downloadProgress = "正在下载 EPUB… 65%"
        }
        compose.onNodeWithText("正在下载 EPUB… 65%").assertIsDisplayed().assertIsNotEnabled()
        compose.onNodeWithText("跳过此卷，阅读下一卷").assertIsNotEnabled()

        // Verify DRM & INVALID states and hiding skip button when there is no next volume.
        compose.runOnIdle {
            downloading = false
            downloadProgress = null
            hasNext = false
            code = EpubUnsupportedCode.DRM
        }
        compose.onNodeWithText("受 DRM 保护的 EPUB").assertIsDisplayed()
        compose.onNodeWithText("该 EPUB 文件包含 DRM 加密保护，暂不支持解析阅读。").assertIsDisplayed()
        compose.onNodeWithText("跳过此卷，阅读下一卷").assertDoesNotExist()
        compose.onNodeWithText("下载 / 外部打开 EPUB").assertIsDisplayed()
        compose.onNodeWithText("返回详情页").assertIsDisplayed()

        compose.runOnIdle {
            canDownload = false
            code = EpubUnsupportedCode.INVALID
        }
        compose.onNodeWithText("无法解析该 EPUB 文件").assertIsDisplayed()
        compose.onNodeWithText("下载 / 外部打开 EPUB").assertDoesNotExist()
        compose.onNodeWithText("返回详情页").assertIsDisplayed()
    }

    private fun checkStatusAcrossBackgrounds(theme: Theme, loading: Boolean) {
        val background = mutableStateOf(Color.Black)
        val error = "请求失败，请检查连接后重试。"
        val progress = loadProgressDisplay(
            "正在打开漫画…",
            BookLoadStatus(active = true, stage = "downloading", provider = "115", bytesLoaded = 1_048_576, bytesTotal = 2_097_152),
            elapsedMs = 4000,
        )
        val status = if (loading) ReaderStatus("正在打开漫画…", loading = true, progress = progress)
        else ReaderStatus(error, retry = {})
        compose.setContent {
            ReaderTheme(theme.colors, theme.isDark) {
                Box(Modifier.fillMaxSize().background(background.value)) {
                    ReaderStatusOverlay(
                        status, {}, Modifier.align(Alignment.Center),
                        onEnableLowBandwidth = if (loading) ({}) else null,
                        onIgnoreLowBandwidth = if (loading) ({}) else null,
                    )
                }
            }
        }
        for ((name, color) in mapOf("white" to Color.White, "gray" to Color.Gray, "black" to Color.Black, "auto" to pageColor)) {
            compose.runOnIdle { background.value = color }
            val type = if (loading) "book-load" else "reader-status"
            val file = screenshot("${theme.name}-$type-$name")
            compose.onRoot().captureRoboImage(file)
            val bitmap = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
            val colors = theme.colors
            val labels = if (loading) mapOf(
                "115 网盘串流" to colors.secondaryContainer,
                "正在从网络源拉取数据分块…" to colors.surfaceContainerHigh,
                "50% · 1.0 MiB / 2.0 MiB" to colors.surfaceContainerHigh,
                "4 秒" to colors.surfaceContainerHigh,
                "页面较大，本次临时开启省流模式" to colors.secondaryContainer,
                "忽略" to colors.surfaceContainerHigh,
            ) else mapOf(error to colors.surfaceContainerHigh, "重试" to colors.primary)
            for ((label, fill) in labels + ("返回书架" to colors.surfaceContainerHigh)) {
                assertReadable(bitmap, compose.onNodeWithText(label).assertIsDisplayed(), fill.toArgb(), label)
            }
            bitmap.recycle()
        }
    }

    @Test
    fun colorFilterTabPortraitAccordionPresetsWebImportCurveAndFiveButtonBottomBar() {
        var bubbleEnabled by mutableStateOf(false)
        var edited by mutableStateOf(
            config.copy(
                hasSeriesMangaFilter = true,
                webSeriesMangaFilter = MangaFilterPresetId.WARM_PAPER.filter,
            ),
        )
        var importedClicks = 0
        var savedGlobal: ReaderMangaFilter? = null
        var clearedSeries = 0
        var showSheet by mutableStateOf(false)

        compose.setContent {
            ReaderTheme(dark.colors, dark.isDark) {
                Box(Modifier.size(360.dp, 820.dp).background(pageColor)) {
                    Box(Modifier.align(Alignment.BottomCenter)) {
                        ReaderBottomBar(
                            cropBorders = true,
                            onMode = {},
                            onOrientation = {},
                            onCrop = {},
                            onSettings = { showSheet = true },
                            bubbleEnabled = bubbleEnabled,
                            onToggleBubble = { bubbleEnabled = !bubbleEnabled },
                        )
                    }
                    if (showSheet) {
                        ReaderSettingsSheet(
                            config = edited,
                            effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                            fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                            controls = controls,
                            selectedTab = ReaderColorTab,
                            onTabChange = {},
                            onDismiss = { showSheet = false },
                            onMangaFilterChange = { edited = edited.copy(mangaFilter = it) },
                            onSaveGlobalMangaFilter = { savedGlobal = it },
                            onClearSeriesMangaFilter = { clearedSeries++ },
                            onImportWebSeriesFilter = {
                                importedClicks++
                                edited = edited.copy(mangaFilter = MangaFilterPresetId.WARM_PAPER.filter)
                            },
                            onCompareOriginalChange = {},
                        )
                    }
                }
            }
        }

        // Verify 5 bottom bar buttons fit cleanly within 360dp portrait width with zero overflow.
        for (desc in listOf("阅读模式", "屏幕旋转", "自动裁切白边", "气泡放大", "阅读设置")) {
            val node = compose.onNodeWithContentDescription(desc).assertIsDisplayed()
            val bounds = node.fetchSemanticsNode().boundsInRoot
            assertTrue("$desc left >= 0: $bounds", bounds.left >= 0f)
            assertTrue("$desc right <= 360: $bounds", bounds.right <= 360.5f)
        }
        compose.onNodeWithContentDescription("气泡放大").performClick()
        compose.runOnIdle { assertTrue(bubbleEnabled) }
        compose.onRoot().captureRoboImage(screenshot("dark-bottom-bar-5-buttons-360dp"))

        // Open Color Filter tab and verify action bar, 7 presets, and 3-layer accordion.
        compose.onNodeWithContentDescription("阅读设置").performClick()
        compose.onNodeWithTag("filter_compare_original").assertIsDisplayed()
        compose.onNodeWithTag("filter_import_web_series").assertIsDisplayed().performClick()
        compose.runOnIdle {
            assertEquals(1, importedClicks)
            assertEquals(MangaFilterPresetId.WARM_PAPER.filter, edited.mangaFilter)
        }
        compose.onNodeWithTag("filter_save_global").assertIsDisplayed().performClick()
        compose.runOnIdle { assertEquals(MangaFilterPresetId.WARM_PAPER.filter, savedGlobal) }
        compose.onNodeWithTag("filter_clear_series").assertIsDisplayed().performClick()
        compose.runOnIdle { assertEquals(1, clearedSeries) }

        // Presets row contains all 7 standard presets.
        compose.onNodeWithTag("filter_presets_row").assertIsDisplayed()
        for (preset in MangaFilterPresetId.standardPresets) {
            compose.onNodeWithText(preset.label).performScrollTo().assertIsDisplayed()
        }
        compose.onNodeWithText(MangaFilterPresetId.BW_CLEAN.label).performScrollTo().performClick()
        compose.runOnIdle { assertEquals(MangaFilterPresetId.BW_CLEAN.filter, edited.mangaFilter) }

        // Accordion starts collapsed; expanding Layer 1 shows spatial options; expanding Layer 2 shows Level curve.
        compose.onNodeWithText("启用防撞网与锐化").assertDoesNotExist()
        compose.onNodeWithTag("filter_accordion_1").performScrollTo().performClick()
        compose.onNodeWithText("启用防撞网与锐化").performScrollTo().assertIsDisplayed()

        compose.onNodeWithTag("filter_accordion_2").performScrollTo().performClick()
        compose.onNodeWithText("启用防撞网与锐化").assertDoesNotExist()
        compose.onNodeWithTag("filter_level_curve_canvas").performScrollTo().assertIsDisplayed()
        compose.onNodeWithText("启用色阶调节").performScrollTo().assertIsDisplayed()
        captureScreenRoboImage(screenshot("dark-color-filter-accordion-layer2"))

        compose.onNodeWithTag("filter_accordion_3").performScrollTo().performClick()
        compose.onNodeWithText("自定义亮度").performScrollTo().assertIsDisplayed()
        compose.onNodeWithText("色彩滤镜叠加").performScrollTo().assertIsDisplayed()
    }

    @Test
    fun einkColorFilterTabIsolatesWebAndColorPresetsAndStaysReachableAt220Dp() {
        var edited by mutableStateOf(
            config.copy(
                mangaFilter = ReaderMangaFilter.DEFAULT,
                webSeriesMangaFilter = MangaFilterPresetId.WARM_PAPER.filter,
            ),
        )
        compose.setContent {
            ReaderTheme(einkMode = true) {
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale = 1.6f)) {
                    Box(Modifier.size(380.dp, 220.dp).background(pageColor)) {
                        ReaderSettingsSheet(
                            config = edited,
                            effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                            fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                            controls = controls,
                            selectedTab = ReaderColorTab,
                            onTabChange = {},
                            onDismiss = {},
                            onMangaFilterChange = { edited = edited.copy(mangaFilter = it) },
                            onImportWebSeriesFilter = {},
                        )
                    }
                }
            }
        }

        // E-ink mode strictly forbids web import, compare button, color presets, and HSV/ColorTone/ColorSelect.
        for (forbidden in listOf("复制网页端本系列滤镜", "按住对比原图", "护眼暖纸", "暗夜柔光", "启用 HSV 色调", "启用双色调", "启用色彩选择")) {
            compose.onAllNodesWithText(forbidden).assertCountEquals(0)
        }
        assertStaticControls()

        // Activate e-ink clean contrast preset and verify Level click-step controls and的反色模式 stay reachable.
        turnTo(MangaFilterPresetId.EINK_CLEAN_CONTRAST.label).performClick()
        compose.runOnIdle { assertEquals(MangaFilterPresetId.EINK_CLEAN_CONTRAST.filter, edited.mangaFilter) }
        turnTo("输入黑场")
        compose.onRoot().captureRoboImage(screenshot("eink-clean-contrast-220dp"))
        turnTo("反色模式")
        turnTo("色彩滤镜叠加")
        compose.onNodeWithText("下一页").assertIsNotEnabled()
    }

    @Test
    fun bubbleMagnifierOverlayAppliesScopedRgbaAndTopDimOverlayWithoutColorLeak() {
        val crop = Bitmap.createBitmap(160, 120, Bitmap.Config.ARGB_8888).apply {
            eraseColor(AndroidColor.WHITE)
        }
        val bubble = BubbleCandidate(40f, 80f, 160f, 120f, 0.92f, BubbleKind.NORMAL_LIGHT)
        val scale = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 180f,
            cropHeight = 140f,
            contentScale = 0.5f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            density = 1f,
        )
        val sourceDp = android.graphics.RectF(40f, 80f, 180f, 200f)
        val placement = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = sourceDp,
            cardWidthDp = scale.cardWidthDp,
            cardHeightDp = scale.cardHeightDp,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
        )
        val popupState = BubblePopupState(
            sessionId = 1L,
            slotKey = BubblePageSlotKey("b1", 1, PageHalf.FULL, false, 0, 800, 1200),
            bubbles = listOf(bubble),
            currentIndex = 0,
            localOnly = false,
            triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
            activeZoom = 0f,
            sourceRectDp = sourceDp,
            scaleResult = scale,
            placementResult = placement,
            cropBitmap = crop,
        )
        val warmNightConfig = config.copy(
            customBrightness = true,
            customBrightnessValue = -35,
            colorFilterEnabled = true,
            colorFilterR = 245,
            colorFilterG = 220,
            colorFilterB = 170,
            colorFilterA = 90,
            colorFilterBlendMode = ColorFilterBlendMode.MULTIPLY,
        )

        try {
            setThemedContent(dark) {
                ReaderRgbaFilterCanvas(warmNightConfig)
                ReaderBubbleMagnifierOverlay(
                    state = popupState,
                    onDismiss = {},
                    onStepPrevious = {},
                    onStepNext = {},
                    onToggleZoom = {},
                    onBackdropTap = {},
                    rgbaOverlay = { ReaderRgbaFilterCanvas(warmNightConfig) },
                    onOpenPageMenu = {},
                )
                ReaderBrightnessDimOverlay(warmNightConfig)
            }
            compose.onNodeWithTag("bubble_magnifier_card").assertIsDisplayed()
            compose.onNodeWithTag("bubble_magnifier_image_box").assertIsDisplayed()
            compose.onNodeWithTag("bubble_magnifier_page_menu").assertIsDisplayed()
            compose.onAllNodesWithTag("reader_rgba_filter_canvas").assertCountEquals(2)
            compose.onAllNodesWithTag("reader_brightness_dim_overlay").assertCountEquals(1)
            compose.onRoot().captureRoboImage(screenshot("dark-bubble-magnifier-warm-dim"))
        } finally {
            crop.recycle()
        }
    }

    @Test
    fun bubbleSettingsSectionRevealsTriggerZoomAndOutlinesWhenEnabled() {
        var edited by mutableStateOf(config)
        setThemedContent(light) {
            ReaderSettingsSheet(
                config = edited,
                effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                controls = controls,
                selectedTab = 1,
                onTabChange = {},
                onDismiss = {},
                onBubbleConfigChange = { edited = edited.copy(bubbleConfig = it) },
            )
        }
        compose.onNodeWithText("智能气泡放大").performScrollTo().assertIsDisplayed().performClick()
        compose.runOnIdle {
            assertTrue(edited.bubbleConfig.enabled)
            assertEquals(BubbleDisplayStyle.NATURAL_STICKER, edited.bubbleConfig.displayStyle)
        }
        compose.onNodeWithText("气泡展示样式").performScrollTo().assertIsDisplayed()
        compose.onNodeWithText("经典浮窗卡片").performScrollTo().performClick()
        compose.runOnIdle { assertEquals(BubbleDisplayStyle.CLASSIC_CARD, edited.bubbleConfig.displayStyle) }
        compose.onNodeWithText("原位气泡贴纸").performScrollTo().performClick()
        compose.runOnIdle { assertEquals(BubbleDisplayStyle.NATURAL_STICKER, edited.bubbleConfig.displayStyle) }
        compose.onNodeWithText("气泡触发方式").performScrollTo().assertIsDisplayed()
        compose.onNodeWithText("长按气泡放大").performScrollTo().performClick()
        compose.runOnIdle { assertEquals(BubbleTriggerMode.LONG_PRESS_BUBBLE, edited.bubbleConfig.triggerMode) }
        compose.onNodeWithText("2.5x").performScrollTo().performClick()
        compose.runOnIdle { assertEquals(2.5f, edited.bubbleConfig.zoom, 0.01f) }
        compose.onNodeWithText("显示气泡轮廓提示").performScrollTo().performClick()
        compose.runOnIdle { assertTrue(edited.bubbleConfig.showOutlines) }
    }

    @Test
    fun naturalBubbleStickerOverlayRendersDualLayerOnColorAndZeroShadowOnEink() {
        val fg = Bitmap.createBitmap(160, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(AndroidColor.WHITE) }
        val shadow = Bitmap.createBitmap(160, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(0x55000000) }
        val bubble = BubbleCandidate(60f, 120f, 160f, 120f, 0.94f, BubbleKind.NORMAL_LIGHT)
        val sourceDp = android.graphics.RectF(60f, 120f, 220f, 240f)
        val scale = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 160f,
            cropHeight = 120f,
            contentScale = 1f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            density = 1f,
        )
        val placement = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = sourceDp,
            cardWidthDp = scale.cardWidthDp,
            cardHeightDp = scale.cardHeightDp,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
        )
        val stickerPlacement: InPlaceStickerPlacement = BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = sourceDp,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            density = 1f,
            einkMode = false,
        )
        val popupState = BubblePopupState(
            sessionId = 7L,
            slotKey = BubblePageSlotKey("b1", 1, PageHalf.FULL, false, 0, 800, 1200),
            bubbles = listOf(bubble),
            currentIndex = 0,
            localOnly = false,
            triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
            activeZoom = 0f,
            sourceRectDp = sourceDp,
            scaleResult = scale,
            placementResult = placement,
            cropBitmap = fg,
            displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            stickerPlacement = stickerPlacement,
            stickerForegroundBitmap = fg,
            stickerShadowBitmap = shadow,
        )

        var einkMode by mutableStateOf(false)
        var dismissed = 0
        var zoomToggled = 0
        try {
            compose.setContent {
                if (einkMode) {
                    ReaderTheme(einkMode = true) {
                        Box(Modifier.fillMaxSize().background(Color.White)) {
                            NaturalBubbleStickerOverlay(
                                state = popupState,
                                onDismiss = { dismissed++ },
                                onToggleZoom = { zoomToggled++ },
                                onBackdropTap = {},
                                einkMode = true,
                            )
                        }
                    }
                } else {
                    ReaderTheme(dark.colors, dark.isDark) {
                        Box(Modifier.fillMaxSize().background(pageColor)) {
                            NaturalBubbleStickerOverlay(
                                state = popupState,
                                onDismiss = { dismissed++ },
                                onToggleZoom = { zoomToggled++ },
                                onBackdropTap = {},
                                einkMode = false,
                            )
                        }
                    }
                }
            }

            // Color mode renders BOTH independent shadow layer & top foreground layer.
            compose.onNodeWithTag("natural_bubble_sticker_shadow").assertIsDisplayed()
            compose.onNodeWithTag("natural_bubble_sticker_foreground").assertIsDisplayed()
            compose.onNodeWithTag("natural_bubble_sticker_container").performTouchInput { doubleClick(center) }
            compose.runOnIdle { assertEquals(1, zoomToggled) }

            // E-ink mode renders foreground at 0ms with ZERO shadow layer.
            compose.runOnIdle { einkMode = true }
            compose.onNodeWithTag("natural_bubble_sticker_foreground").assertIsDisplayed()
            compose.onNodeWithTag("natural_bubble_sticker_shadow").assertDoesNotExist()
            compose.onNodeWithTag("natural_bubble_sticker_container").performTouchInput { click(center) }
            compose.mainClock.advanceTimeBy(400L)
            compose.runOnIdle { assertEquals(1, dismissed) }
        } finally {
            fg.recycle()
            shadow.recycle()
        }
    }

    @Test
    fun chapterTransitionsKeepContrastThroughInversion() {
        val context = RuntimeEnvironment.getApplication()
        val events = TransitionEvents()
        val transition = ReaderTransitionView(context, events)
        transition.bind(forward = true)
        val width = 393
        val height = 540
        transition.measure(
            View.MeasureSpec.makeMeasureSpec(width, View.MeasureSpec.EXACTLY),
            View.MeasureSpec.makeMeasureSpec(height, View.MeasureSpec.EXACTLY),
        )
        transition.layout(0, 0, width, height)

        for (mode in ReaderBackground.entries) {
            val background = if (mode == ReaderBackground.AUTO) 0xFF777777.toInt()
            else mode.fallbackColor(context.resources.configuration)
            for (inverted in listOf(false, true)) {
                events.transitionAppearance = ChapterTransitionAppearance(background, inverted)
                transition.updateAppearance()
                val image = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
                val canvas = Canvas(image)
                canvas.drawColor(background)
                // Match the viewport's filter while keeping the reader background outside its layer.
                val layer = canvas.saveLayer(0f, 0f, width.toFloat(), height.toFloat(), Paint().apply {
                    colorFilter = readerColorFilter(grayscale = false, inverted = inverted)
                })
                transition.draw(canvas)
                canvas.restoreToCount(layer)
                val name = "transition-${mode.name.lowercase()}-${if (inverted) "inverted" else "normal"}"
                image.captureRoboImage(screenshot(name))
                for (index in 0 until transition.childCount) {
                    val label = transition.getChildAt(index)
                    val bounds = AndroidRect(label.left, label.top, label.right, label.bottom)
                    assertReadable(image, bounds, background, "$name label $index")
                    if (label is Button) {
                        val fill = image.getPixel(label.left + 8, bounds.centerY())
                        bounds.inset(12, 8)
                        assertReadable(image, bounds, fill, "$name action text")
                    }
                }
            }
        }
    }

    private fun setThemedContent(theme: Theme, content: @Composable BoxScope.() -> Unit) {
        compose.setContent {
            ReaderTheme(theme.colors, theme.isDark) {
                Box(Modifier.fillMaxSize().background(pageColor), content = content)
            }
        }
    }

    private fun SemanticsNodeInteraction.assertFullyDisplayed(): SemanticsNodeInteraction {
        assertIsDisplayed()
        assertEquals(getUnclippedBoundsInRoot(), getBoundsInRoot())
        return this
    }

    private fun captureSheet(theme: Theme, name: String, labels: List<String>, selectedChip: String? = null) {
        for (label in labels) compose.onAllNodesWithText(label)[0].assertIsDisplayed()
        compose.waitForIdle()
        val views = WindowInspector.getGlobalWindowViews()
        assertTrue("expected sheet dialog window view", views.size >= 2)
        val appearance = views.last().windowInsetsController?.systemBarsAppearance ?: 0
        val lightMask =
            WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS or
                WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
        assertEquals("sheet system bar appearance", if (theme.isDark) 0 else lightMask, appearance and lightMask)

        val file = screenshot("${theme.name}-$name")
        captureScreenRoboImage(file)
        val image = requireNotNull(BitmapFactory.decodeFile(file.absolutePath))
        for (label in labels) assertSheetReadable(image, label, theme.colors.surfaceContainerHigh)
        if (selectedChip != null) assertSheetReadable(image, selectedChip, theme.colors.secondaryContainer)
        image.recycle()
    }

    private fun assertSheetReadable(screen: Bitmap, text: String, background: Color) {
        val bounds = compose.onAllNodesWithText(text)[0].fetchSemanticsNode().boundsInWindow
        assertReadable(
            screen,
            AndroidRect(
                floor(bounds.left).toInt(), floor(bounds.top).toInt(),
                ceil(bounds.right).toInt(), ceil(bounds.bottom).toInt(),
            ),
            background.toArgb(),
            "弹窗文字 $text",
        )
    }

    private fun assertReadable(
        image: Bitmap, node: SemanticsNodeInteraction, background: Int, label: String, minimumContrast: Double = 4.5,
    ) {
        val bounds = node.fetchSemanticsNode().boundsInRoot
        assertReadable(
            image,
            AndroidRect(
                floor(bounds.left).toInt(), floor(bounds.top).toInt(),
                ceil(bounds.right).toInt(), ceil(bounds.bottom).toInt(),
            ),
            background,
            label,
            minimumContrast,
        )
    }

    private fun assertReadable(
        image: Bitmap, bounds: AndroidRect, background: Int, label: String, minimumContrast: Double = 4.5,
    ) {
        assertTrue("$label bounds $bounds outside screenshot", bounds.intersect(0, 0, image.width, image.height))
        var readablePixels = 0
        for (y in bounds.top until bounds.bottom) {
            for (x in bounds.left until bounds.right) {
                if (ColorUtils.calculateContrast(image.getPixel(x, y), background) >= minimumContrast) readablePixels++
            }
        }
        assertTrue("$label has only $readablePixels pixels with $minimumContrast:1 contrast", readablePixels >= 4)
    }

    private fun screenshot(name: String) = File(screenshotDirectory, "$name.png")

    private class TransitionEvents : ViewerEvents {
        override var transitionAppearance = ChapterTransitionAppearance(AndroidColor.BLACK, false)
        override fun transitionInfo(forward: Boolean) =
            ChapterTransitionInfo(bookTitle, "光死去的夏天 Vol.02.zip", forward)

        override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
        override fun tap(x: Float, y: Float) = Unit
        override fun longPress(target: LongPressPageTarget) = Unit
        override fun toggleControls() = Unit
        override fun pageError(error: Throwable) = Unit
        override fun transition(forward: Boolean) = Unit
        override fun pageBackgroundDetected(color: Int) = Unit
    }

    private data class Theme(val name: String, val colors: ColorScheme, val isDark: Boolean)

    private companion object {
        const val seriesTitle = "光死去的夏天"
        const val bookTitle = "光死去的夏天 Vol.01.zip"
        val pageColor = Color(0xFF42678A)
        val dark = Theme("dark", ReaderMihonDarkColors, isDark = true)
        val light = Theme("light", ReaderMihonLightColors, isDark = false)
        val config = ReaderConfigSnapshot()
        val controls = ReaderSettingControls(true, {}, { false }, false, {}, {}, { _, _, _ -> }, { _, _ -> })
        val screenshotDirectory = File(
            System.getProperty("mangaalpha.roborazzi.outputDir") ?: "build/outputs/roborazzi",
        ).apply { mkdirs() }
    }
}
