package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makePageFavTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func writePageFavCBZ(t *testing.T, dest string, pages map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range pages {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write cbz: %v", err)
	}
}

func waitForPageFavScan(t *testing.T, mgr *scanner.Manager, runID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err := mgr.Run(context.Background(), runID)
		if err != nil {
			t.Fatalf("scanner.Run(%s): %v", runID, err)
		}
		switch run.Status {
		case "success", "completed":
			return
		case "failed", "canceled":
			t.Fatalf("scan %s ended with status=%s error=%s", runID, run.Status, run.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("scan %s timed out", runID)
}

func TestPageFavoritesEndToEndOfflineAndReassociation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "pf-http.db"))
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
		DataDir: tmpDir,
		Host:    "127.0.0.1",
		Port:    25600,
	}, logger)
	t.Cleanup(srv.Close)

	// Claim admin + create secondary user with access only to libPublic.
	if _, err := store.ClaimAdmin(ctx, "pfadmin", "AdminPass12345!"); err != nil {
		t.Fatal(err)
	}
	adminAPIKey, _, err := store.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "pf-admin-key")
	if err != nil {
		t.Fatal(err)
	}

	pubDir := filepath.Join(tmpDir, "lib-public")
	privDir := filepath.Join(tmpDir, "lib-private")
	page1PNG := makePageFavTestPNG(t, 960, 1440, color.RGBA{R: 20, G: 120, B: 230, A: 255})
	page2PNG := makePageFavTestPNG(t, 1200, 1600, color.RGBA{R: 230, G: 60, B: 90, A: 255})
	privPNG := makePageFavTestPNG(t, 700, 1000, color.RGBA{R: 90, G: 200, B: 90, A: 255})

	origCBZ := filepath.Join(pubDir, "葬送的芙莉莲", "Vol01.cbz")
	writePageFavCBZ(t, origCBZ, map[string][]byte{
		"001.png": page1PNG,
		"002.png": page2PNG,
	})
	// Keep a second series in lib_pub so removing Vol01.cbz does not trip UD-01 empty-root guard.
	writePageFavCBZ(t, filepath.Join(pubDir, "KeepAliveSeries", "Keep01.cbz"), map[string][]byte{
		"001.png": page1PNG,
	})
	writePageFavCBZ(t, filepath.Join(privDir, "AdminNSFW", "Vol01.cbz"), map[string][]byte{
		"001.png": privPNG,
	})

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_pub", Name: "Public", ProviderType: database.ProviderLocal,
		RootCID: "local:" + pubDir, RootPath: pubDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_priv", Name: "Private", ProviderType: database.ProviderLocal,
		RootCID: "local:" + privDir, RootPath: privDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	run1, err := scanMgr.StartLibrary(ctx, "lib_pub", "test")
	if err != nil {
		t.Fatal(err)
	}
	waitForPageFavScan(t, scanMgr, run1.ID)
	run2, err := scanMgr.StartLibrary(ctx, "lib_priv", "test")
	if err != nil {
		t.Fatal(err)
	}
	waitForPageFavScan(t, scanMgr, run2.ID)

	subUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "pfsub",
		Password:          "SubPass12345!",
		AllowedLibraryIDs: []string{"lib_pub"},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	subShowTrue := true
	if _, err := store.UpdateUserPreferences(ctx, subUser.ID, &subShowTrue, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	subAPIKey, _, err := store.CreateAPIKeyForUser(ctx, subUser.ID, "pf-sub-key")
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, target, apiKey string, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rdr)
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Capabilities exposes features.pageFavorites == true and /page-favorites serves SPA HTML (no 404 on hard refresh).
	capRec := doReq(http.MethodGet, "/api/v1/server/capabilities", adminAPIKey, "")
	if capRec.Code != http.StatusOK {
		t.Fatalf("capabilities status=%d body=%s", capRec.Code, capRec.Body.String())
	}
	var capObj struct {
		Features map[string]bool `json:"features"`
	}
	if err := json.Unmarshal(capRec.Body.Bytes(), &capObj); err != nil || !capObj.Features["pageFavorites"] {
		t.Fatalf("expected features.pageFavorites=true, got %+v (err=%v)", capObj.Features, err)
	}
	spaRec := doReq(http.MethodGet, "/page-favorites", adminAPIKey, "")
	if spaRec.Code != http.StatusOK || !strings.Contains(spaRec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /page-favorites SPA status=%d ct=%q", spaRec.Code, spaRec.Header().Get("Content-Type"))
	}

	// Unauthenticated request returns 401.
	if unauth := doReq(http.MethodGet, "/api/v1/page-favorites", "", ""); unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/v1/page-favorites status=%d, want 401", unauth.Code)
	}

	// Look up scanned public & private books.
	pubBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{"lib_pub"}, Size: 10})
	if err != nil {
		t.Fatalf("pubBooks err=%v", err)
	}
	var pubBook database.Book
	for _, b := range pubBooks {
		if b.Name == "Vol01.cbz" {
			pubBook = b
			break
		}
	}
	if pubBook.ID == "" {
		t.Fatalf("Vol01.cbz not found in pubBooks: %+v", pubBooks)
	}
	privBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{"lib_priv"}, Size: 10})
	if err != nil || len(privBooks) != 1 {
		t.Fatalf("privBooks = (%d, %v)", len(privBooks), err)
	}
	privBook := privBooks[0]

	// 2. SubUser cannot favorite a book in admin-only lib_priv -> 404.
	if rec := doReq(http.MethodPost, "/api/v1/books/"+privBook.PublicID()+"/page-favorites", subAPIKey, `{"pageNumber":1}`); rec.Code != http.StatusNotFound {
		t.Fatalf("subUser foreign book favorite status=%d, want 404", rec.Code)
	}

	// 3. Invalid pageNumber / crop validation.
	if rec := doReq(http.MethodPost, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, `{"pageNumber":0}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("pageNumber=0 status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, `{"pageNumber":99}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("pageNumber=99 status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, `{"pageNumber":1,"crop":[0.5,0.5,0.8,0.5]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid crop status=%d, want 400", rec.Code)
	}

	// 4. Create page 2 favorite -> 201 Created; repeat -> 200 OK idempotent.
	createRec := doReq(http.MethodPost, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, `{"pageNumber":2}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST favorite status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createdDTO pageFavoriteDTO
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdDTO); err != nil {
		t.Fatalf("decode DTO: %v", err)
	}
	if createdDTO.ID == "" || createdDTO.PageNumber != 2 || !createdDTO.SourceAvailable ||
		createdDTO.BookID != pubBook.PublicID() || createdDTO.Width != 1200 || createdDTO.Height != 1600 ||
		createdDTO.MimeType != "image/png" || createdDTO.ByteSize != int64(len(page2PNG)) ||
		createdDTO.SeriesTitle != "葬送的芙莉莲" {
		t.Fatalf("unexpected created DTO: %+v", createdDTO)
	}
	dupRec := doReq(http.MethodPost, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, `{"pageNumber":2}`)
	if dupRec.Code != http.StatusOK {
		t.Fatalf("idempotent POST status=%d, want 200", dupRec.Code)
	}

	// 5. GET /api/v1/books/{bookID}/page-favorites returns saved page 2.
	bookListRec := doReq(http.MethodGet, "/api/v1/books/"+pubBook.PublicID()+"/page-favorites", adminAPIKey, "")
	if bookListRec.Code != http.StatusOK || !strings.Contains(bookListRec.Body.String(), createdDTO.ID) {
		t.Fatalf("GET book favorites status=%d body=%s", bookListRec.Code, bookListRec.Body.String())
	}

	// 6. Cross-user isolation: subUser sees 0 items in gallery and gets 404 on admin's thumbnail/image/delete.
	subListRec := doReq(http.MethodGet, "/api/v1/page-favorites", subAPIKey, "")
	if subListRec.Code != http.StatusOK || strings.Contains(subListRec.Body.String(), createdDTO.ID) {
		t.Fatalf("subUser gallery leaked admin favorite: status=%d body=%s", subListRec.Code, subListRec.Body.String())
	}
	for _, path := range []string{createdDTO.ThumbnailURL, createdDTO.ImageURL} {
		if rec := doReq(http.MethodGet, path, subAPIKey, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("subUser GET %s = %d, want 404", path, rec.Code)
		}
	}
	if rec := doReq(http.MethodDelete, "/api/v1/page-favorites/"+createdDTO.ID, subAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("subUser DELETE admin favorite = %d, want 404", rec.Code)
	}

	// 7. Offline survival (UD-01 & UD-03): delete original CBZ + rescan library -> book vanishes,
	//    gallery reports sourceAvailable=false & empty bookId, yet /thumbnail, /image, and ?download=1
	//    all still serve exact bytes with private immutable cache headers and UTF-8 RFC 5987 filename!
	if err := os.Remove(origCBZ); err != nil {
		t.Fatal(err)
	}
	runDel, err := scanMgr.StartLibrary(ctx, "lib_pub", "test-delete")
	if err != nil {
		t.Fatal(err)
	}
	waitForPageFavScan(t, scanMgr, runDel.ID)

	offlineListRec := doReq(http.MethodGet, "/api/v1/page-favorites?page=0&size=200", adminAPIKey, "")
	if offlineListRec.Code != http.StatusOK {
		t.Fatalf("offline gallery status=%d body=%s", offlineListRec.Code, offlineListRec.Body.String())
	}
	var pageResp struct {
		Content       []pageFavoriteDTO `json:"content"`
		Size          int               `json:"size"`
		TotalElements int64             `json:"totalElements"`
	}
	if err := json.Unmarshal(offlineListRec.Body.Bytes(), &pageResp); err != nil {
		t.Fatal(err)
	}
	if pageResp.Size != database.PageFavoritesMaxPageSize || pageResp.TotalElements != 1 || len(pageResp.Content) != 1 {
		t.Fatalf("unexpected offline pageResp: %+v", pageResp)
	}
	if pageResp.Content[0].SourceAvailable || pageResp.Content[0].BookID != "" || pageResp.Content[0].SeriesID != "" {
		t.Fatalf("expected detached offline DTO, got %+v", pageResp.Content[0])
	}

	imgRec := doReq(http.MethodGet, createdDTO.DownloadURL, adminAPIKey, "")
	if imgRec.Code != http.StatusOK || !bytes.Equal(imgRec.Body.Bytes(), page2PNG) {
		t.Fatalf("offline download status=%d bytes=%d want=%d", imgRec.Code, imgRec.Body.Len(), len(page2PNG))
	}
	if cc := imgRec.Header().Get("Cache-Control"); cc != "private, max-age=86400, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if vary := strings.Join(imgRec.Header().Values("Vary"), ", "); !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Authorization") {
		t.Fatalf("Vary = %q", vary)
	}
	if cd := imgRec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment;") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	headThumbRec := doReq(http.MethodHead, createdDTO.ThumbnailURL, adminAPIKey, "")
	if headThumbRec.Code != http.StatusOK || headThumbRec.Body.Len() != 0 {
		t.Fatalf("HEAD thumbnail status=%d bodyLen=%d", headThumbRec.Code, headThumbRec.Body.Len())
	}
	// Verify §3.6 Chromium 160 private image caching: Cookie-only session omits Authorization from Vary.
	adminSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "pfadmin", true, "pf-cookie-test")
	if err != nil {
		t.Fatal(err)
	}
	cookieReq := httptest.NewRequest(http.MethodGet, createdDTO.ThumbnailURL, nil)
	cookieReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSess})
	cookieRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cookieRec, cookieReq)
	if cookieRec.Code != http.StatusOK {
		t.Fatalf("cookie GET thumbnail status=%d", cookieRec.Code)
	}
	if cookieVary := strings.Join(cookieRec.Header().Values("Vary"), ", "); strings.Contains(cookieVary, "Authorization") || !strings.Contains(cookieVary, "Cookie") {
		t.Fatalf("cookie thumbnail Vary = %q, must include Cookie and omit Authorization (§3.6)", cookieVary)
	}
	// Verify §3.1: Basic-auth /image does not mint Set-Cookie (isKomgaMediaPath), and ETag/If-None-Match returns 304.
	basicImgReq := httptest.NewRequest(http.MethodGet, createdDTO.ImageURL, nil)
	basicImgReq.SetBasicAuth("pfadmin", "AdminPass12345!")
	basicImgRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(basicImgRec, basicImgReq)
	if basicImgRec.Code != http.StatusOK {
		t.Fatalf("basic auth GET /image status=%d", basicImgRec.Code)
	}
	if len(basicImgRec.Header().Values("Set-Cookie")) > 0 {
		t.Fatalf("basic auth GET /image must not emit Set-Cookie (§3.1): %v", basicImgRec.Header().Values("Set-Cookie"))
	}
	etag := basicImgRec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag on /image")
	}
	condReq := httptest.NewRequest(http.MethodGet, createdDTO.ImageURL, nil)
	condReq.Header.Set("X-API-Key", adminAPIKey)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match GET /image status=%d, want 304", condRec.Code)
	}

	// 8. HD Wash Auto-Reassociation: drop a new upgraded Vol01_HD.cbz under the same series folder
	//    with >= 2 pages & rescan -> ReassociatePageFavorites automatically revives sourceAvailable=true!
	hdCBZ := filepath.Join(pubDir, "葬送的芙莉莲", "Vol01_HD.cbz")
	writePageFavCBZ(t, hdCBZ, map[string][]byte{
		"001.png": makePageFavTestPNG(t, 1600, 2200, color.RGBA{R: 10, G: 20, B: 30, A: 255}),
		"002.png": makePageFavTestPNG(t, 1600, 2200, color.RGBA{R: 40, G: 50, B: 60, A: 255}),
		"003.png": makePageFavTestPNG(t, 1600, 2200, color.RGBA{R: 70, G: 80, B: 90, A: 255}),
	})
	runReadd, err := scanMgr.StartLibrary(ctx, "lib_pub", "test-readd")
	if err != nil {
		t.Fatal(err)
	}
	waitForPageFavScan(t, scanMgr, runReadd.ID)

	reboundBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{"lib_pub"}, Size: 10})
	if err != nil {
		t.Fatalf("reboundBooks err=%v", err)
	}
	var hdBook database.Book
	for _, b := range reboundBooks {
		if b.Name == "Vol01_HD.cbz" {
			hdBook = b
			break
		}
	}
	if hdBook.ID == "" {
		t.Fatalf("Vol01_HD.cbz not found in reboundBooks: %+v", reboundBooks)
	}
	revivedRec := doReq(http.MethodGet, "/api/v1/page-favorites", adminAPIKey, "")
	var revivedResp struct {
		Content []pageFavoriteDTO `json:"content"`
	}
	if err := json.Unmarshal(revivedRec.Body.Bytes(), &revivedResp); err != nil || len(revivedResp.Content) != 1 {
		t.Fatalf("revived gallery = (%s, %v)", revivedRec.Body.String(), err)
	}
	if !revivedResp.Content[0].SourceAvailable || revivedResp.Content[0].BookID != hdBook.PublicID() {
		t.Fatalf("expected auto-reassociated book %s, got %+v", hdBook.PublicID(), revivedResp.Content[0])
	}

	// 9. Live post-save NSFW flip + NSFW revocation + §3.1 NSFW no-cache guard:
	//    mark series NSFW AFTER admin already saved createdDTO (is_nsfw=0 snapshot):
	//    - admin (ShowNSFW=false) must immediately stop seeing createdDTO in gallery & get 404 on /thumbnail+/image!
	//    - subUser (AllowNSFW=true, ShowNSFW=true) can save page 1 and receives Cache-Control: private, no-cache (NOT immutable!);
	//    - once AllowNSFW is revoked for subUser, gallery hides it AND /thumbnail + /image return 404!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, title, is_nsfw, updated_at)
VALUES(?, '葬送的芙莉莲', 1, '2026-12-28T02:00:00Z')
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1`, hdBook.SeriesID); err != nil {
		t.Fatal(err)
	}
	if rec := doReq(http.MethodGet, "/api/v1/page-favorites", adminAPIKey, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), createdDTO.ID) {
		t.Fatalf("live-flipped NSFW favorite leaked to admin(ShowNSFW=false) gallery: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, createdDTO.ImageURL, adminAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("live-flipped NSFW image leaked to admin(ShowNSFW=false): status=%d, want 404", rec.Code)
	}
	subFavRec := doReq(http.MethodPost, "/api/v1/books/"+hdBook.PublicID()+"/page-favorites", subAPIKey, `{"pageNumber":1}`)
	if subFavRec.Code != http.StatusCreated {
		t.Fatalf("subUser NSFW favorite create status=%d body=%s", subFavRec.Code, subFavRec.Body.String())
	}
	var subFavDTO pageFavoriteDTO
	if err := json.Unmarshal(subFavRec.Body.Bytes(), &subFavDTO); err != nil {
		t.Fatal(err)
	}
	if rec := doReq(http.MethodGet, subFavDTO.ImageURL, subAPIKey, ""); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("NSFW image Cache-Control = %q (status=%d), want private, no-cache (§3.1)", rec.Header().Get("Cache-Control"), rec.Code)
	}
	allowFalse := false
	if _, err := store.UpdateUser(ctx, subUser.ID, database.UpdateUserInput{AllowNSFW: &allowFalse}); err != nil {
		t.Fatal(err)
	}
	if rec := doReq(http.MethodGet, "/api/v1/page-favorites", subAPIKey, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), subFavDTO.ID) {
		t.Fatalf("revoked NSFW favorite leaked in gallery: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, subFavDTO.ThumbnailURL, subAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked NSFW thumbnail status=%d, want 404", rec.Code)
	}
	if rec := doReq(http.MethodGet, subFavDTO.ImageURL, subAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked NSFW image status=%d, want 404", rec.Code)
	}

	// 10. DELETE by book+page respects ShowNSFW (404 while hidden, 204 once enabled) & DELETE by ID.
	if rec := doReq(http.MethodDelete, "/api/v1/books/"+hdBook.PublicID()+"/page-favorites/2", adminAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE NSFW book+page while ShowNSFW=false status=%d, want 404", rec.Code)
	}
	adminShowTrue := true
	if _, err := store.UpdateUserPreferences(ctx, database.PrimaryAdminUserID, &adminShowTrue, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if rec := doReq(http.MethodDelete, "/api/v1/books/"+hdBook.PublicID()+"/page-favorites/2", adminAPIKey, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE by book+page status=%d, want 204", rec.Code)
	}
	if rec := doReq(http.MethodDelete, "/api/v1/page-favorites/"+createdDTO.ID, adminAPIKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second DELETE status=%d, want 404", rec.Code)
	}
}
