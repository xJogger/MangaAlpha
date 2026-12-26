package internal_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
)

const repoModulePath = "github.com/xJogger/fake-komga-115"

func findRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("unable to locate go.mod from %s", wd)
		}
		dir = parent
	}
}

func relSlash(root, abs string) string {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

func isSkippedRepoDir(name string) bool {
	switch name {
	case ".git", ".cache", "node_modules", "vendor", "android", "web", "docs":
		return true
	default:
		return false
	}
}

func walkGoFiles(t *testing.T, root string, subdirs []string, includeTests bool) []string {
	t.Helper()
	var files []string
	for _, sub := range subdirs {
		base := root
		if sub != "" {
			base = filepath.Join(root, filepath.FromSlash(sub))
		}
		info, err := os.Stat(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("stat %s: %v", base, err)
		}
		if !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if p != base && isSkippedRepoDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") {
				return nil
			}
			if !includeTests && strings.HasSuffix(name, "_test.go") {
				return nil
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	sort.Strings(files)
	return files
}

type depRule struct {
	sourcePkgPrefix    string
	forbiddenPkgPrefix string
	reason             string
}

var packageDependencyRules = []depRule{
	{
		sourcePkgPrefix:    "internal/scanner",
		forbiddenPkgPrefix: "internal/archive",
		reason:             "zero-implicit-unpacking invariant: scanner must never open or parse archive bytes",
	},
	{
		sourcePkgPrefix:    "internal/archive",
		forbiddenPkgPrefix: "internal/httpserver",
		reason:             "layering invariant: archive layer must not depend on HTTP transport layer",
	},
	{
		sourcePkgPrefix:    "internal/archive",
		forbiddenPkgPrefix: "internal/pipeline",
		reason:             "layering invariant: archive layer must not depend on pipeline orchestration layer",
	},
	{
		sourcePkgPrefix:    "internal/bangumi",
		forbiddenPkgPrefix: "internal/extmeta",
		reason:             "unidirectional scrape dependency invariant: internal/bangumi must never import internal/extmeta",
	},
	{
		sourcePkgPrefix:    "internal/remotemount",
		forbiddenPkgPrefix: "internal/archive",
		reason:             "layering invariant: internal/remotemount must not depend on archive layer",
	},
	{
		sourcePkgPrefix:    "internal/remotemount",
		forbiddenPkgPrefix: "internal/httpserver",
		reason:             "layering invariant: internal/remotemount must not depend on HTTP transport layer",
	},
	{
		sourcePkgPrefix:    "internal/remotemount",
		forbiddenPkgPrefix: "internal/pipeline",
		reason:             "layering invariant: internal/remotemount must not depend on pipeline orchestration layer",
	},
	{
		sourcePkgPrefix:    "internal/remotemount",
		forbiddenPkgPrefix: "internal/scanner",
		reason:             "layering invariant: internal/remotemount must not depend on scanner layer",
	},
	{
		sourcePkgPrefix:    "internal/remotemount",
		forbiddenPkgPrefix: "internal/thumbnail",
		reason:             "layering invariant: internal/remotemount must not depend on thumbnail layer",
	},
	{
		sourcePkgPrefix:    "internal/archive",
		forbiddenPkgPrefix: "internal/remotemount",
		reason:             "narrow-interface invariant: internal/archive must bridge remote media via VirtualMediaProvider without importing internal/remotemount",
	},
	{
		sourcePkgPrefix:    "internal/thumbnail",
		forbiddenPkgPrefix: "internal/remotemount",
		reason:             "narrow-interface invariant: internal/thumbnail must bridge remote covers via VirtualCoverFetcher without importing internal/remotemount",
	},
	{
		sourcePkgPrefix:    "internal/scanner",
		forbiddenPkgPrefix: "internal/remotemount",
		reason:             "narrow-interface invariant: internal/scanner must bridge remote sync via RemoteMountSyncer without importing internal/remotemount",
	},
}

func matchesPkgPrefix(relDir, prefix string) bool {
	return relDir == prefix || strings.HasPrefix(relDir, prefix+"/")
}

func checkPackageDependencyViolation(relFile string, imports []string) []string {
	relDir := filepath.ToSlash(filepath.Dir(relFile))
	var violations []string
	for _, imp := range imports {
		if !strings.HasPrefix(imp, repoModulePath+"/") {
			continue
		}
		targetPkg := strings.TrimPrefix(imp, repoModulePath+"/")
		for _, rule := range packageDependencyRules {
			if matchesPkgPrefix(relDir, rule.sourcePkgPrefix) && matchesPkgPrefix(targetPkg, rule.forbiddenPkgPrefix) {
				violations = append(violations, fmt.Sprintf("%s imports %s (%s)", relFile, targetPkg, rule.reason))
			}
		}
		if !matchesPkgPrefix(relDir, "internal/testutil") && matchesPkgPrefix(targetPkg, "internal/testutil") {
			violations = append(violations, fmt.Sprintf("%s imports %s (production code must never import internal/testutil)", relFile, targetPkg))
		}
	}
	return violations
}

func parseFileImports(fset *token.FileSet, filename string, src any) ([]string, error) {
	f, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	imports := make([]string, 0, len(f.Imports))
	for _, spec := range f.Imports {
		val, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imports = append(imports, val)
	}
	return imports, nil
}

func TestArchitecturePackageDependencyBoundaries(t *testing.T) {
	root := findRepoRoot(t)
	fset := token.NewFileSet()
	files := walkGoFiles(t, root, []string{"cmd", "internal", "mobile"}, false)
	if len(files) == 0 {
		t.Fatal("expected production Go files under cmd/, internal/, mobile/")
	}

	var violations []string
	for _, abs := range files {
		imports, err := parseFileImports(fset, abs, nil)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", abs, err)
		}
		rel := relSlash(root, abs)
		violations = append(violations, checkPackageDependencyViolation(rel, imports)...)
	}
	if len(violations) > 0 {
		t.Fatalf("package dependency boundary violation(s):\n  - %s", strings.Join(violations, "\n  - "))
	}

	t.Run("SelfTest", func(t *testing.T) {
		cases := []struct {
			name      string
			relFile   string
			imports   []string
			wantCount int
		}{
			{
				name:      "scanner importing archive fails",
				relFile:   "internal/scanner/manager.go",
				imports:   []string{repoModulePath + "/internal/archive"},
				wantCount: 1,
			},
			{
				name:      "archive importing httpserver or pipeline fails",
				relFile:   "internal/archive/opener.go",
				imports:   []string{repoModulePath + "/internal/httpserver", repoModulePath + "/internal/pipeline"},
				wantCount: 2,
			},
			{
				name:      "bangumi importing extmeta fails",
				relFile:   "internal/bangumi/sub/match.go",
				imports:   []string{repoModulePath + "/internal/extmeta/sub"},
				wantCount: 1,
			},
			{
				name:      "production importing testutil fails",
				relFile:   "internal/httpserver/server.go",
				imports:   []string{repoModulePath + "/internal/testutil/unpacktrap"},
				wantCount: 1,
			},
			{
				name:      "extmeta importing bangumi is allowed",
				relFile:   "internal/extmeta/manager.go",
				imports:   []string{repoModulePath + "/internal/bangumi"},
				wantCount: 0,
			},
			{
				name:    "remotemount importing archive/httpserver/pipeline/scanner/thumbnail fails",
				relFile: "internal/remotemount/manager.go",
				imports: []string{
					repoModulePath + "/internal/archive",
					repoModulePath + "/internal/httpserver",
					repoModulePath + "/internal/pipeline",
					repoModulePath + "/internal/scanner",
					repoModulePath + "/internal/thumbnail",
				},
				wantCount: 5,
			},
			{
				name:      "archive importing remotemount fails",
				relFile:   "internal/archive/virtual_provider.go",
				imports:   []string{repoModulePath + "/internal/remotemount"},
				wantCount: 1,
			},
			{
				name:      "thumbnail importing remotemount fails",
				relFile:   "internal/thumbnail/virtual_cover.go",
				imports:   []string{repoModulePath + "/internal/remotemount"},
				wantCount: 1,
			},
			{
				name:      "scanner importing remotemount fails",
				relFile:   "internal/scanner/manager.go",
				imports:   []string{repoModulePath + "/internal/remotemount"},
				wantCount: 1,
			},
		}
		for _, tc := range cases {
			got := checkPackageDependencyViolation(tc.relFile, tc.imports)
			if len(got) != tc.wantCount {
				t.Errorf("%s: got %d violations (%v), want %d", tc.name, len(got), got, tc.wantCount)
			}
		}
	})
}

var allowedDefaultTransportFiles = map[string]bool{
	"internal/netguard/ssrf.go":        true,
	"internal/webdav/client.go":        true,
	"internal/oneonefive/client.go":    true,
	"internal/archive/range_reader.go": true,
	"internal/bangumi/proxy.go":        true,
}

var forbiddenNetHTTPIdentifiers = map[string]bool{
	"DefaultClient": true,
	"Get":           true,
	"Head":          true,
	"Post":          true,
	"PostForm":      true,
}

func scanOutboundHTTPViolations(fset *token.FileSet, relFile string, src any) ([]string, error) {
	f, err := parser.ParseFile(fset, relFile, src, 0)
	if err != nil {
		return nil, err
	}

	httpAliases := make(map[string]bool)
	dotImportHTTP := false
	for _, spec := range f.Imports {
		pathVal, err := strconv.Unquote(spec.Path.Value)
		if err != nil || pathVal != "net/http" {
			continue
		}
		if spec.Name == nil {
			httpAliases["http"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			dotImportHTTP = true
		default:
			httpAliases[spec.Name.Name] = true
		}
	}
	if len(httpAliases) == 0 && !dotImportHTTP {
		return nil, nil
	}

	var violations []string
	checkSymbol := func(pos token.Pos, sym string) {
		line := fset.Position(pos).Line
		if forbiddenNetHTTPIdentifiers[sym] {
			violations = append(violations, fmt.Sprintf("%s:%d: forbidden net/http.%s usage (use netguard/pooled transport client)", relFile, line, sym))
			return
		}
		if sym == "DefaultTransport" && !allowedDefaultTransportFiles[relFile] {
			violations = append(violations, fmt.Sprintf("%s:%d: forbidden net/http.DefaultTransport usage outside transport clone allowlist", relFile, line))
		}
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			if ident, ok := node.X.(*ast.Ident); ok && httpAliases[ident.Name] {
				checkSymbol(node.Pos(), node.Sel.Name)
			}
		case *ast.Ident:
			if dotImportHTTP && (forbiddenNetHTTPIdentifiers[node.Name] || node.Name == "DefaultTransport") {
				checkSymbol(node.Pos(), node.Name)
			}
		}
		return true
	})
	return violations, nil
}

