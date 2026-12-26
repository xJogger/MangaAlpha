package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func doMountAPIReq(srv *Server, method, target, apiKey string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestMountExportLibrariesSnapshotPermissionsAndPagination(t *testing.T) {
	srv, store, _ := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	// Create API keys for admin and normal users.
	adminKey, _, err := store.CreateAPIKey(ctx, "admin-mount")
	if err != nil {
		t.Fatalf("CreateAPIKey(admin): %v", err)
	}

	// Default allow_downstream_mount=false must fail closed with 403 REMOTE_MOUNT_DISABLED on all /api/v1/mount/* routes.
	for _, ep := range []string{"/api/v1/mount/libraries", "/api/v1/mount/libraries/any/snapshot", "/api/v1/mount/libraries/any/events"} {
		disabledRec := doMountAPIReq(srv, http.MethodGet, ep, adminKey, nil)
		if disabledRec.Code != http.StatusForbidden || errorCode(t, disabledRec) != "REMOTE_MOUNT_DISABLED" {
			t.Fatalf("default-off %s = %d %s, want 403 REMOTE_MOUNT_DISABLED", ep, disabledRec.Code, disabledRec.Body.String())
		}
	}
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	// Normal user with AllLibraries=true, AllowNSFW=false, can_mount initially false on all libraries.
	readerUser, _, err := store.UserByUsername(ctx, "reader")
	if err != nil {
		t.Fatalf("UserByUsername(reader): %v", err)
	}
	readerCtx := database.WithUserScope(ctx, readerUser.Scope())
	readerKey, _, err := store.CreateAPIKey(readerCtx, "reader-mount")
	if err != nil {
		t.Fatalf("CreateAPIKey(reader): %v", err)
	}

	// Restricted user: allowed only libA (and later granted can_mount on libA), AllowNSFW=false.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var archiveTrapHits atomic.Int32
	trapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		archiveTrapHits.Add(1)
		http.Error(w, "archive must never be opened during mount export", http.StatusInternalServerError)
	}))
	t.Cleanup(trapSrv.Close)

	wdAcct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name:          "TrapWD",
			BaseURL:       trapSrv.URL,
			RatePerSecond: 100,
		},
	}, false)
	if err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	rmAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:    "UpstreamMA",
		Kind:    database.RemoteAccountKindMangaAlpha,
		BaseURL: "http://198.51.100.10:8080",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:    "UpstreamSuw",
		Kind:    database.RemoteAccountKindSuwayomi,
		BaseURL: "http://198.51.100.11:4567",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(suwayomi): %v", err)
	}

	// Seed libraries:
	// - lib-a: enabled WebDAV library (backed by trapSrv to prove zero archive opens!)
	// - lib-b: enabled local library
	// - lib-hidden: disabled library (must be hidden / 404)
	// - lib-remote: remote_ma library (must be excluded from /libraries & 403 on snapshot)
	// - lib-suw: suwayomi library (must be excluded from /libraries & 403 on snapshot)
	// - lib-member + lib-union: union library wrapping lib-member (lib-member hidden / 404, lib-union excluded & 403 on snapshot)
	for _, lib := range []database.Library{
		{ID: "lib-a", Name: "Alpha WebDAV", ProviderType: database.ProviderWebDAV, WebDAVAccountID: wdAcct.ID, RootCID: "webdav:lib-a", RootPath: "/alpha", Enabled: true},
		{ID: "lib-b", Name: "Beta Local", ProviderType: database.ProviderLocal, RootCID: "local:lib-b", RootPath: "/beta", Enabled: true},
		{ID: "lib-hidden", Name: "Hidden Lib", ProviderType: database.ProviderLocal, RootCID: "local:lib-hidden", RootPath: "/hidden", Enabled: false},
		{ID: "lib-remote", Name: "Nested Remote", ProviderType: database.ProviderRemoteMA, RemoteAccountID: rmAcct.ID, RemoteTargetID: "up-1", RootCID: "remotema:" + rmAcct.ID + ":up-1", Enabled: true},
		{ID: "lib-suw", Name: "Nested Suwayomi", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib-member", Name: "Union Member", ProviderType: database.ProviderLocal, RootCID: "local:lib-member", RootPath: "/member", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Export", true, []string{"lib-member"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	libA, err := store.LibraryBasic(ctx, "lib-a")
	if err != nil {
		t.Fatalf("LibraryBasic(lib-a): %v", err)
	}
	libB, err := store.LibraryBasic(ctx, "lib-b")
	if err != nil {
		t.Fatalf("LibraryBasic(lib-b): %v", err)
	}

	restrictedUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:            "mount-restricted",
		Password:            "RestrictedPass123!",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{libA.ID},
		MountableLibraryIDs: []string{libA.ID},
		AllowNSFW:           false,
	})
	if err != nil {
		t.Fatalf("CreateUser(restricted): %v", err)
	}
	restrictedKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, restrictedUser.Scope()), "restricted-mount")
	if err != nil {
		t.Fatalf("CreateAPIKey(restricted): %v", err)
	}

	// Seed 5 series in lib-a: s1, s2, s3 (has 1 safe + 1 NSFW book), s4 (NSFW series), s5.
	seriesSeed := []struct {
		id, shortID, name, relPath string
		oneShot                    int
		isNSFW                     int
		title, summary, pub, lang  string
		ageRating                  int
		bgmID                      int64
		genres, tags               []string
		authors                    []database.Author
	}{
		{"s1", "0SR0000000001", "Series One", "Alpha WebDAV/Series One", 0, 0, "系列一", "简介一", "集英社", "zh", 12, 10001, []string{"Action"}, []string{"Shonen"}, []database.Author{{Name: "作者A", Role: "writer"}}},
		{"s2", "0SR0000000002", "Series Two", "Alpha WebDAV/Series Two", 1, 0, "", "简介二", "讲谈社", "ja", 0, 0, []string{"Comedy"}, []string{"SliceOfLife"}, []database.Author{{Name: "作者B", Role: "penciller"}}},
		{"s3", "0SR0000000003", "Series Three", "Alpha WebDAV/Series Three", 0, 0, "系列三", "", "", "", 0, 0, nil, nil, nil},
		{"s4", "0SR0000000004", "NSFW Series", "Alpha WebDAV/NSFW Series", 0, 1, "成人系列", "NSFW简介", "R18社", "ja", 18, 10004, []string{"Adult"}, []string{"NSFW"}, []database.Author{{Name: "作者N", Role: "writer"}}},
		{"s5", "0SR0000000005", "Series Five", "Alpha WebDAV/Series Five", 0, 0, "系列五", "简介五", "小学馆", "zh", 15, 10005, []string{"SciFi"}, []string{"Mecha"}, []database.Author{{Name: "作者E", Role: "writer"}}},
	}
	for _, s := range seriesSeed {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,1,?,?,'scan1')`,
			s.id, s.shortID, libA.ID, "cid-"+s.id, s.name, s.relPath, s.oneShot, now, now); err != nil {
			t.Fatalf("insert series %s: %v", s.id, err)
		}
		var bgmVal any
		if s.bgmID > 0 {
			bgmVal = s.bgmID
		}
		var ageVal any
		if s.ageRating > 0 {
			ageVal = s.ageRating
		}
		genresJSON, _ := json.Marshal(s.genres)
		tagsJSON, _ := json.Marshal(s.tags)
		authorsJSON, _ := json.Marshal(s.authors)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(
  series_id,bgm_subject_id,status,title,summary,publisher,language,age_rating,is_nsfw,
  genres_json,tags_json,authors_json,updated_at
) VALUES(?,?,'ENDED',?,?,?,?,?,?,?,?,?,?)`,
			s.id, bgmVal, s.title, s.summary, s.pub, s.lang, ageVal, s.isNSFW,
			string(genresJSON), string(tagsJSON), string(authorsJSON), now); err != nil {
			t.Fatalf("insert series_metadata %s: %v", s.id, err)
		}
		for _, g := range s.genres {
			_, _ = store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_genres(series_id,genre) VALUES(?,?)`, s.id, g)
		}
		for _, tg := range s.tags {
			_, _ = store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES(?,?)`, s.id, tg)
		}
		for _, a := range s.authors {
			_, _ = store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_authors(series_id,name,role) VALUES(?,?,?)`, s.id, a.Name, a.Role)
		}
	}
	// Also test normalized table-only tag (not in tags_json) on s5 to ensure normalized table merge works.
	if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES('s5','NormalizedOnlyTag')`); err != nil {
		t.Fatalf("insert series_tags extra: %v", err)
	}

	// Seed books across series, including zip_indexes summary (page_count=180) and book_metadata.
	fCreated := "2026-01-02T03:04:05Z"
	fMod := "2026-01-03T04:05:06.123456789Z"
	booksSeed := []struct {
		id, shortID, sid, name string
		size                   int64
		sha1                   string
		numSort                float64
		pageCount              int
		metaTitle              string
		bookNSFW               int
		readDir                string
	}{
		{"b1", "0BK0000000001", "s1", "Vol 01.cbz", 12345, "abc123", 1.0, 180, "自定义卷一", 0, "RIGHT_TO_LEFT"},
		{"b2", "0BK0000000002", "s1", "Vol 02.cbz", 23456, "def456", 2.0, 0, "", 0, ""},
		{"b3", "0BK0000000003", "s2", "OneShot.cbz", 5000, "", 1.0, 44, "", 0, ""},
		{"b4", "0BK0000000004", "s3", "Safe 01.cbz", 6000, "", 1.0, 20, "", 0, ""},
		{"b5", "0BK0000000005", "s3", "Adult 02.cbz", 7000, "", 2.0, 25, "单册R18", 1, ""},
		{"b6", "0BK0000000006", "s4", "NSFW Vol 01.cbz", 8000, "", 1.0, 30, "", 0, ""},
		{"b7", "0BK0000000007", "s5", "Vol 01.cbz", 9000, "", 1.0, 12, "", 0, ""},
	}
	for _, b := range booksSeed {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(
  id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
  file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id,reading_dir_hint
) VALUES(?,?,?,?,?,?,?,?,'',?,?,?,?,?,?, 'scan1', ?)`,
			b.id, b.shortID, b.sid, libA.ID, "/alpha/"+b.sid+"/"+b.name, "cid-"+b.sid, b.name, b.size, b.sha1,
			fCreated, fMod, b.numSort, now, now, b.readDir); err != nil {
			t.Fatalf("insert book %s: %v", b.id, err)
		}
		if b.pageCount > 0 {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?,'v1',?,'[{"name":"should-not-be-read"}]',?,?)`,
				b.id, b.pageCount, now, now); err != nil {
				t.Fatalf("insert zip_indexes %s: %v", b.id, err)
			}
		}
		if b.metaTitle != "" || b.bookNSFW != 0 {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,bgm_is_nsfw,updated_at)
