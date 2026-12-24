package database

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

// TestCP1AntiFalseBumpRescanAndUnionDisambiguatedLegacyIDReuse covers CP-1 Regression A:
//  1. A pre-v4.7 database containing 20-char RFC3339, 30-char nanosecond, 1970-01-01, 0001-01-01,
//     2099-01-01, WebDAV calibrated size>0 (rescanned as size=0), and empty-sha1 (rescanned with sha1)
//     books completes the fused UpgradeMaintenanceGate migration, then immediately runs unchanged
//     CommitLibraryScan, CommitScopedRefresh, and RefreshUnionLibrary.
//     Zero old books may have content_updated_at bumped to today, and historically newer series
//     must still rank first without rescanning.
//  2. P0-1 union disambiguation: legacy long-ID disambiguated series ("\x00file\x00A.cbz" and
//     directory "file:A.cbz") must 100% reuse their existing (id, short_id) across rescans and
//     union refreshes with zero recreation or loss of metadata/collections.
func TestCP1AntiFalseBumpRescanAndUnionDisambiguatedLegacyIDReuse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cp1_legacy_rescan.db")

	// Step 1: Seed a pre-v4.7 database lacking short_id & two-tier sort columns.
	rawDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rwc"))
	if err != nil {
		t.Fatalf("open legacy seed db: %v", err)
	}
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
	if _, err := rawDB.ExecContext(ctx, legacySchema); err != nil {
		rawDB.Close()
		t.Fatalf("exec legacy schema: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS idx_books_sort_mod ON books(COALESCE(file_modified_at, updated_at) DESC, name COLLATE NOCASE ASC, id ASC, library_id);
CREATE INDEX IF NOT EXISTS idx_books_sort_cre ON books(COALESCE(file_created_at, created_at) DESC, name COLLATE NOCASE ASC, id ASC, library_id);
CREATE INDEX IF NOT EXISTS idx_books_lib_sort_mod ON books(library_id, COALESCE(file_modified_at, updated_at) DESC, name COLLATE NOCASE ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_books_lib_sort_cre ON books(library_id, COALESCE(file_created_at, created_at) DESC, name COLLATE NOCASE ASC, id ASC);
`); err != nil {
		rawDB.Close()
		t.Fatalf("create legacy expression indexes: %v", err)
	}

	const (
		physLibID   = "l_phys_cp1"
		unionLibID  = "l_union_cp1"
		dirLibID    = "l_dir_cp1"
		osLibID     = "l_os_cp1"
		histNewTime = "2026-01-15T12:00:00Z"
		histOldTime = "2025-12-01T12:00:00Z"
	)
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO libraries(id, name, provider_type, root_cid, root_path, enabled, one_shot, oneshots_directory, created_at, updated_at) VALUES
  (?, 'Phys CP1', 'webdav', 'webdav:cp1', '/manga', 1, 0, '', ?, ?),
  (?, 'Dir Member', 'local', 'local:dir', '/dir', 1, 0, '', ?, ?),
  (?, 'OS Member', 'local', 'local:os', '/os', 1, 1, '', ?, ?),
  (?, 'Union CP1', 'union', 'union:cp1', '', 1, 0, '', ?, ?)`,
		physLibID, histOldTime, histOldTime,
		dirLibID, histOldTime, histOldTime,
		osLibID, histOldTime, histOldTime,
		unionLibID, histOldTime, histOldTime,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed libraries: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at) VALUES
  (?, ?, 0, ?),
  (?, ?, 1, ?)`,
		unionLibID, dirLibID, histOldTime,
		unionLibID, osLibID, histOldTime,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed union_layers: %v", err)
	}

	// Legacy disambiguated pair in union:
	// - dir member has directory "Root/file:A.cbz" (Inside.cbz) -> union CID "file:A.cbz", one_shot=0
	// - oneshot member has root file "A.cbz" -> collided with "file:A.cbz", so disambiguated to CID "\x00file\x00A.cbz", one_shot=1
	legacyUnionDirID := id.Series(unionLibID, "file:A.cbz")
	legacyUnionOSID := id.Series(unionLibID, "\x00file\x00A.cbz")
	legacyUnionDirBookID := id.Book(unionLibID, "file:A.cbz\x00Inside.cbz")
	legacyUnionOSBookID := id.Book(unionLibID, "A.cbz")

	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, one_shot, file_modified_at, created_at, updated_at, seen_scan_id) VALUES
  ('s_hist_new', ?, 'cid-new', 'HistNew', 'Root/HistNew', 0, '2024-05-10T08:00:00Z', ?, ?, 'scan-1'),
  ('s_legacy_mix', ?, 'cid-mix', 'LegacyMix', 'Root/LegacyMix', 0, '2024-05-10T08:00:00Z', ?, ?, 'scan-1'),
  ('s_dir_clash', ?, 'cid-dir-clash', 'file:A.cbz', 'Root/file:A.cbz', 0, '2024-05-10T08:00:00Z', ?, ?, 'scan-1'),
  ('s_os_clash', ?, 'file:f-os-a', 'A', 'Root/A.cbz', 1, '2024-05-10T08:00:00Z', ?, ?, 'scan-1'),
  (?, ?, 'file:A.cbz', 'file:A.cbz', 'file:A.cbz', 0, '2024-05-10T08:00:00Z', ?, ?, 'union'),
  (?, ?, ?, 'A', 'A.cbz', 1, '2024-05-10T08:00:00Z', ?, ?, 'union')`,
		physLibID, histNewTime, histNewTime,
		physLibID, histOldTime, histOldTime,
		dirLibID, histOldTime, histOldTime,
		osLibID, histOldTime, histOldTime,
		legacyUnionDirID, unionLibID, histOldTime, histOldTime,
		legacyUnionOSID, unionLibID, "\x00file\x00A.cbz", histOldTime, histOldTime,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed series: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO union_series_sources(union_series_id, priority, source_series_id, source_library_id) VALUES
  (?, 0, 's_dir_clash', ?),
  (?, 1, 's_os_clash', ?)`,
		legacyUnionDirID, dirLibID,
		legacyUnionOSID, osLibID,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed union_series_sources: %v", err)
	}

	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_created_at, file_modified_at, number_sort, created_at, updated_at, seen_scan_id) VALUES
  ('b_hist_new',   's_hist_new',   ?, 'f-new',    'cid-new', '01.cbz', 1000, '', 'sha-new',  '2024-05-10T08:00:00Z',           '2024-05-10T08:00:00Z',           1, ?, ?, 'scan-1'),
  ('b_20char',     's_legacy_mix', ?, 'f-20',     'cid-mix', '01.cbz', 1000, '', 'sha-20',   '2024-05-10T08:00:00Z',           '2024-05-10T08:00:00Z',           1, ?, ?, 'scan-1'),
  ('b_30nano',     's_legacy_mix', ?, 'f-30',     'cid-mix', '02.cbz', 1000, '', 'sha-30',   '2024-05-10T08:00:00.123456789Z', '2024-05-10T08:00:00.123456789Z', 2, ?, ?, 'scan-1'),
  ('b_1970',       's_legacy_mix', ?, 'f-1970',   'cid-mix', '03.cbz', 1000, '', 'sha-1970', '1970-01-01T00:00:00Z',           '1970-01-01T00:00:00Z',           3, ?, ?, 'scan-1'),
  ('b_0001',       's_legacy_mix', ?, 'f-0001',   'cid-mix', '04.cbz', 1000, '', 'sha-0001', '0001-01-01T00:00:00Z',           '0001-01-01T00:00:00Z',           4, ?, ?, 'scan-1'),
  ('b_2099',       's_legacy_mix', ?, 'f-2099',   'cid-mix', '05.cbz', 1000, '', 'sha-2099', '2099-01-01T00:00:00Z',           '2099-01-01T00:00:00Z',           5, ?, ?, 'scan-1'),
  ('b_dav_cal',    's_legacy_mix', ?, 'f-davcal', 'cid-mix', '06.cbz', 8192, '', '',         '2024-05-10T08:00:00Z',           '2024-05-10T08:00:00Z',           6, ?, ?, 'scan-1'),
  ('b_empty_sha1', 's_legacy_mix', ?, 'f-sha1',   'cid-mix', '07.cbz', 2048, '', '',         '2024-05-10T08:00:00Z',           '2024-05-10T08:00:00Z',           7, ?, ?, 'scan-1'),
  ('b_dir_inside', 's_dir_clash',  ?, 'f-inside', 'cid-dir-clash', 'Inside.cbz', 500, '', 'sha-in', '2024-05-10T08:00:00Z', '2024-05-10T08:00:00Z', 1, ?, ?, 'scan-1'),
  ('b_os_a',       's_os_clash',   ?, 'f-os-a',   'root',          'A.cbz',      600, '', 'sha-os', '2024-05-10T08:00:00Z', '2024-05-10T08:00:00Z', 1, ?, ?, 'scan-1'),
  (?, ?, ?, 'file:A.cbz'||char(0)||'Inside.cbz', 'file:A.cbz', 'Inside.cbz', 500, '', 'sha-in', '2024-05-10T08:00:00Z', '2024-05-10T08:00:00Z', 1, ?, ?, 'union'),
  (?, ?, ?, 'A.cbz', ?, 'A.cbz', 600, '', 'sha-os', '2024-05-10T08:00:00Z', '2024-05-10T08:00:00Z', 1, ?, ?, 'union')`,
		physLibID, histNewTime, histNewTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		physLibID, histOldTime, histOldTime,
		dirLibID, histOldTime, histOldTime,
		osLibID, histOldTime, histOldTime,
		legacyUnionDirBookID, legacyUnionDirID, unionLibID, histOldTime, histOldTime,
		legacyUnionOSBookID, legacyUnionOSID, unionLibID, "\x00file\x00A.cbz", histOldTime, histOldTime,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed books: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO union_book_sources(union_book_id, priority, source_book_id, source_library_id, source_size) VALUES
  (?, 0, 'b_dir_inside', ?, 500),
  (?, 1, 'b_os_a', ?, 600)`,
		legacyUnionDirBookID, dirLibID,
		legacyUnionOSBookID, osLibID,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed union_book_sources: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO series_metadata(series_id, title, title_lock, match_origin, updated_at) VALUES
  (?, 'Pinned Disambig Dir', 1, 'manual', ?),
  (?, 'Pinned Disambig OneShot', 1, 'manual', ?)`,
		legacyUnionDirID, histOldTime,
		legacyUnionOSID, histOldTime,
	); err != nil {
		rawDB.Close()
		t.Fatalf("seed series_metadata: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO collections(id, user_id, name, ordered, created_at, updated_at) VALUES
  ('col_disambig', 'admin', 'Disambig Col', 1, ?, ?)`, histOldTime, histOldTime); err != nil {
		rawDB.Close()
		t.Fatalf("seed collections: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO collection_series(collection_id, series_id, position) VALUES
  ('col_disambig', ?, 0),
  ('col_disambig', ?, 1)`, legacyUnionDirID, legacyUnionOSID); err != nil {
		rawDB.Close()
		t.Fatalf("seed collection_series: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close legacy seed db: %v", err)
	}

	// Step 2: Open with UpgradeMaintenanceGate deferred upgrade and run RunStartupUpgrade.
	gate := upgrade.NewGate(nil)
	store, err := OpenWithOptions(dbPath, OpenOptions{
		DeferUpgradeToGate: true,
		UpgradeGate:        gate,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer store.Close()

	needs, err := store.NeedsStartupUpgrade(ctx)
	if err != nil || !needs {
		t.Fatalf("NeedsStartupUpgrade = (%v, %v), want (true, nil)", needs, err)
	}
	gate.BeginUpgrade()
	if err := store.RunStartupUpgrade(ctx, gate); err != nil {
		t.Fatalf("RunStartupUpgrade: %v", err)
	}
	gate.MarkReady()

	// Snapshot historical content_updated_at & disambiguated union short_ids right after upgrade.
	physBookIDs := []string{"b_hist_new", "b_20char", "b_30nano", "b_1970", "b_0001", "b_2099", "b_dav_cal", "b_empty_sha1"}
	beforeContent := make(map[string]string, len(physBookIDs))
	for _, bid := range physBookIDs {
		var cu string
		if err := store.DB().QueryRowContext(ctx, `SELECT content_updated_at FROM books WHERE id=?`, bid).Scan(&cu); err != nil {
			t.Fatalf("read content_updated_at(%s): %v", bid, err)
		}
		if cu == "" || strings.HasPrefix(cu, time.Now().UTC().Format("2006-01-02")) {
			t.Fatalf("unexpected initial migrated content_updated_at(%s) = %q", bid, cu)
		}
		beforeContent[bid] = cu
	}

	var dirShortBefore, osShortBefore string
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE id=?`, legacyUnionDirID).Scan(&dirShortBefore); err != nil || !id.IsCanonicalTSID(dirShortBefore) {
		t.Fatalf("legacy union dir short_id = %q err=%v", dirShortBefore, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE id=?`, legacyUnionOSID).Scan(&osShortBefore); err != nil || !id.IsCanonicalTSID(osShortBefore) {
		t.Fatalf("legacy union oneshot short_id = %q err=%v", osShortBefore, err)
	}

	// Verify historically newer series ranks first immediately after upgrade (zero rescan required).
	for _, sortSpec := range []string{"createdDate,desc", "lastModifiedDate,desc"} {
		items, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{physLibID}, Sort: sortSpec, Size: 10})
		if err != nil || len(items) != 2 || items[0].ID != "s_hist_new" || items[1].ID != "s_legacy_mix" {
			t.Fatalf("post-upgrade SeriesPage(%s) = %+v err=%v, want [s_hist_new, s_legacy_mix]", sortSpec, items, err)
		}
	}

	// Step 3: Immediately run unchanged CommitLibraryScan on physLibID.
	batchNow := time.Now().UTC()
	batchStr := FormatBatchMillis(batchNow)
	todayPrefix := batchNow.Format("2006-01-02")
	const runID = "run-cp1-rescan"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id, library_id, trigger_type, status, created_at, started_at)
