package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/app"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
)

func openRO(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=ro&_pragma=busy_timeout(10000)"))
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func TestPerfseedWithLegacyAuxDBsAndLiveServerUpgrade(t *testing.T) {
	ctx := t.Context()
	outDir := filepath.Join(t.TempDir(), "fixture")

	var stdout, stderr bytes.Buffer
	if err := run(ctx, []string{
		"--scale", "smoke",
		"--out-dir", outDir,
		"--with-legacy-aux-dbs",
		"--legacy-bgm-subjects", "400",
		"--legacy-bgm-relations", "500",
		"--legacy-extmeta-rows", "300",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("perfseed --with-legacy-aux-dbs failed: %v\nstderr=%s", err, stderr.String())
	}

	dataDir := filepath.Join(outDir, "data")
	mainPath := filepath.Join(dataDir, legacyMainDBName)
	bgmPath := filepath.Join(dataDir, legacyBangumiDirName, legacyBangumiDBName)
	ftsPath := filepath.Join(dataDir, legacyBangumiDirName, legacyBangumiFTSName)
	sidecarPath := filepath.Join(dataDir, legacyExtmetaDirName, legacyExtmetaSourceID+".index.db")

	// 1. Verify legacy state immediately after perfseed.
	mainDB := openRO(t, mainPath)
	var sv, bv string
	if err := mainDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_series_version'`).Scan(&sv); err != nil || sv != "v3" {
		t.Fatalf("search_fts_series_version = %q err=%v, want v3", sv, err)
	}
	if err := mainDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_books_version'`).Scan(&bv); err != nil || bv != "v3" {
		t.Fatalf("search_fts_books_version = %q err=%v, want v3", bv, err)
	}
	for _, resetKey := range []string{shortIDReadySettingKey, seriesSortKeysV2SettingKey} {
		var tmp string
		if err := mainDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, resetKey).Scan(&tmp); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("setting %s = %q err=%v, want sql.ErrNoRows before upgrade", resetKey, tmp, err)
		}
	}
	for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
		var total, emptyCnt int
		if err := mainDB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN short_id = '' THEN 1 ELSE 0 END), 0) FROM `+tbl).Scan(&total, &emptyCnt); err != nil {
			t.Fatalf("query pre-upgrade short_id on %s: %v", tbl, err)
		}
		if total == 0 || emptyCnt != total {
			t.Fatalf("pre-upgrade %s short_id: total=%d empty=%d, want non-zero rows all empty", tbl, total, emptyCnt)
		}
	}
	var enabled, ready, onlineEnabled int
	var autoUp, schemaType string
	if err := mainDB.QueryRow(`
