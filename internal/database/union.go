package database

// INVARIANT(§2.3, §2.4, §2.5, §2.9, §4.1, §4.2, §4.3, §4.4, §5.11)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/natsort"
)

var (
	ErrInvalidUnionMembers  = errors.New("union library requires at least one physical member library")
	ErrUnionNestedMember    = errors.New("a union library cannot include another union library")
	ErrUnionMemberOwned     = errors.New("a member library is already enrolled in another union library")
	ErrUnionOneShotMismatch = errors.New("all member libraries of a union library must have the same One-Shot mode and oneshots directory")
)

// NormalizeUnionSeriesPath strips the library's own root folder name (the first path segment
// recorded by the scanner) and normalizes separators so backups stored under differently named
// root folders match strictly by their path relative to each library root.
func NormalizeUnionSeriesPath(relPath string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return "."
	}
	cleaned = path.Clean("/" + cleaned)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "."
	}
	slash := strings.IndexByte(cleaned, '/')
	if slash < 0 {
		return "."
	}
	rest := strings.TrimPrefix(cleaned[slash+1:], "/")
	if rest == "" || rest == "." {
		return "."
	}
	return rest
}

func sameOneShotRule(a, b Library) bool {
	if a.OneShot != b.OneShot {
		return false
	}
	return a.OneShot || strings.EqualFold(strings.TrimSpace(a.OneshotsDirectory), strings.TrimSpace(b.OneshotsDirectory))
}

func loadUnionMembers(ctx context.Context, q catalogQuerier, unionID string, memberIDs []string) ([]Library, error) {
	cleanIDs := cleanStringSliceCaseSensitive(memberIDs)
	if len(cleanIDs) == 0 {
		return nil, ErrInvalidUnionMembers
	}
	members := make([]Library, 0, len(cleanIDs))
	for _, mid := range cleanIDs {
		var lib Library
		err := q.QueryRowContext(ctx, `
SELECT l.id,l.name,l.provider_type,l.one_shot,l.oneshots_directory,coalesce(ul.union_library_id,''),coalesce(up.name,'')
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN libraries up ON up.id=ul.union_library_id
WHERE l.id=?`, mid).Scan(&lib.ID, &lib.Name, &lib.ProviderType, &lib.OneShot, &lib.OneshotsDirectory, &lib.UnionParentID, &lib.UnionParentName)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: member library %s not found", ErrInvalidUnionMembers, mid)
		}
		if err != nil {
			return nil, err
		}
		if lib.EffectiveProvider() == ProviderUnion {
			return nil, ErrUnionNestedMember
		}
		if lib.UnionParentID != "" && lib.UnionParentID != unionID {
			return nil, fmt.Errorf("%w: %s (already in %s)", ErrUnionMemberOwned, lib.Name, lib.UnionParentName)
		}
		members = append(members, lib)
	}
	return members, nil
}

func validateUnionMembers(ctx context.Context, q catalogQuerier, unionID string, memberIDs []string) ([]Library, bool, string, error) {
	members, err := loadUnionMembers(ctx, q, unionID, memberIDs)
	if err != nil {
		return nil, false, "", err
	}
	for _, member := range members[1:] {
		if !sameOneShotRule(members[0], member) {
			return nil, false, "", ErrUnionOneShotMismatch
		}
	}
	return members, members[0].OneShot, strings.TrimSpace(members[0].OneshotsDirectory), nil
}

func (s *Store) CreateUnionLibrary(
	ctx context.Context,
	name string,
	enabled bool,
	memberLibraryIDs []string,
) (Library, UnionRefreshStats, error) {
	return s.CreateUnionLibraryWithCoverPolicy(ctx, name, enabled, memberLibraryIDs, "")
}

