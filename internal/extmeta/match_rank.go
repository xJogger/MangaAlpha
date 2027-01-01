package extmeta

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	matchTierIssueConflict  = 1 // Issue conflict fallback (both sides specify differing YYYY-MM)
	matchTierFuzzy          = 2 // Prefix / contains / FTS hit without issue conflict
	matchTierCoreExact      = 3 // Core exact match without issue conflict
	matchTierCoreIssueExact = 4 // Core exact match WITH matching explicit magazine YYYY-MM issue
	matchTierExactRaw       = 5 // Tier 1: Archive-ext-stripped full input == full title / title_jpn (or title_alt)
	matchTierDirectID       = 6 // Direct numeric ID / token / URL lookup (manual SearchCandidates)
)

// StripArchiveExt removes a single trailing known comic/ebook archive extension
// case-insensitively, preferring ".kepub.epub" first.
func StripArchiveExt(raw string) string {
	return bangumi.StripArchiveExt(raw)
}

type sidecarSearchPlan struct {
	rawInputs        []string
	exactRawKeys     map[string]bool
	queryCoreKeys    []string
	primaryCoreKeys  []string
	primaryCoreRaw   []string
	parenContextKeys []string
	parenContextRaw  []string
	allQueryKeys     map[string]string
	orderedQueries   []string
	authorKeys       []string
	authorRaw        []string
	artistKeys       []string
	artistRaw        []string
	queryIssue       bangumi.MagazineIssue
	hasQueryIssue    bool
	westernYear      int
	hasWesternYear   bool
	queryMods        map[string]struct{}
}

func (p sidecarSearchPlan) isChapterInMagazine() bool {
	return len(p.primaryCoreKeys) > 0 && len(p.parenContextKeys) > 0
}

type openMetaScoreRow struct {
	title     string
	titleAlt  string
	origName  string
	altTitles []string
	authors   []string
	rating    float64
	hasCover  bool
}

type openMetaMatch struct {
	cores             []string
	authors           []string
	issues            []bangumi.MagazineIssue
	tier              int
	exactRaw          bool
	issueMatched      bool
	issueConflict     bool
	yearMatched       bool
	yearConflict      bool
	authorMatched     bool
	authorConflict    bool
	fileKeyMatchCount int
	modifierMatched   int
	modifierExtra     int
	rating            float64
	hasCover          bool
}

var (
	releaseBracketRe = regexp.MustCompile(`\[([^\[\]]+)\]|【([^【】]+)】|［([^［］]+)］`)
	galleryTailAllRe = regexp.MustCompile(`(?:\s*(?:\[[^\[\]]*\]|【[^【】]*】|［[^［］]*］))+\s*$`)
)

func (p *sidecarSearchPlan) addRecallQuery(q string, includeInScore bool) {
	q = strings.TrimSpace(q)
	key := cjk.ExactTitleKey(q)
	if key == "" {
		return
	}
	if _, exists := p.allQueryKeys[key]; !exists {
		p.orderedQueries = append(p.orderedQueries, q)
		if includeInScore {
			p.allQueryKeys[key] = q
		} else {
			// Track key to avoid duplicate recall runs without polluting fuzzy score keys.
			p.allQueryKeys[key] = ""
		}
	} else if includeInScore && p.allQueryKeys[key] == "" {
		p.allQueryKeys[key] = q
	}
}

func (p *sidecarSearchPlan) addCoreKey(core string) {
	for _, k := range collectCoreKeys(core) {
		if !slices.Contains(p.queryCoreKeys, k) {
			p.queryCoreKeys = append(p.queryCoreKeys, k)
		}
	}
}

func (p *sidecarSearchPlan) addPrimaryCoreKey(core string) {
	if trimmed := strings.TrimSpace(core); trimmed != "" && !slices.Contains(p.primaryCoreRaw, trimmed) {
		p.primaryCoreRaw = append(p.primaryCoreRaw, trimmed)
	}
	for _, k := range collectCoreKeys(core) {
		if !slices.Contains(p.primaryCoreKeys, k) {
			p.primaryCoreKeys = append(p.primaryCoreKeys, k)
		}
		if !slices.Contains(p.queryCoreKeys, k) {
			p.queryCoreKeys = append(p.queryCoreKeys, k)
		}
	}
}

func (p *sidecarSearchPlan) addParenContext(rawParen string) {
	rawParen = strings.TrimSpace(rawParen)
	if rawParen == "" {
		return
	}
	if !slices.Contains(p.parenContextRaw, rawParen) {
		p.parenContextRaw = append(p.parenContextRaw, rawParen)
	}
	for _, k := range collectCoreKeys(rawParen) {
		if !slices.Contains(p.parenContextKeys, k) {
			p.parenContextKeys = append(p.parenContextKeys, k)
		}
	}
}

func (p *sidecarSearchPlan) addAuthorKeys(keys []string) {
	for _, k := range keys {
		if k != "" && !slices.Contains(p.authorKeys, k) {
			p.authorKeys = append(p.authorKeys, k)
		}
	}
}

