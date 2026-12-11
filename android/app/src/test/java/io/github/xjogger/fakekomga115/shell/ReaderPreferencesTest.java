package io.github.xjogger.fakekomga115.shell;

import android.os.Looper;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.zip.GZIPOutputStream;

import okhttp3.OkHttpClient;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.robolectric.Shadows.shadowOf;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class ReaderPreferencesTest {
    private LocalTestHttpServer server;
    private ServerOrigin origin;
    private final AtomicInteger usersMeCalls = new AtomicInteger();
    private final AtomicInteger listCalls = new AtomicInteger();
    private final AtomicInteger patchCalls = new AtomicInteger();
    private final AtomicInteger registerCalls = new AtomicInteger();
    private final AtomicInteger failNextListStatus = new AtomicInteger();

    @Before
    public void setUp() throws Exception {
        ReaderPreferences.resetCachesForTest();
        ReaderPreferences.setHttpClientForTest(new OkHttpClient.Builder()
                .followRedirects(false)
                .followSslRedirects(false)
                .build());
        PlatformCookieStore.clearAll();
        shadowOf(Looper.getMainLooper()).idle();

        server = new LocalTestHttpServer(req -> {
            String cookie = req.header("Cookie");
            if ("/api/v1/users/me".equals(req.path)) {
                usersMeCalls.incrementAndGet();
                String userId = cookie != null && cookie.contains("alice") ? "u-alice" : "u-bob";
                byte[] body = gzip(("{\"id\":\"" + userId + "\"}").getBytes(StandardCharsets.UTF_8));
                return new LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .setHeader("Content-Encoding", "gzip")
                        .body(body);
            }
            if ("/api/v1/client-settings/user/list".equals(req.path)) {
                listCalls.incrementAndGet();
                int forced = failNextListStatus.getAndSet(0);
                if (forced != 0) {
                    return new LocalTestHttpServer.Response(forced, "Error");
                }
                return new LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .body("{\"android.reader.global\":{\"value\":\"{\\\"useWebReader\\\":true}\"}}");
            }
            if ("/api/v1/client-settings/user".equals(req.path) && "PATCH".equals(req.method)) {
                patchCalls.incrementAndGet();
                return new LocalTestHttpServer.Response(204, "No Content");
            }
            if ("/admin/api/me/devices/register".equals(req.path)) {
                registerCalls.incrementAndGet();
                return new LocalTestHttpServer.Response(204, "No Content");
            }
            return new LocalTestHttpServer.Response(404, "Not Found");
        });
        origin = ServerOrigin.parse(server.url());
    }

    @After
    public void tearDown() {
        ReaderPreferences.setHttpClientForTest(null);
        ReaderPreferences.resetCachesForTest();
        PlatformCookieStore.clearAll();
        shadowOf(Looper.getMainLooper()).idle();
        if (server != null) server.close();
    }

    @Test
    public void loadAndRegisterDeviceShareCachedUserIdForSameSession() {
        setSessionCookie("fk115_session=alice-session; Path=/");
        ReaderPreferences.Session session = new ReaderPreferences.Session(origin, false);

        ReaderPreferences.State state = ReaderPreferences.load(session);
        assertTrue(state.synced);
        assertTrue(state.useWebReader);
        assertEquals("u-alice", state.userId);
        assertEquals(1, usersMeCalls.get());
        assertEquals(1, listCalls.get());

        assertTrue(ReaderPreferences.registerDevice(session, "dev-1", "Pixel", false));
        assertEquals(1, registerCalls.get());
        assertEquals(1, usersMeCalls.get());

        ReaderPreferences.State saved = ReaderPreferences.save(session, null, false);
        assertTrue(saved.synced);
        assertFalse(saved.useWebReader);
        assertEquals("u-alice", saved.userId);
        assertEquals(1, patchCalls.get());
        assertEquals(1, usersMeCalls.get());
    }

    @Test
    public void differentSessionKeyFetchesItsOwnUserId() {
        setSessionCookie("fk115_session=alice-session; Path=/");
        ReaderPreferences.Session alice = new ReaderPreferences.Session(origin, false);
        assertEquals("u-alice", ReaderPreferences.load(alice).userId);
        assertEquals(1, usersMeCalls.get());

        setSessionCookie("fk115_session=bob-session; Path=/");
        ReaderPreferences.Session bob = new ReaderPreferences.Session(origin, false);
        assertEquals("u-bob", ReaderPreferences.load(bob).userId);
        assertEquals(2, usersMeCalls.get());
    }

    @Test
    public void http401And403EvictCachedUserIdSoNextCallRefetchesUsersMe() {
        setSessionCookie("fk115_session=alice-session; Path=/");
        ReaderPreferences.Session session = new ReaderPreferences.Session(origin, false);

        ReaderPreferences.State initial = ReaderPreferences.load(session);
        assertTrue(initial.synced);
        assertEquals(1, usersMeCalls.get());

        failNextListStatus.set(401);
        ReaderPreferences.State failed401 = ReaderPreferences.load(session);
        assertFalse(failed401.synced);
        assertEquals(1, usersMeCalls.get());

        ReaderPreferences.State recovered = ReaderPreferences.load(session);
        assertTrue(recovered.synced);
        assertEquals("u-alice", recovered.userId);
        assertEquals(2, usersMeCalls.get());

        failNextListStatus.set(403);
        ReaderPreferences.State failed403 = ReaderPreferences.load(session);
        assertFalse(failed403.synced);
        assertEquals(2, usersMeCalls.get());

        ReaderPreferences.State recoveredAfter403 = ReaderPreferences.load(session);
        assertTrue(recoveredAfter403.synced);
        assertEquals("u-alice", recoveredAfter403.userId);
        assertEquals(3, usersMeCalls.get());
    }

    private void setSessionCookie(String value) {
        PlatformCookieStore.setCookie(origin.url, value);
        shadowOf(Looper.getMainLooper()).idle();
    }

    private static byte[] gzip(byte[] raw) throws IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        try (GZIPOutputStream gzip = new GZIPOutputStream(out)) {
            gzip.write(raw);
        }
        return out.toByteArray();
    }
}
