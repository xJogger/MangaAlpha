// INVARIANT(§6.1, §6.4, §6.12, §6.16)

package io.github.xjogger.fakekomga115;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.Insets;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.SystemClock;
import android.text.InputType;
import android.view.Gravity;
import android.view.View;
import android.view.Window;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.webkit.ConsoleMessage;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.JsPromptResult;
import android.webkit.JsResult;
import android.webkit.ServiceWorkerController;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry;
import io.github.xjogger.fakekomga115.i18n.AppStrings;
import io.github.xjogger.fakekomga115.reader.data.PersistedProgressEntry;
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;
import io.github.xjogger.fakekomga115.shell.EmbeddedServerBinding;
import io.github.xjogger.fakekomga115.shell.EndpointSession;
import io.github.xjogger.fakekomga115.shell.OriginWebRequests;
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore;
import io.github.xjogger.fakekomga115.shell.ReaderLaunchInterceptor;
import io.github.xjogger.fakekomga115.shell.ReaderPreferences;
import io.github.xjogger.fakekomga115.shell.ServerHttp;
import io.github.xjogger.fakekomga115.shell.ServerOrigin;
import io.github.xjogger.fakekomga115.shell.WebViewCompat;
import io.github.xjogger.fakekomga115.shell.WebViewDownloadBridge;
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker;
import io.github.xjogger.fakekomga115.updater.UpdateInstaller;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import java.util.Collections;
import java.util.concurrent.Executors;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.atomic.AtomicBoolean;
import mobile.Instance;

public final class MainActivity extends Activity {
    public static final String ACTION_OPEN_SETTINGS = "io.github.xjogger.mangaalpha.OPEN_SETTINGS";
    private static final String STATE_LEGACY_WEBVIEW_BYPASSED = "legacy_webview_bypassed";
    private static final int FOLDER = 11;
    private static final long PREFERENCE_FRESHNESS_MS = 15_000L;
    private static final int COLOR_LIGHT_BG = 0xFFF4F6FA;
    private static final int COLOR_DARK_BG = 0xFF0F1117;
    private static final int COLOR_READER_BG = 0xFF000000;

    private WebView web;
    private AlertDialog activeJsDialog;
    private Runnable activeJsCancel;
    private LinearLayout statusPane;
    private TextView status;
    private FrameLayout frame;
    private LinearLayout viewerPane;
    private LinearLayout updateBanner;
    private String pendingUpdateBannerVersion;
    private EmbeddedServerBinding localBinding;
    private ServerOrigin origin;
    private OriginWebRequests webRequests;
    private AppBootstrapPrefs bootstrap;
    private volatile AppBootstrapPrefs.Mode mode;
    private String configuredRemote;
    private boolean einkMode;
    private String registeredSession;
    private String registeringSession;
    private String loadingPreferenceSession;
    private String loadedPreferenceSession;
    private long loadedPreferenceAtMs;
    private Uri retryUrl;
    private String failedUrl;
    private String mainFrameUrl;
    private int redirects;
    private Button retryButton;
    private Button settingsButton;
    private Button browserButton;
    private Button switchEinkButton;
    private Button continueLegacyButton;
    private boolean browserButtonShortLabel;
    private ServerOrigin browserFallback;
    private int detectedChromiumMajor = WebViewCompat.UNKNOWN_CHROMIUM_MAJOR;
    private boolean legacyWebViewBypassed;
    private ServerOrigin pendingLegacyOrigin;
    private String pendingLegacyGuard;
    private boolean uiScriptSyntaxError;
    private boolean pageConsoleSyntaxError;
    private boolean syntaxErrorOverlayDismissed;
    private boolean mainFramePageFinished;
    private String lastSyncedWebLang;
    private final ReaderLaunchInterceptor reader = new ReaderLaunchInterceptor();
    private WebViewDownloadBridge downloadBridge;
    private String readerReturnScript;
    private final ExecutorService preferencesIO = Executors.newSingleThreadExecutor();
    private final SharedPreferences.OnSharedPreferenceChangeListener bootstrapListener = (prefs, key) -> {
        if (AppBootstrapPrefs.KEY_UI_LANG.equals(key)) {
            runOnUiThread(() -> {
                AppStrings.init(MainActivity.this);
                refreshStatusPaneLabels();
                if (mode == AppBootstrapPrefs.Mode.UNSET) {
                    showBootstrap();
                } else if (pendingUpdateBannerVersion != null) {
                    String ver = pendingUpdateBannerVersion;
                    pendingUpdateBannerVersion = null;
                    showUpdateBanner(ver);
                }
                if (web != null && mainFramePageFinished) {
                    syncUiLanguageToWeb(web, web.getUrl() != null ? web.getUrl() : mainFrameUrl);
                }
            });
            return;
        }
        applyMode();
    };
    private String pendingFolder;
    private ConnectivityManager.NetworkCallback networkCallback;

    private final EmbeddedServerBinding.Listener localServerListener = new EmbeddedServerBinding.Listener() {
        @Override
        public void onStateChanged(Instance instance, String message) {
            update(instance, message);
        }

        @Override
        public void onDisconnected() {
            if (isLocal()) update(null, AppStrings.tr("本机书库已停止"));
        }

        @Override
        public void onBindError(RuntimeException error) {
            if (isLocal()) showStatus(AppStrings.tr("本机书库启动失败，请重试或打开手机端设置。"), true);
        }
    };

    private ReaderService.LocalBinder localService() {
        return localBinding != null ? localBinding.getBinder() : null;
    }

    final class AndroidBridge {
        @JavascriptInterface
        public boolean isLocalMode() {
            return isLocal();
        }

        @JavascriptInterface
        public void setSystemBarTheme(String bgHex, boolean lightIcons) {
            runOnUiThread(() -> {
                if (web == null || web.getUrl() == null || !inside(Uri.parse(web.getUrl()))) return;
                int parsed = lightIcons ? COLOR_LIGHT_BG : COLOR_DARK_BG;
                if (bgHex != null && bgHex.matches("^#[0-9a-fA-F]{6}$")) {
                    try { parsed = Color.parseColor(bgHex); } catch (IllegalArgumentException ignored) {}
                }
                applySystemBarStyle(parsed, lightIcons);
            });
        }

        @JavascriptInterface
        public String getAppLanguage() {
            return currentNativeUiLang();
        }

        @JavascriptInterface
        public void setAppLanguage(String wireCode) {
            handleJsSetUiLang(wireCode);
        }
    }

    final class MangaAlphaAndroid {
        @JavascriptInterface public boolean isApp() { return true; }
        @JavascriptInterface public boolean isEinkMode() { return bootstrap.isEinkMode(); }
        @JavascriptInterface public String getUiLang() { return currentNativeUiLang(); }
        @JavascriptInterface public void setUiLang(String rawCode) { handleJsSetUiLang(rawCode); }
        @JavascriptInterface public boolean downloadGet(String pathOrUrl, String fallbackFilename) { return downloadBridge != null && downloadBridge.downloadGet(pathOrUrl, fallbackFilename); }
        @JavascriptInterface public boolean downloadPost(String path, String jsonBody, String fallbackFilename, String userId) { return downloadBridge != null && downloadBridge.downloadPost(path, jsonBody, fallbackFilename, userId); }
        @JavascriptInterface public String beginBlobDownload(String filename, String mimeType) { return downloadBridge != null ? downloadBridge.beginBlobDownload(filename, mimeType) : ""; }
        @JavascriptInterface public boolean appendBlobChunk(String token, String base64Chunk) { return downloadBridge != null && downloadBridge.appendBlobChunk(token, base64Chunk); }
        @JavascriptInterface public boolean finishBlobDownload(String token) { return downloadBridge != null && downloadBridge.finishBlobDownload(token); }
        @JavascriptInterface public void abortBlobDownload(String token) { if (downloadBridge != null) downloadBridge.abortBlobDownload(token); }
    }

    private String currentNativeUiLang() {
        if (bootstrap != null) {
            return bootstrap.uiLang();
        }
        return AppStrings.currentLanguage();
    }

    private void handleJsSetUiLang(String rawCode) {
        final String normalized = AppLanguageRegistry.normalize(rawCode);
        runOnUiThread(() -> {
            if (web == null || !isInsideUrl(web.getUrl())) return;
            lastSyncedWebLang = normalized;
            if (!normalized.equals(currentNativeUiLang()) || !normalized.equals(AppStrings.currentLanguage())) {
                AppStrings.setLanguage(MainActivity.this, normalized);
                ReaderService.LocalBinder svc = localService();
                if (svc != null) svc.refreshNotificationLanguage();
            }
        });
    }

