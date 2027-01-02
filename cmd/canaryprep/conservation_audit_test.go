package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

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
