package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Pass Fingerprint Seals Gate (docs/invariants/seals/*.json)
// ---------------------------------------------------------------------------

const (
	passSealSchemaVersion = 1
	stalePassSealGuidance = "生产代码已变更导致 pass 铅封崩断：若新引入跨层契约请执行 unseal 并挂 // INVARIANT(§X.Y) 入册；若确认仍为自解释无暗坑代码请重跑 seal 刷新铅封"
)

var (
	passSealExcludedDirNames = map[string]bool{
		"node_modules": true,
		"__pycache__":  true,
		"testdata":     true,
		"tests":        true,
		"test":         true,
		"__tests__":    true,
		"androidTest":  true,
		"updatertest":  true,
		"reader_dist":  true,
		"dist":         true,
		"build":        true,
	}
	passSealExcludedTestSuffixesLower = []string{
		"_test.go",
		".test.js",
		".test.jsx",
		".test.cjs",
		".test.mjs",
		".test.ts",
		".test.tsx",
		".spec.js",
		".spec.jsx",
		".spec.cjs",
		".spec.mjs",
		".spec.ts",
		".spec.tsx",
		".e2e.py",
		".e2e.js",
		".e2e.ts",
		"test.kt",
		"tests.kt",
		"test.java",
		"tests.java",
		"_test.cpp",
		"_test.cc",
		"_test.c",
		"_test.py",
		"_test.sh",
		".pyc",
		".pyo",
	}
	perfunctoryReasonWords = map[string]bool{
		"ok":          true,
		"pass":        true,
		"todo":        true,
		"test":        true,
		"none":        true,
		"wip":         true,
		"fixme":       true,
		"n/a":         true,
		"na":          true,
		"skip":        true,
		"ignore":      true,
		"tbd":         true,
		"placeholder": true,
		"lgtm":        true,
		"good":        true,
		"fine":        true,
		"yes":         true,
		"no":          true,
		"temp":        true,
		"tmp":         true,
	}
	rePassSealSHA256          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	rePassSealInvariantAnchor = regexp.MustCompile(`INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)`)
	reReasonTokenSplit        = regexp.MustCompile(`[\s\-_.:,;!?/\\|()\[\]{}'"]+`)
	reWindowsDrivePrefix      = regexp.MustCompile(`^[A-Za-z]:`)
)

type passSealEntry struct {
	FileCount  int    `json:"file_count"`
	Kind       string `json:"kind"`
	ProdSHA256 string `json:"prod_sha256"`
	Reason     string `json:"reason"`
	Shard      string `json:"-"`
}

type passSealShardFile struct {
	SchemaVersion int                      `json:"schema_version"`
	Seals         map[string]passSealEntry `json:"seals"`
}

type passSealVerifyError struct {
	Code    string
	Target  string
	Shard   string
	Message string
}

type passSealVerifyResult struct {
	ShardCount int
	SealCount  int
	ValidSeals map[string]passSealEntry
	Errors     []passSealVerifyError
}

type passSealPathError struct {
	Code    string
	Message string
}

func (e *passSealPathError) Error() string {
	return e.Message
}

func normalizePassSealRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("target path must be a non-empty repo-relative path")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || reWindowsDrivePrefix.MatchString(trimmed) {
		return "", fmt.Errorf("target path must be repo-relative, got %q", raw)
	}
	s := strings.ReplaceAll(trimmed, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimRight(s, "/")
	if s == "" || s == "." {
		return "", fmt.Errorf("target path must be a non-empty repo-relative path")
	}
	if strings.HasPrefix(s, "/") || reWindowsDrivePrefix.MatchString(s) {
		return "", fmt.Errorf("target path must be repo-relative, got %q", raw)
	}
	rawParts := strings.Split(s, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == "" {
			continue
		}
		if p == "." || p == ".." {
			return "", fmt.Errorf("target path must not contain '.' or '..': %q", raw)
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("target path must be non-empty")
	}
	return strings.Join(parts, "/"), nil
}

func passSealHasExcludedDirSegment(relPosix string) bool {
	if relPosix == "" {
		return false
	}
	parts := strings.Split(relPosix, "/")
	for i, seg := range parts {
		if strings.HasPrefix(seg, ".") {
			return true
		}
		if passSealExcludedDirNames[seg] {
			return true
		}
		if i > 0 && parts[i-1] == "src" && (strings.HasPrefix(seg, "test") || strings.HasPrefix(seg, "androidTest")) {
			return true
		}
		if i > 0 && parts[i-1] == "scripts" && seg == "helpers" {
			return true
		}
	}
	return false
}

func passSealIsExcludedTestFilename(base string) bool {
	if strings.HasPrefix(base, ".") {
		return true
	}
	lower := strings.ToLower(base)
	if lower == "conftest.py" {
		return true
	}
	if strings.HasPrefix(lower, "test_") && strings.HasSuffix(lower, ".py") {
		return true
	}
	for _, suf := range passSealExcludedTestSuffixesLower {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func passSealIsProdFileRel(relPosix string) bool {
	if relPosix == "" {
		return false
	}
	idx := strings.LastIndexByte(relPosix, '/')
	base := relPosix
	parent := ""
	if idx >= 0 {
		parent = relPosix[:idx]
		base = relPosix[idx+1:]
	}
	if passSealIsExcludedTestFilename(base) {
		return false
	}
	if parent != "" && passSealHasExcludedDirSegment(parent) {
		return false
	}
	return true
}

func expectedPassSealShardName(targetRel, kind string) (string, error) {
	switch kind {
	case "dir":
		return strings.ReplaceAll(targetRel, "/", "__") + ".json", nil
	case "file":
		idx := strings.LastIndexByte(targetRel, '/')
		if idx < 0 {
			return "_root.json", nil
		}
		parent := targetRel[:idx]
		return strings.ReplaceAll(parent, "/", "__") + ".json", nil
	default:
		return "", fmt.Errorf("invalid seal kind %q", kind)
	}
}

func validateReasonText(reason string, minRunes int) string {
	trimmed := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(trimmed); n < minRunes {
		return fmt.Sprintf("reason must be at least %d characters (got %d)", minRunes, n)
	}
	lower := strings.ToLower(trimmed)
	if perfunctoryReasonWords[lower] {
		return fmt.Sprintf("reason must not be perfunctory placeholder %q", trimmed)
	}
	rawToks := reReasonTokenSplit.Split(lower, -1)
	var toks []string
	for _, tok := range rawToks {
		if tok != "" {
			toks = append(toks, tok)
		}
	}
	if len(toks) == 0 {
		return "reason must contain meaningful text"
	}
	allPerfunctory := true
	for _, tok := range toks {
		if !perfunctoryReasonWords[tok] {
			allPerfunctory = false
			break
		}
	}
	if allPerfunctory {
		return fmt.Sprintf("reason must not consist solely of perfunctory words: %q", trimmed)
	}
	return ""
}

func passSealTargetsOverlap(a, b string) bool {
	if a == b {
		return false
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func resolveRealRepoRoot(repoRoot string) (string, error) {
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	return filepath.Clean(realRoot), nil
}

func pathWithinRealRoot(realRoot, targetPath string) error {
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("resolve abs path %q: %v", targetPath, err)}
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("resolve realpath %q: %v", targetPath, err)}
	}
	rel, err := filepath.Rel(realRoot, filepath.Clean(realPath))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("path %q resolves outside repository root", targetPath)}
	}
	return nil
}

func validatePassSealTargetOnDisk(repoRoot, targetRel string) (string, fs.FileInfo, string, error) {
	realRoot, err := resolveRealRepoRoot(repoRoot)
	if err != nil {
		return "", nil, "", &passSealPathError{Code: "IO_ERROR", Message: fmt.Sprintf("resolve repo root: %v", err)}
	}
	cur := repoRoot
	parts := strings.Split(targetRel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		lfi, lerr := os.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return "", nil, "", &passSealPathError{Code: "MISSING_TARGET", Message: fmt.Sprintf("sealed target %q does not exist", targetRel)}
			}
			return "", nil, "", &passSealPathError{Code: "IO_ERROR", Message: lerr.Error()}
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			relLink := strings.Join(parts[:i+1], "/")
			return "", nil, "", &passSealPathError{
				Code:    "SYMLINK_FORBIDDEN",
				Message: fmt.Sprintf("symlink is forbidden in sealed target path: %q", relLink),
			}
		}
		if i == len(parts)-1 {
			if err := pathWithinRealRoot(realRoot, cur); err != nil {
				return "", nil, "", err
			}
			return cur, lfi, realRoot, nil
		}
	}
	return "", nil, "", &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("empty target %q", targetRel)}
}

func collectPassSealProdFilesInDir(repoRoot, dirRel string) ([]string, error) {
	if passSealHasExcludedDirSegment(dirRel) {
		return nil, nil
	}
	absDir, fi, realRoot, err := validatePassSealTargetOnDisk(repoRoot, dirRel)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, nil
	}
	var out []string
	var walk func(curAbs, curRel string) error
	walk = func(curAbs, curRel string) error {
		entries, err := os.ReadDir(curAbs)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			childAbs := filepath.Join(curAbs, entry.Name())
			childRel := curRel + "/" + entry.Name()
			lfi, lerr := os.Lstat(childAbs)
			if lerr != nil {
				return lerr
			}
			if lfi.Mode()&os.ModeSymlink != 0 {
				return &passSealPathError{
					Code:    "SYMLINK_FORBIDDEN",
					Message: fmt.Sprintf("symlink is forbidden inside sealed directory %q: %q", dirRel, childRel),
				}
			}
			if lfi.IsDir() {
				if passSealHasExcludedDirSegment(childRel) {
					continue
				}
				if err := walk(childAbs, childRel); err != nil {
					return err
				}
				continue
			}
			if lfi.Mode().IsRegular() {
				if err := pathWithinRealRoot(realRoot, childAbs); err != nil {
					return err
				}
				if passSealIsProdFileRel(childRel) {
					out = append(out, childRel)
				}
			}
		}
		return nil
	}
	if err := walk(absDir, dirRel); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func computePassSealTargetFingerprint(repoRoot, targetRel, kind string) (string, int, []string, error) {
	absTarget, fi, _, err := validatePassSealTargetOnDisk(repoRoot, targetRel)
	if err != nil {
		return "", 0, nil, err
	}
	switch kind {
	case "file":
		if !fi.Mode().IsRegular() {
			return "", 0, nil, fmt.Errorf("target %q is not a regular file", targetRel)
		}
		if !passSealIsProdFileRel(targetRel) {
			return "", 0, nil, fmt.Errorf("target %q is not a non-test production file", targetRel)
		}
		raw, err := os.ReadFile(absTarget)
		if err != nil {
			return "", 0, nil, err
		}
		norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(norm)
		return hex.EncodeToString(sum[:]), 1, []string{targetRel}, nil
	case "dir":
		if !fi.IsDir() {
			return "", 0, nil, fmt.Errorf("target %q is not a directory", targetRel)
		}
		if passSealHasExcludedDirSegment(targetRel) {
			return "", 0, nil, fmt.Errorf("target directory %q is excluded", targetRel)
		}
		files, err := collectPassSealProdFilesInDir(repoRoot, targetRel)
		if err != nil {
			return "", 0, nil, err
		}
		if len(files) == 0 {
			return "", 0, nil, fmt.Errorf("target directory %q contains zero non-test production files", targetRel)
		}
		prefix := targetRel + "/"
		type relPair struct {
			inDir  string
			inRepo string
		}
		pairs := make([]relPair, 0, len(files))
		for _, relPosix := range files {
			pairs = append(pairs, relPair{
				inDir:  strings.TrimPrefix(relPosix, prefix),
				inRepo: relPosix,
			})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].inDir < pairs[j].inDir })
		h := sha256.New()
		nul := []byte{0}
		sortedRepoFiles := make([]string, 0, len(pairs))
		for _, pair := range pairs {
			raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(pair.inRepo)))
			if err != nil {
				return "", 0, nil, err
			}
			norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
			h.Write([]byte(pair.inDir))
			h.Write(nul)
			h.Write(norm)
			h.Write(nul)
			sortedRepoFiles = append(sortedRepoFiles, pair.inRepo)
		}
		return hex.EncodeToString(h.Sum(nil)), len(pairs), sortedRepoFiles, nil
	default:
		return "", 0, nil, fmt.Errorf("unsupported seal kind %q", kind)
	}
}

func verifyPassSeals(repoRoot string) passSealVerifyResult {
	res := passSealVerifyResult{
		ValidSeals: make(map[string]passSealEntry),
	}
	sealsDir := filepath.Join(repoRoot, "docs", "invariants", "seals")
	entries, err := os.ReadDir(sealsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return res
		}
		res.Errors = append(res.Errors, passSealVerifyError{
			Code:    "IO_ERROR",
			Message: fmt.Sprintf("read %s: %v", sealsDir, err),
		})
		return res
	}

	var shardNames []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			shardNames = append(shardNames, entry.Name())
		}
	}
	sort.Strings(shardNames)
	res.ShardCount = len(shardNames)

	addErr := func(code, target, shard, msg string) {
		res.Errors = append(res.Errors, passSealVerifyError{
			Code:    code,
			Target:  target,
			Shard:   shard,
			Message: msg,
		})
	}

	type loadedEntry struct {
		shard  string
		target string
		entry  passSealEntry
	}
	seenTargets := make(map[string]string)
	var loaded []loadedEntry

	for _, shardName := range shardNames {
		raw, err := os.ReadFile(filepath.Join(sealsDir, shardName))
		if err != nil {
			addErr("IO_ERROR", "", shardName, err.Error())
			continue
		}
		var shard passSealShardFile
		if err := json.Unmarshal(raw, &shard); err != nil {
			addErr("INVALID_SCHEMA", "", shardName, fmt.Sprintf("invalid JSON: %v", err))
			continue
		}
		if shard.SchemaVersion != passSealSchemaVersion {
			addErr("INVALID_SCHEMA", "", shardName, fmt.Sprintf("schema_version must be %d, got %d", passSealSchemaVersion, shard.SchemaVersion))
			continue
		}
		if len(shard.Seals) == 0 {
			addErr("INVALID_SCHEMA", "", shardName, "seals must be a non-empty JSON object")
			continue
		}
		keys := make([]string, 0, len(shard.Seals))
		for k := range shard.Seals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rawTarget := range keys {
			normTarget, err := normalizePassSealRelPath(rawTarget)
			if err != nil {
				addErr("INVALID_SCHEMA", rawTarget, shardName, err.Error())
				continue
			}
			if normTarget != rawTarget {
				addErr("INVALID_SCHEMA", rawTarget, shardName, fmt.Sprintf("target key must be normalized POSIX path %q", normTarget))
				continue
			}
			if prevShard, dup := seenTargets[normTarget]; dup {
				addErr("DUPLICATE_TARGET", normTarget, shardName, fmt.Sprintf("duplicate seal target already defined in %s", prevShard))
				continue
			}
			seenTargets[normTarget] = shardName
			loaded = append(loaded, loadedEntry{
				shard:  shardName,
				target: normTarget,
				entry:  shard.Seals[rawTarget],
			})
		}
	}
	res.SealCount = len(loaded)

	overlapped := make(map[string]bool)
	sortedTargets := make([]string, 0, len(seenTargets))
	for target := range seenTargets {
		sortedTargets = append(sortedTargets, target)
	}
	sort.Strings(sortedTargets)
	for i := 0; i < len(sortedTargets); i++ {
		for j := i + 1; j < len(sortedTargets); j++ {
			if passSealTargetsOverlap(sortedTargets[i], sortedTargets[j]) {
				overlapped[sortedTargets[i]] = true
				overlapped[sortedTargets[j]] = true
				addErr("OVERLAPPING_SEALS", sortedTargets[j], seenTargets[sortedTargets[j]],
					fmt.Sprintf("overlapping seal targets: %q (%s) and %q (%s)",
						sortedTargets[i], seenTargets[sortedTargets[i]], sortedTargets[j], seenTargets[sortedTargets[j]]))
			}
		}
	}

	for _, item := range loaded {
		entryOK := !overlapped[item.target]
		e := item.entry
		if e.Kind != "dir" && e.Kind != "file" {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("kind must be 'dir' or 'file', got %q", e.Kind))
			continue
		}
		wantShard, _ := expectedPassSealShardName(item.target, e.Kind)
		if item.shard != wantShard {
			entryOK = false
			addErr("SHARD_MISMATCH", item.target, item.shard,
				fmt.Sprintf("target %q (%s) must live in shard %q, found in %q", item.target, e.Kind, wantShard, item.shard))
		}
		if rErr := validateReasonText(e.Reason, 8); rErr != "" {
			entryOK = false
			addErr("INVALID_REASON", item.target, item.shard, rErr)
		}
		if !rePassSealSHA256.MatchString(e.ProdSHA256) {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("prod_sha256 must be 64 lowercase hex chars, got %q", e.ProdSHA256))
			continue
		}
		if e.FileCount <= 0 || (e.Kind == "file" && e.FileCount != 1) {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("invalid file_count %d for kind %q", e.FileCount, e.Kind))
			continue
		}

		_, fi, _, pathErr := validatePassSealTargetOnDisk(repoRoot, item.target)
		if pathErr != nil {
			if pe, ok := pathErr.(*passSealPathError); ok {
				addErr(pe.Code, item.target, item.shard, pe.Message)
			} else {
				addErr("INVALID_TARGET", item.target, item.shard, pathErr.Error())
			}
			continue
		}
		if e.Kind == "dir" && !fi.IsDir() {
			addErr("KIND_MISMATCH", item.target, item.shard, fmt.Sprintf("sealed target %q declared as dir but is not a directory", item.target))
			continue
		}
		if e.Kind == "file" && fi.IsDir() {
			addErr("KIND_MISMATCH", item.target, item.shard, fmt.Sprintf("sealed target %q declared as file but is a directory", item.target))
			continue
		}

		actualSHA, actualCount, prodFiles, err := computePassSealTargetFingerprint(repoRoot, item.target, e.Kind)
		if err != nil {
			if pe, ok := err.(*passSealPathError); ok {
				addErr(pe.Code, item.target, item.shard, pe.Message)
			} else {
				addErr("NON_PROD_TARGET", item.target, item.shard, err.Error())
			}
			continue
		}

		var anchorHits []string
		for _, relPosix := range prodFiles {
			raw, readErr := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(relPosix)))
			if readErr != nil {
				continue
			}
			if m := rePassSealInvariantAnchor.Find(raw); m != nil {
				anchorHits = append(anchorHits, fmt.Sprintf("%s: %s", relPosix, string(m)))
			}
		}
		if len(anchorHits) > 0 {
			entryOK = false
			addErr("MUTUAL_EXCLUSION", item.target, item.shard,
				fmt.Sprintf("pass 铅封与 INVARIANT(§X.Y) 互斥，请移除铅封或清除锚点: %s", strings.Join(anchorHits, ", ")))
		}

		if actualSHA != e.ProdSHA256 || actualCount != e.FileCount {
			addErr("STALE_SEAL", item.target, item.shard,
				fmt.Sprintf("%s (target=%s, recorded=%s[%d], actual=%s[%d])",
					stalePassSealGuidance, item.target, e.ProdSHA256[:12], e.FileCount, actualSHA[:12], actualCount))
			continue
		}

		if entryOK {
			e.Shard = item.shard
			res.ValidSeals[item.target] = e
		}
	}

	return res
}

func isCoveredByVerifiedPassSeal(relSlash string, validSeals map[string]passSealEntry) bool {
	if len(validSeals) == 0 {
		return false
	}
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	if entry, ok := validSeals[relSlash]; ok && entry.Kind == "file" {
		return true
	}
	for target, entry := range validSeals {
		if entry.Kind == "dir" && strings.HasPrefix(relSlash, target+"/") {
			return true
		}
	}
	return false
}

func TestInvariantPassSealsGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	res := verifyPassSeals(repoRoot)
	for _, e := range res.Errors {
		t.Errorf("pass seal violation [%s] %s (%s): %s", e.Code, e.Shard, e.Target, e.Message)
	}
	if relRoot := filepath.Join("..", ".."); len(verifyPassSeals(relRoot).Errors) != 0 {
		t.Errorf("pass seal verification via relative repoRoot %q failed unexpectedly", relRoot)
	}
	t.Logf("TestInvariantPassSealsGate: verified %d pass seal(s) across %d shard(s) (%d errors)",
		res.SealCount, res.ShardCount, len(res.Errors))
}

func TestInvariantPassSealsGateSelfTest(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	cliPath := filepath.Join(repoRoot, "scripts", "manage-invariant-seals.py")
	if _, err := os.Stat(cliPath); err != nil {
		t.Fatalf("missing %s: %v", cliPath, err)
	}

	writeTmp := func(root, rel string, data []byte) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	runCLI := func(tmpRoot string, args ...string) ([]byte, error) {
		fullArgs := append([]string{cliPath}, args...)
		fullArgs = append(fullArgs, "--repo-root", tmpRoot)
		cmd := exec.Command("python3", fullArgs...)
		return cmd.CombinedOutput()
	}

	tmp := t.TempDir()
	writeTmp(tmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(tmp, "cmd/sample/main.go", []byte("package main\r\nfunc main() {}\r\n"))
	writeTmp(tmp, "cmd/sample/util.go", []byte("package main\n// Table foo has no index\nfunc util() int { return 1 }\n"))
	writeTmp(tmp, "internal/solo/pure.go", []byte("package solo\nconst V = 1\n"))

	// 1. Seal dir + file via Python CLI and verify Go computes 100% byte-identical prod_sha256.
	if out, err := runCLI(tmp, "seal", "cmd/sample", "--reason", "纯离线工具目录，零跨层运行时隐藏假设"); err != nil {
		t.Fatalf("python seal dir failed: %v\n%s", err, string(out))
	}
	if out, err := runCLI(tmp, "seal", "internal/solo/pure.go", "--reason", "单文件纯常量模块，无跨层隐藏假设"); err != nil {
		t.Fatalf("python seal file failed: %v\n%s", err, string(out))
	}

	res := verifyPassSeals(tmp)
	if len(res.Errors) != 0 || res.SealCount != 2 || len(res.ValidSeals) != 2 {
		t.Fatalf("expected 2 valid seals matching Python CLI sha256, got count=%d valid=%d errs=%+v",
			res.SealCount, len(res.ValidSeals), res.Errors)
	}

	// Verify pass seals NEVER exempt unanchored high-risk comments (closing the re-seal laundering loophole),
	// while an injected INVARIANT(§2.8) is still rejected under mutual exclusion.
	validSecs := map[string]bool{"2.8": true}
	if !isCoveredByVerifiedPassSeal("cmd/sample/util.go", res.ValidSeals) {
		t.Fatal("expected cmd/sample/util.go to be covered by verified dir seal cmd/sample")
	}
	utilRaw, _ := os.ReadFile(filepath.Join(tmp, "cmd/sample/util.go"))
	if _, errs := validateSourceCommentAnchorsWithOptions("cmd/sample/util.go", utilRaw, validSecs, true); len(errs) == 0 ||
		!strings.Contains(errs[0], "high-risk cross-module comment") {
		t.Fatalf("expected pass-sealed file with unanchored high-risk comment to STILL be caught (never exempted), got %v", errs)
	}
	if _, errs := validateSourceCommentAnchorsWithOptions("cmd/sample/util.go",
		[]byte("package main\n// INVARIANT(§2.8)\nfunc util() {}\n"), validSecs, true); len(errs) == 0 {
		t.Fatal("expected pass-sealed file containing INVARIANT(§2.8) to be rejected")
	}

	// 2. Adding / modifying test files and LF/CRLF flip must NOT break seal.
	writeTmp(tmp, "cmd/sample/main.go", []byte("package main\nfunc main() {}\n"))
	writeTmp(tmp, "cmd/sample/extra_test.go", []byte("package main\n"))
	writeTmp(tmp, "cmd/sample/unit.test.cjs", []byte("// test\n"))
	writeTmp(tmp, "cmd/sample/test_helper.py", []byte("# test\n"))
	writeTmp(tmp, "cmd/sample/conftest.py", []byte("# test\n"))
	writeTmp(tmp, "cmd/sample/helper_test.cpp", []byte("// test\n"))
	writeTmp(tmp, "cmd/sample/src/testEink/Bar.kt", []byte("// test\n"))
	if resAfterTests := verifyPassSeals(tmp); len(resAfterTests.Errors) != 0 {
		t.Fatalf("adding tests or normalizing CRLF/LF must not break seal, got %+v", resAfterTests.Errors)
	}

	// 3. Modifying 1 byte of production code MUST fail with STALE_SEAL and exact Chinese guidance.
	writeTmp(tmp, "internal/solo/pure.go", []byte("package solo\nconst V = 2\n"))
	resBroken := verifyPassSeals(tmp)
	if len(resBroken.Errors) != 1 || resBroken.Errors[0].Code != "STALE_SEAL" ||
		!strings.Contains(resBroken.Errors[0].Message, stalePassSealGuidance) {
		t.Fatalf("expected single STALE_SEAL with Chinese guidance, got %+v", resBroken.Errors)
	}
	if isCoveredByVerifiedPassSeal("internal/solo/pure.go", resBroken.ValidSeals) {
		t.Fatal("broken seal must NOT remain in ValidSeals")
	}

	// 4. Injecting INVARIANT(§2.9) into sealed dir must trigger MUTUAL_EXCLUSION.
	writeTmp(tmp, "cmd/sample/util.go", []byte("package main\n// INVARIANT(§2.9)\nfunc util() int { return 1 }\n"))
	resMutual := verifyPassSeals(tmp)
	foundMutual := false
	for _, e := range resMutual.Errors {
		if e.Code == "MUTUAL_EXCLUSION" && e.Target == "cmd/sample" {
			foundMutual = true
		}
	}
	if !foundMutual {
		t.Fatalf("expected MUTUAL_EXCLUSION for cmd/sample, got %+v", resMutual.Errors)
	}

	// 5. Canonical Golden SHA-256 Vectors (identical across Python, Go, and Node).
	goldenTmp := t.TempDir()
	writeTmp(goldenTmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(goldenTmp, "a.go", []byte("package p\r\nfunc F() {}\r\n"))
	writeTmp(goldenTmp, "pkg/a.go", []byte("package p\r\n"))
	writeTmp(goldenTmp, "pkg/a_test.go", []byte("ignored"))
	writeTmp(goldenTmp, "pkg/sub/b.ts", []byte("export const x = 1\n"))
	writeTmp(goldenTmp, "pkg/sub/b.spec.tsx", []byte("ignored"))
	writeTmp(goldenTmp, "pkg/src/testEink/Foo.kt", []byte("ignored"))
	writeTmp(goldenTmp, "pkg/scripts/helpers/harness.cjs", []byte("ignored"))
	if passSealIsProdFileRel("scripts/helpers/gate_test_fixtures.py") || passSealIsProdFileRel("scripts/helpers/invariants-gate-harness.cjs") {
		t.Fatal("scripts/helpers/* must be classified as excluded test helpers, not production files")
	}

	gotFileSHA, gotFileCnt, _, err := computePassSealTargetFingerprint(goldenTmp, "a.go", "file")
	if err != nil {
		t.Fatalf("golden file vector failed: %v", err)
	}
	const wantFileSHA = "703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1"
	if gotFileSHA != wantFileSHA || gotFileCnt != 1 {
		t.Fatalf("golden file vector mismatch: got %s[%d], want %s[1]", gotFileSHA, gotFileCnt, wantFileSHA)
	}

	gotDirSHA, gotDirCnt, _, err := computePassSealTargetFingerprint(goldenTmp, "pkg", "dir")
	if err != nil {
		t.Fatalf("golden dir vector failed: %v", err)
	}
	const wantDirSHA = "9b37783cdcd15fd2302bc89dd9c96db2a8e8b5b7ae981d5a2653250b080ae886"
	if gotDirSHA != wantDirSHA || gotDirCnt != 2 {
		t.Fatalf("golden dir vector mismatch: got %s[%d], want %s[2]", gotDirSHA, gotDirCnt, wantDirSHA)
	}

	// 6. Path traversal, absolute path, symlink target, and symlink inside sealed directory MUST fail closed.
	for _, badPath := range []string{"../escape.go", "pkg/../pkg/a.go", "/etc/passwd", `\windows\path.go`} {
		if _, err := normalizePassSealRelPath(badPath); err == nil {
			t.Fatalf("expected normalizePassSealRelPath(%q) to fail", badPath)
		}
	}

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.go")
	if err := os.WriteFile(outsideFile, []byte("package outside\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	symTmp := t.TempDir()
	writeTmp(symTmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(symTmp, "pkg/real.go", []byte("package pkg\n"))

	targetSym := filepath.Join(symTmp, "pkg", "link.go")
	if err := os.Symlink(outsideFile, targetSym); err != nil {
		t.Fatalf("symlink target: %v", err)
	}
	writeTmp(symTmp, "docs/invariants/seals/pkg.json", []byte(fmt.Sprintf(`{
  "schema_version": 1,
  "seals": {
    "pkg/link.go": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "符号链接目标越界伪造测试样本"
    }
  }
}
`, wantFileSHA)))
	resSymTarget := verifyPassSeals(symTmp)
	if len(resSymTarget.Errors) == 0 || resSymTarget.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink target, got %+v", resSymTarget.Errors)
	}
	_ = os.Remove(targetSym)
	_ = os.Remove(filepath.Join(symTmp, "docs", "invariants", "seals", "pkg.json"))

	// Symlink inside sealed directory (file symlink + dir symlink).
	if out, err := runCLI(symTmp, "seal", "pkg", "--reason", "目录内符号链接拦截测试样本"); err != nil {
		t.Fatalf("seal pkg: %v\n%s", err, string(out))
	}
	innerFileSym := filepath.Join(symTmp, "pkg", "inner_link.go")
	if err := os.Symlink(filepath.Join(symTmp, "pkg", "real.go"), innerFileSym); err != nil {
		t.Fatalf("symlink inner file: %v", err)
	}
	resInnerFile := verifyPassSeals(symTmp)
	if len(resInnerFile.Errors) == 0 || resInnerFile.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink file inside dir, got %+v", resInnerFile.Errors)
	}
	_ = os.Remove(innerFileSym)

	innerDirSym := filepath.Join(symTmp, "pkg", "sub_link")
	if err := os.Symlink(outsideDir, innerDirSym); err != nil {
		t.Fatalf("symlink inner dir: %v", err)
	}
	resInnerDir := verifyPassSeals(symTmp)
	if len(resInnerDir.Errors) == 0 || resInnerDir.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink dir inside dir, got %+v", resInnerDir.Errors)
	}
	_ = os.Remove(innerDirSym)

	// Forged shard with ../ and absolute path must be rejected in verifyPassSeals.
	writeTmp(symTmp, "docs/invariants/seals/forged.json", []byte(fmt.Sprintf(`{
  "schema_version": 1,
  "seals": {
    "../outside.go": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "路径穿越伪造铅封测试样本"
    },
    "/etc/passwd": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "绝对路径伪造铅封测试样本"
    }
  }
}
`, wantFileSHA, wantFileSHA)))
	resForged := verifyPassSeals(symTmp)
	schemaErrs := 0
	for _, e := range resForged.Errors {
		if e.Code == "INVALID_SCHEMA" {
			schemaErrs++
		}
	}
	if schemaErrs < 2 {
		t.Fatalf("expected >= 2 INVALID_SCHEMA errors for traversal/abs forged targets, got %+v", resForged.Errors)
	}
}

func reconcileSaltLedger(observations map[string]*saltFieldObservation, ledger saltLedgerFile) []string {
	var errs []string
	if ledger.SchemaVersion != 1 {
		errs = append(errs, fmt.Sprintf("salt-ledger.json schema_version must be 1, got %d", ledger.SchemaVersion))
	}

	flagged := make(map[string]*saltFieldObservation)
	for fk, obs := range observations {
		if obs.HashOrVersionSink || obs.SQLUniqueAnchor {
			flagged[fk] = obs
		}
	}

	validIndicatorNames := map[string]bool{
		"hash_or_version_sink": true,
		"sql_unique_anchor":    true,
		"cross_package_fanout": true,
	}

	seenRed := make(map[string]bool)
	seenExempt := make(map[string]bool)

	for i, entry := range ledger.RedSalts {
		fk := strings.TrimSpace(entry.Field)
		if fk == "" {
			errs = append(errs, fmt.Sprintf("red_salts[%d]: field must be non-empty", i))
			continue
		}
		if seenRed[fk] {
			errs = append(errs, fmt.Sprintf("red_salts: duplicate field %q", fk))
			continue
		}
		seenRed[fk] = true

		obs, isFlagged := flagged[fk]
		if !isFlagged {
			errs = append(errs, fmt.Sprintf("red_salts: stale/dangling entry %q no longer triggers hash_or_version_sink or sql_unique_anchor; remove it from docs/invariants/salt-ledger.json", fk))
			continue
		}
		if strings.TrimSpace(entry.DBColumn) == "" {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: db_column must be non-empty", fk))
		} else if obs.Table != "" && obs.Column != "" {
			wantCol := obs.Table + "." + obs.Column
			if entry.DBColumn != wantCol {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: db_column=%q mismatches schema column %q", fk, entry.DBColumn, wantCol))
			}
		}
		if len(entry.Indicators) == 0 {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: indicators must be non-empty", fk))
		} else {
			claimed := make(map[string]bool, len(entry.Indicators))
			for _, ind := range entry.Indicators {
				if !validIndicatorNames[ind] {
					errs = append(errs, fmt.Sprintf("red_salts[%s]: unknown indicator %q", fk, ind))
					continue
				}
				if claimed[ind] {
					errs = append(errs, fmt.Sprintf("red_salts[%s]: duplicate indicator %q", fk, ind))
					continue
				}
				claimed[ind] = true
			}
			if obs.HashOrVersionSink && !claimed["hash_or_version_sink"] {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: missing scanned indicator hash_or_version_sink (sinks=%v)", fk, obs.Sinks))
			}
			if obs.SQLUniqueAnchor && !claimed["sql_unique_anchor"] {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: missing scanned indicator sql_unique_anchor (%s.%s)", fk, obs.Table, obs.Column))
			}
			if claimed["sql_unique_anchor"] && !obs.SQLUniqueAnchor {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator sql_unique_anchor not backed by PRIMARY KEY / UNIQUE", fk))
			}
			if claimed["hash_or_version_sink"] && !obs.HashOrVersionSink {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator hash_or_version_sink not detected by AST scan", fk))
			}
			if claimed["cross_package_fanout"] && obs.CrossPackageFanout == 0 {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator cross_package_fanout with 0 external packages", fk))
			}
		}
		if obs.HashOrVersionSink {
			nonEmptySinks := 0
			for _, s := range entry.Sinks {
				if strings.TrimSpace(s) != "" {
					nonEmptySinks++
				}
			}
			if nonEmptySinks == 0 {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: sinks must be non-empty when hash_or_version_sink is true (detected: %v)", fk, obs.Sinks))
			}
		}
		if rErr := validateReasonText(entry.MutationRule, 12); rErr != "" {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: invalid mutation_rule: %s", fk, rErr))
		}
	}

	for i, ex := range ledger.Exemptions {
		fk := strings.TrimSpace(ex.Field)
		if fk == "" {
			errs = append(errs, fmt.Sprintf("exemptions[%d]: field must be non-empty", i))
			continue
		}
		if seenExempt[fk] {
			errs = append(errs, fmt.Sprintf("exemptions: duplicate field %q", fk))
			continue
		}
		if seenRed[fk] {
			errs = append(errs, fmt.Sprintf("salt-ledger.json: field %q cannot appear in both red_salts and exemptions", fk))
			continue
		}
		seenExempt[fk] = true

		if _, isFlagged := flagged[fk]; !isFlagged {
			errs = append(errs, fmt.Sprintf("exemptions: stale/dangling entry %q no longer triggers hash_or_version_sink or sql_unique_anchor; remove it from docs/invariants/salt-ledger.json", fk))
			continue
		}
		if rErr := validateReasonText(ex.ExemptReason, 12); rErr != "" {
			errs = append(errs, fmt.Sprintf("exemptions[%s]: invalid exempt_reason: %s", fk, rErr))
		}
	}

	var missing []string
	for fk := range flagged {
		if !seenRed[fk] && !seenExempt[fk] {
			missing = append(missing, fk)
		}
	}
	sort.Strings(missing)
	for _, fk := range missing {
		obs := flagged[fk]
		var inds []string
		if obs.HashOrVersionSink {
			inds = append(inds, "hash_or_version_sink")
		}
		if obs.SQLUniqueAnchor {
			inds = append(inds, "sql_unique_anchor")
		}
		colDesc := obs.Table + "." + obs.Column
		if obs.Column == "" {
			colDesc = obs.Table + ".<computed>"
		}
		errs = append(errs, fmt.Sprintf(
			"unregistered salt field %s (db_column=%s, indicators=%v, sinks=%v, fanout=%d %v): register in docs/invariants/salt-ledger.json red_salts or exemptions",
			fk, colDesc, inds, obs.Sinks, obs.CrossPackageFanout, obs.FanoutPackages))
	}

	return errs
}

func collectRepoSaltScanInput(t *testing.T, repoRoot string) saltScanInput {
	t.Helper()
	readVF := func(rel, pkg string) saltVirtualFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return saltVirtualFile{RelPath: rel, PkgPath: pkg, Src: raw}
	}

	var in saltScanInput
	for _, ddlRel := range []string{
		"internal/database/schema.go",
		"internal/database/migrations.go",
		"internal/database/migrations_v41_kobo.go",
	} {
		in.DDLFiles = append(in.DDLFiles, readVF(ddlRel, "internal/database"))
	}

	dbEntries, err := os.ReadDir(filepath.Join(repoRoot, "internal", "database"))
	if err != nil {
		t.Fatalf("readdir internal/database: %v", err)
	}
	for _, e := range dbEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		rel := "internal/database/" + e.Name()
		in.DatabaseModelFiles = append(in.DatabaseModelFiles, readVF(rel, "internal/database"))
	}

	for _, rootDir := range []string{"cmd", "internal", "mobile"} {
		absRoot := filepath.Join(repoRoot, rootDir)
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			pkgPath := filepath.ToSlash(filepath.Dir(rel))
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			in.CodeFiles = append(in.CodeFiles, saltVirtualFile{
				RelPath: relSlash,
				PkgPath: pkgPath,
				Src:     raw,
			})
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}
	return in
}

func TestInvariantDatabaseFieldSaltLedgerGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	scanInput := collectRepoSaltScanInput(t, repoRoot)
	observations, err := scanDatabaseFieldSalts(scanInput)
	if err != nil {
		t.Fatalf("scanDatabaseFieldSalts: %v", err)
	}

	ledgerPath := filepath.Join(repoRoot, "docs", "invariants", "salt-ledger.json")
	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read %s: %v", ledgerPath, err)
	}
	var ledger saltLedgerFile
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatalf("parse %s: %v", ledgerPath, err)
	}

	errs := reconcileSaltLedger(observations, ledger)
	if len(errs) > 0 {
		t.Fatalf("database field salt ledger gate failed with %d violation(s):\n- %s",
			len(errs), strings.Join(errs, "\n- "))
	}

	flaggedCount := 0
	maxFanout := 0
	maxFanoutField := ""
	for fk, obs := range observations {
		if obs.HashOrVersionSink || obs.SQLUniqueAnchor {
			flaggedCount++
		}
		if obs.CrossPackageFanout > maxFanout {
			maxFanout = obs.CrossPackageFanout
			maxFanoutField = fk
		}
	}
	t.Logf("TestInvariantDatabaseFieldSaltLedgerGate: scanned %d persisted fields, flagged=%d, red_salts=%d, exemptions=%d, max_fanout=%s(%d pkgs)",
		len(observations), flaggedCount, len(ledger.RedSalts), len(ledger.Exemptions), maxFanoutField, maxFanout)
}

func TestInvariantDatabaseFieldSaltLedgerGateSelfTest(t *testing.T) {
	ddlSrc := []byte(`package database
const schema = ` + "`" + `
CREATE TABLE books (
  id TEXT PRIMARY KEY,
  short_id TEXT NOT NULL DEFAULT '',
  library_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  size INTEGER NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  UNIQUE(library_id, file_id)
);
CREATE UNIQUE INDEX idx_books_short_id ON books(short_id) WHERE short_id <> '';
` + "`" + `
`)
	modelSrc := []byte(`package database
type Book struct {
	ID        string
	ShortID   string
	LibraryID string
	FileID    string
	Size      int64
	Note      string
}
`)

	baseInput := func(extraCode saltVirtualFile) saltScanInput {
		files := []saltVirtualFile{
			{RelPath: "internal/database/models.go", PkgPath: "internal/database", Src: modelSrc},
		}
		if len(extraCode.Src) > 0 {
			files = append(files, extraCode)
		}
		return saltScanInput{
			DDLFiles:           []saltVirtualFile{{RelPath: "internal/database/schema.go", PkgPath: "internal/database", Src: ddlSrc}},
			DatabaseModelFiles: []saltVirtualFile{{RelPath: "internal/database/models.go", PkgPath: "internal/database", Src: modelSrc}},
			CodeFiles:          files,
		}
	}

	baseRedSalts := []saltLedgerEntry{
		{Field: "Book.ID", DBColumn: "books.id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "books 表主键，所有外键与派生缓存主键均强依赖原值不变。"},
		{Field: "Book.ShortID", DBColumn: "books.short_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "对外公开 13 位 TSID 部分唯一索引键，生成后严禁改写。"},
		{Field: "Book.LibraryID", DBColumn: "books.library_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "与 file_id 组成业务唯一键，变更需迁移书库与联合映射。"},
		{Field: "Book.FileID", DBColumn: "books.file_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "与 library_id 组成业务唯一键，严禁改写路径/CID 编码规则。"},
	}

	// Case A1: Direct sha256.Sum256 on Book.Size without ledger registration -> MUST block.
	t.Run("caseA_direct_and_2hop_sha256_on_unregistered_Book_Size_blocked", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "direct_arg",
				src: `package demo
import (
	"crypto/sha256"
	"strconv"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func hashBook(b database.Book) [32]byte {
	return sha256.Sum256([]byte(strconv.FormatInt(b.Size, 10)))
}
`,
			},
			{
				name: "two_hop_local_vars",
				src: `package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	sz := b.Size
	key := fmt.Sprintf("%d", sz)
	return sha256.Sum256([]byte(key))
}
`,
			},
		} {
			obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
				RelPath: "internal/demo/hash.go",
				PkgPath: "internal/demo",
				Src:     []byte(tc.src),
			}))
			if err != nil {
				t.Fatalf("%s: scan failed: %v", tc.name, err)
			}
			if !obs["Book.Size"].HashOrVersionSink || obs["Book.Size"].CrossPackageFanout != 1 {
				t.Fatalf("%s: expected Book.Size hash_or_version_sink=true & fanout=1, got %+v", tc.name, obs["Book.Size"])
			}
			errs := reconcileSaltLedger(obs, saltLedgerFile{SchemaVersion: 1, RedSalts: baseRedSalts})
			if len(errs) != 1 || !strings.Contains(errs[0], "unregistered salt field Book.Size") {
				t.Fatalf("%s: expected unregistered Book.Size violation, got %v", tc.name, errs)
			}
		}
	})

	// Case B: Registering Book.Size in red_salts OR valid exemptions -> MUST pass.
	t.Run("caseB_registered_red_salt_or_valid_exemption_passes", func(t *testing.T) {
		obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
			RelPath: "internal/demo/hash.go",
			PkgPath: "internal/demo",
			Src: []byte(`package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	sz := b.Size
	key := fmt.Sprintf("%d", sz)
	return sha256.Sum256([]byte(key))
}
`),
		}))
		if err != nil {
			t.Fatalf("scan failed: %v", err)
		}

		withRed := append(append([]saltLedgerEntry(nil), baseRedSalts...), saltLedgerEntry{
			Field:        "Book.Size",
			DBColumn:     "books.size",
			Indicators:   []string{"hash_or_version_sink"},
			Sinks:        []string{"crypto/sha256.Sum256"},
			MutationRule: "参与摘要计算的文件字节数，严禁截断或改写单位，变更须同步迁移下游缓存。",
		})
		if errs := reconcileSaltLedger(obs, saltLedgerFile{SchemaVersion: 1, RedSalts: withRed}); len(errs) != 0 {
			t.Fatalf("expected 0 errors with red_salts registration, got %v", errs)
		}

		withExempt := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts:      baseRedSalts,
			Exemptions: []saltExemption{
				{Field: "Book.Size", ExemptReason: "仅用于临时内存统计去重，不落盘且不构成任何持久化缓存键。"},
			},
		}
		if errs := reconcileSaltLedger(obs, withExempt); len(errs) != 0 {
			t.Fatalf("expected 0 errors with valid exemption, got %v", errs)
		}
	})

	// Case C: Perfunctory exemption ("ok") and dangling/stale ledger entry -> MUST block.
	t.Run("caseC_perfunctory_exemption_and_dangling_entry_blocked", func(t *testing.T) {
		obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
			RelPath: "internal/demo/hash.go",
			PkgPath: "internal/demo",
			Src: []byte(`package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	return sha256.Sum256([]byte(fmt.Sprintf("%d", b.Size)))
}
`),
		}))
		if err != nil {
			t.Fatalf("scan failed: %v", err)
		}

		badExempt := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts:      baseRedSalts,
			Exemptions: []saltExemption{
				{Field: "Book.Size", ExemptReason: "ok"},
			},
		}
		errs := reconcileSaltLedger(obs, badExempt)
		if len(errs) != 1 || !strings.Contains(errs[0], "invalid exempt_reason") {
			t.Fatalf("expected invalid exempt_reason violation, got %v", errs)
		}

		// Dangling old entry Book.Note that is neither unique nor hash sink -> MUST block.
		dangling := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts: append(append([]saltLedgerEntry(nil), baseRedSalts...),
				saltLedgerEntry{
					Field:        "Book.Size",
					DBColumn:     "books.size",
					Indicators:   []string{"hash_or_version_sink"},
					Sinks:        []string{"crypto/sha256.Sum256"},
					MutationRule: "参与摘要计算的文件字节数，严禁截断或改写单位，变更须同步迁移下游缓存。",
				},
				saltLedgerEntry{
					Field:        "Book.Note",
					DBColumn:     "books.note",
					Indicators:   []string{"hash_or_version_sink"},
					Sinks:        []string{"deleted.Sink"},
					MutationRule: "已消亡的旧摘要盐值项，用于验证门禁能捕获悬空登记条目。",
				},
			),
		}
		errsDangling := reconcileSaltLedger(obs, dangling)
		if len(errsDangling) != 1 || !strings.Contains(errsDangling[0], "stale/dangling entry \"Book.Note\"") {
			t.Fatalf("expected dangling Book.Note violation, got %v", errsDangling)
		}
	})
}

var (
	rePragmaCacheSizeSet = regexp.MustCompile(`(?i)\bPRAGMA\s+(?:[a-z_]+\.)?cache_size\s*=\s*([^\s;,'")]+)`)
	reURICacheSizeSet    = regexp.MustCompile(`(?i)_pragma=cache_size\(([^)]+)\)`)
)

func scanPooledCacheSizeViolations(
	fset *token.FileSet,
	relPath string,
	fileAST *ast.File,
	allowFuncs map[string]bool,
) []string {
	var violations []string
	const maxDefaultCacheKB = 16384

	checkStringLiteral := func(funcName string, pos token.Pos, text string) {
		if allowFuncs[funcName] {
			return
		}
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "cache_size") {
			return
		}
		line := fset.Position(pos).Line
		checkArg := func(rawArg string, kind string) {
			arg := strings.TrimSpace(rawArg)
			if arg == "" {
				return
			}
			// Dynamic format verb (e.g. %d/%v) or non-numeric expression outside allowlist.
			if strings.Contains(arg, "%") {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): dynamic %s outside allowlisted ephemeral heavy-task paths: %q",
					relPath, line, funcName, kind, arg,
				))
				return
			}
			val, err := strconv.Atoi(arg)
			if err != nil {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): non-literal %s outside allowlisted ephemeral heavy-task paths: %q",
					relPath, line, funcName, kind, arg,
				))
				return
			}
			absVal := val
			if absVal < 0 {
				absVal = -absVal
			}
			if absVal > maxDefaultCacheKB {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): %s=%d exceeds resident pool ceiling %d KiB outside allowlisted ephemeral heavy-task paths (§2.5)",
					relPath, line, funcName, kind, val, maxDefaultCacheKB,
				))
			}
		}

		for _, m := range rePragmaCacheSizeSet.FindAllStringSubmatch(text, -1) {
			checkArg(m[1], "PRAGMA cache_size")
		}
		for _, m := range reURICacheSizeSet.FindAllStringSubmatch(text, -1) {
			checkArg(m[1], "_pragma=cache_size")
		}
		// Catch string concatenation like "PRAGMA cache_size = " + var where no value follows '=' inside the literal.
		trimmed := strings.TrimSpace(lower)
		if strings.HasSuffix(trimmed, "cache_size =") || strings.HasSuffix(trimmed, "cache_size=") ||
			strings.HasSuffix(trimmed, "_pragma=cache_size(") {
			violations = append(violations, fmt.Sprintf(
				"%s:%d (%s): concatenated dynamic PRAGMA cache_size outside allowlisted ephemeral heavy-task paths (§2.5)",
				relPath, line, funcName,
			))
		}
	}

	inspectNode := func(funcName string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if val, err := strconv.Unquote(lit.Value); err == nil {
					checkStringLiteral(funcName, lit.Pos(), val)
				}
			}
			return true
		})
	}

	for _, decl := range fileAST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				inspectNode(d.Name.Name, d.Body)
			}
		case *ast.GenDecl:
			inspectNode("<package>", d)
		}
	}
	return violations
}

func TestInvariantNoLargePooledSQLiteCacheSizeGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// Only isolated ephemeral heavy-task connections (physically destroyed via
	// PRAGMA shrink_memory + Close + debug.FreeOSMemory on exit) may set
	// PRAGMA cache_size above the resident 16 MiB pool ceiling.
	// Allowlist entries match by (package directory, filename prefix) so same-package
	// structural splits (e.g. archive_index.go -> archive_*.go) remain strictly guarded.
	type heavyCacheAllowRule struct {
		pkgDir     string
		filePrefix string
		funcs      map[string]bool
	}
	allowedHeavyCacheRules := []heavyCacheAllowRule{
		{
			pkgDir:     "internal/database",
			filePrefix: "heavy_conn",
			funcs: map[string]bool{
				"withHeavyTaskConn": true,
				"withHeavyTaskDB":   true,
			},
		},
		{
			pkgDir:     "internal/bangumi",
			filePrefix: "archive_",
			funcs: map[string]bool{
				"ImportFromZipFileWithDigest": true,
				"buildFTSCompanionFile":       true,
			},
		},
		{
			pkgDir:     "internal/extmeta",
			filePrefix: "index",
			funcs: map[string]bool{
				"BuildSidecarIndex": true,
			},
		},
	}
	allowFuncsForRelPath := func(relSlash string) map[string]bool {
		dir := filepath.ToSlash(filepath.Dir(relSlash))
		base := filepath.Base(filepath.FromSlash(relSlash))
		var merged map[string]bool
		for _, rule := range allowedHeavyCacheRules {
			if dir != rule.pkgDir {
				continue
			}
			if rule.filePrefix != "" && !strings.HasPrefix(base, rule.filePrefix) {
				continue
			}
			if merged == nil {
				merged = make(map[string]bool, len(rule.funcs))
			}
			for fn := range rule.funcs {
				merged[fn] = true
			}
		}
		return merged
	}

	// 1. Positive & negative AST scanner self-tests.
	t.Run("self_test", func(t *testing.T) {
		parseSample := func(src string) (*token.FileSet, *ast.File) {
			fset := token.NewFileSet()
			fileAST, err := parser.ParseFile(fset, "sample.go", src, 0)
			if err != nil {
				t.Fatalf("parse sample: %v", err)
			}
			return fset, fileAST
		}

		badSamples := []struct {
			name string
			src  string
		}{
			{"literal_128m", `package p; func f() { _ = "PRAGMA cache_size = -131072" }`},
			{"literal_64m_uri", `package p; func f() { _ = "_pragma=cache_size(-65536)" }`},
			{"positive_large", `package p; func f() { _ = "PRAGMA cache_size = 32768" }`},
			{"formatted_dynamic", `package p; func f() { _ = "PRAGMA cache_size = %d" }`},
			{"concat_dynamic", `package p; func f(x string) { _ = "PRAGMA cache_size = " + x }`},
		}
		for _, tc := range badSamples {
			fset, astFile := parseSample(tc.src)
			if v := scanPooledCacheSizeViolations(fset, "internal/database/bad.go", astFile, nil); len(v) == 0 {
				t.Fatalf("expected scanner to reject %s, got 0 violations", tc.name)
			}
		}

		goodSamples := []struct {
			name  string
			src   string
			allow map[string]bool
		}{
			{"default_16m_pragma", `package p; func f() { _ = "PRAGMA cache_size = -16384" }`, nil},
			{"default_16m_uri", `package p; func f() { _ = "_pragma=cache_size(-16384)" }`, nil},
			{"readonly_query", `package p; func f() { _ = "PRAGMA cache_size" }`, nil},
			{"allowlisted_heavy", `package p; func withHeavyTaskConn() { _ = "PRAGMA cache_size = %d" }`, map[string]bool{"withHeavyTaskConn": true}},
		}
		for _, tc := range goodSamples {
			fset, astFile := parseSample(tc.src)
			if v := scanPooledCacheSizeViolations(fset, "internal/database/good.go", astFile, tc.allow); len(v) != 0 {
				t.Fatalf("expected scanner to allow %s, got %v", tc.name, v)
			}
		}
	})

	// 2. Scan all production Go source files across internal/, cmd/server/, and mobile/.
	var violations []string
	for _, rootDir := range []string{"internal", filepath.Join("cmd", "server"), "mobile"} {
		absDir := filepath.Join(repoRoot, rootDir)
		if _, err := os.Stat(absDir); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(absDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			fset := token.NewFileSet()
			fileAST, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return fmt.Errorf("parse %s: %w", relSlash, err)
			}
			violations = append(violations, scanPooledCacheSizeViolations(
				fset, relSlash, fileAST, allowFuncsForRelPath(relSlash),
			)...)
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("pooled SQLite cache_size violations (§2.5):\n%s", strings.Join(violations, "\n"))
	}

	// 3. Verify every allowlisted heavy-task builder physically releases memory via
	//    both PRAGMA shrink_memory and debug.FreeOSMemory().
	for _, rule := range allowedHeavyCacheRules {
		fset := token.NewFileSet()
		parsedFiles := parsePackageProdFiles(t, fset, rule.pkgDir, rule.filePrefix)
		type matchedDecl struct {
			relPath string
			fn      *ast.FuncDecl
		}
		foundFuncs := make(map[string][]matchedDecl)
		for _, pf := range parsedFiles {
			for _, decl := range pf.AST.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && rule.funcs[fn.Name.Name] {
					foundFuncs[fn.Name.Name] = append(foundFuncs[fn.Name.Name], matchedDecl{
						relPath: pf.RelPath,
						fn:      fn,
					})
				}
			}
		}
		ruleLabel := rule.pkgDir + "/" + rule.filePrefix + "*.go"
		for fnName := range rule.funcs {
			decls := foundFuncs[fnName]
			if len(decls) == 0 {
				t.Fatalf("allowlisted heavy-task function %s:%s no longer exists", ruleLabel, fnName)
			}
			// Check the declaration(s) that actually configure PRAGMA cache_size
			// (avoids shadowing package-level withHeavyTaskConn by method (s *Store).withHeavyTaskConn).
			matchedCacheSetter := 0
			for _, item := range decls {
				setsCache := false
				hasShrink := false
				hasFreeOS := false
				ast.Inspect(item.fn.Body, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.BasicLit:
						if x.Kind == token.STRING {
							if val, err := strconv.Unquote(x.Value); err == nil {
								low := strings.ToLower(val)
								if strings.Contains(low, "cache_size") {
									setsCache = true
								}
								if strings.Contains(low, "shrink_memory") {
									hasShrink = true
								}
							}
						}
					case *ast.SelectorExpr:
						if x.Sel.Name == "FreeOSMemory" {
							hasFreeOS = true
						}
					}
					return true
				})
				if !setsCache {
					continue
				}
				matchedCacheSetter++
				if !hasShrink || !hasFreeOS {
					t.Fatalf("%s:%s must call both PRAGMA shrink_memory (has=%v) and debug.FreeOSMemory() (has=%v) (§2.5)",
						item.relPath, fnName, hasShrink, hasFreeOS)
				}
			}
			if matchedCacheSetter == 0 {
				t.Fatalf("allowlisted heavy-task function %s:%s no longer sets PRAGMA cache_size", ruleLabel, fnName)
			}
		}
	}
}
