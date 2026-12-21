package database

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildDuplicateAuditReportTwoTierAndUnionExclusion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "duplicates.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 1. Seed three physical libraries + one virtual union library mirroring physA.
	wdAcct, err := store.UpsertWebDAVAccount(ctx, WebDAVAccountSecret{
		WebDAVAccount: WebDAVAccount{
			Name:          "TestWD",
			BaseURL:       "https://webdav.example.test",
			RatePerSecond: 10,
		},
	}, false)
	if err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	for _, lib := range []Library{
		{ID: "lib_phys_a", Name: "本地主库A", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/nonexistent/a", Enabled: true},
		{ID: "lib_phys_b", Name: "网盘库B", ProviderType: Provider115, RootCID: "115:root_b", Enabled: true},
		{ID: "lib_phys_c", Name: "WebDAV库C", ProviderType: ProviderWebDAV, WebDAVAccountID: wdAcct.ID, RootCID: "webdav:/c", RootPath: "/c", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	now := "2026-07-05T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO metadata_sources(id, kind, name, enabled, ready, created_at, updated_at) VALUES
  ('src_ext_1', 'offline_sqlite', '图库源一号', 1, 1, ?, ?);

INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
  -- Sole copy in physA (will be mirrored into virtual union -> MUST produce 0 false positives!)
  ('s_sole',      'lib_phys_a', 'cid_sole',  '孤本作品',     '孤本作品',       1, ?, ?, 'scan1'),

  -- Cat1 Group A: BOTH same BGM #1001 AND same ext (src_ext_1, ext-1001) across physA & physB (must merge into 1 group, NOT printed twice!)
  -- Also physA has an intra-series duplicate Vol.02.cbz (40 MiB x 2) inside s_dual_a!
  ('s_dual_a',    'lib_phys_a', 'cid_da',    '双源重合A',    '完全版/双源重合', 3, ?, ?, 'scan1'),
  ('s_dual_b',    'lib_phys_b', 'cid_db',    '双源重合B',    '单行本/双源重合', 2, ?, ?, 'scan1'),

  -- Cat1 Group B: Same ext only (src_ext_1, ext-2002) across 3 physical libs -> largest reclaimable (300 MiB)
  ('s_ext_a',     'lib_phys_a', 'cid_ea',    '扩展重复A',    '扩展重复A',      1, ?, ?, 'scan1'),
  ('s_ext_b',     'lib_phys_b', 'cid_eb',    '扩展重复B',    '扩展重复B',      1, ?, ?, 'scan1'),
  ('s_ext_c',     'lib_phys_c', 'cid_ec',    '扩展重复C',    '扩展重复C',      1, ?, ?, 'scan1'),

  -- Cat1 Group C: Transitive overlap (X has bgm=3003+ext=3003, Y has bgm=3003, Z has ext=3003)
  ('s_tr_x',      'lib_phys_a', 'cid_tx',    '传递重合X',    '传递重合X',      1, ?, ?, 'scan1'),
  ('s_tr_y',      'lib_phys_b', 'cid_ty',    '传递重合Y',    '传递重合Y',      1, ?, ?, 'scan1'),
  ('s_tr_z',      'lib_phys_c', 'cid_tz',    '传递重合Z',    '传递重合Z',      1, ?, ?, 'scan1'),

  -- Cat2 unscraped same name + same size (50 MiB) -> detected
  ('s_u1',        'lib_phys_a', 'cid_u1',    '散本目录1',    '散本目录1',      2, ?, ?, 'scan1'),
  ('s_u2',        'lib_phys_b', 'cid_u2',    '散本目录2',    '散本目录2',      2, ?, ?, 'scan1');

INSERT INTO series_metadata(series_id, bgm_subject_id, ext_source_id, ext_entry_id, title, updated_at) VALUES
  ('s_sole',   999999, 'src_ext_1', 'ext-sole', '绝无仅有孤本', ?),
  ('s_dual_a', 1001,   'src_ext_1', 'ext-1001', '星河物语 完全版', ?),
  ('s_dual_b', 1001,   'src_ext_1', 'ext-1001', '星河物语 单行本', ?),
  ('s_ext_a',  NULL,   'src_ext_1', 'ext-2002', '霓虹夜话 A', ?),
  ('s_ext_b',  NULL,   'src_ext_1', 'ext-2002', '霓虹夜话 B', ?),
  ('s_ext_c',  NULL,   'src_ext_1', 'ext-2002', '霓虹夜话 C', ?),
  ('s_tr_x',   3003,   'src_ext_1', 'ext-3003', '传递作品 X', ?),
  ('s_tr_y',   3003,   '',          '',         '传递作品 Y', ?),
  ('s_tr_z',   NULL,   'src_ext_1', 'ext-3003', '传递作品 Z', ?);

INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, number_sort, created_at, updated_at, seen_scan_id) VALUES
  -- Sole copy book (same name/size will be copied into virtual union)
  ('b_sole_1',   's_sole',   'lib_phys_a', 'f_sole_1', 'cid_sole', 'Sole_01.cbz',    70<<20, '', '1111aaaa', 1, ?, ?, 'scan1'),

  -- Cat1 Group A:
  -- s_dual_a: Vol.01.cbz (100 MiB) + Vol.02.cbz (40 MiB) x 2 (intra-series dup!) = 180 MiB
  -- s_dual_b: Vol.01.cbz (100 MiB, cross-series already covered by Cat1!) + Vol.03.cbz (20 MiB) = 120 MiB
  -- Cat1 reclaimable = (180+120) - 180 = 120 MiB
  -- Cat2 must NOT emit Vol.01.cbz (covered by Cat1), MUST emit intra-series Vol.02.cbz (40 MiB reclaimable)!
  ('b_da_1',     's_dual_a', 'lib_phys_a', 'f_da_1',   'cid_da',   'Vol.01.cbz',    100<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_da_2a',    's_dual_a', 'lib_phys_a', 'f_da_2a',  'cid_da',   'Vol.02.cbz',     40<<20, '', '2222bbbb', 2, ?, ?, 'scan1'),
  ('b_da_2b',    's_dual_a', 'lib_phys_a', 'f_da_2b',  'cid_da',   'Vol.02.cbz',     40<<20, '', '2222bbbb', 3, ?, ?, 'scan1'),
  ('b_db_1',     's_dual_b', 'lib_phys_b', 'f_db_1',   'cid_db',   'Vol.01.cbz',    100<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_db_3',     's_dual_b', 'lib_phys_b', 'f_db_3',   'cid_db',   'Vol.03.cbz',     20<<20, '', '',         2, ?, ?, 'scan1'),

  -- Cat1 Group B: 200 MiB + 200 MiB + 100 MiB -> total 500 MiB, keep 200 MiB, reclaimable 300 MiB (highest!)
  ('b_ea_1',     's_ext_a',  'lib_phys_a', 'f_ea_1',   'cid_ea',   'ExtA_01.cbz',   200<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_eb_1',     's_ext_b',  'lib_phys_b', 'f_eb_1',   'cid_eb',   'ExtB_01.cbz',   200<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_ec_1',     's_ext_c',  'lib_phys_c', 'f_ec_1',   'cid_ec',   'ExtC_01.cbz',   100<<20, '', '',         1, ?, ?, 'scan1'),

  -- Cat1 Group C: 30 MiB + 20 MiB + 10 MiB -> total 60 MiB, keep 30 MiB, reclaimable 30 MiB
  ('b_tx_1',     's_tr_x',   'lib_phys_a', 'f_tx_1',   'cid_tx',   'TrX_01.cbz',     30<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_ty_1',     's_tr_y',   'lib_phys_b', 'f_ty_1',   'cid_ty',   'TrY_01.cbz',     20<<20, '', '',         1, ?, ?, 'scan1'),
  ('b_tz_1',     's_tr_z',   'lib_phys_c', 'f_tz_1',   'cid_tz',   'TrZ_01.cbz',     10<<20, '', '',         1, ?, ?, 'scan1'),

  -- Cat2: Same filename + SAME byte size (50 MiB, sha1 present) -> detected, 50 MiB reclaimable!
  ('b_u1_dup',   's_u1',     'lib_phys_a', 'f_u1_d',   'cid_u1',   'Loose_Special.cbz', 50<<20, '', 'deadbeef1234', 1, ?, ?, 'scan1'),
  ('b_u2_dup',   's_u2',     'lib_phys_b', 'f_u2_d',   'cid_u2',   'Loose_Special.cbz', 50<<20, '', 'deadbeef1234', 1, ?, ?, 'scan1'),

  -- Cat2 false-positive guard: SAME filename ("CommonVol01.cbz") with DIFFERENT byte sizes -> MUST NOT report!
  ('b_u1_diff',  's_u1',     'lib_phys_a', 'f_u1_x',   'cid_u1',   'CommonVol01.cbz',   15<<20, '', '',             2, ?, ?, 'scan1'),
  ('b_u2_diff',  's_u2',     'lib_phys_b', 'f_u2_x',   'cid_u2',   'CommonVol01.cbz',   16<<20, '', '',             2, ?, ?, 'scan1');
`,
		now, now,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now,
		now, now, now, now, now, now, now, now, now,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}

	// Create virtual union library containing lib_phys_a (mirrors s_sole, s_dual_a, s_ext_a, s_tr_x, s_u1).
	unionLib, _, err := store.CreateUnionLibrary(ctx, "虚拟联合测试库", true, []string{"lib_phys_a"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	// Capture shelf_revision.catalog before read-only audit.
	var catalogBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogBefore); err != nil {
		t.Fatalf("read catalogBefore: %v", err)
	}

	report, err := store.BuildDuplicateAuditReport(ctx, DuplicateExportOptions{})
	if err != nil {
		t.Fatalf("BuildDuplicateAuditReport: %v", err)
	}

	var catalogAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogAfter); err != nil {
		t.Fatalf("read catalogAfter: %v", err)
	}
	if catalogAfter != catalogBefore {
		t.Fatalf("shelf_revision.catalog bumped from %d to %d, want +0", catalogBefore, catalogAfter)
	}

	// Verify only 3 physical libraries scanned (virtual union hard-excluded).
	if len(report.ScannedLibraries) != 3 {
		t.Fatalf("ScannedLibraries = %d, want 3: %+v", len(report.ScannedLibraries), report.ScannedLibraries)
	}
	for _, lib := range report.ScannedLibraries {
		if lib.ID == unionLib.ID || lib.ProviderType == ProviderUnion {
			t.Fatalf("virtual union library leaked into ScannedLibraries: %+v", lib)
		}
	}

	// Verify Category 1: exactly 3 groups sorted descending by ReclaimableBytes:
	// #1 Group B (300 MiB), #2 Group A (120 MiB, merged BGM+Ext), #3 Group C (30 MiB, transitive 3-way)
	if len(report.SeriesGroups) != 3 {
		t.Fatalf("SeriesGroups = %d, want 3: %+v", len(report.SeriesGroups), report.SeriesGroups)
	}
	if report.SeriesGroups[0].ReclaimableBytes != 300<<20 || len(report.SeriesGroups[0].Series) != 3 {
		t.Fatalf("Cat1 #0 unexpected: %+v", report.SeriesGroups[0])
	}
	if report.SeriesGroups[1].ReclaimableBytes != 120<<20 || len(report.SeriesGroups[1].Series) != 2 {
		t.Fatalf("Cat1 #1 unexpected: %+v", report.SeriesGroups[1])
	}
	if len(report.SeriesGroups[1].MatchKeys) != 2 {
		t.Fatalf("Cat1 #1 should merge BGM + Ext into 1 group with 2 MatchKeys, got %v", report.SeriesGroups[1].MatchKeys)
	}
	if report.SeriesGroups[2].ReclaimableBytes != 30<<20 || len(report.SeriesGroups[2].Series) != 3 {
		t.Fatalf("Cat1 #2 (transitive merge) unexpected: %+v", report.SeriesGroups[2])
	}
	// Sole series must NEVER appear in any Cat1 group!
	for _, g := range report.SeriesGroups {
		for _, e := range g.Series {
			if e.SeriesID == "s_sole" || e.LibraryID == unionLib.ID {
				t.Fatalf("sole or union series falsely reported in Cat1: %+v", e)
			}
		}
	}

	// Verify Category 2: exactly 2 groups sorted descending by ReclaimableBytes:
	// #1 Loose_Special.cbz (50 MiB), #2 intra-series Vol.02.cbz inside s_dual_a (40 MiB).
	// CommonVol01.cbz (different sizes), Sole_01.cbz (union mirror), and cross-series Vol.01.cbz (covered by Cat1) MUST NOT appear!
	if len(report.BookGroups) != 2 {
		t.Fatalf("BookGroups = %d, want 2: %+v", len(report.BookGroups), report.BookGroups)
	}
	if report.BookGroups[0].FileName != "Loose_Special.cbz" || report.BookGroups[0].ReclaimableBytes != 50<<20 || len(report.BookGroups[0].Copies) != 2 {
		t.Fatalf("Cat2 #0 unexpected: %+v", report.BookGroups[0])
	}
	if report.BookGroups[1].FileName != "Vol.02.cbz" || report.BookGroups[1].ReclaimableBytes != 40<<20 || len(report.BookGroups[1].Copies) != 2 {
		t.Fatalf("Cat2 #1 (intra-series dup) unexpected: %+v", report.BookGroups[1])
	}
	for _, bg := range report.BookGroups {
		if bg.FileName == "CommonVol01.cbz" || bg.FileName == "Sole_01.cbz" || bg.FileName == "Vol.01.cbz" {
			t.Fatalf("forbidden false positive in Cat2: %+v", bg)
		}
	}

	wantTotalReclaimable := int64((300 + 120 + 30 + 50 + 40) << 20)
	if report.TotalReclaimableBytes != wantTotalReclaimable {
		t.Fatalf("TotalReclaimableBytes = %d, want %d", report.TotalReclaimableBytes, wantTotalReclaimable)
	}

	// Format UTF-8 text report and inspect structure & ordering.
	var buf bytes.Buffer
	if err := FormatDuplicateAuditReport(&buf, report); err != nil {
		t.Fatalf("FormatDuplicateAuditReport: %v", err)
	}
	txt := buf.String()
	for _, want := range []string{
		"扫描物理书库数: 3",
		"第一类（同外部刮削 ID 跨库/跨版本整套重复）组数: 3",
		"第二类（同名同字节大小单卷重复）组数: 2",
		"免责提示:",
		"Bangumi #1001",
		"ext-2002",
		"[本地主库A]",
		"[网盘库B]",
		"Loose_Special.cbz",
		"sha1: deadbeef1234",
		"Vol.02.cbz",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("formatted report missing %q:\n%s", want, txt)
		}
	}
	for _, forbidden := range []string{"虚拟联合测试库", "绝无仅有孤本", "Sole_01.cbz", "CommonVol01.cbz"} {
		if strings.Contains(txt, forbidden) {
			t.Errorf("formatted report must not contain %q:\n%s", forbidden, txt)
		}
	}
	// Verify descending reclaimable order in text output.
	idx300 := strings.Index(txt, "ext-2002")
	idx120 := strings.Index(txt, "Bangumi #1001")
	idx30 := strings.Index(txt, "Bangumi #3003")
	if !(idx300 > 0 && idx120 > idx300 && idx30 > idx120) {
		t.Fatalf("Cat1 groups not ordered descending by reclaimable space: idx300=%d idx120=%d idx30=%d", idx300, idx120, idx30)
	}
	idx50 := strings.Index(txt, "Loose_Special.cbz")
	idx40 := strings.Index(txt, "Vol.02.cbz")
	if !(idx50 > 0 && idx40 > idx50) {
		t.Fatalf("Cat2 groups not ordered descending by reclaimable space: idx50=%d idx40=%d", idx50, idx40)
	}

	// Explicitly passing ONLY virtual union library ID must return 0 libraries & 0 groups (fail-closed).
	unionOnlyReport, err := store.BuildDuplicateAuditReport(ctx, DuplicateExportOptions{
		LibraryIDs: []string{unionLib.ID},
	})
	if err != nil {
		t.Fatalf("union-only report: %v", err)
	}
	if len(unionOnlyReport.ScannedLibraries) != 0 || len(unionOnlyReport.SeriesGroups) != 0 || len(unionOnlyReport.BookGroups) != 0 {
		t.Fatalf("union-only filter must yield empty report, got %+v", unionOnlyReport)
	}

	// Explicitly scoping to lib_phys_a + lib_phys_c omits lib_phys_b (so Loose_Special.cbz no longer duplicates).
	scopedReport, err := store.BuildDuplicateAuditReport(ctx, DuplicateExportOptions{
		LibraryIDs: []string{"lib_phys_a", "lib_phys_c", unionLib.ID},
	})
	if err != nil {
		t.Fatalf("scoped report: %v", err)
	}
	if len(scopedReport.ScannedLibraries) != 2 {
		t.Fatalf("scoped ScannedLibraries = %d, want 2", len(scopedReport.ScannedLibraries))
	}
	if len(scopedReport.BookGroups) != 1 || scopedReport.BookGroups[0].FileName != "Vol.02.cbz" {
		t.Fatalf("scoped BookGroups = %+v, want only intra-series Vol.02.cbz", scopedReport.BookGroups)
	}
}

func TestBuildDuplicateAuditReportUsesIsolatedReadOnlyTempFileConn(t *testing.T) {
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "dup-temp-file.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_ro_1", Name: "物理库", ProviderType: ProviderLocal, RootCID: "local:/ro1", RootPath: "/nonexistent/ro1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-07-06T12:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
  ('s_ro_1', 'lib_ro_1', 'c1', 'SeriesA', 'SeriesA', 2, ?, ?, 'scan1');
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id) VALUES
  ('b_ro_1', 's_ro_1', 'lib_ro_1', 'f1', 'c1', 'Same.cbz', 1024, '', 1, ?, ?, 'scan1'),
  ('b_ro_2', 's_ro_1', 'lib_ro_1', 'f2', 'c1', 'Same.cbz', 1024, '', 2, ?, ?, 'scan1')`,
		now, now, now, now, now, now,
	); err != nil {
		t.Fatal(err)
	}

	// 1. Verify isolated read-only temp-file connection PRAGMAs and write rejection.
	if err := store.withReadOnlyTempFileConn(ctx, func(conn *sql.Conn) error {
		var tempStore, queryOnly, cacheSize int
		if err := conn.QueryRowContext(ctx, `
SELECT (SELECT temp_store FROM pragma_temp_store),
       (SELECT query_only FROM pragma_query_only),
       (SELECT cache_size FROM pragma_cache_size)`).Scan(&tempStore, &queryOnly, &cacheSize); err != nil {
			return err
		}
		if tempStore != 1 {
			t.Fatalf("isolated temp_store = %d, want 1 (FILE)", tempStore)
		}
		if queryOnly != 1 {
			t.Fatalf("isolated query_only = %d, want 1", queryOnly)
		}
		if cacheSize != -16384 {
			t.Fatalf("isolated cache_size = %d, want -16384", cacheSize)
		}
		if _, wErr := conn.ExecContext(ctx, `UPDATE libraries SET name = 'mutated' WHERE id = 'lib_ro_1'`); wErr == nil {
			t.Fatal("expected read-only temp-file connection to reject writes")
		}
		return nil
	}); err != nil {
		t.Fatalf("withReadOnlyTempFileConn: %v", err)
	}

	// 2. Verify BuildDuplicateAuditReport routes Category 2 through the isolated temp-file connection.
	before := duplicateAuditTempFileConnCount.Load()
	report, err := store.BuildDuplicateAuditReport(ctx, DuplicateExportOptions{})
	if err != nil {
		t.Fatalf("BuildDuplicateAuditReport: %v", err)
	}
	after := duplicateAuditTempFileConnCount.Load()
	if after <= before {
		t.Fatalf("expected BuildDuplicateAuditReport to execute on isolated temp-file conn (before=%d after=%d)", before, after)
	}
	if len(report.BookGroups) != 1 || report.BookGroups[0].FileName != "Same.cbz" {
		t.Fatalf("unexpected Category 2 duplicate groups: %+v", report.BookGroups)
	}

	// 3. Verify resident Store.db pool still keeps default temp_store=2 (MEMORY) and cache_size=-16384.
	var poolTempStore, poolCacheSize int
	if err := store.DB().QueryRowContext(ctx, `
SELECT (SELECT temp_store FROM pragma_temp_store),
       (SELECT cache_size FROM pragma_cache_size)`).Scan(&poolTempStore, &poolCacheSize); err != nil {
		t.Fatal(err)
	}
	if poolTempStore != 2 || poolCacheSize != -16384 {
		t.Fatalf("resident pool mutated: temp_store=%d cache_size=%d, want 2 and -16384", poolTempStore, poolCacheSize)
	}
}
