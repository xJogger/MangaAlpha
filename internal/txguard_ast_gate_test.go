package internal_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	txGuardModulePath  = "github.com/xJogger/fake-komga-115"
	txGuardNetguardPkg = txGuardModulePath + "/internal/netguard"
	txGuardLocalfsPkg  = txGuardModulePath + "/internal/localfs"
	txGuardNetHTTPPkg  = "net/http"
	txGuardOSPkg       = "os"
)

var txGuardEntryNames = map[string]bool{
	"WithTx":        true,
	"WithTxCtx":     true,
	"withConnTx":    true,
	"withConnTxCtx": true,
	"withDBTx":      true,
	"withDBTxCtx":   true,
}

var txGuardImperativeBeginNames = map[string]bool{
	"beginTx":     true,
	"beginDBTx":   true,
	"beginConnTx": true,
}

var txGuardForbiddenMethodOrFuncNames = map[string]string{
	"DrainSearchFTSDirty":      "DrainSearchFTSDirty (acquires fts.mu -> beginTx; deadlocks under main DB tx)",
	"FlushSearchFTSDirtyBatch": "FlushSearchFTSDirtyBatch (acquires fts.mu -> beginTx; deadlocks under main DB tx)",
	"withHeavyTaskDB":          "withHeavyTaskDB (opens separate SQLite handle; WAL single-writer deadlock under tx)",
	"withHeavyTaskConn":        "withHeavyTaskConn (opens separate SQLite handle; WAL single-writer deadlock under tx)",
	"withHeavyTaskConnIfLarge": "withHeavyTaskConnIfLarge (opens separate SQLite handle; WAL single-writer deadlock under tx)",
}

var txGuardForbiddenNetHTTPFuncs = map[string]bool{
	"Get":      true,
	"Head":     true,
	"Post":     true,
	"PostForm": true,
}

type txGuardFileImports struct {
	aliases map[string]string // alias -> import path
	dotPkgs map[string]bool   // import paths dot-imported
}

func txGuardCollectImports(f *ast.File) txGuardFileImports {
	info := txGuardFileImports{
		aliases: make(map[string]string),
		dotPkgs: make(map[string]bool),
	}
	for _, spec := range f.Imports {
		pathVal, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name == nil {
			parts := strings.Split(pathVal, "/")
			info.aliases[parts[len(parts)-1]] = pathVal
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			info.dotPkgs[pathVal] = true
		default:
			info.aliases[spec.Name.Name] = pathVal
		}
	}
	return info
}

type txGuardParsedFile struct {
	relPath string
	astFile *ast.File
	imports txGuardFileImports
}

type txGuardFuncEntry struct {
	file    *txGuardParsedFile
	decl    *ast.FuncDecl
	recvTyp string
	key     string
}

type txGuardPkgIndex struct {
	files            []*txGuardParsedFile
	funcs            map[string]*txGuardFuncEntry            // funcName -> entry
	methodsByType    map[string]map[string]*txGuardFuncEntry // recvType -> methodName -> entry
	methodsByName    map[string][]*txGuardFuncEntry          // methodName -> entries
	structFieldTypes map[string]map[string]string            // structType -> field -> resolved type tag
	funcReturnTypes  map[string]string                       // funcKey -> resolved return type tag
	wrapperParamIdx  map[string]int                          // funcKey -> callback param index for thin tx wrappers
}

func txGuardExprTypeTag(expr ast.Expr, imps txGuardFileImports) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.Ident:
			if t.Name == "Client" && imps.dotPkgs[txGuardNetHTTPPkg] {
				return "net/http.Client"
			}
			return t.Name
		case *ast.SelectorExpr:
			if pkgIdent, ok := t.X.(*ast.Ident); ok {
				if pkgPath, exists := imps.aliases[pkgIdent.Name]; exists {
					return pkgPath + "." + t.Sel.Name
				}
				return pkgIdent.Name + "." + t.Sel.Name
			}
			return ""
		default:
			return ""
		}
	}
}

func txGuardFuncKey(recvTyp, name string) string {
	if recvTyp == "" {
		return name
	}
	return recvTyp + "." + name
}

func txGuardIsTxCallbackParamType(expr ast.Expr) bool {
	ft, ok := expr.(*ast.FuncType)
	if !ok || ft.Params == nil {
		return false
	}
	// Match func(*sql.Tx) error or func(context.Context, *sql.Tx) error.
	var paramTypes []string
	for _, field := range ft.Params.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for range n {
			paramTypes = append(paramTypes, txGuardRawTypeName(field.Type))
		}
	}
	if len(paramTypes) == 1 && paramTypes[0] == "sql.Tx" {
		return true
	}
	if len(paramTypes) == 2 && paramTypes[0] == "context.Context" && paramTypes[1] == "sql.Tx" {
		return true
	}
	return false
}

