package httpserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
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

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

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
