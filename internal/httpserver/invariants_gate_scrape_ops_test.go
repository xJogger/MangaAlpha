package httpserver

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestInvariantsFeedbackAndIngestGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	listProdGoFiles := func(dir string) []string {
		t.Helper()
		var files []string
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
		if len(files) == 0 {
			t.Fatalf("expected non-empty production Go files in %s", dir)
		}
		return files
	}

	// 1. internal/httpserver/feedback_admin.go must never use ParseMultipartForm
	// (Android gomobile cannot spill multipart temp files into /tmp).
	feedbackAdminPath := filepath.Join(repoRoot, "internal", "httpserver", "feedback_admin.go")
	feedbackAdminRaw, err := os.ReadFile(feedbackAdminPath)
	if err != nil {
		t.Fatalf("read %s: %v", feedbackAdminPath, err)
	}
	if strings.Contains(string(feedbackAdminRaw), "ParseMultipartForm") {
		t.Fatalf("internal/httpserver/feedback_admin.go must not contain ParseMultipartForm")
	}
	fset := token.NewFileSet()
	feedbackAdminAST, err := parser.ParseFile(fset, feedbackAdminPath, feedbackAdminRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", feedbackAdminPath, err)
	}
	ast.Inspect(feedbackAdminAST, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == "ParseMultipartForm" {
			t.Fatalf("internal/httpserver/feedback_admin.go must not reference ParseMultipartForm")
		}
		return true
	})

	// 2. Non-test Go files in internal/feedback/ must never call os.Getenv or os.LookupEnv
	// (prevent container env tampering from hijacking the locked feedback endpoint).
	feedbackFiles := listProdGoFiles(filepath.Join(repoRoot, "internal", "feedback"))
	for _, path := range feedbackFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(raw)
		if strings.Contains(src, "os.Getenv") || strings.Contains(src, "os.LookupEnv") {
			t.Fatalf("%s must not call os.Getenv or os.LookupEnv", path)
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		osAliases := map[string]bool{}
		hasDotOS := false
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil || unquoted != "os" {
				continue
			}
			if imp.Name == nil {
				osAliases["os"] = true
			} else if imp.Name.Name == "." {
				hasDotOS = true
			} else if imp.Name.Name != "_" {
				osAliases[imp.Name.Name] = true
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && osAliases[x.Name] && (node.Sel.Name == "Getenv" || node.Sel.Name == "LookupEnv") {
					t.Fatalf("%s must not call %s.%s", path, x.Name, node.Sel.Name)
				}
			case *ast.Ident:
				if hasDotOS && (node.Name == "Getenv" || node.Name == "LookupEnv") {
					t.Fatalf("%s must not call os.%s via dot-import", path, node.Name)
				}
			}
			return true
		})
	}

	// 3. Non-test Go files in internal/ingest/ must never import internal/extmeta
	// (preserve one-way SeriesScraper interface decoupling).
	ingestFiles := listProdGoFiles(filepath.Join(repoRoot, "internal", "ingest"))
	for _, path := range ingestFiles {
		fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", path, err)
		}
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if unquoted == "github.com/xJogger/fake-komga-115/internal/extmeta" || strings.HasSuffix(unquoted, "/internal/extmeta") {
				t.Fatalf("%s must not import %s", path, unquoted)
			}
		}
	}

	// 4. internal/ingest/, internal/database/scoped_refresh.go, and internal/database/union*.go
	// must never invoke .DB().BeginTx( directly (all write transactions must go through Store.WithTx).
	beginTxTargets := append([]string(nil), ingestFiles...)
	beginTxTargets = append(beginTxTargets,
		filepath.Join(repoRoot, "internal", "database", "scoped_refresh.go"),
	)
	for _, pf := range parsePackageProdFiles(t, nil, "internal/database", "union") {
		beginTxTargets = append(beginTxTargets, pf.AbsPath)
	}
	for _, path := range beginTxTargets {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(raw), ".DB().BeginTx(") {
			t.Fatalf("%s must not call .DB().BeginTx( directly; use Store.WithTx", path)
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "BeginTx" {
				return true
			}
			innerCall, ok := sel.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			if innerSel, ok := innerCall.Fun.(*ast.SelectorExpr); ok && innerSel.Sel.Name == "DB" {
				t.Fatalf("%s must not call .DB().BeginTx( directly; use Store.WithTx", path)
			}
			return true
		})
	}

	// 5. internal/diagnostics/diagnostics.go reFeedbackCode must NOT use leading/trailing \b
	// word boundaries so underscore/symbol-concatenated MAFB codes (e.g. _MAFB-..._) are redacted.
	diagPath := filepath.Join(repoRoot, "internal", "diagnostics", "diagnostics.go")
	diagRaw, err := os.ReadFile(diagPath)
	if err != nil {
		t.Fatalf("read %s: %v", diagPath, err)
	}
	diagAST, err := parser.ParseFile(fset, diagPath, diagRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", diagPath, err)
	}
	foundReFeedbackCode := false
	foundReFeedbackCodeCompact := false
	ast.Inspect(diagAST, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "reFeedbackCode" && name.Name != "reFeedbackCodeCompact" {
				continue
			}
			if i >= len(spec.Values) {
				t.Fatalf("%s: %s has no initializer", diagPath, name.Name)
			}
			call, ok := spec.Values[i].(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				t.Fatalf("%s: %s must initialize via regexp.MustCompile(pattern)", diagPath, name.Name)
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s: %s pattern must be a string literal", diagPath, name.Name)
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s pattern: %v", diagPath, name.Name, err)
			}
			if strings.Contains(pattern, `\b`) {
				t.Fatalf("%s: %s must not contain \\b word boundaries (breaks _MAFB-..._ redaction): %q", diagPath, name.Name, pattern)
			}
			if name.Name == "reFeedbackCode" {
				foundReFeedbackCode = true
			} else {
				foundReFeedbackCodeCompact = true
			}
		}
		return true
	})
	if !foundReFeedbackCode || !foundReFeedbackCodeCompact {
		t.Fatalf("%s: expected both reFeedbackCode (%v) and reFeedbackCodeCompact (%v)", diagPath, foundReFeedbackCode, foundReFeedbackCodeCompact)
	}

	// 6. Union NSFW propagation in internal/database/union*.go must call enableBulk()
	// before executing both the UPDATE and fallback INSERT stub writes.
	extractFuncSource := func(path, funcName string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		localFset := token.NewFileSet()
		fileAST, err := parser.ParseFile(localFset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != funcName || fn.Body == nil {
				continue
			}
			start := localFset.Position(fn.Body.Pos()).Offset
			end := localFset.Position(fn.Body.End()).Offset
			if start >= 0 && end > start && end <= len(raw) {
				return string(raw[start:end])
			}
		}
		t.Fatalf("%s: function %s not found", path, funcName)
		return ""
	}
	dbNSFWFset := token.NewFileSet()
	dbProdFiles := parsePackageProdFiles(t, dbNSFWFset, "internal/database")
	checkUnionNSFWBulkGuard := func(funcName string) {
		t.Helper()
		pf, fn := findFuncDeclInParsedFiles(dbProdFiles, funcName)
		if pf == nil || fn == nil {
			t.Fatalf("internal/database: function %s not found", funcName)
		}
		relPath := pf.RelPath
		body := extractFuncBodySource(t, dbNSFWFset, pf, fn)
		checkWriteGuarded := func(guardToken, writeToken string) {
			t.Helper()
			guardIdx := strings.Index(body, guardToken)
			if guardIdx < 0 {
				t.Fatalf("%s (%s): missing NSFW pre-check token %q", relPath, funcName, guardToken)
			}
			writeIdx := strings.Index(body[guardIdx:], writeToken)
			if writeIdx < 0 {
				t.Fatalf("%s (%s): missing NSFW write %q after %q", relPath, funcName, writeToken, guardToken)
			}
			between := body[guardIdx : guardIdx+writeIdx]
			if !strings.Contains(between, "enableBulk()") {
				t.Fatalf("%s (%s): must invoke enableBulk() between %q and %q to prevent per-row shelf_revision trigger storms",
					relPath, funcName, guardToken, writeToken)
			}
		}
		checkWriteGuarded("if hasNSFWUpdate != 0", "UPDATE series_metadata SET is_nsfw=1")
		checkWriteGuarded("if hasNSFWStub != 0", "INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw")
	}
	checkUnionNSFWBulkGuard("inheritUnionMetadataForSeriesTxWithNSFW")
	checkUnionNSFWBulkGuard("inheritUnionMetadataScopedTx")

	// 7. internal/ingest/providers.go collect115Dirs must guard recursive disappearance deletion
	// with off-by-one-safe MaxRecursiveDirs truncation tracking and enforceDepthCap differentiation.
	providersPath := filepath.Join(repoRoot, "internal", "ingest", "providers.go")
	providersRaw, err := os.ReadFile(providersPath)
	if err != nil {
		t.Fatalf("read %s: %v", providersPath, err)
	}
	providersSrc := string(providersRaw)
	collect115Body := extractFuncSource(providersPath, "collect115Dirs")
	for _, want := range []string{
		"len(out)+1+len(queue) >= MaxRecursiveDirs",
		"truncated = true",
		"if entry.recursive && !truncated",
		"existing115ParentCIDsForFullRel(ctx, lib.ID, startRelPath, true, true)",
	} {
		if !strings.Contains(collect115Body, want) {
			t.Fatalf("internal/ingest/providers.go (collect115Dirs): missing recursive truncation/diff guard %q", want)
		}
	}
	for _, want := range []string{
		"existingParentCIDsInLocalScope(ctx context.Context, libraryID, relDir string, recursive, enforceDepthCap bool)",
		"existing115ParentCIDsForFullRel(ctx context.Context, libraryID, fullRel string, recursive, enforceDepthCap bool)",
		"if !enforceDepthCap ||",
		"if enforceDepthCap {",
	} {
		if !strings.Contains(providersSrc, want) {
			t.Fatalf("internal/ingest/providers.go: missing enforceDepthCap contract %q", want)
		}
	}

	// 8. Frontend FEEDBACK_CATEGORIES in 45-admin-settings-users.js must align 1:1 with
	// backend Category constants in internal/feedback/service.go (zero dead options such as 'feature').
	feedbackSvcPath := filepath.Join(repoRoot, "internal", "feedback", "service.go")
	feedbackSvcAST, err := parser.ParseFile(fset, feedbackSvcPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", feedbackSvcPath, err)
	}
	backendCats := map[string]bool{}
	for _, decl := range feedbackSvcAST.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			typeIdent, ok := vs.Type.(*ast.Ident)
			if !ok || typeIdent.Name != "Category" {
				continue
			}
			for i := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: unquote Category const: %v", feedbackSvcPath, err)
				}
				backendCats[val] = true
			}
		}
	}
	if len(backendCats) == 0 {
		t.Fatalf("%s: failed to extract backend Category constants", feedbackSvcPath)
	}

	uiFeedbackPath := filepath.Join(repoRoot, "internal", "httpserver", "static", "ui", "src", "45-admin-settings-users.js")
	uiFeedbackRaw, err := os.ReadFile(uiFeedbackPath)
	if err != nil {
		t.Fatalf("read %s: %v", uiFeedbackPath, err)
	}
	reCatsBlock := regexp.MustCompile(`const\s+FEEDBACK_CATEGORIES\s*=\s*\[([\s\S]*?)\];`)
	catsMatch := reCatsBlock.FindSubmatch(uiFeedbackRaw)
	if len(catsMatch) < 2 {
		t.Fatalf("%s: failed to locate const FEEDBACK_CATEGORIES = [...]", uiFeedbackPath)
	}
	reCatEntry := regexp.MustCompile(`\[\s*'([^']+)'\s*,`)
	entryMatches := reCatEntry.FindAllSubmatch(catsMatch[1], -1)
	if len(entryMatches) == 0 {
		t.Fatalf("%s: FEEDBACK_CATEGORIES contains no entries", uiFeedbackPath)
	}
	frontendCats := map[string]bool{}
	for _, m := range entryMatches {
		cat := string(m[1])
		if cat == "feature" {
			t.Fatalf("%s: FEEDBACK_CATEGORIES must not include dead option 'feature'", uiFeedbackPath)
		}
		if frontendCats[cat] {
			t.Fatalf("%s: duplicate category %q in FEEDBACK_CATEGORIES", uiFeedbackPath, cat)
		}
		frontendCats[cat] = true
	}
	if len(frontendCats) != len(backendCats) {
		t.Fatalf("FEEDBACK_CATEGORIES count mismatch: frontend=%v backend=%v", frontendCats, backendCats)
	}
	for cat := range backendCats {
		if !frontendCats[cat] {
			t.Fatalf("FEEDBACK_CATEGORIES missing backend category %q (frontend=%v, backend=%v)", cat, frontendCats, backendCats)
		}
	}
	for cat := range frontendCats {
		if !backendCats[cat] {
			t.Fatalf("FEEDBACK_CATEGORIES has unsupported category %q not in backend (frontend=%v, backend=%v)", cat, frontendCats, backendCats)
		}
	}
}

