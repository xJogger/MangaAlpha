package releasesig

// INVARIANT(§5.12)

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// Domain is the canonical domain separator for Ed25519 release manifest signing.
	Domain = "mangaalpha-release-sig-v1"

	// EnvelopeHeader is the header line for the MA-REL-SIG-V1 text signature envelope.
	EnvelopeHeader = "MA-REL-SIG-V1"

	// DefaultRepo is the primary MangaAlpha repository bound into release signatures.
	DefaultRepo = "xJogger/MangaAlpha"

	// KopluginRepo is the official KOReader plugin repository bound into release signatures.
	KopluginRepo = "xJogger/mangaalpha.koplugin"

	// KopluginOrgRepo is the organization-scoped KOReader plugin repository bound into release signatures.
	KopluginOrgRepo = "mangaalpha/mangaalpha.koplugin"

	// DefaultManifestFilename is the signed manifest filename bound into envelopes.
	DefaultManifestFilename = "SHA256SUMS"

	// MaxEnvelopeBytes caps SHA256SUMS.sig payload size.
	MaxEnvelopeBytes = 4096

	// MaxManifestBytes caps SHA256SUMS payload size.
	MaxManifestBytes = 512 << 10

	// MaxMirrorAssetBytes is the DL-1 hard ceiling (160 MiB) for any single file on dl.malpha.cc.
	MaxMirrorAssetBytes = 160 << 20
)

var (
	ErrDisallowedRepo           = errors.New("release repository is not allowlisted")
	ErrInvalidTag               = errors.New("release tag is not an official vMAJOR.MINOR.PATCH tag")
	ErrInvalidKeyID             = errors.New("release signing key ID is invalid")
	ErrUnknownKeyID             = errors.New("release signing key ID is not in trusted keyring")
	ErrMalformedPublicKey       = errors.New("malformed Ed25519 public key")
	ErrMalformedSignature       = errors.New("malformed Ed25519 signature")
	ErrNonCanonicalPoint        = errors.New("non-canonical Ed25519 point encoding (y >= p)")
	ErrNonCanonicalNegativeZero = errors.New("non-canonical Ed25519 negative-zero x encoding")
	ErrLowOrderPublicKey        = errors.New("low-order Ed25519 torsion public key rejected")
	ErrLowOrderSignatureR       = errors.New("low-order Ed25519 torsion signature R rejected")
	ErrMalleableSignature       = errors.New("malleable Ed25519 signature scalar (S >= L) rejected")
	ErrSignatureInvalid         = errors.New("Ed25519 signature verification failed")
	ErrMalformedEnvelope        = errors.New("malformed release signature envelope")
	ErrEnvelopeFieldMismatch    = errors.New("release signature envelope field mismatch")
	ErrRepoMismatch             = errors.New("release signature repository mismatch")
	ErrTagMismatch              = errors.New("release signature tag mismatch")
	ErrDigestMismatch           = errors.New("release signature SHA256SUMS digest mismatch")
	ErrEmptyManifest            = errors.New("SHA256SUMS manifest contains no entries")
	ErrMalformedManifest        = errors.New("SHA256SUMS manifest has malformed line")
	ErrPathTraversal            = errors.New("path traversal forbidden in release asset name")
	ErrDuplicateAsset           = errors.New("duplicate asset entry in SHA256SUMS manifest")
	ErrAssetNotFound            = errors.New("asset not listed in SHA256SUMS manifest")
	ErrMirrorAssetDisallowed    = errors.New("asset is disallowed by DL-1 mirror policy")
	ErrMirrorAssetTooLarge      = errors.New("asset exceeds 160 MiB DL-1 mirror limit")
)

var (
	allowedRepos = []string{
		DefaultRepo,
		KopluginRepo,
		KopluginOrgRepo,
	}
	forbiddenMirrorExts = []string{
		".db",
		".sqlite",
		".sqlite3",
		".zst",
		".7z",
	}
	forbiddenMirrorSubstrings = []string{
		"ehtag",
		"gallery",
		"bangumi-archive",
	}
)

type compiledPatterns struct {
	tagRe     *regexp.Regexp
	keyIDRe   *regexp.Regexp
	byRepoRes map[string][]*regexp.Regexp
}

