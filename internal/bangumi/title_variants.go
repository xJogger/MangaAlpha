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
		if k0 != "" && k1 != "" && (strings.HasPrefix(k0, k1) || strings.HasPrefix(k1, k0)) {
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
	if pub := strings.TrimSpace(publisher); pub != "" {
		add(pub)
		trimmedPub := strings.TrimSuffix(strings.TrimSuffix(ToSimplified(pub), "出版社"), "出版")
		add(trimmedPub)
	}
	return out
}
