// INVARIANT(§6.4)

package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.Uri;
import android.util.Base64;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FilterInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.SequenceInputStream;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.function.LongSupplier;

import okhttp3.Cache;
import okhttp3.CacheControl;
import okhttp3.Call;
import okhttp3.Dispatcher;
import okhttp3.Headers;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

/** WebView only reports the initial subresource URL, so follow safe-method redirects here. */
public final class OriginWebRequests {
    public interface Navigation {
        void redirect(Uri from, Uri to);
        void failed(Uri url, String code);
    }

    interface CacheOwnerStore {
        String get();
        void set(String owner);
    }

    private static final String CACHE_DIR_NAME = "origin-web-http-cache";
    private static final long CACHE_MAX_BYTES = 48L * 1024L * 1024L;
    private static final int REVALIDATION_MAX_ENTRY_BYTES = 2 * 1024 * 1024;
    private static final int REVALIDATION_MAX_TOTAL_BYTES = 8 * 1024 * 1024;
    private static final String OWNER_PREFS_NAME = "origin_http_cache_state";
    private static final String OWNER_PREFS_KEY = "owner";
    static final long DEFAULT_OWNER_SYNC_INTERVAL_NANOS = TimeUnit.SECONDS.toNanos(5);
    private static final CacheControl BYPASS_CACHE = new CacheControl.Builder().noCache().noStore().build();

    private static final Object CACHE_LOCK = new Object();
    private static final AtomicLong sharedOwnerVersion = new AtomicLong();
    private static File sharedCacheDir;
    private static Cache sharedCache;
    private static OkHttpClient sharedClient;

    private static final class RevalidatedEntry {
        final String etag;
        final String lastModified;
        final String mime;
        final String encoding;
        final Map<String, String> headers;
        final byte[] body;

        RevalidatedEntry(String etag, String lastModified, String mime, String encoding,
                Map<String, String> headers, byte[] body) {
            this.etag = etag;
            this.lastModified = lastModified;
            this.mime = mime;
            this.encoding = encoding;
            this.headers = headers;
            this.body = body;
        }
    }

    /**
     * Bounded per-instance in-memory ETag/Last-Modified revalidation store for requests that
     * bypass the shared OkHttp disk cache (e.g. local mode or unversioned covers). Android's
     * WebResourceResponse rejects status codes in [300, 399], so this store lets the server
     * respond with 304 Not Modified (zero body transfer) while returning a valid 200 response
     * to WebView. Every entry is keyed by (url, cookies) and cleared on owner switch or close.
     */
    private static final class RevalidationCache {
        private final LinkedHashMap<String, RevalidatedEntry> entries = new LinkedHashMap<>(32, 0.75f, true);
        private int totalBytes;

        synchronized RevalidatedEntry get(String key) {
            return entries.get(key);
        }

        synchronized void put(String key, RevalidatedEntry entry) {
            if (entry.body.length > REVALIDATION_MAX_ENTRY_BYTES) return;
            RevalidatedEntry previous = entries.put(key, entry);
            if (previous != null) totalBytes -= previous.body.length;
            totalBytes += entry.body.length;
            Iterator<Map.Entry<String, RevalidatedEntry>> it = entries.entrySet().iterator();
            while (totalBytes > REVALIDATION_MAX_TOTAL_BYTES && it.hasNext()) {
                RevalidatedEntry evicted = it.next().getValue();
                totalBytes -= evicted.body.length;
                it.remove();
            }
        }

        synchronized void remove(String key) {
            RevalidatedEntry removed = entries.remove(key);
            if (removed != null) totalBytes -= removed.body.length;
        }

        synchronized void clear() {
            entries.clear();
            totalBytes = 0;
        }
    }

    private final ServerOrigin origin;
    private final boolean local;
    private final EndpointSession endpoint;
    private final String userAgent;
    private final String deviceId;
    private final Navigation navigation;
    private final OkHttpClient client;
    private final OkHttpClient subresourceClient;
    private final Cache cache;
    private final CacheOwnerStore ownerStore;
    private final Object ownerLock;
    private final boolean usesSharedOwner;
    private final LongSupplier clockNanos;
    private final long ownerSyncIntervalNanos;
    private final RevalidationCache revalidationCache = new RevalidationCache();
    private volatile String cachedOwner;
    private volatile String cachedSessionIdentity;
    private volatile long lastOwnerSyncNanos;
    private volatile long observedSharedOwnerVersion = -1L;
    private volatile boolean closed;

