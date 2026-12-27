package bangumi

// INVARIANT(§5.9, §5.10)

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	MatchDecisionMatched   = "matched"
	MatchDecisionAmbiguous = "ambiguous"
	MatchDecisionUnmatched = "unmatched"

	headBAutoMatchProb     = 0.78
	homonymGapMaxTop1Rank  = 2500
	homonymGapMinTop2Rank  = 15000
	homonymMarginThreshold = 0.12
)

// OfflineMatchOutcome carries the structured result of offline Bangumi matching,
// including ambiguous Top-3 candidate summaries for 3B modal disambiguation.
type OfflineMatchOutcome struct {
	Decision       string                   // matched | ambiguous | unmatched
	Metadata       database.ScrapedMetadata // Decision == matched 时有效
	BestConfidence float64
	TopCandidates  []SubjectCandidate                // 最多 3 条（供诊断与 UI）
	AmbiguousList  []database.ScrapeCandidateSummary // Decision == ambiguous 时保存的 Top-3 摘要
}

var reHeadBEditionSimp = regexp.MustCompile(`(?i)(?:完全版|完全收录版|爱藏版|愛藏版|新装再编版|新装版|文库版|豪华版|典藏版|珍藏版|究极版|终极版|宽开本|合订本|特装版|限定版|复刻版|画集|公式书|公式ガイド|导读|手册|设定集|攻略本?|外传|选集)`)

type headBCandidateMetrics struct {
	hit                            SearchHit
	feats                          [32]float32
	feats40                        [masmV2StructDim]float32
	structLogit                    float32
	compatGate                     float64
	usedSlowCE                     bool
	ceCrossDelta                   float64
	ceUnalignedTail                float64
	ceOODPen                       float64
	ruleScore                      float64
	breakdown                      ScoreBreakdown
	unclampedRule                  float64
	probB                          float64
	finalConf                      float64
	sortKey                        float64
	matchedIdx                     int
	matchedQKLen                   int
	bestPrefixMinLen               int
	isExact                        bool
	isExactPrimary                 bool
	matchedViaSplitAlias           bool
	matchedViaWeakSplitAlias       bool
	matchedViaLCP                  bool
	matchedLCPCrossScript          bool
	lcpUnverifiedCap               bool
	queryIsPrefixOfCand            bool
	doujinOODVeto                  bool
	authorlessShortFTSCap          bool
	effTotalVols                   int
	volFullMatch                   bool
	volNearFullMatch               bool
	volOverflowElim                bool
	incompleteEndedTooSmall        bool
	incompleteEndedStrictlySmaller bool
	completeTooSmallForCand        bool
	partConflict                   bool
	partMatched                    bool
	sequelGenConflict              bool
	spinoffParentSwallow           bool
	spinoffSuffixExactHit          bool
	subtitleParentHijack           bool
	subtitleInfixHit               bool
	soloCreatorExact               bool
	authorMatched                  bool
	authorExact                    bool
	matchedQACount                 int
	authorMismatch                 bool
	sameScriptAuthorConflict       bool
	platCompat                     float64
	edCompat                       float64
}

// BuildHeadBFeatures builds the 32-dimensional numerical feature vectors (F0..F31)
// matching tools/colab_train_scrape_micro.py:build_head_b_dataset dimension-for-dimension.
func BuildHeadBFeatures(
	query ParsedQuery,
	hits []SearchHit,
	targetIsOneShot bool,
	probe SeriesVolumeProbe,
	linkedTankobons map[int64]int,
) [][32]float32 {
	if len(hits) == 0 {
		return nil
	}
	metrics := computeHeadBCandidateMetrics(query, hits, targetIsOneShot, probe, linkedTankobons, nil)
	out := make([][32]float32, len(metrics))
	for i := range metrics {
		out[i] = metrics[i].feats
	}
	return out
}

// BuildHeadBFeaturesV2 builds the 40-dimensional numerical feature vectors (F0..F39)
// used by MASM v2's Fast Structural MLP and Slow MASM-CE v2 Stream 3.
func BuildHeadBFeaturesV2(
	query ParsedQuery,
	hits []SearchHit,
	targetIsOneShot bool,
	probe SeriesVolumeProbe,
	linkedTankobons map[int64]int,
) [][masmV2StructDim]float32 {
	if len(hits) == 0 {
		return nil
	}
	metrics := computeHeadBCandidateMetrics(query, hits, targetIsOneShot, probe, linkedTankobons, nil)
	out := make([][masmV2StructDim]float32, len(metrics))
	for i := range metrics {
		out[i] = metrics[i].feats40
	}
	return out
}

