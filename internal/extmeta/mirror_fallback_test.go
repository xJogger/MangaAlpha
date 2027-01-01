package extmeta

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func createSimpleOpenMetaSQLiteBytes(t *testing.T, title string) ([]byte, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "open.sqlite")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE entries (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	title_alt TEXT,
	authors TEXT,
	summary TEXT,
	tags TEXT,
	category TEXT,
	cover_url TEXT,
	is_nsfw INTEGER NOT NULL DEFAULT 0,
	rating REAL NOT NULL DEFAULT 0
)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO entries(id, title, title_alt, authors, summary, tags, category, cover_url, is_nsfw, rating) VALUES('1', ?, '', '[]', '', '[]', 'Comics', '', 0, 0)`, title); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestBilingualRepoManifestAndSourceView(t *testing.T) {
	manifestJSON := `{
		"schema": "mangaalpha-repo-v1",
		"name": "社区元数据仓库",
		"nameEn": "Community Metadata Repository",
		"description": "中英双语离线源",
		"descriptionEn": "Bilingual offline metadata catalog",
		"sources": [
			{
				"id": "gcd-comics-en",
				"kind": "offline_sqlite",
				"schema": "mangaalpha_meta_v1",
				"name": "美漫英文元数据（GCD）",
				"nameEn": "Western Comics Metadata (GCD English)",
				"description": "DC / Marvel 英文美漫库",
				"descriptionEn": "DC / Marvel / Image Western comics offline catalog",
				"language": "en",
				"region": "global",
				"importCovers": false,
				"downloadUrl": "https://github.com/BlackMuseCode/mangaalpha-metadata-repo/releases/latest/download/gcd-comics-en.sqlite",
				"mirrorManifestUrl": "https://dl.malpha.cc/metadata/gcd-comics-en/latest.json",
				"mirrorDownloadUrl": "https://dl.malpha.cc/metadata/gcd-comics-en/gcd-comics-en.sqlite"
			}
		]
	}`

	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		return managerResponse(r, http.StatusOK, strings.NewReader(manifestJSON)), nil
	})}
	store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
	ctx := t.Context()

	if _, err := m.SubscribeRepo(ctx, "https://repo.example.test/repo.json"); err != nil {
		t.Fatalf("SubscribeRepo: %v", err)
	}
	sources, err := store.ListMetadataSources(ctx, KindOfflineSQLite)
	if err != nil || len(sources) != 1 {
		t.Fatalf("ListMetadataSources = %+v err=%v", sources, err)
	}
	if sources[0].ImportCovers {
		t.Fatalf("expected importCovers=false from repo manifest, got true")
	}

	views := m.SourceViews(ctx, sources)
	if len(views) != 1 {
		t.Fatalf("SourceViews len = %d, want 1", len(views))
	}
	v := views[0]
	if v.NameEn != "Western Comics Metadata (GCD English)" ||
		v.DescriptionEn != "DC / Marvel / Image Western comics offline catalog" ||
		v.Language != "en" ||
		v.Region != "global" ||
		v.MirrorManifestURL != "https://dl.malpha.cc/metadata/gcd-comics-en/latest.json" ||
		v.MirrorDownloadURL != "https://dl.malpha.cc/metadata/gcd-comics-en/gcd-comics-en.sqlite" {
		t.Fatalf("unexpected bilingual SourceView: %+v", v)
	}

	// Verify repo manifest rejects dl.malpha.cc mirror for mangabaka_v2.
	badManifest := `{
		"schema": "mangaalpha-repo-v1",
		"sources": [{
			"id": "mb",
			"kind": "offline_sqlite",
			"schema": "mangabaka_v2",
			"name": "MangaBaka",
			"mirrorManifestUrl": "https://dl.malpha.cc/metadata/mangabaka/latest.json"
		}]
	}`
	if _, err := ParseRepoManifest([]byte(badManifest)); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest for dl.malpha.cc on mangabaka_v2, got %v", err)
	}
}

func TestExtmetaMirrorFirstAndSeamlessUpstreamFallback(t *testing.T) {
	dbBytes, dbSHA := createSimpleOpenMetaSQLiteBytes(t, "Batman (2016)")
	badBytes := append([]byte("corrupt"), dbBytes[7:]...)

	oldTimeout := mirrorManifestProbeTimeout
	mirrorManifestProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { mirrorManifestProbeTimeout = oldTimeout })

	tests := []struct {
		name               string
		mirrorManifestMode string // "ok", "503", "timeout", "bad_sha", "none"
		mirrorDownloadMode string // "", "ok", "bad_sha"
		wantUpstreamHits   int32
	}{
		{
			name:               "mirror manifest happy path zero upstream hits",
			mirrorManifestMode: "ok",
			wantUpstreamHits:   0,
		},
		{
			name:               "mirror manifest 503 falls back to GitHub upstream",
			mirrorManifestMode: "503",
			wantUpstreamHits:   1,
		},
		{
			name:               "mirror manifest timeout falls back to GitHub upstream",
			mirrorManifestMode: "timeout",
			wantUpstreamHits:   1,
		},
		{
			name:               "mirror download sha256 mismatch falls back to GitHub upstream",
			mirrorManifestMode: "bad_sha",
			wantUpstreamHits:   1,
		},
		{
			name:               "mirrorDownloadUrl happy path avoids upstream binary download",
			mirrorManifestMode: "none",
			mirrorDownloadMode: "ok",
			wantUpstreamHits:   0,
		},
		{
			name:               "mirrorDownloadUrl sha256 mismatch falls back to upstream binary",
			mirrorManifestMode: "none",
			mirrorDownloadMode: "bad_sha",
			wantUpstreamHits:   1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var upstreamBinaryHits atomic.Int32

			mirrorLatestJSON, _ := json.Marshal(map[string]any{
				"downloadUrl": "https://mirror.example.test/gcd/data.sqlite",
				"sha256":      dbSHA,
				"size":        len(dbBytes),
				"updatedAt":   "2027-01-01T00:00:00Z",
			})
			releaseAPIJSON, _ := json.Marshal(map[string]any{
				"published_at": "2027-01-01T00:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 "gcd.sqlite",
						"browser_download_url": "https://github.example.test/releases/gcd.sqlite",
						"digest":               "sha256:" + dbSHA,
						"size":                 len(dbBytes),
					},
				},
			})

			srcObj := map[string]any{
				"id":            "gcd-comics-en",
				"kind":          KindOfflineSQLite,
				"schema":        SchemaMangaAlphaMetaV1,
				"name":          "GCD EN",
				"nameEn":        "GCD English",
				"downloadUrl":   "https://github.example.test/releases/gcd.sqlite",
				"releaseApiUrl": "https://api.github.example.test/releases/latest",
				"assetName":     "gcd.sqlite",
				"compression":   "none",
			}
			if tc.mirrorManifestMode != "none" {
				srcObj["mirrorManifestUrl"] = "https://mirror.example.test/gcd/latest.json"
			}
			if tc.mirrorDownloadMode != "" {
				srcObj["mirrorDownloadUrl"] = "https://mirror.example.test/gcd/direct.sqlite"
			}
			repoBytes, _ := json.Marshal(map[string]any{
				"schema":  RepoSchemaV1,
				"name":    "Test Repo",
				"sources": []any{srcObj},
			})

			client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host + r.URL.Path {
				case "repo.example.test/repo.json":
					return managerResponse(r, http.StatusOK, bytes.NewReader(repoBytes)), nil
				case "mirror.example.test/gcd/latest.json":
					switch tc.mirrorManifestMode {
					case "503":
						return managerResponse(r, http.StatusServiceUnavailable, strings.NewReader("unavailable")), nil
					case "timeout":
						<-r.Context().Done()
						return nil, r.Context().Err()
					default:
						return managerResponse(r, http.StatusOK, bytes.NewReader(mirrorLatestJSON)), nil
					}
				case "mirror.example.test/gcd/data.sqlite":
					body := dbBytes
					if tc.mirrorManifestMode == "bad_sha" {
						body = badBytes
					}
					resp := managerResponse(r, http.StatusOK, bytes.NewReader(body))
					resp.ContentLength = int64(len(body))
					return resp, nil
				case "mirror.example.test/gcd/direct.sqlite":
					body := dbBytes
					if tc.mirrorDownloadMode == "bad_sha" {
						body = badBytes
					}
					resp := managerResponse(r, http.StatusOK, bytes.NewReader(body))
					resp.ContentLength = int64(len(body))
					return resp, nil
				case "api.github.example.test/releases/latest":
					return managerResponse(r, http.StatusOK, bytes.NewReader(releaseAPIJSON)), nil
				case "github.example.test/releases/gcd.sqlite":
					upstreamBinaryHits.Add(1)
					resp := managerResponse(r, http.StatusOK, bytes.NewReader(dbBytes))
					resp.ContentLength = int64(len(dbBytes))
					return resp, nil
				default:
					return managerResponse(r, http.StatusNotFound, strings.NewReader("not found")), nil
				}
			})}

			store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
			ctx := t.Context()
			if _, err := m.SubscribeRepo(ctx, "https://repo.example.test/repo.json"); err != nil {
				t.Fatalf("SubscribeRepo: %v", err)
			}
			sources, err := store.ListMetadataSources(ctx, KindOfflineSQLite)
			if err != nil || len(sources) != 1 {
				t.Fatalf("ListMetadataSources = %+v err=%v", sources, err)
			}

			run, err := m.StartSourceSync(ctx, sources[0].ID, false)
			if err != nil {
				t.Fatalf("StartSourceSync: %v", err)
			}
			deadline := time.Now().Add(15 * time.Second)
			var final SyncRun
			for time.Now().Before(deadline) {
				for _, s := range m.Syncs() {
					if s.ID == run.ID && s.CompletedAt != "" {
						final = s
					}
				}
				if final.CompletedAt != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if final.Status != "success" {
				t.Fatalf("sync failed: %+v", final)
			}
			if got := upstreamBinaryHits.Load(); got != tc.wantUpstreamHits {
				t.Fatalf("upstreamBinaryHits = %d, want %d", got, tc.wantUpstreamHits)
			}
			saved, err := store.GetMetadataSource(ctx, sources[0].ID)
			if err != nil || !saved.Ready || saved.EntryCount != 1 {
				t.Fatalf("post-sync source = %+v err=%v", saved, err)
			}
		})
	}
}

func createMinimalGallerySQLiteBytes(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gallery.sqlite")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE gallery (
  gid INTEGER PRIMARY KEY,
  token TEXT,
  title TEXT,
  title_jpn TEXT,
  category TEXT,
  thumb TEXT,
  uploader TEXT,
  posted INTEGER,
  filecount INTEGER,
  filesize INTEGER,
  expunged INTEGER DEFAULT 0,
  removed INTEGER DEFAULT 0,
  replaced INTEGER DEFAULT 0,
  rating REAL DEFAULT 0,
  root_gid INTEGER DEFAULT 0
);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE gid_tid (gid INTEGER NOT NULL, tid INTEGER NOT NULL, PRIMARY KEY (gid, tid));
CREATE TABLE gallery_meta (key TEXT PRIMARY KEY, value TEXT);
INSERT INTO gallery(gid, token, title, title_jpn, category, rating) VALUES(1001, 'tok1', 'Test Gallery', 'テスト', 'Non-H', 4.5);
`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func waitSyncRunComplete(t *testing.T, m *Manager, runID string) SyncRun {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range m.Syncs() {
			if s.ID == runID && s.CompletedAt != "" {
				return s
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("sync %s did not complete in time", runID)
	return SyncRun{}
}

func TestGalleryV1HardBlocksDLMalphaMirrorEverywhere(t *testing.T) {
	// 1. Repo manifest rejects dl.malpha.cc on gallery_v1 across all URL fields.
	for _, field := range []string{"mirrorManifestUrl", "mirrorDownloadUrl", "downloadUrl", "manifestUrl"} {
		badManifest := `{
			"schema": "mangaalpha-repo-v1",
			"sources": [{
				"id": "e-hentai-db",
				"kind": "offline_sqlite",
				"schema": "gallery_v1",
				"name": "Gallery DB",
				"` + field + `": "https://dl.malpha.cc/metadata/gallery/data.sqlite"
			}]
		}`
		if _, err := ParseRepoManifest([]byte(badManifest)); !errors.Is(err, ErrInvalidManifest) {
			t.Fatalf("ParseRepoManifest gallery_v1 %s=dl.malpha.cc got err=%v, want ErrInvalidManifest", field, err)
		}
	}

	// 2. Manager custom source validation rejects dl.malpha.cc for explicit gallery_v1.
	_, m0, _ := newTestManager(t, ManagerOptions{})
	ctx := t.Context()
	for _, src := range []database.MetadataSource{
		{Kind: KindOfflineSQLite, SchemaType: SchemaGalleryV1, Name: "G1", DownloadURL: "https://dl.malpha.cc/metadata/gallery/g.sqlite"},
		{Kind: KindOfflineSQLite, SchemaType: SchemaGalleryV1, Name: "G2", ManifestURL: "https://sub.dl.malpha.cc/metadata/gallery/latest.json"},
	} {
		if _, err := m0.AddCustomSource(ctx, src); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("AddCustomSource(%s) err=%v, want ErrInvalidConfig", src.Name, err)
		}
	}

	// 3. Post-ProbeSQLiteFile check rejects schema="auto" when downloaded SQLite from dl.malpha.cc
	//    probes as gallery_v1 or mangabaka_v2!
	galleryBytes := createMinimalGallerySQLiteBytes(t)
	mbPath := filepath.Join(t.TempDir(), "mb.sqlite")
	createMangaBakaFixtureSQLite(t, mbPath, true)
	mbBytes, err := os.ReadFile(mbPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		path  string
		bytes []byte
	}{
		{"auto_probed_gallery_v1", "/metadata/g.sqlite", galleryBytes},
		{"auto_probed_mangabaka_v2", "/metadata/mb.sqlite", mbBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
				resp := managerResponse(r, http.StatusOK, bytes.NewReader(tc.bytes))
				resp.ContentLength = int64(len(tc.bytes))
				return resp, nil
			})}
			store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
			src, err := m.AddCustomSource(ctx, database.MetadataSource{
				Kind:        KindOfflineSQLite,
				SchemaType:  "auto",
				Name:        "Auto " + tc.name,
				DownloadURL: "https://dl.malpha.cc" + tc.path,
				Compression: "none",
			})
			if err != nil {
				t.Fatalf("AddCustomSource(auto): %v", err)
			}
			run, err := m.StartSourceSync(ctx, src.ID, true)
			if err != nil {
				t.Fatalf("StartSourceSync: %v", err)
			}
			final := waitSyncRunComplete(t, m, run.ID)
			if final.Status != "failed" {
				t.Fatalf("%s sync status=%q, want failed (blocked post-probe dl.malpha.cc)", tc.name, final.Status)
			}
			saved, err := store.GetMetadataSource(ctx, src.ID)
			if err != nil || saved.Ready {
				t.Fatalf("%s source must remain not-ready after post-probe rejection: %+v err=%v", tc.name, saved, err)
			}
		})
	}
}

