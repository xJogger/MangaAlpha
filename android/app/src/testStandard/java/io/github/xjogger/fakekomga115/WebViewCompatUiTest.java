package io.github.xjogger.fakekomga115;

import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.os.Bundle;
import android.os.Looper;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.ConsoleMessage;
import android.webkit.ValueCallback;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.widget.Button;
import android.widget.TextView;

import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.WebViewCompat;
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

import java.util.ArrayList;
import java.util.List;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        WebViewCompatUiTest.ShadowConfigurableWebView.class,
        WebViewCompatUiTest.ShadowConfigurableWebSettings.class,
        MainActivityEinkTest.ShadowServiceWorkerController.class
})
public class WebViewCompatUiTest {
    private static final String SERVER = "https://manga.example.com";

    @Before
    public void setUp() {
        AutoUpdateChecker.resetForTest(RuntimeEnvironment.getApplication());
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        WebViewCompat.resetCacheForTesting();
        ShadowConfigurableWebView.resetConfig();
        ShadowConfigurableWebSettings.defaultUserAgent = "";
        MainActivityEinkTest.ShadowServiceWorkerController.attempts = 0;
        MainActivityEinkTest.ShadowServiceWorkerController.broken = false;
    }

    @After
    public void tearDown() {
        AutoUpdateChecker.resetForTest(RuntimeEnvironment.getApplication());
        WebViewCompat.resetCacheForTesting();
        ShadowConfigurableWebView.resetConfig();
        ShadowConfigurableWebSettings.defaultUserAgent = "";
    }