func TestInvariantScrapeEngineV2StaticGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Runtime CPUID gate on amd64 INT8 SIMD dispatch (docs/INVARIANTS.md §5.10):
	//    dot_int8_amd64.go must guard AVX2/SSSE3 behind cpu.X86.HasAVX2 / cpu.X86.HasSSSE3.
	dotAmd64Path := filepath.Join(repoRoot, "internal", "bangumi", "dot_int8_amd64.go")
	dotAmd64Raw, err := os.ReadFile(dotAmd64Path)
	if err != nil {
		t.Fatalf("read %s: %v", dotAmd64Path, err)
	}
	dotSrc := string(dotAmd64Raw)
	for _, needle := range []string{`"golang.org/x/sys/cpu"`, "cpu.X86.HasAVX2", "cpu.X86.HasSSSE3", "DotInt8Scalar"} {
		if !strings.Contains(dotSrc, needle) {
			t.Fatalf("%s must contain %s to guard SIMD dispatch on non-AVX2 CPUs", dotAmd64Path, needle)
		}
	}

	// 2. Pure embedded 1B/MASM v2 asset boundary: crosslingual_dict.go, phonetic.go, and
	//    micro_engine.go must use //go:embed and NEVER read external hot-override files or env vars.
	embedTargets := []struct {
		rel      string
		needEmb  bool
		embAsset string
	}{
		{"internal/bangumi/crosslingual_dict.go", true, "//go:embed assets/bgm_crosslingual_v2.bin.gz"},
		{"internal/bangumi/phonetic.go", true, "//go:embed assets/cjk_phonetic_v2.bin.gz"},
		{"internal/bangumi/micro_engine.go", true, "//go:embed assets/scrape_micro_v2.masm"},
		{"internal/bangumi/micro_engine_v2.go", false, ""},
	}
	fset := token.NewFileSet()
	for _, target := range embedTargets {
		full := filepath.Join(repoRoot, filepath.FromSlash(target.rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", target.rel, err)
		}
		src := string(raw)
		if target.needEmb && !strings.Contains(src, target.embAsset) {
			t.Fatalf("%s must embed %s (zero external hot-override files)", target.rel, target.embAsset)
		}
		for _, forbidden := range []string{"os.ReadFile", "os.Open", "os.Getenv", "os.LookupEnv"} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s must not call %s (pure embedded 1B/MASM v2 contract)", target.rel, forbidden)
			}
		}
		fileAST, err := parser.ParseFile(fset, full, raw, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", target.rel, err)
		}
		for _, imp := range fileAST.Imports {
			if unquoted, uErr := strconv.Unquote(imp.Path.Value); uErr == nil && unquoted == "os" {
				t.Fatalf("%s must not import os (pure embedded 1B/MASM v2 contract)", target.rel)
			}
		}
	}

	// 3. Zero GitHub Actions schedule/cron triggers across .github/workflows/*.yml|*.yaml.
	wfDir := filepath.Join(repoRoot, ".github", "workflows")
	if entries, err := os.ReadDir(wfDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yml") && !strings.HasSuffix(e.Name(), ".yaml")) {
				continue
			}
			wfPath := filepath.Join(wfDir, e.Name())
			raw, err := os.ReadFile(wfPath)
			if err != nil {
				t.Fatalf("read %s: %v", wfPath, err)
			}
			for lineNo, line := range strings.Split(string(raw), "\n") {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				lower := strings.ToLower(trimmed)
				if strings.HasPrefix(lower, "schedule:") || strings.HasPrefix(lower, "- cron:") || strings.HasPrefix(lower, "cron:") {
					t.Fatalf("%s:%d must not define schedule/cron triggers in GitHub Actions: %s", wfPath, lineNo+1, trimmed)
				}
			}
		}
	}

	// 4. Invariants ledger must document §5.10 ScrapeEngine v2 contract.
	invText := readAllInvariantsDocs(t)
	if !strings.Contains(invText, "### 5.10") {
		t.Fatalf("invariants ledger must contain ### 5.10 section for ScrapeEngine v2 contract")
	}
}

