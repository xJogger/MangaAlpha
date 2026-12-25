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

func TestParserMultiLanguageNoiseBracketsAndTitlePreservation(t *testing.T) {
	t.Parallel()

	for _, noise := range []string{
		"日本語", "日本语", "日语", "日文",
		"英語", "英语", "英文",
		"韓国語", "韩语", "韩文",
		"中国語、日本語", "中文, 日文", "中文，英文", "Chinese / Japanese", "繁中／简中", "中国翻訳·無修正·DL版", "日本語・DL版",
	} {
		if !IsNoiseBracket(noise) {
			t.Errorf("IsNoiseBracket(%q) = false, want true", noise)
		}
	}

	// Real titles or mixed brackets containing non-noise segments must NEVER be treated as noise.
	for _, keep := range []string{
		"春、夏", "星光、中文", "青空 / 苍穹", "1/2", "3/4", "19/09/32", "星光社・青空", "、",
	} {
		if IsNoiseBracket(keep) {
			t.Errorf("IsNoiseBracket(%q) = true, want false", keep)
		}
	}

	parsed := ParseSeriesName("[星光社 (青空)] 苍穹幻想物语: 远方星辰 [中国語、日本語] [DL版]")
	if len(parsed.Candidates) == 0 || parsed.Candidates[0] != "苍穹幻想物语: 远方星辰" {
		t.Fatalf("Candidates = %v, want first 苍穹幻想物语: 远方星辰", parsed.Candidates)
	}
	for _, a := range parsed.Authors {
		if a == "中国语、日本语" || a == "中国語、日本語" || a == "日本语" || a == "日本語" {
			t.Fatalf("multi-language noise bracket leaked into Authors: %v", parsed.Authors)
		}
	}

	// Real title with Ideographic comma must survive bracket-only and plain layouts.
	season := ParseSeriesName("[春、夏]")
	if !slices.Contains(season.Candidates, "春、夏") {
		t.Fatalf("title [春、夏] dropped as noise: %+v", season)
	}
}

