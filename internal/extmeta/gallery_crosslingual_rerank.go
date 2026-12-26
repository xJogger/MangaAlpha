// INVARIANT(§5.10, §5.12, §5.14, §5.15)
// Cross-lingual gallery_v1 recall and pure-memory orthogonal reranking:
//   - Tier-1 exact matches short-circuit before Phase 2 with 0 FTS5 queries.
//   - Tag-bridged Phase 2 recall issues at most 4 indexed ext_fts MATCH queries
//     (LIMIT <= 32 each) and never executes unindexed tag or ext_fts column filters.
//   - Pure-memory reranking runs on at most Top 24 fuzzy candidates (MASM-CE v2 on
//     Top <= 4 contenders), preserves issue/author/anthology conflict guards, and
//     keeps uncorroborated pure-tag guesses strictly below auto-match thresholds.
package extmeta

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	galleryBridgedMaxFTSQueries      = 4
	galleryBridgedFTSLimit           = 32
	galleryCrossLingualMaxCandidates = 24
	galleryCrossLingualMaxCE         = 4 // <= 16; keeps pure-memory rerank < 2 ms even on 24-way ties
	galleryCrossLingualCEWindow      = 0.14
	galleryCrossLingualAutoMatchMin  = 0.78
	galleryCrossLingualMaxScore      = 0.91
)

// SearchOptions configures SidecarStore.SearchWithOptions.
type SearchOptions struct {
	Titles       []string
	Authors      []string
	RawInputs    []string
	Limit        int
	AutoMatch    bool
	RequireCover bool
	FileNameKeys []string
	TagDict      *TagDictionary
}

// SearchWithOptions searches the sidecar index with optional raw inputs, auto-match
// short-circuiting, filename keys, and an optional TagDictionary for gallery_v1
// cross-lingual recall and reranking.
func (s *SidecarStore) SearchWithOptions(ctx context.Context, opts SearchOptions) ([]SearchMatch, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 200)
	hits, err := s.searchWithPlanOpts(ctx, opts.Titles, opts.Authors, opts.RawInputs, limit, sidecarSearchOptions{
		autoMatch:    opts.AutoMatch,
		requireCover: opts.RequireCover,
		fileNameKeys: opts.FileNameKeys,
		tagDict:      opts.TagDict,
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, err
}

type loadedGalleryRow struct {
	g             galleryMatch
	id            string
	title         string
	titleJPN      string
	titleCores    []string
	rawTitleKey   string
	rawAltKey     string
	primaryHit    bool
	parenOnlyHit  bool
	prelimScore   float64
	candParenRaw  []string
	candAuthorRaw []string
	candArtistRaw []string
}

type galleryTagEntities struct {
	artists     []string
	groups      []string
	parodies    []string
	characters  []string
	allCreators []string
}

func (e galleryTagEntities) hasAny() bool {
	return len(e.allCreators) > 0 || len(e.parodies) > 0 || len(e.characters) > 0
}

func parseGalleryTagEntities(raw string) galleryTagEntities {
	var out galleryTagEntities
	for _, item := range strings.Split(raw, "\x1f") {
		t := strings.TrimSpace(item)
		idx := strings.IndexByte(t, ':')
		if idx <= 0 {
			continue
		}
		ns, name := strings.ToLower(t[:idx]), strings.TrimSpace(t[idx+1:])
		if name == "" {
			continue
		}
		switch ns {
		case "artist":
			out.artists = appendUniqueFold(out.artists, name)
			out.allCreators = appendUniqueFold(out.allCreators, name)
		case "group":
			out.groups = appendUniqueFold(out.groups, name)
			out.allCreators = appendUniqueFold(out.allCreators, name)
		case "parody":
			out.parodies = appendUniqueFold(out.parodies, strings.ToLower(name))
		case "character":
			out.characters = appendUniqueFold(out.characters, strings.ToLower(name))
		}
	}
	return out
}

func isGenericParodyRaw(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return s == "" || s == "original" || s == "various" || s == "crossover"
}

func isOriginalParodyRaw(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), "original")
}

func appendUniqueStr(dst []string, v string) []string {
	if v == "" || slices.Contains(dst, v) {
		return dst
	}
	return append(dst, v)
}

func addSetAndList(set map[string]struct{}, list *[]string, val string) {
	if val == "" {
		return
	}
	if _, exists := set[val]; !exists {
		set[val] = struct{}{}
		*list = append(*list, val)
	}
}

type galleryDictAuthorSignals struct {
	artistMatched  bool
	artistConflict bool
	authorMatched  bool
}

func evaluateGalleryDictAuthorSignals(
	plan sidecarSearchPlan,
	queryRaw, queryArtistRaw []string,
	candKeys, candRaw, candArtistKeys, candArtistRaw []string,
	tagEntities galleryTagEntities,
	dict *TagDictionary,
) galleryDictAuthorSignals {
	if dict == nil {
		return galleryDictAuthorSignals{}
	}
	var out galleryDictAuthorSignals
	var dictArtistRaw, dictArtistKeys, dictAllRaw, dictAllKeys []string
	addDictCreator := func(ns, raw string, isArtist bool) {
		clean, ok := dict.LookupClean(ns, raw)
		if !ok {
			return
		}
		k := cjk.ExactTitleKey(clean)
		if k == "" {
			return
		}
		dictAllRaw = appendUniqueStr(dictAllRaw, clean)
		dictAllKeys = appendUniqueStr(dictAllKeys, k)
		if isArtist {
			dictArtistRaw = appendUniqueStr(dictArtistRaw, clean)
			dictArtistKeys = appendUniqueStr(dictArtistKeys, k)
		}
	}
	for _, a := range tagEntities.artists {
		addDictCreator("artist", a, true)
	}
	for _, grp := range tagEntities.groups {
		addDictCreator("group", grp, false)
	}
	if len(tagEntities.artists) == 0 {
		for _, a := range candArtistRaw {
			addDictCreator("artist", a, true)
		}
	}
	if len(tagEntities.allCreators) == 0 {
		for _, c := range candRaw {
			addDictCreator("artist", c, false)
			addDictCreator("group", c, false)
		}
		for _, c := range candKeys {
			addDictCreator("artist", c, false)
			addDictCreator("group", c, false)
		}
	}

	collectRev := func(vals []string, allowGroup bool) (keys, raw []string) {
		for _, qa := range vals {
			for _, h := range dict.ReverseLookup(qa) {
				if h.Namespace == "artist" || (allowGroup && h.Namespace == "group") {
					raw = appendUniqueFold(raw, h.Raw)
					keys = appendUniqueStr(keys, cjk.ExactTitleKey(h.Raw))
				}
			}
		}
		return keys, raw
	}
	queryArtistRevKeys, queryArtistRevRaw := collectRev(queryArtistRaw, false)
	queryAuthorRevKeys, queryAuthorRevRaw := collectRev(queryRaw, true)

	if len(plan.artistKeys) > 0 && len(candArtistKeys) > 0 {
		if sharesKey(plan.artistKeys, dictArtistKeys) || sharesKey(queryArtistRevKeys, candArtistKeys) ||
			hasCrossScriptPhoneticAuthorMatch(queryArtistRevRaw, candArtistRaw) ||
			hasCrossScriptPhoneticAuthorMatch(queryArtistRaw, dictArtistRaw) {
			out.artistMatched, out.authorMatched = true, true
			return out
		}
		if (len(queryArtistRevRaw) > 0 && authorsAreDirectlyComparable(queryArtistRevRaw, candArtistRaw)) ||
			(len(dictArtistRaw) > 0 && authorsAreDirectlyComparable(queryArtistRaw, dictArtistRaw)) {
			out.artistConflict = true
		}
	}
	if sharesKey(plan.authorKeys, dictAllKeys) || sharesKey(queryAuthorRevKeys, candKeys) ||
		hasCrossScriptPhoneticAuthorMatch(queryAuthorRevRaw, candRaw) ||
		hasCrossScriptPhoneticAuthorMatch(queryRaw, dictAllRaw) {
		out.authorMatched = true
	}
	return out
}

