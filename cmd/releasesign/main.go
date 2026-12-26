package main

// INVARIANT(§5.12)

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/releasesig"
)

const (
	// DefaultSigningKeyEnv is the CI/offline environment variable holding the Ed25519 signing seed.
	// Release-pipeline build-time secret (intentionally outside the runtime server env namespace).
	DefaultSigningKeyEnv = "MA_RELEASE_SIGNING_ED25519_KEY"

	maxKeyFileBytes = 4096
)

func main() {
	code := run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, releasesig.TrustedPublicKeys())
	if code != 0 {
		os.Exit(code)
	}
}

func run(
	args []string,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	trustedKeys map[string]string,
) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	var err error
	switch args[0] {
	case "keygen":
		err = runKeygen(args[1:], stdout, stderr)
	case "sign":
		err = runSign(args[1:], stdout, stderr, getenv)
	case "verify":
		err = runVerify(args[1:], stdout, stderr, trustedKeys)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		printUsage(stderr)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "releasesign %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  releasesign keygen [--key-id ma-rel-2026-01] --out-private-file <path>")
	fmt.Fprintln(w, "  releasesign sign [--repo xJogger/MangaAlpha] --tag <vX.Y.Z> --sums <SHA256SUMS> --out <SHA256SUMS.sig> [--key-env MA_RELEASE_SIGNING_ED25519_KEY | --key-file <path>] [--key-id <id>]")
	fmt.Fprintln(w, "  releasesign verify [--repo xJogger/MangaAlpha] --tag <vX.Y.Z> --sums <SHA256SUMS> --sig <SHA256SUMS.sig> [--file <artifact>]")
}

func runKeygen(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyID := fs.String("key-id", releasesig.ProductionKeyID, "key identifier (e.g. ma-rel-2026-01)")
	outFile := fs.String("out-private-file", "", "destination path for 0600 private seed file (must not already exist)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if strings.TrimSpace(*outFile) == "" {
		return errors.New("--out-private-file is required")
	}
	if err := releasesig.ValidateKeyID(strings.TrimSpace(*keyID)); err != nil {
		return err
	}

	seed := make([]byte, ed25519.SeedSize)
	defer clear(seed)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return fmt.Errorf("generate random seed: %w", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	defer clear(priv)
	pub := priv.Public().(ed25519.PublicKey)
	if err := releasesig.ValidatePublicKey(pub); err != nil {
		return fmt.Errorf("generated key failed validation: %w", err)
	}

	line, err := releasesig.FormatPrivateSeed(strings.TrimSpace(*keyID), seed)
	if err != nil {
		return err
	}
	if err := writePrivateSeedExclusive(*outFile, line+"\n"); err != nil {
		return err
	}

	// Print ONLY public metadata to stdout — never echo private key material.
	fmt.Fprintf(stdout, "key_id=%s\npublic_key_hex=%s\n", strings.TrimSpace(*keyID), hex.EncodeToString(pub))
	return nil
}

func writePrivateSeedExclusive(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create private key file %s: %w", path, err)
	}
	_, writeErr := io.WriteString(f, content)
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("write private key file: %w", writeErr)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close private key file: %w", closeErr)
	}
	return nil
}

