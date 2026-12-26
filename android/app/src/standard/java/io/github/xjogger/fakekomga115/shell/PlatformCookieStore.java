// INVARIANT(§6.4, §6.12)

package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.webkit.CookieManager;

import java.util.Arrays;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;

import okhttp3.Cookie;
import okhttp3.HttpUrl;

/**
 * Standard-edition dual-write cookie store bridging Chromium WebView's [CookieManager]
 * and the shared zero-WebView [SharedPrefsCookieVault] (`eink_cookie_store`).
 *
 * Every [CookieManager] call is guarded against [UnsatisfiedLinkError] and [RuntimeException]
 * so standard-APK users running the built-in native e-ink bookshelf on GMS-less or broken-WebView
 * devices retain full session & `fk115_mobile_guard` persistence without crashing.
 */
public final class PlatformCookieStore {
    private static final Set<String> AUTH_SESSION_COOKIES = Collections.unmodifiableSet(
            new LinkedHashSet<>(Arrays.asList("fk115_session", "KOMGA-SESSION")));
    private static final Set<String> PRESERVED_RECONCILE_COOKIES =
            Collections.singleton(ServerHttp.GUARD);
    private static final String[] KNOWN_SESSION_COOKIES = {
            "fk115_session", "KOMGA-SESSION", ServerHttp.GUARD,
    };

    // Test-only toggle allowing unit tests to exercise the WebView-unavailable fallback path.
    static volatile boolean simulateWebViewUnavailableForTest = false;

    private PlatformCookieStore() {}

    public static void init(Context context) {
        List<Cookie> loaded = SharedPrefsCookieVault.init(context);
        if (!loaded.isEmpty()) rehydrateCookieManager(loaded);
    }

    static String buildOriginUrlForCookie(Cookie c) {
        if (c == null) return null;
        String path = c.path();
        if (path == null || path.isEmpty()) path = "/";
        else if (!path.startsWith("/")) path = "/" + path;
        try {
            return new HttpUrl.Builder()
                    .scheme(c.secure() ? "https" : "http")
                    .host(c.domain())
                    .encodedPath(path)
                    .build()
                    .toString();
        } catch (IllegalArgumentException ignored) {
            return null;
        }
    }

    private static void rehydrateCookieManager(List<Cookie> persisted) {
        CookieManager cm = safeCookieManager();
        if (cm == null) return;
        try {
            boolean wrote = false;
            for (Cookie c : persisted) {
                String originUrl = buildOriginUrlForCookie(c);
                if (originUrl == null) continue;
                Map<String, String> existing = parseCookieHeader(cm.getCookie(originUrl));
                if (existing.containsKey(c.name())) continue;
                StringBuilder header = new StringBuilder()
                        .append(c.name()).append('=').append(c.value())
                        .append("; Path=").append(c.path());
                if (c.secure()) header.append("; Secure");
                if (c.httpOnly()) header.append("; HttpOnly");
                cm.setCookie(originUrl, header.toString());
                wrote = true;
            }
            if (wrote) cm.flush();
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
    }

    /**
     * Reconciles [SharedPrefsCookieVault] against Chromium [CookieManager] for an active WebView
     * origin so WebView-native POST logout deletions are removed from the mirror and login
     * sessions are persisted back. No-ops when [CookieManager] is unavailable, and always
     * preserves `fk115_mobile_guard`.
     */
    public static void reconcileWithCookieManager(String originUrl) {
        if (originUrl == null || originUrl.isEmpty()) return;
        HttpUrl httpUrl = HttpUrl.parse(originUrl);
        CookieManager cm = safeCookieManager();
        if (httpUrl == null || cm == null) return;
        String rawCmHeader;
        try {
            rawCmHeader = cm.getCookie(originUrl);
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {
            return;
        }
        SharedPrefsCookieVault.reconcileOriginAuthCookies(
                httpUrl, parseCookieHeader(rawCmHeader), AUTH_SESSION_COOKIES, PRESERVED_RECONCILE_COOKIES);
    }

    public static String getCookieHeader(String url) {
        if (url == null || url.isEmpty()) return null;
        Map<String, String> merged = new LinkedHashMap<>();
        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
                merged.putAll(parseCookieHeader(cm.getCookie(url)));
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }
        HttpUrl httpUrl = HttpUrl.parse(url);
        if (httpUrl != null) {
            for (Cookie c : SharedPrefsCookieVault.getMatchedCookies(httpUrl)) {
                if (!c.name().isEmpty() && !c.value().isEmpty() && !merged.containsKey(c.name())) {
                    merged.put(c.name(), c.value());
                }
            }
        }
        if (merged.isEmpty()) return null;
        StringBuilder sb = new StringBuilder();
        for (Map.Entry<String, String> entry : merged.entrySet()) {
            if (sb.length() > 0) sb.append("; ");
            sb.append(entry.getKey()).append('=').append(entry.getValue());
        }
        return sb.toString();
    }

    public static void setCookie(String url, String setCookieHeader) {
        if (url == null || url.isEmpty() || setCookieHeader == null || setCookieHeader.isEmpty()) return;
        SharedPrefsCookieVault.setCookie(url, setCookieHeader);
        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
                cm.setCookie(url, setCookieHeader);
                cm.flush();
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }
    }

    public static void clearOrigin(ServerOrigin origin) {
        if (origin == null) return;
        Set<String> names = new LinkedHashSet<>();
        Collections.addAll(names, KNOWN_SESSION_COOKIES);
        names.addAll(SharedPrefsCookieVault.clearOrigin(origin));

        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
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
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }
    }

    public static void clearAll() {
        SharedPrefsCookieVault.clearAll();
        clearCookieManager();
    }

    public static void resetMemoryForTest() {
        simulateWebViewUnavailableForTest = false;
        SharedPrefsCookieVault.resetMemoryForTest();
        clearCookieManager();
    }

    private static void clearCookieManager() {
        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
                cm.removeAllCookies(null);
                cm.flush();
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }
    }

    private static CookieManager safeCookieManager() {
        if (simulateWebViewUnavailableForTest) return null;
        try {
            return CookieManager.getInstance();
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {
            return null;
        }
    }

    private static Map<String, String> parseCookieHeader(String rawHeader) {
        if (rawHeader == null || rawHeader.isEmpty()) return Collections.emptyMap();
        Map<String, String> parsed = new LinkedHashMap<>();
        for (String pair : rawHeader.split(";")) {
            int eq = pair.indexOf('=');
            if (eq <= 0) continue;
            String name = pair.substring(0, eq).trim();
            String value = pair.substring(eq + 1).trim();
            if (name.isEmpty() || value.isEmpty()) continue;
            if (!parsed.containsKey(name)) parsed.put(name, value);
        }
        return parsed;
    }
}
