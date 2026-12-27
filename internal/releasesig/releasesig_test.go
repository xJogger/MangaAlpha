package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const contractDir = "../../tests/contracts/release_signing"

type contractManifest struct {
	CanonicalPreimage struct {
		Domain string `json:"domain"`
	} `json:"canonicalPreimage"`
	MirrorPolicy struct {
		MaxFileBytes       int64 `json:"maxFileBytes"`
		AssetPolicyVectors struct {
			Allowed []struct {
				Repo      string `json:"repo"`
				Asset     string `json:"asset"`
				SizeBytes int64  `json:"sizeBytes"`
			} `json:"allowed"`
			Rejected []struct {
				Repo      string `json:"repo"`
				Asset     string `json:"asset"`
				SizeBytes int64  `json:"sizeBytes"`
				Reason    string `json:"reason"`
			} `json:"rejected"`
		} `json:"assetPolicyVectors"`
	} `json:"mirrorPolicy"`
}

type goldenVectorCase struct {
	Name                 string `json:"name"`
	Category             string `json:"category"`
	Description          string `json:"description"`
	Repo                 string `json:"repo"`
	Tag                  string `json:"tag"`
	TargetAsset          string `json:"targetAsset"`
	PublicKeyHex         string `json:"publicKeyHex"`
	SHA256SUMS           string `json:"sha256sums"`
	SignatureHex         string `json:"signatureHex"`
	ExpectedValid        bool   `json:"expectedValid"`
	ExpectedAssetSHA256  string `json:"expectedAssetSha256"`
	ExpectedRejectReason string `json:"expectedRejectReason"`
}

type goldenVectorsFile struct {
	TestOnlyDoNotUseInProduction bool   `json:"test_only_do_not_use_in_production"`
	CanonicalDomain              string `json:"canonicalDomain"`
	SyntheticTestKey             struct {
		KeyID        string `json:"keyId"`
		SeedHex      string `json:"seedHex"`
		PublicKeyHex string `json:"publicKeyHex"`
	} `json:"syntheticTestKey"`
	Cases []goldenVectorCase `json:"cases"`
}

func loadGoldenVectors(t *testing.T) (contractManifest, goldenVectorsFile) {
	t.Helper()
	mRaw, err := os.ReadFile(filepath.Join(contractDir, "schema_manifest.json"))
	if err != nil {
		t.Fatalf("read schema_manifest.json: %v", err)
	}
	var m contractManifest
	if err := json.Unmarshal(mRaw, &m); err != nil {
		t.Fatalf("unmarshal schema_manifest.json: %v", err)
	}
	vRaw, err := os.ReadFile(filepath.Join(contractDir, "ed25519_verification_vectors.golden.json"))
	if err != nil {
		t.Fatalf("read ed25519_verification_vectors.golden.json: %v", err)
	}
	var g goldenVectorsFile
	if err := json.Unmarshal(vRaw, &g); err != nil {
		t.Fatalf("unmarshal ed25519_verification_vectors.golden.json: %v", err)
	}
	return m, g
}

func TestProductionKeyringRejectsSyntheticAndWeakKeys(t *testing.T) {
	_, golden := loadGoldenVectors(t)

	if !HasTrustedProductionKeys() {
		t.Fatal("HasTrustedProductionKeys() = false, want true")
	}
	keys := TrustedPublicKeys()
	if len(keys) != 1 {
		t.Fatalf("production keyring len = %d, want 1", len(keys))
	}
	gotPubHex, ok := keys[ProductionKeyID]
	if !ok || gotPubHex != ProductionPublicKeyHex {
		t.Fatalf("production keyring[%q] = %q, want %q", ProductionKeyID, gotPubHex, ProductionPublicKeyHex)
	}

	// Ensure mutating the returned map cannot poison subsequent calls.
	keys["evil"] = golden.SyntheticTestKey.PublicKeyHex
	if _, leaked := TrustedPublicKeys()["evil"]; leaked {
		t.Fatal("TrustedPublicKeys() must return a defensive copy")
	}

	// Production keyring must NEVER contain the synthetic golden test key or any weak/RFC8032 test key.
	forbiddenPubs := []string{
		golden.SyntheticTestKey.PublicKeyHex,
		"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a", // RFC 8032 vector 1
		"3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c", // RFC 8032 vector 2
		strings.Repeat("00", 32),
	}
	for id, pubHex := range TrustedPublicKeys() {
		for _, bad := range forbiddenPubs {
			if strings.EqualFold(pubHex, bad) {
				t.Fatalf("production keyring key %q must never use synthetic/weak public key %s", id, bad)
			}
		}
		pubBytes, err := DecodePublicKeyHex(pubHex)
		if err != nil {
			t.Fatalf("decode production key %q: %v", id, err)
		}
		if err := ValidatePublicKey(pubBytes); err != nil {
			t.Fatalf("production key %q failed strict Ed25519 validation: %v", id, err)
		}
	}
}

