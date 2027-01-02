package database

// INVARIANT(§2.9)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

func sqlTruncateOrNormTS(col string) string {
	return fmt.Sprintf(
		"CASE WHEN length(%[1]s)>24 AND substr(%[1]s,5,1)='-' AND substr(%[1]s,8,1)='-' AND substr(%[1]s,11,1)='T' AND substr(%[1]s,20,1)='.' AND substr(%[1]s,length(%[1]s),1)='Z' THEN substr(%[1]s,1,23)||'Z' ELSE strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %[1]s) END",
		col,
	)
}

func sqlSanitizeStagedTSExpr(col, capExpr string) string {
	norm := sqlTruncateOrNormTS(col)
	return fmt.Sprintf(
		"CASE WHEN %[1]s IS NULL OR %[1]s='' THEN NULL WHEN (%[2]s) BETWEEN '1971-01-01T00:00:00.000Z' AND %[3]s THEN (%[2]s) ELSE NULL END",
		col, norm, capExpr,
	)
}

func normalizeScanStagingTimestampsTx(ctx context.Context, tx *sql.Tx, runID string, batchTime time.Time) error {
	maxFuture := FormatBatchMillis(batchTime.Add(maxFutureFileSkew))
	needsSanitize := func(col string) string {
		return fmt.Sprintf(
			"(%[1]s IS NOT NULL AND (%[1]s='' OR length(%[1]s)<>24 OR substr(%[1]s,11,1)<>'T' OR substr(%[1]s,20,1)<>'.' OR substr(%[1]s,24,1)<>'Z' OR %[1]s<'1971-01-01T00:00:00.000Z' OR %[1]s>?))",
			col,
		)
	}
	//nolint:gosec // G202: internal static SQL timestamp expressions over fixed column names
	if _, err := tx.ExecContext(ctx,
		`UPDATE scan_series_staging SET file_modified_at=`+sqlSanitizeStagedTSExpr("file_modified_at", "?")+
			` WHERE run_id=? AND `+needsSanitize("file_modified_at"),
		maxFuture, runID, maxFuture,
	); err != nil {
		return err
	}
	//nolint:gosec // G202: internal static SQL timestamp expressions over fixed column names
	if _, err := tx.ExecContext(ctx,
		`UPDATE scan_books_staging SET file_created_at=`+sqlSanitizeStagedTSExpr("file_created_at", "?")+
			`, file_modified_at=`+sqlSanitizeStagedTSExpr("file_modified_at", "?")+
			` WHERE run_id=? AND (`+needsSanitize("file_created_at")+` OR `+needsSanitize("file_modified_at")+`)`,
		maxFuture, maxFuture, runID, maxFuture, maxFuture,
	); err != nil {
		return err
	}
	return nil
}

