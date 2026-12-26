package bangumi

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	// Fast/Slow Cascade thresholds (Module 4):
	// When Tier-1 exact match already achieves high structural confidence with a wide
	// runner-up margin and zero hard/author/edition vetoes, skip the slow MASM-CE v2
	// cross-encoder completely (< 1.5 ms fast path for ~80%+ of library series).
	cascadeFastTop1Min   = 0.84
	cascadeFastMarginMin = 0.20
	cascadeSlowTopK      = 8
)

// ShouldWakeSlowCrossEncoder decides whether the current candidate list needs the
// slow three-stream MASM-CE v2 cross-encoder or can short-circuit on the fast path.
func ShouldWakeSlowCrossEncoder(
	top1FastProb float64,
	top2FastProb float64,
	top1Tier int,
	top1IsExact bool,
	top1HasAnyConflict bool,
	hasExactHomonymTie bool,
) bool {
	if top1HasAnyConflict || hasExactHomonymTie {
		return true
	}
	if top1Tier == RecallTierExact && top1IsExact &&
		top1FastProb >= cascadeFastTop1Min &&
		(top1FastProb-top2FastProb) >= cascadeFastMarginMin {
		return false
	}
	return true
}

// FuseOrthogonalLogits implements Monotonic Log-Odds Gating for MASM-CE v2:
//   - Positive cross-lingual / phonetic neural gains (crossLexPhonDelta > 0) are
//     strictly scaled by compatGate in [0, 1] from the hard-evidence structural head,
//     so neural cross-lingual similarity can NEVER overcome author/volume/OOD conflicts.
//   - Negative cross-encoder mismatch (crossLexPhonDelta < 0), unaligned subtitle/modifier
//     tail penalties (unalignedTailPen >= 0), and OOD/parody prior penalties (oodPriorPen >= 0)
//     ALWAYS retain 100% penalty strength. INVARIANT(§5.10)
func FuseOrthogonalLogits(
	structLogit float64,
	compatGate float64,
	crossLexPhonDelta float64,
	unalignedTailPen float64,
	oodPriorPen float64,
	oodBias float64,
	tailScale float64,
	temperature float64,
) (fusedLogit float64, prob float64) {
	gate := clampFloat64(compatGate, 0.0, 1.0)
	gatedCross := crossLexPhonDelta
	if gatedCross > 0 {
		gatedCross *= gate
	}
	tailPen := max(0.0, tailScale) * max(0.0, unalignedTailPen)
	oodPen := max(0.0, oodPriorPen)
	fusedLogit = structLogit + gatedCross - tailPen - oodPen - oodBias
	temp := max(0.05, temperature)
	scaled := clampFloat64(fusedLogit/temp, -40.0, 40.0)
	prob = 1.0 / (1.0 + math.Exp(-scaled))
	return fusedLogit, prob
}

var (
	// Explicit doujin event / fan-distribution / CG / magazine OOD markers.
	// When a folder carries one of these markers while the candidate is a regular
	// commercial Bangumi manga entry (without matching doujin/event cues), hard-cap
	// confidence well below AutoMatchMinConfidence to guarantee 0 OOD misbinds.
	reDoujinEventOOD           = regexp.MustCompile(`(?i)(?:^|[\s\[\]【】()（）_·\-/])(?:c(?:[789]\d|10\d|11\d)|comic\s*1(?:☆\d+)?|comitia\s*\d*|suncre\s*\d*|sc\s*\d{2,3}|例大祭\s*\d*|红楼梦\s*\d*|紅樓夢\s*\d*|秋季例大祭|博丽神社|博麗神社|ff\s*[234]\d|pf\s*[234]\d|cwt\s*[3-7]\d|fanbox|fantia|patreon|pixiv|dlsite|skeb|同人|同人志|同人誌|同人本|cg集|cg包|无修同人|無修同人|c\d{2,3}同人)(?:$|[\s\[\]【】()（）_·\-/])`)
	reExplicitConventionOOD    = regexp.MustCompile(`(?i)(?:^|[\s\[\]【】()（）_·\-/])(?:c(?:[789]\d|10\d|11\d)|comic\s*1(?:☆\d+)?|comitia\s*\d*|suncre\s*\d*|sc\s*\d{2,3}|例大祭\s*\d*|红楼梦\s*\d*|紅樓夢\s*\d*|秋季例大祭|博丽神社|博麗神社|ff\s*[234]\d|pf\s*[234]\d|cwt\s*[3-7]\d|fanbox|fantia|patreon|pixiv|dlsite|skeb|cg集|cg包|c\d{2,3}同人)(?:$|[\s\[\]【】()（）_·\-/])`)
	reArtbookOrMagazineOOD     = regexp.MustCompile(`(?i)(?:^|[\s\[\]【】()（）_·\-/])(?:公式画集|原画集|插画集|画集|art\s*book|illustrations?|visual\s*book|fan\s*book|公式书|设定集|资料集|杂志)(?:$|[\s\[\]【】()（）_·\-/])`)
	reCandArtbookOrMagazineCue = regexp.MustCompile(`(?i)(?:画集|画册|插画|原画|art\s*book|illustrations?|visual\s*book|fan\s*book|公式|设定集|资料集|导读|手册|杂志|magazine|月号|月刊|周刊|季刊)`)
	reExplicitYear             = regexp.MustCompile(`(?:^|[^0-9])(19[5-9]\d|20[0-3]\d)(?:[^0-9]|$)`)
)

