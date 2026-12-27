package testsqlplan

// INVARIANT(§2.8, §2.9)

import (
	"fmt"
	"slices"
	"strings"
)

// PlanRow represents a single row returned by SQLite's EXPLAIN QUERY PLAN.
type PlanRow struct {
	ID      int
	Parent  int
	NotUsed int
	Detail  string
}

// PlanNode is a tree node reconstructed from EXPLAIN QUERY PLAN (id, parent, detail) rows.
type PlanNode struct {
	ID       int
	Parent   int
	NotUsed  int
	Detail   string
	Children []*PlanNode
}

// AllowFullScanPredicate explicitly documents and permits a single-pass batch
// UPDATE/DELETE full scan under Rule R3 (never exempts R1 or R2).
type AllowFullScanPredicate struct {
	Table       string
	SQLContains string
	Match       func(sql string, table string) bool
	Reason      string
}

// Config controls which tables are treated as large tables and how plan rules are evaluated.
type Config struct {
	// LargeTables lists high-cardinality base tables protected by R1, R2, and R3.
	LargeTables []string
	// FTSTables optionally lists FTS5 virtual tables whose UNINDEXED columns must
	// never be scanned via empty VIRTUAL TABLE INDEX constraints under WHERE/JOIN.
	FTSTables []string
	// AllowFullScanPredicates permits explicitly vetted single-pass batch UPDATE/DELETE
	// scans under R3 (e.g., temporary-table batch deletes on tables without a secondary index).
	AllowFullScanPredicates []AllowFullScanPredicate
	// DSNContains restricts a registered global session to connections whose DSN
	// contains this substring (normalized with forward slashes). Empty matches all DSNs.
	DSNContains string
	// DSNFilter optionally provides custom DSN matching for a registered global session.
	DSNFilter func(dsn string) bool
}

// RuleViolation describes a single query plan violation detected by Analyze.
type RuleViolation struct {
	Rule     string
	Table    string
	Alias    string
	Detail   string
	Reason   string
	SQL      string
	PlanTree string
	CallSite string
	DSN      string
}

func (v RuleViolation) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] table=%s", v.Rule, v.Table)
	if v.Alias != "" && !strings.EqualFold(v.Alias, v.Table) {
		fmt.Fprintf(&b, " (alias=%s)", v.Alias)
	}
	if v.CallSite != "" {
		fmt.Fprintf(&b, " at %s", v.CallSite)
	}
	fmt.Fprintf(&b, ": %s\n  detail: %s\n  sql: %s", v.Reason, v.Detail, normalizeSQLWhitespace(v.SQL))
	if v.PlanTree != "" {
		fmt.Fprintf(&b, "\n  plan:\n%s", indentLines(v.PlanTree, "    "))
	}
	return b.String()
}

// ParsePlanTree reconstructs the parent/child tree from EXPLAIN QUERY PLAN rows.
func ParsePlanTree(rows []PlanRow) []*PlanNode {
	if len(rows) == 0 {
		return nil
	}
	byID := make(map[int]*PlanNode, len(rows))
	nodes := make([]*PlanNode, len(rows))
	for i, r := range rows {
		n := &PlanNode{
			ID:      r.ID,
			Parent:  r.Parent,
			NotUsed: r.NotUsed,
			Detail:  r.Detail,
		}
		nodes[i] = n
		byID[r.ID] = n
	}
	var roots []*PlanNode
	for _, n := range nodes {
		if n.Parent == 0 {
			roots = append(roots, n)
			continue
		}
		if p, ok := byID[n.Parent]; ok && p != n {
			p.Children = append(p.Children, n)
		} else {
			roots = append(roots, n)
		}
	}
	return roots
}

// FormatPlanTree renders an EXPLAIN QUERY PLAN tree with ASCII tree indentation.
func FormatPlanTree(roots []*PlanNode) string {
	if len(roots) == 0 {
		return ""
	}
	var b strings.Builder
	var walk func(nodes []*PlanNode, depth int)
	walk = func(nodes []*PlanNode, depth int) {
		for _, n := range nodes {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			for i := 0; i < depth; i++ {
				b.WriteString("  ")
			}
			if depth > 0 {
				b.WriteString("|- ")
			}
			fmt.Fprintf(&b, "(%d/%d) %s", n.ID, n.Parent, n.Detail)
			if len(n.Children) > 0 {
				walk(n.Children, depth+1)
			}
		}
	}
	walk(roots, 0)
	return b.String()
}

