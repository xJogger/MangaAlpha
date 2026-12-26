package io.github.xjogger.fakekomga115.eink

import android.content.Context
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.updater.Ed25519Verifier
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/**
 * E-ink flavor minSdk 23 (Android 6.0) compatibility smoke test verifying the shared
 * `src/main` native e-ink bookshelf, API client, and flavor host bridge run cleanly on API 23.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [23])
class EinkApi23CompatibilityTest {
    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        PlatformCookieStore.clearAll()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.clearAll()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test
    fun standaloneEinkEditionRunsOnApi23WithoutStandardSwitchOrLocalServer() = runBlocking {
        assertTrue(BuildConfig.IS_EINK_EDITION)
        assertFalse(FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH)
        assertFalse(FlavorEinkHostBridge.isLocalEmbeddedMode(app))

        val server = LocalTestHttpServer { req ->
            if (req.path == "/admin/api/auth/status") {
                LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body(
                        """
                        {
                          "claimed": true,
                          "authenticated": true,
                          "userId": "u-api23",
                          "username": "eink23",
                          "capabilities": {
                            "eink_offload_v1": { "enabled": true, "version": 1, "pipeline_rev": 2 }
                          }
                        }
                        """.trimIndent(),
                    )
            } else {
                LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val api = EinkBookshelfApi(ServerOrigin.parse(server.url()), deviceId = "dev-23")
            val status = api.authStatus()
            assertTrue(status.authenticated)
            assertEquals("u-api23", status.userId)
            assertEquals(2, status.einkOffloadCapabilities?.pipelineRev)
        } finally {
            server.close()
        }

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            assertFalse(controller.get().isFinishing)
        }
    }

    @Test
    fun ed25519VerifierWorksPureJavaOnApi23() {
        assertTrue(Ed25519Verifier.hasTrustedProductionKeys())
        // RFC 8032 section 7.1 test vector 1 (empty message)
        val pubHex = "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"
        val sigHex =
            "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155" +
                "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"
        val pub = ByteArray(32) { i -> pubHex.substring(i * 2, i * 2 + 2).toInt(16).toByte() }
        val sig = ByteArray(64) { i -> sigHex.substring(i * 2, i * 2 + 2).toInt(16).toByte() }
        assertTrue(Ed25519Verifier.verify(pub, ByteArray(0), sig))
    }
}
