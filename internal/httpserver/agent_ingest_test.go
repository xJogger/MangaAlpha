package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/ingest"
)

type testIngestScraper struct {
	mu    sync.Mutex
	calls [][]string
}

func (s *testIngestScraper) ScrapeSeriesIDsOffline(_ context.Context, seriesIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]string, len(seriesIDs))
	copy(cp, seriesIDs)
	s.calls = append(s.calls, cp)
}

func (s *testIngestScraper) allIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, call := range s.calls {
		out = append(out, call...)
	}
	return out
}

func setupAgentIngestFixture(t *testing.T, opts ingest.Options) (*Server, *database.Store, *ingest.Coordinator, *testIngestScraper, http.Handler, string, string) {
	t.Helper()
	srv, store, _ := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "ingest-admin", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "ingest admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "ingest-reader",
		Password:     "FixturePassword123!",
		AllLibraries: true,
		AllowNSFW:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "ingest reader")
	if err != nil {
		t.Fatal(err)
	}

	scraper := &testIngestScraper{}
	coord := ingest.NewWithOptions(store, nil, nil, srv.scanner, nil, opts)
	coord.SetScraper(scraper)
	t.Cleanup(coord.Close)

	handler := srv.WithIngest(coord).Handler()
	return srv, store, coord, scraper, handler, adminKey, readerKey
}

func doIngestHTTP(t *testing.T, handler http.Handler, key, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAgentIngestNotifyAutoMatchAndAdminLogs(t *testing.T) {
	t.Parallel()
	_, store, _, scraper, handler, adminKey, _ := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 20 * time.Millisecond,
	})
	ctx := t.Context()

	// Fresh admin ingest-logs endpoint returns empty JSON array.
	rec := doIngestHTTP(t, handler, adminKey, http.MethodGet, "/admin/api/ingest-logs?limit=50", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/ingest-logs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var initialLogs []database.ExternalIngestLog
	if err := json.Unmarshal(rec.Body.Bytes(), &initialLogs); err != nil {
		t.Fatalf("unmarshal initial logs: %v (body=%s)", err, rec.Body.String())
	}
	if len(initialLogs) != 0 {
		t.Fatalf("expected 0 initial ingest logs, got %d", len(initialLogs))
	}

	baseRoot := filepath.Join(t.TempDir(), "library")
	nestedRoot := filepath.Join(baseRoot, "sublib")
	workDir := filepath.Join(nestedRoot, "Work Alpha")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Intentionally write non-ZIP bytes into .cbz files to prove zero implicit archive reads.
	if err := os.WriteFile(filepath.Join(workDir, "Vol 01.cbz"), []byte("not-a-zip-header-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "Vol 02.cbz"), []byte("not-a-zip-header-2"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{
			ID:           "lib-parent",
			Name:         "Parent Local",
			ProviderType: database.ProviderLocal,
			RootCID:      "local:" + baseRoot,
			RootPath:     baseRoot,
			Enabled:      true,
		},
		{
			ID:           "lib-nested",
			Name:         "Nested Local",
			ProviderType: database.ProviderLocal,
			RootCID:      "local:" + nestedRoot,
			RootPath:     nestedRoot,
			Enabled:      true,
		},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Notify without libraryId: must match longest root prefix ("lib-nested").
	payload := fmt.Sprintf(`{"source":"qbittorrent","paths":[%q],"delaySec":0}`, workDir)
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/ingest/notify", payload)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/agent/v1/ingest/notify status=%d body=%s", rec.Code, rec.Body.String())
	}
	var receipt ingest.NotifyReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if receipt.IngestID == "" {
		t.Fatalf("expected non-empty ingestId: %+v", receipt)
	}
	nestedPub, err := store.PublicLibraryID(ctx, "lib-nested")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.LibraryID != nestedPub {
		t.Fatalf("expected longest-prefix match lib-nested (%q), got %q", nestedPub, receipt.LibraryID)
	}

	var status database.ExternalIngestLog
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/api/agent/v1/ingest/"+receipt.IngestID, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/agent/v1/ingest/%s status=%d body=%s", receipt.IngestID, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if status.Status == ingest.StatusSuccess || status.Status == ingest.StatusFailed || status.Status == ingest.StatusCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for ingest completion; last status=%+v", status)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if status.Status != ingest.StatusSuccess {
		t.Fatalf("expected ingest success, got %+v", status)
	}
	if status.SeriesAdded != 1 || status.BooksAdded != 2 || status.BooksRemoved != 0 {
		t.Fatalf("unexpected ingest counters: %+v", status)
	}
	if !status.ScrapeTriggered {
		t.Fatalf("expected scrapeTriggered=true, got false")
	}
	if strings.Contains(status.PathsSummary, baseRoot) {
		t.Fatalf("pathsSummary must strip library root path, got %q", status.PathsSummary)
	}
	if !strings.Contains(status.PathsSummary, "Work Alpha") {
		t.Fatalf("expected relative path Work Alpha in pathsSummary, got %q", status.PathsSummary)
	}
	if gotIDs := scraper.allIDs(); len(gotIDs) != 1 {
		t.Fatalf("expected 1 scraped seriesID, got %v", gotIDs)
	}

	// Verify zero archive index entries were created (zero implicit archive reads).
	var zipIdxCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&zipIdxCount); err != nil {
		t.Fatal(err)
	}
	if zipIdxCount != 0 {
		t.Fatalf("expected 0 zip_indexes rows (zero implicit archive reads), got %d", zipIdxCount)
	}

	// Admin logs endpoint must now expose the sanitized log entry.
	rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/admin/api/ingest-logs?limit=50", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/ingest-logs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var logs []database.ExternalIngestLog
	if err := json.Unmarshal(rec.Body.Bytes(), &logs); err != nil {
		t.Fatalf("decode admin ingest logs: %v", err)
	}
	if len(logs) != 1 || logs[0].IngestID != receipt.IngestID {
		t.Fatalf("unexpected admin ingest logs: %+v", logs)
	}
}

