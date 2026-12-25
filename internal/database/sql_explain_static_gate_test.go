package database

import (
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

type extractedSQLCall struct {
	File       string
	Line       int
	Method     string
	SQL        string
	Dynamic    bool
	SkipReason string
}

type sqlExtractStats struct {
	TotalCalls    int
	Explained     int
	SkippedDDL    int
	SkippedDyn    int
	SkippedScoped int
}

var (
	reInsertColsCount  = regexp.MustCompile(`(?is)\bINSERT(?:\s+OR\s+[A-Z]+)?\s+INTO\s+[a-zA-Z0-9_."` + "`" + `]+\s*\(([^)]+)\)\s*VALUES\s*$`)
	reSQLStartKeyword  = regexp.MustCompile(`(?i)^\s*(?:--[^\n]*\n\s*|/\*[\s\S]*?\*/\s*)*(SELECT|WITH|INSERT|UPDATE|DELETE|REPLACE|PRAGMA|CREATE|DROP|ALTER|BEGIN|COMMIT|ROLLBACK|SAVEPOINT|RELEASE|VACUUM|ANALYZE|ATTACH|DETACH|REINDEX)\b`)
	reDynamicSprintfIn = regexp.MustCompile(`(?i)\bIN\s*\(\s*$`)
	reDynamicSprintfOp = regexp.MustCompile(`(?i)\bIN\s+$`)
	reValuesSuffix     = regexp.MustCompile(`(?i)\bVALUES\s+$`)
	reOrderBySuffix    = regexp.MustCompile(`(?i)\bORDER\s+BY\s+$`)
	reLimitOffsetSuf   = regexp.MustCompile(`(?i)\b(?:LIMIT|OFFSET)\s+$`)
	reWhereSuffix      = regexp.MustCompile(`(?i)\bWHERE\s+$`)
	reAndOrSuffix      = regexp.MustCompile(`(?i)\b(?:AND|OR)\s+$`)
	rePrintfVerbs      = regexp.MustCompile(`%(?:%|[-+# 0]*(?:\[\d+\])?(?:\d+)?(?:\.\d+)?[vTtbcdoqxXUeEfFgGsp])`)
	reIndexedVerb      = regexp.MustCompile(`^%[-+# 0]*\[(\d+)\]`)
	reSQLTableRef      = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+(?:main\.|temp\.)?["` + "`" + `]?([a-zA-Z_][a-zA-Z0-9_]*)["` + "`" + `]?`)
	reSQLCTEDef        = regexp.MustCompile(`(?i)(?:\bWITH(?:\s+RECURSIVE)?\s+|,\s*)([a-zA-Z_][a-zA-Z0-9_]*)\s+AS\s*\(`)
)

func explainSQLStatement(db *sql.DB, stmt string) error {
	trimmed := strings.TrimSpace(stmt)
	if trimmed == "" {
		return nil
	}
	prepared, err := db.Prepare("EXPLAIN " + trimmed)
	if err != nil {
		return err
	}
	defer prepared.Close()
	return nil
}

func openFreshMainMemoryDB(t *testing.T) *sql.DB {
	t.Helper()
	registerCJKSQLFunctions()
	db, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)")
	if err != nil {
		t.Fatalf("open :memory: main db: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("apply main schema: %v", err)
	}
	if err := applyMigrations(db); err != nil {
		t.Fatalf("apply main migrations: %v", err)
	}
	return db
}

func openFreshBangumiMemoryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:?_pragma=temp_store(MEMORY)")
	if err != nil {
		t.Fatalf("open :memory: bangumi db: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	// Mirrors internal/bangumi/archive_index.go and internal/bangumi/archive_fts.go latest schemas.
	const bangumiDDL = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL,
  PRIMARY KEY(term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX idx_bgm_subject_relations_src ON bgm_subject_relations(subject_id, relation_type, sort_order);
CREATE INDEX idx_bgm_subject_relations_rel ON bgm_subject_relations(relation_type, related_subject_id, subject_id);
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_extra_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  is_weak INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(term_key, subject_id)
);
CREATE INDEX idx_bgm_extra_terms_key ON bgm_extra_terms(term_key);
CREATE TABLE bgm_author_works (
  author_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  PRIMARY KEY(author_key, subject_id)
);
CREATE VIRTUAL TABLE bgm_fts USING fts5(
  subject_id UNINDEXED,
  titles,
  authors,
  tokenize='unicode61'
);
CREATE VIRTUAL TABLE bgm_phonetic_fts USING fts5(
  subject_id UNINDEXED,
  skeletons,
  tokenize='unicode61'
);
CREATE TEMP TABLE _repair_ids (id INTEGER PRIMARY KEY);
`
	if _, err := db.Exec(bangumiDDL); err != nil {
		t.Fatalf("init bangumi memory schema: %v", err)
	}
	return db
}

func openFreshExtmetaSidecarMemoryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:?_pragma=temp_store(MEMORY)")
	if err != nil {
		t.Fatalf("open :memory: extmeta sidecar db: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	// Mirrors internal/extmeta/index.go latest sidecar schema.
	const sidecarDDL = `
CREATE TABLE ext_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE ext_entries (
  entry_id TEXT PRIMARY KEY,
  norm_title TEXT NOT NULL,
  norm_alt TEXT NOT NULL,
  raw_title TEXT NOT NULL,
  thumb_sha1 TEXT NOT NULL,
  category TEXT NOT NULL,
  is_nsfw INTEGER NOT NULL
);
CREATE TABLE ext_entry_keys (
  entry_id TEXT NOT NULL,
  norm_key TEXT NOT NULL,
  match_kind INTEGER NOT NULL DEFAULT 0
);
CREATE VIRTUAL TABLE ext_fts USING fts5(
  entry_id UNINDEXED,
  text,
  tokenize='unicode61'
);
CREATE TABLE ext_komga_entries (
  entry_id TEXT PRIMARY KEY,
  authors TEXT NOT NULL,
  single_volume INTEGER NOT NULL,
  default_title INTEGER NOT NULL,
  has_cover INTEGER NOT NULL
);
CREATE INDEX idx_ext_entries_norm_title ON ext_entries(norm_title);
CREATE INDEX idx_ext_entries_norm_alt ON ext_entries(norm_alt);
CREATE INDEX idx_ext_entries_thumb_sha1 ON ext_entries(thumb_sha1) WHERE thumb_sha1 <> '';
CREATE INDEX idx_ext_entry_keys_norm ON ext_entry_keys(norm_key);
`
	if _, err := db.Exec(sidecarDDL); err != nil {
		t.Fatalf("init extmeta sidecar schema: %v", err)
	}
	return db
}

func openFreshExtmetaExportMemoryDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:?_pragma=temp_store(MEMORY)")
	if err != nil {
		t.Fatalf("open :memory: extmeta export db: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	// Mirrors internal/extmeta/library_export.go latest export schema.
	const exportDDL = `
CREATE TABLE meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE entries (
  id TEXT PRIMARY KEY,
  orig_name TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  title_alt TEXT NOT NULL DEFAULT '',
  title_sort TEXT NOT NULL DEFAULT '',
  alt_titles_json TEXT NOT NULL DEFAULT '[]',
  authors TEXT NOT NULL DEFAULT '[]',
  summary TEXT NOT NULL DEFAULT '',
  tags TEXT NOT NULL DEFAULT '[]',
  genres_json TEXT NOT NULL DEFAULT '[]',
  category TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  publisher TEXT NOT NULL DEFAULT '',
  language TEXT NOT NULL DEFAULT '',
  release_date TEXT NOT NULL DEFAULT '',
  total_book_count INTEGER,
  age_rating INTEGER,
  reading_direction TEXT NOT NULL DEFAULT '',
  links_json TEXT NOT NULL DEFAULT '[]',
  sharing_labels_json TEXT NOT NULL DEFAULT '[]',
  cover_url TEXT NOT NULL DEFAULT '',
  cover_blob BLOB,
  rating REAL NOT NULL DEFAULT 0,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE books (
  series_entry_id TEXT NOT NULL,
  book_key TEXT NOT NULL,
  file_name TEXT NOT NULL DEFAULT '',
  number TEXT NOT NULL DEFAULT '',
  number_sort REAL,
  title TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  release_date TEXT NOT NULL DEFAULT '',
  authors_json TEXT NOT NULL DEFAULT '[]',
  tags_json TEXT NOT NULL DEFAULT '[]',
  isbn TEXT NOT NULL DEFAULT '',
  links_json TEXT NOT NULL DEFAULT '[]',
  page_count INTEGER NOT NULL DEFAULT 0,
  cover_url TEXT NOT NULL DEFAULT '',
  cover_blob BLOB,
  PRIMARY KEY(series_entry_id, book_key)
);
CREATE TABLE book_progress (
  entry_id TEXT NOT NULL,
  book_key TEXT NOT NULL DEFAULT '',
  book_name TEXT NOT NULL,
  book_number TEXT NOT NULL DEFAULT '',
  page INTEGER NOT NULL DEFAULT 0,
  completed INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);
CREATE INDEX idx_books_series_entry_id ON books(series_entry_id);
CREATE INDEX idx_book_progress_entry ON book_progress(entry_id);
`
	if _, err := db.Exec(exportDDL); err != nil {
		t.Fatalf("init extmeta export schema: %v", err)
	}
	return db
}

func extractPackageSQLCalls(t *testing.T, dir string) []extractedSQLCall {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	var goFiles []string
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		goFiles = append(goFiles, filepath.Join(dir, name))
	}
	sort.Strings(goFiles)

	fset := token.NewFileSet()
	parsed := make([]*ast.File, 0, len(goFiles))
	fileNames := make([]string, 0, len(goFiles))
	for _, path := range goFiles {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		parsed = append(parsed, f)
		fileNames = append(fileNames, filepath.Base(path))
	}

	// Pass 1: collect package-level const/var string definitions (multi-pass for chained consts).
	pkgStrings := make(map[string]string)
	for range 4 {
		changed := false
		for _, f := range parsed {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Values) == 0 {
						continue
					}
					for i, name := range vs.Names {
						if i >= len(vs.Values) {
							break
						}
						if val, ok := resolveStringExpr(vs.Values[i], pkgStrings, nil); ok {
							if prev, exists := pkgStrings[name.Name]; !exists || prev != val {
								pkgStrings[name.Name] = val
								changed = true
							}
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	// Pass 2: walk every file/function, track local string variables, and extract SQL calls.
	var out []extractedSQLCall
	for idx, f := range parsed {
		fname := fileNames[idx]
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			locals := make(map[string]string)
			walkSQLBlock(fset, fname, fd.Body, pkgStrings, locals, &out)
		}
	}
	return out
}

func cloneStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func collectAssignedIdents(node ast.Node) map[string]bool {
	assigned := make(map[string]bool)
	if node == nil {
		return assigned
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					assigned[id.Name] = true
				}
			}
		}
		return true
	})
	return assigned
}

func walkSQLStmts(
	fset *token.FileSet,
	fname string,
	stmts []ast.Stmt,
	pkgStrings map[string]string,
	locals map[string]string,
	out *[]extractedSQLCall,
) {
	for _, stmt := range stmts {
		walkSQLStmt(fset, fname, stmt, pkgStrings, locals, out)
	}
}

func walkSQLStmt(
	fset *token.FileSet,
	fname string,
	stmt ast.Stmt,
	pkgStrings map[string]string,
	locals map[string]string,
	out *[]extractedSQLCall,
) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		walkSQLStmts(fset, fname, s.List, pkgStrings, cloneStringMap(locals), out)
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			extractCallsInExpr(fset, fname, rhs, pkgStrings, locals, out)
		}
		if len(s.Lhs) == 1 && len(s.Rhs) == 1 {
			if ident, ok := s.Lhs[0].(*ast.Ident); ok {
				switch s.Tok {
				case token.DEFINE, token.ASSIGN:
					if val, ok := resolveStringExpr(s.Rhs[0], pkgStrings, locals); ok {
						locals[ident.Name] = val
					} else {
						delete(locals, ident.Name)
					}
				case token.ADD_ASSIGN:
					if prev, hasPrev := locals[ident.Name]; hasPrev {
						if rhs, ok := resolveStringExpr(s.Rhs[0], pkgStrings, locals); ok {
							locals[ident.Name] = prev + rhs
						} else {
							delete(locals, ident.Name)
						}
					}
				}
			}
		} else {
			for _, lhs := range s.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					delete(locals, ident.Name)
				}
			}
		}
	case *ast.DeclStmt:
		if gd, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							extractCallsInExpr(fset, fname, vs.Values[i], pkgStrings, locals, out)
							if val, ok := resolveStringExpr(vs.Values[i], pkgStrings, locals); ok {
								locals[name.Name] = val
							}
						}
					}
				}
			}
		}
	case *ast.IfStmt:
		if s.Init != nil {
			walkSQLStmt(fset, fname, s.Init, pkgStrings, cloneStringMap(locals), out)
		}
		extractCallsInExpr(fset, fname, s.Cond, pkgStrings, locals, out)
		walkSQLStmts(fset, fname, s.Body.List, pkgStrings, cloneStringMap(locals), out)
		if s.Else != nil {
			walkSQLStmt(fset, fname, s.Else, pkgStrings, cloneStringMap(locals), out)
		}
		// Any outer variable mutated conditionally inside if/else is no longer a single static string.
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
		for name := range collectAssignedIdents(s.Else) {
			delete(locals, name)
		}
	case *ast.SwitchStmt:
		if s.Init != nil {
			walkSQLStmt(fset, fname, s.Init, pkgStrings, cloneStringMap(locals), out)
		}
		extractCallsInExpr(fset, fname, s.Tag, pkgStrings, locals, out)
		for _, clause := range s.Body.List {
			if cc, ok := clause.(*ast.CaseClause); ok {
				for _, e := range cc.List {
					extractCallsInExpr(fset, fname, e, pkgStrings, locals, out)
				}
				walkSQLStmts(fset, fname, cc.Body, pkgStrings, cloneStringMap(locals), out)
			}
		}
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
	case *ast.TypeSwitchStmt:
		walkSQLStmts(fset, fname, s.Body.List, pkgStrings, cloneStringMap(locals), out)
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
	case *ast.ForStmt:
		loopLocals := cloneStringMap(locals)
		if s.Init != nil {
			walkSQLStmt(fset, fname, s.Init, pkgStrings, loopLocals, out)
		}
		extractCallsInExpr(fset, fname, s.Cond, pkgStrings, loopLocals, out)
		walkSQLStmts(fset, fname, s.Body.List, pkgStrings, loopLocals, out)
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
	case *ast.RangeStmt:
		walkSQLStmts(fset, fname, s.Body.List, pkgStrings, cloneStringMap(locals), out)
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
	case *ast.SelectStmt:
		for _, clause := range s.Body.List {
			if cc, ok := clause.(*ast.CommClause); ok {
				walkSQLStmts(fset, fname, cc.Body, pkgStrings, cloneStringMap(locals), out)
			}
		}
		for name := range collectAssignedIdents(s.Body) {
			delete(locals, name)
		}
	case *ast.CaseClause:
		walkSQLStmts(fset, fname, s.Body, pkgStrings, cloneStringMap(locals), out)
	case *ast.ExprStmt:
		extractCallsInExpr(fset, fname, s.X, pkgStrings, locals, out)
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			extractCallsInExpr(fset, fname, r, pkgStrings, locals, out)
		}
	case *ast.DeferStmt:
		extractCallsInExpr(fset, fname, s.Call, pkgStrings, locals, out)
	case *ast.GoStmt:
		extractCallsInExpr(fset, fname, s.Call, pkgStrings, locals, out)
	case *ast.LabeledStmt:
		walkSQLStmt(fset, fname, s.Stmt, pkgStrings, locals, out)
	}
}

