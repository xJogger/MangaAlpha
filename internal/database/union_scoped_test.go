package database

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func dumpUnionSnapshotTables(t *testing.T, store *Store, unionID string) map[string][]string {
	t.Helper()
	ctx := t.Context()
	queries := map[string]string{
		"series": `SELECT id||'|'||cid||'|'||name||'|'||relative_path||'|'||one_shot||'|'||one_shot_override||'|'||coalesce(file_modified_at,'')||'|'||books_count||'|'||coalesce(latest_book_modified_at,'')||'|'||coalesce(latest_book_created_at,'') FROM series WHERE library_id=? ORDER BY id`,
		"books":  `SELECT id||'|'||series_id||'|'||file_id||'|'||parent_cid||'|'||name||'|'||size||'|'||pick_code||'|'||sha1||'|'||coalesce(file_created_at,'')||'|'||coalesce(file_modified_at,'')||'|'||number_sort||'|'||epub_mode_override FROM books WHERE library_id=? ORDER BY id`,
		"union_series_sources": `SELECT uss.union_series_id||'|'||uss.priority||'|'||uss.source_series_id||'|'||uss.source_library_id
FROM union_series_sources uss JOIN series s ON s.id=uss.union_series_id WHERE s.library_id=? ORDER BY uss.union_series_id, uss.priority`,
		"union_book_sources": `SELECT ubs.union_book_id||'|'||ubs.priority||'|'||ubs.source_book_id||'|'||ubs.source_library_id||'|'||ubs.source_size
FROM union_book_sources ubs JOIN books b ON b.id=ubs.union_book_id WHERE b.library_id=? ORDER BY ubs.union_book_id, ubs.priority`,
		"series_metadata": `SELECT sm.series_id||'|'||coalesce(sm.bgm_subject_id,0)||'|'||sm.ext_source_id||'|'||sm.ext_entry_id||'|'||sm.title||'|'||sm.summary||'|'||sm.is_nsfw||'|'||sm.nsfw_lock||'|'||sm.scrape_status
FROM series_metadata sm JOIN series s ON s.id=sm.series_id WHERE s.library_id=? ORDER BY sm.series_id`,
		"series_genres":           `SELECT g.series_id||'|'||g.genre FROM series_genres g JOIN series s ON s.id=g.series_id WHERE s.library_id=? ORDER BY g.series_id, g.genre`,
		"series_tags":             `SELECT t.series_id||'|'||t.tag FROM series_tags t JOIN series s ON s.id=t.series_id WHERE s.library_id=? ORDER BY t.series_id, t.tag`,
		"series_authors":          `SELECT a.series_id||'|'||a.name||'|'||a.role FROM series_authors a JOIN series s ON s.id=a.series_id WHERE s.library_id=? ORDER BY a.series_id, a.name, a.role`,
		"series_source_bindings":  `SELECT b.series_id||'|'||b.source_id||'|'||b.entry_id||'|'||b.match_origin FROM series_source_bindings b JOIN series s ON s.id=b.series_id WHERE s.library_id=? ORDER BY b.series_id, b.source_id`,
		"series_cover_candidates": `SELECT c.series_id||'|'||c.source_id||'|'||c.cover_kind||'|'||c.cover_ref||'|'||c.is_nsfw FROM series_cover_candidates c JOIN series s ON s.id=c.series_id WHERE s.library_id=? ORDER BY c.series_id, c.source_id`,
		"book_metadata": `SELECT bm.book_id||'|'||bm.title||'|'||bm.summary||'|'||bm.isbn||'|'||bm.bgm_subject_id||'|'||bm.bgm_is_nsfw||'|'||bm.ext_source_id||'|'||bm.ext_entry_id||'|'||bm.comicinfo_version||'|'||bm.comicinfo_status
FROM book_metadata bm JOIN books b ON b.id=bm.book_id WHERE b.library_id=? ORDER BY bm.book_id`,
		"book_source_bindings":          `SELECT b.book_id||'|'||b.source_id||'|'||b.entry_id||'|'||b.match_origin FROM book_source_bindings b JOIN books bk ON bk.id=b.book_id WHERE bk.library_id=? ORDER BY b.book_id, b.source_id`,
		"book_cover_candidates":         `SELECT c.book_id||'|'||c.source_id||'|'||c.cover_kind||'|'||c.cover_ref||'|'||c.is_nsfw FROM book_cover_candidates c JOIN books bk ON bk.id=c.book_id WHERE bk.library_id=? ORDER BY c.book_id, c.source_id`,
		"book_read_progress":            `SELECT p.user_id||'|'||p.book_id||'|'||p.series_id||'|'||p.completed||'|'||coalesce(p.page,-1)||'|'||p.updated_at FROM book_read_progress p JOIN books b ON b.id=p.book_id WHERE b.library_id=? ORDER BY p.user_id, p.book_id`,
		"book_page_progress":            `SELECT p.user_id||'|'||p.book_id||'|'||p.series_id||'|'||p.last_loaded_page||'|'||p.max_loaded_page||'|'||p.page_count||'|'||p.updated_at FROM book_page_progress p JOIN books b ON b.id=p.book_id WHERE b.library_id=? ORDER BY p.user_id, p.book_id`,
		"book_read_progress_tombstones": `SELECT t.user_id||'|'||t.book_id||'|'||t.series_id||'|'||t.deleted_at FROM book_read_progress_tombstones t JOIN series s ON s.id=t.series_id WHERE s.library_id=? ORDER BY t.user_id, t.book_id`,
		"zip_indexes":                   `SELECT z.book_id||'|'||z.version||'|'||z.page_count||'|'||z.index_json FROM zip_indexes z JOIN books b ON b.id=z.book_id WHERE b.library_id=? ORDER BY z.book_id`,
		"collection_series":             `SELECT cs.collection_id||'|'||cs.series_id||'|'||cs.position FROM collection_series cs ORDER BY cs.collection_id, cs.series_id`,
		"readlist_books":                `SELECT rb.readlist_id||'|'||rb.book_id||'|'||rb.position FROM readlist_books rb ORDER BY rb.readlist_id, rb.book_id`,
	}
	out := make(map[string][]string, len(queries))
	for name, q := range queries {
		var rows *sql.Rows
		var err error
		if strings.Contains(q, "?") {
			rows, err = store.DB().QueryContext(ctx, q, unionID)
		} else {
			rows, err = store.DB().QueryContext(ctx, q)
		}
		if err != nil {
			t.Fatalf("snapshot %s: %v", name, err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		out[name] = lines
	}
	return out
}

func setupUnionParityFixture(t *testing.T, store *Store) (unionID string, mutate func() []string) {
	t.Helper()
	ctx := t.Context()
	for _, lib := range []Library{
		{ID: "upper", Name: "Upper", RootCID: "u-root", Enabled: true, OneshotsDirectory: "Oneshots"},
		{ID: "lower", Name: "Lower", RootCID: "l-root", Enabled: true, OneshotsDirectory: "Oneshots"},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "upper", ExpectedOneshotsDir: "Oneshots",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "u-work", DirName: "WorkA", RelativePath: "UpperRoot/WorkA", ModifiedAt: t1,
				Files: []ScopedRefreshFile{{FileID: "uf1", Name: "01.cbz", Size: 100, FileCreatedAt: t1, FileModifiedAt: t1}},
			},
			{
				ParentCID: "u-keep", DirName: "Unrelated", RelativePath: "UpperRoot/Unrelated", ModifiedAt: t1,
				Files: []ScopedRefreshFile{{FileID: "uk1", Name: "01.cbz", Size: 50, FileCreatedAt: t1, FileModifiedAt: t1}},
			},
			{
				ParentCID: "u-del", DirName: "ToDelete", RelativePath: "UpperRoot/ToDelete", ModifiedAt: t1,
				Files: []ScopedRefreshFile{{FileID: "ud1", Name: "01.cbz", Size: 50, FileCreatedAt: t1, FileModifiedAt: t1}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lower", ExpectedOneshotsDir: "Oneshots",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "l-work", DirName: "WorkA", RelativePath: "LowerRoot/WorkA", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "lf1", Name: "01.cbz", Size: 100, FileCreatedAt: t1, FileModifiedAt: t1},
					{FileID: "lf2", Name: "02.cbz", Size: 200, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Create deterministic union library ID so both fixtures share identical union series/book IDs!
	const fixedUnionID = "l_union_parity_fixed"
	now := nowText()
	r1aExec(t, store, `
INSERT INTO libraries(id,name,provider_type,root_cid,enabled,one_shot,oneshots_directory,created_at,updated_at,union_book_metadata_initialized)
VALUES(?,'UnionParity','union','union:parity',1,0,'Oneshots',?,?,1)`,
		fixedUnionID, now, now)
	r1aExec(t, store, `
INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at)
VALUES(?,'upper',0,?),(?,'lower',1,?)`,
		fixedUnionID, now, fixedUnionID, now)
	if _, err := store.RefreshUnionLibrary(ctx, fixedUnionID); err != nil {
		t.Fatal(err)
	}

	mutate = func() []string {
		// 1. Add WorkB (with metadata/bindings/covers/zip_index/progress/tombstone/collection/readlist)
		//    + add volume 03 to WorkA + delete ToDelete + create "file:clash" vs oneshot "clash" collision!
		if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
			LibraryID: "upper", ExpectedOneshotsDir: "Oneshots",
			Dirs: []ScopedRefreshDir{
				{
					ParentCID: "u-work", DirName: "WorkA", RelativePath: "UpperRoot/WorkA", ModifiedAt: t2,
					Files: []ScopedRefreshFile{
						{FileID: "uf1", Name: "01.cbz", Size: 150, FileCreatedAt: t1, FileModifiedAt: t2}, // changed size
						{FileID: "uf3", Name: "03.cbz", Size: 300, FileCreatedAt: t2, FileModifiedAt: t2}, // added volume
					},
				},
				{
					ParentCID: "u-del", DirName: "ToDelete", RelativePath: "UpperRoot/ToDelete", ModifiedAt: t2, Files: nil,
				},
				{
					ParentCID: "u-new", DirName: "WorkB", RelativePath: "UpperRoot/WorkB", ModifiedAt: t2,
					Files: []ScopedRefreshFile{
						{FileID: "ub1", Name: "01.cbz", Size: 400, FileCreatedAt: t2, FileModifiedAt: t2},
						{FileID: "ub2", Name: "02.cbz", Size: 450, FileCreatedAt: t2, FileModifiedAt: t2},
					},
				},
				{
					ParentCID: "u-clash-dir", DirName: "file:Oneshots/Clash.cbz", RelativePath: "UpperRoot/file:Oneshots/Clash.cbz", ModifiedAt: t2,
					Files: []ScopedRefreshFile{{FileID: "uc1", Name: "01.cbz", Size: 120, FileCreatedAt: t2, FileModifiedAt: t2}},
				},
				{
					ParentCID: "u-os", DirName: "Oneshots", RelativePath: "UpperRoot/Oneshots", ModifiedAt: t2,
					Files: []ScopedRefreshFile{{FileID: "uos1", Name: "Clash.cbz", Size: 130, FileCreatedAt: t2, FileModifiedAt: t2}},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
			LibraryID: "lower", ExpectedOneshotsDir: "Oneshots",
			Dirs: []ScopedRefreshDir{
				{
					ParentCID: "l-new", DirName: "WorkB", RelativePath: "LowerRoot/WorkB", ModifiedAt: t2,
					Files: []ScopedRefreshFile{
						{FileID: "lb1", Name: "01.cbz", Size: 400, FileCreatedAt: t2, FileModifiedAt: t2}, // same size for zip_indexes inherit
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Attach metadata, NSFW, sparse bindings, cover candidates, progress, tombstones, zip_index, collection, readlist!
		uWorkB := id.Series("upper", "u-new")
		lWorkB := id.Series("lower", "l-new")
		uBookB1 := id.Book("upper", "ub1")
		uBookB2 := id.Book("upper", "ub2")
		lBookB1 := id.Book("lower", "lb1")
		uUnionBookB2 := id.Book(fixedUnionID, "WorkB\x0002.cbz")
		uUnionSeriesB := id.Series(fixedUnionID, "WorkB")

		r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,summary,scrape_status,is_nsfw,updated_at)
VALUES(?,'Work B Title','Work B Summary','matched',0,'2026-02-01T00:00:00Z'),
      (?,'Work B Lower','Lower Summary','none',1,'2026-02-01T00:00:00Z')`, uWorkB, lWorkB)
		r1aExec(t, store, `INSERT INTO series_genres(series_id,genre) VALUES(?,'Sci-Fi')`, uWorkB)
		r1aExec(t, store, `INSERT INTO series_tags(series_id,tag) VALUES(?,'Mecha')`, uWorkB)
		r1aExec(t, store, `INSERT INTO series_authors(series_id,name,role) VALUES(?,'Author B','writer')`, uWorkB)
		r1aExec(t, store, `INSERT INTO book_metadata(book_id,title,isbn,comicinfo_version,comicinfo_status,updated_at)
VALUES(?,'Vol 1 Upper','ISBN-1','ci-v1','parsed','2026-02-01T00:00:00Z')`, uBookB1)
		r1aExec(t, store, `INSERT INTO series_source_bindings(series_id,source_id,entry_id,match_origin,confidence,source_generation,updated_at)
VALUES(?,'ext-1','e-s-1','auto',0.95,'g1','2026-02-01T00:00:00Z')`, uWorkB)
		r1aExec(t, store, `INSERT INTO series_cover_candidates(series_id,source_id,entry_id,cover_kind,cover_ref,is_nsfw,nsfw_known,rank_order,source_generation,updated_at)
VALUES(?,'ext-1','e-s-1','http_url','https://covers.example.test/wb.jpg',0,1,1,'g1','2026-02-01T00:00:00Z')`, uWorkB)
		r1aExec(t, store, `INSERT INTO book_source_bindings(book_id,source_id,series_entry_id,entry_id,match_origin,confidence,source_generation,updated_at)
VALUES(?,'ext-1','e-s-1','e-b-1','auto',0.9,'g1','2026-02-01T00:00:00Z')`, uBookB1)
		r1aExec(t, store, `INSERT INTO book_cover_candidates(book_id,source_id,series_entry_id,entry_id,cover_kind,cover_ref,is_nsfw,nsfw_known,rank_order,source_generation,updated_at)
VALUES(?,'ext-1','e-s-1','e-b-1','http_url','https://covers.example.test/wb1.jpg',0,1,1,'g1','2026-02-01T00:00:00Z')`, uBookB1)
		r1aExec(t, store, `INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
VALUES(?,'phys-ver',24,'[{"name":"001.jpg"}]',1234,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z')`, lBookB1)
		r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
VALUES('admin',?,?,1,24,'2026-02-05T00:00:00Z'),
      ('admin',?,?,1,10,'2026-02-02T00:00:00Z')`, uBookB1, uWorkB, uBookB2, uWorkB)
		r1aExec(t, store, `INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
VALUES('admin',?,?,12,20,24,'2026-02-05T00:00:00Z')`, uBookB1, uWorkB)
		r1aExec(t, store, `INSERT INTO collections(id,user_id,name,ordered,created_at,updated_at) VALUES('col-1','admin','Col1',0,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z')`)
		r1aExec(t, store, `INSERT INTO collection_series(collection_id,series_id,position) VALUES('col-1',?,1)`, uWorkB)
		r1aExec(t, store, `INSERT INTO readlists(id,user_id,name,summary,ordered,created_at,updated_at) VALUES('rl-1','admin','RL1','',1,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z')`)
		r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('rl-1',?,1)`, uBookB1)

		// Also add a newer tombstone on the source book uBookB2 so progress must NOT be resurrected on union!
		r1aExec(t, store, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
VALUES('admin',?,?,'2026-02-10T00:00:00Z')`, uBookB2, uWorkB)
		_, _ = uUnionBookB2, uUnionSeriesB

		// Notice we pass ONLY "Oneshots/Clash.cbz" (NOT "file:Oneshots/Clash.cbz") to verify automatic collision pair expansion!
		return []string{"WorkA", "ToDelete", "WorkB", "Oneshots/Clash.cbz"}
	}
	return fixedUnionID, mutate
}

func TestRefreshUnionSeriesKeysMatchesFullRefreshSnapshot(t *testing.T) {
	ctx := t.Context()
	scopedStore := openR1AStore(t)
	fullStore := openR1AStore(t)

	unionA, mutateA := setupUnionParityFixture(t, scopedStore)
	unionB, mutateB := setupUnionParityFixture(t, fullStore)

	keys := mutateA()
	_ = mutateB()

	scopedRes, err := scopedStore.RefreshUnionSeriesKeys(ctx, unionA, keys)
	if err != nil {
		t.Fatalf("RefreshUnionSeriesKeys: %v", err)
	}
	if scopedRes.FellBackToFull {
		t.Fatal("expected incremental scoped union refresh, unexpectedly fell back to full")
	}
	if _, err := fullStore.RefreshUnionLibrary(ctx, unionB); err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}

	got := dumpUnionSnapshotTables(t, scopedStore, unionA)
	want := dumpUnionSnapshotTables(t, fullStore, unionB)
	for table, wantRows := range want {
		gotRows := got[table]
		if !slices.Equal(gotRows, wantRows) {
			t.Errorf("table %s diverged between RefreshUnionSeriesKeys and RefreshUnionLibrary:\ngot:  %v\nwant: %v",
				table, gotRows, wantRows)
		}
	}
}

func TestRefreshUnionSeriesKeysQueryPlanGates(t *testing.T) {
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "m1", true)
	insertCatalogSeries(t, store, "m1", "s1", "Series1", make([]catalogBookTime, 2))
	union, _, err := store.CreateUnionLibrary(ctx, "UnionPlan", true, []string{"m1"})
	if err != nil {
		t.Fatal(err)
	}

	noTableScan := func(name, query string, args []any, mustContain ...string) {
		t.Helper()
		plan := explainR1A(t, store, query, args...)
		t.Logf("[%s] plan:\n%s", name, plan)
		for _, line := range strings.Split(plan, "\n") {
			if strings.Contains(line, "SCAN ") && !strings.Contains(line, "SUBQUERY") && !strings.Contains(line, "CONSTANT") {
				t.Errorf("[%s] query performed a full table/index SCAN: %s", name, line)
			}
		}
		for _, needle := range mustContain {
			if !strings.Contains(plan, needle) {
				t.Errorf("[%s] query plan missing %q:\n%s", name, needle, plan)
			}
		}
	}

	// 1. Member prefix skip-scan must use covering index idx_series_library_relpath.
	noTableScan("discoverMemberRootPrefixes",
		`SELECT relative_path FROM series WHERE library_id=? AND relative_path>=? ORDER BY relative_path ASC LIMIT 1`,
		[]any{"m1", "A0"},
		"idx_series_library_relpath")

	// 2. Physical series lookup must use idx_series_library_relpath.
	noTableScan("physSeriesByRelPath",
		`SELECT s.id FROM series s INDEXED BY idx_series_library_relpath WHERE s.library_id=? AND s.relative_path IN (?,?)`,
		[]any{"m1", "Root/A", "Root/B"},
		"idx_series_library_relpath")

	// 3. Existing union series lookup must use UNIQUE(library_id, cid).
	noTableScan("existingUnionSeriesByCID",
		`SELECT id FROM series WHERE library_id=? AND cid IN (?,?)`,
		[]any{union.ID, "A", "file:A"},
		"USING INDEX")

	// 4. Scoped zip_indexes query must use PK index on ub and idx_zip_indexes_summary on BOTH uz and z (INVARIANTS.md §2.3).
	noTableScan("scopedZipIndexes",
		queryScopedUnionZipIndexesSQL("(?,?)"),
		[]any{"ub1", "ub2"},
		"sqlite_autoindex_books_1 (id=?)",
		"idx_zip_indexes_summary")

	// 5. Scoped sparse bindings must drive by PK on union_series_sources.
	noTableScan("scopedSeriesBindings",
		`SELECT uss.union_series_id, b.source_id FROM union_series_sources uss
JOIN series_source_bindings b ON b.series_id=uss.source_series_id
LEFT JOIN series_source_bindings existing ON existing.series_id=uss.union_series_id AND existing.source_id=b.source_id
WHERE uss.union_series_id IN (?,?) AND existing.series_id IS NULL`,
		[]any{"us1", "us2"},
		"SEARCH uss USING PRIMARY KEY")

	// 6. Scoped read progress must drive by PK index on books & (user_id, book_id) on book_read_progress.
	noTableScan("scopedReadProgress",
		`SELECT sp.user_id, ub.id FROM books ub
JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
JOIN book_read_progress sp ON sp.user_id=? AND sp.book_id=ubs.source_book_id
WHERE ub.id IN (?,?)`,
		[]any{"admin", "ub1", "ub2"},
		"sqlite_autoindex_books_1 (id=?)",
		"SEARCH ubs USING PRIMARY KEY")

	// 7. Scoped refresh target books lookup must use idx_books_library_parent_cid.
	noTableScan("scopedRefreshBooksByParentCID",
		`SELECT id FROM books WHERE library_id=? AND parent_cid IN (?,?)`,
		[]any{"m1", "p1", "p2"},
		"idx_books_library_parent_cid")
}

func TestRefreshUnionSeriesKeysThresholdsFallbackAndNoop(t *testing.T) {
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "m1", true)
	union, _, err := store.CreateUnionLibrary(ctx, "UnionThresh", true, []string{"m1"})
	if err != nil {
		t.Fatal(err)
	}

	// Empty keys -> immediate no-op without bumping shelf_revision.
	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	emptyRes, err := store.RefreshUnionSeriesKeys(ctx, union.ID, nil)
	if err != nil || emptyRes.FellBackToFull {
		t.Fatalf("empty RefreshUnionSeriesKeys: res=%+v err=%v", emptyRes, err)
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil || revBefore != revAfter {
		t.Fatalf("empty RefreshUnionSeriesKeys bumped revision: %+v -> %+v", revBefore, revAfter)
	}

	// > 200 keys -> automatic fallback to full RefreshUnionLibrary.
	manyKeys := make([]string, 201)
	for i := range manyKeys {
		manyKeys[i] = fmt.Sprintf("Work%03d", i)
	}
	overKeysRes, err := store.RefreshUnionSeriesKeys(ctx, union.ID, manyKeys)
	if err != nil || !overKeysRes.FellBackToFull {
		t.Fatalf("expected >200 keys to fall back to full refresh: res=%+v err=%v", overKeysRes, err)
	}

	// > 16 distinct member root prefixes -> automatic fallback to full RefreshUnionLibrary.
	now := nowText()
	for i := 0; i < 17; i++ {
		sid := fmt.Sprintf("s-pref-%02d", i)
		bid := fmt.Sprintf("b-pref-%02d", i)
		rp := fmt.Sprintf("Pref%02d/Work", i)
		r1aExec(t, store, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES(?,'m1',?,'Work',?,1,?,?,'scan')`,
			sid, sid, rp, now, now)
		r1aExec(t, store, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES(?,?,'m1',?,?,'01.cbz',100,'',1,?,?,'scan')`,
			bid, sid, bid, sid, now, now)
	}
	overPrefixRes, err := store.RefreshUnionSeriesKeys(ctx, union.ID, []string{"Work"})
	if err != nil || !overPrefixRes.FellBackToFull {
		t.Fatalf("expected >16 prefixes to fall back to full refresh: res=%+v err=%v", overPrefixRes, err)
	}
	var unionSeriesCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, union.ID).Scan(&unionSeriesCount); err != nil || unionSeriesCount != 1 {
		t.Fatalf("expected merged union series after fallback, got count=%d err=%v", unionSeriesCount, err)
	}
	_ = context.Background
}
