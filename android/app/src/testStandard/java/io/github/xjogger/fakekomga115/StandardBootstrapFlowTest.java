package io.github.xjogger.fakekomga115;

import android.app.Application;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.os.Looper;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.WebView;
import android.widget.Button;
import android.widget.EditText;
import android.widget.TextView;

import io.github.xjogger.fakekomga115.mihon.StandardMihonActivity;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.WebViewCompat;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;

import java.io.File;
import java.io.FileOutputStream;
import java.nio.charset.StandardCharsets;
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
public class StandardBootstrapFlowTest {
    private static final String SERVER = "https://manga.example.com";
    private static final String MODERN_UA =
            "Mozilla/5.0 (Linux; Android 14; wv) AppleWebKit/537.36 Chrome/120.0.6099.144 Mobile Safari/537.36";

    private Application app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        WebViewCompat.resetCacheForTesting();
        WebViewCompatUiTest.ShadowConfigurableWebView.resetConfig();
        configureWebView("com.google.android.webview", "120.0.6099.144", MODERN_UA);
        MainActivityEinkTest.ShadowServiceWorkerController.attempts = 0;
        MainActivityEinkTest.ShadowServiceWorkerController.broken = false;
        clearBootstrapAndLocalState();
    }

    @After
    public void tearDown() {
        clearBootstrapAndLocalState();
        WebViewCompat.resetCacheForTesting();
        WebViewCompatUiTest.ShadowConfigurableWebView.resetConfig();
        WebViewCompatUiTest.ShadowConfigurableWebSettings.defaultUserAgent = "";
    }

    @Test
    public void freshInstallShowsSingleWebShellCardOpensSettingsAndConnectsStandardShelf() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        assertEquals(AppBootstrapPrefs.Mode.UNSET, prefs.mode());
        assertFalse(AppBootstrapPrefs.hasExistingLibrary(app));

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            List<EditText> inputs = collectVisibleEditTexts(content);
            assertEquals("Fresh bootstrap must render exactly one server URL input", 1, inputs.size());
            EditText urlInput = inputs.get(0);
            assertEquals("https://manga.example.com", String.valueOf(urlInput.getHint()));

            assertNotNull(findVisibleTextContaining(content, "连接远程服务器（网页壳模式）"));
            assertNotNull(findVisibleTextContaining(content, "输入 MangaAlpha 服务器地址即可使用完整书架与原生 Mihon 阅读器。"));

            List<Button> connectButtons = collectVisibleButtons(content, "连接服务器");
            assertEquals("Fresh bootstrap must render exactly one primary connect button", 1, connectButtons.size());
            Button connectBtn = connectButtons.get(0);

            Button otherModesBtn = findVisibleButton(content, "其他运行模式（本机服务端 / 电纸书）· 打开手机端设置");
            assertNotNull("Fresh bootstrap must expose secondary settings entry", otherModesBtn);

            assertNull("Legacy local bootstrap button must not appear on first screen",
                    findVisibleButton(content, "启动本机书库"));
            assertNull("Legacy e-ink bootstrap card must not appear on first screen",
                    findVisibleTextContaining(content, "电纸书模式（连接远程服务器）"));
            assertNull("Legacy local bootstrap card must not appear on first screen",
                    findVisibleTextContaining(content, "服务器 + 阅读器模式（本机内嵌服务）"));
            assertNull("Existing local library hint must be hidden on clean install",
                    findVisibleTextContaining(content, "检测到已有本机书库"));
            assertNull("Legacy WebView emergency button must stay hidden during bootstrap",
                    findVisibleButton(content, "切换电纸书原生纯黑白书架（零 WebView 兼容）"));

            // Secondary bottom entry opens SettingsActivity.
            otherModesBtn.performClick();
            Intent settingsIntent = shadowOf(activity).getNextStartedActivity();
            assertNotNull(settingsIntent);
            assertEquals(SettingsActivity.class.getName(), settingsIntent.getComponent().getClassName());

            // Invalid URL shows input error and stays UNSET.
            urlInput.setText("not a url");
            connectBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();
            assertNotNull(urlInput.getError());
            assertEquals(AppBootstrapPrefs.Mode.UNSET, prefs.mode());

            // Valid URL connects in standard remote web-shell mode and loads /?standard=1.
            urlInput.setText(SERVER);
            connectBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
            assertFalse(prefs.isEinkMode());
            assertEquals(SERVER, prefs.remoteUrl());
            assertEquals(SERVER + "/?standard=1", shadowOf(shelf(activity)).getLastLoadedUrl());
        }
    }

    @Test
    public void existingLocalLibraryHintAppearsOnUnsetAndCanBeEnabledViaSettings() throws Exception {
        File dbFile = new File(app.getFilesDir(), "data/mangaalpha.db");
        assertTrue(dbFile.getParentFile().mkdirs() || dbFile.getParentFile().isDirectory());
        try (FileOutputStream out = new FileOutputStream(dbFile)) {
            out.write("sqlite-placeholder".getBytes(StandardCharsets.UTF_8));
        }
        assertTrue(AppBootstrapPrefs.hasExistingLibrary(app));

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        assertEquals(AppBootstrapPrefs.Mode.UNSET, prefs.mode());

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(
                    content, "检测到已有本机书库，可前往「手机端设置」继续启用本机服务端模式。"));
            assertNull("Bootstrap must keep local mode tucked inside SettingsActivity",
                    findVisibleButton(content, "启动本机书库"));

            Button otherModesBtn = findVisibleButton(content, "其他运行模式（本机服务端 / 电纸书）· 打开手机端设置");
            assertNotNull(otherModesBtn);
            otherModesBtn.performClick();
            Intent settingsIntent = shadowOf(activity).getNextStartedActivity();
            assertNotNull(settingsIntent);
            assertEquals(SettingsActivity.class.getName(), settingsIntent.getComponent().getClassName());
        }

        // User enables embedded local server mode inside SettingsActivity.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "尚未配置服务器地址"));
            Button localBtn = findVisibleButton(content, "本机内嵌服务端模式（服务器 + 阅读器）");
            assertNotNull(localBtn);
            localBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
            assertFalse(prefs.isEinkMode());
            Intent viewerIntent = shadowOf(settings).getNextStartedActivity();
            assertNotNull(viewerIntent);
            assertEquals(StandardMihonActivity.class.getName(), viewerIntent.getComponent().getClassName());
            assertTrue(settings.isFinishing());
        }
    }

    @Test
    public void existingLocalAndEinkUsersKeepPersistedModeWithoutBootstrapReset() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);

        // 1. Persisted LOCAL user upgrades without resetting or showing bootstrap card.
        prefs.useLocal();
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
            assertFalse(prefs.isEinkMode());
            assertNull(findVisibleTextContaining(content, "连接远程服务器（网页壳模式）"));
            assertTrue(collectVisibleEditTexts(content).isEmpty());
            assertNotNull(findVisibleTextContaining(content, "正在启动本机书库…"));
            Intent serviceIntent = shadowOf(app).getNextStartedService();
            assertNotNull("LOCAL user must launch ReaderService directly", serviceIntent);
            assertEquals(ReaderService.class.getName(), serviceIntent.getComponent().getClassName());
        }

        // 2. Persisted REMOTE + einkMode=true user upgrades without resetting and launches native EinkBookshelfActivity.
        prefs.useEinkRemote(SERVER);
        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
            assertTrue(prefs.isEinkMode());
            Intent launched = shadowOf(activity).getNextStartedActivity();
            assertNotNull(launched);
            assertEquals(EinkBookshelfActivity.class.getName(), launched.getComponent().getClassName());
            assertTrue(activity.isFinishing());
        }
    }

    @Test
    public void settingsActivityLayersWebShellBeforeAdvancedModesAndSwitchesModesCleanly() {
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        assertEquals(AppBootstrapPrefs.Mode.UNSET, prefs.mode());

        // 1. Verify view hierarchy ordering and switch to default web-shell mode.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "尚未配置服务器地址"));
            List<View> ordered = collectVisibleViewsPreOrder(content);

            int inputIdx = indexOfVisibleEditText(ordered, "https://manga.example.com");
            int webShellIdx = indexOfVisibleButton(ordered, "网页壳模式（连接远程服务器 · 默认）");
            int advancedHeadingIdx = indexOfVisibleText(ordered, "进阶 / 兼容模式");
            int localIdx = indexOfVisibleButton(ordered, "本机内嵌服务端模式（服务器 + 阅读器）");
            int localEinkIdx = indexOfVisibleButton(ordered, "以电纸书原生纯黑白书架打开本机书库");
            int einkIdx = indexOfVisibleButton(ordered, "电纸书模式（连接远程服务器 · 兼容备用）");

            assertTrue("Expected remote URL EditText in mode card", inputIdx >= 0);
            assertTrue("Expected web shell option button", webShellIdx >= 0);
            assertTrue("Expected advanced/compat section heading", advancedHeadingIdx >= 0);
            assertTrue("Expected local embedded server button", localIdx >= 0);
            assertTrue("Expected local e-ink native bookshelf button", localEinkIdx >= 0);
            assertTrue("Expected e-ink fallback button", einkIdx >= 0);

            assertTrue("URL input must precede web-shell option", inputIdx < webShellIdx);
            assertTrue("Web-shell option must precede 进阶 / 兼容模式 heading", webShellIdx < advancedHeadingIdx);
            assertTrue("Local mode must follow 进阶 / 兼容模式 heading", advancedHeadingIdx < localIdx);
            assertTrue("Local e-ink mode must follow local mode", localIdx < localEinkIdx);
            assertTrue("E-ink fallback must follow local e-ink mode under 进阶 / 兼容模式", localEinkIdx < einkIdx);

            TextView einkSummary = findVisibleTextContaining(content, "mangaalpha-eink.apk");
            assertNotNull("E-ink fallback description should recommend standalone mangaalpha-eink.apk", einkSummary);

            EditText urlInput = (EditText) ordered.get(inputIdx);
            Button webShellBtn = (Button) ordered.get(webShellIdx);
            urlInput.setText(SERVER);
            webShellBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
            assertFalse(prefs.isEinkMode());
            assertEquals(SERVER, prefs.remoteUrl());
            Intent next = shadowOf(settings).getNextStartedActivity();
            assertNotNull(next);
            assertEquals(StandardMihonActivity.class.getName(), next.getComponent().getClassName());
            assertTrue(settings.isFinishing());
        }

        // 2. Verify web-shell status text and switch to local embedded server mode.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "当前使用网页壳模式（远程服务器）"));
            Button localBtn = findVisibleButton(content, "本机内嵌服务端模式（服务器 + 阅读器）");
            assertNotNull(localBtn);
            localBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
            assertFalse(prefs.isEinkMode());
            Intent next = shadowOf(settings).getNextStartedActivity();
            assertNotNull(next);
            assertEquals(StandardMihonActivity.class.getName(), next.getComponent().getClassName());
            assertTrue(settings.isFinishing());
        }

        // 3. Verify local status text and switch to e-ink compatibility mode.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "当前使用本机内嵌服务端模式"));
            Button einkBtn = findVisibleButton(content, "电纸书模式（连接远程服务器 · 兼容备用）");
            assertNotNull(einkBtn);
            einkBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
            assertTrue(prefs.isEinkMode());
            assertEquals(SERVER, prefs.remoteUrl());
            Intent next = shadowOf(settings).getNextStartedActivity();
            assertNotNull(next);
            assertEquals(EinkBookshelfActivity.class.getName(), next.getComponent().getClassName());
            assertTrue(settings.isFinishing());
        }

        // 4. Verify e-ink status text and switch to LOCAL + einkMode native bookshelf.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "当前使用电纸书模式"));
            Button localEinkBtn = findVisibleButton(content, "以电纸书原生纯黑白书架打开本机书库");
            assertNotNull(localEinkBtn);
            localEinkBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
            assertTrue(prefs.isEinkMode());
            Intent next = shadowOf(settings).getNextStartedActivity();
            assertNotNull(next);
            assertEquals(EinkBookshelfActivity.class.getName(), next.getComponent().getClassName());
            assertTrue(settings.isFinishing());
        }

        // 5. Verify LOCAL + einkMode status text.
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity settings = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = settings.findViewById(android.R.id.content);

            assertNotNull(findVisibleTextContaining(content, "当前使用本机内嵌服务端模式（原生电纸书书架）"));
        }
    }

    @Test
    public void legacyWebViewGuidanceKeepsEinkFallbackWithSingleEinkApkHint() {
        configureWebView("com.google.android.webview", "74.0.3729.185",
                "Mozilla/5.0 (Linux; Android 9; wv) AppleWebKit/537.36 Chrome/74.0.3729.185 Mobile Safari/537.36");
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote(SERVER);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            View content = activity.findViewById(android.R.id.content);

            TextView guidance = findVisibleTextContaining(content, "Chromium v74");
            assertNotNull(guidance);
            String body = guidance.getText().toString();
            assertEquals("mangaalpha-eink.apk hint must appear exactly once",
                    1, countOccurrences(body, "mangaalpha-eink.apk"));

            Button einkFallbackBtn = findVisibleButton(content, "切换电纸书原生纯黑白书架（零 WebView 兼容）");
            assertNotNull(einkFallbackBtn);
            einkFallbackBtn.performClick();
            shadowOf(Looper.getMainLooper()).idle();

            assertTrue(prefs.isEinkMode());
            Intent launched = shadowOf(activity).getNextStartedActivity();
            assertNotNull(launched);
            assertEquals(EinkBookshelfActivity.class.getName(), launched.getComponent().getClassName());
            assertTrue(activity.isFinishing());
        }
    }

    private void clearBootstrapAndLocalState() {
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        app.getSharedPreferences(ReaderService.PREFS, Context.MODE_PRIVATE).edit().clear().commit();
        deleteRecursively(new File(app.getFilesDir(), "data"));
        deleteRecursively(new File(app.getFilesDir(), "library"));
    }

    private static void configureWebView(String packageName, String versionName, String userAgent) {
        PackageInfo info = new PackageInfo();
        info.packageName = packageName;
        info.versionName = versionName;
        WebViewCompatUiTest.ShadowConfigurableWebView.currentPackage = info;
        WebViewCompatUiTest.ShadowConfigurableWebView.initialUserAgent = userAgent;
        WebViewCompatUiTest.ShadowConfigurableWebSettings.defaultUserAgent = userAgent;
    }

    private static WebView shelf(MainActivity activity) {
        ViewGroup content = activity.findViewById(android.R.id.content);
        ViewGroup frame = (ViewGroup) content.getChildAt(0);
        ViewGroup viewer = (ViewGroup) frame.getChildAt(0);
        return (WebView) viewer.getChildAt(0);
    }

    private static List<View> collectVisibleViewsPreOrder(View root) {
        List<View> out = new ArrayList<>();
        collectVisibleViewsPreOrder(root, out);
        return out;
    }

    private static void collectVisibleViewsPreOrder(View view, List<View> out) {
        if (view == null || view.getVisibility() != View.VISIBLE) return;
        out.add(view);
        if (view instanceof ViewGroup group) {
            for (int i = 0; i < group.getChildCount(); i++) {
                collectVisibleViewsPreOrder(group.getChildAt(i), out);
            }
        }
    }

    private static List<EditText> collectVisibleEditTexts(View root) {
        List<EditText> out = new ArrayList<>();
        for (View view : collectVisibleViewsPreOrder(root)) {
            if (view instanceof EditText et) out.add(et);
        }
        return out;
    }

    private static List<Button> collectVisibleButtons(View root, String exactLabel) {
        List<Button> out = new ArrayList<>();
        for (View view : collectVisibleViewsPreOrder(root)) {
            if (view instanceof Button btn && btn.getText() != null && exactLabel.equals(btn.getText().toString())) {
                out.add(btn);
            }
        }
        return out;
    }

    private static Button findVisibleButton(View root, String exactLabel) {
        List<Button> matches = collectVisibleButtons(root, exactLabel);
        return matches.isEmpty() ? null : matches.get(0);
    }

    private static TextView findVisibleTextContaining(View root, String substring) {
        for (View view : collectVisibleViewsPreOrder(root)) {
            if (view instanceof TextView tv && !(view instanceof Button)) {
                if (tv.getText() != null && tv.getText().toString().contains(substring)) return tv;
            }
        }
        return null;
    }

    private static int indexOfVisibleEditText(List<View> views, String expectedHint) {
        for (int i = 0; i < views.size(); i++) {
            if (views.get(i) instanceof EditText et && expectedHint.equals(String.valueOf(et.getHint()))) {
                return i;
            }
        }
        return -1;
    }

    private static int indexOfVisibleButton(List<View> views, String exactLabel) {
        for (int i = 0; i < views.size(); i++) {
            if (views.get(i) instanceof Button btn && btn.getText() != null
                    && exactLabel.equals(btn.getText().toString())) {
                return i;
            }
        }
        return -1;
    }

    private static int indexOfVisibleText(List<View> views, String exactText) {
        for (int i = 0; i < views.size(); i++) {
            if (views.get(i) instanceof TextView tv && !(tv instanceof Button)
                    && tv.getText() != null && exactText.equals(tv.getText().toString())) {
                return i;
            }
        }
        return -1;
    }

    private static int countOccurrences(String text, String needle) {
        int count = 0;
        int idx = 0;
        while ((idx = text.indexOf(needle, idx)) >= 0) {
            count++;
            idx += needle.length();
        }
        return count;
    }

    private static void deleteRecursively(File file) {
        if (file == null || !file.exists()) return;
        if (file.isDirectory()) {
            File[] children = file.listFiles();
            if (children != null) {
                for (File child : children) deleteRecursively(child);
            }
        }
        file.delete();
    }
}
