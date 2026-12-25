package bangumi

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	PlatformComic        = 1001
	PlatformNovel        = 1002
	PlatformIllustration = 1003

	AutoMatchMinConfidence = 0.72
)

type SubjectCandidate struct {
	ID                 int64                     `json:"id"`
	Platform           int                       `json:"platform"`
	PlatformLabel      string                    `json:"platformLabel"`
	IsSeries           bool                      `json:"isSeries"`
	NSFW               bool                      `json:"nsfw"`
	Name               string                    `json:"name"`
	NameCN             string                    `json:"nameCn"`
	Summary            string                    `json:"summary"`
	Publisher          string                    `json:"publisher"`
	Status             string                    `json:"status"`
	ReleaseDate        string                    `json:"releaseDate"`
	TotalVolumes       *int                      `json:"totalVolumes,omitempty"`
	TotalEpisodes      *int                      `json:"totalEpisodes,omitempty"`
	Score              *float64                  `json:"score,omitempty"`
	Rank               int                       `json:"rank,omitempty"`
	CoverURL           string                    `json:"coverUrl"`
	Genres             []string                  `json:"genres"`
	Tags               []string                  `json:"tags"`
	Authors            []database.Author         `json:"authors"`
	AlternateTitles    []database.AlternateTitle `json:"alternateTitles"`
	Confidence         float64                   `json:"confidence"`
	Breakdown          *ScoreBreakdown           `json:"breakdown,omitempty"`
	splitAliasKeys     []string
	weakSplitAliasKeys []string
}

// ScoreBreakdown explains why a candidate received its confidence so an
// auto-match failure can be diagnosed from the UI instead of a single toast.
type ScoreBreakdown struct {
	TitleScore        float64 `json:"titleScore"`
	PlatformDelta     float64 `json:"platformDelta"`
	SeriesBonus       float64 `json:"seriesBonus"`
	EditionDelta      float64 `json:"editionDelta"`
	AuthorDelta       float64 `json:"authorDelta"`
	ScanlatorPenalty  float64 `json:"scanlatorPenalty"`
	ShortTitlePenalty float64 `json:"shortTitlePenalty"`
	PopularityBonus   float64 `json:"popularityBonus"`
	ExactTitle        bool    `json:"exactTitle"`
	Final             float64 `json:"final"`
}

func CoverEndpointURL(subjectID int64) string {
	return fmt.Sprintf("https://api.bgm.tv/v0/subjects/%d/image?type=common", subjectID)
}

func SubjectWebURL(subjectID int64) string {
	return fmt.Sprintf("https://bgm.tv/subject/%d", subjectID)
}

func PlatformName(code int) string {
	switch code {
	case PlatformComic:
		return "漫画"
	case PlatformNovel:
		return "小说"
	case PlatformIllustration:
		return "画集"
	case 1004:
		return "绘本"
	case 1005:
		return "写真"
	case 1006:
		return "公式书"
	default:
		return "书籍"
	}
}

func PlatformCodeFromString(label string) int {
	s := ToSimplified(strings.TrimSpace(label))
	switch {
	case strings.Contains(s, "漫画"):
		return PlatformComic
	case strings.Contains(s, "小说"):
		return PlatformNovel
	case strings.Contains(s, "画集"):
		return PlatformIllustration
	case strings.Contains(s, "绘本"):
		return 1004
	case strings.Contains(s, "写真"):
		return 1005
	case strings.Contains(s, "公式"):
		return 1006
	default:
		return 0
	}
}

// ScoreCandidate evaluates how well a Bangumi SubjectCandidate matches a ParsedQuery.
// Returns a confidence score in [0, 1].
func ScoreCandidate(query ParsedQuery, cand SubjectCandidate, targetIsOneShot bool) float64 {
	score, _ := ScoreCandidateDetailed(query, cand, targetIsOneShot)
	return score
}