func txGuardRawTypeName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.Ident:
			return t.Name
		case *ast.SelectorExpr:
			if x, ok := t.X.(*ast.Ident); ok {
				return x.Name + "." + t.Sel.Name
			}
			return t.Sel.Name
		default:
			return ""
		}
	}
}

func txGuardBuildPkgIndex(files []*txGuardParsedFile) *txGuardPkgIndex {
	idx := &txGuardPkgIndex{
		files:            files,
		funcs:            make(map[string]*txGuardFuncEntry),
		methodsByType:    make(map[string]map[string]*txGuardFuncEntry),
		methodsByName:    make(map[string][]*txGuardFuncEntry),
		structFieldTypes: make(map[string]map[string]string),
		funcReturnTypes:  make(map[string]string),
		wrapperParamIdx:  make(map[string]int),
	}

	for _, pf := range files {
		for _, decl := range pf.astFile.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					fields := make(map[string]string)
					for _, field := range st.Fields.List {
						tag := txGuardExprTypeTag(field.Type, pf.imports)
						if tag == "" {
							continue
						}
						for _, name := range field.Names {
							fields[name.Name] = tag
						}
					}
					idx.structFieldTypes[ts.Name.Name] = fields
				}
			case *ast.FuncDecl:
				if d.Name == nil {
					continue
				}
				recvTyp := ""
				if d.Recv != nil && len(d.Recv.List) > 0 {
					recvTyp = txGuardExprTypeTag(d.Recv.List[0].Type, pf.imports)
				}
				key := txGuardFuncKey(recvTyp, d.Name.Name)
				entry := &txGuardFuncEntry{
					file:    pf,
					decl:    d,
					recvTyp: recvTyp,
					key:     key,
				}
				if recvTyp == "" {
					idx.funcs[d.Name.Name] = entry
				} else {
					if idx.methodsByType[recvTyp] == nil {
						idx.methodsByType[recvTyp] = make(map[string]*txGuardFuncEntry)
					}
					idx.methodsByType[recvTyp][d.Name.Name] = entry
					idx.methodsByName[d.Name.Name] = append(idx.methodsByName[d.Name.Name], entry)
				}
				if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
					// Record the first result's type tag (e.g., *http.Client helper methods).
					if tag := txGuardExprTypeTag(d.Type.Results.List[0].Type, pf.imports); tag != "" {
						idx.funcReturnTypes[key] = tag
					}
				}
			}
		}
	}

	// Detect thin same-package tx wrapper helpers that simply forward a callback
	// parameter directly to WithTx/WithTxCtx/withConnTx/withDBTx (e.g., writeTx / withArchiveTx).
	for _, pf := range files {
		for _, decl := range pf.astFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name == nil || txGuardEntryNames[fn.Name.Name] {
				continue
			}
			recvTyp := ""
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				recvTyp = txGuardExprTypeTag(fn.Recv.List[0].Type, pf.imports)
			}
			key := txGuardFuncKey(recvTyp, fn.Name.Name)
			paramIdxByName := make(map[string]int)
			argIndex := 0
			if fn.Type.Params != nil {
				for _, field := range fn.Type.Params.List {
					isCB := txGuardIsTxCallbackParamType(field.Type)
					if len(field.Names) == 0 {
						argIndex++
						continue
					}
					for _, name := range field.Names {
						if isCB {
							paramIdxByName[name.Name] = argIndex
						}
						argIndex++
					}
				}
			}
			if len(paramIdxByName) == 0 {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				callName := txGuardDirectCallName(call.Fun)
				if !txGuardEntryNames[callName] {
					return true
				}
				if lastIdent, ok := call.Args[len(call.Args)-1].(*ast.Ident); ok {
					if pIdx, exists := paramIdxByName[lastIdent.Name]; exists {
						idx.wrapperParamIdx[key] = pIdx
					}
				}
				return true
			})
		}
	}

	return idx
}

func txGuardDirectCallName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	default:
		return ""
	}
}

type txGuardLocalEnv struct {
	pkg      *txGuardPkgIndex
	file     *txGuardParsedFile
	varTypes map[string]string
	funcLits map[string]*ast.FuncLit
}

