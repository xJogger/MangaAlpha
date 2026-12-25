package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type BangumiTrackerRecord struct {
	BgmSubjectID    int64   `json:"bgmSubjectId"`
	SeriesID        string  `json:"seriesId"`
	SeriesTitle     string  `json:"seriesTitle"`
	Status          string  `json:"status"` // synced | skipped | failed | pending
	RemoteType      int     `json:"remoteType"`
	RemoteVolStatus int     `json:"remoteVolStatus"`
	RemoteEpStatus  int     `json:"remoteEpStatus"`
	RemotePrivate   bool    `json:"remotePrivate"`
	LastLocalVol    int     `json:"lastLocalVol"`
	LastLocalEp     int     `json:"lastLocalEp"`
	LastError       string  `json:"lastError,omitempty"`
	LastSyncedAt    *string `json:"lastSyncedAt,omitempty"`
	UpdatedAt       string  `json:"updatedAt"`
}

type BangumiTrackerSeriesSnapshot struct {
	SeriesID                   string
	SeriesName                 string
	SeriesRelativePath         string
	SeriesTitle                string
	ProviderType               string
	TreatBareNumbersAsChapters bool
	OneShot                    bool
	BgmSubjectID               int64
	SeriesStatus               string
	TotalBookCount             *int
	TotalEpisodeCount          *int
	Books                      []BangumiTrackerBookEntry
	IsNSFW                     bool
	TotalBooks                 int
	CompletedCount             int
	HasAnyProgress             bool
	MaxCompletedOrdinal        int
	AllCompleted               bool
}

type BangumiTrackerBookEntry struct {
	BookID              string
	Name                string
	EffectiveNumberSort float64
	MetaTitle           string
	MetaNumber          string
	BgmSubjectID        int64
	Completed           bool
	Page                int
	IsSuwayomiChapter   bool
}

func (s *Store) UpsertBangumiTrackerRecord(ctx context.Context, rec BangumiTrackerRecord) error {
	if rec.BgmSubjectID <= 0 {
		return nil
	}
	userID := UserIDFromContext(ctx)
	now := nowText()
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = now
	}
	privateInt := 0
	if rec.RemotePrivate {
		privateInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO bangumi_tracker_records(
 user_id,bgm_subject_id,series_id,series_title,status,remote_type,remote_vol_status,remote_ep_status,
 remote_private,last_local_vol,last_local_ep,last_error,last_synced_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,bgm_subject_id) DO UPDATE SET
 series_id=excluded.series_id,
 series_title=excluded.series_title,
 status=excluded.status,
 remote_type=excluded.remote_type,
 remote_vol_status=excluded.remote_vol_status,
 remote_ep_status=excluded.remote_ep_status,
 remote_private=excluded.remote_private,
 last_local_vol=excluded.last_local_vol,
 last_local_ep=excluded.last_local_ep,
 last_error=excluded.last_error,
 last_synced_at=coalesce(excluded.last_synced_at, bangumi_tracker_records.last_synced_at),
 updated_at=excluded.updated_at`,
		userID, rec.BgmSubjectID, strings.TrimSpace(rec.SeriesID), strings.TrimSpace(rec.SeriesTitle),
		strings.TrimSpace(rec.Status), rec.RemoteType, rec.RemoteVolStatus, rec.RemoteEpStatus,
		privateInt, rec.LastLocalVol, rec.LastLocalEp, strings.TrimSpace(rec.LastError),
		rec.LastSyncedAt, rec.UpdatedAt,
	)
	return err
}

func (s *Store) BangumiTrackerRecordBySubject(ctx context.Context, subjectID int64) (BangumiTrackerRecord, bool, error) {
	if subjectID <= 0 {
		return BangumiTrackerRecord{}, false, nil
	}
	userID := UserIDFromContext(ctx)
	var (
		rec        BangumiTrackerRecord
		privateInt int
		syncedAt   sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
SELECT bgm_subject_id,series_id,series_title,status,remote_type,remote_vol_status,remote_ep_status,
 remote_private,last_local_vol,last_local_ep,last_error,last_synced_at,updated_at
FROM bangumi_tracker_records WHERE user_id=? AND bgm_subject_id=?`, userID, subjectID).Scan(
		&rec.BgmSubjectID, &rec.SeriesID, &rec.SeriesTitle, &rec.Status,
		&rec.RemoteType, &rec.RemoteVolStatus, &rec.RemoteEpStatus, &privateInt, &rec.LastLocalVol, &rec.LastLocalEp,
		&rec.LastError, &syncedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BangumiTrackerRecord{}, false, nil
	}
	if err != nil {
		return BangumiTrackerRecord{}, false, err
	}
	rec.RemotePrivate = privateInt != 0
	if syncedAt.Valid && strings.TrimSpace(syncedAt.String) != "" {
		v := syncedAt.String
		rec.LastSyncedAt = &v
	}
	return rec, true, nil
}

