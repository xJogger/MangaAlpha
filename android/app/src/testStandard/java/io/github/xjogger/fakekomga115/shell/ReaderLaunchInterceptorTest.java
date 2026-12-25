package io.github.xjogger.fakekomga115.shell;

import android.app.Activity;
import android.content.Intent;
import android.net.Uri;
import android.webkit.CookieManager;
import android.webkit.ValueCallback;
import android.webkit.WebView;

import org.json.JSONObject;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.util.ArrayList;
import java.util.List;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class ReaderLaunchInterceptorTest {
    private ServerOrigin origin;

    @Before
    public void setUp() {
        origin = ServerOrigin.parse("https://manga.example.com");
        PlatformCookieStore.clearAll();
        CookieManager.getInstance().removeAllCookies(null);
        CookieManager.getInstance().setCookie(origin.url, "fk115_session=test-session");
        ReaderLaunchInterceptor.register((host, requestCode, request) -> true);
    }

    @After
    public void tearDown() {
        ReaderLaunchInterceptor.register(null);
    }

    @Test
    public void dispatchReturnEmitsRefreshEventWithoutProgressForProbedEpub() throws Exception {
        ReaderLaunchInterceptor interceptor = new ReaderLaunchInterceptor();
        Uri readerUri = Uri.parse(origin.url + "/reader/series/series-1/book/epub-1?incognito=1");
        assertTrue(interceptor.open(new Activity(), origin, readerUri, false, false));

        RecordingWebView web = new RecordingWebView(origin.url + "/series/series-1");
        Intent result = new Intent()
                .putExtra("bookId", "epub-1")
                .putExtra("page", 1)
                .putExtra("userId", "user-42")
                .putExtra("refresh", true);

        assertNull(interceptor.dispatchReturn(origin, web, false, Activity.RESULT_OK, result));
        assertEquals(1, web.scripts.size());
        assertFalse(web.reloaded);

        String script = web.scripts.get(0);
        assertTrue(script.contains("mangaalpha:reader-return"));
        int start = script.indexOf("{detail:") + "{detail:".length();
        int end = script.lastIndexOf("}));");
        JSONObject detail = new JSONObject(script.substring(start, end));
        assertEquals("series-1", detail.getString("seriesId"));
        assertEquals("epub-1", detail.getString("bookId"));
        assertEquals("user-42", detail.getString("userId"));
        assertTrue(detail.getBoolean("refresh"));
        assertEquals(0, detail.getJSONArray("progress").length());
    }

    @Test
    public void dispatchReturnReloadsEinkPageWhenRefreshFlagIsSet() {
        ReaderLaunchInterceptor interceptor = new ReaderLaunchInterceptor();
        Uri readerUri = Uri.parse(origin.url + "/reader/series/series-1/book/epub-1");
        assertTrue(interceptor.open(new Activity(), origin, readerUri, false, true));

        RecordingWebView web = new RecordingWebView(origin.url + "/eink/series/series-1");
        Intent result = new Intent()
                .putExtra("bookId", "epub-1")
                .putExtra("userId", "user-42")
                .putExtra("refresh", true);

        assertNull(interceptor.dispatchReturn(origin, web, false, Activity.RESULT_OK, result));
        assertEquals(1, web.scripts.size());
        assertTrue(web.reloaded);
    }

    private static final class RecordingWebView extends WebView {
        private final String currentUrl;
        final List<String> scripts = new ArrayList<>();
        boolean reloaded;

        RecordingWebView(String currentUrl) {
            super(RuntimeEnvironment.getApplication());
            this.currentUrl = currentUrl;
        }

        @Override public String getUrl() { return currentUrl; }

        @Override
        public void evaluateJavascript(String script, ValueCallback<String> resultCallback) {
            scripts.add(script);
        }

        @Override
        public void reload() {
            reloaded = true;
        }
    }
}
