package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type vcHTTPFixture struct {
	srv           *Server
	store         *database.Store
	adminKey      string
	subKey        string
	mixedSeriesID string
	singleSeries  string
	book199ID     string
	bookPackID    string
	book202ID     string
	singlePackID  string
	privPackID    string
	ch1Page1PNG   []byte
	ch2Page1PNG   []byte
}

func (f *vcHTTPFixture) doReq(t *testing.T, apiKey, method, path, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, rdr)
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func setupVirtualChaptersHTTPFixture(t *testing.T) *vcHTTPFixture {
	t.Helper()
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "vc-http.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmpDir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(thumbSvc.Close)
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{
		DataDir: tmpDir, Host: "127.0.0.1", Port: 25600,
	}, logger)
	t.Cleanup(srv.Close)

	if _, err := store.ClaimAdmin(ctx, "vcadmin", "AdminPass12345!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "vc-admin-key")
	if err != nil {
		t.Fatal(err)
	}

	pRed := makePageFavTestPNG(t, 64, 96, color.RGBA{R: 220, G: 30, B: 30, A: 255})
	pOrg := makePageFavTestPNG(t, 64, 96, color.RGBA{R: 220, G: 130, B: 30, A: 255})
	pGrn := makePageFavTestPNG(t, 64, 96, color.RGBA{R: 30, G: 210, B: 40, A: 255})
	pBlu := makePageFavTestPNG(t, 64, 96, color.RGBA{R: 30, G: 60, B: 220, A: 255})
	pPrp := makePageFavTestPNG(t, 64, 96, color.RGBA{R: 150, G: 40, B: 200, A: 255})

	pubDir := filepath.Join(tmpDir, "lib-pub")
	privDir := filepath.Join(tmpDir, "lib-priv")

	// Case 2: Mixed series with normal CBZs flanking a multi-subfolder segmented pack.
	writePageFavCBZ(t, filepath.Join(pubDir, "MixedManga", "199.cbz"), map[string][]byte{
		"001.png": pOrg, "002.png": pBlu,
	})
	writePageFavCBZ(t, filepath.Join(pubDir, "MixedManga", "200-201.cbz"), map[string][]byte{
		"OnePiece/第200话/001.png": pRed,
		"OnePiece/第200话/002.png": pOrg,
		"OnePiece/第201话/001.png": pGrn,
		"OnePiece/第201话/002.png": pBlu,
		"OnePiece/第201话/003.png": pPrp,
		"OnePiece/nested.cbz":    []byte("PK\x03\x04nested"),
		"__MACOSX/._junk.png":    pRed,
	})
	writePageFavCBZ(t, filepath.Join(pubDir, "MixedManga", "202.cbz"), map[string][]byte{
		"001.png": pPrp, "002.png": pRed,
	})
	// Case 1: Entire manga in a single multi-subfolder pack.
	writePageFavCBZ(t, filepath.Join(pubDir, "SinglePackSeries", "all.cbz"), map[string][]byte{
		"Ch01/001.png": pRed, "Ch01/002.png": pOrg,
		"Ch02/001.png": pGrn, "Ch02/002.png": pBlu,
	})
	// Private library pack for RBAC isolation tests.
	writePageFavCBZ(t, filepath.Join(privDir, "SecretSeries", "secret_pack.cbz"), map[string][]byte{
		"S01/001.png": pRed, "S01/002.png": pOrg,
		"S02/001.png": pGrn, "S02/002.png": pBlu,
	})

	for _, lib := range []database.Library{
		{ID: "lib_pub", Name: "Public", ProviderType: database.ProviderLocal, RootCID: "local:" + pubDir, RootPath: pubDir, Enabled: true},
		{ID: "lib_priv", Name: "Private", ProviderType: database.ProviderLocal, RootCID: "local:" + privDir, RootPath: privDir, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		run, err := scanMgr.StartLibrary(ctx, lib.ID, "test")
		if err != nil {
			t.Fatal(err)
		}
		waitForPageFavScan(t, scanMgr, run.ID)
	}

	subUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "vcsub", Password: "SubPass12345!",
		AllowedLibraryIDs: []string{"lib_pub"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	subKey, _, err := store.CreateAPIKeyForUser(ctx, subUser.ID, "vc-sub-key")
	if err != nil {
		t.Fatal(err)
	}

	f := &vcHTTPFixture{
		srv: srv, store: store, adminKey: adminKey, subKey: subKey,
		ch1Page1PNG: pRed, ch2Page1PNG: pGrn,
	}
	f.resolveSeededIDs(t)
	return f
}

func (f *vcHTTPFixture) resolveSeededIDs(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	seriesList, _, err := f.store.SeriesPage(ctx, database.SeriesQuery{Unpaged: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range seriesList {
		books, _, err := f.store.BooksPage(ctx, database.BookQuery{SeriesID: s.ID, Unpaged: true})
		if err != nil {
			t.Fatal(err)
		}
		switch s.Name {
		case "MixedManga":
			f.mixedSeriesID = s.PublicID()
			for _, b := range books {
				switch b.Name {
				case "199.cbz":
					f.book199ID = b.PublicID()
				case "200-201.cbz":
					f.bookPackID = b.PublicID()
				case "202.cbz":
					f.book202ID = b.PublicID()
				}
			}
		case "SinglePackSeries":
			f.singleSeries = s.PublicID()
			if len(books) == 1 {
				f.singlePackID = books[0].PublicID()
			}
		case "SecretSeries":
			if len(books) == 1 {
				f.privPackID = books[0].PublicID()
			}
		}
	}
	if f.mixedSeriesID == "" || f.bookPackID == "" || f.singlePackID == "" || f.privPackID == "" {
		t.Fatalf("failed to resolve seeded IDs: %+v", f)
	}
}

func decodeHTTPJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON map (%d): %v body=%s", rec.Code, err, rec.Body.String())
	}
	return out
}

func TestVirtualChaptersZeroUnpackLazyFirstReadAndExplicitParse(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)
	ctx := t.Context()

	revStart, err := f.store.CatalogRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Read-only endpoints MUST perform zero implicit archive unpacking (UD-01) and zero catalog rev bump.
	for _, path := range []string{
		"/api/v1/series/" + f.mixedSeriesID + "/books",
		"/api/v1/series/" + f.mixedSeriesID + "/books?collapseVirtualPacks=true",
		"/admin/api/series/" + f.mixedSeriesID + "/detail?includeMaint=0",
		"/api/v1/books/" + f.bookPackID + "/virtual-chapters",
		"/opds/v1.2/series/" + f.mixedSeriesID,
	} {
		rec := f.doReq(t, f.adminKey, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	var zipCount, vcCount int
	_ = f.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM zip_indexes`).Scan(&zipCount)
	_ = f.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM book_virtual_chapters`).Scan(&vcCount)
	if zipCount != 0 || vcCount != 0 {
		t.Fatalf("read-only endpoints implicitly unpacked archive: zip_indexes=%d book_virtual_chapters=%d", zipCount, vcCount)
	}
	if revNow, _ := f.store.CatalogRevision(ctx); revNow != revStart {
		t.Fatalf("read-only endpoints bumped catalog revision %d -> %d", revStart, revNow)
	}

	// 2. First-read lazy detection (4.2A): GET /books/{pack}/pages detects 2 chapters with 0 catalog bump.
	recPages := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+f.bookPackID+"/pages", "", nil)
	if recPages.Code != http.StatusOK {
		t.Fatalf("GET pack pages = %d body=%s", recPages.Code, recPages.Body.String())
	}
	var pages []map[string]any
	if err := json.Unmarshal(recPages.Body.Bytes(), &pages); err != nil || len(pages) != 5 {
		t.Fatalf("pack pages len=%d err=%v, want 5", len(pages), err)
	}
	recVCs := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+f.bookPackID+"/virtual-chapters", "", nil)
	if recVCs.Code != http.StatusOK {
		t.Fatalf("GET virtual-chapters = %d body=%s", recVCs.Code, recVCs.Body.String())
	}
	var vcs []map[string]any
	if err := json.Unmarshal(recVCs.Body.Bytes(), &vcs); err != nil || len(vcs) != 2 {
		t.Fatalf("lazy virtual chapters len=%d err=%v, want 2", len(vcs), err)
	}
	if vcs[0]["name"] != "第200话" || vcs[1]["name"] != "第201话" {
		t.Fatalf("unexpected chapter titles: %v, %v", vcs[0]["name"], vcs[1]["name"])
	}
	// Flat 199.cbz lazy detection marks single.
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+f.book199ID+"/pages", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET 199.cbz pages = %d", rec.Code)
	}
	if revAfterLazy, _ := f.store.CatalogRevision(ctx); revAfterLazy != revStart {
		t.Fatalf("lazy first-read virtual chapter detection bumped catalog revision %d -> %d", revStart, revAfterLazy)
	}

	// 3. Explicit POST /books/{singlePack}/virtual-chapters/parse (idempotent + force re-parse).
	recParse := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.singlePackID+"/virtual-chapters/parse", `{}`, nil)
	if recParse.Code != http.StatusOK {
		t.Fatalf("POST parse = %d body=%s", recParse.Code, recParse.Body.String())
	}
	parsed := decodeHTTPJSONMap(t, recParse)
	if parsed["state"] != "parsed" || parsed["chapterCount"] != float64(2) {
		t.Fatalf("unexpected parse response: %+v", parsed)
	}
	ch0ID := parsed["chapters"].([]any)[0].(map[string]any)["id"].(string)

	recForce := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.singlePackID+"/virtual-chapters/parse?force=true", `{}`, nil)
	if recForce.Code != http.StatusOK {
		t.Fatalf("POST force parse = %d", recForce.Code)
	}
	forced := decodeHTTPJSONMap(t, recForce)
	if forced["chapters"].([]any)[0].(map[string]any)["id"].(string) != ch0ID {
		t.Fatalf("force re-parse changed vc_id: want %s", ch0ID)
	}
}

