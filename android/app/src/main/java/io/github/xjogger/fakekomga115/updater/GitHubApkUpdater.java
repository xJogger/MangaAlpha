package io.github.xjogger.fakekomga115.updater;

import android.content.Context;
import android.content.pm.PackageInfo;

import io.github.xjogger.fakekomga115.BuildConfig;
import io.github.xjogger.fakekomga115.shell.ServerHttp;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Locale;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

import okhttp3.CacheControl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

public final class GitHubApkUpdater {
    private static final String LATEST = "https://api.github.com/repos/xJogger/MangaAlpha/releases/latest";
    private static final String RELEASE_PATH = "/xJogger/MangaAlpha/releases/download/";
    private static final String APK = BuildConfig.UPDATER_APK_ASSET;
    private static final String SUMS = "SHA256SUMS";
    private static final long MAX_APK_BYTES = 512L * 1024 * 1024;
    private static final Pattern VERSION = Pattern.compile("(?i)v?(\\d+)\\.(\\d+)\\.(\\d+)(-[a-z\\d.-]+)?(?:\\+[a-z\\d.-]+)?");

    private static volatile OkHttpClient downloadClient;
    private static volatile OkHttpClient testClient;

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

    static String defaultAssetName() {
        return APK;
    }

    static void setHttpClientForTest(OkHttpClient client) {
        testClient = client;
    }

