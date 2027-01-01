package extmeta

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	westernTrailingGroupRe = regexp.MustCompile(`\s*(?:\(([^()]+)\)|\[([^\[\]]+)\])\s*$`)
	westernLaunchYearRe    = regexp.MustCompile(`^(19\d{2}|20\d{2})(?:\s*[-–]\s*(?:19\d{2}|20\d{2}|present))?$`)
	westernYearInTitleRe   = regexp.MustCompile(`\(\s*(19\d{2}|20\d{2})(?:\s*[-–]\s*(?:19\d{2}|20\d{2}|present))?\s*\)`)
	westernVolumeSuffixRe  = regexp.MustCompile(`(?i)\s+(?:v|vol\.?|volume)\s*0*\d{1,3}(?:\s*-\s*0*\d{1,3})?$`)
	westernIssueRangeRe    = regexp.MustCompile(`(?i)^(?:of\s+\d+|#?\d+\s*[-–]\s*#?\d+|v\d+|vol\.?\s*\d+|book\s+\d+|tpb\s*\d*)$`)
)

// hasLatinLetter reports whether s contains at least one Latin script letter.
// Western comic cleaning is strictly gated by this check so pure CJK titles remain untouched.
func hasLatinLetter(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func isWesternReleaseTag(inner string) bool {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if westernIssueRangeRe.MatchString(lower) {
		return true
	}
	switch lower {
	case "digital", "c2c", "omnibus", "tpb", "hc", "hardcover", "sc", "softcover",
		"gn", "graphic novel", "trade paperback", "scangroup", "scanlation", "scan", "scans",
		"1r0n", "zone-empire", "empire", "minutemen", "dcp", "getcomics",
		"webrip", "web-dl", "fixed", "noads", "no-ads", "no ads", "hd", "hq",
		"remastered", "restored", "deluxe", "deluxe edition", "collector's edition", "collectors edition",
		"compendium", "complete", "absolute", "absolute edition", "masterworks", "epic collection",
		"retail", "raw", "rip", "ripped", "p2p", "f", "f-empire", "f-minutemen",
		"digital-empire", "digital-hd", "digital-1r0n", "c2c-empire", "hd-upscale", "ai-upscaled",
		"english", "eng", "full color", "fullcolor", "color", "colorized", "uncensored",
		"2-in-1", "3-in-1", "omnibus edition":
		return true
	}
	for _, suffix := range []string{
		"-empire", "-minutemen", "-dcp", "-1r0n", "-hd", "-digital", "-c2c", "-scans", "-scan", "-rip",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	for _, prefix := range []string{
		"digital-", "digital ", "minutemen-", "minutemen ", "scan-", "scangroup", "zone-", "c2c ", "tpb ", "omnibus ",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

type westernTrailingToken struct {
	raw    string
	inner  string
	isYear bool
	isTag  bool
}

func splitWesternTrailingTokens(raw string) (base string, tokens []westernTrailingToken) {
	rest := strings.TrimSpace(raw)
	for {
		loc := westernTrailingGroupRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		inner := ""
		if loc[2] >= 0 && loc[3] > loc[2] {
			inner = strings.TrimSpace(rest[loc[2]:loc[3]])
		} else if loc[4] >= 0 && loc[5] > loc[4] {
			inner = strings.TrimSpace(rest[loc[4]:loc[5]])
		}
		tok := westernTrailingToken{
			raw:    strings.TrimSpace(rest[loc[0]:loc[1]]),
			inner:  inner,
			isYear: westernLaunchYearRe.MatchString(inner),
			isTag:  isWesternReleaseTag(inner),
		}
		tokens = append(tokens, tok)
		rest = strings.TrimSpace(rest[:loc[0]])
	}
	slices.Reverse(tokens)
	return rest, tokens
}

// stripWesternReleaseTagsOnly strips trailing Western scene release/format/scan-group tags
// while preserving an explicit launch year such as "Batman (2016)".
// Returns "" if s has no Latin letters or nothing was stripped.
func stripWesternReleaseTagsOnly(raw string) string {
	raw = strings.TrimSpace(raw)
	if !hasLatinLetter(raw) {
		return ""
	}
	base, tokens := splitWesternTrailingTokens(raw)
	if base == "" || len(tokens) == 0 {
		return ""
	}
	var kept []string
	seenYearOrTag := false
	strippedAny := false
	for _, tok := range tokens {
		if tok.isYear {
			seenYearOrTag = true
			kept = append(kept, tok.raw)
			continue
		}
		if tok.isTag || seenYearOrTag {
			seenYearOrTag = true
			strippedAny = true
			continue
		}
		kept = append(kept, tok.raw)
	}
	if !strippedAny {
		return ""
	}
	out := base
	if len(kept) > 0 {
		out = strings.TrimSpace(base + " " + strings.Join(kept, " "))
	}
	if out == "" || strings.EqualFold(out, raw) || !hasLatinLetter(out) {
		return ""
	}
	return out
}

func stripWesternVolumeMarker(raw string) string {
	raw = strings.TrimSpace(raw)
	if !hasLatinLetter(raw) {
		return ""
	}
	base, tokens := splitWesternTrailingTokens(raw)
	if base == "" {
		return ""
	}
	strippedBase := strings.TrimSpace(westernVolumeSuffixRe.ReplaceAllString(base, ""))
	if strippedBase == "" || strippedBase == base || !hasLatinLetter(strippedBase) {
		return ""
	}
	if len(tokens) == 0 {
		return strippedBase
	}
	parts := make([]string, 0, len(tokens)+1)
	parts = append(parts, strippedBase)
	for _, tok := range tokens {
		parts = append(parts, tok.raw)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func stripWesternTrailingYear(raw string) string {
	raw = strings.TrimSpace(raw)
	if !hasLatinLetter(raw) {
		return ""
	}
	base, tokens := splitWesternTrailingTokens(raw)
	if base == "" || len(tokens) == 0 {
		return ""
	}
	var kept []string
	stripped := false
	for _, tok := range tokens {
		if tok.isYear {
			stripped = true
			continue
		}
		kept = append(kept, tok.raw)
	}
	if !stripped {
		return ""
	}
	out := base
	if len(kept) > 0 {
		out = strings.TrimSpace(base + " " + strings.Join(kept, " "))
	}
	if out == "" || !hasLatinLetter(out) {
		return ""
	}
	return out
}

// cleanWesternComicTitleVariants emits deduplicated cleaned title variants for Western comic
// naming conventions (e.g. "Batman (2016) (Digital) (Zone-Empire)", "Amazing Spider-Man v2 (1999) (TPB)").
// Pure CJK titles (without Latin letters) return nil with zero modification.
func cleanWesternComicTitleVariants(raw string) []string {
	raw = strings.TrimSpace(raw)
	if !hasLatinLetter(raw) {
		return nil
	}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || strings.EqualFold(v, raw) || !hasLatinLetter(v) {
			return
		}
		for _, existing := range out {
			if strings.EqualFold(existing, v) {
				return
			}
		}
		out = append(out, v)
	}

	tagStripped := stripWesternReleaseTagsOnly(raw)
	add(tagStripped)

	working := raw
	if tagStripped != "" {
		working = tagStripped
	}

	volStripped := stripWesternVolumeMarker(working)
	add(volStripped)

	yearStripped := stripWesternTrailingYear(working)
	add(yearStripped)

	if volStripped != "" {
		add(stripWesternTrailingYear(volStripped))
	}
	if yearStripped != "" {
		add(stripWesternVolumeMarker(yearStripped))
	}
	return out
}

// extractWesternLaunchYear extracts an explicit 4-digit launch year "(19xx)" or "(20xx)"
// from a Latin-containing Western comic title (e.g. "Batman (2016)" -> 2016).
func extractWesternLaunchYear(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if !hasLatinLetter(raw) {
		return 0, false
	}
	matches := westernYearInTitleRe.FindAllStringSubmatch(raw, -1)
	for _, m := range matches {
		if len(m) >= 2 {
			if y, err := strconv.Atoi(m[1]); err == nil && y >= 1900 && y <= 2099 {
				return y, true
			}
		}
	}
	return 0, false
}

func collectWesternLaunchYears(raws ...string) []int {
	var years []int
	for _, raw := range raws {
		if y, ok := extractWesternLaunchYear(raw); ok && !slices.Contains(years, y) {
			years = append(years, y)
		}
	}
	return years
}

func evaluateWesternYearRelation(queryYear int, hasQueryYear bool, candYears []int) (matched, conflict bool) {
	if !hasQueryYear || len(candYears) == 0 {
		return false, false
	}
	if slices.Contains(candYears, queryYear) {
		return true, false
	}
	return false, true
}
