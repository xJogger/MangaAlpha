package database

import (
	"testing"
	"time"
)

func TestFormatAndNormalizeBatchMillis(t *testing.T) {
	t.Parallel()

	if got := FormatBatchMillis(time.Time{}); got != "" {
		t.Fatalf("expected empty string for zero time, got %q", got)
	}

	locPlus8 := time.FixedZone("UTC+8", 8*3600)
	sample := time.Date(2026, 6, 11, 16, 30, 5, 123987654, locPlus8)
	if got := FormatBatchMillis(sample); got != "2026-06-11T08:30:05.123Z" {
		t.Fatalf("FormatBatchMillis = %q, want 2026-06-11T08:30:05.123Z", got)
	}

	fallback := time.Date(2026, 6, 12, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		raw      string
		fallback time.Time
		want     string
	}{
		{"already_canonical", "2026-06-11T08:30:05.123Z", fallback, "2026-06-11T08:30:05.123Z"},
		{"rfc3339_seconds", "2026-06-11T08:30:05Z", fallback, "2026-06-11T08:30:05.000Z"},
		{"rfc3339_nano_offset", "2026-06-11T16:30:05.456789+08:00", fallback, "2026-06-11T08:30:05.456Z"},
		{"sqlite_space_datetime", "2026-06-11 08:30:05", fallback, "2026-06-11T08:30:05.000Z"},
		{"sqlite_space_millis", "2026-06-11 08:30:05.789", fallback, "2026-06-11T08:30:05.789Z"},
		{"date_only", "2026-06-11", fallback, "2026-06-11T00:00:00.000Z"},
		{"empty_uses_fallback", "", fallback, "2026-06-12T00:00:00.000Z"},
		{"empty_zero_fallback", "", time.Time{}, ""},
		{"zero_time_uses_fallback", "0001-01-01T00:00:00Z", fallback, "2026-06-12T00:00:00.000Z"},
		{"unparseable_with_fallback", "2000", fallback, "2026-06-12T00:00:00.000Z"},
		{"unparseable_without_fallback", "2000", time.Time{}, "2000"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeStoredBatchMillis(tc.raw, tc.fallback); got != tc.want {
				t.Fatalf("NormalizeStoredBatchMillis(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSanitizeFileTime(t *testing.T) {
	t.Parallel()

	batchNow := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)

	invalid := []string{
		"",
		"not-a-time",
		"0001-01-01T00:00:00Z",
		"1969-12-31T23:59:59Z",
		"1970-01-01T00:00:00Z",
		"1970-12-31T23:59:59.999Z",
		"2026-06-12T12:00:01Z", // > batchNow + 24h
		"2030-01-01T00:00:00Z",
		"2099-12-31T23:59:59Z",
		"2026-06-11T12:00:00.000Z|2026-06-10T00:00:00.000Z",
	}
	for _, raw := range invalid {
		if got := SanitizeFileTimeString(raw, batchNow); got != "" {
			t.Fatalf("SanitizeFileTimeString(%q) = %q, want empty", raw, got)
		}
	}

	valid := []struct {
		raw  string
		want string
	}{
		{"1971-01-01T00:00:00Z", "1971-01-01T00:00:00.000Z"},
		{"2024-03-04T05:06:07Z", "2024-03-04T05:06:07.000Z"},
		{"2026-06-12T12:00:00Z", "2026-06-12T12:00:00.000Z"}, // exact +24h boundary allowed
		{"2026-06-11T20:00:00+08:00", "2026-06-11T12:00:00.000Z"},
	}
	for _, tc := range valid {
		if got := SanitizeFileTimeString(tc.raw, batchNow); got != tc.want {
			t.Fatalf("SanitizeFileTimeString(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBuildBookAndSeriesSortKeys(t *testing.T) {
	t.Parallel()

	batchNow := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)

	bookCre := BuildBookSortCreatedAt("2026-06-11T12:00:00Z", "2024-01-02T03:04:05Z", "2025-01-02T03:04:05Z", batchNow)
	if len(bookCre) != 49 || bookCre != "2026-06-11T12:00:00.000Z|2024-01-02T03:04:05.000Z" {
		t.Fatalf("unexpected BuildBookSortCreatedAt: %q (len=%d)", bookCre, len(bookCre))
	}

	// Dirty fileCreatedAt falls back to clean fileModifiedAt; dirty both falls back to batch time.
	bookCreDirty := BuildBookSortCreatedAt("2026-06-11T12:00:00Z", "1970-01-01T00:00:00Z", "2025-01-02T03:04:05Z", batchNow)
	if bookCreDirty != "2026-06-11T12:00:00.000Z|2025-01-02T03:04:05.000Z" {
		t.Fatalf("dirty fileCreatedAt should fall back to fileModifiedAt, got %q", bookCreDirty)
	}
	bookModFuture := BuildBookSortModifiedAt("2026-06-11T12:00:00Z", "2099-01-01T00:00:00Z", batchNow)
	if bookModFuture != "2026-06-11T12:00:00.000Z|2026-06-11T12:00:00.000Z" {
		t.Fatalf("future fileModifiedAt should fall back to batch time, got %q", bookModFuture)
	}

	// Same batch sorts strictly by file time; newer batch always beats older batch regardless of file time.
	sameBatchOlderFile := BuildSeriesSortCreatedAt("2026-06-11T12:00:00Z", "2022-01-01T00:00:00Z", "", "", batchNow)
	sameBatchNewerFile := BuildSeriesSortCreatedAt("2026-06-11T12:00:00Z", "2025-01-01T00:00:00Z", "", "", batchNow)
	newerBatchOldFile := BuildSeriesSortCreatedAt("2026-06-12T00:00:00Z", "2020-01-01T00:00:00Z", "", "", batchNow.Add(24*time.Hour))

	if !(sameBatchNewerFile > sameBatchOlderFile) {
		t.Fatalf("expected newer file time to win within same batch: %q vs %q", sameBatchNewerFile, sameBatchOlderFile)
	}
	if !(newerBatchOldFile > sameBatchNewerFile) {
		t.Fatalf("expected newer batch to beat older batch: %q vs %q", newerBatchOldFile, sameBatchNewerFile)
	}

	seriesMod := BuildSeriesSortModifiedAt("2026-06-11T12:00:00Z", "1970-01-01T00:00:00Z", "2023-07-08T09:10:11Z", batchNow)
	if len(seriesMod) != 49 || seriesMod != "2026-06-11T12:00:00.000Z|2023-07-08T09:10:11.000Z" {
		t.Fatalf("unexpected BuildSeriesSortModifiedAt: %q", seriesMod)
	}
}
