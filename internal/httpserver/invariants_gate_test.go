package httpserver

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

type parsedProdFile struct {
	RelPath string
	AbsPath string
	Name    string
	Raw     []byte
	AST     *ast.File
}

func invariantsRepoRoot(t *testing.T) string {
	t.Helper()
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}
	return repoRoot
}

// parsePackageProdFiles parses all non-test *.go files in relPkgDir (optionally
// filtered by filename prefix such as "union", "archive_", or "admin").
func parsePackageProdFiles(t *testing.T, fset *token.FileSet, relPkgDir string, prefixes ...string) []parsedProdFile {
	t.Helper()
	if fset == nil {
		fset = token.NewFileSet()
	}
	repoRoot := invariantsRepoRoot(t)
	cleanPkg := strings.Trim(filepath.ToSlash(relPkgDir), "/")
	absDir := filepath.Join(repoRoot, filepath.FromSlash(cleanPkg))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", cleanPkg, err)
	}
	var out []parsedProdFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if len(prefixes) > 0 {
			matched := false
			for _, pfx := range prefixes {
				if pfx == "" || strings.HasPrefix(name, pfx) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		absPath := filepath.Join(absDir, name)
		raw, err := os.ReadFile(absPath)
		if err != nil {
			t.Fatalf("read %s/%s: %v", cleanPkg, name, err)
		}
		fileAST, err := parser.ParseFile(fset, absPath, raw, 0)
		if err != nil {
			t.Fatalf("parse %s/%s: %v", cleanPkg, name, err)
		}
		out = append(out, parsedProdFile{
			RelPath: cleanPkg + "/" + name,
			AbsPath: absPath,
			Name:    name,
			Raw:     raw,
			AST:     fileAST,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	if len(out) == 0 {
		t.Fatalf("expected non-empty production Go files in %s (prefixes=%v)", cleanPkg, prefixes)
	}
	return out
}

func findFuncDeclInParsedFiles(files []parsedProdFile, funcName string) (*parsedProdFile, *ast.FuncDecl) {
	for i := range files {
		for _, decl := range files[i].AST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && fn.Name.Name == funcName && fn.Body != nil {
				return &files[i], fn
			}
		}
	}
	return nil, nil
}

func findFuncDeclWithRecvInParsedFiles(files []parsedProdFile, funcName string, wantRecv bool) (*parsedProdFile, *ast.FuncDecl) {
	for i := range files {
		for _, decl := range files[i].AST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name == nil || fn.Name.Name != funcName || fn.Body == nil {
				continue
			}
			if (fn.Recv != nil) == wantRecv {
				return &files[i], fn
			}
		}
	}
	return nil, nil
}

func extractFuncBodySource(t *testing.T, fset *token.FileSet, pf *parsedProdFile, fn *ast.FuncDecl) string {
	t.Helper()
	start := fset.Position(fn.Body.Pos()).Offset
	end := fset.Position(fn.Body.End()).Offset
	if start < 0 || end <= start || end > len(pf.Raw) {
		t.Fatalf("%s: unable to slice body of %s", pf.RelPath, fn.Name.Name)
	}
	return string(pf.Raw[start:end])
}

func TestInvariantParsePackageProdFilesHelper(t *testing.T) {
	fset := token.NewFileSet()
	adminFiles := parsePackageProdFiles(t, fset, "internal/httpserver", "admin")
	seen := make(map[string]bool, len(adminFiles))
	for _, pf := range adminFiles {
		if strings.HasSuffix(pf.Name, "_test.go") {
			t.Fatalf("parsePackageProdFiles must exclude test file %s", pf.RelPath)
		}
		if !strings.HasPrefix(pf.Name, "admin") {
			t.Fatalf("parsePackageProdFiles prefix filter leaked %s", pf.RelPath)
		}
		seen[pf.Name] = true
	}
	for _, want := range []string{"admin.go", "admin_settings_cache.go", "admin_jobs_metadata.go"} {
		if !seen[want] {
			t.Fatalf("parsePackageProdFiles(internal/httpserver, admin) missing %s", want)
		}
	}
	if pf, fn := findFuncDeclInParsedFiles(adminFiles, "clearCache"); pf == nil || fn == nil || pf.Name != "admin_settings_cache.go" {
		t.Fatalf("expected clearCache in admin_settings_cache.go, got pf=%v fn=%v", pf, fn)
	}
	if pf, fn := findFuncDeclInParsedFiles(adminFiles, "probeGitHubReleaseConnectivity"); pf == nil || fn == nil || pf.Name != "admin_jobs_metadata.go" {
		t.Fatalf("expected probeGitHubReleaseConnectivity in admin_jobs_metadata.go, got pf=%v fn=%v", pf, fn)
	}
}

func readAllInvariantsDocs(t *testing.T) string {
	t.Helper()
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	overviewPath := filepath.Join(repoRoot, "docs", "INVARIANTS.md")
	overviewRaw, err := os.ReadFile(overviewPath)
	if err != nil {
		t.Fatalf("read %s: %v", overviewPath, err)
	}

	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	entries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	parts := make([]string, 0, 1+len(names))
	parts = append(parts, string(overviewRaw))
	for _, name := range names {
		p := filepath.Join(shardsDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n\n")
}

type sourceCommentBlock struct {
	startLine  int
	endLine    int
	isLine     bool
	standalone bool
	text       string
}

func isStandaloneCommentOffsetBytes(src []byte, offset int) bool {
	for i := offset - 1; i >= 0 && src[i] != '\n'; i-- {
		switch src[i] {
		case ' ', '\t', '\r', '\f', '\v':
		default:
			return false
		}
	}
	return true
}

func isStandaloneCommentOffsetString(src string, offset int) bool {
	for i := offset - 1; i >= 0 && src[i] != '\n'; i-- {
		switch src[i] {
		case ' ', '\t', '\r', '\f', '\v':
		default:
			return false
		}
	}
	return true
}

func extractGoCommentBlocks(filename string, src []byte) []sourceCommentBlock {
	fset := token.NewFileSet()
	file := fset.AddFile(filename, fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)

	var blocks []sourceCommentBlock
	sawCodeSinceLastComment := false
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.COMMENT {
			sawCodeSinceLastComment = true
			continue
		}
		offset := file.Offset(pos)
		curStandalone := isStandaloneCommentOffsetBytes(src, offset)
		startLine := file.Line(pos)
		endLine := startLine + strings.Count(lit, "\n")
		isLine := strings.HasPrefix(lit, "//")
		if isLine && curStandalone && !sawCodeSinceLastComment && len(blocks) > 0 {
			prev := &blocks[len(blocks)-1]
			if prev.isLine && prev.standalone && startLine == prev.endLine+1 {
				prev.text += "\n" + lit
				prev.endLine = endLine
				sawCodeSinceLastComment = false
				continue
			}
		}
		blocks = append(blocks, sourceCommentBlock{
			startLine:  startLine,
			endLine:    endLine,
			isLine:     isLine,
			standalone: curStandalone,
			text:       lit,
		})
		sawCodeSinceLastComment = false
	}
	return blocks
}

func isASCIIIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
}

func isASCIIIdentPart(b byte) bool {
	return isASCIIIdentStart(b) || (b >= '0' && b <= '9')
}

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isCPPDigitSeparator(src string, quoteIdx int) bool {
	if quoteIdx <= 0 || quoteIdx+1 >= len(src) {
		return false
	}
	if !isASCIIHexDigit(src[quoteIdx-1]) || !isASCIIHexDigit(src[quoteIdx+1]) {
		return false
	}
	j := quoteIdx - 1
	for j > 0 && (isASCIIIdentPart(src[j-1]) || src[j-1] == '\'') {
		j--
	}
	return src[j] >= '0' && src[j] <= '9'
}

func isJSRegexPrefixKeyword(word string) bool {
	switch word {
	case "return", "throw", "case", "delete", "void", "typeof", "yield", "await",
		"in", "instanceof", "of", "new", "else", "do":
		return true
	}
	return false
}

func isJSControlCondKeyword(word string) bool {
	switch word {
	case "if", "while", "for", "with":
		return true
	}
	return false
}

// extractCLikeCommentBlocks extracts real // and /*...*/ comments from JS/TS/TSX/JSX/Kotlin/Java/C++
// sources while strictly skipping string literals (including escaped quotes, JS/TS template
// literals with nested ${...}, Kotlin raw """...""" and ${...}, Java text blocks, C++ raw R"(...)"
// with u8/u/U/L encoding prefixes, C++14 digit separators, JSX closing/self-closing tags, and
// JS/TS regex literals including after control-flow parens). Only consecutive standalone // lines
// with no intervening code tokens are merged into one block.
func extractCLikeCommentBlocks(src string, ext string) []sourceCommentBlock {
	isJSX := ext == ".tsx" || ext == ".jsx"
	isJS := ext == ".js" || ext == ".ts" || isJSX
	isKT := ext == ".kt"
	isJava := ext == ".java"
	isCPP := ext == ".cpp" || ext == ".h"

	type interpFrame struct {
		kind       byte // '`': JS template, '"': Kotlin normal string, 'T': Kotlin triple string
		braceDepth int
	}

	n := len(src)
	i := 0
	line := 1
	regexAllowed := true
	prevWasDot := false
	pendingControlParen := false
	pendingForKeyword := false
	sawCodeSinceLastComment := false
	var parenStack []bool
	var interpStack []interpFrame
	var blocks []sourceCommentBlock

	appendBlock := func(startLine, endLine int, isLine, standalone bool, raw string) {
		if isLine && standalone && !sawCodeSinceLastComment && len(blocks) > 0 {
			prev := &blocks[len(blocks)-1]
			if prev.isLine && prev.standalone && startLine == prev.endLine+1 {
				prev.text += "\n" + raw
				prev.endLine = endLine
				sawCodeSinceLastComment = false
				return
			}
		}
		blocks = append(blocks, sourceCommentBlock{
			startLine:  startLine,
			endLine:    endLine,
			isLine:     isLine,
			standalone: standalone,
			text:       raw,
		})
		sawCodeSinceLastComment = false
	}

	skipEscaped := func() {
		// Called when src[i] == '\\'.
		i++
		if i >= n {
			return
		}
		if src[i] == '\r' && i+1 < n && src[i+1] == '\n' {
			line++
			i += 2
			return
		}
		if src[i] == '\n' {
			line++
			i++
			return
		}
		_, size := utf8.DecodeRuneInString(src[i:])
		if size <= 0 {
			size = 1
		}
		i += size
	}

	scanJSTemplateBody := func() {
		for i < n {
			ch := src[i]
			if ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == '`' {
				i++
				regexAllowed = false
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return
			}
			if ch == '$' && i+1 < n && src[i+1] == '{' {
				i += 2
				interpStack = append(interpStack, interpFrame{kind: '`', braceDepth: 1})
				regexAllowed = true
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return
			}
			if ch == '\n' {
				line++
			}
			i++
		}
	}

	scanKotlinStringBody := func(triple bool) {
		for i < n {
			ch := src[i]
			if !triple && ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == '$' && i+1 < n && src[i+1] == '{' {
				i += 2
				kind := byte('"')
				if triple {
					kind = 'T'
				}
				interpStack = append(interpStack, interpFrame{kind: kind, braceDepth: 1})
				return
			}
			if triple {
				if ch == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
					// In Kotlin raw strings, runs of >3 quotes end on the last 3 quotes.
					for i+3 < n && src[i+3] == '"' {
						i++
					}
					i += 3
					return
				}
			} else {
				if ch == '"' {
					i++
					return
				}
				if ch == '\n' {
					line++
					i++
					return
				}
			}
			if ch == '\n' {
				line++
			}
			i++
		}
	}

	scanQuotedString := func(quote byte) {
		for i < n {
			ch := src[i]
			if ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == quote {
				i++
				return
			}
			if ch == '\n' {
				line++
				i++
				return
			}
			i++
		}
	}

	tryScanCPPRawString := func() bool {
		// Called when isCPP && src[i] == 'R' && i+1 < n && src[i+1] == '"'.
		// Ensure R is not the tail of a regular identifier (allow u8/u/U/L encoding prefixes).
		if i > 0 && isASCIIIdentPart(src[i-1]) {
			prefixOK := false
			if i >= 2 && src[i-2] == 'u' && src[i-1] == '8' && (i == 2 || !isASCIIIdentPart(src[i-3])) {
				prefixOK = true
			} else if (src[i-1] == 'u' || src[i-1] == 'U' || src[i-1] == 'L') && (i == 1 || !isASCIIIdentPart(src[i-2])) {
				prefixOK = true
			}
			if !prefixOK {
				return false
			}
		}
		j := i + 2
		delimStart := j
		for j < n && src[j] != '(' {
			b := src[j]
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == ')' || b == '\\' || j-delimStart > 16 {
				return false
			}
			j++
		}
		if j >= n || src[j] != '(' {
			return false
		}
		delim := src[delimStart:j]
		closing := ")" + delim + `"`
		i = j + 1
		for i < n {
			if strings.HasPrefix(src[i:], closing) {
				i += len(closing)
				return true
			}
			if src[i] == '\n' {
				line++
			}
			i++
		}
		return true
	}

	tryScanJSRegex := func() bool {
		// Called when isJS && regexAllowed && src[i] == '/' (not // or /*).
		j := i + 1
		inClass := false
		for j < n {
			ch := src[j]
			if ch == '\n' || ch == '\r' {
				return false
			}
			if ch == '\\' {
				if j+1 >= n || src[j+1] == '\n' || src[j+1] == '\r' {
					return false
				}
				j += 2
				continue
			}
			if ch == '[' {
				inClass = true
				j++
				continue
			}
			if ch == ']' {
				inClass = false
				j++
				continue
			}
			if ch == '/' && !inClass {
				j++
				for j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z')) {
					j++
				}
				i = j
				regexAllowed = false
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return true
			}
			j++
		}
		return false
	}

	for i < n {
		ch := src[i]

		// Whitespace (does not alter control-paren or comment-merging state)
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\f' || ch == '\v' {
			i++
			continue
		}
		if ch == '\n' {
			line++
			i++
			continue
		}

		// Line comment //
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			start := i
			startLine := line
			standalone := isStandaloneCommentOffsetString(src, start)
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			raw := strings.TrimSuffix(src[start:i], "\r")
			appendBlock(startLine, startLine, true, standalone, raw)
			continue
		}

		// Block comment /* ... */
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			startLine := line
			standalone := isStandaloneCommentOffsetString(src, start)
			i += 2
			for i < n {
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					i += 2
					break
				}
				if src[i] == '\n' {
					line++
				}
				i++
			}
			appendBlock(startLine, line, false, standalone, src[start:i])
			continue
		}

		// JSX closing tag `</Tag>` or fragment `</>` (short-circuit before `<` / JS regex)
		if isJSX && ch == '<' && i+1 < n && src[i+1] == '/' && i+2 < n && (isASCIIIdentStart(src[i+2]) || src[i+2] == '>') {
			sawCodeSinceLastComment = true
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// JSX self-closing tag end `/>` (short-circuit before JS regex)
		if isJSX && ch == '/' && i+1 < n && src[i+1] == '>' {
			sawCodeSinceLastComment = true
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// JS/TS regex literal
		if isJS && ch == '/' && regexAllowed {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			if tryScanJSRegex() {
				continue
			}
			i++
			regexAllowed = true
			prevWasDot = false
			continue
		}

		// Kotlin / Java triple-quoted strings """..."""
		if (isKT || isJava) && ch == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i += 3
			if isKT {
				scanKotlinStringBody(true)
			} else {
				for i < n {
					if src[i] == '\\' {
						skipEscaped()
						continue
					}
					if src[i] == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
						i += 3
						break
					}
					if src[i] == '\n' {
						line++
					}
					i++
				}
			}
			continue
		}

		// Double-quoted strings
		if ch == '"' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i++
			if isKT {
				scanKotlinStringBody(false)
			} else {
				scanQuotedString('"')
				regexAllowed = false
				prevWasDot = false
			}
			continue
		}

		// Single-quoted strings / char literals (skipping C++14 digit separators like 1'000)
		if ch == '\'' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			if isCPP && isCPPDigitSeparator(src, i) {
				i++
				continue
			}
			i++
			scanQuotedString('\'')
			regexAllowed = false
			prevWasDot = false
			continue
		}

		// JS/TS template literal or Kotlin backtick-escaped identifier
		if ch == '`' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i++
			if isJS {
				scanJSTemplateBody()
			} else if isKT {
				for i < n && src[i] != '`' && src[i] != '\n' {
					i++
				}
				if i < n && src[i] == '`' {
					i++
				}
			}
			continue
		}

		// Interpolation brace tracking for JS/TS ${...} and Kotlin ${...}
		if ch == '{' {
			sawCodeSinceLastComment = true
			if len(interpStack) > 0 {
				interpStack[len(interpStack)-1].braceDepth++
			}
			i++
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}
		if ch == '}' {
			sawCodeSinceLastComment = true
			i++
			if len(interpStack) > 0 {
				top := &interpStack[len(interpStack)-1]
				top.braceDepth--
				if top.braceDepth == 0 {
					kind := top.kind
					interpStack = interpStack[:len(interpStack)-1]
					switch kind {
					case '`':
						scanJSTemplateBody()
					case '"':
						scanKotlinStringBody(false)
					case 'T':
						scanKotlinStringBody(true)
					}
					continue
				}
			}
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// Identifiers / keywords (C++ raw strings with optional u8/u/U/L prefix; JS/TS regex vs division context)
		if isASCIIIdentStart(ch) {
			sawCodeSinceLastComment = true
			start := i
			i++
			for i < n && isASCIIIdentPart(src[i]) {
				i++
			}
			word := src[start:i]
			if isCPP && i < n && src[i] == '"' && (word == "R" || word == "u8R" || word == "uR" || word == "UR" || word == "LR") {
				saved := i
				i = saved - 1
				if tryScanCPPRawString() {
					regexAllowed = false
					prevWasDot = false
					pendingControlParen = false
					pendingForKeyword = false
					continue
				}
				i = saved
			}
			if !prevWasDot && isJSControlCondKeyword(word) {
				pendingControlParen = true
				pendingForKeyword = word == "for"
				regexAllowed = false
			} else if !prevWasDot && pendingForKeyword && word == "await" {
				pendingControlParen = true
				pendingForKeyword = false
				regexAllowed = false
			} else {
				pendingControlParen = false
				pendingForKeyword = false
				if !prevWasDot && isJSRegexPrefixKeyword(word) {
					regexAllowed = true
				} else {
					regexAllowed = false
				}
			}
			prevWasDot = false
			continue
		}

		// Numeric literals
		if ch >= '0' && ch <= '9' {
			sawCodeSinceLastComment = true
			i++
			for i < n && (isASCIIIdentPart(src[i]) || (isCPP && src[i] == '\'')) {
				i++
			}
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// Operators & punctuation for JS/TS regex heuristic
		sawCodeSinceLastComment = true
		if (ch == '+' && i+1 < n && src[i+1] == '+') || (ch == '-' && i+1 < n && src[i+1] == '-') {
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}
		switch ch {
		case '(':
			if isJS {
				parenStack = append(parenStack, pendingControlParen)
			}
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case ')':
			if isJS && len(parenStack) > 0 {
				regexAllowed = parenStack[len(parenStack)-1]
				parenStack = parenStack[:len(parenStack)-1]
			} else {
				regexAllowed = false
			}
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case ']':
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case '.':
			regexAllowed = false
			prevWasDot = true
			pendingControlParen = false
			pendingForKeyword = false
		case '[', ',', ';', ':', '?', '=', '!', '&', '|', '^', '~', '+', '-', '*', '/', '%', '<', '>':
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		default:
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		}
		i++
	}

	return blocks
}