func TestInvariantV45WaveAAndWaveBGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	// 1. §5.11 Kobo device-side dismissed items contract:
	//    kobo.go must register DELETE /v1/library/{itemID}, override delete_entitlement in both modes,
	//    and return 204 (never 404) on missing items in koboDeleteEntitlement.
	koboSrc := readRel("internal/httpserver/kobo.go")
	for _, want := range []string{
		`r.Delete("/v1/library/{itemID}", s.koboDeleteEntitlement)`,
		`resources["delete_entitlement"] = base + "/v1/library/{RevisionId}"`,
		`w.WriteHeader(http.StatusNoContent)`,
	} {
		if !strings.Contains(koboSrc, want) {
			t.Fatalf("internal/httpserver/kobo.go missing §5.11 contract %q", want)
		}
	}
	koboDBSrc := readRel("internal/database/kobo.go")
	if !strings.Contains(koboDBSrc, "ON CONFLICT(device_id,item_type,item_id) DO NOTHING") {
		t.Fatal("internal/database/kobo.go DismissKoboDeviceItems must use ON CONFLICT DO NOTHING (§5.11)")
	}
	foundRegroupDismissed := false
	for _, pf := range parsePackageProdFiles(t, nil, "internal/database", "union") {
		if strings.Contains(string(pf.Raw), "INSERT INTO kobo_device_dismissed_items(") {
			foundRegroupDismissed = true
			break
		}
	}
	if !foundRegroupDismissed {
		t.Fatal("internal/database/union*.go moveUnionRegroupState must migrate kobo_device_dismissed_items (§5.11)")
	}

	// 2. §5.12 Self-updater 3-tier discovery isolation, zero-PII UA & zero Windows system proxy reading:
	updaterSrc := readRel("internal/updater/updater.go")
	for _, want := range []string{
		`DefaultMirrorLatestURL        = "https://malpha.cc/releases/latest.json"`,
		`func isAllowedMirrorURL(`,
		`func isAllowedUpdateURL(`,
		`func (s *Service) userAgent() string`,
		`func releaseTagAPIURL(`,
	} {
		if !strings.Contains(updaterSrc, want) {
			t.Fatalf("internal/updater/updater.go missing §5.12 contract %q", want)
		}
	}
	for _, forbidden := range []string{"golang.org/x/sys/windows/registry", "Internet Settings", "WinHttpGetIEProxyConfigForCurrentUser", "ProxyFromEnvironment", "MangaAlpha-Updater/"} {
		if strings.Contains(updaterSrc, forbidden) {
			t.Fatalf("internal/updater/updater.go must not contain forbidden pattern %q (§5.12)", forbidden)
		}
	}
	// Ensure malpha.cc is never added into allowedUpdateHosts or isAllowedUpdateURL download host whitelist.
	fset := token.NewFileSet()
	updAST, err := parser.ParseFile(fset, filepath.Join(repoRoot, "internal", "updater", "updater.go"), updaterSrc, 0)
	if err != nil {
		t.Fatalf("parse updater.go: %v", err)
	}
	for _, decl := range updAST.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if name.Name != "allowedUpdateHosts" {
						continue
					}
					start := fset.Position(vs.Pos()).Offset
					end := fset.Position(vs.End()).Offset
					if start >= 0 && end > start && end <= len(updaterSrc) {
						if strings.Contains(strings.ToLower(updaterSrc[start:end]), "malpha.cc") {
							t.Fatal("allowedUpdateHosts must never whitelist malpha.cc for binary/checksum downloads (§5.12)")
						}
					}
				}
			}
			continue
		}
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "isAllowedUpdateURL" || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Body.Pos()).Offset
		end := fset.Position(fn.Body.End()).Offset
		if start >= 0 && end > start && end <= len(updaterSrc) {
			if strings.Contains(strings.ToLower(updaterSrc[start:end]), "malpha.cc") {
				t.Fatal("isAllowedUpdateURL must never whitelist malpha.cc for binary/checksum downloads (§5.12)")
			}
		}
	}

	// 3. §5.13 Sweep prefs & schedules strict decoupling + WithTx + zero REPLACE INTO:
	sweepPrefsSrc := readRel("internal/database/sweep_prefs.go")
	if !strings.Contains(sweepPrefsSrc, "s.WithTx(") || !strings.Contains(sweepPrefsSrc, "ON CONFLICT(library_id) DO UPDATE") {
		t.Fatal("internal/database/sweep_prefs.go must use Store.WithTx and ON CONFLICT DO UPDATE (§5.13)")
	}
	if strings.Contains(sweepPrefsSrc, "library_schedules") || strings.Contains(strings.ToUpper(sweepPrefsSrc), "REPLACE INTO") {
		t.Fatal("internal/database/sweep_prefs.go must remain decoupled from library_schedules and forbid REPLACE INTO (§5.13)")
	}
	schedulesSrc := readRel("internal/database/schedules.go")
	if strings.Contains(schedulesSrc, "library_sweep_prefs") {
		t.Fatal("internal/database/schedules.go must remain decoupled from library_sweep_prefs (§5.13)")
	}

	// 4. §5.13 Mixed union cover extraction filters by first-book winning physical layer provider
	//    and enforces runtime archive.WithLocalReplicaOnly to prevent remote failover:
	batchSrc := readRel("internal/thumbnail/batch.go")
	for _, want := range []string{
		"StartMissingUnboundFiltered(",
		"selectMissingUnboundFiltered(",
		"FROM union_book_sources ubs",
		"INDEXED BY idx_books_series_eff_number",
		"ORDER BY ubs.priority ASC",
		"archive.WithLocalReplicaOnly(",
		"archive.ErrLocalReplicaUnavailable",
	} {
		if !strings.Contains(batchSrc, want) {
			t.Fatalf("internal/thumbnail/batch.go missing §5.13 mixed-union filter contract %q", want)
		}
	}
	archiveSvcSrc := readRel("internal/archive/service.go")
	archiveOpenerSrc := readRel("internal/archive/reader_opener.go")
	if !strings.Contains(archiveSvcSrc, "func WithLocalReplicaOnly(") || !strings.Contains(archiveSvcSrc, "ErrLocalReplicaUnavailable") ||
		!strings.Contains(archiveOpenerSrc, "localReplicaOnlyFromContext(ctx)") {
		t.Fatal("internal/archive must enforce WithLocalReplicaOnly in both resolveCandidates and openBookReaderAtWithSize (§5.13)")
	}

	// 5. §5.13 Pipeline StartSweep is decoupled from library_schedules and offline index absence does not skip Stage 4 covers:
	pipeSrc := readRel("internal/pipeline/manager.go")
	for _, want := range []string{
		"func (m *Manager) StartSweep(",
		"sweepCoverApplicability(",
		"runAndWaitCoverFiltered(",
	} {
		if !strings.Contains(pipeSrc, want) {
			t.Fatalf("internal/pipeline/manager.go missing §5.13 sweep contract %q", want)
		}
	}

	// 6. §6.9 Bubble Worker single-inference timeout stays locked at 6000ms:
	bubbleSvcSrc := readRel("web/reader/host/BubbleDetectionService.ts")
	if !strings.Contains(bubbleSvcSrc, "const STICKER_WORKER_TIMEOUT_MS = 6000;") {
		t.Fatal("web/reader/host/BubbleDetectionService.ts must define STICKER_WORKER_TIMEOUT_MS = 6000 (§6.9)")
	}

	// 7. Invariants ledger must document §5.11, §5.12, §5.13, and §6.9 sections.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{"### 5.11", "### 5.12", "### 5.13", "### 6.9"} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required Wave A/B invariant documentation %q", needle)
		}
	}
}

