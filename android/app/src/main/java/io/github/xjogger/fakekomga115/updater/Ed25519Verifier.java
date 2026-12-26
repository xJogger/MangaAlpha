// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.updater;

import android.util.JsonReader;
import android.util.JsonToken;

import java.io.IOException;
import java.io.StringReader;
import java.math.BigInteger;
import java.nio.ByteBuffer;
import java.nio.charset.CharacterCodingException;
import java.nio.charset.CharsetDecoder;
import java.nio.charset.CodingErrorAction;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.regex.Pattern;

/**
 * Pure Java (API 23+ / minSdk 23 safe, zero external dependencies) strict RFC 8032 Ed25519
 * verifier and signed release manifest validator for MangaAlpha Android self-updates.
 *
 * <p>Deliberately avoids {@code Signature.getInstance("Ed25519")} (API 33+) and
 * {@code java.util.Base64} (API 26+) so both standard and e-ink (minSdk 23) flavors share
 * identical offline verification behavior with zero third-party crypto bloat.
 */
public final class Ed25519Verifier {
    public static final String PRODUCTION_KEY_ID = "ma-rel-2026-01";
    public static final String PRODUCTION_PUBLIC_KEY_HEX =
            "0df87567b3446ab2f4f424d2bcc30b67f34a53cd1802f513b7f69f1b29be9ac1";

    public static final String CANONICAL_DOMAIN = "mangaalpha-release-sig-v1";
    public static final String TEXT_ENVELOPE_HEADER = "MA-REL-SIG-V1";
    public static final String DEFAULT_REPO = "xJogger/MangaAlpha";
    public static final String KOPLUGIN_REPO = "xJogger/mangaalpha.koplugin";
    public static final String EXPECTED_SIGNED_FILE = "SHA256SUMS";

    public static final int PUBLIC_KEY_BYTES = 32;
    public static final int SIGNATURE_BYTES = 64;
    public static final int MAX_ENVELOPE_BYTES = 4 * 1024;
    public static final int MAX_MANIFEST_BYTES = 512 * 1024;
    public static final long MAX_MIRROR_ASSET_BYTES = 167_772_160L; // 160 MiB (DL-1)

    // Curve25519 / Ed25519 domain parameters (RFC 8032 §5.1).
    private static final BigInteger P = new BigInteger(
            "7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffed", 16);
    private static final BigInteger L = new BigInteger(
            "1000000000000000000000000000000014def9dea2f79cd65812631a5cf5d3ed", 16);
    private static final BigInteger ZERO = BigInteger.ZERO;
    private static final BigInteger ONE = BigInteger.ONE;
    private static final BigInteger TWO = BigInteger.valueOf(2);
    private static final BigInteger D = BigInteger.valueOf(-121665)
            .multiply(BigInteger.valueOf(121666).modInverse(P))
            .mod(P);
    private static final BigInteger TWO_D = D.shiftLeft(1).mod(P);
    private static final BigInteger SQRT_M1 = TWO.modPow(P.subtract(ONE).shiftRight(2), P);
    private static final BigInteger P_PLUS_3_DIV_8 = P.add(BigInteger.valueOf(3)).shiftRight(3);

    private static final BigInteger BX = new BigInteger(
            "15112221349535400772501151409588531511454012693041857206046113283949847762202");
    private static final BigInteger BY = new BigInteger(
            "46316835694926478169428394003475163141307993866256225615783033603165251855960");
    private static final Point IDENTITY = new Point(ZERO, ONE, ONE, ZERO);
    private static final Point BASE_POINT = new Point(BX, BY, ONE, BX.multiply(BY).mod(P));

    private static final Pattern HEX_64 = Pattern.compile("^[0-9a-f]{64}$");
    private static final Pattern HEX_128_ANY_CASE = Pattern.compile("^[0-9a-fA-F]{128}$");
    private static final Pattern CANONICAL_TAG =
            Pattern.compile("^v(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)$");
    private static final Pattern KEY_ID_PATTERN =
            Pattern.compile("^[A-Za-z0-9][A-Za-z0-9._-]{1,63}$");
    private static final Pattern OFFICIAL_APK_ASSET =
            Pattern.compile("^mangaalpha-(?:arm64|eink)\\.apk$");

    private static final Set<String> ALLOWED_REPOS = Collections.unmodifiableSet(new HashSet<>(
            Arrays.asList(DEFAULT_REPO, KOPLUGIN_REPO)));

    private static final List<String> FORBIDDEN_MIRROR_EXTENSIONS = Collections.unmodifiableList(
            Arrays.asList(".db", ".sqlite", ".sqlite3", ".zst", ".7z"));
    private static final List<String> FORBIDDEN_MIRROR_SUBSTRINGS = Collections.unmodifiableList(
            Arrays.asList("ehtag", "gallery", "bangumi-archive"));

    private static final Map<String, List<Pattern>> ALLOWED_ASSET_PATTERNS;
    static {
        Map<String, List<Pattern>> patterns = new HashMap<>();
        patterns.put(DEFAULT_REPO, Collections.unmodifiableList(Arrays.asList(
                Pattern.compile("^mangaalpha_v(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)_(?:linux|darwin)_(?:amd64|arm64)\\.tar\\.gz$"),
                Pattern.compile("^mangaalpha_v(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)_windows_(?:amd64|arm64)\\.zip$"),
                OFFICIAL_APK_ASSET,
                Pattern.compile("^SHA256SUMS$"),
                Pattern.compile("^SHA256SUMS\\.sig$")
        )));
        patterns.put(KOPLUGIN_REPO, Collections.unmodifiableList(Arrays.asList(
                Pattern.compile("^mangaalpha\\.koplugin(?:-v(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*)\\.(?:0|[1-9][0-9]*))?\\.zip$"),
                Pattern.compile("^SHA256SUMS$"),
                Pattern.compile("^SHA256SUMS\\.sig$")
        )));
        ALLOWED_ASSET_PATTERNS = Collections.unmodifiableMap(patterns);
    }

