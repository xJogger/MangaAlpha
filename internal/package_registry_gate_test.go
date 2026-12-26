package internal_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

const (
	packageRegistrySchemaVersion     = 1
	packageRegistryMinProdLines      = 200
	packageRegistryInlineBudgetBytes = 96000
)

var (
	rePackageRegistryKey   = regexp.MustCompile(`^internal/[a-z0-9_]+(?:/[a-z0-9_]+)*$`)
	reInvariantShardPath   = regexp.MustCompile(`^docs/invariants/\d{2}[a-z]?-[a-z0-9-]+\.md$`)
	rePyQuotedString       = regexp.MustCompile(`"([^"]+)"`)
	rePyStageRuleHeader    = regexp.MustCompile(`^\s+"([^"]+)"\s*:\s*\{\s*$`)
	rePyRuleSectionInclude = regexp.MustCompile(`^\s+"include"\s*:\s*\(\s*$`)
	rePyRuleSectionExclude = regexp.MustCompile(`^\s+"exclude"\s*:\s*\(\s*$`)
)

type packageRegistryFile struct {
	SchemaVersion int                             `json:"schema_version"`
	Packages      map[string]packageRegistryEntry `json:"packages"`
}

type packageRegistryEntry struct {
	InvariantShards []string `json:"invariant_shards"`
	GCPStages       []string `json:"gcp_stages"`
}

type gcpStageRule struct {
	Name    string
	Include []*regexp.Regexp
	Exclude []*regexp.Regexp
}

type prodPackageInfo struct {
	RelDir    string
	ProdLines int
	ProdFiles []string
}

func decodePackageRegistryStrict(raw []byte) (packageRegistryFile, error) {
	if err := checkNoDuplicateJSONKeys(raw); err != nil {
		return packageRegistryFile{}, err
	}
	var reg packageRegistryFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reg); err != nil {
		return packageRegistryFile{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return packageRegistryFile{}, errors.New("unexpected trailing JSON token")
		}
		return packageRegistryFile{}, err
	}
	return reg, nil
}

func checkNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := make(map[string]struct{})
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return fmt.Errorf("expected object key string, got %T", keyTok)
				}
				if _, dup := seen[key]; dup {
					return fmt.Errorf("duplicate JSON object key %q", key)
				}
				seen[key] = struct{}{}
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token() // closing '}'
			return err
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token() // closing ']'
			return err
		}
		return nil
	}
	return walk()
}

