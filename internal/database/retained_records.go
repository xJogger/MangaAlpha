package database

// INVARIANT(§2.8)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
}

type RetainedBookMetaSnapshot struct {
	Title           string   `json:"title,omitempty"`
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

func distinctProgressUserIDsTx(ctx context.Context, tx *sql.Tx) ([]string, error) {
	// Skip-scan PRIMARY KEY(user_id, book_id) in O(U log N) without scanning book_read_progress.
	rows, err := tx.QueryContext(ctx, `
WITH RECURSIVE uids(uid) AS (
  SELECT min(user_id) FROM book_read_progress
  UNION ALL
  SELECT (SELECT min(user_id) FROM book_read_progress WHERE user_id > uids.uid)
  FROM uids WHERE uid IS NOT NULL
)
SELECT uid FROM uids WHERE uid IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		if uid != "" {
			out = append(out, uid)
		}
	}
	return out, rows.Err()
}

// retainDeletedBooksTx atomically snapshots books about to be deleted when they carry
// reading progress, manual/locked metadata, custom/imported covers, or readlist memberships.
// Pure blank books produce zero rows. Returns imported_file cover_refs protected by retention.
func retainDeletedBooksTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string, bookIDs []string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	if len(bookIDs) == 0 {
		return protected, nil
	}
	progressUsers, err := distinctProgressUserIDsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := nowText()

	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}

		// 1. Progress via PRIMARY KEY(user_id, book_id) seek.
		progByBook := make(map[string][]RetainedProgressEntry)
		if len(progressUsers) > 0 {
			for _, uChunk := range chunkStrings(progressUsers, 64) {
				pArgs := make([]any, 0, len(uChunk)+len(chunk))
				for _, u := range uChunk {
					pArgs = append(pArgs, u)
				}
				pArgs = append(pArgs, args...)
				if err := func() error {
					rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT user_id, book_id, completed, page, COALESCE(read_date,''), COALESCE(completed_at,''), updated_at
FROM book_read_progress
WHERE user_id IN (?...)
  AND book_id IN (?...)
  AND (COALESCE(page,0) > 0 OR completed = 1)`, len(uChunk), len(chunk)), pArgs...)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var uid, bid, readDate, completedAt, updatedAt string
						var completed int
						var page sql.NullInt64
						if err := rows.Scan(&uid, &bid, &completed, &page, &readDate, &completedAt, &updatedAt); err != nil {
							return err
						}
						var pagePtr *int
						if page.Valid && page.Int64 > 0 {
							v := int(page.Int64)
							pagePtr = &v
						}
						progByBook[bid] = append(progByBook[bid], RetainedProgressEntry{
							UserID:      uid,
							Page:        pagePtr,
							Completed:   completed != 0,
							ReadDate:    readDate,
							CompletedAt: completedAt,
							UpdatedAt:   updatedAt,
						})
					}
					return rows.Err()
				}(); err != nil {
					return nil, err
				}
			}
		}

		// 2. Book metadata via PK(book_id).
		metaByBook := make(map[string]BookMetadata)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				bm, err := scanBookMetadata(rows)
				if err != nil {
					return err
				}
				metaByBook[bm.BookID] = bm
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 3. Book cover candidates via PK(book_id, source_id).
		coversByBook := make(map[string][]BookCoverCandidate)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookCoverCandidateColumns+` FROM book_cover_candidates WHERE book_id IN (?...) ORDER BY book_id, rank_order, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				c, err := scanBookCoverCandidate(rows)
				if err != nil {
					return err
				}
				coversByBook[c.BookID] = append(coversByBook[c.BookID], c)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 4. Book source bindings via PK(book_id, source_id).
		bindingsByBook := make(map[string][]BookSourceBinding)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+bookSourceBindingColumns+` FROM book_source_bindings WHERE book_id IN (?...) ORDER BY book_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				b, err := scanBookSourceBinding(rows)
				if err != nil {
					return err
				}
				bindingsByBook[b.BookID] = append(bindingsByBook[b.BookID], b)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// 5. Readlist memberships via idx_readlist_books_book(book_id, readlist_id).
		readlistsByBook := make(map[string][]RetainedReadListRef)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT book_id, readlist_id, position FROM readlist_books WHERE book_id IN (?...) ORDER BY book_id, readlist_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid, rlid string
				var pos int
				if err := rows.Scan(&bid, &rlid, &pos); err != nil {
					return err
				}
				readlistsByBook[bid] = append(readlistsByBook[bid], RetainedReadListRef{
					ReadListID: rlid,
					Position:   pos,
				})
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// Identify strictly qualifying books (blank books produce ZERO writes).
		var qualifyingIDs []string
		qualManual := make(map[string]bool)
		for _, bid := range chunk {
			hasProg := len(progByBook[bid]) > 0
			hasRL := len(readlistsByBook[bid]) > 0
			hasMeta := false
			if bm, ok := metaByBook[bid]; ok && bookMetaHasManualEdits(bm) {
				hasMeta = true
			}
			if !hasMeta {
				for _, sb := range bindingsByBook[bid] {
					if isManualOrigin(sb.MatchOrigin) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta {
				for _, c := range coversByBook[bid] {
					if isCustomCoverSourceID(c.SourceID) {
						hasMeta = true
						break
					}
				}
			}
			if hasProg || hasMeta || hasRL {
				qualifyingIDs = append(qualifyingIDs, bid)
				qualManual[bid] = hasMeta
			}
		}
		if len(qualifyingIDs) == 0 {
			continue
		}

		qArgs := make([]any, len(qualifyingIDs))
		for i, bid := range qualifyingIDs {
			qArgs[i] = bid
		}
		type bookCore struct {
			id, seriesID, name, sha1, seriesName string
			size                                 int64
			numberSort                           float64
		}
		cores := make(map[string]bookCore, len(qualifyingIDs))
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.series_id, b.name, b.size, b.sha1, b.effective_number_sort, COALESCE(s.name,'')
FROM books b
LEFT JOIN series s ON s.id=b.series_id
WHERE b.id IN (?...)`, len(qualifyingIDs)), qArgs...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bc bookCore
				if err := rows.Scan(&bc.id, &bc.seriesID, &bc.name, &bc.size, &bc.sha1, &bc.numberSort, &bc.seriesName); err != nil {
					return err
				}
				cores[bc.id] = bc
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		// Load parent series external identities (series_metadata + series_source_bindings)
		// so book records never collide across series on per-series ext_entry_id (e.g. "01.zip").
		type parentSeriesInfo struct {
			bgmID       int64
			extSourceID string
			extEntryID  string
			title       string
		}
		parentSeriesMeta := make(map[string]parentSeriesInfo)
		parentSeriesBindings := make(map[string]map[string]string)
		{
			parentSeen := make(map[string]struct{}, len(cores))
			parentIDs := make([]string, 0, len(cores))
			for _, bc := range cores {
				if bc.seriesID == "" {
					continue
				}
				if _, dup := parentSeen[bc.seriesID]; dup {
					continue
				}
				parentSeen[bc.seriesID] = struct{}{}
				parentIDs = append(parentIDs, bc.seriesID)
			}
			for _, sChunk := range chunkStrings(parentIDs, sqlInChunkSize) {
				sArgs := make([]any, len(sChunk))
				for i, sid := range sChunk {
					sArgs[i] = sid
				}
				if err := func() error {
					sRows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT series_id, COALESCE(bgm_subject_id, 0), COALESCE(ext_source_id, ''), COALESCE(ext_entry_id, ''), COALESCE(title, '')
FROM series_metadata
WHERE series_id IN (?...)`, len(sChunk)), sArgs...)
					if err != nil {
						return err
					}
					defer sRows.Close()
					for sRows.Next() {
						var sid string
						var info parentSeriesInfo
						if err := sRows.Scan(&sid, &info.bgmID, &info.extSourceID, &info.extEntryID, &info.title); err != nil {
							return err
						}
						parentSeriesMeta[sid] = info
					}
					return sRows.Err()
				}(); err != nil {
					return nil, err
				}

				if err := func() error {
					sbRows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT series_id, source_id, entry_id
FROM series_source_bindings
WHERE series_id IN (?...)`, len(sChunk)), sArgs...)
					if err != nil {
						return err
					}
					defer sbRows.Close()
					for sbRows.Next() {
						var sid, srcID, eID string
						if err := sbRows.Scan(&sid, &srcID, &eID); err != nil {
							return err
						}
						if srcID == "" || eID == "" {
							continue
						}
						if parentSeriesBindings[sid] == nil {
							parentSeriesBindings[sid] = make(map[string]string)
						}
						parentSeriesBindings[sid][srcID] = eID
					}
					return sbRows.Err()
				}(); err != nil {
					return nil, err
				}
			}
		}

		for _, bid := range qualifyingIDs {
			bc, ok := cores[bid]
			if !ok {
				continue
			}
			bm, hasBM := metaByBook[bid]
			pm := parentSeriesMeta[bc.seriesID]
			progs := progByBook[bid]
			for i := range progs {
				progs[i].OrigBookID = bc.id
				progs[i].OrigFileName = bc.name
				progs[i].FileSize = bc.size
				progs[i].NumberSort = bc.numberSort
			}

			var payload RetainedPayload
			payload.OrigSeriesName = bc.seriesName
			if strings.TrimSpace(payload.OrigSeriesName) == "" && strings.TrimSpace(pm.title) != "" {
				payload.OrigSeriesName = strings.TrimSpace(pm.title)
			}
			if pm.bgmID > 0 {
				payload.SeriesBgmSubjectID = pm.bgmID
			}
			payload.Progress = progs
			payload.ReadListRefs = readlistsByBook[bid]

			var bgmID int64
			var extSrc, extEntry, seriesExtEntry string
			if hasBM {
				bgmID = bm.BgmSubjectID
				extSrc = bm.ExtSourceID
				extEntry = bm.ExtEntryID
			}
			if extSrc != "" && extEntry != "" {
				for _, sb := range bindingsByBook[bid] {
					if sb.SourceID == extSrc && sb.EntryID == extEntry && sb.SeriesEntryID != "" {
						seriesExtEntry = sb.SeriesEntryID
						break
					}
				}
				if seriesExtEntry == "" && pm.extSourceID == extSrc && pm.extEntryID != "" {
					seriesExtEntry = pm.extEntryID
				}
				if seriesExtEntry == "" {
					seriesExtEntry = parentSeriesBindings[bc.seriesID][extSrc]
				}
			}
			if seriesExtEntry != "" {
				payload.SeriesExtSourceID = extSrc
				payload.SeriesExtEntryID = seriesExtEntry
			} else if pm.extSourceID != "" && pm.extEntryID != "" {
				payload.SeriesExtSourceID = pm.extSourceID
				payload.SeriesExtEntryID = pm.extEntryID
			}
			if qualManual[bid] {
				if hasBM {
					payload.BookMeta = &RetainedBookMetaSnapshot{
						Title:           bm.Title,
						Summary:         bm.Summary,
						Number:          bm.Number,
						NumberSort:      bm.NumberSort,
						ReleaseDate:     bm.ReleaseDate,
						ISBN:            bm.ISBN,
						Authors:         bm.Authors,
						Tags:            bm.Tags,
						Links:           bm.Links,
						TitleLock:       bm.TitleLock,
						SummaryLock:     bm.SummaryLock,
						NumberLock:      bm.NumberLock,
						NumberSortLock:  bm.NumberSortLock,
						ReleaseDateLock: bm.ReleaseDateLock,
						ISBNLock:        bm.ISBNLock,
						AuthorsLock:     bm.AuthorsLock,
						TagsLock:        bm.TagsLock,
						LinksLock:       bm.LinksLock,
						BgmSubjectID:    bm.BgmSubjectID,
						BgmCoverURL:     bm.BgmCoverURL,
						BgmCoverPath:    bm.BgmCoverPath,
						BgmIsNSFW:       bm.BgmIsNSFW,
						ExtSourceID:     bm.ExtSourceID,
						ExtEntryID:      bm.ExtEntryID,
						ExtCoverURL:     bm.ExtCoverURL,
						ExtCoverPath:    bm.ExtCoverPath,
						CustomCoverPath: bm.CustomCoverPath,
						CustomCoverURL:  bm.CustomCoverURL,
						CoverSource:     bm.CoverSource,
						SeriesGroup:     bm.SeriesGroup,
						StoryArc:        bm.StoryArc,
						StoryArcNumber:  bm.StoryArcNumber,
						MatchOrigin:     bm.MatchOrigin,
						ExplicitEmpty:   bm.explicitEmpty,
					}
				}
				for _, sb := range bindingsByBook[bid] {
					if isManualOrigin(sb.MatchOrigin) || (hasBM && isManualOrigin(bm.MatchOrigin)) {
						payload.SourceBindings = append(payload.SourceBindings, RetainedSourceBinding{
							SourceID:         sb.SourceID,
							SeriesEntryID:    sb.SeriesEntryID,
							EntryID:          sb.EntryID,
							MatchOrigin:      sb.MatchOrigin,
							Confidence:       sb.Confidence,
							SourceGeneration: sb.SourceGeneration,
						})
					}
				}
			}
			// Protect imported_file and manual covers whenever a book is retained.
			for _, c := range coversByBook[bid] {
				if c.CoverKind == CoverKindImportedFile || isCustomCoverSourceID(c.SourceID) {
					payload.CoverRefs = append(payload.CoverRefs, RetainedCoverRef{
						SourceID:         c.SourceID,
						EntryID:          c.EntryID,
						SeriesEntryID:    c.SeriesEntryID,
						CoverKind:        c.CoverKind,
						CoverRef:         c.CoverRef,
						IsNSFW:           c.IsNSFW,
						NSFWKnown:        c.NSFWKnown,
						RankOrder:        c.RankOrder,
						SourceGeneration: c.SourceGeneration,
					})
					if c.CoverKind == CoverKindImportedFile && c.CoverRef != "" {
						protected[c.CoverRef] = struct{}{}
					}
				}
			}

			origDisplayName := strings.TrimSpace(bc.name)
			if hasBM && strings.TrimSpace(bm.Title) != "" && qualManual[bid] {
				origDisplayName = strings.TrimSpace(bm.Title)
			}
			rec := RetainedUserRecord{
				RecordKind:       RetainedKindBook,
				OrigLibraryID:    libraryID,
				OrigLibraryName:  libraryName,
				OrigSeriesID:     bc.seriesID,
				OrigBookID:       bc.id,
				NormTitle:        RetainedBookNormTitle(bc.seriesName, bc.name),
				OrigName:         origDisplayName,
				OrigFileName:     bc.name,
				FileSize:         bc.size,
				FileSHA1:         bc.sha1,
				BgmSubjectID:     bgmID,
				ExtSourceID:      extSrc,
				SeriesExtEntryID: seriesExtEntry,
				ExtEntryID:       extEntry,
				HasProgress:      len(payload.Progress) > 0,
				HasManualMeta:    qualManual[bid],
				HasCollections:   len(payload.ReadListRefs) > 0,
				DeletedAt:        now,
				UpdatedAt:        now,
			}
			if _, err := upsertRetainedRecordTx(ctx, tx, rec, payload); err != nil {
				return nil, err
			}
		}
	}
	return protected, nil
}

// retainDeletedSeriesTx atomically snapshots series about to be deleted when they carry
// manual/locked metadata, manual/custom covers, one_shot_override, or collection memberships.
// Pure blank series produce zero rows. Returns imported_file cover_refs protected by retention.
func retainDeletedSeriesTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string, seriesIDs []string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	if len(seriesIDs) == 0 {
		return protected, nil
	}
	now := nowText()

	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}

		type seriesCore struct {
			id, name        string
			oneShotOverride bool
		}
		cores := make(map[string]seriesCore, len(chunk))
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id, name, one_shot_override FROM series WHERE id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sc seriesCore
				var ov int
				if err := rows.Scan(&sc.id, &sc.name, &ov); err != nil {
					return err
				}
				sc.oneShotOverride = ov != 0
				cores[sc.id] = sc
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		metaBySeries := make(map[string]SeriesMetadata)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				sm, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				metaBySeries[sm.SeriesID] = sm
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		coversBySeries := make(map[string][]SeriesCoverCandidate)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesCoverCandidateColumns+` FROM series_cover_candidates WHERE series_id IN (?...) ORDER BY series_id, rank_order, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				c, err := scanSeriesCoverCandidate(rows)
				if err != nil {
					return err
				}
				coversBySeries[c.SeriesID] = append(coversBySeries[c.SeriesID], c)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		bindingsBySeries := make(map[string][]SeriesSourceBinding)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT `+seriesSourceBindingColumns+` FROM series_source_bindings WHERE series_id IN (?...) ORDER BY series_id, source_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				sb, err := scanSeriesSourceBinding(rows)
				if err != nil {
					return err
				}
				bindingsBySeries[sb.SeriesID] = append(bindingsBySeries[sb.SeriesID], sb)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		colsBySeries := make(map[string][]RetainedCollectionRef)
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, collection_id, position FROM collection_series WHERE series_id IN (?...) ORDER BY series_id, collection_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid, cid string
				var pos int
				if err := rows.Scan(&sid, &cid, &pos); err != nil {
					return err
				}
				colsBySeries[sid] = append(colsBySeries[sid], RetainedCollectionRef{
					CollectionID: cid,
					Position:     pos,
				})
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}

		for _, sid := range chunk {
			sc, ok := cores[sid]
			if !ok {
				continue
			}
			sm, hasSM := metaBySeries[sid]
			hasCol := len(colsBySeries[sid]) > 0
			hasMeta := sc.oneShotOverride
			if hasSM && seriesMetaHasManualEdits(sm) {
				hasMeta = true
			}
			if !hasMeta {
				for _, sb := range bindingsBySeries[sid] {
					if isManualOrigin(sb.MatchOrigin) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta {
				for _, c := range coversBySeries[sid] {
					if isCustomCoverSourceID(c.SourceID) {
						hasMeta = true
						break
					}
				}
			}
			if !hasMeta && !hasCol {
				continue
			}

			var payload RetainedPayload
			payload.CollectionRefs = colsBySeries[sid]
			var bgmID int64
			var extSrc, extEntry string
			if hasSM {
				if sm.BgmSubjectID != nil {
					bgmID = *sm.BgmSubjectID
				}
				extSrc = sm.ExtSourceID
				extEntry = sm.ExtEntryID
			}
			if hasMeta {
				snap := &RetainedSeriesMetaSnapshot{OneShotOverride: sc.oneShotOverride}
				if hasSM {
					snap.BgmSubjectID = sm.BgmSubjectID
					snap.ExtSourceID = sm.ExtSourceID
					snap.ExtEntryID = sm.ExtEntryID
					snap.ExtCoverURL = sm.ExtCoverURL
					snap.ExtCoverPath = sm.ExtCoverPath
					snap.MatchOrigin = sm.MatchOrigin
					snap.ScrapeStatus = sm.ScrapeStatus
					snap.ScrapeConfidence = sm.ScrapeConfidence
					snap.CoverSource = sm.CoverSource
					snap.BgmCoverURL = sm.BgmCoverURL
					snap.BgmCoverPath = sm.BgmCoverPath
					snap.BgmScore = sm.BgmScore
					snap.BgmRank = sm.BgmRank
					snap.Status = sm.Status
					snap.StatusLock = sm.StatusLock
					snap.Title = sm.Title
					snap.TitleLock = sm.TitleLock
					snap.TitleSort = sm.TitleSort
					snap.TitleSortLock = sm.TitleSortLock
					snap.Summary = sm.Summary
					snap.SummaryLock = sm.SummaryLock
					snap.ReadingDirection = sm.ReadingDirection
					snap.ReadingDirLock = sm.ReadingDirLock
					snap.Publisher = sm.Publisher
					snap.PublisherLock = sm.PublisherLock
					snap.AgeRating = sm.AgeRating
					snap.AgeRatingLock = sm.AgeRatingLock
					snap.Language = sm.Language
					snap.LanguageLock = sm.LanguageLock
					snap.TotalBookCount = sm.TotalBookCount
					snap.TotalEpisodeCount = sm.TotalEpisodeCount
					snap.TotalBookCountLock = sm.TotalBookCountLock
					snap.ReleaseDate = sm.ReleaseDate
					snap.ReleaseDateLock = sm.ReleaseDateLock
					snap.Genres = sm.Genres
					snap.GenresLock = sm.GenresLock
					snap.Tags = sm.Tags
					snap.TagsLock = sm.TagsLock
					snap.Authors = sm.Authors
					snap.AuthorsLock = sm.AuthorsLock
					snap.AlternateTitles = sm.AlternateTitles
					snap.AlternateTitlesLock = sm.AlternateTitlesLock
					snap.Links = sm.Links
					snap.LinksLock = sm.LinksLock
					snap.SharingLabels = sm.SharingLabels
					snap.SharingLabelsLock = sm.SharingLabelsLock
					snap.IsNSFW = sm.IsNSFW
					snap.NSFWLock = sm.NSFWLock
				}
				payload.SeriesMeta = snap
				for _, sb := range bindingsBySeries[sid] {
					if isManualOrigin(sb.MatchOrigin) || (hasSM && isManualOrigin(sm.MatchOrigin)) {
						payload.SourceBindings = append(payload.SourceBindings, RetainedSourceBinding{
							SourceID:         sb.SourceID,
							EntryID:          sb.EntryID,
							MatchOrigin:      sb.MatchOrigin,
							Confidence:       sb.Confidence,
							SourceGeneration: sb.SourceGeneration,
						})
					}
				}
			}
			for _, c := range coversBySeries[sid] {
				if c.CoverKind == CoverKindImportedFile || isCustomCoverSourceID(c.SourceID) {
					payload.CoverRefs = append(payload.CoverRefs, RetainedCoverRef{
						SourceID:         c.SourceID,
						EntryID:          c.EntryID,
						CoverKind:        c.CoverKind,
						CoverRef:         c.CoverRef,
						IsNSFW:           c.IsNSFW,
						NSFWKnown:        c.NSFWKnown,
						RankOrder:        c.RankOrder,
						SourceGeneration: c.SourceGeneration,
					})
					if c.CoverKind == CoverKindImportedFile && c.CoverRef != "" {
						protected[c.CoverRef] = struct{}{}
					}
				}
			}

			normTitle := RetainedSeriesNormTitle(sc.name)
			if normTitle == "" && hasSM {
				normTitle = RetainedSeriesNormTitle(sm.Title)
			}
			origDisplayName := strings.TrimSpace(sc.name)
			if origDisplayName == "" && hasSM {
				origDisplayName = strings.TrimSpace(sm.Title)
			}
			rec := RetainedUserRecord{
				RecordKind:      RetainedKindSeries,
				OrigLibraryID:   libraryID,
				OrigLibraryName: libraryName,
				OrigSeriesID:    sc.id,
				NormTitle:       normTitle,
				OrigName:        origDisplayName,
				BgmSubjectID:    bgmID,
				ExtSourceID:     extSrc,
				ExtEntryID:      extEntry,
				HasProgress:     false,
				HasManualMeta:   hasMeta,
				HasCollections:  hasCol,
				DeletedAt:       now,
				UpdatedAt:       now,
			}
			if _, err := upsertRetainedRecordTx(ctx, tx, rec, payload); err != nil {
				return nil, err
			}
		}
	}
	return protected, nil
}

