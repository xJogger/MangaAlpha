package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

func seedLegacyV46Database(t *testing.T, dbPath string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rwc"))
	if err != nil {
		t.Fatalf("open legacy seed db: %v", err)
	}
	defer db.Close()

	// Build a pre-v4.7 schema lacking short_id, content_updated_at, sort_created_at,
	// sort_modified_at on books and ingest_batch_at/latest_book_content_updated_at on series,
	// with legacy expression-based book sort indexes.
	legacySchema := schema
	for _, rm := range []string{
		"  short_id TEXT NOT NULL DEFAULT '',\n",
		"  ingest_batch_at TEXT NOT NULL DEFAULT '',\n",
		"  latest_book_content_updated_at TEXT NOT NULL DEFAULT '',\n",
		"  content_updated_at TEXT NOT NULL DEFAULT '',\n",
		"  sort_created_at TEXT NOT NULL DEFAULT '',\n",
		"  sort_modified_at TEXT NOT NULL DEFAULT '',\n",
	} {
		legacySchema = strings.ReplaceAll(legacySchema, rm, "")
	}
	if _, err := db.ExecContext(ctx, legacySchema); err != nil {
		t.Fatalf("exec legacy schema: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS idx_books_sort_mod ON books(COALESCE(file_modified_at, updated_at) DESC, name COLLATE NOCASE ASC, id ASC, library_id);
CREATE INDEX IF NOT EXISTS idx_books_sort_cre ON books(COALESCE(file_created_at, created_at) DESC, name COLLATE NOCASE ASC, id ASC, library_id);
CREATE INDEX IF NOT EXISTS idx_books_lib_sort_mod ON books(library_id, COALESCE(file_modified_at, updated_at) DESC, name COLLATE NOCASE ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_books_lib_sort_cre ON books(library_id, COALESCE(file_created_at, created_at) DESC, name COLLATE NOCASE ASC, id ASC);
`); err != nil {
		t.Fatalf("create legacy expression indexes: %v", err)
	}

	// Libraries: 2 physical members + 1 union library + 1 standalone physical library.
	if _, err := db.ExecContext(ctx, `
INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, created_at, updated_at) VALUES
  ('l_phys_a', 'Phys A', 'local', 'local:a', '/tmp/a', 1, '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z'),
  ('l_phys_b', 'Phys B', 'local', 'local:b', '/tmp/b', 1, '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z'),
  ('l_union',  'Union',  'union', 'union:u1', '',       1, '2025-05-01T00:00:00Z', '2025-05-01T00:00:00Z'),
  ('l_solo',   'Solo',   'local', 'local:s', '/tmp/s', 1, '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z');
INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at) VALUES
  ('l_union', 'l_phys_a', 1, '2025-05-01T00:00:00Z'),
  ('l_union', 'l_phys_b', 2, '2025-05-01T00:00:00Z');
`); err != nil {
		t.Fatalf("seed libraries: %v", err)
	}

	// Completed scan_runs window for l_solo: [08:00:00 - 1s, 08:30:00 + 5s].
	if _, err := db.ExecContext(ctx, `
INSERT INTO scan_runs(id, library_id, status, trigger_type, started_at, completed_at, created_at) VALUES
  ('sr-1', 'l_solo', 'success', 'manual', '2025-06-01T08:00:00Z', '2025-06-01T08:30:00Z', '2025-06-01T08:00:00Z');
`); err != nil {
		t.Fatalf("seed scan_runs: %v", err)
	}

	// Deliberately insert union series BEFORE physical series to exercise deferred union resolution
	// when union rowid < physical source rowid.
	if _, err := db.ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, file_modified_at, created_at, updated_at, seen_scan_id) VALUES
  ('s_union_1', 'l_union',  'u:work', 'Shared Work', 'shared-work', '2024-02-01T00:00:00Z', '2025-05-01T00:00:00Z', '2025-05-01T00:00:00Z', 'u-1'),
  ('s_phys_a1', 'l_phys_a', 'a:work', 'Shared Work', 'shared-work', '1970-01-01T00:00:00Z', '2024-03-01T10:00:00Z', '2025-06-01T00:00:00Z', 'a-1'),
  ('s_phys_b1', 'l_phys_b', 'b:work', 'Shared Work', 'shared-work', '2024-02-01T00:00:00Z', '2024-01-15T09:00:00Z', '2025-06-01T00:00:00Z', 'b-1'),
  ('s_solo_win','l_solo',   's:win',  'Window Work', 'win-work',    '2099-01-01T00:00:00Z', '2025-06-01T08:15:00Z', '2025-06-01T08:15:00Z', 's-1'),
  ('s_solo_cls','l_solo',   's:cls',  'Cluster Work','cls-work',    NULL,                   '2025-07-01T10:10:00Z', '2025-07-01T10:10:00Z', 's-2');
INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id) VALUES
  ('s_union_1', 1, 's_phys_a1', 'l_phys_a'),
  ('s_union_1', 2, 's_phys_b1', 'l_phys_b');
`); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	// Deliberately insert union book BEFORE physical books, plus dirty file times (1970, 0001, 2099),
	// plus out-of-order cluster timestamps (10:10, 10:00, 10:05 -> cluster 10:00; 11:00 -> new cluster).
	if _, err := db.ExecContext(ctx, `
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, file_created_at, file_modified_at, number_sort, created_at, updated_at, seen_scan_id) VALUES
  ('b_union_v1', 's_union_1', 'l_union',  'u:v1', 'u:work', 'Vol 01.cbz', 1000, '', '2024-02-01T00:00:00Z', '2024-02-01T00:00:00Z', 1, '2025-05-01T00:00:00Z', '2025-05-01T00:00:00Z', 'u-1'),
  ('b_phys_a_v1','s_phys_a1', 'l_phys_a', 'a:v1', 'a:work', 'Vol 01.cbz', 1000, '', '2024-02-10T00:00:00Z', '2024-02-12T00:00:00Z', 1, '2024-03-01T10:00:00Z', '2025-06-01T00:00:00Z', 'a-1'),
  ('b_phys_b_v1','s_phys_b1', 'l_phys_b', 'b:v1', 'b:work', 'Vol 01.cbz', 1000, '', '2024-01-10T00:00:00Z', '2024-01-12T00:00:00Z', 1, '2024-01-15T09:00:00Z', '2025-06-01T00:00:00Z', 'b-1'),
  ('b_win_1',    's_solo_win','l_solo',   's:w1', 's:win',  'Win 01.cbz', 1000, '', '0001-01-01T00:00:00Z', '2099-05-01T00:00:00Z', 1, '2025-06-01T07:59:59.500Z', '2025-06-01T08:00:00Z', 's-1'),
  ('b_win_2',    's_solo_win','l_solo',   's:w2', 's:win',  'Win 02.cbz', 1000, '', '1970-01-01T00:00:00Z', '2024-05-01T00:00:00Z', 2, '2025-06-01T08:30:04Z',     '2025-06-01T08:30:04Z', 's-1'),
  ('b_cls_late', 's_solo_cls','l_solo',   's:c3', 's:cls',  'Cls 03.cbz', 1000, '', '2024-06-03T00:00:00Z', '2024-06-03T00:00:00Z', 3, '2025-07-01T10:10:00Z', '2025-07-01T10:10:00Z', 's-2'),
  ('b_cls_first','s_solo_cls','l_solo',   's:c1', 's:cls',  'Cls 01.cbz', 1000, '', '2024-06-01T00:00:00Z', '2024-06-01T00:00:00Z', 1, '2025-07-01T10:00:00Z', '2025-07-01T10:00:00Z', 's-2'),
  ('b_cls_mid',  's_solo_cls','l_solo',   's:c2', 's:cls',  'Cls 02.cbz', 1000, '', '2024-06-02T00:00:00Z', '2024-06-02T00:00:00Z', 2, '2025-07-01T10:05:00Z', '2025-07-01T10:05:00Z', 's-2'),
  ('b_cls_sep',  's_solo_cls','l_solo',   's:c4', 's:cls',  'Cls 04.cbz', 1000, '', '2024-06-04T00:00:00Z', '2024-06-04T00:00:00Z', 4, '2025-07-01T11:00:00Z', '2025-07-01T11:00:00Z', 's-2');
INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size) VALUES
  ('b_union_v1', 1, 'b_phys_a_v1', 'l_phys_a', 1000),
  ('b_union_v1', 2, 'b_phys_b_v1', 'l_phys_b', 1000);
`); err != nil {
		t.Fatalf("seed books: %v", err)
	}

	// Legacy collection, readlist, and client_settings (3 single-series prefixes + *.global).
	if _, err := db.ExecContext(ctx, `
INSERT INTO collections(id, user_id, name, ordered, created_at, updated_at)
VALUES ('c_legacy01', 'admin', 'Legacy Col', 0, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO readlists(id, user_id, name, summary, ordered, created_at, updated_at)
VALUES ('r_legacy01', 'admin', 'Legacy RL', '', 1, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
INSERT INTO client_settings(user_id, key, value, allow_unauthenticated, updated_at) VALUES
  ('admin', 'webui.reader.global',                 '{"mode":"RTL"}',                  0, '2025-01-01T00:00:00Z'),
  ('admin', 'android.reader.global',               '{"mode":"WEBTOON"}',              0, '2025-01-01T00:00:00Z'),
  ('admin', 'android.reader.eink.global',          '{"contrast":2}',                  0, '2025-01-01T00:00:00Z'),
  ('admin', 'webui.reader.series.s_solo_win',      '{"mode":"VERTICAL","zoom":1.5}',  0, '2025-01-01T00:00:00Z'),
  ('admin', 'android.reader.series.s_solo_win',    '{"direction":"LTR"}',             0, '2025-01-01T00:00:00Z'),
  ('admin', 'android.reader.eink.series.s_union_1','{"dither":true}',                 0, '2025-01-01T00:00:00Z');
`); err != nil {
		t.Fatalf("seed org & client_settings: %v", err)
	}
}

