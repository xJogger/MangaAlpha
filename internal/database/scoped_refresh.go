// Scoped incremental refresh commits add/update/remove/move operations inside a single
// bulk_mode WithTx transaction and retains non-blank user records before physical DELETE cascade.
// INVARIANT(§2.6, §2.8)

package database

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/natsort"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

var (
	ErrScopedRefreshLibraryHidden       = errors.New("library is hidden")
	ErrScopedRefreshUnionNotAllowed     = errors.New("union library cannot be refreshed directly")
	ErrScopedRefreshUnsupportedProvider = errors.New("library provider or encryption mode does not support scoped incremental refresh")
	ErrScopedRefreshRuleChanged         = errors.New("One-Shot rule changed during scoped refresh")
	ErrScopedRefreshScanActive          = errors.New("a full library scan is active or queued")
)

type ScopedRefreshFile struct {
	FileID              string
	Name                string
	Size                int64
	RawSize             int64
	NeedSizeCalibration bool
	ResourceKey         string
	PickCode            string
	SHA1                string
	FileCreatedAt       time.Time
	FileModifiedAt      time.Time
}

type ScopedRefreshDir struct {
	ParentCID    string
	DirName      string
	RelativePath string
	ModifiedAt   time.Time
	Files        []ScopedRefreshFile
}

type ScopedRefreshRequest struct {
	LibraryID           string
	ExpectedOneShot     bool
	ExpectedOneshotsDir string
	Dirs                []ScopedRefreshDir
	SeenScanID          string
}

type ScopedRefreshResult struct {
	Changed           bool
	SeriesAdded       int
	SeriesUpdated     int
	SeriesRemoved     int
	BooksAdded        int
	BooksUpdated      int
	BooksRemoved      int
	BooksMoved        int
	AffectedSeriesIDs []string
	AffectedUnionKeys []string
}

type scopedDesiredSeries struct {
	ID             string
	ShortID        string
	CID            string
	Name           string
	RelativePath   string
	OneShot        bool
	FileModifiedAt string
}

type scopedDesiredBook struct {
	ID                  string
	ShortID             string
	SeriesCID           string
	SeriesID            string
	FileID              string
	ParentCID           string
	Name                string
	Size                int64
	RawSize             int64
	NeedSizeCalibration bool
	ResourceKey         string
	PickCode            string
	SHA1                string
	FileCreatedAt       string
	FileModifiedAt      string
	NumberSort          float64
	ContentUpdatedAt    string
	SortCreatedAt       string
	SortModifiedAt      string
}

type scopedExistingSeries struct {
	ID                         string
	ShortID                    string
	CID                        string
	Name                       string
	RelativePath               string
	OneShot                    bool
	FileModifiedAt             sql.NullString
	IngestBatchAt              string
	LatestBookContentUpdatedAt string
	SortCreatedAt              string
	SortModifiedAt             string
	CreatedAt                  string
}

type scopedExistingBook struct {
	ID                  string
	ShortID             string
	SeriesID            string
	FileID              string
	ParentCID           string
	Name                string
	Size                int64
	RawSize             int64
	NeedSizeCalibration bool
	ResourceKey         string
	PickCode            string
	SHA1                string
	FileCreatedAt       sql.NullString
	FileModifiedAt      sql.NullString
	NumberSort          float64
	CreatedAt           string
	ContentUpdatedAt    string
	SortCreatedAt       string
	SortModifiedAt      string
}

type scopedReassignedBook struct {
	BookID       string
	OldSeriesID  string
	NewSeriesID  string
	NewParentCID string
}

func nullStrVal(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}