func (p *sidecarSearchPlan) addArtistKeys(keys []string) {
	for _, k := range keys {
		if k != "" && !slices.Contains(p.artistKeys, k) {
			p.artistKeys = append(p.artistKeys, k)
		}
	}
}

func addRawCreators(dst *[]string, vals []string) {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		vk := cjk.ExactTitleKey(v)
		if v == "" || vk == "" {
			continue
		}
		replaced := false
		dup := false
		for i, existing := range *dst {
			if cjk.ExactTitleKey(existing) == vk {
				dup = true
				// Prefer spaced/unfolded surface when both map to the same normalized key.
				if len(v) > len(existing) {
					(*dst)[i] = v
					replaced = true
				}
				break
			}
		}
		if !dup && !replaced {
			*dst = append(*dst, v)
		}
	}
}

func collectDerivedRawInputCores(cleanedTitles []string, gallery bool) map[string]bool {
	derivedCores := make(map[string]bool)
	for _, t := range cleanedTitles {
		tk := cjk.ExactTitleKey(t)
		if !strings.ContainsAny(t, "[【(（［") {
			if gallery {
				recordNonSelfKeys(derivedCores, tk, gallerySubtitleFragmentKeys(t, nil))
			}
			continue
		}
		if !gallery {
			core, _ := parseGalleryTitle(t)
			if ck := cjk.ExactTitleKey(core); ck != "" && ck != tk {
				derivedCores[ck] = true
			}
			continue
		}
		parts := parseGalleryTitleParts(t)
		for _, p := range parts.primaryParts {
			if ck := cjk.ExactTitleKey(p); ck != "" && ck != tk {
				derivedCores[ck] = true
			}
			recordNonSelfKeys(derivedCores, tk, gallerySubtitleFragmentKeys(p, nil))
		}
		for _, pc := range parts.parenContexts {
			recordNonSelfKeys(derivedCores, tk, galleryParenDerivedKeys(pc))
		}
	}
	return derivedCores
}

func recordNonSelfKeys(dst map[string]bool, selfKey string, keys []string) {
	for _, k := range keys {
		if k != "" && k != selfKey {
			dst[k] = true
		}
	}
}

func (p *sidecarSearchPlan) initRawInputs(cleanedTitles, explicitRawInputs []string, gallery bool) {
	if len(explicitRawInputs) > 0 {
		for _, raw := range explicitRawInputs {
			cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
			if cleaned != "" && !slices.Contains(p.rawInputs, cleaned) {
				p.rawInputs = append(p.rawInputs, cleaned)
			}
		}
		return
	}
	derivedCores := collectDerivedRawInputCores(cleanedTitles, gallery)
	for _, t := range cleanedTitles {
		tk := cjk.ExactTitleKey(t)
		if tk != "" && !derivedCores[tk] && !slices.Contains(p.rawInputs, t) {
			p.rawInputs = append(p.rawInputs, t)
		}
	}
	if len(p.rawInputs) == 0 && len(cleanedTitles) > 0 {
		p.rawInputs = append(p.rawInputs, cleanedTitles[0])
	}
}

func findFirstWesternYear(lists ...[]string) (int, bool) {
	for _, list := range lists {
		for _, s := range list {
			if y, ok := extractWesternLaunchYear(s); ok {
				return y, true
			}
		}
	}
	return 0, false
}

func findFirstMagazineIssue(lists ...[]string) (bangumi.MagazineIssue, bool) {
	for _, list := range lists {
		for _, s := range list {
			if issue, ok := bangumi.ExtractMagazineIssue(s); ok {
				return issue, true
			}
		}
	}
	return bangumi.MagazineIssue{}, false
}

func (p *sidecarSearchPlan) populateRawKeysAndHints(cleanedTitles []string, gallery bool) {
	for _, raw := range p.rawInputs {
		if k := cjk.ExactTitleKey(raw); k != "" {
			p.exactRawKeys[k] = true
		}
		if !gallery {
			p.recordWesternExactRawKeys(raw)
		}
	}
	if !gallery {
		p.westernYear, p.hasWesternYear = findFirstWesternYear(p.rawInputs, cleanedTitles)
	}
	p.queryIssue, p.hasQueryIssue = findFirstMagazineIssue(p.rawInputs, cleanedTitles)
}

func (p *sidecarSearchPlan) recordWesternExactRawKeys(raw string) {
	tagStripped := stripWesternReleaseTagsOnly(raw)
	if tagStripped == "" {
		return
	}
	if k := cjk.ExactTitleKey(tagStripped); k != "" {
		p.exactRawKeys[k] = true
	}
	if volStripped := stripWesternVolumeMarker(tagStripped); volStripped != "" {
		if k := cjk.ExactTitleKey(volStripped); k != "" {
			p.exactRawKeys[k] = true
		}
	}
}

func (p *sidecarSearchPlan) addIssueVariants(q string) {
	for _, variant := range bangumi.MagazineIssueQueryVariants(q) {
		p.addRecallQuery(variant, false)
	}
}

