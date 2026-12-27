// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.content.pm.PackageInfo;
import android.os.Build;

import io.github.xjogger.fakekomga115.BuildConfig;
import io.github.xjogger.fakekomga115.shell.ServerHttp;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InterruptedIOException;
import java.net.SocketTimeoutException;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

import okhttp3.CacheControl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

public final class GitHubApkUpdater {
    static final String DEFAULT_MIRROR_LATEST_URL = "https://malpha.cc/releases/latest.json";
    static final String DEFAULT_GITHUB_API_LATEST_URL = "https://api.github.com/repos/xJogger/MangaAlpha/releases/latest";
    static final String DEFAULT_GITHUB_API_TAG_BASE_URL = "https://api.github.com/repos/xJogger/MangaAlpha/releases/tags/";
    static final String DEFAULT_GITHUB_WEB_LATEST_URL = "https://github.com/xJogger/MangaAlpha/releases/latest";
    static final String RELEASE_DOWNLOAD_BASE_URL = "https://github.com/xJogger/MangaAlpha/releases/download/";
    static final String DEFAULT_SIGNED_DOWNLOAD_MIRROR_BASE_URL = "https://dl.malpha.cc/releases/";
    static final String FALLBACK_NOTES_NOTICE = "已通过官方版本通道发现新版本，完整更新日志请前往 GitHub Release 查看。";

    private static final String RELEASE_PATH = "/xJogger/MangaAlpha/releases/download/";
    private static final String RELEASE_TAG_PATH_PREFIX = "/xjogger/mangaalpha/releases/tag/";
    private static final String SIGNED_DOWNLOAD_MIRROR_HOST = "dl.malpha.cc";
    private static final String SIGNED_DOWNLOAD_MIRROR_PATH_PREFIX = "/releases/";
    private static final String APK = BuildConfig.UPDATER_APK_ASSET;
    private static final String SUMS = "SHA256SUMS";
    private static final String SUMS_SIG = "SHA256SUMS.sig";
    private static final int MAX_MIRROR_JSON_BYTES = 64 * 1024;
    private static final int MAX_GITHUB_API_JSON_BYTES = 2 * 1024 * 1024;
    private static final int MAX_SUMS_BYTES = Ed25519Verifier.MAX_MANIFEST_BYTES;
    private static final int MAX_UA_VERSION_LEN = 64;
    private static final long MAX_APK_BYTES = 512L * 1024 * 1024;
    static final long MAX_SIGNED_MIRROR_APK_BYTES = Ed25519Verifier.MAX_MIRROR_ASSET_BYTES;
    private static final Pattern VERSION = Pattern.compile("(?i)v?(\\d+)\\.(\\d+)\\.(\\d+)(-[a-z\\d.-]+)?(?:\\+[a-z\\d.-]+)?");
    private static final Pattern OFFICIAL_TAG = Pattern.compile("(?i)^v?(?:0|[1-9]\\d*)\\.(?:0|[1-9]\\d*)\\.(?:0|[1-9]\\d*)$");

    private static volatile OkHttpClient downloadClient;
    private static volatile OkHttpClient discoveryClient;
    private static volatile OkHttpClient manifestClient;
    private static volatile OkHttpClient testClient;
    private static volatile String testMirrorLatestUrl;
    private static volatile String testGitHubApiLatestUrl;
    private static volatile String testGitHubApiTagBaseUrl;
    private static volatile String testGitHubWebLatestUrl;
    private static volatile String testSignedMirrorBaseUrl;
    private static volatile Map<String, String> testTrustedReleaseKeys;
    private static volatile boolean allowLoopbackDiscoveryForTest;
    private static volatile FileOps testFileOps;
    private static final Set<File> PENDING_ORPHAN_TEMPS = new LinkedHashSet<>();

    interface FileOps {
        File createTempFile(String prefix, String suffix, File dir) throws IOException;
        boolean renameTo(File src, File dst);
        boolean delete(File file);
    }

    private static final FileOps DEFAULT_FILE_OPS = new FileOps() {
        @Override
        public File createTempFile(String prefix, String suffix, File dir) throws IOException {
            return File.createTempFile(prefix, suffix, dir);
        }

        @Override
        public boolean renameTo(File src, File dst) {
            return src.renameTo(dst);
        }

        @Override
        public boolean delete(File file) {
            return file.delete();
        }
    };

    static final class HttpStatusException extends IOException {
        final int statusCode;

        HttpStatusException(int statusCode, String message) {
            super(message);
            this.statusCode = statusCode;
        }
    }

    static final class UntrustedUpdateUrlException extends IOException {
        UntrustedUpdateUrlException(String message) {
            super(message);
        }

        UntrustedUpdateUrlException(String message, Throwable cause) {
            super(message, cause);
        }
    }

    static final class AuthoritativeReleaseRejectionException extends IOException {
        AuthoritativeReleaseRejectionException(String message) {
            super(message);
        }

        AuthoritativeReleaseRejectionException(String message, Throwable cause) {
            super(message, cause);
        }
    }

    static final class ChecksumValidationException extends IOException {
        ChecksumValidationException(String message) {
            super(message);
        }

        ChecksumValidationException(String message, Throwable cause) {
            super(message, cause);
        }
    }

    static final class LocalStorageException extends IOException {
        LocalStorageException(String message) {
            super(message);
        }

        LocalStorageException(String message, Throwable cause) {
            super(message, cause);
        }
    }

    public interface Progress { void update(long downloaded, long total); }

    public static final class Release {
        public final String version;
        public final String notes;
        public final long apkSize;
        public final URI apk;
        public final URI checksums;

        Release(String version, String notes, long apkSize, URI apk, URI checksums) {
            this.version = version;
            this.notes = notes;
            this.apkSize = apkSize;
            this.apk = apk;
            this.checksums = checksums;
        }
    }

    private GitHubApkUpdater() {}

    public static String defaultAssetName() {
        return APK;
    }

    static void setHttpClientForTest(OkHttpClient client) {
        testClient = client;
    }

    static void setMirrorLatestUrlForTest(String url) {
        testMirrorLatestUrl = url;
    }

