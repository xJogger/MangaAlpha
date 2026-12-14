package bangumi

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRomanFoldTitleKeyAndEnglishWordSafety(t *testing.T) {
	t.Parallel()
	cases := []struct {
		input string
		want  string
	}{
		{"星辰武道Ⅱ", "星辰武道2"},
		{"星辰武道II", "星辰武道2"},
		{"1‧2铁拳郎Ⅱ", "12铁拳郎2"},
		{"1‧2铁拳郎Ⅲ", "12铁拳郎3"},
		{"苍穹怪谈IV", "苍穹怪谈4"},
		{"Final Quest VII", "finalquest7"},
		// English words containing II/IV/VI/IX must NEVER be altered
		{"ALIVE", ""},
		{"MIX", ""},
		{"WISH", ""},
		{"CIVIL WAR", ""},
		{"VIVID STRIKE", ""},
		{"Wii Sports", ""},
		{"II", ""},
	}
	for _, tc := range cases {
		if got := romanFoldTitleKey(tc.input); got != tc.want {
			t.Errorf("romanFoldTitleKey(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestRomanSequelAlignmentAndMissingSequelVeto(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 81001, "type": 1, "platform": 1001, "series": true,
			"name": "星辰武道 第一部", "name_cn": "星辰武道",
			"infobox": "{{Infobox\n|作者= 虚构格斗家\n|册数= 42完\n}}",
			"score":   8.1, "rank": 2000,
		},
		{
			"id": 81002, "type": 1, "platform": 1001, "series": true,
			"name": "星辰武道 第二部", "name_cn": "星辰武道II",
			"infobox": "{{Infobox\n|作者= 虚构格斗家\n|册数= 31完\n}}",
			"score":   8.3, "rank": 1800,
		},
		{
			"id": 81003, "type": 1, "platform": 1001, "series": true,
			"name": "1・2の铁拳郎", "name_cn": "1·2铁拳郎",
			"infobox": "{{Infobox\n|作者= 虚构柔道家\n|册数= 20完\n}}",
			"score":   7.8, "rank": 0,
		},
		{
			"id": 81004, "type": 1, "platform": 1001, "series": true,
			"name": "1・2の铁拳郎 2", "name_cn": "1‧2铁拳郎2",
			"infobox": "{{Infobox\n|作者= 虚构柔道家\n|册数= 6完\n}}",
			"score":   7.9, "rank": 0,
		},
		{
			"id": 81005, "type": 1, "platform": 1001, "series": true,
			"name": "都市怪谈报", "name_cn": "都市怪谈报",
			"infobox": "{{Infobox\n|作者= 虚构怪谈家\n|册数= 9完\n}}",
			"score":   7.5, "rank": 0,
		},
	}, nil)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.ImportFromZipFile(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	eng := DefaultMicroEngine()
	for _, tc := range []struct {
		name     string
		raw      string
		wantDec  string
		wantID   int64
		maxUnmCf float64
	}{
		{"unicode II matches ASCII II sequel (31 vols)", "[星辰武道Ⅱ][虚构格斗家][长鸿][31完]", MatchDecisionMatched, 81002, 0},
		{"unicode II with cosmetic 重修版 matches sequel", "[星辰武道Ⅱ 重修版][虚构格斗家][长鸿][31完]", MatchDecisionMatched, 81002, 0},
		{"unicode II matches Arabic 2 sequel (6 vols)", "[1‧2铁拳郎Ⅱ][虚构柔道家][尖端][6完]", MatchDecisionMatched, 81004, 0},
		{"missing sequel II never falls back to 9-vol Part 1", "[都市怪谈报II][虚构怪谈家][长鸿][6完]", MatchDecisionUnmatched, 0, 0.58},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := ParseSeriesHybrid(tc.raw, tc.raw)
			hits, err := idx.SearchDetailed(t.Context(), q, false, 15)
			if err != nil {
				t.Fatal(err)
			}
			out := EvaluateOfflineMatch(tc.raw, q, hits, false, SeriesVolumeProbe{}, nil, eng)
			if out.Decision != tc.wantDec {
				t.Fatalf("%s: Decision = %s (conf=%.3f, top=%+v), want %s", tc.name, out.Decision, out.BestConfidence, out.TopCandidates, tc.wantDec)
			}
			if tc.wantID > 0 && out.Metadata.SubjectID != tc.wantID {
				t.Fatalf("%s: SubjectID = %d, want %d", tc.name, out.Metadata.SubjectID, tc.wantID)
			}
			if tc.maxUnmCf > 0 && out.BestConfidence > tc.maxUnmCf {
				t.Fatalf("%s: BestConfidence = %.3f, want <= %.2f", tc.name, out.BestConfidence, tc.maxUnmCf)
			}
		})
	}
}

