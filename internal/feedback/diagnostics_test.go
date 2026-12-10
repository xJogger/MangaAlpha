package feedback

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

func gunzipBytes(t *testing.T, gz []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip ReadAll: %v", err)
	}
	return string(out)
}

func TestCompressDiagnosticsBundleSanitizesAndHashes(t *testing.T) {
	_, formattedCode := makeValidCodeFromBody(t, "0123456789ABCDEFGHJK")
	raw := strings.Join([]string{
		"# MangaAlpha Diagnostic Report",
		"version=v4.2.0 os=linux arch=amd64",
		"event failed url=https://user:secret@nas.internal/dav/a.cbz",
		"token=superSecretToken123 path=/home/alice/books/vol1.cbz",
		"leaked feedback code " + formattedCode + " feedback_code=rawsecret999",
	}, "\n")

	bundle, err := CompressDiagnosticsBundle(raw)
	if err != nil {
		t.Fatalf("CompressDiagnosticsBundle: %v", err)
	}
	if len(bundle.Data) == 0 || len(bundle.Data) > MaxDiagnosticsGzipBytes {
		t.Fatalf("unexpected gzip size: %d", len(bundle.Data))
	}
	sum := sha256.Sum256(bundle.Data)
	if want := hex.EncodeToString(sum[:]); bundle.SHA256 != want {
		t.Fatalf("SHA256 = %q, want %q", bundle.SHA256, want)
	}

	plain := gunzipBytes(t, bundle.Data)
	if bundle.RawLen != len(plain) {
		t.Fatalf("RawLen = %d, want %d", bundle.RawLen, len(plain))
	}
	for _, leaked := range []string{
		"user:secret", "nas.internal", "superSecretToken123",
		"/home/alice", formattedCode, "rawsecret999",
	} {
		if strings.Contains(plain, leaked) {
			t.Fatalf("compressed diagnostics leaked %q:\n%s", leaked, plain)
		}
	}
	if !strings.Contains(plain, "[redacted-feedback-code]") || !strings.Contains(plain, "[redacted-url]") {
		t.Fatalf("expected redaction markers in output:\n%s", plain)
	}
}

func TestCompressDiagnosticsBundleTruncatesHeadAndTailAt512KiB(t *testing.T) {
	var b strings.Builder
	b.WriteString("# MangaAlpha Diagnostic Report\nHEAD_SENTINEL_LINE\n")
	for i := range 9000 {
		fmt.Fprintf(&b, "line-%05d payload=abcdefghijklmnopqrstuvwxyz0123456789 repeat=%d\n", i, i)
	}
	b.WriteString("TAIL_SENTINEL_NEWEST_EVENT\n")

	if b.Len() <= MaxDiagnosticsRawBytes {
		t.Fatalf("fixture should exceed 512 KiB, got %d", b.Len())
	}

	bundle, err := CompressDiagnosticsBundle(b.String())
	if err != nil {
		t.Fatalf("CompressDiagnosticsBundle: %v", err)
	}
	if bundle.RawLen > MaxDiagnosticsRawBytes {
		t.Fatalf("RawLen = %d, exceeds 512 KiB cap %d", bundle.RawLen, MaxDiagnosticsRawBytes)
	}
	if len(bundle.Data) > MaxDiagnosticsGzipBytes {
		t.Fatalf("gzip len = %d, exceeds 256 KiB cap %d", len(bundle.Data), MaxDiagnosticsGzipBytes)
	}

	plain := gunzipBytes(t, bundle.Data)
	if !strings.Contains(plain, "HEAD_SENTINEL_LINE") {
		t.Fatalf("head sentinel missing after truncation")
	}
	if !strings.Contains(plain, "diagnostics truncated:") {
		t.Fatalf("truncation notice missing")
	}
	if !strings.Contains(plain, "TAIL_SENTINEL_NEWEST_EVENT") {
		t.Fatalf("newest tail sentinel missing after truncation")
	}
}

func TestCompressDiagnosticsBundleCapsIncompressiblePayloadAt256KiB(t *testing.T) {
	// Construct ~550 KiB of deterministic high-entropy printable ASCII lines that barely compress.
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	rng := rand.New(rand.NewPCG(42, 99))
	var b strings.Builder
	b.WriteString("HEADER_KEEP_ME\n")
	line := make([]byte, 96)
	for range 6000 {
		for i := range line {
			line[i] = alphabet[rng.IntN(len(alphabet))]
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteString("TAIL_KEEP_ME\n")

	bundle, err := CompressDiagnosticsBundle(b.String())
	if err != nil {
		t.Fatalf("CompressDiagnosticsBundle(incompressible): %v", err)
	}
	if len(bundle.Data) > MaxDiagnosticsGzipBytes {
		t.Fatalf("incompressible gzip len = %d, exceeds 256 KiB cap %d", len(bundle.Data), MaxDiagnosticsGzipBytes)
	}
	plain := gunzipBytes(t, bundle.Data)
	if bundle.RawLen != len(plain) || bundle.RawLen > MaxDiagnosticsRawBytes {
		t.Fatalf("RawLen=%d actual=%d", bundle.RawLen, len(plain))
	}
	if !strings.Contains(plain, "HEADER_KEEP_ME") || !strings.Contains(plain, "TAIL_KEEP_ME") {
		t.Fatalf("expected head and tail preserved after gzip cap shrink")
	}
}

func TestCompressDiagnosticsBundleEmpty(t *testing.T) {
	if _, err := CompressDiagnosticsBundle("   \r\n\t "); !errors.Is(err, ErrEmptyDiagnostics) {
		t.Fatalf("expected ErrEmptyDiagnostics, got %v", err)
	}
}
