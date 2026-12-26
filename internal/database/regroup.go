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
)

var (
	ErrLibraryScanActive  = errors.New("cancel the active or queued scan before changing the One-Shot rule")
	ErrUnionMemberOneShot = errors.New("联合子库的 One-shot 规则由所属联合库统一管理")
)

type RegroupResult struct {
	Regrouped   bool
	MovedBooks  int
	NeedsRescan bool
}

// matchesOneshotsDirectory follows the scanner's case-insensitive path segment rule.
func matchesOneshotsDirectory(relDir, configuredDir string) bool {
	configuredDir = strings.TrimSpace(configuredDir)
	if configuredDir == "" {
		return false
	}
	relDir = strings.ReplaceAll(relDir, "\\", "/")
	for _, segment := range strings.Split(relDir, "/") {
		if strings.EqualFold(segment, configuredDir) {
			return true
		}
	}
	return false
}

// UpdatePhysicalLibrary saves the administrator's edits in a short transaction and
// refreshes any owning union library outside the config write lock when needed.
func (s *Store) UpdatePhysicalLibrary(ctx context.Context, libraryID string, name *string, enabled, oneShot *bool, oneshotsDirectory *string) (Library, RegroupResult, error) {
	return s.UpdatePhysicalLibraryWithCoverPolicy(ctx, libraryID, name, enabled, oneShot, oneshotsDirectory, nil)
}

// UpdatePhysicalLibraryWithCoverPolicy saves physical library edits (including optional coverPolicy)
// in a short transaction and refreshes any owning union library outside the config write lock when needed.
func (s *Store) UpdatePhysicalLibraryWithCoverPolicy(ctx context.Context, libraryID string, name *string, enabled, oneShot *bool, oneshotsDirectory, coverPolicy *string) (Library, RegroupResult, error) {
	var (
		libID     string
		result    RegroupResult
		needDrain bool
	)
	if err := func() error {
		s.unionMu.Lock()
		defer s.unionMu.Unlock()
		mtx, err := s.beginTx(ctx)
		if err != nil {
			return err
		}
		defer mtx.Rollback()
		tx := mtx.tx
		lib, err := s.libraryBasic(ctx, tx, libraryID)
		if err != nil {
			return err
		}
		if lib.IsUnion() {
			return ErrInvalidUnionMembers
		}
		if name != nil {
			lib.Name = strings.TrimSpace(*name)
			if lib.Name == "" {
				return ErrEmptyName
			}
		}
		visibilityChanged := enabled != nil && lib.Enabled != *enabled
		if enabled != nil {
			lib.Enabled = *enabled
		}
		if coverPolicy != nil {
			if !IsValidLibraryCoverPolicy(*coverPolicy) {
				return ErrInvalidCoverPolicy
			}
			lib.CoverPolicy = NormalizeLibraryCoverPolicy(*coverPolicy)
		}
		changed := updateOneShotRule(&lib, oneShot, oneshotsDirectory)
		if changed {
			if lib.IsRemoteMount() {
				return ErrRemoteMountRegroupUnsupported
			}
			if !lib.Caps().SupportsDirectoryRegroup {
				return ErrRemoteMountRegroupUnsupported
			}
			if lib.UnionParentID != "" {
				return ErrUnionMemberOneShot
			}
			if err := checkRegroupScans(ctx, tx, []string{lib.ID}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE libraries SET name=?,enabled=?,one_shot=?,oneshots_directory=?,cover_policy=?,updated_at=? WHERE id=?`,
			lib.Name, lib.Enabled, lib.OneShot, lib.OneshotsDirectory, lib.CoverPolicy, nowText(), lib.ID); err != nil {
			return err
		}
		if changed {
			result, err = regroupLibraryOneShotTx(ctx, tx, lib)
			if err != nil {
				return err
			}
		}
		if err := mtx.Commit(); err != nil {
			return err
		}
		if visibilityChanged && lib.UnionParentID != "" {
			if _, err := s.refreshUnionLibrary(ctx, lib.UnionParentID, nil); err != nil {
				return err
			}
			needDrain = true
		}
		if result.Regrouped {
			s.invalidateArchiveIndexStats()
			needDrain = true
		}
		libID = lib.ID
		return nil
	}(); err != nil {
		return Library{}, RegroupResult{}, err
	}
	if needDrain {
		// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.wakeSearchFTSWorker()
		}
	}
	lib, err := s.Library(ctx, libID)
	return lib, result, err
}

func updateOneShotRule(lib *Library, oneShot *bool, directory *string) bool {
	oldMode, oldDir := lib.OneShot, lib.OneshotsDirectory
	if oneShot != nil {
		lib.OneShot = *oneShot
	}
	if directory != nil {
		lib.OneshotsDirectory = strings.TrimSpace(*directory)
	}
	return lib.OneShot != oldMode || lib.OneshotsDirectory != oldDir
}

func checkRegroupScans(ctx context.Context, tx *sql.Tx, libraryIDs []string) error {
	for _, chunk := range chunkStrings(libraryIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM scan_runs WHERE status IN ('queued','running') AND library_id IN `+
			Placeholders(len(args))+`)`, args...).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrLibraryScanActive
		}
	}
	return nil
}

