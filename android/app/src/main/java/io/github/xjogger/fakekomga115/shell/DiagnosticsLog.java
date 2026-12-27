package io.github.xjogger.fakekomga115.shell;

import android.content.Context;
import android.os.Build;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Date;
import java.util.List;
import java.util.Locale;
import java.util.TimeZone;
import java.util.regex.Pattern;

public final class DiagnosticsLog {
    private static final long MAX_ANDROID_BYTES = 512L * 1024L;
    static final Object LOCK = new Object();

    private static final Pattern RE_URL = Pattern.compile(
            "(?i)\\b(?:https?|socks5h?|content|file|webdavs?|davs?|smb|cifs|ftps?|sftp)://[^\\s\"'<>]+");
    private static final Pattern RE_BEARER = Pattern.compile(
            "(?i)\\b(Bearer|Basic)\\s+[A-Za-z0-9._~+/-]{6,}=*");
    private static final Pattern RE_SECRET = Pattern.compile(
            "(?i)\\b(token|password|passwd|secret|apikey|api_key|cookie|authorization|session)\\s*[:=]\\s*(?!(?:Bearer|Basic)\\s+\\[redacted\\])[^\\s,;'\"&]+");
    private static final Pattern RE_FEEDBACK_CODE = Pattern.compile(
            "(?i)MAFB(?:-[A-Z0-9-]{12,48}|[ \\t._-]*[0-9A-HJKMNP-TV-Z]{24}|(?:[ \\t._-]+[0-9A-HJKMNP-TV-Z]{6}){4})");
    private static final Pattern RE_KOBO_TOKEN = Pattern.compile(
            "(?i)(/kobo/)(?!\\[redacted\\])[^\\s/?#\"'<>]+");
    private static final String IPV4_OCTET = "(?:25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)";
    private static final Pattern RE_PRIVATE_IPV4 = Pattern.compile(
            "(?<![\\d.])(?:10\\." + IPV4_OCTET + "\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + "|172\\.(?:1[6-9]|2\\d|3[01])\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + "|192\\.168\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + "|127\\." + IPV4_OCTET + "\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + "|100\\.(?:6[4-9]|[7-9]\\d|1[01]\\d|12[0-7])\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + "|169\\.254\\." + IPV4_OCTET + "\\." + IPV4_OCTET
                    + ")(?::\\d{1,5})?(?![\\d.])");
    private static final Pattern RE_PRIVATE_IPV6 = Pattern.compile(
            "(?i)\\[(?:(?:fe[89ab][0-9a-f]|f[cd][0-9a-f]{2}):[0-9a-f:.]+|::1)(?:%[a-z0-9_.-]+)?\\](?::\\d{1,5})?"
                    + "|(?i)(?<![0-9a-f:])(?:(?:fe[89ab][0-9a-f]|f[cd][0-9a-f]{2}):[0-9a-f:]+(?:%[a-z0-9_.-]+)?|::1(?![0-9a-f:]))");

    private static final String[] SAFE_ROUTE_PREFIXES = new String[] {
            "/api/v1/", "/api/v2/", "/api/agent/", "/api/maintenance/", "/api/feedback/",
            "/admin/api/", "/opds/", "/kobo/", "/reader/", "/ui/", "/eink/", "/bgm/", "/__android/",
    };
    private static final String[] SAFE_EXACT_ROUTES = new String[] {
            "/health", "/setup", "/login", "/logout", "/verify", "/submit", "/telemetry",
            "/favicon.ico", "/manifest.json", "/admin", "/admin/", "/ui", "/eink",
            "/reader", "/opds", "/kobo", "/api/v1", "/api/v2",
    };
    private static final String[] SENSITIVE_SINGLE_SEG_EXTS = new String[] {
            ".cbz", ".cbr", ".cb7", ".zip", ".rar", ".7z", ".pdf", ".epub",
            ".apk", ".sqlite", ".sqlite3", ".db", ".key", ".pem", ".crt",
    };

    private DiagnosticsLog() {}

    static File dataDir(Context context) {
        return new File(context.getFilesDir(), "library");
    }

    static File diagDir(Context context) {
        return new File(dataDir(context), "diagnostics");
    }

    static void appendDeviceHeader(StringBuilder sb) {
        sb.append("# MangaAlpha Android Diagnostics\n");
        sb.append("androidSdk=").append(Build.VERSION.SDK_INT)
          .append(" release=").append(Build.VERSION.RELEASE)
          .append(" abi=").append(Build.SUPPORTED_ABIS.length > 0 ? Build.SUPPORTED_ABIS[0] : "unknown")
          .append('\n');
    }

