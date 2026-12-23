package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

type perfArchiveCounters struct {
	open, readAt, ranges, rangeBytes, wholeGET, otherHTTP atomic.Int64
}

type perfArchiveIO struct {
	open, readAt, ranges, rangeBytes, wholeGET, otherHTTP int64
}

func (c *perfArchiveCounters) snapshot() perfArchiveIO {
	return perfArchiveIO{
		c.open.Load(), c.readAt.Load(), c.ranges.Load(), c.rangeBytes.Load(), c.wholeGET.Load(), c.otherHTTP.Load(),
	}
}

type perfArchiveReader struct {
	archive.ReaderAtCloser
	counts *perfArchiveCounters
}

func (r perfArchiveReader) ReadAt(p []byte, offset int64) (int, error) {
	r.counts.readAt.Add(1)
	return r.ReaderAtCloser.ReadAt(p, offset)
}

// Decorate the instance's ZIP/PDF opener seams used by the archive package's
// own tests. This observes attempts as well as successful reads, including
// local files and Range-cache hits, while still using the original opener.
func perfCountArchiveIO(t *testing.T, service *archive.Service, counts *perfArchiveCounters) {
	t.Helper()
	type opener = func(context.Context, database.Book) (archive.ReaderAtCloser, int64, error)
	for _, format := range []string{"zip", "pdf"} {
		field := reflect.ValueOf(service).Elem().FieldByName(format)
		if !field.IsValid() || field.Kind() != reflect.Pointer || field.IsNil() {
			t.Fatalf("archive service has no %s reader", format)
		}
		field = field.Elem().FieldByName("open")
		if !field.IsValid() || field.Type() != reflect.TypeFor[opener]() {
			t.Fatalf("archive %s opener signature changed", format)
		}
		hook := reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem()
		original := hook.Interface().(opener)
		hook.Set(reflect.ValueOf(opener(func(ctx context.Context, book database.Book) (archive.ReaderAtCloser, int64, error) {
			counts.open.Add(1)
			reader, size, err := original(ctx, book)
			if reader != nil {
				reader = perfArchiveReader{reader, counts}
			}
			return reader, size, err
		})))
	}
}

// SQLite's STMT trace runs once per statement execution, including prepared
// statements. Exclude SQLite's trigger/virtual-table internals (the "-- "
// records) from the request SQL budget.
type perfHTTPStatement struct {
	sql, source string
}

type perfSQLTrace struct {
	count           atomic.Int64
	rollups         atomic.Int64
	captureVersions bool
	versions        []perfHTTPStatement
}

var perfSQLTraceState atomic.Pointer[perfSQLTrace]

func perfCountStatement(tls *libc.TLS, event uint32, _, stmt, detail uintptr) int32 {
	trace := perfSQLTraceState.Load()
	if trace == nil || event != sqlite.SQLITE_TRACE_STMT {
		return 0
	}
	query := strings.TrimSpace(libc.GoString(detail))
	if strings.HasPrefix(query, "-- ") {
		return 0
	}
	trace.count.Add(1)
	if strings.Contains(query, "GROUP BY library_id") ||
		strings.Contains(query, "GROUP BY cache_type") ||
		strings.Contains(query, "FROM global_stats_rollup") ||
		strings.Contains(query, "FROM cache_stats_rollup") ||
		strings.Contains(query, "FROM zip_indexes") && strings.Contains(query, "count(*)") ||
		strings.Contains(query, "FROM series_thumbnails") && strings.Contains(query, "count(*)") ||
		strings.Contains(query, "sm.scrape_status IN") ||
		strings.Contains(query, "WHERE sm.is_nsfw=1") ||
		strings.Contains(query, "FROM books WHERE library_id IN") && strings.Contains(query, "sum(size)") {
		trace.rollups.Add(1)
	}
	if trace.captureVersions && (strings.HasPrefix(query, "SELECT s.id,s.name,l.name,l.provider_type,s.books_count") ||
		strings.HasPrefix(query, "SELECT b.series_id,b.id,coalesce(p.page,1),p.completed")) {
		// Both version queries are synchronous on the request goroutine.
		expanded := sqlite.Xsqlite3_expanded_sql(tls, stmt)
		trace.versions = append(trace.versions, perfHTTPStatement{libc.GoString(expanded), perfVersionsSource()})
		sqlite.Xsqlite3_free(tls, expanded)
	}
	return 0
}

