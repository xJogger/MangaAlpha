package httpserver

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

const koboFixturePassword = "fixture-only-password"

type koboHTTPFixture struct {
	t       *testing.T
	server  *Server
	store   *database.Store
	bangumi *bangumi.Service
}

func newKoboHTTPFixture(t *testing.T) koboHTTPFixture {
	t.Helper()
	server, store, bgm := newV27TestServer(t, "")
	service, err := kobo.NewService(t.Context(), server.runtime.DataDir, store, server.archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	server.WithKobo(service)
	if _, err := store.ClaimAdmin(t.Context(), "fixture-owner", koboFixturePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(t.Context(), kobo.SettingAutoPreconvertEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	return koboHTTPFixture{t, server, store, bgm}
}
func (f koboHTTPFixture) request(method, path, username string, body io.Reader, headers map[string]string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, path, body)
	r.Host = "kobo.example.test"
	r.RemoteAddr = "127.0.0.1:1234"
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	if username != "" {
		r.SetBasicAuth(username, koboFixturePassword)
	}
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	if status >= 0 && w.Code != status {
		f.t.Fatalf("%s returned %d, want %d: %.400s", method, w.Code, status, w.Body.String())
	}
	return w
}
func (f koboHTTPFixture) jsonRequest(method, path, username string, body any, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.request(method, path, username, bytes.NewReader(b), map[string]string{"Content-Type": "application/json"}, status)
}
func koboTestDecode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}
func (f koboHTTPFixture) createDevice(user string, changes map[string]any) (path, id string) {
	f.t.Helper()
	result := koboTestDecode[map[string]any](f.t, f.jsonRequest("POST", "/admin/api/me/kobo/devices", user, changes, 201))
	u, err := url.Parse(result["syncUrl"].(string))
	if err != nil {
		f.t.Fatal(err)
	}
	return u.Path, result["id"].(string)
}
func (f koboHTTPFixture) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.DB().ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f koboHTTPFixture) seedComic(onDisk bool) database.Book {
	f.t.Helper()
	root := f.t.TempDir()
	if err := f.store.UpsertLibrary(f.t.Context(), database.Library{
		ID: "klib", Name: "Fixture comics", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		f.t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('kseries','klib','ks','Fixture comics','',1,?,?,'scan')`, now, now)
	var size int
	if onDisk {
		raw := koboFixtureZip(f.t, map[string][]byte{"1.png": koboFixturePNG(f.t)})
		if err := os.WriteFile(filepath.Join(root, "comic.cbz"), raw, 0o600); err != nil {
			f.t.Fatal(err)
		}
		size = len(raw)
	}
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('kbook','kseries','klib','comic.cbz','','Comic.cbz',?,'',1,?,?,'scan')`, size, now, now)
	if !onDisk {
		f.sql(`INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('kbook','fixture',10,'[]',?,?)`, now, now)
	}
	b, err := f.store.BookByID(f.t.Context(), "kbook")
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}
func koboFixtureZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var raw bytes.Buffer
	zw := zip.NewWriter(&raw)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}
func koboFixturePNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 30, 45))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func koboFixtureEPUB(t *testing.T) []byte {
	t.Helper()
	return koboFixtureZip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`),
		"book.opf":               []byte(`<package xmlns:dc="http://purl.org/dc/elements/1.1/"><metadata><dc:title>Fixture Novel</dc:title><dc:creator>Fixture Author</dc:creator><dc:language>en</dc:language></metadata><manifest><item id="text" href="chapter.xhtml" media-type="application/xhtml+xml"/><item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/></manifest><spine><itemref idref="text"/></spine></package>`),
		"chapter.xhtml":          []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Fixture</title></head><body><p>Fixture chapter.</p></body></html>`),
		"cover.png":              koboFixturePNG(t),
	})
}
func (f koboHTTPFixture) upload(user string, content io.Reader, target string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	var preamble bytes.Buffer
	mw := multipart.NewWriter(&preamble)
	if err := mw.WriteField("targetDeviceId", target); err != nil {
		f.t.Fatal(err)
	}
	if _, err := mw.CreateFormFile("file", "fixture.epub"); err != nil {
		f.t.Fatal(err)
	}
	prefix := bytes.Clone(preamble.Bytes())
	preamble.Reset()
	if err := mw.Close(); err != nil {
		f.t.Fatal(err)
	}
	return f.request("POST", "/admin/api/kobo-send/upload", user,
		io.MultiReader(bytes.NewReader(prefix), content, &preamble), map[string]string{"Content-Type": mw.FormDataContentType()}, status)
}
func waitForKobo(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Kobo side effect")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func (f koboHTTPFixture) sync(path, cursor, kind, id string) string {
	f.t.Helper()
	w := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
	type syncItem struct {
		BookEntitlement struct {
			ID        string
			IsRemoved bool
		}
		BookMetadata map[string]any
		ReadingState json.RawMessage
	}
	entries := koboTestDecode[[]map[string]syncItem](f.t, w)
	if kind == "" {
		if len(entries) != 0 {
			f.t.Fatalf("wanted no delta, found %d", len(entries))
		}
	} else if len(entries) != 1 {
		f.t.Fatalf("wanted one delta, found %d", len(entries))
	} else {
		item, ok := entries[0][kind]
		if !ok || item.BookEntitlement.ID != id || item.BookEntitlement.IsRemoved != (kind == "ChangedEntitlement") {
			f.t.Fatal("incorrect entitlement delta")
		}
		if kind == "NewEntitlement" && (len(item.ReadingState) == 0 || item.BookMetadata["CoverImageUrl"] == nil) {
			f.t.Fatal("new entitlement missing reading state or cover")
		}
	}
	if next := w.Header().Get("x-kobo-synctoken"); next != "" {
		return next
	}
	f.t.Fatal("missing sync cursor")
	return ""
}

type koboZeroReader struct{}

func (koboZeroReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }
func assertKoboZipEntry(t *testing.T, raw []byte, name, contains string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil || !strings.Contains(string(b), contains) {
		t.Fatalf("invalid ZIP entry %s", name)
	}
}

type koboFixtureReadFunc func([]byte) (int, error)

func (f koboFixtureReadFunc) Read(p []byte) (int, error) { return f(p) }