func TestFusedStartupUpgradeLegacyDBDeferredGateAndFeatures(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy-v46.db")
	seedLegacyV46Database(t, dbPath)

	gate := upgrade.NewGate(nil)
	gate.BeginUpgrade()
	gate.RegisterTask(startupUpgradeTaskName, startupUpgradeTaskLabel)

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	// Standard applyMigrations allowlist for pre-v4.7 column/reading-direction backfills.
	cfg.AllowFullScanPredicates = []testsqlplan.AllowFullScanPredicate{
		{
			Table:       "book_metadata",
			SQLContains: "UPDATE books SET number_sort_override=bm.number_sort FROM book_metadata bm WHERE books.id=bm.book_id",
			Reason:      "one-time column-add backfill",
		},
		{
			Table:       "series_metadata",
			SQLContains: "UPDATE series_metadata SET reading_direction='',reading_direction_inferred=0 WHERE reading_direction='LEFT_TO_RIGHT' AND reading_direction_lock=0",
			Reason:      "one-time settings-guarded linear reset",
		},
	}
	tr := testsqlplan.NewSession(t, cfg)

	// 1. Open with DeferUpgradeToGate=true: main startup thread skips heavy upgrade!
	store, err := OpenWithOptions(dbPath, OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
		UpgradeGate:        gate,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions deferred failed: %v", err)
	}
	defer store.Close()

	needs, err := store.NeedsStartupUpgrade(ctx)
	if err != nil || !needs {
		t.Fatalf("NeedsStartupUpgrade = %v, %v; want true", needs, err)
	}
	// Verify short_id index was NOT built synchronously on main thread.
	if idxExists, err := store.indexExistsContext(ctx, "idx_books_short_id"); err != nil || idxExists {
		t.Fatalf("idx_books_short_id should be deferred on non-empty legacy DB: exists=%v err=%v", idxExists, err)
	}

	var ftsDirtyBefore int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&ftsDirtyBefore); err != nil {
		t.Fatal(err)
	}

	// 2. Run the fused startup upgrade under testsqlplan strict checking.
	if err := store.RunStartupUpgrade(ctx, gate); err != nil {
		t.Fatalf("RunStartupUpgrade failed: %v", err)
	}
	gate.MarkReady()
	tr.AssertNoViolations(t)

	snap := gate.Snapshot()
	if snap.Upgrading || snap.UpgradePercent != 100 || snap.Err != "" {
		t.Fatalf("unexpected gate snapshot after completion: %+v", snap)
	}

	// 3. Verify search_fts_dirty delta == +0, bulk_mode == 0, NeedsStartupUpgrade == false.
	var ftsDirtyAfter int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&ftsDirtyAfter); err != nil {
		t.Fatal(err)
	}
	if ftsDirtyAfter != ftsDirtyBefore {
		t.Fatalf("fused upgrade dirtied search_fts_dirty: before=%d after=%d", ftsDirtyBefore, ftsDirtyAfter)
	}
	var bulkMode int
	if err := store.DB().QueryRowContext(ctx, `SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); err != nil || bulkMode != 0 {
		t.Fatalf("bulk_mode = %d (err=%v), want 0", bulkMode, err)
	}
	if stillNeeds, err := store.NeedsStartupUpgrade(ctx); err != nil || stillNeeds {
		t.Fatalf("NeedsStartupUpgrade after upgrade = %v, %v; want false", stillNeeds, err)
	}

	// 4. Verify all 5 tables received canonical 13-char TSID short_ids and indexes exist.
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		var missing int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+tbl+` WHERE length(short_id)<>13`).Scan(&missing); err != nil || missing != 0 {
			t.Fatalf("table %s has %d rows without 13-char short_id (err=%v)", tbl, missing, err)
		}
		if ok, err := store.indexExistsContext(ctx, "idx_"+tbl+"_short_id"); err != nil || !ok {
			t.Fatalf("missing partial short_id index for %s: ok=%v err=%v", tbl, ok, err)
		}
	}

	// 5. Verify scan_runs window matching & dirty file time sanitization.
	var win1Content, win1SortCre, win1SortMod string
	var win1FileCre, win1FileMod sql.NullString
	if err := store.DB().QueryRowContext(ctx, `
SELECT content_updated_at, sort_created_at, sort_modified_at, file_created_at, file_modified_at
FROM books WHERE id='b_win_1'`).Scan(&win1Content, &win1SortCre, &win1SortMod, &win1FileCre, &win1FileMod); err != nil {
		t.Fatal(err)
	}
	const wantWinBatch = "2025-06-01T08:00:00.000Z"
	if win1Content != wantWinBatch {
		t.Fatalf("b_win_1 content_updated_at = %q, want %q", win1Content, wantWinBatch)
	}
	if win1FileCre.Valid || win1FileMod.Valid {
		t.Fatalf("dirty file times (0001/2099) must be sanitized to NULL, got cre=%+v mod=%+v", win1FileCre, win1FileMod)
	}
	if win1SortCre != wantWinBatch+"|"+wantWinBatch || win1SortMod != wantWinBatch+"|"+wantWinBatch {
		t.Fatalf("b_win_1 sort keys should fall back to batch time: cre=%q mod=%q", win1SortCre, win1SortMod)
	}

	var win2Content, win2SortCre, win2SortMod string
	if err := store.DB().QueryRowContext(ctx, `
SELECT content_updated_at, sort_created_at, sort_modified_at FROM books WHERE id='b_win_2'`).Scan(&win2Content, &win2SortCre, &win2SortMod); err != nil {
		t.Fatal(err)
	}
	if win2Content != wantWinBatch || win2SortCre != wantWinBatch+"|2024-05-01T00:00:00.000Z" || win2SortMod != wantWinBatch+"|2024-05-01T00:00:00.000Z" {
		t.Fatalf("b_win_2 unexpected: content=%q cre=%q mod=%q", win2Content, win2SortCre, win2SortMod)
	}

	// 6. Verify 15-minute clustering anchored at earliest timestamp (10:00) even when rowid order was 10:10, 10:00, 10:05.
	for _, bid := range []string{"b_cls_first", "b_cls_mid", "b_cls_late"} {
		var cu string
		if err := store.DB().QueryRowContext(ctx, `SELECT content_updated_at FROM books WHERE id=?`, bid).Scan(&cu); err != nil {
			t.Fatal(err)
		}
		if cu != "2025-07-01T10:00:00.000Z" {
			t.Fatalf("clustered book %s content_updated_at = %q, want 2025-07-01T10:00:00.000Z", bid, cu)
		}
	}
	var sepCU string
	if err := store.DB().QueryRowContext(ctx, `SELECT content_updated_at FROM books WHERE id='b_cls_sep'`).Scan(&sepCU); err != nil {
		t.Fatal(err)
	}
	if sepCU != "2025-07-01T11:00:00.000Z" {
		t.Fatalf("separate cluster book content_updated_at = %q, want 2025-07-01T11:00:00.000Z", sepCU)
	}

	// 7. Verify union book inherited MIN(priority) physical source (l_phys_a -> 2024-03-01T10:00:00.000Z),
	// and union series inherited MIN(ingest_batch_at) across members (l_phys_b -> 2024-01-15T09:00:00.000Z)
	// and merged MAX(content_updated_at) (2024-03-01T10:00:00.000Z).
	var uBookCre, uBookCU, uBookSortMod string
	if err := store.DB().QueryRowContext(ctx, `
SELECT created_at, content_updated_at, sort_modified_at FROM books WHERE id='b_union_v1'`).Scan(&uBookCre, &uBookCU, &uBookSortMod); err != nil {
		t.Fatal(err)
	}
	if uBookCre != "2024-03-01T10:00:00.000Z" || uBookCU != "2024-03-01T10:00:00.000Z" {
		t.Fatalf("union book did not inherit priority-1 source batch: cre=%q cu=%q", uBookCre, uBookCU)
	}
	if !strings.HasPrefix(uBookSortMod, "2024-03-01T10:00:00.000Z|") {
		t.Fatalf("union book sort_modified_at unexpected: %q", uBookSortMod)
	}
	var uSerIngest, uSerLatestCU string
	var uSerCount int
	if err := store.DB().QueryRowContext(ctx, `
SELECT ingest_batch_at, latest_book_content_updated_at, books_count FROM series WHERE id='s_union_1'`).Scan(&uSerIngest, &uSerLatestCU, &uSerCount); err != nil {
		t.Fatal(err)
	}
	if uSerCount != 1 || uSerIngest != "2024-01-15T09:00:00.000Z" || uSerLatestCU != "2024-03-01T10:00:00.000Z" {
		t.Fatalf("union series rollup unexpected: cnt=%d ingest=%q latestCU=%q", uSerCount, uSerIngest, uSerLatestCU)
	}

	// 8. Verify client_settings: 3 single-series prefixes migrated to TSID short_id, *.global untouched.
	soloWinShort, err := store.PublicSeriesID(ctx, "s_solo_win")
	if err != nil || !id.IsCanonicalTSID(soloWinShort) {
		t.Fatalf("soloWinShort = %q, %v", soloWinShort, err)
	}
	unionShort, err := store.PublicSeriesID(ctx, "s_union_1")
	if err != nil || !id.IsCanonicalTSID(unionShort) {
		t.Fatalf("unionShort = %q, %v", unionShort, err)
	}
	for _, globalKey := range []string{"webui.reader.global", "android.reader.global", "android.reader.eink.global"} {
		var val string
		if err := store.DB().QueryRowContext(ctx, `SELECT value FROM client_settings WHERE user_id='admin' AND key=?`, globalKey).Scan(&val); err != nil || val == "" {
			t.Fatalf("global key %s should remain untouched: val=%q err=%v", globalKey, val, err)
		}
	}
	for _, wantNewKey := range []string{
		"webui.reader.series." + soloWinShort,
		"android.reader.series." + soloWinShort,
		"android.reader.eink.series." + unionShort,
	} {
		var val string
		if err := store.DB().QueryRowContext(ctx, `SELECT value FROM client_settings WHERE user_id='admin' AND key=?`, wantNewKey).Scan(&val); err != nil || val == "" {
			t.Fatalf("migrated key %s missing: err=%v", wantNewKey, err)
		}
	}
	for _, oldKey := range []string{
		"webui.reader.series.s_solo_win",
		"android.reader.series.s_solo_win",
		"android.reader.eink.series.s_union_1",
	} {
		var exists int
		if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM client_settings WHERE user_id='admin' AND key=?)`, oldKey).Scan(&exists); err != nil || exists != 0 {
			t.Fatalf("legacy key %s should have been deleted after migration", oldKey)
		}
	}

	// 9. Verify crash-recovery idempotency + client_settings collision merge:
	// reset flags, clear short_id on 1 book, re-insert a colliding legacy client_setting,
	// and re-run RunStartupUpgrade. Preserved short_ids MUST NOT change, and JSON merges cleanly.
	var preservedBookShort string
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM books WHERE id='b_win_1'`).Scan(&preservedBookShort); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
DELETE FROM settings WHERE key IN ('short_id_v1_ready','series_sort_keys_v2');
UPDATE books SET short_id='' WHERE id='b_win_2';
INSERT INTO client_settings(user_id, key, value, allow_unauthenticated, updated_at)
VALUES ('admin', 'webui.reader.series.s_solo_win', '{"mode":"LEGACY_OLD","legacyOnly":true}', 0, '2024-01-01T00:00:00Z');
`); err != nil {
		t.Fatal(err)
	}
	if err := store.RunStartupUpgrade(ctx, nil); err != nil {
		t.Fatalf("re-run RunStartupUpgrade (crash recovery) failed: %v", err)
	}
	var afterBookShort, regeneratedShort string
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM books WHERE id='b_win_1'`).Scan(&afterBookShort); err != nil {
		t.Fatal(err)
	}
	if afterBookShort != preservedBookShort {
		t.Fatalf("crash recovery overwrote existing short_id: before=%q after=%q", preservedBookShort, afterBookShort)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM books WHERE id='b_win_2'`).Scan(&regeneratedShort); err != nil || !id.IsCanonicalTSID(regeneratedShort) {
		t.Fatalf("crash recovery did not mint missing short_id: %q, %v", regeneratedShort, err)
	}
	var mergedJSON string
	if err := store.DB().QueryRowContext(ctx, `SELECT value FROM client_settings WHERE user_id='admin' AND key=?`, "webui.reader.series."+soloWinShort).Scan(&mergedJSON); err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal([]byte(mergedJSON), &merged); err != nil {
		t.Fatalf("unmarshal merged client_setting %q: %v", mergedJSON, err)
	}
	if merged["mode"] != "VERTICAL" || merged["legacyOnly"] != true {
		t.Fatalf("collision merge unexpected: %v", merged)
	}

	// 10. Verify PRAGMA cache_size was restored on the pool.
	var cacheSize int
	if err := store.DB().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil || cacheSize != defaultSQLiteCacheSizeKB {
		t.Fatalf("PRAGMA cache_size = %d (err=%v), want %d", cacheSize, err, defaultSQLiteCacheSizeKB)
	}
}

