package io.github.xjogger.fakekomga115.updater

import android.content.Context
import android.content.IntentSender
import android.content.pm.PackageInstaller
import android.os.Looper
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.asResponseBody
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.OutputStream
import java.net.SocketTimeoutException
import java.nio.charset.StandardCharsets
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26])
class UpdaterRollbackDualFaultTest {
    private val textMedia = "text/plain; charset=utf-8".toMediaType()
    private val jsonMedia = "application/json; charset=utf-8".toMediaType()
    private val apkMedia = "application/vnd.android.package-archive".toMediaType()

    private lateinit var app: Context
    private lateinit var updatesDir: File

    @Before
    fun setUp() {
        app = RuntimeEnvironment.getApplication()
        GitHubApkUpdater.resetTestHooks()
        AutoUpdateChecker.resetForTest(app)
        UpdateInstaller.clearProtectedApk(app)
        updatesDir = File(app.cacheDir, UpdateInstaller.UPDATES_DIR_NAME)
        ensureWritableAndClean(updatesDir)
    }

    @After
    fun tearDown() {
        GitHubApkUpdater.resetTestHooks()
        AutoUpdateChecker.resetForTest(app)
        UpdateInstaller.clearProtectedApk(app)
        ensureWritableAndClean(updatesDir)
    }

    // -------------------------------------------------------------------------
    // Fault Scenario 1: Corrupt APK / SHA-256 / Ed25519 / Truncated stream
    // -------------------------------------------------------------------------

