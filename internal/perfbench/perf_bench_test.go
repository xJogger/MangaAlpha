package perfbench

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

var adminStatusRollups, adminCacheRollups atomic.Int64

func countAdminRollups(_ *libc.TLS, event uint32, _, _, detail uintptr) int32 {
	if event == sqlite.SQLITE_TRACE_STMT {
		query := strings.TrimSpace(libc.GoString(detail))
		switch {
		case strings.Contains(query, "FROM global_stats_rollup") && strings.Contains(query, "dl_samples"):
			adminStatusRollups.Add(1)
		case strings.Contains(query, "FROM global_stats_rollup") && strings.Contains(query, "FROM cache_stats_rollup"):
			adminCacheRollups.Add(1)
		}
	}
	return 0
}

func checkAdminColdResets(t *testing.T, dir string, m Manifest) {
	t.Helper()
	ctx := t.Context()
	b, closeServer, err := openBenchServer(ctx, dir, m)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()

	// Pin the pool to one instrumented SQLite connection for the whole test.
	db := b.store.DB()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(raw any) error {
		// The modernc driver exposes the connection via Raw but has no trace wrapper.
		driverConn := reflect.ValueOf(raw).Elem()
		handle, tlsField := driverConn.FieldByName("db"), driverConn.FieldByName("tls")
		if !handle.IsValid() || handle.Kind() != reflect.Uintptr ||
			!tlsField.IsValid() || tlsField.Type() != reflect.TypeFor[*libc.TLS]() {
			return fmt.Errorf("modernc SQLite connection layout changed")
		}
		callback := countAdminRollups
		p := *(*uintptr)(unsafe.Pointer(&callback))
		tls := (*libc.TLS)(tlsField.UnsafePointer())
		if rc := sqlite.Xsqlite3_trace_v2(tls, uintptr(handle.Uint()), sqlite.SQLITE_TRACE_STMT, p, 0); rc != sqlite.SQLITE_OK {
			return fmt.Errorf("sqlite3_trace_v2 returned %d", rc)
		}
		return nil
	})
	if closeErr := conn.Close(); err != nil || closeErr != nil {
		t.Fatalf("set up SQL tracing: %v, close connection: %v", err, closeErr)
	}

	for _, c := range httpCases(m.Slots) {
		if c.scenario != "admin" || (c.name != "status" && c.name != "cache") {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			rollups := &adminStatusRollups
			if c.name == "cache" {
				rollups = &adminCacheRollups
			}
			path := c.paths[0]
			for round := 1; round <= 3; round++ {
				before := rollups.Load()
				if err := b.reset(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				getFixture(t, b, path, false, http.StatusOK)
				if got := rollups.Load() - before; got != 1 {
					t.Fatalf("cold round %d executed %d SQL aggregates, want 1", round, got)
				}
				getFixture(t, b, path, false, http.StatusOK)
				if got := rollups.Load() - before - 1; got != 0 {
					t.Fatalf("warm request in round %d executed %d SQL aggregates, want 0", round, got)
				}
			}
		})
	}
}

func checkAdminHTTPCases(t *testing.T, server *benchServer, slots Slots) {
	t.Helper()
	for _, c := range httpCases(slots) {
		if c.scenario != "admin" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			getFixture(t, server, c.paths[0], true, http.StatusForbidden)
			for _, cold := range []bool{true, false} {
				const rounds = 2
				samples, err := measureRounds(t.Context(), server, c, cold, rounds)
				if err != nil {
					t.Fatal(err)
				}
				result, failures := summarize(c, false, cold, samples)
				if want := rounds * len(c.paths); failures != 0 || result.StatusCodes[http.StatusOK] != want {
					t.Fatalf("%s responses: %v, want HTTP 200 × %d", result.CacheState, result.StatusCodes, want)
				}
			}
		})
	}
}

func BenchmarkPerf(b *testing.B) {
	scale := os.Getenv("FK115_PERF_SCALE")
	dir := filepath.Join(b.TempDir(), "fixture")
	m, err := Generate(b.Context(), Options{Scale: scale, Seed: DefaultSeed, OutDir: dir})
	if err != nil {
		b.Fatal(err)
	}
	server, closeServer, err := openBenchServer(b.Context(), dir, m)
	if err != nil {
		b.Fatal(err)
	}
	defer closeServer()
	cases := httpCases(m.Slots)
	for _, scenario := range []string{"admin", "library", "series", "book", "reading"} {
		b.Run(scenario, func(b *testing.B) {
			for _, c := range cases {
				if c.scenario != scenario {
					continue
				}
				benchmarkHTTPCase(b, server, c, false)
				if c.kind == archiveIndex || c.scenario == "admin" || c.scenario == "library" {
					benchmarkHTTPCase(b, server, c, true)
				}
			}
		})
	}
}