func TestExplicitPartNumberConflictVetoAndAlignment(t *testing.T) {
	t.Parallel()
	vol5 := 5
	vol24 := 24
	hits := []SearchHit{
		{
			Candidate: SubjectCandidate{
				ID: 82009, Platform: PlatformComic, IsSeries: true,
				Name: "奇妙大冒险 Part9『新大陆』", NameCN: "奇妙大冒险 第9部 新大陆",
				Status: "ONGOING", Rank: 1200,
				Authors: []database.Author{{Name: "虚构荒木"}},
				AlternateTitles: []database.AlternateTitle{
					{Label: "别名", Title: "奇妙大冒险 PART 9 新大陆"},
				},
			},
			RecallTier: RecallTierExact,
		},
		{
			Candidate: SubjectCandidate{
				ID: 82001, Platform: PlatformComic, IsSeries: true,
				Name: "奇妙大冒险 Part1『幻影序曲』", NameCN: "奇妙大冒险 第一部 幻影序曲",
				Status: "ENDED", TotalVolumes: &vol5, Rank: 2100,
				Authors: []database.Author{{Name: "虚构荒木"}},
			},
			RecallTier: RecallTierPrefix,
		},
		{
			Candidate: SubjectCandidate{
				ID: 82007, Platform: PlatformComic, IsSeries: true,
				Name: "奇妙大冒险 Part7『荒野疾驰』", NameCN: "奇妙大冒险 第七部 荒野疾驰",
				Status: "ENDED", TotalVolumes: &vol24, Rank: 450,
				Authors: []database.Author{{Name: "虚构荒木"}},
			},
			RecallTier: RecallTierPrefix,
		},
	}

	eng := DefaultMicroEngine()
	t.Run("Part 1 query vetoes Part 9 <= 0.35 and matches Part 1", func(t *testing.T) {
		raw := "奇妙大冒险 数码全彩 第1部 幻影序曲 5卷全"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{TotalFiles: 5, NetVolumeCount: 5}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 82001 {
			t.Fatalf("expected Part 1 (82001), got %+v", out)
		}
		for _, c := range out.TopCandidates {
			if c.ID == 82009 && c.Confidence > 0.35 {
				t.Fatalf("conflicting Part 9 must be capped <= 0.35, got %.3f", c.Confidence)
			}
		}
	})

	t.Run("PART7 query vetoes Part 9 and matches Part 7", func(t *testing.T) {
		raw := "[奇妙大冒险 PART7][虚构荒木][全彩汉化][24完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{TotalFiles: 24, NetVolumeCount: 24}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 82007 {
			t.Fatalf("expected Part 7 (82007), got %+v", out)
		}
	})

	t.Run("Part 8 query with only Part 1/7/9 available stays unmatched <= 0.35", func(t *testing.T) {
		raw := "奇妙大冒险 数码全彩 第8部 群星回响 5卷未"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, hits, false, SeriesVolumeProbe{TotalFiles: 5, NetVolumeCount: 5}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.35 {
			t.Fatalf("expected Part 8 unmatched <= 0.35 when only Part 1/7/9 exist, got %+v", out)
		}
	})
}

func TestLCPSpinoffRecallAndParentAntiSwallowGuard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 83001, "type": 1, "platform": 1001, "series": true,
			"name": "奇幻圆舞魔法阵", "name_cn": "奇幻圆舞魔法阵",
			"infobox": "{{Infobox\n|作者= 虚构卫藤\n|册数= 16完\n}}",
			"score":   8.2, "rank": 1500,
		},
		{
			"id": 83002, "type": 1, "platform": 1001, "series": true,
			"name": "奇幻圆舞魔法阵外传 舞勇传KATAKATA", "name_cn": "奇幻圆舞魔法阵外传 舞勇传KATAKATA",
			"infobox": "{{Infobox\n|作者= 虚构卫藤\n|册数= 7完\n}}",
			"score":   7.9, "rank": 0,
		},
		{
			"id": 83003, "type": 1, "platform": 1001, "series": true,
			"name": "北辰之拳", "name_cn": "北辰神拳",
			"infobox": "{{Infobox\n|原作= 虚构原著\n|作画= 虚构画师\n|别名={\n[北辰之拳]\n}\n|册数= 27完\n}}",
			"score":   8.5, "rank": 1200,
		},
		{
			"id": 83004, "type": 1, "platform": 1001, "series": true,
			"name": "天之霸主 北辰之拳雷恩外传", "name_cn": "天之霸主 北辰神拳莱恩外传",
			"infobox": "{{Infobox\n|原作= 虚构原著\n|作画= 虚构画师\n|漫画= 虚构外传画师\n|册数= 5完\n}}",
			"score":   7.6, "rank": 0,
		},
		{
			"id": 83005, "type": 1, "platform": 1001, "series": true,
			"name": "黑铁骑士录", "name_cn": "黑铁骑士录",
			"infobox": "{{Infobox\n|作者= 虚构小林\n|册数= 4完\n}}",
			"score":   7.4, "rank": 0,
		},
		{
			"id": 83006, "type": 1, "platform": 1001, "series": true,
			"name": "魔法点心师小晴", "name_cn": "魔法点心师小晴",
			"infobox": "{{Infobox\n|原作= 虚构古味\n|作画= 虚构筒井\n|册数= 4完\n}}",
			"score":   7.5, "rank": 0,
		},
		{
			"id": 83007, "type": 1, "platform": 1001, "series": true,
			"name": "伪装恋曲", "name_cn": "伪装恋曲",
			"infobox": "{{Infobox\n|作者= 虚构古味\n|册数= 25完\n}}",
			"score":   7.6, "rank": 4000,
		},
	}, nil)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.ImportFromZipFile(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	eng := DefaultMicroEngine()
	for _, tc := range []struct {
		name    string
		raw     string
		wantDec string
		wantID  int64
	}{
		{
			"12-rune LCP wakes spin-off truth (7 vols) and beats 16-vol parent",
			"[奇幻圆舞魔法阵外传舞勇传卡塔卡塔][虚构卫藤][青文][7完]",
			MatchDecisionMatched, 83002,
		},
		{
			"compound transliterated spin-off matches 5-vol truth instead of 27-vol parent",
			"[虚构原著×虚构画师×虚构外传画师][天之霸主_北辰之拳雷恩外传][玉皇朝][5完]",
			MatchDecisionMatched, 83004,
		},
		{
			"spin-off whose Bangumi entry omits 外传 still matches via independent subtitle",
			"[伪装恋曲 外传 魔法点心师小晴][虚构古味×虚构筒井][东立][4完]",
			MatchDecisionMatched, 83006,
		},
		{
			"unindexed spin-off never gets swallowed by plain parent work (1A)",
			"[黑铁骑士录外传 上篇][虚构小林][1完]",
			MatchDecisionUnmatched, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := ParseSeriesHybrid(tc.raw, tc.raw)
			hits, err := idx.SearchDetailed(t.Context(), q, false, 15)
			if err != nil {
				t.Fatal(err)
			}
			out := EvaluateOfflineMatch(tc.raw, q, hits, false, SeriesVolumeProbe{}, nil, eng)
			if out.Decision != tc.wantDec {
				t.Fatalf("%s: Decision = %s (conf=%.3f, top=%+v), want %s", tc.name, out.Decision, out.BestConfidence, out.TopCandidates, tc.wantDec)
			}
			if tc.wantID > 0 && out.Metadata.SubjectID != tc.wantID {
				t.Fatalf("%s: SubjectID = %d, want %d", tc.name, out.Metadata.SubjectID, tc.wantID)
			}
			if tc.wantDec == MatchDecisionUnmatched && out.BestConfidence > 0.62 {
				t.Fatalf("%s: BestConfidence = %.3f, want <= 0.62", tc.name, out.BestConfidence)
			}
		})
	}
}

