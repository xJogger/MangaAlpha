package updater

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/releasesig"
)

func syntheticUpdaterTestKey(t *testing.T) (keyID string, seed []byte, pubHex string, keyring map[string]string) {
	t.Helper()
	// Deterministic test-only seed (matches tests/contracts/release_signing syntheticTestKey).
	seedHex := "575489edf4d9715431d76235cd3c9887f0b4657c2e2d54aae7b8754bfe1d66da"
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		t.Fatal(err)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	pubHex = hex.EncodeToString(pub)
	keyID = "test-only-synthetic-v1"
	keyring = map[string]string{keyID: pubHex}
	return keyID, seed, pubHex, keyring
}

func TestThreeDomainHostIsolationStrict(t *testing.T) {
	// Domain 1: malpha.cc read-only pointer only.
	if err := isAllowedMirrorURL("https://malpha.cc/releases/latest.json", false); err != nil {
		t.Fatalf("Domain 1 must allow malpha.cc: %v", err)
	}
	for _, blocked := range []string{
		"https://dl.malpha.cc/releases/latest.json",
		"https://github.com/xJogger/MangaAlpha/releases/latest",
	} {
		if err := isAllowedMirrorURL(blocked, false); !errors.Is(err, errUntrustedMirrorURL) {
			t.Fatalf("Domain 1 must reject %q, got %v", blocked, err)
		}
	}

	// Domain 2: GitHub official hosts only (NEVER malpha.cc or dl.malpha.cc).
	if err := isAllowedUpdateURL("https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/SHA256SUMS", false); err != nil {
		t.Fatalf("Domain 2 must allow github.com: %v", err)
	}
	for _, blocked := range []string{
		"https://malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://dl.malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://dl.malpha.cc/releases/v4.10.0/mangaalpha_v4.10.0_linux_amd64.tar.gz",
	} {
		if err := isAllowedUpdateURL(blocked, false); !errors.Is(err, errUntrustedUpdateURL) {
			t.Fatalf("Domain 2 must reject %q, got %v", blocked, err)
		}
	}

	// Domain 3: strictly https://dl.malpha.cc (never bare malpha.cc, other subdomains, HTTP, or non-443 ports).
	if err := isAllowedSignedDownloadMirrorURL(DefaultSignedDownloadMirrorBaseURL+"/releases/v4.10.0/SHA256SUMS.sig", false); err != nil {
		t.Fatalf("Domain 3 must allow https://dl.malpha.cc: %v", err)
	}
	for _, blocked := range []string{
		"http://dl.malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://evil.dl.malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://dl.malpha.cc.evil.example/releases/v4.10.0/SHA256SUMS",
		"https://dl.malpha.cc:8443/releases/v4.10.0/SHA256SUMS",
		"https://user:pass@dl.malpha.cc/releases/v4.10.0/SHA256SUMS",
		"https://github.com/xJogger/MangaAlpha/releases/download/v4.10.0/SHA256SUMS",
		"http://127.0.0.1:25600/releases/v4.10.0/SHA256SUMS",
	} {
		if err := isAllowedSignedDownloadMirrorURL(blocked, false); !errors.Is(err, errUntrustedSignedMirrorURL) {
			t.Fatalf("Domain 3 must reject %q, got %v", blocked, err)
		}
	}
}

func TestParentChildTimeoutBudgetIncludesSignedMirror(t *testing.T) {
	serialWorst := mirrorProbeTimeout + apiProbeTimeout + webRedirectProbeTimeout + checksumsProbeTimeout + signedMirrorProbeTimeout
	if serialWorst >= autoCheckTimeout {
		t.Fatalf("serial probe chain (%v) must be strictly less than autoCheckTimeout (%v)", serialWorst, autoCheckTimeout)
	}
	if autoCheckTimeout < 55*time.Second {
		t.Fatalf("autoCheckTimeout = %v, want >= 55s", autoCheckTimeout)
	}
}

func makeSignedReleaseArchiveFixture(t *testing.T, targetTag string) (assetName string, archiveBytes []byte, archiveHex string) {
	t.Helper()
	goos, goarch := runtime.GOOS, runtime.GOARCH
	assetName = expectedAssetFilename(targetTag, goos, goarch)
	pkg := expectedReleasePackagePrefix(targetTag, goos, goarch)
	payload := []byte("verified-new-binary-" + targetTag)
	if goos == "windows" {
		archiveBytes = makeZip(t, []struct {
			name string
			body []byte
			mode fs.FileMode
		}{{name: pkg + "/mangaalpha.exe", body: payload}})
	} else {
		archiveBytes = makeTarGz(t, []struct {
			name     string
			typeflag byte
			body     []byte
			linkname string
		}{{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: payload}})
	}
	sum := sha256.Sum256(archiveBytes)
	archiveHex = hex.EncodeToString(sum[:])
	return assetName, archiveBytes, archiveHex
}

