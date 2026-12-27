package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

func (s *Store) RecordArchiveIndexBuild(
	ctx context.Context,
	bookID, version, indexJSON string,
	pageCount int,
	duration time.Duration,
) error {
	now := nowText()
	_, err := s.execOptionalBounded(ctx, `
INSERT INTO zip_indexes(
 book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at
) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(book_id) DO UPDATE SET
 version=excluded.version,
 page_count=excluded.page_count,
 index_json=excluded.index_json,
 index_duration_ns=excluded.index_duration_ns,
 updated_at=excluded.updated_at`,
		bookID, version, pageCount, indexJSON, maxDurationNS(duration), now, now)
	if err == nil {
		s.InvalidateGlobalPerformance()
	}
	return err
}

func (s *Store) ArchiveIndexRaw(ctx context.Context, bookID string) (string, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx,
		`SELECT index_json FROM zip_indexes WHERE book_id=?`, bookID).Scan(&raw)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", false, nil
		}
		return "", false, err
	}
	return raw, true, nil
}

func (s *Store) ArchiveIndexRawForVersion(
	ctx context.Context,
	bookID, version string,
) (string, bool, error) {
	var raw string
	var pageCount int
	err := s.db.QueryRowContext(ctx,
		`SELECT index_json, page_count FROM zip_indexes WHERE book_id=? AND version=?`,
		bookID, version).Scan(&raw, &pageCount)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", false, nil
		}
		return "", false, err
	}
	if pageCount > 0 && strings.TrimSpace(raw) == "[]" {
		return "", false, nil
	}
	return raw, true, nil
}

func (s *Store) HasArchiveIndexVersion(
	ctx context.Context,
	bookID, version string,
) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=? AND version=?`, bookID, version).Scan(&exists)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ArchiveIndexVersions returns cached versions for book IDs selected by the caller.
func (s *Store) ArchiveIndexVersions(ctx context.Context, bookIDs []string) (map[string]string, error) {
	versions := make(map[string]string, len(bookIDs))
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx,
				ExpandInPlaceholders(`SELECT book_id,version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, version string
				if err := rows.Scan(&id, &version); err != nil {
					return err
				}
				versions[id] = version
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return versions, nil
}

