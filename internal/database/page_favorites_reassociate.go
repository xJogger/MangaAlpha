package database

// INVARIANT(§2.10)

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"
)

const (
	pageFavReassocBatchSize = 200
	pageFavReassocMaxScan   = 2000
)

type pageFavoriteReassocCandidate struct {
	bookID    string
	seriesID  string
	name      string
	numberLbl string
	numberSrt float64
	pageCount int
}

type pageFavoriteRebind struct {
	favID    string
	bookID   string
	seriesID string
}

// reassociatePageFavoritesBestEffort invokes ReassociatePageFavorites after catalog mutations
// and logs a structured warning on non-canceled failure (never silently dropping errors).
func (s *Store) reassociatePageFavoritesBestEffort(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if _, err := s.ReassociatePageFavorites(ctx); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		if s.logger != nil {
			s.logger.Warn("page favorites auto-reassociation failed", "error", err)
		}
	}
}

// ReassociatePageFavorites scans detached user_page_favorites (book_id IS NULL) across
// cursor-paginated batches and rebinds them to accessible live books using indexed
// fingerprint/metadata lookups (0 archive unpack, UD-01).
func (s *Store) ReassociatePageFavorites(ctx context.Context) (int, error) {
	var hasDetached bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM user_page_favorites WHERE book_id IS NULL)`,
	).Scan(&hasDetached); err != nil || !hasDetached {
		return 0, err
	}

	allLibIDs, _, err := s.visibleTopLevelLibraries(ctx)
	if err != nil || len(allLibIDs) == 0 {
		return 0, err
	}

	ownerLibsCache := make(map[string][]string)
	var cursorCreatedAt, cursorID string
	hasCursor := false
	scanned := 0
	totalRebound := 0

	for scanned < pageFavReassocMaxScan {
		if err := ctx.Err(); err != nil {
			return totalRebound, err
		}
		batch, err := s.queryDetachedPageFavoritesBatch(ctx, cursorCreatedAt, cursorID, hasCursor, pageFavReassocBatchSize)
		if err != nil {
			return totalRebound, err
		}
		if len(batch) == 0 {
			break
		}
		scanned += len(batch)
		last := batch[len(batch)-1]
		cursorCreatedAt = last.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
		cursorID = last.ID
		hasCursor = true

		updates, err := s.matchDetachedPageFavoritesBatch(ctx, batch, allLibIDs, ownerLibsCache)
		if err != nil {
			return totalRebound, err
		}
		if len(updates) > 0 {
			n, err := s.applyPageFavoriteRebinds(ctx, updates)
			if err != nil {
				return totalRebound, err
			}
			totalRebound += n
		}
		if len(batch) < pageFavReassocBatchSize {
			break
		}
	}
	return totalRebound, nil
}

func (s *Store) matchDetachedPageFavoritesBatch(
	ctx context.Context,
	batch []PageFavorite,
	allLibIDs []string,
	ownerLibsCache map[string][]string,
) ([]pageFavoriteRebind, error) {
	var updates []pageFavoriteRebind
	for _, fav := range batch {
		ownerLibs, err := s.resolveOwnerReassocLibraries(ctx, fav.UserID, allLibIDs, ownerLibsCache)
		if err != nil {
			return nil, err
		}
		if len(ownerLibs) == 0 {
			continue
		}
		bookID, seriesID, ok, err := s.findLiveBookForPageFavorite(ctx, fav, ownerLibs)
		if err != nil {
			return nil, err
		}
		if ok {
			updates = append(updates, pageFavoriteRebind{favID: fav.ID, bookID: bookID, seriesID: seriesID})
		}
	}
	return updates, nil
}

func (s *Store) resolveOwnerReassocLibraries(
	ctx context.Context,
	userID string,
	allLibIDs []string,
	cache map[string][]string,
) ([]string, error) {
	if cached, ok := cache[userID]; ok {
		return cached, nil
	}
	if userID == "" || userID == PrimaryAdminUserID {
		cache[userID] = allLibIDs
		return allLibIDs, nil
	}
	user, err := s.UserByID(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		// Fallback for synthetic test user IDs without a users row: use all visible libraries.
		cache[userID] = allLibIDs
		return allLibIDs, nil
	}
	if err != nil {
		return nil, err
	}
	if user.IsAdmin() || user.AllLibraries {
		cache[userID] = allLibIDs
		return allLibIDs, nil
	}
	allowedSet := make(map[string]struct{}, len(user.AllowedLibraryIDs))
	for _, lid := range user.AllowedLibraryIDs {
		allowedSet[lid] = struct{}{}
	}
	filtered := make([]string, 0, len(user.AllowedLibraryIDs))
	for _, lid := range allLibIDs {
		if _, ok := allowedSet[lid]; ok {
			filtered = append(filtered, lid)
		}
	}
	cache[userID] = filtered
	return filtered, nil
}

func (s *Store) queryDetachedPageFavoritesBatch(
	ctx context.Context,
	cursorCreatedAt, cursorID string,
	hasCursor bool,
	limit int,
) ([]PageFavorite, error) {
	var rows *sql.Rows
	var err error
	if hasCursor {
		rows, err = s.db.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE book_id IS NULL
  AND (created_at < ? OR (created_at = ? AND id < ?))
ORDER BY created_at DESC, id DESC
LIMIT ?`, cursorCreatedAt, cursorCreatedAt, cursorID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE book_id IS NULL
ORDER BY created_at DESC, id DESC
LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var detached []PageFavorite
	for rows.Next() {
		item, scanErr := scanPageFavorite(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		detached = append(detached, item)
	}
	return detached, rows.Err()
}

