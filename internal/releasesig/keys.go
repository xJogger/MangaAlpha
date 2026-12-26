package releasesig

// INVARIANT(§5.12)

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
)

const (
	// ProductionKeyID is the active MangaAlpha release signing key identifier.
	ProductionKeyID = "ma-rel-2026-01"

	// ProductionPublicKeyHex is the compiled-in Ed25519 public key (32 bytes, 64 lowercase hex)
	// for official MangaAlpha release verification. Never add synthetic or test keys here.
	ProductionPublicKeyHex = "0df87567b3446ab2f4f424d2bcc30b67f34a53cd1802f513b7f69f1b29be9ac1"

	// SeedPrefix is the structured private seed line prefix produced by cmd/releasesign keygen.
	SeedPrefix = "ma-ed25519-seed-v1"
)

// TrustedPublicKeys returns a fresh copy of the compiled-in production keyring.
// Callers receive an isolated map so production trust roots cannot be mutated at runtime.
func TrustedPublicKeys() map[string]string {
	return map[string]string{
		ProductionKeyID: ProductionPublicKeyHex,
	}
}

// HasTrustedProductionKeys reports whether at least one valid production public key is compiled in.
func HasTrustedProductionKeys() bool {
	keys := TrustedPublicKeys()
	if len(keys) == 0 {
		return false
	}
	for id, pubHex := range keys {
		if ValidateKeyID(id) != nil {
			return false
		}
		pub, err := DecodePublicKeyHex(pubHex)
		if err != nil || ValidatePublicKey(pub) != nil {
			return false
		}
	}
	return true
}

// Ed25519 group order L = 2^252 + 27742317777372353535851937790883648493 in little-endian.
// Big-endian hex: 1000000000000000000000000000000014def9dea2f79cd65812631a5cf5d3ed.
var ed25519OrderLLE = [32]byte{
	0xed, 0xd3, 0xf5, 0x5c, 0x1a, 0x63, 0x12, 0x58,
	0xd6, 0x9c, 0xf7, 0xa2, 0xde, 0xf9, 0xde, 0x14,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10,
}

