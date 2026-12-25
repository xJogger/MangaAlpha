package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func TestNormalizeUnionSeriesPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"RootA/Shonen/OnePiece", "Shonen/OnePiece"},
		{"RootB/Shonen/OnePiece", "Shonen/OnePiece"},
		{"SMB_Backup\\Shonen\\OnePiece", "Shonen/OnePiece"},
		{"OnlyRootName", "."},
		{"", "."},
		{".", "."},
		{"/RootA/Oneshot/Short01.cbz", "Oneshot/Short01.cbz"},
		{"RootA/Short01.cbz", "Short01.cbz"},
		// §5.15: preserve raw Unicode bytes (Kangxi radical, NFD kana dakuten, halfwidth katakana) without NFC/NFKC folding.
		{"RootA/⿁滅/ス\u3099ター/ｺﾐｯｸ", "⿁滅/ス\u3099ター/ｺﾐｯｸ"},
	}
	for _, tc := range cases {
		if got := NormalizeUnionSeriesPath(tc.in); got != tc.want {
			t.Errorf("NormalizeUnionSeriesPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUnionLibraryOverlayInheritanceWritebackAndDissolve(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	// Create 2 physical libraries with different root names + 1 one-shot library
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_local", Name: "本地主库", ProviderType: ProviderLocal,
		RootCID: "local:/mnt/local", RootPath: "/mnt/local", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_115", Name: "115备份库", ProviderType: Provider115,
		RootCID: "cid_115", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_oneshot", Name: "单本库", ProviderType: ProviderLocal,
		RootCID: "local:/mnt/oneshot", RootPath: "/mnt/oneshot", Enabled: true, OneShot: true,
	}); err != nil {
		t.Fatal(err)
	}

	now := nowText()
	// Layer 0 (local): MangaA with Vol 01 (size 2000) & Vol 03 (size 3000)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES('s_loc_a','lib_local','Cat/MangaA','MangaA','LocalRoot/Cat/MangaA',0,?,?,'sc1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_loc_1','s_loc_a','lib_local','Cat/MangaA/Vol 01.cbz','Cat/MangaA','Vol 01.cbz',2000,'',1,?,?,'sc1'),
('b_loc_3','s_loc_a','lib_local','Cat/MangaA/Vol 03.cbz','Cat/MangaA','Vol 03.cbz',3000,'',2,?,?,'sc1')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	// Layer 1 (115): MangaA with Vol 01 (size 1500 - different!), Vol 02 (size 2200), Vol 04 (size 4000)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES('s_115_a','lib_115','999','MangaA','CloudRoot/Cat/MangaA',0,?,?,'sc2')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_115_1','s_115_a','lib_115','f1','999','Vol 01.cbz',1500,'pk1',1,?,?,'sc2'),
('b_115_2','s_115_a','lib_115','f2','999','Vol 02.cbz',2200,'pk2',2,?,?,'sc2'),
('b_115_4','s_115_a','lib_115','f4','999','Vol 04.cbz',4000,'pk4',3,?,?,'sc2')`, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	// Attach Bangumi metadata on Layer 1, progress on b_115_2, and Collection + ReadList referencing physical IDs
	s115, err := store.SeriesByID(ctx, "s_115_a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, s115, ScrapedMetadata{
		SubjectID: 777,
		Title:     "海风物语",
		TitleSort: "海风物语",
		Tags:      []string{"冒险"},
		Genres:    []string{"少年"},
		Authors:   []Author{{Name: "测试作者", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}
	b115_2, err := store.BookByID(ctx, "b_115_2")
	if err != nil {
		t.Fatal(err)
	}
	done := true
	if err := store.UpdateBookReadProgress(ctx, b115_2, &done, nil); err != nil {
		t.Fatal(err)
	}
	col, err := store.CreateCollection(ctx, "我的最爱", true, []string{"s_loc_a", "s_115_a"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "必读清单", "", true, []string{"b_loc_1", "b_115_2"})
	if err != nil {
		t.Fatal(err)
	}

	// Create union library [lib_local (prio 0), lib_115 (prio 1)]
	unionLib, stats, err := store.CreateUnionLibrary(ctx, "主联合库", true, []string{"lib_local", "lib_115"})
	if err != nil {
		t.Fatal(err)
	}
	if stats.SeriesCount != 1 || stats.BooksCount != 4 || stats.InheritedMetadata != 1 || stats.InheritedProgress != 1 {
		t.Fatalf("unexpected union refresh stats: %+v", stats)
	}
	if len(unionLib.UnionLayers) != 2 || unionLib.UnionLayers[0].MemberLibraryID != "lib_local" || unionLib.UnionLayers[1].MemberLibraryID != "lib_115" {
		t.Fatalf("unexpected union layers: %+v", unionLib.UnionLayers)
	}

	// Validation: member cannot join a second union library & cannot be deleted directly
	if _, _, err := store.CreateUnionLibrary(ctx, "重复联合", true, []string{"lib_local"}); !errors.Is(err, ErrUnionMemberOwned) {
		t.Fatalf("expected ErrUnionMemberOwned, got %v", err)
	}
	if err := store.DeleteLibrary(ctx, "lib_local"); !errors.Is(err, ErrLibraryInUnion) {
		t.Fatalf("expected ErrLibraryInUnion on direct sub-library delete, got %v", err)
	}

	// Visibility: sub-libraries must be hidden from visible lists, while IsLibraryEnabled stays true
	visibleLibs, err := store.LibrariesBasic(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, vl := range visibleLibs {
		if vl.ID == "lib_local" || vl.ID == "lib_115" {
			t.Fatalf("union sub-library %s leaked into visible libraries", vl.ID)
		}
	}
	if store.IsLibraryVisible(ctx, "lib_local") || !store.IsLibraryEnabled(ctx, "lib_local") {
		t.Fatalf("expected lib_local visible=false enabled=true")
	}

	// Verify merged series, natural order of overlaid volumes, upper-layer-wins size, and metadata/progress/collections
	seriesList, total, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 20})
	if err != nil || total != 1 || len(seriesList) != 1 {
		t.Fatalf("union series page: err=%v total=%d len=%d", err, total, len(seriesList))
	}
	uSeries := seriesList[0]
	uMeta, err := store.SeriesMetadataByID(ctx, uSeries)
	if err != nil || uMeta.BgmSubjectID == nil || *uMeta.BgmSubjectID != 777 || uMeta.Title != "海风物语" {
		t.Fatalf("inherited union metadata mismatch: err=%v meta=%+v", err, uMeta)
	}

	uBooks, bTotal, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeries.ID, Unpaged: true})
	if err != nil || bTotal != 4 || len(uBooks) != 4 {
		t.Fatalf("union books: err=%v total=%d len=%d", err, bTotal, len(uBooks))
	}
	wantNames := []string{"Vol 01.cbz", "Vol 02.cbz", "Vol 03.cbz", "Vol 04.cbz"}
	for i, want := range wantNames {
		if uBooks[i].Name != want || uBooks[i].NumberSort != float64(i+1) {
			t.Fatalf("book[%d] = %q (sort=%v), want %q (sort=%d)", i, uBooks[i].Name, uBooks[i].NumberSort, want, i+1)
		}
	}
	// Same filename, different size -> upper layer (2000) wins, both replicas recorded
	if uBooks[0].Size != 2000 {
		t.Fatalf("Vol 01 size=%d, want 2000 (upper layer wins)", uBooks[0].Size)
	}
	srcBooks, srcMeta, err := store.UnionBookSourceBooks(ctx, uBooks[0].ID)
	if err != nil || len(srcBooks) != 2 || srcBooks[0].ID != "b_loc_1" || srcBooks[1].ID != "b_115_1" || srcMeta[1].SourceSize != 1500 {
		t.Fatalf("unexpected Vol 01 sources: err=%v books=%+v meta=%+v", err, srcBooks, srcMeta)
	}
	// Inherited progress on Vol 02
	if completed, err := store.BookReadCompleted(ctx, uBooks[1].ID); err != nil || !completed {
		t.Fatalf("expected Vol 02 inherited completed=true, got %v err=%v", completed, err)
	}
	// Migrated Collection & ReadList point to union IDs (deduplicated)
	colAfter, err := store.CollectionByID(ctx, col.ID)
	if err != nil || len(colAfter.SeriesIDs) != 1 || colAfter.SeriesIDs[0] != uSeries.ID {
		t.Fatalf("collection migration mismatch: err=%v ids=%v", err, colAfter.SeriesIDs)
	}
	rlAfter, err := store.ReadListByID(ctx, rl.ID)
	if err != nil || len(rlAfter.BookIDs) != 2 || rlAfter.BookIDs[0] != uBooks[0].ID || rlAfter.BookIDs[1] != uBooks[1].ID {
		t.Fatalf("readlist migration mismatch: err=%v ids=%v", err, rlAfter.BookIDs)
	}

	// Bidirectional progress writeback: reading Vol 01 on union mirrors back to BOTH physical replicas
	pageNum := 7
	inProg := false
	if err := store.UpdateBookReadProgress(ctx, uBooks[0], &inProg, &pageNum); err != nil {
		t.Fatal(err)
	}
	for _, physID := range []string{"b_loc_1", "b_115_1"} {
		p, ok, err := store.BookReadProgress(ctx, physID)
		if err != nil || !ok || p.Page == nil || *p.Page != 7 {
			t.Fatalf("expected physical replica %s progress mirrored to page 7, got ok=%v p=%+v err=%v", physID, ok, p, err)
		}
	}

	// Bangumi lookup sees ONLY the visible union series (not hidden physical sub-library)
	bgmMatches, err := store.LookupSeriesByBangumiSubject(ctx, 777)
	if err != nil || len(bgmMatches) != 1 || bgmMatches[0].SeriesID != uSeries.ID {
		t.Fatalf("LookupSeriesByBangumiSubject(777) = %+v err=%v, want only union series %s", bgmMatches, err, uSeries.ID)
	}

	// Dissolving union library restores physical libraries to visible with preserved progress
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if !store.IsLibraryVisible(ctx, "lib_local") || !store.IsLibraryVisible(ctx, "lib_115") {
		t.Fatalf("expected physical libraries restored to visible after union delete")
	}
	if p, ok, err := store.BookReadProgress(ctx, "b_loc_1"); err != nil || !ok || p.Page == nil || *p.Page != 7 {
		t.Fatalf("expected b_loc_1 progress preserved after dissolving union, got ok=%v p=%+v", ok, p)
	}
}

func TestUnionRefreshDiffZeroMutationAndWinningSourceZipInvalidation(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union_diff.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_a", Name: "上层本地", ProviderType: ProviderLocal,
		RootCID: "local:/a", RootPath: "/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_b", Name: "下层网盘", ProviderType: Provider115,
		RootCID: "cid_b", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	t1 := "2026-01-01T00:00:00Z"
	t2 := "2026-01-02T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at,seen_scan_id) VALUES
('sa','lib_a','Cat/S1','S1','RootA/Cat/S1',0,?,?,?,'s1'),
('sb','lib_b','900','S1','RootB/Cat/S1',0,?,?,?,'s2')`, t1, t1, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
('ba1','sa','lib_a','Cat/S1/01.cbz','Cat/S1','01.cbz',1000,'',?,?,1,?,?,'s1'),
('bb1','sb','lib_b','f1','900','01.cbz',2000,'pk1',?,?,1,?,?,'s2')`,
		t1, t1, t1, t1, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at) VALUES
('ba1','v_a',18,'[]',10,?,?),
('bb1','v_b',24,'[]',10,?,?)`, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "DiffUnion", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}

	// Capture updated_at and shelf_revision right after create.
	var uSeriesID, uBookID, updatedBefore string
	if err := store.DB().QueryRowContext(ctx, `SELECT id, updated_at FROM series WHERE library_id=?`, unionLib.ID).Scan(&uSeriesID, &updatedBefore); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&uBookID); err != nil {
		t.Fatal(err)
	}
	var pageCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, uBookID).Scan(&pageCount); err != nil || pageCount != 18 {
		t.Fatalf("expected inherited page_count=18 from lib_a, got %d err=%v", pageCount, err)
	}

	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	// Warm 0-change refresh MUST NOT touch series.updated_at or shelf_revision.
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("warm no-op refresh mutated shelf_revision: before=%+v after=%+v", revBefore, revAfter)
	}
	var updatedAfter string
	if err := store.DB().QueryRowContext(ctx, `SELECT updated_at FROM series WHERE id=?`, uSeriesID).Scan(&updatedAfter); err != nil {
		t.Fatal(err)
	}
	if updatedAfter != updatedBefore {
		t.Fatalf("warm no-op refresh mutated series.updated_at: %q -> %q", updatedBefore, updatedAfter)
	}

	// Reverse layer order [lib_b, lib_a]: winning source switches from ba1 (18p) to bb1 (24p),
	// so union zip_indexes must refresh to 24p and book size must update to 2000.
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_b", "lib_a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, uBookID).Scan(&pageCount); err != nil || pageCount != 24 {
		t.Fatalf("expected zip_indexes page_count updated to 24 after layer switch, got %d err=%v", pageCount, err)
	}
	var uSize int64
	if err := store.DB().QueryRowContext(ctx, `SELECT size FROM books WHERE id=?`, uBookID).Scan(&uSize); err != nil || uSize != 2000 {
		t.Fatalf("expected union book size=2000 after layer switch, got %d err=%v", uSize, err)
	}

	// Incremental book addition updates rollup columns accurately.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bb2','sb','lib_b','f2','900','02.cbz',3000,'pk2',?,?,2,?,?,'s2')`, t2, t2, t2, t2); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	var booksCnt int
	var sortMod string
	if err := store.DB().QueryRowContext(ctx, `SELECT books_count, sort_modified_at FROM series WHERE id=?`, uSeriesID).Scan(&booksCnt, &sortMod); err != nil {
		t.Fatal(err)
	}
	wantSortMod := "2026-01-02T00:00:00.000Z|2026-01-02T00:00:00.000Z"
	if booksCnt != 2 || sortMod != wantSortMod {
		t.Fatalf("expected rollup books_count=2 sort_modified_at=%s, got count=%d sort_modified_at=%s", wantSortMod, booksCnt, sortMod)
	}

	// DeleteLibrary must reset bulk_mode=0 and bump shelf_revision.
	revPreDel, _ := store.shelfRevision(ctx, true)
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	var bulkMode int
	if err := store.DB().QueryRowContext(ctx, `SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); err != nil || bulkMode != 0 {
		t.Fatalf("expected bulk_mode=0 after DeleteLibrary, got %d err=%v", bulkMode, err)
	}
	revPostDel, _ := store.shelfRevision(ctx, true)
	if revPostDel.catalog <= revPreDel.catalog {
		t.Fatalf("expected shelf_revision.catalog bumped on DeleteLibrary: %+v -> %+v", revPreDel, revPostDel)
	}
}

func TestMigrateLegacyShelfRevisionWithoutBulkMode(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy_v22.db")
	// Simulate an existing v2.2 DB whose shelf_revision has only (id, catalog, progress).
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
CREATE TABLE shelf_revision (id INTEGER PRIMARY KEY CHECK(id=1), catalog INTEGER NOT NULL, progress INTEGER NOT NULL);
INSERT INTO shelf_revision VALUES(1, 42, 7);
`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy DB failed: %v", err)
	}
	defer store.Close()

	var cat, prog, bulk int
	if err := store.DB().QueryRow(`SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&cat, &prog, &bulk); err != nil {
		t.Fatal(err)
	}
	if cat < 42 || prog != 7 || bulk != 0 {
		t.Fatalf("unexpected shelf_revision after migration: cat=%d prog=%d bulk=%d", cat, prog, bulk)
	}
	if !triggerHasBulkGuard(store.DB(), "fk115_books_rollup_upd") || !triggerHasBulkGuard(store.DB(), "fk115_shelf_books_insert") {
		t.Fatalf("expected rollup and shelf triggers upgraded with bulk_mode guard")
	}
}

func TestUnionZipIndexInheritSameSizeOnly(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union_zip_size.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_top", Name: "本地上层", ProviderType: ProviderLocal,
		RootCID: "local:/top", RootPath: "/top", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_bot", Name: "115下层", ProviderType: Provider115,
		RootCID: "cid_bot", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	t1 := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id) VALUES
('st','lib_top','Cat/M','M','Top/Cat/M',0,?,?,'s1'),
('sb','lib_bot','100','M','Bot/Cat/M',0,?,?,'s2')`, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}
	// Vol 01: same size (5000) across layers; only lower layer has zip_indexes (32 pages) -> SHOULD inherit!
	// Vol 02: different size (top=6000, bot=7000); only lower layer has zip_indexes (40 pages) -> MUST NOT inherit!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('bt1','st','lib_top','Cat/M/01.cbz','Cat/M','01.cbz',5000,'',1,?,?,'s1'),
