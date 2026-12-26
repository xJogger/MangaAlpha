package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

// TestCP3PureSymbolTagBTreeAndPunctuationSearchZeroScan verifies:
//  1. Pure-symbol tags ("★", "!!") match via B-Tree covering indexes
//     (idx_series_tags_tag / idx_series_book_tags_nocase) with zero table scan.
//  2. Pure-punctuation free-text searches ("★", "!!", "...", "ー", "NOT ★")
//     return 0 rows with zero full-table scan and zero testsqlplan violations.
func TestCP3PureSymbolTagBTreeAndPunctuationSearchZeroScan(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cp3-symbol-tags.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-sym", Name: "Symbols", ProviderType: ProviderLocal, RootCID: "local:sym", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-sym", "s-star", "測試作品 蒼穹戰記", []catalogBookTime{
		{created: "2026-01-01T00:00:00Z", modified: "2026-01-01T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-sym", "s-bang", "星屑のクロニクル", []catalogBookTime{
		{created: "2026-01-02T00:00:00Z", modified: "2026-01-02T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-sym", "s-plain", "銀河鐵道 試験巻", []catalogBookTime{
		{created: "2026-01-03T00:00:00Z", modified: "2026-01-03T00:00:00Z"},
	})

	sStar, err := store.SeriesByID(ctx, "s-star")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, sStar, ScrapedMetadata{
		SubjectID: 9101,
		Title:     "測試作品 蒼穹戰記",
		TitleSort: "測試作品 蒼穹戰記",
		Tags:      []string{"★", "科幻"},
		Authors:   []Author{{Name: "井上雄彦", Role: "writer"}, {Name: "★星辰社", Role: "artist"}},
	}); err != nil {
		t.Fatal(err)
	}
	sBang, err := store.SeriesByID(ctx, "s-bang")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, sBang, ScrapedMetadata{
		SubjectID: 9102,
		Title:     "星屑のクロニクル",
		TitleSort: "星屑のクロニクル",
		Tags:      []string{"!!", "星辰"},
		Authors:   []Author{{Name: "!!工房", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	// Verify EXPLAIN QUERY PLAN for pure-symbol tag filters uses B-Tree covering indexes (zero full scan).
	for _, symTag := range []string{"★", "!!"} {
		subSQL, subArgs := buildSeriesTagFilter([]string{symTag})
		plan := explainR1A(t, store, subSQL, subArgs...)
		if !strings.Contains(plan, "idx_series_tags_tag") || !strings.Contains(plan, "idx_series_book_tags_nocase") {
			t.Fatalf("pure-symbol tag %q did not use B-Tree covering indexes:\nSQL: %s\nplan:\n%s", symTag, subSQL, plan)
		}
		if strings.Contains(plan, "SCAN series_tags") || strings.Contains(plan, "SCAN series_book_tags") {
			t.Fatalf("pure-symbol tag %q performed full table scan:\n%s", symTag, plan)
		}
	}

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	tr := testsqlplan.NewSession(t, cfg)

	// 1. Pure-symbol tag filtering hits exact matching series & books.
	for symTag, wantSeries := range map[string]string{"★": "s-star", "!!": "s-bang"} {
		items, total, err := store.SeriesPage(ctx, SeriesQuery{Tags: []string{symTag}, Size: 20})
		if err != nil || total != 1 || len(items) != 1 || items[0].ID != wantSeries {
			t.Fatalf("SeriesPage(Tags=%q) = total=%d items=%+v err=%v, want %s", symTag, total, items, err, wantSeries)
		}
		books, bTotal, err := store.BooksPage(ctx, BookQuery{Tags: []string{symTag}, Size: 20})
		if err != nil || bTotal != 1 || len(books) != 1 || books[0].SeriesID != wantSeries {
			t.Fatalf("BooksPage(Tags=%q) = total=%d items=%+v err=%v, want series %s", symTag, bTotal, books, err, wantSeries)
		}
		// Komga v2 structured FilterNode for pure-symbol tag also works.
		fItems, fTotal, err := store.SeriesPage(ctx, SeriesQuery{
			Filter: &FilterNode{Field: "tag", Op: "is", Value: symTag},
			Size:   20,
		})
		if err != nil || fTotal != 1 || len(fItems) != 1 || fItems[0].ID != wantSeries {
			t.Fatalf("SeriesPage(Filter tag=%q) = total=%d items=%+v err=%v, want %s", symTag, fTotal, fItems, err, wantSeries)
		}
	}

	// 2. Free-text pure punctuation / symbol queries return 0 rows with zero full-table scan.
	for _, q := range []string{"★", "!!", "...", "???", "ー", `""`, "NOT ★", "NOT !!", "-ー"} {
		items, total, err := store.SeriesPage(ctx, SeriesQuery{Search: q, Size: 20})
		if err != nil || total != 0 || len(items) != 0 {
			t.Fatalf("SeriesPage(Search=%q) = total=%d len=%d err=%v, want 0", q, total, len(items), err)
		}
		books, bTotal, err := store.BooksPage(ctx, BookQuery{Search: q, Size: 20})
		if err != nil || bTotal != 0 || len(books) != 0 {
			t.Fatalf("BooksPage(Search=%q) = total=%d len=%d err=%v, want 0", q, bTotal, len(books), err)
		}
		authors, err := store.Authors(ctx, nil, q, "")
		if err != nil || len(authors) != 0 {
			t.Fatalf("Authors(Search=%q) = %+v err=%v, want empty", q, authors, err)
		}
		aPage, aTotal, err := store.AuthorsPage(ctx, AuthorQuery{Search: q, Size: 20})
		if err != nil || aTotal != 0 || len(aPage) != 0 {
			t.Fatalf("AuthorsPage(Search=%q) = total=%d len=%d err=%v, want 0", q, aTotal, len(aPage), err)
		}
	}
	// Valid token author search still matches via FTS.
	if authors, err := store.Authors(ctx, nil, "井上", ""); err != nil || len(authors) != 1 || authors[0].Name != "井上雄彦" {
		t.Fatalf("Authors(井上) = %+v err=%v, want [井上雄彦]", authors, err)
	}
	if aPage, aTotal, err := store.AuthorsPage(ctx, AuthorQuery{Search: "井上", Size: 20}); err != nil || aTotal != 1 || len(aPage) != 1 || aPage[0].Name != "井上雄彦" {
		t.Fatalf("AuthorsPage(井上) = %+v/%d err=%v, want [井上雄彦]", aPage, aTotal, err)
	}

	// Verify EXPLAIN QUERY PLAN for pure punctuation free-text search has zero base-table SCAN.
	candSQL, candArgs, ok := buildSeriesSearchCandidateSQL("!!!", []string{"lib-sym"})
	if !ok {
		t.Fatal("expected buildSeriesSearchCandidateSQL('!!!') to return constant-empty candidate query")
	}
	punctPlan := explainR1A(t, store, candSQL, candArgs...)
	if strings.Contains(punctPlan, "SCAN series") || strings.Contains(punctPlan, "SCAN _slib") {
		t.Fatalf("pure-punctuation free-text query scanned series table:\nSQL: %s\nplan:\n%s", candSQL, punctPlan)
	}

	tr.AssertNoViolations(t)
}

// TestCP3MixedCJKAndSymbolTaxonomyFilterPreservesFolding verifies that multi-value
// OR taxonomy filters mixing CJK tokens and pure-symbol terms (e.g. ["战记", "★"])
// retain Simplified/Traditional CJK folding via FTS UNION B-Tree covering lookup.
func TestCP3MixedCJKAndSymbolTaxonomyFilterPreservesFolding(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "cp3-mixed-tax.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-mix", Name: "MixedTax", ProviderType: ProviderLocal, RootCID: "local:mix", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-mix", "s-trad", "傳統作品", []catalogBookTime{
		{created: "2026-01-01T00:00:00Z", modified: "2026-01-01T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-mix", "s-sym", "星標作品", []catalogBookTime{
		{created: "2026-01-02T00:00:00Z", modified: "2026-01-02T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-mix", "s-other", "其他作品", []catalogBookTime{
		{created: "2026-01-03T00:00:00Z", modified: "2026-01-03T00:00:00Z"},
	})

	for sid, meta := range map[string]ScrapedMetadata{
		"s-trad":  {SubjectID: 9201, Title: "傳統作品", Tags: []string{"戰記"}, Genres: []string{"冒險"}},
		"s-sym":   {SubjectID: 9202, Title: "星標作品", Tags: []string{"★"}, Genres: []string{"★"}},
		"s-other": {SubjectID: 9203, Title: "其他作品", Tags: []string{"日常"}, Genres: []string{"日常"}},
	} {
		ser, err := store.SeriesByID(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ApplyScrapedMetadata(ctx, ser, meta); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatal(err)
	}

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	tr := testsqlplan.NewSession(t, cfg)

	// Mixed Simplified CJK + pure symbol Tags OR filter must hit BOTH Traditional "戰記" and "★".
	tagItems, tagTotal, err := store.SeriesPage(ctx, SeriesQuery{Tags: []string{"战记", "★"}, Size: 20})
	if err != nil || tagTotal != 2 || len(tagItems) != 2 {
		t.Fatalf("SeriesPage(Tags=[战记,★]) = total=%d items=%+v err=%v, want 2 (s-trad & s-sym)", tagTotal, tagItems, err)
	}
	gotTagIDs := map[string]bool{tagItems[0].ID: true, tagItems[1].ID: true}
	if !gotTagIDs["s-trad"] || !gotTagIDs["s-sym"] {
		t.Fatalf("SeriesPage(Tags=[战记,★]) IDs = %v, want s-trad and s-sym", gotTagIDs)
	}

	// Mixed Simplified CJK + pure symbol Genres OR filter must hit BOTH Traditional "冒險" and "★".
	genreItems, genreTotal, err := store.SeriesPage(ctx, SeriesQuery{Genres: []string{"冒险", "★"}, Size: 20})
	if err != nil || genreTotal != 2 || len(genreItems) != 2 {
		t.Fatalf("SeriesPage(Genres=[冒险,★]) = total=%d items=%+v err=%v, want 2 (s-trad & s-sym)", genreTotal, genreItems, err)
	}
	gotGenreIDs := map[string]bool{genreItems[0].ID: true, genreItems[1].ID: true}
	if !gotGenreIDs["s-trad"] || !gotGenreIDs["s-sym"] {
		t.Fatalf("SeriesPage(Genres=[冒险,★]) IDs = %v, want s-trad and s-sym", gotGenreIDs)
	}

	// BooksPage mixed Tags OR filter also hits books in both series.
	bookItems, bookTotal, err := store.BooksPage(ctx, BookQuery{Tags: []string{"战记", "★"}, Size: 20})
	if err != nil || bookTotal != 2 || len(bookItems) != 2 {
		t.Fatalf("BooksPage(Tags=[战记,★]) = total=%d items=%+v err=%v, want 2", bookTotal, bookItems, err)
	}

	tr.AssertNoViolations(t)
}

// TestCP3StartupUpgradeGateMainDBFTSReadyOnOpen verifies that when a database
// opens with DeferUpgradeToGate=true and lagging FTS version (or shifted rowid
// anchors), NeedsStartupUpgrade detects it and RunStartupUpgrade rebuilds and
// drains both series_search_fts and books_search_fts BEFORE gate.MarkReady(),
// so ftsSeriesReady && ftsBooksReady == true the instant the gate opens.
func TestCP3StartupUpgradeGateMainDBFTSReadyOnOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cp3-gate-fts.db")

	// Seed an already-v4.7 database (short_id & sort keys ready), then downgrade only FTS to v3.
	seed, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.UpsertLibrary(ctx, Library{
		ID: "lib-gate-fts", Name: "GateFTS", ProviderType: ProviderLocal, RootCID: "local:gfts", Enabled: true,
	}); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	insertCatalogSeries(t, seed, "lib-gate-fts", "s-gate-trad", "蒼穹戰記 測試篇", []catalogBookTime{
		{created: "2026-01-01T00:00:00Z", modified: "2026-01-01T00:00:00Z"},
	})
	if err := seed.DrainSearchFTSDirty(ctx); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	// Downgrade FTS version markers to v3 and clear FTS tables to simulate an upgrade.
	if _, err := seed.DB().ExecContext(ctx, `
UPDATE settings SET value='v3' WHERE key IN (?, ?);
INSERT INTO series_search_fts(series_search_fts) VALUES('delete-all');
INSERT INTO books_search_fts(books_search_fts) VALUES('delete-all');`,
		searchFTSSeriesVersionKey, searchFTSBooksVersionKey); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	// Open with DeferUpgradeToGate=true, DeferFTSStart=true, and a huge FTSStartDelay
	// so ONLY RunStartupUpgrade builds FTS before gate.MarkReady().
	gate := upgrade.NewGate(nil)
	store, err := OpenWithOptions(dbPath, OpenOptions{
		DeferUpgradeToGate: true,
		DeferFTSStart:      true,
		FTSStartDelay:      time.Hour,
		UpgradeGate:        gate,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions deferred: %v", err)
	}
	defer store.Close()

	needs, err := store.NeedsStartupUpgrade(ctx)
	if err != nil || !needs {
		t.Fatalf("NeedsStartupUpgrade with lagging FTS = (%v, %v), want (true, nil)", needs, err)
	}
	if sr, br := store.SearchIndexReady(); sr || br {
		t.Fatalf("expected FTS not ready before RunStartupUpgrade, got series=%v books=%v", sr, br)
	}

	gate.BeginUpgrade()
	if err := store.RunStartupUpgrade(ctx, gate); err != nil {
		t.Fatalf("RunStartupUpgrade: %v", err)
	}
	gate.MarkReady()

	// The exact instant gate opens, both FTS indexes MUST be ready and dirty queue == 0.
	sr, br := store.SearchIndexReady()
	if !sr || !br {
		t.Fatalf("SearchIndexReady immediately after gate.MarkReady = (%v, %v), want (true, true)", sr, br)
	}
	if stillNeeds, err := store.NeedsStartupUpgrade(ctx); err != nil || stillNeeds {
		t.Fatalf("NeedsStartupUpgrade after gate ready = (%v, %v), want (false, nil)", stillNeeds, err)
	}
	var dirty int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirty); err != nil || dirty != 0 {
		t.Fatalf("search_fts_dirty after RunStartupUpgrade = %d (err=%v), want 0", dirty, err)
	}

	// Immediate simplified search must hit Traditional title via FTS5.
	items, total, err := store.SeriesPage(ctx, SeriesQuery{Search: "苍穹战记", Size: 10})
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != "s-gate-trad" {
		t.Fatalf("SeriesPage immediately after gate ready = total=%d items=%+v err=%v", total, items, err)
	}
	books, bTotal, err := store.BooksPage(ctx, BookQuery{Search: "苍穹战记", Size: 10})
	if err != nil || bTotal != 1 || len(books) != 1 || books[0].SeriesID != "s-gate-trad" {
		t.Fatalf("BooksPage immediately after gate ready = total=%d items=%+v err=%v", bTotal, books, err)
	}
}

// TestCP3FTSUnavailableReturnsRetryableErrorAndSelfHeals verifies that when FTS5
// is unexpectedly unready at runtime, free-text search refuses unindexed full-table
// scans, returns ErrSearchIndexUnavailable, triggers async self-heal rebuild, and
// recovers automatically once the rebuild finishes.
func TestCP3FTSUnavailableReturnsRetryableErrorAndSelfHeals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "cp3-selfheal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-heal", Name: "Heal", ProviderType: ProviderLocal, RootCID: "local:heal", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-heal", "s-heal", "自動修復テスト作品", []catalogBookTime{
		{created: "2026-01-01T00:00:00Z", modified: "2026-01-01T00:00:00Z"},
	})
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate unexpected runtime FTS unready state (e.g. after virtual table fault).
	store.fts.seriesReady.Store(false)
	store.fts.booksReady.Store(false)

	_, _, sErr := store.SeriesPage(ctx, SeriesQuery{Search: "自动修复", Size: 10})
	if !errors.Is(sErr, ErrSearchIndexUnavailable) {
		t.Fatalf("SeriesPage while FTS unready: err=%v, want ErrSearchIndexUnavailable", sErr)
	}
	_, _, bErr := store.BooksPage(ctx, BookQuery{Search: "自动修复", Size: 10})
	if !errors.Is(bErr, ErrSearchIndexUnavailable) {
		t.Fatalf("BooksPage while FTS unready: err=%v, want ErrSearchIndexUnavailable", bErr)
	}

	// Wait for the async self-heal worker woken by the errors above to finish rebuilding.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sr, br := store.SearchIndexReady()
		if sr && br {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sr, br := store.SearchIndexReady(); !sr || !br {
		t.Fatalf("async FTS self-heal did not recover in time: series=%v books=%v", sr, br)
	}

	items, total, err := store.SeriesPage(ctx, SeriesQuery{Search: "自动修复", Size: 10})
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != "s-heal" {
		t.Fatalf("SeriesPage after self-heal = total=%d items=%+v err=%v", total, items, err)
	}
}

// TestCP3DrainSearchFTSDirtyMicroBatchAndWritePathsLockOrder exercises:
//   - DrainSearchFTSDirty across > 2,000 rows (multiple <=2000 micro-batches)
//   - O(1) no-op on empty dirty queue & context cancellation
//   - RegroupLibraryOneShot, UpdatePhysicalLibrary, CreateUnionLibrary,
//     RefreshUnionLibrary, RefreshUnionSeriesKeys, and DeleteLibrary releasing
//     outer locks (unionMu) before draining search_fts_dirty to 0 under -race.
func TestCP3DrainSearchFTSDirtyMicroBatchAndWritePathsLockOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "cp3-drain-paths.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Stop background FTS worker so ONLY synchronous DrainSearchFTSDirty clears search_fts_dirty!
	store.fts.stopCancel()
	store.fts.wg.Wait()

	// O(1) no-op when empty, plus canceled context check.
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty on empty queue: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.DrainSearchFTSDirty(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("DrainSearchFTSDirty(canceled) = %v, want context.Canceled", err)
	}

	// Seed 2,200 books (> searchFTSDrainBatchSize=2000) to force multi-batch draining.
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-bulk", Name: "Bulk", ProviderType: ProviderLocal, RootCID: "local:bulk", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s-bulk','lib-bulk','c-bulk','星屑の物語 測試','Bulk/星屑の物語 測試','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan-1');
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2200)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT printf('b-bulk-%04d',i),'s-bulk','lib-bulk',printf('f-bulk-%04d',i),'c-bulk',
       printf('測試卷 %04d ハ`+"\u3099"+`ルフ`+"\u3099"+`.cbz',i),1024,'',i,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan-1'
FROM n;`)

	var dirtyBefore int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirtyBefore); err != nil || dirtyBefore < 2201 {
		t.Fatalf("dirtyBefore = %d (err=%v), want >= 2201", dirtyBefore, err)
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty(2201 rows): %v", err)
	}
	assertDirtyZero := func(stage string) {
		t.Helper()
		var cnt int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("%s left search_fts_dirty=%d (err=%v), want 0", stage, cnt, err)
		}
	}
	assertDirtyZero("DrainSearchFTSDirty(2201)")

	// NFC/Simplified query immediately matches NFD dakuten book name.
	if _, bTotal, err := store.BooksPage(ctx, BookQuery{Search: "测试卷 2199 バルブ", Size: 10}); err != nil || bTotal != 1 {
		t.Fatalf("BooksPage NFD->NFC query after drain = total=%d err=%v, want 1", bTotal, err)
	}

	// Verify union + regroup + delete write paths all drain search_fts_dirty to 0 with background worker stopped.
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-m1", Name: "Member1", ProviderType: ProviderLocal, RootCID: "local:m1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-solo-rg", Name: "SoloRegroup", ProviderType: ProviderLocal, RootCID: "local:rg", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?, 'lib-m1', ?, ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's1')`,
			fmt.Sprintf("sm-%d", i), fmt.Sprintf("cm-%d", i), fmt.Sprintf("聯合測試 %d", i), fmt.Sprintf("Member1/聯合測試 %d", i))
		r1aExec(t, store, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?, ?, 'lib-m1', ?, ?, ?, 1024, '', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's1')`,
			fmt.Sprintf("bm-%d", i), fmt.Sprintf("sm-%d", i), fmt.Sprintf("fm-%d", i), fmt.Sprintf("cm-%d", i), fmt.Sprintf("第%d卷.cbz", i))
	}
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s-rg','lib-solo-rg','c-rg','重分組測試','SoloRegroup/重分組測試','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','s1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-rg-1','s-rg','lib-solo-rg','f-rg-1','c-rg','單篇甲.cbz',1024,'',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','s1'),
      ('b-rg-2','s-rg','lib-solo-rg','f-rg-2','c-rg','單篇乙.cbz',1024,'',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','s1');`)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionCP3", true, []string{"lib-m1"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	assertDirtyZero("CreateUnionLibrary")

	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}
	assertDirtyZero("RefreshUnionLibrary")

	if _, err := store.RefreshUnionSeriesKeys(ctx, unionLib.ID, []string{"聯合測試 1"}); err != nil {
		t.Fatalf("RefreshUnionSeriesKeys: %v", err)
	}
	assertDirtyZero("RefreshUnionSeriesKeys")

	oneShotTrue := true
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "lib-solo-rg", nil, nil, &oneShotTrue, nil); err != nil {
		t.Fatalf("UpdatePhysicalLibrary(oneShot=true): %v", err)
	}
	assertDirtyZero("UpdatePhysicalLibrary")

	if _, err := store.RegroupLibraryOneShot(ctx, "lib-solo-rg"); err != nil {
		t.Fatalf("RegroupLibraryOneShot: %v", err)
	}
	assertDirtyZero("RegroupLibraryOneShot")

	if err := store.DeleteLibrary(ctx, "lib-bulk"); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}
	assertDirtyZero("DeleteLibrary")
}