func TestGoldenEd25519VerificationVectorsAll18(t *testing.T) {
	manifest, golden := loadGoldenVectors(t)
	if manifest.CanonicalPreimage.Domain != Domain || golden.CanonicalDomain != Domain {
		t.Fatalf("domain mismatch: manifest=%q golden=%q pkg=%q", manifest.CanonicalPreimage.Domain, golden.CanonicalDomain, Domain)
	}
	if len(golden.Cases) != 18 {
		t.Fatalf("expected 18 golden verification vectors, got %d", len(golden.Cases))
	}

	checkErrForReason := func(t *testing.T, reason string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("expected error for reason %q, got nil", reason)
		}
		switch reason {
		case "signature_invalid", "version_downgrade_replay", "cross_repo_replay":
			if !errors.Is(err, ErrSignatureInvalid) {
				t.Fatalf("reason %q: got err %v, want ErrSignatureInvalid", reason, err)
			}
		case "duplicate_conflicting_asset":
			if !errors.Is(err, ErrDuplicateAsset) {
				t.Fatalf("reason %q: got err %v, want ErrDuplicateAsset", reason, err)
			}
		case "path_traversal":
			if !errors.Is(err, ErrPathTraversal) {
				t.Fatalf("reason %q: got err %v, want ErrPathTraversal", reason, err)
			}
		case "malleable_s_ge_l":
			if !errors.Is(err, ErrMalleableSignature) {
				t.Fatalf("reason %q: got err %v, want ErrMalleableSignature", reason, err)
			}
		case "non_canonical_point_y_ge_p":
			if !errors.Is(err, ErrNonCanonicalPoint) {
				t.Fatalf("reason %q: got err %v, want ErrNonCanonicalPoint", reason, err)
			}
		case "low_order_point":
			if !errors.Is(err, ErrLowOrderPublicKey) {
				t.Fatalf("reason %q: got err %v, want ErrLowOrderPublicKey", reason, err)
			}
		case "low_order_signature_r":
			if !errors.Is(err, ErrLowOrderSignatureR) {
				t.Fatalf("reason %q: got err %v, want ErrLowOrderSignatureR", reason, err)
			}
		case "non_canonical_negative_zero_x":
			if !errors.Is(err, ErrNonCanonicalNegativeZero) {
				t.Fatalf("reason %q: got err %v, want ErrNonCanonicalNegativeZero", reason, err)
			}
		case "malformed_signature_length":
			if !errors.Is(err, ErrMalformedSignature) {
				t.Fatalf("reason %q: got err %v, want ErrMalformedSignature", reason, err)
			}
		default:
			t.Fatalf("unhandled golden reject reason %q (err=%v)", reason, err)
		}
	}

	for _, tc := range golden.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			pubBytes, err := hex.DecodeString(tc.PublicKeyHex)
			if err != nil {
				t.Fatalf("decode publicKeyHex: %v", err)
			}
			sigBytes, err := hex.DecodeString(tc.SignatureHex)
			if err != nil {
				t.Fatalf("decode signatureHex: %v", err)
			}
			rawSums := []byte(tc.SHA256SUMS)

			// 1. Direct strict raw verification.
			entries, rawErr := VerifyRawSignature(pubBytes, tc.Repo, tc.Tag, rawSums, sigBytes)
			if tc.ExpectedValid {
				if rawErr != nil {
					t.Fatalf("VerifyRawSignature unexpectedly rejected valid vector: %v", rawErr)
				}
				if got := entries[tc.TargetAsset]; got != tc.ExpectedAssetSHA256 {
					t.Fatalf("asset sha256 = %q, want %q", got, tc.ExpectedAssetSHA256)
				}
			} else {
				checkErrForReason(t, tc.ExpectedRejectReason, rawErr)
			}

			// 2. Full MA-REL-SIG-V1 text envelope verification via VerifyWithKeys.
			sumsDigest := sha256.Sum256(rawSums)
			textEnv := []byte(fmt.Sprintf("%s\nKeyID: %s\nRepo: %s\nTag: %s\nFile: %s\nSHA256: %s\nSig: %s\n",
				EnvelopeHeader,
				golden.SyntheticTestKey.KeyID,
				tc.Repo,
				tc.Tag,
				DefaultManifestFilename,
				hex.EncodeToString(sumsDigest[:]),
				tc.SignatureHex,
			))
			testKeys := map[string]string{
				golden.SyntheticTestKey.KeyID: tc.PublicKeyHex,
			}
			verified, envErr := VerifyWithKeys(rawSums, textEnv, tc.Repo, tc.Tag, testKeys)
			if tc.ExpectedValid {
				if envErr != nil {
					t.Fatalf("VerifyWithKeys(MA-REL-SIG-V1) failed: %v", envErr)
				}
				gotHash, aErr := verified.AssetSHA256(tc.TargetAsset)
				if aErr != nil || gotHash != tc.ExpectedAssetSHA256 {
					t.Fatalf("verified.AssetSHA256 = (%q, %v), want %q", gotHash, aErr, tc.ExpectedAssetSHA256)
				}

				// 3. Also confirm Contract #5 §2.1 JSON envelope with Base64 signature verifies identically.
				jsonEnv, _ := json.Marshal(map[string]string{
					"schema":           Domain,
					"repo":             tc.Repo,
					"tag":              tc.Tag,
					"keyId":            golden.SyntheticTestKey.KeyID,
					"signedAt":         "2026-12-26T00:00:00Z",
					"sha256sumsSha256": hex.EncodeToString(sumsDigest[:]),
					"signature":        base64.StdEncoding.EncodeToString(sigBytes),
				})
				verifiedJSON, jErr := VerifyWithKeys(rawSums, jsonEnv, tc.Repo, tc.Tag, testKeys)
				if jErr != nil {
					t.Fatalf("VerifyWithKeys(JSON envelope) failed: %v", jErr)
				}
				if gotJSONHash, _ := verifiedJSON.AssetSHA256(tc.TargetAsset); gotJSONHash != tc.ExpectedAssetSHA256 {
					t.Fatalf("JSON envelope AssetSHA256 = %q, want %q", gotJSONHash, tc.ExpectedAssetSHA256)
				}

				// 4. Production Verify() MUST reject synthetic test key!
				if _, prodErr := Verify(rawSums, textEnv, tc.Repo, tc.Tag); !errors.Is(prodErr, ErrUnknownKeyID) {
					t.Fatalf("production Verify() must reject synthetic keyId, got %v", prodErr)
				}
			} else {
				checkErrForReason(t, tc.ExpectedRejectReason, envErr)
			}
		})
	}
}

