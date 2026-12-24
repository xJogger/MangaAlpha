package httpserver

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	maxProdGoFileLines = 2200
	maxTestGoFileLines = 2500
)

// legacyGoFileLineCeilings is a unidirectional shrink-only ratchet for existing
// Go files above the standard 2,200 (prod) / 2,500 (test) line budgets.
// Never add new entries; remove an entry as soon as its file is split or shrinks
// back within budget.
var legacyGoFileLineCeilings = map[string]int{
	// Production files (> 2,200 lines)
	"internal/database/union.go":            6251, // Wave 3B pending split
	"cmd/canaryprep/main.go":                6213, // Wave 3B pending split
	"internal/database/retained_records.go": 4075, // Wave 3B pending split
	"internal/bangumi/archive_index.go":     3407, // Wave 3B pending split
	"internal/database/catalog.go":          2728,
	"internal/database/startup_upgrade.go":  2669,
	"internal/extmeta/index.go":             2597,
	"internal/httpserver/opds.go":           2465,
	"internal/updater/updater.go":           2446,
	"internal/database/metadata.go":         2395,
	"internal/archive/epub.go":              2378,
	"internal/database/migrations.go":       2309,

	// Test files (> 2,500 lines)
	"cmd/canaryprep/main_test.go":               3907,
	"internal/httpserver/kobo_test.go":          3207,
	"internal/database/union_writeback_test.go": 2843,
}

func countGoFileLines(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	norm = bytes.TrimSuffix(norm, []byte("\n"))
	if len(norm) == 0 {
		return 0
	}
	return bytes.Count(norm, []byte("\n")) + 1
}

func goFileLineBudget(relSlash string) int {
	if strings.HasSuffix(relSlash, "_test.go") {
		return maxTestGoFileLines
	}
	return maxProdGoFileLines
}

func evaluateGoFileSizeBudget(fileLines map[string]int, ceilings map[string]int) []string {
	paths := make([]string, 0, len(fileLines))
	for rel := range fileLines {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	var violations []string
	for _, rel := range paths {
		lines := fileLines[rel]
		budget := goFileLineBudget(rel)
		if ceiling, listed := ceilings[rel]; listed {
			if lines > ceiling {
				violations = append(violations, fmt.Sprintf(
					"%s has %d lines, exceeding legacy ratchet ceiling %d (split instead of raising ceiling)",
					rel, lines, ceiling,
				))
			} else if lines <= budget {
				violations = append(violations, fmt.Sprintf(
					"%s has %d lines (<= standard budget %d); remove stale entry from legacyGoFileLineCeilings ratchet",
					rel, lines, budget,
				))
			}
			continue
		}
		if lines > budget {
			violations = append(violations, fmt.Sprintf(
				"%s has %d lines, exceeding standard budget %d (split file instead of adding to legacyGoFileLineCeilings)",
				rel, lines, budget,
			))
		}
	}

	ceilingPaths := make([]string, 0, len(ceilings))
	for rel := range ceilings {
		ceilingPaths = append(ceilingPaths, rel)
	}
	sort.Strings(ceilingPaths)
	for _, rel := range ceilingPaths {
		if _, exists := fileLines[rel]; !exists {
			violations = append(violations, fmt.Sprintf(
				"%s is listed in legacyGoFileLineCeilings but no longer exists; remove stale entry",
				rel,
			))
		}
	}
	return violations
}

func TestInvariantGoFileSizeBudgetGate(t *testing.T) {
	t.Run("self_test", func(t *testing.T) {
		ceilings := map[string]int{
			"internal/legacy/big.go":     2600,
			"internal/legacy/shrunk.go":  2400,
			"internal/legacy/deleted.go": 2300,
		}
		sample := map[string]int{
			"internal/clean/ok.go":          maxProdGoFileLines,
			"internal/clean/ok_test.go":     maxTestGoFileLines,
			"internal/clean/over.go":        maxProdGoFileLines + 1,
			"internal/clean/over_test.go":   maxTestGoFileLines + 1,
			"internal/legacy/big.go":        2601,
			"internal/legacy/shrunk.go":     maxProdGoFileLines,
			"internal/legacy/within_cap.go": maxProdGoFileLines - 10,
		}
		got := evaluateGoFileSizeBudget(sample, ceilings)
		wantNeedles := []string{
			"internal/clean/over.go has 2201 lines, exceeding standard budget 2200",
			"internal/clean/over_test.go has 2501 lines, exceeding standard budget 2500",
			"internal/legacy/big.go has 2601 lines, exceeding legacy ratchet ceiling 2600",
			"internal/legacy/shrunk.go has 2200 lines (<= standard budget 2200); remove stale entry",
			"internal/legacy/deleted.go is listed in legacyGoFileLineCeilings but no longer exists",
		}
		if len(got) != len(wantNeedles) {
			t.Fatalf("self-test violations count=%d, want %d:\n%s", len(got), len(wantNeedles), strings.Join(got, "\n"))
		}
		joined := strings.Join(got, "\n")
		for _, want := range wantNeedles {
			if !strings.Contains(joined, want) {
				t.Fatalf("self-test missing expected violation %q in:\n%s", want, joined)
			}
		}

		okViolations := evaluateGoFileSizeBudget(
			map[string]int{"internal/clean/ok.go": maxProdGoFileLines, "internal/clean/ok_test.go": maxTestGoFileLines, "internal/legacy/big.go": 2600},
			map[string]int{"internal/legacy/big.go": 2600},
		)
		if len(okViolations) != 0 {
			t.Fatalf("expected 0 violations for valid budget/ratchet snapshot, got:\n%s", strings.Join(okViolations, "\n"))
		}
	})

	repoRoot := invariantsRepoRoot(t)
	skipDirs := map[string]bool{
		".git": true, ".cache": true, "vendor": true, "node_modules": true,
		"testdata": true, "android": true, "web": true, "docs": true, "build": true,
	}
	fileLines := make(map[string]int)
	if err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != repoRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fileLines[filepath.ToSlash(rel)] = countGoFileLines(raw)
		return nil
	}); err != nil {
		t.Fatalf("walk Go files: %v", err)
	}
	if len(fileLines) == 0 {
		t.Fatal("expected non-empty Go source files in repository")
	}

	violations := evaluateGoFileSizeBudget(fileLines, legacyGoFileLineCeilings)
	if len(violations) > 0 {
		t.Fatalf("Go file line budget / ratchet violations:\n- %s", strings.Join(violations, "\n- "))
	}
	t.Logf("TestInvariantGoFileSizeBudgetGate: verified %d Go files (%d legacy ratchet entries)", len(fileLines), len(legacyGoFileLineCeilings))
}
