package database

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

const statsRollupSchema = `
CREATE TABLE IF NOT EXISTS global_stats_rollup (
  id INTEGER PRIMARY KEY CHECK(id=1),
  initialized INTEGER NOT NULL DEFAULT 0,
  zip_index_count INTEGER NOT NULL DEFAULT 0,
  thumb_count INTEGER NOT NULL DEFAULT 0,
  thumb_bytes INTEGER NOT NULL DEFAULT 0,
  dl_bytes INTEGER NOT NULL DEFAULT 0,
  dl_duration_ns INTEGER NOT NULL DEFAULT 0,
  dl_samples INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO global_stats_rollup(id, initialized) VALUES(1, 0);

CREATE TABLE IF NOT EXISTS cache_stats_rollup (
  cache_type TEXT PRIMARY KEY,
  file_count INTEGER NOT NULL DEFAULT 0,
  total_bytes INTEGER NOT NULL DEFAULT 0
);
`

// AdminCacheDBRollup holds the O(1) SQLite-side cache and index counts returned
// by a single read-only query against global_stats_rollup and cache_stats_rollup.
type AdminCacheDBRollup struct {
	ArchiveIndexes int64
	ThumbFiles     int64
	ThumbBytes     int64
	RangeFiles     int64
	RangeBytes     int64
	PageFiles      int64
	PageBytes      int64
}

type rollupTriggerDef struct {
	name string
	sql  string
}

