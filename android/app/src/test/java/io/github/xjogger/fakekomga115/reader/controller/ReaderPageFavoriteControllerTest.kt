package io.github.xjogger.fakekomga115.reader.controller

import android.app.Activity
import android.content.ComponentName
import android.content.Context
import android.graphics.Color
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.viewpager2.widget.ViewPager2
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.BookPageFavoriteItem
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.reader.ui.ReaderTopBar
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionAppearance
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionInfo
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.createReaderViewer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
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
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w360dp-h640dp-mdpi")
class ReaderPageFavoriteControllerTest {
    @get:Rule(order = 0)
    val registerTestActivity = object : ExternalResource() {
        override fun before() {
            val app = RuntimeEnvironment.getApplication()
            shadowOf(app.packageManager).addActivityIfNotPresent(
                ComponentName(app, ComponentActivity::class.java),
            )
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @get:Rule(order = 2)
    val temporary = TemporaryFolder()

    private lateinit var origin: ServerOrigin
    private lateinit var scope: CoroutineScope

    @Before
    fun setUp() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppStrings.resetForTest()
        PlatformCookieStore.clearAll()
        origin = ServerOrigin.parse("https://favorites.example.com")
        scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    }

    @After
    fun tearDown() {
        scope.cancel()
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppStrings.resetForTest()
        PlatformCookieStore.clearAll()
    }

    @Test
    fun restApiListAddAndRemoveSendOriginAndUserHeadersAndParsePayload() = runBlocking {
        val captured = CopyOnWriteArrayList<RecordedHttpCall>()
        val api = createIdentifiedApi { req ->
            val rawBody = req.body?.let { body -> Buffer().apply { body.writeTo(this) }.readUtf8() }.orEmpty()
            captured.add(
                RecordedHttpCall(
                    method = req.method,
                    path = req.url.encodedPath,
                    origin = req.header("Origin"),
                    userId = req.header("X-FK115-User-Id"),
                    body = rawBody,
                ),
            )
            when {
                req.method == "GET" && req.url.encodedPath == "/api/v1/books/book%2F1/page-favorites" -> response(
                    req,
                    200,
                    """{"bookId":"book/1","items":[{"id":"0HAAA00000001","pageNumber":3},{"id":"bad","pageNumber":0},{"id":"0HAAA00000002","pageNumber":12}]}""",
                )
                req.method == "POST" && req.url.encodedPath == "/api/v1/books/book%2F1/page-favorites" -> response(
                    req,
                    201,
                    """{"id":"0HAAA00000012","pageNumber":12}""",
                )
                req.method == "DELETE" && req.url.encodedPath == "/api/v1/books/book%2F1/page-favorites/12" -> response(
                    req,
                    204,
                    "",
                )
                else -> response(req, 404, """{"code":"NOT_FOUND"}""")
            }
        }

        val listed = api.listBookPageFavorites("book/1")
        assertEquals(
            listOf(BookPageFavoriteItem("0HAAA00000001", 3), BookPageFavoriteItem("0HAAA00000002", 12)),
            listed,
        )

        val added = api.addBookPageFavorite("book/1", 12)
        assertEquals(BookPageFavoriteItem("0HAAA00000012", 12), added)

        api.removeBookPageFavorite("book/1", 12)

        assertEquals(3, captured.size)
        assertEquals("GET", captured[0].method)
        assertEquals("user-fav-1", captured[0].userId)

        assertEquals("POST", captured[1].method)
        assertEquals(origin.url, captured[1].origin)
        assertEquals("user-fav-1", captured[1].userId)
        assertEquals(12, JSONObject(captured[1].body).getInt("pageNumber"))

        assertEquals("DELETE", captured[2].method)
        assertEquals("/api/v1/books/book%2F1/page-favorites/12", captured[2].path)
        assertEquals("Bodyless DELETE must still include same-origin Origin header for CSRF", origin.url, captured[2].origin)
        assertEquals("user-fav-1", captured[2].userId)
    }

    @Test
    fun pagerViewerCurrentVisiblePagesMapsSingleDoubleLtrRtlSplitAndWebtoonAccurately() {
        val portraitPages = (1..4).map { ReaderPage(it, PageSize(800, 1200)) }

        withViewer(ReadingMode.LEFT_TO_RIGHT, portraitPages, doublePages = false) { viewer ->
            assertEquals(listOf(1), viewer.currentVisiblePages)
            viewer.seek(3)
            layoutViewer(viewer.view)
            assertEquals(listOf(3), viewer.currentVisiblePages)
        }

        withViewer(ReadingMode.LEFT_TO_RIGHT, portraitPages, doublePages = true, shiftDoublePages = true) { viewer ->
            assertEquals(listOf(1), viewer.currentVisiblePages)
            viewer.seek(2)
            layoutViewer(viewer.view)
            assertEquals(listOf(2, 3), viewer.currentVisiblePages)
        }

        withViewer(ReadingMode.RIGHT_TO_LEFT, portraitPages, doublePages = true, shiftDoublePages = true) { viewer ->
            assertEquals(listOf(1), viewer.currentVisiblePages)
            viewer.seek(2)
            layoutViewer(viewer.view)
            assertEquals(listOf(3, 2), viewer.currentVisiblePages)
            val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
            assertEquals(2, pager.currentItem)
        }

        val widePages = listOf(ReaderPage(1, PageSize(1800, 1000)), ReaderPage(2, PageSize(800, 1200)))
        withViewer(ReadingMode.RIGHT_TO_LEFT, widePages, dualPageSplit = true) { viewer ->
            assertEquals(listOf(1), viewer.currentVisiblePages)
            viewer.move(true)
            layoutViewer(viewer.view)
            assertEquals(listOf(1), viewer.currentVisiblePages)
        }

        withViewer(ReadingMode.WEBTOON, portraitPages, startPage = 2) { viewer ->
            assertEquals(listOf(2), viewer.currentVisiblePages)
        }
    }

    @Test
    fun loadForBookPopulatesStateCancelsStaleBookAndIgnoresLegacy404AndIncognito() {
        val bookAStarted = CountDownLatch(1)
        val releaseBookA = CountDownLatch(1)
        val calls = AtomicInteger(0)
        val api = createIdentifiedApi { req ->
            calls.incrementAndGet()
            when (req.url.encodedPath) {
                "/api/v1/books/book-a/page-favorites" -> {
                    bookAStarted.countDown()
                    releaseBookA.await(3, TimeUnit.SECONDS)
                    response(req, 200, """{"bookId":"book-a","items":[{"id":"a2","pageNumber":2}]}""")
                }
                "/api/v1/books/book-b/page-favorites" -> response(
                    req,
                    200,
                    """{"bookId":"book-b","items":[{"id":"b7","pageNumber":7}]}""",
                )
                else -> response(req, 404, """{"code":"NOT_FOUND"}""")
            }
        }
        val toasts = CopyOnWriteArrayList<String>()
        val controller = ReaderPageFavoriteController(scope, { api }, { false }, { true }, toasts::add)

        controller.loadForBook("book-a")
        assertTrue(bookAStarted.await(3, TimeUnit.SECONDS))
        controller.loadForBook("book-b")
        awaitCondition { controller.favoritedPages == setOf(7) }
        releaseBookA.countDown()
        shadowOf(Looper.getMainLooper()).idleFor(50, TimeUnit.MILLISECONDS)
        assertEquals("book-b", controller.activeBookId)
        assertEquals(setOf(7), controller.favoritedPages)
        assertTrue(controller.isAnyFavorited(listOf(8, 7)))
        assertFalse(controller.isAnyFavorited(listOf(2)))

        controller.loadForBook("book-legacy")
        awaitCondition { calls.get() >= 3 }
        shadowOf(Looper.getMainLooper()).idleFor(50, TimeUnit.MILLISECONDS)
        assertEquals(emptySet<Int>(), controller.favoritedPages)
        assertTrue("Legacy 404 on load must stay silent", toasts.isEmpty())

        val callsBeforeIncognito = calls.get()
        val incognitoController = ReaderPageFavoriteController(scope, { api }, { true }, { true }, toasts::add)
        incognitoController.loadForBook("book-b")
        incognitoController.onStarClick("book-b", listOf(7))
        incognitoController.togglePage("book-b", 7)
        shadowOf(Looper.getMainLooper()).idleFor(50, TimeUnit.MILLISECONDS)
        assertEquals(callsBeforeIncognito, calls.get())
        assertTrue(incognitoController.favoritedPages.isEmpty())
    }

    @Test
    fun singlePageToggleDeduplicatesConcurrentClicksAndHandles404AndApiErrors() {
        val postEntered = CountDownLatch(1)
        val releasePost = CountDownLatch(1)
        val postCount = AtomicInteger(0)
        val deleteCount = AtomicInteger(0)
        var mode = "ok"

        val api = createIdentifiedApi { req ->
            when {
                req.method == "POST" && req.url.encodedPath == "/api/v1/books/book-1/page-favorites" -> {
                    val body = Buffer().apply { requireNotNull(req.body).writeTo(this) }.readUtf8()
                    val pageNum = JSONObject(body).getInt("pageNumber")
                    when (mode) {
                        "block_once" -> {
                            postCount.incrementAndGet()
                            postEntered.countDown()
                            releasePost.await(3, TimeUnit.SECONDS)
                            response(req, 201, """{"id":"f-$pageNum","pageNumber":$pageNum}""")
                        }
                        "legacy_404" -> response(req, 404, """{"code":"NOT_FOUND"}""")
                        "too_large" -> response(req, 413, """{"code":"PAGE_TOO_LARGE","message":"too large"}""")
                        else -> {
                            postCount.incrementAndGet()
                            response(req, 201, """{"id":"f-$pageNum","pageNumber":$pageNum}""")
                        }
                    }
                }
                req.method == "DELETE" && req.url.encodedPath == "/api/v1/books/book-1/page-favorites/5" -> {
                    deleteCount.incrementAndGet()
                    response(req, 204, "")
                }
                else -> response(req, 404, "{}")
            }
        }
        val toasts = CopyOnWriteArrayList<String>()
        val controller = ReaderPageFavoriteController(scope, { api }, { false }, { true }, toasts::add)

        mode = "block_once"
        controller.onStarClick("book-1", listOf(5))
        assertTrue(postEntered.await(3, TimeUnit.SECONDS))
        assertTrue(5 in controller.busyPages)
        controller.onStarClick("book-1", listOf(5))
        releasePost.countDown()
        awaitCondition { 5 in controller.favoritedPages && 5 !in controller.busyPages }
        assertEquals(1, postCount.get())
        assertEquals("已收藏第 5 页", toasts.last())

        mode = "ok"
        controller.onStarClick("book-1", listOf(5))
        awaitCondition { 5 !in controller.favoritedPages && 5 !in controller.busyPages }
        assertEquals(1, deleteCount.get())
        assertEquals("已取消第 5 页收藏", toasts.last())

        mode = "legacy_404"
        controller.onStarClick("book-1", listOf(6))
        awaitCondition { toasts.lastOrNull() == "当前服务端版本暂不支持单页收藏" }
        assertFalse(6 in controller.favoritedPages)
        assertTrue(controller.busyPages.isEmpty())

        AppStrings.setLanguage(RuntimeEnvironment.getApplication(), "en")
        controller.onStarClick("book-1", listOf(6))
        awaitCondition { toasts.lastOrNull() == "Current server version does not support page favorites" }

        mode = "too_large"
        controller.onStarClick("book-1", listOf(6))
        awaitCondition { toasts.lastOrNull() == "The requested page image exceeds the maximum safe size limit." }
        assertFalse(6 in controller.favoritedPages)
        assertTrue(controller.busyPages.isEmpty())
    }

    @Test
    fun doublePageStarClickOpensChooserAndSelectSpreadPageTogglesChosenPage() {
        val writeCount = AtomicInteger(0)
        val api = createIdentifiedApi { req ->
            when {
                req.method == "POST" -> {
                    writeCount.incrementAndGet()
                    val body = Buffer().apply { requireNotNull(req.body).writeTo(this) }.readUtf8()
                    val pageNum = JSONObject(body).getInt("pageNumber")
                    response(req, 201, """{"id":"f-$pageNum","pageNumber":$pageNum}""")
                }
                req.method == "DELETE" -> {
                    writeCount.incrementAndGet()
                    response(req, 204, "")
                }
                else -> response(req, 200, """{"bookId":"book-spread","items":[]}""")
            }
        }
        val toasts = CopyOnWriteArrayList<String>()
        val controller = ReaderPageFavoriteController(scope, { api }, { false }, { true }, toasts::add)
        controller.loadForBook("book-spread")

        controller.onStarClick("book-spread", listOf(3, 2))
        assertEquals(SpreadFavoriteTarget(leftPage = 3, rightPage = 2), controller.spreadChooserTarget)
        assertTrue(controller.hasChooserOpen)
        assertEquals(0, writeCount.get())

        controller.selectSpreadPage(3)
        assertNull(controller.spreadChooserTarget)
        awaitCondition { controller.favoritedPages == setOf(3) }
        assertEquals(1, writeCount.get())
        assertTrue(controller.isAnyFavorited(listOf(3, 2)))

        controller.onStarClick("book-spread", listOf(3, 2))
        controller.selectSpreadPage(3)
        awaitCondition { controller.favoritedPages.isEmpty() }
        assertEquals(2, writeCount.get())
    }

    @Test
    fun topBarAndSpreadSheetRenderInEinkAndStandardModesWithBilingualCopyAndIncognitoGuard() {
        val app = RuntimeEnvironment.getApplication()
        var einkMode by mutableStateOf(true)
        var incognito by mutableStateOf(false)
        var favoriteActive by mutableStateOf(false)
        var showSheet by mutableStateOf(false)
        val starClicks = AtomicInteger(0)
        val selectedPages = CopyOnWriteArrayList<Int>()

        compose.setContent {
            ReaderTheme(einkMode = einkMode) {
                ReaderTopBar(
                    visible = true,
                    seriesTitle = "Test Series",
                    bookTitle = "Vol 1",
                    incognito = incognito,
                    onBack = {},
                    onWeb = if (einkMode) null else ({}),
                    onPageActions = if (einkMode) null else ({}),
                    pageFavoriteActive = favoriteActive,
                    onTogglePageFavorite = { starClicks.incrementAndGet() },
                )
                if (showSheet) {
                    ReaderPageFavoriteSpreadSheet(
                        target = SpreadFavoriteTarget(leftPage = 3, rightPage = 2),
                        favoritedPages = setOf(2),
                        busyPages = emptySet(),
                        onDismiss = { showSheet = false },
                        onSelectPage = { selectedPages.add(it) },
                    )
                }
            }
        }
        compose.waitForIdle()

        // 1. E-Ink mode: top bar star active/inactive semantics and click
        compose.onNodeWithTag("reader_top_bar_page_favorite")
            .assertIsDisplayed()
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "未收藏"))
            .performClick()
        assertEquals(1, starClicks.get())

