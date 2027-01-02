package httpserver

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	invariantBulletMaxBytes      = 1350
	invariantBulletLimitGuidance = "invariant bullet exceeds 1350 bytes: keep cross-module redlines in telegraphic form with source function pointers, and leave local step-by-step details in source comments (or split distinct fault domains)"
)

var historicalBaselineSections = []string{
	"1.1", "1.2", "1.3", "1.4",
	"2.1", "2.2", "2.3", "2.4", "2.5", "2.6", "2.7", "2.8", "2.9",
	"3.1", "3.2", "3.3", "3.4", "3.5", "3.6", "3.7",
	"4.1", "4.2", "4.3", "4.4",
	"5.1", "5.2", "5.3", "5.4", "5.5", "5.6", "5.7", "5.8", "5.9", "5.10", "5.11", "5.12", "5.13", "5.14", "5.15", "5.16",
	"6.1", "6.2", "6.3", "6.4", "6.5", "6.6", "6.7", "6.8", "6.9", "6.10", "6.11", "6.12", "6.13", "6.14", "6.15",
}

var (
	reBulletFenceOpen      = regexp.MustCompile(`^\s*(` + "```+" + `|~~~+)`)
	reBulletStart          = regexp.MustCompile(`^\s*-\s+`)
	reBulletThematicBreak  = regexp.MustCompile(`^\s*(?:(?:-\s*){3,}|(?:_\s*){3,}|(?:\*\s*){3,})$`)
	reBulletStopLine       = regexp.MustCompile(`^(?:\s*$|\s*#|\s*(?:` + "```" + `|~~~)|\s*-\s+|\s*\d+[.)]\s+|\s*\||\s*>|\s*(?:---+|\*\*\*+|___+)\s*$)`)
	reOverviewShardLink    = regexp.MustCompile(`invariants/([A-Za-z0-9._-]+\.md)`)
	reOverviewSecRangeExpr = regexp.MustCompile(`§(\d+)\.(\d+)(?:\s*~\s*§(\d+)\.(\d+))?`)
	reLeftoverSecToken     = regexp.MustCompile(`§|\b\d+\.\d+\b`)
	reMarkdownTableSep     = regexp.MustCompile(`^\|[\s:|-]+\|$`)
	reStrictSectionID      = regexp.MustCompile(`^\d+\.\d+$`)
)

type invariantBulletViolation struct {
	File    string
	Line    int
	Bytes   int
	Snippet string
}

func checkInvariantBulletLengths(fileLabel, content string, maxBytes int) (int, int, []invariantBulletViolation) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	maxFound := 0
	maxLine := 0
	var violations []invariantBulletViolation

	for i := 0; i < len(lines); {
		line := lines[i]
		if !inFence {
			if fm := reBulletFenceOpen.FindStringSubmatch(line); fm != nil {
				inFence = true
				fenceChar = fm[1][0]
				fenceLen = len(fm[1])
				i++
				continue
			}
		} else {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= fenceLen && strings.Trim(trimmed, string(fenceChar)) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			i++
			continue
		}

		if reBulletStart.MatchString(line) && !reBulletThematicBreak.MatchString(line) {
			j := i + 1
			for j < len(lines) && !reBulletStopLine.MatchString(lines[j]) && !reBulletThematicBreak.MatchString(lines[j]) {
				j++
			}
			chunk := strings.Join(lines[i:j], "\n")
			byteLen := len(chunk)
			if byteLen > maxFound {
				maxFound = byteLen
				maxLine = i + 1
			}
			if byteLen > maxBytes {
				violations = append(violations, invariantBulletViolation{
					File:    fileLabel,
					Line:    i + 1,
					Bytes:   byteLen,
					Snippet: truncateCommentSnippet(strings.TrimSpace(chunk), 96),
				})
			}
			i = j
			continue
		}
		i++
	}
	return maxFound, maxLine, violations
}

func splitMarkdownTableRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func parseOverviewRoutingTableSections(overviewText string) (map[string]string, []string) {
	lines := strings.Split(strings.ReplaceAll(overviewText, "\r\n", "\n"), "\n")
	registered := make(map[string]string)
	var errs []string
	rowCount := 0

	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") || reMarkdownTableSep.MatchString(trimmed) {
			continue
		}
		cols := splitMarkdownTableRow(trimmed)
		if len(cols) < 3 {
			continue
		}
		linkMatch := reOverviewShardLink.FindStringSubmatch(cols[0])
		if linkMatch == nil {
			continue
		}
		rowCount++
		shardName := linkMatch[1]
		col2 := cols[1]
		matches := reOverviewSecRangeExpr.FindAllStringSubmatch(col2, -1)
		if len(matches) == 0 {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d routing row for %s declares no §X.Y sections in column 2 (%q)", idx+1, shardName, col2))
			continue
		}
		remainder := reOverviewSecRangeExpr.ReplaceAllString(col2, "")
		if bad := reLeftoverSecToken.FindString(remainder); bad != "" {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d routing row for %s has unparsed section token %q in column 2 (%q)", idx+1, shardName, bad, col2))
		}
		for _, m := range matches {
			major1, _ := strconv.Atoi(m[1])
			minor1, _ := strconv.Atoi(m[2])
			minor2 := minor1
			if m[3] != "" {
				major2, _ := strconv.Atoi(m[3])
				minor2, _ = strconv.Atoi(m[4])
				if major1 != major2 || minor2 < minor1 {
					errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d invalid section range §%s.%s ~ §%s.%s for %s", idx+1, m[1], m[2], m[3], m[4], shardName))
					continue
				}
			}
			for minor := minor1; minor <= minor2; minor++ {
				secID := fmt.Sprintf("%d.%d", major1, minor)
				if prev, dup := registered[secID]; dup {
					errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d duplicate routing table registration for §%s (already assigned to %s, repeated in %s)", idx+1, secID, prev, shardName))
					continue
				}
				registered[secID] = shardName
			}
		}
	}
	if rowCount == 0 {
		errs = append(errs, "docs/INVARIANTS.md routing table defines zero shard rows linking to invariants/*.md")
	}
	return registered, errs
}