func (p *sidecarSearchPlan) processGalleryBracketedTitles(allSourceTitles []string, parenDerived, subtitleFragments map[string]bool) {
	// Pass 1: parse bracketed/parenthesized inputs first so parenthesized publication
	// sources stay strictly isolated in parenContextKeys and never leak into primaryCoreKeys.
	for _, title := range allSourceTitles {
		if !strings.ContainsAny(title, "[【(（［") {
			continue
		}
		p.addRecallQuery(title, true)
		parts := parseGalleryTitleParts(title)
		for _, part := range parts.primaryParts {
			p.addRecallQuery(part, true)
			p.addPrimaryCoreKey(part)
			p.addIssueVariants(part)
		}
		for _, part := range parts.primaryParts {
			for _, fk := range gallerySubtitleFragmentKeys(part, p.primaryCoreKeys) {
				subtitleFragments[fk] = true
			}
		}
		for _, pc := range parts.parenContexts {
			p.addParenContext(pc)
			p.addRecallQuery(pc, false)
			for _, dk := range galleryParenDerivedKeys(pc) {
				parenDerived[dk] = true
			}
		}
		p.addAuthorKeys(parts.authors)
		addRawCreators(&p.authorRaw, parts.rawAuthors)
		p.addArtistKeys(parts.artists)
		addRawCreators(&p.artistRaw, parts.rawArtists)
	}
}

func (p *sidecarSearchPlan) processGalleryUnbracketedTitles(allSourceTitles []string, parenDerived, subtitleFragments map[string]bool) {
	// Pass 2: process unbracketed titles, skipping any candidate derived solely from
	// parenthesized publication sources (such as "COMIC X-EROS #80", "COMIC X", "EROS #80")
	// and keeping ParseSeriesName subtitle fragments (or strict sub-keys of existing
	// primary cores) strictly out of primaryCoreKeys.
	for _, title := range allSourceTitles {
		if strings.ContainsAny(title, "[【(（［") {
			continue
		}
		tk := cjk.ExactTitleKey(title)
		if tk != "" && parenDerived[tk] && !slices.Contains(p.primaryCoreKeys, tk) {
			if slices.Contains(p.parenContextKeys, tk) {
				p.addRecallQuery(title, false)
			}
			continue
		}
		if tk != "" && !slices.Contains(p.primaryCoreKeys, tk) &&
			(subtitleFragments[tk] || isStrictSubKeyOfAny(tk, p.primaryCoreKeys)) {
			p.addRecallQuery(title, false)
			p.addCoreKey(title)
			continue
		}
		if len(p.primaryCoreKeys) > 0 && !slices.Contains(p.rawInputs, title) && bangumi.IsNoiseBracket(title) {
			continue
		}
		p.addRecallQuery(title, true)
		bilingualParts := splitGalleryBilingualParts(title)
		for _, part := range bilingualParts {
			p.addRecallQuery(part, true)
			p.addPrimaryCoreKey(part)
			p.addIssueVariants(part)
		}
		for _, part := range bilingualParts {
			for _, fk := range gallerySubtitleFragmentKeys(part, p.primaryCoreKeys) {
				subtitleFragments[fk] = true
			}
		}
	}
}

func (p *sidecarSearchPlan) processNonGalleryTitles(allSourceTitles []string) {
	for _, title := range allSourceTitles {
		p.addRecallQuery(title, true)
		if strings.ContainsAny(title, "[【(（［") {
			if core, _ := parseGalleryTitle(title); core != "" {
				p.addRecallQuery(core, true)
				p.addCoreKey(core)
				p.addIssueVariants(core)
			}
		} else {
			p.addCoreKey(title)
			p.addIssueVariants(title)
		}
		for _, wv := range cleanWesternComicTitleVariants(title) {
			p.addRecallQuery(wv, true)
			p.addCoreKey(wv)
		}
	}
}

func (p *sidecarSearchPlan) applyMicroEnrichment(cleanedTitles []string, gallery bool, parenDerived, subtitleFragments map[string]bool) {
	microInputs := p.rawInputs
	if len(microInputs) == 0 {
		microInputs = cleanedTitles
	}
	for _, raw := range microInputs {
		mp, ok := enrichGalleryPartsWithMicro(raw)
		if !ok {
			continue
		}
		rawIssue, hasRawIssue := bangumi.ExtractMagazineIssue(raw)
		for _, pc := range mp.parodyParens {
			pk := cjk.ExactTitleKey(pc)
			if pk != "" && slices.Contains(p.primaryCoreKeys, pk) {
				continue
			}
			p.addParenContext(pc)
			p.addRecallQuery(pc, false)
			if gallery {
				for _, dk := range galleryParenDerivedKeys(pc) {
					parenDerived[dk] = true
				}
			}
		}
		p.injectMicroTitles(mp.titles, rawIssue, hasRawIssue, gallery, parenDerived, subtitleFragments)
		p.injectMicroTitles(mp.altTitles, rawIssue, hasRawIssue, gallery, parenDerived, subtitleFragments)
		p.addAuthorKeys(titleKeys(mp.authors))
		addRawCreators(&p.authorRaw, mp.authors)
	}
}

