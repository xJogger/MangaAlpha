package io.github.xjogger.fakekomga115.reader.data

import android.content.Context
import android.os.Looper
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.Job
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReaderProgressTest {
    private lateinit var server1: LocalTestHttpServer
    private lateinit var server2: LocalTestHttpServer
    private lateinit var origin1: ServerOrigin
    private lateinit var origin2: ServerOrigin
    private val server1Patches = CopyOnWriteArrayList<RecordedPatch>()
    private val server2Patches = CopyOnWriteArrayList<RecordedPatch>()
    private val offline = AtomicBoolean(false)
    private val failBook404 = CopyOnWriteArrayList<String>()

    private data class RecordedPatch(
        val bookId: String,
        val userId: String?,
        val orderHeader: String?,
        val clientUpdatedAt: String?,
        val baselineUpdatedAt: String?,
        val page: Int,
        val completed: Boolean,
    )

    @Before
    fun setUp() {
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
        RuntimeEnvironment.getApplication()
            .getSharedPreferences("reader_progress_queue", Context.MODE_PRIVATE)
            .edit().clear().commit()
        server1Patches.clear()
        server2Patches.clear()
        offline.set(false)
        failBook404.clear()

        server1 = LocalTestHttpServer { req -> handleServer(req, server1Patches) }
        server2 = LocalTestHttpServer { req -> handleServer(req, server2Patches) }
        origin1 = ServerOrigin.parse(server1.url())
        origin2 = ServerOrigin.parse(server2.url())
    }

    @After
    fun tearDown() {
        server1.close()
        server2.close()
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    private fun handleServer(
        req: LocalTestHttpServer.Request,
        recorded: MutableList<RecordedPatch>,
    ): LocalTestHttpServer.Response {
        if (req.path == "/api/v1/users/me") {
            val cookie = req.header("Cookie").orEmpty()
            val uid = if (cookie.contains("bob")) "user-bob" else "user-alice"
            return LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/json")
                .body("""{"id":"$uid","roles":["USER"]}""")
        }
        if (req.method == "PATCH" && req.path.startsWith("/api/v1/books/") && req.path.endsWith("/read-progress")) {
            val bookId = req.path.removePrefix("/api/v1/books/").removeSuffix("/read-progress")
            if (offline.get()) {
                return LocalTestHttpServer.Response(503, "Service Unavailable").body("""{"error":"OFFLINE"}""")
            }
            if (failBook404.contains(bookId)) {
                return LocalTestHttpServer.Response(404, "Not Found").body("""{"error":"NOT_FOUND"}""")
            }
            val payload = JSONObject(String(req.body, Charsets.UTF_8))
            recorded += RecordedPatch(
                bookId = bookId,
                userId = req.header("X-FK115-User-Id"),
                orderHeader = req.header(ReaderApi.PROGRESS_ORDER_HEADER),
                clientUpdatedAt = req.header(ReaderApi.PROGRESS_CLIENT_UPDATED_AT_HEADER),
                baselineUpdatedAt = req.header(ReaderApi.PROGRESS_BASELINE_UPDATED_AT_HEADER),
                page = payload.getInt("page"),
                completed = payload.getBoolean("completed"),
            )
            return LocalTestHttpServer.Response(204, "No Content")
        }
        return LocalTestHttpServer.Response(404, "Not Found")
    }

    @Test
    fun offlineFailurePersistsQueueWithMonotonicOrderHeaderAndReplaysOnNextLaunch() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        setSession(origin1, "alice-${UUID.randomUUID()}")
        val api1 = ReaderApi(ReaderPreferences.Session(origin1, false)).apply { identify() }
        val progress1 = ReaderProgress(app, api1, incognito = false)
        val book = ReaderBook("book-1", "series-1", "Vol 1", "1", 1)

        // Fail while offline: both updates must persist latest page with monotonically increasing sequence.
        offline.set(true)
        progress1.viewed(book, page = 3, total = 20)
        progress1.viewed(book, page = 7, total = 20)
        awaitJob(progress1.flush())
        assertTrue(server1Patches.isEmpty())
        assertTrue(progress1.hasPending)
        assertTrue(ReaderProgressReplayer.hasPending(app, origin1, false, "user-alice"))

        // Simulate app restart with a brand new ReaderProgress instance once network recovers.
        offline.set(false)
        val api2 = ReaderApi(ReaderPreferences.Session(origin1, false)).apply { identify() }
        val progress2 = ReaderProgress(app, api2, incognito = false)
        awaitJob(progress2.replayPersisted())

        assertEquals(1, server1Patches.size)
        val firstPatch = server1Patches[0]
        assertEquals("book-1", firstPatch.bookId)
        assertEquals("user-alice", firstPatch.userId)
        assertEquals(7, firstPatch.page)
        assertFalse(firstPatch.completed)
        assertNotNull(firstPatch.orderHeader)
        val (writer1, seq1) = parseOrderHeader(firstPatch.orderHeader!!)
        assertEquals(2L, seq1)
        assertFalse(progress2.hasPending)
        assertFalse(ReaderProgressReplayer.hasPending(app, origin1, false, "user-alice"))

        // Next update after restart must keep the same persisted writerId and strictly increment sequence.
        progress2.viewed(book, page = 20, total = 20)
        awaitJob(progress2.flush())
        assertEquals(2, server1Patches.size)
        val secondPatch = server1Patches[1]
        assertEquals(20, secondPatch.page)
        assertTrue(secondPatch.completed)
        val (writer2, seq2) = parseOrderHeader(secondPatch.orderHeader!!)
        assertEquals(writer1, writer2)
        assertTrue("Sequence must strictly increase across restarts", seq2 > seq1)
    }

    @Test
    fun persistedQueueIsStrictlyIsolatedAcrossAccountsAndServerOrigins() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val store = SharedPreferencesProgressQueueStore.forContext(app)

        // Alice fails to sync book-alice on origin1.
        setSession(origin1, "alice-${UUID.randomUUID()}")
        val aliceApi1 = ReaderApi(ReaderPreferences.Session(origin1, false)).apply { identify() }
        val aliceProgress = ReaderProgress(app, aliceApi1, incognito = false)
        offline.set(true)
        aliceProgress.viewed(ReaderBook("book-alice", "series-a", "Alice Vol", "1", 1), page = 9, total = 30)
        awaitJob(aliceProgress.flush())
        assertTrue(ReaderProgressReplayer.hasPending(app, origin1, false, "user-alice"))

        // Network returns, but Bob logs into origin1 -> Bob must NEVER see or replay Alice's queue.
        offline.set(false)
        setSession(origin1, "bob-${UUID.randomUUID()}")
        val bobSession = ReaderPreferences.Session(origin1, false)
        assertFalse(ReaderProgressReplayer.hasPending(app, origin1, false, "user-bob"))
        val bobReplayed = ReaderProgressReplayer.replayAccountQueue(store, bobSession, "user-bob", "dev-1")
        assertTrue(bobReplayed.isEmpty())
        assertTrue(server1Patches.isEmpty())

        // Alice connects to origin2 -> origin2 must NEVER replay origin1's queue.
        setSession(origin2, "alice-${UUID.randomUUID()}")
        val aliceOrigin2Session = ReaderPreferences.Session(origin2, false)
        assertFalse(ReaderProgressReplayer.hasPending(app, origin2, false, "user-alice"))
        val origin2Replayed = ReaderProgressReplayer.replayAccountQueue(store, aliceOrigin2Session, "user-alice", "dev-1")
        assertTrue(origin2Replayed.isEmpty())
        assertTrue(server2Patches.isEmpty())

        // Alice logs back into origin1 -> MainActivity replayer syncs book-alice cleanly under user-alice.
        setSession(origin1, "alice-${UUID.randomUUID()}")
        val aliceOrigin1Session = ReaderPreferences.Session(origin1, false)
        val replayed = ReaderProgressReplayer.replayAccountQueue(store, aliceOrigin1Session, "user-alice", "dev-1")
        assertEquals(1, replayed.size)
        assertEquals("book-alice", replayed[0].bookId)
        assertEquals(1, server1Patches.size)
        assertEquals("user-alice", server1Patches[0].userId)
        assertEquals(9, server1Patches[0].page)
        assertFalse(ReaderProgressReplayer.hasPending(app, origin1, false, "user-alice"))
    }

    @Test
    fun nonRetryable404DropsMissingBookAndContinuesReplayingRemainingBooks() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        setSession(origin1, "alice-${UUID.randomUUID()}")
        val api = ReaderApi(ReaderPreferences.Session(origin1, false)).apply { identify() }
        val progress = ReaderProgress(app, api, incognito = false)

        offline.set(true)
        progress.viewed(ReaderBook("deleted-book", "s1", "Gone", "1", 1), page = 2, total = 10)
        progress.viewed(ReaderBook("live-book", "s1", "Live", "2", 1), page = 5, total = 10)
        awaitJob(progress.flush())

        offline.set(false)
        failBook404.add("deleted-book")
        awaitJob(progress.flush())

        assertEquals(1, server1Patches.size)
        assertEquals("live-book", server1Patches[0].bookId)
        assertEquals(5, server1Patches[0].page)
        assertFalse(progress.hasPending)
    }

    @Test
    fun updateLowBandwidthModeConsumesPutResponseDirectlyAndFallsBackOn204() = runBlocking {
        val getMeCalls = AtomicInteger(0)
        val putPrefsCalls = AtomicInteger(0)
        val return204OnPut = AtomicBoolean(false)
        val testServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"u1","roles":["USER"]}""")
                req.path == "/admin/api/me/preferences" && req.method == "PUT" -> {
                    putPrefsCalls.incrementAndGet()
                    if (return204OnPut.get()) {
                        LocalTestHttpServer.Response(204, "No Content")
                    } else {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "application/json")
                            .body(
                                """{
                                    "lowBandwidthPolicy":"default_off",
                                    "lowBandwidthMode":true,
                                    "lowBandwidthEffective":true,
                                    "preferences":{
                                        "lowBandwidthPolicy":"default_off",
                                        "lowBandwidthMode":true,
                                        "lowBandwidthEffective":true
                                    }
                                }""",
                            )
                    }
                }
                req.path == "/admin/api/me" && req.method == "GET" -> {
                    getMeCalls.incrementAndGet()
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .body("""{"preferences":{"lowBandwidthPolicy":"default_off","lowBandwidthMode":false,"lowBandwidthEffective":false}}""")
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val testOrigin = ServerOrigin.parse(testServer.url())
            setSession(testOrigin, "alice-${UUID.randomUUID()}")
            val api = ReaderApi(ReaderPreferences.Session(testOrigin, false)).apply { identify() }

            val direct = api.updateLowBandwidthMode(true)
            assertEquals(LowBandwidthState("default_off", true, true), direct)
            assertEquals(1, putPrefsCalls.get())
            assertEquals("PUT response should avoid redundant GET /admin/api/me", 0, getMeCalls.get())

            return204OnPut.set(true)
            val fallback = api.updateLowBandwidthMode(false)
            assertEquals(LowBandwidthState("default_off", false, false), fallback)
            assertEquals(2, putPrefsCalls.get())
            assertEquals(1, getMeCalls.get())
        } finally {
            testServer.close()
        }
    }

    @Test
    fun replayIfPendingCoalescesConcurrentTriggersPerOriginAndUser() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val store = SharedPreferencesProgressQueueStore.forContext(app)
        val patchEntered = CountDownLatch(1)
        val releasePatch = CountDownLatch(1)
        val patchCalls = AtomicInteger(0)
        val callbackCalls = AtomicInteger(0)
        val syncedBooks = CopyOnWriteArrayList<String>()

        val gatedServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-alice","roles":["USER"]}""")
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
                    patchCalls.incrementAndGet()
                    patchEntered.countDown()
                    releasePatch.await(5, TimeUnit.SECONDS)
                    LocalTestHttpServer.Response(204, "No Content")
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val gatedOrigin = ServerOrigin.parse(gatedServer.url())
            setSession(gatedOrigin, "alice-${UUID.randomUUID()}")
            val session = ReaderPreferences.Session(gatedOrigin, false)
            val originKey = progressOriginKey(gatedOrigin, false)
            store.upsert(
                originKey,
                "user-alice",
                PersistedProgressEntry(
                    bookId = "book-coalesce",
                    seriesId = "series-coalesce",
                    page = 12,
                    total = 30,
                    completed = false,
                    writerId = "0123456789abcdef0123456789abcdef",
                    sequence = 1L,
                    updatedAt = System.currentTimeMillis(),
                ),
            )

            val callback = ReaderProgressReplayer.SyncCallback { _, entries ->
                callbackCalls.incrementAndGet()
                syncedBooks.addAll(entries.map { it.bookId })
            }

            // Simulate onResume, onPageFinished, and NetworkCallback.onAvailable firing simultaneously.
            val firstJob = ReaderProgressReplayer.replayIfPending(store, session, "user-alice", "dev-1", callback)
            assertNotNull(firstJob)
            assertTrue(patchEntered.await(5, TimeUnit.SECONDS))

            val secondJob = ReaderProgressReplayer.replayIfPending(store, session, "user-alice", "dev-1", callback)
            val thirdJob = ReaderProgressReplayer.replayIfPending(store, session, "user-alice", "dev-1", callback)
            assertEquals("Concurrent trigger #2 must coalesce into active replay", null, secondJob)
            assertEquals("Concurrent trigger #3 must coalesce into active replay", null, thirdJob)

            releasePatch.countDown()
            awaitJob(firstJob)

            assertEquals("Coalesced replay must issue strictly 1 PATCH", 1, patchCalls.get())
            assertEquals("Coalesced replay must emit strictly 1 sync callback", 1, callbackCalls.get())
            assertEquals(listOf("book-coalesce"), syncedBooks.toList())
            assertFalse(ReaderProgressReplayer.hasPending(app, gatedOrigin, false, "user-alice"))
        } finally {
            releasePatch.countDown()
            gatedServer.close()
        }
    }

    @Test
    fun monotonicSubsecondClockAdvancesStrictlyOnSameMillisecondAndRollback() {
        var fakeWall = 1_767_000_000_500L
        val clock = MonotonicSubsecondClock { fakeWall }

        val t1 = clock.next()
        val t2 = clock.next()
        val t3 = clock.next()
        assertEquals(1_767_000_000_500L, t1.epochMillis)
        assertTrue("Same-ms burst must strictly advance", t2 > t1 && t3 > t2)
        assertEquals(t1.epochMillis + 1L, t2.epochMillis)
        assertEquals(t2.epochMillis + 1L, t3.epochMillis)

        // Simulate NTP / OS wall-clock jumping backwards by 60 seconds.
        fakeWall -= 60_000L
        val t4 = clock.next()
        assertTrue("Wall-clock rollback must never regress monotonic clock", t4 > t3)

        // Aligning to a sub-millisecond remote instant guarantees the next local tick is strictly newer.
        val remoteInstant = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:05.123456789Z"))
        assertEquals(456_789, remoteInstant.subMilliNanos)
        clock.alignAtLeast(remoteInstant)
        val t5 = clock.next()
        assertTrue("Next local tick after alignAtLeast must be strictly greater than sub-ms remote", t5 > remoteInstant)

        // RFC3339 UTC formatting and timezone offset parsing round-trip cleanly on API 23+.
        val formatted = t5.toRfc3339Utc()
        assertTrue("Expected sub-second RFC3339 UTC timestamp: $formatted", formatted.endsWith("Z") && formatted.contains("."))
        assertEquals(t5, ProgressInstant.parseRfc3339(formatted))

        val offsetInstant = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T16:00:05.250+08:00"))
        val utcInstant = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:05.250Z"))
        assertEquals(utcInstant, offsetInstant)
        assertNull(ProgressInstant.parseRfc3339("not-a-timestamp"))
        assertNull(ProgressInstant.parseRfc3339("2026-02-30T08:00:00Z"))
    }

    @Test
    fun evaluateRemoteProgressConflictRequiresStrictlyNewerTimestampAndDifferentPage() {
        val localTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:05.100Z"))
        val olderTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:04.999Z"))
        val subMsNewerTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:05.100500Z"))

        assertNull(
            "Older remote must not show conflict banner",
            evaluateRemoteProgressConflict("b1", 5, 30, localTs, RemoteReadProgress(18, false, olderTs)),
        )
        assertNull(
            "Equal timestamp remote must not show conflict banner",
            evaluateRemoteProgressConflict("b1", 5, 30, localTs, RemoteReadProgress(18, false, localTs)),
        )
        assertNull(
            "Same page remote must not show conflict banner even if newer",
            evaluateRemoteProgressConflict("b1", 5, 30, localTs, RemoteReadProgress(5, false, subMsNewerTs)),
        )
        assertNull(
            "Missing remote timestamp must not show conflict banner",
            evaluateRemoteProgressConflict("b1", 5, 30, localTs, RemoteReadProgress(18, false, null)),
        )

        val conflict = evaluateRemoteProgressConflict(
            "b1",
            currentPage = 5,
            totalPages = 30,
            localUpdatedAt = localTs,
            remote = RemoteReadProgress(18, false, subMsNewerTs, "2026-12-27T08:00:05.100500Z"),
        )
        assertNotNull("Strictly newer remote on different page must surface conflict", conflict)
        assertEquals("b1", conflict!!.bookId)
        assertEquals(18, conflict.remotePage)
        assertEquals(subMsNewerTs, conflict.remoteUpdatedAt)

        // First-time local open (localUpdatedAt == null) with newer remote on different page also surfaces conflict.
        val firstOpenConflict = evaluateRemoteProgressConflict(
            "b1",
            currentPage = 1,
            totalPages = 30,
            localUpdatedAt = null,
            remote = RemoteReadProgress(22, false, subMsNewerTs),
        )
        assertNotNull(firstOpenConflict)
        assertEquals(22, firstOpenConflict!!.remotePage)
    }

    @Test
    fun progressWritesEmitMonotonicClientTimestampsAlignToRemoteAndRespectStaleBaseline() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val staleNext = AtomicBoolean(false)
        val serverUpdatedHeader = AtomicReference<String?>(null)
        val recordedHeaders = CopyOnWriteArrayList<Triple<String?, String?, Int>>()
        val tsServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-clock","roles":["USER"]}""")
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
                    val payload = JSONObject(String(req.body, Charsets.UTF_8))
                    recordedHeaders += Triple(
                        req.header(ReaderApi.PROGRESS_CLIENT_UPDATED_AT_HEADER),
                        req.header(ReaderApi.PROGRESS_BASELINE_UPDATED_AT_HEADER),
                        payload.getInt("page"),
                    )
                    val resp = LocalTestHttpServer.Response(204, "No Content")
                    if (staleNext.get()) {
                        resp.setHeader(ReaderApi.PROGRESS_STALE_HEADER, "1")
                    } else {
                        serverUpdatedHeader.get()?.let { resp.setHeader(ReaderApi.PROGRESS_UPDATED_AT_HEADER, it) }
                    }
                    resp
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val tsOrigin = ServerOrigin.parse(tsServer.url())
            setSession(tsOrigin, "clock-${UUID.randomUUID()}")
            val api = ReaderApi(ReaderPreferences.Session(tsOrigin, false)).apply { identify() }
            val store = SharedPreferencesProgressQueueStore.forContext(app)
            var wallMs = 1_767_000_010_000L
            val progress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { wallMs })
            val book = ReaderBook("book-ts", "series-ts", "Vol TS", "1", 1)

            // 1. Write page 4 -> server returns baseline T1.
            serverUpdatedHeader.set("2026-12-27T08:01:00.100Z")
            progress.viewed(book, page = 4, total = 30)
            awaitJob(progress.flush())
            assertEquals(1, recordedHeaders.size)
            val ts1 = checkNotNull(ProgressInstant.parseRfc3339(recordedHeaders[0].first))

            // 2. Write page 6 with wall clock rolled backwards -> clientUpdatedAt still > ts1 and carries baseline T1.
            wallMs -= 30_000L
            staleNext.set(true)
            progress.viewed(book, page = 6, total = 30)
            awaitJob(progress.flush())
            assertEquals(2, recordedHeaders.size)
            val ts2 = checkNotNull(ProgressInstant.parseRfc3339(recordedHeaders[1].first))
            assertTrue("Client timestamp must advance past server baseline & previous tick", ts2 > ts1)
            assertEquals("2026-12-27T08:01:00.100Z", recordedHeaders[1].second)
            // Stale response must NOT advance saved baseline.
            assertEquals("2026-12-27T08:01:00.100Z", progress.localSnapshot(book.id)?.serverBaselineUpdatedAt)

            // 3. Align to remote page 20 at future timestamp T_remote -> clears stale pending and aligns clock.
            val remoteTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:10:00.500Z"))
            progress.alignToRemote(book, remotePage = 20, total = 30, remoteCompleted = false, remoteUpdatedAt = remoteTs, rawUpdatedAt = "2026-12-27T08:10:00.500Z")
            val snapAfterJump = checkNotNull(progress.localSnapshot(book.id))
            assertEquals(20, snapAfterJump.page)
            assertEquals(remoteTs, snapAfterJump.updatedAt)
            assertEquals(20, progress.resolveLocalOpenPage(book.id, requestedPage = 0, fallbackResumePage = 1, totalPages = 30))

            // 4. Subsequent keepLocalAfterConflict advances strictly past T_remote.
            staleNext.set(false)
            serverUpdatedHeader.set("2026-12-27T08:10:01.000Z")
            progress.keepLocalAfterConflict(book, page = 21, total = 30, pageFinished = true, remoteUpdatedAt = remoteTs)
            awaitJob(progress.flush())
            assertEquals(3, recordedHeaders.size)
            val ts3 = checkNotNull(ProgressInstant.parseRfc3339(recordedHeaders[2].first))
            assertTrue("Write after conflict resolution must strictly exceed remote timestamp", ts3 > remoteTs)
            assertEquals(21, recordedHeaders[2].third)
        } finally {
            tsServer.close()
        }
    }

    private fun awaitJob(job: Job?) {
        if (job == null) return
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(8)
        val looper = shadowOf(Looper.getMainLooper())
        while (!job.isCompleted && System.nanoTime() < deadline) {
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            Thread.sleep(10)
        }
        assertTrue("Expected job to complete within timeout", job.isCompleted)
    }

    private fun setSession(origin: ServerOrigin, token: String) {
        PlatformCookieStore.setCookie(origin.url, "fk115_session=$token; Path=/")
        shadowOf(Looper.getMainLooper()).idle()
    }

    private fun parseOrderHeader(value: String): Pair<String, Long> {
        val parts = value.split(':')
        assertEquals("Expected <writerId>:<sequence>", 2, parts.size)
        val writer = parts[0]
        val seq = parts[1].toLong()
        assertTrue("writerId must be 32 lowercase hex chars: $writer", writer.matches(Regex("^[0-9a-f]{32}$")))
        assertTrue("sequence must be >= 1", seq >= 1L)
        return writer to seq
    }
}
