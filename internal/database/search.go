package database

import (
	"strings"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

// searchExpr represents a parsed Komga / Koharia search expression.
type searchExpr interface {
	isSearchExpr()
}

type searchOr struct {
	items []searchExpr
}

func (searchOr) isSearchExpr() {}

type searchAnd struct {
	items []searchExpr
}

func (searchAnd) isSearchExpr() {}

type searchNot struct {
	inner searchExpr
}

func (searchNot) isSearchExpr() {}

type searchTerm struct {
	field string // lowercase field prefix or "" for general full-text
	value string
}

func (searchTerm) isSearchExpr() {}

type searchToken struct {
	kind  string // "WORD", "LPAREN", "RPAREN", "AND", "OR", "NOT", "FIELD"
	value string
}

var knownSearchFields = map[string]bool{
	"title": true, "tag": true, "series_tag": true, "book_tag": true,
	"author": true, "writer": true, "penciller": true, "inker": true,
	"colorist": true, "letterer": true, "cover": true, "editor": true,
	"translator": true, "artist": true, "illustrator": true, "conceptor": true,
	"narrator": true, "contributor": true, "publisher": true, "genre": true,
	"language": true, "status": true,
}

func tokenizeSearch(input string) []searchToken {
	var tokens []searchToken
	runes := []rune(strings.TrimSpace(input))
	n := len(runes)
	for i := 0; i < n; {
		r := runes[i]
		if unicode.IsSpace(r) {
			i++
			continue
		}
		if r == '(' {
			tokens = append(tokens, searchToken{kind: "LPAREN", value: "("})
			i++
			continue
		}
		if r == ')' {
			tokens = append(tokens, searchToken{kind: "RPAREN", value: ")"})
			i++
			continue
		}
		if r == '"' {
			i++
			start := i
			for i < n && runes[i] != '"' {
				i++
			}
			val := strings.TrimSpace(string(runes[start:i]))
			if i < n && runes[i] == '"' {
				i++
			}
			if val != "" {
				tokens = append(tokens, searchToken{kind: "WORD", value: val})
			}
			continue
		}
		start := i
		for i < n && !unicode.IsSpace(runes[i]) && runes[i] != '(' && runes[i] != ')' && runes[i] != '"' {
			i++
		}
		word := string(runes[start:i])
		if colon := strings.IndexByte(word, ':'); colon > 0 {
			prefix := strings.ToLower(word[:colon])
			if knownSearchFields[prefix] {
				rest := word[colon+1:]
				tokens = append(tokens, searchToken{kind: "FIELD", value: prefix})
				if rest != "" {
					tokens = append(tokens, searchToken{kind: "WORD", value: rest})
				}
				continue
			}
		}
		switch word {
		case "OR":
			tokens = append(tokens, searchToken{kind: "OR", value: "OR"})
		case "AND":
			tokens = append(tokens, searchToken{kind: "AND", value: "AND"})
		case "NOT":
			tokens = append(tokens, searchToken{kind: "NOT", value: "NOT"})
		default:
			if strings.HasPrefix(word, "-") && len(word) > 1 {
				tokens = append(tokens, searchToken{kind: "NOT", value: "NOT"})
				tokens = append(tokens, searchToken{kind: "WORD", value: word[1:]})
			} else {
				tokens = append(tokens, searchToken{kind: "WORD", value: word})
			}
		}
	}
	return tokens
}

type searchParser struct {
	tokens []searchToken
	pos    int
}

func parseSearchQuery(raw string) searchExpr {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	tokens := tokenizeSearch(raw)
	if len(tokens) == 0 {
		return searchTerm{value: raw}
	}
	p := &searchParser{tokens: tokens}
	expr := p.parseOr("")
	if expr == nil {
		return searchTerm{value: raw}
	}
	return expr
}

func (p *searchParser) peek() (searchToken, bool) {
	if p.pos >= len(p.tokens) {
		return searchToken{}, false
	}
	return p.tokens[p.pos], true
}

func (p *searchParser) next() (searchToken, bool) {
	tok, ok := p.peek()
	if ok {
		p.pos++
	}
	return tok, ok
}

func (p *searchParser) parseOr(defaultField string) searchExpr {
	left := p.parseAnd(defaultField)
	if left == nil {
		return nil
	}
	items := []searchExpr{left}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != "OR" {
			break
		}
		p.next()
		right := p.parseAnd(defaultField)
		if right != nil {
			items = append(items, right)
		}
	}
	if len(items) == 1 {
		return items[0]
	}
	return searchOr{items: items}
}

