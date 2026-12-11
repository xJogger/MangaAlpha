package io.github.xjogger.fakekomga115.updater;

import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.ActivityInfo;
import android.content.pm.ApplicationInfo;
import android.content.pm.ResolveInfo;
import android.net.Uri;
import android.os.Looper;
import android.view.View;
import android.widget.ListView;
import android.widget.TextView;

import androidx.core.content.FileProvider;

import io.github.xjogger.fakekomga115.SettingsActivity;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;

import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowAlertDialog;
import org.robolectric.shadows.ShadowPackageManager;

import java.io.File;
import java.io.FileOutputStream;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.Map;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {34})
public class SettingsActivityUpdateInstallerTest {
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
    public void settingsActivityBranchALaunchesThirdPartyDirectlyWithZeroExtraClicks() throws Exception {
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 200);
        registerInstaller("com.android.packageinstaller", "com.android.packageinstaller.InstallStart",
                "系统安装器", ApplicationInfo.FLAG_SYSTEM, 50);
        setSystemDefaultResolver(installerX, "InstallerX", 0);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote("https://manga.example.com");

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            // Verify e-ink hardware probe section is hidden in non-eink mode.
            Field probeCardField = SettingsActivity.class.getDeclaredField("einkProbeCard");
            probeCardField.setAccessible(true);
            View probeCard = (View) probeCardField.get(activity);
            assertNotNull(probeCard);
            assertEquals(View.GONE, probeCard.getVisibility());

            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, sampleApk);
            shadowOf(Looper.getMainLooper()).idle();

            assertNull("Branch A must NOT show chooser dialog", ShadowAlertDialog.getLatestAlertDialog());
            Intent started = shadowOf(activity).getNextStartedActivity();
            assertNotNull(started);
            assertEquals(installerX, started.getComponent());
            assertViewIntentHasClipDataAndReadGrant(started, UpdateInstaller.createApkContentUri(app, sampleApk));
            assertTrue("APK file must remain intact for external installer", sampleApk.isFile());
        }
    }

    @Test
    public void settingsActivityBranchBShowsInAppChooserAndPreservesApkFile() throws Exception {
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 300);
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 100);
        setSystemDefaultResolver(oemInstaller, "OEM 安装器", ApplicationInfo.FLAG_SYSTEM);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useEinkRemote("https://manga.example.com");

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            // Verify e-ink hardware probe section is visible in e-ink mode.
            Field probeCardField = SettingsActivity.class.getDeclaredField("einkProbeCard");
            probeCardField.setAccessible(true);
            View probeCard = (View) probeCardField.get(activity);
            assertNotNull(probeCard);
            assertEquals(View.VISIBLE, probeCard.getVisibility());

            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, sampleApk);
            shadowOf(Looper.getMainLooper()).idle();

            AlertDialog dialog = ShadowAlertDialog.getLatestAlertDialog();
            assertNotNull("Branch B must display in-app AlertDialog chooser", dialog);
            assertTrue(dialog.isShowing());
            ListView listView = dialog.getListView();
            assertNotNull(listView);
            assertEquals(2, listView.getCount());
            assertEquals("InstallerX（推荐）", listView.getAdapter().getItem(0).toString());
            assertEquals("系统默认安装器", listView.getAdapter().getItem(1).toString());

            // Select InstallerX from the in-app dialog.
            shadowOf(dialog).clickOnItem(0);
            shadowOf(Looper.getMainLooper()).idle();

            Intent started = shadowOf(activity).getNextStartedActivity();
            assertNotNull(started);
            assertEquals(installerX, started.getComponent());
            assertViewIntentHasClipDataAndReadGrant(started, UpdateInstaller.createApkContentUri(app, sampleApk));
            assertTrue("APK file must NOT be deleted immediately after invoking external installer", sampleApk.isFile());

            Field progressTextField = SettingsActivity.class.getDeclaredField("updateProgressText");
            progressTextField.setAccessible(true);
            TextView progressText = (TextView) progressTextField.get(activity);
            assertEquals("正在调用安装器…", progressText.getText().toString());
        }
    }

    @Test
    public void reenteringSettingsActivityDoesNotDeleteHandedOffExternalInstallApk() throws Exception {
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 200);
        setSystemDefaultResolver(installerX, "InstallerX", 0);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote("https://manga.example.com");

        File handedOffApk = writeApk(new File(updatesDir, "v4.1.1-mangaalpha-arm64.apk"), "verified-apk-bytes");
        setSystemDefaultResolver(installerX, "InstallerX", 0, sampleApk, handedOffApk);

        try (ActivityController<SettingsActivity> first = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = first.get();
            shadowOf(Looper.getMainLooper()).idle();
            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, handedOffApk);
            shadowOf(Looper.getMainLooper()).idle();
            assertNotNull(shadowOf(activity).getNextStartedActivity());
        }

        // Age the file mtime past 6h so only persisted protection keeps it alive across Activity recreation.
        assertTrue(handedOffApk.setLastModified(System.currentTimeMillis() - UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS - 60_000L));

        // Re-enter SettingsActivity (new instance where in-memory activeInstallApk is null) and run cleanup.
        try (ActivityController<SettingsActivity> second = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity secondActivity = second.get();
            shadowOf(Looper.getMainLooper()).idle();
            // Also directly run the exact startup cleanup call on the new Activity context.
            UpdateInstaller.cleanupStaleApks(secondActivity.getApplicationContext(), null);
            assertTrue("Re-entering SettingsActivity must NOT delete APK handed to external installer", handedOffApk.isFile());
        }
    }

    @Test
    public void settingsActivityDefersDirectInstallerLaunchWhilePausedAndResumesOnForeground() throws Exception {
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 200);
        setSystemDefaultResolver(installerX, "InstallerX", 0);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote("https://manga.example.com");

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            // Simulate user switching to background while APK download is running.
            controller.pause();
            shadowOf(Looper.getMainLooper()).idle();

            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, sampleApk);
            shadowOf(Looper.getMainLooper()).idle();

            assertNull("Must NOT call startActivity while Activity is backgrounded",
                    shadowOf(activity).getNextStartedActivity());
            assertNull("Must NOT show chooser dialog while Activity is backgrounded",
                    ShadowAlertDialog.getLatestAlertDialog());

            Field progressTextField = SettingsActivity.class.getDeclaredField("updateProgressText");
            progressTextField.setAccessible(true);
            TextView progressText = (TextView) progressTextField.get(activity);
            assertEquals("更新包已就绪，回到前台继续安装", progressText.getText().toString());

            Field pendingField = SettingsActivity.class.getDeclaredField("pendingInstallApk");
            pendingField.setAccessible(true);
            assertEquals(sampleApk, pendingField.get(activity));

            // User returns to foreground -> onResume automatically launches InstallerX.
            controller.resume();
            shadowOf(Looper.getMainLooper()).idle();

            Intent started = shadowOf(activity).getNextStartedActivity();
            assertNotNull("Returning to foreground must automatically launch deferred installer", started);
            assertEquals(installerX, started.getComponent());
            assertViewIntentHasClipDataAndReadGrant(started, UpdateInstaller.createApkContentUri(app, sampleApk));
            assertNull("pendingInstallApk should be cleared once resumed and launched", pendingField.get(activity));
            assertTrue(sampleApk.isFile());
        }
    }

    @Test
    public void settingsActivityDefersChooserDialogWhilePausedAndShowsOnResume() throws Exception {
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        ComponentName installerX = new ComponentName(
                "com.rosan.installer.x", "com.rosan.installer.x.InstallActivity");
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 300);
        registerInstaller(installerX.getPackageName(), installerX.getClassName(), "InstallerX", 0, 100);
        setSystemDefaultResolver(oemInstaller, "OEM 安装器", ApplicationInfo.FLAG_SYSTEM);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote("https://manga.example.com");

        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();

            controller.pause();
            shadowOf(Looper.getMainLooper()).idle();

            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, sampleApk);
            shadowOf(Looper.getMainLooper()).idle();

            assertNull("Chooser dialog must be deferred while paused", ShadowAlertDialog.getLatestAlertDialog());

            controller.resume();
            shadowOf(Looper.getMainLooper()).idle();

            AlertDialog dialog = ShadowAlertDialog.getLatestAlertDialog();
            assertNotNull("Chooser dialog must appear automatically when resumed", dialog);
            assertTrue(dialog.isShowing());
        }
    }

    @Test
    public void settingsActivityChooserListsGenericFileManagersNeutrally() throws Exception {
        ComponentName oemInstaller = new ComponentName(
                "com.miui.packageinstaller", "com.miui.packageinstaller.InstallActivity");
        ComponentName mtManager = new ComponentName("bin.mt.plus", "bin.mt.plus.ApkInstallActivity");
        ComponentName zArchiver = new ComponentName("ru.zdevs.zarchiver", "ru.zdevs.zarchiver.ZArchiver");
        registerInstaller(oemInstaller.getPackageName(), oemInstaller.getClassName(),
                "OEM 安装器", ApplicationInfo.FLAG_SYSTEM, 300);
        registerInstaller(mtManager.getPackageName(), mtManager.getClassName(), "MT 管理器", 0, 120);
        registerInstaller(zArchiver.getPackageName(), zArchiver.getClassName(), "ZArchiver", 0, 100);
        setSystemDefaultResolver(oemInstaller, "OEM 安装器", ApplicationInfo.FLAG_SYSTEM);

        AppBootstrapPrefs prefs = new AppBootstrapPrefs(app);
        prefs.useRemote("https://manga.example.com");
        try (ActivityController<SettingsActivity> controller = Robolectric.buildActivity(SettingsActivity.class).setup()) {
            SettingsActivity activity = controller.get();
            shadowOf(Looper.getMainLooper()).idle();
            Method launchMethod = SettingsActivity.class.getDeclaredMethod("launchApkInstaller", File.class);
            launchMethod.setAccessible(true);
            launchMethod.invoke(activity, sampleApk);
            shadowOf(Looper.getMainLooper()).idle();

            AlertDialog dialog = ShadowAlertDialog.getLatestAlertDialog();
            assertNotNull(dialog);
            ListView lv = dialog.getListView();
            assertEquals(3, lv.getCount());
            assertEquals("MT 管理器", lv.getAdapter().getItem(0).toString());
            assertEquals("ZArchiver", lv.getAdapter().getItem(1).toString());
            assertEquals("系统默认安装器", lv.getAdapter().getItem(2).toString());
        }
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
}
