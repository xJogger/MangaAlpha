package httpserver

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func TestInvariantsRollupAndDiagnosticsGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Scan ALL internal/**/*.go files: forbid INSERT OR REPLACE INTO / REPLACE INTO on the 4 rollup-tracked tables.
	forbiddenReplaceRe := regexp.MustCompile("(?is)\\b(?:INSERT\\s+OR\\s+REPLACE|REPLACE)\\s+INTO\\s+(?:[\"'`\\[]?main[\"'`\\]]?\\.)?[\"'`\\[]?(zip_indexes|series_thumbnails|book_download_stats|cache_entries)\\b")
	internalDir := filepath.Join(repoRoot, "internal")
	fset := token.NewFileSet()
	var replaceHits []string
	if err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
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
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			return err
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if forbiddenReplaceRe.MatchString(val) {
				pos := fset.Position(lit.Pos())
				replaceHits = append(replaceHits, relSlash+":"+strconv.Itoa(pos.Line))
			}
			return true
		})
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", internalDir, err)
	}
	if len(replaceHits) > 0 {
		t.Fatalf("INSERT OR REPLACE / REPLACE INTO on rollup-tracked tables is forbidden (use ON CONFLICT DO UPDATE): %s", strings.Join(replaceHits, ", "))
	}

	// 2. Static source assertion on server.go writeDBErrorMessage:
	//    - 499 REQUEST_CANCELED returns before logging or recording diagnostics (§5.3)
	//    - 504 REQUEST_TIMEOUT logs Warn and records LevelWarn diagnostics event
	//    - 500 DATABASE_ERROR logs Error and records LevelError diagnostics event with sqliteCode and sanitized Detail
	serverPath := filepath.Join(repoRoot, "internal", "httpserver", "server.go")
	serverRaw, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatalf("read %s: %v", serverPath, err)
	}
	serverAST, err := parser.ParseFile(fset, serverPath, serverRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", serverPath, err)
	}
	var writeDBBody string
	for _, decl := range serverAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "writeDBErrorMessage" || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Body.Pos()).Offset
		end := fset.Position(fn.Body.End()).Offset
		if start >= 0 && end > start && end <= len(serverRaw) {
			writeDBBody = string(serverRaw[start:end])
		}
	}
	if writeDBBody == "" {
		t.Fatal("server.go: writeDBErrorMessage not found")
	}
	cancelIdx := strings.Index(writeDBBody, `"REQUEST_CANCELED"`)
	timeoutIdx := strings.Index(writeDBBody, `"REQUEST_TIMEOUT"`)
	dbErrIdx := strings.Index(writeDBBody, `"DATABASE_ERROR"`)
	if cancelIdx < 0 || timeoutIdx <= cancelIdx || dbErrIdx <= timeoutIdx {
		t.Fatalf("writeDBErrorMessage must handle REQUEST_CANCELED before REQUEST_TIMEOUT before DATABASE_ERROR")
	}
	for _, want := range []string{
		`s.logger.Warn("database query timeout"`,
		`diagnostics.LevelWarn`,
		`Code:      "REQUEST_TIMEOUT"`,
		`diagnostics.LevelError`,
		`Code:      "DATABASE_ERROR"`,
		`database.SQLiteErrorCode(err)`,
		`redactRequestLogPath(r)`,
	} {
		if !strings.Contains(writeDBBody, want) {
			t.Fatalf("server.go writeDBErrorMessage missing required diagnostics/logging contract %q", want)
		}
	}
	if strings.Contains(writeDBBody, "err.Error()") {
		t.Fatal("server.go writeDBErrorMessage must never pass raw unsanitized err.Error() into diagnostics Detail")
	}

	// 3. Runtime verification of writeDBErrorMessage for 499 / 504 / 500 with real diagnostics.Recorder.
	f := newKoboHTTPFixture(t)
	diagRec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	f.server.WithDiagnostics(diagRec)

	// 499 REQUEST_CANCELED -> 0 diagnostic events (§5.3).
	rec499 := httptest.NewRecorder()
	req499 := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	f.server.writeDBErrorMessage(rec499, req499, context.Canceled, "")
	if rec499.Code != 499 {
		t.Fatalf("canceled status = %d, want 499", rec499.Code)
	}
	if got := diagRec.Recent(20); len(got) != 0 {
		t.Fatalf("499 REQUEST_CANCELED must not emit diagnostic events, got %+v", got)
	}

	// 504 REQUEST_TIMEOUT -> LevelWarn with method & matched chi route pattern.
	rec504 := httptest.NewRecorder()
	req504 := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	rctx504 := chi.NewRouteContext()
	rctx504.RoutePatterns = []string{"/admin/api/status"}
	req504 = req504.WithContext(context.WithValue(req504.Context(), chi.RouteCtxKey, rctx504))
	f.server.writeDBErrorMessage(rec504, req504, context.DeadlineExceeded, "")
	if rec504.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout status = %d, want 504", rec504.Code)
	}

	// 500 DATABASE_ERROR -> LevelError with sqliteCode != 0 and no raw err.Error() leak in Detail.
	_, sqlErr := f.store.DB().Exec(`INSERT INTO global_stats_rollup(id) VALUES(2)`)
	if sqlErr == nil || database.SQLiteErrorCode(sqlErr) == 0 {
		t.Fatalf("expected real SQLite constraint error, got %v (code=%d)", sqlErr, database.SQLiteErrorCode(sqlErr))
	}
	rec500 := httptest.NewRecorder()
	req500 := httptest.NewRequest(http.MethodGet, "/kobo/secret-token-123/v1/library/sync", nil)
	f.server.writeDBErrorMessage(rec500, req500, sqlErr, "")
	if rec500.Code != http.StatusInternalServerError {
		t.Fatalf("db error status = %d, want 500", rec500.Code)
	}

	events := diagRec.Recent(20)
	if len(events) != 2 {
		t.Fatalf("expected 2 diagnostic events (504 + 500), got %d: %+v", len(events), events)
	}
	if events[0].Level != diagnostics.LevelWarn || events[0].Code != "REQUEST_TIMEOUT" ||
		events[0].Status != 504 || events[0].Stage != "db_query" || events[0].Action != "timeout" ||
		events[0].Meta["method"] != "GET" || events[0].Meta["route"] != "/admin/api/status" {
		t.Fatalf("unexpected 504 diagnostic event: %+v", events[0])
	}
	if events[1].Level != diagnostics.LevelError || events[1].Code != "DATABASE_ERROR" ||
		events[1].Status != 500 || events[1].Stage != "db_query" ||
		events[1].Detail != "internal database error" ||
		strings.Contains(events[1].Detail, "CHECK") ||
		events[1].Meta["route"] != "/kobo/{token}" ||
		events[1].Meta["sqliteCode"] == float64(0) || events[1].Meta["sqliteCode"] == 0 {
		t.Fatalf("unexpected 500 diagnostic event: %+v", events[1])
	}
}

