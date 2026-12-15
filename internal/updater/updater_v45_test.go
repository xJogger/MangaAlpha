package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func setupTestDiagnostics(t *testing.T) *diagnostics.Recorder {
	t.Helper()
	prev := diagnostics.Default()
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	diagnostics.SetDefault(rec)
	t.Cleanup(func() { diagnostics.SetDefault(prev) })
	return rec
}

func TestAllowedMirrorHostStrictlyIsolatedFromDownloadHosts(t *testing.T) {
	if err := isAllowedMirrorURL(DefaultMirrorLatestURL, false); err != nil {
		t.Fatalf("expected DefaultMirrorLatestURL allowed for mirror discovery: %v", err)
	}
	if err := isAllowedMirrorURL("https://evil.example/releases/latest.json", false); err == nil {
		t.Fatal("expected untrusted mirror host rejected")
	}
	// Crucial security invariant: malpha.cc must NEVER be accepted as binary/SHA256SUMS download host!
	if err := isAllowedUpdateURL("https://malpha.cc/releases/latest.json", false); err == nil {
		t.Fatal("malpha.cc must NEVER be allowed in allowedUpdateHosts for binary/checksum downloads")
	}
}

func TestCheckNowThreeTierFallbackAPITimeout5xxAndMirrorJSON(t *testing.T) {
	ctx := context.Background()

	origAPITimeout := apiProbeTimeout
	origWebTimeout := webRedirectProbeTimeout
	apiProbeTimeout = 120 * time.Millisecond
	webRedirectProbeTimeout = 120 * time.Millisecond
	t.Cleanup(func() {
		apiProbeTimeout = origAPITimeout
		webRedirectProbeTimeout = origWebTimeout
	})

	const targetTag = "v4.5.0"
	assetName := expectedAssetFilename(targetTag, "linux", "amd64")
	assetBody := []byte("fake-release-v4.5.0-payload")
	sum := sha256.Sum256(assetBody)
	sumHex := hex.EncodeToString(sum[:])

	t.Run("api_timeout_falls_back_to_web_redirect", func(t *testing.T) {
		rec := setupTestDiagnostics(t)
		var webHits, mirrorHits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest":
				select {
				case <-time.After(400 * time.Millisecond):
					w.WriteHeader(http.StatusOK)
				case <-r.Context().Done():
				}
			case "/web/latest":
				webHits.Add(1)
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				w.WriteHeader(http.StatusOK)
			case "/dl/" + targetTag + "/SHA256SUMS":
				fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow failed: %v", err)
		}
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
			t.Fatalf("unexpected status: %+v", st)
		}
		if webHits.Load() != 1 || mirrorHits.Load() != 0 {
			t.Fatalf("expected web=1 mirror=0, got web=%d mirror=%d", webHits.Load(), mirrorHits.Load())
		}
		events := rec.Recent(10)
		if len(events) == 0 || events[len(events)-1].Stage != "update_check" ||
			events[len(events)-1].Action != "fallback_ok" ||
			events[len(events)-1].Meta["phase"] != "web_redirect" ||
			events[len(events)-1].Meta["proxied"] != false {
			t.Fatalf("expected concise fallback_ok diagnostic with phase=web_redirect, got %+v", events)
		}
	})

	t.Run("api_502_and_web_503_fall_back_to_mirror_json", func(t *testing.T) {
		rec := setupTestDiagnostics(t)
		var mirrorHits, sumHits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest":
				w.WriteHeader(http.StatusBadGateway)
			case "/web/latest":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tagName":     targetTag,
					"htmlUrl":     "https://evil.example/phish", // must be ignored in favor of canonical GitHub URL
					"publishedAt": "2026-12-15T12:00:00Z",
				})
			case "/dl/" + targetTag + "/SHA256SUMS":
				sumHits.Add(1)
				fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow mirror fallback failed: %v", err)
		}
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
			t.Fatalf("unexpected mirror status: %+v", st)
		}
		if st.ReleaseURL != DefaultReleaseTagBaseURL+"/"+targetTag {
			t.Fatalf("ReleaseURL = %q, want canonical GitHub URL", st.ReleaseURL)
		}
		if st.PublishedAt != "2026-12-15T12:00:00Z" || st.ChecksumsURL != ts.URL+"/dl/"+targetTag+"/SHA256SUMS" {
			t.Fatalf("unexpected mirror metadata/checksums URL: %+v", st)
		}
		if mirrorHits.Load() != 1 || sumHits.Load() != 1 {
			t.Fatalf("expected mirror=1 sum=1, got mirror=%d sum=%d", mirrorHits.Load(), sumHits.Load())
		}
		events := rec.Recent(10)
		if len(events) == 0 || events[len(events)-1].Action != "fallback_ok" ||
			events[len(events)-1].Meta["phase"] != "mirror_json" ||
			events[len(events)-1].Meta["httpStatus"] != float64(http.StatusBadGateway) {
			t.Fatalf("expected mirror_json fallback_ok diagnostic, got %+v", events)
		}
	})

	t.Run("mirror_rejects_prerelease_tag", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest", "/web/latest":
				w.WriteHeader(http.StatusBadGateway)
			case "/mirror/latest.json":
				_ = json.NewEncoder(w).Encode(map[string]any{"tagName": "v4.5.0-rc.1"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if !errors.Is(err, errInvalidReleaseTag) {
			t.Fatalf("expected errInvalidReleaseTag for mirror prerelease, got %v", err)
		}
		if st.LatestVersion != "" || st.HasUpdate {
			t.Fatalf("expected empty status on invalid mirror tag, got %+v", st)
		}
	})
}

