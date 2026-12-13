package bangumi

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestEvaluateOfflineMatchEndedVolumeOverflowEliminatesHomonym(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dataDir := t.TempDir()

	lib := database.Library{
		ID:           "lib_vol_elim",
		Name:         "Vol Elim",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:vol_elim",
		RootPath:     "/nonexistent/vol_elim",
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_hom','lib_vol_elim','c1','双星物语','双星物语',14,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 14; i++ {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'',?,100,?,?,?,'scan1')`,
			"b_"+itoa2(i), "s_hom", lib.ID, "/nonexistent/s_hom/"+itoa2(i)+".cbz", "c1",
			"双星物语 第"+itoa2(i)+"卷.cbz", float64(i), now, now); err != nil {
			t.Fatal(err)
		}
	}

	// Candidate 6001: ENDED with only 3 volumes (via linked tankobon fallback — no total_volumes in infobox!)
	// Candidate 6002: ONGOING/ENDED with 14 volumes.
	zipPath := filepath.Join(dataDir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 6001, "type": 1, "platform": 1001, "series": true,
			"name": "双星物語短篇", "name_cn": "双星物语",
			"infobox": "{{Infobox\n|作者= 短篇作者\n|结束= 2015-01-01\n}}",
			"score":   8.5, "rank": 1200,
		},
		{"id": 6101, "type": 1, "platform": 1001, "series": false, "name": "双星物語短篇 (1)", "name_cn": "双星物语 1"},
		{"id": 6102, "type": 1, "platform": 1001, "series": false, "name": "双星物語短篇 (2)", "name_cn": "双星物语 2"},
		{"id": 6103, "type": 1, "platform": 1001, "series": false, "name": "双星物語短篇 (3)", "name_cn": "双星物语 3"},
		{
			"id": 6002, "type": 1, "platform": 1001, "series": true,
			"name": "双星物語长篇", "name_cn": "双星物语",
			"infobox": "{{Infobox\n|作者= 长篇作者\n|册数= 14完\n}}",
			"score":   7.6, "rank": 9000,
		},
	}, []map[string]any{
		{"subject_id": 6001, "relation_type": 1003, "related_subject_id": 6101, "order": 1},
		{"subject_id": 6001, "relation_type": 1003, "related_subject_id": 6102, "order": 2},
		{"subject_id": 6001, "relation_type": 1003, "related_subject_id": 6103, "order": 3},
	})

	svc, err := NewService(store, dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.ImportArchiveZip(ctx, zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := svc.archive.WaitFTSReady(ctx); err != nil {
		t.Fatal(err)
	}

	series, err := store.SeriesByID(ctx, "s_hom")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.OfflineMatchDetailed(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Decision != MatchDecisionMatched || outcome.Metadata.SubjectID != 6002 {
		t.Fatalf("expected ended 3-vol homonym 6001 to be eliminated by linked-tankobon overflow and 6002 auto-matched, got %+v", outcome)
	}
}

func TestEvaluateOfflineMatchNationalHitGapRelease(t *testing.T) {
	t.Parallel()
	q := ParseSeriesName("国民名作")
	hits := []SearchHit{
		{
			Candidate: SubjectCandidate{
				ID: 7001, Platform: PlatformComic, IsSeries: true,
				Name: "国民名作", NameCN: "国民名作", Rank: 450,
				Authors: []database.Author{{Name: "名家甲"}},
			},
			RecallTier: RecallTierExact,
		},
		{
			Candidate: SubjectCandidate{
				ID: 7002, Platform: PlatformComic, IsSeries: true,
				Name: "国民名作", NameCN: "国民名作", Rank: 18500,
				Authors: []database.Author{{Name: "新人乙"}},
			},
			RecallTier: RecallTierExact,
		},
		{
			Candidate: SubjectCandidate{
				ID: 7003, Platform: PlatformComic, IsSeries: true,
				Name: "国民名作", NameCN: "国民名作", Rank: 0,
				Authors: []database.Author{{Name: "新人丙"}},
			},
			RecallTier: RecallTierExact,
		},
	}

	out := EvaluateOfflineMatch("国民名作", q, hits, false, SeriesVolumeProbe{}, nil, nil)
	if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 7001 {
		t.Fatalf("national hit gap (Rank 450 vs 18500 & 0) must auto-match 7001, got %+v", out)
	}
}

func TestEvaluateOfflineMatchEvenlyMatchedHomonymsBrakeAndRetryPromotes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dataDir := t.TempDir()

	lib := database.Library{
		ID:           "lib_amb",
		Name:         "Ambiguous Lib",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:amb",
		RootPath:     "/nonexistent/amb",
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_amb','lib_amb','c1','同名作品','同名作品',2,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s_amb','lib_amb','/nonexistent/01.cbz','c1','','01.cbz',100,1,?,?,'scan1'),
      ('b2','s_amb','lib_amb','/nonexistent/02.cbz','c1','','02.cbz',100,2,?,?,'scan1')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(dataDir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 8001, "type": 1, "platform": 1001, "series": true,
			"name": "同名作品A", "name_cn": "同名作品",
			"infobox": "{{Infobox\n|作者= 作者甲\n|册数= 8\n}}",
			"score":   7.9, "rank": 3800,
		},
		{
			"id": 8002, "type": 1, "platform": 1001, "series": true,
			"name": "同名作品B", "name_cn": "同名作品",
			"infobox": "{{Infobox\n|作者= 作者乙\n|册数= 10\n}}",
			"score":   7.8, "rank": 4200,
		},
		{
			"id": 8003, "type": 1, "platform": 1001, "series": true,
			"name": "同名作品C", "name_cn": "同名作品",
			"infobox": "{{Infobox\n|作者= 作者丙\n|册数= 12\n}}",
			"score":   7.7, "rank": 5100,
		},
	}, nil)

	svc, err := NewService(store, dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.ImportArchiveZip(ctx, zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := svc.archive.WaitFTSReady(ctx); err != nil {
		t.Fatal(err)
	}

	series, err := store.SeriesByID(ctx, "s_amb")
	if err != nil {
		t.Fatal(err)
	}
	matched, meta, topCands, err := svc.AutoScrapeOneDetailed(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if matched {
		t.Fatalf("expected evenly-matched homonyms to brake instead of auto-matching: meta=%+v", meta)
	}
	if meta.ScrapeStatus != database.ScrapeStatusAmbiguous {
		t.Fatalf("ScrapeStatus = %q, want %q", meta.ScrapeStatus, database.ScrapeStatusAmbiguous)
	}
	if len(meta.ScrapeCandidates) != 3 {
		t.Fatalf("saved ScrapeCandidates len = %d, want 3: %+v", len(meta.ScrapeCandidates), meta.ScrapeCandidates)
	}
	if len(topCands) != 3 {
		t.Fatalf("topCands len = %d, want 3", len(topCands))
	}

	// Incremental batch mode MUST skip ambiguous!
	if !shouldSkipByMode(ScrapeModeIncremental, database.ScrapeStatusAmbiguous) {
		t.Fatal("ScrapeModeIncremental must skip ambiguous")
	}
	if shouldSkipByMode(ScrapeModeRetryUnmatched, database.ScrapeStatusAmbiguous) {
		t.Fatal("ScrapeModeRetryUnmatched must retry ambiguous")
	}

	runInc, err := svc.StartBatchWithMode(ctx, lib.ID, ScrapeModeIncremental)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runInc, _ = svc.Run(ctx, runInc.ID)
		if runInc.Status == "success" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if runInc.SkippedCount != 1 || runInc.MatchedCount != 0 {
		t.Fatalf("incremental run should skip ambiguous series, got %+v", runInc)
	}

	// Now enrich child book filenames with author "作者乙" and run retry_unmatched:
	// it must retry ambiguous, bind 8002, and clear scrape_candidates_json to '[]'!
	if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name='[作者乙] 同名作品 Vol.01.cbz' WHERE id='b1'`); err != nil {
		t.Fatal(err)
	}

	runRetry, err := svc.StartBatchWithMode(ctx, lib.ID, ScrapeModeRetryUnmatched)
	if err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline) {
		runRetry, _ = svc.Run(ctx, runRetry.ID)
		if runRetry.Status == "success" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if runRetry.MatchedCount != 1 || runRetry.SkippedCount != 0 {
		t.Fatalf("retry_unmatched should retry and match ambiguous series, got %+v", runRetry)
	}

	afterMeta, err := store.SeriesMetadataByID(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if afterMeta.ScrapeStatus != database.ScrapeStatusMatched || afterMeta.BgmSubjectID == nil || *afterMeta.BgmSubjectID != 8002 {
		t.Fatalf("expected subject 8002 matched after retry_unmatched, got %+v", afterMeta)
	}
	if len(afterMeta.ScrapeCandidates) != 0 {
		t.Fatalf("expected scrape_candidates_json cleared after match, got %+v", afterMeta.ScrapeCandidates)
	}
	var rawJSON string
	if err := store.DB().QueryRowContext(ctx, `SELECT scrape_candidates_json FROM series_metadata WHERE series_id='s_amb'`).Scan(&rawJSON); err != nil {
		t.Fatal(err)
	}
	if rawJSON != "[]" {
		t.Fatalf("raw scrape_candidates_json = %q, want '[]'", rawJSON)
	}
}

func TestBuildHeadBFeaturesAndSyntheticMicroEngineIntegration(t *testing.T) {
	t.Parallel()
	totalVols := 10
	score := 8.5
	q := ParseSeriesName("[荒川弘] 钢之炼金术师")
	hits := []SearchHit{
		{
			Candidate: SubjectCandidate{
				ID: 1, Platform: PlatformComic, IsSeries: true,
				Name: "鋼の錬金術師", NameCN: "钢之炼金术师", Status: "ENDED",
				TotalVolumes: &totalVols, Score: &score, Rank: 100,
				Authors: []database.Author{{Name: "荒川弘"}},
			},
			RecallTier: RecallTierExact,
		},
		{
			Candidate: SubjectCandidate{
				ID: 2, Platform: PlatformNovel, IsSeries: true,
				Name: "鋼の錬金術師", NameCN: "钢之炼金术师", Status: "ENDED",
				Score: &score, Rank: 10000,
				Authors: []database.Author{{Name: "他人"}},
			},
			RecallTier: RecallTierExact,
		},
	}
	probe := SeriesVolumeProbe{TotalFiles: 10, NetVolumeCount: 10}
	linked := map[int64]int{2: 3}
	feats := BuildHeadBFeatures(q, hits, false, probe, linked)
	if len(feats) != 2 {
		t.Fatalf("len(feats) = %d, want 2", len(feats))
	}
	// Candidate 0: exact primary, author exact, comic compat, full volume match
	if feats[0][1] != 1.0 || feats[0][11] != 1.0 || feats[0][18] != 1.0 || feats[0][23] != 1.0 || feats[0][24] != 0.0 || feats[0][31] != 1.0 {
		t.Fatalf("unexpected candidate 0 features: %v", feats[0])
	}
	// Candidate 1: novel platform conflict (-1.0) & linked-tankobon volume overflow (> 0)
	if feats[1][18] != -1.0 || feats[1][22] != 1.0 || feats[1][24] <= 0.0 {
		t.Fatalf("unexpected candidate 1 features (expected novel conflict & linked tankobon overflow): %v", feats[1])
	}

	// Build a deterministic synthetic MASM MicroEngine whose Head B outputs high positive logit
	cfg := defaultTestMASMConfig(32)
	cfg.hbL3B = []float32{4.0} // sigmoid(4.0) ~= 0.982
	blob := serializeTestMASM(cfg)
	eng, err := LoadMicroEngine(blob)
	if err != nil {
		t.Fatal(err)
	}

	// Even with high Head B logit, candidate 1 (ended volume overflow) MUST remain eliminated (< 0.45)
	out := EvaluateOfflineMatch("[荒川弘] 钢之炼金术师", q, hits, false, probe, linked, eng)
	if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 1 {
		t.Fatalf("expected candidate 1 matched with MicroEngine, got %+v", out)
	}
	if len(out.TopCandidates) < 2 || out.TopCandidates[1].Confidence >= 0.45 {
		t.Fatalf("ended volume overflow candidate must be suppressed < 0.45 even with high Head B logit, got %+v", out.TopCandidates)
	}
}
