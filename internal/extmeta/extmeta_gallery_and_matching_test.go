package extmeta

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	_ "modernc.org/sqlite"
)

func TestTagDictionaryModesAndConcurrency(t *testing.T) {
	t.Parallel()

	rawJSON := []byte(`{
		"data": [
			{
				"namespace": "female",
				"data": {
					"glasses": {"name": "眼镜"},
					"schoolgirl uniform": {"name": "水手服"}
				}
			},
			{
				"namespace": "other",
				"data": {
					"full color": {"name": "全彩"}
				}
			}
		]
	}`)

	dictPlain, err := ParseTagDictionary(bytes.NewReader(rawJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary plain: %v", err)
	}

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(rawJSON)
	_ = gw.Close()
	dictGZ, err := ParseTagDictionary(bytes.NewReader(gzBuf.Bytes()))
	if err != nil {
		t.Fatalf("ParseTagDictionary gzip: %v", err)
	}
	if dictPlain.Len() != 3 || dictGZ.Len() != 3 {
		t.Fatalf("expected 3 entries, got plain=%d gz=%d", dictPlain.Len(), dictGZ.Len())
	}

	if got := dictGZ.Translate("female:glasses", ModeZH); got != "眼镜" {
		t.Fatalf("ModeZH translated=%q, want 眼镜", got)
	}
	if got := dictGZ.Translate("female:unknown", ModeZH); got != "female:unknown" {
		t.Fatalf("ModeZH fallback=%q, want female:unknown", got)
	}
	if got := dictGZ.Translate("female:glasses", ModeBilingual); got != "眼镜 (female:glasses)" {
		t.Fatalf("ModeBilingual=%q", got)
	}
	if got := dictGZ.Translate("female:glasses", ModeRaw); got != "female:glasses" {
		t.Fatalf("ModeRaw=%q", got)
	}

	list := dictGZ.TranslateList([]string{"female:glasses", "female:glasses", "other:full color", "untranslated"}, ModeZH)
	if len(list) != 3 || list[0] != "眼镜" || list[1] != "全彩" || list[2] != "untranslated" {
		t.Fatalf("unexpected TranslateList: %+v", list)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = dictGZ.Translate("female:glasses", ModeBilingual)
				_ = dictGZ.TranslateList([]string{"glasses", "other:full color"}, ModeZH)
			}
		}()
	}
	wg.Wait()
}
func TestManagerCoverChecksSidecarEvenWhenSeriesNSFWIsLockedOff(t *testing.T) {
	ctx := t.Context()
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	var requests int
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		return managerResponse(r, http.StatusOK, bytes.NewReader(png)), nil
	})}
	store, m, root := newTestManager(t, ManagerOptions{})
	covers, err := NewCoverService(CoverConfig{DataDir: root, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	m.covers = covers
	seedMetadataLibrary(t, store, "main", true)
	seedMetadataSeries(t, store, "series", "main", "Blue River")
	upstream := filepath.Join(root, "upstream.sqlite")
	createManagerGallery(t, upstream, "Blue River")
	src := addManagerSource(t, m, database.MetadataSource{Name: "Catalog", Kind: KindOfflineSQLite, LocalPath: upstream})
	syncManagerFixture(t, m, src, false, "success")

	const coverURL = "https://cover.example.test/cover.png"
	if err := store.SaveSeriesMetadata(ctx, database.SeriesMetadata{
		SeriesID: "series", ExtSourceID: src.ID, ExtEntryID: "102", ExtCoverURL: coverURL, NSFWLock: true,
	}); err != nil {
		t.Fatal(err)
	}
	meta := readMetadata(t, store, "series")
	if meta.IsNSFW || !meta.NSFWLock {
		t.Fatalf("series fixture did not lock off the NSFW flag: %+v", meta)
	}
	allowed := database.WithUserScope(ctx, database.UserScope{UserID: "allowed", AllowNSFW: true, ShowNSFW: true})
	restricted := database.WithUserScope(ctx, database.UserScope{UserID: "restricted"})
	raw, mediaType, err := m.FetchCover(allowed, meta.ExtSourceID, meta.ExtEntryID, meta.ExtCoverURL)
	if err != nil || mediaType != "image/png" || !bytes.Equal(raw, png) {
		t.Fatalf("allowed cover: media type = %q, err = %v", mediaType, err)
	}
	for _, entryID := range []string{meta.ExtEntryID, "999"} {
		raw, mediaType, err := m.FetchCover(restricted, meta.ExtSourceID, entryID, meta.ExtCoverURL)
		if !errors.Is(err, ErrUnavailable) || raw != nil || mediaType != "" || requests != 1 {
			t.Fatalf("restricted cover %q: bytes = %x, media type = %q, requests = %d, err = %v", entryID, raw, mediaType, requests, err)
		}
	}
	if _, _, err := m.FetchCover(restricted, src.ID, "101", coverURL); err != nil || requests != 2 {
		t.Fatalf("safe cover: requests = %d, err = %v", requests, err)
	}
}
func TestForceScrapePreservesProtectedBindings(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	bgm, err := bangumi.NewService(store, filepath.Join(root, "bangumi"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.Close()
		bgm.Close()
	})
	var contents bytes.Buffer
	archive := zip.NewWriter(&contents)
	subjects, err := archive.Create("subject.jsonlines")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(subjects, `{"id":100,"type":1,"platform":1001,"name":"Blue River","series":true}`); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	dumpPath := filepath.Join(root, "fixture.zip")
	if err := os.WriteFile(dumpPath, contents.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bgm.ImportArchiveZip(ctx, dumpPath, "fixture.zip", "2026-11-25T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	waitBangumiArchiveBooksSynced(t, store)
	seedMetadataLibrary(t, store, "main", true)
	upstream := filepath.Join(root, "upstream.sqlite")
	createManagerGallery(t, upstream, "Blue River")
	src := addManagerSource(t, m, database.MetadataSource{Name: "Catalog", Kind: KindOfflineSQLite, LocalPath: upstream})
	syncManagerFixture(t, m, src, false, "success")
	if _, err := m.SetLibrarySources(ctx, "main", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	legacyID := int64(42)
	protected := []database.SeriesMetadata{
		{SeriesID: "legacy-bangumi", BgmSubjectID: &legacyID},
		{SeriesID: "legacy-external", ExtSourceID: src.ID, ExtEntryID: "102"},
		{SeriesID: "manual", BgmSubjectID: &legacyID, MatchOrigin: "manual"},
		{SeriesID: "agent", ExtSourceID: src.ID, ExtEntryID: "102", MatchOrigin: "agent"},
	}
	assertProtected := func() {
		t.Helper()
		for _, want := range protected {
			got := readMetadata(t, store, want.SeriesID)
			if want.SeriesID == "legacy-bangumi" {
				want.ExtSourceID, want.ExtEntryID = src.ID, "101"
			}
			if got.ExtSourceID != want.ExtSourceID || got.ExtEntryID != want.ExtEntryID || got.MatchOrigin != want.MatchOrigin ||
				got.ScrapeStatus != database.ScrapeStatusMatched || (want.BgmSubjectID != nil && (got.BgmSubjectID == nil || *got.BgmSubjectID != legacyID)) {
				t.Fatalf("protected binding changed: %+v", got)
			}
		}
	}
	for _, meta := range append(slices.Clone(protected), database.SeriesMetadata{SeriesID: "automatic", BgmSubjectID: &legacyID, MatchOrigin: "auto"}) {
		seedMetadataSeries(t, store, meta.SeriesID, "main", "Blue River")
		meta.ScrapeStatus = database.ScrapeStatusMatched
		if err := store.SaveSeriesMetadata(ctx, meta); err != nil {
			t.Fatal(err)
		}
	}

	extRun, err := m.StartMultiScrape(ctx, "main", bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatal(err)
	}
	waitForManager(t, func() bool { return m.ScrapeRuns()[0].CompletedAt != "" })
	if done := m.ScrapeRuns()[0]; done.ID != extRun.ID || done.Status != "success" || done.TotalSeries != 3 ||
		done.Matched != 3 || done.LibraryName != "main" || done.CurrentSeries != "Blue River" {
		t.Fatalf("external force scrape = %+v", done)
	}
	assertProtected()
	if meta := readMetadata(t, store, "automatic"); meta.ExtSourceID != src.ID || meta.ExtEntryID != "101" || meta.MatchOrigin != "auto" {
		t.Fatalf("external force scrape did not update automatic binding: %+v", meta)
	}
	bgmRun, err := bgm.StartBatchWithMode(ctx, "main", bangumi.ScrapeModeForce)
	if err != nil {
		t.Fatal(err)
	}
	waitForManager(t, func() bool {
		bgmRun, err = bgm.Run(ctx, bgmRun.ID)
		if err != nil {
			t.Fatal(err)
		}
		return bgmRun.CompletedAt != nil
	})
	if bgmRun.Status != "success" || bgmRun.SkippedCount != len(protected) || bgmRun.MatchedCount != 1 || bgmRun.FailedCount != 0 {
		t.Fatalf("Bangumi force scrape = %+v", bgmRun)
	}
	assertProtected()
	if meta := readMetadata(t, store, "automatic"); meta.BgmSubjectID == nil || *meta.BgmSubjectID != 100 || meta.MatchOrigin != "auto" {
		t.Fatalf("Bangumi force scrape did not update automatic binding: %+v", meta)
	}
	cleared, err := m.ClearSeriesExternal(ctx, "automatic")
	if err != nil || cleared.BgmSubjectID == nil || *cleared.BgmSubjectID != 100 || cleared.ScrapeStatus != database.ScrapeStatusMatched {
		t.Fatalf("external unbind changed Bangumi metadata: %+v, err = %v", cleared, err)
	}
}
func TestManagerCandidateSourceAndTagDisplay(t *testing.T) {
	ctx := t.Context()
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		return managerResponse(r, http.StatusOK, strings.NewReader(
			`{"data":[{"namespace":"topic","data":{"glasses":{"name":"眼镜"}}}]}`)), nil
	})}
	store, m, root := newTestManager(t, ManagerOptions{HTTPClient: client})
	seedMetadataLibrary(t, store, "main", true)
	seedMetadataSeries(t, store, "series", "main", "Blue River")
	upstream := filepath.Join(root, "upstream.sqlite")
	createManagerGallery(t, upstream, "Blue River")
	dict := addManagerSource(t, m, database.MetadataSource{Name: "Dictionary", Kind: KindTagDictionary, DownloadURL: "https://example.test/tags.json"})
	src := addManagerSource(t, m, database.MetadataSource{Name: "Catalog", Kind: KindOfflineSQLite, LocalPath: upstream, TagDictSourceID: dict.ID})
	syncManagerFixture(t, m, dict, false, "success")
	syncManagerFixture(t, m, src, false, "success")
	syncs := m.Syncs()
	index := slices.IndexFunc(syncs, func(run SyncRun) bool { return run.SourceID == src.ID })
	if index < 0 {
		t.Fatalf("missing gallery sync in %+v", syncs)
	}
	if run := syncs[index]; run.Phase != "syncing" || run.Indexed != 2 || run.IndexedEntries != run.Indexed {
		t.Fatalf("sync progress = %+v", run)
	}
	for _, tc := range []struct{ query, mode, tag string }{
		{"101", "zh", "眼镜"},
		{"Blue River", "bilingual", "眼镜 (topic:glasses)"},
		{"101", "raw", "topic:glasses"},
	} {
		if _, err := m.UpdateSourceConfig(ctx, src.ID, SourceConfig{TagDisplayMode: &tc.mode}); err != nil {
			t.Fatal(err)
		}
		found, err := m.SearchCandidates(ctx, "series", src.ID, tc.query)
		if err != nil || found.SourceID != src.ID {
			t.Fatalf("candidate search = %+v, err = %v", found, err)
		}
		hits := found.Candidates.([]*Entry)
		if len(hits) != 1 || hits[0].SourceID != src.ID || !slices.Equal(hits[0].Tags, []string{tc.tag}) {
			t.Fatalf("candidates for %s = %+v", tc.mode, hits)
		}
	}
}
func TestManagerOnlineEnrichReportsOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		body    string
		matched int
		failed  int
	}{
		{"matched", http.StatusOK, `{"entryId":"1","title":"Blue River"}`, 1, 0},
		{"unmatched", http.StatusNoContent, "", 0, 0},
		{"failed", http.StatusBadGateway, "", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
				return managerResponse(r, tc.code, strings.NewReader(tc.body)), nil
			})}
			store, m, _ := newTestManager(t, ManagerOptions{HTTPClient: client})
			seedMetadataLibrary(t, store, "main", true)
			seedMetadataSeries(t, store, "series", "main", "Blue River")
			addManagerSource(t, m, database.MetadataSource{Name: "Online", Kind: KindOfflineSQLite, OnlineEnabled: true, OnlineAPIURL: "https://source.example.test/suggest"})
			run, err := m.StartMultiScrape(t.Context(), "main", "force", true)
			if err != nil {
				t.Fatal(err)
			}
			waitForManager(t, func() bool { return m.ScrapeRuns()[0].CompletedAt != "" })
			status := m.OnlineEnrichStatus()
			if status.RunID != run.ID || status.Running || status.CircuitOpen || status.Processed != 1 ||
				status.Matched != tc.matched || status.Failed != tc.failed || (status.LastError != "") != (tc.failed != 0) {
				t.Fatalf("online status = %+v", status)
			}
		})
	}
}
func TestExtMetaStripArchiveExtBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip", "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]"},
		{"Manga Volume.kepub.epub", "Manga Volume"},
		{"Manga Volume.KEPUB.EPUB", "Manga Volume"},
		{"Manga Volume.epub", "Manga Volume"},
		{"Manga Volume.kepub", "Manga Volume"},
		{"Manga Volume.azw3", "Manga Volume"},
		{"Manga Volume.cbz", "Manga Volume"},
		{"Manga Volume.zip.cbz", "Manga Volume.zip"},
		{"Vol.01", "Vol.01"},
		{"D.Gray-man", "D.Gray-man"},
		{".hack", ".hack"},
		{".hack//SIGN", ".hack//SIGN"},
		{".hack//SIGN.zip", ".hack//SIGN"},
	} {
		if got := StripArchiveExt(tc.in); got != tc.want {
			t.Errorf("StripArchiveExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := stripBookArchiveExt(tc.in); got != tc.want {
			t.Errorf("stripBookArchiveExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
func TestGalleryMagazineIssue200StressExactMatchAndGlobalRanking(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "bavel-stress.sqlite")
	db, err := sql.Open("sqlite", upstream)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, db, `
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
`)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid)
VALUES(?,?,?,?, 'Manga', '', ?, 0, 0, 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	// Seed 200+ issues across 2006..2025 (excluding 2020-03 and 2020-07 inserted explicitly below).
	var gid int64 = 1000000
	otherCount := 0
	for year := 2006; year <= 2025; year++ {
		for month := 1; month <= 12; month++ {
			if year == 2020 && (month == 3 || month == 7) {
				continue
			}
			gid++
			otherCount++
			title := fmt.Sprintf("COMIC BAVEL %04d-%02d [Digital]", year, month)
			titleJPN := fmt.Sprintf("COMIC BAVEL %04d年%d月号 [DL版]", year, month)
			if _, err := stmt.ExecContext(ctx, gid, "tok", title, titleJPN, 4.85); err != nil {
				t.Fatal(err)
			}
		}
	}
	if otherCount < 200 {
		t.Fatalf("expected >= 200 other issues, seeded %d", otherCount)
	}
	// Interference entry #1558474 (2020-03, rating 4.8).
	if _, err := stmt.ExecContext(ctx, int64(1558474), "tok03",
		"COMIC BAVEL 2020-03 [Digital]",
		"COMIC BAVEL 2020年3月号 [DL版]",
		4.8); err != nil {
		t.Fatal(err)
	}
	// Seed 30 high-rated (4.9) variants for the SAME issue 2020-07.
	july2020IDs := map[string]bool{"3749394": true}
	bestModifierVariantIDs := map[string]bool{}
	for i := 0; i < 30; i++ {
		variantGID := 3800000 + int64(i)
		idStr := fmt.Sprintf("%d", variantGID)
		july2020IDs[idStr] = true
		var title, titleJPN string
		switch {
		case i < 5:
			// Matches all 3 modifiers + 1 extra group tag (rating 4.9 > target 4.4).
			title = fmt.Sprintf("COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital] [Group%d]", i)
			titleJPN = fmt.Sprintf("COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版] [Group%d]", i)
			bestModifierVariantIDs[idStr] = true
		case i < 12:
			// Matches 2 modifiers (Chinese + Digital).
			title = fmt.Sprintf("COMIC BAVEL 2020-07 [Chinese] [Digital] [Scan%d]", i)
			titleJPN = fmt.Sprintf("COMIC BAVEL 2020年7月号 [中国翻訳] [DL版] [Scan%d]", i)
		case i < 20:
			// Matches 1 modifier (Digital) + English.
			title = fmt.Sprintf("COMIC BAVEL 2020-07 [English] [Digital] [En%d]", i)
			titleJPN = fmt.Sprintf("COMIC BAVEL 2020年7月号 [英訳] [DL版] [En%d]", i)
		default:
			// Matches 1 modifier (Digital only).
			title = fmt.Sprintf("COMIC BAVEL 2020-07 [Digital] [Raw%d]", i)
			titleJPN = fmt.Sprintf("COMIC BAVEL 2020年7月号 [DL版] [Raw%d]", i)
		}
		if _, err := stmt.ExecContext(ctx, variantGID, "tok07", title, titleJPN, 4.9); err != nil {
			t.Fatal(err)
		}
	}
	// Target entry #3749394 with lower rating (4.4) but verbatim title_jpn match.
	if _, err := stmt.ExecContext(ctx, int64(3749394), "toktarget",
		"COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]",
		"COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]",
		4.4); err != nil {
		t.Fatal(err)
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Bavel Stress Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-verbatim", "lib", "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip")
	seedMetadataSeries(t, store, "s-en", "lib", "COMIC BAVEL 2020-07.cbz")
	seedMetadataSeries(t, store, "s-jp", "lib", "COMIC BAVEL 2020年7月号.epub")
	seedMetadataSeries(t, store, "s-kepub", "lib", "COMIC BAVEL 2020年07月号.kepub.epub")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 4 {
		t.Fatalf("auto scrape run = %+v, want 4 matched", run)
	}

	// 1. Verbatim .zip input MUST precisely bind #3749394 despite rating 4.4 < 4.9.
	if meta := readMetadata(t, store, "s-verbatim"); meta.ExtEntryID != "3749394" {
		t.Fatalf("s-verbatim bound %q, want 3749394", meta.ExtEntryID)
	}
	// 2. EN / tagless JP / zero-padded .kepub.epub MUST bind 2020-07, never 2020-03.
	for _, sid := range []string{"s-en", "s-jp", "s-kepub"} {
		meta := readMetadata(t, store, sid)
		if !july2020IDs[meta.ExtEntryID] {
			t.Fatalf("%s bound %q (non-2020-07 entry!)", sid, meta.ExtEntryID)
		}
		if meta.ExtEntryID == "1558474" {
			t.Fatalf("%s falsely bound 2020-03 entry #1558474", sid)
		}
	}

	// 3. Manual SearchCandidates with verbatim .zip query (and empty query using series.Name):
	//    #1 MUST be #3749394, #2 MUST be a 3-modifier-overlap 2020-07 variant, all Top 20 MUST be 2020-07.
	for _, q := range []string{"COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip", ""} {
		res, err := m.SearchCandidates(ctx, "s-verbatim", src.ID, q)
		if err != nil {
			t.Fatalf("SearchCandidates(%q): %v", q, err)
		}
		cands := res.Candidates.([]*Entry)
		if len(cands) != 20 {
			t.Fatalf("SearchCandidates(%q) len = %d, want 20", q, len(cands))
		}
		if cands[0].EntryID != "3749394" {
			t.Fatalf("SearchCandidates(%q) #1 = %q (%q), want 3749394", q, cands[0].EntryID, cands[0].TitleAlt)
		}
		if !bestModifierVariantIDs[cands[1].EntryID] {
			t.Fatalf("SearchCandidates(%q) #2 = %q (%q), expected high modifier-overlap 2020-07 variant", q, cands[1].EntryID, cands[1].Title)
		}
		for i, cand := range cands {
			if !july2020IDs[cand.EntryID] {
				t.Fatalf("SearchCandidates(%q) rank %d leaked non-2020-07 entry %q (%q)", q, i+1, cand.EntryID, cand.Title)
			}
		}
	}

	// 4. Manual SearchCandidates for EN "COMIC BAVEL 2020-07.cbz" & tagless JP "COMIC BAVEL 2020年7月号.epub":
	//    ONLY 2020-07 entries, ZERO 2020-03 entries!
	for _, q := range []string{"COMIC BAVEL 2020-07.cbz", "COMIC BAVEL 2020年7月号.epub"} {
		res, err := m.SearchCandidates(ctx, "s-en", src.ID, q)
		if err != nil {
			t.Fatalf("SearchCandidates(%q): %v", q, err)
		}
		cands := res.Candidates.([]*Entry)
		if len(cands) != 20 {
			t.Fatalf("SearchCandidates(%q) len = %d, want 20", q, len(cands))
		}
		for i, cand := range cands {
			if !july2020IDs[cand.EntryID] {
				t.Fatalf("SearchCandidates(%q) rank %d leaked non-2020-07 entry %q (%q)", q, i+1, cand.EntryID, cand.Title)
			}
		}
	}
}
func TestGalleryMagazineIssueCrossScriptNegativeGuardAndExpungedTier1(t *testing.T) {
	ctx := t.Context()

	t.Run("negative guard rejects wrong issue when target issue absent", func(t *testing.T) {
		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "only-march.sqlite")
		createManagerGallery(t, upstream, "COMIC BAVEL 2020-03 [Digital]")
		db, err := sql.Open("sqlite", upstream)
		if err != nil {
			t.Fatal(err)
		}
		execManagerFixture(t, db, `
DELETE FROM gallery;
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (1558474, 't1', 'COMIC BAVEL 2020-03 [Digital]', 'COMIC BAVEL 2020年3月号 [DL版]', 'Manga', 4.8, 0,0,0,0),
  (1558475, 't2', 'COMIC BAVEL 2020-03 [7th] [Digital]', 'COMIC BAVEL 2020年3月号 [7th] [DL版]', 'Manga', 4.9, 0,0,0,0);
`)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		src := addManagerSource(t, m, database.MetadataSource{
			Kind: KindOfflineSQLite, Name: "Only March", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
		})
		syncManagerFixture(t, m, src, false, "success")
		seedMetadataLibrary(t, store, "lib", true)
		if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
			t.Fatal(err)
		}
		seedMetadataSeries(t, store, "s-jp", "lib", "COMIC BAVEL 2020年7月号.zip")
		seedMetadataSeries(t, store, "s-en", "lib", "COMIC BAVEL 2020-07.cbz")

		run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Matched != 0 || run.Unmatched != 2 {
			t.Fatalf("expected 0 matched / 2 unmatched, got %+v", run)
		}
		for _, sid := range []string{"s-jp", "s-en"} {
			if meta := readMetadata(t, store, sid); meta.ExtEntryID != "" {
				t.Fatalf("%s falsely bound to %q when 2020-07 is absent", sid, meta.ExtEntryID)
			}
		}
	})

	t.Run("bidirectional cross-script recall without sidecar rebuild", func(t *testing.T) {
		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "cross-script.sqlite")
		createManagerGallery(t, upstream, "placeholder")
		db, err := sql.Open("sqlite", upstream)
		if err != nil {
			t.Fatal(err)
		}
		execManagerFixture(t, db, `
DELETE FROM gallery;
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (5001, 't1', 'COMIC BAVEL 2020-07 [Digital]', '', 'Manga', 4.5, 0,0,0,0),
  (5002, 't2', '', 'COMIC BAVEL 2021年9月号 [DL版]', 'Manga', 4.5, 0,0,0,0);
`)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		src := addManagerSource(t, m, database.MetadataSource{
			Kind: KindOfflineSQLite, Name: "Cross Script", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
		})
		syncManagerFixture(t, m, src, false, "success")
		seedMetadataLibrary(t, store, "lib", true)
		if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
			t.Fatal(err)
		}
		seedMetadataSeries(t, store, "jp-to-en", "lib", "COMIC BAVEL 2020年7月号.epub")
		seedMetadataSeries(t, store, "en-to-jp", "lib", "COMIC BAVEL 2021-09.cbz")

		run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Matched != 2 {
			t.Fatalf("cross-script scrape = %+v, want 2 matched", run)
		}
		if got := readMetadata(t, store, "jp-to-en").ExtEntryID; got != "5001" {
			t.Fatalf("jp-to-en bound %q, want 5001", got)
		}
		if got := readMetadata(t, store, "en-to-jp").ExtEntryID; got != "5002" {
			t.Fatalf("en-to-jp bound %q, want 5002", got)
		}
	})

	t.Run("expunged tier1 stays first in manual list while auto selects active same-issue tier2", func(t *testing.T) {
		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "expunged-tier1.sqlite")
		createManagerGallery(t, upstream, "placeholder")
		db, err := sql.Open("sqlite", upstream)
		if err != nil {
			t.Fatal(err)
		}
		execManagerFixture(t, db, `
DELETE FROM gallery;
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (3749394, 't1', 'COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]', 'Manga', 4.4, 1,0,0,0),
  (3749999, 't2', 'COMIC BAVEL 2020-07 [Chinese] [Digital]', 'COMIC BAVEL 2020年7月号 [中国翻訳] [DL版]', 'Manga', 4.7, 0,0,0,0),
  (1558475, 't3', 'COMIC BAVEL 2020-03 [7th] [Digital]', 'COMIC BAVEL 2020年3月号 [7th] [DL版]', 'Manga', 4.9, 0,0,0,0);
`)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		src := addManagerSource(t, m, database.MetadataSource{
			Kind: KindOfflineSQLite, Name: "Expunged Tier1", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
		})
		syncManagerFixture(t, m, src, false, "success")
		seedMetadataLibrary(t, store, "lib", true)
		if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
			t.Fatal(err)
		}
		const folder = "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip"
		seedMetadataSeries(t, store, "s-exp", "lib", folder)

		// Manual search: expunged Tier 1 #3749394 MUST appear at #1 so the user is aware of it,
		// followed by active Tier 2 #3749999 at #2 (and never issue-conflicting #1558475 ahead of them).
		res, err := m.SearchCandidates(ctx, "s-exp", src.ID, folder)
		if err != nil {
			t.Fatal(err)
		}
		cands := res.Candidates.([]*Entry)
		if len(cands) < 2 || cands[0].EntryID != "3749394" || cands[1].EntryID != "3749999" {
			t.Fatalf("manual ranking = %+v, want [3749394, 3749999, ...]", cands)
		}

		// Auto-scrape: safely prefers active same-issue edition #3749999 over expunged #3749394.
		run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Matched != 1 {
			t.Fatalf("auto scrape = %+v, want 1 matched", run)
		}
		if got := readMetadata(t, store, "s-exp").ExtEntryID; got != "3749999" {
			t.Fatalf("auto scrape bound %q, want active same-issue 3749999", got)
		}
	})

	t.Run("january issue never collides with oct-dec and demotes conflicting fallback", func(t *testing.T) {
		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "jan-oct.sqlite")
		createManagerGallery(t, upstream, "placeholder")
		db, err := sql.Open("sqlite", upstream)
		if err != nil {
			t.Fatal(err)
		}
		execManagerFixture(t, db, `
DELETE FROM gallery;
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (6001, 't1', 'COMIC BAVEL 2020-01 [Digital]', 'COMIC BAVEL 2020年1月号 [DL版]', 'Manga', 4.2, 0,0,0,0),
  (6010, 't2', 'COMIC BAVEL 2020-10 [Digital]', 'COMIC BAVEL 2020年10月号 [DL版]', 'Manga', 4.9, 0,0,0,0),
  (6011, 't3', 'COMIC BAVEL 2020-11 [Digital]', 'COMIC BAVEL 2020年11月号 [DL版]', 'Manga', 4.9, 0,0,0,0),
  (6012, 't4', 'COMIC BAVEL 2020-12 [Digital]', 'COMIC BAVEL 2020年12月号 [DL版]', 'Manga', 4.9, 0,0,0,0);
`)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		src := addManagerSource(t, m, database.MetadataSource{
			Kind: KindOfflineSQLite, Name: "Jan vs Oct-Dec", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
		})
		syncManagerFixture(t, m, src, false, "success")
		seedMetadataLibrary(t, store, "lib", true)
		if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
			t.Fatal(err)
		}
		seedMetadataSeries(t, store, "s-jan", "lib", "COMIC BAVEL 2020-01.cbz")
		seedMetadataSeries(t, store, "s-dec", "lib", "COMIC BAVEL 2020-12.zip")

		run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Matched != 2 {
			t.Fatalf("jan/dec scrape = %+v, want 2 matched", run)
		}
		if got := readMetadata(t, store, "s-jan").ExtEntryID; got != "6001" {
			t.Fatalf("s-jan bound %q, want 6001", got)
		}
		if got := readMetadata(t, store, "s-dec").ExtEntryID; got != "6012" {
			t.Fatalf("s-dec bound %q, want 6012", got)
		}

		res, err := m.SearchCandidates(ctx, "s-jan", src.ID, "COMIC BAVEL 2020-01.cbz")
		if err != nil {
			t.Fatal(err)
		}
		cands := res.Candidates.([]*Entry)
		if len(cands) == 0 || cands[0].EntryID != "6001" {
			t.Fatalf("manual search for 2020-01 ranked %+v first, want 6001", cands)
		}
	})
}
func TestOpenMetaV2MagazineIssueAlignmentAndConflictBlocking(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "open-v2-mag.sqlite")
	db, err := sql.Open("sqlite", upstream)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, db, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta VALUES ('schema', 'mangaalpha_meta_v2');
