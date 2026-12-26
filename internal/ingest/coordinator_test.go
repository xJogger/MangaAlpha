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
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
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

func TestCoordinatorLocalLongestPrefixAutoMatchDebounceAndScraper(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	baseDir := t.TempDir()
	parentRoot := filepath.Join(baseDir, "manga")
	subRoot := filepath.Join(parentRoot, "special")
	seriesDir := filepath.Join(subRoot, "SeriesA")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "lib-parent", Name: "Parent", ProviderType: database.ProviderLocal, RootCID: "local:parent", RootPath: parentRoot, Enabled: true},
		{ID: "lib-sub", Name: "Special", ProviderType: database.ProviderLocal, RootCID: "local:sub", RootPath: subRoot, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	scraper := &fakeScraper{}
	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		MinAggregateWindow: 40 * time.Millisecond,
		MaxAggregateWindow: 150 * time.Millisecond,
		DelayUnit:          25 * time.Millisecond,
	})
	defer coord.Close()
	coord.SetScraper(scraper)

	// Send two rapid notifications omitting libraryId -> should match longer prefix "lib-sub" AND coalesce!
	r1, err := coord.Notify(ctx, NotifyRequest{
		Source:   "rclone",
		Paths:    []string{seriesDir},
		DelaySec: intPtr(2),
	})
	if err != nil {
		t.Fatalf("Notify 1: %v", err)
	}
	if r1.LibraryID != "lib-sub" {
		t.Fatalf("longest prefix matched %q, want lib-sub", r1.LibraryID)
	}
	if strings.Contains(r1.PathsSummary, baseDir) {
		t.Fatalf("PathsSummary leaked absolute host dir: %q", r1.PathsSummary)
	}
	r2, err := coord.Notify(ctx, NotifyRequest{
		Source:   "rclone",
		Paths:    []string{seriesDir},
		DelaySec: intPtr(2),
	})
	if err != nil {
		t.Fatalf("Notify 2: %v", err)
	}

	st1 := waitIngestTerminal(t, coord, r1.IngestID)
	st2 := waitIngestTerminal(t, coord, r2.IngestID)
	if st1.Status != StatusSuccess || st2.Status != StatusSuccess || !st1.ScrapeTriggered {
		t.Fatalf("unexpected statuses: st1=%+v st2=%+v", st1, st2)
	}

	wantSeriesID := mustSeriesIDByCID(t, store, "lib-sub", "SeriesA")
	series, err := store.SeriesByID(ctx, wantSeriesID)
	if err != nil || series.BooksCount != 1 {
		t.Fatalf("expected SeriesA in lib-sub with 1 book: %+v err=%v", series, err)
	}
	if scraped := scraper.allScraped(); !slices.Equal(scraped, []string{wantSeriesID}) {
		t.Fatalf("scraper received %v, want [%s]", scraped, wantSeriesID)
	}
}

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

func TestCoordinatorUnionSubLibraryRefreshesUnionAndScrapesParent(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "NewManga")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "phys-member", Name: "Member", ProviderType: database.ProviderLocal,
		RootCID: "local:member", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionTop", true, []string{"phys-member"})
	if err != nil {
		t.Fatal(err)
	}

	scraper := &fakeScraper{}
	coord := NewWithOptions(store, nil, nil, nil, nil, Options{})
	defer coord.Close()
	coord.SetScraper(scraper)

	// Directly notifying union library ID MUST fail with ErrUnionNotDirectlyIngestible.
	if _, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: unionLib.ID, Paths: []string{"NewManga"}, DelaySec: intPtr(0),
	}); !errors.Is(err, ErrUnionNotDirectlyIngestible) {
		t.Fatalf("union notify err = %v, want ErrUnionNotDirectlyIngestible", err)
	}

	// Notify omitting libraryId -> auto-matches physical member library -> refreshes union -> scrapes union series!
	rec, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{seriesDir}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatalf("member notify: %v", err)
	}
	st := waitIngestTerminal(t, coord, rec.IngestID)
	if st.Status != StatusSuccess || !st.ScrapeTriggered {
		t.Fatalf("member ingest status = %+v", st)
	}
	wantUnionSeriesID := mustSeriesIDByCID(t, store, unionLib.ID, "NewManga")
	us, err := store.SeriesByID(ctx, wantUnionSeriesID)
	if err != nil || us.BooksCount != 1 {
		t.Fatalf("parent union series not materialized: %+v err=%v", us, err)
	}
	if scraped := scraper.allScraped(); !slices.Equal(scraped, []string{wantUnionSeriesID}) {
		t.Fatalf("expected parent union series [%s] scraped, got %v", wantUnionSeriesID, scraped)
	}
}

