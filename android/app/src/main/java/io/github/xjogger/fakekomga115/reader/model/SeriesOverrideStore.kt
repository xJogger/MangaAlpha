// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.reader.model

import android.content.Context
import android.content.SharedPreferences
import org.json.JSONArray
import org.json.JSONObject
import java.nio.charset.StandardCharsets
import java.security.MessageDigest

internal const val MAX_SERIES_OVERRIDES = 256

internal data class SeriesOverrideScope(
    val originKey: String,
    val userId: String,
    val einkMode: Boolean,
)

/**
 * Bounded MRU store for per-series reader setting overrides (KM-8#8):
 * - Physically removes any series entry whose overrides become empty (zero empty shells).
 * - Tracks recency order and automatically evicts least-recently-used series when exceeding [maxEntries].
 * - Strictly isolates buckets by `(originKey, userId, einkMode)`.
 */
internal interface SeriesOverrideStore {
    val maxEntries: Int
    fun touchAndRead(scope: SeriesOverrideScope, seriesId: String): JSONObject?
    fun upsert(scope: SeriesOverrideScope, seriesId: String, overrides: JSONObject): List<String>
    fun remove(scope: SeriesOverrideScope, seriesId: String)
    fun reconcileFromServer(
        scope: SeriesOverrideScope,
        serverOverrides: Map<String, JSONObject>,
        activeSeriesId: String? = null,
    ): List<String>
    fun orderedSeriesIds(scope: SeriesOverrideScope): List<String>
    fun count(scope: SeriesOverrideScope): Int
}

internal class MemorySeriesOverrideStore(
    override val maxEntries: Int = MAX_SERIES_OVERRIDES,
) : SeriesOverrideStore {
    private val lock = Any()
    private val buckets = mutableMapOf<SeriesOverrideScope, LinkedHashMap<String, JSONObject>>()

    init {
        require(maxEntries >= 1) { "maxEntries must be >= 1" }
    }

    override fun touchAndRead(scope: SeriesOverrideScope, seriesId: String): JSONObject? = synchronized(lock) {
        if (seriesId.isBlank()) return@synchronized null
        val bucket = buckets[scope] ?: return@synchronized null
        val existing = bucket.remove(seriesId) ?: return@synchronized null
        bucket[seriesId] = existing
        copyCleanObject(existing)
    }

    override fun upsert(scope: SeriesOverrideScope, seriesId: String, overrides: JSONObject): List<String> =
        synchronized(lock) {
            if (seriesId.isBlank()) return@synchronized emptyList()
            val cleaned = copyCleanObject(overrides)
            if (cleaned.length() == 0) {
                removeLocked(scope, seriesId)
                return@synchronized emptyList()
            }
            val bucket = buckets.getOrPut(scope) { linkedMapOf() }
            bucket.remove(seriesId)
            bucket[seriesId] = cleaned
            evictOverflowLocked(bucket, protectedSeriesId = seriesId)
        }

    override fun remove(scope: SeriesOverrideScope, seriesId: String) {
        synchronized(lock) {
            removeLocked(scope, seriesId)
        }
    }

    override fun reconcileFromServer(
        scope: SeriesOverrideScope,
        serverOverrides: Map<String, JSONObject>,
        activeSeriesId: String?,
    ): List<String> = synchronized(lock) {
        val bucket = buckets.getOrPut(scope) { linkedMapOf() }
        // Remove any local entries that are no longer non-empty on the server.
        val serverClean = linkedMapOf<String, JSONObject>()
        for ((sid, raw) in serverOverrides) {
            if (sid.isBlank()) continue
            val clean = copyCleanObject(raw)
            if (clean.length() > 0) {
                serverClean[sid] = clean
            }
        }
        val existingOrder = bucket.keys.toList()
        bucket.clear()
        // Preserve prior MRU order for surviving series first.
        for (sid in existingOrder) {
            serverClean.remove(sid)?.let { bucket[sid] = it }
        }
        // Append newly discovered server series entries.
        for ((sid, clean) in serverClean) {
            bucket[sid] = clean
        }
        // Touch activeSeriesId to MRU tail if present.
        if (!activeSeriesId.isNullOrBlank()) {
            bucket.remove(activeSeriesId)?.let { bucket[activeSeriesId] = it }
        }
        val evicted = evictOverflowLocked(bucket, protectedSeriesId = activeSeriesId)
        if (bucket.isEmpty()) buckets.remove(scope)
        evicted
    }

    override fun orderedSeriesIds(scope: SeriesOverrideScope): List<String> = synchronized(lock) {
        buckets[scope]?.keys?.toList().orEmpty()
    }

    override fun count(scope: SeriesOverrideScope): Int = synchronized(lock) {
        buckets[scope]?.size ?: 0
    }

    private fun removeLocked(scope: SeriesOverrideScope, seriesId: String) {
        val bucket = buckets[scope] ?: return
        bucket.remove(seriesId)
        if (bucket.isEmpty()) buckets.remove(scope)
    }

    private fun evictOverflowLocked(
        bucket: LinkedHashMap<String, JSONObject>,
        protectedSeriesId: String?,
    ): List<String> {
        if (bucket.size <= maxEntries) return emptyList()
        val evicted = mutableListOf<String>()
        val iter = bucket.entries.iterator()
        while (bucket.size > maxEntries && iter.hasNext()) {
            val entry = iter.next()
            if (entry.key == protectedSeriesId && bucket.size > 1) continue
            evicted.add(entry.key)
            iter.remove()
        }
        return evicted
    }
}

