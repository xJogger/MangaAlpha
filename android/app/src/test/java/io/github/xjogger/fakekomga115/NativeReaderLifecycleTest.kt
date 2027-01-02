package io.github.xjogger.fakekomga115

import android.app.Activity
import android.content.ComponentCallbacks2
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.PointF
import android.graphics.RectF
import android.os.Bundle
import android.os.Looper
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import androidx.core.graphics.Insets
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.viewer.MangaColorFilterTest
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.ReaderTransitionView
import io.github.xjogger.fakekomga115.reader.viewer.ReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubblePageHit
import io.github.xjogger.fakekomga115.reader.viewer.ViewerFreeLoupeSample
import io.github.xjogger.fakekomga115.reader.bubble.BubbleCandidate
import io.github.xjogger.fakekomga115.reader.bubble.BubbleKind
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupPlacement
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupPlacementResult
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupScaleResult
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupState
import io.github.xjogger.fakekomga115.reader.bubble.BubbleSessionController
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.reader.controller.ReaderMagnifierHost
import io.github.xjogger.fakekomga115.reader.controller.ReaderMagnifierSessionController
import io.github.xjogger.fakekomga115.reader.controller.ReaderProgressConflictController
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsAndFilterController
import io.github.xjogger.fakekomga115.reader.ui.EinkReaderQuickSheetActions
import io.github.xjogger.fakekomga115.reader.ui.EinkReaderQuickSheetKind
import io.github.xjogger.fakekomga115.reader.data.LocalProgressSnapshot
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ProgressInstant
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.RemoteProgressConflictState
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Runnable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import java.util.concurrent.ConcurrentLinkedQueue
import kotlin.coroutines.CoroutineContext
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.reader.data.ProgressUpdate
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import org.json.JSONArray
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w393dp-h820dp-notnight-mdpi")
class NativeReaderLifecycleTest {
    private lateinit var server: LocalTestHttpServer
    private lateinit var origin: ServerOrigin
    private val usersMeCalls = AtomicInteger(0)
    private val readProgressProbeCalls = AtomicInteger(0)
    private var readProgressProbeGate: CountDownLatch? = null
    private var readProgressProbeResponse: LocalTestHttpServer.Response? = null
    private val parallelOpenLatch = CountDownLatch(4)
    private var enforceParallelOpen = false
    private var seriesReadingDirection: String? = "LEFT_TO_RIGHT"
    private var hasAdjacentVolumes = true

    @Before
    fun setUp() {
        ServerHttp.init(RuntimeEnvironment.getApplication())
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
        RuntimeEnvironment.getApplication()
            .getSharedPreferences("reader_progress_queue", Context.MODE_PRIVATE)
            .edit().clear().commit()
        usersMeCalls.set(0)
        readProgressProbeCalls.set(0)
        readProgressProbeGate = null
        readProgressProbeResponse = null
        enforceParallelOpen = false
        seriesReadingDirection = "LEFT_TO_RIGHT"
        hasAdjacentVolumes = true

        val samplePng = pngBytes(400, 800)
        server = LocalTestHttpServer { req ->
            if (enforceParallelOpen && req.path in setOf(
                    "/api/v1/books/b1",
                    "/api/v1/books/b1/pages",
                    "/api/v1/series/s1",
                    "/api/v1/client-settings/user/list",
                )
            ) {
                parallelOpenLatch.countDown()
                check(parallelOpenLatch.await(5, TimeUnit.SECONDS)) {
                    "Expected book/pages/series/settings to be fetched in parallel, stuck on ${req.path}"
                }
            }
            when {
                req.path == "/api/v1/users/me" -> {
                    usersMeCalls.incrementAndGet()
                    json(200, """{"id":"reader-life","roles":["USER"]}""")
                }
                req.path == "/api/v1/series/s1" -> {
                    val dirField = seriesReadingDirection?.let { ""","readingDirection":"$it"""" }.orEmpty()
                    json(
                        200,
                        """{"id":"s1","name":"测试系列","metadata":{"title":"测试系列"$dirField}}""",
                    ).setHeader("X-FK115-Reading-Direction-Explicit", "1")
                }
                req.path == "/api/v1/client-settings/user/list" -> json(200, """{}""")
                req.path == "/admin/api/me" -> json(404, """{"error":"NOT_FOUND"}""")
                req.path == "/api/v1/books/b1" -> json(
                    200,
                    """{"id":"b1","seriesId":"s1","name":"Vol01.cbz","metadata":{"title":"第一卷","number":"1"}}""",
                )
                req.path == "/api/v1/books/b1/pages" -> json(
                    200,
                    """[
                        {"number":1,"width":400,"height":800,"sizeBytes":${samplePng.size}},
                        {"number":2,"width":400,"height":800,"sizeBytes":${samplePng.size}},
                        {"number":3,"width":400,"height":800,"sizeBytes":${samplePng.size}}
                    ]""",
                )
                req.path == "/api/v1/books/b1/next" && hasAdjacentVolumes -> json(
                    200,
                    """{"id":"b2","seriesId":"s1","name":"Vol02.cbz","metadata":{"title":"第二卷","number":"2"}}""",
                )
                req.path == "/api/v1/books/b2" -> json(
                    200,
                    """{"id":"b2","seriesId":"s1","name":"Vol02.cbz","metadata":{"title":"第二卷","number":"2"}}""",
                )
                req.path == "/api/v1/books/b2/pages" -> json(
                    200,
                    """[{"number":1,"width":400,"height":800,"sizeBytes":${samplePng.size}}]""",
                )
                req.path.startsWith("/api/v1/books/") && req.path.contains("/pages/") ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(samplePng)
                req.path.endsWith("/read-progress") && req.method == "GET" -> {
                    readProgressProbeCalls.incrementAndGet()
                    readProgressProbeGate?.await(5, TimeUnit.SECONDS)
                    readProgressProbeResponse ?: json(404, """{"error":"NOT_FOUND"}""")
                }
                req.path.endsWith("/read-progress") && req.method == "PATCH" ->
                    LocalTestHttpServer.Response(204, "No Content")
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=life-${UUID.randomUUID()}; Path=/")
        shadowOf(Looper.getMainLooper()).idle()
    }

    @After
    fun tearDown() {
        server.close()
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @Test
    fun manifestDeclaresUiModeAndSmallestScreenSizeConfigChangesForNativeReader() {
        val app = RuntimeEnvironment.getApplication()
        val info = app.packageManager.getActivityInfo(
            ComponentName(app, NativeReaderActivity::class.java),
            0,
        )
        assertTrue(
            "NativeReaderActivity must handle uiMode configChanges",
            (info.configChanges and ActivityInfo.CONFIG_UI_MODE) != 0,
        )
        assertTrue(
            "NativeReaderActivity must handle smallestScreenSize configChanges",
            (info.configChanges and ActivityInfo.CONFIG_SMALLEST_SCREEN_SIZE) != 0,
        )
    }

    @Test
    fun openBookFetchesMetadataInParallelAndReusesIdentityAcrossNextVolume() {
        enforceParallelOpen = true
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }
            assertEquals("Expected parallel barrier to open", 0L, parallelOpenLatch.count)
            assertEquals(1, usersMeCalls.get())

            // Advancing to the next volume must reuse api.userId without another /users/me RTT.
            activity.transition(forward = true)
            waitUntil { currentBookIdOf(activity) == "b2" && viewerSpecOf(activity) != null }
            assertEquals("Second volume must reuse known identity", 1, usersMeCalls.get())
        }
    }

    @Test
    fun darkModeAndFoldableConfigChangesPreservePageStoreCacheAndCurrentPage() {
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }

            val storeBefore = fieldOf<ReaderPageStore>(activity, "store")
            val storeDir = fieldOf<File>(storeBefore, "directory")
            assertTrue(storeDir.isDirectory)
            assertFalse(viewerSpecOf(activity)!!.doublePages)

            // Toggle system night mode + unfold foldable (smallestScreenWidthDp >= 600).
            val nextConfig = Configuration(activity.resources.configuration).apply {
                uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or Configuration.UI_MODE_NIGHT_YES
                smallestScreenWidthDp = 640
            }
            controller.configurationChange(nextConfig)
            shadowOf(Looper.getMainLooper()).idle()

            assertFalse(activity.isDestroyed)
            assertSame(storeBefore, fieldOf<ReaderPageStore>(activity, "store"))
            assertTrue("Page store temp directory must remain intact", storeDir.isDirectory)
            assertTrue("Unfolding to >=600dp should enable doublePages under AUTO spread", viewerSpecOf(activity)!!.doublePages)
        }
    }

