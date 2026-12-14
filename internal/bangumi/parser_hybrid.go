package bangumi

import (
	"regexp"
	"strings"
)

var microNumericSymbolTitleRe = regexp.MustCompile(`^\d{1,4}\s*[+/／]\s*\d{1,4}$`)

// ParseSeriesHybrid parses rawName and relativePath using the default embedded
// ScrapeMicroEngine when available, and behaves identically to
// ParseSeriesWithPath when no micro model is loaded.
func ParseSeriesHybrid(rawName, relativePath string) ParsedQuery {
	return ParseSeriesHybridWithEngine(DefaultMicroEngine(), rawName, relativePath)
}

// ParseSeriesHybridWithEngine preserves the deterministic ParseSeriesWithPath
// baseline (including IsNovelHint, SubfolderSuffix, compoundTitles, EditionHints,
// and generic subfolder fallback) and merges Head A micro-model spans under a
// zero-regression union contract.
func ParseSeriesHybridWithEngine(engine *MicroEngine, rawName, relativePath string) ParsedQuery {
	base := ParseSeriesWithPath(rawName, relativePath)
	if engine == nil {
		return base
	}
	trimmedRaw := strings.TrimSpace(rawName)
	if trimmedRaw == "" {
		return base
	}

	// For generic edition/extra subfolders, analyze the resolved parent series folder.
	targetRaw := trimmedRaw
	if base.SubfolderSuffix != "" {
		if parentName, _ := detectGenericSubfolder(trimmedRaw, relativePath); parentName != "" {
			targetRaw = parentName
		}
	}

	// Strip archive extension and detect magazine issues on the FULL untruncated
	// string before the 192-rune head+tail window so long filenames never lose issues.
	cleanRaw := StripArchiveExt(targetRaw)
	if cleanRaw == "" {
		cleanRaw = targetRaw
	}
	strippedSortRaw := stripLeadingSortLetterPrefix(ToSimplified(cleanRaw))
	hadLeadingSortLetter := strippedSortRaw != ToSimplified(cleanRaw)
	if hadLeadingSortLetter {
		cleanRaw = strippedSortRaw
	}
	fullIssue, hasFullIssue := ExtractMagazineIssue(cleanRaw)

	micro := engine.ParseFilename(cleanRaw)
	postPubTokens := collectPostPublisherBracketKeys(cleanRaw)
	isWindowed := len([]rune(cleanRaw)) > masmWindowMax

	// Merge Titles and AltTitles into Candidates without breaking compoundTitles guard.
	if len(base.compoundTitles) == 0 {
		var frontTitles []string
		var deferredTitles []string
		for _, rawTitle := range micro.Titles {
			cleaned := cleanMicroTitleCandidate(rawTitle)
			if cleaned == "" {
				continue
			}
			if hadLeadingSortLetter && len([]rune(cleaned)) == 1 {
				continue
			}
			lowerCleaned := strings.ToLower(cleaned)
			if postPubTokens[NormalizeMatchKey(cleaned)] && (len(frontTitles) > 0 || len(base.Candidates) > 0) {
				continue
			}
			if ambiguousScanlators[lowerCleaned] && (len(frontTitles) > 0 || len(base.Candidates) > 0) {
				continue
			}
			// Guard against Head A truncating a non-edition subtitle or independent CJK arc
			// suffix (e.g. "星影之卷", "遗落的星城", "终结篇", "幻梦篇") off a full bracketed title:
			// preserve Head A's discovery of WHICH bracket is the title by promoting the
			// untruncated full title from base.Candidates instead of pushing the bare stem.
			if fullBase := findFullTitleForTruncatedStem(cleaned, base.Candidates); fullBase != "" {
				cleaned = fullBase
			}
			addVariant := func(v string) {
				if isWindowed {
					deferredTitles = appendUniqueText(deferredTitles, v)
					return
				}
				if hasFullIssue {
					if tIssue, ok := ExtractMagazineIssue(v); ok && tIssue == fullIssue {
						frontTitles = appendUniqueText(frontTitles, v)
					} else {
						deferredTitles = appendUniqueText(deferredTitles, v)
					}
				} else {
					frontTitles = appendUniqueText(frontTitles, v)
				}
			}
			addVariant(cleaned)
			if strippedEd := cleanTitleSurface(editionRe.ReplaceAllString(cleaned, " ")); strippedEd != "" && strippedEd != cleaned && !isNoiseBracket(strippedEd) {
				addVariant(strippedEd)
			}
		}

		merged := make([]string, 0, len(frontTitles)+len(base.Candidates)+len(deferredTitles)+len(micro.AltTitles)+1)
		for _, t := range frontTitles {
			merged = appendUniqueText(merged, t)
		}
		for _, c := range base.Candidates {
			merged = appendUniqueText(merged, c)
		}
		for _, t := range deferredTitles {
			merged = appendUniqueText(merged, t)
		}
		for _, rawAlt := range micro.AltTitles {
			cleaned := cleanMicroTitleCandidate(rawAlt)
			if cleaned == "" {
				continue
			}
			if postPubTokens[NormalizeMatchKey(cleaned)] && len(merged) > 0 {
				continue
			}
			if ambiguousScanlators[strings.ToLower(cleaned)] && len(merged) > 0 {
				continue
			}
			merged = appendUniqueText(merged, cleaned)
		}
		if hasFullIssue && len(deferredTitles) > 0 && !anyCandidateHasIssue(merged, fullIssue) {
			merged = appendUniqueText(merged, deferredTitles[0]+" "+fullIssue.Key())
		}
		if len(merged) > 0 {
			base.Candidates = merged
		}
	}

	// Union Authors (splitting co-author notations such as ×/、/原作:作画:).
	for _, rawAuthor := range micro.Authors {
		for _, a := range splitMicroAuthorSpan(ToSimplified(rawAuthor)) {
			base.Authors = appendUniqueText(base.Authors, a)
		}
	}

	// Backfill Publisher when deterministic parsing did not find one.
	if base.Publisher == "" && len(micro.Publishers) > 0 {
		base.Publisher = pickMicroPublisher(micro.Publishers)
	}

	// Union EditionHints recognized by editionRe.
	for _, edSpan := range micro.Editions {
		for _, ed := range editionRe.FindAllString(ToSimplified(edSpan), -1) {
			base.EditionHints = appendUniqueText(base.EditionHints, ed)
		}
	}

	return base
}