// Analyze inspects an EXPLAIN QUERY PLAN tree against the three structural rules
// (R1 correlated subquery scan, R2 inner join-loop bare scan, R3 filtered UPDATE/DELETE
// bare scan, including SQLite transient USING AUTOMATIC index full table scans) plus
// optional FTS5 UNINDEXED virtual-table scan detection.
// These rules work strictly without sqlite_stat1 statistics. INVARIANT(§2.8, §2.9)
func Analyze(query string, rows []PlanRow, cfg Config) []RuleViolation {
	if len(rows) == 0 || (len(cfg.LargeTables) == 0 && len(cfg.FTSTables) == 0) {
		return nil
	}
	largeSet := make(map[string]struct{}, len(cfg.LargeTables))
	for _, tbl := range cfg.LargeTables {
		if norm := strings.ToLower(strings.TrimSpace(tbl)); norm != "" {
			largeSet[norm] = struct{}{}
		}
	}
	ftsSet := make(map[string]struct{}, len(cfg.FTSTables))
	for _, tbl := range cfg.FTSTables {
		if norm := strings.ToLower(strings.TrimSpace(tbl)); norm != "" {
			ftsSet[norm] = struct{}{}
		}
	}

	roots := ParsePlanTree(rows)
	planTree := FormatPlanTree(roots)
	info := inspectSQLStructure(query)
	materializedCTEs := collectMaterializedCTEs(roots, info.cteNames)

	var violations []RuleViolation
	seen := make(map[string]struct{})
	addViolation := func(rule, table, alias, detail, reason string) {
		key := fmt.Sprintf("%s|%s|%s|%s", rule, table, alias, detail)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		violations = append(violations, RuleViolation{
			Rule:     rule,
			Table:    table,
			Alias:    alias,
			Detail:   detail,
			Reason:   reason,
			SQL:      query,
			PlanTree: planTree,
		})
	}

	resolveLargeTable := func(scan scanInfo, scope string) (string, bool) {
		for _, cand := range info.resolveCandidates(scan.table, scan.alias, scope, materializedCTEs) {
			if _, ok := largeSet[cand]; ok {
				return cand, true
			}
		}
		return "", false
	}

	resolveFTSTable := func(scan scanInfo, scope string) (string, bool) {
		if len(ftsSet) == 0 {
			return "", false
		}
		for _, cand := range info.resolveCandidates(scan.table, scan.alias, scope, materializedCTEs) {
			if _, ok := ftsSet[cand]; ok {
				return cand, true
			}
		}
		return "", false
	}

	isR3Allowed := func(table string) bool {
		normSQL := strings.ToLower(normalizeSQLWhitespace(query))
		for _, allow := range cfg.AllowFullScanPredicates {
			if allow.Table != "" && !strings.EqualFold(allow.Table, table) {
				continue
			}
			if allow.SQLContains != "" && !strings.Contains(normSQL, strings.ToLower(normalizeSQLWhitespace(allow.SQLContains))) {
				continue
			}
			if allow.Match != nil && !allow.Match(query, table) {
				continue
			}
			if allow.Table == "" && allow.SQLContains == "" && allow.Match == nil {
				continue
			}
			return true
		}
		return false
	}

	scanAction := func(scan scanInfo) string {
		if scan.automaticIndex {
			return "builds transient USING AUTOMATIC index (full table scan)"
		}
		return "performs bare unindexed SCAN"
	}

	checkChildren := func(children []*PlanNode, inCorrelated bool, scope string) {
		totalJoinSteps := countJoinSteps(children)
		// Track direct-child join loop order: only SCAN (non-constant, non-subquery)
		// and SEARCH siblings participate in the nested-loop join sequence.
		joinIdx := 0
		for _, child := range children {
			scan, isScan, isJoinStep := parsePlanStep(child.Detail)
			if isJoinStep {
				if joinIdx >= 1 && isScan && scan.bareUnindexed {
					if tbl, ok := resolveLargeTable(scan, scope); ok {
						addViolation(
							"R2",
							tbl,
							scan.displayAlias(),
							child.Detail,
							fmt.Sprintf("inner join loop #%d %s on large table %q", joinIdx+1, scanAction(scan), tbl),
						)
					}
				}
				joinIdx++
			}
			if isScan && scan.bareUnindexed {
				if inCorrelated {
					if tbl, ok := resolveLargeTable(scan, scope); ok {
						addViolation(
							"R1",
							tbl,
							scan.displayAlias(),
							child.Detail,
							fmt.Sprintf("correlated subquery %s on large table %q", scanAction(scan), tbl),
						)
					}
				}
				if info.isFilteredWrite() {
					if tbl, ok := resolveLargeTable(scan, scope); ok && !isR3Allowed(tbl) {
						addViolation(
							"R3",
							tbl,
							scan.displayAlias(),
							child.Detail,
							fmt.Sprintf("filtered %s %s on large table %q", info.verb, scanAction(scan), tbl),
						)
					}
				}
			}
			if isScan && scan.emptyVirtualTableIndex {
				if tbl, ok := resolveFTSTable(scan, scope); ok && shouldFlagFTSUnindexed(info.hasAnyWhere, inCorrelated, totalJoinSteps) {
					addViolation(
						"FTS_UNINDEXED",
						tbl,
						scan.displayAlias(),
						child.Detail,
						fmt.Sprintf("FTS5 virtual table %q scanned with empty VIRTUAL TABLE INDEX constraint (UNINDEXED column filter)", tbl),
					)
				}
			}
		}
	}

	var walk func(children []*PlanNode, inCorrelated bool, scope string)
	walk = func(children []*PlanNode, inCorrelated bool, scope string) {
		checkChildren(children, inCorrelated, scope)
		for _, child := range children {
			nextCorr := inCorrelated || isCorrelatedSubqueryDetail(child.Detail)
			nextScope := scope
			if cteName, ok := extractMaterializedCTEName(child.Detail); ok {
				if _, isCTE := info.cteNames[cteName]; isCTE {
					nextScope = cteName
				}
			}
			if len(child.Children) > 0 {
				walk(child.Children, nextCorr, nextScope)
			}
		}
	}

	walk(roots, false, "")
	return violations
}

