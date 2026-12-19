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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

type epubTestFixture struct {
	t        *testing.T
	dir      string
	store    *database.Store
	cache    *cache.Manager
	archives *archive.Service
	thumbs   *thumbnail.Service
	koboSvc  *kobo.Service
	server   *Server
	opens    atomic.Int64
	reads    atomic.Int64
}

type epubCountingReaderAtCloser struct {
	archive.ReaderAtCloser
	reads *atomic.Int64
}

func (r epubCountingReaderAtCloser) ReadAt(p []byte, off int64) (int, error) {
	r.reads.Add(1)
	return r.ReaderAtCloser.ReadAt(p, off)
}

func newEPUBTestFixture(t *testing.T) *epubTestFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "server.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "admin", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := oneonefive.New(store, logger)
	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(store, client, cm, logger)
	t.Cleanup(archives.Close)
	thumbs, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbnails", "series"), dir, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { thumbs.Close() })
	koboSvc, err := kobo.NewService(ctx, dir, store, archives)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)
	srv := New(store, client, nil, cm, archives, thumbs, nil, nil, RuntimeInfo{DataDir: dir}, logger).WithKobo(koboSvc)

	f := &epubTestFixture{
		t:        t,
		dir:      dir,
		store:    store,
		cache:    cm,
		archives: archives,
		thumbs:   thumbs,
		koboSvc:  koboSvc,
		server:   srv,
	}
	f.hookEPUBOpener()
	return f
}

func (f *epubTestFixture) hookEPUBOpener() {
	f.t.Helper()
	type opener = func(context.Context, database.Book) (archive.ReaderAtCloser, int64, error)
	epubField := reflect.ValueOf(f.archives).Elem().FieldByName("epub")
	if !epubField.IsValid() || epubField.IsNil() {
		f.t.Fatal("archive service missing epub field")
	}
	openField := epubField.Elem().FieldByName("open")
	hook := reflect.NewAt(openField.Type(), openField.Addr().UnsafePointer()).Elem()
	orig := hook.Interface().(opener)
	hook.Set(reflect.ValueOf(opener(func(ctx context.Context, book database.Book) (archive.ReaderAtCloser, int64, error) {
		f.opens.Add(1)
		r, sz, err := orig(ctx, book)
		if err != nil {
			return nil, 0, err
		}
		return epubCountingReaderAtCloser{ReaderAtCloser: r, reads: &f.reads}, sz, nil
	})))
}

func (f *epubTestFixture) seedLocalBook(libID, seriesID, bookID, fileName string, raw []byte, nsfw bool) database.Book {
	f.t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	libRoot := filepath.Join(f.dir, "libs", libID)
	if err := os.MkdirAll(filepath.Join(libRoot, seriesID), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, libID, "Lib "+libID, "local:"+libID, libRoot, now, now); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan1')`, seriesID, libID, seriesID, "Series "+seriesID, filepath.ToSlash(filepath.Join("Lib", seriesID)), now, now); err != nil {
		f.t.Fatal(err)
	}
	if nsfw {
		if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,is_nsfw,nsfw_lock,updated_at) VALUES(?,1,1,?)
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1,nsfw_lock=1`, seriesID, now); err != nil {
			f.t.Fatal(err)
		}
	}
	relPath := filepath.ToSlash(filepath.Join(seriesID, fileName))
	if err := os.WriteFile(filepath.Join(libRoot, seriesID, fileName), raw, 0o600); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',1,?,?,'scan1')`, bookID, seriesID, libID, relPath, seriesID, fileName, len(raw), now, now); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
