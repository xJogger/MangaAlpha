package bangumi

import (
	"slices"
	"testing"
)

func TestParserTwoDigitDateBracketsDenoisedWithoutHurtingFractions(t *testing.T) {
	t.Parallel()

	// Pure two-digit date brackets must be treated as noise and never enter Authors.
	for _, tc := range []struct {
		raw       string
		wantTitle string
	}{
		{"[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]", "ナースな彼女の××管理"},
		{"[19-09] 测试作品 [中国翻訳]", "测试作品"},
		{"[19.09.01] 测试作品 [DL版]", "测试作品"},
		{"[24/12/31] 测试作品", "测试作品"},
	} {
		parsed := ParseSeriesName(tc.raw)
		if len(parsed.Authors) != 0 {
			t.Errorf("ParseSeriesName(%q).Authors = %v, want empty", tc.raw, parsed.Authors)
		}
		if len(parsed.Candidates) == 0 || parsed.Candidates[0] != tc.wantTitle {
			t.Errorf("ParseSeriesName(%q).Candidates = %v, want first %q", tc.raw, parsed.Candidates, tc.wantTitle)
		}
	}

	// Fractions such as 1/2 and 3/4 must NEVER be treated as two-digit dates.
	for _, tok := range []string{"1/2", "3/4", "19.9", "19.00", "19.13", "19.09.32"} {
		if IsNoiseBracket(tok) {
			t.Errorf("IsNoiseBracket(%q) = true, want false", tok)
		}
	}
	for _, tok := range []string{"19.09", "19-09", "19/09", "19.09.01", "24-12-31"} {
		if !IsNoiseBracket(tok) {
			t.Errorf("IsNoiseBracket(%q) = false, want true", tok)
		}
	}
	if p := ParseSeriesName("[1/2]"); !slices.Equal(p.Candidates, []string{"1/2"}) {
		t.Errorf("fraction bracket title [1/2] was unexpectedly dropped: %+v", p)
	}
	if p := ParseSeriesName("[3/4]"); !slices.Equal(p.Candidates, []string{"3/4"}) {
		t.Errorf("fraction bracket title [3/4] was unexpectedly dropped: %+v", p)
	}
	if p := ParseSeriesName("[19.09][测试作品]"); slices.Contains(p.Candidates, "19.09") || slices.Contains(p.Authors, "19.09") {
		t.Errorf("two-digit date [19.09] leaked into bracket-only parse: %+v", p)
	}
	if p := ParseSeriesName("《1/2》 Vol.01-12"); !slices.Equal(p.Candidates, []string{"1/2"}) {
		t.Errorf("fraction title 1/2 broken: %+v", p)
	}
}

func TestParserExtractsOutsideAndSubfolderEditionHints(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw        string
		relPath    string
		wantFamily string
		wantSuffix string
	}{
		{"钢之炼金术师 完全版", "", editionFamilyKanzenban, ""},
		{"灌篮高手 新装再编版", "", editionFamilyShinsouSaihen, ""},
		{"灌篮高手 新装再編版", "", editionFamilyShinsouSaihen, ""},
		{"龙珠 爱藏版", "", editionFamilyAizoban, ""},
		{"ドラゴンボール 愛蔵版", "", editionFamilyAizoban, ""},
		{"剑风传奇 豪华版", "", editionFamilyDeluxe, ""},
		{"Berserk Deluxe Edition", "", editionFamilyDeluxe, ""},
		{"幽游白书 典藏版", "", editionFamilyCollector, ""},
		{"棋魂 珍藏版", "", editionFamilyCollector, ""},
		{"作品 新装版", "", editionFamilyShinsouban, ""},
		{"作品 文库版", "", editionFamilyBunkoban, ""},
		{"作品 究极版", "", editionFamilyUltimate, ""},
		{"作品 终极版", "", editionFamilyUltimate, ""},
		{"作品 宽开本", "", editionFamilyWideban, ""},
		{"作品 ワイド版", "", editionFamilyWideban, ""},
		{"作品 合订本", "", editionFamilyOmnibus, ""},
		{"作品 2合1", "", editionFamilyOmnibus, ""},
		{"作品 3合1", "", editionFamilyOmnibus, ""},
		{"作品 Omnibus", "", editionFamilyOmnibus, ""},
		{"作品 盒装版", "", editionFamilyBoxset, ""},
		{"海贼王 全彩版", "", editionFamilyFullColor, ""},
		{"作品 特装版", "", editionFamilySpecial, ""},
		{"作品 限定版", "", editionFamilyLimited, ""},
		{"完全版", "漫画库/钢之炼金术师/完全版", editionFamilyKanzenban, "完全版"},
		{"新装再编版", "漫画库/灌篮高手/新装再编版", editionFamilyShinsouSaihen, "新装再编版"},
		{"01. 豪华版", "漫画库/剑风传奇/01. 豪华版", editionFamilyDeluxe, "豪华版"},
		{"ワイド版", "漫画库/某漫画/ワイド版", editionFamilyWideban, "宽开本"},
	}

	for _, tc := range cases {
		parsed := ParseSeriesWithPath(tc.raw, tc.relPath)
		fams := extractEditionFamiliesFromHints(parsed.EditionHints)
		if !slices.Contains(fams, tc.wantFamily) {
			t.Errorf("ParseSeriesWithPath(%q, %q): EditionHints=%v families=%v, want %q",
				tc.raw, tc.relPath, parsed.EditionHints, fams, tc.wantFamily)
		}
		if parsed.SubfolderSuffix != tc.wantSuffix {
			t.Errorf("ParseSeriesWithPath(%q, %q): SubfolderSuffix=%q, want %q",
				tc.raw, tc.relPath, parsed.SubfolderSuffix, tc.wantSuffix)
		}
	}

	sub := ParseSeriesWithPath("完全版", "漫画库/钢之炼金术师/完全版")
	if !slices.Contains(sub.lookupTitles(), "钢之炼金术师 完全版") {
		t.Fatalf("expected subfolder lookupTitles to include combined edition title, got %v", sub.lookupTitles())
	}
}
