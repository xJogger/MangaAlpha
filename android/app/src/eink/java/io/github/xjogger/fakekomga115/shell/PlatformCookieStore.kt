// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.shell

import android.content.Context

/**
 * Zero-WebView persistent cookie store for the standalone e-ink edition.
 * Delegates all RFC 6265 persistence and pruning to [SharedPrefsCookieVault].
 */
object PlatformCookieStore {
    @JvmStatic
    fun init(context: Context?) {
        SharedPrefsCookieVault.init(context)
    }

    @JvmStatic
    fun getCookieHeader(url: String?): String? = SharedPrefsCookieVault.getCookieHeader(url)

    @JvmStatic
    fun setCookie(url: String?, setCookieHeader: String?) {
        SharedPrefsCookieVault.setCookie(url, setCookieHeader)
    }

    @JvmStatic
    fun clearOrigin(origin: ServerOrigin?) {
        SharedPrefsCookieVault.clearOrigin(origin)
    }

    @JvmStatic
    fun clearAll() {
        SharedPrefsCookieVault.clearAll()
    }

    internal fun resetMemoryForTest() {
        SharedPrefsCookieVault.resetMemoryForTest()
    }
}
