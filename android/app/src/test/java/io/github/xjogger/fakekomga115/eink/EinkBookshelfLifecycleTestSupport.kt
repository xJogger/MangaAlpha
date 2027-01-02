package io.github.xjogger.fakekomga115.eink

import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.graphics.Bitmap
import android.graphics.Color
import android.net.Uri
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import kotlinx.coroutines.test.StandardTestDispatcher
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import okhttp3.Response
import org.junit.After
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.robolectric.Robolectric
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.nio.charset.StandardCharsets
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

abstract class EinkBookshelfLifecycleTestSupport {
    // StandardTestDispatcher (unlike default UnconfinedTestDispatcher) queues Dispatchers.IO/Default
    // resumptions onto TestCoroutineScheduler so Recomposer/ViewRootImpl always execute on Main.
    internal val testDispatcher = StandardTestDispatcher()

    @OptIn(ExperimentalTestApi::class)
    @get:Rule
    val compose = createEmptyComposeRule(effectContext = testDispatcher)

    internal val app: Application get() = RuntimeEnvironment.getApplication()
    internal lateinit var server: LocalTestHttpServer
    internal lateinit var origin: ServerOrigin

    internal val forceUnauthorized = AtomicBoolean(false)
    internal val forceUserContextMismatch = AtomicBoolean(false)
    internal val forceSeriesMetaUnauthorized = AtomicBoolean(false)
    internal val activeAuthUser = AtomicReference("u-1" to "reader")
    internal val logoutGate = AtomicReference<CountDownLatch?>(null)
    internal val seriesListGate = AtomicReference<CountDownLatch?>(null)
    internal val shelfTotalPages = AtomicInteger(5)
    internal val shelfTotalElements = AtomicInteger(-1)
    internal val collectionsTotalElements = AtomicInteger(90)
    internal val readListsTotalElements = AtomicInteger(90)
    internal val coverRequestCount = AtomicInteger(0)
    internal val recordedRequests = CopyOnWriteArrayList<String>()
    internal val progressPatchCookies = CopyOnWriteArrayList<String>()
    internal val epubPayload = "PK\u0003\u0004mock-eink-reflow-epub-content-v430".toByteArray(StandardCharsets.UTF_8)
    internal lateinit var sampleCoverPng: ByteArray
    internal val cleanupFiles = ArrayList<File>()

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
    // Fake MediaStore ContentProvider for API 29+ Robolectric Fallback Verification
    // -------------------------------------------------------------------------

    internal class FakeMediaStoreDownloadsProvider(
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

    internal fun stageOf(activity: EinkBookshelfActivity): EinkAppStage =
        invokePrivate(activity, "getStage") as EinkAppStage

    @Suppress("UNCHECKED_CAST")
    internal fun routeEntriesOf(activity: EinkBookshelfActivity): List<EinkRouteEntry> =
        invokePrivate(activity, "getRouteEntries") as List<EinkRouteEntry>

    internal fun routeStackOf(activity: EinkBookshelfActivity): List<EinkRoute> =
        routeEntriesOf(activity).map { it.route }

    internal fun layoutEpochOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getLayoutEpoch") as Int

    internal fun drainComposeAndMainLooper() {
        repeat(3) {
            Snapshot.sendApplyNotifications()
            testDispatcher.scheduler.runCurrent()
            shadowOf(Looper.getMainLooper()).idleFor(25, TimeUnit.MILLISECONDS)
            testDispatcher.scheduler.runCurrent()
            compose.waitForIdle()
        }
    }

    internal fun shelfPrefsOf(activity: EinkBookshelfActivity): EinkShelfPrefs =
        invokePrivate(activity, "getShelfPrefs") as EinkShelfPrefs

    internal fun pageLoadingOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getPageLoading") as Boolean

    internal fun totalPagesOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getTotalPages") as Int

    @Suppress("UNCHECKED_CAST")
    internal fun seriesItemsOf(activity: EinkBookshelfActivity): List<EinkSeriesItem> =
        invokePrivate(activity, "getSeriesPageItems") as List<EinkSeriesItem>

    @Suppress("UNCHECKED_CAST")
    internal fun librariesOf(activity: EinkBookshelfActivity): List<EinkLibrary> =
        invokePrivate(activity, "getLibraries") as List<EinkLibrary>

    internal fun librariesLoadedOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getLibrariesLoaded") as Boolean

    internal fun detailSeriesOf(activity: EinkBookshelfActivity): EinkSeriesItem? =
        invokePrivate(activity, "getDetailSeries") as EinkSeriesItem?

    @Suppress("UNCHECKED_CAST")
    internal fun detailBooksOf(activity: EinkBookshelfActivity): List<EinkBookItem> =
        invokePrivate(activity, "getDetailBooks") as List<EinkBookItem>

    internal fun epubDialogStateOf(activity: EinkBookshelfActivity): EinkEpubDialogState =
        invokePrivate(activity, "getEpubDialogState") as EinkEpubDialogState

    internal fun pendingTofuErrorOf(activity: EinkBookshelfActivity): TofuCertificateUntrustedException? =
        invokePrivate(activity, "getPendingTofuError") as TofuCertificateUntrustedException?

    internal fun coversReleasedOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getCoversReleasedForBackground") as Boolean

    internal fun coverSessionEpochOf(activity: EinkBookshelfActivity): Int =
        invokePrivate(activity, "getCoverSessionEpoch") as Int

    internal fun invokePrivate(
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
    internal fun <T> fieldOf(target: Any, name: String): T {
        val field = target.javaClass.getDeclaredField(name)
        field.isAccessible = true
        return field.get(target) as T
    }

    internal fun setField(target: Any, name: String, value: Any?) {
        val field = target.javaClass.getDeclaredField(name)
        field.isAccessible = true
        field.set(target, value)
    }

    internal fun waitUntil(timeoutSeconds: Long = 10L, condition: () -> Boolean) {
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

    internal fun extractQueryInt(target: String, key: String, fallback: Int): Int {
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

    internal fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)

    internal fun createSamplePng(width: Int, height: Int): ByteArray {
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
