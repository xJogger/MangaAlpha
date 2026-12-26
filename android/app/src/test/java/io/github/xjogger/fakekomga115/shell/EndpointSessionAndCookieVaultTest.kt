package io.github.xjogger.fakekomga115.shell

import android.content.Context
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
}
