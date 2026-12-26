// INVARIANT(§6.4, §6.12)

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
 * Shared zero-WebView RFC 6265 persistent cookie vault (`eink_cookie_store` / `cookies_v1`).
 *
 * Used directly by the standalone `eink` edition and as the durable SharedPreferences mirror
 * behind `standard` edition's dual-write [PlatformCookieStore]. Session cookies without an
 * explicit `Expires`/`Max-Age` are persisted to survive 512 MB LMK restarts and are only cleared
 * on `Max-Age <= 0`, expiry, [clearOrigin], [clearAll], or WebView logout reconciliation.
 *
 * When [init] has not been called (e.g. pure JVM tests), the vault degrades cleanly to an
 * in-memory map without throwing.
 */
object SharedPrefsCookieVault {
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

    /**
     * Binds the backing [SharedPreferences] snapshot and returns the loaded cookie list when
     * initializing a new preference instance (empty if already initialized with the same instance).
     */
    @JvmStatic
    fun init(context: Context?): List<Cookie> {
        if (context == null) return emptyList()
        val appCtx = context.applicationContext ?: context
        val nextPrefs = appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        return lock.write {
            if (prefs === nextPrefs) return@write emptyList()
            prefs = nextPrefs
            loadLocked(nextPrefs, System.currentTimeMillis())
            if (entries.isEmpty()) emptyList() else entries.values.map { it.cookie }
        }
    }

    @JvmStatic
    fun getMatchedCookies(httpUrl: HttpUrl?): List<Cookie> {
        if (httpUrl == null) return emptyList()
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
        if (matched.isEmpty()) return emptyList()
        return matched.sortedWith(compareByDescending<Cookie> { it.path.length }.thenBy { it.name })
    }

    @JvmStatic
    fun getCookieHeader(url: String?): String? {
        if (url.isNullOrEmpty()) return null
        val httpUrl = url.toHttpUrlOrNull() ?: return null
        val ordered = getMatchedCookies(httpUrl)
        if (ordered.isEmpty()) return null
        val sb = StringBuilder()
        for (c in ordered) {
            if (c.name.isEmpty() || c.value.isEmpty()) continue
            if (sb.isNotEmpty()) sb.append("; ")
            sb.append(c.name).append('=').append(c.value)
        }
        return if (sb.isEmpty()) null else sb.toString()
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

    /**
     * Removes all cookies matching [origin]'s host and returns the removed cookie names so callers
     * (e.g. standard WebView mirror) can expire matching entries in external stores too.
     */
    @JvmStatic
    fun clearOrigin(origin: ServerOrigin?): Set<String> {
        if (origin == null) return emptySet()
        val httpUrl = origin.url.toHttpUrlOrNull() ?: return emptySet()
        val host = httpUrl.host.lowercase(Locale.ROOT)
        val removedNames = LinkedHashSet<String>()
        lock.write {
            var changed = false
            val it = entries.entries.iterator()
            while (it.hasNext()) {
                val stored = it.next().value.cookie
                if (domainMatchesHost(host, stored.domain, stored.hostOnly)) {
                    removedNames.add(stored.name)
                    it.remove()
                    changed = true
                }
            }
            if (changed) persistLocked()
        }
        return removedNames
    }

    @JvmStatic
    fun clearAll() {
        lock.write {
            entries.clear()
            prefs?.edit()?.remove(KEY_COOKIES_JSON)?.apply()
        }
    }

    /**
     * Reconciles stored origin cookies against an active WebView [CookieManager] snapshot:
     * evicts expired or deleted cookies (while unconditionally keeping [preservedCookieNames]
     * such as `fk115_mobile_guard`) and persists refreshed [authCookieNames] back to the vault.
     */
    @JvmStatic
    fun reconcileOriginAuthCookies(
        httpUrl: HttpUrl,
        activeWebViewCookies: Map<String, String>,
        authCookieNames: Set<String>,
        preservedCookieNames: Set<String>,
    ) {
        val now = System.currentTimeMillis()
        lock.write {
            var changed = false
            val it = entries.entries.iterator()
            while (it.hasNext()) {
                val stored = it.next().value
                if (stored.expiresAt <= now) {
                    it.remove()
                    changed = true
                    continue
                }
                val cookie = stored.cookie
                if (cookie.name in preservedCookieNames) {
                    continue
                }
                if (cookie.matches(httpUrl) && !activeWebViewCookies.containsKey(cookie.name)) {
                    it.remove()
                    changed = true
                }
            }

            for (sessionName in authCookieNames) {
                val cmValue = activeWebViewCookies[sessionName]
                if (cmValue.isNullOrEmpty()) continue

                var alreadySynced = false
                var staleKeys: ArrayList<CookieKey>? = null
                for ((key, stored) in entries) {
                    val existing = stored.cookie
                    if (existing.name != sessionName || !existing.matches(httpUrl)) {
                        continue
                    }
                    if (existing.value == cmValue && !alreadySynced) {
                        alreadySynced = true
                    } else {
                        if (staleKeys == null) staleKeys = ArrayList()
                        staleKeys.add(key)
                    }
                }
                if (staleKeys != null) {
                    for (staleKey in staleKeys) {
                        entries.remove(staleKey)
                        changed = true
                    }
                }
                if (!alreadySynced) {
                    val setCookie = buildString {
                        append(sessionName).append('=').append(cmValue)
                        append("; Path=/; HttpOnly")
                        if (httpUrl.isHttps) {
                            append("; Secure")
                        }
                    }
                    val parsed = Cookie.parse(httpUrl, setCookie)
                    if (parsed != null) {
                        val key = CookieKey(
                            domain = parsed.domain.lowercase(Locale.ROOT),
                            path = parsed.path,
                            name = parsed.name,
                        )
                        entries[key] = StoredCookie(
                            cookie = parsed,
                            expiresAt = parsed.expiresAt,
                            persistent = parsed.persistent,
                        )
                        changed = true
                    }
                }
            }

            if (changed) {
                persistLocked()
            }
        }
    }

    @JvmStatic
    fun resetMemoryForTest() {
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
            val key = CookieKey(
                domain = built.domain.lowercase(Locale.ROOT),
                path = built.path,
                name = built.name,
            )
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