    static void setGitHubApiLatestUrlForTest(String url) {
        testGitHubApiLatestUrl = url;
    }

    static void setGitHubApiTagBaseUrlForTest(String url) {
        testGitHubApiTagBaseUrl = url;
    }

    static void setGitHubWebLatestUrlForTest(String url) {
        testGitHubWebLatestUrl = url;
    }

    static void setSignedMirrorBaseUrlForTest(String url) {
        testSignedMirrorBaseUrl = url;
    }

    static void setTrustedReleaseKeysForTest(Map<String, String> keys) {
        testTrustedReleaseKeys = keys;
    }

    static void setAllowLoopbackDiscoveryForTest(boolean allow) {
        allowLoopbackDiscoveryForTest = allow;
    }

    static void setFileOpsForTest(FileOps ops) {
        testFileOps = ops;
    }

    static int pendingOrphanTempCountForTest() {
        synchronized (PENDING_ORPHAN_TEMPS) {
            return PENDING_ORPHAN_TEMPS.size();
        }
    }

    static void resetTestHooks() {
        testClient = null;
        testMirrorLatestUrl = null;
        testGitHubApiLatestUrl = null;
        testGitHubApiTagBaseUrl = null;
        testGitHubWebLatestUrl = null;
        testSignedMirrorBaseUrl = null;
        testTrustedReleaseKeys = null;
        allowLoopbackDiscoveryForTest = false;
        testFileOps = null;
        synchronized (PENDING_ORPHAN_TEMPS) {
            PENDING_ORPHAN_TEMPS.clear();
        }
    }

    private static FileOps fileOps() {
        FileOps override = testFileOps;
        return override != null ? override : DEFAULT_FILE_OPS;
    }

    private static void safeDeleteTempFile(File file) {
        if (file == null) return;
        boolean deleted = false;
        try {
            if (!file.exists()) {
                deleted = true;
            } else {
                deleted = fileOps().delete(file) || !file.exists();
            }
        } catch (Throwable ignored) {
            deleted = false;
        }
        synchronized (PENDING_ORPHAN_TEMPS) {
            if (deleted) {
                PENDING_ORPHAN_TEMPS.remove(file);
            } else {
                PENDING_ORPHAN_TEMPS.add(file);
            }
        }
    }

    private static void drainPendingOrphanTemps() {
        List<File> snapshot;
        synchronized (PENDING_ORPHAN_TEMPS) {
            if (PENDING_ORPHAN_TEMPS.isEmpty()) return;
            snapshot = new ArrayList<>(PENDING_ORPHAN_TEMPS);
        }
        for (File orphan : snapshot) {
            safeDeleteTempFile(orphan);
        }
    }

    /**
     * Zero-privacy User-Agent carrying only app version, build flavor, and Android API level.
     * Never includes device ID, hardware model, manufacturer, or serial number.
     */
    static String userAgent(String installedVersion) {
        String ver = sanitizeUaToken(installedVersion);
        if (ver.isEmpty()) ver = sanitizeUaToken(BuildConfig.VERSION_NAME);
        if (ver.isEmpty()) ver = "0.0.0";
        if ((ver.startsWith("v") || ver.startsWith("V")) && ver.length() > 1 && Character.isDigit(ver.charAt(1))) {
            ver = ver.substring(1);
        }
        if (ver.length() > MAX_UA_VERSION_LEN) {
            ver = ver.substring(0, MAX_UA_VERSION_LEN);
        }
        String flavor = sanitizeUaToken(BuildConfig.FLAVOR);
        if (flavor.isEmpty()) flavor = BuildConfig.IS_EINK_EDITION ? "eink" : "standard";
        return "MangaAlpha-Android/" + ver + " (" + flavor + "; API " + Build.VERSION.SDK_INT + ")";
    }