func TestArchitectureOutboundHTTPSSRFGate(t *testing.T) {
	root := findRepoRoot(t)
	fset := token.NewFileSet()
	files := walkGoFiles(t, root, []string{"cmd", "internal", "mobile"}, false)

	var violations []string
	for _, abs := range files {
		rel := relSlash(root, abs)
		// internal/testutil holds test-only harnesses (also enforced by TestArchitecturePackageDependencyBoundaries).
		if strings.HasPrefix(rel, "internal/testutil/") {
			continue
		}
		src, err := os.ReadFile(abs)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !bytes.Contains(src, []byte("net/http")) {
			continue
		}
		fileViolations, err := scanOutboundHTTPViolations(fset, rel, src)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		violations = append(violations, fileViolations...)
	}
	if len(violations) > 0 {
		t.Fatalf("outbound HTTP / SSRF boundary violation(s):\n  - %s", strings.Join(violations, "\n  - "))
	}

	t.Run("SelfTest", func(t *testing.T) {
		cases := []struct {
			name      string
			relFile   string
			src       string
			wantCount int
		}{
			{
				name:    "bare http.Get and http.DefaultClient rejected",
				relFile: "internal/extmeta/bad.go",
				src: `package extmeta
import "net/http"
func bad() {
	_, _ = http.Get("https://example.invalid")
	_, _ = http.Head("https://example.invalid")
	_, _ = http.Post("https://example.invalid", "", nil)
	_, _ = http.PostForm("https://example.invalid", nil)
	_ = http.DefaultClient
}`,
				wantCount: 5,
			},
			{
				name:    "aliased net/http import rejected",
				relFile: "internal/updater/bad.go",
				src: `package updater
import nethttp "net/http"
func bad() {
	_, _ = nethttp.Get("https://example.invalid")
	_ = nethttp.DefaultTransport
}`,
				wantCount: 2,
			},
			{
				name:    "dot-imported net/http rejected",
				relFile: "internal/updater/dot.go",
				src: `package updater
import . "net/http"
func bad() { _ = DefaultClient }`,
				wantCount: 1,
			},
			{
				name:    "whitelisted DefaultTransport clone allowed",
				relFile: "internal/netguard/ssrf.go",
				src: `package netguard
import "net/http"
func ok() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		return dt.Clone()
	}
	return &http.Transport{}
}`,
				wantCount: 0,
			},
			{
				name:    "non-whitelisted DefaultTransport rejected",
				relFile: "internal/httpserver/bad.go",
				src: `package httpserver
import "net/http"
func bad() any { return http.DefaultTransport }`,
				wantCount: 1,
			},
		}
		for _, tc := range cases {
			got, err := scanOutboundHTTPViolations(token.NewFileSet(), tc.relFile, tc.src)
			if err != nil {
				t.Fatalf("%s: parse error: %v", tc.name, err)
			}
			if len(got) != tc.wantCount {
				t.Errorf("%s: got %d violations (%v), want %d", tc.name, len(got), got, tc.wantCount)
			}
		}
	})
}

type semverTuple struct {
	major int
	minor int
	patch int
}

func (v semverTuple) String() string {
	return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
}

func compareSemver(a, b semverTuple) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	return 0
}

// parseCurrentVersionMajor extracts the semver tuple from buildinfo.Version.
// Development builds (e.g. "dev") return ok=false so expiry checks never false-fail.
func parseCurrentVersion(ver string) (semverTuple, bool) {
	s := strings.TrimSpace(ver)
	if s == "" {
		return semverTuple{}, false
	}
	lower := strings.ToLower(s)
	if lower == "dev" || strings.HasPrefix(lower, "dev-") || strings.HasPrefix(lower, "dev+") {
		return semverTuple{}, false
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semverTuple{}, false
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" {
			return semverTuple{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semverTuple{}, false
		}
		nums[i] = n
	}
	return semverTuple{major: nums[0], minor: nums[1], patch: nums[2]}, true
}

var strictBestBeforeSemverRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func parseBestBeforeVersion(raw string) (semverTuple, bool) {
	m := strictBestBeforeSemverRE.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return semverTuple{}, false
	}
	maj, err1 := strconv.Atoi(m[1])
	minVal, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return semverTuple{}, false
	}
	return semverTuple{major: maj, minor: minVal, patch: pat}, true
}

type bestBeforeMarker struct {
	file       string
	line       int
	rawVersion string
	target     semverTuple
	reason     string
	formatErr  string
}

var bestBeforeCommentLineRE = regexp.MustCompile(`^\s*BESTBEFORE(?:\(([^)]*)\))?(.*)$`)

