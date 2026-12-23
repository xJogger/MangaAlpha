package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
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

func TestKoboHTTPDeviceInitializationAndSync(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	f.seedComic(false)
	owner := "fixture-owner"
	path, deviceID := f.createDevice(owner, map[string]any{"name": "Fixture device"})
	f.request("GET", "/kobo/unknown/v1/initialization", owner, nil, nil, 401)
	w := f.request("GET", path+"/v1/initialization", "", nil, map[string]string{
		"x-kobo-devicemodel": "Kobo Libra Colour", "X-Forwarded-Proto": "https",
	}, 200)
	res := koboTestDecode[map[string]map[string]string](t, w)["Resources"]
	if res["library_sync"] != "https://kobo.example.test"+path+"/v1/library/sync" ||
		!strings.Contains(res["image_url_quality_template"], "{Quality}") || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("invalid initialization resources")
	}
	waitForKobo(t, func() bool {
		d, err := f.store.KoboDeviceByID(t.Context(), deviceID)
		return err == nil && d.DetectedModel == "Kobo Libra Colour" && d.ModelID == ""
	})
	devices := f.jsonRequest("GET", "/admin/api/me/kobo/devices", owner, nil, 200)
	if strings.Contains(devices.Body.String(), "tokenHash") || strings.Contains(devices.Body.String(), "syncUrl") ||
		!strings.Contains(devices.Body.String(), "kobo_libra_colour") {
		t.Fatal("device list leaked a credential or omitted the matched preset")
	}
	created := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Fixture collection", "seriesIds": []string{"kseries"}}, 200))
	collection := "/api/v1/collections/" + created["id"].(string)
	f.jsonRequest("PATCH", collection, owner, map[string]any{"koboSync": true}, 204)
	item := koboTestDecode[map[string]any](t, f.jsonRequest("GET", collection, owner, nil, 200))
	if item["koboSync"] != true {
		t.Fatal("collection opt-in was not saved")
	}
	bookAlias := database.KoboAliasID("comic", "kbook")
	cursor := f.sync(path, "", "NewEntitlement", bookAlias)
	cursor = f.sync(path, cursor, "", "")
	f.jsonRequest("PATCH", "/api/v1/books/kbook/read-progress", owner, map[string]any{"page": 4}, 204)
	stateDelta := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
	states := koboTestDecode[[]struct {
		ChangedReadingState struct{ ReadingState koboReadingState }
	}](t, stateDelta)
	if len(states) != 1 || koboLocationPage(states[0].ChangedReadingState.ReadingState.CurrentBookmark.Location) != 4 {
		t.Fatal("web progress was not sent to the device on its next sync")
	}
	cursor = stateDelta.Header().Get("x-kobo-synctoken")
	f.jsonRequest("PATCH", collection, owner, map[string]any{"koboSync": false}, 204)
	cursor = f.sync(path, cursor, "ChangedEntitlement", bookAlias)
	readList := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/readlists", owner,
		map[string]any{"name": "Fixture readlist", "bookIds": []string{"kbook"}}, 200))
	readListPath := "/api/v1/readlists/" + readList["id"].(string)
	f.jsonRequest("PATCH", readListPath, owner, map[string]any{"koboSync": true}, 204)
	r := koboTestDecode[map[string]any](t, f.jsonRequest("GET", readListPath, owner, nil, 200))
	if r["koboSync"] != true {
		t.Fatal("readlist opt-in was not saved")
	}
	cursor = f.sync(path, cursor, "NewEntitlement", bookAlias)
	devicePath := "/admin/api/me/kobo/devices/" + deviceID
	f.jsonRequest("PATCH", devicePath, owner, map[string]any{"unreadOnly": true, "adoptDetectedModel": true}, 200)
	f.jsonRequest("PATCH", "/api/v1/books/kbook/read-progress", owner, map[string]any{"completed": true}, 204)
	f.sync(path, cursor, "ChangedEntitlement", bookAlias)
	rotated := koboTestDecode[map[string]any](t, f.jsonRequest("POST", devicePath+"/rotate-token", owner, nil, 200))
	f.request("GET", path+"/v1/initialization", "", nil, nil, 401)
	replacement, err := url.Parse(rotated["syncUrl"].(string))
	if err != nil {
		t.Fatal(err)
	}
	f.request("GET", replacement.Path+"/v1/initialization", "", nil, nil, 200)
	f.jsonRequest("DELETE", devicePath, owner, nil, 204)
	f.request("GET", replacement.Path+"/v1/initialization", "", nil, nil, 401)
}

func TestKoboHTTPComicStateLWWAndTracker(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	book := f.seedComic(false)
	owner := "fixture-owner"
	now := time.Now().UTC()
	f.sql(`INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,status,title,total_book_count,is_nsfw,updated_at)
VALUES('kseries',54321,'matched','ENDED','Fixture',1,0,?)`, now.Format(time.RFC3339Nano))
	var notified atomic.Int32
	f.bangumi.SetAPITransportForTest(bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch {
		case r.URL.Path == "/v0/me":
			_, _ = io.WriteString(w, `{"id":42,"username":"fixture","nickname":"Fixture"}`)
		case r.Method == "GET":
			w.WriteHeader(404)
		default:
			notified.Add(1)
			w.WriteHeader(204)
		}
		return w.Result(), nil
	}))
	f.bangumi.SetTrackerDebounceForTest(10 * time.Millisecond)
	f.jsonRequest("PUT", "/admin/api/bangumi/tracker/config", owner,
		map[string]any{"enabled": true, "accessToken": "fixture-pat", "nsfwMode": "skip"}, 200)
	path, _ := f.createDevice(owner, map[string]any{"name": "Fixture device"})
	statePath := path + "/v1/library/comic:kbook/state"
	write := func(at time.Time, status string, percent int) {
		f.jsonRequest("PUT", statePath, "", map[string]any{"ReadingStates": []any{map[string]any{
			"LastModified": at, "StatusInfo": map[string]string{"Status": status},
			"CurrentBookmark": map[string]int{"ProgressPercent": percent},
		}}}, 200)
	}
	f.jsonRequest("PATCH", "/api/v1/books/kbook/read-progress", owner, map[string]any{"page": 2}, 204)
	web, _, err := f.store.BookReadProgress(t.Context(), book.ID)
	if err != nil {
		t.Fatal(err)
	}
	read := func() koboReadingState {
		return koboTestDecode[[]koboReadingState](t, f.request("GET", statePath, "", nil, nil, 200))[0]
	}
	write(web.UpdatedAt.Add(-time.Nanosecond), "Reading", 80)
	if got := read(); *got.CurrentBookmark.ProgressPercent != 20 || koboLocationPage(got.CurrentBookmark.Location) != 2 {
		t.Fatal("older Kobo state overwrote web state")
	}
	write(web.UpdatedAt.Add(time.Nanosecond), "Reading", 60)
	if got := read(); *got.CurrentBookmark.ProgressPercent != 60 || koboLocationPage(got.CurrentBookmark.Location) != 6 {
		t.Fatal("newer Kobo state did not update web page")
	}
	write(web.UpdatedAt.Add(2*time.Nanosecond), "Finished", 10)
	if got := read(); got.StatusInfo.Status != "Finished" || *got.CurrentBookmark.ProgressPercent != 100 {
		t.Fatal("Kobo completion was not saved")
	}
	waitForKobo(t, func() bool { return notified.Load() > 0 })
	f.jsonRequest("DELETE", "/api/v1/books/kbook/read-progress", owner, nil, 204)
	write(web.UpdatedAt, "Reading", 60)
	if read().StatusInfo.Status != "ReadyToRead" {
		t.Fatal("stale state resurrected reset progress")
	}
}

func TestKoboHTTPSendUploadIsolationProgressAndRemoval(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	owner, reader := "fixture-owner", "fixture-reader"
	if _, err := f.store.CreateUser(t.Context(), database.CreateUserInput{Username: reader, Password: koboFixturePassword}); err != nil {
		t.Fatal(err)
	}
	path, device := f.createDevice(reader, map[string]any{"name": "Reader device"})
	otherPath, _ := f.createDevice(reader, map[string]any{"name": "Second reader device"})
	ownerPath, _ := f.createDevice(owner, map[string]any{"name": "Owner device"})
	raw := koboFixtureEPUB(t)
	f.upload(owner, bytes.NewReader(raw), device, 404)
	w := f.upload(reader, bytes.NewReader(raw), device, 201)
	u := koboTestDecode[map[string]any](t, w)
	if u["title"] != "Fixture Novel" || u["authors"] != "Fixture Author" || u["isKepub"] != true || u["hasCover"] != true ||
		u["sizeBytes"].(float64) <= float64(len(raw)) || strings.Contains(w.Body.String(), "filePath") {
		t.Fatal("incorrect upload metadata")
	}
	id := u["id"].(string)
	sendPath := "/admin/api/kobo-send/" + id
	item := "/v1/books/upload:" + id
	f.request("GET", sendPath+"/cover", owner, nil, nil, 404)
	f.jsonRequest("DELETE", sendPath, owner, nil, 404)
	f.request("GET", ownerPath+item+"/download", "", nil, nil, 404)
	f.request("GET", otherPath+item+"/download", "", nil, nil, 404)
	cover := f.request("GET", sendPath+"/cover", reader, nil, nil, 200)
	if cover.Header().Get("Content-Type") != "image/png" || cover.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("invalid protected cover headers")
	}
	uploadAlias := database.KoboAliasID("upload", id)
	cursor := f.sync(path, "", "NewEntitlement", uploadAlias)
	f.sync(otherPath, "", "", "")
	dl := f.request("GET", path+item+"/download", "", nil, nil, 200)
	if dl.Header().Get("Content-Type") != "application/epub+zip" || !strings.Contains(dl.Header().Get("Content-Disposition"), "fixture.kepub.epub") {
		t.Fatal("incorrect EPUB download headers")
	}
	f.request("GET", path+item+"/download", "", nil, map[string]string{"Range": "bytes=0-3"}, 206)
	assertKoboZipEntry(t, dl.Body.Bytes(), "chapter.xhtml", "koboSpan")
	stateURL := path + "/v1/library/upload:" + id + "/state"
	stamp := time.Now().UTC().Truncate(time.Second)
	for _, write := range []struct {
		timeOffset time.Duration
		percent    int
	}{{100 * time.Nanosecond, 45}, {200 * time.Nanosecond, 72}, {150 * time.Nanosecond, 50}} {
		f.jsonRequest("PUT", stateURL, "", map[string]any{
			"LastModified": stamp.Add(write.timeOffset), "StatusInfo": map[string]string{"Status": "Reading"},
			"CurrentBookmark": map[string]any{"ProgressPercent": write.percent, "Location": map[string]string{"Value": "kobo.2.1", "Type": "KoboSpan", "Source": "chapter.xhtml"}},
		}, 200)
	}
	state := koboTestDecode[[]koboReadingState](t, f.request("GET", stateURL, "", nil, nil, 200))[0]
	if *state.CurrentBookmark.ProgressPercent != 72 || !bytes.Contains(state.CurrentBookmark.Location, []byte("kobo.2.1")) || state.EntitlementID != uploadAlias {
		t.Fatal("upload state lost LWW ordering or bookmark")
	}
	list := koboTestDecode[map[string]any](t, f.jsonRequest("GET", "/admin/api/kobo-send", reader, nil, 200))
	if list["usedBytes"] != u["sizeBytes"] || list["maxBookBytes"] != float64(200*koboMiB) || list["quotaBytes"] != float64(5*koboGiB) {
		t.Fatal("unexpected upload limits")
	}
	f.jsonRequest("DELETE", sendPath, reader, nil, 204)
	f.request("GET", path+item+"/download", "", nil, nil, 404)
	f.sync(path, cursor, "ChangedEntitlement", uploadAlias)
	deviceRow, err := f.store.KoboDeviceByTokenHash(t.Context(), koboTokenHash(filepath.Base(path)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := database.WithUserScope(t.Context(), database.UserScope{UserID: deviceRow.UserID})
	row, err := f.store.KoboUploadByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{row.FilePath, row.KepubPath, row.CoverPath} {
		if _, err := os.Stat(filepath.Join(f.server.kobo.UploadsDir, filepath.FromSlash(file))); !os.IsNotExist(err) {
			t.Fatal("an upload file remained after deletion")
		}
	}
	f.sql(`INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at) VALUES('quota',?,'fixture.epub','Fixture','fixture',?,1,1)`,
		deviceRow.UserID, int64(5*koboGiB)-int64(len(raw))+1)
	f.upload(reader, bytes.NewReader(raw), "", 413)
	w = f.upload(owner, io.LimitReader(koboZeroReader{}, 200*koboMiB+1), "", 413)
	if !strings.Contains(w.Body.String(), "KOBO_BOOK_TOO_LARGE") {
		t.Fatal("the default 200 MiB per-book limit was not enforced")
	}
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]int{"kobo_upload_max_book_mib": 1}, 200)
	f.upload(owner, io.LimitReader(koboZeroReader{}, koboMiB+1), "", 413)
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

func TestKoboCacheLimitInvalidatesAdminCacheUsage(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	maxBytes := func() int64 {
		t.Helper()
		rec := f.request(http.MethodGet, "/admin/api/cache", owner, nil, nil, http.StatusOK)
		return koboTestDecode[struct {
			KoboCache struct{ MaxBytes int64 }
		}](t, rec).KoboCache.MaxBytes
	}
	if got := maxBytes(); got != 10*koboGiB {
		t.Fatalf("initial koboCache.maxBytes = %d, want %d", got, 10*koboGiB)
	}
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]int{"kobo_cache_max_gib": 2}, http.StatusOK)
	if got := maxBytes(); got != 2*koboGiB {
		t.Fatalf("updated koboCache.maxBytes = %d, want %d", got, 2*koboGiB)
	}
}

func TestKoboHTTPDownloadPriorityAndAdminCompatibility(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	f.seedComic(true)
	owner := "fixture-owner"
	path, _ := f.createDevice(owner, map[string]any{"name": "Fixture device"})
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{
		"kobo_convert_qps": 6, "kobo_cache_max_gib": 2, "kobo_base_url": "https://reader.example.test/shelf/",
	}, 200)
	w := f.request("GET", path+"/v1/initialization", "", nil, nil, 200)
	resources := koboTestDecode[map[string]map[string]string](t, w)["Resources"]
	if resources["library_sync"] != "https://reader.example.test/shelf"+path+"/v1/library/sync" {
		t.Fatal("configured base URL was not used")
	}
	if resources["image_host"] != "https://reader.example.test" {
		t.Fatalf("image_host = %q, want pure origin https://reader.example.test", resources["image_host"])
	}
	// Offline compatibility is enabled by default and stub endpoints always return 200 OK.
	f.request("POST", path+"/v1/auth/device", "", nil, nil, 200)
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_offline_compat_enabled": true, "kobo_base_url": ""}, 200)
	for _, ep := range []string{"auth/device", "auth/refresh", "analytics/gettests", "analytics/event"} {
		f.request("POST", path+"/v1/"+ep, "", nil, nil, 200)
	}
	for _, ep := range []string{"user/profile", "user/loyalty/benefits", "deals", "library/tags", "user/wishlist", "user/recommendations", "analytics/gettests"} {
		f.request("GET", path+"/v1/"+ep, "", nil, nil, 200)
	}
	patch := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/admin/api/me/kobo/kobopatch", owner, map[string]string{
		"firmwareVersion": "4.38.12345", "apiEndpoint": "https://reader.example.test" + path,
	}, 200))
	yaml := patch["yaml"].(string)
	if !strings.Contains(yaml, `\0"`) || strings.ContainsRune(yaml, 0) || !strings.Contains(patch["configuration"].(string), path) {
		t.Fatal("kobopatch termination or configuration missing")
	}
	for _, line := range strings.Split(yaml, "\n") {
		if strings.TrimRight(line, " \t") != line {
			t.Fatal("YAML contains trailing whitespace")
		}
	}
	f.jsonRequest("POST", "/admin/api/me/kobo/kobopatch", owner, map[string]string{
		"firmwareVersion": "4.38.12345\nExtra", "apiEndpoint": "https://reader.example.test",
	}, 400)
	started, release, pending := make(chan struct{}), make(chan struct{}), make(chan struct{})
	q := f.server.kobo.Queue
	block := kobo.Job{Key: kobo.CacheKey{BookID: "active", ProfileHash: "fixture"}, Convert: func(ctx context.Context, w io.Writer, _ func(context.Context) error) error {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err := io.WriteString(w, "active")
		return err
	}}
	if err := q.Enqueue(block); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := q.Enqueue(kobo.Job{Key: kobo.CacheKey{BookID: "pending", ProfileHash: "fixture"}, Convert: func(ctx context.Context, w io.Writer, _ func(context.Context) error) error {
		close(pending)
		<-ctx.Done()
		return ctx.Err()
	}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("GET", path+"/v1/books/comic:kbook/download", nil)
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, req)
		done <- w
	}()
	waitForKobo(t, func() bool {
		jobs := q.Status().QueuedJobs
		return len(jobs) == 2 && jobs[0].BookID == "kbook"
	})
	close(release)
	select {
	case w := <-done:
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), ".kepub.epub") {
			t.Fatalf("comic download failed with %d: %s", w.Code, w.Body.String())
		}
		assertKoboZipEntry(t, w.Body.Bytes(), "OEBPS/page-1.xhtml", "kobo.1.1")
	case <-time.After(5 * time.Second):
		t.Fatal("explicit download did not jump pending conversion")
	}
	<-pending
	f.request("GET", path+"/v1/books/kbook/download", "", nil, nil, 200)
	status := koboTestDecode[map[string]map[string]any](t, f.jsonRequest("GET", "/admin/api/kobo/queue", owner, nil, 200))["koboQueue"]
	stats := koboTestDecode[map[string]json.RawMessage](t, f.jsonRequest("GET", "/admin/api/cache", owner, nil, 200))
	if status["qps"] != float64(6) || !bytes.Contains(stats["koboCache"], []byte("2147483648")) {
		t.Fatal("Kobo queue or cache settings did not hot update")
	}
	f.jsonRequest("DELETE", "/admin/api/cache/kobo", owner, nil, 204)
	if f.server.kobo.Cache.Stats().FileCount != 0 {
		t.Fatal("Kobo cache was not cleared")
	}
}