// ---------------------------------------------------------------------------
// Database Field Salt Ledger Gate (docs/invariants/salt-ledger.json)
// ---------------------------------------------------------------------------

type saltVirtualFile struct {
	RelPath string
	PkgPath string
	Src     []byte
}

type sqlTableSchema struct {
	Name       string
	Columns    map[string]bool
	UniqueCols map[string]bool
}

type dbFieldInfo struct {
	Model          string
	Field          string
	Table          string
	Column         string
	IsPrimaryModel bool
	IsUniqueAnchor bool
}

type dbModelSchema struct {
	Name           string
	Table          string
	IsPrimaryModel bool
	Fields         map[string]*dbFieldInfo
}

type saltFieldObservation struct {
	FieldKey           string
	Model              string
	Field              string
	Table              string
	Column             string
	HashOrVersionSink  bool
	SQLUniqueAnchor    bool
	CrossPackageFanout int
	FanoutPackages     []string
	Sinks              []string
}

type saltLedgerFile struct {
	SchemaVersion int               `json:"schema_version"`
	RedSalts      []saltLedgerEntry `json:"red_salts"`
	Exemptions    []saltExemption   `json:"exemptions"`
}

type saltLedgerEntry struct {
	Field         string   `json:"field"`
	DBColumn      string   `json:"db_column"`
	Indicators    []string `json:"indicators"`
	Sinks         []string `json:"sinks,omitempty"`
	DerivedStores []string `json:"derived_stores,omitempty"`
	MutationRule  string   `json:"mutation_rule"`
}