func (s *Store) DeleteArchiveIndex(ctx context.Context, bookID string) error {
	if err := s.deleteArchiveIndexes(ctx, `DELETE FROM zip_indexes WHERE book_id=?`, bookID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE id=? AND (epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>'')`, bookID)
	return err
}

func (s *Store) ClearArchiveIndexes(ctx context.Context) error {
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
			return err
		}
		resZip, err := tx.ExecContext(ctx, `DELETE FROM zip_indexes`)
		if err != nil {
			return err
		}
		zipAffected, _ := resZip.RowsAffected()
		if _, err := tx.ExecContext(ctx, `UPDATE global_stats_rollup SET zip_index_count=0 WHERE id=1`); err != nil {
			return err
		}
		resEPUB, err := tx.ExecContext(ctx, `
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`)
		if err != nil {
			return err
		}
		epubAffected, _ := resEPUB.RowsAffected()
		if zipAffected > 0 || epubAffected > 0 {
			_, err = tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, progress=progress+1 WHERE id=1`)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`)
		}
		return err
	})
	if err != nil {
		return err
	}
	s.invalidateArchiveIndexStats()
	return nil
}

func normalizeEPUBExpectedMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), EPUBModeForceImages) {
		return EPUBModeForceImages
	}
	return EPUBModeAuto
}

// RecordEPUBArchiveIndexBuild persists zip_indexes for an EPUB book only when
// its current epub_mode_override still matches expectedMode ("auto"/"" vs "force_images").
// Returns written=false when a concurrent mode switch invalidated this probe.
func (s *Store) RecordEPUBArchiveIndexBuild(
	ctx context.Context,
	bookID, version, indexJSON string,
	pageCount int,
	duration time.Duration,
	expectedMode string,
) (bool, error) {
	now := nowText()
	modeGuard := normalizeEPUBExpectedMode(expectedMode)
	res, err := s.execOptionalBounded(ctx, `
INSERT INTO zip_indexes(
 book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at
)
SELECT ?,?,?,?,?,?,?
FROM books
WHERE id=?
  AND (CASE WHEN epub_mode_override = 'force_images' THEN 'force_images' ELSE 'auto' END) = ?
ON CONFLICT(book_id) DO UPDATE SET
 version=excluded.version,
 page_count=excluded.page_count,
 index_json=excluded.index_json,
 index_duration_ns=excluded.index_duration_ns,
 updated_at=excluded.updated_at`,
		bookID, version, pageCount, indexJSON, maxDurationNS(duration), now, now,
		bookID, modeGuard)
	if err != nil {
		return false, err
	}
	changed, countErr := res.RowsAffected()
	written := changed > 0 || countErr != nil
	if written {
		s.InvalidateGlobalPerformance()
	}
	return written, nil
}

// RecordBookEPUBState updates the narrow EPUB layout/direction state columns on books
// without bumping updated_at (avoiding unnecessary shelf cache invalidation).
// expectedMode guards against concurrent epub_mode_override switches overwriting fresh state.
func (s *Store) RecordBookEPUBState(ctx context.Context, bookID, version, layout, readingDir, expectedMode string) error {
	bookID = strings.TrimSpace(bookID)
	if bookID == "" {
		return nil
	}
	layout = strings.ToLower(strings.TrimSpace(layout))
	switch layout {
	case "", EPUBLayoutComic, EPUBLayoutReflow, EPUBLayoutDRM:
	default:
		layout = ""
	}
	readingDir = strings.ToLower(strings.TrimSpace(readingDir))
	if readingDir != "rtl" && readingDir != "ltr" {
		readingDir = ""
	}
	modeGuard := normalizeEPUBExpectedMode(expectedMode)
	_, err := s.execOptionalBounded(ctx, `
UPDATE books SET epub_layout=?,epub_layout_version=?,reading_dir_hint=?
WHERE id=?
  AND (CASE WHEN epub_mode_override = 'force_images' THEN 'force_images' ELSE 'auto' END) = ?
  AND (epub_layout<>? OR epub_layout_version<>? OR reading_dir_hint<>?)`,
		layout, version, readingDir, bookID, modeGuard, layout, version, readingDir)
	return err
}

// SetBookEPUBModeOverride updates epub_mode_override on a book and the entire connected
// component of linked union/source books, clearing stale EPUB layout state and zip_indexes
// so the next probe rebuilds cleanly.
func (s *Store) SetBookEPUBModeOverride(ctx context.Context, bookID, mode string) error {
	normalized, ok := NormalizeEPUBModeOverride(mode)
	if !ok {
		return errors.New("invalid epub mode")
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	seen := map[string]struct{}{bookID: {}}
	ids := []string{bookID}
	frontier := []string{bookID}
	for len(frontier) > 0 {
		var next []string
		for _, chunk := range chunkStrings(frontier, sqlInChunkSize) {
			qArgs := make([]any, 0, len(chunk)*2)
			for _, id := range chunk {
				qArgs = append(qArgs, id)
			}
			for _, id := range chunk {
				qArgs = append(qArgs, id)
			}
			if err := func() error {
				rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
SELECT source_book_id FROM union_book_sources WHERE union_book_id IN (?...)
UNION
SELECT union_book_id FROM union_book_sources WHERE source_book_id IN (?...)`, len(chunk), len(chunk)), qArgs...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var linked string
					if err := rows.Scan(&linked); err != nil {
						return err
					}
					if linked != "" {
						if _, dup := seen[linked]; !dup {
							seen[linked] = struct{}{}
							ids = append(ids, linked)
							next = append(next, linked)
						}
					}
				}
				return rows.Err()
			}(); err != nil {
				return err
			}
		}
		frontier = next
	}

	var totalChanged int64
	var countErr error
	for _, chunk := range chunkStrings(ids, sqlInChunkSize) {
		updArgs := make([]any, 0, len(chunk)+1)
		updArgs = append(updArgs, normalized)
		delArgs := make([]any, 0, len(chunk))
		for _, id := range chunk {
			updArgs = append(updArgs, id)
			delArgs = append(delArgs, id)
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(`
UPDATE books SET epub_mode_override=?,epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE id IN (?...)`, len(chunk)), updArgs...); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, ExpandInPlaceholders(`DELETE FROM zip_indexes WHERE book_id IN (?...)`, len(chunk)), delArgs...)
		if err != nil {
			return err
		}
		changed, cErr := res.RowsAffected()
		totalChanged += changed
		if cErr != nil {
			countErr = cErr
		}
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	if totalChanged > 0 || countErr != nil {
		s.invalidateArchiveIndexStats()
	}
	return nil
}

