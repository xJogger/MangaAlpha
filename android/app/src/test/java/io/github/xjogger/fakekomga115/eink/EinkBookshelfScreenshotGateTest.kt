package io.github.xjogger.fakekomga115.eink

import android.content.ComponentName
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color as AndroidColor
import android.graphics.Paint
import android.graphics.Rect as AndroidRect
import android.os.Looper
import android.view.Gravity
import android.view.View
import android.view.WindowManager
import android.view.inspector.WindowInspector
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.geometry.Rect as ComposeRect
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performImeAction
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.assertIsFocused
import androidx.compose.ui.test.isEditable
import com.github.takahirom.roborazzi.ExperimentalRoborazziApi
import com.github.takahirom.roborazzi.captureRoboImage
import com.github.takahirom.roborazzi.captureScreenRoboImage
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.ui.EinkButton
import io.github.xjogger.fakekomga115.reader.ui.EinkModalSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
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
import org.robolectric.annotation.GraphicsMode
import org.robolectric.shadows.ShadowDialog
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlin.math.ceil
import kotlin.math.floor

@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
@OptIn(ExperimentalRoborazziApi::class)
class EinkBookshelfScreenshotGateTest {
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

    private lateinit var tempCoverDir: File
    private val origin = ServerOrigin.parse("https://manga.example.com")

    @Before
    fun setUp() {
        tempCoverDir = File(
            System.getProperty("java.io.tmpdir"),
            "eink-screenshot-covers-${UUID.randomUUID()}",
        ).apply { mkdirs() }
        TofuCertStore.resetMemoryForTest()
        TofuCertStore.init(RuntimeEnvironment.getApplication())
        TofuCertStore.clearAll()
    }

    @After
    fun tearDown() {
        TofuCertStore.clearAll()
        AppStrings.resetForTest()
        tempCoverDir.deleteRecursively()
        Snapshot.sendApplyNotifications()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
    }

