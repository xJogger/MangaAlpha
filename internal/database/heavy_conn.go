package database

// INVARIANT(§2.5)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/txguard"
)

const (
	heavySQLiteCacheMinKB        = 32 * 1024  // 32 MiB floor
	heavySQLiteCacheMaxKB        = 512 * 1024 // 512 MiB ceiling (~18,724 VMAs / ~1.14 GiB RSS under modernc.org/memory)
	heavySQLiteCacheAndroidMaxKB = 48 * 1024  // 48 MiB Android embedded ceiling
	heavySQLiteCacheBudgetPct    = 15         // 15% of real available free memory (~34% RSS after modernc ~2.28x overhead)
	heavySQLiteVMABudgetPct      = 35         // 35% of Linux /proc/sys/vm/max_map_count
	heavySQLiteKBPerModerncVMA   = 28         // 7 x 4 KiB SQLite pages per 64 KiB modernc.org/memory VMA
	heavySQLiteVMAMinCapKB       = 16 * 1024  // 16 MiB floor for VMA ceiling on ultra-constrained containers
	heavySQLiteWALAutocheckpoint = 16384      // ~64 MiB at 4 KiB page size
	heavySQLiteBusyTimeoutMS     = 30000
	heavySQLiteShrinkTimeout     = 2 * time.Second
)

var (
	heavyTaskAndroidMode   atomic.Bool
	heavyTaskConnExecCount atomic.Int64 // observability counter for tests
	activeHeavyCacheTasks  atomic.Int32 // process-wide active heavy SQLite cache holders
)

// SetAndroidEmbeddedMode marks the process as running in Android embedded mode
// so ComputeHeavySQLiteCacheKB enforces the 48 MiB ceiling.
func SetAndroidEmbeddedMode(enabled bool) {
	heavyTaskAndroidMode.Store(enabled)
}

func isAndroidEmbeddedRuntime() bool {
	return runtime.GOOS == "android" || heavyTaskAndroidMode.Load()
}

// AvailableSystemMemoryBytes returns the estimated available system memory in
// bytes, taking the minimum of host MemAvailable and any Linux cgroup v2/v1
// memory limit. Returns 0 when unavailable on the current platform.
func AvailableSystemMemoryBytes() int64 {
	return availableSystemMemoryBytes()
}

// ComputeHeavySQLiteCacheKB calculates the dynamic SQLite PRAGMA cache_size
// (negative KiB) for isolated ephemeral heavy-task connections. It allocates
// 15% of real available host/cgroup memory clamped to [32 MiB, 512 MiB] on
// standard servers (48 MiB in Android embedded mode), caps by 35% of Linux
// /proc/sys/vm/max_map_count at 28 KiB per modernc.org/memory VMA, and divides
// the ceiling across concurrently active heavy SQLite tasks in this process.
func ComputeHeavySQLiteCacheKB() int {
	active := int(activeHeavyCacheTasks.Load())
	if active < 1 {
		active = 1
	}
	return computeHeavySQLiteCacheKBFromBudgetWithLimits(
		availableSystemMemoryBytes(), isAndroidEmbeddedRuntime(), active, systemMaxMapCount(),
	)
}

// AcquireHeavySQLiteCacheBudget reserves a process-wide heavy-task slot and
// returns a concurrency-shared PRAGMA cache_size (negative KiB) plus an
// idempotent release function that must be deferred until the temporary SQLite
// handle is closed.
func AcquireHeavySQLiteCacheBudget() (cacheKB int, release func()) {
	active := int(activeHeavyCacheTasks.Add(1))
	cacheKB = computeHeavySQLiteCacheKBFromBudgetWithLimits(
		availableSystemMemoryBytes(), isAndroidEmbeddedRuntime(), active, systemMaxMapCount(),
	)
	var once sync.Once
	return cacheKB, func() {
		once.Do(func() {
			activeHeavyCacheTasks.Add(-1)
		})
	}
}

func computeHeavySQLiteCacheKBFromBudget(availBytes int64, isAndroid bool) int {
	return computeHeavySQLiteCacheKBFromBudgetWithLimits(availBytes, isAndroid, 1, 0)
}

