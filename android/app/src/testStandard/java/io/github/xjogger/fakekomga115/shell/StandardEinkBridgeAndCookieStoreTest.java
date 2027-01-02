package io.github.xjogger.fakekomga115.shell;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.net.Uri;
import android.os.Looper;
import android.view.ViewGroup;
import android.webkit.CookieManager;
import android.webkit.ServiceWorkerClient;
import android.webkit.ServiceWorkerController;
import android.webkit.ServiceWorkerWebSettings;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebView;

import io.github.xjogger.fakekomga115.MainActivity;
import io.github.xjogger.fakekomga115.SettingsActivity;
import io.github.xjogger.fakekomga115.eink.FlavorEinkHostBridge;
import io.github.xjogger.fakekomga115.mihon.StandardMihonActivity;
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker;

import okhttp3.Cookie;
import okhttp3.HttpUrl;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.annotation.Implementation;
import org.robolectric.annotation.Implements;
import org.robolectric.shadows.ShadowWebView;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        StandardEinkBridgeAndCookieStoreTest.ShadowWebViewProvider.class,
        StandardEinkBridgeAndCookieStoreTest.ShadowServiceWorkerController.class
})
public class StandardEinkBridgeAndCookieStoreTest {
    private static final String REMOTE_URL = "https://manga.example.com";
    private static final String LOCAL_URL = "http://127.0.0.1:25601";

