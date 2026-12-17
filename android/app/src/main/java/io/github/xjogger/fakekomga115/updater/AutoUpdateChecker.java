package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkInfo;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;

import io.github.xjogger.fakekomga115.BuildConfig;
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;

import java.io.IOException;
import java.util.concurrent.Executor;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * Shared 24-hour unmetered silent background update checker for both standard (remote mode)
 * and e-ink editions (API 23+ safe, pure Java). INVARIANT(§6.12)
 */
public final class AutoUpdateChecker {
    public static final String PREFS_NAME = "mangaalpha_auto_update";
    static final String KEY_LAST_CHECK_AT_MS = "last_check_at_ms";
    static final String KEY_LAST_FAIL_AT_MS = "last_fail_at_ms";
    static final String KEY_LATEST_VERSION = "latest_version";
    static final String KEY_LATEST_NOTES = "latest_notes";
    static final String KEY_LATEST_APK_SIZE = "latest_apk_size";
    static final String KEY_DISMISSED_VERSION = "dismissed_version";

    public static final long CHECK_INTERVAL_MS = 24L * 60L * 60L * 1000L;
    public static final long FAIL_BACKOFF_MS = 6L * 60L * 60L * 1000L;
    private static final int MAX_CACHED_NOTES_CHARS = 4096;

    public interface Listener {
        void onUpdateAvailable(GitHubApkUpdater.Release release);
    }

    interface Clock {
        long nowMs();
    }

    private static final AtomicBoolean IN_FLIGHT = new AtomicBoolean(false);
    private static final Handler MAIN_HANDLER = new Handler(Looper.getMainLooper());
    private static final Executor DEFAULT_EXECUTOR = Executors.newSingleThreadExecutor(runnable -> {
        Thread thread = new Thread(runnable, "mangaalpha-auto-update");
        thread.setDaemon(true);
        return thread;
    });

    private static volatile Clock testClock;
    private static volatile Executor testExecutor;
    private static volatile Boolean testMeteredOverride;
    private static volatile Boolean testConnectedOverride;
    private static volatile String testInstalledVersionOverride;

    private AutoUpdateChecker() {}

    static void setClockForTest(Clock clock) {
        testClock = clock;
    }

    static void setExecutorForTest(Executor executor) {
        testExecutor = executor;
    }

    static void setMeteredOverrideForTest(Boolean metered) {
        testMeteredOverride = metered;
    }

    public static void setConnectedOverrideForTest(Boolean connected) {
        testConnectedOverride = connected;
    }

    static void setInstalledVersionOverrideForTest(String version) {
        testInstalledVersionOverride = version;
    }

    public static void resetForTest(Context context) {
        testClock = null;
        testExecutor = null;
        testMeteredOverride = null;
        testConnectedOverride = null;
        testInstalledVersionOverride = null;
        IN_FLIGHT.set(false);
        if (context != null) {
            prefs(appContext(context)).edit().clear().commit();
        }
    }

    static boolean isInFlightForTest() {
        return IN_FLIGHT.get();
    }

    /**
     * Returns true only when an active internet-capable unmetered network is present and past
     * the 24h success interval and 6h failure backoff. Offline/waking devices skip silently
     * without recording a 6h failure lockout. INVARIANT(§6.12)
     */
    public static boolean shouldAutoCheck(Context ctx, long nowMs) {
        if (ctx == null) return false;
        Context appCtx = appContext(ctx);
        if (!hasActiveInternetConnection(appCtx)) return false;
        if (isMeteredNetwork(appCtx)) return false;
        SharedPreferences sp = prefs(appCtx);
        long lastCheck = sp.getLong(KEY_LAST_CHECK_AT_MS, 0L);
        if (lastCheck > 0L && nowMs >= lastCheck && (nowMs - lastCheck) < CHECK_INTERVAL_MS) {
            return false;
        }
        long lastFail = sp.getLong(KEY_LAST_FAIL_AT_MS, 0L);
        if (lastFail > 0L && nowMs >= lastFail && (nowMs - lastFail) < FAIL_BACKOFF_MS) {
            return false;
        }
        return true;
    }