VALUES(?,?,?,?)`, b.id, b.metaTitle, b.bookNSFW, now); err != nil {
				t.Fatalf("insert book_metadata %s: %v", b.id, err)
			}
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('s1','b1','v1','thumb_s1.jpg','image/jpeg',300,420,1024,?,?)`, now, now); err != nil {
		t.Fatalf("insert series_thumbnails: %v", err)
	}

	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}
	revBefore, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision(before): %v", err)
	}

	// 1. Unauthenticated request fails with 401.
	unauthRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries", "", nil)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mount/libraries status=%d, want 401", unauthRec.Code)
	}

	// 2. Admin /mount/libraries returns strictly physical libraries (lib-a, lib-b);
	//    excludes hidden, union member, union, suwayomi, and remote_ma.
	adminLibsRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries", adminKey, nil)
	if adminLibsRec.Code != http.StatusOK {
		t.Fatalf("admin /mount/libraries status=%d body=%s", adminLibsRec.Code, adminLibsRec.Body.String())
	}
	if gotHdr := adminLibsRec.Header().Get(HeaderMAInstanceID); gotHdr != localID {
		t.Fatalf("X-MA-Instance-ID = %q, want %q", gotHdr, localID)
	}
	if gotCatHdr := adminLibsRec.Header().Get("X-FK115-Catalog-Revision"); gotCatHdr != strconv.FormatInt(revBefore, 10) {
		t.Fatalf("X-FK115-Catalog-Revision = %q, want %d", gotCatHdr, revBefore)
	}
	var adminLibsResp mountLibrariesResponse
	if err := json.Unmarshal(adminLibsRec.Body.Bytes(), &adminLibsResp); err != nil {
		t.Fatalf("decode admin libraries: %v", err)
	}
	if adminLibsResp.InstanceID != localID {
		t.Fatalf("instanceId = %q, want %q", adminLibsResp.InstanceID, localID)
	}
	gotLibIDs := make(map[string]mountLibraryDTO, len(adminLibsResp.Libraries))
	for _, item := range adminLibsResp.Libraries {
		gotLibIDs[item.ID] = item
	}
	if len(gotLibIDs) != 2 {
		t.Fatalf("admin mountable libraries count = %d (%+v), want 2 (lib-a, lib-b only)", len(gotLibIDs), adminLibsResp.Libraries)
	}
	libADTO, ok := gotLibIDs[libA.PublicID()]
	if !ok || libADTO.Name != "Alpha WebDAV" || libADTO.ProviderType != database.ProviderWebDAV || libADTO.SeriesCount != 5 || libADTO.BookCount != 7 || libADTO.CatalogRevision != revBefore {
		t.Fatalf("unexpected lib-a DTO: %+v (want series=5 books=7 rev=%d)", libADTO, revBefore)
	}
	if _, ok := gotLibIDs[libB.PublicID()]; !ok {
		t.Fatalf("expected lib-b %q in admin mount libraries", libB.PublicID())
	}
	if _, ok := gotLibIDs[unionLib.PublicID()]; ok {
		t.Fatalf("union lib %q must be excluded from /mount/libraries", unionLib.PublicID())
	}

	// 3. Normal user with can_mount=0 gets empty libraries list and 403 MOUNT_FORBIDDEN on snapshot.
	readerLibsRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries", readerKey, nil)
	if readerLibsRec.Code != http.StatusOK {
		t.Fatalf("reader /mount/libraries status=%d body=%s", readerLibsRec.Code, readerLibsRec.Body.String())
	}
	var readerLibsResp mountLibrariesResponse
	if err := json.Unmarshal(readerLibsRec.Body.Bytes(), &readerLibsResp); err != nil {
		t.Fatalf("decode reader libraries: %v", err)
	}
	if len(readerLibsResp.Libraries) != 0 {
		t.Fatalf("reader without can_mount got %d libraries, want 0", len(readerLibsResp.Libraries))
	}
	readerSnapRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot", readerKey, nil)
	if readerSnapRec.Code != http.StatusForbidden || errorCode(t, readerSnapRec) != "MOUNT_FORBIDDEN" {
		t.Fatalf("reader snapshot without can_mount = %d/%s, want 403/MOUNT_FORBIDDEN", readerSnapRec.Code, errorCode(t, readerSnapRec))
	}
	if readerSnapRec.Header().Get(HeaderMAInstanceID) != localID {
		t.Fatalf("403 snapshot missing X-MA-Instance-ID")
	}

	// 4. Restricted user with can_mount=1 on libA ONLY:
	//    - sees only libA in /libraries
	//    - gets 404 on libB (no AllowsLibrary), hidden lib, union member
	//    - gets 403 on remote_ma lib (as admin too)
	//    - snapshot filters out NSFW series s4 AND NSFW book b5 inside s3!
	restLibsRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries", restrictedKey, nil)
	var restLibsResp mountLibrariesResponse
	if err := json.Unmarshal(restLibsRec.Body.Bytes(), &restLibsResp); err != nil {
		t.Fatalf("decode restricted libraries: %v", err)
	}
	if len(restLibsResp.Libraries) != 1 || restLibsResp.Libraries[0].ID != libA.PublicID() {
		t.Fatalf("restricted libraries = %+v, want only %s", restLibsResp.Libraries, libA.PublicID())
	}

	for _, tc := range []struct {
		name     string
		target   string
		key      string
		wantCode int
		wantErr  string
	}{
		{"unauthorized libB", libB.PublicID(), restrictedKey, http.StatusNotFound, "NOT_FOUND"},
		{"hidden library", "lib-hidden", adminKey, http.StatusNotFound, "NOT_FOUND"},
		{"union member library", "lib-member", adminKey, http.StatusNotFound, "NOT_FOUND"},
		{"remote_ma export forbidden", "lib-remote", adminKey, http.StatusForbidden, "MOUNT_FORBIDDEN"},
		{"suwayomi export forbidden", "lib-suw", adminKey, http.StatusForbidden, "MOUNT_FORBIDDEN"},
		{"union export forbidden", unionLib.PublicID(), adminKey, http.StatusForbidden, "MOUNT_FORBIDDEN"},
	} {
		rec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+tc.target+"/snapshot", tc.key, nil)
		if rec.Code != tc.wantCode || errorCode(t, rec) != tc.wantErr {
			t.Fatalf("%s: got %d/%s, want %d/%s (body=%s)", tc.name, rec.Code, errorCode(t, rec), tc.wantCode, tc.wantErr, rec.Body.String())
		}
	}

	// Restricted non-NSFW snapshot (using shortID) must exclude s4 and b5.
	restSnapRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot", restrictedKey, nil)
	if restSnapRec.Code != http.StatusOK {
		t.Fatalf("restricted snapshot status=%d body=%s", restSnapRec.Code, restSnapRec.Body.String())
	}
	var restSnap mountSnapshotResponse
	if err := json.Unmarshal(restSnapRec.Body.Bytes(), &restSnap); err != nil {
		t.Fatalf("decode restricted snapshot: %v", err)
	}
	if len(restSnap.Series) != 4 {
		t.Fatalf("non-NSFW snapshot series count = %d, want 4 (s4 must be excluded)", len(restSnap.Series))
	}
	for _, ser := range restSnap.Series {
		if ser.ID == "0SR0000000004" || ser.Metadata.IsNSFW {
			t.Fatalf("NSFW series leaked to non-AllowNSFW user: %+v", ser)
		}
		if ser.ID == "0SR0000000003" {
			if len(ser.Books) != 1 || ser.Books[0].ID != "0BK0000000004" {
				t.Fatalf("NSFW book leaked in s3 for non-AllowNSFW user: %+v", ser.Books)
			}
		}
	}

	// 5. Admin paginated snapshot (limit=2) returns all 5 series deterministically (including NSFW s4 and b5)
	//    even though admin has default show_nsfw=0 (AllowNSFW=true).
	var collected []mountSnapshotSeries
	cursor := ""
	pages := 0
	var finalCursor string
	for {
		pages++
		target := "/api/v1/mount/libraries/" + libA.ID + "/snapshot?limit=2"
		if cursor != "" {
			target += "&cursor=" + cursor
		}
		rec := doMountAPIReq(srv, http.MethodGet, target, adminKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d status=%d body=%s", pages, rec.Code, rec.Body.String())
		}
		var pageResp mountSnapshotResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &pageResp); err != nil {
			t.Fatalf("decode page %d: %v", pages, err)
		}
		if !pageResp.FullSnapshot || pageResp.Unchanged || pageResp.InstanceID != localID || pageResp.LibraryID != libA.PublicID() {
			t.Fatalf("unexpected page %d header fields: %+v", pages, pageResp)
		}
		collected = append(collected, pageResp.Series...)
		if !pageResp.HasMore {
			if pageResp.NextCursor != "" {
				t.Fatalf("final page should omit nextCursor, got %q", pageResp.NextCursor)
			}
			finalCursor = pageResp.Cursor
			break
		}
		if !strings.HasPrefix(pageResp.NextCursor, "cid:") {
			t.Fatalf("page %d invalid nextCursor=%q", pages, pageResp.NextCursor)
		}
		cursor = pageResp.NextCursor
		if pages > 5 {
			t.Fatal("pagination loop exceeded expected page count")
		}
	}
	if pages != 3 || len(collected) != 5 {
		t.Fatalf("paginated admin snapshot got %d pages / %d series, want 3 / 5", pages, len(collected))
	}
	if finalCursor != fmt.Sprintf("rev:%d", revBefore) {
		t.Fatalf("finalCursor = %q, want rev:%d", finalCursor, revBefore)
	}

	// Verify frozen wire fields on s1, s2, s3, s4, s5.
	s1 := collected[0]
	if s1.ID != "0SR0000000001" || s1.Name != "Series One" || s1.RelativePath != "Alpha WebDAV/Series One" ||
		s1.OneShot || s1.CoverRevision == "" || s1.Metadata.Title != "系列一" ||
		s1.Metadata.Summary != "简介一" || s1.Metadata.Status != "ENDED" ||
		s1.Metadata.Publisher != "集英社" || s1.Metadata.Language != "zh" ||
		s1.Metadata.AgeRating != 12 || s1.Metadata.IsNSFW || s1.Metadata.BgmSubjectID != 10001 ||
		len(s1.Metadata.Genres) != 1 || s1.Metadata.Genres[0] != "Action" ||
		len(s1.Metadata.Tags) != 1 || s1.Metadata.Tags[0] != "Shonen" ||
		len(s1.Metadata.Authors) != 1 || s1.Metadata.Authors[0].Name != "作者A" || s1.Metadata.Authors[0].Role != "writer" {
		t.Fatalf("unexpected s1 payload: %+v", s1)
	}
	if len(s1.Books) != 2 ||
		s1.Books[0].ID != "0BK0000000001" || s1.Books[0].Name != "Vol 01.cbz" || s1.Books[0].Title != "自定义卷一" ||
		s1.Books[0].Size != 12345 || s1.Books[0].SHA1 != "abc123" || s1.Books[0].NumberSort != 1.0 ||
		s1.Books[0].PageCount != 180 || s1.Books[0].FileCreatedAt != fCreated || s1.Books[0].FileModifiedAt != fMod ||
		s1.Books[0].ReadingDirHint != "RIGHT_TO_LEFT" ||
		s1.Books[1].ID != "0BK0000000002" || s1.Books[1].Title != "Vol 02" || s1.Books[1].PageCount != 0 {
		t.Fatalf("unexpected s1 books: %+v", s1.Books)
	}
	if !collected[1].OneShot || collected[1].Metadata.Title != "Series Two" {
		t.Fatalf("unexpected s2 fallback title/oneShot: %+v", collected[1])
	}
	if len(collected[2].Books) != 2 {
		t.Fatalf("admin should see both safe and NSFW book in s3, got %+v", collected[2].Books)
	}
	if !collected[3].Metadata.IsNSFW || collected[3].Metadata.AgeRating != 18 {
		t.Fatalf("admin should see s4 NSFW metadata, got %+v", collected[3])
	}
	foundNormTag := false
	for _, tg := range collected[4].Metadata.Tags {
		if tg == "NormalizedOnlyTag" {
			foundNormTag = true
		}
	}
	if !foundNormTag {
		t.Fatalf("expected s5 tags to include NormalizedOnlyTag from series_tags, got %+v", collected[4].Metadata.Tags)
	}

	// 6. O(1) unchanged short-circuit when cursor == rev:<current>.
	unchRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot?cursor="+finalCursor, adminKey, nil)
	if unchRec.Code != http.StatusOK {
		t.Fatalf("unchanged snapshot status=%d body=%s", unchRec.Code, unchRec.Body.String())
	}
	var unchResp mountSnapshotResponse
	if err := json.Unmarshal(unchRec.Body.Bytes(), &unchResp); err != nil {
		t.Fatalf("decode unchanged snapshot: %v", err)
	}
	if !unchResp.Unchanged || unchResp.FullSnapshot || unchResp.HasMore || len(unchResp.Series) != 0 ||
		unchResp.Cursor != finalCursor || unchResp.CatalogRevision != revBefore || unchResp.DeletedSeriesIDs == nil {
		t.Fatalf("unexpected unchanged response: %+v", unchResp)
	}

	// 7. Invalid cursors & invalid limit fail cleanly.
	for _, badCursor := range []string{"invalid", "rev:", "rev:-1", "rev:abc", "page:0", "page:0:rev:1", "cid:", "cid:!!!:rev:1", "cid:YQ:rev:-1", "cid:YQ:rev:bad", "rev:+1"} {
		rec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot?cursor="+badCursor, adminKey, nil)
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "MOUNT_INVALID_CURSOR" {
			t.Fatalf("bad cursor %q: got %d/%s, want 400/MOUNT_INVALID_CURSOR", badCursor, rec.Code, errorCode(t, rec))
		}
	}
	badLimitRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot?limit=notanint", adminKey, nil)
	if badLimitRec.Code != http.StatusBadRequest || errorCode(t, badLimitRec) != "INVALID_LIMIT" {
		t.Fatalf("bad limit: got %d/%s, want 400/INVALID_LIMIT", badLimitRec.Code, errorCode(t, badLimitRec))
	}

	// 8. X-MA-Mount-Chain cycle & >3-hop rejection across /libraries and /snapshot.
	for _, path := range []string{
		"/api/v1/mount/libraries",
		"/api/v1/mount/libraries/" + libA.PublicID() + "/snapshot",
	} {
		selfLoop := doMountAPIReq(srv, http.MethodGet, path, adminKey, map[string]string{
			HeaderMAMountChain: "upstream-a," + localID,
		})
		if selfLoop.Code != http.StatusBadRequest || errorCode(t, selfLoop) != "REMOTE_MOUNT_CYCLE_DETECTED" {
			t.Fatalf("%s self-loop: got %d/%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED", path, selfLoop.Code, errorCode(t, selfLoop))
		}
		if selfLoop.Header().Get(HeaderMAInstanceID) != localID {
			t.Fatalf("%s self-loop missing X-MA-Instance-ID", path)
		}
		tooDeep := doMountAPIReq(srv, http.MethodGet, path, adminKey, map[string]string{
			HeaderMAMountChain: "hop1,hop2,hop3,hop4",
		})
		if tooDeep.Code != http.StatusBadRequest || errorCode(t, tooDeep) != "REMOTE_MOUNT_CYCLE_DETECTED" {
			t.Fatalf("%s >3 hops: got %d/%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED", path, tooDeep.Code, errorCode(t, tooDeep))
		}
		okChain := doMountAPIReq(srv, http.MethodGet, path, adminKey, map[string]string{
			HeaderMAMountChain: "hop1,hop2,hop3",
		})
		if okChain.Code != http.StatusOK {
			t.Fatalf("%s 3-hop chain: got %d, want 200 (body=%s)", path, okChain.Code, okChain.Body.String())
		}
	}

	// 9. Zero archive opening & zero shelf_revision.catalog mutation on all read-only calls above!
	if got := archiveTrapHits.Load(); got != 0 {
		t.Fatalf("mount export triggered %d archive HTTP reads, want 0", got)
	}
	revAfterReads, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision(after reads): %v", err)
	}
	if revAfterReads != revBefore {
		t.Fatalf("read-only mount export bumped catalog revision from %d to %d", revBefore, revAfterReads)
	}

	// 10. Bumping catalog revision invalidates old rev:<N> cursor and yields full snapshot at new rev.
	if err := store.BumpCatalogRevision(ctx); err != nil {
		t.Fatalf("BumpCatalogRevision: %v", err)
	}
	revNext, _ := store.CatalogRevision(ctx)
	staleRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/snapshot?cursor="+finalCursor, adminKey, nil)
	if staleRec.Code != http.StatusOK {
		t.Fatalf("stale cursor snapshot status=%d body=%s", staleRec.Code, staleRec.Body.String())
	}
	var staleResp mountSnapshotResponse
	if err := json.Unmarshal(staleRec.Body.Bytes(), &staleResp); err != nil {
		t.Fatalf("decode stale snapshot: %v", err)
	}
	if staleResp.Unchanged || !staleResp.FullSnapshot || len(staleResp.Series) != 5 || staleResp.Cursor != fmt.Sprintf("rev:%d", revNext) {
		t.Fatalf("stale cursor should return full snapshot at rev:%d, got %+v", revNext, staleResp)
	}

	// 11. EXPLAIN QUERY PLAN check: zero bare table scans & covering idx_zip_indexes_summary on books query.
	explainBooks, err := store.DB().QueryContext(ctx, `
EXPLAIN QUERY PLAN
SELECT b.id, b.short_id, b.series_id, b.name,
       coalesce(bm.title, ''),
       b.size, b.sha1, b.effective_number_sort,
       coalesce(z.page_count, 0),
       coalesce(b.file_created_at, ''),
       coalesce(b.file_modified_at, ''),
       b.updated_at,
       b.reading_dir_hint
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id = b.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id = b.id
WHERE b.series_id IN ('s1','s2')
  AND coalesce(bm.bgm_is_nsfw, 0) = 0
ORDER BY b.series_id ASC, b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN books: %v", err)
	}
	defer explainBooks.Close()
	var planLines []string
	for explainBooks.Next() {
		var id, parent, notused int
		var detail string
		if err := explainBooks.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		planLines = append(planLines, detail)
	}
	if err := explainBooks.Err(); err != nil {
		t.Fatalf("plan rows err: %v", err)
	}
	planText := strings.Join(planLines, "\n")
	if strings.Contains(planText, "SCAN ") {
		t.Fatalf("mount snapshot books query must not perform bare table SCAN:\n%s", planText)
	}
	if !strings.Contains(planText, "idx_zip_indexes_summary") {
		t.Fatalf("mount snapshot books query must use idx_zip_indexes_summary:\n%s", planText)
	}

	// 12. EXPLAIN QUERY PLAN for keyset series pagination (page 1 & continuation, all & non-NSFW):
	//     must use UNIQUE(library_id, cid) with ZERO USE TEMP B-TREE and ZERO bare table SCAN.
	seriesPlanQueries := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "page1_all",
			sql: `EXPLAIN QUERY PLAN
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
ORDER BY s.cid ASC
LIMIT ?`,
			args: []any{libA.ID, 50},
		},
		{
			name: "page1_safe",
			sql: `EXPLAIN QUERY PLAN
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id = s.id AND sm_nsfw.is_nsfw = 1)
ORDER BY s.cid ASC
LIMIT ?`,
			args: []any{libA.ID, 50},
		},
		{
			name: "after_cid_all",
			sql: `EXPLAIN QUERY PLAN
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND s.cid > ?
ORDER BY s.cid ASC
LIMIT ?`,
			args: []any{libA.ID, "cid-s2", 50},
		},
		{
			name: "after_cid_safe",
			sql: `EXPLAIN QUERY PLAN
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND s.cid > ?
  AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id = s.id AND sm_nsfw.is_nsfw = 1)