    private static String sanitizeUaToken(String raw) {
        if (raw == null) return "";
        String trimmed = raw.trim();
        if (trimmed.isEmpty()) return "";
        StringBuilder out = new StringBuilder(trimmed.length());
        for (int i = 0; i < trimmed.length(); i++) {
            char c = trimmed.charAt(i);
            if ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
                    || c == '.' || c == '_' || c == '+' || c == '-') {
                out.append(c);
            }
        }
        return out.toString();
    }

    static OkHttpClient httpClient() {
        OkHttpClient override = testClient;
        if (override != null) return override;
        OkHttpClient existing = downloadClient;
        if (existing != null) return existing;
        synchronized (GitHubApkUpdater.class) {
            if (downloadClient == null) {
                downloadClient = ServerHttp.publicHttpsClient().newBuilder()
                        .followRedirects(false)
                        .followSslRedirects(false)
                        .connectTimeout(15, TimeUnit.SECONDS)
                        .readTimeout(60, TimeUnit.SECONDS)
                        .build();
            }
            return downloadClient;
        }
    }

    static OkHttpClient discoveryHttpClient() {
        OkHttpClient override = testClient;
        if (override != null) return override;
        OkHttpClient existing = discoveryClient;
        if (existing != null) return existing;
        synchronized (GitHubApkUpdater.class) {
            if (discoveryClient == null) {
                discoveryClient = httpClient().newBuilder()
                        .readTimeout(12, TimeUnit.SECONDS)
                        .build();
            }
            return discoveryClient;
        }
    }

    /**
     * Bounded manifest HTTP client for SHA256SUMS and SHA256SUMS.sig fetches:
     * connect (8s) + read (12s) = 20s strictly under callTimeout (25s) so hung
     * manifest probes fail over quickly without inverting parent/child timeout budgets.
     */
    static OkHttpClient manifestHttpClient() {
        OkHttpClient override = testClient;
        if (override != null) return override;
        OkHttpClient existing = manifestClient;
        if (existing != null) return existing;
        synchronized (GitHubApkUpdater.class) {
            if (manifestClient == null) {
                manifestClient = httpClient().newBuilder()
                        .connectTimeout(8, TimeUnit.SECONDS)
                        .readTimeout(12, TimeUnit.SECONDS)
                        .callTimeout(25, TimeUnit.SECONDS)
                        .build();
            }
            return manifestClient;
        }
    }

    public static String currentVersion(Context context) {
        if (context == null) return "";
        try {
            PackageInfo info = context.getPackageManager().getPackageInfo(context.getPackageName(), 0);
            return info.versionName == null ? "" : info.versionName.trim();
        } catch (Exception ignored) {
            return "";
        }
    }

    public static Release latest() throws Exception {
        return latest(APK, "");
    }

    static Release latest(String assetName) throws Exception {
        return latest(assetName, "");
    }

    /**
     * Three-tier release discovery (4A strategy):
     * - Tier 1: official read-only mirror https://malpha.cc/releases/latest.json
     *   (0 GitHub requests when already up to date; when newer or installedVersion is empty,
     *   enriches via GitHub /releases/tags/{tag} and falls back to github.com download URLs).
     * - Tier 2: GitHub API /repos/xJogger/MangaAlpha/releases/latest.
     * - Tier 3: GitHub web 302 redirect /xJogger/MangaAlpha/releases/latest.
     * APK & SHA256SUMS downloads remain strictly locked to github.com hosts.
     */
    public static Release latest(String assetName, String installedVersion) throws Exception {
        String targetAsset = (assetName == null || assetName.trim().isEmpty()) ? APK : assetName.trim();
        String normalizedInstalled = installedVersion == null ? "" : installedVersion.trim();
        String ua = userAgent(normalizedInstalled);
        Exception lastFailure = null;

        // Tier 1: malpha.cc read-only latest.json
        try {
            String tag = fetchTagFromMirror(ua);
            if (!normalizedInstalled.isEmpty() && !newer(tag, normalizedInstalled)) {
                return new Release(tag, "", 0L, null, null);
            }
            try {
                return fetchReleaseFromGitHubApi(githubApiTagUri(tag), targetAsset, ua, tag);
            } catch (Exception tagErr) {
                if (isInterruptedError(tagErr) || tagErr instanceof UntrustedUpdateUrlException) {
                    throw tagErr;
                }
                if (shouldDegradeTagApiError(tagErr)) {
                    return fallbackReleaseForTag(tag, targetAsset);
                }
                // Authoritative tag API rejection (HTTP 404 / draft / prerelease / tag mismatch / bad JSON):
                // never synthesize direct github.com links for an unverified tag; fall back to Tier 2.
                throw tagErr;
            }
        } catch (UntrustedUpdateUrlException e) {
            throw e;
        } catch (Exception e) {
            if (isInterruptedError(e)) throw e;
            lastFailure = e;
        }

        // Tier 2: GitHub API /releases/latest
        try {
            return fetchReleaseFromGitHubApi(githubApiLatestUri(), targetAsset, ua, null);
        } catch (UntrustedUpdateUrlException e) {
            throw e;
        } catch (Exception e) {
            if (isInterruptedError(e)) throw e;
            lastFailure = e;
        }

        // Tier 3: GitHub web 302 redirect /releases/latest -> /releases/tag/{tag}
        try {
            String tag = fetchTagFromGitHubWebRedirect(ua);
            if (!normalizedInstalled.isEmpty() && !newer(tag, normalizedInstalled)) {
                return new Release(tag, "", 0L, null, null);
            }
            return fallbackReleaseForTag(tag, targetAsset);
        } catch (Exception e) {
            if (isInterruptedError(e)) throw e;
            lastFailure = e;
        }

        if (lastFailure instanceof IOException) throw lastFailure;
        throw new IOException("无法获取最新版本信息", lastFailure);
    }

    static boolean shouldDegradeTagApiError(Exception e) {
        if (e == null || isInterruptedError(e)) {
            return false;
        }
        if (e instanceof UntrustedUpdateUrlException || e instanceof AuthoritativeReleaseRejectionException) {
            return false;
        }
        if (e instanceof HttpStatusException) {
            int code = ((HttpStatusException) e).statusCode;
            return code == 403
                    || code == 429
                    || (code >= 500 && code <= 599);
        }
        if (e instanceof SocketTimeoutException) {
            return true;
        }
        return e instanceof IOException;
    }

    /**
     * Determines whether a Domain 2 (GitHub) download failure may fall back to Domain 3
     * (dl.malpha.cc signed mirror). Security rejections (untrusted redirect/URL, invalid
     * Ed25519 signature, checksum mismatch, authoritative 404) and caller interrupts
     * strictly fail closed and NEVER trigger fallback.
     */
    static boolean shouldFallbackToSignedMirror(Exception e) {
        if (e == null || isInterruptedError(e)) {
            return false;
        }
        if (e instanceof UntrustedUpdateUrlException
                || e instanceof AuthoritativeReleaseRejectionException
                || e instanceof Ed25519Verifier.VerificationException
                || e instanceof ChecksumValidationException
                || e instanceof LocalStorageException) {
            return false;
        }
        if (e instanceof HttpStatusException) {
            int code = ((HttpStatusException) e).statusCode;
            return code == 403
                    || code == 429
                    || (code >= 500 && code <= 599);
        }
        if (e instanceof SocketTimeoutException) {
            return true;
        }
        return e instanceof IOException;
    }

    private static boolean isInterruptedError(Throwable e) {
        if (Thread.currentThread().isInterrupted()) {
            return true;
        }
        // Note: SocketTimeoutException extends InterruptedIOException in Java; timeouts are
        // recoverable network errors, not thread/call interrupts.
        return e instanceof InterruptedIOException && !(e instanceof SocketTimeoutException);
    }

    static boolean isOfficialReleaseTag(String tag) {
        if (tag == null) return false;
        String trimmed = tag.trim();
        return !trimmed.isEmpty() && OFFICIAL_TAG.matcher(trimmed).matches();
    }

    static Release releaseForTag(String tag, String notes, long apkSize, String assetName) throws IOException {
        if (!isOfficialReleaseTag(tag)) {
            throw new IOException("版本号无效");
        }
        String cleanTag = tag.trim();
        String targetAsset = (assetName == null || assetName.trim().isEmpty()) ? APK : assetName.trim();
        // APK and SHA256SUMS URLs are strictly pinned to github.com via releaseAsset();
        // malpha.cc is strictly read-only version discovery and does not host APK or checksums.
        URI apk = releaseAsset(RELEASE_DOWNLOAD_BASE_URL + cleanTag + "/" + targetAsset, cleanTag, targetAsset);
        URI checksums = releaseAsset(RELEASE_DOWNLOAD_BASE_URL + cleanTag + "/" + SUMS, cleanTag, SUMS);
        return new Release(cleanTag, notes == null ? "" : notes, Math.max(0L, apkSize), apk, checksums);
    }

    private static Release fallbackReleaseForTag(String tag, String assetName) throws IOException {
        return releaseForTag(tag, FALLBACK_NOTES_NOTICE, 0L, assetName);
    }

    private static URI mirrorLatestUri() throws IOException {
        String raw = testMirrorLatestUrl;
        String target = (raw == null || raw.trim().isEmpty()) ? DEFAULT_MIRROR_LATEST_URL : raw.trim();
        URI uri = parseUri(target, "官方版本通道地址无效");
        if (!isAllowedMirrorUri(uri)) {
            throw new IOException("官方版本通道地址无效");
        }
        return uri;
    }

    private static URI githubApiLatestUri() throws IOException {
        String raw = testGitHubApiLatestUrl;
        String target = (raw == null || raw.trim().isEmpty()) ? DEFAULT_GITHUB_API_LATEST_URL : raw.trim();
        URI uri = parseUri(target, "GitHub API 地址无效");
        if (!isAllowedGitHubApiUri(uri)) {
            throw new IOException("GitHub API 地址无效");
        }
        return uri;
    }

    private static URI githubApiTagUri(String tag) throws IOException {
        if (!isOfficialReleaseTag(tag)) throw new IOException("版本号无效");
        String raw = testGitHubApiTagBaseUrl;
        String base = (raw == null || raw.trim().isEmpty()) ? DEFAULT_GITHUB_API_TAG_BASE_URL : raw.trim();
        if (!base.endsWith("/")) base = base + "/";
        URI uri = parseUri(base + tag.trim(), "GitHub Tag API 地址无效");
        if (!isAllowedGitHubApiUri(uri)) {
            throw new IOException("GitHub Tag API 地址无效");
        }
        return uri;
    }

    private static URI githubWebLatestUri() throws IOException {
        String raw = testGitHubWebLatestUrl;
        String target = (raw == null || raw.trim().isEmpty()) ? DEFAULT_GITHUB_WEB_LATEST_URL : raw.trim();
        URI uri = parseUri(target, "GitHub 发布页地址无效");
        if (!isAllowedGitHubWebUri(uri)) {
            throw new IOException("GitHub 发布页地址无效");
        }
        return uri;
    }

    private static URI parseUri(String raw, String message) throws IOException {
        try {
            return URI.create(raw);
        } catch (IllegalArgumentException e) {
            throw new IOException(message, e);
        }
    }

    private static String fetchTagFromMirror(String ua) throws IOException {
        URI current = mirrorLatestUri();
        for (int hop = 0; hop <= 3; hop++) {
            if (!isAllowedMirrorUri(current)) {
                throw new IOException("官方版本通道重定向无效");
            }
            Request req = baseRequest(current, ua)
                    .header("Accept", "application/json")
                    .build();
            try (Response response = discoveryHttpClient().newCall(req).execute()) {
                int status = response.code();
                if (status == 200) {
                    ResponseBody body = response.body();
                    if (body == null) throw new IOException("官方版本通道响应为空");
                    String raw = ServerHttp.readText(body.byteStream(), MAX_MIRROR_JSON_BYTES);
                    JSONObject obj = new JSONObject(raw);
                    String tag = obj.isNull("tagName") ? "" : obj.optString("tagName", "").trim();
                    if (tag.isEmpty() && !obj.isNull("tag_name")) {
                        tag = obj.optString("tag_name", "").trim();
                    }
                    if (!isOfficialReleaseTag(tag)) {
                        throw new IOException("官方版本通道返回的版本号无效");
                    }
                    return tag;
                }
                String location = response.header("Location");
                if (status >= 300 && status < 400 && location != null && !location.trim().isEmpty()) {
                    current = current.resolve(location.trim());
                    continue;
                }
                throw new IOException("官方版本通道 HTTP " + status);
            } catch (JSONException e) {
                throw new IOException("官方版本通道响应格式无效", e);
            }
        }
        throw new IOException("官方版本通道重定向过多");
    }

    private static Release fetchReleaseFromGitHubApi(URI endpoint, String assetName, String ua, String expectedTag) throws IOException {
        if (!isAllowedGitHubApiUri(endpoint)) {
            throw new UntrustedUpdateUrlException("GitHub API 地址无效");
        }
        JSONObject info;
        Request req = baseRequest(endpoint, ua)
                .header("Accept", "application/vnd.github+json")
                .build();
        try (Response response = discoveryHttpClient().newCall(req).execute()) {
            requireSuccess(response);
            ResponseBody body = response.body();
            if (body == null) throw new AuthoritativeReleaseRejectionException("GitHub 响应为空");
            info = new JSONObject(ServerHttp.readText(body.byteStream(), MAX_GITHUB_API_JSON_BYTES));
        } catch (JSONException e) {
            throw new AuthoritativeReleaseRejectionException("GitHub 响应格式无效", e);
        }
        if (info.optBoolean("draft", false) || info.optBoolean("prerelease", false)) {
            throw new AuthoritativeReleaseRejectionException("GitHub 返回了非正式版本");
        }
        String tag = info.optString("tag_name", "").trim();
        if (!isOfficialReleaseTag(tag)) {
            throw new AuthoritativeReleaseRejectionException("GitHub 返回的版本号无效");
        }
        if (expectedTag != null && !expectedTag.isEmpty() && !expectedTag.equals(tag)) {
            throw new AuthoritativeReleaseRejectionException("GitHub 返回的版本号不匹配");
        }
        URI apk = null;
        URI checksums = null;
        long apkSize = 0;
        JSONArray assets = info.optJSONArray("assets");
        if (assets != null) {
            for (int i = 0; i < assets.length(); i++) {
                JSONObject asset = assets.optJSONObject(i);
                if (asset == null) continue;
                String name = asset.optString("name", "");
                String downloadUrl = asset.optString("browser_download_url", "");
                if (assetName.equals(name)) {
                    apk = releaseAsset(downloadUrl, tag, assetName);
                    apkSize = Math.max(0L, asset.optLong("size", 0L));
                } else if (SUMS.equals(name)) {
                    checksums = releaseAsset(downloadUrl, tag, SUMS);
                }
            }
        }
        String notes = info.isNull("body") ? "" : info.optString("body", "").trim();
        return new Release(tag, notes, apkSize, apk, checksums);
    }

    private static String fetchTagFromGitHubWebRedirect(String ua) throws IOException {
        URI current = githubWebLatestUri();
        for (int hop = 0; hop <= 5; hop++) {
            if (!isAllowedGitHubWebUri(current)) {
                throw new IOException("GitHub 发布页重定向无效");
            }
            Request req = baseRequest(current, ua)
                    .header("Accept", "text/html,application/xhtml+xml")
                    .build();
            try (Response response = discoveryHttpClient().newCall(req).execute()) {
                int status = response.code();
                if (status >= 300 && status < 400) {
                    String location = response.header("Location");
                    if (location == null || location.trim().isEmpty()) {
                        throw new IOException("GitHub 发布页缺少重定向地址");
                    }
                    URI next = current.resolve(location.trim());
                    if (!isAllowedGitHubWebUri(next)) {
                        throw new IOException("GitHub 发布页重定向无效");
                    }
                    String tag = extractReleaseTagFromPath(next.getPath());
                    if (tag != null) {
                        if (!isOfficialReleaseTag(tag)) {
                            throw new IOException("GitHub 发布页返回的版本号无效");
                        }
                        return tag;
                    }
                    current = next;
                    continue;
                }
                if (status == 200) {
                    String tag = extractReleaseTagFromPath(current.getPath());
                    if (tag != null && isOfficialReleaseTag(tag)) {
                        return tag;
                    }
                    throw new IOException("GitHub 发布页未解析到有效版本");
                }
                throw new IOException("GitHub HTTP " + status);
            }
        }
        throw new IOException("GitHub 发布页重定向过多");
    }

    private static String extractReleaseTagFromPath(String path) {
        if (path == null) return null;
        String lower = path.toLowerCase(Locale.ROOT);
        if (!lower.startsWith(RELEASE_TAG_PATH_PREFIX)) return null;
        String tag = path.substring(RELEASE_TAG_PATH_PREFIX.length()).trim();
        if (tag.isEmpty() || tag.indexOf('/') >= 0) return null;
        return tag;
    }

    public static boolean newer(String latest, String installed) {
        if (latest == null || installed == null) return false;
        Matcher incoming = VERSION.matcher(latest.trim());
        Matcher current = VERSION.matcher(installed.trim());
        if (!incoming.matches() || !current.matches()) return false;
        for (int i = 1; i <= 3; i++) {
            int comparison = new java.math.BigInteger(incoming.group(i)).compareTo(new java.math.BigInteger(current.group(i)));
            if (comparison != 0) return comparison > 0;
        }
        return incoming.group(4) == null && current.group(4) != null;
    }

    public static File download(Context context, Release release, Progress progress) throws Exception {
        return download(context, release, progress, APK);
    }

    static File download(Context context, Release release, Progress progress, String assetName) throws Exception {
        if (release == null || release.apk == null || release.checksums == null) {
            throw new IOException("版本缺少安装包（" + assetName + "）或 SHA256SUMS");
        }
        if (!Ed25519Verifier.isAllowedOfficialApkAsset(assetName)) {
            throw new UntrustedUpdateUrlException("不允许下载非官方安装包资产");
        }
        // Re-validate Domain 2 GitHub APK and SHA256SUMS URIs right before download so non-GitHub
        // hosts cannot serve APK binaries or checksums even via externally constructed Releases.
        String cleanTag = release.version == null ? "" : release.version.trim();
        URI verifiedChecksums = releaseAsset(release.checksums.toString(), cleanTag, SUMS);
        URI verifiedApk = releaseAsset(release.apk.toString(), cleanTag, assetName);
        String ua = userAgent(currentVersion(context));

        File dir = new File(context.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        if (!dir.isDirectory() && !dir.mkdirs()) throw new IOException("无法创建更新缓存目录");
        File targetApk = UpdateInstaller.expectedCachedApkFile(dir, cleanTag, assetName);
        if (targetApk == null) {
            targetApk = new File(dir, "mangaalpha-update.apk");
        }
        // Best-effort sweep of previously undeletable temp files and stale unrelated APKs older than 6h
        // while preserving targetApk and any active install APK.
        drainPendingOrphanTemps();
        UpdateInstaller.cleanupStaleApks(context, targetApk, UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS);

        try {
            return downloadFromGitHub(
                    verifiedChecksums, verifiedApk, cleanTag, assetName,
                    release.apkSize, ua, dir, targetApk, progress);
        } catch (Exception primaryErr) {
            if (!shouldFallbackToSignedMirror(primaryErr) || !hasTrustedReleaseKeys()) {
                throw primaryErr;
            }
            return downloadFromSignedMirror(
                    cleanTag, assetName, release.apkSize, ua, dir, targetApk, progress);
        }
    }

    private static File downloadFromGitHub(
            URI verifiedChecksums,
            URI verifiedApk,
            String cleanTag,
            String assetName,
            long hintSize,
            String ua,
            File dir,
            File targetApk,
            Progress progress
    ) throws Exception {
        byte[] rawSumsBytes;
        try (Response checksumResponse = assetRequest(verifiedChecksums, ua, manifestHttpClient())) {
            ResponseBody sumsBody = checksumResponse.body();
            if (sumsBody == null) throw new IOException("SHA256SUMS 响应为空");
            rawSumsBytes = readBoundedBytes(sumsBody.byteStream(), MAX_SUMS_BYTES);
        }

        String expected;
        if (hasTrustedReleaseKeys()) {
            URI verifiedSig = releaseAsset(RELEASE_DOWNLOAD_BASE_URL + cleanTag + "/" + SUMS_SIG, cleanTag, SUMS_SIG);
            byte[] rawSigBytes = fetchOptionalGitHubSignature(verifiedSig, ua);
            if (rawSigBytes != null) {
                expected = verifyReleaseManifestForDownload(rawSumsBytes, rawSigBytes, cleanTag, assetName);
            } else {
                // Historical pre-signing GitHub release (HTTP 404 on SHA256SUMS.sig): fall back to HTTPS SHA256SUMS.
                expected = Ed25519Verifier.parseStrictSha256Sums(rawSumsBytes, assetName);
            }
        } else {
            expected = Ed25519Verifier.parseStrictSha256Sums(rawSumsBytes, assetName);
        }

        if (matchesSha256(targetApk, expected)) {
            long size = targetApk.length();
            if (progress != null) progress.update(size, size);
            return targetApk;
        }

        try (Response response = assetRequest(verifiedApk, ua, httpClient())) {
            return streamAndVerifyApk(response, expected, hintSize, MAX_APK_BYTES, dir, targetApk, progress);
        }
    }

    private static byte[] fetchOptionalGitHubSignature(URI verifiedSig, String ua) throws IOException {
        try (Response sigResponse = assetRequest(verifiedSig, ua, manifestHttpClient())) {
            ResponseBody sigBody = sigResponse.body();
            if (sigBody == null) {
                throw new Ed25519Verifier.VerificationException("envelope_invalid", "SHA256SUMS.sig 响应为空");
            }
            return readBoundedBytes(sigBody.byteStream(), Ed25519Verifier.MAX_ENVELOPE_BYTES);
        } catch (HttpStatusException e) {
            if (e.statusCode == 404) {
                return null;
            }
            throw e;
        }
    }

    /**
     * Domain 3 accelerated mirror download ({@code https://dl.malpha.cc/releases/<tag>/...}).
     * Unconditionally requires valid offline Ed25519 verification of {@code SHA256SUMS.sig}
     * bound to {@code xJogger/MangaAlpha} and {@code cleanTag}, plus exact APK SHA-256 match
     * and the DL-1 160 MiB cap. Missing or invalid signatures fail closed with zero installs.
     */
    private static File downloadFromSignedMirror(
            String cleanTag,
            String assetName,
            long hintSize,
            String ua,
            File dir,
            File targetApk,
            Progress progress
    ) throws Exception {
        if (!hasTrustedReleaseKeys()) {
            throw new Ed25519Verifier.VerificationException("unknown_key_id", "未配置可信发布签名公钥");
        }
        URI mirrorSumsUri = signedMirrorAssetUri(cleanTag, SUMS);
        URI mirrorSigUri = signedMirrorAssetUri(cleanTag, SUMS_SIG);
        URI mirrorApkUri = signedMirrorAssetUri(cleanTag, assetName);

        byte[] rawSumsBytes;
        try (Response sumsResponse = signedMirrorRequest(mirrorSumsUri, cleanTag, SUMS, ua, manifestHttpClient())) {
            ResponseBody body = sumsResponse.body();
            if (body == null) throw new IOException("官方加速镜像 SHA256SUMS 响应为空");
            rawSumsBytes = readBoundedBytes(body.byteStream(), MAX_SUMS_BYTES);
        }

        byte[] rawSigBytes;
        try (Response sigResponse = signedMirrorRequest(mirrorSigUri, cleanTag, SUMS_SIG, ua, manifestHttpClient())) {
            ResponseBody body = sigResponse.body();
            if (body == null) {
                throw new Ed25519Verifier.VerificationException("envelope_invalid", "官方加速镜像 SHA256SUMS.sig 响应为空");
            }
            rawSigBytes = readBoundedBytes(body.byteStream(), Ed25519Verifier.MAX_ENVELOPE_BYTES);
        }

        String expected = verifyReleaseManifestForDownload(rawSumsBytes, rawSigBytes, cleanTag, assetName);

        if (matchesSha256(targetApk, expected)) {
            long size = targetApk.length();
            if (progress != null) progress.update(size, size);
            return targetApk;
        }

        try (Response apkResponse = signedMirrorRequest(mirrorApkUri, cleanTag, assetName, ua, httpClient())) {
            return streamAndVerifyApk(
                    apkResponse, expected, hintSize, MAX_SIGNED_MIRROR_APK_BYTES, dir, targetApk, progress);
        }
    }

    private static boolean hasTrustedReleaseKeys() {
        Map<String, String> override = testTrustedReleaseKeys;
        if (override != null) return !override.isEmpty();
        return Ed25519Verifier.hasTrustedProductionKeys();
    }

    private static String verifyReleaseManifestForDownload(
            byte[] rawSumsBytes,
            byte[] rawSigBytes,
            String cleanTag,
            String assetName
    ) throws Ed25519Verifier.VerificationException {
        Map<String, String> override = testTrustedReleaseKeys;
        if (override != null) {
            return Ed25519Verifier.verifyReleaseManifestWithKeys(
                    rawSumsBytes, rawSigBytes, Ed25519Verifier.DEFAULT_REPO, cleanTag, assetName, override);
        }
        return Ed25519Verifier.verifyReleaseManifest(
                rawSumsBytes, rawSigBytes, Ed25519Verifier.DEFAULT_REPO, cleanTag, assetName);
    }

    private static File streamAndVerifyApk(
            Response response,
            String expectedSha256,
            long hintSize,
            long maxBytes,
            File dir,
            File targetApk,
            Progress progress
    ) throws Exception {
        FileOps ops = fileOps();
        File tmp;
        try {
            tmp = ops.createTempFile("mangaalpha-update-", ".part", dir);
        } catch (IOException e) {
            throw new LocalStorageException("无法创建更新临时文件", e);
        }
        File fallbackApk = null;
        boolean moved = false;
        try {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            ResponseBody body = response.body();
            if (body == null) throw new IOException("安装包响应为空");
            long total = body.contentLength();
            if (total <= 0) total = hintSize;
            if (total > maxBytes) throw new IOException("安装包超过大小上限");
            try (InputStream in = body.byteStream(); FileOutputStream out = openTempOutputStream(tmp)) {
                long downloaded = 0;
                long lastReport = 0;
                byte[] buffer = new byte[64 * 1024];
                int read;
                while ((read = in.read(buffer)) != -1) {
                    if (Thread.currentThread().isInterrupted()) {
                        throw new InterruptedIOException("下载已取消");
                    }
                    downloaded += read;
                    if (downloaded > maxBytes) throw new IOException("安装包超过大小上限");
                    digest.update(buffer, 0, read);
                    try {
                        out.write(buffer, 0, read);
                    } catch (IOException e) {
                        throw new LocalStorageException("写入更新临时文件失败", e);
                    }
                    long now = android.os.SystemClock.elapsedRealtime();
                    if (progress != null && (now - lastReport >= 120 || downloaded == total)) {
                        lastReport = now;
                        progress.update(downloaded, total);
                    }
                }
                if (downloaded == 0 || (total > 0 && downloaded != total)) {
                    throw new IOException("安装包下载不完整");
                }
            }
            StringBuilder hash = new StringBuilder(64);
            for (byte value : digest.digest()) hash.append(String.format(Locale.ROOT, "%02x", value & 0xff));
            if (!MessageDigest.isEqual(expectedSha256.getBytes(StandardCharsets.US_ASCII),
                    hash.toString().getBytes(StandardCharsets.US_ASCII))) {
                throw new ChecksumValidationException("安装包 SHA-256 校验失败");
            }
            if (ops.renameTo(tmp, targetApk)) {
                moved = true;
                return targetApk;
            }
            try {
                fallbackApk = ops.createTempFile("mangaalpha-update-", ".apk", dir);
            } catch (IOException e) {
                throw new LocalStorageException("无法落盘已校验的安装包", e);
            }
            if (ops.delete(fallbackApk) && ops.renameTo(tmp, fallbackApk)) {
                moved = true;
                return fallbackApk;
            }
            throw new LocalStorageException("无法落盘已校验的安装包");
        } finally {
            if (!moved) {
                safeDeleteTempFile(tmp);
                safeDeleteTempFile(fallbackApk);
            }
        }
    }

    private static FileOutputStream openTempOutputStream(File tmp) throws LocalStorageException {
        try {
            return new FileOutputStream(tmp);
        } catch (IOException e) {
            throw new LocalStorageException("无法写入更新临时文件", e);
        }
    }

    private static byte[] readBoundedBytes(InputStream source, int maxBytes) throws IOException {
        try (InputStream in = source; ByteArrayOutputStream out = new ByteArrayOutputStream()) {
            byte[] buffer = new byte[8192];
            int read;
            while ((read = in.read(buffer)) != -1) {
                if (Thread.currentThread().isInterrupted()) {
                    throw new InterruptedIOException("下载已取消");
                }
                if (out.size() + read > maxBytes) throw new IOException("服务器响应过大");
                out.write(buffer, 0, read);
            }
            return out.toByteArray();
        }
    }

    static boolean matchesSha256(File file, String expectedHex) {
        if (file == null || !file.isFile() || file.length() <= 0 || expectedHex == null) return false;
        try (InputStream in = new FileInputStream(file)) {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            byte[] buffer = new byte[64 * 1024];
            int read;
            while ((read = in.read(buffer)) != -1) {
                digest.update(buffer, 0, read);
            }
            StringBuilder hash = new StringBuilder(64);
            for (byte value : digest.digest()) hash.append(String.format(Locale.ROOT, "%02x", value & 0xff));
            return MessageDigest.isEqual(expectedHex.getBytes(StandardCharsets.US_ASCII),
                    hash.toString().getBytes(StandardCharsets.US_ASCII));
        } catch (Exception ignored) {
            return false;
        }
    }

    static String checksum(String sums) throws IOException {
        return checksum(sums, APK);
    }

    static String checksum(String sums, String assetName) throws IOException {
        Pattern pattern = Pattern.compile("^([a-fA-F0-9]{64})[ \\t]+\\*?(?:\\./)?"
                + Pattern.quote(assetName) + "$");
        String expected = null;
        for (String line : sums.split("\\r?\\n")) {
            Matcher match = pattern.matcher(line.trim());
            if (!match.matches()) continue;
            if (expected != null) throw new IOException("SHA256SUMS 包含重复的 APK 校验值");
            expected = match.group(1).toLowerCase(Locale.ROOT);
        }
        if (expected == null) throw new IOException("SHA256SUMS 缺少安装包（" + assetName + "）校验值");
        return expected;
    }

    static URI releaseAsset(String address, String tag, String name) throws IOException {
        if (address == null || tag == null || name == null || !isOfficialReleaseTag(tag)
                || name.isEmpty() || name.indexOf('/') >= 0 || name.contains("..")) {
            throw new UntrustedUpdateUrlException("GitHub 资源地址无效");
        }
        URI uri;
        try {
            uri = URI.create(address);
        } catch (IllegalArgumentException e) {
            throw new UntrustedUpdateUrlException("GitHub 资源地址无效", e);
        }
        // Strictly lock APK and SHA256SUMS entry URLs to official https://github.com release path;
        // malpha.cc is strictly forbidden from hosting downloadable binaries or checksums.
        if (!trustedHttps(uri) || !"github.com".equalsIgnoreCase(uri.getHost())
                || uri.getRawQuery() != null || uri.getRawFragment() != null
                || !(RELEASE_PATH + tag + "/" + name).equals(uri.getPath())) {
            throw new UntrustedUpdateUrlException("GitHub 资源地址无效");
        }
        return uri;
    }

    private static Response assetRequest(URI first, String ua, OkHttpClient client) throws IOException {
        URI current = first;
        for (int hop = 0; hop <= 5; hop++) {
            String host = current.getHost();
            // Every redirect hop for primary GitHub downloads must stay strictly on official GitHub hosts.
            if (!trustedHttps(current) || (!"github.com".equalsIgnoreCase(host)
                    && !"release-assets.githubusercontent.com".equalsIgnoreCase(host)
                    && !"objects.githubusercontent.com".equalsIgnoreCase(host)
                    && !"github-releases.githubusercontent.com".equalsIgnoreCase(host))) {
                throw new UntrustedUpdateUrlException("GitHub 下载重定向无效");
            }
            Response response = client.newCall(baseRequest(current, ua).build()).execute();
            boolean keep = false;
            try {
                int status = response.code();
                if (status == 200) {
                    keep = true;
                    return response;
                }
                String location = response.header("Location");
                if (status < 300 || status >= 400 || location == null) {
                    throw new HttpStatusException(status, "GitHub HTTP " + status);
                }
                current = current.resolve(location);
            } finally {
                if (!keep) response.close();
            }
        }
        throw new IOException("GitHub 下载重定向过多");
    }

    /**
     * Domain 3 signed mirror asset URI builder ({@code https://dl.malpha.cc/releases/<tag>/<name>}).
     * Enforces DL-1 allowlist (blocks community DB extensions/substrings and path traversal) and
     * exact host isolation (rejects bare {@code malpha.cc} and any third-party host).
     */
    static URI signedMirrorAssetUri(String tag, String name) throws IOException {
        if (!isOfficialReleaseTag(tag)
                || !Ed25519Verifier.isAllowedMirrorAssetName(Ed25519Verifier.DEFAULT_REPO, name)) {
            throw new UntrustedUpdateUrlException("官方加速镜像资源地址无效");
        }
        String cleanTag = tag.trim();
        String rawBase = testSignedMirrorBaseUrl;
        String base = (rawBase == null || rawBase.trim().isEmpty())
                ? DEFAULT_SIGNED_DOWNLOAD_MIRROR_BASE_URL
                : rawBase.trim();
        if (!base.endsWith("/")) base = base + "/";
        URI uri;
        try {
            uri = URI.create(base + cleanTag + "/" + name);
        } catch (IllegalArgumentException e) {
            throw new UntrustedUpdateUrlException("官方加速镜像资源地址无效", e);
        }
        if (!isAllowedSignedDownloadMirrorUri(uri, cleanTag, name)) {
            throw new UntrustedUpdateUrlException("官方加速镜像资源地址无效");
        }
        return uri;
    }

    static boolean isAllowedSignedDownloadMirrorUri(URI uri, String tag, String name) {
        if (uri == null || uri.getHost() == null || uri.getRawUserInfo() != null
                || uri.getRawQuery() != null || uri.getRawFragment() != null) {
            return false;
        }
        if (!isOfficialReleaseTag(tag)
                || !Ed25519Verifier.isAllowedMirrorAssetName(Ed25519Verifier.DEFAULT_REPO, name)) {
            return false;
        }
        String cleanTag = tag.trim();
        String path = uri.getPath();
        if (path == null || path.contains("..")) return false;
        if (allowLoopbackDiscoveryForTest && isLoopbackHttp(uri) && testSignedMirrorBaseUrl != null) {
            return path.endsWith("/" + cleanTag + "/" + name);
        }
        return trustedHttps(uri)
                && SIGNED_DOWNLOAD_MIRROR_HOST.equalsIgnoreCase(uri.getHost())
                && (SIGNED_DOWNLOAD_MIRROR_PATH_PREFIX + cleanTag + "/" + name).equals(path);
    }

    private static Response signedMirrorRequest(
            URI first, String tag, String name, String ua, OkHttpClient client
    ) throws IOException {
        URI current = first;
        for (int hop = 0; hop <= 3; hop++) {
            if (!isAllowedSignedDownloadMirrorUri(current, tag, name)) {
                throw new UntrustedUpdateUrlException("官方加速镜像重定向无效");
            }
            Response response = client.newCall(baseRequest(current, ua).build()).execute();
            boolean keep = false;
            try {
                int status = response.code();
                if (status == 200) {
                    keep = true;
                    return response;
                }
                String location = response.header("Location");
                if (status < 300 || status >= 400 || location == null || location.trim().isEmpty()) {
                    throw new HttpStatusException(status, "官方加速镜像 HTTP " + status);
                }
                current = current.resolve(location.trim());
            } finally {
                if (!keep) response.close();
            }
        }
        throw new IOException("官方加速镜像重定向过多");
    }

    private static boolean isAllowedMirrorUri(URI uri) {
        if (uri == null || uri.getHost() == null || uri.getRawUserInfo() != null) return false;
        if (allowLoopbackDiscoveryForTest && isLoopbackHttp(uri)) return true;
        return trustedHttps(uri) && "malpha.cc".equalsIgnoreCase(uri.getHost());
    }

    private static boolean isAllowedGitHubApiUri(URI uri) {
        if (uri == null || uri.getHost() == null || uri.getRawUserInfo() != null) return false;
        if (allowLoopbackDiscoveryForTest && isLoopbackHttp(uri)) return true;
        return trustedHttps(uri) && "api.github.com".equalsIgnoreCase(uri.getHost());
    }

    private static boolean isAllowedGitHubWebUri(URI uri) {
        if (uri == null || uri.getHost() == null || uri.getRawUserInfo() != null) return false;
        if (allowLoopbackDiscoveryForTest && isLoopbackHttp(uri)) return true;
        return trustedHttps(uri) && "github.com".equalsIgnoreCase(uri.getHost());
    }

    private static boolean isLoopbackHttp(URI uri) {
        String scheme = uri.getScheme();
        String host = uri.getHost();
        return ("http".equalsIgnoreCase(scheme) || "https".equalsIgnoreCase(scheme))
                && ("127.0.0.1".equals(host) || "localhost".equalsIgnoreCase(host));
    }

    private static boolean trustedHttps(URI uri) {
        return "https".equalsIgnoreCase(uri.getScheme()) && uri.getHost() != null
                && uri.getRawUserInfo() == null && (uri.getPort() == -1 || uri.getPort() == 443);
    }

    private static Request.Builder baseRequest(URI uri, String ua) {
        return new Request.Builder()
                .url(uri.toString())
                .cacheControl(CacheControl.FORCE_NETWORK)
                .header("User-Agent", ua);
    }

    private static void requireSuccess(Response response) throws IOException {
        int status = response.code();
        if (status != 200) throw new HttpStatusException(status, "GitHub HTTP " + status);
    }
}