VALUES(?, ?, 'manual', 'running', ?, ?)`, runID, physLibID, batchStr, batchStr); err != nil {
		t.Fatal(err)
	}
	mod20 := time.Date(2024, 5, 10, 8, 0, 0, 0, time.UTC)
	mod30 := time.Date(2024, 5, 10, 8, 0, 0, 123456789, time.UTC)
	mod1970 := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	mod0001 := time.Time{}
	mod2099 := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_series_staging(run_id, id, library_id, cid, name, relative_path, one_shot, file_modified_at, created_at, updated_at) VALUES
  (?, ?, ?, 'cid-new', 'HistNew', 'Root/HistNew', 0, ?, ?, ?),
  (?, ?, ?, 'cid-mix', 'LegacyMix', 'Root/LegacyMix', 0, ?, ?, ?)`,
		runID, id.NewTSID(), physLibID, SanitizeFileTime(mod20, batchNow), batchStr, batchStr,
		runID, id.NewTSID(), physLibID, SanitizeFileTime(mod20, batchNow), batchStr, batchStr,
	); err != nil {
		t.Fatal(err)
	}
	var stagedNewSID, stagedMixSID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM scan_series_staging WHERE run_id=? AND cid='cid-new'`, runID).Scan(&stagedNewSID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM scan_series_staging WHERE run_id=? AND cid='cid-mix'`, runID).Scan(&stagedMixSID); err != nil {
		t.Fatal(err)
	}
	type scanBookSpec struct {
		seriesID string
		fileID   string
		parent   string
		name     string
		size     int64
		sha1     string
		mod      time.Time
		num      float64
	}
	scanBooks := []scanBookSpec{
		{stagedNewSID, "f-new", "cid-new", "01.cbz", 1000, "sha-new", mod20, 1},
		{stagedMixSID, "f-20", "cid-mix", "01.cbz", 1000, "sha-20", mod20, 1},
		{stagedMixSID, "f-30", "cid-mix", "02.cbz", 1000, "sha-30", mod30, 2},
		{stagedMixSID, "f-1970", "cid-mix", "03.cbz", 1000, "sha-1970", mod1970, 3},
		{stagedMixSID, "f-0001", "cid-mix", "04.cbz", 1000, "sha-0001", mod0001, 4},
		{stagedMixSID, "f-2099", "cid-mix", "05.cbz", 1000, "sha-2099", mod2099, 5},
		// WebDAV rescan returns size=0 for a previously calibrated size=8192 book:
		{stagedMixSID, "f-davcal", "cid-mix", "06.cbz", 0, "", mod20, 6},
		// Empty sha1 book gets sha1 backfilled on rescan:
		{stagedMixSID, "f-sha1", "cid-mix", "07.cbz", 2048, "sha-backfilled", mod20, 7},
	}
	for _, b := range scanBooks {
		clean := SanitizeFileTime(b.mod, batchNow)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_books_staging(run_id, id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_created_at, file_modified_at, number_sort, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)`,
			runID, id.NewTSID(), b.seriesID, physLibID, b.fileID, b.parent, b.name, b.size, b.sha1, clean, clean, b.num, batchStr, batchStr); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CommitLibraryScan(ctx, physLibID, runID); err != nil {
		t.Fatalf("CommitLibraryScan: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE scan_runs SET status='success', completed_at=? WHERE id=?`, batchStr, runID); err != nil {
		t.Fatal(err)
	}

	// Step 4: Immediately run unchanged CommitScopedRefresh on physLibID.
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: physLibID,
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "cid-new", DirName: "HistNew", RelativePath: "Root/HistNew", ModifiedAt: mod20,
				Files: []ScopedRefreshFile{
					{FileID: "f-new", Name: "01.cbz", Size: 1000, SHA1: "sha-new", FileCreatedAt: mod20, FileModifiedAt: mod20},
				},
			},
			{
				ParentCID: "cid-mix", DirName: "LegacyMix", RelativePath: "Root/LegacyMix", ModifiedAt: mod20,
				Files: []ScopedRefreshFile{
					{FileID: "f-20", Name: "01.cbz", Size: 1000, SHA1: "sha-20", FileCreatedAt: mod20, FileModifiedAt: mod20},
					{FileID: "f-30", Name: "02.cbz", Size: 1000, SHA1: "sha-30", FileCreatedAt: mod30, FileModifiedAt: mod30},
					{FileID: "f-1970", Name: "03.cbz", Size: 1000, SHA1: "sha-1970", FileCreatedAt: mod1970, FileModifiedAt: mod1970},
					{FileID: "f-0001", Name: "04.cbz", Size: 1000, SHA1: "sha-0001", FileCreatedAt: mod0001, FileModifiedAt: mod0001},
					{FileID: "f-2099", Name: "05.cbz", Size: 1000, SHA1: "sha-2099", FileCreatedAt: mod2099, FileModifiedAt: mod2099},
					{FileID: "f-davcal", Name: "06.cbz", Size: 0, SHA1: "", FileCreatedAt: mod20, FileModifiedAt: mod20},
					{FileID: "f-sha1", Name: "07.cbz", Size: 2048, SHA1: "sha-backfilled", FileCreatedAt: mod20, FileModifiedAt: mod20},
				},
			},
		},
	}); err != nil {
		t.Fatalf("CommitScopedRefresh: %v", err)
	}

	// Step 5: Immediately run RefreshUnionLibrary on unionLibID.
	if _, err := store.RefreshUnionLibrary(ctx, unionLibID); err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}

	// Assert 0 old books had content_updated_at bumped to today, and all original IDs survived.
	for _, bid := range physBookIDs {
		var cu string
		if err := store.DB().QueryRowContext(ctx, `SELECT content_updated_at FROM books WHERE id=?`, bid).Scan(&cu); err != nil {
			t.Fatalf("book %s missing after rescan: %v", bid, err)
		}
		if cu != beforeContent[bid] {
			t.Fatalf("book %s content_updated_at falsely bumped: %q -> %q", bid, beforeContent[bid], cu)
		}
		if strings.HasPrefix(cu, todayPrefix) {
			t.Fatalf("book %s content_updated_at bumped to today %q", bid, cu)
		}
	}

	// Also verify union books' content_updated_at was not bumped to today by RefreshUnionLibrary.
	for _, ubid := range []string{legacyUnionDirBookID, legacyUnionOSBookID} {
		var cu string
		if err := store.DB().QueryRowContext(ctx, `SELECT content_updated_at FROM books WHERE id=?`, ubid).Scan(&cu); err != nil {
			t.Fatalf("union book %s missing after refresh: %v", ubid, err)
		}
		if strings.HasPrefix(cu, todayPrefix) {
			t.Fatalf("union book %s content_updated_at falsely bumped to today %q", ubid, cu)
		}
	}

	// Verify historically newer series STILL ranks first after rescans.
	for _, sortSpec := range []string{"createdDate,desc", "lastModifiedDate,desc"} {
		items, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{physLibID}, Sort: sortSpec, Size: 10})
		if err != nil || len(items) != 2 || items[0].ID != "s_hist_new" || items[1].ID != "s_legacy_mix" {
			t.Fatalf("post-rescan SeriesPage(%s) = %+v err=%v", sortSpec, items, err)
		}
	}

	// P0-1 Assert: legacy disambiguated union series 100% reused (id, short_id) with metadata & collection intact!
	var gotDirID, gotDirShort, gotOSID, gotOSShort string
	if err := store.DB().QueryRowContext(ctx, `SELECT id, short_id FROM series WHERE library_id=? AND cid='file:A.cbz'`, unionLibID).Scan(&gotDirID, &gotDirShort); err != nil {
		t.Fatalf("lookup disambiguated dir union series: %v", err)
	}
	if gotDirID != legacyUnionDirID || gotDirShort != dirShortBefore {
		t.Fatalf("disambiguated dir union series recreated: got (%q,%q), want (%q,%q)", gotDirID, gotDirShort, legacyUnionDirID, dirShortBefore)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id, short_id FROM series WHERE library_id=? AND cid=?`, unionLibID, "\x00file\x00A.cbz").Scan(&gotOSID, &gotOSShort); err != nil {
		t.Fatalf("lookup disambiguated oneshot union series: %v", err)
	}
	if gotOSID != legacyUnionOSID || gotOSShort != osShortBefore {
		t.Fatalf("disambiguated oneshot union series recreated: got (%q,%q), want (%q,%q)", gotOSID, gotOSShort, legacyUnionOSID, osShortBefore)
	}

	var dirTitle, osTitle string
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM series_metadata WHERE series_id=?`, legacyUnionDirID).Scan(&dirTitle); err != nil || dirTitle != "Pinned Disambig Dir" {
		t.Fatalf("disambiguated dir metadata lost: %q err=%v", dirTitle, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM series_metadata WHERE series_id=?`, legacyUnionOSID).Scan(&osTitle); err != nil || osTitle != "Pinned Disambig OneShot" {
		t.Fatalf("disambiguated oneshot metadata lost: %q err=%v", osTitle, err)
	}
	var colMembers []string
	rows, err := store.DB().QueryContext(ctx, `SELECT series_id FROM collection_series WHERE collection_id='col_disambig' ORDER BY position ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			t.Fatal(err)
		}
		colMembers = append(colMembers, sid)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(colMembers, []string{legacyUnionDirID, legacyUnionOSID}) {
		t.Fatalf("collection memberships lost or mutated: got %v, want [%s %s]", colMembers, legacyUnionDirID, legacyUnionOSID)
	}
}