func extractCallsInExpr(
	fset *token.FileSet,
	fname string,
	expr ast.Expr,
	pkgStrings map[string]string,
	locals map[string]string,
	out *[]extractedSQLCall,
) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			if x.Body != nil {
				walkSQLStmts(fset, fname, x.Body.List, pkgStrings, cloneStringMap(locals), out)
			}
			return false
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := sel.Sel.Name
			var sqlArgIdx int
			switch method {
			case "QueryContext", "QueryRowContext", "ExecContext", "PrepareContext":
				sqlArgIdx = 1
			case "Query", "QueryRow", "Exec", "Prepare":
				sqlArgIdx = 0
			default:
				return true
			}
			if len(x.Args) <= sqlArgIdx {
				return true
			}
			pos := fset.Position(x.Pos())
			sqlText, resolved := resolveStringExpr(x.Args[sqlArgIdx], pkgStrings, locals)
			if !resolved {
				*out = append(*out, extractedSQLCall{
					File:       fname,
					Line:       pos.Line,
					Method:     method,
					Dynamic:    true,
					SkipReason: "dynamic expression",
				})
				return true
			}
			*out = append(*out, extractedSQLCall{
				File:   fname,
				Line:   pos.Line,
				Method: method,
				SQL:    sqlText,
			})
		}
		return true
	})
}

