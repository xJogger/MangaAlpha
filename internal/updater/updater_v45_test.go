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
	"sync"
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
	if err := isAllowedMirrorURL("https://evil.example/releases/latest.json", false); !errors.Is(err, errUntrustedMirrorURL) {
		t.Fatalf("expected errUntrustedMirrorURL for untrusted mirror host, got %v", err)
	}
	// Crucial security invariant: malpha.cc must NEVER be accepted as binary/SHA256SUMS download host!
	for _, blocked := range []string{
		"https://malpha.cc/releases/latest.json",
		"https://malpha.cc/releases/download/v4.6.0/SHA256SUMS",
		"https://malpha.cc/releases/download/v4.6.0/mangaalpha_v4.6.0_linux_amd64.tar.gz",
	} {
		if err := isAllowedUpdateURL(blocked, false); !errors.Is(err, errUntrustedUpdateURL) {
			t.Fatalf("malpha.cc URL %q must NEVER be allowed in allowedUpdateHosts (got %v)", blocked, err)
		}
	}
}

func TestCheckNowThreeTierFallbackAPITimeout5xxAndMirrorJSON(t *testing.T) {
	ctx := context.Background()

	origMirrorTimeout := mirrorProbeTimeout
	origAPITimeout := apiProbeTimeout
	origWebTimeout := webRedirectProbeTimeout
	mirrorProbeTimeout = 120 * time.Millisecond
	apiProbeTimeout = 120 * time.Millisecond
	webRedirectProbeTimeout = 120 * time.Millisecond
	t.Cleanup(func() {
		mirrorProbeTimeout = origMirrorTimeout
		apiProbeTimeout = origAPITimeout
		webRedirectProbeTimeout = origWebTimeout
	})

	const targetTag = "v4.5.0"
	assetName := expectedAssetFilename(targetTag, "linux", "amd64")
	assetBody := []byte("fake-release-v4.5.0-payload")
	sum := sha256.Sum256(assetBody)
	sumHex := hex.EncodeToString(sum[:])

	t.Run("mirror_timeout_falls_back_to_tier2_github_api", func(t *testing.T) {
		rec := setupTestDiagnostics(t)
		var mirrorHits, apiHits, webHits atomic.Int32
		var serverURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				select {
				case <-time.After(400 * time.Millisecond):
					w.WriteHeader(http.StatusOK)
				case <-r.Context().Done():
				}
			case "/api/releases/latest":
				apiHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name":     targetTag,
					"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
					"body":         "Tier 2 GitHub API release notes",
					"published_at": "2026-12-15T12:00:00Z",
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": serverURL + "/dl/" + targetTag + "/" + assetName, "size": len(assetBody)},
						{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + targetTag + "/SHA256SUMS", "size": 96},
					},
				})
			case "/web/latest":
				webHits.Add(1)
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		serverURL = ts.URL

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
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
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable || st.ReleaseNotes != "Tier 2 GitHub API release notes" {
			t.Fatalf("unexpected Tier 2 fallback status: %+v", st)
		}
		if mirrorHits.Load() != 1 || apiHits.Load() != 1 || webHits.Load() != 0 {
			t.Fatalf("expected mirror=1 api=1 web=0, got mirror=%d api=%d web=%d", mirrorHits.Load(), apiHits.Load(), webHits.Load())
		}
		events := rec.Recent(10)
		if len(events) == 0 || events[len(events)-1].Stage != "update_check" ||
			events[len(events)-1].Action != "fallback_ok" ||
			events[len(events)-1].Meta["phase"] != "api" ||
			events[len(events)-1].Meta["proxied"] != false {
			t.Fatalf("expected concise fallback_ok diagnostic with phase=api, got %+v", events)
		}
	})

	t.Run("mirror_502_and_api_timeout_fall_back_to_tier3_web_redirect", func(t *testing.T) {
		rec := setupTestDiagnostics(t)
		var mirrorHits, apiHits, webHits, sumHits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			case "/api/releases/latest":
				apiHits.Add(1)
				select {
				case <-time.After(400 * time.Millisecond):
					w.WriteHeader(http.StatusOK)
				case <-r.Context().Done():
				}
			case "/web/latest":
				webHits.Add(1)
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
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
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow Tier 3 fallback failed: %v", err)
		}
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
			t.Fatalf("unexpected Tier 3 status: %+v", st)
		}
		if mirrorHits.Load() != 1 || apiHits.Load() != 1 || webHits.Load() != 1 || sumHits.Load() != 1 {
			t.Fatalf("expected mirror=1 api=1 web=1 sum=1, got mirror=%d api=%d web=%d sum=%d",
				mirrorHits.Load(), apiHits.Load(), webHits.Load(), sumHits.Load())
		}
		events := rec.Recent(10)
		if len(events) == 0 || events[len(events)-1].Stage != "update_check" ||
			events[len(events)-1].Action != "fallback_ok" ||
			events[len(events)-1].Meta["phase"] != "web_redirect" ||
			events[len(events)-1].Meta["proxied"] != false {
			t.Fatalf("expected concise fallback_ok diagnostic with phase=web_redirect, got %+v", events)
		}
	})

	t.Run("mirror_disabled_skips_tier1_and_falls_back_api_to_web_redirect", func(t *testing.T) {
		var apiHits, webHits, sumHits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/releases/latest":
				apiHits.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			case "/web/latest":
				webHits.Add(1)
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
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
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL("")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow failed: %v", err)
		}
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
			t.Fatalf("unexpected status with disabled mirror: %+v", st)
		}
		if apiHits.Load() != 1 || webHits.Load() != 1 || sumHits.Load() != 1 {
			t.Fatalf("expected api=1 web=1 sum=1, got api=%d web=%d sum=%d", apiHits.Load(), webHits.Load(), sumHits.Load())
		}
	})

	t.Run("mirror_404_empty_tag_and_html_body_fall_back_to_tier2_github_api", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"mirror_404", http.StatusNotFound, "not found"},
			{"mirror_html_challenge", http.StatusOK, "<!doctype html><html><body>challenge</body></html>"},
			{"mirror_empty_json_object", http.StatusOK, `{}`},
			{"mirror_blank_tag_name", http.StatusOK, `{"tagName":"   "}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mirrorHits, apiHits atomic.Int32
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/mirror/latest.json":
						mirrorHits.Add(1)
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
					case "/api/releases/latest":
						apiHits.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"tag_name": targetTag,
							"html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
							"body":     "fallback notes",
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer ts.Close()

				svc := NewService(nil, nil)
				defer svc.Close()
				svc.SetCurrentVersion("v4.4.0")
				svc.releaseAPIURL = ts.URL + "/api/releases/latest"
				svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
				svc.allowLoopbackTest = true

				st, err := svc.CheckNow(ctx)
				if err != nil {
					t.Fatalf("%s CheckNow failed: %v", tc.name, err)
				}
				if !st.HasUpdate || st.LatestVersion != targetTag || mirrorHits.Load() != 1 || apiHits.Load() != 1 {
					t.Fatalf("%s unexpected result: st=%+v mirror=%d api=%d", tc.name, st, mirrorHits.Load(), apiHits.Load())
				}
			})
		}
	})

	t.Run("mirror_rejects_prerelease_tag", func(t *testing.T) {
		var apiHits, webHits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/latest":
				apiHits.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			case "/web/latest":
				webHits.Add(1)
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
		if apiHits.Load() != 0 || webHits.Load() != 0 {
			t.Fatalf("expected prerelease rejection without calling GitHub, got api=%d web=%d", apiHits.Load(), webHits.Load())
		}
	})
}

func TestCheckNowTier1MirrorUpToDateZeroGitHubRequests(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name           string
		currentVersion string
		mirrorTag      string
		wantLatest     string
	}{
		{"equal_version_zero_github_requests", "v4.6.0", "v4.6.0", "v4.6.0"},
		{"ahead_local_version_zero_github_requests", "v4.6.1", "v4.6.0", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := database.Open(filepath.Join(t.TempDir(), "tier1-uptodate.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			var mirrorHits, githubHits atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mirror/latest.json":
					mirrorHits.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tagName":     tc.mirrorTag,
						"htmlUrl":     "https://evil.example/phish", // must always be canonicalized to GitHub
						"publishedAt": "2026-12-18T00:00:00Z",
					})
				default:
					githubHits.Add(1)
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()

			svc := NewService(store, nil)
			defer svc.Close()
			svc.SetCurrentVersion(tc.currentVersion)
			svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
			svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
			svc.releaseDownloadBaseURL = ts.URL + "/dl"
			svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
			svc.allowLoopbackTest = true
			// Seed prior failure counters to prove Tier 1 up-to-date clears them.
			svc.mu.Lock()
			svc.lastError = "old error"
			svc.autoCheckFailures = 4
			svc.lastAutoFailAt = time.Now()
			svc.mu.Unlock()

			st, err := svc.CheckNow(ctx)
			if err != nil {
				t.Fatalf("CheckNow failed: %v", err)
			}
			if mirrorHits.Load() != 1 || githubHits.Load() != 0 {
				t.Fatalf("expected mirror=1 github=0, got mirror=%d github=%d", mirrorHits.Load(), githubHits.Load())
			}
			if st.HasUpdate || st.ChecksumsUnavailable || st.LastError != "" {
				t.Fatalf("unexpected up-to-date status: %+v", st)
			}
			if st.LatestVersion != tc.wantLatest {
				t.Fatalf("LatestVersion = %q, want %q", st.LatestVersion, tc.wantLatest)
			}
			if tc.wantLatest != "" {
				if st.ReleaseURL != DefaultReleaseTagBaseURL+"/"+tc.mirrorTag || st.PublishedAt != "2026-12-18T00:00:00Z" || st.CheckedAt == "" {
					t.Fatalf("unexpected cached metadata: %+v", st)
				}
			}

			svc.mu.RLock()
			fails := svc.autoCheckFailures
			lastFail := svc.lastAutoFailAt
			svc.mu.RUnlock()
			if fails != 0 || !lastFail.IsZero() {
				t.Fatalf("expected failure state cleared, got fails=%d lastFail=%v", fails, lastFail)
			}

			rawCache, err := store.GetSetting(ctx, SettingUpdateCacheJSON)
			if err != nil || !strings.Contains(rawCache, tc.mirrorTag) {
				t.Fatalf("expected persisted cache containing %q, got %q (err=%v)", tc.mirrorTag, rawCache, err)
			}
		})
	}
}

func TestCheckNowTier1MirrorNewVersion4AGitHubTagAPIAndDegradation(t *testing.T) {
	ctx := context.Background()
	const targetTag = "v4.6.0"
	assetName := expectedAssetFilename(targetTag, "linux", "amd64")
	assetBody := []byte("fake-release-v4.6.0-payload-4a")
	sum := sha256.Sum256(assetBody)
	sumHex := hex.EncodeToString(sum[:])

	t.Run("tag_api_success_fetches_full_release_notes_and_assets", func(t *testing.T) {
		var mirrorHits, tagAPIHits, latestAPIHits, webHits, sumHits atomic.Int32
		var serverURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tagName":     targetTag,
					"htmlUrl":     "https://evil.example/phish",
					"publishedAt": "2026-12-18T00:00:00Z",
				})
			case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
				tagAPIHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name":     targetTag,
					"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetTag,
					"body":         "## MangaAlpha v4.6.0\n- Tier 1 malpha.cc 4A smart discovery",
					"published_at": "2026-12-18T01:00:00Z",
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": serverURL + "/dl/" + targetTag + "/" + assetName, "size": len(assetBody)},
						{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + targetTag + "/SHA256SUMS", "size": 128},
					},
				})
			case "/repos/xJogger/MangaAlpha/releases/latest":
				latestAPIHits.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			case "/web/latest":
				webHits.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			case "/dl/" + targetTag + "/SHA256SUMS":
				sumHits.Add(1)
				fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		serverURL = ts.URL

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.2")
		svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow 4A tag API failed: %v", err)
		}
		if mirrorHits.Load() != 1 || tagAPIHits.Load() != 1 || latestAPIHits.Load() != 0 || webHits.Load() != 0 || sumHits.Load() != 0 {
			t.Fatalf("unexpected hit counts mirror=%d tagAPI=%d latestAPI=%d web=%d sum=%d",
				mirrorHits.Load(), tagAPIHits.Load(), latestAPIHits.Load(), webHits.Load(), sumHits.Load())
		}
		if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
			t.Fatalf("unexpected 4A status: %+v", st)
		}
		if st.ReleaseNotes != "## MangaAlpha v4.6.0\n- Tier 1 malpha.cc 4A smart discovery" {
			t.Fatalf("ReleaseNotes = %q", st.ReleaseNotes)
		}
		if st.AssetName != assetName || st.AssetSize != int64(len(assetBody)) ||
			st.AssetURL != ts.URL+"/dl/"+targetTag+"/"+assetName ||
			st.ChecksumsURL != ts.URL+"/dl/"+targetTag+"/SHA256SUMS" {
			t.Fatalf("unexpected 4A asset metadata: %+v", st)
		}
		if st.ReleaseURL != DefaultReleaseTagBaseURL+"/"+targetTag || st.PublishedAt != "2026-12-18T01:00:00Z" {
			t.Fatalf("unexpected release metadata: %+v", st)
		}
	})

	for _, statusCode := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(fmt.Sprintf("tag_api_http_%d_degrades_to_github_checksums", statusCode), func(t *testing.T) {
			rec := setupTestDiagnostics(t)
			var mirrorHits, tagAPIHits, webHits, sumHits atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mirror/latest.json":
					mirrorHits.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tagName":     targetTag,
						"htmlUrl":     "https://evil.example/phish", // must be canonicalized
						"publishedAt": "2026-12-18T00:00:00Z",
					})
				case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
					tagAPIHits.Add(1)
					if statusCode == http.StatusForbidden {
						w.Header().Set("X-RateLimit-Remaining", "0")
					}
					w.WriteHeader(statusCode)
					_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				case "/web/latest":
					webHits.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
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
			svc.SetCurrentVersion("v4.5.2")
			svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
			svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
			svc.releaseDownloadBaseURL = ts.URL + "/dl"
			svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
			svc.goos = "linux"
			svc.goarch = "amd64"
			svc.allowLoopbackTest = true

			st, err := svc.CheckNow(ctx)
			if err != nil {
				t.Fatalf("CheckNow 4A degradation (HTTP %d) failed: %v", statusCode, err)
			}
			if mirrorHits.Load() != 1 || tagAPIHits.Load() != 1 || webHits.Load() != 0 || sumHits.Load() != 1 {
				t.Fatalf("expected mirror=1 tagAPI=1 web=0 sum=1, got mirror=%d tagAPI=%d web=%d sum=%d",
					mirrorHits.Load(), tagAPIHits.Load(), webHits.Load(), sumHits.Load())
			}
			if !st.HasUpdate || st.LatestVersion != targetTag || st.ChecksumsUnavailable {
				t.Fatalf("unexpected degraded status: %+v", st)
			}
			if st.ReleaseNotes != mirrorReleaseNotesNotice {
				t.Fatalf("ReleaseNotes = %q, want mirrorReleaseNotesNotice", st.ReleaseNotes)
			}
			if st.ReleaseURL != DefaultReleaseTagBaseURL+"/"+targetTag ||
				st.PublishedAt != "2026-12-18T00:00:00Z" ||
				st.AssetName != assetName ||
				st.AssetURL != ts.URL+"/dl/"+targetTag+"/"+assetName ||
				st.ChecksumsURL != ts.URL+"/dl/"+targetTag+"/SHA256SUMS" {
				t.Fatalf("unexpected degraded metadata: %+v", st)
			}
			events := rec.Recent(10)
			if len(events) == 0 || events[len(events)-1].Action != "fallback_ok" ||
				events[len(events)-1].Meta["phase"] != "mirror_json" ||
				events[len(events)-1].Meta["httpStatus"] != float64(statusCode) {
				t.Fatalf("expected mirror_json fallback_ok diagnostic with httpStatus=%d, got %+v", statusCode, events)
			}
		})
	}

	t.Run("tag_api_authoritative_rejections_fallback_to_tier2_and_untrusted_assets_fail_closed", func(t *testing.T) {
		untrustedCases := []struct {
			name    string
			payload map[string]any
		}{
			{
				name: "untrusted_asset_host_malpha_rejected",
				payload: map[string]any{
					"tag_name": targetTag,
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": "https://malpha.cc/releases/download/" + targetTag + "/" + assetName, "size": 100},
						{"name": "SHA256SUMS", "browser_download_url": "https://github.com/xJogger/MangaAlpha/releases/download/" + targetTag + "/SHA256SUMS", "size": 64},
					},
				},
			},
			{
				name: "untrusted_checksums_host_malpha_rejected",
				payload: map[string]any{
					"tag_name": targetTag,
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": "https://github.com/xJogger/MangaAlpha/releases/download/" + targetTag + "/" + assetName, "size": 100},
						{"name": "SHA256SUMS", "browser_download_url": "https://malpha.cc/releases/download/" + targetTag + "/SHA256SUMS", "size": 64},
					},
				},
			},
		}

		for _, tc := range untrustedCases {
			t.Run(tc.name, func(t *testing.T) {
				var latestHits, sumHits atomic.Int32
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/mirror/latest.json":
						_ = json.NewEncoder(w).Encode(map[string]any{"tagName": targetTag})
					case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
						_ = json.NewEncoder(w).Encode(tc.payload)
					case "/repos/xJogger/MangaAlpha/releases/latest":
						latestHits.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v4.5.9"})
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
				svc.SetCurrentVersion("v4.5.2")
				svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
				svc.releaseDownloadBaseURL = ts.URL + "/dl"
				svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
				svc.goos = "linux"
				svc.goarch = "amd64"
				svc.allowLoopbackTest = true

				st, err := svc.CheckNow(ctx)
				if !errors.Is(err, errUntrustedUpdateURL) {
					t.Fatalf("%s err = %v, want errUntrustedUpdateURL", tc.name, err)
				}
				if st.LatestVersion != "" || st.AssetURL != "" || latestHits.Load() != 0 || sumHits.Load() != 0 {
					t.Fatalf("%s must fail closed without Tier 2 fallback or SHA256SUMS: st=%+v latestHits=%d sumHits=%d",
						tc.name, st, latestHits.Load(), sumHits.Load())
				}
			})
		}

		const fallbackStableTag = "v4.5.8"
		fallbackAssetName := expectedAssetFilename(fallbackStableTag, "linux", "amd64")
		fallbackCases := []struct {
			name    string
			status  int
			payload map[string]any
		}{
			{
				name:    "authoritative_404_falls_back_to_tier2_latest",
				status:  http.StatusNotFound,
				payload: map[string]any{"message": "Not Found"},
			},
			{
				name:    "draft_falls_back_to_tier2_latest",
				status:  http.StatusOK,
				payload: map[string]any{"tag_name": targetTag, "draft": true},
			},
			{
				name:    "prerelease_falls_back_to_tier2_latest",
				status:  http.StatusOK,
				payload: map[string]any{"tag_name": targetTag, "prerelease": true},
			},
			{
				name:    "tag_name_mismatch_falls_back_to_tier2_latest",
				status:  http.StatusOK,
				payload: map[string]any{"tag_name": "v4.5.9"},
			},
		}

		for _, tc := range fallbackCases {
			t.Run(tc.name, func(t *testing.T) {
				var tagHits, latestHits, sumHits atomic.Int32
				var serverURL string
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/mirror/latest.json":
						_ = json.NewEncoder(w).Encode(map[string]any{"tagName": targetTag})
					case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
						tagHits.Add(1)
						w.WriteHeader(tc.status)
						_ = json.NewEncoder(w).Encode(tc.payload)
					case "/repos/xJogger/MangaAlpha/releases/latest":
						latestHits.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"tag_name":     fallbackStableTag,
							"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/" + fallbackStableTag,
							"body":         "Real latest release from Tier 2",
							"published_at": "2026-12-17T00:00:00Z",
							"assets": []map[string]any{
								{"name": fallbackAssetName, "browser_download_url": serverURL + "/dl/" + fallbackStableTag + "/" + fallbackAssetName, "size": 1024},
								{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + fallbackStableTag + "/SHA256SUMS", "size": 64},
							},
						})
					case "/dl/" + targetTag + "/SHA256SUMS":
						sumHits.Add(1)
						w.WriteHeader(http.StatusServiceUnavailable)
					default:
						http.NotFound(w, r)
					}
				}))
				defer ts.Close()
				serverURL = ts.URL

				svc := NewService(nil, nil)
				defer svc.Close()
				svc.SetCurrentVersion("v4.5.2")
				svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
				svc.releaseDownloadBaseURL = ts.URL + "/dl"
				svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
				svc.goos = "linux"
				svc.goarch = "amd64"
				svc.allowLoopbackTest = true

				st, err := svc.CheckNow(ctx)
				if err != nil {
					t.Fatalf("%s CheckNow failed: %v", tc.name, err)
				}
				if sumHits.Load() != 0 || tagHits.Load() != 1 || latestHits.Load() != 1 {
					t.Fatalf("%s expected tagHits=1 latestHits=1 sumHits=0, got tag=%d latest=%d sum=%d",
						tc.name, tagHits.Load(), latestHits.Load(), sumHits.Load())
				}
				if !st.HasUpdate || st.LatestVersion != fallbackStableTag || st.ChecksumsUnavailable ||
					st.ReleaseNotes != "Real latest release from Tier 2" {
					t.Fatalf("%s unexpected Tier 2 fallback status: %+v", tc.name, st)
				}
			})
		}
	})
}

func TestUpdaterUserAgentZeroPIIFormat(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name     string
		ver      string
		goos     string
		goarch   string
		inDocker bool
		want     string
	}{
		{"linux_docker_semver", "v4.6.0", "linux", "amd64", true, "MangaAlpha/v4.6.0 (linux/amd64; docker)"},
		{"windows_binary_semver", "v4.6.0", "windows", "amd64", false, "MangaAlpha/v4.6.0 (windows/amd64; binary)"},
		{"bare_semver_gets_v_prefix", "4.6.0", "darwin", "arm64", false, "MangaAlpha/v4.6.0 (darwin/arm64; binary)"},
		{"local_metadata_stripped_zero_pii", "V4.6.0-local-alice-host+dirty.198.51.100.5", "linux", "arm64", true, "MangaAlpha/v4.6.0 (linux/arm64; docker)"},
		{"dev_version", "dev", "linux", "amd64", false, "MangaAlpha/dev (linux/amd64; binary)"},
		{"empty_version", "", "linux", "amd64", false, "MangaAlpha/dev (linux/amd64; binary)"},
		{"unparseable_custom_string_zero_pii", "my-nas-host/opt/manga", "linux", "amd64", true, "MangaAlpha/dev (linux/amd64; docker)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{
				currentVersion: tc.ver,
				goos:           tc.goos,
				goarch:         tc.goarch,
				inDocker:       tc.inDocker,
			}
			got := svc.userAgent()
			if got != tc.want {
				t.Fatalf("userAgent() = %q, want %q", got, tc.want)
			}
			for _, forbidden := range []string{"MangaAlpha-Updater", "alice", "198.51.100", "my-nas", "/opt"} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("userAgent() %q leaked forbidden token %q", got, forbidden)
				}
			}
		})
	}

	t.Run("outbound_requests_send_standard_ua_across_all_tiers_and_downloads", func(t *testing.T) {
		const targetTag = "v4.6.0"
		assetName := expectedAssetFilename(targetTag, "linux", "amd64")
		assetBody := []byte("ua-check-payload-v4.6.0")
		sum := sha256.Sum256(assetBody)
		sumHex := hex.EncodeToString(sum[:])
		wantUA := "MangaAlpha/v4.5.2 (linux/amd64; docker)"

		var seenMu sync.Mutex
		seenUAs := map[string]string{}
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ua := r.Header.Get("User-Agent")
			seenMu.Lock()
			seenUAs[r.URL.Path] = ua
			seenMu.Unlock()
			switch r.URL.Path {
			case "/mirror/latest.json":
				w.WriteHeader(http.StatusBadGateway)
			case "/api/releases/latest":
				w.WriteHeader(http.StatusTooManyRequests)
			case "/web/latest":
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
			case "/dl/" + targetTag + "/SHA256SUMS":
				fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			case "/dl/" + targetTag + "/" + assetName:
				_, _ = w.Write(assetBody)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.2")
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.inDocker = true
		svc.allowLoopbackTest = true

		if _, err := svc.CheckNow(ctx); err != nil {
			t.Fatalf("CheckNow failed: %v", err)
		}
		if _, err := svc.DownloadVerifiedAsset(ctx, t.TempDir(), nil); err != nil {
			t.Fatalf("DownloadVerifiedAsset failed: %v", err)
		}

		seenMu.Lock()
		defer seenMu.Unlock()
		for _, p := range []string{
			"/mirror/latest.json",
			"/api/releases/latest",
			"/web/latest",
			"/dl/" + targetTag + "/SHA256SUMS",
			"/dl/" + targetTag + "/" + assetName,
		} {
			if got := seenUAs[p]; got != wantUA {
				t.Fatalf("path %s received User-Agent %q, want %q", p, got, wantUA)
			}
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

	var apiHits, webHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/latest":
			apiHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/web/latest":
			webHits.Add(1)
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
	if apiHits.Load() != 1 || webHits.Load() != 0 {
		t.Fatalf("expected 4A tag API hit=1 and web redirect hit=0 after Tier 1 mirror discovery, got api=%d web=%d", apiHits.Load(), webHits.Load())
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

func TestTimeoutBudgetPartialDiscoveryAndIndependentSaveCached(t *testing.T) {
	if mirrorProbeTimeout != 5*time.Second {
		t.Fatalf("mirrorProbeTimeout = %v, want 5s so serial probe chain stays well below 45s", mirrorProbeTimeout)
	}
	serialMax := mirrorProbeTimeout + apiProbeTimeout + webRedirectProbeTimeout + checksumsProbeTimeout
	if serialMax >= 45*time.Second {
		t.Fatalf("worst-case serial probes (%v) must stay below 45s top-level timeout", serialMax)
	}

	t.Run("parent_deadline_exceeded_preserves_checksums_unavailable_and_persists_to_sqlite", func(t *testing.T) {
		store, err := database.Open(filepath.Join(t.TempDir(), "deadline-partial.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tagName":     "v4.6.0",
					"publishedAt": "2026-12-18T00:00:00Z",
				})
			case "/repos/xJogger/MangaAlpha/releases/tags/v4.6.0":
				w.WriteHeader(http.StatusTooManyRequests)
			case "/dl/v4.6.0/SHA256SUMS":
				select {
				case <-time.After(800 * time.Millisecond):
					w.WriteHeader(http.StatusOK)
				case <-r.Context().Done():
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(store, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.2")
		svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		// Parent ctx expires while SHA256SUMS hangs (DeadlineExceeded, NOT Canceled).
		shortCtx, cancel := context.WithTimeout(context.Background(), 180*time.Millisecond)
		defer cancel()

		st, err := svc.CheckNow(shortCtx)
		if err != nil {
			t.Fatalf("expected DeadlineExceeded on SHA256SUMS to preserve partial discovery, got err=%v", err)
		}
		if !st.HasUpdate || st.LatestVersion != "v4.6.0" || !st.ChecksumsUnavailable {
			t.Fatalf("expected HasUpdate=true LatestVersion=v4.6.0 ChecksumsUnavailable=true, got %+v", st)
		}

		// Verify saveCached used independent 2s DB timeout and actually wrote SQLite despite expired shortCtx!
		raw, dbErr := store.GetSetting(context.Background(), SettingUpdateCacheJSON)
		if dbErr != nil || !strings.Contains(raw, `"latestVersion":"v4.6.0"`) || !strings.Contains(raw, `"checksumsUnavailable":true`) {
			t.Fatalf("expected partial discovery persisted to SQLite despite expired caller ctx, got raw=%q err=%v", raw, dbErr)
		}
	})

	t.Run("explicit_context_cancel_does_not_persist_partial_discovery", func(t *testing.T) {
		store, err := database.Open(filepath.Join(t.TempDir(), "cancel-partial.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		sumStarted := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				_ = json.NewEncoder(w).Encode(map[string]any{"tagName": "v4.6.0"})
			case "/repos/xJogger/MangaAlpha/releases/tags/v4.6.0":
				w.WriteHeader(http.StatusTooManyRequests)
			case "/dl/v4.6.0/SHA256SUMS":
				close(sumStarted)
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(store, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.2")
		svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.allowLoopbackTest = true

		cancelCtx, cancel := context.WithCancel(context.Background())
		go func() {
			<-sumStarted
			cancel()
		}()

		st, err := svc.CheckNow(cancelCtx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if st.LatestVersion != "" || st.HasUpdate {
			t.Fatalf("expected no cached partial discovery on explicit cancel, got %+v", st)
		}
	})
}

func TestPointerOnlyCacheRollbackAndDevVersionHydration(t *testing.T) {
	ctx := context.Background()
	const targetTag = "v4.6.0"
	assetName := expectedAssetFilename(targetTag, "linux", "amd64")

	t.Run("dev_version_bypasses_pointer_short_circuit_and_hydrates_assets", func(t *testing.T) {
		var mirrorHits, tagHits atomic.Int32
		var serverURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"tagName": targetTag})
			case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
				tagHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": targetTag,
					"body":     "Hydrated dev notes",
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": serverURL + "/dl/" + targetTag + "/" + assetName, "size": 4096},
						{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + targetTag + "/SHA256SUMS", "size": 64},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		serverURL = ts.URL

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("dev")
		svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow for dev failed: %v", err)
		}
		if mirrorHits.Load() != 1 || tagHits.Load() != 1 {
			t.Fatalf("dev version must hydrate via tag API instead of pointer short-circuit; mirror=%d tag=%d",
				mirrorHits.Load(), tagHits.Load())
		}
		if st.AssetName != assetName || st.AssetURL == "" || st.ChecksumsURL == "" || st.ReleaseNotes != "Hydrated dev notes" {
			t.Fatalf("expected hydrated assets for dev version, got %+v", st)
		}
	})

	t.Run("rollback_to_older_binary_clears_pointer_only_cache_and_rehydrates", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "rollback-pointer.db")
		store, err := database.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		installDir := t.TempDir()
		bin := filepath.Join(installDir, "mangaalpha")
		if err := os.WriteFile(bin, []byte("v4.5.2"), 0o755); err != nil {
			t.Fatal(err)
		}

		var mirrorHits, tagHits atomic.Int32
		var serverURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/latest.json":
				mirrorHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tagName":     targetTag,
					"publishedAt": "2026-12-18T00:00:00Z",
				})
			case "/repos/xJogger/MangaAlpha/releases/tags/" + targetTag:
				tagHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": targetTag,
					"body":     "Full release notes",
					"assets": []map[string]any{
						{"name": assetName, "browser_download_url": serverURL + "/dl/" + targetTag + "/" + assetName, "size": 2048},
						{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + targetTag + "/SHA256SUMS", "size": 64},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()
		serverURL = ts.URL

		now := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
		// Step 1: Running v4.6.0 persists PointerOnly=true cache with zero GitHub requests.
		svcNew := NewService(store, nil)
		svcNew.SetCurrentVersion(targetTag)
		svcNew.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svcNew.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svcNew.goos = "linux"
		svcNew.goarch = "amd64"
		svcNew.inDocker = false
		svcNew.allowLoopbackTest = true
		svcNew.nowFunc = func() time.Time { return now }

		if _, err := svcNew.CheckNow(ctx); err != nil {
			t.Fatalf("v4.6.0 CheckNow failed: %v", err)
		}
		if mirrorHits.Load() != 1 || tagHits.Load() != 0 {
			t.Fatalf("v4.6.0 up-to-date expected mirror=1 tag=0, got mirror=%d tag=%d", mirrorHits.Load(), tagHits.Load())
		}
		rawSaved, err := store.GetSetting(ctx, SettingUpdateCacheJSON)
		if err != nil || !strings.Contains(rawSaved, `"pointerOnly":true`) {
			t.Fatalf("expected persisted pointerOnly:true cache, got %q err=%v", rawSaved, err)
		}

		// Step 2: Downgrading via SetCurrentVersion("v4.5.2") clears PointerOnly cache and never falsely reports missing package.
		svcNew.SetEnvProbe(&EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v4.5.2",
			ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
		})
		svcNew.SetCurrentVersion("v4.5.2")
		stAfterRollback := svcNew.Status(ctx)
		if stAfterRollback.HasUpdate || stAfterRollback.LatestVersion != "" || !stAfterRollback.SelfUpdateSupported ||
			strings.Contains(stAfterRollback.SelfUpdateReason, "缺少") {
			t.Fatalf("SetCurrentVersion rollback must clear unhydrated PointerOnly cache without false missing-asset error: %+v", stAfterRollback)
		}
		if _, applyErr := svcNew.StartSelfUpdate(ctx, ApplyRequest{Version: targetTag}); !errors.Is(applyErr, ErrNoUpdateAvailable) {
			t.Fatalf("expected ErrNoUpdateAvailable before hydration, got %v", applyErr)
		}
		svcNew.Close()

		// Step 3: Fresh restart on rolled-back binary v4.5.2 with PointerOnly cache in SQLite -> loadCached clears it.
		if err := store.SetSetting(ctx, SettingUpdateCacheJSON, rawSaved); err != nil {
			t.Fatal(err)
		}
		svcOld := NewService(store, nil)
		defer svcOld.Close()
		svcOld.currentVersion = "v4.5.2"
		svcOld.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
		svcOld.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
		svcOld.goos = "linux"
		svcOld.goarch = "amd64"
		svcOld.inDocker = false
		svcOld.allowLoopbackTest = true
		svcOld.nowFunc = func() time.Time { return now.Add(5 * time.Minute) }
		svcOld.SetEnvProbe(&EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v4.5.2",
			ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
		})
		svcOld.loadCached(ctx)

		stLoaded := svcOld.Status(ctx)
		if stLoaded.HasUpdate || stLoaded.LatestVersion != "" || !stLoaded.SelfUpdateSupported {
			t.Fatalf("loadCached on rollback must clear PointerOnly cache cleanly, got %+v", stLoaded)
		}
		rawCleared, _ := store.GetSetting(ctx, SettingUpdateCacheJSON)
		if strings.TrimSpace(rawCleared) != "" {
			t.Fatalf("expected DB cache cleared after rollback loadCached, got %q", rawCleared)
		}

		// Step 4: Even if an unhydrated PointerOnly entry is somehow in memory, Status masks it AND maybeAutoCheck immediately re-checks!
		svcOld.mu.Lock()
		svcOld.cached = cachedRelease{
			LatestVersion: targetTag,
			PointerOnly:   true,
			CheckedAt:     now.Format(time.RFC3339),
		}
		svcOld.mu.Unlock()
		stMasked := svcOld.Status(ctx)
		if stMasked.HasUpdate || stMasked.LatestVersion != "" || !stMasked.SelfUpdateSupported {
			t.Fatalf("Status must mask in-memory unhydrated PointerOnly cache, got %+v", stMasked)
		}
		svcOld.maybeAutoCheck()
		if tagHits.Load() != 1 {
			t.Fatalf("maybeAutoCheck must immediately re-check unhydrated PointerOnly cache without 24h throttle; tagHits=%d", tagHits.Load())
		}
		stHydrated := svcOld.Status(ctx)
		if !stHydrated.HasUpdate || !stHydrated.SelfUpdateSupported || stHydrated.AssetName != assetName || stHydrated.AssetURL == "" {
			t.Fatalf("expected fully hydrated release after maybeAutoCheck, got %+v", stHydrated)
		}
	})
}

func TestAutoCheckAheadLocalVersionRetains24hThrottle(t *testing.T) {
	var mirrorHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mirror/latest.json" {
			mirrorHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tagName":     "v4.6.0",
				"publishedAt": "2026-12-18T00:00:00Z",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	now := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	svc := NewService(nil, nil)
	defer svc.Close()
	svc.SetCurrentVersion("v4.6.1") // Ahead of mirror v4.6.0 right after release
	svc.releaseAPIURL = ts.URL + "/repos/xJogger/MangaAlpha/releases/latest"
	svc.SetMirrorLatestURL(ts.URL + "/mirror/latest.json")
	svc.allowLoopbackTest = true
	svc.nowFunc = func() time.Time { return now }

	// First tick hits mirror once and stores stale display-masked cache with CheckedAt.
	svc.maybeAutoCheck()
	if got := mirrorHits.Load(); got != 1 {
		t.Fatalf("initial maybeAutoCheck mirrorHits = %d, want 1", got)
	}
	if st := svc.Status(context.Background()); st.HasUpdate || st.LatestVersion != "" {
		t.Fatalf("expected display fields hidden for stale mirror tag, got %+v", st)
	}

	// Hourly ticks across the next 23 hours MUST stay throttled (zero extra mirror requests).
	for h := 1; h < 24; h++ {
		now = time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC).Add(time.Duration(h) * time.Hour)
		svc.maybeAutoCheck()
		if got := mirrorHits.Load(); got != 1 {
			t.Fatalf("ahead local version must keep 24h throttle at +%dh, got mirrorHits=%d", h, got)
		}
	}

	// At +24h, throttle expires and mirror is queried again.
	now = time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC).Add(DefaultCheckInterval)
	svc.maybeAutoCheck()
	if got := mirrorHits.Load(); got != 2 {
		t.Fatalf("expected mirror check after 24h interval, got mirrorHits=%d", got)
	}
}
