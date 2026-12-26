package io.github.xjogger.fakekomga115;

import android.content.Intent;
import android.content.pm.PackageInfo;
import android.net.Uri;
import android.os.Looper;
import android.util.AndroidRuntimeException;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.ServiceWorkerClient;
import android.webkit.ServiceWorkerController;
import android.webkit.ServiceWorkerWebSettings;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.widget.TextView;

import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.ReaderLaunchInterceptor;
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker;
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

import java.util.Collections;
import java.util.Map;
import java.util.regex.Pattern;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        MainActivityEinkTest.ShadowWebViewProvider.class, MainActivityEinkTest.ShadowServiceWorkerController.class
})
public class MainActivityEinkTest {
    private static final String SERVER = "https://manga.example.com";

    @Before public void resetProvider() {
        AutoUpdateChecker.resetForTest(RuntimeEnvironment.getApplication());
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        ShadowWebViewProvider.installed = true;
        ShadowServiceWorkerController.attempts = 0;
        ShadowServiceWorkerController.broken = false;
    }

    @After public void cleanAutoUpdate() {
        AutoUpdateChecker.resetForTest(RuntimeEnvironment.getApplication());
    }

    @Test public void missingWebViewShowsNativeFallbackWithoutInitializingTheProvider() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(SERVER);
        ShadowWebViewProvider.installed = false;
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            assertWebViewFallback(activity);
            assertEquals(0, ShadowServiceWorkerController.attempts);
            findText(activity.findViewById(android.R.id.content), "在系统浏览器中打开").performClick();
            Intent browser = shadowOf(activity).getNextStartedActivity();
            assertEquals(Intent.ACTION_VIEW, browser.getAction());
            assertEquals(SERVER + "/", browser.getDataString());
            findText(activity.findViewById(android.R.id.content), "打开手机端设置").performClick();
            assertEquals(SettingsActivity.class.getName(), shadowOf(activity).getNextStartedActivity().getComponent().getClassName());
            findText(activity.findViewById(android.R.id.content), "切换电纸书原生纯黑白书架（零 WebView 兼容）").performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertTrue(prefs.isEinkMode());
            assertEquals(EinkBookshelfActivity.class.getName(), shadowOf(activity).getNextStartedActivity().getComponent().getClassName());
            assertTrue(activity.isFinishing());
            assertEquals(0, ShadowServiceWorkerController.attempts);
        }
    }

    @Test public void brokenProviderCanBeRetried() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(SERVER);
        ShadowServiceWorkerController.broken = true;
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            assertWebViewFallback(activity);
            assertEquals(1, ShadowServiceWorkerController.attempts);
            ShadowServiceWorkerController.broken = false;
            findText(activity.findViewById(android.R.id.content), "重试").performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(2, ShadowServiceWorkerController.attempts);
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test public void einkRemoteLaunchesNativeBookshelfDirectlyWithoutTouchingWebView() {
        einkPreferences();
        ShadowWebViewProvider.installed = false;
        ShadowServiceWorkerController.broken = true;
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            Intent launched = shadowOf(activity).getNextStartedActivity();
            assertNotNull("einkMode must launch native EinkBookshelfActivity", launched);
            assertEquals(EinkBookshelfActivity.class.getName(), launched.getComponent().getClassName());
            assertTrue(activity.isFinishing());
            assertEquals("einkMode must never initialize WebView/ServiceWorker", 0, ShadowServiceWorkerController.attempts);
        }
    }

    @Test public void einkLocalStartsReaderServiceAndLaunchesNativeBookshelfDirectly() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useLocal(true);
        ShadowWebViewProvider.installed = false;
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            Intent serviceIntent = shadowOf(RuntimeEnvironment.getApplication()).getNextStartedService();
            assertNotNull("LOCAL + einkMode must start ReaderService", serviceIntent);
            assertEquals(ReaderService.class.getName(), serviceIntent.getComponent().getClassName());
            Intent launched = shadowOf(activity).getNextStartedActivity();
            assertNotNull("LOCAL + einkMode must launch native EinkBookshelfActivity", launched);
            assertEquals(EinkBookshelfActivity.class.getName(), launched.getComponent().getClassName());
            assertTrue(activity.isFinishing());
            assertEquals(0, ShadowServiceWorkerController.attempts);
        }
    }

    @Test public void readerBridgeUsesEs5Syntax() {
        String script = ReaderLaunchInterceptor.SPA_SCRIPT;
        Pattern newerSyntax = Pattern.compile("\\?\\.|\\?\\?|=>|\\.\\.\\.|\\b(?:const|let)\\s|`|\\s+of\\s+");
        assertFalse(newerSyntax.matcher(script).find());
        assertTrue(script.contains("var canonical ="));
        assertFalse("Retired short /reader/book/ e-ink link hook must stay removed", script.contains("shortEink"));
        assertTrue(script.contains("intercept('pushState')"));
        assertTrue(script.contains("intercept('replaceState')"));
    }

    private static void assertWebViewFallback(MainActivity activity) {
        View content = activity.findViewById(android.R.id.content);
        assertNotNull(findText(content, "当前设备缺少可用的 Android System WebView"));
        assertNotNull(findText(content, "重试"));
        assertNotNull(findText(content, "打开手机端设置"));
        assertNotNull(findText(content, "在系统浏览器中打开"));
    }

    private static TextView findText(View view, String text) {
        if (view instanceof TextView node) {
            String actual = node.getText().toString();
            if (node instanceof android.widget.Button ? actual.equals(text) : actual.startsWith(text)) return node;
        }
        if (view instanceof ViewGroup parent) {
            for (int i = 0; i < parent.getChildCount(); i++) {
                TextView match = findText(parent.getChildAt(i), text);
                if (match != null) return match;
            }
        }
        return null;
    }

    @Test public void switchingFromStandardRemoteToEinkLaunchesNativeBookshelfImmediately() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(SERVER);
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());

            prefs.useEinkRemote(SERVER);
            shadowOf(Looper.getMainLooper()).idle();
            Intent launched = shadowOf(activity).getNextStartedActivity();
            assertNotNull(launched);
            assertEquals(EinkBookshelfActivity.class.getName(), launched.getComponent().getClassName());
            assertTrue(activity.isFinishing());
        }
    }

    @Test public void onlyTheSettingsLinkWithAUserGestureOpensNativeSettings() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(SERVER);
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView shelf = shelf(activity);
            assertTrue(shelf.getWebViewClient().shouldOverrideUrlLoading(shelf, settingsRequest(false)));
            assertNull(shadowOf(activity).getNextStartedActivity());
            assertTrue(shelf.getWebViewClient().shouldOverrideUrlLoading(shelf, settingsRequest(true)));
            assertEquals(SettingsActivity.class.getName(), shadowOf(activity).getNextStartedActivity().getComponent().getClassName());
        }
    }

    private static AppBootstrapPrefs einkPreferences() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useEinkRemote(SERVER);
        return prefs;
    }

    private static WebView shelf(MainActivity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        ViewGroup frame = (ViewGroup) content.getChildAt(0);
        ViewGroup viewer = (ViewGroup) frame.getChildAt(0);
        return (WebView) viewer.getChildAt(0);
    }

    private static WebResourceRequest settingsRequest(boolean gesture) {
        return new WebResourceRequest() {
            @Override public Uri getUrl() { return Uri.parse(SERVER + "/__android/settings"); }
            @Override public boolean isForMainFrame() { return true; }
            @Override public boolean isRedirect() { return false; }
            @Override public boolean hasGesture() { return gesture; }
            @Override public String getMethod() { return "GET"; }
            @Override public Map<String, String> getRequestHeaders() { return Collections.emptyMap(); }
        };
    }

    @Implements(WebView.class)
    public static class ShadowWebViewProvider extends ShadowWebView {
        static boolean installed;

        @Implementation
        protected static PackageInfo getCurrentWebViewPackage() {
            return installed ? new PackageInfo() : null;
        }
    }

    @Implements(ServiceWorkerController.class)
    public static class ShadowServiceWorkerController {
        static int attempts;
        static boolean broken;
        @Implementation
        protected static ServiceWorkerController getInstance() {
            attempts++;
            if (broken) throw new AndroidRuntimeException("Test provider failed to initialize");
            // Robolectric's WebView does not run a Chromium service worker.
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
