package extmeta

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func extmetaPlanGateConfig(dir string) testsqlplan.Config {
	return testsqlplan.Config{
		LargeTables: []string{
			"ext_entries",
			"ext_entry_keys",
			"ext_komga_entries",
			"entries",
			"books",
			"book_progress",
			"gallery",
			"torrents",
		},
		FTSTables: []string{
			"ext_fts",
		},
		DSNContains: dir,
	}
}

func assertExtmetaNoSQLiteStat1(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cnt int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE name='sqlite_stat1'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("expected zero sqlite_stat1 on %s (no ANALYZE), got %d", filepath.Base(dbPath), cnt)
	}
}

func TestExtmetaGalleryV1BuildAndSearchQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "gallery.sqlite")
	sidecarPath := filepath.Join(dir, "index.db")

	const sampleSHA1 = "0123456789abcdef0123456789abcdef01234567"
	rows := []patchFixtureGalleryRow{
		{
			gid:      10001,
			title:    "[Starlight Circle (Aoi Sora)] Azure Horizon [Chinese]",
			titleJPN: "[星光社 (青空)] 碧蓝地平线 [中国翻訳]",
			thumb:    "https://covers.example.test/01/23/" + sampleSHA1 + "-250.jpg",
			category: "Non-H",
			tags:     []string{"artist:aoi sora", "group:starlight circle", "language:chinese"},
		},
		{
			gid:      10002,
			title:    "[Silver Wing (Haku)] Crimson Sky Chronicle",
			titleJPN: "[银翼工坊 (白羽)] 绯红苍穹编年史",
			category: "Doujinshi",
			tags:     []string{"artist:haku", "group:silver wing"},
		},
		{
			gid:      10003,
			title:    "[Starlight Circle] Starlight Anthology Vol.03",
			titleJPN: "[星光社] 星光合集 第3号",
			category: "Non-H",
			tags:     []string{"group:starlight circle"},
		},
	}
	for i := 4; i <= 20; i++ {
		rows = append(rows, patchFixtureGalleryRow{
			gid:      int64(10000 + i),
			title:    fmt.Sprintf("[Atelier %02d] Synthetic Gallery Work %02d", i, i),
			titleJPN: fmt.Sprintf("[工房%02d] 合成图库作品%02d", i, i),
			category: "Non-H",
			tags:     []string{fmt.Sprintf("group:atelier %02d", i)},
		})
	}
	createPatchGalleryUpstream(t, upstreamPath, true, rows)
	assertExtmetaNoSQLiteStat1(t, upstreamPath)

	tr := testsqlplan.NewSession(t, extmetaPlanGateConfig(dir))

	// 1. Full sidecar build for gallery_v1.
	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex(gallery_v1): %v", err)
	}
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	// 2. Open SidecarStore and run Tier 1 exact key match + SHA-1 lookup + Tier 2 FTS5 recall.
	store, err := OpenSidecarStore("gallery-plan-gate", upstreamPath, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer store.Close()

	// Tier 1 exact verbatim match (autoMatch short-circuits FTS5 after exact lookup).
	tier1Hits, err := store.searchWithPlanForAutoMatch(
		ctx,
		[]string{"[星光社 (青空)] 碧蓝地平线 [中国翻訳]"},
		[]string{"青空"},
		[]string{"[星光社 (青空)] 碧蓝地平线 [中国翻訳]"},
		5,
		false,
	)
	if err != nil || len(tier1Hits) == 0 || tier1Hits[0].EntryID != "10001" {
		t.Fatalf("Tier 1 gallery exact match = %+v (err=%v), want 10001", tier1Hits, err)
	}

	// Tier 1 thumb SHA-1 lookup.
	shaHits, err := store.LookupByThumbSHA1(ctx, sampleSHA1)
	if err != nil || len(shaHits) != 1 || shaHits[0].EntryID != "10001" {
		t.Fatalf("LookupByThumbSHA1 = %+v (err=%v), want 10001", shaHits, err)
	}

	// Tier 2 FTS5 recall (partial title forces recallTitleFTS -> ext_fts MATCH ?).
	tier2Hits, err := store.SearchByTitle(ctx, "绯红苍穹", 10)
	if err != nil || len(tier2Hits) == 0 || tier2Hits[0].EntryID != "10002" {
		t.Fatalf("Tier 2 gallery FTS5 recall = %+v (err=%v), want 10002", tier2Hits, err)
	}

	// Upstream primary-key detail fetch.
	entry, err := store.GetEntry(ctx, "10001")
	if err != nil || entry == nil || entry.EntryID != "10001" {
		t.Fatalf("GetEntry(10001) = %+v (err=%v)", entry, err)
	}

	tr.AssertNoViolations(t)

	// Confirm FTS5 MATCH actually ran and zero queries touched ext_fts UNINDEXED entry_id.
	sawFTSMatch := false
	for _, rec := range tr.Records() {
		upSQL := strings.ToUpper(rec.SQL)
		if strings.Contains(upSQL, "EXT_FTS MATCH") {
			sawFTSMatch = true
		}
	}
	if !sawFTSMatch {
		t.Fatal("expected at least one ext_fts MATCH query in Tier 2 gallery recall")
	}

	captured := tr.Count()
	t.Logf("gallery_v1 build + Tier 1 exact + Tier 2 FTS5 captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		t.Fatal("expected > 0 captured gallery_v1 SQL statements")
	}
}