func TestInvariantReleaseSigningAndSignedMirrorGate(t *testing.T) {
	repoRoot := invariantsRepoRoot(t)
	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	// 1. Domain 3 signed accelerated mirror (internal/updater/signed_mirror.go) must stay
	//    strictly isolated from Domain 2, enforce isAllowedSignedDownloadMirrorURL, require
	//    releasesig.Verify, and enforce DL-1 asset policy (<= 160 MiB).
	signedMirrorPath := filepath.Join(repoRoot, "internal", "updater", "signed_mirror.go")
	signedMirrorSrc := readRel("internal/updater/signed_mirror.go")
	for _, want := range []string{
		`DefaultSignedDownloadMirrorBaseURL = "https://dl.malpha.cc"`,
		`func isAllowedSignedDownloadMirrorURL(`,
		`strings.EqualFold(host, "dl.malpha.cc")`,
		`releasesig.Verify(`,
		`releasesig.ValidateMirrorAssetName(`,
		`releasesig.MaxMirrorAssetBytes`,
	} {
		if !strings.Contains(signedMirrorSrc, want) {
			t.Fatalf("internal/updater/signed_mirror.go missing §5.12 Domain 3 contract %q", want)
		}
	}
	for _, pat := range []string{
		`autoCheckTimeout\s*=\s*55\s*\*\s*time\.Second`,
		`signedMirrorProbeTimeout\s*=\s*6\s*\*\s*time\.Second`,
	} {
		if !regexp.MustCompile(pat).MatchString(signedMirrorSrc) {
			t.Fatalf("internal/updater/signed_mirror.go missing §5.12 timeout budget pattern %q", pat)
		}
	}
	fset := token.NewFileSet()
	mirrorAST, err := parser.ParseFile(fset, signedMirrorPath, signedMirrorSrc, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", signedMirrorPath, err)
	}
	var foundAllowedMirrorFn, foundVerifyCall bool
	ast.Inspect(mirrorAST, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncDecl:
			if node.Recv == nil && node.Name != nil && node.Name.Name == "isAllowedSignedDownloadMirrorURL" && node.Body != nil {
				foundAllowedMirrorFn = true
				start := fset.Position(node.Body.Pos()).Offset
				end := fset.Position(node.Body.End()).Offset
				body := signedMirrorSrc[start:end]
				if !strings.Contains(body, `"dl.malpha.cc"`) {
					t.Fatal("isAllowedSignedDownloadMirrorURL must explicitly pin dl.malpha.cc (§5.12)")
				}
				if strings.Contains(body, `"malpha.cc"`) {
					t.Fatal("isAllowedSignedDownloadMirrorURL must never allow bare malpha.cc (§5.12)")
				}
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "releasesig" && sel.Sel.Name == "Verify" {
					foundVerifyCall = true
				}
			}
		}
		return true
	})
	if !foundAllowedMirrorFn {
		t.Fatal("internal/updater/signed_mirror.go missing func isAllowedSignedDownloadMirrorURL (§5.12)")
	}
	if !foundVerifyCall {
		t.Fatal("internal/updater/signed_mirror.go must call releasesig.Verify (§5.12)")
	}

	// 2. internal/releasesig production files: pure stdlib, zero func init(), zero file/network I/O,
	//    exact production key ma-rel-2026-01, and zero synthetic test keys.
	rsFiles := parsePackageProdFiles(t, fset, "internal/releasesig")
	forbiddenImports := map[string]bool{
		"os": true, "os/exec": true, "net": true, "net/http": true, "io/fs": true, "path/filepath": true,
	}
	var foundProdKeyID, foundProdPubKey bool
	const syntheticGoldenPubHex = "2eaea15957367b91cffeebc9c645a7c4d3b0a2001a59e887db127d3b397b9adf"
	for _, pf := range rsFiles {
		src := string(pf.Raw)
		if strings.Contains(strings.ToLower(src), syntheticGoldenPubHex) {
			t.Fatalf("%s must never embed synthetic test public key (§5.12)", pf.RelPath)
		}
		if strings.Contains(src, `ProductionKeyID = "ma-rel-2026-01"`) {
			foundProdKeyID = true
		}
		if strings.Contains(src, `ProductionPublicKeyHex = "0df87567b3446ab2f4f424d2bcc30b67f34a53cd1802f513b7f69f1b29be9ac1"`) {
			foundProdPubKey = true
		}
		for _, imp := range pf.AST.Imports {
			unquoted, uErr := strconv.Unquote(imp.Path.Value)
			if uErr != nil {
				continue
			}
			if forbiddenImports[unquoted] || strings.Contains(unquoted, ".") {
				t.Fatalf("%s must remain pure in-memory Go stdlib (forbidden import %q, §5.12)", pf.RelPath, unquoted)
			}
		}
		for _, decl := range pf.AST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "init" {
				t.Fatalf("%s must not declare func init() (§5.12)", pf.RelPath)
			}
		}
	}
	if !foundProdKeyID || !foundProdPubKey {
		t.Fatalf("internal/releasesig missing production key constants (keyID=%v pubKey=%v, §5.12)", foundProdKeyID, foundProdPubKey)
	}

	// 3. cmd/releasesign/main.go must use MA_RELEASE_SIGNING_ED25519_KEY, never FK115_* prefix,
	//    and never expose a plaintext --key CLI flag.
	cliSrc := readRel("cmd/releasesign/main.go")
	if !strings.Contains(cliSrc, `DefaultSigningKeyEnv = "MA_RELEASE_SIGNING_ED25519_KEY"`) {
		t.Fatal("cmd/releasesign/main.go must define DefaultSigningKeyEnv = \"MA_RELEASE_SIGNING_ED25519_KEY\" (§5.12)")
	}
	if strings.Contains(cliSrc, "FK115_") {
		t.Fatal("cmd/releasesign/main.go must not use FK115_* env var names (§5.12)")
	}
	if strings.Contains(cliSrc, `fs.String("key",`) {
		t.Fatal("cmd/releasesign/main.go must never expose a plaintext --key CLI flag (§5.12)")
	}
}