func TestInvariantV452Gates(t *testing.T) {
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
	parseRelAST := func(rel string) (*token.FileSet, *ast.File, []byte) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return fset, fileAST, raw
	}
	listProdGoFiles := func(relDir string) []string {
		t.Helper()
		absDir := filepath.Join(repoRoot, filepath.FromSlash(relDir))
		var files []string
		err := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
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
			t.Fatalf("walk %s: %v", relDir, err)
		}
		if len(files) == 0 {
			t.Fatalf("expected non-empty production Go files in %s", relDir)
		}
		return files
	}

	// 1. §5.15 internal/extmeta/sidecar_patch.go (and all production Go files in internal/extmeta/)
	//    must NEVER execute full-table FTS5 'integrity-check' in production (test-only).
	sidecarPatchSrc := readRel("internal/extmeta/sidecar_patch.go")
	if strings.Contains(strings.ToLower(sidecarPatchSrc), "'integrity-check'") {
		t.Fatal("internal/extmeta/sidecar_patch.go must not contain FTS5 'integrity-check' string (§5.15)")
	}
	for _, path := range listProdGoFiles("internal/extmeta") {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			unquoted, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if strings.Contains(strings.ToLower(unquoted), "integrity-check") {
				pos := fset.Position(lit.Pos())
				t.Fatalf("%s:%d must not contain FTS5 integrity-check string literal in production (§5.15)", path, pos.Line)
			}
			return true
		})
	}

	// 2. §5.15 All internal/database/union*.go production files (and NormalizeUnionSeriesPath
	//    across internal/database) must NEVER reference CanonicalizeUnicode, norm.NFC, norm.NFKC,
	//    or internal/cjk.
	unionFset := token.NewFileSet()
	unionFiles := parsePackageProdFiles(t, unionFset, "internal/database", "union")
	for _, pf := range unionFiles {
		rel := pf.RelPath
		fileAST := pf.AST
		src := string(pf.Raw)
		for _, forbidden := range []string{"CanonicalizeUnicode", "norm.NFC", "norm.NFKC", "internal/cjk"} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s must not reference %q (§5.15)", rel, forbidden)
			}
		}
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if strings.HasSuffix(unquoted, "/internal/cjk") || unquoted == "golang.org/x/text/unicode/norm" {
				t.Fatalf("%s must not import %q (§5.15)", rel, unquoted)
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Ident:
				if node.Name == "CanonicalizeUnicode" {
					pos := unionFset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference CanonicalizeUnicode (§5.15)", rel, pos.Line)
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "CanonicalizeUnicode" || node.Sel.Name == "NFC" || node.Sel.Name == "NFKC" {
					if x, ok := node.X.(*ast.Ident); ok && (x.Name == "norm" || x.Name == "cjk") {
						pos := unionFset.Position(node.Pos())
						t.Fatalf("%s:%d must not reference %s.%s (§5.15)", rel, pos.Line, x.Name, node.Sel.Name)
					}
				}
			}
			return true
		})
	}
	dbAllFset := token.NewFileSet()
	dbAllFiles := parsePackageProdFiles(t, dbAllFset, "internal/database")
	normPF, normFn := findFuncDeclInParsedFiles(dbAllFiles, "NormalizeUnionSeriesPath")
	if normPF == nil || normFn == nil {
		t.Fatal("internal/database: NormalizeUnionSeriesPath not found (§5.15)")
	}
	normBodySrc := extractFuncBodySource(t, dbAllFset, normPF, normFn)
	for _, forbidden := range []string{"CanonicalizeUnicode", "norm.NFC", "norm.NFKC", "internal/cjk"} {
		if strings.Contains(normBodySrc, forbidden) {
			t.Fatalf("%s NormalizeUnionSeriesPath must not reference %q (§5.15)", normPF.RelPath, forbidden)
		}
	}

	// 3. §5.15 Non-test production Go files in internal/cjk/ must NEVER call norm.NFKC or norm.NFKD.
	for _, path := range listProdGoFiles("internal/cjk") {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(raw)
		if strings.Contains(src, "norm.NFKC") || strings.Contains(src, "norm.NFKD") {
			t.Fatalf("%s must not call norm.NFKC or norm.NFKD (§5.15)", path)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		normAliases := map[string]bool{}
		hasDotNorm := false
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil || unquoted != "golang.org/x/text/unicode/norm" {
				continue
			}
			if imp.Name == nil {
				normAliases["norm"] = true
			} else if imp.Name.Name == "." {
				hasDotNorm = true
			} else if imp.Name.Name != "_" {
				normAliases[imp.Name.Name] = true
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && normAliases[x.Name] && (node.Sel.Name == "NFKC" || node.Sel.Name == "NFKD") {
					pos := fset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference %s.%s (§5.15)", path, pos.Line, x.Name, node.Sel.Name)
				}
			case *ast.Ident:
				if hasDotNorm && (node.Name == "NFKC" || node.Name == "NFKD") {
					pos := fset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference norm.%s via dot-import (§5.15)", path, pos.Line, node.Name)
				}
			}
			return true
		})
	}

	// 4. §5.15 Non-test production Go files in internal/bangumi/ must NEVER import internal/extmeta.
	for _, path := range listProdGoFiles("internal/bangumi") {
		fset := token.NewFileSet()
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
				t.Fatalf("%s must not import %s (§5.15)", path, unquoted)
			}
		}
	}

	// 5. Invariants ledger must document both §5.15 and §6.15 contracts.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{"### 5.15", "### 6.15"} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required v4.5.2 section %q", needle)
		}
	}

	// 6. §5.15 internal/netguard/ssrf.go and internal/cjk/unicode_norm.go must define ZERO func init().
	for _, rel := range []string{"internal/netguard/ssrf.go", "internal/cjk/unicode_norm.go"} {
		fset, fileAST, _ := parseRelAST(rel)
		for _, decl := range fileAST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "init" {
				pos := fset.Position(fn.Pos())
				t.Fatalf("%s:%d must not define func init() (§5.15)", rel, pos.Line)
			}
		}
	}
}

