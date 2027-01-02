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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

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
