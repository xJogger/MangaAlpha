package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.os.Build;

import io.github.xjogger.fakekomga115.BuildConfig;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.io.IOException;
import java.net.URI;
import java.util.ArrayList;
import java.util.List;

import okhttp3.Interceptor;
import okhttp3.MediaType;
import okhttp3.OkHttpClient;
import okhttp3.Protocol;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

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
