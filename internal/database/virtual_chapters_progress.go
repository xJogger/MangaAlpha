// Virtual chapter reading progress, reset tombstones, cross-device CAS guards,
// parent-book aggregate progress synchronization, and flattened series progress counts.
// INVARIANT(§5.17)

package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// VirtualChapterReadProgress loads the current user's reading progress for chapterID.
func (s *Store) VirtualChapterReadProgress(ctx context.Context, chapterID string) (BookReadProgress, bool, error) {
	userID := UserIDFromContext(ctx)
	var prog BookReadProgress
	var page, completed int
	var readDate, updatedAt string
	err := s.db.QueryRowContext(ctx, `
SELECT chapter_id, parent_book_id, page, completed, read_date, updated_at
FROM virtual_chapter_progress
WHERE user_id=? AND chapter_id=?`, userID, chapterID).Scan(
		&prog.BookID, &prog.SeriesID, &page, &completed, &readDate, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BookReadProgress{}, false, nil
	}
	if err != nil {
		return BookReadProgress{}, false, err
	}
	return buildVirtualChapterProgressModel(chapterID, page, completed, readDate, updatedAt), true, nil
}

func buildVirtualChapterProgressModel(chapterID string, page, completed int, readDate, updatedAt string) BookReadProgress {
	if page < 1 {
		page = 1
	}
	pVal := page
	prog := BookReadProgress{
		BookID:    chapterID,
		Completed: completed != 0,
		Page:      &pVal,
		UpdatedAt: parseTime(updatedAt),
	}
	if strings.TrimSpace(readDate) != "" {
		t := parseTime(readDate)
		prog.ReadDate = &t
		if prog.Completed {
			prog.CompletedAt = &t
		}
	}
	return prog
}