func compileGateGlob(pattern string) (*regexp.Regexp, error) {
	norm := strings.TrimSpace(strings.ReplaceAll(pattern, "\\", "/"))
	caseInsensitive := false
	if strings.HasPrefix(norm, "(?i)") {
		caseInsensitive = true
		norm = norm[4:]
	}
	rootAnchored := false
	if strings.HasPrefix(norm, "./") {
		rootAnchored = true
		norm = norm[2:]
	}
	isBasenameWildcard := !rootAnchored && !strings.Contains(norm, "/") && (strings.Contains(norm, "*") || strings.Contains(norm, "?"))
	var b strings.Builder
	if caseInsensitive {
		b.WriteString("(?i)")
	}
	if isBasenameWildcard {
		b.WriteString("^(?:.*/)?")
	} else {
		b.WriteString("^")
	}
	for i := 0; i < len(norm); {
		switch {
		case strings.HasPrefix(norm[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(norm[i:], "/**") && i+3 == len(norm):
			b.WriteString("/.*")
			i += 3
		case strings.HasPrefix(norm[i:], "**"):
			b.WriteString(".*")
			i += 2
		case norm[i] == '*':
			b.WriteString("[^/]*")
			i++
		case norm[i] == '?':
			b.WriteString("[^/]")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(norm[i : i+1]))
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// parseGateAttestationGCPStages extracts the canonical ordered GCP stages and their
// include/exclude path rules directly from scripts/lib/gate_attestation.py so Go tests
// enforce exact 1:1 parity without spawning external interpreters.
func parseGateAttestationGCPStages(src string) ([]string, map[string]gcpStageRule, error) {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")

	var goFuzzSubstages []string
	var stageOrder []string
	rules := make(map[string]gcpStageRule)

	inGoFuzz := false
	inStageOrder := false
	inPathRules := false
	currentStage := ""
	currentSection := "" // "include" or "exclude"

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "GCP_GO_FUZZ_SUBSTAGES"):
			inGoFuzz = true
			continue
		case inGoFuzz:
			if trimmed == ")" {
				inGoFuzz = false
				continue
			}
			for _, m := range rePyQuotedString.FindAllStringSubmatch(trimmed, -1) {
				goFuzzSubstages = append(goFuzzSubstages, m[1])
			}
			continue

		case strings.HasPrefix(trimmed, "GCP_STAGE_ORDER"):
			inStageOrder = true
			continue
		case inStageOrder:
			if trimmed == ")" {
				inStageOrder = false
				continue
			}
			if strings.HasPrefix(trimmed, "*GCP_GO_FUZZ_SUBSTAGES") {
				stageOrder = append(stageOrder, goFuzzSubstages...)
				continue
			}
			for _, m := range rePyQuotedString.FindAllStringSubmatch(trimmed, -1) {
				stageOrder = append(stageOrder, m[1])
			}
			continue

		case strings.HasPrefix(trimmed, "GCP_STAGE_PATH_RULES"):
			inPathRules = true
			continue
		case inPathRules:
			if line == "}" {
				inPathRules = false
				currentStage = ""
				currentSection = ""
				continue
			}
			if currentStage == "" {
				if m := rePyStageRuleHeader.FindStringSubmatch(line); m != nil {
					currentStage = m[1]
					rules[currentStage] = gcpStageRule{Name: currentStage}
				}
				continue
			}
			if currentSection == "" {
				if rePyRuleSectionInclude.MatchString(line) {
					currentSection = "include"
					continue
				}
				if rePyRuleSectionExclude.MatchString(line) {
					currentSection = "exclude"
					continue
				}
				if trimmed == "}," || trimmed == "}" {
					currentStage = ""
				}
				continue
			}
			if trimmed == ")," || trimmed == ")" {
				currentSection = ""
				continue
			}
			for _, m := range rePyQuotedString.FindAllStringSubmatch(trimmed, -1) {
				re, err := compileGateGlob(m[1])
				if err != nil {
					return nil, nil, fmt.Errorf("compile glob %q for stage %s: %w", m[1], currentStage, err)
				}
				rule := rules[currentStage]
				if currentSection == "include" {
					rule.Include = append(rule.Include, re)
				} else {
					rule.Exclude = append(rule.Exclude, re)
				}
				rules[currentStage] = rule
			}
		}
	}

	if len(stageOrder) != 11 {
		return nil, nil, fmt.Errorf("expected 11 canonical GCP stages in gate_attestation.py, parsed %d (%v)", len(stageOrder), stageOrder)
	}
	for _, st := range stageOrder {
		if _, ok := rules[st]; !ok {
			return nil, nil, fmt.Errorf("stage %q missing from GCP_STAGE_PATH_RULES", st)
		}
	}
	return stageOrder, rules, nil
}

func computeExpectedGCPStagesForFiles(files []string, stageOrder []string, rules map[string]gcpStageRule) []string {
	out := make([]string, 0)
	for _, st := range stageOrder {
		rule := rules[st]
		matched := false
		for _, f := range files {
			inc := false
			for _, re := range rule.Include {
				if re.MatchString(f) {
					inc = true
					break
				}
			}
			if !inc {
				continue
			}
			exc := false
			for _, re := range rule.Exclude {
				if re.MatchString(f) {
					exc = true
					break
				}
			}
			if !exc {
				matched = true
				break
			}
		}
		if matched {
			out = append(out, st)
		}
	}
	return out
}

func collectInternalProdPackages(t *testing.T, repoRoot string) map[string]prodPackageInfo {
	t.Helper()
	internalRoot := filepath.Join(repoRoot, "internal")
	pkgs := make(map[string]prodPackageInfo)

	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			rel := relSlash(repoRoot, path)
			if rel == "internal/testutil" || strings.HasPrefix(rel, "internal/testutil/") {
				return filepath.SkipDir
			}
			if d.Name() == "testdata" || d.Name() == "static" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := countTextLines(raw)
		pkgRel := relSlash(repoRoot, filepath.Dir(path))
		info := pkgs[pkgRel]
		info.RelDir = pkgRel
		info.ProdLines += lines
		info.ProdFiles = append(info.ProdFiles, relSlash(repoRoot, path))
		pkgs[pkgRel] = info
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	for k, v := range pkgs {
		sort.Strings(v.ProdFiles)
		pkgs[k] = v
	}
	return pkgs
}

func countTextLines(raw []byte) int {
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

func validatePackageRegistry(
	reg packageRegistryFile,
	prodPkgs map[string]prodPackageInfo,
	overviewBytes int,
	shardSizes map[string]int,
	stageOrder []string,
	stageRules map[string]gcpStageRule,
) []string {
	var errs []string
	if reg.SchemaVersion != packageRegistrySchemaVersion {
		errs = append(errs, fmt.Sprintf("schema_version = %d, want %d", reg.SchemaVersion, packageRegistrySchemaVersion))
	}
	if len(reg.Packages) == 0 {
		errs = append(errs, "packages map must be non-empty")
		return errs
	}

	validStages := make(map[string]bool, len(stageOrder))
	for _, st := range stageOrder {
		validStages[st] = true
	}

	// 1. Every internal/** production package (outside internal/testutil) with >= 200 lines must be registered.
	pkgNames := make([]string, 0, len(prodPkgs))
	for pkg := range prodPkgs {
		pkgNames = append(pkgNames, pkg)
	}
	sort.Strings(pkgNames)
	for _, pkg := range pkgNames {
		info := prodPkgs[pkg]
		if info.ProdLines < packageRegistryMinProdLines {
			continue
		}
		if _, ok := reg.Packages[pkg]; !ok {
			errs = append(errs, fmt.Sprintf("production package %s (%d lines >= %d) is missing from internal/package_registry.json", pkg, info.ProdLines, packageRegistryMinProdLines))
		}
	}

	// 2. Validate every registered package entry.
	regKeys := make([]string, 0, len(reg.Packages))
	for k := range reg.Packages {
		regKeys = append(regKeys, k)
	}
	sort.Strings(regKeys)
	for _, pkg := range regKeys {
		entry := reg.Packages[pkg]
		if !rePackageRegistryKey.MatchString(pkg) {
			errs = append(errs, fmt.Sprintf("invalid package key %q (must be normalized internal/<pkg> without trailing slash)", pkg))
			continue
		}
		info, exists := prodPkgs[pkg]
		if !exists || len(info.ProdFiles) == 0 {
			errs = append(errs, fmt.Sprintf("registered package %s does not exist or has no production .go files", pkg))
		}

		// Invariant shards: non-empty, unique, valid existing shard paths, cumulative budget <= 96,000 B.
		if len(entry.InvariantShards) == 0 {
			errs = append(errs, fmt.Sprintf("%s: invariant_shards must be a non-empty array", pkg))
		}
		seenShards := make(map[string]bool, len(entry.InvariantShards))
		totalBytes := overviewBytes
		for _, shard := range entry.InvariantShards {
			if !reInvariantShardPath.MatchString(shard) {
				errs = append(errs, fmt.Sprintf("%s: invalid invariant_shard path %q", pkg, shard))
				continue
			}
			if seenShards[shard] {
				errs = append(errs, fmt.Sprintf("%s: duplicate invariant_shard %q", pkg, shard))
				continue
			}
			seenShards[shard] = true
			sz, ok := shardSizes[shard]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s: invariant_shard %q does not exist on disk", pkg, shard))
				continue
			}
			totalBytes += sz
		}
		if totalBytes > packageRegistryInlineBudgetBytes {
			errs = append(errs, fmt.Sprintf("%s: docs/INVARIANTS.md + invariant_shards total %d B exceeds %d B inline budget", pkg, totalBytes, packageRegistryInlineBudgetBytes))
		}

		// GCP stages: non-nil array, unique, valid 11-stage names, and 1:1 parity with gate_attestation.py.
		if entry.GCPStages == nil {
			errs = append(errs, fmt.Sprintf("%s: gcp_stages must be a JSON array (use [] if none)", pkg))
		}
		seenStages := make(map[string]bool, len(entry.GCPStages))
		for _, st := range entry.GCPStages {
			if !validStages[st] {
				errs = append(errs, fmt.Sprintf("%s: unknown gcp_stage %q (must be one of %v)", pkg, st, stageOrder))
				continue
			}
			if seenStages[st] {
				errs = append(errs, fmt.Sprintf("%s: duplicate gcp_stage %q", pkg, st))
			}
			seenStages[st] = true
		}
		if exists && len(info.ProdFiles) > 0 && stageRules != nil {
			wantStages := computeExpectedGCPStagesForFiles(info.ProdFiles, stageOrder, stageRules)
			gotSorted := append([]string(nil), entry.GCPStages...)
			wantSorted := append([]string(nil), wantStages...)
			sort.Strings(gotSorted)
			sort.Strings(wantSorted)
			if !slices.Equal(gotSorted, wantSorted) {
				errs = append(errs, fmt.Sprintf("%s: gcp_stages %v conflicts with scripts/lib/gate_attestation.py rules %v", pkg, entry.GCPStages, wantStages))
			}
		}
	}

	return errs
}

func TestArchitecturePackageRegistryCompletenessGate(t *testing.T) {
	t.Parallel()

	repoRoot := findRepoRoot(t)

	gatePyPath := filepath.Join(repoRoot, "scripts", "lib", "gate_attestation.py")
	gatePyRaw, err := os.ReadFile(gatePyPath)
	if err != nil {
		t.Fatalf("read %s: %v", gatePyPath, err)
	}
	stageOrder, stageRules, err := parseGateAttestationGCPStages(string(gatePyRaw))
	if err != nil {
		t.Fatalf("parse gate_attestation.py GCP stages: %v", err)
	}

	// Self-test validator negative cases before checking real repo state.
	t.Run("ValidatorSelfTest", func(t *testing.T) {
		samplePkgs := map[string]prodPackageInfo{
			"internal/alpha": {RelDir: "internal/alpha", ProdLines: 250, ProdFiles: []string{"internal/alpha/a.go"}},
			"internal/beta":  {RelDir: "internal/beta", ProdLines: 210, ProdFiles: []string{"internal/beta/b.go"}},
			"internal/tiny":  {RelDir: "internal/tiny", ProdLines: 50, ProdFiles: []string{"internal/tiny/t.go"}},
		}
		sampleShards := map[string]int{
			"docs/invariants/01-shelf-http-and-auth.md":            45000,
			"docs/invariants/02-sqlite-tx-and-multi-db-schemas.md": 45000,
		}
		badReg := packageRegistryFile{
			SchemaVersion: 2,
			Packages: map[string]packageRegistryEntry{
				"internal/alpha": {
					InvariantShards: []string{
						"docs/invariants/01-shelf-http-and-auth.md",
						"docs/invariants/02-sqlite-tx-and-multi-db-schemas.md",
						"docs/invariants/99-missing.md",
					},
					GCPStages: []string{"invalid-stage"},
				},
				"internal/ghost/": {
					InvariantShards: nil,
					GCPStages:       nil,
				},
			},
		}
		gotErrs := validatePackageRegistry(badReg, samplePkgs, 16000, sampleShards, stageOrder, nil)
		joined := strings.Join(gotErrs, "\n")
		for _, want := range []string{
			"schema_version = 2, want 1",
			"internal/beta (210 lines >= 200) is missing",
			"99-missing.md\" does not exist",
			"exceeds 96000 B inline budget",
			"unknown gcp_stage \"invalid-stage\"",
			"invalid package key \"internal/ghost/\"",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected validator error %q, got:\n%s", want, joined)
			}
		}

		// Duplicate key detection in raw JSON.
		dupRaw := []byte(`{"schema_version":1,"packages":{"internal/a":{"invariant_shards":["docs/invariants/01-shelf-http-and-auth.md"],"gcp_stages":[]},"internal/a":{"invariant_shards":["docs/invariants/01-shelf-http-and-auth.md"],"gcp_stages":[]}}}`)
		if _, err := decodePackageRegistryStrict(dupRaw); err == nil || !strings.Contains(err.Error(), "duplicate JSON object key") {
			t.Fatalf("expected duplicate key rejection, got err=%v", err)
		}
	})

	regPath := filepath.Join(repoRoot, "internal", "package_registry.json")
	regRaw, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read %s: %v", regPath, err)
	}
	if len(regRaw) == 0 || regRaw[len(regRaw)-1] != '\n' {
		t.Fatalf("internal/package_registry.json must end with a trailing newline")
	}
	reg, err := decodePackageRegistryStrict(regRaw)
	if err != nil {
		t.Fatalf("strict decode internal/package_registry.json: %v", err)
	}

	overviewInfo, err := os.Stat(filepath.Join(repoRoot, "docs", "INVARIANTS.md"))
	if err != nil {
		t.Fatalf("stat docs/INVARIANTS.md: %v", err)
	}
	shardSizes := make(map[string]int)
	shardEntries, err := os.ReadDir(filepath.Join(repoRoot, "docs", "invariants"))
	if err != nil {
		t.Fatalf("readdir docs/invariants: %v", err)
	}
	for _, ent := range shardEntries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			t.Fatalf("stat docs/invariants/%s: %v", ent.Name(), err)
		}
		shardSizes["docs/invariants/"+ent.Name()] = int(info.Size())
	}

	prodPkgs := collectInternalProdPackages(t, repoRoot)
	errs := validatePackageRegistry(reg, prodPkgs, int(overviewInfo.Size()), shardSizes, stageOrder, stageRules)
	if len(errs) > 0 {
		t.Fatalf("internal/package_registry.json completeness gate failed:\n  - %s", strings.Join(errs, "\n  - "))
	}

	t.Logf("TestArchitecturePackageRegistryCompletenessGate passed: registered=%d totalInternalProdPkgs=%d stages=%d",
		len(reg.Packages), len(prodPkgs), len(stageOrder))
}
