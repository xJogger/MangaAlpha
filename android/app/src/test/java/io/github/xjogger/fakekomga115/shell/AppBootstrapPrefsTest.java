package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.content.SharedPreferences;

import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.util.UUID;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class AppBootstrapPrefsTest {
    private static final String SERVER = "https://manga.example.com";
    private final Context context = RuntimeEnvironment.getApplication();
    private final AppBootstrapPrefs prefs = new AppBootstrapPrefs(context);

    @Test public void switchesModesWithOneDeviceId() {
        assertEquals(AppBootstrapPrefs.Mode.UNSET, prefs.mode());
        assertFalse(prefs.isEinkMode());
        String id = prefs.deviceId();
        assertEquals(id, UUID.fromString(id).toString());

        prefs.useEinkRemote(SERVER);
        assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
        assertTrue(prefs.isEinkMode());
        assertTrue(new AppBootstrapPrefs(context).isEinkMode());
        assertEquals(SERVER, prefs.remoteUrl());

        prefs.useRemote(SERVER);
        assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
        assertFalse(prefs.isEinkMode());
        prefs.setEinkMode(true);
        assertTrue(prefs.isEinkMode());
        prefs.setEinkMode(false);
        assertFalse(prefs.isEinkMode());

        prefs.useEinkRemote(SERVER);
        prefs.useLocal();
        assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        assertFalse(prefs.isEinkMode());
        prefs.setEinkMode(true);
        assertTrue(prefs.isEinkMode());
        assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        prefs.setEinkMode(false);
        assertFalse(prefs.isEinkMode());
        prefs.useLocal(true);
        assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        assertTrue(prefs.isEinkMode());
        prefs.useLocal(false);
        assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        assertFalse(prefs.isEinkMode());
        AppBootstrapPrefs reopened = new AppBootstrapPrefs(context);
        assertEquals(id, reopened.deviceId());
        assertEquals(SERVER, reopened.remoteUrl());
        assertEquals(id, context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE)
                .getString("deviceId", ""));
    }

    @Test public void legacyRemoteAndLocalPreferencesKeepTheirModes() {
        SharedPreferences legacy = context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE);
        legacy.edit().putString("mode", "REMOTE").putString("remoteUrl", SERVER).commit();
        assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode());
        assertEquals(SERVER, prefs.remoteUrl());
        assertFalse(prefs.isEinkMode());
        legacy.edit().putString("mode", "LOCAL").commit();
        assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode());
        assertFalse(prefs.isEinkMode());
        assertEquals(SERVER, prefs.remoteUrl());
    }
}
