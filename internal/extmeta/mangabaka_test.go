package extmeta

import (
	"archive/tar"
	"archive/zip"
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
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func createMangaBakaFixtureSQLite(t *testing.T, dbPath string, indexSeriesTitles bool) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE series (
			id INTEGER PRIMARY KEY,
			state TEXT,
			title TEXT,
			romanized_title TEXT,
			native_title TEXT,
			content_rating TEXT,
			description TEXT,
			status TEXT,
			type TEXT,
			authors TEXT,
			artists TEXT,
			genres TEXT,
			tags TEXT,
			publishers TEXT,
			year TEXT,
			final_volume INTEGER,
			rating REAL,
			secondary_titles_en TEXT,
			secondary_titles_ja TEXT,
			cover_raw_url TEXT,
			links TEXT,
			source_anilist_id TEXT,
			source_my_anime_list_id TEXT,
			source_manga_updates_id TEXT
		)`,
		`CREATE TABLE series_titles (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			series_id INTEGER NOT NULL,
			title TEXT NOT NULL,
			language TEXT,
			type TEXT
		)`,
	}
	if indexSeriesTitles {
		stmts = append(stmts, `CREATE INDEX idx_series_titles_series_id ON series_titles(series_id)`)
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	insertSeries := `
INSERT INTO series(
	id, state, title, romanized_title, native_title, content_rating, description,
	status, type, authors, artists, genres, tags, publishers, year, final_volume, rating,
	secondary_titles_en, secondary_titles_ja, cover_raw_url, links,
	source_anilist_id, source_my_anime_list_id, source_manga_updates_id
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

	rows := [][]any{
		{
			101, "active", "Frieren: Beyond Journey's End", "Sousou no Frieren", "葬送のフリーレン",
			"safe", "An elf mage reflects on mortality after defeating the Demon King.",
			"releasing", "manga", `["Kanehito Yamada"]`, `["Tsukasa Abe"]`,
			`["Adventure","Drama","Fantasy"]`, `["Magic","Elves"]`, `["Shogakukan"]`,
			"2020", 14, 9.1,
			`["Frieren at the Funeral"]`, `["葬送のフリーレン"]`,
			"https://covers.mangabaka.example/101.jpg",
			`[{"label":"Official","url":"https://websunday.net/work/708/"}]`,
			"118586", "126287", "165944",
		},
		{
			102, "active", "Chainsaw Man", "Chainsaw Man", "チェンソーマン",
			"suggestive", "Denji makes a pact with Pochita.",
			"releasing", "manga", `["Tatsuki Fujimoto"]`, `["Tatsuki Fujimoto"]`,
			`["Action","Supernatural"]`, `["Demons"]`, `["Shueisha"]`,
			"2018", 18, 8.8,
			`[]`, `[]`,
			"https://covers.mangabaka.example/102.jpg",
			`[]`,
			"105778", "116778", "",
		},
		{
			103, "active", "Velvet Temptation", "Velvet Yuuwaku", "ベルベット誘惑",
			"erotica", "Mature romance anthology.",
			"completed", "manga", `["Aoi Writer"]`, `["Sora Artist"]`,
			`["Romance"]`, `["Mature"]`, `["Core Pub"]`,
			"2021", 3, 7.5,
			`[]`, `[]`,
			"https://covers.mangabaka.example/103.jpg",
			`[]`,
			"", "", "",
		},
		{
			104, "active", "Midnight Forbidden", "Mayonaka Kinji", "真夜中禁じ",
			"pornographic", "Explicit adult series.",
			"completed", "manga", `["Adult Author"]`, `[]`,
			`["Hentai"]`, `["Explicit"]`, `[]`,
			"2022", 1, 7.1,
			`[]`, `[]`,
			"https://covers.mangabaka.example/104.jpg",
			`[]`,
			"", "", "",
		},
		{
			105, "merged", "Merged Duplicate Entry", "Merged Duplicate", "統合済み",
			"safe", "Should be skipped during sidecar indexing.",
			"completed", "manga", `[]`, `[]`, `[]`, `[]`, `[]`,
			"2020", 1, 5.0, `[]`, `[]`, "", `[]`, "", "", "",
		},
	}
	for _, args := range rows {
		if _, err := db.Exec(insertSeries, args...); err != nil {
			t.Fatalf("insert series %v: %v", args[0], err)
		}
	}

	titleRows := [][]any{
		{101, "Frieren: Beyond Journey's End", "en", "official"},
		{101, "Sousou no Frieren", "ja-ro", "romaji"},
		{101, "葬送のフリーレン", "ja", "native"},
		{101, "葬送的芙莉莲", "zh", "synonym"},
	}
	for _, args := range titleRows {
		if _, err := db.Exec(`INSERT INTO series_titles(series_id, title, language, type) VALUES(?,?,?,?)`, args...); err != nil {
			t.Fatalf("insert series_title: %v", err)
		}
	}
}

func buildTarZstdArchive(t *testing.T, entries map[string][]byte, symlinks map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for name, data := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range symlinks {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o777,
			Typeflag: tar.TypeSymlink,
			Linkname: target,
		}); err != nil {
			t.Fatal(err)
		}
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

func buildZipArchive(t *testing.T, entries map[string][]byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestParseMangaBakaManifest_PrefersTarZstAndBlocksMirror(t *testing.T) {
	shaZst := strings.Repeat("a", 64)
	shaZip := strings.Repeat("b", 64)

	manifestJSON := `{
		"days": [
			{
				"date": "2027-01-01",
				"files": [
					{"name": "series.sqlite.zip", "url": "https://cdn.mangabaka.org/v2/2027-01-01/series.sqlite.zip", "sha256": "` + shaZip + `", "size": 90000000},
					{"name": "series.sqlite.tar.zst", "url": "https://cdn.mangabaka.org/v2/2027-01-01/series.sqlite.tar.zst", "sha256": "` + shaZst + `", "size": 45000000},
					{"name": "series.jsonl.zst", "url": "https://cdn.mangabaka.org/v2/2027-01-01/series.jsonl.zst", "sha256": "` + shaZip + `"}
				]
			},
			{
				"date": "2026-12-31",
				"files": [
					{"name": "series.sqlite.tar.zst", "url": "https://cdn.mangabaka.org/v2/2026-12-31/series.sqlite.tar.zst", "sha256": "` + shaZip + `"}
				]
			}
		]
	}`
	snap, err := ParseMangaBakaManifest([]byte(manifestJSON), DefaultMangaBakaManifestURL)
	if err != nil {
		t.Fatalf("ParseMangaBakaManifest: %v", err)
	}
	if snap.Format != "tar.zst" || snap.SHA256 != shaZst || snap.Date != "2027-01-01" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Fallback to .zip when .tar.zst is absent.
	zipOnlyJSON := `{
		"days": [{
			"date": "2027-01-01",
			"formats": {
				"zip": {"url": "2027-01-01/series.sqlite.zip", "sha256": "` + shaZip + `", "size": 80000}
			}
		}]
	}`
	snapZip, err := ParseMangaBakaManifest([]byte(zipOnlyJSON), "https://api.mangabaka.org/v2/database/manifest.json")
	if err != nil {
		t.Fatalf("ParseMangaBakaManifest zip fallback: %v", err)
	}
	if snapZip.Format != "zip" || snapZip.DownloadURL != "https://api.mangabaka.org/v2/database/2027-01-01/series.sqlite.zip" {
		t.Fatalf("unexpected zip snapshot: %+v", snapZip)
	}

	// Hard-forbid dl.malpha.cc mirroring for MangaBaka.
	blockedJSON := `{
		"days": [{
			"date": "2027-01-01",
			"files": [{"name": "series.sqlite.tar.zst", "url": "https://dl.malpha.cc/metadata/mangabaka/series.sqlite.tar.zst", "sha256": "` + shaZst + `"}]
		}]
	}`
	if _, err := ParseMangaBakaManifest([]byte(blockedJSON), DefaultMangaBakaManifestURL); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for dl.malpha.cc MangaBaka mirror, got %v", err)
	}

	// Official manifest missing sha256 must fail closed.
	noSHAJSON := `{
		"days": [{
			"date": "2027-01-01",
			"files": [{"name": "series.sqlite.tar.zst", "url": "https://cdn.mangabaka.org/v2/series.sqlite.tar.zst"}]
		}]
	}`
	if _, err := ParseMangaBakaManifest([]byte(noSHAJSON), DefaultMangaBakaManifestURL); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest when official manifest omits sha256, got %v", err)
	}
}

