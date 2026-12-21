package httpserver

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func TestMetadataLibraryExportAndConvertHTTP(t *testing.T) {
	t.Parallel()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "export-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "export admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "export-reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "export reader")
	if err != nil {
		t.Fatal(err)
	}

	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	handler := srv.WithMetadata(manager).Handler()

	// Seed disk covers (no comic archive files exist on disk at all -> proves zero unpack).
	if err := os.MkdirAll(filepath.Join(srv.runtime.DataDir, "thumbnails", "bangumi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srv.runtime.DataDir, "thumbnails", "bangumi", "bgm_610001.jpg"), makeTestPNGBytes(t, 90, 140, 210), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srv.runtime.DataDir, "book-covers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srv.runtime.DataDir, "book-covers", "http_vol1.png"), makeTestPNGBytes(t, 210, 90, 60), 0o600); err != nil {
		t.Fatal(err)
	}

	now := "2026-07-02T08:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_http_phys','HTTP Physical','root_hp','local','/nonexistent/http_phys',1,?,?),
  ('lib_http_union','HTTP Union','union:lib_http_union','union','',1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_http_1','lib_http_phys','cid_h1','OrigDir_AuroraTale','OrigDir_AuroraTale',1,?,?,'scan1'),
  ('s_http_u','lib_http_union','union:s_http_u','UnionShadow','UnionShadow',1,?,?,'scan1');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_http_1','s_http_1','lib_http_phys','f_h1','cid_h1','[极光组] 极光物语 第01卷.cbz',256,'',1,?,?,'scan1'),
  ('b_http_u','s_http_u','lib_http_union','f_hu','union:s_http_u','Union Vol01.cbz',256,'',1,?,?,'scan1');

INSERT INTO series_metadata(series_id,title,summary,bgm_subject_id,updated_at) VALUES
  ('s_http_1','极光物语','合成 HTTP 导出测试简介',610001,?),
  ('s_http_u','联合虚影','不应导出',0,?);

INSERT INTO book_metadata(book_id,title,number,number_sort,custom_cover_path,updated_at) VALUES
  ('b_http_1','第1卷','1',1,'http_vol1.png',?);

INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
  ('admin','b_http_1','s_http_1',25,0,?);
`,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now,
		now,
		now,
		now,
	); err != nil {
		t.Fatal(err)
	}

	req := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-API-Key", key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}

	// 1. Non-admin gets 403 on both routes.
	req(readerKey, http.MethodPost, "/admin/api/metadata/export-library-source", `{}`, http.StatusForbidden)
	req(readerKey, http.MethodPost, "/admin/api/metadata/convert-library-source", `{}`, http.StatusForbidden)

	// 2. Invalid coverMode gets 400.
	req(adminKey, http.MethodPost, "/admin/api/metadata/export-library-source", `{"coverMode":"bogus"}`, http.StatusBadRequest)
	req(adminKey, http.MethodPost, "/admin/api/metadata/convert-library-source", `{"coverMode":"bogus"}`, http.StatusBadRequest)

	// 3. Export download (share mode: includeReadingProgress omitted -> false).
	dl := req(adminKey, http.MethodPost, "/admin/api/metadata/export-library-source", `{"coverMode":"all_covers"}`, http.StatusOK)
	if ct := dl.Header().Get("Content-Type"); ct != "application/vnd.sqlite3" {
		t.Fatalf("Content-Type = %q, want application/vnd.sqlite3", ct)
	}
	if cd := dl.Header().Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="mangaalpha-library-meta-`) || !strings.HasSuffix(cd, `.sqlite"`) {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if dl.Header().Get("X-MangaAlpha-Series-Count") != "1" || dl.Header().Get("X-MangaAlpha-Cover-Count") != "2" || dl.Header().Get("X-MangaAlpha-Progress-Count") != "0" {
		t.Fatalf("unexpected export count headers: series=%s cover=%s progress=%s",
			dl.Header().Get("X-MangaAlpha-Series-Count"), dl.Header().Get("X-MangaAlpha-Cover-Count"), dl.Header().Get("X-MangaAlpha-Progress-Count"))
	}

	dlPath := filepath.Join(t.TempDir(), "downloaded.sqlite")
	if err := os.WriteFile(dlPath, dl.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	dlDB, err := sql.Open("sqlite", database.SQLiteFileURI(dlPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer dlDB.Close()
	var schemaVal string
	if err := dlDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema'`).Scan(&schemaVal); err != nil || schemaVal != extmeta.SchemaMangaAlphaMetaV2 {
		t.Fatalf("downloaded schema = %q (err=%v), want %q", schemaVal, err, extmeta.SchemaMangaAlphaMetaV2)
	}
	var progTableCount int
	if err := dlDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='book_progress'`).Scan(&progTableCount); err != nil || progTableCount != 0 {
		t.Fatalf("share download should omit book_progress table, got count=%d err=%v", progTableCount, err)
	}

	// Verify temp export file was cleaned up from extmeta upload temp dir.
	if matches, _ := filepath.Glob(filepath.Join(srv.runtime.DataDir, "extmeta", ".tmp-upload-export-*.sqlite")); len(matches) != 0 {
		t.Fatalf("leftover temp export files: %v", matches)
	}

	// 4. Convert to local source with pinToTop omitted (Decision 1A default true) & includeReadingProgress=true.
	convRes := decodeMetadataFixture[extmeta.ConvertLibrarySourceResult](t, req(
		adminKey,
		http.MethodPost,
		"/admin/api/metadata/convert-library-source",
		`{"coverMode":"all_covers","includeReadingProgress":true,"sourceName":"HTTP一键源"}`,
		http.StatusCreated,
	))
	if convRes.SourceID == "" || convRes.SourceName != "HTTP一键源" || !convRes.PinnedToTop || convRes.SeriesCount != 1 || convRes.BookCount != 1 || convRes.CoverCount != 2 || convRes.ProgressCount != 1 {
		t.Fatalf("unexpected convert result: %+v", convRes)
	}

	// Verify overview immediately exposes the ready source and defaultChain starting with convRes.SourceID.
	ov := decodeMetadataFixture[struct {
		DefaultChain []string             `json:"defaultChain"`
		Sources      []extmeta.SourceView `json:"sources"`
	}](t, req(adminKey, http.MethodGet, "/admin/api/metadata/overview", "", http.StatusOK))
	if len(ov.DefaultChain) < 2 || ov.DefaultChain[0] != convRes.SourceID || ov.DefaultChain[1] != "bangumi" {
		t.Fatalf("overview defaultChain = %v, want [%s bangumi ...]", ov.DefaultChain, convRes.SourceID)
	}
	foundSrc := false
	for _, s := range ov.Sources {
		if s.ID == convRes.SourceID && s.Ready && s.Enabled && s.SchemaType == extmeta.SchemaMangaAlphaMetaV2 && s.ImportCovers {
			foundSrc = true
			break
		}
	}
	if !foundSrc {
		t.Fatalf("converted source %s not found as ready+enabled in overview: %+v", convRes.SourceID, ov.Sources)
	}

	// 5. Explicit pinToTop=false must NOT displace priority #1.
	convNoPin := decodeMetadataFixture[extmeta.ConvertLibrarySourceResult](t, req(
		adminKey,
		http.MethodPost,
		"/admin/api/metadata/convert-library-source",
		`{"coverMode":"none","pinToTop":false,"sourceName":"不置顶源"}`,
		http.StatusCreated,
	))
	if convNoPin.PinnedToTop || convNoPin.CoverCount != 0 {
		t.Fatalf("expected pinnedToTop=false and coverCount=0, got %+v", convNoPin)
	}
	defChainAfter, err := store.GetDefaultMetadataChain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(defChainAfter) == 0 || defChainAfter[0] != convRes.SourceID {
		t.Fatalf("pinToTop=false displaced priority #1! chain=%v want head=%s", defChainAfter, convRes.SourceID)
	}
}