func TestSelfUpdateSignedMirrorFallbackAndZeroReplacementSecurity(t *testing.T) {
	ctx := context.Background()
	const targetTag = "v4.10.0"

	keyID, seed, _, testKeyring := syntheticUpdaterTestKey(t)
	assetName, archiveBytes, archiveHex := makeSignedReleaseArchiveFixture(t, targetTag)
	validSums := []byte(fmt.Sprintf("%s  %s\n", archiveHex, assetName))
	validSig, _, err := releasesig.Sign(releasesig.DefaultRepo, targetTag, keyID, seed, validSums)
	if err != nil {
		t.Fatalf("sign valid manifest: %v", err)
	}
	downgradeSig, _, err := releasesig.Sign(releasesig.DefaultRepo, "v4.9.0", keyID, seed, validSums)
	if err != nil {
		t.Fatalf("sign downgrade manifest: %v", err)
	}

	type scenario struct {
		name              string
		githubSumsStatus  int
		githubAssetMode   string // "503" | "corrupt"
		mirrorMode        string // "valid" | "tamper_sums" | "tamper_sig" | "missing_sig" | "tamper_archive" | "downgrade_replay" | "oversized_160m" | "forged_redirect"
		useProdKeyring    bool
		expectSuccess     bool
		expectErrContains string
	}

	scenarios := []scenario{
		{
			name:             "github_503_falls_back_to_signed_mirror_and_succeeds",
			githubSumsStatus: http.StatusServiceUnavailable,
			githubAssetMode:  "503",
			mirrorMode:       "valid",
			expectSuccess:    true,
		},
		{
			name:             "github_corrupt_archive_falls_back_to_signed_mirror_and_succeeds",
			githubSumsStatus: http.StatusOK,
			githubAssetMode:  "corrupt",
			mirrorMode:       "valid",
			expectSuccess:    true,
		},
		{
			name:              "tampered_sha256sums_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "tamper_sums",
			expectSuccess:     false,
			expectErrContains: "Ed25519",
		},
		{
			name:              "tampered_sig_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "tamper_sig",
			expectSuccess:     false,
			expectErrContains: "Ed25519",
		},
		{
			name:              "missing_sig_404_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "missing_sig",
			expectSuccess:     false,
			expectErrContains: "签名文件缺失",
		},
		{
			name:              "tampered_archive_bytes_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "tamper_archive",
			expectSuccess:     false,
			expectErrContains: "SHA-256",
		},
		{
			name:              "tag_downgrade_replay_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "downgrade_replay",
			expectSuccess:     false,
			expectErrContains: "Ed25519",
		},
		{
			name:              "production_keyring_rejects_synthetic_signed_mirror",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "valid",
			useProdKeyring:    true,
			expectSuccess:     false,
			expectErrContains: "Ed25519",
		},
		{
			name:              "oversized_over_160mib_rejected_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "oversized_160m",
			expectSuccess:     false,
			expectErrContains: "安全上限",
		},
		{
			name:              "forged_domain_redirect_blocked_zero_replacement",
			githubSumsStatus:  http.StatusServiceUnavailable,
			mirrorMode:        "forged_redirect",
			expectSuccess:     false,
			expectErrContains: "白名单",
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			rec := setupTestDiagnostics(t)
			installDir := t.TempDir()
			binName := "mangaalpha"
			if runtime.GOOS == "windows" {
				binName = "mangaalpha.exe"
			}
			origBinPath := filepath.Join(installDir, binName)
			origBinBytes := []byte("ORIGINAL-EXECUTABLE-V4.9.0-UNTOUCHED")
			if err := os.WriteFile(origBinPath, origBinBytes, 0o755); err != nil {
				t.Fatal(err)
			}

			var ghURL string
			ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/latest":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tag_name": targetTag,
						"html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
						"assets": []map[string]any{
							{"name": assetName, "browser_download_url": ghURL + "/dl/" + targetTag + "/" + assetName, "size": len(archiveBytes)},
							{"name": "SHA256SUMS", "browser_download_url": ghURL + "/dl/" + targetTag + "/SHA256SUMS", "size": len(validSums)},
						},
					})
				case "/dl/" + targetTag + "/SHA256SUMS":
					if sc.githubSumsStatus != http.StatusOK {
						w.WriteHeader(sc.githubSumsStatus)
						return
					}
					_, _ = w.Write(validSums)
				case "/dl/" + targetTag + "/" + assetName:
					if sc.githubAssetMode == "corrupt" {
						_, _ = w.Write([]byte("corrupted-github-archive-bytes"))
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ghSrv.Close()
			ghURL = ghSrv.URL

			mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/" + targetTag + "/SHA256SUMS":
					if sc.mirrorMode == "forged_redirect" {
						http.Redirect(w, r, "https://malpha.cc/releases/"+targetTag+"/SHA256SUMS", http.StatusFound)
						return
					}
					if sc.mirrorMode == "tamper_sums" {
						tampered := append([]byte(nil), validSums...)
						tampered[0] ^= 0x01
						_, _ = w.Write(tampered)
						return
					}
					_, _ = w.Write(validSums)
				case "/releases/" + targetTag + "/SHA256SUMS.sig":
					switch sc.mirrorMode {
					case "missing_sig":
						http.NotFound(w, r)
						return
					case "tamper_sig":
						tampered := strings.Replace(string(validSig), "Sig: ", "Sig: 0", 1)
						if len(tampered) > len(validSig) {
							tampered = tampered[:len(validSig)]
						}
						_, _ = w.Write([]byte(tampered))
						return
					case "downgrade_replay":
						_, _ = w.Write(downgradeSig)
						return
					default:
						_, _ = w.Write(validSig)
					}
				case "/releases/" + targetTag + "/" + assetName:
					switch sc.mirrorMode {
					case "tamper_archive":
						tampered := append([]byte(nil), archiveBytes...)
						tampered[len(tampered)-1] ^= 0xff
						_, _ = w.Write(tampered)
						return
					case "oversized_160m":
						w.Header().Set("Content-Length", strconv.FormatInt(releasesig.MaxMirrorAssetBytes+1, 10))
						w.WriteHeader(http.StatusOK)
						return
					default:
						_, _ = w.Write(archiveBytes)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer mirrorSrv.Close()

			svc := NewService(nil, nil)
			defer svc.Close()
			svc.SetCurrentVersion("v4.9.0")
			svc.releaseAPIURL = ghSrv.URL + "/releases/latest"
			svc.releaseDownloadBaseURL = ghSrv.URL + "/dl"
			svc.SetMirrorLatestURL("")
			svc.SetSignedDownloadMirrorBaseURL(mirrorSrv.URL)
			svc.allowLoopbackTest = true
			svc.restartNotifyDelay = 0
			svc.verifyBinaryFn = func(_ context.Context, binPath, expectedVersion string) error {
				raw, rErr := os.ReadFile(binPath)
				if rErr != nil {
					return rErr
				}
				if string(raw) != "verified-new-binary-"+expectedVersion {
					return errors.New("unexpected staged binary content")
				}
				return nil
			}
			if !sc.useProdKeyring {
				svc.releaseSigTrustedKeys = testKeyring
			}
			svc.SetEnvProbe(&EnvProbe{
				GOOS:           runtime.GOOS,
				GOARCH:         runtime.GOARCH,
				CurrentVersion: "v4.9.0",
				ExecutablePath: origBinPath,
				Args0:          origBinPath,
				TempDir:        "/nonexistent-tmp",
			})

			if _, err := svc.CheckNow(ctx); err != nil {
				t.Fatalf("CheckNow: %v", err)
			}
			if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: targetTag, BackupDB: false}); err != nil {
				t.Fatalf("StartSelfUpdate: %v", err)
			}

			if sc.expectSuccess {
				select {
				case plan := <-svc.RestartCh():
					defer plan.CleanupStaging()
					if plan.TargetVersion != targetTag {
						t.Fatalf("plan.TargetVersion = %q, want %q", plan.TargetVersion, targetTag)
					}
				case <-time.After(8 * time.Second):
					t.Fatalf("timed out waiting for RestartCh plan (status=%+v)", svc.Status(ctx))
				}
				var sawFallbackDiag bool
				for _, ev := range rec.Recent(10) {
					if ev.Stage == "self_update" && ev.Action == "signed_mirror_fallback_ok" {
						sawFallbackDiag = true
					}
				}
				if !sawFallbackDiag {
					t.Fatalf("expected signed_mirror_fallback_ok diagnostic event")
				}
				return
			}

			// Negative scenario: MUST fail, clean staging, NEVER send RestartCh, NEVER alter original binary!
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) {
				st := svc.Status(ctx)
				if st.SelfUpdateState == SelfUpdateStateFailed {
					if sc.expectErrContains != "" && !strings.Contains(st.SelfUpdateError, sc.expectErrContains) {
						t.Fatalf("SelfUpdateError = %q, want substring %q", st.SelfUpdateError, sc.expectErrContains)
					}
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if st := svc.Status(ctx); st.SelfUpdateState != SelfUpdateStateFailed {
				t.Fatalf("expected SelfUpdateStateFailed, got %+v", st)
			}
			select {
			case plan := <-svc.RestartCh():
				plan.CleanupStaging()
				t.Fatalf("unexpected SelfUpdatePlan emitted on rejected update: %+v", plan)
			default:
			}
			// Original executable MUST remain byte-for-byte identical.
			afterBytes, err := os.ReadFile(origBinPath)
			if err != nil || string(afterBytes) != string(origBinBytes) {
				t.Fatalf("original executable altered after rejected update: got=%q err=%v", string(afterBytes), err)
			}
			// Zero leftover staging directories.
			entries, err := os.ReadDir(installDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, ent := range entries {
				if strings.HasPrefix(ent.Name(), StagingDirPrefix) {
					t.Fatalf("leftover staging dir %s after rejection", ent.Name())
				}
			}
		})
	}
}

