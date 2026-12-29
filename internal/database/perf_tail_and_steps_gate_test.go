package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

type stmtStepMetrics struct {
	Statements    int
	FullscanSteps int64
	VMSteps       int64
	Sorts         int64
	AutoIndexRows int64
	PageHits      int64
	PageMisses    int64
	MaxStmtSteps  int64
	WorstSQL      string
}

func (m stmtStepMetrics) PageAccesses() int64 {
	return m.PageHits + m.PageMisses
}

type stepProbeContextKey struct{}

type stepProbeCollector struct {
	mu      sync.Mutex
	metrics stmtStepMetrics
}

func (c *stepProbeCollector) add(sqlText string, fullscan, vmSteps, sorts, autoIdx int64) {
	c.mu.Lock()
	c.metrics.Statements++
	c.metrics.FullscanSteps += fullscan
	c.metrics.VMSteps += vmSteps
	c.metrics.Sorts += sorts
	c.metrics.AutoIndexRows += autoIdx
	if vmSteps > c.metrics.MaxStmtSteps {
		c.metrics.MaxStmtSteps = vmSteps
		c.metrics.WorstSQL = strings.Join(strings.Fields(sqlText), " ")
	}
	c.mu.Unlock()
}

func (c *stepProbeCollector) snapshot() stmtStepMetrics {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.metrics
}

type stepProbeConnector struct {
	driver driver.Driver
	dsn    string
}

func (c stepProbeConnector) Driver() driver.Driver { return c.driver }

func (c stepProbeConnector) Connect(context.Context) (driver.Conn, error) {
	raw, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &stepProbeConn{
		Conn:    raw,
		query:   raw.(driver.QueryerContext),
		exec:    raw.(driver.ExecerContext),
		beginTx: raw.(driver.ConnBeginTx),
	}, nil
}

type stepProbeConn struct {
	driver.Conn
	query   driver.QueryerContext
	exec    driver.ExecerContext
	beginTx driver.ConnBeginTx
}

func (c *stepProbeConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.beginTx.BeginTx(ctx, opts)
}

func (c *stepProbeConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.exec.ExecContext(ctx, query, args)
}

func (c *stepProbeConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.query.QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	collector, ok := ctx.Value(stepProbeContextKey{}).(*stepProbeCollector)
	if !ok || collector == nil {
		return rows, nil
	}
	return &stepProbeRows{Rows: rows, sql: query, collector: collector}, nil
}

func (c *stepProbeConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &stepProbeStmt{Stmt: st, sql: query}, nil
}

func (c *stepProbeConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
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
	return &stepProbeStmt{Stmt: st, sql: query}, nil
}

type stepProbeStmt struct {
	driver.Stmt
	sql string
}

func (s *stepProbeStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	var (
		rows driver.Rows
		err  error
	)
	if sq, ok := s.Stmt.(driver.StmtQueryContext); ok {
		rows, err = sq.QueryContext(ctx, args)
	} else {
		vals := make([]driver.Value, len(args))
		for i, a := range args {
			vals[i] = a.Value
		}
		rows, err = s.Stmt.Query(vals) //nolint:staticcheck // SA1019: fallback for drivers implementing legacy driver.Stmt
	}
	if err != nil {
		return nil, err
	}
	collector, ok := ctx.Value(stepProbeContextKey{}).(*stepProbeCollector)
	if !ok || collector == nil {
		return rows, nil
	}
	return &stepProbeRows{Rows: rows, sql: s.sql, collector: collector}, nil
}

func (s *stepProbeStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if se, ok := s.Stmt.(driver.StmtExecContext); ok {
		return se.ExecContext(ctx, args)
	}
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return s.Stmt.Exec(vals) //nolint:staticcheck // SA1019: fallback for drivers implementing legacy driver.Stmt
}

type stepProbeRows struct {
	driver.Rows
	sql       string
	collector *stepProbeCollector
	recorded  bool
}

func (r *stepProbeRows) Close() error {
	if !r.recorded {
		r.recorded = true
		if fullscan, vmSteps, sorts, autoIdx, err := inspectModerncRowsStmtStatus(r.Rows); err == nil {
			r.collector.add(r.sql, fullscan, vmSteps, sorts, autoIdx)
		}
	}
	return r.Rows.Close()
}