func TestKoboHTTPSyncPaginationAndCursorRetry(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	path, deviceID := f.createDevice("fixture-owner", map[string]any{"name": "Fixture device"})
	f.sql(`WITH RECURSIVE fixture(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM fixture WHERE n < ?)
INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at)
SELECT printf('fixture-%03d',n),?,'fixture.epub','Fixture','fixture',1,1,1 FROM fixture`,
		koboSyncPageSize+2, database.PrimaryAdminUserID)
	first := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": "e30="}, 200)
	cursor := first.Header().Get("x-kobo-synctoken")
	if cursor == "" || first.Header().Get("x-kobo-sync") != "continue" ||
		len(koboTestDecode[[]json.RawMessage](t, first)) != koboSyncPageSize {
		t.Fatal("invalid first sync page")
	}
	retry := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": "e30="}, 200)
	if retry.Header().Get("x-kobo-synctoken") != cursor || !bytes.Equal(first.Body.Bytes(), retry.Body.Bytes()) {
		t.Fatal("retry did not return the same first page")
	}
	second := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
	if second.Header().Get("x-kobo-sync") != "" || len(koboTestDecode[[]json.RawMessage](t, second)) != 2 {
		t.Fatal("second sync page did not contain the remaining entitlements")
	}
	f.sync(path, second.Header().Get("x-kobo-synctoken"), "", "")
	device, err := f.store.KoboDeviceByID(t.Context(), deviceID)
	if err != nil || device.LastSyncAt == 0 || device.SyncPointJSON == "{}" {
		t.Fatal("device checkpoint was not persisted")
	}
	degraded := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": "not_base64"}, 200)
	if degraded.Header().Get("x-kobo-sync") != "continue" || len(koboTestDecode[[]json.RawMessage](t, degraded)) != koboSyncPageSize {
		t.Fatal("malformed sync token did not degrade gracefully to full sync")
	}
}

