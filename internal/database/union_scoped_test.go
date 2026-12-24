package database

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func dumpUnionSnapshotTables(t *testing.T, store *Store, unionID string) map[string][]string {
	t.Helper()
	ctx := t.Context()
	queries := map[string]string{
		"series": `SELECT cid||'|'||name||'|'||relative_path||'|'||one_shot||'|'||one_shot_override||'|'||coalesce(file_modified_at,'')||'|'||books_count||'|'||coalesce(latest_book_modified_at,'')||'|'||coalesce(latest_book_created_at,'') FROM series WHERE library_id=? ORDER BY cid`,
		"books":  `SELECT s.cid||'|'||b.file_id||'|'||b.parent_cid||'|'||b.name||'|'||b.size||'|'||b.pick_code||'|'||b.sha1||'|'||coalesce(b.file_created_at,'')||'|'||coalesce(b.file_modified_at,'')||'|'||b.number_sort||'|'||b.epub_mode_override FROM books b JOIN series s ON s.id=b.series_id WHERE b.library_id=? ORDER BY b.file_id`,
		"union_series_sources": `SELECT s.cid||'|'||uss.priority||'|'||src.library_id||':'||src.cid||'|'||uss.source_library_id
FROM union_series_sources uss JOIN series s ON s.id=uss.union_series_id JOIN series src ON src.id=uss.source_series_id WHERE s.library_id=? ORDER BY s.cid, uss.priority`,
		"union_book_sources": `SELECT b.file_id||'|'||ubs.priority||'|'||src.library_id||':'||src.file_id||'|'||ubs.source_library_id||'|'||ubs.source_size
FROM union_book_sources ubs JOIN books b ON b.id=ubs.union_book_id JOIN books src ON src.id=ubs.source_book_id WHERE b.library_id=? ORDER BY b.file_id, ubs.priority`,
		"series_metadata": `SELECT s.cid||'|'||coalesce(sm.bgm_subject_id,0)||'|'||sm.ext_source_id||'|'||sm.ext_entry_id||'|'||sm.title||'|'||sm.summary||'|'||sm.is_nsfw||'|'||sm.nsfw_lock||'|'||sm.scrape_status
FROM series_metadata sm JOIN series s ON s.id=sm.series_id WHERE s.library_id=? ORDER BY s.cid`,
		"series_genres":           `SELECT s.cid||'|'||g.genre FROM series_genres g JOIN series s ON s.id=g.series_id WHERE s.library_id=? ORDER BY s.cid, g.genre`,
		"series_tags":             `SELECT s.cid||'|'||t.tag FROM series_tags t JOIN series s ON s.id=t.series_id WHERE s.library_id=? ORDER BY s.cid, t.tag`,
		"series_authors":          `SELECT s.cid||'|'||a.name||'|'||a.role FROM series_authors a JOIN series s ON s.id=a.series_id WHERE s.library_id=? ORDER BY s.cid, a.name, a.role`,
		"series_source_bindings":  `SELECT s.cid||'|'||b.source_id||'|'||b.entry_id||'|'||b.match_origin FROM series_source_bindings b JOIN series s ON s.id=b.series_id WHERE s.library_id=? ORDER BY s.cid, b.source_id`,
		"series_cover_candidates": `SELECT s.cid||'|'||c.source_id||'|'||c.cover_kind||'|'||c.cover_ref||'|'||c.is_nsfw FROM series_cover_candidates c JOIN series s ON s.id=c.series_id WHERE s.library_id=? ORDER BY s.cid, c.source_id`,
		"book_metadata": `SELECT b.file_id||'|'||bm.title||'|'||bm.summary||'|'||bm.isbn||'|'||bm.bgm_subject_id||'|'||bm.bgm_is_nsfw||'|'||bm.ext_source_id||'|'||bm.ext_entry_id||'|'||bm.comicinfo_version||'|'||bm.comicinfo_status
FROM book_metadata bm JOIN books b ON b.id=bm.book_id WHERE b.library_id=? ORDER BY b.file_id`,
		"book_source_bindings":          `SELECT bk.file_id||'|'||b.source_id||'|'||b.entry_id||'|'||b.match_origin FROM book_source_bindings b JOIN books bk ON bk.id=b.book_id WHERE bk.library_id=? ORDER BY bk.file_id, b.source_id`,
		"book_cover_candidates":         `SELECT bk.file_id||'|'||c.source_id||'|'||c.cover_kind||'|'||c.cover_ref||'|'||c.is_nsfw FROM book_cover_candidates c JOIN books bk ON bk.id=c.book_id WHERE bk.library_id=? ORDER BY bk.file_id, c.source_id`,
		"book_read_progress":            `SELECT p.user_id||'|'||b.file_id||'|'||s.cid||'|'||p.completed||'|'||coalesce(p.page,-1)||'|'||p.updated_at FROM book_read_progress p JOIN books b ON b.id=p.book_id JOIN series s ON s.id=p.series_id WHERE b.library_id=? ORDER BY p.user_id, b.file_id`,
		"book_page_progress":            `SELECT p.user_id||'|'||b.file_id||'|'||s.cid||'|'||p.last_loaded_page||'|'||p.max_loaded_page||'|'||p.page_count||'|'||p.updated_at FROM book_page_progress p JOIN books b ON b.id=p.book_id JOIN series s ON s.id=p.series_id WHERE b.library_id=? ORDER BY p.user_id, b.file_id`,
		"book_read_progress_tombstones": `SELECT t.user_id||'|'||b.file_id||'|'||s.cid||'|'||t.deleted_at FROM book_read_progress_tombstones t JOIN books b ON b.id=t.book_id JOIN series s ON s.id=t.series_id WHERE s.library_id=? ORDER BY t.user_id, b.file_id`,
		"zip_indexes":                   `SELECT b.file_id||'|'||z.version||'|'||z.page_count||'|'||z.index_json FROM zip_indexes z JOIN books b ON b.id=z.book_id WHERE b.library_id=? ORDER BY b.file_id`,
		"collection_series":             `SELECT cs.collection_id||'|'||s.library_id||':'||s.cid||'|'||cs.position FROM collection_series cs JOIN series s ON s.id=cs.series_id ORDER BY cs.collection_id, s.library_id, s.cid`,
		"readlist_books":                `SELECT rb.readlist_id||'|'||b.library_id||':'||b.file_id||'|'||rb.position FROM readlist_books rb JOIN books b ON b.id=rb.book_id ORDER BY rb.readlist_id, b.library_id, b.file_id`,
	}
	out := make(map[string][]string, len(queries))
	for name, q := range queries {
		lines := func() []string {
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
			defer rows.Close()
			var lines []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return lines
		}()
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
		uWorkB := mustSeriesIDByCID(t, store, "upper", "u-new")
		lWorkB := mustSeriesIDByCID(t, store, "lower", "l-new")
		uBookB1 := mustBookIDByFileID(t, store, "upper", "ub1")
		uBookB2 := mustBookIDByFileID(t, store, "upper", "ub2")
		lBookB1 := mustBookIDByFileID(t, store, "lower", "lb1")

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

		// Notice we pass ONLY "Oneshots/Clash.cbz" (NOT "file:Oneshots/Clash.cbz") to verify automatic collision pair expansion!
		return []string{"WorkA", "ToDelete", "WorkB", "Oneshots/Clash.cbz"}
	}
	return fixedUnionID, mutate
}