    /**
     * Singleflight silent background check on an IO thread. Invokes [listener] on the main thread
     * only when an un-dismissed newer official installable release (both APK and SHA256SUMS) is
     * discovered. Offline states skip without recording failure backoff; failures are silently
     * logged via sanitized [DiagnosticsLog] without dialogs or toasts. INVARIANT(§6.12)
     */
    public static void maybeCheckInBackground(Context ctx, Listener listener) {
        if (ctx == null) return;
        final Context appCtx = appContext(ctx);
        if (!shouldAutoCheck(appCtx, currentTimeMillis())) return;
        if (!IN_FLIGHT.compareAndSet(false, true)) return;
        try {
            backgroundExecutor().execute(() -> {
                try {
                    if (!hasActiveInternetConnection(appCtx) || isMeteredNetwork(appCtx)) return;
                    String installed = effectiveInstalledVersion(appCtx);
                    GitHubApkUpdater.Release release = GitHubApkUpdater.latest(
                            GitHubApkUpdater.defaultAssetName(), installed);
                    if (release == null || !GitHubApkUpdater.isOfficialReleaseTag(release.version)) {
                        prefs(appCtx).edit().putLong(KEY_LAST_FAIL_AT_MS, currentTimeMillis()).apply();
                        return;
                    }
                    boolean isNewer = GitHubApkUpdater.newer(release.version, installed);
                    if (isNewer && !isInstallableRelease(release)) {
                        // Server-only release or CI still uploading APK/SHA256SUMS: never show home
                        // banner, never cache an uninstallable version (prevents 404 install button),
                        // and do not lock the 24h KEY_LAST_CHECK_AT_MS window. INVARIANT(§6.12)
                        clearCachedIfMatchingVersion(appCtx, release.version);
                        prefs(appCtx).edit().putLong(KEY_LAST_FAIL_AT_MS, currentTimeMillis()).apply();
                        DiagnosticsLog.append(appCtx, "info", "android_update", "auto_check_asset_pending",
                                "ASSET_PENDING", "Release missing APK or SHA256SUMS");
                        return;
                    }
                    saveCheckSuccess(appCtx, release, currentTimeMillis());
                    if (isNewer && !isVersionDismissed(prefs(appCtx), release.version)) {
                        if (listener != null) {
                            MAIN_HANDLER.post(() -> listener.onUpdateAvailable(release));
                        }
                    }
                } catch (Throwable t) {
                    prefs(appCtx).edit().putLong(KEY_LAST_FAIL_AT_MS, currentTimeMillis()).apply();
                    DiagnosticsLog.append(appCtx, "info", "android_update", "auto_check_failed",
                            t.getClass().getSimpleName(), DiagnosticsLog.sanitize(t.getMessage()));
                } finally {
                    IN_FLIGHT.set(false);
                }
            });
        } catch (RuntimeException e) {
            IN_FLIGHT.set(false);
        }
    }

    /**
     * Records a successful manual update check result so automatic checks respect the 24h window
     * and settings/home views share the latest cached version metadata. Newer releases missing APK
     * or SHA256SUMS are never cached as installable or allowed to lock the 24h check window.
     */
    public static void recordManualCheckResult(Context ctx, GitHubApkUpdater.Release release) {
        if (ctx == null || release == null || !GitHubApkUpdater.isOfficialReleaseTag(release.version)) return;
        Context appCtx = appContext(ctx);
        String installed = effectiveInstalledVersion(appCtx);
        if (GitHubApkUpdater.newer(release.version, installed) && !isInstallableRelease(release)) {
            clearCachedIfMatchingVersion(appCtx, release.version);
            return;
        }
        saveCheckSuccess(appCtx, release, currentTimeMillis());
    }

    /**
     * Returns the cached newer official version tag if not dismissed and still newer than the
     * currently installed app version; otherwise returns null.
     */
    public static String getCachedAvailableVersion(Context ctx) {
        if (ctx == null) return null;
        Context appCtx = appContext(ctx);
        SharedPreferences sp = prefs(appCtx);
        String latest = trimOrEmpty(sp.getString(KEY_LATEST_VERSION, ""));
        if (!GitHubApkUpdater.isOfficialReleaseTag(latest)) return null;
        String installed = effectiveInstalledVersion(appCtx);
        if (!GitHubApkUpdater.newer(latest, installed)) return null;
        if (isVersionDismissed(sp, latest)) return null;
        return latest;
    }

    /**
     * Reconstructs a GitHub-locked cached [GitHubApkUpdater.Release] when a newer version is cached.
     * Passing [includeDismissed] = true allows explicit Settings screens to offer one-tap install
     * even after the user dismissed a home-screen banner.
     */
    public static GitHubApkUpdater.Release getCachedAvailableRelease(Context ctx) {
        return getCachedAvailableRelease(ctx, false);
    }

    public static GitHubApkUpdater.Release getCachedAvailableRelease(Context ctx, boolean includeDismissed) {
        if (ctx == null) return null;
        Context appCtx = appContext(ctx);
        SharedPreferences sp = prefs(appCtx);
        String latest = trimOrEmpty(sp.getString(KEY_LATEST_VERSION, ""));
        if (!GitHubApkUpdater.isOfficialReleaseTag(latest)) return null;
        String installed = effectiveInstalledVersion(appCtx);
        if (!GitHubApkUpdater.newer(latest, installed)) return null;
        if (!includeDismissed && isVersionDismissed(sp, latest)) return null;
        String notes = sp.getString(KEY_LATEST_NOTES, "");
        long apkSize = Math.max(0L, sp.getLong(KEY_LATEST_APK_SIZE, 0L));
        try {
            return GitHubApkUpdater.releaseForTag(latest, notes, apkSize, GitHubApkUpdater.defaultAssetName());
        } catch (IOException ignored) {
            return null;
        }
    }

