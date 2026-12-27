package database

// INVARIANT(§2.8)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	RetainedKindSeries = "series"
	RetainedKindBook   = "book"

	retainedCoverKindImported   = CoverKindImportedFile
	retainedCoverKindBookCustom = "book_custom"

	retainedExactMatchCountLimit = 200
	retainedRestoreBatchSize     = 100
	retainedBatchInChunkSize     = 500
)

var (
	ErrRetainedRecordNotFound = errors.New("retained user record not found")
	ErrRetainedNoTarget       = errors.New("no matching target found for retained user record")
)

type RetainedUserRecord struct {
	ID               string `json:"id"`
	RecordKind       string `json:"recordKind"`
	OrigLibraryID    string `json:"origLibraryId"`
	OrigLibraryName  string `json:"origLibraryName"`
	OrigSeriesID     string `json:"origSeriesId"`
	OrigBookID       string `json:"origBookId"`
	NormTitle        string `json:"normTitle"`
	OrigName         string `json:"origName"`
	OrigFileName     string `json:"origFileName"`
	FileSize         int64  `json:"fileSize"`
	FileSHA1         string `json:"fileSha1"`
	BgmSubjectID     int64  `json:"bgmSubjectId"`
	ExtSourceID      string `json:"extSourceId"`
	SeriesExtEntryID string `json:"seriesExtEntryId,omitempty"`
	ExtEntryID       string `json:"extEntryId"`
	HasProgress      bool   `json:"hasProgress"`
	HasManualMeta    bool   `json:"hasManualMeta"`
	HasCollections   bool   `json:"hasCollections"`
	PayloadJSON      string `json:"-"`
	DeletedAt        string `json:"deletedAt"`
	UpdatedAt        string `json:"updatedAt"`
}

type RetainedProgressEntry struct {
	UserID       string  `json:"userId"`
	Page         *int    `json:"page,omitempty"`
	Completed    bool    `json:"completed"`
	ReadDate     string  `json:"readDate,omitempty"`
	CompletedAt  string  `json:"completedAt,omitempty"`
	UpdatedAt    string  `json:"updatedAt"`
	OrigBookID   string  `json:"origBookId,omitempty"`
	OrigFileName string  `json:"origFileName,omitempty"`
	FileSize     int64   `json:"fileSize,omitempty"`
	NumberSort   float64 `json:"numberSort,omitempty"`
}

type RetainedCoverRef struct {
	SourceID         string `json:"sourceId"`
	EntryID          string `json:"entryId,omitempty"`
	SeriesEntryID    string `json:"seriesEntryId,omitempty"`
	CoverKind        string `json:"coverKind"`
	CoverRef         string `json:"coverRef"`
	IsNSFW           bool   `json:"isNsfw,omitempty"`
	NSFWKnown        bool   `json:"nsfwKnown,omitempty"`
	RankOrder        int    `json:"rankOrder,omitempty"`
	SourceGeneration string `json:"sourceGeneration,omitempty"`
}

type RetainedSourceBinding struct {
	SourceID         string  `json:"sourceId"`
	SeriesEntryID    string  `json:"seriesEntryId,omitempty"`
	EntryID          string  `json:"entryId"`
	MatchOrigin      string  `json:"matchOrigin"`
	Confidence       float64 `json:"confidence,omitempty"`
	SourceGeneration string  `json:"sourceGeneration,omitempty"`
}

type RetainedSeriesMetaSnapshot struct {
	BgmSubjectID        *int64           `json:"bgmSubjectId,omitempty"`
	ExtSourceID         string           `json:"extSourceId,omitempty"`
	ExtEntryID          string           `json:"extEntryId,omitempty"`
	ExtCoverURL         string           `json:"extCoverUrl,omitempty"`
	ExtCoverPath        string           `json:"extCoverPath,omitempty"`
	MatchOrigin         string           `json:"matchOrigin,omitempty"`
	ScrapeStatus        string           `json:"scrapeStatus,omitempty"`
	ScrapeConfidence    float64          `json:"scrapeConfidence,omitempty"`
	CoverSource         string           `json:"coverSource,omitempty"`
	BgmCoverURL         string           `json:"bgmCoverUrl,omitempty"`
	BgmCoverPath        string           `json:"bgmCoverPath,omitempty"`
	BgmScore            *float64         `json:"bgmScore,omitempty"`
	BgmRank             *int             `json:"bgmRank,omitempty"`
	Status              string           `json:"status,omitempty"`
	StatusLock          bool             `json:"statusLock,omitempty"`
	Title               string           `json:"title,omitempty"`
	TitleLock           bool             `json:"titleLock,omitempty"`
	TitleSort           string           `json:"titleSort,omitempty"`
	TitleSortLock       bool             `json:"titleSortLock,omitempty"`
	Summary             string           `json:"summary,omitempty"`
	SummaryLock         bool             `json:"summaryLock,omitempty"`
	ReadingDirection    string           `json:"readingDirection,omitempty"`
	ReadingDirLock      bool             `json:"readingDirectionLock,omitempty"`
	Publisher           string           `json:"publisher,omitempty"`
	PublisherLock       bool             `json:"publisherLock,omitempty"`
	AgeRating           *int             `json:"ageRating,omitempty"`
	AgeRatingLock       bool             `json:"ageRatingLock,omitempty"`
	Language            string           `json:"language,omitempty"`
	LanguageLock        bool             `json:"languageLock,omitempty"`
	TotalBookCount      *int             `json:"totalBookCount,omitempty"`
	TotalEpisodeCount   *int             `json:"totalEpisodeCount,omitempty"`
	TotalBookCountLock  bool             `json:"totalBookCountLock,omitempty"`
	ReleaseDate         string           `json:"releaseDate,omitempty"`
	ReleaseDateLock     bool             `json:"releaseDateLock,omitempty"`
	Genres              []string         `json:"genres,omitempty"`
	GenresLock          bool             `json:"genresLock,omitempty"`
	Tags                []string         `json:"tags,omitempty"`
	TagsLock            bool             `json:"tagsLock,omitempty"`
	Authors             []Author         `json:"authors,omitempty"`
	AuthorsLock         bool             `json:"authorsLock,omitempty"`
	AlternateTitles     []AlternateTitle `json:"alternateTitles,omitempty"`
	AlternateTitlesLock bool             `json:"alternateTitlesLock,omitempty"`
	Links               []WebLink        `json:"links,omitempty"`
	LinksLock           bool             `json:"linksLock,omitempty"`
	SharingLabels       []string         `json:"sharingLabels,omitempty"`
	SharingLabelsLock   bool             `json:"sharingLabelsLock,omitempty"`
	IsNSFW              bool             `json:"isNsfw,omitempty"`
	NSFWLock            bool             `json:"nsfwLock,omitempty"`
	OneShotOverride     bool             `json:"oneShotOverride,omitempty"`
	OrigSeriesName      string           `json:"origSeriesName,omitempty"`
}