func TestSignedMirrorRejectsDL1ForbiddenAssetsBeforeNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewService(nil, nil)
	defer svc.Close()
	svc.allowLoopbackTest = true
	_, _, _, keyring := syntheticUpdaterTestKey(t)
	svc.releaseSigTrustedKeys = keyring

	mirrorClient, _ := svc.signedMirrorHTTPClient(context.Background(), 5*time.Second)
	defer mirrorClient.CloseIdleConnections()

	forbidden := []string{
		"bangumi-archive.db",
		"gallery-index.sqlite",
		"ehtag-db.sqlite3",
		"bangumi-archive-2026.tar.zst",
		"gallery-bundle.7z",
		"ehtag_v1.0.0.zip",
		"../mangaalpha-arm64.apk",
	}
	for _, badAsset := range forbidden {
		_, _, err := svc.fetchSignedMirrorVerifiedAsset(context.Background(), mirrorClient, srv.URL, "v4.10.0", badAsset, true)
		if !errors.Is(err, errMirrorAssetRejected) {
			t.Fatalf("asset %q: expected errMirrorAssetRejected, got %v", badAsset, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("forbidden DL-1 assets must be rejected before any HTTP call; hits=%d", hits.Load())
	}
}

func TestCheckNowDiscoveryFallsBackToSignedMirror(t *testing.T) {
	ctx := context.Background()
	const targetTag = "v4.10.0"
	assetName := expectedAssetFilename(targetTag, "linux", "amd64")
	keyID, seed, _, testKeyring := syntheticUpdaterTestKey(t)
	sums := []byte(strings.Repeat("a", 64) + "  " + assetName + "\n")
	sig, _, err := releasesig.Sign(releasesig.DefaultRepo, targetTag, keyID, seed, sums)
	if err != nil {
		t.Fatal(err)
	}

	var serveBadSig atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mirror/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tagName":     targetTag,
				"publishedAt": "2026-12-26T00:00:00Z",
			})
		case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
			w.WriteHeader(http.StatusTooManyRequests)
		case "/gh/" + targetTag + "/SHA256SUMS":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/releases/" + targetTag + "/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/releases/" + targetTag + "/SHA256SUMS.sig":
			if serveBadSig.Load() {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// 1. Valid signed mirror heals GitHub 503 checksums -> ChecksumsUnavailable=false.
	svc := NewService(nil, nil)
	defer svc.Close()
	svc.SetCurrentVersion("v4.9.0")
	svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
	svc.releaseDownloadBaseURL = ts.URL + "/gh"
	svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
	svc.SetSignedDownloadMirrorBaseURL(ts.URL)
	svc.releaseSigTrustedKeys = testKeyring
	svc.goos = "linux"
	svc.goarch = "amd64"
	svc.allowLoopbackTest = true

	st, err := svc.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow failed: %v", err)
	}
	if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable || st.AssetName != assetName {
		t.Fatalf("expected hydrated update via signed mirror, got %+v", st)
	}
	// Stored AssetURL & ChecksumsURL remain canonical Domain 2 URLs.
	if !strings.HasPrefix(st.AssetURL, ts.URL+"/gh/") || !strings.HasPrefix(st.ChecksumsURL, ts.URL+"/gh/") {
		t.Fatalf("expected canonical Domain 2 URLs preserved, got asset=%q checksums=%q", st.AssetURL, st.ChecksumsURL)
	}

	// 2. Missing .sig on signed mirror must NOT trust unsigned mirror -> ChecksumsUnavailable=true.
	serveBadSig.Store(true)
	st2, err := svc.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow partial discovery failed: %v", err)
	}
	if !st2.HasUpdate || !st2.ChecksumsUnavailable {
		t.Fatalf("expected ChecksumsUnavailable=true when signed mirror lacks .sig, got %+v", st2)
	}
}

