package extmeta

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

var (
	galleryTitleCredit   = regexp.MustCompile(`^(?:\[[^\[\]]*\]|【[^【】]*】|［[^［］]*］)`)
	galleryTitleEvent    = regexp.MustCompile(`(?i)^[（(]\s*(?:c\s*[0-9]+|comiket|comic\s*market|comic\s*1|comitia|comic\s*city|sunshine\s*creation|コミケ|コミックマーケット|コミティア|例大祭|紅楼夢|紅樓夢|砲雷撃戦|歌姫庭園)[^()（）]*[)）]`)
	galleryTitleTail     = regexp.MustCompile(`(?:\[([^\[\]]*)\]|【([^【】]*)】|［([^［］]*)］)$`)
	galleryChineseMarker = regexp.MustCompile(`(?i)(?:[\[【［]\s*(?:chinese\b|中国翻訳|中国翻译|中國翻譯|中国語|中國語|中文|中译|中譯)|汉化|漢化)`)
	galleryTitleEdition  = regexp.MustCompile(`(?i)^(?:digital|decensored|uncensored|censored|ongoing|complete[d]?|revised|raw|english|japanese|korean|translated|dl\s*版|無修正|无修正|修正版|电子版|電子版|漢化版|汉化版)(?:\s|$)`)
	galleryTitleVolume   = regexp.MustCompile(`(?i)^(?:[0-9]|第[\p{N}一二三四五六七八九十]+|vol(?:\b|[0-9])|ch(?:\b|[0-9])|chapter\b|part\b|前[編篇]|中[編篇]|後[編篇]|后[编篇]|番外|外[伝傳传]|[上下][巻卷冊册]|bonus\b|extra\b|omake\b|[~～])`)
)

func hanWithoutKana(value string) bool {
	hasHan := false
	for _, r := range value {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana) {
			return false
		}
		hasHan = hasHan || unicode.Is(unicode.Han, r)
	}
	return hasHan
}

func stripGalleryCredits(raw string) string {
	title := strings.TrimSpace(raw)
	var fallback string
	for {
		credit := galleryTitleCredit.FindString(title)
		if credit == "" {
			credit = galleryTitleEvent.FindString(title)
		}
		if credit == "" {
			break
		}
		if inner := strings.TrimSpace(strings.Trim(credit, "[]【】［］()（）")); inner != "" &&
			!galleryChineseMarker.MatchString(credit) && !galleryTitleEdition.MatchString(inner) {
			fallback = inner
		}
		title = strings.TrimSpace(strings.TrimPrefix(title, credit))
	}
	return firstNonEmpty(title, fallback, raw)
}

func cleanGalleryDisplayTitle(raw string) string {
	title := stripGalleryCredits(raw)
	// An unlabelled suffix can be a subtitle or a group name. Strip it only
	// when an adjacent language marker identifies the trailing release credits.
	end, pending := title, false
	for {
		tail := galleryTitleTail.FindStringSubmatch(end)
		if tail == nil {
			break
		}
		label := firstNonEmpty(tail[1:]...)
		before := strings.TrimSpace(strings.TrimSuffix(end, tail[0]))
		if before == "" || galleryTitleVolume.MatchString(label) {
			break
		}
		switch {
		case galleryChineseMarker.MatchString(tail[0]), isGalleryLanguageLabel(label):
			title, pending = before, false
		case galleryTitleEdition.MatchString(label):
			if !pending {
				title = before
			}
		default:
			pending = true
		}
		end = before
	}
	parts := strings.FieldsFunc(title, func(r rune) bool { return r == '|' || r == '｜' })
	for _, part := range parts {
		if hanWithoutKana(part) {
			return strings.TrimSpace(part)
		}
	}
	if len(parts) > 1 {
		return strings.TrimSpace(firstNonEmpty(parts...))
	}
	return strings.TrimSpace(title)
}

func isGalleryLanguageLabel(label string) bool {
	switch strings.ToLower(label) {
	case "english", "japanese", "korean", "translated":
		return true
	}
	return false
}

func galleryHasChineseMarker(title, jpn string) bool {
	return galleryChineseMarker.MatchString(title) || galleryChineseMarker.MatchString(jpn)
}

func galleryHasChineseTag(tags []string) bool {
	for _, tag := range tags {
		if strings.EqualFold(strings.TrimSpace(tag), "language:chinese") {
			return true
		}
	}
	return false
}