    public OriginWebRequests(Context context, ServerOrigin origin, boolean local,
            String userAgent, String deviceId, Navigation navigation) {
        this.origin = origin;
        this.local = local;
        this.endpoint = origin == null ? null : new EndpointSession(origin, local);
        this.userAgent = userAgent;
        this.deviceId = deviceId;
        this.navigation = navigation;
        Context appContext = appContext(context);
        synchronized (CACHE_LOCK) {
            this.client = ensureSharedClientLocked(appContext);
            this.cache = sharedCache;
        }
        this.subresourceClient = this.client.newBuilder().readTimeout(90, TimeUnit.SECONDS).build();
        this.ownerStore = sharedOwnerStore(appContext);
        this.ownerLock = CACHE_LOCK;
        this.usesSharedOwner = true;
        this.clockNanos = System::nanoTime;
        this.ownerSyncIntervalNanos = DEFAULT_OWNER_SYNC_INTERVAL_NANOS;
    }

    OriginWebRequests(ServerOrigin origin, boolean local, String userAgent, String deviceId,
            Navigation navigation, OkHttpClient client, Cache cache, CacheOwnerStore ownerStore) {
        this(origin, local, userAgent, deviceId, navigation, client, cache, ownerStore,
                System::nanoTime, DEFAULT_OWNER_SYNC_INTERVAL_NANOS);
    }

    OriginWebRequests(ServerOrigin origin, boolean local, String userAgent, String deviceId,
            Navigation navigation, OkHttpClient client, Cache cache, CacheOwnerStore ownerStore,
            LongSupplier clockNanos, long ownerSyncIntervalNanos) {
        this.origin = origin;
        this.local = local;
        this.endpoint = origin == null ? null : new EndpointSession(origin, local);
        this.userAgent = userAgent;
        this.deviceId = deviceId;
        this.navigation = navigation;
        this.client = client;
        this.subresourceClient = client.newBuilder().readTimeout(90, TimeUnit.SECONDS).build();
        this.cache = cache != null ? cache : client.cache();
        this.ownerStore = ownerStore != null ? ownerStore : new MemoryOwnerStore();
        this.ownerLock = new Object();
        this.usesSharedOwner = false;
        this.clockNanos = clockNanos != null ? clockNanos : System::nanoTime;
        this.ownerSyncIntervalNanos = Math.max(0L, ownerSyncIntervalNanos);
    }

    OriginWebRequests(ServerOrigin origin, boolean local, String userAgent, String deviceId,
            Navigation navigation, OkHttpClient client, Cache cache, SharedPreferences ownerPrefs) {
        this(origin, local, userAgent, deviceId, navigation, client, cache,
                ownerPrefs != null ? new SharedPrefsOwnerStore(ownerPrefs) : new MemoryOwnerStore());
    }

    public void close() {
        closed = true;
        revalidationCache.clear();
        Dispatcher dispatcher = client.dispatcher();
        cancelTaggedCalls(dispatcher.queuedCalls());
        cancelTaggedCalls(dispatcher.runningCalls());
    }

    private void cancelTaggedCalls(List<Call> calls) {
        for (Call call : calls) {
            if (call.request().tag(OriginWebRequests.class) == this) {
                call.cancel();
            }
        }
    }

    /**
     * Synchronize persisted cache owner and evict cached remote data on logout/account/server changes.
     */
    public static void syncRemoteCacheOwner(Context context, ServerOrigin origin, boolean local) {
        if (context == null) return;
        Context appContext = appContext(context);
        CacheOwnerStore store = sharedOwnerStore(appContext);
        String nextOwner;
        try {
            nextOwner = computeOwner(origin, local);
        } catch (UnsatisfiedLinkError | RuntimeException ignored) {
            return;
        }
        synchronized (CACHE_LOCK) {
            String prevOwner = store.get();
            if (prevOwner.equals(nextOwner)) return;
            if (!prevOwner.isEmpty()) {
                if (sharedCache == null) {
                    ensureSharedClientLocked(appContext);
                }
                if (sharedCache != null) {
                    try {
                        sharedCache.evictAll();
                    } catch (IOException ignored) {}
                }
            }
            store.set(nextOwner);
            sharedOwnerVersion.incrementAndGet();
        }
    }