// retainLibraryRecordsTx streams a physical library's series and books in bounded chunks
// during DeleteLibraryWithOptions(RetainUserRecords: true) so large libraries never load
// all rows at once or trigger full table scans.
func retainLibraryRecordsTx(ctx context.Context, tx *sql.Tx, libraryID, libraryName string) (map[string]struct{}, error) {
	protected := make(map[string]struct{})
	seriesIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM series WHERE library_id=? ORDER BY id`, libraryID)
	if err != nil {
		return nil, err
	}
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		bookIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM books WHERE series_id IN `+Placeholders(len(chunk))+` ORDER BY id`, args...)
		if err != nil {
			return nil, err
		}
		bookRefs, err := retainDeletedBooksTx(ctx, tx, libraryID, libraryName, bookIDs)
		if err != nil {
			return nil, err
		}
		for ref := range bookRefs {
			protected[ref] = struct{}{}
		}
		seriesRefs, err := retainDeletedSeriesTx(ctx, tx, libraryID, libraryName, chunk)
		if err != nil {
			return nil, err
		}
		for ref := range seriesRefs {
			protected[ref] = struct{}{}
		}
	}
	return protected, nil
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

func findExistingRetainedForMergeTx(ctx context.Context, tx *sql.Tx, cand RetainedUserRecord, candPayload RetainedPayload) (RetainedUserRecord, bool, error) {
	tryOne := func(query string, args ...any) (RetainedUserRecord, bool, error) {
		r, err := scanRetainedRecord(tx.QueryRowContext(ctx, query, args...))
		if errors.Is(err, sql.ErrNoRows) {
			return RetainedUserRecord{}, false, nil
		}
		return r, err == nil, err
	}
	if cand.RecordKind == RetainedKindSeries && cand.OrigLibraryID != "" && cand.OrigSeriesID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_orig_series WHERE orig_library_id=? AND orig_series_id=? AND record_kind='series' AND orig_series_id <> '' LIMIT 1`,
			cand.OrigLibraryID, cand.OrigSeriesID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	if cand.RecordKind == RetainedKindBook && cand.OrigLibraryID != "" && cand.OrigBookID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_orig_book WHERE orig_library_id=? AND orig_book_id=? AND record_kind='book' AND orig_book_id <> '' LIMIT 1`,
			cand.OrigLibraryID, cand.OrigBookID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	candParent := retainedBookParentIdentity(cand, candPayload)
	if cand.BgmSubjectID > 0 {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id=? AND bgm_subject_id > 0 AND record_kind=? LIMIT 20`,
			cand.BgmSubjectID, cand.RecordKind,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.RecordKind == RetainedKindBook && !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, parseRetainedPayload(r.PayloadJSON))) {
				continue
			}
			return r, true, nil
		}
	}
	if cand.RecordKind == RetainedKindSeries && cand.ExtSourceID != "" && cand.ExtEntryID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_ext WHERE ext_source_id=? AND ext_entry_id=? AND ext_entry_id <> '' AND record_kind='series' LIMIT 1`,
			cand.ExtSourceID, cand.ExtEntryID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	// Single-volume external merge MUST include series_ext_entry_id so per-series book_keys
	// (such as "01.zip" in mangaalpha_meta) never collide across different series.
	if cand.RecordKind == RetainedKindBook && cand.ExtSourceID != "" && cand.SeriesExtEntryID != "" && cand.ExtEntryID != "" {
		if r, ok, err := tryOne(
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_book_ext WHERE ext_source_id=? AND series_ext_entry_id=? AND ext_entry_id=? AND record_kind='book' AND series_ext_entry_id <> '' AND ext_entry_id <> '' LIMIT 1`,
			cand.ExtSourceID, cand.SeriesExtEntryID, cand.ExtEntryID,
		); err != nil || ok {
			return r, ok, err
		}
	}
	if cand.RecordKind == RetainedKindBook && cand.OrigFileName != "" {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book' LIMIT 50`,
			cand.OrigFileName, cand.FileSize,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.FileSHA1 != "" && r.FileSHA1 != "" && !strings.EqualFold(cand.FileSHA1, r.FileSHA1) {
				continue
			}
			if !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, parseRetainedPayload(r.PayloadJSON))) {
				continue
			}
			if cand.FileSize > 0 || cand.NormTitle == "" || r.NormTitle == "" || r.NormTitle == cand.NormTitle {
				return r, true, nil
			}
		}
	}
	if cand.NormTitle != "" {
		recs, err := queryRetainedRowsTx(ctx, tx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title=? AND norm_title <> '' AND record_kind=? LIMIT 50`,
			cand.NormTitle, cand.RecordKind,
		)
		if err != nil {
			return RetainedUserRecord{}, false, err
		}
		for _, r := range recs {
			if cand.RecordKind == RetainedKindSeries {
				if cand.BgmSubjectID > 0 && r.BgmSubjectID > 0 && cand.BgmSubjectID != r.BgmSubjectID {
					continue
				}
				if cand.ExtSourceID != "" && cand.ExtEntryID != "" && r.ExtSourceID == cand.ExtSourceID && r.ExtEntryID != "" && r.ExtEntryID != cand.ExtEntryID {
					continue
				}
				// Without a shared external ID, fallback title merge stays scoped to orig_library_id
				// so different-language/edition series with the same title across libraries never clobber each other.
				if r.OrigLibraryID != cand.OrigLibraryID {
					continue
				}
				return r, true, nil
			}
			rPayload := parseRetainedPayload(r.PayloadJSON)
			if !bookParentSeriesMatches(candParent, retainedBookParentIdentity(r, rPayload)) {
				continue
			}
			hasSharedParentExt := (candPayload.SeriesBgmSubjectID > 0 && candPayload.SeriesBgmSubjectID == rPayload.SeriesBgmSubjectID) ||
				(cand.ExtSourceID != "" && cand.SeriesExtEntryID != "" && r.ExtSourceID == cand.ExtSourceID && r.SeriesExtEntryID == cand.SeriesExtEntryID)
			if !hasSharedParentExt && r.OrigLibraryID != cand.OrigLibraryID {
				continue
			}
			return r, true, nil
		}
	}
	return RetainedUserRecord{}, false, nil
}

func mergeRetainedPayloads(existing, incoming RetainedPayload) RetainedPayload {
	merged := existing
	if incoming.OrigSeriesName != "" {
		merged.OrigSeriesName = incoming.OrigSeriesName
	}
	if incoming.SeriesBgmSubjectID > 0 {
		merged.SeriesBgmSubjectID = incoming.SeriesBgmSubjectID
	}
	if incoming.SeriesExtSourceID != "" && incoming.SeriesExtEntryID != "" {
		merged.SeriesExtSourceID = incoming.SeriesExtSourceID
		merged.SeriesExtEntryID = incoming.SeriesExtEntryID
	}
	// Merge reading progress per user_id, retaining the newer updated_at.
	progMap := make(map[string]RetainedProgressEntry, len(existing.Progress)+len(incoming.Progress))
	for _, p := range existing.Progress {
		progMap[p.UserID] = p
	}
	for _, p := range incoming.Progress {
		cur, ok := progMap[p.UserID]
		if !ok || !parseTime(cur.UpdatedAt).After(parseTime(p.UpdatedAt)) {
			progMap[p.UserID] = p
		}
	}
	if len(progMap) > 0 {
		merged.Progress = make([]RetainedProgressEntry, 0, len(progMap))
		for _, p := range progMap {
			merged.Progress = append(merged.Progress, p)
		}
		slices.SortFunc(merged.Progress, func(a, b RetainedProgressEntry) int {
			return strings.Compare(a.UserID, b.UserID)
		})
	} else {
		merged.Progress = nil
	}

	if incoming.SeriesMeta != nil {
		merged.SeriesMeta = incoming.SeriesMeta
	}
	if incoming.BookMeta != nil {
		if merged.BookMeta != nil && incoming.BookMeta.CustomCoverPath == "" && merged.BookMeta.CustomCoverPath != "" {
			cp := *incoming.BookMeta
			cp.CustomCoverPath = merged.BookMeta.CustomCoverPath
			merged.BookMeta = &cp
		} else {
			merged.BookMeta = incoming.BookMeta
		}
	}

	// Merge source bindings by source_id.
	sbMap := make(map[string]RetainedSourceBinding, len(existing.SourceBindings)+len(incoming.SourceBindings))
	for _, b := range existing.SourceBindings {
		sbMap[b.SourceID] = b
	}
	for _, b := range incoming.SourceBindings {
		sbMap[b.SourceID] = b
	}
	if len(sbMap) > 0 {
		merged.SourceBindings = make([]RetainedSourceBinding, 0, len(sbMap))
		for _, b := range sbMap {
			merged.SourceBindings = append(merged.SourceBindings, b)
		}
		slices.SortFunc(merged.SourceBindings, func(a, b RetainedSourceBinding) int {
			return strings.Compare(a.SourceID, b.SourceID)
		})
	}

	// Merge cover refs by source_id.
	covMap := make(map[string]RetainedCoverRef, len(existing.CoverRefs)+len(incoming.CoverRefs))
	for _, c := range existing.CoverRefs {
		covMap[c.SourceID] = c
	}
	for _, c := range incoming.CoverRefs {
		covMap[c.SourceID] = c
	}
	if len(covMap) > 0 {
		merged.CoverRefs = make([]RetainedCoverRef, 0, len(covMap))
		for _, c := range covMap {
			merged.CoverRefs = append(merged.CoverRefs, c)
		}
		slices.SortFunc(merged.CoverRefs, func(a, b RetainedCoverRef) int {
			if a.RankOrder != b.RankOrder {
				return a.RankOrder - b.RankOrder
			}
			return strings.Compare(a.SourceID, b.SourceID)
		})
	}

	// Merge collections by collection_id.
	colMap := make(map[string]RetainedCollectionRef, len(existing.CollectionRefs)+len(incoming.CollectionRefs))
	for _, c := range existing.CollectionRefs {
		colMap[c.CollectionID] = c
	}
	for _, c := range incoming.CollectionRefs {
		colMap[c.CollectionID] = c
	}
	if len(colMap) > 0 {
		merged.CollectionRefs = make([]RetainedCollectionRef, 0, len(colMap))
		for _, c := range colMap {
			merged.CollectionRefs = append(merged.CollectionRefs, c)
		}
		slices.SortFunc(merged.CollectionRefs, func(a, b RetainedCollectionRef) int {
			return strings.Compare(a.CollectionID, b.CollectionID)
		})
	}

	// Merge readlists by readlist_id.
	rlMap := make(map[string]RetainedReadListRef, len(existing.ReadListRefs)+len(incoming.ReadListRefs))
	for _, r := range existing.ReadListRefs {
		rlMap[r.ReadListID] = r
	}
	for _, r := range incoming.ReadListRefs {
		rlMap[r.ReadListID] = r
	}
	if len(rlMap) > 0 {
		merged.ReadListRefs = make([]RetainedReadListRef, 0, len(rlMap))
		for _, r := range rlMap {
			merged.ReadListRefs = append(merged.ReadListRefs, r)
		}
		slices.SortFunc(merged.ReadListRefs, func(a, b RetainedReadListRef) int {
			return strings.Compare(a.ReadListID, b.ReadListID)
		})
	}

	return merged
}

func syncRetainedCoverRefsTx(ctx context.Context, tx *sql.Tx, retainedID string, payload RetainedPayload) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM retained_cover_refs WHERE retained_id=?`, retainedID); err != nil {
		return err
	}
	for _, c := range payload.CoverRefs {
		if c.CoverKind == CoverKindImportedFile && strings.TrimSpace(c.CoverRef) != "" {
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_cover_refs(cover_kind, cover_ref, retained_id) VALUES(?,?,?)`,
				retainedCoverKindImported, strings.TrimSpace(c.CoverRef), retainedID); err != nil {
				return err
			}
		}
	}
	if payload.BookMeta != nil && strings.TrimSpace(payload.BookMeta.CustomCoverPath) != "" {
		base := filepath.Base(strings.TrimSpace(payload.BookMeta.CustomCoverPath))
		if base != "" && base != "." && base != ".." {
			if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_cover_refs(cover_kind, cover_ref, retained_id) VALUES(?,?,?)`,
				retainedCoverKindBookCustom, base, retainedID); err != nil {
				return err
			}
		}
	}
	return nil
}