// statsRollupTriggers intentionally omit any WHEN bulk_mode=0 clause so every
// physical mutation (including bulk_mode=1 scans, union syncs, scoped refreshes,
// and perfbench bulk loads) keeps global_stats_rollup and cache_stats_rollup exact.
var statsRollupTriggers = []rollupTriggerDef{
	{
		name: "fk115_rollup_zip_indexes_insert",
		sql:  `CREATE TRIGGER fk115_rollup_zip_indexes_insert AFTER INSERT ON zip_indexes BEGIN UPDATE global_stats_rollup SET zip_index_count=zip_index_count+1 WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_zip_indexes_delete",
		sql:  `CREATE TRIGGER fk115_rollup_zip_indexes_delete AFTER DELETE ON zip_indexes BEGIN UPDATE global_stats_rollup SET zip_index_count=max(0,zip_index_count-1) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_thumbs_insert",
		sql:  `CREATE TRIGGER fk115_rollup_thumbs_insert AFTER INSERT ON series_thumbnails BEGIN UPDATE global_stats_rollup SET thumb_count=thumb_count+1,thumb_bytes=thumb_bytes+max(0,NEW.size) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_thumbs_update",
		sql:  `CREATE TRIGGER fk115_rollup_thumbs_update AFTER UPDATE OF size ON series_thumbnails WHEN OLD.size IS NOT NEW.size BEGIN UPDATE global_stats_rollup SET thumb_bytes=max(0,thumb_bytes-max(0,OLD.size)+max(0,NEW.size)) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_thumbs_delete",
		sql:  `CREATE TRIGGER fk115_rollup_thumbs_delete AFTER DELETE ON series_thumbnails BEGIN UPDATE global_stats_rollup SET thumb_count=max(0,thumb_count-1),thumb_bytes=max(0,thumb_bytes-max(0,OLD.size)) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_dl_insert",
		sql:  `CREATE TRIGGER fk115_rollup_dl_insert AFTER INSERT ON book_download_stats BEGIN UPDATE global_stats_rollup SET dl_bytes=dl_bytes+max(0,NEW.bytes),dl_duration_ns=dl_duration_ns+max(0,NEW.duration_ns),dl_samples=dl_samples+max(0,NEW.samples) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_dl_update",
		sql:  `CREATE TRIGGER fk115_rollup_dl_update AFTER UPDATE OF bytes,duration_ns,samples ON book_download_stats WHEN OLD.bytes IS NOT NEW.bytes OR OLD.duration_ns IS NOT NEW.duration_ns OR OLD.samples IS NOT NEW.samples BEGIN UPDATE global_stats_rollup SET dl_bytes=max(0,dl_bytes-max(0,OLD.bytes)+max(0,NEW.bytes)),dl_duration_ns=max(0,dl_duration_ns-max(0,OLD.duration_ns)+max(0,NEW.duration_ns)),dl_samples=max(0,dl_samples-max(0,OLD.samples)+max(0,NEW.samples)) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_dl_delete",
		sql:  `CREATE TRIGGER fk115_rollup_dl_delete AFTER DELETE ON book_download_stats BEGIN UPDATE global_stats_rollup SET dl_bytes=max(0,dl_bytes-max(0,OLD.bytes)),dl_duration_ns=max(0,dl_duration_ns-max(0,OLD.duration_ns)),dl_samples=max(0,dl_samples-max(0,OLD.samples)) WHERE id=1; END`,
	},
	{
		name: "fk115_rollup_cache_insert",
		sql:  `CREATE TRIGGER fk115_rollup_cache_insert AFTER INSERT ON cache_entries BEGIN INSERT INTO cache_stats_rollup(cache_type,file_count,total_bytes) VALUES(NEW.cache_type,1,max(0,NEW.size)) ON CONFLICT(cache_type) DO UPDATE SET file_count=cache_stats_rollup.file_count+1,total_bytes=cache_stats_rollup.total_bytes+max(0,NEW.size); END`,
	},
	{
		name: "fk115_rollup_cache_update",
		sql:  `CREATE TRIGGER fk115_rollup_cache_update AFTER UPDATE OF cache_type,size ON cache_entries WHEN OLD.cache_type IS NOT NEW.cache_type OR OLD.size IS NOT NEW.size BEGIN UPDATE cache_stats_rollup SET file_count=max(0,file_count-1),total_bytes=max(0,total_bytes-max(0,OLD.size)) WHERE cache_type=OLD.cache_type; INSERT INTO cache_stats_rollup(cache_type,file_count,total_bytes) VALUES(NEW.cache_type,1,max(0,NEW.size)) ON CONFLICT(cache_type) DO UPDATE SET file_count=cache_stats_rollup.file_count+1,total_bytes=cache_stats_rollup.total_bytes+max(0,NEW.size); END`,
	},
	{
		name: "fk115_rollup_cache_delete",
		sql:  `CREATE TRIGGER fk115_rollup_cache_delete AFTER DELETE ON cache_entries BEGIN UPDATE cache_stats_rollup SET file_count=max(0,file_count-1),total_bytes=max(0,total_bytes-max(0,OLD.size)) WHERE cache_type=OLD.cache_type; END`,
	},
}

func migrationLoggerForDB(db *sql.DB) *slog.Logger {
	if raw, ok := migrationLoggers.Load(db); ok {
		if logger, ok := raw.(*slog.Logger); ok && logger != nil {
			return logger
		}
	}
	return nil
}

// ensureStatsRollupTables creates global_stats_rollup and cache_stats_rollup,
// self-heals all 11 maintenance triggers via full SQL comparison against sqlite_master,
// and executes the one-time 1B synchronous backfill with per-table structured logging.
// All DB operations run strictly on the single migration transaction (mtx.tx). INVARIANT(§1.4, §2.5, §2.7)
func ensureStatsRollupTables(db *sql.DB) error {
	stepStart := time.Now()
	logger := migrationLoggerForDB(db)

	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	if _, err := tx.Exec(statsRollupSchema); err != nil {
		return err
	}

	for _, trig := range statsRollupTriggers {
		var definition string
		err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, trig.name).Scan(&definition)
		if err == nil {
			if normalizeTriggerSQL(definition) == normalizeTriggerSQL(trig.sql) {
				continue
			}
			if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + trig.name); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(trig.sql); err != nil {
			return err
		}
	}

	var initialized int
	if err := tx.QueryRow(`SELECT initialized FROM global_stats_rollup WHERE id=1`).Scan(&initialized); err != nil {
		return err
	}
	if initialized == 1 {
		if err := mtx.Commit(); err != nil {
			return err
		}
		logMigrationStep(db, "backfill_stats_rollup", stepStart, true)
		return nil
	}

	if logger != nil {
		logger.Info("database stats rollup backfill start")
	}

	t0 := time.Now()
	var zipIndexCount int64
	if err := tx.QueryRow(`SELECT count(*) FROM zip_indexes`).Scan(&zipIndexCount); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("database stats rollup backfill progress",
			"table", "zip_indexes",
			"rows", zipIndexCount,
			"duration_ms", time.Since(t0).Milliseconds(),
		)
	}

	t0 = time.Now()
	var thumbCount, thumbBytes int64
	if err := tx.QueryRow(`SELECT count(*), coalesce(sum(max(0, size)), 0) FROM series_thumbnails`).Scan(&thumbCount, &thumbBytes); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("database stats rollup backfill progress",
			"table", "series_thumbnails",
			"rows", thumbCount,
			"duration_ms", time.Since(t0).Milliseconds(),
		)
	}

	t0 = time.Now()
	var dlRows, dlBytes, dlDurationNS, dlSamples int64
	if err := tx.QueryRow(`
SELECT count(*),
       coalesce(sum(max(0, bytes)), 0),
       coalesce(sum(max(0, duration_ns)), 0),
       coalesce(sum(max(0, samples)), 0)
FROM book_download_stats`).Scan(&dlRows, &dlBytes, &dlDurationNS, &dlSamples); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("database stats rollup backfill progress",
			"table", "book_download_stats",
			"rows", dlRows,
			"duration_ms", time.Since(t0).Milliseconds(),
		)
	}

	t0 = time.Now()
	if _, err := tx.Exec(`DELETE FROM cache_stats_rollup`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO cache_stats_rollup(cache_type, file_count, total_bytes)
SELECT cache_type, count(*), coalesce(sum(max(0, size)), 0)
FROM cache_entries
GROUP BY cache_type`); err != nil {
		return err
	}
	var cacheRows int64
	if err := tx.QueryRow(`SELECT coalesce(sum(file_count), 0) FROM cache_stats_rollup`).Scan(&cacheRows); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("database stats rollup backfill progress",
			"table", "cache_entries",
			"rows", cacheRows,
			"duration_ms", time.Since(t0).Milliseconds(),
		)
	}

	if _, err := tx.Exec(`
UPDATE global_stats_rollup
SET initialized=1,
    zip_index_count=?,
    thumb_count=?,
    thumb_bytes=?,
    dl_bytes=?,
    dl_duration_ns=?,
    dl_samples=?
WHERE id=1`,
		zipIndexCount, thumbCount, thumbBytes, dlBytes, dlDurationNS, dlSamples); err != nil {
		return err
	}

	if err := mtx.Commit(); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("database stats rollup backfill complete",
			"duration_ms", time.Since(stepStart).Milliseconds(),
			"zip_indexes", zipIndexCount,
			"series_thumbnails", thumbCount,
			"book_download_stats", dlRows,
			"cache_entries", cacheRows,
		)
	}
	logMigrationStep(db, "backfill_stats_rollup", stepStart, false)
	return nil
}