('bt2','st','lib_top','Cat/M/02.cbz','Cat/M','02.cbz',6000,'',2,?,?,'s1'),
('bb1','sb','lib_bot','f1','100','01.cbz',5000,'pk1',1,?,?,'s2'),
('bb2','sb','lib_bot','f2','100','02.cbz',7000,'pk2',2,?,?,'s2')`,
		t1, t1, t1, t1, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at) VALUES
('bb1','v1',32,'[]',10,?,?),
('bb2','v2',40,'[]',10,?,?)`, t1, t1, t1, t1); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "ZipUnion", true, []string{"lib_top", "lib_bot"})
	if err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(books) != 2 {
		t.Fatalf("unexpected union books: len=%d err=%v", len(books), err)
	}
	pagesByName := map[string]int{}
	for _, b := range books {
		pagesByName[b.Name] = b.PageCount
	}
	if pagesByName["01.cbz"] != 32 {
		t.Fatalf("expected same-size lower replica page_count=32 inherited for 01.cbz, got %d", pagesByName["01.cbz"])
	}
	if pagesByName["02.cbz"] != 0 {
		t.Fatalf("expected different-size lower replica page_count NOT inherited for 02.cbz, got %d", pagesByName["02.cbz"])
	}
}

func TestUnionSubLibraryLegacyIDTransparentResolution(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union_alias.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_top", Name: "本地层", ProviderType: ProviderLocal,
		RootCID: "local:/top", RootPath: "/top", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_115", Name: "115层", ProviderType: Provider115,
		RootCID: "cid_115", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := nowText()
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id) VALUES
('s_top','lib_top','Cat/K','K','Top/Cat/K',0,?,?,'s1'),
('s_115','lib_115','100','K','Cloud/Cat/K',0,?,?,'s2')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_top_1','s_top','lib_top','Cat/K/01.cbz','Cat/K','01.cbz',1000,'',1,?,?,'s1'),
('b_top_2','s_top','lib_top','Cat/K/02.cbz','Cat/K','02.cbz',1200,'',2,?,?,'s1'),
('b_115_1','s_115','lib_115','f1','100','01.cbz',1000,'pk1',1,?,?,'s2')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "AliasUnion", true, []string{"lib_top", "lib_115"})
	if err != nil {
		t.Fatal(err)
	}

	// Old physical sub-library series/book IDs transparently resolve to the union series/book.
	uSeries, err := store.SeriesByID(ctx, "s_115")
	if err != nil || uSeries.LibraryID != unionLib.ID || uSeries.ID == "s_115" {
		t.Fatalf("expected s_115 resolved to union series, got %+v err=%v", uSeries, err)
	}
	uBook, err := store.BookByID(ctx, "b_115_1")
	if err != nil || uBook.LibraryID != unionLib.ID || uBook.SeriesID != uSeries.ID || uBook.ID == "b_115_1" {
		t.Fatalf("expected b_115_1 resolved to union book, got %+v err=%v", uBook, err)
	}
	// BooksPage filtered by old physical series ID returns all merged union books (including Vol 02 from top layer).
	books, total, err := store.BooksPage(ctx, BookQuery{SeriesID: "s_115", Unpaged: true})
	if err != nil || total != 2 || len(books) != 2 {
		t.Fatalf("expected 2 merged books via legacy seriesID s_115, got total=%d len=%d err=%v", total, len(books), err)
	}

	// Manually hiding the parent union library must return sql.ErrNoRows for BOTH union and old sub-library IDs.
	disabled := false
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &disabled, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeriesByID(ctx, "s_115"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows when parent union is hidden, got %v", err)
	}
	if _, err := store.BookByID(ctx, "b_115_1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows for book when parent union is hidden, got %v", err)
	}

	// Re-enable union, then manually hide lib_115: old s_115 ID must return ErrNoRows while s_top still resolves.
	enabled := true
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &enabled, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_115", Name: "115层", ProviderType: Provider115,
		RootCID: "cid_115", Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeriesByID(ctx, "s_115"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows when source physical library is manually hidden, got %v", err)
	}
	if sTopResolved, err := store.SeriesByID(ctx, "s_top"); err != nil || sTopResolved.ID != uSeries.ID {
		t.Fatalf("expected enabled source s_top still resolves to union, got %+v err=%v", sTopResolved, err)
	}
}

