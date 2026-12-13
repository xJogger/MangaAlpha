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

func TestEvaluateOfflineMatchAuthorConflictShortAndSplitAliasCap(t *testing.T) {
	t.Parallel()
	// Synthetic high-logit Head B micro engine to ensure caps override optimistic Head B logits.
	cfg := defaultTestMASMConfig(32)
	cfg.hbL3B = []float32{3.5}
	eng, err := LoadMicroEngine(serializeTestMASM(cfg))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("short 2-rune title with explicit author conflict via glued split alias is capped <= 0.58", func(t *testing.T) {
		raw := "[疾风!!][虚构作者甲][长鸿]3完"
		q := ParseSeriesName(raw)
		hits := []SearchHit{
			{
				Candidate: SubjectCandidate{
					ID: 9301, Platform: PlatformComic, IsSeries: true,
					Name: "Galaxy Racer: Horizon", NameCN: "",
					Authors:         []database.Author{{Name: "Studio Beta"}, {Name: "Writer Gamma"}},
					AlternateTitles: []database.AlternateTitle{{Label: "日版", Title: "Galaxy Racer 目指せ、疾风！"}},
				},
				RecallTier: RecallTierExact,
			},
		}
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{TotalFiles: 3, NetVolumeCount: 3}, nil, eng)
		if out.Decision != MatchDecisionUnmatched {
			t.Fatalf("expected unmatched for author-conflicting 2-rune split alias, got %+v", out)
		}
		if out.BestConfidence > 0.58 {
			t.Fatalf("BestConfidence = %.3f, want <= 0.58", out.BestConfidence)
		}
	})

	t.Run("split non-primary alias with explicit author conflict is capped <= 0.58", func(t *testing.T) {
		raw := "[青空巡游记][虚构作者甲][东立]"
		q := ParseSeriesName(raw)
		hits := []SearchHit{
			{
				Candidate: SubjectCandidate{
					ID: 9302, Platform: PlatformComic, IsSeries: true,
					Name: "Totally Different Title", NameCN: "完全不同主名",
					Authors:         []database.Author{{Name: "虚构作者乙"}},
					AlternateTitles: []database.AlternateTitle{{Label: "别名", Title: "主译名 / 青空巡游记"}},
				},
				RecallTier: RecallTierExact,
			},
		}
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.58 {
			t.Fatalf("expected split non-primary alias with author conflict capped <= 0.58, got %+v", out)
		}
	})

	t.Run("derived edition-stripped alias with explicit author conflict is capped <= 0.58", func(t *testing.T) {
		raw := "[青空巡游记][虚构作者甲][东立]"
		q := ParseSeriesName(raw)
		hits := []SearchHit{
			{
				Candidate: SubjectCandidate{
					ID: 9304, Platform: PlatformComic, IsSeries: true,
					Name: "Totally Different Title", NameCN: "青空巡游记 爱藏版",
					Authors: []database.Author{{Name: "虚构作者乙"}},
				},
				RecallTier: RecallTierExact,
			},
		}
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.58 {
			t.Fatalf("expected derived edition-stripped title with author conflict capped <= 0.58, got %+v", out)
		}
	})

	t.Run("3-rune primary title with explicit author conflict is also capped <= 0.58", func(t *testing.T) {
		raw := "[苍穹翼][虚构作者甲][东立]"
		q := ParseSeriesName(raw)
		hits := []SearchHit{
			{
				Candidate: SubjectCandidate{
					ID: 9303, Platform: PlatformComic, IsSeries: true,
					Name: "蒼穹翼", NameCN: "苍穹翼",
					Authors: []database.Author{{Name: "虚构作者丙"}},
				},
				RecallTier: RecallTierExact,
			},
		}
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.58 {
			t.Fatalf("expected 3-rune title with explicit author conflict capped <= 0.58, got %+v", out)
		}
	})
}

