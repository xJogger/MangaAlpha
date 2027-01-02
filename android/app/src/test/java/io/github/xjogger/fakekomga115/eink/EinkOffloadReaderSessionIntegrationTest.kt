package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color as AndroidColor
import android.graphics.Rect
import android.os.Looper
import android.widget.FrameLayout
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.core.view.WindowCompat
import com.github.takahirom.roborazzi.ExperimentalRoborazziApi
import com.github.takahirom.roborazzi.captureRoboImage
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.bubble.BubbleCandidate
import io.github.xjogger.fakekomga115.reader.bubble.BubbleGeometry
import io.github.xjogger.fakekomga115.reader.bubble.BubbleKind
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupState
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapInvert
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.readEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.model.writeEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.ui.EpubUnsupportedUiState
import io.github.xjogger.fakekomga115.reader.ui.ReaderBottomBar
import io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleMagnifierOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderColorTab
import io.github.xjogger.fakekomga115.reader.ui.ReaderEpubUnsupportedCard
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageJumpOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingControls
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderTapZonesOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.reader.ui.ReaderTopBar
import io.github.xjogger.fakekomga115.reader.ui.VerticalChapterNavigator
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.PagerViewer
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.WebtoonViewer
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.math.ceil
import kotlin.math.floor

@RunWith(RobolectricTestRunner::class)
@Config(
    sdk = [34],
    qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi",
    shadows = [ShadowOffloadImageDecoder::class],
)
@OptIn(ExperimentalRoborazziApi::class)
class EinkOffloadReaderSessionIntegrationTest : EinkOffloadTestSupport() {

    @Test
    fun standardModeNeverActivatesEinkOffloadInSpecViewersOrSettingsSheet() {
        val enabledCfg = ReaderConfigSnapshot(
            einkOffload = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW),
        )
        // 1. EinkOffloadViewerSpec factory fails closed when einkMode == false
        assertNull(EinkOffloadViewerSpec.fromReaderConfig(einkMode = false, config = enabledCfg, capabilities = enabledCaps))