    @Test
    fun rotationAndViewportResizeDismissBubblePopupWhileUiModePreservesIt() {
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }

            val magnifierController = fieldOf<ReaderMagnifierSessionController>(activity, "magnifierController")
            val bubbleController = checkNotNull(magnifierController.bubbleController)
            val popupFlow = fieldOf<MutableStateFlow<BubblePopupState?>>(bubbleController, "_popupState")
            val viewport = fieldOf<FrameLayout>(activity, "viewport")

            val fakePopup = BubblePopupState(
                sessionId = 1L,
                slotKey = BubblePageSlotKey(
                    bookId = "b1",
                    pageNumber = 1,
                    half = PageHalf.FULL,
                    cropBorders = false,
                    rotation = 0,
                    effectiveW = 400,
                    effectiveH = 800,
                ),
                bubbles = listOf(BubbleCandidate(x = 80f, y = 120f, width = 120f, height = 90f, score = 0.9f, kind = BubbleKind.NORMAL_LIGHT)),
                currentIndex = 0,
                localOnly = false,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                activeZoom = 0f,
                sourceRectDp = RectF(40f, 60f, 160f, 150f),
                scaleResult = BubblePopupScaleResult(
                    contentWidthDp = 240f,
                    contentHeightDp = 180f,
                    cardWidthDp = 264f,
                    cardHeightDp = 248f,
                    canvasWidthPx = 240,
                    canvasHeightPx = 180,
                    scale = 2f,
                    density = 1f,
                ),
                placementResult = BubblePopupPlacementResult(
                    xDp = 50f,
                    yDp = 100f,
                    placement = BubblePopupPlacement.ABOVE,
                    fit = 1f,
                ),
                cropBitmap = null,
            )

            // 1. Pure uiMode (dark/light) config change must NOT dismiss an open bubble popup.
            popupFlow.value = fakePopup
            assertTrue(bubbleController.isOpen)
            val uiModeOnly = Configuration(activity.resources.configuration).apply {
                uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or Configuration.UI_MODE_NIGHT_YES
            }
            controller.configurationChange(uiModeOnly)
            shadowOf(Looper.getMainLooper()).idle()
            assertTrue("Pure uiMode toggle must preserve open bubble popup", bubbleController.isOpen)

            // 2. Geometry config change (rotation/split-screen) immediately dismisses open bubble popup
            //    even when smallestScreenWidthDp stays < 600 (sameStructuralSpec == true).
            val rotated = Configuration(uiModeOnly).apply {
                orientation = Configuration.ORIENTATION_LANDSCAPE
                screenWidthDp = 820
                screenHeightDp = 393
            }
            controller.configurationChange(rotated)
            shadowOf(Looper.getMainLooper()).idle()
            assertFalse("Geometry configuration change must immediately dismiss bubble popup", bubbleController.isOpen)

