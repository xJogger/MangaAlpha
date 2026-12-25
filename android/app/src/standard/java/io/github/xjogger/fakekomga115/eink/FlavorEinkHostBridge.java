// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink;

import android.app.Activity;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.IBinder;

import java.io.Closeable;
import java.util.concurrent.atomic.AtomicBoolean;

import io.github.xjogger.fakekomga115.MainActivity;
import io.github.xjogger.fakekomga115.ReaderService;
import io.github.xjogger.fakekomga115.SettingsActivity;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore;
import io.github.xjogger.fakekomga115.shell.ServerHttp;
import mobile.Instance;

/**
 * Standard-edition compile-time host bridge for the shared native [EinkBookshelfActivity].
 * Connects to [ReaderService] in `LOCAL + einkMode`, injects `fk115_mobile_guard` into
 * [PlatformCookieStore], and provides one-tap switching back to standard color mode or
 * [SettingsActivity] without ever tearing down [ReaderService] on unbind.
 */
public final class FlavorEinkHostBridge {
    public static final boolean SUPPORTS_STANDARD_MODE_SWITCH = true;

    private FlavorEinkHostBridge() {}

    public static boolean isLocalEmbeddedMode(Context context) {
        if (context == null) return false;
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(context);
        return prefs.mode() == AppBootstrapPrefs.Mode.LOCAL && prefs.isEinkMode();
    }

    public static Closeable observeLocalServer(Activity activity, EinkLocalServerListener onUpdate) {
        if (activity == null || onUpdate == null) {
            return () -> {};
        }
        final AtomicBoolean closed = new AtomicBoolean(false);
        final ReaderService.LocalBinder[] boundRef = new ReaderService.LocalBinder[1];
        final boolean[] isBound = new boolean[1];

        final ReaderService.Observer observer = (Instance instance, String message) -> {
            if (closed.get()) return;
            final String safeMsg = (message != null && !message.isEmpty()) ? message : "正在启动本机内嵌书库…";
            if (instance != null) {
                String originUrl = null;
                String token = null;
                try {
                    originUrl = instance.origin();
                    token = instance.token();
                } catch (RuntimeException ignored) {}
                if (originUrl != null && !originUrl.isEmpty() && token != null && !token.isEmpty()) {
                    PlatformCookieStore.setCookie(
                            originUrl,
                            ServerHttp.GUARD + "=" + token + "; Path=/; HttpOnly; SameSite=Lax");
                }
                final String finalOrigin = originUrl;
                final String finalToken = token;
                activity.runOnUiThread(() -> {
                    if (!closed.get()) {
                        onUpdate.onUpdate(new EinkLocalServerSnapshot(
                                finalOrigin != null && !finalOrigin.isEmpty(),
                                finalOrigin,
                                safeMsg,
                                finalToken));
                    }
                });
            } else {
                activity.runOnUiThread(() -> {
                    if (!closed.get()) {
                        onUpdate.onUpdate(new EinkLocalServerSnapshot(false, null, safeMsg));
                    }
                });
            }
        };

        final ServiceConnection connection = new ServiceConnection() {
            @Override
            public void onServiceConnected(ComponentName name, IBinder binder) {
                if (closed.get() || !(binder instanceof ReaderService.LocalBinder)) return;
                ReaderService.LocalBinder localBinder = (ReaderService.LocalBinder) binder;
                boundRef[0] = localBinder;
                localBinder.startIfStopped();
                localBinder.watch(observer);
            }

            @Override
            public void onServiceDisconnected(ComponentName name) {
                boundRef[0] = null;
                if (!closed.get()) {
                    activity.runOnUiThread(() -> {
                        if (!closed.get()) {
                            onUpdate.onUpdate(new EinkLocalServerSnapshot(false, null, "本机书库已停止"));
                        }
                    });
                }
            }
        };

        try {
            Intent intent = new Intent(activity, ReaderService.class);
            activity.startForegroundService(intent);
            isBound[0] = activity.bindService(intent, connection, Context.BIND_AUTO_CREATE);
        } catch (RuntimeException e) {
            DiagnosticsLog.append(activity, "error", "android_service", "eink_observe_local",
                    e.getClass().getSimpleName(), "");
            activity.runOnUiThread(() -> {
                if (!closed.get()) {
                    onUpdate.onUpdate(new EinkLocalServerSnapshot(
                            false, null, "本机书库启动失败，请打开手机端设置检查服务状态"));
                }
            });
        }

        // Unbind only; never call stopService/stopNow so ReaderService stays alive across transitions.
        return () -> {
            if (!closed.compareAndSet(false, true)) return;
            ReaderService.LocalBinder b = boundRef[0];
            boundRef[0] = null;
            if (b != null) {
                b.unwatch(observer);
            }
            if (isBound[0]) {
                isBound[0] = false;
                try {
                    activity.unbindService(connection);
                } catch (IllegalArgumentException ignored) {}
            }
        };
    }

    public static void switchBackToStandardColorMode(Activity activity) {
        if (activity == null) return;
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(activity);
        prefs.setEinkMode(false);
        Intent intent = new Intent(activity, MainActivity.class)
                .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        activity.startActivity(intent);
        activity.finish();
    }

    public static void openStandardPhoneSettings(Activity activity) {
        if (activity == null) return;
        Intent intent = new Intent(activity, SettingsActivity.class)
                .addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP);
        activity.startActivity(intent);
    }
}
