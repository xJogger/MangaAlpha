package io.github.xjogger.fakekomga115.shell;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class DiagnosticsLogTest {

    @Test
    public void sanitizeRedactsNasAndAndroidPathsIncludingSpacesAndBase64Segments() {
        String nas = DiagnosticsLog.sanitize("open /volume1/Manga Library/My Book.cbz failed");
        assertFalse("NAS path leaked: " + nas, nas.contains("volume1") || nas.contains("Manga Library") || nas.contains("My Book.cbz"));
        assertTrue("expected [redacted-path], got: " + nas, nas.contains("[redacted-path]"));
        assertTrue("non-path suffix must remain, got: " + nas, nas.endsWith("failed"));

        String usb = DiagnosticsLog.sanitize("stat /media/usb0/a b/1.zip: permission denied");
        assertFalse("USB path leaked: " + usb, usb.contains("/media") || usb.contains("usb0") || usb.contains("1.zip"));
        assertTrue("expected [redacted-path], got: " + usb, usb.contains("[redacted-path]"));
        assertTrue(usb.contains("permission denied"));

        String apk = DiagnosticsLog.sanitize("dex /data/app/~~abc==/io.github.xjogger.fakekomga115-xyz/base.apk unreadable");
        assertFalse("Android /data/app path leaked: " + apk, apk.contains("/data/app") || apk.contains("~~abc==") || apk.contains("base.apk"));
        assertTrue("expected [redacted-path], got: " + apk, apk.contains("[redacted-path]"));
        assertTrue(apk.endsWith("unreadable"));

        String home = DiagnosticsLog.sanitize("missing /home/alice/Books/Vol 01.cbz");
        assertFalse(home.contains("/home") || home.contains("alice") || home.contains("Vol 01.cbz"));
        assertEquals("missing [redacted-path]", home);
    }

    @Test
    public void sanitizeRedactsWindowsDriveAndUncSharePaths() {
        String unc = DiagnosticsLog.sanitize("read \\\\NAS-BOX\\Comics\\Vol 01.cbz error");
        assertFalse("UNC path leaked: " + unc, unc.contains("NAS-BOX") || unc.contains("Comics") || unc.contains("Vol 01.cbz"));
        assertEquals("read [redacted-path] error", unc);

        String win = DiagnosticsLog.sanitize("open C:\\Users\\alice\\Comics\\Vol 01.cbz failed");
        assertFalse("Windows path leaked: " + win, win.contains("C:\\") || win.contains("alice") || win.contains("Vol 01.cbz"));
        assertEquals("open [redacted-path] failed", win);
    }

    @Test
    public void sanitizeRedactsPrivateIpv4AndIpv6EndpointsAndExtendedUrlSchemes() {
        String[] ips = new String[] {
                "connect 192.168.1.42:25600 refused",
                "dial 10.0.0.12:8080 timeout",
                "dial 172.16.1.25:25600 timeout",
                "dial 127.0.0.1:25600 reset",
                "dial 100.64.12.34:25600 reset",
                "dial 169.254.1.9 reset",
                "dial [fd00::1]:25600 refused",
                "dial [fc00:1234::abcd]:8080 refused",
                "dial [::1]:25600 refused",
                "dial [fe80::1%wlan0]:25600 refused",
                "peer fd12:3456:789a::1 closed",
                "peer fe80::abcd:1234%eth0 closed",
        };
        for (String sample : ips) {
            String out = DiagnosticsLog.sanitize(sample);
            assertTrue("expected [redacted-ip] for: " + sample + " -> " + out, out.contains("[redacted-ip]"));
            assertFalse("raw IP leaked for: " + sample + " -> " + out,
                    out.contains("192.168.") || out.contains("10.0.0.") || out.contains("172.16.")
                            || out.contains("127.0.0.") || out.contains("100.64.") || out.contains("169.254.")
                            || out.contains("fd00::") || out.contains("fc00:") || out.contains("fe80::")
                            || out.contains("fd12:") || out.contains("::1"));
        }

        String[] urls = new String[] {
                "sync webdav://nas.local/comics failed",
                "sync webdavs://nas.local:8443/comics failed",
                "mount smb://nas.local/share/book.cbz failed",
                "mount cifs://nas.local/share/book.cbz failed",
        };
        for (String sample : urls) {
            String out = DiagnosticsLog.sanitize(sample);
            assertTrue("expected [redacted-url] for: " + sample + " -> " + out, out.contains("[redacted-url]"));
            assertFalse("raw URL leaked: " + out, out.contains("nas.local"));
        }
    }

    @Test
    public void sanitizeRedactsAuthHeadersKoboTokensAndPreservesSafeDiagnosticText() {
        String bearer = DiagnosticsLog.sanitize("Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig");
        assertFalse("Bearer token leaked: " + bearer, bearer.contains("eyJhbGci") || bearer.contains("payload"));
        assertTrue("expected Bearer [redacted], got: " + bearer, bearer.contains("Bearer [redacted]"));

        String basic = DiagnosticsLog.sanitize("Authorization: Basic dXNlcjpwYXNzd29yZA==");
        assertFalse("Basic credential leaked: " + basic, basic.contains("dXNlcj"));
        assertTrue("expected Basic [redacted], got: " + basic, basic.contains("Basic [redacted]"));

        String kobo = DiagnosticsLog.sanitize("GET /kobo/0123456789abcdef0123456789abcdef/v1/library/sync -> 200");
        assertFalse("Kobo token leaked: " + kobo, kobo.contains("0123456789abcdef"));
        assertEquals("GET /kobo/[redacted]/v1/library/sync -> 200", kobo);

        // Normal error codes, safe API routes, and ISO timestamps must NOT be falsely redacted.
        String safe = "HTTP 503 Service Unavailable at 2026-12-27T12:00:00.000Z on GET /api/v1/series/123";
        assertEquals(safe, DiagnosticsLog.sanitize(safe));
    }
}
