package io.github.xjogger.fakekomga115.updater;

import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.math.BigInteger;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.Set;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {26})
public class Ed25519VerifierTest {

    @Test
    public void productionKeyringMatchesFrozenProductionKeyAndRejectsSyntheticAndWeakKeys() throws Exception {
        assertEquals("ma-rel-2026-01", Ed25519Verifier.PRODUCTION_KEY_ID);
        assertEquals(
                "0df87567b3446ab2f4f424d2bcc30b67f34a53cd1802f513b7f69f1b29be9ac1",
                Ed25519Verifier.PRODUCTION_PUBLIC_KEY_HEX
        );
        assertTrue(Ed25519Verifier.hasTrustedProductionKeys());
        assertTrue(Ed25519Verifier.isValidTrustedPublicKeyHex(Ed25519Verifier.PRODUCTION_PUBLIC_KEY_HEX));

        JSONObject golden = loadContractJson("ed25519_verification_vectors.golden.json");
        JSONObject syntheticKey = golden.getJSONObject("syntheticTestKey");
        String syntheticKeyId = syntheticKey.getString("keyId");
        String syntheticPubHex = syntheticKey.getString("publicKeyHex");

        Map<String, String> prodKeys = Ed25519Verifier.productionPublicKeys();
        assertEquals(1, prodKeys.size());
        assertFalse("Production keyring must never contain synthetic test keyId", prodKeys.containsKey(syntheticKeyId));
        assertFalse("Production keyring must never contain synthetic test pubkey", prodKeys.containsValue(syntheticPubHex));

        // Weak, low-order, non-canonical, and malformed public keys must all be rejected.
        JSONObject manifest = loadContractJson("schema_manifest.json");
        JSONObject rules = manifest.getJSONObject("strictVerificationRules");
        JSONArray lowOrder = rules.getJSONArray("forbiddenLowOrderPointsHex");
        assertEquals(8, lowOrder.length());
        for (int i = 0; i < lowOrder.length(); i++) {
            String hex = lowOrder.getString(i);
            assertFalse("Low-order point must be rejected: " + hex,
                    Ed25519Verifier.isValidTrustedPublicKeyHex(hex));
        }
        JSONArray negZero = rules.getJSONArray("forbiddenNonCanonicalNegativeZeroPointsHex");
        assertEquals(2, negZero.length());
        for (int i = 0; i < negZero.length(); i++) {
            String hex = negZero.getString(i);
            assertFalse("Non-canonical negative-zero point must be rejected: " + hex,
                    Ed25519Verifier.isValidTrustedPublicKeyHex(hex));
        }
        assertFalse(Ed25519Verifier.isValidTrustedPublicKeyHex(
                "eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f"));
        assertFalse(Ed25519Verifier.isValidTrustedPublicKeyHex("0000"));
        assertFalse(Ed25519Verifier.isValidTrustedPublicKeyHex(""));
        assertFalse(Ed25519Verifier.isValidTrustedPublicKeyHex(null));
    }

