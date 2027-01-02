// Single-archive multi-subfolder virtual chapters persistence, progress aggregation,
// flattened series queries, and cross-pack sibling navigation.
// INVARIANT(§5.17)

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

const (
	VirtualChaptersStateUnparsed = "unparsed"
	VirtualChaptersStateSingle   = "single"
	VirtualChaptersStateParsed   = "parsed"
)

// NormalizeVirtualChaptersState maps raw database values into the narrow virtual chapter state enum.
func NormalizeVirtualChaptersState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case VirtualChaptersStateSingle:
		return VirtualChaptersStateSingle
	case VirtualChaptersStateParsed:
		return VirtualChaptersStateParsed
	default:
		return VirtualChaptersStateUnparsed
	}
}

// VirtualChapterInput defines one parsed subfolder chapter to persist for a physical archive book.
type VirtualChapterInput struct {
	ChapterIndex int
	FolderPrefix string
	Title        string
	NumberLabel  string
	NumberSort   float64
	StartPage    int
	PageCount    int
}

// VirtualChapter represents one persisted row in book_virtual_chapters.
type VirtualChapter struct {
	ID           string
	ParentBookID string
	SeriesID     string
	LibraryID    string
	ChapterIndex int
	FolderPrefix string
	Title        string
	NumberLabel  string
	NumberSort   float64
	StartPage    int
	PageCount    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// VirtualChapterWithParent pairs a virtual chapter with its authorized parent physical book.
type VirtualChapterWithParent struct {
	Chapter VirtualChapter
	Parent  Book
}

// VirtualPackSummary summarizes a parsed parent pack for collapsed series views (?collapseVirtualPacks=true).
type VirtualPackSummary struct {
	ParentBookID       string
	ChapterCount       int
	ReadCount          int
	ResumeChapterID    string
	ResumeChapterTitle string
}

// FlattenedSeriesBookItem represents one entry in a 2A flattened series book list:
// either an unexpanded physical book or an expanded virtual chapter with its parent book.
type FlattenedSeriesBookItem struct {
	Book           Book
	VirtualChapter *VirtualChapter
	Progress       BookReadProgress
	HasProgress    bool
}

// BookOrVirtualChapterTarget represents either a physical book or a virtual chapter for sibling navigation.
type BookOrVirtualChapterTarget struct {
	Book           Book
	VirtualChapter *VirtualChapter
}

// VirtualChapterReadProgressWriteResult describes the committed state of a virtual chapter progress update.
type VirtualChapterReadProgressWriteResult struct {
	Completed            bool
	NewlyCompleted       bool
	ParentCompleted      bool
	ParentNewlyCompleted bool
	UpdatedAt            time.Time
}

const virtualChapterSelectCols = `id,parent_book_id,series_id,library_id,chapter_index,folder_prefix,title,number_label,number_sort,start_page,page_count,created_at,updated_at`

func scanVirtualChapter(scanner interface{ Scan(...any) error }) (VirtualChapter, error) {
	var vc VirtualChapter
	var createdStr, updatedStr string
	if err := scanner.Scan(
		&vc.ID, &vc.ParentBookID, &vc.SeriesID, &vc.LibraryID,
		&vc.ChapterIndex, &vc.FolderPrefix, &vc.Title, &vc.NumberLabel, &vc.NumberSort,
		&vc.StartPage, &vc.PageCount, &createdStr, &updatedStr,
	); err != nil {
		return VirtualChapter{}, err
	}
	vc.CreatedAt = parseTime(createdStr)
	vc.UpdatedAt = parseTime(updatedStr)
	return vc, nil
}

// ReplaceBookVirtualChapters atomically updates a book's virtual chapter state and rows,
// preserving existing chapter IDs (and user reading progress) for matching folder_prefix values.
// Updating virtual_chapters_state/virtual_chapters_count never bumps shelf_revision.catalog.
func (s *Store) ReplaceBookVirtualChapters(
	ctx context.Context,
	book Book,
	state string,
	inputs []VirtualChapterInput,
) ([]VirtualChapter, error) {
	return s.persistBookVirtualChapters(ctx, book, state, inputs, false)
}

// SaveBookVirtualChaptersIfUnparsed persists a virtual chapter analysis only if the book is
// still in the 'unparsed' state (used by first-read lazy detection in GET /books/{id}/pages).
func (s *Store) SaveBookVirtualChaptersIfUnparsed(
	ctx context.Context,
	book Book,
	state string,
	inputs []VirtualChapterInput,
) ([]VirtualChapter, error) {
	return s.persistBookVirtualChapters(ctx, book, state, inputs, true)
}

func (s *Store) persistBookVirtualChapters(
	ctx context.Context,
	book Book,
	rawState string,
	inputs []VirtualChapterInput,
	onlyIfUnparsed bool,
) ([]VirtualChapter, error) {
	state := NormalizeVirtualChaptersState(rawState)
	if state != VirtualChaptersStateParsed || len(inputs) < 2 {
		inputs = nil
		if state == VirtualChaptersStateParsed {
			state = VirtualChaptersStateSingle
		}
	}
	var persisted []VirtualChapter
	err := RetryOnBusyDefault(ctx, func() error {
		persisted = nil
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			var currentState string
			if err := tx.QueryRowContext(ctx, `SELECT virtual_chapters_state FROM books WHERE id=?`, book.ID).Scan(&currentState); err != nil {
				return err
			}
			if onlyIfUnparsed && NormalizeVirtualChaptersState(currentState) != VirtualChaptersStateUnparsed {
				return nil
			}
			items, err := replaceBookVirtualChaptersTx(ctx, tx, book, state, inputs)
			if err != nil {
				return err
			}
			persisted = items
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return persisted, nil
}

func replaceBookVirtualChaptersTx(
	ctx context.Context,
	tx *sql.Tx,
	book Book,
	state string,
	inputs []VirtualChapterInput,
) ([]VirtualChapter, error) {
	existingByPrefix, existingIDs, err := loadExistingVirtualChaptersTx(ctx, tx, book.ID)
	if err != nil {
		return nil, err
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	keepIDs := make(map[string]struct{}, len(inputs))
	persisted := make([]VirtualChapter, 0, len(inputs))

	for i, in := range inputs {
		chapIdx := in.ChapterIndex
		if chapIdx < 1 {
			chapIdx = i + 1
		}
		vcID := existingByPrefix[in.FolderPrefix]
		if vcID == "" {
			vcID = id.NewTSID()
		}
		keepIDs[vcID] = struct{}{}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_virtual_chapters(
 id,parent_book_id,series_id,library_id,chapter_index,folder_prefix,title,number_label,number_sort,start_page,page_count,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
 series_id=excluded.series_id,
 library_id=excluded.library_id,
 chapter_index=excluded.chapter_index,
 folder_prefix=excluded.folder_prefix,
 title=excluded.title,
 number_label=excluded.number_label,
 number_sort=excluded.number_sort,
 start_page=excluded.start_page,
 page_count=excluded.page_count,
 updated_at=excluded.updated_at`,
			vcID, book.ID, book.SeriesID, book.LibraryID, chapIdx, in.FolderPrefix,
			in.Title, in.NumberLabel, in.NumberSort, in.StartPage, in.PageCount, now, now,
		); err != nil {
			return nil, err
		}
		persisted = append(persisted, VirtualChapter{
			ID: vcID, ParentBookID: book.ID, SeriesID: book.SeriesID, LibraryID: book.LibraryID,
			ChapterIndex: chapIdx, FolderPrefix: in.FolderPrefix, Title: in.Title,
			NumberLabel: in.NumberLabel, NumberSort: in.NumberSort,
			StartPage: in.StartPage, PageCount: in.PageCount, CreatedAt: nowTime, UpdatedAt: nowTime,
		})
	}

	obsoleteIDs := make([]string, 0)
	for _, oldID := range existingIDs {
		if _, keep := keepIDs[oldID]; !keep {
			obsoleteIDs = append(obsoleteIDs, oldID)
		}
	}
	if err := execChunkedDelete(ctx, tx, `DELETE FROM book_virtual_chapters WHERE id IN `, obsoleteIDs); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE books SET virtual_chapters_state=?, virtual_chapters_count=? WHERE id=?`,
		state, len(persisted), book.ID); err != nil {
		return nil, err
	}
	return persisted, nil
}

func loadExistingVirtualChaptersTx(ctx context.Context, tx *sql.Tx, parentBookID string) (map[string]string, []string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id, folder_prefix FROM book_virtual_chapters
WHERE parent_book_id=?
ORDER BY chapter_index ASC`, parentBookID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byPrefix := make(map[string]string)
	var ids []string
	for rows.Next() {
		var vcID, prefix string
		if err := rows.Scan(&vcID, &prefix); err != nil {
			return nil, nil, err
		}
		ids = append(ids, vcID)
		if prefix != "" {
			if _, exists := byPrefix[prefix]; !exists {
				byPrefix[prefix] = vcID
			}
		}
	}
	return byPrefix, ids, rows.Err()
}

func resetBookVirtualChaptersTx(ctx context.Context, tx *sql.Tx, bookIDs []string) error {
	if len(bookIDs) == 0 {
		return nil
	}
	for _, chunk := range chunkStrings(cleanStringSliceCaseSensitive(bookIDs), sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE books SET virtual_chapters_state='unparsed', virtual_chapters_count=0
WHERE id IN (?...) AND (virtual_chapters_state<>'unparsed' OR virtual_chapters_count<>0)`, len(chunk)), args...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
DELETE FROM book_virtual_chapters WHERE parent_book_id IN (?...)`, len(chunk)), args...); err != nil {
			return err
		}
	}
	return nil
}

func pruneUnparsedVirtualChaptersInLibraryTx(ctx context.Context, tx *sql.Tx, libraryID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM book_virtual_chapters
WHERE library_id=?
  AND EXISTS (
    SELECT 1 FROM books b
    WHERE b.id=book_virtual_chapters.parent_book_id
      AND b.virtual_chapters_state='unparsed'
  )`, libraryID)
	return err
}

// ListBookVirtualChapters returns all virtual chapters for parentBookID in reading order.
func (s *Store) ListBookVirtualChapters(ctx context.Context, parentBookID string) ([]VirtualChapter, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE parent_book_id=?
ORDER BY chapter_index ASC`, parentBookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]VirtualChapter, 0)
	for rows.Next() {
		vc, err := scanVirtualChapter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, vc)
	}
	return out, rows.Err()
}

// VirtualChapterByID resolves a 13-char TSID virtual chapter and enforces parent book
// authorization (UserScope, enabled library, hidden union member, and NSFW visibility).
func (s *Store) VirtualChapterByID(ctx context.Context, rawID string) (VirtualChapterWithParent, error) {
	trimmed := strings.TrimSpace(rawID)
	if trimmed == "" {
		return VirtualChapterWithParent{}, sql.ErrNoRows
	}
	vc, err := s.virtualChapterDirect(ctx, trimmed)
	if errors.Is(err, sql.ErrNoRows) {
		if norm, ok := id.NormalizeIncomingTSID(trimmed); ok && norm != trimmed {
			vc, err = s.virtualChapterDirect(ctx, norm)
		}
	}
	if err != nil {
		return VirtualChapterWithParent{}, err
	}
	parent, err := s.BookByID(ctx, vc.ParentBookID)
	if err != nil {
		return VirtualChapterWithParent{}, err
	}
	if NormalizeVirtualChaptersState(parent.VirtualChaptersState) != VirtualChaptersStateParsed {
		return VirtualChapterWithParent{}, sql.ErrNoRows
	}
	return VirtualChapterWithParent{Chapter: vc, Parent: parent}, nil
}

func (s *Store) virtualChapterDirect(ctx context.Context, vcID string) (VirtualChapter, error) {
	return scanVirtualChapter(s.db.QueryRowContext(ctx, `
SELECT `+virtualChapterSelectCols+`
FROM book_virtual_chapters
WHERE id=?`, vcID))
}

// HasParsedVirtualPacksInSeries performs an O(log N) index check via idx_book_virtual_chapters_series.
func (s *Store) HasParsedVirtualPacksInSeries(ctx context.Context, seriesID string) (bool, error) {
	if strings.TrimSpace(seriesID) == "" {
		return false, nil
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM book_virtual_chapters WHERE series_id=?)`, seriesID).Scan(&exists)
	return exists != 0, err
}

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
		if err := acceptVirtualChapterProgressWrite(ctx, tx, userID, target.Chapter.ID, now); err != nil {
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

// DeleteVirtualChapterReadProgress clears a virtual chapter's progress for the current user
// and recomputes the parent physical book's aggregate book_read_progress in the same tx.
func (s *Store) DeleteVirtualChapterReadProgress(ctx context.Context, target VirtualChapterWithParent) error {
	userID := UserIDFromContext(ctx)
	return s.writeBookProgress(ctx, "delete virtual chapter read progress", func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := acceptVirtualChapterProgressWrite(ctx, tx, userID, target.Chapter.ID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`, userID, target.Chapter.ID); err != nil {
			return err
		}
		_, _, err := recomputeParentBookProgressFromVirtualChaptersTx(ctx, tx, userID, target.Parent, now)
		return err
	})
}

func checkVirtualChapterTimestampStaleTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, chapterID string,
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
	var existingUpdatedAt sql.NullString
	err := tx.QueryRowContext(ctx, `
SELECT updated_at FROM virtual_chapter_progress WHERE user_id=? AND chapter_id=?`,
		userID, chapterID).Scan(&existingUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) || !existingUpdatedAt.Valid {
		return nil
	}
	if err != nil {
		return err
	}
	serverTS, ok := parseProgressTimestamp(existingUpdatedAt.String)
	if !ok || isSameVirtualChapterWriterTx(ctx, tx, userID, chapterID, order, hasOrder, serverTS) {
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

func acceptVirtualChapterProgressWrite(ctx context.Context, tx *sql.Tx, userID, chapterID, now string) error {
	order, hasOrder := ctx.Value(bookProgressOrderKey{}).(bookProgressOrder)
	if err := checkVirtualChapterTimestampStaleTx(ctx, tx, userID, chapterID, order, hasOrder); err != nil {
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

func deleteVirtualChaptersProgressForBookTx(ctx context.Context, tx *sql.Tx, userID, parentBookID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress WHERE user_id=? AND parent_book_id=?`, userID, parentBookID)
	return err
}

func deleteVirtualChaptersProgressForSeriesTx(ctx context.Context, tx *sql.Tx, userID, seriesID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress
WHERE user_id=? AND parent_book_id IN (SELECT id FROM books WHERE series_id=?)`, userID, seriesID)
	return err
}

func markVirtualChaptersCompletedForBookTx(ctx context.Context, tx *sql.Tx, userID, parentBookID, now string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
WHERE vc.parent_book_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, parentBookID)
	return err
}

func markVirtualChaptersCompletedForSeriesTx(ctx context.Context, tx *sql.Tx, userID, seriesID, now string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
WHERE vc.series_id=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, seriesID)
	return err
}

func syncVirtualChaptersForSeriesProgressTx(ctx context.Context, tx *sql.Tx, userID, seriesID string, lastBookNumberSortRead float64, now string) error {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM virtual_chapter_progress
WHERE user_id=? AND parent_book_id IN (
  SELECT b.id FROM books b WHERE b.series_id=? AND b.effective_number_sort>?
)`, userID, seriesID, lastBookNumberSortRead); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at)
SELECT ?, vc.id, vc.parent_book_id, vc.page_count, 1, ?, ?
FROM book_virtual_chapters vc
JOIN books b ON b.id=vc.parent_book_id
WHERE vc.series_id=? AND b.effective_number_sort<=?
ON CONFLICT(user_id,chapter_id) DO UPDATE SET
 page=excluded.page, completed=1, read_date=excluded.read_date, updated_at=excluded.updated_at`,
		userID, now, now, seriesID, lastBookNumberSortRead)
	return err
}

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

// VirtualChapterReaderOrder computes the 1-based reading order of a virtual chapter in its series.
func (s *Store) VirtualChapterReaderOrder(ctx context.Context, target VirtualChapterWithParent) (int, error) {
	var priorCount int
	err := s.db.QueryRowContext(ctx, `
SELECT coalesce(sum(CASE WHEN virtual_chapters_state='parsed' AND virtual_chapters_count>0 THEN virtual_chapters_count ELSE 1 END), 0)
FROM books
WHERE series_id=? AND library_id=?
  AND (effective_number_sort, name COLLATE NOCASE, id) < (?, ?, ?)`,
		target.Parent.SeriesID, target.Parent.LibraryID,
		target.Parent.NumberSort, target.Parent.Name, target.Parent.ID,
	).Scan(&priorCount)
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

// SeriesFlattenedBooksPage returns a paginated 2A flattened book/virtual-chapter list for seriesID.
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
	if scope, ok := UserScopeFromContext(ctx); ok && !q.DirectSeriesAccess && !scope.DisplaysLibrary(series.LibraryID) {
		return []FlattenedSeriesBookItem{}, 0, nil
	}
	userID := UserIDFromContext(ctx)
	whereClause, filterArgs := buildFlattenedSeriesFilterSQL(q)
	orderClause := buildFlattenedSeriesOrderSQL(q.Sort, q.Sorts)
	baseCTE := `
WITH _flat AS (
  SELECT b.id AS book_id, '' AS vc_id,
         b.effective_number_sort AS book_num, b.name AS book_name, b.id AS book_tie, 0 AS chap_idx,
         b.name AS item_name, b.sort_created_at AS sort_cre, b.sort_modified_at AS sort_mod,
         CASE WHEN p.book_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(p.page, 0) AS prog_page,
         coalesce(p.completed, 0) AS prog_done,
         coalesce(p.read_date, '') AS prog_read_at,
         coalesce(p.updated_at, '') AS prog_upd_at
  FROM books b
  LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
  WHERE b.series_id=? AND b.virtual_chapters_state<>'parsed'
  UNION ALL
  SELECT b.id AS book_id, vc.id AS vc_id,
         b.effective_number_sort AS book_num, b.name AS book_name, b.id AS book_tie, vc.chapter_index AS chap_idx,
         vc.title AS item_name, b.sort_created_at AS sort_cre, b.sort_modified_at AS sort_mod,
         CASE WHEN vp.chapter_id IS NOT NULL THEN 1 ELSE 0 END AS has_prog,
         coalesce(vp.page, 0) AS prog_page,
         coalesce(vp.completed, 0) AS prog_done,
         coalesce(vp.read_date, '') AS prog_read_at,
         coalesce(vp.updated_at, '') AS prog_upd_at
  FROM book_virtual_chapters vc
  JOIN books b ON b.id=vc.parent_book_id
  LEFT JOIN virtual_chapter_progress vp ON vp.user_id=? AND vp.chapter_id=vc.id
  WHERE vc.series_id=? AND b.virtual_chapters_state='parsed'
)`
	baseArgs := []any{userID, series.ID, userID, series.ID}
	countArgs := append(append([]any{}, baseArgs...), filterArgs...)
	var total int64
	//nolint:gosec // G202: whereClause consists strictly of static SQL predicates; values bound via ?
	if err := s.db.QueryRowContext(ctx, baseCTE+` SELECT COUNT(*) FROM _flat`+whereClause, countArgs...).Scan(&total); err != nil {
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
SELECT book_id, vc_id, has_prog, prog_page, prog_done, prog_read_at, prog_upd_at
FROM _flat`+whereClause+` ORDER BY `+orderClause+` LIMIT ? OFFSET ?`, pageArgs)
	if err != nil {
		return nil, 0, err
	}
	items, err := s.hydrateFlattenedSeriesItems(ctx, refs)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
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

func buildFlattenedSeriesFilterSQL(q BookQuery) (string, []any) {
	var preds []string
	var args []any
	if len(q.ReadStatus) > 0 {
		var statusPreds []string
		for _, raw := range q.ReadStatus {
			switch strings.ToUpper(strings.TrimSpace(raw)) {
			case "UNREAD":
				statusPreds = append(statusPreds, "has_prog=0")
			case "IN_PROGRESS":
				statusPreds = append(statusPreds, "(has_prog=1 AND prog_done=0)")
			case "READ":
				statusPreds = append(statusPreds, "(has_prog=1 AND prog_done=1)")
			}
		}
		if len(statusPreds) > 0 {
			preds = append(preds, "("+strings.Join(statusPreds, " OR ")+")")
		}
	}
	if kw := strings.TrimSpace(q.Search); kw != "" {
		like := "%" + escapeLike(kw) + "%"
		preds = append(preds, `(item_name LIKE ? ESCAPE '\' OR book_name LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	if len(preds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(preds, " AND "), args
}

func buildFlattenedSeriesOrderSQL(sortVal string, sorts []string) string {
	effective := normalizeCatalogSort(sortVal)
	if effective == "" && len(sorts) > 0 {
		effective = normalizeCatalogSort(sorts[0])
	}
	dir := sortDirection(effective)
	switch {
	case strings.HasPrefix(effective, "name"), strings.HasPrefix(effective, "metadata.title"):
		return fmt.Sprintf("item_name COLLATE NOCASE %s, chap_idx %s, book_tie %s", dir, dir, dir)
	case strings.HasPrefix(effective, "lastmodifieddate"):
		return fmt.Sprintf("sort_mod %s, book_num ASC, chap_idx ASC, book_tie ASC", dir)
	case strings.HasPrefix(effective, "createddate"):
		return fmt.Sprintf("sort_cre %s, book_num ASC, chap_idx ASC, book_tie ASC", dir)
	case strings.HasPrefix(effective, "readprogress.readdate"):
		return fmt.Sprintf("prog_read_at %s, book_num ASC, chap_idx ASC, book_tie ASC", dir)
	case strings.HasPrefix(effective, "metadata.numbersort"), strings.HasPrefix(effective, "numbersort"):
		if dir == "DESC" {
			return "book_num DESC, book_name COLLATE NOCASE DESC, book_tie DESC, chap_idx DESC"
		}
		return "book_num ASC, book_name COLLATE NOCASE ASC, book_tie ASC, chap_idx ASC"
	default:
		return "book_num ASC, book_name COLLATE NOCASE ASC, book_tie ASC, chap_idx ASC"
	}
}

// ListLibraryVirtualChapterCandidates lists books in libraryID eligible for batch virtual-chapter parsing.
// Uses idx_books_library_name(library_id, name) with zero full table scan.
func (s *Store) ListLibraryVirtualChapterCandidates(ctx context.Context, libraryID string, force bool) ([]Book, error) {
	query := `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.library_id=?`
	if !force {
		query += ` AND b.virtual_chapters_state='unparsed'`
	}
	query += ` ORDER BY b.name COLLATE NOCASE ASC, b.id ASC`
	rows, err := s.db.QueryContext(ctx, query, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBookRows(rows)
}

func updateScopedBooksWithVirtualResetTx(ctx context.Context, tx *sql.Tx, libraryID, now, seenScanID string, books []scopedDesiredBook) error {
	var resetIDs []string
	for _, db := range books {
		if _, err := tx.ExecContext(ctx, `
UPDATE books SET
 series_id=?,parent_cid=?,name=?,size=?,raw_size=?,need_size_calibration=?,resource_key=?,pick_code=?,sha1=?,
 file_created_at=?,file_modified_at=?,number_sort=?,
 content_updated_at=?,sort_created_at=?,sort_modified_at=?,
 updated_at=?,seen_scan_id=?
WHERE library_id=? AND file_id=?`,
			db.SeriesID, db.ParentCID, db.Name, db.Size, db.RawSize, db.NeedSizeCalibration, db.ResourceKey, db.PickCode, db.SHA1,
			nullableString(db.FileCreatedAt), nullableString(db.FileModifiedAt), db.NumberSort,
			db.ContentUpdatedAt, db.SortCreatedAt, db.SortModifiedAt,
			now, seenScanID,
			libraryID, db.FileID); err != nil {
			return err
		}
		if db.ResetVirtualChapters && db.ID != "" {
			resetIDs = append(resetIDs, db.ID)
		}
	}
	return resetBookVirtualChaptersTx(ctx, tx, resetIDs)
}

func finishScanBooksUpsertTx(ctx context.Context, tx *sql.Tx, libraryID, runID string) error {
	if err := backfillMissingScanShortIDsTx(ctx, tx, "books", libraryID, runID); err != nil {
		return err
	}
	return pruneUnparsedVirtualChaptersInLibraryTx(ctx, tx, libraryID)
}

func resetUnionBookDerivedStateTx(ctx context.Context, tx *sql.Tx, epubStateResets, archiveChanges []string) error {
	if err := execChunkedDelete(ctx, tx, `DELETE FROM zip_indexes WHERE book_id IN `, epubStateResets); err != nil {
		return err
	}
	for _, chunk := range chunkStrings(epubStateResets, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE id IN (?...) AND (epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>'')`, len(chunk)), args...); err != nil {
			return err
		}
	}
	return resetBookVirtualChaptersTx(ctx, tx, archiveChanges)
}

func finishBookProgressWriteTx(ctx context.Context, tx *sql.Tx, userID, bookID string, completed bool, now string) error {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND (book_id=? OR book_id IN (SELECT source_book_id FROM union_book_sources WHERE union_book_id=?))`,
		userID, bookID, bookID); err != nil {
		return err
	}
	if completed {
		return markVirtualChaptersCompletedForBookTx(ctx, tx, userID, bookID, now)
	}
	return nil
}