func computeHeadBCandidateMetrics(
	query ParsedQuery,
	hits []SearchHit,
	targetIsOneShot bool,
	probe SeriesVolumeProbe,
	linkedTankobons map[int64]int,
	engine *MicroEngine,
) []headBCandidateMetrics {
	n := len(hits)
	if n == 0 {
		return nil
	}

	var qKeys []string
	var qRawTitles []string
	for _, c := range query.Candidates {
		if k := NormalizeMatchKey(c); k != "" {
			if !slices.Contains(qKeys, k) {
				qKeys = append(qKeys, k)
				qRawTitles = append(qRawTitles, c)
			}
		}
	}
	if len(qKeys) == 0 && strings.TrimSpace(query.Raw) != "" {
		rawClean := StripArchiveExt(query.Raw)
		if k := NormalizeMatchKey(rawClean); k != "" {
			qKeys = append(qKeys, k)
			qRawTitles = append(qRawTitles, rawClean)
		}
	}

	qNovelRatio := 0.0
	if query.IsNovelHint {
		qNovelRatio = 1.0
	} else if probe.EpubRatio > 0 {
		qNovelRatio = min(1.0, max(0.0, probe.EpubRatio))
	}

	qLocalVols := 0
	qLocalCh := 0
	if probe.IsChapterMode {
		qLocalCh = probe.MaxChapter
	} else {
		qLocalVols = probe.NetVolumeCount
	}

	qPub := strings.ToLower(ToSimplified(strings.TrimSpace(query.Publisher)))
	queryFamilies := extractEditionFamiliesFromHints(query.EditionHints)
	qPart := extractQueryExplicitPartNumber(query)
	qSeqGen, qSeqBase := extractQueryTrailingSequelGen(query)
	spCtx := analyzeSpinoffQuery(query)
	subCtx := analyzeSubtitleQuery(query)
	queryHasDoujinOOD := HasExplicitDoujinOODMarker(query.Raw)
	queryHasConvOOD := HasExplicitConventionOODMarker(query.Raw)
	queryHasArtMagOOD := HasExplicitArtbookOrMagazineOODMarker(query.Raw)

	metrics := make([]headBCandidateMetrics, n)
	rawBases := make([]float64, n)
	rqs := make([]float64, n)
	exactCnt := 0

	for i, hit := range hits {
		cand := hit.Candidate
		m := &metrics[i]
		m.hit = hit

		kCN := NormalizeMatchKey(cand.NameCN)
		kJP := NormalizeMatchKey(cand.Name)
		var primKeys []string
		for _, raw := range []string{cand.NameCN, cand.Name} {
			if k := NormalizeMatchKey(raw); k != "" {
				primKeys = appendUniqueText(primKeys, k)
			}
			if ck := crossTitleKey(ToSimplified(raw)); ck != "" {
				primKeys = appendUniqueText(primKeys, ck)
			}
			if rk := romanFoldTitleKey(ToSimplified(raw)); rk != "" {
				primKeys = appendUniqueText(primKeys, rk)
			}
		}
		candAuthorPubKeys := buildSubjectAuthorPubKeys(cand.Authors, cand.Publisher)
		var kAlts []string
		var kSplitAlts map[string]bool
		var kIntactAlts map[string]bool
		var kWeakSplitAlts map[string]bool
		var kStrongAlts map[string]bool
		if len(cand.splitAliasKeys) > 0 {
			kSplitAlts = make(map[string]bool, len(cand.splitAliasKeys))
			for _, sk := range cand.splitAliasKeys {
				if sk != "" {
					kSplitAlts[sk] = true
				}
			}
		}
		if len(cand.weakSplitAliasKeys) > 0 {
			kWeakSplitAlts = make(map[string]bool, len(cand.weakSplitAliasKeys))
			for _, wk := range cand.weakSplitAliasKeys {
				if wk != "" {
					kWeakSplitAlts[wk] = true
				}
			}
		}
		for _, alt := range cand.AlternateTitles {
			rawTitle := strings.TrimSpace(alt.Title)
			parts := SplitSafeAliases(rawTitle)
			if len(parts) == 0 && rawTitle != "" {
				parts = []string{rawTitle}
			}
			isSplit := len(parts) > 1
			// Preserve intact sentence-style aliases containing "、" alongside split parts
			// so exact lookup and Head B never lose the original unsplit alias.
			if isSplit && strings.Contains(rawTitle, "、") {
				if rk := NormalizeMatchKey(rawTitle); rk != "" && !candAuthorPubKeys[rk] {
					kAlts = appendUniqueText(kAlts, rk)
					if rrk := romanFoldTitleKey(ToSimplified(rawTitle)); rrk != "" && rrk != rk {
						kAlts = appendUniqueText(kAlts, rrk)
					}
					if kIntactAlts == nil {
						kIntactAlts = make(map[string]bool)
					}
					kIntactAlts[rk] = true
					if kStrongAlts == nil {
						kStrongAlts = make(map[string]bool)
					}
					kStrongAlts[rk] = true
				}
			}
			for _, p := range parts {
				k := NormalizeMatchKey(p)
				if k == "" {
					continue
				}
				if isSplit && candAuthorPubKeys[k] {
					continue
				}
				kAlts = appendUniqueText(kAlts, k)
				if rk := romanFoldTitleKey(ToSimplified(p)); rk != "" && rk != k {
					kAlts = appendUniqueText(kAlts, rk)
				}
				if isSplit {
					if kSplitAlts == nil {
						kSplitAlts = make(map[string]bool)
					}
					kSplitAlts[k] = true
					if isWeakSplitAliasFragment(p, cand.NameCN, cand.Name) {
						if kWeakSplitAlts == nil {
							kWeakSplitAlts = make(map[string]bool)
						}
						kWeakSplitAlts[k] = true
					} else {
						if kStrongAlts == nil {
							kStrongAlts = make(map[string]bool)
						}
						kStrongAlts[k] = true
					}
				} else {
					if kSplitAlts == nil || !kSplitAlts[k] {
						if kIntactAlts == nil {
							kIntactAlts = make(map[string]bool)
						}
						kIntactAlts[k] = true
					}
					if kWeakSplitAlts == nil || !kWeakSplitAlts[k] {
						if kStrongAlts == nil {
							kStrongAlts = make(map[string]bool)
						}
						kStrongAlts[k] = true
					}
				}
			}
		}
		var cStripped []string
		for _, raw := range []string{cand.NameCN, cand.Name} {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			simp := ToSimplified(raw)
			if k := NormalizeMatchKey(reHeadBEditionSimp.ReplaceAllString(simp, " ")); k != "" {
				cStripped = appendUniqueText(cStripped, k)
			}
			if k := NormalizeMatchKey(editionRe.ReplaceAllString(simp, " ")); k != "" {
				cStripped = appendUniqueText(cStripped, k)
			}
			if k := NormalizeMatchKey(stripTrailingParens(simp)); k != "" {
				cStripped = appendUniqueText(cStripped, k)
			}
		}
		allCKeys := make([]string, 0, len(primKeys)+len(kAlts))
		allCKeys = append(allCKeys, primKeys...)
		allCKeys = append(allCKeys, kAlts...)

		var (
			exactPrim           float64
			exactAlias          float64
			exactStrip          float64
			bestTitle           float64
			bestPrefix          float64
			bestPrefixMinLen    int
			bestEdit            float64
			bestF1              float64
			matchedIdx          int
			matchedQK           string
			matchedViaLCP       bool
			matchedLCPCrossS    bool
			queryIsPrefixOfCand bool
		)
		if len(qKeys) > 0 {
			matchedQK = qKeys[0]
		}

		for qi, qk := range qKeys {
			if qk == "" {
				continue
			}
			qCross := ""
			qRoman := ""
			if qi < len(qRawTitles) {
				qCross = crossTitleKey(qRawTitles[qi])
				qRoman = romanFoldTitleKey(qRawTitles[qi])
			}
			pen := float64(max(0, qi-1)) * 0.02
			for _, ck := range primKeys {
				if qk == ck || (qCross != "" && qCross == ck) || (qRoman != "" && qRoman == ck) {
					exactPrim = 1.0
					sc := 0.88 - pen
					if sc > bestTitle {
						bestTitle, matchedIdx, matchedQK = sc, qi, qk
						matchedViaLCP, matchedLCPCrossS = false, false
					}
					bestPrefix, bestEdit, bestF1 = 1.0, 1.0, 1.0
					if rl := len([]rune(qk)); rl > bestPrefixMinLen {
						bestPrefixMinLen = rl
					}
				}
			}
			for _, ck := range kAlts {
				if qk == ck || (qCross != "" && qCross == ck) || (qRoman != "" && qRoman == ck) {
					exactAlias = 1.0
					sc := 0.83 - pen
					if sc > bestTitle {
						bestTitle, matchedIdx, matchedQK = sc, qi, qk
						matchedViaLCP, matchedLCPCrossS = false, false
					}
					bestPrefix = max(bestPrefix, 1.0)
					if rl := len([]rune(qk)); rl > bestPrefixMinLen {
						bestPrefixMinLen = rl
					}
					bestEdit = max(bestEdit, 1.0)
					bestF1 = max(bestF1, 1.0)
				}
			}
			for _, ck := range cStripped {
				if qk == ck || (qRoman != "" && qRoman == ck) {
					exactStrip = 1.0
					sc := 0.82 - pen
					if sc > bestTitle {
						bestTitle, matchedIdx, matchedQK = sc, qi, qk
						matchedViaLCP, matchedLCPCrossS = false, false
					}
				}
			}
			if exactPrim < 1.0 && exactAlias < 1.0 {
				limitC := min(len(allCKeys), 5)
				qRunes := []rune(qk)
				for _, ck := range allCKeys[:limitC] {
					if ck == "" {
						continue
					}
					cRunes := []rune(ck)
					ml := min(len(qRunes), len(cRunes))
					xl := max(len(qRunes), len(cRunes))
					rat := 0.0
					if xl > 0 {
						rat = float64(ml) / float64(xl)
					}
					if ml >= 2 && (strings.HasPrefix(ck, qk) || strings.HasPrefix(qk, ck)) {
						if rat > bestPrefix || (rat == bestPrefix && ml > bestPrefixMinLen) {
							bestPrefix = rat
							bestPrefixMinLen = ml
						}
						if len(qRunes) >= 4 && len(cRunes) > len(qRunes) && strings.HasPrefix(ck, qk) && rat >= 0.50 {
							queryIsPrefixOfCand = true
						}
						sc := 0.0
						if rat >= 0.65 {
							sc = 0.68 + 0.14*rat - pen
						} else if ml >= 4 && rat >= 0.45 {
							sc = 0.56 + 0.12*rat - pen
						}
						if sc > bestTitle {
							bestTitle, matchedIdx, matchedQK = sc, qi, qk
						}
					} else if ml >= 4 && (strings.Contains(ck, qk) || strings.Contains(qk, ck)) && rat >= 0.55 {
						sc := 0.54 + 0.12*rat - pen
						if sc > bestTitle {
							bestTitle, matchedIdx, matchedQK = sc, qi, qk
						}
					} else if lcpSc, lcpRat, lcpLen, crossS := lcpTitleSimilarity(qk, ck); lcpSc > 0 {
						if lcpRat > bestPrefix || (lcpRat == bestPrefix && lcpLen > bestPrefixMinLen) {
							bestPrefix = lcpRat
							bestPrefixMinLen = lcpLen
						}
						sc := lcpSc - pen
						if sc > bestTitle {
							bestTitle, matchedIdx, matchedQK = sc, qi, qk
							matchedViaLCP, matchedLCPCrossS = true, crossS
						}
					}
					if bestF1 < 0.99 {
						if cf := charMultisetF1(qk, ck); cf > bestF1 {
							bestF1 = cf
						}
					}
					if bestEdit < 0.99 && bestF1 >= 0.25 {
						if es := levenshteinSim(qk, ck); es > bestEdit {
							bestEdit = es
						}
					}
				}
			}
		}

		// Authors (F9..F13)
		var cAuthorRaw []string
		var cAuthorKeys []string
		hasRealCA := false
		for _, a := range cand.Authors {
			an := strings.TrimSpace(a.Name)
			if an == "" {
				continue
			}
			if k := NormalizeMatchKey(an); len([]rune(k)) >= 2 {
				cAuthorRaw = append(cAuthorRaw, an)
				cAuthorKeys = appendUniqueText(cAuthorKeys, k)
				if matchPublisher(an) == "" && !nonCreatorCreditRe.MatchString(ToSimplified(an)) {
					hasRealCA = true
				}
			}
			for _, part := range splitAuthorsToken(an) {
				if k := NormalizeMatchKey(part); len([]rune(k)) >= 2 {
					cAuthorRaw = append(cAuthorRaw, part)
					cAuthorKeys = appendUniqueText(cAuthorKeys, k)
					if matchPublisher(part) == "" && !nonCreatorCreditRe.MatchString(ToSimplified(part)) {
						hasRealCA = true
					}
				}
			}
		}

		// Filter query authors: exclude publisher/noise/scanlator credits and bracket tokens
		// identical to matchedQK (including edition-stripped variants) unless they genuinely
		// match one of the candidate's authors.
		type qAuthItem struct {
			raw string
			key string
		}
		var effQAuthors []qAuthItem
		seenQAK := make(map[string]bool, len(query.Authors))
		for _, qa := range query.Authors {
			qak := NormalizeMatchKey(qa)
			if len([]rune(qak)) < 2 || seenQAK[qak] {
				continue
			}
			qaSimp := strings.TrimSpace(ToSimplified(qa))
			strippedQAK := NormalizeMatchKey(editionRe.ReplaceAllString(qaSimp, " "))
			isNonAuthorToken := qak == matchedQK ||
				(strippedQAK != "" && strippedQAK == matchedQK) ||
				isNoiseBracket(qa) ||
				matchPublisher(qa) != "" ||
				releaseCreditNoiseRe.MatchString(qaSimp) ||
				ambiguousScanlators[strings.ToLower(qaSimp)]
			if isNonAuthorToken {
				matchesCandAuthor := false
				for _, ca := range cAuthorRaw {
					if authorsMatch(qa, ca) {
						matchesCandAuthor = true
						break
					}
				}
				if !matchesCandAuthor {
					continue
				}
			}
			seenQAK[qak] = true
			effQAuthors = append(effQAuthors, qAuthItem{raw: qa, key: qak})
		}

		hasQA := 0.0
		if len(effQAuthors) > 0 {
			hasQA = 1.0
		}
		hasCA := 0.0
		if len(cAuthorKeys) > 0 {
			hasCA = 1.0
		}
		authExact := 0.0
		authFuzzy := 0.0
		matchedQA := 0
		if len(effQAuthors) > 0 && len(cAuthorKeys) > 0 {
			for _, qa := range effQAuthors {
				hitThis := false
				for _, cak := range cAuthorKeys {
					if qa.key == cak {
						authExact = 1.0
						authFuzzy = 1.0
						hitThis = true
						break
					}
				}
				if !hitThis {
					for _, caRaw := range cAuthorRaw {
						if authorsMatch(qa.raw, caRaw) {
							authFuzzy = 1.0
							hitThis = true
							break
						}
					}
				}
				if hitThis {
					matchedQA++
				}
			}
		}
		coauthRatio := 0.0
		if len(effQAuthors) > 0 {
			coauthRatio = float64(matchedQA) / float64(len(effQAuthors))
		}
		// Positive-only soft author disambiguation (from unbracketed "Author - Title" or
		// "042_Title_Author_v01-08"): boosts when matching a real candidate creator while
		// never inflicting authorMismatch or sameScriptAuthorConflict on non-matches.
		var softMatchedRaws []string
		if len(effQAuthors) == 0 && len(query.SoftAuthors) > 0 && len(cAuthorKeys) > 0 {
			for _, sa := range query.SoftAuthors {
				sak := NormalizeMatchKey(sa)
				if len([]rune(sak)) < 2 || sak == matchedQK {
					continue
				}
				hitThis := false
				for _, cak := range cAuthorKeys {
					if sak == cak {
						authExact = 1.0
						authFuzzy = 1.0
						hitThis = true
						break
					}
				}
				if !hitThis {
					for _, caRaw := range cAuthorRaw {
						if authorsMatch(sa, caRaw) {
							authFuzzy = 1.0
							hitThis = true
							break
						}
					}
				}
				if hitThis {
					matchedQA++
					softMatchedRaws = append(softMatchedRaws, sa)
				}
			}
			if matchedQA > 0 {
				hasQA = 1.0
				coauthRatio = float64(matchedQA) / float64(len(query.SoftAuthors))
			}
		}

		// Platform & media (F14..F18)
		plat := cand.Platform
		isComic := 0.0
		if plat == PlatformComic {
			isComic = 1.0
		} else if plat == 0 {
			isComic = 0.5
		}
		isNovel := 0.0
		if plat == PlatformNovel {
			isNovel = 1.0
		}
		isOther := 0.0
		if plat >= 1003 && plat <= 1006 {
			isOther = 1.0
		}
		platCompat := 0.0
		if qNovelRatio > 0.5 {
			if plat == PlatformNovel {
				platCompat = 1.0
			} else if plat == PlatformComic {
				platCompat = -1.0
			}
		} else {
			if plat == PlatformComic {
				platCompat = 1.0
			} else if plat == PlatformNovel {
				platCompat = -1.0
			} else if isOther > 0 {
				platCompat = -0.5
			}
		}

		// Series vs one-shot compatibility (F19)
		serCompat := 0.0
		if (!targetIsOneShot && cand.IsSeries) || (targetIsOneShot && !cand.IsSeries) {
			serCompat = 1.0
		} else if !targetIsOneShot && !cand.IsSeries && qLocalVols >= 2 {
			serCompat = -0.5
		}

		// Edition compatibility (F20)
		// Cosmetic color/layout tags (全彩 / 彩色版 / 全彩版 / 双页版) never penalize
		// a standard main edition, while unrelated structural re-editions (e.g. 文库版 /
		// 完全版 / 完全收录版) stay penalized when the query did not ask for them.
		qStructuralFams, qHasColor := splitEditionFamilies(queryFamilies)
		qNonCosmeticHints := nonCosmeticEditionHints(query.EditionHints)
		candTitleComb := ToSimplified(cand.NameCN + " " + cand.Name)
		candAliasTitleComb := candTitleComb
		for _, alt := range cand.AlternateTitles {
			if strings.TrimSpace(alt.Title) != "" {
				candAliasTitleComb += " " + ToSimplified(alt.Title)
			}
		}
		candAllFams := extractHighSpecEditionFamilies(candTitleComb)
		candAliasFams := extractHighSpecEditionFamilies(candAliasTitleComb)
		candStructuralFams, candHasColor := splitEditionFamilies(candAllFams)
		candAliasStructuralFams, candAliasHasColor := splitEditionFamilies(candAliasFams)
		candHasEd := len(candStructuralFams) > 0 || reHeadBEditionSimp.MatchString(candTitleComb)
		edCompat := 0.0
		switch {
		case len(qStructuralFams) > 0:
			switch {
			case sharesEditionFamily(qStructuralFams, candStructuralFams) || sharesEditionFamily(qStructuralFams, candAliasStructuralFams):
				edCompat = 1.0
			case candHasEd:
				edCompat = -1.0
			default:
				edCompat = -0.3
			}
		case qHasColor:
			switch {
			case (candHasColor || candAliasHasColor) && !candHasEd:
				edCompat = 1.0
			case candHasEd:
				edCompat = -0.5
			default:
				edCompat = 0.0
			}
		case len(qNonCosmeticHints) > 0:
			matchedEd := false
			for _, ed := range qNonCosmeticHints {
				if ed != "" && strings.Contains(candTitleComb, ToSimplified(ed)) {
					matchedEd = true
					break
				}
			}
			switch {
			case matchedEd:
				edCompat = 1.0
			case candHasEd:
				edCompat = -1.0
			default:
				edCompat = -0.3
			}
		default:
			if candHasEd || candHasColor {
				edCompat = -0.5
			}
		}

		// Publisher match (F21 & F32 multi-publisher support including 1B TW/HK licensees)
		pubMatch := matchMultiPublisher(qPub, cand.Publisher)

		// Smart net volume & episode compatibility (F22..F25)
		hasExplicitTotalVols := cand.TotalVolumes != nil && *cand.TotalVolumes > 0
		effVols := effectiveCandidateVolumes(cand, linkedTankobons)
		qCompleteVols := 0
		if probe.HasCompleteMarker && !probe.HasIncompleteMarker && !probe.IsChapterMode {
			qCompleteVols = probe.ExplicitCompleteVols
			if qCompleteVols <= 0 {
				qCompleteVols = qLocalVols
			}
		}
		effLocalVols := qLocalVols
		if effLocalVols <= 0 && qCompleteVols > 0 {
			effLocalVols = qCompleteVols
		}
		hasVolEv := 0.0
		if effLocalVols > 0 && effVols > 0 {
			hasVolEv = 1.0
		}
		volFull := 0.0
		volOver := 0.0
		volFullMatch := false
		volNearFullMatch := false
		volOverflowElim := false
		incompleteEndedTooSmall := false
		incompleteEndedStrictlySmaller := false
		completeTooSmallForCand := false
		if hasVolEv > 0 {
			if !probe.HasIncompleteMarker {
				if (effLocalVols >= 2 && effLocalVols == effVols) || (qCompleteVols == 1 && effVols == 1) {
					volFull = 1.0
					volFullMatch = true
				} else if effLocalVols >= 3 && absInt(effLocalVols-effVols) <= 1 {
					volFull = 0.5
					volNearFullMatch = true
				}
				// Symmetric reverse overflow guard: an explicit completed total count such as
				// "[7完]" / "[6完]" / "[31完]" / "[1完]" must never bind to a much longer
				// main series (e.g. 16 / 20 / 42 / 27 volumes). Skip when the query carries an
				// explicit re-edited edition family (完全版/文库版/爱藏版/合订本) that has compressed
				// volume counts relative to a plain standard edition (candStructuralFams empty).
				compressedReeditionVsPlain := hasReeditedEditionFamily(qStructuralFams) &&
					!sharesEditionFamily(qStructuralFams, candStructuralFams)
				if qCompleteVols >= 1 && !compressedReeditionVsPlain {
					revTol := max(2, int(math.Ceil(0.20*float64(qCompleteVols))))
					if effVols > qCompleteVols+revTol {
						completeTooSmallForCand = true
						volOver = max(volOver, min(1.0, float64(effVols-qCompleteVols)/max(4.0, float64(effVols))))
					}
				}
			} else if effLocalVols >= 1 && effVols <= effLocalVols && strings.EqualFold(cand.Status, "ENDED") {
				// Explicit incomplete collection marker (e.g. "[6卷未]" / "[未完]") means local
				// net volumes is strictly a lower bound; an already ENDED edition with <= N
				// volumes cannot hold the remaining uncollected volumes.
				incompleteEndedTooSmall = true
				if effVols < effLocalVols {
					incompleteEndedStrictlySmaller = true
				}
				volOver = max(volOver, 0.45)
			}
			// Forward volume-overflow elimination MUST only use book-probed NetVolumeCount
			// (qLocalVols > 0 after IsChapterMode check), never an unprobed folder tag like
			// "[158完]" that could be chapter-numbered.
			if qLocalVols > 0 {
				tol := max(2, int(math.Ceil(0.15*float64(effVols))))
				if qLocalVols > effVols+tol {
					// Authoritative TotalVolumes eliminates on standard tolerance; linked-tankobon
					// fallback may miss 1-2 volumes on Bangumi so require a wider >=2x / +5 margin
					// before hard elimination (otherwise apply soft penalty).
					hardElim := strings.EqualFold(cand.Status, "ENDED") &&
						(hasExplicitTotalVols || qLocalVols >= max(effVols*2, effVols+5))
					if hardElim {
						volOver = min(1.0, float64(qLocalVols-effVols)/max(3.0, float64(effVols)))
						volOverflowElim = true
					} else {
						volOver = max(volOver, min(0.35, 0.2*float64(qLocalVols-effVols)/max(3.0, float64(effVols))))
					}
				}
			}
		}

		// Explicit multi-part arc / sequel generation / spin-off parent-swallow checks.
		partConflict := false
		partMatched := false
		if qPart > 0 {
			if cParts := extractCandidatePartNumbers(cand); len(cParts) > 0 {
				if slices.Contains(cParts, qPart) {
					partMatched = true
				} else {
					partConflict = true
				}
			}
		}
		isExact := exactPrim > 0.5 || exactAlias > 0.5
		if isExact {
			exactCnt++
		}
		sequelGenConflict := qSeqGen >= 2 && !candidateHasSequelGen(cand, qSeqGen) && !candidateIsOmnibusCollection(cand) &&
			!(isExact && candidateIsDistinctSubtitleFromSequelBase(cand, qSeqBase))
		spinoffParentSwallow := spCtx.hasSpinoff && candidateIsSpinoffParentSwallow(spCtx, cand)
		subtitleParentHijack := !partMatched && candidateIsSubtitleParentHijack(subCtx, cand)
		subtitleInfixHit := false
		if !subtitleParentHijack && subCtx.subHanKey != "" {
			if subSc, subStemHit, subRec := subtitleInfixMatchScore(subCtx, cand); subStemHit && subRec >= 0.60 {
				subtitleInfixHit = true
				if subSc > bestTitle {
					bestTitle = subSc
					matchedViaLCP = false
					matchedLCPCrossS = false
				}
				if adjF1 := 0.72 + 0.20*subRec; adjF1 > bestF1 {
					bestF1 = adjF1
				}
			}
		}

		effEp := 0
		if cand.TotalEpisodes != nil && *cand.TotalEpisodes > 0 {
			effEp = *cand.TotalEpisodes
		}
		epCompat := 0.0
		if qLocalCh > 0 && effEp > 0 {
			epTol := max(5, int(math.Ceil(0.2*float64(effEp))))
			if qLocalCh <= effEp {
				epCompat = 1.0
			} else if strings.EqualFold(cand.Status, "ENDED") && qLocalCh > effEp+epTol {
				epCompat = -1.0
				volOverflowElim = true
			}
		}

		// Score & Rank (F26..F27)
		scoreNorm := 0.0
		if cand.Score != nil && *cand.Score > 0 {
			scoreNorm = min(1.0, *cand.Score/10.0)
		}
		rq := headBRankQuality(cand.Rank)

		authMissPenalty := 0.0
		if hasQA > 0 && hasCA > 0 && authFuzzy == 0 && bestTitle < 0.86 {
			authMissPenalty = 0.08
		}
		rawBase := bestTitle +
			0.14*authFuzzy -
			authMissPenalty +
			0.08*platCompat +
			0.05*serCompat +
			0.05*edCompat +
			0.06*volFull -
			0.35*volOver +
			0.02*rq
		if partMatched {
			rawBase += 0.08
		}
		if partConflict {
			rawBase -= 0.50
		}
		if sequelGenConflict {
			rawBase -= 0.30
		}
		if spinoffParentSwallow {
			rawBase -= 0.30
		}
		if subtitleParentHijack {
			rawBase -= 0.30
		}

		tierNorm := recallTierNorm(hit.RecallTier)

		var f [32]float32
		f[0] = float32(max(0.0, bestTitle))
		f[1] = float32(exactPrim)
		f[2] = float32(exactAlias)
		f[3] = float32(exactStrip)
		f[4] = float32(bestPrefix)
		f[5] = float32(bestEdit)
		f[6] = float32(bestF1)
		f[7] = float32(1.0 / (1.0 + float64(matchedIdx)))
		f[8] = float32(min(1.0, float64(len([]rune(matchedQK)))/12.0))
		f[9] = float32(hasQA)
		f[10] = float32(hasCA)
		f[11] = float32(authExact)
		f[12] = float32(authFuzzy)
		f[13] = float32(coauthRatio)
		f[14] = float32(isComic)
		f[15] = float32(isNovel)
		f[16] = float32(isOther)
		f[17] = float32(qNovelRatio)
		f[18] = float32(platCompat)
		f[19] = float32(serCompat)
		f[20] = float32(edCompat)
		f[21] = float32(pubMatch)
		f[22] = float32(hasVolEv)
		f[23] = float32(volFull)
		f[24] = float32(volOver)
		f[25] = float32(epCompat)
		f[26] = float32(scoreNorm)
		f[27] = float32(rq)
		// f[28..30] filled across group below
		f[31] = float32(tierNorm)

		// Rule score & breakdown
		ruleScore, breakdown := scoreCandidateDetailedWithSubCtx(query, subCtx, cand, targetIsOneShot)
		if ruleScore == 0 && cand.Confidence > 0 {
			ruleScore = cand.Confidence
			if cand.Breakdown != nil {
				breakdown = *cand.Breakdown
			} else {
				breakdown.Final = ruleScore
			}
		}
		unclampedRule := breakdown.TitleScore +
			breakdown.PlatformDelta +
			breakdown.SeriesBonus +
			breakdown.EditionDelta +
			breakdown.AuthorDelta +
			breakdown.ScanlatorPenalty +
			breakdown.ShortTitlePenalty +
			breakdown.PopularityBonus
		if unclampedRule <= 0 && ruleScore > 0 {
			unclampedRule = ruleScore
		}
		if breakdown.PopularityBonus == 0 && rq > 0 {
			unclampedRule += 0.005 * rq
		}

		isExactPrimary := exactPrim > 0.5 || (len(qKeys) > 0 && (qKeys[0] == kCN || qKeys[0] == kJP))
		matchedViaSplitAlias := exactPrim < 0.5 && exactAlias > 0.5 &&
			kSplitAlts != nil && kSplitAlts[matchedQK] && !kIntactAlts[matchedQK]
		matchedViaWeakSplitAlias := exactPrim < 0.5 && exactAlias > 0.5 &&
			kWeakSplitAlts != nil && kWeakSplitAlts[matchedQK] && !kStrongAlts[matchedQK]

		m.feats = f
		// Populate 40-dim MASM v2 structural features (F0..F31 + F32..F39).
		// Skip phonetic F1 computation on exact matches (O(1) fast path = 1.0).
		copy(m.feats40[:32], f[:])
		yearCompat := releaseYearUpperCompat(query.Raw, cand.ReleaseDate)
		// Artbook/magazine OOD veto only blocks serialized multi-volume comics from being
		// hijacked by "[Author] Title 公式画集 Artbook" while preserving genuine single-volume
		// Bangumi artbooks/guidebooks whose canonical title omits the word "画集".
		artMagHijacksSeries := queryHasArtMagOOD && cand.IsSeries && (effVols == 0 || effVols >= 2) && !candidateLooksArtbookOrMagazine(cand)
		doujinOODVeto := (queryHasDoujinOOD && !candidateLooksDoujinOrEvent(cand, queryHasConvOOD)) || artMagHijacksSeries
		phonF1 := 1.0
		if !isExact {
			phonF1 = bestCandidatePhoneticF1(qRawTitles, cand)
		}
		candHasExtraSub := 0.0
		if queryIsPrefixOfCand && subCtx.subHanKey == "" && !spCtx.hasSpinoff && !candidateHasSpinoffMarker(cand) {
			candHasExtraSub = 1.0
		}
		queryHasExtraSub := 0.0
		if subCtx.subHanKey != "" || spCtx.hasSpinoff {
			queryHasExtraSub = 1.0
		}
		subSignal := 0.0
		if subtitleInfixHit {
			subSignal = 1.0
		} else if subtitleParentHijack {
			subSignal = -1.0
		}
		authorMismatchBool := hasQA > 0.5 && hasRealCA && authFuzzy < 0.5
		m.feats40[32] = float32(pubMatch)
		m.feats40[33] = float32(yearCompat)
		if doujinOODVeto {
			m.feats40[34] = 1.0
		}
		m.feats40[35] = float32(phonF1)
		m.feats40[36] = float32(candHasExtraSub)
		m.feats40[37] = float32(queryHasExtraSub)
		m.feats40[38] = float32(subSignal)
		if authorMismatchBool {
			m.feats40[39] = 1.0
		}

		m.ruleScore = ruleScore
		m.breakdown = breakdown
		m.unclampedRule = unclampedRule
		m.matchedIdx = matchedIdx
		m.matchedQKLen = len([]rune(matchedQK))
		m.bestPrefixMinLen = bestPrefixMinLen
		m.isExact = isExact
		m.isExactPrimary = isExactPrimary
		m.matchedViaSplitAlias = matchedViaSplitAlias
		m.matchedViaWeakSplitAlias = matchedViaWeakSplitAlias
		m.matchedViaLCP = matchedViaLCP
		m.matchedLCPCrossScript = matchedLCPCrossS
		m.queryIsPrefixOfCand = queryIsPrefixOfCand && candHasExtraSub > 0.5 && !candidateHasTrailingSequelNum(cand)
		m.doujinOODVeto = doujinOODVeto
		bothSpinoff := spCtx.hasSpinoff && candidateHasSpinoffMarker(cand)
		if matchedViaLCP {
			if matchedLCPCrossS {
				m.lcpUnverifiedCap = authFuzzy < 0.5 && !partMatched
			} else {
				m.lcpUnverifiedCap = !partMatched && (authFuzzy < 0.5 || !bothSpinoff)
			}
		}
		if !sequelGenConflict && !isExact && hasMissingTrailingSequelToken(qRawTitles, cand) {
			sequelGenConflict = true
		}
		m.effTotalVols = effVols
		m.volFullMatch = volFullMatch
		m.volNearFullMatch = volNearFullMatch
		m.volOverflowElim = volOverflowElim
		m.incompleteEndedTooSmall = incompleteEndedTooSmall
		m.incompleteEndedStrictlySmaller = incompleteEndedStrictlySmaller
		m.completeTooSmallForCand = completeTooSmallForCand
		m.partConflict = partConflict
		m.partMatched = partMatched
		m.sequelGenConflict = sequelGenConflict
		spinoffSuffixExactHit := false
		if spCtx.hasSpinoff {
			for _, qk := range qKeys[:min(2, len(qKeys))] {
				for _, ck := range primKeys {
					if len([]rune(ck)) >= 4 && len(qk) > len(ck) && strings.HasSuffix(qk, ck) {
						spinoffSuffixExactHit = true
						break
					}
				}
				if spinoffSuffixExactHit {
					break
				}
			}
		}
		m.spinoffParentSwallow = spinoffParentSwallow
		m.spinoffSuffixExactHit = spinoffSuffixExactHit
		m.subtitleParentHijack = subtitleParentHijack
		m.subtitleInfixHit = subtitleInfixHit
		if authFuzzy > 0.5 && (len(effQAuthors) > 0 || len(softMatchedRaws) > 0) {
			qaRaws := softMatchedRaws
			if len(effQAuthors) > 0 {
				qaRaws = make([]string, len(effQAuthors))
				for qi, qa := range effQAuthors {
					qaRaws[qi] = qa.raw
				}
			}
			if mc, tc := candidateRealCreatorMatchPrecision(qaRaws, cand); tc > 0 && mc == tc {
				m.soloCreatorExact = true
			}
		}
		m.authorMatched = authFuzzy > 0.5
		m.authorExact = authExact > 0.5
		m.matchedQACount = matchedQA
		m.authorMismatch = len(effQAuthors) > 0 && hasRealCA && authFuzzy < 0.5
		if m.authorMismatch {
			qaRaws := make([]string, len(effQAuthors))
			for qi, qa := range effQAuthors {
				qaRaws[qi] = qa.raw
			}
			m.sameScriptAuthorConflict = AuthorsSameScriptConflict(qaRaws, cAuthorRaw)
		}
		m.platCompat = platCompat
		m.edCompat = edCompat

		rawBases[i] = rawBase
		rqs[i] = rq
	}

	// Fill listwise group context F28..F30 and score with Head B (if loaded).
	// Regional Chinese releases (HK/TW/digital thick editions or truncated licenses)
	// frequently have fewer volumes than the Japanese tankobon total (e.g. 8 vs 11,
	// 15 vs 25, 17 vs 24, 150 vs 203). Therefore, for an exact-title + author-matched
	// candidate, only enforce the reverse [N完] veto when a compatible competing
	// candidate (matching title >= 0.72, compatible platform, no conflict) actually
	// matches the local volume count; non-exact/prefix matches (spin-offs, sequels,
	// single-volume guidebooks) and authorless matches ALWAYS enforce the hard veto.
	for i := range metrics {
		if !metrics[i].completeTooSmallForCand || !metrics[i].isExact || !metrics[i].authorMatched {
			continue
		}
		hasCompatVolCompetitor := false
		for j := range metrics {
			if j == i {
				continue
			}
			c := &metrics[j]
			if (c.volFullMatch || c.volNearFullMatch) &&
				c.feats[0] >= 0.72 &&
				c.platCompat >= 0 &&
				!c.authorMismatch &&
				!c.partConflict &&
				!c.sequelGenConflict &&
				!c.spinoffParentSwallow &&
				!c.subtitleParentHijack {
				hasCompatVolCompetitor = true
				break
			}
		}
		if !hasCompatVolCompetitor {
			metrics[i].completeTooSmallForCand = false
			if metrics[i].feats[24] > 0 && !metrics[i].volOverflowElim && !metrics[i].incompleteEndedTooSmall {
				rawBases[i] += 0.35 * float64(metrics[i].feats[24])
				metrics[i].feats[24] = 0
				metrics[i].feats40[24] = 0
			}
		}
	}

	exactCntNorm := min(1.0, math.Log1p(float64(exactCnt))/math.Log1p(10.0))
	// Pass 1: fill group features F28..F30 and run Fast Path structural scoring.
	for i := range metrics {
		otherRaw := 0.0
		hasOtherRaw := false
		otherRQ := 0.0
		hasOtherExactRQ := false
		for j := range metrics {
			if j == i {
				continue
			}
			if !hasOtherRaw || rawBases[j] > otherRaw {
				otherRaw = rawBases[j]
				hasOtherRaw = true
			}
			if metrics[j].isExact && (!hasOtherExactRQ || rqs[j] > otherRQ) {
				otherRQ = rqs[j]
				hasOtherExactRQ = true
			}
		}
		if !hasOtherRaw {
			otherRaw = 0.0
		}
		if !hasOtherExactRQ {
			otherRQ = 0.0
		}

		m := &metrics[i]
		m.feats[28] = float32(exactCntNorm)
		m.feats[29] = float32(clampFloat64(rawBases[i]-otherRaw, -1.0, 1.0))
		m.feats[30] = float32(clampFloat64(rqs[i]-otherRQ, -1.0, 1.0))
		m.feats40[28] = m.feats[28]
		m.feats40[29] = m.feats[29]
		m.feats40[30] = m.feats[30]

		if engine != nil {
			sLogit, fastProb, cGate := engine.ScoreHeadBV2(m.feats40)
			m.structLogit = sLogit
			m.probB = fastProb
			m.compatGate = cGate
		}
	}

	// Fast/Slow Cascade (Module 4): wake Slow MASM-CE v2 only when Fast Path is NOT
	// a clear conflict-free Tier-1 lock-in (top1 >= 0.90, margin >= 0.20, no homonym tie).
	if engine != nil && engine.HasCrossEncoder() && len(metrics) > 0 {
		bestIdx := 0
		secondProb := 0.0
		for i := range metrics {
			if metrics[i].probB > metrics[bestIdx].probB {
				bestIdx = i
			}
		}
		for i := range metrics {
			if i != bestIdx && metrics[i].probB > secondProb {
				secondProb = metrics[i].probB
			}
		}
		top1 := &metrics[bestIdx]
		top1Conflict := top1.volOverflowElim || top1.partConflict || top1.sequelGenConflict ||
			top1.completeTooSmallForCand || top1.spinoffParentSwallow || top1.subtitleParentHijack ||
			top1.lcpUnverifiedCap || top1.authorMismatch || top1.doujinOODVeto || top1.platCompat < 0 || top1.edCompat < 0
		deadOODNoHope := top1.probB < 0.05 && top1.ruleScore < 0.42 && !top1.authorMatched &&
			top1.hit.RecallTier != RecallTierPhonetic && top1.hit.RecallTier != RecallTierBiEncoder
		if deadOODNoHope {
			for i := range metrics {
				if metrics[i].hit.RecallTier == RecallTierPhonetic || metrics[i].hit.RecallTier == RecallTierBiEncoder ||
					metrics[i].authorMatched || metrics[i].feats40[35] >= 0.65 {
					deadOODNoHope = false
					break
				}
			}
		}
		if !deadOODNoHope && ShouldWakeSlowCrossEncoder(top1.probB, secondProb, top1.hit.RecallTier, top1.isExact, top1Conflict, exactCnt >= 2) {
			primaryRaw := ""
			if len(qRawTitles) > 0 {
				primaryRaw = qRawTitles[0]
			} else {
				primaryRaw = StripArchiveExt(query.Raw)
			}
			// Strip cosmetic color/scan tags before passing into Slow MASM-CE v2 so tags
			// like "数码全彩" / "双页版" never trigger spurious unaligned-tail penalties.
			if cleanedCE := cleanQueryTitleForCE(primaryRaw); cleanedCE != "" {
				primaryRaw = cleanedCE
			}
			if qCache := engine.PrepareCrossEncoderQuery(primaryRaw); qCache != nil {
				// Rank indices by initial fast score and run Slow CE on Top-8 only.
				order := make([]int, len(metrics))
				for i := range order {
					order[i] = i
				}
				if len(order) > cascadeSlowTopK {
					slices.SortFunc(order, func(a, b int) int {
						sa := metrics[a].probB + 0.5*rawBases[a]
						sb := metrics[b].probB + 0.5*rawBases[b]
						if sa > sb {
							return -1
						}
						if sa < sb {
							return 1
						}
						return 0
					})
					order = order[:cascadeSlowTopK]
				}
				for _, idx := range order {
					m := &metrics[idx]
					bestCandTitle := pickBestCandidateTitleForCE(primaryRaw, m.hit.Candidate)
					ceRes := engine.ScoreCrossEncoderV2(qCache, bestCandTitle, float64(m.structLogit), m.compatGate)
					m.probB = ceRes.Prob
					m.usedSlowCE = true
					m.ceCrossDelta = ceRes.CrossLexPhonDelta
					m.ceUnalignedTail = ceRes.UnalignedTailPen
					m.ceOODPen = ceRes.OODPriorPen
				}
			}
		}
	}

	// Pass 2: combine neural probability with deterministic rules, floors, and hard vetoes.
	hasCleanExactInBatch := false
	for _, item := range metrics {
		if !item.volOverflowElim && !item.partConflict && !item.sequelGenConflict &&
			!item.completeTooSmallForCand && !item.spinoffParentSwallow && !item.subtitleParentHijack && !item.doujinOODVeto &&
			!item.sameScriptAuthorConflict &&
			item.isExact && item.platCompat >= 0 && !item.incompleteEndedTooSmall {
			hasCleanExactInBatch = true
			break
		}
	}
	for i := range metrics {
		m := &metrics[i]

		// Adjust rule score using smart net volume / episode evidence.
		volAdj := 0.0
		switch {
		case m.volOverflowElim:
			volAdj = -0.55
		case m.completeTooSmallForCand:
			volAdj = -0.35
		case m.incompleteEndedTooSmall:
			volAdj = -0.10
		case m.feats[24] > 0:
			volAdj = -0.12 * float64(m.feats[24])
		case m.volFullMatch:
			volAdj = 0.06
		case m.volNearFullMatch:
			volAdj = 0.03
		}
		if probe.IsChapterMode && m.feats[25] > 0.5 {
			volAdj += 0.03
		}

		adjustedRule := m.ruleScore + volAdj
		if m.volOverflowElim {
			adjustedRule = min(adjustedRule, 0.40)
		}
		adjustedRule = round3(min(0.99, max(0.0, adjustedRule)))

		unclampedAdj := m.unclampedRule + volAdj
		if m.isExact && m.platCompat >= 0 {
			unclampedAdj += 0.05
		}
		if m.partMatched && m.platCompat >= 0 {
			unclampedAdj += 0.08
		}
		if m.soloCreatorExact && m.platCompat >= 0 {
			unclampedAdj += 0.04
		}

		// Hard guard against:
		// 1) Explicit author conflict on short titles (<=3 runes) or derived/split non-primary aliases
		//    (while still allowing intact >=4-rune official primary/alias matches with cross-script
		//    Romaji-vs-Kana author spelling variants when exactCnt == 1),
		// 2) Ultra-short weak split-alias fragments without author corroboration,
		// 3) Explicit multi-part conflict, sequel generation conflict, symmetric [N完] reverse
		//    overflow, spin-off parent-swallow, subtitle/generation-prefix parent-hijack, and
		//    explicit doujin-event/CG/fanbox OOD markers against commercial manga entries.
		authorConflictHardCap := m.authorMismatch && (m.matchedQKLen <= 3 || !m.isExact || m.matchedViaSplitAlias)
		weakSplitNoAuthorCap := m.matchedViaWeakSplitAlias && !m.authorMatched
		m.authorlessShortFTSCap = m.hit.RecallTier == RecallTierFTS && !m.isExact && !m.authorMatched &&
			(m.matchedQKLen <= 3 || (m.matchedQKLen <= 4 && float64(m.feats[5]) < 0.72))
		hasStructuralVeto := m.volOverflowElim || m.partConflict || m.sequelGenConflict || m.completeTooSmallForCand || m.spinoffParentSwallow || m.subtitleParentHijack || m.lcpUnverifiedCap || m.doujinOODVeto || m.authorlessShortFTSCap

		// Author-corroborated prefix-inclusion / LCP spin-off / explicit part-match / omitted-subtitle floors
		// (only when zero structural/volume/OOD veto exists).
		prefixAuthorFloor := 0.0
		if !hasStructuralVeto && !m.incompleteEndedTooSmall && m.feats[24] == 0 &&
			!m.authorMismatch && m.platCompat >= 0 && m.edCompat >= 0 {
			if m.authorExact && m.matchedQKLen >= 4 && m.bestPrefixMinLen >= 4 && float64(m.feats[4]) >= 0.80 {
				if m.matchedQACount >= 2 {
					prefixAuthorFloor = 0.80
				} else {
					prefixAuthorFloor = 0.76
				}
			}
			// Asymmetric omitted-subtitle tolerance (e.g. "[Author1×Author2][.hack//Link]" ->
			// ".hack//Link 黄昏骑士团"): ONLY when query carries NO extra subtitle, candidate
			// starts with the full query title (>=4 runes, ratio >=0.50), candidate is NOT a
			// spin-off/sequel, and exact creator evidence matches.
			if m.queryIsPrefixOfCand && m.authorMatched {
				if m.matchedQACount >= 2 || m.soloCreatorExact {
					if 0.82 > prefixAuthorFloor {
						prefixAuthorFloor = 0.82
					}
				} else if m.authorExact && float64(m.feats[4]) >= 0.60 {
					if 0.78 > prefixAuthorFloor {
						prefixAuthorFloor = 0.78
					}
				}
			}
			// Explicit Part match floor (e.g. "Series PART7" [24完] -> Part 7 24-vol entry,
			// or "Series 数码全彩 第2部 战斗潮流 7卷全" -> Part 2 with near-full volume or high F1).
			if m.partMatched && (m.authorMatched || m.volFullMatch || m.volNearFullMatch || float64(m.feats[6]) >= 0.80) && float64(m.feats[4]) >= 0.45 {
				pf := 0.78
				if m.authorMatched && m.volFullMatch {
					pf = 0.82
				}
				if pf > prefixAuthorFloor {
					prefixAuthorFloor = pf
				}
			}
			// Verified Tier 2E/2F Phonetic & Bi-Encoder floor: requires BOTH author match
			// + high phonetic skeleton F1 (>=0.75) + Slow MASM-CE v2 cross-agreement with
			// low unaligned-tail/OOD penalty and zero structural/volume/edition vetoes.
			if (m.hit.RecallTier == RecallTierPhonetic || m.hit.RecallTier == RecallTierBiEncoder) && m.authorMatched && float64(m.feats40[35]) >= 0.75 &&
				m.usedSlowCE && m.ceCrossDelta > 0.25 && m.ceUnalignedTail < 0.85 && m.ceOODPen < 0.85 {
				pf := 0.78
				if m.volFullMatch {
					pf = 0.82
				}
				if pf > prefixAuthorFloor {
					prefixAuthorFloor = pf
				}
			}
			// Long-common-prefix spin-off floor corroborated by author + exact completed volumes
			// (e.g. 12-rune LCP + matching author + 7==7 volumes).
			if m.authorMatched && m.volFullMatch && float64(m.feats[0]) >= 0.68 && float64(m.feats[4]) >= 0.55 {
				if 0.80 > prefixAuthorFloor {
					prefixAuthorFloor = 0.80
				}
			}
			// Genuine cross-infix sub-series floor: candidate matches BOTH parent Stem (incl.
			// distinct Latin acronym) and >=60% of SubTitle Han chars (with の->之) + author match.
			if m.subtitleInfixHit && m.authorMatched {
				sf := 0.86
				if m.volFullMatch {
					sf = 0.88
				}
				if sf > prefixAuthorFloor {
					prefixAuthorFloor = sf
				}
			}
		}
		// Independent spin-off subtitle exact suffix floor: when query carries an explicit
		// spin-off tag (e.g. "Parent 外传 SubTitle") and the Bangumi spin-off entry omits
		// "外传" (so edCompat == -0.3) while its primary title (>=4 runes) is an exact suffix
		// of the query with corroborated author(s) and zero structural/volume/OOD vetoes.
		if !hasStructuralVeto && !m.incompleteEndedTooSmall && m.feats[24] == 0 &&
			!m.authorMismatch && m.platCompat >= 0 && m.edCompat >= -0.35 &&
			m.spinoffSuffixExactHit && m.authorMatched {
			sf := 0.84
			if m.volFullMatch {
				sf = 0.88
			}
			if sf > prefixAuthorFloor {
				prefixAuthorFloor = sf
			}
		}

		applyStructuralCaps := func(val float64) float64 {
			if m.doujinOODVeto {
				val = min(val, 0.45)
			}
			if authorConflictHardCap || weakSplitNoAuthorCap {
				val = min(val, 0.58)
			}
			if m.sameScriptAuthorConflict {
				val = min(val, 0.65)
			}
			if m.platCompat < 0 {
				val = min(val, 0.62)
			}
			if m.incompleteEndedTooSmall && (hasCleanExactInBatch || m.incompleteEndedStrictlySmaller) {
				val = min(val, 0.62)
			}
			if m.authorlessShortFTSCap {
				val = min(val, 0.65)
			}
			if m.lcpUnverifiedCap {
				if m.matchedLCPCrossScript {
					val = min(val, 0.65)
				} else {
					val = min(val, 0.56)
				}
			}
			if m.spinoffParentSwallow || m.subtitleParentHijack {
				val = min(val, 0.62)
			}
			if m.completeTooSmallForCand {
				val = min(val, 0.60)
			}
			if m.sequelGenConflict {
				val = min(val, 0.58)
			}
			if m.partConflict {
				val = min(val, 0.35)
			}
			return val
		}

		if engine != nil {
			probB := m.probB
			if m.volOverflowElim {
				m.finalConf = round3(min(0.42, min(adjustedRule, probB*0.5)))
				m.sortKey = m.finalConf - 1.0
			} else {
				fused := 0.55*adjustedRule + 0.45*probB
				hasTitleOrAuthorVolSupport := float64(m.feats[0]) >= 0.50 ||
					float64(m.feats[6]) >= 0.55 ||
					(m.authorMatched && (float64(m.feats[6]) >= 0.35 || m.volFullMatch || float64(m.feats40[35]) >= 0.65)) ||
					(m.usedSlowCE && m.compatGate >= 0.65 && float64(m.feats40[35]) >= 0.72 && (m.volFullMatch || m.feats40[32] >= 1.0))
				if probB >= headBAutoMatchProb && hasTitleOrAuthorVolSupport && !m.authorMismatch && !weakSplitNoAuthorCap && !hasStructuralVeto && m.platCompat >= 0 {
					fused = max(fused, probB)
				}
				// Protect unique non-homonym exact matches (>=4 runes, non-split) against cross-script
				// author spelling variants (e.g. Romaji "Koge-Donbo" vs Katakana "コゲどんぼ") when rule
				// evidence is strong, while refusing to override deterministic same-script author conflict
				// or author mismatch on short (<=3 rune) / derived / split non-primary titles.
				if m.isExact && exactCnt == 1 && m.platCompat >= 0 && m.edCompat >= -0.3 && adjustedRule >= 0.80 &&
					!weakSplitNoAuthorCap && !authorConflictHardCap && !m.sameScriptAuthorConflict && !hasStructuralVeto &&
					(!m.authorMismatch || (m.matchedIdx == 0 && m.matchedQKLen >= 4)) {
					fused = max(fused, 0.85*adjustedRule+0.15*probB)
				}
				if prefixAuthorFloor > 0 {
					fused = max(fused, prefixAuthorFloor)
				}
				// Guard against blind pure-author binding (zero title/volume support) and scanlator/wrong-author hijacks.
				if !hasTitleOrAuthorVolSupport && !m.isExact {
					fused = min(fused, 0.65)
				}
				if m.authorMismatch && (!m.isExact || m.matchedIdx > 0 || m.ruleScore < AutoMatchMinConfidence) {
					fused = min(fused, 0.65)
				}
				fused = applyStructuralCaps(fused)
				m.finalConf = round3(min(0.99, max(0.0, fused)))
				edSortDelta := 0.0
				if m.edCompat < 0 {
					// Ensure standard main editions (edCompat == 0) outrank unrequested
					// structural re-editions (e.g. 文库版 / 完全收录版 / 完全版) even when
					// edition-stripping inflated the re-edition's stripped-title score.
					edSortDelta = 0.25 * m.edCompat
				} else if m.edCompat > 0.5 {
					edSortDelta = 0.08
				}
				sortProb := probB
				if prefixAuthorFloor > sortProb {
					sortProb = prefixAuthorFloor
				}
				m.sortKey = unclampedAdj + 0.45*sortProb + edSortDelta
				if m.partConflict || m.doujinOODVeto {
					m.sortKey = m.finalConf - 1.0
				} else if m.sequelGenConflict || m.completeTooSmallForCand || m.spinoffParentSwallow || m.subtitleParentHijack || m.lcpUnverifiedCap {
					m.sortKey = min(m.sortKey, m.finalConf) - 0.5
				} else if authorConflictHardCap || weakSplitNoAuthorCap {
					m.sortKey = min(m.sortKey, m.finalConf)
				}
			}
		} else {
			conf := adjustedRule
			if prefixAuthorFloor > 0 {
				conf = max(conf, prefixAuthorFloor)
			}
			conf = applyStructuralCaps(conf)
			m.finalConf = round3(min(0.99, max(0.0, conf)))
			edSortDelta := 0.0
			if m.edCompat < 0 {
				edSortDelta = 0.25 * m.edCompat
			} else if m.edCompat > 0.5 {
				edSortDelta = 0.08
			}
			if m.volOverflowElim || m.partConflict || m.doujinOODVeto {
				m.sortKey = m.finalConf - 1.0
			} else if m.sequelGenConflict || m.completeTooSmallForCand || m.spinoffParentSwallow || m.subtitleParentHijack || m.lcpUnverifiedCap {
				m.sortKey = min(unclampedAdj, m.finalConf) - 0.5
			} else if authorConflictHardCap || weakSplitNoAuthorCap {
				m.sortKey = min(unclampedAdj, m.finalConf)
			} else {
				m.sortKey = unclampedAdj + edSortDelta
			}
		}

		m.hit.Candidate.Confidence = m.finalConf
		bd := m.breakdown
		bd.Final = m.finalConf
		m.hit.Candidate.Breakdown = &bd
	}

	return metrics
}

