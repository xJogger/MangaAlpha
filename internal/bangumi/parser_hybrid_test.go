package bangumi

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestParseSeriesHybridNilEngineIdenticalToBaseline(t *testing.T) {
	restore := SetDefaultMicroEngineForTest(nil)
	defer restore()

	cases := []struct {
		raw     string
		relPath string
	}{
		{"", ""},
		{"[灌篮高手][井上雄彦][东立][01-31完][Vol.moe]", "漫画/[灌篮高手][井上雄彦][东立][01-31完][Vol.moe]"},
		{"[尾田荣一郎][海贼王][东立][01-108未][bili]", ""},
		{"[死亡笔记][大场鸫×小畑健][东立][01-12完][DL版].cbz", ""},
		{"[乱马1/2][高桥留美子][青文][01-38完]", ""},
		{"2.5次元的诱惑 [桥本悠] Vol.01-18", ""},
		{"[某作品标题][某漫画家][恶之华]", ""},
		{"[作品甲+作品乙][作者丙]", ""},
		{"86 -不存在的战区- [安里朝都] [轻小说]", "轻小说/86 -不存在的战区-"},
		{"完全版", "漫画库/钢之炼金术师/完全版"},
		{"Comic快楽天 2024年05月号 [中国翻訳][DL版].zip", ""},
	}

	for _, tc := range cases {
		want := ParseSeriesWithPath(tc.raw, tc.relPath)
		gotNil := ParseSeriesHybridWithEngine(nil, tc.raw, tc.relPath)
		if !reflect.DeepEqual(gotNil, want) {
			t.Errorf("ParseSeriesHybridWithEngine(nil, %q, %q) != baseline:\ngot:  %+v\nwant: %+v",
				tc.raw, tc.relPath, gotNil, want)
		}
		gotDefault := ParseSeriesHybrid(tc.raw, tc.relPath)
		if !reflect.DeepEqual(gotDefault, want) {
			t.Errorf("ParseSeriesHybrid(%q, %q) with nil default != baseline:\ngot:  %+v\nwant: %+v",
				tc.raw, tc.relPath, gotDefault, want)
		}
	}
}

