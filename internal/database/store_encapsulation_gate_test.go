package database

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type storeSubStructOwnership struct {
	fieldName    string
	typeName     string
	allowedFiles map[string]bool
}

var storeSubStructRules = []storeSubStructOwnership{
	{
		fieldName:    "fts",
		typeName:     "storeFTSState",
		allowedFiles: map[string]bool{"search_fts.go": true, "store.go": true},
	},
	{
		fieldName:    "authCache",
		typeName:     "storeAuthCacheState",
		allowedFiles: map[string]bool{"auth.go": true, "store.go": true},
	},
	{
		fieldName:    "upgrade",
		typeName:     "storeUpgradeState",
		allowedFiles: map[string]bool{"startup_upgrade.go": true, "store.go": true},
	},
	{
		fieldName:    "downloadStats",
		typeName:     "storeDownloadStatsState",
		allowedFiles: map[string]bool{"performance.go": true, "store.go": true},
	},
	{
		fieldName:    "shelf",
		typeName:     "storeShelfState",
		allowedFiles: map[string]bool{"shelf_cache.go": true, "store.go": true},
	},
}

var mutexLockMethods = map[string]bool{
	"Lock":     true,
	"Unlock":   true,
	"RLock":    true,
	"RUnlock":  true,
	"TryLock":  true,
	"TryRLock": true,
}

func isSyncMutexTypeExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok || pkgIdent.Name != "sync" {
		return false
	}
	return sel.Sel.Name == "Mutex" || sel.Sel.Name == "RWMutex"
}

func baseTypeIdentName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

func collectStoreEncapsulationSchema(files map[string]*ast.File) (map[string]map[string]bool, []string) {
	var errs []string
	structDefs := make(map[string]*ast.StructType)
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok {
					structDefs[ts.Name.Name] = st
				}
			}
		}
	}

	storeStruct := structDefs["Store"]
	if storeStruct == nil {
		return nil, []string{"type Store struct not found in internal/database"}
	}
	storeFieldTypes := make(map[string]string)
	for _, field := range storeStruct.Fields.List {
		tName := baseTypeIdentName(field.Type)
		for _, name := range field.Names {
			storeFieldTypes[name.Name] = tName
		}
	}

	// Map each sub-struct type name to its mutex field names.
	mutexFieldsByType := make(map[string]map[string]bool, len(storeSubStructRules))
	for _, rule := range storeSubStructRules {
		gotType := storeFieldTypes[rule.fieldName]
		if gotType != rule.typeName {
			errs = append(errs, fmt.Sprintf("Store.%s has type %q, want %q", rule.fieldName, gotType, rule.typeName))
		}
		st := structDefs[rule.typeName]
		if st == nil {
			errs = append(errs, fmt.Sprintf("sub-struct type %s not found in internal/database", rule.typeName))
			continue
		}
		mFields := make(map[string]bool)
		for _, field := range st.Fields.List {
			if isSyncMutexTypeExpr(field.Type) {
				for _, name := range field.Names {
					mFields[name.Name] = true
				}
			}
		}
		if len(mFields) == 0 {
			errs = append(errs, fmt.Sprintf("sub-struct type %s owns 0 sync.Mutex/sync.RWMutex fields", rule.typeName))
		}
		mutexFieldsByType[rule.typeName] = mFields
	}
	return mutexFieldsByType, errs
}