ORDER BY s.cid ASC
LIMIT ?`,
			args: []any{libA.ID, "cid-s2", 50},
		},
	}
	for _, pq := range seriesPlanQueries {
		var lines []string
		func() {
			planRows, pErr := store.DB().QueryContext(ctx, pq.sql, pq.args...)
			if pErr != nil {
				t.Fatalf("EXPLAIN QUERY PLAN %s: %v", pq.name, pErr)
			}
			defer planRows.Close()
			for planRows.Next() {
				var id, parent, notused int
				var detail string
				if err := planRows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatalf("scan plan %s: %v", pq.name, err)
				}
				lines = append(lines, detail)
			}
			if err := planRows.Err(); err != nil {
				t.Fatalf("plan rows err %s: %v", pq.name, err)
			}
		}()
		txt := strings.Join(lines, "\n")
		if strings.Contains(txt, "USE TEMP B-TREE") {
			t.Fatalf("mount snapshot %s must NOT use USE TEMP B-TREE:\n%s", pq.name, txt)
		}
		if strings.Contains(txt, "SCAN ") {
			t.Fatalf("mount snapshot %s must NOT bare SCAN:\n%s", pq.name, txt)
		}
	}

	// 13. Mid-pagination deletion triggers revision-drift reset (cursorReset=true) so no surviving series is dropped.
	p1Rec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.ID+"/snapshot?limit=2", adminKey, nil)
	if p1Rec.Code != http.StatusOK {
		t.Fatalf("drift page1 status=%d body=%s", p1Rec.Code, p1Rec.Body.String())
	}
	var p1 mountSnapshotResponse
	if err := json.Unmarshal(p1Rec.Body.Bytes(), &p1); err != nil {
		t.Fatalf("decode drift page1: %v", err)
	}
	if !p1.HasMore || !strings.HasPrefix(p1.NextCursor, "cid:") {
		t.Fatalf("drift page1 expected hasMore+cid cursor, got %+v", p1)
	}
	// Delete s1 between page 1 and page 2 (triggers catalog revision bump).
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM series WHERE id='s1'`); err != nil {
		t.Fatalf("delete s1 mid-pagination: %v", err)
	}
	p2Rec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.ID+"/snapshot?limit=2&cursor="+p1.NextCursor, adminKey, nil)
	if p2Rec.Code != http.StatusOK {
		t.Fatalf("drift page2 status=%d body=%s", p2Rec.Code, p2Rec.Body.String())
	}
	var p2 mountSnapshotResponse
	if err := json.Unmarshal(p2Rec.Body.Bytes(), &p2); err != nil {
		t.Fatalf("decode drift page2: %v", err)
	}
	if !p2.CursorReset || !p2.FullSnapshot {
		t.Fatalf("expected cursorReset=true & fullSnapshot=true after mid-pagination delete, got %+v", p2)
	}
	recovered := append([]mountSnapshotSeries{}, p2.Series...)
	nextCur := p2.NextCursor
	for nextCur != "" {
		rec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.ID+"/snapshot?limit=2&cursor="+nextCur, adminKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("drift follow-up status=%d body=%s", rec.Code, rec.Body.String())
		}
		var page mountSnapshotResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode drift follow-up: %v", err)
		}
		recovered = append(recovered, page.Series...)
		nextCur = page.NextCursor
	}
	if len(recovered) != 4 {
		t.Fatalf("expected all 4 surviving series after mid-pagination delete, got %d (%+v)", len(recovered), recovered)
	}
	gotRecoveredIDs := make(map[string]bool, len(recovered))
	for _, ser := range recovered {
		gotRecoveredIDs[ser.ID] = true
	}
	for _, wantID := range []string{"0SR0000000002", "0SR0000000003", "0SR0000000004", "0SR0000000005"} {
		if !gotRecoveredIDs[wantID] {
			t.Fatalf("surviving series %s dropped during mid-pagination delete: %+v", wantID, gotRecoveredIDs)
		}
	}
}