    void syncCacheOwner() {
        syncCacheOwner(null, clockNanos.getAsLong());
    }

    private boolean syncCacheOwner(String preReadSessionIdentity, long nowNanos) {
        if (local) return false;
        String identity = preReadSessionIdentity != null
                ? preReadSessionIdentity
                : extractSessionIdentity(endpoint == null ? "" : ServerHttp.cookies(endpoint, origin.url + "/"));
        String nextOwner = computeOwnerFromIdentity(origin, false, identity);
        synchronized (ownerLock) {
            String prevOwner = ownerStore.get();
            boolean changed = !prevOwner.equals(nextOwner);
            boolean localOwnerChanged = cachedOwner != null && !cachedOwner.equals(nextOwner);
            boolean sharedVersionChanged = usesSharedOwner
                    && observedSharedOwnerVersion != -1L
                    && observedSharedOwnerVersion != sharedOwnerVersion.get();
            boolean evicted = false;
            if (changed) {
                if (!prevOwner.isEmpty()) {
                    revalidationCache.clear();
                    if (cache != null) {
                        try {
                            cache.evictAll();
                            evicted = true;
                        } catch (IOException ignored) {}
                    }
                }
                ownerStore.set(nextOwner);
                if (usesSharedOwner) {
                    sharedOwnerVersion.incrementAndGet();
                }
            }
            if (localOwnerChanged || sharedVersionChanged) {
                revalidationCache.clear();
            }
            cachedSessionIdentity = identity;
            cachedOwner = nextOwner;
            lastOwnerSyncNanos = nowNanos;
            if (usesSharedOwner) {
                observedSharedOwnerVersion = sharedOwnerVersion.get();
            }
            return evicted || (changed && !prevOwner.isEmpty()) || localOwnerChanged || sharedVersionChanged;
        }
    }

    String currentCacheOwner() {
        return cachedOwner;
    }

