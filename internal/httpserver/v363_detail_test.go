package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func TestV363StaticUIConditionalRequests(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	for _, path := range []string{"/", "/ui/app.js", "/ui/app.css", "/ui/mangaalpha-icon.png", "/ui/codename-subset.woff2"} {
		t.Run(path, func(t *testing.T) {
			get := func(encoding, etag string, status int) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.SetBasicAuth("owner", v33TestPassword)
				req.Header.Set("Accept-Encoding", encoding)
				req.Header.Set("If-None-Match", etag)
				return f.serve(t, req, status)
			}
			wantCache := "no-cache"
			if path == "/" {
				wantCache = "private, no-cache"
			}
			plain := get("", "", http.StatusOK)
			sum := sha256.Sum256(plain.Body.Bytes())
			etag := fmt.Sprintf(`"sha256-%x"`, sum[:8])
			if plain.Header().Get("ETag") != etag || plain.Header().Get("Cache-Control") != wantCache {
				t.Fatalf("uncompressed headers = %v", plain.Header())
			}
			for _, encoding := range []string{"", "gzip"} {
				first := get(encoding, "", http.StatusOK)
				if encoding == "gzip" && (path == "/" || strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".css")) {
					if first.Header().Get("Content-Encoding") != "gzip" || first.Header().Get("ETag") != "W/"+etag {
						t.Fatalf("compressed headers = %v", first.Header())
					}
				}
				match := `"unrelated", W/` + strings.TrimSuffix(etag, `"`) + `-gzip"`
				hit := get(encoding, match, http.StatusNotModified)
				if hit.Body.Len() != 0 || hit.Header().Get("ETag") != first.Header().Get("ETag") ||
					hit.Header().Get("Cache-Control") != wantCache || hit.Header().Get("Vary") != "Accept-Encoding" {
					t.Fatalf("conditional response has %d bytes and headers %v", hit.Body.Len(), hit.Header())
				}
			}
		})
	}
}

func TestVersionedShelfAssetsAndReaderEntry(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	get := func(path, etag string, status int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("owner", v33TestPassword)
		req.Header.Set("If-None-Match", etag)
		return f.serve(t, req, status)
	}
	home := get("/", "", http.StatusOK).Body.String()
	for _, name := range []string{"app.js", "app.css"} {
		path := "/ui/" + name
		unversioned := get(path, "", http.StatusOK)
		sum := sha256.Sum256(unversioned.Body.Bytes())
		versioned := fmt.Sprintf("%s?v=%x", path, sum[:6])
		if !strings.Contains(home, versioned+`"`) {
			t.Errorf("served HTML missing %s", versioned)
		}
		valid := get(versioned, "", http.StatusOK)
		if !bytes.Equal(valid.Body.Bytes(), unversioned.Body.Bytes()) || valid.Header().Get("Cache-Control") != immutableStaticCache {
			t.Errorf("%s did not serve the current immutable asset", versioned)
		}
		stale := get(path+"?v=stale", unversioned.Header().Get("ETag"), http.StatusNotModified)
		if stale.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("stale asset cache policy: %v", stale.Header())
		}
	}
	if readerHTML.data == nil {
		t.Log("reader HTML check requires the compiled bundle")
		return
	}
	for _, path := range []string{"/reader/settings/reader", "/reader/index.html"} {
		first := get(path, "", http.StatusOK)
		etag := first.Header().Get("ETag")
		if etag == "" || first.Header().Get("Cache-Control") != "private, no-cache" {
			t.Fatalf("reader entry %s headers = %v", path, first.Header())
		}
		cached := get(path, etag, http.StatusNotModified)
		if cached.Body.Len() != 0 || cached.Header().Get("ETag") != etag {
			t.Errorf("reader entry %s conditional response = %d bytes, %v", path, cached.Body.Len(), cached.Header())
		}
	}
}