func TestExtmetaKomgaSQLiteV1BuildAndSearchQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "komga.sqlite")
	sidecarPath := filepath.Join(dir, "index.db")

	createKomgaOneShotFixture(t, upstreamPath)
	assertExtmetaNoSQLiteStat1(t, upstreamPath)

	tr := testsqlplan.NewSession(t, extmetaPlanGateConfig(dir))

	// 1. Full sidecar build for komga_sqlite_v1.
	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaKomgaSQLiteV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex(komga_sqlite_v1): %v", err)
	}
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	// 2. Open SidecarStore and run Tier 1 exact key match + Tier 2 FTS5 recall.
	store, err := OpenSidecarStore("komga-plan-gate", upstreamPath, sidecarPath, SchemaKomgaSQLiteV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore(komga): %v", err)
	}
	defer store.Close()

	// Tier 1 Komga exact key match (ext_entry_keys + ext_komga_entries).
	matched, score, err := store.matchKomgaTitle(ctx, []string{"站在我身边"}, []string{"椎名轻穗"}, &komgaMatchHints{
		fileNames:    []string{komgaFixtureStem + ".cbz"},
		singleVolume: true,
	})
	if err != nil || matched == nil || matched.EntryID != "shot" || score < 0.98 {
		t.Fatalf("Tier 1 komga matchKomgaTitle = (%+v, %.2f, %v), want shot >= 0.98", matched, score, err)
	}

	// Tier 2 FTS5 recall (author & partial title query through ext_fts MATCH ?).
	ftsHits, err := store.SearchByTitle(ctx, "椎名輕穗", 10)
	if err != nil || len(ftsHits) == 0 || ftsHits[0].EntryID != "shot" {
		t.Fatalf("Tier 2 komga FTS5 recall = %+v (err=%v), want shot", ftsHits, err)
	}

	tr.AssertNoViolations(t)

	sawFTSMatch := false
	for _, rec := range tr.Records() {
		if strings.Contains(strings.ToUpper(rec.SQL), "EXT_FTS MATCH") {
			sawFTSMatch = true
			break
		}
	}
	if !sawFTSMatch {
		t.Fatal("expected at least one ext_fts MATCH query in Tier 2 komga recall")
	}

	captured := tr.Count()
	t.Logf("komga_sqlite_v1 build + Tier 1 exact + Tier 2 FTS5 captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		t.Fatal("expected > 0 captured komga_sqlite_v1 SQL statements")
	}
}