// HasExplicitDoujinOODMarker reports whether rawName carries an explicit doujin
// convention, fan-subscription platform, or CG-pack OOD marker.
func HasExplicitDoujinOODMarker(rawName string) bool {
	s := ToSimplified(foldUnicodeConfusables(strings.TrimSpace(rawName)))
	if s == "" {
		return false
	}
	return reDoujinEventOOD.MatchString(s)
}

// HasExplicitConventionOODMarker reports whether rawName carries a hard event/platform
// code (e.g. C103, COMITIA, 例大祭, Fanbox, DLsite) that must never be bypassed by a
// loose Bangumi user tag such as "官方同人".
func HasExplicitConventionOODMarker(rawName string) bool {
	s := ToSimplified(foldUnicodeConfusables(strings.TrimSpace(rawName)))
	if s == "" {
		return false
	}
	return reExplicitConventionOOD.MatchString(s)
}

// HasExplicitArtbookOrMagazineOODMarker reports whether rawName explicitly designates
// an artbook, illustration/visual book, guidebook, or magazine issue.
func HasExplicitArtbookOrMagazineOODMarker(rawName string) bool {
	s := ToSimplified(foldUnicodeConfusables(strings.TrimSpace(rawName)))
	if s == "" {
		return false
	}
	return reArtbookOrMagazineOOD.MatchString(s)
}

// candidateLooksDoujinOrEvent reports whether a Bangumi candidate itself is tagged
// as a doujinshi/event release. When strictConvention is true (explicit event code like
// C103), loose Bangumi user tags such as "官方同人" do NOT exempt a regular commercial entry.
func candidateLooksDoujinOrEvent(cand SubjectCandidate, strictConvention bool) bool {
	if cand.Platform == 1005 { // 同人
		return true
	}
	if !strictConvention {
		for _, g := range cand.Genres {
			if strings.Contains(ToSimplified(g), "同人") {
				return true
			}
		}
		for _, t := range cand.Tags {
			if strings.Contains(ToSimplified(t), "同人") {
				return true
			}
		}
	}
	return HasExplicitDoujinOODMarker(cand.Name + " " + cand.NameCN)
}

// candidateLooksArtbookOrMagazine reports whether a Bangumi candidate itself is an
// artbook, fanbook, guidebook, or magazine entry rather than the main commercial comic.
func candidateLooksArtbookOrMagazine(cand SubjectCandidate) bool {
	if cand.Platform == 1003 || cand.Platform == 1004 { // 画集 / 杂志
		return true
	}
	if reCandArtbookOrMagazineCue.MatchString(ToSimplified(cand.Name + " " + cand.NameCN)) {
		return true
	}
	for _, alt := range cand.AlternateTitles {
		if reCandArtbookOrMagazineCue.MatchString(ToSimplified(alt.Title)) {
			return true
		}
	}
	for _, t := range cand.Tags {
		st := ToSimplified(t)
		if strings.Contains(st, "画集") || strings.Contains(st, "设定集") || strings.Contains(st, "杂志") {
			return true
		}
	}
	return false
}

