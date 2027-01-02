package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

type fileFingerprint struct {
	mtime  time.Time
	size   int64
	sha256 string
}

func snapshotFile(t *testing.T, path string) fileFingerprint {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return fileFingerprint{
		mtime:  info.ModTime(),
		size:   info.Size(),
		sha256: hex.EncodeToString(sum[:]),
	}
}
func assertFileUnchanged(t *testing.T, path string, before fileFingerprint) {
	t.Helper()
	after := snapshotFile(t, path)
	if !after.mtime.Equal(before.mtime) || after.size != before.size || after.sha256 != before.sha256 {
		t.Fatalf("source file %s was modified! before=%+v after=%+v", path, before, after)
	}
}
func seedRealisticSourceDataDir(t *testing.T, srcDir string) (oldSessionToken string, oldAPIKey string) {
	t.Helper()
	ctx := t.Context()

	mainPath := filepath.Join(srcDir, mainDBFilename)
	store, err := database.OpenWithOptions(mainPath, database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatalf("open source store: %v", err)
	}

	if _, err := store.ClaimAdmin(ctx, "realadmin", "RealAdminPassword123!"); err != nil {
		t.Fatalf("claim admin: %v", err)
	}
	oldSessionToken, _, err = store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "realadmin", true, "test-browser")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	oldAPIKey, _, err = store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, database.PrimaryAdminUserID, oldSessionToken, "source-key")
	if err != nil {
		t.Fatalf("create source api key: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	db := store.DB()
	stmts := []string{
		`INSERT INTO provider_accounts(provider, access_token, refresh_token, updated_at)
		 VALUES('115', 'tok-115-access', 'tok-115-refresh', '` + now + `')`,
		`INSERT INTO webdav_accounts(id, name, base_url, username, password, created_at, updated_at)
		 VALUES('dav-1', 'Remote DAV', 'https://dav.example.test/manga', 'davuser', 'davsecret', '` + now + `', '` + now + `')`,
		`INSERT INTO user_bangumi_trackers(user_id, enabled, auth_mode, access_token, refresh_token, updated_at)
		 VALUES('admin', 1, 'oauth', 'bgm-access', 'bgm-refresh', '` + now + `')`,
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, watch_enabled, created_at, updated_at)
		 VALUES('lib-1', 'Local Shelf', 'local', 'local:lib-1', '/tmp/nonexistent-canary-lib', 1, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
		 VALUES('ser-1', 'lib-1', 'cid-1', '青空星図', '青空星図', 1, '` + now + `', '` + now + `', 'scan-1')`,
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id)
		 VALUES('book-1', 'ser-1', 'lib-1', 'file-1', 'cid-1', 'vol01.cbz', 1024, 'pc1', 1, '` + now + `', '` + now + `', 'scan-1')`,
		`INSERT INTO collections(id, user_id, name, ordered, created_at, updated_at)
		 VALUES('col-1', 'admin', 'Canary Shelf Collection', 0, '` + now + `', '` + now + `')`,
		`INSERT INTO collection_series(collection_id, series_id, position) VALUES('col-1', 'ser-1', 0)`,
		`INSERT INTO readlists(id, user_id, name, summary, ordered, created_at, updated_at)
		 VALUES('rl-1', 'admin', 'Canary ReadList', 'summary', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO readlist_books(readlist_id, book_id, position) VALUES('rl-1', 'book-1', 0)`,
		`INSERT INTO library_schedules(library_id, enabled, updated_at) VALUES('lib-1', 1, '` + now + `')`,
		`INSERT INTO library_sweep_prefs(library_id, remembered, extract_local_cover, extract_remote_cover, updated_at)
		 VALUES('lib-1', 1, 1, 1, '` + now + `')`,
		`INSERT INTO downurl_cache(cache_key, pick_code, ua_hash, url, user_agent, expire_at, created_at)
		 VALUES('k1', 'pc1', 'ua1', 'https://dl.example.test/file', 'ua', '2099-01-01T00:00:00Z', '` + now + `')`,
		`INSERT INTO metadata_repos(id, name, url, enabled, created_at, updated_at)
		 VALUES('repo-1', 'Community', 'https://repo.example.test/index.json', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO archive_passwords(id, password, created_at, updated_at)
		 VALUES('pw-1', 'super-secret-archive-pw', '` + now + `', '` + now + `')`,
		`INSERT INTO archive_password_bindings(book_id, password_id, series_id, library_id, parent_cid, created_at, updated_at)
		 VALUES('book-1', 'pw-1', 'ser-1', 'lib-1', 'cid-1', '` + now + `', '` + now + `')`,
		`INSERT INTO kobo_devices(id, user_id, name, token_hash, token_preview, created_at, updated_at)
		 VALUES('kobo-1', 'admin', 'My Kobo', 'tok-hash-1', 'tok...', 1700000000, 1700000000)`,
		`INSERT INTO kobo_device_entitlements(device_id, item_type, item_id, revision, is_removed, updated_at)
		 VALUES('kobo-1', 'comic', 'book-1', 'rev1', 0, 1700000000)`,
		`INSERT INTO kobo_device_dismissed_items(device_id, item_type, item_id, dismissed_at)
		 VALUES('kobo-1', 'comic', 'book-1', 1700000000)`,
		`INSERT INTO settings(key, value, updated_at) VALUES
		 ('listen_port', '8099', '` + now + `'),
		 ('kobo_base_url', 'https://kobo.example.test', '` + now + `'),
		 ('kobo_compat_host', 'https://compat.example.test', '` + now + `'),
		 ('kobo_auto_preconvert_enabled', 'true', '` + now + `'),
		 ('update_check_enabled', 'true', '` + now + `'),
		 ('bangumi_archive_schedule_json', '{"enabled":true,"frequency":"weekly"}', '` + now + `'),
		 ('bangumi_proxy_url', 'http://127.0.0.1:7890', '` + now + `'),
		 ('cd2_watch_config', '{"enabled":true,"baseUrl":"http://127.0.0.1:19798"}', '` + now + `'),
		 ('cd2_watch_token_secret', 'cd2-secret-value', '` + now + `'),
		 ('feedback_code_secret', 'fb-secret-value', '` + now + `'),
		 ('search_fts_series_version', 'v4', '` + now + `'),
		 ('search_fts_books_version', 'v4', '` + now + `')
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed statement failed (%s): %v", stmt, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close source store: %v", err)
	}

	// Seed source Bangumi archive at latest v6 WITH idx_bgm_subject_relations_rel.
	bgmDir := filepath.Join(srcDir, bangumiDirName)
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bgmPath := filepath.Join(bgmDir, bangumiDBFilename)
	seedUpgradedBangumiDB(t, bgmPath)

	// Seed source Bangumi companion FTS at latest v4.
	ftsPath := filepath.Join(bgmDir, bangumiFTSFilename)
	seedUpgradedBangumiFTSDB(t, ftsPath)

	return oldSessionToken, oldAPIKey
}
func seedUpgradedBangumiDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sqlScript := `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL,
  PRIMARY KEY(term_key, subject_id)
);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
INSERT INTO bgm_subjects VALUES
  (1001, 1001, 1, 0, '⿁火のランタン', '鬼火灯笼', 'summary', 'Press', 'ENDED', '2020-01-01', 1, NULL, 7.5, 10, '["Fantasy"]', '["tag1"]', '[]', '[]', ''),
  (1002, 1001, 0, 0, '⿁火のランタン (1)', '鬼火灯笼 1', 'vol1', 'Press', 'ENDED', '2020-01-01', NULL, NULL, 7.5, 0, '[]', '[]', '[]', '[]', '9780000000001'),
  (1003, 1001, 1, 0, 'ｽﾀｰﾗｲﾄ星図', '星光星图', 'summary', 'Press', 'ONGOING', '2021-01-01', 1, NULL, 8.0, 5, '["SciFi"]', '["tag2"]', '[]', '[]', '');
INSERT INTO bgm_terms VALUES
  ('鬼火灯笼', 1001, 1),
  ('星光星图', 1003, 1);
INSERT INTO bgm_subject_relations VALUES (1001, 1003, 1002, 1);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE INDEX idx_bgm_subject_relations_src ON bgm_subject_relations(subject_id, relation_type, sort_order);
CREATE INDEX idx_bgm_subject_relations_rel ON bgm_subject_relations(relation_type, related_subject_id, subject_id);
INSERT INTO meta(key, value) VALUES
  ('dump_name', 'test-v6'),
  ('import_format_version', '6'),
  ('terms_schema_version', '6'),
  ('dump_created_at', '2025-01-01T00:00:00Z'),
  ('imported_at', '2025-01-01T00:00:00Z'),
  ('includes_nsfw', '1'),
  ('subject_count', '3'),
  ('tankobon_relation_count', '1');
`
	if _, err := db.Exec(sqlScript); err != nil {
		t.Fatalf("seed bangumi archive: %v", err)
	}
}
func seedUpgradedBangumiFTSDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO fts_meta(key, value) VALUES('fts_schema_version', '4'), ('source_sig', 'old-sig');
`); err != nil {
		t.Fatalf("seed bangumi FTS DB: %v", err)
	}
}
func waitForHealthNotUpgrading(ctx context.Context, client *http.Client, origin string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastBody string
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/health", nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			lastBody = string(body)
			if res.StatusCode == http.StatusOK {
				var payload struct {
					Status    string `json:"status"`
					Upgrading bool   `json:"upgrading"`
				}
				if json.Unmarshal(body, &payload) == nil && payload.Status == "ok" && !payload.Upgrading {
					return nil
				}
			}
			lastErr = fmt.Errorf("status=%d body=%s", res.StatusCode, lastBody)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for /health upgrading=false: %v", lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// seedPreV470LegacyMainDB builds a realistic pre-v4.7.0 historical backup database
// directly via raw SQL: legacy long IDs, NO short_id / sort_* / epub_layout_version
// columns, NO retained_user_records / book_thumbnails / kobo_devices tables, and
// NO short_id_v1_ready / series_sort_keys_v2 / book_version_v2_ready markers.
func seedPreV470LegacyMainDB(t *testing.T, dbPath string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := "2025-11-15T08:30:00Z"
	ddl := `
CREATE TABLE settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE users (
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
CREATE TABLE auth_admin (
  id INTEGER PRIMARY KEY CHECK(id = 1),
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE auth_sessions (
  token_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  username TEXT NOT NULL,
  remember INTEGER NOT NULL DEFAULT 0,
  user_agent TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE TABLE auth_api_keys (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  last_used_at TEXT
);
CREATE TABLE libraries (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  provider_type TEXT NOT NULL DEFAULT '115',
  root_cid TEXT NOT NULL UNIQUE,
  webdav_account_id TEXT NOT NULL DEFAULT '',
  root_path TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  one_shot INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  last_scan_started_at TEXT,
  last_scan_completed_at TEXT,
  last_scan_status TEXT NOT NULL DEFAULT 'never',
  last_scan_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE series (
  id TEXT PRIMARY KEY,
  library_id TEXT NOT NULL,
  cid TEXT NOT NULL,
  name TEXT NOT NULL,
  relative_path TEXT NOT NULL,
  one_shot INTEGER NOT NULL DEFAULT 0,
  file_modified_at TEXT,
  books_count INTEGER NOT NULL DEFAULT 0,
  latest_book_modified_at TEXT,
  latest_book_created_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  seen_scan_id TEXT NOT NULL,
  UNIQUE(library_id, cid),
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE TABLE books (
  id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  library_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  parent_cid TEXT NOT NULL,
  name TEXT NOT NULL,
  size INTEGER NOT NULL,
  pick_code TEXT NOT NULL,
  sha1 TEXT NOT NULL DEFAULT '',
  file_created_at TEXT,
  file_modified_at TEXT,
  number_sort REAL NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  seen_scan_id TEXT NOT NULL,
  UNIQUE(library_id, file_id),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE,
  FOREIGN KEY(library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE TABLE series_metadata (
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
  updated_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE TABLE series_tags (
  series_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  PRIMARY KEY(series_id, tag),
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE TABLE series_thumbnails (
  series_id TEXT PRIMARY KEY,
  source_book_id TEXT NOT NULL,
  source_version TEXT NOT NULL,
  path TEXT NOT NULL,
  media_type TEXT NOT NULL,
  width INTEGER NOT NULL,
  height INTEGER NOT NULL,
  size INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE,
  FOREIGN KEY(source_book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE TABLE zip_indexes (
  book_id TEXT PRIMARY KEY,
  version TEXT NOT NULL,
  page_count INTEGER NOT NULL,
  index_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE TABLE book_read_progress (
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
);
CREATE TABLE collections (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  name TEXT NOT NULL COLLATE NOCASE,
  ordered INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(user_id, name COLLATE NOCASE)
);
CREATE TABLE collection_series (
  collection_id TEXT NOT NULL,
  series_id TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY(collection_id, series_id),
  FOREIGN KEY(collection_id) REFERENCES collections(id) ON DELETE CASCADE,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
CREATE TABLE readlists (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  name TEXT NOT NULL COLLATE NOCASE,
  summary TEXT NOT NULL DEFAULT '',
  ordered INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(user_id, name COLLATE NOCASE)
);
CREATE TABLE readlist_books (
  readlist_id TEXT NOT NULL,
  book_id TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY(readlist_id, book_id),
  FOREIGN KEY(readlist_id) REFERENCES readlists(id) ON DELETE CASCADE,
  FOREIGN KEY(book_id) REFERENCES books(id) ON DELETE CASCADE
);
CREATE TABLE union_layers (
  union_library_id TEXT NOT NULL,
  member_library_id TEXT NOT NULL UNIQUE,
  priority INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY(union_library_id, member_library_id),
  FOREIGN KEY(union_library_id) REFERENCES libraries(id) ON DELETE CASCADE,
  FOREIGN KEY(member_library_id) REFERENCES libraries(id) ON DELETE CASCADE
);
CREATE TABLE union_series_sources (
  union_series_id TEXT NOT NULL,
  priority INTEGER NOT NULL,
  source_series_id TEXT NOT NULL,
  source_library_id TEXT NOT NULL,
  PRIMARY KEY(union_series_id, priority),
  FOREIGN KEY(union_series_id) REFERENCES series(id) ON DELETE CASCADE,
  FOREIGN KEY(source_series_id) REFERENCES series(id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE TABLE union_book_sources (
  union_book_id TEXT NOT NULL,
  priority INTEGER NOT NULL,
  source_book_id TEXT NOT NULL,
  source_library_id TEXT NOT NULL,
  source_size INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(union_book_id, priority),
  FOREIGN KEY(union_book_id) REFERENCES books(id) ON DELETE CASCADE,
  FOREIGN KEY(source_book_id) REFERENCES books(id) ON DELETE CASCADE
) WITHOUT ROWID;
`
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("create pre-v4.7.0 DDL: %v", err)
	}

	// Seed admin, secrets, 16 real series/books, 4 existing series_thumbnails, 6 zip_indexes,
	// 5 read progress rows (2 completed), 3 collection_series, 2 readlist_books, 4 series_tags.
	baseStmts := []struct {
		sql  string
		args []any
	}{
		{
			`INSERT INTO users(id, username, password_hash, role, enabled, all_libraries, allow_nsfw, show_nsfw, created_at, updated_at)
			 VALUES('admin', 'legacyadmin', '$argon2id$v=19$m=32768,t=2,p=2$REALREALREALREALREALAA$REALHASHREALHASHREALHASHREALHASHREALHASHAAA', 'admin', 1, 1, 1, 0, ?, ?)`,
			[]any{now, now},
		},
		{
			`INSERT INTO auth_admin(id, username, password_hash, created_at, updated_at)
			 VALUES(1, 'legacyadmin', '$argon2id$v=19$m=32768,t=2,p=2$REALREALREALREALREALAA$REALHASHREALHASHREALHASHREALHASHREALHASHAAA', ?, ?)`,
			[]any{now, now},
		},
		{
			`INSERT INTO settings(key, value, updated_at) VALUES
			 ('search_fts_series_version', 'v3', ?),
			 ('search_fts_books_version', 'v3', ?),
			 ('webhook_notify_url', 'https://hooks.example.test/legacy', ?),
			 ('auto_scan_enabled', 'true', ?)`,
			[]any{now, now, now, now},
		},
		{
			`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
			 VALUES('l_legacy_local', 'Legacy Local Vault', 'local', 'local:legacy_vault', '/legacy/vault', 1, ?, ?)`,
			[]any{now, now},
		},
		{
			`INSERT INTO collections(id, user_id, name, ordered, created_at, updated_at)
			 VALUES('col_legacy_1', 'admin', 'Legacy Favorites', 0, ?, ?)`,
			[]any{now, now},
		},
		{
			`INSERT INTO readlists(id, user_id, name, summary, ordered, created_at, updated_at)
			 VALUES('rl_legacy_1', 'admin', 'Legacy Queue', 'Queue', 1, ?, ?)`,
			[]any{now, now},
		},
	}
	for _, st := range baseStmts {
		if _, err := db.ExecContext(ctx, st.sql, st.args...); err != nil {
			t.Fatalf("seed pre-v4.7.0 base row (%s): %v", st.sql, err)
		}
	}

	for i := 1; i <= 16; i++ {
		sID := fmt.Sprintf("s_legacy_%03d", i)
		bID := fmt.Sprintf("b_legacy_%03d", i)
		cid := fmt.Sprintf("cid_legacy_%03d", i)
		fileID := fmt.Sprintf("local:legacy/Work_%03d/Vol01.cbz", i)
		mtime := fmt.Sprintf("2025-07-%02dT10:15:20.123456789Z", i)
		sha := fmt.Sprintf("a000000000000000000000000000000000000%03d", i)
		ver := fmt.Sprintf("%s:zip:%d:%s:%s", fileID, 4096+i*100, sha, mtime)
		if _, err := db.ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES(?, 'l_legacy_local', ?, ?, ?, 1, ?, ?, 'scan_legacy')`,
			sID, cid, fmt.Sprintf("Legacy Work %03d", i), fmt.Sprintf("Work_%03d", i), now, now,
		); err != nil {
			t.Fatalf("seed legacy series %d: %v", i, err)
		}
		if _, err := db.ExecContext(ctx, `
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id)
VALUES(?, ?, 'l_legacy_local', ?, ?, 'Vol01.cbz', ?, '', ?, ?, 1, ?, ?, 'scan_legacy')`,
			bID, sID, fileID, cid, 4096+i*100, sha, mtime, now, now,
		); err != nil {
			t.Fatalf("seed legacy book %d: %v", i, err)
		}
		if i <= 4 {
			if _, err := db.ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, created_at, updated_at)
VALUES(?, ?, ?, ?, 'image/png', 8, 8, 96, ?, ?)`,
				sID, bID, ver, fmt.Sprintf("%s.png", sID), now, now,
			); err != nil {
				t.Fatalf("seed legacy series_thumbnails %d: %v", i, err)
			}
		}
		if i <= 6 {
			if _, err := db.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id, version, page_count, index_json, created_at, updated_at)