CREATE TABLE entries (
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  title_alt TEXT DEFAULT '',
  authors TEXT DEFAULT '[]',
  summary TEXT DEFAULT '',
  tags TEXT DEFAULT '[]',
  category TEXT DEFAULT '',
  cover_url TEXT DEFAULT '',
  rating REAL DEFAULT 0,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER DEFAULT 0,
  extra_json TEXT DEFAULT '{}'
);
INSERT INTO entries(id,title,title_alt,rating,is_nsfw) VALUES
  ('m-03', 'COMIC BAVEL 2020-03 [Digital]', 'COMIC BAVEL 2020年3月号 [DL版]', 4.8, 1),
  ('m-07-hi', 'COMIC BAVEL 2020-07 [Digital]', 'COMIC BAVEL 2020年7月号 [DL版]', 4.9, 1),
  ('m-07-exact', 'COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]', 4.4, 1);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Open V2 Mag", LocalPath: upstream, SchemaType: SchemaMangaAlphaMetaV2,
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-exact", "lib", "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].kepub.epub")
	seedMetadataSeries(t, store, "s-cross", "lib", "COMIC BAVEL 2020-07.cbz")
	seedMetadataSeries(t, store, "s-miss", "lib", "COMIC BAVEL 2020年9月号.zip")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 2 || run.Unmatched != 1 {
		t.Fatalf("open v2 scrape = %+v, want matched=2 unmatched=1", run)
	}
	if got := readMetadata(t, store, "s-exact").ExtEntryID; got != "m-07-exact" {
		t.Fatalf("s-exact bound %q, want m-07-exact", got)
	}
	if got := readMetadata(t, store, "s-cross").ExtEntryID; got != "m-07-hi" && got != "m-07-exact" {
		t.Fatalf("s-cross bound %q, want a 2020-07 entry", got)
	}
	if got := readMetadata(t, store, "s-miss").ExtEntryID; got != "" {
		t.Fatalf("s-miss falsely bound %q when 2020-09 is absent", got)
	}
}
func waitBangumiArchiveBooksSynced(t *testing.T, store *database.Store) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		val, err := store.GetSetting(t.Context(), "bangumi_archive_synced_books_dump")
		if err == nil && strings.TrimSpace(val) != "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for bangumi_archive_synced_books_dump (last err=%v val=%q)", err, val)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func TestRuneBigramDiceSingleRuneSymmetryAndBounds(t *testing.T) {
	cases := []struct {
		a, b string
		want float64
	}{
		{"a", "a", 1.0},
		{"a", "b", 0.0},
		{"a", "aaa", 0.5},
		{"aaa", "a", 0.5},
		{"0", "00", 2.0 / 3.0},
		{"00", "0", 2.0 / 3.0},
		{"猫", "猫猫猫猫", 2.0 / 5.0},
		{"猫猫猫猫", "猫", 2.0 / 5.0},
		{"x", "abc", 0.0},
		{"", "a", 0.0},
	}
	for _, tc := range cases {
		gotAB := runeBigramDice(tc.a, tc.b)
		gotBA := runeBigramDice(tc.b, tc.a)
		if gotAB < 0.0 || gotAB > 1.0 || math.Abs(gotAB-tc.want) > 1e-12 {
			t.Errorf("runeBigramDice(%q, %q) = %v, want %v", tc.a, tc.b, gotAB, tc.want)
		}
		if math.Abs(gotAB-gotBA) > 1e-12 {
			t.Errorf("runeBigramDice not symmetric for (%q, %q): %v vs %v", tc.a, tc.b, gotAB, gotBA)
		}
	}
}