func perfVersionsSource() string {
	var pcs [32]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".(*Server).bookshelfVersions") {
			return fmt.Sprintf("bookshelf.go:%d", frame.Line)
		}
		if !more {
			return "bookshelfVersions"
		}
	}
}

func perfTraceSQL(t *testing.T, store *database.Store) {
	t.Helper()
	// Keep every instrumented connection alive and cover the full pool. The
	// modernc driver exposes its connection via Raw but has no trace wrapper.
	const poolSize = 4
	db := store.DB()
	db.SetMaxOpenConns(poolSize)
	db.SetMaxIdleConns(poolSize)
	for range poolSize {
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.Raw(func(raw any) error {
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
			// The generated modernc C API takes a Go function-value pointer,
			// using the same representation as its own callback trampolines.
			callback := perfCountStatement
			p := *(*uintptr)(unsafe.Pointer(&callback))
			if rc := sqlite.Xsqlite3_trace_v2(tls, uintptr(handle.Uint()), sqlite.SQLITE_TRACE_STMT, p, 0); rc != sqlite.SQLITE_OK {
				return fmt.Errorf("sqlite3_trace_v2 returned %d", rc)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

const perfRangeBlock = 16 << 10

func perfHDArchive(t *testing.T) (cbz, original []byte) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	for y := range 1200 {
		for x := range 1600 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x / 3), G: uint8(y / 3), B: uint8((x + y) / 5), A: 255})
		}
	}
	var encoded, container bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(&container)
	for n := 1; n <= 50; n++ {
		page, err := writer.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%03d.jpg", n), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := page.Write(encoded.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return container.Bytes(), encoded.Bytes()
}

type perfHTTPFixture struct {
	v33HTTPFixture
	counts                        *perfArchiveCounters
	caches                        *cache.Manager
	thumbs                        *thumbnail.Service
	union, unionSeries, unionBook string
}

func perfNewHTTPFixture(t *testing.T, volumes int, hd []byte) perfHTTPFixture {
	t.Helper()
	f := perfHTTPFixture{v33HTTPFixture: newV33HTTPFixture(t, false, false), counts: new(perfArchiveCounters)}
	ctx := t.Context()
	const stamp = "2026-01-01T00:00:00Z"
	f.library(t, "local", "Local", true)
	f.library(t, "layer-local", "Local layer", true)
	f.book(t, "local", "work", "volume-001", true)
	f.book(t, "local", "work", "volume-002", true)
	f.exec(t, "UPDATE books SET number_sort=2 WHERE id='volume-002'")
	f.book(t, "local", "single", "pdf", false)
	f.book(t, "local", "locked", "encrypted", false)
	f.exec(t, "UPDATE series SET one_shot=1 WHERE id='single'")
	pdf := pdffixture.Blank(2)
	pdfPath := filepath.Join(f.dir, "local", "single", "pdf.pdf")
	if err := os.MkdirAll(filepath.Dir(pdfPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfPath, pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE books SET name='pdf.pdf',file_id='single/pdf.pdf',size=? WHERE id='pdf'", len(pdf))
	encrypted := filepath.Join(f.dir, "local", "locked", "encrypted.cbz")
	writeEncryptedCBZForHTTPTest(t, encrypted, "synthetic-fixture", 2, false)
	info, err := os.Stat(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE books SET size=? WHERE id='encrypted'", info.Size())

	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			f.counts.otherHTTP.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Range") == "" {
			f.counts.wholeGET.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.counts.ranges.Add(1)
		if r.URL.Path != "/comics/remote/hd.cbz" && r.URL.Path != "/comics/layer-work/layer.cbz" {
			http.NotFound(w, r)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
		if len(parts) != 2 {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start, startErr := strconv.ParseInt(parts[0], 10, 64)
		end, endErr := strconv.ParseInt(parts[1], 10, 64)
		if startErr != nil || endErr != nil || start < 0 || end < start || end >= int64(len(hd)) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		f.counts.rangeBytes.Add(end - start + 1)
		http.ServeContent(w, r, "hd.cbz", time.Time{}, bytes.NewReader(hd))
	}))
	t.Cleanup(dav.Close)
	account, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "Synthetic WebDAV", BaseURL: dav.URL, RatePerSecond: 1000},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []string{"dav", "layer-dav"} {
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: lib, Name: lib, RootCID: lib, RootPath: "/comics", ProviderType: database.ProviderWebDAV,
			WebDAVAccountID: account.ID, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.book(t, "dav", "remote", "hd", false)
	f.book(t, "layer-dav", "layer-work", "layer", false)
	f.book(t, "layer-local", "local-layer-work", "layer-local-book", true)
	f.exec(t, "UPDATE series SET relative_path='layer-work' WHERE id='local-layer-work'")
	f.exec(t, "UPDATE books SET name='layer.cbz' WHERE id='layer-local-book'")
	f.exec(t, "UPDATE books SET size=? WHERE id IN ('hd','layer')", len(hd))
	union, _, err := f.store.CreateUnionLibrary(ctx, "Union", true, []string{"layer-dav", "layer-local"})
	if err != nil {
		t.Fatal(err)
	}
	f.union = union.ID
	if err := f.store.DB().QueryRow("SELECT id FROM series WHERE library_id=?", f.union).Scan(&f.unionSeries); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRow("SELECT id FROM books WHERE series_id=?", f.unionSeries).Scan(&f.unionBook); err != nil {
		t.Fatal(err)
	}
	f.user(t, "local-reader", false, "local")
	if volumes == 80 {
		f.user(t, "remote-reader", false, "dav")
	}
	owner, err := f.store.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO series(id,library_id,cid,name,relative_path,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('shelf-%03d',i),'local',printf('cid-%03d',i),
 CASE WHEN i<=? THEN printf('Silver Meridian %03d',i) ELSE printf('Synthetic Work %03d',i) END,
 printf('shelf-%03d',i),printf('2026-01-%02d',i%28+1),printf('2026-02-%02d',i%28+1),?,?,'scan' FROM n`,
		volumes*3, volumes/20, stamp, stamp)
	f.exec(t, `
WITH RECURSIVE n(i) AS (VALUES(3) UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT printf('volume-%03d',i),'work','local',printf('work/volume-%03d.cbz',i),'work',
 printf('Volume %03d.cbz',i),12345,'',i,?,?,'scan' FROM n`, volumes, stamp, stamp)
	f.exec(t, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
SELECT id||'-book',id,library_id,id||'/volume.cbz',cid,'volume.cbz',12345,'',1,?,?,'scan'
FROM series WHERE id LIKE 'shelf-%'`, stamp, stamp)
	f.exec(t, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,tags_json,genres_json,updated_at)
SELECT id,CASE WHEN id IN ('work','remote',?) THEN 41 ELSE rowid+100 END,name,
 CASE WHEN name LIKE 'Silver Meridian %' THEN '["common","rare"]' ELSE '["common"]' END,
 CASE WHEN id LIKE '%2' THEN '["adventure"]' ELSE '[]' END,? FROM series`, f.unionSeries, stamp)
	f.exec(t, "INSERT INTO series_tags SELECT series_id,value FROM series_metadata,json_each(tags_json)")
	f.exec(t, "INSERT INTO series_genres SELECT series_id,value FROM series_metadata,json_each(genres_json)")
	f.exec(t, "INSERT INTO book_metadata(book_id,title) SELECT id,name FROM books")
	f.exec(t, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
SELECT ?,id,series_id,0,2,? FROM books WHERE series_id LIKE 'shelf-%' ORDER BY id LIMIT ?`, owner.ID, stamp, volumes/2-1)
	f.progress(t, owner.ID, "volume-002", stamp, false)
	f.progress(t, owner.ID, "hd", stamp, true)
	f.exec(t, "UPDATE settings SET value=? WHERE key='range_block_size'", strconv.Itoa(perfRangeBlock))
	f.exec(t, "UPDATE settings SET value='0' WHERE key='page_prefetch_count'")
	f.exec(t, "INSERT INTO settings(key,value,updated_at) VALUES('low_bandwidth_policy','default_on',?)", stamp)

	// Flush the fixture's FTS dirty rows before counting request SQL.
	items, total, err := f.store.SeriesPage(database.WithUserScope(ctx, owner.Scope()), database.SeriesQuery{Search: "Silver Meridian"})
	if err != nil || total != int64(volumes/20) || len(items) != volumes/20 {
		t.Fatalf("FTS fixture warmup returned %d/%d, %v", len(items), total, err)
	}
	var dirty int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM search_fts_dirty WHERE kind='s'").Scan(&dirty); err != nil || dirty != 0 {
		t.Fatalf("series FTS has %d dirty rows, %v", dirty, err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := oneonefive.New(f.store, logger)
	caches, err := cache.New(f.store, filepath.Join(f.dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(f.store, client, caches, logger)
	t.Cleanup(archives.Close)
	perfCountArchiveIO(t, archives, f.counts)
	thumbs, err := thumbnail.New(f.store, filepath.Join(f.dir, "covers"), logger)
	if err != nil {
		t.Fatal(err)
	}
	f.caches, f.thumbs = caches, thumbs
	f.handler = New(f.store, client, nil, caches, archives, thumbs, nil, nil, RuntimeInfo{}, logger).Handler()
	perfTraceSQL(t, f.store)
	return f
}

func (f perfHTTPFixture) perfRequest(t *testing.T, user, path string, status int) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	trace := new(perfSQLTrace)
	perfSQLTraceState.Store(trace)
	defer perfSQLTraceState.Store(nil)
	return f.request(t, user, http.MethodGet, path, "", status), trace.count.Load()
}

func (f perfHTTPFixture) noArchiveIO(t *testing.T, user, path string, status int) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	before := f.counts.snapshot()
	started := time.Now()
	rec, queries := f.perfRequest(t, user, path, status)
	if after := f.counts.snapshot(); after != before {
		t.Fatalf("%s did archive I/O: before=%+v after=%+v", path, before, after)
	}
	if queries == 0 && user != "" {
		t.Fatalf("%s did not exercise the SQL trace", path)
	}
	t.Logf("%s SQL=%d bytes=%d Open=0 ReadAt=0 Range=0 elapsed=%s", path, queries, rec.Body.Len(), time.Since(started))
	return rec, queries
}

func TestPerfHTTPStructure(t *testing.T) {
	hd, original := perfHDArchive(t)
	smallCounts := make(map[string]int64)
	for _, volumes := range []int{40, 80} {
		t.Run(fmt.Sprintf("%d-volumes", volumes), func(t *testing.T) {
			f := perfNewHTTPFixture(t, volumes, hd)
			series, grouped := "/api/v1/series?", "/admin/api/bookshelf/series?merge_bangumi=1&"
			work, union := "/admin/api/series/work", "/admin/api/series/"+f.unionSeries
			type budget struct {
				name, path, list string
				size, bytes      int
				sql              int64
			}
			// Cold shelf keys are exercised once per independent fixture. The
			// item counts grow in continue reading and detail while SQL stays fixed.
			cases := []budget{
				// The first Basic Auth request records the client and auto-issues a reusable remember=0 session, including BEGIN, pruning, and COMMIT;
				// authenticated catalog JSON endpoints also perform a single O(1) PK lookup on shelf_revision(id=1) for X-FK115-Catalog-Revision.
				{"libraries", "/api/v1/libraries", "", 3, 4 << 10, 15},
				{"libraries-repeat", "/api/v1/libraries", "", 3, 4 << 10, 7},
				{"recent", series + "size=12&sort=lastModifiedDate,desc", "content", 12, 32 << 10, 20},
				{"added", series + "size=12&sort=createdDate,desc", "content", 12, 32 << 10, 14},
				{"single", series + "size=12&library_id=local", "content", 12, 32 << 10, 18},
				{"all", series + "size=12", "content", 12, 32 << 10, 14},
				{"union", series + "size=12&library_id=" + f.union, "content", 1, 8 << 10, 18},
				{"offset", series + "size=12&page=5&library_id=local", "content", 12, 32 << 10, 13},
				{"grouped-all", grouped + "size=12", "content", 12, 32 << 10, 16},
				{"grouped-single", grouped + "size=12&library_id=local", "content", 12, 32 << 10, 17},
				{"grouped-offset", grouped + "size=12&page=5", "content", 12, 32 << 10, 12},
				{"rare", series + "size=12&tag=rare", "content", volumes / 20, 12 << 10, 12},
				{"grouped-rare", grouped + "size=12&tag=rare", "content", volumes / 20, 12 << 10, 11},
				{"common", series + "size=12&tag=common", "content", 12, 32 << 10, 12},
				{"category", series + "size=6&genre=adventure", "content", 6, 16 << 10, 12},
				{"fts", series + "size=12&search=Silver+Meridian&sort=relevance,asc", "content", volumes / 20, 12 << 10, 12},
				{"grouped-fts", grouped + "size=12&search=Silver+Meridian", "content", volumes / 20, 12 << 10, 11},
				{"continue", "/admin/api/bookshelf/continue-reading?size=50&merge_bangumi=1", "content", volumes / 2, 64 << 10, 7},
				{"continue-limit", "/admin/api/bookshelf/continue-reading?size=8", "content", 8, 24 << 10, 7},
				{"detail", work + "/detail?booksLimit=60&includeMaint=0", "books", min(volumes, 60), 128 << 10, 17},
				{"volumes", work + "/detail?booksOnly=1&booksLimit=60&booksOffset=15", "books", min(volumes-15, 60), 96 << 10, 14},
				{"union-detail", union + "/detail?booksLimit=60&includeMaint=0", "books", 1, 24 << 10, 21},
				{"oneshot-detail", "/admin/api/series/single/detail?booksLimit=60&includeMaint=0", "books", 1, 24 << 10, 29},
				{"remote-detail", "/admin/api/series/remote/detail?booksLimit=60&includeMaint=0", "books", 1, 24 << 10, 17},
				{"versions", "/admin/api/bookshelf/series/work/versions", "versions", 3, 8 << 10, 11},
				{"book", "/admin/api/books/volume-002/detail", "", 0, 16 << 10, 25},
				{"pdf", "/admin/api/books/pdf/detail", "", 0, 16 << 10, 22},
				{"encrypted", "/admin/api/books/encrypted/detail", "", 0, 16 << 10, 23},
				{"remote-book", "/admin/api/books/hd/detail", "", 0, 16 << 10, 23},
				{"union-book", "/admin/api/books/" + f.unionBook + "/detail", "", 0, 16 << 10, 34},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					rec, queries := f.noArchiveIO(t, "owner", tc.path, http.StatusOK)
					if queries > tc.sql || rec.Body.Len() > tc.bytes {
						t.Errorf("budget: SQL=%d/%d JSON=%d/%d bytes", queries, tc.sql, rec.Body.Len(), tc.bytes)
					}
					if volumes == 40 {
						smallCounts[tc.name] = queries
					} else if queries > smallCounts[tc.name] {
						t.Errorf("doubling fixture grew SQL count: %d -> %d", smallCounts[tc.name], queries)
					}
					var list []json.RawMessage
					if tc.list != "" {
						body := decodeV33[map[string]json.RawMessage](t, rec)
						if err := json.Unmarshal(body[tc.list], &list); err != nil {
							t.Fatal(err)
						}
					} else if tc.size > 0 {
						list = decodeV33[[]json.RawMessage](t, rec)
					} else {
						decodeV33[map[string]json.RawMessage](t, rec)
					}
					if len(list) != tc.size {
						t.Fatalf("response returned %d entries, want %d", len(list), tc.size)
					}
				})
			}
			t.Run("admin", func(t *testing.T) {
				f.checkPerfAdmin(t, volumes, smallCounts)
			})
			for _, path := range []string{
				"/api/v1/series/work/thumbnail", "/api/v1/series/single/thumbnail",
				"/api/v1/series/locked/thumbnail", "/api/v1/series/remote/thumbnail", "/api/v1/series/" + f.unionSeries + "/thumbnail",
				"/api/v1/books/volume-001/thumbnail", "/api/v1/books/pdf/thumbnail", "/api/v1/books/encrypted/thumbnail",
				"/api/v1/books/hd/thumbnail", "/api/v1/books/" + f.unionBook + "/thumbnail",
			} {
				rec, _ := f.noArchiveIO(t, "owner", path, http.StatusNotFound)
				if rec.Header().Get("X-FK115-Cover-Status") != "missing" ||
					rec.Header().Get("Cache-Control") != "private, no-store" {
					t.Errorf("cold thumbnail %s: unexpected headers %v", path, rec.Header())
				}
			}
			if io := f.counts.snapshot(); io != (perfArchiveIO{}) {
				t.Fatalf("browse did archive I/O: %+v", io)
			}
			if volumes == 80 {
				t.Run("versions-plans", f.checkPerfVersionsPlans)
				t.Run("reader", func(t *testing.T) { f.checkPerfReader(t, hd, original) })
			}
		})
	}
}

func (f perfHTTPFixture) checkPerfAdmin(t *testing.T, volumes int, smallCounts map[string]int64) {
	t.Helper()
	ctx := t.Context()
	f.exec(t, "UPDATE series_metadata SET scrape_status='matched' WHERE series_id='remote'")
	f.exec(t, "UPDATE series_metadata SET is_nsfw=1 WHERE series_id='remote'")
	if _, err := f.store.SetUserPreferences(ctx, database.PrimaryAdminUserID, new(true), &[]string{"dav"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordArchiveIndexBuild(ctx, "volume-001", "fixture", "[]", 1, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.caches.Put(ctx, cache.TypePage, "volume-001:test", []byte("page"), 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "bangumi", "fixture.jpg"), []byte("cover"), 0o600); err != nil {
		t.Fatal(err)
	}

	request := func(path string, wantRollup bool) (*httptest.ResponseRecorder, int64) {
		t.Helper()
		trace := new(perfSQLTrace)
		perfSQLTraceState.Store(trace)
		defer perfSQLTraceState.Store(nil)
		before := f.counts.snapshot()
		rec := f.request(t, "owner", http.MethodGet, path, "", http.StatusOK)
		if after := f.counts.snapshot(); after != before {
			t.Fatalf("%s did archive I/O: before=%+v after=%+v", path, before, after)
		}
		rollups, queries := trace.rollups.Load(), trace.count.Load()
		if (rollups > 0) != wantRollup {
			t.Fatalf("%s ran %d rollup statements, want a rollup: %t", path, rollups, wantRollup)
		}
		t.Logf("%s SQL=%d rollups=%d Open=0 ReadAt=0 Range=0", path, queries, rollups)
		return rec, queries
	}
	const cachePath = "/admin/api/cache"
	for _, path := range []string{"/admin/api/status", cachePath, "/admin/api/libraries"} {
		cold, coldSQL := request(path, true)
		warm, warmSQL := request(path, false)
		if warmSQL >= coldSQL {
			t.Fatalf("%s warm SQL=%d, cold SQL=%d", path, warmSQL, coldSQL)
		}
		for _, stage := range []struct {
			label string
			count int64
		}{{"cold", coldSQL}, {"warm", warmSQL}} {
			key := path + "/" + stage.label
			if volumes == 40 {
				smallCounts[key] = stage.count
			} else if stage.count > smallCounts[key] {
				t.Fatalf("%s doubled fixture grew SQL count: %d -> %d", key, smallCounts[key], stage.count)
			}
		}
		if path == "/admin/api/status" {
			body := decodeV33[struct {
				NSFWSeries, BgmMatched int
				Performance            database.GlobalPerformanceStats
			}](t, warm)
			if body.NSFWSeries != 1 || body.BgmMatched != 1 || body.Performance.IndexCount != 1 {
				t.Fatalf("admin global overview after personal hide: %+v", body)
			}
		}
		if path == "/admin/api/libraries" && cold.Body.String() != warm.Body.String() {
			t.Fatal("warm library list did not preserve its counts")
		}
	}
	cacheUsage := func(wantRollup bool, indexes, pages, covers int64) {
		t.Helper()
		rec, _ := request(cachePath, wantRollup)
		body := decodeV33[struct {
			ArchiveIndexes int64
			Entries        []database.CacheStats
			BangumiCovers  thumbnail.Stats
		}](t, rec)
		if body.ArchiveIndexes != indexes || len(body.Entries) != 2 ||
			body.Entries[1].Files != pages || body.BangumiCovers.Files != covers {
			t.Fatalf("cache usage: %+v, want indexes=%d pages=%d covers=%d", body, indexes, pages, covers)
		}
	}
	cacheUsage(false, 1, 1, 1)
	if err := f.caches.DeleteBookPages(ctx, []string{"volume-001"}); err != nil {
		t.Fatal(err)
	}
	cacheUsage(true, 1, 0, 1)
	if err := f.thumbs.ClearBangumiCovers(ctx); err != nil {
		t.Fatal(err)
	}
	cacheUsage(true, 1, 0, 0)
	if err := f.store.DeleteArchiveIndex(ctx, "volume-001"); err != nil {
		t.Fatal(err)
	}
	cacheUsage(true, 0, 0, 0)
	f.request(t, "owner", http.MethodDelete, cachePath+"/page", "", http.StatusNoContent)
	cacheUsage(true, 0, 0, 0)
	// Restore the reader fixture's catalog before its route checks.
	f.exec(t, "UPDATE series_metadata SET is_nsfw=0,scrape_status='none' WHERE series_id='remote'")
	if _, err := f.store.SetUserPreferences(ctx, database.PrimaryAdminUserID, new(false), &[]string{}); err != nil {
		t.Fatal(err)
	}
}

func (f perfHTTPFixture) checkPerfReader(t *testing.T, hd, original []byte) {
	t.Helper()
	for _, book := range []string{"hd", "volume-001", "pdf", "encrypted", f.unionBook} {
		path := "/api/v1/books/" + book + "/pages"
		f.noArchiveIO(t, "", path, http.StatusUnauthorized)
		f.noArchiveIO(t, "", path+"/2", http.StatusUnauthorized)
		deniedUser := "remote-reader"
		if book == "hd" || book == f.unionBook {
			deniedUser = "local-reader"
		}
		f.noArchiveIO(t, deniedUser, path, http.StatusNotFound)
		f.noArchiveIO(t, deniedUser, path+"/2", http.StatusNotFound)
	}
	var cached int
	if err := f.store.DB().QueryRow(`SELECT
 (SELECT count(*) FROM zip_indexes) + (SELECT count(*) FROM book_thumbnails) +
 (SELECT count(*) FROM series_thumbnails)`).Scan(&cached); err != nil || cached != 0 {
		t.Fatalf("browse/denied requests warmed %d archives/covers, error %v", cached, err)
	}
	started := time.Now()
	path := "/api/v1/books/hd/pages"
	rec, queries := f.perfRequest(t, "owner", path, http.StatusOK)
	pages := decodeV33[[]struct {
		Number   int
		FileName string
	}](t, rec)
	if len(pages) != 50 || pages[0].Number != 1 || pages[49].FileName != "050.jpg" || rec.Body.Len() > 16<<10 {
		t.Fatalf("unexpected pages list: %d items, %d JSON bytes", len(pages), rec.Body.Len())
	}
	cold := f.counts.snapshot()
	if cold.open != 1 || cold.readAt < 1 || cold.readAt > 8 || cold.ranges < 1 || cold.ranges > 3 ||
		cold.rangeBytes > 3*perfRangeBlock || cold.rangeBytes >= int64(len(hd))/4 || cold.wholeGET != 0 || cold.otherHTTP != 0 {
		t.Fatalf("cold page index exceeded I/O budget: %+v, archive bytes=%d", cold, len(hd))
	}
	t.Logf("cold remote pages SQL=%d Open=%d ReadAt=%d Range=%d rangeBytes=%d wholeGET=%d elapsed=%s",
		queries, cold.open, cold.readAt, cold.ranges, cold.rangeBytes, cold.wholeGET, time.Since(started))

	// Use page two to avoid the page-one thumbnail writer while measuring.
	started = time.Now()
	raw, rawSQL := f.perfRequest(t, "owner", path+"/2/raw", http.StatusOK)
	afterRaw := f.counts.snapshot()
	compact, compactSQL := f.perfRequest(t, "owner", path+"/2", http.StatusOK)
	rawDim, rawErr := jpeg.DecodeConfig(bytes.NewReader(raw.Body.Bytes()))
	compactDim, compactErr := jpeg.DecodeConfig(bytes.NewReader(compact.Body.Bytes()))
	if rawErr != nil || compactErr != nil || rawDim.Width <= 1280 || compactDim.Width != 1280 ||
		compact.Body.Len()*2 >= raw.Body.Len() || !bytes.Equal(raw.Body.Bytes(), original) ||
		raw.Header().Get("X-FK115-Low-Bandwidth") != "" || compact.Header().Get("X-FK115-Low-Bandwidth") != "1" ||
		raw.Header().Get("Cache-Control") != "private, no-store" || compact.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("page variants: raw=%dpx/%dB compact=%dpx/%dB headers=%v errors=%v/%v",
			rawDim.Width, raw.Body.Len(), compactDim.Width, compact.Body.Len(), compact.Header(), rawErr, compactErr)
	}
	after := f.counts.snapshot()
	if after.wholeGET != 0 || after.otherHTTP != 0 {
		t.Fatalf("page image requested an unexpected WebDAV operation: %+v", after)
	}
	t.Logf("remote page variants SQL=%d/%d Range=%d/%d raw=%dpx/%dB low-bandwidth=%dpx/%dB elapsed=%s",
		rawSQL, compactSQL, afterRaw.ranges-cold.ranges, after.ranges-afterRaw.ranges, rawDim.Width, raw.Body.Len(), compactDim.Width, compact.Body.Len(), time.Since(started))

	started = time.Now()
	_, localSQL := f.perfRequest(t, "owner", "/api/v1/books/volume-001/pages", http.StatusOK)
	local := f.counts.snapshot()
	if local.open <= after.open || local.readAt <= after.readAt || local.ranges != after.ranges {
		t.Fatalf("local positive control did not exercise Open and ReadAt: before=%+v after=%+v", after, local)
	}
	t.Logf("local pages SQL=%d Open=%d ReadAt=%d Range=%d elapsed=%s",
		localSQL, local.open-after.open, local.readAt-after.readAt, local.ranges-after.ranges, time.Since(started))
}

// The two version queries live in the HTTP handler. Trace that route to
// explain its exact SQL with the request's bindings in both planner states.
func (f perfHTTPFixture) checkPerfVersionsPlans(t *testing.T) {
	// SQLite caches statistics per connection. Retain a single traced
	// connection for ANALYZE, the measured route and both EXPLAIN calls.
	f.store.DB().SetMaxOpenConns(1)
	f.store.DB().SetMaxIdleConns(1)
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			f.exec(t, "ANALYZE")
		}
		var stats int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='sqlite_stat1'").Scan(&stats); err != nil || (stats > 0) != analyzed {
			t.Fatalf("planner statistics present=%v, want %v, error %v", stats > 0, analyzed, err)
		}
		trace := &perfSQLTrace{captureVersions: true}
		func() {
			perfSQLTraceState.Store(trace)
			defer perfSQLTraceState.Store(nil)
			f.request(t, "owner", http.MethodGet, "/admin/api/bookshelf/series/work/versions", "", http.StatusOK)
		}()
		if len(trace.versions) != 2 {
			t.Fatalf("version handler executed %d version queries, want 2", len(trace.versions))
		}
		for i, statement := range trace.versions {
			plan := perfHTTPExplain(t, f.store, statement.sql)
			required := []string{"(bgm_subject_id=?)", "SEARCH s USING INDEX sqlite_autoindex_series_1 (id=?)"}
			if i == 1 {
				required = []string{"(series_id=?)", "(user_id=? AND book_id=?)"}
			}
			for _, detail := range required {
				if !strings.Contains(plan, detail) {
					t.Errorf("%s analyzed=%t missing %q\nSQL: %s\nplan:\n%s", statement.source, analyzed, detail, statement.sql, plan)
				}
			}
			for _, step := range strings.Split(plan, "\n") {
				if strings.HasPrefix(step, "SCAN b") || strings.HasPrefix(step, "SCAN gm") ||
					strings.HasPrefix(step, "SCAN p") || strings.HasPrefix(step, "SCAN s ") || step == "SCAN s" {
					t.Errorf("%s analyzed=%t unexpected scan\nSQL: %s\nplan:\n%s", statement.source, analyzed, statement.sql, plan)
					break
				}
			}
		}
		t.Logf("versions analyzed=%t SQL=%d, explained both version queries", analyzed, trace.count.Load())
	}
}

func perfHTTPExplain(t *testing.T, store *database.Store, query string) string {
	t.Helper()
	rows, err := store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}
