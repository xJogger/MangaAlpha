package database

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"testing"
)

func TestComputeHeavySQLiteCacheKBFromBudget(t *testing.T) {
	t.Parallel()

	const (
		MiB = int64(1 << 20)
		GiB = int64(1 << 30)
	)

	cases := []struct {
		name       string
		availBytes int64
		isAndroid  bool
		wantKB     int
	}{
		{
			name:       "8GiB_host_clamped_to_512MiB_ceiling",
			availBytes: 8 * GiB,
			isAndroid:  false,
			wantKB:     -524288, // 512 MiB
		},
		{
			name:       "64GiB_host_clamped_to_512MiB_without_overflow",
			availBytes: 64 * GiB,
			isAndroid:  false,
			wantKB:     -524288,
		},
		{
			name:       "512MiB_cgroup_uses_15pct",
			availBytes: 512 * MiB,
			isAndroid:  false,
			wantKB:     -78643, // floor(512*1024*15/100) = 78643 KiB (~76.8 MiB)
		},
		{
			name:       "2GiB_host_uses_15pct",
			availBytes: 2 * GiB,
			isAndroid:  false,
			wantKB:     -314572, // ~307.2 MiB
		},
		{
			name:       "64MiB_small_memory_clamped_to_32MiB_floor",
			availBytes: 64 * MiB,
			isAndroid:  false,
			wantKB:     -32768, // 32 MiB floor
		},
		{
			name:       "zero_unknown_memory_uses_32MiB_floor",
			availBytes: 0,
			isAndroid:  false,
			wantKB:     -32768,
		},
		{
			name:       "negative_memory_uses_32MiB_floor",
			availBytes: -1024,
			isAndroid:  false,
			wantKB:     -32768,
		},
		{
			name:       "android_4GiB_clamped_to_48MiB_ceiling",
			availBytes: 4 * GiB,
			isAndroid:  true,
			wantKB:     -49152, // 48 MiB Android cap
		},
		{
			name:       "android_256MiB_uses_15pct_within_32_to_48MiB",
			availBytes: 256 * MiB,
			isAndroid:  true,
			wantKB:     -39321, // ~38.4 MiB
		},
		{
			name:       "android_128MiB_clamped_to_32MiB_floor",
			availBytes: 128 * MiB,
			isAndroid:  true,
			wantKB:     -32768,
		},
		{
			name:       "android_64MiB_clamped_to_32MiB_floor",
			availBytes: 64 * MiB,
			isAndroid:  true,
			wantKB:     -32768,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := computeHeavySQLiteCacheKBFromBudget(tc.availBytes, tc.isAndroid)
			if got != tc.wantKB {
				t.Fatalf("computeHeavySQLiteCacheKBFromBudget(%d, isAndroid=%v) = %d, want %d",
					tc.availBytes, tc.isAndroid, got, tc.wantKB)
			}
		})
	}
}

