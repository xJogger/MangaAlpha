package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

type perfPlanStatement struct {
	sql  string
	args []any
	line string
}

type perfPlanContextKey struct{}

type perfPlanConnector struct {
	driver driver.Driver
	dsn    string
}

func (c perfPlanConnector) Driver() driver.Driver { return c.driver }

func (c perfPlanConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return perfPlanConn{
		Conn:    conn,
		query:   conn.(driver.QueryerContext),
		exec:    conn.(driver.ExecerContext),
		beginTx: conn.(driver.ConnBeginTx),
	}, nil
}

type perfPlanConn struct {
	driver.Conn
	query   driver.QueryerContext
	exec    driver.ExecerContext
	beginTx driver.ConnBeginTx
}

func recordPerfPlanStatement(ctx context.Context, query string, args []driver.NamedValue) {
	statements, ok := ctx.Value(perfPlanContextKey{}).(*[]perfPlanStatement)
	if !ok || !testsqlplan.ShouldExplainSQL(query) {
		return
	}
	values := make([]any, len(args))
	for i, arg := range args {
		values[i] = arg.Value
		if arg.Name != "" {
			values[i] = sql.Named(arg.Name, arg.Value)
		}
	}
	*statements = append(*statements, perfPlanStatement{query, values, perfPlanSource()})
}

func (c perfPlanConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	recordPerfPlanStatement(ctx, query, args)
	return c.exec.ExecContext(ctx, query, args)
}

func (c perfPlanConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.beginTx.BeginTx(ctx, opts)
}

func (c perfPlanConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	recordPerfPlanStatement(ctx, query, args)
	return c.query.QueryContext(ctx, query, args)
}

func (c perfPlanConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return perfPlanStmt{Stmt: st, query: query}, nil
}

func (c perfPlanConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var (
		st  driver.Stmt
		err error
	)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, query)
	} else {
		st, err = c.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return perfPlanStmt{Stmt: st, query: query}, nil
}

type perfPlanStmt struct {
	driver.Stmt
	query string
}

func (s perfPlanStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	recordPerfPlanStatement(ctx, s.query, args)
	if sq, ok := s.Stmt.(driver.StmtQueryContext); ok {
		return sq.QueryContext(ctx, args)
	}
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return s.Stmt.Query(vals) //nolint:staticcheck // SA1019: fallback for drivers implementing legacy driver.Stmt
}

func (s perfPlanStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	recordPerfPlanStatement(ctx, s.query, args)
	if se, ok := s.Stmt.(driver.StmtExecContext); ok {
		return se.ExecContext(ctx, args)
	}
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return s.Stmt.Exec(vals) //nolint:staticcheck // SA1019: fallback for drivers implementing legacy driver.Stmt
}

func perfPlanSource() string {
	var pcs [16]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "/internal/database.") && !strings.HasSuffix(frame.File, "_test.go") {
			return fmt.Sprintf("%s:%d", filepath.Base(frame.File), frame.Line)
		}
		if !more {
			return "unknown SQL call site"
		}
	}
}

func perfPlanFixture(t *testing.T, statsMode string) (*Store, string, string, []string) {
	t.Helper()
	store := openR1AStore(t)
	store.fts.stopCancel()
	store.fts.wg.Wait()
	for _, lib := range []string{"left", "right", "layer-a", "layer-b", "hidden"} {
		r1aLibrary(t, store, lib, lib != "hidden")
	}
	insertCatalogSeries(t, store, "layer-a", "physical-a", "Layer Work", make([]catalogBookTime, 3))
	insertCatalogSeries(t, store, "layer-b", "physical-b", "Layer Work", make([]catalogBookTime, 3))
	r1aExec(t, store, "UPDATE series SET relative_path='layer-work' WHERE library_id IN ('layer-a','layer-b')")
	r1aExec(t, store, "UPDATE books SET name=printf('Vol %d.cbz',number_sort) WHERE library_id IN ('layer-a','layer-b')")
	union, _, err := store.CreateUnionLibrary(t.Context(), "Union", true, []string{"layer-a", "layer-b"})
	if err != nil {
		t.Fatal(err)
	}
	var unionSeries string
	if err := store.db.QueryRow("SELECT id FROM series WHERE library_id=?", union.ID).Scan(&unionSeries); err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(t.Context(), BookQuery{SeriesID: unionSeries})
	if err != nil || len(books) < 3 {
		t.Fatalf("union fixture has %d books, error %v", len(books), err)
	}
	unionBooks := make([]string, len(books))
	for i, book := range books {
		unionBooks[i] = book.ID
	}

	// The skew includes a dominant book library, a selective subject, and an
	// activity user with far fewer progress rows than all other users combined.
	r1aExec(t, store, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<240)
INSERT INTO series(id,library_id,cid,name,relative_path,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('series-%03d',i),CASE WHEN i%12=0 THEN 'right' ELSE 'left' END,
 printf('cid-%03d',i), CASE WHEN i=1 THEN 'Silver Meridian' ELSE printf('Synthetic Work %03d',i) END,
 printf('series-%03d',i),printf('2026-01-%02d',i%28+1),printf('2026-02-%02d',i%28+1),'2000','2000','scan' FROM n`)
	r1aExec(t, store, `
WITH RECURSIVE volumes(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM volumes WHERE n<8)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT s.id||'-'||n,s.id,s.library_id,s.id||'/'||n,s.cid,printf('Vol %02d.cbz',n),4096,'',n,'2000','2000','scan'
FROM series s CROSS JOIN volumes WHERE s.library_id IN ('left','right')`)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,publisher,tags_json,genres_json,updated_at)
SELECT id,CASE WHEN id IN ('series-001','series-012',?) THEN 41 ELSE rowid+100 END,
 id LIKE 'series-%7', CASE WHEN library_id='right' THEN 'RightPub' WHEN library_id='left' THEN 'LeftPub' ELSE '' END,
 CASE WHEN id='series-001' THEN '["common","rare"]' ELSE '["common"]' END,
 CASE WHEN id LIKE 'series-%2' THEN '["adventure"]' ELSE '[]' END,'2000'
FROM series`, unionSeries)
	r1aExec(t, store, `INSERT INTO series_tags SELECT series_id,value FROM series_metadata,json_each(tags_json)`)
	r1aExec(t, store, `INSERT INTO series_genres SELECT series_id,value FROM series_metadata,json_each(genres_json)`)
	r1aExec(t, store, `INSERT INTO series_authors(series_id,name,role) SELECT id,CASE WHEN library_id='right' THEN 'Right Author' ELSE 'Left Author' END,'writer' FROM series WHERE library_id IN ('left','right')`)
	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
SELECT CASE WHEN number_sort=2 AND series_id IN ('series-001','series-012','series-013')
 THEN 'reader' ELSE 'other-'||number_sort END,id,series_id,number_sort=1,2,'2026-01-01T00:00:00Z'
FROM books`)
	r1aExec(t, store, `INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
VALUES('reader','series-001-2','series-001',2,2,8,'2000')`)
	r1aExec(t, store, `INSERT INTO book_metadata(book_id,title,tags_json) SELECT id,'Synthetic volume',CASE WHEN id='series-001-1' THEN '["rl-tag-a","rl-tag-b","book-left"]' WHEN library_id='right' AND number_sort=1 THEN '["book-right"]' WHEN library_id='left' AND number_sort=1 THEN '["book-left"]' ELSE '[]' END FROM books`)
	if err := store.DrainSearchFTSDirty(t.Context()); err != nil {
		t.Fatalf("drain fixture FTS: %v", err)
	}
	requireNoPlannerStats(t, store)
	r1aExec(t, store, `
INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
SELECT id,series_id,size,100,1,'2000' FROM books WHERE library_id='left' AND number_sort=1`)
	r1aExec(t, store, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
SELECT series_id,id,'v1','synthetic.jpg','image/jpeg',120,180,1024,'2000','2000'
FROM books WHERE library_id='left' AND number_sort=1`)
	r1aExec(t, store, `
INSERT OR IGNORE INTO users(id,username,password_hash,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at)
VALUES('reader','reader','hash','user',1,1,1,0,'2000','2000')`)
	r1aExec(t, store, `
INSERT INTO collections(id,user_id,name,ordered,kobo_sync,created_at,updated_at)
VALUES('col-kobo','reader','Kobo Sync Col',1,1,'2000','2000')`)
	r1aExec(t, store, `
INSERT INTO collection_series(collection_id,series_id,position)
VALUES('col-kobo','series-001',0)`)
	r1aExec(t, store, `
INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at)
VALUES('rl-reader','reader','Reader List','',1,1,'2000','2000')`)
	r1aExec(t, store, `
INSERT INTO readlist_books(readlist_id,book_id,position)
VALUES('rl-reader','series-001-1',0),('rl-reader','series-001-2',1)`)
	r1aExec(t, store, `
INSERT INTO kobo_devices(id,user_id,name,token_hash,token_preview,unread_only,created_at,updated_at)
VALUES('dev-kobo','reader','Perf Kobo','perf-kobo-hash','perf...',0,2000,2000)`)
	r1aExec(t, store, `
UPDATE books SET epub_layout='comic',epub_layout_version='v1',reading_dir_hint='rtl'
WHERE id='series-001-1'`)
	if statsMode != "stale" {
		perfSeedZipIndexes(t, store, union.ID)
	}
	if statsMode != "fresh" {
		r1aExec(t, store, "ANALYZE")
		var stats int
		if err := store.db.QueryRow("SELECT count(*) FROM sqlite_stat1").Scan(&stats); err != nil || stats == 0 {
			t.Fatalf("ANALYZE produced %d statistics rows, error %v", stats, err)
		}
	}

	if statsMode == "stale" {
		var stats int
		if err := store.db.QueryRow("SELECT count(*) FROM sqlite_stat1 WHERE tbl='zip_indexes'").Scan(&stats); err != nil || stats != 0 {
			t.Fatalf("empty zip_indexes has %d statistics rows, error %v", stats, err)
		}
		perfSeedZipIndexes(t, store, union.ID)
	}

	// Use the production driver for both execution and EXPLAIN. Keep the
	// original DB for cleanup. Only the production-call context is recorded.
	original := store.db
	traced := sql.OpenDB(perfPlanConnector{original.Driver(), SQLiteFileURI(store.Path(), "")})
	t.Cleanup(func() {
		store.db = original
		_ = traced.Close()
	})
	store.db = traced
	return store, union.ID, unionSeries, unionBooks
}