func TestDownloadAndExtractMangaBakaSQLite_TarZstZipAndSecurityGuards(t *testing.T) {
	dir := t.TempDir()
	srcSQLite := filepath.Join(dir, "fixture.sqlite")
	createMangaBakaFixtureSQLite(t, srcSQLite, true)
	rawSQLite, err := os.ReadFile(srcSQLite)
	if err != nil {
		t.Fatal(err)
	}

	tarBytes, tarSHA := buildTarZstdArchive(t, map[string][]byte{
		"README.txt":       []byte("MangaBaka dump"),
		"db/series.sqlite": rawSQLite,
	}, nil)
	zipBytes, zipSHA := buildZipArchive(t, map[string][]byte{
		"series.sqlite": rawSQLite,
	})
	traversalTar, traversalSHA := buildTarZstdArchive(t, map[string][]byte{
		"../evil.sqlite": rawSQLite,
	}, nil)
	symlinkTar, symlinkSHA := buildTarZstdArchive(t, nil, map[string]string{
		"series.sqlite": "/etc/passwd",
	})
	traversalZip, traversalZipSHA := buildZipArchive(t, map[string][]byte{
		"../../evil.sqlite": rawSQLite,
	})

	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.Path {
		case "/ok.tar.zst":
			body = tarBytes
		case "/ok.zip":
			body = zipBytes
		case "/traversal.tar.zst":
			body = traversalTar
		case "/symlink.tar.zst":
			body = symlinkTar
		case "/traversal.zip":
			body = traversalZip
		default:
			return managerResponse(r, http.StatusNotFound, strings.NewReader("missing")), nil
		}
		resp := managerResponse(r, http.StatusOK, bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		return resp, nil
	})}

	// 1. Streaming .tar.zst extraction + exact archive SHA-256 verification.
	destTar := filepath.Join(dir, "out_tar.sqlite")
	res, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "tar.zst",
		DownloadURL: "https://cdn.mangabaka.example/ok.tar.zst",
		SHA256:      tarSHA,
	}, destTar, 0, nil)
	if err != nil {
		t.Fatalf("DownloadAndExtractMangaBakaSQLite tar.zst: %v", err)
	}
	if res.DownloadSHA256 != tarSHA || res.DecompressedBytes != int64(len(rawSQLite)) {
		t.Fatalf("unexpected tar.zst result: %+v", res)
	}

	// 2. SHA-256 mismatch rejected cleanly.
	if _, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "tar.zst",
		DownloadURL: "https://cdn.mangabaka.example/ok.tar.zst",
		SHA256:      strings.Repeat("f", 64),
	}, filepath.Join(dir, "bad_sha.sqlite"), 0, nil); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}

	// 3. Fallback .zip extraction succeeds.
	destZip := filepath.Join(dir, "out_zip.sqlite")
	if _, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "zip",
		DownloadURL: "https://cdn.mangabaka.example/ok.zip",
		SHA256:      zipSHA,
	}, destZip, 0, nil); err != nil {
		t.Fatalf("DownloadAndExtractMangaBakaSQLite zip: %v", err)
	}

	// 4. Tar path traversal & symlink & zip path traversal rejected.
	if _, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "tar.zst",
		DownloadURL: "https://cdn.mangabaka.example/traversal.tar.zst",
		SHA256:      traversalSHA,
	}, filepath.Join(dir, "trav.sqlite"), 0, nil); err == nil {
		t.Fatal("expected tar path traversal rejection")
	}
	if _, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "tar.zst",
		DownloadURL: "https://cdn.mangabaka.example/symlink.tar.zst",
		SHA256:      symlinkSHA,
	}, filepath.Join(dir, "sym.sqlite"), 0, nil); err == nil {
		t.Fatal("expected tar symlink rejection")
	}
	if _, err := DownloadAndExtractMangaBakaSQLite(t.Context(), client, MangaBakaSnapshot{
		Format:      "zip",
		DownloadURL: "https://cdn.mangabaka.example/traversal.zip",
		SHA256:      traversalZipSHA,
	}, filepath.Join(dir, "trav_zip.sqlite"), 0, nil); err == nil {
		t.Fatal("expected zip path traversal rejection")
	}
}

