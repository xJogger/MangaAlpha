package feedback

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	// MaxDiagnosticsRawBytes bounds the uncompressed diagnostic bundle before gzipping (512 KiB).
	MaxDiagnosticsRawBytes = 512 << 10

	// MaxDiagnosticsGzipBytes bounds the gzip-compressed diagnostic attachment (256 KiB).
	MaxDiagnosticsGzipBytes = 256 << 10

	// MaxTelemetryDiagnosticsGzipBytes bounds automated telemetry diagnostic attachments (128 KiB).
	MaxTelemetryDiagnosticsGzipBytes = 128 << 10

	diagnosticsHeadKeepBytes = 4 << 10
)

// ErrEmptyDiagnostics indicates that the diagnostic report had no non-whitespace content.
var ErrEmptyDiagnostics = errors.New("诊断报告为空")

// DiagnosticsBundle holds a secondary-sanitized, bounded, gzip-compressed diagnostic payload.
type DiagnosticsBundle struct {
	Data   []byte
	RawLen int
	SHA256 string
}

// PrepareTelemetryDiagnosticsText normalizes, bounds (head + newest tail within 512 KiB),
// and runs a defensive secondary sanitization pass through diagnostics.SanitizeMultilineText
// so preview modals and automated telemetry uploads share the exact same sanitized plaintext.
func PrepareTelemetryDiagnosticsText(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	if strings.TrimSpace(normalized) == "" {
		return ""
	}
	bounded := boundDiagnosticsHeadTail(normalized, MaxDiagnosticsRawBytes)
	sanitizeLimit := max(len(bounded)*2, MaxDiagnosticsRawBytes)
	sanitized := diagnostics.SanitizeMultilineText(bounded, sanitizeLimit)
	if sanitized == "" {
		return ""
	}
	if len(sanitized) > MaxDiagnosticsRawBytes {
		sanitized = boundDiagnosticsHeadTail(sanitized, MaxDiagnosticsRawBytes)
	}
	return sanitized
}

// CompressDiagnosticsBundle bounds raw diagnostic text to at most 512 KiB (preserving the
// 4 KiB header, a truncation notice, and the newest tail lines when oversized), runs a
// defensive secondary sanitization pass through diagnostics.SanitizeMultilineText, and
// compresses it with gzip.BestCompression while guaranteeing the compressed output is <= 256 KiB.
func CompressDiagnosticsBundle(raw string) (DiagnosticsBundle, error) {
	return compressDiagnosticsBundleWithCap(raw, MaxDiagnosticsGzipBytes)
}

// CompressTelemetryDiagnosticsBundle compresses secondary-sanitized diagnostics for automated
// telemetry uploads while guaranteeing the gzip payload is <= 128 KiB.
func CompressTelemetryDiagnosticsBundle(raw string) (DiagnosticsBundle, error) {
	return compressDiagnosticsBundleWithCap(raw, MaxTelemetryDiagnosticsGzipBytes)
}

func compressDiagnosticsBundleWithCap(raw string, maxGzipBytes int) (DiagnosticsBundle, error) {
	sanitized := PrepareTelemetryDiagnosticsText(raw)
	if sanitized == "" {
		return DiagnosticsBundle{}, ErrEmptyDiagnostics
	}

	candidate := sanitized
	gz, err := gzipBestCompression([]byte(candidate))
	if err != nil {
		return DiagnosticsBundle{}, err
	}

	// Ensure even high-entropy incompressible inputs never exceed the compressed cap.
	for len(gz) > maxGzipBytes && len(candidate) > 512 {
		target := int(int64(len(candidate)) * int64(maxGzipBytes-2048) / int64(len(gz)))
		if target >= len(candidate) {
			target = (len(candidate) * 3) / 4
		}
		if target < 512 {
			target = 512
		}
		candidate = boundDiagnosticsHeadTail(sanitized, target)
		gz, err = gzipBestCompression([]byte(candidate))
		if err != nil {
			return DiagnosticsBundle{}, err
		}
	}
	if len(gz) > maxGzipBytes {
		return DiagnosticsBundle{}, fmt.Errorf("诊断报告压缩后仍超出 %d KiB 上限", maxGzipBytes>>10)
	}

	sum := sha256.Sum256(gz)
	return DiagnosticsBundle{
		Data:   gz,
		RawLen: len(candidate),
		SHA256: hex.EncodeToString(sum[:]),
	}, nil
}

func gzipBestCompression(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	zw.Header.Name = "diagnostics.txt"
	zw.Header.ModTime = time.Time{}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// boundDiagnosticsHeadTail keeps up to 4 KiB of the report header, inserts an explicit
// truncation marker, and preserves as much of the newest tail as fits within maxBytes
// on clean UTF-8 (and preferably line) boundaries.
func boundDiagnosticsHeadTail(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}

	headBudget := diagnosticsHeadKeepBytes
	if headBudget > maxBytes/3 {
		headBudget = maxBytes / 3
	}
	head := cutHeadUTF8Line(text, headBudget)

	// Measure truncation notice with conservative omitted byte count.
	prelimOmitted := max(0, len(text)-maxBytes)
	notice := fmt.Sprintf("\n... [diagnostics truncated: omitted ~%d bytes; kept head + newest tail] ...\n", prelimOmitted)
	tailBudget := maxBytes - len(head) - len(notice)
	if tailBudget <= 0 {
		return cutHeadUTF8(text, maxBytes)
	}

	tail := cutTailUTF8Line(text, tailBudget)
	omitted := len(text) - len(head) - len(tail)
	if omitted < 0 {
		omitted = 0
	}
	notice = fmt.Sprintf("\n... [diagnostics truncated: omitted %d bytes; kept head + newest tail] ...\n", omitted)
	if len(head)+len(notice)+len(tail) > maxBytes {
		tailBudget = maxBytes - len(head) - len(notice)
		if tailBudget <= 0 {
			return cutHeadUTF8(text, maxBytes)
		}
		tail = cutTailUTF8Line(text, tailBudget)
	}
	return head + notice + tail
}

func cutHeadUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func cutHeadUTF8Line(s string, maxBytes int) string {
	head := cutHeadUTF8(s, maxBytes)
	if nl := strings.LastIndexByte(head, '\n'); nl >= len(head)/2 {
		return head[:nl]
	}
	return head
}

func cutTailUTF8Line(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	tail := s[start:]
	// Snap forward to the next newline when available within the first half of tail
	// so we never leave a broken half-line (or split secret key/value) at the seam.
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl < len(tail)/2 {
		return tail[nl+1:]
	}
	return tail
}
