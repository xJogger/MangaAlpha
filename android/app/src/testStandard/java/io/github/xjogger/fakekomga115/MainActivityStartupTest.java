package io.github.xjogger.fakekomga115;

import android.content.Context;
import android.os.Looper;
import android.view.ViewGroup;
import android.webkit.CookieManager;
import android.webkit.WebView;

import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer;
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;

import java.util.UUID;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        MainActivityEinkTest.ShadowWebViewProvider.class,
        MainActivityEinkTest.ShadowServiceWorkerController.class
})
public class MainActivityStartupTest {
    private LocalTestHttpServer server;
    private String serverUrl;
    private final AtomicInteger usersMeCalls = new AtomicInteger();
    private final AtomicInteger listCalls = new AtomicInteger();
    private final AtomicInteger registerCalls = new AtomicInteger();

    @Before
    public void setUp() throws Exception {
        MainActivityEinkTest.ShadowWebViewProvider.installed = true;
        MainActivityEinkTest.ShadowServiceWorkerController.attempts = 0;
        MainActivityEinkTest.ShadowServiceWorkerController.broken = false;
        PlatformCookieStore.clearAll();
        CookieManager.getInstance().removeAllCookies(null);
        shadowOf(Looper.getMainLooper()).idle();

        server = new LocalTestHttpServer(req -> {
            String cookie = req.header("Cookie");
            if ("/api/v1/users/me".equals(req.path)) {
                usersMeCalls.incrementAndGet();
                String id = cookie != null && cookie.contains("second-") ? "u-second" : "u-first";
                return new LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .body("{\"id\":\"" + id + "\"}");
            }
            if ("/api/v1/client-settings/user/list".equals(req.path)) {
                listCalls.incrementAndGet();
                return new LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .body("{\"android.reader.global\":{\"value\":\"{\\\"useWebReader\\\":false}\"}}");
            }
            if ("/admin/api/me/devices/register".equals(req.path)) {
                registerCalls.incrementAndGet();
                return new LocalTestHttpServer.Response(204, "No Content");
            }
            return new LocalTestHttpServer.Response(404, "Not Found");
        });
        serverUrl = server.url();
    }

    @After
    public void tearDown() {
        PlatformCookieStore.clearAll();
        CookieManager.getInstance().removeAllCookies(null);
        shadowOf(Looper.getMainLooper()).idle();
        if (server != null) server.close();
    }

    @Test
    public void unauthenticatedRemoteStartupSkipsPreferenceRequests() throws Exception {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(serverUrl);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView shelf = shelf(activity);
            String pageUrl = serverUrl + "/?standard=1";
            shelf.getWebViewClient().onPageStarted(shelf, pageUrl, null);
            shelf.getWebViewClient().onPageFinished(shelf, pageUrl);
            Thread.sleep(150);
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(0, usersMeCalls.get());
            assertEquals(0, listCalls.get());
        }
    }

    @Test
    public void deduplicatesStartupPreferenceAcrossResumeAndPageFinishedAndRefreshesOnSessionChange() throws Exception {
        Context app = RuntimeEnvironment.getApplication();
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote(serverUrl);
        String token1 = "first-" + UUID.randomUUID();
        CookieManager.getInstance().setCookie(serverUrl, "fk115_session=" + token1 + "; Path=/");
        shadowOf(Looper.getMainLooper()).idle();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView shelf = shelf(activity);
            String pageUrl = serverUrl + "/?standard=1";

            // Trigger onPageFinished immediately while/after onResume already started loading preferences.
            shelf.getWebViewClient().onPageStarted(shelf, pageUrl, null);
            shelf.getWebViewClient().onPageFinished(shelf, pageUrl);
            awaitCount(listCalls, 1);
            awaitCount(registerCalls, 1);
            shadowOf(Looper.getMainLooper()).idle();

            // Repeating onPageFinished or SPA navigation within 15s must not re-fetch preferences or users/me.
            shelf.getWebViewClient().onPageFinished(shelf, pageUrl);
            shelf.getWebViewClient().doUpdateVisitedHistory(shelf, serverUrl + "/libraries", false);
            Thread.sleep(150);
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(1, usersMeCalls.get());
            assertEquals(1, listCalls.get());
            assertEquals(1, registerCalls.get());

            // Switching session cookie must invalidate dedup window and refresh immediately.
            String token2 = "second-" + UUID.randomUUID();
            CookieManager.getInstance().setCookie(serverUrl, "fk115_session=" + token2 + "; Path=/");
            shadowOf(Looper.getMainLooper()).idle();
            shelf.getWebViewClient().doUpdateVisitedHistory(shelf, serverUrl + "/series/s1", false);
            awaitCount(listCalls, 2);
            awaitCount(registerCalls, 2);
            assertEquals(2, usersMeCalls.get());
        }
    }

    private static WebView shelf(MainActivity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        ViewGroup frame = (ViewGroup) content.getChildAt(0);
        ViewGroup viewer = (ViewGroup) frame.getChildAt(0);
        return (WebView) viewer.getChildAt(0);
    }

    private static void awaitCount(AtomicInteger counter, int expected) throws InterruptedException {
        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
        while (System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idle();
            if (counter.get() >= expected) break;
            Thread.sleep(20);
        }
        assertTrue("Expected at least " + expected + " calls, got " + counter.get(), counter.get() >= expected);
    }
}
