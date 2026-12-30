package httpserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func TestMetadataSubscribeErrorResponses(t *testing.T) {
	srv, store, bgm, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	key, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	safeClient := extmeta.NewSafeHTTPClient("", time.Second)
	t.Cleanup(safeClient.CloseIdleConnections)
	client := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/blocked":
			return safeClient.Transport.RoundTrip(r)
		case "/invalid-proxy":
			return nil, extmeta.ErrInvalidProxyURL
		case "/invalid-manifest":
			_, _ = io.WriteString(w, `{"schema":"fixture-secret"}`)
		case "/timeout":
			return nil, &net.DNSError{Err: "fixture-secret", IsTimeout: true}
		case "/deadline":
			return nil, fmt.Errorf("upstream: %w", context.DeadlineExceeded)
		case "/dns":
			return nil, &net.DNSError{Err: "fixture-secret", Name: r.URL.Hostname()}
		case "/tls":
			return nil, fmt.Errorf("tls: fixture-secret")
		case "/reset":
			return nil, fmt.Errorf("connection reset by peer: fixture-secret")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)
	handler := srv.Handler()
	for _, tc := range []struct {
		path, code, message string
		status              int
	}{
		{"/blocked", "METADATA_SSRF_BLOCKED", "配置显式代理", http.StatusBadRequest},
		{"/invalid-proxy", "INVALID_PROXY_URL", "代理 URL 无效", http.StatusBadRequest},
		{"/invalid-manifest", "INVALID_METADATA_MANIFEST", "repo.json", http.StatusBadRequest},
		{"/missing", "METADATA_UPSTREAM_FAILED", "HTTP 404", http.StatusBadGateway},
		{"/timeout", "REQUEST_TIMEOUT", "超时", http.StatusGatewayTimeout},
		{"/deadline", "REQUEST_TIMEOUT", "超时", http.StatusGatewayTimeout},
		{"/dns", "METADATA_UPSTREAM_FAILED", "DNS", http.StatusBadGateway},
		{"/tls", "METADATA_UPSTREAM_FAILED", "TLS", http.StatusBadGateway},
		{"/reset", "METADATA_UPSTREAM_FAILED", "连接中断", http.StatusBadGateway},
	} {
		t.Run(tc.path, func(t *testing.T) {
			host := "repo.example.test"
			if tc.path == "/blocked" {
				host = "198.18.0.42"
			}
			payload := fmt.Sprintf(`{"url":"http://%s%s?secret=fixture-secret"}`, host, tc.path)
			r := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/repos", strings.NewReader(payload))
			r.Header.Set("X-API-Key", key)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			body := decodeMetadataFixture[struct {
				Code    string `json:"error"`
				Message string `json:"message"`
			}](t, w)
			if w.Code != tc.status || body.Code != tc.code || !strings.Contains(body.Message, tc.message) {
				t.Errorf("HTTP %d, body %s; want HTTP %d with %s and %q", w.Code, w.Body, tc.status, tc.code, tc.message)
			}
			if strings.Contains(body.Message, host) || strings.Contains(body.Message, "fixture-secret") {
				t.Errorf("response leaked upstream information: %q", body.Message)
			}
		})
	}
}