func walkSQLBlock(
	fset *token.FileSet,
	fname string,
	node *ast.BlockStmt,
	pkgStrings map[string]string,
	locals map[string]string,
	out *[]extractedSQLCall,
) {
	walkSQLStmts(fset, fname, node.List, pkgStrings, locals, out)
}

func resolveStringExpr(expr ast.Expr, pkgStrings, locals map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.ParenExpr:
		return resolveStringExpr(e.X, pkgStrings, locals)
	case *ast.Ident:
		if locals != nil {
			if v, ok := locals[e.Name]; ok {
				return v, true
			}
		}
		if pkgStrings != nil {
			if v, ok := pkgStrings[e.Name]; ok {
				return v, true
			}
		}
		return "", false
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, lok := resolveStringExpr(e.X, pkgStrings, locals)
		right, rok := resolveStringExpr(e.Y, pkgStrings, locals)
		if lok && rok {
			return left + right, true
		}
		// Allow safe RHS placeholder substitution for common `sql + Placeholders(n)` or `sql + dynamicClause`.
		if lok && !rok {
			if sub, ok := safeDynamicSQLReplacement(left, e.Y); ok {
				return left + sub, true
			}
		}
		return "", false
	case *ast.CallExpr:
		if isExpandInPlaceholdersCall(e) && len(e.Args) >= 1 {
			if tpl, ok := resolveStringExpr(e.Args[0], pkgStrings, locals); ok {
				return strings.ReplaceAll(tpl, inPlaceholderToken, "(?)"), true
			}
			return "", false
		}
		if isPlaceholdersHelperCall(e) {
			return "(?)", true
		}
		if isStringsJoinPlaceholders(e) {
			return "?", true
		}
		if isFmtSprintfCall(e) && len(e.Args) >= 1 {
			return resolveSprintfSQL(e.Args[0], e.Args[1:], pkgStrings, locals)
		}
		return "", false
	default:
		return "", false
	}
}

