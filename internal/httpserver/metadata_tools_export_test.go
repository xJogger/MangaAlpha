package httpserver

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/id"
)

func TestMetadataDuplicatesLogAndComicInfoZipHTTP(t *testing.T) {
	t.Parallel()
	srv, store, _ := newV27TestServer(t, "")
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "tools-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "tools admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "tools-reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "tools reader")
	if err != nil {
		t.Fatal(err)
	}

	// Note: intentionally test with srv.Handler() (s.metadata == nil) to verify both tools
	// work purely from main SQLite DB without requiring external metadata manager init.
	handler := srv.Handler()

	libAShort, libBShort := id.NewTSID(), id.NewTSID()
	ser1Short, ser2Short, ser3Short := id.NewTSID(), id.NewTSID(), id.NewTSID()
	bk1Short, bk2Short, bk3Short := id.NewTSID(), id.NewTSID(), id.NewTSID()

	now := "2026-07-06T12:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id, short_id, name, root_cid, provider_type, root_path, enabled, created_at, updated_at) VALUES
  ('lib_t_a', ?, '物理书库甲', 'local:/a', 'local', '/nonexistent/path/a', 1, ?, ?),
  ('lib_t_b', ?, '物理书库乙', 'local:/b', 'local', '/nonexistent/path/b', 1, ?, ?)`,
		libAShort, now, now, libBShort, now, now,
	); err != nil {
		t.Fatalf("seed libraries: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id, short_id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
  ('s_t_1', ?, 'lib_t_a', 'c1', 'DuplicateWorkA', '系列甲/重复作品', 1, ?, ?, 'scan1'),
  ('s_t_2', ?, 'lib_t_b', 'c2', 'DuplicateWorkB', '系列乙/重复作品', 1, ?, ?, 'scan1'),
  ('s_t_3', ?, 'lib_t_a', 'c3', 'AutoOnlyWork',   '系列甲/自动作品', 1, ?, ?, 'scan1')`,
		ser1Short, now, now, ser2Short, now, now, ser3Short, now, now,
	); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, number_sort, created_at, updated_at, seen_scan_id) VALUES
  ('b_t_1', ?, 's_t_1', 'lib_t_a', 'f1', 'c1', 'Vol 01.cbz', 50<<20, '', 'abcd1234', 1, ?, ?, 'scan1'),
  ('b_t_2', ?, 's_t_2', 'lib_t_b', 'f2', 'c2', 'Vol 01.cbz', 30<<20, '', 'ef567890', 1, ?, ?, 'scan1'),
  ('b_t_3', ?, 's_t_3', 'lib_t_a', 'f3', 'c3', 'Auto 01.cbz', 10<<20, '', '',        1, ?, ?, 'scan1')`,
		bk1Short, now, now, bk2Short, now, now, bk3Short, now, now,
	); err != nil {
		t.Fatalf("seed books: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, bgm_subject_id, scrape_status, match_origin, title, summary, title_lock, is_nsfw, updated_at) VALUES
  ('s_t_1', 77001, 'matched', 'manual', '手改标题 & <测试>', '人工简介', 1, 1, ?),
  ('s_t_2', 77001, 'matched', 'auto',   '自动标题',         '自动简介', 0, 0, ?),
  ('s_t_3', 77002, 'matched', 'auto',   '纯自动作品',       '纯自动简介', 0, 0, ?)`,
		now, now, now,
	); err != nil {
		t.Fatalf("seed series_metadata: %v", err)
	}

	// Create virtual union mirroring lib_t_a.
	unionLib, _, err := store.CreateUnionLibrary(ctx, "HTTP虚拟联合库", true, []string{"lib_t_a"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	req := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("X-API-Key", key)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}

	// 1. Non-admin gets 403 on all methods for both export endpoints.
	req(readerKey, http.MethodGet, "/admin/api/metadata/export-duplicates-log", "", http.StatusForbidden)
	req(readerKey, http.MethodPost, "/admin/api/metadata/export-duplicates-log", `{}`, http.StatusForbidden)
	req(readerKey, http.MethodGet, "/admin/api/metadata/export-comicinfo-zip", "", http.StatusForbidden)
	req(readerKey, http.MethodPost, "/admin/api/metadata/export-comicinfo-zip", `{}`, http.StatusForbidden)

	// 2. Invalid scope returns 400.
	req(adminKey, http.MethodPost, "/admin/api/metadata/export-comicinfo-zip", `{"scope":"bogus"}`, http.StatusBadRequest)
	req(adminKey, http.MethodGet, "/admin/api/metadata/export-comicinfo-zip?scope=bogus", "", http.StatusBadRequest)

	var catalogBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogBefore); err != nil {
		t.Fatal(err)
	}

	// 3. Export duplicates audit log via POST (all physical libraries, union auto-excluded).
	dupRes := req(adminKey, http.MethodPost, "/admin/api/metadata/export-duplicates-log", `{}`, http.StatusOK)
	if ct := dupRes.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("duplicates Content-Type = %q", ct)
	}
	if cc := dupRes.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("duplicates Cache-Control = %q, want no-store", cc)
	}
	if cd := dupRes.Header().Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="mangaalpha-duplicates-`) || !strings.HasSuffix(cd, `.txt"`) {
		t.Fatalf("duplicates Content-Disposition = %q", cd)
	}
	dupText := dupRes.Body.String()
	if !strings.Contains(dupText, "Bangumi #77001") || !strings.Contains(dupText, "[物理书库甲]") || !strings.Contains(dupText, "[物理书库乙]") {
		t.Fatalf("unexpected duplicates log:\n%s", dupText)
	}
	if strings.Contains(dupText, "HTTP虚拟联合库") {
		t.Fatalf("virtual union library must not appear in duplicates log:\n%s", dupText)
	}

	// Also verify GET with short library ID + union ID resolves cleanly.
	dupGet := req(adminKey, http.MethodGet, "/admin/api/metadata/export-duplicates-log?libraryIds="+libAShort+","+unionLib.PublicID(), "", http.StatusOK)
	if dupGet.Header().Get("X-MangaAlpha-Scanned-Libraries") != "1" || dupGet.Header().Get("X-MangaAlpha-Series-Duplicate-Groups") != "0" {
		t.Fatalf("scoped GET duplicates headers unexpected: libs=%s groups=%s",
			dupGet.Header().Get("X-MangaAlpha-Scanned-Libraries"), dupGet.Header().Get("X-MangaAlpha-Series-Duplicate-Groups"))
	}

	// 4. Export ComicInfo.xml ZIP (default edited_only via POST).
	zipPost := req(adminKey, http.MethodPost, "/admin/api/metadata/export-comicinfo-zip", `{}`, http.StatusOK)
	if ct := zipPost.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("comicinfo Content-Type = %q", ct)
	}
	if cc := zipPost.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("comicinfo Cache-Control = %q, want no-store", cc)
	}
	if cd := zipPost.Header().Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="mangaalpha-comicinfo-`) || !strings.HasSuffix(cd, `.zip"`) {
		t.Fatalf("comicinfo Content-Disposition = %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipPost.Body.Bytes()), int64(zipPost.Body.Len()))
	if err != nil {
		t.Fatalf("open exported zip: %v", err)
	}
	zipEntries := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		zipEntries[f.Name] = b
	}
	var editedManifest extmeta.ComicInfoManifest
	if err := json.Unmarshal(zipEntries["manifest.json"], &editedManifest); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	if editedManifest.Scope != extmeta.ComicInfoScopeEditedOnly || editedManifest.TotalXMLFiles != 1 {
		t.Fatalf("edited_only manifest unexpected: %+v", editedManifest)
	}
	if editedManifest.Entries[0].LibraryID != libAShort || editedManifest.Entries[0].BookID != bk1Short {
		t.Fatalf("expected public short IDs in manifest entry: %+v", editedManifest.Entries[0])
	}
	parsed, err := extmeta.ParseComicInfoXML(bytes.NewReader(zipEntries[editedManifest.Entries[0].ZipPath]))
	if err != nil {
		t.Fatalf("ParseComicInfoXML round-trip: %v", err)
	}
	if parsed.Series != "手改标题 & <测试>" || !parsed.IsNSFW || parsed.AgeRating != "Adults Only 18+" {
		t.Fatalf("round-trip mismatch: %+v", parsed)
	}

	// 5. Export ComicInfo.xml ZIP with scope=all_scraped via GET (should export 3 physical books, 0 union books).
	zipGet := req(adminKey, http.MethodGet, "/admin/api/metadata/export-comicinfo-zip?scope=all_scraped", "", http.StatusOK)
	zrAll, err := zip.NewReader(bytes.NewReader(zipGet.Body.Bytes()), int64(zipGet.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var allManifest extmeta.ComicInfoManifest
	for _, f := range zrAll.File {
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			if err := json.Unmarshal(b, &allManifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if allManifest.Scope != extmeta.ComicInfoScopeAllScraped || allManifest.TotalXMLFiles != 3 {
		t.Fatalf("all_scraped GET manifest = %+v, want 3 physical XMLs", allManifest)
	}

	// 6. Verify HEAD preflights return 200 OK with download headers and empty body, and 403/400 on bad auth/scope.
	req(readerKey, http.MethodHead, "/admin/api/metadata/export-duplicates-log", "", http.StatusForbidden)
	req(readerKey, http.MethodHead, "/admin/api/metadata/export-comicinfo-zip", "", http.StatusForbidden)
	req(adminKey, http.MethodHead, "/admin/api/metadata/export-comicinfo-zip?scope=bogus", "", http.StatusBadRequest)
	dupHead := req(adminKey, http.MethodHead, "/admin/api/metadata/export-duplicates-log", "", http.StatusOK)
	if dupHead.Body.Len() != 0 || !strings.Contains(dupHead.Header().Get("Content-Disposition"), "mangaalpha-duplicates-") {
		t.Fatalf("HEAD duplicates unexpected: len=%d cd=%q", dupHead.Body.Len(), dupHead.Header().Get("Content-Disposition"))
	}
	ciHead := req(adminKey, http.MethodHead, "/admin/api/metadata/export-comicinfo-zip?scope=edited_only", "", http.StatusOK)
	if ciHead.Body.Len() != 0 || !strings.Contains(ciHead.Header().Get("Content-Disposition"), "mangaalpha-comicinfo-") {
		t.Fatalf("HEAD comicinfo unexpected: len=%d cd=%q", ciHead.Body.Len(), ciHead.Header().Get("Content-Disposition"))
	}

	// 7. Verify concurrency gate returns 429 EXPORT_IN_PROGRESS when another heavy export holds the slot.
	sem := srv.metadataExportSemaphore()
	sem <- struct{}{}
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/admin/api/metadata/export-duplicates-log", ""},
		{http.MethodHead, "/admin/api/metadata/export-duplicates-log", ""},
		{http.MethodPost, "/admin/api/metadata/export-duplicates-log", `{}`},
		{http.MethodGet, "/admin/api/metadata/export-comicinfo-zip", ""},
		{http.MethodHead, "/admin/api/metadata/export-comicinfo-zip", ""},
		{http.MethodPost, "/admin/api/metadata/export-comicinfo-zip", `{}`},
	} {
		busyRes := req(adminKey, tc.method, tc.path, tc.body, http.StatusTooManyRequests)
		if tc.method != http.MethodHead && !strings.Contains(busyRes.Body.String(), "EXPORT_IN_PROGRESS") {
			t.Fatalf("%s %s 429 body missing EXPORT_IN_PROGRESS: %s", tc.method, tc.path, busyRes.Body.String())
		}
	}
	<-sem

	// 8. Verify shelf_revision.catalog +0 and zero leftover manifest/CD temp files.
	var catalogAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogAfter); err != nil {
		t.Fatal(err)
	}
	if catalogAfter != catalogBefore {
		t.Fatalf("shelf_revision.catalog bumped from %d to %d, want +0", catalogBefore, catalogAfter)
	}
	if matches, _ := filepath.Glob(filepath.Join(srv.runtime.DataDir, "extmeta", "tmp", ".fk115-upload-part-comicinfo-*")); len(matches) != 0 {
		t.Fatalf("leftover manifest spill files: %v", matches)
	}

	// 9. Preflight error (unwritable temp dir) must return 500 JSON error, NEVER 200 OK + empty zip!
	tmpParent := filepath.Join(srv.runtime.DataDir, "extmeta")
	if err := os.RemoveAll(tmpParent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpParent, []byte("file-blocking-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	failZip := req(adminKey, http.MethodGet, "/admin/api/metadata/export-comicinfo-zip", "", http.StatusInternalServerError)
	if ct := failZip.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("preflight failure Content-Type = %q, want application/json (never application/zip)", ct)
	}
	if cd := failZip.Header().Get("Content-Disposition"); cd != "" {
		t.Fatalf("preflight failure must not set Content-Disposition, got %q", cd)
	}
	req(adminKey, http.MethodHead, "/admin/api/metadata/export-comicinfo-zip", "", http.StatusInternalServerError)
}

func TestMetadataExportLibrarySourceConcurrencyGate429(t *testing.T) {
	t.Parallel()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()

	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)

	if _, err := store.ClaimAdmin(ctx, "export-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "export admin")
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	// Occupy the unified heavy export slot and assert both library-source export endpoints fail fast with 429 EXPORT_IN_PROGRESS.
	sem := srv.metadataExportSemaphore()
	sem <- struct{}{}
	defer func() { <-sem }()

	for _, ep := range []string{
		"/admin/api/metadata/export-library-source",
		"/admin/api/metadata/convert-library-source",
	} {
		r := httptest.NewRequest(http.MethodPost, ep, strings.NewReader(`{"coverMode":"none"}`))
		r.Header.Set("X-API-Key", adminKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "EXPORT_IN_PROGRESS") {
			t.Fatalf("POST %s when busy: status=%d body=%s, want 429 EXPORT_IN_PROGRESS", ep, w.Code, w.Body.String())
		}
	}
}