func TestGoldenMirrorAssetPolicyVectors(t *testing.T) {
	manifest, _ := loadGoldenVectors(t)
	if manifest.MirrorPolicy.MaxFileBytes != MaxMirrorAssetBytes {
		t.Fatalf("MaxMirrorAssetBytes = %d, manifest has %d", MaxMirrorAssetBytes, manifest.MirrorPolicy.MaxFileBytes)
	}
	for _, v := range manifest.MirrorPolicy.AssetPolicyVectors.Allowed {
		if err := ValidateMirrorAsset(v.Repo, v.Asset, v.SizeBytes); err != nil {
			t.Fatalf("allowed vector (%s, %s, %d) rejected: %v", v.Repo, v.Asset, v.SizeBytes, err)
		}
	}
	for _, v := range manifest.MirrorPolicy.AssetPolicyVectors.Rejected {
		if err := ValidateMirrorAsset(v.Repo, v.Asset, v.SizeBytes); err == nil {
			t.Fatalf("rejected vector (%s, %s, %d, reason=%s) unexpectedly allowed", v.Repo, v.Asset, v.SizeBytes, v.Reason)
		}
	}
}

func TestKopluginMirrorAssetAllowlistAndMaliciousRejection(t *testing.T) {
	allowed := []string{
		"mangaalpha.koplugin.zip",
		"mangaalpha.koplugin-v0.2.0.zip",
		"mangaalpha.koplugin-v1.0.0.zip",
		"SHA256SUMS",
		"SHA256SUMS.sig",
	}
	for _, name := range allowed {
		if err := ValidateMirrorAssetName(KopluginRepo, name); err != nil {
			t.Fatalf("KopluginRepo allowed asset %q unexpectedly rejected: %v", name, err)
		}
		if err := ValidateMirrorAsset(KopluginRepo, name, 250000); err != nil {
			t.Fatalf("KopluginRepo ValidateMirrorAsset(%q) unexpectedly rejected: %v", name, err)
		}
	}

	rejected := []struct {
		repo string
		name string
		size int64
	}{
		{KopluginRepo, "mangaalpha.koplugin-v01.0.0.zip", 1024},
		{KopluginRepo, "mangaalpha.koplugin-v1.0.0-rc1.zip", 1024},
		{KopluginRepo, "mangaalpha.koplugin-latest.zip", 1024},
		{KopluginRepo, "mangaalpha.koplugin-evil.zip", 1024},
		{KopluginRepo, "mangaalpha.koplugin.zip.bak", 1024},
		{KopluginRepo, "mangaalpha.koplugin.tar.gz", 1024},
		{KopluginRepo, "mangaalpha.koplugin.db", 1024},
		{KopluginRepo, "mangaalpha.koplugin.sqlite", 1024},
		{KopluginRepo, "../mangaalpha.koplugin.zip", 1024},
		{KopluginRepo, "mangaalpha-arm64.apk", 1024},
		{KopluginRepo, "mangaalpha.koplugin.zip", MaxMirrorAssetBytes + 1},
		{DefaultRepo, "mangaalpha.koplugin.zip", 1024},
	}
	for _, tc := range rejected {
		if err := ValidateMirrorAsset(tc.repo, tc.name, tc.size); err == nil {
			t.Fatalf("expected ValidateMirrorAsset(%q, %q, %d) to be rejected", tc.repo, tc.name, tc.size)
		}
	}
}

