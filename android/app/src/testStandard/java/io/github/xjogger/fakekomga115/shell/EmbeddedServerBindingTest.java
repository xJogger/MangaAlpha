package io.github.xjogger.fakekomga115.shell;

import android.content.ComponentName;
import android.content.Context;
import android.content.ContextWrapper;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.Looper;

import io.github.xjogger.fakekomga115.MainActivity;
import io.github.xjogger.fakekomga115.ReaderService;
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.android.controller.ServiceController;
import org.robolectric.annotation.Config;

import java.lang.reflect.Field;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, shadows = {
        StandardEinkBridgeAndCookieStoreTest.ShadowWebViewProvider.class,
        StandardEinkBridgeAndCookieStoreTest.ShadowServiceWorkerController.class
})
public class EmbeddedServerBindingTest {
    private static final String ACTION_STOP = "io.github.xjogger.fakekomga115.STOP";

    private Context app;

    @Before
    public void setUp() {
        app = RuntimeEnvironment.getApplication();
        AutoUpdateChecker.resetForTest(app);
        AutoUpdateChecker.setConnectedOverrideForTest(false);
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        new AppBootstrapPrefs(app).useLocal();
    }

    @After
    public void tearDown() {
        AutoUpdateChecker.resetForTest(app);
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit();
        shadowOf(Looper.getMainLooper()).idle();
    }

    @Test
    public void startServiceAndEnsureRunningWhileUnboundTriggersStartIfStoppedOnAsyncConnect() throws Exception {
        ServiceController<ReaderService> svcCtrl = Robolectric.buildService(ReaderService.class).create();
        ReaderService service = svcCtrl.get();
        ReaderService.LocalBinder localBinder = enterStoppingResidentState(service);
        assertTrue("Precondition: ReaderService must be in stopping=true resident state", isStopping(service));

        // Verify plain onStartCommand while stopping=true is ignored (reproducing resident-stop trap).
        service.onStartCommand(new Intent(app, ReaderService.class), 0, 2);
        assertTrue("Plain onStartCommand must not clear stopping=true", isStopping(service));

        DeferredBindContext bindCtx = new DeferredBindContext(app);
        List<String> observedMessages = new CopyOnWriteArrayList<>();
        EmbeddedServerBinding binding = EmbeddedServerBinding.bindExisting(
                bindCtx, "test_bind", (instance, message) -> observedMessages.add(message));
        try {
            assertNotNull("bindExisting must register ServiceConnection", bindCtx.lastConnection);
            assertNull("Binder must still be null before async onServiceConnected", binding.getBinder());

            // Calling startServiceAndEnsureRunning while binder == null must arm pendingStartOnConnect.
            binding.startServiceAndEnsureRunning();
            assertEquals(1, bindCtx.startForegroundCalls);
            assertNull(binding.getBinder());

            // Delivering async onServiceConnected must consume pendingStartOnConnect and invoke startIfStopped().
            ComponentName component = new ComponentName(app, ReaderService.class);
            bindCtx.lastConnection.onServiceConnected(component, localBinder);

            assertFalse("Async onServiceConnected must clear stopping via startIfStopped()", isStopping(service));
            assertTrue("Listener must receive starting message after startIfStopped(): " + observedMessages,
                    observedMessages.contains("正在启动本机书库…"));

            // Once consumed, a subsequent disconnect + spontaneous reconnect must NOT spuriously restart a stopped service.
            service.onStartCommand(new Intent(app, ReaderService.class).setAction(ACTION_STOP), 0, 3);
            assertTrue(isStopping(service));
            observedMessages.clear();

            bindCtx.lastConnection.onServiceDisconnected(component);
            assertNull(binding.getBinder());
            bindCtx.lastConnection.onServiceConnected(component, localBinder);

            assertTrue("Spontaneous reconnect without a new start request must keep stopping=true", isStopping(service));
            assertEquals(List.of("本机书库已停止"), observedMessages);
        } finally {
            binding.close();
            svcCtrl.destroy();
            shadowOf(Looper.getMainLooper()).idle();
        }
    }