func countJoinSteps(children []*PlanNode) int {
	total := 0
	for _, child := range children {
		if _, _, isJoinStep := parsePlanStep(child.Detail); isJoinStep {
			total++
		}
	}
	return total
}

func shouldFlagFTSUnindexed(hasAnyWhere, inCorrelated bool, totalJoinSteps int) bool {
	return hasAnyWhere || inCorrelated || totalJoinSteps > 1
}

func collectMaterializedCTEs(roots []*PlanNode, cteNames map[string]struct{}) map[string]struct{} {
	if len(roots) == 0 || len(cteNames) == 0 {
		return nil
	}
	mat := make(map[string]struct{})
	var walk func(nodes []*PlanNode)
	walk = func(nodes []*PlanNode) {
		for _, n := range nodes {
			if cteName, ok := extractMaterializedCTEName(n.Detail); ok {
				if _, isCTE := cteNames[cteName]; isCTE {
					mat[cteName] = struct{}{}
				}
			}
			if len(n.Children) > 0 {
				walk(n.Children)
			}
		}
	}
	walk(roots)
	return mat
}

func isCorrelatedSubqueryDetail(detail string) bool {
	up := strings.ToUpper(strings.TrimSpace(detail))
	return strings.Contains(up, "CORRELATED SCALAR SUBQUERY") ||
		strings.Contains(up, "CORRELATED LIST SUBQUERY")
}

func extractMaterializedCTEName(detail string) (string, bool) {
	trimmed := strings.TrimSpace(detail)
	up := strings.ToUpper(trimmed)
	for _, prefix := range []string{"MATERIALIZE ", "CO-ROUTINE "} {
		if strings.HasPrefix(up, prefix) {
			rest := strings.TrimSpace(trimmed[len(prefix):])
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return strings.ToLower(unquoteIdent(fields[0])), true
			}
		}
	}
	return "", false
}

type scanInfo struct {
	table                  string
	alias                  string
	bareUnindexed          bool
	automaticIndex         bool
	emptyVirtualTableIndex bool
}