func scanStoreEncapsulationViolations(
	fset *token.FileSet,
	files map[string]*ast.File,
	mutexFieldsByType map[string]map[string]bool,
) []string {
	ruleByField := make(map[string]storeSubStructOwnership, len(storeSubStructRules))
	ruleByType := make(map[string]storeSubStructOwnership, len(storeSubStructRules))
	for _, rule := range storeSubStructRules {
		ruleByField[rule.fieldName] = rule
		ruleByType[rule.typeName] = rule
	}

	fileNames := make([]string, 0, len(files))
	for name := range files {
		fileNames = append(fileNames, name)
	}
	sort.Strings(fileNames)

	var violations []string
	for _, fileName := range fileNames {
		f := files[fileName]
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}

			// Track local identifier types (receiver, params, short var aliases to sub-structs).
			varTypes := make(map[string]string)
			if fn.Recv != nil {
				for _, field := range fn.Recv.List {
					tName := baseTypeIdentName(field.Type)
					for _, name := range field.Names {
						varTypes[name.Name] = tName
					}
				}
			}
			if fn.Type.Params != nil {
				for _, field := range fn.Type.Params.List {
					tName := baseTypeIdentName(field.Type)
					for _, name := range field.Names {
						varTypes[name.Name] = tName
					}
				}
			}

			// Collect aliases like `st := &s.fts` or `st := s.fts`.
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok || len(assign.Lhs) != len(assign.Rhs) {
					return true
				}
				for i, rhs := range assign.Rhs {
					lhsIdent, ok := assign.Lhs[i].(*ast.Ident)
					if !ok {
						continue
					}
					expr := rhs
					if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
						expr = u.X
					}
					if sel, ok := expr.(*ast.SelectorExpr); ok {
						if xIdent, ok := sel.X.(*ast.Ident); ok && varTypes[xIdent.Name] == "Store" {
							if rule, exists := ruleByField[sel.Sel.Name]; exists {
								varTypes[lhsIdent.Name] = rule.typeName
							}
						}
					}
				}
				return true
			})

			reported := make(map[token.Pos]bool)
			checkRule := func(pos token.Pos, rule storeSubStructOwnership, detail string) {
				if rule.allowedFiles[fileName] {
					return
				}
				if reported[pos] {
					return
				}
				reported[pos] = true
				line := fset.Position(pos).Line
				allowed := make([]string, 0, len(rule.allowedFiles))
				for af := range rule.allowedFiles {
					allowed = append(allowed, af)
				}
				sort.Strings(allowed)
				violations = append(violations, fmt.Sprintf(
					"%s:%d: forbidden direct access to %s (%s); only %v may touch its private mutex",
					fileName, line, detail, rule.typeName, allowed,
				))
			}

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					// Explicit check for `<store>.<subField>.<mutexField>.(Lock|RLock|Unlock|RUnlock|TryLock|TryRLock)()`
					// and `<subVar>.<mutexField>.(Lock|...)()`.
					callSel, ok := node.Fun.(*ast.SelectorExpr)
					if !ok || !mutexLockMethods[callSel.Sel.Name] {
						return true
					}
					muSel, ok := callSel.X.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch base := muSel.X.(type) {
					case *ast.SelectorExpr:
						// e.g. s.fts.mu.Lock()
						if xIdent, ok := base.X.(*ast.Ident); ok && varTypes[xIdent.Name] == "Store" {
							if rule, exists := ruleByField[base.Sel.Name]; exists && mutexFieldsByType[rule.typeName][muSel.Sel.Name] {
								checkRule(muSel.Pos(), rule, fmt.Sprintf("Store.%s.%s.%s()", rule.fieldName, muSel.Sel.Name, callSel.Sel.Name))
							}
						}
					case *ast.Ident:
						// e.g. f.mu.Lock() inside a method on *storeFTSState or via alias
						if tName, ok := varTypes[base.Name]; ok {
							if rule, exists := ruleByType[tName]; exists && mutexFieldsByType[rule.typeName][muSel.Sel.Name] {
								checkRule(muSel.Pos(), rule, fmt.Sprintf("%s.%s.%s()", rule.typeName, muSel.Sel.Name, callSel.Sel.Name))
							}
						}
					}
				case *ast.SelectorExpr:
					// Also forbid taking or referencing `<store>.<subField>.<mutexField>` (e.g. `mu := &s.fts.mu`)
					// or `<subVar>.<mutexField>` outside the owning implementation files.
					switch base := node.X.(type) {
					case *ast.SelectorExpr:
						if xIdent, ok := base.X.(*ast.Ident); ok && varTypes[xIdent.Name] == "Store" {
							if rule, exists := ruleByField[base.Sel.Name]; exists && mutexFieldsByType[rule.typeName][node.Sel.Name] {
								checkRule(node.Pos(), rule, fmt.Sprintf("Store.%s.%s", rule.fieldName, node.Sel.Name))
							}
						}
					case *ast.Ident:
						if tName, ok := varTypes[base.Name]; ok {
							if rule, exists := ruleByType[tName]; exists && mutexFieldsByType[rule.typeName][node.Sel.Name] {
								checkRule(node.Pos(), rule, fmt.Sprintf("%s.%s", rule.typeName, node.Sel.Name))
							}
						}
					}
				}
				return true
			})
		}
	}
	return violations
}