type RetainedBookMetaSnapshot struct {
	Title           string   `json:"title,omitempty"`
	OrigFileName    string   `json:"origFileName,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	Number          string   `json:"number,omitempty"`
	NumberSort      *float64 `json:"numberSort,omitempty"`
	ReleaseDate     string   `json:"releaseDate,omitempty"`
	ISBN            string   `json:"isbn,omitempty"`
	Authors         []Author `json:"authors,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Links           []Link   `json:"links,omitempty"`
	TitleLock       bool     `json:"titleLock,omitempty"`
	SummaryLock     bool     `json:"summaryLock,omitempty"`
	NumberLock      bool     `json:"numberLock,omitempty"`
	NumberSortLock  bool     `json:"numberSortLock,omitempty"`
	ReleaseDateLock bool     `json:"releaseDateLock,omitempty"`
	ISBNLock        bool     `json:"isbnLock,omitempty"`
	AuthorsLock     bool     `json:"authorsLock,omitempty"`
	TagsLock        bool     `json:"tagsLock,omitempty"`
	LinksLock       bool     `json:"linksLock,omitempty"`
	BgmSubjectID    int64    `json:"bgmSubjectId,omitempty"`
	BgmCoverURL     string   `json:"bgmCoverUrl,omitempty"`
	BgmCoverPath    string   `json:"bgmCoverPath,omitempty"`
	BgmIsNSFW       bool     `json:"bgmIsNsfw,omitempty"`
	ExtSourceID     string   `json:"extSourceId,omitempty"`
	ExtEntryID      string   `json:"extEntryId,omitempty"`
	ExtCoverURL     string   `json:"extCoverUrl,omitempty"`
	ExtCoverPath    string   `json:"extCoverPath,omitempty"`
	CustomCoverPath string   `json:"customCoverPath,omitempty"`
	CustomCoverURL  string   `json:"customCoverUrl,omitempty"`
	CoverSource     string   `json:"coverSource,omitempty"`
	SeriesGroup     string   `json:"seriesGroup,omitempty"`
	StoryArc        string   `json:"storyArc,omitempty"`
	StoryArcNumber  string   `json:"storyArcNumber,omitempty"`
	MatchOrigin     string   `json:"matchOrigin,omitempty"`
	ExplicitEmpty   int      `json:"explicitEmpty,omitempty"`
}

type RetainedCollectionRef struct {
	CollectionID string `json:"collectionId"`
	Position     int    `json:"position"`
}

type RetainedReadListRef struct {
	ReadListID string `json:"readListId"`
	Position   int    `json:"position"`
}

type RetainedPayload struct {
	OrigSeriesName     string                      `json:"origSeriesName,omitempty"`
	SeriesBgmSubjectID int64                       `json:"seriesBgmSubjectId,omitempty"`
	SeriesExtSourceID  string                      `json:"seriesExtSourceId,omitempty"`
	SeriesExtEntryID   string                      `json:"seriesExtEntryId,omitempty"`
	Progress           []RetainedProgressEntry     `json:"progress,omitempty"`
	SeriesMeta         *RetainedSeriesMetaSnapshot `json:"seriesMeta,omitempty"`
	BookMeta           *RetainedBookMetaSnapshot   `json:"bookMeta,omitempty"`
	SourceBindings     []RetainedSourceBinding     `json:"sourceBindings,omitempty"`
	CoverRefs          []RetainedCoverRef          `json:"coverRefs,omitempty"`
	CollectionRefs     []RetainedCollectionRef     `json:"collectionRefs,omitempty"`
	ReadListRefs       []RetainedReadListRef       `json:"readListRefs,omitempty"`
}

type RetainedMatchTarget struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	ShortID     string `json:"-"`
	SeriesID    string `json:"seriesId"`
	SeriesShort string `json:"-"`
	BookID      string `json:"bookId,omitempty"`
	BookShort   string `json:"-"`
	Name        string `json:"name"`
	LibraryID   string `json:"libraryId"`
	LibraryName string `json:"libraryName"`
	MatchReason string `json:"matchReason"`
}

type RetainedRecordSummary struct {
	Record            RetainedUserRecord
	Payload           RetainedPayload
	ProgressUserCount int
	HasCustomCover    bool
	CollectionCount   int
	ReadListCount     int
	MatchedTarget     *RetainedMatchTarget
}

type RetainedRecordListResult struct {
	Items              []RetainedRecordSummary
	Total              int
	MatchedCount       int
	MatchedCountApprox bool
}

type RetainedEntityMatch struct {
	Record            RetainedUserRecord
	Payload           RetainedPayload
	TargetSeriesID    string
	TargetSeriesShort string
	TargetBookID      string
	TargetBookShort   string
	TargetBookName    string
	MatchReason       string
	ProgressUserCount int
	HasCustomCover    bool
	CollectionCount   int
	ReadListCount     int
}

type RetainedRestoreResult struct {
	RecordID            string
	RecordKind          string
	TargetID            string
	TargetSeriesID      string
	TargetBookID        string
	Restored            bool
	Consumed            bool
	MetaRestored        bool
	CoverRestored       bool
	ProgressRestored    int
	CollectionsRestored int
	ReadListsRestored   int
}

type RetainedBatchRestoreResult struct {
	RestoredCount int
	SkippedCount  int
	Results       []RetainedRestoreResult
}

func newRetainedRecordID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "ret_" + hex.EncodeToString(raw[:])
}

func RetainedSeriesNormTitle(name string) string {
	return cjk.NormalizeMatchKey(strings.TrimSpace(name))
}

func RetainedBookNormTitle(seriesName, bookName string) string {
	base := strings.TrimSpace(StripArchiveExt(strings.TrimSpace(bookName)))
	normBook := cjk.NormalizeMatchKey(base)
	normSeries := cjk.NormalizeMatchKey(strings.TrimSpace(seriesName))
	if normBook == "" {
		return normSeries
	}
	if normSeries == "" || normBook == normSeries || strings.Contains(normBook, normSeries) {
		return normBook
	}
	return cjk.NormalizeMatchKey(strings.TrimSpace(seriesName) + " " + base)
}

func isManualOrigin(origin string) bool {
	return origin == "manual" || origin == "agent"
}

func isCustomCoverSourceID(sourceID string) bool {
	switch strings.ToLower(strings.TrimSpace(sourceID)) {
	case CoverCandidateSourceManual, "agent", "custom", "user_uploaded":
		return true
	default:
		return false
	}
}

