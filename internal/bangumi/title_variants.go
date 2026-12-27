package bangumi

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/database"
)

var (
	// Unicode Roman numerals I..XII (uppercase U+2160..U+216B and lowercase U+2170..U+217B).
	unicodeRomanDigits = map[rune]string{
		'\u2160': "1", '\u2170': "1",
		'\u2161': "2", '\u2171': "2",
		'\u2162': "3", '\u2172': "3",
		'\u2163': "4", '\u2173': "4",
		'\u2164': "5", '\u2174': "5",
		'\u2165': "6", '\u2175': "6",
		'\u2166': "7", '\u2176': "7",
		'\u2167': "8", '\u2177': "8",
		'\u2168': "9", '\u2178': "9",
		'\u2169': "10", '\u2179': "10",
		'\u216A': "11", '\u217A': "11",
		'\u216B': "12", '\u217B': "12",
	}

	// Safe multi-letter ASCII Roman numerals (II, III, IV, VI, VII, VIII, IX) bounded
	// by non-ASCII-letter boundaries so real English words (ALIVE, MIX, WISH, CIVIL,
	// VIVID, Wii, etc.) are never altered.
	asciiRomanSuffixRe = regexp.MustCompile(`(?i)(^|[^a-z])(viii|vii|vi|iv|iii|ii|ix)($|[^a-z])`)

	// Explicit multi-part arc numbers: "第1部", "第七部", "Part 7", "PART9", "Part II".
	// Ranges such as "第1-3部" or "PART1-7" are excluded via negative range check.
	cjkPartNumRe         = regexp.MustCompile(`第\s*([1-9]|1[0-2]|[一二三四五六七八九十]{1,2})\s*部`)
	cjkPartRangeRe       = regexp.MustCompile(`第\s*[0-9一二三四五六七八九十]+\s*[-~～至到]\s*[0-9一二三四五六七八九十]+\s*部`)
	latinPartNumRe       = regexp.MustCompile(`(?i)(?:^|[^a-z])part\.?\s*0*([1-9]|1[0-2]|viii|vii|vi|iv|iii|ii|ix|i|v)(?:$|[^a-z0-9])`)
	latinPartRangeRe     = regexp.MustCompile(`(?i)(?:^|[^a-z])part\.?\s*0*\d+\s*[-~～]\s*0*\d+`)
	trailingDigitSeqR    = regexp.MustCompile(`(?:^|[^0-9./／:：\-~～])([2-9])$`)
	singleVolFolderTagRe = regexp.MustCompile(`(?i)[\[【(（]\s*(?:单|單|第)\s*0*([1-9]\d?)\s*[卷册冊巻]\s*[\]】)）]`)

	// Spin-off / gaiden markers on raw (pre-edition-stripped) titles.
	spinoffMarkerRe = regexp.MustCompile(`(?i)(?:外传|外傳|前传|前傳|番外篇|特别篇|特別篇|スピンオフ|\bgaiden\b|\bside\s*story\b)`)

	// Omnibus / anthology titles that legitimately span multiple sequel generations.
	omnibusCollectionTitleRe = regexp.MustCompile(`(?i)(?:总集篇|総集編|全集|大全集|完全收录版|完全收錄版|合集|合订本|合訂本|omnibus)`)

	// Non-subtitle edition/format/region/volume suffixes that must NOT be treated as
	// independent sequel/arc subtitles when separated from a parent stem.
	subtitleNoiseTokenRe = regexp.MustCompile(`(?i)^(?:第?\s*[0-9一二三四五六七八九十百]+\s*[卷册冊集部篇话話季期]|[上下中前后全短长]?\s*[卷册冊集部篇]|大?长篇|短篇集?|总集篇|全集|大全集|合集|合订本|单行本|完结|已完结|未完|未完结|连载中?|漫画版?|彩漫|全彩版?|彩色版?|彩版|数码全彩|双页版?|单页版?|电子版|数码版|实体版|扫描版|汉化版|精校版|重修版|重扫版|超清重扫版|重排版|修正版|修复版|修订版|改订版|无修正|无修版|未删减版?|无水印|有水印|台版|港版|日版|韩版|中文版|繁体版|简体版|境外版|初版|二版|再版|特装版|限定版|限量版|纪念版|特别版|通常版|普通版|常规版|完全版|爱藏版|文库版|新装版|新装再编版|豪华版|典藏版|珍藏版|精装版|平装版|盒装版|长条版|竖屏版)$`)
	// Unseparated independent CJK arc suffix: >=2 non-numeric Han chars followed by 篇 / 之章 / 之卷.
	cjkArcTailSuffixRe = regexp.MustCompile(`^(\p{Han}{2,})(?:篇|之章|之卷)$`)
	// Publisher / magazine / serialization credits inside Bangumi authors_json (not human creators).
	nonCreatorCreditRe = regexp.MustCompile(`(?i)(?:周刊|月刊|季刊|双周刊|隔周刊|增刊|杂志|书店|出版社|出版|文库|连载|编辑部|漫画社|工作室|株式会社|magazine|weekly|monthly|jump|sunday|champion|gangan|garden|spirits|comics|shonen|seinen|young|comic)`)
	latinCoreTokenRe   = regexp.MustCompile(`[A-Za-z]{2,}`)
)

func romanTokenToInt(tok string) int {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "i", "1", "一", "Ⅰ", "ⅰ":
		return 1
	case "ii", "2", "二", "Ⅱ", "ⅱ":
		return 2
	case "iii", "3", "三", "Ⅲ", "ⅲ":
		return 3
	case "iv", "4", "四", "Ⅳ", "ⅳ":
		return 4
	case "v", "5", "五", "Ⅴ", "ⅴ":
		return 5
	case "vi", "6", "六", "Ⅵ", "ⅵ":
		return 6
	case "vii", "7", "七", "Ⅶ", "ⅶ":
		return 7
	case "viii", "8", "八", "Ⅷ", "ⅷ":
		return 8
	case "ix", "9", "九", "Ⅸ", "ⅸ":
		return 9
	case "x", "10", "十", "Ⅹ", "ⅹ":
		return 10
	case "xi", "11", "十一", "Ⅺ", "ⅺ":
		return 11
	case "xii", "12", "十二", "Ⅻ", "ⅻ":
		return 12
	default:
		if v, err := strconv.Atoi(strings.TrimSpace(tok)); err == nil && v >= 1 && v <= 12 {
			return v
		}
		if v, ok := parseChineseNumeral(strings.TrimSpace(tok)); ok && v >= 1 && v <= 12 {
			return v
		}
		return 0
	}
}

