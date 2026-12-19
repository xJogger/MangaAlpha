package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type w2aCaptureLogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *w2aCaptureLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *w2aCaptureLogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

func (h *w2aCaptureLogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *w2aCaptureLogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *w2aCaptureLogHandler) errorCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.records {
		if r.Level >= slog.LevelError {
			n++
		}
	}
	return n
}

func (h *w2aCaptureLogHandler) reset() {
	h.mu.Lock()
	h.records = nil
	h.mu.Unlock()
}

func makePNGWithIHDRDimensions(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // color type RGBA
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(ihdr)))
	buf.Write(length[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr[:])
	var sum [4]byte
	binary.BigEndian.PutUint32(sum[:], crc.Sum32())
	buf.Write(sum[:])
	// IEND chunk
	buf.Write([]byte{0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82})
	return buf.Bytes()
}

func makeTransparentTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			if y < 8 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 30, B: 30, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode transparent png: %v", err)
	}
	return buf.Bytes()
}

func makeCBZBytes(t *testing.T, pages map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range pages {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestW2ACoverCache24HAndUnifiedWriteKomgaCover(t *testing.T) {
	f := newAdminV34Fixture(t)
	ctx := t.Context()
	f.library(t, "lib1", "Library 1", true)
	f.book(t, "lib1", "s1", "b1", false)
	f.book(t, "lib1", "s-empty", "b-empty", false)
	f.exec(t, `INSERT INTO series_metadata(series_id,updated_at) VALUES('s1','2026-01-01T00:00:00Z')`)

	reader, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username:     "reader",
		Password:     v33TestPassword,
		AllLibraries: true,
		AllowNSFW:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerCtx := database.WithUserScope(ctx, reader.Scope())
	col, err := f.store.CreateCollection(readerCtx, "Fav", false, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	colEmpty, err := f.store.CreateCollection(readerCtx, "EmptyCover", false, []string{"s-empty"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := f.store.CreateReadList(readerCtx, "List", "", false, []string{"b1"})
	if err != nil {
		t.Fatal(err)
	}

	rawCover := makeTestPNGBytes(t, 40, 120, 210)
	if _, err := f.thumbs.SaveBookCustomCover(ctx, "b1", rawCover); err != nil {
		t.Fatal(err)
	}
	coverRoot := filepath.Join(f.dir, "imported-covers")
	coverRef := fmt.Sprintf("%x.png", sha256.Sum256(rawCover))
	coverOrig, _ := importedcover.Path(coverRoot, coverRef)
	if err := os.MkdirAll(filepath.Dir(coverOrig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(coverOrig, rawCover, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{{
		SeriesID: "s1", SourceID: database.CoverCandidateSourceManual, CoverKind: database.CoverKindImportedFile, CoverRef: coverRef, NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}

	rows, err := f.store.SeriesRowIDs(ctx, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}

	request := func(path, inm string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("reader", v33TestPassword)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("GET %s: status=%d want %d body=%q", path, rec.Code, wantStatus, rec.Body.String())
		}
		return rec
	}

	scoped := "?u=" + reader.ID + "&v=42"
	coverPaths := []string{
		"/api/v1/series/s1/thumbnail",
		"/api/v1/books/b1/thumbnail",
		"/api/v1/collections/" + col.ID + "/thumbnail",
		"/api/v1/readlists/" + rl.ID + "/thumbnail",
		"/opds/v1.2/series/s1/thumbnail",
		fmt.Sprintf("/api/opds/v1.2/series/%d/thumbnail", rows["s1"]),
		"/opds/v1.2/books/b1/thumbnail",
		"/opds/v1.2/books/b1/thumbnail/small",
	}

	for _, p := range coverPaths {
		bare := request(p, "", http.StatusOK)
		etag := bare.Header().Get("ETag")
		if etag == "" || bare.Header().Get("Cache-Control") != "private, no-cache" ||
			!strings.Contains(bare.Header().Get("Vary"), "Cookie, Authorization") {
			t.Fatalf("%s bare headers = %v", p, bare.Header())
		}
		notMod := request(p, etag, http.StatusNotModified)
		if notMod.Body.Len() != 0 || notMod.Header().Get("ETag") != etag {
			t.Fatalf("%s 304 unexpected: len=%d headers=%v", p, notMod.Body.Len(), notMod.Header())
		}

		strong := request(p+scoped, "", http.StatusOK)
		if strong.Header().Get("Cache-Control") != "private, max-age=86400, must-revalidate" {
			t.Fatalf("%s scoped Cache-Control=%q, want 24h", p, strong.Header().Get("Cache-Control"))
		}
		strong304 := request(p+scoped, strong.Header().Get("ETag"), http.StatusNotModified)
		if strong304.Body.Len() != 0 || strong304.Header().Get("Cache-Control") != "private, max-age=86400, must-revalidate" {
			t.Fatalf("%s scoped 304 headers=%v", p, strong304.Header())
		}
	}

	// Komga empty collection thumbnail: bare returns 404 missing, ?placeholder=1 returns 1x1 PNG (both private, no-store, no ETag).
	colEmptyPath := "/api/v1/collections/" + colEmpty.ID + "/thumbnail" + scoped
	if rec := request(colEmptyPath, "*", http.StatusNotFound); rec.Header().Get("Cache-Control") != "private, no-store" ||
		rec.Header().Get("ETag") != "" || rec.Header().Get("X-FK115-Cover-Status") != "missing" {
		t.Fatalf("%s missing headers=%v", colEmptyPath, rec.Header())
	}
	if rec := request(colEmptyPath+"&placeholder=1", "*", http.StatusOK); rec.Header().Get("Cache-Control") != "private, no-store" ||
		rec.Header().Get("ETag") != "" || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("%s placeholder headers=%v", colEmptyPath, rec.Header())
	}
	// OPDS placeholder responses preserve legacy 200 grey checkerboard with private, no-store and no ETag.
	for _, p := range []string{
		"/opds/v1.2/series/s-empty/thumbnail" + scoped,
		"/opds/v1.2/books/b-empty/thumbnail" + scoped,
	} {
		rec := request(p, "*", http.StatusOK)
		if rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("ETag") != "" {
			t.Fatalf("%s placeholder headers=%v", p, rec.Header())
		}
	}
}

func TestW2AThumbnailCanceledContextNoPlaceholderNoErrorLog(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}

	logCap := &w2aCaptureLogHandler{}
	logger := slog.New(logCap)
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	archSvc := archive.NewService(store, client, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { thumbSvc.Close() })
	koboSvc, err := kobo.NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)

	srv := New(store, client, nil, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithKobo(koboSvc)

	root := filepath.Join(dir, "lib1")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Lib 1", ProviderType: database.ProviderLocal, RootCID: "local:" + root, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','s1','Series 1','Series 1',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','lib1','Series 1/01.cbz','s1','','01.cbz',10,1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('s1',777,'bangumi',CURRENT_TIMESTAMP);
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source,updated_at)
VALUES('b1',778,'bangumi',CURRENT_TIMESTAMP);`); err != nil {
		t.Fatal(err)
	}

	adminScope := database.UserScope{UserID: database.PrimaryAdminUserID, Username: "owner", IsAdmin: true, AllLibraries: true}
	adminCtx := database.WithUserScope(ctx, adminScope)
	col, err := store.CreateCollection(adminCtx, "C1", false, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(adminCtx, "R1", "", false, []string{"b1"})
	if err != nil {
		t.Fatal(err)
	}

	// Create Kobo device
	devRec := httptest.NewRecorder()
	devReq := httptest.NewRequest(http.MethodPost, "/admin/api/me/kobo/devices", strings.NewReader(`{"name":"KoboTest"}`))
	devReq.SetBasicAuth("owner", v33TestPassword)
	devReq.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusCreated {
		t.Fatalf("create kobo device: %d %s", devRec.Code, devRec.Body.String())
	}
	var devResp map[string]any
	if err := json.Unmarshal(devRec.Body.Bytes(), &devResp); err != nil {
		t.Fatal(err)
	}
	koboURL, err := url.Parse(devResp["syncUrl"].(string))
	if err != nil {
		t.Fatal(err)
	}

	// Blocking fetcher that cancels request mid-flight when a cover fetch starts,
	// then releases once the HTTP request returns so singleflight does not retain
	// an in-flight call across subtests.
	var fetchCalls atomic.Int32
	var cancelActive atomic.Pointer[context.CancelFunc]
	var releaseMu sync.Mutex
	var releaseCh chan struct{}
	thumbSvc.SetBangumiCoverFetcher(func(fCtx context.Context, _ string, _ int64) ([]byte, error) {
		fetchCalls.Add(1)
		if fn := cancelActive.Load(); fn != nil {
			(*fn)()
		}
		releaseMu.Lock()
		ch := releaseCh
		releaseMu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			case <-fCtx.Done():
			}
		}
		return nil, context.Canceled
	})

	sRows, err := store.SeriesRowIDs(ctx, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	bRows, err := store.BookRowIDs(ctx, []string{"b1"})
	if err != nil {
		t.Fatal(err)
	}

	// Test mid-flight cancellation on series, book, collection, readlist, OPDS, Kobo, and admin Bangumi subject cover.
	endpoints := []struct {
		name string
		path string
		auth bool
	}{
		{"komgaSeriesThumbnail", "/api/v1/series/s1/thumbnail", true},
		{"komgaBookThumbnail", "/api/v1/books/b1/thumbnail", true},
		{"komgaCollectionThumbnail", "/api/v1/collections/" + col.ID + "/thumbnail", true},
		{"komgaReadListThumbnail", "/api/v1/readlists/" + rl.ID + "/thumbnail", true},
		{"opdsKomgaSeriesThumbnail", "/opds/v1.2/series/s1/thumbnail", true},
		{"opdsKomgaBookThumbnail", "/opds/v1.2/books/b1/thumbnail", true},
		{"opdsSuwayomiChapterThumbnail", fmt.Sprintf("/api/opds/v1.2/series/%d/chapter/%d/thumbnail", sRows["s1"], bRows["b1"]), true},
		{"koboThumbnail", koboURL.Path + "/v1/books/comic:b1/thumbnail", false},
		{"bangumiSubjectCover", "/admin/api/bangumi/subjects/999/cover", true},
	}

	for i, tc := range endpoints {
		t.Run(tc.name, func(t *testing.T) {
			// Give each subtest fresh subject IDs so Bangumi cover failure cooldown/singleflight
			// from earlier subtests never short-circuits the mid-flight cancellation path.
			seriesSubj := int64(7000 + i*2)
			bookSubj := int64(7001 + i*2)
			if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET bgm_subject_id=? WHERE series_id='s1'`, seriesSubj); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().ExecContext(ctx, `UPDATE book_metadata SET bgm_subject_id=? WHERE book_id='b1'`, bookSubj); err != nil {
				t.Fatal(err)
			}
			thumbSvc.InvalidateBangumiCoverFailures()

			logCap.reset()
			fetchCalls.Store(0)
			ch := make(chan struct{})
			releaseMu.Lock()
			releaseCh = ch
			releaseMu.Unlock()
			defer close(ch)

			reqCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cancelActive.Store(&cancel)
			defer cancelActive.Store(nil)

			path := tc.path
			if tc.name == "bangumiSubjectCover" {
				path = fmt.Sprintf("/admin/api/bangumi/subjects/%d/cover", 9000+i)
			}
			req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(reqCtx)
			if tc.auth {
				req.SetBasicAuth("owner", v33TestPassword)
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != 499 {
				t.Fatalf("%s canceled status=%d bodyLen=%d, want 499 with empty body", tc.name, rec.Code, rec.Body.Len())
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("%s canceled wrote %d placeholder bytes, want 0", tc.name, rec.Body.Len())
			}
			if errCnt := logCap.errorCount(); errCnt != 0 {
				t.Fatalf("%s canceled logged %d ERROR records, want 0", tc.name, errCnt)
			}
			// Book thumbnail endpoints must never trigger any secondary series cover fetch after cancel!
			if (tc.name == "opdsKomgaBookThumbnail" || tc.name == "opdsSuwayomiChapterThumbnail" || tc.name == "koboThumbnail") && fetchCalls.Load() > 1 {
				t.Fatalf("%s invoked secondary fetch after cancel (calls=%d)", tc.name, fetchCalls.Load())
			}
		})
	}
}

func TestW2AKoboSyncZeroImplicitUnpackAndHeadNoConvert(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": makeTestPNGBytes(t, 30, 80, 150),
		"002.png": makeTestPNGBytes(t, 90, 140, 200),
	})
	var davBodyReads atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		davBodyReads.Add(1)
		http.ServeContent(w, r, "remote.cbz", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(dav.Close)

	acct, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "KoboWD", BaseURL: dav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "wdlib", Name: "WebDAV Lib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:wdlib", RootPath: "/comics", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	localRoot := filepath.Join(f.server.runtime.DataDir, "epublib")
	if err := os.MkdirAll(filepath.Join(localRoot, "Novel"), 0o700); err != nil {
		t.Fatal(err)
	}
	epubBytes := koboFixtureEPUB(t)
	if err := os.WriteFile(filepath.Join(localRoot, "Novel", "vol1.epub"), epubBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "epublib", Name: "EPUB Lib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('wdseries','wdlib','wdseries','Remote Series','Remote Series',1,?,?,'scan'),
      ('epubseries','epublib','epubseries','Novel','Novel',1,?,?,'scan')`,
		now, now, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('wdcomic','wdseries','wdlib','/Remote Series/01.cbz','wdseries','','01.cbz',?,1,?,?,'scan'),
      ('localepub','epubseries','epublib','Novel/vol1.epub','epubseries','','vol1.epub',?,1,?,?,'scan')`,
		len(cbzBytes), now, now, len(epubBytes), now, now)

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Kobo Sync Test", "seriesIds": []string{"wdseries", "epubseries"}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]any{"koboSync": true}, 204)

	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Kobo Libra"})

	// 1. GET /kobo/{token}/v1/library/sync MUST emit FAT32-safe short alias IDs and MUST NOT enqueue conversion or touch remote archive!
	wdAlias := database.KoboAliasID("comic", "wdcomic")
	epubAlias := database.KoboAliasID("comic", "localepub")
	syncRec := f.request("GET", devicePath+"/v1/library/sync", "", nil, nil, 200)
	syncBody := syncRec.Body.String()
	if !strings.Contains(syncBody, wdAlias) || !strings.Contains(syncBody, epubAlias) {
		t.Fatalf("sync missing expected short alias items (%s, %s): %s", wdAlias, epubAlias, syncBody)
	}
	if strings.Contains(syncBody, "comic:wdcomic") || strings.Contains(syncBody, "comic:localepub") {
		t.Fatalf("sync leaked legacy colon wire IDs into v2 payload: %s", syncBody)
	}
	qStatus := f.server.kobo.Queue.Status()
	if len(qStatus.QueuedJobs) != 0 || qStatus.ActiveJob != nil || qStatus.CompletedCount != 0 || qStatus.FailedCount != 0 {
		t.Fatalf("library/sync must NOT enqueue implicit Kobo conversions: %+v", qStatus)
	}
	if n := davBodyReads.Load(); n != 0 {
		t.Fatalf("library/sync implicitly read remote archive %d times, want 0", n)
	}

	// 2. HEAD /v1/books/{shortID|legacyID}/download while cold MUST NOT convert or touch archive!
	for _, itemID := range []string{wdAlias, "comic:wdcomic"} {
		headCold := f.request(http.MethodHead, devicePath+"/v1/books/"+itemID+"/download", "", nil, nil, 200)
		if headCold.Header().Get("Content-Type") != "application/epub+zip" {
			t.Fatalf("cold HEAD (%s) Content-Type=%q, want application/epub+zip", itemID, headCold.Header().Get("Content-Type"))
		}
		if headCold.Header().Get("Content-Length") != "" {
			t.Fatalf("cold HEAD (%s) should omit Content-Length, got %q", itemID, headCold.Header().Get("Content-Length"))
		}
		if headCold.Body.Len() != 0 {
			t.Fatalf("cold HEAD (%s) wrote %d bytes", itemID, headCold.Body.Len())
		}
	}
	if n := davBodyReads.Load(); n != 0 {
		t.Fatalf("cold HEAD implicitly unpacked remote archive (%d reads), want 0", n)
	}
	qStatus = f.server.kobo.Queue.Status()
	if len(qStatus.QueuedJobs) != 0 || qStatus.ActiveJob != nil || qStatus.CompletedCount != 0 {
		t.Fatalf("cold HEAD unexpectedly triggered conversion queue: %+v", qStatus)
	}

	// 3. HEAD on EPUB passthrough returns exact known Content-Length with empty body.
	headEPUB := f.request(http.MethodHead, devicePath+"/v1/books/comic:localepub/download", "", nil, nil, 200)
	if headEPUB.Header().Get("Content-Type") != "application/epub+zip" ||
		headEPUB.Header().Get("Content-Length") != strconv.Itoa(len(epubBytes)) ||
		headEPUB.Body.Len() != 0 {
		t.Fatalf("EPUB HEAD unexpected: headers=%v body=%d", headEPUB.Header(), headEPUB.Body.Len())
	}

	// 4. Explicit GET converts and caches; subsequent HEAD returns cached Content-Length without re-reading remote!
	getComic := f.request(http.MethodGet, devicePath+"/v1/books/comic:wdcomic/download", "", nil, nil, 200)
	if getComic.Body.Len() == 0 {
		t.Fatal("GET download returned empty body")
	}
	readsAfterGet := davBodyReads.Load()
	if readsAfterGet == 0 {
		t.Fatal("expected GET download to read remote archive")
	}

	headWarm := f.request(http.MethodHead, devicePath+"/v1/books/comic:wdcomic/download", "", nil, nil, 200)
	if headWarm.Header().Get("Content-Length") != strconv.Itoa(getComic.Body.Len()) ||
		headWarm.Header().Get("Content-Type") != "application/epub+zip" ||
		headWarm.Body.Len() != 0 {
		t.Fatalf("warm HEAD unexpected: headers=%v body=%d wantLen=%d", headWarm.Header(), headWarm.Body.Len(), getComic.Body.Len())
	}
	if davBodyReads.Load() != readsAfterGet {
		t.Fatalf("warm HEAD unexpectedly triggered remote reads")
	}

	// 5. Explicit manual preconvert API still enqueues comic books.
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	preRes := koboTestDecode[map[string]int](t, f.jsonRequest("POST", "/admin/api/me/kobo/preconvert", owner,
		map[string]any{"collectionId": col["id"]}, 202))
	if preRes["queuedCount"] != 1 {
		t.Fatalf("explicit preconvert queuedCount=%d, want 1", preRes["queuedCount"])
	}
}

func TestW2AOPDSRemoteColdDetailAndBoundedDetachedIndex(t *testing.T) {
	f := newV33HTTPFixture(t, true, false)
	ctx := t.Context()

	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": makeTestPNGBytes(t, 10, 20, 30),
		"002.png": makeTestPNGBytes(t, 40, 50, 60),
	})

	var remoteReads atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteReads.Add(1)
		http.ServeContent(w, r, "vol.cbz", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(dav.Close)

	acct, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "OPDSWD", BaseURL: dav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "wd1", Name: "Remote CBZ", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:wd1", RootPath: "/manga", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('wds1','wd1','wds1','Remote Manga','Remote Manga',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan')`)
	f.exec(t, `INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('wdb1','wds1','wd1','/Remote Manga/01.cbz','wds1','','01.cbz',?,1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan')`, len(cbzBytes))

	// Cold remote CBZ detail (read=false) must NOT trigger remote archive reads!
	cold := f.request(t, "owner", http.MethodGet, "/opds/v1.2/books/wdb1", "", http.StatusOK)
	if remoteReads.Load() != 0 {
		t.Fatalf("cold remote OPDS detail read archive %d times, want 0", remoteReads.Load())
	}
	if strings.Contains(cold.Body.String(), "pse:count=") || !strings.Contains(cold.Body.String(), "/opds/v1.2/books/wdb1/read") {
		t.Fatalf("cold remote OPDS detail expected /read link without pse:count: %s", cold.Body.String())
	}

	// Explicit /read (read=true) indexes on demand.
	readFeed := f.request(t, "owner", http.MethodGet, "/opds/v1.2/books/wdb1/read", "", http.StatusOK)
	if !strings.Contains(readFeed.Body.String(), `pse:count="2"`) || remoteReads.Load() == 0 {
		t.Fatalf("explicit /read failed to index remote CBZ: reads=%d body=%s", remoteReads.Load(), readFeed.Body.String())
	}

	// Warm detail (read=false) now exposes direct PSE stream without extra remote reads.
	readsAfterIndex := remoteReads.Load()
	warm := f.request(t, "owner", http.MethodGet, "/opds/v1.2/books/wdb1", "", http.StatusOK)
	if !strings.Contains(warm.Body.String(), `pse:count="2"`) || remoteReads.Load() != readsAfterIndex {
		t.Fatalf("warm detail unexpected: reads=%d->%d body=%s", readsAfterIndex, remoteReads.Load(), warm.Body.String())
	}

	// Part B: Verify bounded 4-slot semaphore on listPagesDetached prevents unbounded goroutine pileup.
	dir := t.TempDir()
	store2, err := database.OpenTestStore(t, filepath.Join(dir, "sem.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheMgr2, err := cache.New(store2, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	wdMgr2 := webdav.NewManager()
	archSvc2 := archive.NewServiceWithWebDAV(store2, oneonefive.New(store2, logger), wdMgr2, cacheMgr2, logger)
	t.Cleanup(archSvc2.Close)
	srv2 := New(store2, nil, nil, cacheMgr2, archSvc2, nil, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr2, nil)

	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	entered := make(chan string, 10)
	var fifthHits atomic.Int32

	slowDav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "b5.cbz") {
			fifthHits.Add(1)
		}
		entered <- r.URL.Path
		select {
		case <-r.Context().Done():
			return
		case <-release:
			http.ServeContent(w, r, "b.cbz", time.Time{}, bytes.NewReader(cbzBytes))
		}
	}))
	t.Cleanup(slowDav.Close)

	acct2, err := store2.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "SlowWD", BaseURL: slowDav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store2.UpsertLibrary(ctx, database.Library{
		ID: "slowlib", Name: "Slow", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct2.ID, RootCID: "webdav:slowlib", RootPath: "/s", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store2.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('ss','slowlib','ss','S','S',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan')`); err != nil {
		t.Fatal(err)
	}
	books := make([]database.Book, 5)
	for i := range books {
		id := fmt.Sprintf("b%d", i+1)
		name := id + ".cbz"
		if _, err := store2.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?, 'ss', 'slowlib', ?, 'ss', '', ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'scan')`,
			id, "/"+name, name, len(cbzBytes), i+1); err != nil {
			t.Fatal(err)
		}
		b, err := store2.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		books[i] = b
	}

	// Fill all 4 detached slots with short-lived caller contexts.
	for i := 0; i < opdsDetachedIndexMaxConcurrent; i++ {
		callCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func(b database.Book) {
			_, err := srv2.listPagesDetached(callCtx, b)
			done <- err
		}(books[i])
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatalf("slot %d never reached upstream", i)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("slot %d err=%v, want context.Canceled", i, err)
		}
	}
	if got := len(srv2.opdsIndexSem); got != opdsDetachedIndexMaxConcurrent {
		t.Fatalf("expected %d occupied detached slots, got %d", opdsDetachedIndexMaxConcurrent, got)
	}

	// 5th call when semaphore is full must NOT spawn a 5th detached goroutine or touch upstream
	// before a slot frees up; canceling caller ctx returns context.Canceled cleanly!
	ctx5, cancel5 := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel5()
	if _, err := srv2.listPagesDetached(ctx5, books[4]); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("5th call err=%v, want context.DeadlineExceeded", err)
	}
	if n := fifthHits.Load(); n != 0 {
		t.Fatalf("5th call hit upstream %d times despite full detached semaphore, want 0", n)
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for len(srv2.opdsIndexSem) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("detached slots did not drain, remaining=%d", len(srv2.opdsIndexSem))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestW2AOPDSConvertJPEGPixelBombAndWhiteBackground(t *testing.T) {
	t.Run("oversized PNG pixel bomb falls back safely without OOM", func(t *testing.T) {
		for _, dims := range [][2]uint32{{100000, 100000}, {8000, 6000}} {
			bomb := makePNGWithIHDRDimensions(dims[0], dims[1])
			out, mime := convertImageToJPEG(t.Context(), bomb, "image/png")
			if mime != "image/png" || !bytes.Equal(out, bomb) {
				t.Fatalf("dims %dx%d should fall back to raw PNG, got mime=%q len=%d", dims[0], dims[1], mime, len(out))
			}
		}
		corrupt := []byte("not-a-valid-image")
		out, mime := convertImageToJPEG(t.Context(), corrupt, "image/png")
		if mime != "image/png" || !bytes.Equal(out, corrupt) {
			t.Fatalf("corrupt bytes should fall back to raw, got mime=%q", mime)
		}
	})

	t.Run("transparent PNG composites onto white background", func(t *testing.T) {
		rawPNG := makeTransparentTestPNG(t)
		out, mime := convertImageToJPEG(t.Context(), rawPNG, "image/png")
		if mime != "image/jpeg" {
			t.Fatalf("mime=%q, want image/jpeg", mime)
		}
		decoded, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode jpeg: %v", err)
		}
		// Top half was fully transparent -> must be white (not black).
		tr, tg, tb, _ := decoded.At(4, 4).RGBA()
		if tr>>8 < 245 || tg>>8 < 245 || tb>>8 < 245 {
			t.Fatalf("transparent region turned (%d,%d,%d), want white >= 245", tr>>8, tg>>8, tb>>8)
		}
		// Bottom half was opaque red -> must remain red.
		br, bg, bb, _ := decoded.At(4, 12).RGBA()
		if br>>8 < 170 || bg>>8 > 60 || bb>>8 > 60 {
			t.Fatalf("opaque red region turned (%d,%d,%d)", br>>8, bg>>8, bb>>8)
		}
	})

	t.Run("respects semaphore and canceled context", func(t *testing.T) {
		rawPNG := makeTransparentTestPNG(t)
		capN := cap(lowBandwidthWorkers)
		for i := 0; i < capN; i++ {
			lowBandwidthWorkers <- struct{}{}
		}
		defer func() {
			for i := 0; i < capN; i++ {
				<-lowBandwidthWorkers
			}
		}()
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		out, mime := convertImageToJPEG(canceledCtx, rawPNG, "image/png")
		if mime != "image/png" || !bytes.Equal(out, rawPNG) {
			t.Fatalf("canceled convert should fall back immediately, got mime=%q", mime)
		}
	})

	t.Run("HTTP OPDS convert=jpeg composites transparent PNG onto white", func(t *testing.T) {
		f := newV33HTTPFixture(t, true, false)
		f.library(t, "lib1", "Lib 1", true)
		f.book(t, "lib1", "s1", "b1", false)
		cbzPath := filepath.Join(f.dir, "lib1", "s1", "b1.cbz")
		if err := os.MkdirAll(filepath.Dir(cbzPath), 0o700); err != nil {
			t.Fatal(err)
		}
		cbz := makeCBZBytes(t, map[string][]byte{"001.png": makeTransparentTestPNG(t)})
		if err := os.WriteFile(cbzPath, cbz, 0o600); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE books SET name='b1.cbz',file_id='s1/b1.cbz',size=? WHERE id='b1'`, len(cbz))

		rec := f.request(t, "owner", http.MethodGet, "/opds/v1.2/books/b1/pages/0?zero_based=true&updateProgress=false&convert=jpeg", "", http.StatusOK)
		if rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("Content-Type=%q, want image/jpeg", rec.Header().Get("Content-Type"))
		}
		decoded, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("decode response jpeg: %v", err)
		}
		tr, tg, tb, _ := decoded.At(4, 4).RGBA()
		if tr>>8 < 245 || tg>>8 < 245 || tb>>8 < 245 {
			t.Fatalf("HTTP OPDS transparent region = (%d,%d,%d), want white", tr>>8, tg>>8, tb>>8)
		}
	})
}