func (s *Store) CreateUnionLibraryWithCoverPolicy(
	ctx context.Context,
	name string,
	enabled bool,
	memberLibraryIDs []string,
	coverPolicy string,
) (Library, UnionRefreshStats, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Library{}, UnionRefreshStats{}, errors.New("union library name is required")
	}
	if !IsValidLibraryCoverPolicy(coverPolicy) {
		return Library{}, UnionRefreshStats{}, ErrInvalidCoverPolicy
	}
	coverPolicy = NormalizeLibraryCoverPolicy(coverPolicy)
	hexPart, err := randomHexID(8)
	if err != nil {
		return Library{}, UnionRefreshStats{}, err
	}
	locator := "union:" + hexPart
	unionID := id.NewTSID()
	now := FormatBatchMillis(time.Now().UTC())

	stats, err := func() (UnionRefreshStats, error) {
		s.unionMu.Lock()
		defer s.unionMu.Unlock()
		mtx, err := s.beginTx(ctx)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		defer mtx.Rollback()
		tx := mtx.tx
		members, oneShot, oneshotsDir, err := validateUnionMembers(ctx, tx, "", memberLibraryIDs)
		if err != nil {
			return UnionRefreshStats{}, err
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO libraries(
 id,short_id,name,provider_type,root_cid,webdav_account_id,root_path,enabled,one_shot,oneshots_directory,cover_policy,created_at,updated_at,union_book_metadata_initialized
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,1)`,
			unionID, unionID, name, ProviderUnion, locator, "", "", enabled, oneShot, oneshotsDir, coverPolicy, now, now); err != nil {
			return UnionRefreshStats{}, err
		}
		if err := replaceUnionMembers(ctx, tx, unionID, members, now); err != nil {
			return UnionRefreshStats{}, err
		}
		if err := mtx.Commit(); err != nil {
			return UnionRefreshStats{}, err
		}

		return s.refreshUnionLibrary(ctx, unionID, nil)
	}()
	if err != nil {
		return Library{}, UnionRefreshStats{}, err
	}
	// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
	if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
		s.wakeSearchFTSWorker()
	}
	lib, err := s.Library(ctx, unionID)
	return lib, stats, err
}

func (s *Store) UpdateUnionLibrary(
	ctx context.Context,
	unionID string,
	name *string,
	enabled *bool,
	memberLibraryIDs []string,
) (Library, UnionRefreshStats, error) {
	lib, stats, _, err := s.UpdateUnionLibraryWithOneShot(ctx, unionID, name, enabled, memberLibraryIDs, nil, nil)
	return lib, stats, err
}

// UpdateUnionLibraryWithOneShot saves the union configuration (and any member
// One-Shot regrouping) in a short transaction, then runs chunked union refresh
// outside the config write lock only when members or One-Shot grouping changed.
func (s *Store) UpdateUnionLibraryWithOneShot(ctx context.Context, unionID string, name *string, enabled *bool, memberIDs []string,
	oneShot *bool, directory *string) (Library, UnionRefreshStats, RegroupResult, error) {
	return s.UpdateUnionLibraryWithCoverPolicy(ctx, unionID, name, enabled, memberIDs, oneShot, directory, nil)
}

// UpdateUnionLibraryWithCoverPolicy saves union configuration (including optional coverPolicy
// and any member One-Shot regrouping) in a short transaction, then runs chunked union refresh
// outside the config write lock only when members or One-Shot grouping changed.
func (s *Store) UpdateUnionLibraryWithCoverPolicy(ctx context.Context, unionID string, name *string, enabled *bool, memberIDs []string,
	oneShot *bool, directory, coverPolicy *string) (Library, UnionRefreshStats, RegroupResult, error) {
	var (
		stats     UnionRefreshStats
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
		lib, err := s.libraryBasic(ctx, tx, unionID)
		if err != nil {
			return err
		}
		if lib.EffectiveProvider() != ProviderUnion {
			return errors.New("target library is not a union library")
		}
		if name != nil {
			lib.Name = strings.TrimSpace(*name)
			if lib.Name == "" {
				return errors.New("union library name is required")
			}
		}
		if enabled != nil {
			lib.Enabled = *enabled
		}
		if coverPolicy != nil {
			if !IsValidLibraryCoverPolicy(*coverPolicy) {
				return ErrInvalidCoverPolicy
			}
			lib.CoverPolicy = NormalizeLibraryCoverPolicy(*coverPolicy)
		}

		oldIDs := make([]string, 0, len(lib.UnionLayers))
		for _, layer := range lib.UnionLayers {
			oldIDs = append(oldIDs, layer.MemberLibraryID)
		}
		if memberIDs == nil {
			memberIDs = oldIDs
		} else {
			memberIDs = cleanStringSliceCaseSensitive(memberIDs)
		}
		membersChanged := !slices.Equal(memberIDs, oldIDs)
		explicitRule := oneShot != nil || directory != nil
		ruleChanged := updateOneShotRule(&lib, oneShot, directory)
		var members []Library
		switch {
		case explicitRule:
			members, err = loadUnionMembers(ctx, tx, unionID, memberIDs)
			for _, member := range members {
				ruleChanged = ruleChanged || !sameOneShotRule(lib, member)
			}
		case membersChanged:
			members, lib.OneShot, lib.OneshotsDirectory, err = validateUnionMembers(ctx, tx, unionID, memberIDs)
		}
		if err != nil {
			return err
		}
		if ruleChanged {
			checkIDs := append(oldIDs, unionID)
			regroupIDs := make([]string, 0, len(members))
			for _, member := range members {
				checkIDs = append(checkIDs, member.ID)
				regroupIDs = append(regroupIDs, member.ID)
			}
			if err := checkRegroupScans(ctx, tx, checkIDs); err != nil {
				return err
			}
			result.NeedsRescan, err = regroupMissingParents(ctx, tx, regroupIDs)
			if err != nil {
				return err
			}
		}

		now := nowText()
		if _, err := tx.ExecContext(ctx, `
UPDATE libraries SET name=?,enabled=?,one_shot=?,oneshots_directory=?,cover_policy=?,updated_at=? WHERE id=?`,
			lib.Name, lib.Enabled, lib.OneShot, lib.OneshotsDirectory, lib.CoverPolicy, now, unionID); err != nil {
			return err
		}
		if membersChanged {
			if err := replaceUnionMembers(ctx, tx, unionID, members, now); err != nil {
				return err
			}
		}
		if ruleChanged {
			for _, member := range members {
				member.OneShot, member.OneshotsDirectory = lib.OneShot, lib.OneshotsDirectory
				if _, err := tx.ExecContext(ctx, `UPDATE libraries SET one_shot=?,oneshots_directory=?,updated_at=? WHERE id=?`,
					member.OneShot, member.OneshotsDirectory, now, member.ID); err != nil {
					return err
				}
				if result.NeedsRescan {
					continue
				}
				regroup, err := regroupLibraryOneShotTx(ctx, tx, member)
				if err != nil {
					return err
				}
				result.Regrouped = result.Regrouped || regroup.Regrouped
				result.MovedBooks += regroup.MovedBooks
			}
		}
		if err := mtx.Commit(); err != nil {
			return err
		}

		if result.Regrouped || membersChanged {
			stats, err = s.refreshUnionLibrary(ctx, unionID, nil)
			if err != nil {
				return err
			}
			needDrain = true
		}
		if result.Regrouped {
			s.invalidateArchiveIndexStats()
			needDrain = true
		}
		return nil
	}(); err != nil {
		return Library{}, UnionRefreshStats{}, RegroupResult{}, err
	}
	if needDrain {
		// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.wakeSearchFTSWorker()
		}
	}
	lib, err := s.Library(ctx, unionID)
	return lib, stats, result, err
}

func replaceUnionMembers(ctx context.Context, tx *sql.Tx, unionID string, members []Library, now string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM union_layers WHERE union_library_id=?`, unionID); err != nil {
		return err
	}
	for priority, member := range members {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at)
VALUES(?,?,?,?)`, unionID, member.ID, priority, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) UnionParentLibraryID(ctx context.Context, memberLibraryID string) (string, bool, error) {
	var unionID string
	err := s.db.QueryRowContext(ctx,
		`SELECT union_library_id FROM union_layers WHERE member_library_id=?`, memberLibraryID,
	).Scan(&unionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return unionID, true, nil
}

type unionPhysSeries struct {
	ID                         string
	LibraryID                  string
	Priority                   int
	Name                       string
	RelativePath               string
	Shape                      Series
	FileModifiedAt             sql.NullString
	IngestBatchAt              string
	LatestBookContentUpdatedAt string
	CreatedAt                  string
}

type unionMergedBook struct {
	ID               string
	ShortID          string
	FileID           string
	Name             string
	Size             int64
	PickCode         string
	SHA1             string
	FileCreatedAt    sql.NullString
	FileModifiedAt   sql.NullString
	NumberSort       float64
	EPUBModeOverride string
	CreatedAt        string
	ContentUpdatedAt string
	SortCreatedAt    string
	SortModifiedAt   string
	WinPriority      int
	Sources          []unionBookSrcRef
}

type unionBookSrcRef struct {
	Priority  int
	BookID    string
	LibraryID string
	Size      int64
}

type unionSeriesSrcRef struct {
	Priority  int
	SeriesID  string
	LibraryID string
}

type unionMergedSeries struct {
	ID                         string
	ShortID                    string
	CID                        string
	Name                       string
	RelativePath               string
	OneShot                    bool
	OneShotOverride            bool
	FileModifiedAt             sql.NullString
	BooksCount                 int
	LatestBookModifiedAt       sql.NullString
	LatestBookCreatedAt        sql.NullString
	IngestBatchAt              string
	LatestBookContentUpdatedAt string
	SortModifiedAt             string
	SortCreatedAt              string
	CreatedAt                  string
	UpdatedAt                  string
	Sources                    []unionSeriesSrcRef
	BooksByKey                 map[string]*unionMergedBook
	Books                      []*unionMergedBook
}

type existingUnionSeries struct {
	ID                         string
	ShortID                    string
	CID                        string
	Name                       string
	RelativePath               string
	OneShot                    bool
	OneShotOverride            bool
	FileModifiedAt             sql.NullString
	BooksCount                 int
	LatestBookModifiedAt       sql.NullString
	LatestBookCreatedAt        sql.NullString
	IngestBatchAt              string
	LatestBookContentUpdatedAt string
	SortModifiedAt             string
	SortCreatedAt              string
	CreatedAt                  string
	UpdatedAt                  string
}

type existingUnionBook struct {
	ID               string
	ShortID          string
	SeriesID         string
	FileID           string
	ParentCID        string
	Name             string
	Size             int64
	PickCode         string
	SHA1             string
	FileCreatedAt    sql.NullString
	FileModifiedAt   sql.NullString
	NumberSort       float64
	EPUBModeOverride string
	CreatedAt        string
	ContentUpdatedAt string
	SortCreatedAt    string
	SortModifiedAt   string
}

type unionBookRow struct {
	SeriesID  string
	ParentCID string
	Book      *unionMergedBook
}

type unionSeriesSrcRow struct {
	UnionSeriesID string
	Src           unionSeriesSrcRef
}

type unionBookSrcRow struct {
	UnionBookID string
	Src         unionBookSrcRef
}

type unionSeriesChange struct {
	series         *unionMergedSeries
	insert         bool
	update         bool
	replaceSources bool
}

type unionBookChange struct {
	unionBookRow
	insert             bool
	update             bool
	replaceSources     bool
	archiveChanged     bool
	epubModeChanged    bool
	syncForceSourceIDs []string
}

const (
	unionIncrementalThreshold = 1000
	// Bound the WAL write-lock window, including any book metadata aggregation at commit.
	unionWriteChunkSize     = 128
	unionPhase2ChunkSize    = 500
	unionZipChunkSize       = 250
	unionBulkCacheBoostOps  = 5000
	unionSeriesBatchRows    = 50
	unionBookBatchRows      = 50
	unionSeriesSrcBatchRows = 100
	unionBookSrcBatchRows   = 150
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

func nullStrEqual(a, b sql.NullString) bool {
	if a.Valid != b.Valid {
		return false
	}
	if !a.Valid {
		return true
	}
	return a.String == b.String
}

func unionSeriesSourcesEqual(a, b []unionSeriesSrcRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func unionBookSourcesEqual(a, b []unionBookSrcRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func computeUnionSeriesRollup(ms *unionMergedSeries, batchTime time.Time, createdAt, updatedAt string) {
	ms.BooksCount = len(ms.Books)
	var maxMod, maxCre, maxContentUpd, minBookCreated string
	for _, mb := range ms.Books {
		if mod := SanitizeFileTimeString(nullStrVal(mb.FileModifiedAt), batchTime); mod != "" && mod > maxMod {
			maxMod = mod
		}
		if cre := SanitizeFileTimeString(nullStrVal(mb.FileCreatedAt), batchTime); cre != "" && cre > maxCre {
			maxCre = cre
		}
		bookContent := NormalizeStoredBatchMillis(firstNonEmpty(mb.ContentUpdatedAt, mb.CreatedAt), batchTime)
		if bookContent != "" && bookContent > maxContentUpd {
			maxContentUpd = bookContent
		}
		bookCreated := NormalizeStoredBatchMillis(mb.CreatedAt, batchTime)
		if bookCreated != "" && (minBookCreated == "" || bookCreated < minBookCreated) {
			minBookCreated = bookCreated
		}
	}
	ms.LatestBookModifiedAt = nullableString(maxMod)
	ms.LatestBookCreatedAt = nullableString(maxCre)
	ms.CreatedAt = createdAt
	ms.UpdatedAt = updatedAt

	ingestBatch := firstNonEmpty(ms.IngestBatchAt, minBookCreated, NormalizeStoredBatchMillis(createdAt, batchTime))
	latestContent := firstNonEmpty(maxContentUpd, ingestBatch)
	ms.IngestBatchAt = ingestBatch
	ms.LatestBookContentUpdatedAt = latestContent
	cleanSeriesMod := SanitizeFileTimeString(nullStrVal(ms.FileModifiedAt), batchTime)
	ms.SortCreatedAt = BuildSeriesSortCreatedAt(ingestBatch, maxCre, maxMod, cleanSeriesMod, batchTime)
	ms.SortModifiedAt = BuildSeriesSortModifiedAt(latestContent, maxMod, cleanSeriesMod, batchTime)
}

func execChunkedDelete(ctx context.Context, tx *sql.Tx, queryPrefix string, ids []string) error {
	for _, chunk := range chunkStrings(ids, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, idVal := range chunk {
			args[i] = idVal
		}
		if _, err := tx.ExecContext(ctx, queryPrefix+Placeholders(len(chunk)), args...); err != nil {
			return err
		}
	}
	return nil
}

// RefreshUnionLibrary materializes an OverlayFS-style volume-level merge of all configured
// member libraries into the union library's series/books rows, preserving deterministic IDs,
// inheriting metadata/progress, and migrating collections/readlists from enrolled member libraries.
// Unchanged rows are skipped via in-memory diffing to avoid redundant trigger/index amplification.
func (s *Store) RefreshUnionLibrary(ctx context.Context, unionLibraryID string) (UnionRefreshStats, error) {
	s.unionMu.Lock()
	stats, err := s.refreshUnionLibrary(ctx, unionLibraryID, nil)
	s.unionMu.Unlock()
	if err != nil {
		return stats, err
	}
	// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8, §2.9)
	if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
		s.wakeSearchFTSWorker()
	}
	return stats, nil
}

// A directory named "file:..." and a One-Shot can share a legacy CID.
// Disambiguate strictly via natural key (series.CID) in existingByCID (never deriving
// legacy id.Series hashes) and anchor surviving series to their existing (ID, ShortID),
// minting fresh 13-char TSIDs only for genuinely new series.
func disambiguateUnionSeriesIDs(desired map[string]*unionMergedSeries, existingByCID map[string]existingUnionSeries) {
	keys := make([]string, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	for _, key := range keys {
		series := desired[key]
		if !series.OneShot && !strings.HasPrefix(key, "file:") {
			continue
		}
		alternateCID := "\x00" + series.CID
		if series.OneShot {
			alternateCID = "\x00file\x00" + key
		}
		old, occupied := existingByCID[series.CID]
		_, hadAlternate := existingByCID[alternateCID]
		fileKey := strings.TrimPrefix(key, "file:")
		file := desired[fileKey]
		_, fileHadAlternate := existingByCID["\x00file\x00"+fileKey]
		bothNew := !occupied && !series.OneShot && file != nil && file.OneShot && !fileHadAlternate
		if hadAlternate || bothNew || (occupied && old.OneShot != series.OneShot) {
			series.CID = alternateCID
		}
	}

	for _, key := range keys {
		series := desired[key]
		if old, ok := existingByCID[series.CID]; ok {
			series.ID = old.ID
			series.ShortID = old.ShortID
		} else {
			tsid := id.NewTSID()
			series.ID = tsid
			series.ShortID = tsid
		}
	}
}

// An existing transaction includes the caller's configuration edits in this publication.
func (s *Store) refreshUnionLibrary(ctx context.Context, unionLibraryID string, tx *sql.Tx) (UnionRefreshStats, error) {
	var q catalogQuerier = s.db
	if tx != nil {
		q = tx
	}
	unionLib, err := s.libraryBasic(ctx, q, unionLibraryID)
	if err != nil {
		return UnionRefreshStats{}, err
	}
	if unionLib.EffectiveProvider() != ProviderUnion {
		return UnionRefreshStats{}, errors.New("library is not a union library")
	}

	stats := UnionRefreshStats{
		UnionLibraryID: unionLibraryID,
		MemberCount:    len(unionLib.UnionLayers),
	}

	batchTime := time.Now().UTC()

	// 1. Load all physical member series and existing union series outside any write lock.
	seriesMap := make(map[string]*unionMergedSeries)
	physSeriesKey := make(map[string]string) // physical series ID -> normalized series key
	scanLibIDs := make([]string, 0, len(unionLib.UnionLayers)+1)
	scanLibIDs = append(scanLibIDs, unionLibraryID)
	physicalPriorities := make(map[string]int, len(unionLib.UnionLayers))

	if len(unionLib.UnionLayers) > 0 {
		if err := func() error {
			sRows, err := q.QueryContext(ctx, `
SELECT s.id,s.library_id,ul.priority,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.books_count,
 s.file_modified_at,s.ingest_batch_at,s.latest_book_content_updated_at,s.created_at
FROM series s
JOIN union_layers ul ON ul.member_library_id=s.library_id
JOIN libraries l ON l.id=s.library_id AND l.enabled=1
WHERE ul.union_library_id=?
ORDER BY ul.priority ASC,s.id ASC`, unionLibraryID)
			if err != nil {
				return err
			}
			defer sRows.Close()
			for sRows.Next() {
				var ps unionPhysSeries
				if err := sRows.Scan(
					&ps.ID, &ps.LibraryID, &ps.Priority, &ps.Name, &ps.RelativePath,
					&ps.Shape.OneShot, &ps.Shape.OneShotOverride, &ps.Shape.BooksCount,
					&ps.FileModifiedAt, &ps.IngestBatchAt, &ps.LatestBookContentUpdatedAt, &ps.CreatedAt,
				); err != nil {
					return err
				}
				if _, seen := physicalPriorities[ps.LibraryID]; !seen {
					physicalPriorities[ps.LibraryID] = ps.Priority
					scanLibIDs = append(scanLibIDs, ps.LibraryID)
				}
				sKey := NormalizeUnionSeriesPath(ps.RelativePath)
				psIngest := NormalizeStoredBatchMillis(firstNonEmpty(ps.IngestBatchAt, ps.CreatedAt), batchTime)
				ms, exists := seriesMap[sKey]
				if !exists {
					unionCID := sKey
					if ps.Shape.OneShot {
						unionCID = id.OneShotCID(sKey)
					}
					displayPath := unionLib.Name
					if sKey != "." {
						displayPath = path.Join(unionLib.Name, sKey)
					}
					ms = &unionMergedSeries{
						CID:             unionCID,
						Name:            ps.Name,
						RelativePath:    displayPath,
						OneShot:         ps.Shape.OneShot,
						OneShotOverride: !ps.Shape.OneShot && ps.Shape.EffectiveOneShot(),
						FileModifiedAt:  ps.FileModifiedAt,
						IngestBatchAt:   psIngest,
						BooksByKey:      make(map[string]*unionMergedBook),
					}
					seriesMap[sKey] = ms
				}
				if ms.OneShot != ps.Shape.OneShot {
					continue
				}
				if psIngest != "" && (ms.IngestBatchAt == "" || psIngest < ms.IngestBatchAt) {
					ms.IngestBatchAt = psIngest
				}
				physSeriesKey[ps.ID] = sKey
				hasLayer := false
				for _, existingSrc := range ms.Sources {
					if existingSrc.Priority == ps.Priority {
						hasLayer = true
						break
					}
				}
				if !hasLayer {
					ms.Sources = append(ms.Sources, unionSeriesSrcRef{
						Priority:  ps.Priority,
						SeriesID:  ps.ID,
						LibraryID: ps.LibraryID,
					})
				}
			}
			return sRows.Err()
		}(); err != nil {
			return UnionRefreshStats{}, err
		}
	}
	// Load existing union series before scanning books.
	existingSeries := make(map[string]existingUnionSeries)
	existingSeriesByCID := make(map[string]existingUnionSeries)
	if err := func() error {
		esRows, err := q.QueryContext(ctx, `
SELECT id,short_id,cid,name,relative_path,one_shot,one_shot_override,file_modified_at,
 books_count,latest_book_modified_at,latest_book_created_at,
 ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,
 created_at,updated_at
FROM series WHERE library_id=?`, unionLibraryID)
		if err != nil {
			return err
		}
		defer esRows.Close()
		for esRows.Next() {
			var es existingUnionSeries
			if err := esRows.Scan(
				&es.ID, &es.ShortID, &es.CID, &es.Name, &es.RelativePath, &es.OneShot, &es.OneShotOverride, &es.FileModifiedAt,
				&es.BooksCount, &es.LatestBookModifiedAt, &es.LatestBookCreatedAt,
				&es.IngestBatchAt, &es.LatestBookContentUpdatedAt, &es.SortModifiedAt, &es.SortCreatedAt,
				&es.CreatedAt, &es.UpdatedAt,
			); err != nil {
				return err
			}
			existingSeries[es.ID] = es
			existingSeriesByCID[es.CID] = es
		}
		return esRows.Err()
	}(); err != nil {
		return UnionRefreshStats{}, err
	}

	disambiguateUnionSeriesIDs(seriesMap, existingSeriesByCID)

	// 2. Load physical member books AND existing union books in a single scan (no ORDER BY temp sort).
	// Use a sequential table scan when scanning a large catalog to avoid hundreds of thousands of random index lookups.
	existingBooks := make(map[string]existingUnionBook)
	existingBooksByFileID := make(map[string]existingUnionBook)
	physForceImages := make(map[string]struct{})
	if len(unionLib.UnionLayers) > 0 || len(existingSeries) > 0 {
		libArgs := make([]any, len(scanLibIDs))
		for i, lid := range scanLibIDs {
			libArgs[i] = lid
		}
		var targetBookCount int64
		_ = q.QueryRowContext(ctx,
			ExpandInPlaceholders(`SELECT COUNT(*) FROM books WHERE library_id IN (?...)`, len(libArgs)),
			libArgs...,
		).Scan(&targetBookCount)

		whereCol := "b.library_id"
		if targetBookCount > 15000 {
			whereCol = "+b.library_id"
		}
		if err := func() error {
			bRows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.number_sort,b.epub_mode_override,
 b.created_at,b.content_updated_at,b.sort_created_at,b.sort_modified_at
FROM books b
WHERE `+whereCol+` IN (?...)`, len(libArgs)), libArgs...)
			if err != nil {
				return err
			}
			defer bRows.Close()
			for bRows.Next() {
				var (
					bid, bShortID, sid, lid, fid, pcid, name, pick, sha1, epubMode string
					bCreatedAt, bContentUpd, bSortCre, bSortMod                    string
					size                                                           int64
					fcre, fmod                                                     sql.NullString
					numSort                                                        float64
				)
				if err := bRows.Scan(
					&bid, &bShortID, &sid, &lid, &fid, &pcid, &name, &size, &pick, &sha1,
					&fcre, &fmod, &numSort, &epubMode,
					&bCreatedAt, &bContentUpd, &bSortCre, &bSortMod,
				); err != nil {
					return err
				}
				if epubMode != EPUBModeForceImages {
					epubMode = ""
				}
				if lid == unionLibraryID {
					eb := existingUnionBook{
						ID: bid, ShortID: bShortID, SeriesID: sid, FileID: fid, ParentCID: pcid, Name: name,
						Size: size, PickCode: pick, SHA1: sha1, FileCreatedAt: fcre, FileModifiedAt: fmod,
						NumberSort: numSort, EPUBModeOverride: epubMode,
						CreatedAt: bCreatedAt, ContentUpdatedAt: bContentUpd, SortCreatedAt: bSortCre, SortModifiedAt: bSortMod,
					}
					existingBooks[bid] = eb
					existingBooksByFileID[fid] = eb
					continue
				}
				sKey, ok := physSeriesKey[sid]
				if !ok {
					continue
				}
				if epubMode == EPUBModeForceImages {
					physForceImages[bid] = struct{}{}
				}
				ms := seriesMap[sKey]
				prio := physicalPriorities[lid]
				bKey := sKey + "\x00" + name
				if ms.OneShot {
					bKey = sKey
				}
				srcCreated := NormalizeStoredBatchMillis(bCreatedAt, batchTime)
				srcContentUpd := NormalizeStoredBatchMillis(firstNonEmpty(bContentUpd, bCreatedAt), batchTime)
				srcSortCre := bSortCre
				if srcSortCre == "" {
					srcSortCre = BuildBookSortCreatedAt(srcCreated, nullStrVal(fcre), nullStrVal(fmod), batchTime)
				}
				srcSortMod := bSortMod
				if srcSortMod == "" {
					srcSortMod = BuildBookSortModifiedAt(srcContentUpd, nullStrVal(fmod), batchTime)
				}
				mb, exists := ms.BooksByKey[bKey]
				if !exists {
					mb = &unionMergedBook{
						FileID:           bKey,
						Name:             name,
						Size:             size,
						PickCode:         pick,
						SHA1:             sha1,
						FileCreatedAt:    fcre,
						FileModifiedAt:   fmod,
						EPUBModeOverride: epubMode,
						CreatedAt:        srcCreated,
						ContentUpdatedAt: srcContentUpd,
						SortCreatedAt:    srcSortCre,
						SortModifiedAt:   srcSortMod,
						WinPriority:      prio,
					}
					ms.BooksByKey[bKey] = mb
				} else {
					if epubMode == EPUBModeForceImages {
						mb.EPUBModeOverride = EPUBModeForceImages
					}
					if prio < mb.WinPriority {
						mb.Name = name
						mb.Size = size
						mb.PickCode = pick
						mb.SHA1 = sha1
						mb.FileCreatedAt = fcre
						mb.FileModifiedAt = fmod
						mb.CreatedAt = srcCreated
						mb.ContentUpdatedAt = srcContentUpd
						mb.SortCreatedAt = srcSortCre
						mb.SortModifiedAt = srcSortMod
						mb.WinPriority = prio
					}
				}
				hasLayer := false
				for _, existingSrc := range mb.Sources {
					if existingSrc.Priority == prio {
						hasLayer = true
						break
					}
				}
				if !hasLayer {
					mb.Sources = append(mb.Sources, unionBookSrcRef{
						Priority:  prio,
						BookID:    bid,
						LibraryID: lid,
						Size:      size,
					})
				}
			}
			return bRows.Err()
		}(); err != nil {
			return UnionRefreshStats{}, err
		}
	}

	// Anchor union books by natural key FileID (reusing existing (ID, ShortID), minting new TSIDs
	// only for genuinely new books), sort naturally per series, and drop empty series.
	mergedList := make([]*unionMergedSeries, 0, len(seriesMap))
	totalMergedBooks := 0
	for _, ms := range seriesMap {
		if len(ms.BooksByKey) == 0 {
			continue
		}
		books := make([]*unionMergedBook, 0, len(ms.BooksByKey))
		for _, mb := range ms.BooksByKey {
			if len(mb.Sources) > 1 {
				slices.SortFunc(mb.Sources, func(a, b unionBookSrcRef) int {
					return a.Priority - b.Priority
				})
			}
			books = append(books, mb)
		}
		slices.SortFunc(books, func(a, b *unionMergedBook) int {
			if natsort.Less(a.Name, b.Name) {
				return -1
			}
			if natsort.Less(b.Name, a.Name) {
				return 1
			}
			return strings.Compare(a.FileID, b.FileID)
		})
		for idx, mb := range books {
			if oldB, ok := existingBooksByFileID[mb.FileID]; ok {
				mb.ID = oldB.ID
				mb.ShortID = oldB.ShortID
			} else {
				tsid := id.NewTSID()
				mb.ID = tsid
				mb.ShortID = tsid
			}
			mb.NumberSort = float64(idx + 1)
		}
		ms.Books = books
		ms.BooksByKey = nil
		totalMergedBooks += len(books)
		mergedList = append(mergedList, ms)
	}
	clear(existingBooksByFileID)
	clear(existingSeriesByCID)
	slices.SortFunc(mergedList, func(a, b *unionMergedSeries) int {
		return strings.Compare(a.ID, b.ID)
	})
	stats.SeriesCount = len(mergedList)
	stats.BooksCount = totalMergedBooks

	// Load existing union_series_sources & union_book_sources without ORDER BY temp sorts.
	// Both tables are WITHOUT ROWID keyed on (union_*_id, priority), so direct scans are already ordered.
	existingSeriesSrc := make(map[string][]unionSeriesSrcRef)
	existingBookSrc := make(map[string][]unionBookSrcRef)
	if len(existingSeries) > 0 {
		var ssRows *sql.Rows
		if len(existingSeries) > 2000 {
			ssRows, err = q.QueryContext(ctx, `
SELECT union_series_id,priority,source_series_id,source_library_id
FROM union_series_sources`)
		} else {
			ssRows, err = q.QueryContext(ctx, `
SELECT uss.union_series_id,uss.priority,uss.source_series_id,uss.source_library_id
FROM series us
JOIN union_series_sources uss ON uss.union_series_id=us.id
WHERE us.library_id=?`, unionLibraryID)
		}
		if err != nil {
			return UnionRefreshStats{}, err
		}
		for ssRows.Next() {
			var uid string
			var ref unionSeriesSrcRef
			if err := ssRows.Scan(&uid, &ref.Priority, &ref.SeriesID, &ref.LibraryID); err != nil {
				ssRows.Close()
				return UnionRefreshStats{}, err
			}
			if _, ok := existingSeries[uid]; ok {
				existingSeriesSrc[uid] = append(existingSeriesSrc[uid], ref)
			}
		}
		if err := ssRows.Err(); err != nil {
			ssRows.Close()
			return UnionRefreshStats{}, err
		}
		ssRows.Close()

		var bsRows *sql.Rows
		if len(existingBooks) > 10000 {
			bsRows, err = q.QueryContext(ctx, `
SELECT union_book_id,priority,source_book_id,source_library_id,source_size
FROM union_book_sources`)
		} else {
			bsRows, err = q.QueryContext(ctx, `
SELECT ubs.union_book_id,ubs.priority,ubs.source_book_id,ubs.source_library_id,ubs.source_size
FROM books ub
JOIN union_book_sources ubs ON ubs.union_book_id=ub.id
WHERE ub.library_id=?`, unionLibraryID)
		}
		if err != nil {
			return UnionRefreshStats{}, err
		}
		for bsRows.Next() {
			var uid string
			var ref unionBookSrcRef
			if err := bsRows.Scan(&uid, &ref.Priority, &ref.BookID, &ref.LibraryID, &ref.Size); err != nil {
				bsRows.Close()
				return UnionRefreshStats{}, err
			}
			if _, ok := existingBooks[uid]; ok {
				existingBookSrc[uid] = append(existingBookSrc[uid], ref)
			}
		}
		if err := bsRows.Err(); err != nil {
			bsRows.Close()
			return UnionRefreshStats{}, err
		}
		bsRows.Close()
		for _, sources := range existingBookSrc {
			slices.SortFunc(sources, func(a, b unionBookSrcRef) int { return a.Priority - b.Priority })
		}
	}

	// 3. Diff desired vs existing state in memory.
	now := FormatBatchMillis(batchTime)
	desiredSeriesIDs := make(map[string]struct{}, len(mergedList))
	desiredBookIDs := make(map[string]struct{}, totalMergedBooks)
	for _, ms := range mergedList {
		desiredSeriesIDs[ms.ID] = struct{}{}
		for _, mb := range ms.Books {
			desiredBookIDs[mb.ID] = struct{}{}
		}
	}

	var bookIDsToDelete []string
	var seriesIDsToDelete []string
	seriesWithBookChange := make(map[string]bool)
	for bid, eb := range existingBooks {
		if _, ok := desiredBookIDs[bid]; !ok {
			bookIDsToDelete = append(bookIDsToDelete, bid)
			if _, sKeep := desiredSeriesIDs[eb.SeriesID]; sKeep {
				seriesWithBookChange[eb.SeriesID] = true
			}
		}
	}
	for sid := range existingSeries {
		if _, ok := desiredSeriesIDs[sid]; !ok {
			seriesIDsToDelete = append(seriesIDsToDelete, sid)
		}
	}
	stats.RemovedStaleBooks = len(bookIDsToDelete)
	stats.RemovedStaleSeries = len(seriesIDsToDelete)

	var seriesChanges []unionSeriesChange
	var bookChanges []unionBookChange
	var newSeriesChanges []unionSeriesChange
	newSeriesBooks := make(map[string][]unionBookChange)
	var winningSrcChangedIDs []string
	totalCatalogOps := len(bookIDsToDelete) + len(seriesIDsToDelete)

	for _, ms := range mergedList {
		_, seriesExists := existingSeries[ms.ID]
		for _, mb := range ms.Books {
			oldB, bExists := existingBooks[mb.ID]
			if bExists && oldB.EPUBModeOverride == EPUBModeForceImages {
				mb.EPUBModeOverride = EPUBModeForceImages
			}
			if mb.EPUBModeOverride != EPUBModeForceImages {
				mb.EPUBModeOverride = ""
			}
			epubModeChanged := bExists && oldB.EPUBModeOverride != mb.EPUBModeOverride
			var syncForceSources []string
			if mb.EPUBModeOverride == EPUBModeForceImages {
				for _, src := range mb.Sources {
					if _, hasForce := physForceImages[src.BookID]; !hasForce {
						syncForceSources = append(syncForceSources, src.BookID)
					}
				}
			}
			change := unionBookChange{
				unionBookRow:       unionBookRow{SeriesID: ms.ID, ParentCID: ms.CID, Book: mb},
				insert:             !bExists,
				epubModeChanged:    epubModeChanged,
				syncForceSourceIDs: syncForceSources,
			}
			if bExists {
				change.update = oldB.SeriesID != ms.ID || oldB.FileID != mb.FileID || oldB.ParentCID != ms.CID ||
					oldB.Name != mb.Name || oldB.Size != mb.Size || oldB.PickCode != mb.PickCode ||
					oldB.SHA1 != mb.SHA1 || !nullStrEqual(oldB.FileCreatedAt, mb.FileCreatedAt) ||
					!nullStrEqual(oldB.FileModifiedAt, mb.FileModifiedAt) || oldB.NumberSort != mb.NumberSort ||
					oldB.CreatedAt != mb.CreatedAt || oldB.ContentUpdatedAt != mb.ContentUpdatedAt ||
					oldB.SortCreatedAt != mb.SortCreatedAt || oldB.SortModifiedAt != mb.SortModifiedAt ||
					epubModeChanged
			}
			oldBSrc := existingBookSrc[mb.ID]
			change.replaceSources = !unionBookSourcesEqual(oldBSrc, mb.Sources)
			change.archiveChanged = len(oldBSrc) > 0 && !sameUnionArchive(oldB, oldBSrc, mb)
			if change.insert || change.update {
				totalCatalogOps++
				seriesWithBookChange[ms.ID] = true
				if bExists && oldB.SeriesID != ms.ID {
					seriesWithBookChange[oldB.SeriesID] = true
				}
			}
			if change.replaceSources {
				totalCatalogOps += len(oldBSrc) + len(mb.Sources)
			}
			if len(change.syncForceSourceIDs) > 0 {
				totalCatalogOps += len(change.syncForceSourceIDs)
			}
			if change.archiveChanged {
				winningSrcChangedIDs = append(winningSrcChangedIDs, mb.ID)
			}
			if change.insert || change.update || change.replaceSources || change.archiveChanged || len(change.syncForceSourceIDs) > 0 {
				if change.insert && !seriesExists {
					newSeriesBooks[ms.ID] = append(newSeriesBooks[ms.ID], change)
				} else {
					bookChanges = append(bookChanges, change)
				}
			}
		}
	}

	for _, ms := range mergedList {
		oldS, sExists := existingSeries[ms.ID]
		change := unionSeriesChange{series: ms, insert: !sExists}
		if !sExists {
			computeUnionSeriesRollup(ms, batchTime, now, now)
		} else {
			ms.OneShotOverride = ms.OneShotOverride || oldS.OneShotOverride
			computeUnionSeriesRollup(ms, batchTime, oldS.CreatedAt, oldS.UpdatedAt)
			change.update = oldS.CID != ms.CID || oldS.Name != ms.Name || oldS.RelativePath != ms.RelativePath ||
				oldS.OneShot != ms.OneShot || oldS.OneShotOverride != ms.OneShotOverride || !nullStrEqual(oldS.FileModifiedAt, ms.FileModifiedAt) ||
				oldS.BooksCount != ms.BooksCount || !nullStrEqual(oldS.LatestBookModifiedAt, ms.LatestBookModifiedAt) ||
				!nullStrEqual(oldS.LatestBookCreatedAt, ms.LatestBookCreatedAt) ||
				oldS.IngestBatchAt != ms.IngestBatchAt || oldS.LatestBookContentUpdatedAt != ms.LatestBookContentUpdatedAt ||
				oldS.SortModifiedAt != ms.SortModifiedAt || oldS.SortCreatedAt != ms.SortCreatedAt ||
				seriesWithBookChange[ms.ID]
			if change.update {
				computeUnionSeriesRollup(ms, batchTime, oldS.CreatedAt, now)
			}
		}
		oldSSrc := existingSeriesSrc[ms.ID]
		change.replaceSources = !unionSeriesSourcesEqual(oldSSrc, ms.Sources)
		if change.insert || change.update {
			totalCatalogOps++
		}
		if change.replaceSources {
			totalCatalogOps += len(oldSSrc) + len(ms.Sources)
		}
		if change.insert {
			newSeriesChanges = append(newSeriesChanges, change)
		} else if change.update || change.replaceSources {
			seriesChanges = append(seriesChanges, change)
		}
	}
	sortBookChanges := func(a, b unionBookChange) int {
		return strings.Compare(a.Book.ID, b.Book.ID)
	}
	slices.SortFunc(bookChanges, sortBookChanges)
	bundleBooks := func(changes []unionSeriesChange) []unionBookChange {
		var books []unionBookChange
		for _, change := range changes {
			books = append(books, newSeriesBooks[change.series.ID]...)
		}
		slices.SortFunc(books, sortBookChanges)
		return books
	}

	var bookMoves []unionBookMove
	var seriesMoves []unionSeriesMove
	var regroupLineage map[unionSeriesMove]struct{}
	if len(bookIDsToDelete) > 0 || len(seriesIDsToDelete) > 0 {
		bookMoves, seriesMoves, regroupLineage = findUnionRegroupMoves(mergedList, existingBooks, existingBookSrc, desiredBookIDs, desiredSeriesIDs)
	}
	// Free large existing maps before entering write phase.
	clear(existingSeries)
	clear(existingBooks)
	clear(existingSeriesSrc)
	clear(existingBookSrc)
	clear(physForceImages)

	inheritedMeta := 0
	hasPendingCatalogWrites := len(newSeriesChanges)+len(seriesChanges)+len(bookChanges)+len(bookIDsToDelete)+len(seriesIDsToDelete) > 0

	if tx != nil {
		defer func() { _ = tx.Rollback() }()

		bulkEnabled := false
		enableBulk := func() error {
			if bulkEnabled {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
				return err
			}
			bulkEnabled = true
			return nil
		}

		catalogMutated := false
		progressMutated := false
		var finalCoverRefs []string

		if hasPendingCatalogWrites {
			if err := enableBulk(); err != nil {
				return UnionRefreshStats{}, err
			}
			catalogMutated = true

			if err := writeUnionSeriesChanges(ctx, tx, unionLibraryID, newSeriesChanges); err != nil {
				return UnionRefreshStats{}, err
			}
			if _, err := writeUnionBookChanges(ctx, tx, unionLibraryID, now, bundleBooks(newSeriesChanges), false); err != nil {
				return UnionRefreshStats{}, err
			}
			if err := writeUnionSeriesChanges(ctx, tx, unionLibraryID, seriesChanges); err != nil {
				return UnionRefreshStats{}, err
			}
			progressMutated, err = writeUnionBookChanges(ctx, tx, unionLibraryID, now, bookChanges, false)
			if err != nil {
				return UnionRefreshStats{}, err
			}
			if len(bookMoves) > 0 {
				if err := moveUnionRegroupState(ctx, tx, bookMoves, seriesMoves); err != nil {
					return UnionRefreshStats{}, err
				}
				progressMutated = true
			}
			if len(regroupLineage) > 0 {
				// Fill missing metadata first so the NSFW flag can supplement it.
				inheritedMeta, err = inheritUnionMetadataTx(ctx, tx, unionLibraryID, now, enableBulk)
				if err != nil {
					return UnionRefreshStats{}, err
				}
				if err := propagateUnionRegroupNSFW(ctx, tx, regroupLineage); err != nil {
					return UnionRefreshStats{}, err
				}
			}
			finalCoverRefs, err = s.deleteUnionCatalogRows(ctx, tx, bookIDsToDelete, seriesIDsToDelete)
			if err != nil {
				return UnionRefreshStats{}, err
			}
		}

		// 5. Inherit series_metadata (and genres/tags/authors) for union series lacking metadata yet.
		if len(regroupLineage) == 0 {
			count, nsfwUpdated, err := inheritUnionMetadataTxWithNSFW(ctx, tx, unionLibraryID, now, enableBulk)
			if err != nil {
				return UnionRefreshStats{}, err
			}
			inheritedMeta += count
			catalogMutated = catalogMutated || count > 0 || nsfwUpdated > 0
		}
		stats.InheritedMetadata = inheritedMeta

		// 5b. Inherit sparse source bindings & cover candidates from physical layers by priority.
		coversInherited, err := inheritUnionBindingsAndCoversTx(ctx, tx, unionLibraryID, enableBulk)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		if coversInherited > 0 {
			catalogMutated = true
		}

		// 6. Inherit book_read_progress & book_page_progress (newer updated_at, tombstone-safe).
		inheritedProg, pageProgUpdated, err := inheritUnionProgressTx(ctx, tx, unionLibraryID, enableBulk)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		stats.InheritedProgress = inheritedProg
		if inheritedProg > 0 || pageProgUpdated > 0 {
			progressMutated = true
		}

		// 7. Inherit cached zip_indexes from same-size physical replica using union book version.
		zipCopied, err := syncUnionZipIndexesTx(ctx, tx, unionLibraryID, enableBulk)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		if zipCopied > 0 {
			progressMutated = true
		}

		// 8. Incrementally inherit book_metadata from winning physical sources while preserving union locks/overrides.
		inheritedBookMeta, bookProjectionChanged, err := inheritUnionBookMetadataTx(ctx, tx, unionLibraryID, now, winningSrcChangedIDs, nil, enableBulk)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		if bookProjectionChanged {
			catalogMutated = true
		}

		// 9. Migrate collections & readlists referencing member physical libraries to the union library IDs.
		migCol, migRL, err := migrateCollectionsAndReadListsTx(ctx, tx, unionLibraryID)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		stats.MigratedCollections = migCol
		stats.MigratedReadLists = migRL

		// 10. Record last refresh status on the union library.
		if _, err := tx.ExecContext(ctx, `
UPDATE libraries
SET last_scan_status='success',last_scan_completed_at=?,last_scan_error='',updated_at=?
WHERE id=?`, now, now, unionLibraryID); err != nil {
			return UnionRefreshStats{}, err
		}
		modeChanged, err := syncUnionOneShotRule(ctx, tx, unionLib)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		catalogMutated = catalogMutated || modeChanged

		if bulkEnabled {
			catBump, progBump := 0, 0
			if catalogMutated {
				catBump = 1
			}
			if progressMutated {
				progBump = 1
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE shelf_revision
SET bulk_mode=0, catalog=catalog+?, progress=progress+?
WHERE id=1`, catBump, progBump); err != nil {
				return UnionRefreshStats{}, err
			}
		}

		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			return UnionRefreshStats{}, err
		}
		if catalogMutated || zipCopied > 0 {
			s.invalidateArchiveIndexStats()
		}
		if cleanup := s.importedCoverCleanup(); cleanup != nil && len(finalCoverRefs) > 0 {
			cleanup(ctx, finalCoverRefs)
		}
		if inheritedBookMeta > 0 || catalogMutated {
			s.NotifyBookSearchDirty()
		}
		return stats, nil
	}

	var coverRefs []string
	wroteIncrementalChunks := false
	defer func() {
		// A canceled refresh may have committed some catalog changes already.
		if wroteIncrementalChunks {
			s.NotifyBookSearchDirty()
		}
		if cleanup := s.importedCoverCleanup(); cleanup != nil && len(coverRefs) > 0 {
			cleanup(context.WithoutCancel(ctx), coverRefs)
		}
	}()

	runOwnedWritePhases := func(conn *sql.Conn) error {
		if len(bookMoves) == 0 && len(regroupLineage) == 0 && totalCatalogOps > unionIncrementalThreshold {
			writeChunk := func(write func(*sql.Tx) (bool, error)) error {
				if wroteIncrementalChunks {
					// Yield slightly longer than SQLite's 100ms max busy-handler sleep so waiting
					// short WAL writers wake up and acquire the lock instead of starving across chunks.
					timer := time.NewTimer(110 * time.Millisecond)
					select {
					case <-ctx.Done():
						timer.Stop()
						return ctx.Err()
					case <-timer.C:
					}
				}
				err := RetryOnBusyDefault(ctx, func() error {
					if err := withConnTx(ctx, conn, func(chunkTx *sql.Tx) error {
						if _, err := chunkTx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
							return err
						}
						progressChanged, err := write(chunkTx)
						if err != nil {
							return err
						}
						if _, err := chunkTx.ExecContext(ctx, `
UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1,progress=progress+? WHERE id=1`, boolInt(progressChanged)); err != nil {
							return err
						}
						return nil
					}); err != nil {
						return err
					}
					s.invalidateArchiveIndexStats()
					return nil
				})
				wroteIncrementalChunks = wroteIncrementalChunks || err == nil
				return err
			}

			writeSeriesChunk := func(chunk []unionSeriesChange, books []unionBookChange) error {
				var inherited int
				if err := writeChunk(func(chunkTx *sql.Tx) (bool, error) {
					if err := writeUnionSeriesChanges(ctx, chunkTx, unionLibraryID, chunk); err != nil {
						return false, err
					}
					// Propagate classification before any books from a newly mapped layer become visible.
					var mappedIDs []string
					for _, change := range chunk {
						if change.replaceSources {
							mappedIDs = append(mappedIDs, change.series.ID)
						}
					}
					if len(mappedIDs) > 0 {
						var err error
						inherited, err = inheritUnionMetadataForSeriesTx(ctx, chunkTx, unionLibraryID, now, mappedIDs, func() error { return nil })
						if err != nil {
							return false, err
						}
					}
					return writeUnionBookChanges(ctx, chunkTx, unionLibraryID, now, books, true)
				}); err != nil {
					return err
				}
				inheritedMeta += inherited
				return nil
			}
			// Publish new series with their books, including their source mappings.
			for len(newSeriesChanges) > 0 {
				end, books := 1, len(newSeriesBooks[newSeriesChanges[0].series.ID])
				for end < min(len(newSeriesChanges), unionWriteChunkSize) {
					nextBooks := len(newSeriesBooks[newSeriesChanges[end].series.ID])
					if books+nextBooks > unionWriteChunkSize {
						break
					}
					books += nextBooks
					end++
				}
				chunk := newSeriesChanges[:end]
				if err := writeSeriesChunk(chunk, bundleBooks(chunk)); err != nil {
					return err
				}
				newSeriesChanges = newSeriesChanges[end:]
			}
			newSeriesBooks = nil
			for chunk := range slices.Chunk(seriesChanges, unionWriteChunkSize) {
				if err := writeSeriesChunk(chunk, nil); err != nil {
					return err
				}
			}
			seriesChanges = nil

			for chunk := range slices.Chunk(bookChanges, unionWriteChunkSize) {
				if err := writeChunk(func(chunkTx *sql.Tx) (bool, error) {
					return writeUnionBookChanges(ctx, chunkTx, unionLibraryID, now, chunk, true)
				}); err != nil {
					return err
				}
			}
			bookChanges = nil

			deleteChunks := func(ids []string, books bool) error {
				slices.Sort(ids)
				for chunk := range slices.Chunk(ids, unionWriteChunkSize) {
					var refs []string
					if err := writeChunk(func(chunkTx *sql.Tx) (bool, error) {
						var err error
						if books {
							refs, err = s.deleteUnionCatalogRows(ctx, chunkTx, chunk, nil)
						} else {
							refs, err = s.deleteUnionCatalogRows(ctx, chunkTx, nil, chunk)
						}
						return false, err
					}); err != nil {
						return err
					}
					coverRefs = append(coverRefs, refs...)
				}
				return nil
			}
			if err := deleteChunks(bookIDsToDelete, true); err != nil {
				return err
			}
			if err := deleteChunks(seriesIDsToDelete, false); err != nil {
				return err
			}
			bookIDsToDelete = nil
			seriesIDsToDelete = nil
			hasPendingCatalogWrites = false
		}

		// Chunked ownsTx == true path: run Phase 2 in bounded short transactions so
		// large union libraries never hold SQLite's write lock across full-table syncs.
		phaseWrites := 0
		anyCatalogMutated := wroteIncrementalChunks
		anyBookMetaUpdated := false
		anyZipCopied := false

		writePhaseChunk := func(fn func(phaseTx *sql.Tx, enableBulk func() error) (catChanged, progChanged bool, err error)) error {
			if wroteIncrementalChunks && phaseWrites > 0 {
				timer := time.NewTimer(25 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			err := RetryOnBusyDefault(ctx, func() error {
				return withConnTx(ctx, conn, func(phaseTx *sql.Tx) error {
					bulkEnabled := false
					enableBulk := func() error {
						if bulkEnabled {
							return nil
						}
						if _, err := phaseTx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
							return err
						}
						bulkEnabled = true
						return nil
					}
					catChanged, progChanged, err := fn(phaseTx, enableBulk)
					if err != nil {
						return err
					}
					if bulkEnabled {
						if _, err := phaseTx.ExecContext(ctx, `
UPDATE shelf_revision
SET bulk_mode=0, catalog=catalog+?, progress=progress+?
WHERE id=1`, boolInt(catChanged), boolInt(progChanged)); err != nil {
							return err
						}
					}
					if catChanged {
						anyCatalogMutated = true
					}
					return nil
				})
			})
			if err == nil {
				phaseWrites++
			}
			return err
		}

		// Stage 2.0: Small catalog diff or atomic regroup move.
		if hasPendingCatalogWrites {
			var refs []string
			if err := writePhaseChunk(func(phaseTx *sql.Tx, enableBulk func() error) (bool, bool, error) {
				if err := enableBulk(); err != nil {
					return false, false, err
				}
				if err := writeUnionSeriesChanges(ctx, phaseTx, unionLibraryID, newSeriesChanges); err != nil {
					return false, false, err
				}
				if _, err := writeUnionBookChanges(ctx, phaseTx, unionLibraryID, now, bundleBooks(newSeriesChanges), false); err != nil {
					return false, false, err
				}
				if err := writeUnionSeriesChanges(ctx, phaseTx, unionLibraryID, seriesChanges); err != nil {
					return false, false, err
				}
				progChanged, err := writeUnionBookChanges(ctx, phaseTx, unionLibraryID, now, bookChanges, false)
				if err != nil {
					return false, false, err
				}
				if len(bookMoves) > 0 {
					if err := moveUnionRegroupState(ctx, phaseTx, bookMoves, seriesMoves); err != nil {
						return false, false, err
					}
					progChanged = true
				}
				if len(regroupLineage) > 0 {
					inherited, err := inheritUnionMetadataTx(ctx, phaseTx, unionLibraryID, now, enableBulk)
					if err != nil {
						return false, false, err
					}
					inheritedMeta += inherited
					if err := propagateUnionRegroupNSFW(ctx, phaseTx, regroupLineage); err != nil {
						return false, false, err
					}
				}
				refs, err = s.deleteUnionCatalogRows(ctx, phaseTx, bookIDsToDelete, seriesIDsToDelete)
				if err != nil {
					return false, false, err
				}
				return true, progChanged, nil
			}); err != nil {
				return err
			}
			coverRefs = append(coverRefs, refs...)
			s.invalidateArchiveIndexStats()
		}

		// Stage 2.1: Chunked series_metadata inheritance & NSFW propagation (including volume NSFW fallback).
		if len(regroupLineage) == 0 {
			needSeriesIDs, err := queryUnionSeriesNeedingMetadata(ctx, conn, unionLibraryID)
			if err != nil {
				return err
			}
			for chunk := range slices.Chunk(needSeriesIDs, unionPhase2ChunkSize) {
				var chunkInherited int
				if err := writePhaseChunk(func(phaseTx *sql.Tx, enableBulk func() error) (bool, bool, error) {
					count, nsfwUpdated, err := inheritUnionMetadataForSeriesTxWithNSFW(ctx, phaseTx, unionLibraryID, now, chunk, enableBulk)
					if err != nil {
						return false, false, err
					}
					chunkInherited = count
					return count > 0 || nsfwUpdated > 0, false, nil
				}); err != nil {
					return err
				}
				inheritedMeta += chunkInherited
			}
		}
		stats.InheritedMetadata = inheritedMeta

		// Stage 2.2: Chunked sparse source bindings & cover candidates inheritance.
		if err := inheritUnionBindingsAndCoversChunked(ctx, conn, unionLibraryID, writePhaseChunk); err != nil {
			return err
		}

		// Stage 2.3: Chunked reading progress & page progress inheritance (newer updated_at, tombstone-safe).
		inheritedProg, err := inheritUnionProgressChunked(ctx, conn, unionLibraryID, writePhaseChunk)
		if err != nil {
			return err
		}
		stats.InheritedProgress = inheritedProg

		// Stage 2.4: Chunked zip_indexes inheritance using union book version.
		zipCopied, err := syncUnionZipIndexesChunked(ctx, conn, unionLibraryID, writePhaseChunk)
		if err != nil {
			return err
		}
		if zipCopied > 0 {
			anyZipCopied = true
			s.invalidateArchiveIndexStats()
		}

		// Stage 2.5: Chunked book_metadata inheritance from dirty queue.
		bookMetaUpdated, err := inheritUnionBookMetadataChunked(ctx, conn, unionLibraryID, now, winningSrcChangedIDs, writePhaseChunk)
		if err != nil {
			return err
		}
		if bookMetaUpdated > 0 {
			anyBookMetaUpdated = true
		}

		// Stage 2.6: Migrate collections/readlists and publish final refresh status.
		var migCol, migRL int
		if err := writePhaseChunk(func(phaseTx *sql.Tx, _ func() error) (bool, bool, error) {
			var err error
			migCol, migRL, err = migrateCollectionsAndReadListsTx(ctx, phaseTx, unionLibraryID)
			if err != nil {
				return false, false, err
			}
			if _, err := phaseTx.ExecContext(ctx, `
UPDATE libraries
SET last_scan_status='success',last_scan_completed_at=?,last_scan_error='',updated_at=?
WHERE id=?`, now, now, unionLibraryID); err != nil {
				return false, false, err
			}
			modeChanged, err := syncUnionOneShotRule(ctx, phaseTx, unionLib)
			if err != nil {
				return false, false, err
			}
			return modeChanged, false, nil
		}); err != nil {
			return err
		}
		stats.MigratedCollections = migCol
		stats.MigratedReadLists = migRL

		if anyCatalogMutated || anyZipCopied {
			s.invalidateArchiveIndexStats()
		}
		if !wroteIncrementalChunks && (anyBookMetaUpdated || anyCatalogMutated) {
			s.NotifyBookSearchDirty()
		}
		return nil
	}

	if totalCatalogOps > unionBulkCacheBoostOps {
		// Large union catalog writes run on an isolated ephemeral heavy-task
		// connection so resident Store.db pooled connections stay locked at
		// defaultSQLiteCacheSizeKB (-16384 KiB).
		if err := s.withHeavyTaskConn(ctx, heavyTaskConnOptions{}, runOwnedWritePhases); err != nil {
			return UnionRefreshStats{}, err
		}
	} else {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return UnionRefreshStats{}, err
		}
		err = runOwnedWritePhases(conn)
		_ = conn.Close()
		if err != nil {
			return UnionRefreshStats{}, err
		}
	}
	return stats, nil
}

func syncUnionOneShotRule(ctx context.Context, tx *sql.Tx, union Library) (bool, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT m.one_shot,m.oneshots_directory
FROM union_layers ul JOIN libraries m ON m.id=ul.member_library_id
WHERE ul.union_library_id=? ORDER BY ul.priority`, union.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var first Library
	haveRule, mixedRule := false, false
	for rows.Next() {
		var member Library
		if err := rows.Scan(&member.OneShot, &member.OneshotsDirectory); err != nil {
			return false, err
		}
		if !haveRule {
			first, haveRule = member, true
		} else {
			mixedRule = mixedRule || !sameOneShotRule(first, member)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	dir := strings.TrimSpace(first.OneshotsDirectory)
	if mixedRule {
		// Historical mixed unions have no library-wide One-Shot rule.
		first.OneShot, dir = false, ""
	}
	if !haveRule || (first.OneShot == union.OneShot && dir == union.OneshotsDirectory) {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE libraries SET one_shot=?,oneshots_directory=? WHERE id=?`, first.OneShot, dir, union.ID)
	return err == nil, err
}

func inheritUnionMetadataTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	enableBulk func() error,
) (int, error) {
	count, _, err := inheritUnionMetadataForSeriesTxWithNSFW(ctx, tx, unionLibraryID, now, nil, enableBulk)
	return count, err
}

func inheritUnionMetadataTxWithNSFW(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	enableBulk func() error,
) (int, int, error) {
	return inheritUnionMetadataForSeriesTxWithNSFW(ctx, tx, unionLibraryID, now, nil, enableBulk)
}

func inheritUnionMetadataForSeriesTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	seriesIDs []string,
	enableBulk func() error,
) (int, error) {
	count, _, err := inheritUnionMetadataForSeriesTxWithNSFW(ctx, tx, unionLibraryID, now, seriesIDs, enableBulk)
	return count, err
}

func queryUnionSeriesNeedingMetadata(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
SELECT id FROM (
  SELECT us.id
  FROM series us
  LEFT JOIN series_metadata um ON um.series_id=us.id
  WHERE us.library_id=? AND um.series_id IS NULL
    AND (
      EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN series_metadata ssm ON ssm.series_id=uss.source_series_id
        WHERE uss.union_series_id=us.id
      )
      OR EXISTS (
        SELECT 1 FROM union_series_sources uss
        JOIN books b ON b.series_id=uss.source_series_id
        JOIN book_metadata bm ON bm.book_id=b.id
        WHERE uss.union_series_id=us.id AND bm.bgm_is_nsfw=1
      )
    )
  UNION
  SELECT us.id
  FROM series_metadata ssm
  CROSS JOIN union_series_sources uss ON uss.source_series_id=ssm.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
  CROSS JOIN series_metadata um ON um.series_id=us.id
  WHERE ssm.is_nsfw=1 AND um.nsfw_lock=0 AND um.is_nsfw=0
  UNION
  SELECT us.id
  FROM book_metadata bm
  CROSS JOIN books b ON b.id=bm.book_id
  CROSS JOIN union_series_sources uss ON uss.source_series_id=b.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
  CROSS JOIN series_metadata um ON um.series_id=us.id
  WHERE bm.bgm_is_nsfw=1 AND um.nsfw_lock=0 AND um.is_nsfw=0
)
ORDER BY id`, unionLibraryID, unionLibraryID, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		ids = append(ids, sid)
	}
	return ids, rows.Err()
}

func inheritUnionMetadataForSeriesTxWithNSFW(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	seriesIDs []string,
	enableBulk func() error,
) (int, int, error) {
	filter := "us.library_id=?"
	args := []any{unionLibraryID}
	if len(seriesIDs) > 0 {
		ids, err := json.Marshal(seriesIDs)
		if err != nil {
			return 0, 0, err
		}
		filter += " AND us.id IN (SELECT value FROM json_each(?))"
		args = append(args, string(ids))
	}
	var hasMissing int
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM series us
  LEFT JOIN series_metadata um ON um.series_id=us.id
  WHERE `+filter+` AND um.series_id IS NULL
)`, args...).Scan(&hasMissing); err != nil {
		return 0, 0, err
	}
	// Conservatively propagate NSFW status from ANY backing source series (or any
	// volume with bgm_is_nsfw=1) to unlocked union metadata so a non-NSFW metadata
	// winner can never expose NSFW volumes from another source.
	nsfwWhere := `WHERE nsfw_lock=0 AND is_nsfw=0 AND series_id IN (
  SELECT us.id
  FROM series_metadata ssm
  CROSS JOIN union_series_sources uss ON uss.source_series_id=ssm.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id
  WHERE ssm.is_nsfw=1 AND ` + filter + `
  UNION
  SELECT us.id
  FROM book_metadata bm
  CROSS JOIN books b ON b.id=bm.book_id
  CROSS JOIN union_series_sources uss ON uss.source_series_id=b.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id
  WHERE bm.bgm_is_nsfw=1 AND ` + filter + `
)`
	nsfwFilterArgs := make([]any, 0, len(args)*2)
	nsfwFilterArgs = append(nsfwFilterArgs, args...)
	nsfwFilterArgs = append(nsfwFilterArgs, args...)
	var hasNSFWUpdate int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series_metadata `+nsfwWhere+`)`, nsfwFilterArgs...).Scan(&hasNSFWUpdate); err != nil {
		return 0, 0, err
	}
	var nsfwUpdated int64
	if hasNSFWUpdate != 0 {
		if err := enableBulk(); err != nil {
			return 0, 0, err
		}
		nsfwArgs := make([]any, 0, 1+len(nsfwFilterArgs))
		nsfwArgs = append(nsfwArgs, now)
		nsfwArgs = append(nsfwArgs, nsfwFilterArgs...)
		resNSFW, err := tx.ExecContext(ctx, `UPDATE series_metadata SET is_nsfw=1, updated_at=? `+nsfwWhere, nsfwArgs...)
		if err != nil {
			return 0, 0, err
		}
		nsfwUpdated, _ = resNSFW.RowsAffected()
	}
	if hasMissing == 0 {
		return 0, int(nsfwUpdated), nil
	}

	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE IF NOT EXISTS _fk115_union_meta_pick (
  union_series_id TEXT PRIMARY KEY,
  source_series_id TEXT NOT NULL
)`); err != nil {
		return 0, int(nsfwUpdated), err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp._fk115_union_meta_pick`); err != nil {
		return 0, int(nsfwUpdated), err
	}
	resPick, err := tx.ExecContext(ctx, `
INSERT INTO temp._fk115_union_meta_pick(union_series_id, source_series_id)
SELECT union_series_id, source_series_id FROM (
  SELECT uss.union_series_id, uss.source_series_id,
         ROW_NUMBER() OVER (
           PARTITION BY uss.union_series_id
           ORDER BY CASE
             WHEN sm.scrape_status='matched' THEN 0
             WHEN sm.ext_source_id<>'' AND sm.ext_entry_id<>'' THEN 0
             WHEN sm.title_lock=1 OR sm.summary_lock=1 THEN 1
             WHEN sm.scrape_status='ambiguous' THEN 2
             WHEN sm.title<>'' OR sm.summary<>'' THEN 3
             ELSE 4
           END ASC,
           uss.priority ASC
         ) AS rn
  FROM union_series_sources uss
  JOIN series us ON us.id=uss.union_series_id
  JOIN series_metadata sm ON sm.series_id=uss.source_series_id
  LEFT JOIN series_metadata um ON um.series_id=uss.union_series_id
  WHERE `+filter+` AND um.series_id IS NULL
) WHERE rn=1`, args...)
	if err != nil {
		return 0, int(nsfwUpdated), err
	}
	picked, _ := resPick.RowsAffected()
	if picked > 0 {
		if err := enableBulk(); err != nil {
			return 0, int(nsfwUpdated), err
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(
 series_id,bgm_subject_id,ext_source_id,ext_entry_id,ext_cover_url,ext_cover_path,match_origin,
 scrape_status,scrape_confidence,scrape_synced_at,scrape_candidates_json,
 cover_source,bgm_cover_url,bgm_cover_path,bgm_score,bgm_rank,
 status,status_lock,title,title_lock,title_sort,title_sort_lock,
 summary,summary_lock,reading_direction,reading_direction_lock,
 publisher,publisher_lock,age_rating,age_rating_lock,
 language,language_lock,total_book_count,total_book_count_lock,total_episode_count,
 release_date,release_date_lock,genres_json,genres_lock,
 tags_json,tags_lock,authors_json,authors_lock,
 alternate_titles_json,alternate_titles_lock,links_json,links_lock,
 sharing_labels_json,sharing_labels_lock,is_nsfw,nsfw_lock,updated_at,reading_direction_inferred,title_source_projection
)
SELECT
 p.union_series_id,sm.bgm_subject_id,sm.ext_source_id,sm.ext_entry_id,sm.ext_cover_url,sm.ext_cover_path,sm.match_origin,
 sm.scrape_status,sm.scrape_confidence,sm.scrape_synced_at,sm.scrape_candidates_json,
 sm.cover_source,sm.bgm_cover_url,sm.bgm_cover_path,sm.bgm_score,sm.bgm_rank,
 sm.status,sm.status_lock,sm.title,sm.title_lock,sm.title_sort,sm.title_sort_lock,
 sm.summary,sm.summary_lock,sm.reading_direction,sm.reading_direction_lock,
 sm.publisher,sm.publisher_lock,sm.age_rating,sm.age_rating_lock,
 sm.language,sm.language_lock,sm.total_book_count,sm.total_book_count_lock,sm.total_episode_count,
 sm.release_date,sm.release_date_lock,sm.genres_json,sm.genres_lock,
 sm.tags_json,sm.tags_lock,sm.authors_json,sm.authors_lock,
 sm.alternate_titles_json,sm.alternate_titles_lock,sm.links_json,sm.links_lock,
 sm.sharing_labels_json,sm.sharing_labels_lock,
 CASE WHEN EXISTS (
   SELECT 1 FROM union_series_sources uss
   JOIN series_metadata ssm ON ssm.series_id=uss.source_series_id
   WHERE uss.union_series_id=p.union_series_id AND ssm.is_nsfw=1
 ) OR EXISTS (
   SELECT 1 FROM union_series_sources uss
   JOIN books b ON b.series_id=uss.source_series_id
   JOIN book_metadata bm ON bm.book_id=b.id
   WHERE uss.union_series_id=p.union_series_id AND bm.bgm_is_nsfw=1
 ) THEN 1 ELSE sm.is_nsfw END,
 sm.nsfw_lock,?,sm.reading_direction_inferred,sm.title_source_projection
FROM temp._fk115_union_meta_pick p
JOIN series_metadata sm ON sm.series_id=p.source_series_id
ORDER BY p.union_series_id`, now); err != nil {
			return 0, int(nsfwUpdated), err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_genres(series_id,genre)
SELECT p.union_series_id,g.genre
FROM temp._fk115_union_meta_pick p
JOIN series_genres g ON g.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
			return 0, int(nsfwUpdated), err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_tags(series_id,tag)
SELECT p.union_series_id,t.tag
FROM temp._fk115_union_meta_pick p
JOIN series_tags t ON t.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
			return 0, int(nsfwUpdated), err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_authors(series_id,name,role)
SELECT p.union_series_id,a.name,a.role
FROM temp._fk115_union_meta_pick p
JOIN series_authors a ON a.series_id=p.source_series_id
ORDER BY p.union_series_id`); err != nil {
			return 0, int(nsfwUpdated), err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM temp._fk115_union_meta_pick`)
	}

	// Fallback: even if no physical source series had a series_metadata row yet,
	// ensure a union series containing any physical volume with bgm_is_nsfw=1 gets is_nsfw=1.
	stubFrom := `FROM book_metadata bm
CROSS JOIN books b ON b.id=bm.book_id
CROSS JOIN union_series_sources uss ON uss.source_series_id=b.series_id
CROSS JOIN series us ON us.id=uss.union_series_id
LEFT JOIN series_metadata um ON um.series_id=us.id
WHERE bm.bgm_is_nsfw=1 AND ` + filter + ` AND um.series_id IS NULL`
	var hasNSFWStub int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+stubFrom+`)`, args...).Scan(&hasNSFWStub); err != nil {
		return int(picked), int(nsfwUpdated), err
	}
	var nsfwStubs int64
	if hasNSFWStub != 0 {
		if err := enableBulk(); err != nil {
			return int(picked), int(nsfwUpdated), err
		}
		stubArgs := append([]any{now}, args...)
		resStubs, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw, updated_at)
SELECT DISTINCT us.id, 1, ? `+stubFrom, stubArgs...)
		if err != nil {
			return int(picked), int(nsfwUpdated), err
		}
		nsfwStubs, _ = resStubs.RowsAffected()
	}
	return int(picked), int(nsfwUpdated + nsfwStubs), nil
}

func queryUnionSeriesSourceBindingsToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]SeriesSourceBinding, error) {
	var hasAny int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series_source_bindings)`).Scan(&hasAny); err != nil || hasAny == 0 {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
SELECT union_series_id, source_id, entry_id, match_origin, confidence, source_generation, updated_at
FROM (
  SELECT uss.union_series_id, b.source_id, b.entry_id, b.match_origin, b.confidence, b.source_generation, b.updated_at,
         ROW_NUMBER() OVER (PARTITION BY uss.union_series_id, b.source_id ORDER BY uss.priority ASC) AS rn
  FROM series_source_bindings b
  CROSS JOIN union_series_sources uss ON uss.source_series_id=b.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
  LEFT JOIN series_source_bindings existing ON existing.series_id=us.id AND existing.source_id=b.source_id
  WHERE existing.series_id IS NULL
) WHERE rn=1
ORDER BY union_series_id, source_id`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesSourceBinding
	for rows.Next() {
		item, err := scanSeriesSourceBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func queryUnionSeriesCoverCandidatesToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]SeriesCoverCandidate, error) {
	var hasAny int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series_cover_candidates)`).Scan(&hasAny); err != nil || hasAny == 0 {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
SELECT union_series_id, source_id, entry_id, cover_kind, cover_ref, is_nsfw, nsfw_known, rank_order, source_generation, updated_at
FROM (
  SELECT uss.union_series_id, c.source_id, c.entry_id, c.cover_kind, c.cover_ref, c.is_nsfw, c.nsfw_known, c.rank_order, c.source_generation, c.updated_at,
         ROW_NUMBER() OVER (PARTITION BY uss.union_series_id, c.source_id ORDER BY uss.priority ASC) AS rn
  FROM series_cover_candidates c
  CROSS JOIN union_series_sources uss ON uss.source_series_id=c.series_id
  CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
  LEFT JOIN series_cover_candidates existing ON existing.series_id=us.id AND existing.source_id=c.source_id
  WHERE existing.series_id IS NULL
) WHERE rn=1
ORDER BY union_series_id, source_id`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesCoverCandidate
	for rows.Next() {
		item, err := scanSeriesCoverCandidate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func queryUnionBookSourceBindingsToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]BookSourceBinding, error) {
	var hasAny int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM book_source_bindings)`).Scan(&hasAny); err != nil || hasAny == 0 {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
SELECT union_book_id, source_id, series_entry_id, entry_id, match_origin, confidence, source_generation, updated_at
FROM (
  SELECT ubs.union_book_id, b.source_id, b.series_entry_id, b.entry_id, b.match_origin, b.confidence, b.source_generation, b.updated_at,
         ROW_NUMBER() OVER (PARTITION BY ubs.union_book_id, b.source_id ORDER BY ubs.priority ASC) AS rn
  FROM book_source_bindings b
  CROSS JOIN union_book_sources ubs ON ubs.source_book_id=b.book_id
  CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
  LEFT JOIN book_source_bindings existing ON existing.book_id=ub.id AND existing.source_id=b.source_id
  WHERE existing.book_id IS NULL
) WHERE rn=1
ORDER BY union_book_id, source_id`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookSourceBinding
	for rows.Next() {
		item, err := scanBookSourceBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func queryUnionBookCoverCandidatesToInherit(ctx context.Context, q catalogQuerier, unionLibraryID string) ([]BookCoverCandidate, error) {
	var hasAny int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM book_cover_candidates)`).Scan(&hasAny); err != nil || hasAny == 0 {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
SELECT union_book_id, source_id, series_entry_id, entry_id, cover_kind, cover_ref, is_nsfw, nsfw_known, rank_order, source_generation, updated_at
FROM (
  SELECT ubs.union_book_id, c.source_id, c.series_entry_id, c.entry_id, c.cover_kind, c.cover_ref, c.is_nsfw, c.nsfw_known, c.rank_order, c.source_generation, c.updated_at,
         ROW_NUMBER() OVER (PARTITION BY ubs.union_book_id, c.source_id ORDER BY ubs.priority ASC) AS rn
  FROM book_cover_candidates c
  CROSS JOIN union_book_sources ubs ON ubs.source_book_id=c.book_id
  CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
  LEFT JOIN book_cover_candidates existing ON existing.book_id=ub.id AND existing.source_id=c.source_id
  WHERE existing.book_id IS NULL
) WHERE rn=1
ORDER BY union_book_id, source_id`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookCoverCandidate
	for rows.Next() {
		item, err := scanBookCoverCandidate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func insertUnionSeriesSourceBindingsTx(ctx context.Context, tx *sql.Tx, rows []SeriesSourceBinding) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO series_source_bindings(`+seriesSourceBindingColumns+`)
VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.SeriesID, r.SourceID, r.EntryID, r.MatchOrigin, r.Confidence, r.SourceGeneration, r.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

func insertUnionSeriesCoverCandidatesTx(ctx context.Context, tx *sql.Tx, rows []SeriesCoverCandidate) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO series_cover_candidates(`+seriesCoverCandidateColumns+`)
VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.SeriesID, r.SourceID, r.EntryID, r.CoverKind, r.CoverRef, r.IsNSFW, r.NSFWKnown, r.RankOrder, r.SourceGeneration, r.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

func insertUnionBookSourceBindingsTx(ctx context.Context, tx *sql.Tx, rows []BookSourceBinding) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO book_source_bindings(`+bookSourceBindingColumns+`)
VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.BookID, r.SourceID, r.SeriesEntryID, r.EntryID, r.MatchOrigin, r.Confidence, r.SourceGeneration, r.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

func insertUnionBookCoverCandidatesTx(ctx context.Context, tx *sql.Tx, rows []BookCoverCandidate) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO book_cover_candidates(`+bookCoverCandidateColumns+`)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.BookID, r.SourceID, r.SeriesEntryID, r.EntryID, r.CoverKind, r.CoverRef, r.IsNSFW, r.NSFWKnown, r.RankOrder, r.SourceGeneration, r.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

func inheritUnionBindingsAndCoversTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID string,
	enableBulk func() error,
) (int, error) {
	sBindings, err := queryUnionSeriesSourceBindingsToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, err
	}
	sCovers, err := queryUnionSeriesCoverCandidatesToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, err
	}
	bBindings, err := queryUnionBookSourceBindingsToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, err
	}
	bCovers, err := queryUnionBookCoverCandidatesToInherit(ctx, tx, unionLibraryID)
	if err != nil {
		return 0, err
	}
	if len(sBindings)+len(sCovers)+len(bBindings)+len(bCovers) == 0 {
		return 0, nil
	}
	if len(sCovers)+len(bCovers) > 0 {
		if err := enableBulk(); err != nil {
			return 0, err
		}
	}
	if err := insertUnionSeriesSourceBindingsTx(ctx, tx, sBindings); err != nil {
		return 0, err
	}
	if err := insertUnionSeriesCoverCandidatesTx(ctx, tx, sCovers); err != nil {
		return 0, err
	}
	if err := insertUnionBookSourceBindingsTx(ctx, tx, bBindings); err != nil {
		return 0, err
	}
	if err := insertUnionBookCoverCandidatesTx(ctx, tx, bCovers); err != nil {
		return 0, err
	}
	return len(sCovers) + len(bCovers), nil
}