func isExpandInPlaceholdersCall(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "ExpandInPlaceholders"
	case *ast.SelectorExpr:
		return fn.Sel.Name == "ExpandInPlaceholders"
	}
	return false
}

func isPlaceholdersHelperCall(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		lower := strings.ToLower(fn.Name)
		return lower == "placeholders" || lower == "sqlplaceholders"
	case *ast.SelectorExpr:
		lower := strings.ToLower(fn.Sel.Name)
		return lower == "placeholders" || lower == "sqlplaceholders"
	}
	return false
}

func isStringsJoinPlaceholders(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "strings" {
		return false
	}
	if sel.Sel.Name == "Repeat" && len(call.Args) == 2 {
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "?") {
				return true
			}
		}
	}
	if sel.Sel.Name == "Join" && len(call.Args) == 2 {
		if ident, ok := call.Args[0].(*ast.Ident); ok {
			lower := strings.ToLower(ident.Name)
			if strings.Contains(lower, "placeholder") || strings.Contains(lower, "marks") || strings.Contains(lower, "qmarks") {
				return true
			}
		}
	}
	return false
}

func isFmtSprintfCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Sprintf" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "fmt"
}

func safeDynamicSQLReplacement(prefix string, expr ast.Expr) (string, bool) {
	if call, ok := expr.(*ast.CallExpr); ok {
		if isPlaceholdersHelperCall(call) {
			return "(?)", true
		}
		if isStringsJoinPlaceholders(call) {
			return "?", true
		}
	}
	if reDynamicSprintfIn.MatchString(prefix) {
		return "?", true
	}
	if reDynamicSprintfOp.MatchString(prefix) {
		return "(?)", true
	}
	if reValuesSuffix.MatchString(prefix) {
		if m := reInsertColsCount.FindStringSubmatch(prefix); len(m) == 2 {
			cols := len(strings.Split(m[1], ","))
			if cols > 0 {
				return "(" + strings.TrimSuffix(strings.Repeat("?,", cols), ",") + ")", true
			}
		}
	}
	if reOrderBySuffix.MatchString(prefix) {
		return "1", true
	}
	if reLimitOffsetSuf.MatchString(prefix) {
		return "1", true
	}
	return "", false
}