func TestMetadataScrapeRejectsEmptyMappingSource(t *testing.T) {
	srv, store, bgm, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	key, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		_, _ = io.WriteString(w, `{"packs":[]}`)
		resp := w.Result()
		resp.Request = r
		return resp, nil
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)
	src, err := manager.AddCustomSource(ctx, database.MetadataSource{
		Name: "Community", Kind: extmeta.KindMappingPack, Enabled: true, ManifestURL: "https://upstream.example.test/index.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartSourceSync(ctx, src.ID, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		run := manager.Syncs()[0]
		if run.CompletedAt != "" {
			if run.Status != "success" {
				t.Fatalf("mapping sync = %+v", run)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("mapping sync did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	r := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/scrape", strings.NewReader("{}"))
	r.Header.Set("X-API-Key", key)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	body := decodeMetadataFixture[struct {
		Code    string `json:"error"`
		Message string `json:"message"`
	}](t, w)
	if w.Code != http.StatusBadRequest || body.Code != "NO_READY_METADATA_SOURCES" || body.Message != extmeta.ErrNoReadySources.Error() {
		t.Fatalf("scrape with empty mappings = HTTP %d, %s", w.Code, w.Body.String())
	}
}

func TestMetadataAdminRoutesBindingExportAndCovers(t *testing.T) {
	srv, store, bgm := newV27TestServer(t, "")
	ctx := context.Background()
	root := srv.runtime.DataDir
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	library := database.Library{ID: "catalog", Name: "Catalog", ProviderType: database.ProviderLocal,
		RootCID: "local:fixture", RootPath: filepath.Join(root, "fixture"), Enabled: true}
	if err := store.UpsertLibrary(ctx, library); err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "fixture-reader", Password: "FixturePassword123!", AllowedLibraryIDs: []string{library.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "fixture reader")
	if err != nil {
		t.Fatal(err)
	}
	unscoped, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "fixture-unscoped", Password: "FixturePassword123!",
	})
	if err != nil {
		t.Fatal(err)
	}
	unscopedKey, _, err := store.CreateAPIKeyForUser(ctx, unscoped.ID, "fixture reader")
	if err != nil {
		t.Fatal(err)
	}

	png := testCoverPNG(t)
	var revision atomic.Int32
	var coverCalls atomic.Int32
	client := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/good.png":
			coverCalls.Add(1)
			_, _ = w.Write(png)
		case "/blocked.png", "/other.png", "/restricted.png":
			coverCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		resp := w.Result()
		resp.Request = r
		return resp, nil
	})}
	// Serve two versions of the manifest, allowing the refresh to change market
	// description and URLs while preserving the source's local settings.
	client.Transport = metadataHTTPFixture(client.Transport, &revision)
	covers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: root, Client: client, RequestsPerSec: 100})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := extmeta.NewManager(store, bgm, covers, root, slog.New(slog.NewTextHandler(io.Discard, nil)), extmeta.ManagerOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)
	srv.thumbs.SetExternalCoverFetcher(manager.FetchCover)
	srv.thumbs.SetLocalFirstPageFetcher(func(ctx context.Context, book database.Book) ([]byte, error) {
		page, err := srv.archive.ReadPage(ctx, book, 1)
		return page.Data, err
	})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('work','catalog','fixture','Blue River','Blue River',?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(library.RootPath, "first.cbz")
	writePlainCBZForV30Test(t, archivePath)
	stat, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('first','work','catalog','first.cbz','fixture','first.cbz',?,'',1,?,?,'scan')`, stat.Size(), now, now); err != nil {
		t.Fatal(err)
	}

	call := func(method, path, key string, value any, want int) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if value != nil {
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(data)
		}
		r := httptest.NewRequest(method, path, body)
		r.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = HTTP %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	admin := func(method, path string, value any, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call(method, "/admin/api"+path, adminKey, value, want)
	}
	for _, route := range []struct{ method, path string }{
		{"GET", "/metadata/overview"}, {"POST", "/metadata/repos"}, {"POST", "/metadata/repos/repo/refresh"},
		{"DELETE", "/metadata/repos/repo"}, {"POST", "/metadata/sources"}, {"PUT", "/metadata/sources/source"},
		{"DELETE", "/metadata/sources/source"}, {"POST", "/metadata/sources/source/sync"}, {"GET", "/metadata/syncs"},
		{"PUT", "/libraries/catalog/metadata-sources"}, {"POST", "/metadata/scrape"}, {"GET", "/metadata/scrape-runs"},
		{"POST", "/metadata/scrape-runs/run/cancel"}, {"GET", "/series/work/metadata/candidates"},
		{"POST", "/series/work/metadata/bind"}, {"DELETE", "/series/work/metadata/bind"},
		{"GET", "/metadata/sources/source/entries/1/cover"}, {"POST", "/metadata/mappings/export"},
	} {
		call(route.method, "/admin/api"+route.path, readerKey, nil, http.StatusForbidden)
	}

	repo := decodeMetadataFixture[database.MetadataRepo](t, admin("POST", "/metadata/repos",
		map[string]string{"url": "https://upstream.example.test/repo.json"}, http.StatusCreated))
	sources, err := store.ListMetadataSources(ctx, "")
	if err != nil || len(sources) != 1 || sources[0].RepoID != repo.ID {
		t.Fatalf("market sources = %+v, %v", sources, err)
	}
	source := sources[0]
	sourcePath := "/metadata/sources/" + source.ID
	sqlitePath := filepath.Join(root, "fixture-source.sqlite")
	createMetadataAPIFixture(t, sqlitePath)
	admin("PUT", sourcePath, map[string]any{"localPath": sqlitePath, "tagDisplayMode": "raw"}, http.StatusOK)
	admin("POST", sourcePath+"/sync", nil, http.StatusAccepted)
	deadline := time.Now().Add(8 * time.Second)
	for {
		syncs := manager.Syncs()
		if len(syncs) > 0 && syncs[0].CompletedAt != "" {
			if syncs[0].Status != "success" {
				t.Fatalf("metadata sync = %+v", syncs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("metadata sync did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	revision.Store(1)
	admin("POST", "/metadata/repos/"+repo.ID+"/refresh", nil, http.StatusOK)
	refreshed, err := store.GetMetadataSource(ctx, source.ID)
	if err != nil || refreshed.Name != "Updated catalog" || !refreshed.Ready || refreshed.LocalPath != sqlitePath ||
		refreshed.TagDisplayMode != "raw" || refreshed.DownloadURL != "https://upstream.example.test/new.sqlite" {
		t.Fatalf("refreshed source lost configuration or state: %+v %v", refreshed, err)
	}
	chain := decodeMetadataFixture[struct {
		Sources []database.LibraryMetadataSource `json:"sources"`
	}](t, admin("PUT", "/libraries/catalog/metadata-sources", map[string]any{"sourceIds": []string{source.ID, "bangumi"}}, http.StatusOK))
	if len(chain.Sources) != 2 || chain.Sources[0].SourceID != source.ID || chain.Sources[1].SourceID != "bangumi" {
		t.Fatalf("chain = %+v", chain.Sources)
	}

	query := url.Values{"sourceId": {source.ID}, "q": {"101"}}
	result := decodeMetadataFixture[struct {
		Candidates []extmeta.Entry `json:"candidates"`
	}](t, admin("GET", "/series/work/metadata/candidates?"+query.Encode(), nil, http.StatusOK))
	if len(result.Candidates) != 1 || result.Candidates[0].EntryID != "101" {
		t.Fatalf("candidates = %+v", result.Candidates)
	}
	bind := func(entryID string) database.SeriesMetadata {
		return decodeMetadataFixture[database.SeriesMetadata](t, admin("POST", "/series/work/metadata/bind",
			map[string]string{"sourceId": source.ID, "entryId": entryID}, http.StatusOK))
	}
	if meta := bind("101"); meta.MatchOrigin != "manual" || meta.ExtEntryID != "101" {
		t.Fatalf("binding = %+v", meta)
	}
	preview := decodeMetadataFixture[extmeta.MappingExport](t, admin("POST", "/metadata/mappings/export", map[string]bool{"preview": true}, http.StatusOK))
	if preview.Count != 1 || len(preview.Sample) != 1 || preview.Sample[0].Key != "Blue River" {
		t.Fatalf("export preview = %+v", preview)
	}
	file := admin("POST", "/metadata/mappings/export", map[string]bool{"preview": false}, http.StatusOK)
	if file.Header().Get("Content-Type") != "application/x-ndjson" || !strings.Contains(file.Header().Get("Content-Disposition"), "attachment") ||
		!strings.Contains(file.Body.String(), `"targetId":"101"`) {
		t.Fatalf("mapping download: %v %s", file.Header(), file.Body)
	}
	const thumbnailPath = "/api/v1/series/work/thumbnail"
	call("GET", thumbnailPath, unscopedKey, nil, http.StatusNotFound)
	if got := coverCalls.Load(); got != 0 {
		t.Fatalf("out-of-scope thumbnail attempted external fetch: %d", got)
	}
	entryCover := admin("GET", sourcePath+"/entries/101/cover", nil, http.StatusOK)
	if entryCover.Header().Get("Cache-Control") != "private, no-store" || !bytes.Equal(png, entryCover.Body.Bytes()) {
		t.Fatalf("entry cover response: %v", entryCover.Header())
	}
	seriesThumb := call("GET", thumbnailPath, readerKey, nil, http.StatusOK)
	if seriesThumb.Header().Get("Cache-Control") != "private, no-cache" || seriesThumb.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("external series thumbnail headers: %v", seriesThumb.Header())
	}
	if cfg, fmtName, dErr := image.DecodeConfig(bytes.NewReader(seriesThumb.Body.Bytes())); dErr != nil || fmtName != "jpeg" || cfg.Width != 400 || cfg.Height != 600 {
		t.Fatalf("external series thumbnail decode: fmt=%q %dx%d err=%v", fmtName, cfg.Width, cfg.Height, dErr)
	}
	if got := coverCalls.Load(); got != 1 {
		t.Fatalf("external cover cache missed: %d requests", got)
	}
	bind("104")
	call("GET", thumbnailPath, readerKey, nil, http.StatusNotFound)
	if coverCalls.Load() != 1 {
		t.Fatal("NSFW series attempted an external fetch")
	}
	bind("102")
	admin("GET", sourcePath+"/entries/102/cover", nil, http.StatusServiceUnavailable)
	bind("103")
	fallback := call("GET", thumbnailPath, readerKey, nil, http.StatusNotFound)
	if fallback.Header().Get("Cache-Control") != "private, no-store" ||
		fallback.Header().Get("X-FK115-Cover-Status") != "missing" || coverCalls.Load() != 2 {
		t.Fatalf("thumbnail circuit should return 404 missing without opening local archive: %v, requests = %d", fallback.Header(), coverCalls.Load())
	}
	placeholder := call("GET", thumbnailPath+"?placeholder=1", readerKey, nil, http.StatusOK)
	if placeholder.Header().Get("Content-Type") != "image/png" || placeholder.Header().Get("Cache-Control") != "private, no-store" ||
		!bytes.HasPrefix(placeholder.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) || coverCalls.Load() != 2 {
		t.Fatalf("thumbnail placeholder should return 1x1 PNG without opening local archive: %v, requests = %d", placeholder.Header(), coverCalls.Load())
	}
	var indexedBooks int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM zip_indexes`).Scan(&indexedBooks); err != nil || indexedBooks != 0 {
		t.Fatalf("thumbnail fallback implicitly opened archive: zip_indexes=%d err=%v", indexedBooks, err)
	}
	clear := decodeMetadataFixture[database.SeriesMetadata](t, admin("DELETE", "/series/work/metadata/bind", nil, http.StatusOK))
	if clear.ExtEntryID != "" || clear.ExtSourceID != "" || clear.MatchOrigin != "" {
		t.Fatalf("cleared binding = %+v", clear)
	}
	if candidates, err := store.ListSeriesCoverCandidates(ctx, "work"); err != nil || len(candidates) != 0 {
		t.Fatalf("cleared cover candidates = %+v, %v", candidates, err)
	}
	admin("GET", "/metadata/overview", nil, http.StatusOK)
	admin("GET", "/metadata/syncs", nil, http.StatusOK)
	admin("GET", "/metadata/scrape-runs", nil, http.StatusOK)
	admin("DELETE", "/metadata/repos/"+repo.ID, nil, http.StatusNoContent)
	if _, err := os.Stat(sqlitePath); err != nil {
		t.Fatal("repo deletion removed local user data")
	}
}

