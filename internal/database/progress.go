package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

func (s *Store) SeriesReadProgress(ctx context.Context, seriesID string) (SeriesReadProgress, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT b.effective_number_sort, CASE WHEN p.book_id IS NULL THEN 0 ELSE 1 END AS has_progress,
 coalesce(p.completed,0)
FROM books b
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
WHERE b.series_id=?
ORDER BY b.effective_number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC`, userID, seriesID)
	if err != nil {
		return SeriesReadProgress{}, err
	}
	defer rows.Close()

	var progress SeriesReadProgress
	continuous := true
	for rows.Next() {
		var numberSort float64
		var hasProgress, completed int
		if err := rows.Scan(&numberSort, &hasProgress, &completed); err != nil {
			return SeriesReadProgress{}, err
		}
		progress.BooksCount++
		progress.MaxNumberSort = numberSort
		switch {
		case hasProgress != 0 && completed != 0:
			progress.BooksReadCount++
			if continuous {
				progress.LastReadContinuousNumberSort = numberSort
			}
		case hasProgress != 0:
			progress.BooksInProgressCount++
			continuous = false
		default:
			continuous = false
		}
	}
	if err := rows.Err(); err != nil {
		return SeriesReadProgress{}, err
	}
	progress.BooksUnreadCount = progress.BooksCount -
		progress.BooksReadCount - progress.BooksInProgressCount
	return progress, nil
}

type SeriesDetailSummary struct {
	Size       int64
	Progress   SeriesReadProgress
	BookID     string
	Page       int
	InProgress bool
	Completed  bool
}

// SeriesDetailSummary computes the detail header without fetching volume DTOs.
func (s *Store) SeriesDetailSummary(ctx context.Context, seriesID string) (SeriesDetailSummary, error) {
	var summary SeriesDetailSummary
	series, err := s.seriesByIDDirect(ctx, seriesID, false, !s.ShowNSFW(ctx))
	if err != nil {
		return summary, err
	}
	err = s.db.QueryRowContext(ctx, seriesDetailSummaryQuery,
		UserIDFromContext(ctx), series.ID, series.LibraryID).
		Scan(&summary.Size, &summary.Progress.BooksCount, &summary.Progress.BooksReadCount,
			&summary.Progress.BooksInProgressCount, &summary.BookID, &summary.Page, &summary.InProgress, &summary.Completed)
	summary.Progress.BooksUnreadCount = summary.Progress.BooksCount -
		summary.Progress.BooksReadCount - summary.Progress.BooksInProgressCount
	if !summary.InProgress {
		summary.Page = 1
	}
	return summary, err
}

// Unary + keeps the library check as a filter while SQLite seeks by series.
const seriesDetailSummaryQuery = `
WITH scoped_books AS MATERIALIZED (
 SELECT b.id,b.name,b.size,b.effective_number_sort,p.completed,p.page,p.updated_at
 FROM books b
 LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
 WHERE b.series_id=? AND +b.library_id=?
), target AS (
 SELECT id,coalesce(page,0) AS page,coalesce(completed,0) AS done,
        coalesce(completed=0 AND page>0,0) AS active
 FROM scoped_books b
 ORDER BY active DESC,done ASC,CASE WHEN active THEN julianday(updated_at) END DESC,` + bookNumberOrder + `
 LIMIT 1
), totals AS (
 SELECT coalesce(sum(size),0) AS size,count(*) AS books,
        count(*) FILTER (WHERE completed=1) AS finished,
        count(*) FILTER (WHERE completed=0) AS in_progress
 FROM scoped_books
)
SELECT totals.size,totals.books,totals.finished,totals.in_progress,
       coalesce(target.id,''),coalesce(target.page,0),coalesce(target.active,0),coalesce(target.done,0)
FROM totals LEFT JOIN target ON 1`

func (s *Store) SeriesReadProgresses(
	ctx context.Context,
	seriesIDs []string,
) (map[string]SeriesReadProgress, error) {
	out := make(map[string]SeriesReadProgress, len(seriesIDs))
	if len(seriesIDs) == 0 {
		return out, nil
	}
	userID := UserIDFromContext(ctx)
	unique := cleanStringSliceCaseSensitive(seriesIDs)
	continuousMap := make(map[string]bool, len(unique))
	for _, id := range unique {
		continuousMap[id] = true
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		query := ExpandInPlaceholders(`
SELECT b.series_id, b.effective_number_sort,
 CASE WHEN p.book_id IS NULL THEN 0 ELSE 1 END AS has_progress,
 coalesce(p.completed,0)
FROM books b
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
WHERE b.series_id IN (?...)
ORDER BY b.series_id ASC,b.effective_number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC`, len(chunk))
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var seriesID string
				var numberSort float64
				var hasProgress, completed int
				if err := rows.Scan(&seriesID, &numberSort, &hasProgress, &completed); err != nil {
					return err
				}
				progress := out[seriesID]
				progress.BooksCount++
				progress.MaxNumberSort = numberSort
				switch {
				case hasProgress != 0 && completed != 0:
					progress.BooksReadCount++
					if continuousMap[seriesID] {
						progress.LastReadContinuousNumberSort = numberSort
					}
				case hasProgress != 0:
					progress.BooksInProgressCount++
					continuousMap[seriesID] = false
				default:
					continuousMap[seriesID] = false
				}
				out[seriesID] = progress
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	for id, progress := range out {
		progress.BooksUnreadCount = progress.BooksCount -
			progress.BooksReadCount - progress.BooksInProgressCount
		out[id] = progress
	}
	return out, nil
}

func tombstoneCutoffText() string {
	return time.Now().UTC().Add(-progressTombstoneRetention).Format(time.RFC3339Nano)
}

func (s *Store) DeleteSeriesReadProgress(ctx context.Context, seriesID string) error {
	userID := UserIDFromContext(ctx)
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	now := nowText()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
SELECT p.user_id,p.book_id,p.series_id,?
FROM book_read_progress p
WHERE p.user_id=? AND (p.series_id=? OR p.book_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id WHERE ub.series_id=?
))
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 deleted_at=excluded.deleted_at`, now, userID, seriesID, seriesID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress
WHERE user_id=? AND (series_id=? OR book_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id WHERE ub.series_id=?
))`, userID, seriesID, seriesID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText()); err != nil {
		return err
	}
	if err := deleteVirtualChaptersProgressForSeriesTx(ctx, tx, userID, seriesID, now); err != nil {
		return err
	}
	return mtx.Commit()
}

func (s *Store) MarkSeriesCompleted(ctx context.Context, seriesID string) error {
	userID := UserIDFromContext(ctx)
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	now := nowText()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,read_date,completed_at,updated_at)
SELECT ?,id,series_id,1,?,?,? FROM books WHERE series_id=?
UNION ALL
SELECT ?,sb.id,sb.series_id,1,?,?,?
FROM union_book_sources ubs
JOIN books ub ON ub.id=ubs.union_book_id AND ub.series_id=?
JOIN books sb ON sb.id=ubs.source_book_id
ON CONFLICT(user_id,book_id) DO UPDATE SET
 completed=1,read_date=excluded.read_date,completed_at=excluded.completed_at,updated_at=excluded.updated_at`,
		userID, now, now, now, seriesID, userID, now, now, now, seriesID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND (series_id=? OR book_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id WHERE ub.series_id=?
))`, userID, seriesID, seriesID); err != nil {
		return err
	}
	if err := markVirtualChaptersCompletedForSeriesTx(ctx, tx, userID, seriesID, now); err != nil {
		return err
	}
	return mtx.Commit()
}

func (s *Store) UpdateSeriesReadProgress(
	ctx context.Context,
	seriesID string,
	lastBookNumberSortRead float64,
) error {
	userID := UserIDFromContext(ctx)
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	now := nowText()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
SELECT p.user_id,p.book_id,p.series_id,?
FROM book_read_progress p
WHERE p.user_id=? AND p.book_id IN (
  SELECT b.id FROM books b
  WHERE b.series_id=? AND b.effective_number_sort>?
  UNION
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id
  WHERE ub.series_id=? AND ub.effective_number_sort>?
)
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 deleted_at=excluded.deleted_at`, now, userID, seriesID, lastBookNumberSortRead, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress
WHERE user_id=? AND book_id IN (
  SELECT b.id FROM books b
  WHERE b.series_id=? AND b.effective_number_sort>?
  UNION
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id
  WHERE ub.series_id=? AND ub.effective_number_sort>?
)`, userID, seriesID, lastBookNumberSortRead, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,read_date,completed_at,updated_at)
SELECT ?,b.id,b.series_id,1,?,?,?
FROM books b
WHERE b.series_id=? AND b.effective_number_sort<=?
UNION ALL
SELECT ?,sb.id,sb.series_id,1,?,?,?
FROM union_book_sources ubs
JOIN books ub ON ub.id=ubs.union_book_id AND ub.series_id=?
JOIN books sb ON sb.id=ubs.source_book_id
WHERE ub.effective_number_sort<=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=1,
 completed_at=excluded.completed_at,
 read_date=excluded.read_date,
 updated_at=excluded.updated_at`,
		userID, now, now, now, seriesID, lastBookNumberSortRead,
		userID, now, now, now, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND book_id IN (
  SELECT b.id FROM books b
  WHERE b.series_id=? AND b.effective_number_sort<=?
  UNION
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id
  WHERE ub.series_id=? AND ub.effective_number_sort<=?
)`, userID, seriesID, lastBookNumberSortRead, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText()); err != nil {
		return err
	}
	if err := syncVirtualChaptersForSeriesProgressTx(ctx, tx, userID, seriesID, lastBookNumberSortRead, now); err != nil {
		return err
	}
	return mtx.Commit()
}

func (s *Store) CompletedBookIDsBySeries(ctx context.Context, seriesID string) (map[string]bool, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT book_id FROM book_read_progress WHERE user_id=? AND series_id=? AND completed=1`, userID, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (s *Store) BookReadCompleted(ctx context.Context, bookID string) (bool, error) {
	userID := UserIDFromContext(ctx)
	var completed int
	err := s.db.QueryRowContext(ctx, `
SELECT completed FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, bookID).Scan(&completed)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return completed != 0, nil
}

func (s *Store) BookReadProgress(
	ctx context.Context,
	bookID string,
) (BookReadProgress, bool, error) {
	userID := UserIDFromContext(ctx)
	var progress BookReadProgress
	var completed int
	var page sql.NullInt64
	var readDate, completedAt, updatedAt sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT book_id,series_id,completed,page,read_date,completed_at,updated_at
FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, bookID).Scan(
		&progress.BookID, &progress.SeriesID, &completed,
		&page, &readDate, &completedAt, &updatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return BookReadProgress{}, false, nil
		}
		return BookReadProgress{}, false, err
	}
	progress.Completed = completed != 0
	if page.Valid {
		value := int(page.Int64)
		progress.Page = &value
	}
	progress.ReadDate = parseNullableTime(readDate)
	progress.CompletedAt = parseNullableTime(completedAt)
	progress.UpdatedAt = parseTime(updatedAt.String)
	return progress, true, nil
}

func (s *Store) BookReadProgresses(
	ctx context.Context,
	bookIDs []string,
) (map[string]BookReadProgress, error) {
	return s.bookReadProgresses(ctx, bookIDs, false)
}

// KoboBookReadProgresses includes reset timestamps for books without progress.
func (s *Store) KoboBookReadProgresses(ctx context.Context, bookIDs []string) (map[string]BookReadProgress, error) {
	return s.bookReadProgresses(ctx, bookIDs, true)
}

func (s *Store) bookReadProgresses(ctx context.Context, bookIDs []string, includeResets bool) (map[string]BookReadProgress, error) {
	out := map[string]BookReadProgress{}
	if len(bookIDs) == 0 {
		return out, nil
	}
	userID := UserIDFromContext(ctx)
	unique := cleanStringSliceCaseSensitive(bookIDs)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		query := ExpandInPlaceholders(`
SELECT book_id,series_id,completed,page,read_date,completed_at,updated_at
FROM book_read_progress WHERE user_id=? AND book_id IN (?...)`, len(chunk))
		args := make([]any, 0, 1+len(chunk))
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		if includeResets {
			query += ExpandInPlaceholders(`
UNION ALL
SELECT d.book_id,d.series_id,0,NULL,NULL,NULL,d.deleted_at
FROM book_read_progress_tombstones d WHERE d.user_id=? AND d.book_id IN (?...)
AND NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=d.user_id AND p.book_id=d.book_id)`, len(chunk))
			args = append(args, args...)
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var progress BookReadProgress
				var completed int
				var page sql.NullInt64
				var readDate, completedAt, updatedAt sql.NullString
				if err := rows.Scan(
					&progress.BookID, &progress.SeriesID, &completed,
					&page, &readDate, &completedAt, &updatedAt,
				); err != nil {
					return err
				}
				progress.Completed = completed != 0
				if page.Valid {
					value := int(page.Int64)
					progress.Page = &value
				}
				progress.ReadDate = parseNullableTime(readDate)
				progress.CompletedAt = parseNullableTime(completedAt)
				progress.UpdatedAt = parseTime(updatedAt.String)
				out[progress.BookID] = progress
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// BookReadProgressWriteResult describes the committed completion state and
// server timestamp of a single UpdateBookReadProgressWithResult write.
type BookReadProgressWriteResult struct {
	Completed      bool
	NewlyCompleted bool
	UpdatedAt      time.Time
}

func (s *Store) UpdateBookReadProgress(
	ctx context.Context,
	book Book,
	completed *bool,
	page *int,
) error {
	_, err := s.UpdateBookReadProgressWithResult(ctx, book, completed, page)
	return err
}

// UpdateBookReadProgressWithResult persists reading progress and returns the
// final completion status, whether the book newly transitioned to completed,
// and the server updated_at timestamp — avoiding extra BookReadCompleted reads.
func (s *Store) UpdateBookReadProgressWithResult(
	ctx context.Context,
	book Book,
	completed *bool,
	page *int,
) (BookReadProgressWriteResult, error) {
	userID := UserIDFromContext(ctx)
	var result BookReadProgressWriteResult
	err := s.writeBookProgress(ctx, "update book read progress", func(tx *sql.Tx) error {
		nowTime := time.Now().UTC()
		now := nowTime.Format(time.RFC3339Nano)
		if err := acceptBookProgressWrite(ctx, tx, userID, book.ID, now); err != nil {
			return err
		}
		// Use only persisted index metadata and prior completion state in one PK lookup.
		var pageCount int
		var seriesID string
		var prevCompletedInt int
		if err := tx.QueryRowContext(ctx, `
SELECT b.series_id,COALESCE(z.page_count,0),COALESCE(p.completed,0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
WHERE b.id=?`, userID, book.ID).Scan(&seriesID, &pageCount, &prevCompletedInt); err != nil {
			return err
		}
		var pageValue any
		completedValue := false
		if page != nil && *page > 0 {
			currentPage := *page
			if pageCount > 0 {
				currentPage = min(currentPage, pageCount)
				completedValue = currentPage == pageCount
			}
			pageValue = currentPage
		}
		if completed != nil {
			completedValue = *completed
			if page == nil && completedValue && pageCount > 0 {
				pageValue = pageCount
			}
		}
		completedInt := boolInt(completedValue)
		var completedAt any
		if completedValue {
			completedAt = now
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(
 user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at
) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=coalesce(excluded.page, book_read_progress.page),
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
			userID, book.ID, seriesID, completedInt, pageValue, now, completedAt, now); err != nil {
			return err
		}
		// Mirror union book progress back to physical replica books for this user.
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(
 user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at
)
SELECT ?,sb.id,sb.series_id,?,?,?,?,?
FROM union_book_sources ubs
JOIN books sb ON sb.id=ubs.source_book_id
WHERE ubs.union_book_id=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=coalesce(excluded.page, book_read_progress.page),
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
			userID, completedInt, pageValue, now, completedAt, now, book.ID); err != nil {
			return err
		}
		if err := finishBookProgressWriteTx(ctx, tx, userID, book.ID, completedValue, page, now); err != nil {
			return err
		}
		result = BookReadProgressWriteResult{
			Completed:      completedValue,
			NewlyCompleted: prevCompletedInt == 0 && completedValue,
			UpdatedAt:      nowTime,
		}
		return nil
	})
	if err != nil {
		return BookReadProgressWriteResult{}, err
	}
	return result, nil
}

func (s *Store) DeleteBookReadProgress(ctx context.Context, bookID string) error {
	userID := UserIDFromContext(ctx)
	return s.writeBookProgress(ctx, "delete book read progress", func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := acceptBookProgressWrite(ctx, tx, userID, bookID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
SELECT user_id,book_id,series_id,? FROM book_read_progress
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 deleted_at=excluded.deleted_at`, now, userID, bookID, bookID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
			userID, bookID, bookID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText()); err != nil {
			return err
		}
		return deleteVirtualChaptersProgressForBookTx(ctx, tx, userID, bookID, now)
	})
}