func runSign(args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", releasesig.DefaultRepo, "repository owner/name")
	tag := fs.String("tag", "", "release tag vMAJOR.MINOR.PATCH")
	sumsPath := fs.String("sums", "", "path to SHA256SUMS")
	outPath := fs.String("out", "", "output path for SHA256SUMS.sig")
	keyEnv := fs.String("key-env", DefaultSigningKeyEnv, "environment variable containing Ed25519 private seed")
	keyFile := fs.String("key-file", "", "file path containing Ed25519 private seed (mutually exclusive with explicit --key-env)")
	keyIDFlag := fs.String("key-id", "", "optional key ID override for bare 64-hex seeds (defaults to embedded key ID or ma-rel-2026-01)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}

	keyEnvExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "key-env" {
			keyEnvExplicit = true
		}
	})
	if strings.TrimSpace(*keyFile) != "" && keyEnvExplicit {
		return errors.New("--key-file and --key-env cannot both be specified")
	}
	if strings.TrimSpace(*tag) == "" {
		return errors.New("--tag is required")
	}
	if strings.TrimSpace(*sumsPath) == "" {
		return errors.New("--sums is required")
	}
	if strings.TrimSpace(*outPath) == "" {
		return errors.New("--out is required")
	}

	rawKey, err := loadPrivateSeedInput(strings.TrimSpace(*keyFile), strings.TrimSpace(*keyEnv), getenv)
	if err != nil {
		return err
	}
	embeddedKeyID, seed, err := releasesig.ParsePrivateSeed(rawKey)
	if err != nil {
		return err
	}
	defer clear(seed)

	effectiveKeyID := embeddedKeyID
	explicitKeyID := strings.TrimSpace(*keyIDFlag)
	if explicitKeyID != "" {
		if embeddedKeyID != "" && embeddedKeyID != explicitKeyID {
			return fmt.Errorf("--key-id %q conflicts with key ID embedded in signing key %q", explicitKeyID, embeddedKeyID)
		}
		effectiveKeyID = explicitKeyID
	}
	if effectiveKeyID == "" {
		effectiveKeyID = releasesig.ProductionKeyID
	}

	sumsRaw, err := readBoundedFile(*sumsPath, releasesig.MaxManifestBytes)
	if err != nil {
		return fmt.Errorf("read SHA256SUMS: %w", err)
	}

	envBytes, env, err := releasesig.Sign(strings.TrimSpace(*repo), strings.TrimSpace(*tag), effectiveKeyID, seed, sumsRaw)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(*outPath, envBytes, 0o644); err != nil {
		return fmt.Errorf("write signature envelope: %w", err)
	}
	fmt.Fprintf(stdout, "signed %s (%s %s) with key_id=%s -> %s\n", *sumsPath, env.Repo, env.Tag, env.KeyID, *outPath)
	return nil
}

func loadPrivateSeedInput(keyFile, keyEnv string, getenv func(string) string) (string, error) {
	if keyFile != "" {
		raw, err := readBoundedFile(keyFile, maxKeyFileBytes)
		if err != nil {
			return "", fmt.Errorf("read --key-file %s: %w", keyFile, err)
		}
		val := strings.TrimSpace(string(raw))
		if val == "" {
			return "", fmt.Errorf("signing key file %s is empty", keyFile)
		}
		return val, nil
	}
	if keyEnv == "" {
		return "", errors.New("--key-env must not be empty")
	}
	val := strings.TrimSpace(getenv(keyEnv))
	if val == "" {
		return "", fmt.Errorf("signing key environment variable %s is empty or unset", keyEnv)
	}
	return val, nil
}

func runVerify(args []string, stdout, stderr io.Writer, trustedKeys map[string]string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", releasesig.DefaultRepo, "expected repository owner/name")
	tag := fs.String("tag", "", "expected release tag vMAJOR.MINOR.PATCH")
	sumsPath := fs.String("sums", "", "path to SHA256SUMS")
	sigPath := fs.String("sig", "", "path to SHA256SUMS.sig")
	artifactPath := fs.String("file", "", "optional release artifact file to verify against SHA256SUMS")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if strings.TrimSpace(*tag) == "" {
		return errors.New("--tag is required")
	}
	if strings.TrimSpace(*sumsPath) == "" {
		return errors.New("--sums is required")
	}
	if strings.TrimSpace(*sigPath) == "" {
		return errors.New("--sig is required")
	}

	sumsRaw, err := readBoundedFile(*sumsPath, releasesig.MaxManifestBytes)
	if err != nil {
		return fmt.Errorf("read SHA256SUMS: %w", err)
	}
	sigRaw, err := readBoundedFile(*sigPath, releasesig.MaxEnvelopeBytes)
	if err != nil {
		return fmt.Errorf("read SHA256SUMS.sig: %w", err)
	}

	verified, err := releasesig.VerifyWithKeys(sumsRaw, sigRaw, strings.TrimSpace(*repo), strings.TrimSpace(*tag), trustedKeys)
	if err != nil {
		return err
	}

	if strings.TrimSpace(*artifactPath) != "" {
		base := filepath.Base(*artifactPath)
		wantHex, err := verified.AssetSHA256(base)
		if err != nil {
			return err
		}
		gotHex, err := sha256File(*artifactPath)
		if err != nil {
			return fmt.Errorf("hash artifact %s: %w", *artifactPath, err)
		}
		if gotHex != wantHex {
			return fmt.Errorf("artifact %s SHA-256 mismatch: got %s, want %s", base, gotHex, wantHex)
		}
	}

	fmt.Fprintf(stdout, "verified %s (%s %s, key_id=%s, entries=%d)\n",
		*sumsPath, verified.Envelope.Repo, verified.Envelope.Tag, verified.Envelope.KeyID, len(verified.Entries))
	return nil
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %s exceeds max size %d bytes", path, maxBytes)
	}
	return data, nil
}

func writeFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".releasesign-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
