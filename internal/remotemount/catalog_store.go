package remotemount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

type desiredRemoteMetadata struct {
	HasMetadata  bool
	Title        string
	Summary      string
	Status       string
	Publisher    string
	Language     string
	AgeRating    *int
	IsNSFW       bool
	BgmSubjectID *int64
	Genres       []string
	Tags         []string
	Authors      []database.Author
}

type desiredRemoteBook struct {
	FileID         string
	ParentCID      string
	Name           string
	Title          string
	Size           int64
	PickCode       string
	SHA1           string
	NumberSort     float64
	PageCount      int
	FileCreatedAt  time.Time
	FileModifiedAt time.Time
	ReadingDirHint string
}

type desiredRemoteSeries struct {
	CID            string
	Name           string
	RelativePath   string
	OneShot        bool
	CoverRevision  string
	FileModifiedAt time.Time
	Metadata       desiredRemoteMetadata
	Books          []desiredRemoteBook
}

type remoteCatalogBatch struct {
	FullSnapshot        bool
	PreserveLocalScrape bool
	SeenScanID          string
	Series              []desiredRemoteSeries
	DeletedSeriesCIDs   []string
}

type remoteCatalogCommitResult struct {
	Counts            SyncCounts
	Changed           bool
	ZipSummaryChanged bool
}

type existingSeriesRow struct {
	ID                         string
	ShortID                    string
	CID                        string
	Name                       string
	RelativePath               string
	OneShot                    bool
	FileModifiedAt             sql.NullString
	BooksCount                 int
	LatestBookModifiedAt       sql.NullString
	LatestBookCreatedAt        sql.NullString
	IngestBatchAt              string
	LatestBookContentUpdatedAt string
	SortModifiedAt             string
	SortCreatedAt              string
	CreatedAt                  string
}

type existingBookRow struct {
	ID                  string
	ShortID             string
	SeriesID            string
	FileID              string
	ParentCID           string
	Name                string
	Size                int64
	RawSize             int64
	NeedSizeCalibration bool
	PickCode            string
	SHA1                string
	FileCreatedAt       sql.NullString
	FileModifiedAt      sql.NullString
	NumberSort          float64
	ReadingDirHint      string
	CreatedAt           string
	ContentUpdatedAt    string
	SortCreatedAt       string
	SortModifiedAt      string
}

type existingZipSummary struct {
	Version   string
	PageCount int
}

type existingSeriesMetaRow struct {
	Exists        bool
	MatchOrigin   string
	ScrapeStatus  string
	ExtEntryID    string
	BgmSubjectID  sql.NullInt64
	Status        string
	StatusLock    bool
	Title         string
	TitleLock     bool
	TitleSort     string
	TitleSortLock bool
	Summary       string
	SummaryLock   bool
	Publisher     string
	PublisherLock bool
	AgeRating     sql.NullInt64
	AgeRatingLock bool
	Language      string
	LanguageLock  bool
	GenresJSON    string
	GenresLock    bool
	TagsJSON      string
	TagsLock      bool
	AuthorsJSON   string
	AuthorsLock   bool
	IsNSFW        bool
	NSFWLock      bool
}