func inheritUnionBindingsAndCoversChunked(
	ctx context.Context,
	q catalogQuerier,
	unionLibraryID string,
	writePhaseChunk func(func(*sql.Tx, func() error) (bool, bool, error)) error,
) error {
	sBindings, err := queryUnionSeriesSourceBindingsToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(sBindings, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, _ func() error) (bool, bool, error) {
			return false, false, insertUnionSeriesSourceBindingsTx(ctx, tx, chunk)
		}); err != nil {
			return err
		}
	}
	sCovers, err := queryUnionSeriesCoverCandidatesToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(sCovers, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			if err := enableBulk(); err != nil {
				return false, false, err
			}
			return true, false, insertUnionSeriesCoverCandidatesTx(ctx, tx, chunk)
		}); err != nil {
			return err
		}
	}
	bBindings, err := queryUnionBookSourceBindingsToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(bBindings, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, _ func() error) (bool, bool, error) {
			return false, false, insertUnionBookSourceBindingsTx(ctx, tx, chunk)
		}); err != nil {
			return err
		}
	}
	bCovers, err := queryUnionBookCoverCandidatesToInherit(ctx, q, unionLibraryID)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(bCovers, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			if err := enableBulk(); err != nil {
				return false, false, err
			}
			return true, false, insertUnionBookCoverCandidatesTx(ctx, tx, chunk)
		}); err != nil {
			return err
		}
	}
	return nil
}

type unionReadProgressRow struct {
	userID, bookID, seriesID string
	completed                int
	page                     sql.NullInt64
	readDate, completedAt    sql.NullString
	updatedAt                string
}

type unionPageProgressRow struct {
	userID, bookID, seriesID string
	lastLoaded, maxLoaded    int
	pageCount                int
	updatedAt                string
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
	return len(chosen), len(pageChosen), nil
}

func inheritUnionProgressChunked(
	ctx context.Context,
	q catalogQuerier,
	unionLibraryID string,
	writePhaseChunk func(func(*sql.Tx, func() error) (bool, bool, error)) error,
) (int, error) {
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
		return len(chosen), err
	}
	for chunk := range slices.Chunk(pageChosen, unionPhase2ChunkSize) {
		if err := writePhaseChunk(func(tx *sql.Tx, _ func() error) (bool, bool, error) {
			return false, false, writeUnionPageProgressTx(ctx, tx, chunk)
		}); err != nil {
			return len(chosen), err
		}
	}
	return len(chosen), nil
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

type unionSourceBookMeta struct {
	priority int
	isActive bool
	meta     BookMetadata
}