internal class SharedPreferencesSeriesOverrideStore(
    private val prefs: SharedPreferences,
    override val maxEntries: Int = MAX_SERIES_OVERRIDES,
) : SeriesOverrideStore {
    private val lock = Any()

    init {
        require(maxEntries >= 1) { "maxEntries must be >= 1" }
    }

    override fun touchAndRead(scope: SeriesOverrideScope, seriesId: String): JSONObject? = synchronized(lock) {
        if (seriesId.isBlank()) return@synchronized null
        val bucket = readBucketLocked(scope)
        val existing = bucket.remove(seriesId) ?: return@synchronized null
        bucket[seriesId] = existing
        writeBucketLocked(scope, bucket)
        copyCleanObject(existing)
    }

    override fun upsert(scope: SeriesOverrideScope, seriesId: String, overrides: JSONObject): List<String> =
        synchronized(lock) {
            if (seriesId.isBlank()) return@synchronized emptyList()
            val cleaned = copyCleanObject(overrides)
            val bucket = readBucketLocked(scope)
            if (cleaned.length() == 0) {
                if (bucket.remove(seriesId) != null) {
                    writeBucketLocked(scope, bucket)
                }
                return@synchronized emptyList()
            }
            bucket.remove(seriesId)
            bucket[seriesId] = cleaned
            val evicted = evictOverflowLocked(bucket, protectedSeriesId = seriesId)
            writeBucketLocked(scope, bucket)
            evicted
        }

    override fun remove(scope: SeriesOverrideScope, seriesId: String) {
        synchronized(lock) {
            if (seriesId.isBlank()) return
            val bucket = readBucketLocked(scope)
            if (bucket.remove(seriesId) != null) {
                writeBucketLocked(scope, bucket)
            }
        }
    }

    override fun reconcileFromServer(
        scope: SeriesOverrideScope,
        serverOverrides: Map<String, JSONObject>,
        activeSeriesId: String?,
    ): List<String> = synchronized(lock) {
        val bucket = readBucketLocked(scope)
        val serverClean = linkedMapOf<String, JSONObject>()
        for ((sid, raw) in serverOverrides) {
            if (sid.isBlank()) continue
            val clean = copyCleanObject(raw)
            if (clean.length() > 0) {
                serverClean[sid] = clean
            }
        }
        val existingOrder = bucket.keys.toList()
        bucket.clear()
        for (sid in existingOrder) {
            serverClean.remove(sid)?.let { bucket[sid] = it }
        }
        for ((sid, clean) in serverClean) {
            bucket[sid] = clean
        }
        if (!activeSeriesId.isNullOrBlank()) {
            bucket.remove(activeSeriesId)?.let { bucket[activeSeriesId] = it }
        }
        val evicted = evictOverflowLocked(bucket, protectedSeriesId = activeSeriesId)
        writeBucketLocked(scope, bucket)
        evicted
    }

    override fun orderedSeriesIds(scope: SeriesOverrideScope): List<String> = synchronized(lock) {
        readBucketLocked(scope).keys.toList()
    }

    override fun count(scope: SeriesOverrideScope): Int = synchronized(lock) {
        readBucketLocked(scope).size
    }

    private fun readBucketLocked(scope: SeriesOverrideScope): LinkedHashMap<String, JSONObject> {
        val raw = prefs.getString(bucketKey(scope), null) ?: return linkedMapOf()
        val parsed = runCatching { JSONObject(raw) }.getOrNull() ?: return linkedMapOf()
        if (parsed.optString("origin") != scope.originKey ||
            parsed.optString("userId") != scope.userId ||
            parsed.optBoolean("einkMode", false) != scope.einkMode
        ) {
            return linkedMapOf()
        }
        val entries = linkedMapOf<String, JSONObject>()
        val array = parsed.optJSONArray("entries") ?: return entries
        for (i in 0 until array.length()) {
            val item = array.optJSONObject(i) ?: continue
            val sid = item.optString("seriesId").trim()
            val obj = item.optJSONObject("overrides") ?: continue
            val clean = copyCleanObject(obj)
            if (sid.isNotEmpty() && clean.length() > 0) {
                entries.remove(sid)
                entries[sid] = clean
            }
        }
        return entries
    }

    private fun writeBucketLocked(scope: SeriesOverrideScope, bucket: LinkedHashMap<String, JSONObject>) {
        val key = bucketKey(scope)
        if (bucket.isEmpty()) {
            prefs.edit().remove(key).apply()
            return
        }
        val array = JSONArray()
        for ((sid, obj) in bucket) {
            val clean = copyCleanObject(obj)
            if (clean.length() == 0) continue
            array.put(JSONObject().put("seriesId", sid).put("overrides", clean))
        }
        if (array.length() == 0) {
            prefs.edit().remove(key).apply()
            return
        }
        val root = JSONObject()
            .put("origin", scope.originKey)
            .put("userId", scope.userId)
            .put("einkMode", scope.einkMode)
            .put("entries", array)
        prefs.edit().putString(key, root.toString()).apply()
    }

    private fun evictOverflowLocked(
        bucket: LinkedHashMap<String, JSONObject>,
        protectedSeriesId: String?,
    ): List<String> {
        if (bucket.size <= maxEntries) return emptyList()
        val evicted = mutableListOf<String>()
        val iter = bucket.entries.iterator()
        while (bucket.size > maxEntries && iter.hasNext()) {
            val entry = iter.next()
            if (entry.key == protectedSeriesId && bucket.size > 1) continue
            evicted.add(entry.key)
            iter.remove()
        }
        return evicted
    }

    companion object {
        internal const val PREFS_NAME = "reader_series_overrides"
        private val HEX_CHARS = "0123456789abcdef".toCharArray()

        fun forContext(
            context: Context,
            maxEntries: Int = MAX_SERIES_OVERRIDES,
        ): SharedPreferencesSeriesOverrideStore {
            val app = context.applicationContext ?: context
            return SharedPreferencesSeriesOverrideStore(
                app.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
                maxEntries = maxEntries,
            )
        }

        internal fun bucketKey(scope: SeriesOverrideScope): String {
            val modeTag = if (scope.einkMode) "eink" else "standard"
            val digest = MessageDigest.getInstance("SHA-256")
                .digest("${scope.originKey}\n${scope.userId}\n$modeTag".toByteArray(StandardCharsets.UTF_8))
            val out = CharArray(digest.size * 2)
            for (i in digest.indices) {
                val v = digest[i].toInt() and 0xFF
                out[i * 2] = HEX_CHARS[v ushr 4]
                out[i * 2 + 1] = HEX_CHARS[v and 0x0F]
            }
            return "series_mru_" + String(out)
        }
    }
}

private fun copyCleanObject(source: JSONObject): JSONObject {
    val copy = JSONObject()
    val keys = source.keys()
    while (keys.hasNext()) {
        val key = keys.next()
        if (!source.isNull(key)) {
            copy.put(key, source.get(key))
        }
    }
    return copy
}