func txGuardNewLocalEnv(pkg *txGuardPkgIndex, pf *txGuardParsedFile, decl *ast.FuncDecl) *txGuardLocalEnv {
	env := &txGuardLocalEnv{
		pkg:      pkg,
		file:     pf,
		varTypes: make(map[string]string),
		funcLits: make(map[string]*ast.FuncLit),
	}
	if decl == nil {
		return env
	}
	if decl.Recv != nil {
		for _, field := range decl.Recv.List {
			tag := txGuardExprTypeTag(field.Type, pf.imports)
			for _, name := range field.Names {
				env.varTypes[name.Name] = tag
			}
		}
	}
	if decl.Type.Params != nil {
		for _, field := range decl.Type.Params.List {
			tag := txGuardExprTypeTag(field.Type, pf.imports)
			for _, name := range field.Names {
				env.varTypes[name.Name] = tag
			}
		}
	}
	if decl.Body != nil {
		env.collectLocals(decl.Body)
	}
	return env
}

func (e *txGuardLocalEnv) cloneWithFuncLit(lit *ast.FuncLit) *txGuardLocalEnv {
	child := &txGuardLocalEnv{
		pkg:      e.pkg,
		file:     e.file,
		varTypes: make(map[string]string, len(e.varTypes)+4),
		funcLits: make(map[string]*ast.FuncLit, len(e.funcLits)+2),
	}
	for k, v := range e.varTypes {
		child.varTypes[k] = v
	}
	for k, v := range e.funcLits {
		child.funcLits[k] = v
	}
	if lit != nil && lit.Type != nil && lit.Type.Params != nil {
		for _, field := range lit.Type.Params.List {
			tag := txGuardExprTypeTag(field.Type, e.file.imports)
			for _, name := range field.Names {
				child.varTypes[name.Name] = tag
			}
		}
	}
	if lit != nil && lit.Body != nil {
		child.collectLocals(lit.Body)
	}
	return child
}

func (e *txGuardLocalEnv) collectLocals(body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			explicitTag := ""
			if node.Type != nil {
				explicitTag = txGuardExprTypeTag(node.Type, e.file.imports)
			}
			for i, name := range node.Names {
				if explicitTag != "" {
					e.varTypes[name.Name] = explicitTag
				}
				if i < len(node.Values) {
					if lit, ok := node.Values[i].(*ast.FuncLit); ok {
						e.funcLits[name.Name] = lit
					} else if explicitTag == "" {
						if tag := e.inferExprType(node.Values[i]); tag != "" {
							e.varTypes[name.Name] = tag
						}
					}
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) == len(node.Rhs) {
				for i, rhs := range node.Rhs {
					lhsIdent, ok := node.Lhs[i].(*ast.Ident)
					if !ok || lhsIdent.Name == "_" {
						continue
					}
					if lit, ok := rhs.(*ast.FuncLit); ok {
						e.funcLits[lhsIdent.Name] = lit
					} else if tag := e.inferExprType(rhs); tag != "" {
						e.varTypes[lhsIdent.Name] = tag
					}
				}
			} else if len(node.Rhs) == 1 && len(node.Lhs) >= 1 {
				// Handle `client, err := newClient()` where first return value is *http.Client.
				if lhsIdent, ok := node.Lhs[0].(*ast.Ident); ok && lhsIdent.Name != "_" {
					if tag := e.inferExprType(node.Rhs[0]); tag != "" {
						e.varTypes[lhsIdent.Name] = tag
					}
				}
			}
		}
		return true
	})
}