func TestRFC8032OfficialVectors(t *testing.T) {
	// RFC 8032 §7.1 Test Vector 1 (empty message) & Test Vector 2 (1-byte message 0x72).
	vectors := []struct {
		name    string
		seedHex string
		pubHex  string
		msgHex  string
		sigHex  string
	}{
		{
			name:    "rfc8032_tv1_empty",
			seedHex: "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60",
			pubHex:  "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a",
			msgHex:  "",
			sigHex:  "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b",
		},
		{
			name:    "rfc8032_tv2_1byte",
			seedHex: "4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb",
			pubHex:  "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c",
			msgHex:  "72",
			sigHex:  "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00",
		},
	}
	for _, tv := range vectors {
		t.Run(tv.name, func(t *testing.T) {
			seed, _ := hex.DecodeString(tv.seedHex)
			wantPub, _ := hex.DecodeString(tv.pubHex)
			msg, _ := hex.DecodeString(tv.msgHex)
			wantSig, _ := hex.DecodeString(tv.sigHex)

			priv := ed25519.NewKeyFromSeed(seed)
			gotPub := priv.Public().(ed25519.PublicKey)
			if hex.EncodeToString(gotPub) != tv.pubHex {
				t.Fatalf("pubkey = %x, want %s", gotPub, tv.pubHex)
			}
			if err := ValidatePublicKey(gotPub); err != nil {
				t.Fatalf("ValidatePublicKey failed: %v", err)
			}
			gotSig := ed25519.Sign(priv, msg)
			if hex.EncodeToString(gotSig) != tv.sigHex {
				t.Fatalf("sig = %x, want %s", gotSig, tv.sigHex)
			}
			if err := validateStrictSignature(wantSig); err != nil {
				t.Fatalf("validateStrictSignature failed: %v", err)
			}
			if !ed25519.Verify(wantPub, msg, wantSig) {
				t.Fatal("ed25519.Verify failed on RFC 8032 vector")
			}
		})
	}
}

