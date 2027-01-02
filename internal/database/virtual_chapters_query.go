// Virtual chapter sibling navigation, unified flattened reader order, and
// 2A flattened series book queries with full filter and CJK folding parity.
// INVARIANT(§5.17)

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

// VirtualChapterFirstInBook returns the first virtual chapter (chapter_index ASC) of parentBookID.
func (s *Store) VirtualChapterFirstInBook(ctx context.Context, parentBookID string) (VirtualChapter, error) {
	return scanVirtualChapter(s.db.QueryRowContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE parent_book_id=?
ORDER BY chapter_index ASC LIMIT 1`, parentBookID))
}

// VirtualChapterLastInBook returns the last virtual chapter (chapter_index DESC) of parentBookID.
func (s *Store) VirtualChapterLastInBook(ctx context.Context, parentBookID string) (VirtualChapter, error) {
	return scanVirtualChapter(s.db.QueryRowContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE parent_book_id=?
ORDER BY chapter_index DESC LIMIT 1`, parentBookID))
}

// NextBookOrVirtualChapter resolves the next reading item across physical books and parsed virtual packs.
func (s *Store) NextBookOrVirtualChapter(ctx context.Context, current BookOrVirtualChapterTarget) (BookOrVirtualChapterTarget, error) {
	if current.VirtualChapter != nil {
		vc, err := scanVirtualChapter(s.db.QueryRowContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE parent_book_id=? AND chapter_index>?
ORDER BY chapter_index ASC LIMIT 1`, current.Book.ID, current.VirtualChapter.ChapterIndex))
		if err == nil {
			return BookOrVirtualChapterTarget{Book: current.Book, VirtualChapter: &vc}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return BookOrVirtualChapterTarget{}, err
		}
	}
	nextPhys, err := s.NextBookInSeries(ctx, current.Book)
	if err != nil {
		return BookOrVirtualChapterTarget{}, err
	}
	if NormalizeVirtualChaptersState(nextPhys.VirtualChaptersState) == VirtualChaptersStateParsed {
		if firstVC, vErr := s.VirtualChapterFirstInBook(ctx, nextPhys.ID); vErr == nil {
			return BookOrVirtualChapterTarget{Book: nextPhys, VirtualChapter: &firstVC}, nil
		}
	}
	return BookOrVirtualChapterTarget{Book: nextPhys}, nil
}

// PreviousBookOrVirtualChapter resolves the previous reading item across physical books and parsed virtual packs.
func (s *Store) PreviousBookOrVirtualChapter(ctx context.Context, current BookOrVirtualChapterTarget) (BookOrVirtualChapterTarget, error) {
	if current.VirtualChapter != nil {
		vc, err := scanVirtualChapter(s.db.QueryRowContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE parent_book_id=? AND chapter_index<?
ORDER BY chapter_index DESC LIMIT 1`, current.Book.ID, current.VirtualChapter.ChapterIndex))
		if err == nil {
			return BookOrVirtualChapterTarget{Book: current.Book, VirtualChapter: &vc}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return BookOrVirtualChapterTarget{}, err
		}
	}
	prevPhys, err := s.PreviousBookInSeries(ctx, current.Book)
	if err != nil {
		return BookOrVirtualChapterTarget{}, err
	}
	if NormalizeVirtualChaptersState(prevPhys.VirtualChaptersState) == VirtualChaptersStateParsed {
		if lastVC, vErr := s.VirtualChapterLastInBook(ctx, prevPhys.ID); vErr == nil {
			return BookOrVirtualChapterTarget{Book: prevPhys, VirtualChapter: &lastVC}, nil
		}
	}
	return BookOrVirtualChapterTarget{Book: prevPhys}, nil
}