func TestV363ThumbnailCachingAndImportedCover(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "volume", false)
	f.exec(t, `UPDATE series SET one_shot=1, books_count=1 WHERE id='series';
INSERT INTO series_metadata(series_id,updated_at) VALUES('series','2026-01-01T00:00:00Z')`)
	f.user(t, "blocked", false)
	reader := f.user(t, "reader", true, "catalog")
	ctx := t.Context()
	request := func(user, path, etag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth(user, v33TestPassword)
		req.Header.Set("If-None-Match", etag)
		return f.serve(t, req, status)
	}
	seriesPath := "/api/v1/series/series/thumbnail"
	bookPath := "/api/v1/books/volume/thumbnail"
	scoped := "?u=" + reader.ID + "&v=1"
	for _, path := range []string{seriesPath, bookPath} {
		missing := request("reader", path+scoped, "*", http.StatusNotFound)
		if missing.Header().Get("Cache-Control") != "private, no-store" || missing.Header().Get("ETag") != "" ||
			missing.Header().Get("X-FK115-Cover-Status") != "missing" {
			t.Fatalf("missing cover headers = %v", missing.Header())
		}
		rec := request("reader", path+scoped+"&placeholder=1", "*", http.StatusOK)
		if rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("ETag") != "" ||
			rec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("placeholder headers = %v", rec.Header())
		}
	}

	var raw bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 1300, 900))
	for i := range img.Pix {
		img.Pix[i] = byte(i*i + i/521)
	}
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(f.dir, "imported-covers")
	ref := fmt.Sprintf("%x.png", sha256.Sum256(raw.Bytes()))
	original, _ := importedcover.Path(root, ref)
	if err := os.MkdirAll(filepath.Dir(original), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{{
		SeriesID: "series", SourceID: database.CoverCandidateSourceManual, CoverKind: database.CoverKindImportedFile, CoverRef: ref, NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.thumbs.SaveBookCustomCover(ctx, "volume", raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{seriesPath, bookPath} {
		var bareETag string
		for _, tc := range []struct{ query, cache string }{
			{"", "private, no-cache"},
			{scoped, "private, max-age=86400, must-revalidate"},
			{"?u=" + reader.ID, "private, no-cache"},
		} {
			first := request("reader", path+tc.query, "", http.StatusOK)
			etag := first.Header().Get("ETag")
			if tc.query == "" {
				bareETag = etag
			}
			if etag == "" || first.Header().Get("Cache-Control") != tc.cache ||
				!strings.Contains(first.Header().Get("Vary"), "Cookie, Authorization") ||
				!strings.Contains(first.Header().Get("Vary"), "X-API-Key") {
				t.Fatalf("%s headers = %v", path+tc.query, first.Header())
			}
			hit := request("reader", path+tc.query, etag, http.StatusNotModified)
			if hit.Header().Get("ETag") != etag || hit.Header().Get("Cache-Control") != tc.cache ||
				hit.Header().Get("Vary") != first.Header().Get("Vary") || hit.Body.Len() != 0 {
				t.Fatalf("%s conditional headers = %v", path+tc.query, hit.Header())
			}
		}
		mismatch := request("owner", path+scoped, bareETag, http.StatusOK)
		if mismatch.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("mismatched account headers = %v", mismatch.Header())
		}
		request("blocked", path+scoped, bareETag, http.StatusNotFound)
	}

	// Chrome 160+ forces network revalidation when Vary names Authorization.
	// Verify Cookie-authenticated cover requests omit Authorization from Vary
	// while keeping Cookie/X-Auth-Token/X-API-Key/X-FK115-User-Id.
	rawSession, _, err := f.store.CreateSessionForUser(ctx, reader.ID, reader.Username, true, "Test Browser")
	if err != nil {
		t.Fatalf("CreateSessionForUser: %v", err)
	}
	for _, path := range []string{seriesPath + scoped, bookPath + scoped} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawSession})
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cookie cover %s status=%d want 200", path, rec.Code)
		}
		vary := rec.Header().Get("Vary")
		if strings.Contains(vary, "Authorization") {
			t.Fatalf("cookie cover %s Vary unexpectedly included Authorization: %q", path, vary)
		}
		for _, want := range []string{"Cookie", "X-Auth-Token", "X-API-Key", "X-FK115-User-Id"} {
			if !strings.Contains(vary, want) {
				t.Fatalf("cookie cover %s Vary missing %s: %q", path, want, vary)
			}
		}
	}

	cover := request("reader", seriesPath, "", http.StatusOK)
	derivedDir := filepath.Join(f.dir, "derived", fmt.Sprintf("e%d", f.thumbs.ActiveCoverPresetEpoch()), "imported")
	derivedEntries, err := os.ReadDir(derivedDir)
	if err != nil || len(derivedEntries) != 1 {
		t.Fatalf("expected 1 derived imported cover in %s, got entries=%d err=%v", derivedDir, len(derivedEntries), err)
	}
	derived, err := os.ReadFile(filepath.Join(derivedDir, derivedEntries[0].Name()))
	cfg, kind, decodeErr := image.DecodeConfig(bytes.NewReader(cover.Body.Bytes()))
	if err != nil || decodeErr != nil || kind != "jpeg" || cfg.Width != 600 || cfg.Height > 600 ||
		!bytes.Equal(derived, cover.Body.Bytes()) || len(derived) >= raw.Len() {
		t.Fatalf("imported thumbnail = %s %dx%d, cache error %v, decode error %v", kind, cfg.Width, cfg.Height, err, decodeErr)
	}
	if onDisk, err := os.ReadFile(original); err != nil || !bytes.Equal(onDisk, raw.Bytes()) {
		t.Fatal("original imported cover changed")
	}

	if _, err := f.store.SetUserShowNSFW(ctx, reader.ID, true); err != nil {
		t.Fatal(err)
	}
	enabled := request("reader", seriesPath+scoped, cover.Header().Get("ETag"), http.StatusOK)
	if enabled.Header().Get("ETag") == cover.Header().Get("ETag") ||
		enabled.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("NSFW mode headers = %v", enabled.Header())
	}
	f.exec(t, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('series',1,'2026-01-01T00:00:00Z')
		ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1`)
	if _, err := f.store.SetUserShowNSFW(ctx, reader.ID, false); err != nil {
		t.Fatal(err)
	}
	request("reader", seriesPath+scoped, enabled.Header().Get("ETag"), http.StatusNotFound)
	request("reader", bookPath+scoped, enabled.Header().Get("ETag"), http.StatusNotFound)
}

func TestKomgaThumbnailWarmingOptIn(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "volume", false)
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("owner", v33TestPassword)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}
	assertMissing := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "private, no-store" ||
			rec.Body.Len() != 0 || rec.Header().Get("Retry-After") != "" ||
			rec.Header().Get("X-FK115-Cover-Status") != "missing" {
			t.Errorf("missing cover response: status=%d headers=%v bytes=%d", rec.Code, rec.Header(), rec.Body.Len())
		}
	}
	assertPlaceholder := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" ||
			rec.Header().Get("Cache-Control") != "private, no-store" || rec.Body.Len() == 0 ||
			rec.Header().Get("Retry-After") != "" || rec.Header().Get("X-FK115-Cover-Status") != "" {
			t.Errorf("placeholder response: status=%d headers=%v bytes=%d", rec.Code, rec.Header(), rec.Body.Len())
		}
	}
	paths := []string{"/api/v1/series/series/thumbnail", "/api/v1/books/volume/thumbnail"}
	for _, path := range paths {
		assertMissing(request(path + "?defer=1"))
		assertPlaceholder(request(path + "?defer=1&placeholder=1"))
	}
	f.exec(t, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('series',42,'bangumi',CURRENT_TIMESTAMP);
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source,updated_at)
VALUES('volume',43,'bangumi',CURRENT_TIMESTAMP)`)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	raw := makeTestPNGBytes(t, 20, 40, 190)
	f.thumbs.SetBangumiCoverFetcher(func(ctx context.Context, _ string, _ int64) ([]byte, error) {
		select {
		case <-release:
			return raw, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	type response struct {
		path string
		rec  *httptest.ResponseRecorder
	}
	responses := make(chan response, len(paths)*3)
	for _, path := range paths {
		go func() { responses <- response{path, request(path + "?defer=1")} }()
		go func() { responses <- response{path, request(path + "?defer=1&placeholder=0")} }()
		go func() { responses <- response{path, request(path)} }()
	}
	for range cap(responses) {
		got := <-responses
		rec := got.rec
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "private, no-store" ||
			rec.Header().Get("Retry-After") != "2" || rec.Header().Get("X-FK115-Cover-Status") != "warming" ||
			rec.Body.Len() != 0 {
			t.Errorf("%s warming response: status=%d headers=%v bytes=%d", got.path, rec.Code, rec.Header(), rec.Body.Len())
		}
	}
	close(release)
	for _, path := range paths {
		var rec *httptest.ResponseRecorder
		deadline := time.Now().Add(10 * time.Second)
		for {
			rec = request(path + "?defer=1&placeholder=0&_r=1")
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("X-FK115-Cover-Status") != "warming" || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Body.Len() == 0 {
			t.Errorf("%s warmed response: status=%d headers=%v bytes=%d", path, rec.Code, rec.Header(), rec.Body.Len())
		}
	}
}

func TestKomgaThumbnailWithoutPlaceholderKeepsColdArchivesUnindexed(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "volume", true)
	ctx := t.Context()
	collection, err := f.store.CreateCollection(ctx, "Favorites", true, []string{"series"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.store.CreateReadList(ctx, "Queue", "", true, []string{"volume"})
	if err != nil {
		t.Fatal(err)
	}
	emptyCollection, err := f.store.CreateCollection(ctx, "Empty favorites", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	emptyList, err := f.store.CreateReadList(ctx, "Empty queue", "", true, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"series/series", "books/volume", "collections/" + collection.ID, "readlists/" + list.ID,
		"collections/" + emptyCollection.ID, "readlists/" + emptyList.ID,
	} {
		t.Run(path, func(t *testing.T) {
			url := "/api/v1/" + path + "/thumbnail"
			for _, u := range []string{url, url + "?placeholder=0"} {
				missing := f.request(t, "owner", http.MethodGet, u, "", http.StatusNotFound)
				if missing.Header().Get("X-FK115-Cover-Status") != "missing" ||
					missing.Header().Get("Cache-Control") != "private, no-store" || missing.Body.Len() != 0 {
					t.Fatalf("missing thumbnail %s: headers=%v bytes=%d", u, missing.Header(), missing.Body.Len())
				}
			}
			placeholder := f.request(t, "owner", http.MethodGet, url+"?placeholder=1", "", http.StatusOK)
			if placeholder.Header().Get("Content-Type") != "image/png" ||
				placeholder.Header().Get("Cache-Control") != "private, no-store" ||
				placeholder.Header().Get("X-FK115-Cover-Status") != "" {
				t.Fatalf("placeholder headers: %v", placeholder.Header())
			}
			img, err := png.Decode(placeholder.Body)
			if err != nil {
				t.Fatalf("decode placeholder PNG: %v", err)
			}
			b := img.Bounds()
			_, _, _, alpha := img.At(b.Min.X, b.Min.Y).RGBA()
			if b.Dx() != 1 || b.Dy() != 1 || alpha != 0 {
				t.Fatalf("expected 1x1 transparent PNG, got %dx%d alpha=%d", b.Dx(), b.Dy(), alpha)
			}
		})
	}

	book := decodeV33[struct {
		Media struct {
			PagesCount *int `json:"pagesCount"`
		} `json:"media"`
	}](t, f.request(t, "owner", http.MethodGet, "/api/v1/books/volume", "", http.StatusOK))
	if book.Media.PagesCount == nil || *book.Media.PagesCount != 0 {
		t.Fatalf("expected an unindexed archive, got media %+v", book.Media)
	}
}

func TestV363PaginatedSeriesDetail(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "vol001", false)
	f.exec(t, `UPDATE books SET size=2048 WHERE id='vol001';
WITH RECURSIVE volumes(n) AS (SELECT 2 UNION ALL SELECT n+1 FROM volumes WHERE n<130)
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
 SELECT printf('vol%03d',n),'series','catalog',printf('vol%03d.cbz',n),'',printf('第 %d 卷.cbz',n),
        2048,'',n,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM volumes`)
	reader := f.user(t, "reader", false, "catalog")
	f.progress(t, reader.ID, "vol001", "2026-01-01T00:00:00Z", true)
	f.progress(t, reader.ID, "vol002", "2026-01-02T00:00:00.9999Z", false)
	f.progress(t, reader.ID, "vol082", "2026-01-02T00:00:01.0001Z", false)
	f.progress(t, reader.ID, "vol003", "2026-01-03T00:00:00Z", false)
	f.exec(t, "UPDATE book_read_progress SET page=9 WHERE book_id='vol082'; UPDATE book_read_progress SET page=NULL WHERE book_id='vol003'")
	f.progress(t, database.PrimaryAdminUserID, "vol090", "2026-01-04T00:00:00Z", false)
	const path = "/admin/api/series/series/detail"
	get := func(user, query string) map[string]any {
		t.Helper()
		return decodeV33[map[string]any](t, f.request(t, user, http.MethodGet, path+query, "", http.StatusOK))
	}
	first := get("reader", "?booksLimit=60&booksOffset=0&includeMaint=0")
	assertAdminV34Fields(t, first, map[string]any{
		"booksTotal": float64(130), "booksOffset": float64(0), "booksLimit": float64(60),
		"hasMoreBooks": true, "totalSize": formatBytes(130 * 2048), "readBooksCount": float64(1),
	})
	if len(first["books"].([]any)) != 60 || first["indexSummary"] != nil ||
		first["bookExtras"].(map[string]any)["vol001"].(map[string]any)["indexStatus"] != nil {
		t.Fatal("initial detail did not skip maintenance work or paginate")
	}
	assertAdminV34Fields(t, first["startTarget"].(map[string]any), map[string]any{
		"bookId": "vol082", "bookName": "第 82 卷.cbz", "number": "82", "page": float64(9),
		"inProgress": true, "completed": false, "allRead": false,
	})
	assertAdminV34Fields(t, first["books"].([]any)[1].(map[string]any)["readProgress"].(map[string]any), map[string]any{
		"lastModified": "2026-01-02T00:00:00.999Z",
	})
	assertAdminV34Fields(t, first["books"].([]any)[2].(map[string]any)["readProgress"].(map[string]any), map[string]any{
		"page": float64(0),
	})
	second := get("reader", "?booksOnly=1&booksLimit=60&booksOffset=60")
	if books := second["books"].([]any); len(second) != 6 || len(books) != 60 ||
		books[0].(map[string]any)["id"] != "vol061" || second["hasMoreBooks"] != true {
		t.Fatalf("unexpected booksOnly page shape: %d fields, %d volumes", len(second), len(books))
	}
	tail := get("reader", "?booksOnly=1&booksLimit=77&booksOffset=117")
	if books := tail["books"].([]any); len(books) != 13 ||
		books[0].(map[string]any)["id"] != "vol118" || tail["hasMoreBooks"] != false {
		t.Fatal("arbitrary offset did not return the expected final slice")
	}
	stats := get("owner", "?maintOnly=1")
	if len(stats) != 5 || stats["indexSummary"] == nil || stats["downloadStat"] == nil {
		t.Fatalf("maintenance-only payload = %v", stats)
	}
	f.request(t, "reader", http.MethodGet, path+"?maintOnly=1", "", http.StatusForbidden)
	legacy := get("owner", "")
	if len(legacy["books"].([]any)) != 130 || legacy["indexSummary"] != stats["indexSummary"] ||
		legacy["startTarget"].(map[string]any)["bookId"] != "vol090" {
		t.Fatal("unpaged detail changed or mixed the reader's progress with the administrator's")
	}
	var indexes int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM zip_indexes").Scan(&indexes); err != nil || indexes != 0 {
		t.Fatalf("browsing built %d archive indexes, err=%v", indexes, err)
	}
}

func TestV363SeriesMaintenanceReturnsBookDiagnosticsOnDemand(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "volume", false)
	reader := f.user(t, "reader", false, "catalog")
	ctx := t.Context()
	book, err := f.store.BookByID(ctx, "volume")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordArchiveIndexBuild(ctx, book.ID, archive.BookVersion(book), "{}", 25, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordBookDownload(ctx, book, 2048, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordBookPageProgress(ctx, book, 7, 25); err != nil {
		t.Fatal(err)
	}
	readerCtx := database.WithUserScope(ctx, database.UserScope{UserID: reader.ID})
	if err := f.store.RecordBookPageProgress(readerCtx, book, 18, 25); err != nil {
		t.Fatal(err)
	}
	const path = "/admin/api/series/series/detail"
	get := func(query string) map[string]any {
		t.Helper()
		return decodeV33[map[string]any](t, f.request(t, "owner", http.MethodGet, path+query, "", http.StatusOK))
	}
	initial := get("?booksLimit=60&includeMaint=0")
	extra := initial["bookExtras"].(map[string]any)[book.ID].(map[string]any)
	for _, field := range []string{"indexStatus", "downloadStat", "inferredProgress"} {
		if _, exists := extra[field]; exists {
			t.Fatalf("initial detail contains volume maintenance field %q", field)
		}
	}
	stats := get("?maintOnly=1")
	bookStats := stats["bookMaint"].(map[string]any)[book.ID].(map[string]any)
	for field, fragment := range map[string]string{
		"indexStatus": "索引：25 页", "downloadStat": "真实下载：", "inferredProgress": "7 / 25",
	} {
		if value, _ := bookStats[field].(string); !strings.Contains(value, fragment) {
			t.Errorf("%s = %q, want %q", field, value, fragment)
		}
	}
	f.request(t, "reader", http.MethodGet, path+"?maintOnly=1", "", http.StatusForbidden)
}