func (e *txGuardLocalEnv) inferExprType(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return e.inferExprType(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return e.inferExprType(x.X)
		}
		return ""
	case *ast.StarExpr:
		return e.inferExprType(x.X)
	case *ast.CompositeLit:
		return txGuardExprTypeTag(x.Type, e.file.imports)
	case *ast.Ident:
		return e.varTypes[x.Name]
	case *ast.SelectorExpr:
		if pkgIdent, ok := x.X.(*ast.Ident); ok {
			if pkgPath, exists := e.file.imports.aliases[pkgIdent.Name]; exists {
				if pkgPath == txGuardNetHTTPPkg && x.Sel.Name == "DefaultClient" {
					return "net/http.Client"
				}
				return pkgPath + "." + x.Sel.Name
			}
		}
		baseTag := e.inferExprType(x.X)
		if baseTag != "" {
			if fields, ok := e.pkg.structFieldTypes[baseTag]; ok {
				if fTag, exists := fields[x.Sel.Name]; exists {
					return fTag
				}
			}
		}
		return ""
	case *ast.CallExpr:
		if ident, ok := x.Fun.(*ast.Ident); ok {
			if ident.Name == "new" && len(x.Args) == 1 {
				return txGuardExprTypeTag(x.Args[0], e.file.imports)
			}
			if retTag, ok := e.pkg.funcReturnTypes[ident.Name]; ok {
				return retTag
			}
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkgIdent, ok := sel.X.(*ast.Ident); ok {
				if pkgPath, exists := e.file.imports.aliases[pkgIdent.Name]; exists {
					if pkgPath == txGuardNetguardPkg &&
						(strings.HasPrefix(sel.Sel.Name, "NewSafeHTTPClient") ||
							strings.HasPrefix(sel.Sel.Name, "NewSafeDownloadClient") ||
							sel.Sel.Name == "NewPinnedOriginClient") {
						return "net/http.Client"
					}
					return ""
				}
			}
			recvTag := e.inferExprType(sel.X)
			if recvTag != "" {
				if retTag, ok := e.pkg.funcReturnTypes[txGuardFuncKey(recvTag, sel.Sel.Name)]; ok {
					return retTag
				}
			}
		}
		return ""
	default:
		return ""
	}
}

func (e *txGuardLocalEnv) matchForbiddenCall(call *ast.CallExpr) (string, bool) {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if reason, forbidden := txGuardForbiddenMethodOrFuncNames[fn.Name]; forbidden {
			return reason, true
		}
		if e.file.imports.dotPkgs[txGuardNetguardPkg] {
			return "netguard." + fn.Name + " (network/SSRF helper forbidden inside main DB tx)", true
		}
		if e.file.imports.dotPkgs[txGuardLocalfsPkg] && fn.Name == "OpenBook" {
			return "localfs.OpenBook (archive/file I/O forbidden inside main DB tx)", true
		}
		if e.file.imports.dotPkgs[txGuardOSPkg] && fn.Name == "Open" {
			return "os.Open (disk I/O forbidden inside main DB tx)", true
		}
		if e.file.imports.dotPkgs[txGuardNetHTTPPkg] && txGuardForbiddenNetHTTPFuncs[fn.Name] {
			return "net/http." + fn.Name + " (outbound HTTP forbidden inside main DB tx)", true
		}
		return "", false

	case *ast.SelectorExpr:
		if reason, forbidden := txGuardForbiddenMethodOrFuncNames[fn.Sel.Name]; forbidden {
			return reason, true
		}
		// Package-qualified calls (e.g., netguard.*, localfs.OpenBook, os.Open, http.Get).
		if pkgIdent, ok := fn.X.(*ast.Ident); ok {
			if pkgPath, exists := e.file.imports.aliases[pkgIdent.Name]; exists {
				switch pkgPath {
				case txGuardNetguardPkg:
					return "netguard." + fn.Sel.Name + " (outbound network/SSRF helper forbidden inside main DB tx)", true
				case txGuardLocalfsPkg:
					if fn.Sel.Name == "OpenBook" {
						return "localfs.OpenBook (archive/file I/O forbidden inside main DB tx)", true
					}
				case txGuardOSPkg:
					if fn.Sel.Name == "Open" {
						return "os.Open (disk I/O forbidden inside main DB tx)", true
					}
				case txGuardNetHTTPPkg:
					if txGuardForbiddenNetHTTPFuncs[fn.Sel.Name] {
						return "net/http." + fn.Sel.Name + " (outbound HTTP forbidden inside main DB tx)", true
					}
				}
				return "", false
			}
		}
		// Method calls (*http.Client).(Do|Get|Head|Post|PostForm)(...).
		if fn.Sel.Name == "Do" || txGuardForbiddenNetHTTPFuncs[fn.Sel.Name] {
			recvTag := e.inferExprType(fn.X)
			if recvTag == "net/http.Client" {
				return "(*http.Client)." + fn.Sel.Name + " (outbound HTTP I/O forbidden inside main DB tx)", true
			}
		}
		return "", false
	default:
		return "", false
	}
}