var (
	patternsOnce sync.Once
	patternsVal  compiledPatterns
)

func getPatterns() compiledPatterns {
	patternsOnce.Do(func() {
		kopluginAssetRes := []*regexp.Regexp{
			regexp.MustCompile(`^mangaalpha\.koplugin(-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))?\.zip$`),
			regexp.MustCompile(`^SHA256SUMS$`),
			regexp.MustCompile(`^SHA256SUMS\.sig$`),
		}
		patternsVal = compiledPatterns{
			tagRe:   regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`),
			keyIDRe: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,63}$`),
			byRepoRes: map[string][]*regexp.Regexp{
				DefaultRepo: {
					regexp.MustCompile(`^mangaalpha_v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)_(linux|darwin)_(amd64|arm64)\.tar\.gz$`),
					regexp.MustCompile(`^mangaalpha_v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)_windows_(amd64|arm64)\.zip$`),
					regexp.MustCompile(`^mangaalpha-arm64\.apk$`),
					regexp.MustCompile(`^mangaalpha-eink\.apk$`),
					regexp.MustCompile(`^SHA256SUMS$`),
					regexp.MustCompile(`^SHA256SUMS\.sig$`),
				},
				KopluginRepo:    kopluginAssetRes,
				KopluginOrgRepo: kopluginAssetRes,
			},
		}
	})
	return patternsVal
}

// Envelope represents a parsed release signature envelope (MA-REL-SIG-V1 text or
// mangaalpha-release-sig-v1 JSON).
type Envelope struct {
	Schema   string
	KeyID    string
	Repo     string
	Tag      string
	File     string
	SHA256   string
	SigHex   string
	SignedAt string
}

// VerifiedManifest holds the verified signature envelope and parsed SHA256SUMS map.
type VerifiedManifest struct {
	Envelope Envelope
	Entries  map[string]string
}

// AssetSHA256 returns the verified 64-char lowercase hex SHA-256 for assetName.
func (m *VerifiedManifest) AssetSHA256(assetName string) (string, error) {
	if m == nil || len(m.Entries) == 0 {
		return "", ErrEmptyManifest
	}
	if err := validateSafeAssetBasename(assetName); err != nil {
		return "", err
	}
	digest, ok := m.Entries[assetName]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrAssetNotFound, assetName)
	}
	return digest, nil
}

// ValidateRepo ensures repo is an allowlisted official MangaAlpha repository.
func ValidateRepo(repo string) error {
	if !slices.Contains(allowedRepos, repo) {
		return fmt.Errorf("%w: %q", ErrDisallowedRepo, repo)
	}
	return nil
}

// ValidateTag ensures tag matches strict stable SemVer vMAJOR.MINOR.PATCH.
func ValidateTag(tag string) error {
	if !getPatterns().tagRe.MatchString(tag) {
		return fmt.Errorf("%w: %q", ErrInvalidTag, tag)
	}
	return nil
}

// ValidateKeyID ensures keyID is a safe ASCII key identifier.
func ValidateKeyID(keyID string) error {
	if !getPatterns().keyIDRe.MatchString(keyID) {
		return fmt.Errorf("%w: %q", ErrInvalidKeyID, keyID)
	}
	return nil
}

func validateSafeAssetBasename(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: %q", ErrPathTraversal, name)
	}
	return nil
}