    public static String sanitize(String raw) {
        if (raw == null) return "";
        String s = raw.replace('\r', ' ').replace('\n', ' ').trim();
        if (s.isEmpty()) return "";
        s = RE_URL.matcher(s).replaceAll("[redacted-url]");
        s = RE_BEARER.matcher(s).replaceAll("$1 [redacted]");
        s = RE_SECRET.matcher(s).replaceAll("$1=[redacted]");
        s = RE_FEEDBACK_CODE.matcher(s).replaceAll("[redacted-feedback-code]");
        s = RE_KOBO_TOKEN.matcher(s).replaceAll("$1[redacted]");
        s = redactPaths(s);
        s = RE_PRIVATE_IPV6.matcher(s).replaceAll("[redacted-ip]");
        s = RE_PRIVATE_IPV4.matcher(s).replaceAll("[redacted-ip]");
        if (s.length() > 280) s = s.substring(0, 280);
        return s;
    }

    private static boolean isPathBoundaryBefore(char c) {
        return c == ' ' || c == '\t' || c == '=' || c == ':' || c == '"' || c == '\''
                || c == '(' || c == '[' || c == '{' || c == ',' || c == ';' || c == '<' || c == '>';
    }

    private static boolean isPathHardStop(char c) {
        return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '"' || c == '\''
                || c == '<' || c == '>' || c == ',' || c == ';' || c == ':';
    }

    private static boolean isAsciiAlpha(char c) {
        return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z');
    }

    private static boolean isAsciiDigit(char c) {
        return c >= '0' && c <= '9';
    }

    private static boolean containsNonAscii(String s) {
        for (int i = 0; i < s.length(); i++) {
            if (s.charAt(i) >= 0x80) return true;
        }
        return false;
    }

    private static boolean hasLeadingDrivePrefix(String s, int i) {
        return i + 3 <= s.length() && isAsciiAlpha(s.charAt(i)) && s.charAt(i + 1) == ':'
                && (s.charAt(i + 2) == '\\' || s.charAt(i + 2) == '/');
    }

    private static boolean hasLeadingUncPrefix(String s, int i) {
        int len = s.length();
        if (i + 4 <= len && s.charAt(i) == '\\' && s.charAt(i + 1) == '\\') {
            int p = i;
            while (p < len && s.charAt(p) == '\\') p++;
            if (p < len && !isPathHardStop(s.charAt(p))) {
                int nextSep = s.indexOf('\\', p);
                if (nextSep > p && nextSep + 1 < len && !isPathHardStop(s.charAt(nextSep + 1))) {
                    return true;
                }
            }
        }
        if (i + 4 <= len && s.charAt(i) == '/' && s.charAt(i + 1) == '/'
                && !isPathHardStop(s.charAt(i + 2)) && s.charAt(i + 2) != '/') {
            int nextSep = s.indexOf('/', i + 2);
            if (nextSep > i + 2 && nextSep + 1 < len && !isPathHardStop(s.charAt(nextSep + 1))) {
                return true;
            }
        }
        return false;
    }

    private static boolean hasFileLikeExtension(String tok) {
        int end = tok.length();
        while (end > 0) {
            char last = tok.charAt(end - 1);
            if (last == ')' || last == ']' || last == '}' || last == '.') end--;
            else break;
        }
        int dot = tok.lastIndexOf('.', end - 1);
        if (dot <= 0 || dot >= end - 1) return false;
        int extLen = end - dot - 1;
        if (extLen < 2 || extLen > 7 || !isAsciiAlpha(tok.charAt(dot + 1))) return false;
        for (int k = dot + 2; k < end; k++) {
            char c = tok.charAt(k);
            if (!isAsciiAlpha(c) && !isAsciiDigit(c)) return false;
        }
        return true;
    }

    private static boolean hasSensitiveSingleSegExt(String candidate) {
        String lower = candidate.toLowerCase(Locale.US);
        for (String ext : SENSITIVE_SINGLE_SEG_EXTS) {
            if (lower.endsWith(ext)) return true;
        }
        return false;
    }

    private static boolean isKnownExactSingleSegRoute(String candidate) {
        for (String route : SAFE_EXACT_ROUTES) {
            if (route.equals(candidate)) return true;
        }
        return false;
    }

