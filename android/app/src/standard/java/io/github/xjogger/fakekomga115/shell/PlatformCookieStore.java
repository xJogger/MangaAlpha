// INVARIANT(§6.4, §6.12)

package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.content.SharedPreferences;
import android.webkit.CookieManager;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Objects;
import java.util.Set;
import java.util.concurrent.locks.ReentrantReadWriteLock;

import okhttp3.Cookie;
import okhttp3.HttpUrl;

/**
 * Standard-edition dual-write cookie store bridging Chromium WebView's [CookieManager]
 * and the zero-WebView [SharedPreferences] RFC 6265 mirror (`eink_cookie_store`).
 *
 * Every [CookieManager] call is guarded against [UnsatisfiedLinkError] and [RuntimeException]
 * so standard-APK users running the built-in native e-ink bookshelf on GMS-less or broken-WebView
 * devices retain full session & `fk115_mobile_guard` persistence without crashing.
 */
public final class PlatformCookieStore {
    private static final String PREFS_NAME = "eink_cookie_store";
    private static final String KEY_COOKIES_JSON = "cookies_v1";
    private static final String[] AUTH_SESSION_COOKIES = {
            "fk115_session",
            "KOMGA-SESSION",
    };
    private static final String[] KNOWN_SESSION_COOKIES = {
            "fk115_session",
            "KOMGA-SESSION",
            ServerHttp.GUARD,
    };

    private static final class CookieKey {
        final String domain;
        final String path;
        final String name;

        CookieKey(String domain, String path, String name) {
            this.domain = domain;
            this.path = path;
            this.name = name;
        }

        @Override
        public boolean equals(Object o) {
            if (this == o) return true;
            if (!(o instanceof CookieKey)) return false;
            CookieKey that = (CookieKey) o;
            return domain.equals(that.domain) && path.equals(that.path) && name.equals(that.name);
        }

        @Override
        public int hashCode() {
            return Objects.hash(domain, path, name);
        }
    }

    private static final class StoredCookie {
        final Cookie cookie;
        final long expiresAt;
        final boolean persistent;

        StoredCookie(Cookie cookie, long expiresAt, boolean persistent) {
            this.cookie = cookie;
            this.expiresAt = expiresAt;
            this.persistent = persistent;
        }
    }

    private static final ReentrantReadWriteLock LOCK = new ReentrantReadWriteLock();
    private static final LinkedHashMap<CookieKey, StoredCookie> ENTRIES = new LinkedHashMap<>();
    private static volatile SharedPreferences prefs;

    // Test-only toggle allowing unit tests to exercise the WebView-unavailable fallback path.
    static volatile boolean simulateWebViewUnavailableForTest = false;

    private PlatformCookieStore() {}

    public static void init(Context context) {
        if (context == null) return;
        Context appCtx = context.getApplicationContext();
        if (appCtx == null) appCtx = context;
        SharedPreferences nextPrefs = appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
        List<StoredCookie> loadedSnapshot = null;
        LOCK.writeLock().lock();
        try {
            if (prefs == nextPrefs) return;
            prefs = nextPrefs;
            loadLocked(nextPrefs, System.currentTimeMillis());
            if (!ENTRIES.isEmpty()) {
                loadedSnapshot = new ArrayList<>(ENTRIES.values());
            }
        } finally {
            LOCK.writeLock().unlock();
        }
        if (loadedSnapshot != null) {
            rehydrateCookieManager(loadedSnapshot);
        }
    }