// stripKnownArchiveStem removes a trailing known archive extension (case-insensitive)
// and surrounding whitespace while preserving non-extension dots in titles/folders
// (such as "Dr. Stone" or "Re:Zero Vol.1").
func stripKnownArchiveStem(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	for _, ext := range archiveSuffixes {
		if len(trimmed) > len(ext) && hasSuffixASCIIFold(trimmed, ext) {
			return strings.TrimSpace(trimmed[:len(trimmed)-len(ext)])
		}
	}
	for _, ext := range []string{".kepub", ".cb7", ".7z"} {
		if len(trimmed) > len(ext) && hasSuffixASCIIFold(trimmed, ext) {
			return strings.TrimSpace(trimmed[:len(trimmed)-len(ext)])
		}
	}
	return trimmed
}

// isCustomRetainedTitle reports whether oldTitle is a genuinely customized or
// scraped title distinct from the old filename/folder stem (ignoring known
// archive extensions and outer whitespace).
func isCustomRetainedTitle(oldTitle, oldFileOrDirName string) bool {
	title := strings.TrimSpace(oldTitle)
	if title == "" {
		return false
	}
	oldStem := stripKnownArchiveStem(oldFileOrDirName)
	if oldStem == "" {
		return false
	}
	return stripKnownArchiveStem(title) != oldStem
}

func seriesMetaHasManualEdits(m SeriesMetadata) bool {
	if isManualOrigin(m.MatchOrigin) {
		return true
	}
	if m.CoverSource != "" && m.CoverSource != CoverSourceAuto {
		return true
	}
	return m.StatusLock || m.TitleLock || m.TitleSortLock || m.SummaryLock ||
		m.ReadingDirLock || m.PublisherLock || m.AgeRatingLock || m.LanguageLock ||
		m.TotalBookCountLock || m.ReleaseDateLock || m.GenresLock || m.TagsLock ||
		m.AuthorsLock || m.AlternateTitlesLock || m.LinksLock || m.SharingLabelsLock || m.NSFWLock
}

func bookMetaHasManualEdits(m BookMetadata) bool {
	if isManualOrigin(m.MatchOrigin) {
		return true
	}
	if m.CustomCoverPath != "" || m.CustomCoverURL != "" || m.CoverSource == "custom" {
		return true
	}
	if m.explicitEmpty != 0 {
		return true
	}
	return m.TitleLock || m.SummaryLock || m.NumberLock || m.NumberSortLock ||
		m.ReleaseDateLock || m.ISBNLock || m.AuthorsLock || m.TagsLock || m.LinksLock
}

func payloadHasCustomCover(p RetainedPayload) bool {
	if p.BookMeta != nil && (p.BookMeta.CustomCoverPath != "" || p.BookMeta.CustomCoverURL != "" || p.BookMeta.CoverSource == "custom") {
		return true
	}
	for _, c := range p.CoverRefs {
		if c.CoverKind == CoverKindImportedFile || isCustomCoverSourceID(c.SourceID) {
			return true
		}
	}
	return false
}

func parseRetainedPayload(raw string) RetainedPayload {
	var p RetainedPayload
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	return p
}

const retainedRecordColumns = `id,record_kind,orig_library_id,orig_library_name,orig_series_id,orig_book_id,
norm_title,orig_name,orig_file_name,file_size,file_sha1,bgm_subject_id,ext_source_id,series_ext_entry_id,ext_entry_id,
has_progress,has_manual_meta,has_collections,payload_json,deleted_at,updated_at`

func scanRetainedRecord(row interface{ Scan(...any) error }) (RetainedUserRecord, error) {
	var r RetainedUserRecord
	var hasProg, hasMeta, hasCol int
	err := row.Scan(
		&r.ID, &r.RecordKind, &r.OrigLibraryID, &r.OrigLibraryName, &r.OrigSeriesID, &r.OrigBookID,
		&r.NormTitle, &r.OrigName, &r.OrigFileName, &r.FileSize, &r.FileSHA1,
		&r.BgmSubjectID, &r.ExtSourceID, &r.SeriesExtEntryID, &r.ExtEntryID,
		&hasProg, &hasMeta, &hasCol, &r.PayloadJSON, &r.DeletedAt, &r.UpdatedAt,
	)
	if err != nil {
		return RetainedUserRecord{}, err
	}
	r.HasProgress = hasProg != 0
	r.HasManualMeta = hasMeta != 0
	r.HasCollections = hasCol != 0
	return r, nil
}

type bookParentSeriesIdentity struct {
	BgmSubjectID   int64
	SourceEntryIDs map[string]string
	SeriesName     string
	SeriesTitle    string
}

func (id bookParentSeriesIdentity) entryForSource(sourceID string) string {
	if sourceID == "" || len(id.SourceEntryIDs) == 0 {
		return ""
	}
	return id.SourceEntryIDs[sourceID]
}

func retainedBookParentIdentity(rec RetainedUserRecord, p RetainedPayload) bookParentSeriesIdentity {
	out := bookParentSeriesIdentity{
		BgmSubjectID: p.SeriesBgmSubjectID,
		SeriesName:   p.OrigSeriesName,
	}
	addSrc := func(srcID, entryID string) {
		srcID = strings.TrimSpace(srcID)
		entryID = strings.TrimSpace(entryID)
		if srcID == "" || entryID == "" {
			return
		}
		if out.SourceEntryIDs == nil {
			out.SourceEntryIDs = make(map[string]string, 2)
		}
		if _, exists := out.SourceEntryIDs[srcID]; !exists {
			out.SourceEntryIDs[srcID] = entryID
		}
	}
	if rec.ExtSourceID != "" && rec.SeriesExtEntryID != "" {
		addSrc(rec.ExtSourceID, rec.SeriesExtEntryID)
	}
	if p.SeriesExtSourceID != "" && p.SeriesExtEntryID != "" {
		addSrc(p.SeriesExtSourceID, p.SeriesExtEntryID)
	}
	for _, sb := range p.SourceBindings {
		if sb.SourceID != "" && sb.SeriesEntryID != "" {
			addSrc(sb.SourceID, sb.SeriesEntryID)
		}
	}
	return out
}

func collectNormSeriesNames(names ...string) []string {
	var out []string
	for _, n := range names {
		if nt := RetainedSeriesNormTitle(n); nt != "" && !slices.Contains(out, nt) {
			out = append(out, nt)
		}
	}
	return out
}