// remapStagedSeriesIDsTx replaces freshly minted candidate TSIDs in scan_series_staging
// with existing series.id values whenever (library_id, cid) already exists in series,
// cascading the resolved ID into scan_books_staging.series_id before inserting into series.
// Cross-CID moves/conversions are handled downstream by carrySeriesScanState.
func remapStagedSeriesIDsTx(ctx context.Context, tx *sql.Tx, runID string) error {
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE scan_series_id_map(
  staged_id TEXT PRIMARY KEY,
  existing_id TEXT NOT NULL UNIQUE
) WITHOUT ROWID`); err != nil {
		return err
	}
	defer func() {
		_, _ = tx.ExecContext(ctx, `DROP TABLE IF EXISTS temp.scan_series_id_map`)
	}()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO scan_series_id_map(staged_id, existing_id)
SELECT t.id, s.id
FROM scan_series_staging t
JOIN series s ON s.library_id=t.library_id AND s.cid=t.cid
WHERE t.run_id=? AND t.id<>s.id`, runID); err != nil {
		return err
	}

	var mappedCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM scan_series_id_map`).Scan(&mappedCount); err != nil {
		return err
	}
	if mappedCount == 0 {
		return nil
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE scan_series_staging AS t
SET id=m.existing_id
FROM scan_series_id_map m
WHERE t.run_id=? AND t.id=m.staged_id`, runID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE scan_books_staging AS b
SET series_id=m.existing_id
FROM scan_series_id_map m
WHERE b.run_id=? AND b.series_id=m.staged_id`, runID); err != nil {
		return err
	}
	return nil
}

func backfillMissingScanShortIDsTx(ctx context.Context, tx *sql.Tx, table, libraryID, runID string) error {
	//nolint:gosec // G202: table is an internal static literal ("series"|"books")
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM `+table+` WHERE library_id=? AND seen_scan_id=? AND short_id=''`,
		libraryID, runID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var rowID string
		if err := rows.Scan(&rowID); err != nil {
			return err
		}
		missing = append(missing, rowID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	if len(missing) == 0 {
		return nil
	}
	minted := id.MintTSIDBatch(len(missing))
	//nolint:gosec // G202: table is an internal static literal ("series"|"books")
	stmt, err := tx.PrepareContext(ctx, `UPDATE `+table+` SET short_id=? WHERE id=? AND short_id=''`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, rowID := range missing {
		if _, err := stmt.ExecContext(ctx, minted[i], rowID); err != nil {
			return err
		}
	}
	return nil
}

// CommitLibraryScan publishes a complete staged directory listing atomically.
func (s *Store) CommitLibraryScan(ctx context.Context, libraryID, runID string) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var launched, oneShot bool
	var startedAtRaw, oneshotsDirectory, libName, libProvider string
	if err := tx.QueryRowContext(ctx, `
SELECT r.started_at IS NOT NULL,COALESCE(r.started_at,''),l.one_shot,l.oneshots_directory,l.name,l.provider_type FROM scan_runs r JOIN libraries l ON l.id=r.library_id
WHERE r.id=? AND l.id=? AND r.status='running' AND r.cancel_requested=0 AND l.enabled=1`,
		runID, libraryID).Scan(&launched, &startedAtRaw, &oneShot, &oneshotsDirectory, &libName, &libProvider); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return context.Canceled
		}
		return err
	}

	batchTime := time.Now().UTC()
	if ts, ok := parseFlexibleTimestamp(startedAtRaw); ok && !ts.IsZero() {
		batchTime = ts.UTC()
	}
	batchStr := FormatBatchMillis(batchTime)

	// The scanner may snapshot its settings immediately before its queued
	// row gets inserted. Verify the shape of runs launched by the scanner.
	if launched {
		if err := validateStagedOneShotRule(ctx, tx, runID, oneShot, oneshotsDirectory); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
		return err
	}

	if err := normalizeScanStagingTimestampsTx(ctx, tx, runID, batchTime); err != nil {
		return err
	}
	if err := remapStagedSeriesIDsTx(ctx, tx, runID); err != nil {
		return err
	}

	seriesNewBatch := `CASE WHEN created_at<>'' THEN ` + sqlNormTS("created_at") + ` ELSE ? END`
	//nolint:gosec // G202: seriesNewBatch is a static SQL timestamp normalization expression
	if _, err := tx.ExecContext(ctx, `
INSERT INTO series(
 id,short_id,library_id,cid,name,relative_path,one_shot,file_modified_at,
 ingest_batch_at,latest_book_content_updated_at,created_at,updated_at,seen_scan_id
)
SELECT
 id,
 CASE WHEN length(id)=13 AND id NOT GLOB '*[^0-9A-HJKMNP-TV-Z]*' THEN id ELSE '' END,
 library_id,cid,name,relative_path,one_shot,NULLIF(file_modified_at,''),
 `+seriesNewBatch+`,`+seriesNewBatch+`,
 CASE WHEN created_at<>'' THEN created_at ELSE ? END,
 CASE WHEN updated_at<>'' THEN updated_at ELSE ? END,
 run_id
FROM scan_series_staging WHERE run_id=?
ON CONFLICT(id) DO UPDATE SET
 cid=excluded.cid,name=excluded.name,relative_path=excluded.relative_path,one_shot=excluded.one_shot,
 file_modified_at=excluded.file_modified_at,updated_at=excluded.updated_at,seen_scan_id=excluded.seen_scan_id
WHERE (series.cid,series.name,series.relative_path,series.one_shot,series.file_modified_at)
   IS NOT (excluded.cid,excluded.name,excluded.relative_path,excluded.one_shot,excluded.file_modified_at)`,
		batchStr, batchStr, batchStr, batchStr, runID); err != nil {
		return err
	}
	if err := backfillMissingScanShortIDsTx(ctx, tx, "series", libraryID, runID); err != nil {
		return err
	}

	reassigned, err := preserveReassignedBookState(ctx, tx, runID)
	if err != nil {
		return err
	}
	// Scan order supplies the base value. Metadata writes own number_sort_override.
	// content_updated_at only advances when (size, sha1, sanitized file_modified_at) genuinely change,
	// skipping WebDAV calibrated size=0 false diffs and empty-to-populated sha1 backfills.
	bookNewBatch := `CASE WHEN created_at<>'' THEN ` + sqlNormTS("created_at") + ` ELSE ? END`
	bookExistingCreated := sqlNormTS("books.created_at")
	bookExistingContent := sqlNormTS("COALESCE(NULLIF(books.content_updated_at,''), books.created_at)")
	keepCalibratedPred := `excluded.size=0 AND excluded.need_size_calibration=1 AND books.size>0 AND books.raw_size>32 AND books.need_size_calibration=0 AND books.file_modified_at IS excluded.file_modified_at AND (excluded.sha1='' OR books.sha1=excluded.sha1)`
	contentChangedPred := `((excluded.size<>books.size AND NOT (excluded.size=0 AND books.size>0)) OR (excluded.sha1<>books.sha1 AND NOT (books.sha1='' AND excluded.sha1<>'')) OR (COALESCE(excluded.file_modified_at,'')<>COALESCE(` + sqlCleanFileTS("books.file_modified_at") + `,'')))`
	nextBookContent := `CASE WHEN ` + contentChangedPred + ` THEN ? ELSE ` + bookExistingContent + ` END`
	//nolint:gosec // G202: timestamp/sort expressions are static SQL fragments; values are bound placeholders
	if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
 id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,
 raw_size,need_size_calibration,resource_key,
 content_updated_at,sort_created_at,sort_modified_at,
 created_at,updated_at,seen_scan_id
)
SELECT
 id,
 CASE WHEN length(id)=13 AND id NOT GLOB '*[^0-9A-HJKMNP-TV-Z]*' THEN id ELSE '' END,
 series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 NULLIF(file_created_at,''),NULLIF(file_modified_at,''),number_sort,
 raw_size,need_size_calibration,resource_key,
 `+bookNewBatch+`,
 (`+bookNewBatch+`) || '|' || COALESCE(NULLIF(file_created_at,''), NULLIF(file_modified_at,''), `+bookNewBatch+`),
 (`+bookNewBatch+`) || '|' || COALESCE(NULLIF(file_modified_at,''), `+bookNewBatch+`),
 CASE WHEN created_at<>'' THEN created_at ELSE ? END,
 CASE WHEN updated_at<>'' THEN updated_at ELSE ? END,
 run_id