func TestInvariantPhase15CrossPackageGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	parseRel := func(rel string) (*token.FileSet, *ast.File) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return fset, fileAST
	}

	// #1. §2.5 mobile/bridge.go Start() must invoke prepareSQLiteTemp(...) strictly before app.New(...).
	bridgeFset, bridgeAST := parseRel("mobile/bridge.go")
	appAliases := map[string]bool{}
	for _, imp := range bridgeAST.Imports {
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if unquoted == "github.com/xJogger/fake-komga-115/internal/app" || strings.HasSuffix(unquoted, "/internal/app") {
			if imp.Name == nil {
				appAliases["app"] = true
			} else if imp.Name.Name != "_" {
				appAliases[imp.Name.Name] = true
			}
		}
	}
	if len(appAliases) == 0 {
		appAliases["app"] = true
	}
	var startFn *ast.FuncDecl
	for _, decl := range bridgeAST.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "Start" && fn.Body != nil {
			startFn = fn
			break
		}
	}
	if startFn == nil {
		t.Fatal("mobile/bridge.go: func Start not found")
	}
	tempPos := 0
	appNewPos := 0
	ast.Inspect(startFn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "prepareSQLiteTemp" && tempPos == 0 {
				tempPos = bridgeFset.Position(call.Pos()).Offset
			}
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && appAliases[pkg.Name] && fun.Sel.Name == "New" && appNewPos == 0 {
				appNewPos = bridgeFset.Position(call.Pos()).Offset
			}
		}
		return true
	})
	if !(tempPos > 0 && appNewPos > tempPos) {
		t.Fatalf("mobile/bridge.go func Start must call prepareSQLiteTemp(...) before app.New(...) (§2.5): tempPos=%d, appNewPos=%d", tempPos, appNewPos)
	}

	// #6a. §2.6 internal/httpserver/admin*.go: updateLibrary, cancelLibraryJobs, and deleteLibrary
	//      must invoke stopLibraryWatch(...) to release OS directory handles when hiding/disabling/deleting.
	adminFiles := parsePackageProdFiles(t, nil, "internal/httpserver", "admin")
	adminFuncs := make(map[string]*ast.FuncDecl)
	for _, pf := range adminFiles {
		for _, decl := range pf.AST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name != nil && fn.Body != nil {
				adminFuncs[fn.Name.Name] = fn
			}
		}
	}
	callsStopLibraryWatchDirectly := func(fn *ast.FuncDecl) bool {
		called := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if fun.Sel.Name == "stopLibraryWatch" {
					called = true
					return false
				}
			case *ast.Ident:
				if fun.Name == "stopLibraryWatch" {
					called = true
					return false
				}
			}
			return true
		})
		return called
	}
	// Verify cancelLibraryJobs and deleteLibrary call stopLibraryWatch directly.
	for _, methodName := range []string{"cancelLibraryJobs", "deleteLibrary"} {
		fn := adminFuncs[methodName]
		if fn == nil {
			t.Fatalf("internal/httpserver/admin*.go: method %s not found (§2.6)", methodName)
		}
		if !callsStopLibraryWatchDirectly(fn) {
			t.Fatalf("internal/httpserver/admin*.go: %s must call stopLibraryWatch(...) (§2.6)", methodName)
		}
	}
	// Verify updateLibrary invokes stopLibraryWatch directly or via its dedicated save helper
	// across internal/httpserver/admin*.go (excluding cancelLibraryJobs, because disabling
	// watchEnabled on an enabled library must also stop watching).
	updateFn := adminFuncs["updateLibrary"]
	if updateFn == nil {
		t.Fatal("internal/httpserver/admin*.go: method updateLibrary not found (§2.6)")
	}
	updateStopsWatch := callsStopLibraryWatchDirectly(updateFn)
	if !updateStopsWatch {
		ast.Inspect(updateFn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name == "cancelLibraryJobs" {
				return true
			}
			if helper := adminFuncs[sel.Sel.Name]; helper != nil && callsStopLibraryWatchDirectly(helper) {
				updateStopsWatch = true
				return false
			}
			return true
		})
	}
	if !updateStopsWatch {
		t.Fatal("internal/httpserver/admin*.go: updateLibrary (or its dedicated save helper) must call stopLibraryWatch(...) (§2.6)")
	}

	// #6b. §5.15 internal/cjk/cjk.go: const FTSSeparator must remain locked to "\u2C00".
	_, cjkAST := parseRel("internal/cjk/cjk.go")
	foundFTSSeparator := false
	for _, decl := range cjkAST.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if name.Name != "FTSSeparator" {
					continue
				}
				foundFTSSeparator = true
				if i >= len(vs.Values) {
					t.Fatal("internal/cjk/cjk.go: const FTSSeparator has no initializer (§5.15)")
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("internal/cjk/cjk.go: const FTSSeparator must be a string literal (§5.15), got %T", vs.Values[i])
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("internal/cjk/cjk.go: unquote FTSSeparator: %v", err)
				}
				if val != "\u2C00" {
					t.Fatalf("internal/cjk/cjk.go: const FTSSeparator = %q, must be strictly %q (§5.15)", val, "\u2C00")
				}
			}
		}
	}
	if !foundFTSSeparator {
		t.Fatal("internal/cjk/cjk.go: const FTSSeparator not found (§5.15)")
	}
}

type saltVarType struct {
	Kind        string // "model", "slice_model", "map_model", "local_struct", "slice_local_struct", "map_local_struct", "store"
	Model       string
	LocalStruct string
}

type saltFileImports struct {
	isDBPkg     bool
	dbAliases   map[string]bool
	dotDB       bool
	hashAliases map[string]string // alias -> importPath
	filepathAls map[string]bool
	pkgAliases  map[string]string // alias -> repo-relative pkgPath (e.g. "internal/archive")
}