func (s *Store) applyPageFavoriteRebinds(ctx context.Context, updates []pageFavoriteRebind) (int, error) {
	rebound := 0
	err := RetryOnBusyDefault(ctx, func() error {
		rebound = 0
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			for _, u := range updates {
				res, err := tx.ExecContext(ctx,
					`UPDATE user_page_favorites SET book_id=?, series_id=? WHERE id=? AND book_id IS NULL`,
					u.bookID, u.seriesID, u.favID,
				)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					rebound++
				}
			}
			return nil
		})
	})
	return rebound, err
}

func (s *Store) findLiveBookForPageFavorite(
	ctx context.Context,
	fav PageFavorite,
	libIDs []string,
) (bookID, seriesID string, ok bool, err error) {
	// Tier 1: Exact content fingerprint (sha1:<hex>:size:<bytes>) via idx_books_library_size.
	if sha1Hex, fileSize, hasFP := parsePageFavoriteFingerprint(fav.BookContentFingerprint); hasFP {
		if bid, sid, found, err := s.matchFavoriteBookByFingerprint(ctx, sha1Hex, fileSize, fav.PageNumber, libIDs); err != nil || found {
			return bid, sid, found, err
		}
	}

	// Tier 2: Series identity (bgm_subject_id | ext_source_id+ext_entry_id | exact series_title)
	//         + volume identity (book_number_label | normalized original_file_name).
	seriesIDs, err := s.findCandidateSeriesForPageFavorite(ctx, fav, libIDs)
	if err != nil || len(seriesIDs) == 0 {
		return "", "", false, err
	}
	return s.matchFavoriteBookInSeries(ctx, fav, seriesIDs)
}

func parsePageFavoriteFingerprint(fp string) (sha1Hex string, fileSize int64, ok bool) {
	if !strings.HasPrefix(fp, "sha1:") {
		return "", 0, false
	}
	rest := strings.TrimPrefix(fp, "sha1:")
	idx := strings.Index(rest, ":size:")
	if idx <= 0 {
		return "", 0, false
	}
	sha1Hex = strings.TrimSpace(rest[:idx])
	sz, err := strconv.ParseInt(strings.TrimSpace(rest[idx+6:]), 10, 64)
	if err != nil || sha1Hex == "" || sz <= 0 {
		return "", 0, false
	}
	return sha1Hex, sz, true
}