// extractFirstValidYear extracts a plausible publication/release year (1950..2035).
func extractFirstValidYear(raw string) int {
	if raw == "" {
		return 0
	}
	m := reExplicitYear.FindStringSubmatch(raw)
	if len(m) < 2 {
		return 0
	}
	y, err := strconv.Atoi(m[1])
	if err != nil || y < 1950 || y > 2035 {
		return 0
	}
	return y
}

// canonicalPublisherToken normalizes a single publisher name into a known canonical
// publisher key (when recognized by matchPublisher) and a cleaned non-generic surface.
// Generic words like "出版社", "出版", "文库", "书店", "集团" are rejected so they can
// never trigger false publisher agreement across unrelated imprints.
func canonicalPublisherToken(raw string) (canon string, cleaned string) {
	s := strings.ToLower(ToSimplified(strings.TrimSpace(raw)))
	if s == "" {
		return "", ""
	}
	canon = strings.ToLower(ToSimplified(matchPublisher(s)))
	cleaned = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(s, "出版社"), "出版"))
	switch cleaned {
	case "", "文库", "书店", "集团", "发行", "社", "漫画", "book", "books", "comics", "press":
		cleaned = ""
	default:
		if len([]rune(cleaned)) < 2 {
			cleaned = ""
		}
	}
	return canon, cleaned
}

// matchMultiPublisher compares queryPublisher against a candidate's potentially
// multi-publisher string ("集英社 / 东立出版社 / 天下出版"). Returns:
//   - 1.0 if any publisher overlaps (via canonical alias matching or non-generic token match)
//   - 0.0 if either side is empty, generic-only, or unverified
func matchMultiPublisher(qPubRaw, cPubRaw string) float64 {
	qCanon, qClean := canonicalPublisherToken(qPubRaw)
	cPub := strings.ToLower(ToSimplified(strings.TrimSpace(cPubRaw)))
	if (qCanon == "" && qClean == "") || cPub == "" {
		return 0.0
	}
	for _, part := range strings.Split(cPub, "/") {
		pCanon, pClean := canonicalPublisherToken(part)
		if pCanon == "" && pClean == "" {
			continue
		}
		if qCanon != "" && pCanon != "" {
			if qCanon == pCanon || (qCanon == "角川" && (pCanon == "台湾角川" || pCanon == "天闻角川")) {
				return 1.0
			}
			continue
		}
		if qCanon != "" && pClean != "" {
			if pClean == qCanon || (len([]rune(qCanon)) >= 2 && strings.Contains(pClean, qCanon)) {
				return 1.0
			}
			continue
		}
		if qCanon == "" && qClean != "" && pClean != "" {
			if pClean == qClean || (len([]rune(qClean)) >= 2 && len([]rune(pClean)) >= 2 &&
				(strings.Contains(pClean, qClean) || strings.Contains(qClean, pClean))) {
				return 1.0
			}
		}
	}
	return 0.0
}

// releaseYearUpperCompat checks whether a candidate's publication year is compatible
// with an explicit year present in the local folder name. A work released strictly
// AFTER (queryYear + 1) cannot have been packaged into an archive dated queryYear.
func releaseYearUpperCompat(queryRaw, candReleaseDate string) float64 {
	// Skip magazine issues (handled separately by issue matcher) and numeric titles like "1984"/"2001".
	if _, hasIssue := ExtractMagazineIssue(queryRaw); hasIssue {
		return 0.0
	}
	// Only inspect bracketed/parenthesized years in queryRaw so numeric book titles don't misfire.
	qSimp := ToSimplified(queryRaw)
	qYear := 0
	for _, m := range squareBracketRe.FindAllStringSubmatch(qSimp, -1) {
		tok := strings.TrimSpace(m[1])
		if tok == "" {
			tok = strings.TrimSpace(m[2])
		}
		if y := extractFirstValidYear(tok); y > 0 {
			qYear = y
			break
		}
	}
	if qYear == 0 {
		for _, m := range parenGroupRe.FindAllStringSubmatch(qSimp, -1) {
			tok := strings.TrimSpace(m[1])
			if tok == "" {
				tok = strings.TrimSpace(m[2])
			}
			if y := extractFirstValidYear(tok); y > 0 {
				qYear = y
				break
			}
		}
	}
	if qYear == 0 {
		return 0.0
	}
	cYear := extractFirstValidYear(candReleaseDate)
	if cYear == 0 {
		return 0.0
	}
	if cYear <= qYear+1 {
		return 1.0
	}
	return -1.0
}