// bookParentSeriesMatches verifies that two book sides belong to the same parent series
// (same Bangumi series ID, same (ext_source_id, series_ext_entry_id), or same normalized
// series title, with explicit external ID conflicts always failing closed).
func bookParentSeriesMatches(a, b bookParentSeriesIdentity) bool {
	bgmMatched := false
	if a.BgmSubjectID > 0 && b.BgmSubjectID > 0 {
		if a.BgmSubjectID != b.BgmSubjectID {
			return false
		}
		bgmMatched = true
	}
	extMatched := false
	for src, aEntry := range a.SourceEntryIDs {
		if src == "" || aEntry == "" {
			continue
		}
		if bEntry := b.entryForSource(src); bEntry != "" {
			if aEntry != bEntry {
				return false
			}
			extMatched = true
		}
	}
	if bgmMatched || extMatched {
		return true
	}
	aNorms := collectNormSeriesNames(a.SeriesName, a.SeriesTitle)
	bNorms := collectNormSeriesNames(b.SeriesName, b.SeriesTitle)
	if len(aNorms) > 0 && len(bNorms) > 0 {
		for _, an := range aNorms {
			if slices.Contains(bNorms, an) {
				return true
			}
		}
		return false
	}
	return true
}

func queryRetainedRowsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]RetainedUserRecord, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RetainedUserRecord
	for rows.Next() {
		r, err := scanRetainedRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// IsBookCustomCoverRefRetained reports whether a book-covers/ filename is still protected
// by any retained_user_records entry (retained_cover_refs) OR by any live book_metadata row
// (via partial index idx_book_metadata_custom_cover_path) so shared files are never unlinked.
func (s *Store) IsBookCustomCoverRefRetained(ctx context.Context, fileName string) (bool, error) {
	raw := strings.TrimSpace(fileName)
	base := filepath.Base(raw)
	if base == "" || base == "." || base == ".." {
		return false, nil
	}
	candidates := []string{base, "book-covers/" + base}
	if raw != "" && raw != base && raw != "book-covers/"+base {
		candidates = append(candidates, raw)
	}
	args := make([]any, 0, 2+len(candidates))
	args = append(args, retainedCoverKindBookCustom, base)
	for _, c := range candidates {
		args = append(args, c)
	}
	var found bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM retained_cover_refs WHERE cover_kind=? AND cover_ref=?)
    OR EXISTS (SELECT 1 FROM book_metadata INDEXED BY idx_book_metadata_custom_cover_path
               WHERE custom_cover_path <> '' AND custom_cover_path IN `+Placeholders(len(candidates))+`)`,
		args...).Scan(&found)
	return found, err
}

func (s *Store) hasAnyRetainedRecords(ctx context.Context) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM retained_user_records INDEXED BY idx_retained_deleted_at LIMIT 1`).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// hasRetainedRecordsForCaller performs a single O(1) probe: non-admin callers short-circuit
// immediately via retained_progress_users PK when they have zero retained progress rows,
// while admin/unscoped callers short-circuit via idx_retained_deleted_at on empty vaults.
func (s *Store) hasRetainedRecordsForCaller(ctx context.Context) (bool, error) {
	if sc, ok := UserScopeFromContext(ctx); ok && !sc.IsAdmin {
		uid := strings.TrimSpace(sc.UserID)
		if uid == "" {
			return false, nil
		}
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM retained_progress_users WHERE user_id=? LIMIT 1`, uid).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	return s.hasAnyRetainedRecords(ctx)
}

func (s *Store) queryRetainedRows(ctx context.Context, query string, args ...any) ([]RetainedUserRecord, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RetainedUserRecord
	for rows.Next() {
		r, err := scanRetainedRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) loadLiveSeriesParentIdentity(ctx context.Context, seriesID, seriesName string) (bookParentSeriesIdentity, string, string, error) {
	parent := bookParentSeriesIdentity{SeriesName: seriesName}
	var bgmID int64
	var extSrc, extEntry, smTitle string
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(bgm_subject_id,0), COALESCE(ext_source_id,''), COALESCE(ext_entry_id,''), COALESCE(title,'')
FROM series_metadata WHERE series_id=?`, seriesID).Scan(&bgmID, &extSrc, &extEntry, &smTitle)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return parent, "", "", err
	}
	parent.BgmSubjectID = bgmID
	parent.SeriesTitle = smTitle
	if extSrc != "" && extEntry != "" {
		parent.SourceEntryIDs = map[string]string{extSrc: extEntry}
	}
	sbRows, err := s.db.QueryContext(ctx, `SELECT source_id, entry_id FROM series_source_bindings WHERE series_id=?`, seriesID)
	if err != nil {
		return parent, "", "", err
	}
	defer sbRows.Close()
	for sbRows.Next() {
		var srcID, eID string
		if err := sbRows.Scan(&srcID, &eID); err != nil {
			return parent, "", "", err
		}
		if srcID != "" && eID != "" {
			if parent.SourceEntryIDs == nil {
				parent.SourceEntryIDs = make(map[string]string)
			}
			if _, exists := parent.SourceEntryIDs[srcID]; !exists {
				parent.SourceEntryIDs[srcID] = eID
			}
		}
	}
	return parent, extSrc, extEntry, sbRows.Err()
}