func TestStripUnclosedTailFaultTolerantBrackets(t *testing.T) {
	t.Parallel()

	// Leading mismatched brackets MUST NOT truncate the real title that follows.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"[社团] (C99] 真实书名", "[社团] (C99] 真实书名"},
		{"[社团 (作者] 真实书名", "[社团 (作者] 真实书名"},
		{"[社团] (C99] 真实书名 [138未", "[社团] (C99] 真实书名"},
		{"[社团 (作者] 真实书名 [138未)", "[社团 (作者] 真实书名"},
		// All 6 existing tail-truncation regression cases.
		{"银色列车 [未整理", "银色列车"},
		{"银色列车 (未补齐", "银色列车"},
		{"银色列车（连载中", "银色列车"},
		{"银色列车【出版信息", "银色列车"},
		{"银色列车 [138未)", "银色列车"},
		{"[银色列车][138未", "[银色列车]"},
	} {
		if got := stripUnclosedTail(tc.in); got != tc.want {
			t.Errorf("stripUnclosedTail(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// End-to-end ParseSeriesName preserves the real title after leading mismatched brackets.
	p1 := ParseSeriesName("[虚构社团 (虚构作者] 真实书名")
	if !slices.Contains(p1.Candidates, "真实书名") {
		t.Fatalf("ParseSeriesName lost title after nested mismatched bracket: %+v", p1)
	}
	p2 := ParseSeriesName("[虚构社团] (C99] 真实书名")
	foundTitle := false
	for _, c := range p2.Candidates {
		if c == "真实书名" || c == "(C99] 真实书名" {
			foundTitle = true
			break
		}
	}
	if !foundTitle {
		t.Fatalf("ParseSeriesName truncated title after leading mismatched (C99]: %+v", p2)
	}
}

func TestStructuredCatalogPrefixDualValveAndAdjacentParenAuthor(t *testing.T) {
	t.Parallel()

	t.Run("positive catalog prefix and adjacent paren author extraction", func(t *testing.T) {
		p1 := ParseSeriesName("TCA0255[虚构星海][虚构青木][Vol.01末][东立]")
		if len(p1.Candidates) == 0 || p1.Candidates[0] != "虚构星海" {
			t.Fatalf("TCA0255 candidates = %v, want first '虚构星海'", p1.Candidates)
		}
		if !slices.Contains(p1.Authors, "虚构青木") {
			t.Fatalf("TCA0255 authors = %v, want '虚构青木'", p1.Authors)
		}
		if slices.Contains(p1.Candidates, "TCA0255") || slices.Contains(p1.Authors, "TCA0255") {
			t.Fatalf("typical catalog prefix TCA0255 leaked: candidates=%v authors=%v", p1.Candidates, p1.Authors)
		}
		if p1.Publisher != "东立" {
			t.Fatalf("TCA0255 publisher = %q, want 东立", p1.Publisher)
		}

		// All strong catalog prefix morphologies with >=2 clean brackets strip cleanly.
		for _, raw := range []string{
			"TCA0246[虚构星海][虚构青木][东立]",
			"B0012[虚构星海][虚构青木][角川]",
			"M01[虚构星海][虚构青木][东立]",
			"TC-008[虚构星海][虚构青木][东立]",
			"TC-008-[虚构星海][虚构青木][东立]",
			"ABC123[虚构星海][虚构青木][东立]",
			"ABC-1234 [虚构星海][虚构青木][东立]",
			"001[虚构星海][虚构青木][东立]",
			"A[虚构星海][虚构青木][东立]",
			"0123[虚构星海][虚构青木][东立]",
			"2024[虚构星海][虚构青木][东立]",
		} {
			got := ParseSeriesName(raw)
			if len(got.Candidates) == 0 || got.Candidates[0] != "虚构星海" {
				t.Errorf("ParseSeriesName(%q).Candidates = %v, want first '虚构星海'", raw, got.Candidates)
			}
			if !slices.Contains(got.Authors, "虚构青木") {
				t.Errorf("ParseSeriesName(%q).Authors = %v, want '虚构青木'", raw, got.Authors)
			}
		}

		// Single bracket + adjacent valid (Author) + trailing bracket + catalog prefix:
		// prefix stripped to Candidates tail (never Authors), adjacent (Author) extracted.
		p2 := ParseSeriesName("CNA0137[虚构风铃](虚构白石)[Vol.01][角川]")
		if len(p2.Candidates) == 0 || p2.Candidates[0] != "虚构风铃" {
			t.Fatalf("CNA0137 candidates = %v, want first '虚构风铃'", p2.Candidates)
		}
		if p2.Candidates[len(p2.Candidates)-1] != "CNA0137" {
			t.Fatalf("CNA0137 fallback prefix not preserved at Candidates tail: %v", p2.Candidates)
		}
		if !slices.Equal(p2.Authors, []string{"虚构白石"}) {
			t.Fatalf("CNA0137 authors = %v, want [虚构白石]", p2.Authors)
		}
		if slices.Contains(p2.Candidates, "虚构白石") {
			t.Fatalf("adjacent paren author leaked into Candidates: %v", p2.Candidates)
		}
		if p2.Publisher != "角川" {
			t.Fatalf("CNA0137 publisher = %q, want 角川", p2.Publisher)
		}

		// Catalog prefix + single bracket + adjacent (Author) WITHOUT trailing bracket.
		p2NoTail := ParseSeriesName("TCA0238[虚构风铃](虚构白石)")
		if len(p2NoTail.Candidates) == 0 || p2NoTail.Candidates[0] != "虚构风铃" || p2NoTail.Candidates[len(p2NoTail.Candidates)-1] != "TCA0238" {
			t.Fatalf("TCA0238 without trailing bracket candidates = %v", p2NoTail.Candidates)
		}
		if !slices.Equal(p2NoTail.Authors, []string{"虚构白石"}) {
			t.Fatalf("TCA0238 without trailing bracket authors = %v, want [虚构白石]", p2NoTail.Authors)
		}

		// Single long >=4 CJK title bracket without adjacent paren author -> strip with fallback.
		pLong := ParseSeriesName("TCA0238[虚构星海边境物语][Vol.01][东立]")
		if len(pLong.Candidates) == 0 || pLong.Candidates[0] != "虚构星海边境物语" || pLong.Candidates[len(pLong.Candidates)-1] != "TCA0238" {
			t.Fatalf("single long CJK bracket candidates = %v", pLong.Candidates)
		}
		if slices.Contains(pLong.Authors, "TCA0238") {
			t.Fatalf("preserved prefix leaked into Authors: %v", pLong.Authors)
		}

		// No catalog prefix, single bracket + adjacent (Author) + trailing [Vol.01].
		p3 := ParseSeriesName("[虚构物语](虚构作者)[Vol.01]")
		if !slices.Equal(p3.Candidates, []string{"虚构物语"}) {
			t.Fatalf("[虚构物语](虚构作者)[Vol.01] candidates = %v, want [虚构物语]", p3.Candidates)
		}
		if !slices.Equal(p3.Authors, []string{"虚构作者"}) {
			t.Fatalf("[虚构物语](虚构作者)[Vol.01] authors = %v, want [虚构作者]", p3.Authors)
		}

		// Fullwidth parens adjacent author also works.
		p3FW := ParseSeriesName("[虚构物语]（虚构作者）[Vol.01]")
		if !slices.Equal(p3FW.Candidates, []string{"虚构物语"}) || !slices.Equal(p3FW.Authors, []string{"虚构作者"}) {
			t.Fatalf("fullwidth adjacent author failed: %+v", p3FW)
		}

		// Mixed-case potential title prefix with >=2 brackets keeps prefix at Candidates tail, never Authors.
		pMixed := ParseSeriesName("Area123[虚构星海][虚构青木][东立]")
		if len(pMixed.Candidates) == 0 || pMixed.Candidates[0] != "虚构星海" || pMixed.Candidates[len(pMixed.Candidates)-1] != "Area123" {
			t.Fatalf("Area123 candidates = %v, want first '虚构星海' and tail 'Area123'", pMixed.Candidates)
		}
		if slices.Contains(pMixed.Authors, "Area123") {
			t.Fatalf("Area123 leaked into Authors: %v", pMixed.Authors)
		}

		// 4-digit year prefix with >=2 clean brackets preserves year at Candidates tail (never Authors)
		// without displacing the first candidate on 2024[Title][Author].
		pYear2024 := ParseSeriesName("2024[虚构星海][虚构青木][东立]")
		if len(pYear2024.Candidates) == 0 || pYear2024.Candidates[0] != "虚构星海" || pYear2024.Candidates[len(pYear2024.Candidates)-1] != "2024" {
			t.Fatalf("2024 double-bracket candidates = %v, want first '虚构星海' and tail '2024'", pYear2024.Candidates)
		}
		if slices.Contains(pYear2024.Authors, "2024") {
			t.Fatalf("2024 leaked into Authors: %v", pYear2024.Authors)
		}
		pYear1984Double := ParseSeriesName("1984[虚构乔治][虚构译者][角川]")
		if len(pYear1984Double.Candidates) == 0 || pYear1984Double.Candidates[len(pYear1984Double.Candidates)-1] != "1984" {
			t.Fatalf("1984 double-bracket missing tail fallback candidate: %v", pYear1984Double.Candidates)
		}
		if slices.Contains(pYear1984Double.Authors, "1984") || !slices.Contains(pYear1984Double.Authors, "虚构乔治") {
			t.Fatalf("1984 double-bracket authors = %v, want '虚构乔治' without '1984'", pYear1984Double.Authors)
		}
		if pYear1984Double.Publisher != "角川" {
			t.Fatalf("1984 double-bracket publisher = %q, want 角川", pYear1984Double.Publisher)
		}

		// Single >=6-Han bracket without volume tag still strips catalog prefix with fallback.
		pLongNoVol := ParseSeriesName("TCA0238[虚构星海物语][东立]")
		if len(pLongNoVol.Candidates) == 0 || pLongNoVol.Candidates[0] != "虚构星海物语" || pLongNoVol.Candidates[len(pLongNoVol.Candidates)-1] != "TCA0238" {
			t.Fatalf("6-Han single bracket without vol candidates = %v", pLongNoVol.Candidates)
		}
		if slices.Contains(pLongNoVol.Authors, "TCA0238") {
			t.Fatalf("6-Han single bracket prefix leaked into Authors: %v", pLongNoVol.Authors)
		}

		// Single-letter catalog prefix WITH adjacent volume tag and long non-name bracket strips cleanly.
		pSingleAlphaVol := ParseSeriesName("A[虚构星海边境物语][Vol.01]")
		if len(pSingleAlphaVol.Candidates) == 0 || pSingleAlphaVol.Candidates[0] != "虚构星海边境物语" {
			t.Fatalf("single-alpha with volume tag candidates = %v, want first '虚构星海边境物语'", pSingleAlphaVol.Candidates)
		}

		// Catalog prefix before bracketed descending hyphen code title [009-1] strips cleanly.
		pCat009 := ParseSeriesName("TCA0255[009-1][虚构石森][角川]")
		if len(pCat009.Candidates) == 0 || pCat009.Candidates[0] != "009-1" {
			t.Fatalf("TCA0255[009-1] candidates = %v, want first '009-1'", pCat009.Candidates)
		}
		if !slices.Contains(pCat009.Authors, "虚构石森") || slices.Contains(pCat009.Authors, "009-1") {
			t.Fatalf("TCA0255[009-1] authors = %v, want '虚构石森' without '009-1'", pCat009.Authors)
		}
	})

	t.Run("anti-examples zero false stripping and immune real titles", func(t *testing.T) {
		for _, tc := range []struct {
			raw        string
			wantTitle  string
			wantAuthor string
			wantPub    string
		}{
			{"AKB0048[虚构森田][角川]", "AKB0048", "虚构森田", "角川"},
			{"AKB0048[虚构森田][Vol.01][角川]", "AKB0048", "虚构森田", "角川"},
			{"AKB0048[01][虚构森田]", "AKB0048", "虚构森田", ""},
			{"AKB0048[虚构美树子][角川]", "AKB0048", "虚构美树子", "角川"},
			{"AKB0048[青木留美子][东立]", "AKB0048", "青木留美子", "东立"},
			{"AKB0048[虚构乔治·奥威尔][角川]", "AKB0048", "虚构乔治·奥威尔", "角川"},
			{"AKB0048[虚构・晴彦][东立]", "AKB0048", "虚构・晴彦", "东立"},
			{"AKB0048[あずまきよひこ][角川]", "AKB0048", "あずまきよひこ", "角川"},
			{"AKB0048[あずまきよひこ][Vol.01][角川]", "AKB0048", "あずまきよひこ", "角川"},
			{"GTO[虚构藤田]", "GTO", "虚构藤田", ""},
			{"AKIRA[虚构大友]", "AKIRA", "虚构大友", ""},
			{"ONE PIECE[虚构尾田]", "ONE PIECE", "虚构尾田", ""},
			{"SPY×FAMILY[虚构远藤]", "SPY×FAMILY", "虚构远藤", ""},
			{"Dr.STONE[虚构稻垣]", "Dr.STONE", "虚构稻垣", ""},
			{"20世纪少年[虚构浦泽]", "20世纪少年", "虚构浦泽", ""},
			{"3月のライオン[虚构羽海野]", "3月のライオン", "虚构羽海野", ""},
			{"86[虚构安里]", "86", "虚构安里", ""},
			{"H2[虚构安达]", "H2", "虚构安达", ""},
			{"K2[虚构真船]", "K2", "虚构真船", ""},
			{"C3[虚构水濑]", "C3", "虚构水濑", ""},
			{"W3[虚构手冢]", "W3", "虚构手冢", ""},
			{"U19[虚构木村]", "U19", "虚构木村", ""},
			{"G13[虚构斋藤]", "G13", "虚构斋藤", ""},
			{"R-15[虚构伏见]", "R-15", "虚构伏见", ""},
			{"AKB49[虚构宫岛]", "AKB49", "虚构宫岛", ""},
			{"Area88[虚构新谷]", "Area88", "虚构新谷", ""},
			{"91Days[虚构作者]", "91Days", "虚构作者", ""},
			{"3x3 EYES[虚构高田]", "3x3 EYES", "虚构高田", ""},
			{"X[CLAMP]", "X", "CLAMP", ""},
			{"X[CLAMP][角川][18未]", "X", "CLAMP", "角川"},
			{"X[虚构五十岚大介]", "X", "虚构五十岚大介", ""},
			{"X[虚构五十岚大介][角川]", "X", "虚构五十岚大介", "角川"},
			{"X[あずまきよひこ]", "X", "あずまきよひこ", ""},
			{"07-GHOST[虚构雨宫]", "07-GHOST", "虚构雨宫", ""},
			{"009-1[虚构石森][角川]", "009-1", "虚构石森", "角川"},
			{"[009-1][虚构石森]", "009-1", "虚构石森", ""},
			{"009-1 Vol.01", "009-1", "", ""},
			{"01.5[虚构作者]", "01.5", "虚构作者", ""},
			{"1984[虚构乔治][角川]", "1984", "虚构乔治", "角川"},
		} {
			got := ParseSeriesName(tc.raw)
			if len(got.Candidates) == 0 || got.Candidates[0] != tc.wantTitle {
				t.Errorf("ParseSeriesName(%q).Candidates = %v, want first %q", tc.raw, got.Candidates, tc.wantTitle)
			}
			if tc.wantAuthor != "" && !slices.Contains(got.Authors, tc.wantAuthor) {
				t.Errorf("ParseSeriesName(%q).Authors = %v, want %q", tc.raw, got.Authors, tc.wantAuthor)
			}
			if tc.wantPub != "" && got.Publisher != tc.wantPub {
				t.Errorf("ParseSeriesName(%q).Publisher = %q, want %q", tc.raw, got.Publisher, tc.wantPub)
			}
		}

		// Ascending volume range [01-05] must remain noise and never be mistaken for a descending code title.
		for _, tok := range []string{"009-1", "009-01", "09-1"} {
			if !isDescendingHyphenCodeTitle(tok) {
				t.Errorf("isDescendingHyphenCodeTitle(%q) = false, want true", tok)
			}
		}
		for _, tok := range []string{"01-05", "01-01", "009-1完", "009 - 1", "09-01", "9-1", "Vol.09-1"} {
			if isDescendingHyphenCodeTitle(tok) {
				t.Errorf("isDescendingHyphenCodeTitle(%q) = true, want false", tok)
			}
		}
		volRange := ParseSeriesName("[01-05][虚构星海]")
		if len(volRange.Candidates) == 0 || volRange.Candidates[0] != "虚构星海" || slices.Contains(volRange.Candidates, "01-05") {
			t.Errorf("ascending volume range [01-05] leaked into Candidates: %+v", volRange)
		}
	})

	t.Run("trimStrayEdgeSquareBrackets covers fullwidth square brackets", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"［角川］", "角川"},
			{"［虚构星海", "虚构星海"},
			{"虚构星海］", "虚构星海"},
			{"］虚构星海［", "虚构星海"},
			{"［虚构星海]", "虚构星海"},
			{"[虚构星海］", "虚构星海"},
			{"Fate/stay night ［Heaven's Feel］", "Fate/stay night ［Heaven's Feel］"},
			{"［Fate/stay night ［Heaven's Feel］］", "Fate/stay night ［Heaven's Feel］"},
			{"［］", ""},
		} {
			if got := trimStrayEdgeSquareBrackets(tc.in); got != tc.want {
				t.Errorf("trimStrayEdgeSquareBrackets(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("P1-4a rejects in-bracket alias, trailing standalone IP paren, and non-author parens", func(t *testing.T) {
		// Parenthesized alias INSIDE square brackets must stay in Candidates and NEVER enter Authors.
		pAlias := ParseSeriesName("[虚构海贼 (虚构航海)][东立]")
		if !slices.Contains(pAlias.Candidates, "虚构海贼") || !slices.Contains(pAlias.Candidates, "虚构航海") {
			t.Fatalf("in-bracket alias candidates = %v", pAlias.Candidates)
		}
		if slices.Contains(pAlias.Authors, "虚构航海") {
			t.Fatalf("in-bracket alias 虚构航海 leaked into Authors: %v", pAlias.Authors)
		}

		// Trailing standalone paren without following square bracket or catalog prefix must NEVER enter Authors.
		pParody := ParseSeriesName("[虚构短篇] (虚构原作IP)")
		if slices.Contains(pParody.Authors, "虚构原作IP") {
			t.Fatalf("trailing standalone parody paren leaked into Authors: %v", pParody.Authors)
		}
		if slices.Contains(pParody.Candidates, "虚构原作IP") {
			t.Fatalf("trailing standalone parody paren leaked into Candidates: %v", pParody.Candidates)
		}

		// Non-author parens (noise, publisher, edition, part/spinoff, numeric/year, event) must NEVER enter Authors.
		for _, nonAuthor := range []string{
			"第一部", "外传", "番外", "前传", "续篇", "完全版", "东立", "DL版", "2024", "C103", "轻小说", "原创",
		} {
			raw := "[虚构物语](" + nonAuthor + ")[Vol.01]"
			got := ParseSeriesName(raw)
			if slices.Contains(got.Authors, nonAuthor) {
				t.Errorf("non-author paren %q in %q leaked into Authors: %v", nonAuthor, raw, got.Authors)
			}
		}
	})
}

func TestMetamorphicScrapeArenaHardeningGuards(t *testing.T) {
	t.Run("M04 unbracketed Author - Title uses SoftAuthors and rejects mid-word Head A spans", func(t *testing.T) {
		p := ParseSeriesName("虚构星野 - 苍穹幻想曲")
		if !slices.Contains(p.Candidates, "苍穹幻想曲") {
			t.Fatalf("expected right-hand title in Candidates, got %v", p.Candidates)
		}
		if len(p.Authors) != 0 {
			t.Fatalf("expected hard Authors empty on ambiguous dash layout, got %v", p.Authors)
		}
		if !slices.Contains(p.SoftAuthors, "虚构星野") {
			t.Fatalf("expected left-hand creator in SoftAuthors, got %v", p.SoftAuthors)
		}
		if spanHasCleanWordBoundary("虚构作者 - STARLIGHT 苍穹之海", "STARL", false) {
			t.Fatalf("mid-word ASCII span STARL must be rejected")
		}
		if spanHasCleanWordBoundary("虚构作者 - 苍穹幻想曲", "苍穹", false) {
			t.Fatalf("mid-word CJK author span 苍穹 must be rejected")
		}
		if !spanHasCleanWordBoundary("TCA0255[苍穹幻想曲][虚构星野]", "苍穹幻想曲", true) {
			t.Fatalf("bracket-bounded title span must be accepted")
		}
		if !spanHasCleanWordBoundary("[苍穹幻想曲完]", "苍穹幻想曲", true) {
			t.Fatalf("title span followed by CJK status rune 完 must be accepted")
		}
	})

	t.Run("M14 underscore-delimited releases preserve full subtitle without bare stem hijack", func(t *testing.T) {
		p := ParseSeriesName("040_星际旅人_哀心回廊之章_虚构青木_v01-04")
		if !slices.Contains(p.Candidates, "星际旅人 哀心回廊之章") {
			t.Fatalf("expected space-joined prefix-minus-author candidate, got %v", p.Candidates)
		}
		if slices.Contains(p.Candidates, "星际旅人") {
			t.Fatalf("bare first underscore stem must NOT be emitted on multi-underscore title, got %v", p.Candidates)
		}
		if !slices.Contains(p.SoftAuthors, "虚构青木") {
			t.Fatalf("expected trailing author in SoftAuthors, got %v", p.SoftAuthors)
		}

		pTwoLatin := ParseSeriesName("045_虚构星海_Alpha_Beta_v01-06")
		if !slices.Contains(pTwoLatin.Candidates, "虚构星海") || !slices.Contains(pTwoLatin.SoftAuthors, "Alpha Beta") {
			t.Fatalf("expected 2-word ASCII pen-name extraction, cands=%v softAuthors=%v", pTwoLatin.Candidates, pTwoLatin.SoftAuthors)
		}
	})

	t.Run("M16 Latin/Kana stem and long light-novel subtitle anti-hijack guards", func(t *testing.T) {
		for _, tc := range []struct {
			raw       string
			candTitle string
		}{
			{"[虚构作者] STARLIGHT! 暗影之章", "STARLIGHT!"},
			{"[虚构作者] Vividred Horizon 完结篇", "Vividred Horizon"},
			{"[虚构作者] ふぃくしょんてーる 失落的星海回廊", "ふぃくしょんてーる"},
			{"[虚构作者] 虚构反派千金擅自展开恋爱支线！？和毛茸茸的伙伴度过乡村慢活 完结篇 暗夜终章", "虚构反派千金擅自展开恋爱支线！？和毛茸茸的伙伴度过乡村慢活"},
		} {
			q := ParseSeriesName(tc.raw)
			subCtx := analyzeSubtitleQuery(q)
			cand := SubjectCandidate{ID: 999, NameCN: tc.candTitle, Name: tc.candTitle, Platform: PlatformComic, IsSeries: true}
			if !candidateIsSubtitleParentHijack(subCtx, cand) {
				t.Errorf("expected subtitle parent hijack=true for raw=%q vs cand=%q (subCtx=%+v)", tc.raw, tc.candTitle, subCtx)
			}
		}
		// Bilingual English + Chinese title without explicit arc suffix must NOT trigger false hijack.
		qBi := ParseSeriesName("Starlight Echo 甜蜜的季节")
		if candidateIsSubtitleParentHijack(analyzeSubtitleQuery(qBi), SubjectCandidate{ID: 998, NameCN: "Starlight Echo", Name: "Starlight Echo", Platform: PlatformComic, IsSeries: true}) {
			t.Fatalf("bilingual English + Chinese title must not false-trigger subtitle parent hijack")
		}
		// Bracketed underscore alias list ("[AliasA_AliasB_AliasC]") must still split each alias.
		qBr := ParseSeriesName("[虚构作者][虚构别名甲_虚构别名乙_虚构别名丙][东立]")
		if !slices.Contains(qBr.Candidates, "虚构别名甲") || !slices.Contains(qBr.Candidates, "虚构别名乙") {
			t.Fatalf("bracketed underscore alias list must preserve individual aliases, got %v", qBr.Candidates)
		}
		// Pipe-separated bilingual titles must split cleanly on "|" / "｜".
		qPipe := ParseSeriesName("虚构星海物语 | 虚构ほしうみ [虚构作者]")
		if !slices.Contains(qPipe.Candidates, "虚构星海物语") || !slices.Contains(qPipe.Candidates, "虚构ほしうみ") {
			t.Fatalf("pipe-separated bilingual title must emit both halves, got %v", qPipe.Candidates)
		}
		// Trailing region noise parens (e.g. （境外版）) must NOT trigger false parent-hijack.
		qRegion := ParseSeriesName("[虚构作者][虚构星月乐园 starpark（境外版）][Vol.01]")
		if candidateIsSubtitleParentHijack(analyzeSubtitleQuery(qRegion), SubjectCandidate{ID: 996, NameCN: "虚构星月乐园～starpark～", Name: "虚构星月乐园～starpark～", Platform: PlatformComic, IsSeries: true}) {
			t.Fatalf("trailing region paren （境外版） must not false-trigger subtitle parent hijack")
		}
	})

	t.Run("M17 strict convention OOD and M18 artbook/magazine OOD guards", func(t *testing.T) {
		taggedMain := SubjectCandidate{
			ID:       1001,
			NameCN:   "星际旅人 哀心回廊",
			Name:     "星际旅人 哀心回廊",
			Platform: PlatformComic,
			Tags:     []string{"官方同人", "科幻"},
		}
		if !HasExplicitConventionOODMarker("(C103) [星光工房 (虚构青木)] 星际旅人 哀心回廊") {
			t.Fatalf("expected C103 to trigger strict convention OOD marker")
		}
		if candidateLooksDoujinOrEvent(taggedMain, true) {
			t.Fatalf("loose user tag 官方同人 must NOT bypass strict convention OOD marker")
		}
		if !HasExplicitArtbookOrMagazineOODMarker("[虚构作者] STARLIGHT! 公式画集 Illustrations Artbook") {
			t.Fatalf("expected artbook OOD marker")
		}
		plainComic := SubjectCandidate{ID: 1002, NameCN: "STARLIGHT!", Name: "STARLIGHT!", Platform: PlatformComic}
		if candidateLooksArtbookOrMagazine(plainComic) {
			t.Fatalf("plain comic must NOT pass candidateLooksArtbookOrMagazine")
		}
		realArtbook := SubjectCandidate{ID: 1003, NameCN: "STARLIGHT! 官方画集", Name: "STARLIGHT! Illustrations", Platform: PlatformComic}
		if !candidateLooksArtbookOrMagazine(realArtbook) {
			t.Fatalf("real artbook entry must pass candidateLooksArtbookOrMagazine")
		}
	})
}