func syncRetainedProgressUsersTx(ctx context.Context, tx *sql.Tx, retainedID string, payload RetainedPayload) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM retained_progress_users WHERE retained_id=?`, retainedID); err != nil {
		return err
	}
	for _, p := range payload.Progress {
		uid := strings.TrimSpace(p.UserID)
		if uid == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO retained_progress_users(user_id, retained_id) VALUES(?,?)`,
			uid, retainedID); err != nil {
			return err
		}
	}
	return nil
}

func upsertRetainedRecordTx(ctx context.Context, tx *sql.Tx, rec RetainedUserRecord, payload RetainedPayload) (string, error) {
	existing, found, err := findExistingRetainedForMergeTx(ctx, tx, rec, payload)
	if err != nil {
		return "", err
	}
	if found {
		rec.ID = existing.ID
		payload = mergeRetainedPayloads(parseRetainedPayload(existing.PayloadJSON), payload)
		if rec.OrigName == "" {
			rec.OrigName = existing.OrigName
		}
		if rec.OrigFileName == "" {
			rec.OrigFileName = existing.OrigFileName
		}
		if rec.FileSize == 0 {
			rec.FileSize = existing.FileSize
		}
		if rec.FileSHA1 == "" {
			rec.FileSHA1 = existing.FileSHA1
		}
		if rec.NormTitle == "" {
			rec.NormTitle = existing.NormTitle
		}
		if rec.BgmSubjectID == 0 {
			rec.BgmSubjectID = existing.BgmSubjectID
		}
		if rec.ExtEntryID == "" {
			rec.ExtSourceID = existing.ExtSourceID
			rec.SeriesExtEntryID = existing.SeriesExtEntryID
			rec.ExtEntryID = existing.ExtEntryID
		} else if rec.SeriesExtEntryID == "" && rec.ExtSourceID == existing.ExtSourceID {
			rec.SeriesExtEntryID = existing.SeriesExtEntryID
		}
		rec.HasProgress = len(payload.Progress) > 0
		rec.HasManualMeta = existing.HasManualMeta || rec.HasManualMeta
		rec.HasCollections = len(payload.CollectionRefs) > 0 || len(payload.ReadListRefs) > 0
	} else {
		rec.ID = newRetainedRecordID()
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	rec.PayloadJSON = string(rawPayload)

	if found {
		if _, err := tx.ExecContext(ctx, `
UPDATE retained_user_records SET
  orig_library_id=?, orig_library_name=?, orig_series_id=?, orig_book_id=?,
  norm_title=?, orig_name=?, orig_file_name=?, file_size=?, file_sha1=?,
  bgm_subject_id=?, ext_source_id=?, series_ext_entry_id=?, ext_entry_id=?,
  has_progress=?, has_manual_meta=?, has_collections=?,
  payload_json=?, deleted_at=?, updated_at=?
WHERE id=?`,
			rec.OrigLibraryID, rec.OrigLibraryName, rec.OrigSeriesID, rec.OrigBookID,
			rec.NormTitle, rec.OrigName, rec.OrigFileName, rec.FileSize, rec.FileSHA1,
			rec.BgmSubjectID, rec.ExtSourceID, rec.SeriesExtEntryID, rec.ExtEntryID,
			boolInt(rec.HasProgress), boolInt(rec.HasManualMeta), boolInt(rec.HasCollections),
			rec.PayloadJSON, rec.DeletedAt, rec.UpdatedAt, rec.ID); err != nil {
			return "", err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO retained_user_records(`+retainedRecordColumns+`)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.RecordKind, rec.OrigLibraryID, rec.OrigLibraryName, rec.OrigSeriesID, rec.OrigBookID,
			rec.NormTitle, rec.OrigName, rec.OrigFileName, rec.FileSize, rec.FileSHA1,
			rec.BgmSubjectID, rec.ExtSourceID, rec.SeriesExtEntryID, rec.ExtEntryID,
			boolInt(rec.HasProgress), boolInt(rec.HasManualMeta), boolInt(rec.HasCollections),
			rec.PayloadJSON, rec.DeletedAt, rec.UpdatedAt); err != nil {
			return "", err
		}
	}
	if err := syncRetainedCoverRefsTx(ctx, tx, rec.ID, payload); err != nil {
		return "", err
	}
	if err := syncRetainedProgressUsersTx(ctx, tx, rec.ID, payload); err != nil {
		return "", err
	}
	return rec.ID, nil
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
	// 2. Exact filename + file size via idx_retained_file (verifying SHA1 and parent series).
	bookNorm := RetainedBookNormTitle(seriesName, book.Name)
	if book.Name != "" {
		recs, err := s.queryRetainedRows(ctx,
			`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book'`,
			book.Name, book.Size)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if book.SHA1 != "" && r.FileSHA1 != "" && !strings.EqualFold(book.SHA1, r.FileSHA1) {
				continue
			}
			if book.Size == 0 && r.NormTitle != "" && bookNorm != "" && r.NormTitle != bookNorm {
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
		if b.book.Name != "" {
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
		if b.book.Name != "" {
			for _, item := range byFile[b.book.Name] {
				if item.rec.FileSize != b.book.Size {
					continue
				}
				if b.book.SHA1 != "" && item.rec.FileSHA1 != "" && !strings.EqualFold(b.book.SHA1, item.rec.FileSHA1) {
					continue
				}
				if b.book.Size == 0 && item.rec.NormTitle != "" && b.bookNorm != "" && item.rec.NormTitle != b.bookNorm {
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

func (s *Store) visibleTopLevelLibraries(ctx context.Context) ([]string, map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT l.id, l.name
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
WHERE l.enabled=1 AND ul.union_library_id IS NULL
ORDER BY l.id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []string
	names := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		names[id] = name
	}
	return ids, names, rows.Err()
}

// findLiveTargetForRetained reverse-matches a retained record against live visible top-level
// libraries strictly via indexed seeks (zero full table scan on series/books).
func (s *Store) findLiveTargetForRetained(ctx context.Context, rec RetainedUserRecord, payload RetainedPayload, libIDs []string, libNames map[string]string) (*RetainedMatchTarget, error) {
	if len(libIDs) == 0 {
		return nil, nil
	}
	libArgs := make([]any, len(libIDs))
	for i, lid := range libIDs {
		libArgs[i] = lid
	}

	if rec.RecordKind == RetainedKindSeries {
		// 1a. Bangumi subject ID via idx_series_metadata_bgm_sub.
		if rec.BgmSubjectID > 0 {
			var sid, sShort, sName, lid string
			err := s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.bgm_subject_id=? AND sm.bgm_subject_id > 0 AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 1`, len(libIDs)),
				append([]any{rec.BgmSubjectID}, libArgs...)...).Scan(&sid, &sShort, &sName, &lid)
			if err == nil {
				return &RetainedMatchTarget{
					Kind: RetainedKindSeries, ID: sid, ShortID: sShort,
					SeriesID: sid, SeriesShort: sShort, Name: sName,
					LibraryID: lid, LibraryName: libNames[lid], MatchReason: "bgm_subject_id",
				}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		// 1b. External source + entry ID via idx_series_metadata_ext.
		if rec.ExtSourceID != "" && rec.ExtEntryID != "" {
			var sid, sShort, sName, lid string
			err := s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.ext_source_id=? AND sm.ext_entry_id=? AND sm.ext_source_id <> '' AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 1`, len(libIDs)),
				append([]any{rec.ExtSourceID, rec.ExtEntryID}, libArgs...)...).Scan(&sid, &sShort, &sName, &lid)
			if err == nil {
				return &RetainedMatchTarget{
					Kind: RetainedKindSeries, ID: sid, ShortID: sShort,
					SeriesID: sid, SeriesShort: sShort, Name: sName,
					LibraryID: lid, LibraryName: libNames[lid], MatchReason: "ext_entry_id",
				}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		// 2a. Exact folder name via idx_series_library_name(library_id, name).
		if rec.OrigName != "" {
			var sid, sShort, sName, lid string
			err := s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id
FROM series s
WHERE s.library_id IN (?...) AND s.name=?
ORDER BY s.updated_at DESC, s.id ASC LIMIT 1`, len(libIDs)),
				append(append([]any{}, libArgs...), rec.OrigName)...).Scan(&sid, &sShort, &sName, &lid)
			if err == nil {
				return &RetainedMatchTarget{
					Kind: RetainedKindSeries, ID: sid, ShortID: sShort,
					SeriesID: sid, SeriesShort: sShort, Name: sName,
					LibraryID: lid, LibraryName: libNames[lid], MatchReason: "norm_title",
				}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			// 2b. Case-insensitive metadata title via idx_series_metadata_title.
			err = s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.title=? COLLATE NOCASE AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 1`, len(libIDs)),
				append([]any{rec.OrigName}, libArgs...)...).Scan(&sid, &sShort, &sName, &lid)
			if err == nil {
				return &RetainedMatchTarget{
					Kind: RetainedKindSeries, ID: sid, ShortID: sShort,
					SeriesID: sid, SeriesShort: sShort, Name: sName,
					LibraryID: lid, LibraryName: libNames[lid], MatchReason: "norm_title",
				}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		// 2c. CJK variant match via FTS5 series_search_fts (when ready) + Go NormalizeMatchKey verification.
		if rec.NormTitle != "" && rec.OrigName != "" && s.ftsSeriesReady.Load() {
			if phrase := cjk.FTSQueryPhrase(rec.OrigName); phrase != "" {
				rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id, COALESCE(sm.title,'')
FROM series_search_fts f
JOIN series s ON s.rowid=f.rowid
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE f.series_search_fts MATCH ? AND s.library_id IN (?...)
LIMIT 20`, len(libIDs)), append([]any{"{name_fts title_fts alt_fts} : " + phrase}, libArgs...)...)
				if err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						return nil, err
					}
					s.log().Warn("retained reverse-match FTS lookup failed",
						"kind", RetainedKindSeries,
						"sqlite_code", SQLiteErrorCode(err),
						"err_type", fmt.Sprintf("%T", err),
					)
				} else {
					defer rows.Close()
					for rows.Next() {
						var sid, sShort, sName, lid, smTitle string
						if scanErr := rows.Scan(&sid, &sShort, &sName, &lid, &smTitle); scanErr == nil {
							if RetainedSeriesNormTitle(sName) == rec.NormTitle ||
								(smTitle != "" && RetainedSeriesNormTitle(smTitle) == rec.NormTitle) {
								return &RetainedMatchTarget{
									Kind: RetainedKindSeries, ID: sid, ShortID: sShort,
									SeriesID: sid, SeriesShort: sShort, Name: sName,
									LibraryID: lid, LibraryName: libNames[lid], MatchReason: "norm_title",
								}, nil
							}
						}
					}
					if rowsErr := rows.Err(); rowsErr != nil {
						if errors.Is(rowsErr, context.Canceled) || errors.Is(rowsErr, context.DeadlineExceeded) {
							return nil, rowsErr
						}
						s.log().Warn("retained reverse-match FTS iteration failed",
							"kind", RetainedKindSeries,
							"sqlite_code", SQLiteErrorCode(rowsErr),
							"err_type", fmt.Sprintf("%T", rowsErr),
						)
					}
				}
			}
		}
		return nil, nil
	}

	// Book reverse matching (strict parent-series verification prevents cross-series book_key collisions):
	retParent := retainedBookParentIdentity(rec, payload)
	liveParentFromRow := func(sName, smTitle string, smBgmID int64, smExtSrc, smExtEntry string) bookParentSeriesIdentity {
		p := bookParentSeriesIdentity{
			BgmSubjectID: smBgmID,
			SeriesName:   sName,
			SeriesTitle:  smTitle,
		}
		if smExtSrc != "" && smExtEntry != "" {
			p.SourceEntryIDs = map[string]string{smExtSrc: smExtEntry}
		}
		return p
	}

	// 1a. Bangumi subject ID via idx_book_metadata_bgm.
	if rec.BgmSubjectID > 0 {
		rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.short_id, b.series_id, s.short_id, s.name, b.name, b.library_id,
       COALESCE(sm.title,''), COALESCE(sm.bgm_subject_id,0), COALESCE(sm.ext_source_id,''), COALESCE(sm.ext_entry_id,'')
FROM book_metadata bm
JOIN books b ON b.id=bm.book_id
JOIN series s ON s.id=b.series_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE bm.bgm_subject_id=? AND b.library_id IN (?...)
ORDER BY b.updated_at DESC, b.id ASC LIMIT 10`, len(libIDs)),
			append([]any{rec.BgmSubjectID}, libArgs...)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var bid, bShort, sid, sShort, sName, bName, lid, smTitle, smExtSrc, smExtEntry string
			var smBgmID int64
			if err := rows.Scan(&bid, &bShort, &sid, &sShort, &sName, &bName, &lid, &smTitle, &smBgmID, &smExtSrc, &smExtEntry); err != nil {
				return nil, err
			}
			if !bookParentSeriesMatches(retParent, liveParentFromRow(sName, smTitle, smBgmID, smExtSrc, smExtEntry)) {
				continue
			}
			return &RetainedMatchTarget{
				Kind: RetainedKindBook, ID: bid, ShortID: bShort,
				SeriesID: sid, SeriesShort: sShort, BookID: bid, BookShort: bShort, Name: bName,
				LibraryID: lid, LibraryName: libNames[lid], MatchReason: "bgm_subject_id",
			}, nil
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		_ = rows.Close()
	}
	// 1b. Scoped external source + series_ext_entry_id + ext_entry_id (never match bare book_key without series_ext_entry_id).
	if rec.ExtSourceID != "" && rec.SeriesExtEntryID != "" && rec.ExtEntryID != "" {
		// Step 1: Seek live series via idx_series_metadata_ext, then match volume inside that series.
		sRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.library_id
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.ext_source_id=? AND sm.ext_entry_id=? AND sm.ext_source_id <> '' AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 10`, len(libIDs)),
			append([]any{rec.ExtSourceID, rec.SeriesExtEntryID}, libArgs...)...)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		type matchedExtSeries struct{ id, shortID, libID string }
		var extSeries []matchedExtSeries
		for sRows.Next() {
			var ms matchedExtSeries
			if err := sRows.Scan(&ms.id, &ms.shortID, &ms.libID); err != nil {
				return nil, err
			}
			extSeries = append(extSeries, ms)
		}
		if err := sRows.Err(); err != nil {
			return nil, err
		}
		_ = sRows.Close()
		for _, ms := range extSeries {
			var bid, bShort, bName string
			err := s.db.QueryRowContext(ctx, `
SELECT b.id, b.short_id, b.name
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id=b.id
LEFT JOIN book_source_bindings bsb ON bsb.book_id=b.id AND bsb.source_id=?
WHERE b.series_id=?
  AND ((bm.ext_source_id=? AND bm.ext_entry_id=?) OR (bsb.series_entry_id=? AND bsb.entry_id=?))
ORDER BY b.updated_at DESC, b.id ASC LIMIT 1`,
				rec.ExtSourceID, ms.id, rec.ExtSourceID, rec.ExtEntryID, rec.SeriesExtEntryID, rec.ExtEntryID,
			).Scan(&bid, &bShort, &bName)
			if err == nil {
				return &RetainedMatchTarget{
					Kind: RetainedKindBook, ID: bid, ShortID: bShort,
					SeriesID: ms.id, SeriesShort: ms.shortID, BookID: bid, BookShort: bShort, Name: bName,
					LibraryID: ms.libID, LibraryName: libNames[ms.libID], MatchReason: "ext_entry_id",
				}, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		// Step 2: Secondary-source fallback via idx_book_metadata_ext verified against book_source_bindings.series_entry_id.
		var bid, bShort, sid, sShort, bName, lid string
		err = s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.short_id, b.series_id, s.short_id, b.name, b.library_id
FROM book_metadata bm
JOIN books b ON b.id=bm.book_id
JOIN series s ON s.id=b.series_id
JOIN book_source_bindings bsb ON bsb.book_id=b.id AND bsb.source_id=bm.ext_source_id
WHERE bm.ext_source_id=? AND bm.ext_entry_id=? AND bsb.series_entry_id=? AND b.library_id IN (?...)
ORDER BY b.updated_at DESC, b.id ASC LIMIT 1`, len(libIDs)),
			append([]any{rec.ExtSourceID, rec.ExtEntryID, rec.SeriesExtEntryID}, libArgs...)...).Scan(&bid, &bShort, &sid, &sShort, &bName, &lid)
		if err == nil {
			return &RetainedMatchTarget{
				Kind: RetainedKindBook, ID: bid, ShortID: bShort,
				SeriesID: sid, SeriesShort: sShort, BookID: bid, BookShort: bShort, Name: bName,
				LibraryID: lid, LibraryName: libNames[lid], MatchReason: "ext_entry_id",
			}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	// 2. Exact filename + file size via idx_books_library_name(library_id, name) with parent series guard.
	if rec.OrigFileName != "" {
		rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.short_id, b.series_id, s.short_id, s.name, b.name, b.size, b.sha1, b.library_id,
       COALESCE(sm.title,''), COALESCE(sm.bgm_subject_id,0), COALESCE(sm.ext_source_id,''), COALESCE(sm.ext_entry_id,'')
FROM books b
JOIN series s ON s.id=b.series_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE b.library_id IN (?...) AND b.name=?
ORDER BY b.updated_at DESC, b.id ASC
LIMIT 50`, len(libIDs)), append(append([]any{}, libArgs...), rec.OrigFileName)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var fallback *RetainedMatchTarget
		for rows.Next() {
			var bid, bShort, sid, sShort, sName, bName, sha1, lid, smTitle, smExtSrc, smExtEntry string
			var size, smBgmID int64
			if err := rows.Scan(&bid, &bShort, &sid, &sShort, &sName, &bName, &size, &sha1, &lid, &smTitle, &smBgmID, &smExtSrc, &smExtEntry); err != nil {
				return nil, err
			}
			if size != rec.FileSize {
				continue
			}
			if sha1 != "" && rec.FileSHA1 != "" && !strings.EqualFold(sha1, rec.FileSHA1) {
				continue
			}
			if !bookParentSeriesMatches(retParent, liveParentFromRow(sName, smTitle, smBgmID, smExtSrc, smExtEntry)) {
				continue
			}
			if size == 0 && rec.NormTitle != "" && RetainedBookNormTitle(sName, bName) != rec.NormTitle {
				continue
			}
			cand := &RetainedMatchTarget{
				Kind: RetainedKindBook, ID: bid, ShortID: bShort,
				SeriesID: sid, SeriesShort: sShort, BookID: bid, BookShort: bShort, Name: bName,
				LibraryID: lid, LibraryName: libNames[lid], MatchReason: "file_name_size",
			}
			if rec.NormTitle == "" || RetainedBookNormTitle(sName, bName) == rec.NormTitle {
				return cand, nil
			}
			if fallback == nil {
				fallback = cand
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		_ = rows.Close()
		if fallback != nil {
			return fallback, nil
		}
	}
	// 3a. Parent series exact name -> scan only that series' books via idx_books_series_number for norm_title match.
	if rec.NormTitle != "" && payload.OrigSeriesName != "" {
		sRows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id, s.short_id, s.name, s.library_id,
       COALESCE(sm.title,''), COALESCE(sm.bgm_subject_id,0), COALESCE(sm.ext_source_id,''), COALESCE(sm.ext_entry_id,'')
FROM series s
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.library_id IN (?...) AND s.name=?
LIMIT 5`, len(libIDs)), append(append([]any{}, libArgs...), payload.OrigSeriesName)...)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		type candSeries struct {
			id, shortID, name, libID string
			parent                   bookParentSeriesIdentity
		}
		var matchedSeries []candSeries
		for sRows.Next() {
			var cs candSeries
			var smTitle, smExtSrc, smExtEntry string
			var smBgmID int64
			if err := sRows.Scan(&cs.id, &cs.shortID, &cs.name, &cs.libID, &smTitle, &smBgmID, &smExtSrc, &smExtEntry); err != nil {
				return nil, err
			}
			cs.parent = liveParentFromRow(cs.name, smTitle, smBgmID, smExtSrc, smExtEntry)
			if !bookParentSeriesMatches(retParent, cs.parent) {
				continue
			}
			matchedSeries = append(matchedSeries, cs)
		}
		if err := sRows.Err(); err != nil {
			return nil, err
		}
		_ = sRows.Close()
		for _, cs := range matchedSeries {
			found, err := func() (*RetainedMatchTarget, error) {
				bRows, err := s.db.QueryContext(ctx, `SELECT id, short_id, name FROM books WHERE series_id=? ORDER BY effective_number_sort ASC LIMIT 500`, cs.id)
				if err != nil {
					return nil, err
				}
				defer bRows.Close()
				for bRows.Next() {
					var bid, bShort, bName string
					if err := bRows.Scan(&bid, &bShort, &bName); err != nil {
						return nil, err
					}
					if RetainedBookNormTitle(cs.name, bName) == rec.NormTitle {
						return &RetainedMatchTarget{
							Kind: RetainedKindBook, ID: bid, ShortID: bShort,
							SeriesID: cs.id, SeriesShort: cs.shortID, BookID: bid, BookShort: bShort, Name: bName,
							LibraryID: cs.libID, LibraryName: libNames[cs.libID], MatchReason: "norm_title",
						}, nil
					}
				}
				return nil, bRows.Err()
			}()
			if err != nil {
				return nil, err
			}
			if found != nil {
				return found, nil
			}
		}
	}
	// 3b. FTS5 books_search_fts fallback (when ready) + Go NormalizeMatchKey & parent-series verification.
	if rec.NormTitle != "" && s.ftsBooksReady.Load() {
		qSeed := strings.TrimSpace(StripArchiveExt(rec.OrigFileName))
		if qSeed == "" {
			qSeed = strings.TrimSpace(rec.OrigName)
		}
		if phrase := cjk.FTSQueryPhrase(qSeed); phrase != "" {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.short_id, b.series_id, s.short_id, s.name, b.name, b.library_id,
       COALESCE(sm.title,''), COALESCE(sm.bgm_subject_id,0), COALESCE(sm.ext_source_id,''), COALESCE(sm.ext_entry_id,'')
FROM books_search_fts f
JOIN books b ON b.rowid=f.rowid
JOIN series s ON s.id=b.series_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE f.books_search_fts MATCH ? AND b.library_id IN (?...)
LIMIT 20`, len(libIDs)), append([]any{"name_fts : " + phrase}, libArgs...)...)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				s.log().Warn("retained reverse-match FTS lookup failed",
					"kind", RetainedKindBook,
					"sqlite_code", SQLiteErrorCode(err),
					"err_type", fmt.Sprintf("%T", err),
				)
			} else {
				defer rows.Close()
				for rows.Next() {
					var bid, bShort, sid, sShort, sName, bName, lid, smTitle, smExtSrc, smExtEntry string
					var smBgmID int64
					if scanErr := rows.Scan(&bid, &bShort, &sid, &sShort, &sName, &bName, &lid, &smTitle, &smBgmID, &smExtSrc, &smExtEntry); scanErr == nil {
						if !bookParentSeriesMatches(retParent, liveParentFromRow(sName, smTitle, smBgmID, smExtSrc, smExtEntry)) {
							continue
						}
						if RetainedBookNormTitle(sName, bName) == rec.NormTitle {
							return &RetainedMatchTarget{
								Kind: RetainedKindBook, ID: bid, ShortID: bShort,
								SeriesID: sid, SeriesShort: sShort, BookID: bid, BookShort: bShort, Name: bName,
								LibraryID: lid, LibraryName: libNames[lid], MatchReason: "norm_title",
							}, nil
						}
					}
				}
				if rowsErr := rows.Err(); rowsErr != nil {
					if errors.Is(rowsErr, context.Canceled) || errors.Is(rowsErr, context.DeadlineExceeded) {
						return nil, rowsErr
					}
					s.log().Warn("retained reverse-match FTS iteration failed",
						"kind", RetainedKindBook,
						"sqlite_code", SQLiteErrorCode(rowsErr),
						"err_type", fmt.Sprintf("%T", rowsErr),
					)
				}
			}
		}
	}
	return nil, nil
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

func clampRestoredProgressPage(entry RetainedProgressEntry, pageCount int) (any, bool) {
	completedValue := entry.Completed
	var pageVal any
	if entry.Page != nil && *entry.Page > 0 {
		currentPage := *entry.Page
		if pageCount > 0 {
			if currentPage > pageCount {
				currentPage = pageCount
			}
			if currentPage == pageCount {
				completedValue = true
			}
		}
		pageVal = currentPage
	} else if completedValue && pageCount > 0 {
		pageVal = pageCount
	}
	return pageVal, completedValue
}

func (s *Store) restoreBookProgressEntryTx(ctx context.Context, tx *sql.Tx, userID, bookID, seriesID string, entry RetainedProgressEntry) (bool, error) {
	var pageCount int
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(z.page_count, 0)
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.id=?`, bookID).Scan(&pageCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}

	snapTime := parseTime(strings.TrimSpace(entry.UpdatedAt))
	hasSnapTime := !snapTime.IsZero()

	var existingUpdated string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(updated_at, '') FROM book_read_progress WHERE user_id=? AND book_id=?`, userID, bookID).Scan(&existingUpdated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if !hasSnapTime {
			return false, nil
		}
		existTime := parseTime(existingUpdated)
		if !existTime.IsZero() && !existTime.Before(snapTime) {
			// Target already has equal or newer progress; never overwrite with older snapshot.
			return false, nil
		}
	}

	// Respect book_read_progress_tombstones (identical to BackfillBookReadProgressIfNewer)
	// so intentionally cleared progress is never resurrected by an older snapshot.
	var tombstoneAt string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(deleted_at, '') FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`, userID, bookID).Scan(&tombstoneAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if !hasSnapTime {
			return false, nil
		}
		deletedTime := parseTime(tombstoneAt)
		if !deletedTime.IsZero() && !deletedTime.Before(snapTime) {
			return false, nil
		}
	}

	updatedAt := strings.TrimSpace(entry.UpdatedAt)
	if updatedAt == "" {
		updatedAt = nowText()
	}
	readDate := entry.ReadDate
	if readDate == "" {
		readDate = updatedAt
	}
	pageVal, completedValue := clampRestoredProgressPage(entry, pageCount)
	var completedAt any
	if completedValue {
		if entry.CompletedAt != "" {
			completedAt = entry.CompletedAt
		} else {
			completedAt = updatedAt
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET
  series_id=excluded.series_id,
  completed=excluded.completed,
  page=COALESCE(excluded.page, book_read_progress.page),
  read_date=excluded.read_date,
  completed_at=excluded.completed_at,
  updated_at=excluded.updated_at`,
		userID, bookID, seriesID, boolInt(completedValue), pageVal, readDate, completedAt, updatedAt); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`, userID, bookID); err != nil {
		return false, err
	}

	// Mirror to union physical replicas when target is a union book (respecting newer replica progress & tombstones).
	repRows, err := tx.QueryContext(ctx, `
SELECT sb.id, sb.series_id, COALESCE(p.updated_at,''), COALESCE(t.deleted_at,''), COALESCE(z.page_count, 0)
FROM union_book_sources ubs
JOIN books sb ON sb.id=ubs.source_book_id
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=sb.id
LEFT JOIN book_read_progress_tombstones t ON t.user_id=? AND t.book_id=sb.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=sb.id
WHERE ubs.union_book_id=?`, userID, userID, bookID)
	if err != nil {
		return false, err
	}
	defer repRows.Close()
	type repTarget struct {
		id, seriesID, updatedAt, tombstoneAt string
		pageCount                            int
	}
	var reps []repTarget
	for repRows.Next() {
		var rt repTarget
		if err := repRows.Scan(&rt.id, &rt.seriesID, &rt.updatedAt, &rt.tombstoneAt, &rt.pageCount); err != nil {
			return false, err
		}
		reps = append(reps, rt)
	}
	if err := repRows.Err(); err != nil {
		return false, err
	}
	_ = repRows.Close()

	for _, rt := range reps {
		if rt.updatedAt != "" {
			if !hasSnapTime {
				continue
			}
			et := parseTime(rt.updatedAt)
			if !et.IsZero() && !et.Before(snapTime) {
				continue
			}
		}
		if rt.tombstoneAt != "" {
			if !hasSnapTime {
				continue
			}
			dt := parseTime(rt.tombstoneAt)
			if !dt.IsZero() && !dt.Before(snapTime) {
				continue
			}
		}
		repPageVal, repCompleted := clampRestoredProgressPage(entry, rt.pageCount)
		var repCompletedAt any
		if repCompleted {
			if entry.CompletedAt != "" {
				repCompletedAt = entry.CompletedAt
			} else {
				repCompletedAt = updatedAt
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,book_id) DO UPDATE SET
  series_id=excluded.series_id,
  completed=excluded.completed,
  page=COALESCE(excluded.page, book_read_progress.page),
  read_date=excluded.read_date,
  completed_at=excluded.completed_at,
  updated_at=excluded.updated_at`,
			userID, rt.id, rt.seriesID, boolInt(repCompleted), repPageVal, readDate, repCompletedAt, updatedAt); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_read_progress_tombstones WHERE user_id=? AND book_id=?`, userID, rt.id); err != nil {
			return false, err
		}
	}
	return true, nil
}

func applyRetainedSeriesMeta(dst *SeriesMetadata, src *RetainedSeriesMetaSnapshot, seriesName string) {
	if src == nil {
		return
	}
	isManual := isManualOrigin(src.MatchOrigin)
	if src.BgmSubjectID != nil && *src.BgmSubjectID > 0 && (isManual || dst.BgmSubjectID == nil || *dst.BgmSubjectID == 0) {
		v := *src.BgmSubjectID
		dst.BgmSubjectID = &v
		if src.BgmCoverURL != "" {
			dst.BgmCoverURL = src.BgmCoverURL
		}
		if src.BgmCoverPath != "" {
			dst.BgmCoverPath = src.BgmCoverPath
		}
		if src.BgmScore != nil {
			dst.BgmScore = src.BgmScore
		}
		if src.BgmRank != nil {
			dst.BgmRank = src.BgmRank
		}
	}
	if src.ExtSourceID != "" && src.ExtEntryID != "" && (isManual || dst.ExtEntryID == "") {
		dst.ExtSourceID = src.ExtSourceID
		dst.ExtEntryID = src.ExtEntryID
		dst.ExtCoverURL = src.ExtCoverURL
		dst.ExtCoverPath = src.ExtCoverPath
	}
	if isManual {
		dst.MatchOrigin = src.MatchOrigin
		if src.ScrapeStatus != "" {
			dst.ScrapeStatus = src.ScrapeStatus
		}
		dst.ScrapeConfidence = src.ScrapeConfidence
	}
	if src.CoverSource != "" && src.CoverSource != CoverSourceAuto {
		dst.CoverSource = src.CoverSource
	}
	if src.StatusLock || (isManual && src.Status != "") {
		if src.Status != "" {
			dst.Status = normalizeSeriesStatus(src.Status)
		}
		if src.StatusLock {
			dst.StatusLock = true
		}
	}
	if src.TitleLock || (isManual && src.Title != "") {
		if strings.TrimSpace(src.Title) != "" {
			dst.Title = strings.TrimSpace(src.Title)
			dst.titleSourceProjection = ""
		} else if dst.Title == "" {
			dst.Title = seriesName
		}
		if src.TitleLock {
			dst.TitleLock = true
		}
	}
	if src.TitleSortLock || (isManual && src.TitleSort != "") {
		if strings.TrimSpace(src.TitleSort) != "" {
			dst.TitleSort = strings.TrimSpace(src.TitleSort)
		}
		if src.TitleSortLock {
			dst.TitleSortLock = true
		}
	}
	if src.SummaryLock || (isManual && src.Summary != "") {
		dst.Summary = src.Summary
		if src.SummaryLock {
			dst.SummaryLock = true
		}
	}
	if src.ReadingDirLock || (isManual && src.ReadingDirection != "") {
		dst.ReadingDirection = normalizeReadingDirection(src.ReadingDirection)
		dst.readingDirectionInferred = false
		if src.ReadingDirLock {
			dst.ReadingDirLock = true
		}
	}
	if src.PublisherLock || (isManual && src.Publisher != "") {
		dst.Publisher = src.Publisher
		if src.PublisherLock {
			dst.PublisherLock = true
		}
	}
	if src.AgeRatingLock || (isManual && src.AgeRating != nil) {
		dst.AgeRating = src.AgeRating
		if src.AgeRatingLock {
			dst.AgeRatingLock = true
		}
	}
	if src.LanguageLock || (isManual && src.Language != "") {
		dst.Language = src.Language
		if src.LanguageLock {
			dst.LanguageLock = true
		}
	}
	if src.TotalBookCountLock || (isManual && src.TotalBookCount != nil) {
		dst.TotalBookCount = src.TotalBookCount
		if src.TotalEpisodeCount != nil {
			dst.TotalEpisodeCount = src.TotalEpisodeCount
		}
		if src.TotalBookCountLock {
			dst.TotalBookCountLock = true
		}
	}
	if src.ReleaseDateLock || (isManual && src.ReleaseDate != "") {
		dst.ReleaseDate = src.ReleaseDate
		if src.ReleaseDateLock {
			dst.ReleaseDateLock = true
		}
	}
	if src.GenresLock || (isManual && len(src.Genres) > 0) {
		dst.Genres = cleanStringSlice(src.Genres)
		if src.GenresLock {
			dst.GenresLock = true
		}
	}
	if src.TagsLock || (isManual && len(src.Tags) > 0) {
		dst.Tags = cleanStringSlice(src.Tags)
		if src.TagsLock {
			dst.TagsLock = true
		}
	}
	if src.AuthorsLock || (isManual && len(src.Authors) > 0) {
		dst.Authors = cleanAuthors(src.Authors)
		if src.AuthorsLock {
			dst.AuthorsLock = true
		}
	}
	if src.AlternateTitlesLock || (isManual && len(src.AlternateTitles) > 0) {
		dst.AlternateTitles = cleanAlternateTitles(src.AlternateTitles)
		if src.AlternateTitlesLock {
			dst.AlternateTitlesLock = true
		}
	}
	if src.LinksLock || (isManual && len(src.Links) > 0) {
		dst.Links = cleanWebLinks(src.Links)
		if src.LinksLock {
			dst.LinksLock = true
		}
	}
	if src.SharingLabelsLock || (isManual && len(src.SharingLabels) > 0) {
		dst.SharingLabels = cleanStringSlice(src.SharingLabels)
		if src.SharingLabelsLock {
			dst.SharingLabelsLock = true
		}
	}
	if src.NSFWLock || (isManual && src.IsNSFW) {
		dst.IsNSFW = src.IsNSFW
		if src.NSFWLock {
			dst.NSFWLock = true
		}
	}
}

func applyRetainedBookMeta(dst *BookMetadata, src *RetainedBookMetaSnapshot) {
	if src == nil {
		return
	}
	isManual := isManualOrigin(src.MatchOrigin)
	if src.TitleLock || (isManual && src.Title != "") || src.ExplicitEmpty&bookTitleOverride != 0 {
		dst.Title = src.Title
		dst.explicitEmpty |= src.ExplicitEmpty & bookTitleOverride
		if src.TitleLock {
			dst.TitleLock = true
		}
	}
	if src.SummaryLock || (isManual && src.Summary != "") || src.ExplicitEmpty&bookSummaryOverride != 0 {
		dst.Summary = src.Summary
		dst.explicitEmpty |= src.ExplicitEmpty & bookSummaryOverride
		if src.SummaryLock {
			dst.SummaryLock = true
		}
	}
	if src.NumberLock || (isManual && src.Number != "") || src.ExplicitEmpty&bookNumberOverride != 0 {
		dst.Number = src.Number
		dst.explicitEmpty |= src.ExplicitEmpty & bookNumberOverride
		if src.NumberLock {
			dst.NumberLock = true
		}
	}
	if src.NumberSortLock || (isManual && src.NumberSort != nil) {
		dst.NumberSort = src.NumberSort
		if src.NumberSortLock {
			dst.NumberSortLock = true
		}
	}
	if src.ReleaseDateLock || (isManual && src.ReleaseDate != "") || src.ExplicitEmpty&bookReleaseDateOverride != 0 {
		dst.ReleaseDate = src.ReleaseDate
		dst.explicitEmpty |= src.ExplicitEmpty & bookReleaseDateOverride
		if src.ReleaseDateLock {
			dst.ReleaseDateLock = true
		}
	}
	if src.ISBNLock || (isManual && src.ISBN != "") || src.ExplicitEmpty&bookISBNOverride != 0 {
		dst.ISBN = src.ISBN
		dst.explicitEmpty |= src.ExplicitEmpty & bookISBNOverride
		if src.ISBNLock {
			dst.ISBNLock = true
		}
	}
	if src.AuthorsLock || (isManual && len(src.Authors) > 0) || src.ExplicitEmpty&bookAuthorsOverride != 0 {
		dst.Authors = cleanAuthors(src.Authors)
		dst.explicitEmpty |= src.ExplicitEmpty & bookAuthorsOverride
		if src.AuthorsLock {
			dst.AuthorsLock = true
		}
	}
	if src.TagsLock || (isManual && len(src.Tags) > 0) || src.ExplicitEmpty&bookTagsOverride != 0 {
		dst.Tags = cleanStringSlice(src.Tags)
		dst.explicitEmpty |= src.ExplicitEmpty & bookTagsOverride
		if src.TagsLock {
			dst.TagsLock = true
		}
	}
	if src.LinksLock || (isManual && len(src.Links) > 0) || src.ExplicitEmpty&bookLinksOverride != 0 {
		dst.Links = cleanWebLinks(src.Links)
		dst.explicitEmpty |= src.ExplicitEmpty & bookLinksOverride
		if src.LinksLock {
			dst.LinksLock = true
		}
	}
	if src.BgmSubjectID > 0 && (isManual || dst.BgmSubjectID == 0) {
		dst.BgmSubjectID = src.BgmSubjectID
		dst.BgmCoverURL = src.BgmCoverURL
		dst.BgmCoverPath = src.BgmCoverPath
		dst.BgmIsNSFW = src.BgmIsNSFW
	}
	if src.ExtSourceID != "" && src.ExtEntryID != "" && (isManual || dst.ExtEntryID == "") {
		dst.ExtSourceID = src.ExtSourceID
		dst.ExtEntryID = src.ExtEntryID
		dst.ExtCoverURL = src.ExtCoverURL
		dst.ExtCoverPath = src.ExtCoverPath
	}
	if isManual {
		dst.MatchOrigin = src.MatchOrigin
	}
	if src.CustomCoverPath != "" {
		dst.CustomCoverPath = src.CustomCoverPath
	}
	if src.CustomCoverURL != "" {
		dst.CustomCoverURL = src.CustomCoverURL
	}
	if src.CoverSource != "" && src.CoverSource != CoverSourceAuto {
		dst.CoverSource = src.CoverSource
	}
	if src.SeriesGroup != "" {
		dst.SeriesGroup = src.SeriesGroup
	}
	if src.StoryArc != "" {
		dst.StoryArc = src.StoryArc
		dst.StoryArcNumber = src.StoryArcNumber
	}
}

func (s *Store) restoreRetainedRecordAdminTx(ctx context.Context, tx *sql.Tx, rec RetainedUserRecord, targetID string) (RetainedRestoreResult, error) {
	now := nowText()
	payload := parseRetainedPayload(rec.PayloadJSON)
	res := RetainedRestoreResult{
		RecordID:   rec.ID,
		RecordKind: rec.RecordKind,
	}

	if rec.RecordKind == RetainedKindSeries {
		var series Series
		var oneShotInt, booksCount int
		if err := tx.QueryRowContext(ctx, `
SELECT s.id, s.short_id, s.library_id, s.name, s.one_shot, s.books_count
FROM series s
JOIN libraries l ON l.id=s.library_id AND l.enabled=1
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
WHERE s.id=?`, targetID).Scan(&series.ID, &series.ShortID, &series.LibraryID, &series.Name, &oneShotInt, &booksCount); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return RetainedRestoreResult{}, ErrRetainedNoTarget
			}
			return RetainedRestoreResult{}, err
		}
		series.OneShot = oneShotInt != 0
		series.BooksCount = booksCount
		res.TargetID = series.ID
		res.TargetSeriesID = series.ID

		if payload.SeriesMeta != nil {
			current, err := readSeriesMetadata(ctx, tx, series)
			if err != nil {
				return RetainedRestoreResult{}, err
			}
			applyRetainedSeriesMeta(&current, payload.SeriesMeta, series.Name)
			if err := upsertSeriesMetadataAndTaxonomyTx(ctx, tx, current, now); err != nil {
				return RetainedRestoreResult{}, err
			}
			if payload.SeriesMeta.OneShotOverride && !series.OneShot && series.BooksCount == 1 {
				if _, err := tx.ExecContext(ctx, `UPDATE series SET one_shot_override=1, updated_at=? WHERE id=?`, now, series.ID); err != nil {
					return RetainedRestoreResult{}, err
				}
			}
			res.MetaRestored = true
		}

		if len(payload.SourceBindings) > 0 {
			rows := make([]SeriesSourceBinding, 0, len(payload.SourceBindings))
			for _, sb := range payload.SourceBindings {
				rows = append(rows, SeriesSourceBinding{
					SeriesID:         series.ID,
					SourceID:         sb.SourceID,
					EntryID:          sb.EntryID,
					MatchOrigin:      sb.MatchOrigin,
					Confidence:       sb.Confidence,
					SourceGeneration: sb.SourceGeneration,
					UpdatedAt:        now,
				})
			}
			if err := upsertSeriesSourceBindingsTx(ctx, tx, rows); err != nil {
				return RetainedRestoreResult{}, err
			}
			res.MetaRestored = true
		}

		if len(payload.CoverRefs) > 0 {
			rows := make([]SeriesCoverCandidate, 0, len(payload.CoverRefs))
			for _, c := range payload.CoverRefs {
				rows = append(rows, SeriesCoverCandidate{
					SeriesID:         series.ID,
					SourceID:         c.SourceID,
					EntryID:          c.EntryID,
					CoverKind:        c.CoverKind,
					CoverRef:         c.CoverRef,
					IsNSFW:           c.IsNSFW,
					NSFWKnown:        c.NSFWKnown,
					RankOrder:        c.RankOrder,
					SourceGeneration: c.SourceGeneration,
					UpdatedAt:        now,
				})
			}
			if err := upsertSeriesCoverCandidatesTx(ctx, tx, rows); err != nil {
				return RetainedRestoreResult{}, err
			}
			res.CoverRestored = true
		}

		for _, cref := range payload.CollectionRefs {
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collections WHERE id=?)`, cref.CollectionID).Scan(&exists); err != nil {
				return RetainedRestoreResult{}, err
			}
			if exists == 0 {
				continue
			}
			execRes, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO collection_series(collection_id, series_id, position) VALUES(?,?,?)`,
				cref.CollectionID, series.ID, cref.Position)
			if err != nil {
				return RetainedRestoreResult{}, err
			}
			if n, _ := execRes.RowsAffected(); n > 0 {
				res.CollectionsRestored++
				if _, err := tx.ExecContext(ctx, `UPDATE collections SET updated_at=? WHERE id=?`, now, cref.CollectionID); err != nil {
					return RetainedRestoreResult{}, err
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM retained_user_records WHERE id=?`, rec.ID); err != nil {
			return RetainedRestoreResult{}, err
		}
		if res.CoverRestored || res.CollectionsRestored > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`); err != nil {
				return RetainedRestoreResult{}, err
			}
		}
		res.Restored = true
		res.Consumed = true
		return res, nil
	}

	// Book restore:
	var bookID, seriesID string
	if err := tx.QueryRowContext(ctx, `
SELECT b.id, b.series_id
FROM books b
JOIN libraries l ON l.id=b.library_id AND l.enabled=1
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
WHERE b.id=?`, targetID).Scan(&bookID, &seriesID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RetainedRestoreResult{}, ErrRetainedNoTarget
		}
		return RetainedRestoreResult{}, err
	}
	res.TargetID = bookID
	res.TargetBookID = bookID
	res.TargetSeriesID = seriesID

	if payload.BookMeta != nil {
		changed, err := updateBookMetadataTx(ctx, tx, bookID, func(m *BookMetadata) error {
			applyRetainedBookMeta(m, payload.BookMeta)
			return nil
		})
		if err != nil {
			return RetainedRestoreResult{}, err
		}
		if changed {
			res.MetaRestored = true
			if payload.BookMeta.CustomCoverPath != "" || payload.BookMeta.CustomCoverURL != "" {
				res.CoverRestored = true
			}
		}
	}

	if len(payload.SourceBindings) > 0 {
		rows := make([]BookSourceBinding, 0, len(payload.SourceBindings))
		for _, sb := range payload.SourceBindings {
			rows = append(rows, BookSourceBinding{
				BookID:           bookID,
				SourceID:         sb.SourceID,
				SeriesEntryID:    sb.SeriesEntryID,
				EntryID:          sb.EntryID,
				MatchOrigin:      sb.MatchOrigin,
				Confidence:       sb.Confidence,
				SourceGeneration: sb.SourceGeneration,
				UpdatedAt:        now,
			})
		}
		if err := upsertBookSourceBindingsTx(ctx, tx, rows); err != nil {
			return RetainedRestoreResult{}, err
		}
		res.MetaRestored = true
	}

	if len(payload.CoverRefs) > 0 {
		rows := make([]BookCoverCandidate, 0, len(payload.CoverRefs))
		for _, c := range payload.CoverRefs {
			rows = append(rows, BookCoverCandidate{
				BookID:           bookID,
				SourceID:         c.SourceID,
				SeriesEntryID:    c.SeriesEntryID,
				EntryID:          c.EntryID,
				CoverKind:        c.CoverKind,
				CoverRef:         c.CoverRef,
				IsNSFW:           c.IsNSFW,
				NSFWKnown:        c.NSFWKnown,
				RankOrder:        c.RankOrder,
				SourceGeneration: c.SourceGeneration,
				UpdatedAt:        now,
			})
		}
		if err := upsertBookCoverCandidatesTx(ctx, tx, rows); err != nil {
			return RetainedRestoreResult{}, err
		}
		res.CoverRestored = true
	}

	for _, p := range payload.Progress {
		if p.UserID == "" {
			continue
		}
		wrote, err := s.restoreBookProgressEntryTx(ctx, tx, p.UserID, bookID, seriesID, p)
		if err != nil {
			return RetainedRestoreResult{}, err
		}
		if wrote {
			res.ProgressRestored++
		}
	}

	for _, rl := range payload.ReadListRefs {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM readlists WHERE id=?)`, rl.ReadListID).Scan(&exists); err != nil {
			return RetainedRestoreResult{}, err
		}
		if exists == 0 {
			continue
		}
		execRes, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO readlist_books(readlist_id, book_id, position) VALUES(?,?,?)`,
			rl.ReadListID, bookID, rl.Position)
		if err != nil {
			return RetainedRestoreResult{}, err
		}
		if n, _ := execRes.RowsAffected(); n > 0 {
			res.ReadListsRestored++
			if _, err := tx.ExecContext(ctx, `UPDATE readlists SET updated_at=? WHERE id=?`, now, rl.ReadListID); err != nil {
				return RetainedRestoreResult{}, err
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM retained_user_records WHERE id=?`, rec.ID); err != nil {
		return RetainedRestoreResult{}, err
	}
	if res.ProgressRestored > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET progress=progress+1 WHERE id=1`); err != nil {
			return RetainedRestoreResult{}, err
		}
	}
	if res.CoverRestored || res.ReadListsRestored > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`); err != nil {
			return RetainedRestoreResult{}, err
		}
	}
	res.Restored = true
	res.Consumed = true
	return res, nil
}

// RestoreRetainedRecord restores a single retained record (admin-only full restore).
// If targetID is empty, auto-matches against live visible top-level libraries.
func (s *Store) RestoreRetainedRecord(ctx context.Context, recordID, targetID string) (RetainedRestoreResult, error) {
	rec, err := s.RetainedRecordByID(ctx, recordID)
	if err != nil {
		return RetainedRestoreResult{}, err
	}
	resolvedTarget := strings.TrimSpace(targetID)
	if resolvedTarget != "" {
		if rec.RecordKind == RetainedKindSeries {
			if r, rErr := s.ResolveSeriesID(ctx, resolvedTarget); rErr == nil {
				resolvedTarget = r
			}
		} else {
			if r, rErr := s.ResolveBookID(ctx, resolvedTarget); rErr == nil {
				resolvedTarget = r
			}
		}
	} else {
		libIDs, libNames, err := s.visibleTopLevelLibraries(ctx)
		if err != nil {
			return RetainedRestoreResult{}, err
		}
		target, err := s.findLiveTargetForRetained(ctx, rec, parseRetainedPayload(rec.PayloadJSON), libIDs, libNames)
		if err != nil {
			return RetainedRestoreResult{}, err
		}
		if target == nil {
			return RetainedRestoreResult{}, ErrRetainedNoTarget
		}
		resolvedTarget = target.ID
	}

	var res RetainedRestoreResult
	if err := RetryOnBusyDefault(ctx, func() error {
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			// Re-read inside tx to prevent concurrent double-restore.
			fresh, err := scanRetainedRecord(tx.QueryRowContext(ctx,
				`SELECT `+retainedRecordColumns+` FROM retained_user_records WHERE id=?`, rec.ID))
			if errors.Is(err, sql.ErrNoRows) {
				return ErrRetainedRecordNotFound
			}
			if err != nil {
				return err
			}
			res, err = s.restoreRetainedRecordAdminTx(ctx, tx, fresh, resolvedTarget)
			return err
		})
	}); err != nil {
		return RetainedRestoreResult{}, err
	}
	if res.MetaRestored {
		s.NotifyBookSearchDirty()
	}
	if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
		s.wakeSearchFTSWorker()
	}
	return res, nil
}

// RestoreMatchedRetainedRecords batch-restores all retained records that have a live match
// using bounded cursor chunks (<= 100 records per write transaction; series pass first, then
// book pass) to avoid long WAL write-lock holds or whole-batch RetryOnBusy replays.
func (s *Store) RestoreMatchedRetainedRecords(ctx context.Context) (RetainedBatchRestoreResult, error) {
	libIDs, libNames, err := s.visibleTopLevelLibraries(ctx)
	if err != nil {
		return RetainedBatchRestoreResult{}, err
	}
	type pair struct {
		rec      RetainedUserRecord
		targetID string
	}

	results := make([]RetainedRestoreResult, 0)
	skipped := 0
	anyMeta := false

	for _, kind := range []string{RetainedKindSeries, RetainedKindBook} {
		var cursorDeletedAt, cursorID string
		hasCursor := false
		for {
			if err := ctx.Err(); err != nil {
				return RetainedBatchRestoreResult{}, err
			}
			var batch []RetainedUserRecord
			if hasCursor {
				batch, err = s.queryRetainedRows(ctx, `
SELECT `+retainedRecordColumns+`
FROM retained_user_records INDEXED BY idx_retained_deleted_at
WHERE deleted_at <= ? AND (deleted_at < ? OR id < ?) AND record_kind=?
ORDER BY deleted_at DESC, id DESC
LIMIT ?`, cursorDeletedAt, cursorDeletedAt, cursorID, kind, retainedRestoreBatchSize)
			} else {
				batch, err = s.queryRetainedRows(ctx, `
SELECT `+retainedRecordColumns+`
FROM retained_user_records INDEXED BY idx_retained_deleted_at
WHERE record_kind=?
ORDER BY deleted_at DESC, id DESC
LIMIT ?`, kind, retainedRestoreBatchSize)
			}
			if err != nil {
				return RetainedBatchRestoreResult{}, err
			}
			if len(batch) == 0 {
				break
			}
			last := batch[len(batch)-1]
			cursorDeletedAt = last.DeletedAt
			cursorID = last.ID
			hasCursor = true

			matched := make([]pair, 0, len(batch))
			for _, r := range batch {
				target, err := s.findLiveTargetForRetained(ctx, r, parseRetainedPayload(r.PayloadJSON), libIDs, libNames)
				if err != nil {
					return RetainedBatchRestoreResult{}, err
				}
				if target == nil {
					skipped++
					continue
				}
				matched = append(matched, pair{rec: r, targetID: target.ID})
			}

			if len(matched) > 0 {
				var batchResults []RetainedRestoreResult
				batchSkipped := 0
				batchMeta := false
				if err := RetryOnBusyDefault(ctx, func() error {
					batchResults = make([]RetainedRestoreResult, 0, len(matched))
					batchSkipped = 0
					batchMeta = false
					return s.WithTx(ctx, func(tx *sql.Tx) error {
						for _, item := range matched {
							fresh, err := scanRetainedRecord(tx.QueryRowContext(ctx,
								`SELECT `+retainedRecordColumns+` FROM retained_user_records WHERE id=?`, item.rec.ID))
							if errors.Is(err, sql.ErrNoRows) {
								continue
							}
							if err != nil {
								return err
							}
							r, err := s.restoreRetainedRecordAdminTx(ctx, tx, fresh, item.targetID)
							if errors.Is(err, ErrRetainedNoTarget) {
								batchSkipped++
								continue
							}
							if err != nil {
								return err
							}
							if r.MetaRestored {
								batchMeta = true
							}
							batchResults = append(batchResults, r)
						}
						return nil
					})
				}); err != nil {
					return RetainedBatchRestoreResult{}, err
				}
				results = append(results, batchResults...)
				skipped += batchSkipped
				if batchMeta {
					anyMeta = true
				}
			}

			if len(batch) < retainedRestoreBatchSize {
				break
			}
		}
	}

	if anyMeta {
		s.NotifyBookSearchDirty()
	}
	if len(results) > 0 {
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.wakeSearchFTSWorker()
		}
	}
	return RetainedBatchRestoreResult{
		RestoredCount: len(results),
		SkippedCount:  skipped,
		Results:       results,
	}, nil
}

// RestoreRetainedRecordsForUser restores retained records matched to a target entity:
//   - When isAdmin == true: restores full metadata, covers, all users' progress, collections/readlists,
//     and consumes the retained record(s).
//   - When isAdmin == false: restores ONLY userID's own reading progress on matched book records
//     (never touching metadata, covers, collections/readlists, or other users' progress), strips only
//     userID from payload.Progress, and deletes a record only if zero data remains in it.
func (s *Store) RestoreRetainedRecordsForUser(
	ctx context.Context,
	userID string,
	isAdmin bool,
	matches []RetainedEntityMatch,
	recordIDFilter []string,
) (RetainedBatchRestoreResult, error) {
	filterSet := make(map[string]struct{}, len(recordIDFilter))
	for _, id := range recordIDFilter {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			filterSet[trimmed] = struct{}{}
		}
	}
	var seriesMatches, bookMatches []RetainedEntityMatch
	for _, m := range matches {
		if len(filterSet) > 0 {
			if _, ok := filterSet[m.Record.ID]; !ok {
				continue
			}
		}
		if m.Record.RecordKind == RetainedKindSeries {
			if isAdmin {
				seriesMatches = append(seriesMatches, m)
			}
		} else if m.Record.RecordKind == RetainedKindBook && m.TargetBookID != "" {
			bookMatches = append(bookMatches, m)
		}
	}
	ordered := append(seriesMatches, bookMatches...)
	if len(ordered) == 0 {
		return RetainedBatchRestoreResult{Results: []RetainedRestoreResult{}}, nil
	}

	var results []RetainedRestoreResult
	anyMeta := false
	now := nowText()

	if err := RetryOnBusyDefault(ctx, func() error {
		results = make([]RetainedRestoreResult, 0, len(ordered))
		anyMeta = false
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			for _, m := range ordered {
				fresh, err := scanRetainedRecord(tx.QueryRowContext(ctx,
					`SELECT `+retainedRecordColumns+` FROM retained_user_records WHERE id=?`, m.Record.ID))
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				if isAdmin {
					targetID := m.TargetSeriesID
					if fresh.RecordKind == RetainedKindBook {
						targetID = m.TargetBookID
					}
					r, err := s.restoreRetainedRecordAdminTx(ctx, tx, fresh, targetID)
					if errors.Is(err, ErrRetainedNoTarget) {
						continue
					}
					if err != nil {
						return err
					}
					if r.MetaRestored {
						anyMeta = true
					}
					results = append(results, r)
					continue
				}

				// Non-admin user: restore strictly own reading progress on this book only.
				if fresh.RecordKind != RetainedKindBook {
					continue
				}
				payload := parseRetainedPayload(fresh.PayloadJSON)
				var ownEntry *RetainedProgressEntry
				remainingProg := make([]RetainedProgressEntry, 0, len(payload.Progress))
				for _, p := range payload.Progress {
					if p.UserID == userID {
						cp := p
						ownEntry = &cp
					} else {
						remainingProg = append(remainingProg, p)
					}
				}
				if ownEntry == nil {
					continue
				}
				wrote, err := s.restoreBookProgressEntryTx(ctx, tx, userID, m.TargetBookID, m.TargetSeriesID, *ownEntry)
				if err != nil {
					return err
				}
				payload.Progress = remainingProg
				hasProgress := len(remainingProg) > 0
				consumed := false
				if !hasProgress && !fresh.HasManualMeta && !fresh.HasCollections {
					if _, err := tx.ExecContext(ctx, `DELETE FROM retained_user_records WHERE id=?`, fresh.ID); err != nil {
						return err
					}
					consumed = true
				} else {
					raw, err := json.Marshal(payload)
					if err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `
UPDATE retained_user_records SET has_progress=?, payload_json=?, updated_at=? WHERE id=?`,
						boolInt(hasProgress), string(raw), now, fresh.ID); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `DELETE FROM retained_progress_users WHERE user_id=? AND retained_id=?`, userID, fresh.ID); err != nil {
						return err
					}
				}
				if wrote {
					if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET progress=progress+1 WHERE id=1`); err != nil {
						return err
					}
				}
				r := RetainedRestoreResult{
					RecordID:       fresh.ID,
					RecordKind:     fresh.RecordKind,
					TargetID:       m.TargetBookID,
					TargetSeriesID: m.TargetSeriesID,
					TargetBookID:   m.TargetBookID,
					Restored:       true,
					Consumed:       consumed,
				}
				if wrote {
					r.ProgressRestored = 1
				}
				results = append(results, r)
			}
			return nil
		})
	}); err != nil {
		return RetainedBatchRestoreResult{}, err
	}

	if isAdmin {
		if anyMeta {
			s.NotifyBookSearchDirty()
		}
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.wakeSearchFTSWorker()
		}
	}
	return RetainedBatchRestoreResult{
		RestoredCount: len(results),
		Results:       results,
	}, nil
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