        compose.runOnIdle { favoriteActive = true }
        compose.waitForIdle()
        compose.onNodeWithTag("reader_top_bar_page_favorite")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "已收藏"))

        // 2. E-Ink spread chooser sheet (zh-CN and live en switch)
        compose.runOnIdle { showSheet = true }
        compose.waitForIdle()
        compose.onNodeWithText("收藏单页").assertIsDisplayed()
        compose.onNodeWithText("收藏左页（第 3 页）").assertIsDisplayed()
        compose.onNodeWithText("取消右页收藏（第 2 页）").assertIsDisplayed()

        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()
        compose.onNodeWithTag("reader_top_bar_page_favorite")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Favorited"))
        compose.onNodeWithText("Favorite Left Page (p.3)").assertIsDisplayed()
        compose.onNodeWithText("Unfavorite Right Page (p.2)").assertIsDisplayed()
        compose.onNodeWithTag("page_favorite_spread_left").performClick()
        compose.onNodeWithTag("page_favorite_spread_right").performClick()
        assertEquals(listOf(3, 2), selectedPages)

        // 3. Standard color mode: top bar + standard spread sheet
        compose.runOnIdle {
            AppStrings.setLanguage(app, "zh-CN")
            einkMode = false
        }
        compose.waitForIdle()
        compose.onNodeWithTag("reader_top_bar_page_favorite").assertIsDisplayed().performClick()
        assertEquals(2, starClicks.get())
        compose.onNodeWithTag("page_favorite_spread_left").assertIsDisplayed().performClick()
        assertEquals(listOf(3, 2, 3), selectedPages)

        // 4. Incognito mode hides top bar star even when callback is provided
        compose.runOnIdle {
            showSheet = false
            incognito = true
        }
        compose.waitForIdle()
        compose.onNodeWithTag("reader_top_bar_page_favorite").assertDoesNotExist()
    }

    private data class RecordedHttpCall(
        val method: String,
        val path: String,
        val origin: String?,
        val userId: String?,
        val body: String,
    )

    private fun createIdentifiedApi(handler: (Request) -> Response): ReaderApi {
        PlatformCookieStore.setCookie(origin.url, "fk115_session=fav-${UUID.randomUUID()}")
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            if (req.url.encodedPath == "/api/v1/users/me") {
                response(req, 200, """{"id":"user-fav-1"}""")
            } else {
                handler(req)
            }
        }.build()
        val api = ReaderApi(ReaderPreferences.Session(origin, false), foregroundClient = client)
        runBlocking { api.identify() }
        return api
    }

    private fun response(request: Request, code: Int, body: String): Response =
        Response.Builder()
            .request(request)
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message("Fixture")
            .body(body.toResponseBody())
            .build()

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs)
        while (System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idle()
            if (predicate()) return
            Thread.sleep(10)
        }
        shadowOf(Looper.getMainLooper()).idle()
        assertTrue("Timed out waiting for condition", predicate())
    }

    private fun withViewer(
        mode: ReadingMode,
        pages: List<ReaderPage>,
        doublePages: Boolean = false,
        shiftDoublePages: Boolean = false,
        dualPageSplit: Boolean = false,
        startPage: Int = 1,
        block: (io.github.xjogger.fakekomga115.reader.viewer.ReaderViewer) -> Unit,
    ) {
        val activityController = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = activityController.get()
        val viewerScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val store = ReaderPageStore(
            cacheDir = temporary.newFolder(),
            sessionCurrent = { true },
            fetchPage = { _, _, _ -> awaitCancellation() },
        )
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
        val spec = ViewerSpec(
            effectiveMode = mode,
            scaleType = ScaleType.FIT_SCREEN,
            zoomStart = ZoomStart.AUTOMATIC,
            landscapeZoom = false,
            navigateToPan = false,
            cropBorders = false,
            dualPageSplit = dualPageSplit,
            dualPageInvert = false,
            dualPageRotateToFit = false,
            dualPageRotateToFitInvert = false,
            doublePages = doublePages,
            shiftDoublePages = shiftDoublePages,
            webtoonSidePadding = 0,
            webtoonDoubleTapZoom = false,
            webtoonDisableZoomOut = false,
            pageTransitions = false,
            alwaysShowChapterTransition = false,
            autoBackground = false,
            einkMode = false,
        )
        val events = object : ViewerEvents {
            override val transitionAppearance = ChapterTransitionAppearance(Color.BLACK, false)
            override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
            override fun tap(x: Float, y: Float) = Unit
            override fun longPress(target: LongPressPageTarget) = Unit
            override fun toggleControls() = Unit
            override fun pageError(error: Throwable) = Unit
            override fun transition(forward: Boolean) = Unit
            override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol 1", null, forward)
            override fun pageBackgroundDetected(color: Int) = Unit
        }
        val viewer = createReaderViewer(activity, viewerScope, store, book, pages, spec, events, startPage)
        try {
            activity.setContentView(FrameLayout(activity).apply {
                addView(viewer.view, FrameLayout.LayoutParams(393, 720))
            })
            layoutViewer(viewer.view)
            block(viewer)
        } finally {
            viewerScope.cancel()
            viewer.recycle()
            store.close()
            activityController.destroy()
        }
    }

    private fun layoutViewer(view: View) {
        view.measure(
            View.MeasureSpec.makeMeasureSpec(393, View.MeasureSpec.EXACTLY),
            View.MeasureSpec.makeMeasureSpec(720, View.MeasureSpec.EXACTLY),
        )
        view.layout(0, 0, 393, 720)
        shadowOf(Looper.getMainLooper()).idle()
    }
}
