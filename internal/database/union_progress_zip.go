package database

// INVARIANT(§2.3, §4.2, §4.3)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

const insertUnionSeriesPrefix = `INSERT INTO series(
 id,short_id,library_id,cid,name,relative_path,one_shot,one_shot_override,file_modified_at,
 books_count,latest_book_modified_at,latest_book_created_at,
 ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,
 created_at,updated_at,seen_scan_id
) VALUES `

const insertUnionBookPrefix = `INSERT INTO books(
 id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,epub_mode_override,
 content_updated_at,sort_created_at,sort_modified_at,
 created_at,updated_at,seen_scan_id
) VALUES `

const insertUnionSeriesSrcPrefix = `INSERT INTO union_series_sources(union_series_id,priority,source_series_id,source_library_id) VALUES `

const insertUnionBookSrcPrefix = `INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size) VALUES `

func buildMultiInsertSQL(prefix, rowTuple string, rows int) string {
	var sb strings.Builder
	sb.Grow(len(prefix) + rows*(len(rowTuple)+1))
	sb.WriteString(prefix)
	for i := 0; i < rows; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(rowTuple)
	}
	return sb.String()
}

func insertUnionRows[T any](ctx context.Context, tx *sql.Tx, prefix, tuple string, batchRows, columns int,
	rows []T, appendRow func([]any, T) []any,
) error {
	if len(rows) == 0 {
		return nil
	}
	var stmt *sql.Stmt
	if len(rows) >= batchRows {
		s, err := tx.PrepareContext(ctx, buildMultiInsertSQL(prefix, tuple, batchRows))
		if err != nil {
			return err
		}
		defer s.Close()
		stmt = s
	}
	args := make([]any, 0, min(batchRows, len(rows))*columns)
	for batch := range slices.Chunk(rows, batchRows) {
		args = args[:0]
		for _, row := range batch {
			args = appendRow(args, row)
		}
		var err error
		if len(batch) == batchRows {
			_, err = stmt.ExecContext(ctx, args...)
		} else {
			_, err = tx.ExecContext(ctx, buildMultiInsertSQL(prefix, tuple, len(batch)), args...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func writeUnionSeriesChanges(ctx context.Context, tx *sql.Tx, libraryID string, changes []unionSeriesChange) error {
	var inserts, updates []*unionMergedSeries
	var sourceDeletes []string
	var sources []unionSeriesSrcRow
	for _, change := range changes {
		ms := change.series
		if change.insert {
			inserts = append(inserts, ms)
		} else if change.update {
			updates = append(updates, ms)
		}
		if change.replaceSources {
			if !change.insert {
				sourceDeletes = append(sourceDeletes, ms.ID)
			}
			for _, src := range ms.Sources {
				sources = append(sources, unionSeriesSrcRow{UnionSeriesID: ms.ID, Src: src})
			}
		}
	}
	if len(sourceDeletes) > 0 {
		if err := writebackDepartingUnionSeriesTx(ctx, tx, changes, sourceDeletes); err != nil {
			return err
		}
	}
	if err := execChunkedDelete(ctx, tx, `DELETE FROM union_series_sources WHERE union_series_id IN `, sourceDeletes); err != nil {
		return err
	}
	if err := insertUnionRows(ctx, tx, insertUnionSeriesPrefix, `(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'union')`, unionSeriesBatchRows, 18,
		inserts, func(args []any, ms *unionMergedSeries) []any {
			return append(args, ms.ID, ms.ShortID, libraryID, ms.CID, ms.Name, ms.RelativePath,
				ms.OneShot, ms.OneShotOverride, ms.FileModifiedAt, ms.BooksCount,
				ms.LatestBookModifiedAt, ms.LatestBookCreatedAt,
				ms.IngestBatchAt, ms.LatestBookContentUpdatedAt, ms.SortModifiedAt, ms.SortCreatedAt,
				ms.CreatedAt, ms.UpdatedAt)
		}); err != nil {
		return err
	}
	if len(updates) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
UPDATE series SET
 cid=?,name=?,relative_path=?,one_shot=?,one_shot_override=?,file_modified_at=?,
 books_count=?,latest_book_modified_at=?,latest_book_created_at=?,
 ingest_batch_at=?,latest_book_content_updated_at=?,sort_modified_at=?,sort_created_at=?,updated_at=?
WHERE id=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, ms := range updates {
			if _, err := stmt.ExecContext(ctx,
				ms.CID, ms.Name, ms.RelativePath, ms.OneShot, ms.OneShotOverride, ms.FileModifiedAt,
				ms.BooksCount, ms.LatestBookModifiedAt, ms.LatestBookCreatedAt,
				ms.IngestBatchAt, ms.LatestBookContentUpdatedAt, ms.SortModifiedAt, ms.SortCreatedAt, ms.UpdatedAt, ms.ID,
			); err != nil {
				return err
			}
		}
	}
	return insertUnionRows(ctx, tx, insertUnionSeriesSrcPrefix, `(?,?,?,?)`, unionSeriesSrcBatchRows, 4,
		sources, func(args []any, row unionSeriesSrcRow) []any {
			return append(args, row.UnionSeriesID, row.Src.Priority, row.Src.SeriesID, row.Src.LibraryID)
		})
}

func writeUnionBookChanges(ctx context.Context, tx *sql.Tx, libraryID, now string, changes []unionBookChange, incremental bool) (bool, error) {
	var inserts, updates []unionBookRow
	var sourceDeletes, archiveChanges, epubStateResets, syncForceSources []string
	var sources []unionBookSrcRow
	seenReset := make(map[string]struct{})
	seenSyncForce := make(map[string]struct{})
	for _, change := range changes {
		mb := change.Book
		if change.insert {
			inserts = append(inserts, change.unionBookRow)
		} else if change.update {
			updates = append(updates, change.unionBookRow)
		}
		if change.replaceSources {
			if !change.insert {
				sourceDeletes = append(sourceDeletes, mb.ID)
			}
			for _, src := range mb.Sources {
				sources = append(sources, unionBookSrcRow{UnionBookID: mb.ID, Src: src})
			}
		}
		if change.archiveChanged {
			archiveChanges = append(archiveChanges, mb.ID)
		}
		if change.archiveChanged || change.epubModeChanged {
			if _, dup := seenReset[mb.ID]; !dup {
				seenReset[mb.ID] = struct{}{}
				epubStateResets = append(epubStateResets, mb.ID)
			}
		}
		for _, srcID := range change.syncForceSourceIDs {
			if srcID == "" {
				continue
			}
			if _, dup := seenSyncForce[srcID]; !dup {
				seenSyncForce[srcID] = struct{}{}
				syncForceSources = append(syncForceSources, srcID)
			}
		}
	}
	if len(sourceDeletes) > 0 {
		if err := writebackDepartingUnionBooksTx(ctx, tx, changes, sourceDeletes); err != nil {
			return false, err
		}
	}
	if err := execChunkedDelete(ctx, tx, `DELETE FROM union_book_sources WHERE union_book_id IN `, sourceDeletes); err != nil {
		return false, err
	}
	if err := insertUnionRows(ctx, tx, insertUnionBookPrefix, `(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'union')`, unionBookBatchRows, 19,
		inserts, func(args []any, row unionBookRow) []any {
			mb := row.Book
			createdAt := firstNonEmpty(mb.CreatedAt, now)
			return append(args, mb.ID, mb.ShortID, row.SeriesID, libraryID, mb.FileID, row.ParentCID, mb.Name,
				mb.Size, mb.PickCode, mb.SHA1, mb.FileCreatedAt, mb.FileModifiedAt, mb.NumberSort, mb.EPUBModeOverride,
				mb.ContentUpdatedAt, mb.SortCreatedAt, mb.SortModifiedAt, createdAt, now)
		}); err != nil {
		return false, err
	}
	if len(updates) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
UPDATE books SET
 series_id=?,file_id=?,parent_cid=?,name=?,size=?,pick_code=?,sha1=?,
 file_created_at=?,file_modified_at=?,number_sort=?,epub_mode_override=?,
 created_at=?,content_updated_at=?,sort_created_at=?,sort_modified_at=?,updated_at=?
WHERE id=?`)
		if err != nil {
			return false, err
		}
		defer stmt.Close()
		for _, row := range updates {
			mb := row.Book
			createdAt := firstNonEmpty(mb.CreatedAt, now)
			if _, err := stmt.ExecContext(ctx,
				row.SeriesID, mb.FileID, row.ParentCID, mb.Name, mb.Size, mb.PickCode, mb.SHA1,
				mb.FileCreatedAt, mb.FileModifiedAt, mb.NumberSort, mb.EPUBModeOverride,
				createdAt, mb.ContentUpdatedAt, mb.SortCreatedAt, mb.SortModifiedAt, now, mb.ID,
			); err != nil {
				return false, err
			}
		}
	}
	if err := insertUnionRows(ctx, tx, insertUnionBookSrcPrefix, `(?,?,?,?,?)`, unionBookSrcBatchRows, 5,
		sources, func(args []any, row unionBookSrcRow) []any {
			return append(args, row.UnionBookID, row.Src.Priority, row.Src.BookID, row.Src.LibraryID, row.Src.Size)
		}); err != nil {
		return false, err
	}
	if err := execChunkedDelete(ctx, tx, `DELETE FROM zip_indexes WHERE book_id IN `, epubStateResets); err != nil {
		return false, err
	}
	if len(epubStateResets) > 0 {
		for _, chunk := range chunkStrings(epubStateResets, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE id IN (?...) AND (epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>'')`, len(chunk)), args...); err != nil {
				return false, err
			}
		}
	}
	if len(syncForceSources) > 0 {
		for _, chunk := range chunkStrings(syncForceSources, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
DELETE FROM zip_indexes WHERE book_id IN (?...)
 AND EXISTS (SELECT 1 FROM books b WHERE b.id=zip_indexes.book_id AND b.epub_mode_override<>'force_images')`, len(chunk)), args...); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE books SET epub_mode_override='force_images',epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE id IN (?...) AND epub_mode_override<>'force_images'`, len(chunk)), args...); err != nil {
				return false, err
			}
		}
	}
	if incremental && len(archiveChanges) > 0 {
		// Keep the need to refresh the ComicInfo cache across cancellation or restart,
		// including archive replacements that retain the same source ID and size.
		ids, err := json.Marshal(archiveChanges)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE book_metadata SET comicinfo_version='',comicinfo_status='',updated_at=?
WHERE book_id IN (SELECT value FROM json_each(?)) AND (comicinfo_version<>'' OR comicinfo_status<>'')`, now, string(ids)); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO union_book_metadata_dirty(library_id,book_id)
SELECT ?,value FROM json_each(?) WHERE true ON CONFLICT DO NOTHING`, libraryID, string(ids)); err != nil {
			return false, err
		}
	}
	return len(archiveChanges) > 0 || len(epubStateResets) > 0 || len(syncForceSources) > 0, nil
}

