package io.github.xjogger.fakekomga115.reader.data

import android.content.Context
import android.content.SharedPreferences
import io.github.xjogger.fakekomga115.reader.model.ReaderWrites
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.withLock
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.security.SecureRandom

internal data class ProgressUpdate(val book: ReaderBook, val page: Int, val total: Int, val completed: Boolean) {
    fun toJson(): JSONObject = JSONObject()
        .put("bookId", book.id)
        .put("seriesId", book.seriesId)
        .put("page", page)
        .put("total", total)
        .put("completed", completed)

    companion object {
        fun fromJson(obj: JSONObject): ProgressUpdate? {
            val bookId = obj.optString("bookId").trim()
            val seriesId = obj.optString("seriesId").trim()
            val page = obj.optInt("page", 0)
            val total = obj.optInt("total", 0)
            if (bookId.isEmpty() || seriesId.isEmpty() || page < 1 || total < 1) return null
            val completed = obj.optBoolean("completed", page >= total)
            return ProgressUpdate(
                book = ReaderBook(bookId, seriesId, "", "", page),
                page = page,
                total = total,
                completed = completed,
            )
        }
    }
}

data class PersistedProgressEntry(
    val bookId: String,
    val seriesId: String,
    val page: Int,
    val total: Int,
    val completed: Boolean,
    val writerId: String,
    val sequence: Long,
    val updatedAt: Long,
) {
    val orderHeader: String get() = "$writerId:$sequence"

    fun toReturnJson(): JSONObject = JSONObject()
        .put("bookId", bookId)
        .put("seriesId", seriesId)
        .put("page", page)
        .put("total", total)
        .put("completed", completed)
}

internal interface ProgressQueueStore {
    fun allocateOrder(originKey: String, userId: String): Pair<String, Long>
    fun upsert(originKey: String, userId: String, entry: PersistedProgressEntry)
    fun removeIfMatching(originKey: String, userId: String, bookId: String, writerId: String, sequence: Long)
    fun load(originKey: String, userId: String): List<PersistedProgressEntry>
    fun hasPending(originKey: String, userId: String): Boolean
}

internal fun progressOriginKey(origin: ServerOrigin, local: Boolean): String =
    if (local) "local" else origin.url

internal class MemoryProgressQueueStore : ProgressQueueStore {
    private data class Bucket(
        val writerId: String = generateWriterId(),
        var nextSequence: Long = 1L,
        val entries: LinkedHashMap<String, PersistedProgressEntry> = linkedMapOf(),
    )

    private val lock = Any()
    private val buckets = mutableMapOf<Pair<String, String>, Bucket>()

    override fun allocateOrder(originKey: String, userId: String): Pair<String, Long> = synchronized(lock) {
        val bucket = buckets.getOrPut(originKey to userId) { Bucket() }
        val seq = bucket.nextSequence
        bucket.nextSequence = seq + 1L
        bucket.writerId to seq
    }

    override fun upsert(originKey: String, userId: String, entry: PersistedProgressEntry) {
        synchronized(lock) {
            val bucket = buckets.getOrPut(originKey to userId) { Bucket(writerId = entry.writerId) }
            bucket.entries.remove(entry.bookId)
            bucket.entries[entry.bookId] = entry
            while (bucket.entries.size > MAX_PERSISTED_ENTRIES) {
                val oldest = bucket.entries.keys.firstOrNull() ?: break
                bucket.entries.remove(oldest)
            }
        }
    }

    override fun removeIfMatching(originKey: String, userId: String, bookId: String, writerId: String, sequence: Long) {
        synchronized(lock) {
            val bucket = buckets[originKey to userId] ?: return
            val existing = bucket.entries[bookId] ?: return
            if (existing.writerId == writerId && existing.sequence == sequence) {
                bucket.entries.remove(bookId)
            }
        }
    }

    override fun load(originKey: String, userId: String): List<PersistedProgressEntry> = synchronized(lock) {
        buckets[originKey to userId]?.entries?.values
            ?.sortedWith(compareBy<PersistedProgressEntry> { it.sequence }.thenBy { it.updatedAt })
            .orEmpty()
    }