    // All 8 canonical low-order torsion points on Ed25519 (order 1, 2, 4, 8) per schema_manifest.json.
    private static final Set<String> FORBIDDEN_LOW_ORDER_POINTS_HEX = Collections.unmodifiableSet(
            new HashSet<>(Arrays.asList(
                    "0100000000000000000000000000000000000000000000000000000000000000",
                    "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
                    "0000000000000000000000000000000000000000000000000000000000000000",
                    "0000000000000000000000000000000000000000000000000000000000000080",
                    "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
                    "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa",
                    "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
                    "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85"
            )));

    private static final Map<String, String> PRODUCTION_PUBLIC_KEYS;
    static {
        Map<String, String> keys = new LinkedHashMap<>();
        keys.put(PRODUCTION_KEY_ID, PRODUCTION_PUBLIC_KEY_HEX);
        PRODUCTION_PUBLIC_KEYS = Collections.unmodifiableMap(keys);
    }

    private static final int[] BASE64_DECODE = new int[128];
    static {
        Arrays.fill(BASE64_DECODE, -1);
        for (int i = 'A'; i <= 'Z'; i++) BASE64_DECODE[i] = i - 'A';
        for (int i = 'a'; i <= 'z'; i++) BASE64_DECODE[i] = 26 + (i - 'a');
        for (int i = '0'; i <= '9'; i++) BASE64_DECODE[i] = 52 + (i - '0');
        BASE64_DECODE['+'] = 62;
        BASE64_DECODE['/'] = 63;
    }

    /**
     * Structured fail-closed verification error carrying a machine-readable reason code
     * aligned with {@code tests/contracts/release_signing/schema_manifest.json}.
     */
    public static final class VerificationException extends IOException {
        public final String reason;

        public VerificationException(String reason, String message) {
            super(message);
            this.reason = reason;
        }

        public VerificationException(String reason, String message, Throwable cause) {
            super(message, cause);
            this.reason = reason;
        }
    }

    /** Parsed detached signature envelope (either MA-REL-SIG-V1 text or mangaalpha-release-sig-v1 JSON). */
    public static final class SignatureEnvelope {
        public final String format;
        public final String keyId;
        public final String repo;
        public final String tag;
        public final String file;
        public final String sha256Hex;
        public final byte[] signatureBytes;

        SignatureEnvelope(
                String format,
                String keyId,
                String repo,
                String tag,
                String file,
                String sha256Hex,
                byte[] signatureBytes
        ) {
            this.format = format;
            this.keyId = keyId;
            this.repo = repo;
            this.tag = tag;
            this.file = file;
            this.sha256Hex = sha256Hex;
            this.signatureBytes = signatureBytes.clone();
        }
    }

    /** Extended twisted Edwards point (X : Y : Z : T) with x=X/Z, y=Y/Z, x*y=T/Z. */
    private static final class Point {
        final BigInteger x;
        final BigInteger y;
        final BigInteger z;
        final BigInteger t;

        Point(BigInteger x, BigInteger y, BigInteger z, BigInteger t) {
            this.x = x;
            this.y = y;
            this.z = z;
            this.t = t;
        }
    }

    private Ed25519Verifier() {}

    public static Map<String, String> productionPublicKeys() {
        return PRODUCTION_PUBLIC_KEYS;
    }

    public static boolean hasTrustedProductionKeys() {
        if (PRODUCTION_PUBLIC_KEYS.isEmpty()) return false;
        for (Map.Entry<String, String> entry : PRODUCTION_PUBLIC_KEYS.entrySet()) {
            if (entry.getKey() == null || entry.getKey().trim().isEmpty()) return false;
            if (!isValidTrustedPublicKeyHex(entry.getValue())) return false;
        }
        return true;
    }

    static boolean isValidTrustedPublicKeyHex(String pubKeyHex) {
        if (pubKeyHex == null || !HEX_64.matcher(pubKeyHex.toLowerCase(Locale.ROOT)).matches()) {
            return false;
        }
        try {
            byte[] pub = decodeHex(pubKeyHex);
            decodePointStrict(pub, false);
            return true;
        } catch (VerificationException ignored) {
            return false;
        }
    }

    public static boolean isAllowedOfficialApkAsset(String assetName) {
        if (assetName == null || !OFFICIAL_APK_ASSET.matcher(assetName).matches()) {
            return false;
        }
        return validateMirrorAssetPolicy(DEFAULT_REPO, assetName, 1L) == null;
    }

    public static boolean isAllowedMirrorAssetName(String repo, String assetName) {
        return validateMirrorAssetPolicy(repo, assetName, 1L) == null;
    }

    /**
     * Validates an asset against the DL-1 mirror policy in {@code schema_manifest.json}.
     * Returns {@code null} when allowed, or a non-empty rejection reason string when denied.
     */
    public static String validateMirrorAssetPolicy(String repo, String assetName, long sizeBytes) {
        if (sizeBytes <= 0L || sizeBytes > MAX_MIRROR_ASSET_BYTES) {
            return "exceeds_160mib_limit";
        }
        if (assetName == null || assetName.isEmpty()
                || ".".equals(assetName)
                || assetName.contains("..")
                || assetName.indexOf('/') >= 0
                || assetName.indexOf('\\') >= 0
                || assetName.indexOf('\0') >= 0) {
            return "path_traversal";
        }
        String lower = assetName.toLowerCase(Locale.ROOT);
        for (String ext : FORBIDDEN_MIRROR_EXTENSIONS) {
            if (lower.endsWith(ext)) {
                return "forbidden_extension_or_community_db";
            }
        }
        for (String sub : FORBIDDEN_MIRROR_SUBSTRINGS) {
            if (lower.contains(sub)) {
                return "forbidden_community_db_substring";
            }
        }
        List<Pattern> patterns = repo == null ? null : ALLOWED_ASSET_PATTERNS.get(repo);
        if (patterns == null) {
            return "disallowed_repo";
        }
        for (Pattern pattern : patterns) {
            if (pattern.matcher(assetName).matches()) {
                return null;
            }
        }
        return "asset_not_allowed";
    }