func computeHeavySQLiteCacheKBFromBudgetWithConcurrency(availBytes int64, isAndroid bool, activeTasks int) int {
	return computeHeavySQLiteCacheKBFromBudgetWithLimits(availBytes, isAndroid, activeTasks, 0)
}

// computeHeavySQLiteCacheKBFromBudgetWithLimits enforces both physical RAM and
// Linux VMA limits for modernc.org/sqlite ephemeral heavy-task connections.
//
// modernc.org/memory allocates 64 KiB aligned mmaps
// (pageSizeLog=16) and munmaps head/tail alignment slack, creating unmergeable
// Linux VMAs. Each SQLite 4 KiB page + PgHdr (~4.3 KiB) lands in an 8 KiB slot,
// fitting only 7 pages (28 KiB effective cache) per 64 KiB VMA (~2.28x RSS
// amplification, ~9,362 VMAs per 256 MiB cache). Capping at 15% free RAM
// (<= 512 MiB server / <= 48 MiB Android) and <= 35% of vm.max_map_count
// prevents mmap ENOMEM -> SQLITE_NOMEM (7) under default Linux max_map_count=65530.
func computeHeavySQLiteCacheKBFromBudgetWithLimits(availBytes int64, isAndroid bool, activeTasks int, maxMapCount int64) int {
	if activeTasks < 1 {
		activeTasks = 1
	}
	maxKB := int64(heavySQLiteCacheMaxKB)
	if isAndroid {
		maxKB = heavySQLiteCacheAndroidMaxKB
	}
	if maxMapCount > 0 {
		// Guard against int64 overflow on astronomical kernel sysctl values.
		const maxSafeMapCount = int64(1) << 50
		mc := maxMapCount
		if mc > maxSafeMapCount {
			mc = maxSafeMapCount
		}
		vmaCapKB := ((mc * heavySQLiteVMABudgetPct) / 100) * heavySQLiteKBPerModerncVMA
		if vmaCapKB < heavySQLiteVMAMinCapKB {
			vmaCapKB = heavySQLiteVMAMinCapKB
		}
		if vmaCapKB < maxKB {
			maxKB = vmaCapKB
		}
	}

	var budgetKB int64
	if availBytes > 0 {
		// Divide before multiplying to avoid int64 overflow on large-RAM hosts.
		availKB := availBytes / 1024
		budgetKB = (availKB * heavySQLiteCacheBudgetPct) / 100
	}
	if budgetKB > maxKB {
		budgetKB = maxKB
	}
	// Share the process-wide heavy cache budget (both RAM and VMA ceiling) across
	// concurrently active heavy tasks.
	budgetKB /= int64(activeTasks)

	minFloorKB := int64(heavySQLiteCacheMinKB)
	if maxKB < minFloorKB {
		minFloorKB = maxKB
	}
	if budgetKB < minFloorKB {
		budgetKB = minFloorKB
	}
	if budgetKB > maxKB {
		budgetKB = maxKB
	}
	return -int(budgetKB)
}

type heavyTaskConnOptions struct {
	// ForeignKeys overrides PRAGMA foreign_keys (default ON when nil).
	ForeignKeys *bool
	// Synchronous overrides PRAGMA synchronous (default NORMAL when empty).
	Synchronous string
	// CacheSizeKB overrides ComputeHeavySQLiteCacheKB() when negative (test hook).
	CacheSizeKB int
	// Logger receives structured INFO logs of the dynamic heavy cache configuration when non-nil.
	Logger *slog.Logger
	// SlowQueryCfg propagates the store's slow-query logging threshold and logger.
	SlowQueryCfg *slowQueryConfig
	// onTempDB is an internal test observer invoked with the ephemeral *sql.DB.
	onTempDB func(*sql.DB)
}

func isInMemorySQLitePath(dbPath string) bool {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || trimmed == ":memory:" {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "file::memory:") || strings.Contains(lower, "mode=memory")
}