func galleryDisplayTitles(mode, localName, rawTitle, rawJPN string, chineseTag bool) (string, []database.AlternateTitle) {
	var title, projected string
	switch mode {
	case "jpn_raw":
		title = firstNonEmpty(rawJPN, rawTitle)
	case "en_raw":
		title = firstNonEmpty(rawTitle, rawJPN)
	default:
		cleanTitle, cleanJPN := cleanGalleryDisplayTitle(rawTitle), cleanGalleryDisplayTitle(rawJPN)
		chinese := chineseTag || galleryHasChineseMarker(rawTitle, rawJPN)
		switch {
		case hanWithoutKana(cleanJPN):
			title = cleanJPN
		case hanWithoutKana(cleanTitle):
			title = cleanTitle
		default:
			title = firstNonEmpty(cleanJPN, cleanTitle)
		}
		if !chinese && !hanWithoutKana(title) && hanWithoutKana(stripGalleryCredits(localName)) {
			projected, title = title, strings.TrimSpace(localName)
		}
	}
	var aliases []database.AlternateTitle
	for _, alt := range []database.AlternateTitle{
		{Label: "主标题原文", Title: rawTitle},
		{Label: "副标题原文", Title: rawJPN},
		{Title: projected},
	} {
		if strings.TrimSpace(alt.Title) != "" && alt.Title != title {
			aliases = mergeGalleryAliases(aliases, []database.AlternateTitle{alt})
		}
	}
	return title, aliases
}

func mergeGalleryAliases(existing, additional []database.AlternateTitle) []database.AlternateTitle {
	for _, alt := range additional {
		duplicate := false
		for _, item := range existing {
			if item.Title == alt.Title {
				duplicate = true
				break
			}
		}
		if !duplicate {
			existing = append(existing, alt)
		}
	}
	return existing
}

type microGalleryParts struct {
	titles       []string
	altTitles    []string
	authors      []string
	parodyParens []string
}

func appendUniqueMicroText(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return list
	}
	for _, existing := range list {
		if strings.EqualFold(existing, item) {
			return list
		}
	}
	return append(list, item)
}

func isMicroMagazineIssueToken(raw string) bool {
	if _, ok := bangumi.ExtractMagazineIssue(raw); ok {
		return true
	}
	if _, ok := bangumi.ExtractMagazineIssue("M " + raw); ok {
		return true
	}
	return false
}

func matchesOutsideParenInner(token string, parenInners []string) bool {
	tk := cjk.ExactTitleKey(token)
	if tk == "" {
		return false
	}
	lowerTok := strings.ToLower(token)
	for _, inner := range parenInners {
		if ik := cjk.ExactTitleKey(inner); ik != "" && (ik == tk || strings.Contains(ik, tk)) {
			return true
		}
		if strings.Contains(strings.ToLower(inner), lowerTok) {
			return true
		}
	}
	return false
}

// stripUnpairedEdgeBrackets removes only unpaired leading/trailing bracket characters
// (e.g. "日本語]" -> "日本語", "[中国語" -> "中国語") while keeping valid paired brackets
// intact (e.g. "苍穹物语 (前篇)").
func stripUnpairedEdgeBrackets(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.ContainsAny(s, "[【［(（]】］)）") {
		return s
	}
	openToClose := func(r rune) (rune, bool) {
		switch r {
		case '[':
			return ']', true
		case '【':
			return '】', true
		case '［':
			return '］', true
		case '(':
			return ')', true
		case '（':
			return '）', true
		default:
			return 0, false
		}
	}
	isClose := func(r rune) bool {
		switch r {
		case ']', '】', '］', ')', '）':
			return true
		default:
			return false
		}
	}
	runes := []rune(s)
	matched := make([]bool, len(runes))
	type stackItem struct {
		idx   int
		close rune
	}
	var stack []stackItem
	for i, r := range runes {
		if closeR, ok := openToClose(r); ok {
			stack = append(stack, stackItem{idx: i, close: closeR})
		} else if isClose(r) {
			for j := len(stack) - 1; j >= 0; j-- {
				if stack[j].close == r {
					matched[stack[j].idx] = true
					matched[i] = true
					stack = stack[:j]
					break
				}
			}
		}
	}
	start, end := 0, len(runes)
	for start < end {
		r := runes[start]
		if unicode.IsSpace(r) {
			start++
			continue
		}
		_, isOpen := openToClose(r)
		if !matched[start] && (isOpen || isClose(r)) {
			start++
			continue
		}
		break
	}
	for end > start {
		r := runes[end-1]
		if unicode.IsSpace(r) {
			end--
			continue
		}
		_, isOpen := openToClose(r)
		if !matched[end-1] && (isOpen || isClose(r)) {
			end--
			continue
		}
		break
	}
	if start == 0 && end == len(runes) {
		return s
	}
	return string(runes[start:end])
}

