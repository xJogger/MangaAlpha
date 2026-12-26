package diagnostics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	errorCodesJSONSchemaVersion = "1.0"
	errorCodesGeneratedBanner   = "<!-- GENERATED FROM tests/contracts/error_codes/error_codes.json BY scripts/sync-error-codes.py --write. DO NOT EDIT DIRECTLY. -->"
)

var (
	reErrorCodeFormat = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	reLocaleKeyFormat = regexp.MustCompile(`^[a-z]{2,3}(?:-[A-Za-z0-9]{2,8})*$`)
	reRawJSONCodeLit  = regexp.MustCompile(`"code"\s*:\s*"([A-Z][A-Z0-9_]{1,63})"`)
)

type parsedErrorCodesDoc struct {
	Active  map[string]int // code -> 1-based line number
	Retired map[string]int // code -> 1-based line number
}

type errorCodeActiveEntry struct {
	Code        string            `json:"code"`
	Layer       string            `json:"layer"`
	HTTPOrScope string            `json:"httpOrScope"`
	Description string            `json:"description"`
	Messages    map[string]string `json:"messages"`
}

type errorCodeRetiredEntry struct {
	Code         string `json:"code"`
	RetiredSince string `json:"retiredSince"`
	Replacement  string `json:"replacement"`
	Reason       string `json:"reason"`
}

type errorCodesJSONRegistry struct {
	SchemaVersion   string                  `json:"schemaVersion"`
	RequiredLocales []string                `json:"requiredLocales"`
	Active          []errorCodeActiveEntry  `json:"active"`
	Retired         []errorCodeRetiredEntry `json:"retired"`
}

func checkErrorCodesJSONNoDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := make(map[string]struct{})
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return fmt.Errorf("expected string key, got %T", keyTok)
				}
				if _, dup := seen[key]; dup {
					return fmt.Errorf("duplicate JSON object key %q", key)
				}
				seen[key] = struct{}{}
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		}
		return nil
	}
	return walk()
}

func decodeErrorCodesJSONStrict(raw []byte) (errorCodesJSONRegistry, error) {
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return errorCodesJSONRegistry{}, errors.New("error_codes.json must end with a trailing newline")
	}
	if err := checkErrorCodesJSONNoDuplicateKeys(raw); err != nil {
		return errorCodesJSONRegistry{}, err
	}
	var reg errorCodesJSONRegistry
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reg); err != nil {
		return errorCodesJSONRegistry{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errorCodesJSONRegistry{}, errors.New("unexpected trailing JSON token")
		}
		return errorCodesJSONRegistry{}, err
	}
	return reg, nil
}

func validateTableCell(val, label string, allowEmpty bool) []string {
	var errs []string
	if !allowEmpty && strings.TrimSpace(val) == "" {
		errs = append(errs, label+" must be non-empty")
	}
	if strings.ContainsAny(val, "\r\n") {
		errs = append(errs, label+" must not contain newlines")
	}
	if strings.Contains(val, "|") {
		errs = append(errs, label+" must not contain pipe '|'")
	}
	return errs
}