    /**
     * Builds the domain-separated canonical preimage frozen in
     * {@code tests/contracts/release_signing/schema_manifest.json}.
     */
    public static byte[] buildCanonicalPreimage(String repo, String tag, byte[] rawSumsBytes)
            throws VerificationException {
        if (repo == null || !ALLOWED_REPOS.contains(repo)) {
            throw new VerificationException("disallowed_repo", "不允许的发布仓库");
        }
        if (tag == null || !CANONICAL_TAG.matcher(tag).matches()) {
            throw new VerificationException("invalid_tag", "发布版本号格式无效");
        }
        if (rawSumsBytes == null || rawSumsBytes.length == 0) {
            throw new VerificationException("malformed_sums_line", "SHA256SUMS 内容为空");
        }
        if (rawSumsBytes.length > MAX_MANIFEST_BYTES) {
            throw new VerificationException("manifest_too_large", "SHA256SUMS 超过大小限制");
        }
        String sumsDigest = sha256Hex(rawSumsBytes);
        String payload = CANONICAL_DOMAIN
                + "\nrepo=" + repo
                + "\ntag=" + tag
                + "\nsha256sums_sha256=" + sumsDigest
                + "\n";
        return payload.getBytes(StandardCharsets.UTF_8);
    }

    /**
     * Verifies {@code SHA256SUMS} + detached {@code SHA256SUMS.sig} against the compiled-in
     * production Ed25519 trust ring and returns the verified lowercase 64-hex SHA-256 of
     * {@code targetAsset}.
     */
    public static String verifyReleaseManifest(
            byte[] rawSumsBytes,
            byte[] rawSigEnvelopeBytes,
            String expectedRepo,
            String expectedTag,
            String targetAsset
    ) throws VerificationException {
        return verifyReleaseManifestWithKeys(
                rawSumsBytes,
                rawSigEnvelopeBytes,
                expectedRepo,
                expectedTag,
                targetAsset,
                PRODUCTION_PUBLIC_KEYS
        );
    }

    static String verifyReleaseManifestWithKeys(
            byte[] rawSumsBytes,
            byte[] rawSigEnvelopeBytes,
            String expectedRepo,
            String expectedTag,
            String targetAsset,
            Map<String, String> trustedKeys
    ) throws VerificationException {
        if (trustedKeys == null || trustedKeys.isEmpty()) {
            throw new VerificationException("unknown_key_id", "未配置可信发布签名公钥");
        }
        if (expectedRepo == null || !ALLOWED_REPOS.contains(expectedRepo)) {
            throw new VerificationException("disallowed_repo", "不允许的发布仓库");
        }
        if (expectedTag == null || !CANONICAL_TAG.matcher(expectedTag).matches()) {
            throw new VerificationException("invalid_tag", "发布版本号格式无效");
        }
        if (rawSumsBytes == null || rawSumsBytes.length == 0) {
            throw new VerificationException("malformed_sums_line", "SHA256SUMS 内容为空");
        }
        if (rawSumsBytes.length > MAX_MANIFEST_BYTES) {
            throw new VerificationException("manifest_too_large", "SHA256SUMS 超过大小限制");
        }

        SignatureEnvelope envelope = parseSignatureEnvelope(rawSigEnvelopeBytes);
        String pubKeyHex = trustedKeys.get(envelope.keyId);
        if (pubKeyHex == null || pubKeyHex.trim().isEmpty()) {
            throw new VerificationException("unknown_key_id", "未知的发布签名密钥标识");
        }
        if (!expectedRepo.equals(envelope.repo)) {
            throw new VerificationException("repo_mismatch", "签名信封仓库与目标仓库不匹配");
        }
        if (!expectedTag.equals(envelope.tag)) {
            throw new VerificationException("tag_mismatch", "签名信封版本与目标版本不匹配");
        }
        if (!EXPECTED_SIGNED_FILE.equals(envelope.file)) {
            throw new VerificationException("file_mismatch", "签名信封目标文件不是 SHA256SUMS");
        }

        String actualSumsSha256 = sha256Hex(rawSumsBytes);
        if (!MessageDigest.isEqual(
                actualSumsSha256.getBytes(StandardCharsets.US_ASCII),
                envelope.sha256Hex.getBytes(StandardCharsets.US_ASCII))) {
            throw new VerificationException("sha256_mismatch", "SHA256SUMS 摘要与签名信封不匹配");
        }

        byte[] pubKeyBytes = decodeHexChecked(pubKeyHex, PUBLIC_KEY_BYTES, "malformed_public_key_length");
        byte[] preimage = buildCanonicalPreimage(expectedRepo, expectedTag, rawSumsBytes);
        verifyStrict(pubKeyBytes, preimage, envelope.signatureBytes);

        return parseStrictSha256Sums(rawSumsBytes, targetAsset);
    }