// EvaluateOfflineMatch performs list-aware Head B reranking, ended-volume overflow
// elimination, and the 2A homonym anti-misbind decision gate.
func EvaluateOfflineMatch(
	seriesName string,
	query ParsedQuery,
	hits []SearchHit,
	targetIsOneShot bool,
	probe SeriesVolumeProbe,
	linkedTankobons map[int64]int,
	engine *MicroEngine,
) OfflineMatchOutcome {
	if len(hits) == 0 {
		return OfflineMatchOutcome{Decision: MatchDecisionUnmatched}
	}
	if !probe.HasIncompleteMarker && hasIncompleteVolumeMarker(seriesName) {
		probe.HasIncompleteMarker = true
	}
	if !probe.HasIncompleteMarker && !probe.HasCompleteMarker {
		if compVols, ok := extractExplicitCompleteVolumes(seriesName); ok {
			probe.HasCompleteMarker = true
			probe.ExplicitCompleteVols = compVols
		}
	}

	metrics := computeHeadBCandidateMetrics(query, hits, targetIsOneShot, probe, linkedTankobons, engine)

	slices.SortFunc(metrics, func(a, b headBCandidateMetrics) int {
		if a.volOverflowElim != b.volOverflowElim {
			if !a.volOverflowElim {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(sortKeyBucket(b.sortKey), sortKeyBucket(a.sortKey)); c != 0 {
			return c
		}
		if a.isExact != b.isExact {
			if a.isExact {
				return -1
			}
			return 1
		}
		if a.isExactPrimary != b.isExactPrimary {
			if a.isExactPrimary {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(sortKeyBucket(b.finalConf), sortKeyBucket(a.finalConf)); c != 0 {
			return c
		}
		if !targetIsOneShot && a.hit.Candidate.IsSeries != b.hit.Candidate.IsSeries {
			if a.hit.Candidate.IsSeries {
				return -1
			}
			return 1
		}
		if a.hit.Candidate.Rank != b.hit.Candidate.Rank {
			if a.hit.Candidate.Rank > 0 && (b.hit.Candidate.Rank == 0 || a.hit.Candidate.Rank < b.hit.Candidate.Rank) {
				return -1
			}
			if b.hit.Candidate.Rank > 0 && (a.hit.Candidate.Rank == 0 || b.hit.Candidate.Rank < a.hit.Candidate.Rank) {
				return 1
			}
		}
		if a.hit.Candidate.ID < b.hit.Candidate.ID {
			return -1
		}
		if a.hit.Candidate.ID > b.hit.Candidate.ID {
			return 1
		}
		return 0
	})

	topCands := make([]SubjectCandidate, 0, min(3, len(metrics)))
	for i := 0; i < len(metrics) && i < 3; i++ {
		topCands = append(topCands, metrics[i].hit.Candidate)
	}
	best := metrics[0]
	outcome := OfflineMatchOutcome{
		Decision:       MatchDecisionUnmatched,
		BestConfidence: best.finalConf,
		TopCandidates:  topCands,
	}

	if best.volOverflowElim {
		return outcome
	}

	// Collect qualified exact homonym competitors (not eliminated by volume overflow,
	// structural part/sequel/complete-volume/spinoff/subtitle/OOD vetoes, deterministic
	// same-script author conflict, or cross-media conflict).
	hasCleanExact := false
	for _, m := range metrics {
		if !m.volOverflowElim && !m.partConflict && !m.sequelGenConflict &&
			!m.completeTooSmallForCand && !m.spinoffParentSwallow && !m.subtitleParentHijack && !m.doujinOODVeto &&
			!m.sameScriptAuthorConflict &&
			m.isExact && m.platCompat >= 0 && !m.incompleteEndedTooSmall {
			hasCleanExact = true
			break
		}
	}
	var qualifiedHomonyms []headBCandidateMetrics
	for _, m := range metrics {
		if m.volOverflowElim || m.partConflict || m.sequelGenConflict ||
			m.completeTooSmallForCand || m.spinoffParentSwallow || m.subtitleParentHijack || m.doujinOODVeto ||
			m.sameScriptAuthorConflict ||
			!m.isExact || m.platCompat < 0 {
			continue
		}
		if m.incompleteEndedTooSmall && (hasCleanExact || m.incompleteEndedStrictlySmaller) {
			continue
		}
		qualifiedHomonyms = append(qualifiedHomonyms, m)
	}

	queryFamilies := extractEditionFamiliesFromHints(query.EditionHints)
	qStructuralFams, _ := splitEditionFamilies(queryFamilies)

	homonymTieBroken := false
	if len(qualifiedHomonyms) >= 2 {
		top1 := qualifiedHomonyms[0]
		top2 := qualifiedHomonyms[1]

		uniqueAuthor := top1.authorMatched && !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.authorMatched
		})
		// Co-author precision tiebreaker: when query provides multiple creators (e.g.
		// writer × artist like "A×B") and top1 matches strictly more query authors than
		// every competing exact homonym, top1 is decisively identified.
		uniqueCoAuthor := top1.matchedQACount >= 2 && !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.matchedQACount >= top1.matchedQACount
		})
		hasBetterAuthorCompetitor := anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return (m.authorMatched && !top1.authorMatched) || m.matchedQACount > top1.matchedQACount
		})
		// Primary-over-alias tiebreaker: when top1 matches the exact primary title while
		// all competitors only matched via aliases (and top1 has equal-or-better author &
		// platform alignment without author mismatch). When query has no matching author,
		// ONLY break the tie if every viable competitor matched via a split/weak alias —
		// intact official regional aliases stay under the 2A brake so an obscure primary
		// title never swallows a popular work's HK/TW official translation.
		allViableCompetitorsSplitAlias := !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.finalConf >= 0.65 && !m.matchedViaSplitAlias && !m.matchedViaWeakSplitAlias
		})
		uniquePrimaryOverAlias := top1.isExactPrimary && !top1.authorMismatch &&
			top1.platCompat >= top2.platCompat &&
			!hasBetterAuthorCompetitor &&
			(top1.authorMatched || allViableCompetitorsSplitAlias) &&
			!anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
				return m.isExactPrimary
			})
		// Multi-publisher tiebreaker (1B): when query explicitly names a canonical known
		// regional licensee publisher (e.g. 东立/尖端/玉皇朝), top1 has no author conflict
		// or inferior author match, EVERY viable competitor has a non-empty Publisher
		// (avoiding treating missing publisher metadata as a contradiction), and ONLY top1
		// matches the query publisher.
		allViableHavePublisher := !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.finalConf >= 0.65 && strings.TrimSpace(m.hit.Candidate.Publisher) == ""
		})
		uniquePublisher := top1.feats40[32] > 0.5 && !top1.authorMismatch &&
			!hasBetterAuthorCompetitor &&
			matchPublisher(ToSimplified(query.Publisher)) != "" &&
			allViableHavePublisher &&
			top1.platCompat >= top2.platCompat &&
			!anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
				return m.feats40[32] > 0.5
			})
		uniqueVolFull := top1.volFullMatch && !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.volFullMatch
		})
		uniqueEdition := len(qStructuralFams) > 0 && top1.edCompat > 0.5 && !anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
			return m.edCompat > 0
		})
		nationalGap := top1.hit.Candidate.Rank > 0 &&
			top1.hit.Candidate.Rank <= homonymGapMaxTop1Rank &&
			!anyMetricHas(qualifiedHomonyms[1:], func(m headBCandidateMetrics) bool {
				return m.hit.Candidate.Rank > 0 && m.hit.Candidate.Rank <= homonymGapMinTop2Rank
			}) &&
			top1.platCompat >= top2.platCompat

		if uniqueAuthor || uniqueCoAuthor || uniquePrimaryOverAlias || uniquePublisher || uniqueVolFull || uniqueEdition || nationalGap {
			homonymTieBroken = true
		} else {
			// Check whether the top-2 exact homonyms are genuinely competitive.
			// If both are viable and lack decisive author/volume/edition/gap separation,
			// brake to MatchDecisionAmbiguous instead of blind-binding.
			if top1.finalConf >= 0.65 && (top1.finalConf-top2.finalConf < homonymMarginThreshold || top2.finalConf >= 0.65) {
				// If query supplied an explicit author and NEITHER homonym matched it and
				// neither reached AutoMatchMinConfidence, prefer unmatched over ambiguous.
				if !(top1.authorMismatch && top2.authorMismatch && top1.finalConf < AutoMatchMinConfidence) {
					outcome.Decision = MatchDecisionAmbiguous
					outcome.BestConfidence = top1.finalConf
					outcome.AmbiguousList = buildAmbiguousSummaries(qualifiedHomonyms, metrics, 3)
					return outcome
				}
			}
		}
	}

	// Single surviving exact homonym (e.g. after volume overflow elimination) or
	// disambiguated winner / ordinary best candidate: only fall back to
	// qualifiedHomonyms[0] when metrics[0] itself fails the match threshold,
	// preserving legal non-exact high-confidence winners (such as author-corroborated
	// prefix/part/phonetic matches).
	if !candidatePassesMatchThreshold(best, hasCleanExact, engine) && len(qualifiedHomonyms) >= 1 {
		best = qualifiedHomonyms[0]
	}
	if engine != nil && engine.HasConformal() {
		return applyMondrianConformalDecision(seriesName, query, best, metrics, qualifiedHomonyms, homonymTieBroken, topCands, hasCleanExact, engine)
	}
	if candidatePassesMatchThreshold(best, hasCleanExact, engine) {
		if biEncoderRequiresAmbiguousBrake(best) {
			outcome.Decision = MatchDecisionAmbiguous
			outcome.BestConfidence = best.finalConf
			outcome.AmbiguousList = buildAmbiguousSummaries(qualifiedHomonyms, metrics, 3)
			return outcome
		}
		outcome.Decision = MatchDecisionMatched
		outcome.BestConfidence = best.finalConf
		outcome.Metadata = ToScrapedMetadataWithQuery(seriesName, query, best.hit.Candidate)
		return outcome
	}

	return outcome
}