    static String buildWebViewLanguageSyncScript(String rawCode) {
        String normalized = AppLanguageRegistry.normalize(rawCode);
        String quoted = JSONObject.quote(normalized);
        String defaultQuoted = JSONObject.quote(AppLanguageRegistry.DEFAULT_CODE);
        return "(function(l,def){try{"
                + "var d=document.documentElement;"
                + "var c=null;"
                + "try{c=window.localStorage.getItem('fk115_ui_lang');}catch(e){}"
                + "var eff=c||(d&&d.lang)||def;"
                + "if(c!==l){try{window.localStorage.setItem('fk115_ui_lang',l);}catch(e){}}"
                + "if(eff!==l||(d&&d.lang&&d.lang!==l)){"
                + "if(typeof window.__MA_SET_LANG__==='function'){window.__MA_SET_LANG__(l,{fromNative:true});}"
                + "else if(typeof window.__fk115SetUiLangFromNative==='function'){window.__fk115SetUiLangFromNative(l);}"
                + "else{if(d){d.lang=l;if(d.dataset){d.dataset.readerUiLang=l;}}"
                + "if(typeof window.dispatchEvent==='function'&&typeof Event==='function'){window.dispatchEvent(new Event('reader-lang-change'));}}"
                + "}"
                + "}catch(e){}})(" + quoted + "," + defaultQuoted + ");";
    }

    private void syncUiLanguageToWeb(WebView view, String url) {
        if (view == null || web != view || !mainFramePageFinished || !isInsideUrl(url)) return;
        String targetLang = currentNativeUiLang();
        if (targetLang.equals(lastSyncedWebLang)) return;
        lastSyncedWebLang = targetLang;
        view.evaluateJavascript(buildWebViewLanguageSyncScript(targetLang), null);
    }

    @Override public void onCreate(Bundle state) {
        ServerHttp.init(this);
        super.onCreate(state);
        if (state != null) {
            legacyWebViewBypassed = state.getBoolean(STATE_LEGACY_WEBVIEW_BYPASSED, false);
        }
        ReaderLaunchInterceptor.register((host, requestCode, request) -> NativeReaderActivity.launch(
                host, requestCode, request.origin, request.local, request.sessionKey,
                request.seriesId, request.bookId, request.page, request.incognito, request.einkMode));
        try {
            readerReturnScript = ServerHttp.readText(getAssets().open("reader-return.js"), 64 * 1024);
        } catch (java.io.IOException ignored) {}
        bootstrap = new AppBootstrapPrefs(this);
        AppStrings.init(this);
        downloadBridge = new WebViewDownloadBridge(this, () -> {
            runOnUiThread(() -> requestPermissions(
                    new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE},
                    WebViewDownloadBridge.REQUEST_CODE_STORAGE_PERMISSION));
            return kotlin.Unit.INSTANCE;
        });
        final Context appCtx = getApplicationContext();
        preferencesIO.execute(() -> UpdateInstaller.cleanupStaleApks(appCtx, null));
        boolean sysDark = isSystemNightMode();
        statusPane = new LinearLayout(this);
        statusPane.setOrientation(LinearLayout.VERTICAL);
        statusPane.setGravity(Gravity.CENTER);
        statusPane.setPadding(dp(24), dp(24), dp(24), dp(24));
        statusPane.setBackgroundColor(sysDark ? COLOR_DARK_BG : COLOR_LIGHT_BG);
        statusPane.setClickable(true);
        status = new TextView(this);
        status.setTextSize(17f);
        status.setGravity(Gravity.CENTER);
        status.setTextColor(sysDark ? 0xFFEEF1F7 : 0xFF141923);
        statusPane.addView(status);
        switchEinkButton = actionButton(AppStrings.tr("切换电纸书原生纯黑白书架（零 WebView 兼容）"), this::switchToEinkShelf);
        switchEinkButton.setSingleLine(false);
        switchEinkButton.setVisibility(View.GONE);
        statusPane.addView(switchEinkButton);
        browserButton = actionButton(AppStrings.tr("在系统浏览器中打开"), this::openBrowserFallback);
        browserButton.setVisibility(View.GONE);
        statusPane.addView(browserButton);
        continueLegacyButton = actionButton(AppStrings.tr("仍尝试继续打开"), this::continueWithLegacyWebView);
        continueLegacyButton.setVisibility(View.GONE);
        statusPane.addView(continueLegacyButton);
        retryButton = actionButton(AppStrings.tr("重试"), this::retry);
        statusPane.addView(retryButton);
        settingsButton = actionButton(AppStrings.tr("打开手机端设置"), this::openSettings);
        statusPane.addView(settingsButton);

