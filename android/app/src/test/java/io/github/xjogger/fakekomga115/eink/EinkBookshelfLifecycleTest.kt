package io.github.xjogger.fakekomga115.eink

import android.Manifest
import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.res.Configuration
import android.database.Cursor
import android.graphics.Bitmap
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import android.util.LruCache
import android.view.KeyEvent
import android.view.View
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import kotlinx.coroutines.test.StandardTestDispatcher
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.data.PersistedProgressEntry
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import kotlinx.coroutines.Job
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import javax.net.ssl.SSLHandshakeException
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowContentResolver
import java.io.ByteArrayOutputStream
import java.io.File
import java.nio.charset.StandardCharsets
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class EinkBookshelfLifecycleTest {
    // StandardTestDispatcher (unlike default UnconfinedTestDispatcher) queues Dispatchers.IO/Default
    // resumptions onto TestCoroutineScheduler so Recomposer/ViewRootImpl always execute on Main.
    private val testDispatcher = StandardTestDispatcher()

    @OptIn(ExperimentalTestApi::class)
    @get:Rule
    val compose = createEmptyComposeRule(effectContext = testDispatcher)

    private val app: Application get() = RuntimeEnvironment.getApplication()
    private lateinit var server: LocalTestHttpServer
    private lateinit var origin: ServerOrigin

    private val forceUnauthorized = AtomicBoolean(false)
    private val forceUserContextMismatch = AtomicBoolean(false)
    private val forceSeriesMetaUnauthorized = AtomicBoolean(false)
    private val activeAuthUser = AtomicReference("u-1" to "reader")
    private val logoutGate = AtomicReference<CountDownLatch?>(null)
    private val seriesListGate = AtomicReference<CountDownLatch?>(null)
    private val shelfTotalPages = AtomicInteger(5)
    private val shelfTotalElements = AtomicInteger(-1)
    private val collectionsTotalElements = AtomicInteger(90)
    private val readListsTotalElements = AtomicInteger(90)
    private val coverRequestCount = AtomicInteger(0)
    private val recordedRequests = CopyOnWriteArrayList<String>()
    private val progressPatchCookies = CopyOnWriteArrayList<String>()
    private val epubPayload = "PK\u0003\u0004mock-eink-reflow-epub-content-v430".toByteArray(StandardCharsets.UTF_8)
    private lateinit var sampleCoverPng: ByteArray
    private val cleanupFiles = ArrayList<File>()

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        PlatformCookieStore.clearAll()
        TofuCertStore.resetMemoryForTest()
        TofuCertStore.init(app)
        TofuCertStore.clearAll()
        AutoUpdateChecker.resetForTest(app)
        AutoUpdateChecker.setConnectedOverrideForTest(false)
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        app.getSharedPreferences("reader_progress_queue", Context.MODE_PRIVATE).edit().clear().commit()
        File(app.cacheDir, EinkCoverLoader.COVER_CACHE_DIR_NAME).deleteRecursively()
        File(app.cacheDir, "shared_books").deleteRecursively()

        forceUnauthorized.set(false)
        forceUserContextMismatch.set(false)
        forceSeriesMetaUnauthorized.set(false)
        activeAuthUser.set("u-1" to "reader")
        EinkEpubExporter.downloadClientOverrideForTest = null
        logoutGate.set(null)
        seriesListGate.set(null)
        shelfTotalPages.set(5)
        shelfTotalElements.set(-1)
        collectionsTotalElements.set(90)
        readListsTotalElements.set(90)
        coverRequestCount.set(0)
        recordedRequests.clear()
        progressPatchCookies.clear()
        sampleCoverPng = createSamplePng(120, 170)

        server = LocalTestHttpServer { req ->
            recordedRequests.add("${req.method} ${req.target}")
            when {
                req.path == "/admin/api/auth/status" -> {
                    val (uid, uname) = activeAuthUser.get()
                    json(
                        200,
                        """{"claimed":true,"authenticated":true,"userId":"$uid","username":"$uname","isAdmin":false,"version":"4.3.0"}""",
                    )
                }
                req.path == "/admin/api/auth/login" && req.method == "POST" -> json(
                    200,
                    """{"userId":"u-1","username":"reader","isAdmin":false}""",
                ).addHeader("Set-Cookie", "fk115_session=relogin-tok-2; Path=/; HttpOnly")
                req.path == "/admin/api/auth/logout" && req.method == "POST" -> {
                    logoutGate.get()?.await(5, TimeUnit.SECONDS)
                    LocalTestHttpServer.Response(204, "No Content")
                        .addHeader("Set-Cookie", "fk115_session=; Path=/; Max-Age=0")
                }
                req.path == "/admin/api/me/devices/register" && req.method == "POST" ->
                    LocalTestHttpServer.Response(204, "No Content")
                req.path == "/api/v1/users/me" -> {
                    val (uid, _) = activeAuthUser.get()
                    json(
                        200,
                        """{"id":"$uid","roles":["USER"]}""",
                    )
                }
                req.path.endsWith("/read-progress") && req.method == "PATCH" -> {
                    if (forceUnauthorized.get() || forceSeriesMetaUnauthorized.get()) {
                        json(401, """{"code":"UNAUTHORIZED","message":"session expired"}""")
                    } else {
                        progressPatchCookies.add(req.header("Cookie").orEmpty())
                        LocalTestHttpServer.Response(204, "No Content")
                    }
                }
                forceUserContextMismatch.get() && (req.path.startsWith("/api/v1/") || req.path.startsWith("/admin/api/bookshelf/")) ->
                    json(409, """{"error":"USER_CONTEXT_MISMATCH","message":"Active session user changed; please reload."}""")
                forceUnauthorized.get() && (req.path.startsWith("/api/v1/") || req.path.startsWith("/admin/api/bookshelf/")) ->
                    json(401, """{"code":"UNAUTHORIZED","message":"session expired"}""")
                req.path == "/api/v1/libraries" -> json(
                    200,
                    """[{"id":"lib-1","name":"本地漫画","providerType":"local"}]""",
                )
                req.path == "/admin/api/bookshelf/series" -> {
                    seriesListGate.get()?.await(5, TimeUnit.SECONDS)
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    val dynamicTotal = shelfTotalElements.get()
                    val (totalElems, pages, respSize) = if (dynamicTotal >= 0) {
                        val calcPages = if (dynamicTotal == 0) 1 else ((dynamicTotal + reqSize - 1) / reqSize).coerceAtLeast(1)
                        Triple(dynamicTotal, calcPages, reqSize)
                    } else {
                        val fixedPages = shelfTotalPages.get()
                        Triple(fixedPages * 6, fixedPages, 6)
                    }
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "s-cover-1",
                              "libraryId": "lib-1",
                              "name": "钢之炼金术师",
                              "booksCount": 27,
                              "booksReadCount": 2,
                              "metadata": {"title": "钢之炼金术师", "summary": "测试简介"}
                            }
                          ],
                          "totalElements": $totalElems,
                          "totalPages": $pages,
                          "number": $pageNum,
                          "size": $respSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/collections" -> {
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    val total = collectionsTotalElements.get().coerceAtLeast(0)
                    val pages = if (total == 0) 1 else ((total + reqSize - 1) / reqSize).coerceAtLeast(1)
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "col-1",
                              "name": "精选收藏",
                              "seriesIds": ["s-42", "s-cover-1"]
                            }
                          ],
                          "totalElements": $total,
                          "totalPages": $pages,
                          "number": $pageNum,
                          "size": $reqSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/collections/col-1/series" -> {
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    val total = 48
                    val pages = ((total + reqSize - 1) / reqSize).coerceAtLeast(1)
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "s-42",
                              "libraryId": "lib-1",
                              "name": "迷宫饭",
                              "booksCount": 14,
                              "booksReadCount": 3,
                              "metadata": {"title": "迷宫饭", "summary": "迷宫冒险"}
                            }
                          ],
                          "totalElements": $total,
                          "totalPages": $pages,
                          "number": $pageNum,
                          "size": $reqSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/readlists" -> {
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    val total = readListsTotalElements.get().coerceAtLeast(0)
                    val pages = if (total == 0) 1 else ((total + reqSize - 1) / reqSize).coerceAtLeast(1)
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "rl-1",
                              "name": "待读清单",
                              "summary": "收藏单册",
                              "bookIds": ["b-42-0"]
                            }
                          ],
                          "totalElements": $total,
                          "totalPages": $pages,
                          "number": $pageNum,
                          "size": $reqSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/readlists/rl-1/books" -> {
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    val total = 48
                    val pages = ((total + reqSize - 1) / reqSize).coerceAtLeast(1)
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "b-42-0",
                              "seriesId": "s-42",
                              "seriesTitle": "迷宫饭",
                              "name": "Vol.01.cbz",
                              "metadata": {"title": "第 1 卷", "number": "1"},
                              "media": {"pagesCount": 180, "mediaProfile": "DIVINA"}
                            }
                          ],
                          "totalElements": $total,
                          "totalPages": $pages,
                          "number": $pageNum,
                          "size": $reqSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/series/s-42" -> {
                    if (forceSeriesMetaUnauthorized.get()) {
                        json(401, """{"code":"UNAUTHORIZED","message":"series meta session expired"}""")
                    } else {
                        json(
                            200,
                            """{"id":"s-42","libraryId":"lib-1","name":"迷宫饭","booksCount":14,"booksReadCount":3,"metadata":{"title":"迷宫饭","summary":"迷宫冒险"}}""",
                        )
                    }
                }
                req.path == "/api/v1/client-settings/user/list" -> json(200, """{}""")
                req.path == "/api/v1/books/b-42-0" -> json(
                    200,
                    """{"id":"b-42-0","seriesId":"s-42","name":"Vol.01.cbz","metadata":{"title":"第 1 卷","number":"1"},"media":{"pagesCount":2,"mediaProfile":"DIVINA"}}""",
                )
                req.path == "/api/v1/books/b-42-0/pages" -> json(
                    200,
                    """[{"number":1,"width":120,"height":170,"sizeBytes":${sampleCoverPng.size}},{"number":2,"width":120,"height":170,"sizeBytes":${sampleCoverPng.size}}]""",
                )
                req.path.startsWith("/api/v1/books/b-42-0/pages/") -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "image/png")
                    .body(sampleCoverPng)
                req.path == "/admin/api/bookshelf/versions/s-42" -> json(
                    200,
                    """{"versions":[{"id":"s-42","name":"单行本","library":"本地漫画","provider":"local","booksCount":14}],"lastRead":null}""",
                )
                req.path == "/api/v1/series/s-42/books" -> {
                    val pageNum = extractQueryInt(req.target, "page", 0)
                    val reqSize = extractQueryInt(req.target, "size", 6).coerceAtLeast(1)
                    json(
                        200,
                        """
                        {
                          "content": [
                            {
                              "id": "b-42-$pageNum",
                              "seriesId": "s-42",
                              "name": "Vol.0${pageNum + 1}.cbz",
                              "metadata": {"title": "第 ${pageNum + 1} 卷", "number": "${pageNum + 1}"},
                              "media": {"pagesCount": 180, "mediaProfile": "DIVINA"}
                            }
                          ],
                          "totalElements": 36,
                          "totalPages": 3,
                          "number": $pageNum,
                          "size": $reqSize
                        }
                        """.trimIndent(),
                    )
                }
                req.path == "/api/v1/series/s-cover-1/thumbnail" -> {
                    coverRequestCount.incrementAndGet()
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("Cache-Control", "private, max-age=86400")
                        .body(sampleCoverPng)
                }
                req.path == "/api/v1/books/b-epub-1/file" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", EinkEpubExporter.EPUB_MIME_TYPE)
                    .setHeader("Content-Disposition", "attachment; filename=\"TextNovel.epub\"")
                    .body(epubPayload)
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        origin = ServerOrigin.parse(server.url())
        AppBootstrapPrefs(app).useEinkRemote(origin.url)
        PlatformCookieStore.setCookie(origin.url, "fk115_session=initial-tok-1; Path=/")
    }

    @After
    fun tearDown() {
        EinkEpubExporter.downloadClientOverrideForTest = null
        logoutGate.getAndSet(null)?.countDown()
        seriesListGate.getAndSet(null)?.countDown()
        server.close()
        PlatformCookieStore.clearAll()
        TofuCertStore.clearAll()
        AutoUpdateChecker.resetForTest(app)
        for (f in cleanupFiles) {
            f.deleteRecursively()
        }
        cleanupFiles.clear()
        File(app.cacheDir, EinkCoverLoader.COVER_CACHE_DIR_NAME).deleteRecursively()
        File(app.cacheDir, "shared_books").deleteRecursively()
        // Drain MainLooper & Compose GlobalSnapshotManager trampolines before Robolectric clears
        // the looper queue, preventing AndroidUiDispatcher.scheduledTrampolineDispatch wedging.
        Snapshot.sendApplyNotifications()
        testDispatcher.scheduler.runCurrent()
        shadowOf(Looper.getMainLooper()).idle()
        testDispatcher.scheduler.runCurrent()
        compose.waitForIdle()
        Snapshot.sendApplyNotifications()
        testDispatcher.scheduler.runCurrent()
        shadowOf(Looper.getMainLooper()).idle()
        testDispatcher.scheduler.runCurrent()
    }

    // -------------------------------------------------------------------------
    // 1. Cold-Start Direct Entry + 401 Preserves Offline Queue & Restores Route
    // -------------------------------------------------------------------------

    @Test
    fun coldStartDirectEntryAnd401PreservesOfflineQueueAndRestoresRouteAfterRelogin() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()

            // Cold start with saved origin + valid cookie goes straight to Shelf
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            assertEquals("u-1", shelfPrefsOf(activity).pinnedUserId)

            // Navigate to a specific deep route & page (SeriesDetail s-42, page 1)
            val targetRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 1)
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), targetRoute)
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() == targetRoute &&
                    detailBooksOf(activity).isNotEmpty()
            }

            // Enqueue pending offline progress for (origin, u-1)
            val queueStore = SharedPreferencesProgressQueueStore.forContext(app)
            val originKey = progressOriginKey(origin, false)
            val (writerId, seq) = queueStore.allocateOrder(originKey, "u-1")
            queueStore.upsert(
                originKey,
                "u-1",
                PersistedProgressEntry(
                    bookId = "b-offline",
                    seriesId = "s-42",
                    page = 19,
                    total = 40,
                    completed = false,
                    writerId = writerId,
                    sequence = seq,
                    updatedAt = System.currentTimeMillis(),
                ),
            )
            assertTrue(ReaderProgressReplayer.hasPending(app, origin, false, "u-1"))

            // Server session expires -> 401 on bookshelf reload
            forceUnauthorized.set(true)
            invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)

            waitUntil { stageOf(activity) is EinkAppStage.Login }
            val loginStage = stageOf(activity) as EinkAppStage.Login
            assertEquals(origin.url, loginStage.originUrl)
            assertTrue(
                "401 login banner must explain session expiry",
                loginStage.reason.orEmpty().contains("登录会话已失效"),
            )

            // Critical invariants on 401: offline queue MUST NOT be wiped & route MUST be remembered!
            assertTrue(
                "Offline progress queue must remain intact across 401",
                ReaderProgressReplayer.hasPending(app, origin, false, "u-1"),
            )
            assertEquals(
                "Current route must remain remembered across 401",
                targetRoute,
                routeStackOf(activity).lastOrNull(),
            )

            // Re-login with valid credentials restores server session, replays offline queue, and restores exact route!
            val reqCountBeforeRelogin = recordedRequests.size
            forceUnauthorized.set(false)
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "reader",
                "secret-pass",
            )

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    !ReaderProgressReplayer.hasPending(app, origin, false, "u-1") &&
                    recordedRequests.toList().drop(reqCountBeforeRelogin).any {
                        it.startsWith("GET /api/v1/series/s-42/books") && it.contains("page=1")
                    }
            }

            assertEquals("Exact route must be restored after re-login", targetRoute, routeStackOf(activity).lastOrNull())
            val postReloginReqs = recordedRequests.toList().drop(reqCountBeforeRelogin)
            assertTrue(
                "Expected remembered route /api/v1/series/s-42/books?page=1 to reload after re-login, got $postReloginReqs",
                postReloginReqs.any { it.startsWith("GET /api/v1/series/s-42/books") && it.contains("page=1") },
            )
            val patchCookiesSnapshot = progressPatchCookies.toList()
            assertTrue(
                "Expected offline progress PATCH to replay with refreshed session cookie, got $patchCookiesSnapshot",
                patchCookiesSnapshot.any { it.contains("fk115_session=relogin-tok-2") },
            )
        }
    }

    // -------------------------------------------------------------------------
    // 2. Explicit Logout & Switch Server Flush Queue + Scoped Cookie/Identity Clear
    // -------------------------------------------------------------------------

    @Test
    fun explicitLogoutAndSwitchServerFlushQueueAndClearOnlyCurrentOriginCredentials() {
        val otherOrigin = ServerOrigin.parse("https://other-nas.example.com:25600")
        PlatformCookieStore.setCookie(otherOrigin.url, "fk115_session=other-origin-tok; Path=/")
        EinkShelfPrefs.savePinnedIdentity(app, otherOrigin.url, "u-other", "bob")

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Enqueue pending offline progress that must flush BEFORE logout clears the session
            val queueStore = SharedPreferencesProgressQueueStore.forContext(app)
            val originKey = progressOriginKey(origin, false)
            val (writerId, seq) = queueStore.allocateOrder(originKey, "u-1")
            queueStore.upsert(
                originKey,
                "u-1",
                PersistedProgressEntry(
                    bookId = "b-flush-logout",
                    seriesId = "s-cover-1",
                    page = 8,
                    total = 20,
                    completed = false,
                    writerId = writerId,
                    sequence = seq,
                    updatedAt = System.currentTimeMillis(),
                ),
            )
            assertTrue(ReaderProgressReplayer.hasPending(app, origin, false, "u-1"))

            val reqStart = recordedRequests.size
            invokePrivate(activity, "handleLogout")
            waitUntil { stageOf(activity) is EinkAppStage.Login }

            val logoutSequence = recordedRequests.toList().drop(reqStart)
            val flushIdx = logoutSequence.indexOfFirst { it.startsWith("PATCH /api/v1/books/b-flush-logout/read-progress") }
            val logoutIdx = logoutSequence.indexOfFirst { it.startsWith("POST /admin/api/auth/logout") }
            assertTrue("Expected offline progress flush before logout; seq=$logoutSequence", flushIdx >= 0)
            assertTrue("Expected /admin/api/auth/logout call; seq=$logoutSequence", logoutIdx > flushIdx)
            assertFalse("Offline queue must be drained on explicit logout", ReaderProgressReplayer.hasPending(app, origin, false, "u-1"))

            // Current origin cookies & pinned identity cleared; other origin completely untouched!
            assertNull(PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/libraries"))
            assertEquals(
                "fk115_session=other-origin-tok",
                PlatformCookieStore.getCookieHeader(otherOrigin.url + "/api/v1/libraries"),
            )
            assertEquals("", EinkShelfPrefs.load(app, origin.url).pinnedUserId)
            assertEquals("", EinkShelfPrefs.load(app, origin.url).pinnedUsername)
            assertEquals("u-other", EinkShelfPrefs.load(app, otherOrigin.url).pinnedUserId)
            assertEquals("bob", EinkShelfPrefs.load(app, otherOrigin.url).pinnedUsername)
            assertEquals(listOf(EinkRoute.Home()), routeStackOf(activity))

            // Re-login and verify handleSwitchServer also clears only current origin while preserving other origin
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "reader",
                "secret-pass",
            )
            waitUntil { stageOf(activity) == EinkAppStage.Shelf && !pageLoadingOf(activity) }
            assertNotNull(PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/libraries"))

            invokePrivate(activity, "handleSwitchServer")
            waitUntil { stageOf(activity) is EinkAppStage.ServerSetup }

            assertNull(PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/libraries"))
            assertEquals("", EinkShelfPrefs.load(app, origin.url).pinnedUserId)
            assertEquals(
                "fk115_session=other-origin-tok",
                PlatformCookieStore.getCookieHeader(otherOrigin.url + "/api/v1/libraries"),
            )
            assertEquals("u-other", EinkShelfPrefs.load(app, otherOrigin.url).pinnedUserId)
            assertEquals("bob", EinkShelfPrefs.load(app, otherOrigin.url).pinnedUsername)
        }
    }

    // -------------------------------------------------------------------------
    // 3. onStop() Evicts Cover Memory LRU While Keeping Disk Cache Intact
    // -------------------------------------------------------------------------

    @Test
    fun onStopEvictsCoverMemoryLruWhilePreservingDiskCache() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
            val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    coverRequestCount.get() >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }

            val diskKey = EinkCoverLoader.diskKeyFor(
                origin = origin,
                resource = EinkCoverResource.SERIES,
                itemId = "s-cover-1",
                userId = "u-1",
                version = "1",
            )
            val diskFile = File(File(app.cacheDir, EinkCoverLoader.COVER_CACHE_DIR_NAME), "$diskKey.img")
            assertTrue("Expected cover file in disk cache before onStop()", diskFile.isFile && diskFile.length() > 0L)
            val diskBytesBeforeStop = diskFile.readBytes()
            val fetchesBeforeStop = coverRequestCount.get()
            assertFalse("coversReleasedForBackground must be false before onStop()", coversReleasedOf(activity))

            // Trigger real lifecycle onStop()
            controller.pause().stop()
            shadowOf(Looper.getMainLooper()).idle()

            assertTrue("coversReleasedForBackground must be true on onStop()", coversReleasedOf(activity))
            assertEquals("Memory LRU must be evicted to 0 bytes on onStop()", 0, memCache.size())
            assertTrue("Memory LRU snapshot must be empty on onStop()", memCache.snapshot().isEmpty())
            assertEquals("Compose UI cover slots must release Bitmap strong refs on onStop()", 0, loader.activeUiBitmapCount())
            assertTrue("Disk cache file must remain intact after onStop()", diskFile.isFile)
            assertArrayEquals(diskBytesBeforeStop, diskFile.readBytes())

            // Returning to foreground (onStart/onResume) reloads covers from disk cache with zero HTTP calls
            controller.restart().start().resume()
            waitUntil {
                !coversReleasedOf(activity) &&
                    coverSessionEpochOf(activity) >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }
            assertEquals(
                "Reload on onStart() after onStop() must hit disk cache without extra HTTP call",
                fetchesBeforeStop,
                coverRequestCount.get(),
            )
        }
    }

    @Test
    fun openNativeReaderEvictsCoverMemoryImmediatelyBeforeLaunchingReader() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
            val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    coverRequestCount.get() >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }

            // Calling openNativeReader must evict cover memory immediately (even before onStop fires).
            val opened = activity.openNativeReader(
                origin = origin,
                seriesId = "s-cover-1",
                bookId = "b-42-0",
                page = 1,
                incognito = false,
            )
            assertTrue("openNativeReader must succeed", opened)
            assertTrue("coversReleasedForBackground must flip true before launch", coversReleasedOf(activity))
            assertEquals("Cover memory LRU must be evicted immediately on openNativeReader", 0, memCache.size())
            assertTrue("Cover memory snapshot must be empty on openNativeReader", memCache.snapshot().isEmpty())
            assertEquals("UI cover bitmap slots must be released immediately", 0, loader.activeUiBitmapCount())

            val launched = shadowOf(activity).nextStartedActivity
            assertNotNull("Expected NativeReaderActivity launch intent", launched)
            assertEquals(NativeReaderActivity::class.java.name, launched.component?.className)
        }
    }

    // -------------------------------------------------------------------------
    // 4. Hardware Volume & Page Keys Consume Down/Up, Support Inversion & Auto Full Refresh
    // -------------------------------------------------------------------------

    @Test
    fun hardwareVolumeAndPageKeysConsumeDownAndUpSupportInversionAndTriggerAutoFullRefresh() {
        EinkShelfPrefs.save(
            app,
            EinkShelfPrefs(
                volumeKeysPageTurn = true,
                invertVolumeKeys = false,
                autoFullRefreshEveryPages = 3,
            ),
            origin.url,
        )

        val refreshHelper = EinkRefreshHelper.process
        val origSelected = fieldOf<Any?>(refreshHelper, "selected")
        val origRefreshHardware = fieldOf<Any?>(refreshHelper, "refreshHardware")
        val hardwareRefreshCalls = AtomicInteger(0)

        try {
            val spyProbe = EinkRefreshHelper.Probe(EinkRefreshHelper.Strategy.HARDWARE_VERADROID) {
                { _: View ->
                    hardwareRefreshCalls.incrementAndGet()
                    true
                }
            }
            val spyFn: (View) -> Boolean = { _ ->
                hardwareRefreshCalls.incrementAndGet()
                true
            }
            setField(refreshHelper, "selected", spyProbe)
            setField(refreshHelper, "refreshHardware", spyFn)

            Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        totalPagesOf(activity) == 5 &&
                        routeStackOf(activity).last().currentPage() == 0
                }
                hardwareRefreshCalls.set(0)

                // Turn #1: VOLUME_DOWN advances 0 -> 1; both ACTION_DOWN, repeat, and ACTION_UP return true
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertTrue(
                    "Repeated key-down must be consumed without double turning",
                    activity.dispatchKeyEvent(KeyEvent(0L, 0L, KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN, 1)),
                )
                assertTrue(
                    "ACTION_UP must be consumed to suppress Android volume HUD",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_DOWN)),
                )
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals(0, hardwareRefreshCalls.get())

                // Turn #2: PAGE_DOWN advances 1 -> 2
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 2 }
                assertEquals(0, hardwareRefreshCalls.get())

                // Turn #3: PAGE_UP retreats 2 -> 1 -> hits autoFullRefreshEveryPages = 3!
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals("3rd page turn must trigger hardware full refresh", 1, hardwareRefreshCalls.get())

                // Turn #4: VOLUME_UP retreats 1 -> 0
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 0 }
                assertEquals(1, hardwareRefreshCalls.get())

                // Enable invertVolumeKeys: VOLUME_UP now goes next (0 -> 1), VOLUME_DOWN goes prev (1 -> 0)
                val inverted = shelfPrefsOf(activity).copy(invertVolumeKeys = true)
                invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), inverted)

                // Turn #5: inverted VOLUME_UP -> page 1
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals(1, hardwareRefreshCalls.get())

                // Turn #6: inverted VOLUME_DOWN -> page 0 -> triggers 2nd hardware full refresh!
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 0 }
                assertEquals("6th page turn must trigger 2nd hardware full refresh", 2, hardwareRefreshCalls.get())

                // Dedicated PAGE_DOWN / PAGE_UP stay unaffected by invertVolumeKeys
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }

                // Disabling volumeKeysPageTurn stops intercepting volume keys,
                // while dedicated KEYCODE_PAGE_DOWN / KEYCODE_PAGE_UP continue turning bookshelf pages.
                val disabled = shelfPrefsOf(activity).copy(volumeKeysPageTurn = false)
                invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), disabled)
                assertFalse(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertFalse(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertEquals(1, routeStackOf(activity).last().currentPage())

                assertTrue(
                    "Dedicated KEYCODE_PAGE_DOWN must keep turning pages when volumeKeysPageTurn=false",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)),
                )
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 2 }

                assertTrue(
                    "Dedicated KEYCODE_PAGE_UP must keep turning pages when volumeKeysPageTurn=false",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_UP)),
                )
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
            }
        } finally {
            setField(refreshHelper, "selected", origSelected)
            setField(refreshHelper, "refreshHardware", origRefreshHardware)
        }
    }

    // -------------------------------------------------------------------------
    // 5. Non-Comic EPUB Export Without DocumentsUI Falls Back to Public Downloads
    // -------------------------------------------------------------------------

    @Test
    fun nonComicEpubExportWithoutDocumentsUiFallsBackToPublicDownloadsWithoutException() {
        assertFalse(
            "Robolectric default PackageManager should have no ACTION_CREATE_DOCUMENT receiver",
            EinkEpubExporter.hasSafDocumentPicker(app, "TextNovel.epub"),
        )

        var fakeMediaProvider: FakeMediaStoreDownloadsProvider? = null
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val mediaTempDir = File(
                System.getProperty("java.io.tmpdir"),
                "eink-mediastore-${UUID.randomUUID()}",
            ).apply { mkdirs() }
            cleanupFiles.add(mediaTempDir)
            fakeMediaProvider = FakeMediaStoreDownloadsProvider(app, mediaTempDir)
            ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, fakeMediaProvider)
        } else {
            shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        }

        val epubBook = EinkBookItem(
            id = "b-epub-1",
            seriesId = "s-42",
            seriesTitle = "迷宫饭",
            name = "TextNovel.epub",
            title = "轻小说特典",
            pagesCount = 0,
            mediaProfile = "EPUB",
            epubLayout = "reflow",
            fileDownloadUrl = "/api/v1/books/b-epub-1/file",
        )
        assertTrue("Reflow EPUB must be classified as non-comic EPUB", epubBook.isTextOrDrmEpub)

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil { stageOf(activity) == EinkAppStage.Shelf && !pageLoadingOf(activity) }

            invokePrivate(activity, "openEpubDialog", arrayOf(EinkBookItem::class.java), epubBook)
            invokePrivate(
                activity,
                "startEpubAction",
                arrayOf(EinkBookItem::class.java, Boolean::class.javaPrimitiveType!!),
                epubBook,
                true,
            )

            waitUntil { epubDialogStateOf(activity) is EinkEpubDialogState.Done }
            val done = epubDialogStateOf(activity) as EinkEpubDialogState.Done
            assertTrue(
                "Expected fallback export message targeting Downloads/MangaAlpha, got: ${done.message}",
                done.message.contains("Downloads/MangaAlpha/"),
            )
            assertNull(
                "Must not launch missing ACTION_CREATE_DOCUMENT activity",
                shadowOf(activity).nextStartedActivity,
            )

            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val provider = requireNotNull(fakeMediaProvider)
                assertEquals(Environment.DIRECTORY_DOWNLOADS + "/MangaAlpha", provider.lastRelativePath)
                assertEquals(EinkEpubExporter.EPUB_MIME_TYPE, provider.lastMimeType)
                assertEquals(1, provider.insertedPendingFlag)
                assertEquals(0, provider.updatedPendingFlag)
                val exported = requireNotNull(provider.lastWrittenFile)
                assertTrue(exported.isFile)
                assertArrayEquals(epubPayload, exported.readBytes())
            } else {
                @Suppress("DEPRECATION")
                val downloadsDir = File(
                    Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS),
                    "MangaAlpha",
                )
                val exportedName = done.message.substringAfter("Downloads/MangaAlpha/")
                val exportedFile = File(downloadsDir, exportedName)
                cleanupFiles.add(exportedFile)
                assertTrue("Expected exported EPUB at ${exportedFile.absolutePath}", exportedFile.isFile)
                assertArrayEquals(epubPayload, exportedFile.readBytes())
            }

            // Also confirm openInExternalReader handles missing external EPUB reader cleanly without throwing
            val downloaded = fieldOf<EinkDownloadedEpub?>(activity, "pendingDownloadedEpub")
            assertNotNull(downloaded)
            val (opened, message) = EinkEpubExporter.openInExternalReader(activity, downloaded!!)
            assertFalse(opened)
            assertTrue(message.contains("未找到可用的 EPUB 阅读器"))
        }
    }

    // -------------------------------------------------------------------------
    // 6. [P0 · R2] SeriesDetail needMeta=true 401 on async api.series() Never Crashes SupervisorJob
    // -------------------------------------------------------------------------

    @Test
    fun seriesDetailNeedMeta401OnAsyncSeriesEndpointTransitionsToLoginWithoutCrashing() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Enqueue pending offline progress that must survive 401
            val queueStore = SharedPreferencesProgressQueueStore.forContext(app)
            val originKey = progressOriginKey(origin, false)
            val (writerId1, seq1) = queueStore.allocateOrder(originKey, "u-1")
            queueStore.upsert(
                originKey,
                "u-1",
                PersistedProgressEntry(
                    bookId = "b-meta-401-a",
                    seriesId = "s-42",
                    page = 11,
                    total = 30,
                    completed = false,
                    writerId = writerId1,
                    sequence = seq1,
                    updatedAt = System.currentTimeMillis(),
                ),
            )
            assertTrue(ReaderProgressReplayer.hasPending(app, origin, false, "u-1"))

            // Case A: First entry to SeriesDetail (needMeta == true) where ONLY GET /api/v1/series/s-42 returns 401
            // while /books and /versions return 200 -> async child must NOT escape to SupervisorJob and crash!
            forceSeriesMetaUnauthorized.set(true)
            val targetRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 0)
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), targetRoute)

            waitUntil { stageOf(activity) is EinkAppStage.Login }
            val loginFirst = stageOf(activity) as EinkAppStage.Login
            assertEquals(origin.url, loginFirst.originUrl)
            assertTrue(loginFirst.reason.orEmpty().contains("登录会话已失效"))
            assertEquals(targetRoute, routeStackOf(activity).lastOrNull())
            assertTrue(
                "Offline progress queue must remain intact when async api.series() returns 401",
                ReaderProgressReplayer.hasPending(app, origin, false, "u-1"),
            )

            // Re-login and load SeriesDetail cleanly
            forceSeriesMetaUnauthorized.set(false)
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "reader",
                "secret-pass",
            )
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    detailBooksOf(activity).isNotEmpty()
            }

            // Case B: Returning from reader triggers onResume -> loadCurrentRoute(silent = true) (needMeta == true)
            val (writerId2, seq2) = queueStore.allocateOrder(originKey, "u-1")
            queueStore.upsert(
                originKey,
                "u-1",
                PersistedProgressEntry(
                    bookId = "b-meta-401-b",
                    seriesId = "s-42",
                    page = 22,
                    total = 30,
                    completed = false,
                    writerId = writerId2,
                    sequence = seq2,
                    updatedAt = System.currentTimeMillis(),
                ),
            )
            forceSeriesMetaUnauthorized.set(true)
            setField(activity, "returnedFromReader", true)
            controller.pause().resume()

            waitUntil { stageOf(activity) is EinkAppStage.Login }
            val loginResume = stageOf(activity) as EinkAppStage.Login
            assertEquals(origin.url, loginResume.originUrl)
            assertEquals(targetRoute, routeStackOf(activity).lastOrNull())
            assertTrue(
                "Offline progress queue must remain intact across silent onResume 401",
                ReaderProgressReplayer.hasPending(app, origin, false, "u-1"),
            )
        }
    }

    // -------------------------------------------------------------------------
    // 7. [P2 · R1] LMK Process Kill Reconstruction of NativeReaderActivity Calls ServerHttp.init
    // -------------------------------------------------------------------------

    @Test
    fun nativeReaderLmkProcessRestartRestoresPersistedCookieAndTofuViaServerHttpInit() {
        val selfSignedOrigin = "https://self-signed-lmk.example.com:8443"
        val expectedFingerprint = "ab".repeat(32)
        TofuCertStore.pin(selfSignedOrigin, expectedFingerprint)

        // Compute sessionKey before simulated LMK process death (persisted cookie already written in setUp)
        val expectedSessionKey = ReaderPreferences.Session(origin, false).key
        assertTrue("Expected non-blank sessionKey before LMK death", expectedSessionKey.isNotBlank())

        // Simulate LMK wiping process memory (both PlatformCookieStore and TofuCertStore)
        PlatformCookieStore.resetMemoryForTest()
        TofuCertStore.resetMemoryForTest()
        assertNull(PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/users/me"))
        assertNull(TofuCertStore.getPinnedFingerprint(selfSignedOrigin))

        val intent = Intent(app, NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", false)
            .putExtra("sessionKey", expectedSessionKey)
            .putExtra("seriesId", "s-42")
            .putExtra("bookId", "b-42-0")
            .putExtra("page", 1)
            .putExtra("incognito", false)
            .putExtra("einkMode", true)
        val savedState = Bundle().apply {
            putString("bookId", "b-42-0")
            putInt("page", 2)
            putString("userId", "u-1")
        }

        Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
            val reader = controller.create(savedState).start().resume().visible().get()
            shadowOf(Looper.getMainLooper()).idle()

            assertEquals(
                "NativeReaderActivity.onCreate must restore persisted cookie via ServerHttp.init",
                "fk115_session=initial-tok-1",
                PlatformCookieStore.getCookieHeader(origin.url + "/api/v1/users/me"),
            )
            assertEquals(
                "NativeReaderActivity.onCreate must restore pinned TOFU fingerprint via ServerHttp.init",
                expectedFingerprint,
                TofuCertStore.getPinnedFingerprint(selfSignedOrigin),
            )
            assertFalse(
                "NativeReaderActivity must NOT finish() after LMK recreation when persisted cookie matches sessionKey",
                reader.isFinishing,
            )
        }
    }

    // -------------------------------------------------------------------------
    // 8. [P2 · R2] Logout & Switch-Server Immediately Enter Transition Stage and Block Shelf Reload
    // -------------------------------------------------------------------------

    @Test
    fun logoutAndSwitchServerEnterCheckingTransitionImmediatelyAndPreventStaleShelfReload() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            val gate1 = CountDownLatch(1)
            logoutGate.set(gate1)
            try {
                invokePrivate(activity, "handleLogout")
                val stageDuringLogout = stageOf(activity)
                assertTrue("Expected Checking transition stage during logout, got $stageDuringLogout", stageDuringLogout is EinkAppStage.Checking)
                assertEquals("正在退出登录…", (stageDuringLogout as EinkAppStage.Checking).message)
                assertFalse(stageDuringLogout.allowSwitchServer)

                // Back action & loadCurrentRoute must NOT return to Shelf or start a loadJob mid-logout
                assertTrue(invokePrivate(activity, "handleBackAction") as Boolean)
                assertTrue(stageOf(activity) is EinkAppStage.Checking)
                val reqCountWhileFlushing = recordedRequests.size
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(stageDuringLogout, stageOf(activity))
                assertTrue(
                    "loadCurrentRoute must not fetch shelf endpoints during logout flush",
                    recordedRequests.toList().drop(reqCountWhileFlushing)
                        .none { it.startsWith("GET /admin/api/bookshelf/") },
                )
            } finally {
                gate1.countDown()
                logoutGate.set(null)
            }
            waitUntil { stageOf(activity) is EinkAppStage.Login }

            // Re-login and verify handleSwitchServer transition guard as well
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "reader",
                "secret-pass",
            )
            waitUntil { stageOf(activity) == EinkAppStage.Shelf && !pageLoadingOf(activity) }

            val gate2 = CountDownLatch(1)
            logoutGate.set(gate2)
            try {
                invokePrivate(activity, "handleSwitchServer")
                val stageDuringSwitch = stageOf(activity)
                assertTrue("Expected Checking transition stage during switch server, got $stageDuringSwitch", stageDuringSwitch is EinkAppStage.Checking)
                assertEquals("正在切换服务器…", (stageDuringSwitch as EinkAppStage.Checking).message)
                assertFalse(stageDuringSwitch.allowSwitchServer)
                assertTrue(invokePrivate(activity, "handleBackAction") as Boolean)
                assertEquals(stageDuringSwitch, stageOf(activity))
            } finally {
                gate2.countDown()
                logoutGate.set(null)
            }
            waitUntil { stageOf(activity) is EinkAppStage.ServerSetup }
        }
    }

    // -------------------------------------------------------------------------
    // 9. [P2-2] 409 USER_CONTEXT_MISMATCH Resets pinnedUserId, Preserves Queue & Relogins
    // -------------------------------------------------------------------------

    @Test
    fun conflict409UserContextMismatchResetsPinnedUserIdPreservesQueueAndRestoresRouteOnRelogin() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            assertEquals("u-1", shelfPrefsOf(activity).pinnedUserId)

            val targetRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 1)
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), targetRoute)
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() == targetRoute &&
                    detailBooksOf(activity).isNotEmpty()
            }

            // Enqueue pending offline progress for (origin, u-1)
            val queueStore = SharedPreferencesProgressQueueStore.forContext(app)
            val originKey = progressOriginKey(origin, false)
            val (writerId, seq) = queueStore.allocateOrder(originKey, "u-1")
            queueStore.upsert(
                originKey,
                "u-1",
                PersistedProgressEntry(
                    bookId = "b-offline-409",
                    seriesId = "s-42",
                    page = 12,
                    total = 32,
                    completed = false,
                    writerId = writerId,
                    sequence = seq,
                    updatedAt = System.currentTimeMillis(),
                ),
            )
            assertTrue(ReaderProgressReplayer.hasPending(app, origin, false, "u-1"))

            // Trigger 409 USER_CONTEXT_MISMATCH -> handleUnauthorized() resets pinnedUserId & keeps queue/route
            forceUserContextMismatch.set(true)
            invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)

            waitUntil { stageOf(activity) is EinkAppStage.Login }
            assertEquals("", shelfPrefsOf(activity).pinnedUserId)
            assertEquals("", EinkShelfPrefs.load(app, origin.url).pinnedUserId)
            assertTrue(
                "Offline progress queue must remain intact on 409 USER_CONTEXT_MISMATCH",
                ReaderProgressReplayer.hasPending(app, origin, false, "u-1"),
            )
            assertEquals(targetRoute, routeStackOf(activity).lastOrNull())

            // Re-login restores pinnedUserId, exact remembered route, and drains offline progress queue
            forceUserContextMismatch.set(false)
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "reader",
                "secret-pass",
            )
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    !ReaderProgressReplayer.hasPending(app, origin, false, "u-1")
            }
            assertEquals("u-1", shelfPrefsOf(activity).pinnedUserId)
            assertEquals(targetRoute, routeStackOf(activity).lastOrNull())
        }
    }

    // -------------------------------------------------------------------------
    // 9b. [Rev-P1-2] 409 Return to Setup & Reconnect as Different User Clears Cross-Account State
    // -------------------------------------------------------------------------

    @Test
    fun revP1_2Conflict409ReturnToSetupReconnectAsDifferentUserClearsCrossAccountState() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
            val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty() &&
                    memCache.size() > 0
            }
            assertEquals("u-1", shelfPrefsOf(activity).pinnedUserId)
            val u1CacheKeys = memCache.snapshot().keys.toSet()
            assertTrue("Expected u-1 cover cached in memory LRU", u1CacheKeys.isNotEmpty())

            // Navigate into deep SeriesDetail route for u-1.
            val targetRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 1)
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), targetRoute)
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() == targetRoute &&
                    detailBooksOf(activity).isNotEmpty()
            }

            // Trigger 409 USER_CONTEXT_MISMATCH -> handleUnauthorized clears pinnedUserId while retaining
            // lastAuthenticatedUserId ("u-1") and deep routeStack.
            forceUserContextMismatch.set(true)
            invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
            waitUntil { stageOf(activity) is EinkAppStage.Login }
            assertEquals("", shelfPrefsOf(activity).pinnedUserId)
            assertEquals(targetRoute, routeStackOf(activity).lastOrNull())

            // User goes back to ServerSetup and reconnects when server cookie authenticates as a DIFFERENT user (u-2).
            forceUserContextMismatch.set(false)
            activeAuthUser.set("u-2" to "bob")
            invokePrivate(
                activity,
                "connectAndCheckOrigin",
                arrayOf(
                    ServerOrigin::class.java,
                    Boolean::class.javaPrimitiveType!!,
                    Boolean::class.javaPrimitiveType!!,
                ),
                origin,
                true,
                true,
            )

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    shelfPrefsOf(activity).pinnedUserId == "u-2"
            }

            assertEquals("u-2", shelfPrefsOf(activity).pinnedUserId)
            assertEquals("bob", shelfPrefsOf(activity).pinnedUsername)
            assertEquals(
                "Cross-account reconnect must reset routeStack back to Home",
                listOf(EinkRoute.Home()),
                routeStackOf(activity),
            )
            assertTrue(
                "Previous user's SeriesDetail books must be cleared in memory",
                detailBooksOf(activity).isEmpty(),
            )
            assertNull(
                "Previous user's detailSeries must be cleared in memory",
                invokePrivate(activity, "getDetailSeries") as EinkSeriesItem?,
            )
            val postReconnectKeys = memCache.snapshot().keys
            assertTrue(
                "Previous user's memory cover LRU entries must be evicted on cross-account reconnect; old=$u1CacheKeys new=$postReconnectKeys",
                postReconnectKeys.none { it in u1CacheKeys },
            )
        }
    }

    // -------------------------------------------------------------------------
    // 9c. [Rev-P1-2] Cross-Origin Switch from Login->Back->ServerSetup Clears All In-Memory State
    // -------------------------------------------------------------------------

    @Test
    fun revP1_2Conflict409BackToSetupConnectOtherOriginWithSavedPinnedUserClearsMemoryState() {
        val originBAuth = AtomicReference("u-2" to "bob")
        val originBAuthenticated = AtomicBoolean(true)
        val serverB = LocalTestHttpServer { req ->
            when {
                req.path == "/admin/api/auth/status" -> {
                    if (originBAuthenticated.get()) {
                        val (uid, uname) = originBAuth.get()
                        json(
                            200,
                            """{"claimed":true,"authenticated":true,"userId":"$uid","username":"$uname","isAdmin":false,"version":"4.4.0"}""",
                        )
                    } else {
                        json(200, """{"claimed":true,"authenticated":false,"version":"4.4.0"}""")
                    }
                }
                req.path == "/admin/api/me/devices/register" && req.method == "POST" ->
                    LocalTestHttpServer.Response(204, "No Content")
                req.path == "/api/v1/users/me" -> {
                    val (uid, _) = originBAuth.get()
                    json(200, """{"id":"$uid","roles":["USER"]}""")
                }
                req.path == "/api/v1/libraries" -> json(
                    200,
                    """[{"id":"lib-b","name":"远程书库 B","providerType":"local"}]""",
                )
                req.path == "/admin/api/bookshelf/series" -> json(
                    200,
                    """
                    {
                      "content": [
                        {
                          "id": "s-origin-b",
                          "libraryId": "lib-b",
                          "name": "服务器 B 作品",
                          "booksCount": 3,
                          "booksReadCount": 0,
                          "metadata": {"title": "服务器 B 作品", "summary": "Origin B"}
                        }
                      ],
                      "totalElements": 1,
                      "totalPages": 1,
                      "number": 0,
                      "size": 6
                    }
                    """.trimIndent(),
                )
                req.path == "/api/v1/series/s-origin-b/thumbnail" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "image/png")
                    .body(sampleCoverPng)
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }

        try {
            val originB = ServerOrigin.parse(serverB.url())
            assertTrue("Expected distinct origin URLs", origin.url != originB.url)

            // Pre-seed originB with saved pinnedUserId="u-2" (matching originB's cookie identity)
            // so the old buggy code would mask originA's "u-1" with originB's loadedPrefs.pinnedUserId!
            EinkShelfPrefs.savePinnedIdentity(app, originB.url, "u-2", "bob")
            PlatformCookieStore.setCookie(originB.url, "fk115_session=origin-b-tok; Path=/")

            Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
                val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        seriesItemsOf(activity).isNotEmpty() &&
                        memCache.size() > 0
                }
                assertEquals("u-1", shelfPrefsOf(activity).pinnedUserId)
                val originACacheKeys = memCache.snapshot().keys.toSet()
                assertTrue("Expected originA cover in memory LRU", originACacheKeys.isNotEmpty())

                // Populate originA libraries and deep SeriesDetail route.
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries())
                waitUntil { !pageLoadingOf(activity) && librariesOf(activity).isNotEmpty() }
                assertEquals("lib-1", librariesOf(activity).first().id)

                val deepRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 0)
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), deepRoute)
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).size == 3 &&
                        (routeStackOf(activity).lastOrNull() as? EinkRoute.SeriesDetail)?.seriesId == "s-42" &&
                        detailSeriesOf(activity)?.id == "s-42" &&
                        detailBooksOf(activity).isNotEmpty()
                }

                // 409 USER_CONTEXT_MISMATCH on originA -> Login(originA) -> Back -> ServerSetup(originA).
                forceUserContextMismatch.set(true)
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                waitUntil { stageOf(activity) is EinkAppStage.Login }
                assertTrue(invokePrivate(activity, "handleBackAction") as Boolean)
                assertTrue(stageOf(activity) is EinkAppStage.ServerSetup)

                // Connect to originB (whose saved pinnedUserId="u-2" matches originB's auth status!).
                invokePrivate(activity, "handleConnectRequest", arrayOf(String::class.java), originB.url)
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        shelfPrefsOf(activity).pinnedUserId == "u-2" &&
                        seriesItemsOf(activity).any { it.id == "s-origin-b" }
                }

                assertEquals("Cross-origin connect must reset routeStack to Home", listOf(EinkRoute.Home()), routeStackOf(activity))
                assertTrue("Cross-origin connect must clear originA libraries", librariesOf(activity).isEmpty())
                assertFalse("Cross-origin connect must reset librariesLoaded", librariesLoadedOf(activity))
                assertNull("Cross-origin connect must clear originA detailSeries", detailSeriesOf(activity))
                assertTrue("Cross-origin connect must clear originA detailBooks", detailBooksOf(activity).isEmpty())
                val keysAfterOriginB = memCache.snapshot().keys
                assertTrue(
                    "Cross-origin connect must evict originA cover LRU entries; old=$originACacheKeys new=$keysAfterOriginB",
                    keysAfterOriginB.none { it in originACacheKeys },
                )

                // Now test the unauthenticated cross-origin branch (originB -> originA where originA is unauthenticated
                // or originB -> originA -> originB unauthenticated): switch back to originA first, then to unauthenticated originB.
                forceUserContextMismatch.set(false)
                // Populate originB libraries & push a deep route before switching to unauthenticated originB/originA.
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries())
                waitUntil { !pageLoadingOf(activity) && librariesOf(activity).any { it.id == "lib-b" } }

                // Switch back to originA (authenticated as u-1), then test SAME userId ("u-1") on originB!
                invokePrivate(activity, "connectAndCheckOrigin", arrayOf(ServerOrigin::class.java, Boolean::class.javaPrimitiveType!!, Boolean::class.javaPrimitiveType!!), origin, true, true)
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        shelfPrefsOf(activity).pinnedUserId == "u-1" &&
                        seriesItemsOf(activity).any { it.id == "s-cover-1" } &&
                        memCache.size() > 0
                }
                val originACacheKeysRound2 = memCache.snapshot().keys.toSet()

                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries())
                waitUntil { !pageLoadingOf(activity) && librariesOf(activity).any { it.id == "lib-1" } }
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), deepRoute)
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).size == 3 &&
                        (routeStackOf(activity).lastOrNull() as? EinkRoute.SeriesDetail)?.seriesId == "s-42" &&
                        detailSeriesOf(activity)?.id == "s-42"
                }

                // Trigger 401 on originA -> Login -> Back -> ServerSetup -> connect originB with SAME userId "u-1"!
                forceUnauthorized.set(true)
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                waitUntil { stageOf(activity) is EinkAppStage.Login }
                assertTrue(invokePrivate(activity, "handleBackAction") as Boolean)
                assertTrue(stageOf(activity) is EinkAppStage.ServerSetup)

                originBAuth.set("u-1" to "reader-on-b")
                EinkShelfPrefs.savePinnedIdentity(app, originB.url, "u-1", "reader-on-b")
                invokePrivate(activity, "handleConnectRequest", arrayOf(String::class.java), originB.url)
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        shelfPrefsOf(activity).pinnedUsername == "reader-on-b" &&
                        seriesItemsOf(activity).any { it.id == "s-origin-b" }
                }

                assertEquals(
                    "Cross-origin connect with identical userId ('u-1') must still reset routeStack to Home",
                    listOf(EinkRoute.Home()),
                    routeStackOf(activity),
                )
                assertTrue("Cross-origin connect with identical userId must clear originA libraries", librariesOf(activity).isEmpty())
                assertFalse("Cross-origin connect with identical userId must reset librariesLoaded", librariesLoadedOf(activity))
                assertNull("Cross-origin connect with identical userId must clear originA detailSeries", detailSeriesOf(activity))
                assertTrue("Cross-origin connect with identical userId must clear originA detailBooks", detailBooksOf(activity).isEmpty())
                val keysAfterSameIdOriginB = memCache.snapshot().keys
                assertTrue(
                    "Cross-origin connect with identical userId must evict originA covers; old=$originACacheKeysRound2 new=$keysAfterSameIdOriginB",
                    keysAfterSameIdOriginB.none { it in originACacheKeysRound2 },
                )

                // Finally, verify unauthenticated cross-origin connect also clears in-memory state + pinned identity!
                forceUnauthorized.set(false)
                invokePrivate(activity, "connectAndCheckOrigin", arrayOf(ServerOrigin::class.java, Boolean::class.javaPrimitiveType!!, Boolean::class.javaPrimitiveType!!), origin, true, true)
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        seriesItemsOf(activity).any { it.id == "s-cover-1" }
                }
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries())
                waitUntil { !pageLoadingOf(activity) && librariesOf(activity).any { it.id == "lib-1" } }
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), deepRoute)
                waitUntil { !pageLoadingOf(activity) && detailSeriesOf(activity)?.id == "s-42" }

                forceUnauthorized.set(true)
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                waitUntil { stageOf(activity) is EinkAppStage.Login }
                assertTrue(invokePrivate(activity, "handleBackAction") as Boolean)
                assertTrue(stageOf(activity) is EinkAppStage.ServerSetup)

                originBAuthenticated.set(false)
                EinkShelfPrefs.savePinnedIdentity(app, originB.url, "u-stale", "stale-user")
                invokePrivate(activity, "handleConnectRequest", arrayOf(String::class.java), originB.url)
                waitUntil {
                    val s = stageOf(activity)
                    s is EinkAppStage.Login && s.originUrl == originB.url
                }

                assertEquals(listOf(EinkRoute.Home()), routeStackOf(activity))
                assertTrue("Unauthenticated cross-origin connect must clear originA libraries", librariesOf(activity).isEmpty())
                assertNull("Unauthenticated cross-origin connect must clear originA detailSeries", detailSeriesOf(activity))
                assertEquals("Unauthenticated cross-origin connect must clear in-memory pinnedUserId", "", shelfPrefsOf(activity).pinnedUserId)
                assertEquals("Unauthenticated cross-origin connect must clear in-memory pinnedUsername", "", shelfPrefsOf(activity).pinnedUsername)
                assertEquals("Unauthenticated cross-origin connect must clear lastAuthenticatedUserId", "", fieldOf<String>(activity, "lastAuthenticatedUserId"))
                assertEquals("Unauthenticated cross-origin connect must evict cover memory LRU", 0, memCache.size())
            }
        } finally {
            serverB.close()
        }
    }

    // -------------------------------------------------------------------------
    // 10. [P2-2] startEpubAction Catches TofuCertificateUntrustedException & Retries After Trust
    // -------------------------------------------------------------------------

    @Test
    fun startEpubActionCatchesTofuCertChangeAndRetriesDownloadAfterTrust() {
        var fakeMediaProvider: FakeMediaStoreDownloadsProvider? = null
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val mediaTempDir = File(
                System.getProperty("java.io.tmpdir"),
                "eink-mediastore-tofu-${UUID.randomUUID()}",
            ).apply { mkdirs() }
            cleanupFiles.add(mediaTempDir)
            fakeMediaProvider = FakeMediaStoreDownloadsProvider(app, mediaTempDir)
            ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, fakeMediaProvider)
        } else {
            shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        }

        val expectedFingerprint = "cd".repeat(32)
        val tofuError = TofuCertificateUntrustedException(
            originUrl = origin.url,
            sha256Hex = expectedFingerprint,
            subjectDn = "CN=rotated-eink.example.com",
            issuerDn = "CN=Self-Signed CA",
            notBeforeMs = 1735689600000L,
            notAfterMs = 1798761600000L,
            fingerprintChanged = true,
        )
        val downloadAttempts = AtomicInteger(0)
        EinkEpubExporter.downloadClientOverrideForTest = OkHttpClient.Builder()
            .addInterceptor { chain ->
                downloadAttempts.incrementAndGet()
                val pinned = TofuCertStore.getPinnedFingerprint(origin.url)
                if (pinned != expectedFingerprint) {
                    throw SSLHandshakeException("certificate changed").apply { initCause(tofuError) }
                }
                Response.Builder()
                    .request(chain.request())
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .header("Content-Type", EinkEpubExporter.EPUB_MIME_TYPE)
                    .header("Content-Disposition", "attachment; filename=\"RotatedTofu.epub\"")
                    .body(epubPayload.toResponseBody(EinkEpubExporter.EPUB_MIME_TYPE.toMediaType()))
                    .build()
            }
            .build()

        val epubBook = EinkBookItem(
            id = "b-epub-tofu",
            seriesId = "s-42",
            seriesTitle = "迷宫饭",
            name = "RotatedTofu.epub",
            title = "证书变更测试电子书",
            pagesCount = 0,
            mediaProfile = "EPUB",
            epubLayout = "reflow",
            fileDownloadUrl = "/api/v1/books/b-epub-tofu/file",
        )

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil { stageOf(activity) == EinkAppStage.Shelf && !pageLoadingOf(activity) }

            invokePrivate(activity, "openEpubDialog", arrayOf(EinkBookItem::class.java), epubBook)
            invokePrivate(
                activity,
                "startEpubAction",
                arrayOf(EinkBookItem::class.java, Boolean::class.javaPrimitiveType!!),
                epubBook,
                true,
            )

            waitUntil { pendingTofuErrorOf(activity) != null }
            val captured = requireNotNull(pendingTofuErrorOf(activity))
            assertEquals(expectedFingerprint, captured.sha256Hex)
            assertTrue(captured.fingerprintChanged)
            assertEquals(EinkEpubDialogState.Idle, epubDialogStateOf(activity))
            assertEquals(1, downloadAttempts.get())

            // User trusts rotated certificate -> handleTrustTofuCertificate pins fingerprint & retries EPUB export!
            invokePrivate(
                activity,
                "handleTrustTofuCertificate",
                arrayOf(TofuCertificateUntrustedException::class.java),
                captured,
            )
            waitUntil {
                pendingTofuErrorOf(activity) == null &&
                    epubDialogStateOf(activity) is EinkEpubDialogState.Done
            }
            assertEquals(2, downloadAttempts.get())
            assertEquals(expectedFingerprint, TofuCertStore.getPinnedFingerprint(origin.url))
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                assertArrayEquals(epubPayload, requireNotNull(fakeMediaProvider?.lastWrittenFile).readBytes())
            } else {
                val done = epubDialogStateOf(activity) as EinkEpubDialogState.Done
                @Suppress("DEPRECATION")
                val downloadsDir = File(
                    Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS),
                    "MangaAlpha",
                )
                val exportedFile = File(downloadsDir, done.message.substringAfter("Downloads/MangaAlpha/"))
                cleanupFiles.add(exportedFile)
                assertTrue(exportedFile.isFile)
                assertArrayEquals(epubPayload, exportedFile.readBytes())
            }
        }
    }

    // -------------------------------------------------------------------------
    // 11. Per-Route-Layer Pagination Isolation & Anti-Crosstalk Regression Suite
    // -------------------------------------------------------------------------

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun libraryPage5ToSeriesDetailAndBackPreservesExactPageAndZeroCrossSizeRequests() {
        shelfTotalElements.set(90) // 10 pages at size=9, only 8 pages at size=12
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Open Libraries at page=4 (5th page of 10)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            val listEntryBefore = routeEntriesOf(activity).last()
            assertEquals("Expected Libraries to measure 9 tiles/page on 600x1020", 9, listEntryBefore.pageSize)
            assertEquals("Expected Libraries to stay on page=4 (5th page)", 4, listEntryBefore.route.currentPage())
            assertEquals("Expected 10 total pages for 90 items at size=9", 10, totalPagesOf(activity))
            assertEquals("Pure navigation must keep layoutEpoch=0", 0, layoutEpochOf(activity))

            // Enter SeriesDetail (no filter bars, no bottom nav -> measures 12 tiles/page)
            val reqBeforePush = recordedRequests.size
            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() == EinkRoute.SeriesDetail(seriesId = "s-42", page = 0) &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    detailBooksOf(activity).isNotEmpty()
            }

            val detailEntry = routeEntriesOf(activity).last()
            assertEquals("Expected SeriesDetail to measure 12 tiles/page on 600x1020", 12, detailEntry.pageSize)
            assertEquals("Pushing SeriesDetail must never bump layoutEpoch", 0, layoutEpochOf(activity))
            val pushReqs = recordedRequests.toList().drop(reqBeforePush)
            val detailBookReqs = pushReqs.filter { it.startsWith("GET /api/v1/series/s-42/books") }
            assertEquals("pushRoute must send exactly one SeriesDetail books request after measuring; reqs=$detailBookReqs", 1, detailBookReqs.size)
            assertEquals("SeriesDetail request must use its own measured size=12, never stale size=9", 12, extractQueryInt(detailBookReqs.single(), "size", -1))

            // Pop back to Libraries -> must restore exact page=4, size=9 with zero size=12 requests!
            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            val listEntryAfter = routeEntriesOf(activity).last()
            assertEquals("Returning from SeriesDetail must preserve exact page=4 (never jump to page 10)", 4, listEntryAfter.route.currentPage())
            assertEquals("Returning from SeriesDetail must keep Libraries pageSize=9", 9, listEntryAfter.pageSize)
            assertEquals("Returning from SeriesDetail must keep layoutEpoch=0", 0, layoutEpochOf(activity))
            assertEquals(10, totalPagesOf(activity))

            val backSeriesReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Returning to Libraries must issue exactly one series request; reqs=$backSeriesReqs", 1, backSeriesReqs.size)
            assertEquals(4, extractQueryInt(backSeriesReqs.single(), "page", -1))
            assertEquals(9, extractQueryInt(backSeriesReqs.single(), "size", -1))
            assertTrue(
                "Zero size=12 requests may hit /admin/api/bookshelf/series on return; reqs=$backSeriesReqs",
                backSeriesReqs.none { extractQueryInt(it, "size", -1) == 12 },
            )
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun highPageIndex9Of10SurvivesSeriesDetailRoundTripWithoutPrematureTruncationOrStaleMeasureCrosstalk() {
        shelfTotalElements.set(90) // size=9 => 10 pages (0..9); size=12 => only 8 pages (0..7)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Land on page=8 (9th page of 10; out of range if stale size=12 were ever used!)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 8))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    totalPagesOf(activity) == 10
            }

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 12 &&
                    detailBooksOf(activity).isNotEmpty()
            }
            val departedDetailEntryId = routeEntriesOf(activity).last().id

            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            assertEquals("Page 9 (index 8) must survive return without premature clamp", 8, routeStackOf(activity).last().currentPage())
            assertEquals(9, routeEntriesOf(activity).last().pageSize)
            assertEquals(10, totalPagesOf(activity))

            val backReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Expected single exact request on return; reqs=$backReqs", 1, backReqs.size)
            assertEquals(8, extractQueryInt(backReqs.single(), "page", -1))
            assertEquals(9, extractQueryInt(backReqs.single(), "size", -1))

            // Simulate a late measurement callback emitted by the departing SeriesDetail entry: must be ignored!
            val reqBeforeStaleMeasure = recordedRequests.size
            invokePrivate(
                activity,
                "handlePageSizeMeasured",
                arrayOf(Long::class.javaPrimitiveType!!, Int::class.javaPrimitiveType!!),
                departedDetailEntryId,
                12,
            )
            drainComposeAndMainLooper()

            assertEquals("Stale departing entry measure must not alter page", 8, routeStackOf(activity).last().currentPage())
            assertEquals("Stale departing entry measure must not overwrite pageSize", 9, routeEntriesOf(activity).last().pageSize)
            assertEquals(
                "Stale departing entry measure must trigger zero network requests",
                0,
                recordedRequests.size - reqBeforeStaleMeasure,
            )
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun multipleRoundTripsAndCollectionsReadListsNavigationNeverDriftPage() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Part A: 4 consecutive Libraries(page=4) <-> SeriesDetail round trips with zero drift
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 4
            }

            repeat(4) { round ->
                invokePrivate(
                    activity,
                    "pushRoute",
                    arrayOf(EinkRoute::class.java),
                    EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
                )
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeEntriesOf(activity).last().pageSize == 12 &&
                        detailBooksOf(activity).isNotEmpty()
                }

                val reqBeforeBack = recordedRequests.size
                invokePrivate(activity, "popRouteOrHome")
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                        seriesItemsOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertEquals("Round $round must keep Libraries page=4", 4, routeStackOf(activity).last().currentPage())
                assertEquals("Round $round must keep Libraries pageSize=9", 9, routeEntriesOf(activity).last().pageSize)
                val roundSeriesReqs = recordedRequests.toList()
                    .drop(reqBeforeBack)
                    .filter { it.startsWith("GET /admin/api/bookshelf/series") }
                assertEquals("Round $round back must issue 1 exact request; reqs=$roundSeriesReqs", 1, roundSeriesReqs.size)
                assertEquals(4, extractQueryInt(roundSeriesReqs.single(), "page", -1))
                assertEquals(9, extractQueryInt(roundSeriesReqs.single(), "size", -1))
            }

            // Part B: Collections(page=3) -> CollectionDetail(page=2) -> SeriesDetail -> back -> back
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Collections(page = 3))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Collections &&
                    routeEntriesOf(activity).last().pageSize > 0
            }
            val collectionsPageSize = routeEntriesOf(activity).last().pageSize

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.CollectionDetail(collectionId = "col-1", collectionName = "精选收藏", page = 2),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.CollectionDetail &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            val collectionDetailPageSize = routeEntriesOf(activity).last().pageSize
            assertEquals(2, routeStackOf(activity).last().currentPage())

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 12 &&
                    detailBooksOf(activity).isNotEmpty()
            }

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.CollectionDetail &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()
            assertEquals("CollectionDetail must remain at page=2 after SeriesDetail back", 2, routeStackOf(activity).last().currentPage())
            assertEquals(collectionDetailPageSize, routeEntriesOf(activity).last().pageSize)

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Collections
            }
            drainComposeAndMainLooper()
            assertEquals("Collections must remain at page=3 after CollectionDetail back", 3, routeStackOf(activity).last().currentPage())
            assertEquals(collectionsPageSize, routeEntriesOf(activity).last().pageSize)

            // Part C: ReadLists(page=2) -> ReadListDetail(page=1) -> back
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.ReadLists(page = 2))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadLists &&
                    routeEntriesOf(activity).last().pageSize > 0
            }
            val readListsPageSize = routeEntriesOf(activity).last().pageSize

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.ReadListDetail(readListId = "rl-1", readListName = "待读清单", page = 1),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadListDetail &&
                    routeEntriesOf(activity).last().pageSize > 0
            }

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadLists
            }
            drainComposeAndMainLooper()
            assertEquals("ReadLists must remain at page=2 after ReadListDetail back", 2, routeStackOf(activity).last().currentPage())
            assertEquals(readListsPageSize, routeEntriesOf(activity).last().pageSize)
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun settingsGridDensityChangeRescalesReturnedListPageProportionally() {
        shelfTotalElements.set(144)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 4
            }

            // Enter Settings -> layoutEpoch must NOT change yet
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Settings)
            drainComposeAndMainLooper()
            assertEquals(0, layoutEpochOf(activity))

            // Change gridDensity STANDARD (3 cols) -> COMPACT (4 cols) inside Settings
            val compactPrefs = shelfPrefsOf(activity).copy(gridDensity = EinkGridDensity.COMPACT)
            invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), compactPrefs)
            assertEquals("Changing gridDensity must increment layoutEpoch", 1, layoutEpochOf(activity))

            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().layoutEpoch == 1 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            val updatedEntry = routeEntriesOf(activity).last()
            val newSize = updatedEntry.pageSize
            assertTrue("COMPACT density must measure larger pageSize than STANDARD 9, got $newSize", newSize > 9)
            val expectedPage = (4 * 9) / newSize
            assertEquals(
                "Returned page must rescale proportionally via (oldPage * oldSize) / newSize",
                expectedPage,
                updatedEntry.route.currentPage(),
            )
            assertEquals(1, updatedEntry.layoutEpoch)

            val backReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Epoch-changed return must defer load until re-measure and fire exactly 1 request; reqs=$backReqs", 1, backReqs.size)
            assertEquals(expectedPage, extractQueryInt(backReqs.single(), "page", -1))
            assertEquals(newSize, extractQueryInt(backReqs.single(), "size", -1))
            assertTrue(
                "Zero stale size=9 requests may be fired after density changed in Settings; reqs=$backReqs",
                backReqs.none { extractQueryInt(it, "size", -1) == 9 },
            )

            // Re-enter Settings and toggle non-layout pref (invertVolumeKeys): epoch stays 1 & page stays untouched
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Settings)
            drainComposeAndMainLooper()
            val toggledVolume = shelfPrefsOf(activity).copy(invertVolumeKeys = !shelfPrefsOf(activity).invertVolumeKeys)
            invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), toggledVolume)
            assertEquals("Non-layout pref change must not bump layoutEpoch", 1, layoutEpochOf(activity))

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()
            assertEquals(expectedPage, routeStackOf(activity).last().currentPage())
            assertEquals(newSize, routeEntriesOf(activity).last().pageSize)
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun serverSideDeletionClampsToLatestLastPageAndSlowStaleResponseNeverClampsNewTop() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Part A: Real server deletion shrinks totalPages from 10 -> 3; page=8 must clamp to page=2
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 8))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 8 &&
                    totalPagesOf(activity) == 10
            }

            val reqBeforeReload = recordedRequests.size
            shelfTotalElements.set(27) // 3 pages (0..2) at size=9
            invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).last().currentPage() == 2 &&
                    totalPagesOf(activity) == 3
            }

            val reloadReqs = recordedRequests.toList()
                .drop(reqBeforeReload)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertTrue(
                "Expected clamp reload to request page=2&size=9; reqs=$reloadReqs",
                reloadReqs.any { extractQueryInt(it, "page", -1) == 2 && extractQueryInt(it, "size", -1) == 9 },
            )
            assertEquals(9, routeEntriesOf(activity).last().pageSize)

            // Part B: Slow out-of-range response from old route must NEVER clamp a newly pushed route!
            shelfTotalElements.set(90)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 6))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 6
            }

            val gate = CountDownLatch(1)
            seriesListGate.set(gate)
            shelfTotalElements.set(9) // Would report totalPages=1 for the slow Libraries request
            try {
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                // Push SeriesDetail(page=1) while Libraries request is blocked in-flight
                val detailRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 1)
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), detailRoute)
                gate.countDown()
                seriesListGate.set(null)

                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).lastOrNull() == detailRoute &&
                        routeEntriesOf(activity).last().pageSize == 12 &&
                        detailBooksOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertEquals("Slow stale Libraries response must never clamp newly pushed SeriesDetail", detailRoute, routeStackOf(activity).last())
                assertEquals(12, routeEntriesOf(activity).last().pageSize)
            } finally {
                gate.countDown()
                seriesListGate.set(null)
            }
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun inFlightLoadWithConfigurationChangedAndSamePageSizeNeverDeadlocksPageLoading() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Land on Libraries(page=4) with measured pageSize=9
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            val initialEntryId = routeEntriesOf(activity).last().id
            assertEquals(0, layoutEpochOf(activity))

            // Part A: Idle state + configuration change that yields the same pageSize=9 triggers zero redundant requests.
            val reqBeforeIdleConfig = recordedRequests.size
            val idleConfig = Configuration(activity.resources.configuration).apply {
                screenWidthDp += 1
            }
            activity.onConfigurationChanged(idleConfig)
            drainComposeAndMainLooper()
            assertEquals("Idle config change must bump layoutEpoch", 1, layoutEpochOf(activity))
            assertEquals("Idle config change with same pageSize must update entry layoutEpoch", 1, routeEntriesOf(activity).last().layoutEpoch)
            assertEquals(9, routeEntriesOf(activity).last().pageSize)
            assertFalse("Idle state must remain not loading", pageLoadingOf(activity))
            assertEquals(
                "Idle config change with identical pageSize must issue zero redundant requests",
                0,
                recordedRequests.toList().drop(reqBeforeIdleConfig).count { it.startsWith("GET /admin/api/bookshelf/series") },
            )

            // Part B: In-flight load + configuration change yielding the SAME pageSize=9 must cancel stale job,
            // re-trigger load after re-measure, recover pageLoading=false, and render cleanly without deadlocking!
            val firstReqGate = CountDownLatch(1)
            seriesListGate.set(firstReqGate)
            val reqBeforeInFlight = recordedRequests.size
            try {
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                waitUntil {
                    pageLoadingOf(activity) &&
                        fieldOf<Job?>(activity, "loadJob")?.isActive == true
                }

                val inFlightConfig = Configuration(activity.resources.configuration).apply {
                    screenWidthDp += 2
                }
                activity.onConfigurationChanged(inFlightConfig)
                assertEquals("In-flight config change must bump layoutEpoch", 2, layoutEpochOf(activity))
                assertTrue("Old in-flight loadJob must be cancelled on config change", fieldOf<Job?>(activity, "loadJob")?.isActive != true)
                assertEquals(
                    "pendingMeasureLoadEntryId must be armed for active route entry",
                    initialEntryId,
                    fieldOf<Long>(activity, "pendingMeasureLoadEntryId"),
                )

                // Release gate so the replacement request after re-measure completes cleanly.
                seriesListGate.set(null)
                firstReqGate.countDown()

                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeEntriesOf(activity).last().layoutEpoch == 2 &&
                        routeEntriesOf(activity).last().pageSize == 9 &&
                        seriesItemsOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertFalse("pageLoading must recover to false (never deadlock)", pageLoadingOf(activity))
                assertEquals(4, routeStackOf(activity).last().currentPage())
                assertEquals(9, routeEntriesOf(activity).last().pageSize)
                assertEquals(0L, fieldOf<Long>(activity, "pendingMeasureLoadEntryId"))
                val postConfigReqs = recordedRequests.toList()
                    .drop(reqBeforeInFlight)
                    .filter { it.startsWith("GET /admin/api/bookshelf/series") }
                assertTrue(
                    "Expected replacement /admin/api/bookshelf/series request at page=4&size=9; reqs=$postConfigReqs",
                    postConfigReqs.any { extractQueryInt(it, "page", -1) == 4 && extractQueryInt(it, "size", -1) == 9 },
                )
            } finally {
                seriesListGate.set(null)
                firstReqGate.countDown()
            }
        }
    }

    // -------------------------------------------------------------------------
    // Fake MediaStore ContentProvider for API 29+ Robolectric Fallback Verification
    // -------------------------------------------------------------------------

    private class FakeMediaStoreDownloadsProvider(
        private val appContext: Context,
        private val rootDir: File,
    ) : ContentProvider() {
        var lastDisplayName: String? = null
        var lastMimeType: String? = null
        var lastRelativePath: String? = null
        var insertedPendingFlag: Int? = null
        var updatedPendingFlag: Int? = null
        var lastWrittenFile: File? = null

        override fun onCreate(): Boolean = true

        override fun insert(uri: Uri, values: ContentValues?): Uri {
            val name = values?.getAsString(MediaStore.Downloads.DISPLAY_NAME).orEmpty().ifBlank { "export.epub" }
            lastDisplayName = name
            lastMimeType = values?.getAsString(MediaStore.Downloads.MIME_TYPE)
            lastRelativePath = values?.getAsString(MediaStore.Downloads.RELATIVE_PATH)
            insertedPendingFlag = values?.getAsInteger(MediaStore.Downloads.IS_PENDING)
            val target = File(rootDir, name)
            target.parentFile?.mkdirs()
            target.writeBytes(ByteArray(0))
            lastWrittenFile = target
            val returnedUri = Uri.withAppendedPath(uri, "1")
            shadowOf(appContext.contentResolver).registerOutputStream(returnedUri, target.outputStream())
            return returnedUri
        }

        override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor {
            val target = requireNotNull(lastWrittenFile) { "No file inserted for $uri" }
            return ParcelFileDescriptor.open(target, ParcelFileDescriptor.parseMode(mode))
        }

        override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int {
            updatedPendingFlag = values?.getAsInteger(MediaStore.Downloads.IS_PENDING)
            return 1
        }

        override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int {
            lastWrittenFile?.delete()
            return 1
        }

        override fun query(
            uri: Uri,
            projection: Array<out String>?,
            selection: String?,
            selectionArgs: Array<out String>?,
            sortOrder: String?,
        ): Cursor? = null

        override fun getType(uri: Uri): String = EinkEpubExporter.EPUB_MIME_TYPE
    }

    // -------------------------------------------------------------------------
    // Activity State Inspection & Wait Helpers
    // -------------------------------------------------------------------------

    private fun stageOf(activity: EinkBookshelfActivity): EinkAppStage =
        invokePrivate(activity, "getStage") as EinkAppStage

    @Suppress("UNCHECKED_CAST")
    private fun routeEntriesOf(activity: EinkBookshelfActivity): List<EinkRouteEntry> =
        invokePrivate(activity, "getRouteEntries") as List<EinkRouteEntry>

    private fun routeStackOf(activity: EinkBookshelfActivity): List<EinkRoute> =
        routeEntriesOf(activity).map { it.route }

    private fun layoutEpochOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getLayoutEpoch") as Int

    private fun drainComposeAndMainLooper() {
        repeat(3) {
            Snapshot.sendApplyNotifications()
            testDispatcher.scheduler.runCurrent()
            shadowOf(Looper.getMainLooper()).idleFor(25, TimeUnit.MILLISECONDS)
            testDispatcher.scheduler.runCurrent()
            compose.waitForIdle()
        }
    }

    private fun shelfPrefsOf(activity: EinkBookshelfActivity): EinkShelfPrefs =
        invokePrivate(activity, "getShelfPrefs") as EinkShelfPrefs

    private fun pageLoadingOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getPageLoading") as Boolean

    private fun totalPagesOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getTotalPages") as Int

    @Suppress("UNCHECKED_CAST")
    private fun seriesItemsOf(activity: EinkBookshelfActivity): List<EinkSeriesItem> =
        invokePrivate(activity, "getSeriesPageItems") as List<EinkSeriesItem>

    @Suppress("UNCHECKED_CAST")
    private fun librariesOf(activity: EinkBookshelfActivity): List<EinkLibrary> =
        invokePrivate(activity, "getLibraries") as List<EinkLibrary>

    private fun librariesLoadedOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getLibrariesLoaded") as Boolean

    private fun detailSeriesOf(activity: EinkBookshelfActivity): EinkSeriesItem? =
        invokePrivate(activity, "getDetailSeries") as EinkSeriesItem?

    @Suppress("UNCHECKED_CAST")
    private fun detailBooksOf(activity: EinkBookshelfActivity): List<EinkBookItem> =
        invokePrivate(activity, "getDetailBooks") as List<EinkBookItem>

    private fun epubDialogStateOf(activity: EinkBookshelfActivity): EinkEpubDialogState =
        invokePrivate(activity, "getEpubDialogState") as EinkEpubDialogState

    private fun pendingTofuErrorOf(activity: EinkBookshelfActivity): TofuCertificateUntrustedException? =
        invokePrivate(activity, "getPendingTofuError") as TofuCertificateUntrustedException?

    private fun coversReleasedOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getCoversReleasedForBackground") as Boolean

    private fun coverSessionEpochOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getCoverSessionEpoch") as Int

    private fun invokePrivate(
        target: Any,
        name: String,
        paramTypes: Array<Class<*>> = emptyArray(),
        vararg args: Any?,
    ): Any? {
        val method = target.javaClass.getDeclaredMethod(name, *paramTypes)
        method.isAccessible = true
        return method.invoke(target, *args)
    }

    @Suppress("UNCHECKED_CAST")
    private fun <T> fieldOf(target: Any, name: String): T {
        val field = target.javaClass.getDeclaredField(name)
        field.isAccessible = true
        return field.get(target) as T
    }

    private fun setField(target: Any, name: String, value: Any?) {
        val field = target.javaClass.getDeclaredField(name)
        field.isAccessible = true
        field.set(target, value)
    }

    private fun waitUntil(timeoutSeconds: Long = 10L, condition: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSeconds)
        val looper = shadowOf(Looper.getMainLooper())
        while (System.nanoTime() < deadline) {
            Snapshot.sendApplyNotifications()
            testDispatcher.scheduler.runCurrent()
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            testDispatcher.scheduler.runCurrent()
            compose.waitForIdle()
            if (condition()) return
            Thread.sleep(20)
        }
        Snapshot.sendApplyNotifications()
        testDispatcher.scheduler.runCurrent()
        looper.idleFor(25, TimeUnit.MILLISECONDS)
        testDispatcher.scheduler.runCurrent()
        compose.waitForIdle()
        assertTrue("Condition was not satisfied within ${timeoutSeconds}s", condition())
    }

    private fun extractQueryInt(target: String, key: String, fallback: Int): Int {
        val qIdx = target.indexOf('?')
        if (qIdx < 0) return fallback
        for (pair in target.substring(qIdx + 1).split('&')) {
            val eq = pair.indexOf('=')
            if (eq > 0 && pair.substring(0, eq) == key) {
                return pair.substring(eq + 1).toIntOrNull() ?: fallback
            }
        }
        return fallback
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)

    private fun createSamplePng(width: Int, height: Int): ByteArray {
        val bmp = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            bmp.eraseColor(Color.WHITE)
            val out = ByteArrayOutputStream()
            check(bmp.compress(Bitmap.CompressFormat.PNG, 100, out))
            out.toByteArray()
        } finally {
            bmp.recycle()
        }
    }
}