// MatchRetainedForBook finds retained book records matching a live book strictly via partial indexes
// while verifying parent series identity to prevent cross-series ext_entry_id collisions.
func (s *Store) MatchRetainedForBook(ctx context.Context, book Book) ([]RetainedEntityMatch, error) {
	hasAny, err := s.hasRetainedRecordsForCaller(ctx)
	if err != nil || !hasAny {
		return nil, err
	}
	bm, _, err := s.BookMetadataByID(ctx, book.ID)
	if err != nil {
		return nil, err
	}
	var seriesName, seriesShort string
	_ = s.db.QueryRowContext(ctx, `SELECT name, short_id FROM series WHERE id=?`, book.SeriesID).Scan(&seriesName, &seriesShort)
	parent, _, _, err := s.loadLiveSeriesParentIdentity(ctx, book.SeriesID, seriesName)
	if err != nil {
		return nil, err
	}
	seriesExtForBook := ""
	if bm.ExtSourceID != "" && bm.ExtEntryID != "" {
		var boundSeriesEntry string
		_ = s.db.QueryRowContext(ctx, `
SELECT COALESCE(series_entry_id,'') FROM book_source_bindings
WHERE book_id=? AND source_id=? AND entry_id=?`, book.ID, bm.ExtSourceID, bm.ExtEntryID).Scan(&boundSeriesEntry)
		if boundSeriesEntry != "" {
			seriesExtForBook = boundSeriesEntry
			if parent.SourceEntryIDs == nil {
				parent.SourceEntryIDs = make(map[string]string)
			}
			parent.SourceEntryIDs[bm.ExtSourceID] = boundSeriesEntry
		} else {
			seriesExtForBook = parent.entryForSource(bm.ExtSourceID)
		}
	}

	seen := make(map[string]struct{})
	var matches []RetainedEntityMatch
	add := func(r RetainedUserRecord, reason string) {
		if r.RecordKind != RetainedKindBook {
			return
		}
		if _, dup := seen[r.ID]; dup {
			return
		}
		payload := parseRetainedPayload(r.PayloadJSON)
		if !bookParentSeriesMatches(parent, retainedBookParentIdentity(r, payload)) {
			return
		}
		seen[r.ID] = struct{}{}
		matches = append(matches, RetainedEntityMatch{
			Record:            r,
			Payload:           payload,
			TargetSeriesID:    book.SeriesID,
			TargetSeriesShort: seriesShort,
			TargetBookID:      book.ID,
			TargetBookShort:   book.ShortID,
			TargetBookName:    book.Name,
			MatchReason:       reason,
			ProgressUserCount: len(payload.Progress),
			HasCustomCover:    payloadHasCustomCover(payload),
			ReadListCount:     len(payload.ReadListRefs),
		})
	}

	// 1a. Exact Bangumi subject ID via idx_retained_bgm.
	if bm.BgmSubjectID > 0 {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id=? AND bgm_subject_id > 0 AND record_kind='book'`,
			bm.BgmSubjectID)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			add(r, "bgm_subject_id")
		}
	}
	// 1b. Scoped external key (ext_source_id, series_ext_entry_id, ext_entry_id) via idx_retained_book_ext.
	if bm.ExtSourceID != "" && seriesExtForBook != "" && bm.ExtEntryID != "" {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_book_ext WHERE ext_source_id=? AND series_ext_entry_id=? AND ext_entry_id=? AND record_kind='book' AND series_ext_entry_id <> '' AND ext_entry_id <> ''`,
			bm.ExtSourceID, seriesExtForBook, bm.ExtEntryID)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			add(r, "ext_entry_id")
		}
	}
	// 2. Exact filename + positive file size via idx_retained_file (verifying SHA1 and parent series).
	// Zero-size virtual chapters skip this branch and fall through to parent-scoped norm_title matching.
	bookNorm := RetainedBookNormTitle(seriesName, book.Name)
	if book.Name != "" && book.Size > 0 {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book'`,
			book.Name, book.Size)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if r.FileSize <= 0 {
				continue
			}
			if book.SHA1 != "" && r.FileSHA1 != "" && !strings.EqualFold(book.SHA1, r.FileSHA1) {
				continue
			}
			add(r, "file_name_size")
		}
	}
	// 3. Normalized title via idx_retained_norm_title.
	normCandidates := make([]string, 0, 2)
	if bookNorm != "" {
		normCandidates = append(normCandidates, bookNorm)
	}
	if bm.Title != "" {
		if nt := RetainedBookNormTitle(seriesName, bm.Title); nt != "" && !slices.Contains(normCandidates, nt) {
			normCandidates = append(normCandidates, nt)
		}
	}
	for _, nt := range normCandidates {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title=? AND norm_title <> '' AND record_kind='book'`,
			nt)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			add(r, "norm_title")
		}
	}
	return matches, nil
}

// MatchRetainedForSeries finds retained series records matching a live series AND retained
// book records matching the books inside this series using O(1) caller fast-path + batched
// IN(...) preloads (<= 10 SQL queries even for 500-volume series).
func (s *Store) MatchRetainedForSeries(ctx context.Context, series Series) ([]RetainedEntityMatch, error) {
	hasAny, err := s.hasRetainedRecordsForCaller(ctx)
	if err != nil || !hasAny {
		return nil, err
	}
	scope, hasScope := UserScopeFromContext(ctx)
	isNonAdmin := hasScope && !scope.IsAdmin

	parent, seriesExtSrc, seriesExtEntry, err := s.loadLiveSeriesParentIdentity(ctx, series.ID, series.Name)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	var matches []RetainedEntityMatch

	// 1. Series-level retained matching (admin/unscoped only; combined into a single UNION ALL query).
	if !isNonAdmin {
		normTitles := collectNormSeriesNames(series.Name, parent.SeriesTitle)
		var unionParts []string
		var unionArgs []any
		if parent.BgmSubjectID > 0 {
			unionParts = append(unionParts,
				`SELECT 1 AS _prio, `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id=? AND bgm_subject_id > 0 AND record_kind='series'`)
			unionArgs = append(unionArgs, parent.BgmSubjectID)
		}
		if seriesExtSrc != "" && seriesExtEntry != "" {
			unionParts = append(unionParts,
				`SELECT 2 AS _prio, `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_ext WHERE ext_source_id=? AND ext_entry_id=? AND ext_entry_id <> '' AND record_kind='series'`)
			unionArgs = append(unionArgs, seriesExtSrc, seriesExtEntry)
		}
		if len(normTitles) > 0 {
			unionParts = append(unionParts,
				`SELECT 3 AS _prio, `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title IN `+Placeholders(len(normTitles))+` AND norm_title <> '' AND record_kind='series'`)
			for _, nt := range normTitles {
				unionArgs = append(unionArgs, nt)
			}
		}
		if len(unionParts) > 0 {
			type prioRec struct {
				prio int
				rec  RetainedUserRecord
			}
			sRows, err := s.db.QueryContext(ctx, strings.Join(unionParts, " UNION ALL "), unionArgs...)
			if err != nil {
				return nil, err
			}
			defer sRows.Close()
			var seriesCands []prioRec
			for sRows.Next() {
				var prio int
				var r RetainedUserRecord
				var hasProg, hasMeta, hasCol int
				if err := sRows.Scan(
					&prio,
					&r.ID, &r.RecordKind, &r.OrigLibraryID, &r.OrigLibraryName, &r.OrigSeriesID, &r.OrigBookID,
					&r.NormTitle, &r.OrigName, &r.OrigFileName, &r.FileSize, &r.FileSHA1,
					&r.BgmSubjectID, &r.ExtSourceID, &r.SeriesExtEntryID, &r.ExtEntryID,
					&hasProg, &hasMeta, &hasCol, &r.PayloadJSON, &r.DeletedAt, &r.UpdatedAt,
				); err != nil {
					return nil, err
				}
				r.HasProgress = hasProg != 0
				r.HasManualMeta = hasMeta != 0
				r.HasCollections = hasCol != 0
				seriesCands = append(seriesCands, prioRec{prio: prio, rec: r})
			}
			if err := sRows.Err(); err != nil {
				return nil, err
			}
			_ = sRows.Close()
			slices.SortStableFunc(seriesCands, func(a, b prioRec) int {
				return a.prio - b.prio
			})
			for _, c := range seriesCands {
				if _, dup := seen[c.rec.ID]; dup {
					continue
				}
				seen[c.rec.ID] = struct{}{}
				reason := "norm_title"
				switch c.prio {
				case 1:
					reason = "bgm_subject_id"
				case 2:
					reason = "ext_entry_id"
				}
				payload := parseRetainedPayload(c.rec.PayloadJSON)
				matches = append(matches, RetainedEntityMatch{
					Record:            c.rec,
					Payload:           payload,
					TargetSeriesID:    series.ID,
					TargetSeriesShort: series.ShortID,
					MatchReason:       reason,
					ProgressUserCount: len(payload.Progress),
					HasCustomCover:    payloadHasCustomCover(payload),
					CollectionCount:   len(payload.CollectionRefs),
				})
			}
		}
	}

	// 2. Load up to 500 books + their metadata in a single LEFT JOIN query.
	type bookWithMeta struct {
		book             Book
		metaTitle        string
		bgmSubjectID     int64
		extSourceID      string
		extEntryID       string
		seriesExtEntryID string
		bookNorm         string
		metaTitleNorm    string
	}
	bRows, err := s.db.QueryContext(ctx, `
SELECT b.id, b.short_id, b.series_id, b.library_id, b.name, b.size, b.sha1,
       COALESCE(bm.title,''), COALESCE(bm.bgm_subject_id,0), COALESCE(bm.ext_source_id,''), COALESCE(bm.ext_entry_id,'')
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id=b.id
WHERE b.series_id=?
ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC
LIMIT 500`, series.ID)
	if err != nil {
		return nil, err
	}
	defer bRows.Close()
	var books []bookWithMeta
	needBookBindings := false
	for bRows.Next() {
		var bm bookWithMeta
		if err := bRows.Scan(
			&bm.book.ID, &bm.book.ShortID, &bm.book.SeriesID, &bm.book.LibraryID, &bm.book.Name, &bm.book.Size, &bm.book.SHA1,
			&bm.metaTitle, &bm.bgmSubjectID, &bm.extSourceID, &bm.extEntryID,
		); err != nil {
			return nil, err
		}
		if bm.extSourceID != "" && bm.extEntryID != "" {
			bm.seriesExtEntryID = parent.entryForSource(bm.extSourceID)
			if bm.seriesExtEntryID == "" {
				needBookBindings = true
			}
		}
		bm.bookNorm = RetainedBookNormTitle(series.Name, bm.book.Name)
		if bm.metaTitle != "" {
			if nt := RetainedBookNormTitle(series.Name, bm.metaTitle); nt != "" && nt != bm.bookNorm {
				bm.metaTitleNorm = nt
			}
		}
		books = append(books, bm)
	}
	if err := bRows.Err(); err != nil {
		return nil, err
	}
	_ = bRows.Close()

	if len(books) == 0 {
		return matches, nil
	}

	// Only query book_source_bindings if any book has an external binding whose series_entry_id
	// was not already resolved from series_metadata / series_source_bindings.
	if needBookBindings {
		bsbRows, err := s.db.QueryContext(ctx, `
SELECT bsb.book_id, bsb.source_id, COALESCE(bsb.series_entry_id,''), bsb.entry_id
FROM books b
JOIN book_source_bindings bsb ON bsb.book_id=b.id
WHERE b.series_id=?`, series.ID)
		if err != nil {
			return nil, err
		}
		defer bsbRows.Close()
		type bsbKey struct{ bookID, sourceID, entryID string }
		bsbSeries := make(map[bsbKey]string)
		for bsbRows.Next() {
			var bid, srcID, sEntry, eID string
			if err := bsbRows.Scan(&bid, &srcID, &sEntry, &eID); err != nil {
				return nil, err
			}
			if sEntry != "" {
				bsbSeries[bsbKey{bid, srcID, eID}] = sEntry
				if parent.SourceEntryIDs == nil {
					parent.SourceEntryIDs = make(map[string]string)
				}
				if _, exists := parent.SourceEntryIDs[srcID]; !exists {
					parent.SourceEntryIDs[srcID] = sEntry
				}
			}
		}
		if err := bsbRows.Err(); err != nil {
			return nil, err
		}
		_ = bsbRows.Close()
		for i := range books {
			if books[i].seriesExtEntryID == "" && books[i].extSourceID != "" && books[i].extEntryID != "" {
				books[i].seriesExtEntryID = bsbSeries[bsbKey{books[i].book.ID, books[i].extSourceID, books[i].extEntryID}]
			}
		}
	}

	// 3. Batch-preload all candidate retained book records via partial indexes (<= 4 queries total).
	type extSeriesPair struct{ sourceID, seriesEntryID string }
	type extBookKey struct{ sourceID, seriesEntryID, entryID string }
	type parsedRetainedBook struct {
		rec     RetainedUserRecord
		payload RetainedPayload
		parent  bookParentSeriesIdentity
	}

	bgmSet := make(map[int64]struct{})
	var bgmIDs []int64
	extPairSet := make(map[extSeriesPair]struct{})
	var extPairs []extSeriesPair
	fileSet := make(map[string]struct{})
	var fileNames []string
	normSet := make(map[string]struct{})
	var normTitles []string

	for _, b := range books {
		if b.bgmSubjectID > 0 {
			if _, ok := bgmSet[b.bgmSubjectID]; !ok {
				bgmSet[b.bgmSubjectID] = struct{}{}
				bgmIDs = append(bgmIDs, b.bgmSubjectID)
			}
		}
		if b.extSourceID != "" && b.seriesExtEntryID != "" && b.extEntryID != "" {
			pair := extSeriesPair{b.extSourceID, b.seriesExtEntryID}
			if _, ok := extPairSet[pair]; !ok {
				extPairSet[pair] = struct{}{}
				extPairs = append(extPairs, pair)
			}
		}
		if b.book.Name != "" && b.book.Size > 0 {
			if _, ok := fileSet[b.book.Name]; !ok {
				fileSet[b.book.Name] = struct{}{}
				fileNames = append(fileNames, b.book.Name)
			}
		}
		if b.bookNorm != "" {
			if _, ok := normSet[b.bookNorm]; !ok {
				normSet[b.bookNorm] = struct{}{}
				normTitles = append(normTitles, b.bookNorm)
			}
		}
		if b.metaTitleNorm != "" {
			if _, ok := normSet[b.metaTitleNorm]; !ok {
				normSet[b.metaTitleNorm] = struct{}{}
				normTitles = append(normTitles, b.metaTitleNorm)
			}
		}
	}

	parsedCache := make(map[string]*parsedRetainedBook)
	toParsed := func(r RetainedUserRecord) *parsedRetainedBook {
		if existing, ok := parsedCache[r.ID]; ok {
			return existing
		}
		p := parseRetainedPayload(r.PayloadJSON)
		item := &parsedRetainedBook{
			rec:     r,
			payload: p,
			parent:  retainedBookParentIdentity(r, p),
		}
		parsedCache[r.ID] = item
		return item
	}

	byBgm := make(map[int64][]*parsedRetainedBook)
	for start := 0; start < len(bgmIDs); start += retainedBatchInChunkSize {
		end := min(start+retainedBatchInChunkSize, len(bgmIDs))
		chunk := bgmIDs[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id IN `+Placeholders(len(chunk))+` AND bgm_subject_id > 0 AND record_kind='book'`,
			args...)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			item := toParsed(r)
			byBgm[r.BgmSubjectID] = append(byBgm[r.BgmSubjectID], item)
		}
	}

	byExt := make(map[extBookKey][]*parsedRetainedBook)
	for _, pair := range extPairs {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_book_ext WHERE ext_source_id=? AND series_ext_entry_id=? AND record_kind='book' AND series_ext_entry_id <> '' AND ext_entry_id <> ''`,
			pair.sourceID, pair.seriesEntryID)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			item := toParsed(r)
			k := extBookKey{r.ExtSourceID, r.SeriesExtEntryID, r.ExtEntryID}
			byExt[k] = append(byExt[k], item)
		}
	}

	byFile := make(map[string][]*parsedRetainedBook)
	for _, chunk := range chunkStrings(fileNames, retainedBatchInChunkSize) {
		args := make([]any, len(chunk))
		for i, fn := range chunk {
			args[i] = fn
		}
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name IN `+Placeholders(len(chunk))+` AND orig_file_name <> '' AND record_kind='book'`,
			args...)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			item := toParsed(r)
			byFile[r.OrigFileName] = append(byFile[r.OrigFileName], item)
		}
	}

	byNorm := make(map[string][]*parsedRetainedBook)
	for _, chunk := range chunkStrings(normTitles, retainedBatchInChunkSize) {
		args := make([]any, len(chunk))
		for i, nt := range chunk {
			args[i] = nt
		}
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title IN `+Placeholders(len(chunk))+` AND norm_title <> '' AND record_kind='book'`,
			args...)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			item := toParsed(r)
			byNorm[r.NormTitle] = append(byNorm[r.NormTitle], item)
		}
	}

	// 4. Exact in-memory matching per book (strict parent-series verification, zero DB queries).
	for _, b := range books {
		bookParent := parent
		if b.seriesExtEntryID != "" && b.extSourceID != "" && bookParent.entryForSource(b.extSourceID) == "" {
			cp := make(map[string]string, len(parent.SourceEntryIDs)+1)
			for k, v := range parent.SourceEntryIDs {
				cp[k] = v
			}
			cp[b.extSourceID] = b.seriesExtEntryID
			bookParent.SourceEntryIDs = cp
		}
		addBook := func(item *parsedRetainedBook, reason string) {
			if _, dup := seen[item.rec.ID]; dup {
				return
			}
			if !bookParentSeriesMatches(bookParent, item.parent) {
				return
			}
			seen[item.rec.ID] = struct{}{}
			matches = append(matches, RetainedEntityMatch{
				Record:            item.rec,
				Payload:           item.payload,
				TargetSeriesID:    series.ID,
				TargetSeriesShort: series.ShortID,
				TargetBookID:      b.book.ID,
				TargetBookShort:   b.book.ShortID,
				TargetBookName:    b.book.Name,
				MatchReason:       reason,
				ProgressUserCount: len(item.payload.Progress),
				HasCustomCover:    payloadHasCustomCover(item.payload),
				ReadListCount:     len(item.payload.ReadListRefs),
			})
		}

		if b.bgmSubjectID > 0 {
			for _, item := range byBgm[b.bgmSubjectID] {
				addBook(item, "bgm_subject_id")
			}
		}
		if b.extSourceID != "" && b.seriesExtEntryID != "" && b.extEntryID != "" {
			for _, item := range byExt[extBookKey{b.extSourceID, b.seriesExtEntryID, b.extEntryID}] {
				addBook(item, "ext_entry_id")
			}
		}
		if b.book.Name != "" && b.book.Size > 0 {
			for _, item := range byFile[b.book.Name] {
				if item.rec.FileSize <= 0 || item.rec.FileSize != b.book.Size {
					continue
				}
				if b.book.SHA1 != "" && item.rec.FileSHA1 != "" && !strings.EqualFold(b.book.SHA1, item.rec.FileSHA1) {
					continue
				}
				addBook(item, "file_name_size")
			}
		}
		if b.bookNorm != "" {
			for _, item := range byNorm[b.bookNorm] {
				addBook(item, "norm_title")
			}
		}
		if b.metaTitleNorm != "" {
			for _, item := range byNorm[b.metaTitleNorm] {
				addBook(item, "norm_title")
			}
		}
	}
	return matches, nil
}