// VirtualChapterProgressesByParent batch-loads the current user's progress for all chapters of parentBookID.
func (s *Store) VirtualChapterProgressesByParent(ctx context.Context, parentBookID string) (map[string]BookReadProgress, error) {
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT chapter_id, page, completed, read_date, updated_at
FROM virtual_chapter_progress
WHERE user_id=? AND parent_book_id=?`, userID, parentBookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]BookReadProgress)
	for rows.Next() {
		var chapID, readDate, updatedAt string
		var page, completed int
		if err := rows.Scan(&chapID, &page, &completed, &readDate, &updatedAt); err != nil {
			return nil, err
		}
		out[chapID] = buildVirtualChapterProgressModel(chapID, page, completed, readDate, updatedAt)
	}
	return out, rows.Err()
}

// SeriesFlattenedReadProgress computes O(K) single-series flattened book/chapter counts
// (unexpanded physical books + expanded virtual chapters) for GET /api/v1/series/{id}
// without mutating physical series.books_count or shelf caches.
func (s *Store) SeriesFlattenedReadProgress(ctx context.Context, seriesID string) (SeriesReadProgress, error) {
	userID := UserIDFromContext(ctx)
	var progress SeriesReadProgress
	err := s.db.QueryRowContext(ctx, `
SELECT
  COUNT(*),
  COALESCE(SUM(CASE WHEN done=1 THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN has_prog=1 AND done=0 THEN 1 ELSE 0 END), 0)
FROM (
  SELECT CASE WHEN p.book_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(p.completed, 0) AS done
  FROM books b
  LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
  WHERE b.series_id=? AND b.virtual_chapters_state<>'parsed'
  UNION ALL
  SELECT CASE WHEN vp.chapter_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(vp.completed, 0) AS done
  FROM book_virtual_chapters vc
  JOIN books b ON b.id=vc.parent_book_id
  LEFT JOIN virtual_chapter_progress vp ON vp.user_id=? AND vp.chapter_id=vc.id
  WHERE vc.series_id=? AND b.virtual_chapters_state='parsed'
)`, userID, seriesID, userID, seriesID).Scan(
		&progress.BooksCount, &progress.BooksReadCount, &progress.BooksInProgressCount,
	)
	if err != nil {
		return SeriesReadProgress{}, err
	}
	progress.BooksUnreadCount = max(0, progress.BooksCount-progress.BooksReadCount-progress.BooksInProgressCount)
	return progress, nil
}

type vcResumeState struct {
	firstID, firstTitle   string
	unreadID, unreadTitle string
	activeID, activeTitle string
	activeUpdatedAt       time.Time
	hasActive, hasUnread  bool
}

func (st *vcResumeState) observe(chapID, title string, hasProg, completed bool, updatedStr string) {
	if hasProg && !completed {
		ts, _ := parseProgressTimestamp(updatedStr)
		if !st.hasActive || ts.After(st.activeUpdatedAt) {
			st.hasActive = true
			st.activeID = chapID
			st.activeTitle = title
			st.activeUpdatedAt = ts
		}
		return
	}
	if !hasProg && !st.hasUnread {
		st.hasUnread = true
		st.unreadID = chapID
		st.unreadTitle = title
	}
}

func (st *vcResumeState) resumeTarget() (string, string) {
	if st.hasActive {
		return st.activeID, st.activeTitle
	}
	if st.hasUnread {
		return st.unreadID, st.unreadTitle
	}
	return st.firstID, st.firstTitle
}

// VirtualPackSummaries batch-computes collapsed pack statistics and resume target for parsed parent books.
func (s *Store) VirtualPackSummaries(ctx context.Context, parentBookIDs []string) (map[string]VirtualPackSummary, error) {
	unique := cleanStringSliceCaseSensitive(parentBookIDs)
	out := make(map[string]VirtualPackSummary, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	userID := UserIDFromContext(ctx)
	states := make(map[string]*vcResumeState, len(unique))
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		if err := s.accumulateVirtualPackSummariesChunk(ctx, userID, chunk, out, states); err != nil {
			return nil, err
		}
	}
	for parentID, st := range states {
		sum := out[parentID]
		sum.ResumeChapterID, sum.ResumeChapterTitle = st.resumeTarget()
		out[parentID] = sum
	}
	return out, nil
}

func (s *Store) accumulateVirtualPackSummariesChunk(
	ctx context.Context,
	userID string,
	chunk []string,
	out map[string]VirtualPackSummary,
	states map[string]*vcResumeState,
) error {
	args := make([]any, 0, 1+len(chunk))
	args = append(args, userID)
	for _, bid := range chunk {
		args = append(args, bid)
	}
	query := ExpandInPlaceholders(`
SELECT vc.parent_book_id, vc.id, vc.title,
       CASE WHEN vp.chapter_id IS NOT NULL THEN 1 ELSE 0 END,
       coalesce(vp.completed, 0),
       coalesce(vp.updated_at, '')
FROM book_virtual_chapters vc
LEFT JOIN virtual_chapter_progress vp ON vp.user_id=? AND vp.chapter_id=vc.id
WHERE vc.parent_book_id IN (?...)
ORDER BY vc.parent_book_id ASC, vc.chapter_index ASC`, len(chunk))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var parentID, chapID, title, updatedStr string
		var hasProg, completed int
		if err := rows.Scan(&parentID, &chapID, &title, &hasProg, &completed, &updatedStr); err != nil {
			return err
		}
		sum := out[parentID]
		sum.ParentBookID = parentID
		sum.ChapterCount++
		if hasProg != 0 && completed != 0 {
			sum.ReadCount++
		}
		out[parentID] = sum
		st := states[parentID]
		if st == nil {
			st = &vcResumeState{firstID: chapID, firstTitle: title}
			states[parentID] = st
		}
		st.observe(chapID, title, hasProg != 0, completed != 0, updatedStr)
	}
	return rows.Err()
}

// UpdateVirtualChapterReadProgressWithResult persists reading progress for a virtual chapter
// and atomically updates the parent physical book's aggregate book_read_progress in the same tx.
func (s *Store) UpdateVirtualChapterReadProgressWithResult(
	ctx context.Context,
	target VirtualChapterWithParent,
	completed *bool,
	page *int,
) (VirtualChapterReadProgressWriteResult, error) {
	userID := UserIDFromContext(ctx)
	var result VirtualChapterReadProgressWriteResult
	err := s.writeBookProgress(ctx, "update virtual chapter read progress", func(tx *sql.Tx) error {
		nowTime := time.Now().UTC()
		now := nowTime.Format(time.RFC3339Nano)
		if err := acceptVirtualChapterProgressWrite(ctx, tx, userID, target.Chapter.ID, target.Parent.ID, now); err != nil {
			return err
		}
		var prevPage, prevCompleted int
		prevErr := tx.QueryRowContext(ctx, `
SELECT page, completed FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`,
			userID, target.Chapter.ID).Scan(&prevPage, &prevCompleted)
		if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
			return prevErr
		}
		finalPage := max(1, prevPage)
		finalCompleted := false
		pageCount := max(1, target.Chapter.PageCount)
		if page != nil && *page > 0 {
			finalPage = min(*page, pageCount)
			finalCompleted = finalPage >= pageCount
		}
		if completed != nil {
			finalCompleted = *completed
			if page == nil && finalCompleted {
				finalPage = pageCount
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page,
 completed=excluded.completed,
 read_date=excluded.read_date,
 updated_at=excluded.updated_at`,
			userID, target.Chapter.ID, target.Parent.ID, finalPage, boolInt(finalCompleted), now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones WHERE user_id=? AND chapter_id=?`,
			userID, target.Chapter.ID); err != nil {
			return err
		}
		parentCompleted, parentNewly, err := recomputeParentBookProgressFromVirtualChaptersTx(ctx, tx, userID, target.Parent, now)
		if err != nil {
			return err
		}
		result = VirtualChapterReadProgressWriteResult{
			Completed:            finalCompleted,
			NewlyCompleted:       prevCompleted == 0 && finalCompleted,
			ParentCompleted:      parentCompleted,
			ParentNewlyCompleted: parentNewly,
			UpdatedAt:            nowTime,
		}
		return nil
	})
	if err != nil {
		return VirtualChapterReadProgressWriteResult{}, err
	}
	return result, nil
}

// DeleteVirtualChapterReadProgress clears a virtual chapter's progress for the current user,
// records a per-chapter reset tombstone to guard against stale offline replays,
// and recomputes the parent physical book's aggregate book_read_progress in the same tx.
func (s *Store) DeleteVirtualChapterReadProgress(ctx context.Context, target VirtualChapterWithParent) error {
	userID := UserIDFromContext(ctx)
	return s.writeBookProgress(ctx, "delete virtual chapter read progress", func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := acceptVirtualChapterProgressWrite(ctx, tx, userID, target.Chapter.ID, target.Parent.ID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_tombstones(user_id,chapter_id,parent_book_id,deleted_at)
VALUES(?,?,?,?)
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 parent_book_id=excluded.parent_book_id,
 deleted_at=excluded.deleted_at`, userID, target.Chapter.ID, target.Parent.ID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`, userID, target.Chapter.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText()); err != nil {
			return err
		}
		_, _, err := recomputeParentBookProgressFromVirtualChaptersTx(ctx, tx, userID, target.Parent, now)
		return err
	})
}

func currentVirtualChapterProgressUpdatedAtTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, chapterID, parentBookID string,
) (time.Time, bool, error) {
	var latest time.Time
	hasLatest := false
	observe := func(raw sql.NullString) {
		if !raw.Valid {
			return
		}
		if ts, ok := parseProgressTimestamp(raw.String); ok && (!hasLatest || ts.After(latest)) {
			latest = ts
			hasLatest = true
		}
	}
	var progTS sql.NullString
	err := tx.QueryRowContext(ctx, `
SELECT updated_at FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`,
		userID, chapterID).Scan(&progTS)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, err
	}
	observe(progTS)

	var vcTombTS sql.NullString
	err = tx.QueryRowContext(ctx, `
SELECT deleted_at FROM virtual_chapter_progress_tombstones WHERE user_id=? AND chapter_id=?`,
		userID, chapterID).Scan(&vcTombTS)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, err
	}
	observe(vcTombTS)

	if parentBookID != "" {
		var parentTombTS sql.NullString
		err = tx.QueryRowContext(ctx, `
SELECT deleted_at FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`,
			userID, parentBookID).Scan(&parentTombTS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, false, err
		}
		observe(parentTombTS)
	}
	return latest, hasLatest, nil
}

func checkVirtualChapterTimestampStaleTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, chapterID, parentBookID string,
	order bookProgressOrder,
	hasOrder bool,
) error {
	baseline, hasBaseline := ctx.Value(bookProgressBaselineUpdatedAtKey{}).(time.Time)
	hasBaseline = hasBaseline && !baseline.IsZero()
	clientTS, hasClientTS := ctx.Value(bookProgressClientUpdatedAtKey{}).(time.Time)
	hasClientTS = hasClientTS && !clientTS.IsZero()
	if !hasBaseline && !hasClientTS {
		return nil
	}
	serverTS, hasServerTime, err := currentVirtualChapterProgressUpdatedAtTx(ctx, tx, userID, chapterID, parentBookID)
	if err != nil || !hasServerTime {
		return err
	}
	if isSameVirtualChapterWriterTx(ctx, tx, userID, chapterID, order, hasOrder, serverTS) {
		return nil
	}
	if hasBaseline && serverTS.After(baseline.UTC().Add(bookProgressBaselineTolerance)) {
		return ErrStaleBookProgressWrite
	}
	if !hasBaseline && hasClientTS && serverTS.After(clientTS.UTC().Add(bookProgressClientClockSkewTolerance)) {
		return ErrStaleBookProgressWrite
	}
	return nil
}

func acceptVirtualChapterProgressWrite(ctx context.Context, tx *sql.Tx, userID, chapterID, parentBookID, now string) error {
	order, hasOrder := ctx.Value(bookProgressOrderKey{}).(bookProgressOrder)
	if err := checkVirtualChapterTimestampStaleTx(ctx, tx, userID, chapterID, parentBookID, order, hasOrder); err != nil {
		return err
	}
	if !hasOrder {
		return nil
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_write_order(user_id,chapter_id,writer_id,sequence,updated_at)
VALUES(?,?,?,?,?)
ON CONFLICT(user_id,chapter_id,writer_id) DO UPDATE SET sequence=excluded.sequence,updated_at=excluded.updated_at
WHERE virtual_chapter_progress_write_order.sequence<excluded.sequence`,
		userID, chapterID, order.writer, order.sequence, now)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrStaleBookProgressWrite
	}
	cutoff := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `DELETE FROM virtual_chapter_progress_write_order WHERE updated_at<?`, cutoff)
	return err
}

func isSameVirtualChapterWriterTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, chapterID string,
	order bookProgressOrder,
	hasOrder bool,
	serverUpdatedAt time.Time,
) bool {
	if !hasOrder || order.writer == "" {
		return false
	}
	rows, err := tx.QueryContext(ctx, `
SELECT writer_id, updated_at FROM virtual_chapter_progress_write_order WHERE user_id=? AND chapter_id=?`,
		userID, chapterID)
	if err != nil {
		return false
	}
	defer rows.Close()
	var latestWriter string
	var latestTime time.Time
	ambiguous := false
	for rows.Next() {
		var writer, rawTS string
		if err := rows.Scan(&writer, &rawTS); err != nil {
			return false
		}
		ts, ok := parseProgressTimestamp(rawTS)
		if !ok {
			continue
		}
		if latestWriter == "" || ts.After(latestTime) {
			latestWriter, latestTime, ambiguous = writer, ts, false
		} else if ts.Equal(latestTime) && writer != latestWriter {
			ambiguous = true
		}
	}
	if err := rows.Err(); err != nil {
		return false
	}
	return !ambiguous && latestWriter == order.writer && !serverUpdatedAt.After(latestTime)
}

type vcAggregateState struct {
	totalChapters   int
	startedCount    int
	completedCount  int
	maxChapterEnd   int
	furthestAbsPage int
	activeAbsPage   int
	activeUpdatedAt time.Time
	hasActive       bool
}