func perfSeedZipIndexes(t *testing.T, store *Store, union string) {
	t.Helper()
	payload := `["` + strings.Repeat("x", 24<<10) + `"]`
	r1aExec(t, store, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT id,'v1',8,?,100,'2000','2000' FROM (
 SELECT id FROM (
   SELECT id FROM books WHERE library_id IN ('left','right') AND number_sort=1 ORDER BY id LIMIT 200
 )
 UNION ALL SELECT id FROM books WHERE library_id IN (?, 'layer-a')
)`, payload, union)
}

func TestPerfQueryPlans(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fresh", "analyzed", "stale"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, union, unionSeries, unionBooks := perfPlanFixture(t, name)
			t.Run("admin", func(t *testing.T) {
				perfCheckAdminPlans(t, store, union)
			})
			scope := UserScope{UserID: "reader", AllowedLibraryIDs: []string{"left", "right", union, "layer-a", "layer-b"}}
			ctx := WithUserScope(t.Context(), scope)
			left := []string{"left"}
			type shelfCase struct {
				name  string
				query SeriesQuery
				total int64
			}
			for _, tc := range []shelfCase{
				{"single-default", SeriesQuery{LibraryIDs: left, Size: 20}, 196},
				{"single-updated", SeriesQuery{LibraryIDs: left, Size: 20, Sort: "lastModifiedDate,desc"}, 196},
				{"single-added", SeriesQuery{LibraryIDs: left, Size: 20, Sort: "createdDate,desc"}, 196},
				{"single-offset", SeriesQuery{LibraryIDs: left, Size: 20, Page: 8}, 196},
				{"all-visible", SeriesQuery{Size: 20}, 217},
				{"all-updated", SeriesQuery{Size: 20, Sort: "lastModifiedDate,desc"}, 217},
				{"all-added", SeriesQuery{Size: 20, Sort: "createdDate,desc"}, 217},
				{"all-updated-nsfw-only", SeriesQuery{Size: 20, Sort: "lastModifiedDate,desc", NSFWMode: " TRUE "}, 24},
				{"all-added-nsfw-only", SeriesQuery{Size: 20, Sort: "createdDate,desc", NSFWMode: "only"}, 24},
				{"union", SeriesQuery{LibraryIDs: []string{union}, Size: 20}, 1},
				{"rare-tag", SeriesQuery{Tags: []string{"rare"}, Size: 20}, 1},
				{"common-tag", SeriesQuery{Tags: []string{"COMMON"}, Size: 20}, 217},
				{"common-tag-offset", SeriesQuery{Tags: []string{"common"}, Page: 999, Size: 20}, 217},
				{"category", SeriesQuery{Genres: []string{"adventure"}, Size: 20}, 24},
				{"fts", SeriesQuery{Search: "Silver Meridian", Sort: "relevance,asc", Size: 20}, 1},
				{"fts-offset", SeriesQuery{Search: "Silver Meridian", Page: 999, Size: 20}, 1},
				{"grouped-single", SeriesQuery{LibraryIDs: left, GroupBangumi: true, Size: 20}, 196},
				{"grouped-all", SeriesQuery{GroupBangumi: true, Size: 20}, 215},
				{"grouped-filtered", SeriesQuery{GroupBangumi: true, Tags: []string{"common"}, Size: 20}, 215},
				{"grouped-rare", SeriesQuery{GroupBangumi: true, Tags: []string{"rare"}, Size: 20}, 1},
				{"exclude-tags-genres", SeriesQuery{ExcludeTags: []string{"rare", "book-right"}, ExcludeGenres: []string{"adventure"}, Size: 20}, 176},
				{"exclude-tags-genres-cjk", SeriesQuery{ExcludeTags: []string{"稀有"}, ExcludeGenres: []string{"冒險"}, Size: 20}, 217},
				{"include-all-and-exclude", SeriesQuery{IncludeAllTags: []string{"common", "book-left"}, ExcludeTags: []string{"rare"}, ExcludeGenres: []string{"adventure"}, NSFWMode: "exclude", Size: 20}, 175},
				{"exclude-nsfw-tag", SeriesQuery{ExcludeTags: []string{"NSFW"}, Size: 20}, 217},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx := ctx
					if tc.name == "all-updated" || tc.name == "all-added" ||
						tc.name == "all-updated-nsfw-only" || tc.name == "all-added-nsfw-only" ||
						tc.name == "include-all-and-exclude" || tc.name == "exclude-nsfw-tag" {
						ctx = WithUserScope(ctx, UserScope{UserID: "reader", AllLibraries: true, AllowNSFW: true, ShowNSFW: tc.name == "all-updated-nsfw-only" || tc.name == "all-added-nsfw-only" || tc.name == "include-all-and-exclude" || tc.name == "exclude-nsfw-tag"})
					}
					perfExplain(t, store, ctx, tc.name, func(ctx context.Context) error {
						items, total, err := store.SeriesPage(ctx, tc.query)
						if total != tc.total || len(items) != min(tc.query.Size, max(0, int(tc.total)-tc.query.offset())) {
							t.Errorf("series page returned %d/%d, want total %d", len(items), total, tc.total)
						}
						return err
					})
				})
			}
			t.Run("continue-reading", func(t *testing.T) {
				perfExplain(t, store, ctx, "continue-reading", func(ctx context.Context) error {
					activity, err := store.ReadingActivity(ctx, ReadingActivityQuery{InProgressOnly: true, MergeBangumi: true, Size: 8})
					if len(activity.Groups) != 2 || activity.TotalBooks != 3 {
						t.Errorf("activity returned %d groups and %d books", len(activity.Groups), activity.TotalBooks)
					}
					return err
				})
			})
			t.Run("books-single-updated", func(t *testing.T) {
				perfExplain(t, store, ctx, "books-single-updated", func(ctx context.Context) error {
					items, total, err := store.BooksPage(ctx, BookQuery{LibraryIDs: left, Size: 20, Sort: "lastModifiedDate,desc"})
					if err != nil || len(items) != 20 || total == 0 {
						return fmt.Errorf("books-single-updated: %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("books-all-updated", func(t *testing.T) {
				allCtx := WithUserScope(ctx, UserScope{UserID: "reader", AllLibraries: true})
				perfExplain(t, store, allCtx, "books-all-updated", func(ctx context.Context) error {
					items, total, err := store.BooksPage(ctx, BookQuery{Size: 20, Sort: "lastModifiedDate,desc"})
					if err != nil || len(items) != 20 || total == 0 {
						return fmt.Errorf("books-all-updated: %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("books-all-added", func(t *testing.T) {
				allCtx := WithUserScope(ctx, UserScope{UserID: "reader", AllLibraries: true})
				perfExplain(t, store, allCtx, "books-all-added", func(ctx context.Context) error {
					items, total, err := store.BooksPage(ctx, BookQuery{Size: 20, Sort: "createdDate,desc"})
					if err != nil || len(items) != 20 || total == 0 {
						return fmt.Errorf("books-all-added: %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("on-deck", func(t *testing.T) {
				onDeckCtx := WithUserScope(ctx, UserScope{UserID: "other-1.0", AllowedLibraryIDs: []string{"left", "right"}})
				perfExplain(t, store, onDeckCtx, "on-deck", func(ctx context.Context) error {
					items, total, err := store.OnDeckBooksPage(ctx, 0, 20)
					if err != nil || len(items) != 20 || total < 100 {
						return fmt.Errorf("on-deck: %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("series-detail", func(t *testing.T) {
				perfExplain(t, store, ctx, "series-detail", func(ctx context.Context) error {
					summary, err := store.SeriesDetailSummary(ctx, "series-001")
					if err != nil || summary.BookID != "series-001-2" || summary.Progress.BooksCount != 8 {
						return fmt.Errorf("series detail summary: %+v, %v", summary, err)
					}
					versions, err := store.LookupSeriesByBangumiSubject(ctx, 41)
					if err != nil || len(versions) != 3 {
						return fmt.Errorf("versions: %d, %v", len(versions), err)
					}
					sources, bookSources, err := store.UnionSeriesSourceDetails(ctx, unionSeries, unionBooks, true)
					if err != nil || len(sources) != 2 || len(bookSources) != len(unionBooks) {
						return fmt.Errorf("union sources: %d series, %d books, %v", len(sources), len(bookSources), err)
					}
					if _, err := store.SeriesBooksMetadataByID(ctx, "series-001"); err != nil {
						return err
					}
					items, total, err := store.BooksPage(ctx, BookQuery{SeriesID: "series-001", DirectSeriesAccess: true, Size: 3, Offset: 2})
					if err != nil || total != 8 || len(items) != 3 || items[0].ID != "series-001-3" {
						return fmt.Errorf("volume page: %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("book-detail", func(t *testing.T) {
				perfExplain(t, store, ctx, "book-detail", func(ctx context.Context) error {
					book, err := store.BookByID(ctx, "series-001-2")
					if err != nil {
						return err
					}
					meta, ok, err := store.BookMetadataByID(ctx, book.ID)
					if err != nil || !ok || meta.Title == "" {
						return fmt.Errorf("book metadata found=%v, %v", ok, err)
					}
					p, ok, err := store.BookReadProgress(ctx, book.ID)
					if err != nil || !ok || p.Page == nil || *p.Page != 2 {
						return fmt.Errorf("book progress found=%v, %v", ok, err)
					}
					page, ok, err := store.BookPageProgress(ctx, book.ID)
					if err != nil || !ok || page.LastLoadedPage != 2 {
						return fmt.Errorf("book page progress found=%v, %v", ok, err)
					}
					if _, _, err := store.ArchiveIndexStats(ctx, book.ID); err != nil {
						return err
					}
					if _, _, err := store.BookDownloadStats(ctx, book.ID); err != nil {
						return err
					}
					next, err := store.NextBookInSeries(ctx, book)
					if err != nil || next.ID != "series-001-3" {
						return fmt.Errorf("next book = %q, %v", next.ID, err)
					}
					prev, err := store.PreviousBookInSeries(ctx, book)
					if err != nil || prev.ID != "series-001-1" {
						return fmt.Errorf("previous book = %q, %v", prev.ID, err)
					}
					return nil
				})
			})
			t.Run("kobo-synced-books", func(t *testing.T) {
				perfExplain(t, store, ctx, "kobo-synced-books", func(ctx context.Context) error {
					items, err := store.ListKoboSyncedBooksByUser(ctx, "reader")
					if err != nil || len(items) != 8 {
						return fmt.Errorf("kobo synced books = %d, %v", len(items), err)
					}
					return nil
				})
			})
			t.Run("kobo-synced-books-ordered", func(t *testing.T) {
				perfExplain(t, store, ctx, "kobo-synced-books-ordered", func(ctx context.Context) error {
					items, err := store.ListKoboSyncedBooksOrderedForDevice(ctx, "dev-kobo")
					if err != nil || len(items) != 8 {
						return fmt.Errorf("kobo synced ordered books = %d, %v", len(items), err)
					}
					return nil
				})
			})
			t.Run("kobo-synced-unread-books-ordered", func(t *testing.T) {
				perfExplain(t, store, ctx, "kobo-synced-unread-books-ordered", func(ctx context.Context) error {
					items, err := store.ListKoboSyncedUnreadBooksOrderedForDevice(ctx, "dev-kobo")
					if err != nil || len(items) != 8 {
						return fmt.Errorf("kobo synced unread ordered books = %d, %v", len(items), err)
					}
					return nil
				})
			})
			t.Run("readlist-books-page", func(t *testing.T) {
				perfExplain(t, store, ctx, "readlist-books-page", func(ctx context.Context) error {
					items, total, err := store.ReadListBooksPage(ctx, "rl-reader", BookQuery{Size: 20})
					if err != nil || total != 2 || len(items) != 2 {
						return fmt.Errorf("readlist books page = %d/%d, %v", len(items), total, err)
					}
					return nil
				})
			})
			t.Run("save-book-read-progress", func(t *testing.T) {
				perfExplain(t, store, ctx, "save-book-read-progress", func(ctx context.Context) error {
					page := 2
					completed := false
					return store.UpdateBookReadProgress(ctx, Book{ID: "series-001-2", SeriesID: "series-001"}, &completed, &page)
				})
			})
			t.Run("clear-archive-indexes-epub-update", func(t *testing.T) {
				plan := explainR1A(t, store, `
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`)
				if !strings.Contains(plan, "idx_books_epub_state_nonempty") {
					t.Fatalf("ClearArchiveIndexes EPUB update did not hit idx_books_epub_state_nonempty:\n%s", plan)
				}
			})
			t.Run("taxonomy-global", func(t *testing.T) {
				store.shelf.clear()
				perfExplain(t, store, ctx, "taxonomy-global", func(ctx context.Context) error {
					tags, err := store.Tags(ctx, nil)
					if err != nil || !slices.Contains(tags, "common") || !slices.Contains(tags, "book-left") {
						return fmt.Errorf("Tags(global) = %v, %v", tags, err)
					}
					bookTags, err := store.BookTags(ctx, nil, "", "")
					if err != nil || !slices.Contains(bookTags, "book-left") || !slices.Contains(bookTags, "book-right") {
						return fmt.Errorf("BookTags(global) = %v, %v", bookTags, err)
					}
					genres, err := store.Genres(ctx, nil)
					if err != nil || !slices.Contains(genres, "adventure") {
						return fmt.Errorf("Genres(global) = %v, %v", genres, err)
					}
					pubs, err := store.Publishers(ctx, nil)
					if err != nil || !slices.Contains(pubs, "LeftPub") || !slices.Contains(pubs, "RightPub") {
						return fmt.Errorf("Publishers(global) = %v, %v", pubs, err)
					}
					authors, err := store.Authors(ctx, nil, "", "")
					if err != nil || len(authors) < 2 {
						return fmt.Errorf("Authors(global) = %v, %v", authors, err)
					}
					v2Authors, total, err := store.AuthorsPage(ctx, AuthorQuery{Unpaged: true})
					if err != nil || total < 2 || len(v2Authors) < 2 {
						return fmt.Errorf("AuthorsPage(global unpaged) = %v/%d, %v", v2Authors, total, err)
					}
					return nil
				})
			})
			t.Run("taxonomy-narrow-library", func(t *testing.T) {
				right := []string{"right"}
				store.shelf.clear()
				perfExplain(t, store, ctx, "taxonomy-narrow-library", func(ctx context.Context) error {
					tags, err := store.Tags(ctx, right)
					if err != nil || !slices.Contains(tags, "common") || !slices.Contains(tags, "book-right") || slices.Contains(tags, "book-left") {
						return fmt.Errorf("Tags(right) = %v, %v", tags, err)
					}
					bookTags, err := store.BookTags(ctx, right, "", "")
					if err != nil || !slices.Contains(bookTags, "book-right") || slices.Contains(bookTags, "book-left") {
						return fmt.Errorf("BookTags(right) = %v, %v", bookTags, err)
					}
					genres, err := store.Genres(ctx, right)
					if err != nil || !slices.Contains(genres, "adventure") {
						return fmt.Errorf("Genres(right) = %v, %v", genres, err)
					}
					pubs, err := store.Publishers(ctx, right)
					if err != nil || !slices.Contains(pubs, "RightPub") || slices.Contains(pubs, "LeftPub") {
						return fmt.Errorf("Publishers(right) = %v, %v", pubs, err)
					}
					authors, err := store.Authors(ctx, right, "", "")
					if err != nil || len(authors) != 1 || authors[0].Name != "Right Author" {
						return fmt.Errorf("Authors(right) = %v, %v", authors, err)
					}
					v2Authors, total, err := store.AuthorsPage(ctx, AuthorQuery{LibraryIDs: right, Unpaged: true})
					if err != nil || total != 1 || len(v2Authors) != 1 || v2Authors[0].Name != "Right Author" {
						return fmt.Errorf("AuthorsPage(right unpaged) = %v/%d, %v", v2Authors, total, err)
					}
					return nil
				})
			})
			t.Run("taxonomy-book-tags-scoped", func(t *testing.T) {
				perfExplain(t, store, ctx, "taxonomy-book-tags-scoped", func(ctx context.Context) error {
					seriesBookTags, err := store.BookTags(ctx, nil, "series-001", "")
					if err != nil || !slices.Contains(seriesBookTags, "book-left") {
						return fmt.Errorf("BookTags(series-001) = %v, %v", seriesBookTags, err)
					}
					rlBookTags, err := store.BookTags(ctx, nil, "", "rl-reader")
					if err != nil || !slices.Contains(rlBookTags, "rl-tag-a") || !slices.Contains(rlBookTags, "rl-tag-b") {
						return fmt.Errorf("BookTags(rl-reader) = %v, %v", rlBookTags, err)
					}
					return nil
				})
			})
			t.Run("bookshelf-tags-top20-global", func(t *testing.T) {
				store.shelf.clear()
				perfExplain(t, store, ctx, "bookshelf-tags-top20-global", func(ctx context.Context) error {
					tagsRes, err := store.BookshelfTagStats(ctx, BookshelfTaxonomyQuery{})
					if err != nil || len(tagsRes.Items) == 0 || tagsRes.Items[0].Name != "common" || tagsRes.Items[0].Count != 217 {
						return fmt.Errorf("BookshelfTagStats(global) = %+v, %v", tagsRes, err)
					}
					genresRes, err := store.BookshelfGenreStats(ctx, BookshelfTaxonomyQuery{})
					if err != nil || len(genresRes.Items) != 1 || genresRes.Items[0].Name != "adventure" || genresRes.Items[0].Count != 24 {
						return fmt.Errorf("BookshelfGenreStats(global) = %+v, %v", genresRes, err)
					}
					return nil
				})
			})
			t.Run("bookshelf-tags-top20-single-lib", func(t *testing.T) {
				right := []string{"right"}
				store.shelf.clear()
				perfExplain(t, store, ctx, "bookshelf-tags-top20-single-lib", func(ctx context.Context) error {
					tagsRes, err := store.BookshelfTagStats(ctx, BookshelfTaxonomyQuery{LibraryIDs: right})
					if err != nil || tagsRes.TotalUnique != 2 || len(tagsRes.Items) != 2 || tagsRes.Items[0].Count != 20 || tagsRes.Items[1].Count != 20 {
						return fmt.Errorf("BookshelfTagStats(right) = %+v, %v", tagsRes, err)
					}
					genresRes, err := store.BookshelfGenreStats(ctx, BookshelfTaxonomyQuery{LibraryIDs: right})
					if err != nil || len(genresRes.Items) != 1 || genresRes.Items[0].Name != "adventure" || genresRes.Items[0].Count != 4 {
						return fmt.Errorf("BookshelfGenreStats(right) = %+v, %v", genresRes, err)
					}
					return nil
				})
			})
		})
	}
}

type perfPlanCheck struct {
	sqlPart  string
	required []string
}

func perfPlanChecks(name string) []perfPlanCheck {
	switch name {
	case "admin-overview":
		return []perfPlanCheck{
			{"FROM global_stats_rollup", []string{"SEARCH global_stats_rollup USING INTEGER PRIMARY KEY (rowid=?)"}},
			{"sum(size),0) FROM books WHERE library_id", []string{"SEARCH books USING COVERING INDEX idx_books_library_size (library_id=?)"}},
			{"coalesce(sum(b.size),0) FROM books b WHERE b.series_id IN", []string{"SEARCH b USING COVERING INDEX idx_books_series_size (series_id=?)"}},
			{"WHERE sm.is_nsfw=1", []string{"SEARCH sm USING COVERING INDEX idx_series_metadata_nsfw_series (is_nsfw=?)"}},
			{"sm.scrape_status IN", []string{"(library_id=?)", "SEARCH sm USING", "(series_id=?"}},
		}
	case "libraries-counts":
		return []perfPlanCheck{
			{"GROUP BY library_id", []string{"SCAN series USING COVERING INDEX", "SCAN books USING COVERING INDEX idx_books_library_size"}},
		}
	case "series-performance":
		return []perfPlanCheck{
			{"z.page_count,z.index_duration_ns", []string{"SEARCH b USING INDEX|SEARCH b USING COVERING INDEX", "(series_id=?)", "SEARCH z USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
			{"z.version,z.index_duration_ns", []string{"SEARCH b USING INDEX|SEARCH b USING COVERING INDEX", "(series_id=?)", "SEARCH z USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "union-refresh-zip-indexes":
		return []perfPlanCheck{
			{"FROM zip_indexes z INDEXED BY idx_zip_indexes_summary", []string{
				"SCAN z USING COVERING INDEX idx_zip_indexes_summary",
				"SEARCH ubs USING INDEX idx_union_book_sources_src (source_book_id=?)",
				"SEARCH ub USING INDEX sqlite_autoindex_books_1 (id=?)",
				"SEARCH uz USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "continue-reading":
		return []perfPlanCheck{
			{"WITH matching AS", []string{"(user_id=? AND completed=?)", "(user_id=? AND book_id=?)", "SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)", "(group_key=? AND day_key=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "books-single-updated":
		return []perfPlanCheck{
			{"INDEXED BY idx_books_lib_sort_mod", []string{"SEARCH b USING INDEX idx_books_lib_sort_mod (library_id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "books-all-updated":
		return []perfPlanCheck{
			{"INDEXED BY idx_books_sort_mod", []string{"SCAN b USING INDEX idx_books_sort_mod", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "books-all-added":
		return []perfPlanCheck{
			{"INDEXED BY idx_books_sort_cre", []string{"SCAN b USING INDEX idx_books_sort_cre", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "on-deck":
		return []perfPlanCheck{
			{"WITH candidate_series AS", []string{"MATERIALIZE on_deck", "SEARCH b USING INDEX idx_books_series_eff_number (series_id=?)"}},
		}
	case "series-detail":
		return []perfPlanCheck{
			{"WITH scoped_books AS", []string{"(series_id=?)", "(user_id=? AND book_id=?)"}},
			{"WHERE sm.bgm_subject_id=?", []string{"(bgm_subject_id=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)", "SEARCH p USING COVERING INDEX idx_book_read_progress_series (user_id=? AND series_id=? AND completed=?)"}},
			{"FROM union_series_sources uss", []string{"(union_series_id=?)"}},
			{"FROM union_book_sources ubs", []string{"(union_book_id=?)", "(id=?)"}},
			{"SELECT count(*) FROM books b", []string{"idx_books_series_eff_number (series_id=?)"}},
			{"FROM books b INDEXED BY idx_books_series_eff_number LEFT JOIN zip_indexes", []string{"idx_books_series_eff_number (series_id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "book-detail":
		return []perfPlanCheck{
			{"WHERE b.id=?", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
			{"FROM book_metadata WHERE book_id=?", []string{"(book_id=?)"}},
			{"FROM book_read_progress WHERE user_id=? AND book_id=?", []string{"(user_id=? AND book_id=?)"}},
			{"FROM book_page_progress WHERE user_id=? AND book_id=?", []string{"(user_id=? AND book_id=?)"}},
			{"FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?", []string{"USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
			{"FROM book_download_stats WHERE book_id=?", []string{"(book_id=?)"}},
			{"FROM books cur", []string{"SEARCH cur USING INDEX sqlite_autoindex_books_1 (id=?)", "(series_id=? AND effective_number_sort=? AND name=?"}},
		}
	case "kobo-synced-books":
		return []perfPlanCheck{
			{"WITH opted_books AS", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "kobo-synced-books-ordered":
		return []perfPlanCheck{
			{"WITH opted_raw AS", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "kobo-synced-unread-books-ordered":
		return []perfPlanCheck{
			{"WITH opted_raw AS", []string{
				"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)",
				"USING COVERING INDEX idx_zip_indexes_summary (book_id=?)",
				"SEARCH p USING INDEX sqlite_autoindex_book_read_progress_1 (user_id=? AND book_id=?)",
			}},
		}
	case "readlist-books-page":
		return []perfPlanCheck{
			{"FROM readlist_books rb JOIN books b ON b.id=rb.book_id LEFT JOIN zip_indexes", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "save-book-read-progress":
		return []perfPlanCheck{
			{"SELECT b.series_id,COALESCE(z.page_count,0),COALESCE(p.completed,0)", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "USING COVERING INDEX idx_zip_indexes_summary (book_id=?)"}},
		}
	case "fts", "fts-offset", "category":
		return []perfPlanCheck{{"WITH _cand(series_id)", []string{"MATERIALIZE _cand", "SCAN f VIRTUAL TABLE INDEX", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}}}
	case "rare-tag", "common-tag", "common-tag-offset":
		return []perfPlanCheck{
			{"WITH _cand(series_id)", []string{"MATERIALIZE _cand", "SCAN f VIRTUAL TABLE INDEX", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)",
				"idx_series_tags_tag (tag=? AND series_id=?)", "idx_series_book_tags_nocase (tag=? AND series_id=?)"}},
		}
	case "grouped-single", "grouped-all":
		return []perfPlanCheck{
			{"WITH grouped AS MATERIALIZED", []string{"MATERIALIZE grouped", "(library_id=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
		}
	case "grouped-filtered", "grouped-rare":
		return []perfPlanCheck{
			{"WITH grouped AS MATERIALIZED", []string{"MATERIALIZE grouped", "SCAN f VIRTUAL TABLE INDEX", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
		}
	case "single-added":
		return []perfPlanCheck{{"s.sort_created_at AS _sort", []string{"idx_series_lib_sort_cre (library_id=?)"}}}
	case "single-updated":
		return []perfPlanCheck{{"s.sort_modified_at AS _sort", []string{"idx_series_lib_sort_mod (library_id=?)"}}}
	case "all-updated":
		return []perfPlanCheck{{"s.sort_modified_at AS _sort", []string{"SCAN s USING COVERING INDEX idx_series_sort_mod"}}}
	case "all-added":
		return []perfPlanCheck{{"s.sort_created_at AS _sort", []string{"SCAN s USING COVERING INDEX idx_series_sort_cre"}}}
	case "all-updated-nsfw-only":
		return []perfPlanCheck{{"s.sort_modified_at AS _sort", []string{"(is_nsfw=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}}}
	case "all-added-nsfw-only":
		return []perfPlanCheck{{"s.sort_created_at AS _sort", []string{"(is_nsfw=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}}}
	case "all-visible":
		return []perfPlanCheck{
			{"SELECT (SELECT count(*) FROM series", []string{"SEARCH series USING COVERING INDEX", "(library_id=?)", "(is_nsfw=?)"}},
			{" LIMIT ? OFFSET ?", []string{"SEARCH s USING COVERING INDEX", "(library_id=?)", "(is_nsfw=?)"}},
		}
	case "taxonomy-global":
		return []perfPlanCheck{
			{"FROM series_tags t INDEXED BY idx_series_tags_tag", []string{"USING COVERING INDEX idx_series_tags_tag (tag>?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
			{"FROM series_book_tags t INDEXED BY idx_series_book_tags_nocase", []string{"USING COVERING INDEX idx_series_book_tags_nocase (tag>?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
			{"FROM series_genres t INDEXED BY idx_series_genres_genre", []string{"USING COVERING INDEX idx_series_genres_genre (genre>?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
			{"FROM series_metadata sm INDEXED BY idx_series_metadata_pub_nsfw_series", []string{"USING COVERING INDEX idx_series_metadata_pub_nsfw_series (publisher>?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
			{"FROM series_authors sa INDEXED BY idx_series_authors_name", []string{"USING COVERING INDEX idx_series_authors_name (name>?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}},
		}
	case "taxonomy-narrow-library":
		return []perfPlanCheck{
			{"FROM series s CROSS JOIN series_tags t", []string{"(library_id=?)", "SEARCH t USING COVERING INDEX sqlite_autoindex_series_tags_1 (series_id=?)|SEARCH t USING INDEX sqlite_autoindex_series_tags_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_book_tags t", []string{"(library_id=?)", "SEARCH t USING PRIMARY KEY (series_id=?)|SEARCH t USING COVERING INDEX sqlite_autoindex_series_book_tags_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_genres t", []string{"(library_id=?)", "SEARCH t USING COVERING INDEX sqlite_autoindex_series_genres_1 (series_id=?)|SEARCH t USING INDEX sqlite_autoindex_series_genres_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_metadata sm", []string{"(library_id=?)", "SEARCH sm USING INDEX idx_series_metadata_fast (series_id=? AND is_nsfw=?)|SEARCH sm USING INDEX sqlite_autoindex_series_metadata_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_authors sa", []string{"(library_id=?)", "SEARCH sa USING COVERING INDEX sqlite_autoindex_series_authors_1 (series_id=?)|SEARCH sa USING INDEX sqlite_autoindex_series_authors_1 (series_id=?)"}},
		}
	case "taxonomy-book-tags-scoped":
		return []perfPlanCheck{
			{"FROM series_book_tags WHERE series_id=?", []string{"(series_id=?)"}},
			{"FROM readlist_books rb JOIN books b ON b.id=rb.book_id JOIN book_metadata bm", []string{"SEARCH b USING INDEX sqlite_autoindex_books_1 (id=?)", "SEARCH bm USING INDEX sqlite_autoindex_book_metadata_1 (book_id=?)"}},
		}
	case "exclude-tags-genres":
		return []perfPlanCheck{
			{"WITH _cand(series_id)", []string{
				"MATERIALIZE _cand",
				"SEARCH sg USING COVERING INDEX sqlite_autoindex_series_genres_1 (series_id=?)|SEARCH sg USING COVERING INDEX idx_series_genres_genre (genre=? AND series_id=?)",
				"SEARCH st USING COVERING INDEX sqlite_autoindex_series_tags_1 (series_id=?)|SEARCH st USING COVERING INDEX idx_series_tags_tag (tag=? AND series_id=?)",
				"SEARCH sbt USING PRIMARY KEY (series_id=?)|SEARCH sbt USING COVERING INDEX idx_series_book_tags_nocase (tag=? AND series_id=?)",
			}},
		}
	case "exclude-tags-genres-cjk":
		return []perfPlanCheck{
			{"WITH _cand(series_id)", []string{
				"MATERIALIZE _cand",
				"SEARCH sg USING COVERING INDEX sqlite_autoindex_series_genres_1 (series_id=?)",
				"SEARCH st USING COVERING INDEX sqlite_autoindex_series_tags_1 (series_id=?)",
				"SEARCH sbt USING PRIMARY KEY (series_id=?)",
			}},
		}
	case "include-all-and-exclude":
		return []perfPlanCheck{
			{"WITH _cand(series_id)", []string{
				"MATERIALIZE _cand",
				"SCAN f VIRTUAL TABLE INDEX",
				"SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)",
				"SEARCH sg USING COVERING INDEX sqlite_autoindex_series_genres_1 (series_id=?)|SEARCH sg USING COVERING INDEX idx_series_genres_genre (genre=? AND series_id=?)",
				"SEARCH st USING COVERING INDEX sqlite_autoindex_series_tags_1 (series_id=?)|SEARCH st USING COVERING INDEX idx_series_tags_tag (tag=? AND series_id=?)",
				"SEARCH sbt USING PRIMARY KEY (series_id=?)|SEARCH sbt USING COVERING INDEX idx_series_book_tags_nocase (tag=? AND series_id=?)",
			}},
		}
	case "exclude-nsfw-tag":
		return []perfPlanCheck{
			{"WITH _cand(series_id)", []string{
				"MATERIALIZE _cand",
				"SEARCH sm_age USING INDEX sqlite_autoindex_series_metadata_1 (series_id=?)",
				"SCAN bm_nsfw USING COVERING INDEX idx_book_metadata_nsfw",
				"SEARCH b_nsfw USING INDEX sqlite_autoindex_books_1 (id=?)",
			}},
		}
	case "bookshelf-tags-top20-global":
		return []perfPlanCheck{
			{"SELECT s.id FROM series s WHERE s.library_id IN", []string{"SEARCH s USING COVERING INDEX"}},
			{"FROM series_metadata sm INDEXED BY idx_series_metadata_nsfw_series", []string{"SEARCH sm USING COVERING INDEX idx_series_metadata_nsfw_series (is_nsfw=?)"}},
			{"FROM series_book_tags t INDEXED BY idx_series_book_tags_nocase", []string{"SEARCH t USING COVERING INDEX idx_series_book_tags_nocase (tag>?)"}},
			{"FROM series_tags t INDEXED BY idx_series_tags_tag", []string{"SEARCH t USING COVERING INDEX idx_series_tags_tag (tag>?)"}},
			{"FROM series_genres t INDEXED BY idx_series_genres_genre", []string{"SEARCH t USING COVERING INDEX idx_series_genres_genre (genre>?)"}},
		}
	case "bookshelf-tags-top20-single-lib":
		return []perfPlanCheck{
			{"FROM series s CROSS JOIN series_tags t", []string{"SEARCH s USING COVERING INDEX", "(library_id=?)", "SEARCH t USING COVERING INDEX sqlite_autoindex_series_tags_1 (series_id=?)|SEARCH t USING INDEX sqlite_autoindex_series_tags_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_book_tags t", []string{"SEARCH s USING COVERING INDEX", "(library_id=?)", "SEARCH t USING PRIMARY KEY (series_id=?)|SEARCH t USING COVERING INDEX sqlite_autoindex_series_book_tags_1 (series_id=?)"}},
			{"FROM series s CROSS JOIN series_genres t", []string{"SEARCH s USING COVERING INDEX", "(library_id=?)", "SEARCH t USING COVERING INDEX sqlite_autoindex_series_genres_1 (series_id=?)|SEARCH t USING INDEX sqlite_autoindex_series_genres_1 (series_id=?)"}},
		}
	default:
		return []perfPlanCheck{{" LIMIT ? OFFSET ?", []string{"(library_id=?)"}}}
	}
}

func perfExplain(t *testing.T, store *Store, ctx context.Context, name string, call func(context.Context) error) {
	t.Helper()
	started := time.Now()
	var statements []perfPlanStatement
	if err := call(context.WithValue(ctx, perfPlanContextKey{}, &statements)); err != nil {
		t.Fatal(err)
	}
	checks := perfPlanChecks(name)
	seen := make([]int, len(checks))
	var ftsStatements, seriesPageStatements int
	for _, stmt := range statements {
		sqlText := strings.Join(strings.Fields(stmt.sql), " ")
		if strings.Contains(sqlText, "series_search_fts MATCH") {
			ftsStatements++
		}
		if strings.Contains(sqlText, "_page AS MATERIALIZED") {
			seriesPageStatements++
		}
		plan, planRows := explainRowsR1A(t, store, stmt.sql, stmt.args...)
		for i, check := range checks {
			if !strings.Contains(sqlText, check.sqlPart) {
				continue
			}
			seen[i]++
			for _, required := range check.required {
				if !perfPlanContains(plan, required) {
					t.Errorf("%s missing %q\nSQL: %s\nplan:\n%s", stmt.line, required, sqlText, plan)
				}
			}
		}
		perfCheckPlanShape(t, name, stmt, sqlText, plan)
		for _, v := range testsqlplan.Analyze(stmt.sql, planRows, mainDBPlanGateConfig()) {
			t.Errorf("%s testsqlplan violation: %s", stmt.line, v.String())
		}
	}
	for i, check := range checks {
		if seen[i] == 0 {
			t.Errorf("no production statement matched %q", check.sqlPart)
		}
	}
	switch name {
	case "fts", "fts-offset", "rare-tag", "common-tag", "common-tag-offset", "category", "grouped-filtered", "grouped-rare":
		if ftsStatements != 1 || seriesPageStatements != 1 {
			t.Errorf("filtered shelf ran %d FTS statements and %d page statements, want one shared statement", ftsStatements, seriesPageStatements)
		}
	}
	if name == "continue-reading" && len(statements) > 2 {
		t.Errorf("continue reading ran %d SQL statements, want at most 2", len(statements))
	}
	if name == "on-deck" && len(statements) > 3 {
		t.Errorf("on-deck ran %d SQL statements, want at most 3 (no N+1)", len(statements))
	}
	t.Logf("explained %d production statements in %s", len(statements), time.Since(started))
}

func perfPlanContains(plan, alternatives string) bool {
	for _, key := range strings.Split(alternatives, "|") {
		if strings.Contains(plan, key) {
			return true
		}
	}
	return false
}

// SCAN on a materialized result, a small lookup table or an FTS virtual
// table with a MATCH constraint does not mean a scan of the base catalog.
func perfCheckPlanShape(t *testing.T, name string, stmt perfPlanStatement, query, plan string) {
	t.Helper()
	fail := func(reason string) {
		t.Errorf("%s %s\nSQL: %s\nargs: %v\nplan:\n%s", stmt.line, reason, query, stmt.args, plan)
	}
	grouped := strings.HasPrefix(query, "WITH grouped AS MATERIALIZED")
	page := strings.Contains(query, "_page AS MATERIALIZED")
	allDates := name == "all-updated" || name == "all-added"
	for _, alias := range []string{"books", "b", "ub", "cur", "series", "s", "sf", "_slib", "series_metadata", "sm", "gm",
		"sm_nsfw", "sm_n", "book_read_progress", "book_page_progress", "p", "book_metadata", "bm",
		"zip_indexes", "z", "uz", "series_thumbnails", "book_download_stats", "union_book_sources", "ubs", "union_series_sources", "uss"} {
		for _, step := range strings.Split(plan, "\n") {
			if step != "SCAN "+alias && !strings.HasPrefix(step, "SCAN "+alias+" ") {
				continue
			}
			switch {
			case name == "libraries-counts" && (alias == "series" || alias == "books") &&
				strings.Contains(query, "GROUP BY library_id") && strings.Contains(step, " USING COVERING INDEX "):
				// A cold catalog revision computes each library rollup in index order.
			case alias == "b" && strings.Contains(query, "FROM scoped_books b") && strings.Contains(plan, "SEARCH b USING INDEX"):
				// The ordered reading target scans only this series' volumes.
			case alias == "p" && page && (step == "SCAN p" || step == "SCAN p LEFT-JOIN"):
				// The scan reads the bounded _page CTE.
			case alias == "s" && allDates && page && strings.HasPrefix(step, "SCAN s USING COVERING INDEX idx_series_sort_"):
				// The date index scan stops after satisfying the page limit.
			case alias == "b" && (name == "books-all-updated" || name == "books-all-added") && strings.HasPrefix(step, "SCAN b USING INDEX idx_books_sort_"):
				// Global book date-index scan stops after satisfying LIMIT/OFFSET.
			case name == "union-refresh-zip-indexes" && alias == "z" && strings.Contains(step, " USING COVERING INDEX idx_zip_indexes_summary"):
				// Union archive index sync drives from the compact covering summary index instead of scanning all union books.
			default:
				fail("unexpected base-table scan of " + alias)
			}
		}
	}
	if name == "union-refresh-zip-indexes" && strings.Contains(plan, "TEMP B-TREE") {
		fail("union archive index reverse lookup must avoid TEMP B-TREE")
	}
	if (name == "books-single-updated" || name == "books-all-updated" || name == "books-all-added") &&
		strings.Contains(query, "LIMIT ? OFFSET ?") && strings.Contains(plan, "TEMP B-TREE FOR ORDER BY") {
		fail("book date-index pagination must avoid TEMP B-TREE FOR ORDER BY")
	}
	if name == "taxonomy-global" && strings.Contains(query, "GROUP BY") && strings.Contains(plan, "TEMP B-TREE") {
		fail("global taxonomy early-stop query must avoid TEMP B-TREE")
	}
	if (name == "bookshelf-tags-top20-global" || name == "bookshelf-tags-top20-single-lib") &&
		!strings.Contains(query, "FROM libraries l") && strings.Contains(plan, "TEMP B-TREE") {
		fail("bookshelf taxonomy aggregation must avoid TEMP B-TREE")
	}
	if (name == "exclude-tags-genres" || name == "exclude-tags-genres-cjk") &&
		(strings.Contains(plan, "TEMP B-TREE FOR DISTINCT") || strings.Contains(plan, "TEMP B-TREE FOR GROUP BY") || strings.Contains(plan, "COMPOUND SUBQUERIES")) {
		fail("exclude tags/genres must use correlated NOT EXISTS covering index probes without TEMP B-TREE materialization")
	}

	if strings.Contains(query, "CROSS JOIN zip_indexes z") {
		remaining := plan
		for _, alias := range []string{"b", "z"} {
			var found bool
			_, remaining, found = strings.Cut(remaining, "SEARCH "+alias+" ")
			if !found {
				fail("archive index lookups must follow the selected book rows")
				break
			}
		}
	}

	if strings.HasPrefix(name, "all-") && strings.Contains(query, "FROM books") {
		fail("cold series count touched the books table")
	}
	if strings.Contains(query, "FROM books cur") &&
		(strings.Count(plan, "SEARCH b USING INDEX idx_books_series_eff_number (series_id=?") != 3 || strings.Contains(plan, "TEMP B-TREE")) {
		fail("adjacent volume must use three bounded series range seeks without sorting")
	}
	if grouped {
		sortLimit := 2
		if page {
			sortLimit = 3
		}
		if strings.Count(plan, "MATERIALIZE grouped") != 1 || strings.Count(plan, "TEMP B-TREE FOR ORDER BY") > sortLimit {
			fail("grouped shelf exceeded the materialization or sort budget")
		}
		if name == "grouped-rare" && perfPlanContains(plan, "SEARCH s USING INDEX idx_series_seen_scan (library_id=?)|SEARCH s USING INDEX idx_series_library_name (library_id=?)|SEARCH s USING COVERING INDEX idx_series_lib_sort_") {
			fail("rare grouped tag must drive from FTS candidates")
		}
	}
	if page {
		if !strings.Contains(query, "_page AS MATERIALIZED (SELECT s.id,") ||
			!strings.Contains(query, "series s ON s.id=p.id") ||
			strings.Count(plan, "MATERIALIZE _page") != 1 ||
			!strings.Contains(plan, "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)") {
			fail("shelf must slice narrow IDs before fetching full series rows")
		}
		// The outer query may sort the bounded result to restore order.
		pagePlan, _, _ := strings.Cut(plan, "SCAN p")
		if (allDates || name == "single-updated" || name == "single-added") && strings.Contains(pagePlan, "TEMP B-TREE") {
			fail("date-index pagination must avoid sorting before LIMIT")
		}
		if strings.Contains(query, "series_search_fts MATCH") {
			ftsTerms := 1
			if name == "fts" || name == "fts-offset" || name == "include-all-and-exclude" {
				ftsTerms = 2 // One seek per term of "Silver Meridian" or per IncludeAllTags item.
			}
			if strings.Count(plan, "SCAN f VIRTUAL TABLE INDEX") != ftsTerms ||
				!strings.Contains(query, "_total LEFT JOIN _page p") ||
				(!grouped && strings.Count(plan, "MATERIALIZE _cand") != 1) {
				fail("filtered shelf must share one candidate set with the exact total")
			}
		}
	}
}

func TestOnDeckBooksPageSemanticsAndConstantQueries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, lib := range []Library{
		{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true},
		{ID: "lib2", Name: "Lib 2", RootCID: "lib2", Enabled: true},
		{ID: "disabled", Name: "Disabled", RootCID: "disabled", Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Seed 25 candidate series:
	// - s-01..s-20 (lib1): vol 1 completed, vol 2 unread -> on deck (s-05 & s-06 share updated_at to test series_id ASC tie-break)
	// - s-21 (lib2): vol 1 completed, vol 2 unread -> on deck (visible when lib2 allowed)
	// - s-22 (lib1): vol 1 completed, vol 2 in-progress -> NOT on deck
	// - s-23 (lib1): vol 1 & vol 2 both completed -> NOT on deck
	// - s-24 (lib1, NSFW): vol 1 completed, vol 2 unread -> only when ShowNSFW=true
	// - s-25 (disabled): vol 1 completed, vol 2 unread -> excluded
	for i := 1; i <= 25; i++ {
		sid := fmt.Sprintf("s-%02d", i)
		libID := "lib1"
		if i == 21 {
			libID = "lib2"
		} else if i == 25 {
			libID = "disabled"
		}
		insertCatalogSeries(t, store, libID, sid, sid, []catalogBookTime{{}, {}})
		ts := fmt.Sprintf("2026-01-%02dT00:00:00Z", i)
		if i == 5 || i == 6 {
			ts = "2026-01-05T12:00:00Z"
		}
		// Mark volume 1 (book-a) completed.
		r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('u1',?,?,1,10,?)`, sid+"-book-a", sid, ts)
		if i == 22 {
			// Volume 2 in-progress -> disqualifies series.
			r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('u1',?,?,0,3,?)`, sid+"-book-b", sid, ts)
		}
		if i == 23 {
			// Volume 2 also completed -> no unread book left.
			r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('u1',?,?,1,10,?)`, sid+"-book-b", sid, ts)
		}
		if i == 24 {
			r1aExec(t, store, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES(?,1,'2026-01-01T00:00:00Z')`, sid)
		}
	}

	// Instrument store.db to assert constant SQL query count (no N+1 loop!).
	original := store.db
	traced := sql.OpenDB(perfPlanConnector{original.Driver(), SQLiteFileURI(store.Path(), "")})
	defer func() {
		store.db = original
		_ = traced.Close()
	}()
	store.db = traced

	uCtx := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true, AllowNSFW: true, ShowNSFW: false})
	var stmts []perfPlanStatement
	books, total, err := store.OnDeckBooksPage(context.WithValue(uCtx, perfPlanContextKey{}, &stmts), 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	if total != 21 || len(books) != 5 {
		t.Fatalf("page 0: len=%d total=%d, want 5/21", len(books), total)
	}
	if len(stmts) > 3 {
		t.Fatalf("OnDeckBooksPage executed %d SQL queries for 21 candidate series, want <= 3", len(stmts))
	}
	// Most recent completed is s-21 (Jan 21), then s-20..s-17.
	wantFirst5 := []string{"s-21-book-b", "s-20-book-b", "s-19-book-b", "s-18-book-b", "s-17-book-b"}
	for i, want := range wantFirst5 {
		if books[i].ID != want {
			t.Fatalf("page 0 item %d = %q, want %q", i, books[i].ID, want)
		}
	}

	// Check tie-break order for s-05 & s-06 (same timestamp -> s-05 before s-06).
	allBooks, allTotal, err := store.OnDeckBooksPage(uCtx, 0, 50)
	if err != nil || allTotal != 21 || len(allBooks) != 21 {
		t.Fatalf("all SFW on-deck = %d/%d, err=%v", len(allBooks), allTotal, err)
	}
	idx5, idx6 := -1, -1
	for i, b := range allBooks {
		if b.ID == "s-05-book-b" {
			idx5 = i
		}
		if b.ID == "s-06-book-b" {
			idx6 = i
		}
	}
	if idx5 < 0 || idx6 != idx5+1 {
		t.Fatalf("tie-break failed: idx(s-05)=%d idx(s-06)=%d", idx5, idx6)
	}

	// Out-of-range page must preserve exact total and return empty slice.
	emptyPage, outTotal, err := store.OnDeckBooksPage(uCtx, 10, 5)
	if err != nil || len(emptyPage) != 0 || outTotal != 21 {
		t.Fatalf("out-of-range page = %d/%d, err=%v, want 0/21", len(emptyPage), outTotal, err)
	}

	// ShowNSFW=true includes s-24 at the top (Jan 24).
	nsfwCtx := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	nsfwBooks, nsfwTotal, err := store.OnDeckBooksPage(nsfwCtx, 0, 1)
	if err != nil || nsfwTotal != 22 || len(nsfwBooks) != 1 || nsfwBooks[0].ID != "s-24-book-b" {
		t.Fatalf("NSFW on-deck = %+v/%d, err=%v", nsfwBooks, nsfwTotal, err)
	}

	// Restricted library scope excludes lib2 (s-21).
	lib1Ctx := WithUserScope(ctx, UserScope{UserID: "u1", AllowedLibraryIDs: []string{"lib1"}})
	lib1Books, lib1Total, err := store.OnDeckBooksPage(lib1Ctx, 0, 1)
	if err != nil || lib1Total != 20 || len(lib1Books) != 1 || lib1Books[0].ID != "s-20-book-b" {
		t.Fatalf("lib1-only on-deck = %+v/%d, err=%v", lib1Books, lib1Total, err)
	}
}

func TestPublishersCoveringIndexPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _, _, _ := perfPlanFixture(t, "analyzed")
	r1aExec(t, store, `UPDATE series_metadata SET publisher=printf('Publisher %02d', rowid%15) WHERE rowid%2=0`)
	r1aExec(t, store, `ANALYZE`)
	pubs, err := store.Publishers(ctx, nil)
	if err != nil || len(pubs) == 0 {
		t.Fatalf("Publishers = %v, %v", pubs, err)
	}
	plan := explainR1A(t, store, `
SELECT DISTINCT sm.publisher
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.publisher<>'' AND s.library_id IN ('left','right') AND sm.is_nsfw=0
ORDER BY sm.publisher COLLATE NOCASE ASC`)
	if !strings.Contains(plan, "USING COVERING INDEX idx_series_metadata_pub_nsfw_series") {
		t.Fatalf("Publishers query did not use covering index idx_series_metadata_pub_nsfw_series:\n%s", plan)
	}
}

func TestPerfBooksPageMultiSortNarrowCTEPlanAndOrder(t *testing.T) {
	t.Parallel()
	store, _, _, _ := perfPlanFixture(t, "analyzed")
	scope := UserScope{UserID: "reader", AllowedLibraryIDs: []string{"left", "right"}}
	ctx := WithUserScope(t.Context(), scope)

	// Give books varied sizes so multi-field sort exercises deterministic non-legacy sorting.
	r1aExec(t, store, `UPDATE books SET size = (rowid % 17) * 1024 + 512 WHERE library_id IN ('left','right')`)

	for _, tc := range []struct {
		name    string
		query   BookQuery
		wantLen int
	}{
		{
			name:    "paged-multi-sort",
			query:   BookQuery{LibraryIDs: []string{"left"}, Page: 1, Size: 15, Sorts: []string{"fileSize,desc", "metadata.numberSort,asc"}},
			wantLen: 15,
		},
		{
			name:    "paged-series-number-sort",
			query:   BookQuery{LibraryIDs: []string{"left"}, Page: 0, Size: 20, Sorts: []string{"series,asc", "metadata.numberSort,desc"}},
			wantLen: 20,
		},
		{
			name:    "unpaged-multi-sort",
			query:   BookQuery{LibraryIDs: []string{"right"}, Unpaged: true, Sorts: []string{"fileSize,asc", "metadata.title,desc"}},
			wantLen: 160,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var statements []perfPlanStatement
			traceCtx := context.WithValue(ctx, perfPlanContextKey{}, &statements)
			items, total, err := store.BooksPage(traceCtx, tc.query)
			if err != nil {
				t.Fatalf("BooksPage(%s): %v", tc.name, err)
			}
			if total == 0 || len(items) != tc.wantLen {
				t.Fatalf("BooksPage(%s) returned %d/%d, want len=%d", tc.name, len(items), total, tc.wantLen)
			}

			var pageStmt *perfPlanStatement
			for i := range statements {
				if strings.Contains(statements[i].sql, "WITH _page AS MATERIALIZED") {
					pageStmt = &statements[i]
					break
				}
			}
			if pageStmt == nil {
				t.Fatalf("BooksPage(%s) did not use two-stage narrow _page CTE; statements=%d", tc.name, len(statements))
			}
			if !strings.Contains(pageStmt.sql, "SELECT b.rowid AS book_rowid") ||
				!strings.Contains(pageStmt.sql, "CROSS JOIN books b ON b.rowid=_pg.book_rowid") ||
				!strings.Contains(pageStmt.sql, "INDEXED BY idx_zip_indexes_summary") ||
				!strings.Contains(pageStmt.sql, "ORDER BY _pg._rn ASC") {
				t.Fatalf("BooksPage(%s) CTE missing required narrow projection/index clauses:\n%s", tc.name, pageStmt.sql)
			}
			if tc.query.Unpaged && strings.Contains(pageStmt.sql, "OFFSET ?") {
				t.Fatalf("unpaged BooksPage(%s) must not emit OFFSET ?:\n%s", tc.name, pageStmt.sql)
			}
			plan := explainR1A(t, store, pageStmt.sql, pageStmt.args...)
			if !strings.Contains(plan, "MATERIALIZE _page") || !strings.Contains(plan, "idx_zip_indexes_summary") {
				t.Fatalf("BooksPage(%s) EXPLAIN QUERY PLAN missing MATERIALIZE _page or idx_zip_indexes_summary:\n%s", tc.name, plan)
			}
			if strings.Contains(plan, "SCAN z") || strings.Contains(plan, "SCAN zip_indexes") {
				t.Fatalf("BooksPage(%s) scanned zip_indexes table:\n%s", tc.name, plan)
			}
		})
	}
}