// ScoreCandidateDetailed is ScoreCandidate plus the per-component breakdown
// exposed to the auto-match diagnostics panel.
func ScoreCandidateDetailed(query ParsedQuery, cand SubjectCandidate, targetIsOneShot bool) (float64, ScoreBreakdown) {
	return scoreCandidateDetailedWithSubCtx(query, analyzeSubtitleQuery(query), cand, targetIsOneShot)
}

func scoreCandidateDetailedWithSubCtx(query ParsedQuery, subCtx subtitleQueryContext, cand SubjectCandidate, targetIsOneShot bool) (float64, ScoreBreakdown) {
	var b ScoreBreakdown
	var (
		bestTitleScore          float64
		matchedIdx              int
		matchedQueryKey         string
		matchedQueryRaw         string
		exactTitle              bool
		matchedViaLCP           bool
		matchedLCPCrossS        bool
		matchedViaSubtitleInfix bool
	)
	if len(query.compoundTitles) > 0 {
		bestTitleScore, matchedQueryRaw, exactTitle = compoundTitleScore(query.compoundTitles, cand)
		matchedQueryKey = exactTitleKey(matchedQueryRaw)
	} else {
		bestTitleScore, matchedIdx, matchedQueryKey, matchedQueryRaw, exactTitle, matchedViaLCP, matchedLCPCrossS = ordinaryTitleScore(query, cand)
		if subCtx.subHanKey != "" && bestTitleScore < 0.86 {
			if subSc, subStemHit, _ := subtitleInfixMatchScore(subCtx, cand); subStemHit && subSc > bestTitleScore {
				bestTitleScore = subSc
				matchedViaSubtitleInfix = true
				matchedViaLCP = false
				matchedLCPCrossS = false
				if matchedQueryKey == "" {
					matchedQueryKey = subCtx.fullKey
					matchedQueryRaw = subCtx.fullRaw
				}
			}
		}
	}
	if bestTitleScore < 0.35 {
		return 0, b
	}
	b.TitleScore = round3(bestTitleScore)
	b.ExactTitle = exactTitle

	score := bestTitleScore

	// An explicit novel category favors the novel over its manga adaptation.
	// Without the hint, keep the existing preference for manga.
	switch cand.Platform {
	case PlatformComic:
		if query.IsNovelHint {
			score -= 0.18
			b.PlatformDelta = -0.18
		} else {
			score += 0.08
			b.PlatformDelta = 0.08
		}
	case 0:
		score += 0.02
		b.PlatformDelta = 0.02
	case PlatformNovel:
		if query.IsNovelHint {
			score += 0.08
			b.PlatformDelta = 0.08
		} else {
			score -= 0.22
			b.PlatformDelta = -0.22
		}
	case PlatformIllustration, 1005, 1006:
		score -= 0.18
		b.PlatformDelta = -0.18
	}

	// Series vs One-Shot weighting
	if !targetIsOneShot && cand.IsSeries {
		score += 0.06
		b.SeriesBonus = 0.06
	}

	// Edition hint alignment (e.g. "完全版" in folder name matches "完全版" in Bangumi title,
	// normalized by edition family across CN/JP/EN variants). Cosmetic color modifiers such as
	// "全彩 / 彩色版 / 全彩版" never penalize the standard main entry, while still keeping main
	// editions ahead of unrelated structural re-editions (e.g. 文库版 / 完全版 / 完全收录版). INVARIANT(§5.10)
	combinedTitle := ToSimplified(cand.NameCN + " " + cand.Name)
	combinedWithAliases := combinedTitle
	for _, alt := range cand.AlternateTitles {
		if strings.TrimSpace(alt.Title) != "" {
			combinedWithAliases += " " + ToSimplified(alt.Title)
		}
	}
	queryFamilies := extractEditionFamiliesFromHints(query.EditionHints)
	qStructuralFams, qHasColor := splitEditionFamilies(queryFamilies)
	candFamilies := extractHighSpecEditionFamilies(combinedTitle)
	candAliasFamilies := extractHighSpecEditionFamilies(combinedWithAliases)
	candStructuralFams, candHasColor := splitEditionFamilies(candFamilies)
	candAliasStructuralFams, candAliasHasColor := splitEditionFamilies(candAliasFamilies)
	qNonCosmeticHints := nonCosmeticEditionHints(query.EditionHints)
	hasExtraSuffix := false
	for _, suffix := range []string{"画集", "公式", "外传", "选集", "公式ガイド"} {
		if strings.Contains(combinedTitle, suffix) {
			hasExtraSuffix = true
			break
		}
	}
	switch {
	case len(qStructuralFams) > 0:
		switch {
		case sharesEditionFamily(qStructuralFams, candStructuralFams) || sharesEditionFamily(qStructuralFams, candAliasStructuralFams):
			score += 0.06
			b.EditionDelta = 0.06
		case len(candStructuralFams) > 0:
			score -= 0.08
			b.EditionDelta = -0.08
		default:
			score -= 0.03
			b.EditionDelta = -0.03
		}
	case qHasColor:
		switch {
		case (candHasColor || candAliasHasColor) && len(candStructuralFams) == 0:
			score += 0.06
			b.EditionDelta = 0.06
		case len(candStructuralFams) > 0 || hasExtraSuffix:
			score -= 0.05
			b.EditionDelta = -0.05
		}
	case len(qNonCosmeticHints) > 0:
		matchedHint := false
		for _, ed := range qNonCosmeticHints {
			if strings.Contains(combinedTitle, ToSimplified(ed)) {
				score += 0.04
				b.EditionDelta = 0.04
				matchedHint = true
				break
			}
		}
		if !matchedHint && candidateIsSpinoffParentSwallow(analyzeSpinoffQuery(query), cand) {
			score -= 0.05
			b.EditionDelta = -0.05
		}
	default:
		// When folder has NO edition hint, slightly prefer main entry over high-spec editions / extras.
		if len(candFamilies) > 0 || hasExtraSuffix {
			score -= 0.05
			b.EditionDelta = -0.05
		}
	}

	// Author cross-check bonus / penalty
	authorMatched := false
	distinctAuthorCount := 0
	sameScriptAuthorConflict := false
	if len(query.Authors) > 0 && len(cand.Authors) > 0 {
		effQueryAuthors := make([]string, 0, len(query.Authors))
		for _, qa := range query.Authors {
			qak := NormalizeMatchKey(qa)
			if len([]rune(qak)) < 2 || qak == matchedQueryKey {
				continue
			}
			qaSimp := strings.TrimSpace(ToSimplified(qa))
			strippedQAK := NormalizeMatchKey(editionRe.ReplaceAllString(qaSimp, " "))
			if strippedQAK != "" && strippedQAK == matchedQueryKey {
				continue
			}
			distinctAuthorCount++
			effQueryAuthors = append(effQueryAuthors, qa)
			for _, ca := range cand.Authors {
				if authorsMatch(qa, ca.Name) {
					authorMatched = true
					break
				}
			}
			if authorMatched {
				break
			}
		}
		if authorMatched {
			score += 0.14
			b.AuthorDelta = 0.14
		} else if distinctAuthorCount > 0 {
			candAuthorNames := make([]string, 0, len(cand.Authors))
			for _, ca := range cand.Authors {
				candAuthorNames = append(candAuthorNames, ca.Name)
			}
			sameScriptAuthorConflict = AuthorsSameScriptConflict(effQueryAuthors, candAuthorNames)
			if sameScriptAuthorConflict || bestTitleScore < 0.86 {
				score -= 0.08
				b.AuthorDelta = -0.08
			}
		}
	} else if len(query.SoftAuthors) > 0 && len(cand.Authors) > 0 {
		for _, sa := range query.SoftAuthors {
			sak := NormalizeMatchKey(sa)
			if len([]rune(sak)) < 2 || sak == matchedQueryKey {
				continue
			}
			for _, ca := range cand.Authors {
				if authorsMatch(sa, ca.Name) {
					authorMatched = true
					break
				}
			}
			if authorMatched {
				break
			}
		}
		if authorMatched {
			score += 0.14
			b.AuthorDelta = 0.14
		}
	}

	// Guard against scanlator-credit homonym (e.g. [恶之华] in another manga's folder)
	if ambiguousScanlators[strings.ToLower(ToSimplified(strings.TrimSpace(matchedQueryRaw)))] && matchedIdx > 0 && !authorMatched {
		score -= 0.35
		b.ScanlatorPenalty = -0.35
	}

	// Short single-character titles require stricter exactness, but a genuinely
	// exact match must not be punished just for being short.
	if !exactTitle && matchedQueryKey != "" && len([]rune(matchedQueryKey)) <= 1 && bestTitleScore < 0.90 {
		score -= 0.25
		b.ShortTitlePenalty = -0.25
	}

	// Subtle popularity tie-breaker (0 to +0.02)
	if cand.Rank > 0 && cand.Rank < 10000 {
		bonus := 0.02 * (1.0 - float64(cand.Rank)/10000.0)
		score += bonus
		b.PopularityBonus = round3(bonus)
	} else if cand.Score != nil && *cand.Score > 0 {
		score += 0.005
		b.PopularityBonus = 0.005
	}

	score = round3(min(0.99, max(0, score)))

	// Explicit multi-part arc conflict (e.g. "第1部"/"PART 7" vs "第9部"), trailing
	// sequel generation conflict (e.g. "星辰武道Ⅱ"/"都市怪谈II" vs Part 1), and spin-off
	// parent-swallow guards keep distractors below AutoMatchMinConfidence even for
	// direct Search/ScoreCandidate callers so Tier 2C/2D recall never short-circuits.
	qPart := extractQueryExplicitPartNumber(query)
	partMatched := false
	if qPart > 0 {
		if cParts := extractCandidatePartNumbers(cand); len(cParts) > 0 {
			if slices.Contains(cParts, qPart) {
				partMatched = true
			} else {
				score = min(score, 0.35)
				if b.EditionDelta >= 0 {
					b.EditionDelta = -0.08
				}
			}
		}
	}
	if qSeqGen, qSeqBase := extractQueryTrailingSequelGen(query); qSeqGen >= 2 {
		if !candidateHasSequelGen(cand, qSeqGen) && !candidateIsOmnibusCollection(cand) &&
			!(exactTitle && candidateIsDistinctSubtitleFromSequelBase(cand, qSeqBase)) {
			score = min(score, 0.58)
		}
	}
	spCtx := analyzeSpinoffQuery(query)
	if spCtx.hasSpinoff && candidateIsSpinoffParentSwallow(spCtx, cand) {
		score = min(score, 0.62)
		if b.EditionDelta >= 0 {
			b.EditionDelta = -0.05
		}
	}
	// Subtitle / generation-prefix parent-hijack guard (1A): prevent a bare parent series
	// from hijacking an independent sequel/arc carrying a non-edition subtitle, leading
	// exclamation generation prefix, or unseparated CJK arc suffix.
	if !partMatched && score > 0.62 && subCtx.active() && candidateIsSubtitleParentHijack(subCtx, cand) {
		score = min(score, 0.62)
		if b.EditionDelta >= 0 {
			b.EditionDelta = -0.05
		}
	}
	if matchedViaSubtitleInfix && !authorMatched {
		score = min(score, 0.65)
	}
	// LCP similarity guard against 1-2 char sibling-work misbinds (e.g. "优等生" vs "劣等生",
	// "爆焰" vs "祝福"): cross-script LCP requires author or explicit part corroboration, and
	// same-script LCP requires either explicit matching part number OR BOTH author corroboration
	// AND explicit spin-off markers on both sides.
	if matchedViaLCP {
		bothSpinoff := spCtx.hasSpinoff && candidateHasSpinoffMarker(cand)
		if matchedLCPCrossS {
			if !authorMatched && !partMatched {
				score = min(score, 0.65)
			}
		} else if !partMatched && (!authorMatched || !bothSpinoff) {
			score = min(score, 0.56)
		}
	}

	if sameScriptAuthorConflict {
		score = min(score, 0.65)
	}

	b.Final = score
	return score, b
}

