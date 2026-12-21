package diagnostics

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Canonical route latency buckets exported in sanitized telemetry summaries.
	TelemetryBucketShelf     = "shelf"
	TelemetryBucketFTSSearch = "fts_search"
	TelemetryBucketScan      = "scan"
	TelemetryBucketScrape    = "scrape"
	TelemetryBucketCover     = "cover"
	TelemetryBucketPageRead  = "page_read"

	telemetryRingSize    = 256
	telemetryBucketCount = 6
)

var telemetryBucketNames = [telemetryBucketCount]string{
	TelemetryBucketShelf,
	TelemetryBucketFTSSearch,
	TelemetryBucketScan,
	TelemetryBucketScrape,
	TelemetryBucketCover,
	TelemetryBucketPageRead,
}

func telemetryBucketIndex(name string) int {
	switch name {
	case TelemetryBucketShelf:
		return 0
	case TelemetryBucketFTSSearch:
		return 1
	case TelemetryBucketScan:
		return 2
	case TelemetryBucketScrape:
		return 3
	case TelemetryBucketCover:
		return 4
	case TelemetryBucketPageRead:
		return 5
	default:
		return -1
	}
}

type latencyRingBucket struct {
	mu         sync.Mutex
	samples    [telemetryRingSize]int64
	writeIdx   int
	filled     int
	totalCount uint64
	_          [40]byte // isolate hot buckets onto distinct cache lines
}

// RouteLatencyBucket holds bounded percentile statistics (in milliseconds) for one route category.
type RouteLatencyBucket struct {
	Count uint64 `json:"count"`
	P50   int64  `json:"p50"`
	P95   int64  `json:"p95"`
	P99   int64  `json:"p99"`
}

// TelemetryMetricsSnapshot is a point-in-time sanitized performance snapshot.
type TelemetryMetricsSnapshot struct {
	RouteLatencyMs  map[string]RouteLatencyBucket `json:"routeLatencyMs"`
	SQLiteBusyCount int64                         `json:"sqliteBusyCount"`
	ErrorCount      int64                         `json:"errorCount"`
}

// TelemetryMetrics collects bounded per-bucket latency ring samples and error/busy counters
// using per-bucket sharded mutexes and lock-free atomics to avoid global lock contention
// on shelf/page hot paths (RecordDuration/RecordDurationMs write into fixed ring buffers
// without heap allocations; Snapshot allocates a small map when summarizing percentiles).
type TelemetryMetrics struct {
	buckets         [telemetryBucketCount]latencyRingBucket
	sqliteBusyCount atomic.Int64
	errorCount      atomic.Int64
}

// NewTelemetryMetrics constructs an initialized lightweight telemetry metrics collector.
func NewTelemetryMetrics() *TelemetryMetrics {
	return &TelemetryMetrics{}
}

// RecordDuration records a single duration sample into the named allow-listed bucket.
// Unknown bucket names are silently ignored.
func (m *TelemetryMetrics) RecordDuration(bucket string, d time.Duration) {
	if m == nil {
		return
	}
	m.RecordDurationMs(bucket, d.Milliseconds())
}

// RecordDurationMs records a single millisecond latency sample into the named allow-listed bucket.
func (m *TelemetryMetrics) RecordDurationMs(bucket string, ms int64) {
	if m == nil {
		return
	}
	idx := telemetryBucketIndex(bucket)
	if idx < 0 {
		return
	}
	if ms < 0 {
		ms = 0
	}
	b := &m.buckets[idx]
	b.mu.Lock()
	b.samples[b.writeIdx] = ms
	b.writeIdx = (b.writeIdx + 1) & (telemetryRingSize - 1)
	if b.filled < telemetryRingSize {
		b.filled++
	}
	b.totalCount++
	b.mu.Unlock()
}

// RecordSQLiteBusy increments the lock-free SQLite busy/locked counter.
func (m *TelemetryMetrics) RecordSQLiteBusy() {
	if m == nil {
		return
	}
	m.sqliteBusyCount.Add(1)
}

// RecordError increments the lock-free error counter.
func (m *TelemetryMetrics) RecordError() {
	if m == nil {
		return
	}
	m.errorCount.Add(1)
}

// ObserveEvent updates error/busy counters and background scan/scrape latency buckets
// from a normalized diagnostic event.
func (m *TelemetryMetrics) ObserveEvent(ev Event) {
	if m == nil {
		return
	}
	if ev.Level == LevelError {
		m.RecordError()
	}
	if isSQLiteBusyEvent(ev) {
		m.RecordSQLiteBusy()
	}
	if ev.DurationMs > 0 {
		switch ev.Stage {
		case "scan_done":
			m.RecordDurationMs(TelemetryBucketScan, ev.DurationMs)
		case "extmeta_scrape":
			m.RecordDurationMs(TelemetryBucketScrape, ev.DurationMs)
		}
	}
}

func isSQLiteBusyEvent(ev Event) bool {
	if ev.Meta != nil {
		switch v := ev.Meta["sqliteCode"].(type) {
		case int:
			if v == 5 || v == 6 {
				return true
			}
		case int32:
			if v == 5 || v == 6 {
				return true
			}
		case int64:
			if v == 5 || v == 6 {
				return true
			}
		case float64:
			if v == 5 || v == 6 {
				return true
			}
		case string:
			u := strings.ToUpper(strings.TrimSpace(v))
			if u == "5" || u == "6" || strings.Contains(u, "SQLITE_BUSY") || strings.Contains(u, "SQLITE_LOCKED") {
				return true
			}
		}
	}
	if ev.Code == "SQLITE_BUSY" || ev.Code == "SQLITE_LOCKED" {
		return true
	}
	if ev.Detail != "" {
		lower := strings.ToLower(ev.Detail)
		if strings.Contains(lower, "database is locked") || strings.Contains(lower, "sqlite_busy") {
			return true
		}
	}
	return false
}

// Snapshot computes P50/P95/P99 latency summaries across all canonical buckets
// without holding bucket locks during sorting.
func (m *TelemetryMetrics) Snapshot() TelemetryMetricsSnapshot {
	out := TelemetryMetricsSnapshot{
		RouteLatencyMs: make(map[string]RouteLatencyBucket, telemetryBucketCount),
	}
	if m == nil {
		for _, name := range telemetryBucketNames {
			out.RouteLatencyMs[name] = RouteLatencyBucket{}
		}
		return out
	}
	out.SQLiteBusyCount = m.sqliteBusyCount.Load()
	out.ErrorCount = m.errorCount.Load()

	var scratch [telemetryRingSize]int64
	for i, name := range telemetryBucketNames {
		b := &m.buckets[i]
		b.mu.Lock()
		n := b.filled
		total := b.totalCount
		copy(scratch[:n], b.samples[:n])
		b.mu.Unlock()

		if n == 0 {
			out.RouteLatencyMs[name] = RouteLatencyBucket{Count: total}
			continue
		}
		vals := scratch[:n]
		slices.Sort(vals)
		out.RouteLatencyMs[name] = RouteLatencyBucket{
			Count: total,
			P50:   nearestRankPercentile(vals, 50),
			P95:   nearestRankPercentile(vals, 95),
			P99:   nearestRankPercentile(vals, 99),
		}
	}
	return out
}

func nearestRankPercentile(sorted []int64, pct int) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := (pct*n+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}