func TestMountExportSSEEventsFilterEnrichAndCancelCleanup(t *testing.T) {
	origInterval := mountSSEKeepaliveInterval
	mountSSEKeepaliveInterval = 50 * time.Millisecond
	t.Cleanup(func() { mountSSEKeepaliveInterval = origInterval })

	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, lib := range []database.Library{
		{ID: "sse-lib-a", Name: "SSE Alpha", ProviderType: database.ProviderLocal, RootCID: "local:sse-a", Enabled: true},
		{ID: "sse-lib-b", Name: "SSE Beta", ProviderType: database.ProviderLocal, RootCID: "local:sse-b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	libA, err := store.LibraryBasic(ctx, "sse-lib-a")
	if err != nil {
		t.Fatalf("LibraryBasic(sse-lib-a): %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-safe','0SR1000000001','sse-lib-a','cid-safe','Safe','SSE Alpha/Safe',1,?,?,'scan'),
      ('ser-nsfw','0SR1000000002','sse-lib-a','cid-nsfw','NSFW','SSE Alpha/NSFW',1,?,?,'scan')`,
		now, now, now, now); err != nil {
		t.Fatalf("insert series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at)
VALUES('ser-safe','Safe',0,?),('ser-nsfw','NSFW',1,?)`, now, now); err != nil {
		t.Fatalf("insert series_metadata: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk-safe','0BK1000000001','ser-safe','sse-lib-a','f1','cid-safe','01.cbz',100,'',1,?,?,'scan')`, now, now); err != nil {
		t.Fatalf("insert book: %v", err)
	}

	// Normal user with can_mount=0 must be rejected with 403 MOUNT_FORBIDDEN on /events.
	readerUser, _, err := store.UserByUsername(ctx, "reader")
	if err != nil {
		t.Fatalf("UserByUsername(reader): %v", err)
	}
	readerKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, readerUser.Scope()), "reader-sse")
	if err != nil {
		t.Fatalf("CreateAPIKey(reader): %v", err)
	}
	forbidRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/events", readerKey, nil)
	if forbidRec.Code != http.StatusForbidden || errorCode(t, forbidRec) != "MOUNT_FORBIDDEN" {
		t.Fatalf("reader /events without can_mount = %d/%s, want 403/MOUNT_FORBIDDEN", forbidRec.Code, errorCode(t, forbidRec))
	}

	// Cycle header on /events must return 400 REMOTE_MOUNT_CYCLE_DETECTED.
	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}
	if err := store.SetUserLibraryCanMount(ctx, readerUser.ID, libA.ID, true); err != nil {
		t.Fatalf("SetUserLibraryCanMount: %v", err)
	}
	cycleRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/mount/libraries/"+libA.PublicID()+"/events", readerKey, map[string]string{
		HeaderMAMountChain: localID,
	})
	if cycleRec.Code != http.StatusBadRequest || errorCode(t, cycleRec) != "REMOTE_MOUNT_CYCLE_DETECTED" {
		t.Fatalf("/events self-loop = %d/%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED", cycleRec.Code, errorCode(t, cycleRec))
	}

	// Real streaming SSE test over httptest.Server.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	streamCtx, cancelStream := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStream()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/mount/libraries/"+libA.PublicID()+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", readerKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect /events: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/events status=%d, want 200", resp.StatusCode)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("/events Content-Type=%q, want text/event-stream*", resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-cache") {
		t.Fatalf("/events Cache-Control=%q, want containing no-cache", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get(HeaderMAInstanceID) != localID {
		t.Fatalf("/events X-MA-Instance-ID=%q, want %q", resp.Header.Get(HeaderMAInstanceID), localID)
	}

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(firstLine, ": connected") {
		t.Fatalf("expected ': connected' prelude, got %q err=%v", firstLine, err)
	}
	_, _ = reader.ReadString('\n')

	// Publish filtered-out events first:
	// 1. Non-catalog event (ReadProgressChanged)
	srv.sse.Publish("ReadProgressChanged", map[string]any{"libraryId": libA.ID, "bookId": "bk-safe"})
	// 2. Different library event (sse-lib-b)
	srv.sse.Publish("SeriesAdded", map[string]any{"libraryId": "sse-lib-b", "seriesId": "other"})
	// 3. NSFW series event in target library (reader has AllowNSFW=false)
	srv.sse.Publish("SeriesChanged", map[string]any{"libraryId": libA.ID, "seriesId": "0SR1000000002"})
	// 4. Matching safe BookChanged event (using internal library ID, expecting public ID + catalogRevision)
	srv.sse.Publish("BookChanged", map[string]any{"libraryId": libA.ID, "seriesId": "0SR1000000001", "bookId": "0BK1000000001"})

	readNextSSEEvent := func() (string, map[string]any, bool) {
		var sawKeepalive bool
		var evName string
		for {
			line, rErr := reader.ReadString('\n')
			if rErr != nil {
				t.Fatalf("read SSE stream: %v", rErr)
			}
			trimmed := strings.TrimSpace(line)
			if trimmed == ": keepalive" {
				sawKeepalive = true
				continue
			}
			if after, ok := strings.CutPrefix(trimmed, "event: "); ok {
				evName = strings.TrimSpace(after)
				continue
			}
			if after, ok := strings.CutPrefix(trimmed, "data: "); ok {
				var payload map[string]any
				if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &payload); err != nil {
					t.Fatalf("unmarshal SSE data %q: %v", after, err)
				}
				return evName, payload, sawKeepalive
			}
		}
	}

	ev1, data1, _ := readNextSSEEvent()
	if ev1 != "BookChanged" {
		t.Fatalf("first received mount SSE event = %q (%+v), want BookChanged (other/NSFW events must be filtered)", ev1, data1)
	}
	if data1["libraryId"] != libA.PublicID() || data1["seriesId"] != "0SR1000000001" || data1["bookId"] != "0BK1000000001" {
		t.Fatalf("unexpected BookChanged payload: %+v", data1)
	}
	if revFloat, ok := data1["catalogRevision"].(float64); !ok || revFloat <= 0 {
		t.Fatalf("BookChanged missing positive catalogRevision: %+v", data1)
	}

	// 5. Patch safe series metadata via Komga PATCH -> emits MetadataChanged on /mount/libraries/{id}/events!
	patchRec := doRemoteMountAdminReq(srv, cookies, http.MethodPatch, "/api/v1/series/0SR1000000001/metadata", map[string]any{
		"summary": "Updated summary for mount SSE",
	})
	if patchRec.Code != http.StatusNoContent {
		t.Fatalf("patch series metadata status=%d body=%s", patchRec.Code, patchRec.Body.String())
	}

	// Under -race with a 50ms keepalive interval, the keepalive catalogRevision
	// fallback may emit LibraryChanged in the brief window between the SQLite commit
	// and Publish("MetadataChanged"); allow at most one preceding LibraryChanged for
	// libA and require MetadataChanged for 0SR1000000001 to arrive promptly.
	ev2, data2, _ := readNextSSEEvent()
	if ev2 == "LibraryChanged" && data2["libraryId"] == libA.PublicID() {
		ev2, data2, _ = readNextSSEEvent()
	}
	if ev2 != "MetadataChanged" || data2["libraryId"] != libA.PublicID() || data2["seriesId"] != "0SR1000000001" {
		t.Fatalf("expected MetadataChanged for 0SR1000000001, got %q %+v", ev2, data2)
	}

	// 6. Wait for keepalive frame (interval = 50ms in test).
	keepaliveFound := false
	for i := 0; i < 10; i++ {
		line, rErr := reader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("read keepalive: %v", rErr)
		}
		if strings.TrimSpace(line) == ": keepalive" {
			keepaliveFound = true
			break
		}
	}
	if !keepaliveFound {
		t.Fatal("expected ': keepalive' comment frame on idle SSE stream")
	}

	// 7. Cancel client context & close response -> subscriber MUST be unregistered promptly (zero leak).
	cancelStream()
	_ = resp.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.sse.mu.Lock()
		n := len(srv.sse.clients)
		srv.sse.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	srv.sse.mu.Lock()
	remaining := len(srv.sse.clients)
	srv.sse.mu.Unlock()
	t.Fatalf("SSE subscriber leaked after client cancel: remaining=%d", remaining)
}