func (s *Store) writeBookProgress(ctx context.Context, operation string, write func(*sql.Tx) error) error {
	err := RetryOnBusyDefault(ctx, func() error {
		return s.WithTx(ctx, write)
	})
	if err != nil && !errors.Is(err, ErrStaleBookProgressWrite) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return err
}

type bookProgressOrderKey struct{}
type bookProgressClientUpdatedAtKey struct{}
type bookProgressBaselineUpdatedAtKey struct{}

const (
	bookProgressClientClockSkewTolerance = 2 * time.Second
	bookProgressBaselineTolerance        = 1 * time.Second
)

type bookProgressOrder struct {
	writer   string
	sequence int64
}

var ErrStaleBookProgressWrite = errors.New("book progress write was already applied or superseded")

// WithBookProgressOrder orders writes from a single reader tab, including across reloads.
func WithBookProgressOrder(ctx context.Context, writer string, sequence int64) context.Context {
	return context.WithValue(ctx, bookProgressOrderKey{}, bookProgressOrder{writer, sequence})
}

// WithBookProgressClientUpdatedAt attaches a client draft timestamp for replayed
// progress writes so newer cross-device updates are never rolled back. INVARIANT(§3.7)
func WithBookProgressClientUpdatedAt(ctx context.Context, clientUpdatedAt time.Time) context.Context {
	if clientUpdatedAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, bookProgressClientUpdatedAtKey{}, clientUpdatedAt.UTC())
}