func TestInvariantsBangumiAndMultiDBLedgerGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	// 1. §2.8 five-database ledger shard must preserve heading and key anchors.
	shard02 := readRel("docs/invariants/02-sqlite-tx-and-multi-db-schemas.md")
	for _, needle := range []string{
		"### 2.8",
		"idx_zip_indexes_summary",
		"idx_bgm_subject_relations_rel",
		"preloadChildTankobonIDs",
		"_repair_ids",
		"unloadSource",
	} {
		if !strings.Contains(shard02, needle) {
			t.Fatalf("docs/invariants/02-sqlite-tx-and-multi-db-schemas.md missing §2.8 anchor %q", needle)
		}
	}

	// 2. §5.16 Bangumi async upgrade / lock-order shard must preserve heading and key anchors.
	shard05 := readRel("docs/invariants/05-scrape-cjk-extmeta-and-netguard.md")
	for _, needle := range []string{
		"### 5.16",
		"mountAndScheduleUpgradeIfNeeded",
		"WaitForBackgroundTasks",
		"preloadChildTankobonIDs",
		"ftsReadMu",
	} {
		if !strings.Contains(shard05, needle) {
			t.Fatalf("docs/invariants/05-scrape-cjk-extmeta-and-netguard.md missing §5.16 anchor %q", needle)
		}
	}

	// 3. §5.16 NewArchiveIndex and openExistingIfPresent must mount read-only via
	//    mountAndScheduleUpgradeIfNeeded and NEVER call synchronous upgrade helpers.
	fset := token.NewFileSet()
	archiveFiles := parsePackageProdFiles(t, fset, "internal/bangumi", "archive_")
	forbiddenStartupCalls := map[string]bool{
		"upgradeExistingIndexIfNeeded":  true,
		"executeLocalUpgradeTwoPhase":   true,
		"runLocalArchiveUpgradeWrite":   true,
		"upgradeArchiveTerms":           true,
		"upgradeArchiveRelationsSchema": true,
	}
	checkStartupFn := func(fnName string, wantRecv bool) {
		t.Helper()
		pf, target := findFuncDeclWithRecvInParsedFiles(archiveFiles, fnName, wantRecv)
		if target == nil || pf == nil {
			t.Fatalf("internal/bangumi/archive_*.go: %s not found", fnName)
		}
		calledMount := false
		ast.Inspect(target.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if node.Sel.Name == "mountAndScheduleUpgradeIfNeeded" {
					calledMount = true
				}
				if forbiddenStartupCalls[node.Sel.Name] {
					t.Fatalf("%s: %s must not synchronously call %s (§5.16)", pf.RelPath, fnName, node.Sel.Name)
				}
			case *ast.Ident:
				if forbiddenStartupCalls[node.Name] {
					t.Fatalf("%s: %s must not synchronously reference %s (§5.16)", pf.RelPath, fnName, node.Name)
				}
			}
			return true
		})
		if !calledMount {
			t.Fatalf("%s: %s must call mountAndScheduleUpgradeIfNeeded (§5.16)", pf.RelPath, fnName)
		}
	}
	checkStartupFn("NewArchiveIndex", false)
	checkStartupFn("openExistingIfPresent", true)

	// 4. §2.8 / §5.16 Walk all production Go files in internal/bangumi/ (excluding *_test.go):
	//    - forbid correlated EXISTS(...) subqueries referencing bgm_subject_relations / related_subject_id
	//    - forbid looping single-row DELETE FROM bgm_terms WHERE subject_id = ?
	//    - verify preloadChildTankobonIDs, idx_bgm_subject_relations_rel, _repair_ids, and ftsReadMu remain intact.
	bangumiDir := filepath.Join(repoRoot, "internal", "bangumi")
	entries, err := os.ReadDir(bangumiDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", bangumiDir, err)
	}
	existsSubqueryRe := regexp.MustCompile(`(?i)\bexists\s*\(`)
	singleRowBgmTermsDelRe := regexp.MustCompile(`(?i)delete\s+from\s+bgm_terms\s+where\s+subject_id\s*=`)

	var (
		prodFiles        int
		foundPreloadDecl bool
		preloadCalls     int
		foundRevIdx      bool
		foundRepairIDs   bool
		foundFTSReadMu   bool
	)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		prodFiles++
		filePath := filepath.Join(bangumiDir, entry.Name())
		fileAST, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if node.Name != nil && node.Name.Name == "preloadChildTankobonIDs" {
					foundPreloadDecl = true
				}
			case *ast.CallExpr:
				if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "preloadChildTankobonIDs" {
					preloadCalls++
				}
			case *ast.Ident:
				if node.Name == "ftsReadMu" {
					foundFTSReadMu = true
				}
			case *ast.BasicLit:
				if node.Kind != token.STRING {
					return true
				}
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				lower := strings.ToLower(val)
				if existsSubqueryRe.MatchString(val) &&
					(strings.Contains(lower, "bgm_subject_relations") || strings.Contains(lower, "related_subject_id")) {
					pos := fset.Position(node.Pos())
					t.Fatalf("internal/bangumi/%s:%d must not use correlated EXISTS subquery on bgm_subject_relations/related_subject_id (§2.8/§5.16)",
						entry.Name(), pos.Line)
				}
				if singleRowBgmTermsDelRe.MatchString(val) {
					pos := fset.Position(node.Pos())
					t.Fatalf("internal/bangumi/%s:%d must not delete bgm_terms with single-row subject_id equality (use _repair_ids temp table, §2.8)",
						entry.Name(), pos.Line)
				}
				if strings.Contains(lower, "idx_bgm_subject_relations_rel") {
					foundRevIdx = true
				}
				if strings.Contains(lower, "_repair_ids") {
					foundRepairIDs = true
				}
			}
			return true
		})
	}
	if prodFiles == 0 {
		t.Fatal("expected production Go files in internal/bangumi/")
	}
	if !foundPreloadDecl || preloadCalls < 2 {
		t.Fatalf("internal/bangumi/ must declare preloadChildTankobonIDs (%v) and invoke it across archive & FTS paths (calls=%d, want >=2)",
			foundPreloadDecl, preloadCalls)
	}
	if !foundRevIdx {
		t.Fatal("internal/bangumi/ must retain idx_bgm_subject_relations_rel reverse index (§2.8/§5.16)")
	}
	if !foundRepairIDs {
		t.Fatal("internal/bangumi/ must retain _repair_ids single-pass bgm_terms cleanup (§2.8)")
	}
	if !foundFTSReadMu {
		t.Fatal("internal/bangumi/ must retain ftsReadMu read/write fence (§5.16)")
	}
}