FROM scan_books_staging WHERE run_id=?
ON CONFLICT(library_id,file_id) DO UPDATE SET
 series_id=excluded.series_id,parent_cid=excluded.parent_cid,name=excluded.name,
 size=CASE WHEN `+keepCalibratedPred+` THEN books.size ELSE excluded.size END,
 raw_size=CASE WHEN `+keepCalibratedPred+` THEN books.raw_size ELSE excluded.raw_size END,
 need_size_calibration=CASE WHEN `+keepCalibratedPred+` THEN 0 ELSE excluded.need_size_calibration END,
 resource_key=CASE WHEN excluded.resource_key<>'' THEN excluded.resource_key ELSE books.resource_key END,
 pick_code=excluded.pick_code,sha1=excluded.sha1,file_created_at=excluded.file_created_at,
 file_modified_at=excluded.file_modified_at,number_sort=excluded.number_sort,
 content_updated_at=`+nextBookContent+`,
 sort_created_at=(`+bookExistingCreated+`) || '|' || COALESCE(NULLIF(excluded.file_created_at,''), NULLIF(excluded.file_modified_at,''), `+bookExistingCreated+`),
 sort_modified_at=(`+nextBookContent+`) || '|' || COALESCE(NULLIF(excluded.file_modified_at,''), `+nextBookContent+`),
 virtual_chapters_state=CASE WHEN `+contentChangedPred+` THEN 'unparsed' ELSE books.virtual_chapters_state END,
 virtual_chapters_count=CASE WHEN `+contentChangedPred+` THEN 0 ELSE books.virtual_chapters_count END,
 updated_at=excluded.updated_at,
 seen_scan_id=excluded.seen_scan_id
