package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func seedPendingLegacyMainDB(t *testing.T, dataDir string, bookCount int) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(dataDir, "fake-komga-115.db")
	store, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("seed open db: %v", err)
	}
	if _, err := store.ClaimAdmin(ctx, "gateadmin", "GatePassword123!"); err != nil {
		_ = store.Close()
		t.Fatalf("seed claim admin: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "l_gate_legacy", Name: "GateLegacy", ProviderType: database.ProviderLocal,
		RootCID: "local:gate", RootPath: "/gate", Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	const oldTS = "2025-05-01T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id, short_id, library_id, cid, name, relative_path, created_at, updated_at, seen_scan_id)
VALUES('s_gate_1', '', 'l_gate_legacy', 'cid-1', 'GateWork', 'Root/GateWork', ?, ?, 'scan-1')`, oldTS, oldTS); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_created_at, file_modified_at, number_sort, created_at, updated_at, seen_scan_id)
VALUES(?, '', 's_gate_1', 'l_gate_legacy', ?, 'cid-1', ?, 1024, '', 'sha', ?, ?, ?, ?, ?, 'scan-1')`)
	if err != nil {
		_ = tx.Rollback()
		_ = store.Close()
		t.Fatal(err)
	}
	defer stmt.Close()
	for i := 1; i <= bookCount; i++ {
		if _, err := stmt.ExecContext(ctx,
			fmt.Sprintf("b_gate_%05d", i),
			fmt.Sprintf("f_gate_%05d", i),
			fmt.Sprintf("Vol %05d.cbz", i),
			oldTS, oldTS, float64(i), oldTS, oldTS,
		); err != nil {
			_ = tx.Rollback()
			_ = store.Close()
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		_ = store.Close()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	// Reset upgrade ready markers to simulate a pre-v4.7 non-empty database awaiting fused startup upgrade.
	if _, err := store.DB().ExecContext(ctx, `
DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2');
UPDATE libraries SET short_id='';
UPDATE series SET short_id='', ingest_batch_at='', latest_book_content_updated_at='';
UPDATE books SET short_id='', content_updated_at='', sort_created_at='', sort_modified_at='';
`); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("seed close db: %v", err)
	}
}

// TestAppStartupUpgradeGateLifecycleAndSIGTERMShutdown covers CP-1 Regression C (App lifecycle):
//  1. Fresh empty DB has 0ms fast-path (UpgradeGate().Ready() == true immediately).
//  2. Legacy non-empty DB launches background upgrade after HTTP port binds, finishes cleanly
//     with /health flipping to upgrading:false, and subsequent restart hits 0ms fast-path.
//  3. Simulated SIGTERM (App.Shutdown + App.Close) while an upgrade is active finishes within <= 5s
//     with zero "database is closed" errors and bulk_mode cleanly restored to 0.
func TestAppStartupUpgradeGateLifecycleAndSIGTERMShutdown(t *testing.T) {
	// Part 1: Fresh empty DB fast-path.
	t.Run("fresh-fast-path", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		a, err := New(context.Background(), Options{
			Host:                 "127.0.0.1",
			Port:                 0,
			DataDir:              t.TempDir(),
			Logger:               logger,
			InitialAdminUsername: "freshadmin",
			InitialAdminPassword: "FreshPassword123!",
		})
		if err != nil {
			t.Fatalf("app.New fresh: %v", err)
		}
		defer a.Close()
		if !a.UpgradeGate().Ready() {
			t.Fatal("fresh empty DB must immediately report UpgradeGate().Ready() == true")
		}
	})

	// Part 2: Legacy DB runs background upgrade -> ready -> routine restart fast-path.
	t.Run("legacy-upgrade-and-restart", func(t *testing.T) {
		dataDir := t.TempDir()
		seedPendingLegacyMainDB(t, dataDir, 250)

		var logBuf lockedBuffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		a, err := New(context.Background(), Options{
			Host:    "127.0.0.1",
			Port:    0,
			DataDir: dataDir,
			Logger:  logger,
		})
		if err != nil {
			t.Fatalf("app.New legacy: %v", err)
		}
		if _, err := a.Start(); err != nil {
			_ = a.Close()
			t.Fatalf("app.Start: %v", err)
		}
		addr := a.ListenAddr()

		// /health must respond 200 OK immediately even if upgrade is still running.
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			_ = a.Close()
			t.Fatalf("GET /health: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = a.Close()
			t.Fatalf("GET /health status=%d body=%s", resp.StatusCode, string(body))
		}

		// Wait for background upgrade to complete.
		waitCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.UpgradeGate().WaitReady(waitCtx); err != nil {
			_ = a.Close()
			t.Fatalf("WaitReady: %v", err)
		}

		resp, err = http.Get("http://" + addr + "/health")
		if err != nil {
			_ = a.Close()
			t.Fatalf("post-upgrade GET /health: %v", err)
		}
		var payload map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			resp.Body.Close()
			_ = a.Close()
			t.Fatal(err)
		}
		resp.Body.Close()
		if payload["status"] != "ok" || payload["upgrading"] != false {
			_ = a.Close()
			t.Fatalf("post-upgrade /health = %+v", payload)
		}

		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		if err := a.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if strings.Contains(logBuf.String(), "database is closed") {
			t.Fatalf("unexpected 'database is closed' error in logs:\n%s", logBuf.String())
		}

		// Routine restart on the now-upgraded DB must hit 0ms Ready() == true fast-path!
		a2, err := New(context.Background(), Options{
			Host:    "127.0.0.1",
			Port:    0,
			DataDir: dataDir,
			Logger:  logger,
		})
		if err != nil {
			t.Fatalf("app.New restart: %v", err)
		}
		defer a2.Close()
		if !a2.UpgradeGate().Ready() {
			t.Fatal("routine restart after completed upgrade must immediately be Ready()")
		}
	})

	// Part 3: Simulated SIGTERM mid-upgrade exits <= 5s with zero "database is closed" errors and bulk_mode=0.
	t.Run("sigterm-mid-upgrade", func(t *testing.T) {
		dataDir := t.TempDir()
		seedPendingLegacyMainDB(t, dataDir, 600)

		var logBuf lockedBuffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		a, err := New(context.Background(), Options{
			Host:    "127.0.0.1",
			Port:    0,
			DataDir: dataDir,
			Logger:  logger,
		})
		if err != nil {
			t.Fatalf("app.New mid-upgrade: %v", err)
		}
		if _, err := a.Start(); err != nil {
			_ = a.Close()
			t.Fatalf("app.Start: %v", err)
		}

		// Immediately trigger graceful SIGTERM shutdown while background upgrade is in flight.
		start := time.Now()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		if err := a.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown mid-upgrade: %v", err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("Close mid-upgrade: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("SIGTERM shutdown took %v, exceeded 5s budget", elapsed)
		}
		if strings.Contains(logBuf.String(), "database is closed") {
			t.Fatalf("SIGTERM mid-upgrade logged 'database is closed':\n%s", logBuf.String())
		}

		// Verify bulk_mode was cleanly restored to 0 on disk.
		checkStore, err := database.OpenWithOptions(filepath.Join(dataDir, "fake-komga-115.db"), database.OpenOptions{
			DeferUpgradeToGate: true,
		})
		if err != nil {
			t.Fatalf("reopen after SIGTERM: %v", err)
		}
		defer checkStore.Close()
		var bulkMode int
		if err := checkStore.DB().QueryRow(`SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); err != nil || bulkMode != 0 {
			t.Fatalf("bulk_mode after SIGTERM = %d err=%v, want 0", bulkMode, err)
		}
	})
}

// TestAppCP3UpgradeGateFTSLaggingReadyOnGateOpen verifies CP-3 #3 end-to-end:
// when a database has up-to-date short_ids and sort keys but lagging FTS5
// version markers (v3), app.New activates UpgradeMaintenanceGate, rebuilds
// main-DB FTS5 before gate.MarkReady(), guarantees SearchIndexReady() == (true, true)
// the exact moment WaitReady returns, and serves immediate FTS search HTTP 200.
func TestAppCP3UpgradeGateFTSLaggingReadyOnGateOpen(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "fake-komga-115.db")

	seed, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("seed open db: %v", err)
	}
	if _, err := seed.ClaimAdmin(ctx, "ftsadmin", "FtsAdminPass123!"); err != nil {
		_ = seed.Close()
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if err := seed.UpsertLibrary(ctx, database.Library{
		ID: "l_fts_gate", Name: "FTSGateLib", ProviderType: database.ProviderLocal,
		RootCID: "local:ftsgate", RootPath: "/ftsgate", Enabled: true,
	}); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	const ts = "2026-05-01T10:00:00.000Z"
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id, short_id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES('s_fts_gate', '0000000000001', 'l_fts_gate', 'cid-fts', '蒼穹戰記 測試篇', 'Root/蒼穹戰記 測試篇', 1, ?, ?, 'scan-1')`,
		ts, ts); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, number_sort, created_at, updated_at, seen_scan_id)