// ListRetainedRecords paginates retained user records in SQL via idx_retained_deleted_at
// (ORDER BY deleted_at DESC, id DESC LIMIT ? OFFSET ?) and resolves live targets ONLY for
// the current page (or exact count when total <= 200), avoiding O(N) query explosions on
// large vaults.
func (s *Store) ListRetainedRecords(ctx context.Context, search string, page, size int) (RetainedRecordListResult, error) {
	if page < 0 {
		page = 0
	}
	if size <= 0 {
		size = 20
	}
	if size > 100 {
		size = 100
	}

	q := strings.TrimSpace(search)
	var whereSQL string
	var whereArgs []any
	if q != "" {
		qLower := strings.ToLower(q)
		qFolded := cjk.SearchKey(q)
		qNorm := cjk.NormalizeMatchKey(q)
		parts := []string{
			`instr(lower(orig_name), ?) > 0`,
			`instr(lower(orig_file_name), ?) > 0`,
			`instr(lower(orig_library_name), ?) > 0`,
		}
		whereArgs = append(whereArgs, qLower, qLower, qLower)
		if qFolded != "" {
			parts = append(parts,
				`cjk_contains(orig_name, ?)`,
				`cjk_contains(orig_file_name, ?)`,
				`cjk_contains(orig_library_name, ?)`,
			)
			whereArgs = append(whereArgs, qFolded, qFolded, qFolded)
		}
		if qNorm != "" {
			parts = append(parts, `(norm_title <> '' AND instr(norm_title, ?) > 0)`)
			whereArgs = append(whereArgs, qNorm)
		}
		whereSQL = ` WHERE (` + strings.Join(parts, ` OR `) + `)`
	}

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM retained_user_records`+whereSQL, whereArgs...).Scan(&total); err != nil {
		return RetainedRecordListResult{}, err
	}
	if total == 0 {
		return RetainedRecordListResult{Items: []RetainedRecordSummary{}, Total: 0}, nil
	}

	offset := page * size
	pageArgs := make([]any, 0, len(whereArgs)+2)
	pageArgs = append(pageArgs, whereArgs...)
	pageArgs = append(pageArgs, size, offset)
	pageRecs, err := s.queryRetainedRows(ctx,
		`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_deleted_at`+whereSQL+` ORDER BY deleted_at DESC, id DESC LIMIT ? OFFSET ?`,
		pageArgs...)
	if err != nil {
		return RetainedRecordListResult{}, err
	}

	libIDs, libNames, err := s.visibleTopLevelLibraries(ctx)
	if err != nil {
		return RetainedRecordListResult{}, err
	}

	items := make([]RetainedRecordSummary, 0, len(pageRecs))
	pageMatched := 0
	resolvedPageMatched := make(map[string]bool, len(pageRecs))
	for _, r := range pageRecs {
		payload := parseRetainedPayload(r.PayloadJSON)
		target, err := s.findLiveTargetForRetained(ctx, r, payload, libIDs, libNames)
		if err != nil {
			return RetainedRecordListResult{}, err
		}
		if target != nil {
			pageMatched++
			resolvedPageMatched[r.ID] = true
		} else {
			resolvedPageMatched[r.ID] = false
		}
		items = append(items, RetainedRecordSummary{
			Record:            r,
			Payload:           payload,
			ProgressUserCount: len(payload.Progress),
			HasCustomCover:    payloadHasCustomCover(payload),
			CollectionCount:   len(payload.CollectionRefs),
			ReadListCount:     len(payload.ReadListRefs),
			MatchedTarget:     target,
		})
	}

	matchedCount := pageMatched
	matchedApprox := false
	if total <= retainedExactMatchCountLimit {
		if !(offset == 0 && len(pageRecs) == total) {
			allArgs := make([]any, 0, len(whereArgs)+1)
			allArgs = append(allArgs, whereArgs...)
			allArgs = append(allArgs, retainedExactMatchCountLimit)
			smallRecs, err := s.queryRetainedRows(ctx,
				`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_deleted_at`+whereSQL+` ORDER BY deleted_at DESC, id DESC LIMIT ?`,
				allArgs...)
			if err != nil {
				return RetainedRecordListResult{}, err
			}
			exact := 0
			for _, r := range smallRecs {
				if hit, cached := resolvedPageMatched[r.ID]; cached {
					if hit {
						exact++
					}
					continue
				}
				target, err := s.findLiveTargetForRetained(ctx, r, parseRetainedPayload(r.PayloadJSON), libIDs, libNames)
				if err != nil {
					return RetainedRecordListResult{}, err
				}
				if target != nil {
					exact++
				}
			}
			matchedCount = exact
		}
	} else {
		matchedApprox = true
	}

	return RetainedRecordListResult{
		Items:              items,
		Total:              total,
		MatchedCount:       matchedCount,
		MatchedCountApprox: matchedApprox,
	}, nil
}

func (s *Store) RetainedRecordByID(ctx context.Context, recordID string) (RetainedUserRecord, error) {
	r, err := scanRetainedRecord(s.db.QueryRowContext(ctx,
		`SELECT `+retainedRecordColumns+` FROM retained_user_records WHERE id=?`, strings.TrimSpace(recordID)))
	if errors.Is(err, sql.ErrNoRows) {
		return RetainedUserRecord{}, ErrRetainedRecordNotFound
	}
	return r, err
}

func (s *Store) cleanupFreedRetainedCovers(ctx context.Context, importedRefs, bookCustomRefs []string) {
	if len(importedRefs) > 0 {
		if fn := s.importedCoverCleanup(); fn != nil {
			fn(ctx, importedRefs)
		}
	}
	if len(bookCustomRefs) > 0 {
		if fn := s.bookCustomCoverCleanup(); fn != nil {
			fn(ctx, bookCustomRefs)
		}
	}
}

// DeleteRetainedRecord permanently deletes a single retained record and cleans up any
// cover files that are no longer referenced anywhere.
func (s *Store) DeleteRetainedRecord(ctx context.Context, recordID string) error {
	recordID = strings.TrimSpace(recordID)
	if recordID == "" {
		return ErrRetainedRecordNotFound
	}
	var importedRefs, bookCustomRefs []string
	err := RetryOnBusyDefault(ctx, func() error {
		importedRefs = nil
		bookCustomRefs = nil
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT cover_kind, cover_ref FROM retained_cover_refs WHERE retained_id=?`, recordID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind, ref string
				if err := rows.Scan(&kind, &ref); err != nil {
					return err
				}
				switch kind {
				case retainedCoverKindImported:
					importedRefs = append(importedRefs, ref)
				case retainedCoverKindBookCustom:
					bookCustomRefs = append(bookCustomRefs, ref)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			_ = rows.Close()

			res, err := tx.ExecContext(ctx, `DELETE FROM retained_user_records WHERE id=?`, recordID)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return ErrRetainedRecordNotFound
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	s.cleanupFreedRetainedCovers(ctx, importedRefs, bookCustomRefs)
	return nil
}

// ClearRetainedRecords permanently deletes all retained records and cleans up any
// orphaned cover files no longer referenced by live catalog rows.
func (s *Store) ClearRetainedRecords(ctx context.Context) (int64, error) {
	var deleted int64
	var importedRefs, bookCustomRefs []string
	err := RetryOnBusyDefault(ctx, func() error {
		deleted = 0
		importedRefs = nil
		bookCustomRefs = nil
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT DISTINCT cover_kind, cover_ref FROM retained_cover_refs`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind, ref string
				if err := rows.Scan(&kind, &ref); err != nil {
					return err
				}
				switch kind {
				case retainedCoverKindImported:
					importedRefs = append(importedRefs, ref)
				case retainedCoverKindBookCustom:
					bookCustomRefs = append(bookCustomRefs, ref)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			_ = rows.Close()

			res, err := tx.ExecContext(ctx, `DELETE FROM retained_user_records`)
			if err != nil {
				return err
			}
			deleted, _ = res.RowsAffected()
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	s.cleanupFreedRetainedCovers(ctx, importedRefs, bookCustomRefs)
	return deleted, nil
}
