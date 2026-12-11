package io.github.xjogger.fakekomga115.shell;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.net.Uri;
import android.webkit.WebView;

import org.json.JSONException;
import org.json.JSONArray;
import org.json.JSONObject;

import java.util.List;

public final class ReaderLaunchInterceptor {
    public static final int REQUEST_CODE = 13;
    public static final String SPA_PROMPT = "mangaalpha:open-reader";
    private static NativeReaderLauncher launcher;
    private Request active;
    private String activeSessionKey;

    public static final class Request {
        public final String origin;
        public final boolean local;
        public final String sessionKey;
        public final String seriesId;
        public final String bookId;
        public final int page;
        public final boolean incognito;
        public final boolean einkMode;

        Request(ReaderPreferences.Session session, String seriesId, String bookId, int page, boolean incognito, boolean einkMode) {
            this.origin = session.origin.url;
            this.local = session.local;
            this.sessionKey = session.key;
            this.seriesId = seriesId;
            this.bookId = bookId;
            this.page = page;
            this.incognito = incognito;
            this.einkMode = einkMode;
        }
    }

    public static void register(NativeReaderLauncher value) {
        launcher = value;
    }

    public static boolean available() {
        return launcher != null;
    }

    public boolean open(Activity host, ServerOrigin origin, Uri uri, boolean local, boolean einkMode) {
        if (launcher == null || origin == null || !origin.contains(uri)) return false;
        ReaderPreferences.Session session = new ReaderPreferences.Session(origin, local);
        Request request = parse(session, uri, einkMode);
        if (request == null) return false;
        if (!einkMode && !request.incognito && ReaderPreferences.useWebReader(session)) return false;
        if (active != null) return true;
        try {
            if (!launcher.launch(host, REQUEST_CODE, request)) return false;
            active = request;
            activeSessionKey = session.key;
            return true;
        } catch (ActivityNotFoundException ignored) {
            return false;
        }
    }

    public static boolean isShortBookLink(Uri uri) {
        List<String> parts = uri.getPathSegments();
        return parts.size() == 3 && "reader".equals(parts.get(0)) && "book".equals(parts.get(1))
                && parts.get(2).matches("[A-Za-z0-9_-]+");
    }

    private static Request parse(ReaderPreferences.Session session, Uri uri, boolean einkMode) {
        List<String> parts = uri.getPathSegments();
        if (parts.size() != 5 || !"reader".equals(parts.get(0)) || !"series".equals(parts.get(1))
                || !"book".equals(parts.get(3)) || !parts.get(2).matches("[A-Za-z0-9_-]+")
                || !parts.get(4).matches("[A-Za-z0-9_-]+")) return null;
        int page = 0;
        try { page = Math.max(1, Integer.parseInt(uri.getQueryParameter("page"))); }
        catch (NumberFormatException ignored) {}
        String privateMode = uri.getQueryParameter("incognito");
        return new Request(session, parts.get(2), parts.get(4), page,
                "1".equals(privateMode) || "true".equalsIgnoreCase(privateMode), einkMode);
    }

    public Uri dispatchReturn(ServerOrigin origin, WebView web, boolean local, int result, Intent data) {
        Request request = active;
        String sessionKey = activeSessionKey;
        clear();
        if (request == null || origin == null || web == null || !origin.url.equals(request.origin)
                || !origin.contains(web.getUrl()) || result != Activity.RESULT_OK || data == null) return null;
        ReaderPreferences.Session session = new ReaderPreferences.Session(origin, local);
        if (!session.key.equals(sessionKey)) return null;
        try {
            boolean refresh = data.getBooleanExtra("refresh", false);
            String progress = data.getStringExtra("progress");
            String userId = data.getStringExtra("userId");
            boolean hasProgress = progress != null && !request.incognito;
            if (userId != null && (hasProgress || refresh)) {
                JSONObject detail = new JSONObject().put("seriesId", request.seriesId)
                        .put("bookId", data.getStringExtra("bookId"))
                        .put("page", data.getIntExtra("page", request.page))
                        .put("userId", userId)
                        .put("progress", hasProgress ? new JSONArray(progress) : new JSONArray());
                if (refresh) detail.put("refresh", true);
                web.evaluateJavascript("window.dispatchEvent(new CustomEvent('mangaalpha:reader-return',{detail:"
                        + detail + "}));", null);
                if (refresh && request.einkMode) {
                    String currentUrl = web.getUrl();
                    String path = currentUrl == null ? null : Uri.parse(currentUrl).getPath();
                    if (path != null && ("/eink".equals(path) || path.startsWith("/eink/"))) {
                        web.reload();
                    }
                }
            }
        } catch (JSONException ignored) {}
        Uri destination = data.getData();
        if (destination != null && origin.contains(destination)) {
            Request target = parse(session, destination, request.einkMode);
            if (target != null && target.seriesId.equals(request.seriesId)) return destination;
        }
        return null;
    }

    public void clear() {
        active = null;
        activeSessionKey = null;
    }

    public static final String SPA_SCRIPT = """
        (function () {
          if (window.__mangaAlphaReaderBridge) return;
          window.__mangaAlphaReaderBridge = true;
          function open(target) {
            try {
              var url = new URL(target, location.href);
              var canonical = /^\\/reader\\/series\\/[^/]+\\/book\\/[^/]+\\/?$/.test(url.pathname);
              var bridge = window.MangaAlphaAndroid;
              var shortEink = bridge && bridge.isEinkMode() &&
                /^\\/reader\\/book\\/[^/]+\\/?$/.test(url.pathname);
              return url.origin === location.origin && (canonical || shortEink) &&
                window.prompt('mangaalpha:open-reader', url.href) === 'handled';
            } catch (_) { return false; }
          }
          document.addEventListener('click', function (event) {
            if (event.defaultPrevented || event.button !== 0 || event.ctrlKey ||
                event.metaKey || event.altKey || event.shiftKey) return;
            var target = event.target;
            var link = target instanceof Element ? target.closest('a[href]') : null;
            if (link && open(link.href)) {
              event.preventDefault();
              event.stopImmediatePropagation();
            }
          }, true);
          function intercept(method) {
            var original = history[method];
            history[method] = function () {
              if (arguments[2] != null && open(arguments[2])) return;
              return original.apply(this, arguments);
            };
          }
          intercept('pushState');
          intercept('replaceState');
        })();
        """;
}
