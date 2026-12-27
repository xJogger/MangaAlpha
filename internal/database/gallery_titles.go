package database

import (
	"context"
	"encoding/json"
)

const GalleryTitleBatchSize = 500

type GalleryTitleRow struct {
	SeriesID, EntryID, Name, Title, TitleSort, Aliases, UpdatedAt string
	TitleLocked, SortLocked, AliasesLocked, HigherMatch           bool
	Exists                                                        bool
	TitleSourceProjection                                         string
}

type GalleryTitleUpdate struct {
	Before                    GalleryTitleRow
	Member                    *GalleryTitleRow
	Title, TitleSort, Aliases string
	TitleSourceProjection     string
}

// Check the configured priority against both current bindings and legacy projections.
// A higher match can own the title even when the legacy external pointer names this gallery.
// ?1 is the gallery sourceID; ?2 is the JSON array of source IDs ranked ahead of ?1 in
// settings.metadata_default_chain (or ["bangumi"] when unset) for libraries without custom chains.
const galleryTitleSnapshot = `
SELECT s.id,p.entry_id,s.name,COALESCE(sm.title,''),COALESCE(sm.title_sort,''),
       COALESCE(sm.alternate_titles_json,'[]'),COALESCE(sm.updated_at,''),sm.series_id IS NOT NULL,
       COALESCE(sm.title_source_projection,''),
       COALESCE(sm.title_lock,0),COALESCE(sm.title_sort_lock,0),COALESCE(sm.alternate_titles_lock,0),
       (NOT EXISTS (
         SELECT 1 FROM library_metadata_sources WHERE library_id=s.library_id
       ) AND EXISTS (
         SELECT 1 FROM json_each(?2) dh
         LEFT JOIN metadata_sources dsrc ON dsrc.id=dh.value
         WHERE COALESCE(dsrc.enabled,1)=1
           AND ((COALESCE(sm.bgm_subject_id,0)>0 AND (dh.value='bangumi' OR dsrc.kind='bangumi_archive'))
                OR (sm.ext_source_id=dh.value AND sm.ext_entry_id<>'')
                OR EXISTS (SELECT 1 FROM series_source_bindings
                           WHERE series_id=s.id AND source_id=dh.value AND entry_id<>''))
       )) OR EXISTS (
         SELECT 1 FROM library_metadata_sources high
         LEFT JOIN metadata_sources hsrc ON hsrc.id=high.source_id
         WHERE high.library_id=s.library_id AND high.enabled=1 AND high.source_id<>?1
           AND high.priority < COALESCE((
             SELECT priority FROM library_metadata_sources
             WHERE library_id=s.library_id AND source_id=?1
           ),2147483647)
           AND ((COALESCE(sm.bgm_subject_id,0)>0 AND (high.source_id='bangumi' OR hsrc.kind='bangumi_archive'))
                OR (sm.ext_source_id=high.source_id AND sm.ext_entry_id<>'')
                OR EXISTS (SELECT 1 FROM series_source_bindings
                           WHERE series_id=s.id AND source_id=high.source_id AND entry_id<>''))
       )
FROM picked p CROSS JOIN series s ON s.id=p.series_id
JOIN libraries l ON l.id=s.library_id AND l.enabled=1
LEFT JOIN series_metadata sm ON sm.series_id=s.id
ORDER BY s.id`