func (m *Manager) commitRemoteCatalog(
	ctx context.Context,
	lib database.Library,
	batch remoteCatalogBatch,
) (remoteCatalogCommitResult, error) {
	if m == nil || m.store == nil {
		return remoteCatalogCommitResult{}, errors.New("database store is required")
	}
	seenScanID := strings.TrimSpace(batch.SeenScanID)
	if seenScanID == "" {
		seenScanID = "remote_sync"
	}

	var (
		result           remoteCatalogCommitResult
		unusedCovers     []string
		updatedCoverRevs map[string]string
		changedCoverCIDs []string
		deletedCoverCIDs []string
	)
	err := database.RetryOnBusyDefault(ctx, func() error {
		result = remoteCatalogCommitResult{}
		unusedCovers = nil
		updatedCoverRevs = make(map[string]string)
		changedCoverCIDs = nil
		deletedCoverCIDs = nil
		return m.store.WithTx(ctx, func(tx *sql.Tx) error {
			var enabled bool
			if err := tx.QueryRowContext(ctx, `SELECT enabled FROM libraries WHERE id=?`, lib.ID).Scan(&enabled); err != nil {
				return err
			}
			if !enabled {
				return context.Canceled
			}

			existingSeriesByCID, err := loadExistingRemoteSeriesTx(ctx, tx, lib.ID)
			if err != nil {
				return err
			}
			// Guard against wiping a populated remote mirror when an upstream glitch returns 0 series.
			if batch.FullSnapshot && len(existingSeriesByCID) > 0 && len(batch.Series) == 0 {
				return ErrRemoteEmptyCatalog
			}

			existingBooksByFile, err := loadExistingRemoteBooksTx(ctx, tx, lib.ID)
			if err != nil {
				return err
			}
			existingBooksBySeries := indexExistingBooksBySeries(existingBooksByFile)
			existingZipByBook, err := loadExistingZipSummariesTx(ctx, tx, lib.ID)
			if err != nil {
				return err
			}
			existingCoverRevs, err := loadExistingRemoteCoverRevsTx(ctx, tx, lib.ID)
			if err != nil {
				return err
			}

			batchTime := time.Now().UTC()
			now := database.FormatBatchMillis(batchTime)

			bulkEnabled := false
			enterBulk := func() error {
				if bulkEnabled {
					return nil
				}
				if _, execErr := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); execErr != nil {
					return execErr
				}
				bulkEnabled = true
				return nil
			}

			catalogChanged := false
			zipSummaryChanged := false
			desiredSeriesCIDs := make(map[string]struct{}, len(batch.Series))
			desiredBookFileIDs := make(map[string]struct{})
			updatedSeriesKeepFiles := make(map[string]map[string]struct{}, len(batch.Series))
			touchedSeriesIDs := make(map[string]struct{}, len(batch.Series))
			var (
				deleteBookIDs   []string
				deleteSeriesIDs []string
				reassignedMoves []database.ReassignedBookMove
			)

			for _, ds := range batch.Series {
				cid := strings.TrimSpace(ds.CID)
				if cid == "" {
					continue
				}
				desiredSeriesCIDs[cid] = struct{}{}
				sMod := database.SanitizeFileTime(ds.FileModifiedAt, batchTime)
				exSeries, hasSeries := existingSeriesByCID[cid]
				var seriesID string
				if !hasSeries {
					if err := enterBulk(); err != nil {
						return err
					}
					seriesID = id.NewTSID()
					sortCre := database.BuildSeriesSortCreatedAt(now, "", "", sMod, batchTime)
					sortMod := database.BuildSeriesSortModifiedAt(now, "", sMod, batchTime)
					if _, err := tx.ExecContext(ctx, `
INSERT INTO series(
 id,short_id,library_id,cid,name,relative_path,one_shot,file_modified_at,
 books_count,ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,
 created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?,?,?,?)`,
						seriesID, seriesID, lib.ID, cid, ds.Name, ds.RelativePath, boolToInt(ds.OneShot), nullableText(sMod),
						now, now, sortMod, sortCre, now, now, seenScanID); err != nil {
						return err
					}
					exSeries = existingSeriesRow{
						ID:                         seriesID,
						ShortID:                    seriesID,
						CID:                        cid,
						Name:                       ds.Name,
						RelativePath:               ds.RelativePath,
						OneShot:                    ds.OneShot,
						FileModifiedAt:             nullableText(sMod),
						IngestBatchAt:              now,
						LatestBookContentUpdatedAt: now,
						SortModifiedAt:             sortMod,
						SortCreatedAt:              sortCre,
						CreatedAt:                  now,
					}
					existingSeriesByCID[cid] = exSeries
					catalogChanged = true
					touchedSeriesIDs[seriesID] = struct{}{}
				} else {
					seriesID = exSeries.ID
					needSeriesUpdate := exSeries.Name != ds.Name ||
						exSeries.RelativePath != ds.RelativePath ||
						exSeries.OneShot != ds.OneShot ||
						nullStringVal(exSeries.FileModifiedAt) != sMod
					if needSeriesUpdate {
						if err := enterBulk(); err != nil {
							return err
						}
						if _, err := tx.ExecContext(ctx, `
UPDATE series SET name=?,relative_path=?,one_shot=?,file_modified_at=?,updated_at=?,seen_scan_id=?
WHERE id=?`,
							ds.Name, ds.RelativePath, boolToInt(ds.OneShot), nullableText(sMod), now, seenScanID, seriesID); err != nil {
							return err
						}
						exSeries.Name = ds.Name
						exSeries.RelativePath = ds.RelativePath
						exSeries.OneShot = ds.OneShot
						exSeries.FileModifiedAt = nullableText(sMod)
						existingSeriesByCID[cid] = exSeries
						catalogChanged = true
						touchedSeriesIDs[seriesID] = struct{}{}
					}
				}
				if coverRev := strings.TrimSpace(ds.CoverRevision); coverRev != "" {
					updatedCoverRevs[cid] = coverRev
					revChanged, err := syncRemoteCoverRevTx(ctx, tx, seriesID, cid, coverRev, hasSeries, existingCoverRevs, m.getSeriesCoverRev, lib.ID, now, enterBulk)
					if err != nil {
						return err
					}
					if revChanged {
						catalogChanged = true
						changedCoverCIDs = append(changedCoverCIDs, cid)
					}
				}

				seriesBookFileIDs := make(map[string]struct{}, len(ds.Books))
				updatedSeriesKeepFiles[seriesID] = seriesBookFileIDs
				for _, dbBook := range ds.Books {
					fid := strings.TrimSpace(dbBook.FileID)
					if fid == "" {
						continue
					}
					seriesBookFileIDs[fid] = struct{}{}
					desiredBookFileIDs[fid] = struct{}{}

					parentCID := strings.TrimSpace(dbBook.ParentCID)
					if parentCID == "" {
						parentCID = cid
					}
					fCre := database.SanitizeFileTime(dbBook.FileCreatedAt, batchTime)
					fMod := database.SanitizeFileTime(dbBook.FileModifiedAt, batchTime)
					readDir := normalizeReadingDirHint(dbBook.ReadingDirHint)

					exBook, hasBook := existingBooksByFile[fid]
					var bookID string
					var liveBook database.Book
					if !hasBook {
						if err := enterBulk(); err != nil {
							return err
						}
						bookID = id.NewTSID()
						sortCre := database.BuildBookSortCreatedAt(now, fCre, fMod, batchTime)
						sortMod := database.BuildBookSortModifiedAt(now, fMod, batchTime)
						if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
 id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,reading_dir_hint,
 content_updated_at,sort_created_at,sort_modified_at,
 created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,0,0,'',?,?,?,?,?,?,?,?,?,?,?,?)`,
							bookID, bookID, seriesID, lib.ID, fid, parentCID, dbBook.Name, dbBook.Size, dbBook.PickCode, dbBook.SHA1,
							nullableText(fCre), nullableText(fMod), dbBook.NumberSort, readDir,
							now, sortCre, sortMod, now, now, seenScanID); err != nil {
							return err
						}
						catalogChanged = true
						touchedSeriesIDs[seriesID] = struct{}{}
						liveBook = database.Book{
							ID:        bookID,
							SeriesID:  seriesID,
							LibraryID: lib.ID,
							FileID:    fid,
							Name:      dbBook.Name,
							Size:      dbBook.Size,
							SHA1:      dbBook.SHA1,
						}
						if fMod != "" {
							t := parseFlexibleTime(fMod)
							if !t.IsZero() {
								liveBook.FileModifiedAt = &t
							}
						}
						existingBooksByFile[fid] = existingBookRow{
							ID:               bookID,
							ShortID:          bookID,
							SeriesID:         seriesID,
							FileID:           fid,
							ParentCID:        parentCID,
							Name:             dbBook.Name,
							Size:             dbBook.Size,
							PickCode:         dbBook.PickCode,
							SHA1:             dbBook.SHA1,
							FileCreatedAt:    nullableText(fCre),
							FileModifiedAt:   nullableText(fMod),
							NumberSort:       dbBook.NumberSort,
							ReadingDirHint:   readDir,
							CreatedAt:        now,
							ContentUpdatedAt: now,
							SortCreatedAt:    sortCre,
							SortModifiedAt:   sortMod,
						}
						setSeriesBookIndex(existingBooksBySeries, "", seriesID, fid, bookID)
					} else {
						bookID = exBook.ID
						existingCreated := database.NormalizeStoredBatchMillis(exBook.CreatedAt, batchTime)
						existingContent := database.NormalizeStoredBatchMillis(nonEmptyString(exBook.ContentUpdatedAt, exBook.CreatedAt), batchTime)
						sha1Changed := dbBook.SHA1 != exBook.SHA1 && !(exBook.SHA1 == "" && dbBook.SHA1 != "")
						sizeChanged := dbBook.Size != exBook.Size && !(dbBook.Size == 0 && exBook.Size > 0)
						modChanged := fMod != database.SanitizeFileTimeString(nullStringVal(exBook.FileModifiedAt), batchTime)
						contentUpdatedAt := existingContent
						if sizeChanged || sha1Changed || modChanged {
							contentUpdatedAt = now
						}
						sortCre := database.BuildBookSortCreatedAt(existingCreated, fCre, fMod, batchTime)
						sortMod := database.BuildBookSortModifiedAt(contentUpdatedAt, fMod, batchTime)

						needBookUpdate := exBook.SeriesID != seriesID ||
							exBook.ParentCID != parentCID ||
							exBook.Name != dbBook.Name ||
							exBook.Size != dbBook.Size ||
							exBook.RawSize != 0 ||
							exBook.NeedSizeCalibration ||
							exBook.PickCode != dbBook.PickCode ||
							exBook.SHA1 != dbBook.SHA1 ||
							nullStringVal(exBook.FileCreatedAt) != fCre ||
							nullStringVal(exBook.FileModifiedAt) != fMod ||
							exBook.NumberSort != dbBook.NumberSort ||
							exBook.ReadingDirHint != readDir ||
							exBook.ContentUpdatedAt != contentUpdatedAt ||
							exBook.SortCreatedAt != sortCre ||
							exBook.SortModifiedAt != sortMod
						if needBookUpdate {
							if err := enterBulk(); err != nil {
								return err
							}
							if exBook.SeriesID != seriesID {
								touchedSeriesIDs[exBook.SeriesID] = struct{}{}
								reassignedMoves = append(reassignedMoves, database.ReassignedBookMove{
									BookID:       bookID,
									OldSeriesID:  exBook.SeriesID,
									NewSeriesID:  seriesID,
									NewParentCID: parentCID,
								})
							}
							if _, err := tx.ExecContext(ctx, `
UPDATE books SET
 series_id=?,parent_cid=?,name=?,size=?,raw_size=0,need_size_calibration=0,pick_code=?,sha1=?,
 file_created_at=?,file_modified_at=?,number_sort=?,reading_dir_hint=?,
 content_updated_at=?,sort_created_at=?,sort_modified_at=?,
 updated_at=?,seen_scan_id=?
WHERE id=?`,
								seriesID, parentCID, dbBook.Name, dbBook.Size, dbBook.PickCode, dbBook.SHA1,
								nullableText(fCre), nullableText(fMod), dbBook.NumberSort, readDir,
								contentUpdatedAt, sortCre, sortMod, now, seenScanID, bookID); err != nil {
								return err
							}
							catalogChanged = true
							touchedSeriesIDs[seriesID] = struct{}{}
							prevSeriesID := exBook.SeriesID
							exBook.SeriesID = seriesID
							exBook.ParentCID = parentCID
							exBook.Name = dbBook.Name
							exBook.Size = dbBook.Size
							exBook.RawSize = 0
							exBook.NeedSizeCalibration = false
							exBook.PickCode = dbBook.PickCode
							exBook.SHA1 = dbBook.SHA1
							exBook.FileCreatedAt = nullableText(fCre)
							exBook.FileModifiedAt = nullableText(fMod)
							exBook.NumberSort = dbBook.NumberSort
							exBook.ReadingDirHint = readDir
							exBook.ContentUpdatedAt = contentUpdatedAt
							exBook.SortCreatedAt = sortCre
							exBook.SortModifiedAt = sortMod
							existingBooksByFile[fid] = exBook
							setSeriesBookIndex(existingBooksBySeries, prevSeriesID, seriesID, fid, bookID)
						}
						liveBook = database.Book{
							ID:        bookID,
							SeriesID:  seriesID,
							LibraryID: lib.ID,
							FileID:    fid,
							Name:      dbBook.Name,
							Size:      dbBook.Size,
							SHA1:      dbBook.SHA1,
						}
						if fMod != "" {
							t := parseFlexibleTime(fMod)
							if !t.IsZero() {
								liveBook.FileModifiedAt = &t
							}
						}
					}

					// Sync lightweight zip_indexes summary, clearing stale rows if upstream replaced
					// the archive and its pageCount returned to cold 0.
					zipChanged, err := syncRemoteBookZipSummaryTx(ctx, tx, bookID, liveBook, dbBook.PageCount, existingZipByBook, now, enterBulk)
					if err != nil {
						return err
					}
					if zipChanged {
						zipSummaryChanged = true
					}

					titleChanged, err := upsertRemoteBookTitleTx(
						ctx, tx, bookID, dbBook.Name, dbBook.Title, batch.PreserveLocalScrape, now, enterBulk,
					)
					if err != nil {
						return err
					}
					if titleChanged {
						catalogChanged = true
					}
				}

				if ds.Metadata.HasMetadata {
					metaChanged, err := upsertRemoteSeriesMetadataTx(
						ctx, tx, seriesID, ds.Name, ds.Metadata, batch.PreserveLocalScrape, now, enterBulk,
					)
					if err != nil {
						return err
					}
					if metaChanged {
						catalogChanged = true
					}
				}
			}

			// In incremental delta mode, collect removed books AFTER all series/book moves
			// have updated existingBooksBySeries so cross-series moves never delete or collide.
			if !batch.FullSnapshot {
				incDeletes, incChanged := collectIncrementalDeletedBooks(updatedSeriesKeepFiles, existingBooksBySeries, desiredBookFileIDs, touchedSeriesIDs)
				deleteBookIDs = append(deleteBookIDs, incDeletes...)
				if incChanged {
					catalogChanged = true
				}
			}

			// Collect stale books and series for atomic UD-03 retention + chunked deletion.
			if batch.FullSnapshot {
				for fid, eb := range existingBooksByFile {
					if _, keep := desiredBookFileIDs[fid]; !keep {
						deleteBookIDs = append(deleteBookIDs, eb.ID)
						touchedSeriesIDs[eb.SeriesID] = struct{}{}
					}
				}
				for cid, es := range existingSeriesByCID {
					if _, keep := desiredSeriesCIDs[cid]; !keep {
						deleteSeriesIDs = append(deleteSeriesIDs, es.ID)
						deletedCoverCIDs = append(deletedCoverCIDs, cid)
						delete(touchedSeriesIDs, es.ID)
					}
				}
			} else if len(batch.DeletedSeriesCIDs) > 0 {
				for _, rawCID := range batch.DeletedSeriesCIDs {
					cid := strings.TrimSpace(rawCID)
					if cid == "" {
						continue
					}
					if es, ok := existingSeriesByCID[cid]; ok {
						deleteSeriesIDs = append(deleteSeriesIDs, es.ID)
						deletedCoverCIDs = append(deletedCoverCIDs, cid)
						delete(touchedSeriesIDs, es.ID)
					}
				}
			}
			// Migrate book-scoped child rows (progress, tombstones, stats, password bindings,
			// maintenance runs) to the new series BEFORE deleting removed old series so
			// ON DELETE CASCADE on series(id) never wipes surviving moved books.
			if err := database.MoveReassignedBooksStateTx(ctx, tx, reassignedMoves); err != nil {
				return err
			}
			if len(deleteBookIDs) > 0 || len(deleteSeriesIDs) > 0 {
				if err := enterBulk(); err != nil {
					return err
				}
				var delErr error
				unusedCovers, delErr = m.store.DeleteRemoteCatalogItemsTx(ctx, tx, lib.ID, deleteBookIDs, deleteSeriesIDs)
				if delErr != nil {
					return delErr
				}
				catalogChanged = true
			}

			// Recompute series rollups and sort keys for touched series.
			if len(touchedSeriesIDs) > 0 {
				seriesIDs := make([]string, 0, len(touchedSeriesIDs))
				for sid := range touchedSeriesIDs {
					seriesIDs = append(seriesIDs, sid)
				}
				slices.Sort(seriesIDs)
				if err := recomputeSeriesRollupsTx(ctx, tx, seriesIDs, now, batchTime); err != nil {
					return err
				}
			}

			if err := finishRemoteCatalogBulkTx(ctx, tx, bulkEnabled, catalogChanged, zipSummaryChanged || len(reassignedMoves) > 0); err != nil {
				return err
			}

			var seriesCount, bookCount int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, lib.ID).Scan(&seriesCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, lib.ID).Scan(&bookCount); err != nil {
				return err
			}

			result = remoteCatalogCommitResult{
				Counts:            SyncCounts{Series: seriesCount, Books: bookCount},
				Changed:           catalogChanged,
				ZipSummaryChanged: zipSummaryChanged,
			}
			return nil
		})
	})
	if err != nil {
		return remoteCatalogCommitResult{}, err
	}

	m.applySeriesCoverRevs(lib.ID, updatedCoverRevs, deletedCoverCIDs)
	if m.cfg.hooks.OnSeriesCoverChanged != nil && (len(changedCoverCIDs) > 0 || len(deletedCoverCIDs) > 0) {
		seenInvalidated := make(map[string]struct{}, len(changedCoverCIDs)+len(deletedCoverCIDs))
		for _, cid := range changedCoverCIDs {
			if _, dup := seenInvalidated[cid]; dup {
				continue
			}
			seenInvalidated[cid] = struct{}{}
			m.cfg.hooks.OnSeriesCoverChanged(lib.ID, cid)
		}
		for _, cid := range deletedCoverCIDs {
			if _, dup := seenInvalidated[cid]; dup {
				continue
			}
			seenInvalidated[cid] = struct{}{}
			m.cfg.hooks.OnSeriesCoverChanged(lib.ID, cid)
		}
	}

	m.store.FinalizeRemoteCatalogCommit(ctx, result.Changed, result.ZipSummaryChanged, unusedCovers)
	if result.Changed || result.ZipSummaryChanged {
		if m.cfg.hooks.OnLibrarySynced != nil {
			m.cfg.hooks.OnLibrarySynced(lib.ID, result.Counts)
		}
	}
	return result, nil
}

func indexExistingBooksBySeries(booksByFile map[string]existingBookRow) map[string]map[string]string {
	out := make(map[string]map[string]string)
	for fid, eb := range booksByFile {
		setSeriesBookIndex(out, "", eb.SeriesID, fid, eb.ID)
	}
	return out
}

func setSeriesBookIndex(bySeries map[string]map[string]string, prevSeriesID, newSeriesID, fid, bookID string) {
	if prevSeriesID != "" && prevSeriesID != newSeriesID {
		if oldBucket := bySeries[prevSeriesID]; oldBucket != nil {
			delete(oldBucket, fid)
		}
	}
	if newSeriesID == "" {
		return
	}
	bucket := bySeries[newSeriesID]
	if bucket == nil {
		bucket = make(map[string]string)
		bySeries[newSeriesID] = bucket
	}
	bucket[fid] = bookID
}

func collectIncrementalDeletedBooks(
	updatedSeriesKeepFiles map[string]map[string]struct{},
	booksBySeries map[string]map[string]string,
	desiredBookFileIDs map[string]struct{},
	touchedSeriesIDs map[string]struct{},
) ([]string, bool) {
	var deleteIDs []string
	changed := false
	for seriesID, keepFiles := range updatedSeriesKeepFiles {
		for fid, bookID := range booksBySeries[seriesID] {
			if _, keep := keepFiles[fid]; keep {
				continue
			}
			if _, moved := desiredBookFileIDs[fid]; moved {
				continue
			}
			deleteIDs = append(deleteIDs, bookID)
			changed = true
			touchedSeriesIDs[seriesID] = struct{}{}
		}
	}
	return deleteIDs, changed
}

func loadExistingRemoteCoverRevsTx(ctx context.Context, tx *sql.Tx, libraryID string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT s.cid, r.cover_rev
FROM series s
JOIN remote_series_cover_revs r ON r.series_id=s.id
WHERE s.library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var cid, rev string
		if err := rows.Scan(&cid, &rev); err != nil {
			return nil, err
		}
		out[cid] = rev
	}
	return out, rows.Err()
}

func syncRemoteCoverRevTx(
	ctx context.Context,
	tx *sql.Tx,
	seriesID, cid, coverRev string,
	hasSeries bool,
	persisted map[string]string,
	memLookup func(string, string) (string, bool),
	libraryID, now string,
	enterBulk func() error,
) (bool, error) {
	prevRev, seen := persisted[cid]
	if !seen && memLookup != nil {
		prevRev, seen = memLookup(libraryID, cid)
	}
	changed := hasSeries && seen && prevRev != coverRev
	if changed {
		if err := enterBulk(); err != nil {
			return false, err
		}
	}
	if !seen || prevRev != coverRev || persisted[cid] != coverRev {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO remote_series_cover_revs(series_id,cover_rev,updated_at)
VALUES(?,?,?)
ON CONFLICT(series_id) DO UPDATE SET cover_rev=excluded.cover_rev, updated_at=excluded.updated_at`,
			seriesID, coverRev, now); err != nil {
			return false, err
		}
		persisted[cid] = coverRev
	}
	return changed, nil
}

func syncRemoteBookZipSummaryTx(
	ctx context.Context,
	tx *sql.Tx,
	bookID string,
	liveBook database.Book,
	pageCount int,
	existingZipByBook map[string]existingZipSummary,
	now string,
	enterBulk func() error,
) (bool, error) {
	ver := virtualBookVersion(liveBook)
	exZip, hasZip := existingZipByBook[bookID]
	if pageCount > 0 {
		if hasZip && exZip.Version == ver && exZip.PageCount == pageCount {
			return false, nil
		}
		if err := enterBulk(); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
VALUES(?,?,?,'[]',0,?,?)
ON CONFLICT(book_id) DO UPDATE SET
 version=excluded.version,
 page_count=excluded.page_count,
 index_json=CASE WHEN zip_indexes.version=excluded.version AND zip_indexes.index_json<>'[]' THEN zip_indexes.index_json ELSE '[]' END,
 updated_at=excluded.updated_at`,
			bookID, ver, pageCount, now, now); err != nil {
			return false, err
		}
		existingZipByBook[bookID] = existingZipSummary{Version: ver, PageCount: pageCount}
		return true, nil
	}
	if hasZip && exZip.Version != ver {
		if err := enterBulk(); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM zip_indexes WHERE book_id=?`, bookID); err != nil {
			return false, err
		}
		delete(existingZipByBook, bookID)
		return true, nil
	}
	return false, nil
}

func loadExistingRemoteSeriesTx(ctx context.Context, tx *sql.Tx, libraryID string) (map[string]existingSeriesRow, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id,short_id,cid,name,relative_path,one_shot,file_modified_at,
       books_count,latest_book_modified_at,latest_book_created_at,
       ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,created_at
FROM series WHERE library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]existingSeriesRow)
	for rows.Next() {
		var r existingSeriesRow
		var oneShotInt int
		if err := rows.Scan(
			&r.ID, &r.ShortID, &r.CID, &r.Name, &r.RelativePath, &oneShotInt, &r.FileModifiedAt,
			&r.BooksCount, &r.LatestBookModifiedAt, &r.LatestBookCreatedAt,
			&r.IngestBatchAt, &r.LatestBookContentUpdatedAt, &r.SortModifiedAt, &r.SortCreatedAt, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		r.OneShot = oneShotInt != 0
		out[r.CID] = r
	}
	return out, rows.Err()
}

func loadExistingRemoteBooksTx(ctx context.Context, tx *sql.Tx, libraryID string) (map[string]existingBookRow, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id,short_id,series_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,
       pick_code,sha1,file_created_at,file_modified_at,number_sort,reading_dir_hint,
       created_at,content_updated_at,sort_created_at,sort_modified_at
FROM books WHERE library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]existingBookRow)
	for rows.Next() {
		var r existingBookRow
		var needCalInt int
		if err := rows.Scan(
			&r.ID, &r.ShortID, &r.SeriesID, &r.FileID, &r.ParentCID, &r.Name, &r.Size, &r.RawSize, &needCalInt,
			&r.PickCode, &r.SHA1, &r.FileCreatedAt, &r.FileModifiedAt, &r.NumberSort, &r.ReadingDirHint,
			&r.CreatedAt, &r.ContentUpdatedAt, &r.SortCreatedAt, &r.SortModifiedAt,
		); err != nil {
			return nil, err
		}
		r.NeedSizeCalibration = needCalInt != 0
		out[r.FileID] = r
	}
	return out, rows.Err()
}