func (p *searchParser) parseAnd(defaultField string) searchExpr {
	var items []searchExpr
	for {
		tok, ok := p.peek()
		if !ok || tok.kind == "RPAREN" || tok.kind == "OR" {
			break
		}
		if tok.kind == "AND" {
			p.next()
			continue
		}
		atom := p.parseUnary(defaultField)
		if atom == nil {
			break
		}
		items = append(items, atom)
	}
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		return items[0]
	}
	return searchAnd{items: items}
}

func (p *searchParser) parseUnary(defaultField string) searchExpr {
	tok, ok := p.peek()
	if !ok {
		return nil
	}
	if tok.kind == "NOT" {
		p.next()
		inner := p.parseUnary(defaultField)
		if inner == nil {
			return nil
		}
		return searchNot{inner: inner}
	}
	if tok.kind == "FIELD" {
		p.next()
		field := tok.value
		nextTok, ok := p.peek()
		if !ok {
			return searchTerm{field: defaultField, value: field + ":"}
		}
		if nextTok.kind == "LPAREN" {
			p.next()
			inner := p.parseOr(field)
			if closeTok, ok := p.peek(); ok && closeTok.kind == "RPAREN" {
				p.next()
			}
			return inner
		}
		if nextTok.kind == "WORD" {
			p.next()
			return searchTerm{field: field, value: nextTok.value}
		}
		return nil
	}
	if tok.kind == "LPAREN" {
		p.next()
		inner := p.parseOr(defaultField)
		if closeTok, ok := p.peek(); ok && closeTok.kind == "RPAREN" {
			p.next()
		}
		return inner
	}
	if tok.kind == "WORD" {
		p.next()
		return searchTerm{field: defaultField, value: tok.value}
	}
	p.next()
	return nil
}

