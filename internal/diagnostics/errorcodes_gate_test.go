package diagnostics

import (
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
)

var (
	reErrorCodeFormat = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	reRawJSONCodeLit  = regexp.MustCompile(`"code"\s*:\s*"([A-Z][A-Z0-9_]{1,63})"`)
)

type parsedErrorCodesDoc struct {
	Active  map[string]int // code -> 1-based line number
	Retired map[string]int // code -> 1-based line number
}

func parseErrorCodesMarkdown(raw string) (parsedErrorCodesDoc, []string) {
	doc := parsedErrorCodesDoc{
		Active:  make(map[string]int),
		Retired: make(map[string]int),
	}
	var errs []string
	section := ""
	hasActiveSection := false
	hasRetiredSection := false

	for idx, line := range strings.Split(raw, "\n") {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "## Active Error Codes"):
			section = "active"
			hasActiveSection = true
			continue
		case strings.HasPrefix(trimmed, "## Retired Error Codes"):
			section = "retired"
			hasRetiredSection = true
			continue
		case strings.HasPrefix(trimmed, "## "):
			section = ""
			continue
		}
		if section == "" || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cols := strings.Split(strings.Trim(trimmed, "|"), "|")
		if len(cols) < 4 {
			continue
		}
		first := strings.TrimSpace(cols[0])
		if first == "" || strings.EqualFold(first, "Code") || strings.Trim(first, "- ") == "" {
			continue
		}
		code := strings.Trim(first, "` ")
		if !reErrorCodeFormat.MatchString(code) {
			errs = append(errs, "line "+strconv.Itoa(lineNo)+": invalid error code format "+strconv.Quote(code)+" (must match ^[A-Z][A-Z0-9_]{1,63}$)")
			continue
		}
		if section == "active" {
			if prev, dup := doc.Active[code]; dup {
				errs = append(errs, "line "+strconv.Itoa(lineNo)+": duplicate active error code "+code+" (already defined at line "+strconv.Itoa(prev)+")")
				continue
			}
			doc.Active[code] = lineNo
		} else {
			if prev, dup := doc.Retired[code]; dup {
				errs = append(errs, "line "+strconv.Itoa(lineNo)+": duplicate retired tombstone "+code+" (already defined at line "+strconv.Itoa(prev)+")")
				continue
			}
			if strings.TrimSpace(cols[3]) == "" {
				errs = append(errs, "line "+strconv.Itoa(lineNo)+": retired tombstone "+code+" must document a retirement reason in column 4")
			}
			doc.Retired[code] = lineNo
		}
	}

	if !hasActiveSection {
		errs = append(errs, "missing required section heading '## Active Error Codes'")
	}
	if !hasRetiredSection {
		errs = append(errs, "missing required section heading '## Retired Error Codes (Tombstones)'")
	}

	// Rule: retired tombstones must NEVER be reused in active registry.
	for code, activeLine := range doc.Active {
		if retiredLine, reused := doc.Retired[code]; reused {
			errs = append(errs, "tombstone reuse violation: "+code+" appears in both Active (line "+strconv.Itoa(activeLine)+") and Retired (line "+strconv.Itoa(retiredLine)+")")
		}
	}
	return doc, errs
}