func TestUnionMaterializesMixedOneShotShapesByPriority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "mixed-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, lib := range []Library{
		{ID: "upper", RootCID: "upper", Enabled: true, OneshotsDirectory: "_oneshots"},
		{ID: "lower", RootCID: "lower", Enabled: true, OneShot: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range []struct {
		lib, series, rel, filename string
		file, override             bool
	}{
		{"upper", "upper-shared", "Upper/Shared", "A.cbz", false, true},
		{"lower", "lower-shared", "Lower/Shared", "B.cbz", false, true},
		{"upper", "upper-single", "Upper/Single", "Only.cbz", false, true},
		{"upper", "upper-conflict", "Upper/Collision.cbz", "Collision.cbz", true, false},
		{"lower", "lower-conflict", "Lower/Collision.cbz", "Different.cbz", false, false},
		{"lower", "lower-exclusive", "Lower/Exclusive.cbz", "Exclusive.cbz", true, false},
	} {
		insertCatalogSeries(t, store, data.lib, data.series, data.series, make([]catalogBookTime, 1))
		if _, err := store.DB().ExecContext(ctx, `UPDATE series SET relative_path=?,one_shot=?,one_shot_override=? WHERE id=?`,
			data.rel, data.file, data.override, data.series); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name=? WHERE series_id=?`, data.filename, data.series); err != nil {
			t.Fatal(err)
		}
	}
	members := []string{"upper", "lower"}
	if _, _, err := store.CreateUnionLibrary(ctx, "Mixed", true, members); !errors.Is(err, ErrUnionOneShotMismatch) {
		t.Fatalf("creating a mixed union returned %v", err)
	}
	// Recreate the stored member shape and settings of an existing mixed library.
	r1aExec(t, store, `UPDATE libraries SET one_shot=0,oneshots_directory='_oneshots' WHERE id='lower'`)
	lib, _, err := store.CreateUnionLibrary(ctx, "Mixed", true, members)
	if err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `UPDATE libraries SET one_shot=1,oneshots_directory='' WHERE id='lower'`)
	stats, err := store.RefreshUnionLibrary(ctx, lib.ID)
	if err != nil || lib.OneShot || stats.SeriesCount != 4 || stats.BooksCount != 5 {
		t.Fatalf("mixed union = %+v, %+v, %v", lib, stats, err)
	}
	shared, err := store.SeriesByID(ctx, mustSeriesIDByCID(t, store, lib.ID, "Shared"))
	if err != nil || shared.EffectiveOneShot() || shared.BooksCount != 2 {
		t.Fatalf("shared ordinary directory = %+v, %v", shared, err)
	}
	single, err := store.SeriesByID(ctx, mustSeriesIDByCID(t, store, lib.ID, "Single"))
	if err != nil || single.OneShot || !single.EffectiveOneShot() {
		t.Fatalf("single-volume directory override = %+v, %v", single, err)
	}
	check := func(seriesID, filename string, file bool) {
		t.Helper()
		series, err := store.SeriesByID(ctx, seriesID)
		if err != nil || series.OneShot != file || series.BooksCount != 1 {
			t.Fatalf("collision winner series = %+v, %v", series, err)
		}
		book, err := store.FirstBookInSeries(ctx, seriesID)
		if err != nil || book.Name != filename {
			t.Fatalf("collision winner volume = %+v, %v", book, err)
		}
	}
	check(mustSeriesIDByCID(t, store, lib.ID, id.OneShotCID("Collision.cbz")), "Collision.cbz", true)
	if _, _, err := store.UpdateUnionLibrary(ctx, lib.ID, nil, nil, []string{"lower", "upper"}); !errors.Is(err, ErrUnionOneShotMismatch) {
		t.Fatalf("editing a mixed union returned %v", err)
	}
	r1aExec(t, store, `UPDATE union_layers SET priority=1-priority WHERE union_library_id=?`, lib.ID)
	if _, err := store.RefreshUnionLibrary(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}
	check(mustSeriesIDByCID(t, store, lib.ID, "Collision.cbz"), "Different.cbz", false)
}

func TestHiddenUnionLayerIsExcludedAndCanBeRestored(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	for _, name := range []string{"Upper", "Lower"} {
		if err := store.UpsertLibrary(ctx, Library{ID: name, Name: name, RootCID: name, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	sid, upper := seedRegroupSeries(t, store, "Upper", "work", "Upper/Work", "Shared.cbz", "Exclusive.cbz")
	_, lower := seedRegroupSeries(t, store, "Lower", "work", "Lower/Work", "Shared.cbz")
	lib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"Upper", "Lower"})
	if err != nil {
		t.Fatal(err)
	}
	seedRegroupState(t, store, upper[1], sid, "index")
	shared := mustBookIDByFileID(t, store, lib.ID, "Work\x00Shared.cbz")
	exclusive := mustBookIDByFileID(t, store, lib.ID, "Work\x00Exclusive.cbz")
	disabled := false
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "Upper", nil, &disabled, nil, nil); err != nil {
		t.Fatal(err)
	}
	sources, _, err := store.UnionBookSourceBooks(ctx, shared)
	if err != nil || len(sources) != 1 || sources[0].ID != lower[0] {
		t.Fatalf("source books after hiding upper = %+v, %v", sources, err)
	}
	if _, err := store.BookByID(ctx, exclusive); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("exclusive volume on hidden layer = %v", err)
	}
	assertRegroupState(t, store, upper[1], sid, "work", "index")
	enabled := true
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "Upper", nil, &enabled, nil, nil); err != nil {
		t.Fatal(err)
	}
	sources, _, err = store.UnionBookSourceBooks(ctx, shared)
	if err != nil || len(sources) != 2 || sources[0].ID != upper[0] {
		t.Fatalf("source books after enabling upper = %+v, %v", sources, err)
	}
	exclusiveRestored := mustBookIDByFileID(t, store, lib.ID, "Work\x00Exclusive.cbz")
	if book, err := store.BookByID(ctx, exclusiveRestored); err != nil || book.PageCount != 9 {
		t.Fatalf("restored exclusive volume = %+v, %v", book, err)
	}
}

func TestUnionRefreshInheritsBookMetadataIncrementally(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union_book_meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	for _, lib := range []Library{
		{ID: "lib_top", Name: "Top", ProviderType: ProviderLocal, RootCID: "local:/top", RootPath: "/top", Enabled: true},
		{ID: "lib_bot", Name: "Bot", ProviderType: Provider115, RootCID: "cid_bot", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := nowText()
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id) VALUES
('s_top','lib_top','Cat/Work','Work','Top/Cat/Work',0,?,?,'s1'),
('s_bot','lib_bot','100','Work','Bot/Cat/Work',0,?,?,'s2')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_t1','s_top','lib_top','Cat/Work/01.cbz','Cat/Work','01.cbz',1000,'',1,?,?,'s1'),
('b_b1','s_bot','lib_bot','f1','100','01.cbz',1000,'pk1',1,?,?,'s2'),
('b_b2','s_bot','lib_bot','f2','100','02.cbz',2000,'pk2',2,?,?,'s2'),
('b_t3','s_top','lib_top','Cat/Work/03.cbz','Cat/Work','03.cbz',3000,'',3,?,?,'s1'),
('b_b3','s_bot','lib_bot','f3','100','03.cbz',3500,'pk3',3,?,?,'s2'),
('b_t4','s_top','lib_top','Cat/Work/04.cbz','Cat/Work','04.cbz',4000,'',4,?,?,'s1')`,
		now, now, now, now, now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	lock := true
	topTitle := "Top Vol 1"
	topSort := 1.5
	if err := store.PatchBookMetadata(ctx, "b_t1", BookMetadataPatch{
		Title:     &topTitle,
		TitleLock: &lock,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, "b_t1", BookScrapedMetadata{
		Summary:          "Top Summary",
		Number:           "1",
		NumberSort:       &topSort,
		Authors:          []Author{{Name: "Top Author", Role: "writer"}},
		Tags:             []string{"TopTag"},
		Links:            []Link{{Label: "Top", URL: "https://top.example.test/1"}},
		SeriesGroup:      "GroupTop",
		StoryArc:         "ArcTop",
		StoryArcNumber:   "1",
		ComicInfoVersion: "v_top_1",
		ComicInfoStatus:  "parsed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, "b_b1", BookScrapedMetadata{
		Title:            "Bot Vol 1",
		Summary:          "Bot Summary",
		ISBN:             "978-BOT-1",
		BgmSubjectID:     888,
		MatchOrigin:      "auto",
		ComicInfoVersion: "v_bot_1",
		ComicInfoStatus:  "parsed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, "b_b2", BookScrapedMetadata{
		Title:            "Bot Vol 2",
		ComicInfoVersion: "v_bot_2",
		ComicInfoStatus:  "parsed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, "b_b3", BookScrapedMetadata{
		Title:            "Bot Vol 3",
		ComicInfoVersion: "v_bot_3",
		ComicInfoStatus:  "parsed",
	}); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "MetaUnion", true, []string{"lib_top", "lib_bot"})
	if err != nil {
		t.Fatal(err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(uBooks) != 4 {
		t.Fatalf("union books = %+v, err=%v", uBooks, err)
	}
	byName := make(map[string]Book, len(uBooks))
	for _, b := range uBooks {
		byName[b.Name] = b
	}

	m1, ok1, err := store.BookMetadataByID(ctx, byName["01.cbz"].ID)
	if err != nil || !ok1 || m1.Title != "Top Vol 1" || !m1.TitleLock || m1.Summary != "Top Summary" ||
		m1.NumberSort == nil || *m1.NumberSort != 1.5 || m1.ISBN != "978-BOT-1" || m1.BgmSubjectID != 888 ||
		!slices.Equal(m1.Tags, []string{"TopTag"}) || m1.ComicInfoVersion != "v_top_1" || m1.ComicInfoStatus != "parsed" {
		t.Fatalf("inherited 01.cbz metadata = %+v, ok=%v err=%v", m1, ok1, err)
	}

	m2, ok2, err := store.BookMetadataByID(ctx, byName["02.cbz"].ID)
	if err != nil || !ok2 || m2.Title != "Bot Vol 2" || m2.ComicInfoVersion != "v_bot_2" || m2.ComicInfoStatus != "parsed" {
		t.Fatalf("inherited 02.cbz metadata = %+v, ok=%v err=%v", m2, ok2, err)
	}

	// b_t3 is the active source without metadata; b_b3 supplies title while ComicInfo status remains unset for b_t3.
	m3, ok3, err := store.BookMetadataByID(ctx, byName["03.cbz"].ID)
	if err != nil || !ok3 || m3.Title != "Bot Vol 3" || m3.ComicInfoVersion != "" || m3.ComicInfoStatus != "" {
		t.Fatalf("inherited 03.cbz metadata = %+v, ok=%v err=%v", m3, ok3, err)
	}

	// Warm no-op refresh must not bump shelf_revision.
	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("warm refresh bumped shelf_revision: %+v -> %+v", revBefore, revAfter)
	}

	// Union manual overrides (locked Title + explicit empty Summary) stay protected during incremental refresh.
	customTitle := "Union Custom 4"
	emptySummary := ""
	if err := store.PatchBookMetadata(ctx, byName["04.cbz"].ID, BookMetadataPatch{
		Title:     &customTitle,
		TitleLock: &lock,
		Summary:   &emptySummary,
	}); err != nil {
		t.Fatal(err)
	}
	sort4 := 4.5
	if err := store.UpsertBookScrapedMetadata(ctx, "b_t4", BookScrapedMetadata{
		Title:            "Phys Vol 4",
		Summary:          "Phys Summary 4",
		ISBN:             "978-4",
		NumberSort:       &sort4,
		ComicInfoVersion: "v_top_4",
		ComicInfoStatus:  "parsed",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	m4, ok4, err := store.BookMetadataByID(ctx, byName["04.cbz"].ID)
	if err != nil || !ok4 || m4.Title != customTitle || !m4.TitleLock ||
		m4.Summary != "" || !m4.HasSummary() ||
		m4.ISBN != "978-4" || m4.NumberSort == nil || *m4.NumberSort != 4.5 ||
		m4.ComicInfoVersion != "v_top_4" || m4.ComicInfoStatus != "parsed" {
		t.Fatalf("incremental 04.cbz merge = %+v, ok=%v err=%v", m4, ok4, err)
	}
}

func TestUnionLargeIncrementalRefreshMatchesSingleTransaction(t *testing.T) {
	t.Parallel()
	const existingBooks, addedBooks = 1200, 125
	type projection struct {
		volume, sources, title, comicInfo string
		size                              int64
		order                             float64
	}
	refreshFixture := func(t *testing.T, chunked bool) ([]projection, UnionRefreshStats) {
		t.Helper()
		store := openR1AStore(t)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		for _, member := range []string{"top", "backup"} {
			if err := store.UpsertLibrary(ctx, Library{ID: member, Name: member, RootCID: member, Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}
		r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('top-series','top','work','Work','Top/Work','time','time','scan');
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT 'top-'||i,'top-series','top','top-'||i,'work',printf('vol-%04d.cbz',i),100,'',i,'time','time','scan' FROM n;
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('top-obsolete','top-series','top','obsolete','work','obsolete.cbz',10,'',1,'time','time','scan');
INSERT INTO book_metadata(book_id,title,comicinfo_version,comicinfo_status,updated_at)
VALUES('top-1','Inherited title','old-version','parsed','time');`, existingBooks)
		union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"top", "backup"})
		if err != nil {
			t.Fatal(err)
		}
		r1aExec(t, store, `
DELETE FROM books WHERE id IN ('top-obsolete','top-2');
UPDATE books SET size=200 WHERE library_id='top';
UPDATE book_metadata SET comicinfo_version='new-version' WHERE book_id='top-1';
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('backup-series','backup','work','Work','Backup/Work','time','time','scan');
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES('backup-series','Inherited series',1,'time');
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT 'backup-'||i,'backup-series','backup','backup-'||i,'work',printf('vol-%04d.cbz',i),50,'',i,'time','time','scan' FROM n;
INSERT INTO book_metadata(book_id,title,comicinfo_version,comicinfo_status,updated_at)
VALUES('backup-2','Replacement title','backup-version','parsed','time'),
 ('backup-1201','Standalone title','standalone-version','parsed','time');`, existingBooks+addedBooks)
		r1aExec(t, store, `
CREATE TABLE fixture_checkpoints(changed INTEGER NOT NULL, incomplete INTEGER NOT NULL, hidden INTEGER NOT NULL);
CREATE TABLE fixture_writer(value INTEGER NOT NULL);
INSERT INTO fixture_writer VALUES(0);
CREATE TRIGGER fixture_union_checkpoints AFTER UPDATE OF bulk_mode ON shelf_revision
WHEN OLD.bulk_mode=1 AND NEW.bulk_mode=0
BEGIN
 INSERT INTO fixture_checkpoints
 SELECT count(*) FILTER (WHERE b.size<>100 AND b.name<>'obsolete.cbz'),
        count(*) FILTER (WHERE b.size<>100 AND b.name<>'obsolete.cbz' AND b.size IS NOT (
          SELECT bs.source_size FROM union_book_sources bs WHERE bs.union_book_id=b.id ORDER BY bs.priority LIMIT 1
        )),
        min(coalesce(sm.is_nsfw,0))
 FROM books b JOIN libraries l ON l.id=b.library_id AND l.provider_type='union'
 LEFT JOIN series_metadata sm ON sm.series_id=b.series_id;
END;`)
		var stats UnionRefreshStats
		if chunked {
			// Keep an independent reader/writer active as the refresh releases the WAL write lock.
			writer, connErr := store.DB().Conn(ctx)
			if connErr != nil {
				t.Fatal(connErr)
			}
			defer writer.Close()
			if _, err := writer.ExecContext(ctx, `PRAGMA busy_timeout=15000`); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			finished := make(chan struct{})
			writerDone := make(chan error, 1)
			go func() {
				ticker := time.NewTicker(5 * time.Millisecond)
				defer ticker.Stop()
				for {
					if _, err := writer.ExecContext(ctx, `UPDATE fixture_writer SET value=value+1`); err != nil {
						writerDone <- err
						return
					}
					var checkpointCount int
					if err := writer.QueryRowContext(ctx, `SELECT count(*) FROM fixture_checkpoints`).Scan(&checkpointCount); err != nil {
						writerDone <- err
						return
					}
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-finished:
						writerDone <- nil
						return
					case <-ticker.C:
					case <-ctx.Done():
						writerDone <- ctx.Err()
						return
					}
				}
			}()
			select {
			case <-started:
			case err := <-writerDone:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stats, err = store.RefreshUnionLibrary(ctx, union.ID)
			close(finished)
			if writerErr := <-writerDone; writerErr != nil {
				t.Fatalf("competing catalog read/short write: %v", writerErr)
			}
		} else {
			tx, beginErr := store.DB().BeginTx(ctx, nil)
			if beginErr != nil {
				t.Fatal(beginErr)
			}
			defer func() { _ = tx.Rollback() }()
			stats, err = store.refreshUnionLibrary(ctx, union.ID, tx)
		}
		if err != nil {
			t.Fatal(err)
		}
		if stats.SeriesCount != 1 || stats.BooksCount != existingBooks+addedBooks || stats.RemovedStaleBooks != 1 {
			t.Fatalf("incremental stats = %+v", stats)
		}
		var invalid, partial, full int
		if err := store.DB().QueryRowContext(ctx, `
SELECT count(*) FILTER (WHERE incomplete<>0 OR hidden<>1),
       count(*) FILTER (WHERE changed>0 AND changed<?),
       count(*) FILTER (WHERE changed=?)
FROM fixture_checkpoints`, existingBooks+addedBooks, existingBooks+addedBooks).Scan(&invalid, &partial, &full); err != nil {
			t.Fatal(err)
		}
		if invalid != 0 || (partial > 0) != chunked || full == 0 {
			t.Fatalf("chunked=%v incomplete checkpoints=%d partial=%d full=%d", chunked, invalid, partial, full)
		}
		var dirty int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM union_book_metadata_dirty WHERE library_id=?`, union.ID).Scan(&dirty); err != nil || dirty != 0 {
			t.Fatalf("union book metadata dirty rows=%d, err=%v", dirty, err)
		}
		var bulkMode bool
		if err := store.DB().QueryRowContext(ctx, `SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); err != nil || bulkMode {
			t.Fatalf("bulk mode=%v, err=%v", bulkMode, err)
		}

		rows, err := store.DB().QueryContext(ctx, `
SELECT b.name,b.size,b.number_sort,
 (SELECT group_concat(source_book_id, ',' ORDER BY priority) FROM union_book_sources WHERE union_book_id=b.id),
 coalesce(bm.title,''),coalesce(bm.comicinfo_version,'')
FROM books b LEFT JOIN book_metadata bm ON bm.book_id=b.id WHERE b.library_id=? ORDER BY b.name`, union.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var snapshot []projection
		for rows.Next() {
			var p projection
			if err := rows.Scan(&p.volume, &p.size, &p.order, &p.sources, &p.title, &p.comicInfo); err != nil {
				t.Fatal(err)
			}
			snapshot = append(snapshot, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(snapshot) != existingBooks+addedBooks ||
			snapshot[0] != (projection{"vol-0001.cbz", "top-1,backup-1", "Inherited title", "new-version", 200, 1}) ||
			snapshot[1] != (projection{"vol-0002.cbz", "backup-2", "Replacement title", "backup-version", 50, 2}) ||
			snapshot[1200] != (projection{"vol-1201.cbz", "backup-1201", "Standalone title", "standalone-version", 50, 1201}) {
			t.Fatalf("unexpected result for updated, replaced or new books")
		}
		stats.UnionLibraryID = ""
		return snapshot, stats
	}
	got, gotStats := refreshFixture(t, true)
	want, wantStats := refreshFixture(t, false)
	if gotStats != wantStats || !slices.Equal(got, want) {
		t.Fatalf("chunked refresh diverged from the single-transaction path: stats %+v vs %+v", gotStats, wantStats)
	}
}

func TestUpdateUnionLibraryRenameOnlySkipsRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, member := range []string{"m1", "m2"} {
		if err := store.UpsertLibrary(ctx, Library{ID: member, Name: member, RootCID: member, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	now := nowText()
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','m1','w1','Work 1','m1/Work 1',?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','m1','f1','w1','01.cbz',100,'',1,?,?,'scan');`, now, now, now, now)

	union, _, err := store.CreateUnionLibrary(ctx, "Union Old", true, []string{"m1", "m2"})
	if err != nil {
		t.Fatal(err)
	}

	// Add a new physical series after union creation without refreshing; a rename-only update must NOT trigger refresh.
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s2','m2','w2','Work 2','m2/Work 2',?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b2','s2','m2','f2','w2','01.cbz',100,'',1,?,?,'scan');`, now, now, now, now)

	newName := "Union Renamed"
	updated, stats, _, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, &newName, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != newName || stats.SeriesCount != 0 || stats.BooksCount != 0 {
		t.Fatalf("rename-only unexpectedly ran refresh: lib=%+v stats=%+v", updated, stats)
	}
	var unionSeriesCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, union.ID).Scan(&unionSeriesCount); err != nil || unionSeriesCount != 1 {
		t.Fatalf("rename-only swept unrefreshed physical series: count=%d err=%v", unionSeriesCount, err)
	}

	// Passing identical member order + identical one_shot with another rename must ALSO skip refresh.
	newName2 := "Union Renamed Again"
	oneShot := false
	updated2, stats2, _, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, &newName2, nil, []string{"m1", "m2"}, &oneShot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated2.Name != newName2 || stats2.SeriesCount != 0 {
		t.Fatalf("no-op layer/one-shot rename ran refresh: lib=%+v stats=%+v", updated2, stats2)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, union.ID).Scan(&unionSeriesCount); err != nil || unionSeriesCount != 1 {
		t.Fatalf("no-op layer rename swept unrefreshed physical series: count=%d err=%v", unionSeriesCount, err)
	}

	// Reordering layers MUST run refresh and pick up Work 2.
	_, stats3, _, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, []string{"m2", "m1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats3.SeriesCount != 2 || stats3.BooksCount != 2 {
		t.Fatalf("layer reorder did not refresh union: stats=%+v", stats3)
	}
}

func TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, member := range []string{"top", "bot"} {
		if err := store.UpsertLibrary(ctx, Library{ID: member, Name: member, RootCID: member, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	const modTime = "2026-01-02T03:04:05Z"
	now := nowText()

	// Seed 3 series:
	// - WorkA: both top & bot have books; tests sparse bindings/covers, zip version + payload,
	//   progress newer-wins & tombstones, and volume-level NSFW over non-NSFW series_metadata.
	// - WorkB: no physical series_metadata row at all, only a volume with bgm_is_nsfw=1.
	// - WorkC: union nsfw_lock=1 protects is_nsfw=0 against physical volume bgm_is_nsfw=1.
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES
('s_top_a','top','wa','WorkA','top/WorkA',?,?,'scan'),
('s_bot_a','bot','wa','WorkA','bot/WorkA',?,?,'scan'),
('s_top_b','top','wb','WorkB','top/WorkB',?,?,'scan'),
('s_top_c','top','wc','WorkC','top/WorkC',?,?,'scan')`,
		now, now, now, now, now, now, now, now)
	r1aExec(t, store, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_top_a1','s_top_a','top','phys-top-a1','wa','01.cbz',100,'','sha-a1',?,1,?,?,'scan'),
('b_bot_a1','s_bot_a','bot','phys-bot-a1','wa','01.cbz',100,'','sha-a1',?,1,?,?,'scan'),
('b_top_a2','s_top_a','top','phys-top-a2','wa','02.cbz',200,'','sha-a2',?,2,?,?,'scan'),
('b_top_a3','s_top_a','top','phys-top-a3','wa','03.cbz',300,'','sha-a3',?,3,?,?,'scan'),
('b_top_a4','s_top_a','top','phys-top-a4','wa','04.cbz',400,'','sha-a4',?,4,?,?,'scan'),
('b_top_b1','s_top_b','top','phys-top-b1','wb','01.cbz',100,'','sha-b1',?,1,?,?,'scan'),
('b_top_c1','s_top_c','top','phys-top-c1','wc','01.cbz',100,'','sha-c1',?,1,?,?,'scan')`,
		modTime, now, now, modTime, now, now, modTime, now, now, modTime, now, now, modTime, now, now, modTime, now, now, modTime, now, now)

	// 1. Sparse source bindings & cover candidates across top (prio 0) and bot (prio 1).
	r1aExec(t, store, `
INSERT INTO series_source_bindings(series_id,source_id,entry_id,match_origin,confidence,source_generation,updated_at) VALUES
('s_top_a','shared_src','top-entry','manual',1.0,'g1',?),
('s_bot_a','shared_src','bot-entry','auto',0.8,'g1',?),
('s_bot_a','bot_only_src','bot-only','auto',0.9,'g1',?)`, now, now, now)
	r1aExec(t, store, `
INSERT INTO series_cover_candidates(series_id,source_id,entry_id,cover_kind,cover_ref,is_nsfw,nsfw_known,rank_order,source_generation,updated_at) VALUES
('s_top_a','shared_src','top-entry','imported_file','/covers/top.jpg',0,1,1,'g1',?),
('s_bot_a','shared_src','bot-entry','imported_file','/covers/bot.jpg',0,1,1,'g1',?),
('s_bot_a','bot_only_src','bot-only','imported_file','/covers/bot-only.jpg',0,1,2,'g1',?)`, now, now, now)
	r1aExec(t, store, `
INSERT INTO book_source_bindings(book_id,source_id,series_entry_id,entry_id,match_origin,confidence,source_generation,updated_at) VALUES
('b_top_a1','shared_src','s1','top-vol1','manual',1.0,'g1',?),
('b_bot_a1','shared_src','s1','bot-vol1','auto',0.8,'g1',?),
('b_bot_a1','bot_only_src','s2','bot-only-vol1','auto',0.9,'g1',?)`, now, now, now)
	r1aExec(t, store, `
INSERT INTO book_cover_candidates(book_id,source_id,series_entry_id,entry_id,cover_kind,cover_ref,is_nsfw,nsfw_known,rank_order,source_generation,updated_at) VALUES
('b_top_a1','shared_src','s1','top-vol1','imported_file','/covers/vol-top.jpg',0,1,1,'g1',?),
('b_bot_a1','shared_src','s1','bot-vol1','imported_file','/covers/vol-bot.jpg',0,1,1,'g1',?),
('b_bot_a1','bot_only_src','s2','bot-only-vol1','imported_file','/covers/vol-bot-only.jpg',0,1,2,'g1',?)`, now, now, now)

	// 2. Physical zip_indexes with physical version & real page JSON.
	const realIndexJSON = `[{"name":"001.jpg","size":123}]`
	r1aExec(t, store, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
VALUES('b_top_a1','phys-top-a1:zip:100:sha-a1:2026-01-02T03:04:05Z',1,?,4200,?,?)`, realIndexJSON, now, now)

	// 3. Volume-level NSFW metadata.
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES('s_top_a','WorkA',0,?)`, now)
	r1aExec(t, store, `INSERT INTO book_metadata(book_id,bgm_is_nsfw,updated_at) VALUES ('b_top_a1',1,?),('b_top_b1',1,?),('b_top_c1',1,?)`, now, now, now)

	union, _, err := store.CreateUnionLibrary(ctx, "UnionFull", true, []string{"top", "bot"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesA := mustSeriesIDByCID(t, store, union.ID, "WorkA")
	uSeriesB := mustSeriesIDByCID(t, store, union.ID, "WorkB")
	uSeriesC := mustSeriesIDByCID(t, store, union.ID, "WorkC")
	uBookA1 := mustBookIDByFileID(t, store, union.ID, "WorkA\x0001.cbz")
	uBookA2 := mustBookIDByFileID(t, store, union.ID, "WorkA\x0002.cbz")
	uBookA3 := mustBookIDByFileID(t, store, union.ID, "WorkA\x0003.cbz")
	uBookA4 := mustBookIDByFileID(t, store, union.ID, "WorkA\x0004.cbz")

	// Verify sparse bindings & cover candidates inherited by priority without losing lower-layer distinct sources.
	var sTopRef, sBotRef, bTopRef, bBotRef string
	if err := store.DB().QueryRowContext(ctx, `SELECT cover_ref FROM series_cover_candidates WHERE series_id=? AND source_id='shared_src'`, uSeriesA).Scan(&sTopRef); err != nil || sTopRef != "/covers/top.jpg" {
		t.Fatalf("union shared series cover candidate = %q, err=%v", sTopRef, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT cover_ref FROM series_cover_candidates WHERE series_id=? AND source_id='bot_only_src'`, uSeriesA).Scan(&sBotRef); err != nil || sBotRef != "/covers/bot-only.jpg" {
		t.Fatalf("union bot_only series cover candidate = %q, err=%v", sBotRef, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT cover_ref FROM book_cover_candidates WHERE book_id=? AND source_id='shared_src'`, uBookA1).Scan(&bTopRef); err != nil || bTopRef != "/covers/vol-top.jpg" {
		t.Fatalf("union shared book cover candidate = %q, err=%v", bTopRef, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT cover_ref FROM book_cover_candidates WHERE book_id=? AND source_id='bot_only_src'`, uBookA1).Scan(&bBotRef); err != nil || bBotRef != "/covers/vol-bot-only.jpg" {
		t.Fatalf("union bot_only book cover candidate = %q, err=%v", bBotRef, err)
	}
	var sBindingEntry, bBindingEntry string
	if err := store.DB().QueryRowContext(ctx, `SELECT entry_id FROM series_source_bindings WHERE series_id=? AND source_id='shared_src'`, uSeriesA).Scan(&sBindingEntry); err != nil || sBindingEntry != "top-entry" {
		t.Fatalf("union shared series binding = %q, err=%v", sBindingEntry, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT entry_id FROM book_source_bindings WHERE book_id=? AND source_id='bot_only_src'`, uBookA1).Scan(&bBindingEntry); err != nil || bBindingEntry != "bot-only-vol1" {
		t.Fatalf("union bot_only book binding = %q, err=%v", bBindingEntry, err)
	}

	// Verify zip_indexes uses union book's own archive.BookVersion and real index_json.
	uBook, err := store.BookByIDAny(ctx, uBookA1)
	if err != nil {
		t.Fatal(err)
	}
	wantUnionVersion := "WorkA\x0001.cbz:zip:100:sha-a1:2026-01-02T03:04:05Z"
	var gotVersion, gotJSON string
	var gotPages int
	if err := store.DB().QueryRowContext(ctx, `SELECT version, page_count, index_json FROM zip_indexes WHERE book_id=?`, uBook.ID).Scan(&gotVersion, &gotPages, &gotJSON); err != nil {
		t.Fatal(err)
	}
	if gotVersion != wantUnionVersion || gotPages != 1 || gotJSON != realIndexJSON {
		t.Fatalf("union zip_indexes = (ver=%q, pages=%d, json=%q), want (%q, 1, %q)", gotVersion, gotPages, gotJSON, wantUnionVersion, realIndexJSON)
	}
	if raw, ok, err := store.ArchiveIndexRawForVersion(ctx, uBook.ID, wantUnionVersion); err != nil || !ok || raw != realIndexJSON {
		t.Fatalf("ArchiveIndexRawForVersion = (%q, %v, %v)", raw, ok, err)
	}
	// Defensive guard: a stub "[]" row with page_count > 0 must be treated as a cache miss.
	r1aExec(t, store, `UPDATE zip_indexes SET index_json='[]' WHERE book_id=?`, uBook.ID)
	if _, ok, err := store.ArchiveIndexRawForVersion(ctx, uBook.ID, wantUnionVersion); err != nil || ok {
		t.Fatalf("expected stub [] zip_indexes with page_count>0 to return miss, got ok=%v err=%v", ok, err)
	}

	// Verify volume-level NSFW propagated to both WorkA (existing non-NSFW series_metadata)
	// and WorkB (no physical series_metadata row at all).
	for _, sid := range []string{uSeriesA, uSeriesB} {
		var isNSFW int
		if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, sid).Scan(&isNSFW); err != nil || isNSFW != 1 {
			t.Fatalf("union series %s is_nsfw = %d, err=%v, want 1", sid, isNSFW, err)
		}
	}
	// Lock WorkC as SFW (nsfw_lock=1, is_nsfw=0) and refresh -> lock MUST be respected.
	r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=0, nsfw_lock=1 WHERE series_id=?`, uSeriesC)

	// 4. Progress newer-wins + tombstone filtering on BOTH book_read_progress and book_page_progress.
	// uBookA1: older union (page 2 @ Jan 01), newer physical (page 5 @ Jan 02) -> union updates to page 5.
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES
('admin',?,?,0,2,'2026-01-01T00:00:00Z'),
('admin','b_top_a1','s_top_a',0,5,'2026-01-02T00:00:00Z'),
('admin',?,?,0,9,'2026-01-05T00:00:00Z'),
('admin','b_top_a2','s_top_a',0,4,'2026-01-03T00:00:00Z'),
('admin','b_top_a3','s_top_a',1,10,'2026-01-09T00:00:00Z'),
('admin','b_top_a4','s_top_a',0,7,'2026-01-11T00:00:00Z')`,
		uBookA1, uSeriesA, uBookA2, uSeriesA)
	// uBookA3: union tombstone (Jan 10) blocks older physical read+page progress (Jan 09).
	// uBookA4: union tombstone (Jan 10), strictly newer physical progress (Jan 11) -> inherits & clears tombstone.
	r1aExec(t, store, `INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at) VALUES
('admin',?,?,'2026-01-10T00:00:00Z'),
('admin',?,?,'2026-01-10T00:00:00Z')`, uBookA3, uSeriesA, uBookA4, uSeriesA)
	r1aExec(t, store, `INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at) VALUES
('admin','b_top_a3','s_top_a',6,6,10,'2026-01-09T00:00:00Z'),
('admin','b_top_a4','s_top_a',7,7,12,'2026-01-11T00:00:00Z')`)

	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}

	// Check WorkC nsfw_lock respected.
	var cNSFW int
	if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, uSeriesC).Scan(&cNSFW); err != nil || cNSFW != 0 {
		t.Fatalf("locked WorkC is_nsfw = %d, err=%v, want 0", cNSFW, err)
	}
	// Check uBookA1 updated to page 5.
	p1, ok1, err := store.BookReadProgress(ctx, uBookA1)
	if err != nil || !ok1 || p1.Page == nil || *p1.Page != 5 {
		t.Fatalf("uBookA1 progress = %+v (ok=%v err=%v), want page 5", p1, ok1, err)
	}
	// Check uBookA2 stayed at page 9.
	p2, ok2, err := store.BookReadProgress(ctx, uBookA2)
	if err != nil || !ok2 || p2.Page == nil || *p2.Page != 9 {
		t.Fatalf("uBookA2 progress = %+v (ok=%v err=%v), want page 9", p2, ok2, err)
	}
	// Check uBookA3 neither book_read_progress nor book_page_progress resurrected past tombstone.
	if _, ok3, err := store.BookReadProgress(ctx, uBookA3); err != nil || ok3 {
		t.Fatalf("uBookA3 read progress resurrected past tombstone: ok=%v err=%v", ok3, err)
	}
	if _, ok3p, err := store.BookPageProgress(ctx, uBookA3); err != nil || ok3p {
		t.Fatalf("uBookA3 page progress resurrected past tombstone: ok=%v err=%v", ok3p, err)
	}
	// Check uBookA4 inherited newer progress AND cleared stale tombstone.
	p4, ok4, err := store.BookReadProgress(ctx, uBookA4)
	if err != nil || !ok4 || p4.Page == nil || *p4.Page != 7 {
		t.Fatalf("uBookA4 read progress = %+v (ok=%v err=%v), want page 7", p4, ok4, err)
	}
	pp4, ok4p, err := store.BookPageProgress(ctx, uBookA4)
	if err != nil || !ok4p || pp4.LastLoadedPage != 7 {
		t.Fatalf("uBookA4 page progress = %+v (ok=%v err=%v), want page 7", pp4, ok4p, err)
	}
	var tomb4 int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress_tombstones WHERE user_id='admin' AND book_id=?`, uBookA4).Scan(&tomb4); err != nil || tomb4 != 0 {
		t.Fatalf("superseded tombstone for uBookA4 was not cleared: count=%d err=%v", tomb4, err)
	}
}

func TestUnionChunkedProgressInheritAtomicTombstoneGuard(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union-tombstone-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "phys", Name: "Physical", ProviderType: ProviderLocal, RootCID: "local:/phys", RootPath: "/phys", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	r1aExec(t, store, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_phys','phys','s_phys','GuardWork','phys/GuardWork',3,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`)
	r1aExec(t, store, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_old','s_phys','phys','GuardWork/01.cbz','s_phys','','01.cbz',100,1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b_eq','s_phys','phys','GuardWork/02.cbz','s_phys','','02.cbz',100,2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b_new','s_phys','phys','GuardWork/03.cbz','s_phys','','03.cbz',100,3,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`)

	union, _, err := store.CreateUnionLibrary(ctx, "GuardUnion", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries := mustSeriesIDByCID(t, store, union.ID, "GuardWork")
	uBookOld := mustBookIDByFileID(t, store, union.ID, "GuardWork\x0001.cbz")
	uBookEq := mustBookIDByFileID(t, store, union.ID, "GuardWork\x0002.cbz")
	uBookNew := mustBookIDByFileID(t, store, union.ID, "GuardWork\x0003.cbz")

	// Physical source has read + page progress for all 3 books.
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES
('admin','b_old','s_phys',0,4,'2026-01-09T00:00:00Z'),
('admin','b_eq','s_phys',0,5,'2026-01-10T00:00:00Z'),
('admin','b_new','s_phys',0,6,'2026-01-11T00:00:00Z')`)
	r1aExec(t, store, `INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at) VALUES
('admin','b_old','s_phys',4,4,20,'2026-01-09T00:00:00Z'),
('admin','b_eq','s_phys',5,5,20,'2026-01-10T00:00:00Z'),
('admin','b_new','s_phys',6,6,20,'2026-01-11T00:00:00Z')`)

	// Simulate the exact chunked-refresh race:
	// inheritUnionProgressChunked reads candidate snapshots first (seeing NO tombstones yet),
	// and BEFORE the chunk write transaction executes, the user concurrently resets progress
	// (writing tombstones at 2026-01-10T00:00:00Z for all 3 union books).
	tombstonesInjected := false
	_, err = inheritUnionProgressChunked(ctx, store.DB(), union.ID, func(fn func(*sql.Tx, func() error) (bool, bool, error)) error {
		if !tombstonesInjected {
			tombstonesInjected = true
			r1aExec(t, store, `INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at) VALUES
('admin',?,?,'2026-01-10T00:00:00Z'),
('admin',?,?,'2026-01-10T00:00:00Z'),
('admin',?,?,'2026-01-10T00:00:00Z')`, uBookOld, uSeries, uBookEq, uSeries, uBookNew, uSeries)
		}
		return store.WithTx(ctx, func(tx *sql.Tx) error {
			_, _, txErr := fn(tx, func() error { return nil })
			return txErr
		})
	})
	if err != nil {
		t.Fatalf("inheritUnionProgressChunked: %v", err)
	}

	// Candidate older than tombstone (Jan 09 < Jan 10) and equal to tombstone (Jan 10 == Jan 10)
	// MUST be blocked in both book_read_progress and book_page_progress, keeping tombstones intact.
	for _, bid := range []string{uBookOld, uBookEq} {
		if p, ok, err := store.BookReadProgress(ctx, bid); err != nil || ok {
			t.Fatalf("book %s read progress resurrected past concurrent tombstone: ok=%v p=%+v err=%v", bid, ok, p, err)
		}
		if pp, ok, err := store.BookPageProgress(ctx, bid); err != nil || ok {
			t.Fatalf("book %s page progress resurrected past concurrent tombstone: ok=%v pp=%+v err=%v", bid, ok, pp, err)
		}
		var tombCount int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress_tombstones WHERE user_id='admin' AND book_id=?`, bid).Scan(&tombCount); err != nil || tombCount != 1 {
			t.Fatalf("book %s tombstone was erroneously deleted: count=%d err=%v", bid, tombCount, err)
		}
	}

	// Candidate strictly newer than tombstone (Jan 11 > Jan 10) MUST be written and clear stale tombstone.
	pNew, okNew, err := store.BookReadProgress(ctx, uBookNew)
	if err != nil || !okNew || pNew.Page == nil || *pNew.Page != 6 {
		t.Fatalf("uBookNew read progress = %+v (ok=%v err=%v), want page 6", pNew, okNew, err)
	}
	ppNew, okNewP, err := store.BookPageProgress(ctx, uBookNew)
	if err != nil || !okNewP || ppNew.LastLoadedPage != 6 {
		t.Fatalf("uBookNew page progress = %+v (ok=%v err=%v), want page 6", ppNew, okNewP, err)
	}
	var newTomb int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress_tombstones WHERE user_id='admin' AND book_id=?`, uBookNew).Scan(&newTomb); err != nil || newTomb != 0 {
		t.Fatalf("uBookNew stale tombstone was not cleared: count=%d err=%v", newTomb, err)
	}
}

func TestUnionFullMigrationCollectionAndReadListMinPositionCompaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, lib := range []string{"lay-a", "lay-b", "other-lib"} {
		r1aLibrary(t, store, lib, true)
	}
	now := "2026-01-01T00:00:00Z"
	r1aExec(t, store, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s_a','lay-a','c_a','Shared','RootA/Shared',1,?,?,'scan'),
('s_b','lay-b','c_b','Shared','RootB/Shared',1,?,?,'scan'),
('s_o1','other-lib','c_o1','Other1','Other1',1,?,?,'scan'),
('s_o2','other-lib','c_o2','Other2','Other2',1,?,?,'scan'),
('s_o3','other-lib','c_o3','Other3','Other3',1,?,?,'scan')`, now, now, now, now, now, now, now, now, now, now)
	r1aExec(t, store, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_a','s_a','lay-a','f_a','c_a','','Vol 01.cbz',100,1,?,?,'scan'),
('b_b','s_b','lay-b','f_b','c_b','','Vol 01.cbz',100,1,?,?,'scan'),
('b_o1','s_o1','other-lib','f_o1','c_o1','','Vol 01.cbz',100,1,?,?,'scan'),
('b_o2','s_o2','other-lib','f_o2','c_o2','','Vol 01.cbz',100,1,?,?,'scan'),
('b_o3','s_o3','other-lib','f_o3','c_o3','','Vol 01.cbz',100,1,?,?,'scan')`, now, now, now, now, now, now, now, now, now, now)

	// Put both duplicate sources (s_b at pos 1, s_a at pos 3) interleaved with other series.
	// Also create an untouched collection with gapped positions (10, 20) to verify only affected collections compact.
	r1aExec(t, store, `INSERT INTO collections(id,user_id,name,ordered,created_at,updated_at) VALUES
('col_aff','admin','Affected',1,?,?),
('col_unt','admin','Untouched',1,?,?)`, now, now, now, now)
	r1aExec(t, store, `INSERT INTO collection_series(collection_id,series_id,position) VALUES
('col_aff','s_o1',0),
('col_aff','s_b',1),
('col_aff','s_o2',2),
('col_aff','s_a',3),
('col_aff','s_o3',4),
('col_unt','s_o1',10),
('col_unt','s_o2',20)`)

	r1aExec(t, store, `INSERT INTO readlists(id,user_id,name,summary,ordered,created_at,updated_at) VALUES
('rl_aff','admin','AffectedRL','',1,?,?),
('rl_unt','admin','UntouchedRL','',1,?,?)`, now, now, now, now)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
('rl_aff','b_o1',0),
('rl_aff','b_b',1),
('rl_aff','b_o2',2),
('rl_aff','b_a',3),
('rl_aff','b_o3',4),
('rl_unt','b_o1',10),
('rl_unt','b_o2',20)`)

	union, _, err := store.CreateUnionLibrary(ctx, "CompactUnion", true, []string{"lay-a", "lay-b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries := mustSeriesIDByCID(t, store, union.ID, "Shared")
	uBook := mustBookIDByFileID(t, store, union.ID, "Shared\x00Vol 01.cbz")

	readCol := func(colID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, `SELECT series_id, position FROM collection_series WHERE collection_id=? ORDER BY position ASC, series_id ASC`, colID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var sid string
			var p int
			if err := rows.Scan(&sid, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, sid)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}
	readRL := func(rlID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, `SELECT book_id, position FROM readlist_books WHERE readlist_id=? ORDER BY position ASC, book_id ASC`, rlID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var bid string
			var p int
			if err := rows.Scan(&bid, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, bid)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}

	gotColIDs, gotColPos := readCol("col_aff")
	if !slices.Equal(gotColIDs, []string{"s_o1", uSeries, "s_o2", "s_o3"}) || !slices.Equal(gotColPos, []int{0, 1, 2, 3}) {
		t.Fatalf("col_aff after full migration = ids:%v pos:%v, want [s_o1 %s s_o2 s_o3] [0 1 2 3]", gotColIDs, gotColPos, uSeries)
	}
	_, untColPos := readCol("col_unt")
	if !slices.Equal(untColPos, []int{10, 20}) {
		t.Fatalf("unaffected col_unt positions mutated to %v, want [10 20]", untColPos)
	}

	gotRLIDs, gotRLPos := readRL("rl_aff")
	if !slices.Equal(gotRLIDs, []string{"b_o1", uBook, "b_o2", "b_o3"}) || !slices.Equal(gotRLPos, []int{0, 1, 2, 3}) {
		t.Fatalf("rl_aff after full migration = ids:%v pos:%v, want [b_o1 %s b_o2 b_o3] [0 1 2 3]", gotRLIDs, gotRLPos, uBook)
	}
	_, untRLPos := readRL("rl_unt")
	if !slices.Equal(untRLPos, []int{10, 20}) {
		t.Fatalf("unaffected rl_unt positions mutated to %v, want [10 20]", untRLPos)
	}

	// Pre-existing union item at higher position (5) must lower to MIN(existing, source) = 0 on re-migration.
	r1aExec(t, store, `UPDATE collection_series SET position=5 WHERE collection_id='col_aff' AND series_id=?`, uSeries)
	r1aExec(t, store, `INSERT INTO collection_series(collection_id,series_id,position) VALUES('col_aff','s_a',0)`)
	r1aExec(t, store, `UPDATE readlist_books SET position=5 WHERE readlist_id='rl_aff' AND book_id=?`, uBook)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('rl_aff','b_a',0)`)
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}
	gotColIDs, gotColPos = readCol("col_aff")
	if gotColIDs[0] != "s_o1" && gotColIDs[0] != uSeries {
		t.Fatalf("col_aff conflict MIN(position) failed: ids=%v pos=%v", gotColIDs, gotColPos)
	}
	if !slices.Equal(gotColPos, []int{0, 1, 2, 3}) || gotColIDs[3] == uSeries {
		t.Fatalf("col_aff after conflict MIN(position) = ids:%v pos:%v, want contiguous [0 1 2 3] with union promoted from 5", gotColIDs, gotColPos)
	}
	gotRLIDs, gotRLPos = readRL("rl_aff")
	if !slices.Equal(gotRLPos, []int{0, 1, 2, 3}) || gotRLIDs[3] == uBook {
		t.Fatalf("rl_aff after conflict MIN(position) = ids:%v pos:%v, want contiguous [0 1 2 3] with union promoted from 5", gotRLIDs, gotRLPos)
	}
}

func TestUnionInheritsPhysicalProgressTombstoneAcrossMemberDisableReenable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	for _, lib := range []Library{
		{ID: "phys-tomb-a", Name: "PhysA", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "phys-tomb-b", Name: "PhysB", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := "2026-01-01T00:00:00Z"
	r1aExec(t, store, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s_ta','phys-tomb-a','WorkT','WorkT','a/WorkT',1,?,?,'scan'),
('s_tb','phys-tomb-b','WorkScoped','WorkScoped','b/WorkScoped',1,?,?,'scan')`, now, now, now, now)
	r1aExec(t, store, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b_ta','s_ta','phys-tomb-a','WorkT/01.cbz','WorkT','','01.cbz',100,1,?,?,'scan'),
('b_tb','s_tb','phys-tomb-b','WorkScoped/01.cbz','WorkScoped','','01.cbz',100,1,?,?,'scan')`, now, now, now, now)

	union, _, err := store.CreateUnionLibrary(ctx, "TombUnion", true, []string{"phys-tomb-a", "phys-tomb-b"})
	if err != nil {
		t.Fatal(err)
	}
	uBookA1 := mustBookIDByFileID(t, store, union.ID, "WorkT\x0001.cbz")
	uSeriesA1 := mustSeriesIDByCID(t, store, union.ID, "WorkT")

	// User reads union book then explicitly resets progress (creating tombstones on union & physical book).
	p5 := 5
	notDone := false
	res, err := store.UpdateBookReadProgressWithResult(ctx, Book{ID: uBookA1, SeriesID: uSeriesA1}, &notDone, &p5)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBookReadProgress(ctx, uBookA1); err != nil {
		t.Fatal(err)
	}

	// Disable and re-enable member phys-tomb-a (deleting & recreating the union book via full refresh).
	disabled, enabled := false, true
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "phys-tomb-a", nil, &disabled, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "phys-tomb-a", nil, &enabled, nil, nil); err != nil {
		t.Fatal(err)
	}

	uBookA2 := mustBookIDByFileID(t, store, union.ID, "WorkT\x0001.cbz")
	uSeriesA2 := mustSeriesIDByCID(t, store, union.ID, "WorkT")

	// Late stale replay older than the tombstone MUST be rejected and never resurrect deleted progress.
	staleCtx := WithBookProgressClientUpdatedAt(ctx, res.UpdatedAt.Add(-5*time.Second))
	if err := store.UpdateBookReadProgress(staleCtx, Book{ID: uBookA2, SeriesID: uSeriesA2}, &notDone, &p5); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale replay after member disable/re-enable err=%v, want ErrStaleBookProgressWrite", err)
	}
	if p, ok, err := store.BookReadProgress(ctx, uBookA2); err != nil || ok {
		t.Fatalf("stale replay resurrected tombstoned progress: ok=%v p=%+v err=%v", ok, p, err)
	}

	// Also verify scoped RefreshUnionSeriesKeys inherits physical tombstones identically.
	r1aExec(t, store, `INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
VALUES('admin','b_tb','s_tb','2026-03-10T00:00:00Z')`)
	if _, err := store.RefreshUnionSeriesKeys(ctx, union.ID, []string{"WorkScoped"}); err != nil {
		t.Fatalf("RefreshUnionSeriesKeys: %v", err)
	}
	uBookB := mustBookIDByFileID(t, store, union.ID, "WorkScoped\x0001.cbz")
	uSeriesB := mustSeriesIDByCID(t, store, union.ID, "WorkScoped")
	staleScopedCtx := WithBookProgressClientUpdatedAt(ctx, time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC))
	if err := store.UpdateBookReadProgress(staleScopedCtx, Book{ID: uBookB, SeriesID: uSeriesB}, &notDone, &p5); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale replay after RefreshUnionSeriesKeys tombstone inherit err=%v, want ErrStaleBookProgressWrite", err)
	}

	// Verify EXPLAIN QUERY PLAN for full tombstone-inherit query uses idx_union_book_sources_src without scanning books/union_book_sources.
	plan := explainR1A(t, store, `
SELECT st.user_id, ub.id, ub.series_id, st.deleted_at
FROM book_read_progress_tombstones st
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=st.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
LEFT JOIN book_read_progress up ON up.user_id=st.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=st.user_id AND ut.book_id=ub.id
WHERE (up.book_id IS NULL OR rtrim(st.deleted_at,'Z') >= rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(st.deleted_at,'Z') > rtrim(ut.deleted_at,'Z'))
ORDER BY st.user_id ASC, ub.id ASC, rtrim(st.deleted_at,'Z') DESC`, union.ID)
	if !strings.Contains(plan, "idx_union_book_sources_src") || strings.Contains(plan, "SCAN books") || strings.Contains(plan, "SCAN union_book_sources") || strings.Contains(plan, "AUTOMATIC") {
		t.Fatalf("unexpected query plan for tombstone inheritance:\n%s", plan)
	}
}