    @Test
    public void all18GoldenVectorsPassWithExactRejectReasons() throws Exception {
        File contractDir = locateReleaseSigningContractDir();
        byte[] manifestBytes = readFileBytes(new File(contractDir, "schema_manifest.json"));
        byte[] goldenBytes = readFileBytes(new File(contractDir, "ed25519_verification_vectors.golden.json"));

        JSONObject manifest = new JSONObject(new String(manifestBytes, StandardCharsets.UTF_8));
        JSONObject golden = new JSONObject(new String(goldenBytes, StandardCharsets.UTF_8));

        String actualGoldenSha256 = Ed25519Verifier.sha256Hex(goldenBytes);
        String manifestGoldenSha256 = manifest.getJSONObject("files")
                .getString("ed25519_verification_vectors.golden.json");
        assertEquals("Golden vectors file SHA-256 must match schema_manifest.json",
                manifestGoldenSha256, actualGoldenSha256);

        assertTrue(golden.getBoolean("test_only_do_not_use_in_production"));
        JSONObject syntheticKey = golden.getJSONObject("syntheticTestKey");
        assertTrue(syntheticKey.getBoolean("test_only_do_not_use_in_production"));
        byte[] derivedPub = derivePublicKeyFromSeed(Ed25519Verifier.decodeHex(syntheticKey.getString("seedHex")));
        assertEquals(syntheticKey.getString("publicKeyHex"), Ed25519Verifier.toLowerHex(derivedPub));

        JSONArray cases = golden.getJSONArray("cases");
        assertEquals("Golden suite must contain all 18 vectors", 18, cases.length());

        Set<String> seenNames = new HashSet<>();
        Map<String, Integer> rejectCounts = new HashMap<>();

        for (int i = 0; i < cases.length(); i++) {
            JSONObject tc = cases.getJSONObject(i);
            String name = tc.getString("name");
            assertTrue("Duplicate vector name: " + name, seenNames.add(name));

            String repo = tc.getString("repo");
            String tag = tc.getString("tag");
            String targetAsset = tc.getString("targetAsset");
            String pubHex = tc.getString("publicKeyHex");
            String sums = tc.getString("sha256sums");
            String sigHex = tc.getString("signatureHex");
            boolean expectedValid = tc.getBoolean("expectedValid");

            if (expectedValid) {
                String gotHash = Ed25519Verifier.verifyRawSignatureVector(
                        repo, tag, sums, targetAsset, pubHex, sigHex);
                assertEquals("Asset digest mismatch for " + name,
                        tc.getString("expectedAssetSha256"), gotHash);
            } else {
                String expectedReason = tc.getString("expectedRejectReason");
                try {
                    Ed25519Verifier.verifyRawSignatureVector(
                            repo, tag, sums, targetAsset, pubHex, sigHex);
                    fail("Vector " + name + " (expected " + expectedReason + ") unexpectedly passed verification");
                } catch (Ed25519Verifier.VerificationException err) {
                    Integer prev = rejectCounts.get(err.reason);
                    rejectCounts.put(err.reason, prev == null ? 1 : prev + 1);
                    if ("version_downgrade_replay".equals(expectedReason)) {
                        assertEquals("Unexpected reject reason for " + name, "signature_invalid", err.reason);
                        // Confirm the signature is authentically valid under the older v4.9.0 tag.
                        assertNotNull(Ed25519Verifier.verifyRawSignatureVector(
                                repo, "v4.9.0", sums, targetAsset, pubHex, sigHex));
                    } else if ("cross_repo_replay".equals(expectedReason)) {
                        assertEquals("Unexpected reject reason for " + name, "signature_invalid", err.reason);
                        // Confirm the signature is authentically valid under the koplugin repo.
                        assertNotNull(Ed25519Verifier.verifyRawSignatureVector(
                                Ed25519Verifier.KOPLUGIN_REPO, tag, sums, targetAsset, pubHex, sigHex));
                    } else {
                        assertEquals("Unexpected reject reason for " + name, expectedReason, err.reason);
                    }
                }
            }
        }

        assertTrue("low_order_signature_r branch must be exercised",
                countFor(rejectCounts, "low_order_signature_r") >= 1);
        assertTrue("non_canonical_negative_zero_x branch must be exercised",
                countFor(rejectCounts, "non_canonical_negative_zero_x") >= 1);
        assertTrue("malleable_s_ge_l branch must be exercised",
                countFor(rejectCounts, "malleable_s_ge_l") >= 1);
    }

    @Test
    public void rfc8032Section71StandardTestVectors() throws Exception {
        // RFC 8032 §7.1 TEST 1 (empty message)
        byte[] pub1 = Ed25519Verifier.decodeHex(
                "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a");
        byte[] sig1 = Ed25519Verifier.decodeHex(
                "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155"
                        + "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b");
        assertTrue(Ed25519Verifier.verify(pub1, new byte[0], sig1));

        // RFC 8032 §7.1 TEST 2 (1-byte message 0x72)
        byte[] pub2 = Ed25519Verifier.decodeHex(
                "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c");
        byte[] sig2 = Ed25519Verifier.decodeHex(
                "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da"
                        + "085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00");
        assertTrue(Ed25519Verifier.verify(pub2, new byte[]{0x72}, sig2));

        // RFC 8032 §7.1 TEST 3 (2-byte message 0xaf82)
        byte[] pub3 = Ed25519Verifier.decodeHex(
                "fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025");
        byte[] sig3 = Ed25519Verifier.decodeHex(
                "6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac"
                        + "18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a");
        assertTrue(Ed25519Verifier.verify(pub3, new byte[]{(byte) 0xaf, (byte) 0x82}, sig3));

        // 1-bit flip on signature must fail.
        byte[] flipped = sig3.clone();
        flipped[63] ^= 0x01;
        assertFalse(Ed25519Verifier.verify(pub3, new byte[]{(byte) 0xaf, (byte) 0x82}, flipped));

        // Non-canonical negative zero y = p - 1, xSign = 1 (ecff...ff) must be rejected specifically.
        byte[] negZeroR = Ed25519Verifier.decodeHex(
                "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
                        + "0000000000000000000000000000000000000000000000000000000000000000");
        try {
            Ed25519Verifier.verifyStrict(pub1, new byte[0], negZeroR);
            fail("Expected non_canonical_negative_zero_x rejection for y = p - 1, xSign = 1");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("non_canonical_negative_zero_x", err.reason);
        }
    }