func TestDownloadVerifiedAssetFallsBackToSignedMirrorAndFailsClosedOnInvalidGitHubSig(t *testing.T) {
	ctx := context.Background()
	const targetTag = "v4.10.0"
	const assetName = "mangaalpha-arm64.apk"
	apkPayload := []byte("official-signed-apk-payload-v4.10.0")
	apkSum := sha256.Sum256(apkPayload)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(apkSum[:]), assetName))
	keyID, seed, _, testKeyring := syntheticUpdaterTestKey(t)
	validSig, _, err := releasesig.Sign(releasesig.DefaultRepo, targetTag, keyID, seed, sums)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("github_download_503_falls_back_to_signed_mirror", func(t *testing.T) {
		var srvURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": targetTag,
					"html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": srvURL + "/gh/" + assetName, "size": len(apkPayload)},
						{"name": "SHA256SUMS", "browser_download_url": srvURL + "/gh/SHA256SUMS", "size": len(sums)},
					},
				})
			case "/gh/SHA256SUMS", "/gh/" + assetName:
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/releases/" + targetTag + "/SHA256SUMS":
				_, _ = w.Write(sums)
			case "/releases/" + targetTag + "/SHA256SUMS.sig":
				_, _ = w.Write(validSig)
			case "/releases/" + targetTag + "/" + assetName:
				_, _ = w.Write(apkPayload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		srvURL = ts.URL

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.9.0")
		svc.releaseAPIURL = ts.URL + "/api/latest"
		svc.SetMirrorLatestURL("")
		svc.SetSignedDownloadMirrorBaseURL(ts.URL)
		svc.releaseSigTrustedKeys = testKeyring
		svc.goos = "android"
		svc.goarch = "arm64"
		svc.allowLoopbackTest = true

		gotPath, err := svc.DownloadVerifiedAsset(ctx, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("DownloadVerifiedAsset fallback failed: %v", err)
		}
		gotBytes, err := os.ReadFile(gotPath)
		if err != nil || string(gotBytes) != string(apkPayload) {
			t.Fatalf("downloaded payload mismatch: err=%v len=%d", err, len(gotBytes))
		}
	})

	t.Run("github_present_invalid_sig_fails_closed", func(t *testing.T) {
		var srvURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": targetTag,
					"html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": srvURL + "/gh/" + assetName, "size": len(apkPayload)},
						{"name": "SHA256SUMS", "browser_download_url": srvURL + "/gh/SHA256SUMS", "size": len(sums)},
					},
				})
			case "/gh/SHA256SUMS":
				_, _ = w.Write(sums)
			case "/gh/SHA256SUMS.sig":
				_, _ = w.Write([]byte("MA-REL-SIG-V1\nKeyID: unknown\nTag: v4.10.0\nFile: SHA256SUMS\nSHA256: " + strings.Repeat("0", 64) + "\nSig: " + strings.Repeat("0", 128) + "\n"))
			case "/gh/" + assetName:
				_, _ = w.Write(apkPayload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		srvURL = ts.URL

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.9.0")
		svc.releaseAPIURL = ts.URL + "/api/latest"
		svc.SetMirrorLatestURL("")
		svc.SetSignedDownloadMirrorBaseURL("")
		svc.releaseSigTrustedKeys = testKeyring
		svc.goos = "android"
		svc.goarch = "arm64"
		svc.allowLoopbackTest = true

		if _, err := svc.DownloadVerifiedAsset(ctx, t.TempDir(), nil); err == nil {
			t.Fatal("expected DownloadVerifiedAsset to fail closed when GitHub serves an invalid SHA256SUMS.sig")
		}
	})
}