func metadataHTTPFixture(next http.RoundTripper, revision *atomic.Int32) http.RoundTripper {
	return bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/repo.json" {
			return next.RoundTrip(r)
		}
		name, asset := "Initial catalog", "old.sqlite"
		if revision.Load() > 0 {
			name, asset = "Updated catalog", "new.sqlite"
		}
		w := httptest.NewRecorder()
		_ = json.NewEncoder(w).Encode(extmeta.RepoManifest{
			Schema: extmeta.RepoSchemaV1, Name: "Test market",
			Sources: []extmeta.RepoSource{{
				ID: "catalog", Kind: extmeta.KindOfflineSQLite, Name: name, Default: true,
				DownloadURL: "https://upstream.example.test/" + asset,
			}},
		})
		resp := w.Result()
		resp.Request = r
		return resp, nil
	})
}

func decodeMetadataFixture[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var data T
	if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func createMetadataAPIFixture(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE entries (
 id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT,
 category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER, extra_json TEXT
);
INSERT INTO entries(id,title,cover_url,is_nsfw) VALUES
 ('101','Blue River','https://upstream.example.test/good.png',0),
 ('102','Second Entry','https://upstream.example.test/blocked.png',0),
 ('103','Third Entry','https://upstream.example.test/other.png',0),
 ('104','Restricted Entry','https://upstream.example.test/restricted.png',1);
`); err != nil {
		t.Fatal(err)
	}
}

func TestExtMetaUploadStaging(t *testing.T) {
	dataDir, systemTemp := t.TempDir(), t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, systemTemp)
	}
	srv := &Server{runtime: RuntimeInfo{DataDir: dataDir}}
	tempDir := filepath.Join(dataDir, "extmeta", "tmp")

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "fixture.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	headerLen := body.Len()
	if _, err := io.WriteString(part, "upload fixture"); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("unknown", "reject the request after staging"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	payload := bytes.NewReader(body.Bytes()[headerLen:])
	checked := false
	checkStaging := metadataUploadReadFunc(func(p []byte) (int, error) {
		if !checked {
			checked = true
			entries, err := os.ReadDir(tempDir)
			if err != nil || len(entries) != 1 || !entries[0].Type().IsRegular() {
				t.Fatalf("upload staging entries = %v, err = %v", entries, err)
			}
			entries, err = os.ReadDir(systemTemp)
			if err != nil || len(entries) != 0 {
				t.Fatalf("system temporary directory entries = %v, err = %v", entries, err)
			}
		}
		return payload.Read(p)
	})
	req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/sources/upload",
		io.MultiReader(bytes.NewReader(body.Bytes()[:headerLen]), checkStaging))
	req.Header.Set("Content-Type", form.FormDataContentType())
	res := httptest.NewRecorder()
	srv.uploadMetadataSource(res, req)
	if !checked || res.Code != http.StatusBadRequest {
		t.Fatalf("checked staging = %t, status = %d, body = %s", checked, res.Code, res.Body)
	}
	if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
		t.Fatalf("staging entries after rejected upload = %v, err = %v", entries, err)
	}
}

type metadataUploadReadFunc func([]byte) (int, error)

func (f metadataUploadReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestExtMetaStartupUploadCleanup(t *testing.T) {
	dataDir := t.TempDir()
	srv := &Server{runtime: RuntimeInfo{DataDir: dataDir}}
	if err := srv.CleanupMetadataUploads(); err != nil {
		t.Fatal(err)
	}
	extDir := filepath.Join(dataDir, "extmeta")
	tempDir := filepath.Join(extDir, "tmp")
	nestedDir := filepath.Join(tempDir, ".fk115-upload-part-123")
	if err := os.MkdirAll(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tempDir, ".fk115-upload-part-456")
	protected := []string{
		filepath.Join(extDir, "managed.sqlite"),
		filepath.Join(extDir, ".fk115-upload-part-789"),
		filepath.Join(tempDir, "keep.txt"),
		filepath.Join(nestedDir, ".fk115-upload-part-999"),
	}
	for _, file := range append([]string{stale}, protected...) {
		if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.CleanupMetadataUploads(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stat of stale upload after cleanup = %v", err)
	}
	for _, file := range protected {
		if got, err := os.ReadFile(file); err != nil || string(got) != "fixture" {
			t.Fatalf("protected file %q = %q, err = %v", filepath.Base(file), got, err)
		}
	}
}

func TestExtMetaSourcesListUploadWALAndBlobCoverHTTP(t *testing.T) {
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "fixture-reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "fixture reader")
	if err != nil {
		t.Fatal(err)
	}

	covers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: srv.runtime.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := extmeta.NewManager(store, bgm, covers, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)
	handler := srv.Handler()

	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	jpgBytes := jpgBuf.Bytes()

	// Create Komga SQLite fixture file & OpenV2 gzipped fixture.
	komgaPath := filepath.Join(t.TempDir(), "komga.database.sqlite")
	kdb, err := sql.Open("sqlite", komgaPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kdb.Exec(`
CREATE TABLE SERIES (ID TEXT PRIMARY KEY, NAME TEXT, URL TEXT, ONESHOT INTEGER, DELETED INTEGER);
CREATE TABLE SERIES_METADATA (SERIES_ID TEXT PRIMARY KEY, STATUS TEXT, TITLE TEXT, TITLE_SORT TEXT, SUMMARY TEXT, READING_DIRECTION TEXT, PUBLISHER TEXT, AGE_RATING INTEGER, LANGUAGE TEXT, TOTAL_BOOK_COUNT INTEGER);
CREATE TABLE BOOK (ID TEXT PRIMARY KEY, SERIES_ID TEXT, NAME TEXT, URL TEXT, NUMBER INTEGER);
CREATE TABLE BOOK_METADATA (BOOK_ID TEXT PRIMARY KEY, TITLE TEXT, SUMMARY TEXT, NUMBER TEXT, NUMBER_SORT REAL, RELEASE_DATE TEXT, ISBN TEXT);
CREATE TABLE thumbnail_series (ID TEXT PRIMARY KEY, SERIES_ID TEXT, SELECTED INTEGER, THUMBNAIL BLOB);
INSERT INTO SERIES VALUES ('ks1','KomgaWork','/lib/KomgaWork',0,0);
INSERT INTO SERIES_METADATA VALUES ('ks1','ENDED','Komga Title','Komga Title','Summary','RIGHT_TO_LEFT','Pub',13,'ja',1);
INSERT INTO BOOK VALUES ('kb1','ks1','Vol 1','/lib/KomgaWork/v1.cbz',1);
INSERT INTO BOOK_METADATA VALUES ('kb1','Vol 1','','1',1.0,'','');
INSERT INTO thumbnail_series VALUES ('ts1','ks1',1,?);
`, jpgBytes); err != nil {
		t.Fatal(err)
	}
	_ = kdb.Close()
	komgaRaw, err := os.ReadFile(komgaPath)
	if err != nil {
		t.Fatal(err)
	}

	openPath := filepath.Join(t.TempDir(), "open.sqlite")
	odb, err := sql.Open("sqlite", openPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := odb.Exec(`
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT);
INSERT INTO meta VALUES ('schema', 'mangaalpha_meta_v2');
CREATE TABLE entries (id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT, category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER, extra_json TEXT, cover_blob BLOB);
INSERT INTO entries VALUES ('oe1','Open Entry','','[]','','[]','Manga','',9,0,1,'{}',?);
`, jpgBytes); err != nil {
		t.Fatal(err)
	}
	_ = odb.Close()
	openRaw, err := os.ReadFile(openPath)
	if err != nil {
		t.Fatal(err)
	}
	var openGZ bytes.Buffer
	gw := gzip.NewWriter(&openGZ)
	_, _ = gw.Write(openRaw)
	_ = gw.Close()

	makeUploadReq := func(key string, filename string, payload []byte, fieldsFirst bool, fields [][2]string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		if fieldsFirst {
			for _, kv := range fields {
				_ = mw.WriteField(kv[0], kv[1])
			}
		}
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if !fieldsFirst {
			for _, kv := range fields {
				_ = mw.WriteField(kv[0], kv[1])
			}
		}
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/sources/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. Non-admin blocked 403.
	if w := makeUploadReq(readerKey, "komga.sqlite", komgaRaw, true, [][2]string{{"name", "Denied"}}); w.Code != http.StatusForbidden {
		t.Fatalf("reader upload status = %d, want 403", w.Code)
	}

	// 2. Invalid SQLite magic rejected 400 and leaves no phantom source.
	if w := makeUploadReq(adminKey, "bad.sqlite", []byte("not-a-sqlite-file"), true, [][2]string{{"name", "BadUpload"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad upload status = %d, want 400: %s", w.Code, w.Body.String())
	}

	dict, err := store.UpsertMetadataSource(ctx, database.MetadataSource{
		Kind: extmeta.KindTagDictionary, Name: "Fixture dictionary", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 3. Upload raw komga.sqlite with file part BEFORE config fields -> 201 Created.
	upResp := makeUploadReq(adminKey, "komga.sqlite", komgaRaw, false, [][2]string{
		{"name", "Uploaded Komga"}, {"tagDictSourceId", dict.ID},
	})
	if upResp.Code != http.StatusCreated {
		t.Fatalf("komga upload status = %d, want 201: %s", upResp.Code, upResp.Body.String())
	}
	if entries, err := os.ReadDir(filepath.Join(srv.runtime.DataDir, "extmeta", "tmp")); err != nil || len(entries) != 0 {
		t.Fatalf("staging entries after successful upload = %v, err = %v", entries, err)
	}
	createdView := decodeMetadataFixture[extmeta.SourceView](t, upResp)
	if createdView.ID == "" || createdView.SchemaFormat != extmeta.FormatKomgaSQLite || !createdView.Ready || !createdView.ImportCovers || createdView.EntryCount != 1 {
		t.Fatalf("unexpected upload response: %+v", createdView)
	}
	if createdView.TagDictSourceID != dict.ID {
		t.Fatalf("new upload dictionary = %q, want %q", createdView.TagDictSourceID, dict.ID)
	}
	optOut := makeUploadReq(adminKey, "komga.sqlite", komgaRaw, true, [][2]string{
		{"name", "Komga without covers"}, {"importCovers", "false"},
	})
	if optOut.Code != http.StatusCreated || decodeMetadataFixture[extmeta.SourceView](t, optOut).ImportCovers {
		t.Fatalf("explicit upload opt-out was ignored: %d %s", optOut.Code, optOut.Body.String())
	}
	for _, opt := range []struct {
		value map[string]bool
		want  bool
	}{{want: true}, {value: map[string]bool{"importCovers": false}}} {
		body := map[string]any{"kind": "offline_sqlite", "name": "Komga from local path", "localPath": komgaPath}
		for key, value := range opt.value {
			body[key] = value
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/sources", bytes.NewReader(raw))
		req.Header.Set("X-API-Key", adminKey)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusCreated || decodeMetadataFixture[extmeta.SourceView](t, w).ImportCovers != opt.want {
			t.Fatalf("local path import covers want %v, got %d %s", opt.want, w.Code, w.Body.String())
		}
	}

	// 4. An administrator can preview a cover from an opted-in source.
	coverReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/sources/"+createdView.ID+"/entries/ks1/cover", nil)
	coverReq.Header.Set("X-API-Key", adminKey)
	coverW := httptest.NewRecorder()
	handler.ServeHTTP(coverW, coverReq)
	if coverW.Code != http.StatusOK || coverW.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(coverW.Body.Bytes(), jpgBytes) {
		t.Fatalf("komga blob entry cover = %d ct=%q len=%d", coverW.Code, coverW.Header().Get("Content-Type"), coverW.Body.Len())
	}

	// A valid replacement payload must not be published when any later part fails.
	before, err := store.GetMetadataSource(ctx, createdView.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeFiles := make(map[string][]byte)
	for _, filename := range []string{filepath.Join(srv.runtime.DataDir, "extmeta", before.ID+".sqlite"), before.SidecarPath} {
		content, err := os.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		beforeFiles[filename] = content
	}
	for _, malformed := range []string{"duplicate file", "damaged tail", "unknown field", "invalid option"} {
		t.Run(malformed, func(t *testing.T) {
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			if err := mw.WriteField("sourceId", before.ID); err != nil {
				t.Fatal(err)
			}
			if err := mw.WriteField("name", "Should not replace existing name"); err != nil {
				t.Fatal(err)
			}
			addFile := func() {
				t.Helper()
				part, err := mw.CreateFormFile("file", "replacement.sqlite")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write(openRaw); err != nil {
					t.Fatal(err)
				}
			}
			addFile()
			switch malformed {
			case "duplicate file":
				addFile()
			case "damaged tail":
				// Leave a valid boundary after the file, then corrupt the
				// final delimiter after the ordinary form field.
				if err := mw.WriteField("description", "replacement"); err != nil {
					t.Fatal(err)
				}
			case "unknown field":
				if err := mw.WriteField("unexpected", "invalid"); err != nil {
					t.Fatal(err)
				}
			case "invalid option":
				if err := mw.WriteField("tagDisplayMode", "invalid"); err != nil {
					t.Fatal(err)
				}
			}
			if err := mw.Close(); err != nil {
				t.Fatal(err)
			}
			if malformed == "damaged tail" {
				body.Truncate(body.Len() - 3)
				body.WriteString("!\r\n")
			}
			req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/sources/upload", &body)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("X-API-Key", adminKey)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400: %s", w.Code, w.Body.String())
			}
			if after, err := store.GetMetadataSource(ctx, before.ID); err != nil || after != before {
				t.Fatalf("rejected upload changed the source: err=%v", err)
			}
			for filename, expected := range beforeFiles {
				if got, err := os.ReadFile(filename); err != nil || !bytes.Equal(got, expected) {
					t.Fatalf("rejected upload changed %s: err=%v", filepath.Base(filename), err)
				}
			}
		})
	}

	// 5. Overwrite existing source with .sqlite.gz (mangaalpha_meta_v2) -> 200 OK.
	updResp := makeUploadReq(adminKey, "open.sqlite.gz", openGZ.Bytes(), true, [][2]string{{"sourceId", createdView.ID}})
	if updResp.Code != http.StatusOK {
		t.Fatalf("gz overwrite status = %d, want 200: %s", updResp.Code, updResp.Body.String())
	}
	updView := decodeMetadataFixture[extmeta.SourceView](t, updResp)
	if updView.SchemaFormat != extmeta.FormatOpenV2 || !updView.ImportCovers {
		t.Fatalf("expected updated schemaFormat=%q, got %+v", extmeta.FormatOpenV2, updView)
	}
	if updView.TagDictSourceID != dict.ID {
		t.Fatalf("overwrite with omitted dictionary field = %q, want %q", updView.TagDictSourceID, dict.ID)
	}
	cleared := makeUploadReq(adminKey, "open.sqlite.gz", openGZ.Bytes(), false, [][2]string{
		{"sourceId", createdView.ID}, {"tagDictSourceId", ""},
	})
	if cleared.Code != http.StatusOK {
		t.Fatalf("overwrite clearing the dictionary = %d, want 200: %s", cleared.Code, cleared.Body.String())
	}
	if view := decodeMetadataFixture[extmeta.SourceView](t, cleared); view.TagDictSourceID != "" {
		t.Fatalf("overwrite with empty dictionary field retained %q", view.TagDictSourceID)
	}
	if saved, err := store.GetMetadataSource(ctx, createdView.ID); err != nil || saved.TagDictSourceID != "" {
		t.Fatalf("persisted dictionary was not cleared: %q, err=%v", saved.TagDictSourceID, err)
	}
	openCoverReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/sources/"+createdView.ID+"/entries/oe1/cover", nil)
	openCoverReq.Header.Set("X-API-Key", adminKey)
	openCoverW := httptest.NewRecorder()
	handler.ServeHTTP(openCoverW, openCoverReq)
	if openCoverW.Code != http.StatusOK || openCoverW.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(openCoverW.Body.Bytes(), jpgBytes) {
		t.Fatalf("open-v2 blob entry cover = %d ct=%q len=%d", openCoverW.Code, openCoverW.Header().Get("Content-Type"), openCoverW.Body.Len())
	}

	// 6. LocalPath Komga source with -wal surfaces walWarning cleanly on /sources and /overview.
	if err := os.WriteFile(komgaPath+"-wal", []byte("uncheckpointed-wal-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	localSrc, err := manager.AddCustomSource(ctx, database.MetadataSource{
		Kind: extmeta.KindOfflineSQLite, Name: "Mounted Komga", LocalPath: komgaPath, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/sources", nil)
	listReq.Header.Set("X-API-Key", adminKey)
	listW := httptest.NewRecorder()
	handler.ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("GET /metadata/sources = %d", listW.Code)
	}
	listData := decodeMetadataFixture[struct {
		Sources []extmeta.SourceView `json:"sources"`
	}](t, listW)
	var sawUploaded, sawMounted bool
	for _, s := range listData.Sources {
		if s.Name == "BadUpload" {
			t.Fatalf("failed bad upload leaked phantom source: %+v", s)
		}
		if s.ID == createdView.ID {
			sawUploaded = true
			if s.SchemaFormat != extmeta.FormatOpenV2 || s.WALWarning {
				t.Fatalf("unexpected uploaded source in list: %+v", s)
			}
		}
		if s.ID == localSrc.ID {
			sawMounted = true
			if s.SchemaFormat != extmeta.FormatKomgaSQLite || !s.WALWarning || s.WALWarningBytes <= 0 || s.WALWarningMessage == "" {
				t.Fatalf("expected walWarning on mounted source: %+v", s)
			}
		}
	}
	if !sawUploaded || !sawMounted {
		t.Fatalf("missing expected sources in list: uploaded=%v mounted=%v", sawUploaded, sawMounted)
	}

	overviewReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/overview", nil)
	overviewReq.Header.Set("X-API-Key", adminKey)
	overviewW := httptest.NewRecorder()
	handler.ServeHTTP(overviewW, overviewReq)
	if overviewW.Code != http.StatusOK {
		t.Fatalf("GET /metadata/overview = %d", overviewW.Code)
	}
	overviewData := decodeMetadataFixture[struct {
		Sources []extmeta.SourceView `json:"sources"`
	}](t, overviewW)
	var overviewWALChecked bool
	for _, s := range overviewData.Sources {
		if s.ID == localSrc.ID {
			overviewWALChecked = true
			if !s.WALWarning || s.SchemaFormat != extmeta.FormatKomgaSQLite {
				t.Fatalf("overview missing walWarning/schemaFormat: %+v", s)
			}
		}
	}
	if !overviewWALChecked {
		t.Fatalf("mounted source missing from overview: %+v", overviewData.Sources)
	}
}

func TestGalleryTitleAndDictionaryAdminEndpointsAvoidArchiveIO(t *testing.T) {
	ctx := t.Context()
	srv, store, bgm := newV27TestServer(t, "")
	if _, err := store.ClaimAdmin(ctx, "gallery-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "gallery admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "gallery-reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "gallery reader")
	if err != nil {
		t.Fatal(err)
	}
	counts := new(perfArchiveCounters)
	perfCountArchiveIO(t, srv.archive, counts)
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			counts.ranges.Add(1)
		} else {
			counts.wholeGET.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(dav.Close)
	account, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "Fixture WebDAV", BaseURL: dav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "fixture-lib", Name: "Fixture library", RootCID: "fixture-root", RootPath: "/test",
		ProviderType: database.ProviderWebDAV, WebDAVAccountID: account.ID, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	const raw = "(C104) [Fixture Writer] Long English Title | 中文短标题 [Chinese]"
	fixture := filepath.Join(t.TempDir(), "gallery.sqlite")
	db, err := sql.Open("sqlite", fixture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE gallery (gid INTEGER PRIMARY KEY, token TEXT, title TEXT, title_jpn TEXT, category TEXT, thumb TEXT,
 uploader TEXT, posted INTEGER, filecount INTEGER, filesize INTEGER, expunged INTEGER, removed INTEGER, replaced INTEGER,
 rating REAL, root_gid INTEGER);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT);
CREATE TABLE gid_tid (gid INTEGER, tid INTEGER);
INSERT INTO gallery(gid,title,title_jpn,category) VALUES(101,?,'中文短标题','Non-H');
INSERT INTO tag VALUES(1,'topic:glasses');
INSERT INTO gid_tid VALUES(101,1);`, raw); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	offline := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("fixture metadata network offline")
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: offline})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	handler := srv.WithMetadata(manager).Handler()
	request := func(key, method, path, contentType string, body io.Reader, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, body)
		r.Header.Set("X-API-Key", key)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	upload := func(key, path, filename string, data []byte, fields map[string]string, want int) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for field, value := range fields {
			if err := form.WriteField(field, value); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		return request(key, http.MethodPost, path, form.FormDataContentType(), &body, want)
	}
	src := decodeMetadataFixture[extmeta.SourceView](t, upload(adminKey, "/admin/api/metadata/sources/upload", "gallery.sqlite", blob,
		map[string]string{"titleMode": "zh_clean"}, http.StatusCreated))
	if !src.Ready || src.SchemaType != extmeta.SchemaGalleryV1 || src.TitleMode != "zh_clean" || src.TagDictSourceID == "" {
		t.Fatalf("uploaded gallery: %+v", src)
	}
	base := "/admin/api/metadata/sources/" + src.ID
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('gallery-series','fixture-lib','fixture-series','Fixture series','Fixture series','now','now','fixture');
INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('fixture-book','fixture-lib','gallery-series','Fixture series/book.cbz','fixture-series','book.cbz',1024,'',1,'now','now','fixture');
INSERT INTO series_metadata(series_id,title,ext_source_id,ext_entry_id,updated_at)
VALUES('gallery-series',?,?,'101','now');`, raw, src.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/refresh-titles", "/tag-dict/sync", "/tag-dict/upload"} {
		request(readerKey, http.MethodPost, base+path, "", nil, http.StatusForbidden)
	}
	updated := decodeMetadataFixture[map[string]int](t, request(adminKey, http.MethodPost, base+"/refresh-titles", "", nil, http.StatusOK))
	if updated["updated"] != 1 {
		t.Fatalf("updated title count = %+v", updated)
	}

	var gzipData bytes.Buffer
	gz := gzip.NewWriter(&gzipData)
	if _, err := io.WriteString(gz, `{"data":[{"namespace":"topic","data":{"glasses":{"name":"眼镜"}}}]}`); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	dict := decodeMetadataFixture[extmeta.SourceView](t, upload(adminKey, base+"/tag-dict/upload", "db.text.json.gz", gzipData.Bytes(),
		nil, http.StatusOK))
	if dict.ID != src.TagDictSourceID || !dict.Ready {
		t.Fatalf("uploaded dictionary = %+v", dict)
	}
	upload(adminKey, base+"/tag-dict/upload", "db.text.json", []byte(`{"data":[]}`), nil, http.StatusBadRequest)
	candidates := decodeMetadataFixture[struct{ Candidates []extmeta.Entry }](t,
		request(adminKey, http.MethodGet, "/admin/api/series/gallery-series/metadata/candidates?sourceId="+src.ID+"&q=101",
			"", nil, http.StatusOK))
	if len(candidates.Candidates) != 1 || candidates.Candidates[0].DisplayTitle != "中文短标题" ||
		candidates.Candidates[0].Title != raw || fmt.Sprint(candidates.Candidates[0].Tags) != "[眼镜]" {
		t.Fatalf("candidate title or translated tags missing: %+v", candidates.Candidates)
	}
	request(adminKey, http.MethodPost, "/admin/api/series/gallery-series/metadata/bind", "application/json",
		strings.NewReader(fmt.Sprintf(`{"sourceId":%q,"entryId":"101"}`, src.ID)), http.StatusOK)
	const libraryURL = "/admin/api/libraries/fixture-lib"
	request(adminKey, http.MethodPut, libraryURL, "application/json", strings.NewReader(`{"enabled":false}`), http.StatusOK)
	view := decodeMetadataFixture[extmeta.SourceView](t, request(adminKey, http.MethodPut, base,
		"application/json", strings.NewReader(`{"titleMode":"en_raw"}`), http.StatusOK))
	if view.TitleMode != "en_raw" {
		t.Fatalf("saved title mode = %q", view.TitleMode)
	}
	agentSources := decodeMetadataFixture[struct{ Sources []agentMetadataSourceDTO }](t,
		request(adminKey, http.MethodGet, "/api/agent/v1/metadata/sources?kind=offline_sqlite", "", nil, http.StatusOK))
	if len(agentSources.Sources) != 1 || agentSources.Sources[0].TitleMode != "en_raw" {
		t.Fatalf("agent title mode missing: %+v", agentSources.Sources)
	}
	waitForRefresh := func(wantTitle string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for {
			pending, err := store.GalleryTitlePolicies(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var title string
			if err := store.DB().QueryRowContext(ctx, "SELECT title FROM series_metadata WHERE series_id='gallery-series'").Scan(&title); err != nil {
				t.Fatal(err)
			}
			if len(pending) == 0 && title == wantTitle {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("series title = %q, want %q, pending policies = %d", title, wantTitle, len(pending))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitForRefresh("中文短标题")
	request(adminKey, http.MethodPut, libraryURL, "application/json", strings.NewReader(`{"enabled":true}`), http.StatusOK)
	waitForRefresh(raw)
	if got := counts.snapshot(); got != (perfArchiveIO{}) {
		t.Fatalf("title/dictionary APIs opened an archive: %+v", got)
	}
	t.Log("Gallery refresh, search and binding: Open=0 ReadAt=0 Range=0")
}

func TestExtMetaRefreshGalleryAuthorsEndpointAndIsolation(t *testing.T) {
	srv, store, bgm, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "fixture-reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "fixture reader")
	if err != nil {
		t.Fatal(err)
	}
	counts := new(perfArchiveCounters)
	perfCountArchiveIO(t, srv.archive, counts)
	if _, err := store.DB().Exec(`INSERT INTO libraries(id,name,provider_type,root_cid,enabled,created_at,updated_at) VALUES('fixture-lib','Fixture Lib','local_fs','/fixture',1,'now','now')`); err != nil {
		t.Fatal(err)
	}

	// Build a minimal gallery_v1 fixture database with dict-matched and title_jpn-fallback entries.
	galleryFile := filepath.Join(t.TempDir(), "gallery.sqlite")
	db, err := sql.Open("sqlite", galleryFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE gallery (gid INTEGER PRIMARY KEY, token TEXT, title TEXT, title_jpn TEXT, category TEXT, thumb TEXT,
 uploader TEXT, posted INTEGER, filecount INTEGER, filesize INTEGER, expunged INTEGER, removed INTEGER, replaced INTEGER,
 rating REAL, root_gid INTEGER);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT);
CREATE TABLE gid_tid (gid INTEGER, tid INTEGER);
INSERT INTO gallery(gid,title,title_jpn,category) VALUES
  (301,'[Seikuusha (Hoshino Akari)] Dict Work','[別社] 辞書作品','Non-H'),
  (302,'(C104) [Unlisted Circle (Unlisted Artist)] Tabiji','(C104) [晴空社 (星野あかり)] 旅路 [DL版]','Non-H');
INSERT INTO tag VALUES
  (1,'artist:hoshino akari'),
  (2,'group:seikuusha'),
  (3,'artist:unlisted artist'),
  (4,'group:unlisted circle');
INSERT INTO gid_tid VALUES (301,1),(301,2),(302,3),(302,4);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	galleryBlob, err := os.ReadFile(galleryFile)
	if err != nil {
		t.Fatal(err)
	}

	// Build a non-gallery mangaalpha_meta_v1 database to assert 400 rejection.
	metaFile := filepath.Join(t.TempDir(), "meta.sqlite")
	mdb, err := sql.Open("sqlite", metaFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mdb.Exec(`
