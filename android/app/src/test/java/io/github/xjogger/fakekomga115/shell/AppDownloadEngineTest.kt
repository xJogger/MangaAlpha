package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.net.Uri
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody
import okio.Buffer
import okio.BufferedSource
import okio.Source
import okio.buffer
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.io.File
import java.io.IOException
import java.net.InetAddress
import java.net.ServerSocket
import java.nio.charset.StandardCharsets
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.net.ssl.SSLHandshakeException

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AppDownloadEngineTest {
    private val app: Context get() = RuntimeEnvironment.getApplication()
    private val servers = mutableListOf<LocalTestHttpServer>()

    private data class CommittedEntry(
        val displayName: String,
        val mimeType: String,
        val bytes: ByteArray,
    )

    private class RecordingDestination : DownloadDestination {
        val commits = CopyOnWriteArrayList<CommittedEntry>()

        override suspend fun commit(
            context: Context,
            stagedFile: File,
            displayName: String,
            mimeType: String,
        ): SavedDownload {
            val bytes = stagedFile.readBytes()
            commits.add(CommittedEntry(displayName, mimeType, bytes))
            return SavedDownload(
                contentUri = Uri.parse("content://test.downloads/${commits.size}"),
                displayName = displayName,
                mimeType = mimeType,
                bytesWritten = bytes.size.toLong(),
            )
        }
    }

    @Before
    fun setUp() {
        PlatformCookieStore.clearAll()
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).deleteRecursively()
    }

    @After
    fun tearDown() {
        for (server in servers) {
            server.close()
        }
        servers.clear()
        PlatformCookieStore.clearAll()
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).deleteRecursively()
    }

    private fun startServer(handler: LocalTestHttpServer.Handler): LocalTestHttpServer =
        LocalTestHttpServer(handler).also { servers.add(it) }

    private fun stagingFiles(): List<File> =
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).listFiles()?.toList().orEmpty()

    @Test
    fun downloadGetStreamsPayloadParsesRfc5987NameAndCleansStaging() = runBlocking {
        val payload = ByteArray(96 * 1024) { (it % 251).toByte() }
        var capturedReq: LocalTestHttpServer.Request? = null
        val server = startServer { req ->
            capturedReq = req
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "image/jpeg")
                .setHeader(
                    "Content-Disposition",
                    """attachment; filename="page.jpg"; filename*=UTF-8''%E8%BF%B7%E5%AE%AB%E9%A5%AD-P01.jpg""",
                )
                .body(payload)
        }
        val origin = ServerOrigin.parse(server.url())
        val session = EndpointSession.remote(origin)
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-get")

        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)
        val saved = engine.downloadGet(
            context = app,
            session = session,
            pathOrUrl = "/api/v1/books/b1/pages/1",
            fallbackFileName = "fallback.jpg",
            deviceId = "dev-01",
            userId = "u-admin",
        )

        assertEquals("迷宫饭-P01.jpg", saved.displayName)
        assertEquals("image/jpeg", saved.mimeType)
        assertEquals(payload.size.toLong(), saved.bytesWritten)
        assertEquals(1, dest.commits.size)
        assertArrayEquals(payload, dest.commits[0].bytes)
        assertTrue("Staging directory must be clean after commit", stagingFiles().isEmpty())

        val req = requireNotNull(capturedReq)
        assertEquals("GET", req.method)
        assertEquals("dev-01", req.header("X-FK115-Device-Id"))
        assertEquals("u-admin", req.header("X-FK115-User-Id"))
        assertEquals("1", req.header("X-FK115-UI"))
        assertTrue(req.header("Cookie").orEmpty().contains("fk115_session=sess-get"))
    }

    @Test
    fun downloadPostStreamsBinarySqliteWithCsrfHeaders() = runBlocking {
        val sqliteHeader = "SQLite format 3\u0000".toByteArray(StandardCharsets.UTF_8) + ByteArray(64 * 1024) { 7 }
        var capturedReq: LocalTestHttpServer.Request? = null
        val server = startServer { req ->
            capturedReq = req
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/vnd.sqlite3")
                .setHeader("Content-Disposition", """attachment; filename="library-export.sqlite"""")
                .body(sqliteHeader)
        }
        val origin = ServerOrigin.parse(server.url())
        val session = EndpointSession.remote(origin)
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-post")

        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)
        val jsonBody = """{"libraryId":"lib-1","coverQuality":"original"}"""
        val saved = engine.downloadPost(
            context = app,
            session = session,
            pathOrUrl = "/admin/api/extmeta/export",
            jsonBody = jsonBody,
            fallbackFileName = "fallback.sqlite",
            deviceId = "dev-02",
            userId = "u-admin",
        )

        assertEquals("library-export.sqlite", saved.displayName)
        assertEquals("application/vnd.sqlite3", saved.mimeType)
        assertArrayEquals(sqliteHeader, dest.commits.single().bytes)

        val req = requireNotNull(capturedReq)
        assertEquals("POST", req.method)
        assertEquals(origin.url, req.header("Origin"))
        assertEquals("1", req.header("X-FK115-UI"))
        assertEquals("u-admin", req.header("X-FK115-User-Id"))
        assertEquals("dev-02", req.header("X-FK115-Device-Id"))
        assertTrue(req.header("Content-Type").orEmpty().startsWith("application/json"))
        assertEquals(jsonBody, String(req.body, StandardCharsets.UTF_8))
        assertTrue(stagingFiles().isEmpty())
    }

    @Test
    fun followsSameOriginRedirectAndBlocksCrossOriginRedirectWithoutCookieLeakage() = runBlocking {
        val crossServerHits = AtomicInteger(0)
        val evilServer = startServer {
            crossServerHits.incrementAndGet()
            LocalTestHttpServer.Response(200, "OK").body("stolen")
        }

        val server = startServer { req ->
            when (req.path) {
                "/step1" -> LocalTestHttpServer.Response(302, "Found")
                    .setHeader("Set-Cookie", "redirect_hop=ok; Path=/")
                    .setHeader("Location", "/final/export.zip")
                "/final/export.zip" -> {
                    val hasBoth = req.header("Cookie").orEmpty().contains("fk115_session=s1") &&
                        req.header("Cookie").orEmpty().contains("redirect_hop=ok")
                    if (!hasBoth) {
                        LocalTestHttpServer.Response(403, "Forbidden").body("missing cookies")
                    } else {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "application/zip")
                            .body("zip-bytes".toByteArray())
                    }
                }
                "/cross" -> LocalTestHttpServer.Response(302, "Found")
                    .setHeader("Location", "${evilServer.url()}/steal")
                else -> LocalTestHttpServer.Response(302, "Found")
                    .setHeader("Location", "/loop/${req.path.length}")
            }
        }

        val origin = ServerOrigin.parse(server.url())
        val session = EndpointSession.remote(origin)
        PlatformCookieStore.setCookie(origin.url, "fk115_session=s1")

        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)

        // 1. Same-origin 302 succeeds and propagates Set-Cookie.
        val saved = engine.downloadGet(app, session, "/step1")
        assertEquals("export.zip", saved.displayName)
        assertArrayEquals("zip-bytes".toByteArray(), dest.commits.single().bytes)

        // 2. Cross-origin 302 is blocked with ZERO requests to evilServer.
        val crossErr = runCatching { engine.downloadGet(app, session, "/cross") }.exceptionOrNull()
        assertTrue("Expected IOException for cross-origin redirect, got $crossErr", crossErr is IOException)
        assertEquals("Cross-origin host must receive ZERO requests", 0, crossServerHits.get())

        // 3. Initial cross-origin URL is also rejected with ZERO requests.
        val directCrossErr = runCatching {
            engine.downloadGet(app, session, "${evilServer.url()}/direct")
        }.exceptionOrNull()
        assertTrue(directCrossErr is IOException)
        assertEquals(0, crossServerHits.get())

        // 4. Exceeding 5 redirects fails cleanly.
        val loopErr = runCatching { engine.downloadGet(app, session, "/loop/0") }.exceptionOrNull()
        assertTrue(loopErr is IOException)
        assertEquals(1, dest.commits.size)
        assertTrue(stagingFiles().isEmpty())
    }

    @Test
    fun isolatesMobileGuardCookieStrictlyToLocalEmbeddedEndpoint() = runBlocking {
        val observedCookies = CopyOnWriteArrayList<String>()
        val server = startServer { req ->
            observedCookies.add(req.header("Cookie").orEmpty())
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/octet-stream")
                .body("ok".toByteArray())
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "${ServerHttp.GUARD}=local-secret-guard; Path=/")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=user-sess; Path=/")

        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = RecordingDestination())

        // Remote session strips fk115_mobile_guard.
        engine.downloadGet(app, EndpointSession.remote(origin), "/a.bin")
        assertFalse(observedCookies[0].contains(ServerHttp.GUARD))
        assertTrue(observedCookies[0].contains("fk115_session=user-sess"))

        // Local embedded session preserves fk115_mobile_guard.
        engine.downloadGet(app, EndpointSession.localEmbedded(origin), "/b.bin")
        assertTrue(observedCookies[1].contains("${ServerHttp.GUARD}=local-secret-guard"))
        assertTrue(observedCookies[1].contains("fk115_session=user-sess"))
    }

    @Test
    fun rejectsNon2xxUnexpectedHtmlAndTruncatedBodiesWithoutCommitting() = runBlocking {
        val server = startServer { req ->
            when (req.path) {
                "/err-401" -> LocalTestHttpServer.Response(401, "Unauthorized")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"code":"UNAUTHORIZED","message":"请先登录"}""")
                "/err-500" -> LocalTestHttpServer.Response(500, "Internal Server Error")
                    .setHeader("Content-Type", "text/html")
                    .body("<html>500 Boom</html>")
                "/login-html-200" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "text/html; charset=utf-8")
                    .body("<html><body>Sign in</body></html>")
                "/html-attachment" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "text/html; charset=utf-8")
                    .setHeader("Content-Disposition", """attachment; filename="report.html"""")
                    .body("<html><body>Report</body></html>")
                "/truncated" -> {
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/octet-stream")
                        .setHeader("Content-Length", "4096")
                        .body(ByteArray(128) { 1 })
                        .apply { keepAlive = false }
                }
                "/empty" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "text/plain")
                    .body(ByteArray(0))
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        val session = EndpointSession.remote(origin)
        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)

        val err401 = runCatching { engine.downloadGet(app, session, "/err-401") }.exceptionOrNull() as? DownloadHttpException
        assertNotNull(err401)
        assertEquals(401, err401!!.statusCode)
        assertEquals("UNAUTHORIZED", err401.errorCode)

        val err500 = runCatching { engine.downloadGet(app, session, "/err-500") }.exceptionOrNull() as? DownloadHttpException
        assertNotNull(err500)
        assertEquals(500, err500!!.statusCode)

        val htmlErr = runCatching { engine.downloadGet(app, session, "/login-html-200") }.exceptionOrNull() as? DownloadHttpException
        assertNotNull(htmlErr)
        assertEquals(200, htmlErr!!.statusCode)

        val truncErr = runCatching { engine.downloadGet(app, session, "/truncated") }.exceptionOrNull()
        assertTrue("Expected IOException on truncated body, got $truncErr", truncErr is IOException)

        val emptyErr = runCatching { engine.downloadGet(app, session, "/empty") }.exceptionOrNull()
        assertTrue("Expected IOException on empty body by default, got $emptyErr", emptyErr is IOException)

        assertEquals("No failing download may ever commit to destination", 0, dest.commits.size)
        assertTrue(stagingFiles().isEmpty())

        // Explicit attachment HTML and allowEmptyBody=true succeed cleanly.
        val htmlAttachment = engine.downloadGet(app, session, "/html-attachment")
        assertEquals("report.html", htmlAttachment.displayName)
        val allowedEmpty = engine.downloadGet(app, session, "/empty", fallbackFileName = "diag.log", allowEmptyBody = true)
        assertEquals("diag.log", allowedEmpty.displayName)
        assertEquals(0L, allowedEmpty.bytesWritten)
    }

    @Test
    fun throttlesProgressToAtMost10HzWhileGuaranteeingFirstAndFinalFrames() = runBlocking {
        val chunkCount = 40
        val chunkSize = 1024
        val totalSize = (chunkCount * chunkSize).toLong()
        val fakeClockNs = AtomicLong(1_000_000_000L)

        val chunkedClient = OkHttpClient.Builder().addInterceptor { chain ->
            var chunksRemaining = chunkCount
            val streamingBody = object : ResponseBody() {
                override fun contentType() = "application/octet-stream".toMediaType()
                override fun contentLength() = totalSize
                override fun source(): BufferedSource {
                    val rawSource = object : Source {
                        override fun read(sink: Buffer, byteCount: Long): Long {
                            if (chunksRemaining <= 0) return -1L
                            chunksRemaining--
                            // Advance fake clock by 10ms per chunk (400ms total across 40 chunks).
                            fakeClockNs.addAndGet(TimeUnit.MILLISECONDS.toNanos(10L))
                            sink.write(ByteArray(chunkSize) { 0x5A })
                            return chunkSize.toLong()
                        }

                        override fun timeout() = okio.Timeout.NONE
                        override fun close() = Unit
                    }
                    return rawSource.buffer()
                }
            }
            Response.Builder()
                .request(chain.request())
                .protocol(Protocol.HTTP_1_1)
                .code(200)
                .message("OK")
                .header("Content-Disposition", """attachment; filename="stream.bin"""")
                .body(streamingBody)
                .build()
        }.build()

        val events = mutableListOf<Triple<Long, Long, Long>>()
        val engine = AppDownloadEngine(
            httpClient = chunkedClient,
            destination = RecordingDestination(),
            clockNanos = { fakeClockNs.get() },
        )
        val origin = ServerOrigin.parse("https://manga.example.com")
        engine.downloadGet(
            context = app,
            session = EndpointSession.remote(origin),
            pathOrUrl = "/stream.bin",
        ) { loaded, total ->
            events.add(Triple(fakeClockNs.get(), loaded, total))
        }

        assertTrue("Expected at least first + final progress frames, got $events", events.size >= 2)
        assertEquals(0L, events.first().second)
        assertEquals(totalSize, events.first().third)
        assertEquals(totalSize, events.last().second)
        assertEquals(totalSize, events.last().third)
        // Intermediate frames (excluding guaranteed completion frame) must strictly respect >= 100ms interval.
        for (i in 1 until events.size - 1) {
            val deltaNs = events[i].first - events[i - 1].first
            assertTrue(
                "Progress interval violated 10 Hz cap: delta=${deltaNs / 1_000_000L}ms at index $i",
                deltaNs >= AppDownloadEngine.PROGRESS_MIN_INTERVAL_NS,
            )
        }
        assertTrue("40 chunks over 400ms must coalesce to <= 6 frames, got ${events.size}", events.size <= 6)
    }

    @Test
    fun cancellationCleansPartFilesAndStaleStagingFilesArePruned() = runBlocking {
        // Pre-seed one stale (7h old) and one fresh (1m old) staging .part file.
        val stagingDir = File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).apply { mkdirs() }
        val nowMs = 1_700_000_000_000L
        val stalePart = File(stagingDir, "stale-orphan.part").apply {
            writeText("old")
            setLastModified(nowMs - TimeUnit.HOURS.toMillis(7))
        }
        val freshPart = File(stagingDir, "fresh-active.part").apply {
            writeText("new")
            setLastModified(nowMs - TimeUnit.MINUTES.toMillis(1))
        }

        val firstChunkSent = CountDownLatch(1)
        val releaseServer = CountDownLatch(1)
        val rawSocket = ServerSocket(0, 5, InetAddress.getByName("127.0.0.1"))
        val serverThread = Thread {
            try {
                rawSocket.accept().use { clientSocket ->
                    val input = clientSocket.getInputStream()
                    val headerBuf = ByteArray(1024)
                    input.read(headerBuf)
                    val out = clientSocket.getOutputStream()
                    out.write(
                        ("HTTP/1.1 200 OK\r\n" +
                            "Content-Type: application/octet-stream\r\n" +
                            "Content-Length: 10000000\r\n" +
                            "Connection: close\r\n\r\n").toByteArray(StandardCharsets.US_ASCII),
                    )
                    out.write(ByteArray(1024) { 0x2A })
                    out.flush()
                    firstChunkSent.countDown()
                    releaseServer.await(5, TimeUnit.SECONDS)
                }
            } catch (_: Exception) {
            }
        }.apply {
            isDaemon = true
            start()
        }

        val dest = RecordingDestination()
        val engine = AppDownloadEngine(
            httpClient = OkHttpClient(),
            destination = dest,
            wallClockMs = { nowMs },
        )
        val origin = ServerOrigin.parse("http://127.0.0.1:${rawSocket.localPort}")
        var caughtCancel = false
        val firstProgressReceived = CountDownLatch(1)
        try {
            val job = launch(Dispatchers.Default) {
                try {
                    engine.downloadGet(app, EndpointSession.remote(origin), "/slow.bin") { loaded, _ ->
                        if (loaded == 0L) firstProgressReceived.countDown()
                    }
                } catch (_: CancellationException) {
                    caughtCancel = true
                }
            }
            assertTrue(firstChunkSent.await(3, TimeUnit.SECONDS))
            assertTrue(firstProgressReceived.await(3, TimeUnit.SECONDS))
            val cancelStartNs = System.nanoTime()
            job.cancel()
            job.join()
            val cancelElapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - cancelStartNs)
            assertTrue(
                "Cancelled download must abort blocked socket promptly (< 1500ms), took ${cancelElapsedMs}ms",
                cancelElapsedMs < 1500L,
            )
        } finally {
            releaseServer.countDown()
            runCatching { rawSocket.close() }
            serverThread.join(1000)
        }

        assertTrue("Cancelled download must propagate CancellationException", caughtCancel)
        assertEquals(0, dest.commits.size)
        assertFalse("Stale orphan > 6h must be pruned", stalePart.exists())
        assertTrue("Fresh active .part must not be pruned", freshPart.exists())
        // Only the pre-seeded freshPart may remain; cancelled download's own .part must be gone.
        assertEquals(listOf(freshPart.name), stagingFiles().map { it.name })
    }

    @Test
    fun enforcesSemaphoreConcurrencyLimitOfTwo() = runBlocking {
        val activeCount = AtomicInteger(0)
        val maxObserved = AtomicInteger(0)
        val twoActiveLatch = CountDownLatch(2)

        val server = startServer { req ->
            val current = activeCount.incrementAndGet()
            maxObserved.accumulateAndGet(current, Math::max)
            twoActiveLatch.countDown()
            try {
                Thread.sleep(120L)
            } finally {
                activeCount.decrementAndGet()
            }
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/octet-stream")
                .body("body-${req.path}".toByteArray())
        }

        val origin = ServerOrigin.parse(server.url())
        val session = EndpointSession.remote(origin)
        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)

        val results = (1..4).map { idx ->
            async {
                engine.downloadGet(app, session, "/item-$idx.bin")
            }
        }.awaitAll()

        assertEquals(4, results.size)
        assertEquals(4, dest.commits.size)
        assertTrue("Expected at least 2 concurrent downloads, observed ${maxObserved.get()}", maxObserved.get() >= 2)
        assertTrue(
            "Semaphore(2) violated: peak concurrency was ${maxObserved.get()}",
            maxObserved.get() <= AppDownloadEngine.MAX_CONCURRENT_DOWNLOADS,
        )
    }

    @Test
    fun commitStagedFilePublishesAndDeletesStagingAndUnwrapsTofuErrors() = runBlocking {
        val dest = RecordingDestination()
        val engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest)

        val staged = engine.createStagingFile(app)
        val ndjson = """{"event":"ok"}""" + "\n"
        staged.writeText(ndjson)

        val saved = engine.commitStagedFile(
            context = app,
            stagedFile = staged,
            fallbackFileName = "diagnostics",
            mimeType = "application/x-ndjson",
        )
        assertEquals("diagnostics.ndjson", saved.displayName)
        assertEquals("application/x-ndjson", saved.mimeType)
        assertEquals(ndjson.toByteArray().size.toLong(), saved.bytesWritten)
        assertFalse("Staged file must be deleted after commit", staged.exists())

        // Verify TofuCertificateUntrustedException unwrapping.
        val tofuCause = TofuCertificateUntrustedException(
            originUrl = "https://selfsigned.example.com",
            sha256Hex = "ab".repeat(32),
            subjectDn = "CN=selfsigned.example.com",
            issuerDn = "CN=Self CA",
            notBeforeMs = 1700000000000L,
            notAfterMs = 1800000000000L,
            fingerprintChanged = false,
        )
        val tofuClient = OkHttpClient.Builder().addInterceptor {
            throw SSLHandshakeException("untrusted").apply { initCause(tofuCause) }
        }.build()
        val tofuEngine = AppDownloadEngine(httpClient = tofuClient, destination = dest)
        val thrown = runCatching {
            tofuEngine.downloadGet(
                app,
                EndpointSession.remote(ServerOrigin.parse("https://selfsigned.example.com")),
                "/file.epub",
            )
        }.exceptionOrNull()
        assertTrue("Expected TofuCertificateUntrustedException, got $thrown", thrown is TofuCertificateUntrustedException)
        assertEquals("ab".repeat(32), (thrown as TofuCertificateUntrustedException).sha256Hex)
    }

    @Test
    fun executeCancellableAbortsBlockedHeadersImmediatelyOnCoroutineCancel() = runBlocking {
        val requestReceived = CountDownLatch(1)
        val releaseServer = CountDownLatch(1)
        val rawSocket = ServerSocket(0, 5, InetAddress.getByName("127.0.0.1"))
        val serverThread = Thread {
            try {
                rawSocket.accept().use { clientSocket ->
                    clientSocket.getInputStream().read(ByteArray(1024))
                    requestReceived.countDown()
                    // Hold socket open without sending headers for 5s.
                    releaseServer.await(5, TimeUnit.SECONDS)
                }
            } catch (_: Exception) {
            }
        }.apply {
            isDaemon = true
            start()
        }

        val client = OkHttpClient()
        var caughtCancel = false
        try {
            val job = launch(Dispatchers.IO) {
                val req = okhttp3.Request.Builder()
                    .url("http://127.0.0.1:${rawSocket.localPort}/hang")
                    .build()
                try {
                    client.newCall(req).executeCancellable { it.code }
                } catch (_: CancellationException) {
                    caughtCancel = true
                }
            }
            assertTrue(requestReceived.await(3, TimeUnit.SECONDS))
            val cancelStartNs = System.nanoTime()
            job.cancel()
            job.join()
            val cancelElapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - cancelStartNs)
            assertTrue(
                "executeCancellable must interrupt blocked call.execute() in < 1500ms, took ${cancelElapsedMs}ms",
                cancelElapsedMs < 1500L,
            )
            assertTrue("Expected CancellationException on cancelled call", caughtCancel)
        } finally {
            releaseServer.countDown()
            runCatching { rawSocket.close() }
            serverThread.join(1000)
        }
    }
}