func regroupMissingParents(ctx context.Context, tx *sql.Tx, libraryIDs []string) (bool, error) {
	for _, chunk := range chunkStrings(libraryIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		var missing bool
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM books WHERE parent_cid='' AND library_id IN `+
			Placeholders(len(args))+`)`, args...).Scan(&missing); err != nil || missing {
			return missing, err
		}
	}
	return false, nil
}

// RegroupLibraryOneShot recomputes series membership from the stored physical catalog.
func (s *Store) RegroupLibraryOneShot(ctx context.Context, libraryID string) (RegroupResult, error) {
	result, err := func() (RegroupResult, error) {
		s.unionMu.Lock()
		defer s.unionMu.Unlock()
		mtx, err := s.beginTx(ctx)
		if err != nil {
			return RegroupResult{}, err
		}
		defer mtx.Rollback()
		tx := mtx.tx
		lib, err := s.libraryBasic(ctx, tx, libraryID)
		if err != nil {
			return RegroupResult{}, err
		}
		if lib.IsUnion() {
			return RegroupResult{}, ErrInvalidUnionMembers
		}
		if !lib.Caps().SupportsDirectoryRegroup {
			return RegroupResult{}, ErrRemoteMountRegroupUnsupported
		}
		if err := checkRegroupScans(ctx, tx, []string{lib.ID}); err != nil {
			return RegroupResult{}, err
		}
		result, err := regroupLibraryOneShotTx(ctx, tx, lib)
		if err != nil {
			return RegroupResult{}, err
		}
		if err := mtx.Commit(); err != nil {
			return RegroupResult{}, err
		}
		if result.Regrouped {
			s.invalidateArchiveIndexStats()
		}
		return result, nil
	}()
	if err != nil {
		return RegroupResult{}, err
	}
	if result.Regrouped {
		// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.wakeSearchFTSWorker()
		}
	}
	return result, nil
}

type regroupBook struct {
	id, fileID, name string
}

type existingRegroupSeries struct {
	id            string
	shortID       string
	ingestBatchAt string
}

type regroupSeries struct {
	id, shortID, cid, name, relativePath string
	oneShot                              bool
	modified                             sql.NullString
	existingIngest                       string
	minBookBatch                         string
	books                                []regroupBook
}

func regroupLibraryOneShotTx(ctx context.Context, tx *sql.Tx, lib Library) (RegroupResult, error) {
	batchTime := time.Now().UTC()
	batchStr := FormatBatchMillis(batchTime)

	// Load existing series keyed by natural key (library_id, cid) so surviving/re-created
	// groups reuse their existing (ID, ShortID) instead of re-deriving legacy hash IDs.
	existingByCID := make(map[string]existingRegroupSeries)
	sRows, err := tx.QueryContext(ctx, `SELECT id,short_id,cid,ingest_batch_at FROM series WHERE library_id=?`, lib.ID)
	if err != nil {
		return RegroupResult{}, err
	}
	defer sRows.Close()
	for sRows.Next() {
		var es existingRegroupSeries
		var cid string
		if err := sRows.Scan(&es.id, &es.shortID, &cid, &es.ingestBatchAt); err != nil {
			return RegroupResult{}, err
		}
		existingByCID[cid] = es
	}
	if err := sRows.Err(); err != nil {
		return RegroupResult{}, err
	}
	_ = sRows.Close()

	rows, err := tx.QueryContext(ctx, `
SELECT b.id,b.file_id,b.parent_cid,b.name,b.file_modified_at,b.content_updated_at,b.created_at,s.relative_path,s.one_shot
FROM books b JOIN series s ON s.id=b.series_id WHERE b.library_id=?`, lib.ID)
	if err != nil {
		return RegroupResult{}, err
	}
	defer rows.Close()

	groups := make(map[string]*regroupSeries)
	for rows.Next() {
		var book regroupBook
		var parentCID, dirPath, bookContentUpd, bookCreatedAt string
		var wasOneShot bool
		var modified sql.NullString
		if err := rows.Scan(&book.id, &book.fileID, &parentCID, &book.name, &modified, &bookContentUpd, &bookCreatedAt, &dirPath, &wasOneShot); err != nil {
			return RegroupResult{}, err
		}
		if parentCID == "" {
			return RegroupResult{NeedsRescan: true}, nil
		}
		if wasOneShot {
			// The scanner joins the raw filename with a slash. A literal
			// backslash in the filename is not part of the directory.
			if parent, ok := strings.CutSuffix(dirPath, "/"+book.name); ok {
				dirPath = parent
			} else {
				dirPath = path.Dir(dirPath)
			}
			if dirPath == "." || dirPath == "" {
				dirPath = lib.Name
			}
		}
		_, relDir, _ := strings.Cut(dirPath, "/")
		oneShot := lib.OneShot || matchesOneshotsDirectory(relDir, lib.OneshotsDirectory)
		groupCID := parentCID
		if oneShot {
			groupCID = id.OneShotCID(book.fileID)
		}
		cleanMod := nullableString(SanitizeFileTimeString(nullStrVal(modified), batchTime))
		group := groups[groupCID]
		if group == nil {
			group = &regroupSeries{
				cid:          groupCID,
				name:         path.Base(dirPath),
				relativePath: dirPath,
				oneShot:      oneShot,
				modified:     cleanMod,
			}
			if oneShot {
				group.name = StripArchiveExt(book.name)
				group.relativePath = path.Join(dirPath, book.name)
			}
			groups[groupCID] = group
		}
		if !oneShot && dirPath < group.relativePath {
			group.relativePath, group.name = dirPath, path.Base(dirPath)
		}
		if cleanMod.Valid && (!group.modified.Valid || cleanMod.String > group.modified.String) {
			group.modified = cleanMod
		}
		bookBatch := NormalizeStoredBatchMillis(firstNonEmpty(bookContentUpd, bookCreatedAt), batchTime)
		if bookBatch != "" && (group.minBookBatch == "" || bookBatch < group.minBookBatch) {
			group.minBookBatch = bookBatch
		}
		group.books = append(group.books, book)
	}
	if err := rows.Err(); err != nil {
		return RegroupResult{}, err
	}
	if len(groups) == 0 {
		return RegroupResult{}, nil
	}

	groupCIDs := make([]string, 0, len(groups))
	for cid := range groups {
		groupCIDs = append(groupCIDs, cid)
	}
	slices.Sort(groupCIDs)
	for _, cid := range groupCIDs {
		group := groups[cid]
		if existing, ok := existingByCID[cid]; ok {
			group.id = existing.id
			group.shortID = existing.shortID
			if group.shortID == "" {
				if id.IsCanonicalTSID(group.id) {
					group.shortID = group.id
				} else {
					group.shortID = id.NewTSID()
				}
			}
			group.existingIngest = existing.ingestBatchAt
		} else {
			tsid := id.NewTSID()
			group.id = tsid
			group.shortID = tsid
		}
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=1 WHERE id=1;
CREATE TEMP TABLE regroup_books(book_id TEXT PRIMARY KEY, series_id TEXT NOT NULL, number_sort REAL NOT NULL) WITHOUT ROWID;
CREATE INDEX temp.regroup_books_series_idx ON regroup_books(series_id);
CREATE TEMP TABLE scan_series_successors(old_id TEXT PRIMARY KEY,new_id TEXT NOT NULL) WITHOUT ROWID;`); err != nil {
		return RegroupResult{}, err
	}
	if err := stageRegroupTx(ctx, tx, lib.ID, batchStr, groupCIDs, groups); err != nil {
		return RegroupResult{}, err
	}
	if err := createReassignedBooksTable(ctx, tx); err != nil {
		return RegroupResult{}, err
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO scan_reassigned_books
SELECT b.id,b.series_id,t.series_id,b.parent_cid
FROM regroup_books t JOIN books b ON b.id=t.book_id
WHERE b.series_id<>t.series_id`)
	if err != nil {
		return RegroupResult{}, err
	}
	moved, err := result.RowsAffected()
	if err != nil {
		return RegroupResult{}, err
	}
	if moved > 0 {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO scan_series_successors
SELECT m.old_series_id,min(m.new_series_id)
FROM scan_reassigned_books m
WHERE NOT EXISTS (SELECT 1 FROM regroup_books t WHERE t.series_id=m.old_series_id)
GROUP BY m.old_series_id HAVING min(m.new_series_id)=max(m.new_series_id);
WITH ambiguous AS MATERIALIZED (
 SELECT t.series_id FROM regroup_books t JOIN books b ON b.id=t.book_id
 GROUP BY t.series_id HAVING min(b.series_id)<>max(b.series_id)
)
DELETE FROM scan_series_successors WHERE new_id IN (SELECT series_id FROM ambiguous);`); err != nil {
			return RegroupResult{}, err
		}
		if err := copySeriesState(ctx, tx); err != nil {
			return RegroupResult{}, err
		}
		if err := moveReassignedBookState(ctx, tx); err != nil {
			return RegroupResult{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE books AS b SET series_id=t.series_id,number_sort=t.number_sort,updated_at=?
FROM regroup_books t WHERE b.id=t.book_id
  AND (b.series_id,b.number_sort) IS NOT (t.series_id,t.number_sort)`, batchStr); err != nil {
		return RegroupResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM series WHERE library_id=?
  AND NOT EXISTS (SELECT 1 FROM regroup_books t WHERE t.series_id=series.id)
  AND NOT EXISTS (SELECT 1 FROM books b WHERE b.series_id=series.id)`, lib.ID); err != nil {
		return RegroupResult{}, err
	}
	effIngest := `CASE WHEN s.ingest_batch_at<>'' THEN s.ingest_batch_at ELSE COALESCE(NULLIF(r.min_batch,''), CASE WHEN s.created_at<>'' THEN ` + sqlNormTS("s.created_at") + ` ELSE :batch END) END`
	effLatestContent := `COALESCE(NULLIF(r.latest_content,''), ` + effIngest + `)`
	nextSortMod := `(` + effLatestContent + `) || '|' || COALESCE(r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effLatestContent + `)`
	nextSortCre := `(` + effIngest + `) || '|' || COALESCE(r.created, r.modified, ` + sqlCleanFileTS("s.file_modified_at") + `, ` + effIngest + `)`
	//nolint:gosec // G202: sqlCleanFileTS/sqlNormTS emit hardcoded SQL column expressions; values bound via named params
	if _, err := tx.ExecContext(ctx, `