func TestW2AOptionalCacheWritesUnderSQLiteLock(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	localRoot := filepath.Join(f.server.runtime.DataDir, "locklib")
	if err := os.MkdirAll(filepath.Join(localRoot, "S"), 0o700); err != nil {
		t.Fatal(err)
	}
	cbzBytes := makeCBZBytes(t, map[string][]byte{"001.png": makeTestPNGBytes(t, 15, 25, 35)})
	epubBytes := koboFixtureEPUB(t)
	if err := os.WriteFile(filepath.Join(localRoot, "S", "vol.cbz"), cbzBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localRoot, "S", "novel.epub"), epubBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "locklib", Name: "LockLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Deliberately store size=0 on novel.epub so OpenBookStream attempts size calibration write.
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('locks','locklib','locks','S','S',2,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('lockcbz','locks','locklib','S/vol.cbz','locks','','vol.cbz',?,1,?,?,'scan'),
      ('lockepub','locks','locklib','S/novel.epub','locks','','novel.epub',0,2,?,?,'scan')`,
		len(cbzBytes), now, now, now, now)

	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Lock Kobo"})

	// Acquire an exclusive WAL write lock on an independent SQLite connection so any
	// unguarded cache/index write fails with SQLITE_BUSY immediately.
	f.store.DB().SetMaxOpenConns(1)
	f.sql("PRAGMA busy_timeout=0")
	lockV := v33HTTPFixture{store: f.store, dir: f.server.runtime.DataDir}
	lockV.lockSQLiteWriter(t)

	// 1. komgaPages (/api/v1/books/{id}/pages) degrades optional index write and succeeds with 200!
	pagesRec := f.request(http.MethodGet, "/api/v1/books/lockcbz/pages", owner, nil, nil, http.StatusOK)
	if !strings.Contains(pagesRec.Body.String(), "001.png") {
		t.Fatalf("komgaPages under SQLite lock unexpected body: %s", pagesRec.Body.String())
	}

	// 2. komgaBookFile (/api/v1/books/{id}/file) succeeds with 200!
	fileRec := f.request(http.MethodGet, "/api/v1/books/lockepub/file", owner, nil, nil, http.StatusOK)
	if !bytes.Equal(fileRec.Body.Bytes(), epubBytes) {
		t.Fatalf("komgaBookFile under SQLite lock byte mismatch: len=%d want %d", fileRec.Body.Len(), len(epubBytes))
	}

	// 3. OPDS listPagesDetached (/opds/v1.2/books/{id}/read) succeeds with 200!
	opdsRec := f.request(http.MethodGet, "/opds/v1.2/books/lockcbz/read", owner, nil, nil, http.StatusOK)
	if !strings.Contains(opdsRec.Body.String(), `pse:count="1"`) {
		t.Fatalf("OPDS read under SQLite lock unexpected body: %s", opdsRec.Body.String())
	}

	// 4. Kobo EPUB download (/kobo/{token}/v1/books/comic:{id}/download) succeeds with 200!
	koboRec := f.request(http.MethodGet, devicePath+"/v1/books/comic:lockepub/download", "", nil, nil, http.StatusOK)
	if !bytes.Equal(koboRec.Body.Bytes(), epubBytes) {
		t.Fatalf("koboDownload EPUB under SQLite lock byte mismatch: len=%d want %d", koboRec.Body.Len(), len(epubBytes))
	}
}

func TestW2ALowBandwidthPageDegradesCacheWriteUnderSQLiteLock(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	// Build an uncompressed 256x256 opaque PNG so resamplePage converts it to a much smaller
	// JPEG in milliseconds even under -race without slow downscaling overhead.
	bigImg := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			bigImg.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*7 + y*3) & 0xff),
				G: uint8((y*5 + x*2) & 0xff),
				B: uint8(((x ^ y) * 11) & 0xff),
				A: 255,
			})
		}
	}
	var pngBuf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&pngBuf, bigImg); err != nil {
		t.Fatalf("encode big png: %v", err)
	}
	cbzBytes := makeCBZBytes(t, map[string][]byte{"001.png": pngBuf.Bytes()})

	localRoot := filepath.Join(f.server.runtime.DataDir, "lowbwlib")
	if err := os.MkdirAll(filepath.Join(localRoot, "S"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localRoot, "S", "big.cbz"), cbzBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lowbwlib", Name: "LowBWLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('lbs','lowbwlib','lbs','S','S',1,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('lbb','lbs','lowbwlib','S/big.cbz','lbs','','big.cbz',?,1,?,?,'scan')`, len(cbzBytes), now, now)

	// Set a long default busy_timeout (10000ms) and hold an exclusive SQLite write lock.
	f.store.DB().SetMaxOpenConns(1)
	f.sql("PRAGMA busy_timeout=10000")
	lockV := v33HTTPFixture{store: f.store, dir: f.server.runtime.DataDir}
	lockV.lockSQLiteWriter(t)

	// 1. Direct lowBandwidthPage hot path must bound SQLite busy wait and return resampled JPEG promptly.
	directReq := httptest.NewRequest(http.MethodGet, "/api/v1/books/lbb/pages/1?low_bw=1", nil)
	started := time.Now()
	resized := f.server.lowBandwidthPage(directReq, "lbb", 1, pngBuf.Bytes())
	elapsed := time.Since(started)
	if elapsed > 3*time.Second {
		t.Fatalf("lowBandwidthPage blocked on SQLite busy_timeout for %v, want fast optional-cache degradation", elapsed)
	}
	if len(resized) == 0 {
		t.Fatal("lowBandwidthPage returned nil bytes under SQLite write lock")
	}
	if _, err := jpeg.Decode(bytes.NewReader(resized)); err != nil {
		t.Fatalf("lowBandwidthPage did not return valid resampled JPEG: %v", err)
	}

	// 2. Full HTTP page endpoint with low_bw=1 degrades cache/index writes cleanly under SQLite write lock.
	f.sql("PRAGMA busy_timeout=0")
	rec := f.request(http.MethodGet, "/api/v1/books/lbb/pages/1?low_bw=1", owner, nil, nil, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type=%q, want image/jpeg", ct)
	}
	if _, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil {
		t.Fatalf("HTTP response is not valid resampled JPEG: %v", err)
	}
}