func resolveSprintfSQL(fmtExpr ast.Expr, args []ast.Expr, pkgStrings, locals map[string]string) (string, bool) {
	tmpl, ok := resolveStringExpr(fmtExpr, pkgStrings, locals)
	if !ok {
		return "", false
	}
	locs := rePrintfVerbs.FindAllStringIndex(tmpl, -1)
	if len(locs) == 0 {
		return tmpl, true
	}
	var sb strings.Builder
	last := 0
	argIdx := 0
	for _, loc := range locs {
		sb.WriteString(tmpl[last:loc[0]])
		verb := tmpl[loc[0]:loc[1]]
		last = loc[1]
		if verb == "%%" {
			sb.WriteByte('%')
			continue
		}
		targetIdx := argIdx
		if im := reIndexedVerb.FindStringSubmatch(verb); len(im) == 2 {
			if n, err := strconv.Atoi(im[1]); err == nil && n >= 1 {
				targetIdx = n - 1
				argIdx = n
			}
		} else {
			argIdx++
		}
		if targetIdx >= len(args) {
			return "", false
		}
		arg := args[targetIdx]
		if strings.HasSuffix(verb, "d") || strings.HasSuffix(verb, "x") || strings.HasSuffix(verb, "X") {
			sb.WriteString("1")
			continue
		}
		if val, ok := resolveStringExpr(arg, pkgStrings, locals); ok {
			sb.WriteString(val)
			continue
		}
		prefix := sb.String()
		if sub, ok := safeDynamicSQLReplacement(prefix, arg); ok {
			sb.WriteString(sub)
			continue
		}
		if reWhereSuffix.MatchString(prefix) || reAndOrSuffix.MatchString(prefix) {
			sb.WriteString("1=1")
			continue
		}
		return "", false
	}
	sb.WriteString(tmpl[last:])
	return sb.String(), true
}

var (
	reTriggerStart = regexp.MustCompile(`(?is)^\s*(?:--[^\n]*\n\s*|/\*[\s\S]*?\*/\s*)*CREATE\s+(?:TEMP\s+|TEMPORARY\s+)?TRIGGER\b`)
	reTriggerEnd   = regexp.MustCompile(`(?i)\bEND\s*$`)
)