func TestParseSeriesHybridMergesMicroSpansWithZeroRegression(t *testing.T) {
	t.Run("author-first bracket prioritizes micro title while keeping base union", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "海贼王" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "OnePiece" {
			runeTags[r] = MicroTagBAlt
		}
		for _, r := range "尾田荣一郎" {
			runeTags[r] = MicroTagBAuthor
		}
		for _, r := range "集英社" {
			runeTags[r] = MicroTagPubCircle
		}
		for _, r := range "爱藏版" {
			runeTags[r] = MicroTagEditionVolMedia
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		raw := "[尾田荣一郎][海贼王][OnePiece][集英社][爱藏版][01-108未]"
		base := ParseSeriesWithPath(raw, "")
		got := ParseSeriesHybridWithEngine(eng, raw, "")

		if len(got.Candidates) == 0 || got.Candidates[0] != "海贼王" {
			t.Fatalf("expected micro title '海贼王' prioritized first, got %v", got.Candidates)
		}
		if !slices.Contains(got.Candidates, "OnePiece") {
			t.Errorf("expected alt title 'OnePiece' merged into Candidates: %v", got.Candidates)
		}
		for _, baseCand := range base.Candidates {
			if !slices.Contains(got.Candidates, baseCand) {
				t.Errorf("missing baseline candidate %q in hybrid union %v", baseCand, got.Candidates)
			}
		}
		if !slices.Contains(got.Authors, "尾田荣一郎") {
			t.Errorf("expected author '尾田荣一郎' in %v", got.Authors)
		}
		if got.Publisher != "集英社" {
			t.Errorf("Publisher = %q, want 集英社", got.Publisher)
		}
		if !slices.Contains(got.EditionHints, "爱藏版") {
			t.Errorf("EditionHints = %v, want to include 爱藏版", got.EditionHints)
		}
	})

	t.Run("co-author splitting and publisher backfill", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "死亡笔记" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "大场鸫×小畑健" {
			runeTags[r] = MicroTagBAuthor
		}
		for _, r := range "星尘社" {
			runeTags[r] = MicroTagPubCircle
		}
		for _, r := range "完全版" {
			runeTags[r] = MicroTagEditionVolMedia
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		raw := "[死亡笔记][大场鸫×小畑健][星尘社][完全版].cbz"
		got := ParseSeriesHybridWithEngine(eng, raw, "")
		if !slices.Contains(got.Candidates, "死亡笔记") {
			t.Errorf("Candidates = %v, want 死亡笔记", got.Candidates)
		}
		if !slices.Contains(got.Authors, "大场鸫") || !slices.Contains(got.Authors, "小畑健") {
			t.Errorf("co-authors not split properly: %v", got.Authors)
		}
		if got.Publisher != "星尘社" {
			t.Errorf("Publisher backfill = %q, want 星尘社", got.Publisher)
		}
		if !slices.Contains(got.EditionHints, "完全版") {
			t.Errorf("EditionHints = %v, want 完全版", got.EditionHints)
		}
	})

	t.Run("role-prefixed co-author span split", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "一拳超人" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "原作:ONE、作画:村田雄介" {
			runeTags[r] = MicroTagBAuthor
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		got := ParseSeriesHybridWithEngine(eng, "[一拳超人][原作:ONE、作画:村田雄介]", "")
		if !slices.Contains(got.Authors, "ONE") || !slices.Contains(got.Authors, "村田雄介") {
			t.Errorf("role-prefixed co-authors = %v, want ONE and 村田雄介", got.Authors)
		}
	})

	t.Run("generic subfolder preserves suffix and parses resolved parent", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "真实书名" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "作者甲" {
			runeTags[r] = MicroTagBAuthor
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		got := ParseSeriesHybridWithEngine(eng, "完全版", "轻小说/[作者甲][真实书名]/完全版")
		if got.SubfolderSuffix != "完全版" {
			t.Errorf("SubfolderSuffix = %q, want 完全版", got.SubfolderSuffix)
		}
		if !got.IsNovelHint {
			t.Errorf("IsNovelHint = false, want true")
		}
		if len(got.Candidates) == 0 || got.Candidates[0] != "真实书名" {
			t.Errorf("Candidates = %v, want first '真实书名'", got.Candidates)
		}
		if !slices.Contains(got.Authors, "作者甲") {
			t.Errorf("Authors = %v, want 作者甲", got.Authors)
		}
	})

	t.Run("compound title guard is never weakened", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "作品甲" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "作者丙" {
			runeTags[r] = MicroTagBAuthor
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		raw := "[作品甲+作品乙][作者丙]"
		base := ParseSeriesWithPath(raw, "")
		if len(base.compoundTitles) == 0 {
			t.Fatalf("expected baseline compoundTitles to be populated")
		}
		got := ParseSeriesHybridWithEngine(eng, raw, "")
		if len(got.compoundTitles) != len(base.compoundTitles) {
			t.Fatalf("compoundTitles altered: got %+v want %+v", got.compoundTitles, base.compoundTitles)
		}
		if slices.Contains(got.Candidates, "作品甲") {
			t.Fatalf("compound title component '作品甲' leaked into Candidates: %v", got.Candidates)
		}
	})

	t.Run("long >192-rune magazine filename retains untruncated issue", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "快楽天测试杂志" {
			runeTags[r] = MicroTagBTitle
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)

		raw := "[社团] 快楽天测试杂志 " + strings.Repeat("填充", 100) + " 2024年05月号 [DL版].cbz"
		got := ParseSeriesHybridWithEngine(eng, raw, "")
		if _, ok := ExtractMagazineIssue(StripArchiveExt(raw)); !ok {
			t.Fatalf("fixture should contain valid magazine issue")
		}
		foundIssue := false
		for _, c := range got.Candidates {
			if iss, ok := ExtractMagazineIssue(c); ok && iss.Year == 2024 && iss.Month == 5 {
				foundIssue = true
				break
			}
		}
		if !foundIssue {
			t.Fatalf("magazine issue 2024-05 lost from hybrid candidates: %v", got.Candidates)
		}
	})

	t.Run("SetDefaultMicroEngineForTest wires into ParseSeriesHybrid", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "幽游白书" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "富坚义博" {
			runeTags[r] = MicroTagBAuthor
		}
		eng := buildDeterministicTaggingMASM(t, 64, runeTags)
		defer SetDefaultMicroEngineForTest(eng)()

		got := ParseSeriesHybrid("[富坚义博][幽游白书]", "")
		if len(got.Candidates) == 0 || got.Candidates[0] != "幽游白书" {
			t.Fatalf("ParseSeriesHybrid did not use default micro engine: %v", got.Candidates)
		}
	})
}