func TestW2AArchiveErrorCancelAndTimeoutPrecedence(t *testing.T) {
	logCap := &w2aCaptureLogHandler{}
	srv := &Server{logger: slog.New(logCap)}

	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantErrors int
	}{
		{"zip+canceled", fmt.Errorf("%w: %w", archive.ErrInvalidZIP, context.Canceled), 499, "REQUEST_CANCELED", 0},
		{"rar+canceled", fmt.Errorf("%w: %w", archive.ErrInvalidRAR, context.Canceled), 499, "REQUEST_CANCELED", 0},
		{"epub+canceled", fmt.Errorf("%w: %w", archive.ErrInvalidEPUB, context.Canceled), 499, "REQUEST_CANCELED", 0},
		{"zip+deadline", fmt.Errorf("%w: %w", archive.ErrInvalidZIP, context.DeadlineExceeded), http.StatusGatewayTimeout, "REQUEST_TIMEOUT", 0},
		{"epub+deadline", fmt.Errorf("%w: %w", archive.ErrInvalidEPUB, context.DeadlineExceeded), http.StatusGatewayTimeout, "REQUEST_TIMEOUT", 0},
		{"plain invalid zip", archive.ErrInvalidZIP, http.StatusUnprocessableEntity, "INVALID_ZIP", 0},
		{"generic read failure", errors.New("connection reset"), http.StatusBadGateway, "REMOTE_READ_FAILED", 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logCap.reset()
			rec := httptest.NewRecorder()
			srv.archiveErrorForBook(rec, "book-1", tc.err)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("body=%s missing code %q", rec.Body.String(), tc.wantCode)
			}
			if got := logCap.errorCount(); got != tc.wantErrors {
				t.Fatalf("ERROR log count=%d want %d", got, tc.wantErrors)
			}
		})
	}
}

