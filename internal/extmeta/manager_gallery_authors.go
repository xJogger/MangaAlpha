package extmeta

// INVARIANT(§5.14)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// GalleryAuthorRefreshOptions controls in-place author/group Japanese translation
// refresh for gallery_v1 external sources.
type GalleryAuthorRefreshOptions struct {
	SourceID string
	DryRun   bool
}

// GalleryAuthorRefreshResult reports scanned/updated counts and guard skip metrics
// for RefreshGalleryAuthors.
type GalleryAuthorRefreshResult struct {
	Scanned               int  `json:"scanned"`
	Updated               int  `json:"updated"`
	SkippedBangumi        int  `json:"skippedBangumi"`
	SkippedHigherMatch    int  `json:"skippedHigherMatch"`
	SkippedLockedOrManual int  `json:"skippedLockedOrManual"`
	DryRun                bool `json:"dryRun"`
}

type galleryAuthorRow struct {
	SeriesID     string
	EntryID      string
	BgmSubjectID int64
	AuthorsJSON  string
	AuthorsLock  bool
	MatchOrigin  string
	UpdatedAt    string
	Exists       bool
	HigherMatch  bool
}

type galleryAuthorEntry struct {
	titleJpn string
	rawTags  []string
}

type galleryAuthorUpdate struct {
	Before      galleryAuthorRow
	Authors     []database.Author
	AuthorsJSON string
}

// RefreshGalleryAuthors recalculates gallery_v1 creator display names in place
// using the source's tag dictionary and title_jpn fallback while strictly
// skipping Bangumi-matched, higher-priority-matched, author-locked, and manual series.
func (m *Manager) RefreshGalleryAuthors(ctx context.Context, opts GalleryAuthorRefreshOptions) (GalleryAuthorRefreshResult, error) {
	if err := checkAdmin(ctx); err != nil {
		return GalleryAuthorRefreshResult{}, err
	}
	if opts.SourceID != "" {
		return m.refreshGalleryAuthorsSource(ctx, opts.SourceID, opts.DryRun)
	}
	sources, err := m.store.ListMetadataSources(ctx, KindOfflineSQLite)
	if err != nil {
		return GalleryAuthorRefreshResult{}, err
	}
	total := GalleryAuthorRefreshResult{DryRun: opts.DryRun}
	var refreshErr error
	for _, src := range sources {
		if src.SchemaType != SchemaGalleryV1 || !src.Ready {
			continue
		}
		res, err := m.refreshGalleryAuthorsSource(ctx, src.ID, opts.DryRun)
		total.Scanned += res.Scanned
		total.Updated += res.Updated
		total.SkippedBangumi += res.SkippedBangumi
		total.SkippedHigherMatch += res.SkippedHigherMatch
		total.SkippedLockedOrManual += res.SkippedLockedOrManual
		if err != nil && !errors.Is(err, ErrUnavailable) {
			refreshErr = errors.Join(refreshErr, err)
		}
	}
	return total, refreshErr
}

