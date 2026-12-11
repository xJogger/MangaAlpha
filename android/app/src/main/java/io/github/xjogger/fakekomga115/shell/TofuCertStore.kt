package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.content.SharedPreferences
import org.json.JSONObject
import java.net.URI
import java.security.MessageDigest
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.Locale
import java.util.concurrent.locks.ReentrantReadWriteLock
import kotlin.concurrent.read
import kotlin.concurrent.write

/**
 * Thrown by [CompositeX509TrustManager] when a server certificate fails both system CA
 * and bundled ISRG Root X1/X2 verification, and either no TOFU fingerprint is pinned for
 * [originUrl] yet or the leaf certificate fingerprint changed ([fingerprintChanged] == true).
 */
class TofuCertificateUntrustedException(
    val originUrl: String,
    val sha256Hex: String,
    val subjectDn: String,
    val issuerDn: String,
    val notBeforeMs: Long,
    val notAfterMs: Long,
    val fingerprintChanged: Boolean,
    cause: Throwable? = null,
) : CertificateException(
    if (fingerprintChanged) {
        "服务器证书指纹已变更（$originUrl）"
    } else {
        "未受信任的服务器证书（$originUrl）"
    },
    cause,
) {
    fun formattedFingerprint(): String =
        sha256Hex.uppercase(Locale.ROOT).chunked(2).joinToString(":")

    companion object {
        @JvmStatic
        fun findInCauseChain(error: Throwable?): TofuCertificateUntrustedException? {
            var cursor = error
            var depth = 0
            while (cursor != null && depth < 16) {
                if (cursor is TofuCertificateUntrustedException) return cursor
                cursor = cursor.cause
                depth++
            }
            return null
        }
    }
}

/**
 * Per-origin TOFU (Trust On First Use) leaf certificate SHA-256 pin store.
 *
 * Maps canonical [ServerOrigin.url] (scheme + host + non-default port) to a lowercase
 * 64-char SHA-256 hex fingerprint. Backed by private [SharedPreferences] once [init] is
 * called, and degrades cleanly to in-memory storage in pure JVM unit tests.
 */
object TofuCertStore {
    private const val PREFS_NAME = "tofu_cert_store"
    private const val KEY_PINS_JSON = "pins_v1"

    private val lock = ReentrantReadWriteLock()
    private val pins = LinkedHashMap<String, String>()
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
            loadLocked(nextPrefs)
        }
    }

    @JvmStatic
    fun getPinnedFingerprint(originUrl: String?): String? {
        val key = normalizeOrigin(originUrl) ?: return null
        return lock.read { pins[key] }
    }

    @JvmStatic
    fun pin(originUrl: String, sha256Hex: String) {
        val key = normalizeOrigin(originUrl) ?: throw IllegalArgumentException("Invalid origin: $originUrl")
        val normalizedHash = normalizeSha256(sha256Hex)
            ?: throw IllegalArgumentException("Invalid SHA-256 fingerprint")
        lock.write {
            pins[key] = normalizedHash
            persistLocked()
        }
    }

    @JvmStatic
    fun unpin(originUrl: String?) {
        val key = normalizeOrigin(originUrl) ?: return
        lock.write {
            if (pins.remove(key) != null) {
                persistLocked()
            }
        }
    }

    @JvmStatic
    fun clearAll() {
        lock.write {
            pins.clear()
            prefs?.edit()?.remove(KEY_PINS_JSON)?.apply()
        }
    }

    @JvmStatic
    fun listPinned(): Map<String, String> = lock.read { LinkedHashMap(pins) }

    @JvmStatic
    fun sha256Hex(cert: X509Certificate): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(cert.encoded)
        val sb = StringBuilder(digest.size * 2)
        for (b in digest) {
            val v = b.toInt() and 0xFF
            sb.append(HEX_CHARS[v ushr 4])
            sb.append(HEX_CHARS[v and 0x0F])
        }
        return sb.toString()
    }

    @JvmStatic
    fun normalizeOrigin(rawUrl: String?): String? {
        val trimmed = rawUrl?.trim().orEmpty()
        if (trimmed.isEmpty()) return null
        return try {
            val uri = URI(trimmed)
            val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
            val host = uri.host ?: return null
            normalizeOrigin(scheme, host, uri.port)
        } catch (_: Exception) {
            null
        }
    }

    @JvmStatic
    fun normalizeOrigin(scheme: String, host: String, port: Int): String? {
        val normScheme = scheme.trim().lowercase(Locale.ROOT)
        if (normScheme != "https" && normScheme != "http") return null
        val normHost = host.trim().lowercase(Locale.ROOT)
        if (normHost.isEmpty() || normHost.contains('%')) return null
        val formattedHost = if (normHost.contains(':') && !normHost.startsWith("[")) {
            "[$normHost]"
        } else {
            normHost
        }
        if (port == 0 || port > 65535) return null
        val defaultPort = if (normScheme == "https") 443 else 80
        val portPart = if (port <= 0 || port == defaultPort) "" else ":$port"
        return "$normScheme://$formattedHost$portPart"
    }

    internal fun resetMemoryForTest() {
        lock.write {
            pins.clear()
            prefs = null
        }
    }

    private fun normalizeSha256(raw: String?): String? {
        if (raw == null) return null
        val cleaned = raw.trim().replace(":", "").lowercase(Locale.ROOT)
        if (cleaned.length != 64) return null
        for (c in cleaned) {
            val valid = (c in '0'..'9') || (c in 'a'..'f')
            if (!valid) return null
        }
        return cleaned
    }

    private fun loadLocked(storage: SharedPreferences) {
        pins.clear()
        val raw = storage.getString(KEY_PINS_JSON, null) ?: return
        val obj = runCatching { JSONObject(raw) }.getOrNull() ?: return
        val keys = obj.keys()
        while (keys.hasNext()) {
            val origin = keys.next()
            val normalizedOrigin = normalizeOrigin(origin) ?: continue
            val hash = normalizeSha256(obj.optString(origin, "")) ?: continue
            pins[normalizedOrigin] = hash
        }
    }

    private fun persistLocked() {
        val storage = prefs ?: return
        val obj = JSONObject()
        for ((origin, hash) in pins) {
            obj.put(origin, hash)
        }
        storage.edit().putString(KEY_PINS_JSON, obj.toString()).apply()
    }

    private val HEX_CHARS = charArrayOf(
        '0', '1', '2', '3', '4', '5', '6', '7',
        '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
    )
}