func TestComputeHeavySQLiteCacheKBVMACeiling(t *testing.T) {
	t.Parallel()

	const GiB = int64(1 << 30)

	cases := []struct {
		name        string
		availBytes  int64
		isAndroid   bool
		activeTasks int
		maxMapCount int64
		wantKB      int
	}{
		{
			name:        "linux_default_65530_keeps_512MiB_ceiling",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 65530,
			wantKB:      -524288, // vmaCap = 22935 * 28 = 642180 KiB >= 524288
		},
		{
			name:        "max_map_count_32768_caps_below_512MiB",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 32768,
			wantKB:      -321104, // ((32768*35)/100)*28 = 11468*28
		},
		{
			name:        "max_map_count_16384_caps_to_160552KiB",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 16384,
			wantKB:      -160552, // ((16384*35)/100)*28 = 5734*28
		},
		{
			name:        "max_map_count_4096_caps_above_32MiB_floor",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 4096,
			wantKB:      -40124, // ((4096*35)/100)*28 = 1433*28 > 32768
		},
		{
			name:        "max_map_count_2048_caps_between_16MiB_and_32MiB",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 2048,
			wantKB:      -20048, // ((2048*35)/100)*28 = 716*28
		},
		{
			name:        "max_map_count_1024_clamps_to_16MiB_hard_ceiling",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 1024,
			wantKB:      -16384, // ((1024*35)/100)*28 = 10024 < 16384 -> max(16384, 10024)
		},
		{
			name:        "max_map_count_0_disables_vma_cap",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: 0,
			wantKB:      -524288,
		},
		{
			name:        "max_map_count_maxint64_no_overflow",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 1,
			maxMapCount: math.MaxInt64,
			wantKB:      -524288,
		},
		{
			name:        "concurrent_active2_shares_32768_vma_cap",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 2,
			maxMapCount: 32768,
			wantKB:      -160552, // 321104 / 2
		},
		{
			name:        "concurrent_active2_shares_65530_512MiB_cap",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 2,
			maxMapCount: 65530,
			wantKB:      -262144, // 524288 / 2
		},
		{
			name:        "concurrent_active2_4096_respects_32MiB_floor",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 2,
			maxMapCount: 4096,
			wantKB:      -32768, // 40124 / 2 = 20062 < 32768 floor
		},
		{
			name:        "concurrent_active2_1024_stays_at_16MiB_cap",
			availBytes:  16 * GiB,
			isAndroid:   false,
			activeTasks: 2,
			maxMapCount: 1024,
			wantKB:      -16384, // minFloorKB = min(32768, 16384) = 16384
		},
		{
			name:        "android_65530_keeps_48MiB_cap",
			availBytes:  4 * GiB,
			isAndroid:   true,
			activeTasks: 1,
			maxMapCount: 65530,
			wantKB:      -49152,
		},
		{
			name:        "android_4096_capped_by_vma_below_48MiB",
			availBytes:  4 * GiB,
			isAndroid:   true,
			activeTasks: 1,
			maxMapCount: 4096,
			wantKB:      -40124,
		},
		{
			name:        "android_1024_capped_to_16MiB",
			availBytes:  4 * GiB,
			isAndroid:   true,
			activeTasks: 1,
			maxMapCount: 1024,
			wantKB:      -16384,
		},
		{
			name:        "android_active2_65530_clamps_to_32MiB_floor",
			availBytes:  4 * GiB,
			isAndroid:   true,
			activeTasks: 2,
			maxMapCount: 65530,
			wantKB:      -32768, // 49152 / 2 = 24576 -> 32 MiB floor
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := computeHeavySQLiteCacheKBFromBudgetWithLimits(
				tc.availBytes, tc.isAndroid, tc.activeTasks, tc.maxMapCount,
			)
			if got != tc.wantKB {
				t.Fatalf("computeHeavySQLiteCacheKBFromBudgetWithLimits(%d, android=%v, active=%d, maxMap=%d) = %d, want %d",
					tc.availBytes, tc.isAndroid, tc.activeTasks, tc.maxMapCount, got, tc.wantKB)
			}
		})
	}
}

func TestComputeHeavySQLiteCacheKBRuntimeBoundsAndAndroidMode(t *testing.T) {
	expectedFloor := heavySQLiteCacheMinKB
	if mc := systemMaxMapCount(); mc > 0 {
		vmaCap := int(((mc * heavySQLiteVMABudgetPct) / 100) * heavySQLiteKBPerModerncVMA)
		if vmaCap < heavySQLiteVMAMinCapKB {
			vmaCap = heavySQLiteVMAMinCapKB
		}
		if vmaCap < expectedFloor {
			expectedFloor = vmaCap
		}
	}

	got := ComputeHeavySQLiteCacheKB()
	if got > -expectedFloor || got < -heavySQLiteCacheMaxKB {
		t.Fatalf("ComputeHeavySQLiteCacheKB() = %d, want within [%d, %d]",
			got, -heavySQLiteCacheMaxKB, -expectedFloor)
	}

	prev := heavyTaskAndroidMode.Swap(true)
	t.Cleanup(func() { heavyTaskAndroidMode.Store(prev) })

	gotAndroid := ComputeHeavySQLiteCacheKB()
	if gotAndroid > -expectedFloor || gotAndroid < -heavySQLiteCacheAndroidMaxKB {
		t.Fatalf("Android ComputeHeavySQLiteCacheKB() = %d, want within [%d, %d]",
			gotAndroid, -heavySQLiteCacheAndroidMaxKB, -expectedFloor)
	}
}

