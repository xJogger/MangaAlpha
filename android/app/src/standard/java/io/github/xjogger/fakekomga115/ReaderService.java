package io.github.xjogger.fakekomga115;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.os.Binder;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;

import io.github.xjogger.fakekomga115.i18n.AppStrings;
import io.github.xjogger.fakekomga115.mihon.StandardMihonActivity;
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;
import io.github.xjogger.fakekomga115.shell.Documents;
import io.github.xjogger.fakekomga115.updater.UpdateInstaller;

import java.io.File;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

import mobile.Instance;
import mobile.Mobile;
import mobile.UpdateProgressCallback;

public final class ReaderService extends Service {
    static final String STOP = "io.github.xjogger.fakekomga115.STOP";
    public static final String PREFS = "embedded";
    public static final String KEY_PORT = "port";
    public static final String KEY_LAN_ENABLED = "lan_enabled";
    public static final String KEY_LAN_PORT = "lan_port";
    public static final int DEFAULT_LAN_PORT = 25600;

    private static final String CHANNEL = "embedded-reader";
    private static final ExecutorService ENGINE = Executors.newSingleThreadExecutor();
    private static final ExecutorService UPDATE_IO = Executors.newSingleThreadExecutor();
    private final Handler main = new Handler(Looper.getMainLooper());
    private final LocalBinder binder = new LocalBinder();
    private final CopyOnWriteArrayList<Observer> observers = new CopyOnWriteArrayList<>();

    private ConnectivityManager connectivity;
    private AppBootstrapPrefs bootstrapPrefs;
    private final SharedPreferences.OnSharedPreferenceChangeListener languagePrefListener = (sp, key) -> {
        if (AppBootstrapPrefs.KEY_UI_LANG.equals(key)) {
            AppStrings.init(ReaderService.this);
            main.post(this::refreshNotification);
        }
    };
    private final ConnectivityManager.NetworkCallback networkCallback = new ConnectivityManager.NetworkCallback() {
        @Override public void onAvailable(Network network) { networkChanged(); }
        @Override public void onLost(Network network) { networkChanged(); }
        @Override public void onCapabilitiesChanged(Network network, NetworkCapabilities capabilities) {
            networkChanged();
        }
    };

    private volatile Instance server;
    private volatile boolean stopping;
    private volatile boolean starting;
    private volatile String message = "正在启动本机书库…";
    private volatile String lanError = "";

    public interface Observer { void changed(Instance instance, String message); }
    interface UpdateStatusCallback { void onResult(String statusJson, String error); }
    interface UpdateProgressListener { void onProgress(long downloaded, long total); }
    interface UpdateDownloadCallback { void onResult(File apkFile, String error); }

    public final class LocalBinder extends Binder {
        public void watch(Observer value) {
            if (value != null && !observers.contains(value)) {
                observers.add(value);
            }
            if (value != null) {
                value.changed(stopping ? null : server, message);
            }
        }

        public void unwatch(Observer value) {
            observers.remove(value);
        }

        public Instance getInstance() { return stopping ? null : server; }
        public String getMessage() { return message; }
        public boolean isRunning() { return !stopping && server != null; }
        public boolean isStarting() { return starting; }

        public boolean isLanEnabledPref() {
            return prefs().getBoolean(KEY_LAN_ENABLED, false);
        }

        public int getLanPortPref() {
            int p = prefs().getInt(KEY_LAN_PORT, DEFAULT_LAN_PORT);
            return (p >= 1024 && p <= 65535) ? p : DEFAULT_LAN_PORT;
        }

        public boolean isLanActive() {
            Instance s = server;
            return !stopping && s != null && s.lanActive();
        }

        public int getLanActivePort() {
            Instance s = server;
            return (!stopping && s != null) ? s.lanPort() : 0;
        }

        public String getLanError() {
            Instance s = server;
            if (!stopping && s != null) {
                String err = s.lanError();
                if (err != null && !err.isEmpty()) return err;
            }
            return lanError;
        }