func scanBestBeforeMarkers(fset *token.FileSet, relFile string, src any) ([]bestBeforeMarker, error) {
	f, err := parser.ParseFile(fset, relFile, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var markers []bestBeforeMarker
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			startLine := fset.Position(c.Pos()).Line
			text := c.Text
			if strings.HasPrefix(text, "//") {
				text = strings.TrimPrefix(text, "//")
			} else if strings.HasPrefix(text, "/*") {
				text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
			}
			for offset, line := range strings.Split(text, "\n") {
				cleaned := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "*"))
				m := bestBeforeCommentLineRE.FindStringSubmatch(cleaned)
				if m == nil {
					continue
				}
				marker := bestBeforeMarker{
					file:       relFile,
					line:       startLine + offset,
					rawVersion: strings.TrimSpace(m[1]),
				}
				rest := strings.TrimSpace(m[2])
				if !strings.HasPrefix(cleaned, "BESTBEFORE(") {
					marker.formatErr = "expected `// BESTBEFORE(vX.Y.Z): <reason>`"
					markers = append(markers, marker)
					continue
				}
				target, ok := parseBestBeforeVersion(marker.rawVersion)
				if !ok {
					marker.formatErr = fmt.Sprintf("invalid BESTBEFORE version %q (expected vX.Y.Z)", marker.rawVersion)
					markers = append(markers, marker)
					continue
				}
				if !strings.HasPrefix(rest, ":") {
					marker.formatErr = "missing ':' and cleanup reason after BESTBEFORE(vX.Y.Z)"
					markers = append(markers, marker)
					continue
				}
				reason := strings.TrimSpace(strings.TrimPrefix(rest, ":"))
				if reason == "" {
					marker.formatErr = "empty cleanup reason after BESTBEFORE(vX.Y.Z):"
					markers = append(markers, marker)
					continue
				}
				marker.target = target
				marker.reason = reason
				markers = append(markers, marker)
			}
		}
	}
	return markers, nil
}

func evaluateBestBeforeMarkers(currentVersion string, markers []bestBeforeMarker) (formatErrors []string, expired []string, skippedExpiry bool) {
	cur, hasSemver := parseCurrentVersion(currentVersion)
	skippedExpiry = !hasSemver
	for _, m := range markers {
		if m.formatErr != "" {
			formatErrors = append(formatErrors, fmt.Sprintf("%s:%d: %s", m.file, m.line, m.formatErr))
			continue
		}
		if !hasSemver {
			continue
		}
		if compareSemver(cur, m.target) >= 0 {
			expired = append(expired, fmt.Sprintf("%s:%d: BESTBEFORE(%s) expired at %s (major=%d): %s",
				m.file, m.line, m.target.String(), cur.String(), cur.major, m.reason))
		}
	}
	return formatErrors, expired, skippedExpiry
}

func TestArchitectureBestBeforeExpiryGate(t *testing.T) {
	root := findRepoRoot(t)
	fset := token.NewFileSet()
	files := walkGoFiles(t, root, []string{"cmd", "internal", "mobile"}, true)

	var markers []bestBeforeMarker
	for _, abs := range files {
		rel := relSlash(root, abs)
		src, err := os.ReadFile(abs)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !bytes.Contains(src, []byte("BESTBEFORE")) {
			continue
		}
		found, err := scanBestBeforeMarkers(fset, rel, src)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		markers = append(markers, found...)
	}

	formatErrors, expired, skippedExpiry := evaluateBestBeforeMarkers(buildinfo.Version, markers)
	if len(formatErrors) > 0 {
		t.Errorf("malformed BESTBEFORE marker(s):\n  - %s", strings.Join(formatErrors, "\n  - "))
	}
	if skippedExpiry {
		t.Logf("buildinfo.Version=%q is non-semver (dev build); validated %d BESTBEFORE marker format(s) and skipped expiry failure", buildinfo.Version, len(markers))
	} else if len(expired) > 0 {
		t.Errorf("expired BESTBEFORE compatibility stub(s) require cleanup:\n  - %s", strings.Join(expired, "\n  - "))
	}

	t.Run("PureFunctionLogic", func(t *testing.T) {
		sampleSrc := `package sample

// Regular comment mentioning BESTBEFORE(vX.Y.Z) inline is ignored.
// BESTBEFORE(v5.0.0): remove v4 legacy migration shim
func keepForV5() {}

// BESTBEFORE(v4.10.0): remove minor-release transition flag
func keepForV410() {}

// BESTBEFORE(v4.0.0): remove v3 compat alias
func expiredMajor() {}

// BESTBEFORE(v4.8.0): remove v4.7 backfill branch
func expiredMinor() {}

/* BESTBEFORE(v3.9.0): remove v3 block-comment shim */
func expiredBlock() {}

// BESTBEFORE(4.0.0): missing leading v
func badVersionNoV() {}

// BESTBEFORE(v5.0): missing patch
func badVersionShort() {}

// BESTBEFORE(v5.0.0):
func badEmptyReason() {}

// BESTBEFORE(v5.0.0) missing colon
func badMissingColon() {}
`
		got, err := scanBestBeforeMarkers(token.NewFileSet(), "internal/sample/stub.go", sampleSrc)
		if err != nil {
			t.Fatalf("scanBestBeforeMarkers: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d markers, want 9: %+v", len(got), got)
		}

		fmtErrs, exp, skipped := evaluateBestBeforeMarkers("v4.9.0", got)
		if skipped {
			t.Fatal("v4.9.0 must not skip expiry evaluation")
		}
		if len(fmtErrs) != 4 {
			t.Errorf("got %d format errors (%v), want 4", len(fmtErrs), fmtErrs)
		}
		if len(exp) != 3 {
			t.Errorf("got %d expired markers (%v), want 3 (v4.0.0, v4.8.0, v3.9.0)", len(exp), exp)
		}

		// At v5.0.0, all 5 well-formed markers are expired.
		fmtErrs5, exp5, skipped5 := evaluateBestBeforeMarkers("v5.0.0", got)
		if skipped5 {
			t.Fatal("v5.0.0 must not skip expiry evaluation")
		}
		if len(fmtErrs5) != 4 || len(exp5) != 5 {
			t.Errorf("at v5.0.0: got fmtErrs=%d exp=%d, want 4 and 5", len(fmtErrs5), len(exp5))
		}

		// Dev version never false-fails on expiry, while still catching format errors.
		fmtErrsDev, expDev, skippedDev := evaluateBestBeforeMarkers("dev", got)
		if !skippedDev {
			t.Fatal("dev version must skip expiry evaluation safely")
		}
		if len(expDev) != 0 {
			t.Errorf("dev version must report 0 expired markers, got %v", expDev)
		}
		if len(fmtErrsDev) != 4 {
			t.Errorf("dev version must still validate format errors, got %d want 4", len(fmtErrsDev))
		}
	})
}

var providerEnumIdentifiers = map[string]bool{
	"Provider115":      true,
	"ProviderLocal":    true,
	"ProviderWebDAV":   true,
	"ProviderGDrive":   true,
	"ProviderRemoteMA": true,
	"ProviderSuwayomi": true,
	"ProviderUnion":    true,
	"ProviderUnknown":  true,
}