func inspectSaltFileImports(file *ast.File, pkgPath string) saltFileImports {
	info := saltFileImports{
		isDBPkg:     pkgPath == "internal/database",
		dbAliases:   make(map[string]bool),
		hashAliases: make(map[string]string),
		filepathAls: make(map[string]bool),
		pkgAliases:  make(map[string]string),
	}
	for _, imp := range file.Imports {
		unq, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		} else {
			if idx := strings.LastIndexByte(unq, '/'); idx >= 0 {
				alias = unq[idx+1:]
			} else {
				alias = unq
			}
		}
		if alias == "_" {
			continue
		}
		if unq == "github.com/xJogger/fake-komga-115/internal/database" || strings.HasSuffix(unq, "/internal/database") {
			if alias == "." {
				info.dotDB = true
			} else {
				info.dbAliases[alias] = true
			}
		}
		if stdHashImportPaths[unq] {
			info.hashAliases[alias] = unq
		}
		if unq == "path/filepath" {
			info.filepathAls[alias] = true
		}
		const modPrefix = "github.com/xJogger/fake-komga-115/"
		if strings.HasPrefix(unq, modPrefix) {
			info.pkgAliases[alias] = strings.TrimPrefix(unq, modPrefix)
		}
	}
	return info
}

func resolveSaltASTType(expr ast.Expr, imp saltFileImports, models map[string]*dbModelSchema, localStructs map[string]bool) (saltVarType, bool) {
	if expr == nil {
		return saltVarType{}, false
	}
	switch t := expr.(type) {
	case *ast.StarExpr:
		return resolveSaltASTType(t.X, imp, models, localStructs)
	case *ast.ArrayType:
		elem, ok := resolveSaltASTType(t.Elt, imp, models, localStructs)
		if !ok {
			return saltVarType{}, false
		}
		switch elem.Kind {
		case "model":
			return saltVarType{Kind: "slice_model", Model: elem.Model}, true
		case "local_struct":
			return saltVarType{Kind: "slice_local_struct", LocalStruct: elem.LocalStruct}, true
		}
		return saltVarType{}, false
	case *ast.MapType:
		val, ok := resolveSaltASTType(t.Value, imp, models, localStructs)
		if !ok {
			return saltVarType{}, false
		}
		switch val.Kind {
		case "model":
			return saltVarType{Kind: "map_model", Model: val.Model}, true
		case "local_struct":
			return saltVarType{Kind: "map_local_struct", LocalStruct: val.LocalStruct}, true
		}
		return saltVarType{}, false
	case *ast.SelectorExpr:
		pkgIdent, ok := t.X.(*ast.Ident)
		if !ok {
			return saltVarType{}, false
		}
		if imp.dbAliases[pkgIdent.Name] {
			if t.Sel.Name == "Store" {
				return saltVarType{Kind: "store"}, true
			}
			if _, ok := models[t.Sel.Name]; ok {
				return saltVarType{Kind: "model", Model: t.Sel.Name}, true
			}
		}
		return saltVarType{}, false
	case *ast.Ident:
		if imp.isDBPkg || imp.dotDB {
			if t.Name == "Store" {
				return saltVarType{Kind: "store"}, true
			}
			if _, ok := models[t.Name]; ok {
				return saltVarType{Kind: "model", Model: t.Name}, true
			}
		}
		if localStructs[t.Name] {
			return saltVarType{Kind: "local_struct", LocalStruct: t.Name}, true
		}
		return saltVarType{}, false
	}
	return saltVarType{}, false
}

func isSaltConstructorName(name string) bool {
	if !reSaltSinkName.MatchString(name) {
		return false
	}
	return !reSaltNonCtorPrefix.MatchString(name)
}