func TestShortIDBackfillZeroCatalogAndFTSDirtyDelta(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "delta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_delta", Name: "Delta", ProviderType: ProviderLocal, RootCID: "local:delta", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := FormatBatchMillis(time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC))
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s_delta','l_delta','c1','Delta Work','delta',?,?,'scan-1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_delta','s_delta','l_delta','f1','c1','Vol 1.cbz',100,'',1,?,?,'scan-1');`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if err := store.WaitSearchIndexReady(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM search_fts_dirty`); err != nil {
		t.Fatal(err)
	}

	var revBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}

	// Backfilling short_id and seen_scan_id MUST produce +0 catalog revision and +0 search_fts_dirty.
	if _, err := store.DB().ExecContext(ctx, `
UPDATE libraries SET short_id=? WHERE id='l_delta';
UPDATE series SET short_id=?, seen_scan_id='scan-2' WHERE id='s_delta';
UPDATE books SET short_id=?, seen_scan_id='scan-2' WHERE id='b_delta';`,
		id.NewTSID(), id.NewTSID(), id.NewTSID()); err != nil {
		t.Fatal(err)
	}

	var revAfter int64
	var ftsDirty int
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&ftsDirty); err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("short_id/seen_scan_id backfill bumped shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}
	if ftsDirty != 0 {
		t.Fatalf("short_id/seen_scan_id backfill enqueued %d search_fts_dirty rows, want 0", ftsDirty)
	}

	// Updating books.content_updated_at MUST bump shelf_revision.catalog.
	if _, err := store.DB().ExecContext(ctx, `
UPDATE books SET content_updated_at='2026-06-12T00:00:00.000Z' WHERE id='b_delta'`); err != nil {
		t.Fatal(err)
	}
	var revAfterContent int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfterContent); err != nil {
		t.Fatal(err)
	}
	if revAfterContent <= revAfter {
		t.Fatalf("updating content_updated_at should bump catalog revision: %d -> %d", revAfter, revAfterContent)
	}
}