func TestW2ADeleteAndHideLibraryCancelJobs(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { thumbSvc.Close() })
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)
	bgmSvc, err := bangumi.NewService(store, filepath.Join(dir, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	pipeMgr := pipeline.New(store, scanMgr, bgmSvc, coverMgr, logger)
	t.Cleanup(pipeMgr.Close)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, bgmSvc).
		WithPipeline(pipeMgr)

	doReq := func(method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("owner", v33TestPassword)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s: status=%d want %d body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
		}
		return rec
	}

	// Audit table + triggers capture cancel_requested=1 transitions even on ON DELETE CASCADE tables.
	if _, err := store.DB().ExecContext(ctx, `
CREATE TABLE test_cancel_audit(tbl TEXT NOT NULL, run_id TEXT NOT NULL);
CREATE TRIGGER trg_pipe_cancel AFTER UPDATE OF cancel_requested ON pipeline_runs
WHEN NEW.cancel_requested = 1 BEGIN INSERT INTO test_cancel_audit VALUES('pipeline_runs', NEW.id); END;
CREATE TRIGGER trg_bgm_cancel AFTER UPDATE OF cancel_requested ON bangumi_scrape_runs
WHEN NEW.cancel_requested = 1 BEGIN INSERT INTO test_cancel_audit VALUES('bangumi_scrape_runs', NEW.id); END;
CREATE TRIGGER trg_thumb_cancel AFTER UPDATE OF cancel_requested ON thumbnail_runs
WHEN NEW.cancel_requested = 1 BEGIN INSERT INTO test_cancel_audit VALUES('thumbnail_runs', NEW.id); END;
CREATE TRIGGER trg_maint_cancel AFTER UPDATE OF cancel_requested ON maintenance_runs
WHEN NEW.cancel_requested = 1 BEGIN INSERT INTO test_cancel_audit VALUES('maintenance_runs', NEW.id); END;`); err != nil {
		t.Fatal(err)
	}

	// Subtest A: deleteLibrary cancels bangumi, covers, tasks, and pipelines before deleting DB rows.
	rootDel := filepath.Join(dir, "del-lib")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "del-lib", Name: "Delete Me", ProviderType: database.ProviderLocal, RootCID: "local:" + rootDel, RootPath: rootDel, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES('del-s1','del-lib','del-s1','S','S',0,?,?,'scan')`, []any{now, now}},
		{`INSERT INTO pipeline_runs(id,library_id,trigger_type,status,stage,created_at) VALUES('p-del','del-lib','manual','running','bangumi',?)`, []any{now}},
		{`INSERT INTO bangumi_scrape_runs(id,library_id,mode,status,created_at) VALUES('b-del','del-lib','missing','running',?)`, []any{now}},
		{`INSERT INTO thumbnail_runs(id,library_id,mode,status,created_at) VALUES('t-del','del-lib','missing','running',?)`, []any{now}},
		{`INSERT INTO maintenance_runs(id,operation,target_type,target_id,series_id,status,created_at) VALUES('m-del','index','series','del-s1','del-s1','running',?)`, []any{now}},
	} {
		if _, err := store.DB().ExecContext(ctx, stmt.q, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	doReq(http.MethodDelete, "/admin/api/libraries/del-lib", "", http.StatusNoContent)

	for _, want := range []struct{ tbl, runID string }{
		{"pipeline_runs", "p-del"},
		{"bangumi_scrape_runs", "b-del"},
		{"thumbnail_runs", "t-del"},
		{"maintenance_runs", "m-del"},
	} {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM test_cancel_audit WHERE tbl=? AND run_id=?`, want.tbl, want.runID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s/%s was not canceled before delete: audit=%d err=%v", want.tbl, want.runID, count, err)
		}
	}

	// Subtest B: Hiding a union library cancels its union_refresh scan, union pipeline, and member pipeline;
	// and deleting an enrolled member returns 409 LIBRARY_IN_UNION without canceling its jobs.
	rootMem := filepath.Join(dir, "mem-lib")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "mem-lib", Name: "Member", ProviderType: database.ProviderLocal, RootCID: "local:" + rootMem, RootPath: rootMem, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Lib", true, []string{"mem-lib"})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES('u-refresh',?,'queued','union_refresh',?)`, []any{unionLib.ID, now}},
		{`INSERT INTO pipeline_runs(id,library_id,trigger_type,status,stage,created_at) VALUES('p-union',?,'manual','running','union_refresh',?)`, []any{unionLib.ID, now}},
		{`INSERT INTO pipeline_runs(id,library_id,trigger_type,status,stage,created_at) VALUES('p-member','mem-lib','manual','queued','queued',?)`, []any{now}},
	} {
		if _, err := store.DB().ExecContext(ctx, stmt.q, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	// Attempting to delete enrolled member must return 409 without canceling p-member.
	doReq(http.MethodDelete, "/admin/api/libraries/mem-lib", "", http.StatusConflict)
	var memCancelBefore int
	if err := store.DB().QueryRowContext(ctx, `SELECT cancel_requested FROM pipeline_runs WHERE id='p-member'`).Scan(&memCancelBefore); err != nil || memCancelBefore != 0 {
		t.Fatalf("rejected 409 delete must not cancel member pipeline: cancel=%d err=%v", memCancelBefore, err)
	}

	// Hide union library (enabled=false) -> must cancel union_refresh, p-union, and p-member!
	doReq(http.MethodPut, "/admin/api/libraries/"+unionLib.ID, `{"enabled":false}`, http.StatusOK)

	var scanCancel, unionPipeCancel, memPipeCancel int
	if err := store.DB().QueryRowContext(ctx, `SELECT cancel_requested FROM scan_runs WHERE id='u-refresh'`).Scan(&scanCancel); err != nil || scanCancel != 1 {
		t.Fatalf("union_refresh scan not canceled on hide: cancel=%d err=%v", scanCancel, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT cancel_requested FROM pipeline_runs WHERE id='p-union'`).Scan(&unionPipeCancel); err != nil || unionPipeCancel != 1 {
		t.Fatalf("union pipeline not canceled on hide: cancel=%d err=%v", unionPipeCancel, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT cancel_requested FROM pipeline_runs WHERE id='p-member'`).Scan(&memPipeCancel); err != nil || memPipeCancel != 1 {
		t.Fatalf("member pipeline not canceled on union hide: cancel=%d err=%v", memPipeCancel, err)
	}
}

func TestW2AReadShelfAppJSModularConcatAndFallback(t *testing.T) {
	t.Run("concatenates static/ui/src/*.js in lexicographical order with newline", func(t *testing.T) {
		fsys := fstest.MapFS{
			"static/ui/app.js":          &fstest.MapFile{Data: []byte("console.log('legacy');")},
			"static/ui/src/10-views.js": &fstest.MapFile{Data: []byte("const views = 3;")},
			"static/ui/src/01-core.js":  &fstest.MapFile{Data: []byte("const core = 1;")},
			"static/ui/src/02-api.js":   &fstest.MapFile{Data: []byte("const api = 2;")},
			"static/ui/src/README.md":   &fstest.MapFile{Data: []byte("# ignored non-js")},
			"static/ui/src/sub/skip.js": &fstest.MapFile{Data: []byte("const ignored = true;")},
		}
		got, err := readShelfAppJSFromFS(fsys)
		if err != nil {
			t.Fatalf("readShelfAppJSFromFS: %v", err)
		}
		want := "const core = 1;\nconst api = 2;\nconst views = 3;"
		if string(got) != want {
			t.Fatalf("concatenated app.js = %q, want %q", string(got), want)
		}
		sum := sha256.Sum256([]byte(want))
		wantHash := fmt.Sprintf("%x", sum[:6])
		if gotHash := shortAssetHash(got); gotHash != wantHash {
			t.Fatalf("shortAssetHash = %q, want %q", gotHash, wantHash)
		}
		asset := newUIAsset(got, staticContentType("app.js"))
		if asset.etag == "" || !bytes.Equal(asset.data, got) {
			t.Fatalf("newUIAsset failed for concatenated app.js: etag=%q", asset.etag)
		}
	})

	t.Run("falls back to static/ui/app.js when src has no js files", func(t *testing.T) {
		fsys := fstest.MapFS{
			"static/ui/app.js":        &fstest.MapFile{Data: []byte("console.log('fallback-no-js');")},
			"static/ui/src/README.md": &fstest.MapFile{Data: []byte("# empty src dir")},
		}
		got, err := readShelfAppJSFromFS(fsys)
		if err != nil {
			t.Fatalf("readShelfAppJSFromFS: %v", err)
		}
		if string(got) != "console.log('fallback-no-js');" {
			t.Fatalf("got %q, want fallback", string(got))
		}
	})

	t.Run("falls back to static/ui/app.js when src directory is absent", func(t *testing.T) {
		fsys := fstest.MapFS{
			"static/ui/app.js": &fstest.MapFile{Data: []byte("console.log('fallback-no-dir');")},
		}
		got, err := readShelfAppJSFromFS(fsys)
		if err != nil {
			t.Fatalf("readShelfAppJSFromFS: %v", err)
		}
		if string(got) != "console.log('fallback-no-dir');" {
			t.Fatalf("got %q, want fallback", string(got))
		}
	})

	t.Run("embedded readShelfAppJS matches shelfAssetHashes and loadUIAsset", func(t *testing.T) {
		got, err := readShelfAppJS()
		if err != nil {
			t.Fatalf("readShelfAppJS: %v", err)
		}
		if len(got) == 0 {
			t.Fatal("readShelfAppJS returned empty bytes")
		}
		if shelfAssetHashes["app.js"] != shortAssetHash(got) {
			t.Fatalf("shelfAssetHashes[app.js]=%q, want %q", shelfAssetHashes["app.js"], shortAssetHash(got))
		}
		asset, err := loadUIAsset("app.js")
		if err != nil || !bytes.Equal(asset.data, got) {
			t.Fatalf("loadUIAsset(app.js) mismatch: err=%v len=%d want=%d", err, len(asset.data), len(got))
		}
	})
}