func TestKoboHTTPFullSyncWithoutCursorPaginatesAndReplays(t *testing.T) {
	t.Parallel()
	for _, removed := range []int{1, koboSyncPageSize + 1} {
		t.Run(fmt.Sprintf("remove %d", removed), func(t *testing.T) {
			f := newKoboHTTPFixture(t)
			path, deviceID := f.createDevice("fixture-owner", map[string]any{"name": "Fixture device"})
			const total = koboSyncPageSize + 2
			f.sql(`WITH RECURSIVE fixture(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM fixture WHERE n < ?)
INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at)
SELECT printf('fixture-%03d',n),?,'fixture.epub','Fixture','fixture',1,1,1 FROM fixture`,
				total, database.PrimaryAdminUserID)

			url := path + "/v1/library/sync"
			get := func(cursor string) *httptest.ResponseRecorder {
				return f.request("GET", url, "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
			}
			type syncItem struct {
				BookEntitlement struct {
					ID        string
					IsRemoved bool
				}
			}
			checkPages := func(removed int) string {
				t.Helper()
				first := get("")
				cursor := first.Header().Get("x-kobo-synctoken")
				firstItems := koboTestDecode[[]map[string]syncItem](t, first)
				if cursor == "" || first.Header().Get("x-kobo-sync") != "continue" || len(firstItems) != koboSyncPageSize {
					t.Fatal("invalid cursorless first page")
				}
				if removed <= koboSyncPageSize {
					rows, err := f.store.ListKoboEntitlements(t.Context(), deviceID)
					if err != nil || len(rows) != koboSyncPageSize {
						t.Fatalf("first page committed %d entitlements: %v", len(rows), err)
					}
				}
				retry := get("")
				if retry.Header().Get("x-kobo-synctoken") != cursor || retry.Header().Get("x-kobo-sync") != "continue" ||
					!bytes.Equal(first.Body.Bytes(), retry.Body.Bytes()) {
					t.Fatal("cursorless retry changed the first page")
				}
				second := get(cursor)
				secondItems := koboTestDecode[[]map[string]syncItem](t, second)
				if second.Header().Get("x-kobo-sync") != "" || len(secondItems) != total-koboSyncPageSize {
					t.Fatal("second sync page did not contain the remaining entitlements")
				}
				want := make(map[string]string, total)
				for n := 1; n <= total; n++ {
					kind := "NewEntitlement"
					if n <= removed {
						kind = "ChangedEntitlement"
					}
					want[database.KoboAliasID("upload", fmt.Sprintf("fixture-%03d", n))] = kind
				}
				for _, item := range append(firstItems, secondItems...) {
					for kind, change := range item {
						e := change.BookEntitlement
						if want[e.ID] != kind || e.IsRemoved != (kind == "ChangedEntitlement") {
							t.Fatalf("unexpected or duplicate entitlement: %s %+v", kind, e)
						}
						delete(want, e.ID)
					}
				}
				if len(want) != 0 {
					t.Fatalf("missing %d entitlements", len(want))
				}
				return second.Header().Get("x-kobo-synctoken")
			}

			checkPages(0)
			f.sql(`UPDATE kobo_uploads SET deleted_at=2 WHERE user_id=? AND id<=?`,
				database.PrimaryAdminUserID, fmt.Sprintf("fixture-%03d", removed))
			cursor := checkPages(removed)
			f.sync(path, cursor, "", "")
		})
	}
}

func TestKoboUploadDiskQuotaIncludesAllFilesAndSerializesUploads(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	raw := koboFixtureEPUB(t)
	w := f.upload(owner, bytes.NewReader(raw), "", 201)
	sample := koboTestDecode[struct {
		ID        string
		SizeBytes int64
	}](t, w)
	ctx := t.Context()
	upload, err := f.store.KoboUploadByID(ctx, sample.ID)
	if err != nil {
		t.Fatal(err)
	}
	var actual int64
	for _, path := range []string{upload.FilePath, upload.KepubPath, upload.CoverPath} {
		wantPrefix := database.PrimaryAdminUserID + "/" + upload.ID + "/"
		if !strings.HasPrefix(path, wantPrefix) || strings.Contains(path, "\\") {
			t.Fatalf("invalid stored upload path: %q", path)
		}
		info, err := os.Stat(filepath.Join(f.server.kobo.UploadsDir, filepath.FromSlash(path)))
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing retained upload file: %v", err)
		}
		actual += info.Size()
	}
	if sample.SizeBytes != actual || upload.SizeBytes != actual || actual <= int64(len(raw)) {
		t.Fatalf("recorded size %d / %d, disk usage %d", sample.SizeBytes, upload.SizeBytes, actual)
	}
	f.sql(`UPDATE kobo_uploads SET size_bytes=? WHERE id=?`, len(raw), sample.ID)
	f.server.koboUploadAccounts.Delete(database.PrimaryAdminUserID) // Simulate a server opening legacy upload rows.
	list := koboTestDecode[struct{ UsedBytes int64 }](t, f.request("GET", "/admin/api/kobo-send", owner, nil, nil, 200))
	if list.UsedBytes != actual {
		t.Fatalf("legacy upload accounted for %d bytes, want %d", list.UsedBytes, actual)
	}
	f.jsonRequest("DELETE", "/admin/api/kobo-send/"+sample.ID, owner, nil, 204)
	if used, err := f.store.UserKoboUploadBytes(ctx); err != nil || used != 0 {
		t.Fatalf("deletion left %d reserved bytes: %v", used, err)
	}

	dir := filepath.Join(f.server.kobo.UploadsDir, database.PrimaryAdminUserID)
	// Seed a quota balance so the original and cover fit, but conversion does not.
	balance := 5*koboGiB - actual + 1
	f.sql(`INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at)
VALUES('quota-fixture',?,'fixture.epub','Fixture','fixture',?,1,1)`, database.PrimaryAdminUserID, balance)
	rejected := f.upload(owner, bytes.NewReader(raw), "", 413)
	if !strings.Contains(rejected.Body.String(), "KOBO_QUOTA_EXCEEDED") {
		t.Fatal("conversion did not enforce quota")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("failed conversion left files: %d directories, %v", len(entries), err)
	}

	f.sql(`UPDATE kobo_uploads SET size_bytes=? WHERE id='quota-fixture'`, balance-1)
	entered, release := make(chan struct{}), make(chan struct{})
	results := make(chan int, 2)
	go func() {
		reader := io.MultiReader(koboFixtureReadFunc(func([]byte) (int, error) {
			close(entered)
			<-release
			return 0, io.EOF
		}), bytes.NewReader(raw))
		results <- f.upload(owner, reader, "", -1).Code
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		<-results
		t.Fatal("first upload did not reach the file body")
	}
	secondRead := make(chan struct{})
	go func() {
		reader := io.MultiReader(koboFixtureReadFunc(func([]byte) (int, error) {
			close(secondRead)
			return 0, io.EOF
		}), bytes.NewReader(raw))
		results <- f.upload(owner, reader, "", -1).Code
	}()
	select {
	case <-secondRead:
		t.Error("second upload read its body while the first held the user quota")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	one, two := <-results, <-results
	if min(one, two) != 201 || max(one, two) != 413 {
		t.Fatalf("concurrent upload statuses: %d, %d", one, two)
	}
	if used, err := f.store.UserKoboUploadBytes(ctx); err != nil || used != 5*koboGiB {
		t.Fatalf("concurrent accounted usage = %d, err=%v", used, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("unexpected retained upload directories: %v, %v", entries, err)
	}
	files, err := os.ReadDir(filepath.Join(dir, entries[0].Name()))
	if err != nil || len(files) != 3 {
		t.Fatalf("unexpected retained files: %v, %v", files, err)
	}
}

type koboFixtureReadFunc func([]byte) (int, error)

func (f koboFixtureReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestKoboSplitComicProgressRoundTrip(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	book := f.seedComic(false)
	lib, err := f.store.Library(t.Context(), book.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	var wide bytes.Buffer
	if err := png.Encode(&wide, image.NewGray(image.Rect(0, 0, 90, 45))); err != nil {
		t.Fatal(err)
	}
	comic := koboFixtureZip(t, map[string][]byte{
		"1.png": wide.Bytes(), "2.png": koboFixturePNG(t), "3.png": wide.Bytes(),
	})
	if err := os.WriteFile(filepath.Join(lib.RootPath, book.FileID), comic, 0o600); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE books SET size=? WHERE id=?`, len(comic), book.ID)
	path, _ := f.createDevice(owner, map[string]any{"name": "Fixture", "spreadMode": "split"})
	downloaded := f.request("GET", path+"/v1/books/comic:"+book.ID+"/download", "", nil, nil, 200)
	assertKoboZipEntry(t, downloaded.Body.Bytes(), "META-INF/mangaalpha-pages.json", "[1,1,2,3,3]")
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	if f.server.kobo.Cache.Stats().FileCount != 0 {
		t.Fatal("converted KePub survived cache clear")
	}
	statePath := path + "/v1/library/comic:" + book.ID + "/state"
	at := time.Now().UTC()
	for _, step := range []struct {
		generated, source, resume int
		finished                  bool
	}{{2, 1, 1, false}, {3, 2, 3, false}, {4, 3, 4, false}, {5, 3, 5, true}} {
		at = at.Add(time.Second)
		f.jsonRequest("PUT", statePath, "", map[string]any{
			"LastModified": at, "StatusInfo": map[string]string{"Status": "Reading"},
			"CurrentBookmark": map[string]any{
				"ProgressPercent": float64(step.generated*20 - 1),
				"Location":        map[string]string{"Value": fmt.Sprintf("OEBPS/page-%d.xhtml#kobo.1.1", step.generated)},
			},
		}, 200)
		saved, found, err := f.store.BookReadProgress(t.Context(), book.ID)
		if err != nil || !found || saved.Page == nil || *saved.Page != step.source || saved.Completed != step.finished {
			t.Fatalf("generated %d produced wrong source progress: %+v (%v)", step.generated, saved, err)
		}
		read := koboTestDecode[[]koboReadingState](t, f.request("GET", statePath, "", nil, nil, 200))[0]
		if page := koboLocationPage(read.CurrentBookmark.Location); page != step.resume ||
			math.Abs(*read.CurrentBookmark.ProgressPercent-float64(step.resume*20)) > 0.01 ||
			(read.StatusInfo.Status == "Finished") != step.finished {
			t.Fatalf("generated %d returned wrong bookmark: %+v", step.generated, read)
		}
	}

	// Simulate a cached KePub created before page maps were stored in SQLite.
	f.request("GET", path+"/v1/books/comic:"+book.ID+"/download", "", nil, nil, 200)
	f.sql(`DELETE FROM kobo_comic_page_maps WHERE book_id=?`, book.ID)
	withCache := f.request("GET", statePath, "", nil, nil, 200)
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	afterClear := f.request("GET", statePath, "", nil, nil, 200)
	if !bytes.Equal(withCache.Body.Bytes(), afterClear.Body.Bytes()) {
		t.Fatal("legacy KePub map was not backfilled")
	}
}

func TestKoboReadyToReadClearsContinueReadingAndRejectsOlderProgress(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	book := f.seedComic(false)
	path, _ := f.createDevice(owner, map[string]any{"name": "Fixture device"})
	statePath := path + "/v1/library/comic:" + book.ID + "/state"
	list := func() bool {
		w := f.request("GET", "/api/v1/books?read_status=IN_PROGRESS", owner, nil, nil, 200)
		return strings.Contains(w.Body.String(), book.ID)
	}
	f.jsonRequest("PATCH", "/api/v1/books/"+book.ID+"/read-progress", owner, map[string]int{"page": 2}, 204)
	if !list() {
		t.Fatal("in-progress book did not appear in continue reading")
	}
	saved, _, err := f.store.BookReadProgress(t.Context(), book.ID)
	if err != nil {
		t.Fatal(err)
	}
	write := func(at time.Time, status string) {
		f.jsonRequest("PUT", statePath, "", map[string]any{
			"LastModified": at, "StatusInfo": map[string]string{"Status": status},
			"CurrentBookmark": map[string]int{"ProgressPercent": 30},
		}, 200)
	}
	stamp := saved.UpdatedAt.Add(time.Second)
	write(stamp, "ReadyToRead")
	write(saved.UpdatedAt.Add(time.Millisecond), "Reading")
	read := koboTestDecode[[]koboReadingState](t, f.request("GET", statePath, "", nil, nil, 200))[0]
	if list() || read.StatusInfo.Status != "ReadyToRead" || !read.LastModified.Equal(stamp.UTC().Truncate(time.Second)) || read.LastModified.Nanosecond() != 0 {
		t.Fatalf("reset was lost or still appeared in continue reading: %+v", read)
	}
}

func TestKoboSyncUsesReadyToReadTombstoneTimestamp(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	book := f.seedComic(false)
	path, _ := f.createDevice(owner, map[string]any{"name": "Fixture device"})
	collection := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Fixture collection", "seriesIds": []string{book.SeriesID}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+collection["id"].(string), owner, map[string]bool{"koboSync": true}, 204)
	statePath := path + "/v1/library/comic:" + book.ID + "/state"
	at := time.Now().UTC().Truncate(time.Second)
	write := func(status string, offset time.Duration) {
		f.jsonRequest("PUT", statePath, "", map[string]any{
			"LastModified": at.Add(offset), "StatusInfo": map[string]string{"Status": status},
			"CurrentBookmark": map[string]int{"ProgressPercent": 30},
		}, 200)
	}
	bookAlias := database.KoboAliasID("comic", book.ID)
	write("Reading", time.Second)
	cursor := f.sync(path, "", "NewEntitlement", bookAlias)
	for _, offset := range []time.Duration{3 * time.Second, 5 * time.Second} {
		write("Reading", offset-time.Second)
		write("ReadyToRead", offset)
		w := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
		changes := koboTestDecode[[]struct {
			ChangedReadingState struct{ ReadingState koboReadingState }
		}](t, w)
		if len(changes) != 1 {
			t.Fatalf("reset %v produced %d sync changes", offset, len(changes))
		}
		got := changes[0].ChangedReadingState.ReadingState
		single := koboTestDecode[[]koboReadingState](t, f.request("GET", statePath, "", nil, nil, 200))[0]
		if got.StatusInfo.Status != "ReadyToRead" || !got.LastModified.Equal(at.Add(offset)) ||
			!got.LastModified.Equal(single.LastModified) || got.LastModified.Nanosecond() != 0 || len(got.CurrentBookmark.Location) != 0 {
			t.Fatalf("sync state for reset %v differs from the tombstone: %+v", offset, got)
		}
		cursor = w.Header().Get("x-kobo-synctoken")
	}
	f.sync(path, cursor, "", "")

	newDevice, _ := f.createDevice(owner, map[string]any{"name": "Second fixture device"})
	w := f.request("GET", newDevice+"/v1/library/sync", "", nil, nil, 200)
	items := koboTestDecode[[]struct {
		NewEntitlement struct{ ReadingState koboReadingState }
	}](t, w)
	if len(items) != 1 || !items[0].NewEntitlement.ReadingState.LastModified.Equal(at.Add(5*time.Second)) {
		t.Fatal("new entitlement lost the reset timestamp")
	}
}

func TestKoboHTTPCatalogScopeAndPreconversion(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	f.seedComic(false)
	reader := "fixture-reader"
	user, err := f.store.CreateUser(t.Context(), database.CreateUserInput{Username: reader, Password: koboFixturePassword})
	if err != nil {
		t.Fatal(err)
	}
	path, _ := f.createDevice(reader, map[string]any{"name": "Fixture device"})
	for _, endpoint := range []string{"/v1/library/kbook/metadata", "/v1/library/comic:kbook/state", "/v1/books/kbook/download", "/v1/books/kbook/thumbnail/300/400/80/false/image.jpg"} {
		f.request("GET", path+endpoint, "", nil, nil, 404)
	}
	list := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/readlists", "fixture-owner",
		map[string]any{"name": "Fixture readlist", "bookIds": []string{"kbook"}}, 200))
	f.createDevice("fixture-owner", map[string]any{"name": "Owner Kobo"})
	preconvert := "/admin/api/me/kobo/preconvert"
	body := map[string]any{"readListId": list["id"]}
	f.jsonRequest("POST", preconvert, reader, body, 404)
	result := koboTestDecode[map[string]int](t, f.jsonRequest("POST", preconvert, "fixture-owner", body, 202))
	if result["queuedCount"] != 1 {
		t.Fatal("preconversion did not enqueue the requested book")
	}
	f.request("GET", "/admin/api/kobo/queue", reader, nil, nil, 403)

	f.sql("UPDATE users SET all_libraries=1 WHERE id=?", user.ID)
	f.request("GET", path+"/v1/library/kbook/metadata", "", nil, nil, 200)
	f.request("GET", path+"/v1/library/comic%3Akbook/metadata", "", nil, nil, 200)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('kseries',1,?)`, now)
	f.request("GET", path+"/v1/library/kbook/metadata", "", nil, nil, 404)
	f.sql("UPDATE users SET allow_nsfw=1, show_nsfw=1 WHERE id=?", user.ID)
	f.request("GET", path+"/v1/library/kbook/metadata", "", nil, nil, 200)
	f.sql("UPDATE libraries SET enabled=0 WHERE id='klib'")
	f.request("GET", path+"/v1/library/kbook/metadata", "", nil, nil, 404)
	f.sql("UPDATE users SET enabled=0 WHERE id=?", user.ID)
	f.request("GET", path+"/v1/initialization", "", nil, nil, 401)
}

func TestKoboHTTPUploadsAfterDataDirMove(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	device, deviceID := f.createDevice(owner, map[string]any{"name": "Relocation fixture"})
	ctx := t.Context()
	cursor := ""
	for _, style := range []string{"unix", "windows", "native-copy"} {
		created := koboTestDecode[struct{ ID string }](t, f.upload(owner, bytes.NewReader(koboFixtureEPUB(t)), "", 201))
		u, err := f.store.KoboUploadByID(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		originals := []string{u.FilePath, u.KepubPath, u.CoverPath}
		legacy := make([]string, len(originals))
		contents := make([][]byte, len(originals))
		oldRoot := filepath.Join(t.TempDir(), "kobo-uploads")
		var total int64
		for i, rel := range originals {
			contents[i], err = os.ReadFile(filepath.Join(f.server.kobo.UploadsDir, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			total += int64(len(contents[i]))
			switch style {
			case "unix":
				legacy[i] = "/old/data/kobo-uploads/" + rel
			case "windows":
				legacy[i] = `C:\old\data\kobo-uploads\` + strings.ReplaceAll(rel, "/", `\`)
			case "native-copy":
				legacy[i] = filepath.Join(oldRoot, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(legacy[i]), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(legacy[i], []byte("old copy"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		f.sql(`UPDATE kobo_uploads SET file_path=?,kepub_path=?,cover_path=?,size_bytes=? WHERE id=?`,
			legacy[0], legacy[1], legacy[2], len(contents[0]), u.ID)
		f.server.koboUploadAccounts.Delete(u.UserID)
		sendURL := "/admin/api/kobo-send/" + u.ID
		item := "upload:" + u.ID
		list := koboTestDecode[struct {
			UsedBytes int64
			Uploads   []struct {
				ID       string
				HasCover bool
			}
		}](t, f.request("GET", "/admin/api/kobo-send", owner, nil, nil, 200))
		if list.UsedBytes != total || len(list.Uploads) != 1 || list.Uploads[0].ID != u.ID || !list.Uploads[0].HasCover {
			t.Fatalf("%s: moved upload missing or miscounted: %+v", style, list)
		}
		meta := koboTestDecode[[]struct {
			DownloadURLs []struct{ Size int }
		}](t, f.request("GET", device+"/v1/library/"+item+"/metadata", "", nil, nil, 200))
		if meta[0].DownloadURLs[0].Size != len(contents[1]) {
			t.Fatalf("%s: incorrect download size", style)
		}
		for _, target := range []struct {
			path, username string
			content        []byte
		}{
			{device + "/v1/books/" + item + "/download", "", contents[1]},
			{sendURL + "/cover", owner, contents[2]},
		} {
			rec := f.request("GET", target.path, target.username, nil, nil, 200)
			if !bytes.Equal(rec.Body.Bytes(), target.content) {
				t.Fatalf("%s: served the wrong file", style)
			}
		}
		thumbRec := f.request("GET", device+"/v1/books/"+item+"/thumbnail", "", nil, nil, 200)
		if thumbRec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("%s: kobo thumbnail Content-Type = %q, want image/jpeg", style, thumbRec.Header().Get("Content-Type"))
		}
		if _, err := jpeg.Decode(bytes.NewReader(thumbRec.Body.Bytes())); err != nil {
			t.Fatalf("%s: kobo thumbnail is not valid JPEG: %v", style, err)
		}
		uploadAlias := database.KoboAliasID("upload", u.ID)
		cursor = f.sync(device, cursor, "NewEntitlement", uploadAlias)
		// Simulate an acknowledged revision produced by a pre-move server.
		fields, err := json.Marshal([]string{u.Title, u.Authors, u.Summary, u.Language, legacy[0], legacy[1], legacy[2]})
		if err != nil {
			t.Fatal(err)
		}
		state, err := json.Marshal([]string{u.ReadingStateJSON})
		if err != nil {
			t.Fatal(err)
		}
		revision := fmt.Sprintf("%x:%x", sha256.Sum256(fields), sha256.Sum256(state))
		f.sql(`UPDATE kobo_device_entitlements SET revision=? WHERE device_id=? AND item_id=?`, revision, deviceID, u.ID)
		cursor = f.sync(device, cursor, "", "")
		f.jsonRequest("DELETE", sendURL, owner, nil, 204)
		cursor = f.sync(device, cursor, "ChangedEntitlement", uploadAlias)
		for i, rel := range originals {
			if _, err := os.Stat(filepath.Join(f.server.kobo.UploadsDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
				t.Errorf("%s: moved upload survived deletion: %v", style, err)
			}
			if style == "native-copy" {
				raw, err := os.ReadFile(legacy[i])
				if err != nil || string(raw) != "old copy" {
					t.Errorf("old upload was changed: %v", err)
				}
			}
		}
	}
}

func TestKoboInitializationTemplateModesAndUnknownRoutes(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Init Test Device"})

	getInit := func() map[string]string {
		t.Helper()
		rec := f.request("GET", devicePath+"/v1/initialization", "", nil, nil, 200)
		return koboTestDecode[map[string]map[string]string](t, rec)["Resources"]
	}

	assertCoreAndKeys := func(t *testing.T, res map[string]string, wantOrigin, wantBase string) {
		t.Helper()
		if len(res) < 120 {
			t.Fatalf("initialization Resources has %d keys, want >= 120", len(res))
		}
		for _, oldWrong := range []string{"device_auth_refresh", "get_tests", "analytics_event", "loyalty_benefits"} {
			if _, exists := res[oldWrong]; exists {
				t.Fatalf("old misspelled resource key %q must not exist", oldWrong)
			}
		}
		for _, required := range []string{"library_metadata", "library_items", "device_refresh", "get_tests_request", "post_analytics_event", "user_loyalty_benefits"} {
			if res[required] == "" {
				t.Fatalf("required resource key %q missing or empty", required)
			}
		}
		if res["image_host"] != wantOrigin {
			t.Fatalf("image_host = %q, want pure origin %q", res["image_host"], wantOrigin)
		}
		if strings.Contains(res["image_host"], "/kobo/") {
			t.Fatalf("image_host must not include /kobo/{token}: %q", res["image_host"])
		}
		wantCore := map[string]string{
			"image_url_template":         wantBase + "/v1/books/{ImageId}/thumbnail/{Width}/{Height}/{IsGreyscale}/image.jpg",
			"image_url_quality_template": wantBase + "/v1/books/{ImageId}/thumbnail/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg",
			"library_sync":               wantBase + "/v1/library/sync",
			"delete_entitlement":         wantBase + "/v1/library/{RevisionId}",
			"library_metadata":           wantBase + "/v1/library/{Ids}/metadata",
			"reading_state":              wantBase + "/v1/library/{Ids}/state",
			"book_download":              wantBase + "/v1/books/{RevisionId}/download",
			"user_wishlist":              wantBase + "/v1/user/wishlist",
			"user_recommendations":       wantBase + "/v1/user/recommendations",
		}
		for k, want := range wantCore {
			if res[k] != want {
				t.Fatalf("core resource %q = %q, want %q", k, res[k], want)
			}
		}
	}

	// Default mode: offline_compat_enabled=true, kobo_compat_host="" -> auxiliary endpoints point to local device base.
	wantOrigin := "http://kobo.example.test"
	wantBase := wantOrigin + devicePath
	res := getInit()
	assertCoreAndKeys(t, res, wantOrigin, wantBase)
	if res["device_auth"] != wantBase+"/v1/auth/device" ||
		res["device_refresh"] != wantBase+"/v1/auth/refresh" ||
		res["user_profile"] != wantBase+"/v1/user/profile" ||
		res["get_tests_request"] != wantBase+"/v1/analytics/gettests" ||
		res["post_analytics_event"] != wantBase+"/v1/analytics/event" ||
		res["user_loyalty_benefits"] != wantBase+"/v1/user/loyalty/benefits" ||
		res["deals"] != wantBase+"/v1/deals" ||
		res["tags"] != wantBase+"/v1/library/tags" ||
		res["library_items"] != wantBase+"/v1/user/library" ||
		res["dictionary_host"] != wantBase ||
		res["userguide_host"] != wantBase ||
		res["reading_services_host"] != wantOrigin {
		t.Fatalf("offline self-hosted mode did not rewrite auxiliary endpoints properly: device_refresh=%q get_tests_request=%q post_analytics_event=%q library_items=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["get_tests_request"], res["post_analytics_event"], res["library_items"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Reject invalid kobo_compat_host values.
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_compat_host": "ftp://bad.example.test"}, 400)
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_compat_host": "https://kb.malpha.cc?q=1"}, 400)

	// Compat host mode: offline_compat_enabled=true, kobo_compat_host="https://kb.malpha.cc/" (trailing slash trimmed).
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{
		"kobo_offline_compat_enabled": true,
		"kobo_compat_host":            "https://kb.malpha.cc/",
		"kobo_base_url":               "https://reader.example.test/subpath/",
	}, 200)
	settings := koboTestDecode[map[string]string](t, f.request("GET", "/admin/api/settings", owner, nil, nil, 200))
	if settings["kobo_compat_host"] != "https://kb.malpha.cc" {
		t.Fatalf("normalized kobo_compat_host = %q, want https://kb.malpha.cc", settings["kobo_compat_host"])
	}
	res = getInit()
	assertCoreAndKeys(t, res, "https://reader.example.test", "https://reader.example.test/subpath"+devicePath)
	if res["device_auth"] != "https://kb.malpha.cc/v1/auth/device" ||
		res["device_refresh"] != "https://kb.malpha.cc/v1/auth/refresh" ||
		res["get_tests_request"] != "https://kb.malpha.cc/v1/analytics/gettests" ||
		res["post_analytics_event"] != "https://kb.malpha.cc/v1/analytics/event" ||
		res["tags"] != "https://kb.malpha.cc/v1/library/tags" ||
		res["dictionary_host"] != "https://kb.malpha.cc" ||
		res["userguide_host"] != "https://kb.malpha.cc" ||
		res["reading_services_host"] != "https://kb.malpha.cc" {
		t.Fatalf("compat host mode did not rewrite auxiliary endpoints: device_refresh=%q tags=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["tags"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Offline compat disabled mode: keeps official Kobo domains for auxiliary endpoints, still returns 120+ keys + core local endpoints.
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{
		"kobo_offline_compat_enabled": false,
		"kobo_base_url":               "",
	}, 200)
	res = getInit()
	assertCoreAndKeys(t, res, wantOrigin, wantBase)
	if res["device_auth"] != "https://storeapi.kobo.com/v1/auth/device" ||
		res["device_refresh"] != "https://storeapi.kobo.com/v1/auth/refresh" ||
		res["get_tests_request"] != "https://storeapi.kobo.com/v1/analytics/gettests" ||
		res["post_analytics_event"] != "https://storeapi.kobo.com/v1/analytics/event" ||
		res["library_items"] != "https://storeapi.kobo.com/v1/user/library" ||
		res["dictionary_host"] != "https://ereaderfiles.kobo.com" ||
		res["userguide_host"] != "https://ereaderfiles.kobo.com" ||
		res["reading_services_host"] != "https://readingservices.kobo.com" {
		t.Fatalf("offline disabled mode did not preserve official Kobo domains: device_refresh=%q library_items=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["library_items"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Unknown routes & stub routes always return 200 OK for valid tokens, and 401 for invalid tokens.
	for _, listEP := range []string{"/v1/user/loyalty/benefits", "/v1/deals", "/v1/library/tags", "/v1/user/wishlist", "/v1/user/recommendations"} {
		rec := f.request("GET", devicePath+listEP, "", nil, nil, 200)
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("GET %s body = %q, want []", listEP, rec.Body.String())
		}
		f.request("GET", "/kobo/invalid-token"+listEP, "", nil, nil, 401)
	}
	for _, unknown := range []struct{ method, ep string }{
		{"GET", "/v1/unknown/endpoint"},
		{"POST", "/v1/custom/telemetry"},
		{"DELETE", "/v1/library/tags/arbitrary-tag"},
		{"POST", "/v1/library/tags"},
		{"POST", "/v1/analytics/event"},
		{"POST", "/v1/auth/device"},
		{"POST", "/v1/auth/refresh"},
		{"GET", "/v1/user/profile"},
	} {
		rec := f.request(unknown.method, devicePath+unknown.ep, "", nil, nil, 200)
		if !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s %s returned invalid JSON: %q", unknown.method, unknown.ep, rec.Body.String())
		}
		f.request(unknown.method, "/kobo/invalid-token"+unknown.ep, "", nil, nil, 401)
	}
	// DELETE /v1/library/{itemID} is a dedicated endpoint that returns 204 even for unknown IDs.
	f.request("DELETE", devicePath+"/v1/library/arbitrary-rev", "", nil, nil, 204)
	f.request("DELETE", "/kobo/invalid-token/v1/library/arbitrary-rev", "", nil, nil, 401)
}

func TestKoboBaseURLPortRestorationAndProxySafety(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	devicePath, _ := f.createDevice("fixture-owner", map[string]any{"name": "Port Test Device"})

	runInit := func(host string, localAddr net.Addr, headers map[string]string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, devicePath+"/v1/initialization", nil)
		r.Host = host
		r.RemoteAddr = "127.0.0.1:45678"
		if localAddr != nil {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, localAddr))
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("host=%q status=%d body=%s", host, w.Code, w.Body.String())
		}
		res := koboTestDecode[map[string]map[string]string](t, w)["Resources"]
		return res["image_host"]
	}

	lan25600 := &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 25600}
	v6Local := &net.TCPAddr{IP: net.ParseIP("::1"), Port: 25600}
	directPublic := &net.TCPAddr{IP: net.ParseIP("203.0.113.10"), Port: 25600}
	http80 := &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 80}

	cases := []struct {
		name      string
		host      string
		localAddr net.Addr
		headers   map[string]string
		want      string
	}{
		{"private IPv4 10.x restores port", "10.0.0.10", lan25600, nil, "http://10.0.0.10:25600"},
		{"private IPv4 172.16.x restores port", "172.16.0.5", lan25600, nil, "http://172.16.0.5:25600"},
		{"loopback IPv4 restores port", "127.0.0.1", lan25600, nil, "http://127.0.0.1:25600"},
		{"localhost restores port", "localhost", lan25600, nil, "http://localhost:25600"},
		{"link-local IPv4 restores port", "169.254.1.9", lan25600, nil, "http://169.254.1.9:25600"},
		{"loopback IPv6 restores port", "[::1]", v6Local, nil, "http://[::1]:25600"},
		{"direct local IP match restores port", "203.0.113.10", directPublic, nil, "http://203.0.113.10:25600"},
		{"standard port 80 not appended", "10.0.0.10", http80, nil, "http://10.0.0.10"},
		{"explicit port preserved", "10.0.0.10:8080", lan25600, nil, "http://10.0.0.10:8080"},
		{"public domain NEVER gets port appended", "manga.example.com", lan25600, nil, "http://manga.example.com"},
		{"unrelated public IP NEVER gets port appended", "203.0.113.99", lan25600, nil, "http://203.0.113.99"},
		{"Forwarded header suppresses port append", "10.0.0.10", lan25600, map[string]string{"Forwarded": "proto=http"}, "http://10.0.0.10"},
		{"X-Forwarded-Host suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Host": "10.0.0.10"}, "http://10.0.0.10"},
		{"X-Forwarded-Port suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Port": "80"}, "http://10.0.0.10"},
		{"X-Forwarded-Proto suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Proto": "https"}, "https://10.0.0.10"},
		{"X-Forwarded-For suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-For": "203.0.113.5"}, "http://10.0.0.10"},
		{"X-Real-IP suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Real-IP": "203.0.113.5"}, "http://10.0.0.10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runInit(tc.host, tc.localAddr, tc.headers); got != tc.want {
				t.Fatalf("image_host = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestKoboShortAliasIDsAndLegacyV1ToV2Migration(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	book := f.seedComic(false)
	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Legacy Migration Col", "seriesIds": []string{book.SeriesID}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, 204)
	f.jsonRequest("PATCH", "/api/v1/books/"+book.ID+"/read-progress", owner, map[string]int{"page": 4}, 204)

	uploadResp := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(koboFixtureEPUB(t)), "", 201))
	uploadID := uploadResp["id"].(string)

	comicAlias := database.KoboAliasID("comic", book.ID)
	uploadAlias := database.KoboAliasID("upload", uploadID)
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	tsid13 := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{13}$`)
	if !hex32.MatchString(comicAlias) || len(comicAlias) > 36 || strings.Contains(comicAlias, ":") {
		t.Fatalf("invalid legacy comic alias ID %q", comicAlias)
	}
	if !tsid13.MatchString(uploadAlias) || uploadAlias != uploadID || len(uploadAlias) > 36 || strings.Contains(uploadAlias, ":") {
		t.Fatalf("invalid new TSID upload alias ID %q (uploadID=%q)", uploadAlias, uploadID)
	}

	// 1. Legacy v1 device with EMPTY entitlements upgrades directly to v2 and emits only aliasIDs.
	emptyV1Path, emptyV1ID := f.createDevice(owner, map[string]any{"name": "Empty V1"})
	f.sql(`UPDATE kobo_devices SET id_format_version=1 WHERE id=?`, emptyV1ID)
	wEmpty := f.request("GET", emptyV1Path+"/v1/library/sync", "", nil, nil, 200)
	emptyEntries := koboTestDecode[[]map[string]json.RawMessage](t, wEmpty)
	if len(emptyEntries) != 2 {
		t.Fatalf("empty v1 device sync returned %d entries, want 2", len(emptyEntries))
	}
	for _, entry := range emptyEntries {
		if _, ok := entry["NewEntitlement"]; !ok {
			t.Fatalf("empty v1 device expected only NewEntitlement, got %v", entry)
		}
	}
	devEmpty, err := f.store.KoboDeviceByID(t.Context(), emptyV1ID)
	if err != nil || devEmpty.IDFormatVersion != database.KoboDeviceFormatVersionV2 {
		t.Fatalf("empty v1 device format version = %d (err=%v), want 2", devEmpty.IDFormatVersion, err)
	}

	// Verify koboLookup & koboPutState accept aliasID, legacy "comic:"/"upload:", and bare "<bookID>".
	f.request("GET", emptyV1Path+"/v1/library/"+comicAlias+"/metadata", "", nil, nil, 200)
	f.request("GET", emptyV1Path+"/v1/library/comic:"+book.ID+"/metadata", "", nil, nil, 200)
	f.request("GET", emptyV1Path+"/v1/library/"+book.ID+"/metadata", "", nil, nil, 200)
	f.request("GET", emptyV1Path+"/v1/library/"+uploadAlias+"/metadata", "", nil, nil, 200)
	f.request("GET", emptyV1Path+"/v1/library/upload:"+uploadID+"/metadata", "", nil, nil, 200)

	at := time.Now().UTC().Add(10 * time.Second).Truncate(time.Second)
	for idx, tc := range []struct{ urlID, bodyID string }{
		{comicAlias, comicAlias},
		{"comic:" + book.ID, "comic:" + book.ID},
		{book.ID, book.ID},
	} {
		putRec := f.jsonRequest("PUT", emptyV1Path+"/v1/library/"+tc.urlID+"/state", "", map[string]any{
			"ReadingStates": []any{map[string]any{
				"EntitlementId":   tc.bodyID,
				"LastModified":    at.Add(time.Duration(idx+1) * time.Second),
				"StatusInfo":      map[string]string{"Status": "Reading"},
				"CurrentBookmark": map[string]int{"ProgressPercent": 40 + idx*10},
			}},
		}, 200)
		resp := koboTestDecode[map[string]any](t, putRec)
		results := resp["UpdateResults"].([]any)
		if results[0].(map[string]any)["EntitlementId"] != comicAlias {
			t.Fatalf("putState(%s) returned EntitlementId=%v, want %s", tc.urlID, results[0].(map[string]any)["EntitlementId"], comicAlias)
		}
	}

	// 2. Legacy v1 device with NON-EMPTY entitlements emits old wire ID tombstones (IsRemoved=true)
	// followed by new aliasID NewEntitlements carrying latest progress, then upgrades to v2.
	v1Path, v1ID := f.createDevice(owner, map[string]any{"name": "Legacy V1 With Books"})
	f.sql(`UPDATE kobo_devices SET id_format_version=1, sync_point_json='{"cursor":"v1cur"}', last_sync_at=100 WHERE id=?`, v1ID)
	f.sql(`INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at)
VALUES(?,'comic',?,'oldrev',0,100),(?,'comic','stale-removed','oldrev',1,100),(?,'upload',?,'oldrev',0,100)`,
		v1ID, book.ID, v1ID, v1ID, uploadID)

	oldToken := koboCursor("v1cur")
	migRec := f.request("GET", v1Path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": oldToken}, 200)
	type wireEntry struct {
		ChangedEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"ChangedEntitlement"`
		NewEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
			BookMetadata map[string]any   `json:"BookMetadata"`
			ReadingState koboReadingState `json:"ReadingState"`
		} `json:"NewEntitlement"`
	}
	entries := koboTestDecode[[]wireEntry](t, migRec)
	// 2 legacy active items tombstoned (comic + upload; stale-removed was already is_removed=1) + 2 new aliasID items = 4 entries.
	if len(entries) != 4 {
		t.Fatalf("v1->v2 migration returned %d entries, want 4: %s", len(entries), migRec.Body.String())
	}
	// First 2 entries MUST be legacy wire ID tombstones with IsRemoved=true.
	if entries[0].ChangedEntitlement == nil || entries[0].ChangedEntitlement.BookEntitlement.ID != "comic:"+book.ID || !entries[0].ChangedEntitlement.BookEntitlement.IsRemoved {
		t.Fatalf("entry[0] = %+v, want legacy comic tombstone", entries[0])
	}
	if entries[1].ChangedEntitlement == nil || entries[1].ChangedEntitlement.BookEntitlement.ID != "upload:"+uploadID || !entries[1].ChangedEntitlement.BookEntitlement.IsRemoved {
		t.Fatalf("entry[1] = %+v, want legacy upload tombstone", entries[1])
	}
	// Next 2 entries MUST be new 32-char hex aliasID NewEntitlements carrying latest progress.
	seenNew := map[string]bool{}
	for _, e := range entries[2:] {
		if e.NewEntitlement == nil || e.NewEntitlement.BookEntitlement.IsRemoved {
			t.Fatalf("expected NewEntitlement after legacy tombstones, got %+v", e)
		}
		id := e.NewEntitlement.BookEntitlement.ID
		seenNew[id] = true
		if id == comicAlias {
			if e.NewEntitlement.ReadingState.EntitlementID != comicAlias || e.NewEntitlement.ReadingState.StatusInfo.Status != "Reading" {
				t.Fatalf("migrated comic lost reading state: %+v", e.NewEntitlement.ReadingState)
			}
		}
	}
	if !seenNew[comicAlias] || !seenNew[uploadAlias] {
		t.Fatalf("migrated NewEntitlements missing expected aliases: %+v", seenNew)
	}

	// Retry with previous v1 token replays identically.
	replayRec := f.request("GET", v1Path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": oldToken}, 200)
	if !bytes.Equal(replayRec.Body.Bytes(), migRec.Body.Bytes()) {
		t.Fatal("v1->v2 migration retry did not replay identically")
	}

	devV1Upgraded, err := f.store.KoboDeviceByID(t.Context(), v1ID)
	if err != nil || devV1Upgraded.IDFormatVersion != database.KoboDeviceFormatVersionV2 {
		t.Fatalf("migrated device id_format_version = %d (err=%v), want 2", devV1Upgraded.IDFormatVersion, err)
	}
	// Subsequent incremental sync returns empty (no double books).
	f.sync(v1Path, migRec.Header().Get("x-kobo-synctoken"), "", "")

	// 3. Multi-page v1->v2 migration (>100 legacy items): keeps id_format_version=1 until final tombstone page.
	bigV1Path, bigV1ID := f.createDevice(owner, map[string]any{"name": "Big Legacy V1"})
	f.sql(`UPDATE kobo_devices SET id_format_version=1 WHERE id=?`, bigV1ID)
	f.sql(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < 105)
INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at)
SELECT ?,'comic',printf('old-%03d',n),'rev',0,100 FROM seq`, bigV1ID)

	p1 := f.request("GET", bigV1Path+"/v1/library/sync", "", nil, nil, 200)
	if p1.Header().Get("x-kobo-sync") != "continue" {
		t.Fatal("multi-page v1 migration page 1 missing x-kobo-sync: continue")
	}
	p1Entries := koboTestDecode[[]wireEntry](t, p1)
	if len(p1Entries) != koboSyncPageSize || p1Entries[0].ChangedEntitlement == nil || !strings.HasPrefix(p1Entries[0].ChangedEntitlement.BookEntitlement.ID, "comic:old-") {
		t.Fatalf("page 1 expected %d legacy tombstones, got %d", koboSyncPageSize, len(p1Entries))
	}
	devBig, _ := f.store.KoboDeviceByID(t.Context(), bigV1ID)
	if devBig.IDFormatVersion != database.KoboDeviceFormatVersionV1 {
		t.Fatalf("multi-page v1 migration upgraded prematurely on page 1: version=%d", devBig.IDFormatVersion)
	}

	p2 := f.request("GET", bigV1Path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": p1.Header().Get("x-kobo-synctoken")}, 200)
	p2Entries := koboTestDecode[[]wireEntry](t, p2)
	// 5 remaining legacy tombstones + 2 active items = 7 entries, no more pages.
	if len(p2Entries) != 7 || p2.Header().Get("x-kobo-sync") != "" {
		t.Fatalf("page 2 expected 7 entries (5 tombstones + 2 new), got %d (continue=%q)", len(p2Entries), p2.Header().Get("x-kobo-sync"))
	}
	for i := range 5 {
		if p2Entries[i].ChangedEntitlement == nil || !p2Entries[i].ChangedEntitlement.BookEntitlement.IsRemoved {
			t.Fatalf("page 2 entry %d expected legacy tombstone, got %+v", i, p2Entries[i])
		}
	}
	for i := 5; i < 7; i++ {
		if p2Entries[i].NewEntitlement == nil || strings.Contains(p2Entries[i].NewEntitlement.BookEntitlement.ID, ":") {
			t.Fatalf("page 2 entry %d expected aliasID NewEntitlement, got %+v", i, p2Entries[i])
		}
	}
	devBig, _ = f.store.KoboDeviceByID(t.Context(), bigV1ID)
	if devBig.IDFormatVersion != database.KoboDeviceFormatVersionV2 {
		t.Fatalf("multi-page v1 migration did not upgrade to v2 on page 2: version=%d", devBig.IDFormatVersion)
	}
	f.sync(bigV1Path, p2.Header().Get("x-kobo-synctoken"), "", "")
}

func TestKoboSyncDegradesIncompatibleTokensToFullSync(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	diagRec, err := diagnostics.New(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	f.server.WithDiagnostics(diagRec)

	const owner = "fixture-owner"
	book := f.seedComic(false)
	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Degrade Col", "seriesIds": []string{book.SeriesID}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, 204)
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Degrade Device"})

	bookAlias := database.KoboAliasID("comic", book.ID)
	cursor := f.sync(devicePath, "", "NewEntitlement", bookAlias)
	f.sync(devicePath, cursor, "", "")

	tokens := []struct {
		name  string
		token string
	}{
		{"invalid base64", "%%%not-base64%%%"},
		{"base64 non-JSON", base64.StdEncoding.EncodeToString([]byte("raw-binary-kobo-token"))},
		{"version mismatch", base64.StdEncoding.EncodeToString([]byte(`{"v":99,"cursor":"abc"}`))},
		{"official Kobo token", base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"secret-store-token"}}`))},
		{"original Komga token", base64.StdEncoding.EncodeToString([]byte(`{"booksLastModified":"2026-01-01T00:00:00Z","rawKoboSyncToken":"komga-tok"}`))},
		{"unknown/stale cursor", koboCursor("non-existent-cursor-id")},
	}
	for _, tc := range tokens {
		t.Run(tc.name, func(t *testing.T) {
			nextCursor := f.sync(devicePath, tc.token, "NewEntitlement", bookAlias)
			if nextCursor == "" {
				t.Fatal("missing refreshed sync token after degradation")
			}
			// Subsequent sync with refreshed token is clean empty delta.
			f.sync(devicePath, nextCursor, "", "")
		})
	}

	events := diagRec.Recent(50)
	degradeCount := 0
	for _, ev := range events {
		if ev.Component == "kobo" && ev.Action == "degrade_full_sync" {
			degradeCount++
			if strings.Contains(ev.Detail, "secret-store-token") || strings.Contains(ev.Detail, "komga-tok") {
				t.Fatalf("diagnostics event leaked raw sync token: %+v", ev)
			}
		}
	}
	if degradeCount < len(tokens) {
		t.Fatalf("recorded %d degrade diagnostics events, want >= %d", degradeCount, len(tokens))
	}
}

func TestKoboMetadataFieldsCachedKepubSizeZeroImplicitUnpackAndSecondTimestamps(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	cbzBytes := koboFixtureZip(t, map[string][]byte{
		"001.png": koboFixturePNG(t),
		"002.png": koboFixturePNG(t),
	})
	var remoteReads atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteReads.Add(1)
		http.ServeContent(w, r, "remote.cbz", time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(dav.Close)

	acct, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "MetaWD", BaseURL: dav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "metawd", Name: "Meta WebDAV", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:metawd", RootPath: "/comics", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Insert with non-zero nanoseconds to verify all emitted Kobo timestamps truncate to whole seconds.
	tsWithNanos := "2026-05-06T07:08:09.123456789Z"
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('metas','metawd','metas','Meta Series','Meta Series',1,?,?,'scan')`, tsWithNanos, tsWithNanos)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('metacomic','metas','metawd','/Meta Series/01.cbz','metas','','01.cbz',?,1,?,?,'scan')`, len(cbzBytes), tsWithNanos, tsWithNanos)

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Meta Col", "seriesIds": []string{"metas"}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, 204)
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Meta Device"})

	comicAlias := database.KoboAliasID("comic", "metacomic")

	// Cold sync & HEAD must NOT touch remote archive or enqueue conversion.
	syncRec := f.request("GET", devicePath+"/v1/library/sync", "", nil, nil, 200)
	f.request(http.MethodHead, devicePath+"/v1/books/"+comicAlias+"/download", "", nil, nil, 200)
	if reads := remoteReads.Load(); reads != 0 {
		t.Fatalf("cold sync/HEAD implicitly read remote archive %d times, want 0", reads)
	}
	if qs := f.server.kobo.Queue.Status(); qs.ActiveJob != nil || len(qs.QueuedJobs) != 0 || qs.CompletedCount != 0 {
		t.Fatalf("cold sync/HEAD unexpectedly triggered conversion queue: %+v", qs)
	}

	// Verify second-precision UTC timestamps (no fractional nanoseconds anywhere in sync payload).
	nanoRe := regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d+Z`)
	if hit := nanoRe.FindString(syncRec.Body.String()); hit != "" {
		t.Fatalf("sync response contained sub-second timestamp %q: %s", hit, syncRec.Body.String())
	}

	// Verify all standard Komga metadata fields & cold fallback size.
	syncEntries := koboTestDecode[[]map[string]any](t, syncRec)
	ne := syncEntries[0]["NewEntitlement"].(map[string]any)
	meta := ne["BookMetadata"].(map[string]any)
	if meta["Genre"] != koboDefaultGenreUUID {
		t.Fatalf("Genre = %v, want %s", meta["Genre"], koboDefaultGenreUUID)
	}
	cats := meta["Categories"].([]any)
	if len(cats) != 1 || cats[0] != koboDefaultGenreUUID {
		t.Fatalf("Categories = %v, want [%s]", cats, koboDefaultGenreUUID)
	}
	price := meta["CurrentDisplayPrice"].(map[string]any)
	if price["CurrencyCode"] != "USD" || price["TotalAmount"].(float64) != 0 {
		t.Fatalf("CurrentDisplayPrice = %+v", price)
	}
	lovePrice := meta["CurrentLoveDisplayPrice"].(map[string]any)
	if lovePrice["TotalAmount"].(float64) != 0 {
		t.Fatalf("CurrentLoveDisplayPrice = %+v", lovePrice)
	}
	if extIDs := meta["ExternalIds"].([]any); len(extIDs) != 0 {
		t.Fatalf("ExternalIds = %+v, want []", extIDs)
	}
	if meta["IsPreOrder"] != false || meta["IsEligibleForKoboLove"] != false {
		t.Fatalf("IsPreOrder=%v IsEligibleForKoboLove=%v", meta["IsPreOrder"], meta["IsEligibleForKoboLove"])
	}
	if ph := meta["PhoneticPronunciations"].(map[string]any); len(ph) != 0 {
		t.Fatalf("PhoneticPronunciations = %+v, want {}", ph)
	}
	if meta["PublicationDate"] != "2026-05-06T07:08:09Z" {
		t.Fatalf("PublicationDate = %v, want 2026-05-06T07:08:09Z", meta["PublicationDate"])
	}
	dls := meta["DownloadUrls"].([]any)
	dl0 := dls[0].(map[string]any)
	if dl0["Format"] != "EPUB3FL" || int(dl0["Size"].(float64)) != len(cbzBytes) {
		t.Fatalf("cold DownloadUrls[0] = %+v, want Format=EPUB3FL Size=%d", dl0, len(cbzBytes))
	}

	// Explicit GET converts and caches the KePub on disk.
	dlRec := f.request("GET", devicePath+"/v1/books/"+comicAlias+"/download", "", nil, nil, 200)
	kepubSize := dlRec.Body.Len()
	if kepubSize == 0 || kepubSize == len(cbzBytes) {
		t.Fatalf("unexpected converted KePub size %d (cbz=%d)", kepubSize, len(cbzBytes))
	}
	readsAfterDownload := remoteReads.Load()
	if readsAfterDownload == 0 {
		t.Fatal("expected explicit GET download to read remote archive")
	}

	// Once cached, metadata and full sync report real cached KePub size via os.Stat with ZERO additional archive reads!
	metaRec := f.request("GET", devicePath+"/v1/library/"+comicAlias+"/metadata", "", nil, nil, 200)
	if hit := nanoRe.FindString(metaRec.Body.String()); hit != "" {
		t.Fatalf("metadata response contained sub-second timestamp %q", hit)
	}
	metaList := koboTestDecode[[]map[string]any](t, metaRec)
	warmDL := metaList[0]["DownloadUrls"].([]any)[0].(map[string]any)
	if warmDL["Format"] != "EPUB3FL" || int(warmDL["Size"].(float64)) != kepubSize {
		t.Fatalf("cached metadata DownloadUrls[0] = %+v, want Format=EPUB3FL Size=%d", warmDL, kepubSize)
	}
	warmSync := f.request("GET", devicePath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": koboCursor("force-full")}, 200)
	warmSyncMeta := koboTestDecode[[]map[string]any](t, warmSync)[0]["NewEntitlement"].(map[string]any)["BookMetadata"].(map[string]any)
	warmSyncDL := warmSyncMeta["DownloadUrls"].([]any)[0].(map[string]any)
	if int(warmSyncDL["Size"].(float64)) != kepubSize {
		t.Fatalf("cached sync DownloadUrls[0].Size = %v, want %d", warmSyncDL["Size"], kepubSize)
	}
	if remoteReads.Load() != readsAfterDownload {
		t.Fatalf("cached metadata/sync triggered extra remote archive reads: got %d, want %d", remoteReads.Load(), readsAfterDownload)
	}
}

func TestKoboThumbnailAllBranchesOutputJPEG(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Thumb Device"})

	assertValidJPEG := func(t *testing.T, rec *httptest.ResponseRecorder) image.Image {
		t.Helper()
		if rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("Content-Type = %q, want image/jpeg", rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", rec.Header().Get("Cache-Control"))
		}
		img, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("response body is not valid JPEG: %v", err)
		}
		return img
	}

	// Minimal valid 1x1 lossless WebP (VP8L).
	webpBytes, err := base64.StdEncoding.DecodeString("UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
	if err != nil {
		t.Fatal(err)
	}

	// 1a. Upload cover: transparent PNG -> JPEG with white background.
	var transPNGBuf bytes.Buffer
	transImg := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	if err := png.Encode(&transPNGBuf, transImg); err != nil {
		t.Fatal(err)
	}
	pngEPUB := koboFixtureZip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`),
		"book.opf":               []byte(`<package xmlns:dc="http://purl.org/dc/elements/1.1/"><metadata><dc:title>PNG Cover</dc:title></metadata><manifest><item id="t" href="ch.xhtml" media-type="application/xhtml+xml"/><item id="c" href="cover.png" media-type="image/png" properties="cover-image"/></manifest><spine><itemref idref="t"/></spine></package>`),
		"ch.xhtml":               []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>hi</p></body></html>`),
		"cover.png":              transPNGBuf.Bytes(),
	})
	pngUpload := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(pngEPUB), "", 201))
	pngThumb := f.request("GET", devicePath+"/v1/books/upload:"+pngUpload["id"].(string)+"/thumbnail", "", nil, nil, 200)
	decodedPNGThumb := assertValidJPEG(t, pngThumb)
	r, g, b, _ := decodedPNGThumb.At(0, 0).RGBA()
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Fatalf("transparent PNG did not composite onto white background: rgb=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// 1b. Upload cover: WebP -> JPEG.
	webpEPUB := koboFixtureZip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`),
		"book.opf":               []byte(`<package xmlns:dc="http://purl.org/dc/elements/1.1/"><metadata><dc:title>WebP Cover</dc:title></metadata><manifest><item id="t" href="ch.xhtml" media-type="application/xhtml+xml"/><item id="c" href="cover.webp" media-type="image/webp" properties="cover-image"/></manifest><spine><itemref idref="t"/></spine></package>`),
		"ch.xhtml":               []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>hi</p></body></html>`),
		"cover.webp":             webpBytes,
	})
	webpUpload := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(webpEPUB), "", 201))
	webpThumb := f.request("GET", devicePath+"/v1/books/upload:"+webpUpload["id"].(string)+"/thumbnail/300/400/80/false/image.jpg", "", nil, nil, 200)
	assertValidJPEG(t, webpThumb)

	// 2. Library cover: PNG and WebP book covers via thumbs -> JPEG, and missing cover -> JPEG placeholder.
	book := f.seedComic(false)
	if _, err := f.store.UpsertMetadataSource(t.Context(), database.MetadataSource{
		ID: "kobo-thumb-src", Kind: "offline_sqlite", Name: "Thumb Src", Enabled: true, Ready: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 2a. No cover -> JPEG placeholder (not PNG).
	placeholderRec := f.request("GET", devicePath+"/v1/books/comic:"+book.ID+"/thumbnail", "", nil, nil, 200)
	assertValidJPEG(t, placeholderRec)

	// 2b. Library book cover returning WebP -> converted to JPEG.
	if err := f.store.UpsertBookCoverCandidates(t.Context(), []database.BookCoverCandidate{{
		BookID: book.ID, SourceID: "kobo-thumb-src", EntryID: "e1", RankOrder: 1,
		CoverKind: database.CoverKindHTTPURL, CoverRef: "https://covers.example.invalid/webp-cover.webp", NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	f.server.thumbs.SetBookExternalCoverFetcher(func(_ context.Context, _, _, _, _ string) ([]byte, string, error) {
		return webpBytes, "image/webp", nil
	})
	libWebPRec := f.request("GET", devicePath+"/v1/books/comic:"+book.ID+"/thumbnail", "", nil, nil, 200)
	assertValidJPEG(t, libWebPRec)

	// 2c. Library book cover returning PNG -> converted to JPEG.
	var solidPNGBuf bytes.Buffer
	solidImg := image.NewRGBA(image.Rect(0, 0, 12, 16))
	for y := range 16 {
		for x := range 12 {
			solidImg.Set(x, y, color.RGBA{20, 120, 210, 255})
		}
	}
	if err := png.Encode(&solidPNGBuf, solidImg); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertBookCoverCandidates(t.Context(), []database.BookCoverCandidate{{
		BookID: book.ID, SourceID: "kobo-thumb-src", EntryID: "e2", RankOrder: 1,
		CoverKind: database.CoverKindHTTPURL, CoverRef: "https://covers.example.invalid/png-cover.png", NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	f.server.thumbs.SetBookExternalCoverFetcher(func(_ context.Context, _, _, _, _ string) ([]byte, string, error) {
		return solidPNGBuf.Bytes(), "image/png", nil
	})
	libPNGRec := f.request("GET", devicePath+"/v1/books/comic:"+book.ID+"/thumbnail/300/400/false/image.jpg", "", nil, nil, 200)
	assertValidJPEG(t, libPNGRec)
}

func TestKoboOfflineCompatEreader404ReadingServicesAndOIDC(t *testing.T) {
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	devicePath, deviceID := f.createDevice(owner, map[string]any{"name": "Offline Compat Device"})
	wantOrigin := "http://kobo.example.test"
	wantBase := wantOrigin + devicePath

	// 1. Static font/userguide/dictionary paths MUST return 404 both inside /kobo/{token}
	// (never falling into koboFallbackOK 200 {}) and at root when offline compat is enabled
	// (never redirecting 302/307 to /login).
	static404Paths := []string{
		"/ereader",
		"/ereader/",
		"/ereader/fonts/kobo-serif.ttf",
		"/userguide",
		"/userguide/en/guide.pdf",
		"/dictionaries",
		"/dictionaries/dicthtml-en.zip",
	}
	for _, p := range static404Paths {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			recKobo := f.request(method, devicePath+p, "", nil, nil, http.StatusNotFound)
			if strings.TrimSpace(recKobo.Body.String()) == "{}" {
				t.Fatalf("%s %s%s unexpectedly returned koboFallbackOK JSON", method, devicePath, p)
			}
			f.request(method, "/kobo/invalid-token"+p, "", nil, nil, http.StatusUnauthorized)

			recRoot := f.request(method, p, "", nil, nil, http.StatusNotFound)
			if recRoot.Header().Get("Location") != "" {
				t.Fatalf("root %s %s redirected to %q instead of 404", method, p, recRoot.Header().Get("Location"))
			}
			if recRoot.Header().Get("Cache-Control") != "private, no-store" || recRoot.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("root %s %s missing no-store/no-referrer headers: cc=%q rp=%q",
					method, p, recRoot.Header().Get("Cache-Control"), recRoot.Header().Get("Referrer-Policy"))
			}
		}
	}

	// 2. Reading Services stateless compatibility endpoints work both at root (no auth) and under /kobo/{token},
	// discard oversized bodies safely, and NEVER relax auth on Komga /api/v1/* or /api/v2/* routes.
	rsCases := []struct {
		method string
		path   string
		body   string
		want   string
	}{
		{http.MethodGet, "/api/v3/content/checkforchanges", "", `[]`},
		{http.MethodPost, "/api/v3/content/checkforchanges", `{"syncToken":"x"}`, `[]`},
		{http.MethodGet, "/api/v3/content/book-123/annotations", "", `{"annotations":[]}`},
		{http.MethodPatch, "/api/v3/content/book-123/annotations", `{"updatedAnnotations":[]}`, `{"annotations":[]}`},
		{http.MethodGet, "/api/v3/content/book-123/annotations/ann-9/attachments", "", `{}`},
		{http.MethodPost, "/api/v3/content/book-123/annotations/ann-9/attachments/blob.png", strings.Repeat("A", 128<<10), `{}`},
		{http.MethodPost, "/api/v1/ReadingSessions", `{"ReadingSessions":[{"Id":"s1"}]}`, `{"result":"Success"}`},
		{http.MethodGet, "/api/v1/ReadingSessions", "", `{"result":"Success"}`},
		{http.MethodGet, "/api/UserStorage/Metadata", "", `[]`},
		{http.MethodGet, "/api/UserStorage/Metadata/sync/items", "", `[]`},
	}
	for _, tc := range rsCases {
		for _, target := range []string{tc.path, devicePath + tc.path} {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			rec := f.request(tc.method, target, "", body, nil, http.StatusOK)
			if strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Fatalf("%s %s body = %q, want %q", tc.method, target, rec.Body.String(), tc.want)
			}
			if rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("%s %s missing security headers: cc=%q rp=%q",
					tc.method, target, rec.Header().Get("Cache-Control"), rec.Header().Get("Referrer-Policy"))
			}
		}
		f.request(tc.method, "/kobo/invalid-token"+tc.path, "", nil, nil, http.StatusUnauthorized)
	}

	// Non-matching root Reading Services variants and adjacent Komga API endpoints MUST stay 401.
	for _, protected := range []string{
		"/api/v3/content//annotations",
		"/api/v3/content/book-123/annotations/extra",
		"/api/v3/content/book-123/sub/annotations",
		"/api/v3/content/book-123/annotations//attachments",
		"/api/UserStorage/MetadataOther",
		"/api/v1/books",
		"/api/v1/series",
		"/api/v1/libraries",
		"/api/v1/readlists",
		"/api/v2/users/me",
	} {
		f.request(http.MethodGet, protected, "", nil, nil, http.StatusUnauthorized)
	}

	// 3. OIDC offline stubs under /kobo/{token}.
	oidcRec := f.request(http.MethodGet, devicePath+"/.well-known/openid-configuration", "", nil, nil, http.StatusOK)
	oidc := koboTestDecode[map[string]string](t, oidcRec)
	if oidc["authorization_endpoint"] != wantBase+"/oauth/authorize" ||
		oidc["token_endpoint"] != wantBase+"/oauth/token" ||
		oidc["userinfo_endpoint"] != wantBase+"/oauth/userinfo" {
		t.Fatalf("unexpected OIDC configuration: %+v", oidc)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/.well-known/openid-configuration", "", nil, nil, http.StatusUnauthorized)

	authOK := f.request(http.MethodGet, devicePath+"/oauth/authorize?state=abc-123_XYZ", "", nil, nil, http.StatusFound)
	if got := authOK.Header().Get("Location"); got != "kobo://UserAuthenticated?code=offline&state=abc-123_XYZ" {
		t.Fatalf("oauth authorize Location = %q, want kobo://UserAuthenticated?code=offline&state=abc-123_XYZ", got)
	}
	authCRLF := f.request(http.MethodGet, devicePath+"/oauth/authorize?state=ok%0d%0aSet-Cookie:%20evil=1%20%E4%B8%AD%E6%96%87", "", nil, nil, http.StatusFound)
	loc := authCRLF.Header().Get("Location")
	if !strings.HasPrefix(loc, "kobo://UserAuthenticated?code=offline&state=") {
		t.Fatalf("unexpected sanitized redirect Location: %q", loc)
	}
	if strings.ContainsAny(loc, "\r\n ") || authCRLF.Header().Get("Set-Cookie") != "" {
		t.Fatalf("CRLF/space header injection leaked in Location=%q Set-Cookie=%q", loc, authCRLF.Header().Get("Set-Cookie"))
	}
	if strings.Contains(loc, "中文") || !strings.Contains(loc, "%E4%B8%AD%E6%96%87") {
		t.Fatalf("non-ASCII state was not QueryEscaped: %q", loc)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/oauth/authorize?state=ok", "", nil, nil, http.StatusUnauthorized)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		tokRec := f.request(method, devicePath+"/oauth/token", "", strings.NewReader("grant_type=authorization_code"), nil, http.StatusOK)
		tok := koboTestDecode[map[string]any](t, tokRec)
		if tok["access_token"] != "offline" || tok["refresh_token"] != "offline" ||
			tok["expires_in"].(float64) != 31536000 || tok["token_type"] != "Bearer" {
			t.Fatalf("%s /oauth/token unexpected payload: %+v", method, tok)
		}
		f.request(method, "/kobo/invalid-token/oauth/token", "", nil, nil, http.StatusUnauthorized)
	}

	userInfoRec := f.request(http.MethodGet, devicePath+"/oauth/userinfo", "", nil, nil, http.StatusOK)
	userInfo := koboTestDecode[map[string]string](t, userInfoRec)
	if userInfo["sub"] != deviceID {
		t.Fatalf("/oauth/userinfo sub = %q, want %q", userInfo["sub"], deviceID)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/oauth/userinfo", "", nil, nil, http.StatusUnauthorized)

	// 4. Disabling kobo_offline_compat_enabled stops intercepting root compat paths:
	// Reading Services API paths return 401 and /ereader|/userguide|/dictionaries redirect to /login.
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{"kobo_offline_compat_enabled": false}, http.StatusOK)
	for _, tc := range rsCases {
		f.request(tc.method, tc.path, "", nil, nil, http.StatusUnauthorized)
	}
	for _, p := range []string{"/ereader/fonts/kobo-serif.ttf", "/userguide/en/guide.pdf", "/dictionaries/dicthtml-en.zip"} {
		rec := f.request(http.MethodGet, p, "", nil, nil, http.StatusTemporaryRedirect)
		if !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Fatalf("disabled compat root %s redirected to %q, want /login", p, rec.Header().Get("Location"))
		}
		// Inside /kobo/{token}, font/userguide/dictionary paths still return 404 (never 200 {}).
		f.request(http.MethodGet, devicePath+p, "", nil, nil, http.StatusNotFound)
	}
}

func TestKoboSeriesMetadataFormatsAndCacheKeyIsolation(t *testing.T) {
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	root := f.t.TempDir()
	if err := f.store.UpsertLibrary(t.Context(), database.Library{
		ID: "mlib", Name: "Meta Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	cbzRaw := koboFixtureZip(t, map[string][]byte{"1.png": koboFixturePNG(t)})
	epubRaw := koboFixtureEPUB(t)
	for name, content := range map[string][]byte{
		"vol2_5.cbz":        cbzRaw,
		"vol0.cbz":          cbzRaw,
		"comic_book.epub":   epubRaw,
		"reflow_book.epub":  epubRaw,
		"reflow.kepub.epub": epubRaw,
	} {
		if err := os.WriteFile(filepath.Join(root, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('mseries','mlib','ms','Folder Series Name','Folder Series Name',5,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,epub_layout,created_at,updated_at,seen_scan_id) VALUES
('b_cbz','mseries','mlib','vol2_5.cbz','','Vol 2.5.cbz',?,'',2.5,'unknown',?,?,'scan'),
('b_zero','mseries','mlib','vol0.cbz','','Special.cbz',?,'',0,'unknown',?,?,'scan'),
('b_comic_epub','mseries','mlib','comic_book.epub','','Comic.epub',?,'',1,'comic',?,?,'scan'),
('b_reflow_epub','mseries','mlib','reflow_book.epub','','Novel.epub',?,'',2,'reflow',?,?,'scan'),
('b_reflow_kepub','mseries','mlib','reflow.kepub.epub','','Novel.kepub.epub',?,'',3,'unknown',?,?,'scan')`,
		len(cbzRaw), now, now,
		len(cbzRaw), now, now,
		len(epubRaw), now, now,
		len(epubRaw), now, now,
		len(epubRaw), now, now)

	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", owner,
		map[string]any{"name": "Meta Format Col", "seriesIds": []string{"mseries"}}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), owner, map[string]bool{"koboSync": true}, http.StatusNoContent)

	// Also upload a /kobo-send book to confirm upload format stays KEPUB and omits Series.
	uploadResp := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(epubRaw), "", http.StatusCreated))
	uploadAlias := database.KoboAliasID("upload", uploadResp["id"].(string))

	devicePath, deviceID := f.createDevice(owner, map[string]any{"name": "Format Device"})
	dev, err := f.store.KoboDeviceByID(t.Context(), deviceID)
	if err != nil {
		t.Fatal(err)
	}
	bookCBZ, err := f.store.BookByID(t.Context(), "b_cbz")
	if err != nil {
		t.Fatal(err)
	}
	cacheKeyBefore := kobo.ComicCacheKey(bookCBZ, dev)

	// Download CBZ once so its .kepub.epub is cached on disk.
	f.request(http.MethodGet, devicePath+"/v1/books/comic:b_cbz/download", "", nil, nil, http.StatusOK)
	cachedPathBefore, ok := f.server.kobo.Cache.Get(cacheKeyBefore)
	if !ok {
		t.Fatal("expected downloaded comic to be cached under kobo.ComicCacheKey")
	}

	// Initial sync before series_metadata exists: Series.Name falls back to folder name, formats match rules.
	sync1 := f.request(http.MethodGet, devicePath+"/v1/library/sync", "", nil, nil, http.StatusOK)
	cursor1 := sync1.Header().Get("x-kobo-synctoken")
	byID := map[string]map[string]any{}
	for _, entry := range koboTestDecode[[]map[string]any](t, sync1) {
		ne := entry["NewEntitlement"].(map[string]any)
		m := ne["BookMetadata"].(map[string]any)
		byID[m["EntitlementId"].(string)] = m
	}

	wantSeriesID := database.KoboAliasID("series", "mseries")
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	if !hex32.MatchString(wantSeriesID) {
		t.Fatalf("series alias ID %q is not 32-char hex", wantSeriesID)
	}

	checkFormat := func(bookID, want string) {
		t.Helper()
		alias := database.KoboAliasID("comic", bookID)
		m := byID[alias]
		if m == nil {
			t.Fatalf("missing synced metadata for %s (%s)", bookID, alias)
		}
		got := m["DownloadUrls"].([]any)[0].(map[string]any)["Format"].(string)
		if got != want {
			t.Fatalf("book %s Format = %q, want %q", bookID, got, want)
		}
	}
	checkFormat("b_cbz", "EPUB3FL")
	checkFormat("b_zero", "EPUB3FL")
	checkFormat("b_comic_epub", "EPUB3FL")
	checkFormat("b_reflow_epub", "EPUB3")
	checkFormat("b_reflow_kepub", "KEPUB")

	uploadMeta := byID[uploadAlias]
	if uploadMeta["DownloadUrls"].([]any)[0].(map[string]any)["Format"] != "KEPUB" {
		t.Fatalf("upload Format = %v, want KEPUB", uploadMeta["DownloadUrls"])
	}
	if _, hasSeries := uploadMeta["Series"]; hasSeries {
		t.Fatalf("upload metadata should not have Series: %+v", uploadMeta["Series"])
	}

	cbzMeta := byID[database.KoboAliasID("comic", "b_cbz")]
	seriesObj := cbzMeta["Series"].(map[string]any)
	if seriesObj["Id"] != wantSeriesID || seriesObj["Name"] != "Folder Series Name" ||
		seriesObj["Number"] != "2.5" || seriesObj["NumberFloat"].(float64) != 2.5 {
		t.Fatalf("unexpected fallback Series object: %+v", seriesObj)
	}
	if cbzMeta["Language"] != "en" {
		t.Fatalf("empty language should default to en, got %v", cbzMeta["Language"])
	}
	zeroSeriesObj := byID[database.KoboAliasID("comic", "b_zero")]["Series"].(map[string]any)
	if _, hasNum := zeroSeriesObj["Number"]; hasNum {
		t.Fatalf("NumberSort=0 should omit Number/NumberFloat: %+v", zeroSeriesObj)
	}
	if _, hasNumFloat := zeroSeriesObj["NumberFloat"]; hasNumFloat {
		t.Fatalf("NumberSort=0 should omit NumberFloat: %+v", zeroSeriesObj)
	}

	// Insert series_metadata with scraped title, duplicate authors, summary, language:
	// must trigger metadata refresh on next sync WITHOUT changing ComicCacheKey!
	f.sql(`INSERT INTO series_metadata(series_id,title,authors_json,summary,language,updated_at)
VALUES('mseries','Scraped Series Title','[{"name":"Author One","role":"writer"},{"name":"Author One","role":"artist"},{"name":"Author Two","role":"penciller"}]','Exciting adventure story.','ja',?)`, now)

	bookCBZAfter, err := f.store.BookByID(t.Context(), "b_cbz")
	if err != nil {
		t.Fatal(err)
	}
	if gotKey := kobo.ComicCacheKey(bookCBZAfter, dev); gotKey != cacheKeyBefore {
		t.Fatalf("ComicCacheKey changed after series_metadata edit: before=%+v after=%+v", cacheKeyBefore, gotKey)
	}
	if cachedPathAfter, ok := f.server.kobo.Cache.Get(cacheKeyBefore); !ok || cachedPathAfter != cachedPathBefore {
		t.Fatalf("cached .kepub.epub lost after series_metadata edit: ok=%v path=%q want %q", ok, cachedPathAfter, cachedPathBefore)
	}

	sync2 := f.request(http.MethodGet, devicePath+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor1}, http.StatusOK)
	sync2Entries := koboTestDecode[[]map[string]any](t, sync2)
	if len(sync2Entries) != 5 {
		t.Fatalf("expected 5 refreshed comic entitlements after series_metadata update, got %d", len(sync2Entries))
	}
	var refreshedMeta map[string]any
	cbzAlias := database.KoboAliasID("comic", "b_cbz")
	for _, e := range sync2Entries {
		ne, ok := e["NewEntitlement"].(map[string]any)
		if !ok {
			t.Fatalf("expected NewEntitlement for metadata refresh, got %+v", e)
		}
		m := ne["BookMetadata"].(map[string]any)
		if m["EntitlementId"] == cbzAlias {
			refreshedMeta = m
		}
	}
	if refreshedMeta == nil {
		t.Fatalf("missing refreshed metadata for %s in sync2", cbzAlias)
	}

	// Also verify GET /v1/library/{id}/metadata matches sync output identically.
	singleRec := f.request(http.MethodGet, devicePath+"/v1/library/"+cbzAlias+"/metadata", "", nil, nil, http.StatusOK)
	singleMeta := koboTestDecode[[]map[string]any](t, singleRec)[0]
	for label, m := range map[string]map[string]any{"sync": refreshedMeta, "metadata": singleMeta} {
		if m["Description"] != "Exciting adventure story." || m["Language"] != "ja" {
			t.Fatalf("%s Description=%v Language=%v", label, m["Description"], m["Language"])
		}
		contribs := m["Contributors"].([]any)
		if len(contribs) != 2 || contribs[0] != "Author One" || contribs[1] != "Author Two" {
			t.Fatalf("%s Contributors = %+v, want [Author One Author Two]", label, contribs)
		}
		roles := m["ContributorRoles"].([]any)
		if len(roles) != 2 || roles[0].(map[string]any)["Name"] != "Author One" || roles[1].(map[string]any)["Name"] != "Author Two" {
			t.Fatalf("%s ContributorRoles = %+v", label, roles)
		}
		so := m["Series"].(map[string]any)
		if so["Id"] != wantSeriesID || so["Name"] != "Scraped Series Title" || so["Number"] != "2.5" || so["NumberFloat"].(float64) != 2.5 {
			t.Fatalf("%s Series = %+v", label, so)
		}
	}
}

func TestKoboAutoPreconvertSlidingWindow(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	// Speed up conversion limiter inside this test after asserting default 1 QPS.
	if qps := f.server.kobo.Queue.Status().QPS; qps != kobo.DefaultConversionQPS {
		t.Fatalf("default kobo queue QPS = %v, want %v", qps, kobo.DefaultConversionQPS)
	}
	if err := f.server.kobo.Queue.SetQPS(1000); err != nil {
		t.Fatal(err)
	}

	// Verify kobo_auto_preconvert_enabled is configurable via /admin/api/settings.
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: true,
	}, http.StatusOK)
	settings := koboTestDecode[map[string]string](t, f.request(http.MethodGet, "/admin/api/settings", owner, nil, nil, http.StatusOK))
	if settings[kobo.SettingAutoPreconvertEnabled] != "true" {
		t.Fatalf("GET /admin/api/settings %s = %q, want true", kobo.SettingAutoPreconvertEnabled, settings[kobo.SettingAutoPreconvertEnabled])
	}

	root := t.TempDir()
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-sw", Name: "Sliding Window", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-sw','lib-sw','ser-sw','Sliding Series','',14,?,?,'scan')`, now, now)

	cbzRaw := koboFixtureZip(t, map[string][]byte{"001.png": koboFixturePNG(t)})
	epubRaw := koboFixtureEPUB(t)

	insertBook := func(id, name string, raw []byte, sortNum float64) database.Book {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'ser-sw','lib-sw',?,'',?,?,'',?,?,?,'scan')`, id, name, name, len(raw), sortNum, now, now)
		b, err := f.store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	completedBook := insertBook("sw-00", "Vol00.cbz", cbzRaw, 0)
	epubBook := insertBook("sw-epub", "Vol00b.epub", epubRaw, 0.5)
	comics := make([]database.Book, 12)
	for i := range 12 {
		id := fmt.Sprintf("sw-%02d", i+1)
		name := fmt.Sprintf("Vol%02d.cbz", i+1)
		comics[i] = insertBook(id, name, cbzRaw, float64(i+1))
	}
	// Mark sw-00 already completed so it must be skipped.
	f.sql(`INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
VALUES(?,'sw-00','ser-sw',1,1,?,?,?)`, database.PrimaryAdminUserID, now, now, now)

	devicePath, deviceID := f.createDevice(owner, map[string]any{"name": "Window Kobo"})
	device, err := f.store.KoboDeviceByID(ctx, deviceID)
	if err != nil {
		t.Fatal(err)
	}

	waitQueueIdle := func(wantCompleted uint64) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			st := f.server.kobo.Queue.Status()
			if st.CompletedCount >= wantCompleted && st.ActiveJob == nil && len(st.QueuedJobs) == 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for Kobo queue completed>=%d; status=%+v", wantCompleted, f.server.kobo.Queue.Status())
	}

	// 1. Bind collection to Kobo sync -> triggers sliding window for first 10 unread comics only.
	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", owner,
		map[string]any{"name": "Window Sync", "seriesIds": []string{"ser-sw"}}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), owner,
		map[string]any{"koboSync": true}, http.StatusNoContent)

	waitQueueIdle(10)

	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(completedBook, device)) {
		t.Fatalf("already-completed book %s must not be auto-preconverted", completedBook.ID)
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(epubBook, device)) {
		t.Fatalf("native EPUB %s must not be auto-preconverted", epubBook.ID)
	}
	for i := range 10 {
		if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[i], device)) {
			t.Fatalf("expected unread comic %s (#%d) to be cached in 10-book window", comics[i].ID, i+1)
		}
	}
	for _, idx := range []int{10, 11} {
		if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[idx], device)) {
			t.Fatalf("comic %s (#%d) outside 10-book window must not be preconverted yet", comics[idx].ID, idx+1)
		}
	}

	// 2. Read-only GET /v1/library/sync and HEAD /download for uncached sw-12 must NEVER trigger conversion.
	beforeSyncStatus := f.server.kobo.Queue.Status()
	f.request(http.MethodGet, devicePath+"/v1/library/sync", "", nil, nil, http.StatusOK)
	sw12Alias := database.KoboAliasID("comic", comics[11].ID)
	f.request(http.MethodHead, devicePath+"/v1/books/"+sw12Alias+"/download", "", nil, nil, http.StatusOK)
	afterSyncStatus := f.server.kobo.Queue.Status()
	if afterSyncStatus.CompletedCount != beforeSyncStatus.CompletedCount ||
		afterSyncStatus.ActiveJob != nil || len(afterSyncStatus.QueuedJobs) != 0 ||
		f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[11], device)) {
		t.Fatalf("read-only GET sync / HEAD download triggered unexpected conversion: before=%+v after=%+v", beforeSyncStatus, afterSyncStatus)
	}

	// 3. Mark sw-01 completed via Kobo PUT /v1/library/{id}/state -> slides window and pre-converts sw-11 only.
	sw01Alias := database.KoboAliasID("comic", comics[0].ID)
	finishedStamp := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	f.jsonRequest(http.MethodPut, devicePath+"/v1/library/"+sw01Alias+"/state", "", map[string]any{
		"ReadingStates": []map[string]any{{
			"EntitlementId":   sw01Alias,
			"LastModified":    finishedStamp,
			"StatusInfo":      map[string]any{"Status": "Finished", "LastModified": finishedStamp},
			"CurrentBookmark": map[string]any{"ProgressPercent": 100.0, "LastModified": finishedStamp},
		}},
	}, http.StatusOK)

	waitQueueIdle(11)
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[10], device)) {
		t.Fatalf("marking sw-01 finished must slide window and preconvert sw-11")
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[11], device)) {
		t.Fatalf("sw-12 must still remain outside the 10-book window after only sw-01 finished")
	}

	// 4. Setting kobo_auto_preconvert_enabled=false disables auto preconversion completely.
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: false,
	}, http.StatusOK)
	sw02Alias := database.KoboAliasID("comic", comics[1].ID)
	finishedStamp2 := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339)
	f.jsonRequest(http.MethodPut, devicePath+"/v1/library/"+sw02Alias+"/state", "", map[string]any{
		"ReadingStates": []map[string]any{{
			"EntitlementId":   sw02Alias,
			"LastModified":    finishedStamp2,
			"StatusInfo":      map[string]any{"Status": "Finished", "LastModified": finishedStamp2},
			"CurrentBookmark": map[string]any{"ProgressPercent": 100.0, "LastModified": finishedStamp2},
		}},
	}, http.StatusOK)
	if got := f.server.kobo.EnqueueSyncedWindowForUser(ctx, database.PrimaryAdminUserID); got != 0 {
		t.Fatalf("EnqueueSyncedWindowForUser with setting disabled = %d, want 0", got)
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[11], device)) {
		t.Fatalf("sw-12 must not be preconverted while kobo_auto_preconvert_enabled=false")
	}

	// 5. 50% Cache.MaxBytes budget truncation + oversized 1st book guaranteed pass.
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: true,
	}, http.StatusOK)
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	makePaddedCBZ := func(padBytes int) []byte {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("001.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(koboFixturePNG(t)); err != nil {
			t.Fatal(err)
		}
		if padBytes > 0 {
			pw, err := zw.CreateHeader(&zip.FileHeader{Name: "pad.txt", Method: zip.Store})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pw.Write(make([]byte, padBytes)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	rewriteComicSize := func(id, name string, padBytes int) database.Book {
		t.Helper()
		raw := makePaddedCBZ(padBytes)
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.sql(`UPDATE books SET size=? WHERE id=?`, len(raw), id)
		b, err := f.store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// Make total cache limit 400 KiB -> 50% budget = 200 KiB.
	// Give unread comics real ~90 KiB CBZ files -> only first 2 unread comics (~180 KiB <= 200 KiB) fit.
	const cacheCap = 400 << 10
	if err := f.server.kobo.Cache.SetMaxBytes(cacheCap); err != nil {
		t.Fatal(err)
	}
	for i := 2; i < 12; i++ {
		comics[i] = rewriteComicSize(fmt.Sprintf("sw-%02d", i+1), fmt.Sprintf("Vol%02d.cbz", i+1), 90<<10)
	}
	if enq := f.server.kobo.EnqueueSyncedWindowForDevice(ctx, deviceID); enq != 2 {
		t.Fatalf("budget-capped EnqueueSyncedWindowForDevice = %d, want 2 (~180 KiB <= 200 KiB)", enq)
	}
	waitQueueIdle(13)
	// First 2 unread comics are sw-03 and sw-04 because sw-01 & sw-02 are completed.
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[2], device)) ||
		!f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[3], device)) {
		t.Fatalf("expected sw-03 and sw-04 cached under 50%% budget cap")
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[4], device)) {
		t.Fatalf("sw-05 exceeded 50%% budget cap and must not be preconverted")
	}

	// Oversized 1st book (> 50% maxBudget) still gets guaranteed pass for 1 book only.
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	comics[2] = rewriteComicSize("sw-03", "Vol03.cbz", 300<<10) // > 200 KiB half-budget
	comics[3] = rewriteComicSize("sw-04", "Vol04.cbz", 10<<10)
	if enq := f.server.kobo.EnqueueSyncedWindowForDevice(ctx, deviceID); enq != 1 {
		t.Fatalf("oversized 1st-book EnqueueSyncedWindowForDevice = %d, want 1", enq)
	}
	waitQueueIdle(14)
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[2], device)) {
		t.Fatalf("oversized 1st unread book sw-03 must receive guaranteed pass")
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[3], device)) {
		t.Fatalf("second book sw-04 must not be enqueued when 1st book already exceeds budget")
	}

	// 6. Cross-user isolation: another user's Kobo device is never enqueued by owner's trigger.
	if err := f.server.kobo.Cache.SetMaxBytes(10 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	for i := 2; i < 12; i++ {
		comics[i] = rewriteComicSize(fmt.Sprintf("sw-%02d", i+1), fmt.Sprintf("Vol%02d.cbz", i+1), 0)
	}
	otherUser, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-other", Password: koboFixturePassword, AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Disable auto-preconvert while provisioning otherUser's device (LTR profile so cache keys differ from owner's RTL).
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{kobo.SettingAutoPreconvertEnabled: false}, http.StatusOK)
	_, otherDeviceID := f.createDevice("kobo-other", map[string]any{"name": "Other User Kobo", "readingDirection": "LTR"})
	otherCol := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", "kobo-other",
		map[string]any{"name": "Other Sync", "seriesIds": []string{"ser-sw"}}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+otherCol["id"].(string), "kobo-other",
		map[string]any{"koboSync": true}, http.StatusNoContent)
	otherCtx := database.WithUserScope(ctx, otherUser.Scope())
	otherDevice, err := f.store.KoboDeviceByID(otherCtx, otherDeviceID)
	if err != nil {
		t.Fatal(err)
	}

	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{kobo.SettingAutoPreconvertEnabled: true}, http.StatusOK)
	// Calling with otherUser's scope for owner's userID must fail-closed (0).
	if got := f.server.kobo.EnqueueSyncedWindowForUser(otherCtx, database.PrimaryAdminUserID); got != 0 {
		t.Fatalf("cross-user EnqueueSyncedWindowForUser = %d, want 0", got)
	}
	// Owner trigger must only touch owner's device (sw-03..sw-12 = 10 unread), never otherUser's device.
	startCompleted := f.server.kobo.Queue.Status().CompletedCount
	enqOwner := f.server.kobo.EnqueueSyncedWindowForUser(ctx, database.PrimaryAdminUserID)
	if enqOwner != 10 {
		t.Fatalf("owner EnqueueSyncedWindowForUser = %d, want 10", enqOwner)
	}
	waitQueueIdle(startCompleted + 10)
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(comics[2], otherDevice)) {
		t.Fatalf("owner window trigger leaked conversion onto otherUser's Kobo device")
	}
}

func TestKoboCrossDeviceCompletionPreconvertAndQueueTitles(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"
	if err := f.server.kobo.Queue.SetQPS(1000); err != nil {
		t.Fatal(err)
	}
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: true,
	}, http.StatusOK)

	root := t.TempDir()
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-r14", Name: "CrossDevice", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('ser-a','lib-r14','ser-a','Series A','',12,?,?,'scan'),
('ser-b','lib-r14','ser-b','Series B','',2,?,?,'scan')`, now, now, now, now)
	f.sql(`INSERT INTO series_metadata(series_id,title,updated_at) VALUES('ser-a','Displayed Series A',?)`, now)

	cbzRaw := koboFixtureZip(t, map[string][]byte{"001.png": koboFixturePNG(t)})
	insertBook := func(id, seriesID, name string, sortNum float64) database.Book {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), cbzRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?, 'lib-r14',?,'',?,?,'',?,?,?,'scan')`, id, seriesID, name, name, len(cbzRaw), sortNum, now, now)
		b, err := f.store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	booksA := make([]database.Book, 12)
	for i := range 12 {
		booksA[i] = insertBook(fmt.Sprintf("r14-a%02d", i+1), "ser-a", fmt.Sprintf("a%02d.cbz", i+1), float64(i+1))
	}
	f.sql(`INSERT INTO book_metadata(book_id,title,updated_at) VALUES('r14-a01','Volume 1 Special',?)`, now)
	bookB1 := insertBook("r14-b01", "ser-b", "b01.cbz", 1)
	bookB2 := insertBook("r14-b02", "ser-b", "b02.cbz", 2)

	_, deviceID := f.createDevice(owner, map[string]any{"name": "CrossDevice Kobo"})
	device, err := f.store.KoboDeviceByID(ctx, deviceID)
	if err != nil {
		t.Fatal(err)
	}

	waitQueueIdle := func(wantCompleted uint64) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			st := f.server.kobo.Queue.Status()
			if st.CompletedCount >= wantCompleted && st.ActiveJob == nil && len(st.QueuedJobs) == 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for Kobo queue completed>=%d; status=%+v", wantCompleted, f.server.kobo.Queue.Status())
	}

	// Bind collection [ser-a, ser-b] -> first 10 unread (a01..a10) preconvert.
	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", owner,
		map[string]any{"name": "Cross Sync", "seriesIds": []string{"ser-a", "ser-b"}}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), owner,
		map[string]any{"koboSync": true}, http.StatusNoContent)
	waitQueueIdle(10)

	// 1. Road-1: PATCH /read-progress with completed=false must NOT advance window.
	f.jsonRequest(http.MethodPatch, "/api/v1/books/r14-a01/read-progress", owner,
		map[string]any{"page": 1, "completed": false}, http.StatusNoContent)
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(booksA[10], device)) {
		t.Fatalf("incomplete PATCH must not slide Kobo preconvert window")
	}

	// 2. Road-1: PATCH /read-progress newly entering completed=true advances window to preconvert a11!
	f.jsonRequest(http.MethodPatch, "/api/v1/books/r14-a01/read-progress", owner,
		map[string]any{"page": 1, "completed": true}, http.StatusNoContent)
	waitQueueIdle(11)
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(booksA[10], device)) {
		t.Fatalf("completing r14-a01 via PATCH must trigger Kobo window to preconvert r14-a11")
	}
	if f.server.kobo.Cache.Has(kobo.ComicCacheKey(booksA[11], device)) {
		t.Fatalf("r14-a12 must still be outside 10-book window")
	}

	// Re-patching already-completed r14-a01 must NOT re-trigger preconvert (even if we clear a02 cache first).
	if err := f.server.kobo.Cache.Clear(); err != nil {
		t.Fatal(err)
	}
	beforeRepeat := f.server.kobo.Queue.Status().CompletedCount
	f.jsonRequest(http.MethodPatch, "/api/v1/books/r14-a01/read-progress", owner,
		map[string]any{"page": 1, "completed": true}, http.StatusNoContent)
	time.Sleep(80 * time.Millisecond)
	if got := f.server.kobo.Queue.Status().CompletedCount; got != beforeRepeat {
		t.Fatalf("repeating completed=true PATCH on already-completed book must not re-trigger preconvert: %d -> %d", beforeRepeat, got)
	}

	// 2b. Road-1: POST /read-progress/beacon newly entering completed=true also triggers Kobo sliding window!
	ownerUser, _, err := f.store.UserByUsername(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	beaconBody := fmt.Sprintf(`{"page":1,"completed":true,"writerId":"%s","sequence":1}`, strings.Repeat("c", 32))
	f.request(http.MethodPost, "/api/v1/books/r14-a02/read-progress/beacon?u="+ownerUser.ID, owner,
		strings.NewReader(beaconBody), map[string]string{"Content-Type": "text/plain;charset=UTF-8"}, http.StatusNoContent)
	// After cache clear, unread window is [a03..a12] (10 books).
	waitQueueIdle(beforeRepeat + 10)
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(booksA[11], device)) {
		t.Fatalf("completing r14-a02 via beacon must trigger Kobo window to preconvert r14-a12")
	}

	// 3. Road-1: POST /series/{id}/read-progress (markKomgaSeriesRead) advances window to ser-b (b01, b02)!
	beforeSeriesRead := f.server.kobo.Queue.Status().CompletedCount
	f.request(http.MethodPost, "/api/v1/series/ser-a/read-progress", owner, nil, nil, http.StatusNoContent)
	waitQueueIdle(beforeSeriesRead + 2)
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(bookB1, device)) || !f.server.kobo.Cache.Has(kobo.ComicCacheKey(bookB2, device)) {
		t.Fatalf("markKomgaSeriesRead on ser-a must trigger Kobo window to preconvert ser-b books")
	}

	// 4. Road-4: GET /admin/api/kobo/queue returns activeJob bookTitle, seriesTitle, and displayTitle.
	started := make(chan struct{})
	release := make(chan struct{})
	if err := f.server.kobo.Queue.Enqueue(kobo.Job{
		Key: kobo.CacheKey{BookID: "r14-a01", ProfileHash: "title-test", Revision: "rev1"},
		Convert: func(jobCtx context.Context, w io.Writer, _ func(context.Context) error) error {
			close(started)
			select {
			case <-release:
			case <-jobCtx.Done():
				return jobCtx.Err()
			}
			_, err := w.Write([]byte("ok"))
			return err
		},
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	qResp := koboTestDecode[map[string]map[string]any](t, f.jsonRequest(http.MethodGet, "/admin/api/kobo/queue", owner, nil, http.StatusOK))["koboQueue"]
	close(release)
	active, ok := qResp["activeJob"].(map[string]any)
	if !ok {
		t.Fatalf("expected activeJob map, got %#v", qResp["activeJob"])
	}
	if active["bookId"] != "r14-a01" ||
		active["bookTitle"] != "Volume 1 Special" ||
		active["seriesTitle"] != "Displayed Series A" ||
		active["displayTitle"] != "Displayed Series A · Volume 1 Special" {
		t.Fatalf("unexpected activeJob titles: %#v", active)
	}
}

func TestKoboUnlockArchivePasswordClearsBookCooldown(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"
	if err := f.server.kobo.Queue.SetQPS(1000); err != nil {
		t.Fatal(err)
	}
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: true,
	}, http.StatusOK)

	root := t.TempDir()
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-pw-cool", Name: "Encrypted Kobo Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	encPath := filepath.Join(root, "secret01.cbz")
	writeEncryptedCBZForHTTPTest(t, encPath, "kobo-unlock-pass", 2, true)
	info, err := os.Stat(encPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-pw','lib-pw-cool','ser-pw','Encrypted Series','',1,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-pw','ser-pw','lib-pw-cool','secret01.cbz','','secret01.cbz',?,'',1,?,?,'scan')`, info.Size(), now, now)
	encBook, err := f.store.BookByID(ctx, "book-pw")
	if err != nil {
		t.Fatal(err)
	}

	_, deviceID := f.createDevice(owner, map[string]any{"name": "Unlock Cooldown Kobo"})
	device, err := f.store.KoboDeviceByID(ctx, deviceID)
	if err != nil {
		t.Fatal(err)
	}
	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", owner,
		map[string]any{"name": "Encrypted Sync", "seriesIds": []string{"ser-pw"}}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), owner,
		map[string]any{"koboSync": true}, http.StatusNoContent)

	// Wait for initial auto-preconvert failure (missing password) to enter cooldown.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := f.server.kobo.Queue.Status()
		if st.FailedCount >= 1 && st.ActiveJob == nil && len(st.QueuedJobs) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := f.server.kobo.Queue.Status(); st.FailedCount < 1 {
		t.Fatalf("expected encrypted book auto-preconvert to fail into cooldown: %+v", st)
	}

	// While in cooldown (before password unlock), EnqueueSyncedWindowForDevice must skip book-pw!
	ownerUser, _, err := f.store.UserByUsername(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	ownerScopeCtx := database.WithUserScope(ctx, ownerUser.Scope())
	if enq := f.server.kobo.EnqueueSyncedWindowForDevice(ownerScopeCtx, device.ID); enq != 0 {
		t.Fatalf("while in cooldown expected 0 enqueued, got %d", enq)
	}

	// Unlock book via POST /admin/api/books/book-pw/unlock -> calls ClearBookCooldown immediately!
	f.jsonRequest(http.MethodPost, "/admin/api/books/book-pw/unlock", owner,
		map[string]any{"password": "kobo-unlock-pass"}, http.StatusOK)

	// Immediately after unlock, sliding window MUST enqueue & convert book-pw without waiting for 1h cooldown!
	enqAfter := f.server.kobo.EnqueueSyncedWindowForDevice(ownerScopeCtx, device.ID)
	if enqAfter != 1 {
		t.Fatalf("after password unlock expected 1 enqueued, got %d", enqAfter)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := f.server.kobo.Queue.Status()
		if st.CompletedCount >= 1 && st.ActiveJob == nil && len(st.QueuedJobs) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !f.server.kobo.Cache.Has(kobo.ComicCacheKey(encBook, device)) {
		t.Fatalf("unlocked book-pw was not converted into Kobo cache after ClearBookCooldown")
	}
}

func TestKoboDeleteEntitlementAntiZombieRestoreAndCatalogRevision(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	other, err := f.store.CreateUser(ctx, database.CreateUserInput{Username: "kobo-dismiss-foreign", Password: koboFixturePassword})
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "klib-dm", Name: "Dismiss Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rawZip := koboFixtureZip(t, map[string][]byte{"1.png": koboFixturePNG(t)})
	for _, fn := range []string{"s1-v1.cbz", "s1-v2.cbz", "s2-v1.cbz"} {
		if err := os.WriteFile(filepath.Join(root, fn), rawZip, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('ser-dm-1','klib-dm','dm1','Dismiss Series 1','s1',2,?,?,'scan'),
('ser-dm-2','klib-dm','dm2','Dismiss Series 2','s2',1,?,?,'scan')`, now, now, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('book-dm-1a','ser-dm-1','klib-dm','s1-v1.cbz','','Vol 1.cbz',?,'',1,?,?,'scan'),
('book-dm-1b','ser-dm-1','klib-dm','s1-v2.cbz','','Vol 2.cbz',?,'',2,?,?,'scan'),
('book-dm-2a','ser-dm-2','klib-dm','s2-v1.cbz','','Vol 1.cbz',?,'',1,?,?,'scan')`,
		len(rawZip), now, now, len(rawZip), now, now, len(rawZip), now, now)

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Dismiss Col", "seriesIds": []string{"ser-dm-1", "ser-dm-2"}}, 200))
	colID := col["id"].(string)
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]bool{"koboSync": true}, 204)

	uploadRes := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(koboFixtureEPUB(t)), "", 201))
	uploadID := uploadRes["id"].(string)

	devAPath, devAID := f.createDevice(owner, map[string]any{"name": "Kobo Device A"})
	devBPath, devBID := f.createDevice(owner, map[string]any{"name": "Kobo Device B"})

	// 1. Verify /v1/initialization always overrides delete_entitlement in both offline compat modes.
	for _, compatOn := range []bool{true, false} {
		f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_offline_compat_enabled": compatOn}, 200)
		initBody := koboTestDecode[map[string]map[string]string](t, f.request("GET", devAPath+"/v1/initialization", "", nil, nil, 200))
		wantDel := "http://kobo.example.test" + devAPath + "/v1/library/{RevisionId}"
		if got := initBody["Resources"]["delete_entitlement"]; got != wantDel {
			t.Fatalf("compat=%v delete_entitlement = %q, want %q", compatOn, got, wantDel)
		}
	}

	type syncEntry struct {
		NewEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
		ChangedEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"ChangedEntitlement"`
		ChangedReadingState *struct {
			ReadingState struct {
				EntitlementID string `json:"EntitlementId"`
			} `json:"ReadingState"`
		} `json:"ChangedReadingState"`
	}
	syncAll := func(path, cursor string) ([]syncEntry, string) {
		t.Helper()
		w := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
		return koboTestDecode[[]syncEntry](t, w), w.Header().Get("x-kobo-synctoken")
	}
	catalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := f.store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}

	alias1A := database.KoboAliasID("comic", "book-dm-1a")
	aliasUpload := database.KoboAliasID("upload", uploadID)

	// 2. Initial sync on both devices delivers 3 comics + 1 upload = 4 items.
	initEntriesA, tokA := syncAll(devAPath, "")
	if len(initEntriesA) != 4 {
		t.Fatalf("devA initial sync = %d items, want 4", len(initEntriesA))
	}
	initEntriesB, tokB := syncAll(devBPath, "")
	if len(initEntriesB) != 4 {
		t.Fatalf("devB initial sync = %d items, want 4", len(initEntriesB))
	}

	// 3. Batch DELETE comic + upload on devA returns 204 and does NOT bump shelf_revision.catalog.
	revBefore := catalogRev()
	f.request("DELETE", devAPath+"/v1/library/"+alias1A+","+aliasUpload, "", nil, nil, 204)
	// Backdate dismissed_at and verify duplicate DELETE keeps original timestamp (DO NOTHING, written == 0).
	f.sql(`UPDATE kobo_device_dismissed_items SET dismissed_at=10000 WHERE device_id=? AND item_type='comic' AND item_id='book-dm-1a'`, devAID)
	// Unknown, duplicate, legacy wire ID, and bad double-escaped segment on DELETE must idempotently return 204 (never 404).
	f.request("DELETE", devAPath+"/v1/library/"+alias1A+",unknown-id,%25ZZ,"+url.PathEscape("comic:book-dm-1a"), "", nil, nil, 204)
	var dupKeptTS int64
	if err := f.store.DB().QueryRowContext(ctx, `SELECT dismissed_at FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id='book-dm-1a'`, devAID).Scan(&dupKeptTS); err != nil || dupKeptTS != 10000 {
		t.Fatalf("duplicate DELETE refreshed dismissed_at = %d (err=%v), want 10000", dupKeptTS, err)
	}
	if catalogRev() != revBefore {
		t.Fatalf("DELETE /v1/library bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}

	// Trailing metadata & state PUT still work for dismissed items.
	f.request("GET", devAPath+"/v1/library/"+alias1A+"/metadata", "", nil, nil, 200)
	f.jsonRequest("PUT", devAPath+"/v1/library/"+alias1A+"/state", "", map[string]any{
		"EntitlementId":   alias1A,
		"LastModified":    time.Now().UTC().Format(time.RFC3339),
		"StatusInfo":      map[string]any{"Status": "Reading"},
		"CurrentBookmark": map[string]any{"ProgressPercent": 50},
	}, 200)

	// 4. Subsequent sync on devA returns 2 ChangedEntitlement(IsRemoved=true); devB is completely unaffected.
	remEntriesA, tokA := syncAll(devAPath, tokA)
	if len(remEntriesA) != 2 {
		t.Fatalf("devA post-DELETE sync = %d items, want 2 removals", len(remEntriesA))
	}
	removedIDs := map[string]bool{}
	for _, e := range remEntriesA {
		if e.ChangedEntitlement == nil || !e.ChangedEntitlement.BookEntitlement.IsRemoved {
			t.Fatalf("expected ChangedEntitlement(IsRemoved=true), got %+v", e)
		}
		removedIDs[e.ChangedEntitlement.BookEntitlement.ID] = true
	}
	if !removedIDs[alias1A] || !removedIDs[aliasUpload] {
		t.Fatalf("unexpected removed IDs: %+v", removedIDs)
	}
	// Device B still keeps all books; it only receives the trailing ChangedReadingState from devA's PUT /state (zero removals!).
	deltaB, tokB := syncAll(devBPath, tokB)
	if len(deltaB) != 1 || deltaB[0].ChangedReadingState == nil || deltaB[0].ChangedReadingState.ReadingState.EntitlementID != alias1A {
		t.Fatalf("devB must not receive removals from devA dismissal (only trailing ChangedReadingState), got %+v", deltaB)
	}
	if deltaB2, _ := syncAll(devBPath, tokB); len(deltaB2) != 0 {
		t.Fatalf("devB second incremental sync must be empty, got %d entries", len(deltaB2))
	}

	// 5. Anti-zombie checks:
	//    (a) Change device conversion profile (ProfileHash change) -> dismissed items must NOT resurrect!
	f.jsonRequest("PATCH", "/admin/api/me/kobo/devices/"+devAID, owner, map[string]any{"gamma": 1.4}, 200)
	profileEntriesA, tokA := syncAll(devAPath, tokA)
	for _, e := range profileEntriesA {
		if e.NewEntitlement != nil && (e.NewEntitlement.BookEntitlement.ID == alias1A || e.NewEntitlement.BookEntitlement.ID == aliasUpload) {
			t.Fatalf("dismissed item resurrected after ProfileHash change: %+v", e.NewEntitlement.BookEntitlement)
		}
	}
	//    (b) Foreign/unknown cursor triggering degrade_full_sync -> dismissed items must NOT resurrect!
	foreignTok := base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"foreign"}}`))
	fullEntriesA, tokA := syncAll(devAPath, foreignTok)
	if len(fullEntriesA) != 2 {
		t.Fatalf("degrade_full_sync returned %d items, want only 2 non-dismissed items", len(fullEntriesA))
	}
	for _, e := range fullEntriesA {
		if e.NewEntitlement != nil && (e.NewEntitlement.BookEntitlement.ID == alias1A || e.NewEntitlement.BookEntitlement.ID == aliasUpload) {
			t.Fatalf("dismissed item resurrected after degrade_full_sync: %+v", e.NewEntitlement.BookEntitlement)
		}
	}

	// 6. Account API: devices list dismissedCount, dismissed list, auth isolation, invalid restore, zero catalog bump.
	revBefore = catalogRev()
	devList := koboTestDecode[map[string]any](t, f.request("GET", "/admin/api/me/kobo/devices", owner, nil, nil, 200))
	devCounts := map[string]int{}
	for _, rawDev := range devList["devices"].([]any) {
		d := rawDev.(map[string]any)
		devCounts[d["id"].(string)] = int(d["dismissedCount"].(float64))
	}
	if devCounts[devAID] != 2 || devCounts[devBID] != 0 {
		t.Fatalf("devices dismissedCount = %+v, want devA=2 devB=0", devCounts)
	}
	dismissedResp := koboTestDecode[map[string][]map[string]any](t, f.request("GET", "/admin/api/me/kobo/devices/"+devAID+"/dismissed", owner, nil, nil, 200))
	if len(dismissedResp["items"]) != 2 {
		t.Fatalf("GET dismissed items = %+v, want 2", dismissedResp["items"])
	}
	// Foreign user cannot list or restore owner's device.
	f.request("GET", "/admin/api/me/kobo/devices/"+devAID+"/dismissed", other.Username, nil, nil, 404)
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", other.Username, map[string]any{"all": true}, 404)
	// Invalid restore body returns 400.
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{}, 400)
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{
		"items": []map[string]string{{"itemType": "invalid", "itemId": "x"}},
	}, 400)
	if catalogRev() != revBefore {
		t.Fatalf("dismissed list/device list bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}

	// Restore both items via all=true so we can test the weak-network boundary cleanly.
	restoreAllRes := koboTestDecode[map[string]int](t, f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{"all": true}, 200))
	if restoreAllRes["restoredCount"] != 2 {
		t.Fatalf("restore all restoredCount = %d, want 2", restoreAllRes["restoredCount"])
	}
	if catalogRev() != revBefore {
		t.Fatalf("restore all bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}
	restoredSyncA, tokA := syncAll(devAPath, tokA)
	if len(restoredSyncA) != 2 {
		t.Fatalf("sync after restore-all = %d items, want 2 NewEntitlements", len(restoredSyncA))
	}

	// 7. Weak-network boundary: DELETE without calling GET /v1/library/sync, then restore via API,
	//    then incremental sync with the original cursor MUST deliver NewEntitlement!
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	restoreOneRes := koboTestDecode[map[string]int](t, f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{
		"items": []map[string]string{{"itemType": "comic", "itemId": "book-dm-1a"}},
	}, 200))
	if restoreOneRes["restoredCount"] != 1 {
		t.Fatalf("weak-network single restoreCount = %d, want 1", restoreOneRes["restoredCount"])
	}
	weakSyncA, tokA := syncAll(devAPath, tokA)
	if len(weakSyncA) != 1 || weakSyncA[0].NewEntitlement == nil || weakSyncA[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("weak-network restore incremental sync = %+v, want 1 NewEntitlement for %s", weakSyncA, alias1A)
	}

	// 8. Re-adding to synced list auto-unblocks ONLY newly added items (removing S2 must NOT unblock S1 vol 1).
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	_, tokA = syncAll(devAPath, tokA) // commit removal of book-dm-1a
	// Remove ser-dm-2 from collection (ser-dm-1 stays in collection).
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{"ser-dm-1"}}, 204)
	afterRemoveS2, tokA := syncAll(devAPath, tokA)
	for _, e := range afterRemoveS2 {
		if e.NewEntitlement != nil && e.NewEntitlement.BookEntitlement.ID == alias1A {
			t.Fatalf("removing ser-dm-2 must not resurrect dismissed book-dm-1a")
		}
	}
	// Remove ser-dm-1 then re-add ser-dm-1 -> auto-unblocks book-dm-1a and emits NewEntitlement!
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{}}, 204)
	_, tokA = syncAll(devAPath, tokA)
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{"ser-dm-1"}}, 204)
	afterReaddS1, tokA := syncAll(devAPath, tokA)
	found1A := false
	for _, e := range afterReaddS1 {
		if e.NewEntitlement != nil && e.NewEntitlement.BookEntitlement.ID == alias1A {
			found1A = true
		}
	}
	if !found1A {
		t.Fatalf("re-adding ser-dm-1 must auto-unblock book-dm-1a and emit NewEntitlement, got %+v", afterReaddS1)
	}

	// 9. Batch-appending into a koboSync=true readlist auto-unblocks book-dm-1a even under weak-network (no intermediate sync).
	rl := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/readlists", owner,
		map[string]any{"name": "Dismiss Sync RL", "bookIds": []string{}}, 200))
	rlID := rl["id"].(string)
	f.jsonRequest("PATCH", "/api/v1/readlists/"+rlID, owner, map[string]bool{"koboSync": true}, 204)
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	f.jsonRequest("POST", "/api/v1/readlists/batch-append", owner, map[string]any{
		"readlistIds": []string{rlID},
		"bookIds":     []string{"book-dm-1a"},
	}, 200)
	afterRLAppend, tokA := syncAll(devAPath, tokA)
	if len(afterRLAppend) != 1 || afterRLAppend[0].NewEntitlement == nil || afterRLAppend[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("batch-append to koboSync readlist must auto-unblock book-dm-1a, got %+v", afterRLAppend)
	}

	// 10. Toggling another collection koboSync 0 -> 1 auto-unblocks book-dm-1a.
	col2 := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Secondary Off Col", "seriesIds": []string{"ser-dm-1"}}, 200))
	col2ID := col2["id"].(string)
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	_, tokA = syncAll(devAPath, tokA)
	f.jsonRequest("PATCH", "/api/v1/collections/"+col2ID, owner, map[string]bool{"koboSync": true}, 204)
	afterToggle, _ := syncAll(devAPath, tokA)
	if len(afterToggle) != 1 || afterToggle[0].NewEntitlement == nil || afterToggle[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("toggling col2 koboSync 0->1 must auto-unblock book-dm-1a, got %+v", afterToggle)
	}
}