func (s *Store) deleteArchiveIndexes(ctx context.Context, query string, args ...any) error {
	result, err := s.db.ExecContext(ctx, query, args...)
	if err == nil {
		if changed, countErr := result.RowsAffected(); changed > 0 || countErr != nil {
			s.invalidateArchiveIndexStats()
		}
	}
	return err
}

func (s *Store) ArchiveIndexStats(
	ctx context.Context,
	bookID string,
) (ArchiveIndexStats, bool, error) {
	var stats ArchiveIndexStats
	var updated string
	var durationNS int64
	err := s.db.QueryRowContext(ctx, `
SELECT book_id,version,page_count,index_duration_ns,updated_at
FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, bookID).Scan(
		&stats.BookID, &stats.Version, &stats.PageCount, &durationNS, &updated,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return ArchiveIndexStats{}, false, nil
		}
		return ArchiveIndexStats{}, false, err
	}
	stats.Duration = time.Duration(durationNS)
	stats.HasDuration = durationNS > 0
	stats.CompletedAt = parseTime(updated)
	return stats, true, nil
}

func (s *Store) ArchiveIndexStatsBySeries(
	ctx context.Context,
	seriesID string,
) (map[string]ArchiveIndexStats, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT z.book_id,z.version,z.page_count,z.index_duration_ns,z.updated_at,
 b.name,b.effective_number_sort,b.series_id,b.library_id
FROM books b
CROSS JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.series_id=?`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ArchiveIndexStats{}
	for rows.Next() {
		var stats ArchiveIndexStats
		var updated string
		var durationNS int64
		if err := rows.Scan(
			&stats.BookID, &stats.Version, &stats.PageCount, &durationNS, &updated,
			&stats.BookName, &stats.BookNumber, &stats.BookSeriesID, &stats.BookLibraryID,
		); err != nil {
			return nil, err
		}
		stats.Duration = time.Duration(durationNS)
		stats.HasDuration = durationNS > 0
		stats.CompletedAt = parseTime(updated)
		out[stats.BookID] = stats
	}
	return out, rows.Err()
}

const (
	downloadStatsFlushDelay = 500 * time.Millisecond
	downloadStatsMaxPending = 1024
	downloadStatsBusyGrace  = 250 * time.Millisecond
	downloadStatsSyncGrace  = 1500 * time.Millisecond
	downloadStatsMaxRetries = 4
)

type pendingDownloadStat struct {
	bytes      int64
	durationNS int64
	samples    int64
	updatedAt  string
}

const upsertBookDownloadStatsSQL = `
INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
SELECT id,series_id,?,?,?,? FROM books WHERE id=?
ON CONFLICT(book_id) DO UPDATE SET
 series_id=excluded.series_id,
 bytes=book_download_stats.bytes+excluded.bytes,
 duration_ns=book_download_stats.duration_ns+excluded.duration_ns,
 samples=book_download_stats.samples+excluded.samples,
 updated_at=excluded.updated_at`

func (s *Store) RecordBookDownload(
	ctx context.Context,
	book Book,
	bytes int64,
	duration time.Duration,
) error {
	if bytes <= 0 || duration <= 0 || book.ID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	delta := pendingDownloadStat{
		bytes:      bytes,
		durationNS: maxDurationNS(duration),
		samples:    1,
		updatedAt:  nowText(),
	}
	if OptionalCacheWrites(ctx) {
		s.enqueueDownloadStat(book.ID, delta)
		return nil
	}
	queued, hasQueued := s.takePendingDownloadStat(book.ID)
	toWrite := delta
	if hasQueued {
		toWrite = mergePendingDownloadStat(queued, delta)
	}
	if err := s.writeDownloadStatBounded(ctx, book.ID, toWrite, downloadStatsSyncGrace); err != nil {
		if IsBusyError(err) {
			s.enqueueDownloadStat(book.ID, toWrite)
		} else if hasQueued {
			s.enqueueDownloadStat(book.ID, queued)
		}
		return err
	}
	s.InvalidateGlobalPerformance()
	return nil
}

func mergePendingDownloadStat(a, b pendingDownloadStat) pendingDownloadStat {
	out := pendingDownloadStat{
		bytes:      a.bytes + b.bytes,
		durationNS: a.durationNS + b.durationNS,
		samples:    a.samples + b.samples,
		updatedAt:  a.updatedAt,
	}
	if b.updatedAt > out.updatedAt {
		out.updatedAt = b.updatedAt
	}
	return out
}

func (s *Store) enqueueDownloadStat(bookID string, delta pendingDownloadStat) {
	s.downloadStats.mu.Lock()
	if s.downloadStats.closed {
		s.downloadStats.mu.Unlock()
		return
	}
	if s.downloadStats.pending == nil {
		s.downloadStats.pending = make(map[string]pendingDownloadStat)
	}
	if s.downloadStats.stop == nil {
		s.downloadStats.stop = make(chan struct{})
	}
	if cur, exists := s.downloadStats.pending[bookID]; exists {
		s.downloadStats.pending[bookID] = mergePendingDownloadStat(cur, delta)
	} else if len(s.downloadStats.pending) < downloadStatsMaxPending {
		s.downloadStats.pending[bookID] = delta
	}
	if !s.downloadStats.workerRunning {
		s.downloadStats.workerRunning = true
		s.downloadStats.wg.Add(1)
		go s.runDownloadStatsWorker()
	}
	s.downloadStats.mu.Unlock()
}

func (s *Store) takePendingDownloadStat(bookID string) (pendingDownloadStat, bool) {
	s.downloadStats.mu.Lock()
	defer s.downloadStats.mu.Unlock()
	if len(s.downloadStats.pending) == 0 {
		return pendingDownloadStat{}, false
	}
	delta, ok := s.downloadStats.pending[bookID]
	if ok {
		delete(s.downloadStats.pending, bookID)
	}
	return delta, ok
}

func (s *Store) peekPendingDownloadStat(bookID string) (pendingDownloadStat, bool) {
	s.downloadStats.mu.Lock()
	defer s.downloadStats.mu.Unlock()
	if len(s.downloadStats.pending) == 0 {
		return pendingDownloadStat{}, false
	}
	delta, ok := s.downloadStats.pending[bookID]
	return delta, ok
}

func (s *Store) stopDownloadStatsWorker() {
	if s == nil {
		return
	}
	s.downloadStats.mu.Lock()
	if !s.downloadStats.closed {
		s.downloadStats.closed = true
		if s.downloadStats.stop != nil {
			close(s.downloadStats.stop)
		}
	}
	s.downloadStats.mu.Unlock()
	s.downloadStats.wg.Wait()
	// Flush any remaining pending entries synchronously before closing s.db.
	_ = s.flushDownloadStatsOnce()
}

func (s *Store) runDownloadStatsWorker() {
	defer s.downloadStats.wg.Done()
	retries := 0
	for {
		delay := downloadStatsFlushDelay
		if retries > 0 {
			delay = min(downloadStatsFlushDelay<<retries, 2*time.Second)
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.downloadStats.stop:
			timer.Stop()
		case <-timer.C:
		}
		err := s.flushDownloadStatsOnce()
		s.downloadStats.mu.Lock()
		if err != nil && IsBusyError(err) && !s.downloadStats.closed && retries < downloadStatsMaxRetries {
			retries++
			s.downloadStats.mu.Unlock()
			continue
		}
		retries = 0
		if s.downloadStats.closed || len(s.downloadStats.pending) == 0 {
			s.downloadStats.workerRunning = false
			s.downloadStats.mu.Unlock()
			return
		}
		s.downloadStats.mu.Unlock()
	}
}

func (s *Store) flushDownloadStatsOnce() error {
	s.downloadStats.mu.Lock()
	if len(s.downloadStats.pending) == 0 {
		s.downloadStats.mu.Unlock()
		return nil
	}
	batch := s.downloadStats.pending
	s.downloadStats.pending = make(map[string]pendingDownloadStat)
	s.downloadStats.mu.Unlock()

	if s.db == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), downloadStatsBusyGrace)
	defer cancel()
	err := s.writeDownloadStatsBatch(writeCtx, batch, downloadStatsBusyGrace)
	if err != nil {
		if IsBusyError(err) {
			s.downloadStats.mu.Lock()
			if !s.downloadStats.closed {
				for bookID, delta := range batch {
					if cur, exists := s.downloadStats.pending[bookID]; exists {
						s.downloadStats.pending[bookID] = mergePendingDownloadStat(cur, delta)
					} else if len(s.downloadStats.pending) < downloadStatsMaxPending {
						s.downloadStats.pending[bookID] = delta
					}
				}
			}
			s.downloadStats.mu.Unlock()
		}
		return err
	}
	s.InvalidateGlobalPerformance()
	return nil
}