func TestDirectMangaBakaDownloadAndAutoProbeTitleModeNormalization(t *testing.T) {
	mbPath := filepath.Join(t.TempDir(), "mb.sqlite")
	createMangaBakaFixtureSQLite(t, mbPath, true)
	mbBytes, err := os.ReadFile(mbPath)
	if err != nil {
		t.Fatal(err)
	}
	tarBytes, _ := buildTarZstdArchive(t, map[string][]byte{"series.sqlite": mbBytes}, nil)

	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.Path {
		case "/direct/series.sqlite":
			body = mbBytes
		case "/direct/series.sqlite.tar.zst":
			body = tarBytes
		default:
			return managerResponse(r, http.StatusNotFound, strings.NewReader("missing")), nil
		}
		resp := managerResponse(r, http.StatusOK, bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		return resp, nil
	})}

	store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
	ctx := t.Context()

	// 1. Custom explicit mangabaka_v2 source with official direct DownloadURL (non-dl.malpha.cc, no mirror) succeeds.
	directSrc, err := m.AddCustomSource(ctx, database.MetadataSource{
		Kind:        KindOfflineSQLite,
		SchemaType:  SchemaMangaBakaV2,
		Name:        "Direct MangaBaka",
		DownloadURL: "https://api.mangabaka.example/direct/series.sqlite.tar.zst",
	})
	if err != nil {
		t.Fatalf("AddCustomSource(direct mangabaka_v2): %v", err)
	}
	run1, err := m.StartSourceSync(ctx, directSrc.ID, true)
	if err != nil {
		t.Fatalf("StartSourceSync(direct mangabaka_v2): %v", err)
	}
	if final := waitSyncRunComplete(t, m, run1.ID); final.Status != "success" {
		t.Fatalf("direct mangabaka_v2 sync failed: %+v", final)
	}
	savedDirect, err := store.GetMetadataSource(ctx, directSrc.ID)
	if err != nil || !savedDirect.Ready || savedDirect.EntryCount != 4 {
		t.Fatalf("direct mangabaka_v2 post-sync = %+v err=%v", savedDirect, err)
	}

	// 2. Existing auto-schema source (default title_mode="zh_clean") syncing a mangabaka_v2 DB
	//    auto-normalizes titleMode to "en_official" instead of failing commit validation.
	autoSyncSrc, err := m.AddCustomSource(ctx, database.MetadataSource{
		Kind:        KindOfflineSQLite,
		SchemaType:  "auto",
		Name:        "Auto Sync MB",
		DownloadURL: "https://api.mangabaka.example/direct/series.sqlite",
		Compression: "none",
	})
	if err != nil {
		t.Fatalf("AddCustomSource(auto sync): %v", err)
	}
	if autoSyncSrc.TitleMode != "zh_clean" {
		t.Fatalf("initial auto source TitleMode = %q, want zh_clean", autoSyncSrc.TitleMode)
	}
	run2, err := m.StartSourceSync(ctx, autoSyncSrc.ID, true)
	if err != nil {
		t.Fatalf("StartSourceSync(auto -> mangabaka_v2): %v", err)
	}
	if final := waitSyncRunComplete(t, m, run2.ID); final.Status != "success" {
		t.Fatalf("auto -> mangabaka_v2 sync failed: %+v", final)
	}
	savedAuto, err := store.GetMetadataSource(ctx, autoSyncSrc.ID)
	if err != nil || !savedAuto.Ready || savedAuto.SchemaType != SchemaMangaBakaV2 || savedAuto.TitleMode != MangaBakaTitlePrefEnOfficial {
		t.Fatalf("auto -> mangabaka_v2 post-sync = %+v err=%v", savedAuto, err)
	}

	// 3. ImportConfiguredSQLite uploading mangabaka_v2 into an existing auto source with title_mode="zh_clean"
	//    also normalizes titleMode to "en_official".
	uploadTarget, err := m.AddCustomSource(ctx, database.MetadataSource{
		Kind:       KindOfflineSQLite,
		SchemaType: "",
		Name:       "Auto Upload MB",
	})
	if err != nil {
		t.Fatalf("AddCustomSource(upload target): %v", err)
	}
	imported, err := m.ImportConfiguredSQLite(ctx, uploadTarget.ID, "series.sqlite", bytes.NewReader(mbBytes), SourceConfig{}, nil)
	if err != nil {
		t.Fatalf("ImportConfiguredSQLite(auto -> mangabaka_v2): %v", err)
	}
	if !imported.Ready || imported.SchemaType != SchemaMangaBakaV2 || imported.TitleMode != MangaBakaTitlePrefEnOfficial {
		t.Fatalf("imported auto -> mangabaka_v2 = %+v", imported)
	}
}

