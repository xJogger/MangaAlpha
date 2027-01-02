package database

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

func perfCheckAdminPlans(t *testing.T, store *Store, union string) {
	t.Helper()
	ctx := WithUserScope(t.Context(), UserScope{IsAdmin: true, AllowNSFW: true})
	t.Run("admin-overview", func(t *testing.T) {
		perfExplain(t, store, ctx, "admin-overview", func(ctx context.Context) error {
			if _, _, _, _, err := store.Counts(ctx); err != nil {
				return err
			}
			if _, err := store.NSFWSeriesCount(ctx); err != nil {
				return err
			}
			if _, _, _, err := store.ScrapeSummary(ctx); err != nil {
				return err
			}
			stats, err := store.GlobalPerformance(ctx)
			if err == nil && (stats.IndexCount < 200 || stats.CoverCount == 0 || stats.DownloadSamples == 0 ||
				stats.IndexAverageDurationNs != 0 || stats.CoverAverageDurationNs != 0) {
				t.Errorf("unexpected global performance: %+v", stats)
			}
			return err
		})
		var statements []perfPlanStatement
		if _, err := store.GlobalPerformance(context.WithValue(ctx, perfPlanContextKey{}, &statements)); err != nil {
			t.Fatal(err)
		}
		if len(statements) != 0 {
			t.Fatalf("warm global performance ran %d SQL statements", len(statements))
		}
	})
	t.Run("libraries-counts", func(t *testing.T) {
		perfExplain(t, store, ctx, "libraries-counts", func(ctx context.Context) error {
			_, err := store.Libraries(ctx, false)
			return err
		})
		var statements []perfPlanStatement
		trace := context.WithValue(ctx, perfPlanContextKey{}, &statements)
		libraries, err := store.Libraries(trace, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range statements {
			if strings.Contains(stmt.sql, "GROUP BY library_id") {
				t.Fatalf("warm library list repeated the aggregate: %s", stmt.sql)
			}
		}
		for _, lib := range libraries {
			if lib.ID == "left" && (lib.SeriesCount != 220 || lib.BookCount != 1760 || lib.ComicBytes != 1760*4096) {
				t.Fatalf("unexpected library rollup: %+v", lib)
			}
		}
	})
	t.Run("series-performance", func(t *testing.T) {
		perfExplain(t, store, ctx, "series-performance", func(ctx context.Context) error {
			if _, err := store.ArchiveIndexStatsBySeries(ctx, "series-001"); err != nil {
				return err
			}
			_, err := store.SeriesPerformance(ctx, "series-001", nil)
			return err
		})
	})
	t.Run("union-refresh-zip-indexes", func(t *testing.T) {
		perfExplain(t, store, ctx, "union-refresh-zip-indexes", func(ctx context.Context) error {
			return perfSyncCachedUnionIndexes(ctx, store, union)
		})
	})
}

func perfSyncCachedUnionIndexes(ctx context.Context, store *Store, union string) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	copied, err := syncUnionZipIndexesTx(ctx, tx, union, func() error {
		return fmt.Errorf("union unexpectedly tried to inherit an archive index")
	})
	if err != nil {
		return err
	}
	if copied != 0 {
		return fmt.Errorf("union inherited %d archive indexes, want zero", copied)
	}
	return nil
}

