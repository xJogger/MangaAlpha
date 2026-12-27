// INVARIANT(§3.7, §6.5)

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
import java.util.Calendar
import java.util.GregorianCalendar
import java.util.Locale
import java.util.TimeZone

/**
 * API 23-safe UTC timestamp with nanosecond sub-second precision for monotonic local progress
 * ordering and RFC3339Nano server comparison.
 */
internal data class ProgressInstant(
    val epochMillis: Long,
    val subMilliNanos: Int = 0,
) : Comparable<ProgressInstant> {
    init {
        require(subMilliNanos in 0..999_999) { "subMilliNanos out of range: $subMilliNanos" }
    }

    override fun compareTo(other: ProgressInstant): Int {
        val msCmp = epochMillis.compareTo(other.epochMillis)
        return if (msCmp != 0) msCmp else subMilliNanos.compareTo(other.subMilliNanos)
    }

    fun toRfc3339Utc(): String {
        val cal = GregorianCalendar(UTC_TZ, Locale.ROOT).apply {
            timeInMillis = epochMillis
        }
        val year = cal.get(Calendar.YEAR)
        val month = cal.get(Calendar.MONTH) + 1
        val day = cal.get(Calendar.DAY_OF_MONTH)
        val hour = cal.get(Calendar.HOUR_OF_DAY)
        val minute = cal.get(Calendar.MINUTE)
        val second = cal.get(Calendar.SECOND)
        val millis = cal.get(Calendar.MILLISECOND)
        val sb = StringBuilder(32)
        appendPadded(sb, year, 4)
        sb.append('-')
        appendPadded(sb, month, 2)
        sb.append('-')
        appendPadded(sb, day, 2)
        sb.append('T')
        appendPadded(sb, hour, 2)
        sb.append(':')
        appendPadded(sb, minute, 2)
        sb.append(':')
        appendPadded(sb, second, 2)
        sb.append('.')
        appendPadded(sb, millis, 3)
        if (subMilliNanos > 0) {
            val subBuf = StringBuilder(6)
            appendPadded(subBuf, subMilliNanos, 6)
            var end = subBuf.length
            while (end > 0 && subBuf[end - 1] == '0') end--
            sb.append(subBuf, 0, end)
        }
        sb.append('Z')
        return sb.toString()
    }

    companion object {
        private val UTC_TZ: TimeZone = TimeZone.getTimeZone("UTC")
        private val RFC3339_REGEX = Regex(
            """^(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?([Zz]|([+-])(\d{2}):(\d{2}))$""",
        )

        fun parseRfc3339(raw: String?): ProgressInstant? {
            val trimmed = raw?.trim().orEmpty()
            if (trimmed.isEmpty()) return null
            val match = RFC3339_REGEX.matchEntire(trimmed) ?: return null
            val year = match.groupValues[1].toIntOrNull() ?: return null
            val month = match.groupValues[2].toIntOrNull() ?: return null
            val day = match.groupValues[3].toIntOrNull() ?: return null
            val hour = match.groupValues[4].toIntOrNull() ?: return null
            val minute = match.groupValues[5].toIntOrNull() ?: return null
            val second = match.groupValues[6].toIntOrNull() ?: return null
            val fracRaw = match.groupValues[7]
            val tzRaw = match.groupValues[8]

            if (month !in 1..12 || day !in 1..31 || hour !in 0..23 || minute !in 0..59 || second !in 0..59) {
                return null
            }
            var offsetMillis = 0L
            if (!tzRaw.equals("Z", ignoreCase = true)) {
                val sign = if (match.groupValues[9] == "-") -1L else 1L
                val tzHour = match.groupValues[10].toIntOrNull() ?: return null
                val tzMin = match.groupValues[11].toIntOrNull() ?: return null
                if (tzHour !in 0..23 || tzMin !in 0..59) return null
                offsetMillis = sign * ((tzHour * 60L + tzMin) * 60_000L)
            }
            val nanos = if (fracRaw.isEmpty()) {
                0
            } else {
                val padded = fracRaw.padEnd(9, '0').substring(0, 9)
                padded.toIntOrNull() ?: return null
            }
            val millisPart = nanos / 1_000_000
            val subMilliNanos = nanos % 1_000_000
            val cal = GregorianCalendar(UTC_TZ, Locale.ROOT).apply {
                isLenient = false
                clear()
                set(year, month - 1, day, hour, minute, second)
                set(Calendar.MILLISECOND, millisPart)
            }
            val utcMillis = try {
                cal.timeInMillis - offsetMillis
            } catch (_: IllegalArgumentException) {
                return null
            }
            if (utcMillis <= 0L) return null
            return ProgressInstant(utcMillis, subMilliNanos)
        }

        private fun appendPadded(sb: StringBuilder, value: Int, digits: Int) {
            val text = value.coerceAtLeast(0).toString()
            for (i in text.length until digits) sb.append('0')
            sb.append(text)
        }
    }
}

/**
 * Strictly monotonic sub-second clock resilient to same-millisecond bursts and OS wall-clock rollbacks.
 */