func TestRefreshRepoRespectsUserDisablingImportCoversWhileEnforcingFalseLock(t *testing.T) {
	manifestJSON := `{
		"schema": "mangaalpha-repo-v1",
		"name": "Market",
		"sources": [
			{
				"id": "mangabaka-daily",
				"kind": "offline_sqlite",
				"schema": "mangabaka_v2",
				"name": "MangaBaka",
				"importCovers": true,
				"manifestUrl": "https://api.mangabaka.org/v2/database/manifest.json"
			},
			{
				"id": "gcd-comics-en",
				"kind": "offline_sqlite",
				"schema": "mangaalpha_meta_v2",
				"name": "GCD EN",
				"importCovers": false,
				"downloadUrl": "https://github.com/BlackMuseCode/mangaalpha-metadata-repo/releases/latest/download/gcd-comics-en.sqlite"
			}
		]
	}`

	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		return managerResponse(r, http.StatusOK, strings.NewReader(manifestJSON)), nil
	})}
	store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
	ctx := t.Context()

	repo, err := m.SubscribeRepo(ctx, "https://repo.example.test/repo.json")
	if err != nil {
		t.Fatalf("SubscribeRepo: %v", err)
	}
	sources, err := store.ListMetadataSources(ctx, KindOfflineSQLite)
	if err != nil || len(sources) != 2 {
		t.Fatalf("ListMetadataSources = %+v err=%v", sources, err)
	}
	var mbID, gcdID string
	for _, s := range sources {
		switch s.SourceKey {
		case "mangabaka-daily":
			mbID = s.ID
			if !s.ImportCovers {
				t.Fatalf("initial mangabaka-daily ImportCovers = false, want true")
			}
		case "gcd-comics-en":
			gcdID = s.ID
			if s.ImportCovers {
				t.Fatalf("initial gcd-comics-en ImportCovers = true, want false")
			}
		}
	}

	// User manually disables ImportCovers on mangabaka-daily and attempts to enable it on gcd-comics-en.
	fVal, tVal := false, true
	if _, err := m.UpdateSourceConfig(ctx, mbID, SourceConfig{ImportCovers: &fVal}); err != nil {
		t.Fatalf("disable mangabaka ImportCovers: %v", err)
	}
	if _, err := m.UpdateSourceConfig(ctx, gcdID, SourceConfig{ImportCovers: &tVal}); err != nil {
		t.Fatalf("toggle gcd ImportCovers: %v", err)
	}

	// RefreshRepo must keep user's manual false on mangabaka-daily AND re-lock gcd-comics-en to false.
	if _, err := m.RefreshRepo(ctx, repo.ID); err != nil {
		t.Fatalf("RefreshRepo: %v", err)
	}
	mbAfter, err := store.GetMetadataSource(ctx, mbID)
	if err != nil {
		t.Fatal(err)
	}
	if mbAfter.ImportCovers {
		t.Fatalf("RefreshRepo overwrote user-disabled ImportCovers back to true on mangabaka-daily")
	}
	gcdAfter, err := store.GetMetadataSource(ctx, gcdID)
	if err != nil {
		t.Fatal(err)
	}
	if gcdAfter.ImportCovers {
		t.Fatalf("RefreshRepo failed to enforce manifest importCovers:false lock on gcd-comics-en")
	}
}