func TestMountExportSSELibraryChangedAndKeepaliveRevisionFallback(t *testing.T) {
	origInterval := mountSSEKeepaliveInterval
	mountSSEKeepaliveInterval = 40 * time.Millisecond
	t.Cleanup(func() { mountSSEKeepaliveInterval = origInterval })

	srv, store, _ := newRemoteMountTestServer(t, true)
	ctx := t.Context()
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	for _, lib := range []database.Library{
		{ID: "sse-lc-a", Name: "SSE LC Alpha", ProviderType: database.ProviderLocal, RootCID: "local:sse-lc-a", Enabled: true},
		{ID: "sse-lc-b", Name: "SSE LC Beta", ProviderType: database.ProviderLocal, RootCID: "local:sse-lc-b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	libA, err := store.LibraryBasic(ctx, "sse-lc-a")
	if err != nil {
		t.Fatalf("LibraryBasic(sse-lc-a): %v", err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "admin-sse-lc")
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	streamCtx, cancelStream := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStream()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/mount/libraries/"+libA.PublicID()+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", adminKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect /events: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	if firstLine, rErr := reader.ReadString('\n'); rErr != nil || !strings.HasPrefix(firstLine, ": connected") {
		t.Fatalf("expected ': connected', got %q err=%v", firstLine, rErr)
	}
	_, _ = reader.ReadString('\n')

	readNextSSEEvent := func() (string, map[string]any) {
		var evName string
		for {
			line, rErr := reader.ReadString('\n')
			if rErr != nil {
				t.Fatalf("read SSE stream: %v", rErr)
			}
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, ":") {
				continue
			}
			if after, ok := strings.CutPrefix(trimmed, "event: "); ok {
				evName = strings.TrimSpace(after)
				continue
			}
			if after, ok := strings.CutPrefix(trimmed, "data: "); ok {
				var payload map[string]any
				if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &payload); err != nil {
					t.Fatalf("unmarshal SSE data %q: %v", after, err)
				}
				return evName, payload
			}
		}
	}

	// 1. Mismatched / missing libraryId LibraryChanged events MUST be dropped;
	//    matching internal library ID MUST be rewritten to publicLibID with latest catalogRevision.
	srv.sse.Publish("LibraryChanged", map[string]any{"libraryId": "sse-lc-b"})
	srv.sse.Publish("LibraryChanged", map[string]any{})
	srv.sse.Publish("LibraryChanged", map[string]any{"libraryId": libA.ID})

	ev1, data1 := readNextSSEEvent()
	if ev1 != "LibraryChanged" || data1["libraryId"] != libA.PublicID() {
		t.Fatalf("expected rewritten LibraryChanged for %s, got %q %+v", libA.PublicID(), ev1, data1)
	}
	rev1, ok := data1["catalogRevision"].(float64)
	if !ok || rev1 <= 0 {
		t.Fatalf("expected positive catalogRevision on LibraryChanged, got %+v", data1)
	}

	// 2. Out-of-band catalog write (no explicit SSE broadcast) -> keepalive tick detects
	//    curRev > lastSentCatalogRev and emits a fallback LibraryChanged event!
	if err := store.BumpCatalogRevision(ctx); err != nil {
		t.Fatalf("BumpCatalogRevision: %v", err)
	}
	wantRev, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision: %v", err)
	}
	ev2, data2 := readNextSSEEvent()
	if ev2 != "LibraryChanged" || data2["libraryId"] != libA.PublicID() {
		t.Fatalf("expected keepalive fallback LibraryChanged for %s, got %q %+v", libA.PublicID(), ev2, data2)
	}
	if rev2, ok := data2["catalogRevision"].(float64); !ok || int64(rev2) != wantRev {
		t.Fatalf("fallback LibraryChanged catalogRevision = %v, want %d", data2["catalogRevision"], wantRev)
	}

	// 3. Subsequent idle tick with unchanged revision emits ': keepalive' (no duplicate LibraryChanged storm).
	for i := 0; i < 6; i++ {
		line, rErr := reader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("read idle keepalive: %v", rErr)
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "event: ") {
			t.Fatalf("unexpected duplicate SSE event after revision already sent: %q", trimmed)
		}
		if trimmed == ": keepalive" {
			return
		}
	}
	t.Fatal("expected ': keepalive' after fallback LibraryChanged advanced lastSentCatalogRev")
}

