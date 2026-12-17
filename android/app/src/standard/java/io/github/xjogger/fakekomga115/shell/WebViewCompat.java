package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.content.pm.PackageInfo;
import android.webkit.WebSettings;
import android.webkit.WebView;

import java.net.URI;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Pure Chromium WebView compatibility detection utilities.
 *
 * <p>NEVER treat {@code WebView.getCurrentWebViewPackage().versionName} blindly as a Chromium
 * major version: vendor WebViews such as Huawei ArkWeb ({@code com.huawei.webview}) use their own
 * app version numbers (e.g. {@code 14.0.x}/{@code 15.0.x}) while shipping modern Chromium 99-114+
 * engines. Always extract {@code Chrome/<major>.} from the WebView User-Agent first, only falling
 * back to {@code versionName} for known stock Google/AOSP Chromium packages, and fail-open
 * ({@link #UNKNOWN_CHROMIUM_MAJOR}) when uncertain. INVARIANT(§6.1)
 */
public final class WebViewCompat {
    public static final int UNKNOWN_CHROMIUM_MAJOR = -1;
    public static final int MIN_SPA_CHROMIUM_MAJOR = 80;
    public static final int MIN_WEB_READER_CHROMIUM_MAJOR = 95;

    private static final Pattern RE_CHROME_MAJOR = Pattern.compile("(?:^|[^A-Za-z0-9_])Chrome/(\\d+)\\.");
    private static final Pattern RE_ALT_CHROMIUM_MAJOR = Pattern.compile("(?:^|[^A-Za-z0-9_])(?:EdgA|CriOS)/(\\d+)\\.");
    private static final Pattern RE_LEADING_MAJOR = Pattern.compile("^\\s*(\\d+)(?:\\.|$)");

    private static final Set<String> STANDARD_CHROMIUM_PACKAGES = Collections.unmodifiableSet(
            new HashSet<>(Arrays.asList(
                    "com.google.android.webview",
                    "com.android.webview",
                    "com.android.chrome"
            ))
    );

    private static final Object CACHE_LOCK = new Object();
    private static String cachedPackageKey;
    private static String cachedUserAgent;

    private WebViewCompat() {}

    public static int parseChromiumMajorFromUserAgent(String userAgent) {
        if (userAgent == null || userAgent.isEmpty()) return UNKNOWN_CHROMIUM_MAJOR;
        Matcher chrome = RE_CHROME_MAJOR.matcher(userAgent);
        if (chrome.find()) {
            int major = parsePositiveInt(chrome.group(1));
            if (major > 0) return major;
        }
        Matcher alt = RE_ALT_CHROMIUM_MAJOR.matcher(userAgent);
        if (alt.find()) {
            int major = parsePositiveInt(alt.group(1));
            if (major > 0) return major;
        }
        return UNKNOWN_CHROMIUM_MAJOR;
    }

    public static boolean isStandardChromiumWebViewPackage(String packageName) {
        return packageName != null && STANDARD_CHROMIUM_PACKAGES.contains(packageName);
    }

    public static int parseChromiumMajorFromPackage(String packageName, String versionName) {
        if (!isStandardChromiumWebViewPackage(packageName) || versionName == null || versionName.isEmpty()) {
            return UNKNOWN_CHROMIUM_MAJOR;
        }
        Matcher matcher = RE_LEADING_MAJOR.matcher(versionName);
        if (!matcher.find()) return UNKNOWN_CHROMIUM_MAJOR;
        return parsePositiveInt(matcher.group(1));
    }

    /**
     * Resolves the Chromium major version from User-Agent first, falling back to
     * {@code versionName} ONLY when {@code packageName} is an explicit Google/AOSP Chromium
     * WebView package. Returns {@link #UNKNOWN_CHROMIUM_MAJOR} (fail-open) if undetermined.
     */
    public static int detectChromiumMajor(String userAgent, String packageName, String versionName) {
        int fromUa = parseChromiumMajorFromUserAgent(userAgent);
        if (fromUa > 0) return fromUa;
        return parseChromiumMajorFromPackage(packageName, versionName);
    }

    /**
     * Detects Chromium major version using a live WebView's User-Agent and current package info,
     * and caches the raw User-Agent keyed by package identity for SettingsActivity reuse.
     */
    public static int detectChromiumMajor(String userAgent, PackageInfo webViewPackage) {
        String pkgName = webViewPackage != null ? webViewPackage.packageName : null;
        String verName = webViewPackage != null ? webViewPackage.versionName : null;
        if (userAgent != null && !userAgent.isEmpty()) {
            String key = packageCacheKey(pkgName, verName);
            synchronized (CACHE_LOCK) {
                cachedPackageKey = key;
                cachedUserAgent = userAgent;
            }
        }
        return detectChromiumMajor(userAgent, pkgName, verName);
    }

    /**
     * Detects Chromium major version without creating a WebView instance. Never initializes the
     * WebView provider when {@link WebView#getCurrentWebViewPackage()} returns {@code null}. INVARIANT(§6.1)
     */
    public static int detectChromiumMajor(Context context) {
        PackageInfo pkg = safeCurrentWebViewPackage();
        if (pkg == null) return UNKNOWN_CHROMIUM_MAJOR;
        String pkgName = pkg.packageName;
        String verName = pkg.versionName;
        String key = packageCacheKey(pkgName, verName);
        String ua;
        synchronized (CACHE_LOCK) {
            ua = key.equals(cachedPackageKey) ? cachedUserAgent : null;
        }
        if ((ua == null || ua.isEmpty()) && context != null) {
            try {
                ua = WebSettings.getDefaultUserAgent(context);
            } catch (Throwable ignored) {
                ua = null;
            }
            if (ua != null && !ua.isEmpty()) {
                synchronized (CACHE_LOCK) {
                    cachedPackageKey = key;
                    cachedUserAgent = ua;
                }
            }
        }
        return detectChromiumMajor(ua, pkgName, verName);
    }

    public static boolean isBelowSpaMinimum(int chromiumMajor) {
        return chromiumMajor > 0 && chromiumMajor < MIN_SPA_CHROMIUM_MAJOR;
    }

    public static boolean isBelowWebReaderMinimum(int chromiumMajor) {
        return chromiumMajor > 0 && chromiumMajor < MIN_WEB_READER_CHROMIUM_MAJOR;
    }

    public static String formatWebReaderCompatHint(int chromiumMajor) {
        if (!isBelowWebReaderMinimum(chromiumMajor)) return "";
        return "当前系统 WebView 内核为 Chromium v" + chromiumMajor
                + "，内置网页阅读器需要 Chromium " + MIN_WEB_READER_CHROMIUM_MAJOR
                + "+，建议继续使用原生阅读器或升级系统 WebView。";
    }

    public static boolean isSyntaxErrorMessage(String message) {
        return message != null && message.contains("SyntaxError");
    }

    public static boolean isSpaUiScriptSource(String sourceId) {
        if (sourceId == null || sourceId.isEmpty()) return false;
        String path = extractPath(sourceId);
        if (path == null || path.isEmpty()) return false;
        String lower = path.toLowerCase(Locale.US);
        return lower.equals("/ui/app.js")
                || lower.endsWith("/ui/app.js")
                || lower.startsWith("/static/ui/")
                || lower.contains("/static/ui/");
    }

    public static boolean isFatalUiSyntaxError(String sourceId, String message) {
        return isSpaUiScriptSource(sourceId) && isSyntaxErrorMessage(message);
    }

    public static void resetCacheForTesting() {
        synchronized (CACHE_LOCK) {
            cachedPackageKey = null;
            cachedUserAgent = null;
        }
    }

    private static PackageInfo safeCurrentWebViewPackage() {
        try {
            return WebView.getCurrentWebViewPackage();
        } catch (Throwable ignored) {
            return null;
        }
    }

    private static String packageCacheKey(String packageName, String versionName) {
        return (packageName == null ? "" : packageName) + "|" + (versionName == null ? "" : versionName);
    }

    private static String extractPath(String sourceId) {
        try {
            URI uri = URI.create(sourceId);
            if (uri.getPath() != null && !uri.getPath().isEmpty()) {
                return uri.getPath();
            }
        } catch (IllegalArgumentException ignored) {}
        String cleaned = sourceId;
        int q = cleaned.indexOf('?');
        if (q >= 0) cleaned = cleaned.substring(0, q);
        int h = cleaned.indexOf('#');
        if (h >= 0) cleaned = cleaned.substring(0, h);
        return cleaned;
    }

    private static int parsePositiveInt(String digits) {
        if (digits == null || digits.isEmpty()) return UNKNOWN_CHROMIUM_MAJOR;
        try {
            int value = Integer.parseInt(digits);
            return value > 0 ? value : UNKNOWN_CHROMIUM_MAJOR;
        } catch (NumberFormatException ignored) {
            return UNKNOWN_CHROMIUM_MAJOR;
        }
    }
}
