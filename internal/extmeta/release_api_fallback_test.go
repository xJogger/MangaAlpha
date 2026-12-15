package extmeta

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func TestCheckRemoteUpdateReleaseAPIFallbackToDownloadURL(t *testing.T) {
	ctx := t.Context()

	cases := []struct {
		name           string
		apiBehavior    func(w http.ResponseWriter, r *http.Request)
		wantFromCode   string
		wantHTTPStatus int
	}{
		{
			name: "403_rate_limit",
			apiBehavior: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			},
			wantFromCode:   "RATE_LIMITED",
			wantHTTPStatus: http.StatusForbidden,
		},
		{
			name: "429_too_many_requests",
			apiBehavior: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`too many requests`))
			},
			wantFromCode:   "RATE_LIMITED",
			wantHTTPStatus: http.StatusTooManyRequests,
		},
		{
			name: "502_bad_gateway",
			apiBehavior: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
			wantFromCode:   "UPSTREAM_GATEWAY_ERROR",
			wantHTTPStatus: http.StatusBadGateway,
		},
		{
			name: "timeout",
			apiBehavior: func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-time.After(400 * time.Millisecond):
					w.WriteHeader(http.StatusOK)
				case <-r.Context().Done():
				}
			},
			wantFromCode:   "TIMEOUT",
			wantHTTPStatus: 0,
		},
	}

	origTimeout := releaseAPICheckTimeout
	releaseAPICheckTimeout = 120 * time.Millisecond
	t.Cleanup(func() { releaseAPICheckTimeout = origTimeout })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := testMetadataDiagnostics(t)
			var headHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/release":
					tc.apiBehavior(w, r)
				case "/dl/meta.sqlite.zst":
					if r.Method == http.MethodHead {
						headHits.Add(1)
					}
					w.Header().Set("ETag", `"etag-v2"`)
					w.Header().Set("Content-Length", "2048")
					w.WriteHeader(http.StatusOK)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			client := newSafeHTTPClient("", 5*time.Second, safeClientOptions{allowLoopbackForTest: true})

			// 1. ETag differs -> HasUpdate=true, fallback recorded.
			info, err := CheckRemoteUpdate(ctx, client, srv.URL+"/dl/meta.sqlite.zst", srv.URL+"/api/release", "meta.sqlite.zst", `"etag-v1"`, "", 1024, "2026-11-24T00:00:00Z")
			if err != nil {
				t.Fatalf("CheckRemoteUpdate fallback failed: %v", err)
			}
			if !info.HasUpdate || !info.FallbackUsed || info.DownloadURL != srv.URL+"/dl/meta.sqlite.zst" {
				t.Fatalf("unexpected fallback info: %+v", info)
			}
			if info.FallbackFromCode != tc.wantFromCode || info.FallbackHTTPStatus != tc.wantHTTPStatus {
				t.Fatalf("fallback meta = (%q, %d), want (%q, %d)", info.FallbackFromCode, info.FallbackHTTPStatus, tc.wantFromCode, tc.wantHTTPStatus)
			}
			if headHits.Load() != 1 {
				t.Fatalf("expected 1 HEAD fallback hit, got %d", headHits.Load())
			}

			events := rec.Recent(10)
			if len(events) == 0 {
				t.Fatal("expected release_api_fallback diagnostic event")
			}
			ev := events[len(events)-1]
			if ev.Component != "extmeta" || ev.Stage != "extmeta_sync" || ev.Action != "release_api_fallback" ||
				ev.Meta["phase"] != "release_api_fallback" || ev.Code != tc.wantFromCode {
				t.Fatalf("unexpected fallback diagnostic event: %+v", ev)
			}

			// 2. ETag matches -> HasUpdate=false (skips download unless force=true).
			same, err := CheckRemoteUpdate(ctx, client, srv.URL+"/dl/meta.sqlite.zst", srv.URL+"/api/release", "meta.sqlite.zst", `"etag-v2"`, "", 2048, "2026-11-24T00:00:00Z")
			if err != nil {
				t.Fatalf("CheckRemoteUpdate ETag match failed: %v", err)
			}
			if same.HasUpdate || !same.FallbackUsed || same.Reason != "up_to_date" {
				t.Fatalf("expected up-to-date skip on matching ETag, got %+v", same)
			}
		})
	}
}