type galleryQueryEntities struct {
	titleCores                []string
	phonQueryCores            []string
	chunkKeys                 map[string]struct{}
	parenChunkKeys            map[string]struct{}
	rawCoreKeys               []string
	creatorTerms              []string
	parodyTerms               []string
	charTerms                 []string
	explicitParodyRaws        map[string]struct{}
	explicitHasOriginalParody bool
	explicitCharacterRaws     map[string]struct{}
	softParodyRaws            map[string]struct{}
	softCharacterRaws         map[string]struct{}
	creatorRevKeys            map[string]struct{}
	matchedEntitySurfs        []string
	unbracketedCreators       map[string]struct{}
}

func extractGalleryQueryEntities(plan sidecarSearchPlan, dict *TagDictionary) galleryQueryEntities {
	ent := galleryQueryEntities{
		chunkKeys:             make(map[string]struct{}),
		parenChunkKeys:        make(map[string]struct{}),
		explicitParodyRaws:    make(map[string]struct{}),
		explicitCharacterRaws: make(map[string]struct{}),
		softParodyRaws:        make(map[string]struct{}),
		softCharacterRaws:     make(map[string]struct{}),
		creatorRevKeys:        make(map[string]struct{}),
		unbracketedCreators:   make(map[string]struct{}),
	}

	addTitleCore := func(raw string) {
		raw = strings.TrimSpace(raw)
		rk := cjk.ExactTitleKey(raw)
		if raw == "" || rk == "" {
			return
		}
		ent.rawCoreKeys = appendUniqueStr(ent.rawCoreKeys, rk)
		ent.titleCores = appendUniqueFold(ent.titleCores, raw)
	}
	for _, c := range plan.primaryCoreRaw {
		addTitleCore(c)
	}
	if len(ent.titleCores) == 0 {
		for _, raw := range plan.rawInputs {
			for _, p := range parseGalleryTitleParts(raw).primaryParts {
				addTitleCore(p)
			}
		}
	}
	if len(ent.titleCores) == 0 {
		for _, q := range plan.orderedQueries {
			addTitleCore(q)
			if len(ent.titleCores) >= 3 {
				break
			}
		}
	}

	addParody := func(raw string, explicit bool) {
		r := strings.ToLower(strings.TrimSpace(raw))
		if isOriginalParodyRaw(r) {
			if explicit {
				ent.explicitHasOriginalParody = true
			}
		} else if !isGenericParodyRaw(r) {
			if explicit {
				addSetAndList(ent.explicitParodyRaws, &ent.parodyTerms, r)
			} else if !ent.explicitHasOriginalParody && len(ent.explicitParodyRaws) == 0 {
				addSetAndList(ent.softParodyRaws, &ent.parodyTerms, r)
			}
		}
	}
	addChar := func(raw string, explicit bool) {
		r := strings.ToLower(strings.TrimSpace(raw))
		if r == "" {
			return
		}
		if explicit {
			addSetAndList(ent.explicitCharacterRaws, &ent.charTerms, r)
		} else if _, exists := ent.explicitCharacterRaws[r]; !exists {
			addSetAndList(ent.softCharacterRaws, &ent.charTerms, r)
		}
	}
	addCreatorTerm := func(raw string) {
		if r := strings.ToLower(strings.TrimSpace(raw)); r != "" {
			if k := cjk.ExactTitleKey(r); k != "" {
				ent.creatorRevKeys[k] = struct{}{}
			}
			ent.creatorTerms = appendUniqueFold(ent.creatorTerms, r)
		}
	}

	ingestCreators := func(vals []string, allowGroup bool) {
		for _, a := range vals {
			if k := cjk.ExactTitleKey(a); k != "" {
				ent.creatorRevKeys[k] = struct{}{}
			}
			if dict == nil {
				continue
			}
			matched := false
			for _, h := range dict.ReverseLookup(a) {
				if h.Namespace == "artist" || (allowGroup && h.Namespace == "group") {
					addCreatorTerm(h.Raw)
					matched = true
				}
			}
			if allowGroup && !matched {
				for _, h := range dict.LookupRawEntity(a) {
					if h.Namespace == "artist" || h.Namespace == "group" {
						addCreatorTerm(h.Raw)
					}
				}
			}
		}
	}
	ingestCreators(plan.artistRaw, false)
	ingestCreators(plan.authorRaw, true)

	recordSurface := func(s string) {
		if s = strings.TrimSpace(s); utf8.RuneCountInString(s) >= 2 {
			ent.matchedEntitySurfs = appendUniqueStr(ent.matchedEntitySurfs, s)
		}
	}
	lookupTokenEntities := func(tok string, allowCreator, explicit bool) bool {
		tok = strings.TrimSpace(tok)
		if utf8.RuneCountInString(tok) < 2 {
			return false
		}
		if tk := cjk.ExactTitleKey(tok); utf8.RuneCountInString(tk) >= 2 {
			ent.chunkKeys[tk] = struct{}{}
			if explicit {
				ent.parenChunkKeys[tk] = struct{}{}
			}
		}
		if dict == nil {
			return false
		}
		hitFound := false
		applyHits := func(hits []TagDictReverseHit) {
			for _, h := range hits {
				switch h.Namespace {
				case "parody":
					addParody(h.Raw, explicit)
					recordSurface(tok)
					hitFound = true
				case "character":
					addChar(h.Raw, explicit)
					recordSurface(tok)
					hitFound = true
				case "artist", "group":
					if allowCreator {
						addCreatorTerm(h.Raw)
						if k := cjk.ExactTitleKey(h.Raw); k != "" {
							ent.unbracketedCreators[k] = struct{}{}
						}
						recordSurface(tok)
						hitFound = true
					}
				}
			}
		}
		applyHits(dict.ReverseLookup(tok))
		applyHits(dict.LookupRawEntity(tok))
		return hitFound
	}

	// Only explicit parenthesized context (plan.parenContextRaw) populates hard-veto
	// parody/character sets; free-text titleCores entities remain soft positive hints.
	for _, pc := range plan.parenContextRaw {
		lookupTokenEntities(pc, false, true)
		for _, chunk := range splitGalleryQueryChunks(pc) {
			lookupTokenEntities(chunk, false, true)
		}
	}
	allowUnbracketedCreator := len(plan.authorKeys) == 0
	addSoftParody := func(raw string) { addParody(raw, false) }
	addSoftChar := func(raw string) { addChar(raw, false) }
	for _, core := range ent.titleCores {
		lookupTokenEntities(core, allowUnbracketedCreator, false)
		for _, chunk := range splitGalleryQueryChunks(core) {
			if !lookupTokenEntities(chunk, allowUnbracketedCreator, false) && dict != nil {
				scanGalleryChunkNGrams(chunk, dict, addSoftParody, addSoftChar, recordSurface)
			}
		}
	}

	ent.phonQueryCores = slices.Clone(ent.titleCores)
	if len(ent.matchedEntitySurfs) > 0 {
		for _, core := range ent.titleCores {
			stripped := stripEntitySurfacesFromCore(core, ent.matchedEntitySurfs)
			if stripped != "" && stripped != core && utf8.RuneCountInString(cjk.ExactTitleKey(stripped)) >= 3 {
				ent.phonQueryCores = appendUniqueStr(ent.phonQueryCores, stripped)
			}
		}
	}
	return ent
}