        frame = new FrameLayout(this);
        if (Build.VERSION.SDK_INT >= 30) {
            getWindow().setDecorFitsSystemWindows(false);
            frame.setOnApplyWindowInsetsListener((view, insets) -> {
                Insets bars = insets.getInsets(WindowInsets.Type.systemBars()
                    | WindowInsets.Type.displayCutout() | WindowInsets.Type.ime());
                frame.setPadding(bars.left, bars.top, bars.right, bars.bottom);
                return WindowInsets.CONSUMED;
            });
        }
        setContentView(frame);
        applySystemBarStyle(sysDark ? COLOR_DARK_BG : COLOR_LIGHT_BG, !sysDark);
        bootstrap.listen(bootstrapListener);
        registerNetworkRecoveryCallback();
        applyMode();
        handleSettingsShortcut(getIntent());
    }

    // Persist legacyWebViewBypassed across config/process recreation in the standard WebView shell.
    @Override protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putBoolean(STATE_LEGACY_WEBVIEW_BYPASSED, legacyWebViewBypassed);
    }

    @Override protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        handleSettingsShortcut(intent);
    }

    @Override protected void onPause() {
        if (web != null && origin != null && mainFramePageFinished) {
            PlatformCookieStore.reconcileWithCookieManager(origin.url);
        }
        super.onPause();
    }

    @Override protected void onResume() {
        super.onResume();
        if (isFinishing()) return;
        applyMode();
        if (isFinishing()) return;
        AppStrings.init(this);
        refreshStatusPaneLabels();
        if (web != null && mainFramePageFinished) {
            syncUiLanguageToWeb(web, web.getUrl() != null ? web.getUrl() : mainFrameUrl);
        }
        if (isLocal() && Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
                && !getPreferences(0).getBoolean("notifications-asked", false)) {
            getPreferences(0).edit().putBoolean("notifications-asked", true).apply();
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 12);
        }
        refreshReaderPreference();
        replayPendingProgress(null);
        if (mode == AppBootstrapPrefs.Mode.REMOTE) {
            refreshAutoUpdateCheck();
        } else {
            clearUpdateBanner();
        }
    }

    private boolean isLocal() {
        return mode == AppBootstrapPrefs.Mode.LOCAL;
    }

    private void applyMode() {
        if (bootstrap == null) return;
        AppBootstrapPrefs.Mode next = bootstrap.mode();
        String remote = bootstrap.remoteUrl();
        boolean nextEink = bootstrap.isEinkMode();
        if (mode == next && einkMode == nextEink
                && (next != AppBootstrapPrefs.Mode.REMOTE || remote.equals(configuredRemote))) return;
        if (isLocal() && next != AppBootstrapPrefs.Mode.LOCAL) {
            ReaderService.LocalBinder svc = localService();
            if (svc != null) svc.stopNow();
            else stopService(new Intent(this, ReaderService.class));
            disconnectLocal();
        }
        // Standard APK e-ink mode launches the shared zero-WebView native Compose bookshelf
        // directly for both REMOTE and LOCAL modes without touching WebView.
        if (nextEink && (next == AppBootstrapPrefs.Mode.REMOTE || next == AppBootstrapPrefs.Mode.LOCAL)) {
            if (web != null && origin != null) {
                PlatformCookieStore.reconcileWithCookieManager(origin.url);
            }
            mode = next;
            einkMode = true;
            configuredRemote = remote;
            retryUrl = null;
            clearUpdateBanner();
            destroyWeb();
            if (next == AppBootstrapPrefs.Mode.LOCAL) {
                try {
                    startForegroundService(new Intent(this, ReaderService.class));
                } catch (RuntimeException e) {
                    DiagnosticsLog.append(this, "error", "android_service", "start_eink", e.getClass().getSimpleName(), "");
                }
            }
            startActivity(new Intent(this, EinkBookshelfActivity.class)
                    .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP | Intent.FLAG_ACTIVITY_SINGLE_TOP));
            finish();
            return;
        }
        if (web != null && origin != null) {
            PlatformCookieStore.reconcileWithCookieManager(origin.url);
        }
        mode = next;
        einkMode = nextEink;
        configuredRemote = remote;
        retryUrl = null;
        clearUpdateBanner();
        destroyWeb();
        ServerOrigin nextOrigin = null;
        if (mode == AppBootstrapPrefs.Mode.REMOTE) {
            try {
                nextOrigin = ServerOrigin.parse(remote);
            } catch (IllegalArgumentException ignored) {}
        }
        if (nextOrigin == null || mode == AppBootstrapPrefs.Mode.LOCAL || WebView.getCurrentWebViewPackage() != null) {
            OriginWebRequests.syncRemoteCacheOwner(this, nextOrigin, mode == AppBootstrapPrefs.Mode.LOCAL);
        }
        switch (mode) {
            case UNSET:
                showBootstrap();
                break;
            case LOCAL:
                startLocal();
                break;
            case REMOTE:
                showStatus(AppStrings.tr("正在连接远端服务器…"), false);
                try {
                    openWeb(ServerOrigin.parse(remote), null);
                    String cachedVersion = AutoUpdateChecker.getCachedAvailableVersion(this);
                    if (cachedVersion != null) showUpdateBanner(cachedVersion);
                } catch (IllegalArgumentException ignored) {
                    showStatus(AppStrings.tr("服务器地址无效，请在手机端设置中修改。"), false);
                }
                break;
        }
    }

    private void startLocal() {
        if (!isLocal()) return;
        showStatus(AppStrings.tr("正在启动本机书库…"), false);
        if (localBinding == null || localBinding.isClosed()) {
            localBinding = EmbeddedServerBinding.startAndBind(this, "start", true, localServerListener);
        } else {
            localBinding.startServiceAndEnsureRunning();
        }
    }

    private void disconnectLocal() {
        if (localBinding != null) {
            localBinding.close();
            localBinding = null;
        }
    }

    private void openSettings() {
        if (web != null && origin != null) {
            PlatformCookieStore.reconcileWithCookieManager(origin.url);
        }
        startActivity(new Intent(this, SettingsActivity.class).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP));
    }

    private void handleSettingsShortcut(Intent intent) {
        if (intent != null && ACTION_OPEN_SETTINGS.equals(intent.getAction())) {
            intent.setAction(Intent.ACTION_MAIN);
            openSettings();
        }
    }

    private void retry() {
        if (web != null && origin != null && retryUrl != null && origin.contains(retryUrl)) {
            redirects = 0;
            failedUrl = null;
            showStatus(AppStrings.tr("正在重新连接…"), false);
            loadMainFrame(web, retryUrl.toString());
        } else if (isLocal()) {
            ReaderService.LocalBinder svc = localService();
            Instance instance = svc == null ? null : svc.getInstance();
            if (instance != null) openWeb(ServerOrigin.parse(instance.origin()), instance.token());
            else startLocal();
        } else if (mode == AppBootstrapPrefs.Mode.REMOTE) {
            openWeb(ServerOrigin.parse(configuredRemote), null);
        }
    }

    private void refreshStatusPaneLabels() {
        if (switchEinkButton != null) {
            switchEinkButton.setText(AppStrings.tr("切换电纸书原生纯黑白书架（零 WebView 兼容）"));
        }
        if (browserButton != null) {
            browserButton.setText(AppStrings.tr(browserButtonShortLabel ? "用系统浏览器打开" : "在系统浏览器中打开"));
        }
        if (continueLegacyButton != null) {
            continueLegacyButton.setText(AppStrings.tr("仍尝试继续打开"));
        }
        if (retryButton != null) {
            retryButton.setText(AppStrings.tr("重试"));
        }
        if (settingsButton != null) {
            settingsButton.setText(AppStrings.tr("打开手机端设置"));
        }
    }

    private void showStatus(String message, boolean canRetry) {
        browserFallback = null;
        browserButtonShortLabel = false;
        browserButton.setText(AppStrings.tr("在系统浏览器中打开"));
        browserButton.setVisibility(View.GONE);
        switchEinkButton.setVisibility(View.GONE);
        continueLegacyButton.setVisibility(View.GONE);
        status.setText(message);
        retryButton.setVisibility(canRetry ? View.VISIBLE : View.GONE);
        if (viewerPane != null && viewerPane.getParent() == frame) {
            if (statusPane.getParent() == null) frame.addView(statusPane, new FrameLayout.LayoutParams(-1, -1));
        } else {
            show(statusPane);
        }
        hideUpdateBannerView();
    }

    private void showWebViewUnavailable(ServerOrigin target) {
        showStatus(AppStrings.tr("当前设备缺少可用的 Android System WebView。可直接切换内置的「电纸书原生纯黑白书架」（无需 WebView 即可完整阅读），或安装系统 WebView 后重试。\n\n提示：纯墨水屏设备也可选装独立轻量专版「MangaAlpha 墨水屏（mangaalpha-eink.apk）」。"), true);
        if (mode == AppBootstrapPrefs.Mode.REMOTE || mode == AppBootstrapPrefs.Mode.LOCAL) {
            switchEinkButton.setVisibility(View.VISIBLE);
        }
        if (mode == AppBootstrapPrefs.Mode.REMOTE) {
            browserFallback = target;
            browserButton.setVisibility(View.VISIBLE);
        }
    }

    private void showLegacyWebViewGuidance(
            ServerOrigin target, String guard, boolean local, int chromiumMajor, boolean syntaxError) {
        if (web == null) {
            pendingLegacyOrigin = target;
            pendingLegacyGuard = guard;
        } else {
            pendingLegacyOrigin = null;
            pendingLegacyGuard = null;
        }
        String message;
        if (syntaxError) {
            if (chromiumMajor > 0) {
                message = local
                        ? AppStrings.trf("检测到标准书架脚本解析失败（SyntaxError），当前设备系统 WebView 内核可能过旧（检测到 Chromium v%d），无法正常运行标准书架。\n\n可直接切换内置的「电纸书原生纯黑白书架」（零 WebView 兼容，继续访问本机书库），或升级系统 Android System WebView 后重试。", chromiumMajor)
                        : AppStrings.trf("检测到标准书架脚本解析失败（SyntaxError），当前设备系统 WebView 内核可能过旧（检测到 Chromium v%d），无法正常运行标准书架。\n\n建议切换为「电纸书原生纯黑白书架」（零 WebView 兼容，搭配原生 Mihon 阅读器），或改用系统浏览器打开 / 升级系统 WebView。\n提示：纯墨水屏设备也可选装独立轻量专版「MangaAlpha 墨水屏（mangaalpha-eink.apk）」。", chromiumMajor);
            } else {
                message = local
                        ? AppStrings.tr("检测到标准书架脚本解析失败（SyntaxError），当前设备系统 WebView 内核可能过旧，无法正常运行标准书架。\n\n可直接切换内置的「电纸书原生纯黑白书架」（零 WebView 兼容，继续访问本机书库），或升级系统 Android System WebView 后重试。")
                        : AppStrings.tr("检测到标准书架脚本解析失败（SyntaxError），当前设备系统 WebView 内核可能过旧，无法正常运行标准书架。\n\n建议切换为「电纸书原生纯黑白书架」（零 WebView 兼容，搭配原生 Mihon 阅读器），或改用系统浏览器打开 / 升级系统 WebView。\n提示：纯墨水屏设备也可选装独立轻量专版「MangaAlpha 墨水屏（mangaalpha-eink.apk）」。");
            }
        } else {
            message = local
                    ? AppStrings.trf("当前设备系统 WebView 内核版本过旧（检测到 Chromium v%1$d，标准书架需要 Chromium %2$d+），直接加载可能会白屏或卡在「正在加载书架…」。\n\n可直接切换内置的「电纸书原生纯黑白书架」（零 WebView 兼容，继续访问本机书库），或先尝试继续打开。", chromiumMajor, WebViewCompat.MIN_SPA_CHROMIUM_MAJOR)
                    : AppStrings.trf("当前设备系统 WebView 内核版本过旧（检测到 Chromium v%1$d，标准书架需要 Chromium %2$d+），直接加载可能会白屏或卡在「正在加载书架…」。\n\n建议切换为「电纸书原生纯黑白书架」（零 WebView 兼容，搭配原生 Mihon 阅读器），或改用系统浏览器打开 / 升级系统 WebView。\n提示：纯墨水屏设备也可选装独立轻量专版「MangaAlpha 墨水屏（mangaalpha-eink.apk）」。", chromiumMajor, WebViewCompat.MIN_SPA_CHROMIUM_MAJOR);
        }
        showStatus(message, false);
        if (mode == AppBootstrapPrefs.Mode.REMOTE || mode == AppBootstrapPrefs.Mode.LOCAL) {
            switchEinkButton.setVisibility(View.VISIBLE);
        }
        if (!local && mode == AppBootstrapPrefs.Mode.REMOTE) {
            browserFallback = target;
            browserButtonShortLabel = true;
            browserButton.setText(AppStrings.tr("用系统浏览器打开"));
            browserButton.setVisibility(View.VISIBLE);
        }
        continueLegacyButton.setVisibility(View.VISIBLE);
    }

    private void switchToEinkShelf() {
        if (bootstrap == null || (mode != AppBootstrapPrefs.Mode.REMOTE && mode != AppBootstrapPrefs.Mode.LOCAL)) return;
        pendingLegacyOrigin = null;
        pendingLegacyGuard = null;
        bootstrap.setEinkMode(true);
        applyMode();
    }

    private void continueWithLegacyWebView() {
        legacyWebViewBypassed = true;
        if (web != null) {
            syntaxErrorOverlayDismissed = true;
            frame.removeView(statusPane);
            return;
        }
        ServerOrigin target = pendingLegacyOrigin;
        String guard = pendingLegacyGuard;
        pendingLegacyOrigin = null;
        pendingLegacyGuard = null;
        if (target != null) {
            openWeb(target, guard);
        } else {
            retry();
        }
    }

    private void openBrowserFallback() {
        if (browserFallback == null) return;
        Uri address = Uri.parse(browserFallback.url + "/");
        try {
            startActivity(new Intent(Intent.ACTION_VIEW, address));
        } catch (ActivityNotFoundException | SecurityException ignored) {
            Toast.makeText(this, AppStrings.tr("当前设备没有可用的系统浏览器。"), Toast.LENGTH_SHORT).show();
        }
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private Button actionButton(String label, Runnable action) {
        Button button = new Button(this);
        button.setAllCaps(false);
        button.setText(label);
        button.setOnClickListener(v -> action.run());
        return button;
    }

    private void showBootstrap() {
        boolean dark = isSystemNightMode();
        int primaryColor = dark ? 0xFFEEF1F7 : 0xFF141923;
        int mutedColor = dark ? 0xFF9AA4B8 : 0xFF4E5A6E;
        int borderColor = dark ? 0xFF343D4F : 0xFFD0D7E2;

        ScrollView scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        content.setGravity(Gravity.CENTER_VERTICAL);
        content.setPadding(dp(24), dp(24), dp(24), dp(24));
        scroll.addView(content);

        TextView brand = text("MangaAlpha", 28, true);
        brand.setTextColor(primaryColor);
        content.addView(brand);

        TextView subtitle = text(AppStrings.tr("连接远程服务器开始阅读"), 15, false);
        subtitle.setTextColor(mutedColor);
        subtitle.setPadding(0, dp(4), 0, 0);
        content.addView(subtitle);

        addRemoteSetupCard(content, primaryColor, mutedColor);

        LinearLayout secondary = new LinearLayout(this);
        secondary.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams secondaryLp = new LinearLayout.LayoutParams(-1, -2);
        secondaryLp.topMargin = dp(20);
        content.addView(secondary, secondaryLp);

        if (AppBootstrapPrefs.hasExistingLibrary(this)) {
            TextView existingHint = text(AppStrings.tr("检测到已有本机书库，可前往「手机端设置」继续启用本机服务端模式。"), 13, false);
            existingHint.setTextColor(mutedColor);
            existingHint.setPadding(dp(4), 0, dp(4), dp(10));
            secondary.addView(existingHint);
        }

        Button otherModesButton = actionButton(AppStrings.tr("其他运行模式（本机服务端 / 电纸书）· 打开手机端设置"), this::openSettings);
        otherModesButton.setSingleLine(false);
        otherModesButton.setTextSize(13.5f);
        otherModesButton.setTextColor(mutedColor);
        otherModesButton.setPadding(dp(14), dp(10), dp(14), dp(10));
        otherModesButton.setStateListAnimator(null);
        GradientDrawable secondaryBg = new GradientDrawable();
        secondaryBg.setColor(Color.TRANSPARENT);
        secondaryBg.setCornerRadius(dp(12));
        secondaryBg.setStroke(Math.max(1, dp(1)), borderColor);
        otherModesButton.setBackground(secondaryBg);
        secondary.addView(otherModesButton, new LinearLayout.LayoutParams(-1, -2));

        show(scroll);
    }

    private void addRemoteSetupCard(LinearLayout content, int primaryColor, int mutedColor) {
        LinearLayout card = setupCard(content);
        TextView cardTitle = text(AppStrings.tr("连接远程服务器（网页壳模式）"), 18, true);
        cardTitle.setTextColor(primaryColor);
        card.addView(cardTitle);

        TextView cardDesc = text(AppStrings.tr("输入 MangaAlpha 服务器地址即可使用完整书架与原生 Mihon 阅读器。"), 14, false);
        cardDesc.setTextColor(mutedColor);
        cardDesc.setPadding(0, dp(6), 0, dp(8));
        card.addView(cardDesc);

        EditText address = new EditText(this);
        address.setSingleLine(true);
        address.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        address.setHint("https://manga.example.com");
        address.setText(configuredRemote);
        card.addView(address);

        Button connectButton = actionButton(AppStrings.tr("连接服务器"), () -> {
            try {
                bootstrap.useRemote(address.getText().toString());
            } catch (IllegalArgumentException e) {
                String msg = e.getMessage();
                address.setError(msg != null ? AppStrings.tr(msg) : null);
            }
        });
        LinearLayout.LayoutParams btnLp = new LinearLayout.LayoutParams(-1, -2);
        btnLp.topMargin = dp(8);
        card.addView(connectButton, btnLp);
    }

    private LinearLayout setupCard(LinearLayout parent) {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(16), dp(14), dp(16), dp(14));
        GradientDrawable background = new GradientDrawable();
        background.setColor(isSystemNightMode() ? 0xFF1C212C : 0xFFFFFFFF);
        background.setCornerRadius(dp(16));
        card.setBackground(background);
        LinearLayout.LayoutParams layout = new LinearLayout.LayoutParams(-1, -2);
        layout.topMargin = dp(16);
        parent.addView(card, layout);
        return card;
    }

    private TextView text(String value, int size, boolean bold) {
        TextView text = new TextView(this);
        text.setText(value);
        text.setTextSize(size);
        if (bold) text.setTypeface(null, Typeface.BOLD);
        return text;
    }

    private boolean isSystemNightMode() {
        int mask = getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK;
        return mask == Configuration.UI_MODE_NIGHT_YES;
    }

    @SuppressWarnings("deprecation")
    private void applySystemBarStyle(int bgColor, boolean lightIcons) {
        if (frame != null) {
            frame.setBackgroundColor(bgColor);
        }
        Window window = getWindow();
        if (window == null) return;
        if (Build.VERSION.SDK_INT < 35) {
            window.setStatusBarColor(bgColor);
            window.setNavigationBarColor(bgColor);
        }
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController ctrl = window.getInsetsController();
            if (ctrl != null) {
                int mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                        | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                ctrl.setSystemBarsAppearance(lightIcons ? mask : 0, mask);
            }
        } else {
            View decor = window.getDecorView();
            int flags = decor.getSystemUiVisibility();
            if (lightIcons) {
                flags |= View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR;
                if (Build.VERSION.SDK_INT >= 27) {
                    flags |= View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
                }
            } else {
                flags &= ~View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR;
                if (Build.VERSION.SDK_INT >= 27) {
                    flags &= ~View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
                }
            }
            decor.setSystemUiVisibility(flags);
        }
    }

    private void syncSystemBarsFromPage(WebView view, String url) {
        if (view == null || url == null) return;
        Uri uri = Uri.parse(url);
        if (!inside(uri)) return;
        String path = uri.getPath();
        if (path != null && path.startsWith("/reader")) {
            applySystemBarStyle(COLOR_READER_BG, false);
            return;
        }
        view.evaluateJavascript(
            "(function(){return document.documentElement.getAttribute('data-theme')||'';})()",
            result -> {
                if (result == null || web != view || !url.equals(view.getUrl())) return;
                String clean = result.replace("\"", "").trim();
                if ("light".equals(clean)) {
                    applySystemBarStyle(COLOR_LIGHT_BG, true);
                } else if ("dark".equals(clean)) {
                    applySystemBarStyle(COLOR_DARK_BG, false);
                }
            }
        );
    }

    private void update(Instance instance, String message) {
        if (!isLocal()) return;
        if (instance == null) {
            destroyWeb();
            ReaderService.LocalBinder svc = localService();
            showStatus(message, svc == null || !svc.isStarting());
            return;
        }
        ServerOrigin target = ServerOrigin.parse(instance.origin());
        if (web == null && pendingLegacyOrigin != null && pendingLegacyOrigin.url.equals(target.url)) {
            pendingLegacyGuard = instance.token();
            return;
        }
        if (web == null || origin == null || !origin.url.equals(target.url)) {
            openWeb(target, instance.token());
        }
    }

    private void openWeb(ServerOrigin target, String guard) {
        destroyWeb();
        final boolean local = isLocal();
        final WebView view;
        final CookieManager cookies;
        final String userAgent;
        WebView initializing = null;
        try {
            PackageInfo webViewPackage = WebView.getCurrentWebViewPackage();
            if (webViewPackage == null) {
                showWebViewUnavailable(target);
                return;
            }
            // The shell loads online content itself. Disable any previously registered worker's network.
            ServiceWorkerController.getInstance().getServiceWorkerWebSettings().setBlockNetworkLoads(true);
            initializing = new WebView(this);
            view = initializing;
            WebSettings settings = view.getSettings();
            settings.setJavaScriptEnabled(true);
            settings.setDomStorageEnabled(true);
            settings.setAllowFileAccess(false);
            settings.setAllowContentAccess(false);
            settings.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
            String rawUserAgent = settings.getUserAgentString();
            int chromiumMajor = WebViewCompat.detectChromiumMajor(rawUserAgent, webViewPackage);
            detectedChromiumMajor = chromiumMajor;
            if (!legacyWebViewBypassed && WebViewCompat.isBelowSpaMinimum(chromiumMajor)) {
                try { initializing.destroy(); } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
                DiagnosticsLog.append(this, "warn", "android_webview", "legacy_kernel_prompt",
                        "CHROMIUM_" + chromiumMajor, "below_spa_min=" + WebViewCompat.MIN_SPA_CHROMIUM_MAJOR);
                showLegacyWebViewGuidance(target, guard, local, chromiumMajor, false);
                return;
            }
            userAgent = (rawUserAgent == null ? "" : rawUserAgent)
                    + (local ? " FK115Android/1 FK115AndroidLocal/1" : " FK115Android/1");
            settings.setUserAgentString(userAgent);
            view.addJavascriptInterface(new AndroidBridge(), "FK115AndroidBridge");
            view.addJavascriptInterface(new MangaAlphaAndroid(), "MangaAlphaAndroid");
            cookies = CookieManager.getInstance();
            cookies.setAcceptCookie(true);
            cookies.setAcceptThirdPartyCookies(view, false);
        } catch (UnsatisfiedLinkError | Exception failure) {
            // AndroidRuntimeException is also reported for missing or broken providers.
            if (initializing != null) {
                try { initializing.destroy(); } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
            }
            showWebViewUnavailable(target);
            return;
        }

        origin = target;
        redirects = 0;
        web = view;
        if (downloadBridge != null) {
            downloadBridge.updateSession(new EndpointSession(target, local), bootstrap.deviceId());
            view.setDownloadListener(downloadBridge.createDownloadListener(url -> {
                openExternal(Uri.parse(url));
                return kotlin.Unit.INSTANCE;
            }));
        }
        boolean night = isSystemNightMode();
        applySystemBarStyle(night ? COLOR_DARK_BG : COLOR_LIGHT_BG, !night);
        attachViewer(view);
        showStatus(AppStrings.tr(local ? "正在连接本机书库…" : "正在连接远端服务器…"), false);
        OriginWebRequests requests = new OriginWebRequests(this, target, local, userAgent, bootstrap.deviceId(), new OriginWebRequests.Navigation() {
            @Override public void redirect(Uri from, Uri to) {
                runOnUiThread(() -> {
                    if (web != view || target == null || !target.contains(from)) return;
                    failedUrl = null;
                    if (!target.contains(to)) {
                        openExternal(to);
                        if (statusPane.getParent() == frame) {
                            mainFrameUrl = from.toString();
                            connectionFailed(view, from, "EXTERNAL_REDIRECT");
                        } else {
                            String currentUrl = view.getUrl();
                            if (currentUrl != null && target.contains(currentUrl)) {
                                mainFrameUrl = currentUrl;
                            }
                        }
                    } else if (++redirects > 5) {
                        mainFrameUrl = from.toString();
                        connectionFailed(view, from, "REDIRECT_LOOP");
                    } else if (isWebReaderPage(from.toString())
                            || !reader.open(MainActivity.this, target, to, local, false)) {
                        loadMainFrame(view, to.toString());
                    } else {
                        String currentUrl = view.getUrl();
                        if (currentUrl != null && target.contains(currentUrl)) {
                            mainFrameUrl = currentUrl;
                        }
                    }
                });
            }

            @Override public void failed(Uri url, String code) {
                runOnUiThread(() -> connectionFailed(view, url, code));
            }
        });
        webRequests = requests;
        web.setWebViewClient(new WebViewClient() {
            @Override public boolean shouldOverrideUrlLoading(WebView current, WebResourceRequest request) {
                Uri uri = request.getUrl();
                if (web != current) return true;
                if (!request.isForMainFrame()) return !target.contains(uri);
                if (!target.contains(uri)) {
                    openExternal(uri);
                    return true;
                }
                String path = uri.getPath();
                if (path != null && path.startsWith("/__android/")) {
                    if (!request.hasGesture()) return true;
                    if ("/__android/settings".equals(path)) openSettings();
                    else if (local && "/__android/pick-folder".equals(path)) pickFolder();
                    else if (local && "/__android/stop".equals(path)) {
                        new AlertDialog.Builder(MainActivity.this).setMessage(AppStrings.tr("停止本机书库和后台任务？"))
                            .setNegativeButton(AppStrings.tr("取消"), null)
                            .setPositiveButton(AppStrings.tr("停止"), (dialog, action) -> {
                                ReaderService.LocalBinder svc = localService();
                                if (svc != null) svc.stopNow();
                                else stopService(new Intent(MainActivity.this, ReaderService.class));
                                finish();
                            }).show();
                    }
                    return true;
                }
                if (!request.isRedirect()) {
                    redirects = 0;
                    failedUrl = null;
                }
                if (!isWebReaderPage(current.getUrl())
                        && reader.open(MainActivity.this, target, uri, local, false)) {
                    return true;
                }
                mainFrameUrl = uri.toString();
                return false;
            }

            // Route same-origin WebView traffic through OriginWebRequests so 3xx/304 status codes
            // and origin/session boundaries stay strictly isolated in the standard flavor shell.
            @Override public WebResourceResponse shouldInterceptRequest(WebView current, WebResourceRequest request) {
                return requests.intercept(request);
            }

            @Override public void onPageStarted(WebView current, String url, android.graphics.Bitmap icon) {
                if (web != current) return;
                if (!target.contains(url)) {
                    current.stopLoading();
                    openExternal(Uri.parse(url));
                    return;
                }
                uiScriptSyntaxError = false;
                pageConsoleSyntaxError = false;
                syntaxErrorOverlayDismissed = false;
                mainFramePageFinished = false;
                lastSyncedWebLang = null;
                mainFrameUrl = url;
                if (downloadBridge != null) downloadBridge.onMainFramePageStarted(url);
                syncUpdateBannerAttachment();
            }

            @Override public void doUpdateVisitedHistory(WebView current, String url, boolean isReload) {
                if (web != current || !target.contains(url)) return;
                if (downloadBridge != null) downloadBridge.updateCurrentPageUrl(url);
                PlatformCookieStore.reconcileWithCookieManager(target.url);
                if (isAuthPage(url)) {
                    if (!local) OriginWebRequests.syncRemoteCacheOwner(MainActivity.this, target, false);
                    return;
                }
                if (url.equals(mainFrameUrl)) return;
                registerDevice(current, target, local);
                if (ReaderLaunchInterceptor.available() && !isWebReaderPage(url)) {
                    refreshReaderPreference();
                }
                syncUpdateBannerAttachment();
            }

            @Override public void onPageCommitVisible(WebView current, String url) {
                if (web != current || !url.equals(mainFrameUrl) || url.equals(failedUrl)) return;
                redirects = 0;
                if (!uiScriptSyntaxError || syntaxErrorOverlayDismissed || legacyWebViewBypassed) {
                    frame.removeView(statusPane);
                }
                syncUpdateBannerAttachment();
            }

            @Override public void onPageFinished(WebView current, String url) {
                if (web == current && url.equals(mainFrameUrl) && !url.equals(failedUrl)) {
                    mainFramePageFinished = true;
                    if (downloadBridge != null) downloadBridge.updateCurrentPageUrl(url);
                    if (!uiScriptSyntaxError || syntaxErrorOverlayDismissed || legacyWebViewBypassed) {
                        frame.removeView(statusPane);
                    } else if (!isWebReaderPage(url)) {
                        showLegacyWebViewGuidance(target, guard, local, detectedChromiumMajor, true);
                    }
                    syncUpdateBannerAttachment();
                    showPickedFolder();
                    syncSystemBarsFromPage(current, url);
                    syncUiLanguageToWeb(current, url);
                    PlatformCookieStore.reconcileWithCookieManager(target.url);
                    if (isAuthPage(url)) {
                        if (!local) OriginWebRequests.syncRemoteCacheOwner(MainActivity.this, target, false);
                    } else {
                        registerDevice(current, target, local);
                    }
                    if (ReaderLaunchInterceptor.available() && !isWebReaderPage(url)) {
                        if (!isAuthPage(url)) {
                            refreshReaderPreference();
                            replayPendingProgress(null);
                        }
                        current.evaluateJavascript(ReaderLaunchInterceptor.SPA_SCRIPT, null);
                        if (shouldInjectLegacyReaderReturn(local, url) && readerReturnScript != null) {
                            current.evaluateJavascript(readerReturnScript, null);
                        }
                    }
                    if (!legacyWebViewBypassed && pageConsoleSyntaxError && !uiScriptSyntaxError
                            && !syntaxErrorOverlayDismissed && !isWebReaderPage(url)) {
                        verifySpaAppMountedAfterSyntaxError(current, target, guard, local, url);
                    }
                }
            }

            @Override public void onReceivedError(WebView current, WebResourceRequest request, WebResourceError error) {
                if (request.isForMainFrame()) connectionFailed(current, request.getUrl(), "WEBVIEW_" + error.getErrorCode());
            }

            @Override public void onReceivedHttpError(WebView current, WebResourceRequest request, WebResourceResponse error) {
                if (request.isForMainFrame()) connectionFailed(current, request.getUrl(), "HTTP_" + error.getStatusCode());
            }
        });
        web.setWebChromeClient(new WebChromeClient() {
            @Override public boolean onConsoleMessage(ConsoleMessage consoleMessage) {
                if (consoleMessage != null && web == view && !legacyWebViewBypassed
                        && consoleMessage.messageLevel() == ConsoleMessage.MessageLevel.ERROR) {
                    String msg = consoleMessage.message();
                    String sourceId = consoleMessage.sourceId();
                    boolean sameOriginSource = sourceId != null && !sourceId.isEmpty() && target.contains(sourceId);
                    boolean knownModernChromium = detectedChromiumMajor >= WebViewCompat.MIN_SPA_CHROMIUM_MAJOR;
                    if (sameOriginSource && WebViewCompat.isFatalUiSyntaxError(sourceId, msg)) {
                        pageConsoleSyntaxError = true;
                        if (!syntaxErrorOverlayDismissed && !isWebReaderPage(mainFrameUrl)) {
                            if (knownModernChromium) {
                                if (mainFramePageFinished && mainFrameUrl != null) {
                                    verifySpaAppMountedAfterSyntaxError(view, target, guard, local, mainFrameUrl);
                                }
                            } else {
                                uiScriptSyntaxError = true;
                                DiagnosticsLog.append(MainActivity.this, "warn", "android_webview",
                                        "ui_syntax_error", "SYNTAX_ERROR", "chromium=" + detectedChromiumMajor);
                                showLegacyWebViewGuidance(target, guard, local, detectedChromiumMajor, true);
                            }
                        }
                    } else if (WebViewCompat.isSyntaxErrorMessage(msg)
                            && (sourceId == null || sourceId.isEmpty() || sameOriginSource)
                            && !isWebReaderPage(mainFrameUrl)) {
                        pageConsoleSyntaxError = true;
                        if (mainFramePageFinished && !syntaxErrorOverlayDismissed && mainFrameUrl != null) {
                            verifySpaAppMountedAfterSyntaxError(view, target, guard, local, mainFrameUrl);
                        }
                    }
                }
                return false;
            }

            @Override public boolean onJsAlert(WebView view, String url, String message, JsResult result) {
                return showJsDialog(url, result, message, null, false, result::confirm);
            }

            @Override public boolean onJsConfirm(WebView view, String url, String message, JsResult result) {
                return showJsDialog(url, result, message, null, true, result::confirm);
            }

            @Override public boolean onJsPrompt(WebView view, String url, String message, String defaultValue, JsPromptResult result) {
                if (ReaderLaunchInterceptor.SPA_PROMPT.equals(message)) {
                    Uri destination = defaultValue == null ? null : Uri.parse(defaultValue);
                    boolean sameOrigin = web == view && target.contains(url) && target.contains(view.getUrl())
                            && destination != null && target.contains(destination);
                    boolean handled = sameOrigin && reader.open(MainActivity.this, target, destination, local, false);
                    result.confirm(handled ? "handled" : "");
                    return true;
                }
                EditText input = new EditText(MainActivity.this);
                input.setText(defaultValue == null ? "" : defaultValue);
                int pad = Math.round(20 * getResources().getDisplayMetrics().density);
                FrameLayout wrapper = new FrameLayout(MainActivity.this);
                wrapper.setPadding(pad, pad / 2, pad, 0);
                wrapper.addView(input);
                return showJsDialog(url, result, message, wrapper, true, () -> result.confirm(input.getText().toString()));
            }
        });
        Runnable load = () -> {
            if (web == view) {
                // The previous remote device registration may still mark this device as e-ink.
                loadMainFrame(view, target.url + (local ? "/" : "/?standard=1"));
            }
        };
        if (local) {
            String guardCookie = ServerHttp.GUARD + "=" + guard + "; Path=/; HttpOnly; SameSite=Strict";
            cookies.setCookie(target.url, guardCookie,
                    ok -> {
                        if (ok) {
                            if (web == view) {
                                PlatformCookieStore.setCookie(target.url, guardCookie);
                                load.run();
                            }
                        } else if (web == view) {
                            mainFrameUrl = target.url + "/";
                            connectionFailed(view, Uri.parse(mainFrameUrl), "GUARD_COOKIE");
                        }
                    });
        } else {
            // Cookies are scoped by hostname and path, so changing ports alone would retain the guard.
            String expired = ServerHttp.GUARD + "=; Path=/; Max-Age=0; HttpOnly; SameSite=Strict";
            PlatformCookieStore.setCookie(ServerHttp.LOOPBACK, expired);
            PlatformCookieStore.setCookie(target.url, expired);
            cookies.setCookie(ServerHttp.LOOPBACK, expired, ok -> {
                if (web == view) cookies.setCookie(target.url, expired, ignored -> load.run());
            });
        }
    }

    private static String deviceLabel() {
        return Build.MANUFACTURER + " " + Build.MODEL;
    }

    private void registerDevice(WebView current, ServerOrigin target, boolean local) {
        ReaderPreferences.Session session = new ReaderPreferences.Session(target, local);
        if (session.key.equals(registeredSession) || session.key.equals(registeringSession)) return;
        registeringSession = session.key;
        String deviceId = bootstrap.deviceId();
        preferencesIO.execute(() -> {
            boolean registered = ReaderPreferences.registerDevice(session, deviceId, deviceLabel(), false);
            runOnUiThread(() -> {
                if (web != current || !session.key.equals(registeringSession)) return;
                registeringSession = null;
                if (registered) registeredSession = session.key;
            });
        });
    }

    private void attachViewer(WebView current) {
        LinearLayout pane = new LinearLayout(this);
        pane.setOrientation(LinearLayout.VERTICAL);
        pane.addView(current, new LinearLayout.LayoutParams(-1, -1));
        viewerPane = pane;
        show(pane);
    }

    private void refreshReaderPreference() {
        if (origin == null || !ReaderLaunchInterceptor.available()) return;
        boolean local = isLocal();
        ReaderPreferences.Session session = new ReaderPreferences.Session(origin, local);
        if (!local && session.cookie("/api/v1/users/me").isEmpty()) {
            loadingPreferenceSession = null;
            loadedPreferenceSession = null;
            loadedPreferenceAtMs = 0L;
            return;
        }
        String sessionKey = session.key;
        if (!sessionKey.equals(loadedPreferenceSession)) {
            loadedPreferenceSession = null;
            loadedPreferenceAtMs = 0L;
        }
        if (!sessionKey.equals(loadingPreferenceSession)) {
            loadingPreferenceSession = null;
        }
        long now = SystemClock.elapsedRealtime();
        if (sessionKey.equals(loadingPreferenceSession)) return;
        if (sessionKey.equals(loadedPreferenceSession)
                && now - loadedPreferenceAtMs < PREFERENCE_FRESHNESS_MS) {
            return;
        }
        final WebView current = web;
        loadingPreferenceSession = sessionKey;
        preferencesIO.execute(() -> {
            ReaderPreferences.State state = ReaderPreferences.load(session);
            runOnUiThread(() -> {
                if (web != current || !sessionKey.equals(loadingPreferenceSession)) return;
                loadingPreferenceSession = null;
                if (state != null && state.synced) {
                    loadedPreferenceSession = sessionKey;
                    loadedPreferenceAtMs = SystemClock.elapsedRealtime();
                } else {
                    loadedPreferenceSession = null;
                    loadedPreferenceAtMs = 0L;
                }
                if (state != null && state.userId != null && !state.userId.isEmpty()) {
                    replayPendingProgress(state.userId);
                }
            });
        });
    }

    private void registerNetworkRecoveryCallback() {
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return;
            ConnectivityManager.NetworkCallback callback = new ConnectivityManager.NetworkCallback() {
                @Override public void onAvailable(Network network) {
                    runOnUiThread(() -> replayPendingProgress(null));
                }
            };
            cm.registerDefaultNetworkCallback(callback);
            networkCallback = callback;
        } catch (RuntimeException ignored) {}
    }

    private void unregisterNetworkRecoveryCallback() {
        ConnectivityManager.NetworkCallback callback = networkCallback;
        networkCallback = null;
        if (callback == null) return;
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm != null) cm.unregisterNetworkCallback(callback);
        } catch (RuntimeException ignored) {}
    }

    private void replayPendingProgress(String explicitUserId) {
        ServerOrigin target = origin;
        if (target == null || bootstrap == null) return;
        boolean local = isLocal();
        ReaderPreferences.Session session = new ReaderPreferences.Session(target, local);
        String userId = explicitUserId != null && !explicitUserId.isEmpty()
                ? explicitUserId
                : ReaderPreferences.cachedUserId(session);
        if (userId == null || userId.isEmpty()) return;
        if (!ReaderProgressReplayer.hasPending(this, target, local, userId)) return;
        final WebView current = web;
        ReaderProgressReplayer.replayIfPending(this, session, userId, bootstrap.deviceId(),
                (syncedUserId, entries) -> runOnUiThread(() -> {
                    if (web != current || current == null || origin == null || !origin.url.equals(target.url)) return;
                    if (current.getUrl() == null || !target.contains(current.getUrl())) return;
                    if (!session.current() || entries.isEmpty()) return;
                    try {
                        JSONArray updates = new JSONArray();
                        for (PersistedProgressEntry entry : entries) {
                            updates.put(entry.toReturnJson());
                        }
                        PersistedProgressEntry last = entries.get(entries.size() - 1);
                        JSONObject detail = new JSONObject()
                                .put("seriesId", last.getSeriesId())
                                .put("bookId", last.getBookId())
                                .put("page", last.getPage())
                                .put("userId", syncedUserId)
                                .put("progress", updates);
                        current.evaluateJavascript(
                                "window.dispatchEvent(new CustomEvent('mangaalpha:reader-return',{detail:"
                                        + detail + "}));",
                                null);
                    } catch (JSONException ignored) {}
                }));
    }

    private void verifySpaAppMountedAfterSyntaxError(
            WebView current, ServerOrigin target, String guard, boolean local, String url) {
        current.evaluateJavascript(
                "(function(){var a=document.getElementById('app');"
                        + "if(!a)return 'no-app';"
                        + "if(typeof window.__mangaalphaOnReaderReturn==='function')return 'mounted';"
                        + "var c=a.children;"
                        + "if(!c||c.length===0)return 'unmounted';"
                        + "if(c.length===1&&c[0].className&&c[0].className.indexOf('boot-splash')!==-1)return 'unmounted';"
                        + "return 'mounted';})()",
                result -> {
                    if (web != current || legacyWebViewBypassed || syntaxErrorOverlayDismissed
                            || !url.equals(mainFrameUrl)) return;
                    String state = result == null ? "" : result.replace("\"", "").trim();
                    if ("unmounted".equals(state)) {
                        uiScriptSyntaxError = true;
                        DiagnosticsLog.append(MainActivity.this, "warn", "android_webview",
                                "ui_app_unmounted", "SYNTAX_ERROR", "chromium=" + detectedChromiumMajor);
                        showLegacyWebViewGuidance(target, guard, local, detectedChromiumMajor, true);
                    }
                });
    }

    static boolean shouldInjectLegacyReaderReturn(boolean local, String url) {
        return !local && !isWebReaderPage(url);
    }

    private static boolean isAuthPage(String address) {
        if (address == null) return false;
        String path = Uri.parse(address).getPath();
        return "/login".equals(path) || "/setup".equals(path);
    }

    private static boolean isWebReaderPage(String address) {
        if (address == null) return false;
        String path = Uri.parse(address).getPath();
        return path != null && path.startsWith("/reader/");
    }

    private void loadMainFrame(WebView view, String url) {
        uiScriptSyntaxError = false;
        pageConsoleSyntaxError = false;
        syntaxErrorOverlayDismissed = false;
        mainFramePageFinished = false;
        mainFrameUrl = url;
        if (downloadBridge != null) downloadBridge.updateCurrentPageUrl(url);
        view.loadUrl(url, Collections.singletonMap(ServerHttp.DEVICE_ID_HEADER, bootstrap.deviceId()));
    }

    private void connectionFailed(WebView current, Uri url, String code) {
        if (web != current || !inside(url) || !url.toString().equals(mainFrameUrl)) return;
        retryUrl = "GUARD_COOKIE".equals(code) ? null : url;
        if (url.toString().equals(failedUrl)) return;
        failedUrl = url.toString();
        DiagnosticsLog.append(this, "warn", "android_webview", "main_frame_error", code, "");
        dismissActiveJsDialog();
        showStatus(AppStrings.tr(isLocal() ? "无法连接本机书库，请重试或检查服务状态。"
                : "无法连接远端服务器。请检查网络和服务器地址，或在设置中切换模式。"), true);
    }

    private void openExternal(Uri uri) {
        if (!ServerOrigin.isHttp(uri)) return;
        try { startActivity(new Intent(Intent.ACTION_VIEW, uri)); } catch (ActivityNotFoundException ignored) {}
    }

    private void destroyWeb() {
        dismissActiveJsDialog();
        reader.clear();
        registeredSession = null;
        registeringSession = null;
        loadingPreferenceSession = null;
        loadedPreferenceSession = null;
        loadedPreferenceAtMs = 0L;
        failedUrl = null;
        mainFrameUrl = null;
        pendingFolder = null;
        pendingLegacyOrigin = null;
        pendingLegacyGuard = null;
        uiScriptSyntaxError = false;
        pageConsoleSyntaxError = false;
        syntaxErrorOverlayDismissed = false;
        mainFramePageFinished = false;
        lastSyncedWebLang = null;
        detectedChromiumMajor = WebViewCompat.UNKNOWN_CHROMIUM_MAJOR;
        origin = null;
        if (downloadBridge != null) downloadBridge.clearSession();
        if (webRequests != null) webRequests.close();
        webRequests = null;
        if (viewerPane != null) frame.removeView(viewerPane);
        viewerPane = null;
        if (web != null) {
            if (web.getParent() instanceof android.view.ViewGroup) {
                ((android.view.ViewGroup) web.getParent()).removeView(web);
            }
            web.stopLoading();
            web.destroy();
            web = null;
        }
    }

    private void show(View content) {
        frame.removeAllViews();
        frame.addView(content, new FrameLayout.LayoutParams(-1, -1));
        syncUpdateBannerAttachment();
    }

    private void refreshAutoUpdateCheck() {
        if (isLocal() || mode != AppBootstrapPrefs.Mode.REMOTE) {
            clearUpdateBanner();
            return;
        }
        String cachedVersion = AutoUpdateChecker.getCachedAvailableVersion(this);
        if (cachedVersion != null) {
            showUpdateBanner(cachedVersion);
        } else {
            clearUpdateBanner();
        }
        AutoUpdateChecker.maybeCheckInBackground(this, release -> {
            if (isFinishing() || isDestroyed() || isLocal() || mode != AppBootstrapPrefs.Mode.REMOTE) return;
            if (release != null && release.version != null && !release.version.isEmpty()) {
                showUpdateBanner(release.version);
            }
        });
    }

    private void showUpdateBanner(String version) {
        if (version == null || version.trim().isEmpty() || isLocal() || mode != AppBootstrapPrefs.Mode.REMOTE) {
            clearUpdateBanner();
            return;
        }
        String cleanVersion = version.trim();
        if (cleanVersion.equals(pendingUpdateBannerVersion) && updateBanner != null) {
            syncUpdateBannerAttachment();
            return;
        }
        pendingUpdateBannerVersion = cleanVersion;
        hideUpdateBannerView();
        boolean dark = isSystemNightMode();
        int bgColor = dark ? 0xFF232938 : 0xFFFFFFFF;
        int borderColor = dark ? 0xFF3A445C : 0xFFD0D7E2;
        int textColor = dark ? 0xFFEEF1F7 : 0xFF141923;
        int accentColor = dark ? 0xFF7CB4FF : 0xFF1B5FCC;
        int mutedColor = dark ? 0xFF9AA4B8 : 0xFF4E5A6E;

        LinearLayout bar = new LinearLayout(this);
        bar.setOrientation(LinearLayout.HORIZONTAL);
        bar.setGravity(Gravity.CENTER_VERTICAL);
        bar.setFocusable(false);
        bar.setFocusableInTouchMode(false);
        bar.setPadding(dp(12), dp(8), dp(8), dp(8));
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(bgColor);
        bg.setCornerRadius(dp(12));
        bg.setStroke(Math.max(1, dp(1)), borderColor);
        bar.setBackground(bg);

        TextView label = new TextView(this);
        label.setText(AppStrings.trf("发现新版本 %s", cleanVersion));
        label.setTextSize(13.5f);
        label.setTypeface(null, Typeface.BOLD);
        label.setTextColor(textColor);
        label.setSingleLine(true);
        label.setEllipsize(android.text.TextUtils.TruncateAt.END);
        label.setFocusable(false);
        LinearLayout.LayoutParams labelLp = new LinearLayout.LayoutParams(
                0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        labelLp.rightMargin = dp(8);
        bar.addView(label, labelLp);

        TextView updateBtn = makeBannerAction(AppStrings.tr("去更新"), accentColor, true, this::openSettings);
        bar.addView(updateBtn);

        TextView dismissBtn = makeBannerAction(AppStrings.tr("忽略"), mutedColor, false, () -> {
            AutoUpdateChecker.dismissVersion(this, cleanVersion);
            clearUpdateBanner();
        });
        bar.addView(dismissBtn);

        updateBanner = bar;
        syncUpdateBannerAttachment();
    }

    private TextView makeBannerAction(String label, int color, boolean bold, Runnable action) {
        TextView btn = new TextView(this);
        btn.setText(label);
        btn.setTextSize(13f);
        if (bold) btn.setTypeface(null, Typeface.BOLD);
        btn.setTextColor(color);
        btn.setFocusable(false);
        btn.setFocusableInTouchMode(false);
        btn.setPadding(dp(10), dp(6), dp(10), dp(6));
        btn.setOnClickListener(v -> action.run());
        return btn;
    }

    private void syncUpdateBannerAttachment() {
        if (frame == null) return;
        boolean shouldShow = updateBanner != null
                && pendingUpdateBannerVersion != null
                && mode == AppBootstrapPrefs.Mode.REMOTE
                && viewerPane != null
                && viewerPane.getParent() == frame
                && statusPane.getParent() != frame
                && !isWebReaderPage(mainFrameUrl);
        if (!shouldShow) {
            hideUpdateBannerView();
            return;
        }
        if (updateBanner.getParent() != frame) {
            if (updateBanner.getParent() instanceof android.view.ViewGroup parent) {
                parent.removeView(updateBanner);
            }
            FrameLayout.LayoutParams lp = new FrameLayout.LayoutParams(
                    FrameLayout.LayoutParams.MATCH_PARENT,
                    FrameLayout.LayoutParams.WRAP_CONTENT,
                    Gravity.BOTTOM);
            int margin = dp(12);
            lp.leftMargin = margin;
            lp.rightMargin = margin;
            lp.bottomMargin = margin;
            frame.addView(updateBanner, lp);
        }
        updateBanner.setVisibility(View.VISIBLE);
    }

    private void hideUpdateBannerView() {
        if (updateBanner != null && updateBanner.getParent() instanceof android.view.ViewGroup parent) {
            parent.removeView(updateBanner);
        }
    }

    private void clearUpdateBanner() {
        pendingUpdateBannerVersion = null;
        hideUpdateBannerView();
        updateBanner = null;
    }

    private boolean inside(Uri uri) {
        return origin != null && origin.contains(uri);
    }

    private boolean isInsideUrl(String url) {
        if (url == null || url.isEmpty()) return false;
        try {
            return inside(Uri.parse(url));
        } catch (RuntimeException ignored) {
            return false;
        }
    }

    private boolean showJsDialog(String url, JsResult result, String message,
            View customView, boolean hasCancel, Runnable onConfirm) {
        if (!isInsideUrl(url) || isFinishing() || isDestroyed()) {
            result.cancel();
            return true;
        }
        dismissActiveJsDialog();
        AtomicBoolean settled = new AtomicBoolean(false);
        Runnable cancelResult = () -> { if (settled.compareAndSet(false, true)) result.cancel(); };
        AlertDialog.Builder builder = new AlertDialog.Builder(this)
                .setMessage(message == null ? "" : message)
                .setPositiveButton(AppStrings.tr("确定"), (d, which) -> {
                    if (settled.compareAndSet(false, true)) onConfirm.run();
                })
                .setOnCancelListener(d -> cancelResult.run());
        if (customView != null) builder.setView(customView);
        if (hasCancel) builder.setNegativeButton(AppStrings.tr("取消"), (d, which) -> cancelResult.run());
        AlertDialog dialog = builder.create();
        dialog.setOnDismissListener(d -> {
            if (activeJsDialog == dialog) {
                activeJsDialog = null;
                activeJsCancel = null;
            }
            cancelResult.run();
        });
        activeJsDialog = dialog;
        activeJsCancel = cancelResult;
        dialog.show();
        return true;
    }

    private void dismissActiveJsDialog() {
        AlertDialog dialog = activeJsDialog;
        Runnable cancel = activeJsCancel;
        activeJsDialog = null;
        activeJsCancel = null;
        if (dialog != null) {
            try {
                if (dialog.isShowing()) dialog.dismiss();
            } catch (RuntimeException ignored) {}
        }
        if (cancel != null) {
            cancel.run();
        }
    }

    private void pickFolder() {
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT_TREE)
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION);
        try { startActivityForResult(intent, FOLDER); }
        catch (ActivityNotFoundException e) { Toast.makeText(this, AppStrings.tr("系统目录选择器不可用"), Toast.LENGTH_LONG).show(); }
    }

    @Override protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request == ReaderLaunchInterceptor.REQUEST_CODE) {
            Uri destination = reader.dispatchReturn(origin, web, isLocal(), result, data);
            replayPendingProgress(data != null ? data.getStringExtra("userId") : null);
            if (destination != null && web != null) loadMainFrame(web, destination.toString());
            return;
        }
        if (!isLocal() || request != FOLDER || result != RESULT_OK || data == null || data.getData() == null) return;
        try {
            Uri tree = data.getData();
            getContentResolver().takePersistableUriPermission(tree, Intent.FLAG_GRANT_READ_URI_PERMISSION);
            pendingFolder = tree.toString();
            showPickedFolder();
        } catch (SecurityException e) {
            DiagnosticsLog.append(this, "error", "android_saf", "take_permission", "SECURITY_EXCEPTION", e.getMessage());
            Toast.makeText(this, AppStrings.tr("未能保存目录读取权限"), Toast.LENGTH_LONG).show();
        }
    }

    private void showPickedFolder() {
        if (pendingFolder == null || web == null || web.getUrl() == null || !inside(Uri.parse(web.getUrl()))) return;
        String script = "window.dispatchEvent(new CustomEvent('fk115-folder',{detail:" + JSONObject.quote(pendingFolder) + "}))";
        pendingFolder = null;
        web.evaluateJavascript(script, null);
    }

    @Override public void onBackPressed() {
        if (web != null && web.canGoBack()) {
            failedUrl = null;
            web.goBack();
        } else {
            super.onBackPressed();
        }
    }

    @Override public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
        if (requestCode == WebViewDownloadBridge.REQUEST_CODE_STORAGE_PERMISSION && downloadBridge != null) {
            boolean granted = grantResults != null && grantResults.length > 0
                    && grantResults[0] == PackageManager.PERMISSION_GRANTED;
            downloadBridge.onStoragePermissionResult(granted);
        }
    }

    @Override protected void onDestroy() {
        clearUpdateBanner();
        unregisterNetworkRecoveryCallback();
        bootstrap.unlisten(bootstrapListener);
        preferencesIO.shutdownNow();
        disconnectLocal();
        destroyWeb();
        if (downloadBridge != null) downloadBridge.cleanup();
        super.onDestroy();
    }
}
