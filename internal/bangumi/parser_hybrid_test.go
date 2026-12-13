package bangumi

import (
	"reflect"
	"slices"
	"strings"
	"testing"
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