func splitGalleryQueryChunks(raw string) []string {
	parts := strings.FieldsFunc(strings.TrimSpace(raw), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("·・-_:：/／|｜、,，!！?？~～「」『』《》()（）[]【】的之与和", r)
	})
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); utf8.RuneCountInString(p) >= 2 {
			out = appendUniqueStr(out, p)
		}
	}
	return out
}

func scanGalleryChunkNGrams(chunk string, dict *TagDictionary, addParody, addChar, recordSurface func(string)) {
	runes := []rune(strings.TrimSpace(chunk))
	if len(runes) < 3 {
		return
	}
	if len(runes) > 28 {
		runes = runes[:28]
	}
	if !slices.ContainsFunc(runes, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return
	}
	for i := 0; i < len(runes); {
		matchedLen := 0
		for l := min(10, len(runes)-i); l >= 2; l-- {
			sub := string(runes[i : i+l])
			hits := dict.ReverseLookup(sub)
			if len(hits) == 0 {
				continue
			}
			accepted := false
			for _, h := range hits {
				if h.Namespace == "parody" && !isGenericParodyRaw(h.Raw) {
					addParody(h.Raw)
					recordSurface(sub)
					accepted = true
				} else if h.Namespace == "character" {
					addChar(h.Raw)
					recordSurface(sub)
					accepted = true
				}
			}
			if accepted {
				matchedLen = l
				break
			}
		}
		if matchedLen > 0 {
			i += matchedLen
		} else {
			i++
		}
	}
}

func stripEntitySurfacesFromCore(core string, surfaces []string) string {
	ordered := slices.Clone(surfaces)
	slices.SortFunc(ordered, func(a, b string) int {
		return cmp.Compare(utf8.RuneCountInString(b), utf8.RuneCountInString(a))
	})
	cur := core
	for _, surf := range ordered {
		if surf != "" {
			cur = strings.ReplaceAll(cur, surf, " ")
		}
	}
	return strings.TrimSpace(strings.Trim(cur, "的之与和·・-_:：/／|｜、,，!！?？~～ "))
}

func hasStrongGalleryCandidate(candidates map[string]SearchMatch, plan sidecarSearchPlan) bool {
	for _, c := range candidates {
		if c.issueConflict {
			continue
		}
		if c.Score >= 0.90 {
			return true
		}
		if len(plan.primaryCoreKeys) > 0 && c.Score >= 0.70 {
			if parts := parseGalleryTitleParts(c.Title); len(parts.primaryParts) > 0 &&
				sharesKey(plan.primaryCoreKeys, collectCoreKeys(parts.primaryParts...)) {
				return true
			}
		}
	}
	return false
}

func buildBridgedFTSTermExpr(term string) string {
	fields := strings.Fields(strings.TrimSpace(term))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) == 1 {
		return cjk.FTSQueryPhrase(fields[0])
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if p := cjk.FTSQueryPhrase(f); p != "" {
			parts = append(parts, "("+p+")")
		}
	}
	return strings.Join(parts, " AND ")
}

func combineBridgedFTSExpr(a, b string) string {
	ea, eb := buildBridgedFTSTermExpr(a), buildBridgedFTSTermExpr(b)
	if ea == "" || eb == "" || ea == eb {
		return ""
	}
	return "(" + ea + ") AND (" + eb + ")"
}