internal class MonotonicSubsecondClock(
    private val wallClockMillis: () -> Long = System::currentTimeMillis,
) {
    private val lock = Any()
    private var lastEpochMillis = 0L
    private var lastSubMilliNanos = 0

    fun next(): ProgressInstant = synchronized(lock) {
        val wall = wallClockMillis().coerceAtLeast(1L)
        if (wall > lastEpochMillis) {
            lastEpochMillis = wall
            lastSubMilliNanos = 0
        } else {
            lastEpochMillis += 1L
            lastSubMilliNanos = 0
        }
        ProgressInstant(lastEpochMillis, lastSubMilliNanos)
    }

    fun alignAtLeast(instant: ProgressInstant): ProgressInstant = synchronized(lock) {
        val current = ProgressInstant(lastEpochMillis, lastSubMilliNanos)
        if (instant > current) {
            lastEpochMillis = instant.epochMillis
            lastSubMilliNanos = instant.subMilliNanos
            instant
        } else {
            current
        }
    }

    fun current(): ProgressInstant? = synchronized(lock) {
        if (lastEpochMillis > 0L) ProgressInstant(lastEpochMillis, lastSubMilliNanos) else null
    }
}

internal data class RemoteReadProgress(
    val page: Int,
    val completed: Boolean,
    val updatedAt: ProgressInstant?,
    val rawUpdatedAt: String? = null,
)

internal fun parseRemoteReadProgress(obj: JSONObject?): RemoteReadProgress? {
    if (obj == null) return null
    val completed = obj.optBoolean("completed", false)
    val rawPage = obj.optInt("page", 0)
    if (rawPage < 1 && !completed) return null
    val rawTimestamp = obj.optString("lastModified").trim()
        .ifEmpty { obj.optString("readDate").trim() }
    val parsed = ProgressInstant.parseRfc3339(rawTimestamp)
    return RemoteReadProgress(
        page = rawPage.coerceAtLeast(1),
        completed = completed,
        updatedAt = parsed,
        rawUpdatedAt = rawTimestamp.takeIf { it.isNotEmpty() && parsed != null },
    )
}

internal data class LocalProgressSnapshot(
    val bookId: String,
    val seriesId: String,
    val page: Int,
    val total: Int,
    val completed: Boolean,
    val updatedAt: ProgressInstant,
    val serverBaselineUpdatedAt: String? = null,
    val confirmed: Boolean = false,
) {
    val resumePage: Int get() = if (completed) 1 else page.coerceAtLeast(1)
}

internal sealed class RemoteProgressConflictState {
    data object Idle : RemoteProgressConflictState()

    data class ConflictBanner(
        val bookId: String,
        val remotePage: Int,
        val remoteCompleted: Boolean,
        val remoteUpdatedAt: ProgressInstant,
        val rawUpdatedAt: String?,
    ) : RemoteProgressConflictState()

    data object Resolved : RemoteProgressConflictState()
}

internal fun evaluateRemoteProgressConflict(
    bookId: String,
    currentPage: Int,
    totalPages: Int,
    localUpdatedAt: ProgressInstant?,
    remote: RemoteReadProgress?,
): RemoteProgressConflictState.ConflictBanner? {
    if (remote == null || totalPages <= 0) return null
    val remoteUpdatedAt = remote.updatedAt ?: return null
    val targetPage = remote.page.coerceIn(1, totalPages)
    if (targetPage == currentPage) return null
    if (localUpdatedAt != null && remoteUpdatedAt <= localUpdatedAt) return null
    return RemoteProgressConflictState.ConflictBanner(
        bookId = bookId,
        remotePage = targetPage,
        remoteCompleted = remote.completed,
        remoteUpdatedAt = remoteUpdatedAt,
        rawUpdatedAt = remote.rawUpdatedAt,
    )
}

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
    val clientUpdatedAt: String = ProgressInstant(updatedAt.coerceAtLeast(1L)).toRfc3339Utc(),
    val baselineUpdatedAt: String? = null,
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
    fun removeBookPending(originKey: String, userId: String, bookId: String)
    fun load(originKey: String, userId: String): List<PersistedProgressEntry>
    fun hasPending(originKey: String, userId: String): Boolean
    fun saveLocalSnapshot(originKey: String, userId: String, snapshot: LocalProgressSnapshot)
    fun confirmLocalSnapshot(
        originKey: String,
        userId: String,
        snapshot: LocalProgressSnapshot,
        writeUpdatedAt: ProgressInstant,
        fallbackBaselineUpdatedAt: String? = null,
    )
    fun discardUnconfirmedLocalSnapshot(
        originKey: String,
        userId: String,
        bookId: String,
        maxUpdatedAt: ProgressInstant,
    ): LocalProgressSnapshot?
    fun loadLocalSnapshot(originKey: String, userId: String, bookId: String): LocalProgressSnapshot?
    fun lastClockInstant(originKey: String, userId: String): ProgressInstant?
    fun noteClockInstant(originKey: String, userId: String, instant: ProgressInstant)
}

internal fun progressOriginKey(origin: ServerOrigin, local: Boolean): String =
    if (local) "local" else origin.url

internal data class ProgressWriteAckOutcome(
    val accepted: Boolean,
    val serverBaselineUpdatedAt: String? = null,
    val serverInstant: ProgressInstant? = null,
    val restoredConfirmedSnapshot: LocalProgressSnapshot? = null,
)