func TestKoboDeleteEntitlementAntiZombieAndBatchLimit500(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: false,
	}, http.StatusOK)

	root := t.TempDir()
	cbzRaw := koboFixtureZip(t, map[string][]byte{"001.png": koboFixturePNG(t)})
	for _, lib := range []database.Library{
		{ID: "lib-kz-dis", Name: "DisabledLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-dis", RootPath: filepath.Join(root, "dis"), Enabled: true},
		{ID: "lib-kz-hid", Name: "HiddenLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-hid", RootPath: filepath.Join(root, "hid"), Enabled: true},
		{ID: "lib-kz-nsfw", Name: "NSFWLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-nsfw", RootPath: filepath.Join(root, "nsfw"), Enabled: true},
		{ID: "lib-kz-unauth", Name: "UnauthLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-unauth", RootPath: filepath.Join(root, "unauth"), Enabled: true},
	} {
		if err := os.MkdirAll(lib.RootPath, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seed := []struct{ lib, dir, ser, book, file string }{
		{"lib-kz-dis", "dis", "ser-kz-dis", "book-kz-dis", "dis.cbz"},
		{"lib-kz-hid", "hid", "ser-kz-hid", "book-kz-hid", "hid.cbz"},
		{"lib-kz-nsfw", "nsfw", "ser-kz-nsfw", "book-kz-nsfw", "nsfw.cbz"},
		{"lib-kz-unauth", "unauth", "ser-kz-unauth", "book-kz-unauth", "unauth.cbz"},
	}
	for _, s := range seed {
		if err := os.WriteFile(filepath.Join(root, s.dir, s.file), cbzRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,1,?,?,'scan')`,
			s.ser, s.lib, s.ser, s.ser, s.ser, now, now)
		f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,?,?,'',1,?,?,'scan')`,
			s.book, s.ser, s.lib, s.file, "", s.file, len(cbzRaw), now, now)
	}
	f.sql(`INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('ser-kz-nsfw',1,?)`, now)

	// Create restricted user allowed lib-kz-dis, lib-kz-hid, lib-kz-nsfw (with allow_nsfw=true, show_nsfw=true), NOT lib-kz-unauth.
	reader, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username:          "kz-reader",
		Password:          koboFixturePassword,
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-kz-dis", "lib-kz-hid", "lib-kz-nsfw"},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=1 WHERE id=?`, reader.ID)

	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", "kz-reader", map[string]any{
		"name":      "KZ Sync",
		"seriesIds": []string{"ser-kz-dis", "ser-kz-hid", "ser-kz-nsfw"},
	}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), "kz-reader", map[string]any{"koboSync": true}, http.StatusNoContent)

	devPath, devID := f.createDevice("kz-reader", map[string]any{"name": "KZ Kobo"})
	type syncEntry struct {
		NewEntitlement *struct {
			BookEntitlement struct {
				ID string `json:"Id"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
	}
	syncItems := func(tok string) ([]syncEntry, string) {
		t.Helper()
		hdrs := map[string]string{}
		if tok != "" {
			hdrs["x-kobo-synctoken"] = tok
		}
		res := f.request(http.MethodGet, devPath+"/v1/library/sync", "", nil, hdrs, http.StatusOK)
		return koboTestDecode[[]syncEntry](t, res), res.Header().Get("x-kobo-synctoken")
	}

	initial, tok := syncItems("")
	if len(initial) != 3 {
		t.Fatalf("expected 3 synced items initially, got %d", len(initial))
	}
	aliasDis := database.KoboAliasID("comic", "book-kz-dis")
	aliasHid := database.KoboAliasID("comic", "book-kz-hid")
	aliasNSFW := database.KoboAliasID("comic", "book-kz-nsfw")
	aliasUnauth := database.KoboAliasID("comic", "book-kz-unauth")

	// Soft-hide all three: disable lib-kz-dis, hide lib-kz-hid in user HiddenLibraries, toggle show_nsfw=0.
	f.sql(`UPDATE libraries SET enabled=0 WHERE id='lib-kz-dis'`)
	if _, err := f.store.SetUserHiddenLibraries(ctx, reader.ID, []string{"lib-kz-hid"}); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=0 WHERE id=?`, reader.ID)

	// Deleting on Kobo while soft-hidden MUST record dismissals (204) AND unauthorized book must be silently ignored (204, zero write).
	f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join([]string{aliasDis, aliasHid, aliasNSFW, aliasUnauth}, ","), "", nil, nil, http.StatusNoContent)

	var dismissedCount int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 3 {
		t.Fatalf("dismissed count = %d, want 3 (dis/hid/nsfw dismissed, unauth ignored)", dismissedCount)
	}
	var unauthRows int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=? AND item_id='book-kz-unauth'`, devID).Scan(&unauthRows); err != nil {
		t.Fatal(err)
	}
	if unauthRows != 0 {
		t.Fatalf("unauthorized comic unexpectedly dismissed: rows=%d", unauthRows)
	}

	// Re-enable library, unhide personal library, and re-enable show_nsfw=1 -> NONE of the 3 may resurrect as zombies!
	f.sql(`UPDATE libraries SET enabled=1 WHERE id='lib-kz-dis'`)
	if _, err := f.store.SetUserHiddenLibraries(ctx, reader.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=1 WHERE id=?`, reader.ID)
	afterRestoreVisibility, _ := syncItems(tok)
	for _, ent := range afterRestoreVisibility {
		if ent.NewEntitlement != nil {
			t.Fatalf("zombie resurrection detected after restoring visibility: %+v", ent.NewEntitlement)
		}
	}

	// Batch limit cap: 501 items -> 400 Bad Request (TOO_MANY_ITEMS) with ZERO DB writes!
	f.sql(`DELETE FROM kobo_device_dismissed_items WHERE device_id=?`, devID)
	ids501 := make([]string, 501)
	for i := range ids501 {
		ids501[i] = aliasDis
	}
	w501 := f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501, ","), "", nil, nil, http.StatusBadRequest)
	var errResp map[string]string
	if err := json.Unmarshal(w501.Body.Bytes(), &errResp); err != nil || errResp["error"] != "TOO_MANY_ITEMS" {
		t.Fatalf("501-item DELETE body = %s, want error=TOO_MANY_ITEMS", w501.Body.String())
	}
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 0 {
		t.Fatalf("501-item DELETE must perform zero DB writes, got %d rows", dismissedCount)
	}

	// Escaped %2C comma batch with 501 items also rejected early with 400 TOO_MANY_ITEMS.
	wEsc := f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501, "%2C"), "", nil, nil, http.StatusBadRequest)
	if !strings.Contains(wEsc.Body.String(), "TOO_MANY_ITEMS") {
		t.Fatalf("escaped 501-item DELETE body = %s, want TOO_MANY_ITEMS", wEsc.Body.String())
	}

	// Exact cap 500 items is accepted (204 No Content).
	f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501[:500], ","), "", nil, nil, http.StatusNoContent)
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 1 {
		t.Fatalf("500-item DELETE should succeed and record deduplicated item, got %d rows", dismissedCount)
	}
}