// biEncoderRequiresAmbiguousBrake enforces the Tier 2F (RecallTierBiEncoder)
// anti-blind-bind safety brake: candidates recalled solely by the bi-encoder
// without verified author corroboration and without strong ordered literal title
// overlap (`feats[0] >= 0.50`) must never silently auto-bind (unordered bag-of-
// letters `feats[6]` is intentionally excluded so Romaji vowel-sharing coincidences
// like "nanairoinko" vs "nyankoi" cannot bypass the brake); at high confidence they
// downgrade to MatchDecisionAmbiguous with Top-3 confirmation cards.
func biEncoderRequiresAmbiguousBrake(m headBCandidateMetrics) bool {
	return m.hit.RecallTier == RecallTierBiEncoder &&
		!m.authorMatched &&
		!m.isExact &&
		float64(m.feats[0]) < 0.50
}

func candidateHasHardVeto(m headBCandidateMetrics, hasCleanExact bool) bool {
	if m.platCompat < 0 || m.sameScriptAuthorConflict {
		return true
	}
	if m.incompleteEndedTooSmall && (hasCleanExact || m.incompleteEndedStrictlySmaller) {
		return true
	}
	if m.volOverflowElim || m.partConflict || m.sequelGenConflict || m.completeTooSmallForCand || m.spinoffParentSwallow || m.subtitleParentHijack || m.lcpUnverifiedCap || m.doujinOODVeto || m.authorlessShortFTSCap {
		return true
	}
	if m.matchedViaWeakSplitAlias && !m.authorMatched {
		return true
	}
	if m.authorMismatch && (m.matchedQKLen <= 3 || !m.isExact || m.matchedViaSplitAlias) {
		return true
	}
	return false
}