// ValidateMirrorAssetName enforces the DL-1 filename allowlist and community DB blocklist
// for dl.malpha.cc without requiring a known file size yet.
func ValidateMirrorAssetName(repo, assetName string) error {
	if err := ValidateRepo(repo); err != nil {
		return fmt.Errorf("%w: %v", ErrMirrorAssetDisallowed, err)
	}
	if err := validateSafeAssetBasename(assetName); err != nil {
		return err
	}
	lower := strings.ToLower(assetName)
	for _, ext := range forbiddenMirrorExts {
		if strings.HasSuffix(lower, ext) {
			return fmt.Errorf("%w: forbidden extension %s", ErrMirrorAssetDisallowed, ext)
		}
	}
	for _, sub := range forbiddenMirrorSubstrings {
		if strings.Contains(lower, sub) {
			return fmt.Errorf("%w: forbidden community database asset %q", ErrMirrorAssetDisallowed, sub)
		}
	}
	res := getPatterns().byRepoRes[repo]
	for _, re := range res {
		if re.MatchString(assetName) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q is not allowlisted for %s", ErrMirrorAssetDisallowed, assetName, repo)
}

// ValidateMirrorAsset enforces both DL-1 filename allowlist/blocklist and the 160 MiB ceiling.
func ValidateMirrorAsset(repo, assetName string, sizeBytes int64) error {
	if sizeBytes <= 0 || sizeBytes > MaxMirrorAssetBytes {
		return fmt.Errorf("%w: size %d outside (0, %d]", ErrMirrorAssetTooLarge, sizeBytes, MaxMirrorAssetBytes)
	}
	return ValidateMirrorAssetName(repo, assetName)
}

// BuildCanonicalPreimage builds the exact domain-separated Ed25519 signing preimage defined by
// tests/contracts/release_signing/schema_manifest.json:
//
//	mangaalpha-release-sig-v1\n
//	repo=<repo>\n
//	tag=<tag>\n
//	sha256sums_sha256=<lower_hex_sha256_of_raw_SHA256SUMS_bytes>\n
func BuildCanonicalPreimage(repo, tag string, rawSHA256SUMS []byte) ([]byte, string, error) {
	if err := ValidateRepo(repo); err != nil {
		return nil, "", err
	}
	if err := ValidateTag(tag); err != nil {
		return nil, "", err
	}
	if len(rawSHA256SUMS) == 0 {
		return nil, "", ErrEmptyManifest
	}
	if len(rawSHA256SUMS) > MaxManifestBytes {
		return nil, "", fmt.Errorf("%w: exceeds %d bytes", ErrMalformedManifest, MaxManifestBytes)
	}
	sum := sha256.Sum256(rawSHA256SUMS)
	sumHex := hex.EncodeToString(sum[:])
	preimage := []byte(fmt.Sprintf("%s\nrepo=%s\ntag=%s\nsha256sums_sha256=%s\n", Domain, repo, tag, sumHex))
	return preimage, sumHex, nil
}

// ParseSHA256SUMS strictly parses a SHA256SUMS manifest. It rejects empty manifests,
// malformed lines, non-hex digests, path traversal segments, and duplicate filenames.
func ParseSHA256SUMS(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, ErrEmptyManifest
	}
	if len(raw) > MaxManifestBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrMalformedManifest, MaxManifestBytes)
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return nil, fmt.Errorf("%w: invalid encoding", ErrMalformedManifest)
	}
	entries := make(map[string]string)
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%w: expected '<sha256>  <filename>'", ErrMalformedManifest)
		}
		digest := strings.ToLower(fields[0])
		if !isLowerHex64(digest) {
			return nil, fmt.Errorf("%w: invalid sha256 hex digest", ErrMalformedManifest)
		}
		name := strings.TrimPrefix(fields[1], "*")
		if err := validateSafeAssetBasename(name); err != nil {
			return nil, err
		}
		if _, dup := entries[name]; dup {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateAsset, name)
		}
		entries[name] = digest
	}
	if len(entries) == 0 {
		return nil, ErrEmptyManifest
	}
	return entries, nil
}

// FormatEnvelope renders a validated Envelope into the canonical MA-REL-SIG-V1 text format.
func FormatEnvelope(env Envelope) ([]byte, error) {
	if err := ValidateKeyID(env.KeyID); err != nil {
		return nil, err
	}
	repo := env.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	if err := ValidateRepo(repo); err != nil {
		return nil, err
	}
	if err := ValidateTag(env.Tag); err != nil {
		return nil, err
	}
	fileName := env.File
	if fileName == "" {
		fileName = DefaultManifestFilename
	}
	if fileName != DefaultManifestFilename {
		return nil, fmt.Errorf("%w: File must be %s", ErrEnvelopeFieldMismatch, DefaultManifestFilename)
	}
	shaHex := strings.ToLower(strings.TrimSpace(env.SHA256))
	if !isLowerHex64(shaHex) {
		return nil, fmt.Errorf("%w: invalid SHA256 field", ErrMalformedEnvelope)
	}
	sigBytes, err := decodeSignatureValue(env.SigHex)
	if err != nil {
		return nil, err
	}
	if err := validateStrictSignature(sigBytes); err != nil {
		return nil, err
	}
	out := fmt.Sprintf("%s\nKeyID: %s\nRepo: %s\nTag: %s\nFile: %s\nSHA256: %s\nSig: %s\n",
		EnvelopeHeader,
		env.KeyID,
		repo,
		env.Tag,
		fileName,
		shaHex,
		hex.EncodeToString(sigBytes),
	)
	if len(out) > MaxEnvelopeBytes {
		return nil, fmt.Errorf("%w: formatted envelope exceeds %d bytes", ErrMalformedEnvelope, MaxEnvelopeBytes)
	}
	return []byte(out), nil
}