// extractPrimarySearchPhrase extracts the clean user phrase (e.g. from "(排球) OR tag:(排球)" -> "排球")
// for relevance ranking and single-query optimization.
func extractPrimarySearchPhrase(raw string) string {
	expr := parseSearchQuery(raw)
	if expr == nil {
		return ""
	}
	var parts []string
	var collect func(e searchExpr)
	collect = func(e searchExpr) {
		switch node := e.(type) {
		case searchTerm:
			if node.field == "" || node.field == "title" {
				parts = append(parts, node.value)
			}
		case searchAnd:
			for _, child := range node.items {
				collect(child)
			}
		case searchOr:
			if len(node.items) > 0 {
				collect(node.items[0])
			}
		}
	}
	collect(expr)
	if len(parts) == 0 {
		return strings.TrimSpace(raw)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// searchExprNeedsFTS reports whether executing raw search query will consult
// series_search_fts and/or books_search_fts. Pure-symbol terms (no FTS tokens)
// and metadata-only fields (language/status) require neither FTS index.
func searchExprNeedsFTS(raw string) (needSeries, needBooks bool) {
	expr := parseSearchQuery(raw)
	if expr == nil {
		return false, false
	}
	var walk func(searchExpr)
	walk = func(e searchExpr) {
		switch node := e.(type) {
		case searchOr:
			for _, item := range node.items {
				walk(item)
			}
		case searchAnd:
			for _, item := range node.items {
				walk(item)
			}
		case searchNot:
			walk(node.inner)
		case searchTerm:
			val := strings.TrimSpace(node.value)
			if val == "" || node.field == "language" || node.field == "status" {
				return
			}
			if cjk.SearchKey(val) == "" || cjk.FTSQueryPhrase(val) == "" {
				return
			}
			needSeries = true
			switch node.field {
			case "tag", "series_tag", "book_tag", "genre", "publisher",
				"author", "writer", "penciller", "inker", "colorist", "letterer", "cover",
				"editor", "translator", "artist", "illustrator", "conceptor", "narrator", "contributor":
			default:
				needBooks = true
			}
		}
	}
	walk(expr)
	return needSeries, needBooks
}

func taxonomyValuesNeedSeriesFTS(rawValues []string) bool {
	cleaned := cleanStringSlice(rawValues)
	if len(cleaned) == 0 {
		return false
	}
	return len(splitTaxonomyValues(cleaned).ftsPhrases) > 0
}

// anyTaxonomyValueNeedsSeriesFTS reports whether per-item AND taxonomy filters
// (IncludeAllGenres / IncludeAllTags) will invoke series_search_fts for at least one element.
func anyTaxonomyValueNeedsSeriesFTS(rawValues []string) bool {
	for _, v := range cleanStringSlice(rawValues) {
		if cjk.SearchKey(v) != "" && cjk.FTSQueryPhrase(v) != "" {
			return true
		}
	}
	return false
}

func cleanFoldedDistinctValues(rawValues []string) []string {
	cleaned := cleanStringSlice(rawValues)
	if len(cleaned) <= 1 {
		return cleaned
	}
	out := make([]string, 0, len(cleaned))
	seenFolded := make(map[string]struct{}, len(cleaned))
	seenRaw := make(map[string]struct{}, len(cleaned))
	for _, v := range cleaned {
		if key := cjk.SearchKey(v); key != "" {
			if _, dup := seenFolded[key]; dup {
				continue
			}
			seenFolded[key] = struct{}{}
			out = append(out, v)
			continue
		}
		lower := asciiLower(v)
		if _, dup := seenRaw[lower]; dup {
			continue
		}
		seenRaw[lower] = struct{}{}
		out = append(out, v)
	}
	return out
}

func isPureASCIIValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 || s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func buildChunkedNocaseInPredicate(colExpr string, values []string) (string, []any) {
	if len(values) == 0 {
		return "", nil
	}
	chunks := chunkStrings(values, sqlInChunkSize)
	parts := make([]string, 0, len(chunks))
	args := make([]any, 0, len(values))
	for _, ch := range chunks {
		parts = append(parts, colExpr+" COLLATE NOCASE IN "+Placeholders(len(ch)))
		for _, v := range ch {
			args = append(args, v)
		}
	}
	if len(parts) == 1 {
		return parts[0], args
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

func buildExcludeTaxonomyPredicate(colExpr string, rawValues []string) (string, []any) {
	cleaned := cleanStringSlice(rawValues)
	if len(cleaned) == 0 {
		return "", nil
	}
	allASCII := true
	for _, v := range cleaned {
		if !isPureASCIIValue(v) {
			allASCII = false
			break
		}
	}
	if allASCII {
		return buildChunkedNocaseInPredicate(colExpr, cleaned)
	}
	folded := make([]string, 0, len(cleaned))
	seenFolded := make(map[string]struct{}, len(cleaned))
	var exactOnly []string
	for _, v := range cleaned {
		key := cjk.SearchKey(v)
		if key == "" || strings.ContainsRune(key, '\x1f') {
			exactOnly = append(exactOnly, v)
			continue
		}
		if _, dup := seenFolded[key]; dup {
			continue
		}
		seenFolded[key] = struct{}{}
		folded = append(folded, key)
	}
	var parts []string
	var args []any
	if len(folded) > 0 {
		parts = append(parts, "cjk_equals_any("+colExpr+", ?)")
		args = append(args, strings.Join(folded, "\x1f"))
	}
	if len(exactOnly) > 0 {
		p, pArgs := buildChunkedNocaseInPredicate(colExpr, exactOnly)
		parts = append(parts, p)
		args = append(args, pArgs...)
	}
	if len(parts) == 0 {
		return "", nil
	}
	if len(parts) == 1 {
		return parts[0], args
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// buildSeriesExcludeGenresClause compiles genre exclusions into a correlated NOT EXISTS
// probe over series_genres covering indexes instead of a high-cardinality NOT IN temp B-tree. INVARIANT(§2.8, §2.9)
func buildSeriesExcludeGenresClause(seriesIDCol string, rawValues []string) (string, []any) {
	pred, args := buildExcludeTaxonomyPredicate("sg.genre", rawValues)
	if pred == "" {
		return "", nil
	}
	return "NOT EXISTS (SELECT 1 FROM series_genres sg WHERE sg.series_id=" + seriesIDCol + " AND " + pred + ")", args
}

// buildSeriesExcludeTagsClause compiles tag exclusions into correlated NOT EXISTS probes
// over both series_tags and series_book_tags covering indexes without temp B-trees. INVARIANT(§2.8, §2.9)
func buildSeriesExcludeTagsClause(seriesIDCol string, rawValues []string) (string, []any) {
	stPred, stArgs := buildExcludeTaxonomyPredicate("st.tag", rawValues)
	if stPred == "" {
		return "", nil
	}
	sbtPred, sbtArgs := buildExcludeTaxonomyPredicate("sbt.tag", rawValues)
	args := make([]any, 0, len(stArgs)+len(sbtArgs))
	args = append(args, stArgs...)
	args = append(args, sbtArgs...)
	clause := "(NOT EXISTS (SELECT 1 FROM series_tags st WHERE st.series_id=" + seriesIDCol + " AND " + stPred + ")" +
		" AND NOT EXISTS (SELECT 1 FROM series_book_tags sbt WHERE sbt.series_id=" + seriesIDCol + " AND " + sbtPred + "))"
	return clause, args
}

func hasExcludeNSFWToken(values []string) bool {
	for _, raw := range values {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, "nsfw") || cjk.SearchKey(trimmed) == "nsfw" {
			return true
		}
	}
	return false
}

// buildSeriesSearchSQL builds an FTS5-backed parameterized SQL condition for series table alias "s".
// Free-text terms must never fall back to unindexed full-table LIKE/cjk_contains scans. INVARIANT(§2.8)
func buildSeriesSearchSQL(raw string) (string, []any) {
	expr := parseSearchQuery(raw)
	if expr == nil {
		return "", nil
	}
	var args []any
	sql := renderSeriesSearchExpr(expr, &args)
	if sql == "" {
		return "", nil
	}
	return "(" + sql + ")", args
}

func renderSeriesSearchExpr(expr searchExpr, args *[]any) string {
	switch node := expr.(type) {
	case searchOr:
		parts := make([]string, 0, len(node.items))
		for _, item := range node.items {
			if sub := renderSeriesSearchExpr(item, args); sub != "" {
				parts = append(parts, sub)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "(" + strings.Join(parts, " OR ") + ")"
	case searchAnd:
		parts := make([]string, 0, len(node.items))
		for _, item := range node.items {
			if sub := renderSeriesSearchExpr(item, args); sub != "" {
				parts = append(parts, sub)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "(" + strings.Join(parts, " AND ") + ")"
	case searchNot:
		sub := renderSeriesSearchExpr(node.inner, args)
		if sub == "" {
			return ""
		}
		if sub == "0" {
			// Negating an empty/stripped operand (e.g. "NOT ー") must never expand to TRUE. INVARIANT(§2.8)
			return "0"
		}
		return "(NOT " + sub + ")"
	case searchTerm:
		val := strings.TrimSpace(node.value)
		if val == "" {
			return ""
		}
		switch node.field {
		case "language":
			*args = append(*args, val)
			return `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.language=? COLLATE NOCASE)`
		case "status":
			*args = append(*args, strings.ToUpper(val))
			return `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.status=?)`
		}
		folded := cjk.SearchKey(val)
		phrase := cjk.FTSQueryPhrase(val)
		if folded == "" || phrase == "" {
			// Stripped punctuation/symbols with no FTS5 tokens must return constant false
			// rather than expanding into unindexed full-table LIKE scans. INVARIANT(§2.8)
			return "0"
		}
		switch node.field {
		case "tag", "series_tag", "book_tag":
			*args = append(*args, "tags_fts : "+phrase)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "genre":
			*args = append(*args, "genres_fts : "+phrase)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "publisher":
			*args = append(*args, "publisher_fts : "+phrase)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "author":
			*args = append(*args, "authors_fts : "+phrase)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "writer", "penciller", "inker", "colorist", "letterer", "cover", "editor", "translator", "artist", "illustrator", "conceptor", "narrator", "contributor":
			*args = append(*args, "authors_fts : "+phrase, node.field, folded)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)) AND EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=s.id AND sa.role=? COLLATE NOCASE AND cjk_contains(sa.name, ?))`
		default:
			*args = append(*args, "{name_fts title_fts alt_fts} : "+phrase)
			return `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		}
	}
	return ""
}

// buildBookSearchSQL builds an FTS5-backed parameterized SQL condition for books table alias "b".
// Free-text terms must never fall back to unindexed full-table LIKE/cjk_contains/json_each scans. INVARIANT(§2.8)
func buildBookSearchSQL(raw string) (string, []any) {
	expr := parseSearchQuery(raw)
	if expr == nil {
		return "", nil
	}
	var args []any
	sql := renderBookSearchExpr(expr, &args)
	if sql == "" {
		return "", nil
	}
	return "(" + sql + ")", args
}

func renderBookSearchExpr(expr searchExpr, args *[]any) string {
	switch node := expr.(type) {
	case searchOr:
		parts := make([]string, 0, len(node.items))
		for _, item := range node.items {
			if sub := renderBookSearchExpr(item, args); sub != "" {
				parts = append(parts, sub)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "(" + strings.Join(parts, " OR ") + ")"
	case searchAnd:
		parts := make([]string, 0, len(node.items))
		for _, item := range node.items {
			if sub := renderBookSearchExpr(item, args); sub != "" {
				parts = append(parts, sub)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "(" + strings.Join(parts, " AND ") + ")"
	case searchNot:
		sub := renderBookSearchExpr(node.inner, args)
		if sub == "" {
			return ""
		}
		if sub == "0" {
			// Negating an empty/stripped operand must never expand to TRUE. INVARIANT(§2.8)
			return "0"
		}
		return "(NOT " + sub + ")"
	case searchTerm:
		val := strings.TrimSpace(node.value)
		if val == "" {
			return ""
		}
		switch node.field {
		case "language":
			*args = append(*args, val)
			return `b.series_id IN (SELECT sm.series_id FROM series_metadata sm WHERE sm.language=? COLLATE NOCASE)`
		case "status":
			*args = append(*args, strings.ToUpper(val))
			return `b.series_id IN (SELECT sm.series_id FROM series_metadata sm WHERE sm.status=?)`
		}
		folded := cjk.SearchKey(val)
		phrase := cjk.FTSQueryPhrase(val)
		if folded == "" || phrase == "" {
			// Stripped punctuation/symbols with no FTS5 tokens must return constant false
			// rather than expanding into unindexed full-table scans. INVARIANT(§2.8)
			return "0"
		}
		switch node.field {
		case "tag", "series_tag", "book_tag":
			*args = append(*args, "tags_fts : "+phrase)
			return `b.series_id IN (SELECT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "genre":
			*args = append(*args, "genres_fts : "+phrase)
			return `b.series_id IN (SELECT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "publisher":
			*args = append(*args, "publisher_fts : "+phrase)
			return `b.series_id IN (SELECT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "author":
			*args = append(*args, "authors_fts : "+phrase)
			return `b.series_id IN (SELECT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid))`
		case "writer", "penciller", "inker", "colorist", "letterer", "cover", "editor", "translator", "artist", "illustrator", "conceptor", "narrator", "contributor":
			*args = append(*args, "authors_fts : "+phrase, node.field, folded)
			return `b.series_id IN (SELECT DISTINCT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid JOIN series_authors sa ON sa.series_id=sf.id WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid) AND sa.role=? COLLATE NOCASE AND cjk_contains(sa.name, ?))`
		default:
			*args = append(*args, "name_fts : "+phrase, "{name_fts title_fts alt_fts} : "+phrase)
			return `(b.rowid IN (SELECT bf.rowid FROM books_search_fts bf WHERE bf.books_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='b' AND _sd.row_id=bf.rowid)) OR b.series_id IN (SELECT sf.id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)))`
		}
	}
	return ""
}

// buildSeriesSearchCandidateSQL builds an FTS5-backed set query returning
// matching `series_id` values so SeriesPage drives from the matched candidate
// set in a single pass. INVARIANT(§2.8)
func buildSeriesSearchCandidateSQL(raw string, libs []string) (string, []any, bool) {
	expr := parseSearchQuery(raw)
	if expr == nil {
		return "", nil, false
	}
	var args []any
	sqlText, ok := renderSeriesCandidateSet(expr, &args)
	if !ok || sqlText == "" {
		return "", nil, false
	}
	sqlText = wrapSeriesCandidateLibs(sqlText, libs, &args)
	return sqlText, args, true
}

func wrapSeriesCandidateLibs(sqlText string, libs []string, args *[]any) string {
	if len(libs) == 0 {
		return sqlText
	}
	for _, id := range libs {
		*args = append(*args, id)
	}
	return `SELECT _sr.series_id AS series_id FROM (` + sqlText + `) _sr CROSS JOIN series _slib ON _slib.id=_sr.series_id WHERE _slib.library_id IN ` + Placeholders(len(libs))
}

func renderSeriesCandidateSet(expr searchExpr, args *[]any) (string, bool) {
	switch node := expr.(type) {
	case searchOr:
		parts := make([]string, 0, len(node.items))
		for _, item := range node.items {
			sub, ok := renderSeriesCandidateSet(item, args)
			if !ok {
				return "", false
			}
			if sub != "" {
				parts = append(parts, "SELECT series_id FROM ("+sub+")")
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		if len(parts) == 1 {
			return parts[0], true
		}
		return strings.Join(parts, " UNION "), true

	case searchAnd:
		var pos, neg []string
		for _, item := range node.items {
			if notNode, isNot := item.(searchNot); isNot {
				sub, ok := renderSeriesCandidateSet(notNode.inner, args)
				if !ok {
					return "", false
				}
				if sub != "" {
					neg = append(neg, "SELECT series_id FROM ("+sub+")")
				}
				continue
			}
			sub, ok := renderSeriesCandidateSet(item, args)
			if !ok {
				return "", false
			}
			if sub != "" {
				pos = append(pos, "SELECT series_id FROM ("+sub+")")
			}
		}
		if len(pos) == 0 {
			return "", false
		}
		combined := strings.Join(pos, " INTERSECT ")
		for _, n := range neg {
			combined = "SELECT series_id FROM (" + combined + ") EXCEPT " + n
		}
		return combined, true

	case searchNot:
		return "", false

	case searchTerm:
		val := strings.TrimSpace(node.value)
		if val == "" {
			return "", false
		}
		switch node.field {
		case "language":
			*args = append(*args, val)
			return `SELECT sm.series_id AS series_id FROM series_metadata sm WHERE sm.language=? COLLATE NOCASE`, true
		case "status":
			*args = append(*args, strings.ToUpper(val))
			return `SELECT sm.series_id AS series_id FROM series_metadata sm WHERE sm.status=?`, true
		}
		folded := cjk.SearchKey(val)
		phrase := cjk.FTSQueryPhrase(val)
		if folded == "" || phrase == "" {
			return `SELECT NULL AS series_id WHERE 0`, true
		}
		switch node.field {
		case "tag", "series_tag", "book_tag":
			*args = append(*args, "tags_fts : "+phrase)
			return `SELECT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)`, true
		case "genre":
			*args = append(*args, "genres_fts : "+phrase)
			return `SELECT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)`, true
		case "publisher":
			*args = append(*args, "publisher_fts : "+phrase)
			return `SELECT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)`, true
		case "author":
			*args = append(*args, "authors_fts : "+phrase)
			return `SELECT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)`, true
		case "writer", "penciller", "inker", "colorist", "letterer", "cover", "editor", "translator", "artist", "illustrator", "conceptor", "narrator", "contributor":
			*args = append(*args, "authors_fts : "+phrase, node.field, folded)
			return `SELECT DISTINCT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid JOIN series_authors sa ON sa.series_id=sf.id WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid) AND sa.role=? COLLATE NOCASE AND cjk_contains(sa.name, ?)`, true
		default:
			*args = append(*args, "{name_fts title_fts alt_fts} : "+phrase)
			return `SELECT sf.id AS series_id FROM series_search_fts f CROSS JOIN series sf ON sf.rowid=f.rowid WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)`, true
		}
	}
	return "", false
}

// buildBookSearchCandidateSQL builds an FTS5-backed set query returning
// matching `book_rowid` values. INVARIANT(§2.8)
func buildBookSearchCandidateSQL(raw string, libs []string) (string, []any, bool) {
	if len(libs) == 0 {
		return "", nil, false
	}
	expr := parseSearchQuery(raw)
	if expr == nil {
		return "", nil, false
	}
	var args []any
	sqlText, ok := renderBookCandidateSet(expr, libs, &args)
	if !ok || sqlText == "" {
		return "", nil, false
	}
	return sqlText, args, true
}

type sqlFragment struct {
	sql  string
	args []any
}

func collectBookOrParts(expr searchExpr, libs []string) ([]sqlFragment, []sqlFragment, bool) {
	switch node := expr.(type) {
	case searchOr:
		var bookParts, seriesParts []sqlFragment
		for _, item := range node.items {
			bp, sp, ok := collectBookOrParts(item, libs)
			if !ok {
				return nil, nil, false
			}
			bookParts = append(bookParts, bp...)
			seriesParts = append(seriesParts, sp...)
		}
		return bookParts, seriesParts, len(bookParts) > 0 || len(seriesParts) > 0

	case searchTerm:
		val := strings.TrimSpace(node.value)
		if val == "" {
			return nil, nil, false
		}
		switch node.field {
		case "tag", "series_tag", "book_tag", "genre", "publisher", "language", "status",
			"author", "writer", "penciller", "inker", "colorist", "letterer", "cover",
			"editor", "translator", "artist", "illustrator", "conceptor", "narrator", "contributor":
			var sArgs []any
			seriesSQL, ok := renderSeriesCandidateSet(node, &sArgs)
			if !ok || seriesSQL == "" {
				return nil, nil, false
			}
			return nil, []sqlFragment{{sql: "SELECT series_id FROM (" + seriesSQL + ")", args: sArgs}}, true
		default:
			folded := cjk.SearchKey(val)
			phrase := cjk.FTSQueryPhrase(val)
			if folded == "" || phrase == "" {
				return []sqlFragment{{sql: `SELECT NULL AS book_rowid WHERE 0`}}, nil, true
			}
			bArgs := make([]any, 0, 1+len(libs))
			bArgs = append(bArgs, "name_fts : "+phrase)
			for _, id := range libs {
				bArgs = append(bArgs, id)
			}
			bookSQL := `SELECT b2.rowid AS book_rowid FROM books_search_fts bf CROSS JOIN books b2 ON b2.rowid=bf.rowid WHERE bf.books_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='b' AND _sd.row_id=bf.rowid) AND b2.library_id IN ` + Placeholders(len(libs))
			var sArgs []any
			seriesSQL, ok := renderSeriesCandidateSet(node, &sArgs)
			if !ok || seriesSQL == "" {
				return []sqlFragment{{sql: bookSQL, args: bArgs}}, nil, true
			}
			return []sqlFragment{{sql: bookSQL, args: bArgs}},
				[]sqlFragment{{sql: "SELECT series_id FROM (" + seriesSQL + ")", args: sArgs}}, true
		}

	default:
		var subArgs []any
		sub, ok := renderBookCandidateSet(expr, libs, &subArgs)
		if !ok || sub == "" {
			return nil, nil, false
		}
		return []sqlFragment{{sql: "SELECT book_rowid FROM (" + sub + ")", args: subArgs}}, nil, true
	}
}

func renderBookCandidateSet(expr searchExpr, libs []string, args *[]any) (string, bool) {
	switch node := expr.(type) {
	case searchOr, searchTerm:
		bookFrags, seriesFrags, ok := collectBookOrParts(expr, libs)
		if !ok {
			return "", false
		}
		bookParts := make([]string, 0, len(bookFrags)+1)
		for _, f := range bookFrags {
			bookParts = append(bookParts, f.sql)
			*args = append(*args, f.args...)
		}
		if len(seriesFrags) > 0 {
			sSQLs := make([]string, len(seriesFrags))
			for i, f := range seriesFrags {
				sSQLs[i] = f.sql
				*args = append(*args, f.args...)
			}
			sCombined := strings.Join(sSQLs, " UNION ")
			sFiltered := wrapSeriesCandidateLibs(sCombined, libs, args)
			seriesBranch := `SELECT b3.rowid AS book_rowid FROM (` + sFiltered + `) _ms CROSS JOIN books b3 ON b3.series_id=_ms.series_id`
			bookParts = append(bookParts, seriesBranch)
		}
		if len(bookParts) == 0 {
			return "", false
		}
		if len(bookParts) == 1 {
			return bookParts[0], true
		}
		return strings.Join(bookParts, " UNION "), true

	case searchAnd:
		var pos, neg []string
		for _, item := range node.items {
			if notNode, isNot := item.(searchNot); isNot {
				sub, ok := renderBookCandidateSet(notNode.inner, libs, args)
				if !ok {
					return "", false
				}
				if sub != "" {
					neg = append(neg, "SELECT book_rowid FROM ("+sub+")")
				}
				continue
			}
			sub, ok := renderBookCandidateSet(item, libs, args)
			if !ok {
				return "", false
			}
			if sub != "" {
				pos = append(pos, "SELECT book_rowid FROM ("+sub+")")
			}
		}
		if len(pos) == 0 {
			return "", false
		}
		combined := strings.Join(pos, " INTERSECT ")
		for _, n := range neg {
			combined = "SELECT book_rowid FROM (" + combined + ") EXCEPT " + n
		}
		return combined, true

	case searchNot:
		return "", false
	}
	return "", false
}

// buildFoldedTaxonomySeriesSubquery returns a SQL subquery yielding matching
// `series_id` values for exact CJK-folded taxonomy filters (tags, genres,
// publishers, authors). Values with indexable FTS tokens narrow via
// series_search_fts and verify exact folded equality with cjk_key();
// pure-symbol values use the COLLATE NOCASE covering B-Tree index; mixed
// multi-value filters UNION both sets so CJK folding is preserved alongside
// pure-symbol matches.
func buildFoldedTaxonomySeriesSubquery(
	tableAlias, tableName, colName, ftsCol string,
	rawValues []string,
) (string, []any) {
	cleaned := cleanStringSlice(rawValues)
	if len(cleaned) == 0 {
		return "", nil
	}
	buckets := splitTaxonomyValues(cleaned)
	if len(buckets.ftsRaw) == 0 && len(buckets.symbolRaw) == 0 {
		return `SELECT NULL AS series_id WHERE 0`, nil
	}
	column := tableAlias + "." + colName
	var (
		parts []string
		args  []any
	)
	if len(buckets.ftsPhrases) > 0 {
		match, ftsArgs := exactFoldedTaxonomyMatch(buckets.ftsRaw, buckets.ftsFolded,
			"SELECT 1 FROM "+tableName+" "+tableAlias+" WHERE "+tableAlias+".series_id=sf.id AND "+column)
		parts = append(parts, seriesTaxonomyFTSSQL+match)
		args = append(args, ftsCol+" : ("+strings.Join(buckets.ftsPhrases, " OR ")+")")
		args = append(args, ftsArgs...)
	}
	if len(buckets.symbolRaw) > 0 {
		// Pure-symbol taxonomy values (e.g. "★", "!!") have no FTS5 tokens;
		// use the COLLATE NOCASE covering B-Tree index exact IN point lookup.
		selectPrefix := `SELECT DISTINCT `
		if len(parts) > 0 {
			selectPrefix = `SELECT `
		}
		parts = append(parts, selectPrefix+tableAlias+`.series_id AS series_id FROM `+
			tableName+` `+tableAlias+` WHERE `+column+` COLLATE NOCASE IN `+Placeholders(len(buckets.symbolRaw)))
		for _, v := range buckets.symbolRaw {
			args = append(args, v)
		}
	}
	return strings.Join(parts, " UNION "), args
}

const seriesTaxonomyFTSSQL = `SELECT sf.id AS series_id FROM series_search_fts f
CROSS JOIN series sf ON sf.rowid=f.rowid
WHERE f.series_search_fts MATCH ?
 AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)
 AND `

type taxonomyValueBuckets struct {
	ftsRaw     []string
	ftsFolded  []string
	ftsPhrases []string
	symbolRaw  []string
}

func splitTaxonomyValues(cleaned []string) taxonomyValueBuckets {
	var b taxonomyValueBuckets
	seenFolded := make(map[string]bool, len(cleaned))
	for _, v := range cleaned {
		key := cjk.SearchKey(v)
		if key == "" {
			continue
		}
		if phrase := cjk.FTSQueryPhrase(v); phrase != "" {
			b.ftsRaw = append(b.ftsRaw, v)
			if !seenFolded[key] {
				seenFolded[key] = true
				b.ftsFolded = append(b.ftsFolded, key)
			}
			b.ftsPhrases = append(b.ftsPhrases, phrase)
		} else {
			b.symbolRaw = append(b.symbolRaw, v)
		}
	}
	return b
}

// Each lookup ends in its taxonomy column. SQLite can seek on the native
// equality before evaluating the folded fallback. NOCASE folds only ASCII
// case and stops at a NUL, so use native comparisons only for NUL-free keys.
func exactFoldedTaxonomyMatch(cleaned, folded []string, lookups ...string) (string, []any) {
	var exact []string
	for _, v := range cleaned {
		if !strings.ContainsRune(v, 0) && cjk.SearchKey(v) != "" {
			exact = append(exact, v)
		}
	}

	var predicates []string
	var args []any
	for _, lookup := range lookups {
		if len(exact) != 0 {
			predicates = append(predicates, "EXISTS ("+lookup+" COLLATE NOCASE IN "+Placeholders(len(exact))+")")
			for _, v := range exact {
				args = append(args, v)
			}
		}
	}
	for _, lookup := range lookups {
		before, column, _ := strings.Cut(lookup, " AND ")
		predicates = append(predicates, "EXISTS ("+before+" AND cjk_key("+column+") IN "+Placeholders(len(folded))+")")
		for _, k := range folded {
			args = append(args, k)
		}
	}
	return "(" + strings.Join(predicates, " OR ") + ")", args
}