// WithBookProgressBaselineUpdatedAt attaches the last server-side updated_at
// timestamp observed by the client for this book so cross-device CAS comparisons
// use purely server-clock timestamps without clock-skew false rejections.
func WithBookProgressBaselineUpdatedAt(ctx context.Context, baselineUpdatedAt time.Time) context.Context {
	if baselineUpdatedAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, bookProgressBaselineUpdatedAtKey{}, baselineUpdatedAt.UTC())
}

func parseProgressTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return parsed.UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

func currentBookProgressUpdatedAtTx(ctx context.Context, tx *sql.Tx, userID, bookID string) (time.Time, bool, error) {
	var existingUpdatedAt sql.NullString
	err := tx.QueryRowContext(ctx, `
SELECT updated_at FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, bookID).Scan(&existingUpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, err
	}
	if err == nil && existingUpdatedAt.Valid {
		if serverUpdatedAt, ok := parseProgressTimestamp(existingUpdatedAt.String); ok {
			return serverUpdatedAt, true, nil
		}
		return time.Time{}, false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		var deletedAt sql.NullString
		tErr := tx.QueryRowContext(ctx, `
SELECT deleted_at FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`, userID, bookID).Scan(&deletedAt)
		if tErr != nil && !errors.Is(tErr, sql.ErrNoRows) {
			return time.Time{}, false, tErr
		}
		if tErr == nil && deletedAt.Valid {
			if tombstoneTime, ok := parseProgressTimestamp(deletedAt.String); ok {
				return tombstoneTime, true, nil
			}
		}
	}
	return time.Time{}, false, nil
}

// lastBookProgressWriterTx returns the most recent writer_id recorded in
// book_progress_write_order for (userID, bookID) using parsed RFC3339 timestamps
// (avoiding RFC3339Nano variable-precision string-order quirks).
func lastBookProgressWriterTx(ctx context.Context, tx *sql.Tx, userID, bookID string) (string, time.Time, bool, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT writer_id, updated_at FROM book_progress_write_order WHERE user_id=? AND book_id=?`, userID, bookID)
	if err != nil {
		return "", time.Time{}, false, err
	}
	defer rows.Close()
	var latestWriter string
	var latestTime time.Time
	ambiguous := false
	for rows.Next() {
		var writer, rawTS string
		if err := rows.Scan(&writer, &rawTS); err != nil {
			return "", time.Time{}, false, err
		}
		ts, ok := parseProgressTimestamp(rawTS)
		if !ok {
			continue
		}
		if latestWriter == "" || ts.After(latestTime) {
			latestWriter = writer
			latestTime = ts
			ambiguous = false
		} else if ts.Equal(latestTime) && writer != latestWriter {
			ambiguous = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", time.Time{}, false, err
	}
	return latestWriter, latestTime, ambiguous, nil
}

func acceptBookProgressWrite(ctx context.Context, tx *sql.Tx, userID, bookID, now string) error {
	order, hasOrder := ctx.Value(bookProgressOrderKey{}).(bookProgressOrder)
	baselineUpdatedAt, hasBaseline := ctx.Value(bookProgressBaselineUpdatedAtKey{}).(time.Time)
	hasBaseline = hasBaseline && !baselineUpdatedAt.IsZero()
	clientUpdatedAt, hasClientUpdatedAt := ctx.Value(bookProgressClientUpdatedAtKey{}).(time.Time)
	hasClientUpdatedAt = hasClientUpdatedAt && !clientUpdatedAt.IsZero()

	if hasBaseline || hasClientUpdatedAt {
		serverUpdatedAt, hasServerTime, err := currentBookProgressUpdatedAtTx(ctx, tx, userID, bookID)
		if err != nil {
			return err
		}
		if hasServerTime {
			sameDevice := false
			if hasOrder && order.writer != "" {
				lastWriter, lastWriterTime, ambiguous, err := lastBookProgressWriterTx(ctx, tx, userID, bookID)
				if err != nil {
					return err
				}
				// Pass through only when this exact writer produced the latest server
				// progress (no unordered writer like Kobo/OPDS wrote afterward).
				if !ambiguous && lastWriter == order.writer && !serverUpdatedAt.After(lastWriterTime) {
					sameDevice = true
				}
			}
			if !sameDevice {
				if hasBaseline {
					if serverUpdatedAt.After(baselineUpdatedAt.UTC().Add(bookProgressBaselineTolerance)) {
						return ErrStaleBookProgressWrite
					}
				} else if hasClientUpdatedAt {
					if serverUpdatedAt.After(clientUpdatedAt.UTC().Add(bookProgressClientClockSkewTolerance)) {
						return ErrStaleBookProgressWrite
					}
				}
			}
		}
	}
	if !hasOrder {
		return nil
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO book_progress_write_order(user_id,book_id,writer_id,sequence,updated_at)
VALUES(?,?,?,?,?)
ON CONFLICT(user_id,book_id,writer_id) DO UPDATE SET sequence=excluded.sequence,updated_at=excluded.updated_at
WHERE book_progress_write_order.sequence<excluded.sequence`, userID, bookID, order.writer, order.sequence, now)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrStaleBookProgressWrite
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM book_progress_write_order WHERE updated_at<?`, tombstoneCutoffText())
	return err
}

func (s *Store) RecordBookPageProgress(
	ctx context.Context,
	book Book,
	pageNumber, pageCount int,
) error {
	if pageNumber < 1 || pageCount < 1 {
		return nil
	}
	if pageNumber > pageCount {
		pageCount = pageNumber
	}
	userID := UserIDFromContext(ctx)
	now := nowText()
	return s.writeBookProgress(ctx, "record book page progress", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_page_progress(
 user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at
) SELECT ?,id,series_id,?,?,?,? FROM books WHERE id=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 last_loaded_page=excluded.last_loaded_page,
 max_loaded_page=MAX(book_page_progress.max_loaded_page, excluded.max_loaded_page),
 page_count=excluded.page_count,
 updated_at=excluded.updated_at`,
			userID, pageNumber, pageNumber, pageCount, now, book.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_page_progress(
 user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at
)
SELECT ?,sb.id,sb.series_id,?,?,?,?
FROM union_book_sources ubs
JOIN books sb ON sb.id=ubs.source_book_id
WHERE ubs.union_book_id=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 last_loaded_page=excluded.last_loaded_page,
 max_loaded_page=MAX(book_page_progress.max_loaded_page, excluded.max_loaded_page),
 page_count=excluded.page_count,
 updated_at=excluded.updated_at`,
			userID, pageNumber, pageNumber, pageCount, now, book.ID); err != nil {
			return err
		}
		return nil
	})
}

