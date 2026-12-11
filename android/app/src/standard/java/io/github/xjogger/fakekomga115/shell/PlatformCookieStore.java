package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.webkit.CookieManager;

import java.util.LinkedHashSet;
import java.util.Set;

/**
 * Standard-edition cookie store delegating directly to Chromium WebView's CookieManager.
 */
public final class PlatformCookieStore {
    private static final String[] KNOWN_SESSION_COOKIES = {
            "fk115_session",
            "KOMGA-SESSION",
            ServerHttp.GUARD,
    };

    private PlatformCookieStore() {}

    public static void init(Context context) {
        // No-op: Chromium WebView manages persistence for CookieManager.
    }

    public static String getCookieHeader(String url) {
        if (url == null || url.isEmpty()) return null;
        return CookieManager.getInstance().getCookie(url);
    }

    public static void setCookie(String url, String setCookieHeader) {
        if (url == null || url.isEmpty() || setCookieHeader == null || setCookieHeader.isEmpty()) return;
        CookieManager.getInstance().setCookie(url, setCookieHeader);
    }

    public static void clearOrigin(ServerOrigin origin) {
        if (origin == null) return;
        CookieManager cm = CookieManager.getInstance();
        Set<String> names = new LinkedHashSet<>();
        for (String known : KNOWN_SESSION_COOKIES) {
            names.add(known);
        }
        String existing = cm.getCookie(origin.url);
        if (existing != null && !existing.isEmpty()) {
            for (String pair : existing.split(";")) {
                int eq = pair.indexOf('=');
                if (eq > 0) {
                    String name = pair.substring(0, eq).trim();
                    if (!name.isEmpty()) names.add(name);
                }
            }
        }
        for (String name : names) {
            cm.setCookie(origin.url, name + "=; Path=/; Max-Age=0");
        }
        cm.flush();
    }

    public static void clearAll() {
        CookieManager cm = CookieManager.getInstance();
        cm.removeAllCookies(null);
        cm.flush();
    }
}
