package database

// INVARIANT(§2.5, §2.9)

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
	"golang.org/x/sync/singleflight"
	_ "modernc.org/sqlite"
)

var ErrLibraryInUnion = errors.New("library is enrolled in a union library; remove it from the union library first")

type storeFTSState struct {
	mu             sync.Mutex
	started        atomic.Bool
	seriesReady    atomic.Bool
	booksReady     atomic.Bool
	needHealSeries atomic.Bool
	needHealBooks  atomic.Bool
	stopCtx        context.Context
	stopCancel     context.CancelFunc
	wake           chan struct{}
	wg             sync.WaitGroup
}

type storeAuthCacheState struct {
	mu             sync.RWMutex
	cache          map[string]time.Time
	epoch          uint64
	flight         singleflight.Group
	issuedSessions map[string]basicIssuedSessionEntry
	issuedFlight   singleflight.Group
}

type storeUpgradeState struct {
	mu            sync.Mutex
	wg            sync.WaitGroup
	gate          *upgrade.Gate
	pending       atomic.Bool
	bookVerHookMu sync.RWMutex
	bookVerHook   func(context.Context, map[string]string) error
}

type storeDownloadStatsState struct {
	mu            sync.Mutex
	pending       map[string]pendingDownloadStat
	stop          chan struct{}
	closed        bool
	workerRunning bool
	wg            sync.WaitGroup
}

type Store struct {
	db                   *sql.DB
	path                 string
	logger               *slog.Logger
	slowQueryCfg         *slowQueryConfig
	unpagedBookThreshold int64
	performance          globalPerformanceCache
	archiveIndexCleanup  atomic.Uint64

	unionMu                        sync.Mutex
	coverCleanupMu                 sync.RWMutex
	coverCleanup, bookCoverCleanup func(context.Context, []string)
	pageFavoriteCleanup            func([]string)

	shelf         storeShelfState
	authCache     storeAuthCacheState
	fts           storeFTSState
	upgrade       storeUpgradeState
	downloadStats storeDownloadStatsState

	roAuthMu     sync.Mutex
	roAuthDB     *sql.DB
	roAuthClosed bool
}

const (
	defaultSQLiteCacheSizeKB                  = -16384
	defaultHeavySchemaMigrationThresholdBytes = 4 << 20 // 4 MiB
)

var (
	heavySchemaMigrationThresholdBytes atomic.Int64 // 0 uses defaultHeavySchemaMigrationThresholdBytes
	heavySchemaMigrationExecCount      atomic.Int64 // observability counter for tests
)

func effectiveHeavySchemaMigrationThresholdBytes() int64 {
	if v := heavySchemaMigrationThresholdBytes.Load(); v > 0 {
		return v
	}
	return defaultHeavySchemaMigrationThresholdBytes
}

// needsHeavySchemaMigration runs a lightweight (<1ms) read-only pre-check on an
// existing large database file (>= 4 MiB) to determine whether any schema/index/
// rollup migration in applyMigrations is still pending. Brand-new, small (<4 MiB),
// and already up-to-date hot-restart databases skip withHeavyTaskDB to avoid
// redundant double-open and STW debug.FreeOSMemory().
func needsHeavySchemaMigration(path string) bool {
	return needsHeavySchemaMigrationWithConfig(path, nil)
}

