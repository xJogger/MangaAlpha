package perfbench

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestFixture(t *testing.T) {
	dir := t.TempDir()
	out, cacheDir := filepath.Join(dir, "fixture"), filepath.Join(dir, "cache")
	var ranges atomic.Int64
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "perfdav" || pass != "perfdavpass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/dav/"+cbzName {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Range") != "" {
			ranges.Add(1)
		}
		http.ServeFile(w, r, filepath.Join(out, "archives", cbzName))
	}))
	defer dav.Close()
	options := Options{Scale: "smoke", Seed: DefaultSeed, OutDir: out, CacheDir: cacheDir, WebDAVURL: dav.URL + "/dav"}
	m, err := Generate(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	if m.Counts.Libraries != 6 || m.Counts.VisibleSeries != 241 || m.Counts.Books != 2401 ||
		m.Counts.DupBgmGroups != 40 || m.Counts.Series <= m.Counts.VisibleSeries {
		t.Fatalf("unexpected counts: %+v", m.Counts)
	}
	if ranges.Load() != 0 {
		t.Fatal("fixture generation contacted its storage source")
	}
	onDisk, err := readManifest(out)
	if err != nil || m != onDisk {
		t.Fatalf("read slots.json: %v, equality %t", err, m == onDisk)
	}
	t.Run("database", func(t *testing.T) { checkDatabase(t, out, m) })
	t.Run("bangumi-archive", func(t *testing.T) { checkBangumi(t, out, m) })
	t.Run("archives", func(t *testing.T) { checkArchiveFiles(t, out) })
	t.Run("admin-cold-resets", func(t *testing.T) { checkAdminColdResets(t, out, m) })
	t.Run("slots-over-real-http", func(t *testing.T) {
		checkHTTPSlots(t, out, m, ranges.Load)
		if ranges.Load() == 0 {
			t.Fatal("mock WebDAV received no Range reads")
		}
	})
	t.Run("reuse-and-analyze", func(t *testing.T) { checkCache(t, dir, options) })
}

func checkDatabase(t *testing.T, dir string, m Manifest) {
	t.Helper()
	db, err := sqlOpenFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := scalar[string](t, db, "PRAGMA integrity_check"); got != "ok" {
		t.Fatalf("integrity_check = %s", got)
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key check reported violations")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if got := scalar[string](t, db, "PRAGMA journal_mode"); got != "wal" {
		t.Fatalf("journal_mode = %s", got)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM sqlite_schema WHERE name='sqlite_stat1'"); (n != 0) != m.Analyze {
		t.Fatalf("sqlite_stat1 presence = %d, analyze = %t", n, m.Analyze)
	}
	checkPerformanceRows(t, db, m)
	if n := scalar[int](t, db, "SELECT count(*) FROM search_fts_dirty"); n != 0 {
		t.Fatalf("%d unindexed FTS rows", n)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM books_search_fts"); n != m.Counts.Books {
		t.Fatalf("indexed %d books of %d", n, m.Counts.Books)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM series_search_fts"); n != m.Counts.Series {
		t.Fatalf("indexed %d series of %d", n, m.Counts.Series)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM union_book_sources WHERE union_book_id=?", m.Slots.UnionBookID); n != 2 {
		t.Fatalf("union overlay has %d replicas", n)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM series WHERE one_shot=1 AND (books_count<>1 OR relative_path NOT LIKE '_oneshots/%')"); n != 0 {
		t.Fatalf("found %d malformed one-shots", n)
	}
	for _, wanted := range []struct {
		library string
		flag    int
	}{{secondLibrary, 0}, {vaultLibrary, 1}, {unionLibrary, 1}} {
		if n := scalar[int](t, db, "SELECT is_nsfw FROM series_metadata WHERE series_id=?", catalogSeriesID(8, wanted.library)); n != wanted.flag {
			t.Errorf("NSFW inheritance for %s = %d, want %d", wanted.library, n, wanted.flag)
		}
	}
	if n := scalar[int](t, db, "SELECT count(DISTINCT user_id) FROM book_read_progress WHERE completed=0"); n != 2 {
		t.Fatalf("fixture has %d users with active progress", n)
	}
}

