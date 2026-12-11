package io.github.xjogger.fakekomga115.updater;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.ActivityInfo;
import android.content.pm.ApplicationInfo;
import android.content.pm.ResolveInfo;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;

import androidx.core.content.FileProvider;

import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowPackageManager;
import org.robolectric.util.ReflectionHelpers;

import java.io.File;
import java.io.FileOutputStream;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.util.Map;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {34})
public class UpdateInstallerTest {
    private Context app;
    private File updatesDir;
    private File sampleApk;

    @Before
    public void setUp() throws Exception {
        app = RuntimeEnvironment.getApplication();
        resetFileProviderCache();
        UpdateInstaller.clearProtectedApk(app);
        updatesDir = new File(app.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        deleteRecursively(updatesDir);
        assertTrue(updatesDir.mkdirs() || updatesDir.isDirectory());
        sampleApk = writeApk(new File(updatesDir, "mangaalpha-update-test.apk"), "dummy-apk-payload");
    }

    @Test
    public void api23ForcesSystemSessionAndSecuritySettingsFallback() {
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 200);
        setSystemDefaultResolver(installerX, "InstallerX", 0);

        int previousSdk = Build.VERSION.SDK_INT;
        ReflectionHelpers.setStaticField(Build.VERSION.class, "SDK_INT", Build.VERSION_CODES.M);
        try {
            assertFalse(UpdateInstaller.hasThirdPartyInstaller(app));
            assertFalse(UpdateInstaller.shouldSkipUnknownSourcesPrecheck(app));
            assertTrue(UpdateInstaller.canInstallPackages(app));

            UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(app, sampleApk);
            assertEquals(UpdateInstaller.RouteAction.SYSTEM_SESSION, plan.action);
            assertTrue(plan.thirdPartyCandidates.isEmpty());
            assertNull(plan.defaultThirdParty);

            try (ActivityController<Activity> controller = Robolectric.buildActivity(Activity.class).setup()) {
                Activity activity = controller.get();
                UpdateInstaller.openInstallPermissionSettings(activity);
                Intent started = shadowOf(activity).getNextStartedActivity();
                assertNotNull(started);
                assertEquals(Settings.ACTION_SECURITY_SETTINGS, started.getAction());
            }
        } finally {
            ReflectionHelpers.setStaticField(Build.VERSION.class, "SDK_INT", previousSdk);
        }
    }

    @Test
    public void branch0RoutesToSystemSessionWhenOnlySystemOrSelfInstallersExist() {
        registerInstaller("com.android.packageinstaller", "com.android.packageinstaller.InstallStart",
                "系统安装器", ApplicationInfo.FLAG_SYSTEM, 100);
        registerInstaller("com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity",
                "应用包管理组件", ApplicationInfo.FLAG_UPDATED_SYSTEM_APP, 50);
        registerInstaller(app.getPackageName(), app.getPackageName() + ".DummyInstaller",
                "Self", 0, 10);

        assertFalse(UpdateInstaller.hasThirdPartyInstaller(app));
        UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.SYSTEM_SESSION, plan.action);
        assertTrue(plan.thirdPartyCandidates.isEmpty());
        assertNull(plan.defaultThirdParty);
        assertNotNull(plan.contentUri);
        assertEquals("content", plan.contentUri.getScheme());
        assertEquals(app.getPackageName() + ".fileprovider", plan.contentUri.getAuthority());