func TestExtmetaGalleryV1SidecarSurgicalPatchQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "gallery.sqlite")
	sidecarPath := filepath.Join(dir, "index.db")

	// Include clean rows, empty-title row (creates ext_entries.rowid != ext_fts.rowid drift),
	// Kangxi radical (U+2F00), lone Kangxi radical (absent from v1 ext_fts -> append path),
	// halfwidth katakana, and NFD voiced kana.
	rows := []patchFixtureGalleryRow{
		{gid: 1001, title: "[Clean] Morning Star", titleJPN: "[清风社] 晨星物语", category: "Non-H"},
		{gid: 1002, title: "", titleJPN: "", category: "Non-H"},
		{gid: 1003, title: "[Group] ⼀番星物语", titleJPN: "⼀番星物語", category: "Non-H"},
		{gid: 1004, title: "ｱｵｿﾞﾗ学園", titleJPN: "ｱｵｿﾞﾗ学園日記", category: "Non-H"},
		{gid: 1005, title: "ホ\u3099シノカ\u3099クエン", titleJPN: "ホ\u3099シノカ\u3099クエン物語", category: "Non-H"},
		{gid: 1006, title: "⼀", titleJPN: "", category: "Non-H"},
		{gid: 1007, title: "[Tail] Clear Sky", titleJPN: "[晴空社] 晴空纪行", category: "Non-H"},
	}
	createPatchGalleryUpstream(t, upstreamPath, false, rows)

	// Build initial sidecar BEFORE tracking, then degrade to legacy cjk_index_version="1".
	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	degradeSidecarToLegacyV1(
		t,
		sidecarPath,
		map[string]struct{ normTitle, normAlt, ftsText string }{
			"1003": {normTitle: "stale_kangxi_norm", normAlt: "stale_kangxi_alt", ftsText: "stale kangxi"},
			"1004": {normTitle: "stale_hw_norm", normAlt: "stale_hw_alt", ftsText: "stale hw"},
			"1005": {normTitle: "stale_nfd_norm", normAlt: "stale_nfd_alt", ftsText: "stale nfd"},
		},
		map[string]bool{"1006": true},
	)
	// Explicitly set ext_meta.cjk_index_version = "1" to match legacy v1 state.
	{
		rawDB, err := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, ""))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT OR REPLACE INTO ext_meta(key, value) VALUES('cjk_index_version', '1')`); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		if err := rawDB.Close(); err != nil {
			t.Fatal(err)
		}
	}
	assertExtmetaNoSQLiteStat1(t, upstreamPath)
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	// Start plan tracking and execute the full v1 -> v2 surgical patch pipeline.
	tr := testsqlplan.NewSession(t, extmetaPlanGateConfig(dir))

	expectedCount := int64(len(rows))
	dirty, err := scanDirtyGalleryEntries(ctx, upstreamPath, expectedCount)
	if err != nil {
		t.Fatalf("scanDirtyGalleryEntries: %v", err)
	}
	if len(dirty) != 4 {
		t.Fatalf("dirty count = %d, want 4 (Kangxi, halfwidth, NFD, lone Kangxi)", len(dirty))
	}

	patchedCount, err := patchGallerySidecarFile(ctx, sidecarPath, expectedCount, dirty)
	if err != nil {
		t.Fatalf("patchGallerySidecarFile: %v", err)
	}
	if patchedCount != 4 {
		t.Fatalf("patchedCount = %d, want 4", patchedCount)
	}

	tr.AssertNoViolations(t)

	// Verify sidecar upgraded cleanly to cjk_index_version == "2".
	checkDB, err := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()
	var ver string
	if err := checkDB.QueryRowContext(ctx, `SELECT value FROM ext_meta WHERE key='cjk_index_version'`).Scan(&ver); err != nil || ver != sidecarCJKIndexVersion {
		t.Fatalf("cjk_index_version after patch = %q (err=%v), want %q", ver, err, sidecarCJKIndexVersion)
	}

	captured := tr.Count()
	t.Logf("gallery_v1 surgical patch (v1 -> v2) captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		t.Fatal("expected > 0 captured SQL statements during patchGallerySidecarFile")
	}
}

func TestExtmetaOpenMetaV2BuildAndFileKeyRecallQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "library-meta-v2.sqlite")
	sidecarPath := filepath.Join(dir, "index.db")

	// Seed a realistic mangaalpha_meta_v2 export database with entries, books, and book_progress.
	{
		rawDB, err := sql.Open("sqlite", database.SQLiteFileURI(upstreamPath, ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := initExportMetaV2Schema(ctx, rawDB, ExportCoverModeAll, true); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		for i := 1; i <= 25; i++ {
			eid := fmt.Sprintf("s_%06d", i)
			orig := fmt.Sprintf("OrigFolder_Synth_%02d", i)
			title := fmt.Sprintf("合成异世界物语 %02d", i)
			if _, err := rawDB.ExecContext(ctx, `
INSERT INTO entries(id, orig_name, title, title_alt, alt_titles_json, authors, summary, tags, genres_json, updated_at)
VALUES(?, ?, ?, ?, '[]', '[{"name":"测试作者","role":"writer"}]', '合成简介', '["奇幻"]', '["少年"]', 1700000000)`,
				eid, orig, title, orig); err != nil {
				rawDB.Close()
				t.Fatal(err)
			}
			for v := 1; v <= 2; v++ {
				fn := fmt.Sprintf("[星风汉化] 合成异世界物语%02d_特别版_Vol%02d.cbz", i, v)
				if _, err := rawDB.ExecContext(ctx, `