    override fun hasPending(originKey: String, userId: String): Boolean = synchronized(lock) {
        buckets[originKey to userId]?.entries?.isNotEmpty() == true
    }
}

// Persist offline reading progress strictly bucketed by (originKey, userId) with monotonic
// (writerId, sequence) headers so account/server switches never cross-write or roll back state.
// INVARIANT(§3.7, §6.5)
internal class SharedPreferencesProgressQueueStore(private val prefs: SharedPreferences) : ProgressQueueStore {
    private data class BucketState(
        val writerId: String,
        var nextSequence: Long,
        val entries: LinkedHashMap<String, PersistedProgressEntry>,
    )

    private val lock = Any()

    override fun allocateOrder(originKey: String, userId: String): Pair<String, Long> = synchronized(lock) {
        val state = readBucketLocked(originKey, userId)
        val seq = state.nextSequence.coerceAtLeast(1L)
        state.nextSequence = seq + 1L
        writeBucketLocked(originKey, userId, state)
        state.writerId to seq
    }

    override fun upsert(originKey: String, userId: String, entry: PersistedProgressEntry) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            if (entry.sequence >= state.nextSequence) {
                state.nextSequence = entry.sequence + 1L
            }
            state.entries.remove(entry.bookId)
            state.entries[entry.bookId] = entry
            while (state.entries.size > MAX_PERSISTED_ENTRIES) {
                val oldest = state.entries.keys.firstOrNull() ?: break
                state.entries.remove(oldest)
            }
            writeBucketLocked(originKey, userId, state)
        }
    }

    override fun removeIfMatching(originKey: String, userId: String, bookId: String, writerId: String, sequence: Long) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            val existing = state.entries[bookId] ?: return
            if (existing.writerId == writerId && existing.sequence == sequence) {
                state.entries.remove(bookId)
                writeBucketLocked(originKey, userId, state)
            }
        }
    }

    override fun load(originKey: String, userId: String): List<PersistedProgressEntry> = synchronized(lock) {
        readBucketLocked(originKey, userId).entries.values
            .sortedWith(compareBy<PersistedProgressEntry> { it.sequence }.thenBy { it.updatedAt })
    }

    override fun hasPending(originKey: String, userId: String): Boolean = synchronized(lock) {
        val raw = prefs.getString(bucketKey(originKey, userId), null) ?: return false
        readBucketLocked(originKey, userId, raw).entries.isNotEmpty()
    }

    private fun readBucketLocked(
        originKey: String,
        userId: String,
        rawOverride: String? = prefs.getString(bucketKey(originKey, userId), null),
    ): BucketState {
        val raw = rawOverride ?: return BucketState(generateWriterId(), 1L, linkedMapOf())
        val parsed = runCatching { JSONObject(raw) }.getOrNull()
            ?: return BucketState(generateWriterId(), 1L, linkedMapOf())
        if (parsed.optString("origin") != originKey || parsed.optString("userId") != userId) {
            return BucketState(generateWriterId(), 1L, linkedMapOf())
        }
        val storedWriter = parsed.optString("writerId").trim().lowercase()
        val writerId = if (isValidWriterId(storedWriter)) storedWriter else generateWriterId()
        val nextSequence = parsed.optLong("nextSequence", 1L).coerceAtLeast(1L)
        val entries = linkedMapOf<String, PersistedProgressEntry>()
        val array = parsed.optJSONArray("entries")
        if (array != null) {
            for (index in 0 until array.length()) {
                val item = array.optJSONObject(index) ?: continue
                val bookId = item.optString("bookId").trim()
                val seriesId = item.optString("seriesId").trim()
                val page = item.optInt("page", 0)
                val total = item.optInt("total", 0)
                val entryWriter = item.optString("writerId").trim().lowercase()
                val seq = item.optLong("sequence", 0L)
                if (bookId.isEmpty() || page < 1 || total < 1 || !isValidWriterId(entryWriter) || seq < 1L) continue
                entries[bookId] = PersistedProgressEntry(
                    bookId = bookId,
                    seriesId = seriesId,
                    page = page,
                    total = total,
                    completed = item.optBoolean("completed", page >= total),
                    writerId = entryWriter,
                    sequence = seq,
                    updatedAt = item.optLong("updatedAt", 0L),
                )
            }
        }
        return BucketState(writerId, nextSequence, entries)
    }

    private fun writeBucketLocked(originKey: String, userId: String, state: BucketState) {
        val entriesArray = JSONArray()
        for (entry in state.entries.values) {
            entriesArray.put(
                JSONObject()
                    .put("bookId", entry.bookId)
                    .put("seriesId", entry.seriesId)
                    .put("page", entry.page)
                    .put("total", entry.total)
                    .put("completed", entry.completed)
                    .put("writerId", entry.writerId)
                    .put("sequence", entry.sequence)
                    .put("updatedAt", entry.updatedAt),
            )
        }
        val root = JSONObject()
            .put("origin", originKey)
            .put("userId", userId)
            .put("writerId", state.writerId)
            .put("nextSequence", state.nextSequence)
            .put("entries", entriesArray)
        prefs.edit().putString(bucketKey(originKey, userId), root.toString()).apply()
    }

    companion object {
        private const val PREFS_NAME = "reader_progress_queue"

        fun forContext(context: Context): SharedPreferencesProgressQueueStore {
            val app = context.applicationContext ?: context
            return SharedPreferencesProgressQueueStore(app.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE))
        }

        private fun bucketKey(originKey: String, userId: String): String {
            val digest = MessageDigest.getInstance("SHA-256")
                .digest("$originKey\n$userId".toByteArray(StandardCharsets.UTF_8))
            return "bucket_" + digest.toLowerHex()
        }
    }
}