func loadVirtualChaptersAggregateTx(ctx context.Context, tx *sql.Tx, userID, parentBookID string) (vcAggregateState, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT vc.start_page, vc.page_count,
       CASE WHEN vp.chapter_id IS NOT NULL THEN 1 ELSE 0 END,
       coalesce(vp.page, 0),
       coalesce(vp.completed, 0),
       coalesce(vp.updated_at, '')
FROM book_virtual_chapters vc
LEFT JOIN virtual_chapter_progress vp ON vp.user_id=? AND vp.chapter_id=vc.id
WHERE vc.parent_book_id=?
ORDER BY vc.chapter_index ASC`, userID, parentBookID)
	if err != nil {
		return vcAggregateState{}, err
	}
	defer rows.Close()
	var agg vcAggregateState
	for rows.Next() {
		var startPage, pageCount, hasProg, page, completed int
		var updatedStr string
		if err := rows.Scan(&startPage, &pageCount, &hasProg, &page, &completed, &updatedStr); err != nil {
			return vcAggregateState{}, err
		}
		agg.totalChapters++
		chapEnd := startPage + max(1, pageCount) - 1
		if chapEnd > agg.maxChapterEnd {
			agg.maxChapterEnd = chapEnd
		}
		if hasProg == 0 {
			continue
		}
		agg.startedCount++
		relPage := min(max(1, page), max(1, pageCount))
		absPage := startPage + relPage - 1
		if completed != 0 {
			agg.completedCount++
			absPage = chapEnd
		} else {
			ts, _ := parseProgressTimestamp(updatedStr)
			if !agg.hasActive || ts.After(agg.activeUpdatedAt) {
				agg.hasActive = true
				agg.activeAbsPage = absPage
				agg.activeUpdatedAt = ts
			}
		}
		if absPage > agg.furthestAbsPage {
			agg.furthestAbsPage = absPage
		}
	}
	return agg, rows.Err()
}

func recomputeParentBookProgressFromVirtualChaptersTx(
	ctx context.Context,
	tx *sql.Tx,
	userID string,
	parent Book,
	now string,
) (parentCompleted bool, parentNewlyCompleted bool, err error) {
	agg, err := loadVirtualChaptersAggregateTx(ctx, tx, userID, parent.ID)
	if err != nil || agg.totalChapters == 0 {
		return false, false, err
	}
	var seriesID string
	var totalPages, prevCompleted int
	if err := tx.QueryRowContext(ctx, `
SELECT b.series_id, COALESCE(z.page_count, 0), COALESCE(p.completed, 0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
WHERE b.id=?`, userID, parent.ID).Scan(&seriesID, &totalPages, &prevCompleted); err != nil {
		return false, false, err
	}
	if agg.startedCount == 0 {
		return false, false, clearParentBookProgressTx(ctx, tx, userID, parent.ID, now)
	}
	effectiveTotal := max(totalPages, agg.maxChapterEnd)
	parentCompleted = agg.completedCount >= agg.totalChapters
	aggPage := agg.furthestAbsPage
	if parentCompleted {
		aggPage = max(1, effectiveTotal)
	} else {
		if agg.hasActive {
			aggPage = agg.activeAbsPage
		}
		if effectiveTotal > 1 && aggPage >= effectiveTotal {
			aggPage = effectiveTotal - 1
		}
		aggPage = max(1, aggPage)
	}
	var completedAt any
	if parentCompleted {
		completedAt = now
	}
	if err := upsertParentBookProgressTx(ctx, tx, userID, parent.ID, seriesID, boolInt(parentCompleted), aggPage, now, completedAt); err != nil {
		return false, false, err
	}
	return parentCompleted, prevCompleted == 0 && parentCompleted, nil
}

func upsertParentBookProgressTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, bookID, seriesID string,
	completedInt, page int,
	now string,
	completedAt any,
) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=excluded.page,
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
		userID, bookID, seriesID, completedInt, page, now, completedAt, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
SELECT ?,sb.id,sb.series_id,?,?,?,?,?
FROM union_book_sources ubs
JOIN books sb ON sb.id=ubs.source_book_id
WHERE ubs.union_book_id=?
ON CONFLICT(user_id,book_id) DO UPDATE SET
 series_id=excluded.series_id,
 completed=excluded.completed,
 page=excluded.page,
 read_date=excluded.read_date,
 completed_at=excluded.completed_at,
 updated_at=excluded.updated_at`,
		userID, completedInt, page, now, completedAt, now, bookID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
		userID, bookID, bookID)
	return err
}