func assertAllPooledConnectionsDefaultCacheSize(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	const poolSize = 8
	conns := make([]*sql.Conn, 0, poolSize)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for i := range poolSize {
		c, err := store.DB().Conn(ctx)
		if err != nil {
			t.Fatalf("acquire pooled conn %d: %v", i, err)
		}
		conns = append(conns, c)
		var cacheSize int
		if err := c.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
			t.Fatalf("query PRAGMA cache_size on pooled conn %d: %v", i, err)
		}
		if cacheSize != defaultSQLiteCacheSizeKB {
			t.Fatalf("pooled conn %d PRAGMA cache_size = %d, want %d", i, cacheSize, defaultSQLiteCacheSizeKB)
		}
	}
}

func TestWithHeavyTaskConnIsolationCleanupAndPoolIntegrity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "heavy-conn.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Warm all 8 pooled connections first and verify baseline -16384.
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)

	// 1. Normal return path: verifies heavy PRAGMAs inside fn, ephemeral DB fully
	//    closed on exit, and all 8 Store.db pooled connections untouched at -16384.
	t.Run("normal_return", func(t *testing.T) {
		var observedDB *sql.DB
		const customHeavyKB = -65536
		err := store.withHeavyTaskConn(ctx, heavyTaskConnOptions{
			CacheSizeKB: customHeavyKB,
			onTempDB:    func(db *sql.DB) { observedDB = db },
		}, func(conn *sql.Conn) error {
			var cacheSize, walAuto, busyTimeout, foreignKeys int
			if err := conn.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
				return err
			}
			if err := conn.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&walAuto); err != nil {
				return err
			}
			if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
				return err
			}
			if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
				return err
			}
			if cacheSize != customHeavyKB {
				t.Fatalf("heavy conn PRAGMA cache_size = %d, want %d", cacheSize, customHeavyKB)
			}
			if walAuto != heavySQLiteWALAutocheckpoint {
				t.Fatalf("heavy conn PRAGMA wal_autocheckpoint = %d, want %d", walAuto, heavySQLiteWALAutocheckpoint)
			}
			if busyTimeout != heavySQLiteBusyTimeoutMS {
				t.Fatalf("heavy conn PRAGMA busy_timeout = %d, want %d", busyTimeout, heavySQLiteBusyTimeoutMS)
			}
			if foreignKeys != 1 {
				t.Fatalf("heavy conn PRAGMA foreign_keys = %d, want 1", foreignKeys)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("withHeavyTaskConn normal return: %v", err)
		}
		if observedDB == nil {
			t.Fatal("expected ephemeral *sql.DB observer to fire")
		}
		if stats := observedDB.Stats(); stats.OpenConnections != 0 {
			t.Fatalf("ephemeral DB OpenConnections = %d after return, want 0", stats.OpenConnections)
		}
		if pingErr := observedDB.PingContext(ctx); pingErr == nil {
			t.Fatal("ephemeral DB PingContext succeeded after return; want closed DB error")
		}
		assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)
	})

	// 2. Error return path: ephemeral DB must still be physically closed and pool untouched.
	t.Run("error_return", func(t *testing.T) {
		var observedDB *sql.DB
		sentinel := errors.New("simulated heavy failure")
		err := store.withHeavyTaskConn(ctx, heavyTaskConnOptions{
			CacheSizeKB: -98304,
			onTempDB:    func(db *sql.DB) { observedDB = db },
		}, func(conn *sql.Conn) error {
			var cacheSize int
			if err := conn.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
				return err
			}
			if cacheSize != -98304 {
				t.Fatalf("heavy conn PRAGMA cache_size = %d, want -98304", cacheSize)
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("withHeavyTaskConn error = %v, want %v", err, sentinel)
		}
		if observedDB == nil {
			t.Fatal("expected ephemeral *sql.DB observer to fire")
		}
		if stats := observedDB.Stats(); stats.OpenConnections != 0 {
			t.Fatalf("ephemeral DB OpenConnections = %d after error, want 0", stats.OpenConnections)
		}
		if pingErr := observedDB.PingContext(ctx); pingErr == nil {
			t.Fatal("ephemeral DB PingContext succeeded after error; want closed DB error")
		}
		assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)
	})

	// 3. Panic path: defer must still close ephemeral DB and keep pool untouched.
	t.Run("panic_recovery", func(t *testing.T) {
		var observedDB *sql.DB
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = store.withHeavyTaskConn(ctx, heavyTaskConnOptions{
				CacheSizeKB: -131072,
				onTempDB:    func(db *sql.DB) { observedDB = db },
			}, func(conn *sql.Conn) error {
				panic("simulated heavy panic")
			})
		}()
		if recovered == nil {
			t.Fatal("expected panic to propagate")
		}
		if observedDB == nil {
			t.Fatal("expected ephemeral *sql.DB observer to fire")
		}
		if stats := observedDB.Stats(); stats.OpenConnections != 0 {
			t.Fatalf("ephemeral DB OpenConnections = %d after panic, want 0", stats.OpenConnections)
		}
		if pingErr := observedDB.PingContext(ctx); pingErr == nil {
			t.Fatal("ephemeral DB PingContext succeeded after panic; want closed DB error")
		}
		assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)
	})

	// 4. In-memory fallback: synthetic store with :memory: path safely degrades to
	//    Store.db without enlarging PRAGMA cache_size.
	t.Run("memory_db_safe_fallback", func(t *testing.T) {
		memDB, err := sql.Open("sqlite", "file::memory:?_pragma=cache_size(-16384)")
		if err != nil {
			t.Fatal(err)
		}
		defer memDB.Close()
		memStore := &Store{db: memDB, path: ":memory:"}
		if err := memStore.withHeavyTaskConn(ctx, heavyTaskConnOptions{CacheSizeKB: -131072}, func(conn *sql.Conn) error {
			var cacheSize int
			if err := conn.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
				return err
			}
			if cacheSize != defaultSQLiteCacheSizeKB {
				t.Fatalf("memory fallback PRAGMA cache_size = %d, want %d", cacheSize, defaultSQLiteCacheSizeKB)
			}
			return nil
		}); err != nil {
			t.Fatalf("memory fallback withHeavyTaskConn: %v", err)
		}
	})
}

