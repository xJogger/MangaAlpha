package internal_test

import (
	"bytes"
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
	// Explicit driver / schema routing allowlist permitted to switch on raw Provider* enums.
	if matchesPkgPrefix(relFile, "internal/providercap") ||
		matchesPkgPrefix(relFile, "internal/scanner") ||
		matchesPkgPrefix(relFile, "internal/remotemount") ||
		matchesPkgPrefix(relFile, "internal/testutil") ||
		relFile == "internal/archive/reader_opener.go" ||
		relFile == "internal/ingest/providers.go" ||
		relFile == "internal/database/models.go" ||
		relFile == "internal/database/store.go" ||
		strings.HasPrefix(relFile, "internal/database/storage_") ||
		strings.HasPrefix(relFile, "internal/httpserver/admin") {
		return false
	}
	// Enforced upper business packages and database business files.
	for _, prefix := range []string{
		"internal/pipeline/",
		"internal/thumbnail/",
		"internal/extmeta/",
		"internal/kobo/",
		"internal/fswatch/",
		"internal/cd2watch/",
		"internal/bangumi/",
		"internal/maintenance/",
	} {
		if strings.HasPrefix(relFile, prefix) {
			return true
		}
	}
	if strings.HasPrefix(relFile, "internal/database/") {
		base := filepath.Base(relFile)
		if strings.HasPrefix(base, "retained_") ||
			strings.HasPrefix(base, "union") ||
			base == "duplicates_export.go" ||
			base == "regroup.go" ||
			base == "tracker.go" ||
			base == "schedules.go" ||
			base == "sweep_prefs.go" ||
			base == "watch_settings.go" ||
			base == "scoped_refresh.go" {
			return true
		}
	}
	return false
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
