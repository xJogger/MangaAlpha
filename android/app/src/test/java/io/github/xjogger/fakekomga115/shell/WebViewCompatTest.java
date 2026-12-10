package io.github.xjogger.fakekomga115.shell;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class WebViewCompatTest {
    @Test
    public void standardModernChromeUserAgentsDetectedAccurately() {
        String ua84 = "Mozilla/5.0 (Linux; Android 10; Pixel 4; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/84.0.4147.125 Mobile Safari/537.36";
        String ua110 = "Mozilla/5.0 (Linux; Android 13; K; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/110.0.5481.153 Mobile Safari/537.36";
        String ua126 = "Mozilla/5.0 (Linux; Android 14; Pixel 8; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/126.0.6478.122 Mobile Safari/537.36";

        assertEquals(84, WebViewCompat.detectChromiumMajor(ua84, "com.google.android.webview", "84.0.4147.125"));
        assertFalse(WebViewCompat.isBelowSpaMinimum(84));
        assertTrue(WebViewCompat.isBelowWebReaderMinimum(84));

        assertEquals(110, WebViewCompat.detectChromiumMajor(ua110, "com.google.android.webview", "110.0.5481.153"));
        assertFalse(WebViewCompat.isBelowSpaMinimum(110));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(110));

        assertEquals(126, WebViewCompat.detectChromiumMajor(ua126, "com.google.android.webview", "126.0.6478.122"));
        assertFalse(WebViewCompat.isBelowSpaMinimum(126));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(126));
    }

    @Test
    public void legacyChromeUserAgentsBelowSpaMinimum() {
        String ua74 = "Mozilla/5.0 (Linux; Android 9; MI 8; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/74.0.3729.185 Mobile Safari/537.36";
        String ua79 = "Mozilla/5.0 (Linux; Android 10; Generic; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/79.0.3945.136 Mobile Safari/537.36";
        String ua80 = "Mozilla/5.0 (Linux; Android 10; Generic; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/80.0.3987.162 Mobile Safari/537.36";

        assertEquals(74, WebViewCompat.detectChromiumMajor(ua74, "com.google.android.webview", "74.0.3729.185"));
        assertTrue(WebViewCompat.isBelowSpaMinimum(74));
        assertTrue(WebViewCompat.isBelowWebReaderMinimum(74));

        assertEquals(79, WebViewCompat.detectChromiumMajor(ua79, "com.android.webview", "79.0.3945.136"));
        assertTrue(WebViewCompat.isBelowSpaMinimum(79));
        assertTrue(WebViewCompat.isBelowWebReaderMinimum(79));

        assertEquals(80, WebViewCompat.detectChromiumMajor(ua80, "com.android.webview", "80.0.3987.162"));
        assertFalse(WebViewCompat.isBelowSpaMinimum(80));
        assertTrue(WebViewCompat.isBelowWebReaderMinimum(80));
    }

    @Test
    public void huaweiArkWebNeverMisclassifiedByPackageVersionName() {
        String arkWebUa114 = "Mozilla/5.0 (Linux; Android 12; ALN-AL00; HMSCore 6.13.0.302) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Chrome/114.0.0.0 HuaweiBrowser/15.0.1.300 Mobile Safari/537.36";
        int major114 = WebViewCompat.detectChromiumMajor(arkWebUa114, "com.huawei.webview", "15.0.1.300");
        assertEquals(114, major114);
        assertFalse(WebViewCompat.isBelowSpaMinimum(major114));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(major114));

        String arkWebUa99 = "Mozilla/5.0 (Linux; Android 12; NOH-AN00; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Chrome/99.0.4844.88 Mobile Safari/537.36 ArkWeb/4.1.6.1";
        int major99 = WebViewCompat.detectChromiumMajor(arkWebUa99, "com.huawei.webview", "14.0.1.200");
        assertEquals(99, major99);
        assertFalse(WebViewCompat.isBelowSpaMinimum(major99));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(major99));

        // Even if UA lacks Chrome/, Huawei ArkWeb package versionName must NEVER be treated as Chromium major.
        int unknownHuawei = WebViewCompat.detectChromiumMajor(
                "Mozilla/5.0 (Linux; Android 12; ALN-AL00; wv) AppleWebKit/537.36 Mobile Safari/537.36 ArkWeb/4.1.6.1",
                "com.huawei.webview",
                "15.0.1.300");
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR, unknownHuawei);
        assertFalse(WebViewCompat.isBelowSpaMinimum(unknownHuawei));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(unknownHuawei));
    }

    @Test
    public void chromeTokenTakesPrecedenceOverEdgAAndCriOS() {
        String mixed = "Mozilla/5.0 (Linux; Android 13; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Chrome/114.0.0.0 Mobile Safari/537.36 EdgA/15.0.0.0";
        assertEquals(114, WebViewCompat.parseChromiumMajorFromUserAgent(mixed));

        String edgeOnly = "Mozilla/5.0 (Linux; Android 11) AppleWebKit/537.36 Mobile Safari/537.36 EdgA/92.0.902.67";
        assertEquals(92, WebViewCompat.parseChromiumMajorFromUserAgent(edgeOnly));

        String criosOnly = "Mozilla/5.0 (iPhone; CPU iPhone OS 16_0 like Mac OS X) AppleWebKit/605.1.15 CriOS/108.0.5359.112";
        assertEquals(108, WebViewCompat.parseChromiumMajorFromUserAgent(criosOnly));
    }

    @Test
    public void missingUserAgentFallsBackOnlyForStandardGoogleOrAospPackages() {
        assertEquals(78, WebViewCompat.detectChromiumMajor("", "com.google.android.webview", "78.0.3904.108"));
        assertEquals(83, WebViewCompat.detectChromiumMajor(null, "com.android.webview", "83.0.4103.106"));
        assertEquals(120, WebViewCompat.detectChromiumMajor("Mozilla/5.0 (wv)", "com.android.chrome", "120.0.6099.144"));

        // Non-Google/AOSP vendor packages must NOT fall back to versionName.
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR,
                WebViewCompat.detectChromiumMajor("", "com.miui.webview", "13.2.1"));
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR,
                WebViewCompat.detectChromiumMajor("", "com.heytap.webview", "12.0.0"));
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR,
                WebViewCompat.detectChromiumMajor("", "com.vivo.webview", "11.5.2"));
    }

    @Test
    public void unknownVendorUserAgentFailsOpen() {
        String customRomUa = "Mozilla/5.0 (Linux; Android 11; CustomEinkReader; wv) AppleWebKit/537.36 "
                + "(KHTML, like Gecko) Version/4.0 Mobile Safari/537.36";
        int major = WebViewCompat.detectChromiumMajor(customRomUa, "com.vendor.customwebview", "3.1.0");
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR, major);
        assertFalse(WebViewCompat.isBelowSpaMinimum(major));
        assertFalse(WebViewCompat.isBelowWebReaderMinimum(major));

        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR,
                WebViewCompat.detectChromiumMajor(null, null, null));
        assertEquals(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR,
                WebViewCompat.detectChromiumMajor("Chrome/0.0.0.0", "com.google.android.webview", "0.0.0.0"));
    }

    @Test
    public void fatalUiSyntaxErrorMatchesSpaScriptsOnly() {
        assertTrue(WebViewCompat.isFatalUiSyntaxError(
                "https://manga.example.com/ui/app.js?v=a1b2c3",
                "Uncaught SyntaxError: Unexpected token '?'"));
        assertTrue(WebViewCompat.isFatalUiSyntaxError(
                "https://manga.example.com/static/ui/src/00-core.js",
                "Uncaught SyntaxError: Unexpected token '??='"));
        assertTrue(WebViewCompat.isFatalUiSyntaxError(
                "http://127.0.0.1:8080/ui/app.js",
                "SyntaxError: Unexpected identifier"));

        assertFalse(WebViewCompat.isFatalUiSyntaxError(
                "https://manga.example.com/ui/app.js?v=a1b2c3",
                "Uncaught TypeError: Cannot read property 'foo' of null"));
        assertFalse(WebViewCompat.isFatalUiSyntaxError(
                "https://manga.example.com/eink/eink.js",
                "Uncaught SyntaxError: Unexpected token '?'"));
        assertFalse(WebViewCompat.isFatalUiSyntaxError(
                "https://manga.example.com/reader/assets/index.js",
                "Uncaught SyntaxError: Unexpected token '?'"));
        assertFalse(WebViewCompat.isFatalUiSyntaxError(null, "Uncaught SyntaxError: Unexpected token"));
    }

    @Test
    public void webReaderCompatHintShownOnlyBelowChromium95() {
        String hint84 = WebViewCompat.formatWebReaderCompatHint(84);
        assertTrue(hint84.contains("Chromium v84"));
        assertTrue(hint84.contains("Chromium 95+"));

        String hint94 = WebViewCompat.formatWebReaderCompatHint(94);
        assertTrue(hint94.contains("Chromium v94"));

        assertEquals("", WebViewCompat.formatWebReaderCompatHint(95));
        assertEquals("", WebViewCompat.formatWebReaderCompatHint(114));
        assertEquals("", WebViewCompat.formatWebReaderCompatHint(WebViewCompat.UNKNOWN_CHROMIUM_MAJOR));
    }
}
