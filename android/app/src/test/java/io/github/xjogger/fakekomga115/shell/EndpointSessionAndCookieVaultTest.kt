package io.github.xjogger.fakekomga115.shell

import android.content.Context
import okhttp3.Headers
import okhttp3.HttpUrl.Companion.toHttpUrl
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
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class EndpointSessionAndCookieVaultTest {
    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        PlatformCookieStore.clearAll()
        SharedPrefsCookieVault.resetMemoryForTest()
        SharedPrefsCookieVault.init(app)
        SharedPrefsCookieVault.clearAll()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.clearAll()
        SharedPrefsCookieVault.clearAll()
    }

    @Test
    fun endpointSessionResolvesUrlsAndEnforcesMobileGuardBoundary() {
        val localOrigin = ServerOrigin.parse("http://127.0.0.1:25601")
        val remoteOrigin = ServerOrigin.parse("https://manga.example.com")
        val local = EndpointSession.localEmbedded(localOrigin)
        val remote = EndpointSession.remote(remoteOrigin)

        assertTrue(local.isLocalEmbedded)
        assertFalse(remote.isLocalEmbedded)
        assertEquals("http://127.0.0.1:25601/api/v1/series", local.resolveUrl("/api/v1/series"))
        assertEquals("http://127.0.0.1:25601/api/v1/series", local.resolveUrl("api/v1/series"))
        assertEquals("http://127.0.0.1:25601", local.resolveUrl(""))
        assertEquals("https://manga.example.com/api/v1/books/1", remote.resolveUrl("https://manga.example.com/api/v1/books/1"))

        // acceptCookies allows fk115_mobile_guard ONLY for same-origin localEmbedded endpoints.
        val guardHeaders = mapOf(
            "Set-Cookie" to listOf(
                "${ServerHttp.GUARD}=tok-local; Path=/; HttpOnly",
                "fk115_session=sess-1; Path=/; HttpOnly",
            ),
        )
        ServerHttp.acceptCookies(remote, remote.resolveUrl("/login"), guardHeaders)
        val remoteCookies = ServerHttp.cookies(remote, remote.resolveUrl("/api/v1/series"))
        assertTrue(remoteCookies.contains("fk115_session=sess-1"))
        assertFalse("Remote endpoint must never accept or send fk115_mobile_guard", remoteCookies.contains(ServerHttp.GUARD))

        // Cross-origin URL on a localEmbedded endpoint must also reject fk115_mobile_guard.
        ServerHttp.acceptCookies(local, remote.resolveUrl("/login"), mapOf(
            "Set-Cookie" to listOf("${ServerHttp.GUARD}=tok-cross; Path=/; HttpOnly"),
        ))
        assertFalse(
            "Cross-origin acceptCookies must reject fk115_mobile_guard",
            ServerHttp.cookies(EndpointSession.localEmbedded(remoteOrigin), remote.resolveUrl("/api/v1/series"))
                .contains(ServerHttp.GUARD),
        )

        // Same-origin localEmbedded endpoint accepts and returns fk115_mobile_guard.
        ServerHttp.acceptCookies(local, local.resolveUrl("/login"), guardHeaders)
        val localCookies = ServerHttp.cookies(local, local.resolveUrl("/api/v1/series"))
        assertTrue(localCookies.contains("${ServerHttp.GUARD}=tok-local"))
        assertTrue(localCookies.contains("fk115_session=sess-1"))

        // Remote EndpointSession targeting same loopback origin still strips fk115_mobile_guard.
        val localAsRemote = ServerHttp.cookies(EndpointSession.remote(localOrigin), local.resolveUrl("/api/v1/series"))
        assertFalse(localAsRemote.contains(ServerHttp.GUARD))
        assertTrue(localAsRemote.contains("fk115_session=sess-1"))
    }

    @Test
    fun sharedPrefsCookieVaultReconcilesSessionsAndPreservesGuardAcrossRestart() {
        val origin = ServerOrigin.parse("https://nas.example.com")
        val url = origin.url.toHttpUrl()

        SharedPrefsCookieVault.setCookie(origin.url, "fk115_session=old-tok; Path=/; Secure; HttpOnly")
        SharedPrefsCookieVault.setCookie(origin.url, "KOMGA-SESSION=old-komga; Path=/; Secure; HttpOnly")
        SharedPrefsCookieVault.setCookie(origin.url, "${ServerHttp.GUARD}=guard-1; Path=/; HttpOnly")

        SharedPrefsCookieVault.reconcileOriginAuthCookies(
            httpUrl = url,
            activeWebViewCookies = mapOf("fk115_session" to "fresh-tok"),
            authCookieNames = setOf("fk115_session", "KOMGA-SESSION"),
            preservedCookieNames = setOf(ServerHttp.GUARD),
        )

        // Reload from SharedPreferences to verify persisted state.
        SharedPrefsCookieVault.resetMemoryForTest()
        val reloaded = SharedPrefsCookieVault.init(app)
        assertEquals(2, reloaded.size)
        val header = SharedPrefsCookieVault.getCookieHeader(origin.url + "/api/v1/series")
        assertNotNull(header)
        assertTrue(header!!.contains("fk115_session=fresh-tok"))
        assertTrue(header.contains("${ServerHttp.GUARD}=guard-1"))
        assertFalse(header.contains("old-tok"))
        assertFalse(header.contains("KOMGA-SESSION"))

        val removed = SharedPrefsCookieVault.clearOrigin(origin)
        assertTrue(removed.contains("fk115_session"))
        assertTrue(removed.contains(ServerHttp.GUARD))
        assertNull(SharedPrefsCookieVault.getCookieHeader(origin.url + "/api/v1/series"))
    }

    @Test
    fun acceptCookiesPreservesRfc6265NetworkOrderOnDuplicateSetCookieHeaders() {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val remote = EndpointSession.remote(origin)
        val loginUrl = remote.resolveUrl("/admin/api/auth/login")
        val logoutUrl = remote.resolveUrl("/admin/api/auth/logout")
        val apiUrl = remote.resolveUrl("/api/v1/series")

        // Pre-seed stale session cookie, then receive gateway clear (Max-Age=0) followed by fresh login token.
        PlatformCookieStore.setCookie(loginUrl, "fk115_session=stale-tok; Path=/; HttpOnly")
        val loginHeaders = Headers.Builder()
            .add("Set-Cookie", "fk115_session=; Path=/; Max-Age=0; HttpOnly")
            .add("Set-Cookie", "fk115_session=fresh-login-tok; Path=/; HttpOnly")
            .build()
            .toMultimap()
        ServerHttp.acceptCookies(remote, loginUrl, loginHeaders)

        val afterLogin = ServerHttp.cookies(remote, apiUrl)
        assertTrue("Later fresh login cookie must win in wire order, got: $afterLogin", afterLogin.contains("fk115_session=fresh-login-tok"))
        assertFalse(afterLogin.contains("stale-tok"))

        // Reverse sequence: old value followed by Max-Age=0 logout clear must remove session completely.
        val logoutHeaders = Headers.Builder()
            .add("Set-Cookie", "fk115_session=fresh-login-tok; Path=/; HttpOnly")
            .add("Set-Cookie", "fk115_session=; Path=/; Max-Age=0; HttpOnly")
            .build()
            .toMultimap()
        ServerHttp.acceptCookies(remote, logoutUrl, logoutHeaders)

        val afterLogout = ServerHttp.cookies(remote, apiUrl)
        assertFalse("Later Max-Age=0 cookie must clear session in wire order, got: $afterLogout", afterLogout.contains("fk115_session"))

        // Null header value list or null entry from Java callers must be safely ignored.
        ServerHttp.acceptCookies(remote, loginUrl, java.util.Collections.singletonMap("Set-Cookie", null))
        ServerHttp.acceptCookies(
            remote,
            loginUrl,
            mapOf("Set-Cookie" to java.util.Arrays.asList(null, "fk115_session=after-null; Path=/; HttpOnly")),
        )
        assertTrue(ServerHttp.cookies(remote, apiUrl).contains("fk115_session=after-null"))
    }
}
