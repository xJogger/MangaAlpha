// Single-archive multi-subfolder virtual chapters persistence, parent-authoritative lookup,
// scan invalidation, and union regroup/reassignment state migration.
// INVARIANT(§5.17)

package database

import (
	"context"
	"database/sql"
	"errors"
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

// pruneUnparsedVirtualChaptersInLibraryTx removes stale virtual chapter rows only for books
// touched in runID whose content change reset virtual_chapters_state back to 'unparsed',
// driving via idx_books_seen_scan(library_id, seen_scan_id) and idx_book_virtual_chapters_library(library_id, parent_book_id)
// so 0-change full scans do O(log N) work instead of scanning all book_virtual_chapters.
func pruneUnparsedVirtualChaptersInLibraryTx(ctx context.Context, tx *sql.Tx, libraryID, runID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM book_virtual_chapters
WHERE library_id=?
  AND parent_book_id IN (
    SELECT b.id FROM books b INDEXED BY idx_books_seen_scan
    WHERE b.library_id=? AND b.seen_scan_id=? AND b.virtual_chapters_state='unparsed'
  )`, libraryID, libraryID, runID)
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

// VirtualChapterByID resolves a 13-char TSID virtual chapter and enforces exact parent book
// authorization (UserScope, enabled library, hidden union member, and NSFW visibility).
// Strictly rejects union alias redirects (parent.ID != vc.ParentBookID) so an absorbed
// physical layer's vc_id can never slice pages or clobber progress on a different union replica.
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
	if parent.ID != vc.ParentBookID {
		return VirtualChapterWithParent{}, sql.ErrNoRows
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
	return pruneUnparsedVirtualChaptersInLibraryTx(ctx, tx, libraryID, runID)
}

func resetUnionBookDerivedStateTx(ctx context.Context, tx *sql.Tx, epubStateResets, archiveChanges []string, updatedBooks []unionBookRow) error {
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
	if err := resetBookVirtualChaptersTx(ctx, tx, archiveChanges); err != nil {
		return err
	}
	return syncUnionVirtualChaptersSeriesTx(ctx, tx, updatedBooks)
}

// syncUnionVirtualChaptersSeriesTx keeps book_virtual_chapters.series_id synchronized when
// writeUnionBookChanges updates an existing union book's series_id in place (archiveChanged=false).
func syncUnionVirtualChaptersSeriesTx(ctx context.Context, tx *sql.Tx, updates []unionBookRow) error {
	if len(updates) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
UPDATE book_virtual_chapters SET series_id=? WHERE parent_book_id=? AND series_id<>?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, row := range updates {
		if row.Book == nil || row.Book.ID == "" || row.SeriesID == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, row.SeriesID, row.Book.ID, row.SeriesID); err != nil {
			return err
		}
	}
	return nil
}

// moveUnionRegroupVirtualChaptersTx migrates virtual chapters, user chapter progress,
// tombstones, write-order tokens, and parent virtual_chapters_state/count across union
// book regrouping (temp.union_regroup_books) before deleteUnionCatalogRows cascades old_id.
func moveUnionRegroupVirtualChaptersTx(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		// 1. Same book ID moved to a new series (same archive): update series_id in place.
		`UPDATE book_virtual_chapters AS vc
SET series_id = m.new_series
FROM union_regroup_books m
WHERE m.same_archive = 1 AND m.old_id = m.new_id
  AND vc.parent_book_id = m.old_id AND vc.series_id <> m.new_series`,

		// 2. Different book ID (same archive) whose destination has no virtual chapters yet:
		// move book_virtual_chapters directly (preserving vc_id and write_order FK rows).
		`WITH winners AS MATERIALIZED (
  SELECT m.old_id, m.new_id, m.new_series,
         row_number() OVER (PARTITION BY m.new_id ORDER BY m.old_id) AS rn
  FROM union_regroup_books m
  JOIN books old ON old.id = m.old_id
  WHERE m.same_archive = 1 AND m.old_id <> m.new_id
    AND old.virtual_chapters_state = 'parsed'
    AND NOT EXISTS (SELECT 1 FROM book_virtual_chapters existing WHERE existing.parent_book_id = m.new_id)
)
UPDATE book_virtual_chapters AS vc
SET parent_book_id = w.new_id, series_id = w.new_series
FROM winners w
WHERE w.rn = 1 AND vc.parent_book_id = w.old_id`,

		// 3. Reparent progress and tombstone parent_book_id for directly moved chapters so
		// deleting old_id cannot ON DELETE CASCADE surviving child progress rows.
		`UPDATE virtual_chapter_progress AS vp
SET parent_book_id = vc.parent_book_id
FROM union_regroup_books m
JOIN book_virtual_chapters vc ON vc.parent_book_id = m.new_id
WHERE m.same_archive = 1 AND m.old_id <> m.new_id
  AND vp.chapter_id = vc.id AND vp.parent_book_id = m.old_id`,

		`UPDATE virtual_chapter_progress_tombstones AS vt
SET parent_book_id = vc.parent_book_id
FROM union_regroup_books m
JOIN book_virtual_chapters vc ON vc.parent_book_id = m.new_id
WHERE m.same_archive = 1 AND m.old_id <> m.new_id
  AND vt.chapter_id = vc.id AND vt.parent_book_id = m.old_id`,

		// 4. Destination already has verified chapters (e.g. same_archive merge or cross-replica
		// regroup): merge per-chapter progress (clamped to destination page_count), tombstones,
		// and write-order by matching folder_prefix without trusting source page offsets.
		`INSERT INTO virtual_chapter_progress(user_id, chapter_id, parent_book_id, page, completed, read_date, updated_at)
SELECT vp.user_id, nvc.id, m.new_id, min(vp.page, nvc.page_count), vp.completed, vp.read_date, vp.updated_at
FROM union_regroup_books m
JOIN book_virtual_chapters ovc ON ovc.parent_book_id = m.old_id
JOIN book_virtual_chapters nvc ON nvc.parent_book_id = m.new_id AND nvc.folder_prefix = ovc.folder_prefix
JOIN virtual_chapter_progress vp ON vp.chapter_id = ovc.id
WHERE m.old_id <> m.new_id
ORDER BY m.old_id
ON CONFLICT(user_id, chapter_id) DO UPDATE SET
  parent_book_id = excluded.parent_book_id,
  page = excluded.page,
  completed = excluded.completed,
  read_date = excluded.read_date,
  updated_at = excluded.updated_at
WHERE rtrim(excluded.updated_at, 'Z') > rtrim(virtual_chapter_progress.updated_at, 'Z')`,

		`INSERT INTO virtual_chapter_progress_tombstones(user_id, chapter_id, parent_book_id, deleted_at)
SELECT vt.user_id, nvc.id, m.new_id, vt.deleted_at
FROM union_regroup_books m
JOIN book_virtual_chapters ovc ON ovc.parent_book_id = m.old_id
JOIN book_virtual_chapters nvc ON nvc.parent_book_id = m.new_id AND nvc.folder_prefix = ovc.folder_prefix
JOIN virtual_chapter_progress_tombstones vt ON vt.chapter_id = ovc.id
WHERE m.old_id <> m.new_id
ORDER BY m.old_id
ON CONFLICT(user_id, chapter_id) DO UPDATE SET
  parent_book_id = excluded.parent_book_id,
  deleted_at = excluded.deleted_at
WHERE rtrim(excluded.deleted_at, 'Z') > rtrim(virtual_chapter_progress_tombstones.deleted_at, 'Z')`,

		`INSERT INTO virtual_chapter_progress_write_order(user_id, chapter_id, writer_id, sequence, updated_at)
SELECT wo.user_id, nvc.id, wo.writer_id, wo.sequence, wo.updated_at
FROM union_regroup_books m
JOIN book_virtual_chapters ovc ON ovc.parent_book_id = m.old_id
JOIN book_virtual_chapters nvc ON nvc.parent_book_id = m.new_id AND nvc.folder_prefix = ovc.folder_prefix
JOIN virtual_chapter_progress_write_order wo ON wo.chapter_id = ovc.id
WHERE m.old_id <> m.new_id
ORDER BY m.old_id
ON CONFLICT(user_id, chapter_id, writer_id) DO UPDATE SET
  sequence = excluded.sequence,
  updated_at = excluded.updated_at
WHERE excluded.sequence > virtual_chapter_progress_write_order.sequence`,

		// 5. Reconcile tombstone dominance on merged destination books.
		`DELETE FROM virtual_chapter_progress AS vp
WHERE vp.parent_book_id IN (SELECT new_id FROM union_regroup_books)
  AND EXISTS (
    SELECT 1 FROM virtual_chapter_progress_tombstones vt
    WHERE vt.user_id = vp.user_id AND vt.chapter_id = vp.chapter_id
      AND rtrim(vt.deleted_at, 'Z') >= rtrim(vp.updated_at, 'Z')
  )`,

		`DELETE FROM virtual_chapter_progress_tombstones AS vt
WHERE vt.parent_book_id IN (SELECT new_id FROM union_regroup_books)
  AND EXISTS (
    SELECT 1 FROM virtual_chapter_progress vp
    WHERE vp.user_id = vt.user_id AND vp.chapter_id = vt.chapter_id
  )`,

		// 6. Synchronize destination books.(virtual_chapters_state, virtual_chapters_count).
		`UPDATE books AS new
SET virtual_chapters_state = CASE
      WHEN (SELECT COUNT(*) FROM book_virtual_chapters vc WHERE vc.parent_book_id = new.id) >= 2 THEN 'parsed'
      WHEN new.virtual_chapters_state = 'unparsed' AND old.virtual_chapters_state = 'single' THEN 'single'
      ELSE new.virtual_chapters_state
    END,
    virtual_chapters_count = CASE
      WHEN (SELECT COUNT(*) FROM book_virtual_chapters vc WHERE vc.parent_book_id = new.id) >= 2
        THEN (SELECT COUNT(*) FROM book_virtual_chapters vc WHERE vc.parent_book_id = new.id)
      ELSE new.virtual_chapters_count
    END
FROM union_regroup_books m
JOIN books old ON old.id = m.old_id
WHERE m.same_archive = 1 AND m.old_id <> m.new_id AND new.id = m.new_id
  AND (
    (SELECT COUNT(*) FROM book_virtual_chapters vc WHERE vc.parent_book_id = new.id) >= 2
    OR (new.virtual_chapters_state = 'unparsed' AND old.virtual_chapters_state = 'single')
  )`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