WHERE (books.series_id,books.parent_cid,books.name,books.size,books.pick_code,books.sha1,
       books.file_created_at,books.file_modified_at,books.number_sort,books.raw_size,books.need_size_calibration,books.resource_key)
   IS NOT (excluded.series_id,excluded.parent_cid,excluded.name,
           CASE WHEN `+keepCalibratedPred+` THEN books.size ELSE excluded.size END,
           excluded.pick_code,excluded.sha1,
           excluded.file_created_at,excluded.file_modified_at,excluded.number_sort,
           CASE WHEN `+keepCalibratedPred+` THEN books.raw_size ELSE excluded.raw_size END,
           CASE WHEN `+keepCalibratedPred+` THEN 0 ELSE excluded.need_size_calibration END,
           CASE WHEN excluded.resource_key<>'' THEN excluded.resource_key ELSE books.resource_key END)
   OR books.content_updated_at='' OR books.sort_created_at='' OR books.sort_modified_at=''`,
		batchStr, batchStr, batchStr, batchStr, batchStr, batchStr, batchStr, runID,
		batchStr, batchStr, batchStr); err != nil {
		return err
	}
	if err := finishScanBooksUpsertTx(ctx, tx, libraryID, runID); err != nil {
		return err
	}
	cleanup := s.importedCoverCleanup()
	var coverRefs []string
	if cleanup != nil {
		coverRefs, err = queryImportedCoverRefs(ctx, tx, `
SELECT c.cover_ref FROM books b JOIN book_cover_candidates c ON c.book_id=b.id
WHERE c.cover_kind='imported_file' AND b.library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_books_staging t WHERE t.run_id=? AND t.library_id=b.library_id AND t.file_id=b.file_id)
UNION
SELECT c.cover_ref FROM series s JOIN series_cover_candidates c ON c.series_id=s.id
WHERE c.cover_kind='imported_file' AND s.library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_series_staging t WHERE t.run_id=? AND t.id=s.id)
 AND NOT EXISTS (SELECT 1 FROM books b JOIN scan_books_staging t ON t.file_id=b.file_id AND t.library_id=b.library_id
                 WHERE t.run_id=? AND b.series_id=s.id)`, libraryID, runID, libraryID, runID, runID)
		if err != nil {
			return err
		}
	}
	if !providercap.Spec(libProvider).IsUnion {
		deleteBookIDs, err := queryStringColumnTx(ctx, tx, `
SELECT b.id FROM books b WHERE b.library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_books_staging t WHERE t.run_id=? AND t.library_id=b.library_id AND t.file_id=b.file_id)`,
			libraryID, runID)
		if err != nil {
			return err
		}
		if len(deleteBookIDs) > 0 {
			retainedRefs, err := retainDeletedBooksTx(ctx, tx, libraryID, libName, deleteBookIDs)
			if err != nil {
				return err
			}
			coverRefs = filterExcludedCoverRefs(coverRefs, retainedRefs)
		}
	}
	if err := deleteRemovedScanBooksTx(ctx, tx, libraryID, runID); err != nil {
		return err
	}
	if !providercap.Spec(libProvider).IsUnion {
		deleteSeriesIDs, err := queryStringColumnTx(ctx, tx, `