// ParseEnvelope strictly parses a SHA256SUMS.sig payload in either MA-REL-SIG-V1 text format
// or mangaalpha-release-sig-v1 JSON format. Duplicate keys, unknown fields, and invalid
// encodings are rejected fail-closed.
func ParseEnvelope(raw []byte) (Envelope, error) {
	if len(raw) == 0 || len(raw) > MaxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("%w: envelope size %d outside (0, %d]", ErrMalformedEnvelope, len(raw), MaxEnvelopeBytes)
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Envelope{}, fmt.Errorf("%w: envelope must be valid UTF-8 without NUL bytes", ErrMalformedEnvelope)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return Envelope{}, fmt.Errorf("%w: empty envelope", ErrMalformedEnvelope)
	}
	if trimmed[0] == '{' {
		return parseJSONEnvelope(trimmed)
	}
	return parseTextEnvelope(string(raw))
}

func parseTextEnvelope(raw string) (Envelope, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	// Trim trailing blank lines only.
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 2 {
		return Envelope{}, fmt.Errorf("%w: too few lines", ErrMalformedEnvelope)
	}
	if strings.TrimSpace(lines[0]) != EnvelopeHeader {
		return Envelope{}, fmt.Errorf("%w: missing %s header", ErrMalformedEnvelope, EnvelopeHeader)
	}

	seen := make(map[string]bool, 7)
	env := Envelope{Schema: EnvelopeHeader}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			return Envelope{}, fmt.Errorf("%w: unexpected blank line inside envelope", ErrMalformedEnvelope)
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			return Envelope{}, fmt.Errorf("%w: malformed header line", ErrMalformedEnvelope)
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		if val == "" {
			return Envelope{}, fmt.Errorf("%w: empty value for %s", ErrMalformedEnvelope, key)
		}
		if seen[key] {
			return Envelope{}, fmt.Errorf("%w: duplicate field %s", ErrMalformedEnvelope, key)
		}
		seen[key] = true
		switch key {
		case "KeyID":
			env.KeyID = val
		case "Repo":
			env.Repo = val
		case "Tag":
			env.Tag = val
		case "File":
			env.File = val
		case "SHA256":
			env.SHA256 = strings.ToLower(val)
		case "Sig":
			env.SigHex = val
		case "SignedAt":
			env.SignedAt = val
		default:
			return Envelope{}, fmt.Errorf("%w: unknown field %q", ErrMalformedEnvelope, key)
		}
	}

	if env.Repo == "" {
		env.Repo = DefaultRepo
	}
	return finalizeParsedEnvelope(env)
}