func loadExistingZipSummariesTx(ctx context.Context, tx *sql.Tx, libraryID string) (map[string]existingZipSummary, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT z.book_id,z.version,z.page_count
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
JOIN books b ON b.id=z.book_id
WHERE b.library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]existingZipSummary)
	for rows.Next() {
		var bookID, version string
		var pageCount int
		if err := rows.Scan(&bookID, &version, &pageCount); err != nil {
			return nil, err
		}
		out[bookID] = existingZipSummary{Version: version, PageCount: pageCount}
	}
	return out, rows.Err()
}

func loadExistingSeriesMetaTx(ctx context.Context, tx *sql.Tx, seriesID string) (existingSeriesMetaRow, error) {
	var (
		r                            existingSeriesMetaRow
		statusLock, titleLock        int
		titleSortLock, summaryLock   int
		publisherLock, ageRatingLock int
		languageLock, genresLock     int
		tagsLock, authorsLock        int
		isNSFW, nsfwLock             int
	)
	err := tx.QueryRowContext(ctx, `
SELECT match_origin,scrape_status,ext_entry_id,bgm_subject_id,
       status,status_lock,title,title_lock,title_sort,title_sort_lock,
       summary,summary_lock,publisher,publisher_lock,age_rating,age_rating_lock,
       language,language_lock,genres_json,genres_lock,tags_json,tags_lock,
       authors_json,authors_lock,is_nsfw,nsfw_lock
FROM series_metadata WHERE series_id=?`, seriesID).Scan(
		&r.MatchOrigin, &r.ScrapeStatus, &r.ExtEntryID, &r.BgmSubjectID,
		&r.Status, &statusLock, &r.Title, &titleLock, &r.TitleSort, &titleSortLock,
		&r.Summary, &summaryLock, &r.Publisher, &publisherLock, &r.AgeRating, &ageRatingLock,
		&r.Language, &languageLock, &r.GenresJSON, &genresLock, &r.TagsJSON, &tagsLock,
		&r.AuthorsJSON, &authorsLock, &isNSFW, &nsfwLock,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return existingSeriesMetaRow{}, nil
	}
	if err != nil {
		return existingSeriesMetaRow{}, err
	}
	r.Exists = true
	r.StatusLock = statusLock != 0
	r.TitleLock = titleLock != 0
	r.TitleSortLock = titleSortLock != 0
	r.SummaryLock = summaryLock != 0
	r.PublisherLock = publisherLock != 0
	r.AgeRatingLock = ageRatingLock != 0
	r.LanguageLock = languageLock != 0
	r.GenresLock = genresLock != 0
	r.TagsLock = tagsLock != 0
	r.AuthorsLock = authorsLock != 0
	r.IsNSFW = isNSFW != 0
	r.NSFWLock = nsfwLock != 0
	return r, nil
}