SELECT s.id FROM series s WHERE s.library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_series_staging t WHERE t.run_id=? AND t.id=s.id)
 AND NOT EXISTS (SELECT 1 FROM books b WHERE b.series_id=s.id)`,
			libraryID, runID)
		if err != nil {
			return err
		}
		if len(deleteSeriesIDs) > 0 {
			retainedRefs, err := retainDeletedSeriesTx(ctx, tx, libraryID, libName, deleteSeriesIDs)
			if err != nil {
				return err
			}
			coverRefs = filterExcludedCoverRefs(coverRefs, retainedRefs)
		}
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM series WHERE library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_series_staging t WHERE t.run_id=? AND t.id=series.id)
 AND NOT EXISTS (SELECT 1 FROM books b WHERE b.series_id=series.id)`,
		libraryID, runID); err != nil {
		return err
	}
	// Rollups MUST aggregate from the live upserted books table (never scan_books_staging)
	// so preserved content_updated_at and sanitized file timestamps drive two-tier sort keys
	// without overwriting existing series.ingest_batch_at.
	effIngest := `CASE WHEN s.ingest_batch_at<>'' THEN s.ingest_batch_at WHEN s.created_at<>'' THEN ` + sqlNormTS("s.created_at") + ` ELSE :batch END`
	effLatestContent := `COALESCE(NULLIF(r.latest_content,''), ` + effIngest + `)`
	nextSortMod := `(` + effLatestContent + `) || '|' || COALESCE(r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effLatestContent + `)`
	nextSortCre := `(` + effIngest + `) || '|' || COALESCE(r.created, r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effIngest + `)`
	//nolint:gosec // G202: rollup timestamp/sort expressions are static SQL fragments; values are named bindings
	if _, err := tx.ExecContext(ctx, `
WITH rollups AS (
 SELECT b.series_id,
        count(*) AS n,
        MAX(`+sqlCleanFileTS("b.file_modified_at")+`) AS modified,
        MAX(`+sqlCleanFileTS("b.file_created_at")+`) AS created,
        MAX(`+sqlNormTS("COALESCE(NULLIF(b.content_updated_at,''), b.created_at)")+`) AS latest_content
 FROM scan_series_staging st
 JOIN books b ON b.series_id=st.id
 WHERE st.run_id=:run_id
 GROUP BY b.series_id
)
UPDATE series AS s
SET books_count=r.n,
    latest_book_modified_at=r.modified,
    latest_book_created_at=r.created,
    ingest_batch_at=`+effIngest+`,
    latest_book_content_updated_at=`+effLatestContent+`,
    sort_modified_at=`+nextSortMod+`,
    sort_created_at=`+nextSortCre+`
FROM rollups r WHERE s.id=r.series_id AND (
 (s.books_count,s.latest_book_modified_at,s.latest_book_created_at,
  s.ingest_batch_at,s.latest_book_content_updated_at,s.sort_modified_at,s.sort_created_at)
 IS NOT (r.n,r.modified,r.created,`+effIngest+`,`+effLatestContent+`,`+nextSortMod+`,`+nextSortCre+`)
)`,
		sql.Named("run_id", runID), sql.Named("batch", batchStr)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM scan_books_staging WHERE run_id=?`, runID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM scan_series_staging WHERE run_id=?`, runID); err != nil {
		return err
	}
	// Bulk mode suppresses shelf triggers while the catalog and progress are moved.
	if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1,progress=progress+? WHERE id=1`, boolInt(reassigned)); err != nil {
		return err
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	s.reassociatePageFavoritesBestEffort(ctx)
	s.invalidateArchiveIndexStats()
	s.wakeSearchFTSWorker()
	if len(coverRefs) > 0 {
		cleanup(ctx, coverRefs)
	}
	return nil
}

func validateStagedOneShotRule(ctx context.Context, tx *sql.Tx, runID string, oneShot bool, directory string) error {
	const staleRule = "One-Shot rule changed while the scan was being queued"
	if oneShot || strings.TrimSpace(directory) == "" {
		var mismatch bool
		err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM scan_series_staging WHERE run_id=? AND one_shot<>?)`, runID, oneShot).Scan(&mismatch)
		if err != nil {
			return err
		}
		if mismatch {
			return errors.New(staleRule)
		}
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT relative_path,one_shot FROM scan_series_staging WHERE run_id=?`, runID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var dirPath string
		var stagedOneShot bool
		if err := rows.Scan(&dirPath, &stagedOneShot); err != nil {
			return err
		}
		if stagedOneShot {
			dirPath = path.Dir(dirPath)
		}
		_, relDir, _ := strings.Cut(dirPath, "/")
		if stagedOneShot != matchesOneshotsDirectory(relDir, directory) {
			return errors.New(staleRule)
		}
	}
	return rows.Err()
}

func preserveReassignedBookState(ctx context.Context, tx *sql.Tx, runID string) (bool, error) {
	if err := createReassignedBooksTable(ctx, tx); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO scan_reassigned_books
SELECT b.id,b.series_id,t.series_id,t.parent_cid
FROM scan_books_staging t JOIN books b ON b.library_id=t.library_id AND b.file_id=t.file_id
WHERE t.run_id=? AND b.series_id<>t.series_id`, runID)
	if err != nil {
		return false, err
	}
	moves, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if moves > 0 {
		if err := carrySeriesScanState(ctx, tx, runID); err != nil {
			return false, err
		}
		if err := moveReassignedBookState(ctx, tx); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, `DROP TABLE temp.scan_reassigned_books`)
	return moves > 0, err
}

