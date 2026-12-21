package httpserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/feedback"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

func TestTelemetryAdminEndpointsRBACZeroLeakAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()

	store, err := database.OpenTestStore(t, filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader",
		Password: v33TestPassword,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a real library, series, and book with intentionally sensitive mock names
	// to prove neither telemetry preview nor POST /telemetry ever leaks them.
	const (
		secretLibName    = "SECRET_PRIVATE_LIBRARY_ALPHA"
		secretSeriesName = "SECRET_MANGA_TITLE_OMEGA"
		secretBookName   = "secret_private_vol01.cbz"
		secretUnixPath   = "/home/alice/manga/vol1.cbz"
		secretIP         = "192.168.1.99"
		secretToken      = "tok_private_secret_778899"
	)
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:           "lib-secret-1",
		Name:         secretLibName,
		ProviderType: database.ProviderLocal,
		RootPath:     filepath.Join(dir, "books"),
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-secret-1','lib-secret-1','cid-1',?,'',1,?,?,'scan-1')`, secretSeriesName, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-secret-1','ser-secret-1','lib-secret-1','vol1.cbz','cid-1','',?,1024,1,?,?,'scan-1')`, secretBookName, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	validDisplayCode, err := feedback.GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	validCanonical, _ := feedback.NormalizeCode(validDisplayCode)

	var (
		uploadMu     sync.Mutex
		lastFields   map[string]string
		lastDiagText string
	)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/feedback/v1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"displayName": "核心测试官",
				"githubLogin": "",
				"codeTail":    validCanonical[len(validCanonical)-4:],
				"tier":        "regular",
				"featuredBadges": []map[string]any{
					{"code": "core_user", "label": "核心用户", "icon": "star", "tier": 3},
				},
				"telemetry": map[string]any{
					"autoUploadDefault": true,
					"serverAllowed":     true,
				},
			})
		case "/api/feedback/v1/telemetry":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fields := map[string]string{}
			var diagText string
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(part)
				_ = part.Close()
				if part.FormName() == "diagnostics" {
					if zr, gErr := gzip.NewReader(bytes.NewReader(b)); gErr == nil {
						raw, _ := io.ReadAll(zr)
						_ = zr.Close()
						diagText = string(raw)
					}
				} else {
					fields[part.FormName()] = string(b)
				}
			}
			uploadMu.Lock()
			lastFields = fields
			lastDiagText = diagText
			uploadMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"id":         "tel_http_1",
				"reportKind": fields["reportKind"],
				"periodDay":  fields["periodDay"],
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(worker.Close)

	rec, err := diagnostics.New(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	rec.Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "archive",
		Stage:     "page_read",
		Code:      "READ_WARN",
		Detail:    "path=" + secretUnixPath + " ip=" + secretIP + " token=" + secretToken + " code=" + validDisplayCode,
	})

	gate := upgrade.NewGate(nil)
	fbSvc := feedback.NewService(feedback.Options{
		Endpoint:         worker.URL + "/api/feedback/v1",
		HTTPClient:       worker.Client(),
		Store:            feedback.NewSettingStore(store),
		AppVersion:       "v4.8.0-test",
		TelemetryMetrics: rec.Metrics(),
		UpgradeGate:      gate,
		LibraryScaleProvider: func(c context.Context) feedback.TelemetryScaleRaw {
			adminCtx := database.WithUserScope(c, database.UserScope{
				UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
			})
			libs, series, books, _, _ := store.Counts(adminCtx)
			return feedback.TelemetryScaleRaw{
				LibrariesCount: int(libs),
				SeriesCount:    series,
				BooksCount:     books,
				MainDBBytes:    store.DatabaseSizeBytes(),
			}
		},
		DiagnosticsExport: func(context.Context) string {
			return rec.ExportSanitized(200)
		},
	})
	t.Cleanup(fbSvc.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(store, oneonefive.New(store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithDiagnostics(rec).
		WithTelemetryMetrics(rec.Metrics()).
		WithUpgradeGate(gate).
		WithFeedback(fbSvc)
	t.Cleanup(srv.Close)
	handler := srv.Handler()

	doReq := func(user, method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, "http://bookshelf.local"+target, reader)
		if user != "" {
			req.SetBasicAuth(user, v33TestPassword)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://bookshelf.local")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. Access control: unauth -> 401; non-admin -> 403; cross-origin PUT -> 403.
	if w := doReq("", http.MethodGet, "/admin/api/feedback/telemetry/preview", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth preview = %d, want 401", w.Code)
	}
	if w := doReq("reader", http.MethodGet, "/admin/api/feedback/telemetry/preview", ""); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin preview = %d, want 403", w.Code)
	}
	if w := doReq("reader", http.MethodPut, "/admin/api/feedback/telemetry", `{"enabled":false}`); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin PUT telemetry = %d, want 403", w.Code)
	}
	csrfReq := httptest.NewRequest(http.MethodPut, "http://bookshelf.local/admin/api/feedback/telemetry", strings.NewReader(`{"enabled":false}`))
	csrfReq.SetBasicAuth("owner", v33TestPassword)
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfRec := httptest.NewRecorder()
	handler.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PUT telemetry = %d, want 403", csrfRec.Code)
	}

	// 2. Unbound PUT returns 409 FEEDBACK_NOT_BOUND; invalid body returns 400.
	if w := doReq("owner", http.MethodPut, "/admin/api/feedback/telemetry", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled PUT = %d body=%s, want 400", w.Code, w.Body.String())
	}
	if w := doReq("owner", http.MethodPut, "/admin/api/feedback/telemetry", `{"enabled":true}`); w.Code != http.StatusConflict {
		t.Fatalf("unbound PUT telemetry = %d body=%s, want 409", w.Code, w.Body.String())
	}

	// 3. Bind maintainer code -> default effectiveEnabled=true, displayName + core_user present.
	bindRec := doReq("owner", http.MethodPost, "/admin/api/feedback/bind", `{"code":"`+validDisplayCode+`"}`)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("bind status=%d body=%s", bindRec.Code, bindRec.Body.String())
	}

	// Hit shelf and FTS search routes so routeLatencyMs records real samples.
	if w := doReq("owner", http.MethodGet, "/admin/api/bookshelf/series", ""); w.Code != http.StatusOK {
		t.Fatalf("bookshelf series status=%d", w.Code)
	}
	if w := doReq("owner", http.MethodGet, "/api/v1/series?search=test", ""); w.Code != http.StatusOK {
		t.Fatalf("series search status=%d", w.Code)
	}

	// 4. Toggle telemetry OFF -> returns updated Status with effectiveEnabled=false while keeping identity & badge.
	offRec := doReq("owner", http.MethodPut, "/admin/api/feedback/telemetry", `{"enabled":false}`)
	if offRec.Code != http.StatusOK {
		t.Fatalf("PUT telemetry false status=%d body=%s", offRec.Code, offRec.Body.String())
	}
	if cc := offRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("PUT telemetry Cache-Control = %q, want private, no-store", cc)
	}
	var stOff feedback.Status
	if err := json.Unmarshal(offRec.Body.Bytes(), &stOff); err != nil {
		t.Fatal(err)
	}
	if stOff.DisplayName != "核心测试官" || len(stOff.Badges) != 1 || stOff.Badges[0].Code != "core_user" {
		t.Fatalf("opt-out altered identity/badges: %+v", stOff)
	}
	if stOff.Telemetry == nil || stOff.Telemetry.EffectiveEnabled || stOff.Telemetry.LocalPreference != "0" {
		t.Fatalf("expected effectiveEnabled=false localPreference=0, got %+v", stOff.Telemetry)
	}

	// Toggle telemetry ON -> restores effectiveEnabled=true.
	onRec := doReq("owner", http.MethodPut, "/admin/api/feedback/telemetry", `{"enabled":true}`)
	if onRec.Code != http.StatusOK {
		t.Fatalf("PUT telemetry true status=%d body=%s", onRec.Code, onRec.Body.String())
	}
	var stOn feedback.Status
	if err := json.Unmarshal(onRec.Body.Bytes(), &stOn); err != nil {
		t.Fatal(err)
	}
	if stOn.Telemetry == nil || !stOn.Telemetry.EffectiveEnabled || stOn.Telemetry.LocalPreference != "1" {
		t.Fatalf("expected effectiveEnabled=true localPreference=1, got %+v", stOn.Telemetry)
	}

	// 5. GET /admin/api/feedback/telemetry/preview: private, no-store + 100% zero leak + populated routeLatencyMs.
	prevRec := doReq("owner", http.MethodGet, "/admin/api/feedback/telemetry/preview", "")
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
	}
	if cc := prevRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("preview Cache-Control = %q, want private, no-store", cc)
	}
	prevBody := prevRec.Body.String()
	forbidden := []string{
		secretLibName,
		secretSeriesName,
		secretBookName,
		secretUnixPath,
		secretIP,
		secretToken,
		validDisplayCode,
		validCanonical,
		"MAFB-",
	}
	for _, needle := range forbidden {
		if strings.Contains(prevBody, needle) {
			t.Fatalf("telemetry preview leaked %q in:\n%s", needle, prevBody)
		}
	}
	var preview feedback.TelemetryPreview
	if err := json.Unmarshal(prevRec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Summary.LibraryScale.LibrariesCount != 1 || preview.Summary.LibraryScale.SeriesBucket != "1-100" || preview.Summary.LibraryScale.BooksBucket != "1-100" {
		t.Fatalf("unexpected libraryScale in preview: %+v", preview.Summary.LibraryScale)
	}
	if preview.Summary.RouteLatencyMs[diagnostics.TelemetryBucketShelf].Count == 0 ||
		preview.Summary.RouteLatencyMs[diagnostics.TelemetryBucketFTSSearch].Count == 0 {
		t.Fatalf("expected shelf and fts_search latency samples recorded, got %+v", preview.Summary.RouteLatencyMs)
	}
	if preview.Policy == nil || !preview.Policy.EffectiveEnabled {
		t.Fatalf("expected preview.Policy effectiveEnabled=true, got %+v", preview.Policy)
	}

	// 6. Trigger an actual POST /telemetry upload and assert 100% zero privacy leaks on the wire too.
	uploaded, err := fbSvc.MaybeUploadDailyTelemetry(ctx)
	if err != nil || !uploaded {
		t.Fatalf("MaybeUploadDailyTelemetry = (%v, %v), want (true, nil)", uploaded, err)
	}
	uploadMu.Lock()
	wireBlob := lastFields["summaryJson"] + "\n" + lastDiagText
	uploadMu.Unlock()
	for _, needle := range forbidden {
		if strings.Contains(wireBlob, needle) {
			t.Fatalf("POST /telemetry wire payload leaked %q in:\n%s", needle, wireBlob)
		}
	}

	// 7. StartTelemetryLoop + Server.Close() shuts down cleanly and idempotently.
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv.StartTelemetryLoop(loopCtx)
	srv.Close()
	srv.Close()
}

func TestClassifyTelemetryRouteExcludesPollingFromScanAndScrapeBuckets(t *testing.T) {
	t.Parallel()

	makeReq := func(method, pattern, rawURL string) *http.Request {
		req := httptest.NewRequest(method, rawURL, nil)
		rctx := chi.NewRouteContext()
		rctx.RoutePatterns = []string{pattern}
		return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}

	cases := []struct {
		method  string
		pattern string
		url     string
		want    string
	}{
		// High-frequency read-only polling / cancel endpoints MUST NOT pollute scan/scrape buckets.
		{http.MethodGet, "/admin/api/scans", "http://localhost/admin/api/scans", ""},
		{http.MethodGet, "/admin/api/bangumi/runs", "http://localhost/admin/api/bangumi/runs", ""},
		{http.MethodGet, "/admin/api/metadata/scrape-runs", "http://localhost/admin/api/metadata/scrape-runs", ""},
		{http.MethodPost, "/admin/api/metadata/scrape-runs/{runID}/cancel", "http://localhost/admin/api/metadata/scrape-runs/1/cancel", ""},
		{http.MethodGet, "/admin/api/jobs", "http://localhost/admin/api/jobs", ""},
		{http.MethodGet, "/api/agent/v1/jobs", "http://localhost/api/agent/v1/jobs", ""},
		{http.MethodGet, "/api/agent/v1/metadata/scrape-runs", "http://localhost/api/agent/v1/metadata/scrape-runs", ""},

		// Real scan/scrape triggers ARE classified accurately.
		{http.MethodPost, "/admin/api/scans", "http://localhost/admin/api/scans", diagnostics.TelemetryBucketScan},
		{http.MethodPost, "/admin/api/libraries/sweep", "http://localhost/admin/api/libraries/sweep", diagnostics.TelemetryBucketScan},
		{http.MethodPost, "/api/agent/v1/scans", "http://localhost/api/agent/v1/scans", diagnostics.TelemetryBucketScan},
		{http.MethodPost, "/api/agent/v1/ingest/notify", "http://localhost/api/agent/v1/ingest/notify", diagnostics.TelemetryBucketScan},
		{http.MethodPost, "/admin/api/bangumi/runs", "http://localhost/admin/api/bangumi/runs", diagnostics.TelemetryBucketScrape},
		{http.MethodPost, "/admin/api/metadata/scrape", "http://localhost/admin/api/metadata/scrape", diagnostics.TelemetryBucketScrape},
		{http.MethodPost, "/api/agent/v1/bangumi/scrape", "http://localhost/api/agent/v1/bangumi/scrape", diagnostics.TelemetryBucketScrape},
		{http.MethodPost, "/api/agent/v1/metadata/scrape", "http://localhost/api/agent/v1/metadata/scrape", diagnostics.TelemetryBucketScrape},

		// Shelf & FTS search remain classified properly.
		{http.MethodGet, "/admin/api/bookshelf/series", "http://localhost/admin/api/bookshelf/series", diagnostics.TelemetryBucketShelf},
		{http.MethodGet, "/api/v1/series", "http://localhost/api/v1/series?search=test", diagnostics.TelemetryBucketFTSSearch},
		{http.MethodGet, "/admin/api/series/{seriesID}/metadata/candidates", "http://localhost/admin/api/series/s1/metadata/candidates", diagnostics.TelemetryBucketFTSSearch},
	}

	for _, tc := range cases {
		got := classifyTelemetryRoute(makeReq(tc.method, tc.pattern, tc.url))
		if got != tc.want {
			t.Errorf("classifyTelemetryRoute(%s %s) = %q, want %q", tc.method, tc.pattern, got, tc.want)
		}
	}
}
