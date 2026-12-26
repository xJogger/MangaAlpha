package io.github.xjogger.fakekomga115;

import android.app.Application;
import android.app.Notification;
import android.content.Context;
import android.content.pm.PackageInfo;
import android.os.Looper;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.ValueCallback;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.widget.Button;

import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry;
import io.github.xjogger.fakekomga115.i18n.AppLocaleDescriptor;
import io.github.xjogger.fakekomga115.i18n.AppStrings;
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
import org.robolectric.android.controller.ServiceController;
import org.robolectric.annotation.Config;
import org.robolectric.annotation.Implementation;
import org.robolectric.annotation.Implements;
import org.robolectric.shadows.ShadowWebView;

import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        StandardWebViewLanguageSyncTest.ShadowLanguageSyncWebView.class,
        WebViewCompatUiTest.ShadowConfigurableWebSettings.class,
        MainActivityEinkTest.ShadowServiceWorkerController.class
})
public class StandardWebViewLanguageSyncTest {
    private static final String SERVER = "https://manga.example.com";
    private static final String MODERN_UA =
            "Mozilla/5.0 (Linux; Android 14; wv) AppleWebKit/537.36 Chrome/120.0.6099.144 Mobile Safari/537.36";

    private Application app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        clearState();
        AutoUpdateChecker.resetForTest(app);
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        WebViewCompat.resetCacheForTesting();
        ShadowLanguageSyncWebView.resetState();
        PackageInfo info = new PackageInfo();
        info.packageName = "com.google.android.webview";
        info.versionName = "120.0.6099.144";
        ShadowLanguageSyncWebView.currentPackage = info;
        ShadowLanguageSyncWebView.initialUserAgent = MODERN_UA;
        WebViewCompatUiTest.ShadowConfigurableWebSettings.defaultUserAgent = MODERN_UA;
        MainActivityEinkTest.ShadowServiceWorkerController.attempts = 0;
        MainActivityEinkTest.ShadowServiceWorkerController.broken = false;
    }

    @After
    public void tearDown() {
        clearState();
        AutoUpdateChecker.resetForTest(app);
        WebViewCompat.resetCacheForTesting();
        ShadowLanguageSyncWebView.resetState();
        WebViewCompatUiTest.ShadowConfigurableWebSettings.defaultUserAgent = "";
    }

    private void clearState() {
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        AppLanguageRegistry.resetToBuiltInsForTest();
        AppStrings.resetForTest();
    }

    @Test
    public void jsBridgeSynchronizesLanguageBidirectionallyNormalizesInvalidInputAndPreventsLoops() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote(SERVER);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            WebView view = shelf(activity);
            String pageUrl = SERVER + "/?standard=1";
            view.getWebViewClient().onPageStarted(view, pageUrl, null);
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();

            Object maBridgeObj = ShadowLanguageSyncWebView.jsInterfaces.get("MangaAlphaAndroid");
            Object fkBridgeObj = ShadowLanguageSyncWebView.jsInterfaces.get("FK115AndroidBridge");
            assertNotNull("Expected MangaAlphaAndroid JS interface", maBridgeObj);
            assertNotNull("Expected FK115AndroidBridge JS interface", fkBridgeObj);

            MainActivity.MangaAlphaAndroid maBridge = (MainActivity.MangaAlphaAndroid) maBridgeObj;
            MainActivity.AndroidBridge fkBridge = (MainActivity.AndroidBridge) fkBridgeObj;

            assertEquals("zh-CN", maBridge.getUiLang());
            assertEquals("zh-CN", fkBridge.getAppLanguage());
            assertEquals(1, countLangSyncScripts(ShadowLanguageSyncWebView.evaluatedScripts));

            // Duplicate onPageFinished for the same document without language change must NOT re-inject.
            view.getWebViewClient().onPageFinished(view, pageUrl);
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(1, countLangSyncScripts(ShadowLanguageSyncWebView.evaluatedScripts));

            // Web -> Native via MangaAlphaAndroid.setUiLang("en") must persist without echoing JS back (anti-loop).
            ShadowLanguageSyncWebView.evaluatedScripts.clear();
            maBridge.setUiLang("en");
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals("en", prefs.uiLang());
            assertEquals("en", AppStrings.currentLanguage());
            assertEquals("en", maBridge.getUiLang());
            assertEquals("en", fkBridge.getAppLanguage());
            assertEquals("Web-initiated language change must not echo sync JS back",
                    0, countLangSyncScripts(ShadowLanguageSyncWebView.evaluatedScripts));

            // Invalid / malicious input normalizes back to "zh-CN".
            maBridge.setUiLang("en'; alert(1)//");
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals("zh-CN", prefs.uiLang());
            assertEquals("zh-CN", AppStrings.currentLanguage());
            assertEquals("zh-CN", maBridge.getUiLang());

            // FK115AndroidBridge.setAppLanguage alias works identically.
            fkBridge.setAppLanguage("EN");
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals("en", prefs.uiLang());
            assertEquals("en", AppStrings.currentLanguage());

            // Native -> Web (e.g., returning from SettingsActivity / EinkBookshelfActivity):
            // injects safe JSON-quoted sync script once and skips on repeat onResume.
            ShadowLanguageSyncWebView.evaluatedScripts.clear();
            AppStrings.setLanguage(app, "zh-CN");
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(1, countLangSyncScripts(ShadowLanguageSyncWebView.evaluatedScripts));
            String syncScript = lastLangSyncScript(ShadowLanguageSyncWebView.evaluatedScripts);
            assertNotNull(syncScript);
            assertTrue(syncScript.contains("fk115_ui_lang"));
            assertTrue(syncScript.contains("window.__MA_SET_LANG__"));
            assertTrue(syncScript.contains("\"zh-CN\""));

            // Returning via onResume with unchanged language must NOT re-inject.
            ShadowLanguageSyncWebView.evaluatedScripts.clear();
            controller.pause().resume();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals(0, countLangSyncScripts(ShadowLanguageSyncWebView.evaluatedScripts));
        }
    }

    @Test
    public void jsBridgeRejectsCrossOriginUrlAndEscapesSyncScriptSafely() {
        String maliciousScript = MainActivity.buildWebViewLanguageSyncScript("en\";alert(1);//");
        assertTrue(maliciousScript.contains("\"zh-CN\""));
        assertFalse(maliciousScript.contains("alert(1)"));

        // Verify pure ES5 /reader/* fallback branch updates documentElement.lang, dataset.readerUiLang,
        // and dispatches reader-lang-change when neither global hook is installed.
        String enScript = MainActivity.buildWebViewLanguageSyncScript("en");
        assertTrue(enScript.contains("window.__MA_SET_LANG__"));
        assertTrue(enScript.contains("window.__fk115SetUiLangFromNative"));
        assertTrue(enScript.contains("else{if(d){d.lang=l;if(d.dataset){d.dataset.readerUiLang=l;}}"));
        assertTrue(enScript.contains("window.dispatchEvent(new Event('reader-lang-change'))"));
        assertFalse("Sync script must remain pure ES5 (no const)", enScript.contains("const "));
        assertFalse("Sync script must remain pure ES5 (no let)", enScript.contains("let "));
        assertFalse("Sync script must remain pure ES5 (no arrow functions)", enScript.contains("=>"));
        assertFalse("Sync script must remain pure ES5 (no optional chaining)", enScript.contains("?."));
        assertFalse("Sync script must remain pure ES5 (no nullish coalescing)", enScript.contains("??"));

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote(SERVER);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            WebView view = shelf(activity);
            assertNotNull(view);
            ShadowLanguageSyncWebView.forcedUrl = "https://evil.example.com/phish";

            MainActivity.MangaAlphaAndroid maBridge =
                    (MainActivity.MangaAlphaAndroid) ShadowLanguageSyncWebView.jsInterfaces.get("MangaAlphaAndroid");
            assertNotNull(maBridge);
            maBridge.setUiLang("en");
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals("Cross-origin WebView must not mutate native ui_lang", "zh-CN", prefs.uiLang());
            assertEquals("zh-CN", AppStrings.currentLanguage());
        }
    }

    @Test
    public void settingsActivityDynamicallyRendersRegisteredLocalesAndReaderServiceTranslatesNotification() {
        AppLanguageRegistry.registerLocale(
                new AppLocaleDescriptor("zh-TW", "繁體中文", Locale.TRADITIONAL_CHINESE, false, Collections::emptyMap)
        );
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote(SERVER);

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            Button zhBtn = findVisibleButton(content, "简体中文");
            Button enBtn = findVisibleButton(content, "English");
            Button twBtn = findVisibleButton(content, "繁體中文");
            assertNotNull(zhBtn);
            assertNotNull(enBtn);
            assertNotNull(twBtn);
            assertTrue(zhBtn.isSelected());

            enBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertEquals("en", prefs.uiLang());
            assertEquals("en", AppStrings.currentLanguage());
        }

        // Verify ReaderService notification renders via AppStrings in both en and zh-CN.
        ServiceController<ReaderService> svcCtrl = Robolectric.buildService(ReaderService.class).create();
        try {
            ReaderService service = svcCtrl.get();
            Notification enNotif = service.buildNotification();
            assertEquals("MangaAlpha is running",
                    String.valueOf(enNotif.extras.getCharSequence(Notification.EXTRA_TITLE)));
            assertEquals("Local only · Expand for Settings / Stop",
                    String.valueOf(enNotif.extras.getCharSequence(Notification.EXTRA_TEXT)));
            assertEquals("Phone Settings", String.valueOf(enNotif.actions[0].title));
            assertEquals("Stop", String.valueOf(enNotif.actions[1].title));

            AppStrings.setLanguage(app, "zh-CN");
            shadowOf(Looper.getMainLooper()).idle();
            Notification zhNotif = service.buildNotification();
            assertEquals("MangaAlpha 正在运行",
                    String.valueOf(zhNotif.extras.getCharSequence(Notification.EXTRA_TITLE)));
            assertEquals("手机端设置", String.valueOf(zhNotif.actions[0].title));
            assertEquals("停止", String.valueOf(zhNotif.actions[1].title));
        } finally {
            svcCtrl.destroy();
        }
    }

    private static WebView shelf(MainActivity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        ViewGroup frame = (ViewGroup) content.getChildAt(0);
        ViewGroup viewer = (ViewGroup) frame.getChildAt(0);
        return (WebView) viewer.getChildAt(0);
    }

    private static int countLangSyncScripts(List<String> scripts) {
        int count = 0;
        for (String script : scripts) {
            if (script != null && script.contains("fk115_ui_lang") && script.contains("__MA_SET_LANG__")) {
                count++;
            }
        }
        return count;
    }

    private static String lastLangSyncScript(List<String> scripts) {
        String last = null;
        for (String script : scripts) {
            if (script != null && script.contains("fk115_ui_lang") && script.contains("__MA_SET_LANG__")) {
                last = script;
            }
        }
        return last;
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
    public static class ShadowLanguageSyncWebView extends ShadowWebView {
        static PackageInfo currentPackage;
        static String initialUserAgent = "";
        static String forcedUrl;
        static final List<String> evaluatedScripts = new ArrayList<>();
        static final Map<String, Object> jsInterfaces = new LinkedHashMap<>();

        static void resetState() {
            currentPackage = new PackageInfo();
            initialUserAgent = "";
            forcedUrl = null;
            evaluatedScripts.clear();
            jsInterfaces.clear();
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
        protected void addJavascriptInterface(Object obj, String interfaceName) {
            jsInterfaces.put(interfaceName, obj);
            super.addJavascriptInterface(obj, interfaceName);
        }

        @Override
        @Implementation
        protected String getUrl() {
            if (forcedUrl != null) return forcedUrl;
            return super.getUrl();
        }

        @Override
        @Implementation
        protected void evaluateJavascript(String script, ValueCallback<String> callback) {
            evaluatedScripts.add(script);
            super.evaluateJavascript(script, callback);
        }
    }
}