func needsHeavySchemaMigrationWithConfig(path string, cfg *slowQueryConfig) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < effectiveHeavySchemaMigrationThresholdBytes() {
		return false
	}
	roDB, err := openDatabaseSQLiteWithConfig(SQLiteFileURI(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"), cfg)
	if err != nil {
		return true
	}
	roDB.SetMaxOpenConns(1)
	roDB.SetMaxIdleConns(1)
	defer roDB.Close()

	markerVals := make(map[string]string, 6)
	rows, err := roDB.Query(`
SELECT key, value FROM settings WHERE key IN (?, ?, ?, ?, ?, ?)`,
		readingDirectionMigrationKey,
		clearBangumiBookTitlesMigrationKey,
		legacyMatchOriginMigrationKey,
		seriesBooksMetadataMigrationKey,
		seriesBookTagsFTSMigrationKey,
		clearStaleChainRemindersMigrationKey,
	)
	if err != nil {
		return true
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return true
		}
		markerVals[k] = v
	}
	if err := rows.Err(); err != nil {
		return true
	}
	_ = rows.Close()

	for _, reqKey := range []string{
		readingDirectionMigrationKey,
		legacyMatchOriginMigrationKey,
		seriesBooksMetadataMigrationKey,
		seriesBookTagsFTSMigrationKey,
		clearStaleChainRemindersMigrationKey,
	} {
		if _, ok := markerVals[reqKey]; !ok {
			return true
		}
	}
	if markerVals[clearBangumiBookTitlesMigrationKey] != "2" {
		return true
	}

	var rollupInit int
	if err := roDB.QueryRow(`SELECT initialized FROM global_stats_rollup WHERE id=1`).Scan(&rollupInit); err != nil || rollupInit != 1 {
		return true
	}

	requiredIndexes := []string{
		"idx_zip_indexes_summary",
		"idx_books_epub_state_nonempty",
		"idx_series_metadata_pub_nsfw_series",
		"idx_book_metadata_nsfw",
		"idx_book_metadata_custom_cover_path",
		"idx_books_series_eff_number",
		"idx_series_lib_sort_mod",
		"idx_kobo_dismissed_lookup",
	}
	idxArgs := make([]any, len(requiredIndexes))
	for i, name := range requiredIndexes {
		idxArgs[i] = name
	}
	var foundIdxCount int
	if err := roDB.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type='index' AND name IN `+Placeholders(len(requiredIndexes)),
		idxArgs...,
	).Scan(&foundIdxCount); err != nil || foundIdxCount != len(requiredIndexes) {
		return true
	}

	for _, colCheck := range []struct{ table, col string }{
		{"libraries", "short_id"},
		{"series", "sort_modified_at"},
		{"books", "epub_layout_version"},
		{"books", "sort_modified_at"},
	} {
		ok, err := columnExists(roDB, colCheck.table, colCheck.col)
		if err != nil || !ok {
			return true
		}
	}
	return false
}

var (
	databaseSQLiteDriverMu   sync.RWMutex
	databaseSQLiteDriverName = "sqlite"
)

func openDatabaseSQLite(dsn string) (*sql.DB, error) {
	return openDatabaseSQLiteWithConfig(dsn, nil)
}

func openDatabaseSQLiteWithConfig(dsn string, cfg *slowQueryConfig) (*sql.DB, error) {
	databaseSQLiteDriverMu.RLock()
	driverName := databaseSQLiteDriverName
	databaseSQLiteDriverMu.RUnlock()
	return openSQLiteDriverWithConfig(driverName, dsn, cfg)
}

// SetTestSQLiteDriver overrides the SQLite driver name used by database.Open
// connections (production default is "sqlite") and returns a restore callback.
func SetTestSQLiteDriver(name string) func() {
	if strings.TrimSpace(name) == "" {
		name = "sqlite"
	}
	databaseSQLiteDriverMu.Lock()
	prev := databaseSQLiteDriverName
	databaseSQLiteDriverName = name
	databaseSQLiteDriverMu.Unlock()
	return func() {
		databaseSQLiteDriverMu.Lock()
		databaseSQLiteDriverName = prev
		databaseSQLiteDriverMu.Unlock()
	}
}

// OpenOptions configures optional startup logging, background worker staggering,
// and deferred one-time major upgrade execution via UpgradeMaintenanceGate.
type OpenOptions struct {
	Logger             *slog.Logger
	FTSStartDelay      time.Duration
	DeferUpgradeToGate bool
	DeferFTSStart      bool
	UpgradeGate        *upgrade.Gate
	SlowQueryThreshold time.Duration // 0 uses defaultSlowQueryThreshold (500ms); < 0 disables
}

func Open(path string) (*Store, error) {
	return OpenWithOptions(path, OpenOptions{})
}

// OpenWithLogger opens the SQLite store while emitting structured startup stage logs.
func OpenWithLogger(path string, logger *slog.Logger) (*Store, error) {
	return OpenWithOptions(path, OpenOptions{Logger: logger})
}

// OpenWithOptions opens the SQLite store with optional startup logging and FTS stagger.
func OpenWithOptions(path string, opts OpenOptions) (*Store, error) {
	openStart := time.Now()
	logger := opts.Logger
	slowCfg := newSlowQueryConfig(opts.SlowQueryThreshold, logger)
	registerCJKSQLFunctions()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn := SQLiteFileURI(path, "_txlock=immediate&_pragma=busy_timeout(30000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16384)&_pragma=temp_store(MEMORY)")

	useHeavyMigration := needsHeavySchemaMigrationWithConfig(path, slowCfg)
	if useHeavyMigration {
		if logger != nil {
			logger.Info("database stage start", "stage", "schema_and_migrations")
		}
		stageStart := time.Now()
		heavySchemaMigrationExecCount.Add(1)
		// Existing large DB with pending schema migrations runs on an isolated ephemeral
		// single-connection *sql.DB (physically purged via PRAGMA shrink_memory + Close +
		// debug.FreeOSMemory) before opening the resident 8-connection Store.db pool.
		if err := withHeavyTaskDB(context.Background(), path, heavyTaskConnOptions{Logger: logger, SlowQueryCfg: slowCfg}, func(migDB *sql.DB) error {
			if _, err := migDB.Exec(schema); err != nil {
				return fmt.Errorf("apply schema: %w", err)
			}
			if err := applyMigrationsLogged(migDB, logger); err != nil {
				return fmt.Errorf("apply migrations: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if logger != nil {
			logger.Info("database stage complete", "stage", "schema_and_migrations", "duration_ms", time.Since(stageStart).Milliseconds())
		}
	}

	if logger != nil {
		logger.Info("database stage start", "stage", "open_sqlite")
	}
	stageStart := time.Now()
	db, err := openDatabaseSQLiteWithConfig(dsn, slowCfg)
	if err != nil {
		return nil, err
	}
	if logger != nil {
		logger.Info("database stage complete", "stage", "open_sqlite", "duration_ms", time.Since(stageStart).Milliseconds())
	}

	if !useHeavyMigration {
		if logger != nil {
			logger.Info("database stage start", "stage", "schema_and_migrations")
		}
		stageStart = time.Now()
		// New, small (<4 MiB), or already up-to-date databases run lightweight schema +
		// idempotent migration checks strictly at defaultSQLiteCacheSizeKB (-16384 KiB)
		// with zero cache_size elevation and zero STW FreeOSMemory().
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		if _, err := db.Exec(schema); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply schema: %w", err)
		}
		if err := applyMigrationsLogged(db, logger); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply migrations: %w", err)
		}
		if logger != nil {
			logger.Info("database stage complete", "stage", "schema_and_migrations", "duration_ms", time.Since(stageStart).Milliseconds())
		}
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)

	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	ftsCtx, ftsCancel := context.WithCancel(context.Background())
	absPath := path
	if resolved, aErr := filepath.Abs(path); aErr == nil {
		absPath = filepath.Clean(resolved)
	}
	s := &Store{
		db:           db,
		path:         absPath,
		logger:       logger,
		slowQueryCfg: slowCfg,
		authCache: storeAuthCacheState{
			cache: make(map[string]time.Time),
		},
		fts: storeFTSState{
			stopCtx:    ftsCtx,
			stopCancel: ftsCancel,
			wake:       make(chan struct{}, 1),
		},
		upgrade: storeUpgradeState{
			gate: opts.UpgradeGate,
		},
	}
	if err := s.ensureDefaults(context.Background()); err != nil {
		ftsCancel()
		db.Close()
		return nil, err
	}
	if err := s.markEmptySearchFTSVersionsReady(context.Background()); err != nil {
		ftsCancel()
		db.Close()
		return nil, fmt.Errorf("init empty FTS versions: %w", err)
	}
	needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, err := s.startupUpgradeNeeds(context.Background())
	if err != nil {
		ftsCancel()
		db.Close()
		return nil, fmt.Errorf("check startup upgrade: %w", err)
	}
	if !needSeriesFTS {
		s.fts.seriesReady.Store(true)
	}
	if !needBooksFTS {
		s.fts.booksReady.Store(true)
	}
	if needsFused || needsBookVerV2 || needSeriesFTS || needBooksFTS {
		s.upgrade.pending.Store(true)
		if !opts.DeferUpgradeToGate {
			if err := s.RunStartupUpgrade(context.Background(), opts.UpgradeGate); err != nil {
				ftsCancel()
				db.Close()
				return nil, fmt.Errorf("run startup upgrade: %w", err)
			}
		} else if opts.UpgradeGate != nil {
			opts.UpgradeGate.RegisterTask(startupUpgradeTaskName, startupUpgradeTaskLabel)
		}
	} else {
		if err := s.SeedTSIDFloor(context.Background()); err != nil {
			ftsCancel()
			db.Close()
			return nil, fmt.Errorf("seed TSID floor: %w", err)
		}
	}
	if !opts.DeferFTSStart {
		s.StartSearchFTSWorker(opts.FTSStartDelay)
	}
	if logger != nil {
		logger.Info(
			"database ready",
			"duration_ms", time.Since(openStart).Milliseconds(),
			"fts_delay_ms", opts.FTSStartDelay.Milliseconds(),
			"heavy_cache_budget_mib", (-ComputeHeavySQLiteCacheKB())/1024,
			"max_map_count", systemMaxMapCount(),
		)
	}
	return s, nil
}

// StartSearchFTSWorker launches the background FTS5 backfill/sync worker once,
// gating startup behind UpgradeMaintenanceGate (when configured) and delay.
func (s *Store) StartSearchFTSWorker(delay time.Duration) {
	if s == nil || !s.fts.started.CompareAndSwap(false, true) {
		return
	}
	if delay <= 0 && (s.upgrade.gate == nil || s.upgrade.gate.Ready()) {
		s.startSearchFTSWorker()
		return
	}
	s.fts.wg.Add(1)
	go func() {
		defer s.fts.wg.Done()
		if s.upgrade.gate != nil {
			if err := s.upgrade.gate.WaitReady(s.fts.stopCtx); err != nil {
				return
			}
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-s.fts.stopCtx.Done():
				return
			case <-timer.C:
			}
		}
		if s.fts.stopCtx.Err() != nil {
			return
		}
		s.startSearchFTSWorker()
	}()
}

func (s *Store) isStartupUpgradePending() bool {
	return s != nil && s.upgrade.pending.Load()
}

func (s *Store) activeUpgradeGate() *upgrade.Gate {
	if s == nil {
		return nil
	}
	return s.upgrade.gate
}

func (s *Store) ftsLifecycleContext() context.Context {
	if s == nil {
		return nil
	}
	return s.fts.stopCtx
}

func (s *Store) setSeriesFTSReady(ready bool) {
	if s != nil {
		s.fts.seriesReady.Store(ready)
	}
}

func (s *Store) setBooksFTSReady(ready bool) {
	if s != nil {
		s.fts.booksReady.Store(ready)
	}
}

// ReadOnlyAuthDB returns a dedicated read-only SQLite connection pool
// (mode=ro, query_only=1, busy_timeout=1500) isolated from Store.db so
// maintenance/failure-state administrator authentication and diagnostics export
// never block on an active BEGIN IMMEDIATE upgrade write transaction in WAL
// mode. In-memory test databases safely fall back to s.db.
func (s *Store) ReadOnlyAuthDB() (*sql.DB, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("database store is not open")
	}
	if isInMemorySQLitePath(s.path) {
		return s.db, nil
	}
	s.roAuthMu.Lock()
	defer s.roAuthMu.Unlock()
	if s.roAuthClosed {
		return nil, errors.New("database store is closed")
	}
	if s.roAuthDB != nil {
		return s.roAuthDB, nil
	}
	dsn := SQLiteFileURI(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1500)")
	roDB, err := openDatabaseSQLiteWithConfig(dsn, s.slowQueryCfg)
	if err != nil {
		return nil, fmt.Errorf("open read-only auth sqlite: %w", err)
	}
	roDB.SetMaxOpenConns(2)
	roDB.SetMaxIdleConns(1)
	s.roAuthDB = roDB
	return roDB, nil
}

func (s *Store) Close() error {
	s.stopDownloadStatsWorker()
	if s.fts.stopCancel != nil {
		s.fts.stopCancel()
	}
	s.upgrade.wg.Wait()
	s.fts.wg.Wait()
	var roErr error
	s.roAuthMu.Lock()
	s.roAuthClosed = true
	if s.roAuthDB != nil {
		roErr = s.roAuthDB.Close()
		s.roAuthDB = nil
	}
	s.roAuthMu.Unlock()
	return errors.Join(roErr, s.db.Close())
}
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) log() *slog.Logger {
	if s != nil && s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// optimizeQueryPlanner runs outside transactions on the server's background
// maintenance loop. The 0x10012 mask checks all tables across pooled
// connections while capping ANALYZE work with the 0x10 row limit.
func (s *Store) optimizeQueryPlanner(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	var timeout int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		return err
	}
	defer func() {
		restoreCtx, restoreCancel := context.WithTimeout(context.Background(), time.Second)
		defer restoreCancel()
		if _, err := conn.ExecContext(restoreCtx, "PRAGMA busy_timeout="+strconv.Itoa(timeout)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=250"); err != nil {
		return err
	}
	return RetryOnBusy(ctx, 3, func() error {
		_, err := conn.ExecContext(ctx, "PRAGMA optimize=0x10012")
		return err
	})
}

// Path returns the resolved file path of the main SQLite database.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// DatabaseSizeBytes returns the combined byte size of the main SQLite database and its WAL/SHM sidecars.
func (s *Store) DatabaseSizeBytes() int64 {
	if s == nil || s.path == "" {
		return 0
	}
	var total int64
	for _, p := range []string{s.path, s.path + "-wal", s.path + "-shm"} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			total += info.Size()
		}
	}
	return total
}

// BackupTo writes a consistent standalone SQLite snapshot to destPath using VACUUM INTO
// via a staging temporary file and atomic rename.
func (s *Store) BackupTo(ctx context.Context, destPath string) error {
	if s == nil || s.db == nil {
		return errors.New("database store is not open")
	}
	destPath = filepath.Clean(strings.TrimSpace(destPath))
	if destPath == "" || destPath == "." {
		return errors.New("backup destination path is required")
	}
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	tmpPath := destPath + ".tmp"
	_ = os.Remove(tmpPath)
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", filepath.ToSlash(tmpPath)); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sqlite vacuum backup: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod backup file: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalize backup file: %w", err)
	}
	return nil
}

func (s *Store) ensureDefaults(ctx context.Context) error {
	defaults := map[string]string{
		"api_rate_per_second":                   "1",
		"api_rate_burst":                        "1",
		"range_block_size":                      "1048576",
		"rar_index_block_size":                  "65536",
		"rar_max_dictionary_size":               "104857600",
		"range_cache_max_bytes":                 "10737418240",
		"page_cache_max_bytes":                  "5368709120",
		"page_prefetch_count":                   "2",
		"volume_index_prefetch_enabled":         "false",
		"volume_index_prefetch_remaining_pages": "10",
		"max_page_size":                         "104857600",
		"downurl_ttl_seconds":                   "1200",
		"show_nsfw":                             "false",
	}
	now := nowText()
	for key, value := range defaults {
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO settings(key,value,updated_at) VALUES(?,?,?)`,
			key, value, now,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	return value, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	now := nowText()
	if key == DefaultCoverPolicyKey {
		normalized := NormalizeDefaultCoverPolicy(value)
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			var rawPrev string
			if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&rawPrev); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			prevEffective := NormalizeDefaultCoverPolicy(rawPrev)
			if err := upsertSetting(ctx, tx, key, normalized, now); err != nil {
				return err
			}
			if normalized != prevEffective {
				if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if key != "show_nsfw" {
		return upsertSetting(ctx, s.db, key, value, now)
	}
	show, err := strconv.ParseBool(strings.TrimSpace(value))
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return setUserShowNSFWTx(ctx, tx, PrimaryAdminUserID, show, now)
	})
}