func benchmarkHTTPCase(b *testing.B, server *benchServer, c httpCase, cold bool) {
	name := c.name
	if cold {
		name += "-cold"
	} else if c.kind == archiveIndex {
		name += "-hot"
	}
	b.Run(name, func(b *testing.B) {
		if !cold {
			for _, path := range c.paths {
				r, err := server.measure(b.Context(), c, path)
				if err != nil || r.unexpected {
					b.Fatalf("warmup %s: HTTP %d, %v", path, r.status, err)
				}
			}
		}
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			if cold {
				b.StopTimer()
				if err := server.reset(b.Context(), c); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
			path := c.paths[i%len(c.paths)]
			r, err := server.measure(b.Context(), c, path)
			if err != nil || r.unexpected {
				b.Fatalf("measure %s: HTTP %d, %v", path, r.status, err)
			}
			i++
		}
	})
}

func perfBenchSQLiteCacheMisses(t *testing.T, db *sql.DB) int32 {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var misses int32
	err = conn.Raw(func(raw any) error {
		driverConn := reflect.ValueOf(raw)
		if driverConn.Kind() != reflect.Pointer || driverConn.IsNil() {
			return fmt.Errorf("unexpected modernc SQLite connection type %T", raw)
		}
		driverConn = driverConn.Elem()
		handle, tlsField := driverConn.FieldByName("db"), driverConn.FieldByName("tls")
		if !handle.IsValid() || handle.Kind() != reflect.Uintptr ||
			!tlsField.IsValid() || tlsField.Type() != reflect.TypeFor[*libc.TLS]() {
			return fmt.Errorf("modernc SQLite connection layout changed")
		}
		tls := (*libc.TLS)(tlsField.UnsafePointer())
		counters := tls.Alloc(8)
		defer tls.Free(8)
		if rc := sqlite.Xsqlite3_db_status(tls, uintptr(handle.Uint()), sqlite.SQLITE_DBSTATUS_CACHE_MISS,
			counters, counters+4, 0); rc != sqlite.SQLITE_OK {
			return fmt.Errorf("sqlite3_db_status returned %d", rc)
		}
		misses = int32(binary.NativeEndian.Uint32(libc.GoBytes(counters, 4)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return misses
}

func TestPerfSimulatedHDDPageBudgetAndBangumiStatsZeroDisk(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "hdd-gate")
	m, err := Generate(ctx, Options{Scale: "smoke", Seed: DefaultSeed, OutDir: dir, Analyze: true})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 5 Bangumi cover files so BangumiStats exercises a non-empty directory.
	bgmDir := filepath.Join(dir, m.DataDir, "thumbnails", "bangumi")
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var wantBgmBytes int64
	for i := 1; i <= 5; i++ {
		payload := strings.Repeat("J", 2048*i)
		wantBgmBytes += int64(len(payload))
		if err := os.WriteFile(filepath.Join(bgmDir, fmt.Sprintf("bgm_%d.jpg", 7000+i)), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	b, closeServer, err := openBenchServer(ctx, dir, m)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()

	// Verify catalog books carry realistic ~170-byte deterministic long IDs.
	minBookIDLen := scalar[int](t, b.store.DB(), `SELECT min(length(id)) FROM books WHERE library_id IN (?,?,?,?)`,
		mainLibrary, secondLibrary, vaultLibrary, unionLibrary)
	if minBookIDLen < 165 {
		t.Fatalf("catalog books min(length(id)) = %d, want >= 165 (~170B long ID profile)", minBookIDLen)
	}

	// Pin SQLite to a single connection so PRAGMA shrink_memory + SQLITE_DBSTATUS_CACHE_MISS
	// deterministically measure cold physical page reads per route.
	db := b.store.DB()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	measureColdPath := func(t *testing.T, resetCase *httpCase, invalidateOnlyPerf bool, path string, reader bool) int32 {
		t.Helper()
		if resetCase != nil {
			if err := b.reset(ctx, *resetCase); err != nil {
				t.Fatal(err)
			}
		} else if invalidateOnlyPerf {
			b.store.InvalidateGlobalPerformance()
			b.server.InvalidateAdminCacheUsage()
		}
		if _, err := db.ExecContext(ctx, `PRAGMA shrink_memory`); err != nil {
			t.Fatal(err)
		}
		var schemaCount int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&schemaCount); err != nil {
			t.Fatal(err)
		}
		before := perfBenchSQLiteCacheMisses(t, db)
		getFixture(t, b, path, reader, http.StatusOK)
		return perfBenchSQLiteCacheMisses(t, db) - before
	}

	// Deterministic cold page-miss budgets at ~170B long book IDs (simulatedHDDMs = misses * 5ms).
	const (
		adminAndDetailMaxMisses = 50
		heavyRichDetailMax      = 90
		adminColdShelfMaxMisses = 100
		libraryListMaxMisses    = 220
	)

	// 1. Prime pinned shelfCache summaries once (simulating WarmShelf + pinned shelfCache),
	//    then invalidate GlobalPerformance/adminCacheUsage and wipe SQLite page cache:
	//    every admin route must stay strictly <= 50 misses (<= 250ms simulated HDD).
	getFixture(t, b, "/admin/api/status", false, http.StatusOK)
	t.Run("admin/status-pinned-shelf-cold-rollup", func(t *testing.T) {
		misses := measureColdPath(t, nil, true, "/admin/api/status", false)
		t.Logf("cold admin/status (pinned shelfCache + cold GlobalPerformance): misses=%d simulatedHDDMs=%dms (budget<=%d)",
			misses, misses*5, adminAndDetailMaxMisses)
		if misses > adminAndDetailMaxMisses {
			t.Fatalf("cold admin/status exceeded budget: misses=%d (simulatedHDDMs=%dms), want <= %d",
				misses, misses*5, adminAndDetailMaxMisses)
		}
	})

	// 2. Direct Komga book & series detail routes with 100% cold SQLite page cache (<= 50 misses).
	for _, tc := range []struct {
		name, path string
	}{
		{"komga-series-big", "/api/v1/series/" + m.Slots.BigSeriesID},
		{"komga-series-median", "/api/v1/series/" + m.Slots.MedianSeriesID},
		{"komga-series-union", "/api/v1/series/" + m.Slots.UnionSeriesID},
		{"komga-book-first", "/api/v1/books/" + m.Slots.FirstBookID},
		{"komga-book-middle", "/api/v1/books/" + m.Slots.MidBookID},
		{"komga-book-last", "/api/v1/books/" + m.Slots.LastBookID},
		{"komga-book-union", "/api/v1/books/" + m.Slots.UnionBookID},
	} {
		t.Run("detail/"+tc.name, func(t *testing.T) {
			misses := measureColdPath(t, nil, false, tc.path, false)
			t.Logf("cold detail/%s (%s): misses=%d simulatedHDDMs=%dms (budget<=%d)",
				tc.name, tc.path, misses, misses*5, adminAndDetailMaxMisses)
			if misses > adminAndDetailMaxMisses {
				t.Fatalf("cold detail/%s exceeded page-miss budget: misses=%d (simulatedHDDMs=%dms), want <= %d",
					tc.name, misses, misses*5, adminAndDetailMaxMisses)
			}
		})
	}

	// 3. Full suite of admin / book / series / library read-only routes from httpCases.
	checked := 0
	for _, c := range httpCases(m.Slots) {
		if c.scenario != "admin" && c.scenario != "book" && c.scenario != "series" && c.scenario != "library" {
			continue
		}
		if c.scenario == "library" && c.name == "home" {
			continue // Static SPA HTML shell hits no catalog SQL.
		}
		checked++
		t.Run(c.scenario+"/"+c.name, func(t *testing.T) {
			cCopy := c
			misses := measureColdPath(t, &cCopy, false, c.paths[0], c.reader)
			simulatedHDDMs := misses * 5
			limit := int32(adminAndDetailMaxMisses)
			switch {
			case c.scenario == "library":
				limit = libraryListMaxMisses
			case c.scenario == "admin" && c.name == "status":
				// Full-cold shelf_revision reset recomputes Counts/ScrapeSummary (GlobalPerformance itself is 1 page).
				limit = adminColdShelfMaxMisses
			case (c.scenario == "series" && (c.name == "big-detail" || c.name == "big-books-only" || c.name == "monster-detail" || c.name == "monster-books-only" || c.name == "oneshot-detail")) ||
				(c.scenario == "book" && (c.name == "first-detail" || c.name == "middle-detail" || c.name == "last-detail" || c.name == "union-detail")):
				// 60-volume long-ID rich detail pages or single-book encrypted-index JSON overflow reads.
				limit = heavyRichDetailMax
			}
			t.Logf("cold %s/%s (%s): misses=%d simulatedHDDMs=%dms (budget<=%d)",
				c.scenario, c.name, c.paths[0], misses, simulatedHDDMs, limit)
			if misses > limit {
				t.Fatalf("cold %s/%s exceeded page-miss budget: misses=%d (simulatedHDDMs=%dms), want <= %d",
					c.scenario, c.name, misses, simulatedHDDMs, limit)
			}
		})
	}
	if checked < 20 {
		t.Fatalf("expected >= 20 read-only routes checked, got %d", checked)
	}

	// Verify second BangumiStats call performs zero disk ReadDir/Stat (even when bgmDir is temporarily moved away).
	st1, err := b.thumbs.BangumiStats(ctx)
	if err != nil {
		t.Fatalf("first BangumiStats: %v", err)
	}
	if st1.Files != 5 || st1.Bytes != wantBgmBytes {
		t.Fatalf("first BangumiStats = %+v, want files=5 bytes=%d", st1, wantBgmBytes)
	}
	movedDir := bgmDir + ".moved"
	if err := os.Rename(bgmDir, movedDir); err != nil {
		t.Fatalf("rename bgmDir: %v", err)
	}
	st2, err := b.thumbs.BangumiStats(ctx)
	restoreErr := os.Rename(movedDir, bgmDir)
	if restoreErr != nil {
		t.Fatalf("restore bgmDir: %v", restoreErr)
	}
	if err != nil {
		t.Fatalf("second BangumiStats failed when disk dir moved: %v", err)
	}
	if st2 != st1 {
		t.Fatalf("second BangumiStats = %+v, want cached %+v", st2, st1)
	}
}