internal class ReaderProgress(
    private val api: ReaderApi,
    private val incognito: Boolean,
    private val queueStore: ProgressQueueStore = MemoryProgressQueueStore(),
    private val nowMillis: () -> Long = System::currentTimeMillis,
) {
    constructor(context: Context, api: ReaderApi, incognito: Boolean) :
        this(api, incognito, SharedPreferencesProgressQueueStore.forContext(context))

    private data class QueuedProgress(
        val update: ProgressUpdate,
        val writerId: String,
        val sequence: Long,
        val userId: String,
    ) {
        val orderHeader: String get() = "$writerId:$sequence"
    }

    private val originKey = progressOriginKey(api.origin, api.session.local)
    private val pending = linkedMapOf<String, QueuedProgress>()
    private val saved = linkedMapOf<String, ProgressUpdate>()
    private var debounce: Job? = null
    private var writing: Job? = null
    private var replayedUserId: String? = null

    val changed: Collection<ProgressUpdate> get() = saved.values
    val hasPending: Boolean
        get() {
            if (pending.isNotEmpty()) return true
            if (incognito) return false
            val uid = api.userId?.takeIf { it.isNotBlank() } ?: return false
            return queueStore.hasPending(originKey, uid)
        }

    fun restoreSaved(entries: Collection<ProgressUpdate>) {
        if (incognito) return
        for (entry in entries) {
            if (!saved.containsKey(entry.book.id)) {
                saved[entry.book.id] = entry
            }
        }
    }

    fun viewed(book: ReaderBook, page: Int, total: Int, pageFinished: Boolean = true) {
        val position = ProgressUpdate(book, page, total, completed = page >= total && pageFinished)
        val existingPending = pending[book.id]
        if (incognito || existingPending?.update == position || (existingPending == null && saved[book.id] == position)) {
            return
        }
        val uid = api.userId?.takeIf { it.isNotBlank() } ?: return
        val (writerId, sequence) = queueStore.allocateOrder(originKey, uid)
        val queued = QueuedProgress(position, writerId, sequence, uid)
        pending[book.id] = queued
        queueStore.upsert(
            originKey,
            uid,
            PersistedProgressEntry(
                bookId = book.id,
                seriesId = book.seriesId,
                page = position.page,
                total = position.total,
                completed = position.completed,
                writerId = writerId,
                sequence = sequence,
                updatedAt = nowMillis(),
            ),
        )
        debounce?.cancel()
        debounce = ReaderWrites.scope.launch {
            delay(450)
            debounce = null
            flush()
        }
    }

    fun replayPersisted(force: Boolean = false): Job? {
        if (incognito || !api.session.current()) return null
        val uid = api.userId?.takeIf { it.isNotBlank() } ?: return null
        if (!force && replayedUserId == uid && pending.isEmpty() && !queueStore.hasPending(originKey, uid)) {
            return null
        }
        replayedUserId = uid
        val persisted = queueStore.load(originKey, uid)
        for (entry in persisted) {
            val current = pending[entry.bookId]
            if (current != null) continue
            val book = ReaderBook(entry.bookId, entry.seriesId, "", "", entry.page)
            val update = ProgressUpdate(book, entry.page, entry.total, entry.completed)
            pending[entry.bookId] = QueuedProgress(update, entry.writerId, entry.sequence, uid)
        }
        if (pending.isEmpty()) return null
        return flush()
    }

    fun flush(): Job? {
        debounce?.cancel()
        debounce = null
        writing?.takeIf { it.isActive }?.let { return it }
        if (pending.isEmpty()) return null
        // Keep the queue on Main. IO is asynchronous, so a newer page can replace a pending
        // value while the previous write is in flight.
        return ReaderWrites.scope.launch {
            while (pending.isNotEmpty()) {
                val queued = pending.values.first()
                val currentUid = api.userId
                if (!api.session.current() || currentUid.isNullOrBlank() || currentUid != queued.userId) {
                    return@launch
                }
                val position = queued.update
                try {
                    ReaderWrites.progress.withLock {
                        api.progress(
                            position.book.id,
                            position.page,
                            position.total,
                            position.completed,
                            progressOrder = queued.orderHeader,
                        )
                    }
                } catch (error: ReaderHttpError) {
                    if (error.status == 400 || error.status == 404) {
                        queueStore.removeIfMatching(originKey, queued.userId, position.book.id, queued.writerId, queued.sequence)
                        if (pending[position.book.id] == queued) pending.remove(position.book.id)
                        continue
                    }
                    // Keep persisted entry scoped to queued.userId for later replay.
                    return@launch
                } catch (_: IOException) {
                    // A subsequent turn, pause, replay, or explicit exit can retry the latest position.
                    return@launch
                }
                queueStore.removeIfMatching(originKey, queued.userId, position.book.id, queued.writerId, queued.sequence)
                saved[position.book.id] = position
                if (pending[position.book.id] == queued) pending.remove(position.book.id)
            }
        }.also { writing = it }
    }
}