func TestMangaBakaV2BuildSearchQueryPlansAndMapping(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "mangabaka.sqlite")
	sidecarPath := filepath.Join(dir, "mangabaka.index.db")
	createMangaBakaFixtureSQLite(t, upstreamPath, true)
	assertExtmetaNoSQLiteStat1(t, upstreamPath)

	cfg := extmetaPlanGateConfig(dir)
	cfg.LargeTables = append(cfg.LargeTables, "series", "series_titles")
	tr := testsqlplan.NewSession(t, cfg)

	probe, err := ProbeSQLiteFile(ctx, upstreamPath)
	if err != nil {
		t.Fatalf("ProbeSQLiteFile: %v", err)
	}
	if probe.Format != SchemaMangaBakaV2 || probe.EntryCount != 5 {
		t.Fatalf("probe = %+v, want format=mangabaka_v2 entryCount=5", probe)
	}

	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaMangaBakaV2, nil); err != nil {
		t.Fatalf("BuildSidecarIndex(mangabaka_v2): %v", err)
	}
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	store, err := OpenSidecarStore(BuiltinMangaBakaSourceID, upstreamPath, sidecarPath, SchemaMangaBakaV2)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer store.Close()

	// Merged row (105) must be excluded -> 4 active entries.
	if store.EntryCount() != 4 {
		t.Fatalf("EntryCount = %d, want 4", store.EntryCount())
	}

	// Recall via English, Romaji, Native, and series_titles synonym.
	for _, query := range []string{"Frieren: Beyond Journey's End", "Sousou no Frieren", "葬送のフリーレン", "葬送的芙莉莲"} {
		hits, err := store.searchWithPlanForAutoMatch(ctx, []string{query}, nil, []string{query}, 5, false)
		if err != nil || len(hits) == 0 || hits[0].EntryID != "101" {
			t.Fatalf("query %q -> hits=%+v err=%v, want 101", query, hits, err)
		}
	}

	// Verify 4-level content_rating mapping.
	checkRating := func(id string, wantNSFW bool, wantAge *int) {
		t.Helper()
		entry, err := store.GetEntry(ctx, id)
		if err != nil {
			t.Fatalf("GetEntry(%s): %v", id, err)
		}
		if entry.IsNSFW != wantNSFW {
			t.Fatalf("entry %s IsNSFW = %v, want %v", id, entry.IsNSFW, wantNSFW)
		}
		if (entry.AgeRating == nil) != (wantAge == nil) || (wantAge != nil && *entry.AgeRating != *wantAge) {
			t.Fatalf("entry %s AgeRating = %v, want %v", id, entry.AgeRating, wantAge)
		}
	}
	age15, age18 := 15, 18
	checkRating("101", false, nil)
	checkRating("102", false, &age15)
	checkRating("103", true, &age18)
	checkRating("104", true, &age18)

	// Verify cross-site links -> ComicInfo.xml <Web> & dynamic TitlePreference projection.
	entry101, err := store.GetEntry(ctx, "101")
	if err != nil {
		t.Fatal(err)
	}
	for _, prefCase := range []struct {
		pref string
		want string
	}{
		{MangaBakaTitlePrefEnOfficial, "Frieren: Beyond Journey's End"},
		{MangaBakaTitlePrefRomaji, "Sousou no Frieren"},
		{MangaBakaTitlePrefNative, "葬送のフリーレン"},
	} {
		meta := externalMetadata(database.MetadataSource{
			ID:         BuiltinMangaBakaSourceID,
			SchemaType: SchemaMangaBakaV2,
			TitleMode:  prefCase.pref,
		}, entry101, "auto", 1.0, "Frieren", nil)
		if meta.Title != prefCase.want {
			t.Fatalf("pref %q: title = %q, want %q", prefCase.pref, meta.Title, prefCase.want)
		}
		if len(meta.Authors) != 2 || meta.Authors[0].Role != "writer" || meta.Authors[1].Role != "penciller" {
			t.Fatalf("unexpected authors roles: %+v", meta.Authors)
		}
		if prefCase.pref == MangaBakaTitlePrefEnOfficial {
			xmlBytes, err := BuildComicInfoXML(ComicInfoBuildInput{
				Series: meta.Title,
				Links:  meta.Links,
			})
			if err != nil {
				t.Fatalf("BuildComicInfoXML: %v", err)
			}
			xmlStr := string(xmlBytes)
			for _, wantURL := range []string{
				"https://mangabaka.org/101",
				"https://anilist.co/manga/118586",
				"https://myanimelist.net/manga/126287",
				"https://www.mangaupdates.com/series/165944",
			} {
				if !strings.Contains(xmlStr, wantURL) {
					t.Fatalf("ComicInfo.xml <Web> missing %q:\n%s", wantURL, xmlStr)
				}
			}
		}
	}

	tr.AssertNoViolations(t)

	// Also verify unindexed series_titles fallback preload during BuildSidecarIndex.
	unindexedPath := filepath.Join(dir, "mangabaka_unindexed.sqlite")
	unindexedSidecar := filepath.Join(dir, "mangabaka_unindexed.index.db")
	createMangaBakaFixtureSQLite(t, unindexedPath, false)
	if err := BuildSidecarIndex(ctx, unindexedPath, unindexedSidecar, SchemaMangaBakaV2, nil); err != nil {
		t.Fatalf("BuildSidecarIndex(unindexed series_titles): %v", err)
	}
	uStore, err := OpenSidecarStore("mb-unindexed", unindexedPath, unindexedSidecar, SchemaMangaBakaV2)
	if err != nil {
		t.Fatal(err)
	}
	defer uStore.Close()
	uHits, err := uStore.SearchByTitle(ctx, "葬送的芙莉莲", 5)
	if err != nil || len(uHits) == 0 || uHits[0].EntryID != "101" {
		t.Fatalf("unindexed series_titles preload recall failed: %+v err=%v", uHits, err)
	}
}