func validateErrorCodesJSONRegistry(reg errorCodesJSONRegistry) (map[string]errorCodeActiveEntry, map[string]errorCodeRetiredEntry, []string) {
	activeMap := make(map[string]errorCodeActiveEntry, len(reg.Active))
	retiredMap := make(map[string]errorCodeRetiredEntry, len(reg.Retired))
	var errs []string

	if reg.SchemaVersion != errorCodesJSONSchemaVersion {
		errs = append(errs, fmt.Sprintf("schemaVersion = %q, want %q", reg.SchemaVersion, errorCodesJSONSchemaVersion))
	}

	reqLocales := make(map[string]bool)
	for _, loc := range reg.RequiredLocales {
		if !reLocaleKeyFormat.MatchString(loc) {
			errs = append(errs, fmt.Sprintf("invalid locale key %q in requiredLocales", loc))
			continue
		}
		if reqLocales[loc] {
			errs = append(errs, fmt.Sprintf("duplicate locale %q in requiredLocales", loc))
			continue
		}
		reqLocales[loc] = true
	}
	for _, must := range []string{"zh-CN", "en"} {
		if !reqLocales[must] {
			errs = append(errs, fmt.Sprintf("requiredLocales must include %q", must))
		}
		reqLocales[must] = true
	}

	if len(reg.Active) == 0 {
		errs = append(errs, "active error codes array must be non-empty")
	}
	if reg.Retired == nil {
		errs = append(errs, "retired array must be present (use [] if none)")
	}

	prevActive := ""
	for i, entry := range reg.Active {
		prefix := fmt.Sprintf("active[%d]", i)
		if !reErrorCodeFormat.MatchString(entry.Code) {
			errs = append(errs, fmt.Sprintf("%s: invalid error code format %q", prefix, entry.Code))
		} else {
			if _, dup := activeMap[entry.Code]; dup {
				errs = append(errs, fmt.Sprintf("%s: duplicate active error code %s", prefix, entry.Code))
			} else {
				activeMap[entry.Code] = entry
			}
			if prevActive != "" && entry.Code < prevActive {
				errs = append(errs, fmt.Sprintf("%s: active codes must be sorted ascending (%s after %s)", prefix, entry.Code, prevActive))
			}
			prevActive = entry.Code
		}
		errs = append(errs, validateTableCell(entry.Layer, prefix+".layer", false)...)
		errs = append(errs, validateTableCell(entry.HTTPOrScope, prefix+".httpOrScope", false)...)
		errs = append(errs, validateTableCell(entry.Description, prefix+".description", false)...)

		if len(entry.Messages) == 0 {
			errs = append(errs, prefix+".messages must be a non-empty locale->message object")
			continue
		}
		for loc, msg := range entry.Messages {
			if !reLocaleKeyFormat.MatchString(loc) {
				errs = append(errs, fmt.Sprintf("%s.messages has invalid locale key %q", prefix, loc))
			}
			if strings.TrimSpace(msg) == "" {
				errs = append(errs, fmt.Sprintf("%s.messages[%q] must be non-empty", prefix, loc))
			} else if strings.ContainsAny(msg, "\r\n") {
				errs = append(errs, fmt.Sprintf("%s.messages[%q] must not contain newlines", prefix, loc))
			}
		}
		for loc := range reqLocales {
			if strings.TrimSpace(entry.Messages[loc]) == "" {
				errs = append(errs, fmt.Sprintf("%s (%s): missing non-empty messages[%q]", prefix, entry.Code, loc))
			}
		}
	}

	prevRetired := ""
	for i, entry := range reg.Retired {
		prefix := fmt.Sprintf("retired[%d]", i)
		if !reErrorCodeFormat.MatchString(entry.Code) {
			errs = append(errs, fmt.Sprintf("%s: invalid retired error code format %q", prefix, entry.Code))
		} else {
			if _, dup := retiredMap[entry.Code]; dup {
				errs = append(errs, fmt.Sprintf("%s: duplicate retired tombstone %s", prefix, entry.Code))
			} else {
				retiredMap[entry.Code] = entry
			}
			if prevRetired != "" && entry.Code < prevRetired {
				errs = append(errs, fmt.Sprintf("%s: retired codes must be sorted ascending (%s after %s)", prefix, entry.Code, prevRetired))
			}
			prevRetired = entry.Code
		}
		errs = append(errs, validateTableCell(entry.RetiredSince, prefix+".retiredSince", false)...)
		errs = append(errs, validateTableCell(entry.Replacement, prefix+".replacement", true)...)
		errs = append(errs, validateTableCell(entry.Reason, prefix+".reason", false)...)
	}

	for code := range activeMap {
		if _, reused := retiredMap[code]; reused {
			errs = append(errs, fmt.Sprintf("tombstone reuse violation: %s appears in both active and retired", code))
		}
	}
	return activeMap, retiredMap, errs
}

func formatRetiredReplacementCell(replacement string) string {
	clean := strings.TrimSpace(replacement)
	if clean == "" || clean == "-" {
		return "-"
	}
	if reErrorCodeFormat.MatchString(clean) {
		return "`" + clean + "`"
	}
	return clean
}