        public void applyLanConfig(boolean enabled, int port, Runnable onComplete) {
            int validPort = (port >= 1024 && port <= 65535) ? port : DEFAULT_LAN_PORT;
            prefs().edit().putBoolean(KEY_LAN_ENABLED, enabled).putInt(KEY_LAN_PORT, validPort).apply();
            ENGINE.execute(() -> {
                Instance s = server;
                if (s == null || stopping) {
                    lanError = enabled ? AppStrings.tr("本机书库尚未启动") : "";
                } else if (enabled) {
                    try {
                        s.enableLan(validPort);
                        lanError = "";
                        DiagnosticsLog.append(ReaderService.this, "info", "android_lan", "enable", "OK",
                                "LAN server enabled on port " + validPort);
                    } catch (Exception e) {
                        lanError = e.getMessage() != null ? e.getMessage() : AppStrings.tr("启动局域网监听失败");
                        DiagnosticsLog.append(ReaderService.this, "error", "android_lan", "enable", "BIND_OR_AUTH",
                                lanError);
                    }
                } else {
                    try {
                        s.disableLan();
                    } catch (Exception ignored) {}
                    lanError = "";
                    DiagnosticsLog.append(ReaderService.this, "info", "android_lan", "disable", "OK",
                            "LAN server disabled");
                }
                main.post(() -> {
                    refreshNotification();
                    publish();
                    if (onComplete != null) onComplete.run();
                });
            });
        }

        void setDiagnosticsVerbose(boolean verbose, Runnable onComplete) {
            ENGINE.execute(() -> {
                Instance s = server;
                if (s != null && !stopping) {
                    try { s.setDiagnosticsVerbose(verbose); } catch (Exception ignored) {}
                }
                main.post(() -> {
                    if (onComplete != null) onComplete.run();
                });
            });
        }

        public void startIfStopped() {
            if (isLocalMode() && server == null && !starting) {
                stopping = false;
                startEngine();
            }
        }

        public void stopNow() {
            stopEngine(AppStrings.tr("本机书库已停止"));
        }

        public void refreshNotificationLanguage() {
            AppStrings.init(ReaderService.this);
            main.post(ReaderService.this::refreshNotification);
        }

        String getAppVersionName() {
            return resolveAppVersionTag();
        }

        void checkUpdate(boolean force, UpdateStatusCallback callback) {
            if (callback == null) return;
            UPDATE_IO.execute(() -> {
                Instance s = server;
                if (s == null || stopping) {
                    main.post(() -> callback.onResult(null, AppStrings.tr("本机书库尚未启动")));
                    return;
                }
                try {
                    if (!force && CellularNetworkGuard.isMetered(ReaderService.this)) {
                        DiagnosticsLog.append(ReaderService.this, "info", "android_update", "metered_skip",
                                "", "已跳过计费网络上的自动更新检查");
                        main.post(() -> callback.onResult(null, AppStrings.tr("计费网络上已跳过自动更新检查")));
                        return;
                    }
                    String json = s.checkUpdateJSON(force);
                    main.post(() -> callback.onResult(json, null));
                } catch (Throwable t) {
                    String rawErr = t.getMessage() != null ? t.getMessage() : t.getClass().getSimpleName();
                    String err = DiagnosticsLog.sanitize(rawErr);
                    if (err.isEmpty()) err = t.getClass().getSimpleName();
                    final String safeErr = err;
                    main.post(() -> callback.onResult(null, safeErr));
                }
            });
        }

        void downloadVerifiedUpdate(boolean meteredApproved, UpdateProgressListener onProgress,
                UpdateDownloadCallback callback) {
            downloadVerifiedUpdate(meteredApproved, null, null, onProgress, callback);
        }

        void downloadVerifiedUpdate(boolean meteredApproved, String targetVersion, String targetAssetName,
                UpdateProgressListener onProgress, UpdateDownloadCallback callback) {
            if (callback == null) return;
            UPDATE_IO.execute(() -> {
                Instance s = server;
                if (s == null || stopping) {
                    main.post(() -> callback.onResult(null, AppStrings.tr("本机书库尚未启动")));
                    return;
                }
                try {
                    if (!meteredApproved && CellularNetworkGuard.isMetered(ReaderService.this)) {
                        DiagnosticsLog.append(ReaderService.this, "info", "android_update", "metered_skip",
                                "", "已跳过未经确认的计费网络更新下载");
                        main.post(() -> callback.onResult(null, AppStrings.tr("网络已切换，请重新确认下载")));
                        return;
                    }
                    File dir = new File(getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
                    File targetHint = UpdateInstaller.expectedCachedApkFile(dir, targetVersion, targetAssetName);
                    // Only clean stale unrelated APKs older than 6h so Go downloadVerifiedUpdate can reuse
                    // already-verified same-name APKs via SHA-256 and never delete in-flight external installs. INVARIANT(§6.8)
                    UpdateInstaller.cleanupStaleApks(
                            ReaderService.this, targetHint, UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS);
                    final long[] lastEmit = {0L};
                    UpdateProgressCallback bridgeCb = (done, total) -> {
                        if (onProgress == null) return;
                        long now = System.currentTimeMillis();
                        if (now - lastEmit[0] >= 120 || (total > 0 && done >= total)) {
                            lastEmit[0] = now;
                            main.post(() -> onProgress.onProgress(done, total));
                        }
                    };
                    String path = s.downloadVerifiedUpdate(dir.getAbsolutePath(), bridgeCb);
                    File apk = (path != null && !path.isEmpty()) ? new File(path) : null;
                    if (apk == null || !apk.isFile()) {
                        main.post(() -> callback.onResult(null, AppStrings.tr("更新包文件不存在")));
                        return;
                    }
                    main.post(() -> callback.onResult(apk, null));
                } catch (Throwable t) {
                    String rawErr = t.getMessage() != null ? t.getMessage() : t.getClass().getSimpleName();
                    String err = DiagnosticsLog.sanitize(rawErr);
                    if (err.isEmpty()) err = t.getClass().getSimpleName();
                    DiagnosticsLog.append(ReaderService.this, "error", "android_update", "download",
                            t.getClass().getSimpleName(), err);
                    final String safeErr = err;
                    main.post(() -> callback.onResult(null, safeErr));
                }
            });
        }
    }