func checkPerformanceRows(t *testing.T, db *sql.DB, m Manifest) {
	t.Helper()
	spec := scales[m.Scale]
	if got := scalar[int](t, db, "PRAGMA page_size"); got != 4096 {
		t.Fatalf("fixture has %d-byte pages, want 4096", got)
	}
	if got := scalar[int](t, db, `SELECT count(*) FROM zip_indexes z JOIN books b ON b.id=z.book_id
WHERE b.library_id IN (?,?,?) AND z.page_count=48 AND z.index_duration_ns>0
AND length(CAST(z.index_json AS BLOB)) BETWEEN 16000 AND 17000 AND json_array_length(z.index_json)=48`,
		mainLibrary, secondLibrary, vaultLibrary); got != spec.zipIndexes {
		t.Fatalf("physical archive indexes = %d, want %d", got, spec.zipIndexes)
	}
	if got := scalar[int](t, db, `SELECT count(*) FROM (
 SELECT count(*) AS pages FROM dbstat WHERE name='zip_indexes' AND pagetype='overflow'
 GROUP BY substr(path,1,instr(path,'+')-1) HAVING pages BETWEEN 3 AND 4
)`); got != spec.zipIndexes {
		t.Fatalf("archive indexes with 3–4 overflow pages = %d, want %d", got, spec.zipIndexes)
	}
	wantUnion := scalar[int](t, db, `SELECT count(DISTINCT u.union_book_id)
FROM zip_indexes z JOIN union_book_sources u ON u.source_book_id=z.book_id
JOIN books b ON b.id=u.union_book_id AND b.size=u.source_size`)
	gotUnion := scalar[int](t, db, `SELECT count(*) FROM zip_indexes z JOIN books b ON b.id=z.book_id
WHERE b.library_id=? AND z.index_json='[]' AND z.page_count=48 AND z.index_duration_ns>0`, unionLibrary)
	total := scalar[int](t, db, "SELECT count(*) FROM zip_indexes")
	if wantUnion == 0 || gotUnion != wantUnion || total != spec.zipIndexes+wantUnion {
		t.Fatalf("archive indexes = %d total, %d matching union rows of %d", total, gotUnion, wantUnion)
	}
	if got := scalar[int](t, db, `SELECT count(*) FROM book_download_stats
WHERE bytes>0 AND duration_ns>0 AND samples>0`); got != spec.downloads {
		t.Fatalf("download stats = %d, want %d", got, spec.downloads)
	}
	if got := scalar[int](t, db, `SELECT count(*) FROM cache_entries
WHERE cache_type IN (?,?,?) AND size>0 AND path LIKE cache_type||'/perfseed/%.cache'`,
		cache.TypeRange, cache.TypePage, cache.TypePDFPage); got != spec.cacheEntries {
		t.Fatalf("cache entries = %d, want %d", got, spec.cacheEntries)
	}
	if got := scalar[int](t, db, "SELECT count(DISTINCT cache_type) FROM cache_entries"); got != 3 {
		t.Fatalf("cache types = %d, want 3", got)
	}
	s := m.Slots
	for _, id := range []string{s.SyntheticCBZBookID, s.SyntheticPDFBookID, s.SyntheticEncBookID, s.SyntheticWebDAVCBZBookID} {
		if got := scalar[int](t, db, `SELECT (SELECT count(*) FROM zip_indexes WHERE book_id=?1)
+ (SELECT count(*) FROM cache_entries WHERE cache_key LIKE ?1||':%')`, id); got != 0 {
			t.Fatalf("reading slot %q has %d seeded cache entries", id, got)
		}
	}
}

