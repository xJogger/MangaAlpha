package bangumi

import (
	"strings"
)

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
	fullIssue, hasFullIssue := ExtractMagazineIssue(cleanRaw)

	micro := engine.ParseFilename(cleanRaw)

	// Merge Titles and AltTitles into Candidates without breaking compoundTitles guard.
	if len(base.compoundTitles) == 0 {
		var frontTitles []string
		var deferredTitles []string
		for _, rawTitle := range micro.Titles {
			cleaned := cleanMicroTitleCandidate(rawTitle)
			if cleaned == "" {
				continue
			}
			if hasFullIssue {
				if tIssue, ok := ExtractMagazineIssue(cleaned); ok && tIssue == fullIssue {
					frontTitles = appendUniqueText(frontTitles, cleaned)
				} else {
					deferredTitles = appendUniqueText(deferredTitles, cleaned)
				}
			} else {
				frontTitles = appendUniqueText(frontTitles, cleaned)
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
			if cleaned := cleanMicroTitleCandidate(rawAlt); cleaned != "" {
				merged = appendUniqueText(merged, cleaned)
			}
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

func cleanMicroTitleCandidate(raw string) string {
	simp := ToSimplified(strings.TrimSpace(raw))
	if simp == "" {
		return ""
	}
	cleaned := cleanTitleSurface(simp)
	if cleaned == "" {
		return ""
	}
	if isNoiseBracket(cleaned) && !bareNumericTitleRe.MatchString(cleaned) {
		return ""
	}
	if !bareNumericTitleRe.MatchString(cleaned) && cleanTitleSurface(editionRe.ReplaceAllString(cleaned, " ")) == "" {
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