func candidatePassesMatchThreshold(m headBCandidateMetrics, hasCleanExact bool, engine *MicroEngine) bool {
	if candidateHasHardVeto(m, hasCleanExact) {
		return false
	}
	if m.finalConf >= AutoMatchMinConfidence {
		return true
	}
	if engine != nil && m.probB >= headBAutoMatchProb && !m.authorMismatch && m.platCompat >= 0 {
		hasSupport := float64(m.feats[0]) >= 0.50 ||
			float64(m.feats[6]) >= 0.55 ||
			(m.authorMatched && (float64(m.feats[6]) >= 0.35 || m.volFullMatch || float64(m.feats40[35]) >= 0.65)) ||
			(m.usedSlowCE && m.compatGate >= 0.65 && float64(m.feats40[35]) >= 0.72 && (m.volFullMatch || m.feats40[32] >= 1.0))
		return hasSupport
	}
	return false
}

func buildAmbiguousSummaries(qualified, all []headBCandidateMetrics, limit int) []database.ScrapeCandidateSummary {
	out := make([]database.ScrapeCandidateSummary, 0, limit)
	seen := make(map[int64]bool, limit)
	add := func(m headBCandidateMetrics) {
		if len(out) >= limit || m.hit.Candidate.ID <= 0 || seen[m.hit.Candidate.ID] {
			return
		}
		seen[m.hit.Candidate.ID] = true
		c := m.hit.Candidate
		authors := make([]string, 0, len(c.Authors))
		for _, a := range c.Authors {
			if name := strings.TrimSpace(a.Name); name != "" {
				authors = appendUniqueText(authors, name)
			}
		}
		platLabel := strings.TrimSpace(c.PlatformLabel)
		if platLabel == "" {
			platLabel = PlatformName(c.Platform)
		}
		var totalVols *int
		if c.TotalVolumes != nil && *c.TotalVolumes > 0 {
			v := *c.TotalVolumes
			totalVols = &v
		} else if m.effTotalVols > 0 {
			v := m.effTotalVols
			totalVols = &v
		}
		var scorePtr *float64
		if c.Score != nil && *c.Score > 0 {
			sc := *c.Score
			scorePtr = &sc
		}
		coverURL := strings.TrimSpace(c.CoverURL)
		if coverURL == "" {
			coverURL = CoverEndpointURL(c.ID)
		}
		parts := []string{"同名候选"}
		if platLabel != "" {
			parts = append(parts, platLabel)
		}
		if m.authorMatched {
			parts = append(parts, "作者命中")
		}
		if totalVols != nil && *totalVols > 0 {
			parts = append(parts, fmt.Sprintf("%d卷", *totalVols))
		}
		if c.Rank > 0 {
			parts = append(parts, fmt.Sprintf("排名#%d", c.Rank))
		}
		out = append(out, database.ScrapeCandidateSummary{
			SubjectID:     c.ID,
			Name:          c.Name,
			NameCN:        c.NameCN,
			Authors:       authors,
			PlatformLabel: platLabel,
			TotalVolumes:  totalVols,
			Rank:          c.Rank,
			Score:         scorePtr,
			Confidence:    m.finalConf,
			CoverURL:      coverURL,
			Reason:        strings.Join(parts, " · "),
		})
	}
	for _, m := range qualified {
		add(m)
	}
	for _, m := range all {
		if !m.volOverflowElim {
			add(m)
		}
	}
	return out
}