func TestRefreshUnionSeriesKeysMatchesFullRefreshSnapshot(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestUnionNSFWPropagationEnablesBulkModeSingleCatalogBump(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	r1aLibrary(t, store, "m-nsfw", true)
	t0 := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	const count = 5
	var seedDirs []ScopedRefreshDir
	keys := make([]string, 0, count)
	physSeriesCIDs := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("Work%02d", i)
		cid := fmt.Sprintf("cid-%02d", i)
		fid := fmt.Sprintf("fid-%02d", i)
		keys = append(keys, name)
		physSeriesCIDs = append(physSeriesCIDs, cid)
		seedDirs = append(seedDirs, ScopedRefreshDir{
			ParentCID: cid, DirName: name, RelativePath: "Root/" + name, ModifiedAt: t0,
			Files: []ScopedRefreshFile{{FileID: fid, Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	// Also seed 5 series without series_metadata to verify Step 3 (volume bgm_is_nsfw stub insert) bulk_mode.
	stubKeys := make([]string, 0, count)
	physStubFileIDs := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("StubWork%02d", i)
		cid := fmt.Sprintf("scid-%02d", i)
		fid := fmt.Sprintf("sfid-%02d", i)
		stubKeys = append(stubKeys, name)
		physStubFileIDs = append(physStubFileIDs, fid)
		seedDirs = append(seedDirs, ScopedRefreshDir{
			ParentCID: cid, DirName: name, RelativePath: "Root/" + name, ModifiedAt: t0,
			Files: []ScopedRefreshFile{{FileID: fid, Name: "01.cbz", Size: 100, FileCreatedAt: t0, FileModifiedAt: t0}},
		})
	}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "m-nsfw", Dirs: seedDirs,
	}); err != nil {
		t.Fatal(err)
	}
	physSeriesIDs := make([]string, 0, count)
	for _, cid := range physSeriesCIDs {
		physSeriesIDs = append(physSeriesIDs, mustSeriesIDByCID(t, store, "m-nsfw", cid))
	}
	physStubBookIDs := make([]string, 0, count)
	for _, fid := range physStubFileIDs {
		physStubBookIDs = append(physStubBookIDs, mustBookIDByFileID(t, store, "m-nsfw", fid))
	}

	// Seed non-NSFW series_metadata on the first 5 physical series before creating the union library.
	now := nowText()
	for i, sid := range physSeriesIDs {
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,is_nsfw,nsfw_lock,updated_at)
VALUES(?,?,0,0,?)`, sid, fmt.Sprintf("Title %d", i+1), now)
	}

	union, _, err := store.CreateUnionLibrary(ctx, "UnionNSFWBulk", true, []string{"m-nsfw"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Mark all 5 physical series as is_nsfw=1 (no book adds/deletes), then run RefreshUnionSeriesKeys.
	for _, sid := range physSeriesIDs {
		r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=1, updated_at=? WHERE series_id=?`, now, sid)
	}

	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.RefreshUnionSeriesKeys(ctx, union.ID, keys)
	if err != nil {
		t.Fatalf("RefreshUnionSeriesKeys (NSFW update): %v", err)
	}
	if res.FellBackToFull {
		t.Fatal("unexpected fallback to full refresh")
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revAfter.catalog - revBefore.catalog; delta != 1 {
		t.Fatalf("shelf_revision.catalog delta after 5-series NSFW propagation = %d, want 1", delta)
	}
	if revAfter.bulk {
		t.Fatal("shelf_revision.bulk_mode left enabled after RefreshUnionSeriesKeys")
	}
	for _, k := range keys {
		var isNSFW int
		if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, mustSeriesIDByCID(t, store, union.ID, k)).Scan(&isNSFW); err != nil || isNSFW != 1 {
			t.Fatalf("union series %s is_nsfw=%d err=%v, want 1", k, isNSFW, err)
		}
	}

	// Second call with zero changes MUST NOT bump shelf_revision.catalog.
	if _, err := store.RefreshUnionSeriesKeys(ctx, union.ID, keys); err != nil {
		t.Fatalf("second no-op RefreshUnionSeriesKeys: %v", err)
	}
	revNoop, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revNoop.catalog - revAfter.catalog; delta != 0 {
		t.Fatalf("no-op second RefreshUnionSeriesKeys bumped shelf_revision.catalog by %d, want 0", delta)
	}

	// 2. Step 3 (volume bgm_is_nsfw=1 fallback stub insert on 5 series without series_metadata) also bumps once!
	for _, bid := range physStubBookIDs {
		r1aExec(t, store, `INSERT INTO book_metadata(book_id,bgm_is_nsfw,updated_at) VALUES(?,1,?)`, bid, now)
	}
	revBeforeStub, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if resStub, err := store.RefreshUnionSeriesKeys(ctx, union.ID, stubKeys); err != nil || resStub.FellBackToFull {
		t.Fatalf("RefreshUnionSeriesKeys (stub insert): res=%+v err=%v", resStub, err)
	}
	revAfterStub, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revAfterStub.catalog - revBeforeStub.catalog; delta != 1 {
		t.Fatalf("shelf_revision.catalog delta after 5-series NSFW stub insert = %d, want 1", delta)
	}
	for _, k := range stubKeys {
		var isNSFW int
		if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, mustSeriesIDByCID(t, store, union.ID, k)).Scan(&isNSFW); err != nil || isNSFW != 1 {
			t.Fatalf("union stub series %s is_nsfw=%d err=%v, want 1", k, isNSFW, err)
		}
	}
	if _, err := store.RefreshUnionSeriesKeys(ctx, union.ID, stubKeys); err != nil {
		t.Fatalf("second no-op stub RefreshUnionSeriesKeys: %v", err)
	}
	revAfterStubNoop, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revAfterStubNoop.catalog - revAfterStub.catalog; delta != 0 {
		t.Fatalf("no-op stub RefreshUnionSeriesKeys bumped shelf_revision.catalog by %d, want 0", delta)
	}

	// 3. Full RefreshUnionLibrary (union.go) also enables bulk_mode for 5-series NSFW propagation -> delta == 1, no-op == 0.
	for _, k := range keys {
		r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=0, updated_at=? WHERE series_id=?`, now, mustSeriesIDByCID(t, store, union.ID, k))
	}
	revBeforeFull, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatalf("RefreshUnionLibrary (NSFW update): %v", err)
	}
	revAfterFull, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revAfterFull.catalog - revBeforeFull.catalog; delta != 1 {
		t.Fatalf("RefreshUnionLibrary shelf_revision.catalog delta after 5-series NSFW propagation = %d, want 1", delta)
	}
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatalf("no-op RefreshUnionLibrary: %v", err)
	}
	revAfterFullNoop, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if delta := revAfterFullNoop.catalog - revAfterFull.catalog; delta != 0 {
		t.Fatalf("no-op RefreshUnionLibrary bumped shelf_revision.catalog by %d, want 0", delta)
	}
}

func TestUnionScopedMigrationCollectionAndReadListMinPositionCompaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, lib := range []string{"sc-a", "sc-b", "sc-other"} {
		r1aLibrary(t, store, lib, true)
	}
	now := "2026-01-01T00:00:00Z"
	r1aExec(t, store, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('sc_sa','sc-a','ca','Shared','RootA/Shared',1,?,?,'scan'),
('sc_sb','sc-b','cb','Shared','RootB/Shared',1,?,?,'scan'),
('sc_so1','sc-other','co1','Other1','Other1',1,?,?,'scan'),
('sc_so2','sc-other','co2','Other2','Other2',1,?,?,'scan')`, now, now, now, now, now, now, now, now)
	r1aExec(t, store, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
('sc_ba','sc_sa','sc-a','fa','ca','','Vol 01.cbz',100,1,?,?,'scan'),
('sc_bb','sc_sb','sc-b','fb','cb','','Vol 01.cbz',100,1,?,?,'scan'),
('sc_bo1','sc_so1','sc-other','fo1','co1','','Vol 01.cbz',100,1,?,?,'scan'),
('sc_bo2','sc_so2','sc-other','fo2','co2','','Vol 01.cbz',100,1,?,?,'scan')`, now, now, now, now, now, now, now, now)

	union, _, err := store.CreateUnionLibrary(ctx, "ScopedCompactUnion", true, []string{"sc-a", "sc-b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries := mustSeriesIDByCID(t, store, union.ID, "Shared")
	uBook := mustBookIDByFileID(t, store, union.ID, "Shared\x00Vol 01.cbz")

	r1aExec(t, store, `INSERT INTO collections(id,user_id,name,ordered,created_at,updated_at) VALUES('sc_col','admin','ScopedCol',1,?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO collection_series(collection_id,series_id,position) VALUES
('sc_col','sc_so1',0),
('sc_col','sc_sb',1),
('sc_col','sc_so2',2),
('sc_col','sc_sa',4),
('sc_col',?,7)`, uSeries)

	r1aExec(t, store, `INSERT INTO readlists(id,user_id,name,summary,ordered,created_at,updated_at) VALUES('sc_rl','admin','ScopedRL','',1,?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
('sc_rl','sc_bo1',0),
('sc_rl','sc_bb',1),
('sc_rl','sc_bo2',2),
('sc_rl','sc_ba',4),
('sc_rl',?,7)`, uBook)

	res, err := store.RefreshUnionSeriesKeys(ctx, union.ID, []string{"Shared"})
	if err != nil || res.FellBackToFull {
		t.Fatalf("RefreshUnionSeriesKeys: res=%+v err=%v", res, err)
	}

	colRows, err := store.DB().QueryContext(ctx, `SELECT series_id, position FROM collection_series WHERE collection_id='sc_col' ORDER BY position ASC, series_id ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer colRows.Close()
	var colIDs []string
	var colPos []int
	for colRows.Next() {
		var sid string
		var p int
		if err := colRows.Scan(&sid, &p); err != nil {
			t.Fatal(err)
		}
		colIDs = append(colIDs, sid)
		colPos = append(colPos, p)
	}
	if err := colRows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(colIDs, []string{"sc_so1", uSeries, "sc_so2"}) || !slices.Equal(colPos, []int{0, 1, 2}) {
		t.Fatalf("scoped collection_series = ids:%v pos:%v, want [sc_so1 %s sc_so2] [0 1 2]", colIDs, colPos, uSeries)
	}

	rlRows, err := store.DB().QueryContext(ctx, `SELECT book_id, position FROM readlist_books WHERE readlist_id='sc_rl' ORDER BY position ASC, book_id ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rlRows.Close()
	var rlIDs []string
	var rlPos []int
	for rlRows.Next() {
		var bid string
		var p int
		if err := rlRows.Scan(&bid, &p); err != nil {
			t.Fatal(err)
		}
		rlIDs = append(rlIDs, bid)
		rlPos = append(rlPos, p)
	}
	if err := rlRows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rlIDs, []string{"sc_bo1", uBook, "sc_bo2"}) || !slices.Equal(rlPos, []int{0, 1, 2}) {
		t.Fatalf("scoped readlist_books = ids:%v pos:%v, want [sc_bo1 %s sc_bo2] [0 1 2]", rlIDs, rlPos, uBook)
	}
}