func (p *sidecarSearchPlan) injectMicroTitles(
	vals []string,
	rawIssue bangumi.MagazineIssue,
	hasRawIssue, gallery bool,
	parenDerived, subtitleFragments map[string]bool,
) {
	for _, t := range vals {
		for _, part := range splitGalleryBilingualParts(t) {
			p.injectMicroTitlePart(part, rawIssue, hasRawIssue, gallery, parenDerived, subtitleFragments)
		}
	}
}

func (p *sidecarSearchPlan) injectMicroTitlePart(
	part string,
	rawIssue bangumi.MagazineIssue,
	hasRawIssue, gallery bool,
	parenDerived, subtitleFragments map[string]bool,
) {
	// Magazine issue guard: when the raw filename carries a specific
	// magazine issue (e.g. "COMIC BAVEL 2020年7月号"), never inject a
	// bare issueless magazine title ("COMIC BAVEL") into recall queries
	// or primaryCoreKeys, which would pull hundreds of wrong-issue entries.
	if hasRawIssue {
		if tIssue, ok := bangumi.ExtractMagazineIssue(part); !ok || tIssue != rawIssue {
			part = strings.TrimSpace(part) + " " + rawIssue.Key()
		}
	}
	pk := cjk.ExactTitleKey(part)
	if pk == "" {
		return
	}
	if slices.Contains(p.parenContextKeys, pk) || (gallery && parenDerived[pk] && !slices.Contains(p.primaryCoreKeys, pk)) {
		return
	}
	if gallery && !slices.Contains(p.primaryCoreKeys, pk) &&
		(subtitleFragments[pk] || isStrictSubKeyOfAny(pk, p.primaryCoreKeys)) {
		p.addRecallQuery(part, false)
		p.addCoreKey(part)
		return
	}
	p.addRecallQuery(part, true)
	if gallery {
		p.addPrimaryCoreKey(part)
	} else {
		p.addCoreKey(part)
	}
	p.addIssueVariants(part)
}

func buildSidecarSearchPlan(titles, authors []string, gallery bool, explicitRawInputs []string) sidecarSearchPlan {
	plan := sidecarSearchPlan{
		exactRawKeys: make(map[string]bool),
		allQueryKeys: make(map[string]string),
		authorKeys:   titleKeys(authors),
	}

	cleanedTitles := make([]string, 0, len(titles))
	for _, raw := range titles {
		if cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw)); cleaned != "" {
			cleanedTitles = append(cleanedTitles, cleaned)
		}
	}

	plan.initRawInputs(cleanedTitles, explicitRawInputs, gallery)
	plan.populateRawKeysAndHints(cleanedTitles, gallery)
	plan.queryMods = extractReleaseModifiers(plan.rawInputs...)
	addRawCreators(&plan.authorRaw, authors)

	// 1. Place full archive-ext-stripped raw inputs first so exact lookup always runs first.
	for _, raw := range plan.rawInputs {
		plan.addRecallQuery(raw, true)
	}

	// 2. Process all candidate titles, extracting gallery cores, canonical issue keys,
	//    and bidirectional magazine issue recall variants.
	allSourceTitles := make([]string, 0, len(plan.rawInputs)+len(cleanedTitles))
	allSourceTitles = append(allSourceTitles, plan.rawInputs...)
	allSourceTitles = append(allSourceTitles, cleanedTitles...)

	var (
		parenDerived      map[string]bool
		subtitleFragments map[string]bool
	)
	if gallery {
		parenDerived = make(map[string]bool)
		subtitleFragments = make(map[string]bool)
		plan.processGalleryBracketedTitles(allSourceTitles, parenDerived, subtitleFragments)
		plan.processGalleryUnbracketedTitles(allSourceTitles, parenDerived, subtitleFragments)
	} else {
		plan.processNonGalleryTitles(allSourceTitles)
	}

	// 3. Supplemental micro-model tokenization (1A): zero-overhead no-op when
	//    no MASM model is loaded; preserves exactRawKeys and primaryCoreKeys priority.
	if bangumi.DefaultMicroEngine() != nil {
		plan.applyMicroEnrichment(cleanedTitles, gallery, parenDerived, subtitleFragments)
	}

	return plan
}

func gallerySubtitleFragmentKeys(title string, excludeKeys []string) []string {
	parsed := bangumi.ParseSeriesName(title)
	if len(parsed.Candidates) <= 1 {
		return nil
	}
	var keys []string
	for _, cand := range parsed.Candidates[1:] {
		for _, k := range collectCoreKeys(cand) {
			if k == "" || slices.Contains(excludeKeys, k) || slices.Contains(keys, k) {
				continue
			}
			keys = append(keys, k)
		}
	}
	return keys
}

func isStrictSubKeyOfAny(key string, primaries []string) bool {
	if key == "" {
		return false
	}
	for _, pk := range primaries {
		if pk != key && strings.Contains(pk, key) {
			return true
		}
	}
	return false
}

