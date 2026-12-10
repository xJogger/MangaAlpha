package database

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	externalIngestLogsRetention = 200
	maxIngestSummaryBytes       = 300
	maxIngestErrorBytes         = 400
)

// SanitizeIngestPathsSummary formats a bounded, redacted summary of library-relative paths
// (never leaking host absolute paths or sensitive tokens).
func SanitizeIngestPathsSummary(relPaths []string) string {
	if len(relPaths) == 0 {
		return ""
	}
	clean := make([]string, 0, min(len(relPaths), 4))
	seen := make(map[string]struct{}, len(relPaths))
	total := 0
	for _, raw := range relPaths {
		s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
		if s == "" {
			continue
		}
		// Never store raw host absolute paths; fall back to basename if an absolute path slips through.
		if strings.HasPrefix(s, "/") || (len(s) >= 2 && s[1] == ':') {
			base := path.Base(s)
			if base == "/" || base == "." || base == "" {
				s = "."
			} else {
				s = base
			}
		} else {
			s = strings.Trim(path.Clean("/"+s), "/")
			if s == "" {
				s = "."
			}
		}
		s = strings.TrimSpace(diagnostics.SanitizeText(s))
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		total++
		if len(clean) < 3 {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	summary := strings.Join(clean, ", ")
	if total > len(clean) {
		summary = fmt.Sprintf("%s (+%d)", summary, total-len(clean))
	}
	return truncateUTF8(summary, maxIngestSummaryBytes)
}

func sanitizeIngestSingleField(raw string, limit int) string {
	cleaned := strings.TrimSpace(diagnostics.SanitizeText(raw))
	return truncateUTF8(cleaned, limit)
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// UpsertExternalIngestLog inserts or updates a ring-buffered external ingest log entry
// and prunes rows older than the latest 200 entries in O(1) using the autoincrement PK.
func (s *Store) UpsertExternalIngestLog(ctx context.Context, entry ExternalIngestLog) error {
	entry.IngestID = strings.TrimSpace(entry.IngestID)
	if entry.IngestID == "" {
		return ErrEmptyName
	}
	if strings.TrimSpace(entry.CreatedAt) == "" {
		entry.CreatedAt = nowText()
	}
	if strings.TrimSpace(entry.Action) == "" {
		entry.Action = "refresh"
	}
	if strings.TrimSpace(entry.Status) == "" {
		entry.Status = "queued"
	}
	entry.Source = sanitizeIngestSingleField(entry.Source, 64)
	entry.PathsSummary = sanitizeIngestSingleField(entry.PathsSummary, maxIngestSummaryBytes)
	entry.Error = sanitizeIngestSingleField(entry.Error, maxIngestErrorBytes)

	return RetryOnBusyDefault(ctx, func() error {
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO external_ingest_logs(
 ingest_id,source,library_id,library_name,provider_type,action,paths_summary,
 status,series_added,books_added,books_removed,scrape_triggered,error,created_at,completed_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(ingest_id) DO UPDATE SET
 source=CASE WHEN excluded.source<>'' THEN excluded.source ELSE external_ingest_logs.source END,
 library_id=CASE WHEN excluded.library_id<>'' THEN excluded.library_id ELSE external_ingest_logs.library_id END,
 library_name=CASE WHEN excluded.library_name<>'' THEN excluded.library_name ELSE external_ingest_logs.library_name END,
 provider_type=CASE WHEN excluded.provider_type<>'' THEN excluded.provider_type ELSE external_ingest_logs.provider_type END,
 action=excluded.action,
 paths_summary=CASE WHEN excluded.paths_summary<>'' THEN excluded.paths_summary ELSE external_ingest_logs.paths_summary END,
 status=excluded.status,
 series_added=excluded.series_added,
 books_added=excluded.books_added,
 books_removed=excluded.books_removed,
 scrape_triggered=excluded.scrape_triggered,
 error=excluded.error,
 completed_at=excluded.completed_at`,
				entry.IngestID, entry.Source, entry.LibraryID, entry.LibraryName, entry.ProviderType,
				entry.Action, entry.PathsSummary, entry.Status, entry.SeriesAdded, entry.BooksAdded,
				entry.BooksRemoved, boolInt(entry.ScrapeTriggered), entry.Error, entry.CreatedAt, entry.CompletedAt,
			); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `
DELETE FROM external_ingest_logs
WHERE seq <= COALESCE((SELECT seq FROM external_ingest_logs ORDER BY seq DESC LIMIT 1 OFFSET ?), 0)`,
				externalIngestLogsRetention)
			return err
		})
	})
}

// CancelActiveExternalIngestLogs marks all non-terminal external ingest log rows
// ('queued', 'running', 'retrying', 'waiting_scan') as 'canceled' with a sanitized
// reason and completed_at timestamp.
func (s *Store) CancelActiveExternalIngestLogs(ctx context.Context, reason string) (int64, error) {
	cleanReason := sanitizeIngestSingleField(reason, maxIngestErrorBytes)
	now := nowText()
	var affected int64
	err := RetryOnBusyDefault(ctx, func() error {
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `
UPDATE external_ingest_logs
SET status='canceled',
    error=?,
    completed_at=?
WHERE status IN ('queued','running','retrying','waiting_scan')`,
				cleanReason, now)
			if err != nil {
				return err
			}
			affected, err = res.RowsAffected()
			return err
		})
	})
	return affected, err
}

func scanExternalIngestLog(row interface{ Scan(...any) error }) (ExternalIngestLog, error) {
	var item ExternalIngestLog
	var scrapeInt int
	err := row.Scan(
		&item.Seq, &item.IngestID, &item.Source, &item.LibraryID, &item.LibraryName,
		&item.ProviderType, &item.Action, &item.PathsSummary, &item.Status,
		&item.SeriesAdded, &item.BooksAdded, &item.BooksRemoved, &scrapeInt,
		&item.Error, &item.CreatedAt, &item.CompletedAt,
	)
	item.ScrapeTriggered = scrapeInt != 0
	return item, err
}

const externalIngestLogSelect = `
SELECT seq,ingest_id,source,library_id,library_name,provider_type,action,paths_summary,
 status,series_added,books_added,books_removed,scrape_triggered,error,created_at,completed_at
FROM external_ingest_logs`

func (s *Store) GetExternalIngestLog(ctx context.Context, ingestID string) (ExternalIngestLog, error) {
	return scanExternalIngestLog(s.db.QueryRowContext(ctx, externalIngestLogSelect+` WHERE ingest_id=?`, strings.TrimSpace(ingestID)))
}

func (s *Store) ListExternalIngestLogs(ctx context.Context, limit int) ([]ExternalIngestLog, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > externalIngestLogsRetention {
		limit = externalIngestLogsRetention
	}
	rows, err := s.db.QueryContext(ctx, externalIngestLogSelect+` ORDER BY seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExternalIngestLog, 0)
	for rows.Next() {
		item, err := scanExternalIngestLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