func TestCheckRemoteUpdateReleaseAPIFallbackMissingValidatorsStillUpdates(t *testing.T) {
	ctx := t.Context()
	_ = testMetadataDiagnostics(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/release":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case "/dl/no-validators.sqlite.zst":
			// No ETag and no Last-Modified, even though Content-Length matches prevSize.
			w.Header().Set("Content-Length", "1024")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newSafeHTTPClient("", 5*time.Second, safeClientOptions{allowLoopbackForTest: true})
	info, err := CheckRemoteUpdate(ctx, client, srv.URL+"/dl/no-validators.sqlite.zst", srv.URL+"/api/release", "meta.sqlite.zst", "", "", 1024, "2026-11-24T00:00:00Z")
	if err != nil {
		t.Fatalf("CheckRemoteUpdate failed: %v", err)
	}
	if !info.HasUpdate || !info.FallbackUsed || info.Reason != "missing_validators" {
		t.Fatalf("expected HasUpdate=true when HEAD has no ETag/Last-Modified, got %+v", info)
	}
}

func TestManagerSyncReleaseAPIFallbackDownloadSkipForceAndDualFailure(t *testing.T) {
	ctx := t.Context()
	rec := testMetadataDiagnostics(t)

	// Build a valid compressed SQLite fixture for full end-to-end sync.
	rawPath := filepath.Join(t.TempDir(), "fixture.sqlite")
	createManagerGallery(t, rawPath, "Fallback Title")
	rawBytes, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	var zstBuf bytes.Buffer
	zw, err := zstd.NewWriter(&zstBuf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(rawBytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	payload := zstBuf.Bytes()

	var (
		apiStatus      atomic.Int32
		dlStatus       atomic.Int32
		etag           atomic.Value
		downloadGETCnt atomic.Int32
	)
	apiStatus.Store(http.StatusForbidden)
	dlStatus.Store(http.StatusOK)
	etag.Store(`"dl-v1"`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/release":
			code := int(apiStatus.Load())
			if code == http.StatusForbidden {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				return
			}
			w.WriteHeader(code)
		case "/dl/gallery.sqlite.zst":
			code := int(dlStatus.Load())
			if code != http.StatusOK {
				w.WriteHeader(code)
				return
			}
			w.Header().Set("ETag", etag.Load().(string))
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", "0")
				w.WriteHeader(http.StatusOK)
				return
			}
			downloadGETCnt.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newSafeHTTPClient("", 10*time.Second, safeClientOptions{allowLoopbackForTest: true})
	store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})

	src, err := m.AddCustomSource(ctx, database.MetadataSource{
		Name:          "Release Fallback Gallery",
		Kind:          KindOfflineSQLite,
		SchemaType:    SchemaGalleryV1,
		ReleaseAPIURL: srv.URL + "/api/release",
		DownloadURL:   srv.URL + "/dl/gallery.sqlite.zst",
		AssetName:     "gallery.sqlite.zst",
		Compression:   "zstd",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Initial sync: releaseApiUrl 403 -> falls back to downloadUrl -> downloads & indexes.
	syncManagerFixture(t, m, src, false, "success")
	if downloadGETCnt.Load() != 1 {
		t.Fatalf("expected 1 GET download on initial fallback sync, got %d", downloadGETCnt.Load())
	}
	saved, err := store.GetMetadataSource(ctx, src.ID)
	if err != nil || !saved.Ready || saved.RemoteETag != `"dl-v1"` {
		t.Fatalf("unexpected saved source after fallback sync: %+v err=%v", saved, err)
	}

	// 2. Second non-forced sync: releaseApiUrl 429 -> HEAD matches ETag -> skipped with 0 new GET downloads.
	apiStatus.Store(http.StatusTooManyRequests)
	syncManagerFixture(t, m, saved, false, "skipped")
	if downloadGETCnt.Load() != 1 {
		t.Fatalf("expected ETag match to skip GET download, got %d downloads", downloadGETCnt.Load())
	}

	// 3. Forced sync: releaseApiUrl 429 + HEAD matches ETag, but force=true -> re-downloads anyway!
	syncManagerFixture(t, m, saved, true, "success")
	if downloadGETCnt.Load() != 2 {
		t.Fatalf("expected force=true to bypass ETag skip and download, got %d downloads", downloadGETCnt.Load())
	}

	// 4. Dual failure: releaseApiUrl 403 rate-limit AND downloadUrl 503 -> clear phase-aware error.
	apiStatus.Store(http.StatusForbidden)
	dlStatus.Store(http.StatusServiceUnavailable)
	syncManagerFixture(t, m, saved, true, "failed")
	run := m.Syncs()[0]
	for _, want := range []string{"release_api", "download", "限流", "503", "代理"} {
		if !strings.Contains(run.Error, want) {
			t.Fatalf("dual-failure error %q missing %q", run.Error, want)
		}
	}
	if strings.Contains(run.Error, "请检查元数据链接") {
		t.Fatalf("dual-failure error should not use vague link message: %q", run.Error)
	}

	events := rec.Recent(20)
	foundFallback := false
	foundFailPhase := false
	for _, ev := range events {
		if ev.Action == "release_api_fallback" && ev.Meta["phase"] == "release_api_fallback" {
			foundFallback = true
		}
		if ev.Level == diagnostics.LevelError && ev.Stage == "extmeta_sync" && ev.Meta["phase"] == "download" {
			foundFailPhase = true
		}
	}
	if !foundFallback {
		t.Fatalf("missing release_api_fallback diagnostic event in %+v", events)
	}
	if !foundFailPhase {
		t.Fatalf("missing download phase failure diagnostic event in %+v", events)
	}

	// 5. Release API only (no downloadUrl) 403 rate limit -> distinct release_api message.
	_, singleErr := CheckRemoteUpdate(ctx, client, "", srv.URL+"/api/release", "gallery.sqlite.zst", "", "", 0, "")
	var phaseErr *SyncPhaseError
	if !errors.As(singleErr, &phaseErr) || phaseErr.Phase != SyncPhaseReleaseAPI {
		t.Fatalf("expected SyncPhaseError(release_api), got %v", singleErr)
	}
	desc := DescribeError(singleErr)
	if !strings.Contains(desc, "release_api") || !strings.Contains(desc, "限流") || !strings.Contains(desc, "代理") {
		t.Fatalf("unexpected release_api-only DescribeError: %q", desc)
	}
}