func upsertSetting(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, key, value, now string) error {
	_, err := db.ExecContext(ctx, `
INSERT INTO settings(key,value,updated_at) VALUES(?,?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		key, value, now)
	return err
}

func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT key,value FROM settings
WHERE key NOT IN ('cors_allowed_origins','bangumi_proxy_url','bangumi_tracker_token')
  AND lower(key) NOT LIKE '%\_token' ESCAPE '\'
  AND lower(key) NOT LIKE '%\_secret' ESCAPE '\'
  AND lower(key) NOT LIKE '%\_password' ESCAPE '\'
ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

func (s *Store) BoolSetting(ctx context.Context, key string, fallback bool) bool {
	value, err := s.GetSetting(ctx, key)
	if err != nil {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func (s *Store) Int64Setting(ctx context.Context, key string, fallback int64) int64 {
	value, err := s.GetSetting(ctx, key)
	if err != nil {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func (s *Store) Float64Setting(ctx context.Context, key string, fallback float64) float64 {
	value, err := s.GetSetting(ctx, key)
	if err != nil {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func (s *Store) Account(ctx context.Context) (Account, error) {
	var a Account
	err := s.db.QueryRowContext(ctx, `
SELECT access_token,refresh_token,updated_at FROM provider_accounts WHERE provider='115'`,
	).Scan(&a.AccessToken, &a.RefreshToken, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, nil
	}
	return a, err
}

func (s *Store) SaveAccount(ctx context.Context, accessToken, refreshToken string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO provider_accounts(provider,access_token,refresh_token,updated_at)
VALUES('115',?,?,?)
ON CONFLICT(provider) DO UPDATE SET
 access_token=excluded.access_token,
 refresh_token=excluded.refresh_token,
 updated_at=excluded.updated_at`,
		accessToken, refreshToken, nowText())
	return err
}