CREATE TABLE entries (id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT, category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER);
INSERT INTO entries(id,title,title_alt,authors,summary,tags,category,cover_url,rating,is_nsfw,updated_at) VALUES('m1','Meta Work','','[]','','[]','Manga','',0,0,0);`); err != nil {
		t.Fatal(err)
	}
	if err := mdb.Close(); err != nil {
		t.Fatal(err)
	}
	metaBlob, err := os.ReadFile(metaFile)
	if err != nil {
		t.Fatal(err)
	}

	offline := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("fixture metadata network offline")
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: offline})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	handler := srv.WithMetadata(manager).Handler()

	request := func(key, method, path, contentType string, body io.Reader, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, body)
		if key != "" {
			r.Header.Set("X-API-Key", key)
		}
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	upload := func(key, path, filename string, data []byte, fields map[string]string, want int) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for field, value := range fields {
			if err := form.WriteField(field, value); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		return request(key, http.MethodPost, path, form.FormDataContentType(), &body, want)
	}

	src := decodeMetadataFixture[extmeta.SourceView](t, upload(adminKey, "/admin/api/metadata/sources/upload", "gallery.sqlite", galleryBlob,
		map[string]string{"titleMode": "zh_clean"}, http.StatusCreated))
	nonGal := decodeMetadataFixture[extmeta.SourceView](t, upload(adminKey, "/admin/api/metadata/sources/upload", "meta.sqlite", metaBlob,
		nil, http.StatusCreated))
	base := "/admin/api/metadata/sources/" + src.ID

	// Upload EhTagTranslation dictionary containing Markdown & HTML wrappers.
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := io.WriteString(gz, `{"data":[{"namespace":"artist","data":{"hoshino akari":{"name":"[星野あかり](https://example.test/u/1)"}}},{"namespace":"group","data":{"seikuusha":{"name":"<span>晴空社</span> (社团)"}}}]}`); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	upload(adminKey, base+"/tag-dict/upload", "db.text.json.gz", gzBuf.Bytes(), nil, http.StatusOK)

	// Seed 4 sentinels: A (Bangumi), B (authors_lock=1), C (manual), D (dict), E (title_jpn).
	seedSQL := `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES
  ('s-bgm','fixture-lib','c-bgm','Bgm Work','Bgm Work','now','now','scan1'),
  ('s-lock','fixture-lib','c-lock','Lock Work','Lock Work','now','now','scan1'),
  ('s-manual','fixture-lib','c-manual','Manual Work','Manual Work','now','now','scan1'),
  ('s-dict','fixture-lib','c-dict','Dict Work','Dict Work','now','now','scan1'),
  ('s-jpn','fixture-lib','c-jpn','Jpn Work','Jpn Work','now','now','scan1');