        // 2. Even if someone constructs ViewerSpec with einkMode=false and a non-null einkOffload,
        //    both PagerViewer and WebtoonViewer strictly refuse to emit any eink=1 request.
        val pagePng = pngWithMargins(width = 300, height = 400, marginPx = 0, coreColor = AndroidColor.WHITE)
        val queries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-std","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" -> {
                    queries.add(req.query)
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(pagePng)
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=std-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val activeSpec = EinkOffloadViewerSpec(EinkOffloadConfig(enabled = true), enabledCaps)
        val book = ReaderBook("b1", "s1", "Std Vol", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(300, 400)))
        val pagerViewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = baseViewerSpec(ReadingMode.RIGHT_TO_LEFT, einkMode = false, einkOffload = activeSpec),
            events = RecordingEvents(),
            start = 1,
        )
        try {
            assertTrue(pagerViewer.offloadRequestsForPrefetch(pages[0]).isEmpty())
            activity.setContentView(FrameLayout(activity).apply { addView(pagerViewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(pagerViewer.view, 600, 800)
            eventually { queries.isNotEmpty() }
            assertFalse("Standard PagerViewer must NEVER issue eink=1", queries.any { it.contains("eink=1") })

            val webtoonViewer = WebtoonViewer(
                context = activity,
                scope = scope,
                store = store,
                book = book,
                pages = pages,
                spec = baseViewerSpec(ReadingMode.WEBTOON, einkMode = false, einkOffload = activeSpec),
                events = RecordingEvents(),
                start = 1,
            )
            try {
                assertTrue(webtoonViewer.offloadRequestsForPrefetch(pages[0]).isEmpty())
            } finally {
                webtoonViewer.recycle()
            }
        } finally {
            scope.cancel()
            pagerViewer.recycle()
            store.close()
            controller.destroy()
            server.close()
        }

        // 3. Standard ReaderSettingsSheet hides e-ink offload UI completely even if callbacks are supplied
        compose.setContent {
            ReaderTheme(einkMode = false) {
                ReaderSettingsSheet(
                    config = enabledCfg,
                    effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                    fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                    controls = ReaderSettingControls(true, {}, { false }, false, {}, {}, { _, _, _ -> }, { _, _ -> }),
                    selectedTab = ReaderColorTab,
                    onTabChange = {},
                    onDismiss = {},
                    einkOffloadCapabilities = enabledCaps,
                    onEinkOffloadChange = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onAllNodesWithText("服务端实时算力卸载").assertCountEquals(0)
    }

    @Test
    fun nativeReaderActivityWiresAsyncCapabilitiesLocalFallbackAndDecoupledDarkModeSystemBars() {
        val pagePng = pngWithMargins(width = 400, height = 600, marginPx = 0, coreColor = AndroidColor.WHITE)
        val releaseCapsLatch = CountDownLatch(1)
        val capsCalledLatch = CountDownLatch(1)
        val seenPaths = CopyOnWriteArrayList<String>()
        val seenPageQueries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            seenPaths.add("${req.method} ${req.target}")
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-act","roles":["USER"]}""")
                req.path == "/admin/api/auth/status" -> {
                    capsCalledLatch.countDown()
                    releaseCapsLatch.await(20, TimeUnit.SECONDS)
                    json(
                        200,
                        """
                        {
                          "authenticated": true,
                          "capabilities": {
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
                }
                req.path == "/api/v1/series/s1" ->
                    json(200, """{"id":"s1","name":"E-Ink Test","metadata":{"title":"E-Ink Test","readingDirection":"RIGHT_TO_LEFT"}}""")
                        .setHeader("X-FK115-Reading-Direction-Explicit", "1")
                req.path == "/api/v1/client-settings/user/list" -> json(200, """{}""")
                req.path == "/api/v1/client-settings/user" && req.method == "PATCH" ->
                    LocalTestHttpServer.Response(204, "No Content")
                req.path == "/admin/api/me" -> json(404, """{"error":"NOT_FOUND"}""")
                req.path == "/api/v1/books/b1" ->
                    json(200, """{"id":"b1","seriesId":"s1","name":"Vol01.cbz","metadata":{"title":"Vol 1","number":"1"}}""")
                req.path == "/api/v1/books/b1/pages" ->
                    json(
                        200,
                        """[
                            {"number":1,"width":400,"height":600,"sizeBytes":${pagePng.size}},
                            {"number":2,"width":400,"height":600,"sizeBytes":${pagePng.size}}
                        ]""",
                    )
                req.path.startsWith("/api/v1/books/b1/pages/") -> {
                    seenPageQueries.add(req.query)
                    val resp = LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(pagePng)
                    if (req.query.contains("eink=1")) {
                        resp.setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted,dithered")
                        resp.setHeader("X-MA-Offload-Preset", "crisp_bw")
                    }
                    resp
                }
                req.path.endsWith("/read-progress") -> LocalTestHttpServer.Response(204, "No Content")
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=act-${UUID.randomUUID()}; Path=/")
        // Seed local offline offload fallback & dark mode before launching reader
        writeEinkOffloadConfigPref(app, EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW))
        EinkShelfPrefs.setDarkMode(app, true)

        val session = ReaderPreferences.Session(origin, false)
        val intent = Intent(app, NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", false)
            .putExtra("sessionKey", session.key)
            .putExtra("seriesId", "s1")
            .putExtra("bookId", "b1")
            .putExtra("page", 1)
            .putExtra("incognito", false)
            .putExtra("einkMode", true)

        try {
            Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
                val activity = controller.setup().get()
                // 1. First-screen viewerSpec MUST load WITHOUT waiting for /admin/api/auth/status!
                eventually { viewerSpecOf(activity) != null }
                val rootView = fieldOf<FrameLayout>(activity, "root")
                layout(rootView, 600, 800)
                val initialSpec = checkNotNull(viewerSpecOf(activity))
                assertNull("Offload must remain inactive before async capabilities return", initialSpec.einkOffload)

                // Local offline fallback populated NativeReaderSettings even though server settings returned {}
                val cfgMethod = NativeReaderActivity::class.java.getDeclaredMethod("getConfig").apply { isAccessible = true }
                val initialCfg = checkNotNull(cfgMethod.invoke(activity) as? ReaderConfigSnapshot)
                assertTrue(initialCfg.einkOffload.enabled)
                assertEquals(EinkOffloadPreset.CRISP_BW, initialCfg.einkOffload.preset)

                // Dark mode system bars: pure black background + white icons, decoupled from invertedColors=false
                assertFalse(initialCfg.invertedColors)
                @Suppress("DEPRECATION")
                assertEquals(AndroidColor.BLACK, activity.window.statusBarColor)
                @Suppress("DEPRECATION")
                assertEquals(AndroidColor.BLACK, activity.window.navigationBarColor)
                val insetsCtrl = WindowCompat.getInsetsController(activity.window, rootView)
                assertFalse("E-ink dark mode must use light (white) status bar icons", insetsCtrl.isAppearanceLightStatusBars)
                assertFalse("E-ink dark mode must use light (white) nav bar icons", insetsCtrl.isAppearanceLightNavigationBars)

                // 2. Release capabilities -> asynchronously activates offload and reloads with eink=1&eink_preset=crisp_bw!
                releaseCapsLatch.countDown()
                val capsGetter = NativeReaderActivity::class.java.getDeclaredMethod("getOffloadCapabilities").apply { isAccessible = true }
                eventually({
                    "capsCalled=${capsCalledLatch.count == 0L}, caps=${capsGetter.invoke(activity)}, specOffload=${viewerSpecOf(activity)?.einkOffload}, paths=$seenPaths"
                }) {
                    layout(rootView, 600, 800)
                    viewerSpecOf(activity)?.einkOffload?.config?.preset == EinkOffloadPreset.CRISP_BW
                }
                eventually({ "seenPageQueries=$seenPageQueries, paths=$seenPaths" }) {
                    layout(rootView, 600, 800)
                    seenPageQueries.any { it.contains("eink=1") && it.contains("eink_preset=crisp_bw") }
                }

                // 3. Light mode + invertedColors=true: system bars turn pure white + dark icons (strictly decoupled!),
                //    AND activeAgslActive stays false so per-page appliedOps.filtered controls local LUT.
                EinkShelfPrefs.setDarkMode(app, false)
                val changeSetting = NativeReaderActivity::class.java.getDeclaredMethod(
                    "changeSetting",
                    String::class.java,
                    Any::class.java,
                    Boolean::class.javaPrimitiveType,
                ).apply { isAccessible = true }
                changeSetting.invoke(activity, "invertedColors", true, false)
                shadowOf(Looper.getMainLooper()).idle()

                @Suppress("DEPRECATION")
                assertEquals(AndroidColor.WHITE, activity.window.statusBarColor)
                @Suppress("DEPRECATION")
                assertEquals(AndroidColor.WHITE, activity.window.navigationBarColor)
                assertTrue("E-ink light mode must keep dark status bar icons even when invertedColors=true", insetsCtrl.isAppearanceLightStatusBars)
                assertTrue("E-ink light mode must keep dark nav bar icons even when invertedColors=true", insetsCtrl.isAppearanceLightNavigationBars)
                val agslGetter = NativeReaderActivity::class.java.getDeclaredMethod("getActiveAgslActive").apply { isAccessible = true }
                assertFalse("Viewport AGSL must stay off while e-ink offload is active to avoid double-inversion", agslGetter.invoke(activity) as Boolean)
                assertNotNull("Per-page BITMAP_LUT must remain available for fallback pages", viewerSpecOf(activity)?.colorLut)

                // 4. Updating global offload in NativeReaderActivity persists local offline backup
                val updateOffload = NativeReaderActivity::class.java.getDeclaredMethod(
                    "updateEinkOffload",
                    EinkOffloadConfig::class.java,
                    Boolean::class.javaPrimitiveType,
                ).apply { isAccessible = true }
                updateOffload.invoke(activity, EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.FAST), false)
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(EinkOffloadPreset.FAST, readEinkOffloadConfigPref(app).preset)
            }
        } finally {
            releaseCapsLatch.countDown()
            server.close()
        }
    }

    @Test
    fun readerSettingsSheetEinkModeRendersOffloadBlocksWithStrictMonochromePurityInLightAndDark() {
        var darkMode by mutableStateOf(false)
        var caps by mutableStateOf<EinkOffloadCapabilities?>(null)
        var offloadCfg by mutableStateOf(EinkOffloadConfig.DEFAULT)
        var clearedOverride = 0

        compose.setContent {
            ReaderTheme(einkMode = true, einkDarkMode = darkMode, einkHighContrastMono = true) {
                val bg = if (darkMode) Color.Black else Color.White
                Box(Modifier.size(600.dp, 800.dp).background(bg)) {
                    ReaderSettingsSheet(
                        config = ReaderConfigSnapshot(einkOffload = offloadCfg),
                        effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                        fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                        controls = ReaderSettingControls(true, {}, { false }, false, {}, {}, { _, _, _ -> }, { _, _ -> }),
                        selectedTab = ReaderColorTab,
                        onTabChange = {},
                        onDismiss = {},
                        einkOffloadCapabilities = caps,
                        onEinkOffloadChange = { offloadCfg = it },
                        onClearSeriesEinkOffload = { clearedOverride++ },
                        hasEinkOffloadOverride = true,
                    )
                }
            }
        }
        compose.waitForIdle()

        // 1. Legacy server (caps == null) -> disabled button + plain-language fallback note
        compose.onNodeWithText("服务端实时算力卸载").assertIsDisplayed()
        compose.onNodeWithText("不可用").assertIsDisplayed().assertIsNotEnabled()
        compose.onNodeWithText("沿用全局").assertIsDisplayed().performClick()
        assertEquals(1, clearedOverride)

        // 2. Server admin disabled (enabled == false) -> still disabled
        compose.runOnIdle { caps = EinkOffloadCapabilities(enabled = false, version = 1) }
        compose.waitForIdle()
        compose.onNodeWithText("不可用").assertIsDisplayed().assertIsNotEnabled()

        // 3. Server enabled -> toggle ON reveals 3 presets + collapsible advanced tuning
        compose.runOnIdle { caps = enabledCaps }
        compose.waitForIdle()
        compose.onNodeWithText("已关闭").assertIsDisplayed().assertIsEnabled().performClick()
        compose.waitForIdle()
        assertTrue(offloadCfg.enabled)

        compose.onNodeWithText("平衡").assertIsDisplayed()
        compose.onNodeWithText("锐利黑白").assertIsDisplayed().performClick()
        compose.waitForIdle()
        assertEquals(EinkOffloadPreset.CRISP_BW, offloadCfg.preset)
        compose.onNodeWithText("极速").assertIsDisplayed()

        // Paginate through ReaderColorTab (which reserves top viewport for live color preview)
        // to verify 4-axis semantic controls and collapsible advanced tuning are all reachable.
        var sawAntiMoire = false
        var sawDither = false
        var expandedClicked = false
        for (attempt in 0 until 6) {
            if (compose.onAllNodesWithText("抗摩尔纹").fetchSemanticsNodes().isNotEmpty()) sawAntiMoire = true
            if (compose.onAllNodesWithText("服务端抖动").fetchSemanticsNodes().isNotEmpty()) sawDither = true
            if (!expandedClicked && compose.onAllNodesWithText("▶ 高级参数微调（展开）").fetchSemanticsNodes().isNotEmpty()) {
                compose.onNodeWithText("▶ 高级参数微调（展开）").assertIsDisplayed().performClick()
                compose.waitForIdle()
                expandedClicked = true
                break
            }
            val nextNodes = compose.onAllNodesWithText("下一页").fetchSemanticsNodes()
            if (nextNodes.isNotEmpty() && !nextNodes[0].config.contains(SemanticsProperties.Disabled)) {
                compose.onNodeWithText("下一页").performClick()
                compose.waitForIdle()
            } else {
                break
            }
        }
        assertTrue("Expected 抗摩尔纹 block on ReaderColorTab", sawAntiMoire)
        assertTrue("Expected 服务端抖动 block on ReaderColorTab", sawDither)
        assertTrue("Expected collapsible advanced tuning button on ReaderColorTab", expandedClicked)
        compose.onNodeWithText("▼ 高级参数微调（收起）").assertIsDisplayed()

        // Zero scrollbars / zero sliders
        compose.onAllNodes(
            SemanticsMatcher.keyIsDefined(SemanticsActions.SetProgress) or
                SemanticsMatcher.keyIsDefined(SemanticsActions.ScrollBy) or
                SemanticsMatcher.keyIsDefined(SemanticsProperties.VerticalScrollAxisRange),
            useUnmergedTree = true,
        ).assertCountEquals(0)

        // Roborazzi monochrome purity gate: Light mode (zero alpha scrim, zero grey shadow/ripple)
        val lightShot = screenshot("eink-reader-settings-offload-light")
        compose.onRoot().captureRoboImage(lightShot)
        assertStrictMonochromeScreenshot(lightShot, 600, 800)

        // Roborazzi monochrome purity gate: Dark mode (pure #000000 / #FFFFFF, zero alpha/shadow/ripple)
        compose.runOnIdle { darkMode = true }
        compose.waitForIdle()
        val darkShot = screenshot("eink-reader-settings-offload-dark")
        compose.onRoot().captureRoboImage(darkShot)
        assertStrictMonochromeScreenshot(darkShot, 600, 800)
    }

    @Test
    fun coldBookNativeReaderWithSpreadCombineAutoAndUnknownDirectionSendsZeroRawRequestsAndOneOffloadPerPage() {
        val portraitPng = pngWithMargins(width = 400, height = 600, marginPx = 0, coreColor = AndroidColor.WHITE)
        val releasePagesLatch = CountDownLatch(1)
        val pageRequests = CopyOnWriteArrayList<Pair<Int, String>>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-cold","roles":["USER"]}""")
                req.path == "/admin/api/auth/status" -> json(
                    200,
                    """
                    {
                      "authenticated": true,
                      "capabilities": {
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
                req.path == "/api/v1/series/s-cold" ->
                    // Omit readingDirection and X-FK115-Reading-Direction-Explicit so inspectWebtoon() runs!
                    json(200, """{"id":"s-cold","name":"Cold Series","metadata":{"title":"Cold Series"}}""")
                req.path == "/api/v1/client-settings/user/list" -> json(200, """{}""")
                req.path == "/api/v1/client-settings/user" && req.method == "PATCH" ->
                    LocalTestHttpServer.Response(204, "No Content")
                req.path == "/admin/api/me" -> json(404, """{"error":"NOT_FOUND"}""")
                req.path == "/api/v1/books/b-cold" ->
                    json(200, """{"id":"b-cold","seriesId":"s-cold","name":"Cold01.cbz","metadata":{"title":"Cold 1","number":"1"}}""")
                req.path == "/api/v1/books/b-cold/pages" -> {
                    releasePagesLatch.await(10, TimeUnit.SECONDS)
                    // True cold-book response: width=null, height=null (zero implicit archive unpacking).
                    json(
                        200,
                        """[
                            {"number":1,"width":null,"height":null,"sizeBytes":${portraitPng.size}},
                            {"number":2,"width":null,"height":null,"sizeBytes":${portraitPng.size}},
                            {"number":3,"width":null,"height":null,"sizeBytes":${portraitPng.size}},
                            {"number":4,"width":null,"height":null,"sizeBytes":${portraitPng.size}},
                            {"number":5,"width":null,"height":null,"sizeBytes":${portraitPng.size}}
                        ]""",
                    )
                }
                req.path.startsWith("/api/v1/books/b-cold/pages/") -> {
                    val pageNum = req.path.substringAfterLast('/').toInt()
                    pageRequests.add(pageNum to req.query)
                    val resp = LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(portraitPng)
                    if (req.query.contains("eink=1")) {
                        resp.setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                        resp.setHeader("X-MA-Offload-Preset", "balanced")
                        resp.setHeader("X-MA-Orig-Size", "800x1200")
                    }
                    resp
                }
                req.path.endsWith("/read-progress") -> LocalTestHttpServer.Response(204, "No Content")
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=cold-${UUID.randomUUID()}; Path=/")
        writeEinkOffloadConfigPref(app, EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED))

        val session = ReaderPreferences.Session(origin, false)
        val intent = Intent(app, NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", false)
            .putExtra("sessionKey", session.key)
            .putExtra("seriesId", "s-cold")
            .putExtra("bookId", "b-cold")
            .putExtra("page", 1)
            .putExtra("incognito", false)
            .putExtra("einkMode", true)

        try {
            Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
                val activity = controller.setup().get()
                val capsGetter = NativeReaderActivity::class.java.getDeclaredMethod("getOffloadCapabilities").apply { isAccessible = true }
                eventually({ "waiting for offload capabilities before releasing cold /pages" }) {
                    (capsGetter.invoke(activity) as? EinkOffloadCapabilities)?.isSupportedAndEnabled == true
                }
                releasePagesLatch.countDown()

                val rootView = fieldOf<FrameLayout>(activity, "root")
                eventually({ "spec=${viewerSpecOf(activity)}, requests=$pageRequests" }) {
                    layout(rootView, 600, 800)
                    val spec = viewerSpecOf(activity)
                    val inspected = fieldOf<Boolean>(activity, "inspectedWebtoon")
                    spec != null && spec.einkOffload != null && spec.doublePages && inspected
                }
                val spec = checkNotNull(viewerSpecOf(activity))
                assertTrue("600dp screen with SpreadCombineMode.AUTO must activate doublePages=true", spec.doublePages)
                assertEquals(SpreadCombineMode.AUTO, configOf(activity).spreadCombine)
                assertTrue("inspectWebtoon must have completed", fieldOf<Boolean>(activity, "inspectedWebtoon"))

                val rawRequests = pageRequests.filter { (_, q) -> !q.contains("eink=1") }
                assertTrue("Cold book with active offload MUST send strictly 0 raw non-eink requests, got: $rawRequests", rawRequests.isEmpty())

                val countsByPage = pageRequests.groupingBy { it.first }.eachCount()
                assertEquals("Page 1 must be fetched exactly once (no 2x raw+offload fetch): $pageRequests", 1, countsByPage[1])
                assertEquals("Page 2 must be fetched exactly once: $pageRequests", 1, countsByPage[2])
                for ((p, count) in countsByPage) {
                    assertEquals("Page $p must be fetched at most once: $pageRequests", 1, count)
                }

                val loadedPages = pagesOf(activity)
                assertEquals("Page 1 size must be backfilled from X-MA-Orig-Size", PageSize(800, 1200), loadedPages[0].size)
                assertEquals("Page 2 size must be backfilled from X-MA-Orig-Size", PageSize(800, 1200), loadedPages[1].size)
                assertEquals("Page 3 size must be backfilled via offload detectWebtoon/prefetch", PageSize(800, 1200), loadedPages[2].size)
            }
        } finally {
            releasePagesLatch.countDown()
            server.close()
        }
    }

    @Test
    fun coldBookDualPageSplitAndProbeNeighborsAndWebtoonSendZeroRawRequestsAndBackfillOrigSize() {
        val portraitPng = pngWithMargins(width = 400, height = 600, marginPx = 0, coreColor = AndroidColor.WHITE)
        val widePng = pngWithMargins(width = 800, height = 400, marginPx = 0, coreColor = AndroidColor.WHITE)
        val requests = CopyOnWriteArrayList<Pair<String, String>>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-cold-split","roles":["USER"]}""")
                req.path.startsWith("/api/v1/books/") -> {
                    requests.add(req.path to req.query)
                    val isWide = req.path.contains("/b-wide/")
                    val bytes = if (isWide) widePng else portraitPng
                    val origHeader = if (isWide) "800x400" else "400x600"
                    val resp = LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(bytes)
                    if (req.query.contains("eink=1")) {
                        resp.setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                        resp.setHeader("X-MA-Offload-Preset", "balanced")
                        resp.setHeader("X-MA-Orig-Size", origHeader)
                    }
                    resp
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=coldsplit-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val offloadSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            capabilities = enabledCaps,
        )

        try {
            // Case A: PagerViewer cold portrait pages with dualPageSplit=true -> 1 eink=1 per page, 0 raw, probeNeighbors uses eink=1
            run {
                requests.clear()
                val controller = Robolectric.buildActivity(Activity::class.java).setup()
                val activity = controller.get()
                val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
                val book = ReaderBook("b-port", "s1", "Portrait Cold", "1", 2)
                val pages = listOf(ReaderPage(1, initialSize = null), ReaderPage(2, initialSize = null))
                val viewer = PagerViewer(
                    context = activity,
                    scope = scope,
                    store = store,
                    book = book,
                    pages = pages,
                    spec = baseViewerSpec(
                        mode = ReadingMode.RIGHT_TO_LEFT,
                        einkMode = true,
                        dualPageSplit = true,
                        einkOffload = offloadSpec,
                    ),
                    events = RecordingEvents(),
                    start = 1,
                )
                try {
                    activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
                    layout(viewer.view, 600, 800)
                    eventually({ "requests=$requests, p1=${pages[0].size}, p2=${pages[1].size}" }) {
                        layout(viewer.view, 600, 800)
                        pages[0].size == PageSize(400, 600) && pages[1].size == PageSize(400, 600)
                    }
                    val rawReqs = requests.filter { (_, q) -> !q.contains("eink=1") }
                    assertTrue("PagerViewer dualPageSplit cold book must emit 0 raw requests, got: $rawReqs", rawReqs.isEmpty())
                    val page1Count = requests.count { (p, _) -> p.endsWith("/pages/1") }
                    assertEquals("Cold single portrait page must emit exactly 1 request: $requests", 1, page1Count)
                } finally {
                    scope.cancel()
                    viewer.recycle()
                    controller.destroy()
                }
            }

            // Case B: PagerViewer cold wide page with dualPageSplit=true -> initial eink=1 discovers wide, repages to part=right, 0 raw
            run {
                requests.clear()
                val controller = Robolectric.buildActivity(Activity::class.java).setup()
                val activity = controller.get()
                val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
                val book = ReaderBook("b-wide", "s1", "Wide Cold", "1", 1)
                val pages = listOf(ReaderPage(1, initialSize = null))
                val viewer = PagerViewer(
                    context = activity,
                    scope = scope,
                    store = store,
                    book = book,
                    pages = pages,
                    spec = baseViewerSpec(
                        mode = ReadingMode.RIGHT_TO_LEFT,
                        einkMode = true,
                        dualPageSplit = true,
                        einkOffload = offloadSpec,
                    ),
                    events = RecordingEvents(),
                    start = 1,
                )
                try {
                    activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
                    layout(viewer.view, 600, 800)
                    eventually({ "requests=$requests, p1=${pages[0].size}" }) {
                        layout(viewer.view, 600, 800)
                        pages[0].size == PageSize(800, 400) && requests.any { (_, q) -> q.contains("part=right") }
                    }
                    val rawReqs = requests.filter { (_, q) -> !q.contains("eink=1") }
                    assertTrue("Wide cold page split must emit 0 raw requests, got: $rawReqs", rawReqs.isEmpty())
                } finally {
                    scope.cancel()
                    viewer.recycle()
                    controller.destroy()
                }
            }

            // Case C: WebtoonViewer cold portrait page with dualPageSplit=true -> 1 eink=1 request, 0 raw, backfills page.size
            run {
                requests.clear()
                val controller = Robolectric.buildActivity(Activity::class.java).setup()
                val activity = controller.get()
                val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
                val book = ReaderBook("b-wt-port", "s1", "WT Portrait Cold", "1", 1)
                val pages = listOf(ReaderPage(1, initialSize = null))
                val viewer = WebtoonViewer(
                    context = activity,
                    scope = scope,
                    store = store,
                    book = book,
                    pages = pages,
                    spec = baseViewerSpec(
                        mode = ReadingMode.WEBTOON,
                        einkMode = true,
                        dualPageSplit = true,
                        einkOffload = offloadSpec,
                    ),
                    events = RecordingEvents(),
                    start = 1,
                )
                try {
                    activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
                    layout(viewer.view, 600, 800)
                    eventually({ "requests=$requests, p1=${pages[0].size}" }) {
                        layout(viewer.view, 600, 800)
                        val holder = webtoonHolderAt(viewer, 1)
                        holder != null && holderReady(holder) && pages[0].size == PageSize(400, 600)
                    }
                    val rawReqs = requests.filter { (_, q) -> !q.contains("eink=1") }
                    assertTrue("WebtoonViewer cold page must emit 0 raw requests, got: $rawReqs", rawReqs.isEmpty())
                    assertEquals("WebtoonViewer cold portrait page must emit exactly 1 request: $requests", 1, requests.size)
                } finally {
                    scope.cancel()
                    viewer.recycle()
                    controller.destroy()
                }
            }
        } finally {
            store.close()
            server.close()
        }
    }

    @Test
    fun einkDarkModeBarsJumpOverlaysAndDisabledBubbleStayPureBlackAndWhiteWithZeroAlpha() {
        var scene by mutableStateOf("chrome")
        val cropBmp = Bitmap.createBitmap(80, 60, Bitmap.Config.ARGB_8888).apply { eraseColor(AndroidColor.WHITE) }
        val bubble = BubbleCandidate(40f, 80f, 80f, 60f, 0.92f, BubbleKind.NORMAL_LIGHT)
        val sourceDp = android.graphics.RectF(40f, 80f, 120f, 140f)
        val scale = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 80f,
            cropHeight = 60f,
            contentScale = 1f,
            viewportWidthDp = 600f,
            viewportHeightDp = 800f,
            density = 1f,
        )
        val placement = BubbleGeometry.chooseBubblePopupPlacement(sourceDp, scale.cardWidthDp, scale.cardHeightDp, 600f, 800f)
        val popupState = BubblePopupState(
            sessionId = 1L,
            slotKey = BubblePageSlotKey("b1", 1, PageHalf.FULL, false, 0, 600, 800),
            bubbles = listOf(bubble),
            currentIndex = 0,
            localOnly = false,
            triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
            activeZoom = 0f,
            sourceRectDp = sourceDp,
            scaleResult = scale,
            placementResult = placement,
            cropBitmap = cropBmp,
        )

        try {
            compose.setContent {
                ReaderTheme(einkMode = true, einkDarkMode = true, einkHighContrastMono = true) {
                    Box(Modifier.size(600.dp, 800.dp).background(Color.Black)) {
                        when (scene) {
                            "chrome" -> {
                                ReaderTopBar(
                                    visible = true,
                                    seriesTitle = "黑夜测试系列",
                                    bookTitle = "第 1 卷",
                                    incognito = false,
                                    onBack = {},
                                    onWeb = null,
                                    modifier = Modifier.align(Alignment.TopCenter),
                                )
                                VerticalChapterNavigator(
                                    page = 3,
                                    total = 20,
                                    canPrevious = true,
                                    canNext = true,
                                    onSeek = {},
                                    onVolume = {},
                                    modifier = Modifier.align(Alignment.CenterEnd).height(260.dp),
                                )
                                Column(Modifier.align(Alignment.BottomCenter)) {
                                    ReaderBottomBar(
                                        cropBorders = true,
                                        onMode = {},
                                        onOrientation = {},
                                        onCrop = {},
                                        onSettings = {},
                                        bubbleEnabled = true,
                                        onToggleBubble = {},
                                    )
                                }
                            }
                            "jump" -> {
                                ReaderPageJumpOverlay(page = 3, total = 20, onDismiss = {}, onSeek = {})
                            }
                            "tapzones" -> {
                                ReaderTapZonesOverlay(
                                    visible = true,
                                    layout = TapLayout.DEFAULT,
                                    invert = TapInvert.NONE,
                                    onDismiss = {},
                                )
                            }
                            "epub" -> {
                                ReaderEpubUnsupportedCard(
                                    notice = EpubUnsupportedUiState(
                                        code = EpubUnsupportedCode.REFLOW,
                                        bookTitle = "文字版测试.epub",
                                        canDownload = true,
                                        nextBookTitle = "第 2 卷",
                                    ),
                                    onBack = {},
                                    onSkipNextVolume = {},
                                    onDownloadOrOpenEpub = {},
                                    modifier = Modifier.align(Alignment.Center),
                                )
                            }
                            "bubble_card" -> {
                                ReaderBubbleMagnifierOverlay(
                                    state = popupState,
                                    onDismiss = {},
                                    onStepPrevious = {},
                                    onStepNext = {},
                                    onToggleZoom = {},
                                    onBackdropTap = {},
                                    einkMode = true,
                                )
                            }
                            "settings_bubble_disabled" -> {
                                ReaderSettingsSheet(
                                    config = ReaderConfigSnapshot(),
                                    effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                                    fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                                    controls = ReaderSettingControls(false, {}, { false }, false, {}, {}, { _, _, _ -> }, { _, _ -> }),
                                    selectedTab = 1,
                                    onTabChange = {},
                                    onDismiss = {},
                                    bubbleUnavailableReason = "当前设备内存不足，气泡放大已禁用",
                                    onBubbleConfigChange = {},
                                )
                            }
                        }
                    }
                }
            }
            compose.waitForIdle()

            // 1. ReaderAppBars (TopBar + BottomBar active bubble + VerticalChapterNavigator) in dark mode
            val chromeShot = screenshot("eink-dark-chrome-bars-and-vertical-nav")
            compose.onRoot().captureRoboImage(chromeShot)
            assertStrictMonochromeScreenshot(chromeShot, 600, 800, excludeSmallIconGlyphs = true)
            val chromeBmp = requireNotNull(BitmapFactory.decodeFile(chromeShot.absolutePath))
            try {
                // Top bar & bottom bar surfaces must be pure black (zero white flash)
                assertEquals(AndroidColor.BLACK, chromeBmp.getPixel(590, 10))
                assertEquals(AndroidColor.BLACK, chromeBmp.getPixel(590, 790))
                // Top bar divider (y=60) and bottom bar divider (y=743..744) must be pure white on black
                assertTrue(
                    "TopBar HorizontalDivider must be pure white in dark mode",
                    (58..63).any { y -> chromeBmp.getPixel(300, y) == AndroidColor.WHITE },
                )
                assertTrue(
                    "BottomBar HorizontalDivider must be pure white in dark mode",
                    (741..746).any { y -> chromeBmp.getPixel(300, y) == AndroidColor.WHITE },
                )
                // Active bubble icon button must render inverted white tile with black glyph (not black-on-black!)
                val bubbleBounds = compose.onNodeWithContentDescription("气泡放大").fetchSemanticsNode().boundsInRoot
                var whiteInBubble = 0
                var blackInBubble = 0
                for (y in floor(bubbleBounds.top).toInt() until ceil(bubbleBounds.bottom).toInt()) {
                    for (x in floor(bubbleBounds.left).toInt() until ceil(bubbleBounds.right).toInt()) {
                        when (chromeBmp.getPixel(x, y)) {
                            AndroidColor.WHITE -> whiteInBubble++
                            AndroidColor.BLACK -> blackInBubble++
                        }
                    }
                }
                assertTrue("Active bubble box must have white fill in dark mode (white=$whiteInBubble)", whiteInBubble >= 250)
                assertTrue("Active bubble box must have black icon pixels in dark mode (black=$blackInBubble)", blackInBubble >= 40)

                // VerticalChapterNavigator surface must be pure black (not hardcoded white card) with white text
                val navLabelBounds = compose.onNodeWithText("3/20").fetchSemanticsNode().boundsInRoot
                assertReadableOnBg(chromeBmp, navLabelBounds, AndroidColor.BLACK, "VerticalChapterNavigator 3/20")
                assertEquals(
                    "VerticalChapterNavigator Surface must be pure black in dark mode",
                    AndroidColor.BLACK,
                    chromeBmp.getPixel((navLabelBounds.left - 2f).toInt().coerceIn(0, 599), navLabelBounds.top.toInt().coerceIn(0, 799)),
                )
            } finally {
                chromeBmp.recycle()
            }

            // Verify Modifier.einkControlIndication draws pure white press outline in dark mode
            compose.onNodeWithContentDescription("阅读模式").performTouchInput { down(center) }
            compose.waitForIdle()
            val pressedShot = screenshot("eink-dark-control-indication-pressed")
            compose.onRoot().captureRoboImage(pressedShot)
            assertStrictMonochromeScreenshot(pressedShot, 600, 800, excludeSmallIconGlyphs = true)
            val pressedBmp = requireNotNull(BitmapFactory.decodeFile(pressedShot.absolutePath))
            val idleBmp = requireNotNull(BitmapFactory.decodeFile(chromeShot.absolutePath))
            try {
                var newWhitePixels = 0
                for (y in 740 until 800) {
                    for (x in 0 until 200) {
                        val before = idleBmp.getPixel(x, y)
                        val after = pressedBmp.getPixel(x, y)
                        if (before != after && after == AndroidColor.WHITE) {
                            newWhitePixels++
                        }
                    }
                }
                assertTrue(
                    "einkControlIndication in dark mode must draw pure white press border (got $newWhitePixels new white px)",
                    newWhitePixels >= 100,
                )
            } finally {
                idleBmp.recycle()
                pressedBmp.recycle()
            }
            compose.onNodeWithContentDescription("阅读模式").performTouchInput { cancel() }
            compose.waitForIdle()

            // 2. ReaderPageJumpOverlay in dark mode: zero full-screen white flash, white border & text on black
            compose.runOnIdle { scene = "jump" }
            compose.waitForIdle()
            val jumpShot = screenshot("eink-dark-page-jump")
            compose.onRoot().captureRoboImage(jumpShot)
            assertStrictMonochromeScreenshot(jumpShot, 600, 800)
            val jumpBmp = requireNotNull(BitmapFactory.decodeFile(jumpShot.absolutePath))
            try {
                assertEquals("Page jump backdrop must be pure black (zero white flash)", AndroidColor.BLACK, jumpBmp.getPixel(8, 8))
                assertReadableOnBg(jumpBmp, compose.onNodeWithText("跳转页码").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "跳转页码")
                assertReadableOnBg(jumpBmp, compose.onNodeWithText("确认").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "确认")
            } finally {
                jumpBmp.recycle()
            }

            // 3. ReaderTapZonesOverlay in dark mode: pure black fill + pure white borders & labels (zero white flash)
            compose.runOnIdle { scene = "tapzones" }
            compose.waitForIdle()
            val tapShot = screenshot("eink-dark-tap-zones")
            compose.onRoot().captureRoboImage(tapShot)
            val canvasLabelRects = TapLayout.DEFAULT.normalizedRegions(TapInvert.NONE, rtl = false).map { (r, _) ->
                val cx = ((r.left + r.right) * 0.5f * 600f).toInt()
                val cy = ((r.top + r.bottom) * 0.5f * 800f).toInt()
                Rect((cx - 32).coerceIn(0, 600), (cy - 14).coerceIn(0, 800), (cx + 32).coerceIn(0, 600), (cy + 14).coerceIn(0, 800))
            }
            assertStrictMonochromeScreenshot(tapShot, 600, 800, extraExcludedRects = canvasLabelRects)
            val tapBmp = requireNotNull(BitmapFactory.decodeFile(tapShot.absolutePath))
            try {
                assertEquals("Tap zone fill must be pure black in dark mode", AndroidColor.BLACK, tapBmp.getPixel(20, 20))
                assertEquals("Tap zone border must be pure white in dark mode", AndroidColor.WHITE, tapBmp.getPixel(0, 200))
            } finally {
                tapBmp.recycle()
            }

            // 4. ReaderEpubUnsupportedCard in dark mode: black card, white border, white primary button w/ black text
            compose.runOnIdle { scene = "epub" }
            compose.waitForIdle()
            val epubShot = screenshot("eink-dark-epub-card")
            compose.onRoot().captureRoboImage(epubShot)
            val epubTitleBounds = compose.onNodeWithText("文字排版型 EPUB").fetchSemanticsNode().boundsInRoot
            val epubIconRect = Rect(
                ((epubTitleBounds.left + epubTitleBounds.right) / 2f - 16f).toInt().coerceIn(0, 600),
                (epubTitleBounds.top - 40f).toInt().coerceIn(0, 800),
                ((epubTitleBounds.left + epubTitleBounds.right) / 2f + 16f).toInt().coerceIn(0, 600),
                epubTitleBounds.top.toInt().coerceIn(0, 800),
            )
            assertStrictMonochromeScreenshot(epubShot, 600, 800, extraExcludedRects = listOf(epubIconRect))
            val epubBmp = requireNotNull(BitmapFactory.decodeFile(epubShot.absolutePath))
            try {
                assertReadableOnBg(epubBmp, epubTitleBounds, AndroidColor.BLACK, "EPUB title")
                assertReadableOnBg(epubBmp, compose.onNodeWithText("跳过此卷，阅读下一卷").fetchSemanticsNode().boundsInRoot, AndroidColor.WHITE, "EPUB primary skip")
                assertReadableOnBg(epubBmp, compose.onNodeWithText("下载 / 外部打开 EPUB").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "EPUB outlined download")
                assertReadableOnBg(epubBmp, compose.onNodeWithText("返回详情页").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "EPUB outlined back")
            } finally {
                epubBmp.recycle()
            }

            // 5. ReaderBubbleMagnifierOverlay (Sibling Sweep) in dark mode: pure black card, white border/text, zero grey
            compose.runOnIdle { scene = "bubble_card" }
            compose.waitForIdle()
            val bubbleCardShot = screenshot("eink-dark-bubble-card")
            compose.onRoot().captureRoboImage(bubbleCardShot)
            assertStrictMonochromeScreenshot(bubbleCardShot, 600, 800, excludeSmallIconGlyphs = true)
            val bubbleCardBmp = requireNotNull(BitmapFactory.decodeFile(bubbleCardShot.absolutePath))
            try {
                assertReadableOnBg(bubbleCardBmp, compose.onNodeWithTag("bubble_magnifier_counter").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "bubble counter")
                assertReadableOnBg(bubbleCardBmp, compose.onNodeWithTag("bubble_magnifier_zoom_toggle").fetchSemanticsNode().boundsInRoot, AndroidColor.BLACK, "bubble zoom chip")
            } finally {
                bubbleCardBmp.recycle()
            }

            // 6. ReaderSettingsSheet disabled bubble row in dark mode: ZERO Modifier.alpha(0.45f) grey pixels!
            compose.runOnIdle { scene = "settings_bubble_disabled" }
            compose.waitForIdle()
            var foundBubble = false
            repeat(10) {
                if (compose.onAllNodesWithText("气泡点击放大").fetchSemanticsNodes().isNotEmpty()) {
                    foundBubble = true
                    return@repeat
                }
                compose.onNodeWithText("下一页").assertIsEnabled().performClick()
                compose.waitForIdle()
            }
            assertTrue("Expected disabled 气泡点击放大 setting block", foundBubble)
            compose.onNodeWithText("当前设备内存不足，气泡放大已禁用").assertIsDisplayed()
            val badgeNode = compose.onAllNodesWithText("不可用", useUnmergedTree = true)
                .fetchSemanticsNodes()
                .first { it.boundsInRoot.left > 400f && it.boundsInRoot.width > 0f }
            val disabledBubbleShot = screenshot("eink-dark-settings-bubble-disabled")
            compose.onRoot().captureRoboImage(disabledBubbleShot)
            // Exclude only the inner 1-character "开"/"关" glyph inside Role.Switch rows (whose Semantics are cleared);
            // the 1px borders of every switch and the "不可用" badge remain 100% asserted for pure #FFFFFF (zero alpha(0.45f)).
            val switchGlyphRects = ArrayList<Rect>()
            fun collectSwitchGlyphs(node: SemanticsNode) {
                if (SemanticsProperties.ToggleableState in node.config) {
                    val b = node.boundsInRoot
                    val r = Rect(
                        (ceil(b.right).toInt() - 34).coerceIn(0, 600),
                        (floor(b.top).toInt() + 6).coerceIn(0, 800),
                        (ceil(b.right).toInt() - 6).coerceIn(0, 600),
                        (ceil(b.bottom).toInt() - 6).coerceIn(0, 800),
                    )
                    if (!r.isEmpty) switchGlyphRects.add(r)
                }
                for (child in node.children) collectSwitchGlyphs(child)
            }
            collectSwitchGlyphs(compose.onRoot(useUnmergedTree = true).fetchSemanticsNode())
            assertStrictMonochromeScreenshot(disabledBubbleShot, 600, 800, extraExcludedRects = switchGlyphRects)
            val disabledBmp = requireNotNull(BitmapFactory.decodeFile(disabledBubbleShot.absolutePath))
            try {
                val badgeBounds = badgeNode.boundsInRoot
                val topY = floor(badgeBounds.top).toInt().coerceIn(0, 799)
                val midX = ((badgeBounds.left + badgeBounds.right) * 0.5f).toInt().coerceIn(0, 599)
                assertTrue(
                    "Disabled bubble badge top border must be pure #FFFFFF (zero Modifier.alpha(0.45f))",
                    ((topY - 8).coerceAtLeast(0)..(topY + 2).coerceAtMost(799))
                        .any { y -> disabledBmp.getPixel(midX, y) == AndroidColor.WHITE },
                )
            } finally {
                disabledBmp.recycle()
            }
        } finally {
            cropBmp.recycle()
        }
    }
}