func TestAgentIngestLibraryErrorsAndGuards(t *testing.T) {
	t.Parallel()
	_, store, _, _, handler, adminKey, _ := setupAgentIngestFixture(t, ingest.Options{
		MaxQueueSize:       1,
		DelayUnit:          time.Second,
		MinAggregateWindow: time.Second,
		MaxAggregateWindow: 5 * time.Second,
	})
	ctx := t.Context()

	physRoot := filepath.Join(t.TempDir(), "phys")
	hiddenRoot := filepath.Join(t.TempDir(), "hidden")
	if err := os.MkdirAll(physRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hiddenRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "lib-phys", Name: "Physical", ProviderType: database.ProviderLocal, RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true},
		{ID: "lib-hidden", Name: "Hidden", ProviderType: database.ProviderLocal, RootCID: "local:" + hiddenRoot, RootPath: hiddenRoot, Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Guard", true, []string{"lib-phys"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Body libraryId mismatch -> 400
	rec := doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest",
		`{"libraryId":"other-lib","paths":["SeriesA"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched libraryId: got %d want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 2. Hidden library -> 409 LIBRARY_HIDDEN
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-hidden/ingest",
		`{"paths":["SeriesA"]}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "LIBRARY_HIDDEN") {
		t.Fatalf("hidden library: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Union library -> 400 UNION_NOT_DIRECTLY_INGESTIBLE
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/"+unionLib.ID+"/ingest",
		`{"paths":["SeriesA"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "UNION_NOT_DIRECTLY_INGESTIBLE") {
		t.Fatalf("union library: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Unknown library -> 404
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/no-such-lib/ingest",
		`{"paths":["SeriesA"]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown library: got %d want 404 body=%s", rec.Code, rec.Body.String())
	}

	// 5. Unknown ingestId -> 404
	rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/api/agent/v1/ingest/ing_missing", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown ingestId: got %d want 404 body=%s", rec.Code, rec.Body.String())
	}

	// 6. Path traversal & control char -> 400 INVALID_PATH
	for _, bad := range []string{`{"paths":["../escape"]}`, `{"paths":["bad\u0000path"]}`} {
		rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest", bad)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_PATH") {
			t.Fatalf("bad path %s: got %d body=%s", bad, rec.Code, rec.Body.String())
		}
	}

	// 7. > 100 paths -> 400 TOO_MANY_PATHS
	many := make([]string, 101)
	for i := range many {
		many[i] = fmt.Sprintf("Series%03d", i)
	}
	manyJSON, _ := json.Marshal(map[string]any{"paths": many})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest", string(manyJSON))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "TOO_MANY_PATHS") {
		t.Fatalf("too many paths: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 8. Body > 256 KiB -> 413 REQUEST_TOO_LARGE
	oversized := `{"paths":["` + strings.Repeat("a", 260*1024) + `"]}`
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/ingest/notify", oversized)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "REQUEST_TOO_LARGE") {
		t.Fatalf("oversized body: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 9. Unknown field -> 400
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest",
		`{"paths":["SeriesA"],"unknownField":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 10. Queue full -> 429 QUEUE_FULL + Retry-After header
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest",
		`{"paths":["SeriesA"],"delaySec":60}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first queued ingest: got %d want 202 body=%s", rec.Code, rec.Body.String())
	}
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-phys/ingest",
		`{"paths":["SeriesB"],"delaySec":60}`)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "QUEUE_FULL") {
		t.Fatalf("queue full: got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Header().Get("Retry-After")) == "" {
		t.Fatalf("expected Retry-After header on 429 response")
	}
}