    public WebResourceResponse intercept(WebResourceRequest request) {
        Uri uri = request.getUrl();
        if (closed) return empty(403, "Forbidden");
        if (uri == null) return empty(403, "Forbidden");
        if (!ServerOrigin.isHttp(uri)) {
            String scheme = uri.getScheme();
            return "data".equals(scheme) || "blob".equals(scheme) ? null : empty(403, "Forbidden");
        }
        if (!origin.contains(uri)) return empty(403, "Forbidden");

        String method = request.getMethod();
        // WebView owns request bodies. The document policy restricts subsequent fetch/form destinations.
        if (!"GET".equals(method) && !"HEAD".equals(method)) return null;

        Map<String, String> requestHeaders = request.getRequestHeaders();
        boolean hasRange = false;
        if (requestHeaders != null) {
            for (Map.Entry<String, String> header : requestHeaders.entrySet()) {
                String key = header.getKey();
                String value = header.getValue();
                if (key == null || value == null) continue;
                if ("range".equalsIgnoreCase(key)) {
                    hasRange = true;
                    break;
                }
            }
        }

        String address = uri.toString();
        boolean mainFrame = request.isForMainFrame();
        OkHttpClient callClient = mainFrame ? client : subresourceClient;
        for (int hop = 0; hop <= 5 && !closed; hop++) {
            Response response = null;
            try {
                String cookies = ServerHttp.cookies(endpoint, address);
                boolean ownerSwitched = false;
                if (!local) {
                    long nowNanos = clockNanos.getAsLong();
                    String sessionIdentity = extractSessionIdentity(cookies);
                    String currentOwner = cachedOwner;
                    boolean needsSync = mainFrame
                            || currentOwner == null
                            || !sessionIdentity.equals(cachedSessionIdentity)
                            || (usesSharedOwner && observedSharedOwnerVersion != sharedOwnerVersion.get())
                            || (nowNanos - lastOwnerSyncNanos) >= ownerSyncIntervalNanos;
                    if (needsSync) {
                        ownerSwitched = syncCacheOwner(mainFrame ? null : sessionIdentity, nowNanos);
                    }
                }
                Uri currentUri = Uri.parse(address);
                boolean cacheable = isCacheableRequest(currentUri, method, local, hasRange);
                boolean canRevalidateInMemory = !cacheable && "GET".equals(method) && !hasRange
                        && isRevalidatablePath(currentUri);
                String revalidationKey = canRevalidateInMemory ? (address + "\n" + cookies) : null;
                RevalidatedEntry revalidatedEntry = (revalidationKey != null && !ownerSwitched)
                        ? revalidationCache.get(revalidationKey)
                        : null;
                Request.Builder reqBuilder = new Request.Builder().url(address);
                if ("HEAD".equals(method)) {
                    reqBuilder.head();
                } else {
                    reqBuilder.get();
                }
                if (userAgent != null && !userAgent.isEmpty()) {
                    reqBuilder.header("User-Agent", userAgent);
                }
                if (requestHeaders != null) {
                    for (Map.Entry<String, String> header : requestHeaders.entrySet()) {
                        String key = header.getKey();
                        String value = header.getValue();
                        if (key != null && value != null && forward(key)) {
                            reqBuilder.header(key, value);
                        }
                    }
                }
                if (deviceId != null) {
                    reqBuilder.header(ServerHttp.DEVICE_ID_HEADER, deviceId);
                }
                if (!cookies.isEmpty()) {
                    reqBuilder.header("Cookie", cookies);
                }
                boolean allowClientConditionals = hop == 0
                        && !ownerSwitched
                        && (local || isSafeForClientConditionals(currentUri, cachedOwner));
                if (!cacheable) {
                    reqBuilder.cacheControl(BYPASS_CACHE);
                    if (revalidatedEntry != null && allowClientConditionals) {
                        // Send the exact validators paired with our cached body so a 304 response
                        // can always be materialized into a valid 200 WebResourceResponse.
                        if (revalidatedEntry.etag != null) reqBuilder.header("If-None-Match", revalidatedEntry.etag);
                        if (revalidatedEntry.lastModified != null) {
                            reqBuilder.header("If-Modified-Since", revalidatedEntry.lastModified);
                        }
                    }
                }
                reqBuilder.tag(OriginWebRequests.class, this);

                response = callClient.newCall(reqBuilder.build()).execute();
                if (closed) break;

                Response networkResponse = response.networkResponse();
                if (networkResponse != null) {
                    Map<String, List<String>> netHeaders = networkResponse.headers().toMultimap();
                    ServerHttp.acceptCookies(endpoint, address, netHeaders);
                    if (!local && (hasSetCookie(netHeaders) || networkResponse.code() == 401)) {
                        syncCacheOwner();
                    }
                }

                int status = response.code();
                if (isRedirectStatus(status)) {
                    String location = response.header("Location");
                    if (location == null) throw new IOException("Redirect has no location");
                    Uri target = Uri.parse(URI.create(address).resolve(location).toString());
                    if (mainFrame) {
                        navigation.redirect(uri, target);
                        return empty(204, "No Content");
                    }
                    if (!origin.contains(target)) return empty(403, "Forbidden");
                    address = target.toString();
                    response.close();
                    response = null;
                    continue;
                }
                if (status == 304 && revalidatedEntry != null) {
                    WebResourceResponse revalidated = toRevalidatedWebResourceResponse(
                            response, revalidatedEntry, revalidationKey);
                    response.close();
                    response = null;
                    return revalidated;
                }
                if (status >= 400) {
                    if (revalidationKey != null) revalidationCache.remove(revalidationKey);
                    if (mainFrame) navigation.failed(uri, "HTTP_" + status);
                }
                WebResourceResponse webResponse = toWebResourceResponse(
                        response, status, method, revalidationKey);
                response = null; // The response stream owns the OkHttp Response.
                return webResponse;
            } catch (Exception ignored) {
                break;
            } finally {
                if (response != null) response.close();
            }
        }
        if (!closed && request.isForMainFrame()) navigation.failed(uri, "NETWORK");
        return empty(502, "Bad Gateway");
    }