type unionReadProgressRow struct {
	userID, bookID, seriesID string
	completed                int
	page                     sql.NullInt64
	readDate, completedAt    sql.NullString
	updatedAt                string
}

type unionProgressTombstoneRow struct {
	userID, bookID, seriesID string
	deletedAt                string
}

type unionPageProgressRow struct {
	userID, bookID, seriesID string
	lastLoaded, maxLoaded    int
	pageCount                int
	updatedAt                string
}

func queryUnionReadProgressTombstonesToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]unionProgressTombstoneRow, error) {
	// Drive from book_read_progress_tombstones (small) via idx_union_book_sources_src instead of scanning all union books.
	rows, err := q.QueryContext(ctx, `
SELECT st.user_id, ub.id, ub.series_id, st.deleted_at
FROM book_read_progress_tombstones st
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=st.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
LEFT JOIN book_read_progress up ON up.user_id=st.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=st.user_id AND ut.book_id=ub.id
WHERE (up.book_id IS NULL OR rtrim(st.deleted_at,'Z') >= rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(st.deleted_at,'Z') > rtrim(ut.deleted_at,'Z'))
ORDER BY st.user_id ASC, ub.id ASC, rtrim(st.deleted_at,'Z') DESC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chosen []unionProgressTombstoneRow
	seen := map[string]bool{}
	for rows.Next() {
		var r unionProgressTombstoneRow
		if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.deletedAt); err != nil {
			return nil, err
		}
		key := r.userID + "\x00" + r.bookID
		if !seen[key] {
			seen[key] = true
			chosen = append(chosen, r)
		}
	}
	return chosen, rows.Err()
}

// writeUnionProgressTombstonesTx propagates physical source reset tombstones onto union books
// while atomically refusing to clobber strictly newer union progress written concurrently.
func writeUnionProgressTombstonesTx(ctx context.Context, tx *sql.Tx, rows []unionProgressTombstoneRow) error {
	if len(rows) == 0 {
		return nil
	}
	insTomb, err := tx.PrepareContext(ctx, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
SELECT ?,?,?,?
WHERE NOT EXISTS (
  SELECT 1 FROM book_read_progress p
  WHERE p.user_id=? AND p.book_id=? AND rtrim(p.updated_at,'Z') > rtrim(?,'Z')
)
ON CONFLICT(user_id,book_id) DO UPDATE SET
  series_id=excluded.series_id,
  deleted_at=excluded.deleted_at
WHERE rtrim(excluded.deleted_at,'Z') > rtrim(book_read_progress_tombstones.deleted_at,'Z')`)
	if err != nil {
		return err
	}
	defer insTomb.Close()
	delRead, err := tx.PrepareContext(ctx, `
DELETE FROM book_read_progress
WHERE user_id=? AND book_id=? AND rtrim(updated_at,'Z') <= rtrim(?,'Z')`)
	if err != nil {
		return err
	}
	defer delRead.Close()
	delPage, err := tx.PrepareContext(ctx, `
DELETE FROM book_page_progress
WHERE user_id=? AND book_id=? AND rtrim(updated_at,'Z') <= rtrim(?,'Z')`)
	if err != nil {
		return err
	}
	defer delPage.Close()
	for _, r := range rows {
		if _, err := insTomb.ExecContext(ctx,
			r.userID, r.bookID, r.seriesID, r.deletedAt,
			r.userID, r.bookID, r.deletedAt,
		); err != nil {
			return err
		}
		if _, err := delRead.ExecContext(ctx, r.userID, r.bookID, r.deletedAt); err != nil {
			return err
		}
		if _, err := delPage.ExecContext(ctx, r.userID, r.bookID, r.deletedAt); err != nil {
			return err
		}
	}
	return nil
}

func queryUnionReadProgressToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]unionReadProgressRow, error) {
	// Drive from book_read_progress (small) via idx_union_book_sources_src instead of scanning all union books.
	rows, err := q.QueryContext(ctx, `
SELECT sp.user_id, ub.id, ub.series_id, sp.completed, sp.page, sp.read_date, sp.completed_at, sp.updated_at
FROM book_read_progress sp
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=sp.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
LEFT JOIN book_read_progress up ON up.user_id=sp.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=sp.user_id AND ut.book_id=ub.id
LEFT JOIN book_read_progress_tombstones st ON st.user_id=sp.user_id AND st.book_id=sp.book_id
WHERE (up.book_id IS NULL OR rtrim(sp.updated_at,'Z') > rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(ut.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
  AND (st.book_id IS NULL OR rtrim(st.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
ORDER BY sp.user_id ASC, ub.id ASC, rtrim(sp.updated_at,'Z') DESC, sp.completed DESC, ubs.priority ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chosen []unionReadProgressRow
	seen := map[string]bool{}
	for rows.Next() {
		var r unionReadProgressRow
		if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.completed, &r.page, &r.readDate, &r.completedAt, &r.updatedAt); err != nil {
			return nil, err
		}
		key := r.userID + "\x00" + r.bookID
		if !seen[key] {
			seen[key] = true
			chosen = append(chosen, r)
		}
	}
	return chosen, rows.Err()
}

func queryUnionPageProgressToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]unionPageProgressRow, error) {
	rows, err := q.QueryContext(ctx, `
SELECT sp.user_id, ub.id, ub.series_id, sp.last_loaded_page, sp.max_loaded_page, sp.page_count, sp.updated_at
FROM book_page_progress sp
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=sp.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
LEFT JOIN book_page_progress up ON up.user_id=sp.user_id AND up.book_id=ub.id
LEFT JOIN book_read_progress_tombstones ut ON ut.user_id=sp.user_id AND ut.book_id=ub.id
LEFT JOIN book_read_progress_tombstones st ON st.user_id=sp.user_id AND st.book_id=sp.book_id
WHERE (up.book_id IS NULL OR rtrim(sp.updated_at,'Z') > rtrim(up.updated_at,'Z'))
  AND (ut.book_id IS NULL OR rtrim(ut.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
  AND (st.book_id IS NULL OR rtrim(st.deleted_at,'Z') < rtrim(sp.updated_at,'Z'))
ORDER BY sp.user_id ASC, ub.id ASC, rtrim(sp.updated_at,'Z') DESC, ubs.priority ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chosen []unionPageProgressRow
	seen := map[string]bool{}
	for rows.Next() {
		var r unionPageProgressRow
		if err := rows.Scan(&r.userID, &r.bookID, &r.seriesID, &r.lastLoaded, &r.maxLoaded, &r.pageCount, &r.updatedAt); err != nil {
			return nil, err
		}
		key := r.userID + "\x00" + r.bookID
		if !seen[key] {
			seen[key] = true
			chosen = append(chosen, r)
		}
	}
	return chosen, rows.Err()
}

// writeUnionReadProgressTx merges union/physical read progress by newer updated_at while enforcing atomic tombstone checks inside the write transaction.
func writeUnionReadProgressTx(ctx context.Context, tx *sql.Tx, rows []unionReadProgressRow) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
SELECT ?,?,?,?,?,?,?,?
WHERE NOT EXISTS (
  SELECT 1 FROM book_read_progress_tombstones t
  WHERE t.user_id=? AND t.book_id=? AND rtrim(t.deleted_at,'Z') >= rtrim(?,'Z')
)
ON CONFLICT(user_id,book_id) DO UPDATE SET
  series_id=excluded.series_id,
  completed=excluded.completed,
  page=excluded.page,
  read_date=excluded.read_date,
  completed_at=excluded.completed_at,
  updated_at=excluded.updated_at
WHERE rtrim(excluded.updated_at,'Z') > rtrim(book_read_progress.updated_at,'Z')`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	delTomb, err := tx.PrepareContext(ctx, `
DELETE FROM book_read_progress_tombstones
WHERE user_id=? AND book_id=? AND rtrim(deleted_at,'Z') < rtrim(?,'Z')`)
	if err != nil {
		return err
	}
	defer delTomb.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx,
			r.userID, r.bookID, r.seriesID, r.completed, r.page, r.readDate, r.completedAt, r.updatedAt,
			r.userID, r.bookID, r.updatedAt,
		); err != nil {
			return err
		}
		if _, err := delTomb.ExecContext(ctx, r.userID, r.bookID, r.updatedAt); err != nil {
			return err
		}
	}
	return nil
}

func writeUnionPageProgressTx(ctx context.Context, tx *sql.Tx, rows []unionPageProgressRow) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
SELECT ?,?,?,?,?,?,?
WHERE NOT EXISTS (
  SELECT 1 FROM book_read_progress_tombstones t
  WHERE t.user_id=? AND t.book_id=? AND rtrim(t.deleted_at,'Z') >= rtrim(?,'Z')
)
ON CONFLICT(user_id,book_id) DO UPDATE SET
  series_id=excluded.series_id,
  last_loaded_page=excluded.last_loaded_page,
  max_loaded_page=excluded.max_loaded_page,
  page_count=excluded.page_count,
  updated_at=excluded.updated_at
WHERE rtrim(excluded.updated_at,'Z') > rtrim(book_page_progress.updated_at,'Z')`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx,
			r.userID, r.bookID, r.seriesID, r.lastLoaded, r.maxLoaded, r.pageCount, r.updatedAt,
			r.userID, r.bookID, r.updatedAt,
		); err != nil {
			return err
		}
	}
	return nil
}

func inheritUnionProgressTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID string,
	enableBulk func() error,
) (int, int, error) {
	tombChosen, err := queryUnionReadProgressTombstonesToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, 0, err
	}
	if len(tombChosen) > 0 {
		if err := enableBulk(); err != nil {
			return 0, 0, err
		}
		if err := writeUnionProgressTombstonesTx(ctx, tx, tombChosen); err != nil {
			return 0, 0, err
		}
	}
	chosen, err := queryUnionReadProgressToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, 0, err
	}
	pageChosen, err := queryUnionPageProgressToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, 0, err
	}
	if len(chosen) > 0 {
		if err := enableBulk(); err != nil {
			return 0, 0, err
		}
		if err := writeUnionReadProgressTx(ctx, tx, chosen); err != nil {
			return 0, 0, err
		}
	}
	if len(pageChosen) > 0 {
		if err := writeUnionPageProgressTx(ctx, tx, pageChosen); err != nil {
			return 0, 0, err
		}
	}
	return len(chosen) + len(tombChosen), len(pageChosen), nil
}

func inheritUnionProgressChunked(
	ctx context.Context,
	q catalogQuerier,
	unionLibraryID string,
	writePhaseChunk func(func(*sql.Tx, func() error) (bool, bool, error)) error,
) (int, error) {
	tombChosen, err := queryUnionReadProgressTombstonesToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return 0, err
	}
	for chunk := range slices.Chunk(tombChosen, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			if err := enableBulk(); err != nil {
				return false, false, err
			}
			return false, true, writeUnionProgressTombstonesTx(ctx, tx, chunk)
		}); err != nil {
			return 0, err
		}
	}
	chosen, err := queryUnionReadProgressToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return 0, err
	}
	for chunk := range slices.Chunk(chosen, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			if err := enableBulk(); err != nil {
				return false, false, err
			}
			return false, true, writeUnionReadProgressTx(ctx, tx, chunk)
		}); err != nil {
			return 0, err
		}
	}
	pageChosen, err := queryUnionPageProgressToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return len(chosen) + len(tombChosen), err
	}
	for chunk := range slices.Chunk(pageChosen, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, _ func() error) (bool, bool, error) {
			return false, false, writeUnionPageProgressTx(ctx, tx, chunk)
		}); err != nil {
			return len(chosen) + len(tombChosen), err
		}
	}
	return len(chosen) + len(tombChosen), nil
}