func (m *Manager) refreshGalleryAuthorsSource(ctx context.Context, id string, dryRun bool) (GalleryAuthorRefreshResult, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return GalleryAuthorRefreshResult{}, ErrUnavailable
	}
	if m.activeAuthorRefresh[id] {
		m.mu.Unlock()
		return GalleryAuthorRefreshResult{}, ErrBusy
	}
	m.activeAuthorRefresh[id] = true
	m.wg.Add(1)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.activeAuthorRefresh, id)
		m.mu.Unlock()
		m.wg.Done()
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()

	higherDefaultJSON, err := m.higherDefaultChainSourcesJSON(ctx, id)
	if err != nil {
		return GalleryAuthorRefreshResult{}, err
	}

	result := GalleryAuthorRefreshResult{DryRun: dryRun}
	after := ""
	var original *SidecarStore
	conflicts := 0

	for {
		var (
			next       string
			batchStats GalleryAuthorRefreshResult
			updates    []galleryAuthorUpdate
		)
		// Read phase: hold rlockSidecar only while reading the snapshot and upstream gallery DB.
		// Release m.mu.RUnlock() before any SQLite write transaction or FTS drain.
		err = func() error {
			sidecar, rErr := m.rlockSidecar(ctx, id)
			if rErr != nil {
				return rErr
			}
			defer m.mu.RUnlock()

			src, sErr := m.store.GetMetadataSource(ctx, id)
			if sErr != nil {
				return sErr
			}
			if sidecar == nil || !src.Ready {
				return ErrUnavailable
			}
			if sidecar.Schema() != SchemaGalleryV1 {
				return ErrInvalidConfig
			}
			if original == nil {
				original = sidecar
			} else if original != sidecar {
				return ErrBusy
			}

			var dict *TagDictionary
			if src.TagDictSourceID != "" {
				if dictSrc, dErr := m.store.GetMetadataSource(ctx, src.TagDictSourceID); dErr == nil && dictSrc.Enabled && dictSrc.Ready {
					dict = m.dictionaries[src.TagDictSourceID]
				}
			}

			rows, qErr := m.listGalleryAuthorRows(ctx, id, after, higherDefaultJSON)
			if qErr != nil || len(rows) == 0 {
				return qErr
			}
			next = rows[len(rows)-1].SeriesID

			eligible := make([]galleryAuthorRow, 0, len(rows))
			for _, row := range rows {
				batchStats.Scanned++
				if row.BgmSubjectID > 0 {
					batchStats.SkippedBangumi++
					continue
				}
				if row.HigherMatch {
					batchStats.SkippedHigherMatch++
					continue
				}
				if row.AuthorsLock || row.MatchOrigin == "manual" || row.MatchOrigin == "agent" {
					batchStats.SkippedLockedOrManual++
					continue
				}
				eligible = append(eligible, row)
			}
			if len(eligible) == 0 {
				return nil
			}

			entries, uErr := sidecar.galleryAuthorEntries(ctx, eligible)
			if uErr != nil {
				return uErr
			}
			for _, row := range eligible {
				entry, ok := entries[row.EntryID]
				if !ok {
					continue
				}
				resolved, _ := ResolveGalleryAuthors(entry.rawTags, entry.titleJpn, dict)
				if len(resolved) == 0 {
					continue
				}
				desired := make([]database.Author, 0, len(resolved))
				for _, name := range resolved {
					if trimmed := strings.TrimSpace(name); trimmed != "" {
						desired = append(desired, database.Author{Name: trimmed, Role: "writer"})
					}
				}
				if len(desired) == 0 {
					continue
				}
				var existing []database.Author
				if row.AuthorsJSON != "" {
					_ = json.Unmarshal([]byte(row.AuthorsJSON), &existing)
				}
				if slices.Equal(existing, desired) {
					continue
				}
				encoded, mErr := json.Marshal(desired)
				if mErr != nil {
					return mErr
				}
				updates = append(updates, galleryAuthorUpdate{
					Before:      row,
					Authors:     desired,
					AuthorsJSON: string(encoded),
				})
			}
			return nil
		}()
		if err != nil {
			return result, err
		}
		if next == "" {
			break
		}

		// Write phase: run SQLite transaction strictly outside m.mu.
		if dryRun {
			batchStats.Updated = len(updates)
		} else if len(updates) > 0 {
			applied, wErr := m.applyGalleryAuthorUpdates(ctx, updates)
			if errors.Is(wErr, database.ErrMetadataChanged) && conflicts < 3 {
				conflicts++
				continue
			}
			if wErr != nil {
				return result, wErr
			}
			batchStats.Updated = applied
		}

		conflicts = 0
		result.Scanned += batchStats.Scanned
		result.Updated += batchStats.Updated
		result.SkippedBangumi += batchStats.SkippedBangumi
		result.SkippedHigherMatch += batchStats.SkippedHigherMatch
		result.SkippedLockedOrManual += batchStats.SkippedLockedOrManual
		after = next
	}

	// Drain search_fts_dirty outside m.mu and outside WithTx so series_authors updates
	// become searchable immediately without risking lock-order inversion.
	if !dryRun && result.Updated > 0 {
		if ctx.Err() == nil {
			if drainErr := m.store.DrainSearchFTSDirty(ctx); drainErr != nil && ctx.Err() == nil {
				if m.logger != nil {
					m.logger.Warn("drain search FTS after gallery author refresh failed", "sourceId", id, "error", drainErr)
				}
				m.store.NotifyBookSearchDirty()
			}
		} else {
			m.store.NotifyBookSearchDirty()
		}
	}

	return result, nil
}