// AuthorScript classifies the primary writing system of a creator name.
type AuthorScript int

const (
	AuthorScriptUnknown AuthorScript = iota
	AuthorScriptHan
	AuthorScriptKana
	AuthorScriptLatin
	AuthorScriptHangul
	AuthorScriptMixed
)

// DetectAuthorScript classifies the dominant writing system of a creator name
// after CJK/Unicode canonicalization.
func DetectAuthorScript(name string) AuthorScript {
	s := strings.TrimSpace(ToSimplified(name))
	if s == "" {
		return AuthorScriptUnknown
	}
	var han, kana, latin, hangul int
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			kana++
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		}
	}
	kinds := 0
	if han > 0 {
		kinds++
	}
	if kana > 0 {
		kinds++
	}
	if latin > 0 {
		kinds++
	}
	if hangul > 0 {
		kinds++
	}
	switch {
	case kinds == 0:
		return AuthorScriptUnknown
	case kinds == 1:
		switch {
		case han > 0:
			return AuthorScriptHan
		case kana > 0:
			return AuthorScriptKana
		case latin > 0:
			return AuthorScriptLatin
		default:
			return AuthorScriptHangul
		}
	default:
		return AuthorScriptMixed
	}
}

func filterRealCreators(raws []string) []string {
	var out []string
	seen := make(map[string]bool, len(raws))
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		k := NormalizeMatchKey(tok)
		if len([]rune(k)) < 2 || seen[k] {
			return
		}
		simp := strings.TrimSpace(ToSimplified(tok))
		if matchPublisher(tok) != "" ||
			matchPublisher(simp) != "" ||
			nonCreatorCreditRe.MatchString(simp) ||
			isNoiseBracket(tok) ||
			releaseCreditNoiseRe.MatchString(simp) ||
			ambiguousScanlators[strings.ToLower(simp)] {
			return
		}
		seen[k] = true
		out = append(out, tok)
	}
	for _, r := range raws {
		parts := splitAuthorsToken(r)
		if len(parts) > 0 {
			for _, p := range parts {
				add(p)
			}
		} else {
			add(r)
		}
	}
	return out
}