func resolveHeavyTaskParams(opts heavyTaskConnOptions) (fkVal int, syncMode string, cacheKB int, releaseBudget func()) {
	fkVal = 1
	if opts.ForeignKeys != nil && !*opts.ForeignKeys {
		fkVal = 0
	}
	switch strings.ToUpper(strings.TrimSpace(opts.Synchronous)) {
	case "OFF", "NORMAL", "FULL", "EXTRA":
		syncMode = strings.ToUpper(strings.TrimSpace(opts.Synchronous))
	default:
		syncMode = "NORMAL"
	}
	cacheKB = opts.CacheSizeKB
	releaseBudget = func() {}
	if cacheKB >= 0 {
		cacheKB, releaseBudget = AcquireHeavySQLiteCacheBudget()
	}
	return fkVal, syncMode, cacheKB, releaseBudget
}

// withHeavyTaskConn opens a dedicated ephemeral single-connection SQLite handle
// (MaxOpenConns=1, MaxIdleConns=0) with dynamically sized PRAGMA cache_size so
// resident pooled connections remain permanently locked at -16384 KiB and
// modernc.org/sqlite virtual C-heap pages are physically released to the OS on
// exit (PRAGMA shrink_memory + Close + debug.FreeOSMemory).
func withHeavyTaskConn(ctx context.Context, dbPath string, opts heavyTaskConnOptions, fn func(conn *sql.Conn) error) error {
	txguard.AssertNoMainDBTx(ctx, "database.withHeavyTaskConn")
	if ctx == nil {
		ctx = context.Background()
	}
	if isInMemorySQLitePath(dbPath) {
		return errors.New("withHeavyTaskConn requires a file-backed sqlite path")
	}

	fkVal, syncMode, cacheKB, releaseBudget := resolveHeavyTaskParams(opts)
	defer releaseBudget()
	dsn := SQLiteFileURI(dbPath, fmt.Sprintf(
		"_txlock=immediate&_pragma=busy_timeout(%d)&_pragma=foreign_keys(%d)&_pragma=journal_mode(WAL)&_pragma=synchronous(%s)&_pragma=temp_store(MEMORY)",
		heavySQLiteBusyTimeoutMS, fkVal, syncMode,
	))

	tempDB, err := openDatabaseSQLiteWithConfig(dsn, opts.SlowQueryCfg)
	if err != nil {
		return fmt.Errorf("open heavy task sqlite: %w", err)
	}
	tempDB.SetMaxOpenConns(1)
	tempDB.SetMaxIdleConns(0)
	if opts.onTempDB != nil {
		opts.onTempDB(tempDB)
	}

	var conn *sql.Conn
	defer func() {
		if conn != nil {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), heavySQLiteShrinkTimeout)
			_, _ = conn.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = conn.Close()
		}
		_ = tempDB.Close()
		debug.FreeOSMemory()
	}()

	conn, err = tempDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire heavy task sqlite conn: %w", err)
	}

	fkClause := "ON"
	if fkVal == 0 {
		fkClause = "OFF"
	}
	pragmas := []string{
		fmt.Sprintf("PRAGMA cache_size = %d", cacheKB),
		"PRAGMA temp_store = MEMORY",
		fmt.Sprintf("PRAGMA wal_autocheckpoint = %d", heavySQLiteWALAutocheckpoint),
		fmt.Sprintf("PRAGMA busy_timeout = %d", heavySQLiteBusyTimeoutMS),
		"PRAGMA foreign_keys = " + fkClause,
	}
	for _, stmt := range pragmas {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("configure heavy task sqlite (%s): %w", stmt, err)
		}
	}
	if opts.Logger != nil {
		opts.Logger.Info(
			"heavy sqlite task connection configured",
			"cache_size_kib", -cacheKB,
			"cache_size_mib", (-cacheKB)/1024,
			"max_map_count", systemMaxMapCount(),
		)
	}

	return fn(conn)
}