    private static boolean isSafeDiagnosticRoute(String candidate) {
        if (candidate.isEmpty() || candidate.contains("..")
                || candidate.indexOf(' ') >= 0 || candidate.indexOf('\t') >= 0 || candidate.indexOf('\\') >= 0) {
            return false;
        }
        if (containsNonAscii(candidate) || hasSensitiveSingleSegExt(candidate)) return false;
        String cleaned = candidate
                .replace("[redacted-ip]", "x")
                .replace("[redacted-url]", "x")
                .replace("[redacted-path]", "x")
                .replace("[redacted-feedback-code]", "x")
                .replace("[redacted]", "x");
        int slashCount = 0;
        for (int k = 0; k < cleaned.length(); k++) {
            char c = cleaned.charAt(k);
            if (c == '/') slashCount++;
            else if (!isAsciiAlpha(c) && !isAsciiDigit(c) && c != '_' && c != '-' && c != '.' && c != '{' && c != '}') {
                return false;
            }
        }
        if (slashCount == 1) return true;
        for (String pfx : SAFE_ROUTE_PREFIXES) {
            if (candidate.startsWith(pfx)) return true;
        }
        return isKnownExactSingleSegRoute(candidate);
    }

    private static boolean isMimeOrPlatformSlashToken(String tok) {
        int slash = tok.indexOf('/');
        if (slash <= 0 || slash >= tok.length() - 1) return false;
        String head = tok.substring(0, slash).toLowerCase(Locale.US);
        return "image".equals(head) || "application".equals(head) || "text".equals(head)
                || "multipart".equals(head) || "audio".equals(head) || "video".equals(head)
                || "font".equals(head) || "linux".equals(head) || "darwin".equals(head)
                || "windows".equals(head) || "android".equals(head);
    }

    private static int scanPathToken(String s, int start, boolean allowDriveColon) {
        int i = start;
        int len = s.length();
        while (i < len) {
            char c = s.charAt(i);
            if (allowDriveColon && i == start + 1 && c == ':') {
                i++;
                continue;
            }
            if (isPathHardStop(c)) break;
            i++;
        }
        return i;
    }

    private static int countChar(String s, int start, int end, char target) {
        int count = 0;
        for (int i = start; i < end; i++) {
            if (s.charAt(i) == target) count++;
        }
        return count;
    }

    private static int trimUnmatchedPathClosers(String s, int start, int end) {
        while (end > start) {
            char last = s.charAt(end - 1);
            if (last == ')' && countChar(s, start, end, ')') > countChar(s, start, end, '(')) {
                end--;
                continue;
            }
            if (last == ']' && countChar(s, start, end, ']') > countChar(s, start, end, '[')) {
                end--;
                continue;
            }
            if (last == '}' && countChar(s, start, end, '}') > countChar(s, start, end, '{')) {
                end--;
                continue;
            }
            if (last == '.' && (end == s.length() || s.charAt(end) == ' ' || s.charAt(end) == '\t')
                    && end - start > 1) {
                char prev = s.charAt(end - 2);
                if (prev != '.' && prev != '/' && prev != '\\') {
                    end--;
                    continue;
                }
            }
            break;
        }
        return end;
    }

    private static int extendPathEnd(String s, int start, int end, char sep) {
        int len = s.length();
        while (end < len && s.charAt(end) == ' ') {
            int probe = end;
            int extended = -1;
            for (int step = 0; step < 4 && probe < len && s.charAt(probe) == ' '; step++) {
                int tokStart = probe + 1;
                if (tokStart >= len) break;
                if (s.charAt(tokStart) == '/' || s.startsWith("[redacted", tokStart)
                        || hasLeadingDrivePrefix(s, tokStart) || hasLeadingUncPrefix(s, tokStart)) {
                    break;
                }
                int tokEnd = scanPathToken(s, tokStart, false);
                if (tokEnd == tokStart) break;
                String tok = s.substring(tokStart, tokEnd);
                if (tok.indexOf('=') >= 0 && tok.indexOf(sep) < 0) break;
                if (sep == '/' && isMIMEOrPlatformToken(tok)) break;
                if (tok.indexOf(sep) >= 0 || hasFileLikeExtension(tok) || (step == 0 && containsNonAscii(tok))) {
                    extended = tokEnd;
                    break;
                }
                if (tokEnd < len && s.charAt(tokEnd) != ' ') break;
                probe = tokEnd;
            }
            if (extended < 0) break;
            end = extended;
        }
        return trimUnmatchedPathClosers(s, start, end);
    }

    private static boolean isMIMEOrPlatformToken(String tok) {
        return isMimeOrPlatformSlashToken(tok);
    }