func scanDatabaseFieldSalts(input saltScanInput) (map[string]*saltFieldObservation, error) {
	tables, err := parseSQLiteDDL(input.DDLFiles)
	if err != nil {
		return nil, err
	}
	models, err := parsePersistedDatabaseModels(input.DatabaseModelFiles, tables)
	if err != nil {
		return nil, err
	}

	observations := make(map[string]*saltFieldObservation)
	fanoutSet := make(map[string]map[string]bool)
	sinkSet := make(map[string]map[string]bool)

	for _, m := range models {
		for _, f := range m.Fields {
			key := m.Name + "." + f.Field
			observations[key] = &saltFieldObservation{
				FieldKey:        key,
				Model:           m.Name,
				Field:           f.Field,
				Table:           f.Table,
				Column:          f.Column,
				SQLUniqueAnchor: f.IsUniqueAnchor,
			}
			fanoutSet[key] = make(map[string]bool)
			sinkSet[key] = make(map[string]bool)
		}
	}

	type parsedCodeFile struct {
		vf  saltVirtualFile
		ast *ast.File
		imp saltFileImports
	}
	pkgFiles := make(map[string][]*parsedCodeFile)
	pkgLocalStructs := make(map[string]map[string]bool)

	for _, vf := range input.CodeFiles {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse code %s: %w", vf.RelPath, err)
		}
		pf := &parsedCodeFile{
			vf:  vf,
			ast: fileAST,
			imp: inspectSaltFileImports(fileAST, vf.PkgPath),
		}
		pkgFiles[vf.PkgPath] = append(pkgFiles[vf.PkgPath], pf)
		if pkgLocalStructs[vf.PkgPath] == nil {
			pkgLocalStructs[vf.PkgPath] = make(map[string]bool)
		}
		for _, decl := range fileAST.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name != nil {
						if _, isSt := ts.Type.(*ast.StructType); isSt {
							pkgLocalStructs[vf.PkgPath][ts.Name.Name] = true
						}
					}
				}
			}
		}
	}

	// Pass 1: collect local struct field types and function/method return types per package.
	pkgStructFields := make(map[string]map[string]map[string]saltVarType)
	pkgFuncReturns := make(map[string]map[string][]saltVarType)
	storeMethodReturns := make(map[string][]saltVarType)

	for pkgPath, files := range pkgFiles {
		pkgStructFields[pkgPath] = make(map[string]map[string]saltVarType)
		pkgFuncReturns[pkgPath] = make(map[string][]saltVarType)
		localStructs := pkgLocalStructs[pkgPath]
		for _, pf := range files {
			for _, decl := range pf.ast.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					if d.Tok != token.TYPE {
						continue
					}
					for _, spec := range d.Specs {
						ts, ok := spec.(*ast.TypeSpec)
						if !ok || ts.Name == nil {
							continue
						}
						st, ok := ts.Type.(*ast.StructType)
						if !ok || st.Fields == nil {
							continue
						}
						fm := make(map[string]saltVarType)
						for _, field := range st.Fields.List {
							vt, ok := resolveSaltASTType(field.Type, pf.imp, models, localStructs)
							if !ok {
								continue
							}
							for _, name := range field.Names {
								fm[name.Name] = vt
							}
						}
						if len(fm) > 0 {
							pkgStructFields[pkgPath][ts.Name.Name] = fm
						}
					}
				case *ast.FuncDecl:
					if d.Name == nil || d.Type == nil || d.Type.Results == nil {
						continue
					}
					var rets []saltVarType
					for _, res := range d.Type.Results.List {
						vt, _ := resolveSaltASTType(res.Type, pf.imp, models, localStructs)
						count := len(res.Names)
						if count == 0 {
							count = 1
						}
						for i := 0; i < count; i++ {
							rets = append(rets, vt)
						}
					}
					if d.Recv == nil || len(d.Recv.List) == 0 {
						pkgFuncReturns[pkgPath]["func:"+d.Name.Name] = rets
					} else {
						rt := unwrapASTTypeName(d.Recv.List[0].Type)
						if rt != "" {
							pkgFuncReturns[pkgPath]["method:"+rt+"."+d.Name.Name] = rets
							if pkgPath == "internal/database" && rt == "Store" {
								storeMethodReturns[d.Name.Name] = rets
							}
						}
					}
				}
			}
		}
	}

	// Pass 1b: compute 1~2-hop inter-procedural return-taint summaries for pure helper/constructor functions
	// (e.g. archive.BookVersion(book) -> {Book.FileID, Book.Name, Book.Size, Book.SHA1, Book.FileModifiedAt},
	// kobo.comicTitle(book) -> {Book.Name}, kobo.ComicDownloadFormat(book) -> {Book.Name, Book.EPUBLayout},
	// kobo.ProfileHash(d) -> {KoboDevice.*}).
	funcReturnTaints := make(map[string]map[string]map[string]bool) // pkg -> funcKey -> set of Model.Field
	buildFuncTypeEnv := func(pkgPath string, imp saltFileImports, fn *ast.FuncDecl) map[string]saltVarType {
		localStructs := pkgLocalStructs[pkgPath]
		varTypes := make(map[string]saltVarType)
		regFields := func(fl *ast.FieldList) {
			if fl == nil {
				return
			}
			for _, f := range fl.List {
				vt, ok := resolveSaltASTType(f.Type, imp, models, localStructs)
				if !ok {
					continue
				}
				for _, name := range f.Names {
					varTypes[name.Name] = vt
				}
			}
		}
		regFields(fn.Recv)
		if fn.Type != nil {
			regFields(fn.Type.Params)
			regFields(fn.Type.Results)
		}
		resolveExprVT := func(expr ast.Expr) (saltVarType, bool) {
			if expr == nil {
				return saltVarType{}, false
			}
			switch e := expr.(type) {
			case *ast.Ident:
				vt, ok := varTypes[e.Name]
				return vt, ok
			case *ast.UnaryExpr:
				if e.Op == token.AND {
					if cl, ok := e.X.(*ast.CompositeLit); ok {
						return resolveSaltASTType(cl.Type, imp, models, localStructs)
					}
				}
			case *ast.CompositeLit:
				return resolveSaltASTType(e.Type, imp, models, localStructs)
			case *ast.TypeAssertExpr:
				return resolveSaltASTType(e.Type, imp, models, localStructs)
			case *ast.IndexExpr:
				if xv, ok := varTypes[identName(e.X)]; ok {
					switch xv.Kind {
					case "slice_model", "map_model":
						return saltVarType{Kind: "model", Model: xv.Model}, true
					case "slice_local_struct", "map_local_struct":
						return saltVarType{Kind: "local_struct", LocalStruct: xv.LocalStruct}, true
					}
				}
			case *ast.SelectorExpr:
				if xid, ok := e.X.(*ast.Ident); ok {
					if xv, ok := varTypes[xid.Name]; ok && xv.Kind == "local_struct" {
						if fm := pkgStructFields[pkgPath][xv.LocalStruct]; fm != nil {
							if fvt, ok := fm[e.Sel.Name]; ok {
								return fvt, true
							}
						}
					}
				}
			case *ast.CallExpr:
				rets := resolveCallReturns(e, pkgPath, imp, varTypes, pkgFuncReturns, storeMethodReturns)
				if len(rets) > 0 && rets[0].Kind != "" {
					return rets[0], true
				}
			}
			return saltVarType{}, false
		}

		if fn.Body == nil {
			return varTypes
		}
		for round := 0; round < 2; round++ {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.ValueSpec:
					if vt, ok := resolveSaltASTType(stmt.Type, imp, models, localStructs); ok {
						for _, name := range stmt.Names {
							if name.Name != "_" {
								varTypes[name.Name] = vt
							}
						}
					} else {
						for i, name := range stmt.Names {
							if name.Name == "_" || i >= len(stmt.Values) {
								continue
							}
							if vt, ok := resolveExprVT(stmt.Values[i]); ok {
								varTypes[name.Name] = vt
							}
						}
					}
				case *ast.AssignStmt:
					if len(stmt.Rhs) == 1 && len(stmt.Lhs) >= 1 {
						if call, ok := stmt.Rhs[0].(*ast.CallExpr); ok {
							rets := resolveCallReturns(call, pkgPath, imp, varTypes, pkgFuncReturns, storeMethodReturns)
							for i, lhs := range stmt.Lhs {
								if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && i < len(rets) && rets[i].Kind != "" {
									varTypes[id.Name] = rets[i]
								}
							}
							return true
						}
					}
					for i, lhs := range stmt.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || id.Name == "_" || i >= len(stmt.Rhs) {
							continue
						}
						if vt, ok := resolveExprVT(stmt.Rhs[i]); ok {
							varTypes[id.Name] = vt
						}
					}
				case *ast.RangeStmt:
					var vt saltVarType
					var ok bool
					if id, isID := stmt.X.(*ast.Ident); isID {
						vt, ok = varTypes[id.Name]
					} else {
						vt, ok = resolveExprVT(stmt.X)
					}
					if ok && stmt.Value != nil {
						if vid, ok := stmt.Value.(*ast.Ident); ok && vid.Name != "_" {
							switch vt.Kind {
							case "slice_model", "map_model":
								varTypes[vid.Name] = saltVarType{Kind: "model", Model: vt.Model}
							case "slice_local_struct", "map_local_struct":
								varTypes[vid.Name] = saltVarType{Kind: "local_struct", LocalStruct: vt.LocalStruct}
							}
						}
					}
				case *ast.FuncLit:
					if stmt.Type != nil {
						regFields(stmt.Type.Params)
						regFields(stmt.Type.Results)
					}
				}
				return true
			})
		}
		return varTypes
	}

	resolveModelOfExpr := func(expr ast.Expr, pkgPath string, varTypes map[string]saltVarType) string {
		switch e := expr.(type) {
		case *ast.Ident:
			if vt, ok := varTypes[e.Name]; ok && vt.Kind == "model" {
				return vt.Model
			}
		case *ast.SelectorExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "local_struct" {
					if fm := pkgStructFields[pkgPath][vt.LocalStruct]; fm != nil {
						if fvt, ok := fm[e.Sel.Name]; ok && fvt.Kind == "model" {
							return fvt.Model
						}
					}
				}
			}
		case *ast.IndexExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && (vt.Kind == "slice_model" || vt.Kind == "map_model") {
					return vt.Model
				}
			}
		case *ast.StarExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "model" {
					return vt.Model
				}
			}
		}
		return ""
	}

	isIgnoredTaintVar := func(name string) bool {
		if name == "" || name == "_" || name == "err" || name == "ok" || name == "ctx" {
			return true
		}
		return strings.HasSuffix(name, "Err") || strings.HasSuffix(name, "Error")
	}

	isSameNameVerbatimFieldCopy := func(targetName string, taints map[string]bool) bool {
		if len(taints) != 1 {
			return false
		}
		normTarget := strings.ToLower(strings.ReplaceAll(targetName, "_", ""))
		for fk := range taints {
			parts := strings.SplitN(fk, ".", 2)
			if len(parts) == 2 && strings.ToLower(strings.ReplaceAll(parts[1], "_", "")) == normTarget {
				return true
			}
		}
		return false
	}

	collectExprTaints := func(
		expr ast.Expr,
		pkgPath string,
		imp saltFileImports,
		varTypes map[string]saltVarType,
		varTaints map[string]map[string]bool,
	) map[string]bool {
		out := make(map[string]bool)
		if expr == nil {
			return out
		}
		addAll := func(src map[string]bool) {
			for k := range src {
				out[k] = true
			}
		}
		var walk func(node ast.Node)
		walk = func(node ast.Node) {
			if node == nil {
				return
			}
			switch cur := node.(type) {
			case *ast.SelectorExpr:
				if modelName := resolveModelOfExpr(cur.X, pkgPath, varTypes); modelName != "" {
					if m := models[modelName]; m != nil {
						if _, ok := m.Fields[cur.Sel.Name]; ok {
							out[modelName+"."+cur.Sel.Name] = true
							return
						}
					}
				}
				walk(cur.X)
			case *ast.Ident:
				if t := varTaints[cur.Name]; len(t) > 0 {
					addAll(t)
				}
			case *ast.IndexExpr:
				// Only inspect the container expression, not the lookup key (e.g. seriesMeta[b.SeriesID]).
				walk(cur.X)
			case *ast.CallExpr:
				calleeName := ""
				switch fun := cur.Fun.(type) {
				case *ast.Ident:
					calleeName = fun.Name
					if summary := funcReturnTaints[pkgPath]["func:"+fun.Name]; len(summary) > 0 {
						addAll(summary)
					}
				case *ast.SelectorExpr:
					calleeName = fun.Sel.Name
					if xid, ok := fun.X.(*ast.Ident); ok {
						if targetPkg, ok := imp.pkgAliases[xid.Name]; ok {
							if summary := funcReturnTaints[targetPkg]["func:"+fun.Sel.Name]; len(summary) > 0 {
								addAll(summary)
							}
						}
						if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "local_struct" {
							if summary := funcReturnTaints[pkgPath]["method:"+vt.LocalStruct+"."+fun.Sel.Name]; len(summary) > 0 {
								addAll(summary)
							}
						}
					}
					// Skip DB/IO/cache lookup calls (their return bytes/errors are not direct field derivations).
					if reSaltIOOrDBCall.MatchString(calleeName) {
						return
					}
					if _, isStoreMethod := storeMethodReturns[calleeName]; isStoreMethod {
						return
					}
					walk(fun.X)
				}
				if reSaltIOOrDBCall.MatchString(calleeName) {
					return
				}
				for _, arg := range cur.Args {
					walk(arg)
				}
			default:
				ast.Inspect(cur, func(child ast.Node) bool {
					if child == nil || child == cur {
						return true
					}
					walk(child)
					return false
				})
			}
		}
		walk(expr)
		return out
	}

	propagateLocalTaints := func(
		body *ast.BlockStmt,
		pkgPath string,
		imp saltFileImports,
		varTypes map[string]saltVarType,
	) map[string]map[string]bool {
		varTaints := make(map[string]map[string]bool)
		addTaint := func(name string, src map[string]bool) {
			if isIgnoredTaintVar(name) || len(src) == 0 {
				return
			}
			// Never smear field taints onto a persisted model struct variable itself.
			if vt, ok := varTypes[name]; ok && vt.Kind == "model" {
				return
			}
			if varTaints[name] == nil {
				varTaints[name] = make(map[string]bool)
			}
			for k := range src {
				varTaints[name][k] = true
			}
		}
		if body == nil {
			return varTaints
		}
		for round := 0; round < 3; round++ {
			ast.Inspect(body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range stmt.Lhs {
						var rhs ast.Expr
						if len(stmt.Rhs) == len(stmt.Lhs) {
							rhs = stmt.Rhs[i]
						} else if len(stmt.Rhs) == 1 && i == 0 {
							rhs = stmt.Rhs[0]
						}
						if rhs == nil {
							continue
						}
						taints := collectExprTaints(rhs, pkgPath, imp, varTypes, varTaints)
						switch l := lhs.(type) {
						case *ast.Ident:
							addTaint(l.Name, taints)
						case *ast.SelectorExpr:
							if xid, ok := l.X.(*ast.Ident); ok {
								addTaint(xid.Name, taints)
							}
						case *ast.IndexExpr:
							if xid, ok := l.X.(*ast.Ident); ok {
								addTaint(xid.Name, taints)
							}
						}
					}
				case *ast.ValueSpec:
					for i, name := range stmt.Names {
						if i < len(stmt.Values) {
							addTaint(name.Name, collectExprTaints(stmt.Values[i], pkgPath, imp, varTypes, varTaints))
						}
					}
				}
				return true
			})
		}
		return varTaints
	}

	// Build 2-round return-taint summaries across packages for pure value-derivation helpers
	// (e.g. BookVersion -> bookVersion, ProfileHash, comicTitle, ComicDownloadFormat, uploadContentRevision).
	for round := 0; round < 2; round++ {
		for pkgPath, files := range pkgFiles {
			if funcReturnTaints[pkgPath] == nil {
				funcReturnTaints[pkgPath] = make(map[string]map[string]bool)
			}
			for _, pf := range files {
				for _, decl := range pf.ast.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name == nil || fn.Body == nil || fn.Type == nil || fn.Type.Results == nil {
						continue
					}
					if reSaltNonCtorPrefix.MatchString(fn.Name.Name) || reSaltIOOrDBCall.MatchString(fn.Name.Name) {
						continue
					}
					// Skip functions returning persisted models or errors (not pure value derivations).
					returnsScalarOrKey := true
					for _, res := range fn.Type.Results.List {
						if id, ok := res.Type.(*ast.Ident); ok && id.Name == "error" {
							returnsScalarOrKey = false
							break
						}
						if vt, ok := resolveSaltASTType(res.Type, pf.imp, models, pkgLocalStructs[pkgPath]); ok && (vt.Kind == "model" || vt.Kind == "slice_model" || vt.Kind == "map_model") {
							returnsScalarOrKey = false
							break
						}
					}
					if !returnsScalarOrKey {
						continue
					}
					// Only summarize functions that take at least one persisted database model param.
					hasModelParam := false
					if fn.Type.Params != nil {
						for _, p := range fn.Type.Params.List {
							if vt, ok := resolveSaltASTType(p.Type, pf.imp, models, pkgLocalStructs[pkgPath]); ok && vt.Kind == "model" {
								hasModelParam = true
								break
							}
						}
					}
					if !hasModelParam {
						continue
					}
					varTypes := buildFuncTypeEnv(pkgPath, pf.imp, fn)
					varTaints := propagateLocalTaints(fn.Body, pkgPath, pf.imp, varTypes)
					key := "func:" + fn.Name.Name
					if fn.Recv != nil && len(fn.Recv.List) > 0 {
						if rt := unwrapASTTypeName(fn.Recv.List[0].Type); rt != "" {
							key = "method:" + rt + "." + fn.Name.Name
						}
					}
					retSet := funcReturnTaints[pkgPath][key]
					if retSet == nil {
						retSet = make(map[string]bool)
					}
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						ret, ok := n.(*ast.ReturnStmt)
						if !ok {
							return true
						}
						for _, resExpr := range ret.Results {
							for fk := range collectExprTaints(resExpr, pkgPath, pf.imp, varTypes, varTaints) {
								retSet[fk] = true
							}
						}
						return true
					})
					if len(retSet) > 0 {
						funcReturnTaints[pkgPath][key] = retSet
					}
				}
			}
		}
	}

	// Pass 2: Full scan for Indicator 1 (hash_or_version_sink) and Indicator 3 (cross_package_fanout).
	recordSink := func(fields map[string]bool, sinkLabel string) {
		for fk := range fields {
			obs := observations[fk]
			if obs == nil {
				continue
			}
			obs.HashOrVersionSink = true
			sinkSet[fk][sinkLabel] = true
		}
	}

	for pkgPath, files := range pkgFiles {
		for _, pf := range files {
			for _, decl := range pf.ast.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name == nil || fn.Body == nil {
					continue
				}
				varTypes := buildFuncTypeEnv(pkgPath, pf.imp, fn)
				varTaints := propagateLocalTaints(fn.Body, pkgPath, pf.imp, varTypes)

				// Detect streaming hash.Hash local variables (e.g. h := sha256.New()).
				hashWriters := make(map[string]string)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					as, ok := n.(*ast.AssignStmt)
					if !ok || len(as.Lhs) == 0 || len(as.Rhs) == 0 {
						return true
					}
					for i, lhs := range as.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || i >= len(as.Rhs) {
							continue
						}
						call, ok := as.Rhs[i].(*ast.CallExpr)
						if !ok {
							continue
						}
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
							if xid, ok := sel.X.(*ast.Ident); ok {
								if impPath, isHash := pf.imp.hashAliases[xid.Name]; isHash && strings.HasPrefix(sel.Sel.Name, "New") {
									hashWriters[id.Name] = impPath + "." + sel.Sel.Name
								}
							}
						}
					}
					return true
				})

				// Track LHS-only selector nodes so pure field writes (`b.Name = ...`) aren't counted as reads.
				assignLHSNodes := make(map[ast.Node]bool)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN {
						for _, lhs := range as.Lhs {
							assignLHSNodes[lhs] = true
						}
					}
					return true
				})

				enclosingLabel := pkgPath + "." + fn.Name.Name
				enclosingIsCtor := isSaltConstructorName(fn.Name.Name)

				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch cur := n.(type) {
					case *ast.SelectorExpr:
						if !assignLHSNodes[cur] && pkgPath != "internal/database" {
							if modelName := resolveModelOfExpr(cur.X, pkgPath, varTypes); modelName != "" {
								if m := models[modelName]; m != nil {
									if _, ok := m.Fields[cur.Sel.Name]; ok {
										fanoutSet[modelName+"."+cur.Sel.Name][pkgPath] = true
									}
								}
							}
						}

					case *ast.ReturnStmt:
						if enclosingIsCtor {
							for _, resExpr := range cur.Results {
								taints := collectExprTaints(resExpr, pkgPath, pf.imp, varTypes, varTaints)
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.AssignStmt:
						for i, lhs := range cur.Lhs {
							var rhs ast.Expr
							if len(cur.Rhs) == len(cur.Lhs) {
								rhs = cur.Rhs[i]
							} else if len(cur.Rhs) == 1 && i == 0 {
								rhs = cur.Rhs[0]
							}
							if rhs == nil {
								continue
							}
							if _, isFuncLit := rhs.(*ast.FuncLit); isFuncLit {
								continue
							}
							var targetName string
							switch l := lhs.(type) {
							case *ast.Ident:
								targetName = l.Name
							case *ast.SelectorExpr:
								targetName = l.Sel.Name
							}
							if targetName != "" && reSaltSinkName.MatchString(targetName) {
								taints := collectExprTaints(rhs, pkgPath, pf.imp, varTypes, varTaints)
								if !isSameNameVerbatimFieldCopy(targetName, taints) {
									recordSink(taints, enclosingLabel)
								}
							}
						}

					case *ast.KeyValueExpr:
						if kid, ok := cur.Key.(*ast.Ident); ok && reSaltSinkName.MatchString(kid.Name) {
							taints := collectExprTaints(cur.Value, pkgPath, pf.imp, varTypes, varTaints)
							if !isSameNameVerbatimFieldCopy(kid.Name, taints) {
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.CompositeLit:
						typeName := unwrapASTTypeName(cur.Type)
						if typeName != "" && reSaltSinkName.MatchString(typeName) {
							for _, elt := range cur.Elts {
								valExpr := elt
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									valExpr = kv.Value
								}
								taints := collectExprTaints(valExpr, pkgPath, pf.imp, varTypes, varTaints)
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.CallExpr:
						collectArgsTaints := func() map[string]bool {
							merged := make(map[string]bool)
							for _, arg := range cur.Args {
								for fk := range collectExprTaints(arg, pkgPath, pf.imp, varTypes, varTaints) {
									merged[fk] = true
								}
							}
							return merged
						}

						switch fun := cur.Fun.(type) {
						case *ast.Ident:
							if fun.Name == "hashRevision" || fun.Name == "sha256Hex" {
								recordSink(collectArgsTaints(), pkgPath+"."+fun.Name)
							} else if isSaltConstructorName(fun.Name) {
								recordSink(collectArgsTaints(), pkgPath+"."+fun.Name)
							}
						case *ast.SelectorExpr:
							if xid, ok := fun.X.(*ast.Ident); ok {
								if impPath, isHash := pf.imp.hashAliases[xid.Name]; isHash {
									recordSink(collectArgsTaints(), impPath+"."+fun.Sel.Name)
									return true
								}
								if pf.imp.filepathAls[xid.Name] && fun.Sel.Name == "Join" {
									recordSink(collectArgsTaints(), enclosingLabel+"[filepath.Join]")
									return true
								}
								if _, isHW := hashWriters[xid.Name]; isHW && fun.Sel.Name == "Write" {
									recordSink(collectArgsTaints(), enclosingLabel)
									return true
								}
								if targetPkg, ok := pf.imp.pkgAliases[xid.Name]; ok && isSaltConstructorName(fun.Sel.Name) {
									recordSink(collectArgsTaints(), targetPkg+"."+fun.Sel.Name)
									return true
								}
							}
							if fun.Sel.Name == "Set" && len(cur.Args) >= 2 {
								if lit, ok := cur.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
									if hdr, err := strconv.Unquote(lit.Value); err == nil && strings.EqualFold(hdr, "ETag") {
										taints := collectExprTaints(cur.Args[1], pkgPath, pf.imp, varTypes, varTaints)
										recordSink(taints, enclosingLabel+"[ETag]")
									}
								}
							} else if isSaltConstructorName(fun.Sel.Name) {
								if _, isStoreMethod := storeMethodReturns[fun.Sel.Name]; !isStoreMethod || fun.Sel.Name == "VisibilityCacheKey" {
									recordSink(collectArgsTaints(), enclosingLabel+"->"+fun.Sel.Name)
								}
							}
						}
					}
					return true
				})
			}
		}
	}

	for fk, obs := range observations {
		for p := range fanoutSet[fk] {
			obs.FanoutPackages = append(obs.FanoutPackages, p)
		}
		sort.Strings(obs.FanoutPackages)
		obs.CrossPackageFanout = len(obs.FanoutPackages)

		for s := range sinkSet[fk] {
			obs.Sinks = append(obs.Sinks, s)
		}
		sort.Strings(obs.Sinks)
	}
	return observations, nil
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func resolveCallReturns(
	call *ast.CallExpr,
	pkgPath string,
	imp saltFileImports,
	varTypes map[string]saltVarType,
	pkgFuncReturns map[string]map[string][]saltVarType,
	storeMethodReturns map[string][]saltVarType,
) []saltVarType {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return pkgFuncReturns[pkgPath]["func:"+fun.Name]
	case *ast.SelectorExpr:
		if xid, ok := fun.X.(*ast.Ident); ok {
			if targetPkg, ok := imp.pkgAliases[xid.Name]; ok {
				return pkgFuncReturns[targetPkg]["func:"+fun.Sel.Name]
			}
			if vt, ok := varTypes[xid.Name]; ok {
				if vt.Kind == "store" {
					return storeMethodReturns[fun.Sel.Name]
				}
				if vt.Kind == "local_struct" {
					return pkgFuncReturns[pkgPath]["method:"+vt.LocalStruct+"."+fun.Sel.Name]
				}
			}
		}
		if sel, ok := fun.X.(*ast.SelectorExpr); ok {
			if strings.EqualFold(sel.Sel.Name, "store") || strings.EqualFold(sel.Sel.Name, "db") {
				if rets := storeMethodReturns[fun.Sel.Name]; len(rets) > 0 {
					return rets
				}
			}
		}
		if rets := storeMethodReturns[fun.Sel.Name]; len(rets) > 0 {
			return rets
		}
	}
	return nil
}
