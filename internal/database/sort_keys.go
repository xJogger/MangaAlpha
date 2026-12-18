package database

import (
	"strings"
	"time"
)

const (
	batchMillisLayout     = "2006-01-02T15:04:05.000Z"
	maxFutureFileSkew     = 24 * time.Hour
	minValidFileTimeYear  = 1971
	sortKeyPipeSeparator  = "|"
	canonicalBatchTimeLen = len(batchMillisLayout)
)

var flexibleTimestampLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05-07:00",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05 -0700 MST",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

// FormatBatchMillis formats t as a fixed 24-character UTC millisecond timestamp
// ("2006-01-02T15:04:05.000Z"). Zero times return "".
func FormatBatchMillis(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(batchMillisLayout)
}

func isCanonicalBatchMillis(s string) bool {
	if len(s) != canonicalBatchTimeLen {
		return false
	}
	if s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' || s[19] != '.' || s[23] != 'Z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 4, 7, 10, 13, 16, 19, 23:
			continue
		default:
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
	}
	return true
}

func parseFlexibleTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, sortKeyPipeSeparator) {
		return time.Time{}, false
	}
	if isCanonicalBatchMillis(s) {
		t, err := time.Parse(batchMillisLayout, s)
		if err == nil {
			return t.UTC(), true
		}
		return time.Time{}, false
	}
	for _, layout := range flexibleTimestampLayouts {
		t, err := time.Parse(layout, s)
		if err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// NormalizeStoredBatchMillis normalizes historical stored timestamps (20-char
// RFC3339, 30-char RFC3339Nano, timezone offsets, SQLite space-separated dates)
// into a fixed 24-character UTC millisecond string. If raw is empty or
// unparseable, fallback is used when non-zero; otherwise an unparseable non-empty
// raw value is preserved verbatim.
func NormalizeStoredBatchMillis(raw string, fallback time.Time) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return FormatBatchMillis(fallback)
	}
	if isCanonicalBatchMillis(s) {
		if t, err := time.Parse(batchMillisLayout, s); err == nil && !t.IsZero() {
			return s
		}
	}
	if t, ok := parseFlexibleTimestamp(s); ok && !t.IsZero() {
		return FormatBatchMillis(t)
	}
	if !fallback.IsZero() {
		return FormatBatchMillis(fallback)
	}
	return s
}

// SanitizeFileTime validates a filesystem/remote file timestamp against zero,
// pre-1971 epoch garbage (e.g. 0001-01-01, 1969-12-31, 1970-01-01), and absurd
// future clocks (> batchNow + 24h). Valid times are formatted as fixed 24-char
// UTC milliseconds; invalid times return "".
func SanitizeFileTime(t time.Time, batchNow time.Time) string {
	if t.IsZero() {
		return ""
	}
	u := t.UTC()
	if u.Year() < minValidFileTimeYear {
		return ""
	}
	ref := batchNow.UTC()
	if ref.IsZero() {
		ref = time.Now().UTC()
	}
	if u.After(ref.Add(maxFutureFileSkew)) {
		return ""
	}
	return FormatBatchMillis(u)
}

// SanitizeFileTimeString parses and validates a stored file timestamp string
// using SanitizeFileTime.
func SanitizeFileTimeString(raw string, batchNow time.Time) string {
	t, ok := parseFlexibleTimestamp(raw)
	if !ok {
		return ""
	}
	return SanitizeFileTime(t, batchNow)
}

func resolveSanitizeRef(batchFallback time.Time, primary string) time.Time {
	ref := batchFallback.UTC()
	if pt, ok := parseFlexibleTimestamp(primary); ok && !pt.IsZero() {
		if ref.IsZero() || pt.After(ref) {
			ref = pt
		}
	}
	if ref.IsZero() {
		ref = time.Now().UTC()
	}
	return ref
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// BuildBookSortCreatedAt builds the 49-char two-level sort key for book creation
// ordering: "<normBatch(created_at)>|<firstNonEmpty(cleanFileCre, cleanFileMod, primary)>".
func BuildBookSortCreatedAt(createdAt, fileCreatedAt, fileModifiedAt string, batchFallback time.Time) string {
	primary := NormalizeStoredBatchMillis(createdAt, batchFallback)
	if primary == "" {
		return ""
	}
	ref := resolveSanitizeRef(batchFallback, primary)
	secondary := firstNonEmpty(
		SanitizeFileTimeString(fileCreatedAt, ref),
		SanitizeFileTimeString(fileModifiedAt, ref),
		primary,
	)
	return primary + sortKeyPipeSeparator + secondary
}

// BuildBookSortModifiedAt builds the 49-char two-level sort key for book update
// ordering: "<normBatch(content_updated_at)>|<firstNonEmpty(cleanFileMod, primary)>".
func BuildBookSortModifiedAt(contentUpdatedAt, fileModifiedAt string, batchFallback time.Time) string {
	primary := NormalizeStoredBatchMillis(contentUpdatedAt, batchFallback)
	if primary == "" {
		return ""
	}
	ref := resolveSanitizeRef(batchFallback, primary)
	secondary := firstNonEmpty(
		SanitizeFileTimeString(fileModifiedAt, ref),
		primary,
	)
	return primary + sortKeyPipeSeparator + secondary
}

// BuildSeriesSortCreatedAt builds the 49-char two-level sort key for series
// creation ordering: "<normBatch(ingest_batch_at)>|<firstNonEmpty(cleanLatestBookCre, cleanLatestBookMod, cleanSeriesFileMod, primary)>".
func BuildSeriesSortCreatedAt(ingestBatchAt, latestBookCreatedAt, latestBookModifiedAt, seriesFileMod string, batchFallback time.Time) string {
	primary := NormalizeStoredBatchMillis(ingestBatchAt, batchFallback)
	if primary == "" {
		return ""
	}
	ref := resolveSanitizeRef(batchFallback, primary)
	secondary := firstNonEmpty(
		SanitizeFileTimeString(latestBookCreatedAt, ref),
		SanitizeFileTimeString(latestBookModifiedAt, ref),
		SanitizeFileTimeString(seriesFileMod, ref),
		primary,
	)
	return primary + sortKeyPipeSeparator + secondary
}

// BuildSeriesSortModifiedAt builds the 49-char two-level sort key for series
// update ordering: "<normBatch(latest_book_content_updated_at)>|<firstNonEmpty(cleanLatestBookMod, cleanSeriesFileMod, primary)>".
func BuildSeriesSortModifiedAt(latestBookContentUpdatedAt, latestBookModifiedAt, seriesFileMod string, batchFallback time.Time) string {
	primary := NormalizeStoredBatchMillis(latestBookContentUpdatedAt, batchFallback)
	if primary == "" {
		return ""
	}
	ref := resolveSanitizeRef(batchFallback, primary)
	secondary := firstNonEmpty(
		SanitizeFileTimeString(latestBookModifiedAt, ref),
		SanitizeFileTimeString(seriesFileMod, ref),
		primary,
	)
	return primary + sortKeyPipeSeparator + secondary
}