func TestParseSeriesHybridRealWorldBoundaryGuards(t *testing.T) {
	t.Run("repack credit bracket with ampersand does not poison compoundTitles", func(t *testing.T) {
		got := ParseSeriesHybrid("[灌篮高手 全彩][井上雄彦][31卷全][东立][自购&汉化&双页8K版 by 示例压制组]", "")
		if len(got.compoundTitles) != 0 {
			t.Fatalf("repack credit bracket leaked into compoundTitles: %+v", got.compoundTitles)
		}
		if !slices.Contains(got.Candidates, "灌篮高手") {
			t.Fatalf("expected clean title 灌篮高手 in Candidates, got %v", got.Candidates)
		}
	})

	t.Run("post-publisher ambiguous scanlator bracket is never promoted to title candidate", func(t *testing.T) {
		got := ParseSeriesHybrid("[示例漫画家][示例冒险物语][东贩][恶之华][1-5完]", "")
		for _, c := range got.Candidates {
			if NormalizeMatchKey(c) == NormalizeMatchKey("恶之华") {
				t.Fatalf("post-publisher scanlator 恶之华 leaked into Candidates: %v", got.Candidates)
			}
		}
		if !slices.Contains(got.Candidates, "示例冒险物语") {
			t.Fatalf("expected 示例冒险物语 in Candidates, got %v", got.Candidates)
		}
	})

	t.Run("numeric plus-symbol title is preserved by hybrid parser", func(t *testing.T) {
		got := ParseSeriesHybrid("[2001+5][星野之宣][长鸿][1完]", "")
		if !slices.Contains(got.Candidates, "2001+5") {
			t.Fatalf("expected 2001+5 in Candidates, got %v", got.Candidates)
		}
	})

	t.Run("fraction title 乱马1/2 stays intact across hybrid parser and alias split", func(t *testing.T) {
		got := ParseSeriesHybrid("[乱马1/2][高桥留美子][青文][01-38完]", "")
		if !slices.Contains(got.Candidates, "乱马1/2") {
			t.Fatalf("expected 乱马1/2 in Candidates, got %v", got.Candidates)
		}
		parts := SplitSafeAliases("乱马1/2 / 乱马二分之一")
		if !slices.Contains(parts, "乱马1/2") {
			t.Fatalf("SplitSafeAliases fractured 乱马1/2: %v", parts)
		}
	})

	t.Run("over-192-rune long filename never promotes truncated window fragment to Candidates[0]", func(t *testing.T) {
		longTitle := "星海边境冒险录" + strings.Repeat("传说篇章纪行", 30) // > 190 runes
		raw := "[作者甲][" + longTitle + "][东立][01-05完]"
		if len([]rune(raw)) <= masmWindowMax {
			t.Fatalf("fixture must exceed %d runes, got %d", masmWindowMax, len([]rune(raw)))
		}
		base := ParseSeriesWithPath(raw, "")
		got := ParseSeriesHybrid(raw, "")
		if len(got.Candidates) < len(base.Candidates) {
			t.Fatalf("expected hybrid candidates >= base candidates")
		}
		if !slices.Equal(got.Candidates[:len(base.Candidates)], base.Candidates) {
			t.Fatalf("windowed micro fragment displaced baseline Candidates prefix:\ngot:  %v\nbase: %v",
				got.Candidates[:len(base.Candidates)], base.Candidates)
		}
		if !slices.Contains(got.Candidates[:len(base.Candidates)], longTitle) {
			t.Fatalf("expected full untruncated title in leading baseline candidates: %v", got.Candidates)
		}
	})
}