    private WebResourceResponse toRevalidatedWebResourceResponse(
            Response notModified, RevalidatedEntry cached, String revalidationKey) {
        Map<String, String> merged = new LinkedHashMap<>(cached.headers);
        Map<String, String> canonicalNames = new LinkedHashMap<>();
        for (String existingKey : merged.keySet()) {
            canonicalNames.put(existingKey.toLowerCase(Locale.ROOT), existingKey);
        }
        Headers rawHeaders = notModified.headers();
        for (int i = 0, size = rawHeaders.size(); i < size; i++) {
            String name = rawHeaders.name(i);
            if (name == null || isExcludedResponseHeader(name)) continue;
            String lower = name.toLowerCase(Locale.ROOT);
            if ("content-length".equals(lower) || "content-encoding".equals(lower)) continue;
            String value = rawHeaders.value(i);
            String existing = canonicalNames.get(lower);
            if (existing != null) {
                merged.put(existing, value);
            } else {
                canonicalNames.put(lower, name);
                merged.put(name, value);
            }
        }
        String nextEtag = notModified.header("ETag");
        String nextLastModified = notModified.header("Last-Modified");
        if (revalidationKey != null) {
            if (hasNoStore(notModified.header("Cache-Control"))) {
                revalidationCache.remove(revalidationKey);
            } else {
                revalidationCache.put(revalidationKey, new RevalidatedEntry(
                        nextEtag != null ? nextEtag : cached.etag,
                        nextLastModified != null ? nextLastModified : cached.lastModified,
                        cached.mime,
                        cached.encoding,
                        merged,
                        cached.body));
            }
        }
        return new WebResourceResponse(cached.mime, cached.encoding, 200, "OK",
                merged, new ByteArrayInputStream(cached.body));
    }