func checkBangumi(t *testing.T, dir string, m Manifest) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(bangumiPath(dir), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	subjects := scales[m.Scale].bangumiSubjects
	if n := scalar[int](t, db, "SELECT count(*) FROM bgm_terms"); n != subjects {
		t.Fatalf("Bangumi terms = %d, want %d", n, subjects)
	}
	if n := scalar[int](t, db, "SELECT count(*) FROM meta WHERE key LIKE '%count%'"); n != 0 {
		t.Fatalf("Bangumi has %d cached counts, want the legacy load path", n)
	}
	index, err := bangumi.NewArchiveIndex(filepath.Dir(bangumiPath(dir)), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	status := index.Status()
	if !status.Ready || status.NeedsTankobonReimport || status.SubjectCount != int64(subjects) || status.TankobonRelationCount != subjects/2 {
		t.Fatalf("Bangumi archive status = %+v", status)
	}
}

func checkArchiveFiles(t *testing.T, dir string) {
	t.Helper()
	z, err := zip.OpenReader(filepath.Join(dir, "archives", cbzName))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 51 {
		t.Fatalf("CBZ contains %d entries", len(z.File))
	}
	for _, file := range z.File[:50] {
		page, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(page)
		page.Close()
		if err != nil || cfg.Width != 1600 || cfg.Height != 2200 {
			t.Fatalf("%s: JPEG dimensions %dx%d, %v", file.Name, cfg.Width, cfg.Height, err)
		}
	}
	info, err := z.Open("ComicInfo.xml")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(info)
	info.Close()
	if err != nil || !bytes.Contains(raw, []byte("<PageCount>50</PageCount>")) {
		t.Fatalf("invalid ComicInfo.xml: %v", err)
	}
	enc, err := zip.OpenReader(filepath.Join(dir, "archives", encName))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if len(enc.File) != 12 {
		t.Fatalf("encrypted CBZ has %d entries", len(enc.File))
	}
	for _, file := range enc.File {
		if file.Flags&1 == 0 || file.Method != zip.Store || file.CompressedSize64 != file.UncompressedSize64+12 {
			t.Fatalf("%s is not a stored ZipCrypto member", file.Name)
		}
	}
}

func checkHTTPSlots(t *testing.T, dir string, m Manifest, rangeCount func() int64) {
	t.Helper()
	b, closeServer, err := openBenchServer(t.Context(), dir, m)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()
	get := func(path string) []byte {
		t.Helper()
		return getFixture(t, b, path, false, http.StatusOK)
	}
	s := m.Slots
	checkAdminHTTPCases(t, b, s)
	indexCount := scalar[int](t, b.store.DB(), "SELECT count(*) FROM zip_indexes")
	for _, id := range []string{s.FirstBookID, s.UnionBookID} {
		book, err := b.store.BookByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if version := scalar[string](t, b.store.DB(), "SELECT version FROM zip_indexes WHERE book_id=?", id); version != archive.BookVersion(book) {
			t.Fatalf("seeded archive index does not match book version for %s", id)
		}
	}
	var libraries []struct {
		ID string `json:"id"`
	}
	decodeFixture(t, get("/api/v1/libraries"), &libraries)
	gotLibs := map[string]bool{}
	for _, lib := range libraries {
		gotLibs[lib.ID] = true
	}
	for _, id := range []string{s.MainLibraryID, s.UnionLibraryID, s.SyntheticLocalLibraryID, s.SyntheticWebDAVLibraryID} {
		if !gotLibs[id] {
			t.Errorf("slot library %s missing from API", id)
		}
		get("/libraries/" + id)
	}
	if gotLibs[secondLibrary] || gotLibs[vaultLibrary] {
		t.Fatal("physical union member visible on shelf")
	}
	for _, id := range []string{s.BigSeriesID, s.MonsterSeriesID, s.MedianSeriesID, s.OneshotSeriesID, s.DupBgmSeriesID, s.UnionSeriesID,
		s.SyntheticCBZSeriesID, s.SyntheticPDFSeriesID, s.SyntheticEncSeriesID, s.SyntheticWebDAVCBZSeriesID} {
		get("/api/v1/series/" + id)
		get("/admin/api/series/" + id + "/detail?booksLimit=60&includeMaint=0")
	}
	for _, id := range []string{s.FirstBookID, s.MidBookID, s.LastBookID, s.UnionBookID, s.SyntheticCBZBookID, s.SyntheticPDFBookID, s.SyntheticEncBookID, s.SyntheticWebDAVCBZBookID} {
		get("/api/v1/books/" + id)
		get("/admin/api/books/" + id + "/detail")
	}
	var versions struct {
		Versions []struct {
			ID string `json:"id"`
		}
	}
	decodeFixture(t, get("/admin/api/bookshelf/series/"+s.DupBgmSeriesID+"/versions"), &versions)
	if len(versions.Versions) != 2 {
		t.Fatalf("duplicate slot returned %d versions", len(versions.Versions))
	}
	for _, c := range httpCases(s) {
		if c.scenario != "library" || c.name == "home" || c.name == "libraries" {
			continue
		}
		body := getFixture(t, b, c.paths[0], c.reader, http.StatusOK)
		var page struct {
			Content []struct {
				ID string `json:"id"`
			}
			Total int `json:"totalElements"`
		}
		decodeFixture(t, body, &page)
		if len(page.Content) == 0 {
			t.Errorf("%s returned no content", c.name)
		}
		if c.name == "all" && page.Total != m.Counts.VisibleSeries {
			t.Errorf("API visible series = %d, fixture = %d", page.Total, m.Counts.VisibleSeries)
		}
		if c.name == "merged" && page.Total != m.Counts.VisibleSeries-m.Counts.DupBgmGroups {
			t.Errorf("merged shelf returned %d entries for %d series and %d duplicate groups", page.Total, m.Counts.VisibleSeries, m.Counts.DupBgmGroups)
		}
		if strings.HasPrefix(c.name, "fts-") && (len(page.Content) != 1 || page.Content[0].ID != s.BigSeriesID) {
			t.Errorf("%s did not retrieve anchor series", c.name)
		}
	}
	getFixture(t, b, "/api/v1/books/"+s.SyntheticCBZBookID, true, http.StatusNotFound)
	getFixture(t, b, "/api/v1/books/"+s.UnionBookID, true, http.StatusOK)
	// All book and series detail calls above must leave archive bytes untouched.
	if n := scalar[int](t, b.store.DB(), "SELECT count(*) FROM zip_indexes"); n != indexCount {
		t.Fatalf("browsing changed the archive index count from %d to %d", indexCount, n)
	}
	if n := rangeCount(); n != 0 {
		t.Fatalf("browsing made %d WebDAV Range requests", n)
	}
	for _, item := range []struct {
		id    string
		count int
	}{
		{s.SyntheticCBZBookID, 50}, {s.SyntheticPDFBookID, 12}, {s.SyntheticEncBookID, 12}, {s.SyntheticWebDAVCBZBookID, 50},
	} {
		path := "/api/v1/books/" + item.id + "/pages"
		var pages []json.RawMessage
		decodeFixture(t, get(path), &pages)
		if len(pages) != item.count {
			t.Fatalf("%s lists %d pages, want %d", item.id, len(pages), item.count)
		}
		first := get(path + "/1/raw")
		last := get(path + "/" + strconv.Itoa(item.count) + "/raw")
		jpegConfig(t, first)
		jpegConfig(t, last)
		if item.id == s.SyntheticPDFBookID {
			embedded, err := drawPage(m.Seed+1, 0, 640, 880)
			if err != nil || !bytes.Equal(first, embedded) {
				t.Fatal("the scan-only PDF page did not return its embedded JPEG")
			}
			scan, err := drawPage(m.Seed+1, item.count-1, 640, 880)
			if err != nil || bytes.Equal(last, scan) {
				t.Fatal("the text-overlay PDF page did not use the render path")
			}
		}
	}
	path := "/api/v1/books/" + s.SyntheticCBZBookID + "/pages/1"
	original := get(path + "/raw")
	cfg := jpegConfig(t, original)
	if cfg.Width != 1600 || cfg.Height != 2200 {
		t.Fatalf("raw dimensions = %dx%d", cfg.Width, cfg.Height)
	}
	res, err := b.request(t.Context(), path+"?low_bw=1", false)
	if err != nil {
		t.Fatal(err)
	}
	light, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || res.Header.Get("X-FK115-Low-Bandwidth") != "1" || len(light) >= len(original) {
		t.Fatalf("low-bandwidth response: HTTP %d, %d vs %d bytes, %v", res.StatusCode, len(light), len(original), err)
	}
	if cfg := jpegConfig(t, light); cfg.Width != 1280 {
		t.Fatalf("low-bandwidth width = %d", cfg.Width)
	}
}

func getFixture(t *testing.T, b *benchServer, path string, reader bool, status int) []byte {
	t.Helper()
	res, err := b.request(t.Context(), path, reader)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("GET %s: HTTP %d, want %d: %.256s", path, res.StatusCode, status, body)
	}
	return body
}

