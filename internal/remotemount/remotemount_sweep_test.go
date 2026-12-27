package remotemount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// [S04-F01] Incremental delta sync (!FullSnapshot) moving a book across series MUST succeed in both batch orders ([S2,S1] and [S1,S2]).
func TestIncrementalSyncCrossSeriesBookMoveBothOrders(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://127.0.0.1:1",
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_move", Name: "MoveLib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	bookA := desiredRemoteBook{FileID: PrefixRMABook + "bk-move", ParentCID: PrefixRMASeries + "s1", Name: "01.cbz", Size: 500, PickCode: "bk-move", SHA1: "sha1", NumberSort: 1, PageCount: 10}
	bookKeep := desiredRemoteBook{FileID: PrefixRMABook + "bk-keep", ParentCID: PrefixRMASeries + "s2", Name: "02.cbz", Size: 600, PickCode: "bk-keep", SHA1: "sha2", NumberSort: 2, PageCount: 12}

	// Initial full snapshot: bk-move in s1, bk-keep in s2.
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s1", Name: "Series 1", RelativePath: "MoveLib/S1", Books: []desiredRemoteBook{bookA}},
			{CID: PrefixRMASeries + "s2", Name: "Series 2", RelativePath: "MoveLib/S2", Books: []desiredRemoteBook{bookKeep}},
		},
	}); err != nil {
		t.Fatalf("initial commit: %v", err)
	}

	// Order 1: [S_new (s2), S_old (s1)] — move bk-move from s1 -> s2 in incremental mode.
	bookAInS2 := bookA
	bookAInS2.ParentCID = PrefixRMASeries + "s2"
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: false,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s2", Name: "Series 2", RelativePath: "MoveLib/S2", Books: []desiredRemoteBook{bookKeep, bookAInS2}},
			{CID: PrefixRMASeries + "s1", Name: "Series 1", RelativePath: "MoveLib/S1", Books: nil},
		},
	}); err != nil {
		t.Fatalf("incremental move [S_new, S_old]: %v", err)
	}
	var gotSeriesCID string
	if err := store.DB().QueryRowContext(ctx, `
SELECT s.cid FROM books b JOIN series s ON s.id=b.series_id WHERE b.library_id=? AND b.file_id=?`,
		lib.ID, bookA.FileID).Scan(&gotSeriesCID); err != nil || gotSeriesCID != PrefixRMASeries+"s2" {
		t.Fatalf("after [S_new, S_old] move: series_cid=%q err=%v, want %q", gotSeriesCID, err, PrefixRMASeries+"s2")
	}

	// Order 2: [S_old (s2), S_new (s1)] — move bk-move back from s2 -> s1 in incremental mode.
	bookAInS1 := bookA
	bookAInS1.ParentCID = PrefixRMASeries + "s1"
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: false,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s2", Name: "Series 2", RelativePath: "MoveLib/S2", Books: []desiredRemoteBook{bookKeep}},
			{CID: PrefixRMASeries + "s1", Name: "Series 1", RelativePath: "MoveLib/S1", Books: []desiredRemoteBook{bookAInS1}},
		},
	}); err != nil {
		t.Fatalf("incremental move [S_old, S_new]: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `
SELECT s.cid FROM books b JOIN series s ON s.id=b.series_id WHERE b.library_id=? AND b.file_id=?`,
		lib.ID, bookA.FileID).Scan(&gotSeriesCID); err != nil || gotSeriesCID != PrefixRMASeries+"s1" {
		t.Fatalf("after [S_old, S_new] move: series_cid=%q err=%v, want %q", gotSeriesCID, err, PrefixRMASeries+"s1")
	}
}

// [S04-F02] syncRemoteMA MUST fail closed when HasMore==true and NextCursor is empty or unchanged (never commit partial FullSnapshot).
func TestSyncRemoteMAFailsClosedWhenHasMoreWithoutAdvancingCursor(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)

	var brokenMode atomic.Int32 // 0=good, 1=empty nextCursor, 2=unchanged nextCursor
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-inst-f02")
		w.Header().Set("Content-Type", "application/json")
		mode := brokenMode.Load()
		if mode == 0 {
			_ = json.NewEncoder(w).Encode(maSnapshotResponse{
				FullSnapshot:    true,
				CatalogRevision: 1,
				Cursor:          "cur-1",
				HasMore:         false,
				Series: []maSnapshotSeries{
					{ID: "s1", Name: "S1", Books: []maSnapshotBook{{ID: "b1", Name: "01.cbz", Size: 100}}},
					{ID: "s2", Name: "S2", Books: []maSnapshotBook{{ID: "b2", Name: "02.cbz", Size: 100}}},
				},
			})
			return
		}
		nextCur := ""
		if mode == 2 {
			nextCur = r.URL.Query().Get("cursor")
		}
		_ = json.NewEncoder(w).Encode(maSnapshotResponse{
			FullSnapshot:    true,
			CatalogRevision: 2,
			Cursor:          "cur-2",
			HasMore:         true,
			NextCursor:      nextCur,
			Series: []maSnapshotSeries{
				{ID: "s1", Name: "S1", Books: []maSnapshotBook{{ID: "b1", Name: "01.cbz", Size: 100}}},
			},
		})
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_f02", Name: "F02Lib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	if counts, err := mgr.SyncLibrary(ctx, lib); err != nil || counts.Series != 2 || counts.Books != 2 {
		t.Fatalf("initial sync = (%+v, %v), want 2 series / 2 books", counts, err)
	}
	lib, _ = store.LibraryBasic(ctx, lib.ID)

	for _, mode := range []int32{1, 2} {
		brokenMode.Store(mode)
		if _, err := mgr.SyncLibrary(ctx, lib); err == nil {
			t.Fatalf("mode %d: expected error when hasMore=true without advancing nextCursor", mode)
		}
		counts, err := mgr.currentLibraryCounts(ctx, lib.ID)
		if err != nil || counts.Series != 2 || counts.Books != 2 {
			t.Fatalf("mode %d: partial snapshot corrupted existing catalog: %+v err=%v", mode, counts, err)
		}
	}
}

// [S04-F03] resolveRelativeOrPinnedURL MUST preserve reverse-proxy subpath prefixes (e.g., /suwayomi).
func TestResolveRelativeOrPinnedURLPreservesSubpathPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		base, raw, want string
	}{
		{
			"https://nas.example/suwayomi",
			"/api/v1/manga/42/thumbnail?v=1",
			"https://nas.example/suwayomi/api/v1/manga/42/thumbnail?v=1",
		},
		{
			"https://nas.example/suwayomi/",
			"/suwayomi/api/v1/manga/42/thumbnail",
			"https://nas.example/suwayomi/api/v1/manga/42/thumbnail",
		},
		{
			"https://nas.example/proxy/sub",
			"api/v1/manga/7/chapter/1/page/0",
			"https://nas.example/proxy/sub/api/v1/manga/7/chapter/1/page/0",
		},
		{
			"https://nas.example",
			"/api/v1/manga/42/thumbnail",
			"https://nas.example/api/v1/manga/42/thumbnail",
		},
		{
			"https://nas.example/suwayomi",
			"https://cdn.example/img.jpg",
			"https://cdn.example/img.jpg",
		},
		{
			"https://nas.example/suwayomi",
			"/api/v1/manga/a%2Fb/thumbnail?v=1",
			"https://nas.example/suwayomi/api/v1/manga/a%2Fb/thumbnail?v=1",
		},
		{
			"https://nas.example/my%20proxy",
			"/api/v1/manga/a%2Fb/page/0",
			"https://nas.example/my%20proxy/api/v1/manga/a%2Fb/page/0",
		},
	}
	for _, tc := range cases {
		got, err := resolveRelativeOrPinnedURL(tc.base, tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("resolveRelativeOrPinnedURL(%q, %q) = (%q, %v), want %q", tc.base, tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"//evil.example/a.jpg", "///evil.example/a.jpg"} {
		if got, err := resolveRelativeOrPinnedURL("https://nas.example/suwayomi", bad); err == nil {
			t.Fatalf("resolveRelativeOrPinnedURL(%q) = %q, want error rejecting protocol-relative URL", bad, got)
		}
	}
}

// [S04-F04] ListVirtualPages MUST NOT stall 30s on locked SQLite when backfilling zip_indexes summary.
func TestListVirtualPagesDoesNotStallOnLockedSQLite(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-inst-f04")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 1, "fileName": "001.jpg", "mediaType": "image/jpeg"},
			{"number": 2, "fileName": "002.jpg", "mediaType": "image/jpeg"},
		})
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_f04", Name: "F04Lib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_f04','lib_f04','rma:series:s1','S1','S1',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_f04','s_f04','lib_f04','rma:book:b1','rma:series:s1','01.cbz',100,'b1',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, "b_f04")
	if err != nil {
		t.Fatal(err)
	}
	// Pre-initialize persistent instance_identity_id just as account probe/sync does in production.
	if _, err := store.InstanceIdentityID(ctx); err != nil {
		t.Fatal(err)
	}
	_ = store.DrainSearchFTSDirty(ctx)

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	// Hold external exclusive SQLite write lock while pool has real 30s busy_timeout.
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(store.Path(), "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()

	optCtx := database.WithOptionalCacheWrites(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	start := time.Now()
	pages, err := mgr.ListVirtualPages(optCtx, lib, book)
	elapsed := time.Since(start)
	if err != nil || len(pages) != 2 {
		t.Fatalf("ListVirtualPages under SQLite write lock = (%d pages, %v), want (2, nil)", len(pages), err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ListVirtualPages stalled for %v (>2s) on locked SQLite", elapsed)
	}
}

// [S04-F05] SSE flushes pending debounced sync on EOF, forwards Last-Event-ID on reconnect, and breaks silent hangs via IdleTimeoutReader.
func TestRemoteMASSEFlushesPendingDebounceOnEOFAndForwardsLastEventIDAndIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, cacheMgr := openTestEnv(t)

	var (
		mu              sync.Mutex
		seenLastIDs     []string
		sseCalls        int
		snapshotSyncs   atomic.Int32
		hangReleaseOnce sync.Once
		hangRelease     = make(chan struct{})
	)
	defer hangReleaseOnce.Do(func() { close(hangRelease) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "upstream-inst-f05")
		if strings.HasSuffix(r.URL.Path, "/events") {
			mu.Lock()
			sseCalls++
			callNum := sseCalls
			seenLastIDs = append(seenLastIDs, r.Header.Get("Last-Event-ID"))
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			if callNum == 1 {
				// Emit event with id=42 and immediately close EOF before 150ms debounce fires.
				_, _ = fmt.Fprint(w, "id: 42\nevent: LibraryChanged\ndata: {}\n\n")
				if fl != nil {
					fl.Flush()
				}
				return
			}
			// Call 2+: hang silently after headers to verify IdleTimeoutReader disconnects cleanly.
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-hangRelease:
			case <-r.Context().Done():
			}
			return
		}
		snapshotSyncs.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(maSnapshotResponse{
			FullSnapshot:    true,
			CatalogRevision: 1,
			Cursor:          "cur-1",
			HasMore:         false,
			Series: []maSnapshotSeries{
				{ID: "s1", Name: "S1", Books: []maSnapshotBook{{ID: "b1", Name: "01.cbz", Size: 100}}},
			},
		})
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_f05", Name: "F05Lib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
		WithSSEReadIdleTimeoutForTest(120*time.Millisecond),
	)
	mgr.cfg.sseEventDebounce = 200 * time.Millisecond
	defer mgr.Close()

	// 1. Call 1 returns EOF immediately after emitting id:42 -> MUST flush debounced sync before returning!
	lastID, streamErr := mgr.runRemoteMASSEOnce(ctx, acct.ID, lib, "", false, nil)
	if !errors.Is(streamErr, io.EOF) {
		t.Fatalf("call 1 streamErr = %v, want io.EOF", streamErr)
	}
	if lastID != "42" {
		t.Fatalf("call 1 returned lastEventID = %q, want %q", lastID, "42")
	}
	if snapshotSyncs.Load() != 1 {
		t.Fatalf("pending debounced sync was dropped on EOF: syncs=%d, want 1", snapshotSyncs.Load())
	}

	// 2. Call 2 sends Last-Event-ID: 42 and exits cleanly on idle timeout (~120ms) instead of hanging forever.
	start := time.Now()
	_, idleErr := mgr.runRemoteMASSEOnce(ctx, acct.ID, lib, lastID, false, nil)
	elapsed := time.Since(start)
	if idleErr == nil {
		t.Fatal("expected idle timeout error on silent SSE stream")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("silent SSE stream hung for %v instead of tripping 120ms idle timeout", elapsed)
	}
	mu.Lock()
	gotLastIDs := append([]string(nil), seenLastIDs...)
	mu.Unlock()
	if len(gotLastIDs) < 2 || gotLastIDs[1] != "42" {
		t.Fatalf("reconnect Last-Event-ID headers = %v, want second call to send \"42\"", gotLastIDs)
	}
}

// [S04-F06] & [S04-F07] Replaced book returning pageCount=0 clears stale zip_indexes; persisted cover_revs survive restart without wiping covers.
func TestRemoteCatalogClearsStaleZipIndexAndPersistsCoverRevsAcrossRestart(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://127.0.0.1:1",
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_f0607", Name: "F0607", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	var invalidations atomic.Int32
	hooks := LocalServerHooks{
		OnSeriesCoverChanged: func(libraryID, remoteSeriesID string) {
			invalidations.Add(1)
		},
	}

	mgr1 := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true), WithLocalServerHooks(hooks))
	defer mgr1.Close()

	// 1. Initial sync: book with size=100, pageCount=25; series with CoverRevision="rev-1".
	if _, err := mgr1.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{{
			CID: PrefixRMASeries + "s1", Name: "S1", RelativePath: "F0607/S1", CoverRevision: "rev-1",
			Books: []desiredRemoteBook{{
				FileID: PrefixRMABook + "b1", ParentCID: PrefixRMASeries + "s1",
				Name: "01.cbz", Size: 100, PickCode: "b1", SHA1: "sha-v1", NumberSort: 1, PageCount: 25,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	var bookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, lib.ID).Scan(&bookID); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, bookID).Scan(&pages); err != nil || pages != 25 {
		t.Fatalf("initial zip_indexes page_count = %d (err=%v), want 25", pages, err)
	}

	// 2. Simulate full server restart with a brand-new Manager (empty in-memory seriesCoverRevs).
	//    Re-syncing unchanged CoverRevision="rev-1" MUST produce 0 cover invalidations!
	//    Same-version book with pageCount=0 MUST preserve downstream zip_indexes!
	mgr2 := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true), WithLocalServerHooks(hooks))
	defer mgr2.Close()

	if _, err := mgr2.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{{
			CID: PrefixRMASeries + "s1", Name: "S1", RelativePath: "F0607/S1", CoverRevision: "rev-1",
			Books: []desiredRemoteBook{{
				FileID: PrefixRMABook + "b1", ParentCID: PrefixRMASeries + "s1",
				Name: "01.cbz", Size: 100, PickCode: "b1", SHA1: "sha-v1", NumberSort: 1, PageCount: 0,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if invalidations.Load() != 0 {
		t.Fatalf("restart sync wiped cached virtual covers despite unchanged CoverRevision: invalidations=%d", invalidations.Load())
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, bookID).Scan(&pages); err != nil || pages != 25 {
		t.Fatalf("same-version book lost zip_indexes: pages=%d err=%v", pages, err)
	}

	// 3. Upstream replaces book archive (size=200, sha-v2, cold pageCount=0) and updates CoverRevision="rev-2"
	//    on a THIRD restarted Manager -> stale zip_indexes MUST be deleted AND cover invalidated exactly once!
	mgr3 := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true), WithLocalServerHooks(hooks))
	defer mgr3.Close()

	if _, err := mgr3.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{{
			CID: PrefixRMASeries + "s1", Name: "S1", RelativePath: "F0607/S1", CoverRevision: "rev-2",
			Books: []desiredRemoteBook{{
				FileID: PrefixRMABook + "b1", ParentCID: PrefixRMASeries + "s1",
				Name: "01.cbz", Size: 200, PickCode: "b1", SHA1: "sha-v2", NumberSort: 1, PageCount: 0,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, bookID).Scan(&pages); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("replaced cold book kept stale zip_indexes: pages=%d err=%v, want sql.ErrNoRows", pages, err)
	}
	if invalidations.Load() != 1 {
		t.Fatalf("expected exactly 1 cover invalidation when CoverRevision changed across restart, got %d", invalidations.Load())
	}
}

// [A-P1-1] Cross-series book move in commitRemoteCatalog MUST migrate book-scoped child series_id
// references so deleting S_old (same batch or next batch) never cascades away surviving book state.
func TestRemoteCatalogCrossSeriesMovePreservesBookProgressAndPasswordBinding(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://127.0.0.1:1",
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_move_state", Name: "MoveStateLib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	bookMove := desiredRemoteBook{
		FileID: PrefixRMABook + "bk-survive", ParentCID: PrefixRMASeries + "s_old",
		Name: "01.cbz", Size: 500, PickCode: "bk-survive", SHA1: "sha-s1", NumberSort: 1, PageCount: 10,
	}
	bookKeep := desiredRemoteBook{
		FileID: PrefixRMABook + "bk-stay", ParentCID: PrefixRMASeries + "s_new",
		Name: "02.cbz", Size: 600, PickCode: "bk-stay", SHA1: "sha-s2", NumberSort: 2, PageCount: 12,
	}

	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s_old", Name: "Old Series", RelativePath: "MoveStateLib/Old", Books: []desiredRemoteBook{bookMove}},
			{CID: PrefixRMASeries + "s_new", Name: "New Series", RelativePath: "MoveStateLib/New", Books: []desiredRemoteBook{bookKeep}},
		},
	}); err != nil {
		t.Fatalf("initial commit: %v", err)
	}

	var bookID, sOldID, sNewID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id, series_id FROM books WHERE library_id=? AND file_id=?`, lib.ID, bookMove.FileID).Scan(&bookID, &sOldID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid=?`, lib.ID, PrefixRMASeries+"s_new").Scan(&sNewID); err != nil {
		t.Fatal(err)
	}

	bookRow, err := store.BookByID(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Attach read progress (completed), page progress, tombstone for another user, download stats, and password binding.
	completed := true
	page := 10
	if err := store.UpdateBookReadProgress(ctx, bookRow, &completed, &page); err != nil {
		t.Fatalf("UpdateBookReadProgress: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
VALUES('admin',?,?,5,8,10,?);
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
VALUES('user2',?,?,?);
INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
VALUES(?,?,1024,1000,1,?);`,
		bookID, sOldID, now, bookID, sOldID, now, bookID, sOldID, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveArchivePasswordBinding(ctx, bookRow, "secret-pass"); err != nil {
		t.Fatalf("SaveArchivePasswordBinding: %v", err)
	}

	// 1. Move bookMove from s_old -> s_new AND delete s_old in the SAME FullSnapshot batch.
	movedToNew := bookMove
	movedToNew.ParentCID = PrefixRMASeries + "s_new"
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s_new", Name: "New Series", RelativePath: "MoveStateLib/New", Books: []desiredRemoteBook{bookKeep, movedToNew}},
		},
	}); err != nil {
		t.Fatalf("same-batch move+delete commit: %v", err)
	}

	assertChildSeries := func(wantSeriesID, wantParentCID string) {
		t.Helper()
		for _, table := range []string{"book_read_progress", "book_page_progress", "book_read_progress_tombstones", "book_download_stats"} {
			var gotSeriesID string
			if err := store.DB().QueryRowContext(ctx, `SELECT series_id FROM `+table+` WHERE book_id=?`, bookID).Scan(&gotSeriesID); err != nil || gotSeriesID != wantSeriesID {
				t.Fatalf("%s series_id = %q (err=%v), want %q", table, gotSeriesID, err, wantSeriesID)
			}
		}
		var apbSeriesID, apbParentCID string
		if err := store.DB().QueryRowContext(ctx, `SELECT series_id, parent_cid FROM archive_password_bindings WHERE book_id=?`, bookID).Scan(&apbSeriesID, &apbParentCID); err != nil || apbSeriesID != wantSeriesID || apbParentCID != wantParentCID {
			t.Fatalf("archive_password_bindings = (%q, %q, err=%v), want (%q, %q)", apbSeriesID, apbParentCID, err, wantSeriesID, wantParentCID)
		}
	}
	assertChildSeries(sNewID, PrefixRMASeries+"s_new")

	// Verify read-status filter on S_new accurately reflects IN_PROGRESS (1 read of 2 books).
	inProg, total, err := store.SeriesPage(ctx, database.SeriesQuery{
		LibraryIDs: []string{lib.ID},
		ReadStatus: []string{"IN_PROGRESS"},
		Size:       10,
	})
	if err != nil || total != 1 || len(inProg) != 1 || inProg[0].ID != sNewID {
		t.Fatalf("SeriesPage(IN_PROGRESS) = (%+v, total=%d, err=%v), want [%s]", inProg, total, err, sNewID)
	}

	// 2. Next-batch deletion: move bookMove from s_new -> s_third in incremental mode, then delete s_new in a follow-up batch.
	movedToThird := bookMove
	movedToThird.ParentCID = PrefixRMASeries + "s_third"
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: false,
		Series: []desiredRemoteSeries{
			{CID: PrefixRMASeries + "s_new", Name: "New Series", RelativePath: "MoveStateLib/New", Books: []desiredRemoteBook{bookKeep}},
			{CID: PrefixRMASeries + "s_third", Name: "Third Series", RelativePath: "MoveStateLib/Third", Books: []desiredRemoteBook{movedToThird}},
		},
	}); err != nil {
		t.Fatalf("incremental move s_new -> s_third: %v", err)
	}
	var sThirdID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid=?`, lib.ID, PrefixRMASeries+"s_third").Scan(&sThirdID); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot:      false,
		DeletedSeriesCIDs: []string{PrefixRMASeries + "s_new"},
	}); err != nil {
		t.Fatalf("follow-up delete s_new: %v", err)
	}
	assertChildSeries(sThirdID, PrefixRMASeries+"s_third")

	// s_third has only bookMove (completed) -> ReadStatus READ filter MUST return s_third!
	readList, readTotal, err := store.SeriesPage(ctx, database.SeriesQuery{
		LibraryIDs: []string{lib.ID},
		ReadStatus: []string{"READ"},
		Size:       10,
	})
	if err != nil || readTotal != 1 || len(readList) != 1 || readList[0].ID != sThirdID {
		t.Fatalf("SeriesPage(READ) = (%+v, total=%d, err=%v), want [%s]", readList, readTotal, err, sThirdID)
	}
}

// [A-P1-2] upsertRemoteSeriesMetadataTx MUST preserve is_nsfw=1 whenever any child book carries bgm_is_nsfw=1.
func TestUpsertRemoteSeriesMetadataPreservesNSFWForR18ChildBook(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://127.0.0.1:1",
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "k", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_remote_nsfw", Name: "RemoteNSFW", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + acct.ID + ":t1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	book := desiredRemoteBook{
		FileID: PrefixRMABook + "bk-r18", ParentCID: PrefixRMASeries + "s-r18",
		Name: "01.cbz", Size: 500, PickCode: "bk-r18", SHA1: "sha-r18", NumberSort: 1, PageCount: 10,
	}
	if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
		FullSnapshot: true,
		Series: []desiredRemoteSeries{{
			CID: PrefixRMASeries + "s-r18", Name: "Remote R18 Series", RelativePath: "RemoteNSFW/S",
			Books: []desiredRemoteBook{book},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	var seriesID, bookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id, series_id FROM books WHERE library_id=?`, lib.ID).Scan(&bookID, &seriesID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES(?,77181,1,'auto',?)`, bookID, now); err != nil {
		t.Fatal(err)
	}

	// Upstream pushes IsNSFW=false on both initial metadata insert and subsequent update.
	for _, title := range []string{"Upstream Safe v1", "Upstream Safe v2"} {
		if _, err := mgr.commitRemoteCatalog(ctx, lib, remoteCatalogBatch{
			FullSnapshot: true,
			Series: []desiredRemoteSeries{{
				CID: PrefixRMASeries + "s-r18", Name: "Remote R18 Series", RelativePath: "RemoteNSFW/S",
				Metadata: desiredRemoteMetadata{HasMetadata: true, Title: title, IsNSFW: false},
				Books:    []desiredRemoteBook{book},
			}},
		}); err != nil {
			t.Fatalf("commit %q: %v", title, err)
		}
		var isNSFW int
		if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, seriesID).Scan(&isNSFW); err != nil || isNSFW != 1 {
			t.Fatalf("after %q: series_metadata.is_nsfw = %d (err=%v), want 1 (child book has bgm_is_nsfw=1)", title, isNSFW, err)
		}
	}
}
