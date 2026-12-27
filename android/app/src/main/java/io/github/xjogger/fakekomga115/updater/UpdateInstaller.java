package io.github.xjogger.fakekomga115.updater;

import android.app.Activity;
import android.app.PendingIntent;
import android.content.ClipData;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ActivityInfo;
import android.content.pm.ApplicationInfo;
import android.content.pm.PackageInstaller;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;

import androidx.core.content.FileProvider;

import io.github.xjogger.fakekomga115.InstallStatusReceiver;
import io.github.xjogger.fakekomga115.i18n.AppStrings;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;

public final class UpdateInstaller {
    public static final String APK_MIME_TYPE = "application/vnd.android.package-archive";
    public static final String UPDATES_DIR_NAME = "updates";
    public static final long DEFAULT_STALE_APK_MAX_AGE_MS = 6L * 60L * 60L * 1000L;
    public static final long PROTECTED_APK_WINDOW_MS = DEFAULT_STALE_APK_MAX_AGE_MS;

    private static final String PREFS_NAME = "update_installer_state";
    private static final String KEY_PROTECTED_APK_PATH = "protected_apk_path";
    private static final String KEY_PROTECTED_APK_AT_MS = "protected_apk_at_ms";
    private static final String[] DEDICATED_INSTALLER_SUBSTRINGS = {
            "installer",
            "shizuku",
            "dhizuku",
            "installwithoptions",
            "install with options",
            "apkinstaller",
            "rinstall",
            "安装器",
    };

    public enum RouteAction {
        /** Branch 0: No third-party installer found; use PackageInstaller.Session. */
        SYSTEM_SESSION,
        /** Branch A: System default handler is a third-party installer; launch explicitly with 0 extra clicks. */
        DIRECT_THIRD_PARTY,
        /** Branch B: Third-party installer(s) installed, but not system default; show in-app chooser dialog. */
        CHOOSE_INSTALLER
    }

    public static final class InstallerCandidate {
        public final ComponentName component;
        public final String packageName;
        public final String label;
        public final boolean dedicatedInstaller;

        public InstallerCandidate(ComponentName component, String label) {
            this(component, label, isDedicatedInstaller(component != null ? component.getPackageName() : null, label));
        }

        public InstallerCandidate(ComponentName component, String label, boolean dedicatedInstaller) {
            this.component = component;
            this.packageName = component.getPackageName();
            this.label = label;
            this.dedicatedInstaller = dedicatedInstaller;
        }
    }

    public static final class RoutePlan {
        public final RouteAction action;
        public final Intent viewIntent;
        public final Uri contentUri;
        public final InstallerCandidate defaultThirdParty;
        public final List<InstallerCandidate> thirdPartyCandidates;

        RoutePlan(
                RouteAction action,
                Intent viewIntent,
                Uri contentUri,
                InstallerCandidate defaultThirdParty,
                List<InstallerCandidate> thirdPartyCandidates
        ) {
            this.action = action;
            this.viewIntent = viewIntent;
            this.contentUri = contentUri;
            this.defaultThirdParty = defaultThirdParty;
            this.thirdPartyCandidates = Collections.unmodifiableList(new ArrayList<>(thirdPartyCandidates));
        }
    }

    private UpdateInstaller() {}

    public static boolean canInstallPackages(Context context) {
        if (context == null) return false;
        if (Build.VERSION.SDK_INT >= 26) {
            try {
                return context.getPackageManager().canRequestPackageInstalls();
            } catch (Throwable ignored) {
                return false;
            }
        }
        return true;
    }