func normalizeCommentBlockText(raw string) string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(text, "/*") {
		text = strings.TrimPrefix(text, "/*")
		text = strings.TrimSuffix(text, "*/")
	}
	lines := strings.Split(text, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "//") {
			s = strings.TrimSpace(strings.TrimLeft(s, "/"))
		} else {
			s = strings.TrimSpace(strings.TrimLeft(s, "*"))
		}
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

func truncateCommentSnippet(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

var (
	reInvariantAnchorStrict = regexp.MustCompile(`^INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)`)
	reInvariantSectionRef   = regexp.MustCompile(`§(\d+\.\d+)`)
	highRiskCommentPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bhas\s+no\s+index\b|\bunindexed\s+correlated\b|correlated\s+(?:EXISTS\s+)?subquer(?:y|ies)|\bfull[- ]table\s+(?:FTS5\s+)?integrity-check\b|无索引|没有索引|degrades\s+to\s+O\(|\bO\(N\s*[*x×]\s*M\)`),
		regexp.MustCompile(`(?i)\b(?:strict|global|fixed)\s+lock\s+order\b|\block\s+order\s*:|全局锁序|严格(?:全局)?锁序|加锁顺序`),
		regexp.MustCompile(`(?i)\bMUST\s+NEVER\s+be\s+(?:added|serialized|persisted|exposed)\b|\bmust\s+NEVER\s+import\b|\bmust\s+NOT\s+feed\s+uncolored\b|严禁(?:反向)?导入|严禁(?:加入|写入)明文|严禁在启动主线程`),
		regexp.MustCompile(`(?i)PRAGMA\s+temp_store_directory|PRAGMA\s+foreign_keys\s*=\s*OFF|symmetrically\s+quantized\s+into\s*\[-127,\s*127\]|unlock\s+immediately\s+before\s+heavy\s+inference|\bimmutable=1\b.{0,100}\bunloadSource\b|\bunloadSource\b.{0,100}\bimmutable=1\b`),
	}
)

var (
	invariantAnchorScanRoots = []string{
		"cmd",
		"internal",
		"mobile",
		"web/reader/host",
		"android/app/src/main",
		"android/app/src/standard",
		"android/app/src/eink",
	}
	invariantAnchorAllowedExts = map[string]bool{
		".go":   true,
		".ts":   true,
		".tsx":  true,
		".js":   true,
		".kt":   true,
		".java": true,
		".cpp":  true,
		".h":    true,
	}
	invariantAnchorSkipPathSegments = []string{
		"/testdata/",
		"/build/",
		"/node_modules/",
		"/static/reader/",
		"/static/reader_dist/",
	}
	invariantAnchorSkipExactFiles = map[string]bool{
		"internal/httpserver/static/ui/app.js":         true,
		"android/app/src/main/jni/stb_image_resize2.h": true,
	}
)

func isInvariantAnchorProductionFile(relSlash string) bool {
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	inRoot := false
	for _, root := range invariantAnchorScanRoots {
		if strings.HasPrefix(relSlash, root+"/") {
			inRoot = true
			break
		}
	}
	if !inRoot {
		return false
	}
	wrapped := "/" + relSlash + "/"
	for _, seg := range invariantAnchorSkipPathSegments {
		if strings.Contains(wrapped, seg) {
			return false
		}
	}
	name := filepath.Base(filepath.FromSlash(relSlash))
	if strings.HasSuffix(name, "_test.go") ||
		strings.HasSuffix(name, ".test.js") ||
		strings.HasSuffix(name, ".test.ts") ||
		strings.HasSuffix(name, ".test.cjs") {
		return false
	}
	if invariantAnchorSkipExactFiles[relSlash] {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	return invariantAnchorAllowedExts[ext]
}

func extractSourceCommentBlocks(relPath string, src []byte) []sourceCommentBlock {
	if len(src) == 0 {
		return nil
	}
	ext := strings.ToLower(filepath.Ext(relPath))
	if ext == ".go" {
		return extractGoCommentBlocks(relPath, src)
	}
	return extractCLikeCommentBlocks(string(src), ext)
}

func countSourceInvariantAnchors(relPath string, src []byte) map[string]int {
	counts := make(map[string]int)
	for _, blk := range extractSourceCommentBlocks(relPath, src) {
		norm := normalizeCommentBlockText(blk.text)
		if norm == "" {
			continue
		}
		searchFrom := 0
		for {
			idx := strings.Index(norm[searchFrom:], "INVARIANT(")
			if idx < 0 {
				break
			}
			pos := searchFrom + idx
			match := reInvariantAnchorStrict.FindString(norm[pos:])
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
	return counts
}

func validateSourceCommentAnchors(relPath string, src []byte, validSections map[string]bool) (int, []string) {
	return validateSourceCommentAnchorsWithOptions(relPath, src, validSections, false)
}

func validateSourceCommentAnchorsWithOptions(relPath string, src []byte, validSections map[string]bool, isPassSealed bool) (int, []string) {
	blocks := extractSourceCommentBlocks(relPath, src)

	anchoredBlocks := 0
	var errs []string
	for _, blk := range blocks {
		norm := normalizeCommentBlockText(blk.text)
		if norm == "" {
			continue
		}

		blockHasValidAnchor := false
		blockHasAnchorError := false

		if strings.Contains(norm, "INVARIANT（") {
			blockHasAnchorError = true
			errs = append(errs, fmt.Sprintf("%s:%d invalid INVARIANT anchor uses fullwidth parenthesis: %s",
				relPath, blk.startLine, truncateCommentSnippet(norm, 160)))
		}

		searchFrom := 0
		for {
			idx := strings.Index(norm[searchFrom:], "INVARIANT(")
			if idx < 0 {
				break
			}
			pos := searchFrom + idx
			match := reInvariantAnchorStrict.FindString(norm[pos:])
			if match == "" {
				blockHasAnchorError = true
				errs = append(errs, fmt.Sprintf("%s:%d malformed INVARIANT(...) anchor syntax (expected INVARIANT(§X.Y[, §A.B])): %s",
					relPath, blk.startLine, truncateCommentSnippet(norm[pos:], 120)))
				searchFrom = pos + len("INVARIANT(")
				continue
			}
			if isPassSealed {
				blockHasAnchorError = true
				errs = append(errs, fmt.Sprintf("%s:%d file is covered by a pass seal and must not contain %s (mutual exclusion)",
					relPath, blk.startLine, match))
				searchFrom = pos + len(match)
				continue
			}
			allRefsValid := true
			for _, ref := range reInvariantSectionRef.FindAllStringSubmatch(match, -1) {
				secID := ref[1]
				if !validSections[secID] {
					allRefsValid = false
					blockHasAnchorError = true
					errs = append(errs, fmt.Sprintf("%s:%d INVARIANT anchor %s references non-existent section §%s not found in docs/invariants/*.md",
						relPath, blk.startLine, match, secID))
				}
			}
			if allRefsValid {
				blockHasValidAnchor = true
			}
			searchFrom = pos + len(match)
		}

		if blockHasValidAnchor && !blockHasAnchorError {
			anchoredBlocks++
			continue
		}
		if blockHasAnchorError {
			continue
		}

		for _, pat := range highRiskCommentPatterns {
			if pat.MatchString(norm) {
				errs = append(errs, fmt.Sprintf("%s:%d high-risk cross-module comment must register in docs/invariants/ and carry INVARIANT(§X.Y): %s",
					relPath, blk.startLine, truncateCommentSnippet(norm, 180)))
				break
			}
		}
	}
	return anchoredBlocks, errs
}

func TestInvariantSourceCommentAnchorsGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Collect all real ### X.Y section IDs from docs/invariants/*.md.
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	shardEntries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	sectionStartRe := regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	validSections := make(map[string]bool)
	for _, entry := range shardEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(shardsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read shard %s: %v", entry.Name(), err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		for _, line := range strings.Split(text, "\n") {
			if m := sectionStartRe.FindStringSubmatch(line); m != nil {
				validSections[m[1]] = true
			}
		}
	}
	if len(validSections) == 0 {
		t.Fatalf("expected non-empty sections in docs/invariants/*.md, got 0")
	}

	// 2. Built-in in-memory positive & negative self-tests for both Go and C-like lexers.
	selfTestCases := []struct {
		name          string
		relPath       string
		src           string
		wantAnchored  int
		wantErr       bool
		wantErrSubstr string
	}{
		{
			name:         "go unanchored high-risk comment blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// Table foo has no index on bar_id\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go anchored high-risk comment allowed",
			relPath:      "virtual/sample.go",
			src:          "package p\n// Table foo has no index on bar_id\n// INVARIANT(§2.8)\nfunc f() {}\n",
			wantAnchored: 1,
			wantErr:      false,
		},
		{
			name:          "go trailing anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\ntype S struct {\n\tFieldA int // safe INVARIANT(§2.6)\n\tFieldB int // Table bar has no index\n}\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:4",
		},
		{
			name:          "go standalone anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\n// INVARIANT(§2.1)\nfunc f() { foo() } // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:3",
		},
		{
			name:          "go trailing anchor does not exempt next line standalone high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\nfunc f() { foo() } // INVARIANT(§2.1)\n// Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:3",
		},
		{
			name:         "go bad anchor syntax missing section sign blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(2.8)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go bad anchor chinese comma blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(§2.8，§5.16)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go non-existent section blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(§9.99)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go string literals never misparsed as comments",
			relPath:      "virtual/sample.go",
			src:          "package p\nconst a = \"https://example.com // has no index\"\nconst b = `https://example.com // strict lock order`\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:         "ts unanchored high-risk comment blocked",
			relPath:      "virtual/sample.ts",
			src:          "// Table foo has no index on bar_id\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "ts anchored high-risk comment allowed",
			relPath:      "virtual/sample.ts",
			src:          "// Table foo has no index on bar_id\n// INVARIANT(§2.8)\nexport const x = 1;\n",
			wantAnchored: 1,
			wantErr:      false,
		},
		{
			name:          "ts trailing anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "const fieldA = 1; // safe INVARIANT(§2.6)\nconst fieldB = 2; // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "ts standalone anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "// INVARIANT(§2.1)\nfoo(); // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "ts trailing anchor does not exempt next line standalone high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "foo(); // INVARIANT(§2.1)\n// Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:         "ts bad anchor syntax missing section sign blocked",
			relPath:      "virtual/sample.ts",
			src:          "/* INVARIANT(2.8) */\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "ts non-existent section blocked",
			relPath:      "virtual/sample.ts",
			src:          "// INVARIANT(§9.99)\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "js strings templates and regexes never misparsed as comments",
			relPath:      "virtual/sample.js",
			src:          "const a = \"https://example.com // has no index\";\nconst b = `https://example.com // strict lock order`;\nconst c = `nested ${foo(`inner // has no index`)} // strict lock order`;\nconst re = /https?:\\/\\/has no index/i;\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:          "tsx self-closing tag trailing high-risk comment blocked",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <Comp prop={x} /> // Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:1",
		},
		{
			name:          "tsx closing tag before template literal does not swallow following high-risk comment",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <div><span>a</span> <a href={`/b/${id}`}>c</a></div>;\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:2",
		},
		{
			name:          "tsx fragment closing tag does not swallow following high-risk comment",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <><span>a</span></> // Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:1",
		},
		{
			name:          "ts control-flow if paren followed by regex with backtick does not swallow following comment",
			relPath:       "virtual/sample.ts",
			src:           "if (cond) /`/.test(s);\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "js control-flow while paren with nested parens followed by regex with backtick",
			relPath:       "virtual/sample.js",
			src:           "while ((a + b) / 2 > 0) /`/.test(s);\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.js:2",
		},
		{
			name:         "kotlin unanchored high-risk comment blocked",
			relPath:      "virtual/Sample.kt",
			src:          "/* Table foo has no index on bar_id */\nval x = 1\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "kotlin raw triple-quoted and interpolated strings never misparsed",
			relPath:      "virtual/Sample.kt",
			src:          "val a = \"\"\"https://example.com // has no index\"\"\"\nval b = \"prefix ${m[\"k // strict lock order\"]} // has no index\"\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:         "cpp unanchored high-risk comment blocked",
			relPath:      "virtual/sample.cpp",
			src:          "// Table foo has no index on bar_id\nint f() { return 0; }\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "cpp raw strings with encoding prefixes and digit separators never misparsed",
			relPath:      "virtual/sample.cpp",
			src:          "const char* a = \"https://example.com // has no index\";\nconst char* b = R\"(https://example.com // strict lock order)\";\nconst char* c = u8R\"(// Table foo has no index)\";\nconst char16_t* d = uR\"delim(// Table foo has no index)delim\";\nconst char32_t* e = UR\"(// strict lock order)\";\nconst wchar_t* f = LR\"(// has no index)\";\nint n = 1'000;\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:          "cpp u8R raw string followed by real high-risk comment still blocked",
			relPath:       "virtual/sample.cpp",
			src:           "const char* s = u8R\"(// Table foo has no index)\";\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.cpp:2",
		},
	}
	for _, tc := range selfTestCases {
		gotAnchored, gotErrs := validateSourceCommentAnchors(tc.relPath, []byte(tc.src), validSections)
		if tc.wantErr && len(gotErrs) == 0 {
			t.Fatalf("self-test %q: expected error, got none (anchored=%d)", tc.name, gotAnchored)
		}
		if !tc.wantErr && len(gotErrs) > 0 {
			t.Fatalf("self-test %q: unexpected errors: %v", tc.name, gotErrs)
		}
		if tc.wantErrSubstr != "" {
			matched := false
			for _, msg := range gotErrs {
				if strings.Contains(msg, tc.wantErrSubstr) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("self-test %q: expected error containing %q, got %v", tc.name, tc.wantErrSubstr, gotErrs)
			}
		}
		if gotAnchored != tc.wantAnchored {
			t.Fatalf("self-test %q: anchored=%d, want %d (errs=%v)", tc.name, gotAnchored, tc.wantAnchored, gotErrs)
		}
	}

	// 3. Scan production source tree across Go, TS/TSX/JS, Kotlin/Java, and C/C++.
	//    Pass seals NEVER exempt files from high-risk comment detection (preventing re-seal
	//    laundering); they only enforce mutual exclusion against INVARIANT(§X.Y) anchors.
	passSealResult := verifyPassSeals(repoRoot)
	totalAnchored := 0
	scannedFiles := 0
	passSealedFiles := 0
	for _, rootRel := range invariantAnchorScanRoots {
		absRoot := filepath.Join(repoRoot, filepath.FromSlash(rootRel))
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			t.Fatalf("required scan root %s does not exist", rootRel)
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
			if d.IsDir() {
				return nil
			}
			if !isInvariantAnchorProductionFile(relSlash) {
				return nil
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scannedFiles++
			isPassSealed := isCoveredByVerifiedPassSeal(relSlash, passSealResult.ValidSeals)
			if isPassSealed {
				passSealedFiles++
			}
			anchored, errs := validateSourceCommentAnchorsWithOptions(relSlash, raw, validSections, isPassSealed)
			totalAnchored += anchored
			for _, msg := range errs {
				t.Error(msg)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", rootRel, err)
		}
	}

	t.Logf("TestInvariantSourceCommentAnchorsGate: scanned %d production files (%d pass-sealed), verified %d valid INVARIANT(§X.Y) comment blocks",
		scannedFiles, passSealedFiles, totalAnchored)
	if totalAnchored < 80 {
		t.Fatalf("expected >= 80 valid INVARIANT(§X.Y) anchored comment blocks across production sources, got %d", totalAnchored)
	}
}