func collectCoreKeys(cores ...string) []string {
	var keys []string
	add := func(v string) {
		if k := cjk.ExactTitleKey(v); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	for _, core := range cores {
		core = strings.TrimSpace(core)
		if core == "" {
			continue
		}
		add(core)
		if canon, _, ok := bangumi.CanonicalizeMagazineIssue(core); ok {
			add(canon)
		}
	}
	return keys
}

func collectMagazineIssues(raws ...string) []bangumi.MagazineIssue {
	var out []bangumi.MagazineIssue
	for _, raw := range raws {
		if issue, ok := bangumi.ExtractMagazineIssue(raw); ok {
			if !slices.Contains(out, issue) {
				out = append(out, issue)
			}
		}
	}
	return out
}

func evaluateIssueRelation(queryIssue bangumi.MagazineIssue, hasQueryIssue bool, candIssues []bangumi.MagazineIssue) (matched, conflict bool) {
	if !hasQueryIssue || len(candIssues) == 0 {
		return false, false
	}
	if slices.Contains(candIssues, queryIssue) {
		return true, false
	}
	return false, true
}

func extractReleaseModifiers(raws ...string) map[string]struct{} {
	mods := make(map[string]struct{})
	for _, raw := range raws {
		cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
		if cleaned == "" {
			continue
		}
		tailSpan := galleryTailAllRe.FindStringIndex(cleaned)
		tailStart := len(cleaned)
		if tailSpan != nil {
			tailStart = tailSpan[0]
		}
		for _, loc := range releaseBracketRe.FindAllStringSubmatchIndex(cleaned, -1) {
			inner := ""
			for g := 2; g+1 < len(loc); g += 2 {
				if loc[g] >= 0 && loc[g+1] > loc[g] {
					inner = strings.TrimSpace(cleaned[loc[g]:loc[g+1]])
					break
				}
			}
			if inner == "" {
				continue
			}
			inTail := loc[0] >= tailStart
			canonical, isPureCanonical := classifyReleaseModifier(inner)
			for _, c := range canonical {
				mods[c] = struct{}{}
			}
			if inTail && !isPureCanonical {
				if key := cjk.ExactTitleKey(inner); key != "" {
					mods["tag:"+key] = struct{}{}
				}
			}
		}
	}
	if len(mods) == 0 {
		return nil
	}
	return mods
}

func classifyReleaseModifier(inner string) (buckets []string, pureCanonical bool) {
	add := func(b string) {
		if !slices.Contains(buckets, b) {
			buckets = append(buckets, b)
		}
	}
	matchAtom := func(atom string, allowSubstr bool) (matched bool, pure bool) {
		simp := strings.ToLower(strings.TrimSpace(bangumi.ToSimplified(atom)))
		if simp == "" {
			return false, false
		}
		switch simp {
		case "chinese", "中国翻译", "中国翻訳", "中国语", "中文", "中译", "汉化", "繁中", "简中", "繁体", "简体", "chn", "cht", "chs":
			add("lang:zh")
			return true, true
		case "english", "eng", "英文", "英文版", "英语":
			add("lang:en")
			return true, true
		case "japanese", "jpn", "日本语", "日文", "日版", "日语", "raw":
			add("lang:ja")
			return true, true
		case "korean", "kor", "韩国语", "韩文", "韩版", "韩语":
			add("lang:ko")
			return true, true
		case "decensored", "uncensored", "无修正", "去码", "去马", "步兵":
			add("ed:decensored")
			return true, true
		case "censored", "有修正", "修正版", "骑兵":
			add("ed:censored")
			return true, true
		case "digital", "dl版", "dl 版", "dl", "电子版", "数码版":
			add("ed:digital")
			return true, true
		case "colorized", "full color", "fullcolor", "全彩", "全彩版", "彩色版", "彩版", "カラー":
			add("ed:color")
			return true, true
		case "ongoing", "incomplete", "连载中", "未完":
			add("ed:ongoing")
			return true, true
		case "revised", "修订版", "改订版":
			add("ed:revised")
			return true, true
		}
		if allowSubstr && (strings.Contains(simp, "汉化") || strings.Contains(simp, "中译") ||
			strings.Contains(simp, "中国翻译") || strings.Contains(simp, "中国翻訳") ||
			strings.Contains(simp, "中国语") || strings.Contains(simp, "中文")) {
			add("lang:zh")
			return true, false
		}
		return false, false
	}

	if matched, pure := matchAtom(inner, false); matched {
		return buckets, pure
	}
	rawParts := strings.FieldsFunc(inner, func(r rune) bool {
		return r == '、' || r == ',' || r == '，' || r == '/' || r == '／' || r == '・' || r == '·'
	})
	var parts []string
	for _, part := range rawParts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) > 1 {
		allPure := true
		anyMatched := false
		for _, part := range parts {
			m, p := matchAtom(part, true)
			if m {
				anyMatched = true
			}
			if !p {
				allPure = false
			}
		}
		if anyMatched {
			return buckets, allPure
		}
	}
	if matched, pure := matchAtom(inner, true); matched {
		return buckets, pure
	}
	return nil, false
}