    /**
     * Persistently suppresses banner notifications for the specified version tag.
     */
    public static void dismissVersion(Context ctx, String version) {
        if (ctx == null || version == null) return;
        String clean = version.trim();
        if (clean.isEmpty()) return;
        prefs(appContext(ctx)).edit().putString(KEY_DISMISSED_VERSION, clean).apply();
    }

    private static void saveCheckSuccess(Context appCtx, GitHubApkUpdater.Release release, long nowMs) {
        if (release == null || !GitHubApkUpdater.isOfficialReleaseTag(release.version)) return;
        String cleanVersion = release.version.trim();
        String notes = release.notes == null ? "" : release.notes.trim();
        if (notes.length() > MAX_CACHED_NOTES_CHARS) {
            notes = notes.substring(0, MAX_CACHED_NOTES_CHARS);
        }
        long apkSize = Math.max(0L, release.apkSize);
        prefs(appCtx).edit()
                .putLong(KEY_LAST_CHECK_AT_MS, nowMs)
                .remove(KEY_LAST_FAIL_AT_MS)
                .putString(KEY_LATEST_VERSION, cleanVersion)
                .putString(KEY_LATEST_NOTES, notes)
                .putLong(KEY_LATEST_APK_SIZE, apkSize)
                .apply();
    }

    private static boolean isVersionDismissed(SharedPreferences sp, String version) {
        String dismissed = trimOrEmpty(sp.getString(KEY_DISMISSED_VERSION, ""));
        return !dismissed.isEmpty() && dismissed.equalsIgnoreCase(version.trim());
    }

    private static String effectiveInstalledVersion(Context appCtx) {
        String override = testInstalledVersionOverride;
        if (override != null) return override.trim();
        String current = GitHubApkUpdater.currentVersion(appCtx);
        if (!current.isEmpty()) return current;
        return BuildConfig.VERSION_NAME == null ? "" : BuildConfig.VERSION_NAME.trim();
    }

    private static boolean isInstallableRelease(GitHubApkUpdater.Release release) {
        return release != null && release.apk != null && release.checksums != null;
    }

    private static void clearCachedIfMatchingVersion(Context appCtx, String version) {
        if (version == null) return;
        String clean = version.trim();
        SharedPreferences sp = prefs(appCtx);
        String cached = trimOrEmpty(sp.getString(KEY_LATEST_VERSION, ""));
        if (!cached.isEmpty() && cached.equalsIgnoreCase(clean)) {
            sp.edit()
                    .remove(KEY_LATEST_VERSION)
                    .remove(KEY_LATEST_NOTES)
                    .remove(KEY_LATEST_APK_SIZE)
                    .apply();
        }
    }

    private static boolean isMeteredNetwork(Context appCtx) {
        Boolean override = testMeteredOverride;
        if (override != null) return override;
        return CellularNetworkGuard.isMetered(appCtx);
    }

    private static boolean hasActiveInternetConnection(Context appCtx) {
        Boolean override = testConnectedOverride;
        if (override != null) return override;
        try {
            ConnectivityManager cm = (ConnectivityManager) appCtx.getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return false;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                Network active = cm.getActiveNetwork();
                if (active == null) return false;
                NetworkCapabilities caps = cm.getNetworkCapabilities(active);
                return caps != null && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET);
            }
            return isLegacyNetworkConnected(cm);
        } catch (RuntimeException ignored) {
            return false;
        }
    }

    @SuppressWarnings("deprecation")
    private static boolean isLegacyNetworkConnected(ConnectivityManager cm) {
        NetworkInfo info = cm.getActiveNetworkInfo();
        return info != null && info.isConnected();
    }

    private static long currentTimeMillis() {
        Clock clock = testClock;
        return clock != null ? clock.nowMs() : System.currentTimeMillis();
    }

    private static Executor backgroundExecutor() {
        Executor override = testExecutor;
        return override != null ? override : DEFAULT_EXECUTOR;
    }

    private static SharedPreferences prefs(Context appCtx) {
        return appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
    }

    private static Context appContext(Context ctx) {
        Context app = ctx.getApplicationContext();
        return app != null ? app : ctx;
    }

    private static String trimOrEmpty(String s) {
        return s == null ? "" : s.trim();
    }
}