func isProviderDisciplineCheckedFile(relFile string) bool {
	// Opt-out allowlist: all production files are enforced by default except explicit
	// low-level driver / schema / admin-validation routers permitted to switch on raw Provider* enums.
	if matchesPkgPrefix(relFile, "internal/providercap") ||
		matchesPkgPrefix(relFile, "internal/scanner") ||
		matchesPkgPrefix(relFile, "internal/remotemount") ||
		matchesPkgPrefix(relFile, "internal/testutil") ||
		relFile == "internal/archive/reader_opener.go" ||
		relFile == "internal/ingest/providers.go" ||
		relFile == "internal/database/models.go" ||
		relFile == "internal/database/store.go" ||
		strings.HasPrefix(relFile, "internal/database/storage_") ||
		strings.HasPrefix(relFile, "internal/database/migrations") ||
		strings.HasPrefix(relFile, "internal/httpserver/admin") {
		return false
	}
	return true
}

func isProviderEnumExpr(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if ident, ok := e.X.(*ast.Ident); ok && (ident.Name == "database" || ident.Name == "providercap") {
			if providerEnumIdentifiers[e.Sel.Name] {
				return ident.Name + "." + e.Sel.Name, true
			}
		}
	case *ast.Ident:
		if providerEnumIdentifiers[e.Name] {
			return e.Name, true
		}
	case *ast.ParenExpr:
		return isProviderEnumExpr(e.X)
	}
	return "", false
}

func isEmptyLibraryProviderShellCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "EffectiveProvider" {
		return false
	}
	recv := sel.X
	for {
		paren, ok := recv.(*ast.ParenExpr)
		if !ok {
			break
		}
		recv = paren.X
	}
	lit, ok := recv.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return false
	}
	kv, ok := lit.Elts[0].(*ast.KeyValueExpr)
	if !ok {
		return false
	}
	keyIdent, ok := kv.Key.(*ast.Ident)
	if !ok || keyIdent.Name != "ProviderType" {
		return false
	}
	switch t := lit.Type.(type) {
	case *ast.Ident:
		return t.Name == "Library"
	case *ast.SelectorExpr:
		return t.Sel.Name == "Library"
	default:
		return false
	}
}

func isProviderTargetExpr(expr ast.Expr) (target string, allowEmptyLit bool, ok bool) {
	for {
		paren, isParen := expr.(*ast.ParenExpr)
		if !isParen {
			break
		}
		expr = paren.X
	}
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if e.Sel.Name == "ProviderType" {
			return ".ProviderType", true, true
		}
	case *ast.CallExpr:
		if sel, isSel := e.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "EffectiveProvider" && len(e.Args) == 0 {
			return ".EffectiveProvider()", false, true
		}
	}
	return "", false, false
}

func providerStringLitValue(expr ast.Expr) (string, bool) {
	for {
		paren, isParen := expr.(*ast.ParenExpr)
		if !isParen {
			break
		}
		expr = paren.X
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return lit.Value, true
	}
	return val, true
}

func scanProviderCapabilityDisciplineViolations(fset *token.FileSet, relFile string, src any) ([]string, error) {
	f, err := parser.ParseFile(fset, relFile, src, 0)
	if err != nil {
		return nil, err
	}
	checkBranches := isProviderDisciplineCheckedFile(relFile)
	var violations []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if isEmptyLibraryProviderShellCall(node) {
				line := fset.Position(node.Pos()).Line
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden empty (Library{ProviderType: ...}).EffectiveProvider() shell (use database.NormalizeProviderString / providercap.Spec)", relFile, line))
			}
		case *ast.BinaryExpr:
			if !checkBranches || (node.Op != token.EQL && node.Op != token.NEQ) {
				return true
			}
			if name, ok := isProviderEnumExpr(node.X); ok {
				line := fset.Position(node.Pos()).Line
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider comparison %s %s ... (use Library.Caps() / providercap.Spec)", relFile, line, name, node.Op))
			} else if name, ok := isProviderEnumExpr(node.Y); ok {
				line := fset.Position(node.Pos()).Line
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider comparison ... %s %s (use Library.Caps() / providercap.Spec)", relFile, line, node.Op, name))
			} else if target, allowEmpty, ok := isProviderTargetExpr(node.X); ok {
				if lit, isLit := providerStringLitValue(node.Y); isLit && (!allowEmpty || lit != "") {
					line := fset.Position(node.Pos()).Line
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider string literal comparison %s %s %q (use Library.Caps() / providercap.Spec)", relFile, line, target, node.Op, lit))
				}
			} else if target, allowEmpty, ok := isProviderTargetExpr(node.Y); ok {
				if lit, isLit := providerStringLitValue(node.X); isLit && (!allowEmpty || lit != "") {
					line := fset.Position(node.Pos()).Line
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider string literal comparison %q %s %s (use Library.Caps() / providercap.Spec)", relFile, line, lit, node.Op, target))
				}
			}
		case *ast.SwitchStmt:
			if !checkBranches || node.Tag == nil || node.Body == nil {
				return true
			}
			if target, _, ok := isProviderTargetExpr(node.Tag); ok {
				for _, stmt := range node.Body.List {
					cc, isCC := stmt.(*ast.CaseClause)
					if !isCC {
						continue
					}
					for _, expr := range cc.List {
						if lit, isLit := providerStringLitValue(expr); isLit {
							line := fset.Position(expr.Pos()).Line
							violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider string literal switch case %q on %s (use Library.Caps() / providercap.Spec)", relFile, line, lit, target))
						}
					}
				}
			}
		case *ast.CaseClause:
			if !checkBranches {
				return true
			}
			for _, expr := range node.List {
				if name, ok := isProviderEnumExpr(expr); ok {
					line := fset.Position(expr.Pos()).Line
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw provider switch case %s (use Library.Caps() / providercap.Spec)", relFile, line, name))
				}
			}
		}
		return true
	})
	return violations, nil
}

