package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.os.Build;

import io.github.xjogger.fakekomga115.BuildConfig;

import org.json.JSONObject;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.io.BufferedReader;
import java.io.File;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.InterruptedIOException;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.SocketTimeoutException;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

import okhttp3.Interceptor;
import okhttp3.MediaType;
import okhttp3.OkHttpClient;
import okhttp3.Protocol;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {26})
public class GitHubApkUpdaterTest {
    private static final MediaType JSON_MEDIA = MediaType.get("application/json; charset=utf-8");
    private static final MediaType TEXT_MEDIA = MediaType.get("text/plain; charset=utf-8");

    private Context app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        GitHubApkUpdater.resetTestHooks();
    }

    @After
    public void tearDown() {
        GitHubApkUpdater.resetTestHooks();
    }

    @Test
    public void tier1MirrorAlreadyUpToDateMakesZeroGitHubRequestsAndUsesPrivacyFreeUserAgent() throws Exception {
        List<Request> seen = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            seen.add(request);
            if ("https://malpha.cc/releases/latest.json".equals(request.url().toString())) {
                return response(request, 200, JSON_MEDIA,
                        "{\"tagName\":\"v4.6.0\",\"htmlUrl\":\"https://github.com/xJogger/MangaAlpha/releases/tag/v4.6.0\"}");
            }
            fail("Unexpected request when already up to date: " + request.url());
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest(GitHubApkUpdater.defaultAssetName(), "4.6.0");
        assertEquals("v4.6.0", release.version);
        assertEquals("", release.notes);
        assertEquals(0L, release.apkSize);
        assertNull(release.apk);
        assertNull(release.checksums);
        assertEquals(1, seen.size());

        String ua = seen.get(0).header("User-Agent");
        String expectedFlavor = BuildConfig.FLAVOR != null && !BuildConfig.FLAVOR.isEmpty()
                ? BuildConfig.FLAVOR
                : (BuildConfig.IS_EINK_EDITION ? "eink" : "standard");
        assertEquals("MangaAlpha-Android/4.6.0 (" + expectedFlavor + "; API " + Build.VERSION.SDK_INT + ")", ua);
        assertFalse(ua.contains(Build.MODEL == null ? "___none___" : Build.MODEL));
    }

    @Test
    public void tier1MirrorNewerVersionEnrichesViaGitHubTagApi() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0".equals(url)) {
                return response(request, 200, JSON_MEDIA, githubReleaseJson("v4.7.0", "Release notes 4.7.0", asset, 12_345_678L));
            }
            return response(request, 404, TEXT_MEDIA, "not found");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.0", release.version);
        assertEquals("Release notes 4.7.0", release.notes);
        assertEquals(12_345_678L, release.apkSize);
        assertEquals(URI.create("https://github.com/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset), release.apk);
        assertEquals(URI.create("https://github.com/xJogger/MangaAlpha/releases/download/v4.7.0/SHA256SUMS"), release.checksums);
        assertEquals(2, urls.size());
        assertEquals("https://malpha.cc/releases/latest.json", urls.get(0));
        assertEquals("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0", urls.get(1));
    }

    @Test
    public void tier1MirrorNewerVersionDegradesToGitHubDownloadUrlsWhenTagApiRateLimited() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0".equals(url)) {
                return response(request, 403, JSON_MEDIA, "{\"message\":\"API rate limit exceeded\"}");
            }
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.0", release.version);
        assertEquals(GitHubApkUpdater.FALLBACK_NOTES_NOTICE, release.notes);
        assertEquals(0L, release.apkSize);
        assertNotNull(release.apk);
        assertNotNull(release.checksums);
        assertEquals("github.com", release.apk.getHost());
        assertEquals("github.com", release.checksums.getHost());
        assertEquals("/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset, release.apk.getPath());
        assertEquals("/xJogger/MangaAlpha/releases/download/v4.7.0/SHA256SUMS", release.checksums.getPath());
        assertEquals(2, urls.size());
    }

    @Test
    public void latestNoArgsKeepsBackwardCompatibilityWhenInstalledVersionEmpty() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.5.2\"}");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.5.2".equals(url)) {
                return response(request, 200, JSON_MEDIA, githubReleaseJson("v4.5.2", "Notes", asset, 9876L));
            }
            return response(request, 404, TEXT_MEDIA, "not found");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest();
        assertEquals("v4.5.2", release.version);
        assertEquals(9876L, release.apkSize);
        assertNotNull(release.apk);
        assertNotNull(release.checksums);
    }

    @Test
    public void tier1FailureFallsBackToTier2GitHubApi() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 503, TEXT_MEDIA, "unavailable");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest".equals(url)) {
                return response(request, 200, JSON_MEDIA, githubReleaseJson("v4.7.1", "Tier 2 notes", asset, 4321L));
            }
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.1", release.version);
        assertEquals("Tier 2 notes", release.notes);
        assertEquals(4321L, release.apkSize);
        assertEquals(2, urls.size());
        assertEquals("https://malpha.cc/releases/latest.json", urls.get(0));
        assertEquals("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest", urls.get(1));
    }

    @Test
    public void tier1AndTier2FailureFallsBackToTier3GitHubWeb302Redirect() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 502, TEXT_MEDIA, "bad gateway");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest".equals(url)) {
                return response(request, 429, JSON_MEDIA, "{\"message\":\"rate limited\"}");
            }
            if ("https://github.com/xJogger/MangaAlpha/releases/latest".equals(url)) {
                return new Response.Builder()
                        .request(request)
                        .protocol(Protocol.HTTP_1_1)
                        .code(302)
                        .message("Found")
                        .header("Location", "https://github.com/xJogger/MangaAlpha/releases/tag/v4.7.2")
                        .body(ResponseBody.create("", TEXT_MEDIA))
                        .build();
            }
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release newerRelease = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.2", newerRelease.version);
        assertEquals(GitHubApkUpdater.FALLBACK_NOTES_NOTICE, newerRelease.notes);
        assertEquals(URI.create("https://github.com/xJogger/MangaAlpha/releases/download/v4.7.2/" + asset), newerRelease.apk);
        assertEquals(URI.create("https://github.com/xJogger/MangaAlpha/releases/download/v4.7.2/SHA256SUMS"), newerRelease.checksums);
        assertEquals(3, urls.size());

        // When already up-to-date on Tier 3, apk/checksums stay null.
        GitHubApkUpdater.Release currentRelease = GitHubApkUpdater.latest(asset, "4.7.2");
        assertEquals("v4.7.2", currentRelease.version);
        assertNull(currentRelease.apk);
        assertNull(currentRelease.checksums);
    }

    @Test
    public void downloadStrictlyLocksGitHubHostsAndRejectsMalphaCc() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();

        // 1. releaseAsset must reject malpha.cc for both APK and SHA256SUMS.
        try {
            GitHubApkUpdater.releaseAsset("https://malpha.cc/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset, "v4.7.0", asset);
            fail("releaseAsset must reject malpha.cc host");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("无效"));
        }

        // 2. download() must reject a Release manually pointing at malpha.cc before touching network.
        GitHubApkUpdater.Release spoofed = new GitHubApkUpdater.Release(
                "v4.7.0",
                "",
                100L,
                URI.create("https://malpha.cc/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset),
                URI.create("https://malpha.cc/xJogger/MangaAlpha/releases/download/v4.7.0/SHA256SUMS")
        );
        try {
            GitHubApkUpdater.download(app, spoofed, null, asset);
            fail("download must reject non-GitHub URIs");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("无效"));
        }

        // 3. Redirect from github.com to malpha.cc during asset fetch must be blocked.
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> new Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(302)
                .message("Found")
                .header("Location", "https://malpha.cc/releases/" + asset)
                .body(ResponseBody.create("", TEXT_MEDIA))
                .build()));
        GitHubApkUpdater.Release legit = GitHubApkUpdater.releaseForTag("v4.7.0", "", 100L, asset);
        try {
            GitHubApkUpdater.download(app, legit, null, asset);
            fail("assetRequest must reject redirects to malpha.cc");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("重定向无效"));
        }
    }

    @Test
    public void mirrorTestHookOverridesUrlAndRejectsUnofficialTag() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setMirrorLatestUrlForTest("https://malpha.cc/releases/custom-latest.json");
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/custom-latest.json".equals(url)) {
                // Prerelease tag in mirror must be rejected and fall back to Tier 2.
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.8.0-rc1\"}");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest".equals(url)) {
                return response(request, 200, JSON_MEDIA, githubReleaseJson("v4.7.5", "Stable", asset, 555L));
            }
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release release = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.5", release.version);
        assertEquals("https://malpha.cc/releases/custom-latest.json", urls.get(0));
        assertEquals("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest", urls.get(1));
    }

    @Test
    public void shouldDegradeTagApiErrorClassifiesTransientVsAuthoritativeAndInterrupts() {
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(403, "GitHub HTTP 403")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(429, "GitHub HTTP 429")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(500, "GitHub HTTP 500")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(502, "GitHub HTTP 502")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(503, "GitHub HTTP 503")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new SocketTimeoutException("read timed out")));
        assertTrue(GitHubApkUpdater.shouldDegradeTagApiError(new IOException("connection reset")));

        assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(null));
        assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(new InterruptedIOException("canceled")));
        assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.HttpStatusException(404, "GitHub HTTP 404")));
        assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.AuthoritativeReleaseRejectionException("draft")));
        assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(new GitHubApkUpdater.UntrustedUpdateUrlException("untrusted")));

        Thread.currentThread().interrupt();
        try {
            assertFalse(GitHubApkUpdater.shouldDegradeTagApiError(new IOException("any io")));
        } finally {
            Thread.interrupted(); // clear interrupt flag
        }
    }

    @Test
    public void tier1TagApiAuthoritativeRejectionsFallBackToTier2WithoutSynthesizingLinks() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        String[][] cases = new String[][]{
                {"http_404", "404", "{\"message\":\"Not Found\"}"},
                {"draft", "200", "{\"tag_name\":\"v4.7.0\",\"draft\":true,\"prerelease\":false,\"assets\":[]}"},
                {"prerelease", "200", "{\"tag_name\":\"v4.7.0\",\"draft\":false,\"prerelease\":true,\"assets\":[]}"},
                {"tag_mismatch", "200", "{\"tag_name\":\"v4.6.9\",\"draft\":false,\"prerelease\":false,\"assets\":[]}"},
        };

        for (String[] tc : cases) {
            final int status = Integer.parseInt(tc[1]);
            final String body = tc[2];
            List<String> urls = new ArrayList<>();
            GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
                String url = request.url().toString();
                urls.add(url);
                if ("https://malpha.cc/releases/latest.json".equals(url)) {
                    return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
                }
                if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0".equals(url)) {
                    return response(request, status, JSON_MEDIA, body);
                }
                if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest".equals(url)) {
                    return response(request, 200, JSON_MEDIA, githubReleaseJson("v4.6.8", "Tier 2 stable", asset, 7777L));
                }
                return response(request, 500, TEXT_MEDIA, "unexpected");
            }));

            GitHubApkUpdater.Release release = GitHubApkUpdater.latest(asset, "4.6.0");
            assertEquals(tc[0] + " must fall back to Tier 2 release", "v4.6.8", release.version);
            assertEquals("Tier 2 stable", release.notes);
            assertEquals(7777L, release.apkSize);
            assertEquals(3, urls.size());
            assertEquals("https://malpha.cc/releases/latest.json", urls.get(0));
            assertEquals("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0", urls.get(1));
            assertEquals("https://api.github.com/repos/xJogger/MangaAlpha/releases/latest", urls.get(2));
        }
    }

    @Test
    public void tier1TagApiUntrustedAssetHostFailsClosedImmediatelyWithoutFallback() {
        String asset = GitHubApkUpdater.defaultAssetName();
        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
            }
            if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0".equals(url)) {
                String evilJson = "{"
                        + "\"tag_name\":\"v4.7.0\",\"draft\":false,\"prerelease\":false,"
                        + "\"assets\":[{"
                        + "\"name\":\"" + asset + "\",\"size\":1024,"
                        + "\"browser_download_url\":\"https://malpha.cc/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset + "\""
                        + "}]}";
                return response(request, 200, JSON_MEDIA, evilJson);
            }
            fail("Must fail closed without calling Tier 2/3 on untrusted asset host: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        try {
            GitHubApkUpdater.latest(asset, "4.6.0");
            fail("Expected fail-closed IOException for non-GitHub asset URL");
        } catch (Exception expected) {
            assertTrue(expected instanceof GitHubApkUpdater.UntrustedUpdateUrlException);
        }
        assertEquals(2, urls.size());
    }

    @Test
    public void tier1TagApiInterruptedThrowsImmediatelyWhileSocketTimeoutDegrades() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();

        // 1. InterruptedIOException (non-timeout) must NOT be swallowed or fall back to Tier 2/3.
        List<String> interruptedUrls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            interruptedUrls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
            }
            throw new InterruptedIOException("call canceled");
        }));
        try {
            GitHubApkUpdater.latest(asset, "4.6.0");
            fail("Expected InterruptedIOException to propagate immediately");
        } catch (InterruptedIOException expected) {
            assertTrue(expected.getMessage().contains("canceled"));
        }
        assertEquals(2, interruptedUrls.size());

        // 2. SocketTimeoutException is a network timeout (NOT an interrupt) and must degrade cleanly.
        List<String> timeoutUrls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            timeoutUrls.add(url);
            if ("https://malpha.cc/releases/latest.json".equals(url)) {
                return response(request, 200, JSON_MEDIA, "{\"tagName\":\"v4.7.0\"}");
            }
            throw new SocketTimeoutException("read timed out");
        }));
        GitHubApkUpdater.Release degraded = GitHubApkUpdater.latest(asset, "4.6.0");
        assertEquals("v4.7.0", degraded.version);
        assertEquals(GitHubApkUpdater.FALLBACK_NOTES_NOTICE, degraded.notes);
        assertNotNull(degraded.apk);
        assertNotNull(degraded.checksums);
        assertEquals(2, timeoutUrls.size());
    }

    @Test
    public void userAgentTruncatesLongVersionAndDiscoveryClientUses12SecondReadTimeout() {
        StringBuilder longVer = new StringBuilder("4.6.0-");
        for (int i = 0; i < 100; i++) {
            longVer.append('a');
        }
        String ua = GitHubApkUpdater.userAgent(longVer.toString());
        assertTrue(ua.startsWith("MangaAlpha-Android/"));
        int slashIdx = ua.indexOf('/');
        int spaceIdx = ua.indexOf(' ', slashIdx);
        String verPart = ua.substring(slashIdx + 1, spaceIdx);
        assertEquals(64, verPart.length());

        GitHubApkUpdater.setHttpClientForTest(null);
        assertEquals(12_000, GitHubApkUpdater.discoveryHttpClient().readTimeoutMillis());
        assertEquals(60_000, GitHubApkUpdater.httpClient().readTimeoutMillis());
        OkHttpClient manifestClient = GitHubApkUpdater.manifestHttpClient();
        assertEquals(8_000, manifestClient.connectTimeoutMillis());
        assertEquals(12_000, manifestClient.readTimeoutMillis());
        assertEquals(25_000, manifestClient.callTimeoutMillis());
        assertTrue(
                "Manifest callTimeout must strictly exceed connect + read timeout",
                manifestClient.connectTimeoutMillis() + manifestClient.readTimeoutMillis()
                        < manifestClient.callTimeoutMillis()
        );
    }

    @Test
    public void githubPrimaryWithValidSignatureSucceedsWithoutTouchingMirror() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        byte[] apkBytes = "valid-github-primary-apk-payload".getBytes(StandardCharsets.UTF_8);
        SignedFixture fixture = buildSignedFixture("v4.10.0", asset, apkBytes);
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys);
        clearUpdatesDir();

        List<String> urls = new ArrayList<>();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            urls.add(url);
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/SHA256SUMS.sig")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.textSigEnvelopeBytes);
            }
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/" + asset)) {
                return binaryResponse(request, 200, MediaType.get("application/vnd.android.package-archive"), apkBytes);
            }
            fail("Unexpected request (must stay on Domain 2 GitHub): " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));

        GitHubApkUpdater.Release rel = GitHubApkUpdater.releaseForTag("v4.10.0", "", apkBytes.length, asset);
        File downloaded = GitHubApkUpdater.download(app, rel, null, asset);
        assertTrue(downloaded.isFile());
        assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256));
        assertEquals(3, urls.size());
        for (String u : urls) {
            assertFalse("Must not touch dl.malpha.cc when GitHub succeeds", u.contains("dl.malpha.cc"));
        }
        assertZeroPartFilesInUpdatesDir();
    }

    @Test
    public void githubPrimaryLegacy404SigDegradesToHttpsSha256SumsWhileTamperedSigFailsClosed() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        byte[] apkBytes = "legacy-github-apk-payload".getBytes(StandardCharsets.UTF_8);
        SignedFixture fixture = buildSignedFixture("v4.8.0", asset, apkBytes);
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys);
        clearUpdatesDir();

        // 1. Historical GitHub release returning 404 for SHA256SUMS.sig degrades to GitHub HTTPS SHA256SUMS.
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.8.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.8.0/SHA256SUMS.sig")) {
                return response(request, 404, TEXT_MEDIA, "not found");
            }
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.8.0/" + asset)) {
                return binaryResponse(request, 200, MediaType.get("application/vnd.android.package-archive"), apkBytes);
            }
            fail("Unexpected request: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        GitHubApkUpdater.Release legacyRel = GitHubApkUpdater.releaseForTag("v4.8.0", "", apkBytes.length, asset);
        File downloaded = GitHubApkUpdater.download(app, legacyRel, null, asset);
        assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256));

        // 2. Tampered 200 SHA256SUMS.sig on GitHub must fail closed immediately without touching dl.malpha.cc.
        clearUpdatesDir();
        List<String> tamperUrls = new ArrayList<>();
        String badSigEnvelope = flipLastHexCharInTextSig(new String(fixture.textSigEnvelopeBytes, StandardCharsets.UTF_8));
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            tamperUrls.add(url);
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.8.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://github.com/xJogger/MangaAlpha/releases/download/v4.8.0/SHA256SUMS.sig")) {
                return response(request, 200, TEXT_MEDIA, badSigEnvelope);
            }
            fail("Must fail closed on tampered GitHub signature without touching: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        try {
            GitHubApkUpdater.download(app, legacyRel, null, asset);
            fail("Expected VerificationException on tampered GitHub SHA256SUMS.sig");
        } catch (Ed25519Verifier.VerificationException expected) {
            assertEquals("signature_invalid", expected.reason);
        }
        assertEquals(2, tamperUrls.size());
        assertZeroPartFilesInUpdatesDir();
    }

    @Test
    public void githubFailureFallsBackToDlMalphaCcWithValidTextAndJsonEnvelopes() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        byte[] apkBytes = "signed-dl-malpha-cc-apk-bytes-v4100".getBytes(StandardCharsets.UTF_8);
        SignedFixture fixture = buildSignedFixture("v4.10.0", asset, apkBytes);
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys);

        byte[][] envelopes = new byte[][]{fixture.textSigEnvelopeBytes, fixture.jsonSigEnvelopeBytes};
        for (int i = 0; i < envelopes.length; i++) {
            final int attemptIdx = i;
            final byte[] sigEnvelope = envelopes[i];
            clearUpdatesDir();
            List<String> seenUrls = new ArrayList<>();
            GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
                String url = request.url().toString();
                seenUrls.add(url);
                if (url.startsWith("https://github.com/")) {
                    if (attemptIdx == 0) {
                        throw new SocketTimeoutException("GitHub timed out");
                    }
                    return response(request, 503, TEXT_MEDIA, "service unavailable");
                }
                if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                    return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
                }
                if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                    return binaryResponse(request, 200, TEXT_MEDIA, sigEnvelope);
                }
                if (url.equals("https://dl.malpha.cc/releases/v4.10.0/" + asset)) {
                    return binaryResponse(request, 200, MediaType.get("application/vnd.android.package-archive"), apkBytes);
                }
                fail("Unexpected URL: " + url);
                return response(request, 404, TEXT_MEDIA, "not found");
            }));

            GitHubApkUpdater.Release rel = GitHubApkUpdater.releaseForTag("v4.10.0", "", apkBytes.length, asset);
            File downloaded = GitHubApkUpdater.download(app, rel, null, asset);
            assertTrue(downloaded.isFile());
            assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256));
            assertEquals("https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/SHA256SUMS", seenUrls.get(0));
            assertEquals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS", seenUrls.get(1));
            assertEquals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig", seenUrls.get(2));
            assertEquals("https://dl.malpha.cc/releases/v4.10.0/" + asset, seenUrls.get(3));
            assertZeroPartFilesInUpdatesDir();
        }
    }

    @Test
    public void dlMalphaCcRejectsMissingSigTamperedSigTamperedSumsReplayTamperedApkOversizeAndBadRedirect() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        byte[] apkBytes = "authentic-v4100-apk-bytes".getBytes(StandardCharsets.UTF_8);
        SignedFixture fixture = buildSignedFixture("v4.10.0", asset, apkBytes);
        SignedFixture oldV490 = buildSignedFixture("v4.9.0", asset, apkBytes);
        GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys);
        GitHubApkUpdater.Release rel = GitHubApkUpdater.releaseForTag("v4.10.0", "", apkBytes.length, asset);

        // 1. Missing SHA256SUMS.sig (404) on dl.malpha.cc MUST fail closed (never unsigned fallback).
        clearUpdatesDir();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return response(request, 404, TEXT_MEDIA, "not found");
            }
            fail("Must never fetch APK when SHA256SUMS.sig is missing on dl.malpha.cc: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("dl.malpha.cc missing SHA256SUMS.sig must fail closed");
        } catch (GitHubApkUpdater.HttpStatusException expected) {
            assertEquals(404, expected.statusCode);
        }
        assertZeroFilesInUpdatesDir();

        // 2. Tampered SHA256SUMS.sig (1-bit flip) MUST fail closed before downloading APK.
        clearUpdatesDir();
        String tamperedSig = flipLastHexCharInTextSig(new String(fixture.textSigEnvelopeBytes, StandardCharsets.UTF_8));
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return response(request, 200, TEXT_MEDIA, tamperedSig);
            }
            fail("Must never fetch APK when signature fails: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Tampered .sig must fail closed");
        } catch (Ed25519Verifier.VerificationException expected) {
            assertEquals("signature_invalid", expected.reason);
        }
        assertZeroFilesInUpdatesDir();

        // 3. Tampered SHA256SUMS (1 byte altered) MUST fail closed.
        clearUpdatesDir();
        byte[] tamperedSums = fixture.sumsBytes.clone();
        tamperedSums[0] = (byte) (tamperedSums[0] == 'a' ? 'b' : 'a');
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, tamperedSums);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.textSigEnvelopeBytes);
            }
            fail("Must never fetch APK when SHA256SUMS was tampered: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Tampered SHA256SUMS must fail closed");
        } catch (Ed25519Verifier.VerificationException expected) {
            assertEquals("sha256_mismatch", expected.reason);
        }
        assertZeroFilesInUpdatesDir();

        // 4. Genuine v4.9.0 signed manifest replayed at v4.10.0 URL MUST fail closed.
        clearUpdatesDir();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, oldV490.sumsBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return binaryResponse(request, 200, TEXT_MEDIA, oldV490.textSigEnvelopeBytes);
            }
            fail("Must never fetch APK on version downgrade replay: " + url);
            return response(request, 500, TEXT_MEDIA, "unexpected");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Version downgrade replay must fail closed");
        } catch (Ed25519Verifier.VerificationException expected) {
            assertEquals("tag_mismatch", expected.reason);
        }
        assertZeroFilesInUpdatesDir();

        // 5. Tampered APK bytes after valid signature MUST fail SHA-256 check and delete .part temp file.
        clearUpdatesDir();
        byte[] evilApk = "tampered-evil-apk-bytes-xx".getBytes(StandardCharsets.UTF_8);
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.textSigEnvelopeBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/" + asset)) {
                return binaryResponse(request, 200, MediaType.get("application/vnd.android.package-archive"), evilApk);
            }
            return response(request, 404, TEXT_MEDIA, "not found");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Tampered APK bytes must fail SHA-256 verification");
        } catch (GitHubApkUpdater.ChecksumValidationException expected) {
            assertTrue(expected.getMessage().contains("SHA-256"));
        }
        assertZeroFilesInUpdatesDir();

        // 6. Oversize APK (> 160 MiB DL-1 cap) MUST fail closed and delete .part temp file.
        clearUpdatesDir();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.sumsBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig")) {
                return binaryResponse(request, 200, TEXT_MEDIA, fixture.textSigEnvelopeBytes);
            }
            if (url.equals("https://dl.malpha.cc/releases/v4.10.0/" + asset)) {
                return new Response.Builder()
                        .request(request)
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(ResponseBody.create(
                                MediaType.get("application/vnd.android.package-archive"),
                                GitHubApkUpdater.MAX_SIGNED_MIRROR_APK_BYTES + 1L,
                                new okio.Buffer()))
                        .build();
            }
            return response(request, 404, TEXT_MEDIA, "not found");
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Oversize (> 160 MiB) mirror APK must fail closed");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("大小上限"));
        }
        assertZeroFilesInUpdatesDir();

        // 7. Redirect from dl.malpha.cc to bare malpha.cc or evil host MUST fail closed.
        clearUpdatesDir();
        GitHubApkUpdater.setHttpClientForTest(mockClient(request -> {
            String url = request.url().toString();
            if (url.startsWith("https://github.com/")) throw new SocketTimeoutException("gh blocked");
            return new Response.Builder()
                    .request(request)
                    .protocol(Protocol.HTTP_1_1)
                    .code(302)
                    .message("Found")
                    .header("Location", "https://malpha.cc/releases/v4.10.0/SHA256SUMS")
                    .body(ResponseBody.create("", TEXT_MEDIA))
                    .build();
        }));
        try {
            GitHubApkUpdater.download(app, rel, null, asset);
            fail("Redirect from dl.malpha.cc to bare malpha.cc must fail closed");
        } catch (GitHubApkUpdater.UntrustedUpdateUrlException expected) {
            assertTrue(expected.getMessage().contains("重定向无效"));
        }
        assertZeroFilesInUpdatesDir();
    }

    @Test
    public void signedMirrorUriValidationEnforcesDomain3IsolationAndDl1Allowlist() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        URI validApk = GitHubApkUpdater.signedMirrorAssetUri("v4.10.0", asset);
        assertEquals(URI.create("https://dl.malpha.cc/releases/v4.10.0/" + asset), validApk);
        assertTrue(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(validApk, "v4.10.0", asset));
        assertTrue(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS.sig"), "v4.10.0", "SHA256SUMS.sig"));

        // Bare malpha.cc, wrong scheme, wrong host, query/fragment, wrong tag path all rejected.
        assertFalse(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("https://malpha.cc/releases/v4.10.0/" + asset), "v4.10.0", asset));
        assertFalse(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("http://dl.malpha.cc/releases/v4.10.0/" + asset), "v4.10.0", asset));
        assertFalse(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("https://evil.dl.malpha.cc/releases/v4.10.0/" + asset), "v4.10.0", asset));
        assertFalse(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("https://dl.malpha.cc/releases/v4.10.0/" + asset + "?x=1"), "v4.10.0", asset));
        assertFalse(GitHubApkUpdater.isAllowedSignedDownloadMirrorUri(
                URI.create("https://dl.malpha.cc/releases/v4.9.0/" + asset), "v4.10.0", asset));

        // DL-1 forbidden community DBs and traversal names strictly rejected.
        for (String forbidden : new String[]{
                "bangumi-archive.db",
                "gallery-index.sqlite",
                "ehtag-db.sqlite3",
                "ehtag_v1.0.0.zip",
                "../" + asset,
                "evil.apk",
        }) {
            try {
                GitHubApkUpdater.signedMirrorAssetUri("v4.10.0", forbidden);
                fail("DL-1 must reject forbidden mirror asset: " + forbidden);
            } catch (GitHubApkUpdater.UntrustedUpdateUrlException expected) {
                assertTrue(expected.getMessage().contains("无效"));
            }
        }
    }

    @Test
    public void dlMalphaCcLoopbackHttpServerFallbackDownloadsAndVerifiesRealWireStream() throws Exception {
        String asset = GitHubApkUpdater.defaultAssetName();
        byte[] apkBytes = "real-loopback-http-stream-signed-apk-content".getBytes(StandardCharsets.UTF_8);
        SignedFixture fixture = buildSignedFixture("v4.10.0", asset, apkBytes);
        clearUpdatesDir();

        final Map<String, byte[]> routes = new HashMap<>();
        routes.put("/releases/v4.10.0/SHA256SUMS", fixture.sumsBytes);
        routes.put("/releases/v4.10.0/SHA256SUMS.sig", fixture.textSigEnvelopeBytes);
        routes.put("/releases/v4.10.0/" + asset, apkBytes);

        final ServerSocket serverSocket = new ServerSocket(0, 16, InetAddress.getByName("127.0.0.1"));
        Thread serverThread = new Thread(() -> {
            while (!serverSocket.isClosed()) {
                try (Socket conn = serverSocket.accept()) {
                    BufferedReader reader = new BufferedReader(
                            new InputStreamReader(conn.getInputStream(), StandardCharsets.US_ASCII));
                    String reqLine = reader.readLine();
                    if (reqLine == null) continue;
                    String line;
                    while ((line = reader.readLine()) != null && !line.isEmpty()) {
                        // consume headers
                    }
                    String[] parts = reqLine.split(" ");
                    String reqPath = parts.length >= 2 ? parts[1] : "";
                    byte[] body = routes.get(reqPath);
                    OutputStream os = conn.getOutputStream();
                    if (body != null) {
                        String hdr = "HTTP/1.1 200 OK\r\n"
                                + "Content-Length: " + body.length + "\r\n"
                                + "Connection: close\r\n\r\n";
                        os.write(hdr.getBytes(StandardCharsets.US_ASCII));
                        os.write(body);
                    } else {
                        String hdr = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
                        os.write(hdr.getBytes(StandardCharsets.US_ASCII));
                    }
                    os.flush();
                } catch (IOException ignored) {
                    if (serverSocket.isClosed()) break;
                }
            }
        }, "test-loopback-mirror");
        serverThread.setDaemon(true);
        serverThread.start();

        try {
            int port = serverSocket.getLocalPort();
            GitHubApkUpdater.setAllowLoopbackDiscoveryForTest(true);
            GitHubApkUpdater.setSignedMirrorBaseUrlForTest("http://127.0.0.1:" + port + "/releases/");
            GitHubApkUpdater.setTrustedReleaseKeysForTest(fixture.trustedKeys);

            // Real OkHttp client: fail GitHub requests with SocketTimeoutException, pass loopback requests through.
            GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                    .followRedirects(false)
                    .followSslRedirects(false)
                    .addInterceptor(chain -> {
                        if ("github.com".equalsIgnoreCase(chain.request().url().host())) {
                            throw new SocketTimeoutException("simulated GitHub network block");
                        }
                        return chain.proceed(chain.request());
                    })
                    .build());

            GitHubApkUpdater.Release rel = GitHubApkUpdater.releaseForTag("v4.10.0", "", apkBytes.length, asset);
            File downloaded = GitHubApkUpdater.download(app, rel, null, asset);
            assertTrue(downloaded.isFile());
            assertTrue(GitHubApkUpdater.matchesSha256(downloaded, fixture.apkSha256));
            byte[] actualBytes = new byte[(int) downloaded.length()];
            try (java.io.FileInputStream in = new java.io.FileInputStream(downloaded)) {
                assertEquals(actualBytes.length, in.read(actualBytes));
            }
            assertArrayEquals(apkBytes, actualBytes);
            assertZeroPartFilesInUpdatesDir();
        } finally {
            serverSocket.close();
            serverThread.join(2_000);
        }
    }

    private static final class SignedFixture {
        final String apkSha256;
        final byte[] sumsBytes;
        final byte[] textSigEnvelopeBytes;
        final byte[] jsonSigEnvelopeBytes;
        final Map<String, String> trustedKeys;

        SignedFixture(
                String apkSha256,
                byte[] sumsBytes,
                byte[] textSigEnvelopeBytes,
                byte[] jsonSigEnvelopeBytes,
                Map<String, String> trustedKeys
        ) {
            this.apkSha256 = apkSha256;
            this.sumsBytes = sumsBytes;
            this.textSigEnvelopeBytes = textSigEnvelopeBytes;
            this.jsonSigEnvelopeBytes = jsonSigEnvelopeBytes;
            this.trustedKeys = trustedKeys;
        }
    }

    private static SignedFixture buildSignedFixture(String tag, String asset, byte[] apkBytes) throws Exception {
        JSONObject golden = Ed25519VerifierTest.loadContractJson("ed25519_verification_vectors.golden.json");
        JSONObject syntheticKey = golden.getJSONObject("syntheticTestKey");
        byte[] seed = Ed25519Verifier.decodeHex(syntheticKey.getString("seedHex"));
        String pubHex = syntheticKey.getString("publicKeyHex");

        String apkSha256 = Ed25519Verifier.sha256Hex(apkBytes);
        String sumsText = apkSha256 + "  " + asset + "\n";
        byte[] sumsBytes = sumsText.getBytes(StandardCharsets.UTF_8);
        String sumsSha256 = Ed25519Verifier.sha256Hex(sumsBytes);
        byte[] preimage = Ed25519Verifier.buildCanonicalPreimage(Ed25519Verifier.DEFAULT_REPO, tag, sumsBytes);
        byte[] sigBytes = Ed25519VerifierTest.signWithSeed(seed, preimage);
        String sigHex = Ed25519Verifier.toLowerHex(sigBytes);
        String sigB64 = Ed25519VerifierTest.encodeBase64(sigBytes);

        String textEnv = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Repo: " + Ed25519Verifier.DEFAULT_REPO + "\n"
                + "Tag: " + tag + "\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + sumsSha256 + "\n"
                + "Sig: " + sigHex + "\n";
        String jsonEnv = new JSONObject()
                .put("schema", Ed25519Verifier.CANONICAL_DOMAIN)
                .put("repo", Ed25519Verifier.DEFAULT_REPO)
                .put("tag", tag)
                .put("keyId", Ed25519Verifier.PRODUCTION_KEY_ID)
                .put("signedAt", "2026-12-26T10:00:00Z")
                .put("sha256sumsSha256", sumsSha256)
                .put("signature", sigB64)
                .toString();

        return new SignedFixture(
                apkSha256,
                sumsBytes,
                textEnv.getBytes(StandardCharsets.UTF_8),
                jsonEnv.getBytes(StandardCharsets.UTF_8),
                Collections.singletonMap(Ed25519Verifier.PRODUCTION_KEY_ID, pubHex)
        );
    }

    private static String flipLastHexCharInTextSig(String textSig) {
        int idx = textSig.lastIndexOf("Sig: ");
        assertTrue(idx >= 0);
        int end = textSig.indexOf('\n', idx);
        if (end < 0) end = textSig.length();
        char last = textSig.charAt(end - 1);
        char replacement = (last == '0') ? '1' : '0';
        return textSig.substring(0, end - 1) + replacement + textSig.substring(end);
    }

    private void clearUpdatesDir() {
        File dir = new File(app.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        if (dir.isDirectory()) {
            File[] files = dir.listFiles();
            if (files != null) {
                for (File f : files) f.delete();
            }
        }
    }

    private void assertZeroPartFilesInUpdatesDir() {
        File dir = new File(app.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        if (!dir.isDirectory()) return;
        File[] files = dir.listFiles();
        if (files == null) return;
        for (File f : files) {
            assertFalse("Leftover temporary .part file must be cleaned up: " + f.getName(),
                    f.getName().endsWith(".part"));
        }
    }

    private void assertZeroFilesInUpdatesDir() {
        File dir = new File(app.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        if (!dir.isDirectory()) return;
        File[] files = dir.listFiles();
        if (files != null) {
            assertEquals("Expected zero leftover files in updates dir on failed download", 0, files.length);
        }
    }

    private static Response binaryResponse(Request request, int code, MediaType type, byte[] body) {
        return new Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message(code == 200 ? "OK" : "ERR")
                .body(ResponseBody.create(body, type))
                .build();
    }

    private interface MockHandler {
        Response handle(Request request) throws IOException;
    }

    private static OkHttpClient mockClient(MockHandler handler) {
        return new OkHttpClient.Builder()
                .followRedirects(false)
                .followSslRedirects(false)
                .addInterceptor((Interceptor.Chain chain) -> handler.handle(chain.request()))
                .build();
    }

    private static Response response(Request request, int code, MediaType type, String body) {
        return new Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message(code == 200 ? "OK" : "ERR")
                .body(ResponseBody.create(body, type))
                .build();
    }

    private static String githubReleaseJson(String tag, String body, String assetName, long size) {
        return "{"
                + "\"tag_name\":\"" + tag + "\","
                + "\"body\":\"" + body + "\","
                + "\"draft\":false,"
                + "\"prerelease\":false,"
                + "\"assets\":["
                + "{\"name\":\"" + assetName + "\",\"size\":" + size
                + ",\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/" + tag + "/" + assetName + "\"},"
                + "{\"name\":\"SHA256SUMS\",\"size\":128"
                + ",\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/" + tag + "/SHA256SUMS\"}"
                + "]}";
    }
}