func TestSymmetricCompleteVolumeGuardVsIncompleteMarker(t *testing.T) {
	t.Parallel()
	vol16 := 16
	vol11 := 11
	vol7 := 7
	vol1 := 1
	candLong := SubjectCandidate{
		ID: 84001, Platform: PlatformComic, IsSeries: true,
		Name: "长篇冒险录", NameCN: "长篇冒险录", Status: "ENDED",
		TotalVolumes: &vol16,
		Authors:      []database.Author{{Name: "虚构长篇作者"}},
	}
	candSeven := SubjectCandidate{
		ID: 84003, Platform: PlatformComic, IsSeries: true,
		Name: "长篇冒险录", NameCN: "长篇冒险录", Status: "ENDED",
		TotalVolumes: &vol7,
		Authors:      []database.Author{{Name: "虚构长篇作者"}},
	}
	candRegional := SubjectCandidate{
		ID: 84004, Platform: PlatformComic, IsSeries: true,
		Name: "区域代理物语", NameCN: "区域代理物语", Status: "ENDED",
		TotalVolumes: &vol11,
		Authors:      []database.Author{{Name: "虚构代理作者"}},
	}
	candOne := SubjectCandidate{
		ID: 84002, Platform: PlatformComic, IsSeries: false,
		Name: "单册秘闻录", NameCN: "单册秘闻录", Status: "ENDED",
		TotalVolumes: &vol1,
		Authors:      []database.Author{{Name: "虚构长篇作者"}},
	}

	eng := DefaultMicroEngine()
	t.Run("non-exact/prefix [7完] rejects 16-vol ended candidate <= 0.60", func(t *testing.T) {
		raw := "[长篇冒险录 设定秘闻][虚构长篇作者][7完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: candLong, RecallTier: RecallTierPrefix}}, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.60 {
			t.Fatalf("non-exact [7完] vs 16-vol must be rejected <= 0.60, got %+v", out)
		}
	})

	t.Run("authorless [7完] rejects 16-vol ended candidate <= 0.60", func(t *testing.T) {
		raw := "[长篇冒险录][7完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: candLong, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.60 {
			t.Fatalf("authorless [7完] vs 16-vol must be rejected <= 0.60, got %+v", out)
		}
	})

	t.Run("homonym [7完] rejects 16-vol candidate <= 0.60 and selects 7-vol truth", func(t *testing.T) {
		raw := "[长篇冒险录][虚构长篇作者][7完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{
			{Candidate: candLong, RecallTier: RecallTierExact},
			{Candidate: candSeven, RecallTier: RecallTierExact},
		}, false, SeriesVolumeProbe{TotalFiles: 7, NetVolumeCount: 7}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 84003 {
			t.Fatalf("homonym [7完] must pick 7-vol 84003 over 16-vol 84001, got %+v", out)
		}
		for _, c := range out.TopCandidates {
			if c.ID == 84001 && c.Confidence > 0.60 {
				t.Fatalf("16-vol homonym must be capped <= 0.60 when 7-vol competitor exists, got %.3f", c.Confidence)
			}
		}
	})

	t.Run("regional exact+author unique [8完] vs 11-vol Japanese edition stays matched", func(t *testing.T) {
		raw := "[区域代理物语][虚构代理作者][东立][8完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: candRegional, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 8, NetVolumeCount: 8}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 84004 {
			t.Fatalf("regional exact+author unique [8完] vs 11-vol should remain matched, got %+v", out)
		}
	})

	t.Run("[7未] allows 16-vol candidate (strict lower bound, not complete)", func(t *testing.T) {
		raw := "[长篇冒险录][虚构长篇作者][7未]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: candLong, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 7, NetVolumeCount: 7}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 84001 {
			t.Fatalf("[7未] vs 16-vol must still match 84001, got %+v", out)
		}
	})

	t.Run("[1完] aligns 1-vol candidate cleanly", func(t *testing.T) {
		raw := "[单册秘闻录][虚构长篇作者][1完]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: candOne, RecallTier: RecallTierExact}}, true, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 84002 {
			t.Fatalf("[1完] vs 1-vol must match 84002, got %+v", out)
		}
	})

	t.Run("extractExplicitCompleteVolumes parses complete tags and rejects incomplete/edition words", func(t *testing.T) {
		for _, tc := range []struct {
			raw    string
			wantV  int
			wantOK bool
		}{
			{"[示例漫画][作者][7完]", 7, true},
			{"[示例漫画][作者][全13册]", 13, true},
			{"[示例漫画][作者][28卷全]", 28, true},
			{"[示例漫画][作者][21全+1]", 21, true},
			{"[示例漫画][作者][01-14完]", 14, true},
			{"[示例漫画][作者][Vol.01-Vol.18][完结]", 18, true},
			{"[示例漫画][作者][单1卷]", 1, true},
			{"[示例漫画][作者][7未]", 0, false},
			{"[示例漫画][作者][未完]", 0, false},
			{"[示例漫画 完全版][作者]", 0, false},
			{"[示例漫画 全彩][作者]", 0, false},
		} {
			v, ok := extractExplicitCompleteVolumes(tc.raw)
			if v != tc.wantV || ok != tc.wantOK {
				t.Errorf("extractExplicitCompleteVolumes(%q) = (%d, %v), want (%d, %v)", tc.raw, v, ok, tc.wantV, tc.wantOK)
			}
		}
	})
}