func createReassignedBooksTable(ctx context.Context, tx *sql.Tx) error {
	// Keep the old and new memberships available before upserting the books.
	_, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE scan_reassigned_books(
 book_id TEXT PRIMARY KEY,
 old_series_id TEXT NOT NULL,
 new_series_id TEXT NOT NULL,
 new_parent_cid TEXT NOT NULL
) WITHOUT ROWID`)
	return err
}

// ReassignedBookMove describes a surviving book moving across series within a transaction.
type ReassignedBookMove struct {
	BookID       string
	OldSeriesID  string
	NewSeriesID  string
	NewParentCID string
}

// MoveReassignedBookStateTx migrates all book-scoped child table series_id references
// (and archive_password_bindings.parent_cid / series NSFW carryover) when a surviving
// book moves across series inside tx, preventing ON DELETE CASCADE on the old series
// from deleting surviving book progress, tombstones, stats, or password bindings.
func MoveReassignedBookStateTx(ctx context.Context, tx *sql.Tx, bookID, newSeriesID string) error {
	if bookID == "" || newSeriesID == "" {
		return nil
	}
	var oldSeriesID, parentCID string
	if err := tx.QueryRowContext(ctx, `SELECT series_id, parent_cid FROM books WHERE id=?`, bookID).Scan(&oldSeriesID, &parentCID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return MoveReassignedBooksStateTx(ctx, tx, []ReassignedBookMove{{
		BookID:       bookID,
		OldSeriesID:  oldSeriesID,
		NewSeriesID:  newSeriesID,
		NewParentCID: parentCID,
	}})
}

// MoveReassignedBooksStateTx batch-migrates book-scoped child table series_id references
// for all surviving books in moves using the same atomic temp-table path as CommitLibraryScan.
func MoveReassignedBooksStateTx(ctx context.Context, tx *sql.Tx, moves []ReassignedBookMove) error {
	if len(moves) == 0 {
		return nil
	}
	if err := createReassignedBooksTable(ctx, tx); err != nil {
		return err
	}
	defer func() {
		_, _ = tx.ExecContext(ctx, `DROP TABLE IF EXISTS temp.scan_reassigned_books`)
	}()
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR REPLACE INTO scan_reassigned_books(book_id,old_series_id,new_series_id,new_parent_cid)
VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	inserted := false
	for _, m := range moves {
		if m.BookID == "" || m.NewSeriesID == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, m.BookID, m.OldSeriesID, m.NewSeriesID, m.NewParentCID); err != nil {
			return err
		}
		inserted = true
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	if !inserted {
		return nil
	}
	return moveReassignedBookState(ctx, tx)
}

func moveReassignedBookState(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"book_read_progress", "book_read_progress_tombstones", "book_page_progress", "book_download_stats", "user_page_favorites"} {
		//nolint:gosec // G202: table comes from the inline static literal slice above
		if _, err := tx.ExecContext(ctx, `
UPDATE `+table+` AS p SET series_id=m.new_series_id FROM scan_reassigned_books m
WHERE p.book_id=m.book_id`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE archive_password_bindings AS p
SET series_id=m.new_series_id,parent_cid=m.new_parent_cid
FROM scan_reassigned_books m
WHERE p.book_id=m.book_id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE maintenance_runs AS run SET series_id=m.new_series_id
FROM scan_reassigned_books m WHERE run.book_id=m.book_id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE book_virtual_chapters AS vc SET series_id=m.new_series_id
FROM scan_reassigned_books m WHERE vc.parent_book_id=m.book_id`); err != nil {
		return err
	}
	// Even ambiguous splits or merges must carry the old NSFW classification and R18 volume flags.
	_, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,reading_direction,is_nsfw,updated_at)
SELECT DISTINCT m.new_series_id,'',1,?
FROM scan_reassigned_books m
LEFT JOIN series_metadata old ON old.series_id=m.old_series_id
LEFT JOIN book_metadata bm ON bm.book_id=m.book_id
WHERE coalesce(old.is_nsfw,0)=1 OR coalesce(bm.bgm_is_nsfw,0)=1
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1,updated_at=excluded.updated_at
WHERE series_metadata.nsfw_lock=0 AND series_metadata.is_nsfw=0`, nowText())
	return err
}

func carrySeriesScanState(ctx context.Context, tx *sql.Tx, runID string) error {
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE scan_series_successors(old_id TEXT PRIMARY KEY,new_id TEXT NOT NULL) WITHOUT ROWID`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO scan_series_successors
SELECT m.old_series_id,min(m.new_series_id)
FROM scan_reassigned_books m
WHERE NOT EXISTS (SELECT 1 FROM scan_series_staging t WHERE t.run_id=? AND t.id=m.old_series_id)
GROUP BY m.old_series_id
HAVING min(m.new_series_id)=max(m.new_series_id)`, runID); err != nil {
		return err
	}
	// A target has an unambiguous predecessor only when all its surviving old
	// books came from that predecessor. Ignore newly discovered books here.
	if _, err := tx.ExecContext(ctx, `