UPDATE series SET books_count=(SELECT count(*) FROM books WHERE series_id=?) WHERE id=?`, seriesID, seriesID); err != nil {
		f.t.Fatal(err)
	}
	b, err := f.store.BookByIDAny(ctx, bookID)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *epubTestFixture) req(user, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = "epub.example.test"
	r.RemoteAddr = "127.0.0.1:4321"
	if user != "" {
		r.SetBasicAuth(user, v33TestPassword)
	}
	if method != http.MethodGet && method != http.MethodHead && !strings.HasPrefix(target, "/kobo/") {
		r.Header.Set("Origin", "http://epub.example.test")
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	return w
}

func epubFixtureJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 36))
	for y := 0; y < 36; y++ {
		for x := 0; x < 24; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildHTTPFixtureEPUB(t *testing.T, entries map[string][]byte, order []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range order {
		method := zip.Deflate
		if name == "mimetype" || strings.HasSuffix(name, ".jpg") {
			method = zip.Store
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entries[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeLightNovelFixtureEPUB(t *testing.T) []byte {
	t.Helper()
	cover := epubFixtureJPEG(t, color.RGBA{220, 80, 60, 255})
	illus := epubFixtureJPEG(t, color.RGBA{60, 140, 220, 255})
	container := `<?xml version="1.0" encoding="UTF-8"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`

	var manifest, spine strings.Builder
	manifest.WriteString(`<item id="cover" href="images/cover.jpg" media-type="image/jpeg" properties="cover-image"/>`)
	entries := map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(container),
		"OEBPS/images/cover.jpg": cover,
	}
	order := []string{"mimetype", "META-INF/container.xml", "OEBPS/content.opf"}
	var imgOrder []string
	imgOrder = append(imgOrder, "OEBPS/images/cover.jpg")

	for i := 1; i <= 8; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="i%d" href="images/ill%d.jpg" media-type="image/jpeg"/>`, i, i))
		manifest.WriteString(fmt.Sprintf(`<item id="p%d" href="text/ill%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="p%d"/>`, i))
		xPath := fmt.Sprintf("OEBPS/text/ill%d.xhtml", i)
		iPath := fmt.Sprintf("OEBPS/images/ill%d.jpg", i)
		entries[xPath] = []byte(fmt.Sprintf(`<html><body><img src="../images/ill%d.jpg"/></body></html>`, i))
		entries[iPath] = illus
		order = append(order, xPath)
		imgOrder = append(imgOrder, iPath)
	}
	text := strings.Repeat("轻小说章节正文内容用于状态跃迁与反误判回归验证。", 90)
	for i := 1; i <= 10; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="c%d" href="text/ch%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="c%d"/>`, i))
		xPath := fmt.Sprintf("OEBPS/text/ch%d.xhtml", i)
		entries[xPath] = []byte(fmt.Sprintf(`<html><body><h1>第%d章</h1><p>%s</p></body></html>`, i, text))
		order = append(order, xPath)
	}
	entries["OEBPS/content.opf"] = []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>轻小说状态跃迁测试</dc:title>
    <dc:creator>作者甲</dc:creator>
    <dc:language>zh</dc:language>
  </metadata>
  <manifest>%s</manifest>
  <spine page-progression-direction="ltr">%s</spine>
</package>`, manifest.String(), spine.String()))
	order = append(order, imgOrder...)
	return buildHTTPFixtureEPUB(t, entries, order)
}

func makeComicMangaFixtureEPUB(t *testing.T, withFontObfuscation, withDRM bool) []byte {
	t.Helper()
	pageImg := epubFixtureJPEG(t, color.RGBA{40, 190, 90, 255})
	container := `<?xml version="1.0" encoding="UTF-8"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Fixed Manga</dc:title>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>
    <item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/>
    <item id="img1" href="images/01.jpg" media-type="image/jpeg"/>
    <item id="font1" href="fonts/embedded.ttf" media-type="font/ttf"/>
  </manifest>
  <spine page-progression-direction="rtl"><itemref idref="p1"/></spine>
</package>`
	entries := map[string][]byte{
		"mimetype":                 []byte("application/epub+zip"),
		"META-INF/container.xml":   []byte(container),
		"OEBPS/content.opf":        []byte(opf),
		"OEBPS/text/p1.xhtml":      []byte(`<html><body><img src="../images/01.jpg"/></body></html>`),
		"OEBPS/images/01.jpg":      pageImg,
		"OEBPS/fonts/embedded.ttf": []byte("font-bytes"),
	}
	order := []string{"mimetype", "META-INF/container.xml"}
	if withFontObfuscation || withDRM {
		var encXML string
		if withDRM {
			encXML = `<?xml version="1.0" encoding="UTF-8"?><encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/><enc:CipherData><enc:CipherReference URI="OEBPS/text/p1.xhtml"/></enc:CipherData></enc:EncryptedData></encryption>`
		} else {
			encXML = `<?xml version="1.0" encoding="UTF-8"?><encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.idpf.org/2008/embedding"/><enc:CipherData><enc:CipherReference URI="OEBPS/fonts/embedded.ttf"/></enc:CipherData></enc:EncryptedData></encryption>`
		}
		entries["META-INF/encryption.xml"] = []byte(encXML)
		order = append(order, "META-INF/encryption.xml")
	}
	order = append(order, "OEBPS/content.opf", "OEBPS/text/p1.xhtml", "OEBPS/fonts/embedded.ttf", "OEBPS/images/01.jpg")
	return buildHTTPFixtureEPUB(t, entries, order)
}