// ConnWithBoundedBusy borrows a connection from the main pool with PRAGMA busy_timeout
// temporarily capped to maxBusy (and further clamped to any shorter ctx.Deadline),
// restoring the pool's original busy_timeout (or discarding the conn on failure) on release.
func (s *Store) ConnWithBoundedBusy(ctx context.Context, maxBusy time.Duration) (*sql.Conn, func(), error) {
	return s.connWithBoundedBusy(ctx, maxBusy)
}

func (s *Store) connWithBoundedBusy(ctx context.Context, maxBusy time.Duration) (*sql.Conn, func(), error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var previous int64
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&previous); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	effective := max(time.Duration(0), maxBusy)
	if deadline, ok := ctx.Deadline(); ok {
		if rem := max(time.Duration(0), time.Until(deadline)); rem < effective {
			effective = rem
		}
	}
	target := min(previous, effective.Milliseconds())
	if target == previous {
		return conn, func() { _ = conn.Close() }, nil
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout="+strconv.FormatInt(target, 10)); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, func() {
		defer conn.Close()
		restoreCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := conn.ExecContext(restoreCtx, "PRAGMA busy_timeout="+strconv.FormatInt(previous, 10)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}, nil
}

var errOptionalWriteBusyTimeout = errors.New("sqlite_busy: optional cache write busy grace exceeded")

