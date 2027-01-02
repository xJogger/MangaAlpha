package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func seriesByCID(ctx context.Context, store *database.Store, libraryID, cid string) (database.Series, error) {
	var sid string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid=?`, libraryID, cid).Scan(&sid); err != nil {
		return database.Series{}, err
	}
	return store.SeriesByID(ctx, sid)
}

func mustSeriesIDByCID(t *testing.T, store *database.Store, libraryID, cid string) string {
	t.Helper()
	var sid string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT id FROM series WHERE library_id=? AND cid=?`, libraryID, cid).Scan(&sid); err != nil {
		t.Fatalf("lookup series (%s, %s): %v", libraryID, cid, err)
	}
	return sid
}

func mustBookIDByFileID(t *testing.T, store *database.Store, libraryID, fileID string) string {
	t.Helper()
	var bid string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT id FROM books WHERE library_id=? AND file_id=?`, libraryID, fileID).Scan(&bid); err != nil {
		t.Fatalf("lookup book (%s, %s): %v", libraryID, fileID, err)
	}
	return bid
}

func openIngestTestStore(t *testing.T) *database.Store {
	t.Helper()
	store, err := database.Open(filepath.Join(t.TempDir(), "ingest.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

type fakeScraper struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *fakeScraper) ScrapeSeriesIDsOffline(_ context.Context, seriesIDs []string) {
	f.mu.Lock()
	f.calls = append(f.calls, slices.Clone(seriesIDs))
	f.mu.Unlock()
}

func (f *fakeScraper) allScraped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, batch := range f.calls {
		out = append(out, batch...)
	}
	return out
}

type fakeScanner struct {
	mu        sync.Mutex
	active    map[string]string
	listeners []func(libraryID, runID, trigger, status string)
}

func newFakeScanner() *fakeScanner {
	return &fakeScanner{active: make(map[string]string)}
}

func (f *fakeScanner) ActiveOrQueuedRunID(libraryID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[libraryID]
}

func (f *fakeScanner) AddCompletionListener(fn func(libraryID, runID, trigger, status string)) {
	f.mu.Lock()
	f.listeners = append(f.listeners, fn)
	f.mu.Unlock()
}

func (f *fakeScanner) setActive(libraryID, runID string) {
	f.mu.Lock()
	if runID == "" {
		delete(f.active, libraryID)
	} else {
		f.active[libraryID] = runID
	}
	f.mu.Unlock()
}

func (f *fakeScanner) complete(libraryID, runID, status string) {
	f.mu.Lock()
	delete(f.active, libraryID)
	cbs := slices.Clone(f.listeners)
	f.mu.Unlock()
	for _, fn := range cbs {
		fn(libraryID, runID, "manual", status)
	}
}

type fake115Client struct {
	mu      sync.Mutex
	byCID   map[string]oneonefive.FolderDetail
	byPath  map[string]oneonefive.FolderDetail
	listing map[string][]oneonefive.File
	onCall  func(op, key string)
}

func newFake115Client() *fake115Client {
	return &fake115Client{
		byCID:   make(map[string]oneonefive.FolderDetail),
		byPath:  make(map[string]oneonefive.FolderDetail),
		listing: make(map[string][]oneonefive.File),
	}
}

func (f *fake115Client) FolderInfoWithPaths(_ context.Context, cid string) (oneonefive.FolderDetail, error) {
	f.mu.Lock()
	cb := f.onCall
	d, ok := f.byCID[cid]
	f.mu.Unlock()
	if cb != nil {
		cb("cid", cid)
	}
	if !ok {
		return oneonefive.FolderDetail{}, oneonefive.ErrNotFound
	}
	return d, nil
}

func (f *fake115Client) FolderInfoByPath(_ context.Context, absPath string) (oneonefive.FolderDetail, error) {
	f.mu.Lock()
	cb := f.onCall
	d, ok := f.byPath[absPath]
	f.mu.Unlock()
	if cb != nil {
		cb("path", absPath)
	}
	if !ok {
		return oneonefive.FolderDetail{}, oneonefive.ErrNotFound
	}
	return d, nil
}

func (f *fake115Client) ListDirectory(_ context.Context, cid string) ([]oneonefive.File, error) {
	f.mu.Lock()
	cb := f.onCall
	files, ok := f.listing[cid]
	f.mu.Unlock()
	if cb != nil {
		cb("list", cid)
	}
	if !ok {
		return nil, oneonefive.ErrNotFound
	}
	return slices.Clone(files), nil
}

type fakeWebDAVClient struct {
	mu      sync.Mutex
	entries map[string][]webdav.Entry
}

func (f *fakeWebDAVClient) ListDirectory(_ context.Context, _ database.WebDAVAccountSecret, targetRemoteDir, _ string) ([]webdav.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, ok := f.entries[targetRemoteDir]
	if !ok {
		return nil, webdav.ErrNotFound
	}
	return slices.Clone(items), nil
}

func waitIngestTerminal(t *testing.T, coord *Coordinator, ingestID string) database.ExternalIngestLog {
	t.Helper()
	// Under -race, pure-Go SQLite checkptr slows 50-dir scoped commit + synchronous FTS5 drain by ~30-50x.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		st, err := coord.GetStatus(t.Context(), ingestID)
		if err != nil {
			t.Fatalf("GetStatus(%s): %v", ingestID, err)
		}
		if st.CompletedAt != "" {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := coord.GetStatus(t.Context(), ingestID)
	t.Fatalf("timed out waiting for ingest %s, last state: %+v", ingestID, st)
	return database.ExternalIngestLog{}
}

func intPtr(v int) *int { return &v }

func TestCoordinatorLocalEmptyMountpointProtection(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	dirA := filepath.Join(rootDir, "SeriesA")
	dirB := filepath.Join(rootDir, "SeriesB")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-local", Name: "Local", ProviderType: database.ProviderLocal,
		RootCID: "local:test", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{})
	defer coord.Close()

	// Seed both SeriesA and SeriesB via recursive refresh.
	rInit, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rInit.IngestID); st.Status != StatusSuccess || st.SeriesAdded != 2 {
		t.Fatalf("initial ingest = %+v", st)
	}

	// Remove ONLY SeriesA (SeriesB still present so root is non-empty) -> allowed to delete SeriesA!
	if err := os.RemoveAll(dirA); err != nil {
		t.Fatal(err)
	}
	rDelA, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local", Paths: []string{"SeriesA"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rDelA.IngestID); st.Status != StatusSuccess || st.BooksRemoved != 1 {
		t.Fatalf("delete SeriesA = %+v", st)
	}

	// Now empty the ENTIRE root directory (simulating disconnected mountpoint) and notify SeriesB!
	if err := os.RemoveAll(dirB); err != nil {
		t.Fatal(err)
	}
	rMountLost, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local", Paths: []string{"SeriesB"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stMount := waitIngestTerminal(t, coord, rMountLost.IngestID)
	if stMount.Status != StatusFailed || !strings.Contains(stMount.Error, "empty") {
		t.Fatalf("expected empty mountpoint rejection, got %+v", stMount)
	}
	// SeriesB MUST still exist in DB!
	if sB, err := seriesByCID(ctx, store, "lib-local", "SeriesB"); err != nil || sB.BooksCount != 1 {
		t.Fatalf("empty mountpoint wiped SeriesB: %+v err=%v", sB, err)
	}
}

func TestCoordinatorWebDAVRefreshAndEmptyRootProtection(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "DAV", BaseURL: "https://dav.example.test", RatePerSecond: 10},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-dav", Name: "DAVLib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:test", RootPath: "/manga", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	dav := &fakeWebDAVClient{entries: map[string][]webdav.Entry{
		"/manga": {{RelPath: "Work1", Name: "Work1", IsDir: true}},
		"/manga/Work1": {
			{RelPath: "Work1/01.cbz", Name: "01.cbz", Size: 100, ModifiedAt: time.Now().UTC()},
		},
	}}
	coord := NewWithOptions(store, nil, dav, nil, nil, Options{})
	defer coord.Close()

	r1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav", Paths: []string{"Work1"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, r1.IngestID); st.Status != StatusSuccess || st.BooksAdded != 1 {
		t.Fatalf("WebDAV initial ingest = %+v", st)
	}

	// Simulate WebDAV mount returning 404 for Work1 AND 0 entries for /manga -> MUST refuse wipe!
	dav.mu.Lock()
	delete(dav.entries, "/manga/Work1")
	dav.entries["/manga"] = []webdav.Entry{}
	dav.mu.Unlock()

	r2, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav", Paths: []string{"Work1"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, r2.IngestID); st.Status != StatusFailed {
		t.Fatalf("expected WebDAV empty root failure, got %+v", st)
	}
	if s, err := seriesByCID(ctx, store, "lib-dav", "Work1"); err != nil || s.BooksCount != 1 {
		t.Fatalf("WebDAV empty root wiped Work1: %+v err=%v", s, err)
	}
}

func TestCoordinator115CD2RetryIncompleteSkipAndDirectRootRefresh(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-115", Name: "Cloud115", ProviderType: database.Provider115,
		RootCID: "100", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	cli := newFake115Client()
	// Root CID 100 (remember 115 Paths are parent-only before FolderDetailFromResp; FolderDetail has full chain).
	rootDetail := oneonefive.FolderDetail{
		ID: "100", Name: "MangaRoot", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}},
	}
	seriesDetail := oneonefive.FolderDetail{
		ID: "200", Name: "Series115", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}, {ID: "200", Name: "Series115"}},
	}
	cli.byCID["100"] = rootDetail
	cli.byPath["/MangaRoot"] = rootDetail
	cli.listing["100"] = []oneonefive.File{{ID: "200", ParentID: "100", Name: "Series115", IsDir: true}}

	var attempts atomic.Int32
	cli.onCall = func(op, key string) {
		if op != "path" || key != "/MangaRoot/Series115" {
			return
		}
		n := attempts.Add(1)
		cli.mu.Lock()
		defer cli.mu.Unlock()
		switch n {
		case 1:
			// Attempt 1: folder not yet visible on 115 -> returns ErrNotFound.
		case 2:
			// Attempt 2: folder appears, Vol01 complete, Vol02 Incomplete (fta!=1), Vol03 size==0.
			cli.byPath["/MangaRoot/Series115"] = seriesDetail
			cli.byCID["200"] = seriesDetail
			cli.listing["200"] = []oneonefive.File{
				{ID: "f1", ParentID: "200", Name: "Vol01.cbz", Size: 1000, Incomplete: false},
				{ID: "f2", ParentID: "200", Name: "Vol02.cbz", Size: 2000, Incomplete: true},
				{ID: "f3", ParentID: "200", Name: "Vol03.cbz", Size: 0, Incomplete: false},
			}
		default:
			// Attempt 3: all files complete and ready!
			cli.listing["200"] = []oneonefive.File{
				{ID: "f1", ParentID: "200", Name: "Vol01.cbz", Size: 1000, Incomplete: false},
				{ID: "f2", ParentID: "200", Name: "Vol02.cbz", Size: 2000, Incomplete: false},
				{ID: "f3", ParentID: "200", Name: "Vol03.cbz", Size: 3000, Incomplete: false},
			}
		}
	}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{
		RetryDelays: []time.Duration{25 * time.Millisecond, 25 * time.Millisecond, 25 * time.Millisecond, 25 * time.Millisecond},
	})
	defer coord.Close()

	// 1. Direct root refresh via CID="100" must succeed (no false out-of-bounds error!).
	rRoot, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115", CIDs: []string{"100"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatalf("direct root notify: %v", err)
	}
	if st := waitIngestTerminal(t, coord, rRoot.IngestID); st.Status != StatusSuccess {
		t.Fatalf("direct root refresh failed: %+v", st)
	}

	// 2. CD2->115 eventual consistency retry: not-found -> partial incomplete/0-byte -> all ready!
	rCD2, err := coord.Notify(ctx, NotifyRequest{
		Source:      "clouddrive2",
		Paths:       []string{"/MangaRoot/Series115"},
		ExpectFiles: []string{"Vol01.cbz", "Vol02.cbz", "Vol03.cbz"},
		DelaySec:    intPtr(0),
	})
	if err != nil {
		t.Fatalf("CD2 notify: %v", err)
	}
	st := waitIngestTerminal(t, coord, rCD2.IngestID)
	if st.Status != StatusSuccess {
		t.Fatalf("CD2 retry did not succeed: %+v", st)
	}
	s, err := seriesByCID(ctx, store, "lib-115", "200")
	if err != nil || s.BooksCount != 3 || s.RelativePath != "MangaRoot/Series115" {
		t.Fatalf("unexpected 115 series after CD2 retries: %+v err=%v", s, err)
	}
}

func TestCoordinator115ZeroByteFilePreservesBookAndProgress(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-115-zero", Name: "Cloud115", ProviderType: database.Provider115,
		RootCID: "100", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed an existing 0-byte comic file and reading progress (as created by a full scan).
	t0 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-115-zero",
		Dirs: []database.ScopedRefreshDir{{
			ParentCID: "200", DirName: "ZeroSeries", RelativePath: "MangaRoot/ZeroSeries", ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{
				{FileID: "f-zero", Name: "Vol01.cbz", Size: 0, FileCreatedAt: t0, FileModifiedAt: t0},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	seriesID := mustSeriesIDByCID(t, store, "lib-115-zero", "200")
	zeroBookID := mustBookIDByFileID(t, store, "lib-115-zero", "f-zero")
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
VALUES('admin',?,?,0,12,'2026-02-02T00:00:00Z')`, zeroBookID, seriesID); err != nil {
		t.Fatal(err)
	}

	cli := newFake115Client()
	rootDetail := oneonefive.FolderDetail{
		ID: "100", Name: "MangaRoot", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}},
	}
	seriesDetail := oneonefive.FolderDetail{
		ID: "200", Name: "ZeroSeries", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}, {ID: "200", Name: "ZeroSeries"}},
	}
	cli.byCID["100"] = rootDetail
	cli.byCID["200"] = seriesDetail
	cli.byPath["/MangaRoot/ZeroSeries"] = seriesDetail
	cli.listing["200"] = []oneonefive.File{
		{ID: "f-zero", ParentID: "200", Name: "Vol01.cbz", Size: 0, Incomplete: false, CreatedAt: t0, ModifiedAt: t0},
		{ID: "f-two", ParentID: "200", Name: "Vol02.cbz", Size: 2048, Incomplete: false, CreatedAt: t0, ModifiedAt: t0},
	}

	var listCalls atomic.Int32
	cli.onCall = func(op, key string) {
		if op == "list" && key == "200" {
			listCalls.Add(1)
		}
	}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{
		RetryDelays: []time.Duration{20 * time.Millisecond, 20 * time.Millisecond},
	})
	defer coord.Close()

	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-zero", CIDs: []string{"200"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st := waitIngestTerminal(t, coord, rec.IngestID)
	if st.Status != StatusSuccess || st.BooksAdded != 1 || st.BooksRemoved != 0 {
		t.Fatalf("unexpected 0-byte scoped refresh status: %+v", st)
	}
	if listCalls.Load() != 1 {
		t.Fatalf("complete 0-byte file unexpectedly triggered retries (listCalls=%d)", listCalls.Load())
	}

	var page int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE book_id=?`, zeroBookID).Scan(&page); err != nil || page != 12 {
		t.Fatalf("0-byte book reading progress lost: page=%d err=%v", page, err)
	}
}

func TestCoordinatorWebDAVRefreshIdempotentNoShelfRevisionBump(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "DAVIdem", BaseURL: "https://dav.example.test", RatePerSecond: 10},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-dav-idem", Name: "DAVIdem", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:idem", RootPath: "/manga", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	fileMod := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	dav := &fakeWebDAVClient{entries: map[string][]webdav.Entry{
		"/manga": {{RelPath: "Work1", Name: "Work1", IsDir: true}},
		"/manga/Work1": {
			{RelPath: "Work1/01.cbz", Name: "01.cbz", Size: 100, ModifiedAt: fileMod},
		},
	}}

	var clockMu sync.Mutex
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	scraper := &fakeScraper{}
	coord := NewWithOptions(store, nil, dav, nil, nil, Options{NowFunc: nowFn})
	defer coord.Close()
	coord.SetScraper(scraper)

	readCatalogRev := func() int64 {
		var rev int64
		if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}

	// First notify inserts Work1 with file_modified_at = now (T1).
	r1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav-idem", Paths: []string{"Work1"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st1 := waitIngestTerminal(t, coord, r1.IngestID)
	if st1.Status != StatusSuccess || st1.BooksAdded != 1 || !st1.ScrapeTriggered {
		t.Fatalf("first WebDAV ingest = %+v", st1)
	}
	revAfterFirst := readCatalogRev()
	work1ID := mustSeriesIDByCID(t, store, "lib-dav-idem", "Work1")
	var modAfterFirst string
	if err := store.DB().QueryRowContext(ctx, `SELECT file_modified_at FROM series WHERE id=?`, work1ID).Scan(&modAfterFirst); err != nil {
		t.Fatal(err)
	}

	// Advance clock by 10 minutes and re-notify identical unchanged WebDAV directory.
	clockMu.Lock()
	now = now.Add(10 * time.Minute)
	clockMu.Unlock()

	r2, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav-idem", Paths: []string{"Work1"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st2 := waitIngestTerminal(t, coord, r2.IngestID)
	if st2.Status != StatusSuccess || st2.SeriesAdded != 0 || st2.BooksAdded != 0 || st2.BooksRemoved != 0 || st2.ScrapeTriggered {
		t.Fatalf("repeat unchanged WebDAV ingest should be no-op, got %+v", st2)
	}
	if revAfterSecond := readCatalogRev(); revAfterSecond != revAfterFirst {
		t.Fatalf("unchanged WebDAV repeat bumped shelf_revision.catalog: %d -> %d", revAfterFirst, revAfterSecond)
	}
	var modAfterSecond string
	if err := store.DB().QueryRowContext(ctx, `SELECT file_modified_at FROM series WHERE id=?`, work1ID).Scan(&modAfterSecond); err != nil {
		t.Fatal(err)
	}
	if modAfterSecond != modAfterFirst {
		t.Fatalf("series.file_modified_at drifted on unchanged WebDAV repeat: %q -> %q", modAfterFirst, modAfterSecond)
	}
	if got := scraper.allScraped(); len(got) != 1 {
		t.Fatalf("scraper should only run once, got %v", got)
	}
}

func TestCoordinatorRecursiveTruncationDisablesDisappearanceDeletion(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	// --- Part 1: Local library with MaxRecursiveDirs + 2 (52) live subdirs ---
	localRoot := t.TempDir()
	const totalDirs = MaxRecursiveDirs + 2
	var seedLocalDirs []database.ScopedRefreshDir
	t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= totalDirs; i++ {
		name := fmt.Sprintf("Dir%03d", i)
		full := filepath.Join(localRoot, name)
		if err := os.MkdirAll(full, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(full, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		seedLocalDirs = append(seedLocalDirs, database.ScopedRefreshDir{
			ParentCID: name, DirName: name, RelativePath: "LocalTrunc/" + name, ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{{FileID: name + "/01.cbz", Name: "01.cbz", Size: 1, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-local-trunc", Name: "LocalTrunc", ProviderType: database.ProviderLocal,
		RootCID: "local:trunc", RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-local-trunc", Dirs: seedLocalDirs,
	}); err != nil {
		t.Fatal(err)
	}

	// --- Part 2: WebDAV library with MaxRecursiveDirs + 2 (52) live subdirs ---
	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "DAVTrunc", BaseURL: "https://dav.example.test", RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-dav-trunc", Name: "DAVTrunc", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:trunc", RootPath: "/manga", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	davEntries := map[string][]webdav.Entry{}
	var seedDavDirs []database.ScopedRefreshDir
	for i := 1; i <= totalDirs; i++ {
		name := fmt.Sprintf("Dir%03d", i)
		davEntries["/manga"] = append(davEntries["/manga"], webdav.Entry{
			RelPath: name, Name: name, IsDir: true, ModifiedAt: t0,
		})
		davEntries["/manga/"+name] = []webdav.Entry{
			{RelPath: name + "/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
		}
		seedDavDirs = append(seedDavDirs, database.ScopedRefreshDir{
			ParentCID: name, DirName: name, RelativePath: "manga/" + name, ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{{FileID: name + "/01.cbz", Name: "01.cbz", Size: 10, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-dav-trunc", Dirs: seedDavDirs,
	}); err != nil {
		t.Fatal(err)
	}
	dav := &fakeWebDAVClient{entries: davEntries}

	coord := NewWithOptions(store, nil, dav, nil, nil, Options{})
	defer coord.Close()

	// Recursive refresh on local root hits MaxRecursiveDirs (50) -> truncated=true -> must NOT delete Dir052!
	rLocal, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local-trunc", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stLocal := waitIngestTerminal(t, coord, rLocal.IngestID)
	if stLocal.Status != StatusPartial || stLocal.BooksRemoved != 0 {
		t.Fatalf("truncated local recursive refresh = %+v, want partial with 0 removed books", stLocal)
	}
	if !strings.Contains(stLocal.Error, "truncated") {
		t.Fatalf("expected truncation detail in local ingest log error, got %q", stLocal.Error)
	}
	lastName := fmt.Sprintf("Dir%03d", totalDirs)
	if s, err := seriesByCID(ctx, store, "lib-local-trunc", lastName); err != nil || s.BooksCount != 1 {
		t.Fatalf("truncated local recursive refresh deleted live subdir %s: %+v err=%v", lastName, s, err)
	}

	// Recursive refresh on WebDAV root hits MaxRecursiveDirs (50) -> truncated=true -> must NOT delete Dir052!
	rDav, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav-trunc", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stDav := waitIngestTerminal(t, coord, rDav.IngestID)
	if stDav.Status != StatusPartial || stDav.BooksRemoved != 0 {
		t.Fatalf("truncated WebDAV recursive refresh = %+v, want partial with 0 removed books", stDav)
	}
	if s, err := seriesByCID(ctx, store, "lib-dav-trunc", lastName); err != nil || s.BooksCount != 1 {
		t.Fatalf("truncated WebDAV recursive refresh deleted live subdir %s: %+v err=%v", lastName, s, err)
	}
}

func TestCollect115DirsRecursiveDiffOffByOneAndOneShotDepth(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)
	t0 := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	// Part 1: 115 recursive diff deletes missing regular + one_shot=1 subdirs (including exact depth 3
	// and a child dir that returns NotFound during BFS), while protecting live depth > MaxRecursiveDepth (depth 4).
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-115-diff", Name: "CloudDiff", ProviderType: database.Provider115,
		RootCID: "100", Enabled: true, OneshotsDirectory: "Oneshots",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-115-diff", ExpectedOneshotsDir: "Oneshots",
		Dirs: []database.ScopedRefreshDir{
			{
				ParentCID: "201", DirName: "AliveSeries", RelativePath: "MangaRoot/Parent/AliveSeries", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-alive", Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				ParentCID: "202", DirName: "DeletedSeries", RelativePath: "MangaRoot/Parent/DeletedSeries", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-del-s", Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				ParentCID: "203", DirName: "Oneshots", RelativePath: "MangaRoot/Parent/Oneshots", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-del-os1", Name: "Solo1.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				// Depth 3 below Parent: one_shot=1 series.relative_path has an extra filename segment
				// ("MangaRoot/Parent/Oneshots/L2/L3/Solo3.cbz"), whose true dir depth is 3 == MaxRecursiveDepth.
				ParentCID: "204", DirName: "L3", RelativePath: "MangaRoot/Parent/Oneshots/L2/L3", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-del-os3", Name: "Solo3.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				// Enqueued from Parent, then returns NotFound on ListDirectory -> must NOT be treated as listed.
				ParentCID: "205", DirName: "VanishedInFlight", RelativePath: "MangaRoot/Parent/VanishedInFlight", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-vanish", Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				// Alive depth 4 regular series (beyond MaxRecursiveDepth=3): MUST NOT be deleted by live BFS diff.
				ParentCID: "206", DirName: "L4", RelativePath: "MangaRoot/Parent/Deep1/Deep2/Deep3/L4", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-deep4", Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				// Alive depth 4 one_shot=1 series (beyond MaxRecursiveDepth=3): MUST NOT be deleted by live BFS diff.
				ParentCID: "207", DirName: "L4OS", RelativePath: "MangaRoot/Parent/Oneshots/Deep2/Deep3/L4OS", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-deep4-os", Name: "DeepSolo.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cli := newFake115Client()
	rootDetail := oneonefive.FolderDetail{
		ID: "100", Name: "MangaRoot", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}},
	}
	parentDetail := oneonefive.FolderDetail{
		ID: "200", Name: "Parent", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}, {ID: "200", Name: "Parent"}},
	}
	cli.byCID["100"] = rootDetail
	cli.byCID["200"] = parentDetail
	cli.byPath["/MangaRoot"] = rootDetail
	cli.byPath["/MangaRoot/Parent"] = parentDetail
	cli.listing["100"] = []oneonefive.File{{ID: "200", ParentID: "100", Name: "Parent", IsDir: true}}
	cli.listing["200"] = []oneonefive.File{
		{ID: "201", ParentID: "200", Name: "AliveSeries", IsDir: true},
		{ID: "205", ParentID: "200", Name: "VanishedInFlight", IsDir: true}, // listing["205"] absent -> ErrNotFound
		{ID: "210", ParentID: "200", Name: "Deep1", IsDir: true},
	}
	cli.listing["201"] = []oneonefive.File{
		{ID: "f-alive", ParentID: "201", Name: "01.cbz", Size: 100, CreatedAt: t0, ModifiedAt: t0},
	}
	cli.listing["210"] = []oneonefive.File{{ID: "211", ParentID: "210", Name: "Deep2", IsDir: true}}
	cli.listing["211"] = []oneonefive.File{{ID: "212", ParentID: "211", Name: "Deep3", IsDir: true}}
	cli.listing["212"] = []oneonefive.File{{ID: "206", ParentID: "212", Name: "L4", IsDir: true}}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{
		RetryDelays: []time.Duration{10 * time.Millisecond},
	})
	defer coord.Close()

	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-diff", Paths: []string{"/MangaRoot/Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st := waitIngestTerminal(t, coord, rec.IngestID)
	if st.Status != StatusPartial || st.BooksRemoved != 4 {
		t.Fatalf("115 recursive diff status = %+v, want partial (depth-4 truncated) with 4 removed books", st)
	}

	// Deleted series (regular, depth-1 oneshot, depth-3 oneshot, and mid-BFS NotFound child) MUST be gone.
	for _, goneCID := range []string{
		"202",
		id.OneShotCID("f-del-os1"),
		id.OneShotCID("f-del-os3"),
		"205",
	} {
		if _, err := seriesByCID(ctx, store, "lib-115-diff", goneCID); err == nil {
			t.Fatalf("expected deleted 115 series cid=%s to be removed", goneCID)
		}
	}
	// Alive series + depth-4 regular & depth-4 one_shot series MUST survive!
	for _, keepCID := range []string{
		"201",
		"206",
		id.OneShotCID("f-deep4-os"),
	} {
		if s, err := seriesByCID(ctx, store, "lib-115-diff", keepCID); err != nil || s.BooksCount != 1 {
			t.Fatalf("expected live/deep 115 series cid=%s to survive: %+v err=%v", keepCID, s, err)
		}
	}

	// Part 2: Exactly hitting MaxRecursiveDirs (1 parent + 50 subdirs = 51 dirs) triggers truncated=true
	// and MUST NOT delete the 50th subdir (51st dir) due to off-by-1 enqueue budget.
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-115-cap", Name: "CloudCap", ProviderType: database.Provider115,
		RootCID: "300", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	capRootDetail := oneonefive.FolderDetail{
		ID: "300", Name: "CapRoot", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "300", Name: "CapRoot"}},
	}
	cli.mu.Lock()
	cli.byCID["300"] = capRootDetail
	cli.byPath["/CapRoot"] = capRootDetail
	var rootChildren []oneonefive.File
	var seedCapDirs []database.ScopedRefreshDir
	for i := 1; i <= MaxRecursiveDirs; i++ {
		cid := fmt.Sprintf("3%03d", i)
		name := fmt.Sprintf("Sub%03d", i)
		fid := fmt.Sprintf("cf-%03d", i)
		rootChildren = append(rootChildren, oneonefive.File{ID: cid, ParentID: "300", Name: name, IsDir: true})
		cli.listing[cid] = []oneonefive.File{{ID: fid, ParentID: cid, Name: "01.cbz", Size: 100, CreatedAt: t0, ModifiedAt: t0}}
		seedCapDirs = append(seedCapDirs, database.ScopedRefreshDir{
			ParentCID: cid, DirName: name, RelativePath: "CapRoot/" + name, ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{{FileID: fid, Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	cli.listing["300"] = rootChildren
	cli.mu.Unlock()

	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-115-cap", Dirs: seedCapDirs,
	}); err != nil {
		t.Fatal(err)
	}

	rCap, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-cap", Paths: []string{"/CapRoot"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stCap := waitIngestTerminal(t, coord, rCap.IngestID)
	if stCap.Status != StatusPartial || stCap.BooksRemoved != 0 {
		t.Fatalf("truncated 115 recursive refresh = %+v, want partial with 0 removed books", stCap)
	}
	lastSubCID := fmt.Sprintf("3%03d", MaxRecursiveDirs)
	if s, err := seriesByCID(ctx, store, "lib-115-cap", lastSubCID); err != nil || s.BooksCount != 1 {
		t.Fatalf("truncated 115 refresh deleted 51st dir (%s): %+v err=%v", lastSubCID, s, err)
	}

	// Part 3: Deleting Parent on 115 (handleMissing115 with recursive=true) clears deep depth-4 orphans too!
	cli.mu.Lock()
	delete(cli.byPath, "/MangaRoot/Parent")
	delete(cli.byCID, "200")
	cli.listing["100"] = []oneonefive.File{{ID: "999", ParentID: "100", Name: "OtherAlive", IsDir: true}}
	cli.mu.Unlock()

	rDelTree, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-diff", Action: ActionDelete, Paths: []string{"/MangaRoot/Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stDelTree := waitIngestTerminal(t, coord, rDelTree.IngestID)
	if stDelTree.Status != StatusSuccess || stDelTree.BooksRemoved != 3 {
		t.Fatalf("115 deleted parent subtree status = %+v, want success with 3 removed books", stDelTree)
	}
	for _, goneCID := range []string{
		"201",
		"206",
		id.OneShotCID("f-deep4-os"),
	} {
		if _, err := seriesByCID(ctx, store, "lib-115-diff", goneCID); err == nil {
			t.Fatalf("expected 115 deleted parent to clear deep orphan cid=%s", goneCID)
		}
	}
}

func TestCollectLocalAndWebDAVDeletedParentClearsDeepOrphans(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)
	t0 := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	// --- Part 1: Local library ---
	localRoot := t.TempDir()
	localPaths := []string{
		"Sibling",
		"Parent/L1",
		"Parent/L1/DeletedChild",
		"Parent/L1/L2/L3",
		"Parent/L1/L2/L3/L4",
		"Parent/L1/L2/L3/L4/L5",
	}
	var seedLocal []database.ScopedRefreshDir
	for _, rel := range localPaths {
		full := filepath.Join(localRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(full, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(full, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		seedLocal = append(seedLocal, database.ScopedRefreshDir{
			ParentCID: rel, DirName: filepath.Base(rel), RelativePath: "LocalDeep/" + rel, ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{{FileID: rel + "/01.cbz", Name: "01.cbz", Size: 1, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-local-deep", Name: "LocalDeep", ProviderType: database.ProviderLocal,
		RootCID: "local:deep", RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-local-deep", Dirs: seedLocal,
	}); err != nil {
		t.Fatal(err)
	}

	// --- Part 2: WebDAV library ---
	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "DAVDeep", BaseURL: "https://dav.example.test", RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-dav-deep", Name: "DAVDeep", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:deep", RootPath: "/manga", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	dav := &fakeWebDAVClient{entries: map[string][]webdav.Entry{
		"/manga": {
			{RelPath: "Sibling", Name: "Sibling", IsDir: true, ModifiedAt: t0},
			{RelPath: "Parent", Name: "Parent", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Sibling": {
			{RelPath: "Sibling/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
		},
		"/manga/Parent": {
			{RelPath: "Parent/L1", Name: "L1", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Parent/L1": {
			{RelPath: "Parent/L1/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
			{RelPath: "Parent/L1/L2", Name: "L2", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Parent/L1/L2": {
			{RelPath: "Parent/L1/L2/L3", Name: "L3", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Parent/L1/L2/L3": {
			{RelPath: "Parent/L1/L2/L3/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
			{RelPath: "Parent/L1/L2/L3/L4", Name: "L4", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Parent/L1/L2/L3/L4": {
			{RelPath: "Parent/L1/L2/L3/L4/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
			{RelPath: "Parent/L1/L2/L3/L4/L5", Name: "L5", IsDir: true, ModifiedAt: t0},
		},
		"/manga/Parent/L1/L2/L3/L4/L5": {
			{RelPath: "Parent/L1/L2/L3/L4/L5/01.cbz", Name: "01.cbz", Size: 10, ModifiedAt: t0},
		},
	}}
	var seedDav []database.ScopedRefreshDir
	for _, rel := range localPaths {
		seedDav = append(seedDav, database.ScopedRefreshDir{
			ParentCID: rel, DirName: filepath.Base(rel), RelativePath: "manga/" + rel, ModifiedAt: t0,
			Files: []database.ScopedRefreshFile{{FileID: rel + "/01.cbz", Name: "01.cbz", Size: 10, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-dav-deep", Dirs: seedDav,
	}); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, dav, nil, nil, Options{})
	defer coord.Close()

	// 1a. Local alive parent BFS diff: delete only depth-2 child, verify depth 4 & 5 stay protected!
	if err := os.RemoveAll(filepath.Join(localRoot, "Parent", "L1", "DeletedChild")); err != nil {
		t.Fatal(err)
	}
	rLocalAlive, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local-deep", Paths: []string{"Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rLocalAlive.IngestID); st.Status != StatusPartial || st.BooksRemoved != 1 {
		t.Fatalf("local alive parent BFS diff = %+v, want partial (depth-4 truncated) with 1 removed", st)
	}
	if _, err := seriesByCID(ctx, store, "lib-local-deep", "Parent/L1/DeletedChild"); err == nil {
		t.Fatal("local deleted depth-2 child should have been removed")
	}
	for _, keepRel := range []string{"Parent/L1/L2/L3/L4", "Parent/L1/L2/L3/L4/L5"} {
		if s, err := seriesByCID(ctx, store, "lib-local-deep", keepRel); err != nil || s.BooksCount != 1 {
			t.Fatalf("local alive BFS diff deleted deep subdir %s: %+v err=%v", keepRel, s, err)
		}
	}

	// 1b. Local deleted parent subtree: remove entire Parent dir (Sibling still keeps root non-empty) -> clears depth 4 & 5!
	if err := os.RemoveAll(filepath.Join(localRoot, "Parent")); err != nil {
		t.Fatal(err)
	}
	rLocalDel, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local-deep", Paths: []string{"Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rLocalDel.IngestID); st.Status != StatusSuccess || st.BooksRemoved != 4 {
		t.Fatalf("local deleted parent subtree = %+v, want 4 removed (including depth 4 & 5)", st)
	}
	for _, goneRel := range []string{"Parent/L1", "Parent/L1/L2/L3", "Parent/L1/L2/L3/L4", "Parent/L1/L2/L3/L4/L5"} {
		if _, err := seriesByCID(ctx, store, "lib-local-deep", goneRel); err == nil {
			t.Fatalf("local deleted parent left orphan %s", goneRel)
		}
	}
	if s, err := seriesByCID(ctx, store, "lib-local-deep", "Sibling"); err != nil || s.BooksCount != 1 {
		t.Fatalf("local unrelated Sibling affected: %+v err=%v", s, err)
	}

	// 2a. WebDAV alive parent BFS diff: DeletedChild absent from /manga/Parent/L1, depth 4 & 5 stay protected!
	rDavAlive, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav-deep", Paths: []string{"Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rDavAlive.IngestID); st.Status != StatusPartial || st.BooksRemoved != 1 {
		t.Fatalf("WebDAV alive parent BFS diff = %+v, want partial (depth-4 truncated) with 1 removed", st)
	}
	if _, err := seriesByCID(ctx, store, "lib-dav-deep", "Parent/L1/DeletedChild"); err == nil {
		t.Fatal("WebDAV deleted depth-2 child should have been removed")
	}
	for _, keepRel := range []string{"Parent/L1/L2/L3/L4", "Parent/L1/L2/L3/L4/L5"} {
		if s, err := seriesByCID(ctx, store, "lib-dav-deep", keepRel); err != nil || s.BooksCount != 1 {
			t.Fatalf("WebDAV alive BFS diff deleted deep subdir %s: %+v err=%v", keepRel, s, err)
		}
	}

	// 2b. WebDAV deleted parent subtree: remove /manga/Parent* (Sibling keeps /manga non-empty) -> clears depth 4 & 5!
	dav.mu.Lock()
	for k := range dav.entries {
		if k == "/manga/Parent" || strings.HasPrefix(k, "/manga/Parent/") {
			delete(dav.entries, k)
		}
	}
	dav.entries["/manga"] = []webdav.Entry{{RelPath: "Sibling", Name: "Sibling", IsDir: true, ModifiedAt: t0}}
	dav.mu.Unlock()

	rDavDel, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-dav-deep", Paths: []string{"Parent"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitIngestTerminal(t, coord, rDavDel.IngestID); st.Status != StatusSuccess || st.BooksRemoved != 4 {
		t.Fatalf("WebDAV deleted parent subtree = %+v, want 4 removed (including depth 4 & 5)", st)
	}
	for _, goneRel := range []string{"Parent/L1", "Parent/L1/L2/L3", "Parent/L1/L2/L3/L4", "Parent/L1/L2/L3/L4/L5"} {
		if _, err := seriesByCID(ctx, store, "lib-dav-deep", goneRel); err == nil {
			t.Fatalf("WebDAV deleted parent left orphan %s", goneRel)
		}
	}
	if s, err := seriesByCID(ctx, store, "lib-dav-deep", "Sibling"); err != nil || s.BooksCount != 1 {
		t.Fatalf("WebDAV unrelated Sibling affected: %+v err=%v", s, err)
	}
}

func TestCollect115DeleteByCIDOneShotOnlyDirClearsSubtree(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)
	t0 := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-115-cid-os", Name: "CloudOS", ProviderType: database.Provider115,
		RootCID: "100", Enabled: true, OneshotsDirectory: "Oneshots",
	}); err != nil {
		t.Fatal(err)
	}

	// CID 203 ("MangaRoot/Oneshots") contains ONLY one_shot=1 books (so NO series row has cid="203" & one_shot=0),
	// plus nested one_shot=1 subdirectories including a depth-4 subtree beyond MaxRecursiveDepth.
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-115-cid-os", ExpectedOneshotsDir: "Oneshots",
		Dirs: []database.ScopedRefreshDir{
			{
				ParentCID: "203", DirName: "Oneshots", RelativePath: "MangaRoot/Oneshots", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-os-root", Name: "SoloRoot.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				ParentCID: "204", DirName: "SubA", RelativePath: "MangaRoot/Oneshots/SubA", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-os-sub", Name: "SoloSub.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				ParentCID: "205", DirName: "L4", RelativePath: "MangaRoot/Oneshots/D1/D2/D3/L4", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-os-deep", Name: "SoloDeep.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
			{
				ParentCID: "206", DirName: "OneshotsExtra", RelativePath: "MangaRoot/OneshotsExtra", ModifiedAt: t0,
				Files: []database.ScopedRefreshFile{{FileID: "f-sibling", Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify precondition: CID 203 has no one_shot=0 series row.
	var regularCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=? AND cid=? AND one_shot=0`, "lib-115-cid-os", "203").Scan(&regularCount); err != nil {
		t.Fatal(err)
	}
	if regularCount != 0 {
		t.Fatalf("expected 0 regular series rows for one-shot-only CID 203, got %d", regularCount)
	}

	cli := newFake115Client()
	rootDetail := oneonefive.FolderDetail{
		ID: "100", Name: "MangaRoot", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaRoot"}},
	}
	cli.byCID["100"] = rootDetail
	cli.byPath["/MangaRoot"] = rootDetail
	// CID 203 has been deleted from 115, while root still holds sibling OneshotsExtra.
	cli.listing["100"] = []oneonefive.File{{ID: "206", ParentID: "100", Name: "OneshotsExtra", IsDir: true}}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{
		RetryDelays: []time.Duration{10 * time.Millisecond},
	})
	defer coord.Close()

	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-cid-os", Action: ActionDelete, CIDs: []string{"203"}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st := waitIngestTerminal(t, coord, rec.IngestID)
	if st.Status != StatusSuccess || st.BooksRemoved != 3 {
		t.Fatalf("115 delete by CID on one-shot-only dir = %+v, want success with 3 removed books", st)
	}

	for _, goneCID := range []string{
		id.OneShotCID("f-os-root"),
		id.OneShotCID("f-os-sub"),
		id.OneShotCID("f-os-deep"),
	} {
		if _, err := seriesByCID(ctx, store, "lib-115-cid-os", goneCID); err == nil {
			t.Fatalf("expected one-shot subtree series cid=%s to be removed", goneCID)
		}
	}
	if s, err := seriesByCID(ctx, store, "lib-115-cid-os", "206"); err != nil || s.BooksCount != 1 {
		t.Fatalf("unrelated sibling OneshotsExtra was affected: %+v err=%v", s, err)
	}
}