func (s *Store) defaultHigherSourcesJSON(ctx context.Context, sourceID string) (string, error) {
	chain, err := s.GetDefaultMetadataChain(ctx)
	if err != nil {
		return "", err
	}
	var higher []string
	if len(chain) == 0 {
		if sourceID != builtinBangumiSourceID {
			higher = []string{builtinBangumiSourceID}
		}
	} else {
		for _, id := range chain {
			if id == sourceID {
				break
			}
			higher = append(higher, id)
		}
	}
	if len(higher) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(higher)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ListGalleryTitleRows prefers a current binding over the legacy pointer.
func (s *Store) ListGalleryTitleRows(ctx context.Context, sourceID, after string) ([]GalleryTitleRow, error) {
	defaultHigher, err := s.defaultHigherSourcesJSON(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.listGalleryTitleRows(ctx, `
WITH bound AS (
  SELECT b.series_id,b.entry_id FROM series_source_bindings b
  CROSS JOIN series s ON s.id=b.series_id
  JOIN libraries l ON l.id=s.library_id AND l.enabled=1
  WHERE b.source_id=?1 AND b.series_id>?3 AND b.entry_id<>''
  ORDER BY b.series_id LIMIT ?4
), legacy AS (
  SELECT sm.series_id,sm.ext_entry_id AS entry_id FROM series_metadata sm
  CROSS JOIN series s ON s.id=sm.series_id
  JOIN libraries l ON l.id=s.library_id AND l.enabled=1
  WHERE sm.ext_source_id=?1 AND sm.ext_source_id<>'' AND sm.ext_entry_id<>'' AND sm.series_id>?3
    AND NOT EXISTS (SELECT 1 FROM series_source_bindings b
                    WHERE b.series_id=sm.series_id AND b.source_id=?1 AND b.entry_id<>'')
  ORDER BY sm.series_id LIMIT ?4
), picked AS (
  SELECT * FROM bound UNION ALL SELECT * FROM legacy ORDER BY series_id LIMIT ?4
)`+galleryTitleSnapshot, sourceID, defaultHigher, after, GalleryTitleBatchSize/2)
}

// ListInheritedGalleryTitleRows locates union projections that still carry a
// member's title. The title variants allow a re-enabled union to catch up with
// an enabled member whose title was already refreshed.
func (s *Store) ListInheritedGalleryTitleRows(ctx context.Context, sourceID string, memberTitles map[string][]string) ([]GalleryTitleRow, error) {
	defaultHigher, err := s.defaultHigherSourcesJSON(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(memberTitles)
	if err != nil {
		return nil, err
	}
	return s.listGalleryTitleRows(ctx, `
WITH candidates AS (
  SELECT uss.union_series_id AS series_id, uss.source_series_id AS entry_id,
         ROW_NUMBER() OVER (PARTITION BY uss.union_series_id ORDER BY uss.priority) AS rank
  FROM json_each(?3) member
  CROSS JOIN union_series_sources uss ON uss.source_series_id=member.key
  JOIN series us ON us.id=uss.union_series_id
  JOIN libraries ul ON ul.id=us.library_id AND ul.enabled=1
  JOIN series_metadata um ON um.series_id=uss.union_series_id
  JOIN series_metadata pm ON pm.series_id=uss.source_series_id
  WHERE (um.title='' OR um.title IN (SELECT value FROM json_each(member.value)))
    AND (um.ext_source_id='' OR um.ext_source_id=?1 AND um.ext_entry_id='')
    AND COALESCE(um.bgm_subject_id,0)=COALESCE(pm.bgm_subject_id,0)
    AND NOT EXISTS (SELECT 1 FROM series_source_bindings b
                    WHERE b.series_id=uss.union_series_id AND b.source_id=?1 AND b.entry_id<>'')
    AND NOT EXISTS (
      SELECT 1 FROM union_series_sources earlier
      JOIN series_metadata em ON em.series_id=earlier.source_series_id
      WHERE earlier.union_series_id=uss.union_series_id AND earlier.priority<uss.priority
        AND em.title=um.title
    )
), picked AS (
  SELECT series_id,entry_id FROM candidates WHERE rank=1
)`+galleryTitleSnapshot, sourceID, defaultHigher, string(payload))
}

func (s *Store) listGalleryTitleRows(ctx context.Context, query string, args ...any) ([]GalleryTitleRow, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []GalleryTitleRow
	for rows.Next() {
		var row GalleryTitleRow
		if err := rows.Scan(&row.SeriesID, &row.EntryID, &row.Name, &row.Title, &row.TitleSort,
			&row.Aliases, &row.UpdatedAt, &row.Exists, &row.TitleSourceProjection, &row.TitleLocked, &row.SortLocked, &row.AliasesLocked, &row.HigherMatch); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) ApplyGalleryTitleUpdates(ctx context.Context, updates []GalleryTitleUpdate) (int, error) {
	var total int
	for start := 0; start < len(updates); start += GalleryTitleBatchSize {
		batch := updates[start:min(start+GalleryTitleBatchSize, len(updates))]
		err := RetryOnBusyDefault(ctx, func() error {
			mtx, err := s.beginTx(ctx)
			if err != nil {
				return err
			}
			defer mtx.Rollback()
			tx := mtx.tx
			update, err := tx.PrepareContext(ctx, `
UPDATE series_metadata SET title=?,title_sort=?,alternate_titles_json=?,title_source_projection=?,updated_at=?
WHERE series_id=? AND updated_at=? AND title=? AND title_sort=? AND alternate_titles_json=?
  AND title_lock=? AND title_sort_lock=? AND alternate_titles_lock=? AND title_source_projection=?
  AND EXISTS (
    SELECT 1 FROM series s JOIN libraries l ON l.id=s.library_id AND l.enabled=1
    WHERE s.id=series_metadata.series_id
  )
  AND (?='' OR EXISTS (
    SELECT 1 FROM union_series_sources u
    JOIN series_metadata member ON member.series_id=u.source_series_id
    JOIN series ms ON ms.id=u.source_series_id
    JOIN libraries ml ON ml.id=ms.library_id AND ml.enabled=1
    WHERE u.union_series_id=series_metadata.series_id AND u.source_series_id=?
      AND member.updated_at=? AND member.title=? AND member.title_lock=0
  ))`)
			if err != nil {
				return err
			}
			defer update.Close()
			count, now := 0, nowText()
			for _, item := range batch {
				before := item.Before
				if !before.Exists {
					res, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,title_sort,alternate_titles_json,title_source_projection,updated_at)
SELECT s.id,?,?,?,?,? FROM series s JOIN libraries l ON l.id=s.library_id AND l.enabled=1
WHERE s.id=? ON CONFLICT(series_id) DO NOTHING`,
						item.Title, item.TitleSort, item.Aliases, item.TitleSourceProjection, now, before.SeriesID)
					if err != nil {
						return err
					}
					n, _ := res.RowsAffected()
					count += int(n)
					continue
				}
				var memberID, memberUpdatedAt, memberTitle string
				if item.Member != nil {
					memberID, memberUpdatedAt, memberTitle = item.Member.SeriesID, item.Member.UpdatedAt, item.Member.Title
				}
				res, err := update.ExecContext(ctx,
					item.Title, item.TitleSort, item.Aliases, item.TitleSourceProjection, now, before.SeriesID, before.UpdatedAt,
					before.Title, before.TitleSort, before.Aliases, before.TitleLocked, before.SortLocked, before.AliasesLocked,
					before.TitleSourceProjection, memberID, memberID, memberUpdatedAt, memberTitle)
				if err != nil {
					return err
				}
				n, _ := res.RowsAffected()
				count += int(n)
			}
			if err := mtx.Commit(); err != nil {
				return err
			}
			total += count
			return nil
		})
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