func upsertRemoteSeriesMetadataTx(
	ctx context.Context,
	tx *sql.Tx,
	seriesID, fallbackName string,
	in desiredRemoteMetadata,
	preserveLocalScrape bool,
	now string,
	enterBulk func() error,
) (bool, error) {
	cur, err := loadExistingSeriesMetaTx(ctx, tx, seriesID)
	if err != nil {
		return false, err
	}
	if cur.Exists {
		if cur.MatchOrigin == "manual" || cur.MatchOrigin == "agent" {
			return false, nil
		}
		if preserveLocalScrape &&
			(cur.ScrapeStatus == database.ScrapeStatusMatched || (cur.BgmSubjectID.Valid && cur.BgmSubjectID.Int64 > 0) || strings.TrimSpace(cur.ExtEntryID) != "") {
			return false, nil
		}
	}

	nextStatus := nonEmptyString(cur.Status, "ONGOING")
	if !cur.StatusLock && strings.TrimSpace(in.Status) != "" {
		nextStatus = strings.ToUpper(strings.TrimSpace(in.Status))
	}
	nextTitle := cur.Title
	if !cur.TitleLock {
		if t := strings.TrimSpace(in.Title); t != "" {
			nextTitle = t
		} else if nextTitle == "" {
			nextTitle = strings.TrimSpace(fallbackName)
		}
	}
	nextTitleSort := cur.TitleSort
	if !cur.TitleSortLock {
		if nextTitle != "" {
			nextTitleSort = nextTitle
		} else if nextTitleSort == "" {
			nextTitleSort = strings.TrimSpace(fallbackName)
		}
	}
	nextSummary := cur.Summary
	if !cur.SummaryLock {
		nextSummary = strings.TrimSpace(in.Summary)
	}
	nextPublisher := cur.Publisher
	if !cur.PublisherLock {
		nextPublisher = strings.TrimSpace(in.Publisher)
	}
	nextLanguage := cur.Language
	if !cur.LanguageLock {
		nextLanguage = strings.TrimSpace(in.Language)
	}
	nextAgeRating := cur.AgeRating
	if !cur.AgeRatingLock {
		if in.AgeRating != nil && *in.AgeRating > 0 {
			nextAgeRating = sql.NullInt64{Int64: int64(*in.AgeRating), Valid: true}
		} else {
			nextAgeRating = sql.NullInt64{}
		}
	}
	nextBgmID := cur.BgmSubjectID
	if !preserveLocalScrape {
		if in.BgmSubjectID != nil && *in.BgmSubjectID > 0 {
			nextBgmID = sql.NullInt64{Int64: *in.BgmSubjectID, Valid: true}
		} else {
			nextBgmID = sql.NullInt64{}
		}
	}
	nextIsNSFW, err := resolveRemoteSeriesNSFW(ctx, tx, seriesID, cur, in.IsNSFW)
	if err != nil {
		return false, err
	}

	cleanGenres := cleanUniqueStrings(in.Genres)
	cleanTags := cleanUniqueStrings(in.Tags)
	cleanAuthors := cleanUniqueAuthors(in.Authors)

	nextGenresJSON := nonEmptyString(cur.GenresJSON, "[]")
	if !cur.GenresLock {
		raw, _ := json.Marshal(cleanGenres)
		nextGenresJSON = string(raw)
	}
	nextTagsJSON := nonEmptyString(cur.TagsJSON, "[]")
	if !cur.TagsLock {
		raw, _ := json.Marshal(cleanTags)
		nextTagsJSON = string(raw)
	}
	nextAuthorsJSON := nonEmptyString(cur.AuthorsJSON, "[]")
	if !cur.AuthorsLock {
		raw, _ := json.Marshal(cleanAuthors)
		nextAuthorsJSON = string(raw)
	}

	if cur.Exists &&
		cur.Status == nextStatus &&
		cur.Title == nextTitle &&
		cur.TitleSort == nextTitleSort &&
		cur.Summary == nextSummary &&
		cur.Publisher == nextPublisher &&
		cur.Language == nextLanguage &&
		cur.AgeRating == nextAgeRating &&
		cur.BgmSubjectID == nextBgmID &&
		cur.IsNSFW == nextIsNSFW &&
		cur.GenresJSON == nextGenresJSON &&
		cur.TagsJSON == nextTagsJSON &&
		cur.AuthorsJSON == nextAuthorsJSON {
		return false, nil
	}

	if err := enterBulk(); err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(
 series_id,bgm_subject_id,status,title,title_sort,summary,publisher,age_rating,language,
 genres_json,tags_json,authors_json,is_nsfw,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(series_id) DO UPDATE SET
 bgm_subject_id=excluded.bgm_subject_id,
 status=excluded.status,
 title=excluded.title,
 title_sort=excluded.title_sort,
 summary=excluded.summary,
 publisher=excluded.publisher,
 age_rating=excluded.age_rating,
 language=excluded.language,
 genres_json=excluded.genres_json,
 tags_json=excluded.tags_json,
 authors_json=excluded.authors_json,
 is_nsfw=excluded.is_nsfw,
 updated_at=excluded.updated_at`,
		seriesID, nextBgmID, nextStatus, nextTitle, nextTitleSort, nextSummary,
		nextPublisher, nextAgeRating, nextLanguage,
		nextGenresJSON, nextTagsJSON, nextAuthorsJSON, boolToInt(nextIsNSFW), now); err != nil {
		return false, err
	}

	if !cur.GenresLock && (!cur.Exists || cur.GenresJSON != nextGenresJSON) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM series_genres WHERE series_id=?`, seriesID); err != nil {
			return false, err
		}
		for _, g := range cleanGenres {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO series_genres(series_id,genre) VALUES(?,?)`, seriesID, g); err != nil {
				return false, err
			}
		}
	}
	if !cur.TagsLock && (!cur.Exists || cur.TagsJSON != nextTagsJSON) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM series_tags WHERE series_id=?`, seriesID); err != nil {
			return false, err
		}
		for _, tg := range cleanTags {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES(?,?)`, seriesID, tg); err != nil {
				return false, err
			}
		}
	}
	if !cur.AuthorsLock && (!cur.Exists || cur.AuthorsJSON != nextAuthorsJSON) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM series_authors WHERE series_id=?`, seriesID); err != nil {
			return false, err
		}
		for _, a := range cleanAuthors {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO series_authors(series_id,name,role) VALUES(?,?,?)`, seriesID, a.Name, a.Role); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

func recomputeSeriesRollupsTx(ctx context.Context, tx *sql.Tx, seriesIDs []string, now string, batchTime time.Time) error {
	for _, chunk := range chunkStringSlice(seriesIDs, 400) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		type rollupRow struct {
			seriesID      string
			count         int
			latestMod     string
			latestCre     string
			latestContent string
		}
		rollups := make(map[string]rollupRow, len(chunk))
		query := database.ExpandInPlaceholders(`
SELECT series_id,count(*),
       COALESCE(MAX(file_modified_at),''),
       COALESCE(MAX(file_created_at),''),
       COALESCE(MAX(COALESCE(NULLIF(content_updated_at,''),created_at)),'')
FROM books WHERE series_id IN (?...)
GROUP BY series_id`, len(chunk))
		if err := func() error {
			rows, err := tx.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rr rollupRow
				if err := rows.Scan(&rr.seriesID, &rr.count, &rr.latestMod, &rr.latestCre, &rr.latestContent); err != nil {
					return err
				}
				rollups[rr.seriesID] = rr
			}
			return rows.Err()
		}(); err != nil {
			return err
		}

		for _, sid := range chunk {
			var ingestBatch, createdAt string
			var sFileMod sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT ingest_batch_at,created_at,file_modified_at FROM series WHERE id=?`, sid).
				Scan(&ingestBatch, &createdAt, &sFileMod)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			rr := rollups[sid]
			effIngest := database.NormalizeStoredBatchMillis(nonEmptyString(ingestBatch, createdAt), batchTime)
			if effIngest == "" {
				effIngest = now
			}
			effContent := database.NormalizeStoredBatchMillis(nonEmptyString(rr.latestContent, effIngest), batchTime)
			if effContent == "" {
				effContent = effIngest
			}
			sortMod := database.BuildSeriesSortModifiedAt(effContent, rr.latestMod, nullStringVal(sFileMod), batchTime)
			sortCre := database.BuildSeriesSortCreatedAt(effIngest, rr.latestCre, rr.latestMod, nullStringVal(sFileMod), batchTime)
			if _, err := tx.ExecContext(ctx, `
UPDATE series SET
 books_count=?,
 latest_book_modified_at=?,
 latest_book_created_at=?,
 ingest_batch_at=?,
 latest_book_content_updated_at=?,
 sort_modified_at=?,
 sort_created_at=?
WHERE id=?`,
				rr.count, nullableText(rr.latestMod), nullableText(rr.latestCre),
				effIngest, effContent, sortMod, sortCre, sid); err != nil {
				return err
			}
		}
	}
	return nil
}