// splitSQLStatements splits a multi-statement SQL string on top-level semicolons
// while respecting string literals and CREATE TRIGGER ... BEGIN ... END blocks.
func splitSQLStatements(raw string) []string {
	var stmts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	inTrigger := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '\'' && !inDouble {
			if inSingle && i+1 < len(raw) && raw[i+1] == '\'' {
				cur.WriteByte(ch)
				cur.WriteByte(raw[i+1])
				i++
				continue
			}
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' && !inSingle && !inDouble {
			seg := cur.String()
			if !inTrigger && reTriggerStart.MatchString(seg) {
				inTrigger = true
			}
			if inTrigger {
				cur.WriteByte(ch)
				if reTriggerEnd.MatchString(strings.TrimSpace(seg)) {
					if s := strings.TrimSpace(cur.String()); s != "" {
						stmts = append(stmts, s)
					}
					cur.Reset()
					inTrigger = false
				}
				continue
			}
			if s := strings.TrimSpace(seg); s != "" {
				stmts = append(stmts, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

func leadingSQLKeyword(stmt string) string {
	m := reSQLStartKeyword.FindStringSubmatch(stmt)
	if len(m) < 2 {
		return ""
	}
	return strings.ToUpper(m[1])
}

func isExplainableDMLKeyword(kw string) bool {
	switch kw {
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "REPLACE":
		return true
	default:
		return false
	}
}

func isDDLOrAdminKeyword(kw string) bool {
	switch kw {
	case "PRAGMA", "CREATE", "DROP", "ALTER", "BEGIN", "COMMIT", "ROLLBACK",
		"SAVEPOINT", "RELEASE", "VACUUM", "ANALYZE", "ATTACH", "DETACH", "REINDEX":
		return true
	default:
		return false
	}
}

func referencedTables(stmt string) map[string]bool {
	ctes := make(map[string]bool)
	for _, m := range reSQLCTEDef.FindAllStringSubmatch(stmt, -1) {
		if len(m) >= 2 {
			ctes[strings.ToLower(m[1])] = true
		}
	}
	tables := make(map[string]bool)
	for _, m := range reSQLTableRef.FindAllStringSubmatch(stmt, -1) {
		if len(m) >= 2 {
			name := strings.ToLower(m[1])
			if !ctes[name] {
				tables[name] = true
			}
		}
	}
	return tables
}

func allTablesAllowed(tables map[string]bool, allowed map[string]bool) bool {
	if len(tables) == 0 {
		return false
	}
	for tbl := range tables {
		if !allowed[tbl] {
			return false
		}
	}
	return true
}

func summarizeSQLForError(sqlText string) string {
	compact := strings.Join(strings.Fields(sqlText), " ")
	if len(compact) > 220 {
		return compact[:220] + "..."
	}
	return compact
}

// initMainEphemeralTempTables creates the exact transaction-scoped TEMP TABLE
// schemas used by library_scan.go, regroup.go, scoped_refresh.go, union.go,
// union_regroup.go, and migrations.go so static EXPLAIN validates queries
// referencing those temp tables too.
func initMainEphemeralTempTables(t *testing.T, db *sql.DB) {
	t.Helper()
	const tempDDL = `
CREATE TEMP TABLE IF NOT EXISTS scan_series_id_map(
  staged_id TEXT PRIMARY KEY,
  existing_id TEXT NOT NULL UNIQUE
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS scan_reassigned_books(
  book_id TEXT PRIMARY KEY,
  old_series_id TEXT NOT NULL,
  new_series_id TEXT NOT NULL,
  new_parent_cid TEXT NOT NULL
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS scan_series_successors(
  old_id TEXT PRIMARY KEY,
  new_id TEXT NOT NULL
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS _fk115_series_agg(
  series_id TEXT PRIMARY KEY,
  cnt INTEGER NOT NULL,
  max_mod TEXT,
  max_cre TEXT
);
CREATE TEMP TABLE IF NOT EXISTS regroup_books(
  book_id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  number_sort REAL NOT NULL
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS _fk115_union_meta_pick(
  union_series_id TEXT PRIMARY KEY,
  source_series_id TEXT NOT NULL
);
CREATE TEMP TABLE IF NOT EXISTS union_regroup_lineage(
  old_id TEXT NOT NULL,
  new_id TEXT NOT NULL,
  PRIMARY KEY(old_id, new_id)
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS union_regroup_books(
  old_id TEXT PRIMARY KEY,
  new_id TEXT NOT NULL,
  new_series TEXT NOT NULL,
  new_parent TEXT NOT NULL,
  old_file TEXT NOT NULL,
  new_file TEXT NOT NULL,
  same_archive INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS book_version_v2_pending(
  book_id TEXT PRIMARY KEY,
  old_version TEXT NOT NULL
);
`
	if _, err := db.Exec(tempDDL); err != nil {
		t.Fatalf("init main temp tables: %v", err)
	}
}

func TestSQLExplainStaticGate(t *testing.T) {
	started := time.Now()

	mainDB := openFreshMainMemoryDB(t)
	initMainEphemeralTempTables(t, mainDB)

	t.Run("MainStore", func(t *testing.T) {
		calls := extractPackageSQLCalls(t, ".")
		var stats sqlExtractStats
		stats.TotalCalls = len(calls)

		for _, call := range calls {
			if call.Dynamic {
				stats.SkippedDyn++
				continue
			}
			for _, stmt := range splitSQLStatements(call.SQL) {
				kw := leadingSQLKeyword(stmt)
				if isDDLOrAdminKeyword(kw) || kw == "" {
					stats.SkippedDDL++
					continue
				}
				if !isExplainableDMLKeyword(kw) {
					stats.SkippedDyn++
					continue
				}
				// Legacy-table migration queries (e.g. from books_old / series_old / library_metadata_sources_old)
				// only run transiently during DROP+RENAME table rebuilds and are not present in post-migration schema.
				lower := strings.ToLower(stmt)
				if strings.Contains(lower, "_old") || strings.Contains(lower, "legacy_") ||
					strings.Contains(lower, "old_books") || strings.Contains(lower, "old_series") {
					stats.SkippedScoped++
					continue
				}
				if err := explainSQLStatement(mainDB, stmt); err != nil {
					t.Fatalf("EXPLAIN failed at internal/database/%s:%d (%s): %v\nSQL: %s",
						call.File, call.Line, call.Method, err, summarizeSQLForError(stmt))
				}
				stats.Explained++
			}
		}

		t.Logf("MainStore EXPLAIN gate: totalCalls=%d explained=%d skippedDDL=%d skippedDynamic=%d skippedLegacy=%d",
			stats.TotalCalls, stats.Explained, stats.SkippedDDL, stats.SkippedDyn, stats.SkippedScoped)
		if stats.Explained < 150 {
			t.Fatalf("MainStore EXPLAIN coverage too low: got %d statements, want >= 150", stats.Explained)
		}
	})

	t.Run("BangumiArchiveAndFTS", func(t *testing.T) {
		db := openFreshBangumiMemoryDB(t)
		allowed := map[string]bool{
			"meta":                  true,
			"bgm_subjects":          true,
			"bgm_terms":             true,
			"bgm_subject_relations": true,
			"fts_meta":              true,
			"bgm_extra_terms":       true,
			"bgm_author_works":      true,
			"bgm_fts":               true,
			"bgm_phonetic_fts":      true,
			"_repair_ids":           true,
			"sqlite_master":         true,
		}
		calls := extractPackageSQLCalls(t, filepath.Join("..", "bangumi"))
		var stats sqlExtractStats
		stats.TotalCalls = len(calls)

		for _, call := range calls {
			if call.Dynamic {
				stats.SkippedDyn++
				continue
			}
			for _, stmt := range splitSQLStatements(call.SQL) {
				kw := leadingSQLKeyword(stmt)
				if isDDLOrAdminKeyword(kw) || kw == "" {
					stats.SkippedDDL++
					continue
				}
				if !isExplainableDMLKeyword(kw) {
					stats.SkippedDyn++
					continue
				}
				tables := referencedTables(stmt)
				if !allTablesAllowed(tables, allowed) {
					stats.SkippedScoped++
					continue
				}
				if err := explainSQLStatement(db, stmt); err != nil {
					t.Fatalf("EXPLAIN failed at internal/bangumi/%s:%d (%s): %v\nSQL: %s",
						call.File, call.Line, call.Method, err, summarizeSQLForError(stmt))
				}
				stats.Explained++
			}
		}

		t.Logf("BangumiArchiveAndFTS EXPLAIN gate: totalCalls=%d explained=%d skippedDDL=%d skippedDynamic=%d skippedNonArchive=%d",
			stats.TotalCalls, stats.Explained, stats.SkippedDDL, stats.SkippedDyn, stats.SkippedScoped)
		if stats.Explained < 25 {
			t.Fatalf("BangumiArchiveAndFTS EXPLAIN coverage too low: got %d statements, want >= 25", stats.Explained)
		}
	})

	t.Run("ExtmetaSidecarAndExport", func(t *testing.T) {
		sidecarDB := openFreshExtmetaSidecarMemoryDB(t)
		exportDB := openFreshExtmetaExportMemoryDB(t)
		sidecarTables := map[string]bool{
			"ext_meta":          true,
			"ext_entries":       true,
			"ext_entry_keys":    true,
			"ext_fts":           true,
			"ext_komga_entries": true,
			"sqlite_master":     true,
		}
		exportTables := map[string]bool{
			"meta":          true,
			"entries":       true,
			"books":         true,
			"book_progress": true,
		}
		mainCatalogTables := map[string]bool{
			"json_each":     true,
			"sqlite_master": true,
		}
		mRows, err := mainDB.Query(`SELECT lower(name) FROM sqlite_master WHERE type IN ('table','view')`)
		if err != nil {
			t.Fatalf("list mainDB tables: %v", err)
		}
		defer func() { _ = mRows.Close() }()
		for mRows.Next() {
			var tbl string
			if err := mRows.Scan(&tbl); err != nil {
				t.Fatalf("scan mainDB table: %v", err)
			}
			mainCatalogTables[tbl] = true
		}
		if err := mRows.Err(); err != nil {
			t.Fatalf("iterate mainDB tables: %v", err)
		}

		calls := extractPackageSQLCalls(t, filepath.Join("..", "extmeta"))
		var stats sqlExtractStats
		stats.TotalCalls = len(calls)
		galleryAuthorExplained := 0

		for _, call := range calls {
			if call.Dynamic {
				stats.SkippedDyn++
				continue
			}
			for _, stmt := range splitSQLStatements(call.SQL) {
				kw := leadingSQLKeyword(stmt)
				if isDDLOrAdminKeyword(kw) || kw == "" {
					stats.SkippedDDL++
					continue
				}
				if !isExplainableDMLKeyword(kw) {
					stats.SkippedDyn++
					continue
				}
				tables := referencedTables(stmt)
				isMainCatalogFile := call.File != "komga_sqlite.go" && call.File != "komga_index.go" && call.File != "schema.go"
				var targetDB *sql.DB
				switch {
				case allTablesAllowed(tables, sidecarTables):
					targetDB = sidecarDB
				case call.File == "library_export.go" && allTablesAllowed(tables, exportTables):
					targetDB = exportDB
				case isMainCatalogFile && allTablesAllowed(tables, mainCatalogTables):
					targetDB = mainDB
				default:
					// Queries against dynamic upstream third-party SQLite schemas (gallery/komga)
					// are out of scope for sidecar/export/main schema checks.
					stats.SkippedScoped++
					continue
				}
				if err := explainSQLStatement(targetDB, stmt); err != nil {
					t.Fatalf("EXPLAIN failed at internal/extmeta/%s:%d (%s): %v\nSQL: %s",
						call.File, call.Line, call.Method, err, summarizeSQLForError(stmt))
				}
				stats.Explained++
				if call.File == "manager_gallery_authors.go" && targetDB == mainDB {
					galleryAuthorExplained++
				}
			}
		}

		t.Logf("ExtmetaSidecarAndExport EXPLAIN gate: totalCalls=%d explained=%d galleryAuthorMainExplained=%d skippedDDL=%d skippedDynamic=%d skippedUpstream=%d",
			stats.TotalCalls, stats.Explained, galleryAuthorExplained, stats.SkippedDDL, stats.SkippedDyn, stats.SkippedScoped)
		if stats.Explained < 20 {
			t.Fatalf("ExtmetaSidecarAndExport EXPLAIN coverage too low: got %d statements, want >= 20", stats.Explained)
		}
		if galleryAuthorExplained < 7 {
			t.Fatalf("manager_gallery_authors.go mainDB EXPLAIN coverage too low: got %d statements, want >= 7", galleryAuthorExplained)
		}
	})

	t.Run("RemoteMount", func(t *testing.T) {
		calls := extractPackageSQLCalls(t, filepath.Join("..", "remotemount"))
		var stats sqlExtractStats
		stats.TotalCalls = len(calls)

		for _, call := range calls {
			if call.Dynamic {
				stats.SkippedDyn++
				continue
			}
			for _, stmt := range splitSQLStatements(call.SQL) {
				kw := leadingSQLKeyword(stmt)
				if isDDLOrAdminKeyword(kw) || kw == "" {
					stats.SkippedDDL++
					continue
				}
				if !isExplainableDMLKeyword(kw) {
					stats.SkippedDyn++
					continue
				}
				if err := explainSQLStatement(mainDB, stmt); err != nil {
					t.Fatalf("EXPLAIN failed at internal/remotemount/%s:%d (%s): %v\nSQL: %s",
						call.File, call.Line, call.Method, err, summarizeSQLForError(stmt))
				}
				stats.Explained++
			}
		}

		t.Logf("RemoteMount EXPLAIN gate: totalCalls=%d explained=%d skippedDDL=%d skippedDynamic=%d",
			stats.TotalCalls, stats.Explained, stats.SkippedDDL, stats.SkippedDyn)
		if stats.Explained < 25 {
			t.Fatalf("RemoteMount EXPLAIN coverage too low: got %d statements, want >= 25", stats.Explained)
		}
	})

	t.Run("NegativeSelfTest", func(t *testing.T) {
		cases := []struct {
			name    string
			badSQL  string
			wantSub string
		}{
			{"missing_column", "SELECT nonexistent_column_xyz FROM books WHERE id = ?", "no such column"},
			{"missing_table", "SELECT id FROM nonexistent_table_xyz", "no such table"},
			{"missing_index", "SELECT book_id FROM zip_indexes INDEXED BY idx_nonexistent_xyz WHERE book_id = ?", "no such index"},
			{"syntax_error", "SELECT FROM WHERE", "syntax error"},
		}
		for _, tc := range cases {
			err := explainSQLStatement(mainDB, tc.badSQL)
			if err == nil {
				t.Fatalf("NegativeSelfTest(%s): expected EXPLAIN error for %q, got nil", tc.name, tc.badSQL)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.wantSub) {
				t.Fatalf("NegativeSelfTest(%s): err=%q, want substring %q", tc.name, err.Error(), tc.wantSub)
			}
		}
	})

	t.Logf("TestSQLExplainStaticGate total elapsed: %s", time.Since(started))
}