func TestOpenWithOptionsHeavyMigrationGating(t *testing.T) {
	// Not t.Parallel(): adjusts package-level heavySchemaMigrationThresholdBytes
	// and inspects heavySchemaMigrationExecCount deltas deterministically.
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "gating.db")

	prevThreshold := heavySchemaMigrationThresholdBytes.Swap(0)
	t.Cleanup(func() { heavySchemaMigrationThresholdBytes.Store(prevThreshold) })

	// 1. Brand-new DB (< 4 MiB default threshold) must NOT invoke withHeavyTaskDB
	//    and all 8 pooled connections must remain locked at -16384.
	beforeNew := heavySchemaMigrationExecCount.Load()
	s1, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(new small db): %v", err)
	}
	if delta := heavySchemaMigrationExecCount.Load() - beforeNew; delta != 0 {
		_ = s1.Close()
		t.Fatalf("brand-new small DB triggered withHeavyTaskDB %d times, want 0", delta)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s1)
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// 2. Small DB (< 4 MiB) even with a missing migration marker still skips withHeavyTaskDB.
	rawSmall, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawSmall.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, legacyMatchOriginMigrationKey); err != nil {
		_ = rawSmall.Close()
		t.Fatal(err)
	}
	if err := rawSmall.Close(); err != nil {
		t.Fatal(err)
	}
	beforeSmallMig := heavySchemaMigrationExecCount.Load()
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(small db with pending marker): %v", err)
	}
	if delta := heavySchemaMigrationExecCount.Load() - beforeSmallMig; delta != 0 {
		_ = s2.Close()
		t.Fatalf("small DB (<4 MiB) triggered withHeavyTaskDB %d times, want 0", delta)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s2)
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Lower size threshold via test hook so dbPath qualifies as a large DB.
	//    An already up-to-date large DB hot restart MUST skip withHeavyTaskDB.
	heavySchemaMigrationThresholdBytes.Store(4096)
	if needsHeavySchemaMigration(dbPath) {
		t.Fatal("already up-to-date large DB unexpectedly reported needsHeavySchemaMigration=true")
	}
	beforeHot := heavySchemaMigrationExecCount.Load()
	s3, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(up-to-date large db hot restart): %v", err)
	}
	if delta := heavySchemaMigrationExecCount.Load() - beforeHot; delta != 0 {
		_ = s3.Close()
		t.Fatalf("up-to-date large DB hot restart triggered withHeavyTaskDB %d times, want 0", delta)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s3)
	if err := s3.Close(); err != nil {
		t.Fatal(err)
	}

	// 4. Simulate a pending schema migration on the large DB (remove marker + drop index):
	//    Open MUST route through withHeavyTaskDB (+1) while keeping all 8 pooled connections at -16384.
	rawLarge, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawLarge.ExecContext(ctx, `
DELETE FROM settings WHERE key=?;
DROP INDEX IF EXISTS idx_zip_indexes_summary;`, legacyMatchOriginMigrationKey); err != nil {
		_ = rawLarge.Close()
		t.Fatal(err)
	}
	if err := rawLarge.Close(); err != nil {
		t.Fatal(err)
	}
	if !needsHeavySchemaMigration(dbPath) {
		t.Fatal("large DB with missing migration marker/index must report needsHeavySchemaMigration=true")
	}
	beforeHeavy := heavySchemaMigrationExecCount.Load()
	s4, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(large db with pending migration): %v", err)
	}
	if delta := heavySchemaMigrationExecCount.Load() - beforeHeavy; delta != 1 {
		_ = s4.Close()
		t.Fatalf("large DB with pending migration triggered withHeavyTaskDB %d times, want 1", delta)
	}
	// Verify migration restored both the marker and index, and pool stays strictly -16384.
	if val, err := s4.GetSetting(ctx, legacyMatchOriginMigrationKey); err != nil || val != "1" {
		_ = s4.Close()
		t.Fatalf("legacyMatchOriginMigrationKey after heavy migration = (%q, %v), want ('1', nil)", val, err)
	}
	var idxCount int
	if err := s4.DB().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_zip_indexes_summary'`).Scan(&idxCount); err != nil || idxCount != 1 {
		_ = s4.Close()
		t.Fatalf("idx_zip_indexes_summary count after heavy migration = (%d, %v), want 1", idxCount, err)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s4)
	if err := s4.Close(); err != nil {
		t.Fatal(err)
	}

	// 5. Subsequent hot restart on the migrated large DB must once again skip withHeavyTaskDB.
	if needsHeavySchemaMigration(dbPath) {
		t.Fatal("migrated large DB still reported needsHeavySchemaMigration=true")
	}
	beforeSecondHot := heavySchemaMigrationExecCount.Load()
	s5, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(post-migration hot restart): %v", err)
	}
	defer s5.Close()
	if delta := heavySchemaMigrationExecCount.Load() - beforeSecondHot; delta != 0 {
		t.Fatalf("post-migration hot restart triggered withHeavyTaskDB %d times, want 0", delta)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s5)

	// 6. Verify withHeavyTaskConnIfLarge routes large DB FTS rebuilds through withHeavyTaskConn
	//    while skipping it on small (< 4 MiB) DBs without mutating pooled cache_size.
	heavySchemaMigrationThresholdBytes.Store(0) // restore default 4 MiB
	beforeSmallFTS := heavyTaskConnExecCount.Load()
	if err := s5.rebuildSeriesFTS(ctx); err != nil {
		t.Fatalf("small DB rebuildSeriesFTS: %v", err)
	}
	if delta := heavyTaskConnExecCount.Load() - beforeSmallFTS; delta != 0 {
		t.Fatalf("small DB (<4 MiB) rebuildSeriesFTS triggered withHeavyTaskConn %d times, want 0", delta)
	}
	heavySchemaMigrationThresholdBytes.Store(4096) // treat dbPath as large DB
	beforeLargeFTS := heavyTaskConnExecCount.Load()
	if err := s5.rebuildSeriesFTS(ctx); err != nil {
		t.Fatalf("large DB rebuildSeriesFTS: %v", err)
	}
	if delta := heavyTaskConnExecCount.Load() - beforeLargeFTS; delta != 1 {
		t.Fatalf("large DB rebuildSeriesFTS triggered withHeavyTaskConn %d times, want 1", delta)
	}
	assertAllPooledConnectionsDefaultCacheSize(t, ctx, s5)
}