func TestEvaluateOfflineMatchIncompleteMarkerDisablesFullVolumeBonusAndDemotesSmallEnded(t *testing.T) {
	t.Parallel()
	vol6 := 6
	vol8 := 8
	raw := "[星光童子 全彩][虚构大师][6卷未][东贩]"
	q := ParseSeriesName(raw)
	probe := analyzeSeriesVolumeProbe(raw, raw, []string{
		"[虚构大师][星光童子 数码全彩][Vol_01].cbz",
		"[虚构大师][星光童子 数码全彩][Vol_02].cbz",
		"[虚构大师][星光童子 数码全彩][Vol_03].cbz",
		"[虚构大师][星光童子 数码全彩][Vol_04].cbz",
		"[虚构大师][星光童子 数码全彩][Vol_05].cbz",
		"[虚构大师][星光童子 数码全彩][Vol_06].cbz",
	})
	if !probe.HasIncompleteMarker || probe.NetVolumeCount != 6 {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	hits := []SearchHit{
		{
			Candidate: SubjectCandidate{
				ID: 9401, Platform: PlatformComic, IsSeries: true,
				Name: "星光童子（短编版）", NameCN: "星光童子", Status: "ENDED",
				TotalVolumes: &vol6,
				Authors:      []database.Author{{Name: "虚构大师"}},
			},
			RecallTier: RecallTierExact,
		},
		{
			Candidate: SubjectCandidate{
				ID: 9402, Platform: PlatformComic, IsSeries: true,
				Name: "星光童子（正编版）", NameCN: "星光童子", Status: "ONGOING",
				TotalVolumes: &vol8,
				Authors:      []database.Author{{Name: "虚构大师"}},
			},
			RecallTier: RecallTierExact,
		},
	}

	feats := BuildHeadBFeatures(q, hits, false, probe, nil)
	if feats[0][23] != 0 {
		t.Fatalf("incomplete [6卷未] must disable volFull bonus on 6-vol candidate, got F23=%v", feats[0][23])
	}
	if feats[0][24] <= 0 {
		t.Fatalf("ENDED 6-vol candidate under [6卷未] must receive incomplete lower-bound penalty F24>0, got %v", feats[0][24])
	}

	out := EvaluateOfflineMatch(raw, q, hits, false, probe, nil, nil)
	if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 9402 {
		t.Fatalf("expected 8-vol main edition 9402 to beat ENDED 6-vol 9401 under [6卷未], got %+v", out)
	}
}

func TestEvaluateOfflineMatchFullColorPrefixCoAuthorPrefersMainOverBunko(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dataDir := t.TempDir()

	lib := database.Library{
		ID:           "lib_color_prefix",
		Name:         "Color Prefix",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:color_prefix",
		RootPath:     "/nonexistent/color_prefix",
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seriesName := "[异界笔记本 全彩][虚构原作×虚构作画][1卷未][东立][自购&汉化&双页版]"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id)
VALUES('s_dn','lib_color_prefix','c1',?,?,1,1,?,?,'scan1')`, seriesName, seriesName, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_dn1','s_dn','lib_color_prefix','/nonexistent/dn1.cbz','c1','','[虚构原作×虚构作画][异界笔记本 数码全彩][Vol_01][东立].cbz',100,1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(dataDir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 9501, "type": 1, "platform": 1001, "series": true,
			"name": "OTHERWORLD NOTE", "name_cn": "异界笔记",
			"infobox": "{{Infobox\n|原作= 虚构原作\n|作画= 虚构作画\n|册数= 12完\n}}",
			"score":   8.8, "rank": 120,
		},
		{
			"id": 9502, "type": 1, "platform": 1001, "series": true,
			"name": "OTHERWORLD NOTE 文庫版", "name_cn": "异界笔记 文库版",
			"infobox": "{{Infobox\n|原作= 虚构原作\n|作画= 虚构作画\n|别名={\n[异界笔记本 爱藏版]\n}\n|册数= 7\n}}",
			"score":   8.1, "rank": 0,
		},
		{
			"id": 9503, "type": 1, "platform": 1001, "series": true,
			"name": "OTHERWORLD NOTE 完全収録版", "name_cn": "异界笔记本 完全收录版",
			"infobox": "{{Infobox\n|原作= 虚构原作\n|作画= 虚构作画\n}}",
			"score":   8.0, "rank": 0,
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

	series, err := store.SeriesByID(ctx, "s_dn")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.OfflineMatchDetailed(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Decision != MatchDecisionMatched || outcome.Metadata.SubjectID != 9501 {
		t.Fatalf("expected full-color co-author prefix match to bind main entry 9501 (not 文库版 9502 / 完全收录版 9503 / unmatched), got %+v", outcome)
	}
	if outcome.BestConfidence < AutoMatchMinConfidence {
		t.Fatalf("BestConfidence = %.3f, want >= %.2f", outcome.BestConfidence, AutoMatchMinConfidence)
	}

	// Verify cosmetic 双页版 / 彩色版 / 全彩版 are stripped cleanly without penalizing main editions.
	qColor := ParseSeriesName("[异界笔记 彩色版][虚构原作]")
	if len(qColor.Candidates) == 0 {
		t.Fatal("expected parsed candidates for 彩色版 title")
	}
	mainCand := SubjectCandidate{
		ID: 9501, Platform: PlatformComic, IsSeries: true,
		Name: "OTHERWORLD NOTE", NameCN: "异界笔记",
		Authors: []database.Author{{Name: "虚构原作"}},
	}
	_, bd := ScoreCandidateDetailed(qColor, mainCand, false)
	if bd.EditionDelta < 0 {
		t.Fatalf("cosmetic 彩色版 should not penalize main edition, got EditionDelta=%.2f", bd.EditionDelta)
	}
	qDouble := ParseSeriesName("[异界笔记 双页版][虚构原作]")
	foundStripped := false
	for _, c := range qDouble.Candidates {
		if c == "异界笔记" {
			foundStripped = true
			break
		}
	}
	if !foundStripped {
		t.Fatalf("expected 双页版 stripped to core title '异界笔记', got candidates=%q", qDouble.Candidates)
	}
}