func archiveBookFormat(name string) string {
	if IsEPUBFileName(name) {
		return "epub"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".zip", ".cbz":
		return "zip"
	case ".rar", ".cbr":
		return "rar"
	case ".pdf":
		return "pdf"
	default:
		return ""
	}
}

// unionBookArchiveVersion mirrors archive.BookVersion so inherited union zip_indexes
// rows validate cleanly against the materialized union Book.
func unionBookArchiveVersion(fileID, name string, size int64, sha1 string, fileModifiedAt sql.NullString) string {
	modified := ""
	if parsed := parseNullableTime(fileModifiedAt); parsed != nil {
		modified = parsed.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s:%s:%d:%s:%s", fileID, archiveBookFormat(name), size, sha1, modified)
}

type unionZipSyncRow struct {
	bookID, fileID, name, sha1 string
	size                       int64
	fileModifiedAt             sql.NullString
	sourceBookID               string
	createdAt, updatedAt       string
	pageCount                  int
	durationNS                 int64
}

func shouldDriveUnionZipSyncForward(ctx context.Context, q catalogQuerier, unionLibraryID string) bool {
	var globalZipCount int64
	var initialized int
	if err := q.QueryRowContext(ctx, `SELECT initialized, zip_index_count FROM global_stats_rollup WHERE id=1`).Scan(&initialized, &globalZipCount); err != nil || initialized != 1 || globalZipCount <= 2000 {
		return false
	}
	// Bounded index-only probe: if the union library has fewer than half of global
	// zip_indexes, driving from books(idx_books_library_size) avoids scanning a
	// huge global zip_indexes covering index for a tiny union library.
	var marker int
	err := q.QueryRowContext(ctx, `
SELECT 1 FROM books INDEXED BY idx_books_library_size
WHERE library_id=?
LIMIT 1 OFFSET ?`, unionLibraryID, globalZipCount/2).Scan(&marker)
	return errors.Is(err, sql.ErrNoRows)
}

func queryUnionZipIndexesToSync(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]unionZipSyncRow, error) {
	// Adaptive drive direction:
	//  - Forward (small union library inside a large DB with many zip_indexes):
	//    books(idx_books_library_size) -> union_book_sources PK -> zip_indexes(idx_zip_indexes_summary).
	//  - Reverse (large union library or sparse zip_indexes):
	//    zip_indexes(idx_zip_indexes_summary) -> union_book_sources(idx_union_book_sources_src) -> books PK.
	// Both directions enforce INDEXED BY idx_zip_indexes_summary, source_size=ub.size,
	// minimum priority winner, and skip EPUB cross-replica copies.
	const reverseSQL = `
SELECT ub.id, ub.file_id, ub.name, ub.size, ub.sha1, ub.file_modified_at,
       ubs.source_book_id, ubs.priority,
       z.page_count, z.index_duration_ns, z.created_at, z.updated_at
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
CROSS JOIN union_book_sources ubs INDEXED BY idx_union_book_sources_src ON ubs.source_book_id=z.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id
LEFT JOIN zip_indexes uz INDEXED BY idx_zip_indexes_summary ON uz.book_id=ub.id
WHERE ub.library_id=? AND ubs.source_size=ub.size AND uz.book_id IS NULL`
	const forwardSQL = `
SELECT ub.id, ub.file_id, ub.name, ub.size, ub.sha1, ub.file_modified_at,
       ubs.source_book_id, ubs.priority,
       z.page_count, z.index_duration_ns, z.created_at, z.updated_at
FROM books ub INDEXED BY idx_books_library_size
CROSS JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
CROSS JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=ubs.source_book_id
LEFT JOIN zip_indexes uz INDEXED BY idx_zip_indexes_summary ON uz.book_id=ub.id
WHERE ub.library_id=? AND ubs.source_size=ub.size AND uz.book_id IS NULL`
	querySQL := reverseSQL
	if shouldDriveUnionZipSyncForward(ctx, q, unionLibraryID) {
		querySQL = forwardSQL
	}
	rows, err := q.QueryContext(ctx, querySQL, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type candidate struct {
		priority int
		row      unionZipSyncRow
	}
	bestByBook := make(map[string]candidate)
	for rows.Next() {
		var r unionZipSyncRow
		var prio int
		if err := rows.Scan(
			&r.bookID, &r.fileID, &r.name, &r.size, &r.sha1, &r.fileModifiedAt,
			&r.sourceBookID, &prio,
			&r.pageCount, &r.durationNS, &r.createdAt, &r.updatedAt,
		); err != nil {
			return nil, err
		}
		// EPUB index/layout records are strictly bound to their physical replica version;
		// never copy across EPUB replicas by size alone.
		if IsEPUBFileName(r.name) {
			continue
		}
		if cur, exists := bestByBook[r.bookID]; !exists || prio < cur.priority {
			bestByBook[r.bookID] = candidate{priority: prio, row: r}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(bestByBook) == 0 {
		return nil, nil
	}
	toCopy := make([]unionZipSyncRow, 0, len(bestByBook))
	for _, c := range bestByBook {
		toCopy = append(toCopy, c.row)
	}
	slices.SortFunc(toCopy, func(a, b unionZipSyncRow) int {
		return strings.Compare(a.bookID, b.bookID)
	})
	return toCopy, nil
}

func insertUnionZipIndexesTx(ctx context.Context, tx *sql.Tx, rows []unionZipSyncRow) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT ?,?,?,COALESCE((SELECT index_json FROM zip_indexes WHERE book_id=?),'[]'),?,?,?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		version := unionBookArchiveVersion(r.fileID, r.name, r.size, r.sha1, r.fileModifiedAt)
		if _, err := stmt.ExecContext(ctx, r.bookID, version, r.pageCount, r.sourceBookID, r.durationNS, r.createdAt, r.updatedAt); err != nil {
			return err
		}
	}
	return nil
}

func syncUnionZipIndexesTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID string,
	enableBulk func() error,
) (int, error) {
	toCopy, err := queryUnionZipIndexesToSync(ctx, tx, unionLibraryID)
	if err != nil || len(toCopy) == 0 {
		return 0, err
	}
	if err := enableBulk(); err != nil {
		return 0, err
	}
	if err := insertUnionZipIndexesTx(ctx, tx, toCopy); err != nil {
		return 0, err
	}
	return len(toCopy), nil
}