        assertViewIntentHasClipDataAndReadGrant(plan.viewIntent, plan.contentUri);
    }

    @Test
    public void branchARoutesDirectlyWhenThirdPartyInstallerIsSystemDefault() {
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 200);
        registerInstaller("com.android.packageinstaller", "com.android.packageinstaller.InstallStart",
                "系统安装器", ApplicationInfo.FLAG_SYSTEM, 50);
        setSystemDefaultResolver(installerX, "InstallerX", 0);

        assertTrue(UpdateInstaller.hasThirdPartyInstaller(app));
        UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.DIRECT_THIRD_PARTY, plan.action);
        assertNotNull(plan.defaultThirdParty);
        assertEquals(installerX, plan.defaultThirdParty.component);
        assertEquals("InstallerX", plan.defaultThirdParty.label);
        assertEquals(1, plan.thirdPartyCandidates.size());

        try (ActivityController<Activity> controller = Robolectric.buildActivity(Activity.class).setup()) {
            Activity activity = controller.get();
            assertTrue(UpdateInstaller.launchExplicitInstaller(
                    activity, plan.viewIntent, plan.contentUri, plan.defaultThirdParty.component));
            Intent started = shadowOf(activity).getNextStartedActivity();
            assertNotNull(started);
            assertEquals(installerX, started.getComponent());
            assertViewIntentHasClipDataAndReadGrant(started, plan.contentUri);
            assertTrue("APK file must remain intact for async external installer read", sampleApk.isFile());
        }
    }

    @Test
    public void branchBReturnsCandidatesForInAppChooserWhenDefaultIsSystemOrResolver() {
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        ComponentName shizukuInstaller = new ComponentName(
                "moe.shizuku.installer", "moe.shizuku.installer.MainActivity");

        // OEM system installer is the system default -> must trigger Branch B chooser (3A).
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 300);
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 100);
        registerInstaller(shizukuInstaller.getPackageName(), shizukuInstaller.getClassName(), "Shizuku 安装器", 0, 50);
        setSystemDefaultResolver(oemInstaller, "OEM 安装器", ApplicationInfo.FLAG_SYSTEM);

        UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.CHOOSE_INSTALLER, plan.action);
        assertNull(plan.defaultThirdParty);
        assertEquals(2, plan.thirdPartyCandidates.size());
        boolean sawInstallerX = false;
        boolean sawShizuku = false;
        for (UpdateInstaller.InstallerCandidate candidate : plan.thirdPartyCandidates) {
            if (installerX.equals(candidate.component)) {
                sawInstallerX = true;
                assertEquals("InstallerX（推荐）", UpdateInstaller.formatCandidateChoiceLabel(candidate));
            } else if (shizukuInstaller.equals(candidate.component)) {
                sawShizuku = true;
            }
        }
        assertTrue(sawInstallerX);
        assertTrue(sawShizuku);

        try (ActivityController<Activity> controller = Robolectric.buildActivity(Activity.class).setup()) {
            Activity activity = controller.get();
            assertTrue(UpdateInstaller.launchExplicitInstaller(
                    activity, plan.viewIntent, plan.contentUri, installerX));
            Intent started = shadowOf(activity).getNextStartedActivity();
            assertNotNull(started);
            assertEquals(installerX, started.getComponent());
            assertViewIntentHasClipDataAndReadGrant(started, plan.contentUri);
        }
    }

    @Test
    public void launchExplicitInstallerReturnsFalseForSilentFallbackWhenStartActivityThrows() {
        ComponentName broken = new ComponentName("com.broken.installer", "com.broken.installer.InstallActivity");
        Uri uri = UpdateInstaller.createApkContentUri(app, sampleApk);
        Intent baseIntent = UpdateInstaller.createViewIntent(uri);

        try (ActivityController<ThrowingActivity> controller = Robolectric.buildActivity(ThrowingActivity.class).setup()) {
            ThrowingActivity activity = controller.get();
            activity.throwOnStart = new ActivityNotFoundException("simulated missing activity");
            assertFalse(UpdateInstaller.launchExplicitInstaller(activity, baseIntent, uri, broken));

            activity.throwOnStart = new SecurityException("simulated ROM security restriction");
            assertFalse(UpdateInstaller.launchExplicitInstaller(activity, baseIntent, uri, broken));
            assertTrue("APK file must survive failed external launch for PackageInstaller fallback", sampleApk.isFile());
        }
    }

    @Test
    public void cleanupStaleApksRemovesExpiredFilesWithoutDeletingActiveApkOrFreshDownloads() throws Exception {
        long now = 1_700_000_000_000L;
        long maxAge = 6L * 60L * 60L * 1000L;

        File staleOld = writeApk(new File(updatesDir, "old-release.apk"), "old");
        File staleActive = writeApk(new File(updatesDir, "active-release.apk"), "active");
        File freshOther = writeApk(new File(updatesDir, "fresh-release.apk"), "fresh");
        File nonApkNote = writeApk(new File(updatesDir, "keep.txt"), "note");

        assertTrue(staleOld.setLastModified(now - maxAge - 10_000L));
        assertTrue(staleActive.setLastModified(now - maxAge - 20_000L));
        assertTrue(freshOther.setLastModified(now - 60_000L));
        assertTrue(nonApkNote.setLastModified(now - maxAge - 30_000L));
        assertTrue(sampleApk.setLastModified(now - 30_000L));

        int removedOnStartup = UpdateInstaller.cleanupStaleApks(updatesDir, staleActive, maxAge, now);
        assertEquals(1, removedOnStartup);
        assertFalse("Expired inactive APK should be deleted", staleOld.exists());
        assertTrue("Active APK must NEVER be deleted even if older than maxAge", staleActive.exists());
        assertTrue("Fresh APK should remain while within maxAge", freshOther.exists());
        assertTrue("Non-APK files must not be deleted", nonApkNote.exists());

        // Pre-download sweep (maxAge = 0) clears all non-active APKs while still protecting activeApk.
        int removedBeforeDownload = UpdateInstaller.cleanupStaleApks(updatesDir, staleActive, 0L, now);
        assertEquals(2, removedBeforeDownload);
        assertTrue("Active APK must still survive maxAge=0 sweep", staleActive.exists());
        assertFalse(freshOther.exists());
        assertFalse(sampleApk.exists());
        assertTrue(nonApkNote.exists());
    }

    @Test
    public void persistedProtectedApkSurvivesActivityRecreationAndRepeatClicksWithinWindow() throws Exception {
        long now = 1_700_000_000_000L;
        long maxAge = UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS;

        File handedOffApk = writeApk(new File(updatesDir, "v4.1.0-mangaalpha-arm64.apk"), "handed-off-apk");
        File staleUnrelated = writeApk(new File(updatesDir, "v3.9.0-mangaalpha-arm64.apk"), "old-apk");
        assertTrue(handedOffApk.setLastModified(now - maxAge - 60_000L));
        assertTrue(staleUnrelated.setLastModified(now - maxAge - 60_000L));

        UpdateInstaller.markProtectedApk(app, handedOffApk, now - 10_000L);
        assertEquals(handedOffApk.getCanonicalPath(), UpdateInstaller.getProtectedApk(app, now).getCanonicalPath());

        // Even a maxAge=0 sweep with keepFile=null must NOT delete the persisted protected APK.
        int removed = UpdateInstaller.cleanupStaleApks(app, null, 0L, now);
        assertEquals(2, removed); // staleUnrelated + sampleApk
        assertTrue("Protected in-flight APK must survive cleanup within 6h window", handedOffApk.exists());
        assertFalse(staleUnrelated.exists());

        // After the 6-hour safety window expires, the old APK can finally be cleaned up.
        long afterWindow = now + maxAge + 1_000L;
        assertNull(UpdateInstaller.getProtectedApk(app, afterWindow));
        int expiredRemoved = UpdateInstaller.cleanupStaleApks(app, null, maxAge, afterWindow);
        assertEquals(1, expiredRemoved);
        assertFalse("Protected APK should be eligible for cleanup after 6h window", handedOffApk.exists());
    }

    @Test
    public void preDownloadCleanupPreservesVerifiedSameNameApkForSha256Reuse() throws Exception {
        long now = 1_700_000_000_000L;
        long maxAge = UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS;

        File targetApk = UpdateInstaller.expectedCachedApkFile(app, "v4.1.0", "mangaalpha-arm64.apk");
        assertNotNull(targetApk);
        assertEquals("v4.1.0-mangaalpha-arm64.apk", targetApk.getName());
        writeApk(targetApk, "verified-v4.1.0-payload");
        File staleOld = writeApk(new File(updatesDir, "v4.0.0-mangaalpha-arm64.apk"), "old-v4.0.0");
        File freshOther = writeApk(new File(updatesDir, "v4.1.0-beta-mangaalpha-arm64.apk"), "fresh-beta");

        // Even if the verified target APK is older than 6h, passing it as keepFile preserves it for SHA256 reuse.
        assertTrue(targetApk.setLastModified(now - maxAge - 120_000L));
        assertTrue(staleOld.setLastModified(now - maxAge - 120_000L));
        assertTrue(freshOther.setLastModified(now - 30_000L));
        assertTrue(sampleApk.setLastModified(now - 30_000L));

        int removed = UpdateInstaller.cleanupStaleApks(app, targetApk, maxAge, now);
        assertEquals(1, removed);
        assertTrue("Verified same-name target APK must NOT be wiped before download", targetApk.isFile());
        assertTrue("Fresh APKs under 6h must remain intact", freshOther.isFile());
        assertFalse("Stale unrelated APK older than 6h must be removed", staleOld.exists());

        // Verify GitHubApkUpdater SHA-256 reuse helper recognizes the preserved file.
        java.security.MessageDigest md = java.security.MessageDigest.getInstance("SHA-256");
        byte[] digest = md.digest("verified-v4.1.0-payload".getBytes(StandardCharsets.UTF_8));
        StringBuilder hex = new StringBuilder();
        for (byte b : digest) hex.append(String.format(java.util.Locale.ROOT, "%02x", b & 0xff));
        assertTrue(GitHubApkUpdater.matchesSha256(targetApk, hex.toString()));
        assertFalse(GitHubApkUpdater.matchesSha256(targetApk, "0000000000000000000000000000000000000000000000000000000000000000"));
    }

    @Test
    public void distinguishesDedicatedInstallersFromGenericFileManagersForRecommendationAndPrecheck() {
        // Direct classification checks.
        assertTrue(UpdateInstaller.isDedicatedInstaller("com.rosan.installer.x", "InstallerX"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("moe.shizuku.installer", "Shizuku 安装器"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("com.rosan.dhizuku", "Dhizuku"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("com.aefyr.sai", "SAI"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("dev.zwander.installwithoptions", "Install with Options"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("com.example.apkinstaller", "APK Installer"));
        assertTrue(UpdateInstaller.isDedicatedInstaller("com.rosan.rinstall", "RInstall"));

        assertFalse(UpdateInstaller.isDedicatedInstaller("bin.mt.plus", "MT 管理器"));
        assertFalse(UpdateInstaller.isDedicatedInstaller("ru.zdevs.zarchiver", "ZArchiver"));
        assertFalse(UpdateInstaller.isDedicatedInstaller("com.bonsai.files", "Bonsai Files"));
        assertFalse(UpdateInstaller.isDedicatedInstaller("me.zhanghai.android.files", "Material Files"));

        // Scenario 1: Only generic file managers + OEM system default -> keep unknown-sources precheck & neutral labels.
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        ComponentName mtManager = new ComponentName("bin.mt.plus", "bin.mt.plus.ApkInstallActivity");
        ComponentName zArchiver = new ComponentName("ru.zdevs.zarchiver", "ru.zdevs.zarchiver.ZArchiver");
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 300);
        registerInstaller(mtManager.getPackageName(), mtManager.getClassName(), "MT 管理器", 0, 120);
        registerInstaller(zArchiver.getPackageName(), zArchiver.getClassName(), "ZArchiver", 0, 100);
        setSystemDefaultResolver(oemInstaller, "OEM 安装器", ApplicationInfo.FLAG_SYSTEM);

        assertFalse("Generic file managers must NOT skip unknown-sources precheck when not system default",
                UpdateInstaller.shouldSkipUnknownSourcesPrecheck(app));

        UpdateInstaller.RoutePlan genericPlan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.CHOOSE_INSTALLER, genericPlan.action);
        assertEquals(2, genericPlan.thirdPartyCandidates.size());
        for (UpdateInstaller.InstallerCandidate candidate : genericPlan.thirdPartyCandidates) {
            assertFalse(candidate.dedicatedInstaller);
            String formatted = UpdateInstaller.formatCandidateChoiceLabel(candidate);
            assertFalse("Generic file manager must NOT be labeled recommended: " + formatted,
                    formatted.contains("推荐"));
        }

        // Scenario 2: Adding a known dedicated installer (InstallerX) enables skipping precheck and ranks it first with (推荐).
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 50);

        assertTrue("Dedicated installer should allow skipping unknown-sources precheck",
                UpdateInstaller.shouldSkipUnknownSourcesPrecheck(app));

        UpdateInstaller.RoutePlan mixedPlan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.CHOOSE_INSTALLER, mixedPlan.action);
        assertEquals(3, mixedPlan.thirdPartyCandidates.size());
        assertEquals(installerX, mixedPlan.thirdPartyCandidates.get(0).component);
        assertTrue(mixedPlan.thirdPartyCandidates.get(0).dedicatedInstaller);
        assertEquals("InstallerX（推荐）", UpdateInstaller.formatCandidateChoiceLabel(mixedPlan.thirdPartyCandidates.get(0)));
        assertEquals("MT 管理器", UpdateInstaller.formatCandidateChoiceLabel(mixedPlan.thirdPartyCandidates.get(1)));
        assertEquals("ZArchiver", UpdateInstaller.formatCandidateChoiceLabel(mixedPlan.thirdPartyCandidates.get(2)));
    }

    @Test
    public void userChosenSystemDefaultThirdPartyAppSkipsPrecheckEvenIfGenericHandler() {
        ComponentName mtManager = new ComponentName("bin.mt.plus", "bin.mt.plus.ApkInstallActivity");
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        registerInstaller(mtManager.getPackageName(), mtManager.getClassName(), "MT 管理器", 0, 400);
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 100);
        setSystemDefaultResolver(mtManager, "MT 管理器", 0);

        assertTrue("System-default third-party handler should skip unknown-sources precheck",
                UpdateInstaller.shouldSkipUnknownSourcesPrecheck(app));
        UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(app, sampleApk);
        assertEquals(UpdateInstaller.RouteAction.DIRECT_THIRD_PARTY, plan.action);
        assertNotNull(plan.defaultThirdParty);
        assertEquals(mtManager, plan.defaultThirdParty.component);
        assertEquals("MT 管理器（推荐）", UpdateInstaller.formatCandidateChoiceLabel(plan.defaultThirdParty, true));
    }

    private void assertViewIntentHasClipDataAndReadGrant(Intent intent, Uri expectedUri) {
        assertNotNull(intent);
        assertEquals(Intent.ACTION_VIEW, intent.getAction());
        assertEquals(UpdateInstaller.APK_MIME_TYPE, intent.getType());
        assertEquals(expectedUri, intent.getData());
        assertTrue("Intent must carry FLAG_GRANT_READ_URI_PERMISSION",
                (intent.getFlags() & Intent.FLAG_GRANT_READ_URI_PERMISSION) != 0);
        ClipData clip = intent.getClipData();
        assertNotNull("Intent must carry ClipData for URI permission propagation", clip);
        assertTrue(clip.getItemCount() >= 1);
        assertEquals(expectedUri, clip.getItemAt(0).getUri());
    }

    private void registerInstaller(String pkg, String className, String label, int appFlags, int priority) {
        ShadowPackageManager shadowPm = shadowOf(app.getPackageManager());
        ComponentName cn = new ComponentName(pkg, className);
        ActivityInfo ai = shadowPm.addActivityIfNotPresent(cn);
        ai.exported = true;
        ai.nonLocalizedLabel = label;
        if (ai.applicationInfo == null) {
            ai.applicationInfo = new ApplicationInfo();
            ai.applicationInfo.packageName = pkg;
        }
        ai.applicationInfo.flags = appFlags;
        ai.applicationInfo.nonLocalizedLabel = label;
        try {
            ApplicationInfo installedApp = app.getPackageManager().getApplicationInfo(pkg, 0);
            installedApp.flags = appFlags;
            installedApp.nonLocalizedLabel = label;
        } catch (Exception ignored) {}

        IntentFilter filter = new IntentFilter(Intent.ACTION_VIEW);
        filter.addCategory(Intent.CATEGORY_DEFAULT);
        filter.addDataScheme("content");
        filter.setPriority(priority);
        try {
            filter.addDataType(UpdateInstaller.APK_MIME_TYPE);
        } catch (IntentFilter.MalformedMimeTypeException e) {
            throw new AssertionError(e);
        }
        shadowPm.addIntentFilterForActivity(cn, filter);
    }

    private void setSystemDefaultResolver(ComponentName component, String label, int appFlags, File... files) {
        ShadowPackageManager shadowPm = shadowOf(app.getPackageManager());
        ResolveInfo ri = new ResolveInfo();
        ActivityInfo ai = new ActivityInfo();
        ai.packageName = component.getPackageName();
        ai.name = component.getClassName();
        ApplicationInfo appInfo = new ApplicationInfo();
        appInfo.packageName = component.getPackageName();
        appInfo.flags = appFlags;
        appInfo.nonLocalizedLabel = label;
        ai.applicationInfo = appInfo;
        ai.nonLocalizedLabel = label;
        ri.activityInfo = ai;
        ri.nonLocalizedLabel = label;
        ri.isDefault = true;

        File[] targets = (files != null && files.length > 0) ? files : new File[]{sampleApk};
        for (File target : targets) {
            Uri uri = UpdateInstaller.createApkContentUri(app, target);
            shadowPm.addResolveInfoForIntent(UpdateInstaller.createViewIntent(uri), ri);
        }
        Uri probeUri = Uri.parse("content://" + app.getPackageName()
                + ".fileprovider/" + UpdateInstaller.UPDATES_DIR_NAME + "/probe.apk");
        shadowPm.addResolveInfoForIntent(UpdateInstaller.createViewIntent(probeUri), ri);
    }

    private static File writeApk(File target, String content) throws Exception {
        try (FileOutputStream fos = new FileOutputStream(target)) {
            fos.write(content.getBytes(StandardCharsets.UTF_8));
        }
        return target;
    }

    private static void resetFileProviderCache() throws Exception {
        Field cache = FileProvider.class.getDeclaredField("sCache");
        cache.setAccessible(true);
        Object map = cache.get(null);
        if (map instanceof Map<?, ?> m) {
            m.clear();
        }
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

    public static final class ThrowingActivity extends Activity {
        RuntimeException throwOnStart;

        @Override
        public void startActivity(Intent intent) {
            if (throwOnStart != null) throw throwOnStart;
            super.startActivity(intent);
        }
    }
}