    private static OkHttpClient httpClient() {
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

    public static String currentVersion(Context context) {
        try {
            PackageInfo info = context.getPackageManager().getPackageInfo(context.getPackageName(), 0);
            return info.versionName == null ? "" : info.versionName.trim();
        } catch (Exception ignored) {
            return "";
        }
    }

    public static Release latest() throws Exception {
        return latest(APK);
    }

    static Release latest(String assetName) throws Exception {
        JSONObject info;
        Request req = baseRequest(URI.create(LATEST))
                .header("Accept", "application/vnd.github+json")
                .build();
        try (Response response = httpClient().newCall(req).execute()) {
            requireSuccess(response);
            ResponseBody body = response.body();
            if (body == null) throw new IOException("GitHub 响应为空");
            info = new JSONObject(ServerHttp.readText(body.byteStream(), 2 * 1024 * 1024));
        }
        String tag = info.getString("tag_name");
        if (!VERSION.matcher(tag).matches()) throw new IOException("GitHub 返回的版本号无效");
        URI apk = null;
        URI checksums = null;
        long apkSize = 0;
        JSONArray assets = info.getJSONArray("assets");
        for (int i = 0; i < assets.length(); i++) {
            JSONObject asset = assets.getJSONObject(i);
            String name = asset.getString("name");
            if (assetName.equals(name)) {
                apk = releaseAsset(asset.getString("browser_download_url"), tag, assetName);
                apkSize = asset.optLong("size");
            } else if (SUMS.equals(name)) {
                checksums = releaseAsset(asset.getString("browser_download_url"), tag, SUMS);
            }
        }
        String notes = info.isNull("body") ? "" : info.optString("body", "").trim();
        return new Release(tag, notes, apkSize, apk, checksums);
    }

    public static boolean newer(String latest, String installed) {
        Matcher incoming = VERSION.matcher(latest);
        Matcher current = VERSION.matcher(installed);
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
        if (release.apk == null || release.checksums == null) {
            throw new IOException("版本缺少安装包（" + assetName + "）或 SHA256SUMS");
        }
        String sums;
        try (Response checksumResponse = assetRequest(release.checksums)) {
            ResponseBody sumsBody = checksumResponse.body();
            if (sumsBody == null) throw new IOException("SHA256SUMS 响应为空");
            sums = ServerHttp.readText(sumsBody.byteStream(), 1024 * 1024);
        }
        String expected = checksum(sums, assetName);

        File dir = new File(context.getCacheDir(), UpdateInstaller.UPDATES_DIR_NAME);
        if (!dir.isDirectory() && !dir.mkdirs()) throw new IOException("无法创建更新缓存目录");
        File targetApk = UpdateInstaller.expectedCachedApkFile(dir, release.version, assetName);
        if (targetApk == null) {
            targetApk = new File(dir, "mangaalpha-update.apk");
        }
        // Only sweep stale unrelated APKs older than 6h while preserving targetApk and any active install APK.
        UpdateInstaller.cleanupStaleApks(context, targetApk, UpdateInstaller.DEFAULT_STALE_APK_MAX_AGE_MS);
        if (matchesSha256(targetApk, expected)) {
            long size = targetApk.length();
            if (progress != null) progress.update(size, size);
            return targetApk;
        }
        File tmp = File.createTempFile("mangaalpha-update-", ".part", dir);
        boolean moved = false;
        try {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            try (Response response = assetRequest(release.apk)) {
                ResponseBody body = response.body();
                if (body == null) throw new IOException("安装包响应为空");
                long total = body.contentLength();
                if (total <= 0) total = release.apkSize;
                if (total > MAX_APK_BYTES) throw new IOException("安装包超过大小上限");
                try (InputStream in = body.byteStream(); FileOutputStream out = new FileOutputStream(tmp)) {
                    long downloaded = 0;
                    long lastReport = 0;
                    byte[] buffer = new byte[64 * 1024];
                    int read;
                    while ((read = in.read(buffer)) != -1) {
                        if (Thread.currentThread().isInterrupted()) throw new IOException("下载已取消");
                        downloaded += read;
                        if (downloaded > MAX_APK_BYTES) throw new IOException("安装包超过大小上限");
                        digest.update(buffer, 0, read);
                        out.write(buffer, 0, read);
                        long now = android.os.SystemClock.elapsedRealtime();
                        if (progress != null && (now - lastReport >= 120 || downloaded == total)) {
                            lastReport = now;
                            progress.update(downloaded, total);
                        }
                    }
                    if (downloaded == 0 || (total > 0 && downloaded != total)) throw new IOException("安装包下载不完整");
                }
            }
            StringBuilder hash = new StringBuilder(64);
            for (byte value : digest.digest()) hash.append(String.format(Locale.ROOT, "%02x", value & 0xff));
            if (!MessageDigest.isEqual(expected.getBytes(StandardCharsets.US_ASCII),
                    hash.toString().getBytes(StandardCharsets.US_ASCII))) {
                throw new IOException("安装包 SHA-256 校验失败");
            }
            if (tmp.renameTo(targetApk)) {
                moved = true;
                return targetApk;
            }
            File fallbackApk = File.createTempFile("mangaalpha-update-", ".apk", dir);
            if (fallbackApk.delete() && tmp.renameTo(fallbackApk)) {
                moved = true;
                return fallbackApk;
            }
            throw new IOException("无法落盘已校验的安装包");
        } finally {
            if (!moved) tmp.delete();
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

    private static URI releaseAsset(String address, String tag, String name) throws IOException {
        URI uri = URI.create(address);
        if (!trustedHttps(uri) || !"github.com".equalsIgnoreCase(uri.getHost())
                || !(RELEASE_PATH + tag + "/" + name).equals(uri.getPath())) {
            throw new IOException("GitHub 资源地址无效");
        }
        return uri;
    }

    private static Response assetRequest(URI first) throws IOException {
        URI current = first;
        for (int hop = 0; hop <= 5; hop++) {
            String host = current.getHost();
            if (!trustedHttps(current) || (!"github.com".equalsIgnoreCase(host)
                    && !"release-assets.githubusercontent.com".equalsIgnoreCase(host)
                    && !"objects.githubusercontent.com".equalsIgnoreCase(host)
                    && !"github-releases.githubusercontent.com".equalsIgnoreCase(host))) {
                throw new IOException("GitHub 下载重定向无效");
            }
            Response response = httpClient().newCall(baseRequest(current).build()).execute();
            boolean keep = false;
            try {
                int status = response.code();
                if (status == HttpURLConnection.HTTP_OK) {
                    keep = true;
                    return response;
                }
                String location = response.header("Location");
                if (status < 300 || status >= 400 || location == null) {
                    throw new IOException("GitHub HTTP " + status);
                }
                current = current.resolve(location);
            } finally {
                if (!keep) response.close();
            }
        }
        throw new IOException("GitHub 下载重定向过多");
    }

    private static boolean trustedHttps(URI uri) {
        return "https".equalsIgnoreCase(uri.getScheme()) && uri.getHost() != null
                && uri.getRawUserInfo() == null && (uri.getPort() == -1 || uri.getPort() == 443);
    }

    private static Request.Builder baseRequest(URI uri) {
        return new Request.Builder()
                .url(uri.toString())
                .cacheControl(CacheControl.FORCE_NETWORK)
                .header("User-Agent", "MangaAlpha-Android");
    }

    private static void requireSuccess(Response response) throws IOException {
        int status = response.code();
        if (status != HttpURLConnection.HTTP_OK) throw new IOException("GitHub HTTP " + status);
    }
}