    // -------------------------------------------------------------------------
    // 1. Setup, Login & TOFU Certificate Dialog (600x800 & 1404x1872)
    // -------------------------------------------------------------------------

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun setupLoginAndTofuDialog6Inch600x800PureMonochromeAndZeroDimScrim() {
        verifySetupAndLoginScreens(tag = "600x800", expectedW = 600, expectedH = 800)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun setupLoginAndTofuDialog10Inch1404x1872PureMonochromeAndZeroDimScrim() {
        verifySetupAndLoginScreens(tag = "1404x1872", expectedW = 1404, expectedH = 1872)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun tofuCertDialog6Inch600x800ClearsDimBehindAndKeepsPureWhiteBackdrop() {
        verifyTofuDialogPurity(tag = "600x800", expectedW = 600, expectedH = 800)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun tofuCertDialog10Inch1404x1872ClearsDimBehindAndKeepsPureWhiteBackdrop() {
        verifyTofuDialogPurity(tag = "1404x1872", expectedW = 1404, expectedH = 1872)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH_SHORT_IME)
    fun loginAndTofuDialogKeepActionButtonsReachableUnderShortViewportAndLargeFontAndImeNextMovesFocus() {
        var loginSubmitted = false
        var tofuTrusted = false
        val showTofu = androidx.compose.runtime.mutableStateOf(false)
        val longDn = (1..12).joinToString(", ") { idx -> "OU=VeryLongOrganizationalUnitSegment$idx" }
        val longTofuError = TofuCertificateUntrustedException(
            originUrl = "https://very-long-subdomain-manga-library.internal.example.com:25600",
            sha256Hex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
            subjectDn = "CN=manga.example.com, $longDn",
            issuerDn = "CN=Private Root Authority, $longDn",
            notBeforeMs = 1735689600000L,
            notAfterMs = 1798761600000L,
            fingerprintChanged = true,
        )

        compose.setContent {
            EinkMonoTheme(textScale = EinkTextScale.LARGE) {
                EinkLoginScreen(
                    originUrl = "https://very-long-subdomain-manga-library.internal.example.com:25600",
                    reason = "登录会话已失效，请重新登录（重新登录后自动恢复原页面并继续同步进度）",
                    busy = false,
                    errorMessage = "测试错误提示：请确认账号与密码输入正确后再试。",
                    pendingTofuError = if (showTofu.value) longTofuError else null,
                    onLogin = { _, _ -> loginSubmitted = true },
                    onSwitchServer = {},
                    onTrustTofu = { tofuTrusted = true },
                    onDismissTofu = { showTofu.value = false },
                )
            }
        }
        compose.waitForIdle()

        // ImeAction.Next on username field must move focus down to the password field (not swallowed by {}).
        val editableFields = compose.onAllNodes(isEditable(), useUnmergedTree = true)
        editableFields.assertCountEquals(2)
        editableFields[0].performClick()
        compose.waitForIdle()
        editableFields[0].assertIsFocused()
        editableFields[0].performImeAction()
        compose.waitForIdle()
        editableFields[1].assertIsFocused()

        // Short 600x420 viewport + 1.30x font scale: login button must be reachable via scroll and clickable.
        compose.onNodeWithText("登录").performScrollTo().assertIsDisplayed().performClick()
        compose.waitForIdle()
        assertTrue("Login button must remain reachable and clickable in short viewport", loginSubmitted)

        // Open TOFU cert dialog with long DN at 1.30x font scale on 600x420 viewport:
        // action bar buttons ("取消" & "信任此服务器证书") must stay pinned and unclipped at the bottom!
        compose.runOnIdle { showTofu.value = true }
        compose.waitForIdle()
        compose.onNodeWithText("取消").assertFullyDisplayed()
        compose.onNodeWithText("信任此服务器证书").assertFullyDisplayed().performClick()
        compose.waitForIdle()
        assertTrue("TOFU trust button must stay visible and clickable with long DN + 1.30x font", tofuTrusted)
    }

    // -------------------------------------------------------------------------
    // 2. 5-Tab Main Bookshelf Grid (Home + Libraries 4 Sorts + Merge + Jump Dialog)
    // -------------------------------------------------------------------------

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun shelfGridHomeAndLibraries6Inch600x800ZeroOverflowAndPureMonochrome() {
        verifyShelfHomeScreen(tag = "600x800", expectedW = 600, expectedH = 800)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun shelfGridLibrariesFourSortsAndMerge6Inch600x800PureMonochrome() {
        verifyShelfLibrariesScreen(tag = "600x800", expectedW = 600, expectedH = 800)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun shelfGridHome10Inch1404x1872ZeroOverflowAndPureMonochrome() {
        verifyShelfHomeScreen(tag = "1404x1872", expectedW = 1404, expectedH = 1872)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun shelfGridLibrariesFourSortsAndMerge10Inch1404x1872PureMonochrome() {
        verifyShelfLibrariesScreen(tag = "1404x1872", expectedW = 1404, expectedH = 1872)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun jumpPageDialog6Inch600x800ClearsDimBehindAndKeepsPureMonochrome() {
        val coverLoader = createMonochromeCoverLoader(loadedCounter = AtomicInteger(0))
        compose.setContent {
            EinkMonoTheme {
                EinkShelfGridScreen(
                    route = EinkRoute.Home(view = EinkHomeView.RECENT, page = 1),
                    origin = origin,
                    coverLoader = coverLoader,
                    userId = "u-1",
                    coverVersion = "1",
                    prefs = EinkShelfPrefs(),
                    libraries = sampleLibraries(),
                    headerTitle = "首页",
                    tiles = emptyList(),
                    totalElements = 45L,
                    totalPages = 5,
                    loading = false,
                    errorMessage = null,
                    showSearchDialog = false,
                    showJumpDialog = true,
                    showLibraryPicker = false,
                    onPageSizeMeasured = {},
                    onSelectHomeView = {},
                    onSelectLibrary = {},
                    onSelectSort = {},
                    onToggleMerge = {},
                    onOpenSearchDialog = {},
                    onDismissSearchDialog = {},
                    onApplySearch = {},
                    onOpenJumpDialog = {},
                    onDismissJumpDialog = {},
                    onJumpPage = {},
                    onOpenLibraryPicker = {},
                    onDismissLibraryPicker = {},
                    onPreviousPage = {},
                    onNextPage = {},
                    onRetry = {},
                    onBackSubPage = {},
                    onOpenSettings = {},
                    onSelectTab = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("跳转到指定页").assertIsDisplayed()
        compose.onNodeWithText("共 45 项，共 5 页").assertIsDisplayed()

        assertLatestDialogZeroDim()
        val file = screenshot("eink-jump-dialog-600x800")
        captureScreenRoboImage(file)
        assertScreenScreenshotPurity(
            file = file,
            expectedW = 600,
            expectedH = 800,
            expectedPureWhiteSamplePoints = listOf(
                4 to 100,
                595 to 100,
                4 to 400,
                595 to 400,
            ),
        )
    }

    // -------------------------------------------------------------------------
    // 3. Series Detail with Multi-Version Switcher (600x800 & 1404x1872)
    // -------------------------------------------------------------------------

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun seriesDetailMultiVersion6Inch600x800PureMonochrome() {
        verifySeriesDetailScreen(tag = "600x800", expectedW = 600, expectedH = 800)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun seriesDetailMultiVersion10Inch1404x1872PureMonochrome() {
        verifySeriesDetailScreen(tag = "1404x1872", expectedW = 1404, expectedH = 1872)
    }

    // -------------------------------------------------------------------------
    // 4. Complete Settings Screen (All 5 Pages Reachable, Zero Scroll, Pure B&W)
    // -------------------------------------------------------------------------

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun settingsAllFourPages6Inch600x800ReachableZeroScrollAndPureMonochrome() {
        verifySettingsAllFivePages(tag = "600x800", expectedW = 600, expectedH = 800, captureAllPages = true)
    }

    @Test
    @Config(qualifiers = QUALIFIER_10_3_INCH)
    fun settingsAllFourPages10Inch1404x1872ReachableZeroScrollAndPureMonochrome() {
        verifySettingsAllFivePages(tag = "1404x1872", expectedW = 1404, expectedH = 1872, captureAllPages = false)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH_300PPI)
    fun settingsDisplay130xScaleCompact6Inch300PpiAutoPaginatesWithoutClippingAndKeepsBottomActionsVisible() {
        var switchedToStandard = false
        var openedPhoneSettings = false
        compose.setContent {
            EinkMonoTheme(textScale = EinkTextScale.EXTRA_LARGE) {
                EinkSettingsScreen(
                    originUrl = "https://manga.example.com",
                    username = "eink_reader",
                    prefs = EinkShelfPrefs(
                        gridDensity = EinkGridDensity.STANDARD,
                        textScale = EinkTextScale.EXTRA_LARGE,
                        volumeKeysPageTurn = true,
                        invertVolumeKeys = false,
                        autoFullRefreshEveryPages = 5,
                    ),
                    onSwitchToStandardMode = { switchedToStandard = true },
                    onOpenPhoneSettings = { openedPhoneSettings = true },
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("显示").performClick()
        compose.waitForIdle()

        assertNoScrollableNodes()
        compose.onNodeWithText("显示与操控").assertFullyDisplayed()
        compose.onNodeWithText("黑夜模式（纯黑底白字）").assertFullyDisplayed()
        compose.onNodeWithText("下子页").assertFullyDisplayed()

        val expectedInOrder = buildList {
            add("黑夜模式（纯黑底白字）")
            add("高对比纯黑白（适合极速快刷）")
            add("书架网格密度")
            add("界面字号缩放")
            add("书架自动全刷间隔")
            add("清理本地封面缓存")
            add("底栏显示模式")
            add("物理音量键翻书架页")
            add("反转音量键翻页方向")
            if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                add("返回标准彩色模式")
                add("打开手机端设置")
            }
        }
        val observed = linkedSetOf<String>()
        var subPagesVisited = 0
        while (subPagesVisited < 6) {
            subPagesVisited++
            assertNoScrollableNodes()
            for (label in expectedInOrder) {
                if (compose.onAllNodesWithText(label).fetchSemanticsNodes().isNotEmpty()) {
                    compose.onNodeWithText(label).assertFullyDisplayed()
                    observed.add(label)
                }
            }
            val nextNodes = compose.onAllNodesWithText("下子页").fetchSemanticsNodes()
            if (nextNodes.isEmpty()) break
            val isDisabled = nextNodes.single().config.getOrNull(SemanticsProperties.Disabled) != null
            if (isDisabled) break
            compose.onNodeWithText("下子页").assertFullyDisplayed().performClick()
            compose.waitForIdle()
        }

        assertTrue("1.30x compact 6-inch 300 PPI viewport must engage auto sub-pagination", subPagesVisited >= 2)
        assertEquals(
            "Every Display item must appear unclipped in strict D3 order across sub-pages",
            expectedInOrder,
            observed.toList(),
        )
        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
            compose.onNodeWithText("打开手机端设置").assertFullyDisplayed().performClick()
            compose.onNodeWithText("返回标准彩色模式").assertFullyDisplayed().performClick()
            compose.waitForIdle()
            assertTrue("Standard-edition phone settings escape button must remain clickable at 1.30x", openedPhoneSettings)
            assertTrue("Standard-edition color-mode escape button must remain clickable at 1.30x", switchedToStandard)
        }
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun settingsDisplay130xScale6Inch600x800ZeroScrollPureMonochromeAndAllItemsReachable() {
        compose.setContent {
            EinkMonoTheme(textScale = EinkTextScale.EXTRA_LARGE) {
                EinkSettingsScreen(
                    originUrl = "https://manga.example.com",
                    username = "eink_reader",
                    prefs = EinkShelfPrefs(
                        gridDensity = EinkGridDensity.STANDARD,
                        textScale = EinkTextScale.EXTRA_LARGE,
                        volumeKeysPageTurn = true,
                        invertVolumeKeys = false,
                        autoFullRefreshEveryPages = 5,
                    ),
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("显示").performClick()
        compose.waitForIdle()

        val expectedLabels = buildList {
            add("黑夜模式（纯黑底白字）")
            add("高对比纯黑白（适合极速快刷）")
            add("书架网格密度")
            add("界面字号缩放")
            add("书架自动全刷间隔")
            add("清理本地封面缓存")
            add("底栏显示模式")
            add("物理音量键翻书架页")
            add("反转音量键翻页方向")
            if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                add("返回标准彩色模式")
                add("打开手机端设置")
            }
        }
        val seen = linkedSetOf<String>()
        var pageIdx = 0
        while (pageIdx < 6) {
            pageIdx++
            assertNoScrollableNodes()
            for (label in expectedLabels) {
                if (compose.onAllNodesWithText(label).fetchSemanticsNodes().isNotEmpty()) {
                    compose.onNodeWithText(label).assertFullyDisplayed()
                    seen.add(label)
                }
            }
            if (pageIdx == 1) {
                val file = screenshot("eink-settings-display-130x-600x800")
                compose.onRoot().captureRoboImage(file)
                assertRootScreenshotPurity(file, expectedW = 600, expectedH = 800)
            }
            val nextNodes = compose.onAllNodesWithText("下子页").fetchSemanticsNodes()
            if (nextNodes.isEmpty()) break
            val isDisabled = nextNodes.single().config.getOrNull(SemanticsProperties.Disabled) != null
            if (isDisabled) break
            compose.onNodeWithText("下子页").assertFullyDisplayed().performClick()
            compose.waitForIdle()
        }
        assertEquals(expectedLabels, seen.toList())
    }

    // -------------------------------------------------------------------------
    // 4b. Dual-Mode (16-Level Grayscale Default + High-Contrast Pure B&W) Dark/Day & 6-Tab Gates
    // -------------------------------------------------------------------------

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun darkModeShelfSettingsAndReaderModalSheet6Inch600x800ArePureBlackAndWhiteWithZeroAlpha() {
        val loadedCovers = AtomicInteger(0)
        val coverLoader = createMonochromeCoverLoader(loadedCovers, missingItemId = "s-6")
        var measuredPageSize = 0
        val remountPass = mutableIntStateOf(0)
        val tiles = sampleHomeTiles()
        val darkPrefs = EinkShelfPrefs(
            gridDensity = EinkGridDensity.STANDARD,
            textScale = EinkTextScale.NORMAL,
            darkMode = true,
            highContrastMono = false,
        )
        compose.setContent {
            key(remountPass.intValue) {
                EinkMonoTheme(darkMode = true, highContrastMono = false) {
                    EinkShelfGridScreen(
                        route = EinkRoute.Home(view = EinkHomeView.RECENT, page = 0),
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = "u-1",
                        coverVersion = "1",
                        prefs = darkPrefs,
                        libraries = sampleLibraries(),
                        headerTitle = "首页",
                        tiles = tiles,
                        totalElements = 24L,
                        totalPages = 3,
                        loading = false,
                        errorMessage = null,
                        showSearchDialog = false,
                        showJumpDialog = false,
                        showLibraryPicker = false,
                        onPageSizeMeasured = { measuredPageSize = it },
                        onSelectHomeView = {},
                        onSelectLibrary = {},
                        onSelectSort = {},
                        onToggleMerge = {},
                        onOpenSearchDialog = {},
                        onDismissSearchDialog = {},
                        onApplySearch = {},
                        onOpenJumpDialog = {},
                        onDismissJumpDialog = {},
                        onJumpPage = {},
                        onOpenLibraryPicker = {},
                        onDismissLibraryPicker = {},
                        onPreviousPage = {},
                        onNextPage = {},
                        onRetry = {},
                        onBackSubPage = {},
                        onOpenSettings = {},
                        onSelectTab = {},
                        onToggleDarkMode = {},
                    )
                }
            }
        }
        waitForCoversRendered(
            coverLoader = coverLoader,
            expectedCachedCovers = 5,
            isReady = { measuredPageSize > 0 && loadedCovers.get() >= 5 },
            absentFallbackTexts = listOf("钢之", "葬送", "迷宫", "光死", "虫师"),
            triggerRemount = { remountPass.intValue++ },
        )
        assertNoScrollableNodes()
        compose.onNodeWithText("日间").assertFullyDisplayed()
        compose.onNodeWithText("搜索").assertFullyDisplayed()
        compose.onAllNodesWithText("设置").assertCountEquals(1)
        compose.onNodeWithText("设置").assertFullyDisplayed()

        val darkShelfFile = screenshot("eink-shelf-home-dark-600x800")
        compose.onRoot().captureRoboImage(darkShelfFile)
        val coverExclusionRects = computeTileCoverExclusionRects(tiles.map { it.title })
        assertRootScreenshotPurity(
            file = darkShelfFile,
            expectedW = 600,
            expectedH = 800,
            extraExcludedRects = coverExclusionRects,
            strictBinary = false,
            requireGrayscaleLevels = true,
        )
        assertBottomNavActiveIndicatorBar(
            file = darkShelfFile,
            activeTabLabel = "首页",
            inactiveTabLabel = "书库",
            darkMode = true,
        )
        val bmp = decodeRawPng(darkShelfFile)
        try {
            assertEquals("Dark mode canvas must be pure black", PURE_BLACK, bmp.getPixel(2, 2))
        } finally {
            bmp.recycle()
        }
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun highContrastMonoDayAndNightShelf6Inch600x800AreStrictlyBinaryBlackAndWhite() {
        val loadedCovers = AtomicInteger(0)
        val coverLoader = createMonochromeCoverLoader(loadedCovers, missingItemId = "s-6")
        var measuredPageSize = 0
        val remountPass = mutableIntStateOf(0)
        val darkState = androidx.compose.runtime.mutableStateOf(false)
        val tiles = sampleHomeTiles()
        compose.setContent {
            key(remountPass.intValue, darkState.value) {
                EinkMonoTheme(darkMode = darkState.value, highContrastMono = true) {
                    EinkShelfGridScreen(
                        route = EinkRoute.Home(view = EinkHomeView.RECENT, page = 0),
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = "u-1",
                        coverVersion = "1",
                        prefs = EinkShelfPrefs(darkMode = darkState.value, highContrastMono = true),
                        libraries = sampleLibraries(),
                        headerTitle = "首页",
                        tiles = tiles,
                        totalElements = 24L,
                        totalPages = 3,
                        loading = false,
                        errorMessage = null,
                        showSearchDialog = false,
                        showJumpDialog = false,
                        showLibraryPicker = false,
                        onPageSizeMeasured = { measuredPageSize = it },
                        onSelectHomeView = {},
                        onSelectLibrary = {},
                        onSelectSort = {},
                        onToggleMerge = {},
                        onOpenSearchDialog = {},
                        onDismissSearchDialog = {},
                        onApplySearch = {},
                        onOpenJumpDialog = {},
                        onDismissJumpDialog = {},
                        onJumpPage = {},
                        onOpenLibraryPicker = {},
                        onDismissLibraryPicker = {},
                        onPreviousPage = {},
                        onNextPage = {},
                        onRetry = {},
                        onBackSubPage = {},
                        onOpenSettings = {},
                        onSelectTab = {},
                        onToggleDarkMode = {},
                    )
                }
            }
        }
        waitForCoversRendered(
            coverLoader = coverLoader,
            expectedCachedCovers = 5,
            isReady = { measuredPageSize > 0 && loadedCovers.get() >= 5 },
            absentFallbackTexts = listOf("钢之", "葬送", "迷宫", "光死", "虫师"),
            triggerRemount = { remountPass.intValue++ },
        )
        val dayMonoFile = screenshot("eink-shelf-home-mono-day-600x800")
        compose.onRoot().captureRoboImage(dayMonoFile)
        val coverExclusionRects = computeTileCoverExclusionRects(tiles.map { it.title })
        val iconBoxes = computeVectorIconExclusionRects(600, 800)
        assertRootScreenshotPurity(
            file = dayMonoFile,
            expectedW = 600,
            expectedH = 800,
            extraExcludedRects = coverExclusionRects + iconBoxes,
            strictBinary = true,
        )
        assertBottomNavActiveIndicatorBar(dayMonoFile, "首页", "书库", darkMode = false)

        compose.runOnIdle { darkState.value = true }
        compose.waitForIdle()
        val nightMonoFile = screenshot("eink-shelf-home-mono-night-600x800")
        compose.onRoot().captureRoboImage(nightMonoFile)
        val nightCoverRects = computeTileCoverExclusionRects(tiles.map { it.title })
        val nightIconBoxes = computeVectorIconExclusionRects(600, 800)
        assertRootScreenshotPurity(
            file = nightMonoFile,
            expectedW = 600,
            expectedH = 800,
            extraExcludedRects = nightCoverRects + nightIconBoxes,
            strictBinary = true,
        )
        assertBottomNavActiveIndicatorBar(nightMonoFile, "首页", "书库", darkMode = true)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun sixTabBottomNav6Inch600x800At130xChineseAndEnglishZeroTruncationAndNoFrontlight() {
        val app = RuntimeEnvironment.getApplication()
        val coverLoader = createMonochromeCoverLoader(AtomicInteger(0))
        compose.setContent {
            EinkMonoTheme(textScale = EinkTextScale.EXTRA_LARGE) {
                EinkShelfGridScreen(
                    route = EinkRoute.Home(view = EinkHomeView.RECENT, page = 0),
                    origin = origin,
                    coverLoader = coverLoader,
                    userId = "u-1",
                    coverVersion = "1",
                    prefs = EinkShelfPrefs(textScale = EinkTextScale.EXTRA_LARGE),
                    libraries = sampleLibraries(),
                    headerTitle = "首页",
                    tiles = emptyList(),
                    totalElements = 24L,
                    totalPages = 3,
                    loading = false,
                    errorMessage = null,
                    showSearchDialog = false,
                    showJumpDialog = false,
                    showLibraryPicker = false,
                    onPageSizeMeasured = {},
                    onSelectHomeView = {},
                    onSelectLibrary = {},
                    onSelectSort = {},
                    onToggleMerge = {},
                    onOpenSearchDialog = {},
                    onDismissSearchDialog = {},
                    onApplySearch = {},
                    onOpenJumpDialog = {},
                    onDismissJumpDialog = {},
                    onJumpPage = {},
                    onOpenLibraryPicker = {},
                    onDismissLibraryPicker = {},
                    onPreviousPage = {},
                    onNextPage = {},
                    onRetry = {},
                    onBackSubPage = {},
                    onOpenSettings = {},
                    onSelectTab = {},
                    onToggleDarkMode = {},
                    onOpenOfflineShelf = {},
                )
            }
        }
        compose.waitForIdle()
        for (tab in EinkMainTab.entries) {
            compose.onNodeWithText(tab.label).assertFullyDisplayed()
        }
        for (forbidden in listOf("前光", "亮度", "冷暖光")) {
            compose.onAllNodesWithText(forbidden, substring = true).assertCountEquals(0)
        }

        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()
        for (enLabel in listOf("Home", "Library", "Saved", "Lists", "History", "Settings")) {
            compose.onNodeWithText(enLabel).assertFullyDisplayed()
        }
        for (forbidden in listOf("Frontlight", "Brightness", "Warmth")) {
            compose.onAllNodesWithText(forbidden, substring = true).assertCountEquals(0)
        }
        val enShot = screenshot("eink-shelf-6tab-130x-en-600x800")
        compose.onRoot().captureRoboImage(enShot)
        assertRootScreenshotPurity(enShot, expectedW = 600, expectedH = 800, strictBinary = false, requireGrayscaleLevels = true)
    }

    @Test
    @Config(qualifiers = QUALIFIER_6_INCH)
    fun readerEinkDarkModalSheet6Inch600x800ZeroAlphaScrimAndPureBlackAndWhite() {
        compose.setContent {
            ReaderTheme(einkMode = true, einkDarkMode = true, einkHighContrastMono = true) {
                // Pure white page backdrop proves that the translucent scrim passed below is
                // stripped to Color.Transparent (0% alpha, zero grey darkening over the page).
                Box(
                    modifier = androidx.compose.ui.Modifier
                        .fillMaxSize()
                        .background(androidx.compose.ui.graphics.Color.White),
                ) {
                    EinkModalSheet(
                        onDismiss = {},
                        title = "阅读设置",
                        scrim = androidx.compose.ui.graphics.Color.Black.copy(alpha = 0.48f),
                        blocks = listOf(
                            { EinkButton("锐利黑白", selected = true) {} },
                            { EinkButton("平衡", selected = false) {} },
                        ),
                    )
                }
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("阅读设置").assertFullyDisplayed()
        compose.onNodeWithText("锐利黑白").assertFullyDisplayed()
        compose.onNodeWithText("平衡").assertFullyDisplayed()

        val sheetFile = screenshot("eink-reader-modal-dark-600x800")
        compose.onRoot().captureRoboImage(sheetFile)
        assertRootScreenshotPurity(sheetFile, expectedW = 600, expectedH = 800, strictBinary = true)
        val bmp = decodeRawPng(sheetFile)
        try {
            assertEquals(
                "Area above dark EinkModalSheet must stay pure white (zero alpha scrim)",
                PURE_WHITE,
                bmp.getPixel(10, 10),
            )
            val sheetBounds = compose.onNodeWithText("阅读设置").fetchSemanticsNode().boundsInRoot
            assertEquals(
                "Dark EinkModalSheet surface must be pure black",
                PURE_BLACK,
                bmp.getPixel(2, sheetBounds.center.y.toInt()),
            )
        } finally {
            bmp.recycle()
        }
    }

    // -------------------------------------------------------------------------
    // 5. Raw 5-Density Launcher PNG Icons Strict Binary Verification
    // -------------------------------------------------------------------------

    @Test
    fun allFiveEinkLauncherPngIconsAreStrictlyBinaryBlackOrWhite() {
        val resDir = locateEinkResDir()
        val expectedSizes = linkedMapOf(
            "mdpi" to 48,
            "hdpi" to 72,
            "xhdpi" to 96,
            "xxhdpi" to 144,
            "xxxhdpi" to 192,
        )
        for ((bucket, expectedSide) in expectedSizes) {
            val iconFile = File(resDir, "mipmap-$bucket/ic_launcher.png")
            assertTrue("Missing launcher icon: ${iconFile.path}", iconFile.isFile)
            val opts = BitmapFactory.Options().apply {
                inScaled = false
                inPreferredConfig = Bitmap.Config.ARGB_8888
            }
            val bitmap = BitmapFactory.decodeFile(iconFile.absolutePath, opts)
            assertNotNull("Failed to decode ${iconFile.path}", bitmap)
            try {
                assertEquals("$bucket width", expectedSide, bitmap!!.width)
                assertEquals("$bucket height", expectedSide, bitmap.height)
                var blackCount = 0
                var whiteCount = 0
                var nonBinaryCount = 0
                var firstViolation = ""
                for (y in 0 until bitmap.height) {
                    for (x in 0 until bitmap.width) {
                        val px = bitmap.getPixel(x, y)
                        val alpha = AndroidColor.alpha(px)
                        if (alpha == 0) continue
                        val isStrictBlack = alpha == 0xFF && px == PURE_BLACK
                        val isStrictWhite = alpha == 0xFF && px == PURE_WHITE
                        if (isStrictBlack) {
                            blackCount++
                        } else if (isStrictWhite) {
                            whiteCount++
                        } else {
                            nonBinaryCount++
                            if (firstViolation.isEmpty()) {
                                firstViolation = String.format(
                                    "%s pixel (%d,%d)=0x%08X",
                                    bucket,
                                    x,
                                    y,
                                    px,
                                )
                            }
                        }
                    }
                }
                assertEquals(
                    "mipmap-$bucket/ic_launcher.png must have 100% strictly #000000 or #FFFFFF non-transparent pixels ($firstViolation)",
                    0,
                    nonBinaryCount,
                )
                assertTrue("mipmap-$bucket/ic_launcher.png must contain black pixels", blackCount > 0)
                assertTrue("mipmap-$bucket/ic_launcher.png must contain white pixels", whiteCount > 0)
            } finally {
                bitmap?.recycle()
            }
        }
    }

    // -------------------------------------------------------------------------
    // Shared Screen Verifiers
    // -------------------------------------------------------------------------

    private fun verifySetupAndLoginScreens(tag: String, expectedW: Int, expectedH: Int) {
        var showLogin = false
        val loginState = androidx.compose.runtime.mutableStateOf(false)
        compose.setContent {
            EinkMonoTheme {
                if (!loginState.value) {
                    EinkServerSetupScreen(
                        initialUrl = "https://manga.example.com",
                        busy = false,
                        errorMessage = null,
                        unclaimedHintUrl = null,
                        pendingTofuError = null,
                        canCancel = true,
                        onConnect = {},
                        onTrustTofu = {},
                        onDismissTofu = {},
                        onCancel = {},
                    )
                } else {
                    EinkLoginScreen(
                        originUrl = "https://manga.example.com",
                        reason = "登录会话已失效，请重新登录（重新登录后自动恢复原页面）",
                        busy = false,
                        errorMessage = null,
                        pendingTofuError = null,
                        onLogin = { _, _ -> },
                        onSwitchServer = {},
                        onTrustTofu = {},
                        onDismissTofu = {},
                    )
                }
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("MangaAlpha 墨水屏").assertFullyDisplayed()
        compose.onNodeWithText("配置远端书库服务器").assertFullyDisplayed()
        compose.onNodeWithText("连接检测").assertFullyDisplayed()
        val setupFile = screenshot("eink-setup-$tag")
        compose.onRoot().captureRoboImage(setupFile)
        assertRootScreenshotPurity(setupFile, expectedW, expectedH)

        compose.runOnIdle {
            showLogin = true
            loginState.value = showLogin
        }
        compose.waitForIdle()
        compose.onNodeWithText("登录书库").assertFullyDisplayed()
        compose.onNodeWithText("换服务器").assertFullyDisplayed()
        compose.onNodeWithText("登录").assertFullyDisplayed()
        val loginFile = screenshot("eink-login-$tag")
        compose.onRoot().captureRoboImage(loginFile)
        assertRootScreenshotPurity(loginFile, expectedW, expectedH)
    }

    private fun verifyTofuDialogPurity(tag: String, expectedW: Int, expectedH: Int) {
        val tofuError = TofuCertificateUntrustedException(
            originUrl = "https://manga.example.com:8443",
            sha256Hex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
            subjectDn = "CN=manga.example.com",
            issuerDn = "CN=MangaAlpha Self-Signed CA",
            notBeforeMs = 1735689600000L,
            notAfterMs = 1798761600000L,
            fingerprintChanged = false,
        )
        compose.setContent {
            EinkMonoTheme {
                EinkServerSetupScreen(
                    initialUrl = "https://manga.example.com:8443",
                    busy = false,
                    errorMessage = null,
                    unclaimedHintUrl = null,
                    pendingTofuError = tofuError,
                    canCancel = false,
                    onConnect = {},
                    onTrustTofu = {},
                    onDismissTofu = {},
                    onCancel = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("核对服务器证书").assertIsDisplayed()
        compose.onNodeWithText("信任此服务器证书").assertIsDisplayed()

        assertLatestDialogZeroDim()
        val file = screenshot("eink-tofu-dialog-$tag")
        captureScreenRoboImage(file)
        // Outer corners (4px inset) sit outside the dialog's 20dp horizontal padding and
        // on the blank white area of EinkServerSetupScreen, proving zero grey dim scrim.
        assertScreenScreenshotPurity(
            file = file,
            expectedW = expectedW,
            expectedH = expectedH,
            expectedPureWhiteSamplePoints = listOf(
                4 to 4,
                expectedW - 5 to 4,
                4 to expectedH - 5,
                expectedW - 5 to expectedH - 5,
            ),
        )
    }

    private fun verifyShelfHomeScreen(tag: String, expectedW: Int, expectedH: Int) {
        val loadedCovers = AtomicInteger(0)
        val coverLoader = createMonochromeCoverLoader(loadedCovers, missingItemId = "s-6")
        var measuredPageSize = 0
        val remountPass = mutableIntStateOf(0)
        val tiles = sampleHomeTiles()
        compose.setContent {
            key(remountPass.intValue) {
                EinkMonoTheme {
                    EinkShelfGridScreen(
                        route = EinkRoute.Home(view = EinkHomeView.RECENT, page = 0),
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = "u-1",
                        coverVersion = "1",
                        prefs = EinkShelfPrefs(gridDensity = EinkGridDensity.STANDARD, textScale = EinkTextScale.NORMAL),
                        libraries = sampleLibraries(),
                        headerTitle = "首页",
                        tiles = tiles,
                        totalElements = 24L,
                        totalPages = 3,
                        loading = false,
                        errorMessage = null,
                        showSearchDialog = false,
                        showJumpDialog = false,
                        showLibraryPicker = false,
                        onPageSizeMeasured = { measuredPageSize = it },
                        onSelectHomeView = {},
                        onSelectLibrary = {},
                        onSelectSort = {},
                        onToggleMerge = {},
                        onOpenSearchDialog = {},
                        onDismissSearchDialog = {},
                        onApplySearch = {},
                        onOpenJumpDialog = {},
                        onDismissJumpDialog = {},
                        onJumpPage = {},
                        onOpenLibraryPicker = {},
                        onDismissLibraryPicker = {},
                        onPreviousPage = {},
                        onNextPage = {},
                        onRetry = {},
                        onBackSubPage = {},
                        onOpenSettings = {},
                        onSelectTab = {},
                    )
                }
            }
        }
        waitForCoversRendered(
            coverLoader = coverLoader,
            expectedCachedCovers = 5,
            isReady = { measuredPageSize > 0 && loadedCovers.get() >= 5 },
            absentFallbackTexts = listOf("钢之", "葬送", "迷宫", "光死", "虫师"),
            triggerRemount = { remountPass.intValue++ },
        )
        assertNoScrollableNodes()

        compose.onNodeWithText("最近添加").assertFullyDisplayed().assertIsSelected()
        compose.onNodeWithText("继续阅读").assertFullyDisplayed()
        compose.onNodeWithText("搜索").assertFullyDisplayed()
        compose.onAllNodesWithText("设置").assertCountEquals(1)
        compose.onNodeWithText("1 / 3").assertFullyDisplayed()
        for (tab in EinkMainTab.entries) {
            compose.onNodeWithText(tab.label).assertFullyDisplayed()
        }
        compose.onNodeWithText("首页").assertIsSelected()

        val file = screenshot("eink-shelf-home-$tag")
        compose.onRoot().captureRoboImage(file)
        val coverExclusionRects = computeTileCoverExclusionRects(tiles.map { it.title })
        assertRootScreenshotPurity(
            file = file,
            expectedW = expectedW,
            expectedH = expectedH,
            extraExcludedRects = coverExclusionRects,
            strictBinary = false,
            requireGrayscaleLevels = true,
        )
        assertBottomNavActiveIndicatorBar(file, activeTabLabel = "首页", inactiveTabLabel = "书库", darkMode = false)
    }

    private fun verifyShelfLibrariesScreen(tag: String, expectedW: Int, expectedH: Int) {
        val loadedCovers = AtomicInteger(0)
        val coverLoader = createMonochromeCoverLoader(loadedCovers, missingItemId = "s-6")
        var measuredPageSize = 0
        val remountPass = mutableIntStateOf(0)
        val tiles = sampleLibraryTiles()
        compose.setContent {
            key(remountPass.intValue) {
                EinkMonoTheme {
                    EinkShelfGridScreen(
                        route = EinkRoute.Libraries(
                            libraryId = "lib-1",
                            sort = EinkSeriesSort.BGM_RANK,
                            mergeBangumi = true,
                            page = 1,
                        ),
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = "u-1",
                        coverVersion = "1",
                        prefs = EinkShelfPrefs(
                            gridDensity = EinkGridDensity.STANDARD,
                            textScale = EinkTextScale.NORMAL,
                            mergeBangumi = true,
                        ),
                        libraries = sampleLibraries(),
                        headerTitle = "本地漫画",
                        tiles = tiles,
                        totalElements = 42L,
                        totalPages = 5,
                        loading = false,
                        errorMessage = null,
                        showSearchDialog = false,
                        showJumpDialog = false,
                        showLibraryPicker = false,
                        onPageSizeMeasured = { measuredPageSize = it },
                        onSelectHomeView = {},
                        onSelectLibrary = {},
                        onSelectSort = {},
                        onToggleMerge = {},
                        onOpenSearchDialog = {},
                        onDismissSearchDialog = {},
                        onApplySearch = {},
                        onOpenJumpDialog = {},
                        onDismissJumpDialog = {},
                        onJumpPage = {},
                        onOpenLibraryPicker = {},
                        onDismissLibraryPicker = {},
                        onPreviousPage = {},
                        onNextPage = {},
                        onRetry = {},
                        onBackSubPage = {},
                        onOpenSettings = {},
                        onSelectTab = {},
                    )
                }
            }
        }
        waitForCoversRendered(
            coverLoader = coverLoader,
            expectedCachedCovers = 5,
            isReady = { measuredPageSize > 0 && loadedCovers.get() >= 5 },
            absentFallbackTexts = listOf("钢之", "葬送", "迷宫", "光死", "虫师"),
            triggerRemount = { remountPass.intValue++ },
        )
        assertNoScrollableNodes()

        for (sortOpt in EinkSeriesSort.entries) {
            compose.onNodeWithText(sortOpt.label).assertFullyDisplayed()
        }
        compose.onNodeWithText(EinkSeriesSort.BGM_RANK.label).assertIsSelected()
        compose.onNodeWithText("[✓] 合并同名").assertFullyDisplayed().assertIsSelected()
        compose.onNodeWithText("2 / 5").assertFullyDisplayed()
        for (tab in EinkMainTab.entries) {
            compose.onNodeWithText(tab.label).assertFullyDisplayed()
        }
        compose.onNodeWithText("书库").assertIsSelected()

        val file = screenshot("eink-shelf-libraries-$tag")
        compose.onRoot().captureRoboImage(file)
        val coverExclusionRects = computeTileCoverExclusionRects(tiles.map { it.title })
        assertRootScreenshotPurity(
            file = file,
            expectedW = expectedW,
            expectedH = expectedH,
            extraExcludedRects = coverExclusionRects,
            strictBinary = false,
            requireGrayscaleLevels = true,
        )
        assertBottomNavActiveIndicatorBar(file, activeTabLabel = "书库", inactiveTabLabel = "首页", darkMode = false)
    }

    private fun verifySeriesDetailScreen(tag: String, expectedW: Int, expectedH: Int) {
        val loadedCovers = AtomicInteger(0)
        val coverLoader = createMonochromeCoverLoader(loadedCovers, missingItemId = "b-6")
        var measuredPageSize = 0
        val remountPass = mutableIntStateOf(0)
        val series = EinkSeriesItem(
            id = "s-1",
            libraryId = "lib-1",
            name = "钢之炼金术师",
            title = "钢之炼金术师",
            summary = "兄弟二人踏上寻找贤者之石的等价交换旅途。",
            booksCount = 27,
            booksReadCount = 5,
            booksInProgressCount = 1,
        )
        val versions = EinkVersionsResponse(
            versions = listOf(
                EinkSeriesVersion(id = "s-1", name = "完全版", library = "本地漫画", provider = "local", booksCount = 27),
                EinkSeriesVersion(id = "s-2", name = "单行本", library = "115网盘", provider = "115", booksCount = 18),
            ),
            lastRead = EinkVersionLastRead(seriesId = "s-1", bookId = "b-2", page = 42, completed = false),
        )
        val books = sampleDetailBooks()
        compose.setContent {
            key(remountPass.intValue) {
                EinkMonoTheme {
                    EinkSeriesDetailScreen(
                        seriesId = "s-1",
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = "u-1",
                        coverVersion = "1",
                        prefs = EinkShelfPrefs(),
                        series = series,
                        versionsResponse = versions,
                        books = books,
                        currentPage = 0,
                        totalElements = 12L,
                        totalPages = 2,
                        loading = false,
                        errorMessage = null,
                        showJumpDialog = false,
                        onPageSizeMeasured = { measuredPageSize = it },
                        onBack = {},
                        onSelectVersion = {},
                        onOpenBook = { _, _, _ -> },
                        onOpenEpub = {},
                        onPreviousPage = {},
                        onNextPage = {},
                        onOpenJumpDialog = {},
                        onDismissJumpDialog = {},
                        onJumpPage = {},
                        onRetry = {},
                    )
                }
            }
        }
        waitForCoversRendered(
            coverLoader = coverLoader,
            expectedCachedCovers = 5,
            isReady = { measuredPageSize > 0 && loadedCovers.get() >= 5 },
            absentFallbackTexts = listOf("外传", "特典"),
            triggerRemount = { remountPass.intValue++ },
        )
        assertNoScrollableNodes()

        compose.onNodeWithText("钢之炼金术师").assertFullyDisplayed()
        compose.onNodeWithText("继续阅读（第 42 页）").assertFullyDisplayed()
        compose.onNodeWithText("本地漫画 · 27卷").assertFullyDisplayed().assertIsSelected()
        compose.onNodeWithText("115网盘 · 18卷").assertFullyDisplayed()
        compose.onNodeWithText("✓ 已读").assertFullyDisplayed()
        compose.onNodeWithText("第 42/192 页").assertFullyDisplayed()
        compose.onNodeWithText("EPUB").assertFullyDisplayed()
        compose.onNodeWithText("1 / 2").assertFullyDisplayed()

        val file = screenshot("eink-series-detail-$tag")
        compose.onRoot().captureRoboImage(file)
        val coverExclusionRects = computeTileCoverExclusionRects(books.map { it.title })
        assertRootScreenshotPurity(
            file = file,
            expectedW = expectedW,
            expectedH = expectedH,
            extraExcludedRects = coverExclusionRects,
            strictBinary = false,
            requireGrayscaleLevels = true,
        )
    }

    private fun verifySettingsAllFivePages(
        tag: String,
        expectedW: Int,
        expectedH: Int,
        captureAllPages: Boolean,
    ) {
        TofuCertStore.pin(
            "https://manga.example.com",
            "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        )
        val offloadState = androidx.compose.runtime.mutableStateOf(EinkOffloadConfig(enabled = true))
        val caps = EinkOffloadCapabilities(
            enabled = true,
            version = 1,
            presets = listOf("balanced", "crisp_bw", "fast", "custom"),
            resamplers = listOf("catmullrom", "mitchell", "lanczos3", "area"),
            dithers = listOf("none", "floyd16", "bayer16"),
            maxEdge = 3200,
            maxPixels = 40_000_000L,
        )
        compose.setContent {
            EinkMonoTheme {
                EinkSettingsScreen(
                    originUrl = "https://manga.example.com",
                    username = "eink_reader",
                    prefs = EinkShelfPrefs(
                        gridDensity = EinkGridDensity.STANDARD,
                        textScale = EinkTextScale.NORMAL,
                        volumeKeysPageTurn = true,
                        invertVolumeKeys = false,
                        autoFullRefreshEveryPages = 5,
                        offloadConfig = offloadState.value,
                    ),
                    offloadCapabilities = caps,
                    offloadConfig = offloadState.value,
                    onOffloadConfigChange = { offloadState.value = it },
                )
            }
        }
        compose.waitForIdle()

        // Page 1/5: Account & Server
        assertNoScrollableNodes()
        compose.onNodeWithText("账户与服务器").assertFullyDisplayed()
        compose.onNodeWithText("切换服务器").assertFullyDisplayed()
        compose.onNodeWithText("退出登录").assertFullyDisplayed()
        compose.onNodeWithText("管理证书 (1)").assertFullyDisplayed()
        compose.onNodeWithText("第 1 / 5 页 · 账户").assertFullyDisplayed()
        val accountFile = screenshot("eink-settings-account-$tag")
        compose.onRoot().captureRoboImage(accountFile)
        assertRootScreenshotPurity(accountFile, expectedW, expectedH)

        // Page 2/5: Display & Controls (16-level grayscale + high-contrast pure B&W + bottom bar style + D3 order)
        compose.onNodeWithText("下一页").performClick()
        compose.waitForIdle()
        assertNoScrollableNodes()
        compose.onNodeWithText("显示与操控").assertFullyDisplayed()
        val expectedDisplayOrder = buildList {
            add("黑夜模式（纯黑底白字）")
            add("高对比纯黑白（适合极速快刷）")
            add("书架网格密度")
            add("界面字号缩放")
            add("书架自动全刷间隔")
            add("清理本地封面缓存")
            add("底栏显示模式")
            add("物理音量键翻书架页")
            add("反转音量键翻页方向")
            if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                add("返回标准彩色模式")
                add("打开手机端设置")
            }
        }
        val displayFile = screenshot("eink-settings-display-$tag")
        compose.onRoot().captureRoboImage(displayFile)
        assertRootScreenshotPurity(displayFile, expectedW = expectedW, expectedH = expectedH, strictBinary = false, requireGrayscaleLevels = true)
        val seenDisplay = linkedSetOf<String>()
        var subPageGuard = 0
        while (subPageGuard < 6) {
            subPageGuard++
            assertNoScrollableNodes()
            var lastTop = -1f
            var lastLeft = -1f
            for (label in expectedDisplayOrder) {
                if (compose.onAllNodesWithText(label).fetchSemanticsNodes().isNotEmpty()) {
                    val b = compose.onNodeWithText(label).assertFullyDisplayed().fetchSemanticsNode().boundsInRoot
                    val ordered = b.top > lastTop || (b.top == lastTop && b.left > lastLeft)
                    assertTrue("Display item '$label' out of order (top=${b.top}, left=${b.left} vs lastTop=$lastTop, lastLeft=$lastLeft)", ordered)
                    lastTop = b.top
                    lastLeft = b.left
                    seenDisplay.add(label)
                }
            }
            val nextSub = compose.onAllNodesWithText("下子页").fetchSemanticsNodes()
            if (nextSub.isEmpty() || nextSub.single().config.getOrNull(SemanticsProperties.Disabled) != null) break
            compose.onNodeWithText("下子页").assertFullyDisplayed().performClick()
            compose.waitForIdle()
        }
        assertEquals(expectedDisplayOrder, seenDisplay.toList())
        compose.onNodeWithText("第 2 / 5 页 · 显示").assertFullyDisplayed()

        // Page 3/5: Server Real-Time Compute Offload (collapsed 4-axis + expanded advanced tuning, zero scroll)
        compose.onNodeWithText("下一页").performClick()
        compose.waitForIdle()
        assertNoScrollableNodes()
        compose.onNodeWithText("服务端实时算力卸载").assertFullyDisplayed()
        compose.onNodeWithText("锐利黑白").assertFullyDisplayed()
        compose.onNodeWithText("平衡").assertFullyDisplayed()
        compose.onNodeWithText("极速").assertFullyDisplayed()
        compose.onNodeWithText("抗摩尔纹").assertFullyDisplayed()
        compose.onNodeWithText("服务端抖动").assertFullyDisplayed()
        compose.onNodeWithText("线条锐化").assertFullyDisplayed()
        compose.onNodeWithText("▶ 高级参数微调（展开）").assertFullyDisplayed().performClick()
        compose.waitForIdle()
        assertNoScrollableNodes()
        compose.onNodeWithText("去网点强度").assertFullyDisplayed()
        compose.onNodeWithText("USM 锐化").assertFullyDisplayed()
        compose.onNodeWithText("抖动").assertFullyDisplayed()
        compose.onNodeWithText("第 3 / 5 页 · 卸载").assertFullyDisplayed()
        if (captureAllPages) {
            val offloadFile = screenshot("eink-settings-offload-$tag")
            compose.onRoot().captureRoboImage(offloadFile)
            assertRootScreenshotPurity(offloadFile, expectedW, expectedH)
        }

        // Page 4/5: Hardware Refresh & No-ADB Probe
        compose.onNodeWithText("下一页").performClick()
        compose.waitForIdle()
        assertNoScrollableNodes()
        compose.onNodeWithText("墨水屏硬件与免 ADB 探测").assertFullyDisplayed()
        compose.onNodeWithText("立即全刷清残影").assertFullyDisplayed()
        compose.onNodeWithText("记录探测基线（换页前）").assertFullyDisplayed()
        compose.onNodeWithText("上报硬件探测结果（免 ADB）").assertFullyDisplayed()
        compose.onNodeWithText("第 4 / 5 页 · 硬件").assertFullyDisplayed()
        if (captureAllPages) {
            val hardwareFile = screenshot("eink-settings-hardware-$tag")
            compose.onRoot().captureRoboImage(hardwareFile)
            assertRootScreenshotPurity(hardwareFile, expectedW, expectedH)
        }

        // Page 5/5: Dedicated E-Ink Self-Updater
        compose.onNodeWithText("下一页").performClick()
        compose.waitForIdle()
        assertNoScrollableNodes()
        compose.onNodeWithText("专版应用自更新").assertFullyDisplayed()
        compose.onNodeWithText("检查更新").assertFullyDisplayed()
        compose.onNodeWithText("第 5 / 5 页 · 更新").assertFullyDisplayed()
        if (captureAllPages) {
            val updateFile = screenshot("eink-settings-update-$tag")
            compose.onRoot().captureRoboImage(updateFile)
            assertRootScreenshotPurity(updateFile, expectedW, expectedH)
        }
    }

    // -------------------------------------------------------------------------
    // Pixel-Level Dual-Mode Purity Gates (16-Level Grayscale Default & High-Contrast Binary)
    // -------------------------------------------------------------------------

    private fun assertRootScreenshotPurity(
        file: File,
        expectedW: Int,
        expectedH: Int,
        extraExcludedRects: List<AndroidRect> = emptyList(),
        strictBinary: Boolean = false,
        requireGrayscaleLevels: Boolean = false,
    ) {
        val bitmap = decodeRawPng(file)
        try {
            assertEquals("${file.name} width", expectedW, bitmap.width)
            assertEquals("${file.name} height", expectedH, bitmap.height)
            assertZeroChromaAndOpaque(bitmap, file.name)
            if (strictBinary) {
                val textRects = collectSemanticsTextRects(
                    useWindowCoords = false,
                    screenW = bitmap.width,
                    screenH = bitmap.height,
                )
                assertStrictBinaryOutsideExclusions(
                    bitmap = bitmap,
                    label = file.name,
                    excludedRects = textRects + extraExcludedRects,
                )
            } else if (requireGrayscaleLevels) {
                assertHasIntermediateGrayscaleLevels(bitmap, file.name)
            }
        } finally {
            bitmap.recycle()
        }
    }

    private fun assertScreenScreenshotPurity(
        file: File,
        expectedW: Int,
        expectedH: Int,
        expectedPureWhiteSamplePoints: List<Pair<Int, Int>>,
        extraExcludedRects: List<AndroidRect> = emptyList(),
        strictBinary: Boolean = false,
    ) {
        val bitmap = decodeRawPng(file)
        try {
            assertEquals("${file.name} width", expectedW, bitmap.width)
            assertEquals("${file.name} height", expectedH, bitmap.height)
            assertZeroChromaAndOpaque(bitmap, file.name)
            if (strictBinary) {
                val textRects = collectSemanticsTextRects(
                    useWindowCoords = true,
                    screenW = bitmap.width,
                    screenH = bitmap.height,
                )
                assertStrictBinaryOutsideExclusions(
                    bitmap = bitmap,
                    label = file.name,
                    excludedRects = textRects + extraExcludedRects,
                )
            }
            for ((x, y) in expectedPureWhiteSamplePoints) {
                val px = bitmap.getPixel(x, y)
                assertEquals(
                    "${file.name}: backdrop outside dialog at ($x,$y) must be pure white 0xFFFFFFFF (no grey dim scrim), got 0x${px.toUInt().toString(16)}",
                    PURE_WHITE,
                    px,
                )
            }
        } finally {
            bitmap.recycle()
        }
    }

    private fun assertHasIntermediateGrayscaleLevels(bitmap: Bitmap, label: String) {
        val w = bitmap.width
        val h = bitmap.height
        val row = IntArray(w)
        var intermediateGrayPixels = 0
        for (y in 0 until h) {
            bitmap.getPixels(row, 0, w, 0, y, w, 1)
            for (x in 0 until w) {
                val px = row[x]
                if (px != PURE_BLACK && px != PURE_WHITE) {
                    intermediateGrayPixels++
                }
            }
        }
        assertTrue(
            "$label expected 16-level grayscale hierarchy (subtle gray surfaces/dividers), found $intermediateGrayPixels gray px",
            intermediateGrayPixels >= 200,
        )
    }

    /**
     * Gate ①: 100% of pixels across the entire screenshot (zero exclusions) must satisfy
     * alpha == 0xFF && R == G && G == B (zero chroma, zero translucency).
     */
    private fun assertZeroChromaAndOpaque(bitmap: Bitmap, label: String) {
        val w = bitmap.width
        val h = bitmap.height
        val row = IntArray(w)
        var violations = 0
        var first = ""
        for (y in 0 until h) {
            bitmap.getPixels(row, 0, w, 0, y, w, 1)
            for (x in 0 until w) {
                val px = row[x]
                val a = (px ushr 24) and 0xFF
                val r = (px ushr 16) and 0xFF
                val g = (px ushr 8) and 0xFF
                val b = px and 0xFF
                if (a != 0xFF || r != g || g != b) {
                    violations++
                    if (first.isEmpty()) {
                        first = String.format("(%d,%d)=ARGB(%d,%d,%d,%d) 0x%08X", x, y, a, r, g, b, px)
                    }
                }
            }
        }
        assertEquals(
            "$label Gate ① failed: $violations colored/translucent pixels detected; first at $first",
            0,
            violations,
        )
    }

    /**
     * Gate ②: Outside all Compose Text/EditableText (and optional cover image) rects expanded by 2px,
     * 100% of remaining UI chrome pixels (backgrounds, borders, dividers, buttons, nav bar, dialog backdrop)
     * must be strictly 0xFF000000 or 0xFFFFFFFF (zero grey shadow/ripple/scrim).
     */
    private fun assertStrictBinaryOutsideExclusions(
        bitmap: Bitmap,
        label: String,
        excludedRects: List<AndroidRect>,
    ) {
        val w = bitmap.width
        val h = bitmap.height
        val expanded = excludedRects.mapNotNull { rect ->
            val l = (rect.left - TEXT_AA_EXPAND_PX).coerceIn(0, w)
            val t = (rect.top - TEXT_AA_EXPAND_PX).coerceIn(0, h)
            val r = (rect.right + TEXT_AA_EXPAND_PX).coerceIn(0, w)
            val b = (rect.bottom + TEXT_AA_EXPAND_PX).coerceIn(0, h)
            if (r > l && b > t) AndroidRect(l, t, r, b) else null
        }

        val row = IntArray(w)
        var grayViolations = 0
        var first = ""
        for (y in 0 until h) {
            bitmap.getPixels(row, 0, w, 0, y, w, 1)
            for (x in 0 until w) {
                val px = row[x]
                if (px == PURE_BLACK || px == PURE_WHITE) continue
                if (isInsideAny(x, y, expanded)) continue
                grayViolations++
                if (first.isEmpty()) {
                    first = String.format("(%d,%d)=0x%08X", x, y, px)
                }
            }
        }
        assertEquals(
            "$label Gate ② failed: $grayViolations non-binary grey pixels outside text/cover rects; first at $first",
            0,
            grayViolations,
        )
    }

    /**
     * Gate ③: Verifies the active EinkDialog window explicitly clears FLAG_DIM_BEHIND,
     * sets dimAmount == 0f, and disables window animations.
     */
    private fun assertLatestDialogZeroDim() {
        val dialog = ShadowDialog.getLatestDialog()
        assertNotNull("Expected an active EinkDialog window", dialog)
        val attrs = requireNotNull(dialog.window?.attributes) { "Dialog window attributes missing" }
        assertEquals(
            "EinkDialog must clear FLAG_DIM_BEHIND",
            0,
            attrs.flags and WindowManager.LayoutParams.FLAG_DIM_BEHIND,
        )
        assertEquals("EinkDialog dimAmount must be 0f", 0f, attrs.dimAmount, 0.0001f)
        assertEquals("EinkDialog must disable window animations", 0, attrs.windowAnimations)
    }

    private fun assertBottomNavActiveIndicatorBar(
        file: File,
        activeTabLabel: String,
        inactiveTabLabel: String,
        darkMode: Boolean,
    ) {
        val bitmap = decodeRawPng(file)
        try {
            val expectedBg = if (darkMode) PURE_BLACK else PURE_WHITE
            val expectedBar = if (darkMode) PURE_WHITE else PURE_BLACK
            val activeBounds = compose.onNodeWithText(activeTabLabel).fetchSemanticsNode().boundsInRoot
            val inactiveBounds = compose.onNodeWithText(inactiveTabLabel).fetchSemanticsNode().boundsInRoot
            // Active tab uses clean surface background (no blinding solid black slab) + 3dp bottom indicator bar.
            val bgSampleX = (activeBounds.left + 4f).toInt().coerceIn(0, bitmap.width - 1)
            val bgSampleY = (activeBounds.top + 4f).toInt().coerceIn(0, bitmap.height - 1)
            assertEquals("Active tab '$activeTabLabel' surface must stay clean", expectedBg, bitmap.getPixel(bgSampleX, bgSampleY))
            val activeCx = activeBounds.center.x.toInt().coerceIn(0, bitmap.width - 1)
            val inactiveCx = inactiveBounds.center.x.toInt().coerceIn(0, bitmap.width - 1)
            val bottomBand = ((activeBounds.bottom.toInt() - 10).coerceAtLeast(0)) until activeBounds.bottom.toInt().coerceAtMost(bitmap.height)
            assertTrue(
                "Active tab '$activeTabLabel' must render a centered 3dp indicator bar",
                bottomBand.any { y -> bitmap.getPixel(activeCx, y) == expectedBar },
            )
            assertTrue(
                "Inactive tab '$inactiveTabLabel' must not render an active indicator bar",
                bottomBand.none { y -> bitmap.getPixel(inactiveCx, y) == expectedBar },
            )
        } finally {
            bitmap.recycle()
        }
    }

    private fun computeVectorIconExclusionRects(screenW: Int, screenH: Int): List<AndroidRect> {
        val out = ArrayList<AndroidRect>()
        val topBarTags = listOf("eink_topbar_offline", "eink_topbar_search", "eink_topbar_theme", "eink_topbar_back")
        for (tag in topBarTags) {
            val nodes = compose.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.TestTag, tag), useUnmergedTree = true).fetchSemanticsNodes()
            for (n in nodes) {
                val b = n.boundsInRoot
                out.add(AndroidRect(floor(b.left).toInt().coerceIn(0, screenW), floor(b.top).toInt().coerceIn(0, screenH), (floor(b.left).toInt() + 30).coerceIn(0, screenW), ceil(b.bottom).toInt().coerceIn(0, screenH)))
            }
        }
        val tabNodes = compose.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.Role, Role.Tab), useUnmergedTree = false).fetchSemanticsNodes()
        for (n in tabNodes) {
            val b = n.boundsInRoot
            val cx = ((b.left + b.right) * 0.5f).toInt()
            val iconTop = floor(b.top).toInt()
            out.add(AndroidRect((cx - 14).coerceIn(0, screenW), iconTop.coerceIn(0, screenH), (cx + 14).coerceIn(0, screenW), (iconTop + 30).coerceIn(0, screenH)))
        }
        return out
    }

    // -------------------------------------------------------------------------
    // Semantics & Geometry Helpers
    // -------------------------------------------------------------------------

    private fun collectSemanticsTextRects(
        useWindowCoords: Boolean,
        screenW: Int,
        screenH: Int,
    ): List<AndroidRect> {
        val dialogExtraOffset = if (useWindowCoords) computeDialogExtraScreenOffset(screenW, screenH) else (0 to 0)
        val matcher = SemanticsMatcher.keyIsDefined(SemanticsProperties.Text) or
            SemanticsMatcher.keyIsDefined(SemanticsProperties.EditableText)
        val nodes = compose.onAllNodes(matcher, useUnmergedTree = true).fetchSemanticsNodes()
        val out = ArrayList<AndroidRect>(nodes.size)
        for (node in nodes) {
            val hasText = node.config.getOrNull(SemanticsProperties.Text)?.any { it.text.isNotEmpty() } == true
            val hasEditable = node.config.getOrNull(SemanticsProperties.EditableText)?.text?.isNotEmpty() == true
            if (!hasText && !hasEditable) continue
            val rect: ComposeRect = if (useWindowCoords) node.boundsInWindow else node.boundsInRoot
            if (rect.width <= 0f || rect.height <= 0f) continue
            val (dx, dy) = if (useWindowCoords && isInDialogSubtree(node)) dialogExtraOffset else (0 to 0)
            out.add(
                AndroidRect(
                    floor(rect.left).toInt() + dx,
                    floor(rect.top).toInt() + dy,
                    ceil(rect.right).toInt() + dx,
                    ceil(rect.bottom).toInt() + dy,
                ),
            )
        }
        return out
    }

    /**
     * In Robolectric, centered Dialog windows report (0,0) from View.getLocationOnScreen,
     * while Roborazzi's captureScreenRoboImage composites them using Gravity.apply on screen bounds.
     * Compute the missing screen offset so dialog text exclusions align pixel-for-pixel.
     */
    private fun computeDialogExtraScreenOffset(screenW: Int, screenH: Int): Pair<Int, Int> {
        val views: List<View> = WindowInspector.getGlobalWindowViews()
        if (views.size < 2) return 0 to 0
        val dialogView = views.last()
        val lp = dialogView.layoutParams as? WindowManager.LayoutParams ?: return 0 to 0
        val out = AndroidRect()
        Gravity.apply(
            lp.gravity,
            dialogView.width,
            dialogView.height,
            AndroidRect(0, 0, screenW, screenH),
            lp.x,
            lp.y,
            out,
        )
        val loc = IntArray(2)
        dialogView.getLocationOnScreen(loc)
        val dx = if (loc[0] == 0) out.left else 0
        val dy = if (loc[1] == 0) out.top else 0
        return dx to dy
    }

    private fun isInDialogSubtree(node: SemanticsNode): Boolean {
        var cursor: SemanticsNode? = node
        while (cursor != null) {
            if (cursor.config.getOrNull(SemanticsProperties.IsDialog) != null) return true
            cursor = cursor.parent
        }
        return false
    }

    private fun waitForCoversRendered(
        coverLoader: EinkCoverLoader,
        expectedCachedCovers: Int,
        isReady: () -> Boolean,
        absentFallbackTexts: List<String>,
        triggerRemount: () -> Unit,
        timeoutMs: Long = 5_000L,
    ) {
        val memField = EinkCoverLoader::class.java.getDeclaredField("memoryCache").apply { isAccessible = true }
        @Suppress("UNCHECKED_CAST")
        val memCache = memField.get(coverLoader) as android.util.LruCache<String, Bitmap>
        val deadline = System.nanoTime() + timeoutMs * 1_000_000L
        val mainLooper = Shadows.shadowOf(Looper.getMainLooper())
        var remounted = false
        while (System.nanoTime() < deadline) {
            mainLooper.idleFor(20L, TimeUnit.MILLISECONDS)
            Snapshot.sendApplyNotifications()
            compose.mainClock.advanceTimeByFrame()
            compose.waitForIdle()
            val allLoaded = isReady() && memCache.snapshot().size >= expectedCachedCovers
            val allRendered = allLoaded && absentFallbackTexts.all { label ->
                compose.onAllNodesWithText(label, useUnmergedTree = true).fetchSemanticsNodes().isEmpty()
            }
            if (allRendered) return
            if (allLoaded && !remounted) {
                remounted = true
                compose.runOnIdle { triggerRemount() }
                continue
            }
            Thread.sleep(20L)
        }
        mainLooper.idleFor(20L, TimeUnit.MILLISECONDS)
        Snapshot.sendApplyNotifications()
        compose.mainClock.advanceTimeByFrame()
        compose.waitForIdle()
        val snapshot = memCache.snapshot()
        assertTrue(
            "Timed out waiting for monochrome covers (ready=${isReady()}, memCached=${snapshot.size}, diskFiles=${tempCoverDir.listFiles()?.size ?: 0}, remainingFallbacks=${
                absentFallbackTexts.filter {
                    compose.onAllNodesWithText(it, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()
                }
            })",
            isReady() && snapshot.size >= expectedCachedCovers && absentFallbackTexts.all { label ->
                compose.onAllNodesWithText(label, useUnmergedTree = true).fetchSemanticsNodes().isEmpty()
            },
        )
    }

    /**
     * Locates the inner cover image rect inside each rendered grid tile (shrunk inside the
     * 1dp black outer border so the cover border itself remains strictly checked by Gate ②).
     */
    private fun computeTileCoverExclusionRects(tileTitles: List<String>): List<AndroidRect> {
        val titleSet = tileTitles.toSet()
        val density = RuntimeEnvironment.getApplication().resources.displayMetrics.density
        val borderInsetPx = ceil(density).toInt().coerceAtLeast(1)
        val tileNodes = compose.onAllNodes(
            SemanticsMatcher.expectValue(SemanticsProperties.Role, Role.Button),
            useUnmergedTree = false,
        ).fetchSemanticsNodes()

        val rects = ArrayList<AndroidRect>()
        for (node in tileNodes) {
            val texts = node.config.getOrNull(SemanticsProperties.Text).orEmpty().map { it.text }
            val matchedTitle = texts.firstOrNull { it in titleSet } ?: continue
            val tileBounds = node.boundsInRoot
            val captionNodes = compose.onAllNodesWithText(matchedTitle, useUnmergedTree = true).fetchSemanticsNodes()
            val captionTop = captionNodes
                .firstOrNull { it.boundsInRoot.top >= tileBounds.top && it.boundsInRoot.bottom <= tileBounds.bottom + 2f }
                ?.boundsInRoot
                ?.top
                ?: continue
            val availCoverH = (captionTop - tileBounds.top).toInt()
            if (availCoverH <= borderInsetPx * 4) continue
            val cellW = tileBounds.width.toInt()
            val coverW = minOf(cellW, (availCoverH * 7) / 10)
            val coverH = minOf(availCoverH, (coverW * 10) / 7)
            val coverLeft = floor(tileBounds.left).toInt() + ((cellW - coverW) / 2)
            val coverTop = floor(tileBounds.top).toInt()
            val innerLeft = coverLeft + borderInsetPx
            val innerTop = coverTop + borderInsetPx
            val innerRight = coverLeft + coverW - borderInsetPx
            val innerBottom = coverTop + coverH - borderInsetPx
            if (innerRight > innerLeft && innerBottom > innerTop) {
                rects.add(AndroidRect(innerLeft, innerTop, innerRight, innerBottom))
            }
        }
        return rects
    }

    private fun isInsideAny(x: Int, y: Int, rects: List<AndroidRect>): Boolean {
        for (i in rects.indices) {
            val r = rects[i]
            if (x >= r.left && x < r.right && y >= r.top && y < r.bottom) return true
        }
        return false
    }

    private fun assertNoScrollableNodes() {
        compose.onAllNodes(
            SemanticsMatcher.keyIsDefined(SemanticsActions.SetProgress) or
                SemanticsMatcher.keyIsDefined(SemanticsActions.ScrollBy) or
                SemanticsMatcher.keyIsDefined(SemanticsProperties.VerticalScrollAxisRange) or
                SemanticsMatcher.keyIsDefined(SemanticsProperties.HorizontalScrollAxisRange),
            useUnmergedTree = true,
        ).assertCountEquals(0)
    }

    private fun SemanticsNodeInteraction.assertFullyDisplayed(): SemanticsNodeInteraction {
        assertIsDisplayed()
        assertEquals(getUnclippedBoundsInRoot(), getBoundsInRoot())
        return this
    }

    private fun decodeRawPng(file: File): Bitmap {
        assertTrue("Expected screenshot PNG to exist: ${file.absolutePath}", file.isFile && file.length() > 0L)
        val opts = BitmapFactory.Options().apply {
            inScaled = false
            inPreferredConfig = Bitmap.Config.ARGB_8888
        }
        return requireNotNull(BitmapFactory.decodeFile(file.absolutePath, opts)) {
            "Failed to decode screenshot ${file.absolutePath}"
        }
    }

    // -------------------------------------------------------------------------
    // Deterministic Pure-B&W Cover Fixture & Sample Data
    // -------------------------------------------------------------------------

    private fun createMonochromeCoverLoader(
        loadedCounter: AtomicInteger,
        missingItemId: String? = null,
    ): EinkCoverLoader {
        val coverPng = createPureMonochromeCoverPng(width = 140, height = 200)
        val client = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val req = chain.request()
                if (missingItemId != null && req.url.encodedPath.contains("/$missingItemId/")) {
                    Response.Builder()
                        .request(req)
                        .protocol(Protocol.HTTP_1_1)
                        .code(404)
                        .message("Not Found")
                        .body(ByteArray(0).toResponseBody(null))
                        .build()
                } else {
                    loadedCounter.incrementAndGet()
                    Response.Builder()
                        .request(req)
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .header("Cache-Control", "private, max-age=86400")
                        .body(coverPng.toResponseBody("image/png".toMediaType()))
                        .build()
                }
            }
            .build()
        return EinkCoverLoader(
            diskCacheDir = tempCoverDir,
            httpClient = client,
            sleepFn = {},
        )
    }

    private fun createPureMonochromeCoverPng(width: Int, height: Int): ByteArray {
        val bmp = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            val canvas = Canvas(bmp)
            canvas.drawColor(PURE_WHITE)
            val black = Paint().apply {
                color = PURE_BLACK
                isAntiAlias = false
                style = Paint.Style.FILL
            }
            // Pure-B&W geometric manga placeholder artwork (spine + title band + inset frame)
            canvas.drawRect(0f, 0f, 14f, height.toFloat(), black)
            canvas.drawRect(22f, 20f, (width - 14).toFloat(), 52f, black)
            canvas.drawRect(22f, 66f, (width - 14).toFloat(), 72f, black)
            canvas.drawRect(22f, (height - 32).toFloat(), (width - 14).toFloat(), (height - 20).toFloat(), black)
            val out = ByteArrayOutputStream()
            check(bmp.compress(Bitmap.CompressFormat.PNG, 100, out))
            out.toByteArray()
        } finally {
            bmp.recycle()
        }
    }

    private fun sampleLibraries(): List<EinkLibrary> = listOf(
        EinkLibrary(id = "lib-1", name = "本地漫画", providerType = "local"),
        EinkLibrary(id = "lib-2", name = "115网盘", providerType = "115"),
        EinkLibrary(id = "lib-3", name = "联合书库", providerType = "union"),
    )

    private fun sampleHomeTiles(): List<EinkTileModel> = listOf(
        EinkTileModel("s-1", "钢之炼金术师", "27卷", false, EinkCoverResource.SERIES, "s-1") {},
        EinkTileModel("s-2", "葬送的芙莉莲", "✓ 13卷", true, EinkCoverResource.SERIES, "s-2") {},
        EinkTileModel("s-3", "迷宫饭", "14卷", false, EinkCoverResource.SERIES, "s-3") {},
        EinkTileModel("s-4", "光死去的夏天", "6卷", false, EinkCoverResource.SERIES, "s-4") {},
        EinkTileModel("s-5", "虫师 完全版", "2版·10卷", false, EinkCoverResource.SERIES, "s-5") {},
        EinkTileModel("s-6", "横滨购物纪行", "14卷", false, EinkCoverResource.SERIES, "s-6") {},
    )

    private fun sampleLibraryTiles(): List<EinkTileModel> = listOf(
        EinkTileModel("s-1", "钢之炼金术师", "2版·27卷", false, EinkCoverResource.SERIES, "s-1") {},
        EinkTileModel("s-2", "葬送的芙莉莲", "✓ 13卷", true, EinkCoverResource.SERIES, "s-2") {},
        EinkTileModel("s-3", "迷宫饭", "14卷", false, EinkCoverResource.SERIES, "s-3") {},
        EinkTileModel("s-4", "光死去的夏天", "6卷", false, EinkCoverResource.SERIES, "s-4") {},
        EinkTileModel("s-5", "虫师 完全版", "2版·10卷", false, EinkCoverResource.SERIES, "s-5") {},
        EinkTileModel("s-6", "横滨购物纪行", "14卷", false, EinkCoverResource.SERIES, "s-6") {},
    )

    private fun sampleDetailBooks(): List<EinkBookItem> = listOf(
        EinkBookItem(
            id = "b-1",
            seriesId = "s-1",
            name = "Vol.01.cbz",
            title = "第 1 卷",
            number = "1",
            pagesCount = 190,
            mediaProfile = "DIVINA",
            readProgress = EinkReadProgress(page = 190, completed = true),
        ),
        EinkBookItem(
            id = "b-2",
            seriesId = "s-1",
            name = "Vol.02.cbz",
            title = "第 2 卷",
            number = "2",
            pagesCount = 192,
            mediaProfile = "DIVINA",
            readProgress = EinkReadProgress(page = 42, completed = false),
        ),
        EinkBookItem(
            id = "b-3",
            seriesId = "s-1",
            name = "Vol.03.cbz",
            title = "第 3 卷",
            number = "3",
            pagesCount = 188,
            mediaProfile = "DIVINA",
            readProgress = null,
        ),
        EinkBookItem(
            id = "b-4",
            seriesId = "s-1",
            name = "SideStory.epub",
            title = "外传小说",
            number = "4",
            pagesCount = 0,
            mediaProfile = "EPUB",
            epubLayout = "reflow",
        ),
        EinkBookItem(
            id = "b-5",
            seriesId = "s-1",
            name = "Protected.epub",
            title = "特典书",
            number = "5",
            pagesCount = 0,
            mediaProfile = "EPUB",
            epubLayout = "drm",
        ),
        EinkBookItem(
            id = "b-6",
            seriesId = "s-1",
            name = "Vol.06.cbz",
            title = "第 6 卷",
            number = "6",
            pagesCount = 0,
            mediaProfile = "DIVINA",
            readProgress = null,
        ),
    )

    private fun locateEinkResDir(): File {
        val candidates = listOf(
            File("src/eink/res"),
            File("app/src/eink/res"),
            File("android/app/src/eink/res"),
        )
        return candidates.firstOrNull { it.isDirectory }
            ?: error("Unable to locate src/eink/res from cwd=${File(".").absolutePath}")
    }

    private fun screenshot(name: String): File = File(screenshotDirectory, "$name.png")

    private companion object {
        const val PURE_BLACK = 0xFF000000.toInt()
        const val PURE_WHITE = 0xFFFFFFFF.toInt()
        const val TEXT_AA_EXPAND_PX = 2
        const val QUALIFIER_6_INCH = "zh-rCN-w600dp-h800dp-notnight-mdpi"
        const val QUALIFIER_6_INCH_300PPI = "zh-rCN-w410dp-h548dp-notnight-xhdpi"
        const val QUALIFIER_6_INCH_SHORT_IME = "zh-rCN-w600dp-h420dp-notnight-mdpi"
        // 702x936 dp at xhdpi (320dpi, closest standard density to 300PPI) = exact 1404x1872 px
        const val QUALIFIER_10_3_INCH = "zh-rCN-w702dp-h936dp-notnight-xhdpi"

        val screenshotDirectory = File(
            System.getProperty("mangaalpha.roborazzi.outputDir") ?: "build/outputs/roborazzi",
        ).apply { mkdirs() }
    }
}
