package diagnostics

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

const contractReleaseSigningDir = "../../tests/contracts/release_signing"

var reReleaseContractHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

type releaseSigningAssetPolicyVector struct {
	Repo      string `json:"repo"`
	Asset     string `json:"asset"`
	SizeBytes int64  `json:"sizeBytes"`
	Reason    string `json:"reason,omitempty"`
}

type releaseSigningManifest struct {
	ContractVersion   string `json:"contractVersion"`
	SchemaVersion     string `json:"schemaVersion"`
	CanonicalPreimage struct {
		Domain       string   `json:"domain"`
		Format       string   `json:"format"`
		LineEnding   string   `json:"lineEnding"`
		Encoding     string   `json:"encoding"`
		Fields       []string `json:"fields"`
		AllowedRepos []string `json:"allowedRepos"`
		TagPattern   string   `json:"tagPattern"`
	} `json:"canonicalPreimage"`
	StrictVerificationRules struct {
		Algorithm                            string   `json:"algorithm"`
		PublicKeyBytes                       int      `json:"publicKeyBytes"`
		SignatureBytes                       int      `json:"signatureBytes"`
		RejectMalleableSGeL                  bool     `json:"rejectMalleableSGeL"`
		RejectNonCanonicalYGeP               bool     `json:"rejectNonCanonicalYGeP"`
		RejectNonCanonicalNegativeZeroX      bool     `json:"rejectNonCanonicalNegativeZeroX"`
		RejectLowOrderPublicKeys             bool     `json:"rejectLowOrderPublicKeys"`
		RejectLowOrderSignatureR             bool     `json:"rejectLowOrderSignatureR"`
		OrderLBigEndianHex                   string   `json:"orderLBigEndianHex"`
		FieldPrimePBigEndianHex              string   `json:"fieldPrimePBigEndianHex"`
		ForbiddenLowOrderPointsHex           []string `json:"forbiddenLowOrderPointsHex"`
		ForbiddenNonCanonicalNegativeZeroHex []string `json:"forbiddenNonCanonicalNegativeZeroPointsHex"`
	} `json:"strictVerificationRules"`
	MirrorPolicy struct {
		MaxFileBytes         int64               `json:"maxFileBytes"`
		ForbiddenExtensions  []string            `json:"forbiddenExtensions"`
		ForbiddenSubstrings  []string            `json:"forbiddenSubstrings"`
		AllowedAssetPatterns map[string][]string `json:"allowedAssetPatterns"`
		AssetPolicyVectors   struct {
			Allowed  []releaseSigningAssetPolicyVector `json:"allowed"`
			Rejected []releaseSigningAssetPolicyVector `json:"rejected"`
		} `json:"assetPolicyVectors"`
	} `json:"mirrorPolicy"`
	RequiredFields map[string][]string `json:"requiredFields"`
	Files          map[string]string   `json:"files"`
}

type releaseSigningVectorCase struct {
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
	ExpectedAssetSHA256  string `json:"expectedAssetSha256,omitempty"`
	ExpectedRejectReason string `json:"expectedRejectReason,omitempty"`
}

type releaseSigningVectorsGolden struct {
	TestOnlyDoNotUseInProduction bool   `json:"test_only_do_not_use_in_production"`
	CanonicalDomain              string `json:"canonicalDomain"`
	SyntheticTestKey             struct {
		TestOnlyDoNotUseInProduction bool   `json:"test_only_do_not_use_in_production"`
		KeyID                        string `json:"keyId"`
		Algorithm                    string `json:"algorithm"`
		SeedHex                      string `json:"seedHex"`
		PublicKeyHex                 string `json:"publicKeyHex"`
	} `json:"syntheticTestKey"`
	Cases []releaseSigningVectorCase `json:"cases"`
}

func readReleaseSigningContractFile(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join(contractReleaseSigningDir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("release_signing fixture %s must end with a trailing newline", name)
	}
	return raw
}

func decodeReleaseSigningStrictJSON(raw []byte, dst any) error {
	if err := checkErrorCodesJSONNoDuplicateKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON token")
		}
		return err
	}
	return nil
}