    @Test
    public void textAndJsonSignatureEnvelopesVerifyAndRejectTampering() throws Exception {
        JSONObject golden = loadContractJson("ed25519_verification_vectors.golden.json");
        JSONObject syntheticKey = golden.getJSONObject("syntheticTestKey");
        byte[] seed = Ed25519Verifier.decodeHex(syntheticKey.getString("seedHex"));
        String pubHex = syntheticKey.getString("publicKeyHex");
        Map<String, String> testKeys = Collections.singletonMap(Ed25519Verifier.PRODUCTION_KEY_ID, pubHex);

        String asset = "mangaalpha-eink.apk";
        String apkDigest = "5555555555555555555555555555555555555555555555555555555555555555";
        String sumsText = apkDigest + "  " + asset + "\n";
        byte[] sumsBytes = sumsText.getBytes(StandardCharsets.UTF_8);
        String sumsSha256 = Ed25519Verifier.sha256Hex(sumsBytes);
        byte[] preimage = Ed25519Verifier.buildCanonicalPreimage(Ed25519Verifier.DEFAULT_REPO, "v4.10.0", sumsBytes);
        byte[] sigBytes = signWithSeed(seed, preimage);
        String sigHex = Ed25519Verifier.toLowerHex(sigBytes);
        String sigBase64 = encodeBase64(sigBytes);

        // 1. Exact Go releasesig.FormatEnvelope MA-REL-SIG-V1 text format (colon-delimited with Repo)
        String textEnvGoCanonical = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Repo: " + Ed25519Verifier.DEFAULT_REPO + "\n"
                + "Tag: v4.10.0\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + sumsSha256 + "\n"
                + "Sig: " + sigHex + "\n";
        Ed25519Verifier.SignatureEnvelope parsedCanonical =
                Ed25519Verifier.parseSignatureEnvelope(textEnvGoCanonical.getBytes(StandardCharsets.UTF_8));
        assertEquals(Ed25519Verifier.PRODUCTION_KEY_ID, parsedCanonical.keyId);
        assertEquals(Ed25519Verifier.DEFAULT_REPO, parsedCanonical.repo);
        assertEquals("v4.10.0", parsedCanonical.tag);
        assertEquals("SHA256SUMS", parsedCanonical.file);
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, textEnvGoCanonical.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));

        // 1b. Cross-language Go golden vector (valid_mangaalpha_v4100_apk_arm64) in exact FormatEnvelope layout
        JSONObject goldenCase1 = golden.getJSONArray("cases").getJSONObject(1);
        byte[] goldenSumsBytes = goldenCase1.getString("sha256sums").getBytes(StandardCharsets.UTF_8);
        String goldenGoEnv = "MA-REL-SIG-V1\n"
                + "KeyID: " + syntheticKey.getString("keyId") + "\n"
                + "Repo: " + goldenCase1.getString("repo") + "\n"
                + "Tag: " + goldenCase1.getString("tag") + "\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + Ed25519Verifier.sha256Hex(goldenSumsBytes) + "\n"
                + "Sig: " + goldenCase1.getString("signatureHex") + "\n";
        assertEquals(goldenCase1.getString("expectedAssetSha256"), Ed25519Verifier.verifyReleaseManifestWithKeys(
                goldenSumsBytes, goldenGoEnv.getBytes(StandardCharsets.UTF_8),
                goldenCase1.getString("repo"), goldenCase1.getString("tag"),
                goldenCase1.getString("targetAsset"),
                Collections.singletonMap(syntheticKey.getString("keyId"), pubHex)));

        // 2. MA-REL-SIG-V1 text envelope omitting optional Repo defaults to DEFAULT_REPO (never null)
        String textEnvOmittedRepo = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Tag: v4.10.0\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + sumsSha256 + "\n"
                + "Sig: " + sigHex + "\n";
        Ed25519Verifier.SignatureEnvelope parsedOmittedRepo =
                Ed25519Verifier.parseSignatureEnvelope(textEnvOmittedRepo.getBytes(StandardCharsets.UTF_8));
        assertEquals(Ed25519Verifier.DEFAULT_REPO, parsedOmittedRepo.repo);
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, textEnvOmittedRepo.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));

        // Omitting Repo on a koplugin-signed manifest MUST NOT bypass repo_mismatch via null repo!
        String koAsset = "mangaalpha.koplugin-v1.0.0.zip";
        byte[] koSumsBytes = (apkDigest + "  " + koAsset + "\n").getBytes(StandardCharsets.UTF_8);
        byte[] koPreimage = Ed25519Verifier.buildCanonicalPreimage(
                Ed25519Verifier.KOPLUGIN_REPO, "v1.0.0", koSumsBytes);
        String koSigHex = Ed25519Verifier.toLowerHex(signWithSeed(seed, koPreimage));
        String koEnvOmittedRepo = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Tag: v1.0.0\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + Ed25519Verifier.sha256Hex(koSumsBytes) + "\n"
                + "Sig: " + koSigHex + "\n";
        assertManifestRejectsForRepo("repo_mismatch", Ed25519Verifier.KOPLUGIN_REPO,
                koSumsBytes, koEnvOmittedRepo, "v1.0.0", koAsset, testKeys);

        // 3. MA-REL-SIG-V1 text envelope with Base64 Sig (ending in '==') and ISO-8601 SignedAt (containing ':')
        String textEnvB64 = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Repo: " + Ed25519Verifier.DEFAULT_REPO + "\n"
                + "Tag: v4.10.0\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + sumsSha256 + "\n"
                + "SignedAt: 2026-12-26T10:00:00Z\n"
                + "Sig: " + sigBase64 + "\n";
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, textEnvB64.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));

        // 4. Contract #5 JSON envelope with Base64 signature and 128-hex signature
        String jsonEnv = new JSONObject()
                .put("schema", Ed25519Verifier.CANONICAL_DOMAIN)
                .put("repo", Ed25519Verifier.DEFAULT_REPO)
                .put("tag", "v4.10.0")
                .put("keyId", Ed25519Verifier.PRODUCTION_KEY_ID)
                .put("signedAt", "2026-12-26T10:00:00Z")
                .put("sha256sumsSha256", sumsSha256)
                .put("signature", sigBase64)
                .toString();
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, jsonEnv.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));
        String jsonEnvHex = new JSONObject(jsonEnv).put("signature", sigHex).toString();
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, jsonEnvHex.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));

        // 5. Legacy key=val text envelope format must be strictly rejected
        String legacyEqualsEnv = "MA-REL-SIG-V1\n"
                + "key_id=" + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "repo=" + Ed25519Verifier.DEFAULT_REPO + "\n"
                + "tag=v4.10.0\n"
                + "file=SHA256SUMS\n"
                + "sha256=" + sumsSha256 + "\n"
                + "sig=" + sigHex + "\n";
        assertManifestRejects("envelope_invalid", sumsBytes, legacyEqualsEnv, "v4.10.0", asset, testKeys);

        // 6. Negative text envelope tamper & field validation checks
        assertManifestRejects("unknown_key_id", sumsBytes,
                textEnvGoCanonical.replace(Ed25519Verifier.PRODUCTION_KEY_ID, "ma-rel-unknown"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                textEnvGoCanonical.replace(Ed25519Verifier.PRODUCTION_KEY_ID, "x"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                textEnvGoCanonical.replace(Ed25519Verifier.PRODUCTION_KEY_ID, "_bad-key"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("disallowed_repo", sumsBytes,
                textEnvGoCanonical.replace("Repo: " + Ed25519Verifier.DEFAULT_REPO, "Repo: evil/Repo"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("invalid_tag", sumsBytes,
                textEnvGoCanonical.replace("Tag: v4.10.0", "Tag: v4.10.0-rc1"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("tag_mismatch", sumsBytes,
                textEnvGoCanonical.replace("Tag: v4.10.0", "Tag: v4.9.0"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("file_mismatch", sumsBytes,
                textEnvGoCanonical.replace("File: SHA256SUMS", "File: OTHER.txt"),
                "v4.10.0", asset, testKeys);
        assertManifestRejects("sha256_mismatch",
                ("6" + sumsText.substring(1)).getBytes(StandardCharsets.UTF_8),
                textEnvGoCanonical, "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                textEnvGoCanonical + "Extra: evil\n", "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                textEnvGoCanonical + "Tag: v4.10.0\n", "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                textEnvGoCanonical.replace("\nFile:", "\n\nFile:"), "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                new JSONObject(jsonEnv).put("unknownField", "x").toString(),
                "v4.10.0", asset, testKeys);

        // Non-canonical trailing padding bits in Base64 signature (last char before == changed from valid bitmask)
        String badPadB64 = sigBase64.substring(0, sigBase64.length() - 3) + "B==";
        assertManifestRejects("malformed_signature_length", sumsBytes,
                textEnvB64.replace(sigBase64, badPadB64), "v4.10.0", asset, testKeys);

        // Oversize envelope (> 4 KiB) rejected
        byte[] oversize = new byte[Ed25519Verifier.MAX_ENVELOPE_BYTES + 1];
        Arrays.fill(oversize, (byte) 'a');
        try {
            Ed25519Verifier.parseSignatureEnvelope(oversize);
            fail("Oversize envelope must be rejected");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("envelope_invalid", err.reason);
        }
    }

    @Test
    public void strictJsonReaderRejectsDuplicateKeysTrailingPayloadSignatureHexInvalidUtf8AndOversizeManifest()
            throws Exception {
        assertEquals(512 * 1024, Ed25519Verifier.MAX_MANIFEST_BYTES);

        JSONObject golden = loadContractJson("ed25519_verification_vectors.golden.json");
        JSONObject syntheticKey = golden.getJSONObject("syntheticTestKey");
        byte[] seed = Ed25519Verifier.decodeHex(syntheticKey.getString("seedHex"));
        String pubHex = syntheticKey.getString("publicKeyHex");
        Map<String, String> testKeys = Collections.singletonMap(Ed25519Verifier.PRODUCTION_KEY_ID, pubHex);

        String asset = "mangaalpha-eink.apk";
        String apkDigest = "5555555555555555555555555555555555555555555555555555555555555555";
        String sumsText = apkDigest + "  " + asset + "\n";
        byte[] sumsBytes = sumsText.getBytes(StandardCharsets.UTF_8);
        String sumsSha256 = Ed25519Verifier.sha256Hex(sumsBytes);
        byte[] preimage = Ed25519Verifier.buildCanonicalPreimage(Ed25519Verifier.DEFAULT_REPO, "v4.10.0", sumsBytes);
        byte[] sigBytes = signWithSeed(seed, preimage);
        String sigHex = Ed25519Verifier.toLowerHex(sigBytes);
        String sigBase64 = encodeBase64(sigBytes);

        String validJson = "{"
                + "\"schema\":\"" + Ed25519Verifier.CANONICAL_DOMAIN + "\","
                + "\"repo\":\"" + Ed25519Verifier.DEFAULT_REPO + "\","
                + "\"tag\":\"v4.10.0\","
                + "\"keyId\":\"" + Ed25519Verifier.PRODUCTION_KEY_ID + "\","
                + "\"sha256sumsSha256\":\"" + sumsSha256 + "\","
                + "\"signature\":\"" + sigBase64 + "\""
                + "}";
        assertEquals(apkDigest, Ed25519Verifier.verifyReleaseManifestWithKeys(
                sumsBytes, validJson.getBytes(StandardCharsets.UTF_8),
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", asset, testKeys));

        // 1. Duplicate JSON key must be rejected by strict JsonReader
        String duplicateKeyJson = "{"
                + "\"schema\":\"" + Ed25519Verifier.CANONICAL_DOMAIN + "\","
                + "\"repo\":\"" + Ed25519Verifier.DEFAULT_REPO + "\","
                + "\"tag\":\"v4.9.0\","
                + "\"tag\":\"v4.10.0\","
                + "\"keyId\":\"" + Ed25519Verifier.PRODUCTION_KEY_ID + "\","
                + "\"sha256sumsSha256\":\"" + sumsSha256 + "\","
                + "\"signature\":\"" + sigBase64 + "\""
                + "}";
        assertManifestRejects("envelope_invalid", sumsBytes, duplicateKeyJson, "v4.10.0", asset, testKeys);

        // 2. Trailing JSON data after closing brace must be rejected
        assertManifestRejects("envelope_invalid", sumsBytes,
                validJson + "{\"extra\":\"trailing\"}", "v4.10.0", asset, testKeys);
        assertManifestRejects("envelope_invalid", sumsBytes,
                validJson + " 123", "v4.10.0", asset, testKeys);

        // 3. Non-contract "signatureHex" key must be rejected
        String signatureHexJson = "{"
                + "\"schema\":\"" + Ed25519Verifier.CANONICAL_DOMAIN + "\","
                + "\"repo\":\"" + Ed25519Verifier.DEFAULT_REPO + "\","
                + "\"tag\":\"v4.10.0\","
                + "\"keyId\":\"" + Ed25519Verifier.PRODUCTION_KEY_ID + "\","
                + "\"sha256sumsSha256\":\"" + sumsSha256 + "\","
                + "\"signatureHex\":\"" + sigHex + "\""
                + "}";
        assertManifestRejects("envelope_invalid", sumsBytes, signatureHexJson, "v4.10.0", asset, testKeys);

        // 4. Non-string JSON field values (number/boolean/null/array/object) must not be silently coerced
        String numericTagJson = validJson.replace("\"tag\":\"v4.10.0\"", "\"tag\":410");
        assertManifestRejects("envelope_invalid", sumsBytes, numericTagJson, "v4.10.0", asset, testKeys);
        String boolSignedAtJson = validJson.replace("}", ",\"signedAt\":true}");
        assertManifestRejects("envelope_invalid", sumsBytes, boolSignedAtJson, "v4.10.0", asset, testKeys);
        String nullFileJson = validJson.replace("}", ",\"file\":null}");
        assertManifestRejects("envelope_invalid", sumsBytes, nullFileJson, "v4.10.0", asset, testKeys);

        // 5. Malformed UTF-8 bytes in envelope or SHA256SUMS must fail closed (never U+FFFD replacement)
        byte[] badUtf8TextEnv = concatBytes(
                ("MA-REL-SIG-V1\nKeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID
                        + "\nRepo: " + Ed25519Verifier.DEFAULT_REPO
                        + "\nTag: v4.10.0\nFile: SHA256SUMS\nSHA256: " + sumsSha256
                        + "\nSignedAt: 2026-").getBytes(StandardCharsets.UTF_8),
                new byte[]{(byte) 0xFF, (byte) 0xFE},
                ("\nSig: " + sigHex + "\n").getBytes(StandardCharsets.UTF_8));
        try {
            Ed25519Verifier.parseSignatureEnvelope(badUtf8TextEnv);
            fail("Invalid UTF-8 in text envelope must be rejected");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("envelope_invalid", err.reason);
        }

        byte[] badUtf8JsonEnv = concatBytes(
                validJson.substring(0, validJson.length() - 1).getBytes(StandardCharsets.UTF_8),
                ",\"signedAt\":\"".getBytes(StandardCharsets.UTF_8),
                new byte[]{(byte) 0xC3, (byte) 0x28},
                "\"}".getBytes(StandardCharsets.UTF_8));
        try {
            Ed25519Verifier.parseSignatureEnvelope(badUtf8JsonEnv);
            fail("Invalid UTF-8 in JSON envelope must be rejected");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("envelope_invalid", err.reason);
        }

        byte[] badUtf8Sums = concatBytes(sumsBytes, new byte[]{(byte) 0xFF, (byte) 0xFE, '\n'});
        try {
            Ed25519Verifier.parseStrictSha256Sums(badUtf8Sums, asset);
            fail("Invalid UTF-8 in SHA256SUMS bytes must be rejected");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("malformed_sums_line", err.reason);
        }
        // Even if signed by a trusted key, invalid UTF-8 SHA256SUMS must fail closed in verifyReleaseManifestWithKeys
        byte[] badUtf8Preimage = Ed25519Verifier.buildCanonicalPreimage(
                Ed25519Verifier.DEFAULT_REPO, "v4.10.0", badUtf8Sums);
        String badUtf8SigHex = Ed25519Verifier.toLowerHex(signWithSeed(seed, badUtf8Preimage));
        String badUtf8SumsEnv = "MA-REL-SIG-V1\n"
                + "KeyID: " + Ed25519Verifier.PRODUCTION_KEY_ID + "\n"
                + "Repo: " + Ed25519Verifier.DEFAULT_REPO + "\n"
                + "Tag: v4.10.0\n"
                + "File: SHA256SUMS\n"
                + "SHA256: " + Ed25519Verifier.sha256Hex(badUtf8Sums) + "\n"
                + "Sig: " + badUtf8SigHex + "\n";
        assertManifestRejects("malformed_sums_line", badUtf8Sums, badUtf8SumsEnv, "v4.10.0", asset, testKeys);

        // 6. Oversize SHA256SUMS (> 512 KiB) must be rejected across all entrypoints
        byte[] oversizeSums = new byte[Ed25519Verifier.MAX_MANIFEST_BYTES + 1];
        Arrays.fill(oversizeSums, (byte) ' ');
        System.arraycopy(sumsBytes, 0, oversizeSums, 0, sumsBytes.length);
        try {
            Ed25519Verifier.buildCanonicalPreimage(Ed25519Verifier.DEFAULT_REPO, "v4.10.0", oversizeSums);
            fail("Oversize manifest must be rejected by buildCanonicalPreimage");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("manifest_too_large", err.reason);
        }
        try {
            Ed25519Verifier.parseStrictSha256Sums(oversizeSums, asset);
            fail("Oversize manifest bytes must be rejected by parseStrictSha256Sums");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("manifest_too_large", err.reason);
        }
        try {
            Ed25519Verifier.parseStrictSha256Sums(new String(oversizeSums, StandardCharsets.US_ASCII), asset);
            fail("Oversize manifest String must be rejected by parseStrictSha256Sums");
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals("manifest_too_large", err.reason);
        }
        assertManifestRejects("manifest_too_large", oversizeSums, validJson, "v4.10.0", asset, testKeys);
    }

    @Test
    public void mirrorAssetPolicyMatchesAllDl1VectorsFromSchemaManifest() throws Exception {
        JSONObject manifest = loadContractJson("schema_manifest.json");
        JSONObject vectors = manifest.getJSONObject("mirrorPolicy").getJSONObject("assetPolicyVectors");

        JSONArray allowed = vectors.getJSONArray("allowed");
        assertTrue(allowed.length() > 0);
        for (int i = 0; i < allowed.length(); i++) {
            JSONObject v = allowed.getJSONObject(i);
            String err = Ed25519Verifier.validateMirrorAssetPolicy(
                    v.getString("repo"), v.getString("asset"), v.getLong("sizeBytes"));
            assertNull("Expected allowed policy vector: " + v, err);
        }

        JSONArray rejected = vectors.getJSONArray("rejected");
        assertTrue(rejected.length() > 0);
        for (int i = 0; i < rejected.length(); i++) {
            JSONObject v = rejected.getJSONObject(i);
            String err = Ed25519Verifier.validateMirrorAssetPolicy(
                    v.getString("repo"), v.getString("asset"), v.getLong("sizeBytes"));
            assertNotNull("Expected rejected policy vector: " + v, err);
        }
    }

    private static void assertManifestRejects(
            String expectedReason,
            byte[] sumsBytes,
            String envelopeText,
            String expectedTag,
            String asset,
            Map<String, String> keys
    ) {
        assertManifestRejectsForRepo(
                expectedReason, Ed25519Verifier.DEFAULT_REPO, sumsBytes, envelopeText, expectedTag, asset, keys);
    }

    private static void assertManifestRejectsForRepo(
            String expectedReason,
            String expectedRepo,
            byte[] sumsBytes,
            String envelopeText,
            String expectedTag,
            String asset,
            Map<String, String> keys
    ) {
        try {
            Ed25519Verifier.verifyReleaseManifestWithKeys(
                    sumsBytes,
                    envelopeText.getBytes(StandardCharsets.UTF_8),
                    expectedRepo,
                    expectedTag,
                    asset,
                    keys
            );
            fail("Expected verification rejection with reason=" + expectedReason);
        } catch (Ed25519Verifier.VerificationException err) {
            assertEquals(expectedReason, err.reason);
        }
    }

    private static byte[] concatBytes(byte[]... parts) {
        int total = 0;
        for (byte[] p : parts) total += p.length;
        byte[] out = new byte[total];
        int offset = 0;
        for (byte[] p : parts) {
            System.arraycopy(p, 0, out, offset, p.length);
            offset += p.length;
        }
        return out;
    }

    // ---- Test-only RFC 8032 Ed25519 signer (NEVER shipped in production sources) ----

    static byte[] derivePublicKeyFromSeed(byte[] seed) throws Exception {
        MessageDigest sha512 = MessageDigest.getInstance("SHA-512");
        byte[] h = sha512.digest(seed);
        byte[] aBytes = Arrays.copyOfRange(h, 0, 32);
        aBytes[0] &= (byte) 248;
        aBytes[31] &= (byte) 127;
        aBytes[31] |= (byte) 64;
        BigInteger a = Ed25519Verifier.leBytesToBigInteger(aBytes);
        return Ed25519Verifier.encodeScalarMultBaseForTest(a);
    }

    static byte[] signWithSeed(byte[] seed, byte[] message) throws Exception {
        BigInteger orderL = Ed25519Verifier.orderLForTest();
        MessageDigest sha512 = MessageDigest.getInstance("SHA-512");
        byte[] h = sha512.digest(seed);
        byte[] aBytes = Arrays.copyOfRange(h, 0, 32);
        aBytes[0] &= (byte) 248;
        aBytes[31] &= (byte) 127;
        aBytes[31] |= (byte) 64;
        BigInteger a = Ed25519Verifier.leBytesToBigInteger(aBytes);
        byte[] prefix = Arrays.copyOfRange(h, 32, 64);
        byte[] pubA = Ed25519Verifier.encodeScalarMultBaseForTest(a);

        sha512.reset();
        sha512.update(prefix);
        sha512.update(message);
        BigInteger r = Ed25519Verifier.leBytesToBigInteger(sha512.digest()).mod(orderL);
        byte[] encR = Ed25519Verifier.encodeScalarMultBaseForTest(r);

        sha512.reset();
        sha512.update(encR);
        sha512.update(pubA);
        sha512.update(message);
        BigInteger k = Ed25519Verifier.leBytesToBigInteger(sha512.digest()).mod(orderL);
        BigInteger s = r.add(k.multiply(a)).mod(orderL);
        byte[] encS = Ed25519Verifier.bigIntegerToLe32(s);

        byte[] sig = new byte[64];
        System.arraycopy(encR, 0, sig, 0, 32);
        System.arraycopy(encS, 0, sig, 32, 32);
        return sig;
    }

    static JSONObject loadContractJson(String filename) throws Exception {
        byte[] raw = readFileBytes(new File(locateReleaseSigningContractDir(), filename));
        return new JSONObject(new String(raw, StandardCharsets.UTF_8));
    }

    static File locateReleaseSigningContractDir() throws IOException {
        File dir = new File(System.getProperty("user.dir", ".")).getCanonicalFile();
        for (int i = 0; i < 6 && dir != null; i++) {
            File candidate = new File(dir, "tests/contracts/release_signing");
            if (new File(candidate, "ed25519_verification_vectors.golden.json").isFile()) {
                return candidate;
            }
            dir = dir.getParentFile();
        }
        throw new IOException("Unable to locate tests/contracts/release_signing from "
                + System.getProperty("user.dir"));
    }

    private static int countFor(Map<String, Integer> map, String key) {
        Integer v = map.get(key);
        return v == null ? 0 : v;
    }

    static String encodeBase64(byte[] input) {
        final char[] alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/".toCharArray();
        StringBuilder sb = new StringBuilder(((input.length + 2) / 3) * 4);
        int i = 0;
        while (i < input.length) {
            int b0 = input[i++] & 0xff;
            int b1 = i < input.length ? (input[i++] & 0xff) : -1;
            int b2 = i < input.length ? (input[i++] & 0xff) : -1;
            sb.append(alphabet[b0 >>> 2]);
            if (b1 < 0) {
                sb.append(alphabet[(b0 & 0x03) << 4]).append("==");
            } else if (b2 < 0) {
                sb.append(alphabet[((b0 & 0x03) << 4) | (b1 >>> 4)]);
                sb.append(alphabet[(b1 & 0x0f) << 2]).append('=');
            } else {
                sb.append(alphabet[((b0 & 0x03) << 4) | (b1 >>> 4)]);
                sb.append(alphabet[((b1 & 0x0f) << 2) | (b2 >>> 6)]);
                sb.append(alphabet[b2 & 0x3f]);
            }
        }
        return sb.toString();
    }

    private static byte[] readFileBytes(File file) throws IOException {
        try (FileInputStream in = new FileInputStream(file);
             ByteArrayOutputStream out = new ByteArrayOutputStream()) {
            byte[] buf = new byte[8192];
            int read;
            while ((read = in.read(buf)) != -1) {
                out.write(buf, 0, read);
            }
            return out.toByteArray();
        }
    }
}