type saltExemption struct {
	Field        string `json:"field"`
	ExemptReason string `json:"exempt_reason"`
}

type saltScanInput struct {
	DDLFiles           []saltVirtualFile
	DatabaseModelFiles []saltVirtualFile
	CodeFiles          []saltVirtualFile
}

var (
	reSQLCreateTable       = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?\s*\(`)
	reSQLCreateUniqueIndex = regexp.MustCompile(`(?i)\bCREATE\s+UNIQUE\s+INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `\[]?[A-Za-z_][A-Za-z0-9_]*["` + "`" + `\]]?\s+ON\s+["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?\s*\(`)
	reSQLTablePKOrUnique   = regexp.MustCompile(`(?i)^(?:CONSTRAINT\s+\S+\s+)?(PRIMARY\s+KEY|UNIQUE)\s*\(`)
	reSQLNonColConstraint  = regexp.MustCompile(`(?i)^(?:CONSTRAINT\b|FOREIGN\s+KEY\b|CHECK\b)`)
	reSQLInlinePKOrUnique  = regexp.MustCompile(`(?i)\b(?:PRIMARY\s+KEY|UNIQUE)\b`)
	reSQLIdent             = regexp.MustCompile(`^["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?`)
	reSaltSinkName         = regexp.MustCompile(`(?i:Version|CacheKey|Fingerprint|Hash|Signature|Revision|ThumbURL)|(?:^|[a-z0-9_])Sig(?:$|[A-Z0-9_])|ETag|(?:^|_)etag(?:$|_)`)
	reSaltNonCtorPrefix    = regexp.MustCompile(`(?i)^(?:List|Get|Load|Save|Record|Update|Upsert|Delete|Clear|Mark|Migrate|Commit|Verify|Create|Evict|Has|Is|Check|Compare|Match|Print|Set|Ensure|Run|Rollback|Insert|Canonicalize|Wait|Inspect|Read|Write|Apply|Lookup|Scan|Query|Find|Sync|Fetch|Resolve|Prepare|Drop|Rebuild|Parse|Decode|Encode|Validate|Normalize|Strip|Format|Open|Close|Start|Stop|Cancel|Handle|Serve|Patch|Post|Put|Remove|Add|Init|Cached|Detect|Extract|Probe|Visit|Plan|Generate|Render|New[A-Z]*Store|ArchiveIndex|KoboDevice|LibraryMetadata|MetadataSource|SeriesMetadata|BookMetadata|Matches)`)
	reSaltIOOrDBCall       = regexp.MustCompile(`(?i)^(?:Exec|Query|Scan|Get|Open|Read|Load|List|Fetch|Lookup|Stat|Has|Delete|Save|Upsert|Update|Insert|Record|Close|Log|Info|Warn|Error|Debug|Printf|Println|Print|Cached|Detect|Extract|Probe|ArchiveIndex|Check|Download)`)
)