func TestAgentIngestRBACAndManifestAndGuide(t *testing.T) {
	t.Parallel()
	_, _, _, _, handler, adminKey, readerKey := setupAgentIngestFixture(t, ingest.Options{})

	// Non-admin user must receive 403 on all ingest & ingest-log endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/agent/v1/ingest/notify", `{"paths":["A"]}`},
		{http.MethodPost, "/api/agent/v1/libraries/lib1/ingest", `{"paths":["A"]}`},
		{http.MethodGet, "/api/agent/v1/ingest/ing_123", ""},
		{http.MethodGet, "/admin/api/ingest-logs?limit=50", ""},
	} {
		rec := doIngestHTTP(t, handler, readerKey, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s: got %d want 403 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Manifest must register the 3 ingest endpoints.
	rec := doIngestHTTP(t, handler, adminKey, http.MethodGet, "/api/agent/v1/manifest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/v1/manifest status=%d body=%s", rec.Code, rec.Body.String())
	}
	manifestBody := rec.Body.String()
	for _, ep := range []string{
		"/api/agent/v1/ingest/notify",
		"/api/agent/v1/libraries/{libraryID}/ingest",
		"/api/agent/v1/ingest/{ingestID}",
	} {
		if !strings.Contains(manifestBody, ep) {
			t.Fatalf("manifest missing endpoint %s", ep)
		}
	}

	// Guide (Markdown + JSON) must include the external ingest documentation without breaking feedback section.
	rec = doIngestHTTP(t, handler, "", http.MethodGet, "/api/agent/v1/guide", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/v1/guide status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "/api/agent/v1/ingest/notify") {
		t.Fatalf("markdown guide missing /api/agent/v1/ingest/notify")
	}
	rec = doIngestHTTP(t, handler, "", http.MethodGet, "/api/agent/v1/guide?format=json", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/v1/guide?format=json status=%d", rec.Code)
	}
	var guideJSON map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &guideJSON); err != nil {
		t.Fatalf("decode guide json: %v", err)
	}
	if md, _ := guideJSON["guideMarkdown"].(string); !strings.Contains(md, "/api/agent/v1/ingest/notify") {
		t.Fatalf("guide JSON guideMarkdown missing /api/agent/v1/ingest/notify")
	}
	if _, ok := guideJSON["feedback"]; !ok {
		t.Fatalf("guide JSON missing feedback section")
	}
}

func TestAgentIngestCancelOnHideAndDelete(t *testing.T) {
	t.Parallel()
	_, store, _, _, handler, adminKey, _ := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Second,
		MinAggregateWindow: time.Second,
		MaxAggregateWindow: 5 * time.Second,
	})
	ctx := t.Context()

	rootA := filepath.Join(t.TempDir(), "libA")
	rootB := filepath.Join(t.TempDir(), "libB")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib-hide", Name: "Hide Me", ProviderType: database.ProviderLocal, RootCID: "local:" + rootA, RootPath: rootA, Enabled: true},
		{ID: "lib-del", Name: "Delete Me", ProviderType: database.ProviderLocal, RootCID: "local:" + rootB, RootPath: rootB, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Queue delayed ingest for lib-hide, then hide it via Agent PATCH.
	rec := doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-hide/ingest",
		`{"paths":["Work1"],"delaySec":60}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enqueue lib-hide: got %d body=%s", rec.Code, rec.Body.String())
	}
	var hideReceipt ingest.NotifyReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &hideReceipt); err != nil {
		t.Fatal(err)
	}

	rec = doIngestHTTP(t, handler, adminKey, http.MethodPatch, "/api/agent/v1/libraries/lib-hide", `{"hidden":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide library: got %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/api/agent/v1/ingest/"+hideReceipt.IngestID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get canceled hide ingest: got %d body=%s", rec.Code, rec.Body.String())
	}
	var hideLog database.ExternalIngestLog
	if err := json.Unmarshal(rec.Body.Bytes(), &hideLog); err != nil {
		t.Fatal(err)
	}
	if hideLog.Status != ingest.StatusCanceled {
		t.Fatalf("expected status=canceled after hiding library, got %+v", hideLog)
	}

	// Queue delayed ingest for lib-del, then delete it via Agent DELETE.
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/api/agent/v1/libraries/lib-del/ingest",
		`{"paths":["Work2"],"delaySec":60}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enqueue lib-del: got %d body=%s", rec.Code, rec.Body.String())
	}
	var delReceipt ingest.NotifyReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &delReceipt); err != nil {
		t.Fatal(err)
	}

	rec = doIngestHTTP(t, handler, adminKey, http.MethodDelete, "/api/agent/v1/libraries/lib-del", "")
	if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("delete library: got %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/api/agent/v1/ingest/"+delReceipt.IngestID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get canceled del ingest: got %d body=%s", rec.Code, rec.Body.String())
	}
	var delLog database.ExternalIngestLog
	if err := json.Unmarshal(rec.Body.Bytes(), &delLog); err != nil {
		t.Fatal(err)
	}
	if delLog.Status != ingest.StatusCanceled {
		t.Fatalf("expected status=canceled after deleting library, got %+v", delLog)
	}
}