func TestManagerMangaBakaBuiltinLifecycle(t *testing.T) {
	dir := t.TempDir()
	srcSQLite := filepath.Join(dir, "mb.sqlite")
	createMangaBakaFixtureSQLite(t, srcSQLite, true)
	rawSQLite, err := os.ReadFile(srcSQLite)
	if err != nil {
		t.Fatal(err)
	}
	tarBytes, tarSHA := buildTarZstdArchive(t, map[string][]byte{"series.sqlite": rawSQLite}, nil)

	manifestBytes, _ := json.Marshal(map[string]any{
		"days": []map[string]any{
			{
				"date": "2027-01-01",
				"files": []map[string]any{
					{
						"name":   "series.sqlite.tar.zst",
						"url":    "https://cdn.mangabaka.example/series.sqlite.tar.zst",
						"sha256": tarSHA,
						"size":   len(tarBytes),
					},
				},
			},
		},
	})

	var downloadHits int
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v2/database/manifest.json":
			return managerResponse(r, http.StatusOK, bytes.NewReader(manifestBytes)), nil
		case "/series.sqlite.tar.zst":
			downloadHits++
			resp := managerResponse(r, http.StatusOK, bytes.NewReader(tarBytes))
			resp.ContentLength = int64(len(tarBytes))
			return resp, nil
		default:
			return managerResponse(r, http.StatusNotFound, strings.NewReader("missing")), nil
		}
	})}

	_, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
	m.SetMangaBakaManifestURLForTest("https://api.mangabaka.example/v2/database/manifest.json")

	ctx := t.Context()
	st0, err := m.MangaBakaStatus(ctx)
	if err != nil {
		t.Fatalf("initial MangaBakaStatus: %v", err)
	}
	if st0.Installed || st0.TitlePreference != MangaBakaTitlePrefEnOfficial || !st0.ImportCovers {
		t.Fatalf("unexpected initial status: %+v", st0)
	}

	// Update title preference before first sync.
	romaji := MangaBakaTitlePrefRomaji
	stCfg, err := m.UpdateMangaBakaConfig(ctx, MangaBakaConfigUpdate{TitlePreference: &romaji})
	if err != nil || stCfg.TitlePreference != MangaBakaTitlePrefRomaji {
		t.Fatalf("UpdateMangaBakaConfig: %+v err=%v", stCfg, err)
	}

	// One-click sync downloads .tar.zst, verifies SHA-256, builds FTS5 sidecar.
	run, err := m.StartMangaBakaSync(ctx, false)
	if err != nil {
		t.Fatalf("StartMangaBakaSync: %v", err)
	}
	waitForSyncDone := func(runID string) SyncRun {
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
	done1 := waitForSyncDone(run.ID)
	if done1.Status != "success" {
		t.Fatalf("first sync status = %+v", done1)
	}

	st1, err := m.MangaBakaStatus(ctx)
	if err != nil || !st1.Installed || !st1.Ready || st1.EntryCount != 4 || st1.TitlePreference != MangaBakaTitlePrefRomaji {
		t.Fatalf("post-sync status = %+v err=%v", st1, err)
	}
	if downloadHits != 1 {
		t.Fatalf("downloadHits = %d, want 1", downloadHits)
	}

	// Second non-forced sync with identical SHA-256 skips download cleanly.
	run2, err := m.StartMangaBakaSync(ctx, false)
	if err != nil {
		t.Fatalf("second StartMangaBakaSync: %v", err)
	}
	done2 := waitForSyncDone(run2.ID)
	if done2.Status != "skipped" || downloadHits != 1 {
		t.Fatalf("second sync = %+v downloadHits=%d, want skipped & 1", done2, downloadHits)
	}

	// Delete built-in MangaBaka cleanly removes DB row and artifacts.
	if err := m.DeleteMangaBaka(ctx); err != nil {
		t.Fatalf("DeleteMangaBaka: %v", err)
	}
	stDel, err := m.MangaBakaStatus(ctx)
	if err != nil || stDel.Installed || stDel.Ready {
		t.Fatalf("post-delete status = %+v err=%v", stDel, err)
	}
}