func (s *Store) matchFavoriteBookByFingerprint(
	ctx context.Context,
	sha1Hex string,
	fileSize int64,
	pageNumber int,
	libIDs []string,
) (string, string, bool, error) {
	args := make([]any, 0, len(libIDs)+3)
	for _, lid := range libIDs {
		args = append(args, lid)
	}
	args = append(args, fileSize, sha1Hex, pageNumber)
	var bid, sid string
	err := s.db.QueryRowContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.series_id
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.library_id IN (?...) AND b.size=? AND lower(b.sha1)=?
  AND (coalesce(z.page_count, 0)=0 OR z.page_count>=?)
ORDER BY b.updated_at DESC, b.id ASC
LIMIT 1`, len(libIDs)), args...).Scan(&bid, &sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return bid, sid, true, nil
}

func (s *Store) findCandidateSeriesForPageFavorite(
	ctx context.Context,
	fav PageFavorite,
	libIDs []string,
) ([]string, error) {
	libArgs := make([]any, len(libIDs))
	for i, lid := range libIDs {
		libArgs[i] = lid
	}

	// 2a. Bangumi subject ID via idx_series_metadata_bgm_id.
	if fav.BgmSubjectID > 0 {
		ids, err := queryStringColumnDB(ctx, s.db, ExpandInPlaceholders(`
SELECT s.id FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.bgm_subject_id=? AND sm.bgm_subject_id>0 AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 10`, len(libIDs)),
			append([]any{fav.BgmSubjectID}, libArgs...)...)
		if err != nil || len(ids) > 0 {
			return ids, err
		}
	}

	// 2b. External source + entry ID via existing partial index idx_series_metadata_ext (0 new index builds on large tables).
	if fav.ExtSourceID != "" && fav.ExtEntryID != "" {
		args := make([]any, 0, len(libIDs)+2)
		args = append(args, fav.ExtSourceID, fav.ExtEntryID)
		args = append(args, libArgs...)
		ids, err := queryStringColumnDB(ctx, s.db, ExpandInPlaceholders(`
SELECT s.id FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.ext_source_id=? AND sm.ext_entry_id=? AND sm.ext_source_id<>'' AND s.library_id IN (?...)
ORDER BY s.updated_at DESC, s.id ASC LIMIT 10`, len(libIDs)), args...)
		if err != nil || len(ids) > 0 {
			return ids, err
		}
	}

	// 2c. Exact series name or metadata title (indexed via idx_series_library_name & idx_series_metadata_title).
	if title := strings.TrimSpace(fav.SeriesTitle); title != "" {
		args := make([]any, 0, len(libIDs)*2+2)
		args = append(args, libArgs...)
		args = append(args, title, title)
		args = append(args, libArgs...)
		ids, err := queryStringColumnDB(ctx, s.db, ExpandInPlaceholders(`
SELECT s.id FROM series s
WHERE s.library_id IN (?...) AND s.name=?
UNION
SELECT s.id FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.title=? COLLATE NOCASE AND s.library_id IN (?...)
LIMIT 10`, len(libIDs), len(libIDs)), args...)
		if err != nil || len(ids) > 0 {
			return ids, err
		}
	}
	return nil, nil
}

func queryStringColumnDB(ctx context.Context, db *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) matchFavoriteBookInSeries(
	ctx context.Context,
	fav PageFavorite,
	seriesIDs []string,
) (string, string, bool, error) {
	wantFile := normalizeFavoriteToken(fav.OriginalFileName)
	wantNum := normalizeFavoriteNumber(fav.BookNumberLabel)

	args := make([]any, len(seriesIDs))
	for i, sid := range seriesIDs {
		args[i] = sid
	}
	rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT b.id, b.series_id, b.name, coalesce(bm.number,''), b.effective_number_sort, coalesce(z.page_count,0)
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id=b.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.series_id IN (?...)
ORDER BY b.effective_number_sort ASC, b.id ASC`, len(seriesIDs)), args...)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()

	var fileMatches, numMatches []pageFavoriteReassocCandidate
	for rows.Next() {
		var c pageFavoriteReassocCandidate
		if err := rows.Scan(&c.bookID, &c.seriesID, &c.name, &c.numberLbl, &c.numberSrt, &c.pageCount); err != nil {
			return "", "", false, err
		}
		if c.pageCount > 0 && c.pageCount < fav.PageNumber {
			continue
		}
		if wantFile != "" && normalizeFavoriteToken(c.name) == wantFile {
			fileMatches = append(fileMatches, c)
		}
		if wantNum != "" && candidateMatchesNumber(c, wantNum) {
			numMatches = append(numMatches, c)
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, err
	}
	if len(fileMatches) == 1 {
		return fileMatches[0].bookID, fileMatches[0].seriesID, true, nil
	}
	if len(numMatches) == 1 {
		return numMatches[0].bookID, numMatches[0].seriesID, true, nil
	}
	return "", "", false, nil
}

func normalizeFavoriteToken(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if dot := strings.LastIndexByte(s, '.'); dot > 0 {
		ext := s[dot:]
		switch ext {
		case ".cbz", ".zip", ".cbr", ".rar", ".pdf", ".epub", ".kepub":
			s = s[:dot]
		}
	}
	return strings.TrimSpace(s)
}

func normalizeFavoriteNumber(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strings.ToLower(s)
}

func candidateMatchesNumber(c pageFavoriteReassocCandidate, wantNum string) bool {
	if lbl := normalizeFavoriteNumber(c.numberLbl); lbl != "" && lbl == wantNum {
		return true
	}
	if c.numberSrt > 0 {
		if strconv.FormatFloat(c.numberSrt, 'f', -1, 64) == wantNum {
			return true
		}
	}
	return false
}
