// INVARIANT(§6.4, §6.12)

package io.github.xjogger.fakekomga115.shell;

import android.content.Context;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;

import okhttp3.OkHttpClient;

public final class ServerHttp {
    public static final String DEVICE_ID_HEADER = "X-FK115-Device-Id";
    public static final String GUARD = "fk115_mobile_guard";
    public static final String LOOPBACK = "http://127.0.0.1";

    private static volatile OkHttpClient sharedClient;
    private static volatile OkHttpClient sharedPublicHttpsClient;

    private ServerHttp() {}

    /** Initializes flavor cookie store and TOFU certificate pin persistence. */
    public static void init(Context context) {
        if (context == null) return;
        Context appCtx = context.getApplicationContext();
        Context target = appCtx != null ? appCtx : context;
        PlatformCookieStore.init(target);
        TofuCertStore.init(target);
    }

    /**
     * Shared process-wide OkHttpClient for user-configured MangaAlpha servers.
     * Supports system CAs, bundled ISRG Root X1/X2, and per-origin TOFU leaf pinning.
     */
    public static OkHttpClient client() {
        OkHttpClient existing = sharedClient;
        if (existing != null) return existing;
        synchronized (ServerHttp.class) {
            if (sharedClient == null) {
                OkHttpClient.Builder builder = new OkHttpClient.Builder()
                        .followRedirects(false)
                        .followSslRedirects(false)
                        .connectTimeout(10, TimeUnit.SECONDS)
                        .readTimeout(20, TimeUnit.SECONDS);
                CompositeX509TrustManager.configureBuilder(builder, true);
                sharedClient = builder.build();
            }
            return sharedClient;
        }
    }

    /**
     * Isolated HTTPS client for public endpoints (such as GitHub Releases updates).
     * Uses system CAs + bundled ISRG Root X1/X2 with standard hostname verification and
     * strictly disables TOFU certificate pinning.
     */
    public static OkHttpClient publicHttpsClient() {
        OkHttpClient existing = sharedPublicHttpsClient;
        if (existing != null) return existing;
        synchronized (ServerHttp.class) {
            if (sharedPublicHttpsClient == null) {
                OkHttpClient.Builder builder = new OkHttpClient.Builder()
                        .followRedirects(false)
                        .followSslRedirects(false)
                        .connectTimeout(10, TimeUnit.SECONDS)
                        .readTimeout(20, TimeUnit.SECONDS);
                CompositeX509TrustManager.configureBuilder(builder, false);
                sharedPublicHttpsClient = builder.build();
            }
            return sharedPublicHttpsClient;
        }
    }

    /**
     * Returns the Cookie header for [requestUrl] scoped by [endpoint].
     * `fk115_mobile_guard` is retained only when [endpoint.isLocalEmbedded] is true and
     * [requestUrl] stays strictly within [endpoint.origin].
     */
    public static String cookies(EndpointSession endpoint, String requestUrl) {
        if (endpoint == null || requestUrl == null || requestUrl.isEmpty()) return "";
        String header = PlatformCookieStore.getCookieHeader(requestUrl);
        if (header == null) return "";
        if (endpoint.isLocalEmbedded && endpoint.origin.contains(requestUrl)) {
            return header;
        }
        StringBuilder filtered = new StringBuilder();
        for (String item : header.split(";")) {
            String cookie = item.trim();
            if (cookie.isEmpty() || cookie.startsWith(GUARD + "=")) continue;
            if (filtered.length() != 0) filtered.append("; ");
            filtered.append(cookie);
        }
        return filtered.toString();
    }

    /**
     * Stores `Set-Cookie` headers for [requestUrl] scoped by [endpoint].
     * `fk115_mobile_guard` is accepted only when [endpoint.isLocalEmbedded] is true and
     * [requestUrl] stays strictly within [endpoint.origin].
     */
    public static void acceptCookies(
            EndpointSession endpoint, String requestUrl, Map<String, List<String>> headers) {
        if (endpoint == null || requestUrl == null || requestUrl.isEmpty() || headers == null) return;
        boolean allowGuard = endpoint.isLocalEmbedded && endpoint.origin.contains(requestUrl);
        for (Map.Entry<String, List<String>> header : headers.entrySet()) {
            if (!"Set-Cookie".equalsIgnoreCase(header.getKey())) continue;
            List<String> values = header.getValue();
            if (values == null) continue;
            for (int i = 0; i < values.size(); i++) {
                String value = values.get(i);
                if (value == null) continue;
                if (allowGuard || !value.trim().startsWith(GUARD + "=")) {
                    PlatformCookieStore.setCookie(requestUrl, value);
                }
            }
        }
    }

    public static String readText(InputStream source, int maxBytes) throws IOException {
        try (InputStream in = source; ByteArrayOutputStream out = new ByteArrayOutputStream()) {
            byte[] buffer = new byte[8192];
            int read;
            while ((read = in.read(buffer)) != -1) {
                if (out.size() + read > maxBytes) throw new IOException("服务器响应过大");
                out.write(buffer, 0, read);
            }
            return new String(out.toByteArray(), StandardCharsets.UTF_8);
        }
    }
}