func TestAcquireHeavySQLiteCacheBudgetConcurrentSharing(t *testing.T) {
	// Not t.Parallel(): exercises process-wide activeHeavyCacheTasks counter.
	const GiB = int64(1 << 30)
	// Pure formula: 8 GiB ceiling (512 MiB) divides evenly across concurrent tasks and respects 32 MiB floor.
	if got1 := computeHeavySQLiteCacheKBFromBudgetWithConcurrency(8*GiB, false, 1); got1 != -524288 {
		t.Fatalf("active=1 budget = %d, want -524288", got1)
	}
	if got2 := computeHeavySQLiteCacheKBFromBudgetWithConcurrency(8*GiB, false, 2); got2 != -262144 {
		t.Fatalf("active=2 budget = %d, want -262144", got2)
	}
	if got4 := computeHeavySQLiteCacheKBFromBudgetWithConcurrency(8*GiB, false, 4); got4 != -131072 {
		t.Fatalf("active=4 budget = %d, want -131072", got4)
	}
	if gotMany := computeHeavySQLiteCacheKBFromBudgetWithConcurrency(128*(1<<20), false, 8); gotMany != -32768 {
		t.Fatalf("many concurrent tasks floor = %d, want -32768 (32 MiB floor)", gotMany)
	}

	// Live atomic counter acquires, shares budget, and releases idempotently.
	before := activeHeavyCacheTasks.Load()
	b1, rel1 := AcquireHeavySQLiteCacheBudget()
	if got := activeHeavyCacheTasks.Load(); got != before+1 {
		rel1()
		t.Fatalf("active count after 1st acquire = %d, want %d", got, before+1)
	}
	b2, rel2 := AcquireHeavySQLiteCacheBudget()
	if got := activeHeavyCacheTasks.Load(); got != before+2 {
		rel2()
		rel1()
		t.Fatalf("active count after 2nd acquire = %d, want %d", got, before+2)
	}
	if b2 < b1 {
		rel2()
		rel1()
		t.Fatalf("2nd concurrent heavy budget %d must not exceed 1st %d (more negative = larger cache)", b2, b1)
	}
	// Double release must be idempotent and never underflow.
	rel2()
	rel2()
	rel1()
	rel1()
	if got := activeHeavyCacheTasks.Load(); got != before {
		t.Fatalf("active count after releases = %d, want %d", got, before)
	}
}
