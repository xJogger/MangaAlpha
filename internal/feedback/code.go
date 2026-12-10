package feedback

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	// CrockfordAlphabet is the 32-character Crockford Base32 alphabet (excluding I, L, O, U).
	CrockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

	// CodePrefix is the fixed 4-character prefix for official MangaAlpha feedback codes.
	CodePrefix = "MAFB"

	// CanonicalCodeLen is the exact length of a normalized feedback code (MAFB + 20 body + 4 checksum).
	CanonicalCodeLen = 28

	// CodeBodyLen is the length of the random body segment in Crockford Base32 characters.
	CodeBodyLen = 20

	// CodeChecksumLen is the length of the SHA-256 derived Crockford Base32 checksum suffix.
	CodeChecksumLen = 4

	codeChecksumSalt = "ma-fb-chk:"

	// HeaderFeedbackCode carries the canonical feedback code in request headers (never URL queries).
	HeaderFeedbackCode = "X-MangaAlpha-Feedback-Code"

	// HeaderClient carries the client version and platform string, e.g. "v4.2.0 (linux/amd64)".
	HeaderClient = "X-MangaAlpha-Client"
)

// ErrInvalidCode indicates that a feedback code failed local Crockford Base32 or checksum validation.
var ErrInvalidCode = errors.New("反馈码格式无效")

var crockfordValid [128]bool

func init() {
	for i := 0; i < len(CrockfordAlphabet); i++ {
		crockfordValid[CrockfordAlphabet[i]] = true
	}
}

func computeCodeChecksum(body20 string) [CodeChecksumLen]byte {
	sum := sha256.Sum256([]byte(codeChecksumSalt + body20))
	return [CodeChecksumLen]byte{
		CrockfordAlphabet[sum[0]&31],
		CrockfordAlphabet[sum[1]&31],
		CrockfordAlphabet[sum[2]&31],
		CrockfordAlphabet[sum[3]&31],
	}
}

// NormalizeCode strips whitespace and hyphens, uppercases ASCII letters, verifies the
// 28-character Crockford Base32 structure (MAFB + 20 body + 4 checksum), and verifies
// the SHA-256 checksum against the online Cloudflare Worker contract.
func NormalizeCode(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w：请输入官方反馈码", ErrInvalidCode)
	}
	var buf [CanonicalCodeLen]byte
	n := 0
	for _, r := range raw {
		if unicode.IsSpace(r) || r == '-' {
			continue
		}
		if r >= 'a' && r <= 'z' {
			r = r - 'a' + 'A'
		}
		if r < 0 || r >= 128 || !crockfordValid[r] {
			return "", fmt.Errorf("%w：包含非法字符（仅允许 Crockford Base32，不含 I/L/O/U）", ErrInvalidCode)
		}
		if n >= CanonicalCodeLen {
			return "", fmt.Errorf("%w：长度必须为 28 位（MAFB-XXXXXX-XXXXXX-XXXXXX-XXXXXX）", ErrInvalidCode)
		}
		buf[n] = byte(r)
		n++
	}
	if n != CanonicalCodeLen {
		return "", fmt.Errorf("%w：长度必须为 28 位（MAFB-XXXXXX-XXXXXX-XXXXXX-XXXXXX）", ErrInvalidCode)
	}
	canonical := string(buf[:])
	if !strings.HasPrefix(canonical, CodePrefix) {
		return "", fmt.Errorf("%w：必须以 MAFB 开头", ErrInvalidCode)
	}
	body20 := canonical[len(CodePrefix) : len(CodePrefix)+CodeBodyLen]
	expected := computeCodeChecksum(body20)
	if subtle.ConstantTimeCompare([]byte(canonical[len(CodePrefix)+CodeBodyLen:]), expected[:]) != 1 {
		return "", fmt.Errorf("%w：校验位不匹配，请检查是否输入有误", ErrInvalidCode)
	}
	return canonical, nil
}

// ValidateCode reports whether raw is a syntactically and checksum-valid feedback code.
func ValidateCode(raw string) error {
	_, err := NormalizeCode(raw)
	return err
}

// FormatCode returns the canonical display representation MAFB-XXXXXX-XXXXXX-XXXXXX-XXXXXX.
func FormatCode(raw string) (string, error) {
	canonical, err := NormalizeCode(raw)
	if err != nil {
		return "", err
	}
	return canonical[0:4] + "-" + canonical[4:10] + "-" + canonical[10:16] + "-" + canonical[16:22] + "-" + canonical[22:28], nil
}

// GenerateCode creates a cryptographically random valid feedback code in display form.
func GenerateCode() (string, error) {
	var raw [CodeBodyLen]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var body [CodeBodyLen]byte
	for i, b := range raw {
		body[i] = CrockfordAlphabet[b&31]
	}
	body20 := string(body[:])
	chk := computeCodeChecksum(body20)
	return FormatCode(CodePrefix + body20 + string(chk[:]))
}

var reCompactFeedbackCode = regexp.MustCompile(`MAFB[0-9A-HJKMNP-TV-Z]{24}`)

// containsFeedbackCodeLeak reports whether free-form user text contains a feedback code prefix,
// any 28-character Crockford Base32 MAFB code (even without hyphens or separated by whitespace,
// underscores, or dots), or the currently bound canonical code.
func containsFeedbackCodeLeak(text, boundCanonical string) bool {
	if text == "" {
		return false
	}
	upper := strings.ToUpper(text)
	if strings.Contains(upper, "MAFB-") {
		return true
	}
	var compact strings.Builder
	compact.Grow(len(upper))
	for _, r := range upper {
		if !unicode.IsSpace(r) && r != '-' && r != '_' && r != '.' {
			compact.WriteRune(r)
		}
	}
	compactStr := compact.String()
	if reCompactFeedbackCode.MatchString(compactStr) {
		return true
	}
	if boundCanonical != "" {
		target := strings.ToUpper(boundCanonical)
		if strings.Contains(upper, target) || strings.Contains(compactStr, target) {
			return true
		}
	}
	return false
}