// inspectModerncRowsStmtStatus reads SQLite per-statement VM/B-Tree counters from a
// live modernc.org/sqlite *rows handle right before Close() resets/finalizes pstmt.
func inspectModerncRowsStmtStatus(rawRows driver.Rows) (fullscan, vmSteps, sorts, autoIdx int64, err error) {
	rv := reflect.ValueOf(rawRows)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return 0, 0, 0, 0, fmt.Errorf("unexpected modernc rows type %T", rawRows)
	}
	elem := rv.Elem()
	pstmtField := elem.FieldByName("pstmt")
	connField := elem.FieldByName("c")
	if !pstmtField.IsValid() || pstmtField.Kind() != reflect.Uintptr ||
		!connField.IsValid() || connField.Kind() != reflect.Pointer || connField.IsNil() {
		return 0, 0, 0, 0, fmt.Errorf("modernc rows layout changed on %T", rawRows)
	}
	pstmt := uintptr(pstmtField.Uint())
	if pstmt == 0 {
		return 0, 0, 0, 0, nil
	}
	tlsField := connField.Elem().FieldByName("tls")
	if !tlsField.IsValid() || tlsField.Type() != reflect.TypeFor[*libc.TLS]() {
		return 0, 0, 0, 0, fmt.Errorf("modernc conn tls layout changed")
	}
	tls := (*libc.TLS)(tlsField.UnsafePointer())
	fullscan = int64(sqlite.Xsqlite3_stmt_status(tls, pstmt, sqlite.SQLITE_STMTSTATUS_FULLSCAN_STEP, 1))
	vmSteps = int64(sqlite.Xsqlite3_stmt_status(tls, pstmt, sqlite.SQLITE_STMTSTATUS_VM_STEP, 1))
	sorts = int64(sqlite.Xsqlite3_stmt_status(tls, pstmt, sqlite.SQLITE_STMTSTATUS_SORT, 1))
	autoIdx = int64(sqlite.Xsqlite3_stmt_status(tls, pstmt, sqlite.SQLITE_STMTSTATUS_AUTOINDEX, 1))
	return fullscan, vmSteps, sorts, autoIdx, nil
}

