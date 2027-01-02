// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;

import java.io.Closeable;
import java.util.concurrent.atomic.AtomicBoolean;

import io.github.xjogger.fakekomga115.SettingsActivity;
import io.github.xjogger.fakekomga115.i18n.AppStrings;
import io.github.xjogger.fakekomga115.mihon.StandardMihonActivity;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.EmbeddedServerBinding;
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore;
import io.github.xjogger.fakekomga115.shell.ServerHttp;
import mobile.Instance;

/**
 * Standard-edition compile-time host bridge for the shared native [EinkBookshelfActivity].
 * Connects to [io.github.xjogger.fakekomga115.ReaderService] via [EmbeddedServerBinding] in
 * `LOCAL + einkMode`, injects `fk115_mobile_guard` into [PlatformCookieStore], and provides
 * one-tap switching back to standard color mode or [SettingsActivity] without tearing down
 * `ReaderService` on unbind.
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
        final EmbeddedServerBinding binding = EmbeddedServerBinding.startAndBind(
                activity,
                "eink_observe_local",
                true,
                new EmbeddedServerBinding.Listener() {
                    @Override
                    public void onStateChanged(Instance instance, String message) {
                        if (closed.get()) return;
                        final String safeMsg = (message != null && !message.isEmpty())
                                ? AppStrings.tr(message)
                                : AppStrings.tr("正在启动本机内嵌书库…");
                        if (instance != null) {
                            String originUrl = null;
                            String token = null;
                            try {
                                originUrl = instance.origin();
                                token = instance.token();
                            } catch (RuntimeException ignored) {}
                            if (originUrl != null && !originUrl.isEmpty()
                                    && token != null && !token.isEmpty()) {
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
                    }

                    @Override
                    public void onDisconnected() {
                        activity.runOnUiThread(() -> {
                            if (!closed.get()) {
                                onUpdate.onUpdate(new EinkLocalServerSnapshot(
                                        false, null, AppStrings.tr("本机书库已停止")));
                            }
                        });
                    }

                    @Override
                    public void onBindError(RuntimeException error) {
                        activity.runOnUiThread(() -> {
                            if (!closed.get()) {
                                onUpdate.onUpdate(new EinkLocalServerSnapshot(
                                        false, null, AppStrings.tr("本机书库启动失败，请打开手机端设置检查服务状态")));
                            }
                        });
                    }
                });

        return () -> {
            if (!closed.compareAndSet(false, true)) return;
            binding.close();
        };
    }

    public static void switchBackToStandardColorMode(Activity activity) {
        if (activity == null) return;
        AppBootstrapPrefs prefs = new AppBootstrapPrefs(activity);
        prefs.setEinkMode(false);
        Intent intent = new Intent(activity, StandardMihonActivity.class)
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