func TestGluedAliasAuthorCollisionDropAndGenericCollectionGuard(t *testing.T) {
	t.Parallel()
	// 1. WikiInfo drops split alias identical to subject's own author while keeping real title half
	info := ParseRawInfobox("{{Infobox\n|中文名= 社团轨迹画册\n|作者= StudioAlpha\n|别名={\n[StudioAlpha/轨迹.秘录]\n}\n}}")
	for _, alt := range info.Aliases {
		if NormalizeMatchKey(alt.Title) == "studioalpha" {
			t.Fatalf("ParseRawInfobox must drop split alias colliding with author, got %+v", info.Aliases)
		}
	}
	foundRealHalf := false
	for _, alt := range info.Aliases {
		if NormalizeMatchKey(alt.Title) == "轨迹秘录" {
			foundRealHalf = true
		}
	}
	if !foundRealHalf {
		t.Fatalf("ParseRawInfobox dropped valid half of glued alias, got %+v", info.Aliases)
	}

	// 2. Legacy DB companion FTS v3 drops author-colliding split alias fragment from bgm_extra_terms
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 85001, "type": 1, "platform": 1001, "series": true,
			"name": "StudioAlpha Works Chronicle", "name_cn": "社团轨迹画册",
			"infobox": "{{Infobox\n|作者= StudioAlpha\n}}",
			"score":   8.0, "rank": 0,
		},
	}, nil)
	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFileWithDigest(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z", "sha256:authcoll1"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = idx.Close()

	_ = os.Remove(filepath.Join(dir, ftsCompanionFilename))
	rwDB, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(dir, "bangumi-archive.db"), "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rwDB.Exec(`UPDATE bgm_subjects SET aliases_json=? WHERE id=85001`,
		`[{"label":"别名","title":"StudioAlpha/轨迹.秘录"}]`)
	if closeErr := rwDB.Close(); err != nil || closeErr != nil {
		t.Fatalf("inject legacy glued author alias: %v / %v", err, closeErr)
	}

	reopened, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	ftsRO, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(dir, ftsCompanionFilename), "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer ftsRO.Close()
	var badCnt, goodCnt int
	_ = ftsRO.QueryRow(`SELECT COUNT(*) FROM bgm_extra_terms WHERE term_key='studioalpha' AND subject_id=85001`).Scan(&badCnt)
	_ = ftsRO.QueryRow(`SELECT COUNT(*) FROM bgm_extra_terms WHERE term_key='轨迹秘录' AND subject_id=85001`).Scan(&goodCnt)
	if badCnt != 0 || goodCnt == 0 {
		t.Fatalf("bgm_extra_terms bad author fragment=%d (want 0), valid title fragment=%d (want >0)", badCnt, goodCnt)
	}

	// 3. Generic fan-collection query "[StudioAlpha恶搞系列]" must NOT split out "StudioAlpha" and stays unmatched
	q := ParseSeriesHybrid("[StudioAlpha恶搞系列]", "[StudioAlpha恶搞系列]")
	if slices.Contains(q.Candidates, "StudioAlpha") {
		t.Fatalf("generic collection suffix must not split out creator name: %q", q.Candidates)
	}
	hits, err := reopened.SearchDetailed(t.Context(), q, false, 10)
	if err != nil {
		t.Fatal(err)
	}
	out := EvaluateOfflineMatch("[StudioAlpha恶搞系列]", q, hits, false, SeriesVolumeProbe{}, nil, DefaultMicroEngine())
	if out.Decision != MatchDecisionUnmatched {
		t.Fatalf("[StudioAlpha恶搞系列] must remain unmatched, got %+v", out)
	}
}

func TestSortLetterPrefixStripAndPureVolSubfolderParentFallback(t *testing.T) {
	t.Parallel()

	// 1. Alphabetical sort-bucket prefix "S_" stripped cleanly; legitimate titles preserved
	qSort := ParseSeriesHybrid("S_虚构剑客浪漫传奇北海道篇", "S_虚构剑客浪漫传奇北海道篇")
	if slices.Contains(qSort.Candidates, "S") {
		t.Fatalf("single sort-bucket letter 'S' leaked into candidates: %q", qSort.Candidates)
	}
	if !slices.Contains(qSort.Candidates, "虚构剑客浪漫传奇北海道篇") {
		t.Fatalf("expected stripped title candidate, got %q", qSort.Candidates)
	}
	for _, keep := range []string{"X-MEN", "G丸", "Aチャンネル"} {
		if got := stripLeadingSortLetterPrefix(keep); got != keep {
			t.Errorf("stripLeadingSortLetterPrefix(%q) = %q, must preserve intact title", keep, got)
		}
	}

	// 2. Pure volume-number subfolders (vol.01 / Vol_02 / v03 / 第01卷 / 第1册) trace back to parent series
	for _, sub := range []string{"vol.01", "Vol_02", "v03", "第01卷", "第1册"} {
		rel := "漫画桶/[虚构原作×虚构作画][星穹终局][01-10卷][未]/" + sub
		q := ParseSeriesHybrid(sub, rel)
		if !slices.Contains(q.Candidates, "星穹终局") {
			t.Errorf("subfolder %q failed parent fallback, got candidates=%q suffix=%q", sub, q.Candidates, q.SubfolderSuffix)
		}
		if !slices.Contains(q.Authors, "虚构原作") || !slices.Contains(q.Authors, "虚构作画") {
			t.Errorf("subfolder %q failed parent author inheritance, got authors=%q", sub, q.Authors)
		}
		if slices.Contains(q.Candidates, "vol.") || slices.Contains(q.Candidates, "vol") {
			t.Errorf("subfolder %q leaked bare vol fragment into candidates=%q", sub, q.Candidates)
		}
	}

	// 3. Standalone "vol.01" with no parent series never emits bare "vol."/"vol" candidate
	qLone := ParseSeriesHybrid("vol.01", "vol.01")
	for _, c := range qLone.Candidates {
		if k := NormalizeMatchKey(c); k == "vol" || k == "ch" || k == "chap" {
			t.Fatalf("standalone vol.01 leaked bare volume token %q into candidates=%q", c, qLone.Candidates)
		}
	}
}