func (e *txGuardLocalEnv) resolveSamePkgCallees(call *ast.CallExpr) ([]*txGuardFuncEntry, []*ast.FuncLit) {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if lit, ok := e.funcLits[fn.Name]; ok {
			return nil, []*ast.FuncLit{lit}
		}
		if entry, ok := e.pkg.funcs[fn.Name]; ok && entry.decl != nil && entry.decl.Body != nil {
			return []*txGuardFuncEntry{entry}, nil
		}
	case *ast.SelectorExpr:
		// Skip imported package selectors.
		if pkgIdent, ok := fn.X.(*ast.Ident); ok {
			if _, isPkg := e.file.imports.aliases[pkgIdent.Name]; isPkg {
				return nil, nil
			}
		}
		recvTag := e.inferExprType(fn.X)
		if recvTag != "" {
			if methods, ok := e.pkg.methodsByType[recvTag]; ok {
				if entry, exists := methods[fn.Sel.Name]; exists && entry.decl != nil && entry.decl.Body != nil {
					return []*txGuardFuncEntry{entry}, nil
				}
			}
			return nil, nil
		}
		// Fallback only when receiver type is unresolved and unambiguously matches same-package method(s),
		// ignoring standard-library method names like Exec/Query/Close/Do.
		if entries := e.pkg.methodsByName[fn.Sel.Name]; len(entries) == 1 {
			if entries[0].decl != nil && entries[0].decl.Body != nil {
				return entries, nil
			}
		}
	}
	return nil, nil
}

func txGuardImperativeBeginAssign(stmt ast.Stmt) (txVar string, beginName string, pos token.Pos, ok bool) {
	asg, isAsg := stmt.(*ast.AssignStmt)
	if !isAsg || len(asg.Rhs) != 1 || len(asg.Lhs) == 0 {
		return "", "", token.NoPos, false
	}
	call, isCall := asg.Rhs[0].(*ast.CallExpr)
	if !isCall {
		return "", "", token.NoPos, false
	}
	name := txGuardDirectCallName(call.Fun)
	if !txGuardImperativeBeginNames[name] {
		return "", "", token.NoPos, false
	}
	lhsIdent, isIdent := asg.Lhs[0].(*ast.Ident)
	if !isIdent || lhsIdent.Name == "_" {
		return "", "", token.NoPos, false
	}
	return lhsIdent.Name, name, call.Pos(), true
}

func txGuardExprCallsMethod(expr ast.Expr, recvName, methodName string) bool {
	if expr == nil {
		return false
	}
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != methodName {
			return true
		}
		if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == recvName {
			found = true
			return false
		}
		return true
	})
	return found
}

func txGuardStmtCommitsTx(stmt ast.Stmt, txVar string) bool {
	if stmt == nil {
		return false
	}
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return txGuardExprCallsMethod(s.X, txVar, "Commit")
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			if txGuardExprCallsMethod(rhs, txVar, "Commit") {
				return true
			}
		}
		return false
	case *ast.ReturnStmt:
		for _, res := range s.Results {
			if txGuardExprCallsMethod(res, txVar, "Commit") {
				return true
			}
		}
		return false
	case *ast.IfStmt:
		return txGuardStmtCommitsTx(s.Init, txVar) || txGuardExprCallsMethod(s.Cond, txVar, "Commit")
	default:
		return false
	}
}