func parseJSONEnvelope(raw []byte) (Envelope, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: invalid JSON", ErrMalformedEnvelope)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return Envelope{}, fmt.Errorf("%w: JSON envelope must be an object", ErrMalformedEnvelope)
	}

	seen := make(map[string]bool, 8)
	env := Envelope{File: DefaultManifestFilename}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return Envelope{}, fmt.Errorf("%w: invalid JSON key", ErrMalformedEnvelope)
		}
		key, ok := keyTok.(string)
		if !ok {
			return Envelope{}, fmt.Errorf("%w: non-string JSON key", ErrMalformedEnvelope)
		}
		if seen[key] {
			return Envelope{}, fmt.Errorf("%w: duplicate JSON key %q", ErrMalformedEnvelope, key)
		}
		seen[key] = true

		var val string
		if err := dec.Decode(&val); err != nil {
			return Envelope{}, fmt.Errorf("%w: field %q must be a string", ErrMalformedEnvelope, key)
		}
		val = strings.TrimSpace(val)
		switch key {
		case "schema":
			env.Schema = val
		case "repo":
			env.Repo = val
		case "tag":
			env.Tag = val
		case "keyId":
			env.KeyID = val
		case "signedAt":
			env.SignedAt = val
		case "file":
			env.File = val
		case "sha256sumsSha256":
			env.SHA256 = strings.ToLower(val)
		case "signature":
			env.SigHex = val
		default:
			return Envelope{}, fmt.Errorf("%w: unknown JSON field %q", ErrMalformedEnvelope, key)
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: truncated JSON object", ErrMalformedEnvelope)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return Envelope{}, fmt.Errorf("%w: expected closing brace", ErrMalformedEnvelope)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Envelope{}, fmt.Errorf("%w: unexpected trailing JSON data", ErrMalformedEnvelope)
	}
	if env.Schema != Domain {
		return Envelope{}, fmt.Errorf("%w: unsupported JSON schema %q", ErrMalformedEnvelope, env.Schema)
	}
	return finalizeParsedEnvelope(env)
}

func finalizeParsedEnvelope(env Envelope) (Envelope, error) {
	if err := ValidateKeyID(env.KeyID); err != nil {
		return Envelope{}, fmt.Errorf("%w: %v", ErrMalformedEnvelope, err)
	}
	if err := ValidateRepo(env.Repo); err != nil {
		return Envelope{}, err
	}
	if err := ValidateTag(env.Tag); err != nil {
		return Envelope{}, err
	}
	if env.File != DefaultManifestFilename {
		return Envelope{}, fmt.Errorf("%w: File=%q must be %q", ErrEnvelopeFieldMismatch, env.File, DefaultManifestFilename)
	}
	if !isLowerHex64(env.SHA256) {
		return Envelope{}, fmt.Errorf("%w: SHA256 must be 64 lowercase hex chars", ErrMalformedEnvelope)
	}
	sigBytes, err := decodeSignatureValue(env.SigHex)
	if err != nil {
		return Envelope{}, err
	}
	env.SigHex = hex.EncodeToString(sigBytes)
	return env, nil
}

func decodeSignatureValue(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("%w: empty signature", ErrMalformedSignature)
	}
	// Accept canonical 128-char hex (primary) or canonical 88-char standard Base64 (JSON interop).
	if len(s) == ed25519.SignatureSize*2 && isHexASCII(s) {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != ed25519.SignatureSize {
			return nil, fmt.Errorf("%w: invalid hex signature", ErrMalformedSignature)
		}
		return b, nil
	}
	if len(s) == base64.StdEncoding.EncodedLen(ed25519.SignatureSize) {
		b, err := base64.StdEncoding.Strict().DecodeString(s)
		if err != nil || len(b) != ed25519.SignatureSize {
			return nil, fmt.Errorf("%w: invalid base64 signature", ErrMalformedSignature)
		}
		return b, nil
	}
	return nil, fmt.Errorf("%w: unsupported signature encoding length %d", ErrMalformedSignature, len(s))
}