func TestCoordinator_CryptEnabledFailClosed(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)
	rootDir := t.TempDir()
	// Write a ciphertext-like filename on disk that does NOT end with .cbz so naive
	// incremental refresh would treat Files as nil and wipe existing books if not blocked.
	seriesDir := filepath.Join(rootDir, "enc_dir_a1b2c3")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "enc_file_x9y8z7"), []byte("ciphertext"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, database.Library{
		ID:           "lib-local-crypt",
		Name:         "EncryptedLocal",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:" + rootDir,
		RootPath:     rootDir,
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateLibraryCryptSecret(ctx, "lib-local-crypt", database.LibraryCryptSecret{
		Enabled:                 true,
		Password:                "obscured-pw",
		FilenameEncryption:      "standard",
		DirectoryNameEncryption: true,
		FilenameEncoding:        "base32",
		EncryptedSuffix:         ".bin",
	}, false); err != nil {
		t.Fatal(err)
	}

	// Verify CommitScopedRefresh itself fails closed on crypt-enabled libraries,
	// and seed an existing book in the encrypted local library directly.
	t0 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: "lib-local-crypt",
		Dirs: []database.ScopedRefreshDir{{
			ParentCID:    "enc_dir_a1b2c3",
			DirName:      "DecryptedSeries",
			RelativePath: filepath.Base(rootDir) + "/DecryptedSeries",
			ModifiedAt:   t0,
		}},
	}); !errors.Is(err, database.ErrScopedRefreshUnsupportedProvider) {
		t.Fatalf("CommitScopedRefresh on crypt library err = %v, want ErrScopedRefreshUnsupportedProvider", err)
	}
	nowStr := t0.Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_crypt_1','SCRYPT0000001','lib-local-crypt','enc_dir_a1b2c3','DecryptedSeries',?,0,1,?,?,'s1')`,
		filepath.Base(rootDir)+"/DecryptedSeries", nowStr, nowStr); err != nil {
		t.Fatalf("seed crypt series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,pick_code,sha1,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES('bk_crypt_1','BCRYPT0000001','ser_crypt_1','lib-local-crypt','enc_dir_a1b2c3/enc_file_x9y8z7','enc_dir_a1b2c3','Vol01.cbz',2048,2100,'','',1,?,?,?,?,'s1')`,
		nowStr, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("seed crypt book: %v", err)
	}

	// Also seed an encrypted 115 library to cover CID notify rejection.
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:           "lib-115-crypt",
		Name:         "Encrypted115",
		ProviderType: database.Provider115,
		RootCID:      "500",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateLibraryCryptSecret(ctx, "lib-115-crypt", database.LibraryCryptSecret{
		Enabled:                 true,
		Password:                "obscured-pw",
		FilenameEncryption:      "standard",
		DirectoryNameEncryption: true,
		FilenameEncoding:        "base32",
		EncryptedSuffix:         ".bin",
	}, false); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, newFake115Client(), nil, nil, nil, Options{DelayUnit: time.Millisecond})
	defer coord.Close()

	// 1. Explicit libraryId + path on encrypted local library MUST fail-closed.
	if _, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-local-crypt",
		Paths:     []string{"enc_dir_a1b2c3"},
		DelaySec:  intPtr(0),
	}); !errors.Is(err, ErrCryptNotDirectlyIngestible) {
		t.Fatalf("explicit local crypt notify err = %v, want ErrCryptNotDirectlyIngestible", err)
	}

	// 2. Omitted libraryId auto-matching encrypted local library MUST fail-closed.
	if _, err := coord.Notify(ctx, NotifyRequest{
		Paths:    []string{seriesDir},
		DelaySec: intPtr(0),
	}); !errors.Is(err, ErrCryptNotDirectlyIngestible) {
		t.Fatalf("auto-match local crypt notify err = %v, want ErrCryptNotDirectlyIngestible", err)
	}

	// 3. Explicit libraryId + CID on encrypted 115 library MUST fail-closed.
	if _, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-crypt",
		CIDs:      []string{"501"},
		DelaySec:  intPtr(0),
	}); !errors.Is(err, ErrCryptNotDirectlyIngestible) {
		t.Fatalf("115 crypt CID notify err = %v, want ErrCryptNotDirectlyIngestible", err)
	}

	// 4. Direct collectScopedDirs defense-in-depth check MUST fail-closed.
	cryptLib, err := store.LibraryBasic(ctx, "lib-local-crypt")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := coord.collectScopedDirs(ctx, &pendingEntry{
		library: cryptLib,
		target:  targetSpec{relPath: "enc_dir_a1b2c3"},
	}, true); !errors.Is(err, ErrCryptNotDirectlyIngestible) {
		t.Fatalf("collectScopedDirs on crypt library err = %v, want ErrCryptNotDirectlyIngestible", err)
	}

	// 5. Verify 0 existing books were wiped.
	var bookCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id='lib-local-crypt'`).Scan(&bookCount); err != nil {
		t.Fatal(err)
	}
	if bookCount != 1 {
		t.Fatalf("expected 1 surviving book in encrypted library, got %d", bookCount)
	}
}