    /**
     * Direct vector verification helper used by golden-vector tests to verify raw hex public key
     * and raw hex 64-byte signature against the canonical preimage and strict SHA256SUMS parser.
     */
    static String verifyRawSignatureVector(
            String repo,
            String tag,
            String rawSums,
            String targetAsset,
            String publicKeyHex,
            String signatureHex
    ) throws VerificationException {
        if (repo == null || !ALLOWED_REPOS.contains(repo)) {
            throw new VerificationException("disallowed_repo", "不允许的发布仓库");
        }
        if (tag == null || !CANONICAL_TAG.matcher(tag).matches()) {
            throw new VerificationException("invalid_tag", "发布版本号格式无效");
        }
        byte[] pubBytes = decodeHexChecked(publicKeyHex, PUBLIC_KEY_BYTES, "malformed_public_key_length");
        byte[] sigBytes = decodeHexChecked(signatureHex, SIGNATURE_BYTES, "malformed_signature_length");
        byte[] sumsBytes = rawSums == null ? new byte[0] : rawSums.getBytes(StandardCharsets.UTF_8);
        byte[] preimage = buildCanonicalPreimage(repo, tag, sumsBytes);
        verifyStrict(pubBytes, preimage, sigBytes);
        return parseStrictSha256Sums(rawSums, targetAsset);
    }

    /**
     * Parses a detached {@code SHA256SUMS.sig} envelope. Supports both the {@code MA-REL-SIG-V1}
     * colon-delimited text envelope (matching Go {@code internal/releasesig/releasesig.go}) and
     * the {@code mangaalpha-release-sig-v1} JSON envelope while strictly rejecting invalid UTF-8,
     * unknown keys, duplicate keys, trailing JSON payloads, malformed fields, and oversize inputs.
     */
    public static SignatureEnvelope parseSignatureEnvelope(byte[] rawBytes) throws VerificationException {
        if (rawBytes == null || rawBytes.length == 0 || rawBytes.length > MAX_ENVELOPE_BYTES) {
            throw new VerificationException("envelope_invalid", "签名信封为空或超过大小限制");
        }
        String text = decodeStrictUtf8(rawBytes, "envelope_invalid", "签名信封包含非法 UTF-8 字节");
        if (text.indexOf('\0') >= 0 || text.startsWith("\uFEFF")) {
            throw new VerificationException("envelope_invalid", "签名信封包含非法控制字符");
        }
        String trimmed = text.trim();
        if (trimmed.isEmpty()) {
            throw new VerificationException("envelope_invalid", "签名信封为空");
        }
        if (trimmed.startsWith("{")) {
            return parseJsonEnvelope(trimmed);
        }
        return parseTextEnvelope(text);
    }

    private static SignatureEnvelope parseTextEnvelope(String rawText) throws VerificationException {
        String normalized = rawText.replace("\r\n", "\n");
        if (normalized.indexOf('\r') >= 0) {
            throw new VerificationException("envelope_invalid", "签名信封换行符格式无效");
        }
        String[] lines = normalized.split("\n", -1);
        int end = lines.length;
        while (end > 0 && lines[end - 1].trim().isEmpty()) {
            end--;
        }
        if (end < 2 || !TEXT_ENVELOPE_HEADER.equals(lines[0].trim())) {
            throw new VerificationException("envelope_invalid", "签名信封头标识无效");
        }

        String keyId = null;
        String repo = null;
        String tag = null;
        String file = null;
        String sha256Hex = null;
        String sigEncoded = null;
        Set<String> seen = new HashSet<>();

        for (int i = 1; i < end; i++) {
            String line = lines[i];
            if (line.trim().isEmpty()) {
                throw new VerificationException("envelope_invalid", "签名信封包含非法空行分段");
            }
            int colon = line.indexOf(':');
            if (colon <= 0) {
                throw new VerificationException("envelope_invalid", "签名信封键值对格式无效");
            }
            String key = line.substring(0, colon).trim();
            String val = line.substring(colon + 1).trim();
            if (key.isEmpty() || val.isEmpty() || containsControlChar(val)) {
                throw new VerificationException("envelope_invalid", "签名信封字段值无效");
            }
            if (!seen.add(key)) {
                throw new VerificationException("envelope_invalid", "签名信封包含重复字段: " + key);
            }

            switch (key) {
                case "KeyID":
                    keyId = val;
                    break;
                case "Repo":
                    repo = val;
                    break;
                case "Tag":
                    tag = val;
                    break;
                case "File":
                    file = val;
                    break;
                case "SHA256":
                    sha256Hex = val;
                    break;
                case "Sig":
                    sigEncoded = val;
                    break;
                case "SignedAt":
                    break;
                default:
                    throw new VerificationException("envelope_invalid", "签名信封包含未知字段: " + key);
            }
        }

        if (repo == null) {
            repo = DEFAULT_REPO;
        }
        return finalizeParsedEnvelope(TEXT_ENVELOPE_HEADER, keyId, repo, tag, file, sha256Hex, sigEncoded);
    }

    private static SignatureEnvelope parseJsonEnvelope(String trimmedJson) throws VerificationException {
        String schema = null;
        String keyId = null;
        String repo = null;
        String tag = null;
        String file = EXPECTED_SIGNED_FILE;
        String sha256Hex = null;
        String sigEncoded = null;
        Set<String> seen = new HashSet<>();

        try (JsonReader reader = new JsonReader(new StringReader(trimmedJson))) {
            reader.setLenient(false);
            if (reader.peek() != JsonToken.BEGIN_OBJECT) {
                throw new VerificationException("envelope_invalid", "JSON 签名信封必须为对象");
            }
            reader.beginObject();
            while (reader.hasNext()) {
                String key = reader.nextName();
                if (!seen.add(key)) {
                    throw new VerificationException("envelope_invalid", "JSON 签名信封包含重复字段: " + key);
                }
                if (reader.peek() != JsonToken.STRING) {
                    throw new VerificationException("envelope_invalid", "JSON 签名信封字段必须为字符串: " + key);
                }
                String val = reader.nextString().trim();
                if (val.isEmpty() || containsControlChar(val)) {
                    throw new VerificationException("envelope_invalid", "JSON 签名信封字段为空或非法: " + key);
                }
                switch (key) {
                    case "schema":
                        schema = val;
                        break;
                    case "repo":
                        repo = val;
                        break;
                    case "tag":
                        tag = val;
                        break;
                    case "keyId":
                        keyId = val;
                        break;
                    case "signedAt":
                        break;
                    case "file":
                        file = val;
                        break;
                    case "sha256sumsSha256":
                        sha256Hex = val;
                        break;
                    case "signature":
                        sigEncoded = val;
                        break;
                    default:
                        throw new VerificationException("envelope_invalid", "JSON 签名信封包含未知字段: " + key);
                }
            }
            reader.endObject();
            if (reader.peek() != JsonToken.END_DOCUMENT) {
                throw new VerificationException("envelope_invalid", "JSON 签名信封包含尾随冗余数据");
            }
        } catch (VerificationException e) {
            throw e;
        } catch (IOException | IllegalStateException e) {
            throw new VerificationException("envelope_invalid", "JSON 签名信封解析失败", e);
        }

        if (!CANONICAL_DOMAIN.equals(schema)) {
            throw new VerificationException("envelope_invalid", "JSON 签名信封 schema 无效");
        }
        return finalizeParsedEnvelope(CANONICAL_DOMAIN, keyId, repo, tag, file, sha256Hex, sigEncoded);
    }