func renderErrorCodesMarkdown(reg errorCodesJSONRegistry) string {
	var b strings.Builder
	b.WriteString(errorCodesGeneratedBanner + "\n")
	b.WriteString("# Machine Error Codes Registry\n\n")
	b.WriteString("This document is the canonical registry of MangaAlpha machine-readable error codes across HTTP API responses (`error` / `code` JSON fields) and structured diagnostics (`diagnostics.Event.Code`).\n\n")
	b.WriteString("## Governance & Tombstone Rules\n\n")
	b.WriteString("1. **Single Source of Truth**: Edit `tests/contracts/error_codes/error_codes.json` and run `python3 scripts/sync-error-codes.py --write` to regenerate this document.\n")
	b.WriteString("2. **Format**: Every machine error code MUST be uppercase ASCII snake-case matching `^[A-Z][A-Z0-9_]{1,63}$`.\n")
	b.WriteString("3. **Uniqueness**: Each code may appear only once across the entire registry.\n")
	b.WriteString("4. **Tombstone Immutability (Never Reuse)**: When an error code is deprecated or removed from production source, move its row from **Active Error Codes** to **Retired Error Codes (Tombstones)** with the retirement reason and replacement code. Retired codes are permanently reserved and MUST NEVER be reused.\n")
	b.WriteString("5. **Automated Gate**: `internal/diagnostics/errorcodes_gate_test.go` (`TestErrorCodesRegistryGate`) enforces bidirectional alignment between production source code under `internal/` and `cmd/`, `tests/contracts/error_codes/error_codes.json`, and this rendered document.\n\n")
	b.WriteString("## Active Error Codes\n\n")
	b.WriteString("| Code | Layer | HTTP / Scope | Description |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	for _, entry := range reg.Active {
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", entry.Code, entry.Layer, entry.HTTPOrScope, entry.Description)
	}
	b.WriteString("\n## Retired Error Codes (Tombstones)\n\n")
	b.WriteString("Retired error codes are permanently sealed here and must never be re-introduced into active code.\n\n")
	b.WriteString("| Code | Retired Since | Replacement | Reason |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	for _, entry := range reg.Retired {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", entry.Code, entry.RetiredSince, formatRetiredReplacementCell(entry.Replacement), entry.Reason)
	}
	return b.String()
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

	// 1. Self-test the Markdown parser/validator against format errors, duplicates, and tombstone reuse.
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

	// 2. Self-test JSON single-source validator (decoupled messages map, reject flat uiZh/uiEn, sorting, tombstones).
	t.Run("JSONRegistryValidatorSelfTest", func(t *testing.T) {
		legacyFlat := []byte(`{"schemaVersion":"1.0","requiredLocales":["zh-CN","en"],"active":[{"code":"A_CODE","layer":"httpserver","httpOrScope":"400","description":"x","uiZh":"旧字段"}],"retired":[]}` + "\n")
		if _, err := decodeErrorCodesJSONStrict(legacyFlat); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("expected strict decoder to reject legacy flat uiZh field, got err=%v", err)
		}

		badReg := errorCodesJSONRegistry{
			SchemaVersion:   "2.0",
			RequiredLocales: []string{"zh-CN"},
			Active: []errorCodeActiveEntry{
				{
					Code:        "Z_CODE",
					Layer:       "httpserver",
					HTTPOrScope: "400",
					Description: "desc",
					Messages:    map[string]string{"zh-CN": "中文", "en": ""},
				},
				{
					Code:        "A_CODE",
					Layer:       "httpserver",
					HTTPOrScope: "400",
					Description: "desc",
					Messages:    map[string]string{"zh-CN": "中文", "en": "English", "zh-TW": "繁體中文"},
				},
			},
			Retired: []errorCodeRetiredEntry{
				{
					Code:         "A_CODE",
					RetiredSince: "v4.10.0",
					Replacement:  "Z_CODE",
					Reason:       "retired for test",
				},
			},
		}
		_, _, errs := validateErrorCodesJSONRegistry(badReg)
		joined := strings.Join(errs, "\n")
		for _, want := range []string{
			`schemaVersion = "2.0"`,
			`requiredLocales must include "en"`,
			`active codes must be sorted ascending`,
			`missing non-empty messages["en"]`,
			`tombstone reuse violation: A_CODE`,
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected JSON validator error %q, got:\n%s", want, joined)
			}
		}

		// Extensibility check: adding a 3rd locale (e.g. zh-TW) alongside zh-CN & en must pass cleanly.
		okReg := errorCodesJSONRegistry{
			SchemaVersion:   "1.0",
			RequiredLocales: []string{"zh-CN", "en"},
			Active: []errorCodeActiveEntry{
				{
					Code:        "SAMPLE_OK",
					Layer:       "httpserver",
					HTTPOrScope: "400",
					Description: "sample",
					Messages:    map[string]string{"zh-CN": "示例", "en": "Sample", "zh-TW": "範例"},
				},
			},
			Retired: []errorCodeRetiredEntry{
				{
					Code:         "OLD_SAMPLE",
					RetiredSince: "v4.10.0",
					Replacement:  "SAMPLE_OK",
					Reason:       "replaced",
				},
			},
		}
		if _, _, okErrs := validateErrorCodesJSONRegistry(okReg); len(okErrs) > 0 {
			t.Fatalf("expected decoupled 3-locale registry to pass, got: %v", okErrs)
		}
		rendered := renderErrorCodesMarkdown(okReg)
		if !strings.Contains(rendered, "| `OLD_SAMPLE` | v4.10.0 | `SAMPLE_OK` | replaced |") {
			t.Fatalf("rendered markdown missing retired tombstone row:\n%s", rendered)
		}
	})

	// 3. Parse and validate tests/contracts/error_codes/error_codes.json (single source of truth).
	repoRoot := filepath.Join("..", "..")
	jsonPath := filepath.Join(repoRoot, "tests", "contracts", "error_codes", "error_codes.json")
	rawJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("read %s: %v", jsonPath, err)
	}
	jsonReg, err := decodeErrorCodesJSONStrict(rawJSON)
	if err != nil {
		t.Fatalf("strict decode %s: %v", jsonPath, err)
	}
	jsonActive, jsonRetired, jsonErrs := validateErrorCodesJSONRegistry(jsonReg)
	if len(jsonErrs) > 0 {
		t.Fatalf("tests/contracts/error_codes/error_codes.json validation errors:\n  %s", strings.Join(jsonErrs, "\n  "))
	}

	// 4. Verify docs/ERRORCODES.md matches error_codes.json deterministic render byte-for-byte.
	docPath := filepath.Join(repoRoot, "docs", "ERRORCODES.md")
	rawDoc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	expectedDoc := renderErrorCodesMarkdown(jsonReg)
	if string(rawDoc) != expectedDoc {
		t.Fatalf("docs/ERRORCODES.md drifted from tests/contracts/error_codes/error_codes.json; run: python3 scripts/sync-error-codes.py --write")
	}

	doc, parseErrs := parseErrorCodesMarkdown(string(rawDoc))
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
		"REMOTE_MOUNT_DISABLED",
	} {
		if _, ok := jsonActive[mustExist]; !ok {
			t.Fatalf("error_codes.json missing required active error code %q", mustExist)
		}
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

	// 5. Enforce strict 1:1 bidirectional alignment between production Go AST (internal/ + cmd/) and error_codes.json.
	srcCodes := extractProductionErrorCodes(t, repoRoot, "internal", "cmd")

	var missingInJSON []string
	var reusedInSrc []string
	for code, locs := range srcCodes {
		if _, retired := jsonRetired[code]; retired {
			reusedInSrc = append(reusedInSrc, code+" ("+strings.Join(locs, ", ")+")")
		}
		if _, ok := jsonActive[code]; !ok {
			missingInJSON = append(missingInJSON, code+" ("+strings.Join(locs, ", ")+")")
		}
	}
	var staleInJSON []string
	for code := range jsonActive {
		if _, ok := srcCodes[code]; !ok {
			staleInJSON = append(staleInJSON, code)
		}
	}
	sort.Strings(missingInJSON)
	sort.Strings(reusedInSrc)
	sort.Strings(staleInJSON)

	if len(reusedInSrc) > 0 {
		t.Fatalf("production source reuses retired tombstone error codes:\n  %s", strings.Join(reusedInSrc, "\n  "))
	}
	if len(missingInJSON) > 0 {
		t.Fatalf("production source emits undocumented error codes not in tests/contracts/error_codes/error_codes.json:\n  %s", strings.Join(missingInJSON, "\n  "))
	}
	if len(staleInJSON) > 0 {
		t.Fatalf("tests/contracts/error_codes/error_codes.json lists active error codes no longer emitted in source (move to retired tombstones):\n  %s", strings.Join(staleInJSON, "\n  "))
	}

	t.Logf("error_codes.json + docs/ERRORCODES.md gate passed: active=%d retired=%d sourceMatched=%d locales=%v",
		len(jsonActive), len(jsonRetired), len(srcCodes), jsonReg.RequiredLocales)
}