func TestCoordinatorFullScanRaceParksAndReplaysAfterCompletion(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "DelayedWork")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-race", Name: "RaceLib", ProviderType: database.ProviderLocal,
		RootCID: "local:race", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	scanner := newFakeScanner()
	scanner.setActive("lib-race", "full-scan-1")

	coord := NewWithOptions(store, nil, nil, scanner, nil, Options{})
	defer coord.Close()

	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-race", Paths: []string{"DelayedWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait until parked in waiting_scan.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := coord.GetStatus(ctx, rec.IngestID)
		if err != nil {
			t.Fatal(err)
		}
		if st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stWaiting, _ := coord.GetStatus(ctx, rec.IngestID)
	if stWaiting.Status != StatusWaitingScan || stWaiting.CompletedAt != "" {
		t.Fatalf("expected waiting_scan while full scan active, got %+v", stWaiting)
	}

	// Full scan finishes -> listener must wake and replay parked ingest automatically!
	scanner.complete("lib-race", "full-scan-1", "success")

	stDone := waitIngestTerminal(t, coord, rec.IngestID)
	if stDone.Status != StatusSuccess || stDone.BooksAdded != 1 {
		t.Fatalf("parked ingest did not replay after full scan: %+v", stDone)
	}
}

func TestCoordinatorValidationQueueFullAndCancelLibrary(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-vis", Name: "Vis", ProviderType: database.ProviderLocal,
		RootCID: "local:vis", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-hid", Name: "Hid", ProviderType: database.ProviderLocal,
		RootCID: "local:hid", RootPath: filepath.Join(rootDir, "hid"), Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		MaxQueueSize: 2,
	})
	defer coord.Close()

	// Security rejections.
	for _, badPath := range []string{"../escape", "a/../../b", "bad\x00path", "bad\nline"} {
		if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{badPath}}); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("bad path %q err = %v, want ErrInvalidPath", badPath, err)
		}
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"/etc/passwd"}}); !errors.Is(err, ErrPathOutsideLibrary) {
		t.Fatalf("outside path err = %v, want ErrPathOutsideLibrary", err)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-hid", Paths: []string{"S1"}}); !errors.Is(err, ErrLibraryHidden) {
		t.Fatalf("hidden library err = %v, want ErrLibraryHidden", err)
	}

	// > 100 paths rejected.
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("Dir%03d", i)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: tooMany}); !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf(">100 paths err = %v, want ErrTooManyPaths", err)
	}

	// Queue cap = 2 -> 3rd distinct path returns ErrQueueFull.
	rec1, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"D1", "D2"}, DelaySec: intPtr(60)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"D3"}, DelaySec: intPtr(60)}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("queue full err = %v, want ErrQueueFull", err)
	}

	// CancelLibrary cancels queued jobs and marks ingest log canceled.
	coord.CancelLibrary("lib-vis")
	st := waitIngestTerminal(t, coord, rec1.IngestID)
	if st.Status != StatusCanceled {
		t.Fatalf("CancelLibrary status = %+v, want canceled", st)
	}
}