func TestStartupUpgradeCancelOnCloseAndResume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cancel-upgrade.db")
	seedLegacyV46Database(t, dbPath)

	store, err := OpenWithOptions(dbPath, OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	err = store.RunStartupUpgrade(canceledCtx, nil)
	if !errors.Is(err, context.Canceled) {
		_ = store.Close()
		t.Fatalf("expected context.Canceled on pre-canceled RunStartupUpgrade, got %v", err)
	}
	var bulkMode int
	if qErr := store.DB().QueryRowContext(t.Context(), `SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); qErr != nil || bulkMode != 0 {
		_ = store.Close()
		t.Fatalf("bulk_mode not restored after cancel: %d (err=%v)", bulkMode, qErr)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close after canceled upgrade failed: %v", err)
	}

	// Reopening cleanly completes the upgrade.
	reopened, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("reopen after canceled upgrade failed: %v", err)
	}
	defer reopened.Close()
	if needs, err := reopened.NeedsStartupUpgrade(t.Context()); err != nil || needs {
		t.Fatalf("NeedsStartupUpgrade after clean reopen = %v, %v; want false", needs, err)
	}
}

func TestBooksAndReadListTwoLevelSortAndNoPipeLeak(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "sort-align.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_sort", Name: "Sort Lib", ProviderType: ProviderLocal, RootCID: "local:sort", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s_sort','l_sort','c1','Sort Series','sort','2026-06-01T00:00:00Z','2026-06-01T00:00:00Z','scan-1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_old_batch_new_file','s_sort','l_sort','f1','c1','Vol 1.cbz',100,'','2025-12-01T00:00:00Z','2025-12-01T00:00:00Z',1,'2026-06-01T00:00:00Z','2026-06-01T00:00:00Z','scan-1'),
  ('b_new_batch_old_file','s_sort','l_sort','f2','c1','Vol 2.cbz',100,'','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z',2,'2026-06-05T00:00:00Z','2026-06-05T00:00:00Z','scan-1'),
  ('b_new_batch_mid_file','s_sort','l_sort','f3','c1','Vol 3.cbz',100,'','2023-01-01T00:00:00Z','2023-01-01T00:00:00Z',3,'2026-06-05T00:00:00Z','2026-06-05T00:00:00Z','scan-1');
`); err != nil {
		t.Fatal(err)
	}

	// 1. lastModifiedDate,desc: newer batch beats older batch; within same batch newer file wins.
	booksMod, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{"l_sort"}, Sort: "lastModifiedDate,desc", Size: 10})
	if err != nil || len(booksMod) != 3 {
		t.Fatalf("BooksPage(lastModifiedDate,desc) = %d, %v", len(booksMod), err)
	}
	wantMod := []string{"b_new_batch_mid_file", "b_new_batch_old_file", "b_old_batch_new_file"}
	for i, want := range wantMod {
		if booksMod[i].ID != want {
			t.Fatalf("lastModifiedDate[%d] = %q, want %q", i, booksMod[i].ID, want)
		}
		// DTO timestamps must remain pure RFC3339 (never zero from pipe-key leak).
		if booksMod[i].CreatedAt.IsZero() || booksMod[i].UpdatedAt.IsZero() || booksMod[i].FileModifiedAt == nil {
			t.Fatalf("book %s timestamps corrupted: cre=%v upd=%v fmod=%v", booksMod[i].ID, booksMod[i].CreatedAt, booksMod[i].UpdatedAt, booksMod[i].FileModifiedAt)
		}
	}

	// 2. Multi-sort fileLastModified,desc sorts purely by file_modified_at (2025 > 2023 > 2020).
	booksFileMod, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{"l_sort"}, Sorts: []string{"fileLastModified,desc"}, Size: 10})
	if err != nil || len(booksFileMod) != 3 {
		t.Fatalf("BooksPage(fileLastModified,desc) = %d, %v", len(booksFileMod), err)
	}
	wantFileMod := []string{"b_old_batch_new_file", "b_new_batch_mid_file", "b_new_batch_old_file"}
	for i, want := range wantFileMod {
		if booksFileMod[i].ID != want {
			t.Fatalf("fileLastModified[%d] = %q, want %q", i, booksFileMod[i].ID, want)
		}
	}

	// 3. ReadListBooksPage aligns with b.sort_created_at / b.sort_modified_at.
	rl, err := store.CreateReadList(ctx, "Sort RL", "", false, []string{"b_old_batch_new_file", "b_new_batch_old_file", "b_new_batch_mid_file"})
	if err != nil {
		t.Fatal(err)
	}
	rlBooks, _, err := store.ReadListBooksPage(ctx, rl.ID, BookQuery{Sort: "createdDate,desc", Size: 10})
	if err != nil || len(rlBooks) != 3 {
		t.Fatalf("ReadListBooksPage(createdDate,desc) = %d, %v", len(rlBooks), err)
	}
	for i, want := range wantMod {
		if rlBooks[i].ID != want {
			t.Fatalf("ReadListBooksPage[%d] = %q, want %q", i, rlBooks[i].ID, want)
		}
	}
}