// Shared §3.7 write-acknowledgement state transition for foreground flush() and offline replayAccountQueue().
internal fun applyWriteAck(
    store: ProgressQueueStore,
    originKey: String,
    userId: String,
    bookId: String,
    seriesId: String,
    page: Int,
    total: Int,
    completed: Boolean,
    writerId: String,
    sequence: Long,
    writeUpdatedAt: ProgressInstant,
    writeBaselineUpdatedAt: String?,
    ack: ProgressWriteAck,
): ProgressWriteAckOutcome {
    // Always dequeue the exact matched entry, including on stale rejection so CAS-rejected writes never loop.
    store.removeIfMatching(originKey, userId, bookId, writerId, sequence)
    if (ack.stale) {
        val restored = store.discardUnconfirmedLocalSnapshot(
            originKey = originKey,
            userId = userId,
            bookId = bookId,
            maxUpdatedAt = writeUpdatedAt,
        )
        return ProgressWriteAckOutcome(
            accepted = false,
            restoredConfirmedSnapshot = restored,
        )
    }
    val normalizedServerUpdatedAt = ack.serverUpdatedAt?.trim()?.takeIf { it.isNotEmpty() }
    val parsedServerTs = ProgressInstant.parseRfc3339(normalizedServerUpdatedAt)
    if (parsedServerTs != null) {
        store.noteClockInstant(originKey, userId, parsedServerTs)
    }
    val confirmedSnap = LocalProgressSnapshot(
        bookId = bookId,
        seriesId = seriesId,
        page = page,
        total = total,
        completed = completed,
        updatedAt = parsedServerTs ?: writeUpdatedAt,
        serverBaselineUpdatedAt = normalizedServerUpdatedAt,
        confirmed = true,
    )
    store.confirmLocalSnapshot(
        originKey = originKey,
        userId = userId,
        snapshot = confirmedSnap,
        writeUpdatedAt = writeUpdatedAt,
        fallbackBaselineUpdatedAt = writeBaselineUpdatedAt,
    )
    return ProgressWriteAckOutcome(
        accepted = true,
        serverBaselineUpdatedAt = normalizedServerUpdatedAt,
        serverInstant = parsedServerTs,
        restoredConfirmedSnapshot = confirmedSnap,
    )
}

private class ProgressBucketState(
    val writerId: String = generateWriterId(),
    var nextSequence: Long = 1L,
    var lastClock: ProgressInstant? = null,
    val entries: LinkedHashMap<String, PersistedProgressEntry> = linkedMapOf(),
    val snapshots: LinkedHashMap<String, LocalProgressSnapshot> = linkedMapOf(),
    val rollbackSnapshots: LinkedHashMap<String, LocalProgressSnapshot> = linkedMapOf(),
) {
    fun noteClock(instant: ProgressInstant): Boolean {
        val existing = lastClock
        if (existing == null || instant > existing) {
            lastClock = instant
            return true
        }
        return false
    }

    fun saveSnapshot(snapshot: LocalProgressSnapshot) {
        noteClock(snapshot.updatedAt)
        val existing = snapshots[snapshot.bookId]
        if (snapshot.confirmed) {
            rollbackSnapshots.remove(snapshot.bookId)
        } else if (existing != null && existing.confirmed) {
            rollbackSnapshots.remove(snapshot.bookId)
            rollbackSnapshots[snapshot.bookId] = existing
            while (rollbackSnapshots.size > MAX_LOCAL_SNAPSHOTS) {
                val oldest = rollbackSnapshots.keys.firstOrNull() ?: break
                rollbackSnapshots.remove(oldest)
            }
        }
        snapshots.remove(snapshot.bookId)
        snapshots[snapshot.bookId] = snapshot
        while (snapshots.size > MAX_LOCAL_SNAPSHOTS) {
            val oldest = snapshots.keys.firstOrNull() ?: break
            snapshots.remove(oldest)
            rollbackSnapshots.remove(oldest)
        }
    }

    fun confirmSnapshot(
        snapshot: LocalProgressSnapshot,
        writeUpdatedAt: ProgressInstant,
        fallbackBaselineUpdatedAt: String?,
    ) {
        val existingSnap = snapshots[snapshot.bookId]
        val effectiveBaseline = snapshot.serverBaselineUpdatedAt
            ?: existingSnap?.serverBaselineUpdatedAt
            ?: fallbackBaselineUpdatedAt
        val confirmedSnap = snapshot.copy(
            serverBaselineUpdatedAt = effectiveBaseline,
            confirmed = true,
        )
        noteClock(confirmedSnap.updatedAt)
        val hasNewerPending = entries[confirmedSnap.bookId] != null
        val shouldUpdateActive = when {
            existingSnap == null -> true
            existingSnap.confirmed && existingSnap.updatedAt > confirmedSnap.updatedAt -> false
            !hasNewerPending && existingSnap.updatedAt <= writeUpdatedAt -> true
            else -> false
        }
        if (shouldUpdateActive) {
            rollbackSnapshots.remove(confirmedSnap.bookId)
            snapshots.remove(confirmedSnap.bookId)
            snapshots[confirmedSnap.bookId] = confirmedSnap
            while (snapshots.size > MAX_LOCAL_SNAPSHOTS) {
                val oldest = snapshots.keys.firstOrNull() ?: break
                snapshots.remove(oldest)
                rollbackSnapshots.remove(oldest)
            }
        } else if (existingSnap != null && !existingSnap.confirmed) {
            val existingRollback = rollbackSnapshots[confirmedSnap.bookId]
            if (existingRollback == null || confirmedSnap.updatedAt >= existingRollback.updatedAt) {
                rollbackSnapshots.remove(confirmedSnap.bookId)
                rollbackSnapshots[confirmedSnap.bookId] = confirmedSnap
                while (rollbackSnapshots.size > MAX_LOCAL_SNAPSHOTS) {
                    val oldest = rollbackSnapshots.keys.firstOrNull() ?: break
                    rollbackSnapshots.remove(oldest)
                }
            }
        }
    }

    fun discardUnconfirmedSnapshot(bookId: String, maxUpdatedAt: ProgressInstant): Pair<Boolean, LocalProgressSnapshot?> {
        val existingSnap = snapshots[bookId]
        if (entries[bookId] != null) {
            val fallback = if (existingSnap != null && existingSnap.confirmed) existingSnap else rollbackSnapshots[bookId]
            return false to fallback
        }
        if (existingSnap == null) {
            val removedRollback = rollbackSnapshots.remove(bookId) != null
            return removedRollback to null
        }
        if (existingSnap.confirmed) {
            val removedRollback = rollbackSnapshots.remove(bookId) != null
            return removedRollback to existingSnap
        }
        if (existingSnap.updatedAt > maxUpdatedAt) {
            return false to rollbackSnapshots[bookId]
        }
        val rollback = rollbackSnapshots.remove(bookId)
        if (rollback != null) {
            snapshots.remove(bookId)
            snapshots[bookId] = rollback
            return true to rollback
        }
        snapshots.remove(bookId)
        return true to null
    }
}