VALUES('b_fts_gate', '0000000000002', 's_fts_gate', 'l_fts_gate', 'fid-fts', 'cid-fts', 'Vol 01.cbz', 1024, '', 'sha', 1, ?, ?, 'scan-1')`,
		ts, ts); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.DrainSearchFTSDirty(ctx); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	// Downgrade ONLY FTS version markers to v3 and clear FTS virtual tables.
	if _, err := seed.DB().ExecContext(ctx, `
UPDATE settings SET value='v3' WHERE key IN ('search_fts_series_version', 'search_fts_books_version');
INSERT INTO series_search_fts(series_search_fts) VALUES('delete-all');
INSERT INTO books_search_fts(books_search_fts) VALUES('delete-all');`); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("seed close: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Use a huge FTSStartDelay so ONLY UpgradeMaintenanceGate -> RunStartupUpgrade
	// can make FTS ready before the gate opens.
	a, err := New(ctx, Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		_ = a.Close()
	}()
	if _, err := a.Start(); err != nil {
		t.Fatalf("app.Start: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := a.UpgradeGate().WaitReady(waitCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Immediately upon gate opening, both FTS indexes MUST be ready and dirty queue == 0.
	sr, br := a.store.SearchIndexReady()
	if !sr || !br {
		t.Fatalf("SearchIndexReady when UpgradeMaintenanceGate opened = (%v, %v), want (true, true)", sr, br)
	}
	var dirty int
	if err := a.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirty); err != nil || dirty != 0 {
		t.Fatalf("search_fts_dirty when gate opened = %d (err=%v), want 0", dirty, err)
	}

	// Immediate HTTP search must succeed with 200 OK and match Simplified -> Traditional.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a.ListenAddr()+"/api/v1/series?search=%E8%8B%8D%E7%A9%B9%E6%88%98%E8%AE%B0", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("ftsadmin", "FtsAdminPass123!")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/series?search=...: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /api/v1/series status=%d body=%s, want 200", resp.StatusCode, string(body))
	}
	var page struct {
		TotalElements int64 `json:"totalElements"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 1 {
		t.Fatalf("HTTP FTS search totalElements = %d, want 1", page.TotalElements)
	}
}