var (
	dbPrimaryStructTableAliases = map[string]string{
		"ReadList":          "readlists",
		"APIKey":            "auth_api_keys",
		"ClientConnection":  "auth_client_connections",
		"AdminUser":         "auth_admin",
		"Account":           "provider_accounts",
		"KoboEntitlement":   "kobo_device_entitlements",
		"KoboDismissedItem": "kobo_device_dismissed_items",
		"ArchiveIndexStats": "zip_indexes",
		"DownloadStats":     "book_download_stats",
	}
	dbSecondaryStructTableAliases = map[string]string{
		"ScrapedMetadata": "series_metadata",
		"KoboSeriesMeta":  "series_metadata",
	}
	dbFieldColumnOverrides = map[string]string{
		"AuthSession.ID":                        "token_hash",
		"ScrapedMetadata.SubjectID":             "bgm_subject_id",
		"ScrapedMetadata.Confidence":            "scrape_confidence",
		"ScrapedMetadata.CoverURL":              "bgm_cover_url",
		"ScrapedMetadata.Score":                 "bgm_score",
		"ScrapedMetadata.Rank":                  "bgm_rank",
		"DownloadStats.Duration":                "duration_ns",
		"ArchiveIndexStats.Duration":            "index_duration_ns",
		"LibrarySchedule.ScanMemberLibraryIDs":  "scan_member_ids_json",
		"LibrarySweepPref.ScanMemberLibraryIDs": "scan_member_ids_json",
	}
	stdHashImportPaths = map[string]bool{
		"crypto/sha256": true,
		"crypto/sha1":   true,
		"crypto/md5":    true,
		"hash/crc32":    true,
		"crypto/hmac":   true,
	}
)