    private WebResourceResponse toWebResourceResponse(
            Response response, int status, String method, String revalidationKey) throws IOException {
        String type = response.header("Content-Type");
        if (type == null) type = "application/octet-stream";
        String[] parts = type.split(";");
        String mime = parts[0].trim();
        String encoding = null;
        for (int i = 1; i < parts.length; i++) {
            String part = parts[i].trim();
            if (part.toLowerCase(Locale.ROOT).startsWith("charset=")) {
                encoding = part.substring(8).replace("\"", "");
            }
        }
        Map<String, String> headers = new LinkedHashMap<>();
        Map<String, String> canonicalNames = new LinkedHashMap<>();
        Headers rawHeaders = response.headers();
        for (int i = 0, size = rawHeaders.size(); i < size; i++) {
            String name = rawHeaders.name(i);
            if (name == null || isExcludedResponseHeader(name)) continue;
            String lower = name.toLowerCase(Locale.ROOT);
            String value = rawHeaders.value(i);
            String key = canonicalNames.get(lower);
            if (key == null) {
                canonicalNames.put(lower, name);
                headers.put(name, value);
            } else {
                headers.put(key, headers.get(key) + ", " + value);
            }
        }
        if ("text/html".equalsIgnoreCase(mime)) {
            String source = origin.url;
            String policy = "default-src " + source
                    + "; script-src " + source + " 'unsafe-inline' 'unsafe-eval'"
                    + "; style-src " + source + " 'unsafe-inline'"
                    + "; img-src " + source + " data: blob:; font-src " + source + " data:"
                    + "; media-src " + source + " blob:; worker-src " + source + " blob:"
                    + "; connect-src " + source + "; frame-src " + source
                    + "; form-action " + source + "; base-uri " + source + "; object-src 'none'";
            String existing = null;
            for (String key : headers.keySet()) {
                if (key.equalsIgnoreCase("Content-Security-Policy")) {
                    existing = key;
                    break;
                }
            }
            if (existing != null) policy = headers.remove(existing) + ", " + policy;
            headers.put("Content-Security-Policy", policy);
        }
        String reason = response.message();
        String finalReason = (reason == null || reason.isEmpty()) ? "HTTP " + status : reason;
        ResponseBody bodyObj = response.body();
        if ("HEAD".equals(method) || status == 204 || bodyObj == null) {
            if (revalidationKey != null) {
                revalidationCache.remove(revalidationKey);
            }
            response.close();
            return new WebResourceResponse(mime, encoding, status, finalReason, headers,
                    new ByteArrayInputStream(new byte[0]));
        }
        String etag = response.header("ETag");
        String lastModified = response.header("Last-Modified");
        boolean shouldBufferForRevalidation = revalidationKey != null
                && status == 200
                && (etag != null || lastModified != null)
                && !hasNoStore(response.header("Cache-Control"))
                && bodyObj.contentLength() <= REVALIDATION_MAX_ENTRY_BYTES;
        if (shouldBufferForRevalidation) {
            InputStream rawBody = bodyObj.byteStream();
            ByteArrayOutputStream buffer = new ByteArrayOutputStream();
            byte[] chunk = new byte[8192];
            int n;
            boolean exceeded = false;
            while ((n = rawBody.read(chunk)) != -1) {
                buffer.write(chunk, 0, n);
                if (buffer.size() > REVALIDATION_MAX_ENTRY_BYTES) {
                    exceeded = true;
                    break;
                }
            }
            if (!exceeded) {
                byte[] bytes = buffer.toByteArray();
                response.close();
                revalidationCache.put(revalidationKey, new RevalidatedEntry(
                        etag, lastModified, mime, encoding, new LinkedHashMap<>(headers), bytes));
                return new WebResourceResponse(mime, encoding, status, finalReason, headers,
                        new ByteArrayInputStream(bytes));
            }
            revalidationCache.remove(revalidationKey);
            InputStream combined = new SequenceInputStream(new ByteArrayInputStream(buffer.toByteArray()), rawBody);
            return new WebResourceResponse(mime, encoding, status, finalReason, headers,
                    new FilterInputStream(combined) {
                        @Override public void close() throws IOException {
                            try {
                                super.close();
                            } finally {
                                response.close();
                            }
                        }
                    });
        } else if (revalidationKey != null) {
            revalidationCache.remove(revalidationKey);
        }
        InputStream body = bodyObj.byteStream();
        return new WebResourceResponse(mime, encoding, status, finalReason, headers,
                new FilterInputStream(body) {
                    @Override public void close() throws IOException {
                        try {
                            super.close();
                        } finally {
                            response.close();
                        }
                    }
                });
    }

    static boolean isCacheableRequest(Uri uri, String method, boolean local, boolean hasRange) {
        return !local && "GET".equals(method) && !hasRange && isCacheablePath(uri);
    }

    static boolean isCacheablePath(Uri uri) {
        if (uri == null) return false;
        String encodedPath = uri.getEncodedPath();
        if (encodedPath == null || encodedPath.isEmpty()) return false;
        List<String> segments = uri.getPathSegments();
        if (!hasSafeSegments(segments)) return false;
        if (isPublicStaticSegments(encodedPath, segments)) return true;
        String first = segments.get(0);
        int n = segments.size();
        if (!encodedPath.endsWith("/") && "api".equals(first) && n >= 5 && "v1".equals(segments.get(1))) {
            boolean isThumbnailPath = false;
            if (n == 5 && "thumbnail".equals(segments.get(4))) {
                String resource = segments.get(2);
                isThumbnailPath = "series".equals(resource)
                        || "books".equals(resource)
                        || "collections".equals(resource)
                        || "readlists".equals(resource);
            } else if (n == 7 && "books".equals(segments.get(2))
                    && "pages".equals(segments.get(4))
                    && "thumbnail".equals(segments.get(6))) {
                isThumbnailPath = true;
            }
            if (isThumbnailPath) {
                return singleNonEmptyQueryParam(uri, "u") != null
                        && singleNonEmptyQueryParam(uri, "v") != null;
            }
            if (n == 6 && "books".equals(segments.get(2))
                    && "pages".equals(segments.get(4))
                    && isPositivePageNumber(segments.get(5))) {
                return singleNonEmptyQueryParam(uri, "u") != null;
            }
        }
        return false;
    }