// Seed legacy mappings once, on refresh of their own library. After that,
// source and mapping triggers enqueue just the books affected by each write.
func seedUnionBookMetadataDirtyTx(ctx context.Context, tx *sql.Tx, libraryID string) error {
	res, err := tx.ExecContext(ctx, `
UPDATE libraries SET union_book_metadata_initialized=1
WHERE id=? AND union_book_metadata_initialized=0`, libraryID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT OR IGNORE INTO union_book_metadata_dirty(library_id,book_id)
SELECT ub.library_id,ub.id FROM books ub
WHERE ub.library_id=? AND EXISTS (
 SELECT 1 FROM union_book_sources ubs CROSS JOIN book_metadata sbm ON sbm.book_id=ubs.source_book_id
 WHERE ubs.union_book_id=ub.id
)`, libraryID)
	return err
}

const unionBookMetadataDirtySources = `
FROM union_book_metadata_dirty d
CROSS JOIN union_book_sources ubs ON ubs.union_book_id=d.book_id
CROSS JOIN book_metadata sbm ON sbm.book_id=ubs.source_book_id
WHERE d.library_id=?`

func inheritUnionBookMetadataChunked(
	ctx context.Context,
	q catalogQuerier,
	unionLibraryID, now string,
	winningSrcChangedIDs []string,
	writePhaseChunk func(func(*sql.Tx, func() error) (bool, bool, error)) error,
) (int, error) {
	var initialized int
	if err := q.QueryRowContext(ctx, `SELECT union_book_metadata_initialized FROM libraries WHERE id=?`, unionLibraryID).Scan(&initialized); err != nil {
		return 0, err
	}
	if initialized == 0 {
		if err := writePhaseChunk(func(tx *sql.Tx, _ func() error) (bool, bool, error) {
			return false, false, seedUnionBookMetadataDirtyTx(ctx, tx, unionLibraryID)
		}); err != nil {
			return 0, err
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT book_id FROM union_book_metadata_dirty WHERE library_id=? ORDER BY book_id`, unionLibraryID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	seen := make(map[string]struct{})
	var allIDs []string
	for rows.Next() {
		var bid string
		if err := rows.Scan(&bid); err != nil {
			return 0, err
		}
		seen[bid] = struct{}{}
		allIDs = append(allIDs, bid)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	_ = rows.Close()
	winningSet := make(map[string]bool, len(winningSrcChangedIDs))
	for _, bid := range winningSrcChangedIDs {
		winningSet[bid] = true
		if _, ok := seen[bid]; !ok {
			seen[bid] = struct{}{}
			allIDs = append(allIDs, bid)
		}
	}
	if len(allIDs) == 0 {
		return 0, nil
	}
	slices.Sort(allIDs)
	totalUpdated := 0
	for chunk := range slices.Chunk(allIDs, unionPhase2ChunkSize) {
		var chunkWinning []string
		for _, bid := range chunk {
			if winningSet[bid] {
				chunkWinning = append(chunkWinning, bid)
			}
		}
		var updated int
		if err := writePhaseChunk(func(tx *sql.Tx, enableBulk func() error) (bool, bool, error) {
			var visibleChanged bool
			var err error
			updated, visibleChanged, err = inheritUnionBookMetadataTx(ctx, tx, unionLibraryID, now, chunkWinning, chunk, enableBulk)
			if err != nil {
				return false, false, err
			}
			return visibleChanged, false, nil
		}); err != nil {
			return totalUpdated, err
		}
		totalUpdated += updated
	}
	return totalUpdated, nil
}

func inheritUnionBookMetadataTx(
	ctx context.Context,
	tx *sql.Tx,
	unionLibraryID, now string,
	winningSrcChangedIDs []string,
	bookIDFilter []string,
	enableBulk func() error,
) (int, bool, error) {
	if len(bookIDFilter) == 0 {
		if err := seedUnionBookMetadataDirtyTx(ctx, tx, unionLibraryID); err != nil {
			return 0, false, err
		}
	}
	dirtyFilter := ""
	queryArgs := []any{unionLibraryID}
	var filterJSON string
	if len(bookIDFilter) > 0 {
		raw, err := json.Marshal(bookIDFilter)
		if err != nil {
			return 0, false, err
		}
		filterJSON = string(raw)
		dirtyFilter = " AND d.book_id IN (SELECT value FROM json_each(?))"
		queryArgs = append(queryArgs, filterJSON)
	}
	//nolint:gosec // G202: column list, join clause, and optional json_each filter are package-static SQL fragments
	rows, err := tx.QueryContext(ctx, `
SELECT
 d.book_id,ubs.priority,
 CASE WHEN ubs.priority = (
   SELECT MIN(u2.priority) FROM union_book_sources u2 WHERE u2.union_book_id=d.book_id
 ) THEN 1 ELSE 0 END AS is_active,
`+qualifyMetadataColumns("sbm", bookMetadataColumns)+unionBookMetadataDirtySources+dirtyFilter+` ORDER BY d.book_id`, queryArgs...)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	candidates := make(map[string][]unionSourceBookMeta)
	var unionBookIDs []string
	for rows.Next() {
		var unionBookID string
		var priority int
		var isActive bool
		m, err := scanBookMetadata(rows, &unionBookID, &priority, &isActive)
		if err != nil {
			return 0, false, err
		}
		if _, seen := candidates[unionBookID]; !seen {
			unionBookIDs = append(unionBookIDs, unionBookID)
		}
		candidates[unionBookID] = append(candidates[unionBookID], unionSourceBookMeta{
			priority: priority,
			isActive: isActive,
			meta:     m,
		})
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	_ = rows.Close()

	winningChanged := make(map[string]bool, len(winningSrcChangedIDs))
	for _, id := range winningSrcChangedIDs {
		winningChanged[id] = true
	}
	winnerRows, err := tx.QueryContext(ctx, `
SELECT d.book_id FROM union_book_metadata_dirty d
LEFT JOIN union_book_sources w ON w.union_book_id=d.book_id AND w.priority=(
 SELECT min(priority) FROM union_book_sources WHERE union_book_id=d.book_id
)
WHERE d.library_id=?`+dirtyFilter+` AND d.previous_source IS NOT NULL
AND (w.source_book_id IS NOT d.previous_source OR w.source_size IS NOT d.previous_size)`, queryArgs...)
	if err != nil {
		return 0, false, err
	}
	defer winnerRows.Close()
	for winnerRows.Next() {
		var id string
		if err := winnerRows.Scan(&id); err != nil {
			return 0, false, err
		}
		winningChanged[id] = true
	}
	err = winnerRows.Err()
	_ = winnerRows.Close()
	if err != nil {
		return 0, false, err
	}
	var missingWinningIDs []string
	for id := range winningChanged {
		if _, hasCand := candidates[id]; !hasCand {
			missingWinningIDs = append(missingWinningIDs, id)
		}
	}

	existing := make(map[string]BookMetadata, len(unionBookIDs))
	for _, chunk := range chunkStrings(unionBookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, idVal := range chunk {
			args[i] = idVal
		}
		if err := func() error {
			eRows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer eRows.Close()
			for eRows.Next() {
				m, err := scanBookMetadata(eRows)
				if err != nil {
					return err
				}
				existing[m.BookID] = m
			}
			return eRows.Err()
		}(); err != nil {
			return 0, false, err
		}
	}

	var toUpsert []BookMetadata
	visibleChanged := false
	for _, unionBookID := range unionBookIDs {
		dst, exists := existing[unionBookID]
		if !exists {
			dst = BookMetadata{BookID: unionBookID, CoverSource: CoverSourceAuto}
		}
		sources := candidates[unionBookID]
		slices.SortFunc(sources, func(a, b unionSourceBookMeta) int { return a.priority - b.priority })
		before := dst
		if mergeUnionBookMetadata(&dst, exists, sources, winningChanged[unionBookID]) {
			toUpsert = append(toUpsert, dst)
			// These fields control inheritance and parsing, outside the display projection.
			before.ComicInfoVersion, before.ComicInfoStatus = dst.ComicInfoVersion, dst.ComicInfoStatus
			before.MatchOrigin = dst.MatchOrigin
			visibleChanged = visibleChanged || !reflect.DeepEqual(before, dst)
		}
	}

	updatedCount := 0
	if len(toUpsert) > 0 {
		if err := enableBulk(); err != nil {
			return 0, false, err
		}
		stmt, err := tx.PrepareContext(ctx, upsertBookMetadataSQL)
		if err != nil {
			return 0, false, err
		}
		defer stmt.Close()
		for _, m := range toUpsert {
			if err := execBookMetadataUpsert(ctx, stmt, m, now); err != nil {
				return 0, false, err
			}
			updatedCount++
		}
	}

	if len(missingWinningIDs) > 0 {
		for _, chunk := range chunkStrings(missingWinningIDs, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, now)
			for _, idVal := range chunk {
				args = append(args, idVal)
			}
			res, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE book_metadata
SET comicinfo_version='',comicinfo_status='',updated_at=?
WHERE (comicinfo_version<>'' OR comicinfo_status<>'') AND book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return 0, false, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				updatedCount += int(n)
			}
		}
	}
	if len(bookIDFilter) > 0 {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM union_book_metadata_dirty
WHERE library_id=? AND book_id IN (SELECT value FROM json_each(?))`, unionLibraryID, filterJSON); err != nil {
			return 0, false, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM union_book_metadata_dirty WHERE library_id=?`, unionLibraryID); err != nil {
			return 0, false, err
		}
	}
	return updatedCount, visibleChanged, nil
}

func mergeUnionBookList[T any](
	dst *[]T,
	src []T,
	dstLock *bool,
	srcLock, exists bool,
	dstOverrides *int,
	srcOverrides, overrideBit int,
) bool {
	if *dstLock || len(*dst) != 0 || *dstOverrides&overrideBit != 0 {
		return false
	}
	changed := false
	if len(src) > 0 {
		*dst = slices.Clone(src)
		*dstOverrides |= overrideBit
		changed = true
	} else if srcOverrides&overrideBit != 0 {
		*dstOverrides |= overrideBit
		changed = true
	}
	if !exists && srcLock {
		*dstLock = true
		changed = true
	}
	return changed
}

func mergeUnionBookMetadata(dst *BookMetadata, exists bool, srcs []unionSourceBookMeta, winningChanged bool) bool {
	changed := false
	activeSeen := false
	for _, entry := range srcs {
		src := entry.meta
		for _, f := range []struct {
			dstVal      *string
			srcVal      string
			dstLock     *bool
			srcLock     bool
			overrideBit int
		}{
			{&dst.Title, src.Title, &dst.TitleLock, src.TitleLock, bookTitleOverride},
			{&dst.Summary, src.Summary, &dst.SummaryLock, src.SummaryLock, bookSummaryOverride},
			{&dst.Number, src.Number, &dst.NumberLock, src.NumberLock, bookNumberOverride},
			{&dst.ReleaseDate, src.ReleaseDate, &dst.ReleaseDateLock, src.ReleaseDateLock, bookReleaseDateOverride},
			{&dst.ISBN, src.ISBN, &dst.ISBNLock, src.ISBNLock, bookISBNOverride},
		} {
			if !*f.dstLock && dst.explicitEmpty&f.overrideBit == 0 && *f.dstVal == "" {
				if f.srcVal != "" {
					*f.dstVal = f.srcVal
					changed = true
				} else if src.explicitEmpty&f.overrideBit != 0 {
					dst.explicitEmpty |= f.overrideBit
					changed = true
				}
				if !exists && f.srcLock {
					*f.dstLock = true
					changed = true
				}
			}
		}
		if !dst.NumberSortLock && dst.NumberSort == nil {
			if src.NumberSort != nil {
				v := *src.NumberSort
				dst.NumberSort = &v
				changed = true
			}
			if !exists && src.NumberSortLock {
				dst.NumberSortLock = true
				changed = true
			}
		}
		if mergeUnionBookList(&dst.Authors, src.Authors, &dst.AuthorsLock, src.AuthorsLock, exists, &dst.explicitEmpty, src.explicitEmpty, bookAuthorsOverride) {
			changed = true
		}
		if mergeUnionBookList(&dst.Tags, src.Tags, &dst.TagsLock, src.TagsLock, exists, &dst.explicitEmpty, src.explicitEmpty, bookTagsOverride) {
			changed = true
		}
		if mergeUnionBookList(&dst.Links, src.Links, &dst.LinksLock, src.LinksLock, exists, &dst.explicitEmpty, src.explicitEmpty, bookLinksOverride) {
			changed = true
		}
		if dst.SeriesGroup == "" && src.SeriesGroup != "" {
			dst.SeriesGroup = src.SeriesGroup
			changed = true
		}
		if dst.StoryArc == "" && src.StoryArc != "" {
			dst.StoryArc = src.StoryArc
			changed = true
		}
		if dst.StoryArcNumber == "" && src.StoryArcNumber != "" {
			dst.StoryArcNumber = src.StoryArcNumber
			changed = true
		}
		if dst.BgmSubjectID == 0 && src.BgmSubjectID > 0 && !ProtectedBookMatch(dst.MatchOrigin) {
			dst.BgmSubjectID = src.BgmSubjectID
			dst.BgmCoverURL = src.BgmCoverURL
			dst.BgmCoverPath = src.BgmCoverPath
			dst.BgmIsNSFW = src.BgmIsNSFW
			changed = true
		}
		if dst.ExtSourceID == "" && dst.ExtEntryID == "" && (src.ExtSourceID != "" || src.ExtEntryID != "") &&
			dst.MatchOrigin != "manual" && dst.MatchOrigin != "agent" {
			dst.ExtSourceID = src.ExtSourceID
			dst.ExtEntryID = src.ExtEntryID
			dst.ExtCoverURL = src.ExtCoverURL
			dst.ExtCoverPath = src.ExtCoverPath
			changed = true
		}
		if dst.MatchOrigin == "" && src.MatchOrigin != "" && (dst.BgmSubjectID > 0 || dst.ExtEntryID != "" || !exists) {
			dst.MatchOrigin = src.MatchOrigin
			changed = true
		}
		if dst.CustomCoverPath == "" && dst.CustomCoverURL == "" && (src.CustomCoverPath != "" || src.CustomCoverURL != "") {
			dst.CustomCoverPath = src.CustomCoverPath
			dst.CustomCoverURL = src.CustomCoverURL
			if dst.CoverSource == CoverSourceAuto && src.CoverSource == "custom" {
				dst.CoverSource = "custom"
			}
			changed = true
		}
		if !exists && src.CoverSource != "" && dst.CoverSource == CoverSourceAuto && src.CoverSource != CoverSourceAuto {
			dst.CoverSource = src.CoverSource
			changed = true
		}
		if entry.isActive {
			activeSeen = true
			if (dst.ComicInfoVersion == "" && dst.ComicInfoStatus == "") || winningChanged {
				if dst.ComicInfoVersion != src.ComicInfoVersion || dst.ComicInfoStatus != src.ComicInfoStatus {
					dst.ComicInfoVersion = src.ComicInfoVersion
					dst.ComicInfoStatus = src.ComicInfoStatus
					changed = true
				}
			}
		}
	}
	if winningChanged && !activeSeen && (dst.ComicInfoVersion != "" || dst.ComicInfoStatus != "") {
		dst.ComicInfoVersion = ""
		dst.ComicInfoStatus = ""
		changed = true
	}
	return changed
}

func migrateCollectionsAndReadListsTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) (int, int, error) {
	var migCol, migRL int64
	var hasCol int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collection_series)`).Scan(&hasCol); err != nil {
		return 0, 0, err
	}
	if hasCol != 0 {
		affectedCols, err := queryAffectedCollectionIDsForUnionTx(ctx, tx, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		if len(affectedCols) > 0 {
			resColIns, err := tx.ExecContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position)
SELECT cs.collection_id, uss.union_series_id, MIN(cs.position)
FROM collection_series cs
CROSS JOIN union_series_sources uss ON uss.source_series_id=cs.series_id
CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
GROUP BY cs.collection_id, uss.union_series_id
ON CONFLICT(collection_id,series_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < collection_series.position`, unionLibraryID)
			if err != nil {
				return 0, 0, err
			}
			migCol, _ = resColIns.RowsAffected()
			if _, err := tx.ExecContext(ctx, `
DELETE FROM collection_series
WHERE series_id IN (
  SELECT uss.source_series_id FROM union_series_sources uss
  JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
			if err := compactCollectionPositionsTx(ctx, tx, affectedCols); err != nil {
				return 0, 0, err
			}
		}
	}

	var hasRL int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM readlist_books)`).Scan(&hasRL); err != nil {
		return 0, 0, err
	}
	if hasRL != 0 {
		affectedRLs, err := queryAffectedReadListIDsForUnionTx(ctx, tx, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		if len(affectedRLs) > 0 {
			resRLIns, err := tx.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position)
SELECT rb.readlist_id, ubs.union_book_id, MIN(rb.position)
FROM readlist_books rb
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=rb.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
GROUP BY rb.readlist_id, ubs.union_book_id
ON CONFLICT(readlist_id,book_id) DO UPDATE SET
  position=excluded.position
WHERE excluded.position < readlist_books.position`, unionLibraryID)
			if err != nil {
				return 0, 0, err
			}
			migRL, _ = resRLIns.RowsAffected()
			if _, err := tx.ExecContext(ctx, `
DELETE FROM readlist_books
WHERE book_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
			if err := compactReadListPositionsTx(ctx, tx, affectedRLs); err != nil {
				return 0, 0, err
			}
		}
	}

	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_device_dismissed_items WHERE item_type='comic')`).Scan(&hasDismissed); err != nil {
		return 0, 0, err
	}
	if hasDismissed != 0 {
		resIns, err := tx.ExecContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
SELECT dm.device_id,'comic',ubs.union_book_id,MAX(dm.dismissed_at)
FROM kobo_device_dismissed_items dm
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=dm.item_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
WHERE dm.item_type='comic'
GROUP BY dm.device_id, ubs.union_book_id
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
  dismissed_at=CASE WHEN excluded.dismissed_at > kobo_device_dismissed_items.dismissed_at
                    THEN excluded.dismissed_at ELSE kobo_device_dismissed_items.dismissed_at END`, unionLibraryID)
		if err != nil {
			return 0, 0, err
		}
		insRows, _ := resIns.RowsAffected()
		needDismissedDelete := insRows > 0
		if !needDismissedDelete {
			var hasSourceDismissed int
			if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM kobo_device_dismissed_items dm
  CROSS JOIN union_book_sources ubs ON ubs.source_book_id=dm.item_id
  CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
  WHERE dm.item_type='comic'
)`, unionLibraryID).Scan(&hasSourceDismissed); err != nil {
				return 0, 0, err
			}
			needDismissedDelete = hasSourceDismissed != 0
		}
		if needDismissedDelete {
			if _, err := tx.ExecContext(ctx, `
DELETE FROM kobo_device_dismissed_items
WHERE item_type='comic' AND item_id IN (
  SELECT ubs.source_book_id FROM union_book_sources ubs
  JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
)`, unionLibraryID); err != nil {
				return 0, 0, err
			}
		}
	}

	return int(migCol), int(migRL), nil
}

func queryAffectedCollectionIDsForUnionTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT cs.collection_id
FROM collection_series cs
CROSS JOIN union_series_sources uss ON uss.source_series_id=cs.series_id
CROSS JOIN series us ON us.id=uss.union_series_id AND us.library_id=?
ORDER BY cs.collection_id ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func queryAffectedReadListIDsForUnionTx(ctx context.Context, tx *sql.Tx, unionLibraryID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT rb.readlist_id
FROM readlist_books rb
CROSS JOIN union_book_sources ubs ON ubs.source_book_id=rb.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id AND ub.library_id=?
ORDER BY rb.readlist_id ASC`, unionLibraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func compactCollectionPositionsTx(ctx context.Context, tx *sql.Tx, collectionIDs []string) error {
	unique := cleanStringSliceCaseSensitive(collectionIDs)
	if len(unique) == 0 {
		return nil
	}
	slices.Sort(unique)
	type rowItem struct {
		seriesID string
		pos      int
	}
	byCol := make(map[string][]rowItem, len(unique))
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT collection_id, series_id, position
FROM collection_series
WHERE collection_id IN (?...)
ORDER BY collection_id ASC, position ASC, series_id ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var colID, sid string
				var pos int
				if err := rows.Scan(&colID, &sid, &pos); err != nil {
					return err
				}
				byCol[colID] = append(byCol[colID], rowItem{seriesID: sid, pos: pos})
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			stmt.Close()
		}
	}()
	for _, colID := range unique {
		for newPos, item := range byCol[colID] {
			if item.pos == newPos {
				continue
			}
			if stmt == nil {
				var err error
				stmt, err = tx.PrepareContext(ctx, `UPDATE collection_series SET position=? WHERE collection_id=? AND series_id=?`)
				if err != nil {
					return err
				}
			}
			if _, err := stmt.ExecContext(ctx, newPos, colID, item.seriesID); err != nil {
				return err
			}
		}
	}
	return nil
}

func compactReadListPositionsTx(ctx context.Context, tx *sql.Tx, readListIDs []string) error {
	unique := cleanStringSliceCaseSensitive(readListIDs)
	if len(unique) == 0 {
		return nil
	}
	slices.Sort(unique)
	type rowItem struct {
		bookID string
		pos    int
	}
	byRL := make(map[string][]rowItem, len(unique))
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT readlist_id, book_id, position
FROM readlist_books
WHERE readlist_id IN (?...)
ORDER BY readlist_id ASC, position ASC, book_id ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rlID, bid string
				var pos int
				if err := rows.Scan(&rlID, &bid, &pos); err != nil {
					return err
				}
				byRL[rlID] = append(byRL[rlID], rowItem{bookID: bid, pos: pos})
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			stmt.Close()
		}
	}()
	for _, rlID := range unique {
		for newPos, item := range byRL[rlID] {
			if item.pos == newPos {
				continue
			}
			if stmt == nil {
				var err error
				stmt, err = tx.PrepareContext(ctx, `UPDATE readlist_books SET position=? WHERE readlist_id=? AND book_id=?`)
				if err != nil {
					return err
				}
			}
			if _, err := stmt.ExecContext(ctx, newPos, rlID, item.bookID); err != nil {
				return err
			}
		}
	}
	return nil
}