func TestVirtualChaptersFlattenedCollapsedNavigationMediaAndProgress(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)

	// Explicitly parse 200-201.cbz pack.
	recParse := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recParse.Code != http.StatusOK {
		t.Fatalf("parse pack = %d body=%s", recParse.Code, recParse.Body.String())
	}
	chapters := decodeHTTPJSONMap(t, recParse)["chapters"].([]any)
	vc1ID := chapters[0].(map[string]any)["id"].(string)
	vc2ID := chapters[1].(map[string]any)["id"].(string)

	// Physical BookByID must strictly reject vc_id (preserves Kobo/retained/canaryprep purity).
	if _, err := f.store.BookByID(t.Context(), vc1ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Store.BookByID(vc1ID) err = %v, want sql.ErrNoRows", err)
	}

	// 1. Default 2A flattened series books list: [199.cbz, 第200话, 第201话, 202.cbz].
	recFlat := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?size=20", "", nil)
	if recFlat.Code != http.StatusOK {
		t.Fatalf("flattened books = %d body=%s", recFlat.Code, recFlat.Body.String())
	}
	flatContent := decodeHTTPJSONMap(t, recFlat)["content"].([]any)
	if len(flatContent) != 4 {
		t.Fatalf("flattened count = %d, want 4", len(flatContent))
	}
	if flatContent[0].(map[string]any)["id"] != f.book199ID ||
		flatContent[1].(map[string]any)["id"] != vc1ID ||
		flatContent[2].(map[string]any)["id"] != vc2ID ||
		flatContent[3].(map[string]any)["id"] != f.book202ID {
		t.Fatalf("unexpected flattened sequence: %+v", flatContent)
	}
	vc1Item := flatContent[1].(map[string]any)
	if vc1Item["virtualChapter"] != true || vc1Item["parentBookId"] != f.bookPackID || vc1Item["packChapterCount"] != float64(2) {
		t.Fatalf("missing virtualChapter DTO metadata: %+v", vc1Item)
	}

	// 2. Collapsed 4.1A view & /admin/api/series/{id}/detail expose virtual pack summary fields.
	for _, path := range []string{
		"/api/v1/series/" + f.mixedSeriesID + "/books?collapseVirtualPacks=true",
		"/admin/api/series/" + f.mixedSeriesID + "/detail?includeMaint=0",
	} {
		rec := f.doReq(t, f.adminKey, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		payload := decodeHTTPJSONMap(t, rec)
		listKey := "content"
		if _, ok := payload["books"]; ok {
			listKey = "books"
		}
		items := payload[listKey].([]any)
		if len(items) != 3 {
			t.Fatalf("%s len = %d, want 3 physical books", path, len(items))
		}
		packDTO := items[1].(map[string]any)
		if packDTO["isVirtualPack"] != true || packDTO["virtualPackParseState"] != "parsed" ||
			packDTO["virtualChapterCount"] != float64(2) || packDTO["virtualResumeChapterId"] != vc1ID {
			t.Fatalf("%s packDTO missing collapsed fields: %+v", path, packDTO)
		}
	}

	// 3. First-class vc_id GET /books/{vc}, /pages, /pages/{n}, HEAD, /thumbnail, /file 409, /readlists, /thumbnails.
	recBoot := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc1ID, "", map[string]string{"X-FK115-Reader-Boot": "1"})
	if recBoot.Code != http.StatusOK {
		t.Fatalf("GET /books/vc1 = %d", recBoot.Code)
	}
	if _, hasOrder := decodeHTTPJSONMap(t, recBoot)["readerSourceOrder"]; !hasOrder {
		t.Fatal("GET /books/vc1 with X-FK115-Reader-Boot missing readerSourceOrder")
	}

	// Cold vc2 thumbnail MUST return 404 (no implicit unpack), then 200 JPEG after reading vc2 page 1!
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/thumbnail", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cold vc2 thumbnail = %d, want 404", rec.Code)
	}
	recP1 := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc1ID+"/pages/1", "", nil)
	if recP1.Code != http.StatusOK || !bytes.Equal(recP1.Body.Bytes(), f.ch1Page1PNG) {
		t.Fatalf("vc1 page 1 mismatch: code=%d len=%d want=%d", recP1.Code, recP1.Body.Len(), len(f.ch1Page1PNG))
	}
	recP2 := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/pages/1", "", nil)
	if recP2.Code != http.StatusOK || !bytes.Equal(recP2.Body.Bytes(), f.ch2Page1PNG) {
		t.Fatalf("vc2 page 1 mismatch: code=%d len=%d want=%d", recP2.Code, recP2.Body.Len(), len(f.ch2Page1PNG))
	}
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc1ID+"/pages/3", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("vc1 out-of-range page 3 = %d, want 404", rec.Code)
	}
	if rec := f.doReq(t, f.adminKey, http.MethodHead, "/api/v1/books/"+vc2ID+"/pages/1", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("HEAD vc2 page 1 = %d, want 200", rec.Code)
	}
	recWarmThumb := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/thumbnail", "", nil)
	if recWarmThumb.Code != http.StatusOK || !strings.HasPrefix(recWarmThumb.Header().Get("Content-Type"), "image/") {
		t.Fatalf("warm vc2 thumbnail = %d ct=%q", recWarmThumb.Code, recWarmThumb.Header().Get("Content-Type"))
	}

	// /file on vc_id MUST return 409 Conflict with parentBookId guidance.
	recFile := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc1ID+"/file", "", nil)
	if recFile.Code != http.StatusConflict {
		t.Fatalf("GET /books/vc1/file = %d, want 409", recFile.Code)
	}
	fileErr := decodeHTTPJSONMap(t, recFile)
	if fileErr["code"] != "VIRTUAL_CHAPTER_FILE_UNAVAILABLE" || fileErr["parentBookId"] != f.bookPackID {
		t.Fatalf("unexpected 409 /file body: %+v", fileErr)
	}
	if rec := f.doReq(t, f.adminKey, http.MethodHead, "/api/v1/books/"+vc1ID+"/file", "", nil); rec.Code != http.StatusConflict {
		t.Fatalf("HEAD /books/vc1/file = %d, want 409", rec.Code)
	}

	for _, okPath := range []string{
		"/api/v1/books/" + vc1ID + "/pages",
		"/api/v1/books/" + vc1ID + "/thumbnails",
		"/api/v1/books/" + vc1ID + "/readlists",
		"/api/v1/books/" + vc1ID + "/load-status?page=1",
		"/api/v1/books/" + vc2ID + "/pages/1?low_bw=1",
		"/books/" + vc1ID,
	} {
		if rec := f.doReq(t, f.adminKey, http.MethodGet, okPath, "", nil); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", okPath, rec.Code)
		}
	}
	recReaderRedirect := f.doReq(t, f.adminKey, http.MethodGet, "/reader/book/"+vc1ID, "", nil)
	wantRedirect := "/reader/series/" + f.mixedSeriesID + "/book/" + vc1ID
	if recReaderRedirect.Code != http.StatusTemporaryRedirect || recReaderRedirect.Header().Get("Location") != wantRedirect {
		t.Fatalf("GET /reader/book/vc1 = %d loc=%q, want 307 %q", recReaderRedirect.Code, recReaderRedirect.Header().Get("Location"), wantRedirect)
	}
	recReader := f.doReq(t, f.adminKey, http.MethodGet, wantRedirect, "", nil)
	if recReader.Code != http.StatusOK && recReader.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET %s = %d, want 200 or 503 (unbuilt reader_dist)", wantRedirect, recReader.Code)
	}

	// 4. Cross-pack seamless /next and /previous chain: 199 -> vc1 -> vc2 -> 202.
	assertNext := func(from, want string) {
		rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+from+"/next", "", nil)
		if want == "" {
			if rec.Code != http.StatusNotFound {
				t.Fatalf("next(%s) = %d, want 404", from, rec.Code)
			}
			return
		}
		if rec.Code != http.StatusOK || decodeHTTPJSONMap(t, rec)["id"] != want {
			t.Fatalf("next(%s) = %d body=%s, want id=%s", from, rec.Code, rec.Body.String(), want)
		}
	}
	assertPrev := func(from, want string) {
		rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+from+"/previous", "", nil)
		if want == "" {
			if rec.Code != http.StatusNotFound {
				t.Fatalf("prev(%s) = %d, want 404", from, rec.Code)
			}
			return
		}
		if rec.Code != http.StatusOK || decodeHTTPJSONMap(t, rec)["id"] != want {
			t.Fatalf("prev(%s) = %d body=%s, want id=%s", from, rec.Code, rec.Body.String(), want)
		}
	}
	assertNext(f.book199ID, vc1ID)
	assertNext(vc1ID, vc2ID)
	assertNext(vc2ID, f.book202ID)
	assertNext(f.book202ID, "")
	assertPrev(f.book202ID, vc2ID)
	assertPrev(vc2ID, vc1ID)
	assertPrev(vc1ID, f.book199ID)
	assertPrev(f.book199ID, "")

	// 5. Progress PATCH + R2 progression PUT/GET + DELETE + Page Favorites coordinate translation.
	if rec := f.doReq(t, f.adminKey, http.MethodPatch, "/api/v1/books/"+vc1ID+"/read-progress", `{"page":2,"completed":true}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("PATCH vc1 progress = %d body=%s", rec.Code, rec.Body.String())
	}
	recCol := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?collapseVirtualPacks=true", "", nil)
	packCol := decodeHTTPJSONMap(t, recCol)["content"].([]any)[1].(map[string]any)
	if packCol["virtualChaptersReadCount"] != float64(1) || packCol["virtualResumeChapterId"] != vc2ID {
		t.Fatalf("collapsed pack progress mismatch: %+v", packCol)
	}

	r2Body := `{"modified":"2027-01-02T01:00:00Z","locator":{"href":"/api/v1/books/` + vc2ID + `/pages/3","locations":{"position":3,"progression":1.0,"totalProgression":1.0}}}`
	if rec := f.doReq(t, f.adminKey, http.MethodPut, "/api/v1/books/"+vc2ID+"/progression", r2Body, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT R2 vc2 progression = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/progression", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET R2 vc2 progression = %d", rec.Code)
	}

	// Page favorite on vc2 chapter-relative page 2 (parent absolute page 4).
	recFav := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+vc2ID+"/page-favorites", `{"pageNumber":2}`, nil)
	if recFav.Code != http.StatusCreated {
		t.Fatalf("POST vc2 page-favorite = %d body=%s", recFav.Code, recFav.Body.String())
	}
	recFavList := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/page-favorites", "", nil)
	if recFavList.Code != http.StatusOK {
		t.Fatalf("GET vc2 page-favorites = %d", recFavList.Code)
	}
	favItems := decodeHTTPJSONMap(t, recFavList)["items"].([]any)
	if len(favItems) != 1 || favItems[0].(map[string]any)["pageNumber"] != float64(2) {
		t.Fatalf("unexpected vc2 page favorites: %+v", favItems)
	}
	if rec := f.doReq(t, f.adminKey, http.MethodDelete, "/api/v1/books/"+vc2ID+"/page-favorites/2", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE vc2 page-favorite = %d", rec.Code)
	}

	// Delete both chapters' progress -> parent progress cleared.
	for _, id := range []string{vc1ID, vc2ID} {
		if rec := f.doReq(t, f.adminKey, http.MethodDelete, "/api/v1/books/"+id+"/read-progress", "", nil); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE progress %s = %d", id, rec.Code)
		}
	}
	recParentProg := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+f.bookPackID+"/read-progress", "", nil)
	if recParentProg.Code != http.StatusOK || strings.TrimSpace(recParentProg.Body.String()) != "null" {
		t.Fatalf("parent progress should be null after clearing chapters, got %d %s", recParentProg.Code, recParentProg.Body.String())
	}
}

func TestVirtualChaptersOPDSAndRBACIsolation(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)

	// Parse both public mixed pack and private pack.
	recPub := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recPub.Code != http.StatusOK {
		t.Fatalf("parse pub pack = %d", recPub.Code)
	}
	vc2ID := decodeHTTPJSONMap(t, recPub)["chapters"].([]any)[1].(map[string]any)["id"].(string)

	recPriv := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.privPackID+"/virtual-chapters/parse", `{}`, nil)
	if recPriv.Code != http.StatusOK {
		t.Fatalf("parse priv pack = %d", recPriv.Code)
	}
	privVCID := decodeHTTPJSONMap(t, recPriv)["chapters"].([]any)[0].(map[string]any)["id"].(string)

	// 1. OPDS v1.2 flattened series feed contains virtual chapters with pse:count and no "Progress: ".
	recFeed := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/series/"+f.mixedSeriesID, "", nil)
	if recFeed.Code != http.StatusOK {
		t.Fatalf("OPDS series feed = %d body=%s", recFeed.Code, recFeed.Body.String())
	}
	xmlBody := recFeed.Body.String()
	if !strings.Contains(xmlBody, vc2ID) || !strings.Contains(xmlBody, "第201话") || !strings.Contains(xmlBody, `pse:count="3"`) {
		t.Fatalf("OPDS series feed missing virtual chapter entries: %s", xmlBody)
	}
	if strings.Contains(xmlBody, "Progress:") {
		t.Fatalf("OPDS summary must never contain Progress: (%s)", xmlBody)
	}

	// OPDS virtual chapter feed, page stream with updateProgress=true, and derived thumbnail.
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/books/"+vc2ID, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("OPDS vc2 feed = %d", rec.Code)
	}
	recOPDSPage := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/books/"+vc2ID+"/pages/0?zero_based=true&updateProgress=true", "", nil)
	if recOPDSPage.Code != http.StatusOK || !bytes.Equal(recOPDSPage.Body.Bytes(), f.ch2Page1PNG) {
		t.Fatalf("OPDS vc2 page 0 = %d len=%d", recOPDSPage.Code, recOPDSPage.Body.Len())
	}
	if rec := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/books/"+vc2ID+"/thumbnail", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("OPDS vc2 warm thumbnail = %d", rec.Code)
	}
	recProg := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+vc2ID+"/read-progress", "", nil)
	if recProg.Code != http.StatusOK || decodeHTTPJSONMap(t, recProg)["page"] != float64(1) {
		t.Fatalf("OPDS updateProgress did not record vc2 page 1: %d %s", recProg.Code, recProg.Body.String())
	}

	// 2. Multi-user RBAC fail-closed isolation: subUser without lib_priv gets 404 on every privVCID route.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/books/" + privVCID},
		{http.MethodGet, "/api/v1/books/" + privVCID + "/pages"},
		{http.MethodGet, "/api/v1/books/" + privVCID + "/pages/1"},
		{http.MethodHead, "/api/v1/books/" + privVCID + "/pages/1"},
		{http.MethodGet, "/api/v1/books/" + privVCID + "/thumbnail"},
		{http.MethodGet, "/api/v1/books/" + privVCID + "/file"},
		{http.MethodGet, "/api/v1/books/" + privVCID + "/read-progress"},
		{http.MethodPatch, "/api/v1/books/" + privVCID + "/read-progress"},
		{http.MethodGet, "/opds/v1.2/books/" + privVCID},
		{http.MethodGet, "/opds/v1.2/books/" + privVCID + "/pages/0"},
	} {
		body := ""
		if tc.method == http.MethodPatch {
			body = `{"page":1}`
		}
		rec := f.doReq(t, f.subKey, tc.method, tc.path, body, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("RBAC leak: subUser %s %s = %d, want 404 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