// TestAppUpgradeGateDefersBangumiAndPipelineSchedulers verifies that while
// UpgradeMaintenanceGate is closed, neither bangumi.Service background loops
// (rankWorker/archiveScheduleLoop) nor pipeline.Manager's scheduler start;
// once MarkReady opens the gate both start cleanly, and canceling mid-upgrade
// shuts down cleanly without starting either loop.
func TestAppUpgradeGateDefersBangumiAndPipelineSchedulers(t *testing.T) {
	t.Run("gate_holds_and_releases_schedulers", func(t *testing.T) {
		dir := t.TempDir()
		store, err := database.Open(filepath.Join(dir, "gate-sched.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		bgmSvc, err := bangumi.NewServiceDeferred(store, filepath.Join(dir, "bangumi"), logger)
		if err != nil {
			t.Fatal(err)
		}
		defer bgmSvc.Close()
		pipeMgr := pipeline.NewDeferred(store, nil, bgmSvc, nil, logger)
		defer pipeMgr.Close()

		gate := upgrade.NewGate(logger)
		gate.BeginUpgrade()
		bgCtx, bgCancel := context.WithCancel(context.Background())
		a := &App{
			upgradeGate:  gate,
			bgGateCtx:    bgCtx,
			bgGateCancel: bgCancel,
			bangumi:      bgmSvc,
			pipelines:    pipeMgr,
		}
		a.runAfterUpgrade(bgmSvc.StartBackgroundLoops)
		a.runAfterUpgrade(pipeMgr.StartScheduler)

		// While gate is closed, neither background loop nor scheduler may start.
		time.Sleep(60 * time.Millisecond)
		if bgmSvc.BackgroundLoopsStarted() {
			t.Fatal("bangumi background loops started while UpgradeMaintenanceGate was still closed")
		}
		if pipeMgr.SchedulerStarted() {
			t.Fatal("pipeline scheduler started while UpgradeMaintenanceGate was still closed")
		}

		// Open gate -> both must start promptly.
		gate.MarkReady()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if bgmSvc.BackgroundLoopsStarted() && pipeMgr.SchedulerStarted() {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !bgmSvc.BackgroundLoopsStarted() || !pipeMgr.SchedulerStarted() {
			t.Fatalf("after gate.MarkReady: bangumi=%v pipeline=%v, want both true",
				bgmSvc.BackgroundLoopsStarted(), pipeMgr.SchedulerStarted())
		}
		bgCancel()
		a.bgGateWG.Wait()
	})

	t.Run("cancel_mid_gate_never_starts_and_exits_cleanly", func(t *testing.T) {
		dir := t.TempDir()
		store, err := database.Open(filepath.Join(dir, "gate-cancel.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		bgmSvc, err := bangumi.NewServiceDeferred(store, filepath.Join(dir, "bangumi"), logger)
		if err != nil {
			t.Fatal(err)
		}
		pipeMgr := pipeline.NewDeferred(store, nil, bgmSvc, nil, logger)

		gate := upgrade.NewGate(logger)
		gate.BeginUpgrade()
		bgCtx, bgCancel := context.WithCancel(context.Background())
		a := &App{
			upgradeGate:  gate,
			bgGateCtx:    bgCtx,
			bgGateCancel: bgCancel,
			bangumi:      bgmSvc,
			pipelines:    pipeMgr,
		}
		a.runAfterUpgrade(bgmSvc.StartBackgroundLoops)
		a.runAfterUpgrade(pipeMgr.StartScheduler)

		bgCancel()
		a.bgGateWG.Wait()
		pipeMgr.Close()
		if err := bgmSvc.Close(); err != nil {
			t.Fatalf("bgmSvc.Close: %v", err)
		}
		if bgmSvc.BackgroundLoopsStarted() || pipeMgr.SchedulerStarted() {
			t.Fatalf("canceled mid-upgrade must not start schedulers: bangumi=%v pipeline=%v",
				bgmSvc.BackgroundLoopsStarted(), pipeMgr.SchedulerStarted())
		}
	})

	t.Run("end_to_end_app_starts_schedulers_after_upgrade_and_shuts_down", func(t *testing.T) {
		dataDir := t.TempDir()
		seedPendingLegacyMainDB(t, dataDir, 50)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		a, err := New(context.Background(), Options{
			Host:    "127.0.0.1",
			Port:    0,
			DataDir: dataDir,
			Logger:  logger,
		})
		if err != nil {
			t.Fatalf("app.New: %v", err)
		}
		if _, err := a.Start(); err != nil {
			_ = a.Close()
			t.Fatalf("app.Start: %v", err)
		}
		waitCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.UpgradeGate().WaitReady(waitCtx); err != nil {
			_ = a.Close()
			t.Fatalf("WaitReady: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if a.bangumi.BackgroundLoopsStarted() && a.pipelines.SchedulerStarted() {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !a.bangumi.BackgroundLoopsStarted() || !a.pipelines.SchedulerStarted() {
			_ = a.Close()
			t.Fatalf("after app upgrade ready: bangumi=%v pipeline=%v, want both true",
				a.bangumi.BackgroundLoopsStarted(), a.pipelines.SchedulerStarted())
		}
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		if err := a.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

// TestAppBookVersionV2UpgradeHookEndToEnd verifies Path 3 (v4.7.1 -> v4.7.2)
// through real app.New wiring: UpgradeMaintenanceGate launches RunStartupUpgrade,
// aligns derived book versions + resurrects union zip_indexes, invokes the
// registered Kobo MigrateLegacyBookVersions hook outside any write tx, yields
// 0 PlanSync changes, persists book_version_v2_ready='1', and hits 0ms Ready()
// on subsequent restart (Path 4).
func TestAppBookVersionV2UpgradeHookEndToEnd(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "fake-komga-115.db")

	// Seed a v4.7.1-like database with an admin, a Kobo device, a synced book with
	// nanosecond baseline entitlement + cached .kepub.epub + page map, then truncate
	// books.file_modified_at to ms and remove book_version_v2_ready.
	seed, err := database.OpenWithOptions(dbPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.ClaimAdmin(ctx, "appkobo", "AppKoboPass123!"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	adminUser, err := seed.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	userCtx := database.WithUserScope(ctx, adminUser.Scope())
	if err := seed.UpsertLibrary(userCtx, database.Library{
		ID: "l_app_kobo", Name: "AppKoboLib", ProviderType: database.ProviderLocal,
		RootCID: `local:C:\AppKobo`, RootPath: dataDir, Enabled: true,
	}); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	const (
		nanoTS = "2024-05-01T12:34:56.789123456Z"
		msTS   = "2024-05-01T12:34:56.789Z"
		creTS  = "2025-05-01T00:00:00.000Z"
	)
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_ak','0123456789AK1','l_app_kobo','c_ak','App Kobo Work','app-kobo',1,?,?,'s1')`, creTS, creTS); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_ak','0123456789AK2','s_ak','l_app_kobo','local:C:\AppKobo\v1.cbz','c_ak','v1.cbz',4096,'','shaak',?,1,?,?,'s1')`, nanoTS, creTS, creTS); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	dev, err := seed.CreateKoboDevice(userCtx, "Sage", "app-kobo-hash", "tok")
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	col, err := seed.CreateCollection(userCtx, "AppKoboSync", false, []string{"s_ak"})
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	on := true
	if _, err := seed.UpdateCollection(userCtx, col.ID, nil, nil, nil, &on); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}

	seedKobo, err := kobo.NewService(ctx, dataDir, seed, nil)
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	planOld, err := seedKobo.PlanSync(userCtx, dev.ID)
	if err != nil || len(planOld.Changes) != 1 {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatalf("seed PlanSync = (%d, %v), want 1", len(planOld.Changes), err)
	}
	if err := seed.CommitKoboSync(userCtx, dev.ID, planOld.PreviousPoint, `{"app":1}`, 10, planOld.Changes, false); err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	oldKey := kobo.ComicCacheKey(planOld.Books[0], dev)
	oldCachePath, err := seedKobo.Cache.Write(ctx, oldKey, func(w io.Writer) error {
		_, err := io.WriteString(w, "app-kobo-kepub-bytes")
		return err
	})
	if err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	oldCacheFilename := filepath.Base(oldCachePath)
	if err := seed.SaveKoboComicPageMap(ctx, oldCacheFilename, "b_ak", []int{1, 2}); err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	seedKobo.Close()

	// Simulate v4.7.1: truncated books.file_modified_at, nanosecond zip_indexes, missing book_version_v2_ready.
	if _, err := seed.DB().ExecContext(ctx, `UPDATE books SET file_modified_at=? WHERE id='b_ak'`, msTS); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b_ak','local:C:\AppKobo\v1.cbz:zip:4096:shaak:2024-05-01T12:34:56.789123456Z',12,'[]',?,?)`, creTS, creTS); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `DELETE FROM settings WHERE key='book_version_v2_ready'`); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.DrainSearchFTSDirty(ctx); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	// Boot real App: app.New wires Kobo hook before NeedsStartupUpgrade and launches RunStartupUpgrade.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(ctx, Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := a.UpgradeGate().WaitReady(waitCtx); err != nil {
		_ = a.Close()
		t.Fatalf("WaitReady: %v", err)
	}

	planAfter, err := a.Kobo.PlanSync(userCtx, dev.ID)
	if err != nil {
		_ = a.Close()
		t.Fatalf("post-upgrade PlanSync: %v", err)
	}
	if len(planAfter.Changes) != 0 {
		_ = a.Close()
		t.Fatalf("expected 0 PlanSync changes after app upgrade hook, got %+v", planAfter.Changes)
	}
	newKey := kobo.ComicCacheKey(planAfter.Books[0], dev)
	if _, ok := a.Kobo.Cache.Get(oldKey); ok {
		_ = a.Close()
		t.Fatal("old Kobo cache key should have been renamed")
	}
	newCachePath, ok := a.Kobo.Cache.Get(newKey)
	if !ok {
		_ = a.Close()
		t.Fatal("new Kobo cache key missing after app upgrade hook")
	}
	newCacheFilename := filepath.Base(newCachePath)
	pageMaps, err := a.store.KoboComicPageMaps(ctx, []string{oldCacheFilename, newCacheFilename})
	if err != nil || len(pageMaps[oldCacheFilename]) != 0 || len(pageMaps[newCacheFilename]) != 2 {
		_ = a.Close()
		t.Fatalf("kobo_comic_page_maps after app upgrade = %+v (err=%v)", pageMaps, err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}

	// Subsequent restart hits Path 4 (0ms Ready() == true).
	a2, err := New(ctx, Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("app.New restart: %v", err)
	}
	defer a2.Close()
	if !a2.UpgradeGate().Ready() {
		t.Fatal("restart after book_version_v2_ready='1' must immediately report UpgradeGate().Ready() == true")
	}
}

// TestRealisticNanosecondAndWindowsPathBookLifecycleAcrossScanCacheAndUpgrade
// exercises the full anti-greenhouse lifecycle: real .cbz with nanosecond mtime
// (.184920311Z) + Windows drive-letter colon path -> real scan -> series/book
// thumbnail, zip_indexes, comicinfo/epub versions & Kobo .kepub.epub cache ->
// legacy pre-v4.7.2 unaligned nanosecond simulation -> UpgradeMaintenanceGate
// startup upgrade -> HTTP /api/v1/{series,books}/{id}/thumbnail (WITHOUT
// placeholder=1) & /pages return 200 OK with valid image bytes and 0 archive
// re-opens (proven by deleting the .cbz before booting the upgraded server).
func TestRealisticNanosecondAndWindowsPathBookLifecycleAcrossScanCacheAndUpgrade(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	libRoot := filepath.Join(root, "library")
	seriesDir := filepath.Join(libRoot, "AntiGreenhouseSeries")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a valid real .cbz archive with a 48x64 solid-color RGB PNG page
	// and apply a realistic non-zero sub-millisecond mtime (.184920311Z).
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 48, 64))
	for y := range 64 {
		for x := range 48 {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 110, B: 185, A: 255})
		}
	}
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pagePNG := pngBuf.Bytes()

	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	zf, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zf.Write(pagePNG); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(seriesDir, "Vol01.cbz")
	if err := os.WriteFile(cbzPath, cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = fixturetime.ApplyRealisticFileMtime(t, cbzPath, 0)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbPath := filepath.Join(dataDir, "fake-komga-115.db")
	seed, err := database.OpenWithOptions(dbPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.ClaimAdmin(ctx, "agadmin", "AntiGreenhousePass123!"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	apiKey, _, err := seed.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "ag-test-key")
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	adminUser, err := seed.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	userCtx := database.WithUserScope(ctx, adminUser.Scope())

	if err := seed.UpsertLibrary(userCtx, database.Library{
		ID: "lib-ag", Name: "AntiGreenhouse Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}

	// Scan the real local library.
	scanMgr := scanner.New(seed, oneonefive.New(seed, logger), logger)
	scanRun, err := scanMgr.StartLibrary(userCtx, "lib-ag", "manual")
	if err != nil {
		scanMgr.Close()
		_ = seed.Close()
		t.Fatalf("StartLibrary: %v", err)
	}
	scanDeadline := time.Now().Add(15 * time.Second)
	for {
		cur, rErr := scanMgr.Run(userCtx, scanRun.ID)
		if rErr != nil {
			scanMgr.Close()
			_ = seed.Close()
			t.Fatalf("scan Run: %v", rErr)
		}
		if cur.Status == "success" {
			break
		}
		if cur.Status == "failed" || cur.Status == "canceled" || time.Now().After(scanDeadline) {
			scanMgr.Close()
			_ = seed.Close()
			t.Fatalf("scan did not succeed: %+v", cur)
		}
		time.Sleep(10 * time.Millisecond)
	}
	scanMgr.Close()

	var scannedBookID string
	if err := seed.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id='lib-ag' LIMIT 1`).Scan(&scannedBookID); err != nil {
		_ = seed.Close()
		t.Fatalf("load scanned book id: %v", err)
	}
	scannedBook, err := seed.BookByID(userCtx, scannedBookID)
	if err != nil {
		_ = seed.Close()
		t.Fatalf("BookByID(scanned): %v", err)
	}

	// Populate ZIP index + series thumbnail + book thumbnail via real production services.
	cacheMgr, err := cache.New(seed, filepath.Join(dataDir, "cache"))
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	archSvc := archive.NewService(seed, oneonefive.New(seed, logger), cacheMgr, logger)
	pages, err := archSvc.ListPages(userCtx, scannedBook)
	if err != nil || len(pages) != 1 {
		archSvc.Close()
		_ = cacheMgr.Close()
		_ = seed.Close()
		t.Fatalf("ListPages = (%d, %v), want 1", len(pages), err)
	}
	page1, err := archSvc.ReadPage(userCtx, scannedBook, 1)
	if err != nil || len(page1.Data) == 0 {
		archSvc.Close()
		_ = cacheMgr.Close()
		_ = seed.Close()
		t.Fatalf("ReadPage(1) = (len=%d, %v)", len(page1.Data), err)
	}
	thumbSvc, err := thumbnail.NewWithDataDir(seed, filepath.Join(dataDir, "thumbnails", "series"), dataDir, logger)
	if err != nil {
		archSvc.Close()
		_ = cacheMgr.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := thumbSvc.Generate(userCtx, scannedBook, page1.Data); err != nil {
		thumbSvc.Close()
		archSvc.Close()
		_ = cacheMgr.Close()
		_ = seed.Close()
		t.Fatalf("Generate series thumbnail: %v", err)
	}
	if err := thumbSvc.GenerateBookThumbnail(userCtx, scannedBook, page1.Data); err != nil {
		thumbSvc.Close()
		archSvc.Close()
		_ = cacheMgr.Close()
		_ = seed.Close()
		t.Fatalf("GenerateBookThumbnail: %v", err)
	}
	thumbSvc.Close()
	archSvc.Close()
	_ = cacheMgr.Close()

	// Ensure exact legacy pre-v4.7.2 nanosecond mtime (.184920311Z) across books
	// and all 5 derived tables for scannedBook, plus a Windows drive-letter colon
	// path sentinel book (b_ag_win) with .703419827Z nanosecond mtime.
	nanoTS1 := fixturetime.NanosecondTimestamp(0)
	nanoTSWin := fixturetime.NanosecondTimestamp(1)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	if _, err := seed.DB().ExecContext(ctx, `UPDATE books SET file_modified_at=? WHERE id=?`, nanoTS1, scannedBook.ID); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	scannedBook, err = seed.BookByID(userCtx, scannedBook.ID)
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	legacyVer1 := archive.BookVersion(scannedBook)
	if !strings.HasSuffix(legacyVer1, nanoTS1) {
		_ = seed.Close()
		t.Fatalf("expected legacyVer1 %q to end with %q", legacyVer1, nanoTS1)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE series_thumbnails SET source_version=? WHERE series_id=?`, []any{legacyVer1, scannedBook.SeriesID}},
		{`UPDATE book_thumbnails SET source_version=? WHERE book_id=?`, []any{legacyVer1, scannedBook.ID}},
		{`UPDATE zip_indexes SET version=? WHERE book_id=?`, []any{legacyVer1, scannedBook.ID}},
		{`INSERT INTO book_metadata(book_id,title,cover_source,comicinfo_version,comicinfo_status,updated_at) VALUES(?,'Vol 01','book',?,'parsed',?) ON CONFLICT(book_id) DO UPDATE SET comicinfo_version=excluded.comicinfo_version`, []any{scannedBook.ID, legacyVer1, now}},
		{`UPDATE books SET epub_layout_version=? WHERE id=?`, []any{legacyVer1, scannedBook.ID}},
	} {
		if _, err := seed.DB().ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			_ = seed.Close()
			t.Fatalf("align legacy scanned derived state (%s): %v", stmt.sql, err)
		}
	}

	// Insert Windows drive-letter colon-path series + book with all 5 derived tables.
	const winFileID = `local:C:\MangaVault\AntiGreenhouse\Vol02.cbz`
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_ag_win','lib-ag','cid_ag_win','Windows Drive Series','Windows Drive Series',1,?,?,'s1')`, now, now); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_ag_win','s_ag_win','lib-ag',?,'cid_ag_win','Vol02.cbz',2048,'','winsha',?,1,?,?,'s1')`,
		winFileID, nanoTSWin, now, now); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	winBook, err := seed.BookByID(userCtx, "b_ag_win")
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	legacyVerWin := archive.BookVersion(winBook)
	if err := os.WriteFile(filepath.Join(dataDir, "thumbnails", "series", "ag_win_series.png"), pagePNG, 0o600); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-thumbnails", "ag_win_book.png"), pagePNG, 0o600); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at) VALUES('s_ag_win','b_ag_win',?,'ag_win_series.png','image/png',48,64,?,1,?,?)`, []any{legacyVerWin, len(pagePNG), now, now}},
		{`INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at) VALUES('b_ag_win',?,'ag_win_book.png','image/png',48,64,?,1,?,?)`, []any{legacyVerWin, len(pagePNG), now, now}},
		{`INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at) VALUES('b_ag_win',?,1,'[{"number":1,"name":"001.png","mediaType":"image/png"}]',1,?,?)`, []any{legacyVerWin, now, now}},
		{`INSERT INTO book_metadata(book_id,title,cover_source,comicinfo_version,comicinfo_status,updated_at) VALUES('b_ag_win','Win Vol 02','book',?,'parsed',?)`, []any{legacyVerWin, now}},
		{`UPDATE books SET epub_layout_version=? WHERE id='b_ag_win'`, []any{legacyVerWin}},
	} {
		if _, err := seed.DB().ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			_ = seed.Close()
			t.Fatalf("seed windows derived state (%s): %v", stmt.sql, err)
		}
	}

	// Populate Kobo synced collection + .kepub.epub cache + page map under legacy nanosecond key.
	dev, err := seed.CreateKoboDevice(userCtx, "Sage AG", "ag-kobo-hash", "ag...")
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	col, err := seed.CreateCollection(userCtx, "AG Sync", false, []string{scannedBook.SeriesID, "s_ag_win"})
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	on := true
	if _, err := seed.UpdateCollection(userCtx, col.ID, nil, nil, nil, &on); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	seedKobo, err := kobo.NewService(ctx, dataDir, seed, nil)
	if err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	planOld, err := seedKobo.PlanSync(userCtx, dev.ID)
	if err != nil || len(planOld.Changes) != 2 {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatalf("seed PlanSync = (%d, %v), want 2", len(planOld.Changes), err)
	}
	if err := seed.CommitKoboSync(userCtx, dev.ID, planOld.PreviousPoint, `{"ag":1}`, 10, planOld.Changes, false); err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	oldKoboKey := kobo.ComicCacheKey(scannedBook, dev)
	oldKoboPath, err := seedKobo.Cache.Write(ctx, oldKoboKey, func(w io.Writer) error {
		_, err := io.WriteString(w, "ag-kepub-bytes")
		return err
	})
	if err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.SaveKoboComicPageMap(ctx, filepath.Base(oldKoboPath), scannedBook.ID, []int{1}); err != nil {
		seedKobo.Close()
		_ = seed.Close()
		t.Fatal(err)
	}
	seedKobo.Close()

	// Reset short_id and upgrade flags to force full fused UpgradeMaintenanceGate run.
	for _, stmt := range []string{
		`UPDATE libraries SET short_id = ''`,
		`UPDATE series SET short_id = ''`,
		`UPDATE books SET short_id = ''`,
		`UPDATE collections SET short_id = ''`,
		`DELETE FROM settings WHERE key IN ('short_id_v1_ready', 'series_sort_keys_v2', 'book_version_v2_ready')`,
	} {
		if _, err := seed.DB().ExecContext(ctx, stmt); err != nil {
			_ = seed.Close()
			t.Fatalf("reset upgrade state (%s): %v", stmt, err)
		}
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	// Physically delete the .cbz from disk BEFORE booting the upgraded server so
	// any attempted archive re-open is physically impossible (re-open count == 0).
	if err := os.Remove(cbzPath); err != nil {
		t.Fatalf("remove archive before upgraded boot: %v", err)
	}

	a, err := New(ctx, Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &StartupStagger{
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
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = a.Shutdown(shutCtx)
		cancel()
		_ = a.Close()
		if exitErr := <-errCh; exitErr != nil {
			t.Logf("app exit: %v", exitErr)
		}
	}()

	waitCtx, cancelWait := context.WithTimeout(ctx, 20*time.Second)
	defer cancelWait()
	if err := a.UpgradeGate().WaitReady(waitCtx); err != nil {
		t.Fatalf("UpgradeGate.WaitReady: %v", err)
	}

	// Direct SQLite assertions BEFORE HTTP probes: verify millisecond normalization
	// (.184Z / .703Z) and strict equality across ALL 5 derived tables for both normal
	// and Windows drive-letter colon-path books, ensuring series_thumbnails was NOT
	// silently deleted and masked by book-thumbnail fallback.
	type derivedCheckSpec struct {
		label      string
		bookID     string
		seriesID   string
		wantMS     string
		wantFileID string
	}
	derivedSpecs := []derivedCheckSpec{
		{
			label:      "scanned_normal",
			bookID:     scannedBook.ID,
			seriesID:   scannedBook.SeriesID,
			wantMS:     "2026-01-02T10:00:00.184Z",
			wantFileID: scannedBook.FileID,
		},
		{
			label:      "windows_drive_colon",
			bookID:     "b_ag_win",
			seriesID:   "s_ag_win",
			wantMS:     "2026-01-02T10:00:01.703Z",
			wantFileID: winFileID,
		},
	}
	wantDerivedVersions := make(map[string]string, len(derivedSpecs))
	for _, spec := range derivedSpecs {
		var dbMtime, dbEPUBVer, dbFileID string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT COALESCE(file_modified_at, ''), epub_layout_version, file_id FROM books WHERE id = ?`,
			spec.bookID,
		).Scan(&dbMtime, &dbEPUBVer, &dbFileID); err != nil {
			t.Fatalf("%s: query books: %v", spec.label, err)
		}
		if dbFileID != spec.wantFileID {
			t.Fatalf("%s: books.file_id = %q, want %q", spec.label, dbFileID, spec.wantFileID)
		}
		if dbMtime != spec.wantMS {
			t.Fatalf("%s: books.file_modified_at = %q, want millisecond-normalized %q", spec.label, dbMtime, spec.wantMS)
		}
		upgradedBook, err := a.store.BookByID(userCtx, spec.bookID)
		if err != nil {
			t.Fatalf("%s: BookByID after upgrade: %v", spec.label, err)
		}
		wantVer := archive.BookVersion(upgradedBook)
		if !strings.HasSuffix(wantVer, spec.wantMS) {
			t.Fatalf("%s: post-upgrade BookVersion %q missing ms suffix %q", spec.label, wantVer, spec.wantMS)
		}
		wantDerivedVersions[spec.bookID] = wantVer

		if dbEPUBVer != wantVer {
			t.Fatalf("%s: books.epub_layout_version = %q, want %q", spec.label, dbEPUBVer, wantVer)
		}
		var stBookID, stVer string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT source_book_id, source_version FROM series_thumbnails WHERE series_id = ?`,
			spec.seriesID,
		).Scan(&stBookID, &stVer); err != nil {
			t.Fatalf("%s: series_thumbnails row missing after upgrade: %v", spec.label, err)
		}
		if stBookID != spec.bookID || stVer != wantVer {
			t.Fatalf("%s: series_thumbnails = (book=%q, ver=%q), want (%q, %q)", spec.label, stBookID, stVer, spec.bookID, wantVer)
		}
		var btVer string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT source_version FROM book_thumbnails WHERE book_id = ?`,
			spec.bookID,
		).Scan(&btVer); err != nil || btVer != wantVer {
			t.Fatalf("%s: book_thumbnails.source_version = %q (err=%v), want %q", spec.label, btVer, err, wantVer)
		}
		var zipVer string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id = ?`,
			spec.bookID,
		).Scan(&zipVer); err != nil || zipVer != wantVer {
			t.Fatalf("%s: zip_indexes.version = %q (err=%v), want %q", spec.label, zipVer, err, wantVer)
		}
		var ciVer string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT comicinfo_version FROM book_metadata WHERE book_id = ?`,
			spec.bookID,
		).Scan(&ciVer); err != nil || ciVer != wantVer {
			t.Fatalf("%s: book_metadata.comicinfo_version = %q (err=%v), want %q", spec.label, ciVer, err, wantVer)
		}
	}

	// Resolve upgraded canonical 13-char TSIDs.
	scannedSeriesPub, err := a.store.PublicSeriesID(ctx, scannedBook.SeriesID)
	if err != nil || !id.IsCanonicalTSID(scannedSeriesPub) {
		t.Fatalf("scanned series publicId = %q (err=%v), want canonical TSID", scannedSeriesPub, err)
	}
	scannedBookPub, err := a.store.PublicBookID(ctx, scannedBook.ID)
	if err != nil || !id.IsCanonicalTSID(scannedBookPub) {
		t.Fatalf("scanned book publicId = %q (err=%v), want canonical TSID", scannedBookPub, err)
	}
	winSeriesPub, err := a.store.PublicSeriesID(ctx, "s_ag_win")
	if err != nil || !id.IsCanonicalTSID(winSeriesPub) {
		t.Fatalf("win series publicId = %q (err=%v), want canonical TSID", winSeriesPub, err)
	}
	winBookPub, err := a.store.PublicBookID(ctx, "b_ag_win")
	if err != nil || !id.IsCanonicalTSID(winBookPub) {
		t.Fatalf("win book publicId = %q (err=%v), want canonical TSID", winBookPub, err)
	}

	origin := "http://" + a.ListenAddr()
	httpClient := &http.Client{Timeout: 5 * time.Second}

	// Assert HTTP GET /api/v1/{series,books}/{id}/thumbnail (WITHOUT placeholder=1)
	// returns 200 OK with valid decoded image bytes for both scanned & Windows books.
	for _, ep := range []string{
		"/api/v1/series/" + scannedSeriesPub + "/thumbnail",
		"/api/v1/books/" + scannedBookPub + "/thumbnail",
		"/api/v1/series/" + winSeriesPub + "/thumbnail",
		"/api/v1/books/" + winBookPub + "/thumbnail",
	} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+ep, nil)
		req.Header.Set("X-API-Key", apiKey)
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			t.Fatalf("GET %s: %v", ep, reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200 (body=%q)", ep, res.StatusCode, string(body))
		}
		cfg, _, decErr := image.DecodeConfig(bytes.NewReader(body))
		if decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			t.Fatalf("GET %s returned invalid image (%dx%d, err=%v)", ep, cfg.Width, cfg.Height, decErr)
		}
	}

	// Re-verify AFTER HTTP series thumbnail GETs that both series_thumbnails rows
	// are still intact (not silently deleted by mismatch + masked by book fallback).
	for _, spec := range derivedSpecs {
		var stVer string
		if err := a.store.DB().QueryRowContext(ctx,
			`SELECT source_version FROM series_thumbnails WHERE series_id = ?`,
			spec.seriesID,
		).Scan(&stVer); err != nil || stVer != wantDerivedVersions[spec.bookID] {
			t.Fatalf("%s: series_thumbnails row missing or drifted after HTTP probe: got=%q (err=%v), want=%q",
				spec.label, stVer, err, wantDerivedVersions[spec.bookID])
		}
	}

	// Assert GET /api/v1/books/{scannedBookPub}/pages succeeds with 0 archive re-opens
	// (the .cbz was deleted before boot, so only an aligned zip_indexes cache hit can return 200).
	{
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/v1/books/"+scannedBookPub+"/pages", nil)
		req.Header.Set("X-API-Key", apiKey)
		res, reqErr := httpClient.Do(req)
		if reqErr != nil {
			t.Fatalf("GET pages: %v", reqErr)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET pages = %d, want 200 (archive re-open occurred or zip_indexes misaligned! body=%s)", res.StatusCode, string(body))
		}
		var pageDTOs []map[string]any
		if err := json.Unmarshal(body, &pageDTOs); err != nil || len(pageDTOs) != 1 {
			t.Fatalf("pages DTOs = (%d, %v), want 1 (body=%s)", len(pageDTOs), err, string(body))
		}
	}

	// Assert Kobo PlanSync produces 0 changes and the .kepub.epub cache key migrated cleanly.
	planAfter, err := a.Kobo.PlanSync(userCtx, dev.ID)
	if err != nil {
		t.Fatalf("post-upgrade PlanSync: %v", err)
	}
	if len(planAfter.Changes) != 0 {
		t.Fatalf("expected 0 PlanSync changes after upgrade, got %+v", planAfter.Changes)
	}
	upgradedScannedBook, err := a.store.BookByID(userCtx, scannedBook.ID)
	if err != nil {
		t.Fatalf("upgraded BookByID: %v", err)
	}
	newKoboKey := kobo.ComicCacheKey(upgradedScannedBook, dev)
	if _, ok := a.Kobo.Cache.Get(newKoboKey); !ok {
		t.Fatalf("upgraded Kobo cache key %+v missing after upgrade", newKoboKey)
	}
}

// TestAppStartupUpgradeFailureRedCardAndDiagnostics injects a real SQLite
// failure during RunStartupUpgrade and verifies the full end-to-end red-card
// lifecycle:
//   - UpgradeGate().WaitReady returns upgrade.ErrUpgradeFailed (never hangs);
//   - UpgradeGate().Ready() remains false and Snapshot reports upgrading=false,
//     failed=true, errorCode="UPGRADE_FAILED";
//   - Deferred background schedulers never start on the failed DB;
//   - /health and /api/maintenance/status expose zero raw path/SQL details;
//   - Browser HTML shows the red failure card without <meta refresh>;
//   - POST /admin/api/diagnostics/export exports the sanitized upgrade failure.
func TestAppStartupUpgradeFailureRedCardAndDiagnostics(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "fake-komga-115.db")

	seed, err := database.OpenWithOptions(dbPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.ClaimAdmin(ctx, "failadmin", "FailAdminPass123!"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.UpsertLibrary(ctx, database.Library{
		ID: "l_fail", Name: "FailLib", ProviderType: database.ProviderLocal,
		RootCID: "local:/fail", RootPath: "/fail", Enabled: true,
	}); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	const ts = "2025-05-01T00:00:00.000Z"
	if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_fail','0123456789FS1','l_fail','c_fail','Fail Series','fail',1,?,?,'s1');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_fail','0123456789FB1','s_fail','l_fail','local:/fail/1.cbz','c_fail','1.cbz',4096,'','shf','2024-05-01T12:34:56.789Z',1,?,?,'s1');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b_fail','local:/fail/1.cbz:zip:4096:shf:2024-05-01T12:34:56.789123456Z',10,'[]',?,?);
DELETE FROM settings WHERE key='book_version_v2_ready';
CREATE TRIGGER trg_test_fail_book_ver_upgrade BEFORE UPDATE ON zip_indexes BEGIN
  SELECT RAISE(ABORT, 'synthetic fatal upgrade failure at /var/private/secret/fake-komga-115.db SQL: UPDATE zip_indexes');
END;
`, ts, ts, ts, ts, ts, ts); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.DrainSearchFTSDirty(ctx); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(ctx, Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
		Logger:  logger,
		StartupStagger: &StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		_ = a.Close()
	}()
	if _, err := a.Start(); err != nil {
		t.Fatalf("app.Start: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.UpgradeGate().WaitReady(waitCtx); !errors.Is(err, upgrade.ErrUpgradeFailed) {
		t.Fatalf("WaitReady = %v, want upgrade.ErrUpgradeFailed", err)
	}
	if a.UpgradeGate().Ready() {
		t.Fatal("UpgradeGate().Ready() must remain false after fatal upgrade failure")
	}
	snap := a.UpgradeGate().Snapshot()
	if snap.Upgrading || !snap.Failed || snap.ErrorCode != upgrade.ErrorCodeUpgradeFailed {
		t.Fatalf("unexpected failed gate snapshot: %+v", snap)
	}
	if snap.SubStage != "对齐归档索引版本 (3/5)" {
		t.Fatalf("expected failed subStage '对齐归档索引版本 (3/5)', got %q", snap.SubStage)
	}

	// Deferred schedulers must NOT start on a failed upgrade.
	time.Sleep(50 * time.Millisecond)
	if a.bangumi.BackgroundLoopsStarted() || a.pipelines.SchedulerStarted() {
		t.Fatalf("deferred schedulers started despite upgrade failure: bangumi=%v pipeline=%v",
			a.bangumi.BackgroundLoopsStarted(), a.pipelines.SchedulerStarted())
	}

	origin := "http://" + a.ListenAddr()
	// /health & /api/maintenance/status must report failed=true, errorCode=UPGRADE_FAILED, zero path/SQL leak.
	for _, ep := range []string{"/health", "/api/maintenance/status"} {
		resp, err := http.Get(origin + ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		rawBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		raw := string(rawBytes)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ep, resp.StatusCode, raw)
		}
		if strings.Contains(raw, "/var/private") || strings.Contains(raw, "UPDATE zip_indexes") {
			t.Fatalf("GET %s leaked internal failure detail: %s", ep, raw)
		}
		var payload map[string]any
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			t.Fatal(err)
		}
		if payload["upgrading"] != false || payload["failed"] != true || payload["errorCode"] != "UPGRADE_FAILED" {
			t.Fatalf("GET %s unexpected payload: %+v", ep, payload)
		}
	}

	// Browser HTML returns 503 red failure card with NO <meta http-equiv="refresh">.
	htmlReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/", nil)
	htmlReq.Header.Set("Accept", "text/html")
	htmlResp, err := http.DefaultClient.Do(htmlReq)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	htmlBytes, _ := io.ReadAll(htmlResp.Body)
	htmlResp.Body.Close()
	htmlBody := string(htmlBytes)
	if htmlResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET / status=%d, want 503", htmlResp.StatusCode)
	}
	if strings.Contains(strings.ToLower(htmlBody), `http-equiv="refresh"`) {
		t.Fatal("failed maintenance page must not include <meta http-equiv=\"refresh\">")
	}
	if !strings.Contains(htmlBody, `card is-failed`) || !strings.Contains(htmlBody, `UPGRADE_FAILED`) || !strings.Contains(htmlBody, `ma-auth-form`) {
		t.Fatalf("failed maintenance HTML missing red-card / diagnostics form elements")
	}

	// Admin POST /admin/api/diagnostics/export succeeds and contains sanitized failure details.
	postReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/admin/api/diagnostics/export",
		bytes.NewBufferString(`{"username":"failadmin","password":"FailAdminPass123!"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("POST /admin/api/diagnostics/export: %v", err)
	}
	diagBytes, _ := io.ReadAll(postResp.Body)
	postResp.Body.Close()
	diagBody := string(diagBytes)
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/api/diagnostics/export status=%d body=%s", postResp.StatusCode, diagBody)
	}
	for _, want := range []string{"## Startup Upgrade Gate", "failed=true", "errorCode=UPGRADE_FAILED", "upgrade_failed", "[redacted-path]"} {
		if !strings.Contains(diagBody, want) {
			t.Fatalf("exported diagnostics missing %q:\n%s", want, diagBody)
		}
	}
	if strings.Contains(diagBody, "/var/private/secret/fake-komga-115.db") {
		t.Fatalf("exported diagnostics leaked raw path:\n%s", diagBody)
	}
}

// TestUpgradeMaintenanceGate_SingleCore_HealthNotStarved verifies that under a
// single-core GOMAXPROCS(1) scheduler with an active CPU-intensive batched
// upgrade worker contending on UpgradeMaintenanceGate, concurrent /health and
// /api/maintenance/status HTTP probes are never starved (every response < 200ms,
// total test duration < 1s without external files or network).
func TestUpgradeMaintenanceGate_SingleCore_HealthNotStarved(t *testing.T) {
	testStart := time.Now()
	prevProcs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prevProcs)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gate := upgrade.NewGate(logger)
	gate.BeginUpgrade()
	gate.RegisterTask("main_db_upgrade", "升级主数据库索引与短 ID")

	srv := httpserver.New(nil, nil, nil, nil, nil, nil, nil, nil, httpserver.RuntimeInfo{}, logger).WithUpgradeGate(gate)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Simulated CPU-intensive batched upgrade loop with cooperative batch yields
	// and regular UpgradeMaintenanceGate mutex updates.
	const totalRows int64 = 100000
	stopWorker := make(chan struct{})
	workerStarted := make(chan struct{})
	var workerWG sync.WaitGroup
	var sink atomic.Uint64
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		var done int64
		var acc uint64 = 0x9e3779b97f4a7c15
		startedSent := false
		for {
			select {
			case <-stopWorker:
				sink.Store(acc)
				return
			default:
			}
			// Short CPU-bound batch (~0.2-1ms even under -race) followed by gate lock update + yield.
			for i := 0; i < 4000; i++ {
				acc ^= acc << 13
				acc ^= acc >> 7
				acc ^= acc << 17
				acc += uint64(i)
			}
			done = (done + 1000) % (totalRows - 1000)
			if done == 0 {
				done = 1000
			}
			gate.UpdateSubStageProgress("main_db_upgrade", "单核分批升级", done, totalRows, "running batched upgrade")
			if !startedSent {
				close(workerStarted)
				startedSent = true
			}
			runtime.Gosched()
		}
	}()

	<-workerStarted

	const probeCount = 20
	type probeResult struct {
		idx      int
		endpoint string
		status   int
		elapsed  time.Duration
		err      error
		body     string
	}
	results := make([]probeResult, probeCount)
	client := ts.Client()
	client.Timeout = 2 * time.Second

	var probeWG sync.WaitGroup
	probeWG.Add(probeCount)
	for i := 0; i < probeCount; i++ {
		ep := "/health"
		if i%2 == 1 {
			ep = "/api/maintenance/status"
		}
		go func(idx int, endpoint string) {
			defer probeWG.Done()
			reqStart := time.Now()
			resp, err := client.Get(ts.URL + endpoint)
			elapsed := time.Since(reqStart)
			if err != nil {
				results[idx] = probeResult{idx: idx, endpoint: endpoint, elapsed: elapsed, err: err}
				return
			}
			bodyBytes, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				results[idx] = probeResult{idx: idx, endpoint: endpoint, status: resp.StatusCode, elapsed: elapsed, err: readErr}
				return
			}
			results[idx] = probeResult{
				idx:      idx,
				endpoint: endpoint,
				status:   resp.StatusCode,
				elapsed:  elapsed,
				body:     string(bodyBytes),
			}
		}(i, ep)
	}
	probeWG.Wait()

	close(stopWorker)
	workerWG.Wait()

	var maxLatency time.Duration
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("probe #%d GET %s failed after %v: %v", r.idx, r.endpoint, r.elapsed, r.err)
		}
		if r.status != http.StatusOK {
			t.Fatalf("probe #%d GET %s status = %d, want 200 (body=%s)", r.idx, r.endpoint, r.status, r.body)
		}
		if r.elapsed >= 200*time.Millisecond {
			t.Fatalf("probe #%d GET %s starved on single core: latency=%v >= 200ms", r.idx, r.endpoint, r.elapsed)
		}
		if r.elapsed > maxLatency {
			maxLatency = r.elapsed
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(r.body), &payload); err != nil {
			t.Fatalf("probe #%d GET %s invalid JSON (%v): %s", r.idx, r.endpoint, err, r.body)
		}
		if payload["status"] != "ok" || payload["upgrading"] != true || payload["failed"] != false {
			t.Fatalf("probe #%d GET %s unexpected payload: %+v", r.idx, r.endpoint, payload)
		}
	}

	// Transition gate to Ready and verify /health flips cleanly within latency budget.
	gate.FinishTask("main_db_upgrade", nil)
	gate.MarkReady()
	postStart := time.Now()
	postResp, err := client.Get(ts.URL + "/health")
	postElapsed := time.Since(postStart)
	if err != nil {
		t.Fatalf("post-ready GET /health failed: %v", err)
	}
	var postPayload map[string]any
	if err := json.NewDecoder(postResp.Body).Decode(&postPayload); err != nil {
		_ = postResp.Body.Close()
		t.Fatalf("decode post-ready /health: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK || postPayload["status"] != "ok" || postPayload["upgrading"] != false {
		t.Fatalf("post-ready /health = (status=%d, payload=%+v), want 200 upgrading=false", postResp.StatusCode, postPayload)
	}
	if postElapsed >= 200*time.Millisecond {
		t.Fatalf("post-ready GET /health latency = %v >= 200ms", postElapsed)
	}

	totalElapsed := time.Since(testStart)
	t.Logf("single-core 20 concurrent probes completed: max_probe_latency=%v total=%v", maxLatency, totalElapsed)
	if totalElapsed >= time.Second {
		t.Fatalf("single-core test exceeded 1.0s budget: %v", totalElapsed)
	}
}