func assertReleaseSigningRequiredPaths(t *testing.T, label string, rawJSON []byte, requiredPaths []string) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		t.Fatalf("%s: unmarshal map: %v", label, err)
	}
	for _, dotPath := range requiredPaths {
		parts := strings.Split(dotPath, ".")
		var cur any = root
		for i, part := range parts {
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s: required field %q parent %q is not a JSON object", label, dotPath, strings.Join(parts[:i], "."))
			}
			val, exists := obj[part]
			if !exists {
				t.Fatalf("%s: missing required field %q", label, dotPath)
			}
			if val == nil {
				t.Fatalf("%s: required field %q must not be null", label, dotPath)
			}
			cur = val
		}
	}
}

func le32ToBigInt(b []byte) *big.Int {
	rev := make([]byte, len(b))
	for i := range b {
		rev[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(rev)
}

func encodedPointY(encoded []byte) *big.Int {
	cp := append([]byte(nil), encoded...)
	cp[31] &= 0x7f // strip sign bit of x
	return le32ToBigInt(cp)
}

// isNonCanonicalNegativeZeroX reports whether encoded is an RFC 8032 §5.1.3
// non-canonical point encoding with x == 0 and xSign == 1 (y == 1 or y == p - 1).
func isNonCanonicalNegativeZeroX(encoded []byte, fieldP *big.Int) bool {
	if len(encoded) != 32 || (encoded[31]&0x80) == 0 {
		return false
	}
	y := encodedPointY(encoded)
	if y.Cmp(big.NewInt(1)) == 0 {
		return true
	}
	pMinus1 := new(big.Int).Sub(fieldP, big.NewInt(1))
	return y.Cmp(pMinus1) == 0
}

// verifyEd25519LowOrderPoint checks mathematically that the 32-byte compressed point
// lies on -x^2 + y^2 = 1 + d*x^2*y^2 (mod p) and satisfies 8*P == (0, 1).
func verifyEd25519LowOrderPoint(t *testing.T, encodedHex string, p *big.Int) {
	t.Helper()
	raw, err := hex.DecodeString(encodedHex)
	if err != nil || len(raw) != 32 {
		t.Fatalf("invalid 32-byte point hex %q: %v", encodedHex, err)
	}
	y := encodedPointY(raw)
	if y.Cmp(p) >= 0 {
		t.Fatalf("low-order point %s has non-canonical y >= p", encodedHex)
	}
	xSign := (raw[31] >> 7) & 1

	// d = -121665 * inv(121666) mod p
	numD := new(big.Int).Sub(p, big.NewInt(121665))
	denD := new(big.Int).ModInverse(big.NewInt(121666), p)
	d := new(big.Int).Mod(new(big.Int).Mul(numD, denD), p)

	// x^2 = (y^2 - 1) / (d*y^2 + 1) mod p
	y2 := new(big.Int).Mod(new(big.Int).Mul(y, y), p)
	u := new(big.Int).Mod(new(big.Int).Sub(y2, big.NewInt(1)), p)
	if u.Sign() < 0 {
		u.Add(u, p)
	}
	v := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(d, y2), big.NewInt(1)), p)
	vInv := new(big.Int).ModInverse(v, p)
	x2 := new(big.Int).Mod(new(big.Int).Mul(u, vInv), p)
	x := new(big.Int).ModSqrt(x2, p)
	if x == nil {
		t.Fatalf("low-order point %s has no square root x on Ed25519 curve", encodedHex)
	}
	if x.Sign() == 0 && xSign == 1 {
		t.Fatalf("low-order point %s has non-canonical negative zero x", encodedHex)
	}
	if x.Bit(0) != uint(xSign) {
		x = new(big.Int).Sub(p, x)
	}

	// Affine twisted Edwards point addition: a = -1
	addPt := func(x1, y1, x2, y2 *big.Int) (*big.Int, *big.Int) {
		x1y2 := new(big.Int).Mul(x1, y2)
		y1x2 := new(big.Int).Mul(y1, x2)
		y1y2 := new(big.Int).Mul(y1, y2)
		x1x2 := new(big.Int).Mul(x1, x2)
		tTerm := new(big.Int).Mod(new(big.Int).Mul(d, new(big.Int).Mul(x1x2, y1y2)), p)

		xNum := new(big.Int).Mod(new(big.Int).Add(x1y2, y1x2), p)
		xDen := new(big.Int).Mod(new(big.Int).Add(big.NewInt(1), tTerm), p)
		yNum := new(big.Int).Mod(new(big.Int).Add(y1y2, x1x2), p)
		yDen := new(big.Int).Mod(new(big.Int).Sub(big.NewInt(1), tTerm), p)
		if yDen.Sign() < 0 {
			yDen.Add(yDen, p)
		}
		rx := new(big.Int).Mod(new(big.Int).Mul(xNum, new(big.Int).ModInverse(xDen, p)), p)
		ry := new(big.Int).Mod(new(big.Int).Mul(yNum, new(big.Int).ModInverse(yDen, p)), p)
		return rx, ry
	}

	// Double three times to compute 8*P = 2*(2*(2*P)) and verify it equals identity (0, 1).
	px, py := x, y
	for range 3 {
		px, py = addPt(px, py, px, py)
	}
	if px.Sign() != 0 || py.Cmp(big.NewInt(1)) != 0 {
		t.Fatalf("point %s is NOT a low-order torsion point: 8*P = (%s, %s), want (0, 1)", encodedHex, px, py)
	}
}

