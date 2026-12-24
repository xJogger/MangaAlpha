package thumbnail

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func TestBatchManagerLatestLimitAndSkip(t *testing.T) {
	store, libraryID := batchTestStore(t)
	insertBatchSeries(t, store, libraryID, "old", "Old", "2024-01-01T00:00:00Z")
	insertBatchSeries(t, store, libraryID, "middle", "Middle", "2025-01-01T00:00:00Z")
	insertBatchSeries(t, store, libraryID, "new", "New", "2026-01-01T00:00:00Z")

	var mu sync.Mutex
	var selected []string
	manager := newBatchManager(store, func(_ context.Context, seriesID string) (bool, error) {
		mu.Lock()
		selected = append(selected, seriesID)
		mu.Unlock()
		return seriesID == "new", nil
	}, batchTestLogger())
	defer manager.Close()

	started, err := manager.Start(context.Background(), libraryID, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.Status != "success" || run.TotalSeries != 2 || run.ProcessedSeries != 2 {
		t.Fatalf("unexpected run: %#v", run)
	}
	if run.GeneratedCount != 1 || run.SkippedCount != 1 || run.FailedCount != 0 {
		t.Fatalf("unexpected counts: %#v", run)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(selected) != 2 || selected[0] != "new" || selected[1] != "middle" {
		t.Fatalf("latest series selection/order = %#v", selected)
	}
}

func TestBatchManagerContinuesAfterFailure(t *testing.T) {
	store, libraryID := batchTestStore(t)
	insertBatchSeries(t, store, libraryID, "one", "One", "2024-01-01T00:00:00Z")
	insertBatchSeries(t, store, libraryID, "two", "Two", "2025-01-01T00:00:00Z")
	insertBatchSeries(t, store, libraryID, "three", "Three", "2026-01-01T00:00:00Z")

	manager := newBatchManager(store, func(_ context.Context, seriesID string) (bool, error) {
		if seriesID == "two" {
			return false, errors.New("cannot read https://secret.example/page")
		}
		return true, nil
	}, batchTestLogger())
	defer manager.Close()

	started, err := manager.Start(context.Background(), libraryID, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.Status != "partial" || run.ProcessedSeries != 3 ||
		run.GeneratedCount != 2 || run.FailedCount != 1 {
		t.Fatalf("unexpected partial run: %#v", run)
	}
	if len(run.Errors) != 1 || run.Errors[0] != "Two: cannot read [redacted-url]" {
		t.Fatalf("unexpected safe errors: %#v", run.Errors)
	}
}

func TestBatchManagerCancel(t *testing.T) {
	store, libraryID := batchTestStore(t)
	insertBatchSeries(t, store, libraryID, "one", "One", "2026-01-01T00:00:00Z")

	entered := make(chan struct{})
	manager := newBatchManager(store, func(ctx context.Context, _ string) (bool, error) {
		close(entered)
		<-ctx.Done()
		return false, ctx.Err()
	}, batchTestLogger())
	defer manager.Close()

	started, err := manager.Start(context.Background(), libraryID, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("thumbnail job did not begin")
	}
	if err := manager.Cancel(context.Background(), started.ID); err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.Status != "canceled" || run.ProcessedSeries != 0 || run.FailedCount != 0 {
		t.Fatalf("unexpected canceled run: %#v", run)
	}
}

func batchTestStore(t *testing.T) (*database.Store, string) {
	t.Helper()
	store, err := database.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	libraryID := "library"
	if err := store.UpsertLibrary(context.Background(), database.Library{
		ID: libraryID, Name: "Library", RootCID: "root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	return store, libraryID
}

func insertBatchSeries(
	t *testing.T,
	store *database.Store,
	libraryID string,
	seriesID string,
	name string,
	modified string,
) {
	t.Helper()
	// Share a fixed batch timestamp across fixture rows so same-batch ordering resolves by file_modified_at.
	const batchNow = "2025-05-01T00:00:00.000Z"
	if _, err := store.DB().Exec(`
INSERT INTO series(
 id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,'scan')`,
		seriesID, libraryID, "cid-"+seriesID, name, name, batchNow, batchNow); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'scan')`,
		"book-"+seriesID, seriesID, libraryID, "file-"+seriesID, "cid-"+seriesID,
		"001.cbz", 100, "pick-"+seriesID, "", modified, modified, 1, batchNow, batchNow); err != nil {
		t.Fatal(err)
	}
}

func waitBatchRun(t *testing.T, manager *BatchManager, runID string) BatchRun {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		run, err := manager.Run(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		switch run.Status {
		case "success", "partial", "failed", "canceled":
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("thumbnail job did not finish")
	return BatchRun{}
}

func batchTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestMissingUnboundBatchLimitsEligibleSeries(t *testing.T) {
	store, lib := batchTestStore(t)
	insertBatchSeries(t, store, lib, "bound", "Manually bound", "2025-04-01T00:00:00Z")
	insertBatchSeries(t, store, lib, "external", "External cover", "2025-04-02T00:00:00Z")
	insertBatchSeries(t, store, lib, "valid", "Has cover", "2025-03-01T00:00:00Z")
	insertBatchSeries(t, store, lib, "newer", "Missing cover", "2025-02-01T00:00:00Z")
	insertBatchSeries(t, store, lib, "older", "Missing cover", "2025-01-01T00:00:00Z")
	if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,updated_at) VALUES ('bound',10,'manual','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,ext_cover_url,updated_at)
VALUES ('external','catalog','101','https://covers.example.test/101.png',''),
       ('newer','catalog','102','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('valid','book-valid','1','fixture','image/jpeg',1,1,1,'','')`); err != nil {
		t.Fatal(err)
	}
	called := make(chan string, 8)
	manager := newBatchManager(store, func(_ context.Context, id string) (bool, error) {
		called <- id
		return true, nil
	}, batchTestLogger())
	defer manager.Close()
	manager.hasValid = func(_ context.Context, id string) (bool, error) { return id == "valid", nil }
	run, err := manager.StartMissingUnbound(context.Background(), lib, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := waitBatchRun(t, manager, run.ID)
	if finished.TotalSeries != 1 || finished.GeneratedCount != 1 || len(called) != 1 || <-called != "newer" {
		t.Fatalf("wrong eligible selection: %+v", finished)
	}
	// A cover can be bound after selection and before the worker reaches the series.
	if _, err := store.DB().Exec(`UPDATE series_metadata SET ext_cover_url='https://covers.example.test/102.png' WHERE series_id='newer'`); err != nil {
		t.Fatal(err)
	}
	if generated, err := manager.runSeries(t.Context(), "newer", true); err != nil || generated || len(called) != 0 {
		t.Fatalf("bound external cover generated = %v, err = %v, calls = %d", generated, err, len(called))
	}
}

func TestBatchProgressDatabaseErrorFailsRunAndReportsLibrarySource(t *testing.T) {
	ctx := t.Context()
	store, libraryID := batchTestStore(t)
	account, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "Fixture DAV", BaseURL: "https://example.invalid"},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: libraryID, Name: "Fixture library", ProviderType: database.ProviderWebDAV,
		RootCID: "root", RootPath: "/comics", WebDAVAccountID: account.ID, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertBatchSeries(t, store, libraryID, "book-series", "Series", "2024-01-01T00:00:00Z")
	if _, err := store.DB().ExecContext(ctx, `
CREATE TRIGGER fixture_fail_progress BEFORE UPDATE OF processed_series ON thumbnail_runs
WHEN NEW.completed_at IS NULL
BEGIN SELECT RAISE(ABORT,'fixture progress write failed'); END`); err != nil {
		t.Fatal(err)
	}
	manager := newBatchManager(store, func(context.Context, string) (bool, error) { return true, nil }, batchTestLogger())
	defer manager.Close()

	started, err := manager.Start(ctx, libraryID, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.Status != "failed" || len(run.Errors) != 1 || !strings.Contains(run.Errors[0], "fixture progress write failed") {
		t.Fatalf("progress DB error produced %+v", run)
	}
	all, err := manager.Runs(ctx, 10)
	if err != nil || len(all) != 1 {
		t.Fatalf("thumbnail jobs = %+v, %v", all, err)
	}
	for _, result := range []BatchRun{started, run, all[0]} {
		if result.ProviderType != database.ProviderWebDAV || result.WebDAVAccountName != account.Name {
			t.Fatalf("thumbnail job source = %+v", result)
		}
	}
}

func TestMissingUnboundFilteredMixedUnionLocalVsRemoteIsolation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(t.TempDir() + "/mixed-union.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "RemoteDAV", BaseURL: "https://dav.example.invalid"},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "m-local", Name: "Local Layer", ProviderType: database.ProviderLocal,
		RootCID: "local:/m-local", RootPath: "/m-local", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "m-remote", Name: "Remote Layer", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:m-remote", RootPath: "/m-remote", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "sa-local", Name: "Standalone Local", ProviderType: database.ProviderLocal,
		RootCID: "local:/sa-local", RootPath: "/sa-local", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "sa-remote", Name: "Standalone Remote", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:sa-remote", RootPath: "/sa-remote", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	const batchNow = "2026-05-01T00:00:00.000Z"
	insertSeriesWithBook := func(libID, seriesID, name, bookID, bookName string, num float64, mod string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`,
			seriesID, libID, "cid-"+seriesID, name, libID+"/"+name, batchNow, batchNow); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'scan')`,
			bookID, seriesID, libID, "file-"+bookID, "cid-"+seriesID, bookName, 128, "pick-"+bookID, "", mod, mod, num, batchNow, batchNow); err != nil {
			t.Fatal(err)
		}
	}

	// 1. LocalOnly: exists only in m-local (older than remote series to verify local is NOT cut off by RemoteLimit)
	insertSeriesWithBook("m-local", "s-loc-only", "LocalOnly", "b-loc-only-1", "Vol 01.cbz", 1, "2024-01-01T00:00:00Z")
	// 2. MixedFirstLocal: Vol 01 in m-local, Vol 02 in m-remote -> first book is local!
	insertSeriesWithBook("m-local", "s-mix-fl-loc", "MixedFirstLocal", "b-mix-fl-1", "Vol 01.cbz", 1, "2024-02-01T00:00:00Z")
	insertSeriesWithBook("m-remote", "s-mix-fl-rem", "MixedFirstLocal", "b-mix-fl-2", "Vol 02.cbz", 2, "2024-02-02T00:00:00Z")
	// 3. MixedFirstRemote: Vol 01 in m-remote, Vol 02 in m-local -> first book is remote!
	insertSeriesWithBook("m-remote", "s-mix-fr-rem", "MixedFirstRemote", "b-mix-fr-1", "Vol 01.cbz", 1, "2026-03-01T00:00:00Z")
	insertSeriesWithBook("m-local", "s-mix-fr-loc", "MixedFirstRemote", "b-mix-fr-2", "Vol 02.cbz", 2, "2026-03-02T00:00:00Z")
	// 4. RemoteNew & RemoteOld: exist only in m-remote
	insertSeriesWithBook("m-remote", "s-rem-new", "RemoteNew", "b-rem-new-1", "Vol 01.cbz", 1, "2026-04-01T00:00:00Z")
	insertSeriesWithBook("m-remote", "s-rem-old", "RemoteOld", "b-rem-old-1", "Vol 01.cbz", 1, "2025-01-01T00:00:00Z")

	// Standalone libraries
	insertSeriesWithBook("sa-local", "s-sa-loc", "StandaloneLocalWork", "b-sa-loc-1", "Vol 01.cbz", 1, "2026-01-01T00:00:00Z")
	insertSeriesWithBook("sa-remote", "s-sa-rem", "StandaloneRemoteWork", "b-sa-rem-1", "Vol 01.cbz", 1, "2026-01-01T00:00:00Z")

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Union", true, []string{"m-local", "m-remote"})
	if err != nil {
		t.Fatal(err)
	}

	// Map union series ID -> series Name for readable assertions.
	nameByUnionID := map[string]string{}
	rows, err := store.DB().QueryContext(ctx, `SELECT id, name FROM series WHERE library_id=?`, unionLib.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		nameByUnionID[id] = name
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()

	var mu sync.Mutex
	var touched []string
	manager := newBatchManager(store, func(_ context.Context, seriesID string) (bool, error) {
		mu.Lock()
		if name, ok := nameByUnionID[seriesID]; ok {
			touched = append(touched, name)
		} else {
			touched = append(touched, seriesID)
		}
		mu.Unlock()
		return true, nil
	}, batchTestLogger())
	defer manager.Close()

	runFiltered := func(libID string, opts MissingUnboundOptions) []string {
		t.Helper()
		mu.Lock()
		touched = nil
		mu.Unlock()
		started, err := manager.StartMissingUnboundFiltered(ctx, libID, opts)
		if err != nil {
			t.Fatalf("StartMissingUnboundFiltered(%s, %+v): %v", libID, opts, err)
		}
		res := waitBatchRun(t, manager, started.ID)
		if res.Status != "success" {
			t.Fatalf("unexpected filtered batch status: %+v", res)
		}
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(touched))
		copy(out, touched)
		return out
	}

	// Case 1: IncludeLocal=true, IncludeRemote=false -> ONLY local-first series, ZERO remote series touched!
	gotLocalOnly := runFiltered(unionLib.ID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: false})
	if len(gotLocalOnly) != 2 || gotLocalOnly[0] != "MixedFirstLocal" || gotLocalOnly[1] != "LocalOnly" {
		t.Fatalf("local-only filter touched = %v, want [MixedFirstLocal LocalOnly]", gotLocalOnly)
	}

	// Case 2: IncludeLocal=false, IncludeRemote=true, RemoteLimit=1 -> ONLY newest remote series!
	gotRemoteCap1 := runFiltered(unionLib.ID, MissingUnboundOptions{IncludeLocal: false, IncludeRemote: true, RemoteLimit: 1})
	if len(gotRemoteCap1) != 1 || gotRemoteCap1[0] != "RemoteNew" {
		t.Fatalf("remote-limit=1 touched = %v, want [RemoteNew]", gotRemoteCap1)
	}

	// Case 3: IncludeLocal=true, IncludeRemote=true, RemoteLimit=1 -> 1 newest remote + ALL local series!
	gotMixedCap1 := runFiltered(unionLib.ID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: true, RemoteLimit: 1})
	if len(gotMixedCap1) != 3 || gotMixedCap1[0] != "RemoteNew" || gotMixedCap1[1] != "MixedFirstLocal" || gotMixedCap1[2] != "LocalOnly" {
		t.Fatalf("mixed remote-limit=1 touched = %v, want [RemoteNew MixedFirstLocal LocalOnly]", gotMixedCap1)
	}

	// Case 4: IncludeLocal=false, IncludeRemote=true, RemoteAll=true -> all 3 remote-first series, 0 local!
	gotRemoteAll := runFiltered(unionLib.ID, MissingUnboundOptions{IncludeLocal: false, IncludeRemote: true, RemoteAll: true})
	if len(gotRemoteAll) != 3 || gotRemoteAll[0] != "RemoteNew" || gotRemoteAll[1] != "MixedFirstRemote" || gotRemoteAll[2] != "RemoteOld" {
		t.Fatalf("remote-all touched = %v, want [RemoteNew MixedFirstRemote RemoteOld]", gotRemoteAll)
	}

	// Case 5: Standalone local library with only IncludeRemote=true -> 0 series touched!
	if got := runFiltered("sa-local", MissingUnboundOptions{IncludeLocal: false, IncludeRemote: true, RemoteLimit: 5}); len(got) != 0 {
		t.Fatalf("standalone local with IncludeRemote only touched = %v, want empty", got)
	}
	// Case 6: Standalone remote library with only IncludeLocal=true -> 0 series touched!
	if got := runFiltered("sa-remote", MissingUnboundOptions{IncludeLocal: true, IncludeRemote: false}); len(got) != 0 {
		t.Fatalf("standalone remote with IncludeLocal only touched = %v, want empty", got)
	}
}

func TestMissingUnboundFilteredMixedUnionZeroRemoteFallbackAndDisabledSources(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	localRoot := filepath.Join(tmp, "LocalRoot")
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	makeCBZ := func(img []byte) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		fw, err := zw.Create("01.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(img); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	validCBZ := makeCBZ(testPNG(t, 48, 64))
	// HealthyLocal exists on disk; CorruptLocalOverlap is an invalid ZIP on disk; MissingLocalOverlap is absent on disk.
	healthyPath := filepath.Join(localRoot, "HealthyLocal", "Vol 01.cbz")
	if err := os.MkdirAll(filepath.Dir(healthyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(healthyPath, validCBZ, 0o600); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(localRoot, "CorruptLocalOverlap", "Vol 01.cbz")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-zip-archive"), 0o600); err != nil {
		t.Fatal(err)
	}

	var webdavRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webdavRequests.Add(1)
		http.ServeContent(w, r, "Vol 01.cbz", time.Now(), bytes.NewReader(validCBZ))
	}))
	defer srv.Close()

	store, err := database.Open(filepath.Join(tmp, "batch-integration.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "TestDAV", BaseURL: srv.URL + "/dav", RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "m-local", Name: "Local Layer", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true},
		{ID: "m-dav", Name: "WebDAV Layer", ProviderType: database.ProviderWebDAV, WebDAVAccountID: acct.ID, RootCID: "webdav:m-dav", RootPath: "/", Enabled: true},
		{ID: "m-disabled", Name: "Disabled Layer", ProviderType: database.ProviderWebDAV, WebDAVAccountID: acct.ID, RootCID: "webdav:m-dis", RootPath: "/disabled", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	insertBook := func(libID, seriesID, seriesName, bookID, fileID string, size int, mod string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`,
			seriesID, libID, "cid-"+seriesID, seriesName, libID+"/"+seriesName, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'','',?,?,1,?,?,'scan')`,
			bookID, seriesID, libID, fileID, "cid-"+seriesID, "Vol 01.cbz", size, mod, mod, now, now); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Overlapping series where #1 Local is missing on disk and #2 WebDAV has a healthy CBZ.
	insertBook("m-local", "s-miss-l", "MissingLocalOverlap", "b-miss-l", "MissingLocalOverlap/Vol 01.cbz", len(validCBZ), "2026-03-01T00:00:00Z")
	insertBook("m-dav", "s-miss-r", "MissingLocalOverlap", "b-miss-r", "MissingLocalOverlap/Vol 01.cbz", len(validCBZ), "2026-03-01T00:00:00Z")
	// 2. Overlapping series where #1 Local is corrupt on disk and #2 WebDAV has a healthy CBZ.
	insertBook("m-local", "s-corrupt-l", "CorruptLocalOverlap", "b-corrupt-l", "CorruptLocalOverlap/Vol 01.cbz", 23, "2026-03-02T00:00:00Z")
	insertBook("m-dav", "s-corrupt-r", "CorruptLocalOverlap", "b-corrupt-r", "CorruptLocalOverlap/Vol 01.cbz", len(validCBZ), "2026-03-02T00:00:00Z")
	// 3. Healthy local-only series.
	insertBook("m-local", "s-ok-l", "HealthyLocal", "b-ok-l", "HealthyLocal/Vol 01.cbz", len(validCBZ), "2026-02-01T00:00:00Z")
	// 4. Series backed ONLY by m-disabled (newest timestamp; we disable m-disabled right after union creation).
	insertBook("m-disabled", "s-dis", "NoEnabledSource", "b-dis", "NoEnabledSource/Vol 01.cbz", len(validCBZ), "2026-05-01T00:00:00Z")
	// 5. Remote-only series (older than NoEnabledSource).
	insertBook("m-dav", "s-rem", "RemoteOnly", "b-rem", "RemoteOnly/Vol 01.cbz", len(validCBZ), "2026-04-01T00:00:00Z")

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Union Real", true, []string{"m-local", "m-dav", "m-disabled"})
	if err != nil {
		t.Fatal(err)
	}
	// Hide m-disabled without refreshing union yet so union_book_sources still points to disabled m-disabled (NULL enabled provider).
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='m-disabled'`); err != nil {
		t.Fatal(err)
	}

	logger := batchTestLogger()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := New(store, filepath.Join(tmp, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(manager.Close)

	// (a) IncludeLocal=true, IncludeRemote=false:
	//     HealthyLocal succeeds; MissingLocalOverlap & CorruptLocalOverlap MUST fail on local without falling back to #2 WebDAV!
	started, err := manager.StartMissingUnboundFiltered(ctx, unionLib.ID, MissingUnboundOptions{
		IncludeLocal:  true,
		IncludeRemote: false,
	})
	if err != nil {
		t.Fatalf("StartMissingUnboundFiltered(local-only): %v", err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.GeneratedCount != 1 || run.FailedCount != 2 {
		t.Fatalf("local-only mixed union run = %+v, want generated=1 failed=2", run)
	}
	if hits := webdavRequests.Load(); hits != 0 {
		t.Fatalf("local-only mixed union backfill triggered %d WebDAV requests, want 0", hits)
	}

	// (b) TOCTOU guard: if #1 Local replica disappears before runSeries executes under WithLocalReplicaOnly,
	//     ensure silently skips (false, nil) with 0 WebDAV requests and no error!
	var remoteOnlyUnionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND name='RemoteOnly'`, unionLib.ID).Scan(&remoteOnlyUnionSeriesID); err != nil {
		t.Fatal(err)
	}
	generated, err := manager.runSeries(archive.WithLocalReplicaOnly(ctx), remoteOnlyUnionSeriesID, true)
	if err != nil || generated {
		t.Fatalf("TOCTOU local-only runSeries on remote-only series = (%v, %v), want (false, nil)", generated, err)
	}
	if hits := webdavRequests.Load(); hits != 0 {
		t.Fatalf("TOCTOU local-only runSeries leaked %d WebDAV requests, want 0", hits)
	}

	// (c) Disabled-source ('none') series MUST NOT consume RemoteLimit=1:
	//     NoEnabledSource is newer than RemoteOnly, yet RemoteLimit=1 MUST still select and generate RemoteOnly!
	startedRemote, err := manager.StartMissingUnboundFiltered(ctx, unionLib.ID, MissingUnboundOptions{
		IncludeLocal:  false,
		IncludeRemote: true,
		RemoteLimit:   1,
	})
	if err != nil {
		t.Fatalf("StartMissingUnboundFiltered(remote-limit=1): %v", err)
	}
	runRemote := waitBatchRun(t, manager, startedRemote.ID)
	if runRemote.Status != "success" || runRemote.TotalSeries != 1 || runRemote.GeneratedCount != 1 {
		t.Fatalf("remote-limit=1 with disabled source run = %+v, want status=success total=1 generated=1", runRemote)
	}
	if ok, err := thumbSvc.HasValid(ctx, remoteOnlyUnionSeriesID); err != nil || !ok {
		t.Fatalf("expected RemoteOnly to get generated thumbnail (disabled source must not consume RemoteLimit): ok=%v err=%v", ok, err)
	}
	if webdavRequests.Load() == 0 {
		t.Fatal("expected RemoteOnly run to hit WebDAV server")
	}
}

func TestBatchManagerDualWritesFirstVolumeBookThumbnailOnly(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "batch-q2a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	libRoot := filepath.Join(tmp, "lib")
	seriesDir := filepath.Join(libRoot, "DualWriteSeries")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	makeCBZ := func(name string, idx int) (int, string) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("001.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(testPNG(t, 48, 64)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(seriesDir, name)
		if err := os.WriteFile(target, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := fixturetime.ApplyRealisticFileMtime(t, target, idx)
		return buf.Len(), mod.Format(time.RFC3339Nano)
	}
	sz1, mod1 := makeCBZ("Vol01.cbz", 0)
	sz2, mod2 := makeCBZ("Vol02.cbz", 1)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-q2a", Name: "Local Q2A", ProviderType: database.ProviderLocal, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-q2a','lib-q2a','ser-q2a','DualWriteSeries','DualWriteSeries',2,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('vol-1','ser-q2a','lib-q2a','DualWriteSeries/Vol01.cbz','ser-q2a','','Vol01.cbz',?,?,1,?,?,'scan'),
      ('vol-2','ser-q2a','lib-q2a','DualWriteSeries/Vol02.cbz','ser-q2a','','Vol02.cbz',?,?,2,?,?,'scan')`,
		sz1, mod1, now, now, sz2, mod2, now, now); err != nil {
		t.Fatal(err)
	}

	logger := batchTestLogger()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := New(store, filepath.Join(tmp, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(manager.Close)

	started, err := manager.Start(ctx, "lib-q2a", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, manager, started.ID)
	if run.Status != "success" || run.GeneratedCount != 1 {
		t.Fatalf("Q2A batch run = %+v, want status=success generated=1", run)
	}
	if ok, err := thumbSvc.HasValid(ctx, "ser-q2a"); err != nil || !ok {
		t.Fatalf("expected series thumbnail valid, got (%v, %v)", ok, err)
	}
	vol1, err := store.BookByID(ctx, "vol-1")
	if err != nil {
		t.Fatal(err)
	}
	vol2, err := store.BookByID(ctx, "vol-2")
	if err != nil {
		t.Fatal(err)
	}
	if has1, err := thumbSvc.HasBookThumbnail(ctx, vol1); err != nil || !has1 {
		t.Fatalf("expected vol-1 book_thumbnail dual-written by Q2A batch, got (%v, %v)", has1, err)
	}
	if has2, err := thumbSvc.HasBookThumbnail(ctx, vol2); err != nil || has2 {
		t.Fatalf("expected vol-2 to remain without book_thumbnail, got (%v, %v)", has2, err)
	}
	var indexed int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&indexed); err != nil || indexed != 1 {
		t.Fatalf("expected exactly 1 archive unpacked (vol-1), got %d (err=%v)", indexed, err)
	}
}