func (s scanInfo) displayAlias() string {
	if s.alias != "" {
		return s.alias
	}
	return s.table
}

// parsePlanStep classifies a single EXPLAIN QUERY PLAN detail string.
// Returns (scanInfo, isScan, isJoinLoopStep).
func parsePlanStep(detail string) (scanInfo, bool, bool) {
	trimmed := strings.TrimSpace(detail)
	up := strings.ToUpper(trimmed)

	if strings.HasPrefix(up, "SEARCH ") {
		// SQLite emits "SEARCH ... USING AUTOMATIC [PARTIAL ]COVERING INDEX" when no
		// persistent index covers the join/filter key, forcing a full-table scan at
		// runtime to construct a transient B-tree. Treat it identically to bare SCAN
		// so R1/R2/R3 catch unindexed large-table joins and subqueries.
		if strings.Contains(up, " USING AUTOMATIC ") {
			rest := strings.TrimSpace(trimmed[len("SEARCH "):])
			upRest := strings.ToUpper(rest)
			if strings.HasPrefix(upRest, "CONSTANT ROW") ||
				strings.HasPrefix(upRest, "SUBQUERY ") ||
				strings.Contains(upRest, " CONSTANT ROW") {
				return scanInfo{}, false, true
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				return scanInfo{}, false, true
			}
			info := scanInfo{
				table:          strings.ToLower(unquoteIdent(fields[0])),
				bareUnindexed:  true,
				automaticIndex: true,
			}
			if len(fields) >= 3 && strings.EqualFold(fields[1], "AS") {
				info.alias = strings.ToLower(unquoteIdent(fields[2]))
			}
			return info, true, true
		}
		return scanInfo{}, false, true
	}
	if !strings.HasPrefix(up, "SCAN ") {
		return scanInfo{}, false, false
	}

	rest := strings.TrimSpace(trimmed[len("SCAN "):])
	upRest := strings.ToUpper(rest)
	if strings.HasPrefix(upRest, "CONSTANT ROW") ||
		strings.HasPrefix(upRest, "SUBQUERY ") ||
		strings.Contains(upRest, " CONSTANT ROW") {
		return scanInfo{}, false, false
	}

	// Extract target identifier (handling optional "table AS alias").
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return scanInfo{}, false, false
	}
	info := scanInfo{
		table: strings.ToLower(unquoteIdent(fields[0])),
	}
	if len(fields) >= 3 && strings.EqualFold(fields[1], "AS") {
		info.alias = strings.ToLower(unquoteIdent(fields[2]))
	}

	// Check VIRTUAL TABLE INDEX <n>:<constraint> (e.g., FTS5 MATCH or rowid seek vs full scan).
	if idx := strings.Index(upRest, "VIRTUAL TABLE INDEX "); idx >= 0 {
		spec := strings.TrimSpace(rest[idx+len("VIRTUAL TABLE INDEX "):])
		if sp := strings.IndexByte(spec, ' '); sp >= 0 {
			spec = spec[:sp]
		}
		// FTS5 emits "0:M1", "0:eq", "0:ge,le", etc. for indexed seeks, and "0:"
		// (empty constraint after colon) for a full virtual-table scan.
		if colon := strings.IndexByte(spec, ':'); colon >= 0 {
			if strings.TrimSpace(spec[colon+1:]) == "" {
				info.emptyVirtualTableIndex = true
				info.bareUnindexed = true
			}
		}
		return info, true, true
	}

	// For regular B-tree tables, SQLite emits SEARCH for any indexed seek and SCAN
	// for a full table scan or full index scan (even USING COVERING INDEX visits all
	// rows when no seek key is present, degrading to O(N*M) inside correlated
	// subqueries or inner join loops). INVARIANT(§2.8, §2.9)
	info.bareUnindexed = true
	return info, true, true
}