func doMountAPIJSONReq(srv *Server, method, target, apiKey string, body any, headers map[string]string) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestMountExportDataPlaneNSFWAndUnlockGates(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "mount-dataplane-gates.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(tmpDir, "thumbs"), tmpDir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)

	srv := New(store, nil, nil, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: tmpDir}, logger)
	t.Cleanup(srv.Close)

	// Prepare physical library with a plain NSFW CBZ and an encrypted safe CBZ, plus a union library.
	physRoot := filepath.Join(tmpDir, "phys")
	nsfwCBZ := filepath.Join(physRoot, "AdultSeries", "Vol01.cbz")
	safeEncCBZ := filepath.Join(physRoot, "SafeSeries", "Locked01.cbz")
	writeContractCBZ(t, nsfwCBZ, 1)
	writeEncryptedCBZForHTTPTest(t, safeEncCBZ, "pw-mount-123", 2, true)

	unionMemberRoot := filepath.Join(tmpDir, "union-member")
	unionEncCBZ := filepath.Join(unionMemberRoot, "UnionSeries", "UnionLocked.cbz")
	writeEncryptedCBZForHTTPTest(t, unionEncCBZ, "pw-union-123", 2, true)

	for _, lib := range []database.Library{
		{ID: "lib-phys", Name: "Physical", ProviderType: database.ProviderLocal, RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true},
		{ID: "lib-umem", Name: "UnionMember", ProviderType: database.ProviderLocal, RootCID: "local:" + unionMemberRoot, RootPath: unionMemberRoot, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser-nsfw','0SRNSFW000001','lib-phys','AdultSeries','AdultSeries','Physical/AdultSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('ser-safe','0SRSAFE000001','lib-phys','SafeSeries','SafeSeries','Physical/SafeSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('ser-umem','0SRUMEM000001','lib-umem','UnionSeries','UnionSeries','UnionMember/UnionSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES
		 ('ser-nsfw','AdultSeries',1,'` + now + `'),
		 ('ser-safe','SafeSeries',0,'` + now + `'),
		 ('ser-umem','UnionSeries',1,'` + now + `')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk-nsfw','0BKNSFW000001','ser-nsfw','lib-phys','AdultSeries/Vol01.cbz','AdultSeries','Vol01.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk-safe-enc','0BKSAFE000001','ser-safe','lib-phys','SafeSeries/Locked01.cbz','SafeSeries','Locked01.cbz',2048,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk-umem-enc','0BKUMEM000001','ser-umem','lib-umem','UnionSeries/UnionLocked.cbz','UnionSeries','UnionLocked.cbz',2048,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed books: %v", err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionLocked", true, []string{"lib-umem"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var unionBookID, unionBookShort string
	if err := store.DB().QueryRowContext(ctx, `SELECT id, short_id FROM books WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionBookID, &unionBookShort); err != nil {
		t.Fatalf("query union book: %v", err)
	}
	if unionBookShort == "" {
		unionBookShort = unionBookID
	}

	adminKey, _, err := store.CreateAPIKey(ctx, "admin-dp")
	if err != nil {
		t.Fatalf("CreateAPIKey(admin): %v", err)
	}
	// Sub-user allowed to browse lib-phys (can_mount=0).
	noMountUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "sub-nomount",
		Password:          "NoMountPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-phys"},
	})
	if err != nil {
		t.Fatalf("CreateUser(sub-nomount): %v", err)
	}
	noMountKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, noMountUser.Scope()), "nomount-dp")
	if err != nil {
		t.Fatalf("CreateAPIKey(nomount): %v", err)
	}
	// Sub-user with can_mount=1 on lib-phys.
	mounterUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:            "sub-mounter",
		Password:            "MounterPass123!",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib-phys"},
		MountableLibraryIDs: []string{"lib-phys"},
	})
	if err != nil {
		t.Fatalf("CreateUser(sub-mounter): %v", err)
	}
	mounterKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, mounterUser.Scope()), "mounter-dp")
	if err != nil {
		t.Fatalf("CreateAPIKey(mounter): %v", err)
	}

	mountHdr := map[string]string{HeaderMAMountChain: "downstream-peer-1"}

	// 1. Default allow_downstream_mount=false + X-MA-Mount-Chain MUST fail closed with
	//    403 REMOTE_MOUNT_DISABLED on ALL data-plane routes (both NSFW and safe books/series),
	//    while keeping /api/v1/instance-identity and GET /api/v1/series?size=1 probe-compatible.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/pages"},
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/pages/1"},
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/pages/1/raw"},
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/file"},
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/thumbnail"},
		{http.MethodGet, "/api/v1/books/0BKNSFW000001/read-progress"},
		{http.MethodGet, "/api/v1/series/0SRNSFW000001/thumbnail"},
		{http.MethodGet, "/api/v1/books/0BKSAFE000001/pages"},
		{http.MethodGet, "/api/v1/books/0BKSAFE000001/file"},
		{http.MethodGet, "/api/v1/books/0BKSAFE000001/thumbnail"},
		{http.MethodGet, "/api/v1/books/0BKSAFE000001/read-progress"},
		{http.MethodGet, "/api/v1/series/0SRSAFE000001/thumbnail"},
	} {
		rec := doMountAPIReq(srv, tc.method, tc.path, adminKey, mountHdr)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "REMOTE_MOUNT_DISABLED" {
			t.Fatalf("allow_downstream_mount=false %s %s = %d/%s body=%s, want 403/REMOTE_MOUNT_DISABLED",
				tc.method, tc.path, rec.Code, errorCode(t, rec), rec.Body.String())
		}
	}
	for _, probePath := range []string{"/api/v1/instance-identity", "/api/v1/series?size=1"} {
		probeRec := doMountAPIReq(srv, http.MethodGet, probePath, adminKey, mountHdr)
		if probeRec.Code != http.StatusOK {
			t.Fatalf("probeRemoteMangaAlpha %s with allow_downstream_mount=false + X-MA-Mount-Chain = %d body=%s, want 200",
				probePath, probeRec.Code, probeRec.Body.String())
		}
	}

	// 2. allow_downstream_mount=false + X-MA-Mount-Chain on POST /api/v1/books/{id}/unlock
	//    (both NSFW and non-NSFW books) MUST fail closed with 403 REMOTE_MOUNT_DISABLED.
	for _, bk := range []string{"0BKNSFW000001", "0BKSAFE000001"} {
		rec := doMountAPIJSONReq(srv, http.MethodPost, "/api/v1/books/"+bk+"/unlock", adminKey,
			map[string]any{"password": "pw-mount-123"}, mountHdr)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "REMOTE_MOUNT_DISABLED" {
			t.Fatalf("allow_downstream_mount=false unlock %s = %d/%s, want 403/REMOTE_MOUNT_DISABLED", bk, rec.Code, errorCode(t, rec))
		}
	}

	// Regular local unlock WITHOUT X-MA-Mount-Chain MUST remain unaffected when allow_downstream_mount=false!
	localUnlockRec := doMountAPIJSONReq(srv, http.MethodPost, "/api/v1/books/0BKSAFE000001/unlock", adminKey,
		map[string]any{"password": "pw-mount-123"}, nil)
	if localUnlockRec.Code != http.StatusOK {
		t.Fatalf("local unlock without X-MA-Mount-Chain = %d body=%s, want 200", localUnlockRec.Code, localUnlockRec.Body.String())
	}

	// 3. Enable allow_downstream_mount=true:
	//    - non-existent book/series returns 404 NOT_FOUND;
	//    - non-mountable union library or union member + X-MA-Mount-Chain MUST return 403 MOUNT_FORBIDDEN;
	//    - sub-user without can_mount + X-MA-Mount-Chain MUST return 403 MOUNT_FORBIDDEN on ALL data-plane routes;
	//    - authorized mounter & admin + X-MA-Mount-Chain MUST succeed (200) on physical library data-plane & /unlock.
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	for _, missingPath := range []string{"/api/v1/books/nonexistent-book/pages", "/api/v1/series/nonexistent-series/thumbnail"} {
		missRec := doMountAPIReq(srv, http.MethodGet, missingPath, adminKey, mountHdr)
		if missRec.Code != http.StatusNotFound {
			t.Fatalf("missing target %s with X-MA-Mount-Chain = %d, want 404", missingPath, missRec.Code)
		}
	}

	// Union book (NSFW or safe) and union member book MUST be rejected with 403 MOUNT_FORBIDDEN.
	for _, blockedPath := range []string{
		"/api/v1/books/" + unionBookShort + "/pages",
		"/api/v1/books/" + unionBookShort + "/file",
		"/api/v1/books/bk-umem-enc/pages",
	} {
		rec := doMountAPIReq(srv, http.MethodGet, blockedPath, adminKey, mountHdr)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "MOUNT_FORBIDDEN" {
			t.Fatalf("non-exportable %s with X-MA-Mount-Chain = %d/%s, want 403/MOUNT_FORBIDDEN",
				blockedPath, rec.Code, errorCode(t, rec))
		}
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET is_nsfw=0 WHERE series_id IN (SELECT id FROM series WHERE library_id=?)`, unionLib.ID); err != nil {
		t.Fatalf("clear union nsfw: %v", err)
	}
	unionUnlockRec := doMountAPIJSONReq(srv, http.MethodPost, "/api/v1/books/"+unionBookShort+"/unlock", adminKey,
		map[string]any{"password": "pw-union-123"}, mountHdr)
	if unionUnlockRec.Code != http.StatusForbidden || errorCode(t, unionUnlockRec) != "MOUNT_FORBIDDEN" {
		t.Fatalf("union /unlock with X-MA-Mount-Chain = %d/%s, want 403/MOUNT_FORBIDDEN", unionUnlockRec.Code, errorCode(t, unionUnlockRec))
	}

	// Sub-user allowed to browse lib-phys (can_mount=0) MUST be blocked with 403 MOUNT_FORBIDDEN on ALL data-plane routes.
	for _, dpPath := range []string{
		"/api/v1/books/0BKSAFE000001/pages",
		"/api/v1/books/0BKSAFE000001/pages/1",
		"/api/v1/books/0BKSAFE000001/pages/1/raw",
		"/api/v1/books/0BKSAFE000001/file",
		"/api/v1/books/0BKSAFE000001/thumbnail",
		"/api/v1/books/0BKSAFE000001/read-progress",
		"/api/v1/series/0SRSAFE000001/thumbnail",
	} {
		rec := doMountAPIReq(srv, http.MethodGet, dpPath, noMountKey, mountHdr)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "MOUNT_FORBIDDEN" {
			t.Fatalf("sub-user without can_mount %s = %d/%s, want 403/MOUNT_FORBIDDEN",
				dpPath, rec.Code, errorCode(t, rec))
		}
	}
	noMountUnlockRec := doMountAPIJSONReq(srv, http.MethodPost, "/api/v1/books/0BKSAFE000001/unlock", noMountKey,
		map[string]any{"password": "pw-mount-123"}, mountHdr)
	if noMountUnlockRec.Code != http.StatusForbidden || errorCode(t, noMountUnlockRec) != "MOUNT_FORBIDDEN" {
		t.Fatalf("sub-user without can_mount /unlock = %d/%s, want 403/MOUNT_FORBIDDEN", noMountUnlockRec.Code, errorCode(t, noMountUnlockRec))
	}

	// Authorized physical library + can_mount=1 sub-user succeeds!
	mounterUnlockRec := doMountAPIJSONReq(srv, http.MethodPost, "/api/v1/books/0BKSAFE000001/unlock", mounterKey,
		map[string]any{"password": "pw-mount-123"}, mountHdr)
	if mounterUnlockRec.Code != http.StatusOK {
		t.Fatalf("authorized mounter /unlock = %d body=%s, want 200", mounterUnlockRec.Code, mounterUnlockRec.Body.String())
	}
	mounterPagesRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/books/0BKSAFE000001/pages", mounterKey, mountHdr)
	if mounterPagesRec.Code != http.StatusOK {
		t.Fatalf("authorized mounter /pages = %d body=%s, want 200", mounterPagesRec.Code, mounterPagesRec.Body.String())
	}

	// Authorized physical NSFW book now succeeds for admin (AllowNSFW=true, ShowNSFW=false) with X-MA-Mount-Chain!
	physNSFWPagesRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/books/0BKNSFW000001/pages", adminKey, mountHdr)
	if physNSFWPagesRec.Code != http.StatusOK {
		t.Fatalf("authorized physical NSFW /pages with allow_downstream_mount=true = %d body=%s, want 200",
			physNSFWPagesRec.Code, physNSFWPagesRec.Body.String())
	}
}

func TestMountableLibraryAPIRejectsNonPhysicalAndHiddenPreferencesBlocksRemoteMA(t *testing.T) {
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "UpMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://198.51.100.20:8080",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "UpSuw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://198.51.100.21:4567",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib-phys-1", Name: "Phys1", ProviderType: database.ProviderLocal, RootCID: "local:/p1", RootPath: "/p1", Enabled: true},
		{ID: "lib-umem-1", Name: "UMem1", ProviderType: database.ProviderLocal, RootCID: "local:/m1", RootPath: "/m1", Enabled: true},
		{ID: "lib-rma-1", Name: "SecretRMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "T1", RootCID: "remotema:" + maAcct.ID + ":T1", Enabled: true},
		{ID: "lib-suw-1", Name: "Suwayomi1", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	physLib, err := store.LibraryBasic(ctx, "lib-phys-1")
	if err != nil {
		t.Fatal(err)
	}
	rmaLib, err := store.LibraryBasic(ctx, "lib-rma-1")
	if err != nil {
		t.Fatal(err)
	}
	suwLib, err := store.LibraryBasic(ctx, "lib-suw-1")
	if err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union1", true, []string{"lib-umem-1"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	// 1. POST /admin/api/users rejects union or suwayomi in mountableLibraryIds with 400 MOUNT_FORBIDDEN.
	for _, badID := range []string{unionLib.PublicID(), suwLib.PublicID()} {
		rec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/users", map[string]any{
			"username":            "bad-mount-" + badID,
			"password":            "ValidPass123!",
			"allLibraries":        false,
			"allowedLibraryIds":   []string{badID},
			"mountableLibraryIds": []string{badID},
		})
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "MOUNT_FORBIDDEN" {
			t.Fatalf("CreateUser(mountable=%s) = %d/%s, want 400/MOUNT_FORBIDDEN (body=%s)", badID, rec.Code, errorCode(t, rec), rec.Body.String())
		}
	}

	// 2. POST /admin/api/users allows union & suwayomi in allowedLibraryIds (without mountableLibraryIds),
	//    and PUT /admin/api/users/{id} rejects adding them to mountableLibraryIds with 400 MOUNT_FORBIDDEN.
	createRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/users", map[string]any{
		"username":            "good-browse",
		"password":            "ValidPass123!",
		"allLibraries":        false,
		"allowedLibraryIds":   []string{physLib.PublicID(), unionLib.PublicID(), suwLib.PublicID()},
		"mountableLibraryIds": []string{physLib.PublicID()},
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("CreateUser(browse union+suw, mount phys) = %d body=%s", createRec.Code, createRec.Body.String())
	}
	var created database.User
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.AllowedLibraryIDs) != 3 || len(created.MountableLibraryIDs) != 1 || created.MountableLibraryIDs[0] != physLib.PublicID() {
		t.Fatalf("unexpected created user libs: allowed=%v mountable=%v", created.AllowedLibraryIDs, created.MountableLibraryIDs)
	}
	for _, badID := range []string{unionLib.PublicID(), suwLib.PublicID()} {
		updRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/users/"+created.ID, map[string]any{
			"mountableLibraryIds": []string{badID},
		})
		if updRec.Code != http.StatusBadRequest || errorCode(t, updRec) != "MOUNT_FORBIDDEN" {
			t.Fatalf("UpdateUser(mountable=%s) = %d/%s, want 400/MOUNT_FORBIDDEN (body=%s)", badID, updRec.Code, errorCode(t, updRec), updRec.Body.String())
		}
	}

	// 3. PUT /admin/api/me/preferences by all_libraries=1 sub-user probing a guessed remote_ma ID
	//    must NOT persist it, must NOT echo it in hiddenLibraryIds, and must NOT split VisibilityCacheKey.
	readerUser, _, err := store.UserByUsername(ctx, "reader")
	if err != nil {
		t.Fatal(err)
	}
	visKeyBefore := readerUser.Scope().VisibilityKey()
	readerLoginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"reader","password":"ReaderPass123!"}`))
	readerLoginReq.Host = "example.test"
	readerLoginReq.Header.Set("Origin", "http://example.test")
	readerLoginReq.Header.Set("Content-Type", "application/json")
	readerLoginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(readerLoginRec, readerLoginReq)
	if readerLoginRec.Code != http.StatusOK {
		t.Fatalf("reader login = %d body=%s", readerLoginRec.Code, readerLoginRec.Body.String())
	}
	readerCookies := readerLoginRec.Result().Cookies()

	prefBody, _ := json.Marshal(map[string]any{"hiddenLibraryIds": []string{rmaLib.PublicID(), rmaLib.ID}})
	prefReq := httptest.NewRequest(http.MethodPut, "/admin/api/me/preferences", bytes.NewReader(prefBody))
	prefReq.Host = "example.test"
	prefReq.Header.Set("Origin", "http://example.test")
	prefReq.Header.Set("Content-Type", "application/json")
	prefReq.Header.Set("X-FK115-User-Id", readerUser.ID)
	for _, c := range readerCookies {
		prefReq.AddCookie(c)
	}
	prefRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(prefRec, prefReq)
	if prefRec.Code != http.StatusOK {
		t.Fatalf("PUT /admin/api/me/preferences = %d body=%s", prefRec.Code, prefRec.Body.String())
	}
	var prefResp struct {
		HiddenLibraryIDs []string `json:"hiddenLibraryIds"`
	}
	if err := json.Unmarshal(prefRec.Body.Bytes(), &prefResp); err != nil {
		t.Fatal(err)
	}
	if len(prefResp.HiddenLibraryIDs) != 0 {
		t.Fatalf("remote_ma ID leaked in /me/preferences response: %v", prefResp.HiddenLibraryIDs)
	}
	var persistedCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM user_hidden_libraries WHERE user_id=?`, readerUser.ID).Scan(&persistedCount); err != nil || persistedCount != 0 {
		t.Fatalf("user_hidden_libraries persisted remote_ma ID: count=%d err=%v", persistedCount, err)
	}
	reloadedReader, err := store.UserByID(ctx, readerUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedReader.Scope().VisibilityKey() != visKeyBefore {
		t.Fatalf("VisibilityCacheKey mutated by remote_ma probe: before=%q after=%q", visKeyBefore, reloadedReader.Scope().VisibilityKey())
	}
}

