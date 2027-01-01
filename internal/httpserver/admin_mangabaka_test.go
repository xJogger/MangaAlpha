package httpserver

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func buildMangaBakaTarZstFixture(t *testing.T) ([]byte, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "series.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE series (
	id INTEGER PRIMARY KEY,
	state TEXT,
	title TEXT,
	romanized_title TEXT,
	native_title TEXT,
	content_rating TEXT,
	description TEXT,
	authors TEXT,
	artists TEXT,
	cover_raw_url TEXT
);
CREATE TABLE series_titles (
	series_id INTEGER NOT NULL,
	title TEXT NOT NULL,
	language TEXT,
	type TEXT
);
CREATE INDEX idx_series_titles_sid ON series_titles(series_id);
INSERT INTO series(id,state,title,romanized_title,native_title,content_rating,description,authors,artists,cover_raw_url)
VALUES(1,'active','Berserk','Berserk','ベルセルク','erotica','Dark fantasy','["Kentaro Miura"]','["Kentaro Miura"]','https://covers.mangabaka.example/1.jpg');
INSERT INTO series_titles(series_id,title,language,type) VALUES(1,'剑风传奇','zh','synonym');
`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "series.sqlite", Mode: 0o644, Size: int64(len(raw)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestAdminMangaBakaRoutesAndRBAC(t *testing.T) {
	srv, store, bgm, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "fixture admin")
	if err != nil {
		t.Fatal(err)
	}
	normalUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "reader",
		Password:     "ReaderPass123!",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	normalKey, _, err := store.CreateAPIKeyForUser(ctx, normalUser.ID, "reader key")
	if err != nil {
		t.Fatal(err)
	}

	tarBytes, tarSHA := buildMangaBakaTarZstFixture(t)
	var manifestSrv *httptest.Server
	manifestSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"days": []map[string]any{
					{
						"date": "2027-01-01",
						"files": []map[string]any{
							{
								"name":   "series.sqlite.tar.zst",
								"url":    manifestSrv.URL + "/series.sqlite.tar.zst",
								"sha256": tarSHA,
								"size":   len(tarBytes),
							},
						},
					},
				},
			})
		case "/series.sqlite.tar.zst":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer manifestSrv.Close()

	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{
		HTTPClient: manifestSrv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	manager.SetMangaBakaManifestURLForTest(manifestSrv.URL + "/manifest.json")
	srv.WithMetadata(manager)
	handler := srv.Handler()

	// 1. Non-admin gets 403 on all MangaBaka admin routes.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/admin/api/metadata/mangabaka", ""},
		{http.MethodPost, "/admin/api/metadata/mangabaka/sync", `{}`},
		{http.MethodPut, "/admin/api/metadata/mangabaka/config", `{"titlePreference":"romaji"}`},
		{http.MethodDelete, "/admin/api/metadata/mangabaka", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-API-Key", normalKey)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s %s as normal user = %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// 2. Admin GET initial status.
	req := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/mangabaka", nil)
	req.Header.Set("X-API-Key", adminKey)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET mangabaka = %d: %s", w.Code, w.Body.String())
	}
	var st extmeta.MangaBakaStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Installed || st.TitlePreference != extmeta.MangaBakaTitlePrefEnOfficial || !st.ImportCovers {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// 3. Invalid title preference returns 400.
	badReq := httptest.NewRequest(http.MethodPut, "/admin/api/metadata/mangabaka/config", strings.NewReader(`{"titlePreference":"invalid_pref"}`))
	badReq.Header.Set("X-API-Key", adminKey)
	badW := httptest.NewRecorder()
	handler.ServeHTTP(badW, badReq)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid titlePreference = %d, want 400", badW.Code)
	}

	// 4. Valid title preference updates config.
	cfgReq := httptest.NewRequest(http.MethodPut, "/admin/api/metadata/mangabaka/config", strings.NewReader(`{"titlePreference":"native"}`))
	cfgReq.Header.Set("X-API-Key", adminKey)
	cfgW := httptest.NewRecorder()
	handler.ServeHTTP(cfgW, cfgReq)
	if cfgW.Code != http.StatusOK {
		t.Fatalf("PUT valid config = %d: %s", cfgW.Code, cfgW.Body.String())
	}

	// 5. POST /sync returns 202 and completes asynchronously.
	syncReq := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/mangabaka/sync", strings.NewReader(`{"force":true}`))
	syncReq.Header.Set("X-API-Key", adminKey)
	syncW := httptest.NewRecorder()
	handler.ServeHTTP(syncW, syncReq)
	if syncW.Code != http.StatusAccepted {
		t.Fatalf("POST sync = %d: %s", syncW.Code, syncW.Body.String())
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		gReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/mangabaka", nil)
		gReq.Header.Set("X-API-Key", adminKey)
		gW := httptest.NewRecorder()
		handler.ServeHTTP(gW, gReq)
		if gW.Code == http.StatusOK && json.Unmarshal(gW.Body.Bytes(), &st) == nil && st.Ready && !st.Syncing {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !st.Ready || st.EntryCount != 1 || st.TitlePreference != extmeta.MangaBakaTitlePrefNative {
		t.Fatalf("post-sync status = %+v, want ready=true entryCount=1 pref=native", st)
	}

	// 6. Overview includes mangabaka status.
	ovReq := httptest.NewRequest(http.MethodGet, "/admin/api/metadata/overview", nil)
	ovReq.Header.Set("X-API-Key", adminKey)
	ovW := httptest.NewRecorder()
	handler.ServeHTTP(ovW, ovReq)
	if ovW.Code != http.StatusOK || !strings.Contains(ovW.Body.String(), `"mangabaka"`) {
		t.Fatalf("overview missing mangabaka: code=%d body=%s", ovW.Code, ovW.Body.String())
	}

	// 7. DELETE /admin/api/metadata/mangabaka returns 204 and clears source.
	delReq := httptest.NewRequest(http.MethodDelete, "/admin/api/metadata/mangabaka", nil)
	delReq.Header.Set("X-API-Key", adminKey)
	delW := httptest.NewRecorder()
	handler.ServeHTTP(delW, delReq)
	if delW.Code != http.StatusNoContent {
		t.Fatalf("DELETE mangabaka = %d, want 204", delW.Code)
	}
}