func scanTxGuardPackageViolations(fset *token.FileSet, files []*txGuardParsedFile) []string {
	idx := txGuardBuildPkgIndex(files)
	var violations []string
	seen := make(map[string]bool)
	recordViolation := func(msg string) {
		if !seen[msg] {
			seen[msg] = true
			violations = append(violations, msg)
		}
	}

	inspectBody := func(
		txSite string,
		body *ast.BlockStmt,
		env *txGuardLocalEnv,
		depth int,
		callChain string,
	) {
		if body == nil {
			return
		}
		var walk func(block *ast.BlockStmt, curEnv *txGuardLocalEnv, curDepth int, chain string)
		walk = func(block *ast.BlockStmt, curEnv *txGuardLocalEnv, curDepth int, chain string) {
			if block == nil {
				return
			}
			ast.Inspect(block, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if reason, forbidden := curEnv.matchForbiddenCall(call); forbidden {
					pos := fset.Position(call.Pos())
					recordViolation(fmt.Sprintf("%s -> %s%s:%d calls forbidden %s", txSite, chain, curEnv.file.relPath, pos.Line, reason))
					return true
				}
				if curDepth >= 2 {
					return true
				}
				callees, localLits := curEnv.resolveSamePkgCallees(call)
				for _, callee := range callees {
					if txGuardEntryNames[callee.decl.Name.Name] {
						continue
					}
					nextEnv := txGuardNewLocalEnv(idx, callee.file, callee.decl)
					nextChain := fmt.Sprintf("%s%s() -> ", chain, callee.key)
					walk(callee.decl.Body, nextEnv, curDepth+1, nextChain)
				}
				for _, lit := range localLits {
					if lit.Body == nil {
						continue
					}
					nextEnv := curEnv.cloneWithFuncLit(lit)
					walk(lit.Body, nextEnv, curDepth+1, chain+"localFunc() -> ")
				}
				return true
			})
		}
		walk(body, env, depth, callChain)
	}

	for _, pf := range files {
		for _, decl := range pf.astFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			env := txGuardNewLocalEnv(idx, pf, fn)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}

				// Determine whether call is a direct tx entry or a detected thin same-package tx wrapper.
				cbArgIdx := -1
				entryLabel := ""
				directName := txGuardDirectCallName(call.Fun)
				if txGuardEntryNames[directName] {
					cbArgIdx = len(call.Args) - 1
					entryLabel = directName
				} else {
					callees, _ := env.resolveSamePkgCallees(call)
					for _, callee := range callees {
						if pIdx, isWrapper := idx.wrapperParamIdx[callee.key]; isWrapper && pIdx < len(call.Args) {
							cbArgIdx = pIdx
							entryLabel = callee.key
							break
						}
					}
				}
				if cbArgIdx < 0 || cbArgIdx >= len(call.Args) {
					return true
				}

				txPos := fset.Position(call.Pos())
				txSite := fmt.Sprintf("%s:%d (%s)", pf.relPath, txPos.Line, entryLabel)
				cbExpr := call.Args[cbArgIdx]

				switch cb := cbExpr.(type) {
				case *ast.FuncLit:
					cbEnv := env.cloneWithFuncLit(cb)
					inspectBody(txSite, cb.Body, cbEnv, 1, "")
				case *ast.Ident:
					if lit, ok := env.funcLits[cb.Name]; ok && lit.Body != nil {
						cbEnv := env.cloneWithFuncLit(lit)
						inspectBody(txSite, lit.Body, cbEnv, 1, cb.Name+"() -> ")
					} else if entry, ok := idx.funcs[cb.Name]; ok && entry.decl != nil && entry.decl.Body != nil {
						cbEnv := txGuardNewLocalEnv(idx, entry.file, entry.decl)
						inspectBody(txSite, entry.decl.Body, cbEnv, 1, entry.key+"() -> ")
					}
				case *ast.SelectorExpr:
					recvTag := env.inferExprType(cb.X)
					if recvTag != "" {
						if methods, ok := idx.methodsByType[recvTag]; ok {
							if entry, exists := methods[cb.Sel.Name]; exists && entry.decl != nil && entry.decl.Body != nil {
								cbEnv := txGuardNewLocalEnv(idx, entry.file, entry.decl)
								inspectBody(txSite, entry.decl.Body, cbEnv, 1, entry.key+"() -> ")
							}
						}
					}
				}
				return true
			})

			// Scan imperative beginTx/beginDBTx/beginConnTx statement ranges up to their
			// matching Commit() (or end of block) across all nested blocks and closures.
			scanImperativeStmtList := func(stmts []ast.Stmt, curEnv *txGuardLocalEnv) {
				for i := range stmts {
					txVar, beginName, beginPos, ok := txGuardImperativeBeginAssign(stmts[i])
					if !ok {
						continue
					}
					end := len(stmts)
					for j := i + 1; j < len(stmts); j++ {
						if txGuardStmtCommitsTx(stmts[j], txVar) {
							end = j
							break
						}
					}
					if end <= i+1 {
						continue
					}
					txPos := fset.Position(beginPos)
					txSite := fmt.Sprintf("%s:%d (%s)", pf.relPath, txPos.Line, beginName)
					inspectBody(txSite, &ast.BlockStmt{List: stmts[i+1 : end]}, curEnv, 1, "")
				}
			}
			var walkImperative func(root ast.Node, curEnv *txGuardLocalEnv)
			walkImperative = func(root ast.Node, curEnv *txGuardLocalEnv) {
				if root == nil {
					return
				}
				ast.Inspect(root, func(child ast.Node) bool {
					if child == nil {
						return false
					}
					if child != root {
						if lit, ok := child.(*ast.FuncLit); ok {
							if lit.Body != nil {
								walkImperative(lit.Body, curEnv.cloneWithFuncLit(lit))
							}
							return false
						}
					}
					switch node := child.(type) {
					case *ast.BlockStmt:
						scanImperativeStmtList(node.List, curEnv)
					case *ast.CaseClause:
						scanImperativeStmtList(node.Body, curEnv)
					case *ast.CommClause:
						scanImperativeStmtList(node.Body, curEnv)
					}
					return true
				})
			}
			walkImperative(fn.Body, env)
		}
	}

	sort.Strings(violations)
	return violations
}