func TestOpusReviewEdgeCasesSiblingLCPChapterBackfillAndReeditionComplete(t *testing.T) {
	t.Parallel()
	eng := DefaultMicroEngine()

	// P1: Same-script 1-2 char sibling works MUST NOT auto-bind via LCP (neither without author nor with shared author, neither with nor without MicroEngine)
	t.Run("same-script sibling works stay strictly below 0.72 even with shared author", func(t *testing.T) {
		pairs := []struct {
			queryRaw string
			candCN   string
			author   string
		}{
			{"[魔法学院的优等生]", "魔法学院的劣等生", ""},
			{"[魔法学院的优等生][虚构原作甲]", "魔法学院的劣等生", "虚构原作甲"},
			{"[为美好的异界献上爆焰]", "为美好的异界献上祝福", ""},
			{"[为美好的异界献上爆焰][虚构原作乙]", "为美好的异界献上祝福", "虚构原作乙"},
		}
		for _, p := range pairs {
			q := ParseSeriesHybrid(p.queryRaw, p.queryRaw)
			cand := SubjectCandidate{
				ID: 86001, Platform: PlatformComic, IsSeries: true,
				Name: p.candCN, NameCN: p.candCN,
			}
			if p.author != "" {
				cand.Authors = []database.Author{{Name: p.author}}
			}
			sc, _ := ScoreCandidateDetailed(q, cand, false)
			if sc >= AutoMatchMinConfidence {
				t.Fatalf("ScoreCandidateDetailed(%q vs %q) = %.3f, must stay < %.2f", p.queryRaw, p.candCN, sc, AutoMatchMinConfidence)
			}
			for _, e := range []*MicroEngine{nil, eng} {
				out := EvaluateOfflineMatch(p.queryRaw, q, []SearchHit{{Candidate: cand, RecallTier: RecallTierPrefix}}, false, SeriesVolumeProbe{}, nil, e)
				if out.Decision != MatchDecisionUnmatched || out.BestConfidence >= AutoMatchMinConfidence {
					t.Fatalf("EvaluateOfflineMatch(%q vs %q, eng=%v) = %s %.3f, want unmatched < 0.72", p.queryRaw, p.candCN, e != nil, out.Decision, out.BestConfidence)
				}
			}
		}
	})

	// P2-1: Unprobed "[158完]" (chapter-numbered folder when shouldProbe==false) MUST NOT trigger forward volOverflowElim against 18-vol ENDED subject (§5.9)
	t.Run("unprobed chapter-count [158完] never triggers forward volOverflowElim", func(t *testing.T) {
		vol18 := 18
		raw := "[苍穹连载物语][虚构作者丁][158完]"
		q := ParseSeriesHybrid(raw, raw)
		cand := SubjectCandidate{
			ID: 86002, Platform: PlatformComic, IsSeries: true,
			Name: "苍穹连载物语", NameCN: "苍穹连载物语", Status: "ENDED",
			TotalVolumes: &vol18,
			Authors:      []database.Author{{Name: "虚构作者丁"}},
		}
		// Zero SeriesVolumeProbe simulates shouldProbe==false (books not probed, IsChapterMode unknown)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: cand, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 86002 {
			t.Fatalf("unprobed [158完] falsely triggered forward overflow against 18-vol ENDED subject: %+v", out)
		}
	})

	// P2-2: Compressed re-edited edition ("[经典漫画 完全版][全18卷]") falls back cleanly to 34-vol standard main entry when no 完全版 entry exists
	t.Run("compressed re-edited edition skips reverse complete-volume veto against plain standard edition", func(t *testing.T) {
		vol34 := 34
		raw := "[星海传说 完全版][虚构作者戊][全18卷]"
		q := ParseSeriesHybrid(raw, raw)
		cand := SubjectCandidate{
			ID: 86003, Platform: PlatformComic, IsSeries: true,
			Name: "星海传说", NameCN: "星海传说", Status: "ENDED",
			TotalVolumes: &vol34,
			Authors:      []database.Author{{Name: "虚构作者戊"}},
		}
		out := EvaluateOfflineMatch(raw, q, []SearchHit{{Candidate: cand, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 18, NetVolumeCount: 18}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 86003 {
			t.Fatalf("compressed 完全版 [全18卷] should still match 34-vol plain edition when no 完全版 exists, got %+v", out)
		}
	})

	// Holdout regression guards: parenthesized spin-off "独立主角(母作外传)" and sequel with distinct subtitle "母作II-独立续作"
	t.Run("parenthesized spinoff matches standalone outer title and sequel distinct subtitle matches exact title", func(t *testing.T) {
		vol4 := 4
		rawSpin := "[星辉公主(苍穹纪外传)][虚构作者己][4完]"
		qSpin := ParseSeriesHybrid(rawSpin, rawSpin)
		candSpin := SubjectCandidate{
			ID: 86004, Platform: PlatformComic, IsSeries: true,
			Name: "星辉公主", NameCN: "星辉公主", Status: "ENDED",
			TotalVolumes: &vol4,
			Authors:      []database.Author{{Name: "虚构作者己"}},
		}
		outSpin := EvaluateOfflineMatch(rawSpin, qSpin, []SearchHit{{Candidate: candSpin, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
		if outSpin.Decision != MatchDecisionMatched || outSpin.Metadata.SubjectID != 86004 {
			t.Fatalf("parenthesized spinoff should match standalone outer title 86004, got %+v", outSpin)
		}

		rawSub := "[秋酿物语II-北国酒藏][虚构作者庚][4完]"
		qSub := ParseSeriesHybrid(rawSub, rawSub)
		candSub := SubjectCandidate{
			ID: 86005, Platform: PlatformComic, IsSeries: true,
			Name: "北国酒藏", NameCN: "北国酒藏", Status: "ENDED",
			TotalVolumes: &vol4,
			Authors:      []database.Author{{Name: "虚构作者庚"}},
		}
		outSub := EvaluateOfflineMatch(rawSub, qSub, []SearchHit{{Candidate: candSub, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
		if outSub.Decision != MatchDecisionMatched || outSub.Metadata.SubjectID != 86005 {
			t.Fatalf("sequel with distinct subtitle should match exact subtitle 86005, got %+v", outSub)
		}

		// Single-volume tag "[单3卷]" disambiguates trailing " 3" from sequel generation
		vol10 := 10
		rawSingle := "[虚构作者辛]四格日常Daily 3[天角][单3卷][PDF]"
		qSingle := ParseSeriesHybrid(rawSingle, rawSingle)
		candSingle := SubjectCandidate{
			ID: 86006, Platform: PlatformComic, IsSeries: true,
			Name: "四格日常", NameCN: "四格日常", Status: "ONGOING",
			TotalVolumes: &vol10,
			Authors:      []database.Author{{Name: "虚构作者辛"}},
		}
		outSingle := EvaluateOfflineMatch(rawSingle, qSingle, []SearchHit{{Candidate: candSingle, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 1, NetVolumeCount: 1}, nil, eng)
		if outSingle.Decision != MatchDecisionMatched || outSingle.Metadata.SubjectID != 86006 {
			t.Fatalf("single-volume [单3卷] folder should not trigger sequel veto, got %+v", outSingle)
		}

		// Combined volume+edition bracket "[13卷全完全版]" is treated as noise+edition hint, not an author
		vol20 := 20
		rawComb := "[双页][14岁物语][13卷全完全版]"
		qComb := ParseSeriesHybrid(rawComb, rawComb)
		if slices.Contains(qComb.Authors, "13卷全完全版") {
			t.Fatalf("combined volume+edition bracket leaked into Authors: %q", qComb.Authors)
		}
		candComb := SubjectCandidate{
			ID: 86007, Platform: PlatformComic, IsSeries: true,
			Name: "14岁物语", NameCN: "14岁物语", Status: "ENDED",
			TotalVolumes: &vol20,
			Authors:      []database.Author{{Name: "虚构作者壬"}},
		}
		outComb := EvaluateOfflineMatch(rawComb, qComb, []SearchHit{{Candidate: candComb, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
		if outComb.Decision != MatchDecisionMatched || outComb.Metadata.SubjectID != 86007 {
			t.Fatalf("combined [13卷全完全版] should fall back cleanly to 20-vol standard edition 86007, got %+v", outComb)
		}
		if v, ok := extractExplicitCompleteVolumes("[虚构作者][示例漫画][Vol.01-Vol.10END]"); !ok || v != 10 {
			t.Fatalf("extractExplicitCompleteVolumes Vol.01-Vol.10END = (%d, %v), want (10, true)", v, ok)
		}
	})
}

func TestSubtitleAndGenerationPrefixAntiHijackGuard(t *testing.T) {
	t.Parallel()
	eng := DefaultMicroEngine()
	vol25 := 25
	vol28 := 28
	vol16 := 16
	vol11 := 11
	vol31 := 31
	vol23 := 23
	vol18 := 18
	vol20 := 20
	vol27 := 27
	vol10 := 10
	vol14 := 14

	// 1. Latin acronym core + subtitle with "的": matches genuine sub-series ("XYZ遗落星城"), caps parent ("特训导师XYZ") <= 0.62
	t.Run("acronym stem + subtitle matches independent sub-series and blocks parent hijack", func(t *testing.T) {
		candParent := SubjectCandidate{
			ID: 87001, Platform: PlatformComic, IsSeries: true,
			Name: "XYZ", NameCN: "特训导师XYZ", Status: "ENDED", TotalVolumes: &vol25,
			Authors: []database.Author{{Name: "虚构藤泽"}},
		}
		candSub := SubjectCandidate{
			ID: 87002, Platform: PlatformComic, IsSeries: true,
			Name: "XYZ パラダイス", NameCN: "XYZ遗落星城", Status: "ONGOING",
			Authors: []database.Author{{Name: "虚构藤泽"}},
		}
		for _, raw := range []string{
			"[特训导师XYZ‧遗落的星城][虚构藤泽][Vol.01-Vol.18][东立]",
			"[虚构藤泽][特训导师XYZ 遗落的星城][东立][20未]",
		} {
			q := ParseSeriesHybrid(raw, raw)
			if q.Candidates[0] == "特训导师XYZ" {
				t.Fatalf("Head A must not promote truncated bare stem ahead of full subtitle title: %q", q.Candidates)
			}
			out := EvaluateOfflineMatch(raw, q, []SearchHit{
				{Candidate: candParent, RecallTier: RecallTierPrefix},
				{Candidate: candSub, RecallTier: RecallTierAuthor},
			}, false, SeriesVolumeProbe{TotalFiles: 18, NetVolumeCount: 18}, nil, eng)
			if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 87002 || out.BestConfidence < 0.85 {
				t.Fatalf("%s: expected sub-series 87002 >= 0.85, got %+v", raw, out)
			}
			for _, c := range out.TopCandidates {
				if c.ID == 87001 && c.Confidence > 0.62 {
					t.Fatalf("%s: bare parent 87001 must be capped <= 0.62, got %.3f", raw, c.Confidence)
				}
			}
		}
	})

	// 2. Cross-English-infix sequel + solo-author vs co-authored spin-off precision tie-break (16-vol & chapter subfolder)
	t.Run("cross-English-infix sequel beats bare parent and co-authored spin-off via solo precision & volumes", func(t *testing.T) {
		candParent := SubjectCandidate{
			ID: 87010, Platform: PlatformComic, IsSeries: true,
			Name: "星辰斗士", NameCN: "星辰斗士", Status: "ENDED", TotalVolumes: &vol28,
			Authors: []database.Author{{Name: "虚构车田"}},
		}
		candSolo := SubjectCandidate{
			ID: 87011, Platform: PlatformComic, IsSeries: true,
			Name: "星辰斗士 NEXT ERA 冥界神话", NameCN: "星辰斗士 NEXT ERA 冥界神话", Status: "ENDED", TotalVolumes: &vol16, Rank: 9800,
			Authors: []database.Author{{Name: "虚构车田"}, {Name: "周刊少年Champion"}},
		}
		candCoAuth := SubjectCandidate{
			ID: 87012, Platform: PlatformComic, IsSeries: true,
			Name: "星辰斗士 LOST CANVAS 冥界神话", NameCN: "星辰斗士 LOST CANVAS 冥界神话", Status: "ENDED", TotalVolumes: &vol25, Rank: 2500,
			Authors: []database.Author{{Name: "虚构车田"}, {Name: "虚构手代木"}, {Name: "周刊少年Champion"}},
		}
		hits := []SearchHit{
			{Candidate: candParent, RecallTier: RecallTierAuthor},
			{Candidate: candCoAuth, RecallTier: RecallTierAuthor},
			{Candidate: candSolo, RecallTier: RecallTierAuthor},
		}
		// 1-16卷 subfolder
		qVol := ParseSeriesHybrid("1-16卷", "合集/[虚构车田][星辰斗士 冥界神话][16卷+142-223话完]/1-16卷")
		outVol := EvaluateOfflineMatch("1-16卷", qVol, hits, false, SeriesVolumeProbe{TotalFiles: 16, NetVolumeCount: 16}, nil, eng)
		if outVol.Decision != MatchDecisionMatched || outVol.Metadata.SubjectID != 87011 || outVol.BestConfidence < 0.85 {
			t.Fatalf("1-16卷 subfolder expected solo sequel 87011 >= 0.85, got %+v", outVol)
		}
		// 142-223话 chapter subfolder (no volume count -> solo-author precision wins)
		qCh := ParseSeriesHybrid("142-223话", "合集/[虚构车田][星辰斗士 冥界神话][16卷+142-223话完]/142-223话")
		outCh := EvaluateOfflineMatch("142-223话", qCh, hits, false, SeriesVolumeProbe{TotalFiles: 82, IsChapterMode: true, MaxChapter: 223}, nil, eng)
		if outCh.Decision != MatchDecisionMatched || outCh.Metadata.SubjectID != 87011 || outCh.BestConfidence < 0.85 {
			t.Fatalf("142-223话 chapter subfolder expected solo sequel 87011 >= 0.85, got %+v", outCh)
		}
	})

	// 3. Japanese connecting particle の folded to 之 aligns subtitle cleanly ("解印之章" <-> "解印の章")
	t.Run("Japanese の->之 alignment matches sub-series and blocks bare parent", func(t *testing.T) {
		candParent := SubjectCandidate{
			ID: 87020, Platform: PlatformComic, IsSeries: true,
			Name: "まもって星月守护!", NameCN: "星月守护！", Status: "ENDED", TotalVolumes: &vol11,
			Authors: []database.Author{{Name: "虚构樱野"}},
		}
		candSub := SubjectCandidate{
			ID: 87021, Platform: PlatformComic, IsSeries: true,
			Name: "まもって星月守护！ 解印の章", NameCN: "", Status: "ONGOING",
			Authors: []database.Author{{Name: "虚构樱野"}},
		}
		raw := "[星月守护！解印之章][虚构樱野][Vol.01-Vol.02]"
		q := ParseSeriesHybrid(raw, raw)
		out := EvaluateOfflineMatch(raw, q, []SearchHit{
			{Candidate: candParent, RecallTier: RecallTierAuthor},
			{Candidate: candSub, RecallTier: RecallTierFTS},
		}, false, SeriesVolumeProbe{TotalFiles: 2, NetVolumeCount: 2}, nil, eng)
		if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 87021 || out.BestConfidence < 0.85 {
			t.Fatalf("expected の->之 sub-series 87021 >= 0.85, got %+v", out)
		}
	})

	// 4-8. Five unindexed generation-prefix / arc-suffix / subtitle sequels MUST stay unmatched <= 0.62
	t.Run("generation-prefix and unindexed arc/subtitle sequels stay unmatched <= 0.62", func(t *testing.T) {
		cases := []struct {
			name  string
			raw   string
			cands []SubjectCandidate
			probe SeriesVolumeProbe
		}{
			{
				name: "exclamation generation prefix blocks bare parent and wrong-prefix sibling",
				raw:  "[活力!闹剧一家][虚构浜冈][Vol.01-Vol.23]",
				cands: []SubjectCandidate{
					{ID: 87030, Platform: PlatformComic, IsSeries: true, Name: "闹剧一家", NameCN: "闹剧一家", Status: "ENDED", TotalVolumes: &vol31, Authors: []database.Author{{Name: "虚构浜冈"}}},
					{ID: 87031, Platform: PlatformComic, IsSeries: true, Name: "元初！闹剧一家", NameCN: "元初！闹剧一家", Status: "ENDED", TotalVolumes: &vol28, Authors: []database.Author{{Name: "虚构浜冈"}}},
				},
				probe: SeriesVolumeProbe{TotalFiles: 23, NetVolumeCount: 23},
			},
			{
				name: "Head A truncation guard + 之卷 arc suffix blocks bare parent",
				raw:  "[幻兽图鉴 星影之卷][虚构小西]",
				cands: []SubjectCandidate{
					{ID: 87032, Platform: PlatformComic, IsSeries: true, Name: "幻兽图鉴", NameCN: "幻兽图鉴", Status: "ENDED", TotalVolumes: &vol23, Authors: []database.Author{{Name: "虚构小西"}}},
				},
				probe: SeriesVolumeProbe{TotalFiles: 2, NetVolumeCount: 2},
			},
			{
				name: "independent 完结篇 sequel blocks bare parent",
				raw:  "[新‧暗影行者 完结篇][虚构黑丸、虚构夏原]",
				cands: []SubjectCandidate{
					{ID: 87033, Platform: PlatformComic, IsSeries: true, Name: "新暗影行者", NameCN: "新暗影行者", Status: "ENDED", TotalVolumes: &vol18, Authors: []database.Author{{Name: "虚构黑丸"}, {Name: "虚构夏原"}}},
				},
				probe: SeriesVolumeProbe{TotalFiles: 4, NetVolumeCount: 4},
			},
			{
				name: "unseparated CJK 篇 arc suffix blocks bare parent",
				raw:  "[深渊王女幻梦篇][虚构光永]",
				cands: []SubjectCandidate{
					{ID: 87034, Platform: PlatformComic, IsSeries: true, Name: "深渊王女", NameCN: "深渊王女", Status: "ENDED", TotalVolumes: &vol20, Authors: []database.Author{{Name: "虚构光永"}}},
				},
				probe: SeriesVolumeProbe{TotalFiles: 2, NetVolumeCount: 2},
			},
			{
				name: "unindexed movie/arc subtitle blocks both 27-vol and 0-vol parent entries",
				raw:  "[虚构荒川][炼金战记 星穹的征服者][1-2End]",
				cands: []SubjectCandidate{
					{ID: 87035, Platform: PlatformComic, IsSeries: true, Name: "炼金战记", NameCN: "炼金战记", Status: "ENDED", TotalVolumes: &vol27, Authors: []database.Author{{Name: "虚构荒川"}}},
					{ID: 87036, Platform: PlatformComic, IsSeries: true, Name: "炼金战记 竖屏彩版", NameCN: "炼金战记", Status: "ENDED", Authors: []database.Author{{Name: "虚构荒川"}}},
				},
				probe: SeriesVolumeProbe{TotalFiles: 2, NetVolumeCount: 2},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				q := ParseSeriesHybrid(tc.raw, tc.raw)
				hits := make([]SearchHit, len(tc.cands))
				for i, c := range tc.cands {
					hits[i] = SearchHit{Candidate: c, RecallTier: RecallTierAuthor}
				}
				for _, e := range []*MicroEngine{nil, eng} {
					out := EvaluateOfflineMatch(tc.raw, q, hits, false, tc.probe, nil, e)
					if out.Decision != MatchDecisionUnmatched || out.BestConfidence > 0.62 {
						t.Fatalf("%s (eng=%v): expected unmatched <= 0.62, got %s %.3f (top=%+v)", tc.name, e != nil, out.Decision, out.BestConfidence, out.TopCandidates)
					}
				}
			})
		}
	})

	// Non-regression guards: bilingual alias pairs, English+Chinese translations, symmetric cover taglines,
	// edition alias matching (典藏版 on 新装版), and publisher-only Bangumi Authors not causing false authorMismatch.
	t.Run("non-regression on bilingual aliases, cover taglines, edition aliases, and publisher-only entries", func(t *testing.T) {
		// 1. Regional bilingual alias pair ("钢甲女警 钢甲女刑警") stays matched
		qReg := ParseSeriesHybrid("[虚构结城][钢甲女警 钢甲女刑警][20完]", "[虚构结城][钢甲女警 钢甲女刑警][20完]")
		cReg := SubjectCandidate{ID: 87040, Platform: PlatformComic, IsSeries: true, Name: "钢甲女警", NameCN: "钢甲女警", Status: "ENDED", TotalVolumes: &vol20, Authors: []database.Author{{Name: "虚构结城"}}}
		if out := EvaluateOfflineMatch(qReg.Raw, qReg, []SearchHit{{Candidate: cReg, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng); out.Decision != MatchDecisionMatched {
			t.Fatalf("regional alias pair regressed: %+v", out)
		}

		// 2. English + Chinese bilingual title ("KAZE~疾风") stays matched
		qBi := ParseSeriesHybrid("[虚构猿渡][KAZE~疾风][4完]", "[虚构猿渡][KAZE~疾风][4完]")
		cBi := SubjectCandidate{ID: 87041, Platform: PlatformComic, IsSeries: true, Name: "KAZE", NameCN: "KAZE", Status: "ENDED", Authors: []database.Author{{Name: "虚构猿渡"}}}
		if out := EvaluateOfflineMatch(qBi.Raw, qBi, []SearchHit{{Candidate: cBi, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng); out.Decision != MatchDecisionMatched {
			t.Fatalf("English+Chinese bilingual title regressed: %+v", out)
		}

		// 3. Symmetric publisher cover tagline ("虚构剑神-天启剑魂-") stays matched
		qTag := ParseSeriesHybrid("[虚构渡濑][虚构剑神-天启剑魂-][1-16未]", "[虚构渡濑][虚构剑神-天启剑魂-][1-16未]")
		cTag := SubjectCandidate{ID: 87042, Platform: PlatformComic, IsSeries: true, Name: "虚构剑神", NameCN: "虚构剑神", Status: "ENDED", TotalVolumes: &vol25, Authors: []database.Author{{Name: "虚构渡濑"}}}
		if out := EvaluateOfflineMatch(qTag.Raw, qTag, []SearchHit{{Candidate: cTag, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 16, NetVolumeCount: 16}, nil, eng); out.Decision != MatchDecisionMatched {
			t.Fatalf("symmetric cover tagline regressed: %+v", out)
		}

		// 4. Edition alias alignment: "海滨纪行 典藏版" matches 10-vol "海滨纪行 新装版" carrying alias "典藏版" over 14-vol plain edition
		qEd := ParseSeriesHybrid("[虚构芦奈野][海滨纪行 典藏版][Vol.01-Vol.10END]", "[虚构芦奈野][海滨纪行 典藏版][Vol.01-Vol.10END]")
		cEdPlain := SubjectCandidate{ID: 87043, Platform: PlatformComic, IsSeries: true, Name: "海滨纪行", NameCN: "海滨纪行", Status: "ENDED", TotalVolumes: &vol14, Authors: []database.Author{{Name: "虚构芦奈野"}}}
		cEdNew := SubjectCandidate{ID: 87044, Platform: PlatformComic, IsSeries: true, Name: "海滨纪行 新装版", NameCN: "海滨纪行 新装版", Status: "ONGOING", TotalVolumes: &vol10, Authors: []database.Author{{Name: "虚构芦奈野"}}, AlternateTitles: []database.AlternateTitle{{Label: "版本名", Title: "海滨纪行 典藏版"}}}
		if out := EvaluateOfflineMatch(qEd.Raw, qEd, []SearchHit{{Candidate: cEdPlain, RecallTier: RecallTierExact}, {Candidate: cEdNew, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{TotalFiles: 10, NetVolumeCount: 10}, nil, eng); out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 87044 {
			t.Fatalf("edition alias 典藏版 expected 87044 over 87043, got %+v", out)
		}

		// 5. Publisher-only Bangumi Authors entry ("某出版") must NOT trigger false authorMismatch
		qPubOnly := ParseSeriesHybrid("[侠客行──九真谱（二版）][虚构麦人]", "[侠客行──九真谱（二版）][虚构麦人]")
		cPubOnly := SubjectCandidate{ID: 87045, Platform: PlatformComic, IsSeries: true, Name: "侠客行:九真谱", NameCN: "侠客行:九真谱", Status: "ONGOING", Authors: []database.Author{{Name: "虚构大辣出版"}}}
		if out := EvaluateOfflineMatch(qPubOnly.Raw, qPubOnly, []SearchHit{{Candidate: cPubOnly, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng); out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != 87045 {
			t.Fatalf("publisher-only Bangumi Authors triggered false authorMismatch: %+v", out)
		}
	})
}