// ShouldExplainSQL reports whether a single SQL statement should be analyzed via
// EXPLAIN QUERY PLAN (SELECT, WITH, UPDATE, DELETE, INSERT ... SELECT, REPLACE ... SELECT).
func ShouldExplainSQL(query string) bool {
	tokens := tokenizeSQL(query)
	if len(tokens) == 0 {
		return false
	}
	first := tokens[0].upper
	switch first {
	case "PRAGMA", "BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE",
		"CREATE", "DROP", "ALTER", "ANALYZE", "VACUUM", "ATTACH", "DETACH",
		"EXPLAIN", "REINDEX":
		return false
	case "SELECT", "UPDATE", "DELETE":
		return true
	case "WITH":
		verb := findMainVerbAfterWith(tokens)
		switch verb {
		case "SELECT", "UPDATE", "DELETE":
			return true
		case "INSERT", "REPLACE":
			return hasSelectClause(tokens)
		default:
			return false
		}
	case "INSERT", "REPLACE":
		return hasSelectClause(tokens)
	default:
		return false
	}
}

// SplitSQLStatements splits a potentially multi-statement SQL string into individual
// top-level statements while respecting quotes, comments, and BEGIN ... END blocks.
func SplitSQLStatements(query string) []string {
	var out []string
	n := len(query)
	start := 0
	inSingle := false
	inDouble := false
	inBacktick := false
	inBracket := false
	inLineComment := false
	inBlockComment := false
	sawTrigger := false
	beginDepth := 0
	caseDepth := 0

	var wordBuf strings.Builder
	flushWord := func() {
		if wordBuf.Len() == 0 {
			return
		}
		w := strings.ToUpper(wordBuf.String())
		wordBuf.Reset()
		switch w {
		case "TRIGGER":
			if beginDepth == 0 {
				sawTrigger = true
			}
		case "BEGIN":
			// Only track BEGIN ... END inside CREATE TRIGGER (avoid counting plain BEGIN TRANSACTION).
			if sawTrigger {
				beginDepth++
			}
		case "CASE":
			if beginDepth > 0 {
				caseDepth++
			}
		case "END":
			if caseDepth > 0 {
				caseDepth--
			} else if beginDepth > 0 {
				beginDepth--
			}
		}
	}

	for i := 0; i < n; i++ {
		ch := query[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < n && query[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < n && query[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				if i+1 < n && query[i+1] == '"' {
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		if inBracket {
			if ch == ']' {
				inBracket = false
			}
			continue
		}

		if ch == '-' && i+1 < n && query[i+1] == '-' {
			flushWord()
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < n && query[i+1] == '*' {
			flushWord()
			inBlockComment = true
			i++
			continue
		}
		if ch == '\'' {
			flushWord()
			inSingle = true
			continue
		}
		if ch == '"' {
			flushWord()
			inDouble = true
			continue
		}
		if ch == '`' {
			flushWord()
			inBacktick = true
			continue
		}
		if ch == '[' {
			flushWord()
			inBracket = true
			continue
		}

		if isSQLIdentChar(ch) {
			wordBuf.WriteByte(ch)
			continue
		}
		flushWord()

		if ch == ';' && beginDepth == 0 {
			if stmt := strings.TrimSpace(query[start:i]); stmt != "" {
				out = append(out, stmt)
			}
			start = i + 1
			sawTrigger = false
			caseDepth = 0
		}
	}
	if stmt := strings.TrimSpace(query[start:]); stmt != "" {
		out = append(out, stmt)
	}
	return out
}

type sqlTokenKind int

const (
	tokWord sqlTokenKind = iota
	tokIdent
	tokPunct
)

type sqlToken struct {
	kind  sqlTokenKind
	raw   string
	upper string
	lower string
}

func tokenizeSQL(sql string) []sqlToken {
	var tokens []sqlToken
	n := len(sql)
	for i := 0; i < n; {
		ch := sql[i]
		// Whitespace
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\f' || ch == '\v' {
			i++
			continue
		}
		// Line comment --
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment /* ... */
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i < n {
				if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					i += 2
					break
				}
				i++
			}
			continue
		}
		// Single-quoted string literal (skip content so keywords inside strings never confuse analysis)
		if ch == '\'' {
			i++
			for i < n {
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokPunct, raw: "''"})
			continue
		}
		// Quoted identifiers: "...", `...`, [...]
		if ch == '"' || ch == '`' || ch == '[' {
			closeCh := ch
			if ch == '[' {
				closeCh = ']'
			}
			i++
			start := i
			for i < n {
				if sql[i] == closeCh {
					if closeCh == '"' && i+1 < n && sql[i+1] == '"' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			val := sql[start:i]
			if i < n && sql[i] == closeCh {
				i++
			}
			if closeCh == '"' {
				val = strings.ReplaceAll(val, `""`, `"`)
			}
			tokens = append(tokens, sqlToken{
				kind:  tokIdent,
				raw:   val,
				upper: strings.ToUpper(val),
				lower: strings.ToLower(val),
			})
			continue
		}
		// Unquoted identifier or keyword
		if isSQLIdentStart(ch) {
			start := i
			i++
			for i < n && isSQLIdentChar(sql[i]) {
				i++
			}
			val := sql[start:i]
			tokens = append(tokens, sqlToken{
				kind:  tokWord,
				raw:   val,
				upper: strings.ToUpper(val),
				lower: strings.ToLower(val),
			})
			continue
		}
		// Punctuation we care about
		if ch == '(' || ch == ')' || ch == ',' || ch == '.' || ch == ';' {
			s := string(ch)
			tokens = append(tokens, sqlToken{kind: tokPunct, raw: s, upper: s, lower: s})
		}
		i++
	}
	return tokens
}

func isSQLIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch >= 0x80
}

func isSQLIdentChar(ch byte) bool {
	return isSQLIdentStart(ch) || (ch >= '0' && ch <= '9') || ch == '$'
}

func findMainVerbAfterWith(tokens []sqlToken) string {
	if len(tokens) == 0 || tokens[0].upper != "WITH" {
		if len(tokens) == 0 {
			return ""
		}
		return tokens[0].upper
	}
	depth := 0
	for i := 1; i < len(tokens); i++ {
		t := tokens[i]
		if t.raw == "(" {
			depth++
			continue
		}
		if t.raw == ")" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && t.kind == tokWord {
			switch t.upper {
			case "SELECT", "UPDATE", "DELETE", "INSERT", "REPLACE":
				return t.upper
			}
		}
	}
	return ""
}

func hasSelectClause(tokens []sqlToken) bool {
	for _, t := range tokens {
		if t.kind == tokWord && t.upper == "SELECT" {
			return true
		}
	}
	return false
}

type sqlStructureInfo struct {
	verb         string
	hasWhere     bool
	hasAnyWhere  bool
	cteNames     map[string]struct{}
	cteOrder     []string
	cteAliases   map[string]map[string][]string // cteName -> alias -> []tableName
	outerAliases map[string][]string            // alias -> []tableName (outside CTE definitions)
	allAliases   map[string][]string            // alias -> []tableName (anywhere in query)
}

func (s *sqlStructureInfo) isFilteredWrite() bool {
	return (s.verb == "UPDATE" || s.verb == "DELETE") && s.hasWhere
}

func (s *sqlStructureInfo) resolveCandidates(planTable, planAlias, scope string, materializedCTEs map[string]struct{}) []string {
	var out []string
	appendUniq := func(v string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" {
			return
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	// If EXPLAIN explicitly said "table AS alias", planTable is already the real table name.
	if planAlias != "" {
		appendUniq(planTable)
		return out
	}

	key := strings.ToLower(strings.TrimSpace(planTable))
	if key == "" {
		return nil
	}
	// Inside a MATERIALIZE / CO-ROUTINE <cte> scope, search that CTE and any
	// non-materialized (inlined) CTEs transitively referenced from it, keeping
	// unrelated materialized CTEs isolated.
	if scope != "" {
		visited := map[string]struct{}{scope: {}}
		queue := []string{scope}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			scopeMap := s.cteAliases[cur]
			for _, t := range scopeMap[key] {
				appendUniq(t)
			}
			for _, targets := range scopeMap {
				for _, target := range targets {
					if _, isCTE := s.cteNames[target]; !isCTE {
						continue
					}
					if _, isMat := materializedCTEs[target]; isMat {
						continue
					}
					if _, seen := visited[target]; seen {
						continue
					}
					visited[target] = struct{}{}
					queue = append(queue, target)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
		if _, isCTE := s.cteNames[key]; !isCTE {
			appendUniq(key)
		}
		return out
	}

	// Outside materialized CTE scopes (scope == ""), combine outer-query alias
	// bindings with aliases from non-materialized (inlined/flattened) CTEs so an
	// outer small-table alias cannot shadow a large table inside an inlined CTE,
	// while materialized CTEs (MATERIALIZE / CO-ROUTINE) remain strictly isolated.
	for _, t := range s.outerAliases[key] {
		appendUniq(t)
	}
	for _, cteName := range s.cteOrder {
		if _, isMat := materializedCTEs[cteName]; isMat {
			continue
		}
		if bodyMap, ok := s.cteAliases[cteName]; ok {
			for _, t := range bodyMap[key] {
				appendUniq(t)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	// Include the literal token itself if it is not a CTE name.
	if _, isCTE := s.cteNames[key]; !isCTE {
		appendUniq(key)
	}
	return out
}

func inspectSQLStructure(query string) *sqlStructureInfo {
	tokens := tokenizeSQL(query)
	info := &sqlStructureInfo{
		cteNames:     make(map[string]struct{}),
		cteAliases:   make(map[string]map[string][]string),
		outerAliases: make(map[string][]string),
		allAliases:   make(map[string][]string),
	}
	if len(tokens) == 0 {
		return info
	}
	for _, t := range tokens {
		if t.kind == tokWord && t.upper == "WHERE" {
			info.hasAnyWhere = true
			break
		}
	}

	mainStart := 0
	if tokens[0].upper == "WITH" {
		i := 1
		if i < len(tokens) && tokens[i].kind == tokWord && tokens[i].upper == "RECURSIVE" {
			i++
		}
		for i < len(tokens) {
			if tokens[i].kind != tokWord && tokens[i].kind != tokIdent {
				break
			}
			cteName := tokens[i].lower
			if _, exists := info.cteNames[cteName]; !exists {
				info.cteOrder = append(info.cteOrder, cteName)
			}
			info.cteNames[cteName] = struct{}{}
			i++
			// Optional column list: cte(col1, col2)
			if i < len(tokens) && tokens[i].raw == "(" {
				i = skipBalancedParens(tokens, i)
			}
			if i < len(tokens) && tokens[i].kind == tokWord && tokens[i].upper == "AS" {
				i++
			}
			if i < len(tokens) && tokens[i].kind == tokWord && tokens[i].upper == "NOT" {
				i++
			}
			if i < len(tokens) && tokens[i].kind == tokWord && tokens[i].upper == "MATERIALIZED" {
				i++
			}
			if i < len(tokens) && tokens[i].raw == "(" {
				bodyStart := i + 1
				nextIdx := skipBalancedParens(tokens, i)
				bodyEnd := nextIdx - 1
				if bodyEnd >= bodyStart && bodyEnd <= len(tokens) {
					bodyAliases := make(map[string][]string)
					extractAliasesFromTokens(tokens[bodyStart:bodyEnd], bodyAliases)
					info.cteAliases[cteName] = bodyAliases
					mergeAliasMap(info.allAliases, bodyAliases)
				}
				i = nextIdx
			}
			if i < len(tokens) && tokens[i].raw == "," {
				i++
				continue
			}
			break
		}
		mainStart = i
	}

	mainTokens := tokens[mainStart:]
	if len(mainTokens) > 0 && mainTokens[0].kind == tokWord {
		info.verb = mainTokens[0].upper
	}
	// Check whether the main statement has a top-level WHERE clause.
	depth := 0
	for _, t := range mainTokens {
		if t.raw == "(" {
			depth++
			continue
		}
		if t.raw == ")" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && t.kind == tokWord && t.upper == "WHERE" {
			info.hasWhere = true
			break
		}
	}

	extractAliasesFromTokens(mainTokens, info.outerAliases)
	mergeAliasMap(info.allAliases, info.outerAliases)
	return info
}

func skipBalancedParens(tokens []sqlToken, openIdx int) int {
	if openIdx >= len(tokens) || tokens[openIdx].raw != "(" {
		return openIdx
	}
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].raw == "(" {
			depth++
		} else if tokens[i].raw == ")" {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(tokens)
}

func mergeAliasMap(dst, src map[string][]string) {
	for k, vals := range src {
		for _, v := range vals {
			if !slices.Contains(dst[k], v) {
				dst[k] = append(dst[k], v)
			}
		}
	}
}

func addAliasBinding(m map[string][]string, alias, table string) {
	if alias == "" || table == "" {
		return
	}
	if !slices.Contains(m[alias], table) {
		m[alias] = append(m[alias], table)
	}
}

var nonAliasKeywords = map[string]bool{
	"WHERE": true, "ON": true, "USING": true, "JOIN": true,
	"INNER": true, "LEFT": true, "RIGHT": true, "FULL": true,
	"OUTER": true, "CROSS": true, "NATURAL": true, "SET": true,
	"GROUP": true, "ORDER": true, "HAVING": true, "LIMIT": true,
	"OFFSET": true, "UNION": true, "INTERSECT": true, "EXCEPT": true,
	"VALUES": true, "SELECT": true, "FROM": true, "INTO": true,
	"INDEXED": true, "NOT": true, "WINDOW": true, "RETURNING": true,
	"WHEN": true, "THEN": true, "ELSE": true, "END": true,
	"AND": true, "OR": true, "CASE": true, "FOR": true, "WITH": true,
	"BY": true, "ASC": true, "DESC": true, "CONFLICT": true, "DO": true,
	"NOTHING": true, "UPDATE": true, "DELETE": true, "INSERT": true,
}

func isTableNameToken(t sqlToken) bool {
	if t.kind == tokIdent {
		return true
	}
	return t.kind == tokWord && !nonAliasKeywords[t.upper]
}

// extractAliasesFromTokens scans FROM, JOIN, comma-separated FROM items, UPDATE,
// and DELETE FROM clauses (including inside subqueries) to map table aliases -> table names.
func extractAliasesFromTokens(tokens []sqlToken, out map[string][]string) {
	parseTableRef := func(i int) int {
		if i >= len(tokens) {
			return i
		}
		// Subquery: FROM (SELECT ...) [AS] sub — return i so outer loop processes '(' and tracks depth.
		if tokens[i].raw == "(" {
			return i
		}
		if !isTableNameToken(tokens[i]) {
			return i
		}
		table := tokens[i].lower
		i++
		// Optional schema.table qualification: main.bgm_subjects
		if i+1 < len(tokens) && tokens[i].raw == "." && isTableNameToken(tokens[i+1]) {
			table = tokens[i+1].lower
			i += 2
		}
		// Table-valued function call like json_each(...): skip its arguments before alias.
		if i < len(tokens) && tokens[i].raw == "(" {
			i = skipBalancedParens(tokens, i)
		}
		addAliasBinding(out, table, table)
		// Optional [AS] alias
		if i < len(tokens) && tokens[i].kind == tokWord && tokens[i].upper == "AS" {
			i++
			if i < len(tokens) && (tokens[i].kind == tokIdent || tokens[i].kind == tokWord) {
				addAliasBinding(out, tokens[i].lower, table)
				i++
			}
		} else if i < len(tokens) && isTableNameToken(tokens[i]) {
			addAliasBinding(out, tokens[i].lower, table)
			i++
		}
		return i
	}

	inFromAtDepth := make(map[int]bool)
	depth := 0
	for i := 0; i < len(tokens); {
		t := tokens[i]
		if t.raw == "(" {
			depth++
			i++
			continue
		}
		if t.raw == ")" {
			delete(inFromAtDepth, depth)
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if t.kind == tokWord {
			switch t.upper {
			case "FROM":
				inFromAtDepth[depth] = true
				i = parseTableRef(i + 1)
				continue
			case "JOIN":
				i = parseTableRef(i + 1)
				continue
			case "UPDATE":
				j := i + 1
				// Skip optional "OR ROLLBACK|ABORT|REPLACE|FAIL|IGNORE"
				if j+1 < len(tokens) && tokens[j].kind == tokWord && tokens[j].upper == "OR" {
					j += 2
				}
				i = parseTableRef(j)
				continue
			case "WHERE", "GROUP", "ORDER", "HAVING", "LIMIT", "SET", "UNION", "INTERSECT", "EXCEPT", "RETURNING", "WINDOW":
				delete(inFromAtDepth, depth)
			}
		}
		if t.raw == "," && inFromAtDepth[depth] {
			i = parseTableRef(i + 1)
			continue
		}
		i++
	}
}

func unquoteIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '`' && s[len(s)-1] == '`') ||
			(s[0] == '[' && s[len(s)-1] == ']') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func normalizeSQLWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func indentLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}