func extractProductionErrorCodes(t *testing.T, repoRoot string, scanDirs ...string) map[string][]string {
	t.Helper()
	if len(scanDirs) == 0 {
		scanDirs = []string{"internal", "cmd"}
	}
	found := make(map[string][]string)
	add := func(code, loc string) {
		if !reErrorCodeFormat.MatchString(code) {
			return
		}
		found[code] = append(found[code], loc)
	}
	stringLit := func(expr ast.Expr) (string, bool) {
		lit, ok := expr.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return "", false
		}
		return s, true
	}
	isHTTPStatusExpr := func(expr ast.Expr) bool {
		switch x := expr.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "http" && strings.HasPrefix(x.Sel.Name, "Status") {
				return true
			}
		case *ast.BasicLit:
			if x.Kind == token.INT {
				if n, err := strconv.Atoi(x.Value); err == nil && n >= 400 && n <= 599 {
					return true
				}
			}
		}
		return false
	}

	fset := token.NewFileSet()
	for _, dirName := range scanDirs {
		scanRoot := filepath.Join(repoRoot, filepath.FromSlash(dirName))
		err := filepath.WalkDir(scanRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			isHTTPServerPkg := strings.HasPrefix(relSlash, "internal/httpserver/")

			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}

			locOf := func(pos token.Pos) string {
				p := fset.Position(pos)
				return relSlash + ":" + strconv.Itoa(p.Line)
			}

			for _, decl := range file.Decls {
				fd, isFunc := decl.(*ast.FuncDecl)
				isClassifyError := isFunc && relSlash == "internal/diagnostics/diagnostics.go" && fd.Name.Name == "ClassifyError"

				ast.Inspect(decl, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.CallExpr:
						var fnName string
						switch fn := x.Fun.(type) {
						case *ast.Ident:
							fnName = fn.Name
						case *ast.SelectorExpr:
							fnName = fn.Sel.Name
						}
						switch fnName {
						case "writeError":
							if len(x.Args) >= 3 {
								if s, ok := stringLit(x.Args[2]); ok {
									add(s, locOf(x.Args[2].Pos()))
								}
							}
						case "writeEPUBError":
							if len(x.Args) >= 1 {
								if s, ok := stringLit(x.Args[0]); ok {
									add(s, locOf(x.Args[0].Pos()))
								}
							}
						case "writeKomgaThumbnailErrorOrHead":
							if len(x.Args) >= 4 {
								if s, ok := stringLit(x.Args[3]); ok {
									add(s, locOf(x.Args[3].Pos()))
								}
							}
						case "readBoundedFeedbackField":
							if len(x.Args) >= 4 {
								if s, ok := stringLit(x.Args[3]); ok {
									add(s, locOf(x.Args[3].Pos()))
								}
							}
						case "WriteString":
							if isHTTPServerPkg && len(x.Args) >= 2 {
								ast.Inspect(x.Args[1], func(sub ast.Node) bool {
									expr, ok := sub.(ast.Expr)
									if !ok {
										return true
									}
									if s, ok := stringLit(expr); ok {
										for _, m := range reRawJSONCodeLit.FindAllStringSubmatch(s, -1) {
											if len(m) == 2 {
												add(m[1], locOf(sub.Pos()))
											}
										}
									}
									return true
								})
							}
						}
					case *ast.CompositeLit:
						if id, ok := x.Type.(*ast.Ident); ok && id.Name == "archiveDiagnosticError" && len(x.Elts) >= 2 {
							if s, ok := stringLit(x.Elts[1]); ok {
								add(s, locOf(x.Elts[1].Pos()))
							}
						}
						for _, elt := range x.Elts {
							kv, ok := elt.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							if keyID, ok := kv.Key.(*ast.Ident); ok && keyID.Name == "Code" {
								if s, ok := stringLit(kv.Value); ok {
									add(s, locOf(kv.Value.Pos()))
								}
							}
							if keyStr, ok := stringLit(kv.Key); ok && keyStr == "code" {
								if s, ok := stringLit(kv.Value); ok {
									add(s, locOf(kv.Value.Pos()))
								}
							}
						}
					case *ast.AssignStmt:
						if isHTTPServerPkg && len(x.Lhs) == len(x.Rhs) {
							for i, lhs := range x.Lhs {
								id, ok := lhs.(*ast.Ident)
								if !ok {
									continue
								}
								if id.Name == "code" || id.Name == "errCode" || id.Name == "invalidCode" {
									if s, ok := stringLit(x.Rhs[i]); ok {
										add(s, locOf(x.Rhs[i].Pos()))
									}
								}
							}
						}
					case *ast.ReturnStmt:
						if isClassifyError {
							for _, res := range x.Results {
								if s, ok := stringLit(res); ok {
									add(s, locOf(res.Pos()))
								}
							}
						} else if isHTTPServerPkg && len(x.Results) >= 2 {
							for i := 0; i+1 < len(x.Results); i++ {
								if isHTTPStatusExpr(x.Results[i]) {
									if s, ok := stringLit(x.Results[i+1]); ok {
										add(s, locOf(x.Results[i+1].Pos()))
									}
								}
							}
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", scanRoot, err)
		}
	}
	return found
}

func TestErrorCodesRegistryGate(t *testing.T) {
	t.Parallel()

	// 1. Self-test the parser/validator against format errors, duplicates, and tombstone reuse.
	t.Run("ValidatorSelfTest", func(t *testing.T) {
		sample := `# Machine Error Codes Registry

## Active Error Codes

| Code | Layer | HTTP / Scope | Description |
| --- | --- | --- | --- |
| ` + "`VALID_CODE`" + ` | ` + "`httpserver`" + ` | 400 | ok |
| ` + "`VALID_CODE`" + ` | ` + "`httpserver`" + ` | 400 | dup |
| ` + "`bad-lowercase`" + ` | ` + "`httpserver`" + ` | 400 | invalid format |
| ` + "`REUSED_TOMBSTONE`" + ` | ` + "`httpserver`" + ` | 400 | reused retired code |

## Retired Error Codes (Tombstones)

| Code | Retired Since | Replacement | Reason |
| --- | --- | --- | --- |
| ` + "`REUSED_TOMBSTONE`" + ` | v4.0.0 | ` + "`VALID_CODE`" + ` | retired |
`
		_, errs := parseErrorCodesMarkdown(sample)
		joined := strings.Join(errs, "\n")
		for _, want := range []string{"duplicate active error code VALID_CODE", "invalid error code format", "tombstone reuse violation: REUSED_TOMBSTONE"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected validator error %q, got:\n%s", want, joined)
			}
		}
	})

	// 2. Parse real docs/ERRORCODES.md and verify syntax, uniqueness, and zero tombstone reuse.
	docPath := filepath.Join("..", "..", "docs", "ERRORCODES.md")
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	doc, parseErrs := parseErrorCodesMarkdown(string(raw))
	if len(parseErrs) > 0 {
		t.Fatalf("docs/ERRORCODES.md validation errors:\n  %s", strings.Join(parseErrs, "\n  "))
	}

	// Confirm core sentinel codes are present in active registry.
	for _, mustExist := range []string{
		"EPUB_DRM_UNSUPPORTED",
		"PDF_PASSWORD_NOT_SUPPORTED",
		"CELLULAR_CONFIRM_REQUIRED",
		"RANGE_NOT_SUPPORTED",
		"CSRF_REJECTED",
	} {
		if _, ok := doc.Active[mustExist]; !ok {
			t.Fatalf("docs/ERRORCODES.md missing required active error code %q", mustExist)
		}
	}

	t.Run("ScansCmdDirectorySelfTest", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "internal", "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "cmd", "server"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "internal", "pkg", "a.go"), []byte("package pkg\ntype E struct{ Code string }\nvar _ = E{Code: \"INTERNAL_SAMPLE_CODE\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "cmd", "server", "b.go"), []byte("package main\ntype E struct{ Code string }\nvar _ = E{Code: \"CMD_SAMPLE_CODE\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := extractProductionErrorCodes(t, tmp, "internal", "cmd")
		if len(got["INTERNAL_SAMPLE_CODE"]) != 1 || len(got["CMD_SAMPLE_CODE"]) != 1 {
			t.Fatalf("expected both internal/ and cmd/ codes to be extracted, got %v", got)
		}
	})

	// 3. Enforce strict bidirectional alignment with production source code (internal/ + cmd/).
	srcCodes := extractProductionErrorCodes(t, filepath.Join("..", ".."), "internal", "cmd")

	var missingInDoc []string
	var reusedInSrc []string
	for code, locs := range srcCodes {
		if _, retired := doc.Retired[code]; retired {
			reusedInSrc = append(reusedInSrc, code+" ("+strings.Join(locs, ", ")+")")
		}
		if _, ok := doc.Active[code]; !ok {
			missingInDoc = append(missingInDoc, code+" ("+strings.Join(locs, ", ")+")")
		}
	}
	var staleInDoc []string
	for code := range doc.Active {
		if _, ok := srcCodes[code]; !ok {
			staleInDoc = append(staleInDoc, code)
		}
	}
	sort.Strings(missingInDoc)
	sort.Strings(reusedInSrc)
	sort.Strings(staleInDoc)

	if len(reusedInSrc) > 0 {
		t.Fatalf("production source reuses retired tombstone error codes:\n  %s", strings.Join(reusedInSrc, "\n  "))
	}
	if len(missingInDoc) > 0 {
		t.Fatalf("production source emits undocumented error codes not in docs/ERRORCODES.md:\n  %s", strings.Join(missingInDoc, "\n  "))
	}
	if len(staleInDoc) > 0 {
		t.Fatalf("docs/ERRORCODES.md lists active error codes no longer emitted in source (move to Retired Tombstones):\n  %s", strings.Join(staleInDoc, "\n  "))
	}

	t.Logf("docs/ERRORCODES.md gate passed: active=%d retired=%d sourceMatched=%d", len(doc.Active), len(doc.Retired), len(srcCodes))
}