func TestStoreSubStructMutexEncapsulationGate(t *testing.T) {
	t.Parallel()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	entries, err := os.ReadDir(wd)
	if err != nil {
		t.Fatalf("read dir %s: %v", wd, err)
	}

	fset := token.NewFileSet()
	prodFiles := make(map[string]*ast.File)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(wd, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		prodFiles[name] = f
	}
	if len(prodFiles) == 0 {
		t.Fatal("expected production Go files in internal/database")
	}

	mutexFieldsByType, schemaErrs := collectStoreEncapsulationSchema(prodFiles)
	if len(schemaErrs) > 0 {
		t.Fatalf("Store sub-struct encapsulation schema error(s):\n  - %s", strings.Join(schemaErrs, "\n  - "))
	}

	violations := scanStoreEncapsulationViolations(fset, prodFiles, mutexFieldsByType)
	if len(violations) > 0 {
		t.Fatalf("Store sub-struct mutex encapsulation violation(s):\n  - %s", strings.Join(violations, "\n  - "))
	}

	t.Run("SelfTest", func(t *testing.T) {
		baseSrc := `package database
import "sync"
type storeFTSState struct { mu sync.Mutex }
type storeAuthCacheState struct { mu sync.RWMutex }
type storeUpgradeState struct { mu sync.Mutex; bookVerHookMu sync.RWMutex }
type storeDownloadStatsState struct { mu sync.Mutex }
type storeShelfState struct { mu sync.Mutex }
type Store struct {
	fts           storeFTSState
	authCache     storeAuthCacheState
	upgrade       storeUpgradeState
	downloadStats storeDownloadStatsState
	shelf         storeShelfState
}
`
		cases := []struct {
			name      string
			fileName  string
			src       string
			wantCount int
		}{
			{
				name:     "owner files allowed",
				fileName: "search_fts.go",
				src: `package database
func (s *Store) ok() { s.fts.mu.Lock(); s.fts.mu.Unlock() }`,
				wantCount: 0,
			},
			{
				name:     "catalog locking fts mutex rejected",
				fileName: "catalog.go",
				src: `package database
func (s *Store) bad() { s.fts.mu.Lock(); defer s.fts.mu.Unlock() }`,
				wantCount: 2,
			},
			{
				name:     "users locking authCache mutex rejected",
				fileName: "users.go",
				src: `package database
func (s *Store) bad() { s.authCache.mu.RLock(); s.authCache.mu.RUnlock() }`,
				wantCount: 2,
			},
			{
				name:     "union locking upgrade and bookVerHookMu rejected",
				fileName: "union.go",
				src: `package database
func (s *Store) bad() { s.upgrade.mu.Lock(); s.upgrade.bookVerHookMu.RLock() }`,
				wantCount: 2,
			},
			{
				name:     "catalog locking downloadStats and shelf mutexes rejected",
				fileName: "catalog.go",
				src: `package database
func (s *Store) bad() { s.downloadStats.mu.Lock(); s.shelf.mu.Lock() }`,
				wantCount: 2,
			},
			{
				name:     "aliased sub-struct or mutex pointer in non-owner rejected",
				fileName: "catalog.go",
				src: `package database
func (s *Store) bad() {
	st := &s.fts
	st.mu.Lock()
	m := &s.shelf.mu
	m.Lock()
}`,
				wantCount: 2,
			},
			{
				name:     "method on sub-struct placed in non-owner file rejected",
				fileName: "catalog.go",
				src: `package database
func (f *storeFTSState) bad() { f.mu.Lock() }`,
				wantCount: 1,
			},
		}

		for _, tc := range cases {
			tfset := token.NewFileSet()
			storeAST, err := parser.ParseFile(tfset, "store.go", baseSrc, 0)
			if err != nil {
				t.Fatalf("%s: parse base store.go: %v", tc.name, err)
			}
			caseAST, err := parser.ParseFile(tfset, tc.fileName, tc.src, 0)
			if err != nil {
				t.Fatalf("%s: parse %s: %v", tc.name, tc.fileName, err)
			}
			sampleFiles := map[string]*ast.File{
				"store.go":  storeAST,
				tc.fileName: caseAST,
			}
			mFields, sErrs := collectStoreEncapsulationSchema(sampleFiles)
			if len(sErrs) != 0 {
				t.Fatalf("%s: unexpected schema errs: %v", tc.name, sErrs)
			}
			got := scanStoreEncapsulationViolations(tfset, sampleFiles, mFields)
			if len(got) != tc.wantCount {
				t.Errorf("%s: got %d violations (%v), want %d", tc.name, len(got), got, tc.wantCount)
			}
		}
	})
}