func (s *Store) execOptionalBounded(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if !OptionalCacheWrites(ctx) {
		return s.db.ExecContext(ctx, query, args...)
	}
	writeCtx, cancel := context.WithTimeout(ctx, downloadStatsBusyGrace)
	defer cancel()
	conn, release, err := s.connWithBoundedBusy(writeCtx, downloadStatsBusyGrace)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, errOptionalWriteBusyTimeout
		}
		return nil, err
	}
	defer release()
	res, err := conn.ExecContext(writeCtx, query, args...)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, errOptionalWriteBusyTimeout
	}
	return res, err
}

func (s *Store) withOptionalBoundedTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	if !OptionalCacheWrites(ctx) {
		return s.WithTxCtx(ctx, fn)
	}
	writeCtx, cancel := context.WithTimeout(ctx, downloadStatsBusyGrace)
	defer cancel()
	conn, release, err := s.connWithBoundedBusy(writeCtx, downloadStatsBusyGrace)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return errOptionalWriteBusyTimeout
		}
		return err
	}
	defer release()
	if err := withConnTxCtx(writeCtx, conn, fn); err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return errOptionalWriteBusyTimeout
		}
		return err
	}
	return nil
}

// UpsertDownloadURLCache persists a resolved 115 download URL, honoring OptionalCacheWrites
// bounded busy timeout so page reads never stall 30s on SQLite write locks.
func (s *Store) UpsertDownloadURLCache(
	ctx context.Context,
	cacheKey, pickCode, uaHash, rawURL, userAgent, expireAt, createdAt string,
) error {
	_, err := s.execOptionalBounded(ctx, `
INSERT INTO downurl_cache(cache_key,pick_code,ua_hash,url,user_agent,expire_at,created_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(cache_key) DO UPDATE SET
 url=excluded.url,user_agent=excluded.user_agent,expire_at=excluded.expire_at,created_at=excluded.created_at`,
		cacheKey, pickCode, uaHash, rawURL, userAgent, expireAt, createdAt)
	return err
}