func TestPerfGlobalPerformanceInvalidation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, lib := range []string{"top", "bottom", "standalone"} {
		r1aLibrary(t, store, lib, true)
		insertCatalogSeries(t, store, lib, lib+"-work", "Work", make([]catalogBookTime, 1))
	}
	// Seed the pre-existing cover before making the first cached read.
	r1aExec(t, store, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('standalone-work','standalone-work-book-a','v1','synthetic.jpg','image/jpeg',1,1,1,'2000','2000')`)
	check := func(indexes, covers, bytes, samples int64) {
		t.Helper()
		want := GlobalPerformanceStats{
			IndexCount: indexes, CoverCount: covers, DownloadBytes: bytes, DownloadSamples: samples,
			DownloadDurationNs: samples * int64(time.Second),
		}
		got, err := store.GlobalPerformance(ctx)
		if err != nil || got != want {
			t.Fatalf("GlobalPerformance = %+v, %v, want %+v", got, err, want)
		}
	}
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"top", "bottom"})
	if err != nil {
		t.Fatal(err)
	}
	check(0, 1, 0, 0)

	if err := store.RecordArchiveIndexBuild(ctx, "top-work-book-a", "v1", "[]", 1, 0); err != nil {
		t.Fatal(err)
	}
	check(1, 1, 0, 0)
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}
	check(2, 1, 0, 0)
	if err := store.DeleteArchiveIndex(ctx, "top-work-book-a"); err != nil {
		t.Fatal(err)
	}
	check(1, 1, 0, 0)

	if err := store.RecordArchiveIndexBuild(ctx, "standalone-work-book-a", "v1", "[]", 1, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordBookDownload(ctx, Book{ID: "standalone-work-book-a"}, 128, time.Second); err != nil {
		t.Fatal(err)
	}
	check(2, 1, 128, 1)
	if err := store.DeleteLibrary(ctx, "standalone"); err != nil {
		t.Fatal(err)
	}
	check(1, 0, 0, 0)
	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	check(0, 0, 0, 0)
}

func TestPerfZipIndexesOverflowNoScan(t *testing.T) {
	t.Parallel()
	fixture, union, _, _ := perfPlanFixture(t, "stale")
	// Seed ALL 8 volumes of series-001 with 24 KiB overflow payloads so a multi-volume
	// series lookup that touched zip_indexes table pages would read >= 48 overflow pages.
	payload := `["` + strings.Repeat("x", 24<<10) + `"]`
	r1aExec(t, fixture, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT id,'v1',8,?,100,'2000','2000' FROM books WHERE series_id='series-001'
ON CONFLICT(book_id) DO UPDATE SET
 version=excluded.version,page_count=excluded.page_count,index_json=excluded.index_json,
 index_duration_ns=excluded.index_duration_ns,updated_at=excluded.updated_at`, payload)
	var pageSize, overflow int
	if err := fixture.db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.QueryRow(`SELECT count(*) FROM dbstat WHERE name='zip_indexes' AND pagetype='overflow'`).Scan(&overflow); err != nil {
		t.Fatal(err)
	}
	if min(pageSize, 24<<10)*overflow < 200*(20<<10) {
		t.Fatalf("fixture has only %d overflow pages of %d bytes", overflow, pageSize)
	}

	// Assert EXPLAIN QUERY PLAN uses COVERING INDEX idx_zip_indexes_summary on the stale DB.
	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{
			"series-performance-covering",
			`SELECT z.book_id,z.version,z.index_duration_ns,z.updated_at FROM books b CROSS JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id WHERE b.series_id=?`,
			[]any{"series-001"},
		},
		{
			"union-sync-covering",
			`SELECT ub.id, ub.file_id, ub.name, ub.size, ub.sha1, ub.file_modified_at, ubs.source_book_id, ubs.priority, z.page_count, z.index_duration_ns, z.created_at, z.updated_at
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
CROSS JOIN union_book_sources ubs INDEXED BY idx_union_book_sources_src ON ubs.source_book_id=z.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id
LEFT JOIN zip_indexes uz INDEXED BY idx_zip_indexes_summary ON uz.book_id=ub.id
WHERE ub.library_id=? AND ubs.source_size=ub.size AND uz.book_id IS NULL`,
			[]any{union},
		},
	} {
		plan := explainR1A(t, fixture, tc.query, tc.args...)
		if !strings.Contains(plan, "USING COVERING INDEX idx_zip_indexes_summary") {
			t.Fatalf("%s did not hit covering summary index:\n%s", tc.name, plan)
		}
	}

	measureCold := func(t *testing.T, path string, run func(context.Context, *Store) error) {
		t.Helper()
		db, err := sql.Open("sqlite", SQLiteFileURI(path, "mode=ro&cache=private"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		// Parse the schema before measuring, leaving the archive tables cold.
		var schema int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&schema); err != nil {
			t.Fatal(err)
		}
		before := perfSQLiteCacheMisses(t, db)
		if err := run(t.Context(), &Store{db: db}); err != nil {
			t.Fatal(err)
		}
		misses := perfSQLiteCacheMisses(t, db) - before
		t.Logf("%d cold page misses with %d archive index overflow pages", misses, overflow)
		if misses <= 0 || misses >= 50 {
			t.Fatalf("read %d pages, want between 1 and 49", misses)
		}
	}

	for _, tc := range []struct {
		name string
		run  func(context.Context, *Store) error
	}{
		{"global-performance", func(ctx context.Context, s *Store) error {
			_, err := s.GlobalPerformance(ctx)
			return err
		}},
		{"union-index-sync", func(ctx context.Context, s *Store) error {
			return perfSyncCachedUnionIndexes(ctx, s, union)
		}},
		{"series-performance-multivolume", func(ctx context.Context, s *Store) error {
			stats, err := s.SeriesPerformance(ctx, "series-001", nil)
			if err == nil && stats.IndexedBooksCount != 8 {
				return fmt.Errorf("series-001 indexed books = %d, want 8", stats.IndexedBooksCount)
			}
			return err
		}},
		{"archive-index-stats-by-series-multivolume", func(ctx context.Context, s *Store) error {
			byBook, err := s.ArchiveIndexStatsBySeries(ctx, "series-001")
			if err == nil && len(byBook) != 8 {
				return fmt.Errorf("series-001 stats count = %d, want 8", len(byBook))
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			measureCold(t, fixture.Path(), tc.run)
		})
	}

	// Non-empty uz.book_id IS NULL union sync scenario: delete union zip_indexes while
	// layer-a retains 24 KiB overflow rows, then probe queryUnionZipIndexesToSync cold.
	r1aExec(t, fixture, `DELETE FROM zip_indexes WHERE book_id IN (SELECT id FROM books WHERE library_id=?)`, union)
	t.Run("union-index-sync-nonempty", func(t *testing.T) {
		measureCold(t, fixture.Path(), func(ctx context.Context, s *Store) error {
			rows, err := queryUnionZipIndexesToSync(ctx, s.db, union)
			if err != nil {
				return err
			}
			if len(rows) != 3 {
				return fmt.Errorf("queryUnionZipIndexesToSync returned %d rows, want 3", len(rows))
			}
			return nil
		})
	})
}

func perfSQLiteCacheMisses(t *testing.T, db *sql.DB) int32 {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var misses int32
	err = conn.Raw(func(raw any) error {
		// The driver exposes sqlite3 through Raw but has no db_status wrapper.
		// As in the HTTP SQL trace, check its layout before invoking the API.
		driverConn := reflect.ValueOf(raw)
		if driverConn.Kind() != reflect.Pointer || driverConn.IsNil() {
			return fmt.Errorf("unexpected modernc SQLite connection type %T", raw)
		}
		driverConn = driverConn.Elem()
		handle, tlsField := driverConn.FieldByName("db"), driverConn.FieldByName("tls")
		if !handle.IsValid() || handle.Kind() != reflect.Uintptr ||
			!tlsField.IsValid() || tlsField.Type() != reflect.TypeFor[*libc.TLS]() {
			return fmt.Errorf("modernc SQLite connection layout changed")
		}
		tls := (*libc.TLS)(tlsField.UnsafePointer())
		// The translated SQLite API writes to libc memory addresses, so allocate
		// two C ints on the same TLS stack used by the driver.
		counters := tls.Alloc(8)
		defer tls.Free(8)
		if rc := sqlite.Xsqlite3_db_status(tls, uintptr(handle.Uint()), sqlite.SQLITE_DBSTATUS_CACHE_MISS,
			counters, counters+4, 0); rc != sqlite.SQLITE_OK {
			return fmt.Errorf("sqlite3_db_status returned %d", rc)
		}
		misses = int32(binary.NativeEndian.Uint32(libc.GoBytes(counters, 4)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return misses
}

func TestPerfOptimizeCreatesPlannerStats(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib", true)
	insertCatalogSeries(t, store, "lib", "work", "Work", nil)
	requireNoPlannerStats(t, store)
	if err := store.optimizeQueryPlanner(t.Context()); err != nil {
		t.Fatal(err)
	}
	var stats int
	if err := store.db.QueryRowContext(t.Context(),
		"SELECT count(*) FROM sqlite_stat1 WHERE tbl='series'").Scan(&stats); err != nil || stats == 0 {
		t.Fatalf("PRAGMA optimize produced %d series statistics rows, error %v", stats, err)
	}
	var busyTimeout int
	if err := store.db.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil || busyTimeout != 30000 {
		t.Fatalf("PRAGMA busy_timeout after optimize = %d, error %v, want 30000", busyTimeout, err)
	}
}

func TestPerfRollupScalingRatioGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// 160-byte pad + 10-byte prefix ("bk-000001-") = 170-byte realistic Base64-like book IDs.
	longPad := strings.Repeat("AbCdEf0123456789_-", 8) + "AbCdEf0123456789"
	payload := `["` + strings.Repeat("x", 24<<10) + `"]`

	seedScaledDB := func(t *testing.T, rows int) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), fmt.Sprintf("rollup-scale-%d.db", rows))
		store, err := OpenTestStore(t, path)
		if err != nil {
			t.Fatalf("Open(%d): %v", rows, err)
		}
		store.fts.stopCancel()
		store.fts.wg.Wait()
		if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
			store.Close()
			t.Fatalf("UpsertLibrary: %v", err)
		}
		err = store.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('s-%06d-%s',i,?), 'lib1', printf('cid-%06d',i), printf('Series %06d',i), printf('Series %06d',i),
       1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'scan'
FROM n`, rows, longPad[:64]); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT printf('bk-%06d-%s',i,?), printf('s-%06d-%s',i,?), 'lib1', printf('Series %06d/Vol 01.cbz',i), printf('cid-%06d',i),
       'Vol 01.cbz', 4096, '', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'scan'
FROM n`, rows, longPad, longPad[:64]); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT id, 'v1', 24, ?, 1500000, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
FROM books`, payload); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
SELECT series_id, id, 'v1', printf('thumb-%06d.jpg', rowid), 'image/jpeg', 300, 420, 8192, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
FROM books`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
SELECT id, series_id, 65536, 5000000, 2, '2026-01-01T00:00:00Z'
FROM books`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
SELECT id || ':p1',
       CASE rowid % 3 WHEN 0 THEN 'range' WHEN 1 THEN 'page' ELSE 'pdf-pages' END,
       printf('cache/%06d.bin', rowid),
       16384, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
FROM books`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1 WHERE id=1`)
			return err
		})
		if err != nil {
			store.Close()
			t.Fatalf("seed(%d): %v", rows, err)
		}
		// Verify long book IDs (>= 165 bytes) and overflow pages exist.
		var idLen, overflowPages int
		if err := store.db.QueryRow(`SELECT min(length(id)) FROM books`).Scan(&idLen); err != nil || idLen < 165 {
			store.Close()
			t.Fatalf("min(length(books.id)) = %d (err=%v), want >= 165", idLen, err)
		}
		if err := store.db.QueryRow(`SELECT count(*) FROM dbstat WHERE name='zip_indexes' AND pagetype='overflow'`).Scan(&overflowPages); err != nil || overflowPages < rows*5 {
			store.Close()
			t.Fatalf("zip_indexes overflow pages = %d (err=%v), want >= %d", overflowPages, err, rows*5)
		}
		var busy, logFrames, checkpointed int
		if err := store.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil || busy != 0 {
			store.Close()
			t.Fatalf("wal_checkpoint(TRUNCATE): busy=%d err=%v", busy, err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close(%d): %v", rows, err)
		}
		return path
	}

	measureCold := func(t *testing.T, path string, run func(context.Context, *Store) error) int32 {
		t.Helper()
		db, err := sql.Open("sqlite", SQLiteFileURI(path, "mode=ro&cache=private"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		var schemaCount int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&schemaCount); err != nil {
			t.Fatal(err)
		}
		before := perfSQLiteCacheMisses(t, db)
		if err := run(ctx, &Store{db: db}); err != nil {
			t.Fatal(err)
		}
		return perfSQLiteCacheMisses(t, db) - before
	}

	pathS1 := seedScaledDB(t, 200)
	pathS2 := seedScaledDB(t, 2000)

	cases := []struct {
		name string
		run  func(int) func(context.Context, *Store) error
	}{
		{
			name: "GlobalPerformance",
			run: func(want int) func(context.Context, *Store) error {
				return func(ctx context.Context, s *Store) error {
					st, err := s.GlobalPerformance(ctx)
					if err != nil {
						return err
					}
					if st.IndexCount != int64(want) || st.CoverCount != int64(want) ||
						st.DownloadSamples != int64(want*2) || st.DownloadBytes != int64(want)*65536 {
						return fmt.Errorf("unexpected GlobalPerformance(%d): %+v", want, st)
					}
					return nil
				}
			},
		},
		{
			name: "AdminCacheDBRollup",
			run: func(want int) func(context.Context, *Store) error {
				return func(ctx context.Context, s *Store) error {
					r, err := s.AdminCacheDBRollup(ctx)
					if err != nil {
						return err
					}
					if r.ArchiveIndexes != int64(want) || r.ThumbFiles != int64(want) ||
						r.ThumbBytes != int64(want)*8192 || r.RangeFiles+r.PageFiles != int64(want) ||
						r.RangeBytes+r.PageBytes != int64(want)*16384 {
						return fmt.Errorf("unexpected AdminCacheDBRollup(%d): %+v", want, r)
					}
					return nil
				}
			},
		},
		{
			name: "CacheEnforceLimitRollup",
			run: func(want int) func(context.Context, *Store) error {
				return func(ctx context.Context, s *Store) error {
					var total int64
					if err := s.db.QueryRowContext(ctx,
						`SELECT coalesce(sum(total_bytes),0) FROM cache_stats_rollup WHERE cache_type IN ('page','pdf-pages')`).Scan(&total); err != nil {
						return err
					}
					if total <= 0 {
						return fmt.Errorf("unexpected page cache rollup bytes=%d", total)
					}
					return nil
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			missesS1 := measureCold(t, pathS1, tc.run(200))
			missesS2 := measureCold(t, pathS2, tc.run(2000))
			t.Logf("%s cold SQLITE_DBSTATUS_CACHE_MISS: S1(200)=%d S2(2000)=%d delta=%d", tc.name, missesS1, missesS2, missesS2-missesS1)
			if missesS2 > 8 {
				t.Fatalf("%s S2(2000) cold misses = %d, want <= 8", tc.name, missesS2)
			}
			if missesS2-missesS1 > 1 {
				t.Fatalf("%s cold misses grew with scale: S1(200)=%d -> S2(2000)=%d (delta %d > 1)", tc.name, missesS1, missesS2, missesS2-missesS1)
			}
		})
	}
}

var (
	zipIndexesRefRe     = regexp.MustCompile(`(?i)\b(DELETE\s+FROM|FROM|JOIN)\s+zip_indexes(?:\s+(?:AS\s+)?([a-zA-Z_][a-zA-Z0-9_]*))?`)
	zipIndexesIndexedRe = regexp.MustCompile(`(?i)^\s+INDEXED\s+BY\s+idx_zip_indexes_summary\b`)
)

// foldConstStringExpr recursively folds constant string literal expressions
// including parenthesized expressions and token.ADD concatenations.
func foldConstStringExpr(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return v, true
	case *ast.ParenExpr:
		return foldConstStringExpr(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, okL := foldConstStringExpr(e.X)
		if !okL {
			return "", false
		}
		right, okR := foldConstStringExpr(e.Y)
		if !okR {
			return "", false
		}
		return left + right, true
	default:
		return "", false
	}
}

func flattenAddOperands(expr ast.Expr, out *[]ast.Expr) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		flattenAddOperands(e.X, out)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			flattenAddOperands(e.X, out)
			flattenAddOperands(e.Y, out)
			return
		}
		*out = append(*out, e)
	default:
		*out = append(*out, expr)
	}
}

func scanZipIndexesCoveringViolations(
	fset *token.FileSet,
	rel string,
	file *ast.File,
	allowedFuncQuota map[string]int,
	usedQuota map[string]int,
) []string {
	var violations []string
	checkString := func(funcName string, pos token.Pos, val string) {
		if !strings.Contains(strings.ToLower(val), "zip_indexes") {
			return
		}
		normalized := strings.Join(strings.Fields(val), " ")
		matches := zipIndexesRefRe.FindAllStringSubmatchIndex(normalized, -1)
		if len(matches) == 0 {
			return
		}
		p := fset.Position(pos)
		for _, m := range matches {
			kw := strings.ToUpper(strings.Join(strings.Fields(normalized[m[2]:m[3]]), " "))
			if kw == "DELETE FROM" {
				continue
			}
			tailStart := m[1]
			if m[4] >= 0 && strings.EqualFold(normalized[m[4]:m[5]], "INDEXED") {
				tailStart = m[4] - 1
			}
			tail := normalized[tailStart:]
			if zipIndexesIndexedRe.MatchString(tail) {
				continue
			}
			usedQuota[funcName]++
			quota := allowedFuncQuota[funcName]
			if usedQuota[funcName] <= quota {
				continue
			}
			violations = append(violations, fmt.Sprintf(
				"%s:%d (%s): missing INDEXED BY idx_zip_indexes_summary (count %d > quota %d) in %q",
				rel, p.Line, funcName, usedQuota[funcName], quota, normalized,
			))
		}
	}

	var inspectNode func(funcName string, node ast.Node)
	inspectNode = func(funcName string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.BinaryExpr:
				if e.Op != token.ADD {
					return true
				}
				if folded, ok := foldConstStringExpr(e); ok {
					checkString(funcName, e.Pos(), folded)
					return false
				}
				var operands []ast.Expr
				flattenAddOperands(e, &operands)
				var runBuf strings.Builder
				var runPos token.Pos
				flushRun := func() {
					if runBuf.Len() > 0 {
						checkString(funcName, runPos, runBuf.String())
						runBuf.Reset()
						runPos = token.NoPos
					}
				}
				for _, op := range operands {
					if folded, ok := foldConstStringExpr(op); ok {
						if runPos == token.NoPos {
							runPos = op.Pos()
						}
						runBuf.WriteString(folded)
					} else {
						flushRun()
						inspectNode(funcName, op)
					}
				}
				flushRun()
				return false
			case *ast.BasicLit:
				if folded, ok := foldConstStringExpr(e); ok {
					checkString(funcName, e.Pos(), folded)
				}
				return false
			}
			return true
		})
	}

	for _, decl := range file.Decls {
		funcName := "<package>"
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil {
			funcName = fn.Name.Name
		}
		inspectNode(funcName, decl)
	}
	return violations
}

func TestInvariantZipIndexesCoveringIndexStaticGate(t *testing.T) {
	t.Parallel()
	internalRoot := filepath.Clean(filepath.Join("..", "..", "internal"))

	// Exact per-function allowlist quotas: ONLY queries that read index_json
	// (not in covering index) or the one-time startup migration COUNT(*) backfill.
	allowedFuncQuota := map[string]int{
		"ArchiveIndexRaw":           1,
		"ArchiveIndexRawForVersion": 1,
		"insertUnionZipIndexesTx":   1,
		"ensureStatsRollupTables":   1,
	}
	allowedRelPath := map[string]bool{
		"perfbench/catalog_sql.go": true,
	}

	usedQuota := make(map[string]int)
	var violations []string
	var scanned int
	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(internalRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if allowedRelPath[rel] {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		scanned++
		violations = append(violations, scanZipIndexesCoveringViolations(fset, rel, file, allowedFuncQuota, usedQuota)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	if scanned == 0 {
		t.Fatal("static gate scanned 0 Go files under internal/")
	}
	if len(violations) > 0 {
		t.Fatalf("zip_indexes queries missing INDEXED BY idx_zip_indexes_summary:\n%s", strings.Join(violations, "\n"))
	}
	var quotaMismatches []string
	for fn, quota := range allowedFuncQuota {
		if got := usedQuota[fn]; got != quota {
			quotaMismatches = append(quotaMismatches, fmt.Sprintf("%s: observed %d unindexed zip_indexes queries, expected exact quota %d", fn, got, quota))
		}
	}
	slices.Sort(quotaMismatches)
	if len(quotaMismatches) > 0 {
		t.Fatalf("zip_indexes allowlist quota mismatch:\n%s", strings.Join(quotaMismatches, "\n"))
	}

	t.Run("synthetic_concat_and_quota_enforcement", func(t *testing.T) {
		const syntheticSrc = `package synthetic

func concatBypass(cols string) (string, string, string, string) {
	q1 := "SELECT book_id FROM " + "zip_indexes WHERE book_id=?"
	q2 := "SELECT " + cols + (" FROM " + "zip_indexes WHERE book_id=?")
	q3 := "SELECT book_id FROM " + "zip_indexes" + " INDEXED BY idx_zip_indexes_summary WHERE book_id=?"
	q4 := "DELETE FROM " + "zip_indexes WHERE book_id=?"
	return q1, q2, q3, q4
}

func ArchiveIndexRaw() (string, string) {
	okFirst := "SELECT index_json FROM zip_indexes WHERE book_id=?"
	extraBypass := "SELECT page_count " + "FROM " + "zip_indexes WHERE book_id=?"
	return okFirst, extraBypass
}
`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "synthetic.go", syntheticSrc, 0)
		if err != nil {
			t.Fatalf("parse synthetic source: %v", err)
		}
		synQuota := map[string]int{"ArchiveIndexRaw": 1}
		synUsed := make(map[string]int)
		synViolations := scanZipIndexesCoveringViolations(fset, "synthetic.go", file, synQuota, synUsed)

		if len(synViolations) != 3 {
			t.Fatalf("expected exactly 3 violations (q1, q2, extraBypass), got %d:\n%s", len(synViolations), strings.Join(synViolations, "\n"))
		}
		if synUsed["concatBypass"] != 2 {
			t.Fatalf("concatBypass unindexed count = %d, want 2 (q3 indexed and q4 DELETE must be ignored)", synUsed["concatBypass"])
		}
		if synUsed["ArchiveIndexRaw"] != 2 {
			t.Fatalf("ArchiveIndexRaw unindexed count = %d, want 2 (1 allowed + 1 over-quota)", synUsed["ArchiveIndexRaw"])
		}
		joined := strings.Join(synViolations, "\n")
		if !strings.Contains(joined, "(ArchiveIndexRaw): missing INDEXED BY idx_zip_indexes_summary (count 2 > quota 1)") {
			t.Fatalf("expected ArchiveIndexRaw over-quota violation, got:\n%s", joined)
		}
	})
}

func mainDBPlanGateConfig() testsqlplan.Config {
	return testsqlplan.Config{
		LargeTables: []string{
			"series",
			"books",
			"series_metadata",
			"book_metadata",
			"zip_indexes",
			"book_read_progress",
			"book_page_progress",
			"book_read_progress_tombstones",
			"book_download_stats",
			"series_thumbnails",
			"series_tags",
			"series_book_tags",
			"series_genres",
			"series_authors",
			"union_series_sources",
			"union_book_sources",
			"search_fts_dirty",
		},
		FTSTables: []string{
			"series_search_fts",
			"books_search_fts",
		},
	}
}

func explainRowsR1A(t *testing.T, store *Store, query string, args ...any) (string, []testsqlplan.PlanRow) {
	t.Helper()
	rows, err := store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v\nSQL: %s", err, query)
	}
	defer rows.Close()
	var (
		lines    []string
		planRows []testsqlplan.PlanRow
	)
	for rows.Next() {
		var r testsqlplan.PlanRow
		if err := rows.Scan(&r.ID, &r.Parent, &r.NotUsed, &r.Detail); err != nil {
			t.Fatalf("scan EXPLAIN QUERY PLAN: %v", err)
		}
		lines = append(lines, r.Detail)
		planRows = append(planRows, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate EXPLAIN QUERY PLAN: %v", err)
	}
	return strings.Join(lines, "\n"), planRows
}

func TestMigrationAndSearchFTSUpgradeQueryPlans(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fts-upgrade-plan.db")

	seed, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour, DeferFTSStart: true})
	if err != nil {
		t.Fatalf("Open seed store: %v", err)
	}

	// Seed a realistic catalog with series, books, metadata, taxonomies, and
	// Unicode repair edge cases (Kangxi radical, halfwidth katakana, NFD kana)
	// strictly WITHOUT running ANALYZE (zero sqlite_stat1).
	for _, lib := range []string{"lib-a", "lib-b"} {
		r1aLibrary(t, seed, lib, true)
	}
	for i := 1; i <= 24; i++ {
		lib := "lib-a"
		if i%4 == 0 {
			lib = "lib-b"
		}
		sid := fmt.Sprintf("fts-series-%03d", i)
		name := fmt.Sprintf("星海物语 %03d", i)
		switch i {
		case 1:
			name = "⼀番星物语" // Kangxi radical U+2F00
		case 2:
			name = "ｱｵｿﾞﾗ学園" // halfwidth katakana
		case 3:
			name = "ホ\u3099シノカ\u3099クエン" // NFD voiced kana
		}
		insertCatalogSeries(t, seed, lib, sid, name, make([]catalogBookTime, 3))
		r1aExec(t, seed, `
INSERT INTO series_metadata(series_id, title, publisher, alternate_titles_json, tags_json, genres_json, updated_at)
VALUES(?, ?, '角川', '[{"label":"别名","title":"星际旅记"}]', '["科幻","冒险"]', '["奇幻"]', '2026-01-01T00:00:00Z')
ON CONFLICT(series_id) DO UPDATE SET title=excluded.title, publisher=excluded.publisher`,
			sid, name)
		r1aExec(t, seed, `INSERT OR IGNORE INTO series_tags(series_id, tag) VALUES(?, '科幻'), (?, '冒险')`, sid, sid)
		r1aExec(t, seed, `INSERT OR IGNORE INTO series_genres(series_id, genre) VALUES(?, '奇幻')`, sid)
		r1aExec(t, seed, `INSERT OR IGNORE INTO series_authors(series_id, name, role) VALUES(?, '白羽千秋', 'writer')`, sid)
		r1aExec(t, seed, `
INSERT INTO book_metadata(book_id, title, summary, tags_json, authors_json)
SELECT id, name || ' 特装版', '合成卷目简介', '["单行本"]', '[{"name":"白羽千秋","role":"writer"}]'
FROM books WHERE series_id=?`, sid)
	}
	requireNoPlannerStats(t, seed)

	// Roll back FTS version markers in settings to "v3" so both full rebuild paths execute.
	if err := seed.SetSetting(ctx, searchFTSSeriesVersionKey, "v3"); err != nil {
		_ = seed.Close()
		t.Fatalf("set search_fts_series_version=v3: %v", err)
	}
	if err := seed.SetSetting(ctx, searchFTSBooksVersionKey, "v3"); err != nil {
		_ = seed.Close()
		t.Fatalf("set search_fts_books_version=v3: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	// Instrument both resident Store.db connections AND ephemeral withHeavyTaskConn
	// handles via SetTestSQLiteDriver(testsqlplan.Register()).
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)
	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	tracker := testsqlplan.NewSession(t, cfg)

	store, err := OpenWithOptions(dbPath, OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
		DeferFTSStart:      true,
	})
	if err != nil {
		t.Fatalf("reopen traced store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 1. Trace rebuildSeriesFTS ("v3" -> currentSearchFTSVersion) via withHeavyTaskConn.
	if err := store.rebuildSeriesFTS(ctx); err != nil {
		t.Fatalf("rebuildSeriesFTS: %v", err)
	}
	store.fts.seriesReady.Store(true)
	gotSeriesVer, err := store.GetSetting(ctx, searchFTSSeriesVersionKey)
	if err != nil || gotSeriesVer != currentSearchFTSVersion {
		t.Fatalf("search_fts_series_version = %q (err=%v), want %q", gotSeriesVer, err, currentSearchFTSVersion)
	}

	// 2. Trace rebuildBooksFTS ("v3" -> currentSearchFTSVersion) via withHeavyTaskConn.
	if err := store.rebuildBooksFTS(ctx); err != nil {
		t.Fatalf("rebuildBooksFTS: %v", err)
	}
	store.fts.booksReady.Store(true)
	gotBooksVer, err := store.GetSetting(ctx, searchFTSBooksVersionKey)
	if err != nil || gotBooksVer != currentSearchFTSVersion {
		t.Fatalf("search_fts_books_version = %q (err=%v), want %q", gotBooksVer, err, currentSearchFTSVersion)
	}

	// 3. Generate dirty updates and deletions via triggers on an untraced raw handle,
	//    then trace syncDirtySearchFTSKind for both "s" (series) and "b" (books) including
	//    prepared DELETE FROM *_search_fts / search_fts_dirty statements.
	rawDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(30000)&_pragma=foreign_keys(1)"))
	if err != nil {
		t.Fatalf("open untraced raw sqlite: %v", err)
	}
	for _, stmt := range []string{
		`UPDATE series SET name = '一番星物语 修订版' WHERE id = 'fts-series-001'`,
		`DELETE FROM series WHERE id = 'fts-series-024'`,
		`UPDATE books SET name = 'Vol 01 修订版.cbz' WHERE id = 'fts-series-002-book-a'`,
		`DELETE FROM books WHERE id = 'fts-series-023-book-c'`,
	} {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("dirty FTS setup %q: %v", stmt, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close untraced raw sqlite: %v", err)
	}

	ns, err := store.syncDirtySearchFTSKind(ctx, "s", searchFTSSeriesBatchSize)
	if err != nil || ns == 0 {
		t.Fatalf("syncDirtySearchFTSKind(s) = (%d, %v), want > 0", ns, err)
	}
	nb, err := store.syncDirtySearchFTSKind(ctx, "b", searchFTSBooksBatchSize)
	if err != nil || nb == 0 {
		t.Fatalf("syncDirtySearchFTSKind(b) = (%d, %v), want > 0", nb, err)
	}

	// 4. Verify upgraded FTS5 search hits canonicalized titles with clean query plans.
	scopeCtx := WithUserScope(ctx, UserScope{UserID: "reader", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	foundSeries, totalSeries, err := store.SeriesPage(scopeCtx, SeriesQuery{Search: "一番星物语", Size: 10})
	if err != nil || totalSeries == 0 || len(foundSeries) == 0 {
		t.Fatalf("SeriesPage FTS after v3->v4 upgrade = (%d/%d, %v), want >= 1", len(foundSeries), totalSeries, err)
	}
	foundBooks, totalBooks, err := store.BooksPage(scopeCtx, BookQuery{Search: "修订版", Size: 10})
	if err != nil || totalBooks == 0 || len(foundBooks) == 0 {
		t.Fatalf("BooksPage FTS after v3->v4 upgrade = (%d/%d, %v), want >= 1", len(foundBooks), totalBooks, err)
	}

	tracker.AssertNoViolations(t)

	opCounts := make(map[string]int)
	for _, rec := range tracker.Records() {
		opCounts[rec.Op]++
	}
	captured := tracker.Count()
	t.Logf("main DB FTS v3->%s upgrade + dirty sync captured %d explainable SQL statements (ops=%v), violations=0",
		currentSearchFTSVersion, captured, opCounts)
	if captured == 0 {
		t.Fatal("expected > 0 captured SQL statements during FTS upgrade and dirty sync")
	}
	if opCounts["QueryContext"] == 0 || opCounts["ExecContext"] == 0 || opCounts["StmtExecContext"] == 0 {
		t.Fatalf("expected QueryContext, ExecContext, and StmtExecContext to all be captured, got ops=%v", opCounts)
	}
}

func TestMigrationApplyMigrationsQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy-apply-migrations.db")

	// Seed a non-empty legacy main database strictly WITHOUT sqlite_stat1 and
	// WITHOUT migration-done markers so applyMigrations runs all historical
	// backfill/rollup/trigger/index upgrade branches via openDatabaseSQLite.
	seedDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rwc"))
	if err != nil {
		t.Fatalf("open legacy seed DB: %v", err)
	}
	legacySchema := strings.Replace(schema, "reading_direction TEXT NOT NULL DEFAULT '',", "reading_direction TEXT NOT NULL DEFAULT 'LEFT_TO_RIGHT',", 1)
	legacySchema = strings.Replace(legacySchema, "  reading_direction_inferred INTEGER NOT NULL DEFAULT 0,\n", "", 1)
	legacySchema = strings.Replace(legacySchema, "  number_sort_override REAL,\n", "", 1)
	legacySchema = strings.Replace(legacySchema, "  effective_number_sort REAL GENERATED ALWAYS AS (COALESCE(number_sort_override, number_sort)) VIRTUAL,\n", "", 1)
	if _, err := seedDB.ExecContext(ctx, legacySchema); err != nil {
		_ = seedDB.Close()
		t.Fatalf("apply legacy schema: %v", err)
	}
	if _, err := seedDB.ExecContext(ctx, bookMetadataSchema); err != nil {
		_ = seedDB.Close()
		t.Fatalf("apply legacy book_metadata schema: %v", err)
	}
	if _, err := seedDB.ExecContext(ctx, `
INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
VALUES ('lib-main', 'Main Shelf', 'local', 'local:lib-main', '/tmp/legacy-main', 1, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<20)
INSERT INTO series(id, library_id, cid, name, relative_path, created_at, updated_at, seen_scan_id)
SELECT printf('leg-ser-%02d', i), 'lib-main', printf('cid-%02d', i), printf('Legacy Work %02d', i),
       printf('leg-ser-%02d', i), '2025-01-01T00:00:00Z', '2025-01-02T00:00:00Z', 'scan-0'
FROM n;
WITH RECURSIVE v(k) AS (VALUES(1) UNION ALL SELECT k+1 FROM v WHERE k<4)
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id)
SELECT s.id || '-b' || v.k, s.id, s.library_id, s.id || '/' || v.k, s.cid,
       printf('Vol %02d.cbz', v.k), 4096, '', v.k, '2025-01-01T00:00:00Z', '2025-01-02T00:00:00Z', 'scan-0'
