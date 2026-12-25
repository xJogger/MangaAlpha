package database

// INVARIANT(§2.4, §2.5, §2.9)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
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

func sameUnionMemberOneShotRule(a, b Library) bool {
	if a.OneShot != b.OneShot {
		return false
	}
	if a.OneShot {
		return true
	}
	if a.IsRemoteMount() || b.IsRemoteMount() {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(a.OneshotsDirectory), strings.TrimSpace(b.OneshotsDirectory))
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
	firstPhysIdx := -1
	for i, member := range members {
		if member.IsRemoteMount() {
			if member.OneShot || (firstPhysIdx >= 0 && members[firstPhysIdx].OneShot) {
				return nil, false, "", ErrUnionOneShotMismatch
			}
			continue
		}
		if firstPhysIdx < 0 {
			if member.OneShot && i > 0 {
				return nil, false, "", ErrUnionOneShotMismatch
			}
			firstPhysIdx = i
			continue
		}
		if !sameOneShotRule(members[firstPhysIdx], member) {
			return nil, false, "", ErrUnionOneShotMismatch
		}
	}
	if firstPhysIdx >= 0 {
		return members, members[firstPhysIdx].OneShot, strings.TrimSpace(members[firstPhysIdx].OneshotsDirectory), nil
	}
	return members, false, "", nil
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
	// Release s.unionMu strictly before DrainSearchFTSDirty (lock order: ftsMu -> beginTx). INVARIANT(§2.8)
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
				ruleChanged = ruleChanged || !sameUnionMemberOneShotRule(lib, member)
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
				if member.IsRemoteMount() {
					return ErrRemoteMountRegroupUnsupported
				}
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
		// Release s.unionMu before DrainSearchFTSDirty so ftsMu is never acquired under unionMu (see CreateUnionLibraryWithCoverPolicy).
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
	// Release s.unionMu before DrainSearchFTSDirty so ftsMu is never acquired under unionMu (see CreateUnionLibraryWithCoverPolicy).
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
SELECT m.provider_type,m.one_shot,m.oneshots_directory
FROM union_layers ul JOIN libraries m ON m.id=ul.member_library_id
WHERE ul.union_library_id=? ORDER BY ul.priority`, union.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var firstPhys Library
	havePhys, haveRemote, mixedRule := false, false, false
	for rows.Next() {
		var member Library
		if err := rows.Scan(&member.ProviderType, &member.OneShot, &member.OneshotsDirectory); err != nil {
			return false, err
		}
		if member.IsRemoteMount() {
			haveRemote = true
			if member.OneShot || (havePhys && firstPhys.OneShot) {
				mixedRule = true
			}
			continue
		}
		if !havePhys {
			firstPhys, havePhys = member, true
			if member.OneShot && haveRemote {
				mixedRule = true
			}
			continue
		}
		if !sameOneShotRule(firstPhys, member) {
			mixedRule = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if !havePhys && !haveRemote {
		return false, nil
	}
	wantOneShot, dir := false, ""
	if !mixedRule && havePhys {
		wantOneShot, dir = firstPhys.OneShot, strings.TrimSpace(firstPhys.OneshotsDirectory)
	}
	if wantOneShot == union.OneShot && dir == union.OneshotsDirectory {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE libraries SET one_shot=?,oneshots_directory=? WHERE id=?`, wantOneShot, dir, union.ID)
	return err == nil, err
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