func TestEPUBLightNovelStateTransitionAndAdminForceImages(t *testing.T) {
	t.Parallel()
	f := newEPUBTestFixture(t)
	raw := makeLightNovelFixtureEPUB(t)
	book := f.seedLocalBook("lib-ln", "series-ln", "book-ln", "轻小说.epub", raw, false)

	// 1. Cold Komga detail: mediaProfile=DIVINA, epubDivinaCompatible=true, 0 archive reads.
	coldResp := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID, "", nil)
	if coldResp.Code != http.StatusOK {
		t.Fatalf("cold komga book status=%d body=%s", coldResp.Code, coldResp.Body.String())
	}
	var coldDTO map[string]any
	if err := json.Unmarshal(coldResp.Body.Bytes(), &coldDTO); err != nil {
		t.Fatal(err)
	}
	coldMedia := coldDTO["media"].(map[string]any)
	if coldMedia["mediaProfile"] != "DIVINA" || coldMedia["epubDivinaCompatible"] != true || coldMedia["mediaType"] != "application/epub+zip" {
		t.Fatalf("unexpected cold media DTO: %+v", coldMedia)
	}
	if coldDTO["epubLayout"] != "unknown" || coldDTO["epubModeOverride"] != "auto" || coldDTO["fileDownloadUrl"] != "/api/v1/books/"+book.ID+"/file" {
		t.Fatalf("unexpected cold EPUB fields: %+v", coldDTO)
	}
	if f.opens.Load() != 0 || f.reads.Load() != 0 {
		t.Fatalf("cold Komga book detail must not open EPUB, opens=%d reads=%d", f.opens.Load(), f.reads.Load())
	}

	// 2. First /pages probe: returns 422 EPUB_REFLOW_UNSUPPORTED + fileDownloadUrl, caches cover-image.
	p1 := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID+"/pages", "", nil)
	if p1.Code != http.StatusUnprocessableEntity {
		t.Fatalf("1st /pages status=%d want 422 body=%s", p1.Code, p1.Body.String())
	}
	var errPayload map[string]any
	if err := json.Unmarshal(p1.Body.Bytes(), &errPayload); err != nil {
		t.Fatal(err)
	}
	if errPayload["code"] != "EPUB_REFLOW_UNSUPPORTED" || errPayload["error"] != "EPUB_REFLOW_UNSUPPORTED" ||
		errPayload["fileDownloadUrl"] != "/api/v1/books/"+book.ID+"/file" {
		t.Fatalf("unexpected 422 payload: %+v", errPayload)
	}

	// 3. Second /pages: MUST trigger 0 archive opens and 0 ReadAt calls!
	opensAfterFirst := f.opens.Load()
	readsAfterFirst := f.reads.Load()
	p2 := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID+"/pages", "", nil)
	if p2.Code != http.StatusUnprocessableEntity {
		t.Fatalf("2nd /pages status=%d want 422", p2.Code)
	}
	if f.opens.Load() != opensAfterFirst || f.reads.Load() != readsAfterFirst {
		t.Fatalf("2nd /pages must perform 0 archive reads, opens=%d->%d reads=%d->%d", opensAfterFirst, f.opens.Load(), readsAfterFirst, f.reads.Load())
	}

	// 4. Book thumbnail was automatically cached from OPF cover-image during first open.
	thumb := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID+"/thumbnail?placeholder=0", "", nil)
	if thumb.Code != http.StatusOK || thumb.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected auto-cached EPUB book thumbnail, status=%d ct=%q", thumb.Code, thumb.Header().Get("Content-Type"))
	}

	// 5. Komga /api/v1/books/{id} transitioned cleanly from DIVINA -> EPUB (epubDivinaCompatible=false).
	warmResp := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID, "", nil)
	if warmResp.Code != http.StatusOK {
		t.Fatalf("warm komga book status=%d", warmResp.Code)
	}
	var warmDTO map[string]any
	if err := json.Unmarshal(warmResp.Body.Bytes(), &warmDTO); err != nil {
		t.Fatal(err)
	}
	warmMedia := warmDTO["media"].(map[string]any)
	if warmMedia["mediaProfile"] != "EPUB" || warmMedia["epubDivinaCompatible"] != false || warmMedia["pagesCount"].(float64) != 0 {
		t.Fatalf("expected state transition to mediaProfile=EPUB, got %+v", warmMedia)
	}
	if warmDTO["epubLayout"] != "reflow" || warmDTO["readingDirectionHint"] != "ltr" {
		t.Fatalf("unexpected warm EPUB fields: %+v", warmDTO)
	}

	// 6. Non-admin cannot toggle /admin/api/books/{id}/epub-mode (403).
	if _, err := f.store.CreateUser(context.Background(), database.CreateUserInput{
		Username:          "reader",
		Password:          v33TestPassword,
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-ln"},
		AllowNSFW:         false,
	}); err != nil {
		t.Fatal(err)
	}
	forbid := f.req("reader", http.MethodPost, "/admin/api/books/"+book.ID+"/epub-mode", `{"mode":"force_images"}`, map[string]string{"Content-Type": "application/json"})
	if forbid.Code != http.StatusForbidden {
		t.Fatalf("non-admin epub-mode status=%d want 403", forbid.Code)
	}

	// 7. Admin switches to force_images -> extracts 8 illustration pages.
	forceResp := f.req("admin", http.MethodPost, "/admin/api/books/"+book.ID+"/epub-mode", `{"mode":"force_images"}`, map[string]string{"Content-Type": "application/json"})
	if forceResp.Code != http.StatusOK {
		t.Fatalf("force_images status=%d body=%s", forceResp.Code, forceResp.Body.String())
	}
	var forceBody map[string]any
	if err := json.Unmarshal(forceResp.Body.Bytes(), &forceBody); err != nil {
		t.Fatal(err)
	}
	if forceBody["epubLayout"] != "comic" || forceBody["epubModeOverride"] != "force_images" || forceBody["pageCount"].(float64) != 8 {
		t.Fatalf("unexpected force_images response: %+v", forceBody)
	}
	pagesResp := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID+"/pages", "", nil)
	if pagesResp.Code != http.StatusOK {
		t.Fatalf("forced /pages status=%d body=%s", pagesResp.Code, pagesResp.Body.String())
	}
	var pages []map[string]any
	if err := json.Unmarshal(pagesResp.Body.Bytes(), &pages); err != nil || len(pages) != 8 {
		t.Fatalf("forced /pages len=%d err=%v", len(pages), err)
	}
	page1 := f.req("admin", http.MethodGet, "/api/v1/books/"+book.ID+"/pages/1", "", nil)
	if page1.Code != http.StatusOK || page1.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("forced /pages/1 status=%d ct=%q", page1.Code, page1.Header().Get("Content-Type"))
	}

	// 8. Admin switches back to auto -> restores reflow.
	autoResp := f.req("admin", http.MethodPost, "/admin/api/books/"+book.ID+"/epub-mode", `{"mode":"auto"}`, map[string]string{"Content-Type": "application/json"})
	if autoResp.Code != http.StatusOK {
		t.Fatalf("auto status=%d body=%s", autoResp.Code, autoResp.Body.String())
	}
	var autoBody map[string]any
	if err := json.Unmarshal(autoResp.Body.Bytes(), &autoBody); err != nil {
		t.Fatal(err)
	}
	if autoBody["epubLayout"] != "reflow" || autoBody["epubModeOverride"] != "auto" || autoBody["pageCount"].(float64) != 0 {
		t.Fatalf("unexpected auto restore response: %+v", autoBody)
	}
}

