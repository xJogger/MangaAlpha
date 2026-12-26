package database

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatsRollupLegacyUpgrade1BBackfillAndSecondReopenSkip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "legacy-rollup-upgrade.db")

	// 1. Seed a database then strip the rollup tables and triggers to simulate an old v4.2 DB on disk.
	seedStore, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open initial: %v", err)
	}
	if err := seedStore.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		seedStore.Close()
		t.Fatal(err)
	}
	insertCatalogSeries(t, seedStore, "lib1", "ser1", "Series 1", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, seedStore, "lib1", "ser2", "Series 2", []catalogBookTime{{}})
	r1aExec(t, seedStore, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
VALUES('ser1-book-a','v1',10,'[]',100,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('ser1-book-b','v1',12,'[]',200,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('ser2-book-a','v1',8,'[]',150,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	r1aExec(t, seedStore, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('ser1','ser1-book-a','v1','a.jpg','image/jpeg',300,400,4096,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('ser2','ser2-book-a','v1','b.jpg','image/jpeg',300,400,6144,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	r1aExec(t, seedStore, `
INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
VALUES('ser1-book-a','ser1',10000,500000,2,'2026-01-01T00:00:00Z'),
      ('ser2-book-a','ser2',25000,900000,3,'2026-01-01T00:00:00Z')`)
	r1aExec(t, seedStore, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES('r1','range','range/r1',1024,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('p1','page','page/p1',2048,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('p2','pdf-pages','pdf-pages/p2',3072,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	for _, trig := range statsRollupTriggers {
		r1aExec(t, seedStore, "DROP TRIGGER IF EXISTS "+trig.name)
	}
	r1aExec(t, seedStore, `DROP TABLE IF EXISTS global_stats_rollup`)
	r1aExec(t, seedStore, `DROP TABLE IF EXISTS cache_stats_rollup`)
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}

	// 2. First reopen: triggers 1B backfill and logs start, 4 per-table progress entries, complete, and skipped=false.
	var firstLogs bytes.Buffer
	firstLogger := slog.New(slog.NewTextHandler(&firstLogs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	reopened, err := OpenWithOptions(dbPath, OpenOptions{Logger: firstLogger})
	if err != nil {
		t.Fatalf("OpenWithOptions first upgrade: %v", err)
	}
	firstText := firstLogs.String()
	for _, want := range []string{
		`msg="database stats rollup backfill start"`,
		`msg="database stats rollup backfill progress" table=zip_indexes rows=3`,
		`msg="database stats rollup backfill progress" table=series_thumbnails rows=2`,
		`msg="database stats rollup backfill progress" table=book_download_stats rows=2`,
		`msg="database stats rollup backfill progress" table=cache_entries rows=3`,
		`msg="database stats rollup backfill complete"`,
		`step=backfill_stats_rollup skipped=false`,
	} {
		if !strings.Contains(firstText, want) {
			t.Fatalf("first upgrade logs missing %q:\n%s", want, firstText)
		}
	}

	gp, err := reopened.GlobalPerformance(ctx)
	if err != nil {
		reopened.Close()
		t.Fatal(err)
	}
	wantGP := GlobalPerformanceStats{
		IndexCount:         3,
		CoverCount:         2,
		DownloadBytes:      35000,
		DownloadDurationNs: 1400000,
		DownloadSamples:    5,
	}
	if gp != wantGP {
		reopened.Close()
		t.Fatalf("GlobalPerformance after backfill = %+v, want %+v", gp, wantGP)
	}
	cacheRollup, err := reopened.AdminCacheDBRollup(ctx)
	if err != nil {
		reopened.Close()
		t.Fatal(err)
	}
	wantCache := AdminCacheDBRollup{
		ArchiveIndexes: 3,
		ThumbFiles:     2,
		ThumbBytes:     10240,
		RangeFiles:     1,
		RangeBytes:     1024,
		PageFiles:      2,
		PageBytes:      5120,
	}
	if cacheRollup != wantCache {
		reopened.Close()
		t.Fatalf("AdminCacheDBRollup after backfill = %+v, want %+v", cacheRollup, wantCache)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Second reopen: initialized==1 skips backfill and logs skipped=true without backfill start.
	var secondLogs bytes.Buffer
	secondLogger := slog.New(slog.NewTextHandler(&secondLogs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	reopened2, err := OpenWithOptions(dbPath, OpenOptions{Logger: secondLogger})
	if err != nil {
		t.Fatalf("OpenWithOptions second reopen: %v", err)
	}
	defer reopened2.Close()
	secondText := secondLogs.String()
	if !strings.Contains(secondText, `step=backfill_stats_rollup skipped=true`) {
		t.Fatalf("second reopen logs missing skipped=true:\n%s", secondText)
	}
	if strings.Contains(secondText, `database stats rollup backfill start`) {
		t.Fatalf("second reopen must skip backfill:\n%s", secondText)
	}
}

func TestStatsRollupTriggersDriftRepairBulkModeCascadeUpsertAndClear(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "rollup-triggers.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	// Corrupt one trigger definition to verify full-SQL self-healing on reopen.
	r1aExec(t, store, `DROP TRIGGER fk115_rollup_zip_indexes_insert`)
	r1aExec(t, store, `CREATE TRIGGER fk115_rollup_zip_indexes_insert AFTER INSERT ON zip_indexes BEGIN UPDATE global_stats_rollup SET zip_index_count=zip_index_count+99 WHERE id=1; END`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var healedSQL string
	if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='fk115_rollup_zip_indexes_insert'`).Scan(&healedSQL); err != nil {
		t.Fatal(err)
	}
	if normalizeTriggerSQL(healedSQL) != normalizeTriggerSQL(statsRollupTriggers[0].sql) {
		t.Fatalf("drifted trigger was not self-healed: got %q, want %q", healedSQL, statsRollupTriggers[0].sql)
	}

	// Verify all 11 triggers exist and NONE contain bulk_mode guards.
	for _, trig := range statsRollupTriggers {
		var def string
		if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, trig.name).Scan(&def); err != nil {
			t.Fatalf("missing trigger %s: %v", trig.name, err)
		}
		if strings.Contains(strings.ToLower(def), "bulk_mode") {
			t.Fatalf("trigger %s must not guard on bulk_mode: %s", trig.name, def)
		}
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "libA", Name: "Lib A", RootCID: "libA", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "libB", Name: "Lib B", RootCID: "libB", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "libA", "sA", "Series A", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "libB", "sB", "Series B", []catalogBookTime{{}})

	// Mutations during bulk_mode=1 must still update rollups accurately.
	r1aExec(t, store, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`)
	if err := store.RecordArchiveIndexBuild(ctx, "sA-book-a", "v1", "[]", 5, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// ON CONFLICT DO UPDATE on zip_indexes must NOT double-increment zip_index_count.
	if err := store.RecordArchiveIndexBuild(ctx, "sA-book-a", "v2", "[]", 6, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, "sA-book-b", "v1", "[]", 5, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, "sB-book-a", "v1", "[]", 5, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('sA','sA-book-a','v1','a.jpg','image/jpeg',100,150,1000,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('sB','sB-book-a','v1','b.jpg','image/jpeg',100,150,2000,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	// ON CONFLICT DO UPDATE changing thumbnail size must keep thumb_count=2 and adjust thumb_bytes accurately.
	r1aExec(t, store, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('sA','sA-book-a','v2','a2.jpg','image/jpeg',100,150,3500,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')
ON CONFLICT(series_id) DO UPDATE SET source_version=excluded.source_version,path=excluded.path,size=excluded.size,updated_at=excluded.updated_at`)
	if err := store.RecordBookDownload(ctx, Book{ID: "sA-book-a"}, 500, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordBookDownload(ctx, Book{ID: "sA-book-a"}, 700, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordBookDownload(ctx, Book{ID: "sB-book-a"}, 300, 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// cache_entries INSERT + ON CONFLICT DO UPDATE (both same cache_type size update and cross-type switch).
	r1aExec(t, store, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES('k1','range','p/k1',100,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
      ('k2','page','p/k2',200,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES('k1','range','p/k1',450,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')
ON CONFLICT(cache_key) DO UPDATE SET size=excluded.size,last_access_at=excluded.last_access_at`)
	r1aExec(t, store, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES('k2','pdf-pages','p/k2',900,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')
ON CONFLICT(cache_key) DO UPDATE SET cache_type=excluded.cache_type,size=excluded.size,last_access_at=excluded.last_access_at`)
	r1aExec(t, store, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1 WHERE id=1`)

	gp, err := store.GlobalPerformance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gp.IndexCount != 3 || gp.CoverCount != 2 || gp.DownloadBytes != 1500 ||
		gp.DownloadDurationNs != int64(35*time.Millisecond) || gp.DownloadSamples != 3 {
		t.Fatalf("GlobalPerformance after bulk+upsert = %+v", gp)
	}
	cr, err := store.AdminCacheDBRollup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cr.ArchiveIndexes != 3 || cr.ThumbFiles != 2 || cr.ThumbBytes != 5500 ||
		cr.RangeFiles != 1 || cr.RangeBytes != 450 || cr.PageFiles != 1 || cr.PageBytes != 900 {
		t.Fatalf("AdminCacheDBRollup after bulk+upsert = %+v", cr)
	}

	// Foreign-key cascade via DeleteLibrary(libA) must precisely decrement all libA rows.
	if err := store.DeleteLibrary(ctx, "libA"); err != nil {
		t.Fatal(err)
	}
	gp, err = store.GlobalPerformance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gp.IndexCount != 1 || gp.CoverCount != 1 || gp.DownloadBytes != 300 ||
		gp.DownloadDurationNs != int64(5*time.Millisecond) || gp.DownloadSamples != 1 {
		t.Fatalf("GlobalPerformance after cascade DeleteLibrary(libA) = %+v", gp)
	}
	cr, err = store.AdminCacheDBRollup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cr.ArchiveIndexes != 1 || cr.ThumbFiles != 1 || cr.ThumbBytes != 2000 {
		t.Fatalf("AdminCacheDBRollup after cascade DeleteLibrary(libA) = %+v", cr)
	}

	// Explicit ClearArchiveIndexes double-insurance zeroing even if rollup drifted.
	r1aExec(t, store, `UPDATE global_stats_rollup SET zip_index_count=42 WHERE id=1`)
	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	gp, err = store.GlobalPerformance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gp.IndexCount != 0 {
		t.Fatalf("IndexCount after ClearArchiveIndexes = %d, want 0", gp.IndexCount)
	}
}

func TestGlobalPerformanceDegradesToPreviousSnapshotOnLockTimeout(t *testing.T) {
	ctx := t.Context()
	store := openR1AStore(t)
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib1", "s1", "Series 1", []catalogBookTime{{}})
	if err := store.RecordArchiveIndexBuild(ctx, "s1-book-a", "v1", "[]", 4, time.Millisecond); err != nil {
		t.Fatal(err)
	}

	// Prime cached snapshot.
	initial, err := store.GlobalPerformance(ctx)
	if err != nil || initial.IndexCount != 1 {
		t.Fatalf("initial GlobalPerformance = %+v, %v", initial, err)
	}

	// Force cache invalidation, then test caller cancellation still propagates ctx.Err().
	store.InvalidateGlobalPerformance()
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.GlobalPerformance(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled GlobalPerformance err = %v, want context.Canceled", err)
	}

	// Simulate SQLITE_BUSY / lock contention on a separate connection with zero busy_timeout
	// while caller ctx is still alive -> must degrade gracefully to prev.stats.
	busyDB, err := sql.Open("sqlite", SQLiteFileURI(store.Path(), "_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer busyDB.Close()
	busyStore := &Store{db: busyDB}
	busyStore.performance.entry.Store(&globalPerformanceEntry{version: 0, stats: initial})
	busyStore.performance.version.Store(1)

	// Hold an EXCLUSIVE lock on store.db so busyDB's query fails immediately with SQLITE_BUSY.
	lockConn, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close()
	if _, err := lockConn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = lockConn.ExecContext(context.Background(), `ROLLBACK`) }()

	degraded, err := busyStore.GlobalPerformance(ctx)
	if err != nil {
		t.Fatalf("expected graceful degradation to previous snapshot on lock error, got err=%v", err)
	}
	if degraded != initial {
		t.Fatalf("degraded GlobalPerformance = %+v, want %+v", degraded, initial)
	}
}

func TestShelfCachePinnedImmunityAgainst300OrdinaryWrites(t *testing.T) {
	t.Parallel()
	c := &storeShelfState{}
	rev1 := shelfRevision{catalog: 10, progress: 0}
	pinnedKeys := []struct {
		key string
		val any
	}{
		{"library-counts", map[string]int64{"lib1": 100}},
		{"counts|v=all:0", countsResult{series: 100, books: 500}},
		{"scrape-summary|v=all:0", "scrape-summary-val"},
		{"nsfw-series-count|v=all:0", int64(7)},
	}
	for _, pk := range pinnedKeys {
		if !isPinnedShelfCacheKey(pk.key) {
			t.Fatalf("expected %q to be recognized as pinned key", pk.key)
		}
		c.putItem(pk.key, rev1, pk.val)
	}

	// Flood ordinary shelf cache with 300 distinct list/page keys (> 256 max items).
	for i := range 300 {
		key := fmt.Sprintf(`series:["lastmodifieddate,desc","lib-%03d",36]|v=all:0`, i)
		if isPinnedShelfCacheKey(key) {
			t.Fatalf("ordinary key %q must not be pinned", key)
		}
		c.putItem(key, rev1, i)
	}
	if len(c.items) > shelfCacheMaxItems {
		t.Fatalf("ordinary items len = %d, exceeded cap %d", len(c.items), shelfCacheMaxItems)
	}

	// Every pinned summary key must still hit at rev1.
	for _, pk := range pinnedKeys {
		got, ok := c.getItem(pk.key, rev1)
		if !ok || got == nil {
			t.Fatalf("pinned key %q was evicted after 300 ordinary writes", pk.key)
		}
	}

	// Bumping catalog revision must miss stale pinned entries and prune them on next pinned put.
	rev2 := shelfRevision{catalog: 11, progress: 0}
	for _, pk := range pinnedKeys {
		if _, ok := c.getItem(pk.key, rev2); ok {
			t.Fatalf("stale pinned key %q unexpectedly hit on rev2", pk.key)
		}
	}
	c.putItem("library-counts", rev2, map[string]int64{"lib1": 101})
	if len(c.pinned) != 1 {
		t.Fatalf("expected stale pinned entries pruned on rev2 put, got len=%d", len(c.pinned))
	}

	// Safety cap maxPinnedItems must bound pinned map size.
	for i := range maxPinnedItems + 16 {
		c.putItem(fmt.Sprintf("counts|v=user-%03d", i), rev2, i)
	}
	if len(c.pinned) > maxPinnedItems {
		t.Fatalf("pinned len = %d, exceeded maxPinnedItems=%d", len(c.pinned), maxPinnedItems)
	}

	// clear() must empty both ordinary and pinned maps.
	c.clear()
	if len(c.items) != 0 || len(c.pinned) != 0 {
		t.Fatalf("clear() left items=%d pinned=%d", len(c.items), len(c.pinned))
	}
}