object ReaderProgressReplayer {
    fun interface SyncCallback {
        fun onSynced(userId: String, entries: List<PersistedProgressEntry>)
    }

    private data class ReplayKey(val originKey: String, val userId: String)

    private class InFlightReplay(
        var session: ReaderPreferences.Session,
        var deviceId: String?,
        var callback: SyncCallback?,
        var rerunRequested: Boolean = false,
    )

    private val replayLock = Any()
    private val inFlightReplays = mutableMapOf<ReplayKey, InFlightReplay>()

    @JvmStatic
    fun hasPending(context: Context, origin: ServerOrigin?, local: Boolean, userId: String?): Boolean {
        if (origin == null || userId.isNullOrBlank()) return false
        val store = SharedPreferencesProgressQueueStore.forContext(context)
        return store.hasPending(progressOriginKey(origin, local), userId)
    }

    @JvmStatic
    fun replayIfPending(
        context: Context,
        session: ReaderPreferences.Session,
        userId: String?,
        deviceId: String?,
        callback: SyncCallback?,
    ) {
        val origin = session.origin ?: return
        if (userId.isNullOrBlank() || !session.current()) return
        val store = SharedPreferencesProgressQueueStore.forContext(context)
        replayIfPending(store, session, userId, deviceId, callback)
    }