func TestCheckNowChecksumsUnavailablePreservesDiscoveredVersionAndBlocksSelfUpdate(t *testing.T) {
	ctx := context.Background()
	rec := setupTestDiagnostics(t)

	installDir := t.TempDir()
	bin := filepath.Join(installDir, "mangaalpha")
	if err := os.WriteFile(bin, []byte("v4.4.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/latest", "/web/latest":
			w.WriteHeader(http.StatusBadGateway)
		case "/mirror/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tagName":     "v4.5.0",
				"htmlUrl":     "https://github.com/xJogger/MangaAlpha/releases/tag/v4.5.0",
				"publishedAt": "2026-12-15T12:00:00Z",
			})
		case "/dl/v4.5.0/SHA256SUMS":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	store, err := database.Open(filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := NewService(store, nil)
	defer svc.Close()
	svc.SetCurrentVersion("v4.4.0")
	svc.releaseAPIURL = ts.URL + "/api/latest"
	svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
	svc.releaseDownloadBaseURL = ts.URL + "/dl"
	svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
	svc.goos = "linux"
	svc.goarch = "amd64"
	svc.inDocker = false
	svc.allowLoopbackTest = true
	svc.SetEnvProbe(&EnvProbe{
		GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v4.4.0",
		ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
	})

	st, err := svc.CheckNow(ctx)
	if err != nil {
		t.Fatalf("expected partial discovery not to hard-fail CheckNow, got err=%v", err)
	}
	if !st.HasUpdate || st.LatestVersion != "v4.5.0" || !st.ChecksumsUnavailable {
		t.Fatalf("expected HasUpdate=true LatestVersion=v4.5.0 ChecksumsUnavailable=true, got %+v", st)
	}
	if st.ReleaseURL != DefaultReleaseTagBaseURL+"/v4.5.0" {
		t.Fatalf("ReleaseURL = %q, want canonical release tag URL", st.ReleaseURL)
	}
	if st.SelfUpdateSupported || !strings.Contains(st.SelfUpdateReason, "校验文件") {
		t.Fatalf("expected selfUpdateSupported=false with checksums reason, got %+v", st)
	}
	if _, applyErr := svc.StartSelfUpdate(ctx, ApplyRequest{Version: "v4.5.0"}); !errors.Is(applyErr, ErrSelfUpdateUnsupported) {
		t.Fatalf("expected StartSelfUpdate blocked with ErrSelfUpdateUnsupported, got %v", applyErr)
	}

	// Verify diagnostics recorded both mirror_json fallback_ok and checksums_unavailable.
	events := rec.Recent(10)
	var sawMirror, sawChecksums bool
	for _, ev := range events {
		if ev.Stage == "update_check" && ev.Action == "fallback_ok" && ev.Meta["phase"] == "mirror_json" {
			sawMirror = true
		}
		if ev.Stage == "update_check" && ev.Action == "checksums_unavailable" && ev.Meta["phase"] == "checksums" && ev.Meta["httpStatus"] == float64(http.StatusServiceUnavailable) {
			sawChecksums = true
		}
	}
	if !sawMirror || !sawChecksums {
		t.Fatalf("expected mirror_json + checksums diagnostics, got %+v", events)
	}
}

func TestAutoCheckExponentialBackoffAndManualBypass(t *testing.T) {
	ctx := context.Background()
	var (
		hits          atomic.Int32
		shouldSucceed atomic.Bool
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !shouldSucceed.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v4.4.0",
			"html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/v4.4.0",
		})
	}))
	defer ts.Close()

	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	svc := NewService(nil, nil)
	defer svc.Close()
	svc.SetCurrentVersion("v4.4.0")
	svc.releaseAPIURL = ts.URL + "/api/latest"
	svc.allowLoopbackTest = true
	svc.nowFunc = func() time.Time { return now }

	// Failures 1, 2, 3 run on consecutive hourly ticks.
	for i := 1; i <= 3; i++ {
		svc.maybeAutoCheck()
		if got := hits.Load(); got != int32(i) {
			t.Fatalf("failure #%d: hits=%d, want %d", i, got, i)
		}
		now = now.Add(1 * time.Hour)
	}

	// After 3rd failure (at t=2h), backoff is 6h: ticks at t=3h..7h must skip!
	for h := 1; h < 6; h++ {
		now = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC).Add(time.Duration(h) * time.Hour)
		svc.maybeAutoCheck()
		if got := hits.Load(); got != 3 {
			t.Fatalf("expected 6h backoff skip at +%dh, got hits=%d", h, got)
		}
	}

	// Manual CheckNow MUST bypass backoff immediately!
	if _, err := svc.CheckNow(ctx); err == nil {
		t.Fatal("expected manual CheckNow to hit failing server")
	}
	if got := hits.Load(); got != 4 {
		t.Fatalf("expected manual CheckNow to bypass backoff (hits=4), got %d", got)
	}

	// At +6h after 3rd auto failure (t=8h), 4th auto check runs and fails -> escalates to 12h backoff.
	now = time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	svc.maybeAutoCheck()
	if got := hits.Load(); got != 5 {
		t.Fatalf("expected 4th auto check after 6h backoff (hits=5), got %d", got)
	}

	// At +11h (t=19h), still skipped under 12h backoff.
	now = time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	svc.maybeAutoCheck()
	if got := hits.Load(); got != 5 {
		t.Fatalf("expected 12h backoff skip at +11h, got hits=%d", got)
	}

	// At +12h (t=20h), auto check runs and succeeds -> resets backoff counter to 0.
	shouldSucceed.Store(true)
	now = time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	svc.maybeAutoCheck()
	if got := hits.Load(); got != 6 {
		t.Fatalf("expected auto check after 12h backoff (hits=6), got %d", got)
	}
	svc.mu.RLock()
	failsAfterOK := svc.autoCheckFailures
	svc.mu.RUnlock()
	if failsAfterOK != 0 {
		t.Fatalf("expected autoCheckFailures reset to 0 after success, got %d", failsAfterOK)
	}
}
