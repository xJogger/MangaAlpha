package io.github.xjogger.fakekomga115.shell;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.os.Looper;
import android.webkit.CookieManager;

import io.github.xjogger.fakekomga115.MainActivity;
import io.github.xjogger.fakekomga115.SettingsActivity;
import io.github.xjogger.fakekomga115.eink.FlavorEinkHostBridge;

import okhttp3.Cookie;
import okhttp3.HttpUrl;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class StandardEinkBridgeAndCookieStoreTest {
    private static final String REMOTE_URL = "https://manga.example.com";
    private static final String LOCAL_URL = "http://127.0.0.1:25601";

    private Context app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        PlatformCookieStore.resetMemoryForTest();
        PlatformCookieStore.init(app);
        PlatformCookieStore.clearAll();
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
    }

    @After
    public void tearDown() {
        PlatformCookieStore.resetMemoryForTest();
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
    }

    @Test
    public void dualWriteCookieStoreFallsBackToSharedPrefsMirrorWhenWebViewUnavailable() {
        PlatformCookieStore.simulateWebViewUnavailableForTest = true;
        PlatformCookieStore.setCookie(REMOTE_URL, "fk115_session=mirror-sess-1; Path=/; HttpOnly");
        PlatformCookieStore.setCookie(LOCAL_URL, ServerHttp.GUARD + "=local-guard-token; Path=/; HttpOnly");

        String remoteCookie = PlatformCookieStore.getCookieHeader(REMOTE_URL + "/api/v1/series");
        assertNotNull(remoteCookie);
        assertTrue(remoteCookie.contains("fk115_session=mirror-sess-1"));

        // Verify ServerHttp.cookies preserves fk115_mobile_guard ONLY when isLocal=true.
        String localWithGuard = ServerHttp.cookies(LOCAL_URL + "/api/v1/series", true);
        assertTrue("isLocal=true must retain fk115_mobile_guard", localWithGuard.contains(ServerHttp.GUARD + "=local-guard-token"));
        String localWithoutGuard = ServerHttp.cookies(LOCAL_URL + "/api/v1/series", false);
        assertFalse("isLocal=false must strip fk115_mobile_guard", localWithoutGuard.contains(ServerHttp.GUARD));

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
        assertTrue(ServerHttp.cookies(LOCAL_URL + "/api/v1/series", true).contains(ServerHttp.GUARD + "=local-guard-token"));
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
        assertEquals(MainActivity.class.getName(), mainIntent.getComponent().getClassName());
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
}