    private static String redactPaths(String s) {
        if (s.indexOf('/') < 0 && s.indexOf('\\') < 0) return s;
        StringBuilder out = new StringBuilder(s.length());
        int last = 0;
        int i = 0;
        int len = s.length();
        while (i < len) {
            if (i > 0 && !isPathBoundaryBefore(s.charAt(i - 1))) {
                i++;
                continue;
            }
            if (hasLeadingDrivePrefix(s, i)) {
                char sep = s.charAt(i + 2);
                int tokEnd = scanPathToken(s, i, true);
                if (tokEnd > i + 3) {
                    int end = extendPathEnd(s, i, tokEnd, sep);
                    out.append(s, last, i).append("[redacted-path]");
                    last = end;
                    i = end;
                    continue;
                }
            }
            if (hasLeadingUncPrefix(s, i)) {
                char sep = s.charAt(i);
                int tokEnd = scanPathToken(s, i, false);
                if (tokEnd > i + 3) {
                    int end = extendPathEnd(s, i, tokEnd, sep);
                    out.append(s, last, i).append("[redacted-path]");
                    last = end;
                    i = end;
                    continue;
                }
            }
            if (s.charAt(i) == '/' && i + 1 < len && !isPathHardStop(s.charAt(i + 1)) && s.charAt(i + 1) != '/') {
                int tokEnd = scanPathToken(s, i, false);
                if (tokEnd > i + 1) {
                    int trimmedEnd = trimUnmatchedPathClosers(s, i, tokEnd);
                    String rawTok = s.substring(i, trimmedEnd);
                    if (isKnownExactSingleSegRoute(rawTok)
                            || (countChar(rawTok, 0, rawTok.length(), '/') >= 2 && isSafeDiagnosticRoute(rawTok))) {
                        i = tokEnd;
                        continue;
                    }
                    int end = extendPathEnd(s, i, tokEnd, '/');
                    if (end > i + 1 && !isSafeDiagnosticRoute(s.substring(i, end))) {
                        out.append(s, last, i).append("[redacted-path]");
                        last = end;
                        i = end;
                        continue;
                    }
                }
            }
            i++;
        }
        if (last == 0) return s;
        out.append(s, last, len);
        return out.toString();
    }

    public static void append(Context context, String level, String stage, String action, String code, String detail) {
        if (context == null) return;
        try {
            File dir = diagDir(context);
            if (!dir.exists() && !dir.mkdirs()) return;
            File file = new File(dir, "android-events.jsonl");

            SimpleDateFormat fmt = new SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss.SSS'Z'", Locale.US);
            fmt.setTimeZone(TimeZone.getTimeZone("UTC"));
            JSONObject obj = new JSONObject();
            obj.put("ts", fmt.format(new Date()));
            obj.put("level", level == null ? "info" : level);
            obj.put("component", "android");
            obj.put("stage", stage == null ? "" : stage);
            if (action != null && !action.isEmpty()) obj.put("action", action);
            if (code != null && !code.isEmpty()) obj.put("code", code);
            String clean = sanitize(detail);
            if (!clean.isEmpty()) obj.put("detail", clean);
            byte[] line = (obj.toString() + "\n").getBytes(StandardCharsets.UTF_8);

            synchronized (LOCK) {
                if (file.exists() && file.length() + line.length > MAX_ANDROID_BYTES) {
                    File backup = new File(dir, "android-events.jsonl.1");
                    if (backup.exists()) backup.delete();
                    file.renameTo(backup);
                }
                try (FileOutputStream fos = new FileOutputStream(file, true)) {
                    fos.write(line);
                }
            }
        } catch (Exception ignored) {
            // Never crash the app because of diagnostics I/O.
        }
    }

    public static String buildAndroidExportText(Context context) {
        StringBuilder sb = new StringBuilder();
        appendDeviceHeader(sb);
        File dir = diagDir(context);
        List<String> androidLines = new ArrayList<>();
        readTail(new File(dir, "android-events.jsonl"), androidLines, 300);
        sb.append("\n## Android Native Events (").append(androidLines.size()).append(")\n");
        for (String line : androidLines) {
            sb.append(sanitize(line)).append('\n');
        }
        return sb.toString();
    }

    public static void clearAndroidOnly(Context context) {
        synchronized (LOCK) {
            File dir = diagDir(context);
            String[] names = new String[] { "android-events.jsonl", "android-events.jsonl.1" };
            for (String n : names) {
                File f = new File(dir, n);
                if (f.exists()) f.delete();
            }
        }
    }

    static void readTail(File file, List<String> out, int maxLines) {
        if (file == null || !file.exists()) return;
        List<String> tmp = new ArrayList<>();
        try (BufferedReader br = new BufferedReader(new InputStreamReader(new FileInputStream(file), StandardCharsets.UTF_8))) {
            String line;
            while ((line = br.readLine()) != null) {
                String trimmed = line.trim();
                if (!trimmed.isEmpty()) tmp.add(trimmed);
            }
        } catch (Exception ignored) {
            return;
        }
        int start = Math.max(0, tmp.size() - maxLines);
        for (int i = start; i < tmp.size(); i++) {
            out.add(tmp.get(i));
        }
    }
}