func camelToSnakeASCII(s string) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func extractSQLBalancedParens(sqlText string, openIdx int) (string, int, bool) {
	if openIdx < 0 || openIdx >= len(sqlText) || sqlText[openIdx] != '(' {
		return "", -1, false
	}
	depth := 0
	inSingle := false
	for i := openIdx; i < len(sqlText); i++ {
		ch := sqlText[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(sqlText) && sqlText[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 {
				return sqlText[openIdx+1 : i], i, true
			}
		}
	}
	return "", -1, false
}

func splitTopLevelSQLComma(body string) []string {
	var parts []string
	depth := 0
	inSingle := false
	start := 0
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, body[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, body[start:])
	return parts
}

func stripSQLLineComments(sqlText string) string {
	lines := strings.Split(strings.ReplaceAll(sqlText, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "--"); idx >= 0 {
			lines[i] = line[:idx]
		}
	}
	return strings.Join(lines, "\n")
}

func parseSQLColumnList(rawList string) []string {
	var cols []string
	for _, item := range splitTopLevelSQLComma(rawList) {
		item = strings.TrimSpace(item)
		if m := reSQLIdent.FindStringSubmatch(item); m != nil {
			cols = append(cols, strings.ToLower(m[1]))
		}
	}
	return cols
}

func parseSQLiteDDL(files []saltVirtualFile) (map[string]*sqlTableSchema, error) {
	tables := make(map[string]*sqlTableSchema)
	ensureTable := func(name string) *sqlTableSchema {
		name = strings.ToLower(name)
		t, ok := tables[name]
		if !ok {
			t = &sqlTableSchema{
				Name:       name,
				Columns:    make(map[string]bool),
				UniqueCols: make(map[string]bool),
			}
			tables[name] = t
		}
		return t
	}

	// Track tables already defined by earlier authoritative files (e.g. schema.go before migrations.go).
	definedTables := make(map[string]bool)

	for _, vf := range files {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse DDL %s: %w", vf.RelPath, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			// Extract addColumnIfMissingTx(tx, "table", "col", ...) and struct-literal column migration slices
			// like {"metadata_sources", "title_mode", "TEXT ..."}.
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "addColumnIfMissingTx" && len(call.Args) >= 3 {
					tLit, ok1 := call.Args[1].(*ast.BasicLit)
					cLit, ok2 := call.Args[2].(*ast.BasicLit)
					if ok1 && ok2 && tLit.Kind == token.STRING && cLit.Kind == token.STRING {
						if tbl, e1 := strconv.Unquote(tLit.Value); e1 == nil {
							if col, e2 := strconv.Unquote(cLit.Value); e2 == nil {
								ensureTable(tbl).Columns[strings.ToLower(col)] = true
							}
						}
					}
				}
			}
			if cl, ok := n.(*ast.CompositeLit); ok && len(cl.Elts) == 3 {
				l0, ok0 := cl.Elts[0].(*ast.BasicLit)
				l1, ok1 := cl.Elts[1].(*ast.BasicLit)
				l2, ok2 := cl.Elts[2].(*ast.BasicLit)
				if ok0 && ok1 && ok2 && l0.Kind == token.STRING && l1.Kind == token.STRING && l2.Kind == token.STRING {
					if tbl, e0 := strconv.Unquote(l0.Value); e0 == nil {
						if col, e1 := strconv.Unquote(l1.Value); e1 == nil {
							if def, e2 := strconv.Unquote(l2.Value); e2 == nil {
								tblLow := strings.ToLower(tbl)
								colLow := strings.ToLower(col)
								upperDef := strings.ToUpper(def)
								if definedTables[tblLow] && reSQLIdent.MatchString(colLow) &&
									(strings.HasPrefix(upperDef, "TEXT") || strings.HasPrefix(upperDef, "INTEGER") || strings.HasPrefix(upperDef, "REAL")) {
									ensureTable(tblLow).Columns[colLow] = true
								}
							}
						}
					}
				}
			}

			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			sqlText, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			clean := stripSQLLineComments(sqlText)

			// 1. CREATE TABLE ...
			for _, loc := range reSQLCreateTable.FindAllStringSubmatchIndex(clean, -1) {
				tblName := strings.ToLower(clean[loc[2]:loc[3]])
				if strings.HasSuffix(tblName, "_v3") || definedTables[tblName] {
					continue
				}
				openParen := loc[1] - 1
				body, _, ok := extractSQLBalancedParens(clean, openParen)
				if !ok {
					continue
				}
				tbl := ensureTable(tblName)
				definedTables[tblName] = true
				for _, clause := range splitTopLevelSQLComma(body) {
					clause = strings.TrimSpace(clause)
					if clause == "" {
						continue
					}
					if m := reSQLTablePKOrUnique.FindStringSubmatchIndex(clause); m != nil {
						if colBody, _, ok := extractSQLBalancedParens(clause, m[1]-1); ok {
							for _, col := range parseSQLColumnList(colBody) {
								tbl.Columns[col] = true
								tbl.UniqueCols[col] = true
							}
						}
						continue
					}
					if reSQLNonColConstraint.MatchString(clause) {
						continue
					}
					m := reSQLIdent.FindStringSubmatchIndex(clause)
					if m == nil {
						continue
					}
					colName := strings.ToLower(clause[m[2]:m[3]])
					tbl.Columns[colName] = true
					rest := clause[m[1]:]
					if reSQLInlinePKOrUnique.MatchString(rest) {
						tbl.UniqueCols[colName] = true
					}
				}
			}

			// 2. CREATE UNIQUE INDEX ...
			for _, loc := range reSQLCreateUniqueIndex.FindAllStringSubmatchIndex(clean, -1) {
				tblName := strings.ToLower(clean[loc[2]:loc[3]])
				if strings.HasSuffix(tblName, "_v3") {
					continue
				}
				openParen := loc[1] - 1
				colBody, _, ok := extractSQLBalancedParens(clean, openParen)
				if !ok {
					continue
				}
				tbl := ensureTable(tblName)
				for _, col := range parseSQLColumnList(colBody) {
					tbl.Columns[col] = true
					tbl.UniqueCols[col] = true
				}
			}
			return true
		})
	}
	return tables, nil
}