// enrichGalleryPartsWithMicro extracts supplemental titles, alt-titles, authors/circles,
// and parenthesized non-issue parody context via bangumi.DefaultMicroEngine() when available.
// Returns (zero, false) with zero allocation when no micro engine is loaded.
func enrichGalleryPartsWithMicro(raw string) (microGalleryParts, bool) {
	eng := bangumi.DefaultMicroEngine()
	if eng == nil {
		return microGalleryParts{}, false
	}
	cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
	if cleaned == "" {
		return microGalleryParts{}, false
	}
	if strippedCatalog, _, ok := bangumi.StripStructuredCatalogPrefix(cleaned); ok {
		cleaned = strippedCatalog
	}
	res := eng.ParseFilename(cleaned)
	var out microGalleryParts
	cleanMicroTitle := func(rawTitle string) (string, bool) {
		if bangumi.HasCrossingBrackets(rawTitle) {
			return "", false
		}
		t := stripUnpairedEdgeBrackets(rawTitle)
		if t == "" || bangumi.HasUnbalancedOrCrossingBrackets(t) || bangumi.IsNoiseBracket(t) || bangumi.IsNoiseBracketFragment(cleaned, t) || isGalleryTwoDigitDate(t) {
			return "", false
		}
		if _, pure := classifyReleaseModifier(t); pure {
			return "", false
		}
		return t, true
	}
	var bareBilingualKeys map[string]struct{}
	if strings.ContainsAny(cleaned, "|｜") && !strings.ContainsAny(cleaned, "[]【】()（）") {
		bareBilingualKeys = make(map[string]struct{}, 4)
		for _, part := range splitGalleryBilingualParts(cleaned) {
			if k := cjk.ExactTitleKey(part); k != "" {
				bareBilingualKeys[k] = struct{}{}
			}
		}
	}
	cleanMicroCreator := func(rawCreator string) (string, bool) {
		if bangumi.HasCrossingBrackets(rawCreator) {
			return "", false
		}
		a := stripUnpairedEdgeBrackets(rawCreator)
		if a == "" || bangumi.HasUnbalancedOrCrossingBrackets(a) || bangumi.IsNoiseBracketFragment(cleaned, a) || isGalleryTwoDigitDate(a) {
			return "", false
		}
		if len(bareBilingualKeys) > 0 {
			if _, isBilingualHalf := bareBilingualKeys[cjk.ExactTitleKey(a)]; isBilingualHalf {
				return "", false
			}
		}
		if _, pure := classifyReleaseModifier(a); pure {
			return "", false
		}
		return a, true
	}
	for _, t := range res.Titles {
		if clean, ok := cleanMicroTitle(t); ok {
			out.titles = appendUniqueMicroText(out.titles, clean)
		}
	}
	for _, alt := range res.AltTitles {
		if clean, ok := cleanMicroTitle(alt); ok {
			out.altTitles = appendUniqueMicroText(out.altTitles, clean)
		}
	}
	for _, a := range res.Authors {
		if clean, ok := cleanMicroCreator(a); ok {
			out.authors = appendUniqueMicroText(out.authors, clean)
		}
	}
	for _, pub := range res.Publishers {
		if clean, ok := cleanMicroCreator(pub); ok {
			out.authors = appendUniqueMicroText(out.authors, clean)
		}
	}
	if len(res.Parodies) > 0 {
		outsideSquare := gallerySquareBracketRe.ReplaceAllString(cleaned, " ")
		outsideNoParens := strings.TrimSpace(galleryParenGroupRe.ReplaceAllString(outsideSquare, " "))
		var parenInners []string
		if cjk.ExactTitleKey(outsideNoParens) != "" {
			for _, m := range galleryParenGroupRe.FindAllStringSubmatch(outsideSquare, -1) {
				if inner := firstNonEmpty(m[1], m[2]); inner != "" && !slices.Contains(parenInners, inner) {
					parenInners = append(parenInners, inner)
				}
			}
		}
		if len(parenInners) > 0 {
			for _, p := range res.Parodies {
				if bangumi.HasUnbalancedOrCrossingBrackets(p) {
					continue
				}
				p = strings.TrimSpace(p)
				if p == "" || isGalleryNoiseParen(p) || isMicroMagazineIssueToken(p) || galleryTitleEvent.MatchString("("+p+")") {
					continue
				}
				if !matchesOutsideParenInner(p, parenInners) {
					continue
				}
				out.parodyParens = appendUniqueMicroText(out.parodyParens, p)
			}
		}
	}
	if len(out.titles) == 0 && len(out.altTitles) == 0 && len(out.authors) == 0 && len(out.parodyParens) == 0 {
		return microGalleryParts{}, false
	}
	return out, true
}
