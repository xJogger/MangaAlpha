package remotemount

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
)

func TestRemoteCatalogDeleteRetainsUserRecordsAndDrainsFTS(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	// Delay background FTS worker so ONLY synchronous FinalizeRemoteCatalogCommit -> DrainSearchFTSDirty drains search_fts_dirty.
	var cleanedCoversMu sync.Mutex
	var cleanedCovers []string
	store.SetImportedCoverCleanup(func(_ context.Context, refs []string) {
		cleanedCoversMu.Lock()
		cleanedCovers = append(cleanedCovers, refs...)
		cleanedCoversMu.Unlock()
	})

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, nil)
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "Main", Default: true})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 101, CategoryIDs: []int{1}, Title: "Retainable Suwayomi Saga", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 1001, Name: "Ch.001", ChapterNumber: 1, Scanlator: "ScanA", SourceOrder: 1, PageCount: 12},
			{ID: 1002, Name: "Ch.002", ChapterNumber: 2, Scanlator: "ScanA", SourceOrder: 2, PageCount: 14},
		},
	})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 102, CategoryIDs: []int{1}, Title: "Blank Ephemeral Manga", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 2001, Name: "Ch.001", ChapterNumber: 1, SourceOrder: 1, PageCount: 10},
		},
	})

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "SuwRetain", Kind: database.RemoteAccountKindSuwayomi, BaseURL: mockSuw.URL(), AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_suw_ret", Name: "SuwRetain", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acct.ID + ":all", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	// Virtual libraries cannot join Union libraries.
	if _, _, err := store.CreateUnionLibrary(ctx, "SuwUnion", true, []string{lib.ID}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(suwayomi) = %v, want ErrUnionVirtualMember", err)
	}
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
	)
	defer mgr.Close()

	// 1. Initial sync -> FTS drained synchronously.
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("initial SyncLibrary: %v", err)
	}
	var dirtyCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirtyCount); err != nil || dirtyCount != 0 {
		t.Fatalf("search_fts_dirty after SyncLibrary = %d (err=%v), want 0", dirtyCount, err)
	}
	foundSeries, _, err := store.SeriesPage(ctx, database.SeriesQuery{Search: "Retainable", Unpaged: true})
	if err != nil || len(foundSeries) == 0 {
		t.Fatalf("FTS search immediately after SyncLibrary failed: len=%d err=%v", len(foundSeries), err)
	}

	// 2. Attach user reading progress on size=0 Suwayomi chapter Ch.001 + manual series metadata + imported covers.
	var s101ID, s102ID, b1001ID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid=?`, lib.ID, PrefixSuwayomiSeries+"101").Scan(&s101ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid=?`, lib.ID, PrefixSuwayomiSeries+"102").Scan(&s102ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, PrefixSuwayomiBook+"1001").Scan(&b1001ID); err != nil {
		t.Fatal(err)
	}
	b1001, err := store.BookByID(ctx, b1001ID)
	if err != nil {
		t.Fatal(err)
	}
	completedTrue := true
	pageNine := 9
	if err := store.UpdateBookReadProgress(ctx, b1001, &completedTrue, &pageNine); err != nil {
		t.Fatalf("UpdateBookReadProgress: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
UPDATE series_metadata SET title='My Manual Suwayomi Title', title_lock=1, match_origin='manual', updated_at=? WHERE series_id=?`,
		now, s101ID); err != nil {
		t.Fatal(err)
	}
	protectedCover := strings.Repeat("a", 64) + ".jpg"
	unreferencedCover := strings.Repeat("b", 64) + ".jpg"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_cover_candidates(series_id,source_id,cover_kind,cover_ref,updated_at)
VALUES(?,'manual','imported_file',?,?),
      (?,'auto_src','imported_file',?,?)`,
		s101ID, protectedCover, now,
		s102ID, unreferencedCover, now); err != nil {
		t.Fatal(err)
	}

	// 3. Remove manga 101 and manga 102 from upstream (keeping a third manga so empty-catalog guard isn't triggered).
	mockSuw.SetMangaInLibrary(101, false)
	mockSuw.SetMangaInLibrary(102, false)
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 103, CategoryIDs: []int{1}, Title: "Surviving Anchor Manga", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{{ID: 3001, Name: "Ch.001", ChapterNumber: 1, SourceOrder: 1, PageCount: 5}},
	})
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("sync after upstream removal: %v", err)
	}

	// Retained records MUST contain series 101 (manual title) and book 1001 (progress on size=0 chapter),
	// protect protectedCover, and pass ONLY unreferencedCover to importedCoverCleanup!
	retList, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatalf("ListRetainedRecords: %v", err)
	}
	if retList.Total < 2 {
		t.Fatalf("expected >= 2 retained user records (series + size=0 chapter), got %d (%+v)", retList.Total, retList.Items)
	}
	cleanedCoversMu.Lock()
	cleanedCopy := slices.Clone(cleanedCovers)
	cleanedCoversMu.Unlock()
	if slices.Contains(cleanedCopy, protectedCover) {
		t.Fatalf("protected imported cover %q must NOT be passed to cleanup: %v", protectedCover, cleanedCopy)
	}
	if !slices.Contains(cleanedCopy, unreferencedCover) {
		t.Fatalf("unreferenced imported cover %q must be passed to cleanup: %v", unreferencedCover, cleanedCopy)
	}

	// 4. Re-sync manga 101 back -> restore retained records -> progress & manual title restored on size=0 chapter!
	mockSuw.SetMangaInLibrary(101, true)
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("re-sync manga 101: %v", err)
	}

	var restoredSeriesID, restoredBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND name='Retainable Suwayomi Saga'`, lib.ID).Scan(&restoredSeriesID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE series_id=? AND name='[ScanA] Ch.001.cbz'`, restoredSeriesID).Scan(&restoredBookID); err != nil {
		t.Fatal(err)
	}

	var retSeriesRecID, retBookRecID string
	for _, r := range retList.Items {
		if r.Record.RecordKind == database.RetainedKindSeries {
			retSeriesRecID = r.Record.ID
		}
		if r.Record.RecordKind == database.RetainedKindBook {
			retBookRecID = r.Record.ID
		}
	}
	if retSeriesRecID == "" || retBookRecID == "" {
		t.Fatalf("missing retained series/book record IDs in %+v", retList.Items)
	}
	batchRes, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if batchRes.RestoredCount < 2 {
		t.Fatalf("RestoreMatchedRetainedRecords restored=%d, want >= 2 (%+v)", batchRes.RestoredCount, batchRes)
	}

	var restoredTitle string
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM series_metadata WHERE series_id=?`, restoredSeriesID).Scan(&restoredTitle); err != nil || restoredTitle != "My Manual Suwayomi Title" {
		t.Fatalf("restored manual series title = %q (err=%v), want 'My Manual Suwayomi Title'", restoredTitle, err)
	}
	prog, ok, err := store.BookReadProgress(ctx, restoredBookID)
	if err != nil || !ok || !prog.Completed || prog.Page == nil || *prog.Page != 9 {
		t.Fatalf("restored size=0 chapter progress = (%+v, ok=%v, err=%v), want completed page=9", prog, ok, err)
	}
}

func TestManagerStartRefreshCloseRaceStress(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "race-up-inst")
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				_, _ = io.WriteString(w, ": hi\n\n")
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer up.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "RaceMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: up.URL,
		AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_race_ma", Name: "RaceMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + acct.ID + ":L1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	for iter := range 12 {
		mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
			WithAllowLoopbackForTest(true),
			WithStartupDelay(0),
		)
		var wg sync.WaitGroup
		for g := range 6 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				switch id % 2 {
				case 0:
					mgr.Start(ctx)
				case 1:
					mgr.RefreshWatchers()
				}
			}(g)
		}
		if err := mgr.Close(); err != nil {
			t.Fatalf("iter %d Close: %v", iter, err)
		}
		wg.Wait()
	}
}

func TestSuwayomiGraphQLPartialErrorsNeverSwallowed(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	var mode atomic.Int32 // 0=ok initial, 1=fetchChapterPages error+data, 2=mangas partial data+error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var gql suwayomiGraphQLRequest
		_ = json.NewDecoder(r.Body).Decode(&gql)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(gql.Query, "fetchChapterPages") && mode.Load() == 1 {
			_, _ = io.WriteString(w, `{"data":{"fetchChapterPages":null},"errors":[{"message":"HTTP 503 source unavailable"}]}`)
			return
		}
		if strings.Contains(gql.Query, "mangas(") {
			if mode.Load() == 2 {
				_, _ = io.WriteString(w, `{"data":{"mangas":{"nodes":[]}},"errors":[{"message":"partial backend timeout"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"mangas":{"nodes":[{"id":50,"title":"Kept Manga","inLibrary":true,"chapters":{"nodes":[{"id":501,"name":"Ch.1","chapterNumber":1,"sourceOrder":1,"pageCount":0}]}}]}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"lastUpdateTimestamp":{"timestamp":100}}}`)
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "ErrSuw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: srv.URL, AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_suw_gql_err", Name: "ErrSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acct.ID + ":all", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	// Seed 1 series + 1 chapter cleanly.
	counts, err := mgr.SyncLibrary(ctx, lib)
	if err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("initial sync = %+v err=%v", counts, err)
	}

	// 1. fetchChapterPages returning non-empty data shell + errors MUST fail with ErrTransientUpstream (not 0 pages!).
	mode.Store(1)
	var bookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, lib.ID).Scan(&bookID); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	if pages, err := mgr.ListVirtualPages(ctx, lib, book); !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("ListVirtualPages(partial GraphQL error) = (pages=%+v, err=%v), want ErrTransientUpstream", pages, err)
	}

	// 2. mangas catalog sync returning partial data + errors MUST abort sync and preserve existing local catalog!
	mode.Store(2)
	if _, err := mgr.SyncLibrary(ctx, lib); !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("SyncLibrary(partial GraphQL error) err=%v, want ErrTransientUpstream", err)
	}
	afterCounts, err := mgr.currentLibraryCounts(ctx, lib.ID)
	if err != nil || afterCounts.Series != 1 || afterCounts.Books != 1 {
		t.Fatalf("local catalog mutated after GraphQL error: %+v err=%v", afterCounts, err)
	}
}

func TestRemoteMASyncAutoRestartsOnSnapshotRevisionDrift(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	var pageCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "drift-up-inst")
		w.Header().Set("Content-Type", "application/json")
		cursor := r.URL.Query().Get("cursor")
		n := pageCalls.Add(1)
		switch n {
		case 1:
			// Page 1 at rev:10
			c1 := "cid:" + base64.RawURLEncoding.EncodeToString([]byte("S1")) + ":rev:10"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId": "drift-up-inst", "libraryId": "L1", "libraryName": "DriftLib",
				"cursor": "rev:10", "nextCursor": c1, "catalogRevision": 10,
				"fullSnapshot": true, "hasMore": true,
				"series": []map[string]any{
					{"id": "S1", "name": "Deleted Mid-Sync", "relativePath": "DriftLib/S1", "books": []map[string]any{{"id": "B1", "name": "01.cbz", "size": 100}}},
				},
			})
		case 2:
			// Upstream mutated to rev:11 mid-pagination -> signals cursorReset:true with fresh page 1!
			if !strings.HasPrefix(cursor, "cid:") {
				t.Errorf("expected cid cursor on call 2, got %q", cursor)
			}
			c2 := "cid:" + base64.RawURLEncoding.EncodeToString([]byte("S2")) + ":rev:11"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId": "drift-up-inst", "libraryId": "L1", "libraryName": "DriftLib",
				"cursor": "rev:11", "nextCursor": c2, "catalogRevision": 11,
				"fullSnapshot": true, "cursorReset": true, "hasMore": true,
				"series": []map[string]any{
					{"id": "S2", "name": "Surviving Two", "relativePath": "DriftLib/S2", "books": []map[string]any{{"id": "B2", "name": "01.cbz", "size": 100}}},
				},
			})
		default:
			// Page 2 of rev:11
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId": "drift-up-inst", "libraryId": "L1", "libraryName": "DriftLib",
				"cursor": "rev:11", "catalogRevision": 11,
				"fullSnapshot": true, "hasMore": false,
				"series": []map[string]any{
					{"id": "S3", "name": "Surviving Three", "relativePath": "DriftLib/S3", "books": []map[string]any{{"id": "B3", "name": "01.cbz", "size": 100}}},
				},
			})
		}
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "DriftMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL, AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_drift_ma", Name: "DriftMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + acct.ID + ":L1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	counts, err := mgr.SyncLibrary(ctx, lib)
	if err != nil {
		t.Fatalf("SyncLibrary(revision drift): %v", err)
	}
	if counts.Series != 2 || counts.Books != 2 {
		t.Fatalf("expected clean rev:11 state (2 series S2+S3, S1 discarded), got %+v", counts)
	}
	reloaded, err := store.LibraryBasic(ctx, lib.ID)
	if err != nil || reloaded.RemoteSyncCursor != "rev:11" {
		t.Fatalf("expected cursor rev:11, got %q err=%v", reloaded.RemoteSyncCursor, err)
	}
}

func TestReconcileWatchersReconnectsSSEOnAccountEditAndEvictsRuntime(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	oldConnected := make(chan struct{}, 1)
	oldDisconnected := make(chan struct{}, 1)
	newConnected := make(chan string, 1)

	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "old-up-inst")
		w.Header().Set("Content-Type", "text/event-stream")
		if fl, ok := w.(http.Flusher); ok {
			_, _ = io.WriteString(w, ": old\n\n")
			fl.Flush()
		}
		select {
		case oldConnected <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		select {
		case oldDisconnected <- struct{}{}:
		default:
		}
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "new-up-inst")
		w.Header().Set("Content-Type", "text/event-stream")
		if fl, ok := w.(http.Flusher); ok {
			_, _ = io.WriteString(w, ": new\n\n")
			fl.Flush()
		}
		select {
		case newConnected <- r.Header.Get("X-API-Key"):
		default:
		}
		<-r.Context().Done()
	}))
	defer newSrv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "EditableMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: oldSrv.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "old-key",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_edit_sse", Name: "EditSSE", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + acct.ID + ":L1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
		WithStartupDelay(5*time.Millisecond),
	)
	defer mgr.Close()
	mgr.Start(ctx)

	select {
	case <-oldConnected:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial SSE connection")
	}

	// Update account BaseURL and rotate API key, then trigger RefreshWatchers().
	if _, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		ID: acct.ID, Name: "EditableMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: newSrv.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "rotated-key-v2",
	}, false); err != nil {
		t.Fatal(err)
	}
	mgr.RefreshWatchers()

	select {
	case <-oldDisconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("old SSE connection was not canceled after account edit")
	}
	select {
	case gotKey := <-newConnected:
		if gotKey != "rotated-key-v2" {
			t.Fatalf("new SSE connection sent X-API-Key=%q, want rotated-key-v2", gotKey)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("new SSE connection did not connect after account edit")
	}

	// Disable library -> RefreshWatchers must evict runtime from m.runtimes.
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_edit_sse'`); err != nil {
		t.Fatal(err)
	}
	mgr.RefreshWatchers()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mgr.rtMu.Lock()
		_, stillCached := mgr.runtimes[acct.ID]
		mgr.rtMu.Unlock()
		if !stillCached {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("stale runtime was not evicted after all enabled libraries were removed")
}