func clearParentBookProgressTx(ctx context.Context, tx *sql.Tx, userID, bookID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
SELECT user_id,book_id,series_id,? FROM book_read_progress
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))
ON CONFLICT(user_id,book_id) DO UPDATE SET series_id=excluded.series_id,deleted_at=excluded.deleted_at`,
		now, userID, bookID, bookID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
		userID, bookID, bookID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText())
	return err
}

func deleteVirtualChaptersProgressForBookTx(ctx context.Context, tx *sql.Tx, userID, parentBookID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_tombstones(user_id,chapter_id,parent_book_id,deleted_at)
SELECT ?, vc.id, vc.parent_book_id, ?
FROM book_virtual_chapters vc
WHERE vc.parent_book_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 parent_book_id=excluded.parent_book_id,
 deleted_at=excluded.deleted_at`, userID, now, parentBookID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress WHERE user_id=? AND parent_book_id=?`, userID, parentBookID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM virtual_chapter_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText())
	return err
}

func deleteVirtualChaptersProgressForSeriesTx(ctx context.Context, tx *sql.Tx, userID, seriesID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_tombstones(user_id,chapter_id,parent_book_id,deleted_at)
SELECT ?, vc.id, vc.parent_book_id, ?
FROM book_virtual_chapters vc
WHERE vc.series_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 parent_book_id=excluded.parent_book_id,
 deleted_at=excluded.deleted_at`, userID, now, seriesID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress
WHERE user_id=? AND parent_book_id IN (SELECT id FROM books WHERE series_id=?)`, userID, seriesID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM virtual_chapter_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText())
	return err
}

func markVirtualChaptersCompletedForBookTx(ctx context.Context, tx *sql.Tx, userID, parentBookID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
WHERE vc.parent_book_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, parentBookID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones
WHERE user_id=? AND parent_book_id=?`, userID, parentBookID)
	return err
}

func markVirtualChaptersCompletedForSeriesTx(ctx context.Context, tx *sql.Tx, userID, seriesID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
WHERE vc.series_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, seriesID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones
WHERE user_id=? AND parent_book_id IN (SELECT id FROM books WHERE series_id=?)`, userID, seriesID)
	return err
}

func syncVirtualChaptersForSeriesProgressTx(ctx context.Context, tx *sql.Tx, userID, seriesID string, lastBookNumberSortRead float64, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_tombstones(user_id,chapter_id,parent_book_id,deleted_at)
SELECT ?, vc.id, vc.parent_book_id, ?
FROM book_virtual_chapters vc
JOIN books b ON b.id=vc.parent_book_id
WHERE vc.series_id=? AND b.effective_number_sort>?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 parent_book_id=excluded.parent_book_id,
 deleted_at=excluded.deleted_at`, userID, now, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress
WHERE user_id=? AND parent_book_id IN (
  SELECT b.id FROM books b WHERE b.series_id=? AND b.effective_number_sort>?
)`, userID, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
JOIN books b ON b.id=vc.parent_book_id
WHERE vc.series_id=? AND b.effective_number_sort<=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones
WHERE user_id=? AND parent_book_id IN (
  SELECT b.id FROM books b WHERE b.series_id=? AND b.effective_number_sort<=?
)`, userID, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM virtual_chapter_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText())
	return err
}

func finishBookProgressWriteTx(ctx context.Context, tx *sql.Tx, userID, bookID string, completed bool, reqPage *int, now string) error {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
		userID, bookID, bookID); err != nil {
		return err
	}
	if completed {
		return markVirtualChaptersCompletedForBookTx(ctx, tx, userID, bookID, now)
	}
	return rollbackVirtualChaptersForIncompleteParentTx(ctx, tx, userID, bookID, reqPage, now)
}

type vcSpanRef struct {
	id        string
	startPage int
	pageCount int
}