// AdminCacheDBRollup fetches all SQLite-backed admin cache usage metrics
// (archive indexes, series thumbnails, range cache, and merged page+pdf-pages cache)
// in a single O(1) read-only statement.
func (s *Store) AdminCacheDBRollup(ctx context.Context) (AdminCacheDBRollup, error) {
	var out AdminCacheDBRollup
	err := s.db.QueryRowContext(ctx, `
SELECT g.zip_index_count,
       g.thumb_count,
       g.thumb_bytes,
       coalesce((SELECT file_count FROM cache_stats_rollup WHERE cache_type='range'), 0),
       coalesce((SELECT total_bytes FROM cache_stats_rollup WHERE cache_type='range'), 0),
       coalesce((SELECT sum(file_count) FROM cache_stats_rollup WHERE cache_type IN ('page','pdf-pages')), 0),
       coalesce((SELECT sum(total_bytes) FROM cache_stats_rollup WHERE cache_type IN ('page','pdf-pages')), 0)
FROM global_stats_rollup g
WHERE g.id=1`).Scan(
		&out.ArchiveIndexes,
		&out.ThumbFiles,
		&out.ThumbBytes,
		&out.RangeFiles,
		&out.RangeBytes,
		&out.PageFiles,
		&out.PageBytes,
	)
	return out, err
}