// DeleteDownloadURLCache removes a cached 115 download URL (optionally matching failedURL),
// honoring OptionalCacheWrites bounded busy timeout.
func (s *Store) DeleteDownloadURLCache(ctx context.Context, cacheKey, failedURL string) error {
	if failedURL != "" {
		_, err := s.execOptionalBounded(ctx, `DELETE FROM downurl_cache WHERE cache_key=? AND url=?`, cacheKey, failedURL)
		return err
	}
	_, err := s.execOptionalBounded(ctx, `DELETE FROM downurl_cache WHERE cache_key=?`, cacheKey)
	return err
}

func (s *Store) writeDownloadStatBounded(ctx context.Context, bookID string, delta pendingDownloadStat, maxBusy time.Duration) error {
	conn, release, err := s.connWithBoundedBusy(ctx, maxBusy)
	if err != nil {
		return err
	}
	defer release()
	_, err = conn.ExecContext(ctx, upsertBookDownloadStatsSQL,
		delta.bytes, delta.durationNS, delta.samples, delta.updatedAt, bookID)
	return err
}

func (s *Store) writeDownloadStatsBatch(ctx context.Context, batch map[string]pendingDownloadStat, maxBusy time.Duration) error {
	conn, release, err := s.connWithBoundedBusy(ctx, maxBusy)
	if err != nil {
		return err
	}
	defer release()
	return withConnTx(ctx, conn, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, upsertBookDownloadStatsSQL)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for bookID, delta := range batch {
			if _, err := stmt.ExecContext(ctx, delta.bytes, delta.durationNS, delta.samples, delta.updatedAt, bookID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) BookDownloadStats(
	ctx context.Context,
	bookID string,
) (DownloadStats, bool, error) {
	var stats DownloadStats
	var updated string
	var durationNS int64
	err := s.db.QueryRowContext(ctx, `
SELECT book_id,series_id,bytes,duration_ns,samples,updated_at
FROM book_download_stats WHERE book_id=?`, bookID).Scan(
		&stats.BookID, &stats.SeriesID, &stats.Bytes, &durationNS,
		&stats.Samples, &updated,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			if delta, hasPending := s.peekPendingDownloadStat(bookID); hasPending {
				var seriesID string
				if qErr := s.db.QueryRowContext(ctx, `SELECT series_id FROM books WHERE id=?`, bookID).Scan(&seriesID); qErr == nil {
					stats = DownloadStats{
						BookID:      bookID,
						SeriesID:    seriesID,
						Bytes:       delta.bytes,
						Duration:    time.Duration(delta.durationNS),
						Samples:     delta.samples,
						UpdatedAt:   parseTime(delta.updatedAt),
						HasDownload: delta.bytes > 0 && delta.durationNS > 0,
					}
					return stats, true, nil
				}
			}
			return DownloadStats{}, false, nil
		}
		return DownloadStats{}, false, err
	}
	if delta, hasPending := s.peekPendingDownloadStat(bookID); hasPending {
		stats.Bytes += delta.bytes
		durationNS += delta.durationNS
		stats.Samples += delta.samples
		if delta.updatedAt > updated {
			updated = delta.updatedAt
		}
	}
	stats.Duration = time.Duration(durationNS)
	stats.UpdatedAt = parseTime(updated)
	stats.HasDownload = stats.Bytes > 0 && stats.Duration > 0
	return stats, true, nil
}

func (s *Store) BookDownloadStatsBySeries(
	ctx context.Context,
	seriesID string,
) (map[string]DownloadStats, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT book_id,series_id,bytes,duration_ns,samples,updated_at
FROM book_download_stats WHERE series_id=?`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DownloadStats{}
	for rows.Next() {
		var stats DownloadStats
		var updated string
		var durationNS int64
		if err := rows.Scan(
			&stats.BookID, &stats.SeriesID, &stats.Bytes, &durationNS,
			&stats.Samples, &updated,
		); err != nil {
			return nil, err
		}
		stats.Duration = time.Duration(durationNS)
		stats.UpdatedAt = parseTime(updated)
		stats.HasDownload = stats.Bytes > 0 && stats.Duration > 0
		out[stats.BookID] = stats
	}
	return out, rows.Err()
}

func (s *Store) SeriesPerformance(
	ctx context.Context,
	seriesID string,
	currentVersions map[string]string,
) (SeriesPerformanceStats, error) {
	var stats SeriesPerformanceStats
	var coverDurationNS sql.NullInt64
	var coverUpdated sql.NullString
	if err := s.db.QueryRowContext(ctx, `
SELECT count(*) FROM books WHERE series_id=?`, seriesID).Scan(&stats.BooksCount); err != nil {
		return SeriesPerformanceStats{}, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT z.book_id,z.version,z.index_duration_ns,z.updated_at
FROM books b
CROSS JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.series_id=?`, seriesID)
	if err != nil {
		return SeriesPerformanceStats{}, err
	}
	defer rows.Close()
	var totalIndexDuration time.Duration
	for rows.Next() {
		var bookID, version, updated string
		var durationNS int64
		if err := rows.Scan(&bookID, &version, &durationNS, &updated); err != nil {
			return SeriesPerformanceStats{}, err
		}
		if currentVersions != nil && currentVersions[bookID] != version {
			continue
		}
		stats.IndexedBooksCount++
		if durationNS > 0 {
			stats.IndexDurationCount++
			totalIndexDuration += time.Duration(durationNS)
		}
		completedAt := parseTime(updated)
		if completedAt.After(stats.IndexLatestAt) {
			stats.IndexLatestAt = completedAt
		}
	}
	if err := rows.Err(); err != nil {
		return SeriesPerformanceStats{}, err
	}
	if err := rows.Close(); err != nil {
		return SeriesPerformanceStats{}, err
	}
	if stats.IndexDurationCount > 0 {
		stats.IndexAverage = totalIndexDuration / time.Duration(stats.IndexDurationCount)
	}

	err = s.db.QueryRowContext(ctx, `
SELECT generation_duration_ns,updated_at FROM series_thumbnails WHERE series_id=?`,
		seriesID).Scan(&coverDurationNS, &coverUpdated)
	if err != nil && err != sql.ErrNoRows {
		return SeriesPerformanceStats{}, err
	}
	if coverDurationNS.Valid && coverDurationNS.Int64 > 0 {
		stats.HasCoverDuration = true
		stats.CoverDuration = time.Duration(coverDurationNS.Int64)
	}
	if coverUpdated.Valid {
		stats.CoverCompletedAt = parseTime(coverUpdated.String)
	}

	var downloadNS int64
	var updated sql.NullString
	err = s.db.QueryRowContext(ctx, `
SELECT coalesce(sum(bytes),0),coalesce(sum(duration_ns),0),coalesce(sum(samples),0),
 max(updated_at)
FROM book_download_stats WHERE series_id=?`, seriesID).Scan(
		&stats.DownloadBytes, &downloadNS, &stats.DownloadSamples, &updated,
	)
	if err != nil {
		return SeriesPerformanceStats{}, err
	}
	stats.DownloadDuration = time.Duration(downloadNS)
	stats.HasDownload = stats.DownloadBytes > 0 && stats.DownloadDuration > 0
	if updated.Valid {
		stats.DownloadLatestAt = parseTime(updated.String)
	}
	return stats, nil
}