func evaluateMirrorAssetPolicy(manifest releaseSigningManifest, repo, asset string, sizeBytes int64) error {
	if sizeBytes <= 0 || sizeBytes > manifest.MirrorPolicy.MaxFileBytes {
		return fmt.Errorf("size %d outside (0, %d]", sizeBytes, manifest.MirrorPolicy.MaxFileBytes)
	}
	if strings.Contains(asset, "..") || strings.ContainsAny(asset, `/\`) {
		return errors.New("path traversal forbidden")
	}
	lower := strings.ToLower(asset)
	for _, ext := range manifest.MirrorPolicy.ForbiddenExtensions {
		if strings.HasSuffix(lower, strings.ToLower(ext)) {
			return fmt.Errorf("forbidden extension %s", ext)
		}
	}
	for _, sub := range manifest.MirrorPolicy.ForbiddenSubstrings {
		if strings.Contains(lower, strings.ToLower(sub)) {
			return fmt.Errorf("forbidden community DB substring %s", sub)
		}
	}
	patterns, ok := manifest.MirrorPolicy.AllowedAssetPatterns[repo]
	if !ok {
		return fmt.Errorf("disallowed repo %q", repo)
	}
	for _, pat := range patterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("invalid pattern %q: %w", pat, err)
		}
		if re.MatchString(asset) {
			return nil
		}
	}
	return fmt.Errorf("asset %q does not match allowlist for repo %s", asset, repo)
}

func buildReleaseCanonicalPreimage(domain, repo, tag, sha256sums string) []byte {
	sum := sha256.Sum256([]byte(sha256sums))
	return []byte(fmt.Sprintf("%s\nrepo=%s\ntag=%s\nsha256sums_sha256=%s\n",
		domain, repo, tag, hex.EncodeToString(sum[:])))
}

func parseStrictReleaseSHA256SUMS(raw, targetAsset string) (string, string) {
	if strings.Contains(targetAsset, "..") || strings.ContainsAny(targetAsset, `/\`) {
		return "", "path_traversal"
	}
	entries := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return "", "malformed_sums_line"
		}
		digest := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if !reReleaseContractHex64.MatchString(digest) {
			return "", "malformed_sums_digest"
		}
		if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
			return "", "path_traversal"
		}
		if prev, exists := entries[name]; exists && prev != digest {
			return "", "duplicate_conflicting_asset"
		}
		entries[name] = digest
	}
	digest, ok := entries[targetAsset]
	if !ok {
		return "", "asset_not_found"
	}
	return digest, ""
}

func verifyReleaseVectorStrict(
	manifest releaseSigningManifest,
	orderL, fieldP *big.Int,
	lowOrderSet map[string]bool,
	tagRe *regexp.Regexp,
	vec releaseSigningVectorCase,
) (string, string) {
	if !slices.Contains(manifest.CanonicalPreimage.AllowedRepos, vec.Repo) {
		return "", "disallowed_repo"
	}
	if !tagRe.MatchString(vec.Tag) {
		return "", "invalid_tag"
	}

	pubBytes, err := hex.DecodeString(vec.PublicKeyHex)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return "", "malformed_public_key_length"
	}
	if encodedPointY(pubBytes).Cmp(fieldP) >= 0 {
		return "", "non_canonical_point_y_ge_p"
	}
	if manifest.StrictVerificationRules.RejectNonCanonicalNegativeZeroX && isNonCanonicalNegativeZeroX(pubBytes, fieldP) {
		return "", "non_canonical_negative_zero_x"
	}
	if manifest.StrictVerificationRules.RejectLowOrderPublicKeys && lowOrderSet[strings.ToLower(vec.PublicKeyHex)] {
		return "", "low_order_point"
	}

	sigBytes, err := hex.DecodeString(vec.SignatureHex)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return "", "malformed_signature_length"
	}
	rBytes := sigBytes[:32]
	sBytes := sigBytes[32:]
	if encodedPointY(rBytes).Cmp(fieldP) >= 0 {
		return "", "non_canonical_point_y_ge_p"
	}
	if manifest.StrictVerificationRules.RejectNonCanonicalNegativeZeroX && isNonCanonicalNegativeZeroX(rBytes, fieldP) {
		return "", "non_canonical_negative_zero_x"
	}
	if manifest.StrictVerificationRules.RejectLowOrderSignatureR && lowOrderSet[hex.EncodeToString(rBytes)] {
		return "", "low_order_signature_r"
	}
	if manifest.StrictVerificationRules.RejectMalleableSGeL && le32ToBigInt(sBytes).Cmp(orderL) >= 0 {
		return "", "malleable_s_ge_l"
	}

	preimage := buildReleaseCanonicalPreimage(manifest.CanonicalPreimage.Domain, vec.Repo, vec.Tag, vec.SHA256SUMS)
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), preimage, sigBytes) {
		return "", "signature_invalid"
	}

	return parseStrictReleaseSHA256SUMS(vec.SHA256SUMS, vec.TargetAsset)
}

func TestReleaseSigningContractManifestIntegrityAndZeroPrivacy(t *testing.T) {
	t.Parallel()

	manifestRaw := readReleaseSigningContractFile(t, "schema_manifest.json")
	var manifest releaseSigningManifest
	if err := decodeReleaseSigningStrictJSON(manifestRaw, &manifest); err != nil {
		t.Fatalf("strict decode schema_manifest.json: %v", err)
	}

	if manifest.ContractVersion != "v1.0" || manifest.SchemaVersion != "1.0" {
		t.Fatalf("unexpected contract/schema version: %q / %q", manifest.ContractVersion, manifest.SchemaVersion)
	}
	if manifest.CanonicalPreimage.Domain != "mangaalpha-release-sig-v1" {
		t.Fatalf("unexpected canonical domain %q", manifest.CanonicalPreimage.Domain)
	}
	if manifest.MirrorPolicy.MaxFileBytes != 167772160 {
		t.Fatalf("mirrorPolicy.maxFileBytes = %d, want 167772160 (160 MiB)", manifest.MirrorPolicy.MaxFileBytes)
	}
	wantForbiddenExts := []string{".db", ".sqlite", ".sqlite3", ".zst", ".7z"}
	if !slices.Equal(manifest.MirrorPolicy.ForbiddenExtensions, wantForbiddenExts) {
		t.Fatalf("forbiddenExtensions = %v, want %v", manifest.MirrorPolicy.ForbiddenExtensions, wantForbiddenExts)
	}
	for _, mustSub := range []string{"ehtag", "gallery", "bangumi-archive"} {
		if !slices.Contains(manifest.MirrorPolicy.ForbiddenSubstrings, mustSub) {
			t.Fatalf("forbiddenSubstrings missing %q (DL-1 guardrail)", mustSub)
		}
	}

	// Verify exact 1:1 golden file coverage and SHA-256 digest match.
	entries, err := os.ReadDir(contractReleaseSigningDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", contractReleaseSigningDir, err)
	}
	var diskGolden []string
	for _, ent := range entries {
		if ent.IsDir() {
			t.Fatalf("unexpected subdirectory %q in %s", ent.Name(), contractReleaseSigningDir)
		}
		if strings.HasSuffix(ent.Name(), ".golden.json") {
			diskGolden = append(diskGolden, ent.Name())
		}
	}
	sort.Strings(diskGolden)
	wantGolden := []string{"ed25519_verification_vectors.golden.json"}
	if !slices.Equal(diskGolden, wantGolden) {
		t.Fatalf("disk golden files = %v, want %v", diskGolden, wantGolden)
	}

	checkZeroPrivacy := func(name string, raw []byte) {
		t.Helper()
		text := string(raw)
		for _, forbidden := range []string{"/home/", "192.168.", "MAFB-", "-----BEGIN"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s must not contain sensitive literal %q", name, forbidden)
			}
		}
	}
	checkZeroPrivacy("schema_manifest.json", manifestRaw)

	for _, name := range wantGolden {
		raw := readReleaseSigningContractFile(t, name)
		checkZeroPrivacy(name, raw)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := manifest.Files[name]
		if !reReleaseContractHex64.MatchString(wantSHA) {
			t.Fatalf("manifest.files[%q] digest %q must be 64 lowercase hex chars", name, wantSHA)
		}
		if gotSHA != wantSHA {
			t.Fatalf("SHA-256 mismatch for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
		assertReleaseSigningRequiredPaths(t, name, raw, manifest.RequiredFields[name])
	}

	// Mathematically verify all 8 forbidden low-order torsion points on Ed25519.
	fieldP, ok := new(big.Int).SetString(manifest.StrictVerificationRules.FieldPrimePBigEndianHex, 16)
	if !ok {
		t.Fatalf("invalid fieldPrimePBigEndianHex")
	}
	if len(manifest.StrictVerificationRules.ForbiddenLowOrderPointsHex) != 8 {
		t.Fatalf("expected 8 Ed25519 low-order points, got %d", len(manifest.StrictVerificationRules.ForbiddenLowOrderPointsHex))
	}
	for _, ptHex := range manifest.StrictVerificationRules.ForbiddenLowOrderPointsHex {
		verifyEd25519LowOrderPoint(t, ptHex, fieldP)
	}
	if !manifest.StrictVerificationRules.RejectNonCanonicalNegativeZeroX {
		t.Fatalf("strictVerificationRules.rejectNonCanonicalNegativeZeroX must be true")
	}
	if len(manifest.StrictVerificationRules.ForbiddenNonCanonicalNegativeZeroHex) != 2 {
		t.Fatalf("expected 2 Ed25519 non-canonical negative-zero encodings, got %d", len(manifest.StrictVerificationRules.ForbiddenNonCanonicalNegativeZeroHex))
	}
	for _, ptHex := range manifest.StrictVerificationRules.ForbiddenNonCanonicalNegativeZeroHex {
		raw, err := hex.DecodeString(ptHex)
		if err != nil || len(raw) != 32 || !isNonCanonicalNegativeZeroX(raw, fieldP) {
			t.Fatalf("invalid non-canonical negative-zero point %q", ptHex)
		}
	}

	// Verify DL-1 mirror allowlist & forbidden community DB vectors.
	if len(manifest.MirrorPolicy.AssetPolicyVectors.Allowed) == 0 || len(manifest.MirrorPolicy.AssetPolicyVectors.Rejected) == 0 {
		t.Fatalf("assetPolicyVectors must define both allowed and rejected cases")
	}
	for _, v := range manifest.MirrorPolicy.AssetPolicyVectors.Allowed {
		if err := evaluateMirrorAssetPolicy(manifest, v.Repo, v.Asset, v.SizeBytes); err != nil {
			t.Fatalf("allowed asset policy vector (%s, %s, %d) unexpectedly rejected: %v", v.Repo, v.Asset, v.SizeBytes, err)
		}
	}
	for _, v := range manifest.MirrorPolicy.AssetPolicyVectors.Rejected {
		if err := evaluateMirrorAssetPolicy(manifest, v.Repo, v.Asset, v.SizeBytes); err == nil {
			t.Fatalf("rejected asset policy vector (%s, %s, %d, reason=%s) unexpectedly allowed", v.Repo, v.Asset, v.SizeBytes, v.Reason)
		}
	}
}

func TestReleaseSigningContractEd25519AndWycheproofVectors(t *testing.T) {
	t.Parallel()

	var manifest releaseSigningManifest
	if err := decodeReleaseSigningStrictJSON(readReleaseSigningContractFile(t, "schema_manifest.json"), &manifest); err != nil {
		t.Fatalf("decode schema_manifest.json: %v", err)
	}
	var golden releaseSigningVectorsGolden
	if err := decodeReleaseSigningStrictJSON(readReleaseSigningContractFile(t, "ed25519_verification_vectors.golden.json"), &golden); err != nil {
		t.Fatalf("decode ed25519_verification_vectors.golden.json: %v", err)
	}

	if !golden.TestOnlyDoNotUseInProduction || !golden.SyntheticTestKey.TestOnlyDoNotUseInProduction {
		t.Fatalf("golden vectors MUST explicitly declare test_only_do_not_use_in_production=true")
	}
	if golden.CanonicalDomain != manifest.CanonicalPreimage.Domain {
		t.Fatalf("golden canonicalDomain = %q, want %q", golden.CanonicalDomain, manifest.CanonicalPreimage.Domain)
	}

	// Confirm syntheticTestKey seed deterministically derives publicKeyHex.
	seedBytes, err := hex.DecodeString(golden.SyntheticTestKey.SeedHex)
	if err != nil || len(seedBytes) != ed25519.SeedSize {
		t.Fatalf("invalid syntheticTestKey.seedHex: %v", err)
	}
	derivedPub := ed25519.NewKeyFromSeed(seedBytes).Public().(ed25519.PublicKey)
	if gotPub := hex.EncodeToString(derivedPub); gotPub != golden.SyntheticTestKey.PublicKeyHex {
		t.Fatalf("derived synthetic public key = %s, golden has %s", gotPub, golden.SyntheticTestKey.PublicKeyHex)
	}

	orderL, ok := new(big.Int).SetString(manifest.StrictVerificationRules.OrderLBigEndianHex, 16)
	if !ok {
		t.Fatal("invalid orderLBigEndianHex")
	}
	fieldP, ok := new(big.Int).SetString(manifest.StrictVerificationRules.FieldPrimePBigEndianHex, 16)
	if !ok {
		t.Fatal("invalid fieldPrimePBigEndianHex")
	}
	lowOrderSet := make(map[string]bool, len(manifest.StrictVerificationRules.ForbiddenLowOrderPointsHex))
	for _, h := range manifest.StrictVerificationRules.ForbiddenLowOrderPointsHex {
		lowOrderSet[strings.ToLower(h)] = true
	}
	tagRe := regexp.MustCompile(manifest.CanonicalPreimage.TagPattern)

	seenNames := make(map[string]bool)
	rejectCounts := make(map[string]int)
	for _, vec := range golden.Cases {
		if seenNames[vec.Name] {
			t.Fatalf("duplicate vector case name %q", vec.Name)
		}
		seenNames[vec.Name] = true

		gotHash, rejectReason := verifyReleaseVectorStrict(manifest, orderL, fieldP, lowOrderSet, tagRe, vec)
		if rejectReason != "" {
			rejectCounts[rejectReason]++
		}
		t.Run(vec.Name, func(t *testing.T) {
			if vec.ExpectedValid {
				if rejectReason != "" {
					t.Fatalf("expected valid vector, rejected with %q", rejectReason)
				}
				if gotHash != vec.ExpectedAssetSHA256 {
					t.Fatalf("resolved asset sha256 = %q, want %q", gotHash, vec.ExpectedAssetSHA256)
				}
				return
			}

			if rejectReason == "" {
				t.Fatalf("expected invalid vector (reason=%q) to be rejected, but verification succeeded", vec.ExpectedRejectReason)
			}
			// Replay cases fail signature verification under target (repo, tag) binding; verify exact underlying reason.
			switch vec.ExpectedRejectReason {
			case "version_downgrade_replay":
				if rejectReason != "signature_invalid" {
					t.Fatalf("replay vector rejectReason = %q, want signature_invalid", rejectReason)
				}
				// Prove the signature is genuinely valid under the older v4.9.0 tag (authentic downgrade replay!).
				origVec := vec
				origVec.Tag = "v4.9.0"
				if _, origReject := verifyReleaseVectorStrict(manifest, orderL, fieldP, lowOrderSet, tagRe, origVec); origReject != "" {
					t.Fatalf("downgrade replay vector must be genuinely valid for original v4.9.0 tag, got %q", origReject)
				}
			case "cross_repo_replay":
				if rejectReason != "signature_invalid" {
					t.Fatalf("cross-repo replay vector rejectReason = %q, want signature_invalid", rejectReason)
				}
				// Prove the signature is genuinely valid under xJogger/mangaalpha.koplugin (authentic cross-repo replay!).
				origVec := vec
				origVec.Repo = "xJogger/mangaalpha.koplugin"
				if _, origReject := verifyReleaseVectorStrict(manifest, orderL, fieldP, lowOrderSet, tagRe, origVec); origReject != "" {
					t.Fatalf("cross-repo replay vector must be genuinely valid for koplugin repo, got %q", origReject)
				}
			default:
				if rejectReason != vec.ExpectedRejectReason {
					t.Fatalf("rejectReason = %q, want %q", rejectReason, vec.ExpectedRejectReason)
				}
			}

			// Extra live-vector assertions for M3 Android Java BigInteger traps:
			if vec.Name == "wycheproof_low_order_signature_r" {
				pubBytes, _ := hex.DecodeString(vec.PublicKeyHex)
				sigBytes, _ := hex.DecodeString(vec.SignatureHex)
				preimage := buildReleaseCanonicalPreimage(manifest.CanonicalPreimage.Domain, vec.Repo, vec.Tag, vec.SHA256SUMS)
				if !ed25519.Verify(ed25519.PublicKey(pubBytes), preimage, sigBytes) {
					t.Fatalf("wycheproof_low_order_signature_r must satisfy standard S*B == R + k*A so it genuinely proves rejectLowOrderSignatureR")
				}
			}
			if vec.Name == "wycheproof_non_canonical_negative_zero_x" {
				pubBytes, _ := hex.DecodeString(vec.PublicKeyHex)
				sigBytes, _ := hex.DecodeString(vec.SignatureHex)
				preimage := buildReleaseCanonicalPreimage(manifest.CanonicalPreimage.Domain, vec.Repo, vec.Tag, vec.SHA256SUMS)
				if ed25519.Verify(ed25519.PublicKey(pubBytes), preimage, sigBytes) {
					t.Fatalf("crypto/ed25519.Verify must also reject non-canonical negative-zero R")
				}
			}
		})
	}

	if rejectCounts["low_order_signature_r"] == 0 {
		t.Fatal("rejectLowOrderSignatureR branch was never exercised (0 vectors rejected with low_order_signature_r)")
	}
	if rejectCounts["non_canonical_negative_zero_x"] == 0 {
		t.Fatal("rejectNonCanonicalNegativeZeroX branch was never exercised (0 vectors rejected with non_canonical_negative_zero_x)")
	}

	// Ensure all required contract scenarios are present.
	for _, mustCase := range []string{
		"valid_mangaalpha_v4100_linux_amd64",
		"valid_mangaalpha_v4100_apk_arm64",
		"valid_koplugin_v100_zip",
		"tamper_1byte_sha256sums",
		"tamper_1byte_signature",
		"sums_duplicate_conflicting_asset",
		"sums_path_traversal_dotdot",
		"replay_v490_to_v4100_versionless_apk",
		"replay_koplugin_to_mangaalpha_cross_repo",
		"wycheproof_malleable_s_ge_l",
		"wycheproof_non_canonical_r_y_ge_p",
		"wycheproof_non_canonical_pubkey_y_ge_p",
		"wycheproof_low_order_torsion_identity_pubkey",
		"wycheproof_low_order_torsion_order8_pubkey",
		"wycheproof_low_order_signature_r",
		"wycheproof_non_canonical_negative_zero_x",
		"wycheproof_signature_length_63",
		"wycheproof_signature_length_65",
	} {
		if !seenNames[mustCase] {
			t.Fatalf("ed25519_verification_vectors.golden.json missing required case %q", mustCase)
		}
	}
}