func TestMountExportSSERevocationAndActiveDisconnect(t *testing.T) {
	origInterval := mountSSEKeepaliveInterval
	mountSSEKeepaliveInterval = 40 * time.Millisecond
	t.Cleanup(func() { mountSSEKeepaliveInterval = origInterval })

	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	for _, lib := range []database.Library{
		{ID: "sse-rev-a", Name: "RevAlpha", ProviderType: database.ProviderLocal, RootCID: "local:rev-a", Enabled: true},
		{ID: "sse-rev-b", Name: "RevBeta", ProviderType: database.ProviderLocal, RootCID: "local:rev-b", Enabled: true},
		{ID: "sse-rev-c", Name: "RevGamma", ProviderType: database.ProviderLocal, RootCID: "local:rev-c", Enabled: true},
		{ID: "sse-rev-d", Name: "RevDelta", ProviderType: database.ProviderLocal, RootCID: "local:rev-d", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "admin-sse-rev")
	if err != nil {
		t.Fatalf("CreateAPIKey(admin): %v", err)
	}
	subUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:            "sub-sse-rev",
		Password:            "SubRevPass123!",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"sse-rev-a", "sse-rev-b", "sse-rev-c", "sse-rev-d"},
		MountableLibraryIDs: []string{"sse-rev-a", "sse-rev-b", "sse-rev-c", "sse-rev-d"},
		AllowNSFW:           true,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	subKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, subUser.Scope()), "sub-sse-rev-key")
	if err != nil {
		t.Fatalf("CreateAPIKey(sub): %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	openSSE := func(path, apiKey string) (*http.Response, *bufio.Reader, context.CancelFunc) {
		t.Helper()
		sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, rErr := http.NewRequestWithContext(sCtx, http.MethodGet, ts.URL+path, nil)
		if rErr != nil {
			cancel()
			t.Fatal(rErr)
		}
		req.Header.Set("X-API-Key", apiKey)
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			cancel()
			t.Fatalf("connect %s: %v", path, dErr)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			cancel()
			t.Fatalf("connect %s status=%d, want 200", path, resp.StatusCode)
		}
		rd := bufio.NewReader(resp.Body)
		first, fErr := rd.ReadString('\n')
		if fErr != nil || !strings.HasPrefix(first, ": connected") {
			resp.Body.Close()
			cancel()
			t.Fatalf("connect %s expected ': connected', got %q err=%v", path, first, fErr)
		}
		_, _ = rd.ReadString('\n')
		return resp, rd, cancel
	}

	assertStreamClosed := func(label string, rd *bufio.Reader) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			for {
				_, rErr := rd.ReadString('\n')
				if rErr != nil {
					done <- rErr
					return
				}
			}
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s: expected EOF/close error", label)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: mount SSE stream stayed open after revocation", label)
		}
	}

	// 1. PUT /admin/api/settings allow_downstream_mount=false disconnects mount SSE while Komga SSE stays alive.
	mountResp1, mountRd1, cancelMount1 := openSSE("/api/v1/mount/libraries/sse-rev-a/events", subKey)
	defer func() { _ = mountResp1.Body.Close(); cancelMount1() }()
	komgaResp1, komgaRd1, cancelKomga1 := openSSE("/sse/v1/events", adminKey)
	defer func() { _ = komgaResp1.Body.Close(); cancelKomga1() }()

	putRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/settings", map[string]any{
		database.AllowDownstreamMountKey: false,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /admin/api/settings = %d body=%s", putRec.Code, putRec.Body.String())
	}
	assertStreamClosed("PUT /admin/api/settings allow_downstream_mount=false", mountRd1)
	// Komga SSE stream must remain alive and receive events.
	srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "alive-1"})
	evLine, err := komgaRd1.ReadString('\n')
	if err != nil || strings.TrimSpace(evLine) != "event: ReadProgressChanged" {
		t.Fatalf("Komga SSE should remain open after allow_downstream_mount=false, got %q err=%v", evLine, err)
	}

	// 2. PATCH /api/agent/v1/settings allow_downstream_mount=false disconnects mount SSE immediately.
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatal(err)
	}
	mountResp2, mountRd2, cancelMount2 := openSSE("/api/v1/mount/libraries/sse-rev-a/events", subKey)
	defer func() { _ = mountResp2.Body.Close(); cancelMount2() }()
	agentPatchRec := doMountAPIJSONReq(srv, http.MethodPatch, "/api/agent/v1/settings", adminKey, map[string]any{
		database.AllowDownstreamMountKey: false,
	}, nil)
	if agentPatchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/agent/v1/settings = %d body=%s", agentPatchRec.Code, agentPatchRec.Body.String())
	}
	assertStreamClosed("PATCH /api/agent/v1/settings allow_downstream_mount=false", mountRd2)

	// 3. PUT /admin/api/users/{id} revoking can_mount disconnects user's active mount SSE immediately.
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatal(err)
	}
	mountResp3, mountRd3, cancelMount3 := openSSE("/api/v1/mount/libraries/sse-rev-a/events", subKey)
	defer func() { _ = mountResp3.Body.Close(); cancelMount3() }()
	updUserRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/users/"+subUser.ID, map[string]any{
		"mountableLibraryIds": []string{"sse-rev-b"},
	})
	if updUserRec.Code != http.StatusOK {
		t.Fatalf("PUT /admin/api/users = %d body=%s", updUserRec.Code, updUserRec.Body.String())
	}
	assertStreamClosed("PUT /admin/api/users revoke can_mount", mountRd3)

	// 4. Disabling, enrolling into a Union, or deleting a library disconnects ONLY that library's mount SSE.
	mountRespA, mountRdA, cancelMountA := openSSE("/api/v1/mount/libraries/sse-rev-a/events", adminKey)
	defer func() { _ = mountRespA.Body.Close(); cancelMountA() }()
	mountRespB, mountRdB, cancelMountB := openSSE("/api/v1/mount/libraries/sse-rev-b/events", adminKey)
	defer func() { _ = mountRespB.Body.Close(); cancelMountB() }()
	mountRespC, mountRdC, cancelMountC := openSSE("/api/v1/mount/libraries/sse-rev-c/events", adminKey)
	defer func() { _ = mountRespC.Body.Close(); cancelMountC() }()
	mountRespD, mountRdD, cancelMountD := openSSE("/api/v1/mount/libraries/sse-rev-d/events", adminKey)
	defer func() { _ = mountRespD.Body.Close(); cancelMountD() }()

	// 4a. Disable sse-rev-a -> disconnects mountRespA.
	disRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/libraries/sse-rev-a", map[string]any{
		"enabled": false,
	})
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable sse-rev-a = %d body=%s", disRec.Code, disRec.Body.String())
	}
	assertStreamClosed("disable library sse-rev-a", mountRdA)

	// 4b. Enroll sse-rev-b into a new Union library -> disconnects mountRespB.
	unionRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/libraries", map[string]any{
		"name":             "RevUnion",
		"providerType":     database.ProviderUnion,
		"memberLibraryIds": []string{"sse-rev-b"},
	})
	if unionRec.Code != http.StatusCreated {
		t.Fatalf("create union over sse-rev-b = %d body=%s", unionRec.Code, unionRec.Body.String())
	}
	assertStreamClosed("enroll library sse-rev-b into union", mountRdB)

	// 4c. Delete sse-rev-c -> disconnects mountRespC.
	delRec := doRemoteMountAdminReq(srv, cookies, http.MethodDelete, "/admin/api/libraries/sse-rev-c", nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete sse-rev-c = %d body=%s", delRec.Code, delRec.Body.String())
	}
	assertStreamClosed("delete library sse-rev-c", mountRdC)

	// 4d. Out-of-band DB revocation on sse-rev-d (bypassing HTTP disconnect hooks) is caught by
	//     revalidateMountStreamAccess on the next keepalive tick!
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "false"); err != nil {
		t.Fatal(err)
	}
	assertStreamClosed("out-of-band DB revocation via revalidateMountStreamAccess", mountRdD)
}

