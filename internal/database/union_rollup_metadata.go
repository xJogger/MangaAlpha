package database

// INVARIANT(§4.1)

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"time"
)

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
 l.name, l.provider_type,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 s.books_count, ` + effectiveOneShotSQL + `,
 (SELECT count(*) FROM book_read_progress p INDEXED BY idx_book_read_progress_series
  WHERE p.user_id=? AND p.series_id=s.id AND p.completed=1)
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
JOIN libraries l ON l.id=s.library_id AND l.enabled=1
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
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
			&item.LibraryName, &item.ProviderType, &item.WebDAVAccountName, &item.GDriveAccountName, &item.RemoteAccountName,
			&item.BooksCount, &oneShotInt, &item.BooksReadCount,
		); err != nil {
			return nil, err
		}
		item.ProviderType = normalizeScannedProvider(item.ProviderType)
		if hasScope && !scope.DisplaysLibraryWithProvider(item.LibraryID, item.ProviderType) {
			continue
		}
		item.OneShot = oneShotInt != 0
		item.URL = "/series/" + item.SeriesID
		out = append(out, item)
	}
	return out, rows.Err()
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