VALUES(?, ?, 12, '[{"number":1,"name":"001.png","mediaType":"image/png"}]', ?, ?)`,
				bID, ver, now, now,
			); err != nil {
				t.Fatalf("seed legacy zip_indexes %d: %v", i, err)
			}
		}
		if i <= 5 {
			completed := 0
			var completedAt any
			if i <= 2 {
				completed = 1
				completedAt = now
			}
			if _, err := db.ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
VALUES('admin', ?, ?, ?, ?, ?, ?, ?)`,
				bID, sID, completed, i*3, now, completedAt, now,
			); err != nil {
				t.Fatalf("seed legacy progress %d: %v", i, err)
			}
		}
		if i <= 3 {
			if _, err := db.ExecContext(ctx, `
INSERT INTO collection_series(collection_id, series_id, position) VALUES('col_legacy_1', ?, ?)`, sID, i-1); err != nil {
				t.Fatalf("seed legacy collection_series %d: %v", i, err)
			}
		}
		if i <= 2 {
			if _, err := db.ExecContext(ctx, `
INSERT INTO readlist_books(readlist_id, book_id, position) VALUES('rl_legacy_1', ?, ?)`, bID, i-1); err != nil {
				t.Fatalf("seed legacy readlist_books %d: %v", i, err)
			}
		}
		if i <= 4 {
			if _, err := db.ExecContext(ctx, `
INSERT INTO series_tags(series_id, tag) VALUES(?, ?)`, sID, fmt.Sprintf("genre-%d", i)); err != nil {
				t.Fatalf("seed legacy series_tags %d: %v", i, err)
			}
		}
	}
}