    // Coalesce in-flight offline progress replays per (originKey, userId) on ReaderWrites.scope.
    // INVARIANT(§3.7, §6.5)
    internal fun replayIfPending(
        store: ProgressQueueStore,
        session: ReaderPreferences.Session,
        userId: String,
        deviceId: String?,
        callback: SyncCallback?,
        apiFactory: (ReaderPreferences.Session, String?) -> ReaderApi = { s, d -> ReaderApi(s, d) },
    ): Job? {
        val origin = session.origin ?: return null
        if (userId.isBlank() || !session.current()) return null
        val originKey = progressOriginKey(origin, session.local)
        if (!store.hasPending(originKey, userId)) return null
        val key = ReplayKey(originKey, userId)
        val state = synchronized(replayLock) {
            val existing = inFlightReplays[key]
            if (existing != null) {
                existing.session = session
                existing.deviceId = deviceId
                if (callback != null) existing.callback = callback
                existing.rerunRequested = true
                return null
            }
            InFlightReplay(session, deviceId, callback).also { inFlightReplays[key] = it }
        }
        return ReaderWrites.scope.launch {
            val allSynced = mutableListOf<PersistedProgressEntry>()
            var activeSession = state.session
            var activeDeviceId = state.deviceId
            var activeCallback = state.callback
            try {
                while (true) {
                    val synced = replayAccountQueue(store, activeSession, userId, activeDeviceId, apiFactory)
                    if (synced.isNotEmpty()) {
                        allSynced += synced
                    }
                    val continueLoop = synchronized(replayLock) {
                        activeSession = state.session
                        activeDeviceId = state.deviceId
                        activeCallback = state.callback
                        if (state.rerunRequested && activeSession.current() && store.hasPending(originKey, userId)) {
                            state.rerunRequested = false
                            true
                        } else {
                            inFlightReplays.remove(key)
                            false
                        }
                    }
                    if (!continueLoop) break
                }
            } catch (t: Throwable) {
                synchronized(replayLock) {
                    if (inFlightReplays[key] === state) inFlightReplays.remove(key)
                }
                throw t
            }
            if (allSynced.isNotEmpty() && activeSession.current()) {
                activeCallback?.onSynced(userId, allSynced)
            }
        }
    }

    internal suspend fun replayAccountQueue(
        store: ProgressQueueStore,
        session: ReaderPreferences.Session,
        userId: String,
        deviceId: String?,
        apiFactory: (ReaderPreferences.Session, String?) -> ReaderApi = { s, d -> ReaderApi(s, d) },
    ): List<PersistedProgressEntry> {
        val origin = session.origin ?: return emptyList()
        val originKey = progressOriginKey(origin, session.local)
        if (!session.current() || userId.isBlank()) return emptyList()
        val entries = store.load(originKey, userId)
        if (entries.isEmpty()) return emptyList()
        val api = apiFactory(session, deviceId)
        api.seedUserId(userId)
        val synced = mutableListOf<PersistedProgressEntry>()
        for (entry in entries) {
            if (!session.current()) break
            try {
                ReaderWrites.progress.withLock {
                    api.progress(
                        entry.bookId,
                        entry.page,
                        entry.total,
                        entry.completed,
                        progressOrder = entry.orderHeader,
                    )
                }
            } catch (error: ReaderHttpError) {
                if (error.status == 400 || error.status == 404) {
                    store.removeIfMatching(originKey, userId, entry.bookId, entry.writerId, entry.sequence)
                    continue
                }
                break
            } catch (_: IOException) {
                break
            }
            store.removeIfMatching(originKey, userId, entry.bookId, entry.writerId, entry.sequence)
            synced += entry
        }
        return synced
    }
}

private const val MAX_PERSISTED_ENTRIES = 128
private val WRITER_ID_REGEX = Regex("^[0-9a-f]{32}$")
private val SECURE_RANDOM = SecureRandom()
private val HEX_CHARS = "0123456789abcdef".toCharArray()

private fun isValidWriterId(value: String): Boolean = WRITER_ID_REGEX.matches(value)

private fun generateWriterId(): String {
    val bytes = ByteArray(16)
    SECURE_RANDOM.nextBytes(bytes)
    return bytes.toLowerHex()
}

private fun ByteArray.toLowerHex(): String {
    val out = CharArray(size * 2)
    for (i in indices) {
        val v = this[i].toInt() and 0xFF
        out[i * 2] = HEX_CHARS[v ushr 4]
        out[i * 2 + 1] = HEX_CHARS[v and 0x0F]
    }
    return String(out)
}