// LibrariesBasic lists libraries without running per-library Series/Book/Bytes aggregate subqueries.
// When enabledOnly is true, returns only libraries visible to Bookshelf/Komga clients
// (enabled=1 AND not enrolled as a physical sub-library inside a union library).
func (s *Store) LibrariesBasic(ctx context.Context, enabledOnly bool) ([]Library, error) {
	return s.librariesBasic(ctx, enabledOnly, true)
}

// AuthorizedVisibleLibrariesBasic returns enabled top-level libraries allowed by the account's permissions.
func (s *Store) AuthorizedVisibleLibrariesBasic(ctx context.Context) ([]Library, error) {
	return s.librariesBasic(ctx, true, false)
}

func (s *Store) librariesBasic(ctx context.Context, enabledOnly, applyPersonalHidden bool) ([]Library, error) {
	query := `
SELECT l.id,l.short_id,l.name,l.provider_type,l.root_cid,l.webdav_account_id,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 l.gdrive_account_id,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 l.remote_account_id,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 l.remote_target_id,l.remote_sync_cursor,
 l.root_path,
 l.crypt_enabled,l.crypt_password<>'',l.crypt_password2<>'',l.crypt_filename_encryption,l.crypt_directory_name_encryption,l.crypt_filename_encoding,l.crypt_encrypted_suffix,
 l.enabled,l.watch_enabled,l.one_shot,l.oneshots_directory,l.cover_policy,coalesce(ul.union_library_id,''),coalesce(up.name,''),coalesce(ul.priority,0),
 l.created_at,l.updated_at,
 l.last_scan_started_at,l.last_scan_completed_at,l.last_scan_status,l.last_scan_error,
 ` + metadataChainNeedsRematchSQL + `
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN libraries up ON up.id=ul.union_library_id
LEFT JOIN library_metadata_chain_state mcs ON mcs.library_id=l.id`
	if enabledOnly {
		query += ` WHERE l.enabled=1 AND ul.union_library_id IS NULL`
	}
	query += ` ORDER BY l.enabled DESC, CASE WHEN ul.union_library_id IS NULL THEN 0 ELSE 1 END, l.name COLLATE NOCASE, l.id`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scope, hasScope := UserScopeFromContext(ctx)
	include := scope.AllowsLibraryWithProvider
	if applyPersonalHidden {
		include = scope.DisplaysLibraryWithProvider
	}
	out := make([]Library, 0)
	for rows.Next() {
		var item Library
		if err := rows.Scan(
			&item.ID, &item.ShortID, &item.Name, &item.ProviderType, &item.RootCID,
			&item.WebDAVAccountID, &item.WebDAVAccountName, &item.GDriveAccountID, &item.GDriveAccountName,
			&item.RemoteAccountID, &item.RemoteAccountName, &item.RemoteTargetID, &item.RemoteSyncCursor, &item.RootPath,
			&item.CryptEnabled, &item.HasCryptPassword, &item.HasCryptPassword2, &item.CryptFilenameEncryption, &item.CryptDirectoryNameEncryption, &item.CryptFilenameEncoding, &item.CryptEncryptedSuffix,
			&item.Enabled, &item.WatchEnabled, &item.OneShot, &item.OneshotsDirectory, &item.CoverPolicy, &item.UnionParentID, &item.UnionParentName, &item.UnionPriority,
			&item.CreatedAt, &item.UpdatedAt,
			&item.LastScanStartedAt, &item.LastScanCompletedAt, &item.LastScanStatus, &item.LastScanError, &item.MetadataChainNeedsRematch,
		); err != nil {
			return nil, err
		}
		item.ProviderType = normalizeScannedProvider(item.ProviderType)
		if enabledOnly && hasScope && !include(item.ID, item.ProviderType) {
			continue
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.populateUnionLayers(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) Libraries(ctx context.Context, enabledOnly bool) ([]Library, error) {
	query := `
SELECT l.id,l.short_id,l.name,l.provider_type,l.root_cid,l.webdav_account_id,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 l.gdrive_account_id,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 l.remote_account_id,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 l.remote_target_id,l.remote_sync_cursor,
 l.root_path,
 l.crypt_enabled,l.crypt_password<>'',l.crypt_password2<>'',l.crypt_filename_encryption,l.crypt_directory_name_encryption,l.crypt_filename_encoding,l.crypt_encrypted_suffix,
 l.enabled,l.watch_enabled,l.one_shot,l.oneshots_directory,l.cover_policy,coalesce(ul.union_library_id,''),coalesce(up.name,''),coalesce(ul.priority,0),
 l.created_at,l.updated_at,
 l.last_scan_started_at,l.last_scan_completed_at,l.last_scan_status,l.last_scan_error,
 ` + metadataChainNeedsRematchSQL + `
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN libraries up ON up.id=ul.union_library_id
LEFT JOIN library_metadata_chain_state mcs ON mcs.library_id=l.id`
	if enabledOnly {
		query += ` WHERE l.enabled=1 AND ul.union_library_id IS NULL`
	}
	query += ` ORDER BY l.enabled DESC, CASE WHEN ul.union_library_id IS NULL THEN 0 ELSE 1 END, l.name COLLATE NOCASE, l.id`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scope, hasScope := UserScopeFromContext(ctx)
	out := make([]Library, 0)
	for rows.Next() {
		var item Library
		if err := rows.Scan(
			&item.ID, &item.ShortID, &item.Name, &item.ProviderType, &item.RootCID,
			&item.WebDAVAccountID, &item.WebDAVAccountName, &item.GDriveAccountID, &item.GDriveAccountName,
			&item.RemoteAccountID, &item.RemoteAccountName, &item.RemoteTargetID, &item.RemoteSyncCursor, &item.RootPath,
			&item.CryptEnabled, &item.HasCryptPassword, &item.HasCryptPassword2, &item.CryptFilenameEncryption, &item.CryptDirectoryNameEncryption, &item.CryptFilenameEncoding, &item.CryptEncryptedSuffix,
			&item.Enabled, &item.WatchEnabled, &item.OneShot, &item.OneshotsDirectory, &item.CoverPolicy, &item.UnionParentID, &item.UnionParentName, &item.UnionPriority,
			&item.CreatedAt, &item.UpdatedAt,
			&item.LastScanStartedAt, &item.LastScanCompletedAt, &item.LastScanStatus, &item.LastScanError, &item.MetadataChainNeedsRematch,
		); err != nil {
			return nil, err
		}
		item.ProviderType = normalizeScannedProvider(item.ProviderType)
		if enabledOnly && hasScope && !scope.DisplaysLibraryWithProvider(item.ID, item.ProviderType) {
			continue
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	// Counts are independent of preferences. Apply them only to libraries
	// that passed the visibility filter above.
	counts, err := shelfCachedByKey(ctx, s, "library-counts", false, s.queryLibraryCounts)
	if err != nil {
		return nil, err
	}
	for i := range out {
		count := counts[out[i].ID]
		out[i].SeriesCount, out[i].BookCount, out[i].ComicBytes = count.series, count.books, count.bytes
	}
	if err := s.populateUnionLayers(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

type libraryCounts struct {
	series, books, bytes int64
}

func (s *Store) queryLibraryCounts(ctx context.Context) (map[string]libraryCounts, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT library_id, count(*), 0, 0 FROM series GROUP BY library_id
UNION ALL
SELECT library_id, 0, count(*), coalesce(sum(size),0) FROM books GROUP BY library_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]libraryCounts)
	for rows.Next() {
		var id string
		var row libraryCounts
		if err := rows.Scan(&id, &row.series, &row.books, &row.bytes); err != nil {
			return nil, err
		}
		count := counts[id]
		counts[id] = libraryCounts{count.series + row.series, count.books + row.books, count.bytes + row.bytes}
	}
	return counts, rows.Err()
}

func (s *Store) populateUnionLayers(ctx context.Context, libs []Library) error {
	return populateUnionLayers(ctx, s.db, libs)
}

type catalogQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func populateUnionLayers(ctx context.Context, q catalogQuerier, libs []Library) error {
	unionIdx := make(map[string]int)
	var unionIDs []string
	for i := range libs {
		if libs[i].EffectiveProvider() == ProviderUnion {
			unionIdx[libs[i].ID] = i
			unionIDs = append(unionIDs, libs[i].ID)
			libs[i].UnionLayers = []UnionLayer{}
		}
	}
	if len(unionIDs) == 0 {
		return nil
	}
	args := make([]any, len(unionIDs))
	for i, id := range unionIDs {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `
SELECT ul.union_library_id,ul.member_library_id,ml.short_id,ml.name,ml.provider_type,
 CASE WHEN ml.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=ml.webdav_account_id),'') ELSE '' END,
 CASE WHEN ml.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=ml.gdrive_account_id),'') ELSE '' END,
 CASE WHEN ml.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=ml.remote_account_id),'') ELSE '' END,
 ul.priority
FROM union_layers ul
JOIN libraries ml ON ml.id=ul.member_library_id
WHERE ul.union_library_id IN `+Placeholders(len(args))+`
ORDER BY ul.union_library_id,ul.priority ASC,ul.member_library_id ASC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	scope, hasScope := UserScopeFromContext(ctx)
	for rows.Next() {
		var layer UnionLayer
		if err := rows.Scan(
			&layer.UnionLibraryID, &layer.MemberLibraryID, &layer.MemberLibraryShortID, &layer.MemberLibraryName,
			&layer.ProviderType, &layer.WebDAVAccountName, &layer.GDriveAccountName, &layer.RemoteAccountName, &layer.Priority,
		); err != nil {
			return err
		}
		layer.ProviderType = normalizeScannedProvider(layer.ProviderType)
		if hasScope && !scope.IsAdmin && !scope.AllowsLibrary(layer.MemberLibraryID) {
			continue
		}
		if idx, ok := unionIdx[layer.UnionLibraryID]; ok {
			layer.UnionLibraryShortID = libs[idx].ShortID
			libs[idx].UnionLayers = append(libs[idx].UnionLayers, layer)
		}
	}
	return rows.Err()
}

// enabledLibraryIDs returns all library IDs visible to Bookshelf/Komga clients
// (enabled top-level libraries that the current UserScope displays).
func (s *Store) enabledLibraryIDs(ctx context.Context) ([]string, error) {
	return s.catalogLibraryIDs(ctx, nil)
}

// catalogLibraryIDs applies personal display preferences to unscoped browsing.
// Explicit library filters select from the authorized top-level libraries.
func (s *Store) catalogLibraryIDs(ctx context.Context, requested []string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT l.id, l.provider_type FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
WHERE l.enabled=1 AND ul.union_library_id IS NULL
ORDER BY l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scope, hasScope := UserScopeFromContext(ctx)
	include := scope.DisplaysLibraryWithProvider
	if len(requested) > 0 {
		include = scope.AllowsLibraryWithProvider
	}
	out := make([]string, 0, 8)
	for rows.Next() {
		var id, providerType string
		if err := rows.Scan(&id, &providerType); err != nil {
			return nil, err
		}
		if hasScope && !include(id, providerType) {
			continue
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) Library(ctx context.Context, id string) (Library, error) {
	item, err := s.libraryDirect(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "libraries", "idx_libraries_short_id", id); rErr == nil && resolved != id {
			return s.libraryDirect(ctx, resolved)
		}
	}
	return item, err
}

func (s *Store) libraryDirect(ctx context.Context, id string) (Library, error) {
	var item Library
	err := s.db.QueryRowContext(ctx, `
SELECT l.id,l.short_id,l.name,l.provider_type,l.root_cid,l.webdav_account_id,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 l.gdrive_account_id,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 l.remote_account_id,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 l.remote_target_id,l.remote_sync_cursor,
 l.root_path,
 l.crypt_enabled,l.crypt_password<>'',l.crypt_password2<>'',l.crypt_filename_encryption,l.crypt_directory_name_encryption,l.crypt_filename_encoding,l.crypt_encrypted_suffix,
 l.enabled,l.watch_enabled,l.one_shot,l.oneshots_directory,l.cover_policy,coalesce(ul.union_library_id,''),coalesce(up.name,''),coalesce(ul.priority,0),
 l.created_at,l.updated_at,
 l.last_scan_started_at,l.last_scan_completed_at,l.last_scan_status,l.last_scan_error,
 `+metadataChainNeedsRematchSQL+`,
 (SELECT count(*) FROM series s WHERE s.library_id=l.id),
 (SELECT count(*) FROM books b WHERE b.library_id=l.id),
 (SELECT coalesce(sum(b.size),0) FROM books b WHERE b.library_id=l.id)
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN libraries up ON up.id=ul.union_library_id
LEFT JOIN library_metadata_chain_state mcs ON mcs.library_id=l.id
WHERE l.id=?`, id).Scan(
		&item.ID, &item.ShortID, &item.Name, &item.ProviderType, &item.RootCID,
		&item.WebDAVAccountID, &item.WebDAVAccountName, &item.GDriveAccountID, &item.GDriveAccountName,
		&item.RemoteAccountID, &item.RemoteAccountName, &item.RemoteTargetID, &item.RemoteSyncCursor, &item.RootPath,
		&item.CryptEnabled, &item.HasCryptPassword, &item.HasCryptPassword2, &item.CryptFilenameEncryption, &item.CryptDirectoryNameEncryption, &item.CryptFilenameEncoding, &item.CryptEncryptedSuffix,
		&item.Enabled, &item.WatchEnabled, &item.OneShot, &item.OneshotsDirectory, &item.CoverPolicy, &item.UnionParentID, &item.UnionParentName, &item.UnionPriority,
		&item.CreatedAt, &item.UpdatedAt,
		&item.LastScanStartedAt, &item.LastScanCompletedAt, &item.LastScanStatus, &item.LastScanError, &item.MetadataChainNeedsRematch,
		&item.SeriesCount, &item.BookCount, &item.ComicBytes,
	)
	if err != nil {
		return Library{}, err
	}
	item.ProviderType = normalizeScannedProvider(item.ProviderType)
	if item.ProviderType == ProviderUnion {
		list := []Library{item}
		if err := s.populateUnionLayers(ctx, list); err != nil {
			return Library{}, err
		}
		item = list[0]
	}
	return item, nil
}

// LibraryBasic fetches a single library without running Series/Book aggregate subqueries.
func (s *Store) LibraryBasic(ctx context.Context, id string) (Library, error) {
	return s.libraryBasic(ctx, s.db, id)
}

// LibrarySSEAccessInfo fetches the minimal library visibility fields required for
// live SSE delivery and Last-Event-ID replay authorization in a single indexed
// LEFT JOIN union_layers query.
func (s *Store) LibrarySSEAccessInfo(ctx context.Context, libraryID string) (enabled bool, providerType string, isUnionMember bool, found bool, err error) {
	if s == nil || s.db == nil {
		return false, "", false, false, sql.ErrConnDone
	}
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return false, "", false, false, nil
	}
	queryOne := func(id string) (bool, string, bool, bool, error) {
		var enabledInt, memberInt int
		var provider string
		qErr := s.db.QueryRowContext(ctx, `
SELECT l.enabled, l.provider_type, CASE WHEN ul.union_library_id IS NOT NULL THEN 1 ELSE 0 END
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id = l.id
WHERE l.id = ?`, id).Scan(&enabledInt, &provider, &memberInt)
		if errors.Is(qErr, sql.ErrNoRows) {
			return false, "", false, false, nil
		}
		if qErr != nil {
			return false, "", false, false, qErr
		}
		return enabledInt != 0, normalizeScannedProvider(provider), memberInt != 0, true, nil
	}
	enabled, providerType, isUnionMember, found, err = queryOne(libraryID)
	if err != nil || found {
		return enabled, providerType, isUnionMember, found, err
	}
	resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "libraries", "idx_libraries_short_id", libraryID)
	if errors.Is(rErr, sql.ErrNoRows) {
		return false, "", false, false, nil
	}
	if rErr != nil {
		return false, "", false, false, rErr
	}
	if resolved == libraryID {
		return false, "", false, false, nil
	}
	return queryOne(resolved)
}

func (s *Store) libraryBasic(ctx context.Context, q catalogQuerier, id string) (Library, error) {
	item, err := s.libraryBasicDirect(ctx, q, id)
	if errors.Is(err, sql.ErrNoRows) {
		if resolved, rErr := s.resolveShortIDOnly(ctx, q, "libraries", "idx_libraries_short_id", id); rErr == nil && resolved != id {
			return s.libraryBasicDirect(ctx, q, resolved)
		}
	}
	return item, err
}

func (s *Store) libraryBasicDirect(ctx context.Context, q catalogQuerier, id string) (Library, error) {
	var item Library
	err := q.QueryRowContext(ctx, `
SELECT l.id,l.short_id,l.name,l.provider_type,l.root_cid,l.webdav_account_id,
 CASE WHEN l.webdav_account_id<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 l.gdrive_account_id,
 CASE WHEN l.gdrive_account_id<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 l.remote_account_id,
 CASE WHEN l.remote_account_id<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 l.remote_target_id,l.remote_sync_cursor,
 l.root_path,
 l.crypt_enabled,l.crypt_password<>'',l.crypt_password2<>'',l.crypt_filename_encryption,l.crypt_directory_name_encryption,l.crypt_filename_encoding,l.crypt_encrypted_suffix,
 l.enabled,l.watch_enabled,l.one_shot,l.oneshots_directory,l.cover_policy,coalesce(ul.union_library_id,''),coalesce(up.name,''),coalesce(ul.priority,0),
 l.created_at,l.updated_at,
 l.last_scan_started_at,l.last_scan_completed_at,l.last_scan_status,l.last_scan_error,
 `+metadataChainNeedsRematchSQL+`
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
LEFT JOIN libraries up ON up.id=ul.union_library_id
LEFT JOIN library_metadata_chain_state mcs ON mcs.library_id=l.id
WHERE l.id=?`, id).Scan(
		&item.ID, &item.ShortID, &item.Name, &item.ProviderType, &item.RootCID,
		&item.WebDAVAccountID, &item.WebDAVAccountName, &item.GDriveAccountID, &item.GDriveAccountName,
		&item.RemoteAccountID, &item.RemoteAccountName, &item.RemoteTargetID, &item.RemoteSyncCursor, &item.RootPath,
		&item.CryptEnabled, &item.HasCryptPassword, &item.HasCryptPassword2, &item.CryptFilenameEncryption, &item.CryptDirectoryNameEncryption, &item.CryptFilenameEncoding, &item.CryptEncryptedSuffix,
		&item.Enabled, &item.WatchEnabled, &item.OneShot, &item.OneshotsDirectory, &item.CoverPolicy, &item.UnionParentID, &item.UnionParentName, &item.UnionPriority,
		&item.CreatedAt, &item.UpdatedAt,
		&item.LastScanStartedAt, &item.LastScanCompletedAt, &item.LastScanStatus, &item.LastScanError, &item.MetadataChainNeedsRematch,
	)
	if err != nil {
		return Library{}, err
	}
	item.ProviderType = normalizeScannedProvider(item.ProviderType)
	if item.ProviderType == ProviderUnion {
		list := []Library{item}
		if err := populateUnionLayers(ctx, q, list); err != nil {
			return Library{}, err
		}
		item = list[0]
	}
	return item, nil
}

const upsertLibrarySQL = `
INSERT INTO libraries(
 id,short_id,name,provider_type,root_cid,webdav_account_id,gdrive_account_id,remote_account_id,remote_target_id,remote_sync_cursor,root_path,enabled,watch_enabled,one_shot,oneshots_directory,cover_policy,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
 short_id=CASE WHEN libraries.short_id<>'' THEN libraries.short_id ELSE excluded.short_id END,
 name=excluded.name,
 provider_type=excluded.provider_type,
 root_cid=excluded.root_cid,
 webdav_account_id=excluded.webdav_account_id,
 gdrive_account_id=excluded.gdrive_account_id,
 remote_account_id=excluded.remote_account_id,
 remote_target_id=excluded.remote_target_id,
 remote_sync_cursor=CASE
   WHEN excluded.remote_account_id<>libraries.remote_account_id OR excluded.remote_target_id<>libraries.remote_target_id THEN excluded.remote_sync_cursor
   WHEN excluded.remote_sync_cursor<>'' THEN excluded.remote_sync_cursor
   ELSE libraries.remote_sync_cursor
 END,
 root_path=excluded.root_path,
 enabled=excluded.enabled,
 watch_enabled=excluded.watch_enabled,
 one_shot=excluded.one_shot,
 oneshots_directory=excluded.oneshots_directory,
 cover_policy=excluded.cover_policy,
 updated_at=excluded.updated_at`

func prepareLibraryForUpsert(item Library) (Library, string, error) {
	item.ID = strings.TrimSpace(item.ID)
	item.ShortID = strings.TrimSpace(item.ShortID)
	if item.ID == "" {
		tsid := id.NewTSID()
		item.ID = tsid
		item.ShortID = tsid
	} else if item.ShortID == "" {
		if id.IsCanonicalTSID(item.ID) {
			item.ShortID = item.ID
		} else {
			item.ShortID = id.NewTSID()
		}
	}
	provider := item.EffectiveProvider()
	if provider == "" {
		return Library{}, "", fmt.Errorf("unsupported library provider %q", item.ProviderType)
	}
	item.WebDAVAccountID = strings.TrimSpace(item.WebDAVAccountID)
	item.GDriveAccountID = strings.TrimSpace(item.GDriveAccountID)
	item.RemoteAccountID = strings.TrimSpace(item.RemoteAccountID)
	item.RemoteTargetID = strings.TrimSpace(item.RemoteTargetID)
	item.RemoteSyncCursor = strings.TrimSpace(item.RemoteSyncCursor)
	if IsRemoteMountProvider(provider) {
		if item.CryptEnabled {
			return Library{}, "", ErrCryptUnsupportedProvider
		}
		if item.WatchEnabled {
			return Library{}, "", ErrLibraryWatchUnsupportedProvider
		}
		if item.RemoteAccountID == "" {
			return Library{}, "", ErrRemoteAccountNotFound
		}
	} else if item.RemoteAccountID != "" {
		return Library{}, "", ErrRemoteAccountKindMismatch
	}
	return item, provider, nil
}

func upsertLibraryTx(ctx context.Context, tx *sql.Tx, item Library, provider, now string) error {
	watchEnabled := item.WatchEnabled && provider == ProviderLocal && !item.CryptEnabled
	coverPolicy := NormalizeLibraryCoverPolicy(item.CoverPolicy)
	switch provider {
	case ProviderWebDAV:
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM webdav_accounts WHERE id=?`, item.WebDAVAccountID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWebDAVAccountNotFound
			}
			return err
		}
		_, err := tx.ExecContext(ctx, upsertLibrarySQL,
			item.ID, item.ShortID, strings.TrimSpace(item.Name), provider, strings.TrimSpace(item.RootCID),
			item.WebDAVAccountID, "", "", "", "", strings.TrimSpace(item.RootPath),
			item.Enabled, watchEnabled, item.OneShot, strings.TrimSpace(item.OneshotsDirectory), coverPolicy, now, now)
		return err
	case ProviderGDrive:
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM gdrive_accounts WHERE id=?`, item.GDriveAccountID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrGDriveAccountNotFound
			}
			return err
		}
		_, err := tx.ExecContext(ctx, upsertLibrarySQL,
			item.ID, item.ShortID, strings.TrimSpace(item.Name), provider, strings.TrimSpace(item.RootCID),
			"", item.GDriveAccountID, "", "", "", strings.TrimSpace(item.RootPath),
			item.Enabled, watchEnabled, item.OneShot, strings.TrimSpace(item.OneshotsDirectory), coverPolicy, now, now)
		return err
	default:
		if IsRemoteMountProvider(provider) {
			var acctKind string
			if err := tx.QueryRowContext(ctx, `SELECT kind FROM remote_accounts WHERE id=?`, item.RemoteAccountID).Scan(&acctKind); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrRemoteAccountNotFound
				}
				return err
			}
			if !RemoteAccountKindMatchesProvider(acctKind, provider) {
				return ErrRemoteAccountKindMismatch
			}
			_, err := tx.ExecContext(ctx, upsertLibrarySQL,
				item.ID, item.ShortID, strings.TrimSpace(item.Name), provider, strings.TrimSpace(item.RootCID),
				"", "", item.RemoteAccountID, item.RemoteTargetID, item.RemoteSyncCursor, strings.TrimSpace(item.RootPath),
				item.Enabled, false, false, "", coverPolicy, now, now)
			return err
		}
		_, err := tx.ExecContext(ctx, upsertLibrarySQL,
			item.ID, item.ShortID, strings.TrimSpace(item.Name), provider, strings.TrimSpace(item.RootCID),
			item.WebDAVAccountID, item.GDriveAccountID, "", "", "", strings.TrimSpace(item.RootPath),
			item.Enabled, watchEnabled, item.OneShot, strings.TrimSpace(item.OneshotsDirectory), coverPolicy, now, now)
		return err
	}
}

func (s *Store) UpsertLibrary(ctx context.Context, item Library) error {
	return s.UpsertLibraryWithCryptSecret(ctx, item, nil)
}

// UpsertLibraryWithCryptSecret atomically creates or updates a library and, when
// cryptSecret is non-nil, validates and persists its Rclone Crypt parameters in the
// same SQLite transaction so a failure never leaves a half-configured plaintext library.
func (s *Store) UpsertLibraryWithCryptSecret(ctx context.Context, item Library, cryptSecret *LibraryCryptSecret) error {
	if cryptSecret != nil && cryptSecret.Enabled {
		item.CryptEnabled = true
	}
	prepared, provider, err := prepareLibraryForUpsert(item)
	if err != nil {
		return err
	}
	now := nowText()
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := upsertLibraryTx(ctx, tx, prepared, provider, now); err != nil {
			return err
		}
		if cryptSecret != nil {
			return updateLibraryCryptSecretTx(ctx, tx, prepared.ID, *cryptSecret, now)
		}
		return nil
	})
	if err == nil {
		s.clearBasicAuthCache()
	}
	return err
}

// DeleteLibraryOptions configures optional behavior when deleting a library.
type DeleteLibraryOptions struct {
	// RetainUserRecords snapshots reading progress, manual/locked metadata, custom covers,
	// and collection/readlist memberships into retained_user_records before cascading deletion.
	// Ignored for virtual union libraries whose physical members remain intact.
	RetainUserRecords bool
}

func (s *Store) DeleteLibrary(ctx context.Context, id string) error {
	return s.DeleteLibraryWithOptions(ctx, id, DeleteLibraryOptions{RetainUserRecords: true})
}

func (s *Store) DeleteLibraryWithOptions(ctx context.Context, id string, opts DeleteLibraryOptions) error {
	var inUnion int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM union_layers WHERE member_library_id=?`, id,
	).Scan(&inUnion); err != nil {
		return err
	}
	if inUnion > 0 {
		return ErrLibraryInUnion
	}

	var bookCount int64
	_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, id).Scan(&bookCount)

	var coverRefs []string
	cleanup := s.importedCoverCleanup()
	runDeleteTx := func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
			return err
		}
		var providerType, libName string
		_ = tx.QueryRowContext(ctx, `SELECT provider_type, name FROM libraries WHERE id=?`, id).Scan(&providerType, &libName)
		isUnionWriteback := providerType == ProviderUnion
		if !isUnionWriteback {
			var hasUnionSources int
			if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM union_series_sources uss JOIN series s ON s.id=uss.union_series_id WHERE s.library_id=?
) OR EXISTS(
  SELECT 1 FROM union_book_sources ubs JOIN books b ON b.id=ubs.union_book_id WHERE b.library_id=?
)`, id, id).Scan(&hasUnionSources); err != nil {
				return err
			}
			isUnionWriteback = hasUnionSources != 0
		}
		if isUnionWriteback {
			seriesIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM series WHERE library_id=?`, id)
			if err != nil {
				return err
			}
			bookIDs, err := queryStringColumnTx(ctx, tx, `SELECT id FROM books WHERE library_id=?`, id)
			if err != nil {
				return err
			}
			if err := writebackUnionCatalogStateTx(ctx, tx, bookIDs, seriesIDs); err != nil {
				return err
			}
		}
		if cleanup != nil {
			var err error
			coverRefs, err = queryImportedCoverRefs(ctx, tx, `
SELECT c.cover_ref FROM series s JOIN series_cover_candidates c ON c.series_id=s.id
WHERE s.library_id=? AND c.cover_kind='imported_file'
UNION
SELECT c.cover_ref FROM books b JOIN book_cover_candidates c ON c.book_id=b.id
WHERE b.library_id=? AND c.cover_kind='imported_file'`, id, id)
			if err != nil {
				return err
			}
		}
		if opts.RetainUserRecords && !isUnionWriteback && providerType != ProviderUnion {
			retainedCoverRefs, err := retainLibraryRecordsTx(ctx, tx, id, libName)
			if err != nil {
				return err
			}
			coverRefs = filterExcludedCoverRefs(coverRefs, retainedCoverRefs)
		}
		// Delete bottom-up so large libraries bypass per-row rollup/shelf trigger storms.
		if _, err := tx.ExecContext(ctx, `
DELETE FROM union_book_sources
WHERE union_book_id IN (SELECT id FROM books WHERE library_id=?)`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM union_series_sources
WHERE union_series_id IN (SELECT id FROM series WHERE library_id=?)`, id); err != nil {
			return err
		}
		if err := deleteLibraryBooksWithFavoriteDetachTx(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM series WHERE library_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_metadata_sources WHERE library_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM libraries WHERE id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1, progress=progress+1 WHERE id=1`); err != nil {
			return err
		}
		return nil
	}
	var deleteErr error
	if bookCount > 5000 {
		// Large library deletion uses an isolated ephemeral heavy-task connection so
		// resident Store.db pooled connections stay locked at -16384 KiB.
		deleteErr = s.withHeavyTaskConn(ctx, heavyTaskConnOptions{}, func(conn *sql.Conn) error {
			return withConnTx(ctx, conn, runDeleteTx)
		})
	} else {
		deleteErr = s.WithTx(ctx, runDeleteTx)
	}
	if deleteErr != nil {
		return deleteErr
	}
	s.invalidateArchiveIndexStats()
	if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
		s.wakeSearchFTSWorker()
	}
	if len(coverRefs) > 0 && cleanup != nil {
		cleanup(ctx, coverRefs)
	}
	s.clearBasicAuthCache()
	return nil
}

