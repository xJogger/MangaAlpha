package bangumi

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

var knownArchiveSuffixes = []string{
	".kepub.epub",
	".cbz",
	".cbr",
	".cb7",
	".cbt",
	".zip",
	".rar",
	".7z",
	".tar",
	".pdf",
	".epub",
	".kepub",
	".mobi",
	".azw3",
}

// hasSuffixASCIIFold reports whether s ends with lowerASCII (which must contain
// only lowercase ASCII bytes), comparing ASCII A-Z case-insensitively without
// Unicode case-folding that can alter UTF-8 byte lengths.
func hasSuffixASCIIFold(s, lowerASCII string) bool {
	if len(s) < len(lowerASCII) {
		return false
	}
	tail := s[len(s)-len(lowerASCII):]
	for i := 0; i < len(lowerASCII); i++ {
		c := tail[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

// StripArchiveExt removes a single trailing known comic/ebook archive extension
// case-insensitively, preferring the compound ".kepub.epub" suffix first.
// Non-extension dots in titles (e.g. "Vol.01", "D.Gray-man", ".hack") are preserved.
func StripArchiveExt(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	for _, ext := range knownArchiveSuffixes {
		if hasSuffixASCIIFold(trimmed, ext) {
			return strings.TrimSpace(trimmed[:len(trimmed)-len(ext)])
		}
	}
	return trimmed
}

// MagazineIssue represents a normalized publication year-month issue (1970..2099, 1..12).
type MagazineIssue struct {
	Year  int
	Month int
}

// Valid reports whether the issue holds a reasonable publication year and calendar month.
func (m MagazineIssue) Valid() bool {
	return m.Year >= 1970 && m.Year <= 2099 && m.Month >= 1 && m.Month <= 12
}

// Key returns the canonical "YYYY-MM" string for a valid issue, or "" otherwise.
func (m MagazineIssue) Key() string {
	if !m.Valid() {
		return ""
	}
	return fmt.Sprintf("%04d-%02d", m.Year, m.Month)
}

var (
	magazineIssueCJKRe = regexp.MustCompile(`((?:19[7-9]\d|20\d{2}))\s*年\s*(1[0-2]|0?[1-9])\s*月(\s*(?:号|刊))?`)
	magazineIssueNumRe = regexp.MustCompile(`((?:19[7-9]\d|20\d{2}))([\-./])(1[0-2]|0?[1-9])`)
	pureYearMonthRe    = regexp.MustCompile(`^[\s_\-]+((?:19[7-9]\d|20\d{2}))-(1[0-2]|0?[1-9])\s*$`)
)

// ExtractMagazineIssue detects an explicit publication year-month issue from a
// series/gallery title (such as "2020年7月号", "2020年07月刊", "2020年07月",
// "2020-07", "2020-7", "2020.07", "2020/07") while ignoring full YYYY-MM-DD dates,
// leading download-date prefixes, and ordinary volume ranges.
func ExtractMagazineIssue(raw string) (MagazineIssue, bool) {
	cleaned := StripArchiveExt(raw)
	if cleaned == "" {
		cleaned = strings.TrimSpace(raw)
	}
	simp := ToSimplified(cleaned)
	if simp == "" {
		return MagazineIssue{}, false
	}
	// Prefer an issue in the main title outside square/corner brackets so a trailing
	// release-date bracket cannot override the publication issue in the title body.
	outside := strings.TrimSpace(squareBracketRe.ReplaceAllString(simp, " "))
	if issue, _, _, ok := extractMagazineIssueSpan(outside); ok {
		return issue, true
	}
	if issue, _, _, ok := extractMagazineIssueSpan(simp); ok {
		return issue, true
	}
	return MagazineIssue{}, false
}

// CanonicalizeMagazineIssue rewrites the detected magazine issue span inside raw
// into the canonical "YYYY-MM" form so CJK and Western issue notations share one key.
func CanonicalizeMagazineIssue(raw string) (string, MagazineIssue, bool) {
	cleaned := StripArchiveExt(raw)
	if cleaned == "" {
		cleaned = strings.TrimSpace(raw)
	}
	simp := ToSimplified(cleaned)
	issue, start, end, ok := extractMagazineIssueSpan(simp)
	if !ok {
		return "", MagazineIssue{}, false
	}
	rebuilt := strings.TrimSpace(simp[:start]) + " " + issue.Key() + " " + strings.TrimSpace(simp[end:])
	return strings.Join(strings.Fields(rebuilt), " "), issue, true
}

// MagazineIssueQueryVariants returns deduplicated cross-script issue variants
// (e.g. "2020年7月号" <-> "2020-07", "2020年7月", "2020年07月号", "2020-7")
// for Sidecar FTS/exact recall without modifying existing Sidecar indexes.
func MagazineIssueQueryVariants(raw string) []string {
	cleaned := StripArchiveExt(raw)
	if cleaned == "" {
		cleaned = strings.TrimSpace(raw)
	}
	simp := ToSimplified(cleaned)
	issue, start, end, ok := extractMagazineIssueSpan(simp)
	if !ok {
		return nil
	}
	prefix := strings.TrimSpace(simp[:start])
	suffix := strings.TrimSpace(simp[end:])
	forms := []string{
		fmt.Sprintf("%04d-%02d", issue.Year, issue.Month),
		fmt.Sprintf("%04d年%d月号", issue.Year, issue.Month),
		fmt.Sprintf("%04d年%d月", issue.Year, issue.Month),
	}
	if issue.Month < 10 {
		forms = append(forms,
			fmt.Sprintf("%04d年%02d月号", issue.Year, issue.Month),
			fmt.Sprintf("%04d年%02d月", issue.Year, issue.Month),
			fmt.Sprintf("%04d-%d", issue.Year, issue.Month),
		)
	}
	origKey := cjk.ExactTitleKey(cleaned)
	seen := map[string]bool{}
	if origKey != "" {
		seen[origKey] = true
	}
	var out []string
	for _, form := range forms {
		parts := make([]string, 0, 3)
		if prefix != "" {
			parts = append(parts, prefix)
		}
		parts = append(parts, form)
		if suffix != "" {
			parts = append(parts, suffix)
		}
		variant := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
		key := cjk.ExactTitleKey(variant)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, variant)
	}
	return out
}

func extractMagazineIssueSpan(simp string) (MagazineIssue, int, int, bool) {
	if strings.TrimSpace(simp) == "" {
		return MagazineIssue{}, 0, 0, false
	}
	// 1. Check explicit CJK year-month issue forms first (2020年7月号 / 2020年07月刊 / 2020年07月).
	for _, m := range magazineIssueCJKRe.FindAllStringSubmatchIndex(simp, -1) {
		start, end := m[0], m[1]
		if start > 0 {
			prev, _ := utf8.DecodeLastRuneInString(simp[:start])
			if unicode.IsDigit(prev) {
				continue
			}
		}
		hasSuffix := m[6] >= 0 && m[7] > m[6]
		if !hasSuffix {
			if !hasLetterRune(simp[:start]) {
				// Leading "2020年07月 ..." without 号/刊 is a download-date prefix, not a magazine issue.
				continue
			}
			if end < len(simp) {
				next, _ := utf8.DecodeRuneInString(simp[end:])
				if unicode.IsDigit(next) || next == '・' || next == '·' || next == '-' || next == '~' || next == '～' || next == '/' {
					continue
				}
			}
		}
		year, errY := strconv.Atoi(simp[m[2]:m[3]])
		month, errM := strconv.Atoi(simp[m[4]:m[5]])
		if errY == nil && errM == nil {
			issue := MagazineIssue{Year: year, Month: month}
			if issue.Valid() {
				return issue, start, end, true
			}
		}
	}

	// 2. Check Western/numeric year-month issue forms (2020-07 / 2020-7 / 2020.07 / 2020/07).
	for _, m := range magazineIssueNumRe.FindAllStringSubmatchIndex(simp, -1) {
		start, end := m[0], m[1]
		if start == 0 || !hasLetterRune(simp[:start]) {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(simp[:start])
		if !isIssueLeadingBoundary(prev) {
			continue
		}
		if end < len(simp) {
			next, _ := utf8.DecodeRuneInString(simp[end:])
			if !isIssueTrailingBoundary(next) {
				continue
			}
		}
		year, errY := strconv.Atoi(simp[m[2]:m[3]])
		month, errM := strconv.Atoi(simp[m[6]:m[7]])
		if errY == nil && errM == nil {
			issue := MagazineIssue{Year: year, Month: month}
			if issue.Valid() {
				return issue, start, end, true
			}
		}
	}
	return MagazineIssue{}, 0, 0, false
}

func hasLetterRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func isIssueLeadingBoundary(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '_', '-', '(', '[', '{', '（', '【', '「', '『', '《', '［':
		return true
	}
	return false
}

func isIssueTrailingBoundary(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '_', ')', ']', '}', '）', '】', '」', '』', '》', '］', '[', '(', '【', '（', '［', ',', ';', '|', '｜', ':', '：':
		return true
	}
	return false
}

func isTrailingMagazineIssueMatch(s string, start, end int) bool {
	if start <= 0 || !hasLetterRune(s[:start]) {
		return false
	}
	m := pureYearMonthRe.FindStringSubmatch(s[start:end])
	if len(m) != 3 {
		return false
	}
	year, errY := strconv.Atoi(m[1])
	month, errM := strconv.Atoi(m[2])
	return errY == nil && errM == nil && (MagazineIssue{Year: year, Month: month}).Valid()
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