func upsertRemoteBookTitleTx(
	ctx context.Context,
	tx *sql.Tx,
	bookID, bookName, remoteTitle string,
	preserveLocalScrape bool,
	now string,
	enterBulk func() error,
) (bool, error) {
	desiredTitle := strings.TrimSpace(remoteTitle)
	defaultTitle := strings.TrimSpace(database.StripArchiveExt(bookName))
	if desiredTitle == "" || desiredTitle == defaultTitle {
		return false, nil
	}
	var (
		curTitle     string
		titleLock    int
		matchOrigin  string
		bgmSubjectID int64
		extEntryID   string
	)
	err := tx.QueryRowContext(ctx, `
SELECT title,title_lock,match_origin,bgm_subject_id,ext_entry_id
FROM book_metadata WHERE book_id=?`, bookID).Scan(
		&curTitle, &titleLock, &matchOrigin, &bgmSubjectID, &extEntryID,
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		if titleLock != 0 || matchOrigin == "manual" || matchOrigin == "agent" {
			return false, nil
		}
		if preserveLocalScrape && (bgmSubjectID > 0 || strings.TrimSpace(extEntryID) != "") {
			return false, nil
		}
		if curTitle == desiredTitle {
			return false, nil
		}
		if err := enterBulk(); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE book_metadata SET title=?,updated_at=? WHERE book_id=?`,
			desiredTitle, now, bookID); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := enterBulk(); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,updated_at) VALUES(?,?,?)`,
		bookID, desiredTitle, now); err != nil {
		return false, err
	}
	return true, nil
}