func TestArchitectureProviderCapabilityDisciplineGate(t *testing.T) {
	root := findRepoRoot(t)
	fset := token.NewFileSet()
	files := walkGoFiles(t, root, []string{"cmd", "internal", "mobile"}, false)
	if len(files) == 0 {
		t.Fatal("expected production Go files")
	}

	var violations []string
	for _, abs := range files {
		rel := relSlash(root, abs)
		if strings.HasPrefix(rel, "internal/testutil/") {
			continue
		}
		src, err := os.ReadFile(abs)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !bytes.Contains(src, []byte("Provider")) {
			continue
		}
		fileViolations, err := scanProviderCapabilityDisciplineViolations(fset, rel, src)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		violations = append(violations, fileViolations...)
	}
	if len(violations) > 0 {
		t.Fatalf("provider capability discipline violation(s):\n  - %s", strings.Join(violations, "\n  - "))
	}

	t.Run("SelfTest", func(t *testing.T) {
		cases := []struct {
			name      string
			relFile   string
			src       string
			wantCount int
		}{
			{
				name:    "upper business package comparing database.Provider* fails",
				relFile: "internal/pipeline/bad.go",
				src: `package pipeline
import "github.com/xJogger/fake-komga-115/internal/database"
func bad(lib database.Library) bool {
	if lib.EffectiveProvider() == database.ProviderRemoteMA {
		return false
	}
	if lib.EffectiveProvider() != database.ProviderLocal {
		return true
	}
	switch lib.EffectiveProvider() {
	case database.ProviderUnion, database.ProviderSuwayomi:
		return false
	}
	return true
}`,
				wantCount: 4,
			},
			{
				name:    "database union file comparing unqualified Provider* fails",
				relFile: "internal/database/union.go",
				src: `package database
func bad(lib Library) bool {
	return lib.EffectiveProvider() == ProviderUnion
}`,
				wantCount: 1,
			},
			{
				name:    "empty Library{ProviderType} shell fails even in whitelisted file",
				relFile: "internal/database/store.go",
				src: `package database
func bad(p string) string {
	return (Library{ProviderType: p}).EffectiveProvider()
}`,
				wantCount: 1,
			},
			{
				name:    "whitelisted driver router switch is allowed",
				relFile: "internal/archive/reader_opener.go",
				src: `package archive
import "github.com/xJogger/fake-komga-115/internal/database"
func ok(p string) bool {
	switch p {
	case database.ProviderLocal, database.Provider115:
		return true
	}
	return false
}`,
				wantCount: 0,
			},
			{
				name:    "any newly introduced package or ingest coordinator comparing Provider* fails by default (opt-out)",
				relFile: "internal/ingest/coordinator.go",
				src: `package ingest
import "github.com/xJogger/fake-komga-115/internal/database"
func bad(lib database.Library) bool {
	return lib.EffectiveProvider() == database.ProviderUnion
}`,
				wantCount: 1,
			},
			{
				name:    "upper business package comparing ProviderType or EffectiveProvider against string literals fails",
				relFile: "internal/pipeline/bad_lit.go",
				src: `package pipeline
import "github.com/xJogger/fake-komga-115/internal/database"
func bad(lib database.Library) bool {
	if lib.EffectiveProvider() == "remote_ma" {
		return false
	}
	if "" != lib.EffectiveProvider() {
		return true
	}
	if lib.ProviderType == "local" {
		return true
	}
	switch lib.ProviderType {
	case "115", "":
		return false
	}
	switch lib.EffectiveProvider() {
	case "suwayomi":
		return false
	}
	return true
}`,
				wantCount: 6,
			},
			{
				name:    "emptiness check on ProviderType field is allowed",
				relFile: "internal/fswatch/ok_empty.go",
				src: `package fswatch
type ev struct { ProviderType string }
func ok(e ev) bool {
	return e.ProviderType == ""
}`,
				wantCount: 0,
			},
			{
				name:    "upper business package using Caps() is allowed",
				relFile: "internal/kobo/good.go",
				src: `package kobo
import "github.com/xJogger/fake-komga-115/internal/database"
func ok(lib database.Library) bool {
	return lib.Caps().HasPhysicalArchiveBytes
}`,
				wantCount: 0,
			},
		}
		for _, tc := range cases {
			got, err := scanProviderCapabilityDisciplineViolations(token.NewFileSet(), tc.relFile, tc.src)
			if err != nil {
				t.Fatalf("%s: parse error: %v", tc.name, err)
			}
			if len(got) != tc.wantCount {
				t.Errorf("%s: got %d violations (%v), want %d", tc.name, len(got), got, tc.wantCount)
			}
		}
	})
}

const minCrossPackageHelperCloneStmts = 8

// knownCrossPackageHelperClones is a unidirectional shrink-only ratchet of legacy
// cross-package non-exported helper clones (skeleton SHA-256 -> allowed sorted
// package:qualifiedFuncName member keys). Never add new entries; remove or shrink
// an entry as soon as duplicated helpers are extracted into a shared package.
var knownCrossPackageHelperClones = map[string][]string{
	// truncateUTF8Bytes / cutHeadUTF8
	"1c05c5a397b4bd9c5562eff5e6d33a090516359c9960e42947c5b20314cd4a78": {
		"internal/diagnostics:truncateUTF8Bytes",
		"internal/feedback:cutHeadUTF8",
	},
	// defaultDetectDockerEnv / detectDockerEnv
	"1ec0c9b42d383773a8deeeeb62ab13708a710bcf6c8f69997ceebd13948db7c7": {
		"internal/app:defaultDetectDockerEnv",
		"internal/updater:detectDockerEnv",
	},
	// isAllASCIIDigits / isASCIIDigits / isAllDigits
	"46a64ca5cd843191af26982a279aa959178364d3f296e2d042e84642d85d29ad": {
		"internal/database:isAllASCIIDigits",
		"internal/httpserver:isASCIIDigits",
		"internal/httpserver:isAllDigits",
		"internal/netguard:isAllASCIIDigits",
	},
	// matchesOneshotsDirectory
	"48d25a589a9cd75dadcfe92ef3d1688b03a947c0bc7ea009f9115c65d8bbff76": {
		"internal/database:matchesOneshotsDirectory",
		"internal/scanner:matchesOneshotsDirectory",
	},
	// isSecondaryRARVolume
	"50abf81b1feff2156682895587bb25cd12137cbea6cc98f88f8eefa4e41bdb41": {
		"internal/fswatch:isSecondaryRARVolume",
		"internal/ingest:isSecondaryRARVolume",
		"internal/scanner:isSecondaryRARVolume",
	},
	// hasSuffixASCIIFold
	"87ee2c8dee946ce7f76c441d14b03fed921dd484c07fa1b802986b3281471b3e": {
		"internal/bangumi:hasSuffixASCIIFold",
		"internal/database:hasSuffixASCIIFold",
	},
	// (*Manager).worker / (*BatchManager).worker
	"bd84d0a5a243e1f48a1fce1a271dbedae626837ede636fcbdba5af48179d8dc3": {
		"internal/pipeline:(*Manager).worker",
		"internal/thumbnail:(*BatchManager).worker",
	},
	// sha256File
	"c71b61c70d78c77640b2a9449e5831e5af8776a707eee3b15e6926e9679c179c": {
		"internal/extmeta:sha256File",
		"internal/updater:sha256File",
	},
	// isValidChunkUploadID / isValidSHA256Hex
	"d0db37e8db9b415fd731aef0158e1354f5565704151c58ba79055cb31d6f12c7": {
		"internal/httpserver:isValidChunkUploadID",
		"internal/updater:isValidSHA256Hex",
	},
	// waitPublicCoverRetry / waitCoverRetry
	"db015ad0a45433e34c4d9c1f842eb7235cb772c5a959c0e4db0cabbd992457bd": {
		"internal/app:waitPublicCoverRetry",
		"internal/bangumi:waitCoverRetry",
	},
}

var goPredeclaredIdentNames = map[string]bool{
	"any": true, "append": true, "bool": true, "byte": true, "cap": true,
	"clear": true, "close": true, "comparable": true, "complex": true,
	"complex64": true, "complex128": true, "copy": true, "delete": true,
	"error": true, "false": true, "float32": true, "float64": true,
	"imag": true, "int": true, "int8": true, "int16": true, "int32": true,
	"int64": true, "iota": true, "len": true, "make": true, "max": true,
	"min": true, "new": true, "nil": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true, "rune": true,
	"string": true, "true": true, "uint": true, "uint8": true, "uint16": true,
	"uint32": true, "uint64": true, "uintptr": true,
}

type helperCloneOccurrence struct {
	pkgDir        string
	relFile       string
	line          int
	qualifiedName string
	stmtCount     int
	hash          string
}

func (o helperCloneOccurrence) memberKey() string {
	return o.pkgDir + ":" + o.qualifiedName
}

func formatQualifiedFuncName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return "(" + formatReceiverType(fn.Recv.List[0].Type) + ")." + fn.Name.Name
}

func formatReceiverType(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return "*" + formatReceiverType(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return formatReceiverType(t.X) + "[_]"
	case *ast.IndexListExpr:
		return formatReceiverType(t.X) + "[_]"
	default:
		return "_"
	}
}

func countLogicalStatements(body *ast.BlockStmt) int {
	if body == nil {
		return 0
	}
	count := 0
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.(type) {
		case *ast.BlockStmt, *ast.EmptyStmt:
			return true
		case ast.Stmt:
			count++
		}
		return true
	})
	return count
}

func buildFileImportAliases(f *ast.File) map[string]string {
	aliases := make(map[string]string, len(f.Imports))
	for _, spec := range f.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || impPath == "" {
			continue
		}
		if spec.Name != nil {
			if spec.Name.Name == "_" || spec.Name.Name == "." {
				continue
			}
			aliases[spec.Name.Name] = impPath
			continue
		}
		base := impPath
		if idx := strings.LastIndex(base, "/"); idx >= 0 {
			base = base[idx+1:]
		}
		aliases[base] = impPath
	}
	return aliases
}

