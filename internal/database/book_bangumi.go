package database

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

const BookMatchManualUnmatched = "manual_unmatched"

func ProtectedBookMatch(origin string) bool {
	return origin == "manual" || origin == "agent" || origin == BookMatchManualUnmatched
}

var (
	ErrBookBangumiSeriesUnbound = errors.New("请先为所属系列绑定 Bangumi 条目")
	ErrBookBangumiNSFWConflict  = errors.New("所属系列已锁定为非 NSFW，无法绑定 NSFW 单卷")
)

// SeriesHasNSFWBookTx reports whether any book under seriesID carries bgm_is_nsfw=1.
// Uses idx_books_series_number(series_id, ...) + book_metadata primary key.
func SeriesHasNSFWBookTx(ctx context.Context, tx *sql.Tx, seriesID string) (bool, error) {
	return seriesHasNSFWBookTx(ctx, tx, seriesID)
}

// seriesHasNSFWBookTx reports whether any book under seriesID carries bgm_is_nsfw=1.
// Uses idx_books_series_number(series_id, ...) + book_metadata primary key.
func seriesHasNSFWBookTx(ctx context.Context, tx *sql.Tx, seriesID string) (bool, error) {
	var hasNSFW bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM books b CROSS JOIN book_metadata bm ON bm.book_id=b.id
  WHERE b.series_id=? AND bm.bgm_is_nsfw=1
)`, seriesID).Scan(&hasNSFW)
	return hasNSFW, err
}

// seriesHasProtectedNSFWBookTx reports whether any book under seriesID has an R18
// binding protected from automatic demotion (either book_metadata.match_origin or
// a manual/agent Bangumi book_source_bindings row, aligned with clearAutomaticSeriesBookBangumi).
func seriesHasProtectedNSFWBookTx(ctx context.Context, tx *sql.Tx, seriesID string) (bool, error) {
	var restricted bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM books b CROSS JOIN book_metadata bm ON bm.book_id=b.id
  WHERE b.series_id=? AND bm.bgm_is_nsfw=1
    AND (
      bm.match_origin IN ('manual','agent','manual_unmatched')
      OR (bm.bgm_subject_id>0 AND EXISTS (
        SELECT 1 FROM book_source_bindings sb
        WHERE sb.book_id=bm.book_id
          AND sb.entry_id=CAST(bm.bgm_subject_id AS TEXT)
          AND sb.match_origin IN ('manual','agent')
          AND (sb.source_id='bangumi' OR sb.source_id IN (SELECT id FROM metadata_sources WHERE kind='bangumi_archive'))
      ))
    )
)`, seriesID).Scan(&restricted)
	return restricted, err
}

// enforceParentSeriesNSFWForBookTx enforces the single storage-layer invariant that any
// book with bgm_is_nsfw=1 must belong to a series with is_nsfw=1. When the parent series
// is explicitly locked safe (nsfw_lock=1 AND is_nsfw=0), it fails closed with
// ErrBookBangumiNSFWConflict so R18 volumes are never exposed to non-NSFW users.
func enforceParentSeriesNSFWForBookTx(ctx context.Context, tx *sql.Tx, seriesID, now string) error {
	var nsfw, nsfwLock bool
	err := tx.QueryRowContext(ctx, `
SELECT coalesce(is_nsfw,0), coalesce(nsfw_lock,0)
FROM series_metadata WHERE series_id=?`, seriesID).Scan(&nsfw, &nsfwLock)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,status,cover_source,scrape_status,is_nsfw,updated_at)
VALUES(?,?,?,?,1,?)`, seriesID, "ONGOING", CoverSourceAuto, ScrapeStatusNone, now)
		return err
	}
	if err != nil {
		return err
	}
	if nsfw {
		return nil
	}
	if nsfwLock {
		return ErrBookBangumiNSFWConflict
	}
	_, err = tx.ExecContext(ctx, `UPDATE series_metadata SET is_nsfw=1,updated_at=? WHERE series_id=?`, now, seriesID)
	return err
}

// enforceSeriesNSFWForExistingBooksTx ensures writing is_nsfw=0 to series_metadata cannot
// violate the child-to-parent NSFW invariant when any book in the series has bgm_is_nsfw=1.
func enforceSeriesNSFWForExistingBooksTx(ctx context.Context, tx *sql.Tx, m *SeriesMetadata) error {
	if m == nil || m.IsNSFW {
		return nil
	}
	hasNSFW, err := seriesHasNSFWBookTx(ctx, tx, m.SeriesID)
	if err != nil || !hasNSFW {
		return err
	}
	if m.NSFWLock {
		return ErrBookBangumiNSFWConflict
	}
	m.IsNSFW = true
	return nil
}

// ClearStaleBangumiBookTitle clears the previous Bangumi projection inside the
// transaction that replaces an adult volume binding during archive backfill.
func ClearStaleBangumiBookTitle(ctx context.Context, tx *sql.Tx, bookID string) (bool, error) {
	result, err := tx.ExecContext(ctx, `
UPDATE book_metadata SET title=''
WHERE book_id=? AND bgm_is_nsfw=1 AND title<>'' AND title_lock=0
 AND coalesce(comicinfo_status,'')<>'parsed' AND (coalesce(explicit_empty,0) & ?)=0`, bookID, bookTitleOverride)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

// SetBookBangumiBinding commits an administrator-verified book subject. The
// expected parent must still match after the candidate lookup and rating check.
func (s *Store) SetBookBangumiBinding(ctx context.Context, book Book, expectedParent int64, incoming BookScrapedMetadata) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	var libraryID, providerType, seriesID string
	var parent int64
	var nsfw, nsfwLock bool
	err = tx.QueryRowContext(ctx, `