func resolveStructTable(structName string, tables map[string]*sqlTableSchema) (tableName string, isPrimary bool, ok bool) {
	if tbl, exists := dbPrimaryStructTableAliases[structName]; exists {
		if _, has := tables[tbl]; has {
			return tbl, true, true
		}
	}
	if tbl, exists := dbSecondaryStructTableAliases[structName]; exists {
		if _, has := tables[tbl]; has {
			return tbl, false, true
		}
	}
	snake := camelToSnakeASCII(structName)
	candidates := []string{snake, snake + "s", snake + "es"}
	if strings.HasSuffix(snake, "y") {
		candidates = append(candidates, strings.TrimSuffix(snake, "y")+"ies")
	}
	for _, cand := range candidates {
		if _, has := tables[cand]; has {
			return cand, true, true
		}
	}
	compact := strings.ToLower(structName)
	for tbl := range tables {
		tblCompact := strings.ReplaceAll(tbl, "_", "")
		if tblCompact == compact || tblCompact == compact+"s" {
			return tbl, true, true
		}
	}
	return "", false, false
}

func resolveStructFieldColumn(modelName, fieldName, jsonName string, tbl *sqlTableSchema) string {
	if ov, ok := dbFieldColumnOverrides[modelName+"."+fieldName]; ok {
		if tbl.Columns[ov] {
			return ov
		}
	}
	snakeField := camelToSnakeASCII(fieldName)
	snakeJSON := ""
	if jsonName != "" {
		snakeJSON = camelToSnakeASCII(jsonName)
	}
	candidates := []string{snakeField, snakeField + "_json"}
	if snakeJSON != "" {
		candidates = append(candidates, snakeJSON, snakeJSON+"_json")
	}
	for _, cand := range candidates {
		if cand != "" && tbl.Columns[cand] {
			return cand
		}
	}
	compactField := strings.ToLower(fieldName)
	for col := range tbl.Columns {
		if strings.ReplaceAll(col, "_", "") == compactField {
			return col
		}
	}
	return ""
}

