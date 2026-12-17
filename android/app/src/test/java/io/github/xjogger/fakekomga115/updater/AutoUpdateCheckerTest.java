package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.os.Looper;

import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowConnectivityManager;
import org.robolectric.shadows.ShadowNetworkCapabilities;

import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;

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
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {26})
public class AutoUpdateCheckerTest {
    private static final MediaType JSON_MEDIA = MediaType.get("application/json; charset=utf-8");
    private static final long BASE_TIME_MS = 1_750_000_000_000L;

    private Context app;
    private AtomicLong nowMs;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        nowMs = new AtomicLong(BASE_TIME_MS);
        GitHubApkUpdater.resetTestHooks();
        AutoUpdateChecker.resetForTest(app);
        AutoUpdateChecker.setClockForTest(nowMs::get);
        AutoUpdateChecker.setConnectedOverrideForTest(true);
        AutoUpdateChecker.setMeteredOverrideForTest(false);
        AutoUpdateChecker.setInstalledVersionOverrideForTest("4.5.2");
        AutoUpdateChecker.setExecutorForTest(Runnable::run);
        DiagnosticsLog.clearAndroidOnly(app);
    }

    @After
    public void tearDown() {
        GitHubApkUpdater.resetTestHooks();
        AutoUpdateChecker.resetForTest(app);
        DiagnosticsLog.clearAndroidOnly(app);
    }

    @Test
    public void shouldAutoCheckEnforces24hInterval6hFailureBackoffAndUnmeteredGuard() {
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));

        // Metered network always blocks background auto-check.
        AutoUpdateChecker.setMeteredOverrideForTest(true);
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));
        AutoUpdateChecker.setMeteredOverrideForTest(false);
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));

        // Success timestamp enforces 24h cooldown.
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        prefs.edit().putLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, BASE_TIME_MS).commit();
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS + AutoUpdateChecker.CHECK_INTERVAL_MS - 1L));
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS + AutoUpdateChecker.CHECK_INTERVAL_MS));

        // Failure timestamp enforces 6h backoff even when past 24h success interval.
        long failAt = BASE_TIME_MS + AutoUpdateChecker.CHECK_INTERVAL_MS;
        prefs.edit().putLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, failAt).commit();
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, failAt + AutoUpdateChecker.FAIL_BACKOFF_MS - 1L));
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, failAt + AutoUpdateChecker.FAIL_BACKOFF_MS));
    }

    @Test
    public void maybeCheckInBackgroundPersistsReleaseInvokesListenerOnMainThreadAndRespects24hWindow() {
        String asset = GitHubApkUpdater.defaultAssetName();
        AtomicInteger requests = new AtomicInteger();
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .followRedirects(false)
                .followSslRedirects(false)
                .addInterceptor(chain -> {
                    requests.incrementAndGet();
                    Request req = chain.request();
                    String url = req.url().toString();
                    if ("https://malpha.cc/releases/latest.json".equals(url)) {
                        return okJson(req, "{\"tagName\":\"v4.6.0\"}");
                    }
                    if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.6.0".equals(url)) {
                        return okJson(req, "{"
                                + "\"tag_name\":\"v4.6.0\","
                                + "\"body\":\"New release highlights\","
                                + "\"assets\":["
                                + "{\"name\":\"" + asset + "\",\"size\":9876543,"
                                + "\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/v4.6.0/" + asset + "\"},"
                                + "{\"name\":\"SHA256SUMS\",\"size\":64,"
                                + "\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/v4.6.0/SHA256SUMS\"}"
                                + "]}");
                    }
                    return errorResponse(req, 404);
                })
                .build());

        AtomicReference<GitHubApkUpdater.Release> received = new AtomicReference<>();
        AtomicBoolean calledOnMain = new AtomicBoolean();
        AutoUpdateChecker.maybeCheckInBackground(app, release -> {
            calledOnMain.set(Looper.myLooper() == Looper.getMainLooper());
            received.set(release);
        });
        shadowOf(Looper.getMainLooper()).idle();

        assertTrue(calledOnMain.get());
        assertNotNull(received.get());
        assertEquals("v4.6.0", received.get().version);
        assertEquals(2, requests.get());

        // Cached metadata & GitHub-locked URLs are persisted in mangaalpha_auto_update prefs.
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        assertEquals(BASE_TIME_MS, prefs.getLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, 0L));
        assertEquals("v4.6.0", prefs.getString(AutoUpdateChecker.KEY_LATEST_VERSION, ""));
        assertEquals("New release highlights", prefs.getString(AutoUpdateChecker.KEY_LATEST_NOTES, ""));
        assertEquals(9876543L, prefs.getLong(AutoUpdateChecker.KEY_LATEST_APK_SIZE, 0L));
        assertEquals("v4.6.0", AutoUpdateChecker.getCachedAvailableVersion(app));

        GitHubApkUpdater.Release cached = AutoUpdateChecker.getCachedAvailableRelease(app);
        assertNotNull(cached);
        assertEquals("github.com", cached.apk.getHost());
        assertEquals("github.com", cached.checksums.getHost());

        // Re-invoking within 24h skips network completely.
        nowMs.addAndGet(60_000L);
        AutoUpdateChecker.maybeCheckInBackground(app, r -> received.set(null));
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(2, requests.get());
        assertEquals("v4.6.0", received.get().version);
    }

    @Test
    public void dismissVersionSuppressesSameVersionUntilNewerVersionArrives() {
        AtomicReference<String> serverTag = new AtomicReference<>("v4.6.0");
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .followRedirects(false)
                .followSslRedirects(false)
                .addInterceptor(chain -> {
                    Request req = chain.request();
                    if ("https://malpha.cc/releases/latest.json".equals(req.url().toString())) {
                        return okJson(req, "{\"tagName\":\"" + serverTag.get() + "\"}");
                    }
                    return errorResponse(req, 403);
                })
                .build());

        AtomicInteger callbacks = new AtomicInteger();
        AutoUpdateChecker.maybeCheckInBackground(app, r -> callbacks.incrementAndGet());
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(1, callbacks.get());
        assertEquals("v4.6.0", AutoUpdateChecker.getCachedAvailableVersion(app));

        // Dismissing v4.6.0 hides home banner & suppresses next 24h auto callback for v4.6.0,
        // while explicit Settings screen (includeDismissed=true) can still offer one-tap install.
        AutoUpdateChecker.dismissVersion(app, "v4.6.0");
        assertNull(AutoUpdateChecker.getCachedAvailableVersion(app));
        assertNull(AutoUpdateChecker.getCachedAvailableRelease(app, false));
        assertNotNull(AutoUpdateChecker.getCachedAvailableRelease(app, true));

        nowMs.addAndGet(AutoUpdateChecker.CHECK_INTERVAL_MS);
        AutoUpdateChecker.maybeCheckInBackground(app, r -> callbacks.incrementAndGet());
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(1, callbacks.get());

        // A newer release (v4.6.1) breaks through dismissal and notifies again.
        serverTag.set("v4.6.1");
        nowMs.addAndGet(AutoUpdateChecker.CHECK_INTERVAL_MS);
        AutoUpdateChecker.maybeCheckInBackground(app, r -> callbacks.incrementAndGet());
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(2, callbacks.get());
        assertEquals("v4.6.1", AutoUpdateChecker.getCachedAvailableVersion(app));
    }

    @Test
    public void singleflightPreventsConcurrentReentry() {
        List<Runnable> queued = new ArrayList<>();
        AutoUpdateChecker.setExecutorForTest(queued::add);
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .addInterceptor(chain -> okJson(chain.request(), "{\"tagName\":\"v4.5.2\"}"))
                .build());

        AutoUpdateChecker.maybeCheckInBackground(app, null);
        AutoUpdateChecker.maybeCheckInBackground(app, null);
        assertEquals(1, queued.size());
        assertTrue(AutoUpdateChecker.isInFlightForTest());

        queued.get(0).run();
        assertFalse(AutoUpdateChecker.isInFlightForTest());
    }

    @Test
    public void failureRecordsBackoffAndLogsSanitizedDiagnosticsSilently() {
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .addInterceptor(chain -> {
                    throw new IOException("connect failed to https://secret.example.invalid/path?token=abc123");
                })
                .build());

        AtomicInteger callbacks = new AtomicInteger();
        AutoUpdateChecker.maybeCheckInBackground(app, r -> callbacks.incrementAndGet());
        shadowOf(Looper.getMainLooper()).idle();

        assertEquals(0, callbacks.get());
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        assertEquals(BASE_TIME_MS, prefs.getLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, 0L));
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS + 1000L));
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS + AutoUpdateChecker.FAIL_BACKOFF_MS));

        String diag = DiagnosticsLog.buildAndroidExportText(app);
        assertTrue(diag.contains("auto_check_failed"));
        assertFalse(diag.contains("secret.example.invalid"));
        assertFalse(diag.contains("abc123"));
    }

    @Test
    public void recordManualCheckResultRefreshesTimestampClearsFailureBackoffAndUpdatesCache() throws Exception {
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        prefs.edit().putLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, BASE_TIME_MS - 10_000L).commit();

        GitHubApkUpdater.Release manualRelease = GitHubApkUpdater.releaseForTag(
                "v4.7.0", "Manual notes", 5_555_555L, GitHubApkUpdater.defaultAssetName());
        AutoUpdateChecker.recordManualCheckResult(app, manualRelease);

        assertEquals(BASE_TIME_MS, prefs.getLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, 0L));
        assertEquals(0L, prefs.getLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, 0L));
        assertEquals("v4.7.0", AutoUpdateChecker.getCachedAvailableVersion(app));
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS + 60_000L));

        // Once installed version catches up, cached available version automatically clears.
        AutoUpdateChecker.setInstalledVersionOverrideForTest("4.7.0");
        assertNull(AutoUpdateChecker.getCachedAvailableVersion(app));
        assertNull(AutoUpdateChecker.getCachedAvailableRelease(app, true));
    }

    @Test
    public void offlineOrNoInternetSkipsCheckWithoutRecording6hFailureLockout() {
        AtomicInteger networkHits = new AtomicInteger();
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .addInterceptor(chain -> {
                    networkHits.incrementAndGet();
                    throw new IOException("must not be called while offline");
                })
                .build());

        // 1. Test hook override: offline -> shouldAutoCheck=false, zero requests, zero KEY_LAST_FAIL_AT_MS.
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));
        AutoUpdateChecker.maybeCheckInBackground(app, r -> { throw new AssertionError("must not notify offline"); });
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(0, networkHits.get());
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        assertEquals(0L, prefs.getLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, 0L));

        // 2. Real ConnectivityManager path (override cleared): activeNetwork == null -> offline skip.
        AutoUpdateChecker.setConnectedOverrideForTest(null);
        ConnectivityManager cm = (ConnectivityManager) app.getSystemService(Context.CONNECTIVITY_SERVICE);
        ShadowConnectivityManager shadowCm = shadowOf(cm);
        shadowCm.setDefaultNetworkActive(false);
        Network active = cm.getActiveNetwork();
        if (active != null) {
            NetworkCapabilities noInternet = ShadowNetworkCapabilities.newInstance();
            shadowCm.setNetworkCapabilities(active, noInternet);
        }
        assertFalse(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));
        AutoUpdateChecker.maybeCheckInBackground(app, null);
        shadowOf(Looper.getMainLooper()).idle();
        assertEquals(0, networkHits.get());
        assertEquals(0L, prefs.getLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, 0L));

        // 3. Restoring Wi-Fi with NET_CAPABILITY_INTERNET immediately allows check (no 6h lockout!).
        if (active != null) {
            NetworkCapabilities wifiInternet = ShadowNetworkCapabilities.newInstance();
            shadowOf(wifiInternet).addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET);
            shadowOf(wifiInternet).addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED);
            shadowOf(wifiInternet).addTransportType(NetworkCapabilities.TRANSPORT_WIFI);
            shadowCm.setNetworkCapabilities(active, wifiInternet);
            assertTrue(AutoUpdateChecker.shouldAutoCheck(app, BASE_TIME_MS));
        }
    }

    @Test
    public void nonInstallableNewerReleaseMissingApkOrChecksumsNeverNotifiesOrCachesOrLocks24h() {
        AtomicInteger requests = new AtomicInteger();
        AtomicBoolean publishAssets = new AtomicBoolean(false);
        String asset = GitHubApkUpdater.defaultAssetName();
        GitHubApkUpdater.setHttpClientForTest(new OkHttpClient.Builder()
                .followRedirects(false)
                .followSslRedirects(false)
                .addInterceptor(chain -> {
                    requests.incrementAndGet();
                    Request req = chain.request();
                    String url = req.url().toString();
                    if ("https://malpha.cc/releases/latest.json".equals(url)) {
                        return okJson(req, "{\"tagName\":\"v4.7.0\"}");
                    }
                    if ("https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/v4.7.0".equals(url)) {
                        if (!publishAssets.get()) {
                            // Server-only release or CI still building APK -> assets list lacks APK & SHA256SUMS.
                            return okJson(req, "{\"tag_name\":\"v4.7.0\",\"body\":\"Server only\",\"assets\":[]}");
                        }
                        return okJson(req, "{"
                                + "\"tag_name\":\"v4.7.0\",\"body\":\"APK ready\",\"assets\":["
                                + "{\"name\":\"" + asset + "\",\"size\":4096,"
                                + "\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/v4.7.0/" + asset + "\"},"
                                + "{\"name\":\"SHA256SUMS\",\"size\":64,"
                                + "\"browser_download_url\":\"https://github.com/xJogger/MangaAlpha/releases/download/v4.7.0/SHA256SUMS\"}"
                                + "]}");
                    }
                    return errorResponse(req, 404);
                })
                .build());

        AtomicReference<GitHubApkUpdater.Release> notified = new AtomicReference<>();
        AutoUpdateChecker.maybeCheckInBackground(app, notified::set);
        shadowOf(Looper.getMainLooper()).idle();

        assertNull("Non-installable release must not trigger home reminder", notified.get());
        assertNull("Non-installable release must not expose cached version", AutoUpdateChecker.getCachedAvailableVersion(app));
        assertNull("Settings must not synthesize 404 download URLs for non-installable release",
                AutoUpdateChecker.getCachedAvailableRelease(app, true));
        SharedPreferences prefs = app.getSharedPreferences(AutoUpdateChecker.PREFS_NAME, Context.MODE_PRIVATE);
        assertEquals("Non-installable release must not lock 24h KEY_LAST_CHECK_AT_MS",
                0L, prefs.getLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, 0L));
        assertEquals("Non-installable release records 6h backoff instead of 24h lock",
                BASE_TIME_MS, prefs.getLong(AutoUpdateChecker.KEY_LAST_FAIL_AT_MS, 0L));
        assertEquals("", prefs.getString(AutoUpdateChecker.KEY_LATEST_VERSION, ""));

        // Manual check result with missing APK/checksums also refuses to cache or lock 24h.
        GitHubApkUpdater.Release incompleteManual = new GitHubApkUpdater.Release("v4.7.0", "Notes", 0L, null, null);
        AutoUpdateChecker.recordManualCheckResult(app, incompleteManual);
        assertNull(AutoUpdateChecker.getCachedAvailableVersion(app));
        assertNull(AutoUpdateChecker.getCachedAvailableRelease(app, true));
        assertEquals(0L, prefs.getLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, 0L));

        // After 6h backoff (well before 24h), once CI finishes uploading APK + SHA256SUMS, retry succeeds and notifies!
        publishAssets.set(true);
        nowMs.addAndGet(AutoUpdateChecker.FAIL_BACKOFF_MS);
        assertTrue(AutoUpdateChecker.shouldAutoCheck(app, nowMs.get()));
        AutoUpdateChecker.maybeCheckInBackground(app, notified::set);
        shadowOf(Looper.getMainLooper()).idle();

        assertNotNull("Installable release after retry must notify listener", notified.get());
        assertEquals("v4.7.0", notified.get().version);
        assertEquals("v4.7.0", AutoUpdateChecker.getCachedAvailableVersion(app));
        assertNotNull(AutoUpdateChecker.getCachedAvailableRelease(app, true));
        assertEquals(nowMs.get(), prefs.getLong(AutoUpdateChecker.KEY_LAST_CHECK_AT_MS, 0L));
    }

    private static Response okJson(Request request, String body) {
        return new Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(200)
                .message("OK")
                .body(ResponseBody.create(body, JSON_MEDIA))
                .build();
    }

    private static Response errorResponse(Request request, int code) {
        return new Response.Builder()
                .request(request)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message("ERR")
                .body(ResponseBody.create("", JSON_MEDIA))
                .build();
    }
}