func TestHeadACrossBracketGuardsAndNoiseSingleRuneFragments(t *testing.T) {
	t.Run("hasUnbalancedOrCrossingBrackets unit matrix", func(t *testing.T) {
		blocked := []string{
			"虚构星海][虚构青木",
			"[虚构星海][虚构青木]",
			"[虚构星海] [虚构青木]",
			"【虚构星海】[虚构青木]",
			"[虚构星海]【虚构青木】",
			"【虚构星海】【虚构青木】",
			"虚构风铃](虚构白石",
			"[虚构风铃](虚构白石)",
			"【虚构风铃】（虚构白石）",
			"(虚构白石)[Vol.01]",
			"(虚构白石) [角川]",
			"（虚构白石） 【角川】",
			"(C103)(同人志)",
			"(C103) (同人志)",
			"（C103）（同人志）",
			"虚构风铃, [虚构青木",
			"虚构星海]、[虚构青木",
			"虚构星海]中间[虚构青木",
			"TCA0255[虚构星海",
			"虚构星海]",
			"[虚构星海】",
			"虚构风铃 (虚构白石",
			"虚构白石)",
		}
		for _, s := range blocked {
			if !hasUnbalancedOrCrossingBrackets(s) {
				t.Errorf("hasUnbalancedOrCrossingBrackets(%q) = false, want true", s)
			}
		}

		allowed := []string{
			"Fate/stay night [Heaven's Feel]",
			"[前篇] 苍穹物语",
			"苍穹物语 (前篇)",
			"虚构星海",
			"[星光社 (青空)]",
		}
		for _, s := range allowed {
			if hasUnbalancedOrCrossingBrackets(s) {
				t.Errorf("hasUnbalancedOrCrossingBrackets(%q) = true, want false", s)
			}
		}
	})

	t.Run("synthetic Head A dirty cross-bracket Titles, AltTitles, and Authors are 100% blocked while Fate/stay night [Heaven's Feel] survives", func(t *testing.T) {
		// 1. Force Head A to tag crossing title "虚构星海][虚构青木" and crossing author "虚构青木][东立"
		//    plus single-rune noise fragment "末" from [Vol.01末].
		runeTags := map[rune]int{}
		for _, r := range "虚构星海][虚构青木" {
			runeTags[r] = MicroTagBTitle
		}
		for _, r := range "末" {
			runeTags[r] = MicroTagBAlt
		}
		engDirtyTitle := buildDeterministicTaggingMASM(t, 64, runeTags)

		raw := "TCA0255[虚构星海][虚构青木][Vol.01末][东立]"
		got := ParseSeriesHybridWithEngine(engDirtyTitle, raw, "")
		for _, c := range got.Candidates {
			if strings.ContainsAny(c, "[]【】") || c == "末" {
				t.Fatalf("dirty cross-bracket or single-rune noise title leaked into Candidates: %v", got.Candidates)
			}
		}
		if len(got.Candidates) == 0 || got.Candidates[0] != "虚构星海" {
			t.Fatalf("expected clean primary candidate 虚构星海, got %v", got.Candidates)
		}

		// 2. Force Head A to emit dirty cross-bracket Author span "虚构白石)[Vol.01]" and "虚构风铃](虚构白石".
		authorTags := map[rune]int{}
		for _, r := range "虚构风铃](虚构白石" {
			authorTags[r] = MicroTagBAuthor
		}
		engDirtyAuthor := buildDeterministicTaggingMASM(t, 64, authorTags)
		rawParen := "CNA0137[虚构风铃](虚构白石)[Vol.01][角川]"
		gotParen := ParseSeriesHybridWithEngine(engDirtyAuthor, rawParen, "")
		for _, a := range gotParen.Authors {
			if strings.ContainsAny(a, "[]【】()") {
				t.Fatalf("dirty cross-bracket author leaked into Authors: %v", gotParen.Authors)
			}
		}
		if !slices.Equal(gotParen.Authors, []string{"虚构白石"}) {
			t.Fatalf("expected clean P1-4a author [虚构白石], got %v", gotParen.Authors)
		}

		// 2b. Force Head A to emit balanced-looking crossing Author span "[虚构风铃](虚构白石)"
		//     which would otherwise lose "(虚构白石)" inside splitMicroAuthorSpan and leak "[虚构风铃]".
		balancedCrossAuthorTags := map[rune]int{}
		for _, r := range "[虚构风铃](虚构白石)" {
			balancedCrossAuthorTags[r] = MicroTagBAuthor
		}
		engBalancedCrossAuthor := buildDeterministicTaggingMASM(t, 64, balancedCrossAuthorTags)
		gotBalancedCross := ParseSeriesHybridWithEngine(engBalancedCrossAuthor, rawParen, "")
		if !slices.Equal(gotBalancedCross.Authors, []string{"虚构白石"}) {
			t.Fatalf("crossing author span [虚构风铃](虚构白石) leaked into Authors: %v", gotBalancedCross.Authors)
		}

		// 2c. Force Head A to emit paren-space/paren-paren crossing spans and unbalanced
		//     comma/ideographic-comma author spans, plus closed bracketed publishers "[角川]" / "［角川］":
		//     all must be 100% blocked before/during Author merging without leaking into Authors.
		for _, tc := range []struct {
			name      string
			dirtySpan string
			rawInput  string
		}{
			{"paren-space-square", "(虚构白石) [角川]", "「标题甲」 (虚构白石) [角川]"},
			{"paren-paren", "(C103)(同人志)", "「标题甲」 (C103)(同人志)"},
			{"unbalanced-comma-open", "虚构风铃, [虚构青木", "「标题甲」 虚构风铃, [虚构青木"},
			{"unbalanced-ideographic-comma", "虚构星海]、[虚构青木", "「标题甲」 虚构星海]、[虚构青木"},
		} {
			tags := map[rune]int{}
			for _, r := range tc.dirtySpan {
				tags[r] = MicroTagBAuthor
			}
			eng := buildDeterministicTaggingMASM(t, 64, tags)

			// Direct ParseFilename check: verify Head A actually tagged the dirty span as Author,
			// and ParseFilename dropped it BEFORE splitMicroAuthorSpan could peel off clean tokens.
			pf := eng.ParseFilename(tc.dirtySpan)
			if len(pf.Tags) == 0 || (pf.Tags[0] != MicroTagBAuthor && pf.Tags[0] != MicroTagIAuthor) {
				t.Fatalf("[%s] synthetic engine did not emit Author tag for %q: tags=%v", tc.name, tc.dirtySpan, pf.Tags)
			}
			if len(pf.Authors) != 0 {
				t.Fatalf("[%s] ParseFilename(%q) leaked dirty authors: %v", tc.name, tc.dirtySpan, pf.Authors)
			}

			gotDirty := ParseSeriesHybridWithEngine(eng, tc.rawInput, "")
			if len(gotDirty.Authors) != 0 {
				t.Fatalf("[%s] ParseSeriesHybridWithEngine(%q) leaked dirty authors: %v", tc.name, tc.rawInput, gotDirty.Authors)
			}
		}

		for _, pubSpan := range []string{"[角川]", "［角川］", "【东立】"} {
			pubTags := map[rune]int{}
			for _, r := range pubSpan {
				pubTags[r] = MicroTagBAuthor
			}
			engPub := buildDeterministicTaggingMASM(t, 64, pubTags)
			rawPub := "「标题甲」 " + pubSpan
			gotPub := ParseSeriesHybridWithEngine(engPub, rawPub, "")
			if len(gotPub.Authors) != 0 {
				t.Fatalf("closed bracket publisher %q leaked into Authors: %v", pubSpan, gotPub.Authors)
			}
		}

		// 3. Single-rune noise fragments from [Vol.01末] ("末") and [Vol.01-Vol.02鴿] ("鴿") are blocked
		//    unless they also appear on the non-noise surface.
		if !IsNoiseBracketFragment("[虚构星海][虚构青木][Vol.01末][东立]", "末") {
			t.Fatal("expected single-rune noise fragment 末 from [Vol.01末] to be blocked")
		}
		if !IsNoiseBracketFragment("[虚构星海][虚构青木][Vol.01-Vol.02鴿][东立]", "鴿") {
			t.Fatal("expected single-rune noise fragment 鴿 from [Vol.01-Vol.02鴿] to be blocked")
		}
		if IsNoiseBracketFragment("[末][Vol.01末]", "末") {
			t.Fatal("expected real single-rune title 末 appearing outside noise brackets to be preserved")
		}

		// 4. Valid balanced embedded-bracket title "Fate/stay night [Heaven's Feel]" survives intact!
		fateTags := map[rune]int{}
		for _, r := range "Fate/stay night [Heaven's Feel]" {
			fateTags[r] = MicroTagBTitle
		}
		engFate := buildDeterministicTaggingMASM(t, 64, fateTags)
		gotFate := ParseSeriesHybridWithEngine(engFate, "Fate/stay night [Heaven's Feel] (虚构作者) [角川]", "")
		if !slices.Contains(gotFate.Candidates, "Fate/stay night [Heaven's Feel]") {
			t.Fatalf("valid embedded-bracket title Fate/stay night [Heaven's Feel] lost: %v", gotFate.Candidates)
		}
	})

	t.Run("real embedded DefaultMicroEngine end-to-end CP-3 matrix", func(t *testing.T) {
		eng := DefaultMicroEngine()
		if eng == nil {
			t.Fatal("expected embedded DefaultMicroEngine to be non-nil")
		}

		// Positive cases with real Head A
		p1 := ParseSeriesHybridWithEngine(eng, "TCA0255[虚构星海][虚构青木][Vol.01末][东立]", "")
		if !slices.Contains(p1.Candidates, "虚构星海") || !slices.Contains(p1.Authors, "虚构青木") {
			t.Fatalf("real hybrid TCA0255 failed: %+v", p1)
		}
		for _, c := range p1.Candidates {
			if hasUnbalancedOrCrossingBrackets(c) || c == "末" || c == "TCA0255" {
				t.Fatalf("real hybrid TCA0255 dirty candidate %q in %v", c, p1.Candidates)
			}
		}
		for _, a := range p1.Authors {
			if hasUnbalancedOrCrossingBrackets(a) || a == "末" || a == "TCA0255" {
				t.Fatalf("real hybrid TCA0255 dirty author %q in %v", a, p1.Authors)
			}
		}

		p2 := ParseSeriesHybridWithEngine(eng, "CNA0137[虚构风铃](虚构白石)[Vol.01][角川]", "")
		if len(p2.Candidates) == 0 || p2.Candidates[0] != "虚构风铃" || !slices.Contains(p2.Authors, "虚构白石") {
			t.Fatalf("real hybrid CNA0137 failed: %+v", p2)
		}
		for _, c := range p2.Candidates {
			if hasUnbalancedOrCrossingBrackets(c) {
				t.Fatalf("real hybrid CNA0137 dirty candidate %q in %v", c, p2.Candidates)
			}
		}
		for _, a := range p2.Authors {
			if hasUnbalancedOrCrossingBrackets(a) || a == "CNA0137" {
				t.Fatalf("real hybrid CNA0137 dirty author %q in %v", a, p2.Authors)
			}
		}

		p3 := ParseSeriesHybridWithEngine(eng, "[虚构物语](虚构作者)[Vol.01]", "")
		if len(p3.Candidates) == 0 || p3.Candidates[0] != "虚构物语" || !slices.Contains(p3.Authors, "虚构作者") {
			t.Fatalf("real hybrid [虚构物语](虚构作者)[Vol.01] failed: %+v", p3)
		}

		// Anti-examples with real Head A
		for _, tc := range []struct {
			raw        string
			wantTitle  string
			wantAuthor string
		}{
			{"AKB0048[虚构森田][角川]", "AKB0048", "虚构森田"},
			{"GTO[虚构藤田]", "GTO", "虚构藤田"},
			{"20世纪少年[虚构浦泽]", "20世纪少年", "虚构浦泽"},
			{"86[虚构安里]", "86", "虚构安里"},
			{"3x3 EYES[虚构高田]", "3x3 EYES", "虚构高田"},
			{"X[CLAMP]", "X", "CLAMP"},
			{"X[虚构五十岚大介]", "X", "虚构五十岚大介"},
			{"X[あずまきよひこ]", "X", "あずまきよひこ"},
			{"AKB0048[虚构美树子][角川]", "AKB0048", "虚构美树子"},
			{"07-GHOST[虚构雨宫]", "07-GHOST", "虚构雨宫"},
			{"009-1[虚构石森][角川]", "009-1", "虚构石森"},
			{"[009-1][虚构石森]", "009-1", "虚构石森"},
			{"009-1 Vol.01", "009-1", ""},
			{"01.5[虚构作者]", "01.5", "虚构作者"},
		} {
			got := ParseSeriesHybridWithEngine(eng, tc.raw, "")
			if !slices.Contains(got.Candidates, tc.wantTitle) {
				t.Errorf("real hybrid(%q) lost title %q: candidates=%v", tc.raw, tc.wantTitle, got.Candidates)
			}
			if tc.wantAuthor != "" && !slices.Contains(got.Authors, tc.wantAuthor) {
				t.Errorf("real hybrid(%q) lost author %q: authors=%v", tc.raw, tc.wantAuthor, got.Authors)
			}
			for _, c := range got.Candidates {
				if hasUnbalancedOrCrossingBrackets(c) {
					t.Errorf("real hybrid(%q) dirty candidate %q in %v", tc.raw, c, got.Candidates)
				}
			}
			for _, a := range got.Authors {
				if hasUnbalancedOrCrossingBrackets(a) {
					t.Errorf("real hybrid(%q) dirty author %q in %v", tc.raw, a, got.Authors)
				}
			}
		}

		pAlias := ParseSeriesHybridWithEngine(eng, "[虚构海贼 (虚构航海)][东立]", "")
		if slices.Contains(pAlias.Authors, "虚构航海") {
			t.Fatalf("real hybrid in-bracket alias leaked into Authors: %+v", pAlias)
		}
		pParody := ParseSeriesHybridWithEngine(eng, "[虚构短篇] (虚构原作IP)", "")
		if slices.Contains(pParody.Authors, "虚构原作IP") {
			t.Fatalf("real hybrid trailing standalone paren leaked into Authors: %+v", pParody)
		}
		pBilingual := ParseSeriesHybridWithEngine(eng, "Starlight | 星光", "")
		if len(pBilingual.Authors) != 0 {
			t.Fatalf("real hybrid bare bilingual pipe title leaked half into Authors: %+v", pBilingual)
		}

		// End-to-end EvaluateOfflineMatch with real embedded DefaultMicroEngine:
		// verifies high-confidence matching for catalog prefixes, adjacent paren authors,
		// anti-examples, and zero false authorConflict from in-bracket aliases / trailing IP parens.
		for _, tc := range []struct {
			raw    string
			cand   SubjectCandidate
			minCnf float64
		}{
			{
				raw: "TCA0255[虚构星海][虚构青木][Vol.01末][东立]",
				cand: SubjectCandidate{
					ID: 95001, Platform: PlatformComic, IsSeries: true,
					Name: "虚构星海", NameCN: "虚构星海", Publisher: "东立",
					Authors: []database.Author{{Name: "虚构青木"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "CNA0137[虚构风铃](虚构白石)[Vol.01][角川]",
				cand: SubjectCandidate{
					ID: 95002, Platform: PlatformComic, IsSeries: true,
					Name: "虚构风铃", NameCN: "虚构风铃", Publisher: "角川",
					Authors: []database.Author{{Name: "虚构白石"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "[虚构物语](虚构作者)[Vol.01]",
				cand: SubjectCandidate{
					ID: 95003, Platform: PlatformComic, IsSeries: true,
					Name: "虚构物语", NameCN: "虚构物语",
					Authors: []database.Author{{Name: "虚构作者"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "AKB0048[虚构森田][角川]",
				cand: SubjectCandidate{
					ID: 95004, Platform: PlatformComic, IsSeries: true,
					Name: "AKB0048", NameCN: "AKB0048", Publisher: "角川",
					Authors: []database.Author{{Name: "虚构森田"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "X[CLAMP]",
				cand: SubjectCandidate{
					ID: 95005, Platform: PlatformComic, IsSeries: true,
					Name: "X", NameCN: "X",
					Authors: []database.Author{{Name: "CLAMP"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "07-GHOST[虚构雨宫]",
				cand: SubjectCandidate{
					ID: 95006, Platform: PlatformComic, IsSeries: true,
					Name: "07-GHOST", NameCN: "07-GHOST",
					Authors: []database.Author{{Name: "虚构雨宫"}},
				},
				minCnf: 0.90,
			},
			{
				raw: "[虚构海贼 (虚构航海)][东立]",
				cand: SubjectCandidate{
					ID: 95007, Platform: PlatformComic, IsSeries: true,
					Name: "虚构海贼", NameCN: "虚构海贼", Publisher: "东立",
					Authors: []database.Author{{Name: "虚构原作者"}},
				},
				minCnf: AutoMatchMinConfidence,
			},
			{
				raw: "[虚构短篇] (虚构原作IP)",
				cand: SubjectCandidate{
					ID: 95008, Platform: PlatformComic, IsSeries: true,
					Name: "虚构短篇", NameCN: "虚构短篇",
					Authors: []database.Author{{Name: "虚构原作者"}},
				},
				minCnf: AutoMatchMinConfidence,
			},
		} {
			q := ParseSeriesHybridWithEngine(eng, tc.raw, "")
			out := EvaluateOfflineMatch(tc.raw, q, []SearchHit{{Candidate: tc.cand, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{}, nil, eng)
			if out.Decision != MatchDecisionMatched || out.Metadata.SubjectID != tc.cand.ID || out.BestConfidence < tc.minCnf {
				t.Errorf("EvaluateOfflineMatch(%q) = decision=%s id=%d conf=%.3f, want matched id=%d conf>=%.2f (q=%+v)",
					tc.raw, out.Decision, out.Metadata.SubjectID, out.BestConfidence, tc.cand.ID, tc.minCnf, q)
			}
		}
	})
}

func TestHeadARoadmap15TightBracketDirectNeuralMatrix(t *testing.T) {
	t.Parallel()
	eng := DefaultMicroEngine()
	if eng == nil || eng.Version() != masmVersionV2 {
		t.Fatalf("expected embedded MASM v2 engine")
	}
	cases := []struct {
		raw        string
		wantTitle  string
		wantAuthor string
		forbidAuth string
	}{
		{raw: "TCA0255[虚构星海][虚构青木][Vol.01末][东立]", wantTitle: "虚构星海", wantAuthor: "虚构青木"},
		{raw: "CNA0137[虚构风铃](虚构白石)[Vol.01][角川]", wantTitle: "虚构风铃", wantAuthor: "虚构白石"},
		{raw: "[虚构物语](虚构作者)[Vol.01]", wantTitle: "虚构物语", wantAuthor: "虚构作者"},
		{raw: "GTO[虚构藤田]", wantTitle: "GTO", wantAuthor: "虚构藤田"},
		{raw: "AKB0048[虚构森田][角川]", wantTitle: "AKB0048", wantAuthor: "虚构森田"},
		{raw: "[虚构青木]星海幻想 第01卷", wantTitle: "星海幻想", wantAuthor: "虚构青木"},
		{raw: "TCA0255[虚构青木]星海幻想", wantTitle: "星海幻想", wantAuthor: "虚构青木"},
		{raw: "【星光社(虚构白石)】苍穹彼端", wantTitle: "苍穹彼端", wantAuthor: "虚构白石"},
		{raw: "[星光社 (虚构白石)]苍穹彼端 [中国翻訳]", wantTitle: "苍穹彼端", wantAuthor: "虚构白石"},
		{raw: "[虚构短篇] (虚构原作IP)", wantTitle: "虚构短篇", forbidAuth: "虚构原作IP"},
		{raw: "[虚构车田][星辰斗士 冥界神话][16卷+142-223话完]", wantTitle: "星辰斗士 冥界神话", wantAuthor: "虚构车田"},
	}
	for _, tc := range cases {
		got := eng.ParseFilename(tc.raw)
		if !slices.Contains(got.Titles, tc.wantTitle) {
			t.Errorf("HeadA(%q) titles=%v, want %q", tc.raw, got.Titles, tc.wantTitle)
		}
		if tc.wantAuthor != "" && !slices.Contains(got.Authors, tc.wantAuthor) {
			t.Errorf("HeadA(%q) authors=%v, want %q", tc.raw, got.Authors, tc.wantAuthor)
		}
		if tc.forbidAuth != "" && slices.Contains(got.Authors, tc.forbidAuth) {
			t.Errorf("HeadA(%q) leaked forbidden author %q: authors=%v", tc.raw, tc.forbidAuth, got.Authors)
		}
	}
}