func compareModifiers(queryMods, candMods map[string]struct{}) (matched, extra int) {
	if len(queryMods) == 0 {
		return 0, 0
	}
	for k := range queryMods {
		if _, ok := candMods[k]; ok {
			matched++
		}
	}
	for k := range candMods {
		if _, ok := queryMods[k]; !ok {
			extra++
		}
	}
	return matched, extra
}

func buildOpenMetaScoreQuery(cols map[string]bool) string {
	selCover := "0"
	switch {
	case cols["cover_url"] && cols["cover_blob"]:
		selCover = "(trim(COALESCE(cover_url,'')) <> '' OR (cover_blob IS NOT NULL AND length(cover_blob) > 0))"
	case cols["cover_url"]:
		selCover = "(trim(COALESCE(cover_url,'')) <> '')"
	case cols["cover_blob"]:
		selCover = "(cover_blob IS NOT NULL AND length(cover_blob) > 0)"
	}
	return "SELECT COALESCE(id,''), " +
		firstPresentSQLColExpr(cols, "title") + ", " +
		firstPresentSQLColExpr(cols, "title_alt") + ", " +
		firstPresentSQLColExpr(cols, "orig_name") + ", " +
		firstPresentSQLColExpr(cols, "alt_titles_json") + ", " +
		firstPresentSQLColExpr(cols, "authors") + ", " +
		sqlOptionalNumExpr(cols, "rating") + ", " + selCover +
		" FROM entries WHERE id IN (SELECT value FROM json_each(?))"
}

func (s *SidecarStore) loadOpenMetaScoreRows(ctx context.Context, hits map[string]SearchMatch) (map[string]openMetaScoreRow, error) {
	loaded := make(map[string]openMetaScoreRow, len(hits))
	if s.upstreamDB == nil || len(hits) == 0 {
		return loaded, nil
	}
	cols, err := tableColumns(ctx, s.upstreamDB, "entries")
	if err != nil {
		return loaded, err
	}
	ids := make([]string, 0, len(hits))
	for id := range hits {
		ids = append(ids, id)
	}
	batch, err := json.Marshal(ids)
	if err != nil {
		return loaded, err
	}
	rows, err := s.upstreamDB.QueryContext(ctx, buildOpenMetaScoreQuery(cols), string(batch))
	if err != nil {
		return loaded, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, titleAlt, origName, altTitlesRaw, authorsRaw string
		var rating float64
		var hasCover bool
		if err := rows.Scan(&id, &title, &titleAlt, &origName, &altTitlesRaw, &authorsRaw, &rating, &hasCover); err != nil {
			return loaded, err
		}
		var altList []string
		for _, at := range parseOpenAlternateTitlesJSON(altTitlesRaw) {
			if t := strings.TrimSpace(at.Title); t != "" {
				altList = append(altList, t)
			}
		}
		loaded[id] = openMetaScoreRow{
			title:     title,
			titleAlt:  titleAlt,
			origName:  origName,
			altTitles: altList,
			authors:   parseFlexibleAuthorNames(authorsRaw),
			rating:    rating,
			hasCover:  hasCover,
		}
	}
	return loaded, rows.Err()
}

func hasOpenMetaExactRawHit(plan sidecarSearchPlan, rawTitleKey, rawAltKey, rawOrigKey string, altTitles []string) bool {
	if (rawTitleKey != "" && plan.exactRawKeys[rawTitleKey]) ||
		(rawAltKey != "" && plan.exactRawKeys[rawAltKey]) ||
		(rawOrigKey != "" && plan.exactRawKeys[rawOrigKey]) {
		return true
	}
	for _, alt := range altTitles {
		if ak := cjk.ExactTitleKey(alt); ak != "" && plan.exactRawKeys[ak] {
			return true
		}
	}
	return false
}

func classifyOpenMetaHit(hit *SearchMatch, om *openMetaMatch, plan sidecarSearchPlan, rawTitleKey, rawAltKey string, sharesCore bool) {
	switch {
	case om.issueConflict || om.yearConflict:
		om.tier = matchTierIssueConflict
		best := bestFuzzyScore(plan, rawTitleKey, rawAltKey, om.cores)
		if best <= 0 {
			best = 0.25
		}
		hit.Score = min(best, 0.45)
		hit.MatchType = "fts"
	case om.exactRaw:
		om.tier = matchTierExactRaw
		hit.Score = 1.0
		hit.MatchType = "exact"
	case om.fileKeyMatchCount > 0:
		om.tier = matchTierCoreExact
		hit.Score = 0.98
		if om.fileKeyMatchCount >= 2 || om.authorMatched || sharesCore {
			hit.Score = 0.99
		}
		hit.MatchType = "file_key"
	case sharesCore:
		assignCoreMatchTierAndScore(hit, om)
	case hit.exactKey && !om.authorConflict:
		om.tier = matchTierCoreExact
		if hit.Score < 0.97 {
			hit.Score = 0.97
		}
		hit.MatchType = "exact"
	default:
		om.tier = matchTierFuzzy
		best := bestFuzzyScore(plan, rawTitleKey, rawAltKey, om.cores)
		if best <= 0 {
			best = 0.25
		}
		if om.authorConflict && best > 0.90 {
			best = 0.90
		}
		hit.Score = best
		hit.MatchType = "fts"
	}
}

