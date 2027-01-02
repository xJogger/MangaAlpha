// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.app.Notification
import android.content.ComponentCallbacks2
import android.content.Context
import android.content.Intent
import android.os.Looper
import io.github.xjogger.fakekomga115.MainActivity
import io.github.xjogger.fakekomga115.ReaderService
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineComicStore
import io.github.xjogger.fakekomga115.offline.OfflineDownloadManager
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflinePrefs
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.reader.data.PersistedProgressEntry
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.OriginWebRequests
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import androidx.compose.runtime.snapshots.Snapshot
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.TimeZone
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class StandardMihonAuditRegressionTest {
    private lateinit var context: Context
    private lateinit var tmpRoot: File

    @Before
    fun setUp() {
        context = RuntimeEnvironment.getApplication()
        tmpRoot = File(context.cacheDir, "mihon-audit-reg-${System.nanoTime()}").apply { mkdirs() }
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(context)
        PlatformCookieStore.clearAll()
        AutoUpdateChecker.resetForTest(context)
        AutoUpdateChecker.setConnectedOverrideForTest(false)
        context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        context.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE).edit().clear().commit()
        context.getSharedPreferences(StandardMihonPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        context.getSharedPreferences(OfflinePrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.resetMemoryForTest()
        AutoUpdateChecker.resetForTest(context)
        Snapshot.sendApplyNotifications()
        shadowOf(Looper.getMainLooper()).idle()
        tmpRoot.deleteRecursively()
    }

    @Test
    fun historyTzOffsetUsesEastPositiveSignConvention() {
        val shanghai = TimeZone.getTimeZone("Asia/Shanghai")
        val utc = TimeZone.getTimeZone("UTC")
        val newYork = TimeZone.getTimeZone("America/New_York")
        // Fixed winter instant: 2027-01-15T00:00:00Z (no DST in New York)
        val winterMs = 1800057600000L
        assertEquals(480, computeHistoryTzOffsetMinutes(shanghai, winterMs))
        assertEquals(0, computeHistoryTzOffsetMinutes(utc, winterMs))
        assertEquals(-300, computeHistoryTzOffsetMinutes(newYork, winterMs))
    }

    @Test
    fun dataControllerSessionEpochGuardsStaleResponsesRoutes401AndPreventsReentry(): Unit = runBlocking {
        val slowHomeStarted = CountDownLatch(1)
        val releaseSlowHome = CountDownLatch(1)
        val historyCalls = AtomicInteger(0)
        val unauthorizedCount = AtomicInteger(0)
        val tzQuerySeen = ArrayList<String>()

        val prevTz = TimeZone.getDefault()
        TimeZone.setDefault(TimeZone.getTimeZone("Asia/Shanghai"))
        try {
            LocalTestHttpServer { req ->
                when {
                    req.path == "/admin/api/bookshelf/continue-reading" -> {
                        slowHomeStarted.countDown()
                        releaseSlowHome.await(3, TimeUnit.SECONDS)
                        json(200, """{"content":[{"primary":{"id":"stale-book","seriesId":"s-old","name":"Old","metadata":{"title":"Old"},"media":{"pagesCount":10},"readProgress":{"page":2,"completed":false}}}]}""")
                    }
                    req.path == "/admin/api/bookshelf/series" ->
                        json(200, """{"content":[],"totalElements":0,"totalPages":0,"number":0,"size":16}""")
                    req.path == "/api/v1/collections" ->
                        LocalTestHttpServer.Response(401, "Unauthorized").body("""{"code":"UNAUTHORIZED"}""")
                    req.path == "/api/v1/readlists" ->
                        LocalTestHttpServer.Response(401, "Unauthorized").body("""{"code":"UNAUTHORIZED"}""")
                    req.path == "/api/v1/page-favorites" ->
                        LocalTestHttpServer.Response(401, "Unauthorized").body("""{"code":"UNAUTHORIZED"}""")
                    req.path == "/admin/api/bookshelf/history" -> {
                        historyCalls.incrementAndGet()
                        tzQuerySeen.add(req.target)
                        Thread.sleep(120L)
                        json(
                            200,
                            """{"content":[{"groupKey":"g1","dayKey":"2027-01-02","seriesTitle":"Hist","primary":{"id":"b-h1","seriesId":"s-h","name":"H1","metadata":{"title":"H1"},"media":{"pagesCount":12},"readProgress":{"page":12,"completed":true}}}],"totalElements":60,"totalPages":2,"page":0,"size":30}""",
                        )
                    }
                    else -> json(404, "{}")
                }
            }.use { server ->
                val origin = ServerOrigin.parse(server.url())
                val scope = OfflineScopeKey.from(origin, "u-a", isLocal = false)
                val store = OfflineComicStore(File(tmpRoot, "offline-epoch"))
                val prefs = OfflinePrefs(context.getSharedPreferences("off-epoch-${System.nanoTime()}", Context.MODE_PRIVATE))
                val managerScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
                val offlineMgr = OfflineDownloadManager(store = store, prefs = prefs, scope = managerScope)
                val uiScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
                val api = StandardMihonApi(origin, isLocal = false, userIdProvider = { "u-a" })
                val controller = StandardMihonDataController(
                    context = context,
                    uiScope = uiScope,
                    mihonPrefs = StandardMihonPrefs(context),
                    offlineManager = offlineMgr,
                    apiProvider = { api },
                    originProvider = { origin },
                    isLocalProvider = { false },
                    deviceIdProvider = { "dev-1" },
                    scopeKeyProvider = { scope },
                    canViewNsfwProvider = { false },
                    onSessionExpired = { unauthorizedCount.incrementAndGet() },
                )

                // 1. Start slow home load, then clearAccountState() before response arrives.
                val epochBefore = controller.currentSessionEpoch()
                controller.loadHome()
                assertTrue(slowHomeStarted.await(3, TimeUnit.SECONDS))
                controller.clearAccountState()
                assertEquals(epochBefore + 1L, controller.currentSessionEpoch())
                releaseSlowHome.countDown()
                delay(150L)
                assertTrue(
                    "Stale response from previous sessionEpoch must never populate homeState",
                    controller.homeState.continueReading.isEmpty(),
                )

                // 2. 401 in collections / readlists / page-favorites must route to onSessionExpired (never swallowed).
                controller.loadCollections()
                controller.loadReadLists()
                controller.loadPageFavorites(reset = true)
                delay(200L)
                assertTrue("401 errors must route to onSessionExpired", unauthorizedCount.get() >= 3)

                // 3. History uses east-positive tz_offset (+480) and guards against pagination re-entry while loading.
                controller.loadHistory(reset = true)
                controller.loadHistory(reset = false) // must be ignored while loading=true
                delay(250L)
                assertEquals(1, historyCalls.get())
                assertTrue(
                    "Reading history must send positive tz_offset=480 for Asia/Shanghai",
                    tzQuerySeen.first().contains("tz_offset=480"),
                )

                uiScope.cancel()
                managerScope.cancel()
            }
        } finally {
            TimeZone.setDefault(prevTz)
        }
    }

    @Test
    fun remoteReadStatesMirrorToOfflineStoreWhileSkippingPendingProgressQueue(): Unit = runBlocking {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val scope = OfflineScopeKey.from(origin, "u-mirror", isLocal = false)
        val store = OfflineComicStore(File(tmpRoot, "offline-mirror"))
        val prefs = OfflinePrefs(context.getSharedPreferences("off-mirror-${System.nanoTime()}", Context.MODE_PRIVATE))
        val managerScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val offlineMgr = OfflineDownloadManager(store = store, prefs = prefs, scope = managerScope)
        val uiScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // Seed 2 completed offline books (neither marked read yet).
        for (bookId in listOf("b-online-done", "b-pending-local")) {
            val bookDir = store.bookDir(scope.scopeHash, bookId).apply { mkdirs() }
            File(bookDir, "0001.jpg").writeBytes(byteArrayOf(1, 2, 3))
            store.writeManifest(
                OfflineBookManifest(
                    scopeHash = scope.scopeHash,
                    serverOrigin = origin.url,
                    userId = scope.userId,
                    bookId = bookId,
                    seriesId = "s-m",
                    seriesTitle = "Mirror Series",
                    bookTitle = bookId,
                    totalPages = 1,
                    downloadedPages = 1,
                    bytesOnDisk = 3L,
                    status = OfflineDownloadStatus.COMPLETED,
                    lastReadPage = 1,
                    readCompleted = false,
                ),
            )
        }
        offlineMgr.bindScope(scope, EndpointSession(origin, false), "dev-1", startService = false)

        // Enqueue unsent local offline progress for b-pending-local so remote sync MUST skip it.
        val qStore = SharedPreferencesProgressQueueStore.forContext(context)
        val originKey = progressOriginKey(origin, false)
        qStore.upsert(
            originKey,
            scope.userId,
            PersistedProgressEntry(
                bookId = "b-pending-local",
                seriesId = "s-m",
                page = 1,
                total = 1,
                completed = false,
                writerId = "0123456789abcdef0123456789abcdef",
                sequence = 1L,
                updatedAt = 1800000000000L,
                clientUpdatedAt = "2027-01-02T00:00:00Z",
                baselineUpdatedAt = null,
                scopeHash = scope.scopeHash,
            ),
        )

        val controller = StandardMihonDataController(
            context = context,
            uiScope = uiScope,
            mihonPrefs = StandardMihonPrefs(context),
            offlineManager = offlineMgr,
            apiProvider = { null },
            originProvider = { origin },
            isLocalProvider = { false },
            deviceIdProvider = { "dev-1" },
            scopeKeyProvider = { scope },
            canViewNsfwProvider = { false },
            onSessionExpired = {},
        )

        controller.syncRemoteBookReadStates(
            listOf(
                MihonBook(id = "b-online-done", seriesId = "s-m", name = "Done", title = "Done", readPage = 1, readCompleted = true),
                MihonBook(id = "b-pending-local", seriesId = "s-m", name = "Pend", title = "Pend", readPage = 1, readCompleted = true),
            ),
        )
        delay(200L)

        val doneManifest = store.readManifest(scope.scopeHash, "b-online-done")
        val pendingManifest = store.readManifest(scope.scopeHash, "b-pending-local")
        assertNotNull(doneManifest)
        assertTrue("Online completed book must mirror readCompleted=true into offline store", doneManifest!!.readCompleted)
        assertNotNull(pendingManifest)
        assertFalse("Book with unsent local offline progress must be skipped by remote sync", pendingManifest!!.readCompleted)

        // One-tap clear read offline comics now deletes ONLY b-online-done!
        val cleanup = offlineMgr.deleteCompletedBooks(scope.scopeHash)
        assertEquals(1, cleanup.deletedBooks)
        assertNull(store.readManifest(scope.scopeHash, "b-online-done"))
        assertNotNull(store.readManifest(scope.scopeHash, "b-pending-local"))

        qStore.removeBookPending(originKey, scope.userId, "b-pending-local")
        uiScope.cancel()
        managerScope.cancel()
    }

    @Test
    fun readerServiceNotificationTargetsStandardMihonActivityAndMainActivityNotExported() {
        val service = Robolectric.buildService(ReaderService::class.java).create().get()
        val buildNotification = ReaderService::class.java.getDeclaredMethod("buildNotification")
        buildNotification.isAccessible = true
        val notification = buildNotification.invoke(service) as Notification
        assertNotNull(notification.contentIntent)
        val savedIntent = shadowOf(notification.contentIntent).savedIntent
        assertEquals(
            "ReaderService notification tap must open StandardMihonActivity",
            StandardMihonActivity::class.java.name,
            savedIntent.component?.className,
        )

        val pm = context.packageManager
        val mainInfo = pm.getActivityInfo(
            android.content.ComponentName(context, MainActivity::class.java),
            0,
        )
        assertFalse("Legacy MainActivity must be android:exported=false", mainInfo.exported)
    }

    @Test
    @Suppress("DEPRECATION")
    fun standardMihonActivityHandlesAccountIsolationShortcutAndTrimMemory(): Unit = runBlocking {
        val currentUser = AtomicInteger(1) // 1 = UserA, 2 = UserB, 0 = LoggedOut
        LocalTestHttpServer { req ->
            when {
                req.path == "/admin/api/auth/status" -> when (currentUser.get()) {
                    1 -> json(200, """{"claimed":true,"authenticated":true,"userId":"user-a","username":"alice","isAdmin":true}""")
                    2 -> json(200, """{"claimed":true,"authenticated":true,"userId":"user-b","username":"bob","isAdmin":false}""")
                    else -> json(200, """{"claimed":true,"authenticated":false,"userId":"","username":"","isAdmin":false}""")
                }
                req.path == "/admin/api/auth/logout" -> LocalTestHttpServer.Response(204, "No Content")
                req.path == "/admin/api/me" -> json(200, """{"user":{"id":"user-a","username":"alice"},"isAdmin":true,"preferences":{},"authorizedLibraries":[],"hiddenLibraryIds":[]}""")
                req.path == "/api/v1/libraries" -> json(200, "[]")
                req.path == "/admin/api/bookshelf/continue-reading" -> json(200, """{"content":[]}""")
                req.path == "/admin/api/bookshelf/series" -> json(200, """{"content":[],"totalElements":0,"totalPages":0,"number":0,"size":16}""")
                req.path == "/admin/api/bookshelf/genres" -> json(200, """{"items":[]}""")
                req.path == "/admin/api/bookshelf/tags" -> json(200, """{"items":[]}""")
                else -> json(204, "")
            }
        }.use { server ->
            val origin = ServerOrigin.parse(server.url())
            val prefs = AppBootstrapPrefs(context)
            prefs.useRemote(origin.url)
            PlatformCookieStore.setCookie(origin.url, "fk115_session=tok-alice; Path=/; HttpOnly")
            OriginWebRequests.syncRemoteCacheOwner(context, origin, false)

            Robolectric.buildActivity(StandardMihonActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                waitForStage(activity) { it == MihonAppStage.MainShell }

                // 1. ReaderPreferences.noteIdentity populated on authenticated shell entry (P0-2 #4).
                val session = ReaderPreferences.Session(origin, false)
                assertEquals("user-a", ReaderPreferences.cachedUserId(session))

                // 2. OPEN_SETTINGS shortcut switches activeTab to SETTINGS (P1-4 #3).
                val shortcutIntent = Intent(MainActivity.ACTION_OPEN_SETTINGS)
                controller.newIntent(shortcutIntent)
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(MihonBottomTab.SETTINGS, readField(activity, "activeTab"))

                // 3. onTrimMemory evicts cover memory without throwing (P2-9).
                activity.onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_RUNNING_LOW)

                // 4. Simulated AdminWebView return after switching to User B clears User A state & rebinds User B (P0-2 #3).
                PlatformCookieStore.setCookie(origin.url, "fk115_session=tok-bob; Path=/; HttpOnly")
                currentUser.set(2)
                writeField(activity, "awaitingAdminWebViewReturn", true)
                controller.pause().resume()
                waitForCondition {
                    (readField<MihonAuthStatus?>(activity, "authStatus"))?.userId == "user-b"
                }
                assertEquals("user-b", readField<OfflineScopeKey?>(activity, "activeScopeKey")?.userId)
                assertEquals(MihonOverlayRoute.None, readField(activity, "overlayRoute"))
                assertEquals("user-b", ReaderPreferences.cachedUserId(ReaderPreferences.Session(origin, false)))

                // 5. Simulated AdminWebView return after logout clears cookies, lastScope, cache owner, and enters Login (P0-2 #3).
                currentUser.set(0)
                writeField(activity, "awaitingAdminWebViewReturn", true)
                controller.pause().resume()
                waitForStage(activity) { it is MihonAppStage.Login }
                assertNull(readField<OfflineScopeKey?>(activity, "activeScopeKey"))
                assertNull(OfflineDownloadManager.getInstance(context).prefs.loadLastScope())
                assertNull(PlatformCookieStore.getCookieHeader(origin.url))
                val ownerAfter = context.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE)
                    .getString("owner", "")
                assertEquals("", ownerAfter)

                // 6. Interactive connectRemoteServer failure must stay on Setup with error, NEVER jump to old offline shelf (P0-2 #2).
                val oldOrigin = ServerOrigin.parse("https://old.example.com")
                val oldScope = OfflineScopeKey.from(oldOrigin, "user-old", isLocal = false)
                val offlineMgr = OfflineDownloadManager.getInstance(context)
                val bookDir = offlineMgr.store.bookDir(oldScope.scopeHash, "b-old-1").apply { mkdirs() }
                File(bookDir, "0001.jpg").writeBytes(byteArrayOf(1, 2, 3))
                offlineMgr.store.writeManifest(
                    OfflineBookManifest(
                        scopeHash = oldScope.scopeHash,
                        serverOrigin = oldOrigin.url,
                        userId = oldScope.userId,
                        bookId = "b-old-1",
                        seriesId = "s-old",
                        seriesTitle = "Old",
                        bookTitle = "Vol 1",
                        totalPages = 1,
                        downloadedPages = 1,
                        bytesOnDisk = 3L,
                        status = OfflineDownloadStatus.COMPLETED,
                    ),
                )
                offlineMgr.prefs.saveLastScope(oldOrigin.url, false, oldScope.userId, "olduser")

                val connectMethod = StandardMihonActivity::class.java.getDeclaredMethod("connectRemoteServer", String::class.java)
                connectMethod.isAccessible = true
                connectMethod.invoke(activity, "http://127.0.0.1:1")
                waitForStage(activity) { it is MihonAppStage.Setup && !it.errorMessage.isNullOrBlank() }
                assertTrue(readField<MihonAppStage>(activity, "stage") is MihonAppStage.Setup)

                // Clean up test offline cache
                offlineMgr.clearScope(oldScope.scopeHash)
                offlineMgr.prefs.clearLastScope()
            }
            shadowOf(Looper.getMainLooper()).idle()
        }
    }

    @Test
    fun performLogoutSwitchToSetupAndSessionExpiredEnforceMultiTenantCleanup(): Unit = runBlocking {
        LocalTestHttpServer { req ->
            when {
                req.path == "/admin/api/auth/status" ->
                    json(200, """{"claimed":true,"authenticated":true,"userId":"user-x","username":"x","isAdmin":true}""")
                req.path == "/admin/api/auth/logout" -> LocalTestHttpServer.Response(204, "No Content")
                req.path == "/admin/api/me" -> json(200, """{"user":{"id":"user-x","username":"x"},"isAdmin":true,"preferences":{},"authorizedLibraries":[],"hiddenLibraryIds":[]}""")
                req.path == "/api/v1/libraries" -> json(200, "[]")
                req.path == "/admin/api/bookshelf/continue-reading" -> json(200, """{"content":[]}""")
                req.path == "/admin/api/bookshelf/series" -> json(200, """{"content":[],"totalElements":0,"totalPages":0,"number":0,"size":16}""")
                req.path == "/admin/api/bookshelf/genres" -> json(200, """{"items":[]}""")
                req.path == "/admin/api/bookshelf/tags" -> json(200, """{"items":[]}""")
                else -> json(204, "")
            }
        }.use { server ->
            val origin = ServerOrigin.parse(server.url())
            val prefs = AppBootstrapPrefs(context)
            prefs.useRemote(origin.url)
            PlatformCookieStore.setCookie(origin.url, "fk115_session=tok-x; Path=/; HttpOnly")
            OriginWebRequests.syncRemoteCacheOwner(context, origin, false)

            Robolectric.buildActivity(StandardMihonActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                waitForStage(activity) { it == MihonAppStage.MainShell }

                val scope = readField<OfflineScopeKey?>(activity, "activeScopeKey")!!
                val offlineMgr = OfflineDownloadManager.getInstance(context)
                // Seed a queued book and verify handleSessionExpired immediately pauses it.
                offlineMgr.store.writeManifest(
                    OfflineBookManifest(
                        scopeHash = scope.scopeHash,
                        serverOrigin = origin.url,
                        userId = scope.userId,
                        bookId = "b-queued-1",
                        seriesId = "s-q",
                        seriesTitle = "Q",
                        bookTitle = "Vol 1",
                        totalPages = 10,
                        downloadedPages = 2,
                        status = OfflineDownloadStatus.DOWNLOADING,
                    ),
                )
                val expiredMethod = StandardMihonActivity::class.java.getDeclaredMethod("handleSessionExpired")
                expiredMethod.isAccessible = true
                expiredMethod.invoke(activity)
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(
                    "handleSessionExpired must immediately pause active offline downloads",
                    OfflineDownloadStatus.PAUSED,
                    offlineMgr.store.readManifest(scope.scopeHash, "b-queued-1")?.status,
                )
                assertTrue(readField<MihonAppStage>(activity, "stage") is MihonAppStage.Login)

                // Re-bind and verify performLogout calls /admin/api/auth/logout and clears session/cache/lastScope.
                PlatformCookieStore.setCookie(origin.url, "fk115_session=tok-x1; Path=/; HttpOnly")
                OriginWebRequests.syncRemoteCacheOwner(context, origin, false)
                val logoutMethod = StandardMihonActivity::class.java.getDeclaredMethod("performLogout", Boolean::class.javaPrimitiveType)
                logoutMethod.isAccessible = true
                logoutMethod.invoke(activity, false)
                waitForStage(activity) { it is MihonAppStage.Login }
                assertNull(readField<OfflineScopeKey?>(activity, "activeScopeKey"))
                assertEquals("", offlineMgr.currentScopeHash())
                assertNull(offlineMgr.prefs.loadLastScope())
                assertNull(PlatformCookieStore.getCookieHeader(origin.url))

                // Re-bind and verify switchToSetupStage clears cookies, lastScope, cache owner, and activeScopeKey.
                PlatformCookieStore.setCookie(origin.url, "fk115_session=tok-x2; Path=/; HttpOnly")
                OriginWebRequests.syncRemoteCacheOwner(context, origin, false)
                val switchMethod = StandardMihonActivity::class.java.getDeclaredMethod("switchToSetupStage")
                switchMethod.isAccessible = true
                switchMethod.invoke(activity)
                waitForStage(activity) { it is MihonAppStage.Setup }
                assertNull(readField<OfflineScopeKey?>(activity, "activeScopeKey"))
                assertEquals("", offlineMgr.currentScopeHash())
                assertNull(offlineMgr.prefs.loadLastScope())
                assertNull(PlatformCookieStore.getCookieHeader(origin.url))
                assertEquals(
                    "",
                    context.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE).getString("owner", ""),
                )

                offlineMgr.clearScope(scope.scopeHash)
            }
            shadowOf(Looper.getMainLooper()).idle()
        }
    }

    @Test
    @Config(sdk = [28])
    fun savePageFavoriteRequestsLegacyStoragePermissionOnApi28() {
        Robolectric.buildActivity(StandardMihonActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            shadowOf(Looper.getMainLooper()).idle()
            val fav = MihonPageFavorite(
                id = "pf-28",
                bookId = "b-28",
                seriesId = "s-28",
                pageNumber = 3,
                seriesTitle = "Legacy",
                bookTitle = "Vol 1",
                bookNumberLabel = "1",
                isNsfw = false,
                width = 800,
                height = 1200,
                mimeType = "image/jpeg",
                sourceAvailable = true,
                thumbnailUrl = "/api/v1/page-favorites/pf-28/thumbnail",
                imageUrl = "/api/v1/page-favorites/pf-28/image",
                downloadUrl = "/api/v1/page-favorites/pf-28/image?download=1",
                createdAt = "2027-01-01T00:00:00Z",
            )
            val method = StandardMihonActivity::class.java.getDeclaredMethod(
                "requestSavePageFavoriteOriginal",
                MihonPageFavorite::class.java,
            )
            method.isAccessible = true
            method.invoke(activity, fav)
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals(
                "API 28 without WRITE_EXTERNAL_STORAGE must queue pendingSavePageFavorite for permission flow",
                fav,
                readField<MihonPageFavorite?>(activity, "pendingSavePageFavorite"),
            )
        }
        shadowOf(Looper.getMainLooper()).idle()
    }

    private suspend fun waitForStage(activity: StandardMihonActivity, pred: (MihonAppStage) -> Boolean) {
        waitForCondition { pred(readField(activity, "stage")) }
    }

    private suspend fun waitForCondition(timeoutMs: Long = 5000L, pred: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            shadowOf(Looper.getMainLooper()).idle()
            if (pred()) return
            delay(25L)
        }
        shadowOf(Looper.getMainLooper()).idle()
        assertTrue("Condition not met within ${timeoutMs}ms", pred())
    }

    @Suppress("UNCHECKED_CAST")
    private fun <T> readField(target: Any, name: String): T {
        val direct = runCatching { target.javaClass.getDeclaredField(name) }.getOrNull()
        if (direct != null) {
            direct.isAccessible = true
            return direct.get(target) as T
        }
        val delegateField = target.javaClass.getDeclaredField("$name\$delegate")
        delegateField.isAccessible = true
        val state = delegateField.get(target) as androidx.compose.runtime.State<*>
        return state.value as T
    }

    private fun writeField(target: Any, name: String, value: Any?) {
        val f = target.javaClass.getDeclaredField(name)
        f.isAccessible = true
        f.set(target, value)
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)
}