    private String resolveAppVersionTag() {
        try {
            PackageInfo info = getPackageManager().getPackageInfo(getPackageName(), 0);
            String name = info != null && info.versionName != null ? info.versionName.trim() : "";
            if (!name.isEmpty()) {
                return (name.startsWith("v") || name.startsWith("V")) ? name : "v" + name;
            }
        } catch (Throwable ignored) {}
        return "";
    }

    private SharedPreferences prefs() {
        return getSharedPreferences(PREFS, MODE_PRIVATE);
    }

    private boolean isLocalMode() {
        return new AppBootstrapPrefs(this).mode() == AppBootstrapPrefs.Mode.LOCAL;
    }

    @Override public void onCreate() {
        super.onCreate();
        AppStrings.init(this);
        message = AppStrings.tr("正在启动本机书库…");
        bootstrapPrefs = new AppBootstrapPrefs(this);
        bootstrapPrefs.listen(languagePrefListener);
    }

    @Override public IBinder onBind(Intent intent) {
        return isLocalMode() ? binder : null;
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        AppStrings.init(this);
        if (intent != null && STOP.equals(intent.getAction())) {
            stopEngine(AppStrings.tr("本机书库已停止"));
            return START_NOT_STICKY;
        }
        if (!isLocalMode()) {
            stopEngine(AppStrings.tr("本机书库已停止"));
            return START_NOT_STICKY;
        }
        if (stopping || starting || server != null) return START_NOT_STICKY;
        startEngine();
        return START_NOT_STICKY;
    }

    private void networkChanged() {
        if (stopping) return;
        ENGINE.execute(() -> {
            if (!stopping && isLocalMode()) reportMeteredNetwork();
        });
    }

    private void reportMeteredNetwork() {
        boolean metered = CellularNetworkGuard.isMetered(this);
        Mobile.setNetworkMetered(metered);
        Instance running = server;
        if (running != null) running.setNetworkMetered(metered);
    }

    private void watchNetwork() {
        if (connectivity != null) return;
        ConnectivityManager manager = getSystemService(ConnectivityManager.class);
        if (manager != null) {
            manager.registerDefaultNetworkCallback(networkCallback, main);
            connectivity = manager;
        }
    }

    private void unwatchNetwork() {
        if (connectivity == null) return;
        connectivity.unregisterNetworkCallback(networkCallback);
        connectivity = null;
    }

