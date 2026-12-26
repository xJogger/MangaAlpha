package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/releasesig"
)

func TestReleasesignKeygenSignVerifyRoundtripAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	keyPath := filepath.Join(tmp, "release.seed")

	// 1. keygen creates 0600 file and prints ONLY key_id + public_key_hex (never private seed).
	var out, errBuf bytes.Buffer
	code := run([]string{"keygen", "--key-id", "test-rel-2026", "--out-private-file", keyPath}, &out, &errBuf, os.Getenv, releasesig.TrustedPublicKeys())
	if code != 0 {
		t.Fatalf("keygen failed (code=%d): stderr=%s", code, errBuf.String())
	}

	seedFileBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	seedLine := strings.TrimSpace(string(seedFileBytes))
	if !strings.HasPrefix(seedLine, releasesig.SeedPrefix+":test-rel-2026:") {
		t.Fatalf("unexpected seed file prefix")
	}
	rawSeedHex := strings.Split(seedLine, ":")[2]
	if strings.Contains(out.String(), rawSeedHex) || strings.Contains(errBuf.String(), rawSeedHex) {
		t.Fatal("keygen leaked private seed material to stdout/stderr")
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("private key file mode = %o, want 0600", perm)
		}
	}

	// Extracting public_key_hex from stdout.
	var pubHex string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.HasPrefix(line, "public_key_hex=") {
			pubHex = strings.TrimPrefix(line, "public_key_hex=")
		}
	}
	if len(pubHex) != 64 {
		t.Fatalf("expected 64-char public_key_hex in stdout, got %q", out.String())
	}

	// Refuses to overwrite existing private key file.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"keygen", "--key-id", "test-rel-2026", "--out-private-file", keyPath}, &out, &errBuf, os.Getenv, releasesig.TrustedPublicKeys()); code == 0 {
		t.Fatal("keygen must refuse overwriting existing private key file")
	}

	// 2. Prepare artifact and SHA256SUMS.
	artifactName := "mangaalpha_v4.10.0_linux_amd64.tar.gz"
	artifactPath := filepath.Join(tmp, artifactName)
	artifactData := []byte("official-release-archive-bytes-v4.10.0")
	if err := os.WriteFile(artifactPath, artifactData, 0o644); err != nil {
		t.Fatal(err)
	}
	artifactSum := sha256.Sum256(artifactData)
	sumsPath := filepath.Join(tmp, "SHA256SUMS")
	sumsContent := fmt.Sprintf("%s  %s\n", hex.EncodeToString(artifactSum[:]), artifactName)
	if err := os.WriteFile(sumsPath, []byte(sumsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Sign via --key-env MA_RELEASE_SIGNING_ED25519_KEY.
	sigPath := filepath.Join(tmp, "SHA256SUMS.sig")
	envMap := map[string]string{
		DefaultSigningKeyEnv: seedLine,
	}
	getenv := func(k string) string { return envMap[k] }

	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"sign",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--out", sigPath,
		"--key-env", DefaultSigningKeyEnv,
	}, &out, &errBuf, getenv, releasesig.TrustedPublicKeys())
	if code != 0 {
		t.Fatalf("sign via --key-env failed (code=%d): %s", code, errBuf.String())
	}

	// 4. Verify succeeds against test keyring (both manifest-only and with --file).
	testKeys := map[string]string{"test-rel-2026": pubHex}
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"verify",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--sig", sigPath,
		"--file", artifactPath,
	}, &out, &errBuf, getenv, testKeys)
	if code != 0 {
		t.Fatalf("verify with test keyring failed (code=%d): %s", code, errBuf.String())
	}

	// 5. Verify against production keyring MUST REJECT synthetic key!
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"verify",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--sig", sigPath,
	}, &out, &errBuf, getenv, releasesig.TrustedPublicKeys()); code == 0 {
		t.Fatal("verify against production keyring must reject synthetic test key")
	}

	// 6. Sign via --key-file works identically.
	sigFile2 := filepath.Join(tmp, "SHA256SUMS.file.sig")
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"sign",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--out", sigFile2,
		"--key-file", keyPath,
	}, &out, &errBuf, func(string) string { return "" }, testKeys)
	if code != 0 {
		t.Fatalf("sign via --key-file failed (code=%d): %s", code, errBuf.String())
	}

	// 7. Tampering artifact fails verify --file.
	tamperedArtifact := filepath.Join(tmp, "tampered", artifactName)
	if err := os.MkdirAll(filepath.Dir(tamperedArtifact), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tamperedArtifact, []byte("tampered-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"verify",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--sig", sigPath,
		"--file", tamperedArtifact,
	}, &out, &errBuf, getenv, testKeys); code == 0 {
		t.Fatal("verify must fail when --file artifact bytes are tampered")
	}

	// 8. Tag downgrade replay fails verify.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"verify",
		"--repo", releasesig.DefaultRepo,
		"--tag", "v4.11.0",
		"--sums", sumsPath,
		"--sig", sigPath,
	}, &out, &errBuf, getenv, testKeys); code == 0 {
		t.Fatal("verify must reject tag downgrade/cross-tag replay")
	}
}

func TestReleasesignRejectsPlaintextKeyFlagAndNeverEchoesSecrets(t *testing.T) {
	tmp := t.TempDir()
	sumsPath := filepath.Join(tmp, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(strings.Repeat("1", 64)+"  mangaalpha_v4.10.0_linux_amd64.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sigPath := filepath.Join(tmp, "SHA256SUMS.sig")

	// 1. Plaintext --key CLI flag MUST NOT exist.
	var out, errBuf bytes.Buffer
	canary := "CANARY_SECRET_SEED_DO_NOT_ECHO_99999"
	code := run([]string{
		"sign",
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--out", sigPath,
		"--key", canary,
	}, &out, &errBuf, func(string) string { return "" }, releasesig.TrustedPublicKeys())
	if code == 0 {
		t.Fatal("plaintext --key CLI flag must be rejected")
	}

	// 2. Malformed secret in env MUST NOT echo secret in stdout/stderr.
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"sign",
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--out", sigPath,
	}, &out, &errBuf, func(k string) string {
		if k == DefaultSigningKeyEnv {
			return canary
		}
		return ""
	}, releasesig.TrustedPublicKeys())
	if code == 0 {
		t.Fatal("expected sign to fail on malformed secret env")
	}
	if strings.Contains(out.String(), canary) || strings.Contains(errBuf.String(), canary) {
		t.Fatalf("sign echoed secret material in output/error: stdout=%q stderr=%q", out.String(), errBuf.String())
	}

	// 3. Malformed secret in --key-file MUST NOT echo secret in stdout/stderr.
	badKeyFile := filepath.Join(tmp, "bad.key")
	if err := os.WriteFile(badKeyFile, []byte(releasesig.SeedPrefix+":ma-rel-2026-01:"+canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"sign",
		"--tag", "v4.10.0",
		"--sums", sumsPath,
		"--out", sigPath,
		"--key-file", badKeyFile,
	}, &out, &errBuf, func(string) string { return "" }, releasesig.TrustedPublicKeys())
	if code == 0 {
		t.Fatal("expected sign to fail on malformed secret file")
	}
	if strings.Contains(out.String(), canary) || strings.Contains(errBuf.String(), canary) {
		t.Fatalf("sign echoed secret material from --key-file: stdout=%q stderr=%q", out.String(), errBuf.String())
	}
}