func syncUnionZipIndexesChunked(
	ctx context.Context,
	q catalogQuerier,
	unionLibraryID string,
	writePhaseChunk func(func(*sql.Tx, func() error) (bool, bool, error)) error,
) (int, error) {
	toCopy, err := queryUnionZipIndexesToSync(ctx, q, unionLibraryID)
	if err != nil || len(toCopy) == 0 {
		return 0, err
	}
	for chunk := range slices.Chunk(toCopy, unionZipChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			if err := enableBulk(); err != nil {
				return false, false, err
			}
			return false, true, insertUnionZipIndexesTx(ctx, tx, chunk)
		}); err != nil {
			return 0, err
		}
	}
	return len(toCopy), nil
}

// UnionBookSourceBooks resolves ordered physical replica Books (highest priority first)
// backing a materialized union book, plus their source metadata for UI display.
func (s *Store) UnionBookSourceBooks(ctx context.Context, unionBookID string) ([]Book, []UnionBookSource, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,coalesce(z.page_count,0),
 b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,
 ubs.priority,l.short_id,l.name,l.provider_type,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 ubs.source_size
FROM union_book_sources ubs
JOIN books b ON b.id=ubs.source_book_id
JOIN libraries l ON l.id=ubs.source_library_id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE ubs.union_book_id=?
  AND l.enabled=1
ORDER BY ubs.priority ASC`, unionBookID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var books []Book
	var sources []UnionBookSource
	for rows.Next() {
		var (
			b                         Book
			fileCreated, fileModified sql.NullString
			created, updated          string
			src                       UnionBookSource
		)
		src.UnionBookID = unionBookID
		if err := rows.Scan(
			&b.ID, &b.ShortID, &b.SeriesID, &b.LibraryID, &b.FileID, &b.ParentCID,
			&b.Name, &b.Size, &b.PickCode, &b.SHA1, &fileCreated, &fileModified,
			&b.NumberSort, &created, &updated, &b.PageCount,
			&b.EPUBModeOverride, &b.EPUBLayout, &b.EPUBLayoutVersion, &b.ReadingDirHint, &b.RawSize, &b.NeedSizeCalibration, &b.ResourceKey,
			&src.Priority, &src.SourceLibraryShortID, &src.SourceLibraryName, &src.ProviderType, &src.WebDAVAccountName, &src.GDriveAccountName, &src.RemoteAccountName, &src.SourceSize,
		); err != nil {
			return nil, nil, err
		}
		b.FileCreatedAt = parseNullableTime(fileCreated)
		b.FileModifiedAt = parseNullableTime(fileModified)
		b.CreatedAt = parseTime(created)
		b.UpdatedAt = parseTime(updated)
		src.SourceBookID = b.ID
		src.SourceBookShortID = b.ShortID
		src.SourceLibraryID = b.LibraryID
		src.ProviderType = (Library{ProviderType: src.ProviderType}).EffectiveProvider()
		src.Active = len(sources) == 0
		books = append(books, b)
		sources = append(sources, src)
	}
	return books, sources, rows.Err()
}

// UnionBookSourceIDs returns all physical source book IDs backing a union book (empty for non-union books).
func (s *Store) UnionBookSourceIDs(ctx context.Context, unionBookID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT ubs.source_book_id FROM union_book_sources ubs
JOIN libraries l ON l.id=ubs.source_library_id AND l.enabled=1
WHERE ubs.union_book_id=? ORDER BY ubs.priority ASC`, unionBookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UnionBookSourcesByIDs batch-resolves enabled backing sources for the requested
// union book IDs via WITHOUT ROWID PK chunks (400 IDs/chunk, zero N+1), ordered
// by priority ascending per book without filtering hidden union member libraries.
func (s *Store) UnionBookSourcesByIDs(ctx context.Context, unionBookIDs []string) (map[string][]UnionBookSource, error) {
	unique := cleanStringSliceCaseSensitive(unionBookIDs)
	out := make(map[string][]UnionBookSource, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bookID := range chunk {
			args[i] = bookID
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT ubs.union_book_id,ubs.priority,ubs.source_book_id,ubs.source_library_id,
 l.short_id,l.name,l.provider_type,ubs.source_size
FROM union_book_sources ubs
JOIN libraries l ON l.id=ubs.source_library_id AND l.enabled=1
WHERE ubs.union_book_id IN (?...)
ORDER BY ubs.union_book_id ASC, ubs.priority ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item UnionBookSource
				if err := rows.Scan(
					&item.UnionBookID, &item.Priority, &item.SourceBookID, &item.SourceLibraryID,
					&item.SourceLibraryShortID, &item.SourceLibraryName, &item.ProviderType, &item.SourceSize,
				); err != nil {
					return err
				}
				item.ProviderType = (Library{ProviderType: item.ProviderType}).EffectiveProvider()
				item.Active = len(out[item.UnionBookID]) == 0
				out[item.UnionBookID] = append(out[item.UnionBookID], item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UnionSeriesSourceDetails returns source annotations for the requested volumes.
func (s *Store) UnionSeriesSourceDetails(
	ctx context.Context,
	unionSeriesID string,
	bookIDs []string,
	includeSeries bool,
) ([]UnionSeriesSource, map[string][]UnionBookSource, error) {
	scope, hasScope := UserScopeFromContext(ctx)
	var seriesSources []UnionSeriesSource
	if includeSeries {
		var err error
		seriesSources, err = listMetadataRows(ctx, s.db, `
SELECT uss.union_series_id,uss.priority,uss.source_series_id,uss.source_library_id,l.short_id,
 l.name,l.provider_type,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END
FROM union_series_sources uss
JOIN libraries l ON l.id=uss.source_library_id AND l.enabled=1
WHERE uss.union_series_id=?
ORDER BY uss.priority ASC`, unionSeriesID, func(rows *sql.Rows) (UnionSeriesSource, error) {
			var item UnionSeriesSource
			err := rows.Scan(&item.UnionSeriesID, &item.Priority, &item.SourceSeriesID, &item.SourceLibraryID, &item.SourceLibraryShortID,
				&item.SourceLibraryName, &item.ProviderType, &item.WebDAVAccountName, &item.GDriveAccountName, &item.RemoteAccountName)
			item.ProviderType = (Library{ProviderType: item.ProviderType}).EffectiveProvider()
			return item, err
		})
		if err != nil {
			return nil, nil, err
		}
		if hasScope && !scope.IsAdmin {
			seriesSources = slices.DeleteFunc(seriesSources, func(source UnionSeriesSource) bool {
				return !scope.AllowsLibrary(source.SourceLibraryID)
			})
		}
		var legacySeriesIDs []string
		for i := range seriesSources {
			if id.IsCanonicalTSID(seriesSources[i].UnionSeriesID) {
				seriesSources[i].UnionSeriesShortID = seriesSources[i].UnionSeriesID
			} else if seriesSources[i].SourceLibraryShortID != "" {
				legacySeriesIDs = append(legacySeriesIDs, seriesSources[i].UnionSeriesID)
			}
			if id.IsCanonicalTSID(seriesSources[i].SourceSeriesID) {
				seriesSources[i].SourceSeriesShortID = seriesSources[i].SourceSeriesID
			} else if seriesSources[i].SourceLibraryShortID != "" {
				legacySeriesIDs = append(legacySeriesIDs, seriesSources[i].SourceSeriesID)
			}
		}
		if len(legacySeriesIDs) > 0 {
			pubMap, err := s.SeriesPublicIDMap(ctx, legacySeriesIDs)
			if err != nil {
				return nil, nil, err
			}
			for i := range seriesSources {
				if seriesSources[i].UnionSeriesShortID == "" {
					if pub := pubMap[seriesSources[i].UnionSeriesID]; pub != "" && pub != seriesSources[i].UnionSeriesID {
						seriesSources[i].UnionSeriesShortID = pub
					}
				}
				if seriesSources[i].SourceSeriesShortID == "" {
					if pub := pubMap[seriesSources[i].SourceSeriesID]; pub != "" && pub != seriesSources[i].SourceSeriesID {
						seriesSources[i].SourceSeriesShortID = pub
					}
				}
			}
		}
	}

	bookSources := make(map[string][]UnionBookSource)
	var legacyBookIDs []string
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bookID := range chunk {
			args[i] = bookID
		}
		// Drive directly from WITHOUT ROWID PK (union_book_id, priority) so SQLite
		// avoids scanning all series books via idx_books_series_size, temp B-tree
		// sorting, and cold physical books table joins when source IDs are already
		// canonical TSIDs or short IDs are inactive.
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT ubs.union_book_id,ubs.priority,ubs.source_book_id,ubs.source_library_id,l.short_id,
 l.name,l.provider_type,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 ubs.source_size
FROM union_book_sources ubs
JOIN libraries l ON l.id=ubs.source_library_id AND l.enabled=1
WHERE ubs.union_book_id IN (?...)
ORDER BY ubs.union_book_id ASC, ubs.priority ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			var lastBookID string
			for rows.Next() {
				var item UnionBookSource
				if err := rows.Scan(&item.UnionBookID, &item.Priority, &item.SourceBookID, &item.SourceLibraryID, &item.SourceLibraryShortID,
					&item.SourceLibraryName, &item.ProviderType, &item.WebDAVAccountName, &item.GDriveAccountName, &item.RemoteAccountName, &item.SourceSize); err != nil {
					return err
				}
				item.ProviderType = (Library{ProviderType: item.ProviderType}).EffectiveProvider()
				item.Active = lastBookID != item.UnionBookID
				lastBookID = item.UnionBookID
				if hasScope && !scope.IsAdmin && !scope.AllowsLibrary(item.SourceLibraryID) {
					continue
				}
				if id.IsCanonicalTSID(item.UnionBookID) {
					item.UnionBookShortID = item.UnionBookID
				} else if item.SourceLibraryShortID != "" {
					legacyBookIDs = append(legacyBookIDs, item.UnionBookID)
				}
				if id.IsCanonicalTSID(item.SourceBookID) {
					item.SourceBookShortID = item.SourceBookID
				} else if item.SourceLibraryShortID != "" {
					legacyBookIDs = append(legacyBookIDs, item.SourceBookID)
				}
				bookSources[item.UnionBookID] = append(bookSources[item.UnionBookID], item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, nil, err
		}
	}
	if len(legacyBookIDs) > 0 {
		pubMap, err := s.BookPublicIDMap(ctx, legacyBookIDs)
		if err != nil {
			return nil, nil, err
		}
		for ubID, list := range bookSources {
			for i := range list {
				if list[i].UnionBookShortID == "" {
					if pub := pubMap[list[i].UnionBookID]; pub != "" && pub != list[i].UnionBookID {
						list[i].UnionBookShortID = pub
					}
				}
				if list[i].SourceBookShortID == "" {
					if pub := pubMap[list[i].SourceBookID]; pub != "" && pub != list[i].SourceBookID {
						list[i].SourceBookShortID = pub
					}
				}
			}
			bookSources[ubID] = list
		}
	}
	return seriesSources, bookSources, nil
}