// collectPostPublisherBracketKeys returns normalized keys of bracket tokens
// located strictly after a recognized publisher bracket (e.g. [Title][Author][東販][惡之華]
// -> {"恶之华": true}) so trailing scanlator credits are never promoted into title candidates.
func collectPostPublisherBracketKeys(raw string) map[string]bool {
	simp := ToSimplified(strings.TrimSpace(raw))
	matches := squareBracketRe.FindAllStringSubmatch(simp, -1)
	if len(matches) < 3 {
		return nil
	}
	var out map[string]bool
	seenPub := false
	leadingClean := 0
	for _, m := range matches {
		tok := strings.TrimSpace(m[1])
		if tok == "" {
			tok = strings.TrimSpace(m[2])
		}
		if tok == "" {
			continue
		}
		if seenPub {
			if k := NormalizeMatchKey(tok); k != "" {
				if out == nil {
					out = make(map[string]bool)
				}
				out[k] = true
			}
			continue
		}
		if matchPublisher(tok) != "" {
			if leadingClean >= 2 {
				seenPub = true
			}
			continue
		}
		if !isNoiseBracket(tok) {
			leadingClean++
		}
	}
	return out
}

func cleanMicroTitleCandidate(raw string) string {
	simp := ToSimplified(strings.TrimSpace(raw))
	if simp == "" {
		return ""
	}
	if microNumericSymbolTitleRe.MatchString(simp) {
		return simp
	}
	cleaned := cleanTitleSurface(simp)
	if cleaned == "" {
		return ""
	}
	if bareVolLabelNoiseRe.MatchString(cleaned) || bareVolLabelNoiseRe.MatchString(strings.TrimSuffix(cleaned, ".")) {
		return ""
	}
	if isNoiseBracket(cleaned) && !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) {
		return ""
	}
	if !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) && cleanTitleSurface(editionRe.ReplaceAllString(cleaned, " ")) == "" {
		return ""
	}
	return cleaned
}

func anyCandidateHasIssue(candidates []string, want MagazineIssue) bool {
	for _, c := range candidates {
		if issue, ok := ExtractMagazineIssue(c); ok && issue == want {
			return true
		}
	}
	return false
}

func pickMicroPublisher(pubs []string) string {
	for _, raw := range pubs {
		simp := strings.TrimSpace(ToSimplified(raw))
		if simp == "" {
			continue
		}
		if matched := matchPublisher(simp); matched != "" {
			return matched
		}
	}
	for _, raw := range pubs {
		simp := strings.TrimSpace(ToSimplified(raw))
		if simp == "" {
			continue
		}
		n := len([]rune(simp))
		if n >= 2 && n <= 20 && !isNoiseBracket(simp) && !editionRe.MatchString(simp) {
			return simp
		}
	}
	return ""
}
