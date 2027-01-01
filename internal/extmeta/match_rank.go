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

func buildSidecarSearchPlan(titles, authors []string, gallery bool, explicitRawInputs []string) sidecarSearchPlan {
	plan := sidecarSearchPlan{
		exactRawKeys: make(map[string]bool),
		allQueryKeys: make(map[string]string),
		authorKeys:   titleKeys(authors),
	}

	cleanedTitles := make([]string, 0, len(titles))
	for _, raw := range titles {
		cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
		if cleaned != "" {
			cleanedTitles = append(cleanedTitles, cleaned)
		}
	}

	if len(explicitRawInputs) > 0 {
		for _, raw := range explicitRawInputs {
			cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
			if cleaned != "" && !slices.Contains(plan.rawInputs, cleaned) {
				plan.rawInputs = append(plan.rawInputs, cleaned)
			}
		}
	} else {
		derivedCores := make(map[string]bool)
		for _, t := range cleanedTitles {
			tk := cjk.ExactTitleKey(t)
			if strings.ContainsAny(t, "[【(（［") {
				if gallery {
					parts := parseGalleryTitleParts(t)
					for _, p := range parts.primaryParts {
						if ck := cjk.ExactTitleKey(p); ck != "" && ck != tk {
							derivedCores[ck] = true
						}
						for _, fk := range gallerySubtitleFragmentKeys(p, nil) {
							if fk != "" && fk != tk {
								derivedCores[fk] = true
							}
						}
					}
					for _, pc := range parts.parenContexts {
						for _, dk := range galleryParenDerivedKeys(pc) {
							if dk != "" && dk != tk {
								derivedCores[dk] = true
							}
						}
					}
				} else {
					core, _ := parseGalleryTitle(t)
					if ck := cjk.ExactTitleKey(core); ck != "" && ck != tk {
						derivedCores[ck] = true
					}
				}
			} else if gallery {
				for _, fk := range gallerySubtitleFragmentKeys(t, nil) {
					if fk != "" && fk != tk {
						derivedCores[fk] = true
					}
				}
			}
		}
		for _, t := range cleanedTitles {
			tk := cjk.ExactTitleKey(t)
			if tk != "" && !derivedCores[tk] && !slices.Contains(plan.rawInputs, t) {
				plan.rawInputs = append(plan.rawInputs, t)
			}
		}
		if len(plan.rawInputs) == 0 && len(cleanedTitles) > 0 {
			plan.rawInputs = append(plan.rawInputs, cleanedTitles[0])
		}
	}

	for _, raw := range plan.rawInputs {
		if k := cjk.ExactTitleKey(raw); k != "" {
			plan.exactRawKeys[k] = true
		}
		if !gallery {
			if tagStripped := stripWesternReleaseTagsOnly(raw); tagStripped != "" {
				if k := cjk.ExactTitleKey(tagStripped); k != "" {
					plan.exactRawKeys[k] = true
				}
				if volStripped := stripWesternVolumeMarker(tagStripped); volStripped != "" {
					if k := cjk.ExactTitleKey(volStripped); k != "" {
						plan.exactRawKeys[k] = true
					}
				}
			}
			if !plan.hasWesternYear {
				if y, ok := extractWesternLaunchYear(raw); ok {
					plan.westernYear = y
					plan.hasWesternYear = true
				}
			}
		}
		if !plan.hasQueryIssue {
			if issue, ok := bangumi.ExtractMagazineIssue(raw); ok {
				plan.queryIssue = issue
				plan.hasQueryIssue = true
			}
		}
	}
	if !gallery && !plan.hasWesternYear {
		for _, t := range cleanedTitles {
			if y, ok := extractWesternLaunchYear(t); ok {
				plan.westernYear = y
				plan.hasWesternYear = true
				break
			}
		}
	}
	if !plan.hasQueryIssue {
		for _, t := range cleanedTitles {
			if issue, ok := bangumi.ExtractMagazineIssue(t); ok {
				plan.queryIssue = issue
				plan.hasQueryIssue = true
				break
			}
		}
	}

	plan.queryMods = extractReleaseModifiers(plan.rawInputs...)

	addRecallQuery := func(q string, includeInScore bool) {
		q = strings.TrimSpace(q)
		key := cjk.ExactTitleKey(q)
		if key == "" {
			return
		}
		if _, exists := plan.allQueryKeys[key]; !exists {
			plan.orderedQueries = append(plan.orderedQueries, q)
			if includeInScore {
				plan.allQueryKeys[key] = q
			} else {
				// Track key to avoid duplicate recall runs without polluting fuzzy score keys.
				plan.allQueryKeys[key] = ""
			}
		} else if includeInScore && plan.allQueryKeys[key] == "" {
			plan.allQueryKeys[key] = q
		}
	}

	addCoreKey := func(core string) {
		for _, k := range collectCoreKeys(core) {
			if !slices.Contains(plan.queryCoreKeys, k) {
				plan.queryCoreKeys = append(plan.queryCoreKeys, k)
			}
		}
	}

	addPrimaryCoreKey := func(core string) {
		if trimmed := strings.TrimSpace(core); trimmed != "" && !slices.Contains(plan.primaryCoreRaw, trimmed) {
			plan.primaryCoreRaw = append(plan.primaryCoreRaw, trimmed)
		}
		for _, k := range collectCoreKeys(core) {
			if !slices.Contains(plan.primaryCoreKeys, k) {
				plan.primaryCoreKeys = append(plan.primaryCoreKeys, k)
			}
			if !slices.Contains(plan.queryCoreKeys, k) {
				plan.queryCoreKeys = append(plan.queryCoreKeys, k)
			}
		}
	}

	addParenContext := func(rawParen string) {
		rawParen = strings.TrimSpace(rawParen)
		if rawParen == "" {
			return
		}
		if !slices.Contains(plan.parenContextRaw, rawParen) {
			plan.parenContextRaw = append(plan.parenContextRaw, rawParen)
		}
		for _, k := range collectCoreKeys(rawParen) {
			if !slices.Contains(plan.parenContextKeys, k) {
				plan.parenContextKeys = append(plan.parenContextKeys, k)
			}
		}
	}

	addAuthorKeys := func(keys []string) {
		for _, k := range keys {
			if k != "" && !slices.Contains(plan.authorKeys, k) {
				plan.authorKeys = append(plan.authorKeys, k)
			}
		}
	}

	addRawCreators := func(dst *[]string, vals []string) {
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

	addArtistKeys := func(keys []string) {
		for _, k := range keys {
			if k != "" && !slices.Contains(plan.artistKeys, k) {
				plan.artistKeys = append(plan.artistKeys, k)
			}
		}
	}

	addRawCreators(&plan.authorRaw, authors)

	// 1. Place full archive-ext-stripped raw inputs first so exact lookup always runs first.
	for _, raw := range plan.rawInputs {
		addRecallQuery(raw, true)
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
		recordSubtitleFragments := func(title string) {
			for _, fk := range gallerySubtitleFragmentKeys(title, plan.primaryCoreKeys) {
				subtitleFragments[fk] = true
			}
		}
		// Pass 1: parse bracketed/parenthesized inputs first so parenthesized publication
		// sources stay strictly isolated in parenContextKeys and never leak into primaryCoreKeys.
		for _, title := range allSourceTitles {
			if !strings.ContainsAny(title, "[【(（［") {
				continue
			}
			addRecallQuery(title, true)
			parts := parseGalleryTitleParts(title)
			for _, part := range parts.primaryParts {
				addRecallQuery(part, true)
				addPrimaryCoreKey(part)
				for _, variant := range bangumi.MagazineIssueQueryVariants(part) {
					addRecallQuery(variant, false)
				}
			}
			for _, part := range parts.primaryParts {
				recordSubtitleFragments(part)
			}
			for _, pc := range parts.parenContexts {
				addParenContext(pc)
				addRecallQuery(pc, false)
				for _, dk := range galleryParenDerivedKeys(pc) {
					parenDerived[dk] = true
				}
			}
			addAuthorKeys(parts.authors)
			addRawCreators(&plan.authorRaw, parts.rawAuthors)
			addArtistKeys(parts.artists)
			addRawCreators(&plan.artistRaw, parts.rawArtists)
		}
		// Pass 2: process unbracketed titles, skipping any candidate derived solely from
		// parenthesized publication sources (such as "COMIC X-EROS #80", "COMIC X", "EROS #80")
		// and keeping ParseSeriesName subtitle fragments (or strict sub-keys of existing
		// primary cores) strictly out of primaryCoreKeys.
		for _, title := range allSourceTitles {
			if strings.ContainsAny(title, "[【(（［") {
				continue
			}
			tk := cjk.ExactTitleKey(title)
			if tk != "" && parenDerived[tk] && !slices.Contains(plan.primaryCoreKeys, tk) {
				if slices.Contains(plan.parenContextKeys, tk) {
					addRecallQuery(title, false)
				}
				continue
			}
			if tk != "" && !slices.Contains(plan.primaryCoreKeys, tk) &&
				(subtitleFragments[tk] || isStrictSubKeyOfAny(tk, plan.primaryCoreKeys)) {
				addRecallQuery(title, false)
				addCoreKey(title)
				continue
			}
			if len(plan.primaryCoreKeys) > 0 && !slices.Contains(plan.rawInputs, title) && bangumi.IsNoiseBracket(title) {
				continue
			}
			addRecallQuery(title, true)
			bilingualParts := splitGalleryBilingualParts(title)
			for _, part := range bilingualParts {
				addRecallQuery(part, true)
				addPrimaryCoreKey(part)
				for _, variant := range bangumi.MagazineIssueQueryVariants(part) {
					addRecallQuery(variant, false)
				}
			}
			for _, part := range bilingualParts {
				recordSubtitleFragments(part)
			}
		}
	} else {
		for _, title := range allSourceTitles {
			addRecallQuery(title, true)
			hasBrackets := strings.ContainsAny(title, "[【(（［")
			if hasBrackets {
				core, _ := parseGalleryTitle(title)
				if core != "" {
					addRecallQuery(core, true)
					addCoreKey(core)
					for _, variant := range bangumi.MagazineIssueQueryVariants(core) {
						addRecallQuery(variant, false)
					}
				}
			} else {
				addCoreKey(title)
				for _, variant := range bangumi.MagazineIssueQueryVariants(title) {
					addRecallQuery(variant, false)
				}
			}
			for _, wv := range cleanWesternComicTitleVariants(title) {
				addRecallQuery(wv, true)
				addCoreKey(wv)
			}
		}
	}

	// 3. Supplemental micro-model tokenization (1A): zero-overhead no-op when
	//    no MASM model is loaded; preserves exactRawKeys and primaryCoreKeys priority.
	if bangumi.DefaultMicroEngine() != nil {
		microInputs := plan.rawInputs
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
				if pk != "" && slices.Contains(plan.primaryCoreKeys, pk) {
					continue
				}
				addParenContext(pc)
				addRecallQuery(pc, false)
				if gallery {
					for _, dk := range galleryParenDerivedKeys(pc) {
						parenDerived[dk] = true
					}
				}
			}
			injectMicroTitles := func(vals []string) {
				for _, t := range vals {
					for _, part := range splitGalleryBilingualParts(t) {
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
							continue
						}
						if slices.Contains(plan.parenContextKeys, pk) || (gallery && parenDerived[pk] && !slices.Contains(plan.primaryCoreKeys, pk)) {
							continue
						}
						if gallery && !slices.Contains(plan.primaryCoreKeys, pk) &&
							(subtitleFragments[pk] || isStrictSubKeyOfAny(pk, plan.primaryCoreKeys)) {
							addRecallQuery(part, false)
							addCoreKey(part)
							continue
						}
						addRecallQuery(part, true)
						if gallery {
							addPrimaryCoreKey(part)
						} else {
							addCoreKey(part)
						}
						for _, variant := range bangumi.MagazineIssueQueryVariants(part) {
							addRecallQuery(variant, false)
						}
					}
				}
			}
			injectMicroTitles(mp.titles)
			injectMicroTitles(mp.altTitles)
			addAuthorKeys(titleKeys(mp.authors))
			addRawCreators(&plan.authorRaw, mp.authors)
		}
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