func TestCoordinatorStartupSweepsStaleLogsAndCloseCancelsRemaining(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	// Seed stale active logs (as left behind after a crash) plus a completed log before startup.
	for _, entry := range []database.ExternalIngestLog{
		{IngestID: "stale_queued", Status: StatusQueued},
		{IngestID: "stale_running", Status: StatusRunning},
		{IngestID: "stale_retrying", Status: StatusRetrying},
		{IngestID: "stale_waiting", Status: StatusWaitingScan},
		{IngestID: "done_ok", Status: StatusSuccess, CompletedAt: "2026-01-01T00:00:00Z"},
	} {
		if err := store.UpsertExternalIngestLog(ctx, entry); err != nil {
			t.Fatalf("seed %s: %v", entry.IngestID, err)
		}
	}

	rootDir := t.TempDir()
	for _, sub := range []string{"PendingSeries", "ParkedSeries"} {
		d := filepath.Join(rootDir, sub)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-life", Name: "Life", ProviderType: database.ProviderLocal,
		RootCID: "local:life", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	scan := newFakeScanner()
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{})

	// 1. Startup immediately canceled all 4 stale active rows and kept done_ok intact.
	for _, sid := range []string{"stale_queued", "stale_running", "stale_retrying", "stale_waiting"} {
		got, err := store.GetExternalIngestLog(ctx, sid)
		if err != nil {
			t.Fatalf("GetExternalIngestLog(%s): %v", sid, err)
		}
		if got.Status != StatusCanceled || got.Error != "service restarted" || got.CompletedAt == "" {
			t.Fatalf("stale %s not swept on startup: %+v", sid, got)
		}
	}
	if okLog, err := store.GetExternalIngestLog(ctx, "done_ok"); err != nil || okLog.Status != StatusSuccess {
		t.Fatalf("done_ok mutated on startup: %+v err=%v", okLog, err)
	}

	// 2. Create a waiting_scan job AND a delayed pending job, then shut down via Close().
	scan.setActive("lib-life", "scan-run-1")
	rParked, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-life", Paths: []string{"ParkedSeries"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := coord.GetStatus(ctx, rParked.IngestID)
		if st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, _ := coord.GetStatus(ctx, rParked.IngestID); st.Status != StatusWaitingScan {
		t.Fatalf("expected waiting_scan before Close, got %+v", st)
	}

	rPending, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-life", Paths: []string{"PendingSeries"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatal(err)
	}

	coord.Close()

	// Both pending and waiting_scan jobs must be terminal 'canceled' in memory AND DB.
	for _, idVal := range []string{rParked.IngestID, rPending.IngestID} {
		memSt, err := coord.GetStatus(ctx, idVal)
		if err != nil {
			t.Fatalf("GetStatus(%s): %v", idVal, err)
		}
		if memSt.Status != StatusCanceled || memSt.Error != "service shutting down" || memSt.CompletedAt == "" {
			t.Fatalf("in-memory %s after Close = %+v, want canceled/service shutting down", idVal, memSt)
		}
		dbSt, err := store.GetExternalIngestLog(ctx, idVal)
		if err != nil {
			t.Fatalf("DB GetExternalIngestLog(%s): %v", idVal, err)
		}
		if dbSt.Status != StatusCanceled || dbSt.Error != "service shutting down" || dbSt.CompletedAt == "" {
			t.Fatalf("DB %s after Close = %+v, want canceled/service shutting down", idVal, dbSt)
		}
	}

	// Verify zero active logs remain in DB.
	logs, err := store.ListExternalIngestLogs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range logs {
		if isActiveIngestStatus(item.Status) {
			t.Fatalf("found leftover active ingest log after Close: %+v", item)
		}
	}
}