func parseRetiredInvariantsTable(retiredText string) (map[string]string, []string) {
	lines := strings.Split(strings.ReplaceAll(retiredText, "\r\n", "\n"), "\n")
	retired := make(map[string]string)
	var errs []string
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	sawHeader := false
	sawSeparator := false

	for idx, line := range lines {
		if !inFence {
			if fm := reBulletFenceOpen.FindStringSubmatch(line); fm != nil {
				inFence = true
				fenceChar = fm[1][0]
				fenceLen = len(fm[1])
				continue
			}
		} else {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= fenceLen && strings.Trim(trimmed, string(fenceChar)) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		if reMarkdownTableSep.MatchString(trimmed) {
			if sawHeader {
				sawSeparator = true
			}
			continue
		}
		cols := splitMarkdownTableRow(trimmed)
		if !sawHeader && len(cols) >= 4 && strings.Contains(cols[0], "退役节号") {
			sawHeader = true
			continue
		}
		if !sawSeparator {
			continue
		}
		if len(cols) < 4 {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d malformed retirement row (expected >= 4 columns): %s", idx+1, trimmed))
			continue
		}
		rawID := strings.TrimSpace(strings.Trim(cols[0], "`"))
		rawID = strings.TrimPrefix(rawID, "§")
		if !reStrictSectionID.MatchString(rawID) {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d invalid retired section ID %q (expected §X.Y or X.Y)", idx+1, cols[0]))
			continue
		}
		if _, dup := retired[rawID]; dup {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d duplicate retired section tombstone §%s", idx+1, rawID))
			continue
		}
		reason := strings.TrimSpace(strings.Trim(cols[3], "`"))
		if reason == "" {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d retired section §%s must provide a non-empty retirement reason in column 4", idx+1, rawID))
		}
		retired[rawID] = reason
	}
	if !sawHeader || !sawSeparator {
		errs = append(errs, "docs/INVARIANTS_RETIRED.md missing required retirement tombstone table header (| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |)")
	}
	return retired, errs
}

func isInvariantAnchorOpsScriptFile(relSlash string) bool {
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	if !strings.HasPrefix(relSlash, "scripts/") {
		return false
	}
	if strings.HasPrefix(relSlash, "scripts/helpers/") {
		return false
	}
	wrapped := "/" + relSlash + "/"
	for _, seg := range []string{"/testdata/", "/node_modules/", "/__pycache__/", "/build/"} {
		if strings.Contains(wrapped, seg) {
			return false
		}
	}
	base := filepath.Base(filepath.FromSlash(relSlash))
	lower := strings.ToLower(base)
	if lower == "conftest.py" ||
		strings.HasPrefix(lower, "test_") ||
		strings.Contains(lower, ".test.") ||
		strings.Contains(lower, "_test.") {
		return false
	}
	if relSlash == "scripts/git-hooks/pre-push" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	return ext == ".py" || ext == ".sh"
}

func collectMalformedInvariantAnchorsInCommentText(relPath, text string, malformed *[]string) {
	if malformed == nil {
		return
	}
	for _, fullwidthPrefix := range []string{"INVARIANT（"} {
		if idx := strings.Index(text, fullwidthPrefix); idx >= 0 {
			snippet := strings.TrimSpace(text[idx:])
			if len(snippet) > 80 {
				snippet = snippet[:80]
			}
			*malformed = append(*malformed, fmt.Sprintf("%s: malformed fullwidth INVARIANT anchor (use ASCII parentheses INVARIANT(§X.Y)): %s", relPath, snippet))
		}
	}
	searchFrom := 0
	for {
		idx := strings.Index(text[searchFrom:], "INVARIANT(")
		if idx < 0 {
			break
		}
		pos := searchFrom + idx
		match := reInvariantAnchorStrict.FindString(text[pos:])
		if match == "" {
			snippet := strings.TrimSpace(text[pos:])
			if len(snippet) > 80 {
				snippet = snippet[:80]
			}
			*malformed = append(*malformed, fmt.Sprintf("%s: malformed INVARIANT(...) anchor syntax (expected INVARIANT(§X.Y[, §A.B])): %s", relPath, snippet))
			searchFrom = pos + len("INVARIANT(")
			continue
		}
		searchFrom = pos + len(match)
	}
}

func countInvariantAnchorsInCommentText(text string, counts map[string]int) {
	searchFrom := 0
	for {
		idx := strings.Index(text[searchFrom:], "INVARIANT(")
		if idx < 0 {
			break
		}
		pos := searchFrom + idx
		match := reInvariantAnchorStrict.FindString(text[pos:])
		if match == "" {
			searchFrom = pos + len("INVARIANT(")
			continue
		}
		for _, ref := range reInvariantSectionRef.FindAllStringSubmatch(match, -1) {
			counts[ref[1]]++
		}
		searchFrom = pos + len(match)
	}
}

func countScriptHashCommentInvariantAnchors(relPath string, src []byte) map[string]int {
	counts, _ := countScriptHashCommentInvariantAnchorsWithErrors(relPath, src)
	return counts
}

func countScriptHashCommentInvariantAnchorsWithErrors(relPath string, src []byte) (map[string]int, []string) {
	counts := make(map[string]int)
	var malformed []string
	if len(src) == 0 {
		return counts, nil
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	n := len(text)
	isPython := strings.EqualFold(filepath.Ext(relPath), ".py")

	if isPython {
		for i := 0; i < n; {
			ch := text[i]
			if ch == '"' || ch == '\'' {
				if i+2 < n && text[i+1] == ch && text[i+2] == ch {
					quote := ch
					i += 3
					for i < n {
						if text[i] == '\\' && i+1 < n {
							i += 2
							continue
						}
						if text[i] == quote && i+2 < n && text[i+1] == quote && text[i+2] == quote {
							i += 3
							break
						}
						i++
					}
					continue
				}
				quote := ch
				i++
				for i < n && text[i] != '\n' {
					if text[i] == '\\' && i+1 < n {
						i += 2
						continue
					}
					if text[i] == quote {
						i++
						break
					}
					i++
				}
				continue
			}
			if ch == '#' {
				start := i + 1
				for i < n && text[i] != '\n' {
					i++
				}
				commentText := text[start:i]
				countInvariantAnchorsInCommentText(commentText, counts)
				collectMalformedInvariantAnchorsInCommentText(relPath, commentText, &malformed)
				continue
			}
			i++
		}
		return counts, malformed
	}

	// Shell scripts (.sh, scripts/git-hooks/pre-push): skip '...' and "..." strings,
	// and only treat '#' as a comment starter at line start or after whitespace / shell delimiters.
	for i := 0; i < n; {
		ch := text[i]
		if ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if ch == '\'' {
			i++
			for i < n && text[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		if ch == '"' {
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '#' {
			commentStart := i == 0
			if !commentStart {
				switch text[i-1] {
				case '\n', '\r', ' ', '\t', ';', '|', '&', '(', ')':
					commentStart = true
				}
			}
			if commentStart {
				start := i + 1
				for i < n && text[i] != '\n' {
					i++
				}
				commentText := text[start:i]
				countInvariantAnchorsInCommentText(commentText, counts)
				collectMalformedInvariantAnchorsInCommentText(relPath, commentText, &malformed)
				continue
			}
		}
		i++
	}
	return counts, malformed
}

func collectRepoInvariantRefCounts(repoRoot string) (map[string]int, []string, error) {
	refCounts := make(map[string]int)
	var malformedErrs []string
	for _, rootRel := range invariantAnchorScanRoots {
		absRoot := filepath.Join(repoRoot, filepath.FromSlash(rootRel))
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("required scan root %s does not exist", rootRel)
		}
		err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			wrapped := "/" + relSlash + "/"
			for _, seg := range invariantAnchorSkipPathSegments {
				if strings.Contains(wrapped, seg) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() || !isInvariantAnchorProductionFile(relSlash) {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for secID, n := range countSourceInvariantAnchors(relSlash, raw) {
				refCounts[secID] += n
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}

	scriptsRoot := filepath.Join(repoRoot, "scripts")
	if _, err := os.Stat(scriptsRoot); err == nil {
		err = filepath.WalkDir(scriptsRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				if relSlash == "scripts/helpers" {
					return filepath.SkipDir
				}
				switch d.Name() {
				case "testdata", "node_modules", "__pycache__", "build":
					return filepath.SkipDir
				}
				return nil
			}
			if !isInvariantAnchorOpsScriptFile(relSlash) {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scriptCounts, scriptMalformed := countScriptHashCommentInvariantAnchorsWithErrors(relSlash, raw)
			for secID, n := range scriptCounts {
				refCounts[secID] += n
			}
			malformedErrs = append(malformedErrs, scriptMalformed...)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return refCounts, malformedErrs, nil
}

func evaluateInvariantsLifecycle(
	overviewText string,
	retiredText string,
	shardSectionOwner map[string]string,
	refCounts map[string]int,
	baselineSections []string,
) []string {
	var errs []string
	registeredActive, routingErrs := parseOverviewRoutingTableSections(overviewText)
	errs = append(errs, routingErrs...)
	retiredReasons, retiredErrs := parseRetiredInvariantsTable(retiredText)
	errs = append(errs, retiredErrs...)

	// Rule A: Active bidirectional exact registration + shard ownership parity.
	actualIDs := make([]string, 0, len(shardSectionOwner))
	for secID := range shardSectionOwner {
		actualIDs = append(actualIDs, secID)
	}
	sort.Strings(actualIDs)
	for _, secID := range actualIDs {
		actualShard := shardSectionOwner[secID]
		regShard, ok := registeredActive[secID]
		if !ok {
			errs = append(errs, fmt.Sprintf("Rule A: shard %s defines ### %s which is not registered in docs/INVARIANTS.md routing table", actualShard, secID))
			continue
		}
		if regShard != actualShard {
			errs = append(errs, fmt.Sprintf("Rule A: section §%s belongs to docs/invariants/%s on disk, but docs/INVARIANTS.md routing table assigns it to %s", secID, actualShard, regShard))
		}
	}
	regIDs := make([]string, 0, len(registeredActive))
	for secID := range registeredActive {
		regIDs = append(regIDs, secID)
	}
	sort.Strings(regIDs)
	for _, secID := range regIDs {
		if _, ok := shardSectionOwner[secID]; !ok {
			errs = append(errs, fmt.Sprintf("Rule A: docs/INVARIANTS.md routing table declares §%s under %s, but no ### %s section exists in docs/invariants/*.md", secID, registeredActive[secID], secID))
		}
	}

	// Rule B: Tombstone disjointness & zero silent deletion of historical baseline sections.
	retiredIDs := make([]string, 0, len(retiredReasons))
	for secID := range retiredReasons {
		retiredIDs = append(retiredIDs, secID)
	}
	sort.Strings(retiredIDs)
	for _, secID := range retiredIDs {
		if shard, active := registeredActive[secID]; active {
			errs = append(errs, fmt.Sprintf("Rule B: section §%s collides between active routing table (%s) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)", secID, shard))
		} else if shard, onDisk := shardSectionOwner[secID]; onDisk {
			errs = append(errs, fmt.Sprintf("Rule B: section §%s collides between active shard (%s) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)", secID, shard))
		}
	}
	seenBaseline := make(map[string]bool, len(baselineSections))
	for _, secID := range baselineSections {
		if seenBaseline[secID] {
			errs = append(errs, fmt.Sprintf("Rule B: duplicate section %q in historicalBaselineSections", secID))
			continue
		}
		seenBaseline[secID] = true
		_, isActive := registeredActive[secID]
		_, isRetired := retiredReasons[secID]
		if !isActive && !isRetired {
			errs = append(errs, fmt.Sprintf("Rule B: historical baseline section §%s vanished without a tombstone; restore it or record its retirement in docs/INVARIANTS_RETIRED.md", secID))
		}
	}

	// Rule C: Live-code bidirectional ref_count GC.
	for _, secID := range regIDs {
		if refCounts[secID] < 1 {
			errs = append(errs, fmt.Sprintf("Rule C: active section §%s (%s) has live ref_count=0; either attach // INVARIANT(§%s) to active source/script code or retire this zombie section to docs/INVARIANTS_RETIRED.md", secID, registeredActive[secID], secID))
		}
	}
	for _, secID := range retiredIDs {
		if n := refCounts[secID]; n > 0 {
			errs = append(errs, fmt.Sprintf("Rule C: retired section §%s still has live code ref_count=%d; remove all remaining INVARIANT(§%s) references before retiring", secID, n, secID))
		}
	}
	refIDs := make([]string, 0, len(refCounts))
	for secID, n := range refCounts {
		if n > 0 {
			refIDs = append(refIDs, secID)
		}
	}
	sort.Strings(refIDs)
	for _, secID := range refIDs {
		_, isActive := registeredActive[secID]
		_, isRetired := retiredReasons[secID]
		if !isActive && !isRetired {
			errs = append(errs, fmt.Sprintf("Rule C: unknown/dangling section §%s has live code ref_count=%d but is neither registered in docs/INVARIANTS.md nor retired in docs/INVARIANTS_RETIRED.md", secID, refCounts[secID]))
		}
	}

	return errs
}

func TestInvariantsShardsSizeAndNoVersionChangelogGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Overview docs/INVARIANTS.md must stay strictly in (0, 24,000] bytes.
	overviewPath := filepath.Join(repoRoot, "docs", "INVARIANTS.md")
	overviewRaw, err := os.ReadFile(overviewPath)
	if err != nil {
		t.Fatalf("read %s: %v", overviewPath, err)
	}
	if len(overviewRaw) == 0 || len(overviewRaw) > 24_000 {
		t.Fatalf("docs/INVARIANTS.md size is %d bytes, must be in (0, 24000]", len(overviewRaw))
	}
	overviewText := strings.ReplaceAll(string(overviewRaw), "\r\n", "\n")

	// 2. Dynamic B-tree loose-leaf shard discovery under docs/invariants/:
	//    - No subdirectories or non-.md files
	//    - At least 7 shards
	//    - Every filename matches ^\d{2}[a-z]?-[a-z0-9-]+\.md$
	//    - Every shard size strictly in (0, 40,000] bytes
	shardNameRe := regexp.MustCompile(`^\d{2}[a-z]?-[a-z0-9-]+\.md$`)
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	entries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	var gotShards []string
	diskShardSet := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == "seals" {
				continue
			}
			t.Fatalf("docs/invariants must not contain subdirectory %q", entry.Name())
		}
		if entry.Name() == "salt-ledger.json" {
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".md") {
			t.Fatalf("docs/invariants must not contain non-.md file %q", entry.Name())
		}
		if !shardNameRe.MatchString(entry.Name()) {
			t.Fatalf("docs/invariants/%s does not match B-tree shard naming pattern ^\\d{2}[a-z]?-[a-z0-9-]+\\.md$", entry.Name())
		}
		gotShards = append(gotShards, entry.Name())
		diskShardSet[entry.Name()] = true
	}
	sort.Strings(gotShards)
	if len(gotShards) < 7 {
		t.Fatalf("docs/invariants shard count = %d (%v), want >= 7", len(gotShards), gotShards)
	}

	// 3. Bidirectional anti-orphan validation between docs/INVARIANTS.md and docs/invariants/*.md.
	linkRe := regexp.MustCompile(`invariants/([A-Za-z0-9._-]+\.md)`)
	linkedShardSet := make(map[string]bool)
	for _, m := range linkRe.FindAllStringSubmatch(overviewText, -1) {
		name := m[1]
		linkedShardSet[name] = true
		if !diskShardSet[name] {
			t.Fatalf("docs/INVARIANTS.md links to missing shard invariants/%s", name)
		}
	}
	for _, name := range gotShards {
		if !strings.Contains(overviewText, "invariants/"+name) || !linkedShardSet[name] {
			t.Fatalf("orphan shard docs/invariants/%s is not linked from docs/INVARIANTS.md via invariants/%s", name, name)
		}
	}

	// 4. Heading version / temporary wave-tag ban with positive & negative self-tests.
	sectionStartRe := regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	anyH3Re := regexp.MustCompile(`^###(?:\s|$)`)
	anyH2OrH3Re := regexp.MustCompile(`^###?\s+`)
	headingForbiddenRe := regexp.MustCompile(`(?i)\bv\d+\.(?:\d+|x)\b|\b(?:Rev\d*(?:-[A-Za-z0-9]+)+|Pro-[A-Za-z]+-\d+|Wave-[0-9A-Za-z-]+|WP\d+)\b`)
	for _, shouldBlock := range []string{
		"### 1.1 v4.x",
		"### 1.1 V4.x",
		"## v4.5",
		"### 2.9 v4.5.2",
		"### 6.9 Rev441-P1-3",
		"### 6.9 Pro-Test-3",
		"### 6.1 Wave-1BF",
		"### 6.13 门禁（WP4）",
	} {
		if !headingForbiddenRe.MatchString(shouldBlock) {
			t.Fatalf("headingForbiddenRe must block versioned/wave heading %q", shouldBlock)
		}
	}
	for _, shouldAllow := range []string{
		"### 5.10 ScrapeEngine v2",
		"### 5.14 gallery_v1",
		"### 3.7 /api/v1/books",
		"### 6.15 W8A32",
		"### 6.7 WebGL2",
		"### 6.14 5A",
	} {
		if headingForbiddenRe.MatchString(shouldAllow) {
			t.Fatalf("headingForbiddenRe unexpectedly matched valid heading %q", shouldAllow)
		}
	}

	// Overview must not accumulate numbered ### X.Y invariant clauses or forbidden version/wave tags,
	// and every bullet item must obey the <= 1,350 B telegraphic carry-on limit.
	for idx, line := range strings.Split(overviewText, "\n") {
		if sectionStartRe.MatchString(line) {
			t.Fatalf("docs/INVARIANTS.md:%d must not embed numbered invariant section %q; place clauses in docs/invariants/*.md", idx+1, line)
		}
		if anyH2OrH3Re.MatchString(line) {
			if match := headingForbiddenRe.FindString(line); match != "" {
				t.Fatalf("docs/INVARIANTS.md:%d heading must not embed version/wave token %q: %s", idx+1, match, line)
			}
		}
	}
	maxBulletBytes, maxBulletLine, overviewBulletViolations := checkInvariantBulletLengths("docs/INVARIANTS.md", overviewText, invariantBulletMaxBytes)
	maxBulletFile := "docs/INVARIANTS.md"
	for _, v := range overviewBulletViolations {
		t.Errorf("%s:%d (%dB > %dB): %s [%s]", v.File, v.Line, v.Bytes, invariantBulletMaxBytes, invariantBulletLimitGuidance, v.Snippet)
	}

	// 5. Per-shard size (<= 40,000 B), preamble & per-section density (<= 8,500 B),
	//    per-bullet byte cap (<= 1,350 B), strict ### X.Y heading syntax, global section uniqueness,
	//    and bidirectional routing-table + live ref_count GC + retired tombstone lifecycle gate.
	sectionBoundaryRe := anyH2OrH3Re
	sectionOwner := make(map[string]string)
	var shardSummary []string
	maxSecID := ""
	maxSecShard := ""
	maxSecBytes := 0

	for _, name := range gotShards {
		p := filepath.Join(shardsDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if len(raw) == 0 || len(raw) > 40_000 {
			t.Fatalf("docs/invariants/%s size is %d bytes, must be in (0, 40000]", name, len(raw))
		}
		shardSummary = append(shardSummary, fmt.Sprintf("%s=%dB", name, len(raw)))
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		bMax, bLine, bViolations := checkInvariantBulletLengths("docs/invariants/"+name, text, invariantBulletMaxBytes)
		if bMax > maxBulletBytes {
			maxBulletBytes = bMax
			maxBulletLine = bLine
			maxBulletFile = "docs/invariants/" + name
		}
		for _, v := range bViolations {
			t.Errorf("%s:%d (%dB > %dB): %s [%s]", v.File, v.Line, v.Bytes, invariantBulletMaxBytes, invariantBulletLimitGuidance, v.Snippet)
		}
		lines := strings.Split(text, "\n")
		firstSecIdx := -1
		for idx, line := range lines {
			if anyH2OrH3Re.MatchString(line) {
				if match := headingForbiddenRe.FindString(line); match != "" {
					t.Fatalf("docs/invariants/%s:%d heading must not embed version/wave token %q: %s", name, idx+1, match, line)
				}
			}
			if anyH3Re.MatchString(line) {
				if !sectionStartRe.MatchString(line) {
					t.Fatalf("docs/invariants/%s:%d non-standard ### heading must match ^### \\d+\\.\\d+ : %s", name, idx+1, line)
				}
				if firstSecIdx < 0 {
					firstSecIdx = idx
				}
			}
		}
		if firstSecIdx < 0 {
			t.Fatalf("docs/invariants/%s must define at least one ### X.Y section", name)
		}
		preamble := strings.Join(lines[:firstSecIdx], "\n") + "\n"
		if len(preamble) > 8_500 {
			t.Fatalf("docs/invariants/%s preamble before first section is %d bytes, limit is 8500", name, len(preamble))
		}
		for i := 0; i < len(lines); {
			if strings.HasPrefix(lines[i], "## ") || strings.HasPrefix(lines[i], "##\t") {
				j := i + 1
				for j < len(lines) && !sectionBoundaryRe.MatchString(lines[j]) {
					j++
				}
				h2Intro := strings.Join(lines[i:j], "\n")
				if j < len(lines) {
					h2Intro += "\n"
				}
				if len(h2Intro) > 8_500 {
					t.Fatalf("docs/invariants/%s ## intro block at line %d is %d bytes, limit is 8500", name, i+1, len(h2Intro))
				}
				i = j
				continue
			}
			m := sectionStartRe.FindStringSubmatch(lines[i])
			if m == nil {
				i++
				continue
			}
			secID := m[1]
			j := i + 1
			for j < len(lines) && !sectionBoundaryRe.MatchString(lines[j]) {
				j++
			}
			secContent := strings.Join(lines[i:j], "\n")
			if j < len(lines) {
				secContent += "\n"
			}
			secBytes := len(secContent)
			if secBytes > 8_500 {
				t.Fatalf("docs/invariants/%s section ### %s size is %d bytes, limit is 8500", name, secID, secBytes)
			}
			if secBytes > maxSecBytes {
				maxSecBytes = secBytes
				maxSecID = secID
				maxSecShard = name
			}
			if prev, exists := sectionOwner[secID]; exists {
				t.Fatalf("duplicate invariant section ### %s found in both %s and %s", secID, prev, name)
			}
			sectionOwner[secID] = name
			i = j
		}
	}

	retiredPath := filepath.Join(repoRoot, "docs", "INVARIANTS_RETIRED.md")
	retiredRaw, err := os.ReadFile(retiredPath)
	if err != nil {
		t.Fatalf("read %s: %v", retiredPath, err)
	}
	retiredText := strings.ReplaceAll(string(retiredRaw), "\r\n", "\n")

	refCounts, scriptMalformedErrs, err := collectRepoInvariantRefCounts(repoRoot)
	if err != nil {
		t.Fatalf("collect live INVARIANT(§X.Y) ref counts: %v", err)
	}
	for _, msg := range scriptMalformedErrs {
		t.Error(msg)
	}
	lifecycleErrs := evaluateInvariantsLifecycle(overviewText, retiredText, sectionOwner, refCounts, historicalBaselineSections)
	for _, msg := range lifecycleErrs {
		t.Error(msg)
	}
	minRefCount := -1
	minRefSec := ""
	for secID := range sectionOwner {
		c := refCounts[secID]
		if minRefCount < 0 || c < minRefCount || (c == minRefCount && secID < minRefSec) {
			minRefCount = c
			minRefSec = secID
		}
	}
	t.Logf("docs/INVARIANTS.md=%dB; shards(%d): %s; active_sections=%d; largest_sec=§%s (%s, %dB); largest_bullet=%s:%d (%dB <= %dB); min_ref_count=%d (§%s)",
		len(overviewRaw), len(gotShards), strings.Join(shardSummary, ", "), len(sectionOwner), maxSecID, maxSecShard, maxSecBytes, maxBulletFile, maxBulletLine, maxBulletBytes, invariantBulletMaxBytes, minRefCount, minRefSec)

	// 6. Root AGENTS.md (<= 150 lines), all 9 subdirectory AGENTS.md files (<= 55 lines),
	//    and zero broken invariants shard references across all AGENTS.md files.
	countLines := func(rel string, maxLines int) {
		t.Helper()
		p := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("missing required %s: %v", rel, err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if len(strings.TrimSpace(text)) == 0 {
			t.Fatalf("%s must not be empty", rel)
		}
		text = strings.TrimSuffix(text, "\n")
		lines := strings.Count(text, "\n") + 1
		if lines > maxLines {
			t.Fatalf("%s has %d lines, limit is %d", rel, lines, maxLines)
		}
	}
	countLines("AGENTS.md", 150)
	subdirAgents := []string{
		"internal/database/AGENTS.md",
		"internal/httpserver/AGENTS.md",
		"internal/httpserver/static/ui/AGENTS.md",
		"internal/bangumi/AGENTS.md",
		"internal/extmeta/AGENTS.md",
		"web/reader/AGENTS.md",
		"android/AGENTS.md",
		"android/app/src/main/jni/AGENTS.md",
		"scripts/AGENTS.md",
	}
	for _, rel := range subdirAgents {
		countLines(rel, 55)
	}

	shardBareNameRe := regexp.MustCompile(`\b(\d{2}[a-z]?-[a-z0-9-]+\.md)\b`)
	skipWalkDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"build":        true,
		"vendor":       true,
		"reader_dist":  true,
	}
	agentsFilesChecked := 0
	if err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipWalkDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "AGENTS.md" {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		agentsFilesChecked++
		for _, m := range linkRe.FindAllStringSubmatch(text, -1) {
			shard := m[1]
			if !diskShardSet[shard] {
				t.Fatalf("%s links to missing shard invariants/%s (not found in docs/invariants/)", relSlash, shard)
			}
		}
		for _, m := range shardBareNameRe.FindAllStringSubmatch(text, -1) {
			shard := m[1]
			if !diskShardSet[shard] {
				t.Fatalf("%s references missing shard %s (not found in docs/invariants/)", relSlash, shard)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("walk AGENTS.md files: %v", err)
	}
	if agentsFilesChecked < len(subdirAgents)+1 {
		t.Fatalf("expected at least %d AGENTS.md files checked for shard links, got %d", len(subdirAgents)+1, agentsFilesChecked)
	}
}

func TestInvariantLifecycleAndBulletLimitSelfTest(t *testing.T) {
	baseOverview := strings.Join([]string{
		"| 活页分册 | 覆盖节号 | 核心故障域与契约范围 |",
		"| :--- | :--- | :--- |",
		"| [02-sqlite-tx-and-multi-db-schemas.md](invariants/02-sqlite-tx-and-multi-db-schemas.md) | `§2.1 ~ §2.9` | SQLite |",
		"| [03-union-archive-and-watch.md](invariants/03-union-archive-and-watch.md) | `§4.1 ~ §4.4` | Union |",
	}, "\n")
	emptyRetired := strings.Join([]string{
		"# Retired",
		"| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |",
		"| :--- | :--- | :--- | :--- |",
	}, "\n")
	baseBaseline := []string{"2.1", "2.2", "2.3", "2.4", "2.5", "2.6", "2.7", "2.8", "2.9", "4.1", "4.2", "4.3", "4.4"}
	makeBaseOwners := func() map[string]string {
		m := make(map[string]string)
		for i := 1; i <= 9; i++ {
			m[fmt.Sprintf("2.%d", i)] = "02-sqlite-tx-and-multi-db-schemas.md"
		}
		for i := 1; i <= 4; i++ {
			m[fmt.Sprintf("4.%d", i)] = "03-union-archive-and-watch.md"
		}
		return m
	}
	makeBaseRefs := func() map[string]int {
		m := make(map[string]int)
		for _, id := range baseBaseline {
			m[id] = 2
		}
		return m
	}

	// 1. Bullet > 1350 B is blocked; indented sub-bullets and ordered-list neighbors pass cleanly.
	t.Run("bullet_limit_blocks_overlong_and_allows_nested_and_ordered_neighbors", func(t *testing.T) {
		longBody := strings.Repeat("a", 1347) // len("  - ") + 1347 = 1351 B (> 1350 B)
		doc := strings.Join([]string{
			"### 2.8 Multi-DB",
			"- **契约红线**：",
			"  1. **主库**：",
			"     - short indented bullet A",
			"     - short indented bullet B",
			"  2. **Bangumi**：short ordered item that must terminate previous bullet",
			"  - " + longBody,
			"```markdown",
			"- " + strings.Repeat("z", 1500),
			"```",
		}, "\n")
		maxFound, maxLine, violations := checkInvariantBulletLengths("virtual/02.md", doc, invariantBulletMaxBytes)
		if len(violations) != 1 {
			t.Fatalf("expected exactly 1 bullet violation (ignoring fenced code and short nested items), got %+v", violations)
		}
		if violations[0].Line != 7 || violations[0].Bytes != len("  - "+longBody) || maxFound != violations[0].Bytes || maxLine != 7 {
			t.Fatalf("unexpected violation metadata: %+v (maxFound=%d maxLine=%d)", violations[0], maxFound, maxLine)
		}
		if !strings.Contains(invariantBulletLimitGuidance, "1350 bytes") {
			t.Fatalf("guidance missing 1350 bytes: %s", invariantBulletLimitGuidance)
		}

		// Adjacent ordered lists and indented sub-bullets all <= 1350 B -> 0 violations.
		shortDoc := strings.Join([]string{
			"- **契约红线**：",
			"  1. **主库**：",
			"     - " + strings.Repeat("x", 900),
			"     - " + strings.Repeat("y", 900),
			"  2. **次库**：" + strings.Repeat("w", 900),
			"- **守卫单测**：`a_test.go`",
		}, "\n")
		_, _, okViolations := checkInvariantBulletLengths("virtual/ok.md", shortDoc, invariantBulletMaxBytes)
		if len(okViolations) != 0 {
			t.Fatalf("expected 0 violations for well-formed short bullets next to ordered lists, got %+v", okViolations)
		}
	})

	// 2. Adding a new §2.10 via overview routing table + shard + live ref_count >= 1 passes with zero gate code edits.
	t.Run("adding_new_section_2_10_passes_without_hardcode_update", func(t *testing.T) {
		overview := strings.Replace(baseOverview, "`§2.1 ~ §2.9`", "`§2.1 ~ §2.10`", 1)
		owners := makeBaseOwners()
		owners["2.10"] = "02-sqlite-tx-and-multi-db-schemas.md"
		refs := makeBaseRefs()
		refs["2.10"] = 1
		if errs := evaluateInvariantsLifecycle(overview, emptyRetired, owners, refs, baseBaseline); len(errs) != 0 {
			t.Fatalf("expected new §2.10 to pass lifecycle gate, got %v", errs)
		}

		// Mismatched shard assignment between overview routing table and shard file must be caught.
		owners["2.10"] = "03-union-archive-and-watch.md"
		if errs := evaluateInvariantsLifecycle(overview, emptyRetired, owners, refs, baseBaseline); len(errs) == 0 {
			t.Fatalf("expected shard mismatch for §2.10 to be blocked")
		}
	})

	// 3. Retiring historical §4.3 (ref_count == 0, removed from active shard & routing table, tombstoned with reason) passes.
	t.Run("retiring_historical_section_4_3_with_tombstone_passes", func(t *testing.T) {
		overview := strings.Replace(baseOverview, "`§4.1 ~ §4.4`", "`§4.1 ~ §4.2`、`§4.4`", 1)
		owners := makeBaseOwners()
		delete(owners, "4.3")
		refs := makeBaseRefs()
		refs["4.3"] = 0
		retired := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 / v5.0.0 | 子系统退役，由统一进度服务替代 |\n"
		if errs := evaluateInvariantsLifecycle(overview, retired, owners, refs, baseBaseline); len(errs) != 0 {
			t.Fatalf("expected clean retirement of §4.3 to pass, got %v", errs)
		}
	})

	// 4. Negative checks: silent deletion, retiring with live refs, empty reason, active/retired collision, zombie active section.
	t.Run("negative_lifecycle_violations_blocked", func(t *testing.T) {
		overviewNo43 := strings.Replace(baseOverview, "`§4.1 ~ §4.4`", "`§4.1 ~ §4.2`、`§4.4`", 1)
		ownersNo43 := makeBaseOwners()
		delete(ownersNo43, "4.3")
		refsZero43 := makeBaseRefs()
		refsZero43["4.3"] = 0

		// 4a. Deleting historical §4.3 without tombstone in INVARIANT_RETIRED.md -> blocked.
		errsSilent := evaluateInvariantsLifecycle(overviewNo43, emptyRetired, ownersNo43, refsZero43, baseBaseline)
		if len(errsSilent) == 0 || !strings.Contains(strings.Join(errsSilent, "\n"), "§4.3") {
			t.Fatalf("expected silent deletion of §4.3 without tombstone to be blocked, got %v", errsSilent)
		}

		// 4b. Retiring §4.3 while live code still has ref_count >= 1 -> blocked.
		retired43 := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 | 已移除 |\n"
		refsLive43 := makeBaseRefs()
		refsLive43["4.3"] = 1
		errsLiveRef := evaluateInvariantsLifecycle(overviewNo43, retired43, ownersNo43, refsLive43, baseBaseline)
		if len(errsLiveRef) == 0 || !strings.Contains(strings.Join(errsLiveRef, "\n"), "ref_count=1") {
			t.Fatalf("expected retiring §4.3 with live ref_count=1 to be blocked, got %v", errsLiveRef)
		}

		// 4c. Retiring §4.3 with empty reason column -> blocked.
		retiredEmptyReason := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 |   |\n"
		errsEmptyReason := evaluateInvariantsLifecycle(overviewNo43, retiredEmptyReason, ownersNo43, refsZero43, baseBaseline)
		if len(errsEmptyReason) == 0 || !strings.Contains(strings.Join(errsEmptyReason, "\n"), "non-empty retirement reason") {
			t.Fatalf("expected empty retirement reason to be blocked, got %v", errsEmptyReason)
		}

		// 4d. Overlap/collision between active routing table and retired tombstone -> blocked.
		errsCollide := evaluateInvariantsLifecycle(baseOverview, retired43, makeBaseOwners(), makeBaseRefs(), baseBaseline)
		if len(errsCollide) == 0 || !strings.Contains(strings.Join(errsCollide, "\n"), "collides") {
			t.Fatalf("expected active/retired collision on §4.3 to be blocked, got %v", errsCollide)
		}

		// 4e. Zombie active section with ref_count == 0 -> blocked with retirement/anchor hint.
		errsZombie := evaluateInvariantsLifecycle(baseOverview, emptyRetired, makeBaseOwners(), refsZero43, baseBaseline)
		if len(errsZombie) == 0 || !strings.Contains(strings.Join(errsZombie, "\n"), "INVARIANTS_RETIRED.md") {
			t.Fatalf("expected zombie active section §4.3 (ref_count=0) to be blocked, got %v", errsZombie)
		}

		// 4f. Unknown/dangling section §9.99 referenced in live source/scripts -> blocked.
		refsUnknown := makeBaseRefs()
		refsUnknown["9.99"] = 1
		errsUnknown := evaluateInvariantsLifecycle(baseOverview, emptyRetired, makeBaseOwners(), refsUnknown, baseBaseline)
		if len(errsUnknown) == 0 || !strings.Contains(strings.Join(errsUnknown, "\n"), "unknown/dangling section §9.99") {
			t.Fatalf("expected unknown/dangling section §9.99 to be blocked, got %v", errsUnknown)
		}

		// 4g. Malformed script # comment anchors (missing § or fullwidth parens) -> blocked.
		_, pyMalformed := countScriptHashCommentInvariantAnchorsWithErrors("scripts/bad.py", []byte("# INVARIANT(6.13)\n# INVARIANT（§6.13）\n"))
		if len(pyMalformed) != 2 {
			t.Fatalf("expected 2 malformed script anchor errors, got %v", pyMalformed)
		}
	})

	// 5. Ops script hash comment scanner ignores string literals & regexes while counting real # comments.
	t.Run("script_hash_comment_scanner_ignores_strings", func(t *testing.T) {
		pySrc := []byte(strings.Join([]string{
			`PATTERN = "INVARIANT(§9.1)"`,
			`DOC = """`,
			`# INVARIANT(§9.2)`,
			`"""`,
			`# INVARIANT(§6.13, §6.14): real comment`,
			`x = 'a # INVARIANT(§9.3)'`,
		}, "\n"))
		pyCounts := countScriptHashCommentInvariantAnchors("scripts/sample.py", pySrc)
		if pyCounts["6.13"] != 1 || pyCounts["6.14"] != 1 || len(pyCounts) != 2 {
			t.Fatalf("unexpected Python comment counts: %v", pyCounts)
		}

		shSrc := []byte(strings.Join([]string{
			`echo "foo # INVARIANT(§9.1)"`,
			`echo 'bar # INVARIANT(§9.2)'`,
			`n=${#arr[@]}`,
			`# INVARIANT(§6.13): shell comment`,
			`cmd --ok # INVARIANT(§2.9)`,
		}, "\n"))
		shCounts := countScriptHashCommentInvariantAnchors("scripts/sample.sh", shSrc)
		if shCounts["6.13"] != 1 || shCounts["2.9"] != 1 || len(shCounts) != 2 {
			t.Fatalf("unexpected Shell comment counts: %v", shCounts)
		}
	})
}

type invariantSectionRecord struct {
	Shard    string
	NormBody string
}

var (
	reManualSectionStart = regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	reManualAnyH2OrH3    = regexp.MustCompile(`^###?\s+`)
)

func normalizeInvariantSectionBody(raw string) string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func parseInvariantManualSections(shardFiles map[string]string) map[string]invariantSectionRecord {
	shards := make([]string, 0, len(shardFiles))
	for name := range shardFiles {
		shards = append(shards, name)
	}
	sort.Strings(shards)

	sections := make(map[string]invariantSectionRecord)
	for _, name := range shards {
		text := strings.ReplaceAll(shardFiles[name], "\r\n", "\n")
		lines := strings.Split(text, "\n")
		for i := 0; i < len(lines); {
			m := reManualSectionStart.FindStringSubmatch(lines[i])
			if m == nil {
				i++
				continue
			}
			secID := m[1]
			j := i + 1
			for j < len(lines) && !reManualAnyH2OrH3.MatchString(lines[j]) {
				j++
			}
			sections[secID] = invariantSectionRecord{
				Shard:    name,
				NormBody: normalizeInvariantSectionBody(strings.Join(lines[i:j], "\n")),
			}
			i = j
		}
	}
	return sections
}

type diffAnchorSourceChange struct {
	OldPath    string
	Path       string
	OldContent []byte
	NewContent []byte
}

type diffAnchorSyncViolation struct {
	SectionID   string
	Shard       string
	TotalDelta  int
	TriggerInfo []string
}

func evaluateDiffNewAnchorsSyncManual(
	changes []diffAnchorSourceChange,
	baseManualShards map[string]string,
	currManualShards map[string]string,
) ([]string, []diffAnchorSyncViolation) {
	type fileDelta struct {
		path  string
		delta int
	}
	type pkgSecKey struct {
		pkgDir string
		secID  string
	}
	pkgNetDelta := make(map[pkgSecKey]int)
	pkgPositives := make(map[pkgSecKey][]fileDelta)

	for _, ch := range changes {
		oldPath := strings.TrimPrefix(filepath.ToSlash(ch.OldPath), "./")
		currPath := strings.TrimPrefix(filepath.ToSlash(ch.Path), "./")
		hasOld := oldPath != "" && isInvariantAnchorProductionFile(oldPath)
		hasNew := currPath != "" && isInvariantAnchorProductionFile(currPath)
		if !hasOld && !hasNew {
			continue
		}

		var oldCounts, newCounts map[string]int
		if hasOld {
			oldCounts = countSourceInvariantAnchors(oldPath, ch.OldContent)
		}
		if hasNew {
			newCounts = countSourceInvariantAnchors(currPath, ch.NewContent)
		}

		oldPkg := ""
		if hasOld {
			oldPkg = filepath.ToSlash(filepath.Dir(oldPath))
		}
		newPkg := ""
		if hasNew {
			newPkg = filepath.ToSlash(filepath.Dir(currPath))
		}

		if hasOld && hasNew && oldPkg == newPkg {
			seenSec := make(map[string]bool, len(oldCounts)+len(newCounts))
			for secID := range oldCounts {
				seenSec[secID] = true
			}
			for secID := range newCounts {
				seenSec[secID] = true
			}
			for secID := range seenSec {
				delta := newCounts[secID] - oldCounts[secID]
				if delta == 0 {
					continue
				}
				key := pkgSecKey{pkgDir: newPkg, secID: secID}
				pkgNetDelta[key] += delta
				if delta > 0 {
					pkgPositives[key] = append(pkgPositives[key], fileDelta{
						path:  currPath,
						delta: delta,
					})
				}
			}
			continue
		}

		if hasOld {
			for secID, count := range oldCounts {
				if count == 0 {
					continue
				}
				key := pkgSecKey{pkgDir: oldPkg, secID: secID}
				pkgNetDelta[key] -= count
			}
		}
		if hasNew {
			for secID, count := range newCounts {
				if count == 0 {
					continue
				}
				key := pkgSecKey{pkgDir: newPkg, secID: secID}
				pkgNetDelta[key] += count
				pkgPositives[key] = append(pkgPositives[key], fileDelta{
					path:  currPath,
					delta: count,
				})
			}
		}
	}

	// Only count net-positive anchor additions per (package directory, section ID).
	// Moving an existing anchor across sibling files in the same package during a pure
	// structural split (e.g. admin.go -1, admin_settings_cache.go +1) nets to 0, while
	// copies/duplications or cross-package additions still produce a positive net delta.
	addedBySection := make(map[string][]fileDelta)
	netDeltaBySection := make(map[string]int)
	for key, netDelta := range pkgNetDelta {
		if netDelta <= 0 {
			continue
		}
		netDeltaBySection[key.secID] += netDelta
		addedBySection[key.secID] = append(addedBySection[key.secID], pkgPositives[key]...)
	}

	if len(addedBySection) == 0 {
		return nil, nil
	}

	baseSections := parseInvariantManualSections(baseManualShards)
	currSections := parseInvariantManualSections(currManualShards)

	secIDs := make([]string, 0, len(addedBySection))
	for secID := range addedBySection {
		secIDs = append(secIDs, secID)
	}
	sort.Strings(secIDs)

	var violations []diffAnchorSyncViolation
	for _, secID := range secIDs {
		currRec, okCurr := currSections[secID]
		baseRec, okBase := baseSections[secID]
		if okCurr && (!okBase || currRec.NormBody != baseRec.NormBody) {
			continue
		}
		deltas := addedBySection[secID]
		sort.Slice(deltas, func(i, j int) bool {
			return deltas[i].path < deltas[j].path
		})
		triggers := make([]string, 0, len(deltas))
		for _, fd := range deltas {
			triggers = append(triggers, fmt.Sprintf("%s (+%d)", fd.path, fd.delta))
		}
		violations = append(violations, diffAnchorSyncViolation{
			SectionID:   secID,
			Shard:       currRec.Shard,
			TotalDelta:  netDeltaBySection[secID],
			TriggerInfo: triggers,
		})
	}
	return secIDs, violations
}

type gitDiffNameStatusEntry struct {
	Status  string
	OldPath string
	NewPath string
}

func parseGitDiffNameStatusZ(raw []byte) ([]gitDiffNameStatusEntry, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	raw = bytes.TrimSuffix(raw, []byte{0})
	parts := bytes.Split(raw, []byte{0})
	var out []gitDiffNameStatusEntry
	for i := 0; i < len(parts); {
		status := string(parts[i])
		if status == "" {
			i++
			continue
		}
		code := status[0]
		if code == 'R' || code == 'C' {
			if i+2 >= len(parts) {
				return nil, fmt.Errorf("malformed git diff -z rename/copy entry for status %q", status)
			}
			oldPath := string(parts[i+1])
			if code == 'C' {
				oldPath = ""
			}
			out = append(out, gitDiffNameStatusEntry{
				Status:  status,
				OldPath: oldPath,
				NewPath: string(parts[i+2]),
			})
			i += 3
			continue
		}
		if i+1 >= len(parts) {
			return nil, fmt.Errorf("malformed git diff -z entry for status %q", status)
		}
		p := string(parts[i+1])
		oldPath := p
		newPath := p
		switch code {
		case 'A':
			oldPath = ""
		case 'D':
			newPath = ""
		}
		out = append(out, gitDiffNameStatusEntry{
			Status:  status,
			OldPath: oldPath,
			NewPath: newPath,
		})
		i += 2
	}
	return out, nil
}

func candidateDiffBaseRefs(githubBaseRef string) []string {
	seen := make(map[string]bool, 4)
	refs := make([]string, 0, 4)
	add := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	if baseRef := strings.TrimSpace(githubBaseRef); baseRef != "" {
		if strings.HasPrefix(baseRef, "origin/") || strings.HasPrefix(baseRef, "refs/") {
			add(baseRef)
		} else {
			add("origin/" + baseRef)
			add(baseRef)
		}
	}
	add("origin/main")
	add("main")
	return refs
}

func runGitBytes(repoRoot string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-C", repoRoot, "-c", "core.quotePath=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func TestInvariantDiffNewAnchorsSyncManualGateSelfTest(t *testing.T) {
	baseShards := map[string]string{
		"01-shelf-http-and-auth.md":            "# Shard 01\n\n### 3.4 Outbound transport\n- **Contract**: pool transport.\n",
		"02-sqlite-tx-and-multi-db-schemas.md": "# Shard 02\n\n### 2.2 Optional cache writes\n- **Contract**: wrap hot paths.\n\n### 2.6 Scoped refresh\n- **Contract**: lock order.\n\n### 2.8 Multi-DB schemas\n- **Contract**: no unindexed subqueries.\n",
		"03-union-archive-and-watch.md":        "# Shard 03\n\n### 5.1 Zero unpack\n- **Contract**: never unpack on scan.\n",
	}

	// Case 1: Net-new §2.8 (and multi-section §2.2) anchor with manual unchanged (even with CRLF/trailing spaces) -> MUST fail.
	t.Run("case1_net_new_anchor_without_manual_update_blocked", func(t *testing.T) {
		currShards := map[string]string{
			"02-sqlite-tx-and-multi-db-schemas.md": strings.ReplaceAll(baseShards["02-sqlite-tx-and-multi-db-schemas.md"], "\n", "  \r\n") + "\r\n",
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "internal/database/query.go",
				Path:       "internal/database/query.go",
				OldContent: []byte("package database\nfunc f() {}\n"),
				NewContent: []byte("package database\n// Avoid unindexed scan. INVARIANT(§2.2, §2.8)\nfunc f() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 2 || netAdded[0] != "2.2" || netAdded[1] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.2 2.8]", netAdded)
		}
		if len(violations) != 2 {
			t.Fatalf("violations=%+v, want 2 violations for §2.2 and §2.8", violations)
		}
		v := violations[1]
		if v.SectionID != "2.8" || v.Shard != "02-sqlite-tx-and-multi-db-schemas.md" || v.TotalDelta != 1 {
			t.Fatalf("unexpected violation: %+v", v)
		}
		if len(v.TriggerInfo) != 1 || v.TriggerInfo[0] != "internal/database/query.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", v.TriggerInfo)
		}
	})

	// Case 2: Net-new §2.8 anchor with manual §2.8 substantively updated -> MUST pass.
	t.Run("case2_net_new_anchor_with_manual_update_allowed", func(t *testing.T) {
		currShards := map[string]string{
			"02-sqlite-tx-and-multi-db-schemas.md": strings.Replace(
				baseShards["02-sqlite-tx-and-multi-db-schemas.md"],
				"no unindexed subqueries.",
				"no unindexed subqueries; query.go enforces index coverage.",
				1,
			),
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "internal/database/query.go",
				Path:       "internal/database/query.go",
				OldContent: []byte("package database\nfunc f() {}\n"),
				NewContent: []byte("package database\n// Avoid unindexed scan. INVARIANT(§2.8)\nfunc f() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 1 || netAdded[0] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.8]", netAdded)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations when §2.8 manual body updated, got %+v", violations)
		}
	})

	// Case 3: Same-file relocation of existing anchor (count unchanged) or net decrease -> zero false positives.
	t.Run("case3_moved_or_removed_anchor_zero_false_positives", func(t *testing.T) {
		changes := []diffAnchorSourceChange{
			{
				OldPath: "internal/ingest/coordinator.go",
				Path:    "internal/ingest/coordinator.go",
				OldContent: []byte(
					"package ingest\n// Keep lock order. INVARIANT(§2.6)\nfunc a() {}\n" +
						"// Cache hot path 1. INVARIANT(§2.2)\n// Cache hot path 2. INVARIANT(§2.2)\nfunc b() {}\n",
				),
				NewContent: []byte(
					"package ingest\nfunc a() {}\n\n\t// Moved and indented. INVARIANT(§2.6)\n" +
						"// Cache hot path 1. INVARIANT(§2.2)\nfunc b() {}\n",
				),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
		if len(netAdded) != 0 || len(violations) != 0 {
			t.Fatalf("expected netAdded=[] and 0 violations for moved/removed anchors, got netAdded=%v violations=%+v",
				netAdded, violations)
		}
	})

	// Case 4: Added production file adds §3.4 while only unrelated §2.6 is edited -> MUST catch §3.4;
	//         meanwhile string literals containing INVARIANT(§5.1) and *_test.go files -> zero false positives.
	t.Run("case4_unrelated_section_update_and_string_literal_isolation", func(t *testing.T) {
		currShards := map[string]string{
			"01-shelf-http-and-auth.md": baseShards["01-shelf-http-and-auth.md"],
			"02-sqlite-tx-and-multi-db-schemas.md": strings.Replace(
				baseShards["02-sqlite-tx-and-multi-db-schemas.md"],
				"lock order.",
				"lock order updated for unrelated reason.",
				1,
			),
			"03-union-archive-and-watch.md": baseShards["03-union-archive-and-watch.md"],
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "",
				Path:       "internal/oneonefive/retry.go",
				OldContent: nil,
				NewContent: []byte("package oneonefive\n// Budget guard. INVARIANT(§3.4)\nfunc retry() {}\n"),
			},
			{
				OldPath:    "internal/scanner/manager.go",
				Path:       "internal/scanner/manager.go",
				OldContent: []byte("package scanner\nfunc s() {}\n"),
				NewContent: []byte("package scanner\nconst msg = \"// INVARIANT(§5.1)\"\nconst raw = `INVARIANT(§5.1)`\nfunc s() {}\n"),
			},
			{
				OldPath:    "web/reader/host/KomgaHostBridge.ts",
				Path:       "web/reader/host/KomgaHostBridge.ts",
				OldContent: []byte("export const x = 1;\n"),
				NewContent: []byte("export const a = '// INVARIANT(§5.1)';\nexport const b = `INVARIANT(§5.1)`;\n"),
			},
			{
				OldPath:    "",
				Path:       "internal/scanner/manager_test.go",
				OldContent: nil,
				NewContent: []byte("package scanner\n// Real comment in test file INVARIANT(§5.1)\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 1 || netAdded[0] != "3.4" {
			t.Fatalf("netAdded=%v, want [3.4] (only §3.4; string literals and *_test.go must be ignored)", netAdded)
		}
		if len(violations) != 1 {
			t.Fatalf("violations=%+v, want exactly 1 violation for §3.4", violations)
		}
		v := violations[0]
		if v.SectionID != "3.4" || v.Shard != "01-shelf-http-and-auth.md" || v.TotalDelta != 1 {
			t.Fatalf("unexpected violation: %+v", v)
		}
		if len(v.TriggerInfo) != 1 || v.TriggerInfo[0] != "internal/oneonefive/retry.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", v.TriggerInfo)
		}
	})

	// Case 5: Copied production file (Cxxx) keeps original file intact, so anchors in the new copy count as net-new (+delta).
	t.Run("case5_copied_file_with_existing_anchor_counted_as_net_new", func(t *testing.T) {
		raw := []byte("C095\x00internal/database/query.go\x00internal/database/query_copy.go\x00")
		entries, err := parseGitDiffNameStatusZ(raw)
		if err != nil {
			t.Fatalf("parseGitDiffNameStatusZ: %v", err)
		}
		if len(entries) != 1 || entries[0].OldPath != "" || entries[0].NewPath != "internal/database/query_copy.go" {
			t.Fatalf("expected C095 copy to clear OldPath, got %+v", entries)
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    entries[0].OldPath,
				Path:       entries[0].NewPath,
				OldContent: nil,
				NewContent: []byte("package database\n// Copied unindexed guard. INVARIANT(§2.8)\nfunc copyFn() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
		if len(netAdded) != 1 || netAdded[0] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.8]", netAdded)
		}
		if len(violations) != 1 || violations[0].SectionID != "2.8" || violations[0].TotalDelta != 1 {
			t.Fatalf("expected 1 violation for copied §2.8 anchor, got %+v", violations)
		}
		if len(violations[0].TriggerInfo) != 1 || violations[0].TriggerInfo[0] != "internal/database/query_copy.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", violations[0].TriggerInfo)
		}
	})

	// Case 6: Pure same-package file split redistributing existing anchors 1:1 nets to 0 (allowed),
	//         while duplicating an anchor across sibling files or moving across packages is still blocked.
	t.Run("case6_same_package_split_relocation_and_duplication_guard", func(t *testing.T) {
		relocated := []diffAnchorSourceChange{
			{
				OldPath:    "internal/httpserver/admin.go",
				Path:       "internal/httpserver/admin.go",
				OldContent: []byte("package httpserver\n// INVARIANT(§3.4, §2.8)\nfunc a() {}\n"),
				NewContent: []byte("package httpserver\n// INVARIANT(§2.8)\nfunc a() {}\n"),
			},
			{
				OldPath:    "",
				Path:       "internal/httpserver/admin_jobs_metadata.go",
				OldContent: nil,
				NewContent: []byte("package httpserver\n// INVARIANT(§3.4)\nfunc b() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(relocated, baseShards, baseShards)
		if len(netAdded) != 0 || len(violations) != 0 {
			t.Fatalf("expected 0 netAdded and 0 violations for 1:1 same-package split, got netAdded=%v violations=%+v", netAdded, violations)
		}

		duplicated := append(append([]diffAnchorSourceChange(nil), relocated...), diffAnchorSourceChange{
			OldPath:    "",
			Path:       "internal/httpserver/admin_settings_cache.go",
			OldContent: nil,
			NewContent: []byte("package httpserver\n// INVARIANT(§2.8)\nfunc c() {}\n"),
		})
		netAddedDup, violationsDup := evaluateDiffNewAnchorsSyncManual(duplicated, baseShards, baseShards)
		if len(netAddedDup) != 1 || netAddedDup[0] != "2.8" || len(violationsDup) != 1 || violationsDup[0].TotalDelta != 1 {
			t.Fatalf("expected duplicated §2.8 during split to be blocked, got netAdded=%v violations=%+v", netAddedDup, violationsDup)
		}

		crossPkg := []diffAnchorSourceChange{
			{
				OldPath:    "internal/httpserver/admin.go",
				Path:       "internal/httpserver/admin.go",
				OldContent: []byte("package httpserver\n// INVARIANT(§3.4)\nfunc a() {}\n"),
				NewContent: []byte("package httpserver\nfunc a() {}\n"),
			},
			{
				OldPath:    "",
				Path:       "internal/oneonefive/retry.go",
				OldContent: nil,
				NewContent: []byte("package oneonefive\n// INVARIANT(§3.4)\nfunc r() {}\n"),
			},
		}
		netAddedCross, violationsCross := evaluateDiffNewAnchorsSyncManual(crossPkg, baseShards, baseShards)
		if len(netAddedCross) != 1 || netAddedCross[0] != "3.4" || len(violationsCross) != 1 {
			t.Fatalf("expected cross-package relocation to still require manual sync, got netAdded=%v violations=%+v", netAddedCross, violationsCross)
		}
	})

	// Case 7: Real cross-package git rename (R100 / R075) must debit old package and credit
	//         target package separately (never cancel target package +1 with old package -1).
	t.Run("case7_cross_package_git_rename_blocks_without_old_pkg_cancel", func(t *testing.T) {
		for _, status := range []string{"R100", "R075"} {
			raw := []byte(status + "\x00internal/httpserver/moved.go\x00internal/oneonefive/moved.go\x00")
			entries, err := parseGitDiffNameStatusZ(raw)
			if err != nil {
				t.Fatalf("parseGitDiffNameStatusZ(%s): %v", status, err)
			}
			if len(entries) != 1 || entries[0].OldPath != "internal/httpserver/moved.go" || entries[0].NewPath != "internal/oneonefive/moved.go" {
				t.Fatalf("unexpected rename entry for %s: %+v", status, entries)
			}
			changes := []diffAnchorSourceChange{
				{
					OldPath:    entries[0].OldPath,
					Path:       entries[0].NewPath,
					OldContent: []byte("package httpserver\n// INVARIANT(§3.4)\nfunc f() {}\n"),
					NewContent: []byte("package oneonefive\n// INVARIANT(§3.4)\nfunc f() {}\n"),
				},
			}
			netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
			if len(netAdded) != 1 || netAdded[0] != "3.4" || len(violations) != 1 || violations[0].TotalDelta != 1 {
				t.Fatalf("%s cross-package rename must block target package (+1): netAdded=%v violations=%+v", status, netAdded, violations)
			}
			if len(violations[0].TriggerInfo) != 1 || violations[0].TriggerInfo[0] != "internal/oneonefive/moved.go (+1)" {
				t.Fatalf("%s unexpected trigger info: %+v", status, violations[0].TriggerInfo)
			}
		}
	})

	// Case 8: Renaming *_test.go to production *.go must not debit test-file anchors against production.
	t.Run("case8_test_file_renamed_to_prod_does_not_debit_test_anchors", func(t *testing.T) {
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "internal/database/helper_test.go",
				Path:       "internal/database/helper.go",
				OldContent: []byte("package database\n// INVARIANT(§2.8)\nfunc helper() {}\n"),
				NewContent: []byte("package database\n// INVARIANT(§2.8)\nfunc helper() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
		if len(netAdded) != 1 || netAdded[0] != "2.8" || len(violations) != 1 || violations[0].TotalDelta != 1 {
			t.Fatalf("expected _test.go -> .go rename to count as +1 net-new prod anchor, got netAdded=%v violations=%+v", netAdded, violations)
		}
		if len(violations[0].TriggerInfo) != 1 || violations[0].TriggerInfo[0] != "internal/database/helper.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", violations[0].TriggerInfo)
		}
	})

	// Case 9: Same-package split deleting original file (D old.go + 2 x A part_*.go) conserves 1:1 anchors.
	t.Run("case9_same_package_delete_and_split_conserves_anchors", func(t *testing.T) {
		raw := []byte("D\x00internal/httpserver/legacy.go\x00A\x00internal/httpserver/part_a.go\x00A\x00internal/httpserver/part_b.go\x00")
		entries, err := parseGitDiffNameStatusZ(raw)
		if err != nil {
			t.Fatalf("parseGitDiffNameStatusZ: %v", err)
		}
		if len(entries) != 3 || entries[0].OldPath != "internal/httpserver/legacy.go" || entries[0].NewPath != "" {
			t.Fatalf("unexpected split entries: %+v", entries)
		}
		conserved := []diffAnchorSourceChange{
			{
				OldPath:    entries[0].OldPath,
				Path:       entries[0].NewPath,
				OldContent: []byte("package httpserver\n// INVARIANT(§3.4, §2.8)\nfunc old() {}\n"),
				NewContent: nil,
			},
			{
				OldPath:    entries[1].OldPath,
				Path:       entries[1].NewPath,
				OldContent: nil,
				NewContent: []byte("package httpserver\n// INVARIANT(§3.4)\nfunc a() {}\n"),
			},
			{
				OldPath:    entries[2].OldPath,
				Path:       entries[2].NewPath,
				OldContent: nil,
				NewContent: []byte("package httpserver\n// INVARIANT(§2.8)\nfunc b() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(conserved, baseShards, baseShards)
		if len(netAdded) != 0 || len(violations) != 0 {
			t.Fatalf("expected 1:1 D+2A same-package split to pass, got netAdded=%v violations=%+v", netAdded, violations)
		}

		// Adding an extra duplicate §2.8 in part_a must still be blocked (+1).
		duplicated := append([]diffAnchorSourceChange(nil), conserved...)
		duplicated[1].NewContent = []byte("package httpserver\n// INVARIANT(§3.4, §2.8)\nfunc a() {}\n")
		netAddedDup, violationsDup := evaluateDiffNewAnchorsSyncManual(duplicated, baseShards, baseShards)
		if len(netAddedDup) != 1 || netAddedDup[0] != "2.8" || len(violationsDup) != 1 || violationsDup[0].TotalDelta != 1 {
			t.Fatalf("expected extra duplicated §2.8 in D+2A split to be blocked (+1), got netAdded=%v violations=%+v", netAddedDup, violationsDup)
		}
	})

	// Bonus sanity check on NUL-delimited git diff parser for M/A/D/R/C entries.
	t.Run("parse_git_diff_name_status_z", func(t *testing.T) {
		raw := []byte("M\x00internal/a.go\x00A\x00internal/b.go\x00D\x00internal/del.go\x00R100\x00internal/old.go\x00internal/new.go\x00C095\x00internal/src.go\x00internal/dst.go\x00")
		got, err := parseGitDiffNameStatusZ(raw)
		if err != nil {
			t.Fatalf("parseGitDiffNameStatusZ: %v", err)
		}
		if len(got) != 5 {
			t.Fatalf("len=%d, want 5: %+v", len(got), got)
		}
		if got[0].OldPath != "internal/a.go" || got[0].NewPath != "internal/a.go" ||
			got[1].OldPath != "" || got[1].NewPath != "internal/b.go" ||
			got[2].OldPath != "internal/del.go" || got[2].NewPath != "" ||
			got[3].OldPath != "internal/old.go" || got[3].NewPath != "internal/new.go" ||
			got[4].OldPath != "" || got[4].NewPath != "internal/dst.go" {
			t.Fatalf("unexpected parsed diff entries: %+v", got)
		}
	})

	t.Run("candidate_diff_base_refs", func(t *testing.T) {
		if got := strings.Join(candidateDiffBaseRefs(""), ","); got != "origin/main,main" {
			t.Fatalf("empty GITHUB_BASE_REF -> %q, want origin/main,main", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("main"), ","); got != "origin/main,main" {
			t.Fatalf("main GITHUB_BASE_REF -> %q, want origin/main,main", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("release/v4.6"), ","); got != "origin/release/v4.6,release/v4.6,origin/main,main" {
			t.Fatalf("release branch GITHUB_BASE_REF -> %q", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("origin/release/v4.6"), ","); got != "origin/release/v4.6,origin/main,main" {
			t.Fatalf("origin-prefixed GITHUB_BASE_REF -> %q", got)
		}
	})
}

func TestInvariantDiffNewAnchorsSyncManualGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".git")); err != nil {
		t.Skip("no .git directory")
	}

	// 1. Resolve <base> via git merge-base HEAD <ref> (preferring GITHUB_BASE_REF, then origin/main, then main).
	baseRefs := candidateDiffBaseRefs(os.Getenv("GITHUB_BASE_REF"))
	var baseSHA string
	var lastErr error
	for _, ref := range baseRefs {
		out, err := runGitBytes(repoRoot, "merge-base", "HEAD", ref)
		if err == nil {
			baseSHA = strings.TrimSpace(string(out))
			if baseSHA != "" {
				break
			}
		} else {
			lastErr = err
		}
	}
	if baseSHA == "" {
		t.Skipf("cannot resolve git merge-base against %v (shallow clone or detached history): %v", baseRefs, lastErr)
	}

	// 2. Collect all changed production source files from <base> to current working tree
	//    (committed + staged + unstaged + untracked). Use -M (renames) without -C (copies)
	//    so copied files with existing anchors are counted as net-new additions.
	diffOut, err := runGitBytes(repoRoot, "diff", "-z", "--name-status", "-M", "--diff-filter=ACMRTD", baseSHA)
	if err != nil {
		t.Fatalf("collect git diff against %s: %v", baseSHA, err)
	}
	diffEntries, err := parseGitDiffNameStatusZ(diffOut)
	if err != nil {
		t.Fatalf("parse git diff output: %v", err)
	}

	untrackedOut, err := runGitBytes(repoRoot, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		t.Fatalf("collect untracked files: %v", err)
	}

	seenNewPaths := make(map[string]bool, len(diffEntries))
	seenOldOnlyPaths := make(map[string]bool, len(diffEntries))
	var changes []diffAnchorSourceChange
	addChange := func(oldPath, newPath string) {
		oldSlash := strings.TrimPrefix(filepath.ToSlash(oldPath), "./")
		newSlash := strings.TrimPrefix(filepath.ToSlash(newPath), "./")
		hasOldProd := oldSlash != "" && isInvariantAnchorProductionFile(oldSlash)
		hasNewProd := newSlash != "" && isInvariantAnchorProductionFile(newSlash)
		if !hasOldProd && !hasNewProd {
			return
		}
		if hasNewProd {
			if seenNewPaths[newSlash] {
				return
			}
			seenNewPaths[newSlash] = true
		} else {
			if seenOldOnlyPaths[oldSlash] {
				return
			}
			seenOldOnlyPaths[oldSlash] = true
		}

		var newBytes []byte
		if hasNewProd {
			absNew := filepath.Join(repoRoot, filepath.FromSlash(newSlash))
			fi, err := os.Stat(absNew)
			if err != nil || fi.IsDir() {
				newSlash = ""
			} else {
				newBytes, err = os.ReadFile(absNew)
				if err != nil {
					t.Fatalf("read changed production file %s: %v", newSlash, err)
				}
			}
		} else {
			newSlash = ""
		}

		var oldBytes []byte
		if hasOldProd {
			var err error
			oldBytes, err = runGitBytes(repoRoot, "show", baseSHA+":"+oldSlash)
			if err != nil {
				t.Fatalf("git show %s:%s: %v", baseSHA, oldSlash, err)
			}
		} else {
			oldSlash = ""
		}

		if oldSlash == "" && newSlash == "" {
			return
		}
		changes = append(changes, diffAnchorSourceChange{
			OldPath:    oldSlash,
			Path:       newSlash,
			OldContent: oldBytes,
			NewContent: newBytes,
		})
	}

	for _, entry := range diffEntries {
		addChange(entry.OldPath, entry.NewPath)
	}
	if len(untrackedOut) > 0 {
		for _, rawPath := range bytes.Split(bytes.TrimSuffix(untrackedOut, []byte{0}), []byte{0}) {
			if len(rawPath) == 0 {
				continue
			}
			addChange("", string(rawPath))
		}
	}

	// 3. Load docs/invariants/*.md at <base> and in current working tree.
	baseManualShards := make(map[string]string)
	baseTreeOut, err := runGitBytes(repoRoot, "ls-tree", "-z", "--name-only", baseSHA, "--", "docs/invariants/")
	if err != nil {
		t.Fatalf("list docs/invariants at %s: %v", baseSHA, err)
	}
	if len(baseTreeOut) > 0 {
		for _, rawRel := range bytes.Split(bytes.TrimSuffix(baseTreeOut, []byte{0}), []byte{0}) {
			rel := string(rawRel)
			if rel == "" || !strings.HasSuffix(rel, ".md") {
				continue
			}
			content, err := runGitBytes(repoRoot, "show", baseSHA+":"+rel)
			if err != nil {
				t.Fatalf("git show %s:%s: %v", baseSHA, rel, err)
			}
			baseManualShards[filepath.Base(filepath.FromSlash(rel))] = string(content)
		}
	}

	currManualShards := make(map[string]string)
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	shardEntries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	for _, entry := range shardEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(shardsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read docs/invariants/%s: %v", entry.Name(), err)
		}
		currManualShards[entry.Name()] = string(raw)
	}

	netAddedIDs, violations := evaluateDiffNewAnchorsSyncManual(changes, baseManualShards, currManualShards)
	for _, v := range violations {
		manualTarget := "docs/invariants/" + v.Shard + "#§" + v.SectionID
		if v.Shard == "" {
			manualTarget = "docs/invariants/*.md (missing section §" + v.SectionID + ")"
		}
		t.Errorf("net-new INVARIANT(§%s) anchor(s) (+%d) in [%s] require synchronizing %s against merge-base %s",
			v.SectionID, v.TotalDelta, strings.Join(v.TriggerInfo, ", "), manualTarget, baseSHA[:min(12, len(baseSHA))])
	}
	t.Logf("TestInvariantDiffNewAnchorsSyncManualGate: base=%s changed_prod_files=%d net_added_anchor_sections=%d (%v) violations=%d",
		baseSHA[:min(12, len(baseSHA))], len(changes), len(netAddedIDs), netAddedIDs, len(violations))
}