type globalPerformanceCache struct {
	version atomic.Uint64
	entry   atomic.Pointer[globalPerformanceEntry]
	load    singleflight.Group
}

type globalPerformanceEntry struct {
	version uint64
	stats   GlobalPerformanceStats
}

// InvalidateGlobalPerformance is called after committing writes to the
// aggregate's inputs, including thumbnail writes owned by the cover service.
func (s *Store) InvalidateGlobalPerformance() {
	s.performance.version.Add(1)
}

// ArchiveIndexCleanupRevision tracks archive index removals, including catalog
// operations that may delete indexes via foreign key cascades. INVARIANT(§2.7)
func (s *Store) ArchiveIndexCleanupRevision() uint64 {
	return s.archiveIndexCleanup.Load()
}

func (s *Store) invalidateArchiveIndexStats() {
	s.InvalidateGlobalPerformance()
	s.archiveIndexCleanup.Add(1)
}

func (s *Store) GlobalPerformance(ctx context.Context) (GlobalPerformanceStats, error) {
	for range 3 {
		if err := ctx.Err(); err != nil {
			return GlobalPerformanceStats{}, err
		}
		version := s.performance.version.Load()
		if entry := s.performance.entry.Load(); entry != nil && entry.version == version {
			return entry.stats, nil
		}
		ch := s.performance.load.DoChan("global", func() (any, error) {
			version := s.performance.version.Load()
			if entry := s.performance.entry.Load(); entry != nil && entry.version == version {
				return entry, nil
			}
			calc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			stats, err := s.queryGlobalPerformance(calc)
			if err != nil {
				return nil, err
			}
			entry := &globalPerformanceEntry{version, stats}
			if s.performance.version.Load() == version {
				s.performance.entry.Store(entry)
			}
			return entry, nil
		})
		select {
		case <-ctx.Done():
			return GlobalPerformanceStats{}, ctx.Err()
		case res := <-ch:
			if res.Err != nil {
				if ctx.Err() == nil && (IsBusyError(res.Err) || errors.Is(res.Err, context.DeadlineExceeded)) {
					if prev := s.performance.entry.Load(); prev != nil {
						return prev.stats, nil
					}
				}
				return GlobalPerformanceStats{}, res.Err
			}
			entry := res.Val.(*globalPerformanceEntry)
			if entry.version == s.performance.version.Load() {
				return entry.stats, nil
			}
		}
	}
	// A busy writer can invalidate every shared load. Return a fresh read
	// snapshot without publishing it when there is no stable cache generation.
	stats, err := s.queryGlobalPerformance(ctx)
	if err != nil && ctx.Err() == nil && (IsBusyError(err) || errors.Is(err, context.DeadlineExceeded)) {
		if prev := s.performance.entry.Load(); prev != nil {
			return prev.stats, nil
		}
	}
	return stats, err
}

func (s *Store) queryGlobalPerformance(ctx context.Context) (GlobalPerformanceStats, error) {
	var stats GlobalPerformanceStats
	err := s.db.QueryRowContext(ctx, `
SELECT zip_index_count, thumb_count, dl_bytes, dl_duration_ns, dl_samples
FROM global_stats_rollup
WHERE id=1`).Scan(&stats.IndexCount, &stats.CoverCount, &stats.DownloadBytes,
		&stats.DownloadDurationNs, &stats.DownloadSamples)
	return stats, err
}

func maxDurationNS(duration time.Duration) int64 {
	if duration <= 0 {
		return 0
	}
	return int64(duration)
}