WITH ambiguous AS MATERIALIZED (
 SELECT t.series_id
 FROM scan_books_staging t
 JOIN books b ON b.library_id=t.library_id AND b.file_id=t.file_id
 WHERE t.run_id=?
 GROUP BY t.series_id
 HAVING min(b.series_id)<>max(b.series_id)
)
DELETE FROM scan_series_successors WHERE new_id IN (SELECT series_id FROM ambiguous)`, runID); err != nil {
		return err
	}
	if err := copySeriesState(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DROP TABLE temp.scan_series_successors`)
	return err
}

// copySeriesState carries the state of unambiguous successors listed in
// the transaction's scan_series_successors table.
func copySeriesState(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE series AS target SET one_shot_override=1
FROM scan_series_successors m JOIN series old ON old.id=m.old_id
WHERE target.id=m.new_id AND old.one_shot_override=1 AND target.one_shot_override=0;

UPDATE series AS target SET ingest_batch_at=old.ingest_batch_at
FROM scan_series_successors m JOIN series old ON old.id=m.old_id
WHERE target.id=m.new_id AND old.ingest_batch_at<>'' AND target.ingest_batch_at<>old.ingest_batch_at;

UPDATE bangumi_tracker_records AS tracker SET series_id=m.new_id
FROM scan_series_successors m WHERE tracker.series_id=m.old_id;

UPDATE maintenance_runs AS run
SET series_id=m.new_id,target_id=CASE WHEN run.target_type='series' THEN m.new_id ELSE run.target_id END
FROM scan_series_successors m WHERE run.series_id=m.old_id AND run.book_id IS NULL;`); err != nil {
		return err
	}
	for _, pair := range []struct{ table, fields string }{
		{"series_genres", "genre"}, {"series_tags", "tag"}, {"series_authors", "name,role"},
	} {
		//nolint:gosec // G202: table/fields come from the inline static literal slice above
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO `+pair.table+`(series_id,`+pair.fields+`)
SELECT next.new_id,`+pair.fields+`
FROM scan_series_successors next JOIN `+pair.table+` old ON old.series_id=next.old_id
WHERE NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=next.new_id)`); err != nil {
			return err
		}
	}
	_, fields, _ := strings.Cut(seriesMetadataColumns, ",")
	//nolint:gosec // G202: fields is sliced from package-static seriesMetadataColumns
	if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,`+fields+`)
SELECT next.new_id,`+fields+`
FROM scan_series_successors next JOIN series_metadata sm ON sm.series_id=next.old_id
WHERE true ON CONFLICT(series_id) DO NOTHING`); err != nil {
		return err
	}
	for _, pair := range []struct{ table, fields string }{
		{"series_source_bindings", "source_id,entry_id,match_origin,confidence,source_generation,updated_at"},
		{"series_cover_candidates", "source_id,entry_id,cover_kind,cover_ref,is_nsfw,nsfw_known,rank_order,source_generation,updated_at"},
	} {
		//nolint:gosec // G202: table/fields come from the inline static literal slice above
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO `+pair.table+`(series_id,`+pair.fields+`)
SELECT next.new_id,`+pair.fields+`
FROM scan_series_successors next JOIN `+pair.table+` old ON old.series_id=next.old_id`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position)
SELECT cs.collection_id,next.new_id,cs.position
FROM scan_series_successors next JOIN collection_series cs ON cs.series_id=next.old_id
WHERE true ON CONFLICT(collection_id,series_id) DO NOTHING`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_thumbnails(
 series_id,source_book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at
)
SELECT next.new_id,st.source_book_id,st.source_version,st.path,st.media_type,st.width,st.height,st.size,st.generation_duration_ns,st.created_at,st.updated_at
FROM scan_series_successors next JOIN series_thumbnails st ON st.series_id=next.old_id`); err != nil {
		return err
	}
	return nil
}