    public static void openInstallPermissionSettings(Activity activity) {
        if (activity == null) return;
        Intent intent;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            intent = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                    Uri.parse("package:" + activity.getPackageName()));
        } else {
            intent = new Intent(Settings.ACTION_SECURITY_SETTINGS);
        }
        activity.startActivity(intent);
    }

    public static Uri createApkContentUri(Context context, File apkFile) {
        return FileProvider.getUriForFile(context, context.getPackageName() + ".fileprovider", apkFile);
    }

    public static Intent createViewIntent(Uri contentUri) {
        Intent intent = new Intent(Intent.ACTION_VIEW);
        intent.setDataAndType(contentUri, APK_MIME_TYPE);
        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        intent.setClipData(ClipData.newRawUri(null, contentUri));
        return intent;
    }

    public static Intent buildExplicitInstallerIntent(Intent baseIntent, Uri contentUri, ComponentName component) {
        Intent explicit = baseIntent != null ? new Intent(baseIntent) : new Intent(Intent.ACTION_VIEW);
        explicit.setDataAndType(contentUri, APK_MIME_TYPE);
        explicit.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        explicit.setClipData(ClipData.newRawUri(null, contentUri));
        explicit.setComponent(component);
        return explicit;
    }

    public static boolean isDedicatedInstaller(String packageName, String label) {
        return matchesDedicatedInstallerText(packageName) || matchesDedicatedInstallerText(label);
    }

    private static boolean matchesDedicatedInstallerText(String raw) {
        if (raw == null) return false;
        String lower = raw.trim().toLowerCase(Locale.ROOT);
        if (lower.isEmpty()) return false;
        for (String keyword : DEDICATED_INSTALLER_SUBSTRINGS) {
            if (lower.contains(keyword)) return true;
        }
        String[] tokens = lower.split("[^a-z0-9]+");
        for (String token : tokens) {
            if ("sai".equals(token)) return true;
        }
        return false;
    }

    public static boolean hasThirdPartyInstaller(Context context) {
        if (context == null || Build.VERSION.SDK_INT < Build.VERSION_CODES.N) return false;
        try {
            Uri probeUri = Uri.parse("content://" + context.getPackageName()
                    + ".fileprovider/" + UPDATES_DIR_NAME + "/probe.apk");
            return !queryThirdPartyInstallers(context, createViewIntent(probeUri)).isEmpty();
        } catch (Throwable ignored) {
            return false;
        }
    }

    /**
     * Returns true only when the user has explicitly set a third-party app as system default for APK
     * viewing OR at least one known dedicated/Shizuku installer is installed. Generic file managers
     * (e.g. MT Manager, ZArchiver) do NOT bypass unknown-sources permission precheck unless set as default. INVARIANT(§6.8)
     */
    public static boolean shouldSkipUnknownSourcesPrecheck(Context context) {
        if (context == null || Build.VERSION.SDK_INT < Build.VERSION_CODES.N) return false;
        try {
            Uri probeUri = Uri.parse("content://" + context.getPackageName()
                    + ".fileprovider/" + UPDATES_DIR_NAME + "/probe.apk");
            return shouldSkipUnknownSourcesPrecheck(context, createViewIntent(probeUri));
        } catch (Throwable ignored) {
            return false;
        }
    }

    static boolean shouldSkipUnknownSourcesPrecheck(Context context, Intent viewIntent) {
        if (context == null || viewIntent == null || Build.VERSION.SDK_INT < Build.VERSION_CODES.N) return false;
        List<InstallerCandidate> thirdParty = queryThirdPartyInstallers(context, viewIntent);
        if (thirdParty.isEmpty()) return false;
        for (InstallerCandidate candidate : thirdParty) {
            if (candidate.dedicatedInstaller) return true;
        }
        PackageManager pm = context.getPackageManager();
        ResolveInfo defaultInfo = pm != null ? resolveDefaultActivity(pm, viewIntent) : null;
        return findDefaultMatch(defaultInfo, thirdParty) != null;
    }

    public static List<InstallerCandidate> queryThirdPartyInstallers(Context context, Intent viewIntent) {
        if (context == null || viewIntent == null) return Collections.emptyList();
        PackageManager pm = context.getPackageManager();
        if (pm == null) return Collections.emptyList();
        List<ResolveInfo> resolved = queryActivities(pm, viewIntent, PackageManager.MATCH_ALL);
        if (resolved == null || resolved.isEmpty()) return Collections.emptyList();

        String selfPkg = context.getPackageName();
        List<InstallerCandidate> dedicated = new ArrayList<>();
        List<InstallerCandidate> generic = new ArrayList<>();
        Set<ComponentName> seen = new LinkedHashSet<>();
        for (ResolveInfo info : resolved) {
            if (info == null || info.activityInfo == null) continue;
            ActivityInfo ai = info.activityInfo;
            String pkg = ai.packageName;
            String cls = ai.name;
            if (pkg == null || pkg.isEmpty() || cls == null || cls.isEmpty()) continue;
            if (pkg.equals(selfPkg) || "android".equals(pkg)) continue;
            ApplicationInfo appInfo = ai.applicationInfo;
            if (appInfo == null) {
                try {
                    appInfo = pm.getApplicationInfo(pkg, 0);
                } catch (Throwable ignored) {
                    appInfo = null;
                }
            }
            if (appInfo != null
                    && (appInfo.flags & (ApplicationInfo.FLAG_SYSTEM | ApplicationInfo.FLAG_UPDATED_SYSTEM_APP)) != 0) {
                continue;
            }
            ComponentName component = new ComponentName(pkg, cls);
            if (!seen.add(component)) continue;
            String label = resolveLabel(pm, info, appInfo, pkg);
            InstallerCandidate candidate = new InstallerCandidate(component, label);
            if (candidate.dedicatedInstaller) {
                dedicated.add(candidate);
            } else {
                generic.add(candidate);
            }
        }
        dedicated.addAll(generic);
        return dedicated;
    }

    public static RoutePlan resolveRoute(Context context, File apkFile) {
        if (context == null || apkFile == null || !apkFile.isFile() || apkFile.length() <= 0
                || Build.VERSION.SDK_INT < Build.VERSION_CODES.N) {
            return new RoutePlan(RouteAction.SYSTEM_SESSION, null, null, null, Collections.emptyList());
        }
        Uri contentUri;
        try {
            contentUri = createApkContentUri(context, apkFile);
        } catch (Throwable t) {
            DiagnosticsLog.append(context, "warn", "android_update", "fileprovider_uri",
                    t.getClass().getSimpleName(), t.getMessage());
            return new RoutePlan(RouteAction.SYSTEM_SESSION, null, null, null, Collections.emptyList());
        }
        Intent viewIntent = createViewIntent(contentUri);
        List<InstallerCandidate> thirdParty = queryThirdPartyInstallers(context, viewIntent);
        if (thirdParty.isEmpty()) {
            return new RoutePlan(RouteAction.SYSTEM_SESSION, viewIntent, contentUri, null, Collections.emptyList());
        }

        PackageManager pm = context.getPackageManager();
        ResolveInfo defaultInfo = pm != null ? resolveDefaultActivity(pm, viewIntent) : null;
        InstallerCandidate defaultMatch = findDefaultMatch(defaultInfo, thirdParty);
        if (defaultMatch != null) {
            return new RoutePlan(RouteAction.DIRECT_THIRD_PARTY, viewIntent, contentUri, defaultMatch, thirdParty);
        }
        return new RoutePlan(RouteAction.CHOOSE_INSTALLER, viewIntent, contentUri, null, thirdParty);
    }

    /**
     * Must be invoked on the UI thread with a foreground Activity so URI permissions remain
     * attached to the foreground task and bypass OEM ROM interception of implicit ACTION_VIEW.
     */
    public static boolean launchExplicitInstaller(
            Activity activity,
            Intent baseIntent,
            Uri contentUri,
            ComponentName component
    ) {
        if (activity == null || activity.isFinishing() || activity.isDestroyed()
                || contentUri == null || component == null) {
            return false;
        }
        Intent explicit = buildExplicitInstallerIntent(baseIntent, contentUri, component);
        try {
            activity.grantUriPermission(component.getPackageName(), contentUri, Intent.FLAG_GRANT_READ_URI_PERMISSION);
            activity.startActivity(explicit);
            return true;
        } catch (Throwable t) {
            DiagnosticsLog.append(activity, "warn", "android_update", "launch_external_installer",
                    t.getClass().getSimpleName(), t.getMessage());
            return false;
        }
    }

    public static String formatCandidateChoiceLabel(InstallerCandidate candidate) {
        return formatCandidateChoiceLabel(candidate, candidate != null && candidate.dedicatedInstaller);
    }

    public static String formatCandidateChoiceLabel(InstallerCandidate candidate, boolean recommended) {
        String base = candidate != null && candidate.label != null && !candidate.label.isEmpty()
                ? candidate.label
                : (candidate != null ? candidate.packageName : AppStrings.tr("第三方安装器"));
        if (!recommended) return base;
        String suffix = AppStrings.tr("（推荐）");
        return (base.contains("推荐") || base.contains(suffix)) ? base : base + suffix;
    }

    public static File expectedCachedApkFile(Context context, String version, String assetName) {
        if (context == null) return null;
        return expectedCachedApkFile(new File(context.getCacheDir(), UPDATES_DIR_NAME), version, assetName);
    }

    public static File expectedCachedApkFile(File updatesDir, String version, String assetName) {
        if (updatesDir == null || version == null || version.trim().isEmpty()) return null;
        String baseName = extractApkBaseName(assetName);
        if (baseName == null) return null;
        return new File(updatesDir, sanitizePathToken(version) + "-" + baseName);
    }

    static String sanitizePathToken(String raw) {
        if (raw == null) return "unknown";
        String trimmed = raw.trim();
        if (trimmed.isEmpty()) return "unknown";
        StringBuilder sb = new StringBuilder(trimmed.length());
        for (int i = 0; i < trimmed.length(); i++) {
            char c = trimmed.charAt(i);
            if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
                    || c == '.' || c == '-' || c == '_') {
                sb.append(c);
            } else {
                sb.append('_');
            }
        }
        String s = sb.toString();
        if (s.isEmpty() || ".".equals(s) || "..".equals(s)) return "unknown";
        return s;
    }

    static String extractApkBaseName(String raw) {
        if (raw == null) return null;
        String trimmed = raw.trim();
        if (trimmed.isEmpty()) return null;
        int queryIdx = trimmed.indexOf('?');
        if (queryIdx >= 0) trimmed = trimmed.substring(0, queryIdx);
        int fragIdx = trimmed.indexOf('#');
        if (fragIdx >= 0) trimmed = trimmed.substring(0, fragIdx);
        int slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'));
        String base = slash >= 0 ? trimmed.substring(slash + 1) : trimmed;
        if (base.isEmpty() || ".".equals(base) || "..".equals(base)) return null;
        if (!base.toLowerCase(Locale.ROOT).endsWith(".apk")) return null;
        return base;
    }

    private static SharedPreferences installerPrefs(Context context) {
        Context appCtx = context.getApplicationContext();
        Context target = appCtx != null ? appCtx : context;
        return target.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
    }

    public static void markProtectedApk(Context context, File apkFile) {
        markProtectedApk(context, apkFile, System.currentTimeMillis());
    }

    static void markProtectedApk(Context context, File apkFile, long nowMs) {
        if (context == null || apkFile == null) return;
        String path = canonicalOrAbsolutePath(apkFile);
        if (path == null || path.isEmpty()) return;
        installerPrefs(context).edit()
                .putString(KEY_PROTECTED_APK_PATH, path)
                .putLong(KEY_PROTECTED_APK_AT_MS, nowMs)
                .apply();
    }

    public static File getProtectedApk(Context context) {
        return getProtectedApk(context, System.currentTimeMillis());
    }

    static File getProtectedApk(Context context, long nowMs) {
        if (context == null) return null;
        SharedPreferences sp = installerPrefs(context);
        String path = sp.getString(KEY_PROTECTED_APK_PATH, null);
        long markedAt = sp.getLong(KEY_PROTECTED_APK_AT_MS, 0L);
        if (path == null || path.isEmpty() || markedAt <= 0L) return null;
        if ((nowMs - markedAt) >= PROTECTED_APK_WINDOW_MS) {
            return null;
        }
        return new File(path);
    }

    static void clearProtectedApk(Context context) {
        if (context == null) return;
        installerPrefs(context).edit()
                .remove(KEY_PROTECTED_APK_PATH)
                .remove(KEY_PROTECTED_APK_AT_MS)
                .apply();
    }

    public static int cleanupStaleApks(Context context, File keepFile) {
        return cleanupStaleApks(context, keepFile, DEFAULT_STALE_APK_MAX_AGE_MS);
    }

    public static int cleanupStaleApks(Context context, File keepFile, long maxAgeMs) {
        return cleanupStaleApks(context, keepFile, maxAgeMs, System.currentTimeMillis());
    }

    public static int cleanupStaleApks(Context context, File keepFile, long maxAgeMs, long nowMs) {
        if (context == null) return 0;
        File updatesDir = new File(context.getCacheDir(), UPDATES_DIR_NAME);
        File protectedApk = getProtectedApk(context, nowMs);
        return cleanupStaleApks(updatesDir, keepFile, protectedApk, maxAgeMs, nowMs);
    }

    public static int cleanupStaleApks(File updatesDir, File keepFile, long maxAgeMs, long nowMs) {
        return cleanupStaleApks(updatesDir, keepFile, null, maxAgeMs, nowMs);
    }

    public static int cleanupStaleApks(
            File updatesDir,
            File keepFile,
            File protectedApk,
            long maxAgeMs,
            long nowMs
    ) {
        if (updatesDir == null || !updatesDir.isDirectory()) return 0;
        File[] files = updatesDir.listFiles();
        if (files == null || files.length == 0) return 0;
        String keepKey = canonicalOrAbsolutePath(keepFile);
        String protectedKey = canonicalOrAbsolutePath(protectedApk);
        int deleted = 0;
        for (File file : files) {
            if (file == null || !file.isFile()) continue;
            if (!file.getName().toLowerCase(Locale.ROOT).endsWith(".apk")) continue;
            String candidateKey = canonicalOrAbsolutePath(file);
            if (keepKey != null && keepKey.equals(candidateKey)) continue;
            if (protectedKey != null && protectedKey.equals(candidateKey)) continue;
            long ageMs = nowMs - file.lastModified();
            if (maxAgeMs <= 0L || ageMs >= maxAgeMs) {
                try {
                    if (file.delete()) deleted++;
                } catch (SecurityException ignored) {}
            }
        }
        return deleted;
    }

    private static String canonicalOrAbsolutePath(File file) {
        if (file == null) return null;
        try {
            return file.getCanonicalPath();
        } catch (IOException ignored) {
            return file.getAbsolutePath();
        }
    }

    private static InstallerCandidate findDefaultMatch(ResolveInfo defaultInfo, List<InstallerCandidate> thirdParty) {
        if (defaultInfo == null || defaultInfo.activityInfo == null) return null;
        String pkg = defaultInfo.activityInfo.packageName;
        String cls = defaultInfo.activityInfo.name;
        if (pkg == null || pkg.isEmpty()) return null;
        if (cls != null && !cls.isEmpty()) {
            ComponentName target = new ComponentName(pkg, cls);
            for (InstallerCandidate candidate : thirdParty) {
                if (target.equals(candidate.component)) return candidate;
            }
        }
        for (InstallerCandidate candidate : thirdParty) {
            if (pkg.equals(candidate.packageName)) return candidate;
        }
        return null;
    }

    private static String resolveLabel(
            PackageManager pm,
            ResolveInfo info,
            ApplicationInfo appInfo,
            String fallbackPkg
    ) {
        try {
            CharSequence loaded = info.loadLabel(pm);
            if (loaded != null) {
                String text = loaded.toString().trim();
                if (!text.isEmpty()) return text;
            }
        } catch (Throwable ignored) {}
        if (appInfo != null) {
            try {
                CharSequence loaded = pm.getApplicationLabel(appInfo);
                if (loaded != null) {
                    String text = loaded.toString().trim();
                    if (!text.isEmpty()) return text;
                }
            } catch (Throwable ignored) {}
        }
        return fallbackPkg;
    }

    @SuppressWarnings("deprecation")
    private static List<ResolveInfo> queryActivities(PackageManager pm, Intent intent, int flags) {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                return pm.queryIntentActivities(intent, PackageManager.ResolveInfoFlags.of(flags));
            }
            return pm.queryIntentActivities(intent, flags);
        } catch (Throwable ignored) {
            return Collections.emptyList();
        }
    }

    @SuppressWarnings("deprecation")
    private static ResolveInfo resolveDefaultActivity(PackageManager pm, Intent intent) {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                return pm.resolveActivity(intent, PackageManager.ResolveInfoFlags.of(PackageManager.MATCH_DEFAULT_ONLY));
            }
            return pm.resolveActivity(intent, PackageManager.MATCH_DEFAULT_ONLY);
        } catch (Throwable ignored) {
            return null;
        }
    }

    interface InstallSessionHandle {
        OutputStream openWrite(String name, long offsetBytes, long lengthBytes) throws IOException;
        void fsync(OutputStream out) throws IOException;
        void commit(android.content.IntentSender statusReceiver);
        void abandon();
        void close();
    }

    interface InstallSessionClient {
        int createSession(PackageInstaller.SessionParams params) throws IOException;
        InstallSessionHandle openSession(int sessionId) throws IOException;
        void abandonSession(int sessionId);
    }

    public static void installApk(Context context, File apkFile) throws IOException {
        if (context == null || apkFile == null || !apkFile.isFile() || apkFile.length() <= 0) {
            throw new IOException("APK file is missing or empty");
        }
        final PackageInstaller installer = context.getPackageManager().getPackageInstaller();
        installApkWithClient(context, apkFile, new InstallSessionClient() {
            @Override
            public int createSession(PackageInstaller.SessionParams params) throws IOException {
                return installer.createSession(params);
            }

            @Override
            public InstallSessionHandle openSession(int sessionId) throws IOException {
                final PackageInstaller.Session session = installer.openSession(sessionId);
                return new InstallSessionHandle() {
                    @Override
                    public OutputStream openWrite(String name, long offsetBytes, long lengthBytes) throws IOException {
                        return session.openWrite(name, offsetBytes, lengthBytes);
                    }

                    @Override
                    public void fsync(OutputStream out) throws IOException {
                        session.fsync(out);
                    }

                    @Override
                    public void commit(android.content.IntentSender statusReceiver) {
                        session.commit(statusReceiver);
                    }

                    @Override
                    public void abandon() {
                        session.abandon();
                    }

                    @Override
                    public void close() {
                        session.close();
                    }
                };
            }

            @Override
            public void abandonSession(int sessionId) {
                installer.abandonSession(sessionId);
            }
        });
    }

    static void installApkWithClient(Context context, File apkFile, InstallSessionClient client) throws IOException {
        if (context == null || apkFile == null || !apkFile.isFile() || apkFile.length() <= 0) {
            throw new IOException("APK file is missing or empty");
        }
        PackageInstaller.SessionParams params =
                new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
        params.setAppPackageName(context.getPackageName());
        params.setSize(apkFile.length());
        int sessionId = client.createSession(params);
        InstallSessionHandle session = null;
        try {
            session = client.openSession(sessionId);
            try (InputStream in = new FileInputStream(apkFile);
                 OutputStream out = session.openWrite("mangaalpha-update.apk", 0, apkFile.length())) {
                byte[] buf = new byte[64 * 1024];
                int read;
                while ((read = in.read(buf)) != -1) {
                    out.write(buf, 0, read);
                }
                session.fsync(out);
            }
            Intent callbackIntent = new Intent(context, InstallStatusReceiver.class);
            int flags = PendingIntent.FLAG_UPDATE_CURRENT;
            if (Build.VERSION.SDK_INT >= 31) {
                // Explicit non-exported BroadcastReceiver target; FLAG_MUTABLE is required so Android
                // populates EXTRA_STATUS and EXTRA_INTENT for PackageInstaller.Session.commit().
                flags |= PendingIntent.FLAG_MUTABLE;
            }
            PendingIntent pending = PendingIntent.getBroadcast(context, sessionId, callbackIntent, flags);
            session.commit(pending.getIntentSender());
        } catch (IOException | RuntimeException e) {
            boolean abandoned = false;
            if (session != null) {
                try {
                    session.abandon();
                    abandoned = true;
                } catch (Throwable ignored) {}
            }
            if (!abandoned) {
                try {
                    client.abandonSession(sessionId);
                } catch (Throwable ignored) {}
            }
            throw e;
        } finally {
            if (session != null) {
                try { session.close(); } catch (Throwable ignored) {}
            }
        }
    }
}