func anyMetricHas(items []headBCandidateMetrics, pred func(headBCandidateMetrics) bool) bool {
	for _, m := range items {
		if pred(m) {
			return true
		}
	}
	return false
}

func hasDistinctParsedAuthor(parsed ParsedQuery) bool {
	if len(parsed.Authors) == 0 {
		return false
	}
	primaryKey := ""
	if len(parsed.Candidates) > 0 {
		primaryKey = NormalizeMatchKey(parsed.Candidates[0])
	}
	for _, a := range parsed.Authors {
		k := NormalizeMatchKey(a)
		if len([]rune(k)) >= 2 && k != primaryKey {
			return true
		}
	}
	return false
}

func effectiveCandidateVolumes(cand SubjectCandidate, linkedTankobons map[int64]int) int {
	if cand.TotalVolumes != nil && *cand.TotalVolumes > 0 {
		return *cand.TotalVolumes
	}
	if linkedTankobons != nil && linkedTankobons[cand.ID] > 0 {
		return linkedTankobons[cand.ID]
	}
	return 0
}

func headBRankQuality(rank int) float64 {
	if rank <= 0 {
		return 0.0
	}
	return max(0.0, 1.0-math.Log10(float64(rank))/5.0)
}

func recallTierNorm(tier int) float64 {
	switch tier {
	case RecallTierExact:
		return 1.0
	case RecallTierPrefix:
		return 0.75
	case RecallTierFTS:
		return 0.50
	case RecallTierAuthor:
		return 0.25
	case RecallTierPhonetic:
		return 0.15
	case RecallTierBiEncoder:
		return 0.12
	default:
		return 1.0
	}
}