    private void startEngine() {
        AppStrings.init(this);
        starting = true;
        message = AppStrings.tr("正在启动本机书库…");
        publish();
        startForeground(1, buildNotification());
        watchNetwork();
        DiagnosticsLog.append(this, "info", "android_service", "start", "STARTING", "foreground service started");
        ENGINE.execute(() -> {
            if (stopping || !isLocalMode()) {
                starting = false;
                return;
            }
            try {
                reportMeteredNetwork();
                int port = prefs().getInt(KEY_PORT, 0);
                String dataDir = new File(getFilesDir(), "library").getAbsolutePath();
                String cacheDir = getCacheDir().getAbsolutePath();
                Documents documents = new Documents(this, getContentResolver());
                try {
                    server = Mobile.start(dataDir, cacheDir, documents, port);
                } catch (Exception e) {
                    if (port == 0 || stopping || !isLocalMode()) throw e;
                    server = Mobile.start(dataDir, cacheDir, documents, 0);
                }
                if (stopping || !isLocalMode()) return;
                reportMeteredNetwork();
                prefs().edit().putInt(KEY_PORT, Uri.parse(server.origin()).getPort()).apply();
                String appVersion = resolveAppVersionTag();
                if (!appVersion.isEmpty()) {
                    try { server.setAppVersion(appVersion); } catch (Throwable ignored) {}
                }
                DiagnosticsLog.append(this, "info", "android_service", "ready", "OK", "embedded loopback server ready");

                // Restore remembered LAN server setting without ever blocking loopback startup.
                if (prefs().getBoolean(KEY_LAN_ENABLED, false)) {
                    int lanPort = prefs().getInt(KEY_LAN_PORT, DEFAULT_LAN_PORT);
                    if (lanPort < 1024 || lanPort > 65535) lanPort = DEFAULT_LAN_PORT;
                    try {
                        server.enableLan(lanPort);
                        lanError = "";
                        DiagnosticsLog.append(this, "info", "android_lan", "auto_restore", "OK",
                                "restored LAN listener on port " + lanPort);
                    } catch (Exception lanEx) {
                        lanError = lanEx.getMessage() != null ? lanEx.getMessage() : AppStrings.tr("恢复局域网监听失败");
                        DiagnosticsLog.append(this, "warn", "android_lan", "auto_restore", "LAN_START_FAILED",
                                lanError);
                    }
                } else {
                    lanError = "";
                }

                starting = false;
                main.post(() -> {
                    if (!stopping) {
                        refreshNotification();
                        publish();
                    }
                });
            } catch (Exception | LinkageError e) {
                starting = false;
                String detail = e.getClass().getSimpleName() + ": " + (e.getMessage() != null ? e.getMessage() : "startup failed");
                DiagnosticsLog.append(this, "error", "android_service", "start_failed", "STARTUP_ERROR", detail);
                main.post(() -> {
                    if (!stopping) stopEngine(AppStrings.tr("本机书库启动失败，请打开「手机端设置」导出诊断日志或重试"));
                });
            }
        });
    }

    Notification buildNotification() {
        NotificationManager nm = getSystemService(NotificationManager.class);
        if (nm != null) {
            nm.createNotificationChannel(new NotificationChannel(CHANNEL, AppStrings.tr("本机书库"), NotificationManager.IMPORTANCE_LOW));
        }
        Intent openIntent = new Intent(this, StandardMihonActivity.class)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        Intent settingsIntent = new Intent(this, SettingsActivity.class)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        PendingIntent open = PendingIntent.getActivity(this, 0, openIntent,
            PendingIntent.FLAG_IMMUTABLE);
        PendingIntent settings = PendingIntent.getActivity(this, 2, settingsIntent,
            PendingIntent.FLAG_IMMUTABLE);
        PendingIntent stop = PendingIntent.getService(this, 1, new Intent(this, ReaderService.class).setAction(STOP),
            PendingIntent.FLAG_IMMUTABLE);

        String contentText = AppStrings.tr("仅本机运行 · 下拉或长按展开设置/停止");
        Instance s = server;
        if (!stopping && s != null && s.lanActive()) {
            contentText = AppStrings.trf("局域网已开 (端口 %d) · 下拉或长按展开按钮", s.lanPort());
        }
        return new Notification.Builder(this, CHANNEL)
            .setSmallIcon(android.R.drawable.ic_menu_agenda)
            .setContentTitle(AppStrings.tr("MangaAlpha 正在运行"))
            .setContentText(contentText)
            .setContentIntent(open)
            .addAction(new Notification.Action.Builder(
                    android.R.drawable.ic_menu_preferences, AppStrings.tr("手机端设置"), settings).build())
            .addAction(new Notification.Action.Builder(
                    android.R.drawable.ic_menu_close_clear_cancel, AppStrings.tr("停止"), stop).build())
            .setOngoing(true)
            .build();
    }

    private void refreshNotification() {
        if (stopping) return;
        NotificationManager nm = getSystemService(NotificationManager.class);
        if (nm != null) {
            try { nm.notify(1, buildNotification()); } catch (Exception ignored) {}
        }
    }

    private void publish() {
        Instance current = stopping ? null : server;
        for (Observer o : observers) {
            o.changed(current, message);
        }
    }

    private void stopEngine(String reason) {
        if (stopping) return;
        stopping = true;
        unwatchNetwork();
        starting = false;
        message = reason;
        DiagnosticsLog.append(this, "info", "android_service", "stop", "STOPPED", reason);
        publish();
        ENGINE.execute(() -> {
            if (server != null) server.stop();
            server = null;
        });
        stopForeground(STOP_FOREGROUND_REMOVE);
        stopSelf();
    }

    @Override public void onDestroy() {
        if (bootstrapPrefs != null) {
            bootstrapPrefs.unlisten(languagePrefListener);
            bootstrapPrefs = null;
        }
        observers.clear();
        stopEngine(AppStrings.tr("本机书库已停止"));
        super.onDestroy();
    }
}