func TestKoboHTTPDeviceDescreenAndDitherMode(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	owner := "fixture-owner"

	// 1. Defaults when omitted: descreen=0, ditherMode="none".
	defResp := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/admin/api/me/kobo/devices", owner, map[string]any{
		"name": "Default Kobo",
	}, http.StatusCreated))
	if defResp["descreen"] != float64(0) || defResp["ditherMode"] != "none" {
		t.Fatalf("default create DTO = (descreen=%v, ditherMode=%v), want (0, \"none\")", defResp["descreen"], defResp["ditherMode"])
	}

	// 2. Create with explicit descreen + ditherMode persists into DB and DTO.
	created := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/admin/api/me/kobo/devices", owner, map[string]any{
		"name":       "Libra Crisp",
		"modelId":    "kobo_libra_2",
		"descreen":   40,
		"ditherMode": "floyd16",
	}, http.StatusCreated))
	devID := created["id"].(string)
	if created["descreen"] != float64(40) || created["ditherMode"] != "floyd16" {
		t.Fatalf("explicit create DTO = (descreen=%v, ditherMode=%v), want (40, \"floyd16\")", created["descreen"], created["ditherMode"])
	}

	// Verify GET /admin/api/me/kobo/devices returns persisted descreen & ditherMode.
	listResp := koboTestDecode[struct {
		Devices []map[string]any `json:"devices"`
	}](t, f.jsonRequest(http.MethodGet, "/admin/api/me/kobo/devices", owner, nil, http.StatusOK))
	found := false
	for _, d := range listResp.Devices {
		if d["id"] == devID {
			found = true
			if d["descreen"] != float64(40) || d["ditherMode"] != "floyd16" {
				t.Fatalf("list DTO = (descreen=%v, ditherMode=%v), want (40, \"floyd16\")", d["descreen"], d["ditherMode"])
			}
		}
	}
	if !found {
		t.Fatalf("created device %q missing from list", devID)
	}

	// 3. PATCH updates descreen & ditherMode (including bayer16 and "" -> "none" normalization).
	patched := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPatch, "/admin/api/me/kobo/devices/"+devID, owner, map[string]any{
		"descreen":   100,
		"ditherMode": "bayer16",
	}, http.StatusOK))
	if patched["descreen"] != float64(100) || patched["ditherMode"] != "bayer16" {
		t.Fatalf("patch bayer16 DTO = (descreen=%v, ditherMode=%v), want (100, \"bayer16\")", patched["descreen"], patched["ditherMode"])
	}

	patchedEmpty := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPatch, "/admin/api/me/kobo/devices/"+devID, owner, map[string]any{
		"descreen":   0,
		"ditherMode": "",
	}, http.StatusOK))
	if patchedEmpty["descreen"] != float64(0) || patchedEmpty["ditherMode"] != "none" {
		t.Fatalf("patch empty ditherMode DTO = (descreen=%v, ditherMode=%v), want (0, \"none\")", patchedEmpty["descreen"], patchedEmpty["ditherMode"])
	}

	// 4. Invalid descreen (<0 or >100) and unsupported ditherMode return 400 INVALID_KOBO_DEVICE on POST and PATCH.
	for _, bad := range []map[string]any{
		{"name": "Bad Low", "descreen": -1},
		{"name": "Bad High", "descreen": 101},
		{"name": "Bad Dither", "ditherMode": "atkinson"},
	} {
		wPost := f.jsonRequest(http.MethodPost, "/admin/api/me/kobo/devices", owner, bad, http.StatusBadRequest)
		if !strings.Contains(wPost.Body.String(), "INVALID_KOBO_DEVICE") {
			t.Fatalf("POST invalid %v body=%s, want INVALID_KOBO_DEVICE", bad, wPost.Body.String())
		}
		wPatch := f.jsonRequest(http.MethodPatch, "/admin/api/me/kobo/devices/"+devID, owner, bad, http.StatusBadRequest)
		if !strings.Contains(wPatch.Body.String(), "INVALID_KOBO_DEVICE") {
			t.Fatalf("PATCH invalid %v body=%s, want INVALID_KOBO_DEVICE", bad, wPatch.Body.String())
		}
	}
}
