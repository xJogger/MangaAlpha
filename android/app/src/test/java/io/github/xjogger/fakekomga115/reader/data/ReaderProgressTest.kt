package io.github.xjogger.fakekomga115.reader.data

import android.content.Context
import android.os.Looper
import io.github.xjogger.fakekomga115.reader.controller.ReaderProgressConflictController
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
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
            progress.keepLocalAfterConflict(
                book,
                page = 21,
                total = 30,
                pageFinished = true,
                remoteUpdatedAt = remoteTs,
                rawUpdatedAt = "2026-12-27T08:10:00.500Z",
            )
            awaitJob(progress.flush())
            assertEquals(3, recordedHeaders.size)
            val ts3 = checkNotNull(ProgressInstant.parseRfc3339(recordedHeaders[2].first))
            assertTrue("Write after conflict resolution must strictly exceed remote timestamp", ts3 > remoteTs)
            assertEquals("2026-12-27T08:10:00.500Z", recordedHeaders[2].second)
            assertEquals(21, recordedHeaders[2].third)
        } finally {
            tsServer.close()
        }
    }

    @Test
    fun keepLocalAfterConflictAndConflictControllerAdvanceServerBaselineWithoutPriorAlignToRemote() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val remoteResponse = AtomicReference<String?>(null)
        val probeGate = AtomicReference<CountDownLatch?>(null)
        val recordedPatches = CopyOnWriteArrayList<RecordedPatch>()
        val casServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-cas","roles":["USER"]}""")
                req.method == "GET" && req.path.endsWith("/read-progress") -> {
                    probeGate.get()?.await(5, TimeUnit.SECONDS)
                    val body = remoteResponse.get()
                    if (body == null) {
                        LocalTestHttpServer.Response(204, "No Content")
                    } else {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "application/json")
                            .body(body)
                    }
                }
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
                    val bookId = req.path.removePrefix("/api/v1/books/").removeSuffix("/read-progress")
                    val payload = JSONObject(String(req.body, Charsets.UTF_8))
                    recordedPatches += RecordedPatch(
                        bookId = bookId,
                        userId = req.header("X-FK115-User-Id"),
                        orderHeader = req.header(ReaderApi.PROGRESS_ORDER_HEADER),
                        clientUpdatedAt = req.header(ReaderApi.PROGRESS_CLIENT_UPDATED_AT_HEADER),
                        baselineUpdatedAt = req.header(ReaderApi.PROGRESS_BASELINE_UPDATED_AT_HEADER),
                        page = payload.getInt("page"),
                        completed = payload.getBoolean("completed"),
                    )
                    LocalTestHttpServer.Response(204, "No Content")
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        val controllerScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        try {
            val casOrigin = ServerOrigin.parse(casServer.url())
            setSession(casOrigin, "cas-${UUID.randomUUID()}")
            val api = ReaderApi(ReaderPreferences.Session(casOrigin, false)).apply { identify() }
            val store = SharedPreferencesProgressQueueStore.forContext(app)
            val originKey = progressOriginKey(casOrigin, false)
            var wallMs = 1_767_000_020_000L
            val progress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { wallMs })

            val oldBaseline = "2026-12-27T08:00:00.100Z"
            val oldTs = checkNotNull(ProgressInstant.parseRfc3339(oldBaseline))
            val remoteRaw1 = "2026-12-27T08:12:00.500Z"
            val remoteTs1 = checkNotNull(ProgressInstant.parseRfc3339(remoteRaw1))

            // 1. Direct keepLocalAfterConflict WITHOUT prior alignToRemote must advance both
            //    localSnapshot.serverBaselineUpdatedAt and X-FK115-Progress-Baseline-Updated-At.
            val bookKeep = ReaderBook("book-keep", "series-cas", "Vol Keep", "1", 1)
            store.saveLocalSnapshot(
                originKey,
                "user-cas",
                LocalProgressSnapshot("book-keep", "series-cas", page = 4, total = 30, completed = false, updatedAt = oldTs, serverBaselineUpdatedAt = oldBaseline),
            )
            progress.seedOpenedPosition(bookKeep, 4, 30, pageFinished = true, snapshot = checkNotNull(progress.localSnapshot("book-keep")))
            progress.keepLocalAfterConflict(
                book = bookKeep,
                page = 4,
                total = 30,
                pageFinished = true,
                remoteUpdatedAt = remoteTs1,
                rawUpdatedAt = remoteRaw1,
            )
            assertEquals(remoteRaw1, progress.localSnapshot("book-keep")?.serverBaselineUpdatedAt)
            awaitJob(progress.flush())
            assertEquals(1, recordedPatches.size)
            assertEquals("book-keep", recordedPatches[0].bookId)
            assertEquals(remoteRaw1, recordedPatches[0].baselineUpdatedAt)
            assertTrue(checkNotNull(ProgressInstant.parseRfc3339(recordedPatches[0].clientUpdatedAt)) > remoteTs1)

            // Also verify null rawUpdatedAt falls back to remoteUpdatedAt.toRfc3339Utc().
            val bookKeepNullRaw = ReaderBook("book-keep-null", "series-cas", "Vol NullRaw", "2", 1)
            val remoteTsNullRaw = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:13:00.250Z"))
            store.saveLocalSnapshot(
                originKey,
                "user-cas",
                LocalProgressSnapshot("book-keep-null", "series-cas", page = 3, total = 30, completed = false, updatedAt = oldTs, serverBaselineUpdatedAt = oldBaseline),
            )
            progress.seedOpenedPosition(bookKeepNullRaw, 3, 30, pageFinished = true, snapshot = checkNotNull(progress.localSnapshot("book-keep-null")))
            progress.keepLocalAfterConflict(
                book = bookKeepNullRaw,
                page = 3,
                total = 30,
                pageFinished = true,
                remoteUpdatedAt = remoteTsNullRaw,
                rawUpdatedAt = null,
            )
            assertEquals(remoteTsNullRaw.toRfc3339Utc(), progress.localSnapshot("book-keep-null")?.serverBaselineUpdatedAt)
            awaitJob(progress.flush())
            assertEquals(2, recordedPatches.size)
            assertEquals(remoteTsNullRaw.toRfc3339Utc(), recordedPatches[1].baselineUpdatedAt)

            // 2. ConflictController.onUserTurnedPage (with active ConflictBanner, no alignToRemote)
            //    must advance serverBaselineUpdatedAt so the turn PATCH carries the remote baseline.
            val bookTurn = ReaderBook("book-turn", "series-cas", "Vol Turn", "3", 1)
            val remoteRawTurn = "2026-12-27T08:15:00.750Z"
            val remoteTsTurn = checkNotNull(ProgressInstant.parseRfc3339(remoteRawTurn))
            store.saveLocalSnapshot(
                originKey,
                "user-cas",
                LocalProgressSnapshot("book-turn", "series-cas", page = 5, total = 30, completed = false, updatedAt = oldTs, serverBaselineUpdatedAt = oldBaseline),
            )
            remoteResponse.set("""{"page":22,"completed":false,"lastModified":"$remoteRawTurn"}""")
            var activeBookId: String? = bookTurn.id
            var activePage = 5
            val controller = ReaderProgressConflictController(
                scope = controllerScope,
                isIncognito = { false },
                isActive = { true },
                activeBookId = { activeBookId },
                currentPage = { activePage },
                currentPageFinished = { true },
                totalPages = { 30 },
                apiProvider = { api },
                progressProvider = { progress },
            )
            controller.prepareForOpen(bookTurn, requestedPage = 0, pageFinished = true, totalPages = 30)
            controller.probeOnce(bookTurn, totalPages = 30)
            waitUntilMain { controller.state is RemoteProgressConflictState.ConflictBanner }

            activePage = 6
            controller.onUserTurnedPage()
            assertEquals(RemoteProgressConflictState.Resolved, controller.state)
            assertEquals(remoteRawTurn, progress.localSnapshot("book-turn")?.serverBaselineUpdatedAt)
            progress.viewed(bookTurn, page = 6, total = 30)
            awaitJob(progress.flush())
            assertEquals(3, recordedPatches.size)
            assertEquals("book-turn", recordedPatches[2].bookId)
            assertEquals(6, recordedPatches[2].page)
            assertEquals(remoteRawTurn, recordedPatches[2].baselineUpdatedAt)
            assertTrue(checkNotNull(ProgressInstant.parseRfc3339(recordedPatches[2].clientUpdatedAt)) > remoteTsTurn)

            // 3. ConflictController.dismissConflict passes rawUpdatedAt and advances serverBaselineUpdatedAt.
            val bookDismiss = ReaderBook("book-dismiss", "series-cas", "Vol Dismiss", "4", 1)
            val remoteRawDismiss = "2026-12-27T08:16:00.333Z"
            val remoteTsDismiss = checkNotNull(ProgressInstant.parseRfc3339(remoteRawDismiss))
            store.saveLocalSnapshot(
                originKey,
                "user-cas",
                LocalProgressSnapshot("book-dismiss", "series-cas", page = 7, total = 30, completed = false, updatedAt = oldTs, serverBaselineUpdatedAt = oldBaseline),
            )
            remoteResponse.set("""{"page":25,"completed":false,"lastModified":"$remoteRawDismiss"}""")
            controller.reset()
            activeBookId = bookDismiss.id
            activePage = 7
            controller.prepareForOpen(bookDismiss, requestedPage = 0, pageFinished = true, totalPages = 30)
            controller.probeOnce(bookDismiss, totalPages = 30)
            waitUntilMain { controller.state is RemoteProgressConflictState.ConflictBanner }

            controller.dismissConflict(bookDismiss)
            assertEquals(RemoteProgressConflictState.Resolved, controller.state)
            assertEquals(remoteRawDismiss, progress.localSnapshot("book-dismiss")?.serverBaselineUpdatedAt)
            awaitJob(progress.flush())
            assertEquals(4, recordedPatches.size)
            assertEquals("book-dismiss", recordedPatches[3].bookId)
            assertEquals(7, recordedPatches[3].page)
            assertEquals(remoteRawDismiss, recordedPatches[3].baselineUpdatedAt)
            assertTrue(checkNotNull(ProgressInstant.parseRfc3339(recordedPatches[3].clientUpdatedAt)) > remoteTsDismiss)

            // 4. Late probeOnce returning a newer remote AFTER userNavigated == true must still
            //    advance serverBaselineUpdatedAt so local writes never stay stuck on oldBaseline.
            val bookLateProbe = ReaderBook("book-late", "series-cas", "Vol Late", "5", 1)
            val remoteRawLate = "2026-12-27T08:14:00.900Z"
            // Wall clock ahead of remote so evaluateRemoteProgressConflict returns null after user turns.
            wallMs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:17:00.000Z")).epochMillis
            store.saveLocalSnapshot(
                originKey,
                "user-cas",
                LocalProgressSnapshot("book-late", "series-cas", page = 2, total = 30, completed = false, updatedAt = oldTs, serverBaselineUpdatedAt = oldBaseline),
            )
            val gate = CountDownLatch(1)
            probeGate.set(gate)
            remoteResponse.set("""{"page":19,"completed":false,"lastModified":"$remoteRawLate"}""")
            controller.reset()
            activeBookId = bookLateProbe.id
            activePage = 2
            controller.prepareForOpen(bookLateProbe, requestedPage = 0, pageFinished = true, totalPages = 30)
            controller.probeOnce(bookLateProbe, totalPages = 30)

            // User turns to page 3 BEFORE probe finishes (debounce still pending with oldBaseline).
            activePage = 3
            controller.onUserTurnedPage()
            progress.viewed(bookLateProbe, page = 3, total = 30)
            assertEquals(oldBaseline, progress.localSnapshot("book-late")?.serverBaselineUpdatedAt)

            // Release probe -> late remote snapshot advances baseline for both snapshot and unsent pending write.
            gate.countDown()
            waitUntilMain { progress.localSnapshot("book-late")?.serverBaselineUpdatedAt == remoteRawLate }
            awaitJob(progress.flush())
            assertEquals(5, recordedPatches.size)
            assertEquals("book-late", recordedPatches[4].bookId)
            assertEquals(3, recordedPatches[4].page)
            assertEquals(remoteRawLate, recordedPatches[4].baselineUpdatedAt)
        } finally {
            probeGate.get()?.countDown()
            controllerScope.cancel()
            casServer.close()
        }
    }

    @Test
    fun shouldDeferInitialOverwriteCoversCompletedBookReopenAndRequestedPageMismatch() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        setSession(origin1, "alice-${UUID.randomUUID()}")
        val api = ReaderApi(ReaderPreferences.Session(origin1, false)).apply { identify() }
        val store = SharedPreferencesProgressQueueStore.forContext(app)
        val originKey = progressOriginKey(origin1, false)
        val progress = ReaderProgress(api, incognito = false, queueStore = store)
        val controllerScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

        try {
            val localTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:00.100Z"))
            val newerRemoteTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:05:00.250Z"))
            val olderRemoteTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T07:55:00.000Z"))

            var activeBookId: String? = null
            var activePage = 1
            val controller = ReaderProgressConflictController(
                scope = controllerScope,
                isIncognito = { false },
                isActive = { true },
                activeBookId = { activeBookId },
                currentPage = { activePage },
                currentPageFinished = { true },
                totalPages = { 30 },
                apiProvider = { api },
                progressProvider = { progress },
            )

            // Case 1: Completed book (local page=30 completed=true -> reopen resumePage=1) with strictly newer remote.
            val completedBook = ReaderBook(
                id = "book-completed",
                seriesId = "s-defer",
                title = "Completed Vol",
                numberLabel = "1",
                resumePage = 1,
                remoteProgress = RemoteReadProgress(30, completed = true, updatedAt = newerRemoteTs, rawUpdatedAt = "2026-12-27T08:05:00.250Z"),
            )
            store.saveLocalSnapshot(
                originKey,
                "user-alice",
                LocalProgressSnapshot("book-completed", "s-defer", page = 30, total = 30, completed = true, updatedAt = localTs),
            )
            activeBookId = completedBook.id
            activePage = controller.prepareForOpen(completedBook, requestedPage = 0, pageFinished = true, totalPages = 30)
            assertEquals("Completed book reopen must start at resumePage=1", 1, activePage)
            assertTrue(
                "Completed book reopen with newer remote at page 30 must defer initial overwrite",
                controller.shouldDeferInitialOverwrite(completedBook, currentPage = 1, totalPages = 30, turned = false),
            )
            assertFalse(
                "Actual page turn must stop deferring overwrite",
                controller.shouldDeferInitialOverwrite(completedBook, currentPage = 2, totalPages = 30, turned = true),
            )
            controller.onUserTurnedPage()
            assertFalse(
                "After userNavigated becomes true, overwrite must no longer be deferred",
                controller.shouldDeferInitialOverwrite(completedBook, currentPage = 1, totalPages = 30, turned = false),
            )

            // Case 2: Explicit requestedPage != localSnap.page with strictly newer remote on another page.
            val mismatchBook = ReaderBook(
                id = "book-mismatch",
                seriesId = "s-defer",
                title = "Mismatch Vol",
                numberLabel = "2",
                resumePage = 18,
                remoteProgress = RemoteReadProgress(18, completed = false, updatedAt = newerRemoteTs, rawUpdatedAt = "2026-12-27T08:05:00.250Z"),
            )
            store.saveLocalSnapshot(
                originKey,
                "user-alice",
                LocalProgressSnapshot("book-mismatch", "s-defer", page = 5, total = 30, completed = false, updatedAt = localTs),
            )
            controller.reset()
            activeBookId = mismatchBook.id
            activePage = controller.prepareForOpen(mismatchBook, requestedPage = 2, pageFinished = true, totalPages = 30)
            assertEquals(2, activePage)
            assertTrue(
                "requestedPage != localSnap.page with newer remote must defer initial overwrite",
                controller.shouldDeferInitialOverwrite(mismatchBook, currentPage = 2, totalPages = 30, turned = false),
            )

            // Case 3: Older or equal remote timestamp must NOT defer when local snapshot exists.
            val olderRemoteBook = mismatchBook.copy(
                id = "book-older",
                remoteProgress = RemoteReadProgress(18, completed = false, updatedAt = olderRemoteTs, rawUpdatedAt = "2026-12-27T07:55:00.000Z"),
            )
            store.saveLocalSnapshot(
                originKey,
                "user-alice",
                LocalProgressSnapshot("book-older", "s-defer", page = 5, total = 30, completed = false, updatedAt = localTs),
            )
            controller.reset()
            activeBookId = olderRemoteBook.id
            activePage = controller.prepareForOpen(olderRemoteBook, requestedPage = 2, pageFinished = true, totalPages = 30)
            assertFalse(
                "Older remote must not defer initial overwrite",
                controller.shouldDeferInitialOverwrite(olderRemoteBook, currentPage = 2, totalPages = 30, turned = false),
            )

            // Case 4: No openingSnapshot (first open on device) defers when remote.page != currentPage.
            val freshBook = ReaderBook(
                id = "book-fresh",
                seriesId = "s-defer",
                title = "Fresh Vol",
                numberLabel = "3",
                resumePage = 15,
                remoteProgress = RemoteReadProgress(15, completed = false, updatedAt = newerRemoteTs, rawUpdatedAt = "2026-12-27T08:05:00.250Z"),
            )
            controller.reset()
            activeBookId = freshBook.id
            activePage = controller.prepareForOpen(freshBook, requestedPage = 1, pageFinished = true, totalPages = 30)
            assertTrue(
                "No opening snapshot with remote on different page must defer",
                controller.shouldDeferInitialOverwrite(freshBook, currentPage = 1, totalPages = 30, turned = false),
            )
            assertFalse(
                "Same page as remote must not defer",
                controller.shouldDeferInitialOverwrite(freshBook, currentPage = 15, totalPages = 30, turned = false),
            )
        } finally {
            controllerScope.cancel()
        }
    }

    @Test
    fun replayAccountQueueDropsStaleEntriesFromSyncedAndClearsUnconfirmedDraft() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val offlineFlag = AtomicBoolean(true)
        val staleBooks = setOf("book-stale-only", "book-stale-mixed")
        val okServerUpdatedAt = "2026-12-27T08:30:00.250Z"
        val replayServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-stale-replay","roles":["USER"]}""")
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
                    if (offlineFlag.get()) {
                        return@LocalTestHttpServer LocalTestHttpServer.Response(503, "Service Unavailable")
                            .body("""{"error":"OFFLINE"}""")
                    }
                    val bookId = req.path.removePrefix("/api/v1/books/").removeSuffix("/read-progress")
                    val resp = LocalTestHttpServer.Response(204, "No Content")
                    if (bookId in staleBooks) {
                        resp.setHeader(ReaderApi.PROGRESS_STALE_HEADER, "1")
                    } else {
                        resp.setHeader(ReaderApi.PROGRESS_UPDATED_AT_HEADER, okServerUpdatedAt)
                    }
                    resp
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val replayOrigin = ServerOrigin.parse(replayServer.url())
            setSession(replayOrigin, "stale-replay-${UUID.randomUUID()}")
            val session = ReaderPreferences.Session(replayOrigin, false)
            val originKey = progressOriginKey(replayOrigin, false)
            val store = SharedPreferencesProgressQueueStore.forContext(app)
            val api = ReaderApi(session).apply { identify() }
            // Simulate a fast device clock (09:00Z) ahead of remote progress (08:15Z).
            val fastClockMs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T09:00:00.000Z")).epochMillis
            val remoteTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:15:00.000Z"))
            val progress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { fastClockMs })

            // Case 1: Stale-only offline entry via replayIfPending -> dequeued, callback NOT invoked, draft cleared.
            val staleOnlyBook = ReaderBook("book-stale-only", "series-stale", "Stale Only", "1", 1)
            progress.viewed(staleOnlyBook, page = 5, total = 30)
            awaitJob(progress.flush())
            assertTrue(store.hasPending(originKey, "user-stale-replay"))
            assertNotNull(store.loadLocalSnapshot(originKey, "user-stale-replay", staleOnlyBook.id))

            offlineFlag.set(false)
            val callbackCalls = AtomicInteger(0)
            val job = ReaderProgressReplayer.replayIfPending(
                store = store,
                session = session,
                userId = "user-stale-replay",
                deviceId = "dev-1",
                callback = ReaderProgressReplayer.SyncCallback { _, _ -> callbackCalls.incrementAndGet() },
            )
            awaitJob(job)
            assertFalse("Stale entry must be dequeued so it never replays infinitely", store.hasPending(originKey, "user-stale-replay"))
            assertEquals("Stale-only replay must not fire shelf SyncCallback", 0, callbackCalls.get())
            assertNull(
                "Unconfirmed local draft must be cleared after stale rejection",
                store.loadLocalSnapshot(originKey, "user-stale-replay", staleOnlyBook.id),
            )
            val readerAfterReplay = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { fastClockMs })
            assertEquals(
                "Reopen after stale draft cleanup must fall back to server resume page",
                22,
                readerAfterReplay.resolveLocalOpenPage(staleOnlyBook.id, requestedPage = 0, fallbackResumePage = 22, totalPages = 30),
            )
            assertNotNull(
                "Clearing fast-clock rejected draft must allow conflict detection against earlier server timestamp",
                evaluateRemoteProgressConflict(
                    bookId = staleOnlyBook.id,
                    currentPage = 5,
                    totalPages = 30,
                    localUpdatedAt = readerAfterReplay.localSnapshot(staleOnlyBook.id)?.updatedAt,
                    remote = RemoteReadProgress(22, completed = false, updatedAt = remoteTs, rawUpdatedAt = "2026-12-27T08:15:00.000Z"),
                ),
            )

            // Case 2: Mixed batch [stale, accepted] via replayAccountQueue -> both dequeued, only accepted in synced.
            offlineFlag.set(true)
            val staleMixedBook = ReaderBook("book-stale-mixed", "series-stale", "Stale Mixed", "2", 1)
            val okBook = ReaderBook("book-ok-mixed", "series-stale", "OK Mixed", "3", 1)
            val offlineProgress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { fastClockMs })
            offlineProgress.viewed(staleMixedBook, page = 4, total = 30)
            offlineProgress.viewed(okBook, page = 11, total = 30)
            awaitJob(offlineProgress.flush())
            assertTrue(store.hasPending(originKey, "user-stale-replay"))

            offlineFlag.set(false)
            val synced = ReaderProgressReplayer.replayAccountQueue(store, session, "user-stale-replay", "dev-1")
            assertFalse("Both stale and accepted entries must be dequeued", store.hasPending(originKey, "user-stale-replay"))
            assertEquals(listOf(okBook.id), synced.map { it.bookId })
            assertNull(store.loadLocalSnapshot(originKey, "user-stale-replay", staleMixedBook.id))
            val okSnap = checkNotNull(store.loadLocalSnapshot(originKey, "user-stale-replay", okBook.id))
            assertEquals(11, okSnap.page)
            assertEquals(okServerUpdatedAt, okSnap.serverBaselineUpdatedAt)
        } finally {
            replayServer.close()
        }
    }

    @Test
    fun replayAccountQueueAcceptedWriteAdvancesPersistedBaselineAndMonotonicClock() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val offlineFlag = AtomicBoolean(true)
        val serverUpdatedAt = "2026-12-27T08:45:00.500Z"
        val serverInstant = checkNotNull(ProgressInstant.parseRfc3339(serverUpdatedAt))
        val recordedPatches = CopyOnWriteArrayList<RecordedPatch>()
        val replayServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-ok-replay","roles":["USER"]}""")
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
                    if (offlineFlag.get()) {
                        return@LocalTestHttpServer LocalTestHttpServer.Response(503, "Service Unavailable")
                            .body("""{"error":"OFFLINE"}""")
                    }
                    val bookId = req.path.removePrefix("/api/v1/books/").removeSuffix("/read-progress")
                    val payload = JSONObject(String(req.body, Charsets.UTF_8))
                    recordedPatches += RecordedPatch(
                        bookId = bookId,
                        userId = req.header("X-FK115-User-Id"),
                        orderHeader = req.header(ReaderApi.PROGRESS_ORDER_HEADER),
                        clientUpdatedAt = req.header(ReaderApi.PROGRESS_CLIENT_UPDATED_AT_HEADER),
                        baselineUpdatedAt = req.header(ReaderApi.PROGRESS_BASELINE_UPDATED_AT_HEADER),
                        page = payload.getInt("page"),
                        completed = payload.getBoolean("completed"),
                    )
                    LocalTestHttpServer.Response(204, "No Content")
                        .setHeader(ReaderApi.PROGRESS_UPDATED_AT_HEADER, serverUpdatedAt)
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val replayOrigin = ServerOrigin.parse(replayServer.url())
            setSession(replayOrigin, "ok-replay-${UUID.randomUUID()}")
            val session = ReaderPreferences.Session(replayOrigin, false)
            val originKey = progressOriginKey(replayOrigin, false)
            val store = SharedPreferencesProgressQueueStore.forContext(app)
            val api = ReaderApi(session).apply { identify() }
            // Device clock lags behind server clock (08:00Z < 08:45:00.500Z).
            val slowClockMs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:00:00.000Z")).epochMillis
            val offlineProgress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { slowClockMs })
            val book = ReaderBook("book-ok-replay", "series-ok", "OK Replay", "1", 1)

            offlineProgress.viewed(book, page = 14, total = 40)
            awaitJob(offlineProgress.flush())
            assertTrue(store.hasPending(originKey, "user-ok-replay"))
            assertNull(store.loadLocalSnapshot(originKey, "user-ok-replay", book.id)?.serverBaselineUpdatedAt)
            assertTrue(checkNotNull(store.lastClockInstant(originKey, "user-ok-replay")) < serverInstant)

            offlineFlag.set(false)
            val synced = ReaderProgressReplayer.replayAccountQueue(store, session, "user-ok-replay", "dev-1")
            assertEquals(listOf(book.id), synced.map { it.bookId })
            assertFalse(store.hasPending(originKey, "user-ok-replay"))

            val updatedSnap = checkNotNull(store.loadLocalSnapshot(originKey, "user-ok-replay", book.id))
            assertEquals(14, updatedSnap.page)
            assertEquals(
                "Accepted replay must persist serverBaselineUpdatedAt on LocalProgressSnapshot",
                serverUpdatedAt,
                updatedSnap.serverBaselineUpdatedAt,
            )
            val persistedClock = checkNotNull(store.lastClockInstant(originKey, "user-ok-replay"))
            assertTrue(
                "Accepted replay must advance persisted monotonic clock via noteClockInstant",
                persistedClock >= serverInstant,
            )

            // Subsequent foreground write on a new ReaderProgress instance inherits both baseline and clock.
            val nextProgress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { slowClockMs })
            nextProgress.viewed(book, page = 15, total = 40)
            awaitJob(nextProgress.flush())
            assertEquals(2, recordedPatches.size)
            assertEquals(serverUpdatedAt, recordedPatches[1].baselineUpdatedAt)
            val nextClientTs = checkNotNull(ProgressInstant.parseRfc3339(recordedPatches[1].clientUpdatedAt))
            assertTrue("Follow-up write after replay must advance strictly past server timestamp", nextClientTs > serverInstant)
        } finally {
            replayServer.close()
        }
    }

    @Test
    fun flushStaleAckDoesNotPolluteSavedOrLeaveUnconfirmedFastClockDraftWhileAcceptedPersists() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val staleNext = AtomicBoolean(false)
        val serverUpdatedHeader = AtomicReference<String?>(null)
        val flushServer = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-flush-ack","roles":["USER"]}""")
                req.method == "PATCH" && req.path.endsWith("/read-progress") -> {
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
            val flushOrigin = ServerOrigin.parse(flushServer.url())
            setSession(flushOrigin, "flush-ack-${UUID.randomUUID()}")
            val session = ReaderPreferences.Session(flushOrigin, false)
            val store = SharedPreferencesProgressQueueStore.forContext(app)
            val api = ReaderApi(session).apply { identify() }
            var wallMs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T09:00:00.000Z")).epochMillis
            val remoteTs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T08:15:00.000Z"))
            val progress = ReaderProgress(api, incognito = false, queueStore = store, nowMillis = { wallMs })

            // Case 1: Fresh book with fast local clock rejected as stale -> saved stays clean, unconfirmed draft removed.
            val freshStaleBook = ReaderBook("book-flush-stale", "series-flush", "Fresh Stale", "1", 1)
            staleNext.set(true)
            progress.viewed(freshStaleBook, page = 6, total = 30)
            awaitJob(progress.flush())
            assertFalse("Stale flush must dequeue pending write", progress.hasPending)
            assertTrue(
                "Stale flush must NOT write rejected position into saved/changed",
                progress.changed.none { it.book.id == freshStaleBook.id },
            )
            assertNull(
                "Stale flush must remove unconfirmed fast-clock LocalProgressSnapshot draft",
                progress.localSnapshot(freshStaleBook.id),
            )
            assertEquals(
                24,
                progress.resolveLocalOpenPage(freshStaleBook.id, requestedPage = 0, fallbackResumePage = 24, totalPages = 30),
            )
            assertNotNull(
                "Removing rejected fast-clock draft must allow remote conflict banner to trigger",
                evaluateRemoteProgressConflict(
                    bookId = freshStaleBook.id,
                    currentPage = 6,
                    totalPages = 30,
                    localUpdatedAt = progress.localSnapshot(freshStaleBook.id)?.updatedAt,
                    remote = RemoteReadProgress(24, completed = false, updatedAt = remoteTs, rawUpdatedAt = "2026-12-27T08:15:00.000Z"),
                ),
            )

            // Case 2: Previously confirmed book followed by stale fast-clock turn -> reverts to prior confirmed snapshot.
            val rollbackBook = ReaderBook("book-flush-rollback", "series-flush", "Rollback", "2", 1)
            val t1 = "2026-12-27T08:01:00.100Z"
            staleNext.set(false)
            serverUpdatedHeader.set(t1)
            progress.viewed(rollbackBook, page = 4, total = 30)
            awaitJob(progress.flush())
            assertEquals(4, progress.changed.single { it.book.id == rollbackBook.id }.page)
            assertEquals(t1, progress.localSnapshot(rollbackBook.id)?.serverBaselineUpdatedAt)

            wallMs = checkNotNull(ProgressInstant.parseRfc3339("2026-12-27T09:10:00.000Z")).epochMillis
            staleNext.set(true)
            progress.viewed(rollbackBook, page = 8, total = 30)
            awaitJob(progress.flush())
            assertFalse(progress.hasPending)
            assertEquals(
                "Stale follow-up flush must NOT overwrite previously confirmed saved page",
                4,
                progress.changed.single { it.book.id == rollbackBook.id }.page,
            )
            val revertedSnap = checkNotNull(progress.localSnapshot(rollbackBook.id))
            assertEquals("Stale draft page 8 must be rolled back to confirmed page 4", 4, revertedSnap.page)
            assertEquals(t1, revertedSnap.serverBaselineUpdatedAt)
            assertNotNull(
                "Rolled-back confirmed server timestamp must not suppress conflict banner for newer remote",
                evaluateRemoteProgressConflict(
                    bookId = rollbackBook.id,
                    currentPage = 4,
                    totalPages = 30,
                    localUpdatedAt = revertedSnap.updatedAt,
                    remote = RemoteReadProgress(24, completed = false, updatedAt = remoteTs, rawUpdatedAt = "2026-12-27T08:15:00.000Z"),
                ),
            )

            // Case 3: Accepted flush persists saved entry, baseline, and local snapshot normally.
            val okBook = ReaderBook("book-flush-ok", "series-flush", "Accepted", "3", 1)
            val t2 = "2026-12-27T08:50:00.100Z"
            staleNext.set(false)
            serverUpdatedHeader.set(t2)
            progress.viewed(okBook, page = 12, total = 30)
            awaitJob(progress.flush())
            assertFalse(progress.hasPending)
            assertEquals(12, progress.changed.single { it.book.id == okBook.id }.page)
            val okSnap = checkNotNull(progress.localSnapshot(okBook.id))
            assertEquals(12, okSnap.page)
            assertEquals(t2, okSnap.serverBaselineUpdatedAt)

            // Case 4: Unconfirmed offline draft seeded at open and later rejected on replayPersisted()
            // must also clear seeded saved[bookId] and work identically with MemoryProgressQueueStore.
            val memStore = MemoryProgressQueueStore()
            val seededBook = ReaderBook("book-seeded-stale", "series-flush", "Seeded Stale", "4", 1)
            val memProgress = ReaderProgress(api, incognito = false, queueStore = memStore, nowMillis = { wallMs })
            staleNext.set(true)
            memProgress.viewed(seededBook, page = 7, total = 30)
            val seededSnap = checkNotNull(memProgress.localSnapshot(seededBook.id))
            val reopenedProgress = ReaderProgress(api, incognito = false, queueStore = memStore, nowMillis = { wallMs })
            reopenedProgress.seedOpenedPosition(seededBook, page = 7, total = 30, pageFinished = true, snapshot = seededSnap)
            awaitJob(reopenedProgress.replayPersisted(force = true))
            assertFalse(reopenedProgress.hasPending)
            assertTrue(
                "Stale replayPersisted must clear unconfirmed seeded saved entry",
                reopenedProgress.changed.none { it.book.id == seededBook.id },
            )
            assertNull(
                "MemoryProgressQueueStore must clear unconfirmed draft on stale ack",
                reopenedProgress.localSnapshot(seededBook.id),
            )
        } finally {
            flushServer.close()
        }
    }

    private fun waitUntilMain(predicate: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(8)
        val looper = shadowOf(Looper.getMainLooper())
        while (!predicate() && System.nanoTime() < deadline) {
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            Thread.sleep(10)
        }
        assertTrue("Condition did not become true within timeout", predicate())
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