    private static SignatureEnvelope finalizeParsedEnvelope(
            String format,
            String keyId,
            String repo,
            String tag,
            String file,
            String sha256Hex,
            String sigEncoded
    ) throws VerificationException {
        if (keyId == null || !KEY_ID_PATTERN.matcher(keyId).matches()) {
            throw new VerificationException("envelope_invalid", "签名信封 KeyID 格式无效");
        }
        if (repo == null) {
            throw new VerificationException("envelope_invalid", "签名信封缺少 Repo 字段");
        }
        if (!ALLOWED_REPOS.contains(repo)) {
            throw new VerificationException("disallowed_repo", "签名信封仓库不在白名单内");
        }
        if (tag == null) {
            throw new VerificationException("envelope_invalid", "签名信封缺少 Tag 字段");
        }
        if (!CANONICAL_TAG.matcher(tag).matches()) {
            throw new VerificationException("invalid_tag", "签名信封版本号格式无效");
        }
        if (file == null) {
            throw new VerificationException("envelope_invalid", "签名信封缺少 File 字段");
        }
        if (!EXPECTED_SIGNED_FILE.equals(file)) {
            throw new VerificationException("file_mismatch", "签名信封文件字段必须为 SHA256SUMS");
        }
        if (sha256Hex == null) {
            throw new VerificationException("envelope_invalid", "签名信封缺少 SHA256 字段");
        }
        String lowerSha = sha256Hex.toLowerCase(Locale.ROOT);
        if (!HEX_64.matcher(lowerSha).matches()) {
            throw new VerificationException("envelope_invalid", "签名信封 SHA256 字段格式无效");
        }
        if (sigEncoded == null) {
            throw new VerificationException("envelope_invalid", "签名信封缺少 Sig 字段");
        }
        byte[] sigBytes = decodeSignatureBytes(sigEncoded);
        return new SignatureEnvelope(format, keyId, repo, tag, file, lowerSha, sigBytes);
    }

    private static String decodeStrictUtf8(byte[] rawBytes, String rejectReason, String message)
            throws VerificationException {
        CharsetDecoder decoder = StandardCharsets.UTF_8.newDecoder()
                .onMalformedInput(CodingErrorAction.REPORT)
                .onUnmappableCharacter(CodingErrorAction.REPORT);
        try {
            return decoder.decode(ByteBuffer.wrap(rawBytes)).toString();
        } catch (CharacterCodingException e) {
            throw new VerificationException(rejectReason, message, e);
        }
    }