// The 8 Ed25519 low-order torsion subgroup points (8*P == identity (0, 1)).
// Matches tests/contracts/release_signing/schema_manifest.json forbiddenLowOrderPointsHex.
var ed25519LowOrderPoints = [8][32]byte{
	// (0, 1) order 1
	{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	// (0, -1) order 2
	{0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
	// order 4 (xSign = 0)
	{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	// order 4 (xSign = 1)
	{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x80},
	// order 8 (y1, xSign = 0)
	{0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f, 0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f, 0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6, 0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0x7a},
	// order 8 (y1, xSign = 1)
	{0xc7, 0x17, 0x6a, 0x70, 0x3d, 0x4d, 0xd8, 0x4f, 0xba, 0x3c, 0x0b, 0x76, 0x0d, 0x10, 0x67, 0x0f, 0x2a, 0x20, 0x53, 0xfa, 0x2c, 0x39, 0xcc, 0xc6, 0x4e, 0xc7, 0xfd, 0x77, 0x92, 0xac, 0x03, 0xfa},
	// order 8 (y2, xSign = 0)
	{0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0, 0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0, 0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39, 0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x05},
	// order 8 (y2, xSign = 1)
	{0x26, 0xe8, 0x95, 0x8f, 0xc2, 0xb2, 0x27, 0xb0, 0x45, 0xc3, 0xf4, 0x89, 0xf2, 0xef, 0x98, 0xf0, 0xd5, 0xdf, 0xac, 0x05, 0xd3, 0xc6, 0x33, 0x39, 0xb1, 0x38, 0x02, 0x88, 0x6d, 0x53, 0xfc, 0x85},
}

// RFC 8032 §5.1.3 non-canonical negative-zero x encodings (x == 0 && xSign == 1):
// (y == 1, xSign == 1) and (y == p - 1, xSign == 1).
var ed25519NonCanonicalNegativeZeroPoints = [2][32]byte{
	{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x80},
	{0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
}

var (
	ed25519CurveParamsOnce sync.Once
	ed25519FieldP          *big.Int
	ed25519CurveD          *big.Int
)

func getEd25519CurveParams() (*big.Int, *big.Int) {
	ed25519CurveParamsOnce.Do(func() {
		// p = 2^255 - 19
		p := new(big.Int).Lsh(big.NewInt(1), 255)
		p.Sub(p, big.NewInt(19))
		// d = -121665 * inv(121666) mod p
		numD := new(big.Int).Sub(p, big.NewInt(121665))
		denD := new(big.Int).ModInverse(big.NewInt(121666), p)
		d := new(big.Int).Mul(numD, denD)
		d.Mod(d, p)
		ed25519FieldP = p
		ed25519CurveD = d
	})
	return ed25519FieldP, ed25519CurveD
}

// isCanonicalPointY reports whether the 255-bit little-endian y coordinate in encoded
// (ignoring bit 255, the x sign bit) is strictly less than p = 2^255 - 19.
func isCanonicalPointY(encoded []byte) bool {
	if len(encoded) != 32 {
		return false
	}
	if (encoded[31] & 0x7f) != 0x7f {
		return true
	}
	for i := 30; i >= 1; i-- {
		if encoded[i] != 0xff {
			return true
		}
	}
	return encoded[0] < 0xed
}

func isNonCanonicalNegativeZeroPoint(encoded []byte) bool {
	if len(encoded) != 32 {
		return false
	}
	var pt [32]byte
	copy(pt[:], encoded)
	return pt == ed25519NonCanonicalNegativeZeroPoints[0] || pt == ed25519NonCanonicalNegativeZeroPoints[1]
}

func isLowOrderPoint(encoded []byte) bool {
	if len(encoded) != 32 {
		return false
	}
	var pt [32]byte
	copy(pt[:], encoded)
	for i := range ed25519LowOrderPoints {
		if pt == ed25519LowOrderPoints[i] {
			return true
		}
	}
	return false
}

// isCanonicalScalarS reports whether little-endian 32-byte scalar s satisfies 0 <= s < L.
func isCanonicalScalarS(s []byte) bool {
	if len(s) != 32 {
		return false
	}
	for i := 31; i >= 0; i-- {
		if s[i] < ed25519OrderLLE[i] {
			return true
		}
		if s[i] > ed25519OrderLLE[i] {
			return false
		}
	}
	return false // s == L is non-canonical
}

func isPointOnEd25519Curve(encoded []byte) bool {
	if len(encoded) != 32 || !isCanonicalPointY(encoded) || isNonCanonicalNegativeZeroPoint(encoded) {
		return false
	}
	p, d := getEd25519CurveParams()

	// Decode y as unsigned little-endian with sign bit masked off.
	rev := make([]byte, 32)
	for i := range 32 {
		rev[31-i] = encoded[i]
	}
	xSign := (rev[0] >> 7) & 1
	rev[0] &= 0x7f
	y := new(big.Int).SetBytes(rev)
	if y.Cmp(p) >= 0 {
		return false
	}

	// Curve equation: -x^2 + y^2 = 1 + d*x^2*y^2 (mod p)
	// => x^2 = (y^2 - 1) / (d*y^2 + 1) (mod p)
	one := big.NewInt(1)
	y2 := new(big.Int).Mul(y, y)
	y2.Mod(y2, p)

	u := new(big.Int).Sub(y2, one)
	u.Mod(u, p)
	if u.Sign() < 0 {
		u.Add(u, p)
	}

	v := new(big.Int).Mul(d, y2)
	v.Add(v, one)
	v.Mod(v, p)
	vInv := new(big.Int).ModInverse(v, p)
	if vInv == nil {
		return false
	}

	x2 := new(big.Int).Mul(u, vInv)
	x2.Mod(x2, p)

	x := new(big.Int).ModSqrt(x2, p)
	if x == nil {
		return false
	}
	if x.Sign() == 0 && xSign == 1 {
		return false
	}
	if x.Bit(0) != uint(xSign) {
		x.Sub(p, x)
	}

	// Verify point satisfies -x^2 + y^2 == 1 + d*x^2*y^2 (mod p).
	xSq := new(big.Int).Mul(x, x)
	xSq.Mod(xSq, p)
	lhs := new(big.Int).Sub(y2, xSq)
	lhs.Mod(lhs, p)
	if lhs.Sign() < 0 {
		lhs.Add(lhs, p)
	}
	rhs := new(big.Int).Mul(d, xSq)
	rhs.Mul(rhs, y2)
	rhs.Add(rhs, one)
	rhs.Mod(rhs, p)
	return lhs.Cmp(rhs) == 0
}

// DecodePublicKeyHex strictly decodes a 64-char hex Ed25519 public key.
func DecodePublicKeyHex(pubHex string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(pubHex)
	if len(trimmed) != ed25519.PublicKeySize*2 {
		return nil, fmt.Errorf("%w: expected 64 hex chars", ErrMalformedPublicKey)
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: invalid hex", ErrMalformedPublicKey)
	}
	return ed25519.PublicKey(raw), nil
}

// ValidatePublicKey strictly validates an Ed25519 public key against RFC 8032 / Wycheproof rules:
// exact 32-byte length, canonical y < p, no non-canonical negative-zero x, not a low-order
// torsion point, and mathematically on the Ed25519 curve.
func ValidatePublicKey(pub []byte) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: length %d", ErrMalformedPublicKey, len(pub))
	}
	if !isCanonicalPointY(pub) {
		return fmt.Errorf("%w: public key y >= p", ErrNonCanonicalPoint)
	}
	if isNonCanonicalNegativeZeroPoint(pub) {
		return fmt.Errorf("%w: public key negative-zero x", ErrNonCanonicalNegativeZero)
	}
	if isLowOrderPoint(pub) {
		return fmt.Errorf("%w: public key is a low-order torsion point", ErrLowOrderPublicKey)
	}
	if !isPointOnEd25519Curve(pub) {
		return fmt.Errorf("%w: public key is not on Ed25519 curve", ErrMalformedPublicKey)
	}
	return nil
}

func validateStrictSignature(sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%w: length %d", ErrMalformedSignature, len(sig))
	}
	rBytes := sig[:32]
	sBytes := sig[32:]
	if !isCanonicalPointY(rBytes) {
		return fmt.Errorf("%w: signature R y >= p", ErrNonCanonicalPoint)
	}
	if isNonCanonicalNegativeZeroPoint(rBytes) {
		return fmt.Errorf("%w: signature R negative-zero x", ErrNonCanonicalNegativeZero)
	}
	if isLowOrderPoint(rBytes) {
		return fmt.Errorf("%w: signature R is a low-order torsion point", ErrLowOrderSignatureR)
	}
	if !isCanonicalScalarS(sBytes) {
		return fmt.Errorf("%w: signature scalar S >= L", ErrMalleableSignature)
	}
	return nil
}

// FormatPrivateSeed formats a 32-byte Ed25519 seed with its key ID for storage in a 0600 file or CI secret.
func FormatPrivateSeed(keyID string, seed []byte) (string, error) {
	if err := ValidateKeyID(keyID); err != nil {
		return "", err
	}
	if len(seed) != ed25519.SeedSize {
		return "", errors.New("ed25519 seed must be 32 bytes")
	}
	return SeedPrefix + ":" + keyID + ":" + hex.EncodeToString(seed), nil
}

// ParsePrivateSeed parses an Ed25519 private signing seed from either:
//   - structured format: "ma-ed25519-seed-v1:<keyId>:<64-hex-seed>"
//   - raw 64-hex seed (returns empty keyID; caller supplies fallback keyID)
//   - raw 128-hex Go ed25519.PrivateKey (validates derived pubkey consistency)
//
// Error messages NEVER echo any portion of the raw secret material.
func ParsePrivateSeed(raw string) (keyID string, seed []byte, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, errors.New("signing key input is empty")
	}
	if strings.HasPrefix(trimmed, SeedPrefix+":") {
		parts := strings.Split(trimmed, ":")
		if len(parts) != 3 {
			return "", nil, errors.New("signing key has invalid structured format")
		}
		if err := ValidateKeyID(parts[1]); err != nil {
			return "", nil, fmt.Errorf("signing key has invalid key ID: %w", err)
		}
		seedBytes, decErr := decodeExactHexNoEcho(parts[2], ed25519.SeedSize)
		if decErr != nil {
			return "", nil, errors.New("signing key seed must be 64 valid hex characters")
		}
		return parts[1], seedBytes, nil
	}
	if len(trimmed) == ed25519.SeedSize*2 {
		seedBytes, decErr := decodeExactHexNoEcho(trimmed, ed25519.SeedSize)
		if decErr != nil {
			return "", nil, errors.New("signing key seed must be 64 valid hex characters")
		}
		return "", seedBytes, nil
	}
	if len(trimmed) == ed25519.PrivateKeySize*2 {
		privBytes, decErr := decodeExactHexNoEcho(trimmed, ed25519.PrivateKeySize)
		if decErr != nil {
			return "", nil, errors.New("signing private key must be valid hex")
		}
		seedCopy := append([]byte(nil), privBytes[:ed25519.SeedSize]...)
		derived := ed25519.NewKeyFromSeed(seedCopy)
		if !bytesEqualConstantTime(derived[ed25519.SeedSize:], privBytes[ed25519.SeedSize:]) {
			return "", nil, errors.New("signing private key public half does not match seed")
		}
		return "", seedCopy, nil
	}
	return "", nil, errors.New("signing key format is unrecognized")
}

func decodeExactHexNoEcho(raw string, wantBytes int) ([]byte, error) {
	if len(raw) != wantBytes*2 {
		return nil, errors.New("invalid hex length")
	}
	out, err := hex.DecodeString(raw)
	if err != nil || len(out) != wantBytes {
		return nil, errors.New("invalid hex encoding")
	}
	return out, nil
}

func bytesEqualConstantTime(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