INSERT INTO books(series_entry_id, book_key, file_name, number, number_sort, title, page_count)
VALUES(?, ?, ?, ?, ?, ?, 180)`,
					eid, fn, fn, fmt.Sprintf("%d", v), float64(v), fmt.Sprintf("第%d卷", v)); err != nil {
					rawDB.Close()
					t.Fatal(err)
				}
			}
			if _, err := rawDB.ExecContext(ctx, `
INSERT INTO book_progress(entry_id, book_key, book_name, book_number, page, completed, updated_at)
VALUES(?, ?, ?, '1', 30, 0, '2026-07-01T00:00:00Z')`,
				eid,
				fmt.Sprintf("[星风汉化] 合成异世界物语%02d_特别版_Vol01.cbz", i),
				fmt.Sprintf("[星风汉化] 合成异世界物语%02d_特别版_Vol01.cbz", i),
			); err != nil {
				rawDB.Close()
				t.Fatal(err)
			}
		}
		if _, err := rawDB.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS idx_books_series_entry_id ON books(series_entry_id);
CREATE INDEX IF NOT EXISTS idx_book_progress_entry ON book_progress(entry_id);
PRAGMA journal_mode = DELETE;`); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		if err := rawDB.Close(); err != nil {
			t.Fatal(err)
		}
	}
	assertExtmetaNoSQLiteStat1(t, upstreamPath)

	tr := testsqlplan.NewSession(t, extmetaPlanGateConfig(dir))

	// 1. Build sidecar index (streams entries + books via rowid pagination).
	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaMangaAlphaMetaV2, nil); err != nil {
		t.Fatalf("BuildSidecarIndex(mangaalpha_meta_v2): %v", err)
	}
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	// 2. Open SidecarStore and run:
	//    (a) Distinctive single-volume filename key recall (Phase 1b recallOpenMetaFileKeys)
	//    (b) Exact title & FTS5 recall
	//    (c) Upstream PK GetEntry + indexed ReadOpenBookProgress
	store, err := OpenSidecarStore("openmeta-v2-plan-gate", upstreamPath, sidecarPath, SchemaMangaAlphaMetaV2)
	if err != nil {
		t.Fatalf("OpenSidecarStore(mangaalpha_meta_v2): %v", err)
	}
	defer store.Close()

	fileKeys := komgaFilenameKeys("[星风汉化] 合成异世界物语07_特别版_Vol01.cbz", "[星风汉化] 合成异世界物语07_特别版_Vol02.cbz")
	if len(fileKeys) == 0 {
		t.Fatal("expected non-empty komgaFilenameKeys")
	}
	hits, err := store.searchWithPlanOpts(ctx, []string{"CompletelyRenamedDir_999"}, nil, nil, 10, sidecarSearchOptions{
		fileNameKeys: fileKeys,
	})
	if err != nil || len(hits) == 0 || hits[0].EntryID != "s_000007" || hits[0].fileKeyMatchCount < 2 {
		t.Fatalf("open-meta fileKey recall = %+v (err=%v), want s_000007 with fileKeyMatchCount>=2", hits, err)
	}

	ftsHits, err := store.SearchByTitle(ctx, "异世界物语 12", 10)
	if err != nil || len(ftsHits) == 0 || ftsHits[0].EntryID != "s_000012" {
		t.Fatalf("open-meta FTS recall = %+v (err=%v), want s_000012", ftsHits, err)
	}

	entry, err := store.GetEntry(ctx, "s_000007")
	if err != nil || entry == nil || entry.EntryID != "s_000007" {
		t.Fatalf("GetEntry(s_000007) = %+v (err=%v)", entry, err)
	}
	progs, err := ReadOpenBookProgress(ctx, store.upstreamDB, "s_000007")
	if err != nil || len(progs) != 1 || progs[0].Page != 30 {
		t.Fatalf("ReadOpenBookProgress(s_000007) = %+v (err=%v)", progs, err)
	}

	tr.AssertNoViolations(t)

	captured := tr.Count()
	t.Logf("mangaalpha_meta_v2 build + fileKey recall + FTS5 + progress captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		t.Fatal("expected > 0 captured mangaalpha_meta_v2 SQL statements")
	}
}