func txGuardFindRepoRoot(t *testing.T) string {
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

func TestTxGuardStaticTwoHopCallGraphGate(t *testing.T) {
	t.Parallel()

	root := txGuardFindRepoRoot(t)
	internalDir := filepath.Join(root, "internal")
	fset := token.NewFileSet()

	filesByPkg := make(map[string][]*txGuardParsedFile)
	err := filepath.WalkDir(internalDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "testutil" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		astFile, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		pkgDir := filepath.ToSlash(filepath.Dir(rel))
		filesByPkg[pkgDir] = append(filesByPkg[pkgDir], &txGuardParsedFile{
			relPath: rel,
			astFile: astFile,
			imports: txGuardCollectImports(astFile),
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	if len(filesByPkg) == 0 {
		t.Fatal("expected production Go packages under internal/")
	}

	pkgDirs := make([]string, 0, len(filesByPkg))
	for dir := range filesByPkg {
		pkgDirs = append(pkgDirs, dir)
	}
	sort.Strings(pkgDirs)

	var allViolations []string
	for _, pkgDir := range pkgDirs {
		allViolations = append(allViolations, scanTxGuardPackageViolations(fset, filesByPkg[pkgDir])...)
	}
	if len(allViolations) > 0 {
		t.Fatalf("WithTx/beginTx 2-hop static AST gate violation(s):\n  - %s", strings.Join(allViolations, "\n  - "))
	}

	t.Run("SelfTest", func(t *testing.T) {
		parseBundle := func(t *testing.T, sources map[string]string) (*token.FileSet, []*txGuardParsedFile) {
			t.Helper()
			tfset := token.NewFileSet()
			names := make([]string, 0, len(sources))
			for name := range sources {
				names = append(names, name)
			}
			sort.Strings(names)
			out := make([]*txGuardParsedFile, 0, len(names))
			for _, name := range names {
				af, err := parser.ParseFile(tfset, name, sources[name], 0)
				if err != nil {
					t.Fatalf("parse %s: %v", name, err)
				}
				out = append(out, &txGuardParsedFile{
					relPath: name,
					astFile: af,
					imports: txGuardCollectImports(af),
				})
			}
			return tfset, out
		}

		cases := []struct {
			name      string
			sources   map[string]string
			wantCount int
			wantSub   string
		}{
			{
				name: "hop1 DrainSearchFTSDirty inside WithTx blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
)
type Store struct{}
func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error { return nil }
func (s *Store) DrainSearchFTSDirty(ctx context.Context) error { return nil }
func (s *Store) bad(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return s.DrainSearchFTSDirty(ctx)
	})
}`,
				},
				wantCount: 1,
				wantSub:   "DrainSearchFTSDirty",
			},
			{
				name: "hop2 cross-file withHeavyTaskDB inside withConnTx blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
)
type Store struct{}
func withConnTx(ctx context.Context, conn *sql.Conn, fn func(*sql.Tx) error) error { return nil }
func (s *Store) bad(ctx context.Context, conn *sql.Conn) error {
	return withConnTx(ctx, conn, func(tx *sql.Tx) error {
		return s.helper(ctx)
	})
}`,
					"internal/sample/b.go": `package sample
import (
	"context"
	"database/sql"
)
func withHeavyTaskDB(ctx context.Context, fn func(*sql.DB) error) error { return nil }
func (s *Store) helper(ctx context.Context) error {
	return withHeavyTaskDB(ctx, func(*sql.DB) error { return nil })
}`,
				},
				wantCount: 1,
				wantSub:   "withHeavyTaskDB",
			},
			{
				name: "hop2 netguard.* and (*http.Client).Do inside WithTxCtx blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
	"net/http"
	ng "github.com/xJogger/fake-komga-115/internal/netguard"
)
type Service struct {
	httpClient *http.Client
}
func (s *Service) WithTxCtx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error { return nil }
func (s *Service) bad(ctx context.Context) error {
	return s.WithTxCtx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
		s.fetchViaNetguard(txCtx)
		return s.fetchViaClient(txCtx)
	})
}
func (s *Service) fetchViaNetguard(ctx context.Context) {
	_ = ng.ValidateExternalURL("https://example.invalid")
}
func (s *Service) fetchViaClient(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
	_, err := s.httpClient.Do(req)
	return err
}`,
				},
				wantCount: 2,
				wantSub:   "(*http.Client).Do",
			},
			{
				name: "hop2 localfs.OpenBook and os.Open inside withDBTx blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
	"os"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)
func withDBTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error { return nil }
func bad(ctx context.Context, db *sql.DB) error {
	run := func(tx *sql.Tx) error {
		return openFiles()
	}
	return withDBTx(ctx, db, run)
}
func openFiles() error {
	_, _ = localfs.OpenBook("/root", "a.cbz")
	_, err := os.Open("/tmp/x")
	return err
}`,
				},
				wantCount: 2,
				wantSub:   "localfs.OpenBook",
			},
			{
				name: "imperative beginTx -> DrainSearchFTSDirty -> Commit blocked while post-Commit allowed",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import "context"
type managedTx struct{}
func (m *managedTx) Commit() error { return nil }
func (m *managedTx) Rollback() {}
type Store struct{}
func (s *Store) beginTx(ctx context.Context) (*managedTx, error) { return &managedTx{}, nil }
func (s *Store) DrainSearchFTSDirty(ctx context.Context) error { return nil }
func (s *Store) badImperative(ctx context.Context) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if err := s.DrainSearchFTSDirty(ctx); err != nil {
		return err
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	return s.DrainSearchFTSDirty(ctx)
}
func (s *Store) goodImperative(ctx context.Context) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if err := mtx.Commit(); err != nil {
		return err
	}
	return s.DrainSearchFTSDirty(ctx)
}`,
				},
				wantCount: 1,
				wantSub:   "DrainSearchFTSDirty",
			},
			{
				name: "hop2 imperative beginConnTx calling helper with withHeavyTaskDB blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
)
type managedTx struct{}
func (m *managedTx) Commit() error { return nil }
func beginConnTx(ctx context.Context, conn *sql.Conn) (*managedTx, error) { return &managedTx{}, nil }
func withHeavyTaskDB(ctx context.Context, fn func(*sql.DB) error) error { return nil }
func helper(ctx context.Context) error { return withHeavyTaskDB(ctx, nil) }
func bad(ctx context.Context, conn *sql.Conn) error {
	mtx, err := beginConnTx(ctx, conn)
	if err != nil {
		return err
	}
	_ = helper(ctx)
	return mtx.Commit()
}`,
				},
				wantCount: 1,
				wantSub:   "withHeavyTaskDB",
			},
			{
				name: "WithTx calling (*http.Client).(Get|Head|Post|PostForm) blocked",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
	"net/http"
)
type Service struct {
	httpClient *http.Client
}
func (s *Service) WithTx(ctx context.Context, fn func(*sql.Tx) error) error { return nil }
func (s *Service) bad(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, _ = s.httpClient.Get("https://example.invalid")
		_, _ = s.httpClient.Head("https://example.invalid")
		_, _ = s.httpClient.Post("https://example.invalid", "", nil)
		_, _ = s.httpClient.PostForm("https://example.invalid", nil)
		return nil
	})
}`,
				},
				wantCount: 4,
				wantSub:   "(*http.Client).Get",
			},
			{
				name: "non-HTTP Do (sync.Once.Do) and post-tx DrainSearchFTSDirty allowed",
				sources: map[string]string{
					"internal/sample/a.go": `package sample
import (
	"context"
	"database/sql"
	"sync"
)
type Store struct {
	once sync.Once
}
func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error { return nil }
func (s *Store) DrainSearchFTSDirty(ctx context.Context) error { return nil }
func (s *Store) good(ctx context.Context) error {
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		s.once.Do(func() {})
		_, err := tx.ExecContext(ctx, "SELECT 1")
		return err
	}); err != nil {
		return err
	}
	return s.DrainSearchFTSDirty(ctx)
}`,
				},
				wantCount: 0,
			},
		}

		for _, tc := range cases {
			tfset, pfs := parseBundle(t, tc.sources)
			got := scanTxGuardPackageViolations(tfset, pfs)
			if len(got) != tc.wantCount {
				t.Errorf("%s: got %d violations (%v), want %d", tc.name, len(got), got, tc.wantCount)
			}
			if tc.wantSub != "" && !strings.Contains(strings.Join(got, "\n"), tc.wantSub) {
				t.Errorf("%s: violations %v missing expected substring %q", tc.name, got, tc.wantSub)
			}
		}
	})
}
