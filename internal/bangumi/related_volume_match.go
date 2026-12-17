package bangumi

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	relatedZeroWord     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:vol(?:ume)?[._ -]*0+|0+)(?:$|[\s)）\]】_-]|[.][^0-9])`)
	relatedZeroCJK      = regexp.MustCompile(`(?:^|[^0-9.])第?\s*0+\s*[卷册冊集巻]`)
	relatedZeroBracket  = regexp.MustCompile(`[（(\[【]\s*0+\s*[）)\]】]`)
	relatedChapterZero  = regexp.MustCompile(`(?i)(?:第?\s*0+\s*[话話回]|(?:^|[^a-z0-9])(?:ch|chap|chapter|ep|episode)[.\s_-]*0+(?:$|[^0-9]))`)
	relatedTypePatterns = []struct {
		kind  int
		words *regexp.Regexp
	}{
		{relationTypeAlbum, regexp.MustCompile(`(?i)画集|イラスト集|\bart[ ._-]*book\b`)},
		{relationTypePrequel, regexp.MustCompile(`(?i)前传|前日谈|\bprequel\b`)},
		{relationTypeSideStory, regexp.MustCompile(`(?i)番外篇?|外传|特别篇|后日谈|\b(?:side[ ._-]*story|sp|extra|special|omake)\b`)},
		{relationTypeOther, regexp.MustCompile(`(?i)公式(?:书|导读(?:手册)?|手册|指南|ガイド(?:ブック)?)?|设定[资料集书]*|导读(?:手册)?|手册|指南|ファンブック|\b(?:fanbook|guidebook|guide|databook)\b`)},
	}
	relatedEditionTag   = regexp.MustCompile(`[（(\[【]\s*(?:台版|台湾版|港版|日版|简体版|繁体版|完全版|单行本|全\s*(?:一|0*1)\s*[卷册冊集巻])\s*[）)\]】]`)
	relatedOtherMarkers = regexp.MustCompile(`(?i)短篇集|特典|小册子|\b(?:anthology|bonus)\b`)
)

func isExplicitVolumeZero(stem string) bool {
	if relatedChapterZero.MatchString(stem) || hasVolumeRange(stem) ||
		!(relatedZeroCJK.MatchString(stem) || relatedZeroBracket.MatchString(stem) || relatedZeroWord.MatchString(stem)) {
		return false
	}
	volume, numbered, _ := extractVolumeAndPart(stem, true)
	return !numbered || volume == 0
}

// MatchBooksToSeriesRelations gives real offprints the existing volume matcher,
// then considers precisely identified zero volumes and supplemental relations.
func MatchBooksToSeriesRelations(parentID int64, isOneShot bool, books []VolumeMatchBook, relations SeriesBookRelations) []VolumeMatchResult {
	return MatchBooksToSeriesRelationsWithContext(parentID, isOneShot, "", "", books, relations)
}

// MatchBooksToSeriesRelationsWithContext is MatchBooksToSeriesRelations augmented with
// local series naming/path context for high-spec edition grouping, conditional 1010
// version penetration, and the 2A tiered anti-misbinding guardrail.
func MatchBooksToSeriesRelationsWithContext(
	parentID int64,
	isOneShot bool,
	seriesName string,
	seriesRelPath string,
	books []VolumeMatchBook,
	relations SeriesBookRelations,
) []VolumeMatchResult {
	if len(books) == 0 {
		return nil
	}
	parentFamilies := extractHighSpecEditionFamilies(relations.Parent.NameCN + " " + relations.Parent.Name)
	localFamilies := detectLocalEditionFamilies(seriesName, seriesRelPath, books)
	ordinaryTankobons, editionTankobons := partitionTankobonsByEdition(relations.Tankobons, parentFamilies)

	extras := relations.Related
	var results []VolumeMatchResult
	skippedOrdinaryBy2A := false

	switch {
	case len(localFamilies) == 0:
		// Ordinary local series (no high-spec edition hint): strictly match ordinary 1003 group;
		// never touch other edition subgroups under 1003 or relation_type=1010. INVARIANT(§5.7)
		if len(ordinaryTankobons) > 0 {
			results = matchBooksToTankobonGroup(parentID, isOneShot, books, ordinaryTankobons, false)
		} else if len(extras) == 0 {
			if len(relations.Tankobons) == 0 && len(books) == 1 && isExplicitVolumeZero(normalizeVolumeText(stripArchiveExt(books[0].Name))) {
				return nil
			}
			if len(relations.Tankobons) == 0 {
				return matchBooksToTankobonGroup(parentID, isOneShot, books, nil, false)
			}
		}

	case sharesEditionFamily(localFamilies, parentFamilies):
		// Form A: Bound Bangumi parent subject itself already matches the local high-spec edition.
		// Pre-condition #2 exempt from 2A guardrail (even on incomplete shelves).
		if len(ordinaryTankobons) > 0 {
			results = matchBooksToTankobonGroup(parentID, isOneShot, books, ordinaryTankobons, false)
		} else if len(extras) == 0 && len(relations.Tankobons) == 0 {
			if len(books) == 1 && isExplicitVolumeZero(normalizeVolumeText(stripArchiveExt(books[0].Name))) {
				return nil
			}
			return matchBooksToTankobonGroup(parentID, isOneShot, books, nil, false)
		}

	default:
		// Local series explicitly requests a high-spec edition that differs from the parent subject.
		// 1) Check same-parent 1003 edition subgroup first (Form B).
		matchedGroup := false
		for _, fam := range localFamilies {
			if group := editionTankobons[fam]; len(group) > 0 {
				results = matchBooksToTankobonGroup(parentID, isOneShot, books, group, true)
				matchedGroup = true
				break
			}
		}
		// 2) Conditionally penetrate relation_type=1010 ("不同版本") matching the edition family.
		if !matchedGroup {
			if verResults, found := matchVersionRelation(localFamilies, books, relations, isOneShot); found {
				results = verResults
				matchedGroup = true
			}
		}
		// 3) Upstream has NO matching high-spec edition volumes; apply 2A tiered guardrail before
		//    falling back to ordinary 1003 tankobons.
		if !matchedGroup {
			if len(ordinaryTankobons) > 0 {
				if shouldSkipOrdinaryVolumesForEdition(localFamilies, seriesName, seriesRelPath, books, ordinaryTankobons) {
					skippedOrdinaryBy2A = true
				} else {
					results = matchBooksToTankobonGroup(parentID, isOneShot, books, ordinaryTankobons, false)
				}
			} else if len(extras) == 0 && len(relations.Tankobons) == 0 {
				if len(books) == 1 && isExplicitVolumeZero(normalizeVolumeText(stripArchiveExt(books[0].Name))) {
					return nil
				}
				return matchBooksToTankobonGroup(parentID, isOneShot, books, nil, false)
			}
		}
	}

	if len(extras) == 0 {
		return results
	}
	matched := make(map[string]bool, len(results))
	for _, result := range results {
		matched[result.BookID] = true
	}
	prefixes := []string{
		NormalizeMatchKey(relations.Parent.Name),
		NormalizeMatchKey(relations.Parent.NameCN),
	}
	boundSingleVolume := !skippedOrdinaryBy2A && len(books) == 1 && len(relations.Tankobons) == 0 &&
		relations.Parent.SubjectID > 0 && !relations.Parent.IsSeries
	type fallbackClaim struct {
		stem      string
		ambiguous bool
	}
	var fallbackClaims map[int64]fallbackClaim
	var fallbackIndexes []int
	for _, book := range books {
		if matched[book.BookID] || isSingleChapterFilename(book.Name) {
			continue
		}
		stem := normalizeVolumeText(stripArchiveExt(book.Name))
		if isExplicitVolumeZero(stem) {
			var candidate TankobonSubject
			for _, item := range extras {
				if item.IsSeries || len(item.SubTankobons) > 0 || item.RelationType == relationTypeAlbum || !isSupplementRelation(item.RelationType) {
					continue
				}
				if !isExplicitVolumeZero(normalizeVolumeText(item.Name)) && !isExplicitVolumeZero(normalizeVolumeText(item.NameCN)) {
					continue
				}
				if candidate.SubjectID > 0 && candidate.SubjectID != item.SubjectID {
					candidate = TankobonSubject{}
					break
				}
				candidate = item
			}
			if candidate.SubjectID > 0 {
				results = append(results, toVolumeMatchResult(book.BookID, candidate, "related_volume_zero"))
			}
			continue
		}
		if relatedChapterZero.MatchString(stem) || hasVolumeRange(stem) {
			continue
		}
		stem = stripRelatedEditionTags(stem)
		vol, hasVol, _ := extractVolumeAndPart(stem, true)
		hints := supplementalTitleTypes(stem)
		keys := relatedTitleKeys(stem, prefixes, true)
		item, typeFallback := matchSupplementalTitle(keys, stem, hints, vol, hasVol, prefixes, extras, boundSingleVolume)
		if item.SubjectID > 0 {
			if typeFallback && len(books) > 1 {
				if fallbackClaims == nil {
					fallbackClaims = make(map[int64]fallbackClaim)
				}
				key := NormalizeMatchKey(stripArchiveExt(book.Name))
				claim, exists := fallbackClaims[item.SubjectID]
				if !exists {
					claim.stem = key
				}
				claim.ambiguous = claim.ambiguous || claim.stem != key
				fallbackClaims[item.SubjectID] = claim
				fallbackIndexes = append(fallbackIndexes, len(results))
			}
			results = append(results, toVolumeMatchResult(book.BookID, item, "related_title"))
		} else if !skippedOrdinaryBy2A && (boundSingleVolume || (len(books) == 1 && len(relations.Tankobons) == 0 && len(hints) == 0 && !relatedOtherMarkers.MatchString(stem) &&
			(!hasVol || (vol == 1 && isOneShot)) &&
			(relations.Parent.SubjectID == 0 || len(keys) == 0))) {
			results = append(results, matchBooksToTankobonGroup(parentID, isOneShot, books, nil, false)...)
		}
	}
	if len(fallbackIndexes) == 0 {
		return results
	}
	// Only discard type fallbacks. A title match can point at the same subject.
	kept := results[:0]
	for i, result := range results {
		if len(fallbackIndexes) > 0 && i == fallbackIndexes[0] {
			fallbackIndexes = fallbackIndexes[1:]
			if fallbackClaims[result.SubjectID].ambiguous {
				continue
			}
		}
		kept = append(kept, result)
	}
	return kept
}

func partitionTankobonsByEdition(tankobons []TankobonSubject, parentFamilies []string) (ordinary []TankobonSubject, byEdition map[string][]TankobonSubject) {
	for _, t := range tankobons {
		fams := extractHighSpecEditionFamilies(t.NameCN + " " + t.Name)
		if len(fams) == 0 || (len(parentFamilies) > 0 && sharesEditionFamily(fams, parentFamilies)) {
			ordinary = append(ordinary, t)
			continue
		}
		if byEdition == nil {
			byEdition = make(map[string][]TankobonSubject)
		}
		for _, fam := range fams {
			byEdition[fam] = append(byEdition[fam], t)
		}
	}
	return ordinary, byEdition
}

func detectLocalEditionFamilies(seriesName, seriesRelPath string, books []VolumeMatchBook) []string {
	var out []string
	if strings.TrimSpace(seriesName) != "" || strings.TrimSpace(seriesRelPath) != "" {
		parsed := ParseSeriesWithPath(seriesName, seriesRelPath)
		for _, fam := range extractEditionFamiliesFromHints(parsed.EditionHints) {
			out = appendUniqueText(out, fam)
		}
		for _, fam := range extractHighSpecEditionFamilies(seriesName) {
			out = appendUniqueText(out, fam)
		}
	}
	if len(out) > 0 {
		return out
	}
	return inferBooksEditionFamilies(books)
}

func inferBooksEditionFamilies(books []VolumeMatchBook) []string {
	if len(books) == 0 {
		return nil
	}
	counts := make(map[string]int)
	var order []string
	nonChapter := 0
	for _, b := range books {
		if isSingleChapterFilename(b.Name) {
			continue
		}
		nonChapter++
		fams := extractHighSpecEditionFamilies(stripArchiveExt(b.Name))
		for _, fam := range fams {
			if counts[fam] == 0 {
				order = append(order, fam)
			}
			counts[fam]++
		}
	}
	if nonChapter == 0 {
		return nil
	}
	var out []string
	for _, fam := range order {
		if counts[fam]*2 >= nonChapter {
			out = append(out, fam)
		}
	}
	return out
}

func matchVersionRelation(localFamilies []string, books []VolumeMatchBook, relations SeriesBookRelations, isOneShot bool) ([]VolumeMatchResult, bool) {
	if len(localFamilies) == 0 {
		return nil, false
	}
	seen := make(map[int64]bool)
	var seriesMatches []TankobonSubject
	var singleMatches []TankobonSubject
	collect := func(items []TankobonSubject) {
		for _, item := range items {
			if item.RelationType != relationTypeVersion || item.SubjectID <= 0 || seen[item.SubjectID] {
				continue
			}
			seen[item.SubjectID] = true
			candFamilies := extractHighSpecEditionFamilies(item.NameCN + " " + item.Name)
			if !sharesEditionFamily(localFamilies, candFamilies) {
				continue
			}
			if len(item.SubTankobons) > 0 {
				seriesMatches = append(seriesMatches, item)
			} else if !item.IsSeries {
				singleMatches = append(singleMatches, item)
			}
		}
	}
	collect(relations.Versions)
	collect(relations.Related)

	if len(seriesMatches) > 0 {
		chosen := seriesMatches[0]
		if len(seriesMatches) > 1 {
			localMax, _, _ := inspectLocalVolumeStats("", "", books, nil)
			bestDiff := math.MaxInt
			bestCovers := false
			for _, cand := range seriesMatches {
				candMax := maxTankobonVolume(cand.SubTankobons, nil)
				covers := localMax == 0 || candMax >= localMax
				diff := candMax - localMax
				if diff < 0 {
					diff = -diff
				}
				if (covers && !bestCovers) || (covers == bestCovers && diff < bestDiff) {
					chosen = cand
					bestCovers = covers
					bestDiff = diff
				}
			}
		}
		res := matchBooksToTankobonGroup(chosen.SubjectID, isOneShot, books, chosen.SubTankobons, false)
		for i := range res {
			res[i].MatchedBy = "related_version"
		}
		return res, true
	}
	if len(singleMatches) == 1 && len(books) == 1 && !isSingleChapterFilename(books[0].Name) {
		return []VolumeMatchResult{toVolumeMatchResult(books[0].BookID, singleMatches[0], "related_version")}, true
	}
	return nil, false
}

func shouldSkipOrdinaryVolumesForEdition(localFamilies []string, seriesName, seriesRelPath string, books []VolumeMatchBook, ordinaryTankobons []TankobonSubject) bool {
	// Pre-condition #1 & #3: no edition hint or purely 1:1 spec (盒装版/全彩版/电子版/复刻版/特装版/限定版) -> exempt!
	if len(localFamilies) == 0 || !hasReeditedEditionFamily(localFamilies) {
		return false
	}
	ignoredExtras := detectIgnoredExtraKeywords(books, ordinaryTankobons)
	maxOrdVol := maxTankobonVolume(ordinaryTankobons, ignoredExtras)
	if maxOrdVol < 4 {
		return false
	}
	maxLocalVol, hasOmnibusRange, hasCompletionTag := inspectLocalVolumeStats(seriesName, seriesRelPath, books, ignoredExtras)
	// Condition 1: local carries omnibus/combined volume ranges (e.g. 01-02, 2合1, 3合1).
	if hasOmnibusRange {
		return true
	}
	// Condition 2: local carries completion/total-volume marker (e.g. 全N卷, 1-N完) and maxLocalVol < maxOrdVol.
	if hasCompletionTag && maxLocalVol > 0 && maxLocalVol < maxOrdVol {
		return true
	}
	// Condition 3: local re-edited volume count is significantly fewer than ordinary edition (<= 80%).
	if maxOrdVol >= 5 && maxLocalVol > 0 && maxLocalVol <= (maxOrdVol*80)/100 {
		return true
	}
	return false
}

func maxTankobonVolume(tankobons []TankobonSubject, ignoredExtras map[string]bool) int {
	parsed := parseTankobonsForMatchWithIgnored(tankobons, ignoredExtras)
	maxVol := 0
	for _, pt := range parsed {
		if pt.isExtra || !pt.hasVol {
			continue
		}
		if v := int(math.Floor(pt.vol)); v > maxVol {
			maxVol = v
		}
	}
	return maxVol
}

func inspectLocalVolumeStats(seriesName, seriesRelPath string, books []VolumeMatchBook, ignoredExtras map[string]bool) (maxLocalVol int, hasOmnibusRange bool, hasCompletionTag bool) {
	checkSeriesText := func(raw string) {
		simp := normalizeVolumeText(raw)
		if simp == "" {
			return
		}
		if omnibusRatioRe.MatchString(simp) {
			hasOmnibusRange = true
		}
		if vmCompletionTagRe.MatchString(simp) {
			hasCompletionTag = true
		}
	}
	checkSeriesText(seriesName)
	if rel := strings.Trim(strings.ReplaceAll(seriesRelPath, "\\", "/"), "/"); rel != "" {
		segments := strings.Split(rel, "/")
		start := 0
		if len(segments) >= 2 {
			start = 1 // Exclude library root folder name.
		}
		for _, seg := range segments[start:] {
			checkSeriesText(seg)
		}
	}

	hasMidPart := false
	parsedBooks := make([]parsedMatchBook, 0, len(books))
	for _, b := range books {
		pb := parseBookForMatchWithIgnored(b, ignoredExtras)
		if pb.blockedChapter {
			continue
		}
		if pb.partKind == "中" {
			hasMidPart = true
		}
		if !pb.isExtra {
			if omnibusRatioRe.MatchString(pb.stemSimp) {
				hasOmnibusRange = true
			}
			if vmCompletionTagRe.MatchString(pb.stemSimp) {
				hasCompletionTag = true
			}
			cleaned := vmSeriesCompleteBracketRe.ReplaceAllString(pb.stemSimp, " ")
			cleaned = vmUnbracketedTotalVolRe.ReplaceAllString(cleaned, " ")
			cleaned = vmDateNoiseRe.ReplaceAllString(cleaned, " ")
			if hasVolumeRange(cleaned) {
				hasOmnibusRange = true
			}
		}
		parsedBooks = append(parsedBooks, pb)
	}
	lowerPartNum := 2.0
	if hasMidPart || len(parsedBooks) >= 3 {
		lowerPartNum = 3.0
	}
	for _, pb := range parsedBooks {
		if pb.isExtra {
			continue
		}
		vol := pb.vol
		hasVol := pb.hasVol
		if !hasVol && pb.partKind != "" {
			if n, ok := partKindToNumber(pb.partKind, lowerPartNum); ok {
				vol, hasVol = n, true
			}
		}
		if hasVol {
			if v := int(math.Floor(vol)); v > maxLocalVol {
				maxLocalVol = v
			}
		}
	}
	return maxLocalVol, hasOmnibusRange, hasCompletionTag
}

func matchSupplementalTitle(keys []string, stem string, hints []int, vol float64, hasVol bool, prefixes []string, extras []TankobonSubject, boundSingleVolume bool) (subject TankobonSubject, typeFallback bool) {
	if boundSingleVolume && (hasVol || relatedTitleHasDigit(stem, prefixes) || relatedTypedTitleKey(stem, prefixes) == "") {
		return TankobonSubject{}, false
	}
	var best, fallback TankobonSubject
	bestScore := 0.0
	tied, fallbackAmbiguous := false, false
	var typedTitle string
	if len(hints) != 0 {
		typedTitle = relatedTypedTitleKey(stem, prefixes)
	}
	guideHint := slices.Contains(hints, relationTypeOther)
	for _, item := range extras {
		if !isSupplementRelation(item.RelationType) {
			continue
		}
		if boundSingleVolume && (item.IsSeries || len(item.SubTankobons) > 0) {
			continue
		}
		matchesType := slices.Contains(hints, item.RelationType)
		if item.RelationType == relationTypeOther && guideHint {
			matchesType = slices.Contains(supplementalTitleTypes(normalizeVolumeText(item.Name+" "+item.NameCN)), relationTypeOther)
			if !matchesType && len(item.SubTankobons) > 0 {
				continue
			}
		}
		// A type-only fallback may use just one single-volume entry in the category.
		// For Other, the candidate must itself identify a guide or reference book.
		if !boundSingleVolume && matchesType {
			if fallback.SubjectID > 0 && fallback.SubjectID != item.SubjectID {
				fallbackAmbiguous = true
			}
			fallback = item
		}
		titleKeys := relatedTitleKeys(normalizeVolumeText(item.Name), prefixes, false)
		titleKeys = append(titleKeys, relatedTitleKeys(normalizeVolumeText(item.NameCN), prefixes, false)...)
		score := scoreTitleKeySets(keys, titleKeys)
		if typedTitle != "" && (len(hints) > 1 || len(item.SubTankobons) > 0) && score < 0.85 {
			for _, title := range []string{item.Name, item.NameCN} {
				if typedTitle == relatedTypedTitleKey(normalizeVolumeText(title), prefixes) {
					score = 1
					break
				}
			}
		}
		if score < 0.85 || (boundSingleVolume && (score != 1 || relatedSubjectIsNumbered(item, prefixes))) {
			continue
		}
		if len(item.SubTankobons) > 0 {
			if !hasVol {
				continue
			}
			item = matchRelatedChild(item, vol)
			if item.SubjectID == 0 {
				continue
			}
		} else if hasVol {
			// Ordinary numbered volumes have no eligible single-volume
			// supplement. An explicitly named extra needs a matching number.
			if len(hints) == 0 || !relatedSubjectHasVolume(item, vol) {
				continue
			}
		}
		if score > bestScore {
			best, bestScore, tied = item, score, false
		} else if score == bestScore && item.SubjectID != best.SubjectID {
			tied = true
		}
	}
	if best.SubjectID > 0 && !tied {
		return best, false
	}
	if fallback.SubjectID > 0 && len(keys) == 0 && !hasVol && !fallbackAmbiguous && !fallback.IsSeries &&
		len(fallback.SubTankobons) == 0 && !relatedTitleHasDigit(stem, prefixes) {
		return fallback, true
	}
	return TankobonSubject{}, false
}

func matchRelatedChild(parent TankobonSubject, vol float64) TankobonSubject {
	var found TankobonSubject
	for _, item := range parent.SubTankobons {
		if relatedSubjectHasVolume(item, vol) {
			if found.SubjectID > 0 && found.SubjectID != item.SubjectID {
				return TankobonSubject{}
			}
			found = item
		}
	}
	return found
}

func relatedSubjectHasVolume(item TankobonSubject, vol float64) bool {
	for _, name := range []string{item.NameCN, item.Name} {
		n, ok, _ := extractVolumeAndPart(normalizeVolumeText(name), false)
		if ok && n == vol {
			return true
		}
	}
	return false
}

func relatedSubjectIsNumbered(item TankobonSubject, prefixes []string) bool {
	for _, name := range []string{item.Name, item.NameCN} {
		stem := stripRelatedEditionTags(normalizeVolumeText(name))
		if _, numbered, _ := extractVolumeAndPart(stem, true); numbered || relatedTitleHasDigit(stem, prefixes) {
			return true
		}
	}
	return false
}

func supplementalTitleTypes(stem string) []int {
	var kinds []int
	for _, entry := range relatedTypePatterns {
		if entry.words.MatchString(stem) {
			kinds = append(kinds, entry.kind)
		}
	}
	return kinds
}

// Compare full distinctive titles and suffixes. Stripping a known parent title
// and generic type markers keeps a common series name from becoming a match.
func relatedTitleKeys(stem string, prefixes []string, local bool) []string {
	if local {
		stem = bookTitlePrefixSurface(stem)
	}
	stem = stripRelatedTypeMarkers(stripRelatedVolumeMarkers(stem))

	var keys []string
	for _, title := range []string{stem, parenGroupRe.ReplaceAllString(stem, " ")} {
		key := relatedTitleKeyWithoutParent(title, prefixes)
		if utf8.RuneCountInString(key) >= 2 && strings.ContainsFunc(key, unicode.IsLetter) && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func relatedTypedTitleKey(stem string, prefixes []string) string {
	return relatedTitleKeyWithoutParent(stripRelatedVolumeMarkers(bookTitlePrefixSurface(stem)), prefixes)
}

func relatedTitleHasDigit(stem string, prefixes []string) bool {
	// Keep digits in groups that title matching might discard, such as [٠١].
	key := relatedTitleKeyWithoutParent(stripRelatedTypeMarkers(stripRelatedTitleNoise(stem)), prefixes)
	return strings.ContainsFunc(key, unicode.IsDigit)
}

func stripRelatedEditionTags(stem string) string {
	return vmFullOneVolRe.ReplaceAllString(relatedEditionTag.ReplaceAllString(stem, " "), " ")
}

func stripRelatedTypeMarkers(stem string) string {
	for _, entry := range relatedTypePatterns {
		stem = entry.words.ReplaceAllString(stem, " ")
	}
	return relatedOtherMarkers.ReplaceAllString(stem, " ")
}

func stripRelatedTitleNoise(stem string) string {
	stem = vmSeriesCompleteBracketRe.ReplaceAllString(stem, " ")
	stem = vmDateNoiseRe.ReplaceAllString(stem, " ")
	return vmResNoiseRe.ReplaceAllString(stem, " ")
}

func stripRelatedVolumeMarkers(stem string) string {
	stem = stripRelatedTitleNoise(stem)
	stem = vmCJKVolRe.ReplaceAllString(stem, " ")
	stem = vmVolWordPrefixRe.ReplaceAllString(stem, " ")
	stem = vmVLetterPrefixRe.ReplaceAllString(stem, " ")
	stem = vmBracketNumRe.ReplaceAllString(stem, " ")
	stem = vmTrailingNumRe.ReplaceAllString(strings.TrimSpace(stem), "")
	return stem
}

func relatedTitleKeyWithoutParent(title string, prefixes []string) string {
	key := NormalizeMatchKey(title)
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(key, prefix) {
			return strings.TrimPrefix(key, prefix)
		}
	}
	return key
}