func (s *Store) ListBangumiTrackerRecords(ctx context.Context, limit int) ([]BangumiTrackerRecord, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT bgm_subject_id,series_id,series_title,status,remote_type,remote_vol_status,remote_ep_status,
 remote_private,last_local_vol,last_local_ep,last_error,last_synced_at,updated_at
FROM bangumi_tracker_records
WHERE user_id=?
ORDER BY updated_at DESC
LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BangumiTrackerRecord, 0)
	for rows.Next() {
		var (
			rec        BangumiTrackerRecord
			privateInt int
			syncedAt   sql.NullString
		)
		if err := rows.Scan(
			&rec.BgmSubjectID, &rec.SeriesID, &rec.SeriesTitle, &rec.Status,
			&rec.RemoteType, &rec.RemoteVolStatus, &rec.RemoteEpStatus, &privateInt, &rec.LastLocalVol, &rec.LastLocalEp,
			&rec.LastError, &syncedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		rec.RemotePrivate = privateInt != 0
		if syncedAt.Valid && strings.TrimSpace(syncedAt.String) != "" {
			v := syncedAt.String
			rec.LastSyncedAt = &v
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) BangumiTrackerSeriesSnapshot(ctx context.Context, seriesID string) (BangumiTrackerSeriesSnapshot, bool, error) {
	scope, scoped := UserScopeFromContext(ctx)
	series, err := s.seriesByID(ctx, seriesID, false, scoped && !scope.AllowNSFW)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BangumiTrackerSeriesSnapshot{}, false, nil
		}
		return BangumiTrackerSeriesSnapshot{}, false, err
	}
	meta, err := s.SeriesMetadataByID(ctx, series)
	if err != nil {
		return BangumiTrackerSeriesSnapshot{}, false, err
	}
	var bgmID int64
	if meta.BgmSubjectID != nil && *meta.BgmSubjectID > 0 {
		bgmID = *meta.BgmSubjectID
	}
	displayTitle := strings.TrimSpace(meta.Title)
	if displayTitle == "" {
		displayTitle = series.Name
	}
	var rawProvider string
	if err := s.db.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, series.LibraryID).Scan(&rawProvider); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return BangumiTrackerSeriesSnapshot{}, false, err
	}
	providerType := (Library{ProviderType: rawProvider}).EffectiveProvider()

	snap := BangumiTrackerSeriesSnapshot{
		SeriesID:           series.ID,
		SeriesName:         series.Name,
		SeriesRelativePath: series.RelativePath,
		SeriesTitle:        displayTitle,
		ProviderType:       providerType,
		OneShot:            series.EffectiveOneShot(),
		BgmSubjectID:       bgmID,
		SeriesStatus:       strings.TrimSpace(meta.Status),
		TotalBookCount:     meta.TotalBookCount,
		TotalEpisodeCount:  meta.TotalEpisodeCount,
		IsNSFW:             meta.IsNSFW,
	}
	userID := UserIDFromContext(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT b.id, b.file_id, b.name, b.size, b.effective_number_sort,
 coalesce(bm.title,''), coalesce(bm.number,''), coalesce(bm.bgm_subject_id,0),
 p.book_id IS NOT NULL, coalesce(p.completed,0), coalesce(p.page,0)
FROM books b
LEFT JOIN book_read_progress p ON p.user_id=? AND p.book_id=b.id
LEFT JOIN book_metadata bm ON bm.book_id=b.id
WHERE b.series_id=?
ORDER BY b.effective_number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC`, userID, series.ID)
	if err != nil {
		return BangumiTrackerSeriesSnapshot{}, false, err
	}
	defer rows.Close()

	var (
		bookFileIDs []string
		bookSizes   []int64
	)
	for rows.Next() {
		var (
			book        BangumiTrackerBookEntry
			fileID      string
			size        int64
			hasProgress bool
			completed   int
		)
		if err := rows.Scan(&book.BookID, &fileID, &book.Name, &size, &book.EffectiveNumberSort,
			&book.MetaTitle, &book.MetaNumber, &book.BgmSubjectID,
			&hasProgress, &completed, &book.Page); err != nil {
			return BangumiTrackerSeriesSnapshot{}, false, err
		}
		book.Completed = hasProgress && completed != 0
		snap.Books = append(snap.Books, book)
		bookFileIDs = append(bookFileIDs, fileID)
		bookSizes = append(bookSizes, size)
		if hasProgress && (book.Completed || book.Page > 0) {
			snap.HasAnyProgress = true
		}
		if book.Completed {
			snap.CompletedCount++
			snap.MaxCompletedOrdinal = len(snap.Books)
		}
	}
	snap.TotalBooks = len(snap.Books)
	if err := rows.Err(); err != nil {
		return BangumiTrackerSeriesSnapshot{}, false, err
	}
	snap.AllCompleted = snap.TotalBooks > 0 && snap.CompletedCount == snap.TotalBooks

	const suwayomiChapterPrefix = "suwayomi:ch:"
	switch providerType {
	case ProviderSuwayomi:
		snap.TreatBareNumbersAsChapters = true
		for i := range snap.Books {
			snap.Books[i].IsSuwayomiChapter = true
		}
	case ProviderUnion:
		if len(snap.Books) > 0 {
			srcRows, err := s.db.QueryContext(ctx, `
SELECT b.id, coalesce(sl.provider_type, ''), coalesce(sb.file_id, '')
FROM books b
JOIN union_book_sources ubs ON ubs.union_book_id = b.id
LEFT JOIN libraries sl ON sl.id = ubs.source_library_id
LEFT JOIN books sb ON sb.id = ubs.source_book_id
WHERE b.series_id = ?`, series.ID)
			if err != nil {
				return BangumiTrackerSeriesSnapshot{}, false, err
			}
			defer srcRows.Close()

			hasMapped := make(map[string]bool, len(snap.Books))
			bookHasSuwayomi := make(map[string]bool)
			bookHasPhysical := make(map[string]bool)
			for srcRows.Next() {
				var bid, srcProvider, srcFileID string
				if err := srcRows.Scan(&bid, &srcProvider, &srcFileID); err != nil {
					return BangumiTrackerSeriesSnapshot{}, false, err
				}
				hasMapped[bid] = true
				effSrcProvider := (Library{ProviderType: srcProvider}).EffectiveProvider()
				if effSrcProvider == ProviderSuwayomi || strings.HasPrefix(srcFileID, suwayomiChapterPrefix) {
					bookHasSuwayomi[bid] = true
				}
				if IsPhysicalArchiveProvider(effSrcProvider) {
					bookHasPhysical[bid] = true
				}
			}
			if err := srcRows.Err(); err != nil {
				return BangumiTrackerSeriesSnapshot{}, false, err
			}

			seriesHasSuwayomi := false
			seriesHasPhysical := false
			for i := range snap.Books {
				bid := snap.Books[i].BookID
				if hasMapped[bid] {
					if bookHasSuwayomi[bid] {
						seriesHasSuwayomi = true
					}
					if bookHasPhysical[bid] {
						seriesHasPhysical = true
					}
					if bookHasSuwayomi[bid] && !bookHasPhysical[bid] {
						snap.Books[i].IsSuwayomiChapter = true
					}
				} else if strings.HasPrefix(bookFileIDs[i], suwayomiChapterPrefix) {
					seriesHasSuwayomi = true
					snap.Books[i].IsSuwayomiChapter = true
				} else if bookSizes[i] > 0 || bookFileIDs[i] != "" {
					seriesHasPhysical = true
				}
			}
			snap.TreatBareNumbersAsChapters = seriesHasSuwayomi && !seriesHasPhysical
		}
	}
	return snap, true, nil
}