func TestEPUBDRMVsFontObfuscationHTTP(t *testing.T) {
	t.Parallel()
	f := newEPUBTestFixture(t)
	fontBook := f.seedLocalBook("lib-drm", "s-drm", "b-font", "FontObf.epub", makeComicMangaFixtureEPUB(t, true, false), false)
	drmBook := f.seedLocalBook("lib-drm", "s-drm", "b-drm", "Protected.epub", makeComicMangaFixtureEPUB(t, false, true), false)

	// Font obfuscated comic EPUB reads cleanly with RTL header.
	okPages := f.req("admin", http.MethodGet, "/api/v1/books/"+fontBook.ID+"/pages", "", nil)
	if okPages.Code != http.StatusOK {
		t.Fatalf("font-obfuscated /pages status=%d body=%s", okPages.Code, okPages.Body.String())
	}
	if dir := okPages.Header().Get("X-FK115-Reading-Direction"); dir != "rtl" {
		t.Fatalf("X-FK115-Reading-Direction=%q want rtl", dir)
	}
	okImg := f.req("admin", http.MethodGet, "/api/v1/books/"+fontBook.ID+"/pages/1", "", nil)
	if okImg.Code != http.StatusOK {
		t.Fatalf("font-obfuscated /pages/1 status=%d", okImg.Code)
	}

	// DRM EPUB returns 422 EPUB_DRM_UNSUPPORTED with fileDownloadUrl.
	drmPages := f.req("admin", http.MethodGet, "/api/v1/books/"+drmBook.ID+"/pages", "", nil)
	if drmPages.Code != http.StatusUnprocessableEntity {
		t.Fatalf("DRM /pages status=%d want 422 body=%s", drmPages.Code, drmPages.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(drmPages.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["code"] != "EPUB_DRM_UNSUPPORTED" || payload["fileDownloadUrl"] != "/api/v1/books/"+drmBook.ID+"/file" {
		t.Fatalf("unexpected DRM error payload: %+v", payload)
	}
}

func TestEPUBZeroImplicitUnpackingGate(t *testing.T) {
	t.Parallel()
	f := newEPUBTestFixture(t)
	ctx := context.Background()
	epubRaw := makeLightNovelFixtureEPUB(t)
	kepubRaw := makeComicMangaFixtureEPUB(t, false, false)

	b1 := f.seedLocalBook("lib-cold", "s-cold", "b-cold-epub", "ColdNovel.epub", epubRaw, false)
	b2 := f.seedLocalBook("lib-cold", "s-cold", "b-cold-kepub", "ColdManga.kepub.epub", kepubRaw, false)

	// Enable Kobo sync for this series via a Kobo-synced collection.
	col, err := f.store.CreateCollection(ctx, "Kobo Cold", false, []string{"s-cold"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE collections SET kobo_sync=1 WHERE id=?`, col.ID); err != nil {
		t.Fatal(err)
	}
	devResp := f.req("admin", http.MethodPost, "/admin/api/me/kobo/devices", `{"name":"Clara"}`, map[string]string{"Content-Type": "application/json"})
	if devResp.Code != http.StatusCreated {
		t.Fatalf("create kobo device status=%d body=%s", devResp.Code, devResp.Body.String())
	}
	var devBody map[string]any
	if err := json.Unmarshal(devResp.Body.Bytes(), &devBody); err != nil {
		t.Fatal(err)
	}
	syncURL, err := url.Parse(devBody["syncUrl"].(string))
	if err != nil {
		t.Fatal(err)
	}

	// Hit ALL browse / detail / Komga / OPDS / Kobo sync endpoints.
	for _, ep := range []string{
		"/api/v1/series",
		"/api/v1/series/s-cold/books",
		"/api/v1/books/" + b1.ID,
		"/api/v1/books/" + b2.ID,
		"/admin/api/series/s-cold/detail",
		"/admin/api/books/" + b1.ID + "/detail",
		"/admin/api/books/" + b2.ID + "/detail",
		"/opds/v1.2/series/s-cold",
		"/opds/v1.2/books/" + b1.ID,
		"/opds/v1.2/books/" + b2.ID,
		syncURL.Path + "/v1/library/sync",
	} {
		resp := f.req("admin", http.MethodGet, ep, "", nil)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ep, resp.Code, resp.Body.String())
		}
		if ep == "/opds/v1.2/books/"+b1.ID {
			body := resp.Body.String()
			if !strings.Contains(body, `rel="http://opds-spec.org/acquisition"`) ||
				!strings.Contains(body, `type="application/epub+zip"`) ||
				!strings.Contains(body, "/api/v1/books/"+b1.ID+"/file") {
				t.Fatalf("OPDS cold EPUB missing acquisition link: %s", body)
			}
		}
	}

	// Verify Kobo sync did NOT enqueue any background unpacking/conversion jobs for EPUB/KEPUB.
	qStatus := f.koboSvc.Queue.Status()
	if len(qStatus.QueuedJobs) != 0 || qStatus.ActiveJob != nil || qStatus.CompletedCount != 0 || qStatus.FailedCount != 0 {
		t.Fatalf("Kobo sync unexpectedly enqueued EPUB conversion jobs: %+v", qStatus)
	}
	if f.opens.Load() != 0 || f.reads.Load() != 0 {
		t.Fatalf("zero implicit unpacking violated! opens=%d reads=%d (want 0)", f.opens.Load(), f.reads.Load())
	}
}

func TestBookFileEndpointAuthRBACNSFWHeadRangeAndKoboPassthrough(t *testing.T) {
	t.Parallel()
	f := newEPUBTestFixture(t)
	ctx := context.Background()

	epubRaw := makeLightNovelFixtureEPUB(t)
	kepubRaw := makeComicMangaFixtureEPUB(t, false, false)

	pubBook := f.seedLocalBook("lib-pub", "s-pub", "b-pub", "测试轻小说.epub", epubRaw, false)
	kepubBook := f.seedLocalBook("lib-pub", "s-pub", "b-kepub", "测试漫画.kepub.epub", kepubRaw, false)
	nsfwBook := f.seedLocalBook("lib-pub", "s-nsfw", "b-nsfw", "NSFW.epub", epubRaw, true)
	otherBook := f.seedLocalBook("lib-other", "s-other", "b-other", "Other.epub", epubRaw, false)

	if _, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username:          "limited",
		Password:          v33TestPassword,
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-pub"},
		AllowNSFW:         false,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated -> 401.
	if resp := f.req("", http.MethodGet, "/api/v1/books/"+pubBook.ID+"/file", "", nil); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /file status=%d want 401", resp.Code)
	}
	// 2. Unauthorized library -> 404 (anti-enumeration).
	if resp := f.req("limited", http.MethodGet, "/api/v1/books/"+otherBook.ID+"/file", "", nil); resp.Code != http.StatusNotFound {
		t.Fatalf("unauthorized library /file status=%d want 404", resp.Code)
	}
	// 3. NSFW book for non-NSFW user -> 404.
	if resp := f.req("limited", http.MethodGet, "/api/v1/books/"+nsfwBook.ID+"/file", "", nil); resp.Code != http.StatusNotFound {
		t.Fatalf("NSFW /file for restricted user status=%d want 404", resp.Code)
	}

	// 4. HEAD -> 200 with exact headers and empty body.
	headResp := f.req("limited", http.MethodHead, "/api/v1/books/"+pubBook.ID+"/file", "", nil)
	if headResp.Code != http.StatusOK {
		t.Fatalf("HEAD /file status=%d want 200", headResp.Code)
	}
	if ct := headResp.Header().Get("Content-Type"); ct != "application/epub+zip" {
		t.Fatalf("Content-Type=%q want application/epub+zip", ct)
	}
	if cc := headResp.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control=%q want private, no-store", cc)
	}
	if cd := headResp.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment;") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if headResp.Body.Len() != 0 {
		t.Fatalf("HEAD body len=%d want 0", headResp.Body.Len())
	}

	// 5. Range: bytes=0-63 -> 206 Partial Content matching exact first 64 bytes.
	rangeResp := f.req("limited", http.MethodGet, "/api/v1/books/"+pubBook.ID+"/file", "", map[string]string{"Range": "bytes=0-63"})
	if rangeResp.Code != http.StatusPartialContent {
		t.Fatalf("Range /file status=%d want 206", rangeResp.Code)
	}
	if !bytes.Equal(rangeResp.Body.Bytes(), epubRaw[:64]) {
		t.Fatalf("Range body mismatch: got %d bytes", rangeResp.Body.Len())
	}

	// 6. Kobo wireless sync manifest + byte-identical passthrough download + PUT/PATCH reading state.
	col, err := f.store.CreateCollection(ctx, "Kobo EPUB", false, []string{"s-pub"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE collections SET kobo_sync=1 WHERE id=?`, col.ID); err != nil {
		t.Fatal(err)
	}
	devResp := f.req("admin", http.MethodPost, "/admin/api/me/kobo/devices", `{"name":"Libra"}`, map[string]string{"Content-Type": "application/json"})
	if devResp.Code != http.StatusCreated {
		t.Fatalf("create kobo device status=%d body=%s", devResp.Code, devResp.Body.String())
	}
	var devBody map[string]any
	if err := json.Unmarshal(devResp.Body.Bytes(), &devBody); err != nil {
		t.Fatal(err)
	}
	baseURL, err := url.Parse(devBody["syncUrl"].(string))
	if err != nil {
		t.Fatal(err)
	}
	koboBase := baseURL.Path

	syncResp := f.req("", http.MethodGet, koboBase+"/v1/library/sync", "", nil)
	if syncResp.Code != http.StatusOK {
		t.Fatalf("kobo sync status=%d body=%s", syncResp.Code, syncResp.Body.String())
	}
	var syncItems []map[string]any
	if err := json.Unmarshal(syncResp.Body.Bytes(), &syncItems); err != nil {
		t.Fatal(err)
	}
	formats := map[string]string{}
	titles := map[string]string{}
	for _, entry := range syncItems {
		ne, ok := entry["NewEntitlement"].(map[string]any)
		if !ok {
			continue
		}
		meta := ne["BookMetadata"].(map[string]any)
		id := meta["EntitlementId"].(string)
		titles[id] = meta["Title"].(string)
		dls := meta["DownloadUrls"].([]any)
		formats[id] = dls[0].(map[string]any)["Format"].(string)
	}
	pubAlias := database.KoboAliasID("comic", pubBook.ID)
	kepubAlias := database.KoboAliasID("comic", kepubBook.ID)
	for _, alias := range []string{pubAlias, kepubAlias} {
		if len(alias) != 32 || strings.Contains(alias, ":") {
			t.Fatalf("expected 32-char colon-free Kobo short alias ID, got %q", alias)
		}
	}
	if formats[pubAlias] != "EPUB3" || formats[kepubAlias] != "KEPUB" {
		t.Fatalf("unexpected Kobo DownloadUrls formats: %+v (want %s=EPUB3, %s=KEPUB)", formats, pubAlias, kepubAlias)
	}
	if titles[pubAlias] != "测试轻小说" || titles[kepubAlias] != "测试漫画" {
		t.Fatalf("unexpected Kobo stripped titles: %+v", titles)
	}

	// Passthrough downloads return byte-identical original .epub and .kepub.epub bytes (0 EPUB unpacking!)
	// for both v2 32-char short alias IDs and backward-compatible legacy "comic:<id>" paths.
	for _, tc := range []struct {
		name string
		id   string
		want []byte
	}{
		{"EPUB short alias", pubAlias, epubRaw},
		{"KEPUB short alias", kepubAlias, kepubRaw},
		{"EPUB legacy comic: ID", "comic:" + pubBook.ID, epubRaw},
		{"KEPUB legacy comic: ID", "comic:" + kepubBook.ID, kepubRaw},
	} {
		dl := f.req("", http.MethodGet, koboBase+"/v1/books/"+tc.id+"/download", "", nil)
		if dl.Code != http.StatusOK || !bytes.Equal(dl.Body.Bytes(), tc.want) {
			t.Fatalf("Kobo %s passthrough mismatch: status=%d len=%d want %d", tc.name, dl.Code, dl.Body.Len(), len(tc.want))
		}
	}
	if f.opens.Load() != 0 {
		t.Fatalf("Kobo passthrough download must not unpack EPUB, epub opens=%d", f.opens.Load())
	}

	// Kobo PUT reading state (Reading 45% with arbitrary EPUB chapter path on cold EPUB) + PATCH Finished 100%.
	t1 := time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	putBody := fmt.Sprintf(`{"ReadingStates":[{"EntitlementId":"comic:%s","LastModified":"%s","StatusInfo":{"Status":"Reading"},"CurrentBookmark":{"ProgressPercent":45,"Location":{"Type":"KoboSpan","Source":"OEBPS/text/ch04.xhtml","Value":"kobo.12.1"}}}]}`, pubBook.ID, t1)
	putResp := f.req("", http.MethodPut, koboBase+"/v1/library/comic:"+pubBook.ID+"/state", putBody, map[string]string{"Content-Type": "application/json"})
	if putResp.Code != http.StatusOK {
		t.Fatalf("Kobo PUT state status=%d body=%s", putResp.Code, putResp.Body.String())
	}
	getState1 := f.req("", http.MethodGet, koboBase+"/v1/library/comic:"+pubBook.ID+"/state", "", nil)
	if getState1.Code != http.StatusOK {
		t.Fatalf("Kobo GET state status=%d body=%s", getState1.Code, getState1.Body.String())
	}
	var states1 []koboReadingState
	if err := json.Unmarshal(getState1.Body.Bytes(), &states1); err != nil || len(states1) != 1 {
		t.Fatalf("decode state1 err=%v len=%d", err, len(states1))
	}
	if states1[0].StatusInfo.Status != "Reading" || states1[0].CurrentBookmark.ProgressPercent == nil || *states1[0].CurrentBookmark.ProgressPercent != 45 {
		t.Fatalf("unexpected reading state1: %+v", states1[0])
	}

	t2 := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339Nano)
	patchBody := fmt.Sprintf(`{"ReadingStates":[{"EntitlementId":"comic:%s","LastModified":"%s","StatusInfo":{"Status":"Finished"},"CurrentBookmark":{"ProgressPercent":100}}]}`, pubBook.ID, t2)
	patchResp := f.req("", http.MethodPatch, koboBase+"/v1/library/comic:"+pubBook.ID+"/state", patchBody, map[string]string{"Content-Type": "application/json"})
	if patchResp.Code != http.StatusOK {
		t.Fatalf("Kobo PATCH finished state status=%d body=%s", patchResp.Code, patchResp.Body.String())
	}
	getState2 := f.req("", http.MethodGet, koboBase+"/v1/library/comic:"+pubBook.ID+"/state", "", nil)
	var states2 []koboReadingState
	if err := json.Unmarshal(getState2.Body.Bytes(), &states2); err != nil || len(states2) != 1 {
		t.Fatalf("decode state2 err=%v len=%d", err, len(states2))
	}
	if states2[0].StatusInfo.Status != "Finished" || states2[0].CurrentBookmark.ProgressPercent == nil || *states2[0].CurrentBookmark.ProgressPercent != 100 {
		t.Fatalf("unexpected finished state2: %+v", states2[0])
	}
}

func TestBookshelfActivityPreservesProbedEPUBLayoutAndPagesCount(t *testing.T) {
	t.Parallel()
	f := newEPUBTestFixture(t)
	comicBook := f.seedLocalBook("lib-act", "s-act-comic", "b-act-comic", "Vol01.epub", makeComicMangaFixtureEPUB(t, false, false), false)
	reflowBook := f.seedLocalBook("lib-act", "s-act-reflow", "b-act-reflow", "Novel01.epub", makeLightNovelFixtureEPUB(t), false)

	// Probe both EPUBs so books.epub_layout / epub_layout_version / reading_dir_hint and zip_indexes are persisted.
	comicPagesResp := f.req("admin", http.MethodGet, "/api/v1/books/"+comicBook.ID+"/pages", "", nil)
	if comicPagesResp.Code != http.StatusOK {
		t.Fatalf("comic EPUB pages status=%d body=%s", comicPagesResp.Code, comicPagesResp.Body.String())
	}
	reflowPagesResp := f.req("admin", http.MethodGet, "/api/v1/books/"+reflowBook.ID+"/pages", "", nil)
	if reflowPagesResp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("reflow EPUB pages status=%d want 422 body=%s", reflowPagesResp.Code, reflowPagesResp.Body.String())
	}

	// Record in-progress reading state on both EPUBs so both appear in continue-reading and history.
	for _, bookID := range []string{comicBook.ID, reflowBook.ID} {
		progResp := f.req(
			"admin",
			http.MethodPatch,
			"/api/v1/books/"+bookID+"/read-progress",
			`{"page":1,"completed":false}`,
			map[string]string{"Content-Type": "application/json"},
		)
		if progResp.Code != http.StatusNoContent {
			t.Fatalf("patch progress %s status=%d body=%s", bookID, progResp.Code, progResp.Body.String())
		}
	}

	checkEndpoint := func(endpoint string) {
		t.Helper()
		resp := f.req("admin", http.MethodGet, endpoint, "", nil)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", endpoint, resp.Code, resp.Body.String())
		}
		var payload struct {
			Content []struct {
				Primary map[string]any `json:"primary"`
			} `json:"content"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %s: %v", endpoint, err)
		}
		byID := make(map[string]map[string]any, len(payload.Content))
		for _, item := range payload.Content {
			if id, ok := item.Primary["id"].(string); ok {
				byID[id] = item.Primary
			}
		}

		gotComic, ok := byID[comicBook.ID]
		if !ok {
			t.Fatalf("%s missing comic EPUB %s: %+v", endpoint, comicBook.ID, payload.Content)
		}
		comicMedia := gotComic["media"].(map[string]any)
		if gotComic["epubLayout"] != database.EPUBLayoutComic ||
			gotComic["readingDirectionHint"] != "rtl" ||
			comicMedia["mediaProfile"] != "DIVINA" ||
			comicMedia["pagesCount"].(float64) != 1 {
			t.Fatalf("%s comic EPUB mismatch: layout=%v dir=%v media=%+v",
				endpoint, gotComic["epubLayout"], gotComic["readingDirectionHint"], comicMedia)
		}

		gotReflow, ok := byID[reflowBook.ID]
		if !ok {
			t.Fatalf("%s missing reflow EPUB %s: %+v", endpoint, reflowBook.ID, payload.Content)
		}
		reflowMedia := gotReflow["media"].(map[string]any)
		if gotReflow["epubLayout"] != database.EPUBLayoutReflow ||
			gotReflow["readingDirectionHint"] != "ltr" ||
			reflowMedia["mediaProfile"] != "EPUB" ||
			reflowMedia["pagesCount"].(float64) != 0 {
			t.Fatalf("%s reflow EPUB mismatch: layout=%v dir=%v media=%+v",
				endpoint, gotReflow["epubLayout"], gotReflow["readingDirectionHint"], reflowMedia)
		}
	}

	checkEndpoint("/admin/api/bookshelf/continue-reading?size=20")
	checkEndpoint("/admin/api/bookshelf/history?page=0&size=20")
}