func writeNormalizedASTSkeleton(buf *strings.Builder, node ast.Node, importAliases map[string]string) {
	if node == nil {
		buf.WriteString("NIL;")
		return
	}
	switch n := node.(type) {
	case *ast.FuncDecl:
		if n.Recv != nil && len(n.Recv.List) > 0 {
			buf.WriteString("METH(")
		} else {
			buf.WriteString("FUNC(")
		}
		writeNormalizedASTSkeleton(buf, n.Type, importAliases)
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.FuncType:
		buf.WriteString("FT(")
		if n.Params != nil {
			writeFieldListSkeleton(buf, n.Params, importAliases)
		}
		buf.WriteString("->")
		if n.Results != nil {
			writeFieldListSkeleton(buf, n.Results, importAliases)
		}
		buf.WriteByte(')')
	case *ast.BlockStmt:
		buf.WriteString("{")
		for _, stmt := range n.List {
			writeNormalizedASTSkeleton(buf, stmt, importAliases)
		}
		buf.WriteString("}")
	case *ast.AssignStmt:
		buf.WriteString("ASG[")
		buf.WriteString(n.Tok.String())
		buf.WriteByte(']')
		writeExprSliceSkeleton(buf, n.Lhs, importAliases)
		buf.WriteByte('=')
		writeExprSliceSkeleton(buf, n.Rhs, importAliases)
		buf.WriteByte(';')
	case *ast.ReturnStmt:
		buf.WriteString("RET(")
		writeExprSliceSkeleton(buf, n.Results, importAliases)
		buf.WriteString(");")
	case *ast.IfStmt:
		buf.WriteString("IF(")
		if n.Init != nil {
			writeNormalizedASTSkeleton(buf, n.Init, importAliases)
		}
		writeNormalizedASTSkeleton(buf, n.Cond, importAliases)
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
		if n.Else != nil {
			buf.WriteString("ELSE")
			writeNormalizedASTSkeleton(buf, n.Else, importAliases)
		}
	case *ast.ForStmt:
		buf.WriteString("FOR(")
		if n.Init != nil {
			writeNormalizedASTSkeleton(buf, n.Init, importAliases)
		}
		buf.WriteByte(';')
		if n.Cond != nil {
			writeNormalizedASTSkeleton(buf, n.Cond, importAliases)
		}
		buf.WriteByte(';')
		if n.Post != nil {
			writeNormalizedASTSkeleton(buf, n.Post, importAliases)
		}
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.RangeStmt:
		buf.WriteString("RNG[")
		buf.WriteString(n.Tok.String())
		buf.WriteString("](")
		if n.Key != nil {
			buf.WriteByte('K')
		}
		if n.Value != nil {
			buf.WriteByte('V')
		}
		buf.WriteByte(':')
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.SwitchStmt:
		buf.WriteString("SW(")
		if n.Init != nil {
			writeNormalizedASTSkeleton(buf, n.Init, importAliases)
		}
		if n.Tag != nil {
			writeNormalizedASTSkeleton(buf, n.Tag, importAliases)
		}
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.TypeSwitchStmt:
		buf.WriteString("TSW(")
		if n.Init != nil {
			writeNormalizedASTSkeleton(buf, n.Init, importAliases)
		}
		writeNormalizedASTSkeleton(buf, n.Assign, importAliases)
		buf.WriteByte(')')
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.SelectStmt:
		buf.WriteString("SELSTMT")
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
	case *ast.CaseClause:
		if len(n.List) == 0 {
			buf.WriteString("DEF:")
		} else {
			buf.WriteString("CASE(")
			writeExprSliceSkeleton(buf, n.List, importAliases)
			buf.WriteString("):")
		}
		for _, stmt := range n.Body {
			writeNormalizedASTSkeleton(buf, stmt, importAliases)
		}
	case *ast.CommClause:
		buf.WriteString("COMM(")
		if n.Comm != nil {
			writeNormalizedASTSkeleton(buf, n.Comm, importAliases)
		}
		buf.WriteString("):")
		for _, stmt := range n.Body {
			writeNormalizedASTSkeleton(buf, stmt, importAliases)
		}
	case *ast.ExprStmt:
		buf.WriteString("EXPR(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteString(");")
	case *ast.DeclStmt:
		buf.WriteString("DECL(")
		if gd, ok := n.Decl.(*ast.GenDecl); ok {
			buf.WriteString(gd.Tok.String())
			for _, sp := range gd.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok {
					fmt.Fprintf(buf, "#%d:", len(vs.Names))
					if vs.Type != nil {
						writeNormalizedASTSkeleton(buf, vs.Type, importAliases)
					}
					if len(vs.Values) > 0 {
						buf.WriteByte('=')
						writeExprSliceSkeleton(buf, vs.Values, importAliases)
					}
				}
			}
		}
		buf.WriteString(");")
	case *ast.DeferStmt:
		buf.WriteString("DEFER(")
		writeNormalizedASTSkeleton(buf, n.Call, importAliases)
		buf.WriteString(");")
	case *ast.GoStmt:
		buf.WriteString("GO(")
		writeNormalizedASTSkeleton(buf, n.Call, importAliases)
		buf.WriteString(");")
	case *ast.BranchStmt:
		buf.WriteString("BR[")
		buf.WriteString(n.Tok.String())
		if n.Label != nil {
			buf.WriteString(":L")
		}
		buf.WriteString("];")
	case *ast.IncDecStmt:
		buf.WriteString("INC[")
		buf.WriteString(n.Tok.String())
		buf.WriteString("](")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteString(");")
	case *ast.SendStmt:
		buf.WriteString("SEND(")
		writeNormalizedASTSkeleton(buf, n.Chan, importAliases)
		buf.WriteString("<-")
		writeNormalizedASTSkeleton(buf, n.Value, importAliases)
		buf.WriteString(");")
	case *ast.LabeledStmt:
		buf.WriteString("LBL:")
		writeNormalizedASTSkeleton(buf, n.Stmt, importAliases)
	case *ast.EmptyStmt:
		// ignore empty statement
	case *ast.BinaryExpr:
		buf.WriteString("BIN[")
		buf.WriteString(n.Op.String())
		buf.WriteString("](")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte(',')
		writeNormalizedASTSkeleton(buf, n.Y, importAliases)
		buf.WriteByte(')')
	case *ast.UnaryExpr:
		buf.WriteString("UN[")
		buf.WriteString(n.Op.String())
		buf.WriteString("](")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte(')')
	case *ast.CallExpr:
		buf.WriteString("CALL(")
		writeNormalizedASTSkeleton(buf, n.Fun, importAliases)
		buf.WriteByte('|')
		writeExprSliceSkeleton(buf, n.Args, importAliases)
		if n.Ellipsis.IsValid() {
			buf.WriteString("...")
		}
		buf.WriteByte(')')
	case *ast.SelectorExpr:
		if ident, ok := n.X.(*ast.Ident); ok {
			if impPath, isPkg := importAliases[ident.Name]; isPkg {
				buf.WriteString("PKG:")
				buf.WriteString(impPath)
				buf.WriteByte('.')
				buf.WriteString(n.Sel.Name)
				return
			}
		}
		buf.WriteString("SEL(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte('.')
		buf.WriteString(n.Sel.Name)
		buf.WriteByte(')')
	case *ast.IndexExpr:
		buf.WriteString("IDX(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte('[')
		writeNormalizedASTSkeleton(buf, n.Index, importAliases)
		buf.WriteString("])")
	case *ast.IndexListExpr:
		buf.WriteString("IDXL(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte('[')
		writeExprSliceSkeleton(buf, n.Indices, importAliases)
		buf.WriteString("])")
	case *ast.SliceExpr:
		buf.WriteString("SLICE(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte('[')
		if n.Low != nil {
			writeNormalizedASTSkeleton(buf, n.Low, importAliases)
		}
		buf.WriteByte(':')
		if n.High != nil {
			writeNormalizedASTSkeleton(buf, n.High, importAliases)
		}
		if n.Slice3 {
			buf.WriteByte(':')
			if n.Max != nil {
				writeNormalizedASTSkeleton(buf, n.Max, importAliases)
			}
		}
		buf.WriteString("])")
	case *ast.TypeAssertExpr:
		buf.WriteString("TA(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte('.')
		if n.Type != nil {
			writeNormalizedASTSkeleton(buf, n.Type, importAliases)
		} else {
			buf.WriteString("type")
		}
		buf.WriteByte(')')
	case *ast.StarExpr:
		buf.WriteString("STAR(")
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
		buf.WriteByte(')')
	case *ast.ParenExpr:
		// Unwrap redundant parens so (a + b) matches a + b structurally.
		writeNormalizedASTSkeleton(buf, n.X, importAliases)
	case *ast.CompositeLit:
		buf.WriteString("CLIT(")
		if n.Type != nil {
			writeNormalizedASTSkeleton(buf, n.Type, importAliases)
		}
		buf.WriteByte('{')
		writeExprSliceSkeleton(buf, n.Elts, importAliases)
		buf.WriteString("})")
	case *ast.KeyValueExpr:
		buf.WriteString("KV(")
		if ident, ok := n.Key.(*ast.Ident); ok {
			buf.WriteString("F:")
			buf.WriteString(ident.Name)
		} else {
			writeNormalizedASTSkeleton(buf, n.Key, importAliases)
		}
		buf.WriteByte(':')
		writeNormalizedASTSkeleton(buf, n.Value, importAliases)
		buf.WriteByte(')')
	case *ast.FuncLit:
		buf.WriteString("FLIT(")
		writeNormalizedASTSkeleton(buf, n.Type, importAliases)
		writeNormalizedASTSkeleton(buf, n.Body, importAliases)
		buf.WriteByte(')')
	case *ast.ArrayType:
		buf.WriteString("ARR[")
		if n.Len != nil {
			writeNormalizedASTSkeleton(buf, n.Len, importAliases)
		}
		buf.WriteByte(']')
		writeNormalizedASTSkeleton(buf, n.Elt, importAliases)
	case *ast.MapType:
		buf.WriteString("MAP[")
		writeNormalizedASTSkeleton(buf, n.Key, importAliases)
		buf.WriteByte(']')
		writeNormalizedASTSkeleton(buf, n.Value, importAliases)
	case *ast.ChanType:
		fmt.Fprintf(buf, "CHAN[%d]", n.Dir)
		writeNormalizedASTSkeleton(buf, n.Value, importAliases)
	case *ast.Ellipsis:
		buf.WriteString("ELL(")
		if n.Elt != nil {
			writeNormalizedASTSkeleton(buf, n.Elt, importAliases)
		}
		buf.WriteByte(')')
	case *ast.StructType:
		buf.WriteString("STRUCT{")
		if n.Fields != nil {
			writeFieldListSkeleton(buf, n.Fields, importAliases)
		}
		buf.WriteByte('}')
	case *ast.InterfaceType:
		buf.WriteString("IFACE{")
		if n.Methods != nil {
			writeFieldListSkeleton(buf, n.Methods, importAliases)
		}
		buf.WriteByte('}')
	case *ast.BasicLit:
		buf.WriteString("LIT:")
		buf.WriteString(n.Kind.String())
	case *ast.Ident:
		if goPredeclaredIdentNames[n.Name] {
			buf.WriteString("BI:")
			buf.WriteString(n.Name)
		} else if n.Name == "_" {
			buf.WriteString("BLANK")
		} else {
			buf.WriteString("ID")
		}
	default:
		fmt.Fprintf(buf, "NODE(%T)", node)
	}
}

func writeFieldListSkeleton(buf *strings.Builder, fl *ast.FieldList, importAliases map[string]string) {
	for i, field := range fl.List {
		if i > 0 {
			buf.WriteByte(',')
		}
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for j := 0; j < n; j++ {
			if j > 0 {
				buf.WriteByte(',')
			}
			writeNormalizedASTSkeleton(buf, field.Type, importAliases)
		}
	}
}

func writeExprSliceSkeleton(buf *strings.Builder, exprs []ast.Expr, importAliases map[string]string) {
	for i, e := range exprs {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeNormalizedASTSkeleton(buf, e, importAliases)
	}
}

func hashHelperSkeleton(fn *ast.FuncDecl, importAliases map[string]string) string {
	var buf strings.Builder
	buf.Grow(256)
	writeNormalizedASTSkeleton(&buf, fn, importAliases)
	sum := sha256.Sum256([]byte(buf.String()))
	return hex.EncodeToString(sum[:])
}

func collectHelperCloneOccurrences(fset *token.FileSet, filename, relFile string, src any) ([]helperCloneOccurrence, error) {
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	pkgDir := filepath.ToSlash(filepath.Dir(relFile))
	importAliases := buildFileImportAliases(f)
	var out []helperCloneOccurrence
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name == nil {
			continue
		}
		name := fn.Name.Name
		if name == "_" || name == "init" || ast.IsExported(name) {
			continue
		}
		stmts := countLogicalStatements(fn.Body)
		if stmts < minCrossPackageHelperCloneStmts {
			continue
		}
		out = append(out, helperCloneOccurrence{
			pkgDir:        pkgDir,
			relFile:       relFile,
			line:          fset.Position(fn.Pos()).Line,
			qualifiedName: formatQualifiedFuncName(fn),
			stmtCount:     stmts,
			hash:          hashHelperSkeleton(fn, importAliases),
		})
	}
	return out, nil
}

func evaluateCrossPackageHelperClones(occurrences []helperCloneOccurrence, allowlist map[string][]string) (violations []string, stale []string, liveCrossPkgGroups int) {
	byHash := make(map[string][]helperCloneOccurrence)
	for _, occ := range occurrences {
		byHash[occ.hash] = append(byHash[occ.hash], occ)
	}

	crossPkg := make(map[string][]helperCloneOccurrence)
	for hash, group := range byHash {
		pkgs := make(map[string]struct{}, len(group))
		for _, occ := range group {
			pkgs[occ.pkgDir] = struct{}{}
		}
		if len(pkgs) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			if group[i].pkgDir != group[j].pkgDir {
				return group[i].pkgDir < group[j].pkgDir
			}
			if group[i].qualifiedName != group[j].qualifiedName {
				return group[i].qualifiedName < group[j].qualifiedName
			}
			return group[i].relFile < group[j].relFile
		})
		crossPkg[hash] = group
	}
	liveCrossPkgGroups = len(crossPkg)

	hashes := make([]string, 0, len(crossPkg))
	for h := range crossPkg {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)

	for _, h := range hashes {
		group := crossPkg[h]
		allowedMembers, ok := allowlist[h]
		if !ok {
			parts := make([]string, 0, len(group))
			for _, occ := range group {
				parts = append(parts, fmt.Sprintf("%s:%d (%s, %d stmts)", occ.relFile, occ.line, occ.qualifiedName, occ.stmtCount))
			}
			violations = append(violations, fmt.Sprintf(
				"cross-package non-exported helper clone [%s] across %d occurrences: %s — extract shared helper instead of copy-pasting",
				h, len(group), strings.Join(parts, ", "),
			))
			continue
		}
		allowedSet := make(map[string]bool, len(allowedMembers))
		for _, m := range allowedMembers {
			allowedSet[m] = true
		}
		presentSet := make(map[string]bool, len(group))
		for _, occ := range group {
			mk := occ.memberKey()
			presentSet[mk] = true
			if !allowedSet[mk] {
				violations = append(violations, fmt.Sprintf(
					"cross-package helper clone [%s] expanded with new member %s (%s:%d, %d stmts) — extract shared helper instead of adding another copy",
					h, mk, occ.relFile, occ.line, occ.stmtCount,
				))
			}
		}
		for _, m := range allowedMembers {
			if !presentSet[m] {
				stale = append(stale, fmt.Sprintf(
					"knownCrossPackageHelperClones[%q] lists stale member %q (no longer present) — tighten ratchet by removing it",
					h, m,
				))
			}
		}
	}

	allowHashes := make([]string, 0, len(allowlist))
	for h := range allowlist {
		allowHashes = append(allowHashes, h)
	}
	sort.Strings(allowHashes)
	for _, h := range allowHashes {
		if _, exists := crossPkg[h]; !exists {
			stale = append(stale, fmt.Sprintf(
				"knownCrossPackageHelperClones[%q] is no longer a cross-package clone — tighten ratchet by removing this entry",
				h,
			))
		}
	}
	return violations, stale, liveCrossPkgGroups
}

func TestArchitectureCrossPackageHelperCloneGate(t *testing.T) {
	root := findRepoRoot(t)
	fset := token.NewFileSet()
	files := walkGoFiles(t, root, []string{"internal"}, false)
	if len(files) == 0 {
		t.Fatal("expected production Go files under internal/")
	}

	var occurrences []helperCloneOccurrence
	for _, abs := range files {
		rel := relSlash(root, abs)
		if strings.HasPrefix(rel, "internal/testutil/") {
			continue
		}
		found, err := collectHelperCloneOccurrences(fset, abs, rel, nil)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		occurrences = append(occurrences, found...)
	}

	violations, stale, liveGroups := evaluateCrossPackageHelperClones(occurrences, knownCrossPackageHelperClones)
	if len(violations) > 0 {
		t.Errorf("cross-package helper clone violation(s):\n  - %s", strings.Join(violations, "\n  - "))
	}
	if len(stale) > 0 {
		t.Errorf("stale knownCrossPackageHelperClones ratchet entry/entries (shrink-only):\n  - %s", strings.Join(stale, "\n  - "))
	}
	t.Logf("TestArchitectureCrossPackageHelperCloneGate: scanned %d non-exported helpers (>= %d stmts) across internal/, live cross-package clone groups=%d, ratchet entries=%d",
		len(occurrences), minCrossPackageHelperCloneStmts, liveGroups, len(knownCrossPackageHelperClones))

	t.Run("SelfTest", func(t *testing.T) {
		srcPkgA := `package pkga
import "strings"
func helperAlpha(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func ExportedIgnored(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func shortIgnored(x string) bool {
	return x != ""
}
`
		// Renamed identifiers, different string/char literals, aliased stdlib import -> identical AST skeleton.
		srcPkgB := `package pkgb
import str "strings"
func helperBeta(input string) bool {
	trimmed := str.TrimSpace(input)
	if trimmed == "none" {
		return false
	}
	for idx := 0; idx < len(trimmed); idx++ {
		ch := trimmed[idx]
		if ch < 'a' || ch > 'z' {
			return false
		}
	}
	return true
}
func ExportedIgnored(input string) bool {
	trimmed := str.TrimSpace(input)
	if trimmed == "none" {
		return false
	}
	for idx := 0; idx < len(trimmed); idx++ {
		ch := trimmed[idx]
		if ch < 'a' || ch > 'z' {
			return false
		}
	}
	return true
}
func distinctLogic(input string) int {
	n := len(input)
	if n == 0 {
		return 0
	}
	total := 0
	for _, r := range input {
		if r == '/' {
			total++
		}
	}
	return total
}
`
		srcPkgC := `package pkgc
import "strings"
func helperGamma(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" {
		return false
	}
	for k := 0; k < len(t); k++ {
		b := t[k]
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}
`
		tfset := token.NewFileSet()
		occA, err := collectHelperCloneOccurrences(tfset, "a.go", "internal/pkga/a.go", srcPkgA)
		if err != nil {
			t.Fatalf("parse pkgA: %v", err)
		}
		occB, err := collectHelperCloneOccurrences(tfset, "b.go", "internal/pkgb/b.go", srcPkgB)
		if err != nil {
			t.Fatalf("parse pkgB: %v", err)
		}
		occC, err := collectHelperCloneOccurrences(tfset, "c.go", "internal/pkgc/c.go", srcPkgC)
		if err != nil {
			t.Fatalf("parse pkgC: %v", err)
		}
		if len(occA) != 1 || len(occB) != 2 || len(occC) != 1 {
			t.Fatalf("unexpected collected counts: A=%d B=%d C=%d", len(occA), len(occB), len(occC))
		}
		if occA[0].hash != occB[0].hash || occA[0].hash != occC[0].hash {
			t.Fatalf("expected identical skeleton hashes across renamed/re-aliased clones: A=%s B=%s C=%s", occA[0].hash, occB[0].hash, occC[0].hash)
		}
		if occA[0].hash == occB[1].hash {
			t.Fatalf("expected structurally distinct helper to have a different skeleton hash")
		}

		cloneHash := occA[0].hash
		pair := append(append([]helperCloneOccurrence{}, occA...), occB...)

		// 1. Unlisted cross-package clone is rejected.
		v1, s1, g1 := evaluateCrossPackageHelperClones(pair, nil)
		if g1 != 1 || len(v1) != 1 || len(s1) != 0 {
			t.Fatalf("unlisted clone: got groups=%d violations=%v stale=%v", g1, v1, s1)
		}

		// 2. Exact ratchet allowlist passes cleanly.
		exactAllow := map[string][]string{
			cloneHash: {"internal/pkga:helperAlpha", "internal/pkgb:helperBeta"},
		}
		v2, s2, g2 := evaluateCrossPackageHelperClones(pair, exactAllow)
		if g2 != 1 || len(v2) != 0 || len(s2) != 0 {
			t.Fatalf("exact allowlist: got groups=%d violations=%v stale=%v", g2, v2, s2)
		}

		// 3. Expanding an allowlisted clone into a 3rd package is rejected.
		triple := append(append([]helperCloneOccurrence{}, pair...), occC...)
		v3, s3, _ := evaluateCrossPackageHelperClones(triple, exactAllow)
		if len(v3) != 1 || len(s3) != 0 {
			t.Fatalf("expanded clone: got violations=%v stale=%v", v3, s3)
		}

		// 4. Stale member in allowlist fails so ratchet strictly shrinks.
		overAllow := map[string][]string{
			cloneHash: {"internal/pkga:helperAlpha", "internal/pkgb:helperBeta", "internal/pkgc:helperGamma"},
		}
		v4, s4, _ := evaluateCrossPackageHelperClones(pair, overAllow)
		if len(v4) != 0 || len(s4) != 1 {
			t.Fatalf("stale member: got violations=%v stale=%v", v4, s4)
		}

		// 5. Resolved clone group left in allowlist fails as stale.
		v5, s5, g5 := evaluateCrossPackageHelperClones(occA, exactAllow)
		if g5 != 0 || len(v5) != 0 || len(s5) != 1 {
			t.Fatalf("resolved group stale check: got groups=%d violations=%v stale=%v", g5, v5, s5)
		}
	})
}