WITH rollups AS (
 SELECT t.series_id,
        count(*) AS n,
        MAX(`+sqlCleanFileTS("b.file_modified_at")+`) AS modified,
        MAX(`+sqlCleanFileTS("b.file_created_at")+`) AS created,
        MIN(`+sqlNormTS("COALESCE(NULLIF(b.content_updated_at,''), b.created_at)")+`) AS min_batch,
        MAX(`+sqlNormTS("COALESCE(NULLIF(b.content_updated_at,''), b.created_at)")+`) AS latest_content
 FROM regroup_books t JOIN books b ON b.id=t.book_id GROUP BY t.series_id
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
		sql.Named("batch", batchStr)); err != nil {
		return RegroupResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
DROP TABLE temp.regroup_books;
DROP TABLE temp.scan_reassigned_books;
DROP TABLE temp.scan_series_successors;`); err != nil {
		return RegroupResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1,progress=progress+? WHERE id=1`, boolInt(moved > 0)); err != nil {
		return RegroupResult{}, err
	}
	return RegroupResult{Regrouped: true, MovedBooks: int(moved)}, nil
}

func stageRegroupTx(ctx context.Context, tx *sql.Tx, libraryID, now string, groupCIDs []string, groups map[string]*regroupSeries) error {
	seriesStmt, err := tx.PrepareContext(ctx, `
INSERT INTO series(
 id,short_id,library_id,cid,name,relative_path,one_shot,file_modified_at,
 ingest_batch_at,latest_book_content_updated_at,created_at,updated_at,seen_scan_id
)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'regroup')
ON CONFLICT(id) DO UPDATE SET
 short_id=CASE WHEN series.short_id<>'' THEN series.short_id ELSE excluded.short_id END,
 name=excluded.name,relative_path=excluded.relative_path,one_shot=excluded.one_shot,
 file_modified_at=CASE WHEN excluded.one_shot THEN excluded.file_modified_at ELSE series.file_modified_at END,
 updated_at=excluded.updated_at
WHERE (series.name,series.relative_path,series.one_shot) IS NOT (excluded.name,excluded.relative_path,excluded.one_shot)
 OR (excluded.one_shot AND series.file_modified_at IS NOT excluded.file_modified_at)
 OR series.short_id=''`)
	if err != nil {
		return err
	}
	defer seriesStmt.Close()
	bookStmt, err := tx.PrepareContext(ctx, `INSERT INTO regroup_books(book_id,series_id,number_sort) VALUES(?,?,?)`)
	if err != nil {
		return err
	}
	defer bookStmt.Close()
	for _, cid := range groupCIDs {
		group := groups[cid]
		ingestBatch := firstNonEmpty(group.existingIngest, group.minBookBatch, now)
		if _, err := seriesStmt.ExecContext(ctx,
			group.id, group.shortID, libraryID, group.cid, group.name, group.relativePath,
			group.oneShot, group.modified, ingestBatch, ingestBatch, now, now); err != nil {
			return err
		}
		slices.SortFunc(group.books, func(a, b regroupBook) int {
			if natsort.Less(a.name, b.name) {
				return -1
			}
			if natsort.Less(b.name, a.name) {
				return 1
			}
			return strings.Compare(a.fileID, b.fileID)
		})
		for i, book := range group.books {
			if _, err := bookStmt.ExecContext(ctx, book.id, group.id, i+1); err != nil {
				return err
			}
		}
	}
	return nil
}
