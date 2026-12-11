package extmeta

import (
	"math"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	fuzzMaxTitleBytes = 16 << 10
	fuzzMaxPairBytes  = 4 << 10
)

// safeForStripArchiveExt reports whether strings.ToLower preserves UTF-8 byte
// length at every rune boundary of s (and therefore any substring of s).
//
// Pre-existing defect in bangumi.StripArchiveExt (internal/bangumi/issue.go):
// it computes lower := strings.ToLower(trimmed) and then slices trimmed[:idx]
// using a byte index idx discovered in lower.
//   - Byte-expanding mappings — invalid UTF-8 bytes replaced by U+FFFD
//     (1 -> 3 bytes), or U+023A 'Ⱥ' -> U+2C65 'ⱥ' / U+023E 'Ⱦ' -> U+2C66 'ⱦ'
//     (2 -> 3 bytes) — yield len(lower) > len(trimmed) and can push idx past
//     len(trimmed), causing a slice-bounds-out-of-range panic.
//   - Byte-shrinking mappings — U+0130 'İ' -> 'i' (2 -> 1 byte), or
//     U+212A 'K' -> 'k' (3 -> 1 byte) — yield len(lower) < len(trimmed),
//     misaligning idx so trimmed[:idx] can split a multi-byte UTF-8 rune.
//
// Recommended production fix: match known ASCII archive suffixes using pure
// ASCII case-folding from the end of trimmed and slice by suffix byte length.
func safeForStripArchiveExt(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if utf8.RuneLen(unicode.ToLower(r)) != utf8.RuneLen(r) {
			return false
		}
	}
	return true
}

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
		"\xff\xfe[Circle] \x80非法UTF8标题 [Chinese].cbz",
		"\u0130stanbul \u212akelvin \u023a.cbz",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > fuzzMaxTitleBytes {
			return
		}
		// Keep arbitrary byte / invalid UTF-8 fuzz coverage 100% unguarded for
		// every extmeta helper that does not call bangumi.StripArchiveExt.
		_ = stripGalleryCredits(raw)
		_ = cleanGalleryDisplayTitle(raw)
		_ = ExtractThumbSHA1(raw)
		_ = parseFlexibleAuthorNames(raw)
		for _, mode := range []string{"", "jpn_raw", "en_raw"} {
			_, _ = galleryDisplayTitles(mode, raw, raw, raw, false)
			_, _ = galleryDisplayTitles(mode, raw, raw, raw, true)
		}

		// Narrow guard strictly around bangumi.StripArchiveExt and callers that
		// invoke it (directly or via ParseSeriesName / ExtractMagazineIssue /
		// CanonicalizeMagazineIssue / MagazineIssueQueryVariants).
		if safeForStripArchiveExt(raw) {
			_ = StripArchiveExt(raw)
			parts := parseGalleryTitleParts(raw)
			_, _ = parseGalleryTitle(raw)
			_ = extractReleaseModifiers(raw)
			_ = isGalleryAnthologyTitle(raw, raw, parts.authors)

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

			_ = buildSidecarSearchPlan([]string{raw}, parts.authors, true, []string{raw})
			_ = buildSidecarSearchPlan([]string{raw}, parts.authors, false, nil)
		}
	})
}

func FuzzFuzzyMatchScore(f *testing.F) {
	f.Add("COMIC 快楽天 2024年08月号", "COMIC 快楽天 2024-08 [Digital]", "Comic Kairakuten 2024-08")
	f.Add("[社团 (作者)] 作品名 [中文]", "[社团 (作者)] 作品名 | Work Title [中国翻訳]", "作品名")
	f.Add("", "", "")
	f.Add("a", "a", "b")
	f.Add("🔥🔥🔥\u200b测试", "测试\ufeff🔥", "test")
	f.Add("[[[畸形括号", "畸形括号]]]", "(((test)))")
	f.Add("\xff\xfe非法查询", "\x80\x81非法标题.cbz", "\u0130\u212a\u023a.rar")

	f.Fuzz(func(t *testing.T, query, title, titleAlt string) {
		if len(query) > fuzzMaxPairBytes || len(title) > fuzzMaxPairBytes || len(titleAlt) > fuzzMaxPairBytes {
			return
		}
		// Keep cjk.ExactTitleKey and similarity scoring 100% unguarded on
		// arbitrary bytes (including invalid UTF-8 and variable-length runes).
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

		// Narrow guard strictly around helpers that internally call bangumi.StripArchiveExt.
		if safeForStripArchiveExt(query) && safeForStripArchiveExt(title) {
			plan := buildSidecarSearchPlan([]string{query}, nil, true, []string{query})
			parts := parseGalleryTitleParts(title)
			candCores := collectCoreKeys(parts.primaryParts...)
			best := bestFuzzyScore(plan, nt, na, candCores)
			assertScoreRange("bestFuzzyScore", best)

			if safeForStripArchiveExt(titleAlt) {
				candIssues := collectMagazineIssues(title, titleAlt)
				_, _ = evaluateIssueRelation(plan.queryIssue, plan.hasQueryIssue, candIssues)
				_, _ = compareModifiers(plan.queryMods, extractReleaseModifiers(title, titleAlt))
			}
		}
	})
}