func (s *Store) BookPageProgress(
	ctx context.Context,
	bookID string,
) (BookPageProgress, bool, error) {
	userID := UserIDFromContext(ctx)
	var progress BookPageProgress
	var updated string
	err := s.db.QueryRowContext(ctx, `
SELECT book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at
FROM book_page_progress WHERE user_id=? AND book_id=?`, userID, bookID).Scan(
		&progress.BookID, &progress.SeriesID, &progress.LastLoadedPage,
		&progress.MaxLoadedPage, &progress.PageCount, &updated,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return BookPageProgress{}, false, nil
		}
		return BookPageProgress{}, false, err
	}
	progress.UpdatedAt = parseTime(updated)
	return progress, true, nil
}

func (s *Store) BookPageProgressesBySeries(
	ctx context.Context,
	seriesID string,
) (map[string]BookPageProgress, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at
FROM book_page_progress WHERE user_id=? AND series_id=?`, userID, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]BookPageProgress{}
	for rows.Next() {
		var progress BookPageProgress
		var updated string
		if err := rows.Scan(
			&progress.BookID, &progress.SeriesID, &progress.LastLoadedPage,
			&progress.MaxLoadedPage, &progress.PageCount, &updated,
		); err != nil {
			return nil, err
		}
		progress.UpdatedAt = parseTime(updated)
		out[progress.BookID] = progress
	}
	return out, rows.Err()
}

func (s *Store) LatestBookPageProgressInSeries(
	ctx context.Context,
	seriesID string,
) (BookPageProgressView, bool, error) {
	userID := UserIDFromContext(ctx)
	var progress BookPageProgressView
	var updated string
	err := s.db.QueryRowContext(ctx, `
SELECT p.book_id,p.series_id,p.last_loaded_page,p.max_loaded_page,p.page_count,p.updated_at,
 b.name,b.effective_number_sort
FROM book_page_progress p
JOIN books b ON b.id=p.book_id
WHERE p.user_id=? AND p.series_id=?
ORDER BY p.updated_at DESC,b.effective_number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC
LIMIT 1`, userID, seriesID).Scan(
		&progress.BookID, &progress.SeriesID, &progress.LastLoadedPage,
		&progress.MaxLoadedPage, &progress.PageCount, &updated,
		&progress.BookName, &progress.NumberSort,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return BookPageProgressView{}, false, nil
		}
		return BookPageProgressView{}, false, err
	}
	progress.UpdatedAt = parseTime(updated)
	return progress, true, nil
}

type ReadingActivityQuery struct {
	InProgressOnly bool
	MergeBangumi   bool
	Search         string
	TZOffset       int // Minutes east of UTC.
	Page           int
	Size           int
}

type ReadingActivityBook struct {
	Book         Book
	Series       Series
	Metadata     SeriesMetadata
	BookMetadata BookMetadata
	Progress     BookReadProgress
}

type ReadingActivityGroup struct {
	DayKey          string
	GroupKey        string
	MergedByBangumi bool
	Books           []ReadingActivityBook
}

type ReadingActivityPage struct {
	Groups        []ReadingActivityGroup
	TotalElements int64
	TotalBooks    int64
}

// ReadingActivity returns complete groups for the requested page and counts all matching activity.
// The query starts from the current user's progress and fetches book details only for selected groups.
func (s *Store) ReadingActivity(ctx context.Context, q ReadingActivityQuery) (ReadingActivityPage, error) {
	out := ReadingActivityPage{Groups: []ReadingActivityGroup{}}
	libraries, err := s.enabledLibraryIDs(ctx)
	if err != nil || len(libraries) == 0 {
		return out, err
	}

	ids, _ := json.Marshal(libraries)
	userID := UserIDFromContext(ctx)
	args := []any{q.MergeBangumi, userID, string(ids)}
	filter := ""
	if q.InProgressOnly {
		filter += " AND p.completed=0"
	}
	if !s.ShowNSFW(ctx) {
		filter += " AND coalesce(sm.is_nsfw,0)=0"
	}
	if search := strings.TrimSpace(q.Search); search != "" {
		key := cjk.SearchKey(search)
		if key == "" {
			return out, nil
		}
		filter += ` AND (cjk_contains(s.name, ?) OR cjk_contains(sm.title, ?) OR cjk_contains(b.name, ?)
 OR EXISTS (
   SELECT 1 FROM json_each(CASE WHEN json_valid(sm.alternate_titles_json) THEN sm.alternate_titles_json ELSE '[]' END) AS alt
   WHERE cjk_contains(CASE WHEN alt.type='object' THEN alt.value ->> 'title' END, ?)
 ))`
		args = append(args, key, key, key, key)
	}

	dayKey := "''"
	if !q.InProgressOnly {
		dayKey = "coalesce(date(substr(sort_at,1,19), ?), '1970-01-01')"
		args = append(args, fmt.Sprintf("%+d minutes", min(840, max(-720, q.TZOffset))))
	}

	size := int64(min(100, max(1, q.Size)))
	offset := min(int64(max(0, q.Page)), (1<<63-1)/size) * size
	args = append(args, size, offset, userID)
	// Progress writes use UTC RFC3339Nano. Split off the fraction before converting
	// offsets or days so SQLite's millisecond rounding cannot move a record across midnight.
	// The fixed-width UTC seconds plus the normalized fraction also sort exact-second ties.
	query := `
WITH matching AS (
 SELECT b.id AS book_id,
   CASE WHEN ? AND NOT ` + effectiveOneShotSQL + ` AND sm.bgm_subject_id>0
     THEN 'bgm:' || sm.bgm_subject_id ELSE 'series:' || s.id END AS group_key,
   CASE WHEN substr(p.updated_at,-1)='Z' THEN substr(p.updated_at,1,19)
     ELSE coalesce(strftime('%Y-%m-%dT%H:%M:%S', substr(p.updated_at,1,19) || substr(p.updated_at,-6)), '1970-01-01T00:00:00')
   END || CASE WHEN substr(p.updated_at,20,1)='.'
     THEN rtrim(substr(p.updated_at,21,length(p.updated_at)-20-
       CASE WHEN substr(p.updated_at,-1)='Z' THEN 1 ELSE 6 END), '0') ELSE '' END AS sort_at
 FROM book_read_progress p
 CROSS JOIN books b ON b.id=p.book_id
 CROSS JOIN series s ON s.id=b.series_id
 LEFT JOIN series_metadata sm ON sm.series_id=s.id
 WHERE p.user_id=? AND b.library_id IN (SELECT value FROM json_each(?))` + filter + `
),
activity AS MATERIALIZED (
 SELECT book_id,group_key,sort_at,` + dayKey + ` AS day_key FROM matching
),
groups AS MATERIALIZED (
 SELECT day_key,group_key,max(sort_at) AS latest,count(*) AS book_count
 FROM activity GROUP BY day_key,group_key
),
selected AS (
 SELECT day_key,group_key,latest FROM groups
 ORDER BY day_key DESC,latest DESC,group_key LIMIT ? OFFSET ?
)
SELECT totals.group_count,totals.book_count,g.day_key,g.group_key,b.id,coalesce(b.short_id,''),
 coalesce(b.series_id,''),coalesce(b.library_id,''),coalesce(b.file_id,''),coalesce(b.name,''),coalesce(b.size,0),coalesce(b.sha1,''),
 b.file_created_at,b.file_modified_at,coalesce(b.effective_number_sort,0),coalesce(b.created_at,''),coalesce(b.updated_at,''),
 coalesce(z.page_count,0),coalesce(b.epub_mode_override,''),coalesce(b.epub_layout,''),coalesce(b.epub_layout_version,''),coalesce(b.reading_dir_hint,''),
 coalesce(s.short_id,''),coalesce(s.name,''),coalesce(s.one_shot,0),coalesce(s.one_shot_override,0),coalesce(s.books_count,0),coalesce(sm.title,''),sm.authors_json,sm.bgm_subject_id,
 coalesce(bm.title,''),coalesce(bm.title_lock,0),coalesce(bm.explicit_empty,0),
 coalesce(p.completed,0),p.page,p.read_date,p.completed_at,coalesce(p.updated_at,'')
FROM (SELECT count(*) AS group_count,coalesce(sum(book_count),0) AS book_count FROM groups) totals
LEFT JOIN selected g ON true
LEFT JOIN activity a ON a.group_key=g.group_key AND a.day_key=g.day_key
LEFT JOIN books b ON b.id=a.book_id
LEFT JOIN series s ON s.id=b.series_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
LEFT JOIN book_metadata bm ON bm.book_id=b.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
ORDER BY g.day_key DESC,g.latest DESC,g.group_key,a.sort_at DESC,a.book_id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	for rows.Next() {
		var item ReadingActivityBook
		b, sr, meta, progress := &item.Book, &item.Series, &item.Metadata, &item.Progress
		var day, key, id, fileCreated, fileModified, authors, readDate, completedAt sql.NullString
		var subject, page sql.NullInt64
		var created, updated, progressUpdated string
		var bookOverrides int
		if err := rows.Scan(&out.TotalElements, &out.TotalBooks, &day, &key, &id, &b.ShortID,
			&b.SeriesID, &b.LibraryID, &b.FileID, &b.Name, &b.Size, &b.SHA1,
			&fileCreated, &fileModified, &b.NumberSort, &created, &updated,
			&b.PageCount, &b.EPUBModeOverride, &b.EPUBLayout, &b.EPUBLayoutVersion, &b.ReadingDirHint,
			&sr.ShortID, &sr.Name, &sr.OneShot, &sr.OneShotOverride, &sr.BooksCount, &meta.Title, &authors, &subject,
			&item.BookMetadata.Title, &item.BookMetadata.TitleLock, &bookOverrides,
			&progress.Completed, &page, &readDate, &completedAt, &progressUpdated); err != nil {
			return out, err
		}
		if !id.Valid { // Totals are still returned when the requested page is empty.
			continue
		}
		b.ID = id.String
		item.BookMetadata.BookID = b.ID
		item.BookMetadata.explicitEmpty = bookOverrides & bookTitleOverride
		b.CreatedAt, b.UpdatedAt = parseTime(created), parseTime(updated)
		b.FileCreatedAt, b.FileModifiedAt = parseNullableTime(fileCreated), parseNullableTime(fileModified)
		sr.ID, sr.LibraryID = b.SeriesID, b.LibraryID
		if subject.Valid && subject.Int64 > 0 {
			meta.BgmSubjectID = &subject.Int64
		}
		if authors.Valid {
			_ = json.Unmarshal([]byte(authors.String), &meta.Authors)
		}
		progress.BookID, progress.SeriesID = b.ID, b.SeriesID
		progress.ReadDate, progress.CompletedAt = parseNullableTime(readDate), parseNullableTime(completedAt)
		progress.UpdatedAt = parseTime(progressUpdated)
		if page.Valid {
			value := int(page.Int64)
			progress.Page = &value
		}

		n := len(out.Groups)
		if n == 0 || out.Groups[n-1].DayKey != day.String || out.Groups[n-1].GroupKey != key.String {
			out.Groups = append(out.Groups, ReadingActivityGroup{
				DayKey: day.String, GroupKey: key.String, MergedByBangumi: strings.HasPrefix(key.String, "bgm:"),
			})
			n++
		}
		out.Groups[n-1].Books = append(out.Groups[n-1].Books, item)
	}
	return out, rows.Err()
}