// recallGalleryTagBridged executes bounded (<= 4 queries, LIMIT <= 32 each) indexed
// ext_fts MATCH recall supplements for gallery_v1 when Phase 1 did not short-circuit
// and no strong candidate (>= 0.90) is already present.
func (s *SidecarStore) recallGalleryTagBridged(
	ctx context.Context,
	plan sidecarSearchPlan,
	dict *TagDictionary,
	seenFTS map[string]struct{},
	candidates map[string]SearchMatch,
) (map[string]struct{}, error) {
	if s == nil || s.sidecarDB == nil || s.schema != SchemaGalleryV1 || hasStrongGalleryCandidate(candidates, plan) {
		return nil, nil
	}

	var exprs []string
	addExpr := func(expr string) {
		if expr == "" || len(exprs) >= galleryBridgedMaxFTSQueries {
			return
		}
		if _, dup := seenFTS[expr]; !dup {
			exprs = appendUniqueStr(exprs, expr)
		}
	}

	maxScore := 0.0
	for _, c := range candidates {
		if !c.issueConflict && c.Score > maxScore {
			maxScore = c.Score
		}
	}

	if dict != nil {
		qEnt := extractGalleryQueryEntities(plan, dict)
		creators := slices.Clone(qEnt.creatorTerms)
		rawCreators := mergeUniqueStrings(plan.artistRaw, plan.authorRaw)
		for _, rawC := range rawCreators {
			if utf8.RuneCountInString(rawC) >= 2 && (detectAuthorScript(rawC)&(scriptLatin|scriptKana)) != 0 {
				creators = appendUniqueFold(creators, rawC)
			}
		}
		if maxScore < 0.55 {
			for _, rawC := range rawCreators {
				if utf8.RuneCountInString(rawC) < 2 {
					continue
				}
				sc := detectAuthorScript(rawC)
				if (sc&scriptHan) == 0 || (sc&(scriptLatin|scriptKana)) != 0 {
					continue
				}
				hasRev := false
				for _, h := range dict.ReverseLookup(rawC) {
					if h.Namespace == "artist" || h.Namespace == "group" {
						hasRev = true
						break
					}
				}
				if !hasRev {
					creators = appendUniqueFold(creators, rawC)
				}
			}
		}
		for i := 0; i < min(len(creators), 2) && len(qEnt.parodyTerms) > 0; i++ {
			addExpr(combineBridgedFTSExpr(creators[i], qEnt.parodyTerms[0]))
		}
		if len(creators) > 0 && len(qEnt.charTerms) > 0 {
			addExpr(combineBridgedFTSExpr(creators[0], qEnt.charTerms[0]))
		}
		if len(creators) > 0 {
			addExpr(buildBridgedFTSTermExpr(creators[0]))
		}
		if len(qEnt.parodyTerms) > 0 && len(qEnt.charTerms) > 0 {
			addExpr(combineBridgedFTSExpr(qEnt.parodyTerms[0], qEnt.charTerms[0]))
		}
		if len(creators) > 1 {
			addExpr(buildBridgedFTSTermExpr(creators[1]))
		}
	} else {
		if maxScore < 0.55 && len(plan.authorRaw) > 0 {
			for _, rc := range mergeUniqueStrings(plan.artistRaw, plan.authorRaw) {
				if utf8.RuneCountInString(rc) >= 2 {
					addExpr(buildBridgedFTSTermExpr(rc))
					if len(exprs) >= 2 {
						break
					}
				}
			}
		}
	}
	if len(exprs) == 0 {
		return nil, nil
	}

	bridgedIDs := make(map[string]struct{}, len(exprs)*8)
	recalled := make(map[string]struct{})
	for _, matchExpr := range exprs {
		if _, dup := seenFTS[matchExpr]; dup {
			continue
		}
		seenFTS[matchExpr] = struct{}{}
		s.ftsQueryCount.Add(1)
		rows, err := s.sidecarDB.QueryContext(ctx, `
SELECT e.entry_id, e.raw_title, e.thumb_sha1, e.category, e.is_nsfw, e.norm_title, e.norm_alt
FROM ext_fts f
JOIN ext_entries e ON e.entry_id = f.entry_id
WHERE ext_fts MATCH ?
ORDER BY bm25(ext_fts)
LIMIT ?`, matchExpr, galleryBridgedFTSLimit)
		if err != nil {
			return bridgedIDs, err
		}
		for rows.Next() {
			var eid, rawTitle, sha1, cat, nt, na string
			var nsfw int
			if scanErr := rows.Scan(&eid, &rawTitle, &sha1, &cat, &nsfw, &nt, &na); scanErr != nil {
				rows.Close()
				return bridgedIDs, scanErr
			}
			s.addRecallCandidate(eid, rawTitle, sha1, cat, nsfw, nt, na, "fts", false, "", plan, recalled, candidates)
			bridgedIDs[eid] = struct{}{}
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return bridgedIDs, rErr
		}
		rows.Close()
	}
	return bridgedIDs, nil
}

func hasCrossScriptPair(sa, sb authorScript) bool {
	return sa != scriptUnknown && sb != scriptUnknown && ((sa&sb) == 0 || ((sa^sb)&(scriptKana|scriptLatin)) != 0)
}

type phonVariantBag struct {
	tokLen int
	sorted []string
}

type precomputedPhon struct {
	script   authorScript
	maxLen   int
	numVars  int
	variants [4]phonVariantBag
}

func precomputePhonSurface(raw string) (precomputedPhon, bool) {
	sc := detectAuthorScript(raw)
	if sc == scriptUnknown {
		return precomputedPhon{}, false
	}
	var (
		out   precomputedPhon
		seen  [4][]string
		nSeen int
	)
	out.script = sc
	addVariant := func(toks []string) {
		if len(toks) < 2 || nSeen >= len(out.variants) {
			return
		}
		for i := 0; i < nSeen; i++ {
			if slices.Equal(seen[i], toks) {
				return
			}
		}
		seen[nSeen] = toks
		sorted := slices.Clone(toks)
		slices.Sort(sorted)
		out.variants[nSeen] = phonVariantBag{tokLen: len(toks), sorted: sorted}
		if len(toks) > out.maxLen {
			out.maxLen = len(toks)
		}
		nSeen++
	}
	addVariant(bangumi.PhoneticSkeletonTokens(raw, false))
	if (sc & scriptHan) != 0 {
		addVariant(bangumi.PhoneticSkeletonTokens(raw, true))
		addVariant(bangumi.PhoneticSkeletonTokensJP(raw, false))
		addVariant(bangumi.PhoneticSkeletonTokensJP(raw, true))
	}
	if nSeen == 0 {
		return precomputedPhon{}, false
	}
	out.numVars = nSeen
	return out, true
}

func multisetSortedF1(a, b []string) float64 {
	lenA, lenB := len(a), len(b)
	if lenA == 0 || lenB == 0 {
		return 0
	}
	i, j, inter := 0, 0, 0
	for i < lenA && j < lenB {
		if a[i] == b[j] {
			inter++
			i++
			j++
		} else if a[i] < b[j] {
			i++
		} else {
			j++
		}
	}
	if inter == 0 {
		return 0
	}
	return float64(2*inter) / float64(lenA+lenB)
}