func bestCandidatePhoneticF1(qRawTitles []string, cand SubjectCandidate) float64 {
	if len(qRawTitles) == 0 {
		return 0
	}
	best := 0.0
	qLim := min(2, len(qRawTitles))
	for qi := 0; qi < qLim; qi++ {
		qt := qRawTitles[qi]
		for _, raw := range []string{cand.NameCN, cand.Name} {
			if raw != "" {
				if pf := PhoneticSkeletonF1(qt, raw); pf > best {
					best = pf
				}
			}
		}
		for i, alt := range cand.AlternateTitles {
			if i >= 8 {
				break
			}
			if alt.Title != "" {
				if pf := PhoneticSkeletonF1(qt, alt.Title); pf > best {
					best = pf
				}
			}
		}
	}
	return best
}

// pickBestCandidateTitleForCE selects the candidate surface title (NameCN, Name, or
// top AlternateTitle) with highest lexical/phonetic alignment to primaryQueryRaw.
var (
	reTrailingCJKSequelLetter = regexp.MustCompile(`^([\p{Han}]{3,})[\s\-·・]*([A-Z])$`)
	reTrailingCJKSingleHanSub = regexp.MustCompile(`^([\p{Han}]{3,})\s+([\p{Han}])$`)
)

// hasMissingTrailingSequelToken detects independent sequels marked by either a
// trailing single ASCII generation letter after a CJK stem (e.g. "星穹战士W") or a
// space-separated single Han sequel token (e.g. "虚构传奇 灼") that the candidate
// completely lacks across its primary and alternate titles.
func hasMissingTrailingSequelToken(qRawTitles []string, cand SubjectCandidate) bool {
	if len(qRawTitles) == 0 {
		return false
	}
	// Build normalized candidate corpus across primary + alternate titles.
	var candKeys []string
	var candRawLower []string
	addCand := func(s string) {
		s = strings.TrimSpace(ToSimplified(s))
		if s == "" {
			return
		}
		candRawLower = append(candRawLower, strings.ToLower(s))
		if k := NormalizeMatchKey(s); k != "" {
			candKeys = append(candKeys, k)
		}
	}
	addCand(cand.NameCN)
	addCand(cand.Name)
	for _, alt := range cand.AlternateTitles {
		addCand(alt.Title)
	}

	limit := min(3, len(qRawTitles))
	for qi := 0; qi < limit; qi++ {
		raw := cleanQueryTitleForCE(strings.TrimSpace(ToSimplified(qRawTitles[qi])))
		if raw == "" {
			continue
		}
		if m := reTrailingCJKSequelLetter.FindStringSubmatch(raw); len(m) == 3 {
			stemKey := NormalizeMatchKey(m[1])
			letter := strings.ToLower(m[2])
			hasStem := false
			hasLetter := false
			for _, ck := range candKeys {
				if ck == stemKey || strings.HasPrefix(ck, stemKey) {
					hasStem = true
				}
				if strings.HasSuffix(ck, letter) {
					hasLetter = true
				}
			}
			for _, cr := range candRawLower {
				if strings.HasSuffix(cr, " "+letter) || strings.HasSuffix(cr, "-"+letter) || strings.HasSuffix(cr, letter) {
					hasLetter = true
				}
			}
			if hasStem && !hasLetter {
				return true
			}
		}
		if m := reTrailingCJKSingleHanSub.FindStringSubmatch(raw); len(m) == 3 {
			stemKey := NormalizeMatchKey(m[1])
			tok := m[2]
			// Exclude benign volume/completion/part single-Han markers.
			if strings.ContainsRune("上下中前后完终全卷话册篇集版新旧", []rune(tok)[0]) {
				continue
			}
			hasStem := false
			hasTok := false
			for _, ck := range candKeys {
				if ck == stemKey || strings.HasPrefix(ck, stemKey) {
					hasStem = true
				}
				if strings.Contains(ck, tok) {
					hasTok = true
				}
			}
			if hasStem && !hasTok {
				return true
			}
		}
	}
	return false
}

