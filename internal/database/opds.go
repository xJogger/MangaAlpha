package database

import (
	"context"
	"database/sql"
	"fmt"
)

func (s *Store) SeriesRowIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return s.tableRowIDs(ctx, "series", ids)
}

func (s *Store) BookRowIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return s.tableRowIDs(ctx, "books", ids)
}

func (s *Store) LibraryRowIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return s.tableRowIDs(ctx, "libraries", ids)
}

func (s *Store) CollectionRowIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return s.tableRowIDs(ctx, "collections", ids)
}

func (s *Store) tableRowIDs(ctx context.Context, table string, ids []string) (map[string]int64, error) {
	out := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var queryTpl string
	switch table {
	case "series":
		queryTpl = `SELECT id, rowid FROM series WHERE id IN (?...)`
	case "books":
		queryTpl = `SELECT id, rowid FROM books WHERE id IN (?...)`
	case "libraries":
		queryTpl = `SELECT id, rowid FROM libraries WHERE id IN (?...)`
	case "collections":
		queryTpl = `SELECT id, rowid FROM collections WHERE id IN (?...)`
	default:
		return nil, fmt.Errorf("unsupported table %q", table)
	}
	unique := cleanStringSliceCaseSensitive(ids)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(queryTpl, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var rowID int64
				if err := rows.Scan(&id, &rowID); err != nil {
					return err
				}
				out[id] = rowID
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) SeriesByRowID(ctx context.Context, rowID int64) (Series, error) {
	if rowID <= 0 {
		return Series{}, sql.ErrNoRows
	}
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM series WHERE rowid=?`, rowID).Scan(&id); err != nil {
		return Series{}, err
	}
	return s.SeriesByID(ctx, id)
}

func (s *Store) BookByRowID(ctx context.Context, rowID int64) (Book, error) {
	if rowID <= 0 {
		return Book{}, sql.ErrNoRows
	}
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM books WHERE rowid=?`, rowID).Scan(&id); err != nil {
		return Book{}, err
	}
	return s.BookByID(ctx, id)
}

func (s *Store) LibraryByRowID(ctx context.Context, rowID int64) (Library, error) {
	if rowID <= 0 {
		return Library{}, sql.ErrNoRows
	}
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM libraries WHERE rowid=?`, rowID).Scan(&id); err != nil {
		return Library{}, err
	}
	lib, err := s.LibraryBasic(ctx, id)
	if err != nil {
		return Library{}, err
	}
	if !lib.Enabled || lib.UnionParentID != "" {
		return Library{}, sql.ErrNoRows
	}
	if scope, ok := UserScopeFromContext(ctx); ok && !scope.DisplaysLibraryWithProvider(lib.ID, lib.ProviderType) {
		return Library{}, sql.ErrNoRows
	}
	return lib, nil
}

func (s *Store) CollectionByRowID(ctx context.Context, rowID int64) (Collection, error) {
	if rowID <= 0 {
		return Collection{}, sql.ErrNoRows
	}
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM collections WHERE rowid=?`, rowID).Scan(&id); err != nil {
		return Collection{}, err
	}
	return s.CollectionByID(ctx, id)
}

// SeriesBookOrdinals returns a stable 1-based ordinal for every book in a series
// ordered by natural ascending reading order (number_sort ASC, name ASC, id ASC).
// Used by OPDS Suwayomi chapter titles ("1 - Vol.01.cbz") so KOReader's chapter
// chooser identifies previous/next chapters accurately regardless of sort order or filters.
func (s *Store) SeriesBookOrdinals(ctx context.Context, seriesID string) (map[string]int, error) {
	out := make(map[string]int)
	if seriesID == "" {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT b.id
FROM books b
WHERE b.series_id=?
ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		idx++
		out[id] = idx
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// OnDeckBooksPage returns the next unread book for each visible series that has at
// least one completed book and no currently in-progress book, ordered by most recent
// completed activity. Driven from book_read_progress in a single CTE query plus a
// batched BooksByIDs fetch so large libraries stay fast without N+1 round-trips.
func (s *Store) OnDeckBooksPage(ctx context.Context, page, size int) ([]Book, int64, error) {
	if page < 0 {
		page = 0
	}
	size = ClampSeriesPageSize(size)
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return nil, 0, err
	}
	if len(enabledLibs) == 0 {
		return []Book{}, 0, nil
	}
	userID := UserIDFromContext(ctx)
	excludeNSFW := !s.ShowNSFW(ctx)
	offset := clampedPageOffset(page, size)
	args := make([]any, 0, len(enabledLibs)+4)
	args = append(args, userID)
	for _, id := range enabledLibs {
		args = append(args, id)
	}
	args = append(args, userID, size, offset)
	nsfwClause := ""
	if excludeNSFW {
		nsfwClause = ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	// Resolve visible candidate series with >=1 completed book and 0 in-progress books,
	// pick each series' first unread book via the covering idx_books_series_eff_number
	// index in one materialized pass, and return both the requested page of book IDs
	// and exact total count (even when offset >= total).
	//nolint:gosec // G202: nsfwClause is a hardcoded internal SQL literal; values bound via ?
	query := ExpandInPlaceholders(`
WITH candidate_series AS (
  SELECT p.series_id, MAX(p.updated_at) AS last_read_at
  FROM book_read_progress p
  JOIN series s ON s.id=p.series_id
  WHERE p.user_id=? AND s.library_id IN (?...)`+nsfwClause+`
  GROUP BY p.series_id
  HAVING SUM(CASE WHEN p.completed=1 THEN 1 ELSE 0 END) > 0
     AND SUM(CASE WHEN p.completed=0 THEN 1 ELSE 0 END) = 0
),
on_deck AS MATERIALIZED (
  SELECT
    c.series_id,
    c.last_read_at,
    (
      SELECT b.id
      FROM books b INDEXED BY idx_books_series_eff_number
      WHERE b.series_id=c.series_id
        AND NOT EXISTS (
          SELECT 1 FROM book_read_progress p2
          WHERE p2.user_id=? AND p2.book_id=b.id
        )
      ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC
      LIMIT 1
    ) AS book_id
  FROM candidate_series c
),
_total AS (
  SELECT COUNT(*) AS n FROM on_deck WHERE book_id IS NOT NULL
),
_page AS (
  SELECT book_id, last_read_at, series_id
  FROM on_deck
  WHERE book_id IS NOT NULL
  ORDER BY last_read_at DESC, series_id ASC
  LIMIT ? OFFSET ?
)
SELECT _page.book_id, _total.n
FROM _total
LEFT JOIN _page ON 1=1
ORDER BY _page.last_read_at DESC, _page.series_id ASC`, len(enabledLibs))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var total int64
	sliceIDs := make([]string, 0, size)
	for rows.Next() {
		var bid sql.NullString
		var n int64
		if err := rows.Scan(&bid, &n); err != nil {
			return nil, 0, err
		}
		total = n
		if bid.Valid && bid.String != "" {
			sliceIDs = append(sliceIDs, bid.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	_ = rows.Close()
	if total == 0 || len(sliceIDs) == 0 {
		return []Book{}, total, nil
	}

	byID, err := s.BooksByIDs(ctx, sliceIDs)
	if err != nil {
		return nil, 0, err
	}
	out := make([]Book, 0, len(sliceIDs))
	for _, bid := range sliceIDs {
		if book, ok := byID[bid]; ok {
			out = append(out, book)
		}
	}
	return out, total, nil
}