func chunkStringSlice(items []string, size int) [][]string {
	if len(items) == 0 {
		return nil
	}
	if size <= 0 {
		size = 400
	}
	out := make([][]string, 0, (len(items)+size-1)/size)
	for start := 0; start < len(items); start += size {
		end := min(start+size, len(items))
		out = append(out, items[start:end])
	}
	return out
}

func cleanUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		val := strings.TrimSpace(raw)
		if val == "" {
			continue
		}
		key := strings.ToLower(val)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, val)
	}
	return out
}

func cleanUniqueAuthors(items []database.Author) []database.Author {
	if len(items) == 0 {
		return []database.Author{}
	}
	out := make([]database.Author, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, a := range items {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(a.Role))
		if role == "" {
			role = "writer"
		}
		key := strings.ToLower(name) + "\x00" + role
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, database.Author{Name: name, Role: role})
	}
	return out
}

func normalizeReadingDirHint(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "rtl":
		return "rtl"
	case "ltr":
		return "ltr"
	default:
		return ""
	}
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullableText(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullStringVal(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}

func nonEmptyString(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func resolveRemoteSeriesNSFW(ctx context.Context, tx *sql.Tx, seriesID string, cur existingSeriesMetaRow, inNSFW bool) (bool, error) {
	nextIsNSFW := cur.IsNSFW
	if !cur.NSFWLock {
		nextIsNSFW = inNSFW
	}
	if nextIsNSFW {
		return true, nil
	}
	return database.SeriesHasNSFWBookTx(ctx, tx, seriesID)
}

func finishRemoteCatalogBulkTx(ctx context.Context, tx *sql.Tx, bulkEnabled, catalogChanged, progressChanged bool) error {
	if !bulkEnabled {
		return nil
	}
	switch {
	case catalogChanged && progressChanged:
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1,progress=progress+1 WHERE id=1`)
		return err
	case catalogChanged:
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1`)
		return err
	case progressChanged:
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0,progress=progress+1 WHERE id=1`)
		return err
	default:
		_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`)
		return err
	}
}
