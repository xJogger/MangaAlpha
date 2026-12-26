package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.content.SharedPreferences;

import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry;

import java.io.File;
import java.util.UUID;

public final class AppBootstrapPrefs {
    public enum Mode { UNSET, REMOTE, LOCAL }

    public static final String KEY_UI_LANG = "ui_lang";
    private static final String EMBEDDED_PREFS = "embedded";
    private static final String EMBEDDED_KEY_PORT = "port";
    private static final Object DEVICE_ID_LOCK = new Object();
    private final SharedPreferences prefs;

    public AppBootstrapPrefs(Context context) {
        prefs = context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE);
    }

    public Mode mode() {
        try {
            return Mode.valueOf(prefs.getString("mode", Mode.UNSET.name()));
        } catch (IllegalArgumentException ignored) {
            return Mode.UNSET;
        }
    }

    public String remoteUrl() {
        return prefs.getString("remoteUrl", "");
    }

    public boolean isEinkMode() {
        Mode m = mode();
        return (m == Mode.REMOTE || m == Mode.LOCAL) && prefs.getBoolean("einkMode", false);
    }

    public void setEinkMode(boolean enabled) {
        prefs.edit().putBoolean("einkMode", enabled && mode() != Mode.UNSET).apply();
    }

    public String uiLang() {
        return AppLanguageRegistry.normalize(prefs.getString(KEY_UI_LANG, AppLanguageRegistry.DEFAULT_CODE));
    }

    public void setUiLang(String rawCode) {
        prefs.edit().putString(KEY_UI_LANG, AppLanguageRegistry.normalize(rawCode)).apply();
    }

    public String deviceId() {
        synchronized (DEVICE_ID_LOCK) {
            String id = prefs.getString("deviceId", "");
            if (id.isEmpty()) {
                id = UUID.randomUUID().toString();
                prefs.edit().putString("deviceId", id).apply();
            }
            return id;
        }
    }

    public void useRemote(String address) {
        useRemote(address, false);
    }

    public void useEinkRemote(String address) {
        useRemote(address, true);
    }

    private void useRemote(String address, boolean einkMode) {
        String url = ServerOrigin.parse(address).url;
        prefs.edit().putString("remoteUrl", url).putString("mode", Mode.REMOTE.name())
                .putBoolean("einkMode", einkMode).apply();
    }

    public void useLocal() {
        useLocal(false);
    }

    public void useLocal(boolean einkMode) {
        prefs.edit().putString("mode", Mode.LOCAL.name()).putBoolean("einkMode", einkMode).apply();
    }

    public void listen(SharedPreferences.OnSharedPreferenceChangeListener listener) {
        prefs.registerOnSharedPreferenceChangeListener(listener);
    }

    public void unlisten(SharedPreferences.OnSharedPreferenceChangeListener listener) {
        prefs.unregisterOnSharedPreferenceChangeListener(listener);
    }

    public static boolean hasExistingLibrary(Context context) {
        File files = context.getFilesDir();
        return new File(files, "library/fake-komga-115.db").exists()
                || new File(files, "data/mangaalpha.db").exists()
                || context.getSharedPreferences(EMBEDDED_PREFS, Context.MODE_PRIVATE).contains(EMBEDDED_KEY_PORT);
    }
}