var reCECosmeticTag = regexp.MustCompile(`(?i)(?:数码全彩|數碼全彩|全彩版?|彩色版|双页版|雙頁版|双页\d*k版?|重修版|重排版|电子版|電子版|合订本|合訂本|高清版|修复版|修復版)`)

func cleanQueryTitleForCE(raw string) string {
	s := strings.TrimSpace(reCECosmeticTag.ReplaceAllString(raw, " "))
	return strings.Join(strings.Fields(s), " ")
}

func pickBestCandidateTitleForCE(primaryQueryRaw string, cand SubjectCandidate) string {
	bestTitle := strings.TrimSpace(cand.NameCN)
	if bestTitle == "" {
		bestTitle = strings.TrimSpace(cand.Name)
	}
	qk := NormalizeMatchKey(primaryQueryRaw)
	bestScore := -1.0
	consider := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		ck := NormalizeMatchKey(raw)
		sc := charMultisetF1(qk, ck)
		if pf := PhoneticSkeletonF1(primaryQueryRaw, raw); pf*0.95 > sc {
			sc = pf * 0.95
		}
		if sc > bestScore {
			bestScore = sc
			bestTitle = raw
		}
	}
	consider(cand.NameCN)
	consider(cand.Name)
	for i, alt := range cand.AlternateTitles {
		if i >= 16 {
			break
		}
		consider(alt.Title)
		if parts := SplitSafeAliases(alt.Title); len(parts) > 1 {
			for _, p := range parts {
				consider(p)
			}
		}
	}
	return bestTitle
}

var reCandTrailingSequel = regexp.MustCompile(`(?:[\s・·\-:：]|^)(?:[2-9]|ii|iii|iv|第[2-9二三四]部)$`)

func candidateHasTrailingSequelNum(cand SubjectCandidate) bool {
	for _, raw := range []string{cand.NameCN, cand.Name} {
		s := strings.ToLower(ToSimplified(strings.TrimSpace(raw)))
		if s != "" && reCandTrailingSequel.MatchString(s) {
			return true
		}
	}
	return false
}

func levenshteinSim(a, b string) float64 {
	if a == "" || b == "" {
		return 0.0
	}
	if a == b {
		return 1.0
	}
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) > 48 {
		ra = ra[:48]
	}
	if len(rb) > 48 {
		rb = rb[:48]
	}
	la, lb := len(ra), len(rb)
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			v := prev[j] + 1
			if curr[j-1]+1 < v {
				v = curr[j-1] + 1
			}
			if prev[j-1]+cost < v {
				v = prev[j-1] + cost
			}
			curr[j] = v
		}
		prev, curr = curr, prev
	}
	return max(0.0, 1.0-float64(prev[lb])/float64(max(la, lb)))
}

func sortKeyBucket(v float64) int64 {
	if math.IsNaN(v) {
		return math.MinInt64
	}
	if math.IsInf(v, 1) {
		return math.MaxInt64
	}
	if math.IsInf(v, -1) {
		return math.MinInt64 + 1
	}
	scaled := math.Round(v * 1e9)
	if scaled >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if scaled <= float64(math.MinInt64+2) {
		return math.MinInt64 + 2
	}
	return int64(scaled)
}

func clampFloat64(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		if lo <= 0 && hi >= 0 {
			return 0
		}
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
