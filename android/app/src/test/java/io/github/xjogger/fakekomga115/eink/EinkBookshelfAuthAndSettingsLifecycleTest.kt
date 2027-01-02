package io.github.xjogger.fakekomga115.eink

import android.Manifest
import android.content.Intent
import android.graphics.Bitmap
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Looper
import android.provider.MediaStore
import android.util.LruCache
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.data.PersistedProgressEntry
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import javax.net.ssl.SSLHandshakeException
import org.junit.Assert.assertArrayEquals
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
import org.robolectric.shadows.ShadowContentResolver
import java.io.File
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class EinkBookshelfAuthAndSettingsLifecycleTest : EinkBookshelfLifecycleTestSupport() {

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
                "Expected fallback export message targeting Download/MangaAlpha, got: ${done.message}",
                done.message.contains("Download/MangaAlpha/"),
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
                val exportedName = done.message.substringAfter("Download/MangaAlpha/")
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
                val exportedFile = File(downloadsDir, done.message.substringAfter("Download/MangaAlpha/"))
                cleanupFiles.add(exportedFile)
                assertTrue(exportedFile.isFile)
                assertArrayEquals(epubPayload, exportedFile.readBytes())
            }
        }
    }
}