// UnionBookSourceBooks resolves ordered physical replica Books (highest priority first)
// backing a materialized union book, plus their source metadata for UI display.
func (s *Store) UnionBookSourceBooks(ctx context.Context, unionBookID string) ([]Book, []UnionBookSource, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,coalesce(z.page_count,0),
 b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,
 ubs.priority,l.short_id,l.name,l.provider_type,coalesce(w.name,''),ubs.source_size
FROM union_book_sources ubs
JOIN books b ON b.id=ubs.source_book_id
JOIN libraries l ON l.id=ubs.source_library_id
LEFT JOIN webdav_accounts w ON w.id=l.webdav_account_id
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
			&b.EPUBModeOverride, &b.EPUBLayout, &b.EPUBLayoutVersion, &b.ReadingDirHint,
			&src.Priority, &src.SourceLibraryShortID, &src.SourceLibraryName, &src.ProviderType, &src.WebDAVAccountName, &src.SourceSize,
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
 l.name,l.provider_type,coalesce(w.name,'')
FROM union_series_sources uss
JOIN libraries l ON l.id=uss.source_library_id AND l.enabled=1
LEFT JOIN webdav_accounts w ON w.id=l.webdav_account_id
WHERE uss.union_series_id=?
ORDER BY uss.priority ASC`, unionSeriesID, func(rows *sql.Rows) (UnionSeriesSource, error) {
			var item UnionSeriesSource
			err := rows.Scan(&item.UnionSeriesID, &item.Priority, &item.SourceSeriesID, &item.SourceLibraryID, &item.SourceLibraryShortID,
				&item.SourceLibraryName, &item.ProviderType, &item.WebDAVAccountName)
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
 l.name,l.provider_type,coalesce(w.name,''),ubs.source_size
FROM union_book_sources ubs
JOIN libraries l ON l.id=ubs.source_library_id AND l.enabled=1
LEFT JOIN webdav_accounts w ON w.id=l.webdav_account_id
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
					&item.SourceLibraryName, &item.ProviderType, &item.WebDAVAccountName, &item.SourceSize); err != nil {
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

// UnionSeriesCoverFallback returns ordered physical source series IDs backing a union series
// so thumbnail.Service can reuse an already-extracted physical cover read-only without copying files.
func (s *Store) UnionSeriesCoverFallback(ctx context.Context, unionSeriesID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT uss.source_series_id FROM union_series_sources uss
JOIN libraries l ON l.id=uss.source_library_id AND l.enabled=1
WHERE uss.union_series_id=? ORDER BY uss.priority ASC`, unionSeriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// LookupSeriesByBangumiSubject returns all visible series matched to a Bangumi subject ID
// (respecting enabled libraries, union sub-library hiding, and ShowNSFW).
func (s *Store) LookupSeriesByBangumiSubject(ctx context.Context, subjectID int64) ([]BangumiMatch, error) {
	if subjectID <= 0 {
		return []BangumiMatch{}, nil
	}
	userID := UserIDFromContext(ctx)
	scope, hasScope := UserScopeFromContext(ctx)
	query := `
SELECT s.id, COALESCE(NULLIF(sm.title,''), s.name), s.name, s.library_id,
 l.name, l.provider_type, coalesce(w.name,''), s.books_count, ` + effectiveOneShotSQL + `,
 (SELECT count(*) FROM book_read_progress p INDEXED BY idx_book_read_progress_series
  WHERE p.user_id=? AND p.series_id=s.id AND p.completed=1)
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
JOIN libraries l ON l.id=s.library_id AND l.enabled=1
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN webdav_accounts w ON w.id=l.webdav_account_id
WHERE sm.bgm_subject_id=? AND ul.union_library_id IS NULL`
	if !s.ShowNSFW(ctx) {
		query += ` AND +sm.is_nsfw=0`
	}
	query += `
ORDER BY s.books_count DESC,
 CASE WHEN l.provider_type='union' THEN 0 ELSE 1 END ASC,
 l.name COLLATE NOCASE ASC, s.name COLLATE NOCASE ASC, s.id ASC`
	rows, err := s.db.QueryContext(ctx, query, userID, subjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BangumiMatch, 0)
	for rows.Next() {
		var item BangumiMatch
		var oneShotInt int
		if err := rows.Scan(
			&item.SeriesID, &item.Title, &item.OriginalName, &item.LibraryID,
			&item.LibraryName, &item.ProviderType, &item.WebDAVAccountName,
			&item.BooksCount, &oneShotInt, &item.BooksReadCount,
		); err != nil {
			return nil, err
		}
		if hasScope && !scope.DisplaysLibrary(item.LibraryID) {
			continue
		}
		item.ProviderType = (Library{ProviderType: item.ProviderType}).EffectiveProvider()
		item.OneShot = oneShotInt != 0
		item.URL = "/series/" + item.SeriesID
		out = append(out, item)
	}
	return out, rows.Err()
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func queryStringColumnTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var val string
		if err := rows.Scan(&val); err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, rows.Err()
}

func appendUniqueMapping(dst map[string][]string, seen map[string]map[string]struct{}, key, val string) {
	if key == "" || val == "" {
		return
	}
	perKey := seen[key]
	if perKey == nil {
		perKey = make(map[string]struct{})
		seen[key] = perKey
	}
	if _, dup := perKey[val]; dup {
		return
	}
	perKey[val] = struct{}{}
	dst[key] = append(dst[key], val)
}

// writebackUnionCatalogStateTx writes user-curated union state (collections,
// readlists, one_shot_override, locked metadata, manual/agent source bindings,
// and manual/imported cover candidates) back to backing physical sources before
// union series/books or union source mappings are deleted.
func writebackUnionCatalogStateTx(ctx context.Context, tx *sql.Tx, bookIDs, seriesIDs []string) error {
	uniqueSeries := cleanStringSliceCaseSensitive(seriesIDs)
	bookSet := make(map[string]struct{}, len(bookIDs))
	effectiveBooks := make([]string, 0, len(bookIDs))
	for _, bid := range bookIDs {
		if bid == "" {
			continue
		}
		if _, dup := bookSet[bid]; !dup {
			bookSet[bid] = struct{}{}
			effectiveBooks = append(effectiveBooks, bid)
		}
	}
	// Also capture any remaining books belonging to deleted union series so
	// cascade-deleted books never lose user state.
	if len(uniqueSeries) > 0 {
		for _, chunk := range chunkStrings(uniqueSeries, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id FROM books WHERE series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var bid string
					if err := rows.Scan(&bid); err != nil {
						return err
					}
					if bid != "" {
						if _, dup := bookSet[bid]; !dup {
							bookSet[bid] = struct{}{}
							effectiveBooks = append(effectiveBooks, bid)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
	}

	if len(uniqueSeries) > 0 {
		deletingSeries := make(map[string]struct{}, len(uniqueSeries))
		for _, sid := range uniqueSeries {
			deletingSeries[sid] = struct{}{}
		}
		seriesMapping := make(map[string][]string)
		seriesSeen := make(map[string]map[string]struct{})
		for _, chunk := range chunkStrings(uniqueSeries, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT union_series_id, source_series_id FROM union_series_sources WHERE union_series_id IN (?...) ORDER BY union_series_id, priority, source_series_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var uid, srcID string
					if err := rows.Scan(&uid, &srcID); err != nil {
						return err
					}
					appendUniqueMapping(seriesMapping, seriesSeen, uid, srcID)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if err := writebackUnionSeriesMappingsTx(ctx, tx, seriesMapping, seriesMapping, deletingSeries); err != nil {
			return err
		}
	}

	if len(effectiveBooks) > 0 {
		bookMapping := make(map[string][]string)
		bookSeen := make(map[string]map[string]struct{})
		for _, chunk := range chunkStrings(effectiveBooks, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT union_book_id, source_book_id FROM union_book_sources WHERE union_book_id IN (?...) ORDER BY union_book_id, priority, source_book_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var uid, srcID string
					if err := rows.Scan(&uid, &srcID); err != nil {
						return err
					}
					appendUniqueMapping(bookMapping, bookSeen, uid, srcID)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if err := writebackUnionBookMappingsTx(ctx, tx, bookMapping, bookMapping, bookSet); err != nil {
			return err
		}
	}
	return nil
}

func writebackDepartingUnionSeriesTx(ctx context.Context, tx *sql.Tx, changes []unionSeriesChange, sourceDeletes []string) error {
	if len(sourceDeletes) == 0 {
		return nil
	}
	newSources := make(map[string]map[string]struct{}, len(sourceDeletes))
	for _, change := range changes {
		if !change.replaceSources || change.insert {
			continue
		}
		set := make(map[string]struct{}, len(change.series.Sources))
		for _, src := range change.series.Sources {
			set[src.SeriesID] = struct{}{}
		}
		newSources[change.series.ID] = set
	}
	departing := make(map[string][]string)
	seen := make(map[string]map[string]struct{})
	allMapped := make(map[string][]string)
	allSeen := make(map[string]map[string]struct{})
	for _, chunk := range chunkStrings(sourceDeletes, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT union_series_id, source_series_id FROM union_series_sources WHERE union_series_id IN (?...) ORDER BY union_series_id, priority, source_series_id`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, srcID string
				if err := rows.Scan(&uid, &srcID); err != nil {
					return err
				}
				appendUniqueMapping(allMapped, allSeen, uid, srcID)
				if _, stillMapped := newSources[uid][srcID]; !stillMapped {
					appendUniqueMapping(departing, seen, uid, srcID)
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	for uid := range departing {
		for srcID := range newSources[uid] {
			appendUniqueMapping(allMapped, allSeen, uid, srcID)
		}
	}
	return writebackUnionSeriesMappingsTx(ctx, tx, departing, allMapped, nil)
}

func writebackDepartingUnionBooksTx(ctx context.Context, tx *sql.Tx, changes []unionBookChange, sourceDeletes []string) error {
	if len(sourceDeletes) == 0 {
		return nil
	}
	newSources := make(map[string]map[string]struct{}, len(sourceDeletes))
	for _, change := range changes {
		if !change.replaceSources || change.insert {
			continue
		}
		set := make(map[string]struct{}, len(change.Book.Sources))
		for _, src := range change.Book.Sources {
			set[src.BookID] = struct{}{}
		}
		newSources[change.Book.ID] = set
	}
	departing := make(map[string][]string)
	seen := make(map[string]map[string]struct{})
	allMapped := make(map[string][]string)
	allSeen := make(map[string]map[string]struct{})
	for _, chunk := range chunkStrings(sourceDeletes, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT union_book_id, source_book_id FROM union_book_sources WHERE union_book_id IN (?...) ORDER BY union_book_id, priority, source_book_id`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, srcID string
				if err := rows.Scan(&uid, &srcID); err != nil {
					return err
				}
				appendUniqueMapping(allMapped, allSeen, uid, srcID)
				if _, stillMapped := newSources[uid][srcID]; !stillMapped {
					appendUniqueMapping(departing, seen, uid, srcID)
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	for uid := range departing {
		for srcID := range newSources[uid] {
			appendUniqueMapping(allMapped, allSeen, uid, srcID)
		}
	}
	return writebackUnionBookMappingsTx(ctx, tx, departing, allMapped, nil)
}

type ownerLibraryPermissions struct {
	allLibraries map[string]bool
	allowedLibs  map[string]map[string]bool
}

func (p ownerLibraryPermissions) allows(userID, libraryID string) bool {
	if libraryID == "" {
		return false
	}
	if userID == "" || userID == PrimaryAdminUserID || p.allLibraries[userID] {
		return true
	}
	return p.allowedLibs[userID][libraryID]
}

func loadOwnerLibraryPermissionsTx(ctx context.Context, tx *sql.Tx, ownerIDs []string) (ownerLibraryPermissions, error) {
	perms := ownerLibraryPermissions{
		allLibraries: make(map[string]bool, len(ownerIDs)),
		allowedLibs:  make(map[string]map[string]bool),
	}
	uniqueOwners := cleanStringSliceCaseSensitive(ownerIDs)
	if len(uniqueOwners) == 0 {
		return perms, nil
	}
	slices.Sort(uniqueOwners)
	var restrictedOwners []string
	for _, chunk := range chunkStrings(uniqueOwners, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id, role, all_libraries FROM users WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, role string
				var allLibs int
				if err := rows.Scan(&id, &role, &allLibs); err != nil {
					return err
				}
				if strings.EqualFold(role, RoleAdmin) || allLibs != 0 {
					perms.allLibraries[id] = true
				} else {
					restrictedOwners = append(restrictedOwners, id)
				}
			}
			return rows.Err()
		}(); err != nil {
			return perms, err
		}
	}
	slices.Sort(restrictedOwners)
	for _, chunk := range chunkStrings(restrictedOwners, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT user_id, library_id FROM user_library_access WHERE user_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid, lid string
				if err := rows.Scan(&uid, &lid); err != nil {
					return err
				}
				m := perms.allowedLibs[uid]
				if m == nil {
					m = make(map[string]bool)
					perms.allowedLibs[uid] = m
				}
				m[lid] = true
			}
			return rows.Err()
		}(); err != nil {
			return perms, err
		}
	}
	return perms, nil
}

func writebackUnionSeriesMappingsTx(ctx context.Context, tx *sql.Tx, unionToDst map[string][]string, allMapped map[string][]string, deletingSeries map[string]struct{}) error {
	if len(unionToDst) == 0 {
		return nil
	}
	unionIDs := make([]string, 0, len(unionToDst))
	for uid := range unionToDst {
		unionIDs = append(unionIDs, uid)
	}
	slices.Sort(unionIDs)

	// 1. Collections (collection_series) with owner library permission filtering
	//    and deterministic contiguous position compaction.
	var hasCol int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collection_series)`).Scan(&hasCol); err != nil {
		return err
	}
	if hasCol != 0 {
		colOwner := make(map[string]string)
		var affectedCols []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT cs.collection_id, c.user_id
FROM collection_series cs
JOIN collections c ON c.id=cs.collection_id
WHERE cs.series_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var colID, ownerID string
					if err := rows.Scan(&colID, &ownerID); err != nil {
						return err
					}
					if _, seen := colOwner[colID]; !seen {
						colOwner[colID] = ownerID
						affectedCols = append(affectedCols, colID)
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(affectedCols) > 0 {
			slices.Sort(affectedCols)
			ownerIDs := make([]string, 0, len(affectedCols))
			for _, colID := range affectedCols {
				ownerIDs = append(ownerIDs, colOwner[colID])
			}
			perms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}

			seriesIDSet := make(map[string]struct{}, len(unionIDs)*2)
			allSeriesIDs := make([]string, 0, len(unionIDs)*2)
			for _, uid := range unionIDs {
				if _, dup := seriesIDSet[uid]; !dup {
					seriesIDSet[uid] = struct{}{}
					allSeriesIDs = append(allSeriesIDs, uid)
				}
				for _, dstID := range unionToDst[uid] {
					if _, dup := seriesIDSet[dstID]; !dup {
						seriesIDSet[dstID] = struct{}{}
						allSeriesIDs = append(allSeriesIDs, dstID)
					}
				}
				for _, srcID := range allMapped[uid] {
					if _, dup := seriesIDSet[srcID]; !dup {
						seriesIDSet[srcID] = struct{}{}
						allSeriesIDs = append(allSeriesIDs, srcID)
					}
				}
			}
			slices.Sort(allSeriesIDs)
			libBySeries := make(map[string]string, len(allSeriesIDs))
			for _, chunk := range chunkStrings(allSeriesIDs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, sid := range chunk {
					args[i] = sid
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx,
						ExpandInPlaceholders(`SELECT id, library_id FROM series WHERE id IN (?...)`, len(chunk)),
						args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var sid, lid string
						if err := rows.Scan(&sid, &lid); err != nil {
							return err
						}
						libBySeries[sid] = lid
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			type colItemRow struct {
				seriesID string
				pos      int
			}
			itemsByCol := make(map[string][]colItemRow, len(affectedCols))
			for _, chunk := range chunkStrings(affectedCols, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, colID := range chunk {
					args[i] = colID
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT collection_id, series_id, position
FROM collection_series
WHERE collection_id IN (?...)
ORDER BY collection_id ASC, position ASC, series_id ASC`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var colID, sid string
						var pos int
						if err := rows.Scan(&colID, &sid, &pos); err != nil {
							return err
						}
						itemsByCol[colID] = append(itemsByCol[colID], colItemRow{seriesID: sid, pos: pos})
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO collection_series(collection_id,series_id,position)
VALUES(?,?,?)
ON CONFLICT(collection_id,series_id) DO UPDATE SET position=excluded.position`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, colID := range affectedCols {
				ownerID := colOwner[colID]
				existing := itemsByCol[colID]
				existingPos := make(map[string]int, len(existing))
				for _, item := range existing {
					existingPos[item.seriesID] = item.pos
				}
				seen := make(map[string]struct{}, len(existing)*2)
				finalIDs := make([]string, 0, len(existing)*2)
				expandedAny := false
				appendUnique := func(id string) {
					if _, dup := seen[id]; dup {
						return
					}
					seen[id] = struct{}{}
					finalIDs = append(finalIDs, id)
				}
				for _, item := range existing {
					_, isDeleting := deletingSeries[item.seriesID]
					if !isDeleting {
						appendUnique(item.seriesID)
					}
					if dsts, ok := unionToDst[item.seriesID]; ok {
						var authorizedTargets []string
						for _, dstID := range dsts {
							if perms.allows(ownerID, libBySeries[dstID]) {
								authorizedTargets = append(authorizedTargets, dstID)
							}
						}
						var targets []string
						if len(authorizedTargets) > 0 {
							targets = authorizedTargets
						} else if perms.allows(ownerID, libBySeries[item.seriesID]) {
							hasAnyDirectSourcePerm := false
							mapped := allMapped[item.seriesID]
							if len(mapped) == 0 {
								mapped = dsts
							}
							for _, srcID := range mapped {
								if perms.allows(ownerID, libBySeries[srcID]) {
									hasAnyDirectSourcePerm = true
									break
								}
							}
							if !hasAnyDirectSourcePerm {
								// Standard union-only grant (owner can see the union library but has no
								// direct grant on any mapped physical member library): write back
								// losslessly on both union deletion and departing layer removal so
								// entries survive staggered disassembly; read paths and Kobo sync keep
								// unauthorized physical members invisible until granted.
								for _, dstID := range dsts {
									if libBySeries[dstID] != "" {
										targets = append(targets, dstID)
									}
								}
							}
						}
						for _, dstID := range targets {
							expandedAny = true
							appendUnique(dstID)
						}
					}
				}
				if !expandedAny {
					continue
				}
				for newPos, sid := range finalIDs {
					if oldPos, wasExisting := existingPos[sid]; wasExisting && oldPos == newPos {
						continue
					}
					if _, err := stmt.ExecContext(ctx, colID, sid, newPos); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 2. series.one_shot_override.
	var oneShotDst []string
	oneShotSeen := make(map[string]struct{})
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id FROM series WHERE one_shot_override=1 AND id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					return err
				}
				for _, dstID := range unionToDst[uid] {
					if _, dup := oneShotSeen[dstID]; !dup {
						oneShotSeen[dstID] = struct{}{}
						oneShotDst = append(oneShotDst, dstID)
					}
				}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	slices.Sort(oneShotDst)
	for _, chunk := range chunkStrings(oneShotDst, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if _, err := tx.ExecContext(ctx,
			ExpandInPlaceholders(`UPDATE series SET one_shot_override=1 WHERE one_shot_override=0 AND id IN (?...)`, len(chunk)),
			args...); err != nil {
			return err
		}
	}

	// 3. series_cover_candidates (source_id='manual' OR cover_kind='imported_file').
	// Run BEFORE series_source_bindings writeback so physical sources' original
	// manual/agent bindings are respected.
	var hasCovers int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM series_cover_candidates WHERE source_id=? OR cover_kind=?)`,
		CoverCandidateSourceManual, CoverKindImportedFile).Scan(&hasCovers); err != nil {
		return err
	}
	if hasCovers != 0 {
		var covers []SeriesCoverCandidate
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, 0, 2+len(chunk))
			args = append(args, CoverCandidateSourceManual, CoverKindImportedFile)
			for _, uid := range chunk {
				args = append(args, uid)
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+seriesCoverCandidateColumns+` FROM series_cover_candidates WHERE (source_id=? OR cover_kind=?) AND series_id IN (?...) ORDER BY series_id, rank_order, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanSeriesCoverCandidate(rows)
					if err != nil {
						return err
					}
					covers = append(covers, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(covers) > 0 {
			manualStmt, err := tx.PrepareContext(ctx,
				`INSERT OR IGNORE INTO series_cover_candidates(`+seriesCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?)`)
			if err != nil {
				return err
			}
			defer manualStmt.Close()
			importedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO series_cover_candidates(`+seriesCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(series_id,source_id) DO UPDATE SET
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE series_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM series_source_bindings b
    WHERE b.series_id=series_cover_candidates.series_id
      AND b.source_id=series_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer importedStmt.Close()
			for _, c := range covers {
				stmt := importedStmt
				if c.SourceID == CoverCandidateSourceManual {
					stmt = manualStmt
				}
				for _, dstID := range unionToDst[c.SeriesID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, c.SourceID, c.EntryID, c.CoverKind, c.CoverRef,
						c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = manualStmt.Close()
			_ = importedStmt.Close()
		}
	}

	// 4. series_source_bindings (manual/agent).
	var hasBindings int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM series_source_bindings WHERE match_origin IN ('manual','agent'))`).Scan(&hasBindings); err != nil {
		return err
	}
	if hasBindings != 0 {
		var bindings []SeriesSourceBinding
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+seriesSourceBindingColumns+` FROM series_source_bindings WHERE match_origin IN ('manual','agent') AND series_id IN (?...) ORDER BY series_id, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanSeriesSourceBinding(rows)
					if err != nil {
						return err
					}
					bindings = append(bindings, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(bindings) > 0 {
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO series_source_bindings(`+seriesSourceBindingColumns+`) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(series_id,source_id) DO UPDATE SET
 entry_id=excluded.entry_id,
 match_origin=excluded.match_origin,
 confidence=excluded.confidence,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE series_source_bindings.match_origin NOT IN ('manual','agent')`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, b := range bindings {
				for _, dstID := range unionToDst[b.SeriesID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, b.SourceID, b.EntryID, b.MatchOrigin, b.Confidence, b.SourceGeneration, b.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 5. series_metadata (locked fields, manual/agent match, explicit cover_source) + taxonomy sync.
	var unionMetas []SeriesMetadata
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+seriesMetadataColumns+` FROM series_metadata
WHERE (
  status_lock=1 OR title_lock=1 OR title_sort_lock=1 OR summary_lock=1 OR
  reading_direction_lock=1 OR publisher_lock=1 OR age_rating_lock=1 OR
  language_lock=1 OR total_book_count_lock=1 OR release_date_lock=1 OR
  genres_lock=1 OR tags_lock=1 OR authors_lock=1 OR alternate_titles_lock=1 OR
  links_lock=1 OR sharing_labels_lock=1 OR nsfw_lock=1 OR is_nsfw=1 OR
  match_origin IN ('manual','agent','manual_unmatched') OR
  (cover_source<>'' AND cover_source<>'auto')
) AND series_id IN (?...) ORDER BY series_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				unionMetas = append(unionMetas, m)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	if len(unionMetas) == 0 {
		return nil
	}

	dstSet := make(map[string]struct{})
	var dstIDs []string
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.SeriesID] {
			if _, dup := dstSet[dstID]; !dup {
				dstSet[dstID] = struct{}{}
				dstIDs = append(dstIDs, dstID)
			}
		}
	}
	slices.Sort(dstIDs)

	physMeta := make(map[string]SeriesMetadata, len(dstIDs))
	for _, chunk := range chunkStrings(dstIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				physMeta[m.SeriesID] = m
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	var missingMetaIDs []string
	for _, dstID := range dstIDs {
		if _, ok := physMeta[dstID]; !ok {
			missingMetaIDs = append(missingMetaIDs, dstID)
		}
	}
	physSeries := make(map[string]Series, len(missingMetaIDs))
	for _, chunk := range chunkStrings(missingMetaIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id, name, updated_at FROM series WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var ps Series
				var updated string
				if err := rows.Scan(&ps.ID, &ps.Name, &updated); err != nil {
					return err
				}
				ps.UpdatedAt = parseTime(updated)
				physSeries[ps.ID] = ps
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	now := nowText()
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.SeriesID] {
			dst, ok := physMeta[dstID]
			if !ok {
				ps, exists := physSeries[dstID]
				if !exists {
					continue
				}
				dst = defaultSeriesMetadata(ps)
			}
			if mergeUnionSeriesMetadataWriteback(&dst, um) {
				if err := upsertSeriesMetadataAndTaxonomyTx(ctx, tx, dst, now); err != nil {
					return err
				}
				physMeta[dstID] = dst
			}
		}
	}
	return nil
}

func mergeUnionSeriesMetadataWriteback(dst *SeriesMetadata, src SeriesMetadata) bool {
	changed := false
	if src.StatusLock && !dst.StatusLock {
		dst.Status = src.Status
		dst.StatusLock = true
		changed = true
	}
	if src.TitleLock && !dst.TitleLock {
		dst.Title = src.Title
		dst.TitleLock = true
		dst.titleSourceProjection = src.titleSourceProjection
		changed = true
	}
	if src.TitleSortLock && !dst.TitleSortLock {
		dst.TitleSort = src.TitleSort
		dst.TitleSortLock = true
		changed = true
	}
	if src.SummaryLock && !dst.SummaryLock {
		dst.Summary = src.Summary
		dst.SummaryLock = true
		changed = true
	}
	if src.ReadingDirLock && !dst.ReadingDirLock {
		dst.ReadingDirection = src.ReadingDirection
		dst.ReadingDirLock = true
		dst.readingDirectionInferred = src.readingDirectionInferred
		changed = true
	}
	if src.PublisherLock && !dst.PublisherLock {
		dst.Publisher = src.Publisher
		dst.PublisherLock = true
		changed = true
	}
	if src.AgeRatingLock && !dst.AgeRatingLock {
		dst.AgeRating = clonePtr(src.AgeRating)
		dst.AgeRatingLock = true
		changed = true
	}
	if src.LanguageLock && !dst.LanguageLock {
		dst.Language = src.Language
		dst.LanguageLock = true
		changed = true
	}
	if src.TotalBookCountLock && !dst.TotalBookCountLock {
		dst.TotalBookCount = clonePtr(src.TotalBookCount)
		dst.TotalBookCountLock = true
		changed = true
	}
	if src.ReleaseDateLock && !dst.ReleaseDateLock {
		dst.ReleaseDate = src.ReleaseDate
		dst.ReleaseDateLock = true
		changed = true
	}
	if src.GenresLock && !dst.GenresLock {
		dst.Genres = slices.Clone(src.Genres)
		dst.GenresLock = true
		changed = true
	}
	if src.TagsLock && !dst.TagsLock {
		dst.Tags = slices.Clone(src.Tags)
		dst.TagsLock = true
		changed = true
	}
	if src.AuthorsLock && !dst.AuthorsLock {
		dst.Authors = slices.Clone(src.Authors)
		dst.AuthorsLock = true
		changed = true
	}
	if src.AlternateTitlesLock && !dst.AlternateTitlesLock {
		dst.AlternateTitles = slices.Clone(src.AlternateTitles)
		dst.AlternateTitlesLock = true
		changed = true
	}
	if src.LinksLock && !dst.LinksLock {
		dst.Links = slices.Clone(src.Links)
		dst.LinksLock = true
		changed = true
	}
	if src.SharingLabelsLock && !dst.SharingLabelsLock {
		dst.SharingLabels = slices.Clone(src.SharingLabels)
		dst.SharingLabelsLock = true
		changed = true
	}
	if src.NSFWLock && !dst.NSFWLock {
		dst.IsNSFW = src.IsNSFW
		dst.NSFWLock = true
		changed = true
	} else if !dst.NSFWLock && !src.NSFWLock && src.IsNSFW && !dst.IsNSFW {
		// Monotonic unlocked NSFW elevation (e.g. union volume manually bound to R18
		// elevated union series_metadata.is_nsfw=1 while keeping nsfw_lock=0).
		dst.IsNSFW = true
		changed = true
	}

	if isProtectedSeriesMatchOrigin(src.MatchOrigin) && !isProtectedSeriesMatchOrigin(dst.MatchOrigin) {
		bindingChanged := derefInt64Ptr(src.BgmSubjectID) != derefInt64Ptr(dst.BgmSubjectID) ||
			src.ExtSourceID != dst.ExtSourceID ||
			src.ExtEntryID != dst.ExtEntryID
		if bindingChanged || src.MatchOrigin == "manual_unmatched" {
			resetSeriesMatchFields(dst)
			if !dst.TitleLock {
				dst.titleSourceProjection = ""
			}
		}
		if !dst.NSFWLock {
			if src.NSFWLock {
				dst.IsNSFW = src.IsNSFW
			} else {
				// Unlocked writeback is strictly monotonic: never let a stale 0
				// clear a physical source's newly flagged is_nsfw=1.
				dst.IsNSFW = dst.IsNSFW || src.IsNSFW
			}
		}
		if src.MatchOrigin == "manual_unmatched" {
			dst.MatchOrigin = "manual_unmatched"
			dst.ScrapeStatus = ScrapeStatusUnmatched
			dst.ScrapeConfidence = 0
			dst.ScrapeCandidates = nil
			dst.ScrapeSyncedAt = clonePtr(src.ScrapeSyncedAt)
			dst.BgmSubjectID = nil
			dst.BgmScore = nil
			dst.BgmRank = nil
			dst.TotalEpisodeCount = nil
			dst.ExtSourceID = ""
			dst.ExtEntryID = ""
			if dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto {
				dst.BgmCoverURL = ""
				dst.BgmCoverPath = ""
				dst.ExtCoverURL = ""
				dst.ExtCoverPath = ""
			}
		} else {
			dst.MatchOrigin = src.MatchOrigin
			dst.ScrapeStatus = src.ScrapeStatus
			dst.ScrapeConfidence = src.ScrapeConfidence
			dst.ScrapeCandidates = nil
			dst.ScrapeSyncedAt = clonePtr(src.ScrapeSyncedAt)
			dst.BgmSubjectID = clonePtr(src.BgmSubjectID)
			dst.BgmCoverURL = src.BgmCoverURL
			dst.BgmCoverPath = src.BgmCoverPath
			dst.BgmScore = clonePtr(src.BgmScore)
			dst.BgmRank = clonePtr(src.BgmRank)
			dst.TotalEpisodeCount = clonePtr(src.TotalEpisodeCount)
			dst.ExtSourceID = src.ExtSourceID
			dst.ExtEntryID = src.ExtEntryID
			dst.ExtCoverURL = src.ExtCoverURL
			dst.ExtCoverPath = src.ExtCoverPath
			if (dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto) && src.CoverSource != "" {
				dst.CoverSource = src.CoverSource
			}
			if !dst.StatusLock && src.Status != "" {
				dst.Status = src.Status
			}
			if !dst.TitleLock && src.Title != "" {
				dst.Title = src.Title
				dst.titleSourceProjection = src.titleSourceProjection
			}
			if !dst.TitleSortLock && src.TitleSort != "" {
				dst.TitleSort = src.TitleSort
			}
			if !dst.SummaryLock && src.Summary != "" {
				dst.Summary = src.Summary
			}
			if !dst.ReadingDirLock && src.ReadingDirection != "" {
				dst.ReadingDirection = src.ReadingDirection
				dst.readingDirectionInferred = src.readingDirectionInferred
			}
			if !dst.PublisherLock && src.Publisher != "" {
				dst.Publisher = src.Publisher
			}
			if !dst.AgeRatingLock && src.AgeRating != nil {
				dst.AgeRating = clonePtr(src.AgeRating)
			}
			if !dst.LanguageLock && src.Language != "" {
				dst.Language = src.Language
			}
			if !dst.TotalBookCountLock && src.TotalBookCount != nil {
				dst.TotalBookCount = clonePtr(src.TotalBookCount)
			}
			if !dst.ReleaseDateLock && src.ReleaseDate != "" {
				dst.ReleaseDate = src.ReleaseDate
			}
			if !dst.GenresLock && len(src.Genres) > 0 {
				dst.Genres = slices.Clone(src.Genres)
			}
			if !dst.TagsLock && len(src.Tags) > 0 {
				dst.Tags = slices.Clone(src.Tags)
			}
			if !dst.AuthorsLock && len(src.Authors) > 0 {
				dst.Authors = slices.Clone(src.Authors)
			}
			if !dst.AlternateTitlesLock && len(src.AlternateTitles) > 0 {
				dst.AlternateTitles = slices.Clone(src.AlternateTitles)
			}
			if !dst.LinksLock && len(src.Links) > 0 {
				dst.Links = slices.Clone(src.Links)
			}
			if !dst.SharingLabelsLock && len(src.SharingLabels) > 0 {
				dst.SharingLabels = slices.Clone(src.SharingLabels)
			}
		}
		changed = true
	}

	if src.CoverSource != "" && src.CoverSource != CoverSourceAuto &&
		(dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto) {
		dst.CoverSource = src.CoverSource
		changed = true
	}
	return changed
}

func isProtectedSeriesMatchOrigin(origin string) bool {
	return origin == "manual" || origin == "agent" || origin == "manual_unmatched"
}

func derefInt64Ptr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// selectUnionWritebackTargets applies the three-branch owner library permission filter
// when writing union-level entries back to physical sources
//  1. If the owner has direct access to at least one departing/target physical library,
//     expand ONLY to those authorized physical targets.
//  2. Else if the owner has access to the union library and no direct access to any mapped
//     physical source library (standard union-only grant), preserve lossless writeback to
//     all existing target physical items.
//  3. Otherwise skip unauthorized physical sources.
func selectUnionWritebackTargets(
	ownerID, unionItemID string,
	dsts, mapped []string,
	libByItem map[string]string,
	perms ownerLibraryPermissions,
) []string {
	var authorizedTargets []string
	for _, dstID := range dsts {
		if dstID != "" && perms.allows(ownerID, libByItem[dstID]) {
			authorizedTargets = append(authorizedTargets, dstID)
		}
	}
	if len(authorizedTargets) > 0 {
		return authorizedTargets
	}
	if perms.allows(ownerID, libByItem[unionItemID]) {
		hasAnyDirectSourcePerm := false
		allSrcs := mapped
		if len(allSrcs) == 0 {
			allSrcs = dsts
		}
		for _, srcID := range allSrcs {
			if perms.allows(ownerID, libByItem[srcID]) {
				hasAnyDirectSourcePerm = true
				break
			}
		}
		if !hasAnyDirectSourcePerm {
			var fallback []string
			for _, dstID := range dsts {
				if dstID != "" && libByItem[dstID] != "" {
					fallback = append(fallback, dstID)
				}
			}
			return fallback
		}
	}
	return nil
}

func writebackUnionBookMappingsTx(ctx context.Context, tx *sql.Tx, unionToDst map[string][]string, allMapped map[string][]string, deletingBooks map[string]struct{}) error {
	if len(unionToDst) == 0 {
		return nil
	}
	unionIDs := make([]string, 0, len(unionToDst))
	for uid := range unionToDst {
		unionIDs = append(unionIDs, uid)
	}
	slices.Sort(unionIDs)

	var libByBook map[string]string
	ensureLibByBook := func() (map[string]string, error) {
		if libByBook != nil {
			return libByBook, nil
		}
		bookIDSet := make(map[string]struct{}, len(unionIDs)*2)
		allBookIDs := make([]string, 0, len(unionIDs)*2)
		for _, uid := range unionIDs {
			if _, dup := bookIDSet[uid]; !dup {
				bookIDSet[uid] = struct{}{}
				allBookIDs = append(allBookIDs, uid)
			}
			for _, dstID := range unionToDst[uid] {
				if _, dup := bookIDSet[dstID]; !dup {
					bookIDSet[dstID] = struct{}{}
					allBookIDs = append(allBookIDs, dstID)
				}
			}
			for _, srcID := range allMapped[uid] {
				if _, dup := bookIDSet[srcID]; !dup {
					bookIDSet[srcID] = struct{}{}
					allBookIDs = append(allBookIDs, srcID)
				}
			}
		}
		slices.Sort(allBookIDs)
		loaded := make(map[string]string, len(allBookIDs))
		for _, chunk := range chunkStrings(allBookIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT id, library_id FROM books WHERE id IN (?...)`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var bid, lid string
					if err := rows.Scan(&bid, &lid); err != nil {
						return err
					}
					loaded[bid] = lid
				}
				return rows.Err()
			}(); err != nil {
				return nil, err
			}
		}
		libByBook = loaded
		return libByBook, nil
	}

	// 1. ReadLists (readlist_books) with owner library permission filtering
	//    and deterministic contiguous position compaction.
	var hasRL int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM readlist_books)`).Scan(&hasRL); err != nil {
		return err
	}
	if hasRL != 0 {
		rlOwner := make(map[string]string)
		var affectedRLs []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT DISTINCT rb.readlist_id, r.user_id
FROM readlist_books rb
JOIN readlists r ON r.id=rb.readlist_id
WHERE rb.book_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var rlID, ownerID string
					if err := rows.Scan(&rlID, &ownerID); err != nil {
						return err
					}
					if _, seen := rlOwner[rlID]; !seen {
						rlOwner[rlID] = ownerID
						affectedRLs = append(affectedRLs, rlID)
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(affectedRLs) > 0 {
			slices.Sort(affectedRLs)
			ownerIDs := make([]string, 0, len(affectedRLs))
			for _, rlID := range affectedRLs {
				ownerIDs = append(ownerIDs, rlOwner[rlID])
			}
			perms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}
			bookLibs, err := ensureLibByBook()
			if err != nil {
				return err
			}

			type rlItemRow struct {
				bookID string
				pos    int
			}
			itemsByRL := make(map[string][]rlItemRow, len(affectedRLs))
			for _, chunk := range chunkStrings(affectedRLs, sqlInChunkSize) {
				args := make([]any, len(chunk))
				for i, rlID := range chunk {
					args[i] = rlID
				}
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT readlist_id, book_id, position
FROM readlist_books
WHERE readlist_id IN (?...)
ORDER BY readlist_id ASC, position ASC, book_id ASC`, len(chunk)), args...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var rlID, bid string
						var pos int
						if err := rows.Scan(&rlID, &bid, &pos); err != nil {
							return err
						}
						itemsByRL[rlID] = append(itemsByRL[rlID], rlItemRow{bookID: bid, pos: pos})
					}
					return rows.Err()
				}(); err != nil {
					return err
				}
			}

			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO readlist_books(readlist_id,book_id,position)