func readSQLiteDBCacheStats(t *testing.T, db *sql.DB) (hits, misses int64) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	err = conn.Raw(func(raw any) error {
		if wrapped, ok := raw.(*stepProbeConn); ok {
			raw = wrapped.Conn
		}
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
		counters := tls.Alloc(8)
		defer tls.Free(8)
		readOp := func(op int32) (int64, error) {
			if rc := sqlite.Xsqlite3_db_status(tls, uintptr(handle.Uint()), op, counters, counters+4, 0); rc != sqlite.SQLITE_OK {
				return 0, fmt.Errorf("sqlite3_db_status(%d) returned %d", op, rc)
			}
			return int64(int32(binary.NativeEndian.Uint32(libc.GoBytes(counters, 4)))), nil
		}
		var rErr error
		hits, rErr = readOp(sqlite.SQLITE_DBSTATUS_CACHE_HIT)
		if rErr != nil {
			return rErr
		}
		misses, rErr = readOp(sqlite.SQLITE_DBSTATUS_CACHE_MISS)
		return rErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits, misses
}

func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func percentileDurationMs(samples []time.Duration, fraction float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	idx := float64(len(ordered)-1) * fraction
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	loMs := float64(ordered[lo]) / float64(time.Millisecond)
	hiMs := float64(ordered[hi]) / float64(time.Millisecond)
	return loMs + (hiMs-loMs)*(idx-float64(lo))
}

// TestPerfTailAndSteps_BTreeStepCeiling20k verifies on a 20,000+ book multi-library &
// union WAL fixture (with zero sqlite_stat1) that core bookshelf/detail queries stay
// strictly bounded in SQLite VM steps, full-scan steps, auto-index rows, and page accesses.
// This catches "false-hit index" regressions where EXPLAIN QUERY PLAN reports SEARCH
// on a low-selectivity leading column while secretly scanning tens of thousands of rows.
func TestPerfTailAndSteps_BTreeStepCeiling20k(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "steps-20k.db")

	store, err := OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	store.fts.stopCancel()
	store.fts.wg.Wait()
	defer func() { _ = store.Close() }()

	for _, lib := range []Library{
		{ID: "lib-a", Name: "Primary Shelf", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib-b", Name: "Secondary Shelf", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
		{ID: "layer-1", Name: "Union Top", ProviderType: ProviderLocal, RootCID: "local:/u1", RootPath: "/u1", Enabled: true},
		{ID: "layer-2", Name: "Union Base", ProviderType: ProviderLocal, RootCID: "local:/u2", RootPath: "/u2", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	// Seed 20,000+ physical books in a single bulk transaction:
	// - lib-a: 1,400 series x 10 books = 14,000 books + 1 large series ("big-series") x 120 books
	// - lib-b: 400 series x 10 books = 4,000 books
	// - layer-1: 100 series x 10 books = 1,000 books
	// - layer-2: 100 series x 10 books = 1,000 books (50 overlapping with layer-1)
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1800)
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('ser-%04d', i),
       printf('01SERA%07d', i),
       CASE WHEN i<=1400 THEN 'lib-a' ELSE 'lib-b' END,
       printf('cid-%04d', i),
       printf('Synthetic Series %04d', i),
       CASE WHEN i<=1400 THEN printf('a/Series-%04d', i) ELSE printf('b/Series-%04d', i) END,
       10,
       printf('2026-01-%02dT%02d:%02d:00.000Z', (i%28)+1, (i/28)%24, i%60),
       printf('2026-02-%02dT%02d:%02d:00.000Z', (i%28)+1, (i/28)%24, i%60),
       printf('2026-01-%02dT%02d:%02d:00.000Z|2026-01-%02dT%02d:%02d:00.000Z', (i%28)+1, (i/28)%24, i%60, (i%28)+1, (i/28)%24, i%60),
       printf('2026-02-%02dT%02d:%02d:00.000Z|2026-02-%02dT%02d:%02d:00.000Z', (i%28)+1, (i/28)%24, i%60, (i%28)+1, (i/28)%24, i%60),
       '2026-01-01T00:00:00.000Z', '2026-02-01T00:00:00.000Z', 'seed'
FROM n`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
VALUES('big-series','01BIGSER00001','lib-a','cid-big','Big Omnibus Series','a/BigOmnibus',120,
       '2026-03-01T00:00:00.000Z','2026-03-10T00:00:00.000Z',
       '2026-03-01T00:00:00.000Z|2026-03-01T00:00:00.000Z',
       '2026-03-10T00:00:00.000Z|2026-03-10T00:00:00.000Z',
       '2026-03-01T00:00:00.000Z','2026-03-10T00:00:00.000Z','seed')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100)
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('u1-ser-%03d', i), printf('01SERU1%06d', i), 'layer-1', printf('u1-%03d', i),
       printf('Shared Work %03d', i), printf('u1/Shared-%03d', i), 10,
       '2026-02-15T00:00:00.000Z','2026-02-20T00:00:00.000Z',
       '2026-02-15T00:00:00.000Z|2026-02-15T00:00:00.000Z',
       '2026-02-20T00:00:00.000Z|2026-02-20T00:00:00.000Z',
       '2026-02-15T00:00:00.000Z','2026-02-20T00:00:00.000Z','seed'
FROM n`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100)
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('u2-ser-%03d', i), printf('01SERU2%06d', i), 'layer-2', printf('u2-%03d', i),
       CASE WHEN i<=50 THEN printf('Shared Work %03d', i) ELSE printf('Base Only %03d', i) END,
       CASE WHEN i<=50 THEN printf('u2/Shared-%03d', i) ELSE printf('u2/BaseOnly-%03d', i) END,
       10,
       '2026-02-10T00:00:00.000Z','2026-02-18T00:00:00.000Z',
       '2026-02-10T00:00:00.000Z|2026-02-10T00:00:00.000Z',
       '2026-02-18T00:00:00.000Z|2026-02-18T00:00:00.000Z',
       '2026-02-10T00:00:00.000Z','2026-02-18T00:00:00.000Z','seed'
FROM n`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE v(k) AS (VALUES(1) UNION ALL SELECT k+1 FROM v WHERE k<10)
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT s.id || '-v' || printf('%02d', v.k),
       '',
       s.id, s.library_id,
       s.relative_path || '/Vol_' || printf('%02d', v.k) || '.cbz',
       s.cid,
       'Vol_' || printf('%02d', v.k) || '.cbz',
       4096 * v.k, '', '', v.k,
       s.latest_book_content_updated_at, s.sort_created_at, s.sort_modified_at,
       s.created_at, s.updated_at, 'seed'
FROM series s CROSS JOIN v
WHERE s.id <> 'big-series'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE v(k) AS (VALUES(1) UNION ALL SELECT k+1 FROM v WHERE k<120)
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('big-series-v%03d', v.k),
       '',
       'big-series', 'lib-a',
       printf('a/BigOmnibus/Vol_%03d.cbz', v.k),
       'cid-big',
       printf('Vol_%03d.cbz', v.k),
       8192 * v.k, '', '', v.k,
       '2026-03-10T00:00:00.000Z',
       '2026-03-01T00:00:00.000Z|2026-03-01T00:00:00.000Z',
       '2026-03-10T00:00:00.000Z|2026-03-10T00:00:00.000Z',
       '2026-03-01T00:00:00.000Z', '2026-03-10T00:00:00.000Z', 'seed'
FROM v`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,publisher,tags_json,genres_json,updated_at)
SELECT id,
       CASE WHEN id IN ('big-series','ser-0001','u1-ser-001') THEN 9001 ELSE NULL END,
       CASE WHEN rowid % 25 = 0 THEN 1 ELSE 0 END,
       CASE WHEN library_id='lib-a' THEN 'PubA' ELSE 'PubB' END,
       '["action"]', '["adventure"]', '2026-03-01T00:00:00.000Z'
FROM series`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT id, 'v1', 24, '["01.jpg","02.jpg"]', 1000, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z'
FROM books WHERE series_id IN ('big-series','ser-0001','u1-ser-001')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,summary,tags_json,updated_at)
SELECT id, name || ' Title', 'Synthetic summary', '["tankobon"]', '2026-03-01T00:00:00.000Z'
FROM books WHERE series_id IN ('big-series','ser-0001','u1-ser-001')`); err != nil {
			return err
		}
		// Seed 2,000 unrelated progress rows for other users + 12 in-progress rows for "reader".
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
SELECT 'other-' || (rowid % 4), id, series_id, 0, 5, '2026-02-10T00:00:00.000Z'
FROM books WHERE library_id='lib-a' AND number_sort=1 LIMIT 2000`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
VALUES
  ('reader','big-series-v001','big-series',1,24,'2026-03-09T00:00:00.000Z'),
  ('reader','big-series-v002','big-series',0,11,'2026-03-10T12:00:00.000Z'),
  ('reader','ser-0001-v01','ser-0001',0,7,'2026-03-10T11:00:00.000Z'),
  ('reader','ser-0002-v01','ser-0002',0,4,'2026-03-10T10:00:00.000Z'),
  ('reader','ser-0003-v01','ser-0003',0,9,'2026-03-10T09:00:00.000Z'),
  ('reader','ser-1401-v01','ser-1401',0,6,'2026-03-10T08:00:00.000Z'),
  ('reader','ser-1402-v01','ser-1402',0,3,'2026-03-10T07:00:00.000Z'),
  ('reader','u1-ser-001-v01','u1-ser-001',0,8,'2026-03-10T06:00:00.000Z'),
  ('reader','u1-ser-002-v01','u1-ser-002',0,5,'2026-03-10T05:00:00.000Z'),
  ('reader','u1-ser-003-v01','u1-ser-003',0,2,'2026-03-10T04:00:00.000Z'),
  ('reader','u2-ser-051-v01','u2-ser-051',0,10,'2026-03-10T03:00:00.000Z'),
  ('reader','u2-ser-052-v01','u2-ser-052',0,1,'2026-03-10T02:00:00.000Z')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1, progress=progress+1 WHERE id=1`)
		return err
	}); err != nil {
		t.Fatalf("seed 20k fixture: %v", err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "PerfUnion", true, []string{"layer-1", "layer-2"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var totalBooks int64
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM books`).Scan(&totalBooks); err != nil {
		t.Fatal(err)
	}
	if totalBooks < 20000 {
		t.Fatalf("seeded total books = %d, want >= 20000", totalBooks)
	}
	requireNoPlannerStats(t, store)

	var unionSeriesID string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? AND cid='Shared-001'`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatalf("lookup union series Shared-001: %v", err)
	}

	// Flush WAL and open an isolated single-connection instrumented handle for exact step & page accounting.
	if _, err := store.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("wal_checkpoint: %v", err)
	}

	probeDB := sql.OpenDB(stepProbeConnector{
		driver: store.db.Driver(),
		dsn:    SQLiteFileURI(dbPath, "mode=ro&cache=private&_pragma=cache_size(-16384)"),
	})
	probeDB.SetMaxOpenConns(1)
	probeDB.SetMaxIdleConns(1)
	defer func() { _ = probeDB.Close() }()

	// Warm schema parse before measuring queries.
	var schemaRows int
	if err := probeDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&schemaRows); err != nil {
		t.Fatalf("warm schema: %v", err)
	}
	probeStore := &Store{db: probeDB, path: dbPath}

	measure := func(t *testing.T, label string, run func(ctx context.Context) error) stmtStepMetrics {
		t.Helper()
		probeStore.shelf.clear()
		collector := &stepProbeCollector{}
		probeCtx := context.WithValue(ctx, stepProbeContextKey{}, collector)
		hitBefore, missBefore := readSQLiteDBCacheStats(t, probeDB)
		if err := run(probeCtx); err != nil {
			t.Fatalf("%s failed: %v", label, err)
		}
		hitAfter, missAfter := readSQLiteDBCacheStats(t, probeDB)
		m := collector.snapshot()
		m.PageHits = hitAfter - hitBefore
		m.PageMisses = missAfter - missBefore
		t.Logf("[BTreeSteps 20k] %-32s stmts=%2d fullscan=%5d vmSteps=%6d sorts=%d autoIdx=%d pages=%4d (hit=%d miss=%d)",
			label, m.Statements, m.FullscanSteps, m.VMSteps, m.Sorts, m.AutoIndexRows, m.PageAccesses(), m.PageHits, m.PageMisses)
		return m
	}

	// Self-proof calibration: verify the probe detects an unindexed 20k-row scan on modernc SQLite.
	t.Run("calibration_unindexed_scan_detected", func(t *testing.T) {
		m := measure(t, "unindexed-20k-scan-self-proof", func(pctx context.Context) error {
			var cnt int
			return probeDB.QueryRowContext(pctx, `SELECT count(*) FROM books WHERE sha1='__never_matches__'`).Scan(&cnt)
		})
		if m.FullscanSteps < 20000 || m.VMSteps < 40000 {
			t.Fatalf("step probe calibration failed: expected >=20000 fullscan and >=40000 vmSteps on unindexed books scan, got %+v", m)
		}
	})

	readerScope := UserScope{UserID: "reader", AllLibraries: true, AllowNSFW: true, ShowNSFW: false}
	readerCtx := WithUserScope(ctx, readerScope)

	type stepBudget struct {
		name          string
		maxFullscan   int64
		maxVMSteps    int64
		maxPageAccess int64
		maxAutoIdx    int64
		clearShelf    bool
		run           func(pctx context.Context) error
	}

	cases := []stepBudget{
		{
			name:          "SeriesPage(all,size=20)",
			maxFullscan:   250,
			maxVMSteps:    15000,
			maxPageAccess: 600,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.SeriesPage(WithUserScope(pctx, readerScope), SeriesQuery{Size: 20, Sort: "lastModifiedDate,desc"})
				if err != nil {
					return err
				}
				if len(items) != 20 || total < 1800 {
					return fmt.Errorf("unexpected SeriesPage(all): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "SeriesPage(lib-a,size=20,cold)",
			maxFullscan:   100,
			maxVMSteps:    35000,
			maxPageAccess: 300,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.SeriesPage(WithUserScope(pctx, readerScope), SeriesQuery{LibraryIDs: []string{"lib-a"}, Size: 20, Sort: "lastModifiedDate,desc"})
				if err != nil {
					return err
				}
				if len(items) != 20 || total < 1300 {
					return fmt.Errorf("unexpected SeriesPage(lib-a): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "SeriesPage(lib-a,size=20,warm)",
			maxFullscan:   100,
			maxVMSteps:    4000,
			maxPageAccess: 150,
			maxAutoIdx:    0,
			clearShelf:    false,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.SeriesPage(WithUserScope(pctx, readerScope), SeriesQuery{LibraryIDs: []string{"lib-a"}, Size: 20, Sort: "lastModifiedDate,desc"})
				if err != nil {
					return err
				}
				if len(items) != 20 || total < 1300 {
					return fmt.Errorf("unexpected SeriesPage(lib-a warm): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "SeriesPage(union,size=20)",
			maxFullscan:   100,
			maxVMSteps:    15000,
			maxPageAccess: 500,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.SeriesPage(WithUserScope(pctx, readerScope), SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 20, Sort: "name,asc"})
				if err != nil {
					return err
				}
				if len(items) != 20 || total < 130 || total > 150 {
					return fmt.Errorf("unexpected SeriesPage(union): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "BooksPage(big-series,size=50)",
			maxFullscan:   100,
			maxVMSteps:    8000,
			maxPageAccess: 300,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.BooksPage(WithUserScope(pctx, readerScope), BookQuery{
					SeriesID: "big-series", DirectSeriesAccess: true, Size: 50,
				})
				if err != nil {
					return err
				}
				if len(items) != 50 || total != 120 {
					return fmt.Errorf("unexpected BooksPage(big-series): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "BooksPage(union-series,size=50)",
			maxFullscan:   100,
			maxVMSteps:    4000,
			maxPageAccess: 200,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				items, total, err := probeStore.BooksPage(WithUserScope(pctx, readerScope), BookQuery{
					SeriesID: unionSeriesID, DirectSeriesAccess: true, Size: 50,
				})
				if err != nil {
					return err
				}
				if len(items) != 10 || total != 10 {
					return fmt.Errorf("unexpected BooksPage(union): len=%d total=%d", len(items), total)
				}
				return nil
			},
		},
		{
			name:          "BookshelfContinueReading",
			maxFullscan:   150,
			maxVMSteps:    10000,
			maxPageAccess: 500,
			// ReadingActivity builds an ephemeral covering index solely on the user's
			// tiny materialized `activity` CTE (10 rows), never on base tables.
			maxAutoIdx: 32,
			clearShelf: true,
			run: func(pctx context.Context) error {
				act, err := probeStore.ReadingActivity(WithUserScope(pctx, readerScope), ReadingActivityQuery{
					InProgressOnly: true, MergeBangumi: true, Size: 8,
				})
				if err != nil {
					return err
				}
				if len(act.Groups) == 0 || act.TotalBooks == 0 {
					return fmt.Errorf("unexpected ReadingActivity: groups=%d totalBooks=%d", len(act.Groups), act.TotalBooks)
				}
				return nil
			},
		},
		{
			name:          "SeriesRichDetail(physical)",
			maxFullscan:   350,
			maxVMSteps:    25000,
			maxPageAccess: 800,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				uCtx := WithUserScope(pctx, readerScope)
				s, err := probeStore.SeriesByID(uCtx, "big-series")
				if err != nil {
					return err
				}
				if _, err := probeStore.LibraryBasic(uCtx, s.LibraryID); err != nil {
					return err
				}
				if _, err := probeStore.SeriesMetadataByID(uCtx, s); err != nil {
					return err
				}
				books, total, err := probeStore.BooksPage(uCtx, BookQuery{SeriesID: s.ID, DirectSeriesAccess: true, Size: 50})
				if err != nil || len(books) != 50 || total != 120 {
					return fmt.Errorf("detail books: len=%d total=%d err=%v", len(books), total, err)
				}
				if _, err := probeStore.SeriesBooksMetadataByID(uCtx, s.ID); err != nil {
					return err
				}
				summary, err := probeStore.SeriesDetailSummary(uCtx, s.ID)
				if err != nil || summary.Progress.BooksCount != 120 {
					return fmt.Errorf("detail summary: %+v err=%v", summary, err)
				}
				if _, err := probeStore.LookupSeriesByBangumiSubject(uCtx, 9001); err != nil {
					return err
				}
				return nil
			},
		},
		{
			name:          "SeriesRichDetail(union)",
			maxFullscan:   150,
			maxVMSteps:    12000,
			maxPageAccess: 500,
			maxAutoIdx:    0,
			clearShelf:    true,
			run: func(pctx context.Context) error {
				uCtx := WithUserScope(pctx, readerScope)
				s, err := probeStore.SeriesByID(uCtx, unionSeriesID)
				if err != nil {
					return err
				}
				if _, err := probeStore.LibraryBasic(uCtx, s.LibraryID); err != nil {
					return err
				}
				if _, err := probeStore.SeriesMetadataByID(uCtx, s); err != nil {
					return err
				}
				books, total, err := probeStore.BooksPage(uCtx, BookQuery{SeriesID: s.ID, DirectSeriesAccess: true, Size: 50})
				if err != nil || len(books) != 10 || total != 10 {
					return fmt.Errorf("union detail books: len=%d total=%d err=%v", len(books), total, err)
				}
				bookIDs := make([]string, len(books))
				for i, b := range books {
					bookIDs[i] = b.ID
				}
				if _, err := probeStore.SeriesBooksMetadataByID(uCtx, s.ID); err != nil {
					return err
				}
				if _, err := probeStore.SeriesDetailSummary(uCtx, s.ID); err != nil {
					return err
				}
				if _, _, err := probeStore.UnionSeriesSourceDetails(uCtx, s.ID, bookIDs, true); err != nil {
					return err
				}
				return nil
			},
		},
	}

	_ = readerCtx
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.clearShelf {
				probeStore.shelf.clear()
			}
			collector := &stepProbeCollector{}
			probeCtx := context.WithValue(ctx, stepProbeContextKey{}, collector)
			hitBefore, missBefore := readSQLiteDBCacheStats(t, probeDB)
			if err := tc.run(probeCtx); err != nil {
				t.Fatalf("%s failed: %v", tc.name, err)
			}
			hitAfter, missAfter := readSQLiteDBCacheStats(t, probeDB)
			m := collector.snapshot()
			m.PageHits = hitAfter - hitBefore
			m.PageMisses = missAfter - missBefore
			t.Logf("[BTreeSteps 20k] %-32s stmts=%2d fullscan=%5d vmSteps=%6d sorts=%d autoIdx=%d pages=%4d (hit=%d miss=%d)",
				tc.name, m.Statements, m.FullscanSteps, m.VMSteps, m.Sorts, m.AutoIndexRows, m.PageAccesses(), m.PageHits, m.PageMisses)

			if m.AutoIndexRows > tc.maxAutoIdx {
				t.Errorf("%s auto-index rows = %d > ceiling %d (worstSQL=%s)", tc.name, m.AutoIndexRows, tc.maxAutoIdx, m.WorstSQL)
			}
			if m.FullscanSteps > tc.maxFullscan {
				t.Errorf("%s fullscan steps = %d > ceiling %d (worstSQL=%s)", tc.name, m.FullscanSteps, tc.maxFullscan, m.WorstSQL)
			}
			if m.VMSteps > tc.maxVMSteps {
				t.Errorf("%s VM steps = %d > ceiling %d (worstSQL=%s)", tc.name, m.VMSteps, tc.maxVMSteps, m.WorstSQL)
			}
			if m.PageAccesses() > tc.maxPageAccess {
				t.Errorf("%s page accesses = %d > ceiling %d (hits=%d misses=%d, worstSQL=%s)",
					tc.name, m.PageAccesses(), tc.maxPageAccess, m.PageHits, m.PageMisses, m.WorstSQL)
			}
		})
	}
}

// TestPerfTailAndSteps_ConcurrentWritePressureP99 runs background CommitScopedRefresh +
// DrainSearchFTSDirty write pressure concurrently with dedicated foreground pure-read
// SeriesPage samplers and concurrent foreground CalibrateBookSize(WithOptionalCacheWrites) +
// UpdateBookReadProgress writers, asserting 0 SQLITE_BUSY errors and foreground read
// P99 <= 40ms (relaxed under -race).
// Intentionally non-parallel so sibling database tests' fsyncs do not skew wall-clock P99.
func TestPerfTailAndSteps_ConcurrentWritePressureP99(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "tail-p99.db")

	store, err := OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	// Stop the built-in background searchFTSWorker so the test's own write-pressure
	// goroutine is the sole driver of DrainSearchFTSDirty without duplicate FTS contention.
	store.fts.stopCancel()
	store.fts.wg.Wait()
	store.fts.seriesReady.Store(true)
	store.fts.booksReady.Store(true)
	defer func() { _ = store.Close() }()

	for _, lib := range []Library{
		{ID: "lib-read", Name: "ReadShelf", ProviderType: ProviderLocal, RootCID: "local:/r", RootPath: "/r", Enabled: true},
		{ID: "lib-ingest", Name: "IngestShelf", ProviderType: ProviderLocal, RootCID: "local:/i", RootPath: "/i", Enabled: true},
		{ID: "lib-u1", Name: "ULayer1", ProviderType: ProviderLocal, RootCID: "local:/u1", RootPath: "/u1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<200)
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('rs-%03d', i), printf('01RSER%07d', i),
       CASE WHEN i<=160 THEN 'lib-read' ELSE 'lib-u1' END,
       printf('rcid-%03d', i), printf('Tail Series %03d', i), printf('r/Tail-%03d', i), 10,
       '2026-02-01T00:00:00.000Z', printf('2026-03-%02dT00:00:00.000Z', (i%28)+1),
       '2026-02-01T00:00:00.000Z|2026-02-01T00:00:00.000Z',
       printf('2026-03-%02dT00:00:00.000Z|2026-03-%02dT00:00:00.000Z', (i%28)+1, (i%28)+1),
       '2026-02-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', 'seed'
FROM n`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE v(k) AS (VALUES(1) UNION ALL SELECT k+1 FROM v WHERE k<10)
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,sha1,number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT s.id || '-v' || printf('%02d', v.k), '', s.id, s.library_id,
       s.relative_path || '/Vol_' || printf('%02d', v.k) || '.cbz', s.cid,
       'Vol_' || printf('%02d', v.k) || '.cbz',
       CASE WHEN v.k=1 THEN 0 ELSE 4096 END,
       0, CASE WHEN v.k=1 THEN 1 ELSE 0 END, '', '', v.k,
       s.latest_book_content_updated_at, s.sort_created_at, s.sort_modified_at,
       s.created_at, s.updated_at, 'seed'
FROM series s CROSS JOIN v`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1 WHERE id=1`)
		return err
	}); err != nil {
		t.Fatalf("seed tail fixture: %v", err)
	}

	if _, _, err := store.CreateUnionLibrary(ctx, "TailUnion", true, []string{"lib-u1"}); err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("initial DrainSearchFTSDirty: %v", err)
	}

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bgCtx, bgCancel := context.WithCancel(ctx)
	var bgWG sync.WaitGroup
	var scopedCycles, ftsCycles, bgErrCount atomic.Int64
	var bgErrMu sync.Mutex
	var bgErrors []string

	recordBgErr := func(op string, err error) {
		if err == nil || bgCtx.Err() != nil {
			return
		}
		bgErrCount.Add(1)
		bgErrMu.Lock()
		if len(bgErrors) < 10 {
			bgErrors = append(bgErrors, fmt.Sprintf("%s: %v", op, err))
		}
		bgErrMu.Unlock()
	}

	// Background writer: loops CommitScopedRefresh + DrainSearchFTSDirty continuously.
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		baseTime := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
		for step := 1; bgCtx.Err() == nil; step++ {
			dirIdx := step % 5
			mod := baseTime.Add(time.Duration(step) * time.Second)
			files := []ScopedRefreshFile{
				{
					FileID:         fmt.Sprintf("dir-%d/vol_01.cbz", dirIdx),
					Name:           "Vol_01.cbz",
					Size:           int64(4096 + (step%13)*64),
					FileCreatedAt:  mod,
					FileModifiedAt: mod,
				},
			}
			if step%2 == 0 {
				files = append(files, ScopedRefreshFile{
					FileID:         fmt.Sprintf("dir-%d/vol_02.cbz", dirIdx),
					Name:           "Vol_02.cbz",
					Size:           int64(8192 + (step%7)*128),
					FileCreatedAt:  mod,
					FileModifiedAt: mod,
				})
			}
			if _, err := store.CommitScopedRefresh(bgCtx, ScopedRefreshRequest{
				LibraryID: "lib-ingest",
				Dirs: []ScopedRefreshDir{{
					ParentCID:    fmt.Sprintf("ing-dir-%d", dirIdx),
					DirName:      fmt.Sprintf("Ingest Series %d", dirIdx),
					RelativePath: fmt.Sprintf("IngestShelf/Series_%d", dirIdx),
					ModifiedAt:   mod,
					Files:        files,
				}},
			}); err != nil {
				recordBgErr("CommitScopedRefresh", err)
			} else {
				scopedCycles.Add(1)
			}
			if err := store.DrainSearchFTSDirty(bgCtx); err != nil {
				recordBgErr("DrainSearchFTSDirty", err)
			} else {
				ftsCycles.Add(1)
			}
			bgPause := time.Millisecond
			if raceDetectorEnabled() {
				bgPause = 15 * time.Millisecond
			}
			select {
			case <-bgCtx.Done():
				return
			case <-time.After(bgPause):
			}
		}
	}()

	// Wait briefly until at least 1 background write cycle starts so contention is real.
	waitStart := time.Now()
	for scopedCycles.Load() == 0 && time.Since(waitStart) < 2*time.Second {
		time.Sleep(2 * time.Millisecond)
	}

	const (
		fgReadWorkers    = 2
		totalReads       = 400
		readsPerWorker   = totalReads / fgReadWorkers
		fgWriteWorkers   = 1
		minFgWriteCycles = 300
	)
	readLatencies := make([]time.Duration, totalReads)

	var (
		busyErrors    atomic.Int64
		fgErrMu       sync.Mutex
		fgErrors      []string
		writeLatMu    sync.Mutex
		calLatencies  []time.Duration
		progLatencies []time.Duration
		fgWriteCount  atomic.Int64
		readsDone     atomic.Bool
	)
	recordFgErr := func(op string, err error) {
		if err == nil {
			return
		}
		if IsBusyError(err) {
			busyErrors.Add(1)
		}
		fgErrMu.Lock()
		if len(fgErrors) < 20 {
			fgErrors = append(fgErrors, fmt.Sprintf("%s: %v", op, err))
		}
		fgErrMu.Unlock()
	}

	// Dedicated foreground write workers apply continuous CalibrateBookSize + UpdateBookReadProgress
	// load throughout the entire read-sampling window without contaminating pure-read goroutines.
	var fgWriteWG sync.WaitGroup
	for w := range fgWriteWorkers {
		fgWriteWG.Add(1)
		go func(workerID int) {
			defer fgWriteWG.Done()
			userScope := WithUserScope(ctx, UserScope{
				UserID:       fmt.Sprintf("fg-writer-%d", workerID),
				AllLibraries: true,
				AllowNSFW:    true,
				ShowNSFW:     false,
			})
			optCtx := WithOptionalCacheWrites(userScope, discardLogger)
			for i := 0; !readsDone.Load() || fgWriteCount.Load() < minFgWriteCycles; i++ {
				slot := i*fgWriteWorkers + workerID
				seriesIdx := (slot % 160) + 1
				coldBookID := fmt.Sprintf("rs-%03d-v01", seriesIdx)
				progBook := Book{
					ID:       fmt.Sprintf("rs-%03d-v02", seriesIdx),
					SeriesID: fmt.Sprintf("rs-%03d", seriesIdx),
				}

				t1 := time.Now()
				plainSize := int64(4096 + (slot%17)*256)
				if err := store.CalibrateBookSize(optCtx, coldBookID, plainSize, plainSize+48, ""); err != nil {
					recordFgErr("CalibrateBookSize", err)
				}
				calDur := time.Since(t1)

				t2 := time.Now()
				page := (i % 15) + 1
				done := false
				if err := store.UpdateBookReadProgress(userScope, progBook, &done, &page); err != nil {
					recordFgErr("UpdateBookReadProgress", err)
				}
				progDur := time.Since(t2)

				writeLatMu.Lock()
				calLatencies = append(calLatencies, calDur)
				progLatencies = append(progLatencies, progDur)
				writeLatMu.Unlock()
				fgWriteCount.Add(1)
			}
		}(w)
	}

	// Dedicated foreground pure-read sampling workers (2 readers + 1 fg writer + 1 bg writer = 4 <= 8 pool conns,
	// matching 4-core hosts cleanly without self-induced OS scheduler starvation).
	var fgReadWG sync.WaitGroup
	for w := range fgReadWorkers {
		fgReadWG.Add(1)
		go func(workerID int) {
			defer fgReadWG.Done()
			userScope := WithUserScope(ctx, UserScope{
				UserID:       fmt.Sprintf("fg-reader-%d", workerID),
				AllLibraries: true,
				AllowNSFW:    true,
				ShowNSFW:     false,
			})
			for i := range readsPerWorker {
				slot := workerID*readsPerWorker + i
				t0 := time.Now()
				items, total, err := store.SeriesPage(userScope, SeriesQuery{
					Page: i % 3,
					Size: 20,
					Sort: "lastModifiedDate,desc",
				})
				readLatencies[slot] = time.Since(t0)
				if err != nil {
					recordFgErr("SeriesPage", err)
				} else if len(items) == 0 || total == 0 {
					recordFgErr("SeriesPage", fmt.Errorf("empty result len=%d total=%d", len(items), total))
				}
			}
		}(w)
	}
	fgReadWG.Wait()
	readsDone.Store(true)
	fgWriteWG.Wait()
	// Under -race on constrained CI runners, foreground reads/writes can finish before
	// the first DrainSearchFTSDirty pass completes; wait (bounded) so bgCancel() does
	// not abort that first FTS cycle mid-flight before contention is counted.
	ftsDrainStart := time.Now()
	for (scopedCycles.Load() == 0 || ftsCycles.Load() == 0) && bgErrCount.Load() == 0 && time.Since(ftsDrainStart) < 30*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	bgCancel()
	bgWG.Wait()

	readP50 := percentileDurationMs(readLatencies, 0.50)
	readP95 := percentileDurationMs(readLatencies, 0.95)
	readP99 := percentileDurationMs(readLatencies, 0.99)
	readMax := percentileDurationMs(readLatencies, 1.00)
	calP99 := percentileDurationMs(calLatencies, 0.99)
	progP99 := percentileDurationMs(progLatencies, 0.99)

	t.Logf("[WritePressureP99] race=%v reads=%d fgWrites=%d bgScoped=%d bgFTS=%d busyErrors=%d | SeriesPage P50=%.2fms P95=%.2fms P99=%.2fms Max=%.2fms | Calibrate P99=%.2fms | SaveProgress P99=%.2fms",
		raceDetectorEnabled(), len(readLatencies), fgWriteCount.Load(), scopedCycles.Load(), ftsCycles.Load(), busyErrors.Load(),
		readP50, readP95, readP99, readMax, calP99, progP99)

	if len(bgErrors) > 0 {
		t.Fatalf("background write pressure encountered errors: %v", bgErrors)
	}
	if scopedCycles.Load() == 0 || ftsCycles.Load() == 0 {
		t.Fatalf("background writer did not exercise contention: scopedCycles=%d ftsCycles=%d", scopedCycles.Load(), ftsCycles.Load())
	}
	if busyErrors.Load() != 0 {
		t.Fatalf("observed %d SQLITE_BUSY errors on foreground operations: %v", busyErrors.Load(), fgErrors)
	}
	if len(fgErrors) > 0 {
		t.Fatalf("observed unexpected foreground errors: %v", fgErrors)
	}

	readP99LimitMs := 40.0
	if raceDetectorEnabled() {
		// Pure-Go modernc.org/sqlite under -race incurs ~20-30x VM instrumentation
		// overhead on B-Tree and WAL checkpoint paths; keep a bounded ceiling that
		// still catches deadlocks or multi-second stalls.
		readP99LimitMs = 1500.0
	}
	if readP99 > readP99LimitMs {
		t.Fatalf("foreground SeriesPage P99 = %.2fms > ceiling %.2fms (race=%v, P50=%.2fms P95=%.2fms Max=%.2fms)",
			readP99, readP99LimitMs, raceDetectorEnabled(), readP50, readP95, readMax)
	}
}
