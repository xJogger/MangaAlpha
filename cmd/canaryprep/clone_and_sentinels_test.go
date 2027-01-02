package main

import (
	"bytes"
	"context"
	"database/sql"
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
)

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