    static String buildOriginUrlForCookie(Cookie c) {
        if (c == null) return null;
        String path = c.path();
        if (path == null || path.isEmpty()) {
            path = "/";
        } else if (!path.startsWith("/")) {
            path = "/" + path;
        }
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

    private static void rehydrateCookieManager(List<StoredCookie> persisted) {
        CookieManager cm = safeCookieManager();
        if (cm == null) return;
        try {
            boolean wrote = false;
            for (StoredCookie stored : persisted) {
                Cookie c = stored.cookie;
                String originUrl = buildOriginUrlForCookie(c);
                if (originUrl == null) {
                    continue;
                }
                String existing = filterNonEmptyCookies(cm.getCookie(originUrl));
                if (existing != null && containsCookieName(existing, c.name())) {
                    continue;
                }
                StringBuilder header = new StringBuilder();
                header.append(c.name()).append('=').append(c.value()).append("; Path=").append(c.path());
                if (c.secure()) header.append("; Secure");
                if (c.httpOnly()) header.append("; HttpOnly");
                cm.setCookie(originUrl, header.toString());
                wrote = true;
            }
            if (wrote) cm.flush();
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
    }

    private static boolean containsCookieName(String header, String targetName) {
        for (String pair : header.split(";")) {
            int eq = pair.indexOf('=');
            if (eq > 0 && pair.substring(0, eq).trim().equals(targetName)) {
                return true;
            }
        }
        return false;
    }

    private static String filterNonEmptyCookies(String rawHeader) {
        if (rawHeader == null || rawHeader.isEmpty()) return null;
        StringBuilder sb = new StringBuilder();
        for (String pair : rawHeader.split(";")) {
            int eq = pair.indexOf('=');
            if (eq <= 0) continue;
            String name = pair.substring(0, eq).trim();
            String value = pair.substring(eq + 1).trim();
            if (name.isEmpty() || value.isEmpty()) continue;
            if (sb.length() > 0) sb.append("; ");
            sb.append(name).append('=').append(value);
        }
        return sb.length() == 0 ? null : sb.toString();
    }

    private static Map<String, String> parseCookieHeader(String header) {
        if (header == null || header.isEmpty()) return Collections.emptyMap();
        Map<String, String> parsed = new LinkedHashMap<>();
        for (String pair : header.split(";")) {
            int eq = pair.indexOf('=');
            if (eq <= 0) continue;
            String name = pair.substring(0, eq).trim();
            String value = pair.substring(eq + 1).trim();
            if (name.isEmpty() || value.isEmpty()) continue;
            if (!parsed.containsKey(name)) {
                parsed.put(name, value);
            }
        }
        return parsed;
    }

    /**
     * Reconciles the SharedPreferences mirror (`ENTRIES`) against Chromium [CookieManager]
     * for an active WebView origin so WebView-native POST logout deletions are removed from
     * the mirror (allowing cache-owner eviction) and WebView-native POST login sessions are
     * persisted back into the mirror.
     *
     * No-ops when [CookieManager] is unavailable or throws, preserving the mirror on
     * WebView-less devices. Always preserves `fk115_mobile_guard`, which is managed explicitly
     * by local/remote lifecycle code.
     */
    public static void reconcileWithCookieManager(String originUrl) {
        if (originUrl == null || originUrl.isEmpty()) return;
        HttpUrl httpUrl = HttpUrl.parse(originUrl);
        if (httpUrl == null) return;
        CookieManager cm = safeCookieManager();
        if (cm == null) return;

        String rawCmHeader;
        try {
            rawCmHeader = cm.getCookie(originUrl);
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {
            return;
        }
        String cmHeader = filterNonEmptyCookies(rawCmHeader);
        Map<String, String> cmMap = parseCookieHeader(cmHeader);
        long now = System.currentTimeMillis();

        LOCK.writeLock().lock();
        try {
            boolean changed = false;

            Iterator<Map.Entry<CookieKey, StoredCookie>> it = ENTRIES.entrySet().iterator();
            while (it.hasNext()) {
                StoredCookie stored = it.next().getValue();
                if (stored.expiresAt <= now) {
                    it.remove();
                    changed = true;
                    continue;
                }
                Cookie cookie = stored.cookie;
                if (ServerHttp.GUARD.equals(cookie.name())) {
                    continue;
                }
                if (cookie.matches(httpUrl) && !cmMap.containsKey(cookie.name())) {
                    it.remove();
                    changed = true;
                }
            }

            for (String sessionName : AUTH_SESSION_COOKIES) {
                String cmValue = cmMap.get(sessionName);
                if (cmValue == null || cmValue.isEmpty()) continue;

                boolean alreadySynced = false;
                List<CookieKey> staleKeys = null;
                for (Map.Entry<CookieKey, StoredCookie> entry : ENTRIES.entrySet()) {
                    Cookie existing = entry.getValue().cookie;
                    if (!sessionName.equals(existing.name()) || !existing.matches(httpUrl)) {
                        continue;
                    }
                    if (cmValue.equals(existing.value()) && !alreadySynced) {
                        alreadySynced = true;
                    } else {
                        if (staleKeys == null) staleKeys = new ArrayList<>();
                        staleKeys.add(entry.getKey());
                    }
                }
                if (staleKeys != null) {
                    for (CookieKey staleKey : staleKeys) {
                        ENTRIES.remove(staleKey);
                        changed = true;
                    }
                }
                if (!alreadySynced) {
                    StringBuilder setCookie = new StringBuilder()
                            .append(sessionName).append('=').append(cmValue)
                            .append("; Path=/; HttpOnly");
                    if (httpUrl.isHttps()) {
                        setCookie.append("; Secure");
                    }
                    Cookie parsed = Cookie.parse(httpUrl, setCookie.toString());
                    if (parsed != null) {
                        CookieKey key = new CookieKey(
                                parsed.domain().toLowerCase(Locale.ROOT),
                                parsed.path(),
                                parsed.name());
                        ENTRIES.put(key, new StoredCookie(parsed, parsed.expiresAt(), parsed.persistent()));
                        changed = true;
                    }
                }
            }

            if (changed) {
                persistLocked();
            }
        } finally {
            LOCK.writeLock().unlock();
        }
    }

    public static String getCookieHeader(String url) {
        if (url == null || url.isEmpty()) return null;
        String cmHeader = null;
        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
                cmHeader = filterNonEmptyCookies(cm.getCookie(url));
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }

        HttpUrl httpUrl = HttpUrl.parse(url);
        List<Cookie> mirrorMatched = (httpUrl != null) ? readMirrorMatched(httpUrl) : Collections.emptyList();
        String mirrorHeader = formatMirrorCookies(mirrorMatched);
        if (cmHeader == null || cmHeader.trim().isEmpty()) {
            return mirrorHeader;
        }
        if (mirrorHeader == null || mirrorHeader.trim().isEmpty()) {
            return cmHeader;
        }
        return mergeCookieHeaders(cmHeader, mirrorMatched);
    }

    private static String formatMirrorCookies(List<Cookie> mirrorMatched) {
        if (mirrorMatched == null || mirrorMatched.isEmpty()) return null;
        StringBuilder sb = new StringBuilder();
        for (Cookie c : mirrorMatched) {
            if (c.name().isEmpty() || c.value().isEmpty()) continue;
            if (sb.length() > 0) sb.append("; ");
            sb.append(c.name()).append('=').append(c.value());
        }
        return sb.length() == 0 ? null : sb.toString();
    }

    private static String mergeCookieHeaders(String cmHeader, List<Cookie> mirrorMatched) {
        Set<String> presentNames = new LinkedHashSet<>();
        StringBuilder sb = new StringBuilder();
        for (String pair : cmHeader.split(";")) {
            int eq = pair.indexOf('=');
            if (eq <= 0) continue;
            String name = pair.substring(0, eq).trim();
            String value = pair.substring(eq + 1).trim();
            if (name.isEmpty() || value.isEmpty()) continue;
            if (sb.length() > 0) sb.append("; ");
            sb.append(name).append('=').append(value);
            presentNames.add(name);
        }
        for (Cookie c : mirrorMatched) {
            String name = c.name();
            String value = c.value();
            if (name.isEmpty() || value.isEmpty() || presentNames.contains(name)) continue;
            if (sb.length() > 0) sb.append("; ");
            sb.append(name).append('=').append(value);
            presentNames.add(name);
        }
        return sb.length() == 0 ? null : sb.toString();
    }

    public static void setCookie(String url, String setCookieHeader) {
        if (url == null || url.isEmpty() || setCookieHeader == null || setCookieHeader.isEmpty()) return;
        HttpUrl httpUrl = HttpUrl.parse(url);
        Cookie parsed = (httpUrl != null) ? Cookie.parse(httpUrl, setCookieHeader) : null;
        long now = System.currentTimeMillis();

        if (parsed != null) {
            CookieKey key = new CookieKey(
                    parsed.domain().toLowerCase(Locale.ROOT),
                    parsed.path(),
                    parsed.name());
            LOCK.writeLock().lock();
            try {
                if (parsed.expiresAt() <= now) {
                    if (ENTRIES.remove(key) != null) {
                        persistLocked();
                    }
                } else {
                    ENTRIES.put(key, new StoredCookie(parsed, parsed.expiresAt(), parsed.persistent()));
                    persistLocked();
                }
            } finally {
                LOCK.writeLock().unlock();
            }
        }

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
        HttpUrl httpUrl = HttpUrl.parse(origin.url);
        Set<String> names = new LinkedHashSet<>();
        Collections.addAll(names, KNOWN_SESSION_COOKIES);

        if (httpUrl != null) {
            String host = httpUrl.host().toLowerCase(Locale.ROOT);
            LOCK.writeLock().lock();
            try {
                boolean changed = false;
                Iterator<Map.Entry<CookieKey, StoredCookie>> it = ENTRIES.entrySet().iterator();
                while (it.hasNext()) {
                    Cookie stored = it.next().getValue().cookie;
                    if (domainMatchesHost(host, stored.domain(), stored.hostOnly())) {
                        names.add(stored.name());
                        it.remove();
                        changed = true;
                    }
                }
                if (changed) persistLocked();
            } finally {
                LOCK.writeLock().unlock();
            }
        }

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
        LOCK.writeLock().lock();
        try {
            ENTRIES.clear();
            SharedPreferences storage = prefs;
            if (storage != null) {
                storage.edit().remove(KEY_COOKIES_JSON).apply();
            }
        } finally {
            LOCK.writeLock().unlock();
        }

        CookieManager cm = safeCookieManager();
        if (cm != null) {
            try {
                cm.removeAllCookies(null);
                cm.flush();
            } catch (UnsatisfiedLinkError | RuntimeException ignored) {}
        }
    }

    public static void resetMemoryForTest() {
        simulateWebViewUnavailableForTest = false;
        LOCK.writeLock().lock();
        try {
            ENTRIES.clear();
            prefs = null;
        } finally {
            LOCK.writeLock().unlock();
        }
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

    private static List<Cookie> readMirrorMatched(HttpUrl httpUrl) {
        long now = System.currentTimeMillis();
        boolean needsPrune = false;
        List<Cookie> matched = new ArrayList<>();

        LOCK.readLock().lock();
        try {
            for (StoredCookie stored : ENTRIES.values()) {
                if (stored.expiresAt <= now) {
                    needsPrune = true;
                    continue;
                }
                if (stored.cookie.matches(httpUrl)) {
                    matched.add(stored.cookie);
                }
            }
        } finally {
            LOCK.readLock().unlock();
        }

        if (needsPrune) {
            LOCK.writeLock().lock();
            try {
                boolean removed = false;
                Iterator<Map.Entry<CookieKey, StoredCookie>> it = ENTRIES.entrySet().iterator();
                while (it.hasNext()) {
                    if (it.next().getValue().expiresAt <= now) {
                        it.remove();
                        removed = true;
                    }
                }
                if (removed) persistLocked();
            } finally {
                LOCK.writeLock().unlock();
            }
        }

        matched.sort(Comparator
                .comparingInt((Cookie c) -> -c.path().length())
                .thenComparing(Cookie::name));
        return matched;
    }

    private static boolean domainMatchesHost(String host, String domain, boolean hostOnly) {
        String normDomain = domain.toLowerCase(Locale.ROOT);
        if (host.equals(normDomain)) return true;
        if (hostOnly) return false;
        return host.endsWith("." + normDomain);
    }

    private static void loadLocked(SharedPreferences storage, long now) {
        ENTRIES.clear();
        String raw = storage.getString(KEY_COOKIES_JSON, null);
        if (raw == null || raw.isEmpty()) return;
        JSONArray array;
        try {
            array = new JSONArray(raw);
        } catch (Exception ignored) {
            return;
        }
        boolean droppedExpired = false;
        for (int i = 0; i < array.length(); i++) {
            JSONObject obj = array.optJSONObject(i);
            if (obj == null) continue;
            String name = obj.optString("name", "");
            String value = obj.optString("value", "");
            String domain = obj.optString("domain", "").toLowerCase(Locale.ROOT);
            String path = obj.optString("path", "/");
            if (path.isEmpty()) path = "/";
            long expiresAt = obj.optLong("expiresAt", 0L);
            boolean secure = obj.optBoolean("secure", false);
            boolean httpOnly = obj.optBoolean("httpOnly", false);
            boolean hostOnly = obj.optBoolean("hostOnly", true);
            boolean persistent = obj.optBoolean("persistent", false);
            if (name.isEmpty() || domain.isEmpty()) continue;
            if (expiresAt <= now) {
                droppedExpired = true;
                continue;
            }
            try {
                Cookie.Builder builder = new Cookie.Builder()
                        .name(name)
                        .value(value)
                        .path(path)
                        .expiresAt(expiresAt);
                if (hostOnly) builder.hostOnlyDomain(domain);
                else builder.domain(domain);
                if (secure) builder.secure();
                if (httpOnly) builder.httpOnly();
                Cookie built = builder.build();
                CookieKey key = new CookieKey(
                        built.domain().toLowerCase(Locale.ROOT),
                        built.path(),
                        built.name());
                ENTRIES.put(key, new StoredCookie(built, expiresAt, persistent));
            } catch (RuntimeException ignored) {}
        }
        if (droppedExpired) {
            persistLocked();
        }
    }

    private static void persistLocked() {
        SharedPreferences storage = prefs;
        if (storage == null) return;
        JSONArray array = new JSONArray();
        for (StoredCookie stored : ENTRIES.values()) {
            Cookie c = stored.cookie;
            try {
                array.put(new JSONObject()
                        .put("name", c.name())
                        .put("value", c.value())
                        .put("domain", c.domain())
                        .put("path", c.path())
                        .put("expiresAt", stored.expiresAt)
                        .put("secure", c.secure())
                        .put("httpOnly", c.httpOnly())
                        .put("hostOnly", c.hostOnly())
                        .put("persistent", stored.persistent));
            } catch (Exception ignored) {}
        }
        storage.edit().putString(KEY_COOKIES_JSON, array.toString()).apply();
    }
}
