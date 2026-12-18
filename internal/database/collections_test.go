package database

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func TestCollectionsReadListsAndAuthorsPage(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "org.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-vis", Name: "Visible", RootCID: "r1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-hid", Name: "Hidden", RootCID: "r2", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-vis", "s1", "Series One", []catalogBookTime{
		{created: "2024-01-01T00:00:00Z", modified: "2024-01-01T00:00:00Z"},
		{created: "2024-01-02T00:00:00Z", modified: "2024-01-02T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-vis", "s2", "Series Two", []catalogBookTime{
		{created: "2024-01-03T00:00:00Z", modified: "2024-01-03T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-vis", "s-nsfw", "Series NSFW", []catalogBookTime{
		{created: "2024-01-04T00:00:00Z", modified: "2024-01-04T00:00:00Z"},
	})
	insertCatalogSeries(t, store, "lib-hid", "s-hid", "Series Hidden", []catalogBookTime{
		{created: "2024-01-05T00:00:00Z", modified: "2024-01-05T00:00:00Z"},
	})

	s1, _ := store.SeriesByID(ctx, "s1")
	s2, _ := store.SeriesByID(ctx, "s2")
	sNSFW, _ := store.SeriesByIDAny(ctx, "s-nsfw", true)
	if _, err := store.ApplyScrapedMetadata(ctx, s1, ScrapedMetadata{
		SubjectID: 1, Title: "作品一", Authors: []Author{{Name: "Alice", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, s2, ScrapedMetadata{
		SubjectID: 2, Title: "作品二", Authors: []Author{{Name: "Bob", Role: "artist"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, sNSFW, ScrapedMetadata{
		SubjectID: 3, Title: "成人作品", IsNSFW: true, Authors: []Author{{Name: "Charlie", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}

	// --- Collections CRUD & visibility isolation ---
	col, err := store.CreateCollection(ctx, "Favorites", true, []string{"s-hid", "s2", "s-nsfw", "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if !col.Filtered {
		t.Fatalf("expected Filtered=true when hidden/nsfw members exist")
	}
	if len(col.SeriesIDs) != 2 || col.SeriesIDs[0] != "s2" || col.SeriesIDs[1] != "s1" {
		t.Fatalf("unexpected visible seriesIDs: %#v", col.SeriesIDs)
	}
	if _, err := store.CreateCollection(ctx, "favorites", false, nil); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("expected ErrDuplicateName, got %v", err)
	}
	firstVis, err := store.CollectionFirstVisibleSeriesID(ctx, col.ID)
	if err != nil || firstVis != "s2" {
		t.Fatalf("first visible series=%q err=%v, want s2", firstVis, err)
	}

	colSeries, total, err := store.CollectionSeriesPage(ctx, col.ID, SeriesQuery{Size: 20}, false)
	if err != nil || total != 2 || len(colSeries) != 2 || colSeries[0].ID != "s2" || colSeries[1].ID != "s1" {
		t.Fatalf("CollectionSeriesPage ordered failed: total=%d items=%#v err=%v", total, colSeries, err)
	}

	// Filter SeriesPage by CollectionIDs
	byCol, byColTotal, err := store.SeriesPage(ctx, SeriesQuery{CollectionIDs: []string{col.ID}, Size: 20})
	if err != nil || byColTotal != 2 || len(byCol) != 2 {
		t.Fatalf("SeriesPage(CollectionIDs) total=%d len=%d err=%v", byColTotal, len(byCol), err)
	}

	// Series -> Collections reverse lookup
	forS1, err := store.CollectionsForSeries(ctx, "s1")
	if err != nil || len(forS1) != 1 || forS1[0].ID != col.ID {
		t.Fatalf("CollectionsForSeries=%#v err=%v", forS1, err)
	}

	// Update collection order & name; invisible entries (hidden library / NSFW) must be preserved.
	newName := "Top Picks"
	reordered := []string{"s1", "s2"}
	updated, err := store.UpdateCollection(ctx, col.ID, &newName, nil, &reordered)
	if err != nil || updated.Name != "Top Picks" || !updated.Filtered || len(updated.SeriesIDs) != 2 || updated.SeriesIDs[0] != "s1" || updated.SeriesIDs[1] != "s2" {
		t.Fatalf("UpdateCollection failed: %#v err=%v", updated, err)
	}

	// --- ReadLists CRUD, sibling navigation & isolation ---
	rl, err := store.CreateReadList(ctx, "Weekend Queue", "Reading order", true, []string{"s-hid-book-a", "s2-book-a", "s-nsfw-book-a", "s1-book-a", "s1-book-b"})
	if err != nil {
		t.Fatal(err)
	}
	if !rl.Filtered || len(rl.BookIDs) != 3 || rl.BookIDs[0] != "s2-book-a" || rl.BookIDs[1] != "s1-book-a" || rl.BookIDs[2] != "s1-book-b" {
		t.Fatalf("unexpected readlist: %#v", rl)
	}
	rlBooks, rlTotal, err := store.ReadListBooksPage(ctx, rl.ID, BookQuery{Size: 20})
	if err != nil || rlTotal != 3 || len(rlBooks) != 3 || rlBooks[0].ID != "s2-book-a" {
		t.Fatalf("ReadListBooksPage failed: total=%d len=%d err=%v", rlTotal, len(rlBooks), err)
	}
	nextBook, err := store.ReadListSiblingBook(ctx, rl.ID, "s2-book-a", true)
	if err != nil || nextBook.ID != "s1-book-a" {
		t.Fatalf("ReadListSiblingBook next=%q err=%v", nextBook.ID, err)
	}
	prevBook, err := store.ReadListSiblingBook(ctx, rl.ID, "s1-book-a", false)
	if err != nil || prevBook.ID != "s2-book-a" {
		t.Fatalf("ReadListSiblingBook prev=%q err=%v", prevBook.ID, err)
	}
	if _, err := store.ReadListSiblingBook(ctx, rl.ID, "s2-book-a", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows before first book, got %v", err)
	}
	forBook, err := store.ReadListsForBook(ctx, "s1-book-a")
	if err != nil || len(forBook) != 1 || forBook[0].ID != rl.ID {
		t.Fatalf("ReadListsForBook=%#v err=%v", forBook, err)
	}

	// --- AuthorsPage (v2/authors) ---
	authors, aTotal, err := store.AuthorsPage(ctx, AuthorQuery{Page: 0, Size: 1})
	if err != nil || aTotal != 2 || len(authors) != 1 || authors[0].Name != "Alice" {
		t.Fatalf("AuthorsPage page 0: total=%d items=%#v err=%v", aTotal, authors, err)
	}
	roleAuthors, rTotal, err := store.AuthorsPage(ctx, AuthorQuery{Role: "artist", Page: 0, Size: 10})
	if err != nil || rTotal != 1 || len(roleAuthors) != 1 || roleAuthors[0].Name != "Bob" {
		t.Fatalf("AuthorsPage role=artist: total=%d items=%#v err=%v", rTotal, roleAuthors, err)
	}

	// --- Delete ---
	if err := store.DeleteCollection(ctx, col.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteReadList(ctx, rl.ID); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveNumberSortUnifiedReadSites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "eff-numsort.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-eff", Name: "EffLib", RootCID: "r-eff", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-eff", "ser-eff", "Eff Series", []catalogBookTime{{}})

	// Override book_metadata.number_sort so effective_number_sort (42.5) diverges from raw books.number_sort (1).
	overrideNum := 42.5
	if err := store.PatchBookMetadata(ctx, "ser-eff-book-a", BookMetadataPatch{NumberSort: &overrideNum}); err != nil {
		t.Fatalf("PatchBookMetadata: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
VALUES('ser-eff-book-a','v1',12,'[]',100,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	// 1. ReadListBooksPage (collections.go:1279)
	rl, err := store.CreateReadList(ctx, "Eff RL", "", true, []string{"ser-eff-book-a"})
	if err != nil {
		t.Fatal(err)
	}
	rlBooks, _, err := store.ReadListBooksPage(ctx, rl.ID, BookQuery{Size: 10})
	if err != nil || len(rlBooks) != 1 || rlBooks[0].NumberSort != overrideNum {
		t.Fatalf("ReadListBooksPage NumberSort = %+v (err=%v), want %v", rlBooks, err, overrideNum)
	}

	// 2. ArchiveIndexStatsBySeries (performance.go:371)
	statsMap, err := store.ArchiveIndexStatsBySeries(ctx, "ser-eff")
	if err != nil || statsMap["ser-eff-book-a"].BookNumber != overrideNum {
		t.Fatalf("ArchiveIndexStatsBySeries BookNumber = %+v (err=%v), want %v", statsMap["ser-eff-book-a"], err, overrideNum)
	}

	// 3. UnionBookSourceBooks (union.go:3430)
	if _, _, err := store.CreateUnionLibrary(ctx, "UnionEff", true, []string{"lib-eff"}); err != nil {
		t.Fatal(err)
	}
	var unionBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='ser-eff-book-a'`).Scan(&unionBookID); err != nil {
		t.Fatal(err)
	}
	srcBooks, _, err := store.UnionBookSourceBooks(ctx, unionBookID)
	if err != nil || len(srcBooks) != 1 || srcBooks[0].NumberSort != overrideNum {
		t.Fatalf("UnionBookSourceBooks NumberSort = %+v (err=%v), want %v", srcBooks, err, overrideNum)
	}
}

func TestCollectionsAndReadListsShortIDStoreMethods(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "col-short-id.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_legacy_col", ShortID: id.NewTSID(), Name: "LegacyColLib", RootCID: "r-leg", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-05-01T10:00:00.000Z"
	sShort := id.NewTSID()
	b1Short := id.NewTSID()
	b2Short := id.NewTSID()
	colShort := id.NewTSID()
	rlShort := id.NewTSID()

	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{
			`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_legacy_1',?,'l_legacy_col','cid-1','Legacy Series','Legacy Series',2,?,?,'scan')`,
			[]any{sShort, now, now},
		},
		{
			`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_legacy_1',?,'s_legacy_1','l_legacy_col','f1','cid-1','01.cbz',100,'',1,?,?,'scan'),
      ('b_legacy_2',?,'s_legacy_1','l_legacy_col','f2','cid-1','02.cbz',100,'',2,?,?,'scan')`,
			[]any{b1Short, now, now, b2Short, now, now},
		},
		{
			`INSERT INTO collections(id,short_id,user_id,name,ordered,kobo_sync,created_at,updated_at)
VALUES('c_legacy_col',?,?, 'Legacy Collection',1,0,?,?)`,
			[]any{colShort, PrimaryAdminUserID, now, now},
		},
		{
			`INSERT INTO collection_series(collection_id,series_id,position) VALUES('c_legacy_col','s_legacy_1',0)`,
			nil,
		},
		{
			`INSERT INTO readlists(id,short_id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at)
VALUES('r_legacy_rl',?,?, 'Legacy ReadList','',1,0,?,?)`,
			[]any{rlShort, PrimaryAdminUserID, now, now},
		},
		{
			`INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('r_legacy_rl','b_legacy_1',0),('r_legacy_rl','b_legacy_2',1)`,
			nil,
		},
	} {
		if _, err := store.DB().ExecContext(ctx, stmt.q, stmt.args...); err != nil {
			t.Fatalf("exec %q: %v", stmt.q, err)
		}
	}

	// 1. CollectionSeriesPage using 13-char short_id of legacy c_ collection.
	colSeries, colTotal, err := store.CollectionSeriesPage(ctx, colShort, SeriesQuery{Size: 20}, false)
	if err != nil || colTotal != 1 || len(colSeries) != 1 || colSeries[0].ID != "s_legacy_1" {
		t.Fatalf("CollectionSeriesPage(short_id) = total=%d items=%+v err=%v, want [s_legacy_1]", colTotal, colSeries, err)
	}

	// 2. ReadListBooksPage using 13-char short_id of legacy r_ readlist.
	rlBooks, rlTotal, err := store.ReadListBooksPage(ctx, rlShort, BookQuery{Size: 20})
	if err != nil || rlTotal != 2 || len(rlBooks) != 2 || rlBooks[0].ID != "b_legacy_1" || rlBooks[1].ID != "b_legacy_2" {
		t.Fatalf("ReadListBooksPage(short_id) = total=%d items=%+v err=%v, want [b_legacy_1, b_legacy_2]", rlTotal, rlBooks, err)
	}

	// 3. ReadListSiblingBook using 13-char short_ids for BOTH readlist and book.
	nextBook, err := store.ReadListSiblingBook(ctx, rlShort, b1Short, true)
	if err != nil || nextBook.ID != "b_legacy_2" {
		t.Fatalf("ReadListSiblingBook(short_id, next) = %+v err=%v, want b_legacy_2", nextBook, err)
	}
	prevBook, err := store.ReadListSiblingBook(ctx, rlShort, b2Short, false)
	if err != nil || prevBook.ID != "b_legacy_1" {
		t.Fatalf("ReadListSiblingBook(short_id, prev) = %+v err=%v, want b_legacy_1", prevBook, err)
	}

	// 4. Sibling checks: UpdateCollection & UpdateReadList also accept 13-char short_id.
	renamedCol := "Legacy Collection Renamed"
	updatedCol, err := store.UpdateCollection(ctx, colShort, &renamedCol, nil, nil)
	if err != nil || updatedCol.ID != "c_legacy_col" || updatedCol.Name != renamedCol {
		t.Fatalf("UpdateCollection(short_id) = %+v err=%v", updatedCol, err)
	}
	renamedRL := "Legacy ReadList Renamed"
	updatedRL, err := store.UpdateReadList(ctx, rlShort, &renamedRL, nil, nil, nil)
	if err != nil || updatedRL.ID != "r_legacy_rl" || updatedRL.Name != renamedRL {
		t.Fatalf("UpdateReadList(short_id) = %+v err=%v", updatedRL, err)
	}
}

func TestPaginationOffsetOverflowReturnsEmptySet(t *testing.T) {
	t.Parallel()
	if got := clampedPageOffset(-1, 20); got != 0 {
		t.Fatalf("clampedPageOffset(-1, 20) = %d, want 0", got)
	}
	if got := clampedPageOffset(5, 0); got != 0 {
		t.Fatalf("clampedPageOffset(5, 0) = %d, want 0", got)
	}
	if got := clampedPageOffset(3, 20); got != 60 {
		t.Fatalf("clampedPageOffset(3, 20) = %d, want 60", got)
	}
	const hugePage = 500000000000000000 // 5e17 * 20 overflows signed int64
	if got := clampedPageOffset(hugePage, 20); got != math.MaxInt {
		t.Fatalf("clampedPageOffset(%d, 20) = %d, want %d", hugePage, got, math.MaxInt)
	}

	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "offset-overflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ovf", Name: "Overflow", RootCID: "r-ovf", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-ovf", "s-ovf", "Overflow Manga", []catalogBookTime{
		{created: "2026-01-01T00:00:00Z", modified: "2026-01-01T00:00:00Z"},
	})
	ser, err := store.SeriesByID(ctx, "s-ovf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, ser, ScrapedMetadata{
		SubjectID: 9301,
		Title:     "Overflow Manga",
		Authors:   []Author{{Name: "OverflowAuthor", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatal(err)
	}
	col, err := store.CreateCollection(ctx, "OvfCol", true, []string{"s-ovf"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "OvfRL", "", true, []string{"s-ovf-book-a"})
	if err != nil {
		t.Fatal(err)
	}

	// All 6 paginated queries must return empty slice (NOT wrap around to page 0) when page*size overflows.
	if items, total, err := store.BooksPage(ctx, BookQuery{Page: hugePage, Size: 20}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("BooksPage(narrow, overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.BooksPage(ctx, BookQuery{Page: hugePage, Size: 20, Sort: "name,asc"}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("BooksPage(legacySort, overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.BooksPage(ctx, BookQuery{Page: hugePage, Size: 20, Search: "Overflow"}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("BooksPage(searchCTE, overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.SeriesPage(ctx, SeriesQuery{Page: hugePage, Size: 20}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("SeriesPage(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.AuthorsPage(ctx, AuthorQuery{Page: hugePage, Size: 20}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("AuthorsPage(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.ListCollections(ctx, "", nil, hugePage, 20, false, ""); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("ListCollections(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.CollectionSeriesPage(ctx, col.ID, SeriesQuery{Page: hugePage, Size: 20}, false); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("CollectionSeriesPage(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.ListReadLists(ctx, "", nil, hugePage, 20, false, ""); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("ListReadLists(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
	if items, total, err := store.ReadListBooksPage(ctx, rl.ID, BookQuery{Page: hugePage, Size: 20}); err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("ReadListBooksPage(overflow) = len=%d total=%d err=%v, want len=0 total=1", len(items), total, err)
	}
}
