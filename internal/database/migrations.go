package database

// INVARIANT(§2.5, §2.8, §2.9)

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const createSeriesMetadataExtIndex = `CREATE INDEX IF NOT EXISTS idx_series_metadata_ext ON series_metadata(ext_source_id, ext_entry_id) WHERE ext_source_id <> ''`

const userHiddenLibrariesSchema = `
CREATE TABLE IF NOT EXISTS user_hidden_libraries (
  user_id TEXT NOT NULL,
  library_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY(user_id, library_id),
  FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_user_hidden_libraries_lib ON user_hidden_libraries(library_id);
`

func ensureLowBandwidthPreference(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if err := addColumnIfMissingTx(tx, "users", "low_bandwidth_mode", "INTEGER CHECK(low_bandwidth_mode IN (0, 1))"); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureUserDevices(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS user_devices (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  is_eink INTEGER NOT NULL DEFAULT 0,
  user_agent TEXT NOT NULL DEFAULT '',
  last_seen_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id, device_id)
)`)
	return err
}

func ensureUserHiddenLibraries(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.Exec(userHiddenLibrariesSchema); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureBookProgressWriteOrder(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS book_progress_write_order (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  book_id TEXT NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  writer_id TEXT NOT NULL,
  sequence INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(user_id, book_id, writer_id)
);
CREATE INDEX IF NOT EXISTS idx_book_progress_order_book ON book_progress_write_order(book_id);
CREATE INDEX IF NOT EXISTS idx_book_progress_order_updated ON book_progress_write_order(updated_at);
`); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureBookMetadataSchema(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if err := addColumnIfMissingTx(tx, "libraries", "oneshots_directory", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissingTx(tx, "series", "one_shot_override", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := tx.Exec(bookMetadataSchema); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureLibrarySweepPrefsTable(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS library_sweep_prefs (
  library_id TEXT PRIMARY KEY REFERENCES libraries(id) ON DELETE CASCADE,
  remembered INTEGER NOT NULL DEFAULT 0,
  extract_local_cover INTEGER NOT NULL DEFAULT 0,
  extract_remote_cover INTEGER NOT NULL DEFAULT 0,
  remote_cover_limit INTEGER NOT NULL DEFAULT 5,
  scan_member_ids_json TEXT NOT NULL DEFAULT '[]',
  updated_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	return mtx.Commit()
}

func applyMigrations(db *sql.DB) error {
	if err := ensureBookMetadataSchema(db); err != nil {
		return err
	}
	if err := ensureClientSettingsTable(db); err != nil {
		return err
	}
	if err := ensureAuthTables(db); err != nil {
		return err
	}
	if err := ensureStorageProviderTables(db); err != nil {
		return err
	}
	if err := ensureProgressTables(db); err != nil {
		return err
	}
	if err := ensureOperationStats(db); err != nil {
		return err
	}
	if err := ensureMaintenanceTables(db); err != nil {
		return err
	}
	if err := ensureMetadataAndScrapeTables(db); err != nil {
		return err
	}
	if err := ensureOrganizationTables(db); err != nil {
		return err
	}
	if err := ensureUnionAndScheduleTables(db); err != nil {
		return err
	}
	if err := ensureLibrarySweepPrefsTable(db); err != nil {
		return err
	}
	if err := ensureBangumiTrackerTable(db); err != nil {
		return err
	}
	if err := ensureArchivePasswordTables(db); err != nil {
		return err
	}
	if err := ensureExternalMetadataTables(db); err != nil {
		return err
	}
	if err := ensureMultiUserMigration(db); err != nil {
		return err
	}
	if err := ensureKoboSchema(db); err != nil {
		return err
	}
	if err := ensureUserDevices(db); err != nil {
		return err
	}
	if err := ensureLowBandwidthPreference(db); err != nil {
		return err
	}
	if err := ensureUserHiddenLibraries(db); err != nil {
		return err
	}
	if err := ensureBookProgressWriteOrder(db); err != nil {
		return err
	}
	if err := ensureRetainedUserRecordsSchema(db); err != nil {
		return err
	}
	migrations := []struct {
		table      string
		column     string
		definition string
	}{
		{"libraries", "short_id", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "one_shot", "INTEGER NOT NULL DEFAULT 0"},
		{"libraries", "watch_enabled", "INTEGER NOT NULL DEFAULT 0"},
		{"libraries", "provider_type", "TEXT NOT NULL DEFAULT '115'"},
		{"libraries", "webdav_account_id", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "root_path", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "cover_policy", "TEXT NOT NULL DEFAULT ''"},
		{"series", "short_id", "TEXT NOT NULL DEFAULT ''"},
		{"series", "one_shot", "INTEGER NOT NULL DEFAULT 0"},
		{"series", "books_count", "INTEGER NOT NULL DEFAULT 0"},
		{"series", "latest_book_modified_at", "TEXT"},
		{"series", "latest_book_created_at", "TEXT"},
		{"series", "ingest_batch_at", "TEXT NOT NULL DEFAULT ''"},
		{"series", "latest_book_content_updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"series", "sort_modified_at", "TEXT NOT NULL DEFAULT ''"},
		{"series", "sort_created_at", "TEXT NOT NULL DEFAULT ''"},
		{"series_metadata", "is_nsfw", "INTEGER NOT NULL DEFAULT 0"},
		{"series_metadata", "bgm_rank", "INTEGER"},
		{"series_metadata", "nsfw_lock", "INTEGER NOT NULL DEFAULT 0"},
		{"series_metadata", "total_episode_count", "INTEGER"},
		{"series_metadata", "reading_direction_inferred", "INTEGER NOT NULL DEFAULT 0"},
		{"series_metadata", "scrape_candidates_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"bangumi_tracker_records", "remote_ep_status", "INTEGER NOT NULL DEFAULT 0"},
		{"bangumi_tracker_records", "last_local_ep", "INTEGER NOT NULL DEFAULT 0"},
		{"books", "short_id", "TEXT NOT NULL DEFAULT ''"},
		{"books", "content_updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"books", "sort_created_at", "TEXT NOT NULL DEFAULT ''"},
		{"books", "sort_modified_at", "TEXT NOT NULL DEFAULT ''"},
		{"books", "epub_mode_override", "TEXT NOT NULL DEFAULT ''"},
		{"books", "epub_layout", "TEXT NOT NULL DEFAULT ''"},
		{"books", "epub_layout_version", "TEXT NOT NULL DEFAULT ''"},
		{"books", "reading_dir_hint", "TEXT NOT NULL DEFAULT ''"},
		{"collections", "short_id", "TEXT NOT NULL DEFAULT ''"},
		{"readlists", "short_id", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, migration := range migrations {
		if err := addColumnIfMissing(db, migration.table, migration.column, migration.definition); err != nil {
			return err
		}
	}
	if err := ensureSeriesMetadataExtColumns(db); err != nil {
		return err
	}
	if err := backfillLegacyMatchOrigin(db); err != nil {
		return err
	}
	if err := ensurePerformanceIndexes(db); err != nil {
		return err
	}
	if err := ensureShelfRevisionTable(db); err != nil {
		return err
	}
	if err := ensureSeriesRollups(db); err != nil {
		return err
	}
	if err := ensureSearchFTSTables(db); err != nil {
		return err
	}
	if err := ensureMetadataUnionSchema(db); err != nil {
		return err
	}
	if err := createShelfRevisions(db); err != nil {
		return err
	}
	if err := migrateReadingDirectionDefaults(db); err != nil {
		return err
	}
	if err := clearLegacyBangumiBookTitles(db); err != nil {
		return err
	}
	if err := ensureSeriesBooksMetadata(db); err != nil {
		return err
	}
	if err := ensureKoboV41Migration(db); err != nil {
		return err
	}
	if err := ensureExternalIngestLogsTable(db); err != nil {
		return err
	}
	if err := ensureV42ClearStaleChainReminders(db); err != nil {
		return err
	}
	if err := ensureV410StorageSchema(db); err != nil {
		return err
	}
	if err := ensureV410RemoteMountSchema(db); err != nil {
		return err
	}
	return ensureStatsRollupTables(db)
}

const readingDirectionMigrationKey = "migration_v362_reading_direction_default_done"

func migrateReadingDirectionDefaults(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	var done bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)`, readingDirectionMigrationKey).Scan(&done); err != nil || done {
		return err
	}
	if _, err := tx.Exec(`
UPDATE shelf_revision SET bulk_mode=1 WHERE id=1;
UPDATE series_metadata SET reading_direction='',reading_direction_inferred=0
WHERE reading_direction='LEFT_TO_RIGHT' AND reading_direction_lock=0;`); err != nil {
		return err
	}

	// Union series have their own metadata rows, including inherited Bangumi
	// fields. Process those rows directly so their values and locks stay independent.
	update, err := tx.Prepare(`UPDATE series_metadata SET reading_direction=?,reading_direction_inferred=1 WHERE series_id=?`)
	if err != nil {
		return err
	}
	defer update.Close()
	const batchSize = 500
	type backfill struct{ seriesID, direction string }
	var lastID string
	for {
		updates, count, err := func() ([]backfill, int, error) {
			rows, err := tx.Query(`
SELECT series_id,tags_json,genres_json,alternate_titles_json,title,language
FROM series_metadata
WHERE series_id>? AND bgm_subject_id>0 AND reading_direction_lock=0 AND reading_direction=''
ORDER BY series_id LIMIT ?`, lastID, batchSize)
			if err != nil {
				return nil, 0, err
			}
			defer rows.Close()
			var updates []backfill
			count := 0
			for rows.Next() {
				var tagsJSON, genresJSON, alternateTitlesJSON, title, language string
				if err := rows.Scan(&lastID, &tagsJSON, &genresJSON, &alternateTitlesJSON, &title, &language); err != nil {
					return nil, 0, err
				}
				count++
				var tags, genres []string
				var alternateTitles []AlternateTitle
				_ = json.Unmarshal([]byte(tagsJSON), &tags)
				_ = json.Unmarshal([]byte(genresJSON), &genres)
				_ = json.Unmarshal([]byte(alternateTitlesJSON), &alternateTitles)
				var originalTitle string
				for _, alt := range alternateTitles {
					if strings.TrimSpace(alt.Label) == "原名" && strings.TrimSpace(alt.Title) != "" {
						originalTitle = alt.Title
						break
					}
				}
				if direction := InferReadingDirection(tags, genres, originalTitle, title, language); direction != "" {
					updates = append(updates, backfill{lastID, direction})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, 0, err
			}
			return updates, count, nil
		}()
		if err != nil {
			return err
		}
		for _, item := range updates {
			if _, err := update.Exec(item.direction, item.seriesID); err != nil {
				return err
			}
		}
		if count < batchSize {
			break
		}
	}
	if _, err := tx.Exec(`UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings(key,value,updated_at) VALUES(?,'1',?)`, readingDirectionMigrationKey, nowText()); err != nil {
		return err
	}
	return mtx.Commit()
}

const clearBangumiBookTitlesMigrationKey = "migration_v35_clear_bgm_book_titles_done"

func clearLegacyBangumiBookTitles(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	var version string
	if err := tx.QueryRow(`SELECT coalesce((SELECT value FROM settings WHERE key=?),'')`, clearBangumiBookTitlesMigrationKey).Scan(&version); err != nil || version == "2" {
		return err
	}
	// The book metadata UPDATE trigger queues each changed book for FTS refresh.
	// The title override flag also identifies unlocked manual edits.
	if _, err := tx.Exec(`
UPDATE book_metadata SET title=''
WHERE bgm_subject_id>0
  AND title_lock=0
  AND TRIM(COALESCE(title,''))<>''
  AND COALESCE(ext_entry_id,'')=''
  AND COALESCE(comicinfo_status,'')<>'parsed'
  AND COALESCE(match_origin,'') IN ('','auto','mapping')
  AND (?<>'1' OR match_origin='mapping')
  AND (COALESCE(explicit_empty,0) & ?)=0`, version, bookTitleOverride); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO settings(key,value,updated_at) VALUES(?,'2',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, clearBangumiBookTitlesMigrationKey, nowText()); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureAuthTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS auth_admin (
  id INTEGER PRIMARY KEY CHECK(id = 1),
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_sessions (
  token_hash TEXT PRIMARY KEY,
  username TEXT NOT NULL,
  remember INTEGER NOT NULL DEFAULT 0,
  user_agent TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires ON auth_sessions(expires_at);

CREATE TABLE IF NOT EXISTS auth_api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  last_used_at TEXT
);

CREATE TABLE IF NOT EXISTS auth_client_connections (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  auth_kind TEXT NOT NULL,
  api_key_id TEXT NOT NULL DEFAULT '',
  client_fingerprint TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT '',
  last_path_kind TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  UNIQUE(user_id, auth_kind, api_key_id, client_fingerprint)
);
CREATE INDEX IF NOT EXISTS idx_auth_client_conn_user ON auth_client_connections(user_id, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS idx_auth_client_conn_key ON auth_client_connections(api_key_id);
`)
	if err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "auth_sessions", "device_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, err = db.Exec(`
UPDATE auth_sessions SET remember=1,expires_at=? WHERE expires_at>? AND expires_at<>?`,
		PermanentSessionExpiresAt, nowText(), PermanentSessionExpiresAt)
	return err
}

func ensureStorageProviderTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS webdav_accounts (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  base_url TEXT NOT NULL,
  username TEXT NOT NULL DEFAULT '',
  password TEXT NOT NULL DEFAULT '',
  insecure_tls INTEGER NOT NULL DEFAULT 0,
  rate_per_second REAL NOT NULL DEFAULT 8,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
`)
	return err
}

func ensurePerformanceIndexes(db *sql.DB) error {
	if exists, err := tableExists(db, "series"); err != nil {
		return err
	} else if exists {
		for _, stmt := range []string{
			`CREATE INDEX IF NOT EXISTS idx_series_lib_sort_mod ON series(library_id, sort_modified_at DESC, name COLLATE NOCASE, id)`,
			`CREATE INDEX IF NOT EXISTS idx_series_lib_sort_cre ON series(library_id, sort_created_at DESC, name COLLATE NOCASE, id)`,
			`CREATE INDEX IF NOT EXISTS idx_series_sort_mod ON series(sort_modified_at DESC, name COLLATE NOCASE, id, library_id)`,
			`CREATE INDEX IF NOT EXISTS idx_series_sort_cre ON series(sort_created_at DESC, name COLLATE NOCASE, id, library_id)`,
			`CREATE INDEX IF NOT EXISTS idx_series_library_relpath ON series(library_id, relative_path)`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				return err
			}
		}
	}
	if exists, err := tableExists(db, "books"); err != nil {
		return err
	} else if exists {
		if _, err := db.Exec(booksSizeIndexes); err != nil {
			return err
		}
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_books_library_parent_cid ON books(library_id, parent_cid)`); err != nil {
			return err
		}
		if _, err := db.Exec(booksEPUBStateNonEmptyIndex); err != nil {
			return err
		}
	}
	// Split empty/already-migrated DBs from non-empty legacy DBs so the main startup thread
	// stays <50ms and never runs heavy index rebuilds before UpgradeMaintenanceGate.
	if err := ensureShortIDAndBookSortIndexes(db); err != nil {
		return err
	}
	if exists, err := tableExists(db, "zip_indexes"); err != nil {
		return err
	} else if exists {
		if _, err := db.Exec(zipIndexesSummaryIndex); err != nil {
			return err
		}
	}
	if exists, err := tableExists(db, "book_metadata"); err != nil {
		return err
	} else if exists {
		if _, err := db.Exec(bookMetadataNSFWIndex); err != nil {
			return err
		}
		if _, err := db.Exec(bookMetadataCustomCoverPathIndex); err != nil {
			return err
		}
	}
	if exists, err := tableExists(db, "series_thumbnails"); err != nil {
		return err
	} else if exists {
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_series_thumbnails_source_book ON series_thumbnails(source_book_id)`); err != nil {
			return err
		}
	}
	if exists, err := tableExists(db, "book_read_progress"); err != nil {
		return err
	} else if exists {
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated ON book_read_progress(user_id, completed, updated_at DESC)`); err != nil {
			return err
		}
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated_all ON book_read_progress(user_id, updated_at DESC, book_id)`); err != nil {
			return err
		}
	}
	if exists, err := tableExists(db, "series_metadata"); err != nil {
		return err
	} else if exists {
		for _, stmt := range []string{
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_nsfw ON series_metadata(is_nsfw)`,
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_nsfw_series ON series_metadata(is_nsfw, series_id)`,
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_fast ON series_metadata(series_id, is_nsfw, scrape_status, bgm_subject_id, bgm_rank, bgm_score)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_series_metadata_search ON series_metadata(series_id, title, title_sort, alternate_titles_json)`,
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_bgm_rank ON series_metadata(bgm_rank ASC, series_id, is_nsfw) WHERE bgm_rank > 0`,
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_bgm_sub ON series_metadata(bgm_subject_id, series_id, bgm_rank, bgm_score) WHERE bgm_subject_id > 0`,
			`CREATE INDEX IF NOT EXISTS idx_series_metadata_pub_series ON series_metadata(publisher COLLATE NOCASE, series_id)`,
			seriesMetadataPublisherNSFWIndex,
			createSeriesMetadataExtIndex,
		} {
			if _, err := db.Exec(stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureOrganizationTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS book_read_progress_tombstones (
  book_id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  deleted_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_progress_tombstones_series ON book_read_progress_tombstones(series_id);
CREATE INDEX IF NOT EXISTS idx_progress_tombstones_deleted ON book_read_progress_tombstones(deleted_at);

CREATE TABLE IF NOT EXISTS collections (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  ordered INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collection_series (
  collection_id TEXT NOT NULL,
  series_id TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY(collection_id, series_id),
  FOREIGN KEY(collection_id) REFERENCES collections(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_collection_series_pos ON collection_series(collection_id, position);
CREATE INDEX IF NOT EXISTS idx_collection_series_series ON collection_series(series_id, collection_id);

CREATE TABLE IF NOT EXISTS readlists (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  summary TEXT NOT NULL DEFAULT '',
  ordered INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS readlist_books (
  readlist_id TEXT NOT NULL,
  book_id TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY(readlist_id, book_id),
  FOREIGN KEY(readlist_id) REFERENCES readlists(id) ON DELETE CASCADE,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_readlist_books_pos ON readlist_books(readlist_id, position);
CREATE INDEX IF NOT EXISTS idx_readlist_books_book ON readlist_books(book_id, readlist_id);
`)
	return err
}

func ensureUnionAndScheduleTables(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS union_layers (
  union_library_id TEXT NOT NULL,
  member_library_id TEXT NOT NULL UNIQUE,
  priority INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY(union_library_id, member_library_id),
  FOREIGN KEY(union_library_id) REFERENCES libraries(id) ON DELETE CASCADE,
  FOREIGN KEY(member_library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_union_layers_union_prio ON union_layers(union_library_id, priority);

CREATE TABLE IF NOT EXISTS union_series_sources (
  union_series_id TEXT NOT NULL,
  priority INTEGER NOT NULL,
  source_series_id TEXT NOT NULL,
  source_library_id TEXT NOT NULL,
  PRIMARY KEY(union_series_id, priority),
  FOREIGN KEY(union_series_id) REFERENCES series(id) ON DELETE CASCADE,
  FOREIGN KEY(source_series_id) REFERENCES series(id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_union_series_sources_src ON union_series_sources(source_series_id);

CREATE TABLE IF NOT EXISTS union_book_sources (
  union_book_id TEXT NOT NULL,
  priority INTEGER NOT NULL,
  source_book_id TEXT NOT NULL,
  source_library_id TEXT NOT NULL,
  source_size INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(union_book_id, priority),
  FOREIGN KEY(union_book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(source_book_id) REFERENCES books(id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_union_book_sources_src ON union_book_sources(source_book_id);

CREATE TABLE IF NOT EXISTS library_schedules (
  library_id TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL DEFAULT 0,
  frequency TEXT NOT NULL DEFAULT 'daily',
  weekday INTEGER NOT NULL DEFAULT 0,
  time_of_day TEXT NOT NULL DEFAULT '03:00',
  scan_member_ids_json TEXT NOT NULL DEFAULT '[]',
  auto_bangumi INTEGER NOT NULL DEFAULT 1,
  auto_cover_limit INTEGER NOT NULL DEFAULT 0,
  last_run_at TEXT,
  last_slot_key TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS pipeline_runs (
  id TEXT PRIMARY KEY,
  library_id TEXT NOT NULL,
  trigger_type TEXT NOT NULL DEFAULT 'manual',
  status TEXT NOT NULL,
  stage TEXT NOT NULL DEFAULT 'queued',
  scan_run_ids_json TEXT NOT NULL DEFAULT '[]',
  bangumi_run_id TEXT NOT NULL DEFAULT '',
  cover_run_id TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  started_at TEXT,
  completed_at TEXT,
  created_at TEXT NOT NULL,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_created ON pipeline_runs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_lib ON pipeline_runs(library_id, created_at DESC);
`); err != nil {
		return err
	}
	// Clean up removed legacy global auto-scan settings.
	_, _ = db.Exec(`DELETE FROM settings WHERE key IN ('auto_scan_enabled','auto_scan_interval_minutes','scan_on_startup')`)
	return nil
}

func ensureBangumiTrackerTable(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS bangumi_tracker_records (
  bgm_subject_id INTEGER PRIMARY KEY,
  series_id TEXT NOT NULL DEFAULT '',
  series_title TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  remote_type INTEGER NOT NULL DEFAULT 0,
  remote_vol_status INTEGER NOT NULL DEFAULT 0,
  remote_private INTEGER NOT NULL DEFAULT 0,
  last_local_vol INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  last_synced_at TEXT,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_bgm_tracker_updated ON bangumi_tracker_records(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_bgm_tracker_series ON bangumi_tracker_records(series_id);
`)
	return err
}

func ensureArchivePasswordTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS archive_passwords (
  id TEXT PRIMARY KEY,
  password TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_archive_passwords_updated ON archive_passwords(updated_at DESC);

CREATE TABLE IF NOT EXISTS archive_password_bindings (
  book_id TEXT PRIMARY KEY,
  password_id TEXT NOT NULL,
  series_id TEXT NOT NULL DEFAULT '',
  library_id TEXT NOT NULL DEFAULT '',
  parent_cid TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(password_id) REFERENCES archive_passwords(id) ON DELETE CASCADE,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_apb_password ON archive_password_bindings(password_id);
CREATE INDEX IF NOT EXISTS idx_apb_series ON archive_password_bindings(series_id);
CREATE INDEX IF NOT EXISTS idx_apb_folder ON archive_password_bindings(library_id, parent_cid);
`)
	return err
}

func ensureExternalMetadataTables(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS metadata_repos (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  url TEXT NOT NULL UNIQUE,
  schema_version TEXT NOT NULL DEFAULT 'mangaalpha-repo-v1',
  repo_version TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  homepage TEXT NOT NULL DEFAULT '',
  raw_json TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  last_synced_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS metadata_sources (
  id TEXT PRIMARY KEY,
  repo_id TEXT NOT NULL DEFAULT '',
  source_key TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  schema_type TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  download_url TEXT NOT NULL DEFAULT '',
  manifest_url TEXT NOT NULL DEFAULT '',
  release_api_url TEXT NOT NULL DEFAULT '',
  asset_name TEXT NOT NULL DEFAULT '',
  compression TEXT NOT NULL DEFAULT '',
  local_path TEXT NOT NULL DEFAULT '',
  sidecar_path TEXT NOT NULL DEFAULT '',
  tag_dict_source_id TEXT NOT NULL DEFAULT '',
  tag_display_mode TEXT NOT NULL DEFAULT 'zh',
  nsfw_rule TEXT NOT NULL DEFAULT 'non_h_safe',
  auto_update TEXT NOT NULL DEFAULT 'manual',
  online_api_url TEXT NOT NULL DEFAULT '',
  online_enabled INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 0,
  ready INTEGER NOT NULL DEFAULT 0,
  entry_count INTEGER NOT NULL DEFAULT 0,
  file_size INTEGER NOT NULL DEFAULT 0,
  remote_etag TEXT NOT NULL DEFAULT '',
  remote_last_mod TEXT NOT NULL DEFAULT '',
  remote_updated_at TEXT NOT NULL DEFAULT '',
  local_sha256 TEXT NOT NULL DEFAULT '',
  last_checked_at TEXT NOT NULL DEFAULT '',
  last_updated_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_metadata_sources_repo ON metadata_sources(repo_id);
CREATE INDEX IF NOT EXISTS idx_metadata_sources_kind ON metadata_sources(kind);

CREATE TABLE IF NOT EXISTS library_metadata_sources (
  library_id TEXT NOT NULL,
  source_id TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY(library_id, source_id)
);
CREATE INDEX IF NOT EXISTS idx_lib_meta_sources_prio ON library_metadata_sources(library_id, priority);
CREATE INDEX IF NOT EXISTS idx_lib_meta_sources_source ON library_metadata_sources(source_id);
`); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureSeriesMetadataExtColumns(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	cols := []struct {
		column     string
		definition string
	}{
		{"ext_source_id", "TEXT NOT NULL DEFAULT ''"},
		{"ext_entry_id", "TEXT NOT NULL DEFAULT ''"},
		{"ext_cover_url", "TEXT NOT NULL DEFAULT ''"},
		{"ext_cover_path", "TEXT NOT NULL DEFAULT ''"},
		{"match_origin", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, col := range cols {
		if err := addColumnIfMissingTx(tx, "series_metadata", col.column, col.definition); err != nil {
			return err
		}
	}
	// Older databases have a full index under the same name.
	var partial bool
	switch err := tx.QueryRow(`SELECT "partial" FROM pragma_index_list('series_metadata') WHERE name='idx_series_metadata_ext'`).Scan(&partial); err {
	case nil:
		if !partial {
			if _, err := tx.Exec(`DROP INDEX idx_series_metadata_ext`); err != nil {
				return err
			}
		}
	case sql.ErrNoRows:
	default:
		return err
	}
	if _, err := tx.Exec(createSeriesMetadataExtIndex); err != nil {
		return err
	}
	return mtx.Commit()
}

const legacyMatchOriginMigrationKey = "migration_v41_legacy_match_origin_done"

var migrationLoggers sync.Map // map[*sql.DB]*slog.Logger

func applyMigrationsLogged(db *sql.DB, logger *slog.Logger) error {
	if logger != nil {
		migrationLoggers.Store(db, logger)
		defer migrationLoggers.Delete(db)
	}
	start := time.Now()
	if logger != nil {
		logger.Info("database migration start")
	}
	err := applyMigrations(db)
	if logger != nil {
		if err != nil {
			logger.Warn("database migration failed", "duration_ms", time.Since(start).Milliseconds(), "error", err)
		} else {
			logger.Info("database migration complete", "duration_ms", time.Since(start).Milliseconds())
		}
	}
	return err
}

func logMigrationStep(db *sql.DB, step string, started time.Time, skipped bool) {
	if raw, ok := migrationLoggers.Load(db); ok {
		if logger, ok := raw.(*slog.Logger); ok && logger != nil {
			logger.Info("database migration step", "step", step, "skipped", skipped, "duration_ms", time.Since(started).Milliseconds())
		}
	}
}

func backfillLegacyMatchOrigin(db *sql.DB) error {
	start := time.Now()
	var done bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)`, legacyMatchOriginMigrationKey).Scan(&done); err != nil {
		return err
	}
	if done {
		logMigrationStep(db, "backfill_legacy_match_origin", start, true)
		return nil
	}
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)`, legacyMatchOriginMigrationKey).Scan(&done); err != nil || done {
		return err
	}
	if _, err := tx.Exec(`
UPDATE series_metadata
SET match_origin = CASE
  WHEN coalesce(scrape_confidence, 0) >= 0.999
    OR status_lock = 1 OR title_lock = 1 OR title_sort_lock = 1 OR summary_lock = 1
    OR reading_direction_lock = 1 OR publisher_lock = 1 OR age_rating_lock = 1
    OR language_lock = 1 OR total_book_count_lock = 1 OR release_date_lock = 1
    OR genres_lock = 1 OR tags_lock = 1 OR authors_lock = 1 OR alternate_titles_lock = 1
    OR links_lock = 1 OR sharing_labels_lock = 1 OR nsfw_lock = 1
  THEN 'manual'
  ELSE 'auto'
END
WHERE coalesce(match_origin, '') = ''
  AND bgm_subject_id > 0
  AND coalesce(ext_entry_id, '') = ''`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO settings(key,value,updated_at) VALUES(?,'1',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, legacyMatchOriginMigrationKey, nowText()); err != nil {
		return err
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	logMigrationStep(db, "backfill_legacy_match_origin", start, false)
	return nil
}

func columnExistsTx(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query("PRAGMA table_xinfo(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			primaryKey int
			hidden     int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &primaryKey, &hidden); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func addColumnIfMissingTx(tx *sql.Tx, table, column, definition string) error {
	exists, err := columnExistsTx(tx, table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = tx.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition))
	return err
}

func triggerHasBulkGuard(db *sql.DB, name string) bool {
	var def string
	if err := db.QueryRow(`SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&def); err != nil {
		return false
	}
	return strings.Contains(def, "bulk_mode")
}

func sqlNormTS(expr string) string {
	return fmt.Sprintf("COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %[1]s), %[1]s)", expr)
}

func sqlCleanFileTS(expr string) string {
	return fmt.Sprintf(
		"CASE WHEN %[1]s IS NOT NULL AND %[1]s<>'' AND (strftime('%%Y', %[1]s) IS NULL OR CAST(strftime('%%Y', %[1]s) AS INTEGER)>=1971) THEN COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %[1]s), %[1]s) END",
		expr,
	)
}

func syncTriggerDef(db *sql.DB, name, createSQL string) error {
	var existing string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&existing)
	if err == nil {
		if normalizeTriggerSQL(existing) == normalizeTriggerSQL(createSQL) {
			return nil
		}
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = db.Exec(createSQL)
	return err
}

func ensureSeriesRollups(db *sql.DB) error {
	// Every strftime() inside persistent triggers is wrapped with COALESCE(strftime(...), raw)
	// so synthetic non-ISO test fixtures (e.g. '2000') never produce NULL into NOT NULL columns.
	bookNewContent := `COALESCE(NULLIF(NEW.content_updated_at,''), NEW.created_at)`
	bookNewContentNorm := sqlNormTS(bookNewContent)
	bookNewCreatedNorm := sqlNormTS(`NEW.created_at`)
	bookNewFileCreClean := sqlCleanFileTS(`NEW.file_created_at`)
	bookNewFileModClean := sqlCleanFileTS(`NEW.file_modified_at`)

	seriesNewIngest := `COALESCE(NULLIF(NEW.ingest_batch_at,''), NEW.created_at)`
	seriesNewIngestNorm := sqlNormTS(seriesNewIngest)
	seriesNewContent := `COALESCE(NULLIF(NEW.latest_book_content_updated_at,''), NULLIF(NEW.ingest_batch_at,''), NEW.created_at)`
	seriesNewContentNorm := sqlNormTS(seriesNewContent)
	seriesNewLatestModClean := sqlCleanFileTS(`NEW.latest_book_modified_at`)
	seriesNewLatestCreClean := sqlCleanFileTS(`NEW.latest_book_created_at`)
	seriesNewFileModClean := sqlCleanFileTS(`NEW.file_modified_at`)

	seriesCurLatestModClean := sqlCleanFileTS(`latest_book_modified_at`)
	seriesCurLatestCreClean := sqlCleanFileTS(`latest_book_created_at`)
	seriesCurFileModClean := sqlCleanFileTS(`file_modified_at`)
	seriesCurIngestNorm := sqlNormTS(`COALESCE(NULLIF(ingest_batch_at,''), created_at)`)

	nextModExpr := fmt.Sprintf(
		`CASE WHEN %[1]s IS NULL THEN %[2]s WHEN %[2]s IS NULL OR %[1]s>%[2]s THEN %[1]s ELSE %[2]s END`,
		bookNewFileModClean, seriesCurLatestModClean,
	)
	nextCreExpr := fmt.Sprintf(
		`CASE WHEN %[1]s IS NULL THEN %[2]s WHEN %[2]s IS NULL OR %[1]s>%[2]s THEN %[1]s ELSE %[2]s END`,
		bookNewFileCreClean, seriesCurLatestCreClean,
	)
	nextContentExpr := fmt.Sprintf(
		`CASE WHEN latest_book_content_updated_at='' OR %[1]s>%[2]s THEN %[1]s ELSE %[2]s END`,
		bookNewContentNorm, sqlNormTS(`latest_book_content_updated_at`),
	)

	bookAggUpdate := func(seriesExpr string) string {
		maxMod := fmt.Sprintf(`(SELECT MAX(%s) FROM books b WHERE b.series_id=%s)`, sqlCleanFileTS(`b.file_modified_at`), seriesExpr)
		maxCre := fmt.Sprintf(`(SELECT MAX(%s) FROM books b WHERE b.series_id=%s)`, sqlCleanFileTS(`b.file_created_at`), seriesExpr)
		maxContent := fmt.Sprintf(`COALESCE((SELECT MAX(%s) FROM books b WHERE b.series_id=%s), %s)`,
			sqlNormTS(`COALESCE(NULLIF(b.content_updated_at,''), b.created_at)`), seriesExpr, seriesCurIngestNorm)
		return fmt.Sprintf(`books_count=(SELECT count(*) FROM books b WHERE b.series_id=%[1]s),
      latest_book_modified_at=%[2]s,
      latest_book_created_at=%[3]s,
      latest_book_content_updated_at=%[4]s,
      sort_modified_at=%[4]s || '|' || COALESCE(%[2]s, %[5]s, %[4]s),
      sort_created_at=%[6]s || '|' || COALESCE(%[3]s, %[2]s, %[5]s, %[6]s)`,
			seriesExpr, maxMod, maxCre, maxContent, seriesCurFileModClean, seriesCurIngestNorm)
	}

	triggers := []struct {
		name string
		sql  string
	}{
		{
			name: "fk115_books_sort_keys_ins",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_books_sort_keys_ins
AFTER INSERT ON books
WHEN (NEW.content_updated_at='' OR NEW.sort_created_at='' OR NEW.sort_modified_at='')
 AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE books
  SET content_updated_at=CASE WHEN NEW.content_updated_at<>'' THEN NEW.content_updated_at ELSE %[1]s END,
      sort_created_at=CASE WHEN NEW.sort_created_at<>'' THEN NEW.sort_created_at ELSE %[1]s || '|' || COALESCE(%[2]s, %[3]s, %[1]s) END,
      sort_modified_at=CASE WHEN NEW.sort_modified_at<>'' THEN NEW.sort_modified_at ELSE %[4]s || '|' || COALESCE(%[3]s, %[4]s) END
  WHERE id=NEW.id;
END`, bookNewCreatedNorm, bookNewFileCreClean, bookNewFileModClean, bookNewContentNorm),
		},
		{
			name: "fk115_books_sort_keys_upd",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_books_sort_keys_upd
AFTER UPDATE OF created_at, content_updated_at, file_created_at, file_modified_at ON books
WHEN (OLD.created_at IS NOT NEW.created_at OR OLD.content_updated_at IS NOT NEW.content_updated_at OR OLD.file_created_at IS NOT NEW.file_created_at OR OLD.file_modified_at IS NOT NEW.file_modified_at)
 AND OLD.sort_created_at IS NEW.sort_created_at AND OLD.sort_modified_at IS NEW.sort_modified_at
 AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE books
  SET sort_created_at=%[1]s || '|' || COALESCE(%[2]s, %[3]s, %[1]s),
      sort_modified_at=%[4]s || '|' || COALESCE(%[3]s, %[4]s)
  WHERE id=NEW.id;
END`, bookNewCreatedNorm, bookNewFileCreClean, bookNewFileModClean, bookNewContentNorm),
		},
		{
			name: "fk115_series_rollup_ins",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_series_rollup_ins
AFTER INSERT ON series
WHEN (NEW.sort_modified_at='' OR NEW.sort_created_at='') AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE series
  SET ingest_batch_at=CASE WHEN NEW.ingest_batch_at<>'' THEN NEW.ingest_batch_at ELSE %[1]s END,
      latest_book_content_updated_at=CASE WHEN NEW.latest_book_content_updated_at<>'' THEN NEW.latest_book_content_updated_at ELSE %[2]s END,
      sort_modified_at=CASE WHEN NEW.sort_modified_at<>'' THEN NEW.sort_modified_at ELSE %[2]s || '|' || COALESCE(%[3]s, %[4]s, %[2]s) END,
      sort_created_at=CASE WHEN NEW.sort_created_at<>'' THEN NEW.sort_created_at ELSE %[1]s || '|' || COALESCE(%[5]s, %[3]s, %[4]s, %[1]s) END
  WHERE id=NEW.id;
END`, seriesNewIngestNorm, seriesNewContentNorm, seriesNewLatestModClean, seriesNewFileModClean, seriesNewLatestCreClean),
		},
		{
			name: "fk115_series_rollup_upd",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_series_rollup_upd
AFTER UPDATE OF file_modified_at, ingest_batch_at, latest_book_content_updated_at, created_at ON series
WHEN (OLD.file_modified_at IS NOT NEW.file_modified_at OR OLD.ingest_batch_at IS NOT NEW.ingest_batch_at OR OLD.latest_book_content_updated_at IS NOT NEW.latest_book_content_updated_at OR OLD.created_at IS NOT NEW.created_at)
 AND OLD.sort_modified_at IS NEW.sort_modified_at AND OLD.sort_created_at IS NEW.sort_created_at
 AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE series
  SET sort_modified_at=%[2]s || '|' || COALESCE(%[3]s, %[4]s, %[2]s),
      sort_created_at=%[1]s || '|' || COALESCE(%[5]s, %[3]s, %[4]s, %[1]s)
  WHERE id=NEW.id;
END`, seriesNewIngestNorm, seriesNewContentNorm, seriesNewLatestModClean, seriesNewFileModClean, seriesNewLatestCreClean),
		},
		{
			name: "fk115_books_rollup_ins",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_books_rollup_ins
AFTER INSERT ON books
WHEN (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE series
  SET books_count=books_count+1,
      latest_book_modified_at=%[1]s,
      latest_book_created_at=%[2]s,
      ingest_batch_at=CASE WHEN ingest_batch_at<>'' THEN ingest_batch_at ELSE %[3]s END,
      latest_book_content_updated_at=%[4]s,
      sort_modified_at=%[4]s || '|' || COALESCE(%[1]s, %[5]s, %[4]s),
      sort_created_at=%[6]s || '|' || COALESCE(%[2]s, %[1]s, %[5]s, %[6]s)
  WHERE id=NEW.series_id;
END`, nextModExpr, nextCreExpr, seriesCurIngestNorm, nextContentExpr, seriesCurFileModClean, seriesCurIngestNorm),
		},
		{
			name: "fk115_books_rollup_del",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_books_rollup_del
AFTER DELETE ON books
WHEN (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0 AND EXISTS(SELECT 1 FROM series WHERE id=OLD.series_id)
BEGIN
  UPDATE series
  SET %s
  WHERE id=OLD.series_id;
END`, bookAggUpdate(`OLD.series_id`)),
		},
		{
			name: "fk115_books_rollup_upd",
			sql: fmt.Sprintf(`CREATE TRIGGER fk115_books_rollup_upd
AFTER UPDATE OF series_id, content_updated_at, file_modified_at, file_created_at ON books
WHEN (OLD.series_id IS NOT NEW.series_id OR %[1]s IS NOT %[2]s OR OLD.file_modified_at IS NOT NEW.file_modified_at OR OLD.file_created_at IS NOT NEW.file_created_at)
 AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0
BEGIN
  UPDATE series
  SET %[3]s
  WHERE id=NEW.series_id;
  UPDATE series
  SET %[4]s
  WHERE OLD.series_id<>NEW.series_id AND id=OLD.series_id;
END`,
				sqlNormTS(`COALESCE(NULLIF(OLD.content_updated_at,''), OLD.created_at)`),
				bookNewContentNorm,
				bookAggUpdate(`NEW.series_id`),
				bookAggUpdate(`OLD.series_id`),
			),
		},
	}
	for _, trg := range triggers {
		if err := syncTriggerDef(db, trg.name, trg.sql); err != nil {
			return err
		}
	}

	var done string
	err := db.QueryRow(`SELECT value FROM settings WHERE key='series_rollups_v1'`).Scan(&done)
	if err == nil && done == "1" {
		return nil
	}
	// If the fused startup upgrade is still pending for this non-empty legacy DB,
	// defer series rollups to RunStartupUpgrade (single fused pass) so the main
	// startup thread performs zero full-table scans.
	if ready, rErr := isStartupUpgradeReadyDB(db); rErr == nil && !ready {
		return nil
	}
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS temp._fk115_series_agg`,
		`CREATE TEMP TABLE _fk115_series_agg (
  series_id TEXT PRIMARY KEY,
  cnt INTEGER NOT NULL,
  max_mod TEXT,
  max_cre TEXT
)`,
		`INSERT INTO _fk115_series_agg(series_id, cnt, max_mod, max_cre)
SELECT series_id, count(*), MAX(NULLIF(file_modified_at,'')), MAX(NULLIF(file_created_at,''))
FROM books
GROUP BY series_id`,
		`UPDATE series
SET books_count=0,
    latest_book_modified_at=NULL,
    latest_book_created_at=NULL,
    sort_modified_at=COALESCE(NULLIF(file_modified_at,''), updated_at),
    sort_created_at=created_at`,
		`UPDATE series
SET books_count=a.cnt,
    latest_book_modified_at=a.max_mod,
    latest_book_created_at=a.max_cre,
    sort_modified_at=COALESCE(a.max_mod, NULLIF(series.file_modified_at,''), series.updated_at),
    sort_created_at=COALESCE(a.max_cre, series.created_at)
FROM _fk115_series_agg a
WHERE a.series_id=series.id`,
		`DROP TABLE IF EXISTS temp._fk115_series_agg`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
INSERT INTO settings(key,value,updated_at) VALUES('series_rollups_v1','1',?)
ON CONFLICT(key) DO UPDATE SET value='1',updated_at=excluded.updated_at`, nowText()); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureMetadataAndScrapeTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS series_metadata (
  series_id TEXT PRIMARY KEY,
  bgm_subject_id INTEGER,
  scrape_status TEXT NOT NULL DEFAULT 'none',
  scrape_confidence REAL NOT NULL DEFAULT 0,
  scrape_synced_at TEXT,
  cover_source TEXT NOT NULL DEFAULT 'auto',
  bgm_cover_url TEXT NOT NULL DEFAULT '',
  bgm_cover_path TEXT NOT NULL DEFAULT '',
  bgm_score REAL,
  status TEXT NOT NULL DEFAULT 'ONGOING',
  status_lock INTEGER NOT NULL DEFAULT 0,
  title TEXT NOT NULL DEFAULT '',
  title_lock INTEGER NOT NULL DEFAULT 0,
  title_sort TEXT NOT NULL DEFAULT '',
  title_sort_lock INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  summary_lock INTEGER NOT NULL DEFAULT 0,
  reading_direction TEXT NOT NULL DEFAULT '',
  reading_direction_lock INTEGER NOT NULL DEFAULT 0,
  reading_direction_inferred INTEGER NOT NULL DEFAULT 0,
  publisher TEXT NOT NULL DEFAULT '',
  publisher_lock INTEGER NOT NULL DEFAULT 0,
  age_rating INTEGER,
  age_rating_lock INTEGER NOT NULL DEFAULT 0,
  language TEXT NOT NULL DEFAULT '',
  language_lock INTEGER NOT NULL DEFAULT 0,
  total_book_count INTEGER,
  total_book_count_lock INTEGER NOT NULL DEFAULT 0,
  release_date TEXT NOT NULL DEFAULT '',
  release_date_lock INTEGER NOT NULL DEFAULT 0,
  genres_json TEXT NOT NULL DEFAULT '[]',
  genres_lock INTEGER NOT NULL DEFAULT 0,
  tags_json TEXT NOT NULL DEFAULT '[]',
  tags_lock INTEGER NOT NULL DEFAULT 0,
  authors_json TEXT NOT NULL DEFAULT '[]',
  authors_lock INTEGER NOT NULL DEFAULT 0,
  alternate_titles_json TEXT NOT NULL DEFAULT '[]',
  alternate_titles_lock INTEGER NOT NULL DEFAULT 0,
  links_json TEXT NOT NULL DEFAULT '[]',
  links_lock INTEGER NOT NULL DEFAULT 0,
  sharing_labels_json TEXT NOT NULL DEFAULT '[]',
  sharing_labels_lock INTEGER NOT NULL DEFAULT 0,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  nsfw_lock INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_series_metadata_title ON series_metadata(title COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_series_metadata_publisher ON series_metadata(publisher COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_series_metadata_scrape_status ON series_metadata(scrape_status);
CREATE INDEX IF NOT EXISTS idx_series_metadata_bgm_id ON series_metadata(bgm_subject_id);

CREATE TABLE IF NOT EXISTS series_genres (
  series_id TEXT NOT NULL,
  genre TEXT NOT NULL,
  PRIMARY KEY(series_id, genre),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_series_genres_genre ON series_genres(genre COLLATE NOCASE, series_id);

CREATE TABLE IF NOT EXISTS series_tags (
  series_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  PRIMARY KEY(series_id, tag),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_series_tags_tag ON series_tags(tag COLLATE NOCASE, series_id);

CREATE TABLE IF NOT EXISTS series_authors (
  series_id TEXT NOT NULL,
  name TEXT NOT NULL,
  role TEXT NOT NULL,
  PRIMARY KEY(series_id, name, role),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_series_authors_name ON series_authors(name COLLATE NOCASE, role, series_id);

CREATE TABLE IF NOT EXISTS bangumi_scrape_runs (
  id TEXT PRIMARY KEY,
  library_id TEXT,
  mode TEXT NOT NULL,
  force INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  total_series INTEGER NOT NULL DEFAULT 0,
  processed_series INTEGER NOT NULL DEFAULT 0,
  matched_count INTEGER NOT NULL DEFAULT 0,
  unmatched_count INTEGER NOT NULL DEFAULT 0,
  skipped_count INTEGER NOT NULL DEFAULT 0,
  failed_count INTEGER NOT NULL DEFAULT 0,
  current_series TEXT NOT NULL DEFAULT '',
  errors_json TEXT NOT NULL DEFAULT '[]',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  started_at TEXT,
  completed_at TEXT,
  created_at TEXT NOT NULL,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_bangumi_scrape_runs_created ON bangumi_scrape_runs(created_at DESC);
`)
	return err
}

func ensureClientSettingsTable(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS client_settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  allow_unauthenticated INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);
`)
	return err
}

func ensureOperationStats(db *sql.DB) error {
	if err := addColumnIfMissing(db, "zip_indexes", "index_duration_ns",
		"INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "series_thumbnails", "generation_duration_ns",
		"INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS book_download_stats (
  book_id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  bytes INTEGER NOT NULL DEFAULT 0,
  duration_ns INTEGER NOT NULL DEFAULT 0,
  samples INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_book_download_stats_series ON book_download_stats(series_id);
`)
	return err
}

func ensureMaintenanceTables(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS maintenance_runs (
  id TEXT PRIMARY KEY,
  operation TEXT NOT NULL,
  target_type TEXT NOT NULL,
  target_id TEXT NOT NULL,
  target_name TEXT NOT NULL DEFAULT '',
  series_id TEXT,
  book_id TEXT,
  force INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  total_items INTEGER NOT NULL DEFAULT 0,
  processed_items INTEGER NOT NULL DEFAULT 0,
  generated_count INTEGER NOT NULL DEFAULT 0,
  skipped_count INTEGER NOT NULL DEFAULT 0,
  failed_count INTEGER NOT NULL DEFAULT 0,
  current_item TEXT NOT NULL DEFAULT '',
  errors_json TEXT NOT NULL DEFAULT '[]',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  started_at TEXT,
  completed_at TEXT,
  created_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_maintenance_runs_created ON maintenance_runs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_maintenance_runs_target ON maintenance_runs(target_type,target_id,created_at DESC);
CREATE INDEX IF NOT EXISTS idx_maintenance_runs_series ON maintenance_runs(series_id) WHERE series_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_maintenance_runs_book ON maintenance_runs(book_id) WHERE book_id IS NOT NULL;
`)
	return err
}

func ensureProgressTables(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS book_read_progress (
  book_id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  completed INTEGER NOT NULL DEFAULT 1,
  page INTEGER,
  read_date TEXT,
  completed_at TEXT,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS book_page_progress (
  book_id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  last_loaded_page INTEGER NOT NULL,
  max_loaded_page INTEGER NOT NULL,
  page_count INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
`); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "book_read_progress", "page", "INTEGER"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "book_read_progress", "read_date", "TEXT"); err != nil {
		return err
	}
	return nil
}

func tableExists(db *sql.DB, table string) (bool, error) {
	var name string
	err := db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
	).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func columnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &primaryKey); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func addColumnIfMissing(db *sql.DB, table, column, definition string) error {
	exists, err := columnExists(db, table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	query := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition)
	_, err = db.Exec(query)
	return err
}

func ensureMultiUserMigration(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'user',
  enabled INTEGER NOT NULL DEFAULT 1,
  all_libraries INTEGER NOT NULL DEFAULT 1,
  allow_nsfw INTEGER NOT NULL DEFAULT 0,
  show_nsfw INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_users_role ON users(role);

CREATE TABLE IF NOT EXISTS user_library_access (
  user_id TEXT NOT NULL,
  library_id TEXT NOT NULL,
  PRIMARY KEY(user_id, library_id),
  FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_ula_library ON user_library_access(library_id);

CREATE TABLE IF NOT EXISTS user_bangumi_trackers (
  user_id TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL DEFAULT 0,
  auth_mode TEXT NOT NULL DEFAULT '',
  access_token TEXT NOT NULL DEFAULT '',
  refresh_token TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL DEFAULT '',
  last_refresh_at TEXT NOT NULL DEFAULT '',
  last_refresh_error TEXT NOT NULL DEFAULT '',
  oauth_redirect_uri TEXT NOT NULL DEFAULT '',
  bgm_user_id TEXT NOT NULL DEFAULT '',
  bgm_username TEXT NOT NULL DEFAULT '',
  bgm_nickname TEXT NOT NULL DEFAULT '',
  nsfw_mode TEXT NOT NULL DEFAULT 'skip',
  private_default INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);`); err != nil {
		return err
	}

	// 1. Seed primary admin row in users from legacy auth_admin (id=1) + settings['show_nsfw'].
	var adminCount int
	if err := db.QueryRow(`SELECT count(*) FROM users WHERE id=?`, PrimaryAdminUserID).Scan(&adminCount); err != nil {
		return err
	}
	if adminCount == 0 {
		var u, h, created, updated string
		err := db.QueryRow(`SELECT username,password_hash,created_at,updated_at FROM auth_admin WHERE id=1`).
			Scan(&u, &h, &created, &updated)
		if err == nil && u != "" {
			showNSFW := 0
			var rawShow string
			if db.QueryRow(`SELECT value FROM settings WHERE key='show_nsfw'`).Scan(&rawShow) == nil &&
				strings.EqualFold(strings.TrimSpace(rawShow), "true") {
				showNSFW = 1
			}
			if _, err := db.Exec(`
INSERT OR IGNORE INTO users(id,username,password_hash,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at)
VALUES(?,?,?,'admin',1,1,1,?,?,?)`, PrimaryAdminUserID, u, h, showNSFW, created, updated); err != nil {
				return err
			}
		}
	}

	// 2. Migrate legacy global Bangumi tracker settings into user_bangumi_trackers for 'admin'.
	var trackerCount int
	if err := db.QueryRow(`SELECT count(*) FROM user_bangumi_trackers WHERE user_id=?`, PrimaryAdminUserID).Scan(&trackerCount); err != nil {
		return err
	}
	if trackerCount == 0 {
		readSetting := func(k string) string {
			var v string
			_ = db.QueryRow(`SELECT value FROM settings WHERE key=?`, k).Scan(&v)
			return strings.TrimSpace(v)
		}
		tok := readSetting("bangumi_tracker_token")
		refTok := readSetting("bangumi_tracker_refresh_token")
		enabledStr := readSetting("bangumi_tracker_enabled")
		if tok != "" || refTok != "" || strings.EqualFold(enabledStr, "true") {
			authMode := readSetting("bangumi_tracker_auth_mode")
			if authMode == "" {
				if refTok != "" {
					authMode = "oauth"
				} else if tok != "" {
					authMode = "pat"
				}
			}
			nsfwMode := readSetting("bangumi_tracker_nsfw_mode")
			if nsfwMode == "" {
				nsfwMode = "skip"
			}
			priv := 0
			if strings.EqualFold(readSetting("bangumi_tracker_private_default"), "true") {
				priv = 1
			}
			en := 0
			if strings.EqualFold(enabledStr, "true") {
				en = 1
			}
			if _, err := db.Exec(`
INSERT OR IGNORE INTO user_bangumi_trackers(
 user_id,enabled,auth_mode,access_token,refresh_token,expires_at,last_refresh_at,last_refresh_error,
 oauth_redirect_uri,bgm_user_id,bgm_username,bgm_nickname,nsfw_mode,private_default,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				PrimaryAdminUserID, en, authMode, tok, refTok,
				readSetting("bangumi_tracker_expires_at"),
				readSetting("bangumi_tracker_last_refresh_at"),
				readSetting("bangumi_tracker_last_refresh_error"),
				readSetting("bangumi_tracker_oauth_redirect_uri"),
				readSetting("bangumi_tracker_user_id"),
				readSetting("bangumi_tracker_username"),
				readSetting("bangumi_tracker_nickname"),
				nsfwMode, priv, nowText(),
			); err != nil {
				return err
			}
		}
	}

	// 3. Add user_id to auth_sessions & auth_api_keys.
	if err := addColumnIfMissing(db, "auth_sessions", "user_id", "TEXT NOT NULL DEFAULT 'admin'"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_auth_sessions_user ON auth_sessions(user_id, last_seen_at DESC)`); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "auth_api_keys", "user_id", "TEXT NOT NULL DEFAULT 'admin'"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_auth_api_keys_user ON auth_api_keys(user_id, created_at DESC)`); err != nil {
		return err
	}

	// 4. Rebuild composite-PK / composite-UNIQUE tables if migrating from pre-v3.0 schema.
	// Use a dedicated connection with PRAGMA foreign_keys = OFF outside the transaction so
	// dropping collections/readlists during table swap NEVER cascades collection_series/readlist_books! INVARIANT(§2.5)
	type tableRebuild struct {
		name string
		sql  []string
	}
	rebuilds := []tableRebuild{
		{
			name: "client_settings",
			sql: []string{
				`CREATE TABLE client_settings_v3 (
  user_id TEXT NOT NULL DEFAULT 'admin',
  key TEXT NOT NULL,
  value TEXT NOT NULL,
  allow_unauthenticated INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(user_id, key)
)`,
				`INSERT INTO client_settings_v3(user_id,key,value,allow_unauthenticated,updated_at)
SELECT 'admin',key,value,allow_unauthenticated,updated_at FROM client_settings`,
				`DROP TABLE client_settings`,
				`ALTER TABLE client_settings_v3 RENAME TO client_settings`,
			},
		},
		{
			name: "book_read_progress",
			sql: []string{
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_insert`,
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_update`,
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_delete`,
				`CREATE TABLE book_read_progress_v3 (
  user_id TEXT NOT NULL DEFAULT 'admin',
  book_id TEXT NOT NULL,
  series_id TEXT NOT NULL,
  completed INTEGER NOT NULL DEFAULT 1,
  page INTEGER,
  read_date TEXT,
  completed_at TEXT,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(user_id, book_id),
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
)`,
				`INSERT INTO book_read_progress_v3(user_id,book_id,series_id,completed,page,read_date,completed_at,updated_at)
SELECT 'admin',book_id,series_id,completed,page,read_date,completed_at,updated_at FROM book_read_progress`,
				`DROP TABLE book_read_progress`,
				`ALTER TABLE book_read_progress_v3 RENAME TO book_read_progress`,
				`CREATE INDEX IF NOT EXISTS idx_book_read_progress_series ON book_read_progress(user_id, series_id, completed)`,
				`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated ON book_read_progress(user_id, completed, updated_at DESC)`,
				`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated_all ON book_read_progress(user_id, updated_at DESC, book_id)`,
			},
		},
		{
			name: "book_page_progress",
			sql: []string{
				`CREATE TABLE book_page_progress_v3 (
  user_id TEXT NOT NULL DEFAULT 'admin',
  book_id TEXT NOT NULL,
  series_id TEXT NOT NULL,
  last_loaded_page INTEGER NOT NULL,
  max_loaded_page INTEGER NOT NULL,
  page_count INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(user_id, book_id),
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
)`,
				`INSERT INTO book_page_progress_v3(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
SELECT 'admin',book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at FROM book_page_progress`,
				`DROP TABLE book_page_progress`,
				`ALTER TABLE book_page_progress_v3 RENAME TO book_page_progress`,
				`CREATE INDEX IF NOT EXISTS idx_book_page_progress_series_updated ON book_page_progress(user_id, series_id, updated_at DESC)`,
			},
		},
		{
			name: "book_read_progress_tombstones",
			sql: []string{
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_tombstones_insert`,
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_tombstones_update`,
				`DROP TRIGGER IF EXISTS fk115_shelf_book_read_progress_tombstones_delete`,
				`CREATE TABLE book_read_progress_tombstones_v3 (
  user_id TEXT NOT NULL DEFAULT 'admin',
  book_id TEXT NOT NULL,
  series_id TEXT NOT NULL,
  deleted_at TEXT NOT NULL,
  PRIMARY KEY(user_id, book_id),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
)`,
				`INSERT INTO book_read_progress_tombstones_v3(user_id,book_id,series_id,deleted_at)
SELECT 'admin',book_id,series_id,deleted_at FROM book_read_progress_tombstones`,
				`DROP TABLE book_read_progress_tombstones`,
				`ALTER TABLE book_read_progress_tombstones_v3 RENAME TO book_read_progress_tombstones`,
				`CREATE INDEX IF NOT EXISTS idx_progress_tombstones_series ON book_read_progress_tombstones(user_id, series_id)`,
				`CREATE INDEX IF NOT EXISTS idx_progress_tombstones_deleted ON book_read_progress_tombstones(deleted_at)`,
			},
		},
		{
			name: "collections",
			sql: []string{
				`CREATE TABLE collections_v3 (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  name TEXT NOT NULL COLLATE NOCASE,
  ordered INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(user_id, name COLLATE NOCASE)
)`,
				`INSERT INTO collections_v3(rowid,id,user_id,name,ordered,created_at,updated_at)
SELECT rowid,id,'admin',name,ordered,created_at,updated_at FROM collections`,
				`DROP TABLE collections`,
				`ALTER TABLE collections_v3 RENAME TO collections`,
				`CREATE INDEX IF NOT EXISTS idx_collections_user ON collections(user_id, name COLLATE NOCASE)`,
			},
		},
		{
			name: "readlists",
			sql: []string{
				`CREATE TABLE readlists_v3 (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  name TEXT NOT NULL COLLATE NOCASE,
  summary TEXT NOT NULL DEFAULT '',
  ordered INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(user_id, name COLLATE NOCASE)
)`,
				`INSERT INTO readlists_v3(id,user_id,name,summary,ordered,created_at,updated_at)
SELECT id,'admin',name,summary,ordered,created_at,updated_at FROM readlists`,
				`DROP TABLE readlists`,
				`ALTER TABLE readlists_v3 RENAME TO readlists`,
				`CREATE INDEX IF NOT EXISTS idx_readlists_user ON readlists(user_id, name COLLATE NOCASE)`,
			},
		},
		{
			name: "bangumi_tracker_records",
			sql: []string{
				`CREATE TABLE bangumi_tracker_records_v3 (
  user_id TEXT NOT NULL DEFAULT 'admin',
  bgm_subject_id INTEGER NOT NULL,
  series_id TEXT NOT NULL DEFAULT '',
  series_title TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  remote_type INTEGER NOT NULL DEFAULT 0,
  remote_vol_status INTEGER NOT NULL DEFAULT 0,
  remote_private INTEGER NOT NULL DEFAULT 0,
  last_local_vol INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  last_synced_at TEXT,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(user_id, bgm_subject_id)
)`,
				`INSERT INTO bangumi_tracker_records_v3(
 user_id,bgm_subject_id,series_id,series_title,status,remote_type,remote_vol_status,
 remote_private,last_local_vol,last_error,last_synced_at,updated_at
)
SELECT 'admin',bgm_subject_id,series_id,series_title,status,remote_type,remote_vol_status,
 remote_private,last_local_vol,last_error,last_synced_at,updated_at FROM bangumi_tracker_records`,
				`DROP TABLE bangumi_tracker_records`,
				`ALTER TABLE bangumi_tracker_records_v3 RENAME TO bangumi_tracker_records`,
				`CREATE INDEX IF NOT EXISTS idx_bgm_tracker_updated ON bangumi_tracker_records(user_id, updated_at DESC)`,
				`CREATE INDEX IF NOT EXISTS idx_bgm_tracker_series ON bangumi_tracker_records(user_id, series_id)`,
			},
		},
	}

	// Ensure optional legacy columns exist before table rebuild SELECTs.
	_ = addColumnIfMissing(db, "book_read_progress", "completed_at", "TEXT")
	_ = addColumnIfMissing(db, "bangumi_tracker_records", "last_local_vol", "INTEGER NOT NULL DEFAULT 0")

	var pending []tableRebuild
	for _, rb := range rebuilds {
		hasCol, err := columnExists(db, rb.name, "user_id")
		if err != nil {
			return err
		}
		if !hasCol {
			pending = append(pending, rb)
		}
	}
	if len(pending) > 0 {
		// Scope the dedicated connection so PRAGMA foreign_keys=ON and conn.Close()
		// run BEFORE subsequent db.* / beginDBTx calls under MaxOpenConns(1).
		if err := func() (retErr error) {
			ctx := context.Background()
			conn, err := db.Conn(ctx)
			if err != nil {
				return err
			}
			defer func() {
				if closeErr := conn.Close(); closeErr != nil && retErr == nil {
					retErr = closeErr
				}
			}()

			if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
				return err
			}
			defer func() {
				if _, fkErr := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); fkErr != nil {
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
					if retErr == nil {
						retErr = fkErr
					}
				}
			}()

			mtx, err := beginConnTx(ctx, conn)
			if err != nil {
				return err
			}
			defer mtx.Rollback()
			tx := mtx.tx

			for _, rb := range pending {
				for _, stmt := range rb.sql {
					if _, err := tx.ExecContext(ctx, stmt); err != nil {
						return fmt.Errorf("migrate %s to multi-user: %w", rb.name, err)
					}
				}
			}
			return mtx.Commit()
		}(); err != nil {
			return err
		}
	}

	if err := ensureSeriesProgressIndex(db); err != nil {
		return err
	}

	// Ensure all multi-user indexes exist on both fresh installs and upgraded databases.
	for _, idxSQL := range []string{
		`CREATE INDEX IF NOT EXISTS idx_auth_sessions_user ON auth_sessions(user_id, last_seen_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_api_keys_user ON auth_api_keys(user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated ON book_read_progress(user_id, completed, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_book_read_progress_updated_all ON book_read_progress(user_id, updated_at DESC, book_id)`,
		`CREATE INDEX IF NOT EXISTS idx_progress_tombstones_series ON book_read_progress_tombstones(user_id, series_id)`,
		`CREATE INDEX IF NOT EXISTS idx_collections_user ON collections(user_id, name COLLATE NOCASE)`,
		`CREATE INDEX IF NOT EXISTS idx_readlists_user ON readlists(user_id, name COLLATE NOCASE)`,
		`CREATE INDEX IF NOT EXISTS idx_bgm_tracker_updated ON bangumi_tracker_records(user_id, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_bgm_tracker_series ON bangumi_tracker_records(user_id, series_id)`,
	} {
		if _, err := db.Exec(idxSQL); err != nil {
			return err
		}
	}
	return nil
}

func ensureSeriesProgressIndex(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	for _, idx := range []struct {
		name    string
		columns string
		create  string
	}{
		{
			name:    "idx_book_read_progress_series",
			columns: "user_id,series_id,completed",
			create:  `CREATE INDEX idx_book_read_progress_series ON book_read_progress(user_id, series_id, completed)`,
		},
		{
			name:    "idx_book_page_progress_series_updated",
			columns: "user_id,series_id,updated_at",
			create:  `CREATE INDEX idx_book_page_progress_series_updated ON book_page_progress(user_id, series_id, updated_at DESC)`,
		},
	} {
		var columns string
		if err := tx.QueryRow(`SELECT coalesce(group_concat(name, ','), '') FROM (
 SELECT name FROM pragma_index_info(?) ORDER BY seqno)`, idx.name).Scan(&columns); err != nil {
			return err
		}
		if columns != idx.columns {
			// Older databases and fresh installs could retain a 2-column single-user
			// definition under the same index name. Replace it atomically after table migration.
			if _, err := tx.Exec(`DROP INDEX IF EXISTS ` + idx.name + `; ` + idx.create); err != nil {
				return err
			}
		}
	}
	return mtx.Commit()
}

func ensureMetadataUnionSchema(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	beforeOverride, err := columnExistsTx(tx, "books", "number_sort_override")
	if err != nil {
		return err
	}
	for _, column := range []struct{ table, name, definition string }{
		{"books", "number_sort_override", "REAL"},
		{"books", "effective_number_sort", "REAL GENERATED ALWAYS AS (COALESCE(number_sort_override, number_sort)) VIRTUAL"},
		{"metadata_sources", "import_covers", "INTEGER NOT NULL DEFAULT 0"},
		{"metadata_sources", "import_covers_auto", "INTEGER NOT NULL DEFAULT 0"},
		{"metadata_sources", "title_mode", "TEXT NOT NULL DEFAULT 'zh_clean'"},
		{"series_metadata", "title_source_projection", "TEXT NOT NULL DEFAULT ''"},
		{"bangumi_scrape_runs", "library_ids_json", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "union_book_metadata_initialized", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissingTx(tx, column.table, column.name, column.definition); err != nil {
			return err
		}
	}
	if !beforeOverride {
		if _, err := tx.Exec(`
UPDATE books SET number_sort_override=bm.number_sort
FROM book_metadata bm WHERE books.id=bm.book_id AND bm.number_sort IS NOT NULL`); err != nil {
			return err
		}
	}

	for _, ddl := range []string{
		`CREATE INDEX IF NOT EXISTS idx_gallery_titles_legacy ON series_metadata(ext_source_id,series_id) WHERE ext_source_id<>'' AND ext_entry_id<>''`,
		effectiveBookNumberIndexes, bookNumberOverrideTriggers, legacyCoverRefIndexes, metadataUnionSchema, unionBookMetadataDirtySchema,
		`CREATE INDEX IF NOT EXISTS idx_gallery_titles_binding ON series_source_bindings(source_id,series_id) WHERE entry_id<>''`,
	} {
		if _, err := tx.Exec(ddl); err != nil {
			return err
		}
	}
	for _, op := range []struct{ name, record string }{
		{"INSERT", "NEW"}, {"UPDATE", "NEW"}, {"DELETE", "OLD"},
	} {
		if _, err := tx.Exec(fmt.Sprintf(`
CREATE TRIGGER IF NOT EXISTS trg_union_book_metadata_%[1]s AFTER %[1]s ON book_metadata BEGIN
 INSERT INTO union_book_metadata_dirty(library_id,book_id)
 SELECT ub.library_id, ub.id
 FROM union_book_sources ubs CROSS JOIN books ub ON ub.id=ubs.union_book_id
 WHERE ubs.source_book_id=%[2]s.book_id
 UNION ALL
 SELECT b.library_id,b.id FROM books b WHERE b.id=%[2]s.book_id
 AND EXISTS (SELECT 1 FROM union_book_sources WHERE union_book_id=b.id) ON CONFLICT DO NOTHING;
END;`, op.name, op.record)); err != nil {
			return err
		}
	}
	return mtx.Commit()
}

const (
	seriesBooksMetadataMigrationKey = "migration_v36_series_books_metadata"
	seriesBookTagsFTSMigrationKey   = "migration_v36_series_book_tags_fts"
)

func ensureSeriesBooksMetadata(db *sql.DB) error {
	ctx := context.Background()
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	for _, ddl := range []string{seriesBooksMetadataSchema, seriesBooksMetadataProjectionTrigger} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	for _, op := range []struct{ name, target, record, when string }{
		{"insert", "INSERT", "NEW", ""},
		{"delete", "DELETE", "OLD", ""},
		{"update", "UPDATE OF summary,number,release_date,authors_json,tags_json", "NEW",
			"WHEN " + metadataTupleDiff("OLD", "NEW", "summary,number,release_date,authors_json,tags_json")},
	} {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_%s AFTER %s ON book_metadata %s BEGIN
 INSERT INTO series_books_metadata_dirty(series_id)
 SELECT series_id FROM books WHERE id=%s.book_id ON CONFLICT DO NOTHING;
 DELETE FROM series_books_metadata_dirty
 WHERE series_id=(SELECT series_id FROM books WHERE id=%s.book_id) AND deferred=0
   AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0;
END;`, op.name, op.target, op.when, op.record, op.record)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_book_id
AFTER UPDATE OF book_id ON book_metadata
WHEN NEW.book_id IS NOT OLD.book_id BEGIN
 INSERT INTO series_books_metadata_dirty(series_id)
 SELECT DISTINCT series_id FROM books WHERE id IN (OLD.book_id, NEW.book_id)
 ON CONFLICT DO NOTHING;
 DELETE FROM series_books_metadata_dirty
 WHERE series_id IN (SELECT series_id FROM books WHERE id IN (OLD.book_id, NEW.book_id))
   AND deferred=0
   AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0;
END;`); err != nil {
		return err
	}
	var done bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)", seriesBooksMetadataMigrationKey).Scan(&done); err != nil {
		return err
	}
	if !done {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_books_metadata_dirty(series_id)
SELECT DISTINCT b.series_id FROM book_metadata m CROSS JOIN books b ON b.id=m.book_id WHERE true
ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		if err := recomputeSeriesBooksMetadataTx(ctx, tx); err != nil {
			return err
		}
		now := nowText()
		if err := upsertSetting(ctx, tx, seriesBooksMetadataMigrationKey, now, now); err != nil {
			return err
		}
	}
	var ftsDone bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)", seriesBookTagsFTSMigrationKey).Scan(&ftsDone); err != nil {
		return err
	}
	if !ftsDone {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO search_fts_dirty(kind, row_id, gen)
SELECT DISTINCT 's', s.rowid, 1
FROM series_book_tags t JOIN series s ON s.id=t.series_id
WHERE true
ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1`); err != nil {
			return err
		}
		now := nowText()
		if err := upsertSetting(ctx, tx, seriesBookTagsFTSMigrationKey, now, now); err != nil {
			return err
		}
	}
	return mtx.Commit()
}

func ensureKoboSchema(db *sql.DB) error {
	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	for _, table := range []string{"collections", "readlists"} {
		if err := addColumnIfMissingTx(tx, table, "kobo_sync", "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
CREATE INDEX IF NOT EXISTS idx_collections_kobo ON collections(user_id) WHERE kobo_sync=1;
CREATE INDEX IF NOT EXISTS idx_readlists_kobo ON readlists(user_id) WHERE kobo_sync=1;
CREATE TABLE IF NOT EXISTS kobo_devices (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  token_preview TEXT NOT NULL DEFAULT '',
  model_id TEXT NOT NULL DEFAULT '',
  custom_width INTEGER NOT NULL DEFAULT 0,
  custom_height INTEGER NOT NULL DEFAULT 0,
  is_color INTEGER NOT NULL DEFAULT 0,
  reading_direction TEXT NOT NULL DEFAULT 'RTL' CHECK(reading_direction IN ('RTL','LTR')),
  spread_mode TEXT NOT NULL DEFAULT 'split' CHECK(spread_mode IN ('split','rotate','keep')),
  crop_margins INTEGER NOT NULL DEFAULT 1,
  gamma REAL NOT NULL DEFAULT 1.0,
  anti_rainbow INTEGER NOT NULL DEFAULT 0,
  descreen INTEGER NOT NULL DEFAULT 0,
  dither_mode TEXT NOT NULL DEFAULT 'none',
  unread_only INTEGER NOT NULL DEFAULT 0,
  detected_model TEXT NOT NULL DEFAULT '',
  detected_at INTEGER NOT NULL DEFAULT 0,
  sync_point_json TEXT NOT NULL DEFAULT '{}',
  last_sync_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_kobo_devices_user ON kobo_devices(user_id,id);
CREATE TABLE IF NOT EXISTS kobo_device_entitlements (
  device_id TEXT NOT NULL REFERENCES kobo_devices(id) ON DELETE CASCADE,
  item_type TEXT NOT NULL CHECK(item_type IN ('comic','upload')),
  item_id TEXT NOT NULL,
  revision TEXT NOT NULL,
  is_removed INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(device_id,item_type,item_id)
);
CREATE TABLE IF NOT EXISTS kobo_uploads (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  target_device_id TEXT NOT NULL DEFAULT '',
  filename TEXT NOT NULL,
  title TEXT NOT NULL,
  authors TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  language TEXT NOT NULL DEFAULT '',
  file_path TEXT NOT NULL,
  kepub_path TEXT NOT NULL DEFAULT '',
  cover_path TEXT NOT NULL DEFAULT '',
  size_bytes INTEGER NOT NULL DEFAULT 0 CHECK(size_bytes>=0),
  is_kepub INTEGER NOT NULL DEFAULT 0,
  convert_to_kepub INTEGER NOT NULL DEFAULT 1,
  progress_percent REAL NOT NULL DEFAULT 0,
  completed INTEGER NOT NULL DEFAULT 0,
  reading_state_json TEXT NOT NULL DEFAULT '{}',
  last_read_at INTEGER NOT NULL DEFAULT 0,
  deleted_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_kobo_uploads_user ON kobo_uploads(user_id,deleted_at,created_at,id);
CREATE TABLE IF NOT EXISTS kobo_comic_page_maps (
  cache_key TEXT PRIMARY KEY,
  book_id TEXT NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  page_map_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_kobo_comic_page_maps_book ON kobo_comic_page_maps(book_id);
` + koboDeviceDismissedSchema); err != nil {
		return err
	}
	if err := addColumnIfMissingTx(tx, "kobo_devices", "descreen", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := addColumnIfMissingTx(tx, "kobo_devices", "dither_mode", "TEXT NOT NULL DEFAULT 'none'"); err != nil {
		return err
	}
	return mtx.Commit()
}

const clearStaleChainRemindersMigrationKey = "migration_v42_clear_stale_chain_reminders"

func ensureExternalIngestLogsTable(db *sql.DB) error {
	ctx := context.Background()
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if _, err := mtx.tx.ExecContext(ctx, externalIngestLogsSchema); err != nil {
		return err
	}
	return mtx.Commit()
}

func ensureRetainedUserRecordsSchema(db *sql.DB) error {
	ctx := context.Background()
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if _, err := tx.ExecContext(ctx, retainedUserRecordsSchema); err != nil {
		return err
	}
	if err := addColumnIfMissingTx(tx, "retained_user_records", "series_ext_entry_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, retainedBookExtIndex); err != nil {
		return err
	}
	var idxSQL string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='index' AND name='idx_retained_deleted_at'`).Scan(&idxSQL); err == nil && idxSQL != "" && !strings.Contains(strings.ToLower(idxSQL), "id desc") {
		if _, err := tx.ExecContext(ctx, `DROP INDEX idx_retained_deleted_at; CREATE INDEX idx_retained_deleted_at ON retained_user_records(deleted_at DESC, id DESC);`); err != nil {
			return err
		}
	}
	var hasRetained int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM retained_user_records INDEXED BY idx_retained_deleted_at LIMIT 1`).Scan(&hasRetained); err == nil {
		var hasProgUsers int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM retained_progress_users LIMIT 1`).Scan(&hasProgUsers); errors.Is(err, sql.ErrNoRows) {
			rows, qErr := tx.QueryContext(ctx, `SELECT id, payload_json FROM retained_user_records INDEXED BY idx_retained_deleted_at WHERE has_progress=1`)
			if qErr != nil {
				return qErr
			}
			defer rows.Close()
			type progBackfill struct {
				id      string
				payload RetainedPayload
			}
			var items []progBackfill
			for rows.Next() {
				var rid, raw string
				if sErr := rows.Scan(&rid, &raw); sErr != nil {
					return sErr
				}
				items = append(items, progBackfill{id: rid, payload: parseRetainedPayload(raw)})
			}
			if rErr := rows.Err(); rErr != nil {
				return rErr
			}
			_ = rows.Close()
			for _, it := range items {
				if err := syncRetainedProgressUsersTx(ctx, tx, it.id, it.payload); err != nil {
					return err
				}
			}
		}
	}
	return mtx.Commit()
}

func ensureV42ClearStaleChainReminders(db *sql.DB) error {
	ctx := context.Background()
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var done bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=?)`, clearStaleChainRemindersMigrationKey).Scan(&done); err != nil {
		return err
	}
	if !done {
		now := nowText()
		if _, err := tx.ExecContext(ctx, `
UPDATE library_metadata_chain_state
SET applied_chain_version=chain_version,updated_at=?
WHERE chain_version<>'' AND applied_chain_version<>chain_version`, now); err != nil {
			return err
		}
		if err := upsertSetting(ctx, tx, clearStaleChainRemindersMigrationKey, "1", now); err != nil {
			return err
		}
	}
	return mtx.Commit()
}