// withHeavyTaskDB runs startup schema + migration passes on an isolated
// single-connection *sql.DB (closed and physically purged via PRAGMA shrink_memory
// + debug.FreeOSMemory before the resident 8-connection Store.db pool is opened)
// so pooled connections never elevate PRAGMA cache_size.
func withHeavyTaskDB(ctx context.Context, dbPath string, opts heavyTaskConnOptions, fn func(db *sql.DB) error) error {
	txguard.AssertNoMainDBTx(ctx, "database.withHeavyTaskDB")
	fkVal, syncMode, cacheKB, releaseBudget := resolveHeavyTaskParams(opts)
	defer releaseBudget()
	dsn := SQLiteFileURI(dbPath, fmt.Sprintf(
		"_txlock=immediate&_pragma=busy_timeout(%d)&_pragma=foreign_keys(%d)&_pragma=journal_mode(WAL)&_pragma=synchronous(%s)&_pragma=cache_size(%d)&_pragma=temp_store(MEMORY)&_pragma=wal_autocheckpoint(%d)",
		heavySQLiteBusyTimeoutMS, fkVal, syncMode, cacheKB, heavySQLiteWALAutocheckpoint,
	))

	tempDB, err := openDatabaseSQLiteWithConfig(dsn, opts.SlowQueryCfg)
	if err != nil {
		return fmt.Errorf("open heavy task sqlite db: %w", err)
	}
	tempDB.SetMaxOpenConns(1)
	tempDB.SetMaxIdleConns(1)
	if opts.onTempDB != nil {
		opts.onTempDB(tempDB)
	}
	defer func() {
		shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), heavySQLiteShrinkTimeout)
		_, _ = tempDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
		shrinkCancel()
		_ = tempDB.Close()
		debug.FreeOSMemory()
	}()

	if opts.Logger != nil {
		opts.Logger.Info(
			"heavy sqlite task connection configured",
			"cache_size_kib", -cacheKB,
			"cache_size_mib", (-cacheKB)/1024,
			"max_map_count", systemMaxMapCount(),
		)
	}

	return fn(tempDB)
}

// withHeavyTaskConn runs fn on an isolated ephemeral single connection with
// dynamically computed large cache_size for file-backed stores. For in-memory
// or synthetic test stores without a file path, it safely degrades to a pooled
// Store.db connection without mutating PRAGMA cache_size (keeps -16384).
func (s *Store) withHeavyTaskConn(ctx context.Context, opts heavyTaskConnOptions, fn func(conn *sql.Conn) error) error {
	txguard.AssertNoMainDBTx(ctx, "database.Store.withHeavyTaskConn")
	if s == nil || s.db == nil {
		return errors.New("database store is not open")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if isInMemorySQLitePath(s.path) {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return fn(conn)
	}
	if opts.Logger == nil {
		opts.Logger = s.logger
	}
	if opts.SlowQueryCfg == nil {
		opts.SlowQueryCfg = s.slowQueryCfg
	}
	heavyTaskConnExecCount.Add(1)
	return withHeavyTaskConn(ctx, s.path, opts, fn)
}

func isLargeSQLiteFile(dbPath string) bool {
	if isInMemorySQLitePath(dbPath) {
		return false
	}
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Size() >= effectiveHeavySchemaMigrationThresholdBytes()
}

// withHeavyTaskConnIfLarge routes large file-backed databases (>= 4 MiB) through
// an isolated ephemeral heavy-task connection (dynamic cache_size + shrink_memory
// + Close + debug.FreeOSMemory), while letting tiny/empty DBs (< 4 MiB) run on a
// standard -16384 KiB pooled connection without elevating cache_size or triggering
// unnecessary STW debug.FreeOSMemory pauses.
func (s *Store) withHeavyTaskConnIfLarge(ctx context.Context, opts heavyTaskConnOptions, fn func(conn *sql.Conn) error) error {
	txguard.AssertNoMainDBTx(ctx, "database.Store.withHeavyTaskConnIfLarge")
	if s == nil || s.db == nil {
		return errors.New("database store is not open")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !isLargeSQLiteFile(s.path) {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return fn(conn)
	}
	return s.withHeavyTaskConn(ctx, opts, fn)
}