func assignCoreMatchTierAndScore(hit *SearchMatch, om *openMetaMatch) {
	switch {
	case om.authorMatched:
		hit.Score = 0.99
	case om.authorConflict:
		hit.Score = 0.90
	default:
		hit.Score = 0.96
	}
	if hit.exactKey && !om.authorConflict && hit.Score < 0.97 {
		hit.Score = 0.97
	}
	switch {
	case om.authorConflict:
		om.tier = matchTierFuzzy
	case om.issueMatched:
		om.tier = matchTierCoreIssueExact
	default:
		om.tier = matchTierCoreExact
	}
	hit.MatchType = "core"
}

func scoreSingleOpenMetaHit(hit SearchMatch, row openMetaScoreRow, plan sidecarSearchPlan) SearchMatch {
	var om openMetaMatch
	om.rating = row.rating
	om.hasCover = row.hasCover || hit.CoverURL != ""
	om.fileKeyMatchCount = hit.fileKeyMatchCount

	core, titleAuthors := parseGalleryTitle(row.title)
	altCore, altAuthors := parseGalleryTitle(row.titleAlt)
	coreInputs := []string{firstNonEmpty(core, row.title), firstNonEmpty(altCore, row.titleAlt)}
	if row.origName != "" {
		origCore, _ := parseGalleryTitle(row.origName)
		coreInputs = append(coreInputs, firstNonEmpty(origCore, row.origName))
	}
	for _, alt := range row.altTitles {
		ac, _ := parseGalleryTitle(alt)
		coreInputs = append(coreInputs, firstNonEmpty(ac, alt))
	}
	om.cores = collectCoreKeys(coreInputs...)
	om.issues = collectMagazineIssues(row.title, row.titleAlt)
	om.issueMatched, om.issueConflict = evaluateIssueRelation(plan.queryIssue, plan.hasQueryIssue, om.issues)
	if plan.hasWesternYear && !plan.hasQueryIssue {
		candYearInputs := append([]string{row.title, row.titleAlt, row.origName}, row.altTitles...)
		om.yearMatched, om.yearConflict = evaluateWesternYearRelation(plan.westernYear, plan.hasWesternYear, collectWesternLaunchYears(candYearInputs...))
	}

	allAuthors := append(titleKeys(row.authors), titleAuthors...)
	allAuthors = append(allAuthors, altAuthors...)
	om.authors = titleKeys(allAuthors)
	om.authorMatched = sharesKey(plan.authorKeys, om.authors)
	om.authorConflict = len(plan.authorKeys) > 0 && len(om.authors) > 0 && !om.authorMatched

	candMods := extractReleaseModifiers(row.title, row.titleAlt)
	om.modifierMatched, om.modifierExtra = compareModifiers(plan.queryMods, candMods)

	rawTitleKey := firstNonEmpty(cjk.ExactTitleKey(row.title), hit.normTitle)
	rawAltKey := firstNonEmpty(cjk.ExactTitleKey(row.titleAlt), hit.normAlt)
	rawOrigKey := cjk.ExactTitleKey(row.origName)
	om.exactRaw = !om.issueConflict && !om.yearConflict &&
		hasOpenMetaExactRawHit(plan, rawTitleKey, rawAltKey, rawOrigKey, row.altTitles)

	sharesCore := sharesKey(plan.queryCoreKeys, om.cores)
	// When a series folder was renamed after relocation, its distinctive volume
	// filenames still identify the exact entry; do not let renamed folder tokens
	// trigger a false author conflict against the volume filename match.
	if om.fileKeyMatchCount > 0 && !sharesCore {
		om.authorConflict = false
	}

	classifyOpenMetaHit(&hit, &om, plan, rawTitleKey, rawAltKey, sharesCore)
	hit.tier = om.tier
	hit.issueConflict = om.issueConflict || om.yearConflict
	hit.openMeta = &om
	return hit
}

func (s *SidecarStore) scoreOpenMetaMatches(ctx context.Context, hits map[string]SearchMatch, plan sidecarSearchPlan) error {
	var (
		loaded map[string]openMetaScoreRow
		err    error
	)
	if s.schema == SchemaMangaBakaV2 {
		loaded, err = s.loadMangaBakaScoreRows(ctx, hits)
	} else {
		loaded, err = s.loadOpenMetaScoreRows(ctx, hits)
	}
	if err != nil {
		return err
	}

	for id, hit := range hits {
		row, ok := loaded[id]
		if !ok {
			row = openMetaScoreRow{title: hit.Title}
		}
		hits[id] = scoreSingleOpenMetaHit(hit, row, plan)
	}
	return nil
}