// TestCP1TwoTierSortAcrossSeriesBooksAndReadList covers CP-1 Regression B (1A):
//   - A comic with a 2019 file timestamp scanned today MUST sort before a comic with a 2025 file
//     timestamp scanned yesterday across SeriesPage, BooksPage, and ReadListBooksPage under both
//     createdDate,desc and lastModifiedDate,desc.
//   - Within the same scan batch, newer file time wins tie-breaking cleanly.
//   - Explicit fileLastModified,desc still sorts strictly by file timestamp (2025 before 2019).
func TestCP1TwoTierSortAcrossSeriesBooksAndReadList(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib-1a", true)

	const (
		batchYesterday = "2026-06-01T10:00:00.000Z"
		batchToday     = "2026-06-02T10:00:00.000Z"
		file2025       = "2025-05-01T00:00:00.000Z"
		file2019New    = "2019-06-01T00:00:00.000Z"
		file2019Old    = "2019-01-01T00:00:00.000Z"
	)

	stageAndCommit := func(runID, batch string, specs []struct{ cid, name, fileID, fileTS string }) {
		t.Helper()
		r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,trigger_type,status,created_at,started_at) VALUES(?, 'lib-1a', 'manual', 'running', ?, ?)`, runID, batch, batch)
		for _, sp := range specs {
			sid := id.NewTSID()
			bid := id.NewTSID()
			r1aExec(t, store, `
INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at)
VALUES(?,?, 'lib-1a', ?, ?, ?, 0, ?, ?, ?)`, runID, sid, sp.cid, sp.name, "Root/"+sp.name, sp.fileTS, batch, batch)
			r1aExec(t, store, `
INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at)
VALUES(?,?,?, 'lib-1a', ?, ?, ?, 1024, '', 'sha', ?, ?, 1, ?, ?)`, runID, bid, sid, sp.fileID, sp.cid, sp.name+".cbz", sp.fileTS, sp.fileTS, batch, batch)
		}
		if err := store.CommitLibraryScan(ctx, "lib-1a", runID); err != nil {
			t.Fatalf("CommitLibraryScan(%s): %v", runID, err)
		}
	}

	// Scan 1 (yesterday): Series_Yest_2025 (2025 file timestamp).
	stageAndCommit("run-yest", batchYesterday, []struct{ cid, name, fileID, fileTS string }{
		{"cid-yest", "Series_Yest_2025", "fid-yest", file2025},
	})
	// Scan 2 (today): keeps Series_Yest_2025 unchanged and adds two 2019-timestamp series in the same batch.
	stageAndCommit("run-today", batchToday, []struct{ cid, name, fileID, fileTS string }{
		{"cid-yest", "Series_Yest_2025", "fid-yest", file2025},
		{"cid-t-old", "Series_Today_2019_Old", "fid-t-old", file2019Old},
		{"cid-t-new", "Series_Today_2019_New", "fid-t-new", file2019New},
	})

	bYest := mustBookIDByFileID(t, store, "lib-1a", "fid-yest")
	bTOld := mustBookIDByFileID(t, store, "lib-1a", "fid-t-old")
	bTNew := mustBookIDByFileID(t, store, "lib-1a", "fid-t-new")

	rl, err := store.CreateReadList(ctx, "1A Sort List", "", false, []string{bYest, bTOld, bTNew})
	if err != nil {
		t.Fatalf("CreateReadList: %v", err)
	}

	wantTwoTier := []string{"Series_Today_2019_New", "Series_Today_2019_Old", "Series_Yest_2025"}
	wantFileTime := []string{"Series_Yest_2025", "Series_Today_2019_New", "Series_Today_2019_Old"}

	checkOrder := func(sortSpec string, wantNames []string) {
		t.Helper()
		seriesList, totalS, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{"lib-1a"}, Sort: sortSpec, Size: 10})
		if err != nil || totalS != 3 {
			t.Fatalf("SeriesPage(%s) total=%d err=%v", sortSpec, totalS, err)
		}
		gotS := []string{seriesList[0].Name, seriesList[1].Name, seriesList[2].Name}
		if !slices.Equal(gotS, wantNames) {
			t.Fatalf("SeriesPage(%s) order = %v, want %v", sortSpec, gotS, wantNames)
		}

		booksList, totalB, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{"lib-1a"}, Sort: sortSpec, Size: 10})
		if err != nil || totalB != 3 {
			t.Fatalf("BooksPage(%s) total=%d err=%v", sortSpec, totalB, err)
		}
		gotB := []string{
			strings.TrimSuffix(booksList[0].Name, ".cbz"),
			strings.TrimSuffix(booksList[1].Name, ".cbz"),
			strings.TrimSuffix(booksList[2].Name, ".cbz"),
		}
		if !slices.Equal(gotB, wantNames) {
			t.Fatalf("BooksPage(%s) order = %v, want %v", sortSpec, gotB, wantNames)
		}

		rlBooks, totalRL, err := store.ReadListBooksPage(ctx, rl.ID, BookQuery{Sort: sortSpec, Size: 10})
		if err != nil || totalRL != 3 {
			t.Fatalf("ReadListBooksPage(%s) total=%d err=%v", sortSpec, totalRL, err)
		}
		gotRL := []string{
			strings.TrimSuffix(rlBooks[0].Name, ".cbz"),
			strings.TrimSuffix(rlBooks[1].Name, ".cbz"),
			strings.TrimSuffix(rlBooks[2].Name, ".cbz"),
		}
		if !slices.Equal(gotRL, wantNames) {
			t.Fatalf("ReadListBooksPage(%s) order = %v, want %v", sortSpec, gotRL, wantNames)
		}
	}

	checkOrder("createdDate,desc", wantTwoTier)
	checkOrder("lastModifiedDate,desc", wantTwoTier)
	checkOrder("fileLastModified,desc", wantFileTime)
}

// TestCP1TSIDClockRollbackMonotonicAfterRestart covers CP-1 Regression C (clock rollback guard):
// After a restart where the system clock jumps backwards by 1 hour relative to persisted TSIDs,
// Store.SeedTSIDFloor ensures newly minted TSIDs remain strictly greater than MAX(short_id).
func TestCP1TSIDClockRollbackMonotonicAfterRestart(t *testing.T) {
	// Not parallel because id.NewTSID shares process-global monotonic state.
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cp1_tsid_rollback.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	r1aLibrary(t, store, "lib-clk", true)

	// Simulate existing DB rows written 1 hour ahead of current wall clock (equivalent to a -1h clock jump on restart).
	futureGen := id.NewTSIDGenerator(func() int64 { return time.Now().Add(time.Hour).UnixMilli() })
	futureShortID := futureGen.Next()
	if !id.IsCanonicalTSID(futureShortID) {
		t.Fatalf("invalid future TSID %q", futureShortID)
	}
	now := FormatBatchMillis(time.Now().UTC())
	r1aExec(t, store, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?, 'lib-clk', 'cid-future', 'FutureWork', 'Root/FutureWork', ?, ?, 'scan')`, futureShortID, futureShortID, now, now)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen DB (simulating process restart after clock jumped backwards by -1h).
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen after rollback: %v", err)
	}
	defer reopened.Close()

	minted := id.NewTSID()
	if minted <= futureShortID {
		t.Fatalf("post-rollback TSID %q is not strictly greater than persisted MAX(short_id) %q", minted, futureShortID)
	}
	if _, err := reopened.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib-clk",
		Dirs: []ScopedRefreshDir{{
			ParentCID: "cid-after", DirName: "AfterRollback", RelativePath: "Root/AfterRollback", ModifiedAt: time.Now().UTC(),
			Files: []ScopedRefreshFile{{FileID: "f-after", Name: "01.cbz", Size: 100}},
		}},
	}); err != nil {
		t.Fatalf("CommitScopedRefresh after rollback: %v", err)
	}
	afterSeriesID := mustSeriesIDByCID(t, reopened, "lib-clk", "cid-after")
	if afterSeriesID <= futureShortID {
		t.Fatalf("post-rollback materialized series TSID %q <= persisted future TSID %q", afterSeriesID, futureShortID)
	}
}