            // 3. Viewport bounds change (split-screen resize) dismisses open bubble popup and schedules 1-frame outline refresh.
            viewport.layout(0, 0, 393, 820)
            shadowOf(Looper.getMainLooper()).idle()
            popupFlow.value = fakePopup
            assertTrue(bubbleController.isOpen)
            viewport.layout(0, 0, 600, 820)
            assertFalse("Viewport bounds change must dismiss open bubble popup", bubbleController.isOpen)
            shadowOf(Looper.getMainLooper()).idleFor(50, TimeUnit.MILLISECONDS)

            // 4. Viewport padding change (system bar / cutout inset shift) also dismisses open bubble popup.
            popupFlow.value = fakePopup
            assertTrue(bubbleController.isOpen)
            viewport.setPadding(24, 48, 24, 24)
            viewport.measure(
                View.MeasureSpec.makeMeasureSpec(600, View.MeasureSpec.EXACTLY),
                View.MeasureSpec.makeMeasureSpec(820, View.MeasureSpec.EXACTLY),
            )
            viewport.layout(0, 0, 600, 820)
            assertFalse("Viewport padding change must dismiss open bubble popup", bubbleController.isOpen)
            shadowOf(Looper.getMainLooper()).idleFor(50, TimeUnit.MILLISECONDS)
        }
    }

    @Test
    fun fiftyRoundConfigRotationInterruptedMagnifierAndOnDestroyReleasesAllRetainedBitmaps() {
        val rounds = 50
        val workerPool = Executors.newFixedThreadPool(4)
        val workerFailure = AtomicReference<Throwable?>(null)
        val tracked = ArrayList<Triple<String, RetainedBitmap, Bitmap>>(rounds * 2)

        try {
            Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
                val activity = controller.setup().get()
                waitUntil { viewerSpecOf(activity) != null }

                val magnifierController = fieldOf<ReaderMagnifierSessionController>(activity, "magnifierController")
                val bubbleController = checkNotNull(magnifierController.bubbleController)
                val popupFlow = fieldOf<MutableStateFlow<BubblePopupState?>>(bubbleController, "_popupState")
                val readerScope = fieldOf<CoroutineScope>(activity, "readerScope")

                repeat(rounds) { idx ->
                    val round = idx + 1
                    val bubbleBmp = Bitmap.createBitmap(16, 16, Bitmap.Config.ARGB_8888).apply {
                        eraseColor(Color.rgb((round * 5) % 256, 128, 200))
                    }
                    val bubbleRetained = RetainedBitmap(bubbleBmp)
                    tracked.add(Triple("round-$round-fallbackBubble", bubbleRetained, bubbleBmp))

                    val loupeBmp = Bitmap.createBitmap(24, 24, Bitmap.Config.ARGB_8888).apply {
                        eraseColor(Color.rgb(64, (round * 7) % 256, 180))
                    }
                    val loupeRetained = RetainedBitmap(loupeBmp)
                    tracked.add(Triple("round-$round-freeLoupeHd", loupeRetained, loupeBmp))

                    // Swap freeLoupeHdBitmap via the magnifier controller's real owner-release helper.
                    magnifierController.releaseFreeLoupeHdBitmap()
                    magnifierController.freeLoupeHdBitmap = loupeRetained
                    magnifierController.activeFallbackBubbleBitmap = bubbleRetained

                    val slotKey = BubblePageSlotKey(
                        bookId = "b1",
                        pageNumber = ((idx % 3) + 1),
                        half = PageHalf.FULL,
                        cropBorders = false,
                        rotation = 0,
                        effectiveW = 400,
                        effectiveH = 800,
                    )
                    popupFlow.value = BubblePopupState(
                        sessionId = round.toLong(),
                        slotKey = slotKey,
                        bubbles = listOf(
                            BubbleCandidate(
                                x = 80f,
                                y = 120f,
                                width = 120f,
                                height = 90f,
                                score = 0.9f,
                                kind = BubbleKind.NORMAL_LIGHT,
                            ),
                        ),
                        currentIndex = 0,
                        localOnly = false,
                        triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                        activeZoom = 0f,
                        sourceRectDp = RectF(40f, 60f, 160f, 150f),
                        scaleResult = BubblePopupScaleResult(
                            contentWidthDp = 240f,
                            contentHeightDp = 180f,
                            cardWidthDp = 264f,
                            cardHeightDp = 248f,
                            canvasWidthPx = 240,
                            canvasHeightPx = 180,
                            scale = 2f,
                            density = 1f,
                        ),
                        placementResult = BubblePopupPlacementResult(
                            xDp = 50f,
                            yDp = 100f,
                            placement = BubblePopupPlacement.ABOVE,
                            fit = 1f,
                        ),
                        cropBitmap = null,
                    )

                    val bubbleLeaseEntered = CountDownLatch(1)
                    val loupeLeaseEntered = CountDownLatch(1)
                    val bgReaderEntered = CountDownLatch(1)
                    val bgReaderRelease = CountDownLatch(1)
                    val bgReaderDone = CountDownLatch(1)

                    // Simulate in-flight async bubble and free-loupe decode jobs holding leases when rotation arrives.
                    val bubbleJob = readerScope.launch(Dispatchers.IO) {
                        bubbleRetained.withBitmap { leased ->
                            if (leased.isRecycled) throw AssertionError("Recycled bubble bitmap during lease")
                            leased.getPixel(0, 0)
                            bubbleLeaseEntered.countDown()
                            awaitCancellation()
                        }
                    }
                    val loupeJob = readerScope.launch(Dispatchers.IO) {
                        loupeRetained.withBitmap { leased ->
                            if (leased.isRecycled) throw AssertionError("Recycled loupe bitmap during lease")
                            leased.getPixel(0, 0)
                            loupeLeaseEntered.countDown()
                            awaitCancellation()
                        }
                    }
                    magnifierController.bubbleGestureJob = bubbleJob
                    magnifierController.freeLoupeDecodeJob = loupeJob

                    workerPool.execute {
                        try {
                            bubbleRetained.withBitmap { leased ->
                                if (leased.isRecycled) throw AssertionError("Recycled bubble bitmap on bg thread")
                                leased.getPixel(4, 4)
                                bgReaderEntered.countDown()
                                bgReaderRelease.await(5, TimeUnit.SECONDS)
                                if (leased.isRecycled) throw AssertionError("Recycled before bg lease released")
                            }
                        } catch (t: Throwable) {
                            workerFailure.compareAndSet(null, t)
                        } finally {
                            bgReaderDone.countDown()
                        }
                    }

                    assertTrue("Round $round bubble decode lease did not start", bubbleLeaseEntered.await(5, TimeUnit.SECONDS))
                    assertTrue("Round $round loupe decode lease did not start", loupeLeaseEntered.await(5, TimeUnit.SECONDS))
                    assertTrue("Round $round bg reader lease did not start", bgReaderEntered.await(5, TimeUnit.SECONDS))
                    assertTrue("Round $round expected active bubble leases", bubbleRetained.activeLeaseCount >= 2)
                    assertTrue("Round $round expected active loupe lease", loupeRetained.activeLeaseCount >= 1)

                    // Alternate portrait <-> landscape config rotation (and periodically foldable width).
                    val landscape = round % 2 == 1
                    val nextConfig = Configuration(activity.resources.configuration).apply {
                        orientation = if (landscape) {
                            Configuration.ORIENTATION_LANDSCAPE
                        } else {
                            Configuration.ORIENTATION_PORTRAIT
                        }
                        screenWidthDp = if (landscape) 820 else 393
                        screenHeightDp = if (landscape) 393 else 820
                        smallestScreenWidthDp = if (round % 10 == 0) 640 else 393
                    }
                    controller.configurationChange(nextConfig)
                    shadowOf(Looper.getMainLooper()).idle()

                    // Owner released fallback bubble bitmap during rotation, but bg reader still holds a lease.
                    assertFalse("Round $round rotation must dismiss open bubble popup", bubbleController.isOpen)
                    assertNull(
                        "Round $round activeFallbackBubbleBitmap reference must be cleared on rotation",
                        magnifierController.activeFallbackBubbleBitmap,
                    )
                    assertTrue("Round $round fallback bubble owner must be released", bubbleRetained.isOwnerReleased)
                    assertFalse("Round $round bitmap must wait for active bg lease before recycle", bubbleBmp.isRecycled)

                    bgReaderRelease.countDown()
                    assertTrue("Round $round bg reader timed out", bgReaderDone.await(5, TimeUnit.SECONDS))
                    waitUntil { bubbleJob.isCompleted && loupeJob.isCompleted }
                    workerFailure.get()?.let { throw AssertionError("Worker failure in round $round", it) }

                    assertEquals("Round $round fallback bubble activeLeaseCount must drain to 0", 0, bubbleRetained.activeLeaseCount)
                    assertTrue("Round $round fallback bubble must recycle after leases release", bubbleBmp.isRecycled)
                    assertEquals("Round $round loupe decode lease must drain to 0 after cancel", 0, loupeRetained.activeLeaseCount)

                    if (round % 5 == 0) {
                        @Suppress("DEPRECATION")
                        activity.onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_RUNNING_LOW)
                        shadowOf(Looper.getMainLooper()).idle()
                        assertNull(magnifierController.freeLoupeHdBitmap)
                        assertTrue("Round $round trimMemory must release freeLoupeHdBitmap", loupeRetained.isOwnerReleased)
                        assertTrue("Round $round trimMemory must recycle freeLoupeHdBitmap", loupeBmp.isRecycled)
                    }
                }

                // Final full teardown through pause -> stop -> destroy (onDestroy).
                controller.pause().stop().destroy()
                shadowOf(Looper.getMainLooper()).idle()

                assertNull(
                    "onDestroy must clear activeFallbackBubbleBitmap",
                    magnifierController.activeFallbackBubbleBitmap,
                )
                assertNull(
                    "onDestroy must clear freeLoupeHdBitmap",
                    magnifierController.freeLoupeHdBitmap,
                )
            }

            workerPool.shutdown()
            assertTrue("Worker pool did not terminate cleanly", workerPool.awaitTermination(15, TimeUnit.SECONDS))
            workerFailure.get()?.let { throw AssertionError("Background worker failed", it) }

            assertEquals(rounds * 2, tracked.size)
            for ((label, retained, bitmap) in tracked) {
                assertEquals("$label: activeLeaseCount must be 0", 0, retained.activeLeaseCount)
                assertTrue("$label: isOwnerReleased must be true", retained.isOwnerReleased)
                assertTrue("$label: underlying Bitmap.isRecycled must be true", bitmap.isRecycled)
            }
        } finally {
            workerPool.shutdownNow()
        }
    }

    @Test
    @Config(shadows = [MangaColorFilterTest.ShadowHostImageDecoder::class])
    fun cancelledMagnifierIoDecodesBeforeMainResumeReleaseRetainedBitmaps() {
        val app = RuntimeEnvironment.getApplication()
        val session = ReaderPreferences.Session(origin, false)
        val api = ReaderApi(session)
        val store = ReaderPageStore(app.cacheDir, api)
        val book = ReaderBook("b1", "s1", "Vol01.cbz", "1", 3)
        val page = ReaderPage(number = 1, initialSize = PageSize(400, 800))

        val queuedMainTasks = ConcurrentLinkedQueue<Runnable>()
        val resumeDispatched = AtomicReference<CountDownLatch?>(null)
        val manualMainDispatcher = object : CoroutineDispatcher() {
            override fun dispatch(context: CoroutineContext, block: Runnable) {
                queuedMainTasks.add(block)
                resumeDispatched.get()?.countDown()
            }
        }
        fun drainManualMain() {
            while (true) {
                val task = queuedMainTasks.poll() ?: break
                task.run()
            }
        }

        val hostScope = CoroutineScope(SupervisorJob() + manualMainDispatcher)
        val rootView = View(app)
        val host = object : ReaderMagnifierHost {
            override val readerScope: CoroutineScope = hostScope
            override val store: ReaderPageStore = store
            override val rootView: View = rootView
            override val isEinkMode: Boolean = false
            override val isClosing: Boolean = false
            override val isDestroyed: Boolean = false
            override val isSessionCurrent: Boolean = true
            override val isStatusVisible: Boolean = false
            override val isHudVisible: Boolean = false
            override val hasBlockingModal: Boolean = false
            override val config: ReaderConfigSnapshot? = ReaderConfigSnapshot()
            override val viewer: ReaderViewer? = null
            override val viewerSpec: ViewerSpec? = null
            override val book: ReaderBook? = book
            override val effectiveMode: ReadingMode = ReadingMode.LEFT_TO_RIGHT
            override val activeColorLut: PrecomputedColorLut? = null
            override val safeInsets: Insets = Insets.NONE
            override val density: Float = 1f
            override val configuration: Configuration = app.resources.configuration
            override val detectedBackground: Int? = null
            override fun toast(message: String) = Unit
            override fun hasBubbleOverride(): Boolean = false
            override fun isPerSeriesScope(): Boolean = false
            override fun updateBubbleConfig(updated: ReaderBubbleConfig, useSeries: Boolean) = Unit
        }
        val controller = ReaderMagnifierSessionController(host)
        controller.initialize(app)

        try {
            // Populate local disk cache so openCachedOnly serves a real cached PNG stream on Dispatchers.IO.
            runBlocking { store.prefetch(book, page) }

            // 1. Free-loupe HD cached decode: IO constructs RetainedBitmap & queues resume onto main,
            //    then job is cancelled BEFORE main executes the resumed continuation.
            val loupeCreatedLatch = CountDownLatch(1)
            val loupeCaptured = AtomicReference<Pair<RetainedBitmap, Bitmap>?>(null)
            controller.retainedBitmapObserverForTest = { retained, rawBitmap ->
                loupeCaptured.set(retained to rawBitmap)
                loupeCreatedLatch.countDown()
            }
            val loupeSlot = ReaderMagnifierSessionController.FreeLoupeHdSlot(
                bookId = book.id,
                pageNumber = page.number,
                half = PageHalf.FULL,
                cropBorders = false,
                rotation = 90,
                sourceRegion = null,
                lutSignature = null,
            )
            val loupeSample = ViewerFreeLoupeSample(
                viewportX = 100f,
                viewportY = 120f,
                page = page,
                half = PageHalf.FULL,
                rotation = 90,
                sourceRegion = null,
                effectiveSize = PageSize(800, 400),
                normX = 0.5f,
                normY = 0.5f,
                contentScale = 1f,
                displayBitmap = null,
                displayBitmapIsColored = false,
            )
            controller.scheduleFreeLoupeCachedDecode(book, loupeSample, loupeSlot, sessionId = 1L)
            val loupeJob = checkNotNull(controller.freeLoupeDecodeJob)
            val loupeStartTask = checkNotNull(queuedMainTasks.poll())
            val loupeResumeLatch = CountDownLatch(1)
            resumeDispatched.set(loupeResumeLatch)
            loupeStartTask.run()

            assertTrue("IO thread did not construct free-loupe RetainedBitmap", loupeCreatedLatch.await(5, TimeUnit.SECONDS))
            assertTrue("withContext(IO) did not queue resumption onto main", loupeResumeLatch.await(5, TimeUnit.SECONDS))
            resumeDispatched.set(null)

            val (loupeRetained, loupeRawBitmap) = checkNotNull(loupeCaptured.get())
            assertFalse("RetainedBitmap should still be alive before cancel resumes", loupeRetained.isOwnerReleased)
            assertFalse("Underlying Bitmap should not be recycled before cancel resumes", loupeRawBitmap.isRecycled)

            loupeJob.cancel()
            drainManualMain()

            assertTrue("Cancelled free-loupe job must complete", loupeJob.isCompleted)
            assertNull("Cancelled free-loupe decode must not install freeLoupeHdBitmap", controller.freeLoupeHdBitmap)
            assertTrue("Cancelled free-loupe RetainedBitmap must be owner-released", loupeRetained.isOwnerReleased)
            assertEquals("Cancelled free-loupe RetainedBitmap must have 0 active leases", 0, loupeRetained.activeLeaseCount)
            assertTrue("Cancelled free-loupe Bitmap must be recycled", loupeRawBitmap.isRecycled)

            // 2. Fallback bubble working bitmap (`obtainFallbackBubbleBitmap`): same cancel-before-resume race.
            val bubbleCreatedLatch = CountDownLatch(1)
            val bubbleCaptured = AtomicReference<Pair<RetainedBitmap, Bitmap>?>(null)
            controller.retainedBitmapObserverForTest = { retained, rawBitmap ->
                bubbleCaptured.set(retained to rawBitmap)
                bubbleCreatedLatch.countDown()
            }
            val pageHit = ViewerBubblePageHit(
                page = page,
                half = PageHalf.FULL,
                rotation = 0,
                sourceRegion = null,
                effectiveSize = PageSize(400, 800),
                orientedPoint = PointF(200f, 300f),
                contentScale = 1f,
                isManuallyZoomed = false,
                spatialBase = null,
                orientedToViewport = { RectF(it.x, it.y, it.x + it.width, it.y + it.height) },
            )
            val slotKey = BubblePageSlotKey(
                bookId = book.id,
                pageNumber = page.number,
                half = PageHalf.FULL,
                cropBorders = false,
                rotation = 0,
                effectiveW = 400,
                effectiveH = 800,
            )
            val bubbleJob = hostScope.launch {
                controller.obtainFallbackBubbleBitmap(book, pageHit, slotKey)
            }
            val bubbleStartTask = checkNotNull(queuedMainTasks.poll())
            val bubbleResumeLatch = CountDownLatch(1)
            resumeDispatched.set(bubbleResumeLatch)
            bubbleStartTask.run()

            assertTrue("IO thread did not construct bubble RetainedBitmap", bubbleCreatedLatch.await(5, TimeUnit.SECONDS))
            assertTrue("withContext(IO) did not queue bubble resumption onto main", bubbleResumeLatch.await(5, TimeUnit.SECONDS))
            resumeDispatched.set(null)

            val (bubbleRetained, bubbleRawBitmap) = checkNotNull(bubbleCaptured.get())
            assertFalse("Bubble RetainedBitmap should still be alive before cancel resumes", bubbleRetained.isOwnerReleased)
            assertFalse("Bubble Bitmap should not be recycled before cancel resumes", bubbleRawBitmap.isRecycled)

            bubbleJob.cancel()
            drainManualMain()

            assertTrue("Cancelled bubble decode job must complete", bubbleJob.isCompleted)
            assertNull("Cancelled bubble decode must not install activeFallbackBubbleBitmap", controller.activeFallbackBubbleBitmap)
            assertTrue("Cancelled bubble RetainedBitmap must be owner-released", bubbleRetained.isOwnerReleased)
            assertEquals("Cancelled bubble RetainedBitmap must have 0 active leases", 0, bubbleRetained.activeLeaseCount)
            assertTrue("Cancelled bubble Bitmap must be recycled", bubbleRawBitmap.isRecycled)

            // 3. Direct `decodeCachedWorkingBitmap`: same cancel-before-resume race.
            val directCreatedLatch = CountDownLatch(1)
            val directCaptured = AtomicReference<Pair<RetainedBitmap, Bitmap>?>(null)
            controller.retainedBitmapObserverForTest = { retained, rawBitmap ->
                directCaptured.set(retained to rawBitmap)
                directCreatedLatch.countDown()
            }
            val directJob = hostScope.launch {
                controller.decodeCachedWorkingBitmap(book, pageHit, maxSide = 960)
            }
            val directStartTask = checkNotNull(queuedMainTasks.poll())
            val directResumeLatch = CountDownLatch(1)
            resumeDispatched.set(directResumeLatch)
            directStartTask.run()

            assertTrue("IO thread did not construct direct working RetainedBitmap", directCreatedLatch.await(5, TimeUnit.SECONDS))
            assertTrue("withContext(IO) did not queue direct resumption onto main", directResumeLatch.await(5, TimeUnit.SECONDS))
            resumeDispatched.set(null)

            val (directRetained, directRawBitmap) = checkNotNull(directCaptured.get())
            directJob.cancel()
            drainManualMain()

            assertTrue("Cancelled direct working decode job must complete", directJob.isCompleted)
            assertTrue("Cancelled direct RetainedBitmap must be owner-released", directRetained.isOwnerReleased)
            assertEquals("Cancelled direct RetainedBitmap must have 0 active leases", 0, directRetained.activeLeaseCount)
            assertTrue("Cancelled direct Bitmap must be recycled", directRawBitmap.isRecycled)
        } finally {
            controller.retainedBitmapObserverForTest = null
            controller.destroy()
            hostScope.cancel()
            drainManualMain()
            store.close()
            MangaColorFilterTest.ShadowHostImageDecoder.reset()
        }
    }

    @Test
    fun onSaveInstanceStatePersistsAndRestoresChangedBooksList() {
        val savedBundle = Bundle()
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }

            val progress = checkNotNull(fieldOf<ReaderProgress?>(activity, "progress"))
            progress.restoreSaved(
                listOf(
                    ProgressUpdate(ReaderBook("b0", "s1", "Vol 0", "0", 12), page = 12, total = 24, completed = false),
                ),
            )
            controller.saveInstanceState(savedBundle)
        }

        assertNotNull(savedBundle.getString("changedProgress"))
        assertEquals("reader-life", savedBundle.getString("userId"))

        // Recreate activity from savedInstanceState and verify changed list survives into RESULT_OK.
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { recreated ->
            val activity = recreated.create(savedBundle).start().resume().visible().get()
            waitUntil { viewerSpecOf(activity) != null }
            activity.finish()
            waitUntil { activity.isFinishing }

            val shadow = shadowOf(activity)
            assertEquals(Activity.RESULT_OK, shadow.resultCode)
            val result = checkNotNull(shadow.resultIntent)
            val progressJson = checkNotNull(result.getStringExtra("progress"))
            val entries = JSONArray(progressJson)
            assertTrue(entries.length() >= 1)
            val restoredIds = (0 until entries.length()).map { entries.getJSONObject(it).getString("bookId") }
            assertTrue("Restored changed list must include b0: $restoredIds", restoredIds.contains("b0"))
            assertEquals("reader-life", result.getStringExtra("userId"))
        }
    }

    @Test
    fun dispatchKeyEventPageDownAndPageUpFollowLogicalOrderInLtrRtlAndVertical() {
        hasAdjacentVolumes = false
        val modes = listOf(
            null to ReadingMode.RIGHT_TO_LEFT,
            "RIGHT_TO_LEFT" to ReadingMode.RIGHT_TO_LEFT,
            "LEFT_TO_RIGHT" to ReadingMode.LEFT_TO_RIGHT,
            "VERTICAL" to ReadingMode.VERTICAL,
        )
        for ((rawDir, expectedMode) in modes) {
            seriesReadingDirection = rawDir
            Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
                val activity = controller.setup().get()
                waitUntil { viewerSpecOf(activity) != null }
                val spec = checkNotNull(viewerSpecOf(activity))
                assertEquals("rawDir=$rawDir effectiveMode", expectedMode, spec.effectiveMode)

                val viewer = checkNotNull(fieldOf<ReaderViewer?>(activity, "viewer"))
                val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
                val recycler = pager.getChildAt(0) as RecyclerView
                val lm = recycler.layoutManager as LinearLayoutManager
                val expectedLayoutDir = if (expectedMode == ReadingMode.RIGHT_TO_LEFT) {
                    View.LAYOUT_DIRECTION_RTL
                } else {
                    View.LAYOUT_DIRECTION_LTR
                }
                assertEquals("mode=$expectedMode pager layoutDirection", expectedLayoutDir, pager.layoutDirection)
                assertEquals("mode=$expectedMode initial currentItem", 1, pager.currentItem)

                // KEYCODE_PAGE_DOWN must advance logically from page 1 -> page 2 (never backward to position 0 "已是第一卷").
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                assertEquals("mode=$expectedMode after PAGE_DOWN currentItem", 2, pager.currentItem)
                assertEquals("mode=$expectedMode after PAGE_DOWN position.page", 2, viewer.position?.page)
                assertFalse(
                    "mode=$expectedMode after PAGE_DOWN must not land on transition card (pos 0)",
                    lm.findViewByPosition(pager.currentItem) is ReaderTransitionView,
                )

                // KEYCODE_PAGE_UP must retreat logically from page 2 -> page 1.
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_UP)))
                shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                assertEquals("mode=$expectedMode after PAGE_UP currentItem", 1, pager.currentItem)
                assertEquals("mode=$expectedMode after PAGE_UP position.page", 1, viewer.position?.page)

                // DPAD_LEFT advances in RTL and retreats in LTR; DPAD_RIGHT does the opposite.
                if (expectedMode == ReadingMode.RIGHT_TO_LEFT) {
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_DPAD_LEFT)))
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_DPAD_LEFT)))
                    shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                    assertEquals("RTL DPAD_LEFT must advance to page 2", 2, pager.currentItem)
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_DPAD_RIGHT)))
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_DPAD_RIGHT)))
                    shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                    assertEquals("RTL DPAD_RIGHT must retreat to page 1", 1, pager.currentItem)
                } else if (expectedMode == ReadingMode.LEFT_TO_RIGHT) {
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_DPAD_RIGHT)))
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_DPAD_RIGHT)))
                    shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                    assertEquals("LTR DPAD_RIGHT must advance to page 2", 2, pager.currentItem)
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_DPAD_LEFT)))
                    assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_DPAD_LEFT)))
                    shadowOf(Looper.getMainLooper()).idleFor(1, TimeUnit.SECONDS)
                    assertEquals("LTR DPAD_LEFT must retreat to page 1", 1, pager.currentItem)
                }
            }
        }
    }

    @Test
    fun openBookOpensImmediatelyOnLocalProgressWhileSingleRemoteProbeShowsNonBlockingBanner() {
        val app = RuntimeEnvironment.getApplication()
        val localStore = SharedPreferencesProgressQueueStore.forContext(app)
        val localTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:00.100Z"))
        localStore.saveLocalSnapshot(
            progressOriginKey(origin, false),
            "reader-life",
            LocalProgressSnapshot(
                bookId = "b1",
                seriesId = "s1",
                page = 2,
                total = 3,
                completed = false,
                updatedAt = localTs,
            ),
        )
        val probeGate = CountDownLatch(1)
        readProgressProbeGate = probeGate
        readProgressProbeResponse = json(
            200,
            """{"page":3,"completed":false,"lastModified":"2026-12-27T08:05:00.250Z"}""",
        )

        try {
            val intent = launchIntent("b1").putExtra("page", 0)
            Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
                val activity = controller.setup().get()
                // 0-wait local open: viewer renders at local page 2 while remote probe is still blocked!
                waitUntil { viewerSpecOf(activity) != null }
                val viewer = checkNotNull(fieldOf<ReaderViewer?>(activity, "viewer"))
                assertEquals("Must open immediately on local page 2 without waiting for remote probe", 2, viewer.position?.page)

                val conflictController = fieldOf<ReaderProgressConflictController>(activity, "progressConflictController")
                assertEquals(RemoteProgressConflictState.Idle, conflictController.state)

                // Release single background probe -> conflict banner appears without blocking viewer.
                probeGate.countDown()
                waitUntil { conflictController.state is RemoteProgressConflictState.ConflictBanner }
                val banner = conflictController.state as RemoteProgressConflictState.ConflictBanner
                assertEquals("b1", banner.bookId)
                assertEquals(3, banner.remotePage)
                assertEquals("Background probe must fire at most once per book open", 1, readProgressProbeCalls.get())

                // Accepting Jump seeks smoothly to remote page 3 and aligns local clock >= remote timestamp.
                val currentBook = checkNotNull(currentBookOf(activity))
                conflictController.acceptConflict(currentBook) { target -> viewer.seek(target) }
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(RemoteProgressConflictState.Resolved, conflictController.state)
                assertEquals(3, viewer.position?.page)
                val alignedSnap = checkNotNull(localStore.loadLocalSnapshot(progressOriginKey(origin, false), "reader-life", "b1"))
                assertEquals(3, alignedSnap.page)
                assertEquals(ProgressInstant.parseRfc3339("2026-12-27T08:05:00.250Z"), alignedSnap.updatedAt)
            }
        } finally {
            probeGate.countDown()
        }
    }

    @Test
    fun localPageTurnDismissesConflictBannerWithoutBlockingAndFailedProbeFailsSilentlyOnce() {
        val app = RuntimeEnvironment.getApplication()
        val localStore = SharedPreferencesProgressQueueStore.forContext(app)
        val localTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:00.100Z"))
        localStore.saveLocalSnapshot(
            progressOriginKey(origin, false),
            "reader-life",
            LocalProgressSnapshot("b1", "s1", page = 1, total = 3, completed = false, updatedAt = localTs),
        )
        readProgressProbeResponse = json(
            200,
            """{"page":3,"completed":false,"lastModified":"2026-12-27T08:05:00.250Z"}""",
        )

        // Part 1: Banner does not block local page turn, and active local turn auto-dismisses it.
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }
            val conflictController = fieldOf<ReaderProgressConflictController>(activity, "progressConflictController")
            waitUntil { conflictController.state is RemoteProgressConflictState.ConflictBanner }

            // Local active turn via PAGE_DOWN proceeds unobstructed and resolves banner.
            activity.viewed(page = 1, pageFinished = true, half = PageHalf.FULL)
            activity.viewed(page = 2, pageFinished = true, half = PageHalf.FULL)
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals(RemoteProgressConflictState.Resolved, conflictController.state)
            assertEquals(1, readProgressProbeCalls.get())
        }

        // Part 2: Probe HTTP 500 fails silently with zero retry loop.
        readProgressProbeCalls.set(0)
        readProgressProbeResponse = json(500, """{"error":"INTERNAL_ERROR"}""")
        Robolectric.buildActivity(NativeReaderActivity::class.java, launchIntent("b1")).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null && readProgressProbeCalls.get() == 1 }
            shadowOf(Looper.getMainLooper()).idleFor(500, TimeUnit.MILLISECONDS)
            val conflictController = fieldOf<ReaderProgressConflictController>(activity, "progressConflictController")
            assertEquals(RemoteProgressConflictState.Idle, conflictController.state)
            assertEquals("Failed remote probe must never retry in a loop", 1, readProgressProbeCalls.get())
        }
    }

    @Suppress("DEPRECATION")
    @Test
    fun einkQuickSheetBlocksVolumeKeyPageTurnsAndDarkModeRefreshesHostAppearance() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        val intent = launchIntent("b1").putExtra("einkMode", true)
        Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }
            val settingsController = fieldOf<ReaderSettingsAndFilterController>(activity, "settingsController")
            val viewer = checkNotNull(fieldOf<ReaderViewer?>(activity, "viewer"))
            assertEquals(1, viewer.position?.page)

            // Opening an e-ink quick sheet blocks physical volume & page keys from turning pages underneath.
            settingsController.einkQuickSheetHost.open(
                EinkReaderQuickSheetKind.FULL_REFRESH,
                EinkReaderQuickSheetActions(),
            )
            shadowOf(Looper.getMainLooper()).idle()
            assertTrue(settingsController.isEinkQuickSheetOpen)
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN))
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_DOWN))
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN))
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN))
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals("Hardware keys must not turn page while quick sheet is open", 1, viewer.position?.page)

            // Switching dark mode through quick sheet callback immediately refreshes host window chrome.
            assertEquals(Color.WHITE, activity.window.statusBarColor)
            EinkShelfPrefs.setDarkMode(app, true)
            settingsController.buildEinkQuickSheetActions(
                doublePages = false,
                onFullRefresh = {},
                onOpenMode = {},
                onOpenOrientation = {},
                onOpenColorSettings = {},
                onOpenFullSettings = {},
            ).onDarkModeChange!!.invoke(true)
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals(Color.BLACK, activity.window.statusBarColor)

            // Dismissing the quick sheet restores normal hardware key page turns.
            settingsController.einkQuickSheetHost.dismiss()
            shadowOf(Looper.getMainLooper()).idle()
            assertFalse(settingsController.isEinkQuickSheetOpen)
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN))
            activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN))
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals("Hardware key must turn page once quick sheet is dismissed", 2, viewer.position?.page)
        }
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    private fun launchIntent(bookId: String): Intent {
        val session = ReaderPreferences.Session(origin, false)
        return Intent(RuntimeEnvironment.getApplication(), NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", false)
            .putExtra("sessionKey", session.key)
            .putExtra("seriesId", "s1")
            .putExtra("bookId", bookId)
            .putExtra("page", 1)
            .putExtra("incognito", false)
            .putExtra("einkMode", false)
    }

    private fun viewerSpecOf(activity: NativeReaderActivity): ViewerSpec? {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getViewerSpec")
        method.isAccessible = true
        return method.invoke(activity) as? ViewerSpec
    }

    private fun currentBookOf(activity: NativeReaderActivity): ReaderBook? {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getBook")
        method.isAccessible = true
        return method.invoke(activity) as? ReaderBook
    }

    private fun currentBookIdOf(activity: NativeReaderActivity): String? =
        currentBookOf(activity)?.id

    @Suppress("UNCHECKED_CAST")
    private fun <T> fieldOf(target: Any, name: String): T {
        val field = target.javaClass.getDeclaredField(name)
        field.isAccessible = true
        return field.get(target) as T
    }

    private fun waitUntil(timeoutSeconds: Long = 8, condition: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSeconds)
        val looper = shadowOf(Looper.getMainLooper())
        while (System.nanoTime() < deadline) {
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            if (condition()) return
            Thread.sleep(20)
        }
        assertTrue("Condition was not satisfied within ${timeoutSeconds}s", condition())
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)

    private fun pngBytes(width: Int, height: Int): ByteArray {
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            val out = ByteArrayOutputStream()
            check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, out))
            out.toByteArray()
        } finally {
            bitmap.recycle()
        }
    }
}
