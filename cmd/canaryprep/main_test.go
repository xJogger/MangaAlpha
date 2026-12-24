package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/app"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/id"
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

func TestCanaryPrepEndToEndPrepareAuthUpgradeVerifyAndBackup(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src-data")
	dstDir := filepath.Join(root, "sandbox-data")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	oldSessionToken, oldAPIKey := seedRealisticSourceDataDir(t, srcDir)

	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	srcBgmPath := filepath.Join(srcDir, bangumiDirName, bangumiDBFilename)
	srcFTSPath := filepath.Join(srcDir, bangumiDirName, bangumiFTSFilename)

	// Record source file mtime + SHA-256 before prepare (backdate mtime by 2s so any
	// accidental touch is unambiguously caught even on coarse-grained filesystems).
	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	for _, p := range []string{srcMainPath, srcBgmPath, srcFTSPath} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}
	beforeMain := snapshotFile(t, srcMainPath)
	beforeBgm := snapshotFile(t, srcBgmPath)
	beforeFTS := snapshotFile(t, srcFTSPath)

	// 1. Run `canaryprep prepare`.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--synth-extmeta-rows", "200",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, prepErr.String())
	}

	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("parse prepare JSON: %v\nraw=%s", err, prepOut.String())
	}
	if !prepRep.SynthExtmeta || prepRep.SynthExtmetaRows != 200 {
		t.Fatalf("expected synthetic extmeta with 200 rows, got %+v", prepRep)
	}
	if !prepRep.Rollbacks.BangumiRelIdxDropped || prepRep.Rollbacks.BangumiTermsVersion != "5" ||
		!prepRep.Rollbacks.ShortIDReadyReset || !prepRep.Rollbacks.SeriesSortKeysV2Reset ||
		!prepRep.Rollbacks.BookVersionV2Reset {
		t.Fatalf("unexpected rollback summary: %+v", prepRep.Rollbacks)
	}

	// 2. Assert 0-byte write guarantee: source files' mtime & SHA-256 untouched.
	assertFileUnchanged(t, srcMainPath, beforeMain)
	assertFileUnchanged(t, srcBgmPath, beforeBgm)
	assertFileUnchanged(t, srcFTSPath, beforeFTS)

	// 3. Assert .canary_api_key permissions (0600) and non-empty format without trailing newline.
	keyBytes, err := os.ReadFile(prepRep.APIKeyPath)
	if err != nil {
		t.Fatalf("read .canary_api_key: %v", err)
	}
	rawCanaryKey := string(keyBytes)
	if !strings.HasPrefix(rawCanaryKey, "fk115_") || strings.ContainsAny(rawCanaryKey, "\r\n ") {
		t.Fatalf("unexpected canary API key format: %q", rawCanaryKey)
	}
	if runtime.GOOS != "windows" {
		keyInfo, err := os.Stat(prepRep.APIKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		if keyInfo.Mode().Perm() != 0o600 {
			t.Fatalf(".canary_api_key mode = %o, want 0600", keyInfo.Mode().Perm())
		}
	}
	if strings.Contains(prepOut.String(), rawCanaryKey) {
		t.Fatal("prepare JSON stdout must never leak plaintext API key")
	}

	// 4. Verify sanitization & time-machine rollbacks directly in sandbox DBs.
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	checkDB, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	assertCountZero := func(table string) {
		t.Helper()
		var n int
		if err := checkDB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("expected %s count == 0, got %d (err=%v)", table, n, err)
		}
	}
	assertCountZero("provider_accounts")
	assertCountZero("auth_sessions")
	assertCountZero("downurl_cache")
	assertCountZero("archive_passwords")
	assertCountZero("archive_password_bindings")
	assertCountZero("kobo_device_dismissed_items")

	// All real source Kobo rows must be wiped, leaving only sentinel S5.
	for _, tc := range []struct {
		query string
		want  int
	}{
		{`SELECT COUNT(*) FROM kobo_devices WHERE (id < 'canary_fossil_' OR id >= 'canary_fossil` + "`" + `')`, 0},
		{`SELECT COUNT(*) FROM kobo_device_entitlements WHERE (device_id < 'canary_fossil_' OR device_id >= 'canary_fossil` + "`" + `')`, 0},
		{`SELECT COUNT(*) FROM kobo_devices WHERE id = '` + canaryFossilKoboDevID + `'`, 1},
		{`SELECT COUNT(*) FROM kobo_device_entitlements WHERE device_id = '` + canaryFossilKoboDevID + `' AND is_removed = 0`, 1},
	} {
		var n int
		if err := checkDB.QueryRow(tc.query).Scan(&n); err != nil || n != tc.want {
			t.Fatalf("query %q = %d (err=%v), want %d", tc.query, n, err, tc.want)
		}
	}

	// Sandbox admin must have full visibility (allow_nsfw=1, show_nsfw=1, all_libraries=1, 0 hidden libraries).
	var allowNSFW, showNSFW, allLibs, hiddenCnt int
	if err := checkDB.QueryRow(`SELECT allow_nsfw, show_nsfw, all_libraries FROM users WHERE id = 'admin'`).Scan(&allowNSFW, &showNSFW, &allLibs); err != nil {
		t.Fatal(err)
	}
	if err := checkDB.QueryRow(`SELECT COUNT(*) FROM user_hidden_libraries WHERE user_id = 'admin'`).Scan(&hiddenCnt); err != nil {
		t.Fatal(err)
	}
	if allowNSFW != 1 || showNSFW != 1 || allLibs != 1 || hiddenCnt != 0 {
		t.Fatalf("sandbox admin visibility = (allow=%d, show=%d, all=%d, hidden=%d), want (1, 1, 1, 0)",
			allowNSFW, showNSFW, allLibs, hiddenCnt)
	}

	// Foreign key check must remain completely clean after deleting sanitized tables.
	fkRows, err := checkDB.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer fkRows.Close()
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = fkRows.Close()
	if fkViolations != 0 {
		t.Fatalf("expected 0 foreign_key_check violations after sanitization, got %d", fkViolations)
	}

	var davURL, davUser, davPass string
	if err := checkDB.QueryRow(`SELECT base_url, username, password FROM webdav_accounts WHERE id = 'dav-1'`).Scan(&davURL, &davUser, &davPass); err != nil {
		t.Fatal(err)
	}
	if davURL != "http://127.0.0.1:1/disabled" || davUser != "" || davPass != "" {
		t.Fatalf("webdav_accounts not sanitized: url=%q user=%q pass=%q", davURL, davUser, davPass)
	}

	var trEnabled int
	var trAccess, trRefresh string
	if err := checkDB.QueryRow(`SELECT enabled, access_token, refresh_token FROM user_bangumi_trackers WHERE user_id = 'admin'`).Scan(&trEnabled, &trAccess, &trRefresh); err != nil {
		t.Fatal(err)
	}
	if trEnabled != 0 || trAccess != "" || trRefresh != "" {
		t.Fatalf("user_bangumi_trackers not sanitized: enabled=%d access=%q refresh=%q", trEnabled, trAccess, trRefresh)
	}

	var schedEnabled, sweepRem, sweepLocal, sweepRemote, watchEnabled, repoEnabled int
	_ = checkDB.QueryRow(`SELECT enabled FROM library_schedules WHERE library_id = 'lib-1'`).Scan(&schedEnabled)
	_ = checkDB.QueryRow(`SELECT remembered, extract_local_cover, extract_remote_cover FROM library_sweep_prefs WHERE library_id = 'lib-1'`).Scan(&sweepRem, &sweepLocal, &sweepRemote)
	_ = checkDB.QueryRow(`SELECT watch_enabled FROM libraries WHERE id = 'lib-1'`).Scan(&watchEnabled)
	_ = checkDB.QueryRow(`SELECT enabled FROM metadata_repos WHERE id = 'repo-1'`).Scan(&repoEnabled)
	if schedEnabled != 0 || sweepRem != 0 || sweepLocal != 0 || sweepRemote != 0 || watchEnabled != 0 || repoEnabled != 0 {
		t.Fatalf("schedules/sweep/watch/repo not neutered: sched=%d sweep=(%d,%d,%d) watch=%d repo=%d",
			schedEnabled, sweepRem, sweepLocal, sweepRemote, watchEnabled, repoEnabled)
	}

	updCheck, _ := queryKV(ctx, checkDB, "settings", "key", "value", "update_check_enabled")
	if updCheck != "false" {
		t.Fatalf("update_check_enabled = %q, want false", updCheck)
	}
	koboAutoPreconv, _ := queryKV(ctx, checkDB, "settings", "key", "value", "kobo_auto_preconvert_enabled")
	if koboAutoPreconv != "false" {
		t.Fatalf("kobo_auto_preconvert_enabled = %q, want false", koboAutoPreconv)
	}
	for _, deletedKey := range []string{
		"listen_port", "kobo_base_url", "kobo_compat_host",
		"bangumi_archive_schedule_json", "bangumi_proxy_url",
		"cd2_watch_config", "cd2_watch_token_secret", "feedback_code_secret",
		shortIDReadySettingKey, seriesSortKeysV2SettingKey, bookVersionV2SettingKey,
	} {
		v, _ := queryKV(ctx, checkDB, "settings", "key", "value", deletedKey)
		if v != "" {
			t.Fatalf("expected setting %s deleted, got %q", deletedKey, v)
		}
	}
	sv, _ := queryKV(ctx, checkDB, "settings", "key", "value", "search_fts_series_version")
	bv, _ := queryKV(ctx, checkDB, "settings", "key", "value", "search_fts_books_version")
	if sv != "v3" || bv != "v3" {
		t.Fatalf("main FTS versions = (%q, %q), want (v3, v3)", sv, bv)
	}
	_ = checkDB.Close()

	// Verify Bangumi reverse relation index was truly dropped and versions rolled back.
	dstBgmPath := filepath.Join(dstDir, bangumiDirName, bangumiDBFilename)
	bgmDB, err := openReadOnlySQLite(dstBgmPath)
	if err != nil {
		t.Fatal(err)
	}
	var revIdxCount int
	if err := bgmDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, bangumiRelReverseIndex).Scan(&revIdxCount); err != nil || revIdxCount != 0 {
		t.Fatalf("expected %s dropped, got count=%d err=%v", bangumiRelReverseIndex, revIdxCount, err)
	}
	termsVer, _ := queryKV(ctx, bgmDB, "meta", "key", "value", "terms_schema_version")
	if termsVer != "5" {
		t.Fatalf("bangumi terms_schema_version = %q, want 5", termsVer)
	}
	_ = bgmDB.Close()

	// 5. `canaryprep verify --expect-upgraded` MUST FAIL before server upgrades!
	var verifyBeforeOut, verifyBeforeErr bytes.Buffer
	errBefore := run(ctx, []string{"verify", "--data-dir", dstDir, "--expect-upgraded"}, &verifyBeforeOut, &verifyBeforeErr)
	if errBefore == nil {
		t.Fatalf("expected verify --expect-upgraded to FAIL before upgrade, but it passed:\n%s", verifyBeforeOut.String())
	}
	var beforeRep verifyReport
	if err := json.Unmarshal(verifyBeforeOut.Bytes(), &beforeRep); err != nil {
		t.Fatalf("decode pre-upgrade verify JSON: %v\nraw=%s", err, verifyBeforeOut.String())
	}
	if beforeRep.Passed || len(beforeRep.Failures) < 7 {
		t.Fatalf("expected multiple version/index/short_id failures before upgrade, got %+v", beforeRep)
	}
	for tbl, wantMin := range map[string]int64{
		"libraries":   3, // lib-1 + canary_fossil local + union
		"series":      3, // ser-1 + canary_fossil local + union
		"books":       7, // book-1 + S1/S2/S3 + S4 union mappings
		"collections": 2, // col-1 + S5 collection
		"readlists":   2, // rl-1 + S5 readlist
	} {
		if beforeRep.EmptyShortIDCounts[tbl] != wantMin {
			t.Fatalf("pre-upgrade emptyShortIdCounts[%s] = %d, want %d (report=%+v)", tbl, beforeRep.EmptyShortIDCounts[tbl], wantMin, beforeRep)
		}
	}

	prepReportPath := filepath.Join(root, "prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatalf("write prepare-report.json: %v", err)
	}

	// 6. Boot real MangaAlpha app against sandbox, verify `.canary_api_key` authenticates
	// through real HTTP middleware (and old tokens are rejected), and let async upgrades finish.
	bootStart := time.Now()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dstDir,
		Logger:  logger,
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          10 * time.Millisecond,
			FTSStartDelay:           10 * time.Millisecond,
			GalleryMaintenanceDelay: 10 * time.Millisecond,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New on sandbox failed: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start on sandbox failed: %v", err)
	}
	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}

	resp, err := httpClient.Get(origin + "/health")
	if err != nil {
		_ = a.Close()
		t.Fatalf("GET /health failed: %v", err)
	}
	healthBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = a.Close()
		t.Fatalf("GET /health status = %d, want 200 (body=%s)", resp.StatusCode, string(healthBody))
	}
	var initialHealth struct {
		Status    string `json:"status"`
		Upgrading bool   `json:"upgrading"`
	}
	if err := json.Unmarshal(healthBody, &initialHealth); err != nil || initialHealth.Status != "ok" {
		_ = a.Close()
		t.Fatalf("GET /health unexpected payload: err=%v body=%s", err, string(healthBody))
	}
	if bootElapsed := time.Since(bootStart); bootElapsed > 5*time.Second {
		_ = a.Close()
		t.Fatalf("sandbox boot took %v (> 5s)", bootElapsed)
	}

	// Wait for UpgradeMaintenanceGate to finish (/health JSON upgrading == false)
	// before exercising authenticated admin APIs.
	if err := waitForHealthNotUpgrading(ctx, httpClient, origin, 30*time.Second); err != nil {
		_ = a.Close()
		t.Fatal(err)
	}

	// Wait for all multi-DB background upgrades (including Bangumi companion FTS) to converge.
	deadline := time.Now().Add(30 * time.Second)
	var liveVerifyRep verifyReport
	for {
		var pollOut, pollErr bytes.Buffer
		if run(ctx, []string{"verify", "--data-dir", dstDir, "--expect-upgraded", "--prepare-report", prepReportPath}, &pollOut, &pollErr) == nil {
			if err := json.Unmarshal(pollOut.Bytes(), &liveVerifyRep); err != nil {
				_ = a.Close()
				t.Fatalf("decode live verify JSON: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			_ = a.Close()
			t.Fatalf("timed out waiting for sandbox background upgrades to converge; last verify output:\n%s", pollOut.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Probe EVERY resolved sentinel/sampled thumbnail via real HTTP (WITHOUT placeholder=1)
	// and verify 200 OK with valid non-placeholder image bytes.
	if liveVerifyRep.ConservationAudit == nil || len(liveVerifyRep.ConservationAudit.ResolvedSampledThumbnails) == 0 {
		_ = a.Close()
		t.Fatalf("expected non-empty resolvedSampledThumbnails, got %+v", liveVerifyRep.ConservationAudit)
	}
	for _, thumb := range liveVerifyRep.ConservationAudit.ResolvedSampledThumbnails {
		var ep string
		switch thumb.Kind {
		case "series":
			ep = origin + "/api/v1/series/" + thumb.PublicID + "/thumbnail"
		case "book":
			ep = origin + "/api/v1/books/" + thumb.PublicID + "/thumbnail"
		default:
			_ = a.Close()
			t.Fatalf("unexpected thumbnail kind %q", thumb.Kind)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
		req.Header.Set("X-API-Key", rawCanaryKey)
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s failed: %v", ep, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			_ = a.Close()
			t.Fatalf("GET %s (%s %s) = %d, want 200 (body=%q)", ep, thumb.Kind, thumb.InternalID, res.StatusCode, string(body))
		}
		if int64(len(body)) < thumb.ExpectedMinBytes {
			_ = a.Close()
			t.Fatalf("GET %s returned %d bytes, want >= %d", ep, len(body), thumb.ExpectedMinBytes)
		}
		img, _, decErr := image.Decode(bytes.NewReader(body))
		if decErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s returned invalid image: %v", ep, decErr)
		}
		if thumb.IsSentinel {
			_, _, _, alpha := img.At(0, 0).RGBA()
			if alpha != 0xffff {
				_ = a.Close()
				t.Fatalf("sentinel thumbnail %s returned transparent pixel alpha=%x, want opaque 0xffff", ep, alpha)
			}
		}
	}

	// Verify `.canary_api_key` works via BOTH X-API-Key and Authorization: Bearer on admin API.
	for _, hdr := range [][2]string{
		{"X-API-Key", rawCanaryKey},
		{"Authorization", "Bearer " + rawCanaryKey},
	} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/admin/api/status", nil)
		req.Header.Set(hdr[0], hdr[1])
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			_ = a.Close()
			t.Fatalf("GET /admin/api/status with %s failed: %v", hdr[0], reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			_ = a.Close()
			t.Fatalf("canary API key auth via %s returned %d, want 200 (body=%s)", hdr[0], res.StatusCode, string(body))
		}
	}

	// Verify old session cookie and old source API key are rejected.
	for _, tc := range []struct {
		name string
		hdr  string
		val  string
	}{
		{"old_session", "X-Auth-Token", oldSessionToken},
		{"old_api_key", "X-API-Key", oldAPIKey},
		{"bogus_key", "X-API-Key", "fk115_invalid_key"},
	} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/admin/api/status", nil)
		req.Header.Set(tc.hdr, tc.val)
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			_ = a.Close()
			t.Fatalf("%s request error: %v", tc.name, reqErr)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			_ = a.Close()
			t.Fatalf("%s returned %d, want 401", tc.name, res.StatusCode)
		}
	}

	// Graceful shutdown.
	shutCtx, cancelShut := context.WithTimeout(ctx, 10*time.Second)
	defer cancelShut()
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	select {
	case srvErr := <-errCh:
		if srvErr != nil {
			t.Fatalf("server exited with error: %v", srvErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server exit channel")
	}

	// 7. Authoritative post-shutdown `canaryprep verify --expect-upgraded --prepare-report` MUST PASS!
	var verifyAfterOut, verifyAfterErr bytes.Buffer
	if err := run(ctx, []string{"verify", "--data-dir", dstDir, "--expect-upgraded", "--prepare-report", prepReportPath}, &verifyAfterOut, &verifyAfterErr); err != nil {
		t.Fatalf("verify --expect-upgraded --prepare-report failed after upgrade: %v\nstdout=%s\nstderr=%s",
			err, verifyAfterOut.String(), verifyAfterErr.String())
	}
	var afterRep verifyReport
	if err := json.Unmarshal(verifyAfterOut.Bytes(), &afterRep); err != nil {
		t.Fatalf("decode post-upgrade verify JSON: %v", err)
	}
	if !afterRep.Passed ||
		afterRep.ConservationAudit == nil ||
		!afterRep.ConservationAudit.Passed ||
		!afterRep.ConservationAudit.SentinelsVerified ||
		afterRep.MainFTSSeriesVer != "v4" ||
		afterRep.MainFTSBooksVer != "v4" ||
		afterRep.ShortIDReady != "1" ||
		afterRep.SeriesSortKeysV2 != "1" ||
		afterRep.BookVersionV2Ready != "1" ||
		afterRep.BangumiTermsVersion != "6" ||
		!afterRep.BangumiRelRevIndex ||
		!afterRep.BangumiFTSDB.Present ||
		afterRep.BangumiFTSVersion != "4" ||
		!strings.Contains(afterRep.BangumiFTSSourceSig, "|t6|") ||
		len(afterRep.Sidecars) != 1 ||
		afterRep.Sidecars[0].CJKIndexVersion != "2" {
		t.Fatalf("unexpected post-upgrade verify report: %+v", afterRep)
	}
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		cnt, ok := afterRep.EmptyShortIDCounts[tbl]
		if !ok || cnt != 0 {
			t.Fatalf("post-upgrade emptyShortIdCounts[%s] = (%d, present=%v), want (0, true)", tbl, cnt, ok)
		}
	}

	// Verify dirty Unicode entry inside synthetic sidecar was truly repaired (Kangxi ⿁/⿓ -> 鬼/龙).
	sidecarStore, err := extmeta.OpenSidecarStore(
		synthSourceID,
		filepath.Join(dstDir, extmetaDirName, "synth", "upstream.sqlite"),
		afterRep.Sidecars[0].Path,
		extmeta.SchemaGalleryV1,
	)
	if err != nil {
		t.Fatalf("open upgraded sidecar: %v", err)
	}
	defer sidecarStore.Close()
	hits, err := sidecarStore.SearchByTitle(ctx, "鬼火", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected repaired Kangxi entry to match FTS query 鬼火, got hits=%+v err=%v", hits, err)
	}

	// 8. Test `canaryprep backup` on main DB and verify quick_check == ok + source untouched.
	backupDst := filepath.Join(root, "backups", "main-hot.db")
	beforeBackupSrc := snapshotFile(t, dstMainPath)
	var bkOut, bkErr bytes.Buffer
	if err := run(ctx, []string{"backup", "--src-db", dstMainPath, "--dst-db", backupDst}, &bkOut, &bkErr); err != nil {
		t.Fatalf("backup failed: %v\nstderr=%s", err, bkErr.String())
	}
	var bkRep backupReport
	if err := json.Unmarshal(bkOut.Bytes(), &bkRep); err != nil {
		t.Fatalf("parse backup JSON: %v", err)
	}
	if !bkRep.Passed || !isQuickCheckOK(bkRep.QuickCheck) || bkRep.DstBytes <= 0 {
		t.Fatalf("unexpected backup report: %+v", bkRep)
	}
	assertFileUnchanged(t, dstMainPath, beforeBackupSrc)
}

func TestCanaryPrepClonesEligibleExtmetaAndDisablesOversizeOrMissing(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(filepath.Join(srcDir, extmetaDirName), 0o700); err != nil {
		t.Fatal(err)
	}

	// Create source main DB without admin user (also tests auto-creating canaryadmin).
	store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create 1 small eligible extmeta source and 1 oversize source (tested by lowering threshold).
	smallUp := filepath.Join(srcDir, extmetaDirName, "src_small.sqlite")
	smallIdx := filepath.Join(srcDir, extmetaDirName, "src_small.index.db")
	if _, err := generateSynthGalleryV1AndLegacySidecar(ctx, smallUp, smallIdx, 20); err != nil {
		t.Fatal(err)
	}
	// Mark source smallIdx as v2 so prepare must roll it back to v1.
	scRW, err := openReadWriteSQLite(smallIdx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
		t.Fatal(err)
	}
	_ = scRW.Close()

	bigUp := filepath.Join(srcDir, extmetaDirName, "src_big.sqlite")
	bigIdx := filepath.Join(srcDir, extmetaDirName, "src_big.index.db")
	if _, err := generateSynthGalleryV1AndLegacySidecar(ctx, bigUp, bigIdx, 500); err != nil {
		t.Fatal(err)
	}
	smallUpInfo, _ := os.Stat(smallUp)
	smallIdxInfo, _ := os.Stat(smallIdx)
	bigUpInfo, _ := os.Stat(bigUp)

	// Set temporary threshold strictly between small and big files.
	origLimit := maxCloneExtmetaSize
	threshold := max(smallUpInfo.Size(), smallIdxInfo.Size()) + 1024
	if bigUpInfo.Size() <= threshold {
		t.Fatalf("expected big upstream (%d) > threshold (%d)", bigUpInfo.Size(), threshold)
	}
	maxCloneExtmetaSize = threshold
	t.Cleanup(func() { maxCloneExtmetaSize = origLimit })

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, rec := range []struct {
		id, up, idx string
	}{
		{"src_small", smallUp, smallIdx},
		{"src_big", bigUp, bigIdx},
		{"src_missing", filepath.Join(srcDir, extmetaDirName, "missing.sqlite"), filepath.Join(srcDir, extmetaDirName, "missing.index.db")},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO metadata_sources(
  id, kind, schema_type, name, local_path, sidecar_path,
  auto_update, online_enabled, enabled, ready, entry_count, created_at, updated_at
) VALUES(?, 'offline_sqlite', 'gallery_v1', ?, ?, ?, 'weekly', 1, 1, 1, 20, ?, ?)`,
			rec.id, rec.id, rec.up, rec.idx, now, now,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir}, &out, &errBuf); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, errBuf.String())
	}
	var rep prepareReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SynthExtmeta {
		t.Fatalf("expected existing eligible sidecar to be cloned instead of synthesizing: %+v", rep)
	}

	db, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Check src_small was cloned & rewritten into sandbox and rolled back to v1.
	var enabled, ready int
	var lp, sp, autoUp string
	if err := db.QueryRow(`SELECT enabled, ready, local_path, sidecar_path, auto_update FROM metadata_sources WHERE id = 'src_small'`).
		Scan(&enabled, &ready, &lp, &sp, &autoUp); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 || ready != 1 || autoUp != "manual" || !strings.HasPrefix(lp, rep.DstDataDir) || !strings.HasPrefix(sp, rep.DstDataDir) {
		t.Fatalf("src_small not properly cloned/rewritten: enabled=%d ready=%d auto=%q lp=%q sp=%q", enabled, ready, autoUp, lp, sp)
	}
	scCheck, err := openReadOnlySQLite(sp)
	if err != nil {
		t.Fatal(err)
	}
	cjkVer, _ := queryKV(ctx, scCheck, "ext_meta", "key", "value", "cjk_index_version")
	_ = scCheck.Close()
	if cjkVer != "1" {
		t.Fatalf("cloned sidecar cjk_index_version = %q, want 1", cjkVer)
	}

	// Check src_big and src_missing were safely disabled.
	for _, disabledID := range []string{"src_big", "src_missing"} {
		var en, rdy int
		if err := db.QueryRow(`SELECT enabled, ready FROM metadata_sources WHERE id = ?`, disabledID).Scan(&en, &rdy); err != nil {
			t.Fatal(err)
		}
		if en != 0 || rdy != 0 {
			t.Fatalf("expected %s disabled (enabled=0, ready=0), got (%d, %d)", disabledID, en, rdy)
		}
	}

	// Check unclaimed source got a valid admin user & API key.
	keyBytes, err := os.ReadFile(rep.APIKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := database.OpenWithOptions(filepath.Join(dstDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	keyRec, ok, err := reopened.ValidateAPIKey(ctx, string(keyBytes))
	if err != nil || !ok || keyRec.UserID != database.PrimaryAdminUserID {
		t.Fatalf("ValidateAPIKey failed on auto-created admin: ok=%v rec=%+v err=%v", ok, keyRec, err)
	}
}

func TestCanaryPrepSurgicalPatchPathAndPerformance(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	// Resolve symlinks on tmp so extmeta.checkedLocalFile accepts LocalPath on all OSes.
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}

	// Use 100,001 rows (> sidecarSurgicalPatchThreshold = 100,000) to verify both
	// single-transaction generation speed and that extmeta.NewManager exercises
	// patchGalleryV1SidecarUnicode (surgical patch) without falling back to full rebuild.
	const rows = 100001
	store, err := database.OpenWithOptions(filepath.Join(tmp, mainDBFilename), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	upPath := filepath.Join(tmp, extmetaDirName, "synth", "upstream.sqlite")
	scPath := filepath.Join(tmp, extmetaDirName, synthSourceID+".index.db")
	genStart := time.Now()
	upSize, err := generateSynthGalleryV1AndLegacySidecar(ctx, upPath, scPath, rows)
	genElapsed := time.Since(genStart)
	if err != nil {
		t.Fatalf("generate %d rows: %v", rows, err)
	}
	if upSize <= 0 {
		t.Fatalf("expected positive upstream size, got %d", upSize)
	}
	t.Logf("generated %d gallery_v1 upstream + legacy v1 sidecar rows in %s (upstream=%d bytes)",
		rows, genElapsed.Round(time.Millisecond), upSize)

	for _, tc := range []struct {
		path  string
		table string
	}{
		{upPath, "gallery"},
		{scPath, "ext_entries"},
	} {
		db, err := openReadOnlySQLite(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		var cnt int
		if err := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, tc.table)).Scan(&cnt); err != nil || cnt != rows {
			_ = db.Close()
			t.Fatalf("%s.%s count = %d (err=%v), want %d", tc.path, tc.table, cnt, err, rows)
		}
		qc, qcErr := runQuickCheck(ctx, db)
		_ = db.Close()
		if qcErr != nil || !isQuickCheckOK(qc) {
			t.Fatalf("%s quick_check failed: %v %v", tc.path, qc, qcErr)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, upPath, scPath, rows, upSize, now); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	mgr, err := extmeta.NewManager(store, nil, nil, tmp, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}

	// Wait for background surgical patch to complete.
	deadline := time.Now().Add(60 * time.Second)
	for {
		scDB, oErr := openReadOnlySQLite(scPath)
		if oErr == nil {
			ver, _ := queryKV(ctx, scDB, "ext_meta", "key", "value", "cjk_index_version")
			_ = scDB.Close()
			if ver == targetCJKIndexVersion {
				break
			}
		}
		if time.Now().After(deadline) {
			mgr.Close()
			t.Fatalf("timed out waiting for surgical patch; logs:\n%s", logBuf.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	mgr.Close()

	logs := logBuf.String()
	if !strings.Contains(logs, "gallery sidecar unicode surgical patch completed") {
		t.Fatalf("expected surgical patch completion log (no fallback), got logs:\n%s", logs)
	}
	if strings.Contains(logs, "falling back to full rebuild") {
		t.Fatalf("surgical patch unexpectedly fell back to full rebuild! logs:\n%s", logs)
	}

	// Verify all 5 dirty entries (including appended lone Kangxi radical) are searchable via FTS5.
	sidecar, err := extmeta.OpenSidecarStore(synthSourceID, upPath, scPath, extmeta.SchemaGalleryV1)
	if err != nil {
		t.Fatal(err)
	}
	defer sidecar.Close()
	for _, query := range []string{"鬼火", "スターライト", "あおぞら星図", "Lumière", "龙鱼"} {
		hits, err := sidecar.SearchByTitle(ctx, query, 5)
		if err != nil || len(hits) == 0 {
			t.Fatalf("repaired sidecar FTS missed %q: hits=%+v err=%v", query, hits, err)
		}
	}
}

func TestCanaryPrepBackupActiveWALAndSafetyGuards(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()

	// Create an active WAL database with uncheckpointed writes still open on writer handle.
	srcDBPath := filepath.Join(root, "live.db")
	writer, err := sql.Open("sqlite", database.SQLiteFileURI(srcDBPath, "mode=rwc&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	if _, err := writer.ExecContext(ctx, `
CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT NOT NULL);
INSERT INTO items(id, val) VALUES (1, 'alpha'), (2, 'beta');
`); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(srcDBPath, past, past); err != nil {
		t.Fatal(err)
	}
	beforeSrc := snapshotFile(t, srcDBPath)

	dstDBPath := filepath.Join(root, "hot-backup.db")
	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{"backup", "--src-db", srcDBPath, "--dst-db", dstDBPath}, &out, &errBuf); err != nil {
		t.Fatalf("backup on active WAL DB failed: %v\nstderr=%s", err, errBuf.String())
	}
	assertFileUnchanged(t, srcDBPath, beforeSrc)

	bkDB, err := openReadOnlySQLite(dstDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bkDB.Close()
	var cnt int
	if err := bkDB.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&cnt); err != nil || cnt != 2 {
		t.Fatalf("backup missing committed WAL rows: count=%d err=%v", cnt, err)
	}

	// Safety guard: backup refuses src, src-wal, src-shm, and src-journal.
	for _, badBackupDst := range []string{
		srcDBPath,
		srcDBPath + "-wal",
		srcDBPath + "-shm",
		srcDBPath + "-journal",
	} {
		out.Reset()
		errBuf.Reset()
		if err := run(ctx, []string{"backup", "--src-db", srcDBPath, "--dst-db", badBackupDst}, &out, &errBuf); err == nil {
			t.Fatalf("expected backup with forbidden dst %s to fail", badBackupDst)
		}
	}

	// Safety guard: prepare refuses dst == src, dst inside src (WITHOUT creating dirs!),
	// dst as parent/ancestor of src, and symlinked dst pointing into src.
	srcDir := filepath.Join(root, "parent", "src")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedDst := filepath.Join(srcDir, "nested", "deep")
	parentDst := filepath.Join(root, "parent")
	badDsts := []string{srcDir, nestedDst, parentDst, root}
	if runtime.GOOS != "windows" {
		linkToSrc := filepath.Join(root, "link-to-src")
		if err := os.Symlink(srcDir, linkToSrc); err == nil {
			badDsts = append(badDsts, linkToSrc, filepath.Join(linkToSrc, "via-link"))
		}
	}
	for _, badDst := range badDsts {
		out.Reset()
		errBuf.Reset()
		if err := run(ctx, []string{"prepare", "--src-data-dir", srcDir, "--dst-data-dir", badDst}, &out, &errBuf); err == nil {
			t.Fatalf("expected prepare with bad dst %s to fail", badDst)
		}
	}
	// Verify zero-pollution guarantee: nested directories inside srcDir were NEVER created.
	for _, polluted := range []string{
		filepath.Join(srcDir, "nested"),
		filepath.Join(srcDir, "via-link"),
	} {
		if _, err := os.Stat(polluted); !os.IsNotExist(err) {
			t.Fatalf("rejected prepare polluted source directory by creating %s (stat err=%v)", polluted, err)
		}
	}
}

func TestCanaryPrepVerifyRejectsMissingOrStaleBangumiFTS(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dataDir := filepath.Join(root, "sandbox")
	bgmDir := filepath.Join(dataDir, bangumiDirName)
	extDir := filepath.Join(dataDir, extmetaDirName)
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a fully upgraded main DB + v2 sidecar + v6 Bangumi archive.
	store, err := database.OpenWithOptions(filepath.Join(dataDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES
  ('search_fts_series_version', 'v4', ?),
  ('search_fts_books_version', 'v4', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, now, now); err != nil {
		t.Fatal(err)
	}
	upPath := filepath.Join(extDir, "synth", "upstream.sqlite")
	scPath := filepath.Join(extDir, synthSourceID+".index.db")
	upSize, err := generateSynthGalleryV1AndLegacySidecar(ctx, upPath, scPath, 10)
	if err != nil {
		t.Fatal(err)
	}
	scRW, err := openReadWriteSQLite(scPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
		t.Fatal(err)
	}
	_ = scRW.Close()
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, upPath, scPath, 10, upSize, now); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	seedUpgradedBangumiDB(t, filepath.Join(bgmDir, bangumiDBFilename))

	// Case 1: bangumi-archive.fts.db is missing while bgm_subjects is non-empty -> MUST FAIL.
	var out, errBuf bytes.Buffer
	err = run(ctx, []string{"verify", "--data-dir", dataDir, "--expect-upgraded"}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected verify --expect-upgraded to FAIL when bangumi-archive.fts.db is missing, stdout=%s", out.String())
	}
	var rep1 verifyReport
	if decErr := json.Unmarshal(out.Bytes(), &rep1); decErr != nil {
		t.Fatalf("decode verify JSON: %v", decErr)
	}
	foundMissing := false
	for _, f := range rep1.Failures {
		if strings.HasPrefix(f, "bangumi_fts_missing:") {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("expected bangumi_fts_missing failure, got %+v", rep1.Failures)
	}

	// Case 2: bangumi-archive.fts.db exists with fts_schema_version='4' but stale source_sig '|t5|' -> MUST FAIL.
	ftsPath := filepath.Join(bgmDir, bangumiFTSFilename)
	ftsDB, err := sql.Open("sqlite", database.SQLiteFileURI(ftsPath, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftsDB.ExecContext(ctx, `
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO fts_meta(key, value) VALUES
  ('fts_schema_version', '4'),
  ('source_sig', 'test-v6|2025-01-01T00:00:00Z|3|t5|d12345678');`); err != nil {
		_ = ftsDB.Close()
		t.Fatal(err)
	}
	_ = ftsDB.Close()

	out.Reset()
	errBuf.Reset()
	err = run(ctx, []string{"verify", "--data-dir", dataDir, "--expect-upgraded"}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected verify --expect-upgraded to FAIL on stale |t5| source_sig, stdout=%s", out.String())
	}
	var rep2 verifyReport
	if decErr := json.Unmarshal(out.Bytes(), &rep2); decErr != nil {
		t.Fatalf("decode verify JSON: %v", decErr)
	}
	foundSigMismatch := false
	for _, f := range rep2.Failures {
		if strings.HasPrefix(f, "bangumi_fts_source_sig_mismatch:") {
			foundSigMismatch = true
		}
	}
	if !foundSigMismatch {
		t.Fatalf("expected bangumi_fts_source_sig_mismatch failure, got %+v", rep2.Failures)
	}

	// Case 3: update source_sig to '|t6|' -> verify --expect-upgraded MUST PASS.
	ftsRW, err := openReadWriteSQLite(ftsPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftsRW.ExecContext(ctx, `UPDATE fts_meta SET value = 'test-v6|2025-01-01T00:00:00Z|3|t6|d12345678' WHERE key = 'source_sig'`); err != nil {
		_ = ftsRW.Close()
		t.Fatal(err)
	}
	_ = ftsRW.Close()

	out.Reset()
	errBuf.Reset()
	if err := run(ctx, []string{"verify", "--data-dir", dataDir, "--expect-upgraded"}, &out, &errBuf); err != nil {
		t.Fatalf("expected verify --expect-upgraded to PASS with |t6| source_sig: %v\nstdout=%s", err, out.String())
	}
}

func TestCanaryPrepLegacyBangumiAutoUpgradeSuppressedAndDefaultSynthRows(t *testing.T) {
	if defaultSynthExtmetaRows != 100001 {
		t.Fatalf("defaultSynthExtmetaRows = %d, want 100001 (> 100000 surgical patch threshold)", defaultSynthExtmetaRows)
	}
	var usage bytes.Buffer
	printUsage(&usage)
	if !strings.Contains(usage.String(), "--synth-extmeta-rows 100001") {
		t.Fatalf("usage missing --synth-extmeta-rows 100001:\n%s", usage.String())
	}

	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		dumpName string
		created  string
		digest   string
		wantSig  string
	}{
		{
			name:     "with_dump_metadata",
			dumpName: "legacy-v5-dump",
			created:  "2024-06-01T00:00:00Z",
			digest:   "sha256:abcdef",
			wantSig:  "legacy-v5-dump|2024-06-01T00:00:00Z|sha256:abcdef",
		},
		{
			name:     "empty_dump_metadata_fallback",
			dumpName: "",
			created:  "",
			digest:   "",
			wantSig:  "legacy:3",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			srcDir := filepath.Join(root, "src")
			dstDir := filepath.Join(root, "dst")
			if err := os.MkdirAll(filepath.Join(srcDir, bangumiDirName), 0o700); err != nil {
				t.Fatal(err)
			}
			store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			bgmPath := filepath.Join(srcDir, bangumiDirName, bangumiDBFilename)
			seedUpgradedBangumiDB(t, bgmPath)
			bgmRW, err := openReadWriteSQLite(bgmPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, kv := range [][2]string{
				{"import_format_version", "5"},
				{"dump_name", tc.dumpName},
				{"dump_created_at", tc.created},
				{"dump_digest", tc.digest},
			} {
				if _, err := bgmRW.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES(?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, kv[0], kv[1]); err != nil {
					_ = bgmRW.Close()
					t.Fatal(err)
				}
			}
			_ = bgmRW.Close()

			var out, errBuf bytes.Buffer
			if err := run(ctx, []string{
				"prepare",
				"--src-data-dir", srcDir,
				"--dst-data-dir", dstDir,
				"--synth-extmeta-rows", "10",
			}, &out, &errBuf); err != nil {
				t.Fatalf("prepare failed: %v\nstderr=%s", err, errBuf.String())
			}

			// Verify pre-written setting matches BOTH our expectation AND real bangumi.ArchiveIndex.NeedsLegacyFormatUpgrade().
			dstMainDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
			if err != nil {
				t.Fatal(err)
			}
			gotSetting, err := queryKV(ctx, dstMainDB, "settings", "key", "value", settingArchiveLegacyUpgradeAttempt)
			_ = dstMainDB.Close()
			if err != nil {
				t.Fatal(err)
			}
			if gotSetting != tc.wantSig {
				t.Fatalf("settings[%s] = %q, want %q", settingArchiveLegacyUpgradeAttempt, gotSetting, tc.wantSig)
			}

			idx, err := bangumi.NewArchiveIndex(filepath.Join(dstDir, bangumiDirName), nil)
			if err != nil {
				t.Fatal(err)
			}
			needed, actualSig := idx.NeedsLegacyFormatUpgrade()
			_ = idx.Close()
			if !needed || actualSig != gotSetting {
				t.Fatalf("bangumi.ArchiveIndex.NeedsLegacyFormatUpgrade() = (%v, %q), want (true, %q)", needed, actualSig, gotSetting)
			}
		})
	}
}

func TestCanaryPrepHasAdminFallbackForNonPrimaryAndPreV30DBs(t *testing.T) {
	ctx := t.Context()

	t.Run("users_table_with_only_non_primary_admin", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst")
		if err := os.MkdirAll(srcDir, 0o700); err != nil {
			t.Fatal(err)
		}
		store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		// Insert only a non-primary admin row (no users.id='admin', no auth_admin.id=1).
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO users(id, username, password_hash, role, enabled, all_libraries, allow_nsfw, show_nsfw, created_at, updated_at)
VALUES('secondary-admin', 'canaryadmin', ?, 'admin', 1, 1, 1, 0, ?, ?)`,
			placeholderAdminHash, now, now); err != nil {
			t.Fatal(err)
		}
		if has, err := store.HasAdmin(ctx); err != nil || has {
			t.Fatalf("precondition: expected HasAdmin() == false, got (%v, %v)", has, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		if err := run(ctx, []string{
			"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir, "--synth-extmeta-rows", "10",
		}, &out, &errBuf); err != nil {
			t.Fatalf("prepare failed: %v\nstderr=%s", err, errBuf.String())
		}
		var rep prepareReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		keyBytes, err := os.ReadFile(rep.APIKeyPath)
		if err != nil {
			t.Fatal(err)
		}

		// Boot real app and verify HasAdmin()==true and HTTP /admin/api/status returns 200 (not 401 SETUP_REQUIRED).
		a, err := app.New(ctx, app.Options{
			Host:    "127.0.0.1",
			Port:    0,
			DataDir: dstDir,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			StartupStagger: &app.StartupStagger{
				WarmShelfDelay:          time.Hour,
				FTSStartDelay:           time.Hour,
				GalleryMaintenanceDelay: time.Hour,
				BangumiAutoUpgradeDelay: time.Hour,
			},
		})
		if err != nil {
			t.Fatalf("app.New: %v", err)
		}
		errCh, err := a.Start()
		if err != nil {
			_ = a.Close()
			t.Fatalf("app.Start: %v", err)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		if err := waitForHealthNotUpgrading(ctx, client, "http://"+a.ListenAddr(), 15*time.Second); err != nil {
			_ = a.Close()
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a.ListenAddr()+"/admin/api/status", nil)
		req.Header.Set("X-API-Key", string(keyBytes))
		res, err := client.Do(req)
		if err != nil {
			_ = a.Close()
			t.Fatalf("GET /admin/api/status: %v", err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = a.Shutdown(shutCtx)
		cancel()
		_ = a.Close()
		if exitErr := <-errCh; exitErr != nil {
			t.Logf("app exit: %v", exitErr)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /admin/api/status = %d, want 200 (body=%s)", res.StatusCode, string(body))
		}
	})

	t.Run("legacy_pre_v30_db_without_users_table", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst")
		if err := os.MkdirAll(srcDir, 0o700); err != nil {
			t.Fatal(err)
		}

		// Create a minimal pre-v3.0 main DB with empty auth_admin and legacy auth_api_keys (no users table).
		srcMain := filepath.Join(srcDir, mainDBFilename)
		rawDB, err := sql.Open("sqlite", database.SQLiteFileURI(srcMain, "mode=rwc"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE auth_admin (
  id INTEGER PRIMARY KEY CHECK(id = 1),
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE auth_api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  last_used_at TEXT
);`); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()

		var out, errBuf bytes.Buffer
		if err := run(ctx, []string{
			"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir, "--synth-extmeta-rows", "10",
		}, &out, &errBuf); err != nil {
			t.Fatalf("prepare on pre-v3.0 DB failed: %v\nstderr=%s", err, errBuf.String())
		}
		var rep prepareReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		keyBytes, err := os.ReadFile(rep.APIKeyPath)
		if err != nil {
			t.Fatal(err)
		}

		// Verify auth_admin(id=1) was seeded before full migration runs.
		chkDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
		if err != nil {
			t.Fatal(err)
		}
		var authAdminCnt int
		if err := chkDB.QueryRow(`SELECT COUNT(*) FROM auth_admin WHERE id = 1`).Scan(&authAdminCnt); err != nil || authAdminCnt != 1 {
			_ = chkDB.Close()
			t.Fatalf("auth_admin(id=1) count = %d (err=%v), want 1", authAdminCnt, err)
		}
		_ = chkDB.Close()

		// Open with database.OpenWithOptions (runs ensureMultiUserMigration) and verify HasAdmin() == true + ValidateAPIKey passes.
		migrated, err := database.OpenWithOptions(filepath.Join(dstDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatalf("database.OpenWithOptions on prepared pre-v3.0 DB: %v", err)
		}
		defer migrated.Close()
		hasAdmin, err := migrated.HasAdmin(ctx)
		if err != nil || !hasAdmin {
			t.Fatalf("HasAdmin() after pre-v3.0 prepare+migrate = (%v, %v), want (true, nil)", hasAdmin, err)
		}
		rec, ok, err := migrated.ValidateAPIKey(ctx, string(keyBytes))
		if err != nil || !ok || rec.UserID != database.PrimaryAdminUserID {
			t.Fatalf("ValidateAPIKey on pre-v3.0 prepared DB = (%+v, %v, %v), want valid admin key", rec, ok, err)
		}
	})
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

func TestCanaryPrepVerifyRejectsMissingUpgradeFlagsAndEmptyShortIDs(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dataDir := filepath.Join(root, "sandbox")
	bgmDir := filepath.Join(dataDir, bangumiDirName)
	extDir := filepath.Join(dataDir, extmetaDirName)
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extDir, 0o700); err != nil {
		t.Fatal(err)
	}

	mainPath := filepath.Join(dataDir, mainDBFilename)
	store, err := database.OpenWithOptions(mainPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES
  ('search_fts_series_version', 'v4', ?),
  ('search_fts_books_version', 'v4', ?),
  ('short_id_v1_ready', '1', ?),
  ('series_sort_keys_v2', '1', ?),
  ('book_version_v2_ready', '1', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	upPath := filepath.Join(extDir, "synth", "upstream.sqlite")
	scPath := filepath.Join(extDir, synthSourceID+".index.db")
	upSize, err := generateSynthGalleryV1AndLegacySidecar(ctx, upPath, scPath, 10)
	if err != nil {
		t.Fatal(err)
	}
	scRW, err := openReadWriteSQLite(scPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
		t.Fatal(err)
	}
	_ = scRW.Close()
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSynthMetadataSourceTx(ctx, tx, synthSourceID, synthSourceName, upPath, scPath, 10, upSize, now); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	seedUpgradedBangumiDB(t, filepath.Join(bgmDir, bangumiDBFilename))
	ftsDB, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(bgmDir, bangumiFTSFilename), "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftsDB.ExecContext(ctx, `
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO fts_meta(key, value) VALUES
  ('fts_schema_version', '4'),
  ('source_sig', 'test-v6|2025-01-01T00:00:00Z|3|t6|d12345678');`); err != nil {
		_ = ftsDB.Close()
		t.Fatal(err)
	}
	_ = ftsDB.Close()

	runVerifyJSON := func(t *testing.T) (verifyReport, error) {
		t.Helper()
		var out, errBuf bytes.Buffer
		vErr := run(ctx, []string{"verify", "--data-dir", dataDir, "--expect-upgraded"}, &out, &errBuf)
		var rep verifyReport
		if decErr := json.Unmarshal(out.Bytes(), &rep); decErr != nil {
			t.Fatalf("decode verify JSON: %v\nraw=%s", decErr, out.String())
		}
		return rep, vErr
	}
	execMain := func(t *testing.T, stmt string, args ...any) {
		t.Helper()
		db, err := openReadWriteSQLite(mainPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatalf("exec %s: %v", stmt, err)
		}
	}
	hasFailurePrefix := func(failures []string, prefix string) bool {
		for _, f := range failures {
			if strings.HasPrefix(f, prefix) {
				return true
			}
		}
		return false
	}

	// Baseline: passes when flags == '1' and 5 tables have 0 empty short_ids.
	if rep, err := runVerifyJSON(t); err != nil || !rep.Passed {
		t.Fatalf("expected baseline verify to pass, err=%v rep=%+v", err, rep)
	}

	// Missing upgrade settings flags must fail.
	execMain(t, `DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2', 'book_version_v2_ready')`)
	rep, err := runVerifyJSON(t)
	if err == nil || rep.Passed ||
		!hasFailurePrefix(rep.Failures, "main_short_id_v1_ready_mismatch:") ||
		!hasFailurePrefix(rep.Failures, "main_series_sort_keys_v2_mismatch:") ||
		!hasFailurePrefix(rep.Failures, "main_book_version_v2_ready_mismatch:") {
		t.Fatalf("expected missing upgrade flags to fail verify, err=%v rep=%+v", err, rep)
	}
	execMain(t, `INSERT INTO settings(key, value, updated_at) VALUES ('short_id_v1_ready', '1', ?), ('series_sort_keys_v2', '1', ?)`, now, now)
	// Missing ONLY book_version_v2_ready (v4.7.1 -> v4.7.2 un-migrated state) must also fail.
	rep, err = runVerifyJSON(t)
	if err == nil || rep.Passed || !hasFailurePrefix(rep.Failures, "main_book_version_v2_ready_mismatch:") {
		t.Fatalf("expected missing book_version_v2_ready alone to fail verify, err=%v rep=%+v", err, rep)
	}
	execMain(t, `INSERT INTO settings(key, value, updated_at) VALUES ('book_version_v2_ready', '1', ?)`, now)

	// Empty short_id in any of the 5 tables must fail.
	execMain(t, `INSERT INTO libraries(id, short_id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
VALUES('l1', '', 'L1', 'local', 'local:l1', '/tmp/l1', 1, ?, ?)`, now, now)
	execMain(t, `INSERT INTO series(id, short_id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES('s1', '', 'l1', 'c1', 'S1', 'S1', 1, ?, ?, 'scan')`, now, now)
	execMain(t, `INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id)
VALUES('b1', '', 's1', 'l1', 'f1', 'c1', '01.cbz', 100, '', 1, ?, ?, 'scan')`, now, now)
	execMain(t, `INSERT INTO collections(id, short_id, user_id, name, ordered, created_at, updated_at)
VALUES('col1', '', 'admin', 'Col1', 0, ?, ?)`, now, now)
	execMain(t, `INSERT INTO readlists(id, short_id, user_id, name, summary, ordered, created_at, updated_at)
VALUES('rl1', '', 'admin', 'RL1', '', 1, ?, ?)`, now, now)

	rep, err = runVerifyJSON(t)
	if err == nil || rep.Passed {
		t.Fatalf("expected empty short_id rows to fail verify, err=%v rep=%+v", err, rep)
	}
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		if !hasFailurePrefix(rep.Failures, "main_empty_short_id:"+tbl+":count=1") {
			t.Fatalf("missing expected failure for %s empty short_id: %+v", tbl, rep.Failures)
		}
	}

	// Populate all 5 short_ids -> verify MUST PASS.
	for _, stmt := range []string{
		`UPDATE libraries SET short_id = '0123456789ABC' WHERE id = 'l1'`,
		`UPDATE series SET short_id = '0123456789ABD' WHERE id = 's1'`,
		`UPDATE books SET short_id = '0123456789ABE' WHERE id = 'b1'`,
		`UPDATE collections SET short_id = '0123456789ABF' WHERE id = 'col1'`,
		`UPDATE readlists SET short_id = '0123456789ABG' WHERE id = 'rl1'`,
	} {
		execMain(t, stmt)
	}
	if rep, err := runVerifyJSON(t); err != nil || !rep.Passed {
		t.Fatalf("expected verify to pass after populating all 5 short_ids, err=%v rep=%+v", err, rep)
	}
}

func TestCanaryPrepConservationAuditAndNegativeTampering(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed source DB with:
	// - admin user having show_nsfw=0 and a personally hidden library
	// - 1 enabled local library with 2 real series + 2 real books (one nanosecond legacy,
	//   one already ms-aligned) + real on-disk series & book thumbnails
	// - 1 disabled local library (must stay enabled=0 and NEVER be sampled)
	store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimAdmin(ctx, "realadmin", "RealAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pngBytes, err := makeSentinelSolidPNG()
	if err != nil {
		t.Fatal(err)
	}
	if len(pngBytes) < 68 {
		t.Fatalf("sentinel PNG len = %d, want >= 68", len(pngBytes))
	}

	// Write real on-disk thumbnails in srcDir.
	srcSeriesThumbDir := filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir))
	srcBookThumbDir := filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir))
	if err := os.MkdirAll(srcSeriesThumbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcBookThumbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(srcSeriesThumbDir, "real_s1.png"),
		filepath.Join(srcSeriesThumbDir, "real_s2.png"),
		filepath.Join(srcSeriesThumbDir, "disabled_s.png"),
		filepath.Join(srcBookThumbDir, "real_b1.png"),
		filepath.Join(srcBookThumbDir, "real_b2.png"),
		filepath.Join(srcBookThumbDir, "disabled_b.png"),
	} {
		if err := os.WriteFile(p, pngBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	realNanoVer := "local:real/S1/Vol01.cbz:zip:4096:aaaa1111:2025-07-01T09:10:11.654321987Z"
	realMSVer := "local:real/S2/Vol01.cbz:zip:8192:bbbb2222:2025-07-02T10:11:12.345Z"
	disabledVer := "local:dis/S3/Vol01.cbz:zip:2048:cccc3333:2025-07-03T11:12:13.123Z"

	db := store.DB()
	for _, stmt := range []string{
		`UPDATE users SET show_nsfw = 0 WHERE id = 'admin'`,
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at) VALUES
		 ('lib-enabled', 'Enabled Local', 'local', 'local:enabled', '/tmp/nonexistent-enabled', 1, '` + now + `', '` + now + `'),
		 ('lib-disabled', 'Disabled Local', 'local', 'local:disabled', '/tmp/nonexistent-disabled', 0, '` + now + `', '` + now + `')`,
		`INSERT INTO user_hidden_libraries(user_id, library_id, created_at) VALUES('admin', 'lib-enabled', '` + now + `')`,
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
		 ('real-s1', 'lib-enabled', 'cid-rs1', 'Starlight Atlas', 'Starlight Atlas', 1, '` + now + `', '` + now + `', 'scan-1'),
		 ('real-s2', 'lib-enabled', 'cid-rs2', 'Windmill Journal', 'Windmill Journal', 1, '` + now + `', '` + now + `', 'scan-1'),
		 ('dis-s1', 'lib-disabled', 'cid-ds1', 'Disabled Work', 'Disabled Work', 1, '` + now + `', '` + now + `', 'scan-1')`,
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id, epub_layout_version) VALUES
		 ('real-b1', 'real-s1', 'lib-enabled', 'local:real/S1/Vol01.cbz', 'cid-rs1', 'Vol01.cbz', 4096, '', 'aaaa1111', '2025-07-01T09:10:11.654321987Z', 1, '` + now + `', '` + now + `', 'scan-1', '` + realNanoVer + `'),
		 ('real-b2', 'real-s2', 'lib-enabled', 'local:real/S2/Vol01.cbz', 'cid-rs2', 'Vol01.cbz', 8192, '', 'bbbb2222', '2025-07-02T10:11:12.345Z', 1, '` + now + `', '` + now + `', 'scan-1', ''),
		 ('dis-b1', 'dis-s1', 'lib-disabled', 'local:dis/S3/Vol01.cbz', 'cid-ds1', 'Vol01.cbz', 2048, '', 'cccc3333', '2025-07-03T11:12:13.123Z', 1, '` + now + `', '` + now + `', 'scan-1', '')`,
		`INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('real-s1', 'real-b1', '` + realNanoVer + `', 'real_s1.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('real-s2', 'real-b2', '` + realMSVer + `', 'real_s2.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('dis-s1', 'dis-b1', '` + disabledVer + `', 'disabled_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('real-b1', '` + realNanoVer + `', 'real_b1.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('real-b2', '` + realMSVer + `', 'real_b2.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('dis-b1', '` + disabledVer + `', 'disabled_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at) VALUES
		 ('real-b1', '` + realNanoVer + `', 5, '[]', 1, '` + now + `', '` + now + `'),
		 ('real-b2', '` + realMSVer + `', 8, '[]', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_metadata(book_id, title, cover_source, comicinfo_version, comicinfo_status, updated_at) VALUES
		 ('real-b1', 'Starlight Vol 1', 'book', '` + realNanoVer + `', 'parsed', '` + now + `')`,
		`INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at) VALUES
		 ('admin', 'real-b1', 'real-s1', 1, 5, '` + now + `', '` + now + `', '` + now + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed stmt (%s): %v", stmt, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. Run `canaryprep prepare`.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir, "--synth-extmeta-rows", "10",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, prepErr.String())
	}
	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("parse prepare JSON: %v", err)
	}
	if !prepRep.SentinelsInjected {
		t.Fatal("expected SentinelsInjected == true")
	}

	// Verify sampled thumbnails include sentinels + enabled real covers, and ZERO disabled covers.
	sampledByKey := make(map[string]sampledThumbnailInfo, len(prepRep.SampledThumbnails))
	for _, st := range prepRep.SampledThumbnails {
		sampledByKey[st.Kind+":"+st.InternalID] = st
		if st.InternalID == "dis-s1" || st.InternalID == "dis-b1" {
			t.Fatalf("disabled library thumbnail leaked into sampledThumbnails: %+v", st)
		}
	}
	for _, wantKey := range []string{
		"series:" + canaryFossilSeriesS1ID,
		"book:" + canaryFossilBookS1ID,
		"book:" + canaryFossilBookS2ID,
		"series:real-s1",
		"series:real-s2",
		"book:real-b1",
		"book:real-b2",
	} {
		if _, ok := sampledByKey[wantKey]; !ok {
			t.Fatalf("sampledThumbnails missing %s (got=%+v)", wantKey, prepRep.SampledThumbnails)
		}
	}

	// Verify disabled library remained enabled=0 while admin visibility was opened.
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	chkDB, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	var disEnabled int
	if err := chkDB.QueryRow(`SELECT enabled FROM libraries WHERE id = 'lib-disabled'`).Scan(&disEnabled); err != nil || disEnabled != 0 {
		_ = chkDB.Close()
		t.Fatalf("lib-disabled enabled = %d (err=%v), want 0", disEnabled, err)
	}
	_ = chkDB.Close()

	prepReportPath := filepath.Join(root, "prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Run real database.OpenWithOptions + RunStartupUpgrade (plus upgrade sidecar & Bangumi?
	// No Bangumi DB in this unit fixture, only main DB + synth sidecar).
	upStore, err := database.OpenWithOptions(dstMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("database.OpenWithOptions: %v", err)
	}
	if err := upStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = upStore.Close()
		t.Fatalf("RunStartupUpgrade: %v", err)
	}
	if err := upStore.Close(); err != nil {
		t.Fatal(err)
	}
	// Mark synthetic sidecar upgraded to v2 so verify focuses purely on main DB & conservation audit.
	scRW, err := openReadWriteSQLite(filepath.Join(dstDir, extmetaDirName, synthSourceID+".index.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
		_ = scRW.Close()
		t.Fatal(err)
	}
	_ = scRW.Close()
	// Seed minimal upgraded Bangumi DBs so --expect-upgraded passes completely.
	bgmDir := filepath.Join(dstDir, bangumiDirName)
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedUpgradedBangumiDB(t, filepath.Join(bgmDir, bangumiDBFilename))
	ftsDB, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(bgmDir, bangumiFTSFilename), "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftsDB.ExecContext(ctx, `
CREATE TABLE fts_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO fts_meta(key, value) VALUES('fts_schema_version', '4'), ('source_sig', 'test-v6|2025-01-01T00:00:00Z|3|t6|d1');`); err != nil {
		_ = ftsDB.Close()
		t.Fatal(err)
	}
	_ = ftsDB.Close()

	runVerifyWithReport := func(t *testing.T) (verifyReport, error) {
		t.Helper()
		var out, errBuf bytes.Buffer
		vErr := run(ctx, []string{
			"verify", "--data-dir", dstDir, "--expect-upgraded", "--prepare-report", prepReportPath,
		}, &out, &errBuf)
		var rep verifyReport
		if decErr := json.Unmarshal(out.Bytes(), &rep); decErr != nil {
			t.Fatalf("decode verify JSON: %v\nraw=%s", decErr, out.String())
		}
		return rep, vErr
	}

	// Positive assertion: all 9 non-sentinel real dims conserved, 5 sentinels verified independently,
	// and sampled thumbnails resolved to canonical TSIDs.
	passRep, passErr := runVerifyWithReport(t)
	if passErr != nil || !passRep.Passed || passRep.ConservationAudit == nil ||
		!passRep.ConservationAudit.Passed || !passRep.ConservationAudit.SentinelsVerified {
		t.Fatalf("expected conservation audit PASS, err=%v rep=%+v", passErr, passRep)
	}
	// Baseline must count ONLY non-sentinel real rows (3 real books/series, 2 real zip_indexes, 1 real progress).
	if prepRep.ConservationBaseline.BooksTotal != 3 || prepRep.ConservationBaseline.SeriesTotal != 3 ||
		prepRep.ConservationBaseline.ValidZipIndexes != 2 || prepRep.ConservationBaseline.ReadProgressTotal != 1 {
		t.Fatalf("expected non-sentinel real baseline (books=3, series=3, zip=2, prog=1), got %+v", prepRep.ConservationBaseline)
	}
	if passRep.ConservationAudit.Post.ValidZipIndexes != passRep.ConservationAudit.Pre.ValidZipIndexes {
		t.Fatalf("expected non-sentinel validZipIndexes exact preservation: pre=%d post=%d",
			passRep.ConservationAudit.Pre.ValidZipIndexes, passRep.ConservationAudit.Post.ValidZipIndexes)
	}
	if len(passRep.ConservationAudit.ResolvedSampledThumbnails) != len(prepRep.SampledThumbnails) {
		t.Fatalf("resolvedSampledThumbnails count = %d, want %d",
			len(passRep.ConservationAudit.ResolvedSampledThumbnails), len(prepRep.SampledThumbnails))
	}
	for _, r := range passRep.ConservationAudit.ResolvedSampledThumbnails {
		if !id.IsCanonicalTSID(r.PublicID) {
			t.Fatalf("resolved thumbnail %+v has non-TSID publicId", r)
		}
	}

	execMain := func(t *testing.T, stmt string, args ...any) {
		t.Helper()
		rw, err := openReadWriteSQLite(dstMainPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rw.Close()
		if _, err := rw.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	hasFailureContaining := func(failures []string, substr string) bool {
		for _, f := range failures {
			if strings.Contains(f, substr) {
				return true
			}
		}
		return false
	}

	// Negative test 1: tamper 1 series_thumbnails.source_version after upgrade -> FAILS naming validSeriesThumbnails.
	var origSeriesThumbVer string
	chkRW, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := chkRW.QueryRow(`SELECT source_version FROM series_thumbnails WHERE series_id = 'real-s1'`).Scan(&origSeriesThumbVer); err != nil {
		_ = chkRW.Close()
		t.Fatal(err)
	}
	_ = chkRW.Close()
	execMain(t, `UPDATE series_thumbnails SET source_version = 'tampered:bad:version' WHERE series_id = 'real-s1'`)
	neg1Rep, neg1Err := runVerifyWithReport(t)
	if neg1Err == nil || neg1Rep.Passed || !hasFailureContaining(neg1Rep.Failures, "validSeriesThumbnails:") {
		t.Fatalf("negative test 1: expected validSeriesThumbnails failure, err=%v failures=%+v", neg1Err, neg1Rep.Failures)
	}
	execMain(t, `UPDATE series_thumbnails SET source_version = ? WHERE series_id = 'real-s1'`, origSeriesThumbVer)

	// Negative test 2: delete 1 book_read_progress row after upgrade -> FAILS naming readProgressTotal.
	execMain(t, `DELETE FROM book_read_progress WHERE user_id = 'admin' AND book_id = 'real-b1'`)
	neg2Rep, neg2Err := runVerifyWithReport(t)
	if neg2Err == nil || neg2Rep.Passed || !hasFailureContaining(neg2Rep.Failures, "readProgressTotal:") {
		t.Fatalf("negative test 2: expected readProgressTotal failure, err=%v failures=%+v", neg2Err, neg2Rep.Failures)
	}
	execMain(t, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
VALUES('admin', 'real-b1', 'real-s1', 1, 5, ?, ?, ?)`, now, now, now)

	// Negative test 3: delete 1 sampled thumbnail file from disk -> FAILS naming sampled_thumbnail_missing_on_disk.
	victimPath := filepath.Join(dstDir, filepath.FromSlash(bookThumbsRelDir), "real_b1.png")
	if err := os.Remove(victimPath); err != nil {
		t.Fatal(err)
	}
	neg3Rep, neg3Err := runVerifyWithReport(t)
	if neg3Err == nil || neg3Rep.Passed || !hasFailureContaining(neg3Rep.Failures, "sampled_thumbnail_missing_on_disk:") {
		t.Fatalf("negative test 3: expected sampled_thumbnail_missing_on_disk failure, err=%v failures=%+v", neg3Err, neg3Rep.Failures)
	}
	if err := os.WriteFile(victimPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Negative test 4 (true zero-shrink): deleting 1 real zip_indexes row MUST FAIL even though
	// sentinel S4 resurrected 3 union zip_indexes rows (sentinel rows cannot mask lost real rows!).
	var origRealZipVer string
	chkZip, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := chkZip.QueryRow(`SELECT version FROM zip_indexes WHERE book_id = 'real-b1'`).Scan(&origRealZipVer); err != nil {
		_ = chkZip.Close()
		t.Fatal(err)
	}
	_ = chkZip.Close()
	execMain(t, `DELETE FROM zip_indexes WHERE book_id = 'real-b1'`)
	neg4Rep, neg4Err := runVerifyWithReport(t)
	if neg4Err == nil || neg4Rep.Passed || !hasFailureContaining(neg4Rep.Failures, "validZipIndexes:") {
		t.Fatalf("negative test 4: expected validZipIndexes failure (no sentinel masking), err=%v failures=%+v", neg4Err, neg4Rep.Failures)
	}
	execMain(t, `INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
VALUES('real-b1', ?, 5, '[]', 1, ?, ?)`, origRealZipVer, now, now)

	// Negative test 5 (independent S4 sentinel check): corrupting S4_S2 union zip_indexes MUST FAIL.
	var origS4S2ZipVer string
	chkS4, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := chkS4.QueryRow(`SELECT version FROM zip_indexes WHERE book_id = ?`, canaryFossilBookS4S2ID).Scan(&origS4S2ZipVer); err != nil {
		_ = chkS4.Close()
		t.Fatal(err)
	}
	_ = chkS4.Close()
	execMain(t, `UPDATE zip_indexes SET version = 'bad:s4:s2' WHERE book_id = ?`, canaryFossilBookS4S2ID)
	neg5Rep, neg5Err := runVerifyWithReport(t)
	if neg5Err == nil || neg5Rep.Passed || !hasFailureContaining(neg5Rep.Failures, "sentinel_s4_s2_union_zip_index_mismatch:") {
		t.Fatalf("negative test 5: expected sentinel_s4_s2_union_zip_index_mismatch, err=%v failures=%+v", neg5Err, neg5Rep.Failures)
	}
	execMain(t, `UPDATE zip_indexes SET version = ? WHERE book_id = ?`, origS4S2ZipVer, canaryFossilBookS4S2ID)

	// Idempotency check: preparing again from an already-upgraded sandbox containing
	// canary_fossil_* rows must cleanly reset sentinels and succeed.
	dstDir2 := filepath.Join(root, "dst2")
	var prep2Out, prep2Err bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", dstDir, "--dst-data-dir", dstDir2, "--synth-extmeta-rows", "10",
	}, &prep2Out, &prep2Err); err != nil {
		t.Fatalf("idempotent second prepare failed: %v\nstderr=%s", err, prep2Err.String())
	}
	var prep2Rep prepareReport
	if err := json.Unmarshal(prep2Out.Bytes(), &prep2Rep); err != nil {
		t.Fatal(err)
	}
	if !prep2Rep.SentinelsInjected || prep2Rep.ConservationBaseline.BooksTotal != prepRep.ConservationBaseline.BooksTotal {
		t.Fatalf("idempotent second prepare drifted: first=%+v second=%+v", prepRep.ConservationBaseline, prep2Rep.ConservationBaseline)
	}
}

func TestCanaryPrepStrictRealCoverSamplingExclusionsSkipsAndExactRange(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimAdmin(ctx, "realadmin", "RealAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pngBytes, err := makeSentinelSolidPNG()
	if err != nil {
		t.Fatal(err)
	}

	srcSeriesDir := filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir))
	srcBookDir := filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir))
	if err := os.MkdirAll(srcSeriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcBookDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(srcSeriesDir, "ok_s.png"),
		filepath.Join(srcSeriesDir, "bgm_s.png"),
		filepath.Join(srcSeriesDir, "manual_cand_s.png"),
		filepath.Join(srcSeriesDir, "union_clean_s.png"),
		filepath.Join(srcSeriesDir, "union_dirty_s.png"),
		filepath.Join(srcSeriesDir, "member_s.png"),
		filepath.Join(srcBookDir, "ok_b.png"),
		filepath.Join(srcBookDir, "ok_bgm_book_override.png"),
		filepath.Join(srcBookDir, "bgm_series_nobm_b.png"),
		filepath.Join(srcBookDir, "bgm_series_auto_b.png"),
		filepath.Join(srcBookDir, "custom_even_book_b.png"),
		filepath.Join(srcBookDir, "cand_b.png"),
		filepath.Join(srcBookDir, "union_clean_b.png"),
		filepath.Join(srcBookDir, "union_dirty_b.png"),
		filepath.Join(srcBookDir, "member_b.png"),
		filepath.Join(srcBookDir, "like_tricky_b.png"),
	} {
		if err := os.WriteFile(p, pngBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Create 0-byte invalid_size file and (on Unix) a symlink file for skip-counter observability.
	if err := os.WriteFile(filepath.Join(srcBookDir, "empty_b.png"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hasSymlink := false
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(srcBookDir, "ok_b.png"), filepath.Join(srcBookDir, "symlink_b.png")); err == nil {
			hasSymlink = true
		}
	}

	const mtime = "2025-07-02T10:11:12.345Z"
	mkVer := func(fid string) string {
		return fid + ":zip:1024:sha1:" + mtime
	}

	db := store.DB()
	stmts := []string{
		// Libraries: direct local, member local, union
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at) VALUES
		 ('lib-direct', 'Direct', 'local', 'local:direct', '/tmp/direct', 1, '` + now + `', '` + now + `'),
		 ('lib-member', 'Member', 'local', 'local:member', '/tmp/member', 1, '` + now + `', '` + now + `'),
		 ('lib-union', 'Union', 'union', 'union:u1', '', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at)
		 VALUES('lib-union', 'lib-member', 1, '` + now + `')`,

		// Series:
		// - ok-s: clean direct series (MUST BE SAMPLED)
		// - bgm-s: Bangumi-bound series (sm.bgm_subject_id=1234, cover_source='auto') -> series EXCLUDED
		// - manual-cand-s: cover_source='book' WITH manual series_cover_candidates -> series EXCLUDED
		// - union-clean-s: union series whose member source has NO cover override -> MUST BE SAMPLED
		// - union-dirty-s: union series whose member source has series_cover_candidates -> EXCLUDED
		// - member-s / member-dirty-s: hidden union member series -> EXCLUDED
		// - canaryXfossilXs: ID where '_' wildcard in LIKE 'canary_fossil_%' would falsely match!
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
		 ('ok-s', 'lib-direct', 'c-ok', 'Clean Direct Series', 'Clean', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-s', 'lib-direct', 'c-bgm', 'Bangumi Bound Series', 'BGM', 3, '` + now + `', '` + now + `', 's1'),
		 ('manual-cand-s', 'lib-direct', 'c-mc', 'Manual Cover Series', 'MC', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-clean-s', 'lib-union', 'c-uc', 'Clean Union Series', 'UC', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-dirty-s', 'lib-union', 'c-ud', 'Dirty Union Series', 'UD', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-s', 'lib-member', 'c-m', 'Member Clean Series', 'M', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-dirty-s', 'lib-member', 'c-md', 'Member Dirty Series', 'MD', 1, '` + now + `', '` + now + `', 's1'),
		 ('canaryXfossilXs', 'lib-direct', 'c-lx', 'Underscore Wildcard Trap', 'LX', 1, '` + now + `', '` + now + `', 's1')`,

		`INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id) VALUES
		 ('union-clean-s', 1, 'member-s', 'lib-member'),
		 ('union-dirty-s', 1, 'member-dirty-s', 'lib-member')`,

		`INSERT INTO series_metadata(series_id, bgm_subject_id, cover_source, updated_at) VALUES
		 ('bgm-s', 12345, 'auto', '` + now + `'),
		 ('manual-cand-s', 0, 'book', '` + now + `')`,
		`INSERT INTO series_cover_candidates(series_id, source_id, cover_kind, cover_ref, updated_at) VALUES
		 ('manual-cand-s', 'manual', 'imported_file', 'custom_manual.jpg', '` + now + `'),
		 ('member-dirty-s', 'ext_src', 'http_url', 'https://covers.example.test/member.jpg', '` + now + `')`,

		// Books:
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id) VALUES
		 ('ok-b', 'ok-s', 'lib-direct', 'f:ok', 'c-ok', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-nobm-b', 'bgm-s', 'lib-direct', 'f:bgm1', 'c-bgm', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('bgm-auto-b', 'bgm-s', 'lib-direct', 'f:bgm2', 'c-bgm', 'v2.cbz', 1024, '', 'sha1', '` + mtime + `', 2, '` + now + `', '` + now + `', 's1'),
		 ('ok-bgm-book-override', 'bgm-s', 'lib-direct', 'f:bgm3', 'c-bgm', 'v3.cbz', 1024, '', 'sha1', '` + mtime + `', 3, '` + now + `', '` + now + `', 's1'),
		 ('custom-even-book-b', 'ok-s', 'lib-direct', 'f:cust', 'c-ok', 'v2.cbz', 1024, '', 'sha1', '` + mtime + `', 2, '` + now + `', '` + now + `', 's1'),
		 ('cand-b', 'ok-s', 'lib-direct', 'f:cand', 'c-ok', 'v3.cbz', 1024, '', 'sha1', '` + mtime + `', 3, '` + now + `', '` + now + `', 's1'),
		 ('union-clean-b', 'union-clean-s', 'lib-union', 'f:uc', 'c-uc', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('union-dirty-b', 'union-dirty-s', 'lib-union', 'f:ud', 'c-ud', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-b', 'member-s', 'lib-member', 'f:member', 'c-m', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('member-dirty-b', 'member-dirty-s', 'lib-member', 'f:md', 'c-md', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('manual-cand-b', 'manual-cand-s', 'lib-direct', 'f:mcb', 'c-mc', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1'),
		 ('skip-missing-b', 'ok-s', 'lib-direct', 'f:miss', 'c-ok', 'v4.cbz', 1024, '', 'sha1', '` + mtime + `', 4, '` + now + `', '` + now + `', 's1'),
		 ('skip-empty-b', 'ok-s', 'lib-direct', 'f:empty', 'c-ok', 'v5.cbz', 1024, '', 'sha1', '` + mtime + `', 5, '` + now + `', '` + now + `', 's1'),
		 ('skip-unsafe-b', 'ok-s', 'lib-direct', 'f:unsafe', 'c-ok', 'v6.cbz', 1024, '', 'sha1', '` + mtime + `', 6, '` + now + `', '` + now + `', 's1'),
		 ('skip-badver-b', 'ok-s', 'lib-direct', 'f:badver', 'c-ok', 'v7.cbz', 1024, '', 'sha1', '` + mtime + `', 7, '` + now + `', '` + now + `', 's1'),
		 ('skip-symlink-b', 'ok-s', 'lib-direct', 'f:sym', 'c-ok', 'v8.cbz', 1024, '', 'sha1', '` + mtime + `', 8, '` + now + `', '` + now + `', 's1'),
		 ('canaryXfossilXb', 'canaryXfossilXs', 'lib-direct', 'f:lx', 'c-lx', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1')`,

		`INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size) VALUES
		 ('union-clean-b', 1, 'member-b', 'lib-member', 1024),
		 ('union-dirty-b', 1, 'member-dirty-b', 'lib-member', 1024)`,

		`INSERT INTO book_metadata(book_id, cover_source, custom_cover_path, bgm_subject_id, updated_at) VALUES
		 ('bgm-auto-b', 'auto', '', 0, '` + now + `'),
		 ('ok-bgm-book-override', 'book', '', 0, '` + now + `'),
		 ('custom-even-book-b', 'book', 'uploaded_custom.jpg', 0, '` + now + `'),
		 ('cand-b', 'auto', '', 0, '` + now + `'),
		 ('member-dirty-b', 'auto', '', 54321, '` + now + `')`,
		`INSERT INTO book_cover_candidates(book_id, source_id, cover_kind, cover_ref, updated_at)
		 VALUES('cand-b', 'ext_src', 'http_url', 'https://covers.example.test/1.jpg', '` + now + `')`,

		`INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('ok-s', 'ok-b', '` + mkVer("f:ok") + `', 'ok_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-s', 'bgm-nobm-b', '` + mkVer("f:bgm1") + `', 'bgm_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('manual-cand-s', 'manual-cand-b', '` + mkVer("f:mcb") + `', 'manual_cand_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-clean-s', 'union-clean-b', '` + mkVer("f:uc") + `', 'union_clean_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-dirty-s', 'union-dirty-b', '` + mkVer("f:ud") + `', 'union_dirty_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('member-s', 'member-b', '` + mkVer("f:member") + `', 'member_s.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,

		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at) VALUES
		 ('ok-b', '` + mkVer("f:ok") + `', 'ok_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-nobm-b', '` + mkVer("f:bgm1") + `', 'bgm_series_nobm_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('bgm-auto-b', '` + mkVer("f:bgm2") + `', 'bgm_series_auto_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('ok-bgm-book-override', '` + mkVer("f:bgm3") + `', 'ok_bgm_book_override.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('custom-even-book-b', '` + mkVer("f:cust") + `', 'custom_even_book_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('cand-b', '` + mkVer("f:cand") + `', 'cand_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-clean-b', '` + mkVer("f:uc") + `', 'union_clean_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('union-dirty-b', '` + mkVer("f:ud") + `', 'union_dirty_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('member-b', '` + mkVer("f:member") + `', 'member_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-missing-b', '` + mkVer("f:miss") + `', 'does_not_exist.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-empty-b', '` + mkVer("f:empty") + `', 'empty_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-unsafe-b', '` + mkVer("f:unsafe") + `', '../escape.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('skip-badver-b', 'stale:wrong:version', 'ok_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `'),
		 ('canaryXfossilXb', '` + mkVer("f:lx") + `', 'like_tricky_b.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
	}
	if hasSymlink {
		stmts = append(stmts,
			`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
			 VALUES('skip-symlink-b', '`+mkVer("f:sym")+`', 'symlink_b.png', 'image/png', 1, 1, 69, 1, '`+now+`', '`+now+`')`,
		)
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed stmt (%s): %v", stmt, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstDir, "--synth-extmeta-rows", "10",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, prepErr.String())
	}
	var rep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &rep); err != nil {
		t.Fatalf("parse prepare JSON: %v", err)
	}

	sampledReal := make(map[string]bool)
	for _, item := range rep.SampledThumbnails {
		if !item.IsSentinel {
			sampledReal[item.Kind+":"+item.InternalID] = true
		}
	}

	// Must include genuinely direct covers, clean union covers (no source-side metadata overrides),
	// AND the underscore-wildcard-trap non-sentinel book.
	for _, want := range []string{
		"series:ok-s",
		"series:union-clean-s",
		"book:ok-b",
		"book:union-clean-b",
		"book:ok-bgm-book-override",
		"book:canaryXfossilXb",
	} {
		if !sampledReal[want] {
			t.Fatalf("expected %s to be sampled, got sampledReal=%+v", want, sampledReal)
		}
	}
	// Must EXCLUDE Bangumi-bound series/books, custom covers even with cover_source='book',
	// manual series_cover_candidates, book_cover_candidates, union items with source-side overrides,
	// and hidden union member libraries.
	for _, forbidden := range []string{
		"series:bgm-s",
		"series:manual-cand-s",
		"series:union-dirty-s",
		"series:member-s",
		"book:bgm-nobm-b",
		"book:bgm-auto-b",
		"book:custom-even-book-b",
		"book:cand-b",
		"book:union-dirty-b",
		"book:member-b",
	} {
		if sampledReal[forbidden] {
			t.Fatalf("forbidden cover %s leaked into real-cover sampling! sampledReal=%+v", forbidden, sampledReal)
		}
	}

	// Verify observable skip counters.
	for reason, wantMin := range map[string]int{
		"missing_file":    1,
		"invalid_size":    1,
		"unsafe_name":     1,
		"invalid_version": 1,
	} {
		if rep.SampledThumbnailSkips[reason] < wantMin {
			t.Fatalf("sampledThumbnailSkips[%q] = %d, want >= %d (all=%+v)",
				reason, rep.SampledThumbnailSkips[reason], wantMin, rep.SampledThumbnailSkips)
		}
	}
	if hasSymlink && rep.SampledThumbnailSkips["symlink"] < 1 {
		t.Fatalf("sampledThumbnailSkips[\"symlink\"] = %d, want >= 1 (all=%+v)",
			rep.SampledThumbnailSkips["symlink"], rep.SampledThumbnailSkips)
	}

	// Verify exact ASCII range cleanup preserved canaryXfossilXs & canaryXfossilXb (NOT falsely matched by LIKE '_').
	dstDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	var trickyCnt int
	if err := dstDB.QueryRow(`SELECT COUNT(*) FROM books WHERE id = 'canaryXfossilXb'`).Scan(&trickyCnt); err != nil || trickyCnt != 1 {
		_ = dstDB.Close()
		t.Fatalf("non-sentinel canaryXfossilXb was erroneously deleted! count=%d err=%v", trickyCnt, err)
	}
	_ = dstDB.Close()

	// Part 2: Zero-real-sample safeguard — when eligible direct-thumbnail rows exist in DB
	// yet 0 real thumbnails can be copied from disk, prepare MUST fail clearly!
	srcEmptyDisk := filepath.Join(root, "src-zero-real")
	dstEmptyDisk := filepath.Join(root, "dst-zero-real")
	if err := os.MkdirAll(srcEmptyDisk, 0o700); err != nil {
		t.Fatal(err)
	}
	zStore, err := database.OpenWithOptions(filepath.Join(srcEmptyDisk, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zStore.ClaimAdmin(ctx, "realadmin", "RealAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at)
		 VALUES('lib-z', 'Z', 'local', 'local:z', '/tmp/z', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
		 VALUES('s-z', 'lib-z', 'c-z', 'Z Series', 'Z', 1, '` + now + `', '` + now + `', 's1')`,
		`INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id)
		 VALUES('b-z', 's-z', 'lib-z', 'f:z', 'c-z', 'v1.cbz', 1024, '', 'sha1', '` + mtime + `', 1, '` + now + `', '` + now + `', 's1')`,
		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('b-z', '` + mkVer("f:z") + `', 'missing_on_disk.png', 'image/png', 1, 1, 69, 1, '` + now + `', '` + now + `')`,
	} {
		if _, err := zStore.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := zStore.Close(); err != nil {
		t.Fatal(err)
	}
	var zOut, zErr bytes.Buffer
	err = run(ctx, []string{
		"prepare", "--src-data-dir", srcEmptyDisk, "--dst-data-dir", dstEmptyDisk, "--synth-extmeta-rows", "10",
	}, &zOut, &zErr)
	if err == nil || !strings.Contains(err.Error(), "zero real thumbnails copied") {
		t.Fatalf("expected zero-real-sample safeguard failure, got err=%v", err)
	}
}

func TestCanaryPrepPreserveVersionsReadOnlyAndNoRollback(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(filepath.Join(srcDir, extmetaDirName), 0o700); err != nil {
		t.Fatal(err)
	}

	_, _ = seedRealisticSourceDataDir(t, srcDir)

	// Add sensitive settings (webhook/smb/cookie/auto_scan) + a v2 eligible extmeta sidecar
	// and mark main DB fully upgraded (short_id_v1_ready, series_sort_keys_v2, book_version_v2_ready, FTS v4).
	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	srcUpPath := filepath.Join(srcDir, extmetaDirName, "src_v2.sqlite")
	srcIdxPath := filepath.Join(srcDir, extmetaDirName, "src_v2.index.db")
	if _, err := generateSynthGalleryV1AndLegacySidecar(ctx, srcUpPath, srcIdxPath, 25); err != nil {
		t.Fatal(err)
	}
	scRW, err := openReadWriteSQLite(srcIdxPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
		_ = scRW.Close()
		t.Fatal(err)
	}
	_ = scRW.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	mainRW, err := openReadWriteSQLite(srcMainPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO settings(key, value, updated_at) VALUES
		 ('short_id_v1_ready', '1', '` + now + `'),
		 ('series_sort_keys_v2', '1', '` + now + `'),
		 ('book_version_v2_ready', '1', '` + now + `'),
		 ('search_fts_series_version', 'v4', '` + now + `'),
		 ('search_fts_books_version', 'v4', '` + now + `'),
		 ('notify_webhook_url', 'https://hooks.example.test/secret', '` + now + `'),
		 ('smb_password', 'smb-secret', '` + now + `'),
		 ('cloud_115_cookie', 'UID=secret_cookie', '` + now + `'),
		 ('auto_scan_enabled', 'true', '` + now + `')
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		`INSERT INTO metadata_sources(id, kind, schema_type, name, local_path, sidecar_path, auto_update, online_enabled, enabled, ready, entry_count, created_at, updated_at)
		 VALUES('src_v2', 'offline_sqlite', 'gallery_v1', 'Src V2', '` + srcUpPath + `', '` + srcIdxPath + `', 'weekly', 1, 1, 1, 25, '` + now + `', '` + now + `')`,
	} {
		if _, err := mainRW.ExecContext(ctx, stmt); err != nil {
			_ = mainRW.Close()
			t.Fatalf("seed preserve-versions stmt: %v", err)
		}
	}
	_, _ = mainRW.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = mainRW.Close()

	// Verify openReadOnlySQLite enforces PRAGMA query_only = 1.
	roCheck, err := openReadOnlySQLite(srcMainPath)
	if err != nil {
		t.Fatal(err)
	}
	var queryOnly int
	if err := roCheck.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&queryOnly); err != nil || queryOnly != 1 {
		_ = roCheck.Close()
		t.Fatalf("openReadOnlySQLite PRAGMA query_only = %d (err=%v), want 1", queryOnly, err)
	}
	_ = roCheck.Close()

	srcBgmPath := filepath.Join(srcDir, bangumiDirName, bangumiDBFilename)
	srcFTSPath := filepath.Join(srcDir, bangumiDirName, bangumiFTSFilename)
	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	watched := []string{srcMainPath, srcBgmPath, srcFTSPath, srcUpPath, srcIdxPath}
	before := make(map[string]fileFingerprint, len(watched))
	for _, p := range watched {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
		before[p] = snapshotFile(t, p)
	}

	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
	}, &out, &errBuf); err != nil {
		t.Fatalf("prepare --preserve-versions failed: %v\nstderr=%s", err, errBuf.String())
	}

	// Source files must remain byte-for-byte & mtime untouched.
	for _, p := range watched {
		assertFileUnchanged(t, p, before[p])
	}

	var rep prepareReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("parse report: %v", err)
	}
	if !rep.PreserveVersions || rep.EnsureAuxSurgicalExercise {
		t.Fatalf("unexpected flags in report: preserve=%v surgical=%v", rep.PreserveVersions, rep.EnsureAuxSurgicalExercise)
	}
	if rep.Rollbacks.ShortIDReadyReset || rep.Rollbacks.SeriesSortKeysV2Reset || rep.Rollbacks.BookVersionV2Reset ||
		rep.Rollbacks.MainFTSSeriesVersion != "" || rep.Rollbacks.MainFTSBooksVersion != "" ||
		rep.Rollbacks.BangumiRelIdxDropped || rep.Rollbacks.BangumiTermsVersion != "" ||
		rep.Rollbacks.BangumiFTSVersion != "" || rep.Rollbacks.ExtmetaCJKVersionsSet != 0 {
		t.Fatalf("expected ZERO rollbacks under --preserve-versions, got %+v", rep.Rollbacks)
	}

	// Main DB kept authentic upgrade flags & FTS v4, while air-gap sanitization wiped hashes/secrets.
	dstMainDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer dstMainDB.Close()
	for k, want := range map[string]string{
		shortIDReadySettingKey:      "1",
		seriesSortKeysV2SettingKey:  "1",
		bookVersionV2SettingKey:     "1",
		"search_fts_series_version": "v4",
		"search_fts_books_version":  "v4",
		"update_check_enabled":      "false",
	} {
		got, _ := queryKV(ctx, dstMainDB, "settings", "key", "value", k)
		if got != want {
			t.Fatalf("settings[%s] = %q, want %q", k, got, want)
		}
	}
	for _, wipedKey := range []string{"notify_webhook_url", "smb_password", "cloud_115_cookie", "auto_scan_enabled"} {
		if got, _ := queryKV(ctx, dstMainDB, "settings", "key", "value", wipedKey); got != "" {
			t.Fatalf("sensitive setting %s was not cleared: got=%q", wipedKey, got)
		}
	}
	var adminHash string
	if err := dstMainDB.QueryRow(`SELECT password_hash FROM users WHERE id = 'admin'`).Scan(&adminHash); err != nil {
		t.Fatal(err)
	}
	if adminHash != placeholderAdminHash {
		t.Fatalf("users.password_hash was not replaced with placeholder hash")
	}
	var authAdminHash string
	if err := dstMainDB.QueryRow(`SELECT password_hash FROM auth_admin WHERE id = 1`).Scan(&authAdminHash); err != nil {
		t.Fatal(err)
	}
	if authAdminHash != placeholderAdminHash {
		t.Fatalf("auth_admin.password_hash was not replaced with placeholder hash")
	}

	// Aux DBs kept authentic latest versions untouched (no rollback!).
	dstBgmDB, err := openReadOnlySQLite(filepath.Join(dstDir, bangumiDirName, bangumiDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer dstBgmDB.Close()
	if ver, _ := queryKV(ctx, dstBgmDB, "meta", "key", "value", "terms_schema_version"); ver != "6" {
		t.Fatalf("bangumi terms_schema_version = %q, want preserved 6", ver)
	}
	if hasIdx, _ := indexExists(ctx, dstBgmDB, bangumiRelReverseIndex); !hasIdx {
		t.Fatalf("expected %s preserved under --preserve-versions", bangumiRelReverseIndex)
	}

	dstFTSDB, err := openReadOnlySQLite(filepath.Join(dstDir, bangumiDirName, bangumiFTSFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer dstFTSDB.Close()
	if ver, _ := queryKV(ctx, dstFTSDB, "fts_meta", "key", "value", "fts_schema_version"); ver != "4" {
		t.Fatalf("bangumi fts_schema_version = %q, want preserved 4", ver)
	}

	dstScDB, err := openReadOnlySQLite(filepath.Join(dstDir, extmetaDirName, "src_v2.index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dstScDB.Close()
	if ver, _ := queryKV(ctx, dstScDB, "ext_meta", "key", "value", "cjk_index_version"); ver != "2" {
		t.Fatalf("extmeta cjk_index_version = %q, want preserved 2", ver)
	}
}

func TestCanaryPrepFlatBangumiAndSingleFileMainDBWithAuxFallback(t *testing.T) {
	ctx := t.Context()

	t.Run("root_flat_legacy_bangumi_preserved", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "flat-backup")
		dstDir := filepath.Join(root, "sandbox")
		if err := os.MkdirAll(srcDir, 0o700); err != nil {
			t.Fatal(err)
		}

		store, err := database.OpenWithOptions(filepath.Join(srcDir, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		// Place an authentic legacy v5 bangumi-archive.db directly at root of srcDir (flat layout).
		flatBgm := filepath.Join(srcDir, bangumiDBFilename)
		seedUpgradedBangumiDB(t, flatBgm)
		if err := rollbackBangumiArchive(ctx, flatBgm); err != nil {
			t.Fatal(err)
		}

		past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
		if err := os.Chtimes(flatBgm, past, past); err != nil {
			t.Fatal(err)
		}
		beforeFlat := snapshotFile(t, flatBgm)

		var out, errBuf bytes.Buffer
		if err := run(ctx, []string{
			"prepare",
			"--src-data-dir", srcDir,
			"--dst-data-dir", dstDir,
			"--preserve-versions",
		}, &out, &errBuf); err != nil {
			t.Fatalf("prepare flat bangumi failed: %v\nstderr=%s", err, errBuf.String())
		}
		assertFileUnchanged(t, flatBgm, beforeFlat)

		var rep prepareReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if rep.BangumiArchiveDB == nil || filepath.Clean(rep.BangumiArchiveDB.SrcPath) != filepath.Clean(flatBgm) {
			t.Fatalf("expected flat bangumi cloned from %s, got %+v", flatBgm, rep.BangumiArchiveDB)
		}
		if rep.Rollbacks.BangumiRelIdxDropped {
			t.Fatalf("legacy flat bangumi must be preserved without artificial rollback: %+v", rep.Rollbacks)
		}

		dstBgmPath := filepath.Join(dstDir, bangumiDirName, bangumiDBFilename)
		bgmRO, err := openReadOnlySQLite(dstBgmPath)
		if err != nil {
			t.Fatal(err)
		}
		defer bgmRO.Close()
		if ver, _ := queryKV(ctx, bgmRO, "meta", "key", "value", "terms_schema_version"); ver != "5" {
			t.Fatalf("cloned flat bangumi terms_schema_version = %q, want 5", ver)
		}
		if hasIdx, _ := indexExists(ctx, bgmRO, bangumiRelReverseIndex); hasIdx {
			t.Fatalf("expected legacy flat bangumi without %s preserved as-is", bangumiRelReverseIndex)
		}
	})

	t.Run("single_file_main_db_with_live_aux_fallback_dir", func(t *testing.T) {
		root := t.TempDir()
		singleMain := filepath.Join(root, "historical-snapshot.db")
		auxDir := filepath.Join(root, "live-aux")
		dstDir := filepath.Join(root, "sandbox")
		if err := os.MkdirAll(filepath.Join(auxDir, bangumiDirName), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(auxDir, extmetaDirName), 0o700); err != nil {
			t.Fatal(err)
		}

		store, err := database.OpenWithOptions(singleMain, database.OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ClaimAdmin(ctx, "snapadmin", "SnapPass123!"); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		auxBgm := filepath.Join(auxDir, bangumiDirName, bangumiDBFilename)
		seedUpgradedBangumiDB(t, auxBgm)
		auxUp := filepath.Join(auxDir, extmetaDirName, "fb_gallery.sqlite")
		auxIdx := filepath.Join(auxDir, extmetaDirName, "fb_gallery.index.db")
		if _, err := generateSynthGalleryV1AndLegacySidecar(ctx, auxUp, auxIdx, 30); err != nil {
			t.Fatal(err)
		}
		scRW, err := openReadWriteSQLite(auxIdx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scRW.ExecContext(ctx, `UPDATE ext_meta SET value = '2' WHERE key = 'cjk_index_version'`); err != nil {
			_ = scRW.Close()
			t.Fatal(err)
		}
		_ = scRW.Close()

		past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
		watched := []string{singleMain, auxBgm, auxUp, auxIdx}
		before := make(map[string]fileFingerprint, len(watched))
		for _, p := range watched {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
			before[p] = snapshotFile(t, p)
		}

		// Mutual-exclusion guard: specifying both --src-data-dir and --src-main-db must fail.
		var badOut, badErr bytes.Buffer
		if err := run(ctx, []string{
			"prepare", "--src-data-dir", auxDir, "--src-main-db", singleMain, "--dst-data-dir", dstDir,
		}, &badOut, &badErr); err == nil {
			t.Fatal("expected prepare with both --src-data-dir and --src-main-db to fail")
		}

		var out, errBuf bytes.Buffer
		if err := run(ctx, []string{
			"prepare",
			"--src-main-db", singleMain,
			"--live-aux-fallback-dir", auxDir,
			"--dst-data-dir", dstDir,
			"--preserve-versions",
		}, &out, &errBuf); err != nil {
			t.Fatalf("prepare --src-main-db failed: %v\nstderr=%s", err, errBuf.String())
		}

		for _, p := range watched {
			assertFileUnchanged(t, p, before[p])
		}

		var rep prepareReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if rep.SrcMainDB == "" || rep.BangumiArchiveDB == nil || rep.SynthExtmeta {
			t.Fatalf("unexpected single-file report: %+v", rep)
		}
		if len(rep.ExtmetaSources) != 1 || rep.ExtmetaSources[0].ID != "fb_gallery" || rep.ExtmetaSources[0].Action != "cloned" {
			t.Fatalf("expected fb_gallery cloned from fallback dir, got %+v", rep.ExtmetaSources)
		}

		// Verify cloned fallback sidecar registered in sandbox metadata_sources and kept at v2.
		dstMainDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
		if err != nil {
			t.Fatal(err)
		}
		defer dstMainDB.Close()
		var cnt int
		if err := dstMainDB.QueryRow(`SELECT COUNT(*) FROM metadata_sources WHERE id = 'fb_gallery' AND enabled = 1 AND ready = 1`).Scan(&cnt); err != nil || cnt != 1 {
			t.Fatalf("fallback extmeta source not registered in sandbox main DB: cnt=%d err=%v", cnt, err)
		}
		dstScDB, err := openReadOnlySQLite(filepath.Join(dstDir, extmetaDirName, "fb_gallery.index.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer dstScDB.Close()
		if ver, _ := queryKV(ctx, dstScDB, "ext_meta", "key", "value", "cjk_index_version"); ver != "2" {
			t.Fatalf("fallback sidecar cjk_index_version = %q, want preserved 2", ver)
		}
	})
}

func TestCanaryPrepEnsureAuxSurgicalExerciseContrast(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _ = seedRealisticSourceDataDir(t, srcDir)

	// Mark main DB fully upgraded (v4 FTS + ready flags).
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rw, err := openReadWriteSQLite(filepath.Join(srcDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rw.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES
  ('short_id_v1_ready', '1', ?),
  ('series_sort_keys_v2', '1', ?),
  ('book_version_v2_ready', '1', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, now, now, now); err != nil {
		_ = rw.Close()
		t.Fatal(err)
	}
	_, _ = rw.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = rw.Close()

	// Case 1: --preserve-versions WITHOUT --ensure-aux-surgical-exercise (Track 2):
	// zero aux rollbacks and zero synthetic v1 sidecar injection.
	dstTrack2 := filepath.Join(root, "track2")
	var out2, err2 bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstTrack2,
		"--preserve-versions", "--synth-extmeta-rows", "50",
	}, &out2, &err2); err != nil {
		t.Fatalf("track2 prepare failed: %v\nstderr=%s", err, err2.String())
	}
	var rep2 prepareReport
	if err := json.Unmarshal(out2.Bytes(), &rep2); err != nil {
		t.Fatal(err)
	}
	if rep2.SynthExtmeta || rep2.Rollbacks.BangumiRelIdxDropped || rep2.Rollbacks.BangumiTermsVersion != "" ||
		rep2.Rollbacks.BangumiFTSVersion != "" || rep2.Rollbacks.ExtmetaCJKVersionsSet != 0 {
		t.Fatalf("track2 must have zero aux surgical exercise, got rep=%+v", rep2)
	}

	// Case 2: --preserve-versions WITH --ensure-aux-surgical-exercise (Track 1):
	// main DB STILL preserves all version markers, while latest v6 Bangumi rolls back to v5
	// (+ drops reverse index), FTS rolls back to v3, and synthetic v1 extmeta is generated!
	dstTrack1 := filepath.Join(root, "track1")
	var out1, err1 bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcDir, "--dst-data-dir", dstTrack1,
		"--preserve-versions", "--ensure-aux-surgical-exercise", "--synth-extmeta-rows", "50",
	}, &out1, &err1); err != nil {
		t.Fatalf("track1 prepare failed: %v\nstderr=%s", err, err1.String())
	}
	var rep1 prepareReport
	if err := json.Unmarshal(out1.Bytes(), &rep1); err != nil {
		t.Fatal(err)
	}
	if !rep1.EnsureAuxSurgicalExercise || !rep1.SynthExtmeta || rep1.SynthExtmetaRows != 50 ||
		!rep1.Rollbacks.BangumiRelIdxDropped || rep1.Rollbacks.BangumiTermsVersion != "5" ||
		rep1.Rollbacks.BangumiFTSVersion != "3" || rep1.Rollbacks.ExtmetaCJKVersionsSet != 1 {
		t.Fatalf("track1 expected aux surgical exercise, got rep=%+v", rep1)
	}
	if rep1.Rollbacks.ShortIDReadyReset || rep1.Rollbacks.SeriesSortKeysV2Reset || rep1.Rollbacks.BookVersionV2Reset {
		t.Fatalf("track1 with --preserve-versions must NOT roll back main DB flags: %+v", rep1.Rollbacks)
	}

	// Verify main DB flags preserved while Bangumi was rolled back to v5.
	mainRO, err := openReadOnlySQLite(filepath.Join(dstTrack1, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := queryKV(ctx, mainRO, "settings", "key", "value", bookVersionV2SettingKey); v != "1" {
		_ = mainRO.Close()
		t.Fatalf("track1 main book_version_v2_ready = %q, want preserved 1", v)
	}
	_ = mainRO.Close()

	bgmRO, err := openReadOnlySQLite(filepath.Join(dstTrack1, bangumiDirName, bangumiDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := queryKV(ctx, bgmRO, "meta", "key", "value", "terms_schema_version"); v != "5" {
		_ = bgmRO.Close()
		t.Fatalf("track1 bangumi terms_schema_version = %q, want 5", v)
	}
	if hasIdx, _ := indexExists(ctx, bgmRO, bangumiRelReverseIndex); hasIdx {
		_ = bgmRO.Close()
		t.Fatalf("track1 expected %s dropped for surgical exercise", bangumiRelReverseIndex)
	}
	_ = bgmRO.Close()

	// Case 3: Source Bangumi ALREADY old (v4) + --ensure-aux-surgical-exercise -> preserve v4 untouched!
	srcOldBgm := filepath.Join(root, "src-old-bgm")
	dstOldBgm := filepath.Join(root, "dst-old-bgm")
	if err := os.MkdirAll(filepath.Join(srcOldBgm, bangumiDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	s3, err := database.OpenWithOptions(filepath.Join(srcOldBgm, mainDBFilename), database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	_ = s3.Close()
	oldBgmPath := filepath.Join(srcOldBgm, bangumiDirName, bangumiDBFilename)
	seedUpgradedBangumiDB(t, oldBgmPath)
	oldBgmRW, err := openReadWriteSQLite(oldBgmPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldBgmRW.ExecContext(ctx, `
UPDATE meta SET value = '4' WHERE key = 'terms_schema_version';
DROP INDEX IF EXISTS `+bangumiRelReverseIndex); err != nil {
		_ = oldBgmRW.Close()
		t.Fatal(err)
	}
	_ = oldBgmRW.Close()

	var out3, err3 bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", srcOldBgm, "--dst-data-dir", dstOldBgm,
		"--preserve-versions", "--ensure-aux-surgical-exercise", "--synth-extmeta-rows", "20",
	}, &out3, &err3); err != nil {
		t.Fatalf("old-bgm prepare failed: %v\nstderr=%s", err, err3.String())
	}
	bgm3RO, err := openReadOnlySQLite(filepath.Join(dstOldBgm, bangumiDirName, bangumiDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer bgm3RO.Close()
	if v, _ := queryKV(ctx, bgm3RO, "meta", "key", "value", "terms_schema_version"); v != "4" {
		t.Fatalf("already-old bangumi terms_schema_version = %q, want authentic 4 (not overwritten to 5)", v)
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

func TestCanaryPrepPreV470SchemaEndToEndPrepareUpgradeAuditAndThumbnailProbes(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "pre-v470-src")
	thumbsDir := filepath.Join(root, "live-thumbs")
	dstDir := filepath.Join(root, "sandbox")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(thumbsDir, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}

	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	seedPreV470LegacyMainDB(t, srcMainPath)

	// Provide ONLY 2 real matching thumbnails in --thumbs-src-dir so the remaining >= 13
	// real series probes exercise existing-row & new-row non-placeholder PNG materialization.
	thumb1Bytes, err := makeDeterministicProbePNG("external-thumb-1")
	if err != nil {
		t.Fatal(err)
	}
	thumb2Bytes, err := makeDeterministicProbePNG("external-thumb-2")
	if err != nil {
		t.Fatal(err)
	}
	t1Path := filepath.Join(thumbsDir, filepath.FromSlash(seriesThumbsRelDir), "s_legacy_001.png")
	t2Path := filepath.Join(thumbsDir, "thumbnails", "s_legacy_002.png")
	if err := os.WriteFile(t1Path, thumb1Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(t2Path, thumb2Bytes, 0o600); err != nil {
		t.Fatal(err)
	}

	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	for _, p := range []string{srcMainPath, t1Path, t2Path} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	beforeSrcMain := snapshotFile(t, srcMainPath)
	beforeT1 := snapshotFile(t, t1Path)
	beforeT2 := snapshotFile(t, t2Path)

	// 1. Run `canaryprep prepare --preserve-versions --thumbs-src-dir` on pre-v4.7.0 backup.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
		"--thumbs-src-dir", thumbsDir,
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("prepare pre-v4.7.0 failed: %v\nstderr=%s", err, prepErr.String())
	}

	// Source DB and --thumbs-src-dir files remain 100% untouched.
	assertFileUnchanged(t, srcMainPath, beforeSrcMain)
	assertFileUnchanged(t, t1Path, beforeT1)
	assertFileUnchanged(t, t2Path, beforeT2)

	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("parse prepare JSON: %v", err)
	}
	if !prepRep.SentinelsInjected || prepRep.SentinelCapabilities == nil {
		t.Fatalf("expected sentinels & capabilities populated, got %+v", prepRep)
	}
	if prepRep.SentinelCapabilities.BookThumbnails || prepRep.SentinelCapabilities.EPUBLayoutVersion || prepRep.SentinelCapabilities.Kobo {
		t.Fatalf("expected absent pre-v4.7.0 tables/cols marked false in SentinelCapabilities, got %+v", *prepRep.SentinelCapabilities)
	}
	if !prepRep.SentinelCapabilities.SeriesThumbnails || !prepRep.SentinelCapabilities.ZipIndexes || !prepRep.SentinelCapabilities.Union {
		t.Fatalf("expected present pre-v4.7.0 tables marked true in SentinelCapabilities, got %+v", *prepRep.SentinelCapabilities)
	}

	realThumbCnt := 0
	for _, item := range prepRep.SampledThumbnails {
		if item.ExpectedSHA256 == "" {
			t.Fatalf("sampled thumbnail missing expected_sha256: %+v", item)
		}
		if !item.IsSentinel {
			realThumbCnt++
		}
	}
	if realThumbCnt < 15 {
		t.Fatalf("expected >= 15 real accessible thumbnails with --thumbs-src-dir, got %d (total=%d)",
			realThumbCnt, len(prepRep.SampledThumbnails))
	}

	prepReportPath := filepath.Join(root, "pre470-prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Run real database.OpenWithOptions + RunStartupUpgrade (authentic pre-v4.7.0 -> current migration).
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	upStore, err := database.OpenWithOptions(dstMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("database.OpenWithOptions on pre-v4.7.0 sandbox: %v", err)
	}
	if err := upStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = upStore.Close()
		t.Fatalf("RunStartupUpgrade on pre-v4.7.0 sandbox: %v", err)
	}
	if err := upStore.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Run `canaryprep audit-upgraded` -> 9-dim conservation + 5 sentinels + resolved TSID probes ALL PASS!
	var auditOut, auditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
	}, &auditOut, &auditErr); err != nil {
		t.Fatalf("audit-upgraded failed: %v\nstdout=%s\nstderr=%s", err, auditOut.String(), auditErr.String())
	}
	var auditRep verifyReport
	if err := json.Unmarshal(auditOut.Bytes(), &auditRep); err != nil {
		t.Fatalf("parse audit-upgraded JSON: %v", err)
	}
	if !auditRep.Passed || auditRep.ConservationAudit == nil || !auditRep.ConservationAudit.Passed || !auditRep.ConservationAudit.SentinelsVerified {
		t.Fatalf("expected audit-upgraded PASS, got %+v", auditRep)
	}
	if auditRep.ConservationAudit.Post.SeriesTotal != 16 || auditRep.ConservationAudit.Post.BooksTotal != 16 ||
		auditRep.ConservationAudit.Post.ValidSeriesThumbnails != 15 || auditRep.ConservationAudit.Post.ValidZipIndexes != 6 ||
		auditRep.ConservationAudit.Post.ReadProgressTotal != 5 || auditRep.ConservationAudit.Post.ReadProgressCompleted != 2 ||
		auditRep.ConservationAudit.Post.CollectionSeriesTotal != 3 || auditRep.ConservationAudit.Post.ReadlistBooksTotal != 2 ||
		auditRep.ConservationAudit.Post.SeriesTagsTotal == nil || *auditRep.ConservationAudit.Post.SeriesTagsTotal != 4 {
		t.Fatalf("unexpected post-upgrade conservation counts: %+v", auditRep.ConservationAudit.Post)
	}

	// 4. Run `canaryprep resolve-thumbnail-probes --expect-upgraded` and verify >= 15 real TSID bare /thumbnail probes.
	var probeOut, probeErr bytes.Buffer
	if err := run(ctx, []string{
		"resolve-thumbnail-probes",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &probeOut, &probeErr); err != nil {
		t.Fatalf("resolve-thumbnail-probes failed: %v\nstdout=%s\nstderr=%s", err, probeOut.String(), probeErr.String())
	}
	var probeRep resolveThumbnailProbesReport
	if err := json.Unmarshal(probeOut.Bytes(), &probeRep); err != nil {
		t.Fatalf("parse resolve-thumbnail-probes JSON: %v", err)
	}
	if !probeRep.Passed || len(probeRep.Probes) < 15 {
		t.Fatalf("expected >= 15 resolved probes, got passed=%v count=%d", probeRep.Passed, len(probeRep.Probes))
	}
	for _, p := range probeRep.Probes {
		if !id.IsCanonicalTSID(p.PublicID) {
			t.Fatalf("probe %+v publicId is not canonical TSID", p)
		}
		if strings.Contains(p.Endpoint, "placeholder") || !strings.HasSuffix(p.Endpoint, "/thumbnail") {
			t.Fatalf("probe %+v endpoint must be bare /thumbnail without placeholder", p)
		}
		if p.ExpectedSHA256 == "" {
			t.Fatalf("probe %+v missing expected_sha256", p)
		}
	}

	// 5. Boot real MangaAlpha app on the upgraded sandbox and probe EVERY bare /thumbnail URL via HTTP.
	keyBytes, err := os.ReadFile(prepRep.APIKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dstDir,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New on upgraded pre-v4.7.0 sandbox: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = a.Shutdown(shutCtx)
		cancel()
		_ = a.Close()
		if exitErr := <-errCh; exitErr != nil {
			t.Logf("app exit: %v", exitErr)
		}
	}()

	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if err := waitForHealthNotUpgrading(ctx, httpClient, origin, 15*time.Second); err != nil {
		t.Fatal(err)
	}

	for _, p := range probeRep.Probes {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+p.Endpoint, nil)
		req.Header.Set("X-API-Key", string(keyBytes))
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			t.Fatalf("GET %s failed: %v", p.Endpoint, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s (%s %s) = %d, want 200 (body=%q)", p.Endpoint, p.Kind, p.InternalID, res.StatusCode, string(body))
		}
		if gotHash := sha256HexBytes(body); gotHash != p.ExpectedSHA256 {
			t.Fatalf("GET %s sha256 = %s, want %s", p.Endpoint, gotHash, p.ExpectedSHA256)
		}
		img, _, decErr := image.Decode(bytes.NewReader(body))
		if decErr != nil {
			t.Fatalf("GET %s invalid image bytes: %v", p.Endpoint, decErr)
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0xffff {
			t.Fatalf("GET %s returned transparent pixel alpha=%x, want opaque non-placeholder", p.Endpoint, alpha)
		}
	}

	// 6. Verify resolveEntityForAudit id_aliases fallback when a PK is rewritten.
	aliasDBPath := filepath.Join(root, "alias-check.db")
	aliasDB, err := sql.Open("sqlite", database.SQLiteFileURI(aliasDBPath, "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer aliasDB.Close()
	if _, err := aliasDB.ExecContext(ctx, `
CREATE TABLE series (id TEXT PRIMARY KEY, short_id TEXT NOT NULL DEFAULT '', cid TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '');
CREATE TABLE id_aliases (old_id TEXT PRIMARY KEY, new_id TEXT NOT NULL);
INSERT INTO series(id, short_id, cid, name) VALUES('01J9ABCDEF123', '01J9ABCDEF123', 'cid_alias_1', 'Alias Series');
INSERT INTO id_aliases(old_id, new_id) VALUES('s_old_long_id', '01J9ABCDEF123');
`); err != nil {
		t.Fatal(err)
	}
	resID, pubID, ok := resolveEntityForAudit(ctx, aliasDB, "series", "s_old_long_id", "cid", "cid_alias_1")
	if !ok || resID != "01J9ABCDEF123" || pubID != "01J9ABCDEF123" {
		t.Fatalf("id_aliases resolution = (%q, %q, %v), want (01J9ABCDEF123, 01J9ABCDEF123, true)", resID, pubID, ok)
	}
}

func TestCanaryPrepTrack1AdjacentUpgradedEndToEnd(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "track1-src")
	dstDir := filepath.Join(root, "track1-sandbox")
	if err := os.MkdirAll(filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a genuine already-upgraded Track 1 source data directory:
	// seed realistic data + real series/book thumbnails, then run real
	// database.OpenWithOptions + RunStartupUpgrade so all real rows possess
	// canonical 13-char TSIDs, aligned sort keys, aligned derived versions,
	// FTS v4, and ready markers ('1').
	_, _ = seedRealisticSourceDataDir(t, srcDir)

	srcMainPath := filepath.Join(srcDir, mainDBFilename)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sThumbBytes, err := makeDeterministicProbePNG("track1-real-series-1")
	if err != nil {
		t.Fatal(err)
	}
	bThumbBytes, err := makeDeterministicProbePNG("track1-real-book-1")
	if err != nil {
		t.Fatal(err)
	}
	sThumbPath := filepath.Join(srcDir, filepath.FromSlash(seriesThumbsRelDir), "ser-1.png")
	bThumbPath := filepath.Join(srcDir, filepath.FromSlash(bookThumbsRelDir), "book-1.png")
	if err := os.WriteFile(sThumbPath, sThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bThumbPath, bThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Attach valid thumbnails + zip_indexes + read progress to the source book/series
	// and clear readiness flags so RunStartupUpgrade migrates the source DB cleanly.
	srcRW, err := openReadWriteSQLite(srcMainPath)
	if err != nil {
		t.Fatal(err)
	}
	bookVer := canaryBookVersion(canaryBookRow{
		fileID: "file-1",
		name:   "vol01.cbz",
		size:   1024,
	})
	for _, stmt := range []string{
		`INSERT INTO series_thumbnails(series_id, source_book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('ser-1', 'book-1', '` + bookVer + `', 'ser-1.png', 'image/png', 8, 8, ` + fmt.Sprintf("%d", len(sThumbBytes)) + `, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_thumbnails(book_id, source_version, path, media_type, width, height, size, generation_duration_ns, created_at, updated_at)
		 VALUES('book-1', '` + bookVer + `', 'book-1.png', 'image/png', 8, 8, ` + fmt.Sprintf("%d", len(bThumbBytes)) + `, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
		 VALUES('book-1', '` + bookVer + `', 2, '[{"number":1,"name":"001.png","mediaType":"image/png","size":64}]', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, read_date, completed_at, updated_at)
		 VALUES('admin', 'book-1', 'ser-1', 0, 5, '` + now + `', NULL, '` + now + `')`,
		`DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2', 'book_version_v2_ready')`,
	} {
		if _, err := srcRW.ExecContext(ctx, stmt); err != nil {
			_ = srcRW.Close()
			t.Fatalf("seed track1 source stmt (%s): %v", stmt, err)
		}
	}
	_, _ = srcRW.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = srcRW.Close()

	srcStore, err := database.OpenWithOptions(srcMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("open source store for authentic upgrade: %v", err)
	}
	if err := srcStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = srcStore.Close()
		t.Fatalf("upgrade track1 source store: %v", err)
	}
	if err := srcStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Snapshot source files before prepare to prove 0-byte writes to source.
	srcBgmPath := filepath.Join(srcDir, bangumiDirName, bangumiDBFilename)
	srcFTSPath := filepath.Join(srcDir, bangumiDirName, bangumiFTSFilename)
	past := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	watched := []string{srcMainPath, srcBgmPath, srcFTSPath, sThumbPath, bThumbPath}
	before := make(map[string]fileFingerprint, len(watched))
	for _, p := range watched {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
		before[p] = snapshotFile(t, p)
	}

	// 1. Run `canaryprep prepare --preserve-versions --ensure-aux-surgical-exercise`.
	var prepOut, prepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
		"--ensure-aux-surgical-exercise",
		"--synth-extmeta-rows", "50",
	}, &prepOut, &prepErr); err != nil {
		t.Fatalf("track1 prepare failed: %v\nstderr=%s", err, prepErr.String())
	}
	for _, p := range watched {
		assertFileUnchanged(t, p, before[p])
	}

	var prepRep prepareReport
	if err := json.Unmarshal(prepOut.Bytes(), &prepRep); err != nil {
		t.Fatalf("decode track1 prepare JSON: %v", err)
	}
	if !prepRep.PreserveVersions || !prepRep.EnsureAuxSurgicalExercise || !prepRep.SentinelsInjected {
		t.Fatalf("unexpected track1 prepare flags: %+v", prepRep)
	}
	if prepRep.Rollbacks.ShortIDReadyReset || prepRep.Rollbacks.SeriesSortKeysV2Reset || prepRep.Rollbacks.BookVersionV2Reset ||
		prepRep.Rollbacks.MainFTSSeriesVersion != "" || prepRep.Rollbacks.MainFTSBooksVersion != "" {
		t.Fatalf("track1 must preserve main DB version markers, got rollbacks=%+v", prepRep.Rollbacks)
	}
	if !prepRep.Rollbacks.BangumiRelIdxDropped || prepRep.Rollbacks.BangumiTermsVersion != "5" ||
		prepRep.Rollbacks.BangumiFTSVersion != "3" || !prepRep.SynthExtmeta || prepRep.Rollbacks.ExtmetaCJKVersionsSet != 1 {
		t.Fatalf("track1 expected auxiliary surgical exercise rollbacks, got %+v", prepRep.Rollbacks)
	}

	prepReportPath := filepath.Join(root, "track1-prepare-report.json")
	if err := os.WriteFile(prepReportPath, prepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify BEFORE booting server that all 5 tables have 0 empty short_id (including all injected sentinels)
	// and that S4 union zip_indexes are pre-populated in canonical aligned state.
	dstMainPath := filepath.Join(dstDir, mainDBFilename)
	preCheckDB, err := openReadOnlySQLite(dstMainPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		var emptyCnt int
		if err := preCheckDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl+` WHERE short_id = ''`).Scan(&emptyCnt); err != nil || emptyCnt != 0 {
			_ = preCheckDB.Close()
			t.Fatalf("track1 pre-boot empty short_id count in %s = %d (err=%v), want 0", tbl, emptyCnt, err)
		}
	}
	var s4ZipCnt int
	if err := preCheckDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id IN (?, ?, ?)`,
		canaryFossilBookS4ID, canaryFossilBookS4S2ID, canaryFossilBookS4S3ID,
	).Scan(&s4ZipCnt); err != nil || s4ZipCnt != 3 {
		_ = preCheckDB.Close()
		t.Fatalf("track1 pre-boot S4 union zip_indexes count = %d (err=%v), want 3", s4ZipCnt, err)
	}
	_ = preCheckDB.Close()

	// 2. Real `database.OpenWithOptions` + `RunStartupUpgrade`: confirm server SKIPS main-DB migration!
	chkStore, err := database.OpenWithOptions(dstMainPath, database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatalf("open track1 sandbox store: %v", err)
	}
	needsUpgrade, err := chkStore.NeedsStartupUpgrade(ctx)
	if err != nil {
		_ = chkStore.Close()
		t.Fatalf("NeedsStartupUpgrade: %v", err)
	}
	if needsUpgrade {
		_ = chkStore.Close()
		t.Fatal("expected already-upgraded Track 1 main DB to skip main migration (NeedsStartupUpgrade == false)")
	}
	if err := chkStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = chkStore.Close()
		t.Fatalf("RunStartupUpgrade on Track 1 sandbox: %v", err)
	}
	if err := chkStore.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Boot real MangaAlpha app so auxiliary surgical upgrades (Bangumi v5->v6 + rev idx,
	// Bangumi FTS v3->v4, synthetic Extmeta v1->v2) execute, then probe EVERY bare /thumbnail URL via HTTP.
	keyBytes, err := os.ReadFile(prepRep.APIKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dstDir,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          10 * time.Millisecond,
			FTSStartDelay:           10 * time.Millisecond,
			GalleryMaintenanceDelay: 10 * time.Millisecond,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New on Track 1 sandbox: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start on Track 1 sandbox: %v", err)
	}
	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if err := waitForHealthNotUpgrading(ctx, httpClient, origin, 30*time.Second); err != nil {
		_ = a.Close()
		t.Fatal(err)
	}

	// Wait for auxiliary DB surgical upgrades to finish converging.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var pollOut, pollErr bytes.Buffer
		if run(ctx, []string{"verify", "--data-dir", dstDir, "--expect-upgraded", "--prepare-report", prepReportPath}, &pollOut, &pollErr) == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = a.Close()
			t.Fatalf("timed out waiting for Track 1 aux surgical upgrades; last verify output:\n%s", pollOut.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 4. Run `resolve-thumbnail-probes --expect-upgraded` and probe EVERY bare /thumbnail URL via HTTP!
	var probeOut, probeErr bytes.Buffer
	if err := run(ctx, []string{
		"resolve-thumbnail-probes",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &probeOut, &probeErr); err != nil {
		_ = a.Close()
		t.Fatalf("resolve-thumbnail-probes --expect-upgraded failed: %v\nstdout=%s\nstderr=%s",
			err, probeOut.String(), probeErr.String())
	}
	var probeRep resolveThumbnailProbesReport
	if err := json.Unmarshal(probeOut.Bytes(), &probeRep); err != nil {
		_ = a.Close()
		t.Fatalf("decode probe report: %v", err)
	}
	if !probeRep.Passed || len(probeRep.Probes) < 6 {
		_ = a.Close()
		t.Fatalf("expected >= 6 probes (4 sentinels + 2 real), got passed=%v count=%d", probeRep.Passed, len(probeRep.Probes))
	}
	for _, p := range probeRep.Probes {
		if !id.IsCanonicalTSID(p.PublicID) {
			_ = a.Close()
			t.Fatalf("probe %+v publicId is not canonical 13-char TSID", p)
		}
		if strings.Contains(p.Endpoint, "placeholder") || !strings.HasSuffix(p.Endpoint, "/thumbnail") {
			_ = a.Close()
			t.Fatalf("probe %+v endpoint must be bare /thumbnail", p)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+p.Endpoint, nil)
		req.Header.Set("X-API-Key", string(keyBytes))
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s failed: %v", p.Endpoint, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			_ = a.Close()
			t.Fatalf("GET %s (%s %s) = %d, want 200 (body=%q)", p.Endpoint, p.Kind, p.InternalID, res.StatusCode, string(body))
		}
		if gotHash := sha256HexBytes(body); gotHash != p.ExpectedSHA256 {
			_ = a.Close()
			t.Fatalf("GET %s sha256 = %s, want %s", p.Endpoint, gotHash, p.ExpectedSHA256)
		}
		img, _, decErr := image.Decode(bytes.NewReader(body))
		if decErr != nil {
			_ = a.Close()
			t.Fatalf("GET %s invalid image bytes: %v", p.Endpoint, decErr)
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0xffff {
			_ = a.Close()
			t.Fatalf("GET %s returned transparent pixel alpha=%x, want opaque non-placeholder", p.Endpoint, alpha)
		}
	}

	shutCtx, cancelShut := context.WithTimeout(ctx, 10*time.Second)
	defer cancelShut()
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	select {
	case srvErr := <-errCh:
		if srvErr != nil {
			t.Fatalf("server exited with error: %v", srvErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server exit channel")
	}

	// 5. Post-shutdown `audit-upgraded --expect-upgraded` -> 100% PASS (main + aux + 9-dim conservation + S1-S5)!
	var auditOut, auditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded",
		"--data-dir", dstDir,
		"--prepare-report", prepReportPath,
		"--expect-upgraded",
	}, &auditOut, &auditErr); err != nil {
		t.Fatalf("audit-upgraded --expect-upgraded failed: %v\nstdout=%s\nstderr=%s",
			err, auditOut.String(), auditErr.String())
	}
	var auditRep verifyReport
	if err := json.Unmarshal(auditOut.Bytes(), &auditRep); err != nil {
		t.Fatalf("decode audit-upgraded JSON: %v", err)
	}
	if !auditRep.Passed ||
		auditRep.ConservationAudit == nil ||
		!auditRep.ConservationAudit.Passed ||
		!auditRep.ConservationAudit.SentinelsVerified ||
		auditRep.ShortIDReady != "1" ||
		auditRep.SeriesSortKeysV2 != "1" ||
		auditRep.BookVersionV2Ready != "1" ||
		auditRep.BangumiTermsVersion != "6" ||
		!auditRep.BangumiRelRevIndex ||
		auditRep.BangumiFTSVersion != "4" ||
		len(auditRep.Sidecars) != 1 ||
		auditRep.Sidecars[0].CJKIndexVersion != "2" {
		t.Fatalf("unexpected Track 1 audit-upgraded report: %+v", auditRep)
	}

	// 6. Partial-flag adaptability (v4.7.1 state: short_id_v1_ready='1' & series_sort_keys_v2='1',
	// book_version_v2_ready absent): sentinels get canonical TSIDs + aligned mtimes, legacy derived
	// versions + omitted S4 zip_indexes; RunStartupUpgrade runs Path 3 and audit-upgraded PASSES!
	partialSrc := filepath.Join(root, "partial-v471-src")
	partialDst := filepath.Join(root, "partial-v471-dst")
	if err := os.MkdirAll(filepath.Join(partialSrc, filepath.FromSlash(seriesThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(partialSrc, filepath.FromSlash(bookThumbsRelDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialSrc, filepath.FromSlash(seriesThumbsRelDir), "ser-1.png"), sThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialSrc, filepath.FromSlash(bookThumbsRelDir), "book-1.png"), bThumbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumIntoReadOnly(ctx, srcMainPath, filepath.Join(partialSrc, mainDBFilename)); err != nil {
		t.Fatal(err)
	}
	pRW, err := openReadWriteSQLite(filepath.Join(partialSrc, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pRW.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, bookVersionV2SettingKey); err != nil {
		_ = pRW.Close()
		t.Fatal(err)
	}
	_, _ = pRW.ExecContext(ctx, `PRAGMA journal_mode = DELETE`)
	_ = pRW.Close()

	var pPrepOut, pPrepErr bytes.Buffer
	if err := run(ctx, []string{
		"prepare", "--src-data-dir", partialSrc, "--dst-data-dir", partialDst, "--preserve-versions",
	}, &pPrepOut, &pPrepErr); err != nil {
		t.Fatalf("partial prepare failed: %v\nstderr=%s", err, pPrepErr.String())
	}
	pPrepPath := filepath.Join(root, "partial-prepare.json")
	if err := os.WriteFile(pPrepPath, pPrepOut.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-upgrade: S4 union zip_indexes must still be absent (left for Path 3 resurrection),
	// while sentinel short_ids are already canonical 13-char TSIDs.
	pRO, err := openReadOnlySQLite(filepath.Join(partialDst, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	var pS4ZipCnt, pEmptyShort int
	_ = pRO.QueryRowContext(ctx, `SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id IN (?, ?, ?)`,
		canaryFossilBookS4ID, canaryFossilBookS4S2ID, canaryFossilBookS4S3ID).Scan(&pS4ZipCnt)
	_ = pRO.QueryRowContext(ctx, `SELECT COUNT(*) FROM books WHERE short_id = ''`).Scan(&pEmptyShort)
	_ = pRO.Close()
	if pS4ZipCnt != 0 || pEmptyShort != 0 {
		t.Fatalf("partial pre-upgrade expected (s4Zip=0, emptyShort=0), got (%d, %d)", pS4ZipCnt, pEmptyShort)
	}

	pStore, err := database.OpenWithOptions(filepath.Join(partialDst, mainDBFilename), database.OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pStore.RunStartupUpgrade(ctx, nil); err != nil {
		_ = pStore.Close()
		t.Fatalf("partial RunStartupUpgrade: %v", err)
	}
	if err := pStore.Close(); err != nil {
		t.Fatal(err)
	}

	var pAuditOut, pAuditErr bytes.Buffer
	if err := run(ctx, []string{
		"audit-upgraded", "--data-dir", partialDst, "--prepare-report", pPrepPath, "--expect-upgraded",
	}, &pAuditOut, &pAuditErr); err != nil {
		t.Fatalf("partial audit-upgraded failed: %v\nstdout=%s\nstderr=%s", err, pAuditOut.String(), pAuditErr.String())
	}
}