type OnDeckQuery struct {
	LibraryIDs []string
	Page       int
	Size       int
	Unpaged    bool
}

// OnDeckBooks returns the next unread book for each visible series that has at
// least one completed book and zero in-progress books for the current user,
// ordered by most recent progress activity DESC (tie-broken by series_id ASC).
// Driven from book_read_progress so large libraries avoid scanning books/series.
func (s *Store) OnDeckBooks(ctx context.Context, q OnDeckQuery) ([]Book, int64, error) {
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampSeriesPageSize(q.Size)
	enabledLibs, err := s.catalogLibraryIDs(ctx, q.LibraryIDs)
	if err != nil {
		return nil, 0, err
	}
	libs, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
	if empty {
		return []Book{}, 0, nil
	}
	userID := UserIDFromContext(ctx)
	excludeNSFW := !s.ShowNSFW(ctx)
	limit := q.Size
	offset := clampedPageOffset(q.Page, q.Size)
	if q.Unpaged {
		limit = unpagedBooksLimit()
		offset = 0
	}
	nsfwClause := ""
	if excludeNSFW {
		nsfwClause = ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	args := make([]any, 0, len(libs)+4)
	args = append(args, userID)
	for _, id := range libs {
		args = append(args, id)
	}
	args = append(args, userID, limit, offset)
	//nolint:gosec // G202: nsfwClause is a static predicate and library IDs are bound placeholders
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
SELECT
  b.id,coalesce(b.short_id,''),coalesce(b.series_id,''),coalesce(b.library_id,''),coalesce(b.file_id,''),coalesce(b.parent_cid,''),
  coalesce(b.name,''),coalesce(b.size,0),coalesce(b.pick_code,''),coalesce(b.sha1,''),
  b.file_created_at,b.file_modified_at,coalesce(b.effective_number_sort,0),coalesce(b.created_at,''),coalesce(b.updated_at,''),
  coalesce(z.page_count,0),coalesce(b.epub_mode_override,''),coalesce(b.epub_layout,''),
  coalesce(b.epub_layout_version,''),coalesce(b.reading_dir_hint,''),_total.n
FROM _total
LEFT JOIN _page ON 1=1
LEFT JOIN books b ON b.id=_page.book_id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
ORDER BY _page.last_read_at DESC, _page.series_id ASC`, len(libs))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Book, 0)
	var total int64
	for rows.Next() {
		var item Book
		var id, fileCreated, fileModified sql.NullString
		var created, updated string
		if err := rows.Scan(
			&id, &item.ShortID, &item.SeriesID, &item.LibraryID, &item.FileID, &item.ParentCID,
			&item.Name, &item.Size, &item.PickCode, &item.SHA1, &fileCreated, &fileModified,
			&item.NumberSort, &created, &updated, &item.PageCount,
			&item.EPUBModeOverride, &item.EPUBLayout, &item.EPUBLayoutVersion, &item.ReadingDirHint,
			&total,
		); err != nil {
			return nil, 0, err
		}
		if !id.Valid || id.String == "" {
			continue
		}
		item.ID = id.String
		item.FileCreatedAt = parseNullableTime(fileCreated)
		item.FileModifiedAt = parseNullableTime(fileModified)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

// BookReadProgressExportRow holds normalized reading progress for one book.
type BookReadProgressExportRow struct {
	BookID    string
	Page      int
	Completed bool
	UpdatedAt string
}

// BookReadProgressesForUser loads reading progress rows for a specific user and
// book ID slice using direct (user_id, book_id) primary-key lookups.
func (s *Store) BookReadProgressesForUser(ctx context.Context, userID string, bookIDs []string) (map[string]BookReadProgressExportRow, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = PrimaryAdminUserID
	}
	out := make(map[string]BookReadProgressExportRow)
	if len(bookIDs) == 0 {
		return out, nil
	}
	unique := cleanStringSliceCaseSensitive(bookIDs)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT book_id, COALESCE(page, 0), COALESCE(completed, 0), COALESCE(updated_at, '')
FROM book_read_progress
WHERE user_id=? AND book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var row BookReadProgressExportRow
				var completedInt int
				if err := rows.Scan(&row.BookID, &row.Page, &completedInt, &row.UpdatedAt); err != nil {
					return err
				}
				row.Completed = completedInt != 0
				out[row.BookID] = row
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// BackfillBookReadProgressIfNewer restores reading progress from an offline metadata
// source onto (userID, bookID) ONLY when a verified non-empty userID is supplied and
// the target has no existing progress/tombstone or its updated_at timestamp is strictly
// older than exportedUpdatedAt. INVARIANT(§5.5)
func (s *Store) BackfillBookReadProgressIfNewer(
	ctx context.Context,
	userID, bookID string,
	page int,
	completed bool,
	exportedUpdatedAt string,
) (bool, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false, nil
	}
	bookID = strings.TrimSpace(bookID)
	if bookID == "" {
		return false, nil
	}
	if !completed && page <= 0 {
		return false, nil
	}

	exportedTime := parseTime(strings.TrimSpace(exportedUpdatedAt))
	hasExportedTime := !exportedTime.IsZero()
	writeTime := exportedTime
	if !hasExportedTime {
		writeTime = time.Now().UTC()
	}
	writeTS := writeTime.UTC().Format(time.RFC3339Nano)

	applied := false
	err := s.writeBookProgress(ctx, "backfill book read progress", func(tx *sql.Tx) error {
		var seriesID string
		var pageCount int
		if err := tx.QueryRowContext(ctx, `
SELECT b.series_id, COALESCE(z.page_count, 0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.id=?`, bookID).Scan(&seriesID, &pageCount); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}

		var existingUpdatedAt string
		err := tx.QueryRowContext(ctx, `
SELECT COALESCE(updated_at, '') FROM book_read_progress WHERE user_id=? AND book_id=?`,
			userID, bookID).Scan(&existingUpdatedAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if !hasExportedTime {
				return nil
			}
			existingTime := parseTime(existingUpdatedAt)
			if !existingTime.IsZero() && !existingTime.Before(exportedTime) {
				return nil
			}
		}

		var tombstoneAt string
		err = tx.QueryRowContext(ctx, `
SELECT COALESCE(deleted_at, '') FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`,
			userID, bookID).Scan(&tombstoneAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if !hasExportedTime {
				return nil
			}
			deletedTime := parseTime(tombstoneAt)
			if !deletedTime.IsZero() && !deletedTime.Before(exportedTime) {
				return nil
			}
		}

		var pageValue any
		completedValue := completed
		if page > 0 {
			currentPage := page
			if pageCount > 0 {
				currentPage = min(currentPage, pageCount)
				if currentPage == pageCount {
					completedValue = true
				}
			}
			pageValue = currentPage
		} else if completedValue && pageCount > 0 {
			pageValue = pageCount
		}
		completedInt := boolInt(completedValue)
		var completedAt any
		if completedValue {
			completedAt = writeTS
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(
 user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at
) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=coalesce(excluded.page, book_read_progress.page),
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
			userID, bookID, seriesID, completedInt, pageValue, writeTS, completedAt, writeTS); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(
 user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at
)
SELECT ?,sb.id,sb.series_id,?,?,?,?,?
FROM union_book_sources ubs
JOIN books sb ON sb.id=ubs.source_book_id
WHERE ubs.union_book_id=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=coalesce(excluded.page, book_read_progress.page),
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
			userID, completedInt, pageValue, writeTS, completedAt, writeTS, bookID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
			userID, bookID, bookID); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}