// romanFoldTitleSurface replaces Unicode Roman numerals (Ⅰ..Ⅻ / ⅰ..ⅻ) and safe
// non-word-interior ASCII Roman sequel tokens (II, III, IV, VI, VII, VIII, IX)
// with their equivalent Arabic digits, returning ("", false) when unchanged.
func romanFoldTitleSurface(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	changed := false
	var b strings.Builder
	b.Grow(len(s) + 4)
	for _, r := range s {
		if repl, ok := unicodeRomanDigits[r]; ok {
			b.WriteString(repl)
			changed = true
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()

	// Fold safe multi-letter ASCII Roman tokens (II, III, IV, VI, VII, VIII, IX)
	// only when preceded by at least 2 non-space runes so standalone "II"/"VI" titles
	// are left untouched and interior English substrings (ALIVE, MIX, CIVIL) never match.
	out = replaceSafeASCIIRoman(out, &changed)
	if !changed {
		return "", false
	}
	return out, true
}

func replaceSafeASCIIRoman(s string, changed *bool) string {
	matches := asciiRomanSuffixRe.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, m := range matches {
		tokStart, tokEnd := m[4], m[5]
		prefix := strings.TrimSpace(s[:tokStart])
		if countNonSpaceRunes(prefix) < 2 {
			continue
		}
		tok := s[tokStart:tokEnd]
		// For lowercase "vi"/"iv"/"ix" after whitespace in Latin text, require either
		// uppercase (II/III/IV/VI/VII/VIII/IX) or an immediately preceding CJK/digit/dot rune.
		isUpper := tok == strings.ToUpper(tok)
		prevCJKOrNum := false
		if tokStart > 0 {
			for _, r := range s[:tokStart] {
				prevCJKOrNum = unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
					unicode.Is(unicode.Katakana, r) || unicode.IsDigit(r) || r == '·' || r == '‧' || r == '・'
			}
		}
		if !isUpper && !prevCJKOrNum {
			continue
		}
		num := romanTokenToInt(tok)
		if num < 2 {
			continue
		}
		b.WriteString(s[last:tokStart])
		b.WriteString(strconv.Itoa(num))
		last = tokEnd
		*changed = true
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func countNonSpaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// romanFoldTitleKey returns an Arabic-digit normalized match key when raw contains
// Unicode or safe suffix ASCII Roman numerals (e.g. "星辰武道Ⅱ" / "星辰武道II" -> "星辰武道2",
// "1‧2铁拳郎Ⅱ" -> "12铁拳郎2"). Returns "" when identical to NormalizeMatchKey(raw).
func romanFoldTitleKey(raw string) string {
	folded, ok := romanFoldTitleSurface(raw)
	if !ok {
		return ""
	}
	rk := NormalizeMatchKey(folded)
	if rk == "" || rk == NormalizeMatchKey(raw) {
		return ""
	}
	return rk
}

// extractExplicitPartNumber extracts an explicit multi-part arc number (1..12) from
// tags like "第1部", "第七部", "Part 7", "PART9", "Part II", ignoring part ranges ("PART1-7").
func extractExplicitPartNumber(raw string) int {
	simp := ToSimplified(strings.TrimSpace(raw))
	if simp == "" {
		return 0
	}
	cleaned := cjkPartRangeRe.ReplaceAllString(simp, " ")
	cleaned = latinPartRangeRe.ReplaceAllString(cleaned, " ")
	if m := cjkPartNumRe.FindStringSubmatch(cleaned); len(m) >= 2 {
		if n := romanTokenToInt(m[1]); n >= 1 && n <= 12 {
			return n
		}
	}
	if m := latinPartNumRe.FindStringSubmatch(cleaned); len(m) >= 2 {
		if n := romanTokenToInt(m[1]); n >= 1 && n <= 12 {
			return n
		}
	}
	return 0
}

// extractQueryExplicitPartNumber extracts an explicit part number from query's own
// raw name or leading candidates (ignoring parent folders so "PART1-7/PART7" yields 7).
func extractQueryExplicitPartNumber(query ParsedQuery) int {
	if p := extractExplicitPartNumber(StripArchiveExt(query.Raw)); p > 0 {
		return p
	}
	for i := 0; i < len(query.Candidates) && i < 4; i++ {
		if p := extractExplicitPartNumber(query.Candidates[i]); p > 0 {
			return p
		}
	}
	return 0
}

func extractCandidatePartNumbers(cand SubjectCandidate) []int {
	var parts []int
	add := func(s string) {
		if p := extractExplicitPartNumber(s); p > 0 {
			for _, ex := range parts {
				if ex == p {
					return
				}
			}
			parts = append(parts, p)
		}
	}
	add(cand.NameCN)
	add(cand.Name)
	for _, alt := range cand.AlternateTitles {
		add(alt.Title)
	}
	return parts
}

// extractTrailingSequelGen extracts a trailing sequel generation >= 2 from a single
// title surface (e.g. "1‧2铁拳郎Ⅱ" -> 2, "星辰武道II" -> 2, "都市怪谈II" -> 2,
// "1‧2铁拳郎2" -> 2, "某漫画 第三部" -> 3), ignoring numeric fractions ("乱马1/2"),
// decimals ("2.5次元"), bare numbers ("86"), and volume/year suffixes.
func extractTrailingSequelGen(title string) int {
	s := strings.TrimSpace(ToSimplified(StripArchiveExt(title)))
	if s == "" {
		return 0
	}
	// Strip volume/completion/date noise and edition tags first.
	s = cleanTitleSurface(s)
	s = cleanTitleSurface(editionRe.ReplaceAllString(s, " "))
	if s == "" || bareNumericTitleRe.MatchString(s) || numericPunctuationRe.MatchString(s) {
		return 0
	}
	if p := extractExplicitPartNumber(s); p >= 2 {
		return p
	}

	// Trim trailing punctuation like !, ?, ！, ？, 〜
	trimmed := strings.TrimRight(s, " \t!！?？~～.。")
	if countNonSpaceRunes(trimmed) < 3 {
		return 0
	}

	// 1. Trailing Unicode Roman numeral Ⅱ..Ⅻ / ⅱ..ⅻ
	runes := []rune(trimmed)
	lastRune := runes[len(runes)-1]
	if repl, ok := unicodeRomanDigits[lastRune]; ok {
		if n, err := strconv.Atoi(repl); err == nil && n >= 2 && n <= 12 {
			return n
		}
	}

	// 2. Trailing ASCII Roman numeral II, III, IV, VI, VII, VIII, IX
	if matches := asciiRomanSuffixRe.FindAllStringSubmatchIndex(trimmed, -1); len(matches) > 0 {
		m := matches[len(matches)-1]
		tokStart, tokEnd := m[4], m[5]
		if tokEnd == len(trimmed) && countNonSpaceRunes(trimmed[:tokStart]) >= 2 {
			tok := trimmed[tokStart:tokEnd]
			isUpper := tok == strings.ToUpper(tok)
			prevCJKOrNum := false
			for _, r := range trimmed[:tokStart] {
				prevCJKOrNum = unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
					unicode.Is(unicode.Katakana, r) || unicode.IsDigit(r) || r == '·' || r == '‧' || r == '・'
			}
			if isUpper || prevCJKOrNum {
				if n := romanTokenToInt(tok); n >= 2 && n <= 9 {
					return n
				}
			}
		}
	}

	// 3. Trailing standalone sequel digit 2..9 (e.g. "1‧2铁拳郎2", "星光阵2", "Title 2")
	// Guard against fractions (1/2), decimals (2.5), chapters/vols, and 2-char codes like "H2".
	if m := trailingDigitSeqR.FindStringSubmatchIndex(trimmed); len(m) >= 4 {
		dStart, dEnd := m[2], m[3]
		prefix := strings.TrimSpace(trimmed[:dStart])
		if countCJKIdeographs(prefix) >= 2 || countASCIIAlpha(prefix) >= 4 {
			if n, err := strconv.Atoi(trimmed[dStart:dEnd]); err == nil && n >= 2 && n <= 9 {
				return n
			}
		}
	}
	return 0
}

// extractQueryTrailingSequelGen extracts a trailing sequel generation >= 2 and the
// normalized base title key preceding the sequel numeral (e.g. "星辰武道Ⅱ" -> (2, "星辰武道")).
func extractQueryTrailingSequelGen(query ParsedQuery) (int, string) {
	// If the folder explicitly carries a single-volume tag like "[单3卷]" matching the
	// trailing digit, treat that digit as a volume number rather than a sequel generation.
	singleVolNum := 0
	if m := singleVolFolderTagRe.FindStringSubmatch(ToSimplified(StripArchiveExt(query.Raw))); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 2 && n <= 9 {
			singleVolNum = n
		}
	}
	extractFrom := func(raw string) (int, string) {
		g := extractTrailingSequelGen(raw)
		if g < 2 {
			return 0, ""
		}
		if singleVolNum > 0 && g == singleVolNum && extractExplicitPartNumber(raw) != g {
			return 0, ""
		}
		// Base title before trailing sequel numeral
		s := cleanTitleSurface(editionRe.ReplaceAllString(ToSimplified(StripArchiveExt(raw)), " "))
		folded, ok := romanFoldTitleSurface(s)
		if !ok {
			folded = s
		}
		base := NormalizeMatchKey(strings.TrimSuffix(strings.TrimRight(folded, " \t!！?？~～.。"), strconv.Itoa(g)))
		return g, base
	}
	if len(query.Candidates) > 0 {
		if g, base := extractFrom(query.Candidates[0]); g >= 2 {
			return g, base
		}
	}
	if len(query.Candidates) > 1 {
		k0 := NormalizeMatchKey(query.Candidates[0])
		k1 := NormalizeMatchKey(query.Candidates[1])
		k0IsAuthor := false
		for _, a := range query.Authors {
			if k0 != "" && NormalizeMatchKey(a) == k0 {
				k0IsAuthor = true
				break
			}
		}
		if k0 != "" && k1 != "" && (k0IsAuthor || strings.HasPrefix(k0, k1) || strings.HasPrefix(k1, k0)) {
			if g, base := extractFrom(query.Candidates[1]); g >= 2 {
				return g, base
			}
		}
	}
	return 0, ""
}

// candidateIsDistinctSubtitleFromSequelBase reports whether cand is an exact match
// on an independent sequel subtitle (e.g. "某作II-独立副标题" -> Bangumi entry titled
// strictly "独立副标题", sharing no prefix with Part 1 base title "某作").
func candidateIsDistinctSubtitleFromSequelBase(cand SubjectCandidate, sequelBaseKey string) bool {
	if len([]rune(sequelBaseKey)) < 2 {
		return false
	}
	for _, raw := range []string{cand.NameCN, cand.Name} {
		ck := NormalizeMatchKey(raw)
		if ck == "" {
			continue
		}
		if ck == sequelBaseKey || strings.HasPrefix(ck, sequelBaseKey) || strings.HasPrefix(sequelBaseKey, ck) {
			return false
		}
	}
	return NormalizeMatchKey(cand.NameCN) != "" || NormalizeMatchKey(cand.Name) != ""
}

func candidateHasSequelGen(cand SubjectCandidate, want int) bool {
	if want < 2 {
		return true
	}
	check := func(raw string) bool {
		if raw == "" {
			return false
		}
		if extractTrailingSequelGen(raw) == want {
			return true
		}
		if extractExplicitPartNumber(raw) == want {
			return true
		}
		// Check folded key ending with digit want (handles subtitles after sequel number,
		// e.g. "星辰武道II 完全版" -> "星辰武道2").
		if rk := romanFoldTitleKey(raw); rk != "" {
			if strings.HasSuffix(rk, strconv.Itoa(want)) {
				return true
			}
		}
		if k := NormalizeMatchKey(raw); k != "" && strings.HasSuffix(k, strconv.Itoa(want)) {
			return true
		}
		// Also check inside parenthesized/spaced subtitle segments (e.g. "12铁拳郎 第二部", "星辰武道II 特别篇").
		wantStr := strconv.Itoa(want)
		folded, ok := romanFoldTitleSurface(ToSimplified(raw))
		if !ok {
			folded = ToSimplified(raw)
		}
		for _, tok := range strings.FieldsFunc(folded, func(r rune) bool {
			return unicode.IsSpace(r) || r == '-' || r == '_' || r == ':' || r == '：' || r == '(' || r == ')' || r == '（' || r == '）'
		}) {
			if tok == wantStr {
				return true
			}
		}
		return false
	}
	if check(cand.NameCN) || check(cand.Name) {
		return true
	}
	for _, alt := range cand.AlternateTitles {
		if check(alt.Title) {
			return true
		}
	}
	return false
}

func candidateIsOmnibusCollection(cand SubjectCandidate) bool {
	comb := ToSimplified(cand.NameCN + " " + cand.Name)
	return omnibusCollectionTitleRe.MatchString(comb)
}

// longestCommonPrefixRunes returns the length in runes of the longest common
// prefix shared by two normalized match keys.
func longestCommonPrefixRunes(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	n := min(len(ra), len(rb))
	i := 0
	for i < n && ra[i] == rb[i] {
		i++
	}
	return i
}

// lcpTitleSimilarity computes a progressive title score when two normalized keys
// are NOT strict full prefixes of each other, yet share a long common prefix:
//   - Branch A (cross-script tail + shared prefix >= 8 runes, coverage >= 55%): rescues
//     spin-offs with trailing transliteration differences (e.g. 12-rune shared prefix +
//     卡塔卡塔 vs KATAKATA). crossScript is true.
//   - Branch B (same-script shared prefix >= 8 with short tail/F1>=0.75, or >= 4 runes
//     with F1 >= 0.72 and length ratio >= 0.70): rescues compound spin-off titles with
//     mid-subtitle transliteration differences (e.g. 雷恩 vs 莱恩). crossScript is false;
//     callers MUST cap same-script LCP strictly below AutoMatchMinConfidence unless BOTH
//     author corroboration AND spin-off markers on both sides are present, preventing
//     1-2 char sibling-work misbinds (e.g. "优等生" vs "劣等生", "爆焰" vs "祝福").
func lcpTitleSimilarity(qk, ck string) (score float64, lcpRatio float64, lcpLen int, crossScript bool) {
	if qk == "" || ck == "" || qk == ck {
		return 0, 0, 0, false
	}
	qRunes := []rune(qk)
	cRunes := []rune(ck)
	minLen := min(len(qRunes), len(cRunes))
	maxLen := max(len(qRunes), len(cRunes))
	if minLen < 4 || maxLen == 0 {
		return 0, 0, 0, false
	}
	// If one is already a full prefix of the other, ordinary prefix scoring handles it.
	if strings.HasPrefix(ck, qk) || strings.HasPrefix(qk, ck) {
		return 0, 0, 0, false
	}
	lcpLen = longestCommonPrefixRunes(qk, ck)
	if lcpLen < 4 {
		return 0, 0, 0, false
	}
	lcpRatio = float64(lcpLen) / float64(maxLen)
	if lcpLen >= 8 && lcpRatio >= 0.55 {
		qTail := qRunes[lcpLen:]
		cTail := cRunes[lcpLen:]
		if hasCrossScriptTail(qTail, cTail) {
			return 0.58 + 0.22*lcpRatio, lcpRatio, lcpLen, true
		}
		if (len(qTail) <= 4 && len(cTail) <= 4) || charMultisetF1(qk, ck) >= 0.75 {
			return 0.58 + 0.22*lcpRatio, lcpRatio, lcpLen, false
		}
	}
	lenRatio := float64(minLen) / float64(maxLen)
	if lcpLen >= 4 && maxLen >= 8 && lenRatio >= 0.70 {
		f1 := charMultisetF1(qk, ck)
		if f1 >= 0.72 {
			return 0.54 + 0.22*f1, max(lcpRatio, f1*0.85), lcpLen, false
		}
	}
	return 0, 0, lcpLen, false
}

// candidateHasSpinoffMarker reports whether cand carries an explicit spin-off
// keyword in its CN/JP primary titles or aliases.
func candidateHasSpinoffMarker(cand SubjectCandidate) bool {
	if spinoffMarkerRe.MatchString(ToSimplified(cand.NameCN)) || spinoffMarkerRe.MatchString(ToSimplified(cand.Name)) {
		return true
	}
	for _, alt := range cand.AlternateTitles {
		if spinoffMarkerRe.MatchString(ToSimplified(alt.Title)) {
			return true
		}
	}
	return false
}

func hasCrossScriptTail(a, b []rune) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	classify := func(rs []rune) (hasHan, hasLatin, hasKana bool) {
		for _, r := range rs {
			switch {
			case unicode.Is(unicode.Han, r):
				hasHan = true
			case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
				hasLatin = true
			case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
				hasKana = true
			}
		}
		return
	}
	aHan, aLat, aKana := classify(a)
	bHan, bLat, bKana := classify(b)
	return (aHan && !aLat && (bLat || bKana)) || (bHan && !bLat && (aLat || aKana))
}

type spinoffQueryContext struct {
	hasSpinoff       bool
	parentKey        string // normalized title portion strictly before 外传/前传/番外篇/特别篇 (or parent half of A_B外传)
	independentParts []string
}

func analyzeSpinoffQuery(query ParsedQuery) spinoffQueryContext {
	// Inspect the primary unstripped title candidates (and raw surface if single-title)
	// for explicit spin-off markers. Ignore generic subfolder suffixes like "外传" unless
	// the folder name itself is a standalone spin-off title.
	var spinoffSurface string
	for i := 0; i < len(query.Candidates) && i < 3; i++ {
		c := ToSimplified(query.Candidates[i])
		if spinoffMarkerRe.MatchString(c) {
			spinoffSurface = c
			break
		}
	}
	if spinoffSurface == "" {
		rawSimp := ToSimplified(StripArchiveExt(query.Raw))
		if spinoffMarkerRe.MatchString(rawSimp) && query.SubfolderSuffix == "" {
			// Check first bracket or outside text (not release credit brackets)
			for _, m := range squareBracketRe.FindAllStringSubmatch(rawSimp, 2) {
				tok := strings.TrimSpace(m[1])
				if tok == "" {
					tok = strings.TrimSpace(m[2])
				}
				if tok != "" && !isNoiseBracket(tok) && spinoffMarkerRe.MatchString(tok) {
					spinoffSurface = tok
					break
				}
			}
			if spinoffSurface == "" {
				outside := cleanTitleSurface(squareBracketRe.ReplaceAllString(rawSimp, " "))
				if spinoffMarkerRe.MatchString(outside) {
					spinoffSurface = outside
				}
			}
		}
	}
	if spinoffSurface == "" {
		return spinoffQueryContext{}
	}

	loc := spinoffMarkerRe.FindStringIndex(spinoffSurface)
	if loc == nil {
		return spinoffQueryContext{}
	}
	before := strings.TrimSpace(spinoffSurface[:loc[0]])
	after := strings.TrimSpace(spinoffSurface[loc[1]:])

	ctx := spinoffQueryContext{hasSpinoff: true}
	// Handle parenthesized spin-off origin notes like "独立主标题(母作外传)":
	// the outer title before the parenthesis IS the independent spin-off title!
	if outer, inners := extractParenParts(spinoffSurface); len(inners) > 0 {
		for _, in := range inners {
			if spinoffMarkerRe.MatchString(in) {
				if okKey := NormalizeMatchKey(cleanTitleSurface(outer)); len([]rune(okKey)) >= 2 {
					ctx.independentParts = appendUniqueText(ctx.independentParts, okKey)
				}
			}
		}
	}
	// Handle compound "SpinOffName_ParentName外传" (e.g. "苍穹霸主_北辰之拳雷恩外传"):
	// left of separator is the independent spin-off title, right before 外传 is parent+character.
	if sepIdx := strings.IndexAny(before, "_／/—─:："); sepIdx > 0 {
		left := cleanTitleSurface(before[:sepIdx])
		right := cleanTitleSurface(before[sepIdx+1:])
		if lk := NormalizeMatchKey(left); len([]rune(lk)) >= 2 {
			ctx.independentParts = appendUniqueText(ctx.independentParts, lk)
		}
		if rk := NormalizeMatchKey(right); len([]rune(rk)) >= 2 {
			ctx.parentKey = rk
		}
	} else {
		if bk := NormalizeMatchKey(cleanTitleSurface(before)); len([]rune(bk)) >= 2 {
			ctx.parentKey = bk
		}
	}
	if afterClean := cleanTitleSurface(after); afterClean != "" {
		isGenericArcWord := func(k string) bool {
			switch k {
			case "上篇", "下篇", "中篇", "前篇", "后篇", "完结篇", "特别篇", "番外篇", "上", "下", "全", "完":
				return true
			default:
				return false
			}
		}
		if ak := NormalizeMatchKey(afterClean); len([]rune(ak)) >= 2 && !isGenericArcWord(ak) {
			ctx.independentParts = appendUniqueText(ctx.independentParts, ak)
		}
		for _, sub := range strings.FieldsFunc(afterClean, func(r rune) bool {
			return unicode.IsSpace(r) || r == '_' || r == '-' || r == ':' || r == '：' || r == '/' || r == '／'
		}) {
			if sk := NormalizeMatchKey(sub); len([]rune(sk)) >= 2 && !isGenericArcWord(sk) {
				ctx.independentParts = appendUniqueText(ctx.independentParts, sk)
			}
		}
	}
	return ctx
}

// candidateIsSpinoffParentSwallow reports whether a spin-off query (e.g. "XX外传 独立副标题"
// or "独立主名_XX角色外传" or "XX外传") is attempting to bind onto the plain parent series
// ("XX") that carries neither any spin-off marker nor any independent spin-off subtitle.
func candidateIsSpinoffParentSwallow(spCtx spinoffQueryContext, cand SubjectCandidate) bool {
	if !spCtx.hasSpinoff {
		return false
	}
	// 1. If candidate itself carries a spin-off/gaiden marker in CN/JP/Aliases, it IS a spin-off.
	if spinoffMarkerRe.MatchString(ToSimplified(cand.NameCN)) || spinoffMarkerRe.MatchString(ToSimplified(cand.Name)) {
		return false
	}
	for _, alt := range cand.AlternateTitles {
		if spinoffMarkerRe.MatchString(ToSimplified(alt.Title)) {
			return false
		}
	}

	// 2. If candidate's primary/alias title matches an independent spin-off subtitle
	// (e.g. "魔法点心师小晴" from "伪装恋曲 外传 魔法点心师小晴", or "G-UNIT" from "机甲W外传G-Unit"),
	// it IS the genuine spin-off entry even though its Bangumi title omits the word "外传".
	if len(spCtx.independentParts) > 0 {
		var candKeys []string
		for _, raw := range []string{cand.NameCN, cand.Name} {
			if k := NormalizeMatchKey(raw); k != "" {
				candKeys = appendUniqueText(candKeys, k)
			}
		}
		for _, alt := range cand.AlternateTitles {
			if k := NormalizeMatchKey(alt.Title); k != "" {
				candKeys = appendUniqueText(candKeys, k)
			}
		}
		for _, ind := range spCtx.independentParts {
			if len([]rune(ind)) < 2 {
				continue
			}
			for _, ck := range candKeys {
				if ck == ind || strings.Contains(ck, ind) || (len([]rune(ck)) >= 3 && strings.Contains(ind, ck)) {
					return false
				}
			}
		}
	}

	// 3. Otherwise, candidate carries neither a spin-off marker nor any independent
	// spin-off subtitle -> it is the plain parent work attempting to swallow a spin-off!
	return true
}

// buildSubjectAuthorPubKeys collects normalized keys of a subject's own authors
// and publisher so split glued-alias fragments colliding with the creator/publisher
// name (e.g. "StudioAlpha/奇迹.轨迹" -> "StudioAlpha") can be discarded cleanly.
func buildSubjectAuthorPubKeys(authors []database.Author, publisher string) map[string]bool {
	out := make(map[string]bool, len(authors)*2+2)
	add := func(raw string) {
		k := NormalizeMatchKey(raw)
		if len([]rune(k)) >= 2 {
			out[k] = true
		}
	}
	for _, a := range authors {
		an := strings.TrimSpace(a.Name)
		if an == "" {
			continue
		}
		add(an)
		for _, part := range splitAuthorsToken(an) {
			add(part)
		}
	}
	// Build combined author+publisher collision key set (splitting multi-publisher " / " strings too).
	if pub := strings.TrimSpace(publisher); pub != "" {
		add(pub)
		for _, part := range splitMultiValue(pub) {
			add(part)
			trimmedPub := strings.TrimSuffix(strings.TrimSuffix(ToSimplified(part), "出版社"), "出版")
			add(trimmedPub)
		}
	}
	return out
}

// isFancyConfusablePunct reports whether r is a Unicode decorative/confusable
// punctuation rune frequently used in torrent/archive folder names (e.g. "．hack‛／‛／Link").
func isFancyConfusablePunct(r rune) bool {
	switch r {
	case '‛', '‘', '’', '′', '″', '／', '⁄', '・', '‧', '∙', '〜', '～', '﹣', '－', '．':
		return true
	default:
		return false
	}
}

// foldUnicodeConfusables deterministically normalizes Unicode obfuscation and fancy
// punctuation (e.g. "．hack‛／‛／Link" -> ".hack//Link") with zero heap work when clean.
func foldUnicodeConfusables(s string) string {
	hasAny := false
	for _, r := range s {
		if isFancyConfusablePunct(r) {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range runes {
		switch r {
		case '．':
			b.WriteByte('.')
		case '／', '⁄':
			b.WriteByte('/')
		case '﹣', '－':
			b.WriteByte('-')
		case '〜', '～':
			b.WriteByte('~')
		case '‛', '′', '″':
			// Obfuscation quotes wedged between alnum/slashes (e.g. "hack‛/‛/Link") are dropped;
			// standalone quotes stay as ASCII apostrophe.
			prevSlashOrAlnum := i > 0 && (runes[i-1] == '/' || runes[i-1] == '／' || runes[i-1] == '⁄' || unicode.IsLetter(runes[i-1]) || unicode.IsDigit(runes[i-1]))
			nextSlash := i+1 < len(runes) && (runes[i+1] == '/' || runes[i+1] == '／' || runes[i+1] == '⁄')
			prevSlash := i > 0 && (runes[i-1] == '/' || runes[i-1] == '／' || runes[i-1] == '⁄')
			if (prevSlashOrAlnum && nextSlash) || prevSlash {
				continue
			}
			b.WriteByte('\'')
		case '‘', '’':
			prevSlash := i > 0 && (runes[i-1] == '/' || runes[i-1] == '／' || runes[i-1] == '⁄')
			nextSlash := i+1 < len(runes) && (runes[i+1] == '/' || runes[i+1] == '／' || runes[i+1] == '⁄')
			if prevSlash || nextSlash {
				continue
			}
			b.WriteByte('\'')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// subtitleQueryContext captures a query's non-edition independent subtitle,
// leading exclamation generation prefix, or trailing unseparated CJK arc suffix
// so bare parent series cannot hijack independent sequels/arcs while genuine
// cross-infix sub-series (e.g. English infix between stem and subtitle) are recalled.
type subtitleQueryContext struct {
	fullRaw       string
	fullKey       string
	stemRaw       string
	stemKey       string
	stemHanKey    string
	stemLatinCore string
	subRaw        string
	subHanKey     string
	genPrefixRaw  string
	genPrefixHan  string
	genBaseKey    string
	hasArcSuffix  bool
}

func (c subtitleQueryContext) active() bool {
	return c.subHanKey != "" || c.genPrefixHan != "" || c.hasArcSuffix
}

// normalizeNoToZhi simplifies s and folds Japanese connecting particle の -> 之
// so Chinese subtitles ("解印之章") align with Japanese kanji+kana titles ("解印の章").
func normalizeNoToZhi(s string) string {
	simp := ToSimplified(strings.TrimSpace(s))
	if strings.ContainsRune(simp, 'の') {
		simp = strings.ReplaceAll(simp, "の", "之")
	}
	return simp
}

func extractHanRunes(s string) string {
	var b strings.Builder
	for _, r := range normalizeNoToZhi(s) {
		if unicode.Is(unicode.Han, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hanRecall computes the fraction of distinct/multiset Han characters in needHan
// that appear in haySurface (after simplifying and folding の -> 之).
func hanRecall(needHan, haySurface string) float64 {
	need := []rune(extractHanRunes(needHan))
	if len(need) == 0 {
		return 0
	}
	hayCounts := make(map[rune]int, 16)
	for _, r := range normalizeNoToZhi(haySurface) {
		if unicode.Is(unicode.Han, r) {
			hayCounts[r]++
		}
	}
	if len(hayCounts) == 0 {
		return 0
	}
	matched := 0
	for _, r := range need {
		if hayCounts[r] > 0 {
			matched++
			hayCounts[r]--
		}
	}
	return float64(matched) / float64(len(need))
}

// hanRecallIgnoringDe computes Han recall while also allowing optional omission
// of structural particle "的" on >=4-char subtitles (e.g. "遗落的星城" vs "遗落星城" -> 3/4 = 0.75).
func hanRecallIgnoringDe(needHan, haySurface string) float64 {
	raw := hanRecall(needHan, haySurface)
	if !strings.ContainsRune(needHan, '的') || len([]rune(needHan)) < 4 {
		return raw
	}
	noDe := strings.ReplaceAll(needHan, "的", "")
	if len([]rune(noDe)) < 3 {
		return raw
	}
	return max(raw, hanRecall(noDe, haySurface))
}

func isNonSubtitleNoiseSegment(seg string) bool {
	s := strings.TrimSpace(ToSimplified(seg))
	s = strings.TrimSpace(strings.Trim(s, "()（）[]【】"))
	if s == "" {
		return true
	}
	if subtitleNoiseTokenRe.MatchString(s) {
		return true
	}
	if matchPublisher(s) != "" || isNoiseBracket(s) {
		return true
	}
	noEd := strings.TrimSpace(editionRe.ReplaceAllString(s, " "))
	noEd = strings.TrimSpace(cleanTitleSurface(noEd))
	noEd = strings.TrimSpace(strings.Trim(noEd, "()（）[]【】"))
	if noEd == "" || subtitleNoiseTokenRe.MatchString(noEd) || isNoiseBracket(noEd) {
		return true
	}
	if len([]rune(extractHanRunes(noEd))) < 2 {
		return true
	}
	return false
}

// isIndependentCJKArcTail reports whether a trailing unmatched CJK suffix
// (e.g. "幻梦篇", "星影之卷", "解印之章", "终结篇") is an independent arc/sequel
// title rather than an ordinal/volume/edition descriptor ("第1篇", "前篇", "总集篇", "大长篇").
func isIndependentCJKArcTail(tail string) bool {
	s := normalizeNoToZhi(tail)
	m := cjkArcTailSuffixRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return false
	}
	prefix := m[1]
	// Reject ordinal/volume/anthology prefixes like "第一", "前后", "大长", "总集", "短".
	for _, r := range prefix {
		if strings.ContainsRune("一二三四五六七八九十百千万第上下中前后全短长总合", r) {
			if len([]rune(prefix)) <= 2 || r == '第' {
				return false
			}
		}
	}
	switch prefix {
	case "大长", "总集", "全集", "短篇", "特别", "番外":
		// Note: 特别篇 / 番外篇 are already guarded by spinoffMarkerRe; treat as independent arc too.
		return prefix == "特别" || prefix == "番外"
	}
	return len([]rune(prefix)) >= 2
}

// stripSubtitleSurfaceNoise removes edition/format/cosmetic modifiers while preserving
// separators (‧ · ・ : ： ！ ! - space) so subtitle structure remains intact.
func stripSubtitleSurfaceNoise(raw string) string {
	s := strings.TrimSpace(ToSimplified(StripArchiveExt(raw)))
	if s == "" {
		return ""
	}
	s = stripUnclosedTail(s)
	// Strip trailing noise/region parentheticals such as "（境外版）" / "(电子版)" so they
	// never survive into subtitle extraction as fake Han subtitles.
	for {
		m := trailingParenRe.FindString(s)
		if m == "" {
			break
		}
		inner := strings.TrimSpace(strings.Trim(strings.TrimSpace(m), "()（）"))
		if inner != "" && (isNoiseBracket(inner) || subtitleNoiseTokenRe.MatchString(inner) || matchPublisher(inner) != "") {
			s = strings.TrimSpace(strings.TrimSuffix(s, m))
			continue
		}
		break
	}
	s = strings.TrimSpace(editionRe.ReplaceAllString(s, " "))
	s = cleanTitleSurface(s)
	// Strip trailing standalone format/region/cosmetic tokens separated by whitespace.
	fields := strings.Fields(s)
	for len(fields) > 1 && subtitleNoiseTokenRe.MatchString(fields[len(fields)-1]) {
		fields = fields[:len(fields)-1]
	}
	for len(fields) > 1 && subtitleNoiseTokenRe.MatchString(fields[0]) {
		fields = fields[1:]
	}
	return strings.TrimSpace(strings.Join(fields, " "))
}

func hasKanaRunes(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

func extractDistinctLatinCore(stem string) string {
	best := ""
	for _, tok := range latinCoreTokenRe.FindAllString(stem, -1) {
		low := strings.ToLower(tok)
		if low == "vol" || low == "the" || low == "and" || low == "end" || low == "part" || low == "jpg" || low == "png" || low == "pdf" {
			continue
		}
		isAllUpper := tok == strings.ToUpper(tok)
		if (len(tok) >= 3 || (len(tok) >= 2 && isAllUpper)) && len(tok) > len(best) {
			best = low
		}
	}
	return best
}

func hasBoundedLatinToken(surface, token string) bool {
	if token == "" {
		return false
	}
	low := strings.ToLower(ToSimplified(surface))
	idx := 0
	for {
		pos := strings.Index(low[idx:], token)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(token)
		leftOK := start == 0 || !isASCIIAlphaByte(low[start-1])
		rightOK := end == len(low) || !isASCIIAlphaByte(low[end])
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// pickPrimarySubtitleSurface picks the cleanest full title candidate for subtitle
// analysis, skipping co-author brackets and preserving full untrunctated titles.
func pickPrimarySubtitleSurface(query ParsedQuery) string {
	var chosen string
	var chosenKey string
	for i, c := range query.Candidates {
		if i >= 4 {
			break
		}
		if isCoAuthorBracket(c) || strings.ContainsAny(c, "×✕") {
			continue
		}
		s := stripSubtitleSurfaceNoise(c)
		if s == "" {
			continue
		}
		k := NormalizeMatchKey(s)
		if k == "" {
			continue
		}
		if chosen == "" {
			chosen = s
			chosenKey = k
			continue
		}
		// Prefer a longer prefix extension of the first candidate (protects against any truncated stem).
		if len([]rune(k)) > len([]rune(chosenKey)) && strings.HasPrefix(k, chosenKey) {
			chosen = s
			chosenKey = k
		}
	}
	if chosen != "" {
		return chosen
	}
	return stripSubtitleSurfaceNoise(query.Raw)
}

func analyzeSubtitleQuery(query ParsedQuery) subtitleQueryContext {
	var ctx subtitleQueryContext
	surf := pickPrimarySubtitleSurface(query)
	if surf == "" {
		return ctx
	}
	fullKey := NormalizeMatchKey(normalizeNoToZhi(surf))
	if len([]rune(fullKey)) < 4 {
		return ctx
	}
	ctx.fullRaw = surf
	ctx.fullKey = fullKey

	// Fast path: check unseparated CJK arc suffix ending in 篇 / 之章 / 之卷.
	normSurf := normalizeNoToZhi(surf)
	if strings.HasSuffix(normSurf, "篇") || strings.HasSuffix(normSurf, "之章") || strings.HasSuffix(normSurf, "之卷") {
		ctx.hasArcSuffix = true
	}

	// 1. Check exclamation split: "<Left>[!！]<Right>" (excluding trailing "Title!")
	if bangIdx := strings.IndexAny(surf, "!！"); bangIdx > 0 {
		sepLen := 1
		if surf[bangIdx] != '!' {
			sepLen = len("！")
		}
		left := strings.TrimSpace(surf[:bangIdx])
		right := strings.TrimSpace(strings.TrimLeft(surf[bangIdx+sepLen:], "!！ \t　"))
		leftHan := extractHanRunes(left)
		leftKey := NormalizeMatchKey(normalizeNoToZhi(left))
		rightHan := extractHanRunes(right)
		// Skip mid-sentence light-novel exclamations ("...！？... 完结篇 暗夜终章") where
		// the right side is itself a long multi-clause continuation (>10 Han chars) so the
		// rightmost subtitle separator in step 2 isolates the true trailing subtitle.
		// For pure-Latin left stems (e.g. "Oui Chef！是的主廚！", "SPARK！～火花～"), require
		// an explicit arc/spinoff suffix on right so bilingual "English! ChineseTitle" pairs
		// are never mistaken for missing subtitles.
		rightIsExplicitArc := isIndependentCJKArcTail(right) || spinoffMarkerRe.MatchString(right)
		if (len([]rune(leftHan)) >= 2 || (len([]rune(leftKey)) >= 3 && (hasKanaRunes(left) || rightIsExplicitArc))) &&
			len([]rune(rightHan)) >= 2 && len([]rune(rightHan)) <= 10 && !isNonSubtitleNoiseSegment(right) {
			// Distinguish leading generation prefix (e.g. "活力!闹剧一家": short 2-3 Han prefix,
			// right side is NOT a chapter/arc suffix) vs "Stem! SubTitle" (e.g. "守护星月！解印之章",
			// "BLAME! 失落的星海回廊").
			rightNorm := normalizeNoToZhi(right)
			rightIsArc := strings.HasSuffix(rightNorm, "篇") || strings.HasSuffix(rightNorm, "之章") || strings.HasSuffix(rightNorm, "之卷")
			if !rightIsArc && len([]rune(leftHan)) >= 2 && len([]rune(leftHan)) <= 3 && len([]rune(rightHan)) >= len([]rune(leftHan)) {
				ctx.genPrefixRaw = left
				ctx.genPrefixHan = leftHan
				ctx.genBaseKey = NormalizeMatchKey(rightNorm)
			} else {
				ctx.stemRaw = left
				ctx.stemKey = leftKey
				ctx.stemHanKey = leftHan
				ctx.stemLatinCore = extractDistinctLatinCore(left)
				ctx.subRaw = right
				ctx.subHanKey = rightHan
			}
			return ctx
		}
	}

	// 2. Check explicit subtitle separators (rightmost valid split so "新‧暗影行者 终结篇"
	// splits into ("新‧暗影行者", "终结篇") rather than ("新", "暗影行者 终结篇")).
	type splitCand struct {
		pos    int
		sepLen int
	}
	var bestSplit *splitCand
	runes := []rune(surf)
	byteOffsets := make([]int, len(runes)+1)
	off := 0
	for i, r := range runes {
		byteOffsets[i] = off
		off += len(string(r))
	}
	byteOffsets[len(runes)] = off

	isSubSep := func(r rune) bool {
		switch r {
		case '‧', '·', '・', ':', '：', '—', '–', '－', '-', '~', '～', ' ', '\t', '　':
			return true
		}
		return false
	}
	for i := len(runes) - 1; i >= 1; i-- {
		if !isSubSep(runes[i]) {
			continue
		}
		// Collapse consecutive separator runes.
		j := i
		for j > 0 && isSubSep(runes[j-1]) {
			j--
		}
		left := strings.TrimSpace(surf[:byteOffsets[j]])
		right := strings.TrimSpace(surf[byteOffsets[i+1]:])
		if left == "" || right == "" {
			i = j
			continue
		}
		leftKey := NormalizeMatchKey(normalizeNoToZhi(left))
		if len([]rune(leftKey)) < 2 {
			i = j
			continue
		}
		leftHan := extractHanRunes(left)
		// Skip bilingual "English Title + Chinese Translation" splits where the left side has
		// zero Han characters, EXCEPT when left is a compact uppercase acronym ("XYZ 失乐园"),
		// left is a Japanese Kana title ("しゅばりえーる 失落的星海回廊"), or right carries an
		// explicit independent arc/spinoff suffix ("完结篇 / 外传 / 之章 / 之卷").
		if len([]rune(leftHan)) < 2 {
			rightStartsLatin := len(right) > 0 && isASCIIAlphaByte(right[0])
			isTildeSep := surf[byteOffsets[j]] == '~' || strings.HasPrefix(surf[byteOffsets[j]:], "～")
			isCompactAcronym := !isTildeSep && !rightStartsLatin && !strings.ContainsAny(left, " \t") && len(left) >= 2 && len(left) <= 4 && left == strings.ToUpper(left) && extractDistinctLatinCore(left) != ""
			isKanaStem := len([]rune(leftKey)) >= 3 && hasKanaRunes(left)
			isExplicitArcSub := !rightStartsLatin && len([]rune(leftKey)) >= 3 &&
				(isIndependentCJKArcTail(right) || spinoffMarkerRe.MatchString(right))
			if !isCompactAcronym && !isKanaStem && !isExplicitArcSub {
				i = j
				continue
			}
		}
		// Skip symmetric publisher cover taglines wrapped in matching dashes (e.g. "Title-封面宣传语-"),
		// checking query.Raw as well since cleanTitleSurface trims trailing '-'.
		if surf[byteOffsets[j]] == '-' {
			cleanRight := strings.TrimSuffix(right, "-")
			rawSimp := ToSimplified(query.Raw)
			if (strings.HasSuffix(right, "-") || strings.Contains(rawSimp, "-"+cleanRight+"-")) && !isIndependentCJKArcTail(cleanRight) {
				i = j
				continue
			}
		}
		if isNonSubtitleNoiseSegment(right) {
			i = j
			continue
		}
		rightHan := extractHanRunes(right)
		if len([]rune(rightHan)) < 2 {
			i = j
			continue
		}
		// Skip author-credit descriptive taglines (e.g. "Title -AuthorName漫画随笔集-").
		rightKey := NormalizeMatchKey(normalizeNoToZhi(right))
		isAuthorTagline := false
		for _, qa := range query.Authors {
			qak := NormalizeMatchKey(normalizeNoToZhi(qa))
			if len([]rune(qak)) >= 3 && qak != leftKey && qak != fullKey && strings.Contains(rightKey, qak) {
				isAuthorTagline = true
				break
			}
		}
		if isAuthorTagline {
			i = j
			continue
		}
		// Skip split when right side is clearly just a bilingual alias with >= 60% Han overlap with left
		// (e.g. "钢甲女警 钢甲女刑警").
		if hanRecall(rightHan, left) >= 0.60 {
			i = j
			continue
		}
		bestSplit = &splitCand{pos: byteOffsets[j], sepLen: byteOffsets[i+1] - byteOffsets[j]}
		break
	}
	if bestSplit != nil {
		left := strings.TrimSpace(surf[:bestSplit.pos])
		right := strings.TrimSpace(surf[bestSplit.pos+bestSplit.sepLen:])
		ctx.stemRaw = left
		ctx.stemKey = NormalizeMatchKey(normalizeNoToZhi(left))
		ctx.stemHanKey = extractHanRunes(left)
		ctx.stemLatinCore = extractDistinctLatinCore(left)
		ctx.subRaw = right
		ctx.subHanKey = extractHanRunes(right)
	}
	return ctx
}

// findFullTitleForTruncatedStem reports whether a Head A micro-model span (e.g. "幻兽图鉴"
// or "特训导师XYZ") was stripped of a genuine non-edition subtitle or independent CJK arc
// suffix ("星影之卷" / "遗落的星城" / "幻梦篇" / "终结篇") present in baseCandidates, returning
// the matching untruncated full title from baseCandidates so Head A's bracket choice is kept.
func findFullTitleForTruncatedStem(shortCand string, baseCandidates []string) string {
	sk := NormalizeMatchKey(normalizeNoToZhi(shortCand))
	sLen := len([]rune(sk))
	if sLen < 2 {
		return ""
	}
	for _, bc := range baseCandidates {
		if isCoAuthorBracket(bc) || strings.ContainsAny(bc, "×✕") {
			continue
		}
		surf := stripSubtitleSurfaceNoise(bc)
		if surf == "" {
			continue
		}
		bk := NormalizeMatchKey(normalizeNoToZhi(surf))
		bLen := len([]rune(bk))
		if bLen <= sLen || !strings.HasPrefix(bk, sk) {
			continue
		}
		tail := bk[len(sk):]
		if isIndependentCJKArcTail(tail) {
			return bc
		}
		// Prevent Head A from stripping a trailing sequel numeral (e.g. "都市怪谈报II" -> "都市怪谈报").
		if extractTrailingSequelGen(shortCand) == 0 && extractTrailingSequelGen(bc) >= 2 {
			return bc
		}
		subCtx := analyzeSubtitleQuery(ParsedQuery{Raw: surf, Candidates: []string{surf}})
		if subCtx.subHanKey != "" && subCtx.stemKey == sk && hanRecall(subCtx.subHanKey, shortCand) < 0.50 {
			return bc
		}
	}
	return ""
}

func isTruncatedParentStemOfFullTitle(shortCand string, baseCandidates []string) bool {
	return findFullTitleForTruncatedStem(shortCand, baseCandidates) != ""
}

// candidateIsSubtitleParentHijack reports whether a candidate is merely a bare parent
// series hijacking a query that carries a non-edition subtitle, leading exclamation
// generation modifier, or trailing independent CJK arc suffix.
func candidateIsSubtitleParentHijack(subCtx subtitleQueryContext, cand SubjectCandidate) bool {
	if !subCtx.active() {
		return false
	}
	// If the analyzed surface actually came from an author bracket matching cand's own authors
	// (e.g. "[AuthorA AuthorB][Title]"), never treat it as a missing subtitle.
	for _, ca := range cand.Authors {
		if (subCtx.subRaw != "" && authorsMatch(subCtx.subRaw, ca.Name)) ||
			(subCtx.stemRaw != "" && authorsMatch(subCtx.stemRaw, ca.Name)) {
			return false
		}
	}
	var surfParts []string
	var candKeys []string
	addSurf := func(raw string) {
		ns := normalizeNoToZhi(raw)
		if ns == "" {
			return
		}
		surfParts = append(surfParts, ns)
		if ck := NormalizeMatchKey(ns); ck != "" {
			candKeys = appendUniqueText(candKeys, ck)
		}
		if rk := romanFoldTitleKey(ns); rk != "" {
			candKeys = appendUniqueText(candKeys, rk)
		}
		if strings.ContainsAny(ns, "版传傳外番特全") {
			if noEd := NormalizeMatchKey(editionRe.ReplaceAllString(ns, " ")); noEd != "" {
				candKeys = appendUniqueText(candKeys, noEd)
			}
		}
	}
	addSurf(cand.NameCN)
	addSurf(cand.Name)
	for _, alt := range cand.AlternateTitles {
		for _, part := range SplitSafeAliases(alt.Title) {
			addSurf(part)
		}
	}
	if len(candKeys) == 0 {
		return false
	}
	candAllSurface := strings.Join(surfParts, " ")

	fullRunes := len([]rune(subCtx.fullKey))
	subMissingFromCand := subCtx.subHanKey != "" && hanRecallIgnoringDe(subCtx.subHanKey, candAllSurface) < 0.50
	// If any candidate title already covers >= 80% of the full query key with strong match
	// (including cross-script LCP transliteration such as "舞勇传卡塔卡塔" <-> "舞勇传KATAKATA"),
	// it is NOT a bare parent stem — EXCEPT when the candidate is strictly shorter than a
	// long light-novel query and completely omits an explicit non-edition subtitle tail.
	for _, ck := range candKeys {
		if ck == subCtx.fullKey {
			return false
		}
		cLen := len([]rune(ck))
		if fullRunes > 0 && float64(cLen)/float64(fullRunes) >= 0.80 {
			if strings.HasPrefix(ck, subCtx.fullKey) {
				return false
			}
			if !subMissingFromCand && (strings.HasPrefix(subCtx.fullKey, ck) || charMultisetF1(subCtx.fullKey, ck) >= 0.80) {
				return false
			}
			if lcpSc, _, _, crossS := lcpTitleSimilarity(subCtx.fullKey, ck); lcpSc > 0 && crossS {
				return false
			}
		}
	}

	// 1. Explicit non-edition SubTitle missing from candidate
	if subCtx.subHanKey != "" {
		if hanRecallIgnoringDe(subCtx.subHanKey, candAllSurface) < 0.50 {
			return true
		}
	}

	// 2. Exclamation leading generation prefix missing or conflicting (e.g. "活力!" vs bare or "元初!")
	if subCtx.genPrefixHan != "" {
		rec := hanRecall(subCtx.genPrefixHan, candAllSurface)
		if len([]rune(subCtx.genPrefixHan)) <= 2 {
			if rec < 0.99 {
				return true
			}
		} else if rec < 0.50 {
			return true
		}
	}

	// 3. Unseparated CJK arc suffix missing from bare prefix parent (e.g. "深渊王女" vs "深渊王女幻梦篇")
	if subCtx.hasArcSuffix && fullRunes >= 5 {
		for _, ck := range candKeys {
			cLen := len([]rune(ck))
			if cLen < 2 || float64(cLen)/float64(fullRunes) >= 0.80 {
				continue
			}
			if strings.HasPrefix(subCtx.fullKey, ck) {
				tail := subCtx.fullKey[len(ck):]
				if isIndependentCJKArcTail(tail) && hanRecall(tail, candAllSurface) < 0.50 {
					return true
				}
			}
		}
	}
	return false
}

// subtitleInfixMatchScore scores a genuine sub-series candidate whose title matches
// both the query's parent Stem (including distinct Latin acronym cores such as "XYZ")
// and >= 60% of the SubTitle Han characters (with の -> 之 folded), even when the
// Bangumi entry inserts an English infix between Stem and SubTitle.
func subtitleInfixMatchScore(subCtx subtitleQueryContext, cand SubjectCandidate) (score float64, stemHit bool, subRecall float64) {
	if subCtx.subHanKey == "" {
		return 0, false, 0
	}
	var surfaces []string
	if s := normalizeNoToZhi(cand.NameCN); s != "" {
		surfaces = append(surfaces, s)
	}
	if s := normalizeNoToZhi(cand.Name); s != "" {
		surfaces = append(surfaces, s)
	}
	for _, alt := range cand.AlternateTitles {
		for _, part := range SplitSafeAliases(alt.Title) {
			if s := normalizeNoToZhi(part); s != "" {
				surfaces = append(surfaces, s)
			}
		}
	}
	if len(surfaces) == 0 {
		return 0, false, 0
	}

	bestSubRec := 0.0
	anyStem := false
	for _, surf := range surfaces {
		ck := NormalizeMatchKey(surf)
		if ck == "" {
			continue
		}
		sHit := false
		if subCtx.stemKey != "" && len([]rune(subCtx.stemKey)) >= 2 && strings.Contains(ck, subCtx.stemKey) {
			sHit = true
		} else if len([]rune(subCtx.stemHanKey)) >= 3 && hanRecall(subCtx.stemHanKey, surf) >= 0.75 {
			sHit = true
		} else if subCtx.stemLatinCore != "" && hasBoundedLatinToken(surf, subCtx.stemLatinCore) {
			sHit = true
		}
		if !sHit {
			continue
		}
		rec := hanRecallIgnoringDe(subCtx.subHanKey, surf)
		if rec >= 0.60 {
			anyStem = true
			if rec > bestSubRec {
				bestSubRec = rec
			}
		}
	}
	if !anyStem || bestSubRec < 0.60 {
		return 0, false, 0
	}
	return 0.72 + 0.14*bestSubRec, true, bestSubRec
}

// candidateRealCreatorMatchPrecision counts how many distinct non-publisher,
// non-magazine human creators on cand are matched by effQAuthorRaw, enabling clean
// solo-author precision tie-breaking against co-authored spin-offs.
func candidateRealCreatorMatchPrecision(effQAuthorRaw []string, cand SubjectCandidate) (matched int, total int) {
	if len(effQAuthorRaw) == 0 || len(cand.Authors) == 0 {
		return 0, 0
	}
	seenKeys := make(map[string]bool, len(cand.Authors))
	var realCreators []string
	for _, a := range cand.Authors {
		an := strings.TrimSpace(a.Name)
		if an == "" {
			continue
		}
		simp := ToSimplified(an)
		if matchPublisher(simp) != "" || nonCreatorCreditRe.MatchString(simp) {
			continue
		}
		k := NormalizeMatchKey(simp)
		if len([]rune(k)) < 2 || seenKeys[k] {
			continue
		}
		seenKeys[k] = true
		realCreators = append(realCreators, an)
	}
	if len(realCreators) == 0 {
		return 0, 0
	}
	// Deduplicate cross-script aliases of the same person when another entry matches the same query author.
	// If all real creator strings match at least one query author, total == matched.
	for _, rc := range realCreators {
		hit := false
		for _, qa := range effQAuthorRaw {
			if authorsMatch(qa, rc) {
				hit = true
				break
			}
		}
		if hit {
			matched++
		}
	}
	return matched, len(realCreators)
}