    static boolean isRevalidatablePath(Uri uri) {
        if (isCacheablePath(uri)) return true;
        if (uri == null) return false;
        String encodedPath = uri.getEncodedPath();
        if (encodedPath == null || encodedPath.isEmpty() || encodedPath.endsWith("/")) return false;
        List<String> segments = uri.getPathSegments();
        if (!hasSafeSegments(segments)) return false;
        int n = segments.size();
        if (!"api".equals(segments.get(0)) || n < 5 || !"v1".equals(segments.get(1))) return false;
        if (n == 5 && "thumbnail".equals(segments.get(4))) {
            String resource = segments.get(2);
            return "series".equals(resource)
                    || "books".equals(resource)
                    || "collections".equals(resource)
                    || "readlists".equals(resource);
        }
        return n == 7 && "books".equals(segments.get(2))
                && "pages".equals(segments.get(4))
                && "thumbnail".equals(segments.get(6));
    }

    private static boolean hasNoStore(String cacheControl) {
        if (cacheControl == null || cacheControl.isEmpty()) return false;
        return cacheControl.toLowerCase(Locale.ROOT).contains("no-store");
    }

    private static boolean isSafeForClientConditionals(Uri uri, String currentOwner) {
        if (currentOwner != null && !currentOwner.isEmpty()) return true;
        if (uri == null) return false;
        String encodedPath = uri.getEncodedPath();
        if (encodedPath == null || encodedPath.isEmpty()) return false;
        List<String> segments = uri.getPathSegments();
        return hasSafeSegments(segments) && isPublicStaticSegments(encodedPath, segments);
    }

    private static boolean hasSafeSegments(List<String> segments) {
        if (segments == null || segments.isEmpty()) return false;
        for (String seg : segments) {
            if (seg == null || seg.isEmpty() || ".".equals(seg) || "..".equals(seg)
                    || seg.indexOf('/') >= 0 || seg.indexOf('\\') >= 0) {
                return false;
            }
        }
        return true;
    }

    private static boolean isPublicStaticSegments(String encodedPath, List<String> segments) {
        String first = segments.get(0);
        int n = segments.size();
        if ("ui".equals(first) && n >= 2 && !encodedPath.endsWith("/")) {
            return true;
        }
        if ("eink".equals(first) && n >= 3 && "assets".equals(segments.get(1)) && !encodedPath.endsWith("/")) {
            return true;
        }
        if ("reader".equals(first)) {
            if (n >= 3 && ("assets".equals(segments.get(1)) || "locales".equals(segments.get(1)))
                    && !encodedPath.endsWith("/")) {
                return true;
            }
            return n == 2 && !encodedPath.endsWith("/")
                    && ("mangaalpha-icon.png".equals(segments.get(1))
                    || "mangaalpha-icon-dark.png".equals(segments.get(1)));
        }
        return n == 1 && "favicon.ico".equals(first) && !encodedPath.endsWith("/");
    }

    private static String singleNonEmptyQueryParam(Uri uri, String key) {
        List<String> values = uri.getQueryParameters(key);
        if (values == null || values.size() != 1) return null;
        String value = values.get(0);
        return value != null && !value.isEmpty() ? value : null;
    }

    private static boolean isPositivePageNumber(String segment) {
        if (segment == null || segment.isEmpty()) return false;
        boolean nonZero = false;
        for (int i = 0; i < segment.length(); i++) {
            char ch = segment.charAt(i);
            if (ch < '0' || ch > '9') return false;
            if (ch != '0') nonZero = true;
        }
        return nonZero;
    }

    private static boolean isRedirectStatus(int status) {
        return status == 301 || status == 302 || status == 303 || status == 307 || status == 308;
    }

    static String computeOwner(ServerOrigin origin, boolean local) {
        if (local || origin == null) return "";
        String cookies = ServerHttp.cookies(EndpointSession.remote(origin), origin.url + "/");
        return computeOwnerFromIdentity(origin, false, extractSessionIdentity(cookies));
    }

