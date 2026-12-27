package database

// INVARIANT(§2.8)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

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
		if seriesReady, _ := s.SearchIndexReady(); rec.NormTitle != "" && rec.OrigName != "" && seriesReady {
			if phrase := safeFTSQueryPhrase(rec.OrigName); phrase != "" {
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
	// 2. Exact filename + positive file size via idx_books_library_name(library_id, name) with parent series guard.
	// Zero-size virtual chapters skip Step 2 and match via Step 3a/3b parent-series-scoped norm_title.
	if rec.OrigFileName != "" && rec.FileSize > 0 {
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
			if size <= 0 || size != rec.FileSize {
				continue
			}
			if sha1 != "" && rec.FileSHA1 != "" && !strings.EqualFold(sha1, rec.FileSHA1) {
				continue
			}
			if !bookParentSeriesMatches(retParent, liveParentFromRow(sName, smTitle, smBgmID, smExtSrc, smExtEntry)) {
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
	if _, booksReady := s.SearchIndexReady(); rec.NormTitle != "" && booksReady {
		qSeed := strings.TrimSpace(StripArchiveExt(rec.OrigFileName))
		if qSeed == "" {
			qSeed = strings.TrimSpace(rec.OrigName)
		}
		if phrase := safeFTSQueryPhrase(qSeed); phrase != "" {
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

func applyRetainedSeriesMeta(dst *SeriesMetadata, src *RetainedSeriesMetaSnapshot, seriesName, oldSeriesName string) {
	if src == nil {
		return
	}
	isManual := isManualOrigin(src.MatchOrigin)
	dstProtected := isManualOrigin(dst.MatchOrigin) || dst.MatchOrigin == BookMatchManualUnmatched
	restoredBgm := false
	if src.BgmSubjectID != nil && *src.BgmSubjectID > 0 && (isManual || (!dstProtected && (dst.BgmSubjectID == nil || *dst.BgmSubjectID == 0))) {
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
		restoredBgm = true
	}
	restoredExt := false
	if src.ExtSourceID != "" && src.ExtEntryID != "" && (isManual || (!dstProtected && dst.ExtEntryID == "")) {
		dst.ExtSourceID = src.ExtSourceID
		dst.ExtEntryID = src.ExtEntryID
		dst.ExtCoverURL = src.ExtCoverURL
		dst.ExtCoverPath = src.ExtCoverPath
		restoredExt = true
	}
	if isManual {
		dst.MatchOrigin = src.MatchOrigin
		if src.ScrapeStatus != "" {
			dst.ScrapeStatus = src.ScrapeStatus
		}
		dst.ScrapeConfidence = src.ScrapeConfidence
	} else if (restoredBgm || restoredExt) && !dstProtected && dst.MatchOrigin == "" &&
		(src.MatchOrigin == "auto" || src.MatchOrigin == "") {
		// Preserve automatic scrape origin when restoring external IDs onto a blank
		// target so saveSeriesMetadataTx does not treat empty match_origin as a
		// legacy protected manual binding.
		dst.MatchOrigin = "auto"
		if src.ScrapeStatus != "" && src.ScrapeStatus != ScrapeStatusNone {
			dst.ScrapeStatus = src.ScrapeStatus
		} else {
			dst.ScrapeStatus = ScrapeStatusMatched
		}
		if src.ScrapeConfidence > 0 {
			dst.ScrapeConfidence = src.ScrapeConfidence
		}
	}
	if src.CoverSource != "" && src.CoverSource != CoverSourceAuto {
		dst.CoverSource = src.CoverSource
	}
	if !dst.StatusLock && (src.StatusLock || (isManual && src.Status != "")) {
		if src.Status != "" {
			dst.Status = normalizeSeriesStatus(src.Status)
		}
		if src.StatusLock {
			dst.StatusLock = true
		}
	}
	effectiveOldSeriesName := firstNonEmpty(strings.TrimSpace(src.OrigSeriesName), strings.TrimSpace(oldSeriesName))
	customTitle := isCustomRetainedTitle(src.Title, effectiveOldSeriesName)
	legacyManualTitle := effectiveOldSeriesName == "" && isManual && strings.TrimSpace(src.Title) != ""
	if !dst.TitleLock {
		if src.TitleLock {
			if strings.TrimSpace(src.Title) != "" {
				dst.Title = strings.TrimSpace(src.Title)
				dst.titleSourceProjection = ""
			} else if dst.Title == "" {
				dst.Title = seriesName
			}
			dst.TitleLock = true
		} else if customTitle || legacyManualTitle {
			if strings.TrimSpace(src.Title) != "" {
				dst.Title = strings.TrimSpace(src.Title)
				dst.titleSourceProjection = ""
			}
		}
	}
	customTitleSort := isCustomRetainedTitle(src.TitleSort, effectiveOldSeriesName)
	legacyManualTitleSort := effectiveOldSeriesName == "" && isManual && strings.TrimSpace(src.TitleSort) != ""
	if !dst.TitleSortLock {
		if src.TitleSortLock {
			if strings.TrimSpace(src.TitleSort) != "" {
				dst.TitleSort = strings.TrimSpace(src.TitleSort)
			}
			dst.TitleSortLock = true
		} else if customTitleSort || legacyManualTitleSort {
			if strings.TrimSpace(src.TitleSort) != "" {
				dst.TitleSort = strings.TrimSpace(src.TitleSort)
			}
		}
	}
	if !dst.SummaryLock && (src.SummaryLock || (isManual && src.Summary != "")) {
		dst.Summary = src.Summary
		if src.SummaryLock {
			dst.SummaryLock = true
		}
	}
	if !dst.ReadingDirLock && (src.ReadingDirLock || (isManual && src.ReadingDirection != "")) {
		dst.ReadingDirection = normalizeReadingDirection(src.ReadingDirection)
		dst.readingDirectionInferred = false
		if src.ReadingDirLock {
			dst.ReadingDirLock = true
		}
	}
	if !dst.PublisherLock && (src.PublisherLock || (isManual && src.Publisher != "")) {
		dst.Publisher = src.Publisher
		if src.PublisherLock {
			dst.PublisherLock = true
		}
	}
	if !dst.AgeRatingLock && (src.AgeRatingLock || (isManual && src.AgeRating != nil)) {
		dst.AgeRating = src.AgeRating
		if src.AgeRatingLock {
			dst.AgeRatingLock = true
		}
	}
	if !dst.LanguageLock && (src.LanguageLock || (isManual && src.Language != "")) {
		dst.Language = src.Language
		if src.LanguageLock {
			dst.LanguageLock = true
		}
	}
	if !dst.TotalBookCountLock && (src.TotalBookCountLock || (isManual && src.TotalBookCount != nil)) {
		dst.TotalBookCount = src.TotalBookCount
		if src.TotalEpisodeCount != nil {
			dst.TotalEpisodeCount = src.TotalEpisodeCount
		}
		if src.TotalBookCountLock {
			dst.TotalBookCountLock = true
		}
	}
	if !dst.ReleaseDateLock && (src.ReleaseDateLock || (isManual && src.ReleaseDate != "")) {
		dst.ReleaseDate = src.ReleaseDate
		if src.ReleaseDateLock {
			dst.ReleaseDateLock = true
		}
	}
	if !dst.GenresLock && (src.GenresLock || (isManual && len(src.Genres) > 0)) {
		dst.Genres = cleanStringSlice(src.Genres)
		if src.GenresLock {
			dst.GenresLock = true
		}
	}
	if !dst.TagsLock && (src.TagsLock || (isManual && len(src.Tags) > 0)) {
		dst.Tags = cleanStringSlice(src.Tags)
		if src.TagsLock {
			dst.TagsLock = true
		}
	}
	if !dst.AuthorsLock && (src.AuthorsLock || (isManual && len(src.Authors) > 0)) {
		dst.Authors = cleanAuthors(src.Authors)
		if src.AuthorsLock {
			dst.AuthorsLock = true
		}
	}
	if !dst.AlternateTitlesLock && (src.AlternateTitlesLock || (isManual && len(src.AlternateTitles) > 0)) {
		dst.AlternateTitles = cleanAlternateTitles(src.AlternateTitles)
		if src.AlternateTitlesLock {
			dst.AlternateTitlesLock = true
		}
	}
	if !dst.LinksLock && (src.LinksLock || (isManual && len(src.Links) > 0)) {
		dst.Links = cleanWebLinks(src.Links)
		if src.LinksLock {
			dst.LinksLock = true
		}
	}
	if !dst.SharingLabelsLock && (src.SharingLabelsLock || (isManual && len(src.SharingLabels) > 0)) {
		dst.SharingLabels = cleanStringSlice(src.SharingLabels)
		if src.SharingLabelsLock {
			dst.SharingLabelsLock = true
		}
	}
	if !dst.NSFWLock && (src.NSFWLock || src.IsNSFW) {
		dst.IsNSFW = src.IsNSFW
		if src.NSFWLock {
			dst.NSFWLock = true
		}
	}
}

func applyRetainedBookMeta(dst *BookMetadata, src *RetainedBookMetaSnapshot, oldFileName string) {
	if src == nil {
		return
	}
	isManual := isManualOrigin(src.MatchOrigin)
	effectiveOldFileName := firstNonEmpty(strings.TrimSpace(src.OrigFileName), strings.TrimSpace(oldFileName))
	customTitle := isCustomRetainedTitle(src.Title, effectiveOldFileName)
	legacyManualTitle := effectiveOldFileName == "" && isManual && strings.TrimSpace(src.Title) != ""
	if !dst.TitleLock {
		if src.TitleLock {
			dst.Title = src.Title
			dst.explicitEmpty |= src.ExplicitEmpty & bookTitleOverride
			dst.TitleLock = true
		} else {
			switch {
			case customTitle || legacyManualTitle:
				dst.Title = strings.TrimSpace(src.Title)
				dst.explicitEmpty |= src.ExplicitEmpty & bookTitleOverride
			case src.ExplicitEmpty&bookTitleOverride != 0 && strings.TrimSpace(src.Title) == "":
				dst.Title = ""
				dst.explicitEmpty |= bookTitleOverride
			}
		}
	}
	if !dst.SummaryLock && (src.SummaryLock || (isManual && src.Summary != "") || src.ExplicitEmpty&bookSummaryOverride != 0) {
		dst.Summary = src.Summary
		dst.explicitEmpty |= src.ExplicitEmpty & bookSummaryOverride
		if src.SummaryLock {
			dst.SummaryLock = true
		}
	}
	if !dst.NumberLock && (src.NumberLock || (isManual && src.Number != "") || src.ExplicitEmpty&bookNumberOverride != 0) {
		dst.Number = src.Number
		dst.explicitEmpty |= src.ExplicitEmpty & bookNumberOverride
		if src.NumberLock {
			dst.NumberLock = true
		}
	}
	if !dst.NumberSortLock && (src.NumberSortLock || (isManual && src.NumberSort != nil)) {
		dst.NumberSort = src.NumberSort
		if src.NumberSortLock {
			dst.NumberSortLock = true
		}
	}
	if !dst.ReleaseDateLock && (src.ReleaseDateLock || (isManual && src.ReleaseDate != "") || src.ExplicitEmpty&bookReleaseDateOverride != 0) {
		dst.ReleaseDate = src.ReleaseDate
		dst.explicitEmpty |= src.ExplicitEmpty & bookReleaseDateOverride
		if src.ReleaseDateLock {
			dst.ReleaseDateLock = true
		}
	}
	if !dst.ISBNLock && (src.ISBNLock || (isManual && src.ISBN != "") || src.ExplicitEmpty&bookISBNOverride != 0) {
		dst.ISBN = src.ISBN
		dst.explicitEmpty |= src.ExplicitEmpty & bookISBNOverride
		if src.ISBNLock {
			dst.ISBNLock = true
		}
	}
	if !dst.AuthorsLock && (src.AuthorsLock || (isManual && len(src.Authors) > 0) || src.ExplicitEmpty&bookAuthorsOverride != 0) {
		dst.Authors = cleanAuthors(src.Authors)
		dst.explicitEmpty |= src.ExplicitEmpty & bookAuthorsOverride
		if src.AuthorsLock {
			dst.AuthorsLock = true
		}
	}
	if !dst.TagsLock && (src.TagsLock || (isManual && len(src.Tags) > 0) || src.ExplicitEmpty&bookTagsOverride != 0) {
		dst.Tags = cleanStringSlice(src.Tags)
		dst.explicitEmpty |= src.ExplicitEmpty & bookTagsOverride
		if src.TagsLock {
			dst.TagsLock = true
		}
	}
	if !dst.LinksLock && (src.LinksLock || (isManual && len(src.Links) > 0) || src.ExplicitEmpty&bookLinksOverride != 0) {
		dst.Links = cleanWebLinks(src.Links)
		dst.explicitEmpty |= src.ExplicitEmpty & bookLinksOverride
		if src.LinksLock {
			dst.LinksLock = true
		}
	}
	dstProtected := isManualOrigin(dst.MatchOrigin) || dst.MatchOrigin == BookMatchManualUnmatched
	restoredBgm := false
	if src.BgmSubjectID > 0 && (isManual || (!dstProtected && dst.BgmSubjectID == 0)) {
		dst.BgmSubjectID = src.BgmSubjectID
		dst.BgmCoverURL = src.BgmCoverURL
		dst.BgmCoverPath = src.BgmCoverPath
		dst.BgmIsNSFW = src.BgmIsNSFW
		restoredBgm = true
	}
	restoredExt := false
	if src.ExtSourceID != "" && src.ExtEntryID != "" && (isManual || (!dstProtected && dst.ExtEntryID == "")) {
		dst.ExtSourceID = src.ExtSourceID
		dst.ExtEntryID = src.ExtEntryID
		dst.ExtCoverURL = src.ExtCoverURL
		dst.ExtCoverPath = src.ExtCoverPath
		restoredExt = true
	}
	if isManual {
		dst.MatchOrigin = src.MatchOrigin
	} else if (restoredBgm || restoredExt) && !dstProtected && dst.MatchOrigin == "" &&
		(src.MatchOrigin == "auto" || src.MatchOrigin == "") {
		dst.MatchOrigin = "auto"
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

func restoreRetainedSeriesMetaTx(
	ctx context.Context,
	tx *sql.Tx,
	series Series,
	rec RetainedUserRecord,
	payload RetainedPayload,
	now string,
) error {
	current, err := readSeriesMetadata(ctx, tx, series)
	if err != nil {
		return err
	}
	oldSeriesName := firstNonEmpty(strings.TrimSpace(payload.OrigSeriesName), strings.TrimSpace(rec.OrigName))
	applyRetainedSeriesMeta(&current, payload.SeriesMeta, series.Name, oldSeriesName)
	if err := enforceSeriesNSFWForExistingBooksTx(ctx, tx, &current); err != nil {
		return err
	}
	if err := upsertSeriesMetadataAndTaxonomyTx(ctx, tx, current, now); err != nil {
		return err
	}
	if payload.SeriesMeta.OneShotOverride && !series.OneShot && series.BooksCount == 1 {
		if _, err := tx.ExecContext(ctx, `UPDATE series SET one_shot_override=1, updated_at=? WHERE id=?`, now, series.ID); err != nil {
			return err
		}
	}
	return nil
}

func isSkippableRetainedBatchRestoreErr(err error) bool {
	return errors.Is(err, ErrRetainedNoTarget) || errors.Is(err, ErrBookBangumiNSFWConflict)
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
			if err := restoreRetainedSeriesMetaTx(ctx, tx, series, rec, payload, now); err != nil {
				return RetainedRestoreResult{}, err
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
			applyRetainedBookMeta(m, payload.BookMeta, strings.TrimSpace(rec.OrigFileName))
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
							if isSkippableRetainedBatchRestoreErr(err) {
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