INSERT INTO series_metadata(series_id,bgm_subject_id,ext_source_id,ext_entry_id,match_origin,title,authors_json,authors_lock,updated_at) VALUES
  ('s-bgm',900101,?1,'301','auto','Bgm Work','[{"name":"Bangumi 原作者","role":"writer"}]',0,'2026-01-01T00:00:00Z'),
  ('s-lock',NULL,?1,'301','auto','Lock Work','[{"name":"锁定作者","role":"writer"}]',1,'2026-01-01T00:00:00Z'),
  ('s-manual',NULL,?1,'301','manual','Manual Work','[{"name":"手动作者","role":"writer"}]',0,'2026-01-01T00:00:00Z'),
  ('s-dict',NULL,?1,'301','auto','Dict Work','[{"name":"hoshino akari","role":"writer"},{"name":"seikuusha","role":"writer"}]',0,'2026-01-01T00:00:00Z'),
  ('s-jpn',NULL,?1,'302','auto','Jpn Work','[{"name":"unlisted artist","role":"writer"},{"name":"unlisted circle","role":"writer"}]',0,'2026-01-01T00:00:00Z');
INSERT INTO series_authors(series_id,name,role) VALUES
  ('s-bgm','Bangumi 原作者','writer'),
  ('s-lock','锁定作者','writer'),
  ('s-manual','手动作者','writer'),
  ('s-dict','hoshino akari','writer'),
  ('s-dict','seikuusha','writer'),
  ('s-jpn','unlisted artist','writer'),
  ('s-jpn','unlisted circle','writer');