SELECT b.library_id,l.provider_type,b.series_id,coalesce(m.bgm_subject_id,0),coalesce(m.is_nsfw,0),coalesce(m.nsfw_lock,0)
FROM books b JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata m ON m.series_id=b.series_id
WHERE b.id=? AND l.enabled=1 AND NOT EXISTS (SELECT 1 FROM union_layers WHERE member_library_id=l.id)`, book.ID).
		Scan(&libraryID, &providerType, &seriesID, &parent, &nsfw, &nsfwLock)
	if err != nil {
		return err
	}
	if scope, ok := UserScopeFromContext(ctx); ok && (!scope.AllowsLibraryWithProvider(libraryID, providerType) || (nsfw && !scope.EffectiveShowNSFW())) {
		return sql.ErrNoRows
	}
	bind := incoming.BgmSubjectID > 0
	if bind && parent <= 0 {
		return ErrBookBangumiSeriesUnbound
	}
	if seriesID != book.SeriesID || (bind && parent != expectedParent) {
		return ErrMetadataChanged
	}
	if bind && incoming.BgmIsNSFW {
		if err := enforceParentSeriesNSFWForBookTx(ctx, tx, seriesID, nowText()); err != nil {
			return err
		}
	}

	m, err := scanBookMetadata(tx.QueryRowContext(ctx, `SELECT `+bookMetadataColumns+` FROM book_metadata WHERE book_id=?`, book.ID))
	if errors.Is(err, sql.ErrNoRows) {
		m.BookID = book.ID
	} else if err != nil {
		return err
	}
	// Remove source-owned adult text when replacing the subject or clearing its rating.
	if m.BgmIsNSFW && (m.BgmSubjectID != incoming.BgmSubjectID || !incoming.BgmIsNSFW) {
		resetUnlocked(&m.Title, m.protectsTitleOverride())
	}
	if !bind && m.BgmIsNSFW {
		resetUnlocked(&m.Summary, m.SummaryLock)
		resetUnlocked(&m.ReleaseDate, m.ReleaseDateLock)
		resetUnlocked(&m.ISBN, m.ISBNLock)
	}
	// Clear the previous source projection before setting the new selection.
	// External and custom cover projections are independent of this choice.
	m.BgmSubjectID, m.BgmCoverURL, m.BgmCoverPath, m.BgmIsNSFW = 0, "", "", false
	m.MatchOrigin = BookMatchManualUnmatched
	if bind {
		// The selected volume supplies these details. Keep the existing title.
		resetUnlocked(&m.Summary, m.SummaryLock)
		resetUnlocked(&m.ReleaseDate, m.ReleaseDateLock)
		resetUnlocked(&m.ISBN, m.ISBNLock)
		incoming.Title = ""
		applyBookScrapedFields(&m, incoming, false)
	}

	for _, query := range []string{
		`DELETE FROM book_source_bindings WHERE book_id=? AND (` + bangumiBindingSource + ` OR source_id IN (
SELECT source_id FROM book_cover_candidates WHERE book_id=book_source_bindings.book_id AND cover_kind='bangumi'))`,
		`DELETE FROM book_cover_candidates WHERE book_id=? AND (` + bangumiBindingSource + ` OR cover_kind='bangumi')`,
	} {
		if _, err := tx.ExecContext(ctx, query, book.ID); err != nil {
			return err
		}
	}
	if bind {
		sourceID, rank, err := bookBangumiSourceRank(ctx, tx, libraryID)
		if err != nil {
			return err
		}
		parentID, entryID := strconv.FormatInt(parent, 10), strconv.FormatInt(incoming.BgmSubjectID, 10)
		if err := upsertBookSourceBindingsTx(ctx, tx, []BookSourceBinding{{
			BookID: book.ID, SourceID: sourceID, SeriesEntryID: parentID, EntryID: entryID,
			MatchOrigin: incoming.MatchOrigin, Confidence: 1,
		}}); err != nil {
			return err
		}
		if incoming.BgmCoverURL != "" {
			if err := upsertBookCoverCandidatesTx(ctx, tx, []BookCoverCandidate{{
				BookID: book.ID, SourceID: sourceID, SeriesEntryID: parentID, EntryID: entryID,
				CoverKind: CoverKindBangumi, CoverRef: incoming.BgmCoverURL, RankOrder: rank,
				IsNSFW: incoming.BgmIsNSFW, NSFWKnown: true,
			}}); err != nil {
				return err
			}
		}
	}
	stmt, err := tx.PrepareContext(ctx, upsertBookMetadataSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	if err := execBookMetadataUpsert(ctx, stmt, m, nowText()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`); err != nil {
		return err
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	s.NotifyBookSearchDirty()
	return nil
}

func bookBangumiSourceRank(ctx context.Context, tx *sql.Tx, libraryID string) (string, int, error) {
	var sourceID string
	var rank int
	err := tx.QueryRowContext(ctx, `
WITH chain AS (
 SELECT ls.source_id,ls.enabled,ms.kind,ms.enabled AS source_enabled,ms.ready,
 row_number() OVER (ORDER BY ls.priority)-1 AS rank_order
 FROM library_metadata_sources ls LEFT JOIN metadata_sources ms ON ms.id=ls.source_id WHERE ls.library_id=?
)
SELECT source_id,rank_order FROM chain
WHERE enabled=1 AND source_enabled=1 AND (source_id='bangumi' OR (kind='bangumi_archive' AND ready=1))
ORDER BY rank_order LIMIT 1`, libraryID).Scan(&sourceID, &rank)
	if errors.Is(err, sql.ErrNoRows) {
		sourceID = "bangumi"
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM library_metadata_sources WHERE library_id=?`, libraryID).Scan(&rank)
	}
	return sourceID, rank, err
}
