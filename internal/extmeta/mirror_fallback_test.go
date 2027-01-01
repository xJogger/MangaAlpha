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
