package diagnostics

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTelemetryMetricsRingBufferPercentilesAndCounters(t *testing.T) {
	t.Parallel()
	m := NewTelemetryMetrics()

	// Record 300 samples (wrapping past the 256-entry ring buffer):
	// oldest 44 samples (1..44) are overwritten; ring holds 45..300.
	for i := int64(1); i <= 300; i++ {
		m.RecordDurationMs(TelemetryBucketShelf, i)
	}
	// Unknown buckets and negative values are handled safely.
	m.RecordDurationMs("unknown_bucket", 999)
	m.RecordDuration(TelemetryBucketPageRead, -5*time.Millisecond)
	m.RecordDuration(TelemetryBucketPageRead, 15*time.Millisecond)
	m.RecordDuration(TelemetryBucketPageRead, 100*time.Millisecond)

	m.ObserveEvent(Event{
		Level:      LevelError,
		Component:  "http",
		Stage:      "db_query",
		Code:       "DATABASE_ERROR",
		Detail:     "database is locked",
		Meta:       map[string]any{"sqliteCode": 5},
		DurationMs: 0,
	})
	m.ObserveEvent(Event{
		Level:      LevelInfo,
		Component:  "scanner",
		Stage:      "scan_done",
		DurationMs: 420,
	})
	m.ObserveEvent(Event{
		Level:      LevelInfo,
		Component:  "extmeta",
		Stage:      "extmeta_scrape",
		DurationMs: 180,
	})

	snap := m.Snapshot()
	if snap.ErrorCount != 1 {
		t.Fatalf("ErrorCount = %d, want 1", snap.ErrorCount)
	}
	if snap.SQLiteBusyCount != 1 {
		t.Fatalf("SQLiteBusyCount = %d, want 1", snap.SQLiteBusyCount)
	}
	if len(snap.RouteLatencyMs) != telemetryBucketCount {
		t.Fatalf("RouteLatencyMs buckets = %d, want %d", len(snap.RouteLatencyMs), telemetryBucketCount)
	}
	shelf := snap.RouteLatencyMs[TelemetryBucketShelf]
	if shelf.Count != 300 {
		t.Fatalf("shelf.Count = %d, want 300", shelf.Count)
	}
	// Ring holds 45..300 (256 values):
	// P50 = 128th element = 44 + 128 = 172
	// P95 = ceil(0.95*256)=244th element = 44 + 244 = 288
	// P99 = ceil(0.99*256)=254th element = 44 + 254 = 298
	if shelf.P50 != 172 || shelf.P95 != 288 || shelf.P99 != 298 {
		t.Fatalf("shelf percentiles = (p50=%d p95=%d p99=%d), want (172, 288, 298)", shelf.P50, shelf.P95, shelf.P99)
	}

	pageRead := snap.RouteLatencyMs[TelemetryBucketPageRead]
	if pageRead.Count != 3 || pageRead.P50 != 15 || pageRead.P99 != 100 {
		t.Fatalf("page_read = %+v, want count=3 p50=15 p99=100", pageRead)
	}
	if snap.RouteLatencyMs[TelemetryBucketScan].Count != 1 || snap.RouteLatencyMs[TelemetryBucketScan].P50 != 420 {
		t.Fatalf("scan bucket = %+v, want count=1 p50=420", snap.RouteLatencyMs[TelemetryBucketScan])
	}
	if snap.RouteLatencyMs[TelemetryBucketScrape].Count != 1 || snap.RouteLatencyMs[TelemetryBucketScrape].P50 != 180 {
		t.Fatalf("scrape bucket = %+v, want count=1 p50=180", snap.RouteLatencyMs[TelemetryBucketScrape])
	}
}

func TestTelemetryMetricsConcurrentAccessRaceFree(t *testing.T) {
	t.Parallel()
	m := NewTelemetryMetrics()
	var wg sync.WaitGroup
	buckets := []string{
		TelemetryBucketShelf,
		TelemetryBucketFTSSearch,
		TelemetryBucketScan,
		TelemetryBucketScrape,
		TelemetryBucketCover,
		TelemetryBucketPageRead,
	}
	for _, b := range buckets {
		bucket := b
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int64(0); i < 400; i++ {
				m.RecordDurationMs(bucket, i%75)
				if i%50 == 0 {
					m.RecordError()
					m.RecordSQLiteBusy()
					_ = m.Snapshot()
				}
			}
		}()
	}
	wg.Wait()

	snap := m.Snapshot()
	for _, b := range buckets {
		if snap.RouteLatencyMs[b].Count != 400 {
			t.Fatalf("bucket %s count = %d, want 400", b, snap.RouteLatencyMs[b].Count)
		}
	}
	if snap.ErrorCount != 48 || snap.SQLiteBusyCount != 48 {
		t.Fatalf("counters = (err=%d busy=%d), want (48, 48)", snap.ErrorCount, snap.SQLiteBusyCount)
	}
}

func TestRecorderExportSanitizedAndMetricsWiring(t *testing.T) {
	t.Parallel()
	rec, err := New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	rec.Record(Event{
		Level:     LevelError,
		Component: "http",
		Stage:     "db_query",
		Code:      "DATABASE_ERROR",
		Detail:    "open /home/alice/manga/vol1.cbz failed from 192.168.1.99 token=secret_abc123 MAFB-234567-89ABCD-EFGHJK-MNPQRS",
		Meta:      map[string]any{"sqliteCode": 5},
	})

	exported := rec.ExportSanitized(100)
	for _, forbidden := range []string{"/home/alice/manga/vol1.cbz", "192.168.1.99", "secret_abc123", "MAFB-234567"} {
		if strings.Contains(exported, forbidden) {
			t.Fatalf("ExportSanitized leaked %q in:\n%s", forbidden, exported)
		}
	}
	snap := rec.Metrics().Snapshot()
	if snap.ErrorCount != 1 || snap.SQLiteBusyCount != 1 {
		t.Fatalf("recorder metrics = %+v, want errorCount=1 sqliteBusyCount=1", snap)
	}
}