// TestCP1TSIDClockRollbackPrefixedTables verifies that Store.SeedTSIDFloor scans
// the prefixed TSID primary-key tables (users "u_", kobo_devices "kobo_",
// metadata_sources "msrc_") so a -1h wall-clock jump across restart never collides.
func TestCP1TSIDClockRollbackPrefixedTables(t *testing.T) {
	// Not parallel because id.NewTSID shares process-global monotonic state.
	cases := []struct {
		name      string
		offsetHrs time.Duration
		seed      func(t *testing.T, store *Store, futureTSID, now string)
	}{
		{
			name:      "users_u_prefix",
			offsetHrs: 2 * time.Hour,
			seed: func(t *testing.T, store *Store, futureTSID, now string) {
				r1aExec(t, store, `
INSERT INTO users(id,username,password_hash,role,created_at,updated_at)
VALUES(?, 'future_user', 'hash', 'user', ?, ?)`, "u_"+futureTSID, now, now)
			},
		},
		{
			name:      "kobo_devices_kobo_prefix",
			offsetHrs: 3 * time.Hour,
			seed: func(t *testing.T, store *Store, futureTSID, now string) {
				if _, err := store.ClaimAdmin(t.Context(), "admin", "AdminPass123!"); err != nil {
					t.Fatal(err)
				}
				r1aExec(t, store, `
INSERT INTO kobo_devices(id,user_id,name,token_hash,token_preview,created_at,updated_at)
VALUES(?, ?, 'FutureKobo', 'hash_future_kobo', 'prev', ?, ?)`,
					"kobo_"+futureTSID, PrimaryAdminUserID, now, now)
			},
		},
		{
			name:      "metadata_sources_msrc_prefix",
			offsetHrs: 4 * time.Hour,
			seed: func(t *testing.T, store *Store, futureTSID, now string) {
				r1aExec(t, store, `
INSERT INTO metadata_sources(id,source_key,kind,name,schema_type,created_at,updated_at)
VALUES(?, 'future_src_key', 'catalog', 'FutureSource', 'gallery_v1', ?, ?)`,
					"msrc_"+futureTSID, now, now)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			store, err := Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			futureGen := id.NewTSIDGenerator(func() int64 { return time.Now().Add(tc.offsetHrs).UnixMilli() })
			futureTSID := futureGen.Next()
			now := FormatBatchMillis(time.Now().UTC())
			tc.seed(t, store, futureTSID, now)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			reopened, err := Open(dbPath)
			if err != nil {
				t.Fatalf("reopen %s: %v", tc.name, err)
			}
			defer reopened.Close()

			minted := id.NewTSID()
			if minted <= futureTSID {
				t.Fatalf("%s: post-rollback minted TSID %q <= persisted future TSID %q", tc.name, minted, futureTSID)
			}
		})
	}
}
