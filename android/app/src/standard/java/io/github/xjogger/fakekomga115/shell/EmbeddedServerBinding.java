// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.shell;

import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.IBinder;

import java.io.Closeable;
import java.util.concurrent.atomic.AtomicBoolean;

import io.github.xjogger.fakekomga115.ReaderService;
import mobile.Instance;

/**
 * Unified lifecycle-safe binder for the embedded Go [ReaderService] across standard-edition
 * hosts ([io.github.xjogger.fakekomga115.MainActivity],
 * [io.github.xjogger.fakekomga115.SettingsActivity], and
 * [io.github.xjogger.fakekomga115.eink.FlavorEinkHostBridge]).
 *
 * Closing this binding only unwatches and calls `unbindService`; it NEVER calls `stopService`
 * or `stopNow`, so [ReaderService] stays alive across activity transitions.
 */
public final class EmbeddedServerBinding implements Closeable {
    public interface Listener {
        void onStateChanged(Instance instance, String message);

        default void onDisconnected() {}

        default void onBindError(RuntimeException error) {}
    }

    private final Context context;
    private final String diagStage;
    private final Listener listener;
    private final AtomicBoolean closed = new AtomicBoolean(false);
    private volatile boolean pendingStartOnConnect;
    private volatile ReaderService.LocalBinder binder;
    private boolean bound;

    private final ReaderService.Observer observer;
    private final ServiceConnection connection;

    private EmbeddedServerBinding(
            Context context,
            String diagStage,
            boolean startIfStoppedOnConnect,
            Listener listener) {
        this.context = context;
        this.diagStage = diagStage;
        this.pendingStartOnConnect = startIfStoppedOnConnect;
        this.listener = listener;
        this.observer = (instance, message) -> {
            if (!closed.get() && this.listener != null) {
                this.listener.onStateChanged(instance, message);
            }
        };
        this.connection = new ServiceConnection() {
            @Override
            public void onServiceConnected(ComponentName name, IBinder service) {
                if (closed.get() || !bound || !(service instanceof ReaderService.LocalBinder)) {
                    return;
                }
                ReaderService.LocalBinder localBinder = (ReaderService.LocalBinder) service;
                binder = localBinder;
                boolean shouldStart = pendingStartOnConnect;
                pendingStartOnConnect = false;
                if (shouldStart) {
                    localBinder.startIfStopped();
                }
                localBinder.watch(observer);
            }

            @Override
            public void onServiceDisconnected(ComponentName name) {
                binder = null;
                if (!closed.get() && EmbeddedServerBinding.this.listener != null) {
                    EmbeddedServerBinding.this.listener.onDisconnected();
                }
            }
        };
    }

    /**
     * Starts [ReaderService] in the foreground and binds to it with `BIND_AUTO_CREATE`.
     */
    public static EmbeddedServerBinding startAndBind(
            Context context,
            String diagStage,
            boolean startIfStoppedOnConnect,
            Listener listener) {
        EmbeddedServerBinding binding = new EmbeddedServerBinding(
                context, diagStage, startIfStoppedOnConnect, listener);
        binding.startForegroundAndBind(startIfStoppedOnConnect);
        return binding;
    }

    /**
     * Binds to an already-running [ReaderService] without auto-starting it (bind flags = `0`).
     */
    public static EmbeddedServerBinding bindExisting(
            Context context,
            String diagStage,
            Listener listener) {
        EmbeddedServerBinding binding = new EmbeddedServerBinding(
                context, diagStage, false, listener);
        binding.bindOnly(0);
        return binding;
    }

    public void startServiceAndEnsureRunning() {
        startForegroundAndBind(true);
    }

    private void startForegroundAndBind(boolean ensureRunningOnConnect) {
        if (closed.get()) return;
        try {
            Intent intent = new Intent(context, ReaderService.class);
            context.startForegroundService(intent);
            if (ensureRunningOnConnect && binder == null) {
                pendingStartOnConnect = true;
            }
            if (!bound) {
                bound = context.bindService(intent, connection, Context.BIND_AUTO_CREATE);
            }
            ReaderService.LocalBinder current = binder;
            if (current != null) {
                pendingStartOnConnect = false;
                current.startIfStopped();
            } else if (ensureRunningOnConnect) {
                pendingStartOnConnect = true;
            }
        } catch (RuntimeException e) {
            DiagnosticsLog.append(context, "error", "android_service", diagStage,
                    e.getClass().getSimpleName(), "");
            if (!closed.get() && listener != null) {
                listener.onBindError(e);
            }
        }
    }

    private void bindOnly(int flags) {
        if (closed.get() || bound) return;
        try {
            Intent intent = new Intent(context, ReaderService.class);
            bound = context.bindService(intent, connection, flags);
        } catch (RuntimeException e) {
            DiagnosticsLog.append(context, "error", "android_service", diagStage,
                    e.getClass().getSimpleName(), "");
            if (!closed.get() && listener != null) {
                listener.onBindError(e);
            }
        }
    }

    public ReaderService.LocalBinder getBinder() {
        return closed.get() ? null : binder;
    }

    public boolean isClosed() {
        return closed.get();
    }

    @Override
    public void close() {
        if (!closed.compareAndSet(false, true)) return;
        pendingStartOnConnect = false;
        ReaderService.LocalBinder current = binder;
        binder = null;
        if (current != null) {
            current.unwatch(observer);
        }
        if (bound) {
            bound = false;
            try {
                context.unbindService(connection);
            } catch (IllegalArgumentException ignored) {}
        }
    }
}
