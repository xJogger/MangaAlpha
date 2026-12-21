package fixturetime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNanosecondTimestampDeterministicAndSubMillisecond(t *testing.T) {
	var prev time.Time
	for i := -3; i < 12; i++ {
		raw := NanosecondTimestamp(i)
		if again := NanosecondTimestamp(i); again != raw {
			t.Fatalf("NanosecondTimestamp(%d) not deterministic: %q vs %q", i, raw, again)
		}
		parsed, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t.Fatalf("parse NanosecondTimestamp(%d) %q: %v", i, raw, err)
		}
		if parsed.Location() != time.UTC {
			t.Fatalf("NanosecondTimestamp(%d) location = %v, want UTC", i, parsed.Location())
		}
		if parsed.Nanosecond()%1_000_000 == 0 {
			t.Fatalf("NanosecondTimestamp(%d) = %q has zero sub-millisecond part", i, raw)
		}
		msTrunc := parsed.UTC().Format("2006-01-02T15:04:05.000Z")
		if raw == msTrunc {
			t.Fatalf("NanosecondTimestamp(%d) = %q must never match millisecond truncation %q", i, raw, msTrunc)
		}
		if i > -3 && !parsed.After(prev) {
			t.Fatalf("NanosecondTimestamp(%d) = %v not strictly after previous %v", i, parsed, prev)
		}
		prev = parsed
	}
}

func TestApplyRealisticFileMtime(t *testing.T) {
	target := filepath.Join(t.TempDir(), "sample.cbz")
	if err := os.WriteFile(target, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ApplyRealisticFileMtime(t, target, 0)
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	wantStat := fi.ModTime().UTC()
	if !got.Equal(wantStat) {
		t.Fatalf("ApplyRealisticFileMtime returned %v, os.Stat returned %v", got, wantStat)
	}
	wantTarget, err := time.Parse(time.RFC3339Nano, NanosecondTimestamp(0))
	if err != nil {
		t.Fatal(err)
	}
	// Filesystems may truncate precision (e.g., to microseconds or seconds on coarse FS),
	// so verify seconds always match and nanosecond delta is strictly < 1s.
	if got.Truncate(time.Second) != wantTarget.Truncate(time.Second) {
		t.Fatalf("mtime second mismatch: got=%v want=%v", got, wantTarget)
	}
}