    private Context app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        AutoUpdateChecker.resetForTest(app);
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        PlatformCookieStore.resetMemoryForTest();
        PlatformCookieStore.init(app);
        PlatformCookieStore.clearAll();
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        app.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE).edit().clear().commit();
    }

    @After
    public void tearDown() {
        AutoUpdateChecker.resetForTest(app);
        PlatformCookieStore.resetMemoryForTest();
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        app.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE).edit().clear().commit();
    }

    @Test
    public void dualWriteCookieStoreFallsBackToSharedPrefsMirrorWhenWebViewUnavailable() {
        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        PlatformCookieStore.setCookie(REMOTE_URL, "fk115_session=mirror-sess-1; Path=/; HttpOnly");
        PlatformCookieStore.setCookie(LOCAL_URL, ServerHttp.GUARD + "=local-guard-token; Path=/; HttpOnly");

        String remoteCookie = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(remoteCookie);
        assertTrue(remoteCookie.contains("fk115_session=mirror-sess-1"));

        // Verify ServerHttp.cookies preserves fk115_mobile_guard ONLY when isLocalEmbedded=true and same-origin.
        EndpointSession localEndpoint = EndpointSession.localEmbedded(ServerOrigin.parse(LOCAL_URL));
        EndpointSession remoteEndpoint = EndpointSession.remote(ServerOrigin.parse(LOCAL_URL));
        String localWithGuard = ServerHttp.cookies(localEndpoint, LOCAL_URL + "/api/v1/series");
        assertTrue("isLocalEmbedded=true must retain fk115_mobile_guard", localWithGuard.contains(ServerHttp.GUARD + "=local-guard-token"));
        String localWithoutGuard = ServerHttp.cookies(remoteEndpoint, LOCAL_URL + "/api/v1/series");
        assertFalse("isLocalEmbedded=false must strip fk115_mobile_guard", localWithoutGuard.contains(ServerHttp.GUARD));

        // Cross-origin URL passed with a local EndpointSession must still strip fk115_mobile_guard.
        PlatformCookieStore.setCookie(REMOTE_URL, ServerHttp.GUARD + "=forged-remote-guard; Path=/; HttpOnly");
        String crossOriginStripped = ServerHttp.cookies(localEndpoint, REMOTE_URL + "/api/v1/series");
        assertFalse("local EndpointSession must strip fk115_mobile_guard on cross-origin URL",
                crossOriginStripped.contains(ServerHttp.GUARD));
        assertTrue("cross-origin session cookie stays intact while guard is stripped",
                crossOriginStripped.contains("fk115_session=mirror-sess-1"));
        PlatformCookieStore.setCookie(REMOTE_URL, ServerHttp.GUARD + "=; Path=/; Max-Age=0");

        // Re-initializing from SharedPreferences mirror without WebView recovers persisted cookies.
        PlatformCookieStore.resetMemoryForTest();
        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        PlatformCookieStore.init(app);
        String recovered = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(recovered);
        assertTrue(recovered.contains("fk115_session=mirror-sess-1"));

        // clearOrigin removes only matching origin cookies.
        PlatformCookieStore.clearOrigin(ServerOrigin.parse(REMOTE_URL));
        assertNull(PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series"));
        assertTrue(ServerHttp.cookies(localEndpoint, LOCAL_URL + "/api/v1/series").contains(ServerHttp.GUARD + "=local-guard-token"));
    }

    @Test
    public void standardFlavorBridgeSwitchesBackToStandardColorModePreservingUnderlyingMode() {
        assertTrue(FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH);
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);

        prefs.useLocal(true);
        assertTrue(FlavorEinkHostBridge.isLocalEmbeddedMode(app));

        Activity host = Robolectric.buildActivity(Activity.class).setup().get();
        FlavorEinkHostBridge.openStandardPhoneSettings(host);
        Intent settingsIntent = shadowOf(host).getNextStartedActivity();
        assertNotNull(settingsIntent);
        assertEquals(SettingsActivity.class.getName(), settingsIntent.getComponent().getClassName());
        assertFalse("Opening settings must keep host alive for back navigation", host.isFinishing());

        FlavorEinkHostBridge.switchBackToStandardColorMode(host);
        assertEquals("Switching back to standard color must keep LOCAL mode intact",
                AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        assertFalse(prefs.isEinkMode());
        assertFalse(FlavorEinkHostBridge.isLocalEmbeddedMode(app));
        Intent mainIntent = shadowOf(host).getNextStartedActivity();
        assertNotNull(mainIntent);
        assertEquals(StandardMihonActivity.class.getName(), mainIntent.getComponent().getClassName());
        assertTrue(host.isFinishing());
    }

    @Test
    public void getCookieHeaderMergesCookieManagerWithMirrorGivingCookieManagerPriority() {
        PlatformCookieStore.setCookie(LOCAL_URL, "fk115_session=mirror-old; Path=/; HttpOnly");
        PlatformCookieStore.setCookie(LOCAL_URL, ServerHttp.GUARD + "=guard-mirror; Path=/; HttpOnly");

        // Case 1: Empty CookieManager (cold start / un-flushed / stub ROM) falls back cleanly to mirror.
        CookieManager.getInstance().removeAllCookies(null);
        shadowOf(Looper.getMainLooper()).idle();
        assertNull(CookieManager.getInstance().getCookie(LOCAL_URL + "/api/v1/series"));

        String fromMirrorOnly = PlatformCookieStore.getCookieHeader(LOCAL_URL + "/api/v1/series");
        assertNotNull(fromMirrorOnly);
        assertTrue(fromMirrorOnly.contains("fk115_session=mirror-old"));
        assertTrue(fromMirrorOnly.contains(ServerHttp.GUARD + "=guard-mirror"));

        // Case 2: Partial CookieManager overrides duplicate cookie names while mirror backfills missing keys.
        CookieManager.getInstance().setCookie(LOCAL_URL, "fk115_session=cm-fresh; Path=/");
        CookieManager.getInstance().setCookie(LOCAL_URL, "ui_theme=mono; Path=/");
        CookieManager.getInstance().flush();
        shadowOf(Looper.getMainLooper()).idle();

        String merged = PlatformCookieStore.getCookieHeader(LOCAL_URL + "/api/v1/series");
        assertNotNull(merged);
        assertTrue("CookieManager value must win on duplicate key", merged.contains("fk115_session=cm-fresh"));
        assertFalse("Stale mirror value must not duplicate CookieManager key", merged.contains("mirror-old"));
        assertTrue("CookieManager-only cookie must be preserved", merged.contains("ui_theme=mono"));
        assertTrue("Missing fk115_mobile_guard must be backfilled from mirror",
                merged.contains(ServerHttp.GUARD + "=guard-mirror"));
    }

    @Test
    public void rehydrateCookieManagerBracketsBareIpv6Host() {
        String ipv6Origin = "http://[::1]:25600";
        HttpUrl parsed = HttpUrl.parse(ipv6Origin);
        assertNotNull(parsed);
        Cookie cookie = Cookie.parse(parsed, "fk115_session=v6-token-1; Path=/; HttpOnly");
        assertNotNull(cookie);
        assertEquals("http://[::1]/", PlatformCookieStore.buildOriginUrlForCookie(cookie));

        Cookie secureSubPath = Cookie.parse(
                HttpUrl.parse("https://[::1]:8443/app/"),
                "fk115_session=v6-sec; Path=/app; Secure");
        assertNotNull(secureSubPath);
        assertEquals("https://[::1]/app", PlatformCookieStore.buildOriginUrlForCookie(secureSubPath));

        PlatformCookieStore.setCookie(ipv6Origin, "fk115_session=v6-token-1; Path=/; HttpOnly");
        // Simulate process restart: clear in-memory mirror and WebView CookieManager, keep SharedPreferences.
        PlatformCookieStore.resetMemoryForTest();
        shadowOf(Looper.getMainLooper()).idle();
        assertNull(CookieManager.getInstance().getCookie("http://[::1]/"));

        PlatformCookieStore.init(app);
        shadowOf(Looper.getMainLooper()).idle();

        String cmRestored = CookieManager.getInstance().getCookie("http://[::1]/");
        assertNotNull("rehydrateCookieManager must populate CookieManager using bracketed IPv6 URL", cmRestored);
        assertTrue(cmRestored.contains("fk115_session=v6-token-1"));

        String resolved = PlatformCookieStore.getCookieHeader(ipv6Origin + "/api/v1/series");
        assertNotNull(resolved);
        assertTrue(resolved.contains("fk115_session=v6-token-1"));
    }

    @Test
    public void reconcileWithCookieManagerEvictsLoggedOutSessionsAndTriggersCacheOwnerEviction() throws Exception {
        AtomicInteger thumbHits = new AtomicInteger();
        try (LocalTestHttpServer server = new LocalTestHttpServer(req -> {
            int n = thumbHits.incrementAndGet();
            return new LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "image/jpeg")
                    .setHeader("Cache-Control", "private, max-age=300, must-revalidate")
                    .setHeader("Vary", "Cookie")
                    .body("thumb-" + n);
        })) {
            String serverUrl = server.url();
            ServerOrigin serverOrigin = ServerOrigin.parse(serverUrl);

            // 1. Seed dual-write session cookies (simulating login in native e-ink shelf).
            PlatformCookieStore.setCookie(serverUrl, "fk115_session=tokA; Path=/; HttpOnly");
            PlatformCookieStore.setCookie(serverUrl, "KOMGA-SESSION=tokA; Path=/; HttpOnly");
            shadowOf(Looper.getMainLooper()).idle();

            // 2. Populate shared remote HTTP cache under userA's session owner.
            OriginWebRequests requests = new OriginWebRequests(app, serverOrigin, false, "UA", "dev-1", noopNav());
            String thumbUrl = serverUrl + "/api/v1/series/s1/thumbnail?u=u1&v=1";
            assertEquals("thumb-1", readAll(requests.intercept(getRequest(thumbUrl))));
            assertEquals("thumb-1", readAll(requests.intercept(getRequest(thumbUrl))));
            assertEquals(1, thumbHits.get());
            SharedPreferences ownerPrefs = app.getSharedPreferences("origin_http_cache_state", Context.MODE_PRIVATE);
            String ownerBeforeLogout = ownerPrefs.getString("owner", "");
            assertFalse("Expected persisted cache owner before logout", ownerBeforeLogout.isEmpty());

            // 3. Simulate WebView-native POST /admin/api/auth/logout clearing ONLY CookieManager.
            CookieManager cm = CookieManager.getInstance();
            cm.setCookie(serverUrl, "fk115_session=; Path=/; Max-Age=0");
            cm.setCookie(serverUrl, "KOMGA-SESSION=; Path=/; Max-Age=0");
            cm.flush();
            shadowOf(Looper.getMainLooper()).idle();

            // 4. Reconcile mirror against CookieManager -> dead tokA must be purged and not resurrected.
            PlatformCookieStore.reconcileWithCookieManager(serverUrl);
            assertNull("Logged-out session must not be resurrected from mirror",
                    PlatformCookieStore.getCookieHeader(serverUrl));
            assertNull(PlatformCookieStore.getCookieHeader(serverUrl + "/api/v1/series"));

            // 5. syncRemoteCacheOwner now sees empty owner and evicts shared HTTP cache.
            OriginWebRequests.syncRemoteCacheOwner(app, serverOrigin, false);
            assertEquals("Persisted cache owner must clear after logout", "", ownerPrefs.getString("owner", ""));
            assertEquals("Evicted thumbnail must refetch from server",
                    "thumb-2", readAll(requests.intercept(getRequest(thumbUrl))));
            assertEquals(2, thumbHits.get());

            // 6. Cold process restart must NOT resurrect tokA from SharedPreferences mirror.
            PlatformCookieStore.resetMemoryForTest();
            PlatformCookieStore.init(app);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Persisted mirror must remain clear across restart",
                    PlatformCookieStore.getCookieHeader(serverUrl));
            assertNull(CookieManager.getInstance().getCookie(serverUrl));
        }
    }

    @Test
    public void reconcileWithCookieManagerSyncsWebViewPostLoginIntoMirrorAndProtectsUnavailableWebView() {
        String otherOrigin = "https://other.example.com";
        PlatformCookieStore.setCookie(REMOTE_URL, "fk115_session=tokA; Path=/; Secure; HttpOnly");
        PlatformCookieStore.setCookie(REMOTE_URL, "KOMGA-SESSION=tokA; Path=/; Secure; HttpOnly");
        PlatformCookieStore.setCookie(otherOrigin, "fk115_session=other-tok; Path=/; Secure; HttpOnly");
        shadowOf(Looper.getMainLooper()).idle();

        // Simulate WebView POST /admin/api/auth/login replacing fk115_session with tokB
        // and clearing KOMGA-SESSION in CookieManager only.
        CookieManager cm = CookieManager.getInstance();
        cm.setCookie(REMOTE_URL, "fk115_session=tokB; Path=/; Secure; HttpOnly");
        cm.setCookie(REMOTE_URL, "KOMGA-SESSION=; Path=/; Max-Age=0");
        cm.flush();
        shadowOf(Looper.getMainLooper()).idle();

        PlatformCookieStore.reconcileWithCookieManager(REMOTE_URL);

        // Force mirror-only reads to confirm tokB was written and tokA/stale KOMGA-SESSION were purged.
        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        String mirrorHeader = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(mirrorHeader);
        assertTrue("Mirror must contain synced tokB", mirrorHeader.contains("fk115_session=tokB"));
        assertFalse("Stale tokA must be removed from mirror", mirrorHeader.contains("tokA"));
        assertFalse("Removed KOMGA-SESSION must be purged from mirror", mirrorHeader.contains("KOMGA-SESSION="));

        // Reconciling while WebView/CookieManager is unavailable must NOT wipe the mirror.
        PlatformCookieStore.reconcileWithCookieManager(REMOTE_URL);
        String stillPresent = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(stillPresent);
        assertTrue(stillPresent.contains("fk115_session=tokB"));

        // Unrelated origin in mirror must remain untouched.
        String otherHeader = PlatformCookieStore.getCookieHeader(otherOrigin + "/api/v1/series");
        assertNotNull(otherHeader);
        assertTrue(otherHeader.contains("fk115_session=other-tok"));

        // Verify persistence across process restart without WebView.
        PlatformCookieStore.resetMemoryForTest();
        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        PlatformCookieStore.init(app);
        String persisted = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(persisted);
        assertTrue("Persisted mirror must survive restart with tokB", persisted.contains("fk115_session=tokB"));
        assertFalse(persisted.contains("tokA"));

        // Re-enable WebView and verify both fk115_session and KOMGA-SESSION sync together.
        PlatformCookieStore.simulateWebViewUnavailableForTest = false;
        cm.setCookie(REMOTE_URL, "fk115_session=tokC; Path=/; Secure; HttpOnly");
        cm.setCookie(REMOTE_URL, "KOMGA-SESSION=tokC; Path=/; Secure; HttpOnly");
        cm.flush();
        shadowOf(Looper.getMainLooper()).idle();
        PlatformCookieStore.reconcileWithCookieManager(REMOTE_URL);

        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        String syncedBoth = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(syncedBoth);
        assertTrue(syncedBoth.contains("fk115_session=tokC"));
        assertTrue(syncedBoth.contains("KOMGA-SESSION=tokC"));
    }

    @Test
    public void reconcileProtectsMobileGuardAndMainActivityOpenWebDualWritesGuardLifecycle() throws Exception {
        // 1. reconcileWithCookieManager must clear deleted session cookies while preserving fk115_mobile_guard.
        PlatformCookieStore.setCookie(LOCAL_URL, ServerHttp.GUARD + "=guard-keep; Path=/; HttpOnly");
        PlatformCookieStore.setCookie(LOCAL_URL, "fk115_session=local-sess-1; Path=/; HttpOnly");
        shadowOf(Looper.getMainLooper()).idle();

        CookieManager.getInstance().removeAllCookies(null);
        shadowOf(Looper.getMainLooper()).idle();
        PlatformCookieStore.reconcileWithCookieManager(LOCAL_URL);

        EndpointSession localEndpoint = EndpointSession.localEmbedded(ServerOrigin.parse(LOCAL_URL));
        EndpointSession remoteAsLocalEndpoint = EndpointSession.localEmbedded(ServerOrigin.parse(REMOTE_URL));
        String afterReconcile = ServerHttp.cookies(localEndpoint, LOCAL_URL + "/api/v1/series");
        assertTrue("reconcileWithCookieManager must preserve fk115_mobile_guard",
                afterReconcile.contains(ServerHttp.GUARD + "=guard-keep"));
        assertFalse("reconcileWithCookieManager must clear deleted fk115_session",
                afterReconcile.contains("fk115_session="));

        // 2. MainActivity.openWeb in LOCAL mode dual-writes fk115_mobile_guard to mirror + CookieManager.
        PlatformCookieStore.clearAll();
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useLocal();
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            Method openWeb = MainActivity.class.getDeclaredMethod("openWeb", ServerOrigin.class, String.class);
            openWeb.setAccessible(true);
            openWeb.invoke(activity, ServerOrigin.parse(LOCAL_URL), "guard-from-openweb");
            shadowOf(Looper.getMainLooper()).idle();

            // Verify mirror holds guard even with WebView unavailable.
            PlatformCookieStore.simulateWebViewUnavailableForTest = true;
            String mirroredGuard = ServerHttp.cookies(localEndpoint, LOCAL_URL + "/api/v1/series");
            assertTrue("LOCAL openWeb must dual-write fk115_mobile_guard to mirror",
                    mirroredGuard.contains(ServerHttp.GUARD + "=guard-from-openweb"));
            PlatformCookieStore.simulateWebViewUnavailableForTest = false;

            // 3. Switching to REMOTE mode invokes openWeb(remote, null) and dual-clears fk115_mobile_guard
            //    for both loopback and the remote origin.
            PlatformCookieStore.setCookie(REMOTE_URL, ServerHttp.GUARD + "=stale-remote-guard; Path=/; HttpOnly");
            prefs.useRemote(REMOTE_URL);
            shadowOf(Looper.getMainLooper()).idle();

            PlatformCookieStore.simulateWebViewUnavailableForTest = true;
            assertFalse("REMOTE openWeb must clear loopback fk115_mobile_guard from mirror",
                    ServerHttp.cookies(localEndpoint, LOCAL_URL + "/api/v1/series").contains(ServerHttp.GUARD));
            assertFalse("REMOTE openWeb must clear remote fk115_mobile_guard from mirror",
                    ServerHttp.cookies(remoteAsLocalEndpoint, REMOTE_URL + "/api/v1/series").contains(ServerHttp.GUARD));
            PlatformCookieStore.simulateWebViewUnavailableForTest = false;
        }
    }

    @Test
    public void mainActivityWebViewLogoutAndSpaLoginReconcileMirrorAndEvictCache() throws Exception {
        AtomicInteger thumbHits = new AtomicInteger();
        try (LocalTestHttpServer server = new LocalTestHttpServer(req -> {
            if (req.path.startsWith("/api/v1/series/")) {
                int n = thumbHits.incrementAndGet();
                return new LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/jpeg")
                        .setHeader("Cache-Control", "private, max-age=300, must-revalidate")
                        .setHeader("Vary", "Cookie")
                        .body("cover-" + n);
            }
            return new LocalTestHttpServer.Response(204, "No Content");
        })) {
            String serverUrl = server.url();
            ServerOrigin serverOrigin = ServerOrigin.parse(serverUrl);
            AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
            prefs.useRemote(serverUrl);

            // Native e-ink login seeded tokA in both mirror and CookieManager.
            PlatformCookieStore.setCookie(serverUrl, "fk115_session=tokA; Path=/; HttpOnly");
            PlatformCookieStore.setCookie(serverUrl, "KOMGA-SESSION=tokA; Path=/; HttpOnly");
            shadowOf(Looper.getMainLooper()).idle();

            OriginWebRequests requests = new OriginWebRequests(app, serverOrigin, false, "UA", "dev-1", noopNav());
            String thumbUrl = serverUrl + "/api/v1/series/s1/thumbnail?u=u1&v=1";
            assertEquals("cover-1", readAll(requests.intercept(getRequest(thumbUrl))));
            assertEquals(1, thumbHits.get());

            try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
                MainActivity activity = controller.get();
                shadowOf(Looper.getMainLooper()).idle();
                WebView shelf = findWebView(activity);
                assertNotNull(shelf);

                // WebView POST /admin/api/auth/logout clears CookieManager and SPA navigates to /login.
                CookieManager cm = CookieManager.getInstance();
                cm.setCookie(serverUrl, "fk115_session=; Path=/; Max-Age=0");
                cm.setCookie(serverUrl, "KOMGA-SESSION=; Path=/; Max-Age=0");
                cm.flush();
                shadowOf(Looper.getMainLooper()).idle();

                shelf.getWebViewClient().doUpdateVisitedHistory(shelf, serverUrl + "/login", false);
                shadowOf(Looper.getMainLooper()).idle();

                assertNull("SPA logout navigation must purge stale mirror tokens",
                        PlatformCookieStore.getCookieHeader(serverUrl));
                assertEquals("SPA logout navigation must evict shared remote cache",
                        "cover-2", readAll(requests.intercept(getRequest(thumbUrl))));
                assertEquals(2, thumbHits.get());

                // WebView POST /admin/api/auth/login sets tokB and SPA navigates back to /?standard=1 (same as mainFrameUrl).
                cm.setCookie(serverUrl, "fk115_session=tokB; Path=/; HttpOnly");
                cm.flush();
                shadowOf(Looper.getMainLooper()).idle();

                shelf.getWebViewClient().doUpdateVisitedHistory(shelf, serverUrl + "/?standard=1", false);
                shadowOf(Looper.getMainLooper()).idle();

                PlatformCookieStore.simulateWebViewUnavailableForTest = true;
                String mirroredAfterLogin = PlatformCookieStore.getCookieHeader(serverUrl + "/api/v1/series");
                assertNotNull(mirroredAfterLogin);
                assertTrue("SPA login returning to mainFrameUrl must still sync tokB into mirror",
                        mirroredAfterLogin.contains("fk115_session=tokB"));
                assertFalse(mirroredAfterLogin.contains("tokA"));
                PlatformCookieStore.simulateWebViewUnavailableForTest = false;

                // Full-page /login load via onPageFinished also reconciles logout & evicts cache.
                assertEquals("cover-3", readAll(requests.intercept(getRequest(thumbUrl))));
                assertEquals("cover-3", readAll(requests.intercept(getRequest(thumbUrl))));
                assertEquals(3, thumbHits.get());
                cm.setCookie(serverUrl, "fk115_session=; Path=/; Max-Age=0");
                cm.flush();
                shadowOf(Looper.getMainLooper()).idle();

                String loginUrl = serverUrl + "/login";
                shelf.getWebViewClient().onPageStarted(shelf, loginUrl, null);
                shelf.getWebViewClient().onPageFinished(shelf, loginUrl);
                shadowOf(Looper.getMainLooper()).idle();

                assertNull("Full-page /login onPageFinished must clear stale mirror session",
                        PlatformCookieStore.getCookieHeader(serverUrl));
                assertEquals("Full-page /login onPageFinished must evict shared remote cache",
                        "cover-4", readAll(requests.intercept(getRequest(thumbUrl))));
                assertEquals(4, thumbHits.get());

                // WebView POST login followed directly by switching to native e-ink mode reconciles in applyMode().
                cm.setCookie(serverUrl, "fk115_session=tokC; Path=/; HttpOnly");
                cm.flush();
                shadowOf(Looper.getMainLooper()).idle();

                prefs.useEinkRemote(serverUrl);
                shadowOf(Looper.getMainLooper()).idle();

                PlatformCookieStore.simulateWebViewUnavailableForTest = true;
                String mirroredOnEinkSwitch = PlatformCookieStore.getCookieHeader(serverUrl + "/api/v1/series");
                assertNotNull(mirroredOnEinkSwitch);
                assertTrue("Switching to native e-ink mode must reconcile active WebView session into mirror",
                        mirroredOnEinkSwitch.contains("fk115_session=tokC"));
                PlatformCookieStore.simulateWebViewUnavailableForTest = false;
            }
        }
    }

    private static OriginWebRequests.Navigation noopNav() {
        return new OriginWebRequests.Navigation() {
            @Override public void redirect(Uri from, Uri to) {}
            @Override public void failed(Uri url, String code) {}
        };
    }

    private static WebResourceRequest getRequest(String url) {
        return new WebResourceRequest() {
            @Override public Uri getUrl() { return Uri.parse(url); }
            @Override public boolean isForMainFrame() { return false; }
            @Override public boolean isRedirect() { return false; }
            @Override public boolean hasGesture() { return false; }
            @Override public String getMethod() { return "GET"; }
            @Override public Map<String, String> getRequestHeaders() { return Collections.emptyMap(); }
        };
    }

    private static String readAll(WebResourceResponse response) throws IOException {
        try (InputStream in = response.getData(); ByteArrayOutputStream out = new ByteArrayOutputStream()) {
            byte[] buf = new byte[4096];
            int n;
            while ((n = in.read(buf)) != -1) out.write(buf, 0, n);
            return out.toString(StandardCharsets.UTF_8);
        }
    }

    private static WebView findWebView(Activity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        return findWebViewInTree(content);
    }

    private static WebView findWebViewInTree(ViewGroup group) {
        if (group == null) return null;
        for (int i = 0; i < group.getChildCount(); i++) {
            android.view.View child = group.getChildAt(i);
            if (child instanceof WebView wv) return wv;
            if (child instanceof ViewGroup nested) {
                WebView found = findWebViewInTree(nested);
                if (found != null) return found;
            }
        }
        return null;
    }

    @Implements(WebView.class)
    public static class ShadowWebViewProvider extends ShadowWebView {
        @Implementation
        protected static PackageInfo getCurrentWebViewPackage() {
            return new PackageInfo();
        }
    }

    @Implements(ServiceWorkerController.class)
    public static class ShadowServiceWorkerController {
        @Implementation
        protected static ServiceWorkerController getInstance() {
            return new ServiceWorkerController() {
                @Override public void setServiceWorkerClient(ServiceWorkerClient client) {}

                @Override public ServiceWorkerWebSettings getServiceWorkerWebSettings() {
                    return new ServiceWorkerWebSettings() {
                        @Override public void setCacheMode(int mode) {}
                        @Override public int getCacheMode() { return 0; }
                        @Override public void setAllowContentAccess(boolean allow) {}
                        @Override public boolean getAllowContentAccess() { return false; }
                        @Override public void setAllowFileAccess(boolean allow) {}
                        @Override public boolean getAllowFileAccess() { return false; }
                        @Override public void setBlockNetworkLoads(boolean block) {}
                        @Override public boolean getBlockNetworkLoads() { return true; }
                    };
                }
            };
        }
    }
}