    private static boolean containsControlChar(String s) {
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c < 0x20 || c == 0x7f) return true;
        }
        return false;
    }

    /**
     * Strictly parses raw {@code SHA256SUMS} bytes, enforcing the 512 KiB manifest cap, strict
     * UTF-8 decoding (no U+FFFD replacement), NUL rejection, and strict asset entry validation.
     */
    public static String parseStrictSha256Sums(byte[] rawSumsBytes, String targetAsset)
            throws VerificationException {
        if (rawSumsBytes == null || rawSumsBytes.length == 0) {
            throw new VerificationException("malformed_sums_line", "SHA256SUMS 内容为空");
        }
        if (rawSumsBytes.length > MAX_MANIFEST_BYTES) {
            throw new VerificationException("manifest_too_large", "SHA256SUMS 超过大小限制");
        }
        String decoded = decodeStrictUtf8(rawSumsBytes, "malformed_sums_line", "SHA256SUMS 包含非法 UTF-8 字节");
        return parseStrictSha256Sums(decoded, targetAsset);
    }

    /**
     * Strictly parses a {@code SHA256SUMS} manifest and returns the lowercase 64-hex SHA-256
     * digest for {@code targetAsset}. Rejects oversize manifests, NUL bytes, path traversal,
     * malformed lines, malformed digests, and duplicate asset entries.
     */
    public static String parseStrictSha256Sums(String rawSums, String targetAsset)
            throws VerificationException {
        if (targetAsset == null || targetAsset.isEmpty()
                || ".".equals(targetAsset)
                || targetAsset.contains("..")
                || targetAsset.indexOf('/') >= 0
                || targetAsset.indexOf('\\') >= 0
                || targetAsset.indexOf('\0') >= 0) {
            throw new VerificationException("path_traversal", "目标资产文件名非法");
        }
        if (rawSums == null || rawSums.trim().isEmpty()) {
            throw new VerificationException("malformed_sums_line", "SHA256SUMS 内容为空");
        }
        if (rawSums.indexOf('\0') >= 0) {
            throw new VerificationException("malformed_sums_line", "SHA256SUMS 包含非法控制字符");
        }
        if (rawSums.getBytes(StandardCharsets.UTF_8).length > MAX_MANIFEST_BYTES) {
            throw new VerificationException("manifest_too_large", "SHA256SUMS 超过大小限制");
        }

        Map<String, String> entries = new HashMap<>();
        String normalized = rawSums.replace("\r\n", "\n");
        String[] lines = normalized.split("\n", -1);
        for (String line : lines) {
            String trimmed = line.trim();
            if (trimmed.isEmpty()) continue;
            String[] fields = trimmed.split("[ \\t]+");
            if (fields.length != 2) {
                throw new VerificationException("malformed_sums_line", "SHA256SUMS 行格式无效");
            }
            String digest = fields[0].toLowerCase(Locale.ROOT);
            if (!HEX_64.matcher(digest).matches()) {
                throw new VerificationException("malformed_sums_digest", "SHA256SUMS 摘要格式无效");
            }
            String name = fields[1];
            if (name.startsWith("*")) {
                name = name.substring(1);
            }
            if (name.isEmpty()
                    || ".".equals(name)
                    || name.contains("..")
                    || name.indexOf('/') >= 0
                    || name.indexOf('\\') >= 0
                    || name.indexOf('\0') >= 0) {
                throw new VerificationException("path_traversal", "SHA256SUMS 包含非法路径名");
            }
            if (entries.containsKey(name)) {
                throw new VerificationException("duplicate_conflicting_asset", "SHA256SUMS 包含重复的资产条目");
            }
            entries.put(name, digest);
        }

        String digest = entries.get(targetAsset);
        if (digest == null) {
            throw new VerificationException("asset_not_found", "SHA256SUMS 缺少安装包（" + targetAsset + "）校验值");
        }
        return digest;
    }

    /**
     * Boolean convenience wrapper around {@link #verifyStrict(byte[], byte[], byte[])}.
     */
    public static boolean verify(byte[] publicKey, byte[] message, byte[] signature) {
        try {
            verifyStrict(publicKey, message, signature);
            return true;
        } catch (VerificationException ignored) {
            return false;
        }
    }

    /**
     * Strict RFC 8032 / Wycheproof-hardened Ed25519 signature verification using pure
     * {@link BigInteger} arithmetic and {@code SHA-512}.
     *
     * <p>Enforces:
     * <ul>
     *   <li>Exact 32-byte public key and 64-byte signature lengths</li>
     *   <li>Canonical point coordinates ({@code y < p}) for both public key {@code A} and {@code R}</li>
     *   <li>Rejection of RFC 8032 §5.1.3 non-canonical negative-zero {@code x == 0 && xSign == 1}</li>
     *   <li>Rejection of all 8 low-order torsion points (explicit list + {@code 8*P == O}) for both {@code A} and {@code R}</li>
     *   <li>Strict non-malleability ({@code 0 <= S < L})</li>
     *   <li>Exact un-cofactored curve equation {@code S*B == R + k*A}</li>
     * </ul>
     */
    public static void verifyStrict(byte[] publicKey, byte[] message, byte[] signature)
            throws VerificationException {
        if (publicKey == null || publicKey.length != PUBLIC_KEY_BYTES) {
            throw new VerificationException("malformed_public_key_length", "Ed25519 公钥长度无效");
        }
        Point pointA = decodePointStrict(publicKey, false);

        if (signature == null || signature.length != SIGNATURE_BYTES) {
            throw new VerificationException("malformed_signature_length", "Ed25519 签名长度无效");
        }
        byte[] rBytes = Arrays.copyOfRange(signature, 0, 32);
        byte[] sBytes = Arrays.copyOfRange(signature, 32, 64);

        Point pointR = decodePointStrict(rBytes, true);

        BigInteger scalarS = leBytesToBigInteger(sBytes);
        if (scalarS.compareTo(L) >= 0) {
            throw new VerificationException("malleable_s_ge_l", "Ed25519 签名标量 S >= L（可延展签名）");
        }

        byte[] msg = message == null ? new byte[0] : message;
        byte[] digest = sha512Concat(rBytes, publicKey, msg);
        BigInteger scalarK = leBytesToBigInteger(digest).mod(L);

        Point lhs = scalarMult(BASE_POINT, scalarS);
        Point rhs = addPoints(pointR, scalarMult(pointA, scalarK));
        if (!pointsEqual(lhs, rhs)) {
            throw new VerificationException("signature_invalid", "Ed25519 签名校验失败");
        }
    }

    private static Point decodePointStrict(byte[] encoded, boolean isSignatureR)
            throws VerificationException {
        if (encoded == null || encoded.length != 32) {
            throw new VerificationException(
                    isSignatureR ? "malformed_signature_length" : "malformed_public_key_length",
                    "点编码长度无效");
        }
        int xSign = (encoded[31] & 0x80) != 0 ? 1 : 0;
        byte[] yLittle = encoded.clone();
        yLittle[31] &= 0x7f;
        BigInteger y = leBytesToBigInteger(yLittle);
        if (y.compareTo(P) >= 0) {
            throw new VerificationException("non_canonical_point_y_ge_p", "非规范曲线点坐标 y >= p");
        }

        // Compute x^2 = (y^2 - 1) / (d*y^2 + 1) mod p.
        BigInteger y2 = y.multiply(y).mod(P);
        BigInteger u = y2.subtract(ONE).mod(P);
        BigInteger v = D.multiply(y2).add(ONE).mod(P);
        if (v.signum() == 0) {
            throw new VerificationException("signature_invalid", "无效曲线点分母");
        }
        BigInteger x2 = u.multiply(v.modInverse(P)).mod(P);

        BigInteger x;
        if (x2.signum() == 0) {
            // RFC 8032 §5.1.3: x == 0 with sign bit == 1 is a non-canonical encoding of zero.
            if (xSign == 1) {
                throw new VerificationException(
                        "non_canonical_negative_zero_x", "非规范负零 x 曲线点编码");
            }
            x = ZERO;
        } else {
            x = x2.modPow(P_PLUS_3_DIV_8, P);
            if (x.multiply(x).mod(P).compareTo(x2) != 0) {
                x = x.multiply(SQRT_M1).mod(P);
                if (x.multiply(x).mod(P).compareTo(x2) != 0) {
                    throw new VerificationException("signature_invalid", "曲线点不在 Ed25519 曲线上");
                }
            }
            if (x.testBit(0) != (xSign == 1)) {
                x = P.subtract(x);
            }
        }

        // Defensive curve equation check: (-x^2 + y^2) mod p == (1 + d*x^2*y^2) mod p.
        BigInteger xSq = x.multiply(x).mod(P);
        BigInteger lhsCurve = y2.subtract(xSq).mod(P);
        BigInteger rhsCurve = ONE.add(D.multiply(xSq).mod(P).multiply(y2)).mod(P);
        if (lhsCurve.compareTo(rhsCurve) != 0) {
            throw new VerificationException("signature_invalid", "曲线方程校验失败");
        }

        Point pt = new Point(x, y, ONE, x.multiply(y).mod(P));
        String encodedHex = toLowerHex(encoded);
        if (FORBIDDEN_LOW_ORDER_POINTS_HEX.contains(encodedHex) || isLowOrderPoint(pt)) {
            throw new VerificationException(
                    isSignatureR ? "low_order_signature_r" : "low_order_point",
                    "拒绝低阶扭转曲线点");
        }
        return pt;
    }

    private static boolean isLowOrderPoint(Point p) {
        Point p2 = doublePoint(p);
        Point p4 = doublePoint(p2);
        Point p8 = doublePoint(p4);
        return pointsEqual(p8, IDENTITY);
    }

    /** Complete unified extended twisted Edwards addition (RFC 8032 §5.1.4). */
    private static Point addPoints(Point p1, Point p2) {
        BigInteger a = p1.y.subtract(p1.x).mod(P).multiply(p2.y.subtract(p2.x).mod(P)).mod(P);
        BigInteger b = p1.y.add(p1.x).mod(P).multiply(p2.y.add(p2.x).mod(P)).mod(P);
        BigInteger c = p1.t.multiply(TWO_D).mod(P).multiply(p2.t).mod(P);
        BigInteger d = p1.z.shiftLeft(1).mod(P).multiply(p2.z).mod(P);
        BigInteger e = b.subtract(a).mod(P);
        BigInteger f = d.subtract(c).mod(P);
        BigInteger g = d.add(c).mod(P);
        BigInteger h = b.add(a).mod(P);
        return new Point(
                e.multiply(f).mod(P),
                g.multiply(h).mod(P),
                f.multiply(g).mod(P),
                e.multiply(h).mod(P)
        );
    }

    /** Extended twisted Edwards point doubling (RFC 8032 §5.1.4). */
    private static Point doublePoint(Point p1) {
        BigInteger a = p1.x.multiply(p1.x).mod(P);
        BigInteger b = p1.y.multiply(p1.y).mod(P);
        BigInteger c = p1.z.multiply(p1.z).shiftLeft(1).mod(P);
        BigInteger h = a.add(b).mod(P);
        BigInteger xy = p1.x.add(p1.y).mod(P);
        BigInteger e = h.subtract(xy.multiply(xy).mod(P)).mod(P);
        BigInteger g = a.subtract(b).mod(P);
        BigInteger f = c.add(g).mod(P);
        return new Point(
                e.multiply(f).mod(P),
                g.multiply(h).mod(P),
                f.multiply(g).mod(P),
                e.multiply(h).mod(P)
        );
    }

    private static Point scalarMult(Point base, BigInteger scalar) {
        Point result = IDENTITY;
        Point addend = base;
        int bits = scalar.bitLength();
        for (int i = 0; i < bits; i++) {
            if (scalar.testBit(i)) {
                result = addPoints(result, addend);
            }
            addend = doublePoint(addend);
        }
        return result;
    }

    private static boolean pointsEqual(Point p1, Point p2) {
        if (p1.z.signum() == 0 || p2.z.signum() == 0) return false;
        BigInteger x1z2 = p1.x.multiply(p2.z).mod(P);
        BigInteger x2z1 = p2.x.multiply(p1.z).mod(P);
        if (x1z2.compareTo(x2z1) != 0) return false;
        BigInteger y1z2 = p1.y.multiply(p2.z).mod(P);
        BigInteger y2z1 = p2.y.multiply(p1.z).mod(P);
        return y1z2.compareTo(y2z1) == 0;
    }

    // Package-private helper for unit tests to derive/verify points without duplicating curve math.
    static byte[] encodeScalarMultBaseForTest(BigInteger scalar) {
        Point p = scalarMult(BASE_POINT, scalar.mod(L));
        BigInteger zInv = p.z.modInverse(P);
        BigInteger x = p.x.multiply(zInv).mod(P);
        BigInteger y = p.y.multiply(zInv).mod(P);
        byte[] out = bigIntegerToLe32(y);
        if (x.testBit(0)) {
            out[31] |= (byte) 0x80;
        }
        return out;
    }

    static BigInteger orderLForTest() {
        return L;
    }

    static BigInteger leBytesToBigInteger(byte[] le) {
        byte[] be = new byte[le.length];
        for (int i = 0; i < le.length; i++) {
            be[i] = le[le.length - 1 - i];
        }
        return new BigInteger(1, be);
    }

    static byte[] bigIntegerToLe32(BigInteger value) {
        byte[] be = value.toByteArray();
        byte[] out = new byte[32];
        int srcPos = be.length - 1;
        for (int i = 0; i < 32 && srcPos >= 0; i++, srcPos--) {
            out[i] = be[srcPos];
        }
        return out;
    }

    static String sha256Hex(byte[] data) throws VerificationException {
        try {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            return toLowerHex(md.digest(data));
        } catch (NoSuchAlgorithmException e) {
            throw new VerificationException("signature_invalid", "缺少 SHA-256 算法", e);
        }
    }

    private static byte[] sha512Concat(byte[] a, byte[] b, byte[] c) throws VerificationException {
        try {
            MessageDigest md = MessageDigest.getInstance("SHA-512");
            md.update(a);
            md.update(b);
            md.update(c);
            return md.digest();
        } catch (NoSuchAlgorithmException e) {
            throw new VerificationException("signature_invalid", "缺少 SHA-512 算法", e);
        }
    }

    private static byte[] decodeSignatureBytes(String encoded) throws VerificationException {
        if (encoded == null || encoded.isEmpty()) {
            throw new VerificationException("malformed_signature_length", "签名内容为空");
        }
        if (HEX_128_ANY_CASE.matcher(encoded).matches()) {
            return decodeHex(encoded);
        }
        // Check if caller passed malformed hex (all hex characters with wrong length) vs base64.
        byte[] decoded = decodeStrictBase64(encoded);
        if (decoded == null || decoded.length != SIGNATURE_BYTES) {
            throw new VerificationException("malformed_signature_length", "签名长度或编码无效");
        }
        return decoded;
    }

    private static byte[] decodeHexChecked(String hex, int expectedBytes, String rejectReason)
            throws VerificationException {
        if (hex == null || hex.length() != expectedBytes * 2) {
            throw new VerificationException(rejectReason, "十六进制编码长度无效");
        }
        byte[] out = new byte[expectedBytes];
        for (int i = 0; i < expectedBytes; i++) {
            int hi = hexNibble(hex.charAt(i * 2));
            int lo = hexNibble(hex.charAt(i * 2 + 1));
            if (hi < 0 || lo < 0) {
                throw new VerificationException(rejectReason, "十六进制编码包含非法字符");
            }
            out[i] = (byte) ((hi << 4) | lo);
        }
        return out;
    }

    static byte[] decodeHex(String hex) throws VerificationException {
        if (hex == null || (hex.length() & 1) != 0) {
            throw new VerificationException("envelope_invalid", "十六进制长度无效");
        }
        byte[] out = new byte[hex.length() / 2];
        for (int i = 0; i < out.length; i++) {
            int hi = hexNibble(hex.charAt(i * 2));
            int lo = hexNibble(hex.charAt(i * 2 + 1));
            if (hi < 0 || lo < 0) {
                throw new VerificationException("envelope_invalid", "十六进制字符无效");
            }
            out[i] = (byte) ((hi << 4) | lo);
        }
        return out;
    }

    private static int hexNibble(char c) {
        if (c >= '0' && c <= '9') return c - '0';
        if (c >= 'a' && c <= 'f') return 10 + (c - 'a');
        if (c >= 'A' && c <= 'F') return 10 + (c - 'A');
        return -1;
    }

    static String toLowerHex(byte[] bytes) {
        char[] hexChars = "0123456789abcdef".toCharArray();
        char[] out = new char[bytes.length * 2];
        for (int i = 0; i < bytes.length; i++) {
            int v = bytes[i] & 0xff;
            out[i * 2] = hexChars[v >>> 4];
            out[i * 2 + 1] = hexChars[v & 0x0f];
        }
        return new String(out);
    }

    /**
     * Strict RFC 4648 standard Base64 decoder (API 1+ safe; rejects whitespace, non-canonical
     * padding bits, and invalid padding).
     */
    private static byte[] decodeStrictBase64(String input) {
        int len = input.length();
        if (len == 0 || (len & 3) != 0) return null;
        int padding = 0;
        if (input.charAt(len - 1) == '=') padding++;
        if (input.charAt(len - 2) == '=') padding++;
        int outLen = (len / 4) * 3 - padding;
        if (outLen <= 0) return null;
        byte[] out = new byte[outLen];
        int outIdx = 0;
        for (int i = 0; i < len; i += 4) {
            boolean lastGroup = (i + 4 == len);
            int c0 = base64Val(input.charAt(i));
            int c1 = base64Val(input.charAt(i + 1));
            char ch2 = input.charAt(i + 2);
            char ch3 = input.charAt(i + 3);
            if (c0 < 0 || c1 < 0) return null;

            if (lastGroup && padding == 2) {
                if (ch2 != '=' || ch3 != '=') return null;
                if ((c1 & 0x0f) != 0) return null; // non-canonical trailing bits
                out[outIdx++] = (byte) ((c0 << 2) | (c1 >>> 4));
            } else if (lastGroup && padding == 1) {
                int c2 = base64Val(ch2);
                if (c2 < 0 || ch3 != '=') return null;
                if ((c2 & 0x03) != 0) return null; // non-canonical trailing bits
                out[outIdx++] = (byte) ((c0 << 2) | (c1 >>> 4));
                out[outIdx++] = (byte) (((c1 & 0x0f) << 4) | (c2 >>> 2));
            } else {
                int c2 = base64Val(ch2);
                int c3 = base64Val(ch3);
                if (c2 < 0 || c3 < 0) return null;
                out[outIdx++] = (byte) ((c0 << 2) | (c1 >>> 4));
                out[outIdx++] = (byte) (((c1 & 0x0f) << 4) | (c2 >>> 2));
                out[outIdx++] = (byte) (((c2 & 0x03) << 6) | c3);
            }
        }
        return out;
    }

    private static int base64Val(char c) {
        return c < 128 ? BASE64_DECODE[c] : -1;
    }
}