SELECT enabled, ready, online_enabled, auto_update, schema_type
FROM metadata_sources WHERE id = ?`, legacyExtmetaSourceID).Scan(&enabled, &ready, &onlineEnabled, &autoUp, &schemaType); err != nil {
		t.Fatalf("metadata_sources row missing: %v", err)
	}
	if enabled != 1 || ready != 1 || onlineEnabled != 0 || autoUp != "manual" || schemaType != "gallery_v1" {
		t.Fatalf("unexpected metadata_sources row: enabled=%d ready=%d online=%d auto=%q schema=%q",
			enabled, ready, onlineEnabled, autoUp, schemaType)
	}
	_ = mainDB.Close()

	bgmDB := openRO(t, bgmPath)
	var termsVer string
	var subjCnt, relCnt, revIdxCnt int
	if err := bgmDB.QueryRow(`SELECT value FROM meta WHERE key = 'terms_schema_version'`).Scan(&termsVer); err != nil || termsVer != "5" {
		t.Fatalf("terms_schema_version = %q err=%v, want 5", termsVer, err)
	}
	if err := bgmDB.QueryRow(`SELECT COUNT(*) FROM bgm_subjects`).Scan(&subjCnt); err != nil || subjCnt != 400 {
		t.Fatalf("bgm_subjects count = %d err=%v, want 400", subjCnt, err)
	}
	if err := bgmDB.QueryRow(`SELECT COUNT(*) FROM bgm_subject_relations`).Scan(&relCnt); err != nil || relCnt != 500 {
		t.Fatalf("bgm_subject_relations count = %d err=%v, want 500", relCnt, err)
	}
	if err := bgmDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bgm_subject_relations_rel'`).Scan(&revIdxCnt); err != nil || revIdxCnt != 0 {
		t.Fatalf("expected idx_bgm_subject_relations_rel absent, got %d (err=%v)", revIdxCnt, err)
	}
	_ = bgmDB.Close()

	scDB := openRO(t, sidecarPath)
	var cjkVer string
	var entryCnt int
	if err := scDB.QueryRow(`SELECT value FROM ext_meta WHERE key = 'cjk_index_version'`).Scan(&cjkVer); err != nil || cjkVer != "1" {
		t.Fatalf("cjk_index_version = %q err=%v, want 1", cjkVer, err)
	}
	if err := scDB.QueryRow(`SELECT COUNT(*) FROM ext_entries`).Scan(&entryCnt); err != nil || entryCnt != 300 {
		t.Fatalf("ext_entries count = %d err=%v, want 300", entryCnt, err)
	}
	_ = scDB.Close()

	// 2. Boot real MangaAlpha app and assert fast /health (< 5s) + full async upgrade convergence.
	bootStart := time.Now()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          10 * time.Millisecond,
			FTSStartDelay:           10 * time.Millisecond,
			GalleryMaintenanceDelay: 10 * time.Millisecond,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start failed: %v", err)
	}
	resp, err := http.Get("http://" + a.ListenAddr() + "/health")
	if err != nil {
		_ = a.Close()
		t.Fatalf("GET /health failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = a.Close()
		t.Fatalf("GET /health status = %d, want 200", resp.StatusCode)
	}
	if elapsed := time.Since(bootStart); elapsed > 5*time.Second {
		_ = a.Close()
		t.Fatalf("boot took %v (> 5s)", elapsed)
	}

	// Wait until /health upgrading flips false AND all 3 databases reach their target upgraded versions.
	deadline := time.Now().Add(30 * time.Second)
	for {
		allReady := func() bool {
			hResp, hErr := http.Get("http://" + a.ListenAddr() + "/health")
			if hErr != nil {
				return false
			}
			var health struct {
				Status    string `json:"status"`
				Upgrading bool   `json:"upgrading"`
			}
			decErr := json.NewDecoder(hResp.Body).Decode(&health)
			_ = hResp.Body.Close()
			if hResp.StatusCode != http.StatusOK || decErr != nil || health.Status != "ok" || health.Upgrading {
				return false
			}

			mDB, e1 := sql.Open("sqlite", database.SQLiteFileURI(mainPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e1 != nil {
				return false
			}
			defer mDB.Close()
			var sVer, bVer, shortReady, sortV2 string
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_series_version'`).Scan(&sVer)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_books_version'`).Scan(&bVer)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, shortIDReadySettingKey).Scan(&shortReady)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, seriesSortKeysV2SettingKey).Scan(&sortV2)
			if sVer != "v4" || bVer != "v4" || shortReady != "1" || sortV2 != "1" {
				return false
			}
			for _, tbl := range []string{"libraries", "series", "books", "collections", "readlists"} {
				var emptyCnt int
				if mDB.QueryRow(`SELECT COUNT(*) FROM `+tbl+` WHERE short_id = ''`).Scan(&emptyCnt) != nil || emptyCnt != 0 {
					return false
				}
				var sampleShortID string
				if mDB.QueryRow(`SELECT short_id FROM `+tbl+` LIMIT 1`).Scan(&sampleShortID) != nil || !id.IsCanonicalTSID(sampleShortID) {
					return false
				}
			}

			bDB, e2 := sql.Open("sqlite", database.SQLiteFileURI(bgmPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e2 != nil {
				return false
			}
			defer bDB.Close()
			var tVer string
			var idx int
			_ = bDB.QueryRow(`SELECT value FROM meta WHERE key = 'terms_schema_version'`).Scan(&tVer)
			_ = bDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bgm_subject_relations_rel'`).Scan(&idx)
			if tVer != "6" || idx != 1 {
				return false
			}

			fDB, e3 := sql.Open("sqlite", database.SQLiteFileURI(ftsPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e3 != nil {
				return false
			}
			defer fDB.Close()
			var fVer, fSig string
			if fDB.QueryRow(`SELECT value FROM fts_meta WHERE key = 'fts_schema_version'`).Scan(&fVer) != nil || fVer != "4" {
				return false
			}
			if fDB.QueryRow(`SELECT value FROM fts_meta WHERE key = 'source_sig'`).Scan(&fSig) != nil || !strings.Contains(fSig, "|t6|") {
				return false
			}

			sDB, e4 := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e4 != nil {
				return false
			}
			defer sDB.Close()
			var cVer string
			_ = sDB.QueryRow(`SELECT value FROM ext_meta WHERE key = 'cjk_index_version'`).Scan(&cVer)
			return cVer == "2"
		}()
		if allReady {
			break
		}
		if time.Now().After(deadline) {
			_ = a.Close()
			t.Fatal("timed out waiting for legacy aux DB upgrades to complete")
		}
		time.Sleep(100 * time.Millisecond)
	}

	shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	if srvErr := <-errCh; srvErr != nil {
		t.Fatalf("server error: %v", srvErr)
	}
}

func TestPerfseedLegacyFlagValidation(t *testing.T) {
	if defaultLegacyExtmetaRows != 100001 {
		t.Fatalf("defaultLegacyExtmetaRows = %d, want 100001 (> 100000 surgical patch threshold)", defaultLegacyExtmetaRows)
	}
	ctx := t.Context()
	outDir := filepath.Join(t.TempDir(), "bad")
	for _, args := range [][]string{
		{"--out-dir", outDir, "--with-legacy-aux-dbs", "--legacy-bgm-subjects", "0"},
		{"--out-dir", outDir, "--with-legacy-aux-dbs", "--legacy-bgm-relations", "-1"},
		{"--out-dir", outDir, "--with-legacy-aux-dbs", "--legacy-extmeta-rows", "0"},
		{"--out-dir", outDir, "--with-legacy-aux-dbs", "--extmeta-rows", "0"},
		{"--out-dir", outDir, "--with-legacy-aux-dbs", "--legacy-extmeta-rows", "100", "--extmeta-rows", "200"},
	} {
		var out, errBuf bytes.Buffer
		if err := run(ctx, args, &out, &errBuf); err == nil {
			t.Fatalf("expected error for args %v, got nil", args)
		}
	}

	t.Setenv(envExtmetaRowsKey, "not-a-number")
	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{"--out-dir", outDir, "--with-legacy-aux-dbs"}, &out, &errBuf); err == nil {
		t.Fatal("expected error for invalid PERFSEED_EXTMETA_ROWS env var, got nil")
	}
}

func TestPerfseedLegacyUpgradePendingAndSentinelsConvergence(t *testing.T) {
	ctx := t.Context()
	outDir := filepath.Join(t.TempDir(), "fixture-pending")

	// Also verify PERFSEED_EXTMETA_ROWS env var works when CLI flag is omitted.
	t.Setenv(envExtmetaRowsKey, "250")
	var stdout, stderr bytes.Buffer
	if err := run(ctx, []string{
		"--scale", "smoke",
		"--out-dir", outDir,
		"--with-legacy-aux-dbs",
		"--legacy-upgrade-pending",
		"--legacy-bgm-subjects", "300",
		"--legacy-bgm-relations", "400",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("perfseed --with-legacy-aux-dbs --legacy-upgrade-pending failed: %v\nstderr=%s", err, stderr.String())
	}

	dataDir := filepath.Join(outDir, "data")
	mainPath := filepath.Join(dataDir, legacyMainDBName)
	bgmPath := filepath.Join(dataDir, legacyBangumiDirName, legacyBangumiDBName)
	ftsPath := filepath.Join(dataDir, legacyBangumiDirName, legacyBangumiFTSName)
	sidecarPath := filepath.Join(dataDir, legacyExtmetaDirName, legacyExtmetaSourceID+".index.db")

	// Pre-upgrade checks: S1-S5 sentinels, empty book_version_v2_ready, 250 extmeta rows.
	preMain := openRO(t, mainPath)
	var bVerReady string
	if err := preMain.QueryRow(`SELECT value FROM settings WHERE key = ?`, bookVersionV2SettingKey).Scan(&bVerReady); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("pre-upgrade %s = %q err=%v, want ErrNoRows", bookVersionV2SettingKey, bVerReady, err)
	}
	var s4ZipBefore int
	if err := preMain.QueryRow(`SELECT COUNT(*) FROM zip_indexes WHERE book_id = ?`, perfFossilBookS4ID).Scan(&s4ZipBefore); err != nil || s4ZipBefore != 0 {
		t.Fatalf("pre-upgrade S4 union zip_indexes count = %d err=%v, want 0", s4ZipBefore, err)
	}
	_ = preMain.Close()

	preSide := openRO(t, sidecarPath)
	var extCnt int
	if err := preSide.QueryRow(`SELECT COUNT(*) FROM ext_entries`).Scan(&extCnt); err != nil || extCnt != 250 {
		t.Fatalf("pre-upgrade ext_entries count = %d err=%v, want 250 from %s", extCnt, err, envExtmetaRowsKey)
	}
	_ = preSide.Close()

	// Boot real MangaAlpha app and wait for full 3-DB upgrade convergence.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	a, err := app.New(ctx, app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &app.StartupStagger{
			WarmShelfDelay:          10 * time.Millisecond,
			FTSStartDelay:           10 * time.Millisecond,
			GalleryMaintenanceDelay: 10 * time.Millisecond,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start failed: %v", err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		done := func() bool {
			resp, hErr := http.Get("http://" + a.ListenAddr() + "/health")
			if hErr != nil {
				return false
			}
			var health struct {
				Status    string `json:"status"`
				Upgrading bool   `json:"upgrading"`
				Failed    bool   `json:"failed"`
			}
			decErr := json.NewDecoder(resp.Body).Decode(&health)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || decErr != nil || health.Status != "ok" || health.Upgrading || health.Failed {
				return false
			}
			mDB, e1 := sql.Open("sqlite", database.SQLiteFileURI(mainPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e1 != nil {
				return false
			}
			defer mDB.Close()
			var shortReady, sortV2, bv2, sVer, bVer string
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, shortIDReadySettingKey).Scan(&shortReady)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, seriesSortKeysV2SettingKey).Scan(&sortV2)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, bookVersionV2SettingKey).Scan(&bv2)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_series_version'`).Scan(&sVer)
			_ = mDB.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_books_version'`).Scan(&bVer)
			if shortReady != "1" || sortV2 != "1" || bv2 != "1" || sVer != "v4" || bVer != "v4" {
				return false
			}
			bDB, e2 := sql.Open("sqlite", database.SQLiteFileURI(bgmPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e2 != nil {
				return false
			}
			defer bDB.Close()
			var tVer string
			var idxCnt int
			_ = bDB.QueryRow(`SELECT value FROM meta WHERE key = 'terms_schema_version'`).Scan(&tVer)
			_ = bDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bgm_subject_relations_rel'`).Scan(&idxCnt)
			if tVer != "6" || idxCnt != 1 {
				return false
			}
			fDB, e3 := sql.Open("sqlite", database.SQLiteFileURI(ftsPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e3 != nil {
				return false
			}
			defer fDB.Close()
			var fVer string
			if fDB.QueryRow(`SELECT value FROM fts_meta WHERE key = 'fts_schema_version'`).Scan(&fVer) != nil || fVer != "4" {
				return false
			}
			sDB, e4 := sql.Open("sqlite", database.SQLiteFileURI(sidecarPath, "mode=ro&_pragma=busy_timeout(2000)"))
			if e4 != nil {
				return false
			}
			defer sDB.Close()
			var cVer string
			_ = sDB.QueryRow(`SELECT value FROM ext_meta WHERE key = 'cjk_index_version'`).Scan(&cVer)
			return cVer == "2"
		}()
		if done {
			break
		}
		if time.Now().After(deadline) {
			_ = a.Close()
			t.Fatalf("timed out waiting for S1-S5 + 3-DB upgrade convergence; logs:\n%s", logBuf.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	if srvErr := <-errCh; srvErr != nil {
		t.Fatalf("server error: %v", srvErr)
	}

	// Verify S1-S5 post-upgrade invariants and adaptive cache budget log emission.
	if !strings.Contains(logBuf.String(), "heavy_cache_budget_mib=") {
		t.Fatalf("expected startup log to contain heavy_cache_budget_mib, got:\n%s", logBuf.String())
	}

	postMain := openRO(t, mainPath)
	defer postMain.Close()

	// S1: nanosecond truncated to milliseconds across book + all 5 derived tables.
	s1AlignedVer := perfFossilBookVersion(perfFossilS1FileID, "Vol01.cbz", perfFossilS1Size, perfFossilS1SHA1, perfFossilS1AlignedMtime)
	var s1Mod, s1EpubVer, s1SeriesThumbVer, s1BookThumbVer, s1ZipVer, s1ComicInfoVer string
	if err := postMain.QueryRow(`SELECT COALESCE(file_modified_at,''), COALESCE(epub_layout_version,'') FROM books WHERE id = ?`, perfFossilBookS1ID).Scan(&s1Mod, &s1EpubVer); err != nil {
		t.Fatalf("query S1 book: %v", err)
	}
	if s1Mod != perfFossilS1AlignedMtime || s1EpubVer != s1AlignedVer {
		t.Fatalf("S1 book mismatch: mod=%q epub=%q, want %q / %q", s1Mod, s1EpubVer, perfFossilS1AlignedMtime, s1AlignedVer)
	}
	if err := postMain.QueryRow(`SELECT source_version FROM series_thumbnails WHERE series_id = ?`, perfFossilSeriesS1ID).Scan(&s1SeriesThumbVer); err != nil || s1SeriesThumbVer != s1AlignedVer {
		t.Fatalf("S1 series_thumbnails source_version = %q err=%v, want %q", s1SeriesThumbVer, err, s1AlignedVer)
	}
	if err := postMain.QueryRow(`SELECT source_version FROM book_thumbnails WHERE book_id = ?`, perfFossilBookS1ID).Scan(&s1BookThumbVer); err != nil || s1BookThumbVer != s1AlignedVer {
		t.Fatalf("S1 book_thumbnails source_version = %q err=%v, want %q", s1BookThumbVer, err, s1AlignedVer)
	}
	if err := postMain.QueryRow(`SELECT version FROM zip_indexes WHERE book_id = ?`, perfFossilBookS1ID).Scan(&s1ZipVer); err != nil || s1ZipVer != s1AlignedVer {
		t.Fatalf("S1 zip_indexes version = %q err=%v, want %q", s1ZipVer, err, s1AlignedVer)
	}
	if err := postMain.QueryRow(`SELECT comicinfo_version FROM book_metadata WHERE book_id = ?`, perfFossilBookS1ID).Scan(&s1ComicInfoVer); err != nil || s1ComicInfoVer != s1AlignedVer {
		t.Fatalf("S1 book_metadata comicinfo_version = %q err=%v, want %q", s1ComicInfoVer, err, s1AlignedVer)
	}

	// S2: Windows drive-letter colon preserved & aligned.
	s2AlignedVer := perfFossilBookVersion(perfFossilS2FileID, "Vol02.cbz", perfFossilS2Size, perfFossilS2SHA1, perfFossilS2AlignedMtime)
	var s2ZipVer string
	if err := postMain.QueryRow(`SELECT version FROM zip_indexes WHERE book_id = ?`, perfFossilBookS2ID).Scan(&s2ZipVer); err != nil || s2ZipVer != s2AlignedVer {
		t.Fatalf("S2 Windows colon zip_indexes version = %q err=%v, want %q", s2ZipVer, err, s2AlignedVer)
	}

	// S4: Union book inherited aligned timestamp and resurrected zip_indexes.
	var s4ZipAfter int
	if err := postMain.QueryRow(`SELECT COUNT(*) FROM zip_indexes WHERE book_id = ?`, perfFossilBookS4ID).Scan(&s4ZipAfter); err != nil || s4ZipAfter != 1 {
		t.Fatalf("S4 union zip_indexes count = %d err=%v, want 1", s4ZipAfter, err)
	}

	// S5: User assets & TSIDs preserved.
	var progCnt, colCnt, rlCnt, koboCnt int
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM book_read_progress WHERE book_id IN (?, ?)`, perfFossilBookS1ID, perfFossilBookS2ID).Scan(&progCnt)
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM collection_series WHERE collection_id = ?`, perfFossilColS5ID).Scan(&colCnt)
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM readlist_books WHERE readlist_id = ?`, perfFossilRLS5ID).Scan(&rlCnt)
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM kobo_device_entitlements WHERE device_id = ?`, perfFossilKoboDevID).Scan(&koboCnt)
	if progCnt != 2 || colCnt != 1 || rlCnt != 1 || koboCnt != 1 {
		t.Fatalf("S5 user assets mismatch: prog=%d col=%d rl=%d kobo=%d", progCnt, colCnt, rlCnt, koboCnt)
	}
	for _, q := range []struct {
		name string
		sql  string
	}{
		{"collection", `SELECT short_id FROM collections WHERE id = '` + perfFossilColS5ID + `'`},
		{"readlist", `SELECT short_id FROM readlists WHERE id = '` + perfFossilRLS5ID + `'`},
		{"book_s1", `SELECT short_id FROM books WHERE id = '` + perfFossilBookS1ID + `'`},
	} {
		var sid string
		if err := postMain.QueryRow(q.sql).Scan(&sid); err != nil || !id.IsCanonicalTSID(sid) {
			t.Fatalf("S5 %s short_id = %q err=%v, want canonical TSID", q.name, sid, err)
		}
	}

	// Verify global_stats_rollup zero drift against actual zip_indexes & series_thumbnails.
	var rZip, aZip, rThumb, aThumb int64
	if err := postMain.QueryRow(`SELECT zip_index_count, thumb_count FROM global_stats_rollup WHERE id = 1`).Scan(&rZip, &rThumb); err != nil {
		t.Fatalf("query global_stats_rollup: %v", err)
	}
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM zip_indexes`).Scan(&aZip)
	_ = postMain.QueryRow(`SELECT COUNT(*) FROM series_thumbnails`).Scan(&aThumb)
	if rZip != aZip || rThumb != aThumb {
		t.Fatalf("global_stats_rollup drift: rollup=(zip:%d,thumb:%d) actual=(zip:%d,thumb:%d)", rZip, rThumb, aZip, aThumb)
	}
}

func TestPerfseedLegacyUpgradePendingStandalone(t *testing.T) {
	ctx := t.Context()
	outDir := filepath.Join(t.TempDir(), "pending-only")

	var stdout, stderr bytes.Buffer
	if err := run(ctx, []string{
		"--scale", "smoke",
		"--out-dir", outDir,
		"--legacy-upgrade-pending",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("perfseed --legacy-upgrade-pending failed: %v\nstderr=%s", err, stderr.String())
	}

	mainPath := filepath.Join(outDir, "data", legacyMainDBName)
	db := openRO(t, mainPath)
	defer db.Close()

	var sv, bv string
	if err := db.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_series_version'`).Scan(&sv); err != nil || sv != "v3" {
		t.Fatalf("search_fts_series_version = %q err=%v, want v3", sv, err)
	}
	if err := db.QueryRow(`SELECT value FROM settings WHERE key = 'search_fts_books_version'`).Scan(&bv); err != nil || bv != "v3" {
		t.Fatalf("search_fts_books_version = %q err=%v, want v3", bv, err)
	}
	var fossilBooks int
	if err := db.QueryRow(`SELECT COUNT(*) FROM books WHERE id >= ? AND id < ?`, perfFossilPrefix, perfFossilPrefixUpper).Scan(&fossilBooks); err != nil || fossilBooks != 6 {
		t.Fatalf("fossil sentinel books = %d err=%v, want 6", fossilBooks, err)
	}
}