    private static String extractSessionIdentity(String cookies) {
        if (cookies == null || cookies.isEmpty()) return "";
        StringBuilder identity = new StringBuilder();
        for (String item : cookies.split(";")) {
            String cookie = item.trim();
            if (cookie.startsWith("fk115_session=") || cookie.startsWith("KOMGA-SESSION=")) {
                int eq = cookie.indexOf('=');
                if (eq >= 0 && eq + 1 < cookie.length()) {
                    identity.append(cookie).append(';');
                }
            }
        }
        return identity.toString();
    }

    private static String computeOwnerFromIdentity(ServerOrigin origin, boolean local, String identity) {
        if (local || origin == null || identity == null || identity.isEmpty()) return "";
        return origin.url + "|" + sha256Base64(identity);
    }

    private static String sha256Base64(String text) {
        try {
            byte[] hash = MessageDigest.getInstance("SHA-256").digest(text.getBytes(StandardCharsets.UTF_8));
            return Base64.encodeToString(hash, Base64.NO_WRAP);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    private static boolean hasSetCookie(Map<String, List<String>> headers) {
        for (String name : headers.keySet()) {
            if ("set-cookie".equalsIgnoreCase(name)) return true;
        }
        return false;
    }

    private static boolean isExcludedResponseHeader(String name) {
        switch (name.toLowerCase(Locale.ROOT)) {
            case "set-cookie":
            case "transfer-encoding":
            case "okhttp-sent-millis":
            case "okhttp-received-millis":
            case "okhttp-selected-protocol":
            case "okhttp-response-source":
                return true;
            default:
                return false;
        }
    }

    private static boolean forward(String name) {
        switch (name.toLowerCase(Locale.ROOT)) {
            case "host":
            case "connection":
            case "cookie":
            case "accept-encoding":
            case "if-none-match":
            case "if-modified-since":
            case "proxy-authorization":
            case "content-length":
                return false;
            default:
                return true;
        }
    }

    private static WebResourceResponse empty(int status, String reason) {
        return new WebResourceResponse("text/plain", "UTF-8", status, reason,
                java.util.Collections.emptyMap(), new ByteArrayInputStream(new byte[0]));
    }

    private static Context appContext(Context context) {
        Context app = context.getApplicationContext();
        return app != null ? app : context;
    }

    private static CacheOwnerStore sharedOwnerStore(Context appContext) {
        return new SharedPrefsOwnerStore(appContext.getSharedPreferences(OWNER_PREFS_NAME, Context.MODE_PRIVATE));
    }

    private static OkHttpClient ensureSharedClientLocked(Context appContext) {
        File dir = new File(appContext.getCacheDir(), CACHE_DIR_NAME);
        File canonicalDir = canonicalFile(dir);
        if (sharedCache != null && sharedCacheDir != null && sharedCacheDir.equals(canonicalDir)) {
            return sharedClient;
        }
        if (sharedCache != null) {
            try {
                sharedCache.close();
            } catch (IOException ignored) {}
            sharedCache = null;
            sharedCacheDir = null;
            sharedClient = null;
        }
        if (!dir.exists()) {
            dir.mkdirs();
        }
        Cache cache = new Cache(dir, CACHE_MAX_BYTES);
        sharedCacheDir = canonicalDir;
        sharedCache = cache;
        sharedClient = ServerHttp.client().newBuilder().cache(cache).build();
        return sharedClient;
    }

    private static File canonicalFile(File file) {
        try {
            return file.getCanonicalFile();
        } catch (IOException ignored) {
            return file.getAbsoluteFile();
        }
    }

    private static final class SharedPrefsOwnerStore implements CacheOwnerStore {
        private final SharedPreferences prefs;

        SharedPrefsOwnerStore(SharedPreferences prefs) {
            this.prefs = prefs;
        }

        @Override public String get() {
            return prefs.getString(OWNER_PREFS_KEY, "");
        }

        @Override public void set(String owner) {
            prefs.edit().putString(OWNER_PREFS_KEY, owner).commit();
        }
    }

    private static final class MemoryOwnerStore implements CacheOwnerStore {
        private String owner = "";

        @Override public String get() {
            return owner;
        }

        @Override public void set(String owner) {
            this.owner = owner;
        }
    }
}