// AuthorsSameScriptConflict reports whether two creator lists both contain real
// human creators that fail to match and belong to the same directly comparable
// script (Han vs Han, Hangul vs Hangul, or Latin/Kana vs same script with
// PhoneticSkeletonF1 < 0.55). Publishers and non-creator credits are filtered
// out, and cross-script pairs (e.g. Romaji vs Kana/Han, Han vs Kana+Han) never
// trigger a conflict.
func AuthorsSameScriptConflict(queryAuthors, candAuthors []string) bool {
	qReal := filterRealCreators(queryAuthors)
	cReal := filterRealCreators(candAuthors)
	if len(qReal) == 0 || len(cReal) == 0 {
		return false
	}
	for _, qa := range qReal {
		for _, ca := range cReal {
			if authorsMatch(qa, ca) {
				return false
			}
		}
	}
	for _, qa := range qReal {
		sq := DetectAuthorScript(qa)
		for _, ca := range cReal {
			sc := DetectAuthorScript(ca)
			if sq != sc && PhoneticSkeletonF1(qa, ca) >= 0.55 {
				return false
			}
		}
	}
	for _, qa := range qReal {
		sq := DetectAuthorScript(qa)
		if sq != AuthorScriptHan && sq != AuthorScriptKana && sq != AuthorScriptLatin && sq != AuthorScriptHangul {
			continue
		}
		hasSameScript := false
		hasPhoneticNear := false
		for _, ca := range cReal {
			sc := DetectAuthorScript(ca)
			if sc != sq {
				continue
			}
			hasSameScript = true
			if (sq == AuthorScriptLatin || sq == AuthorScriptKana) && PhoneticSkeletonF1(qa, ca) >= 0.55 {
				hasPhoneticNear = true
				break
			}
		}
		if hasSameScript && !hasPhoneticNear {
			return true
		}
	}
	return false
}