func (s *SidecarStore) scoreOpenMetaMatches(ctx context.Context, hits map[string]SearchMatch, plan sidecarSearchPlan) error {
	var loaded map[string]openMetaScoreRow
	if s.schema == SchemaMangaBakaV2 {
		var err error
		loaded, err = s.loadMangaBakaScoreRows(ctx, hits)
		if err != nil {
			return err
		}
	} else {
		loaded = make(map[string]openMetaScoreRow, len(hits))
		if s.upstreamDB != nil && len(hits) > 0 {
			cols, err := tableColumns(ctx, s.upstreamDB, "entries")
			if err != nil {
				return err
			}
			ids := make([]string, 0, len(hits))
			for id := range hits {
				ids = append(ids, id)
			}
			batch, err := json.Marshal(ids)
			if err != nil {
				return err
			}
			selTitle := "''"
			if cols["title"] {
				selTitle = "COALESCE(title,'')"
			}
			selAlt := "''"
			if cols["title_alt"] {
				selAlt = "COALESCE(title_alt,'')"
			}
			selOrig := "''"
			if cols["orig_name"] {
				selOrig = "COALESCE(orig_name,'')"
			}
			selAltJSON := "''"
			if cols["alt_titles_json"] {
				selAltJSON = "COALESCE(alt_titles_json,'')"
			}
			selAuthors := "''"
			if cols["authors"] {
				selAuthors = "COALESCE(authors,'')"
			}
			selRating := "0"
			if cols["rating"] {
				selRating = "COALESCE(rating,0)"
			}
			selCover := "0"
			switch {
			case cols["cover_url"] && cols["cover_blob"]:
				selCover = "(trim(COALESCE(cover_url,'')) <> '' OR (cover_blob IS NOT NULL AND length(cover_blob) > 0))"
			case cols["cover_url"]:
				selCover = "(trim(COALESCE(cover_url,'')) <> '')"
			case cols["cover_blob"]:
				selCover = "(cover_blob IS NOT NULL AND length(cover_blob) > 0)"
			}
			query := "SELECT COALESCE(id,''), " + selTitle + ", " + selAlt + ", " + selOrig + ", " + selAltJSON + ", " + selAuthors + ", " + selRating + ", " + selCover +
				" FROM entries WHERE id IN (SELECT value FROM json_each(?))"
			rows, err := s.upstreamDB.QueryContext(ctx, query, string(batch))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, title, titleAlt, origName, altTitlesRaw, authorsRaw string
				var rating float64
				var hasCover bool
				if err := rows.Scan(&id, &title, &titleAlt, &origName, &altTitlesRaw, &authorsRaw, &rating, &hasCover); err != nil {
					return err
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
			if err := rows.Err(); err != nil {
				return err
			}
		}
	}

	for id, hit := range hits {
		row, ok := loaded[id]
		if !ok {
			row = openMetaScoreRow{title: hit.Title}
		}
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
		exactRawHit := (rawTitleKey != "" && plan.exactRawKeys[rawTitleKey]) ||
			(rawAltKey != "" && plan.exactRawKeys[rawAltKey]) ||
			(rawOrigKey != "" && plan.exactRawKeys[rawOrigKey])
		if !exactRawHit {
			for _, alt := range row.altTitles {
				if ak := cjk.ExactTitleKey(alt); ak != "" && plan.exactRawKeys[ak] {
					exactRawHit = true
					break
				}
			}
		}
		om.exactRaw = !om.issueConflict && !om.yearConflict && exactRawHit

		sharesCore := sharesKey(plan.queryCoreKeys, om.cores)
		// When a series folder was renamed after relocation, its distinctive volume
		// filenames still identify the exact entry; do not let renamed folder tokens
		// trigger a false author conflict against the volume filename match.
		if om.fileKeyMatchCount > 0 && !sharesCore {
			om.authorConflict = false
		}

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
		hit.tier = om.tier
		hit.issueConflict = om.issueConflict || om.yearConflict
		hit.openMeta = &om
		hits[id] = hit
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

func selectOpenMetaMatch(hits []SearchMatch, requireCover bool) (best SearchMatch, found bool) {
	if len(hits) == 0 {
		return best, false
	}
	var tier1 []SearchMatch
	for _, hit := range hits {
		om := hit.openMeta
		if om == nil || hit.issueConflict || om.issueConflict || om.yearConflict || !om.exactRaw {
			continue
		}
		if requireCover && !om.hasCover {
			continue
		}
		tier1 = append(tier1, hit)
	}
	if len(tier1) == 1 {
		return tier1[0], true
	}
	if len(tier1) > 1 {
		for i, hit := range tier1 {
			om := hit.openMeta
			for _, prev := range tier1[:i] {
				other := prev.openMeta
				authorConflict := len(om.authors) > 0 && len(other.authors) > 0 && !sharesKey(om.authors, other.authors)
				if authorConflict || !sharesKey(om.cores, other.cores) {
					return SearchMatch{}, false
				}
			}
			if !found || compareOpenMetaVersions(om, best.openMeta) < 0 {
				best, found = hit, true
			}
		}
		return best, found
	}

	valid := make([]SearchMatch, 0, len(hits))
	for _, hit := range hits {
		om := hit.openMeta
		if om == nil || hit.issueConflict || om.issueConflict || om.yearConflict || hit.Score < 0.95 || (requireCover && !om.hasCover) {
			continue
		}
		valid = append(valid, hit)
	}
	if len(valid) == 0 {
		return SearchMatch{}, false
	}
	topScore := valid[0].Score
	topFileCount := valid[0].openMeta.fileKeyMatchCount
	for i, hit := range valid {
		if topFileCount > 0 && hit.openMeta.fileKeyMatchCount < topFileCount {
			break
		}
		if topScore-hit.Score >= 0.05 {
			break
		}
		om := hit.openMeta
		for _, prev := range valid[:i] {
			other := prev.openMeta
			authorConflict := len(om.authors) > 0 && len(other.authors) > 0 && !sharesKey(om.authors, other.authors)
			if authorConflict || !sharesKey(om.cores, other.cores) {
				return SearchMatch{}, false
			}
		}
		if !found || compareOpenMetaVersions(om, best.openMeta) < 0 {
			best, found = hit, true
		}
	}
	return best, found
}
