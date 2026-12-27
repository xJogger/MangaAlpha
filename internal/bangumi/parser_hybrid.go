package bangumi

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	microNumericSymbolTitleRe      = regexp.MustCompile(`^\d{1,4}\s*[+/／]\s*\d{1,4}$`)
	microPureDateOrNumericAuthorRe = regexp.MustCompile(`^[0-9]+(?:[.\-/_:年月日]+[0-9]*)*$`)
)

func hasTildeTitleOrnament(s string) bool {
	idx := strings.IndexAny(s, "~～")
	if idx <= 0 {
		return false
	}
	left := strings.TrimSpace(s[:idx])
	right := strings.TrimSpace(strings.TrimLeft(s[idx:], "~～"))
	return len([]rune(left)) >= 2 && len([]rune(right)) >= 2
}

// splitRegionalAliasPair splits a space-separated regional bilingual title pair
// (e.g. "钢甲女警 钢甲女刑警") when both halves have >=2 Han characters and share
// >=60% Han overlap in at least one direction.
func splitRegionalAliasPair(s string) (string, string, bool) {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) != 2 {
		return "", "", false
	}
	left, right := fields[0], fields[1]
	lHan := extractHanRunes(left)
	rHan := extractHanRunes(right)
	if len([]rune(lHan)) < 2 || len([]rune(rHan)) < 2 {
		return "", "", false
	}
	if hanRecall(rHan, left) >= 0.60 || hanRecall(lHan, right) >= 0.60 {
		return left, right, true
	}
	return "", "", false
}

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
	if strippedCatalog, _, ok := stripStructuredCatalogPrefix(cleanRaw); ok {
		cleanRaw = strippedCatalog
	}
	fullIssue, hasFullIssue := ExtractMagazineIssue(cleanRaw)

	micro := engine.ParseFilename(cleanRaw)
	// No comic author name uses a tilde separator ("~" / "～") joining two title halves
	// (e.g. "[Author][KAZE~疾风][4完]"). If Head A swaps brackets on an unfamiliar pen name
	// and tags a tilde-joined bilingual title as Author, swap it back cleanly.
	if len(micro.Authors) == 1 && hasTildeTitleOrnament(micro.Authors[0]) {
		swappedTitle := micro.Authors[0]
		micro.Authors = nil
		if len(micro.Titles) == 1 && !hasTildeTitleOrnament(micro.Titles[0]) {
			micro.Authors = []string{micro.Titles[0]}
			micro.Titles = []string{swappedTitle}
		} else if len(micro.Titles) == 0 && len(micro.AltTitles) == 1 && !hasTildeTitleOrnament(micro.AltTitles[0]) {
			micro.Authors = []string{micro.AltTitles[0]}
			micro.AltTitles = nil
			micro.Titles = []string{swappedTitle}
		} else {
			micro.Titles = append([]string{swappedTitle}, micro.Titles...)
		}
	}
	postPubTokens := collectPostPublisherBracketKeys(cleanRaw)
	noiseBracketKeys, nonNoiseSurfaceKey := collectNoiseBracketContext(cleanRaw)
	isWindowed := len([]rune(cleanRaw)) > masmWindowMax

	// Merge Titles and AltTitles into Candidates without breaking compoundTitles guard.
	if len(base.compoundTitles) == 0 {
		var frontTitles []string
		var deferredTitles []string
		for _, rawTitle := range micro.Titles {
			if hasUnbalancedOrCrossingBrackets(rawTitle) {
				continue
			}
			if !isWindowed && !spanHasCleanWordBoundary(cleanRaw, rawTitle, true) {
				continue
			}
			cleaned := cleanMicroTitleCandidate(rawTitle)
			if cleaned == "" {
				continue
			}
			if !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) && !isDescendingHyphenCodeTitle(cleaned) &&
				isFragmentOfNoiseBracket(cleaned, noiseBracketKeys, nonNoiseSurfaceKey) {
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
			// When a single title span contains two side-by-side regional translations
			// sharing >=60% Han characters (e.g. "钢甲女警 钢甲女刑警"), also expose each
			// half as a variant so exact lookup and Head B recognize either regional name.
			if leftAlias, rightAlias, ok := splitRegionalAliasPair(cleaned); ok {
				addVariant(leftAlias)
				addVariant(rightAlias)
			}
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
			if hasUnbalancedOrCrossingBrackets(rawAlt) {
				continue
			}
			if !isWindowed && !spanHasCleanWordBoundary(cleanRaw, rawAlt, true) {
				continue
			}
			cleaned := cleanMicroTitleCandidate(rawAlt)
			if cleaned == "" {
				continue
			}
			if !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) && !isDescendingHyphenCodeTitle(cleaned) &&
				isFragmentOfNoiseBracket(cleaned, noiseBracketKeys, nonNoiseSurfaceKey) {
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

	// Union Authors (splitting co-author notations such as ×/、/原作:作画:),
	// strictly dropping pure numeric/date brackets (e.g. "[19.09]", "[2020-07]"),
	// fragments sliced out of noise brackets (e.g. "[無修正]" -> "修正"),
	// and bare unbracketed bilingual pipe title halves (e.g. "Starlight | 星光" -> "星光")
	// so non-creator credits never cause false authorConflict in Bangumi/extmeta matching.
	var bareBilingualTitleKeys map[string]struct{}
	if len(base.Authors) == 0 && strings.ContainsAny(cleanRaw, "|｜") && !strings.ContainsAny(cleanRaw, "[]【】()（）") {
		bareBilingualTitleKeys = make(map[string]struct{}, len(base.Candidates))
		for _, c := range base.Candidates {
			if k := NormalizeMatchKey(c); k != "" {
				bareBilingualTitleKeys[k] = struct{}{}
			}
		}
	}
	// On unbracketed "Author - Title" strings, Head A frequently mislabels the right-hand
	// title (or fragments inside "TitleA×TitleB", "Title -Sub-", "Title1 / Title2") as Authors.
	// Reject any Head A author token that originates strictly from the right side of " - ".
	var unbracketedDashLeftKey, unbracketedDashRightKey string
	if len(base.Authors) == 0 && !strings.ContainsAny(cleanRaw, "[]【】") && strings.Contains(cleanRaw, " - ") {
		if dParts := strings.SplitN(cleanRaw, " - ", 2); len(dParts) == 2 {
			unbracketedDashLeftKey = NormalizeMatchKey(dParts[0])
			unbracketedDashRightKey = NormalizeMatchKey(dParts[1])
		}
	}
	for _, rawAuthor := range micro.Authors {
		if hasUnbalancedOrCrossingBrackets(rawAuthor) {
			continue
		}
		if !isWindowed && !spanHasCleanWordBoundary(cleanRaw, rawAuthor, false) {
			continue
		}
		for _, a := range splitMicroAuthorSpan(ToSimplified(rawAuthor)) {
			trimmedA := trimStrayEdgeSquareBrackets(a)
			if trimmedA == "" || len([]rune(trimmedA)) < 2 || microPureDateOrNumericAuthorRe.MatchString(trimmedA) || isNoiseBracket(trimmedA) || matchPublisher(trimmedA) != "" {
				continue
			}
			if len(bareBilingualTitleKeys) > 0 {
				if _, isBilingualHalf := bareBilingualTitleKeys[NormalizeMatchKey(trimmedA)]; isBilingualHalf {
					continue
				}
			}
			if unbracketedDashRightKey != "" {
				ak := NormalizeMatchKey(trimmedA)
				if ak != "" && strings.Contains(unbracketedDashRightKey, ak) && !strings.Contains(unbracketedDashLeftKey, ak) {
					continue
				}
			}
			if isFragmentOfNoiseBracket(trimmedA, noiseBracketKeys, nonNoiseSurfaceKey) {
				continue
			}
			base.Authors = appendUniqueText(base.Authors, trimmedA)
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

// collectNoiseBracketContext returns normalized tokens from non-creator noise square
// brackets (e.g. "[無修正]", "[中国翻訳]", "[DL版]", "[無邪気漢化組]") together with the
// normalized surface of raw AFTER stripping only those noise brackets. Preserving the
// non-noise surface prevents dropping real authors whose name also happens to be a
// prefix of a scanlator/personal-translation bracket (e.g. "[Author][Author汉化组]").
func collectNoiseBracketContext(raw string) ([]string, string) {
	simp := ToSimplified(strings.TrimSpace(raw))
	indices := squareBracketRe.FindAllStringSubmatchIndex(simp, -1)
	if len(indices) == 0 {
		return nil, NormalizeMatchKey(simp)
	}
	var (
		noiseKeys []string
		buf       strings.Builder
		lastEnd   int
	)
	buf.Grow(len(simp))
	for _, idx := range indices {
		var tok string
		if idx[2] >= 0 && idx[3] >= 0 {
			tok = strings.TrimSpace(simp[idx[2]:idx[3]])
		} else if idx[4] >= 0 && idx[5] >= 0 {
			tok = strings.TrimSpace(simp[idx[4]:idx[5]])
		}
		if tok != "" && (isNoiseBracket(tok) || releaseCreditNoiseRe.MatchString(tok)) {
			if k := NormalizeMatchKey(tok); k != "" {
				noiseKeys = appendUniqueText(noiseKeys, k)
			}
			buf.WriteString(simp[lastEnd:idx[0]])
			buf.WriteByte(' ')
			lastEnd = idx[1]
		}
	}
	buf.WriteString(simp[lastEnd:])
	return noiseKeys, NormalizeMatchKey(buf.String())
}

// IsNoiseBracketFragment reports whether span is identical to or a partial slice
// inside a non-creator noise square bracket of raw (e.g. "[無修正]" -> "修正",
// "[中国翻訳]" -> "翻訳", "[DL版]" -> "版") AND does not appear outside noise brackets.
func IsNoiseBracketFragment(raw, span string) bool {
	trimmed := strings.TrimSpace(span)
	if trimmed == "" || microPureDateOrNumericAuthorRe.MatchString(trimmed) || isNoiseBracket(trimmed) {
		return true
	}
	noiseKeys, nonNoiseSurfaceKey := collectNoiseBracketContext(raw)
	return isFragmentOfNoiseBracket(trimmed, noiseKeys, nonNoiseSurfaceKey)
}

func isFragmentOfNoiseBracket(author string, noiseKeys []string, nonNoiseSurfaceKey string) bool {
	if len(noiseKeys) == 0 {
		return false
	}
	ak := NormalizeMatchKey(author)
	if ak == "" {
		return true
	}
	// If the author key also appears in the non-noise surface (e.g. "[Author][Author汉化组]"),
	// it is a real creator mention rather than a fragment sliced out of a noise bracket.
	if nonNoiseSurfaceKey != "" && strings.Contains(nonNoiseSurfaceKey, ak) {
		return false
	}
	for _, nk := range noiseKeys {
		if ak == nk || strings.Contains(nk, ak) {
			return true
		}
	}
	return false
}

// HasCrossingBrackets exports hasCrossingBrackets for sidecar micro-span sanitizers.
func HasCrossingBrackets(span string) bool {
	return hasCrossingBrackets(span)
}

// HasUnbalancedOrCrossingBrackets exports hasUnbalancedOrCrossingBrackets for
// sidecar micro-span sanitizers.
func HasUnbalancedOrCrossingBrackets(span string) bool {
	return hasUnbalancedOrCrossingBrackets(span)
}

// hasCrossingBrackets reports whether a single Head A span crosses from one
// bracket group into another (e.g. "][", "】【", "】 [", "](", "】（", ")[", ") [", ")(").
func hasCrossingBrackets(span string) bool {
	if !strings.ContainsAny(span, "]】］)）") {
		return false
	}
	runes := []rune(span)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case ']', '】', '］', ')', '）':
			j := i + 1
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
			if j < len(runes) {
				switch runes[j] {
				case '[', '【', '［', '(', '（':
					return true
				}
			}
		}
	}
	return false
}

// hasUnbalancedOrCrossingBrackets checks whether a single span contains
// cross-bracket sequences or unbalanced/misnested square or round brackets
// (including negative depth such as "]...["), independent of the outer filename.
// Valid balanced embedded-bracket titles such as "Fate/stay night [Heaven's Feel]"
// return false. INVARIANT(§5.10)
func hasUnbalancedOrCrossingBrackets(span string) bool {
	if span == "" {
		return false
	}
	if hasCrossingBrackets(span) {
		return true
	}
	if !strings.ContainsAny(span, "[【［]】］(（)）") {
		return false
	}
	var stack []rune
	for _, r := range span {
		switch r {
		case '[':
			stack = append(stack, ']')
		case '【':
			stack = append(stack, '】')
		case '［':
			stack = append(stack, '］')
		case '(':
			stack = append(stack, ')')
		case '（':
			stack = append(stack, '）')
		case ']', '】', '］', ')', '）':
			if len(stack) == 0 || stack[len(stack)-1] != r {
				return true
			}
			stack = stack[:len(stack)-1]
		}
	}
	return len(stack) != 0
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
	simp := ToSimplified(foldUnicodeConfusables(strings.TrimSpace(raw)))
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
	if isNoiseBracket(cleaned) && !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) && !isDescendingHyphenCodeTitle(cleaned) {
		return ""
	}
	if !bareNumericTitleRe.MatchString(cleaned) && !microNumericSymbolTitleRe.MatchString(cleaned) && !isDescendingHyphenCodeTitle(cleaned) && cleanTitleSurface(editionRe.ReplaceAllString(cleaned, " ")) == "" {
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

func sameScriptWordPair(a, b rune) bool {
	isASCIIWord := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	if isASCIIWord(a) && isASCIIWord(b) {
		return true
	}
	if unicode.Is(unicode.Han, a) && unicode.Is(unicode.Han, b) {
		return true
	}
	if unicode.Is(unicode.Hiragana, a) && unicode.Is(unicode.Hiragana, b) {
		return true
	}
	if unicode.Is(unicode.Katakana, a) && unicode.Is(unicode.Katakana, b) {
		return true
	}
	if unicode.Is(unicode.Hangul, a) && unicode.Is(unicode.Hangul, b) {
		return true
	}
	return false
}

// spanHasCleanWordBoundary rejects Head A BIO-tag spans sliced mid-word inside cleanRaw
// (e.g. "GRANDB" out of "GRANDBLUE", "欢迎加入N" out of "欢迎加入NHK！", "交响" out of
// "交响情人梦") while preserving tight bracket/script boundaries ("TCA0255[Title]",
// "死神BLEACH"). When allowTrailingCJKStatus is true, title spans ending right before
// a CJK completion/volume marker ("完/全/卷/册/话/版") remain allowed.
func spanHasCleanWordBoundary(cleanRaw, span string, allowTrailingCJKStatus bool) bool {
	sTrim := strings.TrimSpace(span)
	if sTrim == "" {
		return false
	}
	rawRunes := []rune(ToSimplified(foldUnicodeConfusables(cleanRaw)))
	spanRunes := []rune(ToSimplified(foldUnicodeConfusables(sTrim)))
	if len(spanRunes) == 0 || len(spanRunes) > len(rawRunes) {
		return true
	}
	foundAny := false
	for i := 0; i <= len(rawRunes)-len(spanRunes); i++ {
		match := true
		for j := 0; j < len(spanRunes); j++ {
			if unicode.ToLower(rawRunes[i+j]) != unicode.ToLower(spanRunes[j]) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		foundAny = true
		leftBroken := i > 0 && sameScriptWordPair(rawRunes[i-1], spanRunes[0])
		rightIdx := i + len(spanRunes)
		rightBroken := false
		if rightIdx < len(rawRunes) && sameScriptWordPair(spanRunes[len(spanRunes)-1], rawRunes[rightIdx]) {
			nextR := rawRunes[rightIdx]
			if allowTrailingCJKStatus && strings.ContainsRune("完全卷册冊话話集版第", nextR) {
				rightBroken = false
			} else {
				rightBroken = true
			}
		}
		if !leftBroken && !rightBroken {
			return true
		}
	}
	return !foundAny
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