func round3(value float64) float64 {
	return math.Round(value*1000) / 1000
}

func isExactPrimaryTitle(cand SubjectCandidate, exactKey string) bool {
	if exactKey == "" {
		return false
	}
	for _, raw := range [...]string{cand.NameCN, cand.Name} {
		if k := exactTitleKey(raw); k != "" && k == exactKey {
			return true
		}
		if k := NormalizeMatchKey(raw); k != "" && k == exactKey {
			return true
		}
	}
	return false
}

func sortSubjectCandidates(candidates []SubjectCandidate, exactQuery string, oneShot bool) {
	exactKey := exactTitleKey(StripArchiveExt(exactQuery))
	effectiveConf := func(c SubjectCandidate) (conf, eff float64, exact bool) {
		conf = c.Confidence
		if math.IsNaN(conf) {
			conf = 0
		}
		exact = c.Breakdown != nil && c.Breakdown.ExactTitle
		eff = conf
		if exact && c.Breakdown.PlatformDelta >= 0 {
			eff = conf + 0.05
		}
		if c.Breakdown != nil && c.Breakdown.PlatformDelta >= 0 && c.Breakdown.EditionDelta != 0 {
			eff += c.Breakdown.EditionDelta
		}
		return conf, eff, exact
	}
	slices.SortFunc(candidates, func(a, b SubjectCandidate) int {
		aConf, aEff, aExact := effectiveConf(a)
		bConf, bEff, bExact := effectiveConf(b)

		if aEff > bEff {
			return -1
		}
		if aEff < bEff {
			return 1
		}
		if aExact != bExact {
			if aExact {
				return -1
			}
			return 1
		}
		aPrimary := isExactPrimaryTitle(a, exactKey)
		bPrimary := isExactPrimaryTitle(b, exactKey)
		if aPrimary != bPrimary {
			if aPrimary {
				return -1
			}
			return 1
		}
		if aConf > bConf {
			return -1
		}
		if aConf < bConf {
			return 1
		}
		if !oneShot && a.IsSeries != b.IsSeries {
			if a.IsSeries {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
}

func compoundTitleScore(groups []compoundTitle, cand SubjectCandidate) (best float64, whole string, matchedExact bool) {
	exact := map[string]float64{}
	add := func(title string, score float64) {
		if key := exactTitleKey(title); key != "" {
			exact[key] = max(exact[key], score)
		}
	}
	add(cand.Name, 0.88)
	add(cand.NameCN, 0.88)
	for _, alias := range cand.AlternateTitles {
		add(alias.Title, 0.83)
	}
	for _, g := range groups {
		score := exact[exactTitleKey(g.whole)]
		// The weaker of the exact titles wins; a prefix or stripped edition
		// is not proof that the two names identify the same subject.
		partsScore, distinct := 0.88, map[string]bool{}
		for _, part := range g.parts {
			key := exactTitleKey(part)
			partsScore = min(partsScore, exact[key])
			distinct[key] = true
		}
		if len(distinct) > 1 {
			score = max(score, partsScore)
		}
		if score > best {
			best, whole = score, g.whole
		}
	}
	return best, whole, best > 0
}

func ordinaryTitleScore(query ParsedQuery, cand SubjectCandidate) (bestTitleScore float64, matchedIdx int, matchedQueryKey, matchedQueryRaw string, matchedExact, matchedViaLCP, matchedLCPCrossS bool) {
	var candKeys []string
	primaryKeys := map[string]bool{}
	fullKeys := map[string]bool{}
	queryFamilies := extractEditionFamiliesFromHints(query.EditionHints)
	qStructuralFams, qHasColor := splitEditionFamilies(queryFamilies)
	candFamilies := extractHighSpecEditionFamilies(cand.NameCN + " " + cand.Name)
	candStructuralFams, candHasColor := splitEditionFamilies(candFamilies)
	editionFamilyMatched := (len(qStructuralFams) > 0 && sharesEditionFamily(qStructuralFams, candStructuralFams)) ||
		(len(qStructuralFams) == 0 && qHasColor && candHasColor && len(candStructuralFams) == 0)
	addKey := func(raw string, primary bool) {
		k := NormalizeMatchKey(raw)
		if k == "" {
			return
		}
		candKeys = appendUniqueText(candKeys, k)
		fullKeys[k] = true
		if primary {
			primaryKeys[k] = true
		}
		simp := ToSimplified(raw)
		stripped := NormalizeMatchKey(editionRe.ReplaceAllString(simp, " "))
		if stripped != "" && stripped != k {
			candKeys = appendUniqueText(candKeys, stripped)
			if editionFamilyMatched && primary {
				primaryKeys[stripped] = true
				fullKeys[stripped] = true
			}
		}
		noParen := NormalizeMatchKey(stripTrailingParens(simp))
		if noParen != "" && noParen != k {
			candKeys = appendUniqueText(candKeys, noParen)
			if primary {
				primaryKeys[noParen] = true
			}
		}
		if withX := crossTitleKey(simp); withX != "" && withX != k {
			candKeys = appendUniqueText(candKeys, withX)
			fullKeys[withX] = true
			if primary {
				primaryKeys[withX] = true
			}
		}
		if rk := romanFoldTitleKey(simp); rk != "" && rk != k {
			candKeys = appendUniqueText(candKeys, rk)
			fullKeys[rk] = true
			if primary {
				primaryKeys[rk] = true
			}
		}
	}
	addKey(cand.NameCN, true)
	addKey(cand.Name, true)
	for _, alt := range cand.AlternateTitles {
		addKey(alt.Title, false)
	}
	if len(candKeys) == 0 {
		return 0, 0, "", "", false, false, false
	}

	for idx, qRaw := range query.Candidates {
		qk := NormalizeMatchKey(qRaw)
		if qk == "" {
			continue
		}
		rankPenalty := 0.0
		if idx > 1 {
			rankPenalty = float64(idx-1) * 0.02
		}
		for _, key := range [...]string{qk, crossTitleKey(qRaw), romanFoldTitleKey(qRaw)} {
			if key == "" {
				continue
			}
			for _, ck := range candKeys {
				s, isLCP, isCrossS := compareNormalizedKeysDetailed(key, ck, primaryKeys[ck])
				if s-rankPenalty > bestTitleScore {
					bestTitleScore = s - rankPenalty
					matchedIdx = idx
					matchedQueryKey = qk
					matchedQueryRaw = qRaw
					matchedExact = key == ck && fullKeys[ck]
					matchedViaLCP = isLCP
					matchedLCPCrossS = isCrossS
				}
			}
		}
	}
	return bestTitleScore, matchedIdx, matchedQueryKey, matchedQueryRaw, matchedExact, matchedViaLCP, matchedLCPCrossS
}

func authorsMatch(queryAuthor, candAuthor string) bool {
	qak := NormalizeMatchKey(queryAuthor)
	cak := NormalizeMatchKey(candAuthor)
	if len([]rune(qak)) < 2 || len([]rune(cak)) < 2 {
		return false
	}
	if cak == qak || strings.Contains(cak, qak) || strings.Contains(qak, cak) {
		return true
	}
	// Handle Romanized vs Kana given name sharing a >=2-Han-rune surname (e.g. "椎名Umi" vs "椎名うみ")
	qHan := leadingHanPrefix(ToSimplified(queryAuthor))
	cHan := leadingHanPrefix(ToSimplified(candAuthor))
	if len([]rune(qHan)) >= 2 && qHan == cHan {
		return true
	}
	return false
}

func leadingHanPrefix(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.Is(unicode.Han, r) {
			b.WriteRune(r)
		} else {
			break
		}
	}
	return b.String()
}

func compareNormalizedKeys(qk, ck string, isPrimary bool) float64 {
	s, _, _ := compareNormalizedKeysDetailed(qk, ck, isPrimary)
	return s
}

func compareNormalizedKeysDetailed(qk, ck string, isPrimary bool) (score float64, isLCP bool, isCrossScriptLCP bool) {
	if qk == ck {
		if isPrimary {
			return 0.88, false, false
		}
		return 0.83, false, false
	}
	qRunes := []rune(qk)
	cRunes := []rune(ck)
	minLen := min(len(qRunes), len(cRunes))
	maxLen := max(len(qRunes), len(cRunes))
	if minLen < 2 || maxLen == 0 {
		return 0, false, false
	}
	ratio := float64(minLen) / float64(maxLen)
	if strings.HasPrefix(ck, qk) || strings.HasPrefix(qk, ck) {
		if ratio >= 0.65 {
			return 0.68 + 0.14*ratio, false, false
		}
		if minLen >= 4 && ratio >= 0.45 {
			return 0.56 + 0.12*ratio, false, false
		}
	}
	if minLen >= 4 && (strings.Contains(ck, qk) || strings.Contains(qk, ck)) && ratio >= 0.55 {
		return 0.54 + 0.12*ratio, false, false
	}
	if lcpScore, _, _, crossS := lcpTitleSimilarity(qk, ck); lcpScore > 0 {
		return lcpScore, true, crossS
	}
	return 0, false, false
}

func ToScrapedMetadata(seriesName string, cand SubjectCandidate) database.ScrapedMetadata {
	return ToScrapedMetadataWithQuery(seriesName, ParsedQuery{}, cand)
}

func ToScrapedMetadataWithQuery(seriesName string, parsed ParsedQuery, cand SubjectCandidate) database.ScrapedMetadata {
	displayTitle := strings.TrimSpace(cand.NameCN)
	if displayTitle == "" {
		displayTitle = strings.TrimSpace(cand.Name)
	}
	if displayTitle == "" {
		displayTitle = seriesName
	}
	if suffix := strings.TrimSpace(parsed.SubfolderSuffix); suffix != "" {
		if !strings.Contains(ToSimplified(displayTitle), ToSimplified(suffix)) {
			displayTitle = fmt.Sprintf("%s（%s）", displayTitle, suffix)
		}
	}
	var altTitles []database.AlternateTitle
	if orig := strings.TrimSpace(cand.Name); orig != "" && orig != displayTitle {
		altTitles = append(altTitles, database.AlternateTitle{Label: "原名", Title: orig})
	}
	if seriesName != "" && seriesName != displayTitle && seriesName != cand.Name {
		altTitles = append(altTitles, database.AlternateTitle{Label: "目录名", Title: seriesName})
	}
	for _, alt := range cand.AlternateTitles {
		if alt.Title != "" && alt.Title != displayTitle && alt.Title != cand.Name {
			altTitles = append(altTitles, alt)
		}
	}
	coverURL := cand.CoverURL
	if coverURL == "" && cand.ID > 0 {
		coverURL = CoverEndpointURL(cand.ID)
	}
	status := cand.Status
	originalTitle := cand.Name
	for _, alt := range cand.AlternateTitles {
		if strings.TrimSpace(alt.Label) == "原名" && strings.TrimSpace(alt.Title) != "" {
			originalTitle = alt.Title
			break
		}
	}
	return database.ScrapedMetadata{
		SubjectID:         cand.ID,
		Confidence:        cand.Confidence,
		CoverURL:          coverURL,
		Score:             cand.Score,
		Rank:              cand.Rank,
		Status:            status,
		Title:             displayTitle,
		TitleSort:         displayTitle,
		Summary:           strings.TrimSpace(cand.Summary),
		Publisher:         strings.TrimSpace(cand.Publisher),
		ReadingDirection:  database.InferReadingDirection(cand.Tags, cand.Genres, originalTitle, cand.NameCN, ""),
		TotalBookCount:    cand.TotalVolumes,
		TotalEpisodeCount: cand.TotalEpisodes,
		ReleaseDate:       cand.ReleaseDate,
		Genres:            cand.Genres,
		Tags:              cand.Tags,
		Authors:           cand.Authors,
		AlternateTitles:   altTitles,
		Links: []database.WebLink{
			{Label: "Bangumi", URL: SubjectWebURL(cand.ID)},
		},
		IsNSFW: cand.NSFW,

		ReadingDirectionInferred: true,
	}
}