INSERT INTO series_source_bindings(series_id,source_id,entry_id,match_origin,confidence,source_generation,updated_at) VALUES
  ('s-bgm',?1,'301','auto',1,'','2026-01-01T00:00:00Z'),
  ('s-lock',?1,'301','auto',1,'','2026-01-01T00:00:00Z'),
  ('s-manual',?1,'301','manual',1,'','2026-01-01T00:00:00Z'),
  ('s-dict',?1,'301','auto',1,'','2026-01-01T00:00:00Z'),
  ('s-jpn',?1,'302','auto',1,'','2026-01-01T00:00:00Z');`
	if _, err := store.DB().Exec(seedSQL, src.ID); err != nil {
		t.Fatal(err)
	}

	// 1. RBAC: non-admin user must get 403.
	request(readerKey, http.MethodPost, base+"/refresh-authors", "application/json", strings.NewReader(`{}`), http.StatusForbidden)

	// 2. CSRF: cross-origin session POST must get 403.
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"fixture-owner","password":"FixturePassword123!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || len(loginRec.Result().Cookies()) == 0 {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body)
	}
	csrfReq := httptest.NewRequest(http.MethodPost, base+"/refresh-authors", strings.NewReader(`{}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Origin", "https://evil.example.test")
	for _, c := range loginRec.Result().Cookies() {
		csrfReq.AddCookie(c)
	}
	csrfRec := httptest.NewRecorder()
	handler.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /refresh-authors = %d, want 403: %s", csrfRec.Code, csrfRec.Body)
	}

	// 3. Invalid / non-gallery / missing source errors.
	request(adminKey, http.MethodPost, "/admin/api/metadata/sources/"+nonGal.ID+"/refresh-authors", "application/json", strings.NewReader(`{}`), http.StatusBadRequest)
	request(adminKey, http.MethodPost, "/admin/api/metadata/sources/missing-id/refresh-authors", "application/json", strings.NewReader(`{}`), http.StatusNotFound)

	// 4. Dry-run returns accurate counts without mutating DB.
	dryRes := decodeMetadataFixture[extmeta.GalleryAuthorRefreshResult](t,
		request(adminKey, http.MethodPost, base+"/refresh-authors", "application/json", strings.NewReader(`{"dryRun":true}`), http.StatusOK))
	if !dryRes.DryRun || dryRes.Scanned != 5 || dryRes.Updated != 2 || dryRes.SkippedBangumi != 1 || dryRes.SkippedLockedOrManual != 2 {
		t.Fatalf("dryRun response = %+v", dryRes)
	}

	// 5. Real execution updates only s-dict and s-jpn; Bangumi/locked/manual stay 100% untouched.
	execRes := decodeMetadataFixture[extmeta.GalleryAuthorRefreshResult](t,
		request(adminKey, http.MethodPost, base+"/refresh-authors", "application/json", strings.NewReader(`{}`), http.StatusOK))
	if execRes.DryRun || execRes.Scanned != 5 || execRes.Updated != 2 || execRes.SkippedBangumi != 1 || execRes.SkippedLockedOrManual != 2 {
		t.Fatalf("execute response = %+v", execRes)
	}

	for _, protected := range []struct {
		id, wantAuthors string
	}{
		{"s-bgm", `[{"name":"Bangumi 原作者","role":"writer"}]`},
		{"s-lock", `[{"name":"锁定作者","role":"writer"}]`},
		{"s-manual", `[{"name":"手动作者","role":"writer"}]`},
	} {
		var gotAuthors, gotUpdatedAt string
		if err := store.DB().QueryRow(`SELECT authors_json, updated_at FROM series_metadata WHERE series_id=?`, protected.id).Scan(&gotAuthors, &gotUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if gotAuthors != protected.wantAuthors || gotUpdatedAt != "2026-01-01T00:00:00Z" {
			t.Errorf("protected %s mutated: authors=%s updated_at=%s", protected.id, gotAuthors, gotUpdatedAt)
		}
	}

	// 6. Verify /api/v2/authors reflects updated Japanese names and no orphan romaji.
	authorsResp := decodeMetadataFixture[struct {
		Content []struct {
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"content"`
	}](t, request(adminKey, http.MethodGet, "/api/v2/authors?unpaged=true", "", nil, http.StatusOK))
	names := make(map[string]bool, len(authorsResp.Content))
	for _, a := range authorsResp.Content {
		names[a.Name] = true
	}
	for _, want := range []string{"星野あかり", "晴空社", "Bangumi 原作者", "锁定作者", "手动作者"} {
		if !names[want] {
			t.Errorf("/api/v2/authors missing %q: %+v", want, names)
		}
	}
	for _, stale := range []string{"hoshino akari", "seikuusha", "unlisted artist", "unlisted circle"} {
		if names[stale] {
			t.Errorf("/api/v2/authors still has stale romaji %q: %+v", stale, names)
		}
	}

	if got := counts.snapshot(); got != (perfArchiveIO{}) {
		t.Fatalf("refresh-authors API opened an archive: %+v", got)
	}
}