// rollbackVirtualChaptersForIncompleteParentTx keeps child virtual chapter progress aligned
// whenever a parent pack is written with completed=false (including reverting a completed pack):
// chapters strictly after targetAbsPage are cleared (with reset tombstones), the chapter covering
// targetAbsPage is reverted to in-progress, and if targetAbsPage lands past the final chapter the
// final chapter is demoted from completed=1 so virtualChaptersReadCount < virtualChapterCount.
func rollbackVirtualChaptersForIncompleteParentTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, parentBookID string,
	reqPage *int,
	now string,
) error {
	chapters, err := loadVirtualChapterSpansTx(ctx, tx, parentBookID)
	if err != nil || len(chapters) == 0 {
		return err
	}
	targetAbsPage, err := resolveIncompleteParentTargetPageTx(ctx, tx, userID, parentBookID, reqPage)
	if err != nil {
		return err
	}
	lastIdx := len(chapters) - 1
	clearedAny := false
	for i, ch := range chapters {
		cleared, err := rollbackOneVirtualChapterTx(ctx, tx, userID, parentBookID, ch, i == lastIdx, targetAbsPage, now)
		if err != nil {
			return err
		}
		clearedAny = clearedAny || cleared
	}
	if clearedAny {
		_, err = tx.ExecContext(ctx, `DELETE FROM virtual_chapter_progress_tombstones WHERE deleted_at<?`, tombstoneCutoffText())
	}
	return err
}

func resolveIncompleteParentTargetPageTx(ctx context.Context, tx *sql.Tx, userID, parentBookID string, reqPage *int) (int, error) {
	if reqPage != nil && *reqPage > 0 {
		return *reqPage, nil
	}
	var storedPage sql.NullInt64
	err := tx.QueryRowContext(ctx, `
SELECT page FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, parentBookID).Scan(&storedPage)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if storedPage.Valid && storedPage.Int64 > 0 {
		return int(storedPage.Int64), nil
	}
	return 0, nil
}

func rollbackOneVirtualChapterTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, parentBookID string,
	ch vcSpanRef,
	isLast bool,
	targetAbsPage int,
	now string,
) (bool, error) {
	chEnd := ch.startPage + max(1, ch.pageCount) - 1
	if ch.startPage > targetAbsPage {
		return true, clearOneVirtualChapterWithTombstoneTx(ctx, tx, userID, ch.id, parentBookID, now)
	}
	if targetAbsPage >= ch.startPage && targetAbsPage <= chEnd {
		relPage := targetAbsPage - ch.startPage + 1
		if relPage < ch.pageCount || isLast {
			return false, upsertOneVirtualChapterProgressTx(ctx, tx, userID, ch.id, parentBookID, min(relPage, ch.pageCount), 0, now)
		}
		return false, nil
	}
	if isLast && targetAbsPage > chEnd {
		_, err := tx.ExecContext(ctx, `
UPDATE virtual_chapter_progress SET completed=0, updated_at=?
WHERE user_id=? AND chapter_id=? AND completed=1`, now, userID, ch.id)
		return false, err
	}
	return false, nil
}

func loadVirtualChapterSpansTx(ctx context.Context, tx *sql.Tx, parentBookID string) ([]vcSpanRef, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id, start_page, page_count FROM book_virtual_chapters
WHERE parent_book_id=?
ORDER BY chapter_index ASC`, parentBookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []vcSpanRef
	for rows.Next() {
		var s vcSpanRef
		if err := rows.Scan(&s.id, &s.startPage, &s.pageCount); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func clearOneVirtualChapterWithTombstoneTx(ctx context.Context, tx *sql.Tx, userID, chapterID, parentBookID, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress_tombstones(user_id,chapter_id,parent_book_id,deleted_at)
VALUES(?,?,?,?)
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 parent_book_id=excluded.parent_book_id,
 deleted_at=excluded.deleted_at`, userID, chapterID, parentBookID, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`, userID, chapterID)
	return err
}

func upsertOneVirtualChapterProgressTx(ctx context.Context, tx *sql.Tx, userID, chapterID, parentBookID string, page, completed int, now string) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=excluded.completed, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, chapterID, parentBookID, max(1, page), completed, now, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress_tombstones WHERE user_id=? AND chapter_id=?`, userID, chapterID)
	return err
}