func (s *Store) HiddenLibraryCount(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `
SELECT count(*) FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
WHERE l.enabled=0 AND ul.union_library_id IS NULL`).Scan(&count)
	return count, err
}

// IsLibraryEnabled reports whether the library is enabled for scanning/management
// (true for enabled physical sub-libraries inside a union library as well).
func (s *Store) IsLibraryEnabled(ctx context.Context, id string) bool {
	var enabled int
	if err := s.db.QueryRowContext(ctx, `SELECT enabled FROM libraries WHERE id=?`, id).Scan(&enabled); err != nil {
		return false
	}
	return enabled != 0
}

// IsLibraryVisible reports whether the enabled, authorized top-level library appears in discovery lists.
func (s *Store) IsLibraryVisible(ctx context.Context, id string) bool {
	if scope, ok := UserScopeFromContext(ctx); ok && !scope.DisplaysLibrary(id) {
		return false
	}
	return s.IsLibraryAccessible(ctx, id)
}

// IsLibraryAccessible reports whether the enabled, authorized top-level library can be opened directly.
// Personal display preferences do not affect direct access.
func (s *Store) IsLibraryAccessible(ctx context.Context, id string) bool {
	scope, hasScope := UserScopeFromContext(ctx)
	if hasScope && !scope.AllowsLibrary(id) {
		return false
	}
	var providerType string
	if err := s.db.QueryRowContext(ctx, `
SELECT l.provider_type FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id=l.id
WHERE l.id=? AND l.enabled=1 AND ul.union_library_id IS NULL`, id).Scan(&providerType); err != nil {
		return false
	}
	if hasScope && !scope.AllowsLibraryWithProvider(id, providerType) {
		return false
	}
	return true
}

func (s *Store) ShowNSFW(ctx context.Context) bool {
	if scope, ok := UserScopeFromContext(ctx); ok {
		return scope.EffectiveShowNSFW()
	}
	return s.BoolSetting(ctx, "show_nsfw", false)
}

func nowText() string { return time.Now().UTC().Format(time.RFC3339Nano) }