func (m *Manager) higherDefaultChainSourcesJSON(ctx context.Context, sourceID string) (string, error) {
	chain, err := m.store.GetDefaultMetadataChain(ctx)
	if err != nil {
		return "", err
	}
	var higher []string
	for _, cid := range chain {
		if cid == sourceID {
			break
		}
		if cid == "" || cid == TargetSourceBangumi {
			continue
		}
		higher = append(higher, cid)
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

const galleryAuthorRowsQuery = `
WITH bound AS (
  SELECT b.series_id, b.entry_id FROM series_source_bindings b
  CROSS JOIN series s ON s.id = b.series_id
  JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
  WHERE b.source_id = ?1 AND b.series_id > ?2 AND b.entry_id <> ''
  ORDER BY b.series_id LIMIT ?3
), legacy AS (
  SELECT sm.series_id, sm.ext_entry_id AS entry_id FROM series_metadata sm
  CROSS JOIN series s ON s.id = sm.series_id
  JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
  WHERE sm.ext_source_id = ?1 AND sm.ext_source_id <> '' AND sm.ext_entry_id <> '' AND sm.series_id > ?2
    AND NOT EXISTS (
      SELECT 1 FROM series_source_bindings b
      WHERE b.series_id = sm.series_id AND b.source_id = ?1 AND b.entry_id <> ''
    )
  ORDER BY sm.series_id LIMIT ?3
), picked AS (
  SELECT * FROM bound UNION ALL SELECT * FROM legacy ORDER BY series_id LIMIT ?3
)
SELECT s.id, p.entry_id,
       COALESCE(sm.bgm_subject_id, 0),
       COALESCE(sm.authors_json, '[]'),
       COALESCE(sm.authors_lock, 0),
       COALESCE(sm.match_origin, ''),
       COALESCE(sm.updated_at, ''),
       sm.series_id IS NOT NULL,
       (COALESCE(sm.bgm_subject_id, 0) > 0 AND NOT EXISTS (
         SELECT 1 FROM library_metadata_sources WHERE library_id = s.library_id
       )) OR (
         NOT EXISTS (SELECT 1 FROM library_metadata_sources WHERE library_id = s.library_id)
         AND EXISTS (
           SELECT 1 FROM json_each(?4) hd
           WHERE (sm.ext_source_id = hd.value AND sm.ext_entry_id <> '')
              OR EXISTS (
                SELECT 1 FROM series_source_bindings hb
                WHERE hb.series_id = s.id AND hb.source_id = hd.value AND hb.entry_id <> ''
              )
         )
       ) OR EXISTS (
         SELECT 1 FROM library_metadata_sources high
         LEFT JOIN metadata_sources hsrc ON hsrc.id = high.source_id
         WHERE high.library_id = s.library_id AND high.enabled = 1 AND high.source_id <> ?1
           AND high.priority < COALESCE((
             SELECT priority FROM library_metadata_sources
             WHERE library_id = s.library_id AND source_id = ?1
           ), 2147483647)
           AND ((COALESCE(sm.bgm_subject_id, 0) > 0 AND (high.source_id = 'bangumi' OR hsrc.kind = 'bangumi_archive'))
                OR (sm.ext_source_id = high.source_id AND sm.ext_entry_id <> '')
                OR EXISTS (
                  SELECT 1 FROM series_source_bindings
                  WHERE series_id = s.id AND source_id = high.source_id AND entry_id <> ''
                ))
       )
FROM picked p CROSS JOIN series s ON s.id = p.series_id
JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
LEFT JOIN series_metadata sm ON sm.series_id = s.id
ORDER BY s.id`

func (m *Manager) listGalleryAuthorRows(ctx context.Context, sourceID, after, higherDefaultJSON string) ([]galleryAuthorRow, error) {
	rows, err := m.store.DB().QueryContext(ctx, galleryAuthorRowsQuery, sourceID, after, database.GalleryTitleBatchSize/2, higherDefaultJSON)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []galleryAuthorRow
	for rows.Next() {
		var (
			row         galleryAuthorRow
			authorsLock int
			existsInt   int
			higherInt   int
		)
		if err := rows.Scan(
			&row.SeriesID, &row.EntryID,
			&row.BgmSubjectID, &row.AuthorsJSON, &authorsLock, &row.MatchOrigin,
			&row.UpdatedAt, &existsInt, &higherInt,
		); err != nil {
			return nil, err
		}
		row.AuthorsLock = authorsLock != 0
		row.Exists = existsInt != 0
		row.HigherMatch = higherInt != 0
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *SidecarStore) galleryAuthorEntries(ctx context.Context, rows []galleryAuthorRow) (map[string]galleryAuthorEntry, error) {
	ids := make([]int64, 0, len(rows))
	seen := make(map[int64]struct{}, len(rows))
	for _, row := range rows {
		id, err := strconv.ParseInt(row.EntryID, 10, 64)
		if err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return map[string]galleryAuthorEntry{}, nil
	}
	batch, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}

	entries := make(map[string]galleryAuthorEntry, len(ids))
	gRows, err := s.upstreamDB.QueryContext(ctx, `
SELECT gid, COALESCE(title_jpn, '')
FROM gallery
WHERE gid IN (SELECT value FROM json_each(?))`, string(batch))
	if err != nil {
		return nil, err
	}
	defer gRows.Close()
	for gRows.Next() {
		var gid int64
		var titleJpn string
		if err := gRows.Scan(&gid, &titleJpn); err != nil {
			return nil, err
		}
		entries[strconv.FormatInt(gid, 10)] = galleryAuthorEntry{titleJpn: strings.TrimSpace(titleJpn)}
	}
	if err := gRows.Err(); err != nil {
		return nil, err
	}
	_ = gRows.Close()

	hasTagTables := s.hasGalleryTagTables
	if !hasTagTables {
		if tables, tErr := listSQLiteTables(ctx, s.upstreamDB); tErr == nil {
			hasTagTables = tables["gid_tid"] && tables["tag"]
		}
	}
	if !hasTagTables {
		return entries, nil
	}

	tRows, err := s.upstreamDB.QueryContext(ctx, `
SELECT gt.gid, t.name
FROM gid_tid gt
JOIN tag t ON t.id = gt.tid
WHERE gt.gid IN (SELECT value FROM json_each(?))
  AND (lower(trim(t.name)) LIKE 'artist:%' OR lower(trim(t.name)) LIKE 'group:%')
ORDER BY gt.gid ASC, gt.tid ASC`, string(batch))
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var gid int64
		var tagName sql.NullString
		if err := tRows.Scan(&gid, &tagName); err != nil {
			return nil, err
		}
		key := strconv.FormatInt(gid, 10)
		entry, ok := entries[key]
		if !ok {
			continue
		}
		if trimmed := strings.TrimSpace(tagName.String); trimmed != "" {
			entry.rawTags = append(entry.rawTags, trimmed)
			entries[key] = entry
		}
	}
	return entries, tRows.Err()
}

// applyGalleryAuthorUpdates atomically updates series_metadata.authors_json and
// series_authors in the same WithTx transaction while re-enforcing all three
// SQL isolation gates (bgm_subject_id=0, authors_lock=0, match_origin NOT IN ('manual','agent')).
func (m *Manager) applyGalleryAuthorUpdates(ctx context.Context, updates []galleryAuthorUpdate) (int, error) {
	if len(updates) == 0 {
		return 0, nil
	}
	var applied int
	err := database.RetryOnBusyDefault(ctx, func() error {
		applied = 0
		return m.store.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
				return err
			}

			updMeta, err := tx.PrepareContext(ctx, `
UPDATE series_metadata
SET authors_json = ?, updated_at = ?
WHERE series_id = ?
  AND updated_at = ?
  AND authors_json = ?
  AND COALESCE(bgm_subject_id, 0) = 0
  AND COALESCE(authors_lock, 0) = 0
  AND COALESCE(match_origin, '') NOT IN ('manual', 'agent')
  AND EXISTS (
    SELECT 1 FROM series s
    JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
    WHERE s.id = series_metadata.series_id
  )`)
			if err != nil {
				return err
			}
			defer updMeta.Close()

			insMeta, err := tx.PrepareContext(ctx, `
INSERT INTO series_metadata(series_id, authors_json, updated_at)
SELECT s.id, ?, ?
FROM series s
JOIN libraries l ON l.id = s.library_id AND l.enabled = 1
WHERE s.id = ?
ON CONFLICT(series_id) DO NOTHING`)
			if err != nil {
				return err
			}
			defer insMeta.Close()

			delAuthors, err := tx.PrepareContext(ctx, `DELETE FROM series_authors WHERE series_id = ?`)
			if err != nil {
				return err
			}
			defer delAuthors.Close()

			insAuthors, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO series_authors(series_id, name, role) VALUES(?, ?, ?)`)
			if err != nil {
				return err
			}
			defer insAuthors.Close()

			now := time.Now().UTC().Format(time.RFC3339Nano)
			count := 0
			for _, item := range updates {
				before := item.Before
				var res sql.Result
				if !before.Exists {
					res, err = insMeta.ExecContext(ctx, item.AuthorsJSON, now, before.SeriesID)
				} else {
					res, err = updMeta.ExecContext(ctx,
						item.AuthorsJSON, now,
						before.SeriesID, before.UpdatedAt, before.AuthorsJSON,
					)
				}
				if err != nil {
					return err
				}
				n, rErr := res.RowsAffected()
				if rErr != nil {
					return rErr
				}
				if n == 0 {
					return database.ErrMetadataChanged
				}
				if _, err := delAuthors.ExecContext(ctx, before.SeriesID); err != nil {
					return err
				}
				for _, author := range item.Authors {
					if _, err := insAuthors.ExecContext(ctx, before.SeriesID, author.Name, author.Role); err != nil {
						return err
					}
				}
				count++
			}

			if count > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1 WHERE id=1`); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`); err != nil {
					return err
				}
			}
			applied = count
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	return applied, nil
}
