package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.content.SharedPreferences
import okhttp3.Cookie
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.util.Locale
import java.util.concurrent.locks.ReentrantReadWriteLock
import kotlin.concurrent.read
import kotlin.concurrent.write

/**
 * Zero-WebView persistent cookie store for the e-ink edition.
 *
 * Uses OkHttp's RFC 6265 [Cookie.parse] and [Cookie.matches] rules backed by a
 * private [SharedPreferences] JSON snapshot. Session cookies without an explicit
 * Expires/Max-Age are also persisted so 512 MB e-ink devices keep login state
 * across LMK process restarts; they are only cleared on Max-Age <= 0, expiry,
 * [clearOrigin], or [clearAll].
 *
 * If [init] has not been called (e.g. pure JVM unit tests), the store degrades
 * gracefully to an in-memory map without throwing. INVARIANT(§6.12)
 */
object PlatformCookieStore {
    private const val PREFS_NAME = "eink_cookie_store"
    private const val KEY_COOKIES_JSON = "cookies_v1"

    private data class CookieKey(
        val domain: String,
        val path: String,
        val name: String,
    )

    private data class StoredCookie(
        val cookie: Cookie,
        val expiresAt: Long,
        val persistent: Boolean,
    )

    private val lock = ReentrantReadWriteLock()
    private val entries = LinkedHashMap<CookieKey, StoredCookie>()
    @Volatile
    private var prefs: SharedPreferences? = null

    @JvmStatic
    fun init(context: Context?) {
        if (context == null) return
        val appCtx = context.applicationContext ?: context
        val nextPrefs = appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        lock.write {
            if (prefs === nextPrefs) return
            prefs = nextPrefs
            loadLocked(nextPrefs, System.currentTimeMillis())
        }
    }

    @JvmStatic
    fun getCookieHeader(url: String?): String? {
        if (url.isNullOrEmpty()) return null
        val httpUrl = url.toHttpUrlOrNull() ?: return null
        val now = System.currentTimeMillis()
        var needsPrune = false
        val matched = lock.read {
            if (entries.isEmpty()) return@read emptyList<Cookie>()
            val list = ArrayList<Cookie>()
            for (stored in entries.values) {
                if (stored.expiresAt <= now) {
                    needsPrune = true
                    continue
                }
                if (stored.cookie.matches(httpUrl)) {
                    list.add(stored.cookie)
                }
            }
            list
        }
        if (needsPrune) {
            lock.write {
                var removed = false
                val it = entries.entries.iterator()
                while (it.hasNext()) {
                    if (it.next().value.expiresAt <= now) {
                        it.remove()
                        removed = true
                    }
                }
                if (removed) persistLocked()
            }
        }
        if (matched.isEmpty()) return null
        val ordered = matched.sortedWith(compareByDescending<Cookie> { it.path.length }.thenBy { it.name })
        return ordered.joinToString("; ") { "${it.name}=${it.value}" }
    }

    @JvmStatic
    fun setCookie(url: String?, setCookieHeader: String?) {
        if (url.isNullOrEmpty() || setCookieHeader.isNullOrEmpty()) return
        val httpUrl = url.toHttpUrlOrNull() ?: return
        val parsed = Cookie.parse(httpUrl, setCookieHeader) ?: return
        val now = System.currentTimeMillis()
        val key = CookieKey(
            domain = parsed.domain.lowercase(Locale.ROOT),
            path = parsed.path,
            name = parsed.name,
        )
        lock.write {
            if (parsed.expiresAt <= now) {
                if (entries.remove(key) != null) {
                    persistLocked()
                }
            } else {
                entries[key] = StoredCookie(
                    cookie = parsed,
                    expiresAt = parsed.expiresAt,
                    persistent = parsed.persistent,
                )
                persistLocked()
            }
        }
    }

    @JvmStatic
    fun clearOrigin(origin: ServerOrigin?) {
        if (origin == null) return
        val httpUrl = origin.url.toHttpUrlOrNull() ?: return
        val host = httpUrl.host.lowercase(Locale.ROOT)
        lock.write {
            var changed = false
            val it = entries.entries.iterator()
            while (it.hasNext()) {
                val stored = it.next().value.cookie
                if (domainMatchesHost(host, stored.domain, stored.hostOnly)) {
                    it.remove()
                    changed = true
                }
            }
            if (changed) persistLocked()
        }
    }

    @JvmStatic
    fun clearAll() {
        lock.write {
            entries.clear()
            prefs?.edit()?.remove(KEY_COOKIES_JSON)?.apply()
        }
    }

    internal fun resetMemoryForTest() {
        lock.write {
            entries.clear()
            prefs = null
        }
    }

    private fun domainMatchesHost(host: String, domain: String, hostOnly: Boolean): Boolean {
        val normDomain = domain.lowercase(Locale.ROOT)
        if (host == normDomain) return true
        if (hostOnly) return false
        return host.endsWith(".$normDomain")
    }

    private fun loadLocked(storage: SharedPreferences, now: Long) {
        entries.clear()
        val raw = storage.getString(KEY_COOKIES_JSON, null) ?: return
        val array = runCatching { JSONArray(raw) }.getOrNull() ?: return
        var droppedExpired = false
        for (i in 0 until array.length()) {
            val obj = array.optJSONObject(i) ?: continue
            val name = obj.optString("name", "")
            val value = obj.optString("value", "")
            val domain = obj.optString("domain", "").lowercase(Locale.ROOT)
            val path = obj.optString("path", "/").ifEmpty { "/" }
            val expiresAt = obj.optLong("expiresAt", 0L)
            val secure = obj.optBoolean("secure", false)
            val httpOnly = obj.optBoolean("httpOnly", false)
            val hostOnly = obj.optBoolean("hostOnly", true)
            val persistent = obj.optBoolean("persistent", false)
            if (name.isEmpty() || domain.isEmpty()) continue
            if (expiresAt <= now) {
                droppedExpired = true
                continue
            }
            val built = runCatching {
                Cookie.Builder()
                    .name(name)
                    .value(value)
                    .path(path)
                    .expiresAt(expiresAt)
                    .apply {
                        if (hostOnly) hostOnlyDomain(domain) else domain(domain)
                        if (secure) secure()
                        if (httpOnly) httpOnly()
                    }
                    .build()
            }.getOrNull() ?: continue
            val key = CookieKey(domain = built.domain.lowercase(Locale.ROOT), path = built.path, name = built.name)
            entries[key] = StoredCookie(cookie = built, expiresAt = expiresAt, persistent = persistent)
        }
        if (droppedExpired) {
            persistLocked()
        }
    }

    private fun persistLocked() {
        val storage = prefs ?: return
        val array = JSONArray()
        for (stored in entries.values) {
            val c = stored.cookie
            array.put(
                JSONObject()
                    .put("name", c.name)
                    .put("value", c.value)
                    .put("domain", c.domain)
                    .put("path", c.path)
                    .put("expiresAt", stored.expiresAt)
                    .put("secure", c.secure)
                    .put("httpOnly", c.httpOnly)
                    .put("hostOnly", c.hostOnly)
                    .put("persistent", stored.persistent),
            )
        }
        storage.edit().putString(KEY_COOKIES_JSON, array.toString()).apply()
    }
}