internal class MemoryProgressQueueStore : ProgressQueueStore {
    private val lock = Any()
    private val buckets = mutableMapOf<Pair<String, String>, ProgressBucketState>()

    override fun allocateOrder(originKey: String, userId: String): Pair<String, Long> = synchronized(lock) {
        val bucket = buckets.getOrPut(originKey to userId) { ProgressBucketState() }
        val seq = bucket.nextSequence
        bucket.nextSequence = seq + 1L
        bucket.writerId to seq
    }

    override fun upsert(originKey: String, userId: String, entry: PersistedProgressEntry) {
        synchronized(lock) {
            val bucket = buckets.getOrPut(originKey to userId) { ProgressBucketState(writerId = entry.writerId) }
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

    override fun removeBookPending(originKey: String, userId: String, bookId: String) {
        synchronized(lock) {
            buckets[originKey to userId]?.entries?.remove(bookId)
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

    override fun saveLocalSnapshot(originKey: String, userId: String, snapshot: LocalProgressSnapshot) {
        synchronized(lock) {
            val bucket = buckets.getOrPut(originKey to userId) { ProgressBucketState() }
            bucket.saveSnapshot(snapshot)
        }
    }

    override fun confirmLocalSnapshot(
        originKey: String,
        userId: String,
        snapshot: LocalProgressSnapshot,
        writeUpdatedAt: ProgressInstant,
        fallbackBaselineUpdatedAt: String?,
    ) {
        synchronized(lock) {
            val bucket = buckets.getOrPut(originKey to userId) { ProgressBucketState() }
            bucket.confirmSnapshot(snapshot, writeUpdatedAt, fallbackBaselineUpdatedAt)
        }
    }

    override fun discardUnconfirmedLocalSnapshot(
        originKey: String,
        userId: String,
        bookId: String,
        maxUpdatedAt: ProgressInstant,
    ): LocalProgressSnapshot? = synchronized(lock) {
        val bucket = buckets[originKey to userId] ?: return@synchronized null
        bucket.discardUnconfirmedSnapshot(bookId, maxUpdatedAt).second
    }

    override fun loadLocalSnapshot(originKey: String, userId: String, bookId: String): LocalProgressSnapshot? =
        synchronized(lock) {
            val bucket = buckets[originKey to userId] ?: return@synchronized null
            val snapshot = bucket.snapshots.remove(bookId) ?: return@synchronized null
            bucket.snapshots[bookId] = snapshot
            snapshot
        }

    override fun lastClockInstant(originKey: String, userId: String): ProgressInstant? = synchronized(lock) {
        buckets[originKey to userId]?.lastClock
    }

    override fun noteClockInstant(originKey: String, userId: String, instant: ProgressInstant) {
        synchronized(lock) {
            val bucket = buckets.getOrPut(originKey to userId) { ProgressBucketState() }
            bucket.noteClock(instant)
        }
    }
}

// Persist offline reading progress strictly bucketed by (originKey, userId) with monotonic
// (writerId, sequence) headers so account/server switches never cross-write or roll back state.
internal class SharedPreferencesProgressQueueStore(private val prefs: SharedPreferences) : ProgressQueueStore {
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

    override fun removeBookPending(originKey: String, userId: String, bookId: String) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            if (state.entries.remove(bookId) != null) {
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

    override fun saveLocalSnapshot(originKey: String, userId: String, snapshot: LocalProgressSnapshot) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            state.saveSnapshot(snapshot)
            writeBucketLocked(originKey, userId, state)
        }
    }

    override fun confirmLocalSnapshot(
        originKey: String,
        userId: String,
        snapshot: LocalProgressSnapshot,
        writeUpdatedAt: ProgressInstant,
        fallbackBaselineUpdatedAt: String?,
    ) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            state.confirmSnapshot(snapshot, writeUpdatedAt, fallbackBaselineUpdatedAt)
            writeBucketLocked(originKey, userId, state)
        }
    }

    override fun discardUnconfirmedLocalSnapshot(
        originKey: String,
        userId: String,
        bookId: String,
        maxUpdatedAt: ProgressInstant,
    ): LocalProgressSnapshot? = synchronized(lock) {
        val raw = prefs.getString(bucketKey(originKey, userId), null) ?: return@synchronized null
        val state = readBucketLocked(originKey, userId, raw)
        val (changed, restored) = state.discardUnconfirmedSnapshot(bookId, maxUpdatedAt)
        if (changed) {
            writeBucketLocked(originKey, userId, state)
        }
        restored
    }

    override fun loadLocalSnapshot(originKey: String, userId: String, bookId: String): LocalProgressSnapshot? =
        synchronized(lock) {
            val raw = prefs.getString(bucketKey(originKey, userId), null) ?: return@synchronized null
            readBucketLocked(originKey, userId, raw).snapshots[bookId]
        }

    override fun lastClockInstant(originKey: String, userId: String): ProgressInstant? = synchronized(lock) {
        val raw = prefs.getString(bucketKey(originKey, userId), null) ?: return@synchronized null
        readBucketLocked(originKey, userId, raw).lastClock
    }

    override fun noteClockInstant(originKey: String, userId: String, instant: ProgressInstant) {
        synchronized(lock) {
            val state = readBucketLocked(originKey, userId)
            if (state.noteClock(instant)) {
                writeBucketLocked(originKey, userId, state)
            }
        }
    }

    private fun readBucketLocked(
        originKey: String,
        userId: String,
        rawOverride: String? = prefs.getString(bucketKey(originKey, userId), null),
    ): ProgressBucketState {
        val raw = rawOverride ?: return ProgressBucketState()
        val parsed = runCatching { JSONObject(raw) }.getOrNull() ?: return ProgressBucketState()
        if (parsed.optString("origin") != originKey || parsed.optString("userId") != userId) {
            return ProgressBucketState()
        }
        val storedWriter = parsed.optString("writerId").trim().lowercase()
        val writerId = if (isValidWriterId(storedWriter)) storedWriter else generateWriterId()
        val nextSequence = parsed.optLong("nextSequence", 1L).coerceAtLeast(1L)
        val clockMillis = parsed.optLong("lastClockMillis", 0L)
        val clockSubNanos = parsed.optInt("lastClockSubNanos", 0).coerceIn(0, 999_999)
        var lastClock = if (clockMillis > 0L) ProgressInstant(clockMillis, clockSubNanos) else null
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
                val updatedAt = item.optLong("updatedAt", 0L)
                val clientUpdatedAt = item.optString("clientUpdatedAt").trim().ifEmpty {
                    ProgressInstant(updatedAt.coerceAtLeast(1L)).toRfc3339Utc()
                }
                val baselineUpdatedAt = item.optString("baselineUpdatedAt").trim().takeIf { it.isNotEmpty() }
                entries[bookId] = PersistedProgressEntry(
                    bookId = bookId,
                    seriesId = seriesId,
                    page = page,
                    total = total,
                    completed = item.optBoolean("completed", page >= total),
                    writerId = entryWriter,
                    sequence = seq,
                    updatedAt = updatedAt,
                    clientUpdatedAt = clientUpdatedAt,
                    baselineUpdatedAt = baselineUpdatedAt,
                )
            }
        }
        val (snapshots, snapClock) = parseSnapshotsArray(parsed.optJSONArray("snapshots"), defaultConfirmed = false)
        if (snapClock != null && (lastClock == null || snapClock > lastClock)) {
            lastClock = snapClock
        }
        val (rollbackSnapshots, rollbackClock) = parseSnapshotsArray(
            parsed.optJSONArray("rollbackSnapshots"),
            defaultConfirmed = true,
        )
        if (rollbackClock != null && (lastClock == null || rollbackClock > lastClock)) {
            lastClock = rollbackClock
        }
        return ProgressBucketState(writerId, nextSequence, lastClock, entries, snapshots, rollbackSnapshots)
    }

    private fun parseSnapshotsArray(
        array: JSONArray?,
        defaultConfirmed: Boolean,
    ): Pair<LinkedHashMap<String, LocalProgressSnapshot>, ProgressInstant?> {
        val out = linkedMapOf<String, LocalProgressSnapshot>()
        var maxClock: ProgressInstant? = null
        if (array == null) return out to null
        for (index in 0 until array.length()) {
            val item = array.optJSONObject(index) ?: continue
            val bookId = item.optString("bookId").trim()
            val seriesId = item.optString("seriesId").trim()
            val page = item.optInt("page", 0)
            val total = item.optInt("total", 0)
            val tsMillis = item.optLong("updatedAtMillis", 0L)
            val tsSubNanos = item.optInt("updatedAtSubNanos", 0).coerceIn(0, 999_999)
            if (bookId.isEmpty() || page < 1 || total < 1 || tsMillis <= 0L) continue
            val instant = ProgressInstant(tsMillis, tsSubNanos)
            if (maxClock == null || instant > maxClock) {
                maxClock = instant
            }
            val baseline = item.optString("serverBaselineUpdatedAt").trim().takeIf { it.isNotEmpty() }
            out[bookId] = LocalProgressSnapshot(
                bookId = bookId,
                seriesId = seriesId,
                page = page,
                total = total,
                completed = item.optBoolean("completed", page >= total),
                updatedAt = instant,
                serverBaselineUpdatedAt = baseline,
                confirmed = item.optBoolean("confirmed", defaultConfirmed),
            )
        }
        return out to maxClock
    }

    private fun encodeSnapshotsArray(snapshots: Map<String, LocalProgressSnapshot>): JSONArray {
        val out = JSONArray()
        for (snapshot in snapshots.values) {
            val obj = JSONObject()
                .put("bookId", snapshot.bookId)
                .put("seriesId", snapshot.seriesId)
                .put("page", snapshot.page)
                .put("total", snapshot.total)
                .put("completed", snapshot.completed)
                .put("updatedAtMillis", snapshot.updatedAt.epochMillis)
                .put("updatedAtSubNanos", snapshot.updatedAt.subMilliNanos)
            if (!snapshot.serverBaselineUpdatedAt.isNullOrBlank()) {
                obj.put("serverBaselineUpdatedAt", snapshot.serverBaselineUpdatedAt)
            }
            if (snapshot.confirmed) {
                obj.put("confirmed", true)
            }
            out.put(obj)
        }
        return out
    }

    private fun writeBucketLocked(originKey: String, userId: String, state: ProgressBucketState) {
        val entriesArray = JSONArray()
        for (entry in state.entries.values) {
            val obj = JSONObject()
                .put("bookId", entry.bookId)
                .put("seriesId", entry.seriesId)
                .put("page", entry.page)
                .put("total", entry.total)
                .put("completed", entry.completed)
                .put("writerId", entry.writerId)
                .put("sequence", entry.sequence)
                .put("updatedAt", entry.updatedAt)
                .put("clientUpdatedAt", entry.clientUpdatedAt)
            if (!entry.baselineUpdatedAt.isNullOrBlank()) {
                obj.put("baselineUpdatedAt", entry.baselineUpdatedAt)
            }
            entriesArray.put(obj)
        }
        val root = JSONObject()
            .put("origin", originKey)
            .put("userId", userId)
            .put("writerId", state.writerId)
            .put("nextSequence", state.nextSequence)
            .put("entries", entriesArray)
            .put("snapshots", encodeSnapshotsArray(state.snapshots))
        if (state.rollbackSnapshots.isNotEmpty()) {
            root.put("rollbackSnapshots", encodeSnapshotsArray(state.rollbackSnapshots))
        }
        state.lastClock?.let { clock ->
            root.put("lastClockMillis", clock.epochMillis)
            root.put("lastClockSubNanos", clock.subMilliNanos)
        }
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
    nowMillis: () -> Long = System::currentTimeMillis,
) {
    constructor(context: Context, api: ReaderApi, incognito: Boolean) :
        this(api, incognito, SharedPreferencesProgressQueueStore.forContext(context))

    private data class QueuedProgress(
        val update: ProgressUpdate,
        val writerId: String,
        val sequence: Long,
        val userId: String,
        val updatedAt: ProgressInstant,
        val clientUpdatedAt: String,
        val baselineUpdatedAt: String?,
    ) {
        val orderHeader: String get() = "$writerId:$sequence"
    }

    private val originKey = progressOriginKey(api.origin, api.session.local)
    private val clock = MonotonicSubsecondClock(nowMillis)
    private val pending = linkedMapOf<String, QueuedProgress>()
    private val saved = linkedMapOf<String, ProgressUpdate>()
    private val serverBaselines = mutableMapOf<String, String>()
    private var debounce: Job? = null
    private var writing: Job? = null
    private var replayedUserId: String? = null
    private var clockSeededForUserId: String? = null

    val changed: Collection<ProgressUpdate> get() = saved.values
    val hasPending: Boolean
        get() {
            if (pending.isNotEmpty()) return true
            if (incognito) return false
            val uid = api.userId?.takeIf { it.isNotBlank() } ?: return false
            return queueStore.hasPending(originKey, uid)
        }

    private fun ensureClockSeeded(userId: String) {
        if (clockSeededForUserId == userId) return
        clockSeededForUserId = userId
        queueStore.lastClockInstant(originKey, userId)?.let(clock::alignAtLeast)
    }

    fun localSnapshot(bookId: String): LocalProgressSnapshot? {
        if (incognito) return null
        val uid = api.userId?.takeIf { it.isNotBlank() } ?: return null
        ensureClockSeeded(uid)
        val snapshot = queueStore.loadLocalSnapshot(originKey, uid, bookId)
        if (snapshot?.serverBaselineUpdatedAt != null && !serverBaselines.containsKey(bookId)) {
            serverBaselines[bookId] = snapshot.serverBaselineUpdatedAt
        }
        return snapshot
    }

    fun resolveLocalOpenPage(
        bookId: String,
        requestedPage: Int,
        fallbackResumePage: Int,
        totalPages: Int,
    ): Int {
        val clampedTotal = totalPages.coerceAtLeast(1)
        if (requestedPage > 0) return requestedPage.coerceIn(1, clampedTotal)
        val snapshot = localSnapshot(bookId)
        val candidate = snapshot?.resumePage ?: fallbackResumePage
        return candidate.coerceIn(1, clampedTotal)
    }

    fun seedOpenedPosition(
        book: ReaderBook,
        page: Int,
        total: Int,
        pageFinished: Boolean,
        snapshot: LocalProgressSnapshot,
    ) {
        if (incognito) return
        val position = ProgressUpdate(book, page, total, completed = page >= total && pageFinished)
        saved[book.id] = position
        snapshot.serverBaselineUpdatedAt?.let { serverBaselines[book.id] = it }
    }

    fun alignClockAtLeast(instant: ProgressInstant) {
        if (incognito) return
        val uid = api.userId?.takeIf { it.isNotBlank() }
        if (uid != null) ensureClockSeeded(uid)
        val aligned = clock.alignAtLeast(instant)
        if (uid != null) queueStore.noteClockInstant(originKey, uid, aligned)
    }

    fun noteRemoteBaseline(
        bookId: String,
        rawUpdatedAt: String?,
        instant: ProgressInstant?,
        refreshUnsentPending: Boolean = false,
    ) {
        if (incognito) return
        val normalizedRaw = rawUpdatedAt?.trim()?.takeIf { it.isNotEmpty() }
        val effectiveInstant = instant ?: ProgressInstant.parseRfc3339(normalizedRaw)
        val effectiveBaseline = normalizedRaw ?: effectiveInstant?.toRfc3339Utc()
        if (effectiveInstant != null) {
            alignClockAtLeast(effectiveInstant)
        }
        if (effectiveBaseline != null) {
            val uid = api.userId?.takeIf { it.isNotBlank() }
            val existingSnap = uid?.let { queueStore.loadLocalSnapshot(originKey, it, bookId) }
            val currentBaseline = serverBaselines[bookId] ?: existingSnap?.serverBaselineUpdatedAt
            val currentBaselineTs = ProgressInstant.parseRfc3339(currentBaseline)
            val shouldAdvance = effectiveInstant == null || currentBaselineTs == null || effectiveInstant >= currentBaselineTs
            if (shouldAdvance) {
                serverBaselines[bookId] = effectiveBaseline
                if (uid != null && existingSnap != null) {
                    val snapBaselineTs = ProgressInstant.parseRfc3339(existingSnap.serverBaselineUpdatedAt)
                    if (effectiveInstant == null || snapBaselineTs == null || effectiveInstant >= snapBaselineTs) {
                        if (existingSnap.serverBaselineUpdatedAt != effectiveBaseline) {
                            queueStore.saveLocalSnapshot(
                                originKey,
                                uid,
                                existingSnap.copy(serverBaselineUpdatedAt = effectiveBaseline),
                            )
                        }
                    }
                }
                if (refreshUnsentPending && uid != null && writing?.isActive != true) {
                    val queued = pending[bookId]
                    if (queued != null && queued.userId == uid) {
                        val queuedBaselineTs = ProgressInstant.parseRfc3339(queued.baselineUpdatedAt)
                        if (effectiveInstant == null || queuedBaselineTs == null || effectiveInstant > queuedBaselineTs) {
                            val nextInstant = if (effectiveInstant != null && queued.updatedAt <= effectiveInstant) {
                                clock.next()
                            } else {
                                queued.updatedAt
                            }
                            val nextClientUpdatedAt = nextInstant.toRfc3339Utc()
                            val updatedQueued = queued.copy(
                                updatedAt = nextInstant,
                                clientUpdatedAt = nextClientUpdatedAt,
                                baselineUpdatedAt = effectiveBaseline,
                            )
                            pending[bookId] = updatedQueued
                            queueStore.upsert(
                                originKey,
                                uid,
                                PersistedProgressEntry(
                                    bookId = bookId,
                                    seriesId = updatedQueued.update.book.seriesId,
                                    page = updatedQueued.update.page,
                                    total = updatedQueued.update.total,
                                    completed = updatedQueued.update.completed,
                                    writerId = updatedQueued.writerId,
                                    sequence = updatedQueued.sequence,
                                    updatedAt = nextInstant.epochMillis,
                                    clientUpdatedAt = nextClientUpdatedAt,
                                    baselineUpdatedAt = effectiveBaseline,
                                ),
                            )
                            val refreshedSnap = queueStore.loadLocalSnapshot(originKey, uid, bookId)
                            if (refreshedSnap != null && nextInstant > refreshedSnap.updatedAt) {
                                queueStore.saveLocalSnapshot(
                                    originKey,
                                    uid,
                                    refreshedSnap.copy(
                                        updatedAt = nextInstant,
                                        serverBaselineUpdatedAt = effectiveBaseline,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    fun alignToRemote(
        book: ReaderBook,
        remotePage: Int,
        total: Int,
        remoteCompleted: Boolean,
        remoteUpdatedAt: ProgressInstant,
        rawUpdatedAt: String?,
    ) {
        if (incognito) return
        val uid = api.userId?.takeIf { it.isNotBlank() } ?: return
        ensureClockSeeded(uid)
        val aligned = clock.alignAtLeast(remoteUpdatedAt)
        queueStore.noteClockInstant(originKey, uid, aligned)
        pending.remove(book.id)
        queueStore.removeBookPending(originKey, uid, book.id)
        val clampedPage = remotePage.coerceIn(1, total.coerceAtLeast(1))
        val baseline = rawUpdatedAt?.takeIf { it.isNotBlank() } ?: remoteUpdatedAt.toRfc3339Utc()
        serverBaselines[book.id] = baseline
        val position = ProgressUpdate(book, clampedPage, total.coerceAtLeast(1), completed = remoteCompleted)
        saved[book.id] = position
        queueStore.saveLocalSnapshot(
            originKey,
            uid,
            LocalProgressSnapshot(
                bookId = book.id,
                seriesId = book.seriesId,
                page = clampedPage,
                total = total.coerceAtLeast(1),
                completed = remoteCompleted,
                updatedAt = remoteUpdatedAt,
                serverBaselineUpdatedAt = baseline,
                confirmed = true,
            ),
        )
    }

    fun keepLocalAfterConflict(
        book: ReaderBook,
        page: Int,
        total: Int,
        pageFinished: Boolean,
        remoteUpdatedAt: ProgressInstant,
        rawUpdatedAt: String? = null,
    ) {
        if (incognito) return
        val baseline = rawUpdatedAt?.trim()?.takeIf { it.isNotEmpty() } ?: remoteUpdatedAt.toRfc3339Utc()
        alignClockAtLeast(remoteUpdatedAt)
        noteRemoteBaseline(book.id, baseline, remoteUpdatedAt)
        viewed(book, page, total, pageFinished, forceWrite = true)
    }

    fun restoreSaved(entries: Collection<ProgressUpdate>) {
        if (incognito) return
        for (entry in entries) {
            if (!saved.containsKey(entry.book.id)) {
                saved[entry.book.id] = entry
            }
        }
    }

    fun viewed(
        book: ReaderBook,
        page: Int,
        total: Int,
        pageFinished: Boolean = true,
        forceWrite: Boolean = false,
    ) {
        val position = ProgressUpdate(book, page, total, completed = page >= total && pageFinished)
        val existingPending = pending[book.id]
        if (incognito || (!forceWrite && (existingPending?.update == position || (existingPending == null && saved[book.id] == position)))) {
            return
        }
        val uid = api.userId?.takeIf { it.isNotBlank() } ?: return
        ensureClockSeeded(uid)
        val (writerId, sequence) = queueStore.allocateOrder(originKey, uid)
        val timestamp = clock.next()
        val clientUpdatedAt = timestamp.toRfc3339Utc()
        val baseline = serverBaselines[book.id] ?: queueStore.loadLocalSnapshot(originKey, uid, book.id)?.serverBaselineUpdatedAt
        val queued = QueuedProgress(
            update = position,
            writerId = writerId,
            sequence = sequence,
            userId = uid,
            updatedAt = timestamp,
            clientUpdatedAt = clientUpdatedAt,
            baselineUpdatedAt = baseline,
        )
        pending[book.id] = queued
        queueStore.saveLocalSnapshot(
            originKey,
            uid,
            LocalProgressSnapshot(
                bookId = book.id,
                seriesId = book.seriesId,
                page = position.page,
                total = position.total,
                completed = position.completed,
                updatedAt = timestamp,
                serverBaselineUpdatedAt = baseline,
            ),
        )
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
                updatedAt = timestamp.epochMillis,
                clientUpdatedAt = clientUpdatedAt,
                baselineUpdatedAt = baseline,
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
        ensureClockSeeded(uid)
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
            val instant = ProgressInstant.parseRfc3339(entry.clientUpdatedAt)
                ?: ProgressInstant(entry.updatedAt.coerceAtLeast(1L))
            pending[entry.bookId] = QueuedProgress(
                update = update,
                writerId = entry.writerId,
                sequence = entry.sequence,
                userId = uid,
                updatedAt = instant,
                clientUpdatedAt = entry.clientUpdatedAt,
                baselineUpdatedAt = entry.baselineUpdatedAt,
            )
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
                val ack = try {
                    ReaderWrites.progress.withLock {
                        api.progress(
                            position.book.id,
                            position.page,
                            position.total,
                            position.completed,
                            progressOrder = queued.orderHeader,
                            clientUpdatedAt = queued.clientUpdatedAt,
                            baselineUpdatedAt = queued.baselineUpdatedAt,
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
                val outcome = applyWriteAck(
                    store = queueStore,
                    originKey = originKey,
                    userId = queued.userId,
                    bookId = position.book.id,
                    seriesId = position.book.seriesId,
                    page = position.page,
                    total = position.total,
                    completed = position.completed,
                    writerId = queued.writerId,
                    sequence = queued.sequence,
                    writeUpdatedAt = queued.updatedAt,
                    writeBaselineUpdatedAt = queued.baselineUpdatedAt,
                    ack = ack,
                )
                if (outcome.accepted) {
                    if (outcome.serverBaselineUpdatedAt != null) {
                        serverBaselines[position.book.id] = outcome.serverBaselineUpdatedAt
                    }
                    if (outcome.serverInstant != null) {
                        clock.alignAtLeast(outcome.serverInstant)
                    }
                    saved[position.book.id] = position
                    if (pending[position.book.id] == queued) pending.remove(position.book.id)
                } else {
                    val existingSaved = saved[position.book.id]
                    if (existingSaved != null &&
                        existingSaved.page == position.page &&
                        existingSaved.total == position.total &&
                        existingSaved.completed == position.completed
                    ) {
                        saved.remove(position.book.id)
                    }
                    if (pending[position.book.id] == queued) {
                        val currentMemBaseline = serverBaselines[position.book.id]
                        if (currentMemBaseline == null || currentMemBaseline == queued.baselineUpdatedAt) {
                            val restoredBaseline = outcome.restoredConfirmedSnapshot?.serverBaselineUpdatedAt
                            if (restoredBaseline != null) {
                                serverBaselines[position.book.id] = restoredBaseline
                            } else {
                                serverBaselines.remove(position.book.id)
                            }
                        }
                        pending.remove(position.book.id)
                    }
                }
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
            val ack = try {
                ReaderWrites.progress.withLock {
                    api.progress(
                        entry.bookId,
                        entry.page,
                        entry.total,
                        entry.completed,
                        progressOrder = entry.orderHeader,
                        clientUpdatedAt = entry.clientUpdatedAt,
                        baselineUpdatedAt = entry.baselineUpdatedAt,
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
            val writeUpdatedAt = ProgressInstant.parseRfc3339(entry.clientUpdatedAt)
                ?: ProgressInstant(entry.updatedAt.coerceAtLeast(1L))
            val outcome = applyWriteAck(
                store = store,
                originKey = originKey,
                userId = userId,
                bookId = entry.bookId,
                seriesId = entry.seriesId,
                page = entry.page,
                total = entry.total,
                completed = entry.completed,
                writerId = entry.writerId,
                sequence = entry.sequence,
                writeUpdatedAt = writeUpdatedAt,
                writeBaselineUpdatedAt = entry.baselineUpdatedAt,
                ack = ack,
            )
            if (outcome.accepted) {
                synced += entry
            }
        }
        return synced
    }
}

private const val MAX_PERSISTED_ENTRIES = 128
private const val MAX_LOCAL_SNAPSHOTS = 256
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