VALUES(?,?,?)
ON CONFLICT(readlist_id,book_id) DO UPDATE SET position=excluded.position`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, rlID := range affectedRLs {
				ownerID := rlOwner[rlID]
				existing := itemsByRL[rlID]
				existingPos := make(map[string]int, len(existing))
				for _, item := range existing {
					existingPos[item.bookID] = item.pos
				}
				seen := make(map[string]struct{}, len(existing)*2)
				finalIDs := make([]string, 0, len(existing)*2)
				expandedAny := false
				appendUnique := func(id string) {
					if _, dup := seen[id]; dup {
						return
					}
					seen[id] = struct{}{}
					finalIDs = append(finalIDs, id)
				}
				for _, item := range existing {
					_, isDeleting := deletingBooks[item.bookID]
					if !isDeleting {
						appendUnique(item.bookID)
					}
					if dsts, ok := unionToDst[item.bookID]; ok {
						targets := selectUnionWritebackTargets(ownerID, item.bookID, dsts, allMapped[item.bookID], bookLibs, perms)
						for _, dstID := range targets {
							expandedAny = true
							appendUnique(dstID)
						}
					}
				}
				if !expandedAny {
					continue
				}
				for newPos, bid := range finalIDs {
					if oldPos, wasExisting := existingPos[bid]; wasExisting && oldPos == newPos {
						continue
					}
					if _, err := stmt.ExecContext(ctx, rlID, bid, newPos); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 1b. Kobo dismissed items (kobo_device_dismissed_items) writeback to departing/physical sources
	//     reusing the three-branch owner library permission filter via kobo_devices.user_id.
	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_device_dismissed_items WHERE item_type='comic')`).Scan(&hasDismissed); err != nil {
		return err
	}
	if hasDismissed != 0 {
		type dismissedRow struct {
			deviceID    string
			ownerID     string
			unionBookID string
			dismissedAt int64
		}
		var dismissedRows []dismissedRow
		deletingDismissedSet := make(map[string]struct{})
		var deletingDismissedIDs []string
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT dm.device_id, d.user_id, dm.item_id, dm.dismissed_at
FROM kobo_device_dismissed_items dm
JOIN kobo_devices d ON d.id=dm.device_id
WHERE dm.item_type='comic' AND dm.item_id IN (?...)`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var row dismissedRow
					if err := rows.Scan(&row.deviceID, &row.ownerID, &row.unionBookID, &row.dismissedAt); err != nil {
						return err
					}
					dismissedRows = append(dismissedRows, row)
					if _, isDeleting := deletingBooks[row.unionBookID]; isDeleting {
						if _, dup := deletingDismissedSet[row.unionBookID]; !dup {
							deletingDismissedSet[row.unionBookID] = struct{}{}
							deletingDismissedIDs = append(deletingDismissedIDs, row.unionBookID)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(dismissedRows) > 0 {
			ownerIDs := make([]string, 0, len(dismissedRows))
			for _, row := range dismissedRows {
				ownerIDs = append(ownerIDs, row.ownerID)
			}
			dismissedPerms, err := loadOwnerLibraryPermissionsTx(ctx, tx, ownerIDs)
			if err != nil {
				return err
			}
			bookLibs, err := ensureLibByBook()
			if err != nil {
				return err
			}
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
VALUES(?,'comic',?,?)
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
  dismissed_at=CASE WHEN excluded.dismissed_at > kobo_device_dismissed_items.dismissed_at
                    THEN excluded.dismissed_at ELSE kobo_device_dismissed_items.dismissed_at END`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, row := range dismissedRows {
				targets := selectUnionWritebackTargets(row.ownerID, row.unionBookID, unionToDst[row.unionBookID], allMapped[row.unionBookID], bookLibs, dismissedPerms)
				for _, dstID := range targets {
					if dstID == "" {
						continue
					}
					if _, err := stmt.ExecContext(ctx, row.deviceID, dstID, row.dismissedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
		for _, chunk := range chunkStrings(deletingDismissedIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if _, err := tx.ExecContext(ctx,
				ExpandInPlaceholders(`DELETE FROM kobo_device_dismissed_items WHERE item_type='comic' AND item_id IN (?...)`, len(chunk)),
				args...); err != nil {
				return err
			}
		}
	}

	// 2. book_cover_candidates (source_id='manual', cover_kind='imported_file', or
	//    candidates attached to manual/agent bound volumes such as cover_kind='bangumi').
	// Run BEFORE book_source_bindings and book_metadata writeback so physical sources'
	// original manual/agent bindings are respected.
	var hasCovers int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM book_cover_candidates)`).Scan(&hasCovers); err != nil {
		return err
	}
	if hasCovers != 0 {
		var covers []BookCoverCandidate
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, 0, len(chunk)+2)
			for _, uid := range chunk {
				args = append(args, uid)
			}
			args = append(args, CoverCandidateSourceManual, CoverKindImportedFile)
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT c.book_id,c.source_id,c.series_entry_id,c.entry_id,c.cover_kind,c.cover_ref,c.is_nsfw,c.nsfw_known,c.rank_order,c.source_generation,c.updated_at
FROM book_cover_candidates c
WHERE c.book_id IN (?...)
  AND (
    c.source_id=?
    OR c.cover_kind=?
    OR EXISTS (
      SELECT 1 FROM book_metadata bm
      WHERE bm.book_id=c.book_id AND bm.match_origin IN ('manual','agent')
    )
    OR EXISTS (
      SELECT 1 FROM book_source_bindings bb
      WHERE bb.book_id=c.book_id AND bb.source_id=c.source_id AND bb.match_origin IN ('manual','agent')
    )
  )
ORDER BY c.book_id, c.rank_order, c.source_id`, len(chunk)), args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanBookCoverCandidate(rows)
					if err != nil {
						return err
					}
					covers = append(covers, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(covers) > 0 {
			manualStmt, err := tx.PrepareContext(ctx,
				`INSERT OR IGNORE INTO book_cover_candidates(`+bookCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
			if err != nil {
				return err
			}
			defer manualStmt.Close()
			importedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_cover_candidates(`+bookCoverCandidateColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer importedStmt.Close()
			matchedStmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_cover_candidates(`+bookCoverCandidateColumns+`)
SELECT ?,?,?,?,?,?,?,?,?,?,?
WHERE NOT EXISTS (
  SELECT 1 FROM book_metadata bm
  WHERE bm.book_id=? AND bm.match_origin IN ('manual','agent','manual_unmatched')
)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 cover_kind=excluded.cover_kind,
 cover_ref=excluded.cover_ref,
 is_nsfw=excluded.is_nsfw,
 nsfw_known=excluded.nsfw_known,
 rank_order=excluded.rank_order,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_cover_candidates.cover_kind<>'imported_file'
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer matchedStmt.Close()
			clearStaleBangumiStmt, err := tx.PrepareContext(ctx, `
DELETE FROM book_cover_candidates
WHERE book_id=? AND cover_kind=? AND source_id<>?
  AND NOT EXISTS (
    SELECT 1 FROM book_metadata bm
    WHERE bm.book_id=book_cover_candidates.book_id AND bm.match_origin IN ('manual','agent','manual_unmatched')
  )
  AND NOT EXISTS (
    SELECT 1 FROM book_source_bindings b
    WHERE b.book_id=book_cover_candidates.book_id
      AND b.source_id=book_cover_candidates.source_id
      AND b.match_origin IN ('manual','agent')
  )`)
			if err != nil {
				return err
			}
			defer clearStaleBangumiStmt.Close()
			for _, c := range covers {
				for _, dstID := range unionToDst[c.BookID] {
					var execErr error
					switch {
					case c.SourceID == CoverCandidateSourceManual:
						_, execErr = manualStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt)
					case c.CoverKind == CoverKindImportedFile:
						_, execErr = importedStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt)
					default:
						if c.CoverKind == CoverKindBangumi {
							if _, err := clearStaleBangumiStmt.ExecContext(ctx, dstID, CoverKindBangumi, c.SourceID); err != nil {
								return err
							}
						}
						_, execErr = matchedStmt.ExecContext(ctx,
							dstID, c.SourceID, c.SeriesEntryID, c.EntryID, c.CoverKind, c.CoverRef,
							c.IsNSFW, c.NSFWKnown, c.RankOrder, c.SourceGeneration, c.UpdatedAt, dstID)
					}
					if execErr != nil {
						return execErr
					}
				}
			}
			_ = manualStmt.Close()
			_ = importedStmt.Close()
			_ = matchedStmt.Close()
			_ = clearStaleBangumiStmt.Close()
		}
	}

	// 3. book_source_bindings (manual/agent).
	var hasBindings int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM book_source_bindings WHERE match_origin IN ('manual','agent'))`).Scan(&hasBindings); err != nil {
		return err
	}
	if hasBindings != 0 {
		var bindings []BookSourceBinding
		for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, uid := range chunk {
				args[i] = uid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT `+bookSourceBindingColumns+` FROM book_source_bindings WHERE match_origin IN ('manual','agent') AND book_id IN (?...) ORDER BY book_id, source_id`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					item, err := scanBookSourceBinding(rows)
					if err != nil {
						return err
					}
					bindings = append(bindings, item)
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		if len(bindings) > 0 {
			stmt, err := tx.PrepareContext(ctx, `
INSERT INTO book_source_bindings(`+bookSourceBindingColumns+`) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(book_id,source_id) DO UPDATE SET
 series_entry_id=excluded.series_entry_id,
 entry_id=excluded.entry_id,
 match_origin=excluded.match_origin,
 confidence=excluded.confidence,
 source_generation=excluded.source_generation,
 updated_at=excluded.updated_at
WHERE book_source_bindings.match_origin NOT IN ('manual','agent')`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, b := range bindings {
				for _, dstID := range unionToDst[b.BookID] {
					if _, err := stmt.ExecContext(ctx,
						dstID, b.SourceID, b.SeriesEntryID, b.EntryID, b.MatchOrigin, b.Confidence, b.SourceGeneration, b.UpdatedAt); err != nil {
						return err
					}
				}
			}
			_ = stmt.Close()
		}
	}

	// 4. book_metadata (locked fields, explicit_empty, manual/agent bindings, custom cover).
	var unionMetas []BookMetadata
	for _, chunk := range chunkStrings(unionIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = uid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+bookMetadataColumns+` FROM book_metadata
WHERE (
  title_lock=1 OR summary_lock=1 OR number_lock=1 OR number_sort_lock=1 OR
  release_date_lock=1 OR isbn_lock=1 OR authors_lock=1 OR tags_lock=1 OR links_lock=1 OR
  explicit_empty<>0 OR
  match_origin IN ('manual','agent','manual_unmatched') OR
  custom_cover_path<>'' OR custom_cover_url<>'' OR
  (cover_source<>'' AND cover_source<>'auto')
) AND book_id IN (?...) ORDER BY book_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				unionMetas = append(unionMetas, m)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	if len(unionMetas) == 0 {
		return nil
	}

	dstSet := make(map[string]struct{})
	var dstIDs []string
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.BookID] {
			if _, dup := dstSet[dstID]; !dup {
				dstSet[dstID] = struct{}{}
				dstIDs = append(dstIDs, dstID)
			}
		}
	}
	slices.Sort(dstIDs)

	physMeta := make(map[string]BookMetadata, len(dstIDs))
	for _, chunk := range chunkStrings(dstIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				m, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				physMeta[m.BookID] = m
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	var missingMetaIDs []string
	for _, dstID := range dstIDs {
		if _, ok := physMeta[dstID]; !ok {
			missingMetaIDs = append(missingMetaIDs, dstID)
		}
	}
	physExists := make(map[string]bool, len(missingMetaIDs))
	for _, chunk := range chunkStrings(missingMetaIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, dstID := range chunk {
			args[i] = dstID
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT id FROM books WHERE id IN (?...)`, len(chunk)),
				args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid string
				if err := rows.Scan(&bid); err != nil {
					return err
				}
				physExists[bid] = true
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	stmt, err := tx.PrepareContext(ctx, upsertBookMetadataSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := nowText()
	var nsfwDstBookIDs []string
	nsfwDstBookSeen := make(map[string]struct{})
	for _, um := range unionMetas {
		for _, dstID := range unionToDst[um.BookID] {
			dst, ok := physMeta[dstID]
			if !ok {
				if !physExists[dstID] {
					continue
				}
				dst = BookMetadata{BookID: dstID, CoverSource: CoverSourceAuto}
			}
			if mergeUnionBookMetadataWriteback(&dst, um) {
				if err := execBookMetadataUpsert(ctx, stmt, dst, now); err != nil {
					return err
				}
				physMeta[dstID] = dst
			}
			if dst.BgmIsNSFW {
				if _, dup := nsfwDstBookSeen[dstID]; !dup {
					nsfwDstBookSeen[dstID] = struct{}{}
					nsfwDstBookIDs = append(nsfwDstBookIDs, dstID)
				}
			}
		}
	}
	if len(nsfwDstBookIDs) > 0 {
		slices.Sort(nsfwDstBookIDs)
		physSeriesSeen := make(map[string]struct{})
		var physSeriesIDs []string
		for _, chunk := range chunkStrings(nsfwDstBookIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, bid := range chunk {
				args[i] = bid
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx,
					ExpandInPlaceholders(`SELECT DISTINCT series_id FROM books WHERE id IN (?...)`, len(chunk)),
					args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var sid string
					if err := rows.Scan(&sid); err != nil {
						return err
					}
					if sid != "" {
						if _, dup := physSeriesSeen[sid]; !dup {
							physSeriesSeen[sid] = struct{}{}
							physSeriesIDs = append(physSeriesIDs, sid)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		slices.Sort(physSeriesIDs)
		for _, chunk := range chunkStrings(physSeriesIDs, sqlInChunkSize) {
			stubArgs := make([]any, 0, 1+len(chunk))
			stubArgs = append(stubArgs, now)
			for _, sid := range chunk {
				stubArgs = append(stubArgs, sid)
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw, updated_at)
SELECT id, 1, ? FROM series WHERE id IN (?...)`, len(chunk)), stubArgs...); err != nil {
				return err
			}
			updArgs := make([]any, 0, 1+len(chunk))
			updArgs = append(updArgs, now)
			for _, sid := range chunk {
				updArgs = append(updArgs, sid)
			}
			if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE series_metadata SET is_nsfw=1, updated_at=?
WHERE nsfw_lock=0 AND is_nsfw=0 AND series_id IN (?...)`, len(chunk)), updArgs...); err != nil {
				return err
			}
		}
	}
	return nil
}

func mergeUnionBookListWriteback[T any](
	dst *[]T,
	src []T,
	dstLock *bool,
	srcLock bool,
	dstOverrides *int,
	srcOverrides, overrideBit int,
) bool {
	if *dstLock {
		return false
	}
	if srcLock {
		*dst = slices.Clone(src)
		*dstLock = true
		*dstOverrides |= srcOverrides & overrideBit
		return true
	}
	if srcOverrides&overrideBit != 0 && *dstOverrides&overrideBit == 0 {
		if len(src) == 0 {
			*dst = nil
			*dstOverrides |= overrideBit
			return true
		}
		if len(*dst) == 0 {
			*dst = slices.Clone(src)
			*dstOverrides |= overrideBit
			return true
		}
	}
	return false
}

func mergeUnionBookMetadataWriteback(dst *BookMetadata, src BookMetadata) bool {
	changed := false
	for _, f := range []struct {
		dstVal      *string
		srcVal      string
		dstLock     *bool
		srcLock     bool
		overrideBit int
	}{
		{&dst.Title, src.Title, &dst.TitleLock, src.TitleLock, bookTitleOverride},
		{&dst.Summary, src.Summary, &dst.SummaryLock, src.SummaryLock, bookSummaryOverride},
		{&dst.Number, src.Number, &dst.NumberLock, src.NumberLock, bookNumberOverride},
		{&dst.ReleaseDate, src.ReleaseDate, &dst.ReleaseDateLock, src.ReleaseDateLock, bookReleaseDateOverride},
		{&dst.ISBN, src.ISBN, &dst.ISBNLock, src.ISBNLock, bookISBNOverride},
	} {
		if *f.dstLock {
			continue
		}
		if f.srcLock {
			*f.dstVal = f.srcVal
			*f.dstLock = true
			dst.explicitEmpty |= src.explicitEmpty & f.overrideBit
			changed = true
		} else if src.explicitEmpty&f.overrideBit != 0 && dst.explicitEmpty&f.overrideBit == 0 {
			*f.dstVal = f.srcVal
			dst.explicitEmpty |= f.overrideBit
			changed = true
		}
	}
	if src.NumberSortLock && !dst.NumberSortLock {
		dst.NumberSort = clonePtr(src.NumberSort)
		dst.NumberSortLock = true
		changed = true
	}
	if mergeUnionBookListWriteback(&dst.Authors, src.Authors, &dst.AuthorsLock, src.AuthorsLock, &dst.explicitEmpty, src.explicitEmpty, bookAuthorsOverride) {
		changed = true
	}
	if mergeUnionBookListWriteback(&dst.Tags, src.Tags, &dst.TagsLock, src.TagsLock, &dst.explicitEmpty, src.explicitEmpty, bookTagsOverride) {
		changed = true
	}
	if mergeUnionBookListWriteback(&dst.Links, src.Links, &dst.LinksLock, src.LinksLock, &dst.explicitEmpty, src.explicitEmpty, bookLinksOverride) {
		changed = true
	}
	if ProtectedBookMatch(src.MatchOrigin) && !ProtectedBookMatch(dst.MatchOrigin) {
		summaryProtected := dst.SummaryLock || dst.explicitEmpty&bookSummaryOverride != 0
		numberProtected := dst.NumberLock || dst.explicitEmpty&bookNumberOverride != 0
		releaseDateProtected := dst.ReleaseDateLock || dst.explicitEmpty&bookReleaseDateOverride != 0
		isbnProtected := dst.ISBNLock || dst.explicitEmpty&bookISBNOverride != 0
		authorsProtected := dst.AuthorsLock || (dst.explicitEmpty&bookAuthorsOverride != 0 && len(dst.Authors) == 0)
		tagsProtected := dst.TagsLock || (dst.explicitEmpty&bookTagsOverride != 0 && len(dst.Tags) == 0)
		linksProtected := dst.LinksLock || (dst.explicitEmpty&bookLinksOverride != 0 && len(dst.Links) == 0)

		if src.MatchOrigin == BookMatchManualUnmatched {
			wasDstNSFW := dst.BgmIsNSFW
			resetUnlocked(&dst.Title, dst.protectsTitleOverride())
			if dst.ComicInfoStatus != "parsed" || wasDstNSFW {
				resetUnlocked(&dst.Summary, summaryProtected)
				resetUnlocked(&dst.ReleaseDate, releaseDateProtected)
				resetUnlocked(&dst.ISBN, isbnProtected)
			}
			if dst.ComicInfoStatus != "parsed" {
				resetUnlocked(&dst.Number, numberProtected)
				resetUnlocked(&dst.NumberSort, dst.NumberSortLock)
				resetUnlocked(&dst.Authors, authorsProtected)
				resetUnlocked(&dst.Tags, tagsProtected)
				resetUnlocked(&dst.Links, linksProtected)
				if !authorsProtected {
					dst.explicitEmpty &^= bookAuthorsOverride
				}
				if !tagsProtected {
					dst.explicitEmpty &^= bookTagsOverride
				}
				if !linksProtected {
					dst.explicitEmpty &^= bookLinksOverride
				}
			}
			dst.MatchOrigin = BookMatchManualUnmatched
			dst.BgmSubjectID = 0
			dst.BgmIsNSFW = false
			dst.ExtSourceID = ""
			dst.ExtEntryID = ""
			if dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto {
				dst.BgmCoverURL = ""
				dst.BgmCoverPath = ""
				dst.ExtCoverURL = ""
				dst.ExtCoverPath = ""
			}
			if !wasDstNSFW && !src.BgmIsNSFW && src.ComicInfoStatus == "parsed" {
				if !summaryProtected && dst.Summary == "" && src.Summary != "" {
					dst.Summary = src.Summary
				}
				if !releaseDateProtected && dst.ReleaseDate == "" && src.ReleaseDate != "" {
					dst.ReleaseDate = src.ReleaseDate
				}
				if !isbnProtected && dst.ISBN == "" && src.ISBN != "" {
					dst.ISBN = src.ISBN
				}
			}
		} else {
			bindingChanged := src.BgmSubjectID != dst.BgmSubjectID ||
				src.ExtSourceID != dst.ExtSourceID ||
				src.ExtEntryID != dst.ExtEntryID
			if dst.BgmIsNSFW && (dst.BgmSubjectID != src.BgmSubjectID || !src.BgmIsNSFW) {
				resetUnlocked(&dst.Title, dst.protectsTitleOverride())
			} else if bindingChanged && (dst.ExtEntryID != "" || src.Title != "") {
				resetUnlocked(&dst.Title, dst.protectsTitleOverride())
			}
			// Clean writeback: clear stale unlocked volume details before applying union binding fields,
			// but preserve parsed ComicInfo.xml fields when keeping the same binding (non-NSFW downgrade).
			if bindingChanged || dst.ComicInfoStatus != "parsed" || (dst.BgmIsNSFW && !src.BgmIsNSFW) {
				resetUnlocked(&dst.Summary, summaryProtected)
				resetUnlocked(&dst.ReleaseDate, releaseDateProtected)
				resetUnlocked(&dst.ISBN, isbnProtected)
			}
			if bindingChanged && (dst.ExtEntryID != "" || src.ExtEntryID != "") && dst.ComicInfoStatus != "parsed" {
				resetUnlocked(&dst.Number, numberProtected)
				resetUnlocked(&dst.NumberSort, dst.NumberSortLock)
				resetUnlocked(&dst.Authors, authorsProtected)
				resetUnlocked(&dst.Tags, tagsProtected)
				resetUnlocked(&dst.Links, linksProtected)
				if !authorsProtected {
					dst.explicitEmpty &^= bookAuthorsOverride
				}
				if !tagsProtected {
					dst.explicitEmpty &^= bookTagsOverride
				}
				if !linksProtected {
					dst.explicitEmpty &^= bookLinksOverride
				}
			}

			dst.MatchOrigin = src.MatchOrigin
			dst.BgmSubjectID = src.BgmSubjectID
			dst.BgmCoverURL = src.BgmCoverURL
			dst.BgmCoverPath = src.BgmCoverPath
			dst.BgmIsNSFW = src.BgmIsNSFW
			dst.ExtSourceID = src.ExtSourceID
			dst.ExtEntryID = src.ExtEntryID
			dst.ExtCoverURL = src.ExtCoverURL
			dst.ExtCoverPath = src.ExtCoverPath
			if (dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto) && src.CoverSource != "" {
				dst.CoverSource = src.CoverSource
			}
			if !dst.protectsTitleOverride() && src.Title != "" {
				dst.Title = src.Title
			}
			if !summaryProtected && src.Summary != "" {
				dst.Summary = src.Summary
			}
			if !numberProtected && src.Number != "" {
				dst.Number = src.Number
			}
			if !dst.NumberSortLock && src.NumberSort != nil {
				dst.NumberSort = clonePtr(src.NumberSort)
			}
			if !releaseDateProtected && src.ReleaseDate != "" {
				dst.ReleaseDate = src.ReleaseDate
			}
			if !isbnProtected && src.ISBN != "" {
				dst.ISBN = src.ISBN
			}
			if !authorsProtected && len(src.Authors) > 0 {
				dst.Authors = slices.Clone(src.Authors)
				dst.explicitEmpty |= bookAuthorsOverride
			}
			if !tagsProtected && len(src.Tags) > 0 {
				dst.Tags = slices.Clone(src.Tags)
				dst.explicitEmpty |= bookTagsOverride
			}
			if !linksProtected && len(src.Links) > 0 {
				dst.Links = slices.Clone(src.Links)
				dst.explicitEmpty |= bookLinksOverride
			}
		}
		changed = true
	}
	if (src.CustomCoverPath != "" || src.CustomCoverURL != "") &&
		dst.CustomCoverPath == "" && dst.CustomCoverURL == "" {
		dst.CustomCoverPath = src.CustomCoverPath
		dst.CustomCoverURL = src.CustomCoverURL
		if dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto {
			if src.CoverSource != "" && src.CoverSource != CoverSourceAuto {
				dst.CoverSource = src.CoverSource
			} else {
				dst.CoverSource = "custom"
			}
		}
		changed = true
	}
	if src.CoverSource != "" && src.CoverSource != CoverSourceAuto &&
		(dst.CoverSource == "" || dst.CoverSource == CoverSourceAuto) {
		dst.CoverSource = src.CoverSource
		changed = true
	}
	return changed
}
