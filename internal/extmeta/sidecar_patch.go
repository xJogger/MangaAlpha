package extmeta

// INVARIANT(§2.8, §5.15)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

// sidecarSurgicalPatchThreshold is the minimum gallery_v1 entry count above which
// startup CJK v1->v2 upgrades prefer two-phase in-place surgical patching over a
// full staging rebuild. Package tests may override this value atomically.
var sidecarSurgicalPatchThreshold int64 = 100_000

const (
	galleryPatchScanBatch      = 10_000
	galleryPatchInitialGallop  = int64(64)
	galleryPatchMaxSpotSamples = 5
)

var errNonMonotonicFTS = errors.New("ext_fts rowid order is not strictly monotonic by entry_id")

// rlockSidecar acquires m.mu.RLock() after waiting for any active Phase 2
// in-place patch on id to finish. On a nil error, m.mu.RLock() IS held and
// the caller must release it with m.mu.RUnlock(). On error (only ctx.Err()),
// m.mu.RLock() is NOT held.
func (m *Manager) rlockSidecar(ctx context.Context, id string) (*SidecarStore, error) {
	for {
		m.mu.RLock()
		if ch := m.patching[id]; ch != nil {
			m.mu.RUnlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return m.sidecars[id], nil
	}
}

// rlockWaitPatching acquires m.mu.RLock() after waiting for any active Phase 2
// in-place patch on any of ids to finish. On a nil error, m.mu.RLock() IS held
// and the caller must release it with m.mu.RUnlock(). On error (only ctx.Err()),
// m.mu.RLock() is NOT held.
func (m *Manager) rlockWaitPatching(ctx context.Context, ids ...string) error {
	for {
		m.mu.RLock()
		var waitCh chan struct{}
		for _, id := range ids {
			if ch := m.patching[id]; ch != nil {
				waitCh = ch
				break
			}
		}
		if waitCh != nil {
			m.mu.RUnlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}

type dirtyGalleryEntry struct {
	gid       int64
	entryID   string
	title     string
	titleJPN  string
	normTitle string
	normAlt   string
	ftsText   string
}

type patchedFTSRecord struct {
	rowID    int64
	entryID  string
	title    string
	titleJPN string
}

// patchGalleryV1SidecarUnicode upgrades an existing large gallery_v1 sidecar
// index from CJK v1 to v2 in two phases:
//
// Phase 1 streams upstream.sqlite strictly read-only without holding m.mu.Lock()
// (so all concurrent searches across every source continue uninterrupted) and
// collects only the sparse subset of rows where cjk.NeedsUnicodeRepair is true.
//
// Phase 2 uses sub-millisecond entrance/exit write locks paired with a per-source
// m.patching[id] wait channel so concurrent readers on other sources never block
// and readers on id seamlessly wait for the patched v2 handle instead of seeing
// ErrUnavailable. All disk I/O runs lock-free in a single immediate SQLite
// transaction with O(log N) rowid-based FTS5 updates and O(1) spot verification
// before commit (never full-table FTS5 integrity-check in production).
//
// Any non-context error rolls back cleanly, remounts the existing sidecar handle,
// and lets the caller fall back to a full .staging rebuild. INVARIANT(§2.8, §5.15)
func (m *Manager) patchGalleryV1SidecarUnicode(ctx context.Context, src database.MetadataSource) (patchErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !isValidSourceID(src.ID) {
		return ErrInvalidConfig
	}

	m.mu.RLock()
	current := m.sidecars[src.ID]
	var expectedCount int64
	if current != nil {
		expectedCount = current.EntryCount()
	}
	m.mu.RUnlock()
	if current == nil || expectedCount <= 0 {
		return fmt.Errorf("surgical patch requires loaded sidecar with positive entry_count (got %d)", expectedCount)
	}

	upstream := m.upstreamPath(src)
	if filepath.Clean(upstream) != m.sqlitePath(src.ID) {
		if _, err := checkedLocalFile(upstream); err != nil {
			return err
		}
	} else {
		info, err := os.Lstat(upstream)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return ErrInvalidConfig
		}
	}

	// Phase 1: Lock-free streaming read-only scan of upstream.sqlite.
	scanStart := time.Now()
	dirty, err := scanDirtyGalleryEntries(ctx, upstream, expectedCount)
	if err != nil {
		return err
	}
	scanDuration := time.Since(scanStart)
	if err := ctx.Err(); err != nil {
		return err
	}

	// Phase 2 entrance (< 0.5ms write lock): register per-source wait channel and
	// unload the immutable=1 read-only sidecar handle once in-flight readers drain.
	patchStart := time.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrUnavailable
	}
	if m.patching[src.ID] != nil {
		m.mu.Unlock()
		return ErrBusy
	}
	patchDone := make(chan struct{})
	if m.patching == nil {
		m.patching = make(map[string]chan struct{})
	}
	m.patching[src.ID] = patchDone
	hook := m.patchPhase2HookForTest
	m.unloadSource(src.ID)
	m.mu.Unlock()

	// Phase 2 exit (< 0.5ms write lock): remount read-only sidecar handle (fresh v2
	// on success, untouched v1 on rollback) and wake any waiting readers on id.
	defer func() {
		m.mu.Lock()
		if !m.closed {
			if loadErr := m.loadSource(src); loadErr != nil && patchErr == nil {
				patchErr = loadErr
			}
			if patchErr == nil {
				m.invalidateFallbackCoverCacheLocked()
			}
		}
		if m.patching[src.ID] == patchDone {
			delete(m.patching, src.ID)
		}
		close(patchDone)
		m.mu.Unlock()
	}()

	if hook != nil {
		hook(ctx, src.ID)
	}

	indexPath := m.indexPath(src.ID)
	patchedEntries, err := patchGallerySidecarFile(ctx, indexPath, expectedCount, dirty)
	if err != nil {
		return err
	}

	patchDuration := time.Since(patchStart)
	if m.logger != nil {
		m.logger.Info("gallery sidecar unicode surgical patch completed",
			"sourceId", src.ID,
			"dirty_entries", len(dirty),
			"patched_entries", patchedEntries,
			"scan_ms", scanDuration.Milliseconds(),
			"patch_ms", patchDuration.Milliseconds(),
			"duration_ms", max(int64(1), (scanDuration+patchDuration).Milliseconds()),
		)
	}
	return nil
}

func scanDirtyGalleryEntries(ctx context.Context, upstreamPath string, expectedCount int64) ([]dirtyGalleryEntry, error) {
	upDB, err := openKomgaReadOnlySQLite(upstreamPath)
	if err != nil {
		return nil, fmt.Errorf("open upstream gallery sqlite: %w", err)
	}
	defer upDB.Close()

	var upstreamCount int64
	if err := upDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM gallery`).Scan(&upstreamCount); err != nil {
		return nil, fmt.Errorf("count upstream gallery rows: %w", err)
	}
	if upstreamCount != expectedCount {
		return nil, fmt.Errorf("gallery row count mismatch: upstream=%d sidecar=%d", upstreamCount, expectedCount)
	}

	var dirty []dirtyGalleryEntry
	var lastGID int64 = -1
	var scanned int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batchCount, err := func() (int, error) {
			rows, err := upDB.QueryContext(ctx, `
SELECT gid, COALESCE(title, ''), COALESCE(title_jpn, '')
FROM gallery
WHERE gid > ?
ORDER BY gid ASC
LIMIT ?`, lastGID, galleryPatchScanBatch)
			if err != nil {
				return 0, fmt.Errorf("scan upstream gallery rows: %w", err)
			}
			defer rows.Close()
			batchCount := 0
			for rows.Next() {
				var gid int64
				var title, titleJPN string
				if err := rows.Scan(&gid, &title, &titleJPN); err != nil {
					return 0, fmt.Errorf("scan upstream gallery row: %w", err)
				}
				lastGID = gid
				batchCount++
				scanned++
				if cjk.NeedsUnicodeRepair(title) || cjk.NeedsUnicodeRepair(titleJPN) {
					dirty = append(dirty, dirtyGalleryEntry{
						gid:       gid,
						entryID:   strconv.FormatInt(gid, 10),
						title:     title,
						titleJPN:  titleJPN,
						normTitle: cjk.ExactTitleKey(title),
						normAlt:   cjk.ExactTitleKey(titleJPN),
						ftsText:   cjk.FTSJoinValues([]string{title, titleJPN}),
					})
				}
			}
			if err := rows.Err(); err != nil {
				return 0, fmt.Errorf("iterate upstream gallery rows: %w", err)
			}
			return batchCount, nil
		}()
		if err != nil {
			return nil, err
		}
		if batchCount < galleryPatchScanBatch {
			break
		}
	}
	if scanned != expectedCount {
		return nil, fmt.Errorf("gallery scan count mismatch: scanned=%d expected=%d", scanned, expectedCount)
	}
	return dirty, nil
}

func patchGallerySidecarFile(ctx context.Context, indexPath string, expectedCount int64, dirty []dirtyGalleryEntry) (int, error) {
	if len(dirty) == 0 {
		rwDB, err := openExtmetaSQLite(database.SQLiteFileURI(indexPath, "mode=rw&_pragma=busy_timeout(10000)&_pragma=journal_mode(DELETE)"))
		if err != nil {
			return 0, fmt.Errorf("open sidecar rw for version update: %w", err)
		}
		rwDB.SetMaxOpenConns(1)
		if _, err := rwDB.ExecContext(ctx, `INSERT OR REPLACE INTO ext_meta(key, value) VALUES('cjk_index_version', ?)`, sidecarCJKIndexVersion); err != nil {
			_ = rwDB.Close()
			return 0, fmt.Errorf("write cjk_index_version: %w", err)
		}
		if _, err := rwDB.ExecContext(ctx, `PRAGMA journal_mode = DELETE`); err != nil {
			_ = rwDB.Close()
			return 0, fmt.Errorf("restore DELETE journal mode: %w", err)
		}
		if err := rwDB.Close(); err != nil {
			return 0, fmt.Errorf("close sidecar rw: %w", err)
		}
		return 0, nil
	}

	rwDB, err := openExtmetaSQLite(database.SQLiteFileURI(indexPath, "_txlock=immediate&_pragma=busy_timeout(10000)"))
	if err != nil {
		return 0, fmt.Errorf("open sidecar rw: %w", err)
	}
	rwDB.SetMaxOpenConns(1)
	closed := false
	defer func() {
		if !closed {
			_ = rwDB.Close()
		}
	}()

	tx, err := rwDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin sidecar patch tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	patchedCount, err := applyGalleryPatchTx(ctx, tx, expectedCount, dirty)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit sidecar patch tx: %w", err)
	}
	if _, err := rwDB.ExecContext(ctx, `PRAGMA journal_mode = DELETE`); err != nil {
		return 0, fmt.Errorf("restore DELETE journal mode: %w", err)
	}
	closed = true
	if err := rwDB.Close(); err != nil {
		return 0, fmt.Errorf("close sidecar rw: %w", err)
	}
	return patchedCount, nil
}

type ftsRowLocator struct {
	exactStmt      *sql.Stmt
	atOrAfterStmt  *sql.Stmt
	atOrBeforeStmt *sql.Stmt
	minRowID       int64
	maxRowID       int64
	lastFoundRowID int64
	lastFoundGID   int64
}

func (l *ftsRowLocator) close() {
	if l.exactStmt != nil {
		_ = l.exactStmt.Close()
	}
	if l.atOrAfterStmt != nil {
		_ = l.atOrAfterStmt.Close()
	}
	if l.atOrBeforeStmt != nil {
		_ = l.atOrBeforeStmt.Close()
	}
}

func parseStrictFTSEntryGID(castGID int64, rawID string) (int64, error) {
	trimmed := strings.TrimSpace(rawID)
	if trimmed == "" || strconv.FormatInt(castGID, 10) != trimmed {
		return 0, fmt.Errorf("%w: non-numeric entry_id %q", errNonMonotonicFTS, rawID)
	}
	return castGID, nil
}

func (l *ftsRowLocator) readExact(ctx context.Context, rowID int64) (int64, bool, error) {
	var castGID int64
	var rawID string
	err := l.exactStmt.QueryRowContext(ctx, rowID).Scan(&castGID, &rawID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	gid, err := parseStrictFTSEntryGID(castGID, rawID)
	if err != nil {
		return 0, false, err
	}
	if l.lastFoundRowID > 0 && rowID > l.lastFoundRowID && gid <= l.lastFoundGID {
		return 0, false, fmt.Errorf("%w: rowid %d has gid %d <= prior gid %d", errNonMonotonicFTS, rowID, gid, l.lastFoundGID)
	}
	return gid, true, nil
}

func (l *ftsRowLocator) readAtOrAfter(ctx context.Context, start, upper int64) (int64, int64, bool, error) {
	if start > upper {
		return 0, 0, false, nil
	}
	if gid, ok, err := l.readExact(ctx, start); err != nil || ok {
		return start, gid, ok, err
	}
	if start == upper {
		return 0, 0, false, nil
	}
	var rowID, castGID int64
	var rawID string
	err := l.atOrAfterStmt.QueryRowContext(ctx, start+1, upper).Scan(&rowID, &castGID, &rawID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	gid, err := parseStrictFTSEntryGID(castGID, rawID)
	if err != nil {
		return 0, 0, false, err
	}
	if l.lastFoundRowID > 0 && rowID > l.lastFoundRowID && gid <= l.lastFoundGID {
		return 0, 0, false, fmt.Errorf("%w: rowid %d has gid %d <= prior gid %d", errNonMonotonicFTS, rowID, gid, l.lastFoundGID)
	}
	return rowID, gid, true, nil
}

func (l *ftsRowLocator) readAtOrBefore(ctx context.Context, start, lower int64) (int64, int64, bool, error) {
	if start < lower {
		return 0, 0, false, nil
	}
	if gid, ok, err := l.readExact(ctx, start); err != nil || ok {
		return start, gid, ok, err
	}
	if start == lower {
		return 0, 0, false, nil
	}
	var rowID, castGID int64
	var rawID string
	err := l.atOrBeforeStmt.QueryRowContext(ctx, start-1, lower).Scan(&rowID, &castGID, &rawID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	gid, err := parseStrictFTSEntryGID(castGID, rawID)
	if err != nil {
		return 0, 0, false, err
	}
	if l.lastFoundRowID > 0 && rowID > l.lastFoundRowID && gid <= l.lastFoundGID {
		return 0, 0, false, fmt.Errorf("%w: rowid %d has gid %d <= prior gid %d", errNonMonotonicFTS, rowID, gid, l.lastFoundGID)
	}
	return rowID, gid, true, nil
}

// verifySampledMonotonicity spot-checks head/interior/tail sample points (and
// each sample's immediate successor) to reject non-monotonic ext_fts tables in O(1)
// before modifying any rows.
func (l *ftsRowLocator) verifySampledMonotonicity(ctx context.Context) error {
	if l.maxRowID <= 0 || l.minRowID <= 0 || l.minRowID > l.maxRowID {
		return nil
	}
	span := l.maxRowID - l.minRowID
	positions := make([]int64, 0, 18)
	addPos := func(p int64) {
		if p < l.minRowID {
			p = l.minRowID
		}
		if p > l.maxRowID {
			p = l.maxRowID
		}
		if len(positions) == 0 || positions[len(positions)-1] < p {
			positions = append(positions, p)
		}
	}
	const divisions = 8
	for i := int64(0); i <= divisions; i++ {
		p := l.minRowID + (span*i)/divisions
		addPos(p)
		if p < l.maxRowID {
			addPos(p + 1)
		}
	}

	var prevRowID, prevGID int64
	hasPrev := false
	for _, pos := range positions {
		rowID, gid, ok, err := l.readAtOrAfter(ctx, pos, l.maxRowID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if hasPrev {
			if rowID == prevRowID {
				continue
			}
			if rowID > prevRowID && gid <= prevGID {
				return fmt.Errorf("%w: sample rowid %d (gid=%d) <= rowid %d (gid=%d)", errNonMonotonicFTS, rowID, gid, prevRowID, prevGID)
			}
		}
		prevRowID, prevGID, hasPrev = rowID, gid, true
	}
	return nil
}

// locate finds targetGID inside [max(minRowID, lastFoundRowID+1), maxRowID]
// using predicted rowid + ±64 exponential galloping + binary search, strictly
// avoiding full-table WHERE entry_id = ? scans.
func (l *ftsRowLocator) locate(ctx context.Context, targetGID, estRowID int64) (ftsRowID int64, found bool, bestLoRow, bestLoGID int64, err error) {
	searchMin := l.minRowID
	if l.lastFoundRowID+1 > searchMin {
		searchMin = l.lastFoundRowID + 1
	}
	if l.maxRowID <= 0 || searchMin > l.maxRowID {
		return 0, false, 0, 0, nil
	}

	est := clampInt64(estRowID, searchMin, l.maxRowID)
	curRow := est
	curGID, ok, err := l.readExact(ctx, est)
	if err != nil {
		return 0, false, 0, 0, err
	}
	if !ok {
		curRow, curGID, ok, err = l.readAtOrAfter(ctx, est, l.maxRowID)
		if err != nil {
			return 0, false, 0, 0, err
		}
		if !ok {
			curRow, curGID, ok, err = l.readAtOrBefore(ctx, est-1, searchMin)
			if err != nil {
				return 0, false, 0, 0, err
			}
			if !ok {
				return 0, false, 0, 0, nil
			}
		}
	}
	if curGID == targetGID {
		return curRow, true, curRow, curGID, nil
	}

	var loRow, loGID, hiRow, hiGID int64
	if curGID < targetGID {
		loRow, loGID = curRow, curGID
		step := galleryPatchInitialGallop
		for loRow < l.maxRowID {
			probe := loRow + step
			if probe > l.maxRowID || probe < loRow {
				probe = l.maxRowID
			}
			pRow, pGID, ok, err := l.readAtOrBefore(ctx, probe, loRow+1)
			if err != nil {
				return 0, false, 0, 0, err
			}
			if !ok {
				if probe >= l.maxRowID {
					return 0, false, loRow, loGID, nil
				}
				pRow, pGID, ok, err = l.readAtOrAfter(ctx, probe+1, l.maxRowID)
				if err != nil {
					return 0, false, 0, 0, err
				}
				if !ok {
					return 0, false, loRow, loGID, nil
				}
			}
			if pGID <= loGID {
				return 0, false, 0, 0, fmt.Errorf("%w: rowid %d (gid=%d) <= rowid %d (gid=%d)", errNonMonotonicFTS, pRow, pGID, loRow, loGID)
			}
			if pGID == targetGID {
				return pRow, true, pRow, pGID, nil
			}
			if pGID > targetGID {
				hiRow, hiGID = pRow, pGID
				break
			}
			loRow, loGID = pRow, pGID
			if loRow >= l.maxRowID {
				return 0, false, loRow, loGID, nil
			}
			remain := l.maxRowID - loRow
			if step < remain/2 {
				step *= 2
			} else {
				step = remain
			}
		}
	} else {
		hiRow, hiGID = curRow, curGID
		step := galleryPatchInitialGallop
		for hiRow > searchMin {
			probe := hiRow - step
			if probe < searchMin || probe > hiRow {
				probe = searchMin
			}
			pRow, pGID, ok, err := l.readAtOrAfter(ctx, probe, hiRow-1)
			if err != nil {
				return 0, false, 0, 0, err
			}
			if !ok {
				if probe <= searchMin {
					break
				}
				pRow, pGID, ok, err = l.readAtOrBefore(ctx, probe-1, searchMin)
				if err != nil {
					return 0, false, 0, 0, err
				}
				if !ok {
					break
				}
			}
			if pGID >= hiGID {
				return 0, false, 0, 0, fmt.Errorf("%w: rowid %d (gid=%d) >= rowid %d (gid=%d)", errNonMonotonicFTS, pRow, pGID, hiRow, hiGID)
			}
			if pGID == targetGID {
				return pRow, true, pRow, pGID, nil
			}
			if pGID < targetGID {
				loRow, loGID = pRow, pGID
				break
			}
			hiRow, hiGID = pRow, pGID
			if hiRow <= searchMin {
				break
			}
			remain := hiRow - searchMin
			if step < remain/2 {
				step *= 2
			} else {
				step = remain
			}
		}
	}

	if loRow > 0 && hiRow > 0 {
		for loRow+1 < hiRow {
			mid := loRow + (hiRow-loRow)/2
			mRow, mGID, ok, err := l.readAtOrAfter(ctx, mid, hiRow-1)
			if err != nil {
				return 0, false, 0, 0, err
			}
			if !ok {
				mRow, mGID, ok, err = l.readAtOrBefore(ctx, mid-1, loRow+1)
				if err != nil {
					return 0, false, 0, 0, err
				}
				if !ok {
					break
				}
			}
			if mGID <= loGID || mGID >= hiGID {
				return 0, false, 0, 0, fmt.Errorf("%w: rowid %d (gid=%d) outside (%d, %d)", errNonMonotonicFTS, mRow, mGID, loGID, hiGID)
			}
			if mGID == targetGID {
				return mRow, true, mRow, mGID, nil
			}
			if mGID < targetGID {
				loRow, loGID = mRow, mGID
			} else {
				hiRow, hiGID = mRow, mGID
			}
		}
	}

	// Verify immediate neighbor order when absent so localized adjacent swaps
	// cannot silently miss an existing row and trigger a duplicate append.
	if hiRow > 0 && hiRow < l.maxRowID {
		nextRow, nextGID, ok, err := l.readAtOrAfter(ctx, hiRow+1, l.maxRowID)
		if err != nil {
			return 0, false, 0, 0, err
		}
		if ok && nextGID <= hiGID {
			return 0, false, 0, 0, fmt.Errorf("%w: rowid %d (gid=%d) <= rowid %d (gid=%d)", errNonMonotonicFTS, nextRow, nextGID, hiRow, hiGID)
		}
	}
	if loRow > searchMin {
		prevRow, prevGID, ok, err := l.readAtOrBefore(ctx, loRow-1, searchMin)
		if err != nil {
			return 0, false, 0, 0, err
		}
		if ok && prevGID >= loGID {
			return 0, false, 0, 0, fmt.Errorf("%w: rowid %d (gid=%d) >= rowid %d (gid=%d)", errNonMonotonicFTS, prevRow, prevGID, loRow, loGID)
		}
	}
	return 0, false, loRow, loGID, nil
}

func applyGalleryPatchTx(ctx context.Context, tx *sql.Tx, expectedCount int64, dirty []dirtyGalleryEntry) (int, error) {
	var minFTSRowID, maxPrePatchFTSRowID int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(rowid), 0), COALESCE(MAX(rowid), 0) FROM ext_fts`).Scan(&minFTSRowID, &maxPrePatchFTSRowID); err != nil {
		return 0, fmt.Errorf("read ext_fts rowid bounds: %w", err)
	}

	locator := ftsRowLocator{
		minRowID: minFTSRowID,
		maxRowID: maxPrePatchFTSRowID,
	}
	defer locator.close()

	var err error
	if locator.exactStmt, err = tx.PrepareContext(ctx, `SELECT CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid = ?`); err != nil {
		return 0, err
	}
	if locator.atOrAfterStmt, err = tx.PrepareContext(ctx, `SELECT rowid, CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid >= ? AND rowid <= ? ORDER BY rowid ASC LIMIT 1`); err != nil {
		return 0, err
	}
	if locator.atOrBeforeStmt, err = tx.PrepareContext(ctx, `SELECT rowid, CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid <= ? AND rowid >= ? ORDER BY rowid DESC LIMIT 1`); err != nil {
		return 0, err
	}

	if err := locator.verifySampledMonotonicity(ctx); err != nil {
		return 0, err
	}

	selEntryStmt, err := tx.PrepareContext(ctx, `SELECT rowid, norm_title, norm_alt FROM ext_entries WHERE entry_id = ?`)
	if err != nil {
		return 0, err
	}
	defer selEntryStmt.Close()

	updEntryStmt, err := tx.PrepareContext(ctx, `UPDATE ext_entries SET norm_title = ?, norm_alt = ? WHERE rowid = ?`)
	if err != nil {
		return 0, err
	}
	defer updEntryStmt.Close()

	ftsTextStmt, err := tx.PrepareContext(ctx, `SELECT text FROM ext_fts WHERE rowid = ?`)
	if err != nil {
		return 0, err
	}
	defer ftsTextStmt.Close()

	delFTSStmt, err := tx.PrepareContext(ctx, `DELETE FROM ext_fts WHERE rowid = ?`)
	if err != nil {
		return 0, err
	}
	defer delFTSStmt.Close()

	insFTSAtRowIDStmt, err := tx.PrepareContext(ctx, `INSERT INTO ext_fts(rowid, entry_id, text) VALUES(?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer insFTSAtRowIDStmt.Close()

	appendFTSStmt, err := tx.PrepareContext(ctx, `INSERT INTO ext_fts(entry_id, text) VALUES(?, ?)`)
	if err != nil {
		return 0, err
	}
	defer appendFTSStmt.Close()

	var (
		driftDelta     int64
		pendingAppends []dirtyGalleryEntry
		verifyRecords  []patchedFTSRecord
		patchedCount   int
	)

	for _, d := range dirty {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var entryRowID int64
		var curNormTitle, curNormAlt string
		if err := selEntryStmt.QueryRowContext(ctx, d.entryID).Scan(&entryRowID, &curNormTitle, &curNormAlt); err != nil {
			return 0, fmt.Errorf("lookup ext_entries entry_id=%s: %w", d.entryID, err)
		}

		mutated := false
		if curNormTitle != d.normTitle || curNormAlt != d.normAlt {
			if _, err := updEntryStmt.ExecContext(ctx, d.normTitle, d.normAlt, entryRowID); err != nil {
				return 0, fmt.Errorf("update ext_entries rowid=%d: %w", entryRowID, err)
			}
			mutated = true
		}

		ftsRowID, found, bestLoRow, bestLoGID, err := locator.locate(ctx, d.gid, entryRowID-driftDelta)
		if err != nil {
			return 0, err
		}
		if found {
			locator.lastFoundRowID = ftsRowID
			locator.lastFoundGID = d.gid
			driftDelta = entryRowID - ftsRowID

			var curFTSText string
			if err := ftsTextStmt.QueryRowContext(ctx, ftsRowID).Scan(&curFTSText); err != nil {
				return 0, fmt.Errorf("read ext_fts text rowid=%d: %w", ftsRowID, err)
			}
			if curFTSText != d.ftsText {
				if _, err := delFTSStmt.ExecContext(ctx, ftsRowID); err != nil {
					return 0, fmt.Errorf("delete ext_fts rowid=%d: %w", ftsRowID, err)
				}
				if d.ftsText != "" {
					if _, err := insFTSAtRowIDStmt.ExecContext(ctx, ftsRowID, d.entryID, d.ftsText); err != nil {
						return 0, fmt.Errorf("reinsert ext_fts rowid=%d: %w", ftsRowID, err)
					}
				}
				mutated = true
			}
			if d.ftsText != "" {
				verifyRecords = append(verifyRecords, patchedFTSRecord{
					rowID:    ftsRowID,
					entryID:  d.entryID,
					title:    d.title,
					titleJPN: d.titleJPN,
				})
			}
		} else {
			if bestLoRow > locator.lastFoundRowID {
				locator.lastFoundRowID = bestLoRow
				locator.lastFoundGID = bestLoGID
				driftDelta = entryRowID - bestLoRow
			} else {
				driftDelta++
			}
			if d.ftsText != "" {
				pendingAppends = append(pendingAppends, d)
				mutated = true
			}
		}
		if mutated {
			patchedCount++
		}
	}

	// Append entries that were absent from v1 ext_fts (e.g., standalone Kangxi
	// radicals that produced zero v1 tokens) only after all binary searches finish
	// so [minFTSRowID..maxPrePatchFTSRowID] monotonicity stays untouched.
	for _, d := range pendingAppends {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		res, err := appendFTSStmt.ExecContext(ctx, d.entryID, d.ftsText)
		if err != nil {
			return 0, fmt.Errorf("append ext_fts entry_id=%s: %w", d.entryID, err)
		}
		newRowID, err := res.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("read appended ext_fts rowid: %w", err)
		}
		verifyRecords = append(verifyRecords, patchedFTSRecord{
			rowID:    newRowID,
			entryID:  d.entryID,
			title:    d.title,
			titleJPN: d.titleJPN,
		})
	}

	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO ext_meta(key, value) VALUES('cjk_index_version', ?)`, sidecarCJKIndexVersion); err != nil {
		return 0, fmt.Errorf("update ext_meta cjk_index_version: %w", err)
	}

	// O(1) pre-commit verification: check total ext_entries count and spot-verify
	// up to 5 head/mid/tail patched FTS rows via direct rowid lookup and narrow MATCH.
	// Full-table FTS5 integrity-check is strictly prohibited in production. INVARIANT(§2.8, §5.15)
	var actualCount int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ext_entries`).Scan(&actualCount); err != nil {
		return 0, fmt.Errorf("verify ext_entries count: %w", err)
	}
	if actualCount != expectedCount {
		return 0, fmt.Errorf("ext_entries count mismatch after patch: got=%d want=%d", actualCount, expectedCount)
	}

	if err := verifyPatchedFTSSpotSamples(ctx, tx, verifyRecords); err != nil {
		return 0, err
	}

	return patchedCount, nil
}

func verifyPatchedFTSSpotSamples(ctx context.Context, tx *sql.Tx, records []patchedFTSRecord) error {
	n := len(records)
	if n == 0 {
		return nil
	}
	var sampleIdxs []int
	addIdx := func(idx int) {
		if idx < 0 || idx >= n {
			return
		}
		for _, existing := range sampleIdxs {
			if existing == idx {
				return
			}
		}
		sampleIdxs = append(sampleIdxs, idx)
	}
	if n <= galleryPatchMaxSpotSamples {
		for i := 0; i < n; i++ {
			addIdx(i)
		}
	} else {
		addIdx(0)
		addIdx(n / 4)
		addIdx(n / 2)
		addIdx((3 * n) / 4)
		addIdx(n - 1)
	}

	for _, idx := range sampleIdxs {
		rec := records[idx]
		var gotEntryID string
		if err := tx.QueryRowContext(ctx, `SELECT entry_id FROM ext_fts WHERE rowid = ?`, rec.rowID).Scan(&gotEntryID); err != nil {
			return fmt.Errorf("spot-verify ext_fts rowid=%d: %w", rec.rowID, err)
		}
		if gotEntryID != rec.entryID {
			return fmt.Errorf("spot-verify ext_fts rowid=%d entry_id=%q want %q", rec.rowID, gotEntryID, rec.entryID)
		}
		if matchExpr := pickNarrowFTSPhrase(rec.title, rec.titleJPN); matchExpr != "" {
			var matched int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM ext_fts WHERE ext_fts MATCH ? AND rowid = ? LIMIT 1`, matchExpr, rec.rowID).Scan(&matched); err != nil {
				return fmt.Errorf("spot-verify ext_fts MATCH rowid=%d: %w", rec.rowID, err)
			}
			if matched != 1 {
				return fmt.Errorf("spot-verify ext_fts MATCH rowid=%d returned %d", rec.rowID, matched)
			}
		}
	}
	return nil
}

func pickNarrowFTSPhrase(title, titleJPN string) string {
	p1 := cjk.FTSQueryPhrase(title)
	p2 := cjk.FTSQueryPhrase(titleJPN)
	if len(p2) > len(p1) {
		return p2
	}
	return p1
}

func clampInt64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func surgicalPatchThreshold() int64 {
	return atomic.LoadInt64(&sidecarSurgicalPatchThreshold)
}