func TestRemoteMAPreserveLocalScrapeAndBookMetadataTitleAndRangeSetting(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "UP1", Name: "Upstream", ProviderType: "local"})
	mockMA.AddSeries("UP1", remotemountmock.MASeries{
		ID: "SER1", Name: "Manga One", RelativePath: "Upstream/Manga One",
		Metadata: &remotemountmock.MASeriesMetadata{Title: "Upstream Title V1", BgmSubjectID: 1001},
		Books: []remotemountmock.MABook{
			{ID: "BK1", Name: "Vol 01.cbz", Title: "上游精修卷一", Size: 1000, NumberSort: 1, PageCount: 10},
			{ID: "BK2", Name: "Vol 02.cbz", Title: "上游精修卷二", Size: 1000, NumberSort: 2, PageCount: 10},
			{ID: "BK3", Name: "Vol 03.cbz", Title: "Vol 03", Size: 1000, NumberSort: 3, PageCount: 10},
		},
	})

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MetaMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: mockMA.URL(), AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_meta_ma", Name: "MetaMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "UP1", RootCID: "remotema:" + acct.ID + ":UP1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	// Verify rangeCacheMaxBytes reads "range_cache_max_bytes" in bytes.
	if err := store.SetSetting(ctx, "range_cache_max_bytes", "123456789"); err != nil {
		t.Fatal(err)
	}
	if got := mgr.rangeCacheMaxBytes(ctx); got != 123456789 {
		t.Fatalf("rangeCacheMaxBytes = %d, want 123456789", got)
	}

	// 1. Initial sync writes custom book_metadata.title for BK1 & BK2 (and skips redundant BK3).
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("initial SyncLibrary: %v", err)
	}
	var serID, bk1ID, bk2ID, bk3ID string
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, lib.ID).Scan(&serID)
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, PrefixRMABook+"BK1").Scan(&bk1ID)
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, PrefixRMABook+"BK2").Scan(&bk2ID)
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, PrefixRMABook+"BK3").Scan(&bk3ID)

	var t1, t2 string
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM book_metadata WHERE book_id=?`, bk1ID).Scan(&t1); err != nil || t1 != "上游精修卷一" {
		t.Fatalf("BK1 book_metadata.title = %q (err=%v), want 上游精修卷一", t1, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM book_metadata WHERE book_id=?`, bk2ID).Scan(&t2); err != nil || t2 != "上游精修卷二" {
		t.Fatalf("BK2 book_metadata.title = %q (err=%v), want 上游精修卷二", t2, err)
	}
	var bk3Exists int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_metadata WHERE book_id=?`, bk3ID).Scan(&bk3Exists)
	if bk3Exists != 0 {
		t.Fatalf("BK3 with default title should not create redundant book_metadata row, count=%d", bk3Exists)
	}

	// Lock BK1 title and set BK2 match_origin='manual'; simulate local scrape on series.
	if _, err := store.DB().ExecContext(ctx, `UPDATE book_metadata SET title='本地锁定卷一', title_lock=1 WHERE book_id=?`, bk1ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE book_metadata SET title='本地手动卷二', match_origin='manual' WHERE book_id=?`, bk2ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET title='Local Scraped', scrape_status='matched', bgm_subject_id=9999 WHERE series_id=?`, serID); err != nil {
		t.Fatal(err)
	}

	// 2. Without custom library_metadata_sources -> PreserveLocalScrape=false (mirrors upstream series title),
	//    while BK1 title_lock=1 and BK2 match_origin='manual' stay protected!
	mockMA.AddSeries("UP1", remotemountmock.MASeries{
		ID: "SER1", Name: "Manga One", RelativePath: "Upstream/Manga One",
		Metadata: &remotemountmock.MASeriesMetadata{Title: "Upstream Title V2", BgmSubjectID: 2002},
		Books: []remotemountmock.MABook{
			{ID: "BK1", Name: "Vol 01.cbz", Title: "上游改名卷一", Size: 1000, NumberSort: 1, PageCount: 10},
			{ID: "BK2", Name: "Vol 02.cbz", Title: "上游改名卷二", Size: 1000, NumberSort: 2, PageCount: 10},
			{ID: "BK3", Name: "Vol 03.cbz", Title: "上游新增卷三标题", Size: 1000, NumberSort: 3, PageCount: 10},
		},
	})
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("second SyncLibrary: %v", err)
	}
	var serTitle string
	_ = store.DB().QueryRowContext(ctx, `SELECT title FROM series_metadata WHERE series_id=?`, serID).Scan(&serTitle)
	if serTitle != "Upstream Title V2" {
		t.Fatalf("remote_ma without custom chain should mirror upstream title, got %q", serTitle)
	}
	_ = store.DB().QueryRowContext(ctx, `SELECT title FROM book_metadata WHERE book_id=?`, bk1ID).Scan(&t1)
	_ = store.DB().QueryRowContext(ctx, `SELECT title FROM book_metadata WHERE book_id=?`, bk2ID).Scan(&t2)
	var t3 string
	_ = store.DB().QueryRowContext(ctx, `SELECT title FROM book_metadata WHERE book_id=?`, bk3ID).Scan(&t3)
	if t1 != "本地锁定卷一" || t2 != "本地手动卷二" || t3 != "上游新增卷三标题" {
		t.Fatalf("book titles after sync2 = (%q, %q, %q), want (本地锁定卷一, 本地手动卷二, 上游新增卷三标题)", t1, t2, t3)
	}

	// 3. Configure custom library_metadata_sources -> PreserveLocalScrape=true protects local scraped series!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO library_metadata_sources(library_id,source_id,priority,enabled) VALUES(?,'bangumi',1,1)`,
		lib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET title='Protected Local Scrape', scrape_status='matched', bgm_subject_id=8888 WHERE series_id=?`, serID); err != nil {
		t.Fatal(err)
	}
	mockMA.AddSeries("UP1", remotemountmock.MASeries{
		ID: "SER1", Name: "Manga One", RelativePath: "Upstream/Manga One",
		Metadata: &remotemountmock.MASeriesMetadata{Title: "Upstream Title V3", BgmSubjectID: 3003},
		Books: []remotemountmock.MABook{
			{ID: "BK1", Name: "Vol 01.cbz", Title: "上游改名卷一", Size: 1000, NumberSort: 1, PageCount: 10},
			{ID: "BK2", Name: "Vol 02.cbz", Title: "上游改名卷二", Size: 1000, NumberSort: 2, PageCount: 10},
			{ID: "BK3", Name: "Vol 03.cbz", Title: "上游新增卷三标题", Size: 1000, NumberSort: 3, PageCount: 10},
		},
	})
	if _, err := mgr.SyncLibrary(ctx, lib); err != nil {
		t.Fatalf("third SyncLibrary (custom chain): %v", err)
	}
	var bgmID int64
	_ = store.DB().QueryRowContext(ctx, `SELECT title, bgm_subject_id FROM series_metadata WHERE series_id=?`, serID).Scan(&serTitle, &bgmID)
	if serTitle != "Protected Local Scrape" || bgmID != 8888 {
		t.Fatalf("remote_ma WITH custom chain failed to preserve local scrape: title=%q bgm=%d", serTitle, bgmID)
	}
}

func TestSingleflightDoChanIsolatesCallerCancellation(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	validPNG := remotemountmock.MakeValidPNG(16, 16, 7)
	reqStarted := make(chan struct{})
	releaseResp := make(chan struct{})
	var pageHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderMAInstanceID, "sf-up-inst")
		if strings.Contains(r.URL.Path, "/pages/1") {
			if pageHits.Add(1) == 1 {
				close(reqStarted)
				<-releaseResp
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "SFMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: srv.URL, AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_sf_ma", Name: "SFMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + acct.ID + ":L1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	book := database.Book{ID: "bk_sf_1", LibraryID: lib.ID, FileID: PrefixRMABook + "BK1", Name: "01.cbz", Size: 100}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	// Caller 1 starts the in-flight singleflight fetch, Caller 2 joins it, Caller 1 cancels ->
	// Caller 1 gets context.Canceled while Caller 2 still receives the valid PNG!
	ctx1, cancel1 := context.WithCancel(ctx)
	err1Ch := make(chan error, 1)
	go func() {
		_, err := mgr.ReadVirtualPage(ctx1, lib, book, 1)
		err1Ch <- err
	}()
	<-reqStarted

	type res2 struct {
		data VirtualPageData
		err  error
	}
	res2Ch := make(chan res2, 1)
	go func() {
		d, err := mgr.ReadVirtualPage(ctx, lib, book, 1)
		res2Ch <- res2{data: d, err: err}
	}()
	time.Sleep(30 * time.Millisecond)

	cancel1()
	if err1 := <-err1Ch; !errors.Is(err1, context.Canceled) {
		t.Fatalf("caller 1 expected context.Canceled, got %v", err1)
	}
	close(releaseResp)

	got2 := <-res2Ch
	if got2.err != nil || !bytes.Equal(got2.data.Data, validPNG) {
		t.Fatalf("caller 2 must survive caller 1 cancellation: err=%v len=%d", got2.err, len(got2.data.Data))
	}
	if pageHits.Load() != 1 {
		t.Fatalf("expected 1 singleflight upstream page request, got %d", pageHits.Load())
	}

	// Out-of-bounds page 99 -> upstream 404 -> wraps ErrRemoteNotFound and sql.ErrNoRows.
	if _, err := mgr.ReadVirtualPage(ctx, lib, book, 99); !errors.Is(err, ErrRemoteNotFound) || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ReadVirtualPage(404) = %v, want wrapping ErrRemoteNotFound & sql.ErrNoRows", err)
	}
}

func TestRemoteCatalogZipSummaryOnlyUpdateBumpsProgressAndSyncsUnion(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	mockMA.SetAPIKey("zip-only-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "lib-z", Name: "ZipOnly", ProviderType: "local"})
	fixedTime := "2026-02-03T04:05:06Z"
	mockMA.AddSeries("lib-z", remotemountmock.MASeries{
		ID:            "ser-z-1",
		Name:          "ZipSummarySeries",
		RelativePath:  "ZipOnly/ZipSummarySeries",
		CoverRevision: "rev-z-fixed",
		UpdatedAt:     fixedTime,
		Books: []remotemountmock.MABook{
			{
				ID:             "bk-z-1",
				Name:           "Vol01.cbz",
				Title:          "Vol01",
				Size:           2048,
				SHA1:           "sha-z-1",
				NumberSort:     1,
				PageCount:      0,
				FileCreatedAt:  fixedTime,
				FileModifiedAt: fixedTime,
				UpdatedAt:      fixedTime,
			},
		},
	})

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MAZip", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: mockMA.URL(),
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "zip-only-key", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	rmaLib := database.Library{
		ID: "lib_rma_zip", Name: "RMAZip", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: "lib-z", RootCID: "remotema:" + acct.ID + ":lib-z", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, rmaLib); err != nil {
		t.Fatal(err)
	}
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
	)
	defer mgr.Close()

	// 1. Initial sync: page_count=0 -> book unindexed in zip_indexes.
	if counts, err := mgr.SyncLibrary(ctx, rmaLib); err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("initial sync = %+v err=%v", counts, err)
	}
	var memberBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, rmaLib.ID).Scan(&memberBookID); err != nil {
		t.Fatal(err)
	}
	var cntMember int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, memberBookID).Scan(&cntMember)
	if cntMember != 0 {
		t.Fatalf("expected 0 zip_indexes rows initially, got member=%d", cntMember)
	}

	// Capture shelf_revision right before the page_count-only update.
	var catBefore, progBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress FROM shelf_revision WHERE id=1`).Scan(&catBefore, &progBefore); err != nil {
		t.Fatal(err)
	}

	// 2. Upstream updates ONLY page_count (0 -> 24); name/size/sha1/mtime/metadata/coverRevision are identical.
	mockMA.AddSeries("lib-z", remotemountmock.MASeries{
		ID:            "ser-z-1",
		Name:          "ZipSummarySeries",
		RelativePath:  "ZipOnly/ZipSummarySeries",
		CoverRevision: "rev-z-fixed",
		UpdatedAt:     fixedTime,
		Books: []remotemountmock.MABook{
			{
				ID:             "bk-z-1",
				Name:           "Vol01.cbz",
				Title:          "Vol01",
				Size:           2048,
				SHA1:           "sha-z-1",
				NumberSort:     1,
				PageCount:      24,
				FileCreatedAt:  fixedTime,
				FileModifiedAt: fixedTime,
				UpdatedAt:      fixedTime,
			},
		},
	})
	if counts, err := mgr.SyncLibrary(ctx, rmaLib); err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("second sync (page_count 0->24) = %+v err=%v", counts, err)
	}

	var catAfter, progAfter int64
	var bulkAfter int
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&catAfter, &progAfter, &bulkAfter); err != nil {
		t.Fatal(err)
	}
	if bulkAfter != 0 {
		t.Fatalf("shelf_revision.bulk_mode = %d, want 0", bulkAfter)
	}
	if catAfter != catBefore {
		t.Fatalf("zip_indexes-only sync must not bump shelf_revision.catalog: %d -> %d", catBefore, catAfter)
	}
	if progAfter <= progBefore {
		t.Fatalf("zip_indexes-only sync must bump shelf_revision.progress: %d -> %d", progBefore, progAfter)
	}

	var memberPages int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, memberBookID).Scan(&memberPages); err != nil || memberPages != 24 {
		t.Fatalf("member zip_indexes.page_count = %d (err=%v), want 24", memberPages, err)
	}

	// 3. Third sync with identical page_count=24 and cleared cursor (forces full diff) MUST NOT bump catalog OR progress!
	if err := store.UpdateLibraryRemoteCursor(ctx, rmaLib.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SyncLibrary(ctx, rmaLib); err != nil {
		t.Fatalf("idempotent third sync: %v", err)
	}
	var catThird, progThird int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress FROM shelf_revision WHERE id=1`).Scan(&catThird, &progThird); err != nil {
		t.Fatal(err)
	}
	if catThird != catAfter || progThird != progAfter {
		t.Fatalf("idempotent re-sync mutated shelf_revision: (%d,%d) -> (%d,%d)", catAfter, progAfter, catThird, progThird)
	}
}

func TestRemoteClientsPreserveContextErrorsAndSanitize(t *testing.T) {
	ctx := t.Context()
	store, cacheMgr := openTestEnv(t)

	// Blocking upstream server that holds requests until client disconnects or test ends.
	unblock := make(chan struct{})
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer blockSrv.Close()
	defer close(unblock)

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
	)
	defer mgr.Close()

	// 1. Unit check wrapRemoteDoError preserves both ErrTransientUpstream and ctx sentinels while sanitizing secrets.
	rawSecretErr := errors.New(`Get "https://up.example.invalid/api?token=SUPER_SECRET_TOK&api_key=MYKEY123" (/Users/alice/private.db): ` + context.Canceled.Error())
	wrappedCancel := wrapRemoteDoError(errors.Join(rawSecretErr, context.Canceled))
	if !errors.Is(wrappedCancel, ErrTransientUpstream) || !errors.Is(wrappedCancel, context.Canceled) {
		t.Fatalf("wrapRemoteDoError(canceled) lost error chain: %v", wrappedCancel)
	}
	if strings.Contains(wrappedCancel.Error(), "SUPER_SECRET_TOK") || strings.Contains(wrappedCancel.Error(), "MYKEY123") || strings.Contains(wrappedCancel.Error(), "/Users/alice") {
		t.Fatalf("wrapRemoteDoError leaked sensitive data: %q", wrappedCancel.Error())
	}

	wrappedDeadline := wrapRemoteDoError(errors.Join(errors.New("timeout token=SECRET999"), context.DeadlineExceeded))
	if !errors.Is(wrappedDeadline, ErrTransientUpstream) || !errors.Is(wrappedDeadline, context.DeadlineExceeded) {
		t.Fatalf("wrapRemoteDoError(deadline) lost error chain: %v", wrappedDeadline)
	}
	if strings.Contains(wrappedDeadline.Error(), "SECRET999") {
		t.Fatalf("wrapRemoteDoError(deadline) leaked secret: %q", wrappedDeadline.Error())
	}

	// 2. Live remote_ma client paths preserve context.Canceled and context.DeadlineExceeded.
	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "BlockMA", Kind: database.RemoteAccountKindMangaAlpha,
		BaseURL: blockSrv.URL, AuthMode: database.RemoteAuthModeAPIKey, Secret: "ma-secret-key", RatePerSecond: 100,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, maRT, err := mgr.loadAccountRuntime(ctx, maAcct.ID)
	if err != nil {
		t.Fatal(err)
	}

	cancelCtx, cancelFn := context.WithCancel(ctx)
	go func() {
		time.Sleep(25 * time.Millisecond)
		cancelFn()
	}()
	if _, err := mgr.maListLibraries(cancelCtx, maAcct, maRT); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("maListLibraries canceled err = %v, want ErrTransientUpstream + context.Canceled", err)
	}

	dlCtx, dlCancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer dlCancel()
	if _, _, err := mgr.maFetchBookPageBytes(dlCtx, maAcct, maRT, "bk-1", 1); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("maFetchBookPageBytes timeout err = %v, want ErrTransientUpstream + context.DeadlineExceeded", err)
	}

	dlCtx2, dlCancel2 := context.WithTimeout(ctx, 30*time.Millisecond)
	defer dlCancel2()
	if _, err := mgr.maFetchCoverBytes(dlCtx2, maAcct, maRT, "series", "ser-1", ""); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("maFetchCoverBytes timeout err = %v, want ErrTransientUpstream + context.DeadlineExceeded", err)
	}

	// 3. Live suwayomi client paths preserve context.Canceled and context.DeadlineExceeded.
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "BlockSuw", Kind: database.RemoteAccountKindSuwayomi,
		BaseURL: blockSrv.URL, AuthMode: database.RemoteAuthModeNone, RatePerSecond: 100,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, suwRT, err := mgr.loadAccountRuntime(ctx, suwAcct.ID)
	if err != nil {
		t.Fatal(err)
	}

	suwCancelCtx, suwCancelFn := context.WithCancel(ctx)
	go func() {
		time.Sleep(25 * time.Millisecond)
		suwCancelFn()
	}()
	if _, err := mgr.suwayomiListTargets(suwCancelCtx, suwAcct, suwRT); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("suwayomiListTargets canceled err = %v, want ErrTransientUpstream + context.Canceled", err)
	}

	suwDLCtx, suwDLCancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer suwDLCancel()
	if _, _, _, _, _, err := mgr.suwayomiFetchMediaBytes(suwDLCtx, suwAcct, suwRT, "/api/v1/manga/1/thumbnail", ""); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrTransientUpstream) {
		t.Fatalf("suwayomiFetchMediaBytes timeout err = %v, want ErrTransientUpstream + context.DeadlineExceeded", err)
	}
}