    @Test
    public void bindExistingWithoutStartRequestDoesNotRestartStoppingService() throws Exception {
        ServiceController<ReaderService> svcCtrl = Robolectric.buildService(ReaderService.class).create();
        ReaderService service = svcCtrl.get();
        ReaderService.LocalBinder localBinder = enterStoppingResidentState(service);

        DeferredBindContext bindCtx = new DeferredBindContext(app);
        List<String> observedMessages = new CopyOnWriteArrayList<>();
        EmbeddedServerBinding binding = EmbeddedServerBinding.bindExisting(
                bindCtx, "test_bind_only", (instance, message) -> observedMessages.add(message));
        try {
            assertNotNull(bindCtx.lastConnection);
            bindCtx.lastConnection.onServiceConnected(new ComponentName(app, ReaderService.class), localBinder);

            assertTrue("bindExisting alone must not auto-start a stopping service", isStopping(service));
            assertEquals(List.of("本机书库已停止"), observedMessages);
        } finally {
            binding.close();
            svcCtrl.destroy();
            shadowOf(Looper.getMainLooper()).idle();
        }
    }

    @Test
    public void mainActivityStartLocalRestartsResidentStoppingReaderService() throws Exception {
        ServiceController<ReaderService> svcCtrl = Robolectric.buildService(ReaderService.class).create();
        ReaderService service = svcCtrl.get();
        ReaderService.LocalBinder localBinder = enterStoppingResidentState(service);

        List<String> serviceMessages = new CopyOnWriteArrayList<>();
        ReaderService.Observer probe = (instance, message) -> serviceMessages.add(message);
        localBinder.watch(probe);
        assertEquals(List.of("本机书库已停止"), serviceMessages);

        ComponentName component = new ComponentName(app, ReaderService.class);
        shadowOf(RuntimeEnvironment.getApplication()).setComponentNameAndServiceForBindService(component, localBinder);

        try (ActivityController<MainActivity> controller = Robolectric.buildActivity(MainActivity.class).setup()) {
            MainActivity activity = controller.get();
            assertNotNull(activity);
            shadowOf(Looper.getMainLooper()).idle();

            assertTrue(
                    "MainActivity.startLocal() must wake resident stopping=true ReaderService via startIfStopped(); observed="
                            + serviceMessages,
                    serviceMessages.contains("正在启动本机书库…"));
        } finally {
            localBinder.unwatch(probe);
            svcCtrl.destroy();
            shadowOf(Looper.getMainLooper()).idle();
        }
    }

    private ReaderService.LocalBinder enterStoppingResidentState(ReaderService service) {
        ReaderService.LocalBinder binder = (ReaderService.LocalBinder) service.onBind(new Intent(app, ReaderService.class));
        assertNotNull("ReaderService.onBind must return LocalBinder in LOCAL mode", binder);
        service.onStartCommand(new Intent(app, ReaderService.class).setAction(ACTION_STOP), 0, 1);
        return binder;
    }

    private static boolean isStopping(ReaderService service) throws Exception {
        Field field = ReaderService.class.getDeclaredField("stopping");
        field.setAccessible(true);
        return field.getBoolean(service);
    }

    private static final class DeferredBindContext extends ContextWrapper {
        int startForegroundCalls;
        ServiceConnection lastConnection;
        boolean unbound;

        DeferredBindContext(Context base) {
            super(base);
        }

        @Override
        public ComponentName startForegroundService(Intent service) {
            startForegroundCalls++;
            return service.getComponent();
        }

        @Override
        public boolean bindService(Intent service, ServiceConnection conn, int flags) {
            lastConnection = conn;
            return true;
        }

        @Override
        public void unbindService(ServiceConnection conn) {
            unbound = true;
        }
    }
}