func (s *Store) priorFlattenedBookCount(
	ctx context.Context,
	seriesID, libraryID string,
	numberSort float64,
	name, bookID string,
) (int, error) {
	var priorCount int
	err := s.db.QueryRowContext(ctx, `
SELECT coalesce(sum(CASE WHEN virtual_chapters_state='parsed' AND virtual_chapters_count>0 THEN virtual_chapters_count ELSE 1 END), 0)
FROM books
WHERE series_id=? AND library_id=?
  AND (effective_number_sort, name COLLATE NOCASE, id) < (?, ?, ?)`,
		seriesID, libraryID, numberSort, name, bookID,
	).Scan(&priorCount)
	return priorCount, err
}

// BookReaderOrder computes the 1-based reading order of a physical book in its series's
// 2A flattened stream, accounting for any preceding parsed virtual chapter packs.
func (s *Store) BookReaderOrder(ctx context.Context, book Book) (int, error) {
	priorCount, err := s.priorFlattenedBookCount(ctx, book.SeriesID, book.LibraryID, book.NumberSort, book.Name, book.ID)
	if err != nil {
		return 0, err
	}
	return priorCount + 1, nil
}

// VirtualChapterReaderOrder computes the 1-based reading order of a virtual chapter in its series.
func (s *Store) VirtualChapterReaderOrder(ctx context.Context, target VirtualChapterWithParent) (int, error) {
	priorCount, err := s.priorFlattenedBookCount(
		ctx, target.Parent.SeriesID, target.Parent.LibraryID,
		target.Parent.NumberSort, target.Parent.Name, target.Parent.ID,
	)
	if err != nil {
		return 0, err
	}
	return priorCount + target.Chapter.ChapterIndex, nil
}

type flatSeriesRowRef struct {
	bookID     string
	vcID       string
	hasProg    bool
	progPage   int
	progDone   bool
	progReadAt string
	progUpdAt  string
}