func decodeFixture(t *testing.T, body []byte, value any) {
	t.Helper()
	if err := json.Unmarshal(body, value); err != nil {
		t.Fatal(err)
	}
}

func scalar[T any](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var value T
	if err := db.QueryRowContext(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func digest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(body)
}

func checkCache(t *testing.T, dir string, options Options) {
	t.Helper()
	entries, err := os.ReadDir(options.CacheDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("cache entries = %d, %v", len(entries), err)
	}
	cacheDB := dbPath(filepath.Join(options.CacheDir, entries[0].Name()))
	before := digest(t, cacheDB)
	fromCache := options
	fromCache.OutDir, fromCache.WebDAVURL = filepath.Join(dir, "reuse"), ""
	a, err := Generate(t.Context(), fromCache)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slots.SyntheticWebDAVLibraryID != "" || a.Counts.Libraries != 5 || digest(t, cacheDB) != before {
		t.Fatal("cache entry was mutated or retained the mock WebDAV library")
	}
	db, err := sqlOpenFixture(fromCache.OutDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := scalar[string](t, db, "SELECT root_path FROM libraries WHERE id=?", localLibrary); got != filepath.Join(fromCache.OutDir, "archives") {
		t.Errorf("cached copy has incorrect local root %q", got)
	}
	db.Close()

	fresh := fromCache
	fresh.CacheDir, fresh.OutDir = "", filepath.Join(dir, "fresh")
	b, err := Generate(t.Context(), fresh)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("fresh and cached slots differ")
	}
	for _, file := range []string{cbzName, pdfName, encName} {
		if digest(t, filepath.Join(fresh.OutDir, "archives", file)) != digest(t, filepath.Join(fromCache.OutDir, "archives", file)) {
			t.Errorf("%s differs for the same seed", file)
		}
	}
	if !reflect.DeepEqual(catalogSignature(t, fresh.OutDir), catalogSignature(t, fromCache.OutDir)) {
		t.Fatal("independently generated catalog data differs")
	}
	if digest(t, bangumiPath(fresh.OutDir)) != digest(t, bangumiPath(fromCache.OutDir)) {
		t.Fatal("Bangumi archive differs for the same seed")
	}

	analyzed := fromCache
	analyzed.Analyze, analyzed.OutDir = true, filepath.Join(dir, "analyzed")
	c, err := Generate(t.Context(), analyzed)
	if err != nil {
		t.Fatal(err)
	}
	checkDatabase(t, analyzed.OutDir, c)
	if err := withBenchCopy(t.Context(), analyzed.OutDir, c, false, func(b *benchServer) error {
		if got := scalar[int](t, b.store.DB(), "SELECT count(*) FROM sqlite_schema WHERE name='sqlite_stat1'"); got != 0 {
			t.Error("old-planner benchmark copy still has sqlite_stat1")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(options.CacheDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("cache should have separate planner states: %d, %v", len(entries), err)
	}
}

func catalogSignature(t *testing.T, dir string) []string {
	t.Helper()
	db, err := sqlOpenFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT s.id||':'||s.name||':'||s.books_count||':'||coalesce(m.tags_json,'') FROM series s LEFT JOIN series_metadata m ON m.series_id=s.id ORDER BY s.id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var snapshot []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		snapshot = append(snapshot, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestPlanScales(t *testing.T) {
	for name, spec := range scales {
		t.Run(name, func(t *testing.T) {
			for _, seed := range []int64{0, -1, DefaultSeed} {
				plan := planCatalog(spec, seed)
				visible, books := 3, 3
				for _, s := range plan {
					if !s.nsfw {
						visible++
					}
					books += s.volumes * s.layers
					if s.replica {
						books += min(s.volumes, 3)
					}
				}
				if visible != spec.visible || books != spec.books || plan[0].volumes != spec.big || plan[1].volumes != spec.monster {
					t.Fatalf("seed %d: %d series, %d books, fixed series %d/%d", seed, visible, books, plan[0].volumes, plan[1].volumes)
				}
			}
		})
	}
}

func jpegConfig(t *testing.T, body []byte) image.Config {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("response is not a JPEG: %v", err)
	}
	return cfg
}
