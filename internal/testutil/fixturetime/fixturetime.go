package fixturetime

import (
	"os"
	"testing"
	"time"
)

var (
	baseTimestamp = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	// Deterministic non-zero sub-millisecond nanosecond offsets guaranteed
	// never to equal millisecond truncation (ns % 1_000_000 != 0).
	subSecondNanos = [...]int{
		184920311,
		703419827,
		59182736,
		912345678,
		437819205,
	}
)

// NanosecondTimestamp returns a deterministic RFC3339Nano UTC timestamp with
// non-zero sub-millisecond nanoseconds so test fixtures exercise real-world
// nanosecond filesystem precision rather than whole-second timestamps.
func NanosecondTimestamp(index int) string {
	slot := index % len(subSecondNanos)
	if slot < 0 {
		slot += len(subSecondNanos)
	}
	ts := baseTimestamp.
		Add(time.Duration(index)*time.Second + time.Duration(subSecondNanos[slot])*time.Nanosecond).
		UTC()
	return ts.Format(time.RFC3339Nano)
}

// ApplyRealisticFileMtime sets filePath's access and modification times to
// NanosecondTimestamp(index) and returns the resulting UTC modification time
// reported by os.Stat.
func ApplyRealisticFileMtime(tb testing.TB, filePath string, index int) time.Time {
	tb.Helper()
	ts, err := time.Parse(time.RFC3339Nano, NanosecondTimestamp(index))
	if err != nil {
		tb.Fatalf("fixturetime: parse timestamp for index %d: %v", index, err)
	}
	if err := os.Chtimes(filePath, ts, ts); err != nil {
		tb.Fatalf("fixturetime: chtimes %s: %v", filePath, err)
	}
	fi, err := os.Stat(filePath)
	if err != nil {
		tb.Fatalf("fixturetime: stat %s: %v", filePath, err)
	}
	return fi.ModTime().UTC()
}