// SeriesFlattenedBooksPage returns a paginated 2A flattened book/virtual-chapter list for seriesID,
// maintaining filter and CJK folding parity with BooksPage.
func (s *Store) SeriesFlattenedBooksPage(
	ctx context.Context,
	seriesID string,
	q BookQuery,
) ([]FlattenedSeriesBookItem, int64, error) {
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampBookPageSize(q.Size)
	if q.Empty {
		return []FlattenedSeriesBookItem{}, 0, nil
	}
	series, err := s.SeriesByID(ctx, seriesID)
	if errors.Is(err, sql.ErrNoRows) {
		return []FlattenedSeriesBookItem{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if matched, err := s.seriesMatchesFlattenedPreFilters(ctx, series, q); err != nil || !matched {
		return []FlattenedSeriesBookItem{}, 0, err
	}

	userID := UserIDFromContext(ctx)
	whereClause, filterArgs, empty := buildFlattenedSeriesFilterSQL(q, userID)
	if empty {
		return []FlattenedSeriesBookItem{}, 0, nil
	}
	orderClause := buildFlattenedSeriesOrderSQL(q.Sort, q.Sorts)
	baseCTE := `
WITH _flat AS (
  SELECT b.id AS book_id, '' AS vc_id,
         b.effective_number_sort AS book_num, b.name AS book_name, b.id AS book_tie, 0 AS chap_idx,
         b.name AS item_name, coalesce(bm.title, '') AS book_title,
         b.sort_created_at AS sort_cre, b.sort_modified_at AS sort_mod,
         CASE WHEN p.book_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(p.page, 0) AS prog_page,
         coalesce(p.completed, 0) AS prog_done,
         coalesce(p.read_date, '') AS prog_read_at,
         coalesce(p.updated_at, '') AS prog_upd_at
  FROM books b
  LEFT JOIN book_metadata bm ON bm.book_id=b.id
  LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
  WHERE b.series_id=? AND b.virtual_chapters_state<>'parsed'
  UNION ALL
  SELECT b.id AS book_id, vc.id AS vc_id,
         b.effective_number_sort AS book_num, b.name AS book_name, b.id AS book_tie, vc.chapter_index AS chap_idx,
         vc.title AS item_name, coalesce(bm.title, '') AS book_title,
         b.sort_created_at AS sort_cre, b.sort_modified_at AS sort_mod,
         CASE WHEN vp.chapter_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(vp.page, 0) AS prog_page,
         coalesce(vp.completed, 0) AS prog_done,
         coalesce(vp.read_date, '') AS prog_read_at,
         coalesce(vp.updated_at, '') AS prog_upd_at
  FROM book_virtual_chapters vc
  JOIN books b ON b.id=vc.parent_book_id
  LEFT JOIN book_metadata bm ON bm.book_id=b.id
  LEFT JOIN virtual_chapter_progress vp ON vp.user_id=? AND vp.chapter_id=vc.id
  WHERE vc.series_id=? AND b.virtual_chapters_state='parsed'
)`
	baseArgs := []any{userID, series.ID, userID, series.ID}
	countArgs := append(append([]any{}, baseArgs...), filterArgs...)
	var total int64
	//nolint:gosec // G202: whereClause consists strictly of static SQL predicates; values bound via ?
	if err := s.db.QueryRowContext(ctx, baseCTE+` SELECT COUNT(*) FROM _flat JOIN books b ON b.id=_flat.book_id`+whereClause, countArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []FlattenedSeriesBookItem{}, 0, nil
	}
	limit := q.Size
	offset := clampedPageOffset(q.Page, q.Size)
	if q.Unpaged {
		limit = unpagedBooksLimit()
		offset = 0
	} else if q.Offset > 0 {
		offset = q.Offset
	}
	pageArgs := append(append([]any{}, countArgs...), limit, offset)
	//nolint:gosec // G202: whereClause and orderClause are constructed strictly from static allowlists
	refs, err := s.queryFlatSeriesRowRefs(ctx, baseCTE+`
SELECT _flat.book_id, _flat.vc_id, _flat.has_prog, _flat.prog_page, _flat.prog_done, _flat.prog_read_at, _flat.prog_upd_at
FROM _flat
JOIN books b ON b.id=_flat.book_id`+whereClause+` ORDER BY `+orderClause+` LIMIT ? OFFSET ?`, pageArgs)
	if err != nil {
		return nil, 0, err
	}
	items, err := s.hydrateFlattenedSeriesItems(ctx, refs)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Store) seriesMatchesFlattenedPreFilters(ctx context.Context, series Series, q BookQuery) (bool, error) {
	if scope, ok := UserScopeFromContext(ctx); ok && !q.DirectSeriesAccess && !scope.DisplaysLibrary(series.LibraryID) {
		return false, nil
	}
	if len(q.LibraryIDs) > 0 {
		reqLibs := cleanStringSliceCaseSensitive(q.LibraryIDs)
		if !slices.Contains(reqLibs, series.LibraryID) {
			return false, nil
		}
	}
	if q.OneShot != nil && series.EffectiveOneShot() != *q.OneShot {
		return false, nil
	}
	if len(q.Tags) > 0 {
		matched, err := s.seriesMatchesAnyTag(ctx, series.ID, q.Tags)
		if err != nil || !matched {
			return false, err
		}
	}
	if len(q.Authors) > 0 {
		matched, err := s.seriesMatchesAnyAuthor(ctx, series.ID, q.Authors)
		if err != nil || !matched {
			return false, err
		}
	}
	return true, nil
}

func (s *Store) seriesMatchesAnyTag(ctx context.Context, seriesID string, tags []string) (bool, error) {
	stPred, stArgs := buildExcludeTaxonomyPredicate("st.tag", tags)
	if stPred == "" {
		return false, nil
	}
	sbtPred, sbtArgs := buildExcludeTaxonomyPredicate("sbt.tag", tags)
	args := make([]any, 0, 2+len(stArgs)+len(sbtArgs))
	args = append(args, seriesID)
	args = append(args, stArgs...)
	args = append(args, seriesID)
	args = append(args, sbtArgs...)
	var matched int
	//nolint:gosec // G202: predicates come strictly from buildExcludeTaxonomyPredicate static templates
	err := s.db.QueryRowContext(ctx, `
SELECT CASE WHEN
  EXISTS (SELECT 1 FROM series_tags st WHERE st.series_id=? AND `+stPred+`)
  OR EXISTS (SELECT 1 FROM series_book_tags sbt WHERE sbt.series_id=? AND `+sbtPred+`)
THEN 1 ELSE 0 END`, args...).Scan(&matched)
	return matched != 0, err
}

func (s *Store) seriesMatchesAnyAuthor(ctx context.Context, seriesID string, authors []string) (bool, error) {
	pred, predArgs := buildExcludeTaxonomyPredicate("sa.name", authors)
	if pred == "" {
		return false, nil
	}
	args := make([]any, 0, 1+len(predArgs))
	args = append(args, seriesID)
	args = append(args, predArgs...)
	var matched int
	//nolint:gosec // G202: predicate comes strictly from buildExcludeTaxonomyPredicate static templates
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=? AND `+pred+`)`, args...).Scan(&matched)
	return matched != 0, err
}

func (s *Store) queryFlatSeriesRowRefs(ctx context.Context, query string, args []any) ([]flatSeriesRowRef, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make([]flatSeriesRowRef, 0)
	for rows.Next() {
		var r flatSeriesRowRef
		var hasInt, doneInt int
		if err := rows.Scan(&r.bookID, &r.vcID, &hasInt, &r.progPage, &doneInt, &r.progReadAt, &r.progUpdAt); err != nil {
			return nil, err
		}
		r.hasProg = hasInt != 0
		r.progDone = doneInt != 0
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

func (s *Store) hydrateFlattenedSeriesItems(ctx context.Context, refs []flatSeriesRowRef) ([]FlattenedSeriesBookItem, error) {
	if len(refs) == 0 {
		return []FlattenedSeriesBookItem{}, nil
	}
	bookIDs := make([]string, 0, len(refs))
	vcIDs := make([]string, 0)
	for _, r := range refs {
		bookIDs = append(bookIDs, r.bookID)
		if r.vcID != "" {
			vcIDs = append(vcIDs, r.vcID)
		}
	}
	booksByID, err := s.BooksByIDs(ctx, bookIDs)
	if err != nil {
		return nil, err
	}
	vcsByID, err := s.virtualChaptersByIDs(ctx, vcIDs)
	if err != nil {
		return nil, err
	}
	out := make([]FlattenedSeriesBookItem, 0, len(refs))
	for _, r := range refs {
		book, ok := booksByID[r.bookID]
		if !ok {
			continue
		}
		item := FlattenedSeriesBookItem{Book: book, HasProgress: r.hasProg}
		if r.vcID != "" {
			vc, vcOK := vcsByID[r.vcID]
			if !vcOK {
				continue
			}
			vcCopy := vc
			item.VirtualChapter = &vcCopy
		}
		if r.hasProg {
			targetID := r.bookID
			if r.vcID != "" {
				targetID = r.vcID
			}
			item.Progress = buildVirtualChapterProgressModel(targetID, r.progPage, boolInt(r.progDone), r.progReadAt, r.progUpdAt)
			item.Progress.SeriesID = book.SeriesID
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *Store) virtualChaptersByIDs(ctx context.Context, ids []string) (map[string]VirtualChapter, error) {
	unique := cleanStringSliceCaseSensitive(ids)
	out := make(map[string]VirtualChapter, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, idVal := range chunk {
			args[i] = idVal
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+virtualChapterSelectCols+` FROM book_virtual_chapters WHERE id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				vc, err := scanVirtualChapter(rows)
				if err != nil {
					return err
				}
				out[vc.ID] = vc
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func buildFlattenedSeriesFilterSQL(q BookQuery, userID string) (string, []any, bool) {
	var preds []string
	var args []any
	if len(q.ReadListIDs) > 0 {
		rids := cleanStringSliceCaseSensitive(q.ReadListIDs)
		preds = append(preds,
			`b.id IN (SELECT rb.book_id FROM readlist_books rb JOIN readlists r ON r.id=rb.readlist_id WHERE r.user_id=? AND rb.readlist_id IN `+Placeholders(len(rids))+`)`)
		args = append(args, userID)
		for _, rid := range rids {
			args = append(args, rid)
		}
	}
	if len(q.ReadStatus) > 0 {
		var statusPreds []string
		for _, raw := range q.ReadStatus {
			if p := flattenedReadStatusPredicate(raw); p != "" {
				statusPreds = append(statusPreds, p)
			}
		}
		if len(statusPreds) > 0 {
			preds = append(preds, "("+strings.Join(statusPreds, " OR ")+")")
		}
	}
	if kw := strings.TrimSpace(q.Search); kw != "" {
		sPred, sArgs := buildFlattenedSearchPredicate(kw)
		preds = append(preds, sPred)
		args = append(args, sArgs...)
	}
	if q.Filter != nil {
		fSQL, fArgs := compileFlattenedFilterNode(q.Filter, userID)
		if fSQL == "0" {
			return "", nil, true
		}
		if fSQL != "" && fSQL != "1" {
			preds = append(preds, "("+fSQL+")")
			args = append(args, fArgs...)
		}
	}
	if len(preds) == 0 {
		return "", nil, false
	}
	return " WHERE " + strings.Join(preds, " AND "), args, false
}

func flattenedReadStatusPredicate(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "UNREAD":
		return "_flat.has_prog=0"
	case "IN_PROGRESS":
		return "(_flat.has_prog=1 AND _flat.prog_done=0)"
	case "READ":
		return "(_flat.has_prog=1 AND _flat.prog_done=1)"
	default:
		return ""
	}
}

func buildFlattenedSearchPredicate(kw string) (string, []any) {
	like := "%" + escapeLike(kw) + "%"
	if folded := cjk.SearchKey(kw); folded != "" {
		return `(_flat.item_name LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(_flat.item_name, ?)
 OR _flat.book_name LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(_flat.book_name, ?)
 OR (_flat.book_title<>'' AND (_flat.book_title LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(_flat.book_title, ?))))`,
			[]any{like, folded, like, folded, like, folded}
	}
	return `(_flat.item_name LIKE ? ESCAPE '\' COLLATE NOCASE
 OR _flat.book_name LIKE ? ESCAPE '\' COLLATE NOCASE
 OR (_flat.book_title<>'' AND _flat.book_title LIKE ? ESCAPE '\' COLLATE NOCASE))`,
		[]any{like, like, like}
}

func compileFlattenedFilterNode(node *FilterNode, userID string) (string, []any) {
	if node == nil || node.ConstTrue {
		return "1", nil
	}
	if node.ConstFalse {
		return "0", nil
	}
	if len(node.AllOf) > 0 {
		return compileFlattenedFilterGroup(node.AllOf, " AND ", "0", "1", userID)
	}
	if len(node.AnyOf) > 0 {
		return compileFlattenedFilterGroup(node.AnyOf, " OR ", "1", "0", userID)
	}
	return compileFlattenedFilterLeaf(node, userID)
}

func compileFlattenedFilterGroup(children []FilterNode, joiner, shortCircuit, identity, userID string) (string, []any) {
	parts := make([]string, 0, len(children))
	var args []any
	for i := range children {
		sub, subArgs := compileFlattenedFilterNode(&children[i], userID)
		if sub == shortCircuit {
			return shortCircuit, nil
		}
		if sub == "" || sub == identity {
			continue
		}
		parts = append(parts, sub)
		args = append(args, subArgs...)
	}
	if len(parts) == 0 {
		return identity, nil
	}
	if len(parts) == 1 {
		return parts[0], args
	}
	return "(" + strings.Join(parts, joiner) + ")", args
}

func compileFlattenedFilterLeaf(node *FilterNode, userID string) (string, []any) {
	field := strings.ToLower(strings.TrimSpace(node.Field))
	op := strings.ToLower(strings.TrimSpace(node.Op))
	val := strings.TrimSpace(node.Value)
	switch field {
	case "readstatus":
		pred := flattenedReadStatusPredicate(val)
		if pred == "" {
			return "0", nil
		}
		if op == "isnot" {
			return "(NOT " + pred + ")", nil
		}
		if op == "is" || op == "" {
			return pred, nil
		}
		return "0", nil
	case "readdate":
		return compileFlattenedReadDateLeaf(op, val)
	case "title":
		return compileFlattenedTitleLeaf(op, val)
	case "tag":
		return compileFlattenedTagLeaf(op, val)
	case "author":
		return compileFlattenedAuthorLeaf(op, val, strings.TrimSpace(node.Role))
	default:
		return compileFilterLeaf(node, "book", userID)
	}
}

func compileFlattenedTagLeaf(op, val string) (string, []any) {
	if val == "" {
		if op == "isnot" {
			return "1", nil
		}
		return "0", nil
	}
	if op == "isnot" {
		excl, exclArgs := buildSeriesExcludeTagsClause("b.series_id", []string{val})
		if excl == "" {
			return "1", nil
		}
		return excl, exclArgs
	}
	if op != "is" && op != "" {
		return "0", nil
	}
	stPred, stArgs := buildExcludeTaxonomyPredicate("st.tag", []string{val})
	if stPred == "" {
		return "0", nil
	}
	sbtPred, sbtArgs := buildExcludeTaxonomyPredicate("sbt.tag", []string{val})
	args := append(stArgs, sbtArgs...)
	return `(EXISTS (SELECT 1 FROM series_tags st WHERE st.series_id=b.series_id AND ` + stPred +
		`) OR EXISTS (SELECT 1 FROM series_book_tags sbt WHERE sbt.series_id=b.series_id AND ` + sbtPred + `))`, args
}

func compileFlattenedAuthorLeaf(op, val, role string) (string, []any) {
	if val == "" && role == "" {
		if op == "isnot" {
			return "1", nil
		}
		return "0", nil
	}
	var expr string
	var args []any
	if role != "" {
		expr = "EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=b.series_id AND sa.role=? COLLATE NOCASE"
		args = append(args, role)
		if val != "" {
			pred, pArgs := buildExcludeTaxonomyPredicate("sa.name", []string{val})
			expr += " AND " + pred
			args = append(args, pArgs...)
		}
		expr += ")"
	} else {
		pred, pArgs := buildExcludeTaxonomyPredicate("sa.name", []string{val})
		if pred == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		expr = "EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=b.series_id AND " + pred + ")"
		args = pArgs
	}
	switch op {
	case "is", "":
		return expr, args
	case "isnot":
		return "(NOT " + expr + ")", args
	default:
		return "0", nil
	}
}

func compileFlattenedTitleLeaf(op, val string) (string, []any) {
	if op == "" {
		op = "is"
	}
	negate, baseOp := false, op
	switch op {
	case "isnot":
		negate, baseOp = true, "is"
	case "doesnotcontain":
		negate, baseOp = true, "contains"
	case "doesnotbeginwith":
		negate, baseOp = true, "beginswith"
	case "doesnotendwith":
		negate, baseOp = true, "endswith"
	}
	var expr string
	var args []any
	switch baseOp {
	case "is":
		expr = `(_flat.item_name=? COLLATE NOCASE OR _flat.book_name=? COLLATE NOCASE OR (_flat.book_title<>'' AND _flat.book_title=? COLLATE NOCASE))`
		args = []any{val, val, val}
	case "contains":
		if val == "" {
			if negate {
				return "0", nil
			}
			return "1", nil
		}
		expr, args = buildFlattenedSearchPredicate(val)
	case "beginswith", "endswith":
		if val == "" {
			if negate {
				return "0", nil
			}
			return "1", nil
		}
		like := escapeLike(val) + "%"
		if baseOp == "endswith" {
			like = "%" + escapeLike(val)
		}
		expr = `(_flat.item_name LIKE ? ESCAPE '\' COLLATE NOCASE OR _flat.book_name LIKE ? ESCAPE '\' COLLATE NOCASE OR (_flat.book_title<>'' AND _flat.book_title LIKE ? ESCAPE '\' COLLATE NOCASE))`
		args = []any{like, like, like}
	default:
		return "0", nil
	}
	if negate {
		return "(NOT " + expr + ")", args
	}
	return expr, args
}

func compileFlattenedReadDateLeaf(op, val string) (string, []any) {
	const tsExpr = `CASE WHEN _flat.has_prog=1 THEN strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(_flat.prog_read_at,''), _flat.prog_upd_at)) ELSE NULL END`
	switch op {
	case "isnull":
		return "_flat.has_prog=0", nil
	case "isnotnull":
		return "_flat.has_prog=1", nil
	case "after", "before", "is", "isnot":
		norm, dateOnly, ok := normalizeReadDateSQLValue(val)
		if !ok {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "after":
			return "(" + tsExpr + " > strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{norm}
		case "before":
			return "(" + tsExpr + " < strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{norm}
		case "is":
			if dateOnly {
				return "(substr(" + tsExpr + ", 1, 10) = ?)", []any{val}
			}
			return "(" + tsExpr + " = strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{norm}
		case "isnot":
			if dateOnly {
				return "(COALESCE(substr(" + tsExpr + ", 1, 10), '') <> ?)", []any{val}
			}
			return "(COALESCE(" + tsExpr + ", '') <> strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{norm}
		}
	}
	return "0", nil
}

func buildFlattenedSeriesOrderSQL(sortVal string, sorts []string) string {
	effective := normalizeCatalogSort(sortVal)
	if effective == "" && len(sorts) > 0 {
		effective = normalizeCatalogSort(sorts[0])
	}
	dir := sortDirection(effective)
	switch {
	case strings.HasPrefix(effective, "name"), strings.HasPrefix(effective, "metadata.title"):
		return fmt.Sprintf("_flat.item_name COLLATE NOCASE %s, _flat.chap_idx %s, _flat.book_tie %s", dir, dir, dir)
	case strings.HasPrefix(effective, "lastmodifieddate"):
		return fmt.Sprintf("_flat.sort_mod %s, _flat.book_num ASC, _flat.chap_idx ASC, _flat.book_tie ASC", dir)
	case strings.HasPrefix(effective, "createddate"):
		return fmt.Sprintf("_flat.sort_cre %s, _flat.book_num ASC, _flat.chap_idx ASC, _flat.book_tie ASC", dir)
	case strings.HasPrefix(effective, "readprogress.readdate"), strings.HasPrefix(effective, "readdate"):
		return fmt.Sprintf("_flat.prog_read_at %s, _flat.book_num ASC, _flat.chap_idx ASC, _flat.book_tie ASC", dir)
	case strings.HasPrefix(effective, "metadata.numbersort"), strings.HasPrefix(effective, "numbersort"):
		if dir == "DESC" {
			return "_flat.book_num DESC, _flat.book_name COLLATE NOCASE DESC, _flat.book_tie DESC, _flat.chap_idx DESC"
		}
		return "_flat.book_num ASC, _flat.book_name COLLATE NOCASE ASC, _flat.book_tie ASC, _flat.chap_idx ASC"
	default:
		return "_flat.book_num ASC, _flat.book_name COLLATE NOCASE ASC, _flat.book_tie ASC, _flat.chap_idx ASC"
	}
}