FROM series s CROSS JOIN v;
INSERT INTO series_metadata(series_id, bgm_subject_id, scrape_confidence, reading_direction, title, tags_json, genres_json, alternate_titles_json, updated_at)
SELECT id, 1000 + rowid, CASE WHEN rowid % 2 = 0 THEN 1.0 ELSE 0.85 END,
       'LEFT_TO_RIGHT', name, '["日漫"]', '["奇幻"]', '[{"label":"原名","title":"テスト"}]', '2025-01-02T00:00:00Z'
FROM series;
INSERT INTO book_metadata(book_id, bgm_subject_id, title, number, number_sort, tags_json, authors_json, updated_at)
SELECT id, 2000 + rowid, 'Legacy Book Title', CAST(number_sort AS TEXT), number_sort, '["voltag"]', '[{"name":"Author","role":"writer"}]', '2025-01-02T00:00:00Z'
FROM books;
INSERT INTO zip_indexes(book_id, version, page_count, index_json, created_at, updated_at)
SELECT id, 'v1', 12, '[]', '2025-01-02T00:00:00Z', '2025-01-02T00:00:00Z'
FROM books WHERE number_sort = 1;
INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, created_at, updated_at)
SELECT series_id, id, 'v1', 'thumb.jpg', 'image/jpeg', 120, 180, 2048, '2025-01-02T00:00:00Z', '2025-01-02T00:00:00Z'
FROM books WHERE number_sort = 1;
INSERT INTO book_download_stats(book_id, series_id, bytes, duration_ns, samples, updated_at)
SELECT id, series_id, 4096, 1000, 1, '2025-01-02T00:00:00Z'
FROM books WHERE number_sort = 1;
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at)
SELECT 'admin', id, series_id, 1, 12, '2025-01-02T00:00:00Z'
FROM books WHERE number_sort = 1;
INSERT INTO cache_entries(cache_key, cache_type, path, size, last_access_at, created_at)
VALUES ('k-legacy', 'page', 'legacy.webp', 1024, '2025-01-02T00:00:00Z', '2025-01-02T00:00:00Z');
`); err != nil {
		_ = seedDB.Close()
		t.Fatalf("seed legacy main DB rows: %v", err)
	}
	var statCnt int
	if err := seedDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='sqlite_stat1'`).Scan(&statCnt); err != nil || statCnt != 0 {
		_ = seedDB.Close()
		t.Fatalf("expected zero sqlite_stat1 before migration, got %d (err=%v)", statCnt, err)
	}
	if err := seedDB.Close(); err != nil {
		t.Fatalf("close legacy seed DB: %v", err)
	}

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	// Strictly scoped R3 allowlist for the two verified one-time O(N) linear-pass
	// historical upgrade UPDATEs inside applyMigrations (never exempts R1/R2):
	//  1. ensureMetadataUnionSchema: single linear pass over book_metadata driving
	//     indexed PK lookups on books(id) when adding books.number_sort_override.
	//  2. migrateReadingDirectionDefaults: single linear pass over series_metadata
	//     under bulk_mode=1, guarded once by settings['migration_v362_reading_direction_default_done'].
	cfg.AllowFullScanPredicates = []testsqlplan.AllowFullScanPredicate{
		{
			Table:       "book_metadata",
			SQLContains: "UPDATE books SET number_sort_override=bm.number_sort FROM book_metadata bm WHERE books.id=bm.book_id",
			Reason:      "one-time column-add backfill: linear scan of book_metadata with PK seek into books",
		},
		{
			Table:       "series_metadata",
			SQLContains: "UPDATE series_metadata SET reading_direction='',reading_direction_inferred=0 WHERE reading_direction='LEFT_TO_RIGHT' AND reading_direction_lock=0",
			Reason:      "one-time settings-guarded linear reset of legacy LEFT_TO_RIGHT default under bulk_mode=1",
		},
	}
	tr := testsqlplan.NewSession(t, cfg)

	store, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("OpenWithOptions(legacy DB) failed: %v", err)
	}

	tr.AssertNoViolations(t)

	captured := tr.Count()
	t.Logf("applyMigrations on non-empty legacy DB captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		_ = store.Close()
		t.Fatal("expected > 0 captured SQL statements during applyMigrations")
	}

	// Verify historical migrations actually mutated the non-empty legacy fixture.
	var booksCount int
	var numOverride float64
	var rd string
	var rollupInit int
	if err := store.DB().QueryRowContext(ctx, `SELECT books_count FROM series WHERE id = 'leg-ser-01'`).Scan(&booksCount); err != nil || booksCount != 4 {
		_ = store.Close()
		t.Fatalf("migrated series.books_count = %d (err=%v), want 4", booksCount, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT number_sort_override FROM books WHERE id = 'leg-ser-01-b1'`).Scan(&numOverride); err != nil || numOverride != 1 {
		_ = store.Close()
		t.Fatalf("migrated books.number_sort_override = %v (err=%v), want 1", numOverride, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT reading_direction FROM series_metadata WHERE series_id = 'leg-ser-01'`).Scan(&rd); err != nil || rd != "RIGHT_TO_LEFT" {
		_ = store.Close()
		t.Fatalf("migrated series_metadata.reading_direction = %q (err=%v), want RIGHT_TO_LEFT", rd, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT initialized FROM global_stats_rollup WHERE id = 1`).Scan(&rollupInit); err != nil || rollupInit != 1 {
		_ = store.Close()
		t.Fatalf("migrated global_stats_rollup.initialized = %d (err=%v), want 1", rollupInit, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}
	tr.Close()

	// Steady-state reopen must pass with ZERO R3 allowlist exemptions.
	strictCfg := mainDBPlanGateConfig()
	strictCfg.DSNContains = dir
	strictTr := testsqlplan.NewSession(t, strictCfg)
	reopened, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("reopen migrated DB failed: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	strictTr.AssertNoViolations(t)
	if strictTr.Count() == 0 {
		t.Fatal("expected > 0 captured SQL statements on steady-state reopen")
	}
	t.Logf("steady-state reopen captured %d explainable SQL statements with 0 allowlist exemptions, violations=0", strictTr.Count())
}