func TestImportConfiguredSQLiteAcceptsMangaBakaTitleModeAndNormalizesMismatch(t *testing.T) {
	dir := t.TempDir()
	_, m, _ := newTestManager(t, ManagerOptions{})

	// 1. Streaming upload of a MangaBaka v2 SQLite with romaji titleMode before schema probe must succeed.
	mbPath := filepath.Join(dir, "upload_mb.sqlite")
	createMangaBakaFixtureSQLite(t, mbPath, true)
	mbBytes, err := os.ReadFile(mbPath)
	if err != nil {
		t.Fatalf("ReadFile mb: %v", err)
	}
	nameMB := "Uploaded MangaBaka"
	modeRomaji := MangaBakaTitlePrefRomaji
	savedMB, err := m.ImportConfiguredSQLite(t.Context(), "", "mangabaka.sqlite", bytes.NewReader(mbBytes), SourceConfig{
		Name:      &nameMB,
		TitleMode: &modeRomaji,
	}, nil)
	if err != nil {
		t.Fatalf("ImportConfiguredSQLite(mangabaka_v2, romaji) failed: %v", err)
	}
	if savedMB.SchemaType != SchemaMangaBakaV2 || savedMB.TitleMode != MangaBakaTitlePrefRomaji || !savedMB.Ready {
		t.Fatalf("unexpected uploaded MangaBaka source: %+v", savedMB)
	}

	// 2. Streaming upload of a gallery_v1 SQLite with en_official titleMode normalizes cleanly to zh_clean.
	galBytes := createMinimalGallerySQLiteBytes(t)
	nameGal := "Uploaded Gallery"
	modeEN := MangaBakaTitlePrefEnOfficial
	savedGal, err := m.ImportConfiguredSQLite(t.Context(), "", "gallery.sqlite", bytes.NewReader(galBytes), SourceConfig{
		Name:      &nameGal,
		TitleMode: &modeEN,
	}, nil)
	if err != nil {
		t.Fatalf("ImportConfiguredSQLite(gallery_v1, en_official) failed: %v", err)
	}
	if savedGal.SchemaType != SchemaGalleryV1 || savedGal.TitleMode != "zh_clean" || !savedGal.Ready {
		t.Fatalf("unexpected uploaded Gallery source: %+v", savedGal)
	}

	// 3. Streaming upload of an openmeta SQLite with en_official titleMode normalizes cleanly away from MangaBaka mode.
	omBytes, _ := createSimpleOpenMetaSQLiteBytes(t, "Batman")
	nameOM := "Uploaded OpenMeta"
	savedOM, err := m.ImportConfiguredSQLite(t.Context(), "", "openmeta.sqlite", bytes.NewReader(omBytes), SourceConfig{
		Name:      &nameOM,
		TitleMode: &modeEN,
	}, nil)
	if err != nil {
		t.Fatalf("ImportConfiguredSQLite(openmeta, en_official) failed: %v", err)
	}
	if savedOM.SchemaType != SchemaMangaAlphaMetaV1 || savedOM.TitleMode != "zh_clean" || !savedOM.Ready {
		t.Fatalf("unexpected uploaded OpenMeta source: %+v", savedOM)
	}

	// 4. Explicit unknown titleMode is still rejected before reading stream.
	badMode := "invalid_mode_xyz"
	if _, err := m.ImportConfiguredSQLite(t.Context(), "", "openmeta.sqlite", bytes.NewReader(omBytes), SourceConfig{
		Name:      &nameOM,
		TitleMode: &badMode,
	}, nil); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for unknown titleMode, got %v", err)
	}
}