func TestSSEChannelNSFWIsolationAndBookMetadataNSFW(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "sse-nsfw-isolation.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}
	// Ensure admin has AllowNSFW=1, ShowNSFW=0 in DB.
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET allow_nsfw=1, show_nsfw=0 WHERE id='admin'`); err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	srv := New(store, nil, nil, cacheMgr, archSvc, nil, nil, nil, RuntimeInfo{DataDir: tmpDir}, logger)
	t.Cleanup(srv.Close)

	physRoot := filepath.Join(tmpDir, "phys")
	writeContractCBZ(t, filepath.Join(physRoot, "MixedSeries", "NSFWBook.cbz"), 0x22)
	writeContractCBZ(t, filepath.Join(physRoot, "MixedSeries", "SafeBook.cbz"), 0x11)
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-sse-nsfw", Name: "SSENSFW", ProviderType: database.ProviderLocal,
		RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser-mixed','0SRMIXED00001','lib-sse-nsfw','MixedSeries','MixedSeries','SSENSFW/MixedSeries',0,2,'` + now + `','` + now + `','s1'),
		 ('ser-adult','0SRADULT00001','lib-sse-nsfw','AdultSeries','AdultSeries','SSENSFW/AdultSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES
		 ('ser-mixed','MixedSeries',0,'` + now + `'),
		 ('ser-adult','AdultSeries',1,'` + now + `')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk-nsfw-vol','0BKNSFWV00001','ser-mixed','lib-sse-nsfw','MixedSeries/NSFWBook.cbz','MixedSeries','NSFWBook.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk-safe-vol','0BKSAFEV00001','ser-mixed','lib-sse-nsfw','MixedSeries/SafeBook.cbz','MixedSeries','SafeBook.cbz',1024,'','',2,'` + now + `','` + now + `','s1')`,
		`INSERT INTO book_metadata(book_id,title,bgm_is_nsfw,updated_at) VALUES
		 ('bk-nsfw-vol','NSFW Volume',1,'` + now + `'),
		 ('bk-safe-vol','Safe Volume',0,'` + now + `')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed nsfw sse data: %v", err)
		}
	}

	// viewerShow: AllowNSFW=true, ShowNSFW=true (normal Komga SSE viewer).
	viewerShow, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "viewer-show", Password: "ViewerShowPass123!",
		AllLibraries: false, AllowedLibraryIDs: []string{"lib-sse-nsfw"}, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET show_nsfw=1 WHERE id=?`, viewerShow.ID); err != nil {
		t.Fatal(err)
	}
	// safeMounter: AllowNSFW=false, can_mount=1 (mount SSE without NSFW permission).
	safeMounter, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "safe-mounter-sse", Password: "SafeMountPass123!",
		AllLibraries: false, AllowedLibraryIDs: []string{"lib-sse-nsfw"}, MountableLibraryIDs: []string{"lib-sse-nsfw"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	adminKomgaCh, unsubAdminKomga, ok := srv.sse.subscribe(database.PrimaryAdminUserID)
	if !ok {
		t.Fatal("subscribe admin komga")
	}
	defer unsubAdminKomga()
	adminMountCh, unsubAdminMount, ok := srv.sse.subscribeMount(database.PrimaryAdminUserID, "lib-sse-nsfw")
	if !ok {
		t.Fatal("subscribe admin mount")
	}
	defer unsubAdminMount()
	viewerShowKomgaCh, unsubViewerShow, ok := srv.sse.subscribe(viewerShow.ID)
	if !ok {
		t.Fatal("subscribe viewerShow komga")
	}
	defer unsubViewerShow()
	safeMountCh, unsubSafeMount, ok := srv.sse.subscribeMount(safeMounter.ID, "lib-sse-nsfw")
	if !ok {
		t.Fatal("subscribe safeMounter mount")
	}
	defer unsubSafeMount()

	expectNoEvent := func(label string, ch <-chan sseEvent) {
		t.Helper()
		select {
		case ev := <-ch:
			t.Fatalf("%s unexpectedly received SSE event: %+v", label, ev)
		default:
		}
	}
	expectEvent := func(label string, ch <-chan sseEvent, wantEvent string, forbidIsNSFWField bool) map[string]any {
		t.Helper()
		select {
		case ev := <-ch:
			if ev.Event != wantEvent {
				t.Fatalf("%s event=%q, want %q (data=%s)", label, ev.Event, wantEvent, ev.Data)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
				t.Fatalf("%s unmarshal %q: %v", label, ev.Data, err)
			}
			if forbidIsNSFWField {
				if _, leaked := payload["isNsfw"]; leaked {
					t.Fatalf("%s leaked internal isNsfw field on /sse/v1/events: %s", label, ev.Data)
				}
			}
			return payload
		case <-time.After(time.Second):
			t.Fatalf("%s did not receive expected %s event", label, wantEvent)
			return nil
		}
	}

	// 1. MetadataChanged on NSFW series:
	//    - admin Komga (ShowNSFW=false) MUST NOT receive it;
	//    - admin Mount (AllowNSFW=true, ShowNSFW=false) MUST receive it;
	//    - viewerShow Komga (ShowNSFW=true) MUST receive it WITHOUT internal "isNsfw" field;
	//    - safeMounter Mount (AllowNSFW=false) MUST NOT receive it.
	srv.publishMetadataChangedEvent(ctx, "lib-sse-nsfw", "ser-adult", "", true)
	expectNoEvent("admin komga (ShowNSFW=false) on NSFW MetadataChanged", adminKomgaCh)
	expectNoEvent("safeMounter mount (AllowNSFW=false) on NSFW MetadataChanged", safeMountCh)
	expectEvent("admin mount (AllowNSFW=true, ShowNSFW=false) on NSFW MetadataChanged", adminMountCh, "MetadataChanged", false)
	expectEvent("viewerShow komga (ShowNSFW=true) on NSFW MetadataChanged", viewerShowKomgaCh, "MetadataChanged", true)

	// 2. Cold open /pages on NSFW single volume (bk-nsfw-vol: bm.bgm_is_nsfw=1 inside NON-NSFW series ser-mixed):
	//    Triggered via mount-chained admin request (ShowNSFW=false in DB, elevated only for request!).
	adminKey, _, err := store.CreateAPIKey(ctx, "admin-sse-nsfw-key")
	if err != nil {
		t.Fatal(err)
	}
	pagesRec := doMountAPIReq(srv, http.MethodGet, "/api/v1/books/0BKNSFWV00001/pages", adminKey, map[string]string{
		HeaderMAMountChain: "downstream-peer-nsfw",
	})
	if pagesRec.Code != http.StatusOK {
		t.Fatalf("cold /pages on bk-nsfw-vol = %d body=%s, want 200", pagesRec.Code, pagesRec.Body.String())
	}
	// admin Komga (ShowNSFW=false) MUST NOT receive BookChanged for bgm_is_nsfw=1 volume!
	expectNoEvent("admin komga (ShowNSFW=false) on bgm_is_nsfw=1 BookChanged", adminKomgaCh)
	// safeMounter Mount (AllowNSFW=false) MUST NOT receive BookChanged!
	expectNoEvent("safeMounter mount (AllowNSFW=false) on bgm_is_nsfw=1 BookChanged", safeMountCh)
	// admin Mount (AllowNSFW=true, ShowNSFW=false) MUST receive BookChanged!
	bmPayload := expectEvent("admin mount (AllowNSFW=true, ShowNSFW=false) on bgm_is_nsfw=1 BookChanged", adminMountCh, "BookChanged", false)
	if bmPayload["bookId"] != "0BKNSFWV00001" {
		t.Fatalf("admin mount BookChanged bookId=%v, want 0BKNSFWV00001", bmPayload["bookId"])
	}
	// viewerShow Komga (ShowNSFW=true) MUST receive BookChanged WITHOUT internal "isNsfw" field!
	vkPayload := expectEvent("viewerShow komga (ShowNSFW=true) on bgm_is_nsfw=1 BookChanged", viewerShowKomgaCh, "BookChanged", true)
	if vkPayload["bookId"] != "0BKNSFWV00001" {
		t.Fatalf("viewerShow komga BookChanged bookId=%v, want 0BKNSFWV00001", vkPayload["bookId"])
	}
}