func bestFuzzyScore(plan sidecarSearchPlan, rawTitleKey, rawAltKey string, candCores []string) float64 {
	var best float64
	for qk, rawQ := range plan.allQueryKeys {
		if rawQ == "" {
			continue
		}
		if s := scoreTitleMatch(qk, rawTitleKey, rawAltKey); s > best {
			best = s
		}
	}
	scoreCoreKeys := plan.primaryCoreKeys
	if len(scoreCoreKeys) == 0 {
		scoreCoreKeys = plan.queryCoreKeys
	}
	for _, qk := range scoreCoreKeys {
		for _, ck := range candCores {
			if s := scoreNormalizedPair(qk, ck); s > best {
				best = s
			}
		}
	}
	return best
}

func compareOpenMetaVersions(a, b *openMetaMatch) int {
	switch {
	case a.fileKeyMatchCount != b.fileKeyMatchCount:
		if a.fileKeyMatchCount > b.fileKeyMatchCount {
			return -1
		}
		return 1
	case a.yearMatched != b.yearMatched:
		if a.yearMatched {
			return -1
		}
		return 1
	case a.authorConflict != b.authorConflict:
		if !a.authorConflict {
			return -1
		}
		return 1
	case a.modifierMatched != b.modifierMatched:
		if a.modifierMatched > b.modifierMatched {
			return -1
		}
		return 1
	case a.modifierExtra != b.modifierExtra:
		if a.modifierExtra < b.modifierExtra {
			return -1
		}
		return 1
	case a.authorMatched != b.authorMatched:
		if a.authorMatched {
			return -1
		}
		return 1
	case a.rating > b.rating:
		return -1
	case a.rating < b.rating:
		return 1
	default:
		return 0
	}
}

func compareSearchMatches(a, b SearchMatch) int {
	if a.tier != b.tier {
		if a.tier > b.tier {
			return -1
		}
		return 1
	}
	if a.tier <= matchTierFuzzy {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
	}
	if a.gallery != nil && b.gallery != nil {
		if c := compareGalleryVersions(a.gallery, b.gallery); c != 0 {
			return c
		}
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return strings.Compare(a.EntryID, b.EntryID)
	}
	if a.openMeta != nil && b.openMeta != nil {
		if c := compareOpenMetaVersions(a.openMeta, b.openMeta); c != 0 {
			return c
		}
	}
	if a.Score > b.Score {
		return -1
	}
	if a.Score < b.Score {
		return 1
	}
	return strings.Compare(a.EntryID, b.EntryID)
}

func isEligibleOpenMetaHit(hit SearchMatch, requireCover bool) bool {
	om := hit.openMeta
	if om == nil || hit.issueConflict || om.issueConflict || om.yearConflict {
		return false
	}
	return !requireCover || om.hasCover
}

func openMetaConflictsWithAny(om *openMetaMatch, prior []SearchMatch) bool {
	for _, prev := range prior {
		other := prev.openMeta
		authorConflict := len(om.authors) > 0 && len(other.authors) > 0 && !sharesKey(om.authors, other.authors)
		if authorConflict || !sharesKey(om.cores, other.cores) {
			return true
		}
	}
	return false
}

func pickUnambiguousOpenMetaHit(candidates []SearchMatch, enforceTopWindow bool) (best SearchMatch, found bool) {
	if len(candidates) == 0 {
		return SearchMatch{}, false
	}
	if !enforceTopWindow && len(candidates) == 1 {
		return candidates[0], true
	}
	topScore := candidates[0].Score
	topFileCount := candidates[0].openMeta.fileKeyMatchCount
	for i, hit := range candidates {
		if enforceTopWindow {
			if topFileCount > 0 && hit.openMeta.fileKeyMatchCount < topFileCount {
				break
			}
			if topScore-hit.Score >= 0.05 {
				break
			}
		}
		if openMetaConflictsWithAny(hit.openMeta, candidates[:i]) {
			return SearchMatch{}, false
		}
		if !found || compareOpenMetaVersions(hit.openMeta, best.openMeta) < 0 {
			best, found = hit, true
		}
	}
	return best, found
}

func selectOpenMetaMatch(hits []SearchMatch, requireCover bool) (best SearchMatch, found bool) {
	if len(hits) == 0 {
		return best, false
	}
	var tier1 []SearchMatch
	for _, hit := range hits {
		if isEligibleOpenMetaHit(hit, requireCover) && hit.openMeta.exactRaw {
			tier1 = append(tier1, hit)
		}
	}
	if len(tier1) > 0 {
		return pickUnambiguousOpenMetaHit(tier1, false)
	}

	valid := make([]SearchMatch, 0, len(hits))
	for _, hit := range hits {
		if isEligibleOpenMetaHit(hit, requireCover) && hit.Score >= 0.95 {
			valid = append(valid, hit)
		}
	}
	return pickUnambiguousOpenMetaHit(valid, true)
}