    @Test
    fun corruptedApkSha256FailureRejectsInstallCleansTempAndPreservesStableState() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = "authentic-v4.11.0-apk-payload-bytes".toByteArray(StandardCharsets.UTF_8)
        val corruptApk = "corrupted-v4.11.0-apk-payload-xxxxx".toByteArray(StandardCharsets.UTF_8)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)

        // Pre-existing stable protected APK must remain untouched when a newer download fails.
        assertTrue(updatesDir.isDirectory || updatesDir.mkdirs())
        val stableApk = File(updatesDir, "v4.10.0-$asset").apply {
            writeBytes("stable-v4.10.0-apk".toByteArray(StandardCharsets.UTF_8))
        }
        UpdateInstaller.markProtectedApk(app, stableApk)

        val requestCount = AtomicInteger(0)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            requestCount.incrementAndGet()
            when (request.url.toString()) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, fixture.textSigBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset" ->
                    binaryResponse(request, 200, apkMedia, corruptApk)
                else -> throw AssertionError("Must fail closed without extra requests or mirror fallback: ${request.url}")
            }
        })

        val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)
        try {
            GitHubApkUpdater.download(app, release, null, asset)
            fail("Expected ChecksumValidationException on corrupted APK bytes")
        } catch (expected: GitHubApkUpdater.ChecksumValidationException) {
            assertTrue(expected.message.orEmpty().contains("SHA-256"))
        }

        // Exact 3 requests (SHA256SUMS, SHA256SUMS.sig, APK); zero retry loop, zero mirror fallback.
        assertEquals(3, requestCount.get())
        // Temp .part cleaned, target v4.11.0 APK never created, protected stable APK preserved.
        assertZeroPartFiles()
        val targetApk = UpdateInstaller.expectedCachedApkFile(app, "v4.11.0", asset)
        assertNotNull(targetApk)
        assertFalse("Corrupted APK must never be promoted to target path", targetApk!!.exists())
        assertTrue("Previously protected stable APK must remain intact", stableApk.isFile)
        assertEquals(stableApk.canonicalPath, UpdateInstaller.getProtectedApk(app)?.canonicalPath)
    }

    @Test
    fun tamperedEd25519SignatureFailsClosedBeforeApkDownloadOnBothPrimaryAndMirror() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = "authentic-ed25519-protected-apk".toByteArray(StandardCharsets.UTF_8)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        val tamperedSig = flipLastHexChar(String(fixture.textSigBytes, StandardCharsets.UTF_8))
            .toByteArray(StandardCharsets.UTF_8)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)
        val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)

        // Subcase A: Tampered signature on GitHub primary -> never downloads APK or falls back to mirror.
        val primaryHits = AtomicInteger(0)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            primaryHits.incrementAndGet()
            when (request.url.toString()) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, tamperedSig)
                else -> throw AssertionError("Must never fetch APK or mirror after tampered primary sig: ${request.url}")
            }
        })
        try {
            GitHubApkUpdater.download(app, release, null, asset)
            fail("Expected VerificationException on tampered GitHub signature")
        } catch (expected: Ed25519Verifier.VerificationException) {
            assertEquals("signature_invalid", expected.reason)
        }
        assertEquals(2, primaryHits.get())
        assertZeroDirtyFilesInUpdatesDir()

        // Subcase B: GitHub 503 -> falls back to dl.malpha.cc -> tampered mirror signature fails closed before APK download.
        val mirrorHits = AtomicInteger(0)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            mirrorHits.incrementAndGet()
            val url = request.url.toString()
            when {
                url.startsWith("https://github.com/") ->
                    binaryResponse(request, 503, textMedia, "unavailable".toByteArray(StandardCharsets.UTF_8))
                url == "https://dl.malpha.cc/releases/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                url == "https://dl.malpha.cc/releases/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, tamperedSig)
                else -> throw AssertionError("Must never fetch mirror APK when Ed25519 signature fails: $url")
            }
        })
        try {
            GitHubApkUpdater.download(app, release, null, asset)
            fail("Expected VerificationException on tampered mirror signature")
        } catch (expected: Ed25519Verifier.VerificationException) {
            assertEquals("signature_invalid", expected.reason)
        }
        assertEquals(3, mirrorHits.get())
        assertZeroDirtyFilesInUpdatesDir()
    }

    @Test
    fun truncatedApkStreamRejectsInstallCleansTempAndNeverLoops() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = ByteArray(2048) { (it and 0xff).toByte() }
        val truncatedApk = goodApk.copyOf(512)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)

        val requestCount = AtomicInteger(0)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            requestCount.incrementAndGet()
            val url = request.url.toString()
            when (url) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS",
                "https://dl.malpha.cc/releases/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig",
                "https://dl.malpha.cc/releases/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, fixture.textSigBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset",
                "https://dl.malpha.cc/releases/v4.11.0/$asset" -> {
                    // Declare full 2048 Content-Length while body stream truncates at 512 bytes.
                    val buf = Buffer().write(truncatedApk)
                    Response.Builder()
                        .request(request)
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(buf.asResponseBody(apkMedia, goodApk.size.toLong()))
                        .build()
                }
                else -> throw AssertionError("Unexpected URL: $url")
            }
        })

        val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)
        try {
            GitHubApkUpdater.download(app, release, null, asset)
            fail("Expected IOException on truncated APK stream")
        } catch (expected: IOException) {
            assertTrue(expected.message.orEmpty().contains("不完整"))
        }

        // Exactly 3 GitHub requests + 3 mirror fallback requests, then clean failure (no loop).
        assertEquals(6, requestCount.get())
        assertZeroDirtyFilesInUpdatesDir()
    }

    // -------------------------------------------------------------------------
    // Fault Scenario 2: Secondary failure during cleanup / rename / install rollback
    // -------------------------------------------------------------------------

    @Test
    fun secondaryTempDeleteFailureDoesNotCrashOrLoopAndRecoversOnSubsequentRetry() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = "healthy-v4.11.0-apk-bytes-after-recovery".toByteArray(StandardCharsets.UTF_8)
        val corruptApk = "corrupted-v4.11.0-apk-bytes-fault-one".toByteArray(StandardCharsets.UTF_8)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)

        val serveCorrupt = AtomicBoolean(true)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            when (request.url.toString()) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, fixture.textSigBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset" ->
                    binaryResponse(request, 200, apkMedia, if (serveCorrupt.get()) corruptApk else goodApk)
                else -> throw AssertionError("Unexpected request: ${request.url}")
            }
        })

        // Subcase A: delete() returns false (simulated read-only dir); Subcase B: delete() throws SecurityException.
        for (throwSecurity in listOf(false, true)) {
            GitHubApkUpdater.setFileOpsForTest(object : GitHubApkUpdater.FileOps {
                override fun createTempFile(prefix: String, suffix: String, dir: File): File =
                    File.createTempFile(prefix, suffix, dir)

                override fun renameTo(src: File, dst: File): Boolean = src.renameTo(dst)

                override fun delete(file: File): Boolean {
                    if (throwSecurity) throw SecurityException("simulated secondary delete permission denial")
                    return false
                }
            })

            serveCorrupt.set(true)
            val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)
            try {
                GitHubApkUpdater.download(app, release, null, asset)
                fail("Expected primary ChecksumValidationException even when secondary delete fails")
            } catch (expected: GitHubApkUpdater.ChecksumValidationException) {
                assertTrue(expected.message.orEmpty().contains("SHA-256"))
            }

            // Undeletable .part is tracked for deferred cleanup without crashing or masking primary error.
            assertTrue("Expected failed temp delete to be queued for recovery sweep",
                GitHubApkUpdater.pendingOrphanTempCountForTest() >= 1)
            val targetApk = UpdateInstaller.expectedCachedApkFile(app, "v4.11.0", asset)!!
            assertFalse("Target APK must not exist after failed verification", targetApk.exists())

            // Filesystem recovers -> normal retry deletes the previously orphaned .part AND succeeds!
            GitHubApkUpdater.setFileOpsForTest(null)
            serveCorrupt.set(false)
            val downloaded = GitHubApkUpdater.download(app, release, null, asset)
            assertTrue(downloaded.isFile)
            assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256))
            assertEquals("Pending orphan .part files must be swept on healthy retry",
                0, GitHubApkUpdater.pendingOrphanTempCountForTest())
            assertZeroPartFiles()
            downloaded.delete()
        }
    }

    @Test
    fun secondaryRenameAndCleanupFailurePropagatesCleanErrorAndRecoversOnRetry() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = "verified-v4.11.0-apk-for-rename-fault".toByteArray(StandardCharsets.UTF_8)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)

        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            when (request.url.toString()) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, fixture.textSigBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset" ->
                    binaryResponse(request, 200, apkMedia, goodApk)
                else -> throw AssertionError("Unexpected request: ${request.url}")
            }
        })

        // Both renameTo(targetApk) and fallback delete/rename fail (dual fault on commit & cleanup).
        GitHubApkUpdater.setFileOpsForTest(object : GitHubApkUpdater.FileOps {
            override fun createTempFile(prefix: String, suffix: String, dir: File): File =
                File.createTempFile(prefix, suffix, dir)

            override fun renameTo(src: File, dst: File): Boolean = false
            override fun delete(file: File): Boolean = false
        })

        val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)
        try {
            GitHubApkUpdater.download(app, release, null, asset)
            fail("Expected IOException when rename and fallback both fail")
        } catch (expected: IOException) {
            assertTrue(expected.message.orEmpty().contains("落盘"))
        }
        assertEquals(2, GitHubApkUpdater.pendingOrphanTempCountForTest())
        assertNull("Failed download must never register a protected APK", UpdateInstaller.getProtectedApk(app))

        // Recovery: restore normal file ops -> next retry sweeps BOTH stuck temp files and succeeds!
        GitHubApkUpdater.setFileOpsForTest(null)
        val recovered = GitHubApkUpdater.download(app, release, null, asset)
        assertTrue(recovered.isFile)
        assertTrue(GitHubApkUpdater.matchesSha256(recovered, fixture.apkSha256))
        assertEquals(0, GitHubApkUpdater.pendingOrphanTempCountForTest())
        assertZeroPartFiles()
        // Only the verified target APK remains in updatesDir (fallback orphan .apk was swept too).
        val remaining = updatesDir.listFiles().orEmpty().map { it.name }
        assertEquals(listOf(recovered.name), remaining)
    }

    @Test
    fun readOnlyCacheDirFailsCleanlyWithoutCrashAndRecoversWhenWritable() {
        val asset = GitHubApkUpdater.defaultAssetName()
        val goodApk = "readonly-recovery-v4.11.0-apk".toByteArray(StandardCharsets.UTF_8)
        val fixture = buildSignedFixture("v4.11.0", asset, goodApk)
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys)

        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            when (request.url.toString()) {
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS" ->
                    binaryResponse(request, 200, textMedia, fixture.sumsBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS.sig" ->
                    binaryResponse(request, 200, textMedia, fixture.textSigBytes)
                "https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset" ->
                    binaryResponse(request, 200, apkMedia, goodApk)
                else -> throw AssertionError("Unexpected request: ${request.url}")
            }
        })

        assertTrue(updatesDir.isDirectory || updatesDir.mkdirs())
        val staleOld = File(updatesDir, "v4.9.0-$asset").apply {
            writeBytes("old".toByteArray(StandardCharsets.UTF_8))
            setLastModified(System.currentTimeMillis() - UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS - 60_000L)
        }
        val release = GitHubApkUpdater.releaseForTag("v4.11.0", "", goodApk.size.toLong(), asset)

        val locked = updatesDir.setWritable(false)
        // Only assert OS-enforced read-only rejection if the kernel enforces non-root permissions;
        // otherwise simulate read-only createTempFile via FileOps so root containers still test the path.
        val osEnforcesReadOnly = locked && try {
            val probe = File.createTempFile("ro-probe-", ".tmp", updatesDir)
            probe.delete()
            false
        } catch (_: IOException) {
            true
        }

        try {
            if (!osEnforcesReadOnly) {
                updatesDir.setWritable(true)
                GitHubApkUpdater.setFileOpsForTest(object : GitHubApkUpdater.FileOps {
                    override fun createTempFile(prefix: String, suffix: String, dir: File): File {
                        throw IOException("Read-only file system")
                    }

                    override fun renameTo(src: File, dst: File): Boolean = false
                    override fun delete(file: File): Boolean = false
                })
            }

            // Cleanup on read-only dir must never throw or crash.
            UpdateInstaller.cleanupStaleApks(app, null, UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS)

            try {
                GitHubApkUpdater.download(app, release, null, asset)
                fail("Expected IOException when updates cache directory is read-only")
            } catch (_: IOException) {
                // Clean, recoverable error.
            }
        } finally {
            updatesDir.setWritable(true)
            GitHubApkUpdater.setFileOpsForTest(null)
        }

        // Once writable again, retry cleans stale APK and downloads cleanly!
        val downloaded = GitHubApkUpdater.download(app, release, null, asset)
        assertTrue(downloaded.isFile)
        assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256))
        assertFalse("Stale APK should be swept once directory becomes writable", staleOld.exists())
        assertZeroPartFiles()
    }

    @Test
    fun packageInstallerSessionDualFaultAbandonsWithoutCrashAndRecoversOnNextInstall() {
        assertTrue(updatesDir.isDirectory || updatesDir.mkdirs())
        val apkFile = File(updatesDir, "v4.11.0-valid.apk").apply {
            writeBytes("valid-apk-stream-bytes".toByteArray(StandardCharsets.UTF_8))
        }

        // Case 1: openSession fails before Session object exists -> abandonSession(sessionId) MUST run.
        val abandonedIdsOpenFail = mutableListOf<Int>()
        try {
            UpdateInstaller.installApkWithClient(app, apkFile, object : UpdateInstaller.InstallSessionClient {
                override fun createSession(params: PackageInstaller.SessionParams): Int = 42
                override fun openSession(sessionId: Int): UpdateInstaller.InstallSessionHandle {
                    throw IOException("simulated openSession failure")
                }

                override fun abandonSession(sessionId: Int) {
                    abandonedIdsOpenFail.add(sessionId)
                }
            })
            fail("Expected IOException from openSession")
        } catch (expected: IOException) {
            assertTrue(expected.message.orEmpty().contains("openSession"))
        }
        assertEquals(listOf(42), abandonedIdsOpenFail)

        // Case 2: write fails (primary fault) AND session.abandon() + session.close() + abandonSession()
        // ALL throw secondary faults -> must NOT crash or mask primary IOException!
        val fallbackAbandonCalled = AtomicBoolean(false)
        val closeCalled = AtomicBoolean(false)
        try {
            UpdateInstaller.installApkWithClient(app, apkFile, object : UpdateInstaller.InstallSessionClient {
                override fun createSession(params: PackageInstaller.SessionParams): Int = 99
                override fun openSession(sessionId: Int): UpdateInstaller.InstallSessionHandle =
                    object : UpdateInstaller.InstallSessionHandle {
                        override fun openWrite(name: String, offsetBytes: Long, lengthBytes: Long): OutputStream =
                            object : OutputStream() {
                                override fun write(b: Int) {
                                    throw IOException("simulated corrupt write ENOSPC")
                                }

                                override fun write(b: ByteArray, off: Int, len: Int) {
                                    throw IOException("simulated corrupt write ENOSPC")
                                }
                            }

                        override fun fsync(out: OutputStream) {}
                        override fun commit(statusReceiver: IntentSender) {
                            fail("commit must never run after write failure")
                        }

                        override fun abandon() {
                            throw SecurityException("simulated secondary session.abandon failure")
                        }

                        override fun close() {
                            closeCalled.set(true)
                            throw IllegalStateException("simulated secondary session.close failure")
                        }
                    }

                override fun abandonSession(sessionId: Int) {
                    fallbackAbandonCalled.set(true)
                    throw SecurityException("simulated secondary installer.abandonSession failure")
                }
            })
            fail("Expected primary IOException to propagate intact")
        } catch (expected: IOException) {
            assertTrue(expected.message.orEmpty().contains("ENOSPC"))
        }
        assertTrue("Fallback installer.abandonSession must be attempted when session.abandon throws",
            fallbackAbandonCalled.get())
        assertTrue("session.close must still execute in finally", closeCalled.get())

        // Case 3: Subsequent healthy install succeeds cleanly after dual-fault recovery.
        val written = ByteArrayOutputStream()
        val committed = AtomicBoolean(false)
        UpdateInstaller.installApkWithClient(app, apkFile, object : UpdateInstaller.InstallSessionClient {
            override fun createSession(params: PackageInstaller.SessionParams): Int = 100
            override fun openSession(sessionId: Int): UpdateInstaller.InstallSessionHandle =
                object : UpdateInstaller.InstallSessionHandle {
                    override fun openWrite(name: String, offsetBytes: Long, lengthBytes: Long): OutputStream = written
                    override fun fsync(out: OutputStream) {}
                    override fun commit(statusReceiver: IntentSender) {
                        committed.set(true)
                    }

                    override fun abandon() {
                        fail("healthy install must not abandon")
                    }

                    override fun close() {}
                }

            override fun abandonSession(sessionId: Int) {
                fail("healthy install must not abandonSession")
            }
        })
        assertTrue(committed.get())
        assertEquals("valid-apk-stream-bytes", written.toString(StandardCharsets.UTF_8.name()))
    }

    @Test
    fun autoUpdateCheckerFailsCleanlyWithoutRetryLoopAndRecoversAfterBackoff() {
        val nowMs = AtomicLong(1_760_000_000_000L)
        AutoUpdateChecker.setClockForTest { nowMs.get() }
        AutoUpdateChecker.setConnectedOverrideForTest(true)
        AutoUpdateChecker.setMeteredOverrideForTest(false)
        AutoUpdateChecker.setInstalledVersionOverrideForTest("4.10.0")
        AutoUpdateChecker.setExecutorForTest { it.run() }

        val asset = GitHubApkUpdater.defaultAssetName()
        val failMode = AtomicBoolean(true)
        val networkCalls = AtomicInteger(0)
        GitHubApkUpdater.setHttpClientForTest(mockClient { request ->
            networkCalls.incrementAndGet()
            if (failMode.get()) {
                throw SocketTimeoutException("simulated outage")
            }
            when (request.url.toString()) {
                "https://malpha.cc/releases/latest.json" ->
                    binaryResponse(request, 200, jsonMedia, """{"tagName":"v4.11.0"}""".toByteArray(StandardCharsets.UTF_8))
                "https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.11.0" -> {
                    val body = """{"tag_name":"v4.11.0","body":"Recovered","assets":[
                        {"name":"$asset","size":4096,"browser_download_url":"https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/$asset"},
                        {"name":"SHA256SUMS","size":128,"browser_download_url":"https://github.com/xJogger/MangaAlpha/releases/download/v4.11.0/SHA256SUMS"}
                    ]}"""
                    binaryResponse(request, 200, jsonMedia, body.toByteArray(StandardCharsets.UTF_8))
                }
                else -> binaryResponse(request, 404, textMedia, ByteArray(0))
            }
        })

        // Trigger repeated check attempts while failing -> 6h backoff prevents infinite retry loop.
        AutoUpdateChecker.maybeCheckInBackground(app, null)
        shadowOf(Looper.getMainLooper()).idle()
        assertFalse("IN_FLIGHT lock must always be released on failure", AutoUpdateChecker.isInFlightForTest())
        val callsAfterFirstFail = networkCalls.get()
        assertTrue(callsAfterFirstFail > 0)

        for (i in 1..5) {
            nowMs.addAndGet(60_000L)
            AutoUpdateChecker.maybeCheckInBackground(app, null)
        }
        assertEquals("Failure backoff must block repeated retries inside 6h window",
            callsAfterFirstFail, networkCalls.get())
        assertNull(AutoUpdateChecker.getCachedAvailableVersion(app))

        // After 6h backoff expires and network recovers, auto-check succeeds cleanly!
        failMode.set(false)
        nowMs.addAndGet(AutoUpdateChecker.FAIL_BACKOFF_MS)
        var discovered: GitHubApkUpdater.Release? = null
        AutoUpdateChecker.maybeCheckInBackground(app) { discovered = it }
        shadowOf(Looper.getMainLooper()).idle()
        assertFalse(AutoUpdateChecker.isInFlightForTest())
        assertNotNull(discovered)
        assertEquals("v4.11.0", discovered!!.version)
        assertEquals("v4.11.0", AutoUpdateChecker.getCachedAvailableVersion(app))
    }

    // -------------------------------------------------------------------------
    // Test helpers
    // -------------------------------------------------------------------------

    private data class SignedFixture(
        val apkSha256: String,
        val sumsBytes: ByteArray,
        val textSigBytes: ByteArray,
        val trustedKeys: Map<String, String>,
    )

    private fun buildSignedFixture(tag: String, asset: String, apkBytes: ByteArray): SignedFixture {
        val golden = Ed25519VerifierTest.loadContractJson("ed25519_verification_vectors.golden.json")
        val syntheticKey = golden.getJSONObject("syntheticTestKey")
        val seed = Ed25519Verifier.decodeHex(syntheticKey.getString("seedHex"))
        val pubHex = syntheticKey.getString("publicKeyHex")

        val apkSha256 = Ed25519Verifier.sha256Hex(apkBytes)
        val sumsBytes = "$apkSha256  $asset\n".toByteArray(StandardCharsets.UTF_8)
        val sumsSha256 = Ed25519Verifier.sha256Hex(sumsBytes)
        val preimage = Ed25519Verifier.buildCanonicalPreimage(Ed25519Verifier.DEFAULT_REPO, tag, sumsBytes)
        val sigBytes = Ed25519VerifierTest.signWithSeed(seed, preimage)
        val sigHex = Ed25519Verifier.toLowerHex(sigBytes)

        val textEnv = "MA-REL-SIG-V1\n" +
            "KeyID: ${Ed25519Verifier.PRODUCTION_KEY_ID}\n" +
            "Repo: ${Ed25519Verifier.DEFAULT_REPO}\n" +
            "Tag: $tag\n" +
            "File: SHA256SUMS\n" +
            "SHA256: $sumsSha256\n" +
            "Sig: $sigHex\n"

        return SignedFixture(
            apkSha256 = apkSha256,
            sumsBytes = sumsBytes,
            textSigBytes = textEnv.toByteArray(StandardCharsets.UTF_8),
            trustedKeys = mapOf(Ed25519Verifier.PRODUCTION_KEY_ID to pubHex),
        )
    }

    private fun flipLastHexChar(textSig: String): String {
        val idx = textSig.lastIndexOf("Sig: ")
        assertTrue(idx >= 0)
        var end = textSig.indexOf('\n', idx)
        if (end < 0) end = textSig.length
        val replacement = if (textSig[end - 1] == '0') '1' else '0'
        return textSig.substring(0, end - 1) + replacement + textSig.substring(end)
    }

    private fun mockClient(handler: (Request) -> Response): OkHttpClient =
        OkHttpClient.Builder()
            .followRedirects(false)
            .followSslRedirects(false)
            .addInterceptor { chain -> handler(chain.request()) }
            .build()

    private fun binaryResponse(request: Request, code: Int, type: okhttp3.MediaType, body: ByteArray): Response =
        Response.Builder()
            .request(request)
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message(if (code == 200) "OK" else "ERR")
            .body(body.toResponseBody(type))
            .build()

    private fun assertZeroPartFiles() {
        if (!updatesDir.isDirectory) return
        for (f in updatesDir.listFiles().orEmpty()) {
            assertFalse("Leftover .part temp file found: ${f.name}", f.name.endsWith(".part"))
        }
    }

    private fun assertZeroDirtyFilesInUpdatesDir() {
        if (!updatesDir.isDirectory) return
        val files = updatesDir.listFiles().orEmpty()
        assertEquals("Expected 0 leftover files in updatesDir, found: ${files.map { it.name }}", 0, files.size)
    }

    private fun ensureWritableAndClean(dir: File) {
        if (!dir.exists()) return
        dir.setWritable(true)
        dir.listFiles().orEmpty().forEach { child ->
            child.setWritable(true)
            if (child.isDirectory) ensureWritableAndClean(child)
            child.delete()
        }
        dir.delete()
    }
}
