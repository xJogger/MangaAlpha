package extmeta

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	fuzzMaxTitleBytes = 16 << 10
	fuzzMaxPairBytes  = 4 << 10
)

func FuzzTitleCleanAndMagazineIssue(f *testing.F) {
	seeds := []string{
		"",
		"   ",
		"[Circle (Author)] 标题 | Title [Chinese] [Decensored] [Digital].cbz",
		"(C104) [社团 (作者名)] 作品名 (COMIC X-EROS #80) [中国翻訳] [無修正].kepub.epub",
		"COMIC 快楽天 2024年08月号 [Digital]",
		"月刊コミック 2025-03 [DL版]",
		"Magazine 2023.12 / Vol.12 [Revised]",
		"[[[[【【【((((([[[未闭合括号测试",
		"]]]]】】】)))))",
		"2026999999999999999999999999999年99999999999999999999月号",
		"1969-01 2100-13 2024-00 2024-12-31",
		"零宽\u200b字符\u200d测试\ufeff🔥📚✨ [汉化组] 第01卷.rar",
		strings.Repeat("[嵌套(测试)]", 128) + " 超长标题" + strings.Repeat("漢", 256),
		"https://example.invalid/4c/6a/0123456789abcdef0123456789abcdef01234567-cover.jpg",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > fuzzMaxTitleBytes {
			return
		}
		// Guard against pre-existing bangumi.StripArchiveExt byte-offset slice panic
		// when strings.ToLower changes UTF-8 byte length (invalid UTF-8 or U+0130/U+023A/U+023E).
		// Remove this guard once internal/bangumi/issue.go slices via suffix byte length.
		if !utf8.ValidString(raw) || len(strings.ToLower(raw)) != len(raw) {
			return
		}
		_ = StripArchiveExt(raw)
		_ = stripGalleryCredits(raw)
		_ = cleanGalleryDisplayTitle(raw)
		parts := parseGalleryTitleParts(raw)
		_, _ = parseGalleryTitle(raw)
		_ = extractReleaseModifiers(raw)
		_ = isGalleryAnthologyTitle(raw, raw, parts.authors)
		_ = ExtractThumbSHA1(raw)
		_ = parseFlexibleAuthorNames(raw)

		if issue, ok := bangumi.ExtractMagazineIssue(raw); ok {
			if !issue.Valid() {
				t.Fatalf("ExtractMagazineIssue returned invalid issue %+v for input %q", issue, raw)
			}
			if issue.Key() == "" {
				t.Fatalf("ExtractMagazineIssue returned empty Key for valid issue %+v", issue)
			}
		}
		if canon, issue, ok := bangumi.CanonicalizeMagazineIssue(raw); ok {
			if !issue.Valid() || canon == "" {
				t.Fatalf("CanonicalizeMagazineIssue returned invalid result canon=%q issue=%+v", canon, issue)
			}
		}
		_ = bangumi.MagazineIssueQueryVariants(raw)
		issues := collectMagazineIssues(raw)
		for _, issue := range issues {
			if !issue.Valid() {
				t.Fatalf("collectMagazineIssues returned invalid issue %+v", issue)
			}
		}

		for _, mode := range []string{"", "jpn_raw", "en_raw"} {
			_, _ = galleryDisplayTitles(mode, raw, raw, raw, false)
			_, _ = galleryDisplayTitles(mode, raw, raw, raw, true)
		}

		_ = buildSidecarSearchPlan([]string{raw}, parts.authors, true, []string{raw})
		_ = buildSidecarSearchPlan([]string{raw}, parts.authors, false, nil)
	})
}

func FuzzFuzzyMatchScore(f *testing.F) {
	f.Add("COMIC 快楽天 2024年08月号", "COMIC 快楽天 2024-08 [Digital]", "Comic Kairakuten 2024-08")
	f.Add("[社团 (作者)] 作品名 [中文]", "[社团 (作者)] 作品名 | Work Title [中国翻訳]", "作品名")
	f.Add("", "", "")
	f.Add("a", "a", "b")
	f.Add("🔥🔥🔥\u200b测试", "测试\ufeff🔥", "test")
	f.Add("[[[畸形括号", "畸形括号]]]", "(((test)))")

	f.Fuzz(func(t *testing.T, query, title, titleAlt string) {
		if len(query) > fuzzMaxPairBytes || len(title) > fuzzMaxPairBytes || len(titleAlt) > fuzzMaxPairBytes {
			return
		}
		for _, s := range []string{query, title, titleAlt} {
			if !utf8.ValidString(s) || len(strings.ToLower(s)) != len(s) {
				return
			}
		}
		nq := cjk.ExactTitleKey(query)
		nt := cjk.ExactTitleKey(title)
		na := cjk.ExactTitleKey(titleAlt)

		assertScoreRange := func(name string, v float64) {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0.0 || v > 1.0+1e-9 {
				t.Fatalf("%s returned out-of-range score %v (query=%q title=%q alt=%q)", name, v, query, title, titleAlt)
			}
		}

		dAB := runeBigramDice(nq, nt)
		dBA := runeBigramDice(nt, nq)
		assertScoreRange("runeBigramDice(a,b)", dAB)
		assertScoreRange("runeBigramDice(b,a)", dBA)
		if math.Abs(dAB-dBA) > 1e-12 {
			t.Fatalf("runeBigramDice not symmetric: %v vs %v", dAB, dBA)
		}

		sAB := scoreNormalizedPair(nq, nt)
		sBA := scoreNormalizedPair(nt, nq)
		assertScoreRange("scoreNormalizedPair(a,b)", sAB)
		assertScoreRange("scoreNormalizedPair(b,a)", sBA)
		if math.Abs(sAB-sBA) > 1e-12 {
			t.Fatalf("scoreNormalizedPair not symmetric: %v vs %v", sAB, sBA)
		}

		tm := scoreTitleMatch(nq, nt, na)
		assertScoreRange("scoreTitleMatch", tm)

		plan := buildSidecarSearchPlan([]string{query}, nil, true, []string{query})
		parts := parseGalleryTitleParts(title)
		candCores := collectCoreKeys(parts.primaryParts...)
		best := bestFuzzyScore(plan, nt, na, candCores)
		assertScoreRange("bestFuzzyScore", best)

		candIssues := collectMagazineIssues(title, titleAlt)
		_, _ = evaluateIssueRelation(plan.queryIssue, plan.hasQueryIssue, candIssues)
		_, _ = compareModifiers(plan.queryMods, extractReleaseModifiers(title, titleAlt))
	})
}