func TestSignParseVerifyEnvelopeAndTamperMatrix(t *testing.T) {
	_, golden := loadGoldenVectors(t)
	seed, err := hex.DecodeString(golden.SyntheticTestKey.SeedHex)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{
		golden.SyntheticTestKey.KeyID: golden.SyntheticTestKey.PublicKeyHex,
	}
	sums := []byte("1111111111111111111111111111111111111111111111111111111111111111  mangaalpha_v4.10.0_linux_amd64.tar.gz\n")

	envBytes, env, err := Sign(DefaultRepo, "v4.10.0", golden.SyntheticTestKey.KeyID, seed, sums)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	if !strings.HasPrefix(string(envBytes), EnvelopeHeader+"\n") {
		t.Fatalf("expected %s header, got:\n%s", EnvelopeHeader, string(envBytes))
	}

	verified, err := VerifyWithKeys(sums, envBytes, DefaultRepo, "v4.10.0", keys)
	if err != nil {
		t.Fatalf("VerifyWithKeys failed: %v", err)
	}
	if h, err := verified.AssetSHA256("mangaalpha_v4.10.0_linux_amd64.tar.gz"); err != nil || h != strings.Repeat("1", 64) {
		t.Fatalf("AssetSHA256 = (%q, %v)", h, err)
	}

	// Verify envelope tag mismatch, repo mismatch, digest mismatch, unknown key, unknown/duplicate fields, oversized envelope.
	if _, err := VerifyWithKeys(sums, envBytes, DefaultRepo, "v4.11.0", keys); !errors.Is(err, ErrTagMismatch) {
		t.Fatalf("expected ErrTagMismatch, got %v", err)
	}
	if _, err := VerifyWithKeys(sums, envBytes, KopluginRepo, "v4.10.0", keys); !errors.Is(err, ErrRepoMismatch) {
		t.Fatalf("expected ErrRepoMismatch, got %v", err)
	}
	tamperedSums := append([]byte(nil), sums...)
	tamperedSums[0] = '2'
	if _, err := VerifyWithKeys(tamperedSums, envBytes, DefaultRepo, "v4.10.0", keys); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch, got %v", err)
	}
	if _, err := VerifyWithKeys(sums, envBytes, DefaultRepo, "v4.10.0", map[string]string{"other": golden.SyntheticTestKey.PublicKeyHex}); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("expected ErrUnknownKeyID, got %v", err)
	}

	badEnvelopes := []struct {
		name string
		raw  []byte
		want error
	}{
		{"wrong_header", []byte("BAD-HEADER\nKeyID: a\n"), ErrMalformedEnvelope},
		{"unknown_field", append(append([]byte(nil), envBytes...), []byte("Extra: evil\n")...), ErrMalformedEnvelope},
		{"duplicate_field", append(append([]byte(nil), envBytes...), []byte("Tag: v4.10.0\n")...), ErrMalformedEnvelope},
		{"wrong_file", []byte(strings.Replace(string(envBytes), "File: SHA256SUMS", "File: OTHER", 1)), ErrEnvelopeFieldMismatch},
		{"oversized", bytes.Repeat([]byte("A"), MaxEnvelopeBytes+1), ErrMalformedEnvelope},
		{"json_duplicate_key", []byte(`{"schema":"mangaalpha-release-sig-v1","repo":"xJogger/MangaAlpha","tag":"v4.10.0","tag":"v4.9.0","keyId":"k","sha256sumsSha256":"` + env.SHA256 + `","signature":"` + env.SigHex + `"}`), ErrMalformedEnvelope},
		{"json_unknown_key", []byte(`{"schema":"mangaalpha-release-sig-v1","repo":"xJogger/MangaAlpha","tag":"v4.10.0","keyId":"k","extra":"x","sha256sumsSha256":"` + env.SHA256 + `","signature":"` + env.SigHex + `"}`), ErrMalformedEnvelope},
	}
	for _, tc := range badEnvelopes {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseEnvelope(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("ParseEnvelope(%s) err = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}

func TestParsePrivateSeedZeroEchoOnError(t *testing.T) {
	_, golden := loadGoldenVectors(t)
	seed, _ := hex.DecodeString(golden.SyntheticTestKey.SeedHex)

	formatted, err := FormatPrivateSeed("ma-rel-2026-01", seed)
	if err != nil {
		t.Fatalf("FormatPrivateSeed: %v", err)
	}
	gotKeyID, gotSeed, err := ParsePrivateSeed(formatted)
	if err != nil || gotKeyID != "ma-rel-2026-01" || hex.EncodeToString(gotSeed) != golden.SyntheticTestKey.SeedHex {
		t.Fatalf("ParsePrivateSeed(structured) = (%q, %x, %v)", gotKeyID, gotSeed, err)
	}

	gotKeyID2, gotSeed2, err := ParsePrivateSeed(golden.SyntheticTestKey.SeedHex)
	if err != nil || gotKeyID2 != "" || hex.EncodeToString(gotSeed2) != golden.SyntheticTestKey.SeedHex {
		t.Fatalf("ParsePrivateSeed(raw64) = (%q, %x, %v)", gotKeyID2, gotSeed2, err)
	}

	// Ensure malformed secret inputs are NEVER echoed in error text.
	canary := "SUPER_SECRET_CANARY_DO_NOT_ECHO_1234567890"
	for _, bad := range []string{
		canary,
		SeedPrefix + ":ma-rel-2026-01:" + canary,
		SeedPrefix + ":ma-rel-2026-01:" + strings.Repeat("z", 64),
	} {
		_, _, err := ParsePrivateSeed(bad)
		if err == nil {
			t.Fatalf("expected error for malformed seed input")
		}
		if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "zzzzzz") {
			t.Fatalf("ParsePrivateSeed leaked secret material in error: %v", err)
		}
	}
}

func TestKopluginDualOrgAllowlistAndCrossRepoIsolation(t *testing.T) {
	t.Parallel()

	_, golden := loadGoldenVectors(t)
	seed, err := hex.DecodeString(golden.SyntheticTestKey.SeedHex)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{
		golden.SyntheticTestKey.KeyID: golden.SyntheticTestKey.PublicKeyHex,
	}
	sums := []byte("7777777777777777777777777777777777777777777777777777777777777777  mangaalpha.koplugin-v1.0.0.zip\n")

	// Both xJogger/mangaalpha.koplugin and mangaalpha/mangaalpha.koplugin are allowlisted.
	for _, repo := range []string{KopluginRepo, KopluginOrgRepo} {
		if err := ValidateRepo(repo); err != nil {
			t.Fatalf("ValidateRepo(%q) failed: %v", repo, err)
		}
		for _, asset := range []string{"mangaalpha.koplugin.zip", "mangaalpha.koplugin-v1.0.0.zip", "SHA256SUMS", "SHA256SUMS.sig"} {
			if err := ValidateMirrorAsset(repo, asset, 250000); err != nil {
				t.Fatalf("ValidateMirrorAsset(%q, %q) failed: %v", repo, asset, err)
			}
		}
		if err := ValidateMirrorAsset(repo, "mangaalpha-arm64.apk", 250000); err == nil {
			t.Fatalf("ValidateMirrorAsset(%q, apk) should fail", repo)
		}
		envBytes, _, err := Sign(repo, "v1.0.0", golden.SyntheticTestKey.KeyID, seed, sums)
		if err != nil {
			t.Fatalf("Sign(%q) failed: %v", repo, err)
		}
		verified, err := VerifyWithKeys(sums, envBytes, repo, "v1.0.0", keys)
		if err != nil {
			t.Fatalf("VerifyWithKeys(%q) failed: %v", repo, err)
		}
		if got, err := verified.AssetSHA256("mangaalpha.koplugin-v1.0.0.zip"); err != nil || got != strings.Repeat("7", 64) {
			t.Fatalf("AssetSHA256(%q) = (%q, %v)", repo, got, err)
		}
	}

	// Cross-repo replay between xJogger/mangaalpha.koplugin and mangaalpha/mangaalpha.koplugin MUST fail.
	orgEnv, _, err := Sign(KopluginOrgRepo, "v1.0.0", golden.SyntheticTestKey.KeyID, seed, sums)
	if err != nil {
		t.Fatalf("Sign(KopluginOrgRepo): %v", err)
	}
	if _, err := VerifyWithKeys(sums, orgEnv, KopluginRepo, "v1.0.0", keys); !errors.Is(err, ErrRepoMismatch) {
		t.Fatalf("replay KopluginOrgRepo -> KopluginRepo err = %v, want ErrRepoMismatch", err)
	}
	if _, err := VerifyWithKeys(sums, orgEnv, DefaultRepo, "v1.0.0", keys); !errors.Is(err, ErrRepoMismatch) {
		t.Fatalf("replay KopluginOrgRepo -> DefaultRepo err = %v, want ErrRepoMismatch", err)
	}

	// Arbitrary repositories remain strictly rejected.
	for _, badRepo := range []string{
		"evil/mangaalpha.koplugin",
		"mangaalpha/MangaAlpha",
		"other/repo",
		"MangaAlpha/mangaalpha.koplugin",
	} {
		if err := ValidateRepo(badRepo); !errors.Is(err, ErrDisallowedRepo) {
			t.Errorf("ValidateRepo(%q) = %v, want ErrDisallowedRepo", badRepo, err)
		}
		if err := ValidateMirrorAsset(badRepo, "mangaalpha.koplugin.zip", 1024); !errors.Is(err, ErrMirrorAssetDisallowed) {
			t.Errorf("ValidateMirrorAsset(%q) = %v, want ErrMirrorAssetDisallowed", badRepo, err)
		}
	}
}

func TestEd25519ExactGroupOrderBoundarySEqualsL(t *testing.T) {
	t.Parallel()

	_, golden := loadGoldenVectors(t)
	seed, err := hex.DecodeString(golden.SyntheticTestKey.SeedHex)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := DecodePublicKeyHex(golden.SyntheticTestKey.PublicKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	sums := []byte("1111111111111111111111111111111111111111111111111111111111111111  mangaalpha_v4.10.0_linux_amd64.tar.gz\n")
	preimage, sumHex, err := BuildCanonicalPreimage(DefaultRepo, "v4.10.0", sums)
	if err != nil {
		t.Fatal(err)
	}

	// Derive a valid canonical non-low-order R (lower 32 bytes) from a genuine signature.
	validSig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), preimage)

	// Construct exact boundary 64B signature where upper 32 bytes S == L (little-endian group order).
	sigExactL := make([]byte, ed25519.SignatureSize)
	copy(sigExactL[:32], validSig[:32])
	copy(sigExactL[32:], ed25519OrderLLE[:])

	if isCanonicalScalarS(sigExactL[32:]) {
		t.Fatal("isCanonicalScalarS(S == L) = true, want false")
	}
	// S == L - 1 must be canonical; S == L + 1 must be non-canonical.
	sMinus1 := ed25519OrderLLE
	sMinus1[0]--
	if !isCanonicalScalarS(sMinus1[:]) {
		t.Fatal("isCanonicalScalarS(S == L - 1) = false, want true")
	}
	sPlus1 := ed25519OrderLLE
	sPlus1[0]++
	if isCanonicalScalarS(sPlus1[:]) {
		t.Fatal("isCanonicalScalarS(S == L + 1) = true, want false")
	}

	if err := validateStrictSignature(sigExactL); !errors.Is(err, ErrMalleableSignature) {
		t.Fatalf("validateStrictSignature(S == L) = %v, want ErrMalleableSignature", err)
	}
	if _, err := VerifyRawSignature(pub, DefaultRepo, "v4.10.0", sums, sigExactL); !errors.Is(err, ErrMalleableSignature) {
		t.Fatalf("VerifyRawSignature(S == L) = %v, want ErrMalleableSignature", err)
	}

	envExactL := []byte(fmt.Sprintf("%s\nKeyID: %s\nRepo: %s\nTag: %s\nFile: %s\nSHA256: %s\nSig: %s\n",
		EnvelopeHeader,
		golden.SyntheticTestKey.KeyID,
		DefaultRepo,
		"v4.10.0",
		DefaultManifestFilename,
		sumHex,
		hex.EncodeToString(sigExactL),
	))
	keys := map[string]string{golden.SyntheticTestKey.KeyID: golden.SyntheticTestKey.PublicKeyHex}
	if _, err := VerifyWithKeys(sums, envExactL, DefaultRepo, "v4.10.0", keys); !errors.Is(err, ErrMalleableSignature) {
		t.Fatalf("VerifyWithKeys(S == L) = %v, want ErrMalleableSignature", err)
	}
}
