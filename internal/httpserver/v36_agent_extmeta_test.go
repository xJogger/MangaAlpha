package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

type v36AgentExtMetaEnv struct {
	srv       *Server
	store     *database.Store
	manager   *extmeta.Manager
	handler   http.Handler
	adminKey  string
	readerKey string
	dataDir   string
	openSrc   database.MetadataSource
	komgaSrc  database.MetadataSource
	dictSrc   database.MetadataSource
	openPath  string
	komgaPath string
}

func setupV36AgentExtMetaEnv(t *testing.T, transport http.RoundTripper) *v36AgentExtMetaEnv {
	t.Helper()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "fixture-agent-admin")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "fixture-reader", Password: "FixturePassword123!", AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "fixture-reader-key")
	if err != nil {
		t.Fatal(err)
	}

	opts := extmeta.ManagerOptions{}
	if transport != nil {
		opts.HTTPClient = &http.Client{Transport: transport}
	}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, slog.New(slog.NewTextHandler(io.Discard, nil)), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	store.SetImportedCoverCleanup(manager.RemoveUnusedImportedCovers)
	srv.WithMetadata(manager)

	secretDir := filepath.Join(t.TempDir(), "secret-host-fs-marker")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}

	openPath := filepath.Join(secretDir, "open-meta-fixture.sqlite")
	createV36OpenMetaFixture(t, openPath)

	komgaPath := filepath.Join(secretDir, "komga-fixture.sqlite")
	createV36KomgaMetaFixture(t, komgaPath)

	openSrc, err := manager.AddConfiguredSource(ctx, database.MetadataSource{
		Kind:          extmeta.KindOfflineSQLite,
		Name:          "Open Catalog Fixture",
		Description:   "Sanitized open catalog",
		LocalPath:     openPath,
		DownloadURL:   "https://upstream.example.test/open.sqlite.zst?token=secret-upstream-token",
		ManifestURL:   "https://upstream.example.test/manifest.json?key=secret-upstream-token",
		ReleaseAPIURL: "https://api.example.test/releases/latest?access_token=secret-upstream-token",
		OnlineAPIURL:  "https://online.example.test/search?api_key=secret-upstream-token",
		OnlineEnabled: true,
		Enabled:       true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	komgaSrc, err := manager.AddConfiguredSource(ctx, database.MetadataSource{
		Kind:      extmeta.KindOfflineSQLite,
		Name:      "Komga Catalog Fixture",
		LocalPath: komgaPath,
		Enabled:   true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dictSrc, err := store.UpsertMetadataSource(ctx, database.MetadataSource{
		Kind:        extmeta.KindTagDictionary,
		Name:        "Fixture Tag Dictionary",
		DownloadURL: "https://upstream.example.test/tags.json.gz?token=secret-upstream-token",
		Enabled:     true,
		Ready:       true,
		EntryCount:  42,
		LastError:   "failed reading /var/private/secret-error-path/dict.json",
	})
	if err != nil {
		t.Fatal(err)
	}

	syncAndWait := func(sourceID string) {
		t.Helper()
		run, err := manager.StartSourceSync(ctx, sourceID, true)
		if err != nil {
			t.Fatalf("start sync %s: %v", sourceID, err)
		}
		deadline := time.Now().Add(8 * time.Second)
		for {
			for _, cur := range manager.Syncs() {
				if cur.ID == run.ID && cur.CompletedAt != "" {
					if cur.Status != "success" {
						t.Fatalf("sync %s failed: %+v", sourceID, cur)
					}
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("sync %s timed out", sourceID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	syncAndWait(openSrc.ID)
	syncAndWait(komgaSrc.ID)

	openSrc, err = store.GetMetadataSource(ctx, openSrc.ID)
	if err != nil {
		t.Fatal(err)
	}
	komgaSrc, err = store.GetMetadataSource(ctx, komgaSrc.ID)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, lib := range []database.Library{
		{ID: "lib_visible", Name: "Visible Shelf", ProviderType: database.ProviderLocal, RootCID: "local:vis", RootPath: filepath.Join(secretDir, "lib-visible"), Enabled: true},
		{ID: "lib_default", Name: "Default Chain Shelf", ProviderType: database.ProviderLocal, RootCID: "local:def", RootPath: filepath.Join(secretDir, "lib-default"), Enabled: true},
		{ID: "lib_hidden", Name: "Hidden Shelf", ProviderType: database.ProviderLocal, RootCID: "local:hid", RootPath: filepath.Join(secretDir, "lib-hidden"), Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := manager.SetLibrarySources(ctx, "lib_visible", []string{openSrc.ID, komgaSrc.ID, extmeta.TargetSourceBangumi}); err != nil {
		t.Fatal(err)
	}

	insertSeries := func(id, libID, name string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan1')`, id, libID, "cid_"+id, name, name, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertSeries("s_river", "lib_visible", "Blue River")
	insertSeries("s_star", "lib_visible", "Starlight Tale")
	insertSeries("s_unmatched", "lib_visible", "Totally Unmatched Mystery Title")
	insertSeries("s_hidden", "lib_hidden", "Hidden Secret Comic")

	for _, bk := range []struct {
		id, seriesID, libID, name string
		sort                      float64
	}{
		{"b_river_1", "s_river", "lib_visible", "Blue River Vol.01.cbz", 1},
		{"b_river_2", "s_river", "lib_visible", "Blue River Vol.02.cbz", 2},
		{"b_river_3", "s_river", "lib_visible", "Blue River Vol.03.cbz", 3},
		{"b_star_1", "s_star", "lib_visible", "Starlight Tale Vol.01.cbz", 1},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,128,'',?,?,?,'scan1')`,
			bk.id, bk.seriesID, bk.libID, bk.name, "cid_"+bk.seriesID, bk.name, bk.sort, now, now); err != nil {
			t.Fatal(err)
		}
	}

	return &v36AgentExtMetaEnv{
		srv:       srv,
		store:     store,
		manager:   manager,
		handler:   srv.Handler(),
		adminKey:  adminKey,
		readerKey: readerKey,
		dataDir:   srv.runtime.DataDir,
		openSrc:   openSrc,
		komgaSrc:  komgaSrc,
		dictSrc:   dictSrc,
		openPath:  openPath,
		komgaPath: komgaPath,
	}
}

func (e *v36AgentExtMetaEnv) call(t *testing.T, method, path, apiKey string, useBearer bool, payload any, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		if useBearer {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		} else {
			req.Header.Set("X-API-Key", apiKey)
		}
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if wantStatus > 0 && rec.Code != wantStatus {
		t.Fatalf("%s %s = HTTP %d, want %d; body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	return rec
}

func createV36OpenMetaFixture(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	linksJSON := `[
		{"label":"Official","url":"https://manga.example.org/series/101"},
		{"label":"CredLeak","url":"https://user:secret-cred-pass@manga.example.org/private"},
		{"label":"PrivateIP","url":"http://10.9.8.7:8080/internal"},
		{"label":"TokenQuery","url":"https://manga.example.org/item?token=secret-query-tok"},
		{"label":"GalleryTok","url":"https://gallery.example.org/g/999/secret123/"},
		{"label":"LocalhostDot","url":"http://localhost.:8080/admin"},
		{"label":"LocalDomainDot","url":"https://nas.local./secret"}
	]`
	extraJSON := `{"token":"secret-gallery-token","source_url":"https://gallery.example.org/g/999/secret123/","db_path":"/srv/secret-extra-path/db.sqlite"}`
	if _, err := db.Exec(`
CREATE TABLE entries (
 id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT,
 category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER, extra_json TEXT,
 status TEXT, publisher TEXT, links_json TEXT
);
INSERT INTO entries(id,title,title_alt,authors,summary,tags,category,cover_url,rating,is_nsfw,updated_at,extra_json,status,publisher,links_json) VALUES
 ('101','Blue River','青い川','["Alice Writer"]','Calm river tale','["slice_of_life","water"]','Manga','https://img.example.org/secret-cover-tok/101.jpg',8.5,0,1700000000,?,'ONGOING','River Press',?),
 ('102','Starlight Tale','星光物語','["Bob Artist"]','Space fantasy','["sci_fi"]','Manga','https://img.example.org/secret-cover-tok/102.jpg',9.0,0,1700000100,'{}','ENDED','Star Press','[]'),
 ('103','Restricted Entry','','["Anon"]','Adult sample','["adult"]','Doujinshi','https://img.example.org/secret-cover-tok/103.jpg',7.2,1,1700000200,'{}','ENDED','','[]');
`, extraJSON, linksJSON); err != nil {
		t.Fatal(err)
	}
}

func createV36KomgaMetaFixture(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE SERIES (ID TEXT PRIMARY KEY, NAME TEXT, URL TEXT, ONESHOT INTEGER, DELETED INTEGER);
CREATE TABLE SERIES_METADATA (SERIES_ID TEXT PRIMARY KEY, STATUS TEXT, TITLE TEXT, TITLE_SORT TEXT, SUMMARY TEXT, READING_DIRECTION TEXT, PUBLISHER TEXT, AGE_RATING INTEGER, LANGUAGE TEXT, TOTAL_BOOK_COUNT INTEGER);
CREATE TABLE SERIES_METADATA_GENRE (SERIES_ID TEXT, GENRE TEXT);
CREATE TABLE BOOK (ID TEXT PRIMARY KEY, SERIES_ID TEXT, NAME TEXT, URL TEXT, NUMBER INTEGER);
CREATE TABLE BOOK_METADATA (BOOK_ID TEXT PRIMARY KEY, TITLE TEXT, SUMMARY TEXT, NUMBER TEXT, NUMBER_SORT REAL, RELEASE_DATE TEXT, ISBN TEXT);
INSERT INTO SERIES VALUES ('ks1','Blue River','/srv/private-komga-host/SecretSeries',0,0);
INSERT INTO SERIES_METADATA VALUES ('ks1','ENDED','Blue River (Komga)','Blue River','Komga summary','RIGHT_TO_LEFT','Komga Pub',13,'ja',3);
INSERT INTO SERIES_METADATA_GENRE VALUES ('ks1','Adventure');
INSERT INTO BOOK VALUES ('kb1','ks1','Blue River Vol.01','/srv/private-komga-host/SecretSeries/v1.cbz',1);
INSERT INTO BOOK_METADATA VALUES ('kb1','Vol 1 Title','Vol 1 Sum','1',1.0,'2024-01-01','978-0000000001');
`); err != nil {
		t.Fatal(err)
	}
}

func TestV36AgentExtMetaAuthAndReadOnlyBoundary(t *testing.T) {
	t.Parallel()
	env := setupV36AgentExtMetaEnv(t, nil)

	routes := []struct {
		method, path string
		payload      any
	}{
		{http.MethodGet, "/api/agent/v1/metadata/sources", nil},
		{http.MethodGet, "/api/agent/v1/libraries/lib_visible/metadata-sources", nil},
		{http.MethodGet, "/api/agent/v1/series/s_river/metadata/candidates?sourceId=" + env.openSrc.ID, nil},
		{http.MethodGet, "/api/agent/v1/series/s_river/metadata/bindings", nil},
		{http.MethodPut, "/api/agent/v1/series/s_river/metadata/binding", map[string]string{"sourceId": env.openSrc.ID, "entryId": "101"}},
		{http.MethodDelete, "/api/agent/v1/series/s_river/metadata/binding", nil},
		{http.MethodPost, "/api/agent/v1/metadata/scrape", map[string]any{"libraryId": "lib_visible"}},
		{http.MethodGet, "/api/agent/v1/metadata/scrape-runs", nil},
		{http.MethodGet, "/api/agent/v1/metadata/scrape-runs/ext_missing", nil},
		{http.MethodPost, "/api/agent/v1/jobs/metadata/ext_missing/cancel", nil},
	}

	// Unauthenticated -> 401; non-admin reader API key -> 403.
	for _, rt := range routes {
		env.call(t, rt.method, rt.path, "", false, rt.payload, http.StatusUnauthorized)
		env.call(t, rt.method, rt.path, env.readerKey, true, rt.payload, http.StatusForbidden)
	}

	// Admin Bearer & X-API-Key both work on read routes.
	env.call(t, http.MethodGet, "/api/agent/v1/metadata/sources", env.adminKey, true, nil, http.StatusOK)
	env.call(t, http.MethodGet, "/api/agent/v1/libraries/lib_visible/metadata-sources", env.adminKey, false, nil, http.StatusOK)

	// Read-only boundary: source CRUD and library chain write routes MUST NOT be exposed on Agent API.
	for _, forbidden := range []struct {
		method, path string
	}{
		{http.MethodPost, "/api/agent/v1/metadata/sources"},
		{http.MethodPut, "/api/agent/v1/metadata/sources/" + env.openSrc.ID},
		{http.MethodDelete, "/api/agent/v1/metadata/sources/" + env.openSrc.ID},
		{http.MethodPost, "/api/agent/v1/metadata/sources/" + env.openSrc.ID + "/sync"},
		{http.MethodPut, "/api/agent/v1/libraries/lib_visible/metadata-sources"},
	} {
		rec := env.call(t, forbidden.method, forbidden.path, env.adminKey, true, map[string]any{"sourceIds": []string{"bangumi"}}, 0)
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Fatalf("read-only violation: %s %s returned HTTP %d: %s", forbidden.method, forbidden.path, rec.Code, rec.Body.String())
		}
	}
}

func TestV36AgentExtMetaSourcesChainAndCandidateSanitization(t *testing.T) {
	t.Parallel()
	env := setupV36AgentExtMetaEnv(t, nil)

	// 1. GET /api/agent/v1/metadata/sources (all + kind filter + strict redaction)
	allRec := env.call(t, http.MethodGet, "/api/agent/v1/metadata/sources", env.adminKey, true, nil, http.StatusOK)
	rawAll := allRec.Body.String()
	for _, forbidden := range []string{
		env.openPath,
		env.komgaPath,
		"secret-host-fs-marker",
		"secret-upstream-token",
		"secret-error-path",
		`"localPath"`,
		`"sidecarPath"`,
		`"dbPath"`,
		`"downloadUrl"`,
		`"manifestUrl"`,
		`"releaseApiUrl"`,
		`"onlineApiUrl"`,
	} {
		if strings.Contains(rawAll, forbidden) {
			t.Fatalf("metadata/sources leaked %q in response: %s", forbidden, rawAll)
		}
	}

	var sourcesBody struct {
		Sources        []agentMetadataSourceDTO `json:"sources"`
		BuiltinBangumi agentMetadataSourceDTO   `json:"builtinBangumi"`
	}
	if err := json.Unmarshal(allRec.Body.Bytes(), &sourcesBody); err != nil {
		t.Fatal(err)
	}
	if len(sourcesBody.Sources) != 3 {
		t.Fatalf("expected 3 metadata sources, got %d: %+v", len(sourcesBody.Sources), sourcesBody.Sources)
	}
	if sourcesBody.BuiltinBangumi.ID != extmeta.TargetSourceBangumi || !sourcesBody.BuiltinBangumi.Builtin {
		t.Fatalf("unexpected builtinBangumi: %+v", sourcesBody.BuiltinBangumi)
	}
	var foundOpen, foundDict bool
	for _, src := range sourcesBody.Sources {
		if src.ID == env.openSrc.ID {
			foundOpen = true
			if !src.Enabled || !src.Ready || src.EntryCount != 3 || src.Version == "" {
				t.Fatalf("unexpected open source DTO: %+v", src)
			}
		}
		if src.ID == env.dictSrc.ID {
			foundDict = true
			if !src.HasError || src.EntryCount != 42 {
				t.Fatalf("unexpected dict source DTO: %+v", src)
			}
		}
	}
	if !foundOpen || !foundDict {
		t.Fatalf("expected open and dict sources in response: %+v", sourcesBody.Sources)
	}

	// Kind filter
	filteredRec := env.call(t, http.MethodGet, "/api/agent/v1/metadata/sources?kind=offline_sqlite", env.adminKey, true, nil, http.StatusOK)
	var filteredBody struct {
		Sources []agentMetadataSourceDTO `json:"sources"`
	}
	if err := json.Unmarshal(filteredRec.Body.Bytes(), &filteredBody); err != nil {
		t.Fatal(err)
	}
	if len(filteredBody.Sources) != 2 {
		t.Fatalf("expected 2 offline_sqlite sources, got %d", len(filteredBody.Sources))
	}
	for _, src := range filteredBody.Sources {
		if src.Kind != extmeta.KindOfflineSQLite {
			t.Fatalf("kind filter leaked source kind %q", src.Kind)
		}
	}

	// 2. GET /api/agent/v1/libraries/{libraryID}/metadata-sources
	visChainRec := env.call(t, http.MethodGet, "/api/agent/v1/libraries/lib_visible/metadata-sources", env.adminKey, true, nil, http.StatusOK)
	if strings.Contains(visChainRec.Body.String(), "secret-host-fs-marker") {
		t.Fatalf("library metadata-sources leaked filesystem path: %s", visChainRec.Body.String())
	}
	var visChain struct {
		LibraryID      string                          `json:"libraryId"`
		Enabled        bool                            `json:"enabled"`
		Hidden         bool                            `json:"hidden"`
		IsDefault      bool                            `json:"isDefault"`
		HasReadySource bool                            `json:"hasReadySource"`
		Sources        []agentLibraryMetadataSourceDTO `json:"sources"`
	}
	if err := json.Unmarshal(visChainRec.Body.Bytes(), &visChain); err != nil {
		t.Fatal(err)
	}
	visLibPub, err := env.store.PublicLibraryID(t.Context(), "lib_visible")
	if err != nil {
		t.Fatal(err)
	}
	if visChain.LibraryID != visLibPub || !visChain.Enabled || visChain.Hidden || visChain.IsDefault || !visChain.HasReadySource {
		t.Fatalf("unexpected visible library chain: %+v", visChain)
	}
	if len(visChain.Sources) != 3 ||
		visChain.Sources[0].SourceID != env.openSrc.ID || !visChain.Sources[0].Ready || visChain.Sources[0].Priority != 1 ||
		visChain.Sources[1].SourceID != env.komgaSrc.ID || !visChain.Sources[1].Ready || visChain.Sources[1].Priority != 2 ||
		visChain.Sources[2].SourceID != extmeta.TargetSourceBangumi || visChain.Sources[2].Priority != 3 {
		t.Fatalf("unexpected chain ordering/readiness: %+v", visChain.Sources)
	}

	// Default library falls back to built-in bangumi.
	defChainRec := env.call(t, http.MethodGet, "/api/agent/v1/libraries/lib_default/metadata-sources", env.adminKey, true, nil, http.StatusOK)
	var defChain struct {
		IsDefault bool                            `json:"isDefault"`
		Sources   []agentLibraryMetadataSourceDTO `json:"sources"`
	}
	if err := json.Unmarshal(defChainRec.Body.Bytes(), &defChain); err != nil {
		t.Fatal(err)
	}
	if !defChain.IsDefault || len(defChain.Sources) != 1 || defChain.Sources[0].SourceID != extmeta.TargetSourceBangumi {
		t.Fatalf("unexpected default chain: %+v", defChain)
	}

	// Hidden library rule matches GET /api/agent/v1/libraries (included by default, 404 when include_hidden=false).
	hidChainRec := env.call(t, http.MethodGet, "/api/agent/v1/libraries/lib_hidden/metadata-sources", env.adminKey, true, nil, http.StatusOK)
	var hidChain struct {
		Enabled bool `json:"enabled"`
		Hidden  bool `json:"hidden"`
	}
	if err := json.Unmarshal(hidChainRec.Body.Bytes(), &hidChain); err != nil {
		t.Fatal(err)
	}
	if hidChain.Enabled || !hidChain.Hidden {
		t.Fatalf("expected hidden library flags, got %+v", hidChain)
	}
	env.call(t, http.MethodGet, "/api/agent/v1/libraries/lib_hidden/metadata-sources?include_hidden=false", env.adminKey, true, nil, http.StatusNotFound)
	env.call(t, http.MethodGet, "/api/agent/v1/libraries/does_not_exist/metadata-sources", env.adminKey, true, nil, http.StatusNotFound)

	// 3. GET /api/agent/v1/series/{seriesID}/metadata/candidates (open sqlite + komga sqlite sanitization)
	qOpen := url.Values{"sourceId": {env.openSrc.ID}, "q": {"Blue River"}}
	openCandRec := env.call(t, http.MethodGet, "/api/agent/v1/series/s_river/metadata/candidates?"+qOpen.Encode(), env.adminKey, true, nil, http.StatusOK)
	rawOpenCand := openCandRec.Body.String()
	for _, leak := range []string{
		"secret-gallery-token",
		"secret-cover-tok",
		"secret-cred-pass",
		"10.9.8.7",
		"secret-query-tok",
		"/g/999/secret123/",
		"localhost.",
		"nas.local.",
		"secret-extra-path",
		`"rawFields"`,
		`"coverUrl"`,
		`"sourceUrl"`,
		`"token"`,
	} {
		if strings.Contains(rawOpenCand, leak) {
			t.Fatalf("metadata/candidates leaked %q: %s", leak, rawOpenCand)
		}
	}
	var openCandResp struct {
		SeriesID   string                     `json:"seriesId"`
		SourceID   string                     `json:"sourceId"`
		Candidates []agentExtMetaCandidateDTO `json:"candidates"`
	}
	if err := json.Unmarshal(openCandRec.Body.Bytes(), &openCandResp); err != nil {
		t.Fatal(err)
	}
	if openCandResp.SeriesID != "s_river" || openCandResp.SourceID != env.openSrc.ID || len(openCandResp.Candidates) != 1 {
		t.Fatalf("unexpected open candidates response: %+v", openCandResp)
	}
	c0 := openCandResp.Candidates[0]
	if c0.EntryID != "101" || c0.Title != "Blue River" || !c0.HasCover || len(c0.Links) != 1 || c0.Links[0].URL != "https://manga.example.org/series/101" {
		t.Fatalf("unexpected sanitized candidate: %+v", c0)
	}

	// Komga SQLite candidate strips SERIES.URL local host path.
	qKomga := url.Values{"sourceId": {env.komgaSrc.ID}, "q": {"Blue River"}}
	komgaCandRec := env.call(t, http.MethodGet, "/api/agent/v1/series/s_river/metadata/candidates?"+qKomga.Encode(), env.adminKey, true, nil, http.StatusOK)
	rawKomgaCand := komgaCandRec.Body.String()
	if strings.Contains(rawKomgaCand, "/srv/private-komga-host") || strings.Contains(rawKomgaCand, `"rawFields"`) {
		t.Fatalf("komga candidates leaked local path or rawFields: %s", rawKomgaCand)
	}
	var komgaCandResp struct {
		Candidates []agentExtMetaCandidateDTO `json:"candidates"`
	}
	if err := json.Unmarshal(komgaCandRec.Body.Bytes(), &komgaCandResp); err != nil {
		t.Fatal(err)
	}
	if len(komgaCandResp.Candidates) != 1 || komgaCandResp.Candidates[0].EntryID != "ks1" || !slices.Equal(komgaCandResp.Candidates[0].Genres, []string{"Adventure"}) {
		t.Fatalf("unexpected komga candidate: %+v", komgaCandResp.Candidates)
	}
}

func TestV36AgentExtMetaBindingsBatchAndHiddenProtection(t *testing.T) {
	t.Parallel()
	env := setupV36AgentExtMetaEnv(t, nil)
	ctx := t.Context()

	// 1. Validation & single-series PUT binding forces matchOrigin = "agent".
	env.call(t, http.MethodPut, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true, map[string]string{"sourceId": env.openSrc.ID}, http.StatusBadRequest)
	// Rejects attempt to pass unknown matchOrigin field.
	env.call(t, http.MethodPut, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true,
		map[string]string{"sourceId": env.openSrc.ID, "entryId": "101", "matchOrigin": "manual"}, http.StatusBadRequest)

	bindRec := env.call(t, http.MethodPut, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true,
		map[string]string{"sourceId": env.openSrc.ID, "entryId": "101"}, http.StatusOK)
	rawBind := bindRec.Body.String()
	sensitiveLinks := []string{
		"secret-cred-pass",
		"10.9.8.7",
		"secret-query-tok",
		"/g/999/secret123/",
		"localhost.",
		"nas.local.",
	}
	for _, leak := range sensitiveLinks {
		if strings.Contains(rawBind, leak) {
			t.Fatalf("PUT metadata/binding leaked sensitive link %q: %s", leak, rawBind)
		}
	}
	var boundMeta database.SeriesMetadata
	if err := json.Unmarshal(bindRec.Body.Bytes(), &boundMeta); err != nil {
		t.Fatal(err)
	}
	if boundMeta.ExtSourceID != env.openSrc.ID || boundMeta.ExtEntryID != "101" || boundMeta.MatchOrigin != "agent" {
		t.Fatalf("unexpected bound series metadata: %+v", boundMeta)
	}
	if len(boundMeta.Links) != 1 || boundMeta.Links[0].URL != "https://manga.example.org/series/101" {
		t.Fatalf("expected PUT metadata/binding to retain only sanitized public link, got %+v", boundMeta.Links)
	}

	// 2. GET /api/agent/v1/series/{seriesID} includes top-level extSourceId/extEntryId/matchOrigin & metadataBindings,
	// and sanitizes metadata.links.
	detailRec := env.call(t, http.MethodGet, "/api/agent/v1/series/s_river", env.adminKey, true, nil, http.StatusOK)
	rawDetail := detailRec.Body.String()
	for _, leak := range sensitiveLinks {
		if strings.Contains(rawDetail, leak) {
			t.Fatalf("GET /api/agent/v1/series/{id} leaked sensitive link %q: %s", leak, rawDetail)
		}
	}
	var detail struct {
		ID               string                        `json:"id"`
		ExtSourceID      string                        `json:"extSourceId"`
		ExtEntryID       string                        `json:"extEntryId"`
		MatchOrigin      string                        `json:"matchOrigin"`
		MetadataBindings []agentSeriesSourceBindingDTO `json:"metadataBindings"`
		Metadata         database.SeriesMetadata       `json:"metadata"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ExtSourceID != env.openSrc.ID || detail.ExtEntryID != "101" || detail.MatchOrigin != "agent" ||
		len(detail.MetadataBindings) != 1 || detail.MetadataBindings[0].SourceID != env.openSrc.ID ||
		detail.MetadataBindings[0].EntryID != "101" || detail.MetadataBindings[0].MatchOrigin != "agent" ||
		detail.MetadataBindings[0].SourceName != env.openSrc.Name {
		t.Fatalf("unexpected series detail DTO: %+v", detail)
	}
	if len(detail.Metadata.Links) != 1 || detail.Metadata.Links[0].URL != "https://manga.example.org/series/101" {
		t.Fatalf("expected GET series detail to retain only sanitized public link, got %+v", detail.Metadata.Links)
	}

	// 3. GET /api/agent/v1/series/{seriesID}/metadata/bindings
	bindingsRec := env.call(t, http.MethodGet, "/api/agent/v1/series/s_river/metadata/bindings", env.adminKey, true, nil, http.StatusOK)
	var bindingsResp struct {
		SeriesID      string                        `json:"seriesId"`
		LibraryHidden bool                          `json:"libraryHidden"`
		ExtSourceID   string                        `json:"extSourceId"`
		ExtEntryID    string                        `json:"extEntryId"`
		MatchOrigin   string                        `json:"matchOrigin"`
		Bindings      []agentSeriesSourceBindingDTO `json:"bindings"`
	}
	if err := json.Unmarshal(bindingsRec.Body.Bytes(), &bindingsResp); err != nil {
		t.Fatal(err)
	}
	if bindingsResp.SeriesID != "s_river" || bindingsResp.LibraryHidden || bindingsResp.ExtSourceID != env.openSrc.ID ||
		bindingsResp.ExtEntryID != "101" || bindingsResp.MatchOrigin != "agent" || len(bindingsResp.Bindings) != 1 {
		t.Fatalf("unexpected bindings response: %+v", bindingsResp)
	}

	// 4. Replace with second external source replaces sparse binding set cleanly.
	replaceRec := env.call(t, http.MethodPut, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true,
		map[string]string{"sourceId": env.komgaSrc.ID, "entryId": "ks1"}, http.StatusOK)
	var replaced database.SeriesMetadata
	if err := json.Unmarshal(replaceRec.Body.Bytes(), &replaced); err != nil {
		t.Fatal(err)
	}
	if replaced.ExtSourceID != env.komgaSrc.ID || replaced.ExtEntryID != "ks1" || replaced.MatchOrigin != "agent" {
		t.Fatalf("unexpected replaced binding: %+v", replaced)
	}
	sparseAfterReplace, err := env.store.ListSeriesSourceBindings(ctx, "s_river")
	if err != nil || len(sparseAfterReplace) != 1 || sparseAfterReplace[0].SourceID != env.komgaSrc.ID {
		t.Fatalf("expected replaced sparse binding, got %+v, err=%v", sparseAfterReplace, err)
	}

	// 5. Seed auto / agent / manual book bindings, then DELETE series external binding:
	// series + auto book binding cleared, while manual & agent book bindings MUST survive.
	for _, bk := range []struct {
		bookID, entryID, origin string
	}{
		{"b_river_1", "kb_auto", "auto"},
		{"b_river_2", "kb_agent", "agent"},
		{"b_river_3", "kb_manual", "manual"},
	} {
		if err := env.store.UpsertBookScrapedMetadata(ctx, bk.bookID, database.BookScrapedMetadata{
			ExtSourceID: env.komgaSrc.ID,
			ExtEntryID:  bk.entryID,
			MatchOrigin: bk.origin,
		}); err != nil {
			t.Fatal(err)
		}
		if err := env.store.UpsertBookSourceBindings(ctx, []database.BookSourceBinding{{
			BookID:        bk.bookID,
			SourceID:      env.komgaSrc.ID,
			SeriesEntryID: "ks1",
			EntryID:       bk.entryID,
			MatchOrigin:   bk.origin,
			Confidence:    1,
		}}); err != nil {
			t.Fatal(err)
		}
	}

	clearRec := env.call(t, http.MethodDelete, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true, nil, http.StatusOK)
	var cleared database.SeriesMetadata
	if err := json.Unmarshal(clearRec.Body.Bytes(), &cleared); err != nil {
		t.Fatal(err)
	}
	if cleared.ExtSourceID != "" || cleared.ExtEntryID != "" || cleared.MatchOrigin != "" {
		t.Fatalf("expected cleared series external binding, got %+v", cleared)
	}
	if rows, err := env.store.ListSeriesSourceBindings(ctx, "s_river"); err != nil || len(rows) != 0 {
		t.Fatalf("expected empty series_source_bindings after delete, got %+v err=%v", rows, err)
	}
	bmAuto, _, _ := env.store.BookMetadataByID(ctx, "b_river_1")
	bmAgent, _, _ := env.store.BookMetadataByID(ctx, "b_river_2")
	bmManual, _, _ := env.store.BookMetadataByID(ctx, "b_river_3")
	if bmAuto.ExtEntryID != "" {
		t.Fatalf("expected auto book external binding to be cleared, got %+v", bmAuto)
	}
	if bmAgent.ExtEntryID != "kb_agent" || bmAgent.MatchOrigin != "agent" {
		t.Fatalf("agent book binding was wrongly cleared: %+v", bmAgent)
	}
	if bmManual.ExtEntryID != "kb_manual" || bmManual.MatchOrigin != "manual" {
		t.Fatalf("manual book binding was wrongly cleared: %+v", bmManual)
	}

	// 6. Hidden library protection across candidate search, PUT/DELETE binding, and scrape.
	env.call(t, http.MethodGet, "/api/agent/v1/series/s_hidden/metadata/candidates?sourceId="+env.openSrc.ID, env.adminKey, true, nil, http.StatusNotFound)
	env.call(t, http.MethodPut, "/api/agent/v1/series/s_hidden/metadata/binding", env.adminKey, true,
		map[string]string{"sourceId": env.openSrc.ID, "entryId": "101"}, http.StatusNotFound)
	env.call(t, http.MethodDelete, "/api/agent/v1/series/s_hidden/metadata/binding", env.adminKey, true, nil, http.StatusNotFound)
	hidBindRec := env.call(t, http.MethodGet, "/api/agent/v1/series/s_hidden/metadata/bindings", env.adminKey, true, nil, http.StatusOK)
	if !strings.Contains(hidBindRec.Body.String(), `"libraryHidden":true`) {
		t.Fatalf("expected libraryHidden=true on hidden series bindings query: %s", hidBindRec.Body.String())
	}
	env.call(t, http.MethodGet, "/api/agent/v1/series/s_hidden/metadata/bindings?include_hidden=false", env.adminKey, true, nil, http.StatusNotFound)
	env.call(t, http.MethodPost, "/api/agent/v1/metadata/scrape", env.adminKey, true,
		map[string]any{"libraryId": "lib_hidden", "mode": "incremental"}, http.StatusServiceUnavailable)

	// 7. POST /api/agent/v1/series/batch with bind_extmeta & clear_extmeta (heterogeneous + homogeneous).
	batchRec := env.call(t, http.MethodPost, "/api/agent/v1/series/batch", env.adminKey, true, map[string]any{
		"operations": []map[string]any{
			{"seriesId": "s_river", "action": "bind_extmeta", "sourceId": env.openSrc.ID, "entryId": "101"},
			{"seriesId": "s_star", "action": "bind_extmeta", "sourceId": env.openSrc.ID, "entryId": "102"},
			{"seriesId": "s_star", "action": "bind_extmeta", "sourceId": env.openSrc.ID}, // missing entryId
			{"seriesId": "s_hidden", "action": "bind_extmeta", "sourceId": env.openSrc.ID, "entryId": "101"},
			{"seriesId": "s_hidden", "action": "clear_extmeta"},
			{"seriesId": "s_river", "action": "clear_extmeta"},
		},
	}, http.StatusOK)
	var batchResp struct {
		Total     int              `json:"total"`
		Succeeded int              `json:"succeeded"`
		Failed    int              `json:"failed"`
		Results   []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(batchRec.Body.Bytes(), &batchResp); err != nil {
		t.Fatal(err)
	}
	if batchResp.Total != 6 || batchResp.Succeeded != 3 || batchResp.Failed != 3 {
		t.Fatalf("unexpected heterogeneous batch summary: %+v", batchResp)
	}
	if batchResp.Results[1]["ok"] != true || batchResp.Results[1]["matchOrigin"] != "agent" || batchResp.Results[1]["extEntryId"] != "102" {
		t.Fatalf("unexpected bind_extmeta batch item: %+v", batchResp.Results[1])
	}
	if batchResp.Results[3]["ok"] != false || !strings.Contains(fmt.Sprint(batchResp.Results[3]["error"]), "hidden") {
		t.Fatalf("hidden series should fail bind_extmeta in batch: %+v", batchResp.Results[3])
	}
	if batchResp.Results[5]["ok"] != true || batchResp.Results[5]["extEntryId"] != "" {
		t.Fatalf("expected clear_extmeta batch item to succeed: %+v", batchResp.Results[5])
	}

	// Homogeneous batch bind_extmeta + clear_extmeta.
	homoRec := env.call(t, http.MethodPost, "/api/agent/v1/series/batch", env.adminKey, true, map[string]any{
		"action":    "bind_extmeta",
		"seriesIds": []string{"s_river"},
		"sourceId":  env.openSrc.ID,
		"entryId":   "101",
	}, http.StatusOK)
	var homoResp struct {
		Succeeded int `json:"succeeded"`
		Failed    int `json:"failed"`
	}
	if err := json.Unmarshal(homoRec.Body.Bytes(), &homoResp); err != nil {
		t.Fatal(err)
	}
	if homoResp.Succeeded != 1 || homoResp.Failed != 0 {
		t.Fatalf("unexpected homogeneous bind_extmeta response: %+v", homoResp)
	}
	metaCheck, err := env.store.SeriesMetadataByID(ctx, database.Series{ID: "s_river", Name: "Blue River"})
	if err != nil || metaCheck.ExtSourceID != env.openSrc.ID || metaCheck.ExtEntryID != "101" || metaCheck.MatchOrigin != "agent" {
		t.Fatalf("homogeneous bind_extmeta did not persist agent origin: %+v err=%v", metaCheck, err)
	}

	// DELETE /api/agent/v1/series/{seriesID}/metadata/binding also strips sensitive links (even when links are locked).
	linksLockTrue := true
	lockedLinks := []database.WebLink{
		{Label: "Official", URL: "https://manga.example.org/series/101"},
		{Label: "CredLeak", URL: "https://user:secret-cred-pass@manga.example.org/private"},
		{Label: "LocalhostDot", URL: "http://localhost.:8080/admin"},
		{Label: "LocalDomainDot", URL: "https://nas.local./secret"},
	}
	if _, err := env.store.PatchSeriesMetadata(ctx, database.Series{ID: "s_river", Name: "Blue River"}, database.SeriesMetadataPatch{
		Links:     &lockedLinks,
		LinksLock: &linksLockTrue,
	}); err != nil {
		t.Fatal(err)
	}
	clearSanRec := env.call(t, http.MethodDelete, "/api/agent/v1/series/s_river/metadata/binding", env.adminKey, true, nil, http.StatusOK)
	rawClearSan := clearSanRec.Body.String()
	for _, leak := range sensitiveLinks {
		if strings.Contains(rawClearSan, leak) {
			t.Fatalf("DELETE metadata/binding leaked sensitive link %q: %s", leak, rawClearSan)
		}
	}
	var clearedSan database.SeriesMetadata
	if err := json.Unmarshal(clearSanRec.Body.Bytes(), &clearedSan); err != nil {
		t.Fatal(err)
	}
	if len(clearedSan.Links) != 1 || clearedSan.Links[0].URL != "https://manga.example.org/series/101" {
		t.Fatalf("expected DELETE metadata/binding to retain only sanitized public link, got %+v", clearedSan.Links)
	}
}

func TestV36AgentExtMetaSanitizeSafeURLTrailingDot(t *testing.T) {
	t.Parallel()
	blocked := []string{
		"http://localhost./admin",
		"http://LOCALHOST../admin",
		"https://nas.local./comics",
		"https://svc.internal./api",
		"http://box.lan.:8080/",
		"http://10.9.8.7./internal",
		"https://.../empty",
	}
	for _, raw := range blocked {
		if got := sanitizeAgentSafeURL(raw); got != "" {
			t.Fatalf("sanitizeAgentSafeURL(%q) = %q, want empty", raw, got)
		}
	}
	if got := sanitizeAgentSafeURL("https://manga.example.org/series/101"); got != "https://manga.example.org/series/101" {
		t.Fatalf("sanitizeAgentSafeURL public URL = %q", got)
	}
}

func TestV36AgentExtMetaScrapeJobsCancelManifestOverviewAndGuide(t *testing.T) {
	t.Parallel()
	onlineEntered := make(chan struct{}, 1)
	blockingTransport := bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case onlineEntered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})

	env := setupV36AgentExtMetaEnv(t, blockingTransport)
	ctx := t.Context()

	// 1. Offline multi-source scrape (allowOnline defaults to false).
	scrapeRec := env.call(t, http.MethodPost, "/api/agent/v1/metadata/scrape", env.adminKey, true, map[string]any{
		"libraryIds": []string{"lib_visible"},
		"mode":       "incremental",
	}, http.StatusAccepted)
	var run1 extmeta.ScrapeRun
	if err := json.Unmarshal(scrapeRec.Body.Bytes(), &run1); err != nil {
		t.Fatal(err)
	}
	if run1.ID == "" || run1.AllowOnline || run1.Mode != "incremental" {
		t.Fatalf("unexpected scrape start response: %+v", run1)
	}

	// Poll GET /api/agent/v1/metadata/scrape-runs/{runID} until finished.
	deadline := time.Now().Add(8 * time.Second)
	var finished agentMetadataScrapeRunDetailDTO
	for {
		rec := env.call(t, http.MethodGet, "/api/agent/v1/metadata/scrape-runs/"+run1.ID, env.adminKey, true, nil, http.StatusOK)
		if err := json.Unmarshal(rec.Body.Bytes(), &finished); err != nil {
			t.Fatal(err)
		}
		if finished.CompletedAt != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("offline multi-source scrape did not finish: %+v", finished)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if finished.Status != "success" || finished.Matched < 2 || finished.OnlineEnrich.Status == "" {
		t.Fatalf("unexpected completed scrape run detail: %+v", finished)
	}

	// Verify GET /api/agent/v1/metadata/scrape-runs and GET /api/agent/v1/jobs include metadataRuns.
	runsListRec := env.call(t, http.MethodGet, "/api/agent/v1/metadata/scrape-runs?limit=5", env.adminKey, true, nil, http.StatusOK)
	var runsList struct {
		Runs         []extmeta.ScrapeRun  `json:"runs"`
		OnlineEnrich extmeta.OnlineStatus `json:"onlineEnrich"`
	}
	if err := json.Unmarshal(runsListRec.Body.Bytes(), &runsList); err != nil {
		t.Fatal(err)
	}
	if len(runsList.Runs) == 0 || runsList.Runs[0].ID != run1.ID || runsList.OnlineEnrich.Status == "" {
		t.Fatalf("unexpected scrape-runs list: %+v", runsList)
	}

	jobsRec := env.call(t, http.MethodGet, "/api/agent/v1/jobs?limit=10", env.adminKey, true, nil, http.StatusOK)
	var jobsResp struct {
		MetadataRuns []extmeta.ScrapeRun `json:"metadataRuns"`
	}
	if err := json.Unmarshal(jobsRec.Body.Bytes(), &jobsResp); err != nil {
		t.Fatal(err)
	}
	if len(jobsResp.MetadataRuns) == 0 || jobsResp.MetadataRuns[0].ID != run1.ID {
		t.Fatalf("expected metadataRuns in GET /api/agent/v1/jobs, got %+v", jobsResp)
	}

	// Architecture iron law: scraping MUST NEVER implicitly open/index comic archives.
	var zipCount int
	if err := env.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM zip_indexes`).Scan(&zipCount); err != nil || zipCount != 0 {
		t.Fatalf("scrape implicitly opened archives: zip_indexes=%d err=%v", zipCount, err)
	}

	// 2. Active scrape -> 409 METADATA_BUSY on concurrent trigger + cancel via POST /api/agent/v1/jobs/metadata/{runID}/cancel.
	run2Rec := env.call(t, http.MethodPost, "/api/agent/v1/metadata/scrape", env.adminKey, true, map[string]any{
		"libraryId":   "lib_visible",
		"mode":        "retry_unmatched",
		"allowOnline": true,
	}, http.StatusAccepted)
	var run2 extmeta.ScrapeRun
	if err := json.Unmarshal(run2Rec.Body.Bytes(), &run2); err != nil {
		t.Fatal(err)
	}
	select {
	case <-onlineEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for running multi-source scrape to enter online enrichment")
	}

	busyRec := env.call(t, http.MethodPost, "/api/agent/v1/metadata/scrape", env.adminKey, true, map[string]any{
		"libraryId": "lib_visible",
		"mode":      "incremental",
	}, http.StatusConflict)
	var busyErr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(busyRec.Body.Bytes(), &busyErr); err != nil || busyErr.Error != "METADATA_BUSY" {
		t.Fatalf("expected 409 METADATA_BUSY, got %s", busyRec.Body.String())
	}

	// Overview reports activeScrapeRunId & extmeta summary without leaking paths.
	ovRec := env.call(t, http.MethodGet, "/api/agent/v1/overview", env.adminKey, true, nil, http.StatusOK)
	if strings.Contains(ovRec.Body.String(), "secret-host-fs-marker") {
		t.Fatalf("overview leaked local path: %s", ovRec.Body.String())
	}
	var ov struct {
		ExtMeta struct {
			Available            bool   `json:"available"`
			TotalSources         int    `json:"totalSources"`
			OfflineSQLiteReady   int    `json:"offlineSqliteReady"`
			TagDictionariesReady int    `json:"tagDictionariesReady"`
			CustomLibraryChains  int    `json:"customLibraryChains"`
			ActiveScrapeRunID    string `json:"activeScrapeRunId"`
		} `json:"extmeta"`
	}
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if !ov.ExtMeta.Available || ov.ExtMeta.TotalSources != 3 || ov.ExtMeta.OfflineSQLiteReady != 2 ||
		ov.ExtMeta.TagDictionariesReady != 1 || ov.ExtMeta.CustomLibraryChains != 1 || ov.ExtMeta.ActiveScrapeRunID != run2.ID {
		t.Fatalf("unexpected overview.extmeta: %+v", ov.ExtMeta)
	}

	// Cancel running metadata scrape via unified jobs cancel route.
	env.call(t, http.MethodPost, "/api/agent/v1/jobs/metadata/"+run2.ID+"/cancel", env.adminKey, true, nil, http.StatusNoContent)
	deadline = time.Now().Add(5 * time.Second)
	for {
		rec := env.call(t, http.MethodGet, "/api/agent/v1/metadata/scrape-runs/"+run2.ID, env.adminKey, true, nil, http.StatusOK)
		var detail extmeta.ScrapeRun
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.CompletedAt != "" {
			if detail.Status != "canceled" {
				t.Fatalf("expected canceled status after cancel, got %+v", detail)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("canceled scrape run did not terminate: %+v", detail)
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Canceling an already-finished run returns 404, invalid jobType returns 400.
	env.call(t, http.MethodPost, "/api/agent/v1/jobs/metadata/"+run2.ID+"/cancel", env.adminKey, true, nil, http.StatusNotFound)
	env.call(t, http.MethodPost, "/api/agent/v1/jobs/unknown/"+run2.ID+"/cancel", env.adminKey, true, nil, http.StatusBadRequest)

	// 3. Manifest consistency check.
	manifestRec := env.call(t, http.MethodGet, "/api/agent/v1/manifest", env.adminKey, true, nil, http.StatusOK)
	var manifest struct {
		MetadataSourceKinds []string            `json:"metadataSourceKinds"`
		BatchActions        []string            `json:"batchActions"`
		JobTypes            []string            `json:"jobTypes"`
		Endpoints           []map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(manifestRec.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"bind_extmeta", "clear_extmeta"} {
		if !slices.Contains(manifest.BatchActions, action) {
			t.Fatalf("manifest batchActions missing %q: %v", action, manifest.BatchActions)
		}
	}
	if !slices.Contains(manifest.JobTypes, "metadata") {
		t.Fatalf("manifest jobTypes missing metadata: %v", manifest.JobTypes)
	}
	if !slices.Contains(manifest.MetadataSourceKinds, extmeta.KindOfflineSQLite) {
		t.Fatalf("manifest metadataSourceKinds missing offline_sqlite: %v", manifest.MetadataSourceKinds)
	}
	expectedEndpoints := [][2]string{
		{"GET", "/api/agent/v1/metadata/sources"},
		{"GET", "/api/agent/v1/libraries/{libraryID}/metadata-sources"},
		{"GET", "/api/agent/v1/series/{seriesID}/metadata/candidates"},
		{"GET", "/api/agent/v1/series/{seriesID}/metadata/bindings"},
		{"PUT", "/api/agent/v1/series/{seriesID}/metadata/binding"},
		{"DELETE", "/api/agent/v1/series/{seriesID}/metadata/binding"},
		{"POST", "/api/agent/v1/metadata/scrape"},
		{"GET", "/api/agent/v1/metadata/scrape-runs"},
		{"GET", "/api/agent/v1/metadata/scrape-runs/{runID}"},
	}
	for _, want := range expectedEndpoints {
		found := false
		for _, ep := range manifest.Endpoints {
			if ep["method"] == want[0] && ep["path"] == want[1] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("manifest missing endpoint %s %s", want[0], want[1])
		}
	}

	// 4. Public /api/agent/v1/guide includes extmeta guidance and leaks zero private names.
	guideRec := env.call(t, http.MethodGet, "/api/agent/v1/guide", "", false, nil, http.StatusOK)
	guideMD := guideRec.Body.String()
	for _, token := range []string{
		"/api/agent/v1/metadata/sources",
		"/api/agent/v1/libraries/{libraryID}/metadata-sources",
		"/api/agent/v1/series/{seriesID}/metadata/candidates",
		"/api/agent/v1/series/{seriesID}/metadata/binding",
		"bind_extmeta",
		"clear_extmeta",
		"/api/agent/v1/metadata/scrape",
		"/api/agent/v1/jobs/metadata/{runID}/cancel",
	} {
		if !strings.Contains(guideMD, token) {
			t.Fatalf("agent guide missing %q", token)
		}
	}
	for _, privateName := range []string{"Visible Shelf", "Hidden Shelf", "Hidden Secret Comic", "secret-host-fs-marker"} {
		if strings.Contains(guideMD, privateName) {
			t.Fatalf("public agent guide leaked private data %q", privateName)
		}
	}
}