func multisetUnsortedF1(a, b []string) float64 {
	ca := slices.Clone(a)
	cb := slices.Clone(b)
	slices.Sort(ca)
	slices.Sort(cb)
	return multisetSortedF1(ca, cb)
}

func precomputedPhonF1WithMinSyls(a, b precomputedPhon) (bestF1 float64, bestMinSyls int) {
	for i := 0; i < a.numVars; i++ {
		va := a.variants[i]
		for j := 0; j < b.numVars; j++ {
			vb := b.variants[j]
			f1 := multisetSortedF1(va.sorted, vb.sorted)
			ms := min(va.tokLen, vb.tokLen)
			if f1 > bestF1 || (f1 == bestF1 && ms > bestMinSyls) {
				bestF1, bestMinSyls = f1, ms
			}
		}
	}
	return bestF1, bestMinSyls
}

func precomputedPhonF1(a, b precomputedPhon) float64 {
	f1, _ := precomputedPhonF1WithMinSyls(a, b)
	return f1
}

func computeCrossScriptPhoneticTitleF1(qCores []precomputedPhon, candCores []string) (bestF1 float64, bestMinSyls int) {
	if len(qCores) == 0 || len(candCores) == 0 {
		return 0, 0
	}
	for _, cCore := range candCores {
		cCore = strings.TrimSpace(cCore)
		cScript := detectAuthorScript(cCore)
		if cCore == "" || cScript == scriptUnknown {
			continue
		}
		if !slices.ContainsFunc(qCores, func(qc precomputedPhon) bool { return hasCrossScriptPair(qc.script, cScript) }) {
			continue
		}
		cp, ok := precomputePhonSurface(cCore)
		if !ok {
			continue
		}
		for i := range qCores {
			if !hasCrossScriptPair(qCores[i].script, cp.script) {
				continue
			}
			f1, ms := precomputedPhonF1WithMinSyls(qCores[i], cp)
			if f1 > bestF1 || (f1 == bestF1 && ms > bestMinSyls) {
				bestF1, bestMinSyls = f1, ms
			}
		}
	}
	return bestF1, bestMinSyls
}

func isStrongPhoneticTitleMatch(f1 float64, minSyls int) bool {
	return (minSyls >= 4 && f1 >= 0.72) || (minSyls == 3 && f1 >= 0.85) || (minSyls == 2 && f1 >= 0.99)
}

func pickGalleryCECore(titleCores []string, fallbackTitle, fallbackJPN string) string {
	for _, c := range titleCores {
		if trimmed := strings.TrimSpace(c); trimmed != "" {
			return trimmed
		}
	}
	return firstNonEmpty(strings.TrimSpace(fallbackJPN), strings.TrimSpace(fallbackTitle))
}

func clampUnitScore(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }

func cmpBoolDesc(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

type galleryRerankStage1 struct {
	loadedIdx                                                     int
	baseScore, preScore, rawTarget, phonTitleF1, loClamp, hiClamp float64
	corroborated, hasAnyCrossEvidence                             bool
	creatorMatched, parodyMatched, characterMatched               bool
	ceCore                                                        string
}

func runGalleryCrossLingualCE(plan sidecarSearchPlan, qEnt galleryQueryEntities, loaded []loadedGalleryRow, stage1 []galleryRerankStage1, bestPreScore float64) map[int]float64 {
	contenders := make([]int, 0, min(len(stage1), galleryCrossLingualMaxCE))
	for i := range stage1 {
		if stage1[i].ceCore != "" && stage1[i].preScore >= bestPreScore-galleryCrossLingualCEWindow {
			contenders = append(contenders, i)
		}
	}
	if len(contenders) > galleryCrossLingualMaxCE {
		slices.SortFunc(contenders, func(a, b int) int {
			ea, eb := &stage1[a], &stage1[b]
			la, lb := &loaded[ea.loadedIdx], &loaded[eb.loadedIdx]
			return cmp.Or(cmp.Compare(eb.preScore, ea.preScore), cmp.Compare(lb.g.rating, la.g.rating), cmp.Compare(lb.g.gid, la.g.gid))
		})
		contenders = contenders[:galleryCrossLingualMaxCE]
	}
	signals := make(map[int]float64, len(contenders))
	if len(contenders) == 0 {
		return signals
	}
	primaryRaw := firstNonEmpty(qEnt.titleCores...)
	if primaryRaw == "" && len(plan.rawInputs) > 0 {
		primaryRaw = plan.rawInputs[0]
	}
	eng := bangumi.DefaultMicroEngine()
	if primaryRaw == "" || eng == nil || !eng.HasCrossEncoder() {
		return signals
	}
	ceQuery := eng.PrepareCrossEncoderQuery(primaryRaw)
	if ceQuery == nil {
		return signals
	}
	for _, s1Idx := range contenders {
		ev := &stage1[s1Idx]
		ceRes := eng.ScoreCrossEncoderV2(ceQuery, ev.ceCore, 0, 1.0)
		ceSig := 0.06 * math.Tanh((ceRes.CrossLexPhonDelta-0.5*ceRes.UnalignedTailPen)/3.0)
		if ceSig > 0 && ev.baseScore < 0.45 && ev.phonTitleF1 < 0.45 && !ev.creatorMatched && !ev.parodyMatched && !ev.characterMatched {
			ceSig = 0
		}
		signals[s1Idx] = ceSig
	}
	return signals
}

// applyGalleryCrossLingualRerank computes three orthogonal pure-memory signals
// (EhTagTranslation bilingual entity alignment, 48-phoneme cross-script skeleton F1,
// and bounded MASM-CE v2 cross-encoder tie-breaking) over at most Top 24 eligible
// fuzzy gallery_v1 candidates in < 2 ms.
func applyGalleryCrossLingualRerank(
	plan sidecarSearchPlan,
	dict *TagDictionary,
	loaded []loadedGalleryRow,
	tagEntitiesByGID map[int64]galleryTagEntities,
	bridgedIDs map[string]struct{},
	queryIsChapterInMagazine bool,
	hits map[string]SearchMatch,
) {
	if len(loaded) == 0 {
		return
	}
	eligible := make([]int, 0, min(len(loaded), galleryCrossLingualMaxCandidates))
	for i := range loaded {
		item := &loaded[i]
		g := &item.g
		if g.tier != matchTierFuzzy || g.issueConflict || g.authorConflict || (queryIsChapterInMagazine && g.isAnthology) {
			continue
		}
		if item.parenOnlyHit && (g.isAnthology || plan.hasQueryIssue || sharesKey(plan.parenContextKeys, g.cores) || !g.authorMatched) {
			continue
		}
		eligible = append(eligible, i)
	}
	if len(eligible) == 0 {
		return
	}

	slices.SortFunc(eligible, func(a, b int) int {
		la, lb := &loaded[a], &loaded[b]
		_, ba := bridgedIDs[la.id]
		_, bb := bridgedIDs[lb.id]
		return cmp.Or(
			cmpBoolDesc(ba || la.g.authorMatched, bb || lb.g.authorMatched),
			cmp.Compare(hits[lb.id].Score, hits[la.id].Score),
			cmpBoolDesc(la.g.active, lb.g.active),
			cmp.Compare(lb.g.rating, la.g.rating),
			cmp.Compare(lb.g.gid, la.g.gid),
		)
	})
	if len(eligible) > galleryCrossLingualMaxCandidates {
		eligible = eligible[:galleryCrossLingualMaxCandidates]
	}

	qEnt := extractGalleryQueryEntities(plan, dict)
	queryVolNum, hasQueryVolNum := extractGalleryTrailingVolumeNum(qEnt.titleCores...)
	qPhonCores := make([]precomputedPhon, 0, len(qEnt.phonQueryCores))
	for _, qc := range qEnt.phonQueryCores {
		if qp, ok := precomputePhonSurface(qc); ok {
			qPhonCores = append(qPhonCores, qp)
		}
	}
	qParenPhons := make([]precomputedPhon, 0, len(plan.parenContextRaw))
	for _, pc := range plan.parenContextRaw {
		if pp, ok := precomputePhonSurface(pc); ok && pp.maxLen >= 3 {
			qParenPhons = append(qParenPhons, pp)
		}
	}
	type candidateEntityEval struct {
		loadedIdx             int
		baseScore             float64
		creatorMatched        bool
		artistAndGroupMatched bool
		parodyMatched         bool
		charMatchCount        int
		characterMatched      bool
		hasCandChars          bool
	}
	parodyPhonCache := make(map[string]precomputedPhon, 8)
	evals := make([]candidateEntityEval, 0, len(eligible))
	hasPeerCharMatch := false
	for _, idx := range eligible {
		item := &loaded[idx]
		g := &item.g
		hit := hits[item.id]
		baseScore := hit.Score
		ent := tagEntitiesByGID[g.gid]

		creatorMatched := g.authorMatched
		artistAndGroupMatched := false
		if !g.isAnthology {
			if creatorMatched && len(ent.artists) > 0 && len(ent.groups) > 0 {
				artistAndGroupMatched = matchesCreatorTagSet(plan.authorKeys, qEnt.creatorRevKeys, ent.artists, "artist", dict) &&
					matchesCreatorTagSet(plan.authorKeys, qEnt.creatorRevKeys, ent.groups, "group", dict)
			} else if !creatorMatched && len(plan.authorKeys) == 0 && len(qEnt.unbracketedCreators) > 0 &&
				matchesCreatorTagSet(nil, qEnt.unbracketedCreators, ent.allCreators, "", dict) {
				creatorMatched, g.authorMatched = true, true
			}
		}

		parodyMatched, parodyConflict := evaluateGalleryParodyAlignment(plan, qEnt, qParenPhons, parodyPhonCache, ent.parodies, dict)
		volConflict := false
		if hasQueryVolNum {
			if candVolNum, hasCandVol := extractGalleryTrailingVolumeNum(item.titleCores...); hasCandVol && candVolNum != queryVolNum {
				volConflict = true
			}
		}
		if parodyConflict || volConflict {
			if parodyConflict {
				g.parodyConflict = true
			}
			if volConflict {
				g.issueConflict = true
				hit.issueConflict = true
			}
			g.crossLingualCorroborated, g.crossLingualBoost = false, -0.35
			penalized := min(max(0.10, baseScore-0.35), 0.45)
			if !g.active {
				penalized = max(0.0, penalized-0.01)
			}
			hit.Score = penalized
			gCopy := *g
			hit.gallery = &gCopy
			hits[item.id] = hit
			continue
		}

		charMatchCount := countGalleryCharacterMatches(plan, qEnt, ent.characters, dict)
		characterMatched := charMatchCount > 0
		if creatorMatched && parodyMatched && characterMatched {
			hasPeerCharMatch = true
		}
		evals = append(evals, candidateEntityEval{
			loadedIdx:             idx,
			baseScore:             baseScore,
			creatorMatched:        creatorMatched,
			artistAndGroupMatched: artistAndGroupMatched,
			parodyMatched:         parodyMatched,
			charMatchCount:        charMatchCount,
			characterMatched:      characterMatched,
			hasCandChars:          len(ent.characters) > 0,
		})
	}

	stage1 := make([]galleryRerankStage1, 0, len(evals))
	bestPreScore := 0.0
	for i := range evals {
		ev := &evals[i]
		item := &loaded[ev.loadedIdx]
		characterMismatch := !ev.characterMatched && ev.hasCandChars &&
			(len(qEnt.explicitCharacterRaws) > 0 || (hasPeerCharMatch && ev.creatorMatched && ev.parodyMatched))

		phonTitleF1, phonMinSyls := computeCrossScriptPhoneticTitleF1(qPhonCores, item.titleCores)
		strongPhonTitle := isStrongPhoneticTitleMatch(phonTitleF1, phonMinSyls)
		moderatePhonTitle := phonMinSyls >= 3 && phonTitleF1 >= 0.55

		if item.parenOnlyHit && !(ev.creatorMatched && (ev.parodyMatched || ev.characterMatched || strongPhonTitle)) {
			continue
		}

		rawTarget, loClamp, hiClamp, corroborated := calibrateCrossLingualScore(
			ev.baseScore, len(plan.authorKeys) == 0,
			ev.creatorMatched, ev.artistAndGroupMatched, ev.parodyMatched, ev.characterMatched, characterMismatch,
			ev.charMatchCount, phonTitleF1, strongPhonTitle, moderatePhonTitle,
		)
		hasAnyCrossEvidence := ev.creatorMatched || ev.parodyMatched || ev.characterMatched || strongPhonTitle || moderatePhonTitle
		preTarget := clampUnitScore(rawTarget, loClamp, hiClamp)
		preScore := ev.baseScore
		if corroborated && ev.baseScore < 0.95 && preTarget > ev.baseScore {
			preScore = preTarget
		} else if !corroborated && hasAnyCrossEvidence && ev.baseScore < 0.95 && preTarget > ev.baseScore {
			preScore = min(preTarget, 0.71)
		}
		bestPreScore = max(bestPreScore, preScore)

		stage1 = append(stage1, galleryRerankStage1{
			loadedIdx: ev.loadedIdx, baseScore: ev.baseScore, preScore: preScore, rawTarget: rawTarget,
			corroborated: corroborated, hasAnyCrossEvidence: hasAnyCrossEvidence,
			creatorMatched: ev.creatorMatched, parodyMatched: ev.parodyMatched, characterMatched: ev.characterMatched,
			phonTitleF1: phonTitleF1, loClamp: loClamp, hiClamp: hiClamp,
			ceCore: pickGalleryCECore(item.titleCores, item.title, item.titleJPN),
		})
	}
	if len(stage1) == 0 {
		return
	}

	ceSignals := runGalleryCrossLingualCE(plan, qEnt, loaded, stage1, bestPreScore)

	for i := range stage1 {
		ev := &stage1[i]
		item := &loaded[ev.loadedIdx]
		g := &item.g
		hit := hits[item.id]
		ceSignal := ceSignals[i]
		target := clampUnitScore(ev.rawTarget+ceSignal, ev.loClamp, ev.hiClamp)

		newScore := ev.baseScore
		switch {
		case ev.corroborated:
			if ev.baseScore < 0.95 && target > ev.baseScore {
				newScore = target
			}
			g.crossLingualCorroborated = true
		case ev.hasAnyCrossEvidence:
			if ev.baseScore < 0.95 && target > ev.baseScore {
				newScore = min(target, 0.71)
			}
		case ceSignal < 0 && ev.baseScore < 0.92:
			newScore = max(0.10, ev.baseScore+ceSignal)
		}
		if !g.active && newScore > ev.baseScore {
			newScore = max(0.0, newScore-0.01)
		}
		g.crossLingualBoost = newScore - ev.baseScore
		hit.Score = newScore
		gCopy := *g
		hit.gallery = &gCopy
		hits[item.id] = hit
	}
}

func calibrateCrossLingualScore(
	baseScore float64,
	queryHasNoAuthor bool,
	creatorMatched, artistAndGroupMatched, parodyMatched, characterMatched, characterMismatch bool,
	charMatchCount int,
	phonTitleF1 float64,
	strongPhonTitle, moderatePhonTitle bool,
) (rawTarget, loClamp, hiClamp float64, corroborated bool) {
	switch {
	case creatorMatched && parodyMatched && characterMatched:
		rawTarget = 0.84 + min(0.03, 0.015*float64(charMatchCount-1)) + 0.04*phonTitleF1
		if artistAndGroupMatched {
			rawTarget += 0.015
		}
		return rawTarget, 0.82, galleryCrossLingualMaxScore, true
	case creatorMatched && strongPhonTitle:
		rawTarget = 0.79 + 0.08*clampUnitScore((phonTitleF1-0.72)/0.28, 0, 1)
		if parodyMatched {
			rawTarget += 0.03
		}
		if characterMatched {
			rawTarget += 0.02
		}
		if artistAndGroupMatched {
			rawTarget += 0.01
		}
		return rawTarget, galleryCrossLingualAutoMatchMin, galleryCrossLingualMaxScore, true
	case creatorMatched && characterMatched:
		rawTarget = 0.80 + min(0.03, 0.015*float64(charMatchCount-1)) + 0.04*phonTitleF1
		if artistAndGroupMatched {
			rawTarget += 0.015
		}
		return rawTarget, 0.79, 0.87, true
	case creatorMatched && parodyMatched && !characterMismatch:
		rawTarget = 0.79 + 0.04*phonTitleF1
		if artistAndGroupMatched {
			rawTarget += 0.02
		}
		return rawTarget, galleryCrossLingualAutoMatchMin, 0.85, true
	case !creatorMatched && queryHasNoAuthor && parodyMatched && characterMatched && strongPhonTitle:
		return 0.78 + 0.06*clampUnitScore((phonTitleF1-0.72)/0.28, 0, 1), galleryCrossLingualAutoMatchMin, 0.86, true
	case creatorMatched && parodyMatched && characterMismatch:
		return 0.64 + 0.04*phonTitleF1, 0.25, 0.70, false
	case parodyMatched && characterMatched:
		return 0.66 + 0.04*phonTitleF1, 0.25, 0.71, false
	case strongPhonTitle:
		return 0.62 + 0.08*clampUnitScore((phonTitleF1-0.72)/0.28, 0, 1), 0.25, 0.71, false
	case creatorMatched:
		return 0.46 + 0.14*phonTitleF1, 0.25, 0.68, false
	case parodyMatched || characterMatched:
		return 0.40 + 0.14*phonTitleF1, 0.25, 0.62, false
	case moderatePhonTitle:
		return 0.42 + 0.16*phonTitleF1, 0.25, 0.64, false
	default:
		return baseScore, 0.10, 0.91, false
	}
}

func matchesCreatorTagSet(queryAuthorKeys []string, queryRevKeys map[string]struct{}, candTags []string, ns string, dict *TagDictionary) bool {
	hasKey := func(k string) bool {
		if k == "" {
			return false
		}
		if slices.Contains(queryAuthorKeys, k) {
			return true
		}
		_, ok := queryRevKeys[k]
		return ok
	}
	namespaces := []string{ns}
	if ns == "" {
		namespaces = []string{"artist", "group"}
	}
	for _, raw := range candTags {
		if hasKey(cjk.ExactTitleKey(raw)) {
			return true
		}
		if dict == nil {
			continue
		}
		for _, tryNS := range namespaces {
			if clean, ok := dict.LookupClean(tryNS, raw); ok && hasKey(cjk.ExactTitleKey(clean)) {
				return true
			}
		}
	}
	return false
}

func queryMatchesEntityKey(plan sidecarSearchPlan, qEnt galleryQueryEntities, key string, allowCoreSubstr bool) bool {
	if key == "" {
		return false
	}
	if slices.Contains(plan.parenContextKeys, key) {
		return true
	}
	if _, ok := qEnt.chunkKeys[key]; ok {
		return true
	}
	if allowCoreSubstr {
		for _, qCoreKey := range qEnt.rawCoreKeys {
			if strings.Contains(qCoreKey, key) {
				return true
			}
		}
	}
	return false
}

func queryMatchesParenEntityKey(plan sidecarSearchPlan, qEnt galleryQueryEntities, key string) bool {
	if key == "" {
		return false
	}
	if slices.Contains(plan.parenContextKeys, key) {
		return true
	}
	_, ok := qEnt.parenChunkKeys[key]
	return ok
}

func evaluateGalleryParodyAlignment(
	plan sidecarSearchPlan,
	qEnt galleryQueryEntities,
	qParenPhons []precomputedPhon,
	parodyPhonCache map[string]precomputedPhon,
	candParodies []string,
	dict *TagDictionary,
) (matched bool, conflict bool) {
	if len(candParodies) == 0 {
		return false, false
	}
	var candSpecific []string
	candHasOriginal := false
	for _, p := range candParodies {
		p = strings.ToLower(strings.TrimSpace(p))
		if isOriginalParodyRaw(p) {
			candHasOriginal = true
		} else if !isGenericParodyRaw(p) {
			candSpecific = append(candSpecific, p)
		}
	}

	hasExplicitParody := len(qEnt.explicitParodyRaws) > 0 || qEnt.explicitHasOriginalParody
	for _, cp := range candSpecific {
		if _, ok := qEnt.explicitParodyRaws[cp]; ok {
			return true, false
		}
		if !hasExplicitParody {
			if _, ok := qEnt.softParodyRaws[cp]; ok {
				return true, false
			}
		}
		cpKey := cjk.ExactTitleKey(cp)
		if hasExplicitParody {
			if queryMatchesParenEntityKey(plan, qEnt, cpKey) {
				return true, false
			}
		} else if queryMatchesEntityKey(plan, qEnt, cpKey, false) {
			return true, false
		}
		if dict != nil {
			if clean, ok := dict.LookupClean("parody", cp); ok {
				if dk := cjk.ExactTitleKey(clean); utf8.RuneCountInString(dk) >= 2 {
					if hasExplicitParody {
						if queryMatchesParenEntityKey(plan, qEnt, dk) {
							return true, false
						}
					} else if queryMatchesEntityKey(plan, qEnt, dk, true) {
						return true, false
					}
				}
			}
		}
		if len(qParenPhons) > 0 {
			cpPhon, cached := parodyPhonCache[cp]
			if !cached {
				if p, ok := precomputePhonSurface(cp); ok && p.maxLen >= 3 {
					cpPhon = p
				}
				parodyPhonCache[cp] = cpPhon
			}
			if cpPhon.maxLen >= 3 {
				for i := range qParenPhons {
					if hasCrossScriptPair(qParenPhons[i].script, cpPhon.script) && precomputedPhonF1(qParenPhons[i], cpPhon) >= 0.85 {
						return true, false
					}
				}
			}
		}
	}

	if (len(qEnt.explicitParodyRaws) > 0 && (len(candSpecific) > 0 || candHasOriginal)) || (qEnt.explicitHasOriginalParody && len(candSpecific) > 0) {
		return false, true
	}
	return false, false
}

func countGalleryCharacterMatches(plan sidecarSearchPlan, qEnt galleryQueryEntities, candChars []string, dict *TagDictionary) int {
	matches := 0
	for _, ch := range candChars {
		ch = strings.ToLower(strings.TrimSpace(ch))
		if ch == "" {
			continue
		}
		if _, ok := qEnt.explicitCharacterRaws[ch]; ok {
			matches++
			continue
		}
		if _, ok := qEnt.softCharacterRaws[ch]; ok {
			matches++
			continue
		}
		if dict != nil {
			if clean, ok := dict.LookupClean("character", ch); ok {
				if dk := cjk.ExactTitleKey(clean); utf8.RuneCountInString(dk) >= 2 && queryMatchesEntityKey(plan, qEnt, dk, true) {
					matches++
					continue
				}
			}
		}
		if ck := cjk.ExactTitleKey(ch); utf8.RuneCountInString(ck) >= 3 && queryMatchesEntityKey(plan, qEnt, ck, false) {
			matches++
		}
	}
	return matches
}

// extractGalleryTrailingVolumeNum parses a standalone trailing part/volume ordinal
// (1..99, e.g. "Vol.1", "Part 2", "#3", "第2卷", or "Title 9") from gallery title cores
// so serialized cross-lingual doujinshi parts never auto-bind across mismatched volumes.
func extractGalleryTrailingVolumeNum(cores ...string) (int, bool) {
	for _, raw := range cores {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		s = strings.TrimRightFunc(s, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(".,!?;:：~～-_!！?？", r)
		})
		if s == "" {
			continue
		}
		// Optional trailing CJK volume/part unit ("第2卷", "3话").
		for _, suf := range []string{"卷", "册", "冊", "话", "話", "集", "部", "章"} {
			if strings.HasSuffix(s, suf) {
				s = strings.TrimSpace(strings.TrimSuffix(s, suf))
				break
			}
		}
		end := len(s)
		start := end
		for start > 0 && s[start-1] >= '0' && s[start-1] <= '9' {
			start--
		}
		digits := s[start:end]
		if len(digits) == 0 || len(digits) > 2 {
			continue
		}
		// Require a clean prefix boundary (space, '.', '#', '-', '_', '第', or Vol/Part).
		if start == 0 {
			continue
		}
		prefix := s[:start]
		prevRune, _ := utf8.DecodeLastRuneInString(prefix)
		validBoundary := unicode.IsSpace(prevRune) || prevRune == '.' || prevRune == '#' || prevRune == '-' || prevRune == '_' || prevRune == '第'
		if !validBoundary {
			lp := strings.ToLower(prefix)
			for _, kw := range []string{"vol", "part", "pt", "ch", "ep", "no"} {
				if strings.HasSuffix(lp, kw) {
					beforeKw := lp[:len(lp)-len(kw)]
					if beforeKw == "" {
						validBoundary = true
					} else {
						br, _ := utf8.DecodeLastRuneInString(beforeKw)
						if !unicode.IsLetter(br) && !unicode.IsDigit(br) {
							validBoundary = true
						}
					}
					break
				}
			}
		}
		if !validBoundary {
			continue
		}
		val := 0
		for i := 0; i < len(digits); i++ {
			val = val*10 + int(digits[i]-'0')
		}
		if val >= 1 && val <= 99 {
			return val, true
		}
	}
	return 0, false
}