// CommitScopedRefresh atomically diffs and commits one or more target directories
// for a single physical library without touching unrelated directories/series/books.
func (s *Store) CommitScopedRefresh(ctx context.Context, req ScopedRefreshRequest) (ScopedRefreshResult, error) {
	libraryID := strings.TrimSpace(req.LibraryID)
	if libraryID == "" {
		return ScopedRefreshResult{}, errors.New("library ID is required")
	}
	if len(req.Dirs) == 0 {
		return ScopedRefreshResult{}, nil
	}

	// Deduplicate directories by ParentCID (keep latest listing).
	dirIndex := make(map[string]int, len(req.Dirs))
	dirs := make([]ScopedRefreshDir, 0, len(req.Dirs))
	for _, d := range req.Dirs {
		pcid := strings.TrimSpace(d.ParentCID)
		if pcid == "" {
			continue
		}
		d.ParentCID = pcid
		if idx, ok := dirIndex[pcid]; ok {
			dirs[idx] = d
		} else {
			dirIndex[pcid] = len(dirs)
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		return ScopedRefreshResult{}, nil
	}

	seenScanID := strings.TrimSpace(req.SeenScanID)
	if seenScanID == "" {
		seenScanID = "ingest"
	}

	cleanup := s.importedCoverCleanup()
	var (
		result    ScopedRefreshResult
		coverRefs []string
	)

	err := RetryOnBusyDefault(ctx, func() error {
		result = ScopedRefreshResult{}
		coverRefs = nil
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			var (
				enabled      bool
				providerType string
				cryptEnabled bool
				libName      string
				libOneShot   bool
				libOneshots  string
			)
			if err := tx.QueryRowContext(ctx, `
SELECT enabled,provider_type,crypt_enabled,name,one_shot,oneshots_directory
FROM libraries WHERE id=?`, libraryID).Scan(&enabled, &providerType, &cryptEnabled, &libName, &libOneShot, &libOneshots); err != nil {
				return err
			}
			if !enabled {
				return ErrScopedRefreshLibraryHidden
			}
			caps := providercap.EffectiveCaps(providerType, cryptEnabled)
			if caps.IsUnion {
				return ErrScopedRefreshUnionNotAllowed
			}
			if !caps.SupportsIncrementalPathIngest {
				return ErrScopedRefreshUnsupportedProvider
			}
			expectedDir := strings.TrimSpace(req.ExpectedOneshotsDir)
			actualDir := strings.TrimSpace(libOneshots)
			if libOneShot != req.ExpectedOneShot || (!libOneShot && !strings.EqualFold(actualDir, expectedDir)) {
				return ErrScopedRefreshRuleChanged
			}

			var scanActive bool
			if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM scan_runs WHERE library_id=? AND status IN ('queued','running'))`, libraryID).Scan(&scanActive); err != nil {
				return err
			}
			if scanActive {
				return ErrScopedRefreshScanActive
			}

			batchTime := time.Now().UTC()
			now := FormatBatchMillis(batchTime)
			desiredSeriesByCID := make(map[string]*scopedDesiredSeries)
			desiredBooksByFile := make(map[string]*scopedDesiredBook)
			targetParentCIDs := make([]string, 0, len(dirs))
			unionKeysSet := make(map[string]struct{})

			for _, dir := range dirs {
				targetParentCIDs = append(targetParentCIDs, dir.ParentCID)
				if strings.TrimSpace(dir.RelativePath) != "" {
					unionKeysSet[NormalizeUnionSeriesPath(dir.RelativePath)] = struct{}{}
				}

				// Deduplicate and naturally sort files identically to scanner.persistDirComics.
				filesByID := make(map[string]ScopedRefreshFile, len(dir.Files))
				files := make([]ScopedRefreshFile, 0, len(dir.Files))
				for _, f := range dir.Files {
					f.FileID = strings.TrimSpace(f.FileID)
					f.Name = strings.TrimSpace(f.Name)
					if f.FileID == "" || f.Name == "" {
						continue
					}
					if _, dup := filesByID[f.FileID]; dup {
						continue
					}
					filesByID[f.FileID] = f
					files = append(files, f)
				}
				if len(files) == 0 {
					continue
				}
				slices.SortFunc(files, func(a, b ScopedRefreshFile) int {
					if natsort.Less(a.Name, b.Name) {
						return -1
					}
					if natsort.Less(b.Name, a.Name) {
						return 1
					}
					return strings.Compare(a.FileID, b.FileID)
				})

				_, relativeDir, _ := strings.Cut(dir.RelativePath, "/")
				isOneShot := libOneShot || matchesOneshotsDirectory(relativeDir, libOneshots)
				if isOneShot {
					for _, f := range files {
						sCID := id.OneShotCID(f.FileID)
						relPath := path.Join(dir.RelativePath, f.Name)
						fMod := SanitizeFileTime(f.FileModifiedAt, batchTime)
						fCre := SanitizeFileTime(f.FileCreatedAt, batchTime)
						desiredSeriesByCID[sCID] = &scopedDesiredSeries{
							CID:            sCID,
							Name:           StripArchiveExt(f.Name),
							RelativePath:   relPath,
							OneShot:        true,
							FileModifiedAt: fMod,
						}
						unionKeysSet[NormalizeUnionSeriesPath(relPath)] = struct{}{}
						desiredBooksByFile[f.FileID] = &scopedDesiredBook{
							SeriesCID:           sCID,
							FileID:              f.FileID,
							ParentCID:           dir.ParentCID,
							Name:                f.Name,
							Size:                f.Size,
							RawSize:             f.RawSize,
							NeedSizeCalibration: f.NeedSizeCalibration,
							ResourceKey:         f.ResourceKey,
							PickCode:            f.PickCode,
							SHA1:                f.SHA1,
							FileCreatedAt:       fCre,
							FileModifiedAt:      fMod,
							NumberSort:          1,
						}
					}
				} else {
					sCID := dir.ParentCID
					sMod := SanitizeFileTime(dir.ModifiedAt, batchTime)
					desiredSeriesByCID[sCID] = &scopedDesiredSeries{
						CID:            sCID,
						Name:           dir.DirName,
						RelativePath:   dir.RelativePath,
						OneShot:        false,
						FileModifiedAt: sMod,
					}
					unionKeysSet[NormalizeUnionSeriesPath(dir.RelativePath)] = struct{}{}
					for idx, f := range files {
						fMod := SanitizeFileTime(f.FileModifiedAt, batchTime)
						fCre := SanitizeFileTime(f.FileCreatedAt, batchTime)
						desiredBooksByFile[f.FileID] = &scopedDesiredBook{
							SeriesCID:           sCID,
							FileID:              f.FileID,
							ParentCID:           dir.ParentCID,
							Name:                f.Name,
							Size:                f.Size,
							RawSize:             f.RawSize,
							NeedSizeCalibration: f.NeedSizeCalibration,
							ResourceKey:         f.ResourceKey,
							PickCode:            f.PickCode,
							SHA1:                f.SHA1,
							FileCreatedAt:       fCre,
							FileModifiedAt:      fMod,
							NumberSort:          float64(idx + 1),
						}
					}
				}
			}

			// 1. Load existing books in target parent_cids (via idx_books_library_parent_cid).
			existingTargetBooks := make(map[string]scopedExistingBook) // key: file_id
			for _, chunk := range chunkStrings(targetParentCIDs, sqlInChunkSize) {
				args := make([]any, 0, 1+len(chunk))
				args = append(args, libraryID)
				for _, pcid := range chunk {
					args = append(args, pcid)
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,series_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,content_updated_at,sort_created_at,sort_modified_at
FROM books
WHERE library_id=? AND parent_cid IN (?...)`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var b scopedExistingBook
						if err := rows.Scan(&b.ID, &b.ShortID, &b.SeriesID, &b.FileID, &b.ParentCID, &b.Name, &b.Size,
							&b.RawSize, &b.NeedSizeCalibration, &b.ResourceKey,
							&b.PickCode, &b.SHA1, &b.FileCreatedAt, &b.FileModifiedAt, &b.NumberSort,
							&b.CreatedAt, &b.ContentUpdatedAt, &b.SortCreatedAt, &b.SortModifiedAt); err != nil {
							return err
						}
						existingTargetBooks[b.FileID] = b
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			// 2. Also load existing books by desired file_id to detect cross-directory moves.
			existingByFile := make(map[string]scopedExistingBook, len(existingTargetBooks)+len(desiredBooksByFile))
			for fid, b := range existingTargetBooks {
				existingByFile[fid] = b
			}
			var lookupFileIDs []string
			for fid := range desiredBooksByFile {
				if _, ok := existingByFile[fid]; !ok {
					lookupFileIDs = append(lookupFileIDs, fid)
				}
			}
			for _, chunk := range chunkStrings(lookupFileIDs, sqlInChunkSize) {
				args := make([]any, 0, 1+len(chunk))
				args = append(args, libraryID)
				for _, fid := range chunk {
					args = append(args, fid)
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,series_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,content_updated_at,sort_created_at,sort_modified_at
FROM books
WHERE library_id=? AND file_id IN (?...)`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var b scopedExistingBook
						if err := rows.Scan(&b.ID, &b.ShortID, &b.SeriesID, &b.FileID, &b.ParentCID, &b.Name, &b.Size,
							&b.RawSize, &b.NeedSizeCalibration, &b.ResourceKey,
							&b.PickCode, &b.SHA1, &b.FileCreatedAt, &b.FileModifiedAt, &b.NumberSort,
							&b.CreatedAt, &b.ContentUpdatedAt, &b.SortCreatedAt, &b.SortModifiedAt); err != nil {
							return err
						}
						existingByFile[b.FileID] = b
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			// 3. Load existing series in scope strictly by natural key (library_id, cid) and by existing book series_ids.
			lookupCIDSet := make(map[string]struct{}, len(desiredSeriesByCID)+len(targetParentCIDs))
			for cid := range desiredSeriesByCID {
				lookupCIDSet[cid] = struct{}{}
			}
			for _, pcid := range targetParentCIDs {
				lookupCIDSet[pcid] = struct{}{}
			}
			lookupCIDs := mapKeysSorted(lookupCIDSet)

			existingSeries := make(map[string]scopedExistingSeries, len(lookupCIDs)+len(existingByFile))
			existingSeriesByCID := make(map[string]scopedExistingSeries, len(lookupCIDs))
			for _, chunk := range chunkStrings(lookupCIDs, sqlInChunkSize) {
				args := make([]any, 0, 1+len(chunk))
				args = append(args, libraryID)
				for _, cid := range chunk {
					args = append(args, cid)
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,cid,name,relative_path,one_shot,file_modified_at,
 ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at
FROM series WHERE library_id=? AND cid IN (?...)`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var es scopedExistingSeries
						if err := rows.Scan(&es.ID, &es.ShortID, &es.CID, &es.Name, &es.RelativePath, &es.OneShot, &es.FileModifiedAt,
							&es.IngestBatchAt, &es.LatestBookContentUpdatedAt, &es.SortCreatedAt, &es.SortModifiedAt, &es.CreatedAt); err != nil {
							return err
						}
						existingSeries[es.ID] = es
						existingSeriesByCID[es.CID] = es
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			seriesIDSet := make(map[string]struct{}, len(existingByFile))
			for _, b := range existingByFile {
				if _, already := existingSeries[b.SeriesID]; !already {
					seriesIDSet[b.SeriesID] = struct{}{}
				}
			}
			lookupSeriesIDs := mapKeysSorted(seriesIDSet)
			for _, chunk := range chunkStrings(lookupSeriesIDs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, sid := range chunk {
					args[i] = sid
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id,short_id,cid,name,relative_path,one_shot,file_modified_at,
 ingest_batch_at,latest_book_content_updated_at,sort_created_at,sort_modified_at,created_at
FROM series WHERE id IN (?...)`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var es scopedExistingSeries
						if err := rows.Scan(&es.ID, &es.ShortID, &es.CID, &es.Name, &es.RelativePath, &es.OneShot, &es.FileModifiedAt,
							&es.IngestBatchAt, &es.LatestBookContentUpdatedAt, &es.SortCreatedAt, &es.SortModifiedAt, &es.CreatedAt); err != nil {
							return err
						}
						existingSeries[es.ID] = es
						existingSeriesByCID[es.CID] = es
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}
			for _, es := range existingSeries {
				if strings.TrimSpace(es.RelativePath) != "" {
					unionKeysSet[NormalizeUnionSeriesPath(es.RelativePath)] = struct{}{}
				}
			}

			// Anchor desired series & books to existing (ID, ShortID) by natural key (cid / file_id),
			// minting fresh 13-char TSIDs only for genuinely new entities.
			desiredSeries := make(map[string]scopedDesiredSeries, len(desiredSeriesByCID))
			desiredCIDKeys := make([]string, 0, len(desiredSeriesByCID))
			for cid := range desiredSeriesByCID {
				desiredCIDKeys = append(desiredCIDKeys, cid)
			}
			slices.Sort(desiredCIDKeys)
			for _, cid := range desiredCIDKeys {
				ds := desiredSeriesByCID[cid]
				if es, ok := existingSeriesByCID[cid]; ok {
					ds.ID = es.ID
					ds.ShortID = es.ShortID
				} else {
					tsid := id.NewTSID()
					ds.ID = tsid
					ds.ShortID = tsid
				}
				desiredSeries[ds.ID] = *ds
			}
			desiredFileKeys := make([]string, 0, len(desiredBooksByFile))
			for fid := range desiredBooksByFile {
				desiredFileKeys = append(desiredFileKeys, fid)
			}
			slices.Sort(desiredFileKeys)
			for _, fid := range desiredFileKeys {
				db := desiredBooksByFile[fid]
				db.SeriesID = desiredSeriesByCID[db.SeriesCID].ID
				if eb, ok := existingByFile[fid]; ok {
					db.ID = eb.ID
					db.ShortID = eb.ShortID
				} else {
					tsid := id.NewTSID()
					db.ID = tsid
					db.ShortID = tsid
				}
			}

			// 4. Compute exact diff in memory.
			var (
				seriesToInsert  []scopedDesiredSeries
				seriesToUpdate  []scopedDesiredSeries
				booksToInsert   []scopedDesiredBook
				booksToUpdate   []scopedDesiredBook
				booksToDelete   []scopedExistingBook
				reassignedBooks []scopedReassignedBook
			)
			affectedSeriesSet := make(map[string]struct{})
			touchedOldSeries := make(map[string]struct{})
			candidateEmptySeries := make(map[string]struct{})

			for sid, ds := range desiredSeries {
				es, ok := existingSeries[sid]
				if !ok {
					seriesToInsert = append(seriesToInsert, ds)
					affectedSeriesSet[sid] = struct{}{}
					continue
				}
				if es.Name != ds.Name || es.RelativePath != ds.RelativePath || es.OneShot != ds.OneShot ||
					nullStrVal(es.FileModifiedAt) != ds.FileModifiedAt {
					seriesToUpdate = append(seriesToUpdate, ds)
					affectedSeriesSet[sid] = struct{}{}
				}
			}

			for _, fid := range desiredFileKeys {
				db := desiredBooksByFile[fid]
				eb, ok := existingByFile[fid]
				if !ok {
					db.ContentUpdatedAt = now
					db.SortCreatedAt = BuildBookSortCreatedAt(now, db.FileCreatedAt, db.FileModifiedAt, batchTime)
					db.SortModifiedAt = BuildBookSortModifiedAt(now, db.FileModifiedAt, batchTime)
					booksToInsert = append(booksToInsert, *db)
					affectedSeriesSet[db.SeriesID] = struct{}{}
					continue
				}
				if eb.SeriesID != db.SeriesID {
					reassignedBooks = append(reassignedBooks, scopedReassignedBook{
						BookID:       eb.ID,
						OldSeriesID:  eb.SeriesID,
						NewSeriesID:  db.SeriesID,
						NewParentCID: db.ParentCID,
					})
					touchedOldSeries[eb.SeriesID] = struct{}{}
					candidateEmptySeries[eb.SeriesID] = struct{}{}
					affectedSeriesSet[db.SeriesID] = struct{}{}
				}
				sha1Changed := db.SHA1 != eb.SHA1 && !(eb.SHA1 == "" && db.SHA1 != "")
				modChanged := db.FileModifiedAt != SanitizeFileTimeString(nullStrVal(eb.FileModifiedAt), batchTime)
				if !modChanged && !sha1Changed && db.Size == 0 && db.NeedSizeCalibration && eb.Size > 0 && eb.RawSize > 32 && !eb.NeedSizeCalibration {
					db.Size = eb.Size
					db.RawSize = eb.RawSize
					db.NeedSizeCalibration = false
				}
				if db.ResourceKey == "" && eb.ResourceKey != "" {
					db.ResourceKey = eb.ResourceKey
				}
				sizeChanged := db.Size != eb.Size && !(db.Size == 0 && eb.Size > 0)
				existingCreated := NormalizeStoredBatchMillis(eb.CreatedAt, batchTime)
				existingContent := NormalizeStoredBatchMillis(firstNonEmpty(eb.ContentUpdatedAt, eb.CreatedAt), batchTime)
				if sizeChanged || sha1Changed || modChanged {
					db.ContentUpdatedAt = now
				} else {
					db.ContentUpdatedAt = existingContent
				}
				db.SortCreatedAt = BuildBookSortCreatedAt(existingCreated, db.FileCreatedAt, db.FileModifiedAt, batchTime)
				db.SortModifiedAt = BuildBookSortModifiedAt(db.ContentUpdatedAt, db.FileModifiedAt, batchTime)
				if eb.SeriesID != db.SeriesID || eb.ParentCID != db.ParentCID || eb.Name != db.Name ||
					eb.Size != db.Size || eb.RawSize != db.RawSize || eb.NeedSizeCalibration != db.NeedSizeCalibration ||
					eb.ResourceKey != db.ResourceKey || eb.PickCode != db.PickCode || eb.SHA1 != db.SHA1 ||
					nullStrVal(eb.FileCreatedAt) != db.FileCreatedAt ||
					nullStrVal(eb.FileModifiedAt) != db.FileModifiedAt ||
					eb.NumberSort != db.NumberSort ||
					eb.ContentUpdatedAt != db.ContentUpdatedAt ||
					eb.SortCreatedAt != db.SortCreatedAt ||
					eb.SortModifiedAt != db.SortModifiedAt {
					booksToUpdate = append(booksToUpdate, *db)
					affectedSeriesSet[db.SeriesID] = struct{}{}
				}
			}

			for fid, eb := range existingTargetBooks {
				if _, keep := desiredBooksByFile[fid]; !keep {
					booksToDelete = append(booksToDelete, eb)
					candidateEmptySeries[eb.SeriesID] = struct{}{}
					if _, survives := desiredSeries[eb.SeriesID]; survives {
						affectedSeriesSet[eb.SeriesID] = struct{}{}
					}
				}
			}
			for sid := range existingSeries {
				if _, keep := desiredSeries[sid]; !keep {
					candidateEmptySeries[sid] = struct{}{}
				}
			}

			// Fast no-op check: if no series/book inserts, updates, deletes, or orphan empty series exist,
			// exit without touching shelf_revision or writing anything.
			hasEmptyOrphanSeries := false
			if len(seriesToInsert) == 0 && len(seriesToUpdate) == 0 && len(booksToInsert) == 0 &&
				len(booksToUpdate) == 0 && len(booksToDelete) == 0 && len(candidateEmptySeries) > 0 {
				candIDs := mapKeysSorted(candidateEmptySeries)
				for _, chunk := range chunkStrings(candIDs, sqlInChunkSize) {
					args := make([]any, len(chunk))
					for i, sid := range chunk {
						args[i] = sid
					}
					var found int
					if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM series s
  WHERE s.id IN `+Placeholders(len(chunk))+`
    AND NOT EXISTS (SELECT 1 FROM books b WHERE b.series_id=s.id)
)`, args...).Scan(&found); err != nil {
						return err
					}
					if found != 0 {
						hasEmptyOrphanSeries = true
						break
					}
				}
			}
			if len(seriesToInsert) == 0 && len(seriesToUpdate) == 0 && len(booksToInsert) == 0 &&
				len(booksToUpdate) == 0 && len(booksToDelete) == 0 && !hasEmptyOrphanSeries {
				return nil
			}

			// 5. Enter bulk_mode and apply minimal mutations.
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
				return err
			}

			slices.SortFunc(seriesToInsert, func(a, b scopedDesiredSeries) int { return strings.Compare(a.ID, b.ID) })
			slices.SortFunc(seriesToUpdate, func(a, b scopedDesiredSeries) int { return strings.Compare(a.ID, b.ID) })
			for _, ds := range seriesToInsert {
				if _, err := tx.ExecContext(ctx, `
INSERT INTO series(
 id,short_id,library_id,cid,name,relative_path,one_shot,file_modified_at,
 ingest_batch_at,latest_book_content_updated_at,created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					ds.ID, ds.ShortID, libraryID, ds.CID, ds.Name, ds.RelativePath, ds.OneShot, nullableString(ds.FileModifiedAt),
					now, now, now, now, seenScanID); err != nil {
					return err
				}
			}
			for _, ds := range seriesToUpdate {
				if _, err := tx.ExecContext(ctx, `
UPDATE series SET name=?,relative_path=?,one_shot=?,file_modified_at=?,updated_at=?,seen_scan_id=?
WHERE id=?`,
					ds.Name, ds.RelativePath, ds.OneShot, nullableString(ds.FileModifiedAt), now, seenScanID, ds.ID); err != nil {
					return err
				}
			}

			// 6. Preserve reassigned book state & unambiguous series successors before updating books.
			if len(reassignedBooks) > 0 {
				if err := preserveScopedReassignedState(ctx, tx, reassignedBooks, booksToDelete, desiredSeries); err != nil {
					return err
				}
			}

			slices.SortFunc(booksToInsert, func(a, b scopedDesiredBook) int { return strings.Compare(a.ID, b.ID) })
			slices.SortFunc(booksToUpdate, func(a, b scopedDesiredBook) int { return strings.Compare(a.ID, b.ID) })
			for _, db := range booksToInsert {
				if _, err := tx.ExecContext(ctx, `
INSERT INTO books(
 id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,
 content_updated_at,sort_created_at,sort_modified_at,
 created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					db.ID, db.ShortID, db.SeriesID, libraryID, db.FileID, db.ParentCID, db.Name, db.Size, db.RawSize, db.NeedSizeCalibration, db.ResourceKey, db.PickCode, db.SHA1,
					nullableString(db.FileCreatedAt), nullableString(db.FileModifiedAt), db.NumberSort,
					db.ContentUpdatedAt, db.SortCreatedAt, db.SortModifiedAt,
					now, now, seenScanID); err != nil {
					return err
				}
			}
			for _, db := range booksToUpdate {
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
			}

			// 7. Collect imported cover refs and delete removed books.
			deleteBookIDs := make([]string, 0, len(booksToDelete))
			for _, b := range booksToDelete {
				deleteBookIDs = append(deleteBookIDs, b.ID)
			}
			slices.Sort(deleteBookIDs)
			if len(deleteBookIDs) > 0 {
				if cleanup != nil {
					for _, chunk := range chunkStrings(deleteBookIDs, sqlInChunkSize) {
						args := make([]any, len(chunk))
						for i, bid := range chunk {
							args[i] = bid
						}
						refs, err := queryImportedCoverRefs(ctx, tx, `
SELECT DISTINCT cover_ref FROM book_cover_candidates
WHERE cover_kind='imported_file' AND book_id IN `+Placeholders(len(chunk)), args...)
						if err != nil {
							return err
						}
						coverRefs = append(coverRefs, refs...)
					}
				}
				retainedBookRefs, err := retainDeletedBooksTx(ctx, tx, libraryID, libName, deleteBookIDs)
				if err != nil {
					return err
				}
				coverRefs = filterExcludedCoverRefs(coverRefs, retainedBookRefs)
				if err := deleteBooksWithFavoriteDetachTx(ctx, tx, deleteBookIDs); err != nil {
					return err
				}
			}

			// Ensure every touched old series (e.g. a book moved out of a directory outside targetParentCIDs)
			// has its relative_path recorded in unionKeysSet before empty series deletion so parent unions
			// never retain zombie books or series on scoped refresh.
			var missingOldSeriesIDs []string
			for sid := range touchedOldSeries {
				if es, ok := existingSeries[sid]; ok {
					if strings.TrimSpace(es.RelativePath) != "" {
						unionKeysSet[NormalizeUnionSeriesPath(es.RelativePath)] = struct{}{}
					}
					continue
				}
				missingOldSeriesIDs = append(missingOldSeriesIDs, sid)
			}
			if len(missingOldSeriesIDs) > 0 {
				slices.Sort(missingOldSeriesIDs)
				for _, chunk := range chunkStrings(missingOldSeriesIDs, sqlInChunkSize) {
					args := make([]any, len(chunk))
					for i, sid := range chunk {
						args[i] = sid
					}
					if err := func() error {
						rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT relative_path FROM series WHERE id IN (?...)`, len(chunk)), args...)
						if err != nil {
							return err
						}
						defer rows.Close()
						for rows.Next() {
							var relPath string
							if err := rows.Scan(&relPath); err != nil {
								return err
							}
							if strings.TrimSpace(relPath) != "" {
								unionKeysSet[NormalizeUnionSeriesPath(relPath)] = struct{}{}
							}
						}
						return rows.Err()
					}(); err != nil {
						return err
					}
				}
			}

			// 8. Delete empty series in candidateEmptySeries (after collecting imported cover refs).
			var seriesToDelete []string
			if len(candidateEmptySeries) > 0 {
				candIDs := mapKeysSorted(candidateEmptySeries)
				for _, chunk := range chunkStrings(candIDs, sqlInChunkSize) {
					args := make([]any, len(chunk))
					for i, sid := range chunk {
						args[i] = sid
					}
					if err := func() error {
						rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id FROM series s
WHERE s.id IN (?...)
  AND NOT EXISTS (SELECT 1 FROM books b WHERE b.series_id=s.id)`, len(chunk)), args...)
						if err != nil {
							return err
						}
						defer rows.Close()
						for rows.Next() {
							var sid string
							if err := rows.Scan(&sid); err != nil {
								return err
							}
							seriesToDelete = append(seriesToDelete, sid)
						}
						return rows.Err()
					}(); err != nil {
						return err
					}
				}
			}
			slices.Sort(seriesToDelete)
			if len(seriesToDelete) > 0 {
				if cleanup != nil {
					for _, chunk := range chunkStrings(seriesToDelete, sqlInChunkSize) {
						args := make([]any, len(chunk))
						for i, sid := range chunk {
							args[i] = sid
						}
						refs, err := queryImportedCoverRefs(ctx, tx, `
SELECT DISTINCT cover_ref FROM series_cover_candidates
WHERE cover_kind='imported_file' AND series_id IN `+Placeholders(len(chunk)), args...)
						if err != nil {
							return err
						}
						coverRefs = append(coverRefs, refs...)
					}
				}
				retainedSeriesRefs, err := retainDeletedSeriesTx(ctx, tx, libraryID, libName, seriesToDelete)
				if err != nil {
					return err
				}
				coverRefs = filterExcludedCoverRefs(coverRefs, retainedSeriesRefs)
				if err := execChunkedDelete(ctx, tx, `DELETE FROM series WHERE id IN `, seriesToDelete); err != nil {
					return err
				}
			}

			// 9. Recompute the 5 inline rollup columns on ALL surviving touched series
			// (including old series whose books were moved out and surviving series in target dirs).
			deletedSeriesSet := make(map[string]struct{}, len(seriesToDelete))
			for _, sid := range seriesToDelete {
				deletedSeriesSet[sid] = struct{}{}
			}
			rollupSeriesSet := make(map[string]struct{}, len(desiredSeries)+len(touchedOldSeries)+len(candidateEmptySeries))
			for sid := range desiredSeries {
				rollupSeriesSet[sid] = struct{}{}
			}
			for sid := range touchedOldSeries {
				if _, gone := deletedSeriesSet[sid]; !gone {
					rollupSeriesSet[sid] = struct{}{}
				}
			}
			for sid := range candidateEmptySeries {
				if _, gone := deletedSeriesSet[sid]; !gone {
					rollupSeriesSet[sid] = struct{}{}
				}
			}
			rollupUpdated := false
			rollupIDs := mapKeysSorted(rollupSeriesSet)
			effIngest := `CASE WHEN s.ingest_batch_at<>'' THEN s.ingest_batch_at WHEN s.created_at<>'' THEN ` + sqlNormTS("s.created_at") + ` ELSE :batch END`
			effLatestContent := `COALESCE(NULLIF(r.latest_content,''), ` + effIngest + `)`
			nextSortMod := `(` + effLatestContent + `) || '|' || COALESCE(r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effLatestContent + `)`
			nextSortCre := `(` + effIngest + `) || '|' || COALESCE(r.created, r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effIngest + `)`
			for _, chunk := range chunkStrings(rollupIDs, sqlInChunkSize) {
				args := make([]any, 0, len(chunk)+1)
				for _, sid := range chunk {
					args = append(args, sid)
				}
				args = append(args, sql.Named("batch", now))
				//nolint:gosec // G202: rollup timestamp/sort expressions are static SQL fragments; series IDs and batch are bound
				res, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
WITH rollups AS (
  SELECT series_id,
         count(*) AS n,
         MAX(`+sqlCleanFileTS("file_modified_at")+`) AS modified,
         MAX(`+sqlCleanFileTS("file_created_at")+`) AS created,
         MAX(`+sqlNormTS("COALESCE(NULLIF(content_updated_at,''), created_at)")+`) AS latest_content
  FROM books WHERE series_id IN (?...) GROUP BY series_id
)
UPDATE series AS s
SET books_count=r.n,
    latest_book_modified_at=r.modified,
    latest_book_created_at=r.created,
    ingest_batch_at=`+effIngest+`,
    latest_book_content_updated_at=`+effLatestContent+`,
    sort_modified_at=`+nextSortMod+`,
    sort_created_at=`+nextSortCre+`
FROM rollups r
WHERE s.id=r.series_id AND (
  (s.books_count,s.latest_book_modified_at,s.latest_book_created_at,
   s.ingest_batch_at,s.latest_book_content_updated_at,s.sort_modified_at,s.sort_created_at)
  IS NOT (r.n,r.modified,r.created,`+effIngest+`,`+effLatestContent+`,`+nextSortMod+`,`+nextSortCre+`)
)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					rollupUpdated = true
				}
			}

			mutated := len(seriesToInsert) > 0 || len(seriesToUpdate) > 0 || len(seriesToDelete) > 0 ||
				len(booksToInsert) > 0 || len(booksToUpdate) > 0 || len(booksToDelete) > 0 || rollupUpdated
			reassigned := len(reassignedBooks) > 0

			if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+?,progress=progress+? WHERE id=1`,
				boolInt(mutated), boolInt(reassigned)); err != nil {
				return err
			}

			result = ScopedRefreshResult{
				Changed:       mutated,
				SeriesAdded:   len(seriesToInsert),
				SeriesUpdated: len(seriesToUpdate),
				SeriesRemoved: len(seriesToDelete),
				BooksAdded:    len(booksToInsert),
				BooksUpdated:  len(booksToUpdate),
				BooksRemoved:  len(booksToDelete),
				BooksMoved:    len(reassignedBooks),
			}
			for sid := range deletedSeriesSet {
				delete(affectedSeriesSet, sid)
			}
			if len(affectedSeriesSet) > 0 {
				result.AffectedSeriesIDs = mapKeysSorted(affectedSeriesSet)
			}
			if mutated && len(unionKeysSet) > 0 {
				result.AffectedUnionKeys = mapKeysSorted(unionKeysSet)
			}
			return nil
		})
	})
	if err != nil {
		return ScopedRefreshResult{}, err
	}
	if result.Changed {
		s.reassociatePageFavoritesBestEffort(ctx)
		s.invalidateArchiveIndexStats()
		s.wakeSearchFTSWorker()
	}
	if len(coverRefs) > 0 && cleanup != nil {
		cleanup(ctx, coverRefs)
	}
	return result, nil
}

func preserveScopedReassignedState(
	ctx context.Context,
	tx *sql.Tx,
	reassigned []scopedReassignedBook,
	booksToDelete []scopedExistingBook,
	desiredSeries map[string]scopedDesiredSeries,
) error {
	if err := createReassignedBooksTable(ctx, tx); err != nil {
		return err
	}
	for _, move := range reassigned {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO scan_reassigned_books(book_id,old_series_id,new_series_id,new_parent_cid)
VALUES(?,?,?,?)`, move.BookID, move.OldSeriesID, move.NewSeriesID, move.NewParentCID); err != nil {
			return err
		}
	}

	// Detect unambiguous series successors:
	// 1. oldSeries is not in desiredSeries
	// 2. all moved books from oldSeries go to the same newSeries
	// 3. oldSeries has no remaining books outside (reassigned U booksToDelete)
	// 4. newSeries has no surviving existing books from any series other than oldSeries
	removedOrMoved := make(map[string]struct{}, len(reassigned)+len(booksToDelete))
	targetsByOld := make(map[string]map[string]struct{})
	sourcesByNew := make(map[string]map[string]struct{})
	for _, m := range reassigned {
		removedOrMoved[m.BookID] = struct{}{}
		if targetsByOld[m.OldSeriesID] == nil {
			targetsByOld[m.OldSeriesID] = make(map[string]struct{})
		}
		targetsByOld[m.OldSeriesID][m.NewSeriesID] = struct{}{}
		if sourcesByNew[m.NewSeriesID] == nil {
			sourcesByNew[m.NewSeriesID] = make(map[string]struct{})
		}
		sourcesByNew[m.NewSeriesID][m.OldSeriesID] = struct{}{}
	}
	for _, b := range booksToDelete {
		removedOrMoved[b.ID] = struct{}{}
	}

	type successorPair struct{ oldID, newID string }
	var successors []successorPair
	for oldID, newSet := range targetsByOld {
		if len(newSet) != 1 {
			continue
		}
		if _, stillDesired := desiredSeries[oldID]; stillDesired {
			continue
		}
		var newID string
		for idVal := range newSet {
			newID = idVal
		}
		if len(sourcesByNew[newID]) != 1 {
			continue
		}
		// Ensure oldSeries has zero remaining books after moves and deletes.
		oldHasRemaining, err := seriesHasOtherBooksTx(ctx, tx, oldID, removedOrMoved)
		if err != nil {
			return err
		}
		if oldHasRemaining {
			continue
		}
		// Ensure newSeries has zero pre-existing surviving books of its own.
		newHasOwnBooks, err := seriesHasOtherBooksTx(ctx, tx, newID, removedOrMoved)
		if err != nil {
			return err
		}
		if newHasOwnBooks {
			continue
		}
		successors = append(successors, successorPair{oldID: oldID, newID: newID})
	}

	if len(successors) > 0 {
		if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE scan_series_successors(old_id TEXT PRIMARY KEY,new_id TEXT NOT NULL) WITHOUT ROWID`); err != nil {
			return err
		}
		for _, pair := range successors {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO scan_series_successors(old_id,new_id) VALUES(?,?)`, pair.oldID, pair.newID); err != nil {
				return err
			}
		}
		if err := copySeriesState(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE temp.scan_series_successors`); err != nil {
			return err
		}
	}

	if err := moveReassignedBookState(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DROP TABLE temp.scan_reassigned_books`)
	return err
}

func seriesHasOtherBooksTx(ctx context.Context, tx *sql.Tx, seriesID string, excludedBookIDs map[string]struct{}) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM books WHERE series_id=?`, seriesID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var bid string
		if err := rows.Scan(&bid); err != nil {
			return false, err
		}
		if _, skip := excludedBookIDs[bid]; !skip {
			return true, nil
		}
	}
	return false, rows.Err()
}

func mapKeysSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