    @Test
    public void legacyChromiumShowsFriendlyGuidanceAndAllowsBrowserOrSessionBypass() {
        configureWebView("com.google.android.webview", "74.0.3729.185",
                "Mozilla/5.0 (Linux; Android 9; wv) AppleWebKit/537.36 Chrome/74.0.3729.185 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            TextView msg = findVisibleTextContaining(content, "Chromium v74");
            assertNotNull("Expected legacy WebView guidance naming Chromium v74", msg);
            Button einkBtn = findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）");
            Button browserBtn = findVisibleButton(content, "用系统浏览器打开");
            Button continueBtn = findVisibleButton(content, "仍尝试继续打开");
            assertNotNull(einkBtn);
            assertNotNull(browserBtn);
            assertNotNull(continueBtn);

            browserBtn.performClick();
            Intent browser = shadowOf(activity).getNextStartedActivity();
            assertNotNull(browser);
            assertEquals(Intent.ACTION_VIEW, browser.getAction());
            assertEquals(SERVER + "/", browser.getDataString());

            continueBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test
    public void legacyChromiumCanSwitchDirectlyToEinkShelf() {
        configureWebView("com.google.android.webview", "79.0.3945.136",
                "Mozilla/5.0 (Linux; Android 10; wv) AppleWebKit/537.36 Chrome/79.0.3945.136 Mobile Safari/537.36");
        AppBootstrapPrefs prefs = remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            Button einkBtn = findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）");
            assertNotNull(einkBtn);
            einkBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertTrue(prefs.isEinkMode());
            assertEquals(SERVER + "/eink", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test
    public void huaweiArkWebWithLowPackageVersionLoadsStandardShelfWithoutWarning() {
        configureWebView("com.huawei.webview", "15.0.1.300",
                "Mozilla/5.0 (Linux; Android 12; ALN-AL00) AppleWebKit/537.36 Chrome/114.0.0.0 HuaweiBrowser/15.0.1.300 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            assertNull(findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test
    public void einkModeNeverBlockedByLegacySpaMinimumAndSkipsReaderReturnInjection() {
        configureWebView("com.google.android.webview", "74.0.3729.185",
                "Mozilla/5.0 (Linux; Android 9; wv) AppleWebKit/537.36 Chrome/74.0.3729.185 Mobile Safari/537.36");
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useEinkRemote(SERVER);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView view = shelf(activity);
            String einkUrl = SERVER + "/eink";
            assertEquals(einkUrl, shadowOf(view).getLastLoadedUrl());

            ShadowConfigurableWebView.evaluatedScripts.clear();
            view.getWebViewClient().onPageStarted(view, einkUrl, null);
            view.getWebViewClient().onPageFinished(view, einkUrl);
            shadowOf(Looper.getMainLooper()).idle();

            boolean injectedBridge = false;
            boolean injectedReaderReturn = false;
            for (String script : ShadowConfigurableWebView.evaluatedScripts) {
                if (script != null && script.contains("__mangaAlphaReaderBridge")) injectedBridge = true;
                if (script != null && script.contains("__mangaAlphaReaderReturn")) injectedReaderReturn = true;
            }
            assertTrue("SPA bridge should still run for native reader interception", injectedBridge);
            assertFalse("/eink must skip reader-return.js injection", injectedReaderReturn);
        }
    }

    @Test
    public void fatalUiSyntaxErrorShowsFriendlyGuidanceAndSurvivesPageFinished() {
        configureWebView("com.vendor.webview", "2.0.0",
                "Mozilla/5.0 (Linux; Android 10; wv) AppleWebKit/537.36 Mobile Safari/537.36");
        AppBootstrapPrefs prefs = remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView view = shelf(activity);
            String pageUrl = SERVER + "/?standard=1";
            view.getWebViewClient().onPageStarted(view, pageUrl, null);

            ConsoleMessage syntaxErr = new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR);
            view.getWebChromeClient().onConsoleMessage(syntaxErr);
            view.getWebViewClient().onPageCommitVisible(view, pageUrl);
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();

            View content = activity.findViewById(android.R.id.content);
            assertNotNull(findVisibleTextContaining(content, "SyntaxError"));
            Button einkBtn = findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）");
            assertNotNull(einkBtn);

            einkBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertTrue(prefs.isEinkMode());
            assertEquals(SERVER + "/eink", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test
    public void unmountedAppCheckTriggersAfterGenericSyntaxErrorButNeverOnHealthySlowPage() {
        configureWebView("com.vendor.webview", "2.0.0",
                "Mozilla/5.0 (Linux; Android 10; wv) AppleWebKit/537.36 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView view = shelf(activity);
            String pageUrl = SERVER + "/?standard=1";

            // Healthy slow page with no SyntaxError must never show fallback even if #app still shows splash.
            ShadowConfigurableWebView.nextAppMountProbeResult = "\"unmounted\"";
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull(findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            // Page-level SyntaxError + #app unmounted on onPageFinished must show friendly fallback.
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token",
                    pageUrl,
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();

            View content = activity.findViewById(android.R.id.content);
            assertNotNull(findVisibleTextContaining(content, "SyntaxError"));
            assertNotNull(findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）"));
        }
    }

    @Test
    public void modernChromiumUiSyntaxErrorVerifiesAppMountBeforeShowingGuidance() {
        configureWebView("com.google.android.webview", "114.0.5735.196",
                "Mozilla/5.0 (Linux; Android 13; wv) AppleWebKit/537.36 Chrome/114.0.5735.196 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView view = shelf(activity);
            String pageUrl = SERVER + "/?standard=1";

            // 1. Runtime JSON.parse SyntaxError from /ui/app.js on Chromium >= 80 must NOT immediately
            // show the legacy WebView overlay; instead it verifies #app mount status.
            ShadowConfigurableWebView.evaluatedScripts.clear();
            ShadowConfigurableWebView.nextAppMountProbeResult = "\"mounted\"";
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '<', \"<html>\" is not valid JSON",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Chromium >= 80 must not pop legacy overlay immediately on /ui/app.js SyntaxError",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            view.getWebViewClient().onPageCommitVisible(view, pageUrl);
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertTrue("Expected #app mount probe after /ui/app.js SyntaxError on Chromium >= 80",
                    ShadowConfigurableWebView.evaluatedScripts.stream()
                            .anyMatch(s -> s != null && s.contains("document.getElementById('app')")));
            assertNull("Mounted SPA must not show legacy WebView overlay after runtime SyntaxError",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            // 2. Post-load runtime SyntaxError from /ui/app.js while SPA is mounted also stays silent.
            ShadowConfigurableWebView.evaluatedScripts.clear();
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected end of JSON input",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            shadowOf(Looper.getMainLooper()).idle();
            assertTrue("Post-load SyntaxError should probe #app mount state",
                    ShadowConfigurableWebView.evaluatedScripts.stream()
                            .anyMatch(s -> s != null && s.contains("document.getElementById('app')")));
            assertNull("Mounted SPA must stay visible after post-load runtime SyntaxError",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            // 3. If #app truly failed to mount after /ui/app.js SyntaxError, guidance is shown.
            ShadowConfigurableWebView.nextAppMountProbeResult = "\"unmounted\"";
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);
            assertNotNull(findVisibleTextContaining(content, "SyntaxError"));
            assertNotNull(findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）"));
        }
    }

    @Test
    public void continueLegacyBypassPersistsAcrossNavigationsAndSuppressesSyntaxErrorOverlays() {
        // 1. Pre-load legacy Chromium < 80 bypass suppresses subsequent /ui/app.js SyntaxError overlays.
        configureWebView("com.google.android.webview", "74.0.3729.185",
                "Mozilla/5.0 (Linux; Android 9; wv) AppleWebKit/537.36 Chrome/74.0.3729.185 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            Button continueBtn = findVisibleButton(activity.findViewById(android.R.id.content), "仍尝试继续打开");
            assertNotNull(continueBtn);
            continueBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            WebView view = shelf(activity);
            String firstUrl = SERVER + "/?standard=1";
            ShadowConfigurableWebView.nextAppMountProbeResult = "\"unmounted\"";
            view.getWebViewClient().onPageStarted(view, firstUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageCommitVisible(view, firstUrl);
            view.getWebViewClient().onPageFinished(view, firstUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Legacy bypass must suppress immediate /ui/app.js SyntaxError overlay",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            // Navigating to another full page must NOT clear legacyWebViewBypassed.
            String secondUrl = SERVER + "/libraries";
            view.getWebViewClient().onPageStarted(view, secondUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageCommitVisible(view, secondUrl);
            view.getWebViewClient().onPageFinished(view, secondUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Full-page navigation must keep legacyWebViewBypassed active",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));
        }

        // 2. Dismissing a SyntaxError overlay via "仍尝试继续打开" also survives subsequent full-page navigations.
        WebViewCompat.resetCacheForTesting();
        ShadowConfigurableWebView.resetConfig();
        configureWebView("com.vendor.webview", "2.0.0",
                "Mozilla/5.0 (Linux; Android 10; wv) AppleWebKit/537.36 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            WebView view = shelf(activity);
            String firstUrl = SERVER + "/?standard=1";
            view.getWebViewClient().onPageStarted(view, firstUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageFinished(view, firstUrl);
            shadowOf(Looper.getMainLooper()).idle();

            Button continueBtn = findVisibleButton(activity.findViewById(android.R.id.content), "仍尝试继续打开");
            assertNotNull(continueBtn);
            continueBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertNull(findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));

            String nextUrl = SERVER + "/series/s1";
            ShadowConfigurableWebView.nextAppMountProbeResult = "\"unmounted\"";
            view.getWebViewClient().onPageStarted(view, nextUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageCommitVisible(view, nextUrl);
            view.getWebViewClient().onPageFinished(view, nextUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Bypassing SyntaxError overlay must persist across regular full-page navigations",
                    findVisibleButton(activity.findViewById(android.R.id.content), "切换电纸书极简书架（兼容旧机型）"));
        }
    }

    @Test
    public void legacyWebViewBypassPersistsAcrossActivitySaveAndRestore() {
        configureWebView("com.google.android.webview", "74.0.3729.185",
                "Mozilla/5.0 (Linux; Android 9; wv) AppleWebKit/537.36 Chrome/74.0.3729.185 Mobile Safari/537.36");
        remoteStandardPreferences();

        // 1. Without clicking bypass, saving & restoring state still shows the legacy guidance overlay.
        Bundle notBypassedState = new Bundle();
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            assertNotNull(findVisibleButton(activity.findViewById(android.R.id.content), "仍尝试继续打开"));
            controller.saveInstanceState(notBypassedState);
        }
        assertFalse(notBypassedState.getBoolean("legacy_webview_bypassed", true));

        try (ActivityController<MainActivity> recreated =
                     Robolectric.buildActivity(MainActivity.class).setup(notBypassedState)) {
            MainActivity activity = recreated.get();
            shadowOf(Looper.getMainLooper()).idle();
            assertNotNull("Unbypassed recreate must still show legacy WebView guidance",
                    findVisibleButton(activity.findViewById(android.R.id.content), "仍尝试继续打开"));
        }

        // 2. After clicking "仍尝试继续打开", saving & restoring Bundle must NOT re-show the guidance overlay.
        Bundle bypassedState = new Bundle();
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            Button continueBtn = findVisibleButton(activity.findViewById(android.R.id.content), "仍尝试继续打开");
            assertNotNull(continueBtn);
            continueBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());

            controller.saveInstanceState(bypassedState);
        }
        assertTrue(bypassedState.getBoolean("legacy_webview_bypassed", false));

        try (ActivityController<MainActivity> recreated =
                     Robolectric.buildActivity(MainActivity.class).setup(bypassedState)) {
            MainActivity activity = recreated.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);
            assertNull("Restored bypass must not re-show legacy Chromium guidance",
                    findVisibleTextContaining(content, "Chromium v74"));
            assertNull("Restored bypass must not show continue-legacy button again",
                    findVisibleButton(content, "仍尝试继续打开"));
            assertNull("Restored bypass must not show switch-eink button again",
                    findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）"));

            WebView view = shelf(activity);
            String pageUrl = SERVER + "/?standard=1";
            assertEquals(pageUrl, shadowOf(view).getLastLoadedUrl());

            // Subsequent SyntaxError on restored activity also stays suppressed.
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebChromeClient().onConsoleMessage(new ConsoleMessage(
                    "Uncaught SyntaxError: Unexpected token '?'",
                    SERVER + "/ui/app.js?v=deadbeef",
                    1,
                    ConsoleMessage.MessageLevel.ERROR));
            view.getWebViewClient().onPageCommitVisible(view, pageUrl);
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertNull("Restored bypass must keep SyntaxError guidance suppressed",
                    findVisibleButton(content, "切换电纸书极简书架（兼容旧机型）"));
        }
    }

    @Test
    public void settingsActivityShowsGentleHintBelowChromium95() {
        configureWebView("com.google.android.webview", "84.0.4147.125",
                "Mozilla/5.0 (Linux; Android 10; wv) AppleWebKit/537.36 Chrome/84.0.4147.125 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);
            TextView hint = findVisibleTextContaining(content, "Chromium v84");
            assertNotNull("SettingsActivity should warn when Chromium < 95", hint);
            assertTrue(hint.getText().toString().contains("Chromium 95+"));
        }
    }

    @Test
    public void settingsActivityHidesHintForHuaweiArkWebChromium114() {
        configureWebView("com.huawei.webview", "15.0.1.300",
                "Mozilla/5.0 (Linux; Android 12; ALN-AL00) AppleWebKit/537.36 Chrome/114.0.0.0 HuaweiBrowser/15.0.1.300 Mobile Safari/537.36");
        remoteStandardPreferences();

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);
            assertNull(findVisibleTextContaining(content, "内置网页阅读器需要 Chromium 95+"));
        }
    }

    private static void configureWebView(String packageName, String versionName, String userAgent) {
        PackageInfo info = new PackageInfo();
        info.packageName = packageName;
        info.versionName = versionName;
        ShadowConfigurableWebView.currentPackage = info;
        ShadowConfigurableWebView.initialUserAgent = userAgent;
        ShadowConfigurableWebSettings.defaultUserAgent = userAgent;
    }

    private static AppBootstrapPrefs remoteStandardPreferences() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(RuntimeEnvironment.getApplication());
        prefs.useRemote(SERVER);
        return prefs;
    }

    private static WebView shelf(MainActivity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        ViewGroup frame = (ViewGroup) content.getChildAt(0);
        ViewGroup viewer = (ViewGroup) frame.getChildAt(0);
        return (WebView) viewer.getChildAt(0);
    }

    private static TextView findVisibleTextContaining(View view, String substring) {
        if (view == null || view.getVisibility() != View.VISIBLE) return null;
        if (view instanceof TextView tv && !(view instanceof Button)) {
            if (tv.getText() != null && tv.getText().toString().contains(substring)) return tv;
        }
        if (view instanceof ViewGroup parent) {
            for (int i = 0; i < parent.getChildCount(); i++) {
                TextView found = findVisibleTextContaining(parent.getChildAt(i), substring);
                if (found != null) return found;
            }
        }
        return null;
    }

    private static Button findVisibleButton(View view, String exactLabel) {
        if (view == null || view.getVisibility() != View.VISIBLE) return null;
        if (view instanceof Button btn) {
            if (btn.getText() != null && exactLabel.equals(btn.getText().toString())) return btn;
        }
        if (view instanceof ViewGroup parent) {
            for (int i = 0; i < parent.getChildCount(); i++) {
                Button found = findVisibleButton(parent.getChildAt(i), exactLabel);
                if (found != null) return found;
            }
        }
        return null;
    }

    @Implements(WebView.class)
    public static class ShadowConfigurableWebView extends ShadowWebView {
        static PackageInfo currentPackage;
        static String initialUserAgent = "";
        static String nextAppMountProbeResult;
        static final List<String> evaluatedScripts = new ArrayList<>();

        static void resetConfig() {
            currentPackage = new PackageInfo();
            initialUserAgent = "";
            nextAppMountProbeResult = null;
            evaluatedScripts.clear();
        }

        @Implementation
        protected static PackageInfo getCurrentWebViewPackage() {
            return currentPackage;
        }

        @Override
        @Implementation
        protected WebSettings getSettings() {
            WebSettings settings = super.getSettings();
            if (initialUserAgent != null && !initialUserAgent.isEmpty()) {
                String current = settings.getUserAgentString();
                if (current == null || current.isEmpty() || !current.contains("FK115Android/1")) {
                    settings.setUserAgentString(initialUserAgent);
                }
            }
            return settings;
        }

        @Override
        @Implementation
        protected void evaluateJavascript(String script, ValueCallback<String> callback) {
            evaluatedScripts.add(script);
            if (callback != null && nextAppMountProbeResult != null
                    && script != null && script.contains("document.getElementById('app')")) {
                callback.onReceiveValue(nextAppMountProbeResult);
                return;
            }
            super.evaluateJavascript(script, callback);
        }
    }

    @Implements(WebSettings.class)
    public static class ShadowConfigurableWebSettings {
        static String defaultUserAgent = "";

        @Implementation
        protected static String getDefaultUserAgent(Context context) {
            return defaultUserAgent;
        }
    }
}