func parsePersistedDatabaseModels(files []saltVirtualFile, tables map[string]*sqlTableSchema) (map[string]*dbModelSchema, error) {
	models := make(map[string]*dbModelSchema)
	for _, vf := range files {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse model %s: %w", vf.RelPath, err)
		}
		for _, decl := range fileAST.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name == nil || !ast.IsExported(ts.Name.Name) {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				tableName, isPrimary, matched := resolveStructTable(ts.Name.Name, tables)
				if !matched {
					continue
				}
				tbl := tables[tableName]
				m := &dbModelSchema{
					Name:           ts.Name.Name,
					Table:          tableName,
					IsPrimaryModel: isPrimary,
					Fields:         make(map[string]*dbFieldInfo),
				}
				for _, field := range st.Fields.List {
					jsonName := ""
					if field.Tag != nil {
						if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
							tagVal := reflect.StructTag(unq).Get("json")
							if comma := strings.IndexByte(tagVal, ','); comma >= 0 {
								tagVal = tagVal[:comma]
							}
							if tagVal != "" && tagVal != "-" {
								jsonName = tagVal
							}
						}
					}
					for _, name := range field.Names {
						if !ast.IsExported(name.Name) {
							continue
						}
						col := resolveStructFieldColumn(ts.Name.Name, name.Name, jsonName, tbl)
						m.Fields[name.Name] = &dbFieldInfo{
							Model:          ts.Name.Name,
							Field:          name.Name,
							Table:          tableName,
							Column:         col,
							IsPrimaryModel: isPrimary,
							IsUniqueAnchor: isPrimary && col != "" && tbl.UniqueCols[col],
						}
					}
				}
				models[ts.Name.Name] = m
			}
		}
	}
	return models, nil
}