// Sign validates rawSHA256SUMS, signs the domain-separated canonical preimage with seed,
// and returns the formatted MA-REL-SIG-V1 text envelope alongside the structured Envelope.
func Sign(repo, tag, keyID string, seed []byte, rawSHA256SUMS []byte) ([]byte, Envelope, error) {
	if err := ValidateKeyID(keyID); err != nil {
		return nil, Envelope{}, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, Envelope{}, errors.New("ed25519 signing seed must be 32 bytes")
	}
	if _, err := ParseSHA256SUMS(rawSHA256SUMS); err != nil {
		return nil, Envelope{}, err
	}
	preimage, sumHex, err := BuildCanonicalPreimage(repo, tag, rawSHA256SUMS)
	if err != nil {
		return nil, Envelope{}, err
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	if err := ValidatePublicKey(pub); err != nil {
		return nil, Envelope{}, err
	}
	sig := ed25519.Sign(priv, preimage)
	if err := validateStrictSignature(sig); err != nil {
		return nil, Envelope{}, err
	}
	env := Envelope{
		Schema: EnvelopeHeader,
		KeyID:  keyID,
		Repo:   repo,
		Tag:    tag,
		File:   DefaultManifestFilename,
		SHA256: sumHex,
		SigHex: hex.EncodeToString(sig),
	}
	formatted, err := FormatEnvelope(env)
	if err != nil {
		return nil, Envelope{}, err
	}
	return formatted, env, nil
}

// VerifyRawSignature strictly verifies a raw 64-byte Ed25519 signature over rawSHA256SUMS
// bound to (repo, tag) against a 32-byte public key, enforcing all RFC 8032 / Wycheproof
// strictness rules (canonical y < p, non-negative-zero x, non-low-order pubkey & R,
// canonical S < L) and strict SHA256SUMS manifest parsing.
func VerifyRawSignature(pub []byte, repo, tag string, rawSHA256SUMS []byte, sig []byte) (map[string]string, error) {
	if err := ValidateRepo(repo); err != nil {
		return nil, err
	}
	if err := ValidateTag(tag); err != nil {
		return nil, err
	}
	if err := ValidatePublicKey(pub); err != nil {
		return nil, err
	}
	if err := validateStrictSignature(sig); err != nil {
		return nil, err
	}
	preimage, _, err := BuildCanonicalPreimage(repo, tag, rawSHA256SUMS)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), preimage, sig) {
		return nil, ErrSignatureInvalid
	}
	return ParseSHA256SUMS(rawSHA256SUMS)
}

// VerifyWithKeys parses rawEnvelope, verifies all envelope bindings against (expectedRepo,
// expectedTag, sha256(rawSHA256SUMS)), resolves KeyID from trustedKeys, and performs strict
// Ed25519 verification plus strict SHA256SUMS manifest parsing.
func VerifyWithKeys(
	rawSHA256SUMS []byte,
	rawEnvelope []byte,
	expectedRepo string,
	expectedTag string,
	trustedKeys map[string]string,
) (*VerifiedManifest, error) {
	if err := ValidateRepo(expectedRepo); err != nil {
		return nil, err
	}
	if err := ValidateTag(expectedTag); err != nil {
		return nil, err
	}
	if len(rawSHA256SUMS) == 0 {
		return nil, ErrEmptyManifest
	}
	if len(rawSHA256SUMS) > MaxManifestBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrMalformedManifest, MaxManifestBytes)
	}
	env, err := ParseEnvelope(rawEnvelope)
	if err != nil {
		return nil, err
	}
	if env.Repo != expectedRepo {
		return nil, fmt.Errorf("%w: envelope repo=%q want=%q", ErrRepoMismatch, env.Repo, expectedRepo)
	}
	if env.Tag != expectedTag {
		return nil, fmt.Errorf("%w: envelope tag=%q want=%q", ErrTagMismatch, env.Tag, expectedTag)
	}
	actualSum := sha256.Sum256(rawSHA256SUMS)
	actualSumHex := hex.EncodeToString(actualSum[:])
	if env.SHA256 != actualSumHex {
		return nil, fmt.Errorf("%w: envelope SHA256 does not match SHA256SUMS bytes", ErrDigestMismatch)
	}
	if len(trustedKeys) == 0 {
		return nil, fmt.Errorf("%w: empty trusted keyring", ErrUnknownKeyID)
	}
	pubHex, ok := trustedKeys[env.KeyID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownKeyID, env.KeyID)
	}
	pubBytes, err := DecodePublicKeyHex(pubHex)
	if err != nil {
		return nil, err
	}
	sigBytes, err := hex.DecodeString(env.SigHex)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedSignature, err)
	}
	entries, err := VerifyRawSignature(pubBytes, expectedRepo, expectedTag, rawSHA256SUMS, sigBytes)
	if err != nil {
		return nil, err
	}
	return &VerifiedManifest{
		Envelope: env,
		Entries:  entries,
	}, nil
}

// Verify verifies rawSHA256SUMS + rawEnvelope against the compiled-in production keyring.
func Verify(rawSHA256SUMS, rawEnvelope []byte, expectedRepo, expectedTag string) (*VerifiedManifest, error) {
	return VerifyWithKeys(rawSHA256SUMS, rawEnvelope, expectedRepo, expectedTag, TrustedPublicKeys())
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isHexASCII(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