func TestCoordinatorJobCacheZeroLeakOnEvictionAndActivePreservation(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootA := t.TempDir()
	rootB := t.TempDir()
	for _, d := range []string{filepath.Join(rootA, "WaitWork"), filepath.Join(rootB, "FastWork")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, lib := range []database.Library{
		{ID: "lib-wait", Name: "Wait", ProviderType: database.ProviderLocal, RootCID: "local:wait", RootPath: rootA, Enabled: true},
		{ID: "lib-fast", Name: "Fast", ProviderType: database.ProviderLocal, RootCID: "local:fast", RootPath: rootB, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	scan := newFakeScanner()
	scan.setActive("lib-wait", "run-hold")
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{})
	defer coord.Close()
	coord.mu.Lock()
	coord.maxJobCacheSize = 5
	coord.mu.Unlock()

	// 1. Park a long-running job (first in jobOrder).
	waitRec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-wait", Paths: []string{"WaitWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := coord.GetStatus(ctx, waitRec.IngestID); st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Push 12 fast completed jobs past maxJobCacheSize=5.
	for i := range 12 {
		r, err := coord.Notify(ctx, NotifyRequest{
			LibraryID: "lib-fast", Paths: []string{"FastWork"}, DelaySec: intPtr(0), Source: fmt.Sprintf("job-%d", i),
		})
		if err != nil {
			t.Fatalf("fast notify %d: %v", i, err)
		}
		if st := waitIngestTerminal(t, coord, r.IngestID); st.Status != StatusSuccess {
			t.Fatalf("fast job %d status = %+v", i, st)
		}
	}

	// Active job must still be tracked in c.jobs and c.jobOrder; completed excess must have been evicted.
	coord.mu.Lock()
	_, activeStillInJobs := coord.jobs[waitRec.IngestID]
	activeStillInOrder := slices.Contains(coord.jobOrder, waitRec.IngestID)
	jobsWhileActive := len(coord.jobs)
	orderWhileActive := len(coord.jobOrder)
	coord.mu.Unlock()

	if !activeStillInJobs || !activeStillInOrder {
		t.Fatalf("active job lost from cache: inJobs=%v inOrder=%v", activeStillInJobs, activeStillInOrder)
	}
	if jobsWhileActive != 5 || orderWhileActive != 5 {
		t.Fatalf("cache size while 1 active = (jobs=%d, order=%d), want (5, 5)", jobsWhileActive, orderWhileActive)
	}

	// 3. Complete the long-running job and push one more job -> old job must be evicted cleanly with zero leak.
	scan.complete("lib-wait", "run-hold", "success")
	if st := waitIngestTerminal(t, coord, waitRec.IngestID); st.Status != StatusSuccess {
		t.Fatalf("waited job failed: %+v", st)
	}

	rLast, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-fast", Paths: []string{"FastWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = waitIngestTerminal(t, coord, rLast.IngestID)

	coord.mu.Lock()
	_, leakedOld := coord.jobs[waitRec.IngestID]
	finalJobsLen := len(coord.jobs)
	finalOrderLen := len(coord.jobOrder)
	coord.mu.Unlock()

	if leakedOld {
		t.Fatalf("completed old job %s leaked in c.jobs after eviction", waitRec.IngestID)
	}
	if finalJobsLen != 5 || finalOrderLen != 5 {
		t.Fatalf("final cache sizes = (jobs=%d, order=%d), want (5, 5)", finalJobsLen, finalOrderLen)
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

func TestCoordinatorScanActiveNoInMemoryRunBacksOffAndFails(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "StuckScan")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-orphan-scan", Name: "OrphanScan", ProviderType: database.ProviderLocal,
		RootCID: "local:orphan", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Insert an orphan active scan_runs row in DB while scanner reports ActiveOrQueuedRunID == "".
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at)
VALUES('orphan-run-1','lib-orphan-scan','running','manual','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	scan := newFakeScanner() // ActiveOrQueuedRunID("lib-orphan-scan") == ""
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{
		RetryDelays: []time.Duration{15 * time.Millisecond, 30 * time.Millisecond, 60 * time.Millisecond},
	})
	defer coord.Close()

	start := time.Now()
	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-orphan-scan", Paths: []string{"StuckScan"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}

	st := waitIngestTerminal(t, coord, rec.IngestID)
	elapsed := time.Since(start)
	if st.Status != StatusFailed || !strings.Contains(st.Error, "scan") || st.CompletedAt == "" {
		t.Fatalf("expected bounded failure for orphan scan_runs row, got %+v", st)
	}
	// Backoff sum is 15+30+60=105ms; ensure it actually waited for backoff rather than failing immediately.
	if elapsed < 80*time.Millisecond {
		t.Fatalf("expected increasing backoff retries (>=80ms), completed too quickly in %v", elapsed)
	}
}

func TestCoordinatorRealScannerNotifyCompletedOnExit(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	// Library pointing to a non-existent local root so scanner fails quickly, then confirm
	// completion listener still fires on exit.
	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-real-scan", Name: "RealScan", ProviderType: database.ProviderLocal,
		RootCID: "local:realscan", RootPath: missingRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := scanner.New(store, nil, nil)
	defer mgr.Close()

	doneCh := make(chan string, 1)
	mgr.AddCompletionListener(func(libraryID, _, _, status string) {
		if libraryID == "lib-real-scan" {
			doneCh <- status
		}
	})

	if _, err := mgr.StartLibrary(ctx, "lib-real-scan", "manual"); err != nil {
		t.Fatalf("StartLibrary: %v", err)
	}

	select {
	case status := <-doneCh:
		if status != "failed" {
			t.Fatalf("completion listener status = %q, want failed", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scanner notifyCompleted callback")
	}
}

func TestCoordinatorAutoMatchSkips115RootCIDZero(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	hiddenRoot := filepath.Join(t.TempDir(), "hidden-local")
	if err := os.MkdirAll(hiddenRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "lib-115-root", Name: "All115", ProviderType: database.Provider115, RootCID: "0", Enabled: true},
		{ID: "lib-115-sub", Name: "Sub115", ProviderType: database.Provider115, RootCID: "100", Enabled: true},
		{ID: "lib-local-hid", Name: "HiddenLocal", ProviderType: database.ProviderLocal, RootCID: "local:hid", RootPath: hiddenRoot, Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	cli := newFake115Client()
	cli.byCID["100"] = oneonefive.FolderDetail{
		ID: "100", Name: "MangaSub", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaSub"}},
	}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{})
	defer coord.Close()

	// 1. Unmatched local path omitting libraryId MUST return ErrNoMatchingLibrary (NOT swallowed by cid=0 115 lib!).
	if _, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{"/some/unmatched/local/series"}, DelaySec: intPtr(60),
	}); !errors.Is(err, ErrNoMatchingLibrary) {
		t.Fatalf("unmatched path err = %v, want ErrNoMatchingLibrary", err)
	}

	// 2. Hidden local library path omitting libraryId MUST return ErrLibraryHidden (NOT swallowed by cid=0 115 lib!).
	if _, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{filepath.Join(hiddenRoot, "Work1")}, DelaySec: intPtr(60),
	}); !errors.Is(err, ErrLibraryHidden) {
		t.Fatalf("hidden local path err = %v, want ErrLibraryHidden", err)
	}

	// 3. Non-root 115 library path omitting libraryId still auto-matches lib-115-sub.
	recSub, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{"/MangaSub/Work1"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatalf("non-root 115 auto-match failed: %v", err)
	}
	if recSub.LibraryID != "lib-115-sub" {
		t.Fatalf("non-root 115 matched %q, want lib-115-sub", recSub.LibraryID)
	}

	// 4. Explicit libraryId pointing to cid=0 115 library still works normally.
	recExplicit, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-root", Paths: []string{"/AnyTopFolder/Work2"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatalf("explicit cid=0 115 library notify failed: %v", err)
	}
	if recExplicit.LibraryID != "lib-115-root" {
		t.Fatalf("explicit cid=0 matched %q, want lib-115-root", recExplicit.LibraryID)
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

type fallbackScanCall struct {
	libraryID string
	trigger   string
	at        time.Time
}

type fakeScanStarter struct {
	*fakeScanner
	startMu sync.Mutex
	calls   []fallbackScanCall
	nextErr error
}

func newFakeScanStarter() *fakeScanStarter {
	return &fakeScanStarter{fakeScanner: newFakeScanner()}
}

func (f *fakeScanStarter) StartLibrary(_ context.Context, libraryID, trigger string) (database.ScanRun, error) {
	f.startMu.Lock()
	defer f.startMu.Unlock()
	f.calls = append(f.calls, fallbackScanCall{libraryID: libraryID, trigger: trigger, at: time.Now()})
	if f.nextErr != nil {
		err := f.nextErr
		f.nextErr = nil
		return database.ScanRun{}, err
	}
	libIDCopy := libraryID
	return database.ScanRun{ID: fmt.Sprintf("scan_%d", len(f.calls)), LibraryID: &libIDCopy, TriggerType: trigger}, nil
}

func (f *fakeScanStarter) snapshotCalls() []fallbackScanCall {
	f.startMu.Lock()
	defer f.startMu.Unlock()
	return slices.Clone(f.calls)
}

func TestCoordinatorTruncatedFallbackScanLeadingTrailingCoalesceAndClose(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	prevDiag := diagnostics.Default()
	diagRec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics.SetDefault(diagRec)
	t.Cleanup(func() { diagnostics.SetDefault(prevDiag) })

	// 1. 52-dir local library (> MaxRecursiveDirs)
	wideRoot := t.TempDir()
	for i := 1; i <= MaxRecursiveDirs+2; i++ {
		dir := filepath.Join(wideRoot, fmt.Sprintf("S%03d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-wide", Name: "Wide52", ProviderType: database.ProviderLocal,
		RootCID: "local:wide", RootPath: wideRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Depth-4 local library (Parent/D1/D2/D3/D4 -> exceeds MaxRecursiveDepth=3)
	deepRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(deepRoot, "D1", "D2", "D3", "D4"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deepRoot, "D1", "D2", "D3", "D4", "deep.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-deep4", Name: "Deep4", ProviderType: database.ProviderLocal,
		RootCID: "local:deep4", RootPath: deepRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	starter := newFakeScanStarter()
	const cooldown = 3 * time.Second
	coord := NewWithOptions(store, nil, nil, starter, nil, Options{
		FallbackScanCooldown: cooldown,
	})
	defer coord.Close()

	// Wave 1 on 52-dir library: commits first 50 dirs, marks partial, records diagnostics warn,
	// and immediately triggers leading StartLibrary("lib-wide", "ingest_fallback").
	r1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-wide", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st1 := waitIngestTerminal(t, coord, r1.IngestID)
	if st1.Status != StatusPartial || !strings.Contains(st1.Error, "escalated") {
		t.Fatalf("wave 1 status = %+v, want partial with escalation note", st1)
	}
	calls := starter.snapshotCalls()
	if len(calls) != 1 || calls[0].libraryID != "lib-wide" || calls[0].trigger != "ingest_fallback" {
		t.Fatalf("wave 1 fallback calls = %+v, want 1 ingest_fallback for lib-wide", calls)
	}
	rawEvents, err := os.ReadFile(diagRec.EventsPath())
	if err != nil || !strings.Contains(string(rawEvents), "INGEST_RECURSIVE_TRUNCATED") {
		t.Fatalf("expected INGEST_RECURSIVE_TRUNCATED warn event in diagnostics, err=%v content=%s", err, string(rawEvents))
	}

	// Wave 2 & Wave 3 arrive inside cooldown: MUST NOT immediately fire a 2nd scan during cooldown,
	// and MUST coalesce into exactly ONE trailing fallback scan once cooldown expires.
	for wave := 2; wave <= 3; wave++ {
		r, err := coord.Notify(ctx, NotifyRequest{
			LibraryID: "lib-wide", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		st := waitIngestTerminal(t, coord, r.IngestID)
		if st.Status != StatusPartial {
			t.Fatalf("wave %d status = %+v, want partial", wave, st)
		}
	}
	if got := len(starter.snapshotCalls()); got != 1 {
		t.Fatalf("cooldown violation: got %d fallback scans before cooldown expired, want 1", got)
	}

	// Wait for trailing fallback timer to fire after cooldown expires.
	deadline := time.Now().Add(cooldown + 3*time.Second)
	for time.Now().Before(deadline) {
		if len(starter.snapshotCalls()) >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	calls = starter.snapshotCalls()
	if len(calls) != 2 || calls[1].libraryID != "lib-wide" || calls[1].trigger != "ingest_fallback" {
		t.Fatalf("expected trailing fallback scan after cooldown, calls=%+v", calls)
	}
	if gap := calls[1].at.Sub(calls[0].at); gap < cooldown-25*time.Millisecond {
		t.Fatalf("trailing fallback fired too early: gap=%v < cooldown=%v", gap, cooldown)
	}
	// Ensure wave 3 did NOT schedule a duplicate 3rd scan.
	time.Sleep(cooldown + 40*time.Millisecond)
	if got := len(starter.snapshotCalls()); got != 2 {
		t.Fatalf("expected trailing coalesce to fire exactly once (total 2), got %d", got)
	}

	// Depth-4 truncation on lib-deep4 with ErrAlreadyQueued treated as covered + Close() cleans armed trailing timer.
	starter.startMu.Lock()
	starter.nextErr = scanner.ErrAlreadyQueued
	starter.startMu.Unlock()
	rDeep1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-deep4", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stDeep1 := waitIngestTerminal(t, coord, rDeep1.IngestID)
	if stDeep1.Status != StatusPartial {
		t.Fatalf("depth-4 wave 1 status = %+v, want partial", stDeep1)
	}
	// Trigger a second depth-4 wave inside cooldown to arm a trailing timer, then Close() immediately.
	rDeep2, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-deep4", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = waitIngestTerminal(t, coord, rDeep2.IngestID)
	callsBeforeClose := len(starter.snapshotCalls())
	if callsBeforeClose != 3 {
		t.Fatalf("expected 3 total StartLibrary calls (2 wide + 1 deep4), got %d", callsBeforeClose)
	}

	coord.Close()
	coord.mu.Lock()
	remainingTimers := len(coord.fallbackTimers)
	coord.mu.Unlock()
	if remainingTimers != 0 {
		t.Fatalf("Close() leaked %d fallback timers", remainingTimers)
	}
	time.Sleep(cooldown + 50*time.Millisecond)
	if after := len(starter.snapshotCalls()); after != callsBeforeClose {
		t.Fatalf("armed trailing timer fired after Close(): before=%d after=%d", callsBeforeClose, after)
	}
}

func TestCoordinatorFallbackTimerShortCooldownRaceStress(t *testing.T) {
	t.Run("deterministic_1ns_and_1ms_remaining_cooldown", func(t *testing.T) {
		const (
			cooldown = 10 * time.Millisecond
			rounds   = 60
		)
		var clockMu sync.Mutex
		curTime := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curTime
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curTime = curTime.Add(d)
			clockMu.Unlock()
		}

		starter := newFakeScanStarter()
		coord := NewWithOptions(nil, nil, nil, starter, nil, Options{
			FallbackScanCooldown: cooldown,
			NowFunc:              nowFn,
		})
		defer coord.Close()

		expectedCalls := 0
		for round := 0; round < rounds; round++ {
			// Advance past cooldown so the first call fires the leading scan immediately.
			advance(cooldown * 2)
			if ok := coord.scheduleFallbackFullScan("lib-short-race"); !ok {
				t.Fatalf("round %d: leading scheduleFallbackFullScan returned false", round)
			}
			expectedCalls++
			if got := len(starter.snapshotCalls()); got != expectedCalls {
				t.Fatalf("round %d: leading calls = %d, want %d", round, got, expectedCalls)
			}

			// Alternate between 1ns (extreme race window) and 1ms remaining cooldown.
			rem := time.Millisecond
			if round%2 == 0 {
				rem = time.Nanosecond
			}
			advance(cooldown - rem)
			if ok := coord.scheduleFallbackFullScan("lib-short-race"); !ok {
				t.Fatalf("round %d: trailing scheduleFallbackFullScan returned false", round)
			}
			expectedCalls++

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if len(starter.snapshotCalls()) >= expectedCalls {
					break
				}
				time.Sleep(500 * time.Microsecond)
			}
			if got := len(starter.snapshotCalls()); got != expectedCalls {
				coord.mu.Lock()
				stuck := coord.fallbackTimers["lib-short-race"] != nil
				coord.mu.Unlock()
				t.Fatalf("round %d (rem=%v): trailing scan missed; calls=%d want=%d fallbackTimerStuck=%v",
					round, rem, got, expectedCalls, stuck)
			}

			coord.mu.Lock()
			remaining := len(coord.fallbackTimers)
			coord.mu.Unlock()
			if remaining != 0 {
				t.Fatalf("round %d (rem=%v): fallbackTimers not cleared after trailing fire: len=%d", round, rem, remaining)
			}
		}
	})

	t.Run("real_clock_1ms_cooldown_concurrent_stress", func(t *testing.T) {
		starter := newFakeScanStarter()
		coord := NewWithOptions(nil, nil, nil, starter, nil, Options{
			FallbackScanCooldown: time.Millisecond,
		})
		defer coord.Close()

		var wg sync.WaitGroup
		for worker := 0; worker < 4; worker++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 40; i++ {
					coord.scheduleFallbackFullScan("lib-real-1ms")
					time.Sleep(250 * time.Microsecond)
				}
			}()
		}
		wg.Wait()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			coord.mu.Lock()
			rem := len(coord.fallbackTimers)
			coord.mu.Unlock()
			if rem == 0 {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		coord.mu.Lock()
		remaining := len(coord.fallbackTimers)
		coord.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("real-clock 1ms stress left %d stuck fallback timers", remaining)
		}
		if calls := len(starter.snapshotCalls()); calls < 2 {
			t.Fatalf("expected multiple fallback scans during real-clock 1ms stress, got %d", calls)
		}
	})
}

func TestCoordinatorConcurrentNotifyDuringCloseLeavesZeroZombieQueuedLogs(t *testing.T) {
	ctx := t.Context()

	for round := range 5 {
		store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), fmt.Sprintf("ingest-close-%d.db", round)))
		if err != nil {
			t.Fatal(err)
		}

		rootDir := filepath.Join(t.TempDir(), "manga")
		seriesDir := filepath.Join(rootDir, "SeriesRace")
		if err := os.MkdirAll(seriesDir, 0o700); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("zip-stub"), 0o600); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}

		libID := fmt.Sprintf("lib-close-race-%d", round)
		if err := store.UpsertLibrary(ctx, database.Library{
			ID:           libID,
			Name:         "Close Race Local",
			ProviderType: database.ProviderLocal,
			RootCID:      "local:" + libID,
			RootPath:     rootDir,
			Enabled:      true,
		}); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}

		coord := NewWithOptions(store, nil, nil, newFakeScanner(), nil, Options{
			MinAggregateWindow: 2 * time.Second,
			MaxAggregateWindow: 5 * time.Second,
			DelayUnit:          100 * time.Millisecond,
		})

		const workers = 8
		var accepted atomic.Int32
		readyToClose := make(chan struct{})
		var readyOnce sync.Once
		var wg sync.WaitGroup

		for w := range workers {
			workerID := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 40 {
					sub := filepath.Join(rootDir, fmt.Sprintf("SeriesRace_%d_%d", workerID, i))
					_, notifyErr := coord.Notify(ctx, NotifyRequest{
						Source:    "watch_local",
						LibraryID: libID,
						Action:    ActionRefresh,
						Paths:     []string{sub},
						DelaySec:  intPtr(10),
					})
					if notifyErr == nil {
						if accepted.Add(1) >= 4 {
							readyOnce.Do(func() { close(readyToClose) })
						}
					} else if errors.Is(notifyErr, context.Canceled) {
						return
					}
				}
			}()
		}

		select {
		case <-readyToClose:
		case <-time.After(3 * time.Second):
		}
		coord.Close()
		wg.Wait()

		if accepted.Load() == 0 {
			_ = store.Close()
			t.Fatalf("round %d: expected at least one accepted Notify call before Close()", round)
		}

		var queuedCount int
		if err := store.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM external_ingest_logs WHERE status = ?`, StatusQueued,
		).Scan(&queuedCount); err != nil {
			_ = store.Close()
			t.Fatalf("round %d: query queued logs: %v", round, err)
		}
		if queuedCount != 0 {
			_ = store.Close()
			t.Fatalf("round %d: found %d zombie status='queued' external_ingest_logs after Close(), want 0", round, queuedCount)
		}

		var activeCount int
		if err := store.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM external_ingest_logs WHERE status IN (?,?,?,?)`,
			StatusQueued, StatusRunning, StatusRetrying, StatusWaitingScan,
		).Scan(&activeCount); err != nil {
			_ = store.Close()
			t.Fatalf("round %d: query active logs: %v", round, err)
		}
		if activeCount != 0 {
			_ = store.Close()
			t.Fatalf("round %d: found %d non-terminal external_ingest_logs after Close(), want 0", round, activeCount)
		}
		_ = store.Close()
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
