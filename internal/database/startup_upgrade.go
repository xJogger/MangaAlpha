package database

// INVARIANT(§2.3, §2.5, §2.9)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/providercap"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

const (
	shortIDReadySettingKey     = "short_id_v1_ready"
	seriesSortKeysV2SettingKey = "series_sort_keys_v2"
	bookVersionV2SettingKey    = "book_version_v2_ready"

	bookVersionV2PendingTableDDL = `
CREATE TABLE IF NOT EXISTS book_version_v2_pending (
	book_id TEXT PRIMARY KEY,
	old_version TEXT NOT NULL
)`

	startupUpgradeTaskName  = "main_db_upgrade"
	startupUpgradeTaskLabel = "升级主数据库索引与短 ID"

	startupUpgradeBookChunkSize   = 10000
	startupUpgradeSeriesChunkSize = 5000
	startupUpgradeUnionChunkSize  = 10000
	historicalClusterGap          = 15 * time.Minute

	subStageAlignSeriesThumbnails = "对齐系列缩略图版本 (1/5)"
	subStageAlignBookThumbnails   = "对齐单卷缩略图版本 (2/5)"
	subStageAlignZipIndexes       = "对齐归档索引版本 (3/5)"
	subStageAlignBookMetadata     = "对齐单卷元数据版本 (4/5)"
	subStageAlignEPUBLayout       = "对齐 EPUB 排版版本 (5/5)"
)

var bookVersionMigrationChunkSize = 5000

var clientSettingsSeriesPrefixes = []string{
	"webui.reader.series.",
	"android.reader.series.",
	"android.reader.eink.series.",
}

func settingEqualsDB(db *sql.DB, key, want string) (bool, error) {
	var val string
	err := db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return val == want, nil
}

func isStartupUpgradeReadyDB(db *sql.DB) (bool, error) {
	shortReady, err := settingEqualsDB(db, shortIDReadySettingKey, "1")
	if err != nil || !shortReady {
		return false, err
	}
	return settingEqualsDB(db, seriesSortKeysV2SettingKey, "1")
}

func hasPendingStartupUpgradeDataDB(db *sql.DB) (bool, error) {
	checks := []struct {
		table string
		query string
	}{
		{"books", `SELECT EXISTS(SELECT 1 FROM books LIMIT 1)`},
		{"series", `SELECT EXISTS(SELECT 1 FROM series LIMIT 1)`},
		{"libraries", `SELECT EXISTS(SELECT 1 FROM libraries WHERE short_id='' LIMIT 1)`},
		{"collections", `SELECT EXISTS(SELECT 1 FROM collections WHERE short_id='' LIMIT 1)`},
		{"readlists", `SELECT EXISTS(SELECT 1 FROM readlists WHERE short_id='' LIMIT 1)`},
	}
	for _, c := range checks {
		ok, err := tableExists(db, c.table)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		var exists int
		if err := db.QueryRow(c.query).Scan(&exists); err != nil {
			return false, err
		}
		if exists != 0 {
			return true, nil
		}
	}
	return false, nil
}

func ensureShortIDAndBookSortIndexes(db *sql.DB) error {
	booksExists, err := tableExists(db, "books")
	if err != nil {
		return err
	}
	if !booksExists {
		return nil
	}
	ready, err := isStartupUpgradeReadyDB(db)
	if err != nil {
		return err
	}
	if ready {
		if _, err := db.Exec(booksSortKeyIndexes); err != nil {
			return err
		}
		if _, err := db.Exec(shortIDPartialIndexes); err != nil {
			return err
		}
		return nil
	}
	hasData, err := hasPendingStartupUpgradeDataDB(db)
	if err != nil {
		return err
	}
	if hasData {
		// Non-empty legacy DB: leave heavy index drop/create to RunStartupUpgrade
		// so the main startup path stays <50ms with zero large-table scans.
		return nil
	}
	// Empty / brand-new database: swap any legacy book expression indexes and
	// create all physical sort + partial short_id indexes in <1ms.
	for _, stmt := range []string{
		`DROP INDEX IF EXISTS idx_books_sort_mod`,
		`DROP INDEX IF EXISTS idx_books_sort_cre`,
		`DROP INDEX IF EXISTS idx_books_lib_sort_mod`,
		`DROP INDEX IF EXISTS idx_books_lib_sort_cre`,
		booksSortKeyIndexes,
		shortIDPartialIndexes,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	now := nowText()
	for _, key := range []string{shortIDReadySettingKey, seriesSortKeysV2SettingKey, bookVersionV2SettingKey, "series_rollups_v1"} {
		if _, err := db.Exec(`
INSERT INTO settings(key,value,updated_at) VALUES(?,'1',?)
ON CONFLICT(key) DO UPDATE SET value='1',updated_at=excluded.updated_at`, key, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) startupUpgradeNeeds(ctx context.Context) (needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS bool, err error) {
	if s == nil || s.db == nil {
		return false, false, false, false, nil
	}
	var shortVal, sortVal, bookVerVal string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, shortIDReadySettingKey).Scan(&shortVal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, false, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, seriesSortKeysV2SettingKey).Scan(&sortVal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, false, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, bookVersionV2SettingKey).Scan(&bookVerVal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, false, err
	}
	needsFused = shortVal != "1" || sortVal != "1"
	needsBookVerV2 = !needsFused && bookVerVal != "1"
	needSeriesFTS, needBooksFTS, err = s.searchFTSUpgradeState(ctx)
	if err != nil {
		return false, false, false, false, err
	}
	return needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, nil
}

// NeedsStartupUpgrade reports whether this main database still requires the
// one-time fused TSID + two-level sort-key upgrade, derived book-version
// alignment, or a main-DB FTS5 rebuild (lagging FTS version, shifted rowid
// anchors, or missing/empty FTS index).
func (s *Store) NeedsStartupUpgrade(ctx context.Context) (bool, error) {
	needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, err := s.startupUpgradeNeeds(ctx)
	if err != nil {
		return false, err
	}
	return needsFused || needsBookVerV2 || needSeriesFTS || needBooksFTS, nil
}

// StartStartupUpgradeIfNeeded launches RunStartupUpgrade on a background
// goroutine bound to Store.Close() when an upgrade is pending. It returns true
// if a goroutine was launched.
func (s *Store) StartStartupUpgradeIfNeeded(gate *upgrade.Gate) bool {
	if s == nil || !s.upgrade.pending.Load() {
		return false
	}
	if gate != nil {
		gate.RegisterTask(startupUpgradeTaskName, startupUpgradeTaskLabel)
	}
	s.upgrade.wg.Add(1)
	go func() {
		defer s.upgrade.wg.Done()
		stopCtx := s.ftsLifecycleContext()
		if err := s.RunStartupUpgrade(stopCtx, gate); err != nil && stopCtx.Err() == nil && gate != nil {
			gate.MarkFailed(err)
		}
	}()
	return true
}

// countBookDerivedVersionRows counts the rows scanned by the 5-table derived
// book-version alignment pass using covering indexes only (zip_indexes strictly
// via idx_zip_indexes_summary; books EPUB state strictly via partial index
// idx_books_epub_state_nonempty).
func (s *Store) countBookDerivedVersionRows(ctx context.Context) (int64, error) {
	queries := []string{
		`SELECT COUNT(*) FROM series_thumbnails`,
		`SELECT COUNT(*) FROM book_thumbnails`,
		`SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary`,
		`SELECT COUNT(*) FROM book_metadata`,
		`SELECT COUNT(*) FROM books INDEXED BY idx_books_epub_state_nonempty WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`,
	}
	var total int64
	for _, q := range queries {
		var n int64
		if err := s.db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			return 0, fmt.Errorf("count derived book version rows: %w", err)
		}
		total += n
	}
	return total, nil
}

// RunStartupUpgrade executes the one-time fused single-pass migration and any
// pending main-DB FTS5 rebuild/drain before UpgradeMaintenanceGate opens. It is
// idempotent, crash-recoverable, serializes concurrent callers, cancels cleanly
// when either ctx or Store.Close() stops, guarantees ftsSeriesReady &&
// ftsBooksReady == true on success, and reports progress to gate (if non-nil)
// without calling gate.MarkReady().
func (s *Store) RunStartupUpgrade(ctx context.Context, gate *upgrade.Gate) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.upgrade.wg.Add(1)
	defer s.upgrade.wg.Done()

	s.upgrade.mu.Lock()
	defer s.upgrade.mu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if stopCtx := s.ftsLifecycleContext(); stopCtx != nil {
		stop := context.AfterFunc(stopCtx, cancel)
		defer stop()
	}

	needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, err := s.startupUpgradeNeeds(runCtx)
	if err != nil {
		return err
	}
	if !needsFused && !needsBookVerV2 && !needSeriesFTS && !needBooksFTS {
		s.setSeriesFTSReady(true)
		s.setBooksFTSReady(true)
		if err := s.DrainSearchFTSDirty(runCtx); err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
		s.upgrade.pending.Store(false)
		if gate != nil {
			gate.FinishTask(startupUpgradeTaskName, nil)
		}
		return s.SeedTSIDFloor(runCtx)
	}

	if gate != nil {
		gate.RegisterTask(startupUpgradeTaskName, startupUpgradeTaskLabel)
	}

	// Estimate progress denominator via rightmost PK seeks + covering-index counts
	// for the 5-table derived book-version alignment pass (zero full-table overflow scans).
	var maxBookRowID, maxSeriesRowID int64
	_ = s.db.QueryRowContext(runCtx, `SELECT COALESCE(MAX(rowid), 0) FROM books`).Scan(&maxBookRowID)
	_ = s.db.QueryRowContext(runCtx, `SELECT COALESCE(MAX(rowid), 0) FROM series`).Scan(&maxSeriesRowID)
	var derivedTotal int64
	if needsFused || needsBookVerV2 {
		derivedTotal, err = s.countBookDerivedVersionRows(runCtx)
		if err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
	}
	var rowsTotal int64
	if needsFused {
		rowsTotal += maxBookRowID + maxSeriesRowID
	}
	if needsFused || needsBookVerV2 {
		rowsTotal += derivedTotal
	}
	if needSeriesFTS {
		rowsTotal += maxSeriesRowID
	}
	if needBooksFTS {
		rowsTotal += maxBookRowID
	}
	if rowsTotal <= 0 {
		rowsTotal = 1
	}

	var doneBase int64
	var preRecordedOldVers map[string]string
	if needsFused {
		preRecordedOldVers, err = s.runFusedStartupUpgrade(runCtx, gate, doneBase, rowsTotal, maxBookRowID, maxSeriesRowID)
		if err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
		doneBase += maxBookRowID + maxSeriesRowID
	}

	if needsFused || needsBookVerV2 {
		if gate != nil {
			gate.UpdateSubStageProgress(startupUpgradeTaskName, subStageAlignSeriesThumbnails, doneBase, rowsTotal, "aligning derived book versions")
		}
		if err := s.runBookVersionV2UpgradeWithProgress(runCtx, preRecordedOldVers, func(subStage string, processed int64) {
			if gate != nil {
				clamped := processed
				if derivedTotal > 0 && clamped > derivedTotal {
					clamped = derivedTotal
				}
				gate.UpdateSubStageProgress(startupUpgradeTaskName, subStage, doneBase+clamped, rowsTotal, "aligning derived book versions")
			}
		}); err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
		doneBase += derivedTotal
	}

	if needSeriesFTS {
		if gate != nil {
			gate.UpdateSubStageProgress(startupUpgradeTaskName, "重建系列全文检索索引", doneBase, rowsTotal, "rebuilding series full-text search index")
		}
		if err := s.rebuildSeriesFTSWithProgress(runCtx, func(lastRowID int64) {
			if gate != nil {
				gate.UpdateSubStageProgress(startupUpgradeTaskName, "重建系列全文检索索引", doneBase+min(lastRowID, maxSeriesRowID), rowsTotal, "rebuilding series full-text search index")
			}
		}); err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
		s.setSeriesFTSReady(true)
		doneBase += maxSeriesRowID
	} else {
		s.setSeriesFTSReady(true)
	}

	if needBooksFTS {
		if gate != nil {
			gate.UpdateSubStageProgress(startupUpgradeTaskName, "重建单卷全文检索索引", doneBase, rowsTotal, "rebuilding books full-text search index")
		}
		if err := s.rebuildBooksFTSWithProgress(runCtx, func(lastRowID int64) {
			if gate != nil {
				gate.UpdateSubStageProgress(startupUpgradeTaskName, "重建单卷全文检索索引", doneBase+min(lastRowID, maxBookRowID), rowsTotal, "rebuilding books full-text search index")
			}
		}); err != nil {
			if gate != nil {
				gate.FinishTask(startupUpgradeTaskName, err)
			}
			return err
		}
		s.setBooksFTSReady(true)
		doneBase += maxBookRowID
	} else {
		s.setBooksFTSReady(true)
	}

	if gate != nil {
		gate.UpdateSubStageProgress(startupUpgradeTaskName, "清空待同步检索队列", rowsTotal, rowsTotal, "draining pending search index queue")
	}
	if err := s.DrainSearchFTSDirty(runCtx); err != nil {
		if gate != nil {
			gate.FinishTask(startupUpgradeTaskName, err)
		}
		return err
	}

	if gate != nil {
		gate.FinishTask(startupUpgradeTaskName, nil)
	}
	s.upgrade.pending.Store(false)
	return s.SeedTSIDFloor(runCtx)
}

type historicalScanWindow struct {
	start    time.Time
	end      time.Time
	batchStr string
}

type historicalTimeCluster struct {
	start    time.Time
	end      time.Time
	batchStr string
}

type historicalBatchResolver struct {
	windows  map[string][]historicalScanWindow
	clusters map[string][]historicalTimeCluster
}

func newHistoricalBatchResolver(windows map[string][]historicalScanWindow) *historicalBatchResolver {
	return &historicalBatchResolver{
		windows:  windows,
		clusters: make(map[string][]historicalTimeCluster),
	}
}

func (r *historicalBatchResolver) resolve(libID, rawCreated string, fallback time.Time) string {
	trimmed := strings.TrimSpace(rawCreated)
	if trimmed == "" {
		return FormatBatchMillis(fallback)
	}
	ts, ok := parseFlexibleTimestamp(trimmed)
	if !ok || ts.IsZero() {
		return NormalizeStoredBatchMillis(trimmed, time.Time{})
	}
	for _, w := range r.windows[libID] {
		if !ts.Before(w.start) && !ts.After(w.end) {
			return w.batchStr
		}
	}
	clusters := r.clusters[libID]
	for i := range clusters {
		c := &clusters[i]
		if !ts.Before(c.start.Add(-historicalClusterGap)) && !ts.After(c.end.Add(historicalClusterGap)) {
			if ts.Before(c.start) {
				c.start = ts
			}
			if ts.After(c.end) {
				c.end = ts
			}
			return c.batchStr
		}
	}
	batchStr := FormatBatchMillis(ts)
	r.clusters[libID] = append(clusters, historicalTimeCluster{
		start:    ts,
		end:      ts,
		batchStr: batchStr,
	})
	return batchStr
}

type upgradeBookRow struct {
	rowID            int64
	id               string
	shortID          string
	seriesID         string
	libraryID        string
	fileID           string
	name             string
	size             int64
	sha1             string
	createdAt        string
	contentUpdatedAt string
	fileCreatedAt    string
	fileModifiedAt   string
	parsedCreated    time.Time
	hasParsedCreated bool
}

type upgradeSourceBookMeta struct {
	createdAt        string
	contentUpdatedAt string
	fileCreatedAt    string
	fileModifiedAt   string
}

type upgradeSeriesAgg struct {
	cnt           int
	maxMod        string
	maxCre        string
	minBookBatch  string
	maxContentUpd string
}

type upgradeSeriesRow struct {
	rowID          int64
	id             string
	shortID        string
	libraryID      string
	createdAt      string
	fileModifiedAt string
}

func (s *Store) runFusedStartupUpgrade(ctx context.Context, gate *upgrade.Gate, progressBase, rowsTotal, maxBookRowID, maxSeriesRowID int64) (preRecordedOldVers map[string]string, retErr error) {
	now := time.Now().UTC()
	preRecordedOldVers = make(map[string]string)

	// Run fused startup migration on an isolated ephemeral heavy-task connection
	// with dynamic cache_size on large DBs (>= 4 MiB) so resident Store.db pooled
	// connections stay permanently locked at defaultSQLiteCacheSizeKB (-16384 KiB).
	if err := s.withHeavyTaskConnIfLarge(ctx, heavyTaskConnOptions{}, func(conn *sql.Conn) error {
		return runFusedStartupUpgradeOnConn(ctx, conn, now, gate, progressBase, rowsTotal, maxBookRowID, maxSeriesRowID, preRecordedOldVers)
	}); err != nil {
		return nil, err
	}
	return preRecordedOldVers, nil
}

func runFusedStartupUpgradeOnConn(ctx context.Context, conn *sql.Conn, now time.Time, gate *upgrade.Gate, progressBase, rowsTotal, maxBookRowID, maxSeriesRowID int64, preRecordedOldVers map[string]string) error {
	// Step 1: Enter bulk_mode=1 with guaranteed rollback reset if aborted early.
	bulkCleared := false
	if _, err := conn.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
		return fmt.Errorf("enter bulk_mode: %w", err)
	}
	defer func() {
		if !bulkCleared {
			resetCtx, resetCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer resetCancel()
			_, _ = conn.ExecContext(resetCtx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`)
		}
	}()

	fusedPhaseTotal := maxBookRowID + maxSeriesRowID
	if rowsTotal <= 0 {
		rowsTotal = max(fusedPhaseTotal, 1)
	}
	reportProgress := func(subStage string, done int64, msg string) {
		if gate != nil {
			gate.UpdateSubStageProgress(startupUpgradeTaskName, subStage, progressBase+done, rowsTotal, msg)
		}
	}
	reportProgress("加载书库与扫描历史", 0, "loading scan history and libraries")

	// Step 2: Load libraries (identify union libraries) + completed scan_runs windows.
	isUnionLib := make(map[string]bool)
	if err := func() error {
		rows, err := conn.QueryContext(ctx, `SELECT id, provider_type FROM libraries`)
		if err != nil {
			return fmt.Errorf("load libraries: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var libID, prov string
			if err := rows.Scan(&libID, &prov); err != nil {
				return err
			}
			if providercap.Spec(normalizeScannedProvider(prov)).IsUnion {
				isUnionLib[libID] = true
			}
		}
		return rows.Err()
	}(); err != nil {
		return err
	}

	windows := make(map[string][]historicalScanWindow)
	if err := func() error {
		rows, err := conn.QueryContext(ctx, `
SELECT COALESCE(library_id,''), COALESCE(started_at,''), COALESCE(completed_at,'')
FROM scan_runs
WHERE status IN ('success','completed') AND COALESCE(started_at,'')<>'' AND COALESCE(completed_at,'')<>''
ORDER BY started_at ASC`)
		if err != nil {
			return fmt.Errorf("load scan_runs windows: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var libID, startRaw, endRaw string
			if err := rows.Scan(&libID, &startRaw, &endRaw); err != nil {
				return err
			}
			st, ok1 := parseFlexibleTimestamp(startRaw)
			en, ok2 := parseFlexibleTimestamp(endRaw)
			if !ok1 || !ok2 || st.IsZero() || en.IsZero() || en.Before(st) {
				continue
			}
			windows[libID] = append(windows[libID], historicalScanWindow{
				start:    st.Add(-1 * time.Second),
				end:      en.Add(5 * time.Second),
				batchStr: FormatBatchMillis(st),
			})
		}
		return rows.Err()
	}(); err != nil {
		return err
	}
	batchResolver := newHistoricalBatchResolver(windows)

	// Step 3: Backfill short_id on small tables (libraries, collections, readlists).
	if err := backfillSmallTableShortIDs(ctx, conn, "libraries"); err != nil {
		return fmt.Errorf("backfill libraries short_id: %w", err)
	}
	if err := backfillSmallTableShortIDs(ctx, conn, "collections"); err != nil {
		return fmt.Errorf("backfill collections short_id: %w", err)
	}
	if err := backfillSmallTableShortIDs(ctx, conn, "readlists"); err != nil {
		return fmt.Errorf("backfill readlists short_id: %w", err)
	}

	// Preload union source mappings only when union libraries exist.
	var hasUnionLayers int
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM union_layers LIMIT 1)`).Scan(&hasUnionLayers); err != nil {
		return err
	}
	unionBookWinner := make(map[string]string)
	neededSourceBooks := make(map[string]struct{})
	unionSeriesSources := make(map[string][]string)
	neededSourceSeries := make(map[string]struct{})
	if hasUnionLayers != 0 {
		if err := preloadUnionBookWinners(ctx, conn, unionBookWinner, neededSourceBooks); err != nil {
			return fmt.Errorf("preload union_book_sources: %w", err)
		}
		if err := preloadUnionSeriesSources(ctx, conn, unionSeriesSources, neededSourceSeries); err != nil {
			return fmt.Errorf("preload union_series_sources: %w", err)
		}
	}

	// Step 4: Drop the 4 legacy expression book sort indexes (and idx_books_short_id if partial run)
	// before bulk-updating books so SQLite avoids per-row index churn.
	// Also ensure the crash-recoverable book_version_v2_pending staging table exists
	// before mutating books.file_modified_at so retries never lose pre-upgrade versions.
	if _, err := conn.ExecContext(ctx, bookVersionV2PendingTableDDL); err != nil {
		return fmt.Errorf("create book_version_v2_pending: %w", err)
	}
	reportProgress("清理旧版单卷索引", 0, "dropping legacy book indexes")
	for _, stmt := range []string{
		`DROP INDEX IF EXISTS idx_books_sort_mod`,
		`DROP INDEX IF EXISTS idx_books_sort_cre`,
		`DROP INDEX IF EXISTS idx_books_lib_sort_mod`,
		`DROP INDEX IF EXISTS idx_books_lib_sort_cre`,
		`DROP INDEX IF EXISTS idx_books_short_id`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("drop legacy book index: %w", err)
		}
	}

	// Step 5: Single-pass PK cursor scan of books (WHERE rowid > ? ORDER BY rowid ASC LIMIT 10000),
	// accumulating per-series rollups in memory in the same pass (zero second GROUP BY scan).
	sourceBookMeta := make(map[string]upgradeSourceBookMeta, len(neededSourceBooks))
	seriesAggs := make(map[string]*upgradeSeriesAgg)
	accumulateSeriesAgg := func(seriesID, cleanMod, cleanCre, batchCreated, contentUpd string) {
		agg := seriesAggs[seriesID]
		if agg == nil {
			agg = &upgradeSeriesAgg{}
			seriesAggs[seriesID] = agg
		}
		agg.cnt++
		if cleanMod != "" && (agg.maxMod == "" || cleanMod > agg.maxMod) {
			agg.maxMod = cleanMod
		}
		if cleanCre != "" && (agg.maxCre == "" || cleanCre > agg.maxCre) {
			agg.maxCre = cleanCre
		}
		if batchCreated != "" && (agg.minBookBatch == "" || batchCreated < agg.minBookBatch) {
			agg.minBookBatch = batchCreated
		}
		if contentUpd != "" && (agg.maxContentUpd == "" || contentUpd > agg.maxContentUpd) {
			agg.maxContentUpd = contentUpd
		}
	}

	var deferredUnionBooks []upgradeBookRow
	var lastBookRowID int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := loadBookUpgradeChunk(ctx, conn, lastBookRowID, startupUpgradeBookChunkSize)
		if err != nil {
			return fmt.Errorf("scan books chunk after rowid %d: %w", lastBookRowID, err)
		}
		if len(chunk) == 0 {
			break
		}
		lastBookRowID = chunk[len(chunk)-1].rowID

		// Sort physical indices by (library_id, created_at ASC) before assigning 15-min
		// clusters so out-of-order timestamps inside a batch anchor on the earliest time.
		physIdx := make([]int, 0, len(chunk))
		var existingShortIDs []string
		needMint := 0
		for i := range chunk {
			b := &chunk[i]
			if id.IsCanonicalTSID(b.shortID) {
				existingShortIDs = append(existingShortIDs, b.shortID)
			} else if id.IsCanonicalTSID(b.id) {
				b.shortID = b.id
				existingShortIDs = append(existingShortIDs, b.shortID)
			} else {
				needMint++
			}
			if !isUnionLib[b.libraryID] {
				physIdx = append(physIdx, i)
			}
		}
		if len(existingShortIDs) > 0 {
			id.SeedTSIDFloorFromStrings(existingShortIDs...)
		}
		var minted []string
		if needMint > 0 {
			minted = id.MintTSIDBatch(needMint)
		}
		mintPos := 0
		for i := range chunk {
			if chunk[i].shortID == "" {
				chunk[i].shortID = minted[mintPos]
				mintPos++
			}
		}

		slices.SortStableFunc(physIdx, func(a, b int) int {
			ba, bb := &chunk[a], &chunk[b]
			if ba.libraryID != bb.libraryID {
				return strings.Compare(ba.libraryID, bb.libraryID)
			}
			if ba.hasParsedCreated && bb.hasParsedCreated {
				if ba.parsedCreated.Before(bb.parsedCreated) {
					return -1
				}
				if ba.parsedCreated.After(bb.parsedCreated) {
					return 1
				}
			}
			return strings.Compare(ba.createdAt, bb.createdAt)
		})

		type bookUpdate struct {
			rowID            int64
			shortID          string
			createdAt        string
			updateCreatedAt  bool
			fileCreatedAt    sql.NullString
			fileModifiedAt   sql.NullString
			contentUpdatedAt string
			sortCreatedAt    string
			sortModifiedAt   string
		}
		updates := make([]bookUpdate, 0, len(chunk))
		var chunkPending []pendingBookVersion
		physResolved := make(map[int]string, len(physIdx))
		for _, idx := range physIdx {
			b := &chunk[idx]
			physResolved[idx] = batchResolver.resolve(b.libraryID, b.createdAt, now)
		}

		for i := range chunk {
			b := &chunk[i]
			cleanFileCre := SanitizeFileTimeString(b.fileCreatedAt, now)
			cleanFileMod := SanitizeFileTimeString(b.fileModifiedAt, now)

			if isUnionLib[b.libraryID] {
				if winSrcID := unionBookWinner[b.id]; winSrcID != "" {
					srcMeta, ok := sourceBookMeta[winSrcID]
					if !ok {
						deferredUnionBooks = append(deferredUnionBooks, *b)
						continue
					}
					effCre := firstNonEmpty(cleanFileCre, srcMeta.fileCreatedAt)
					effMod := firstNonEmpty(cleanFileMod, srcMeta.fileModifiedAt)
					if oldVer, changed := recordPreUpgradeBookVersion(preRecordedOldVers, *b, effMod); changed {
						chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: oldVer})
					}
					sortCre := BuildBookSortCreatedAt(srcMeta.createdAt, effCre, effMod, now)
					sortMod := BuildBookSortModifiedAt(srcMeta.contentUpdatedAt, effMod, now)
					updates = append(updates, bookUpdate{
						rowID:            b.rowID,
						shortID:          b.shortID,
						createdAt:        srcMeta.createdAt,
						updateCreatedAt:  srcMeta.createdAt != "",
						fileCreatedAt:    nullableString(effCre),
						fileModifiedAt:   nullableString(effMod),
						contentUpdatedAt: srcMeta.contentUpdatedAt,
						sortCreatedAt:    sortCre,
						sortModifiedAt:   sortMod,
					})
					accumulateSeriesAgg(b.seriesID, effMod, effCre, srcMeta.createdAt, srcMeta.contentUpdatedAt)
					continue
				}
				// Orphan union book fallback: treat via its own timestamps.
				batchCreated := batchResolver.resolve(b.libraryID, b.createdAt, now)
				contentUpd := batchCreated
				if strings.TrimSpace(b.contentUpdatedAt) != "" {
					contentUpd = NormalizeStoredBatchMillis(b.contentUpdatedAt, now)
				}
				if oldVer, changed := recordPreUpgradeBookVersion(preRecordedOldVers, *b, cleanFileMod); changed {
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: oldVer})
				}
				sortCre := BuildBookSortCreatedAt(batchCreated, cleanFileCre, cleanFileMod, now)
				sortMod := BuildBookSortModifiedAt(contentUpd, cleanFileMod, now)
				updates = append(updates, bookUpdate{
					rowID:            b.rowID,
					shortID:          b.shortID,
					fileCreatedAt:    nullableString(cleanFileCre),
					fileModifiedAt:   nullableString(cleanFileMod),
					contentUpdatedAt: contentUpd,
					sortCreatedAt:    sortCre,
					sortModifiedAt:   sortMod,
				})
				accumulateSeriesAgg(b.seriesID, cleanFileMod, cleanFileCre, batchCreated, contentUpd)
				continue
			}

			batchCreated := physResolved[i]
			contentUpd := batchCreated
			if strings.TrimSpace(b.contentUpdatedAt) != "" {
				contentUpd = NormalizeStoredBatchMillis(b.contentUpdatedAt, now)
			}
			if oldVer, changed := recordPreUpgradeBookVersion(preRecordedOldVers, *b, cleanFileMod); changed {
				chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: oldVer})
			}
			sortCre := BuildBookSortCreatedAt(batchCreated, cleanFileCre, cleanFileMod, now)
			sortMod := BuildBookSortModifiedAt(contentUpd, cleanFileMod, now)
			if _, needed := neededSourceBooks[b.id]; needed {
				sourceBookMeta[b.id] = upgradeSourceBookMeta{
					createdAt:        batchCreated,
					contentUpdatedAt: contentUpd,
					fileCreatedAt:    cleanFileCre,
					fileModifiedAt:   cleanFileMod,
				}
			}
			updates = append(updates, bookUpdate{
				rowID:            b.rowID,
				shortID:          b.shortID,
				fileCreatedAt:    nullableString(cleanFileCre),
				fileModifiedAt:   nullableString(cleanFileMod),
				contentUpdatedAt: contentUpd,
				sortCreatedAt:    sortCre,
				sortModifiedAt:   sortMod,
			})
			accumulateSeriesAgg(b.seriesID, cleanFileMod, cleanFileCre, batchCreated, contentUpd)
		}

		if len(updates) > 0 {
			if err := func() error {
				mtx, err := beginConnTx(ctx, conn)
				if err != nil {
					return err
				}
				defer mtx.Rollback()
				stmtPhys, err := mtx.tx.PrepareContext(ctx, `
UPDATE books
SET short_id=?, file_created_at=?, file_modified_at=?, content_updated_at=?, sort_created_at=?, sort_modified_at=?
WHERE rowid=?`)
				if err != nil {
					return err
				}
				defer stmtPhys.Close()
				stmtUnion, err := mtx.tx.PrepareContext(ctx, `
UPDATE books
SET short_id=?, created_at=?, file_created_at=?, file_modified_at=?, content_updated_at=?, sort_created_at=?, sort_modified_at=?
WHERE rowid=?`)
				if err != nil {
					return err
				}
				defer stmtUnion.Close()
				for _, u := range updates {
					if u.updateCreatedAt {
						_, err = stmtUnion.ExecContext(ctx, u.shortID, u.createdAt, u.fileCreatedAt, u.fileModifiedAt, u.contentUpdatedAt, u.sortCreatedAt, u.sortModifiedAt, u.rowID)
					} else {
						_, err = stmtPhys.ExecContext(ctx, u.shortID, u.fileCreatedAt, u.fileModifiedAt, u.contentUpdatedAt, u.sortCreatedAt, u.sortModifiedAt, u.rowID)
					}
					if err != nil {
						return fmt.Errorf("update book rowid %d: %w", u.rowID, err)
					}
				}
				_ = stmtPhys.Close()
				_ = stmtUnion.Close()
				if len(chunkPending) > 0 {
					if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
						return err
					}
				}
				return mtx.Commit()
			}(); err != nil {
				return err
			}
		}

		reportProgress("升级单卷短 ID 与排序键", min(lastBookRowID, maxBookRowID), "upgrading books short_id and sort keys")
		if len(chunk) < startupUpgradeBookChunkSize {
			break
		}
	}

	// Flush any deferred union books whose winning physical source had a higher rowid.
	for start := 0; start < len(deferredUnionBooks); start += startupUpgradeBookChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+startupUpgradeBookChunkSize, len(deferredUnionBooks))
		batch := deferredUnionBooks[start:end]
		if err := func() error {
			mtx, err := beginConnTx(ctx, conn)
			if err != nil {
				return err
			}
			defer mtx.Rollback()
			stmt, err := mtx.tx.PrepareContext(ctx, `
UPDATE books
SET short_id=?, created_at=?, file_created_at=?, file_modified_at=?, content_updated_at=?, sort_created_at=?, sort_modified_at=?
WHERE rowid=?`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			var chunkPending []pendingBookVersion
			for _, b := range batch {
				cleanFileCre := SanitizeFileTimeString(b.fileCreatedAt, now)
				cleanFileMod := SanitizeFileTimeString(b.fileModifiedAt, now)
				var batchCreated, contentUpd string
				if srcMeta, ok := sourceBookMeta[unionBookWinner[b.id]]; ok {
					batchCreated = srcMeta.createdAt
					contentUpd = srcMeta.contentUpdatedAt
					cleanFileCre = firstNonEmpty(cleanFileCre, srcMeta.fileCreatedAt)
					cleanFileMod = firstNonEmpty(cleanFileMod, srcMeta.fileModifiedAt)
				} else {
					batchCreated = batchResolver.resolve(b.libraryID, b.createdAt, now)
					contentUpd = batchCreated
					if strings.TrimSpace(b.contentUpdatedAt) != "" {
						contentUpd = NormalizeStoredBatchMillis(b.contentUpdatedAt, now)
					}
				}
				if oldVer, changed := recordPreUpgradeBookVersion(preRecordedOldVers, b, cleanFileMod); changed {
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: oldVer})
				}
				sortCre := BuildBookSortCreatedAt(batchCreated, cleanFileCre, cleanFileMod, now)
				sortMod := BuildBookSortModifiedAt(contentUpd, cleanFileMod, now)
				if _, err := stmt.ExecContext(ctx,
					b.shortID, batchCreated, nullableString(cleanFileCre), nullableString(cleanFileMod),
					contentUpd, sortCre, sortMod, b.rowID,
				); err != nil {
					return fmt.Errorf("update deferred union book rowid %d: %w", b.rowID, err)
				}
				accumulateSeriesAgg(b.seriesID, cleanFileMod, cleanFileCre, batchCreated, contentUpd)
			}
			_ = stmt.Close()
			if len(chunkPending) > 0 {
				if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
					return err
				}
			}
			return mtx.Commit()
		}(); err != nil {
			return err
		}
	}
	// Release book winner maps before rebuilding indexes & scanning series.
	clear(sourceBookMeta)
	clear(unionBookWinner)
	clear(neededSourceBooks)
	deferredUnionBooks = nil

	// Step 6: Build the 4 physical-column book sort indexes + idx_books_short_id sequentially.
	reportProgress("重建单卷排序与短 ID 索引", maxBookRowID, "rebuilding book sort and short_id indexes")
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_books_sort_mod ON books(sort_modified_at DESC, name COLLATE NOCASE ASC, id ASC, library_id)`,
		`CREATE INDEX IF NOT EXISTS idx_books_sort_cre ON books(sort_created_at DESC, name COLLATE NOCASE ASC, id ASC, library_id)`,
		`CREATE INDEX IF NOT EXISTS idx_books_lib_sort_mod ON books(library_id, sort_modified_at DESC, name COLLATE NOCASE ASC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_books_lib_sort_cre ON books(library_id, sort_created_at DESC, name COLLATE NOCASE ASC, id ASC)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_books_short_id ON books(short_id) WHERE short_id <> ''`,
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create book index: %w", err)
		}
	}

	// Step 7: Single-pass PK cursor scan of series (WHERE rowid > ? ORDER BY rowid ASC LIMIT 5000).
	if _, err := conn.ExecContext(ctx, `DROP INDEX IF EXISTS idx_series_short_id`); err != nil {
		return err
	}
	physSeriesIngest := make(map[string]string, len(neededSourceSeries))
	physSeriesContent := make(map[string]string, len(neededSourceSeries))
	var deferredUnionSeries []upgradeSeriesRow
	var lastSeriesRowID int64

	type seriesUpdate struct {
		rowID            int64
		shortID          string
		fileModifiedAt   sql.NullString
		booksCount       int
		latestBookMod    sql.NullString
		latestBookCre    sql.NullString
		ingestBatchAt    string
		latestContentUpd string
		sortCreatedAt    string
		sortModifiedAt   string
	}
	execSeriesUpdates := func(updates []seriesUpdate) error {
		if len(updates) == 0 {
			return nil
		}
		mtx, err := beginConnTx(ctx, conn)
		if err != nil {
			return err
		}
		defer mtx.Rollback()
		stmt, err := mtx.tx.PrepareContext(ctx, `
UPDATE series
SET short_id=?, file_modified_at=?, books_count=?, latest_book_modified_at=?, latest_book_created_at=?,
    ingest_batch_at=?, latest_book_content_updated_at=?, sort_created_at=?, sort_modified_at=?
WHERE rowid=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, u := range updates {
			if _, err := stmt.ExecContext(ctx,
				u.shortID, u.fileModifiedAt, u.booksCount, u.latestBookMod, u.latestBookCre,
				u.ingestBatchAt, u.latestContentUpd, u.sortCreatedAt, u.sortModifiedAt, u.rowID,
			); err != nil {
				return fmt.Errorf("update series rowid %d: %w", u.rowID, err)
			}
		}
		_ = stmt.Close()
		return mtx.Commit()
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := loadSeriesUpgradeChunk(ctx, conn, lastSeriesRowID, startupUpgradeSeriesChunkSize)
		if err != nil {
			return fmt.Errorf("scan series chunk after rowid %d: %w", lastSeriesRowID, err)
		}
		if len(chunk) == 0 {
			break
		}
		lastSeriesRowID = chunk[len(chunk)-1].rowID

		var existingShortIDs []string
		needMint := 0
		for i := range chunk {
			sr := &chunk[i]
			if id.IsCanonicalTSID(sr.shortID) {
				existingShortIDs = append(existingShortIDs, sr.shortID)
			} else if id.IsCanonicalTSID(sr.id) {
				sr.shortID = sr.id
				existingShortIDs = append(existingShortIDs, sr.shortID)
			} else {
				needMint++
			}
		}
		if len(existingShortIDs) > 0 {
			id.SeedTSIDFloorFromStrings(existingShortIDs...)
		}
		var minted []string
		if needMint > 0 {
			minted = id.MintTSIDBatch(needMint)
		}
		mintPos := 0
		for i := range chunk {
			if chunk[i].shortID == "" {
				chunk[i].shortID = minted[mintPos]
				mintPos++
			}
		}

		updates := make([]seriesUpdate, 0, len(chunk))
		for i := range chunk {
			sr := &chunk[i]
			cleanFileMod := SanitizeFileTimeString(sr.fileModifiedAt, now)
			agg := seriesAggs[sr.id]
			var cnt int
			var maxMod, maxCre, minBookBatch, maxContentUpd string
			if agg != nil {
				cnt, maxMod, maxCre, minBookBatch, maxContentUpd = agg.cnt, agg.maxMod, agg.maxCre, agg.minBookBatch, agg.maxContentUpd
			}

			if isUnionLib[sr.libraryID] {
				srcIDs := unionSeriesSources[sr.id]
				if len(srcIDs) > 0 {
					allSeen := true
					var minSrcIngest, maxSrcContent string
					for _, srcID := range srcIDs {
						ing, ok := physSeriesIngest[srcID]
						if !ok {
							allSeen = false
							break
						}
						if ing != "" && (minSrcIngest == "" || ing < minSrcIngest) {
							minSrcIngest = ing
						}
						if c := physSeriesContent[srcID]; c != "" && (maxSrcContent == "" || c > maxSrcContent) {
							maxSrcContent = c
						}
					}
					if !allSeen {
						deferredUnionSeries = append(deferredUnionSeries, *sr)
						continue
					}
					ingestBatch := firstNonEmpty(minSrcIngest, minBookBatch, batchResolver.resolve(sr.libraryID, sr.createdAt, now))
					latestContent := firstNonEmpty(maxContentUpd, maxSrcContent, ingestBatch)
					sortCre := BuildSeriesSortCreatedAt(ingestBatch, maxCre, maxMod, cleanFileMod, now)
					sortMod := BuildSeriesSortModifiedAt(latestContent, maxMod, cleanFileMod, now)
					updates = append(updates, seriesUpdate{
						rowID:            sr.rowID,
						shortID:          sr.shortID,
						fileModifiedAt:   nullableString(cleanFileMod),
						booksCount:       cnt,
						latestBookMod:    nullableString(maxMod),
						latestBookCre:    nullableString(maxCre),
						ingestBatchAt:    ingestBatch,
						latestContentUpd: latestContent,
						sortCreatedAt:    sortCre,
						sortModifiedAt:   sortMod,
					})
					continue
				}
			}

			ingestBatch := minBookBatch
			if ingestBatch == "" {
				ingestBatch = batchResolver.resolve(sr.libraryID, sr.createdAt, now)
			}
			latestContent := firstNonEmpty(maxContentUpd, ingestBatch)
			if _, needed := neededSourceSeries[sr.id]; needed {
				physSeriesIngest[sr.id] = ingestBatch
				physSeriesContent[sr.id] = latestContent
			}
			sortCre := BuildSeriesSortCreatedAt(ingestBatch, maxCre, maxMod, cleanFileMod, now)
			sortMod := BuildSeriesSortModifiedAt(latestContent, maxMod, cleanFileMod, now)
			updates = append(updates, seriesUpdate{
				rowID:            sr.rowID,
				shortID:          sr.shortID,
				fileModifiedAt:   nullableString(cleanFileMod),
				booksCount:       cnt,
				latestBookMod:    nullableString(maxMod),
				latestBookCre:    nullableString(maxCre),
				ingestBatchAt:    ingestBatch,
				latestContentUpd: latestContent,
				sortCreatedAt:    sortCre,
				sortModifiedAt:   sortMod,
			})
		}

		if err := execSeriesUpdates(updates); err != nil {
			return err
		}
		reportProgress("升级系列短 ID 与排序键", maxBookRowID+min(lastSeriesRowID, maxSeriesRowID), "upgrading series short_id and sort keys")
		if len(chunk) < startupUpgradeSeriesChunkSize {
			break
		}
	}

	// Flush any deferred union series whose member physical series had a higher rowid.
	for start := 0; start < len(deferredUnionSeries); start += startupUpgradeSeriesChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+startupUpgradeSeriesChunkSize, len(deferredUnionSeries))
		batch := deferredUnionSeries[start:end]
		updates := make([]seriesUpdate, 0, len(batch))
		for _, sr := range batch {
			cleanFileMod := SanitizeFileTimeString(sr.fileModifiedAt, now)
			agg := seriesAggs[sr.id]
			var cnt int
			var maxMod, maxCre, minBookBatch, maxContentUpd string
			if agg != nil {
				cnt, maxMod, maxCre, minBookBatch, maxContentUpd = agg.cnt, agg.maxMod, agg.maxCre, agg.minBookBatch, agg.maxContentUpd
			}
			var minSrcIngest, maxSrcContent string
			for _, srcID := range unionSeriesSources[sr.id] {
				if ing := physSeriesIngest[srcID]; ing != "" && (minSrcIngest == "" || ing < minSrcIngest) {
					minSrcIngest = ing
				}
				if c := physSeriesContent[srcID]; c != "" && (maxSrcContent == "" || c > maxSrcContent) {
					maxSrcContent = c
				}
			}
			ingestBatch := firstNonEmpty(minSrcIngest, minBookBatch, batchResolver.resolve(sr.libraryID, sr.createdAt, now))
			latestContent := firstNonEmpty(maxContentUpd, maxSrcContent, ingestBatch)
			sortCre := BuildSeriesSortCreatedAt(ingestBatch, maxCre, maxMod, cleanFileMod, now)
			sortMod := BuildSeriesSortModifiedAt(latestContent, maxMod, cleanFileMod, now)
			updates = append(updates, seriesUpdate{
				rowID:            sr.rowID,
				shortID:          sr.shortID,
				fileModifiedAt:   nullableString(cleanFileMod),
				booksCount:       cnt,
				latestBookMod:    nullableString(maxMod),
				latestBookCre:    nullableString(maxCre),
				ingestBatchAt:    ingestBatch,
				latestContentUpd: latestContent,
				sortCreatedAt:    sortCre,
				sortModifiedAt:   sortMod,
			})
		}
		if err := execSeriesUpdates(updates); err != nil {
			return err
		}
	}

	// Build the remaining 4 partial unique short_id indexes.
	reportProgress("重建剩余短 ID 索引", fusedPhaseTotal, "rebuilding remaining short_id indexes")
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_libraries_short_id ON libraries(short_id) WHERE short_id <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_series_short_id ON series(short_id) WHERE short_id <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_collections_short_id ON collections(short_id) WHERE short_id <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_readlists_short_id ON readlists(short_id) WHERE short_id <> ''`,
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create short_id index: %w", err)
		}
	}

	// Step 8: Final short transaction — rewrite 3 single-series client_settings prefixes
	// (strictly leaving *.global untouched), exit bulk_mode, bump catalog revision once,
	// and persist completion flags.
	reportProgress("收尾客户端设置与升级标记", fusedPhaseTotal, "finalizing client settings and upgrade flags")
	mtx, err := beginConnTx(ctx, conn)
	if err != nil {
		return err
	}
	defer mtx.Rollback()

	if err := migrateClientSettingsSeriesKeysTx(ctx, mtx.tx); err != nil {
		return fmt.Errorf("migrate client_settings series keys: %w", err)
	}
	if _, err := mtx.tx.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, catalog=catalog+1 WHERE id=1`); err != nil {
		return fmt.Errorf("exit bulk_mode: %w", err)
	}
	doneAt := nowText()
	for _, key := range []string{shortIDReadySettingKey, seriesSortKeysV2SettingKey, "series_rollups_v1"} {
		if _, err := mtx.tx.ExecContext(ctx, `
INSERT INTO settings(key,value,updated_at) VALUES(?,'1',?)
ON CONFLICT(key) DO UPDATE SET value='1',updated_at=excluded.updated_at`, key, doneAt); err != nil {
			return err
		}
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	bulkCleared = true
	return nil
}

func nullableString(v string) sql.NullString {
	if v == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: v, Valid: true}
}

func backfillSmallTableShortIDs(ctx context.Context, conn *sql.Conn, table string) error {
	//nolint:gosec // G202: table is an internal static literal ("libraries"|"collections"|"readlists")
	rows, err := conn.QueryContext(ctx, `SELECT id, short_id FROM `+table+` ORDER BY rowid ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pair struct {
		rowID   string
		shortID string
	}
	var all []pair
	var existing []string
	needMint := 0
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.rowID, &p.shortID); err != nil {
			return err
		}
		if id.IsCanonicalTSID(p.shortID) {
			existing = append(existing, p.shortID)
			continue
		}
		if id.IsCanonicalTSID(p.rowID) {
			p.shortID = p.rowID
			existing = append(existing, p.shortID)
		} else {
			p.shortID = ""
			needMint++
		}
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	if len(all) == 0 {
		return nil
	}
	if len(existing) > 0 {
		id.SeedTSIDFloorFromStrings(existing...)
	}
	var minted []string
	if needMint > 0 {
		minted = id.MintTSIDBatch(needMint)
	}
	mintPos := 0
	for i := range all {
		if all[i].shortID == "" {
			all[i].shortID = minted[mintPos]
			mintPos++
		}
	}
	mtx, err := beginConnTx(ctx, conn)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	//nolint:gosec // G202: table is an internal static literal ("libraries"|"collections"|"readlists")
	stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE `+table+` SET short_id=? WHERE id=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, p := range all {
		if _, err := stmt.ExecContext(ctx, p.shortID, p.rowID); err != nil {
			return err
		}
	}
	return mtx.Commit()
}

func preloadUnionBookWinners(ctx context.Context, conn *sql.Conn, winners map[string]string, needed map[string]struct{}) error {
	var lastUnionID string
	lastPrio := -1
	hasCursor := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			rows *sql.Rows
			err  error
		)
		if !hasCursor {
			rows, err = conn.QueryContext(ctx, `
SELECT union_book_id, priority, source_book_id
FROM union_book_sources
ORDER BY union_book_id ASC, priority ASC
LIMIT ?`, startupUpgradeUnionChunkSize)
		} else {
			rows, err = conn.QueryContext(ctx, `
SELECT union_book_id, priority, source_book_id
FROM union_book_sources
WHERE (union_book_id, priority) > (?, ?)
ORDER BY union_book_id ASC, priority ASC
LIMIT ?`, lastUnionID, lastPrio, startupUpgradeUnionChunkSize)
		}
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			var ubID, srcID string
			var prio int
			if err := rows.Scan(&ubID, &prio, &srcID); err != nil {
				rows.Close()
				return err
			}
			count++
			lastUnionID, lastPrio, hasCursor = ubID, prio, true
			if _, exists := winners[ubID]; !exists {
				winners[ubID] = srcID
				needed[srcID] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if count < startupUpgradeUnionChunkSize {
			break
		}
	}
	return nil
}

func preloadUnionSeriesSources(ctx context.Context, conn *sql.Conn, sources map[string][]string, needed map[string]struct{}) error {
	var lastUnionID string
	lastPrio := -1
	hasCursor := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			rows *sql.Rows
			err  error
		)
		if !hasCursor {
			rows, err = conn.QueryContext(ctx, `
SELECT union_series_id, priority, source_series_id
FROM union_series_sources
ORDER BY union_series_id ASC, priority ASC
LIMIT ?`, startupUpgradeUnionChunkSize)
		} else {
			rows, err = conn.QueryContext(ctx, `
SELECT union_series_id, priority, source_series_id
FROM union_series_sources
WHERE (union_series_id, priority) > (?, ?)
ORDER BY union_series_id ASC, priority ASC
LIMIT ?`, lastUnionID, lastPrio, startupUpgradeUnionChunkSize)
		}
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			var usID, srcID string
			var prio int
			if err := rows.Scan(&usID, &prio, &srcID); err != nil {
				rows.Close()
				return err
			}
			count++
			lastUnionID, lastPrio, hasCursor = usID, prio, true
			sources[usID] = append(sources[usID], srcID)
			needed[srcID] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if count < startupUpgradeUnionChunkSize {
			break
		}
	}
	return nil
}

func loadBookUpgradeChunk(ctx context.Context, conn *sql.Conn, afterRowID int64, limit int) ([]upgradeBookRow, error) {
	rows, err := conn.QueryContext(ctx, `
SELECT rowid, id, short_id, series_id, library_id, file_id, name, size, sha1,
       created_at, content_updated_at,
       COALESCE(file_created_at,''), COALESCE(file_modified_at,'')
FROM books
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, afterRowID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]upgradeBookRow, 0, min(limit, 1024))
	for rows.Next() {
		var r upgradeBookRow
		if err := rows.Scan(
			&r.rowID, &r.id, &r.shortID, &r.seriesID, &r.libraryID,
			&r.fileID, &r.name, &r.size, &r.sha1,
			&r.createdAt, &r.contentUpdatedAt, &r.fileCreatedAt, &r.fileModifiedAt,
		); err != nil {
			return nil, err
		}
		if ts, ok := parseFlexibleTimestamp(r.createdAt); ok && !ts.IsZero() {
			r.parsedCreated = ts
			r.hasParsedCreated = true
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadSeriesUpgradeChunk(ctx context.Context, conn *sql.Conn, afterRowID int64, limit int) ([]upgradeSeriesRow, error) {
	rows, err := conn.QueryContext(ctx, `
SELECT rowid, id, short_id, library_id, created_at, COALESCE(file_modified_at,'')
FROM series
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, afterRowID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]upgradeSeriesRow, 0, min(limit, 1024))
	for rows.Next() {
		var r upgradeSeriesRow
		if err := rows.Scan(&r.rowID, &r.id, &r.shortID, &r.libraryID, &r.createdAt, &r.fileModifiedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func migrateClientSettingsSeriesKeysTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
SELECT user_id, key, value, allow_unauthenticated, updated_at
FROM client_settings
WHERE key LIKE 'webui.reader.series.%'
   OR key LIKE 'android.reader.series.%'
   OR key LIKE 'android.reader.eink.series.%'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type csRow struct {
		userID      string
		key         string
		value       string
		allowUnauth int
		updatedAt   string
	}
	var items []csRow
	for rows.Next() {
		var r csRow
		if err := rows.Scan(&r.userID, &r.key, &r.value, &r.allowUnauth, &r.updatedAt); err != nil {
			return err
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	if len(items) == 0 {
		return nil
	}

	shortCache := make(map[string]string, len(items))
	for _, r := range items {
		prefix := ""
		for _, p := range clientSettingsSeriesPrefixes {
			if strings.HasPrefix(r.key, p) {
				prefix = p
				break
			}
		}
		if prefix == "" {
			continue
		}
		rawSeriesID := strings.TrimPrefix(r.key, prefix)
		if rawSeriesID == "" || id.IsCanonicalTSID(rawSeriesID) {
			continue
		}
		shortID, cached := shortCache[rawSeriesID]
		if !cached {
			err := tx.QueryRowContext(ctx, `SELECT short_id FROM series WHERE id=?`, rawSeriesID).Scan(&shortID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			shortCache[rawSeriesID] = shortID
		}
		if shortID == "" || shortID == rawSeriesID {
			continue
		}
		newKey := prefix + shortID

		var existingVal, existingUpdated string
		var existingAllow int
		err := tx.QueryRowContext(ctx,
			`SELECT value, allow_unauthenticated, updated_at FROM client_settings WHERE user_id=? AND key=?`,
			r.userID, newKey,
		).Scan(&existingVal, &existingAllow, &existingUpdated)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO client_settings(user_id, key, value, allow_unauthenticated, updated_at)
VALUES(?,?,?,?,?)`, r.userID, newKey, r.value, r.allowUnauth, r.updatedAt); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			merged := mergeClientSettingValues(r.value, existingVal)
			nextUpdated := existingUpdated
			if r.updatedAt > nextUpdated {
				nextUpdated = r.updatedAt
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE client_settings SET value=?, updated_at=? WHERE user_id=? AND key=?`,
				merged, nextUpdated, r.userID, newKey); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM client_settings WHERE user_id=? AND key=?`, r.userID, r.key); err != nil {
			return err
		}
	}
	return nil
}

func mergeClientSettingValues(oldVal, newVal string) string {
	var oldObj, newObj map[string]any
	if json.Unmarshal([]byte(oldVal), &oldObj) == nil && oldObj != nil &&
		json.Unmarshal([]byte(newVal), &newObj) == nil && newObj != nil {
		merged := make(map[string]any, len(oldObj)+len(newObj))
		for k, v := range oldObj {
			merged[k] = v
		}
		for k, v := range newObj {
			merged[k] = v
		}
		if raw, err := json.Marshal(merged); err == nil {
			return string(raw)
		}
	}
	return newVal
}

// SetBookVersionMigrationHook installs an optional post-migration callback run
// after derived book-version alignment commits and before book_version_v2_ready
// is persisted. The callback runs outside any Store write transaction so it may
// safely invoke Store.WithTx without SQLITE_BUSY self-locking.
func (s *Store) SetBookVersionMigrationHook(fn func(ctx context.Context, oldVersions map[string]string) error) {
	if s == nil {
		return
	}
	s.upgrade.bookVerHookMu.Lock()
	s.upgrade.bookVerHook = fn
	s.upgrade.bookVerHookMu.Unlock()
}

func (s *Store) bookVersionMigrationHook() func(context.Context, map[string]string) error {
	if s == nil {
		return nil
	}
	s.upgrade.bookVerHookMu.RLock()
	fn := s.upgrade.bookVerHook
	s.upgrade.bookVerHookMu.RUnlock()
	return fn
}

type upgradeBookVerRow struct {
	id             string
	libraryID      string
	fileID         string
	name           string
	size           int64
	sha1           string
	fileModifiedAt sql.NullString
}

type pendingBookVersion struct {
	bookID string
	oldVer string
}

func insertPendingBookVersionsTx(ctx context.Context, tx *sql.Tx, items []pendingBookVersion) error {
	if len(items) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO book_version_v2_pending(book_id, old_version) VALUES(?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, item := range items {
		if item.bookID == "" || item.oldVer == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, item.bookID, item.oldVer); err != nil {
			return fmt.Errorf("persist book_version_v2_pending %s: %w", item.bookID, err)
		}
	}
	return nil
}

func loadPendingBookVersions(ctx context.Context, conn *sql.Conn) (map[string]string, error) {
	out := make(map[string]string)
	var lastRowID int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count, err := func() (int, error) {
			rows, err := conn.QueryContext(ctx, `
SELECT rowid, book_id, old_version
FROM book_version_v2_pending
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, bookVersionMigrationChunkSize)
			if err != nil {
				return 0, fmt.Errorf("load book_version_v2_pending: %w", err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var rowID int64
				var bookID, oldVer string
				if err := rows.Scan(&rowID, &bookID, &oldVer); err != nil {
					return 0, err
				}
				count++
				lastRowID = rowID
				if bookID != "" && oldVer != "" {
					out[bookID] = oldVer
				}
			}
			return count, rows.Err()
		}()
		if err != nil {
			return nil, err
		}
		if count < bookVersionMigrationChunkSize {
			break
		}
	}
	return out, nil
}

func recordPreUpgradeBookVersion(dst map[string]string, b upgradeBookRow, newFileMod string) (string, bool) {
	if b.fileModifiedAt == newFileMod {
		return "", false
	}
	oldVer := unionBookArchiveVersion(b.fileID, b.name, b.size, b.sha1, nullableString(b.fileModifiedAt))
	newVer := unionBookArchiveVersion(b.fileID, b.name, b.size, b.sha1, nullableString(newFileMod))
	if oldVer == newVer {
		return "", false
	}
	dst[b.id] = oldVer
	return oldVer, true
}

// canonicalizeDerivedBookVersion checks whether oldVer differs from the current
// book's canonical BookVersion solely because of sub-millisecond truncation,
// abnormal timestamp sanitization to NULL, or union virtual book timestamp
// backfill from its winning physical source. Uses exact prefix matching rather
// than colon splitting so Windows drive letters and HH:MM:SS timestamps are
// preserved verbatim.
func canonicalizeDerivedBookVersion(oldVer string, b upgradeBookVerRow, isUnion bool, now time.Time) (newVer string, changed bool) {
	if oldVer == "" {
		return "", false
	}
	prefix := fmt.Sprintf("%s:%s:%d:%s:", b.fileID, archiveBookFormat(b.name), b.size, b.sha1)
	targetVer := unionBookArchiveVersion(b.fileID, b.name, b.size, b.sha1, b.fileModifiedAt)
	if oldVer == targetVer || !strings.HasPrefix(oldVer, prefix) {
		return "", false
	}
	targetMod := targetVer[len(prefix):]
	oldMod := oldVer[len(prefix):]

	// Condition A: sub-millisecond truncation or invalid/epoch/future time sanitized to NULL.
	clean := SanitizeFileTimeString(oldMod, now)
	if clean != "" {
		if parsed := parseNullableTime(nullableString(clean)); parsed != nil && parsed.UTC().Format(time.RFC3339Nano) == targetMod {
			return targetVer, true
		}
	} else if targetMod == "" {
		return targetVer, true
	}

	// Condition B: union virtual book backfilled from winning physical source's file_modified_at.
	if isUnion && (oldMod == "" || clean == "") && targetMod != "" {
		return targetVer, true
	}

	return "", false
}

func loadUpgradeBookVerRowsByIDs(ctx context.Context, conn *sql.Conn, bookIDs []string) (map[string]upgradeBookVerRow, error) {
	out := make(map[string]upgradeBookVerRow, len(bookIDs))
	unique := cleanStringSliceCaseSensitive(bookIDs)
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if err := func() error {
			rows, err := conn.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id, library_id, file_id, name, size, sha1, file_modified_at
FROM books
WHERE id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r upgradeBookVerRow
				if err := rows.Scan(&r.id, &r.libraryID, &r.fileID, &r.name, &r.size, &r.sha1, &r.fileModifiedAt); err != nil {
					return err
				}
				out[r.id] = r
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// derivedBookVersionNeedsCheck pre-filters derived version rows in Go memory
// before back-querying books or issuing UPDATEs. Whole-second and already-canonical
// millisecond UTC timestamps within [1971, now+24h] can never be altered by
// canonicalizeDerivedBookVersion, eliminating unnecessary books lookups and
// zip_indexes overflow-page rewrites on unchanged rows.
func derivedBookVersionNeedsCheck(ver string, hasUnionLibs bool, now time.Time) bool {
	if ver == "" {
		return false
	}
	if strings.Count(ver, ":") < 4 {
		return false
	}
	if ver[len(ver)-1] == ':' {
		return hasUnionLibs
	}
	if ver[len(ver)-1] != 'Z' {
		return true
	}
	for _, tsLen := range [...]int{20, 22, 23, 24} {
		if len(ver) <= tsLen || ver[len(ver)-tsLen-1] != ':' {
			continue
		}
		tail := ver[len(ver)-tsLen:]
		if !isCanonicalDerivedTimestamp(tail) {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, tail)
		if err != nil {
			continue
		}
		clean := SanitizeFileTime(t, now)
		if clean == "" {
			return true
		}
		if parsed := parseNullableTime(nullableString(clean)); parsed != nil && parsed.UTC().Format(time.RFC3339Nano) == tail {
			return false
		}
		return true
	}
	return true
}

func isCanonicalDerivedTimestamp(s string) bool {
	if len(s) != 20 && len(s) != 22 && len(s) != 23 && len(s) != 24 {
		return false
	}
	if s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' || s[len(s)-1] != 'Z' {
		return false
	}
	for _, idx := range [...]int{0, 1, 2, 3, 5, 6, 8, 9, 11, 12, 14, 15, 17, 18} {
		if s[idx] < '0' || s[idx] > '9' {
			return false
		}
	}
	if len(s) == 20 {
		return true
	}
	if s[19] != '.' {
		return false
	}
	for i := 20; i < len(s)-1; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s[len(s)-2] != '0'
}

func migrateBookDerivedVersions(ctx context.Context, conn *sql.Conn, now time.Time, preRecordedOldVers map[string]string) (map[string]string, error) {
	changedOldVers, _, err := migrateBookDerivedVersionsWithStats(ctx, conn, now, preRecordedOldVers, nil)
	return changedOldVers, err
}

func migrateBookDerivedVersionsWithStats(ctx context.Context, conn *sql.Conn, now time.Time, preRecordedOldVers map[string]string, onProgress func(subStage string, processed int64)) (map[string]string, int, error) {
	var processed int64
	reportProgress := func(subStage string) {
		if onProgress != nil {
			onProgress(subStage, processed)
		}
	}

	bulkCleared := false
	if _, err := conn.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`); err != nil {
		return nil, 0, fmt.Errorf("enter bulk_mode for derived versions: %w", err)
	}
	defer func() {
		if !bulkCleared {
			resetCtx, resetCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer resetCancel()
			_, _ = conn.ExecContext(resetCtx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`)
		}
	}()

	if _, err := conn.ExecContext(ctx, bookVersionV2PendingTableDDL); err != nil {
		return nil, 0, fmt.Errorf("create book_version_v2_pending: %w", err)
	}
	changedOldVers, err := loadPendingBookVersions(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	for bookID, oldVer := range preRecordedOldVers {
		if bookID != "" && oldVer != "" {
			if _, exists := changedOldVers[bookID]; !exists {
				changedOldVers[bookID] = oldVer
			}
		}
	}

	isUnionLib := make(map[string]bool)
	var unionLibIDs []string
	if err := func() error {
		rows, err := conn.QueryContext(ctx, `SELECT id FROM libraries WHERE provider_type=? ORDER BY id ASC`, ProviderUnion)
		if err != nil {
			return fmt.Errorf("load union libraries: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var libID string
			if err := rows.Scan(&libID); err != nil {
				return err
			}
			isUnionLib[libID] = true
			unionLibIDs = append(unionLibIDs, libID)
		}
		return rows.Err()
	}(); err != nil {
		return nil, 0, err
	}
	hasUnionLibs := len(unionLibIDs) > 0

	recordChanged := func(bookID, oldVer string) {
		if _, exists := changedOldVers[bookID]; !exists {
			changedOldVers[bookID] = oldVer
		}
	}

	// 1. series_thumbnails (rowid cursor + Go in-memory pre-filter).
	{
		reportProgress(subStageAlignSeriesThumbnails)
		type rowItem struct {
			rowID         int64
			sourceBookID  string
			sourceVersion string
		}
		type rowUpdate struct {
			rowID  int64
			newVer string
		}
		var lastRowID int64
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			var candidates []rowItem
			var bookIDs []string
			scannedCount, err := func() (int, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT rowid, source_book_id, source_version
FROM series_thumbnails
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, bookVersionMigrationChunkSize)
				if err != nil {
					return 0, fmt.Errorf("scan series_thumbnails: %w", err)
				}
				defer rows.Close()
				scanned := 0
				for rows.Next() {
					var r rowItem
					if err := rows.Scan(&r.rowID, &r.sourceBookID, &r.sourceVersion); err != nil {
						return 0, err
					}
					scanned++
					lastRowID = r.rowID
					if r.sourceBookID != "" && derivedBookVersionNeedsCheck(r.sourceVersion, hasUnionLibs, now) {
						candidates = append(candidates, r)
						bookIDs = append(bookIDs, r.sourceBookID)
					}
				}
				return scanned, rows.Err()
			}()
			if err != nil {
				return nil, 0, err
			}
			if scannedCount == 0 {
				break
			}

			if len(candidates) > 0 {
				booksByID, err := loadUpgradeBookVerRowsByIDs(ctx, conn, bookIDs)
				if err != nil {
					return nil, 0, fmt.Errorf("load books for series_thumbnails: %w", err)
				}
				var updates []rowUpdate
				var chunkPending []pendingBookVersion
				for _, r := range candidates {
					b, ok := booksByID[r.sourceBookID]
					if !ok {
						continue
					}
					newVer, changed := canonicalizeDerivedBookVersion(r.sourceVersion, b, isUnionLib[b.libraryID], now)
					if !changed {
						continue
					}
					updates = append(updates, rowUpdate{rowID: r.rowID, newVer: newVer})
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: r.sourceVersion})
					recordChanged(b.id, r.sourceVersion)
				}
				if len(updates) > 0 {
					if err := func() error {
						mtx, err := beginConnTx(ctx, conn)
						if err != nil {
							return err
						}
						defer mtx.Rollback()
						stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE series_thumbnails SET source_version=? WHERE rowid=?`)
						if err != nil {
							return err
						}
						defer stmt.Close()
						for _, u := range updates {
							if _, err := stmt.ExecContext(ctx, u.newVer, u.rowID); err != nil {
								return fmt.Errorf("update series_thumbnails rowid %d: %w", u.rowID, err)
							}
						}
						_ = stmt.Close()
						if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
							return err
						}
						return mtx.Commit()
					}(); err != nil {
						return nil, 0, err
					}
				}
			}
			processed += int64(scannedCount)
			reportProgress(subStageAlignSeriesThumbnails)
			if scannedCount < bookVersionMigrationChunkSize {
				break
			}
		}
	}

	// 2. book_thumbnails (rowid cursor + Go in-memory pre-filter).
	{
		reportProgress(subStageAlignBookThumbnails)
		type rowItem struct {
			rowID         int64
			bookID        string
			sourceVersion string
		}
		type rowUpdate struct {
			rowID  int64
			newVer string
		}
		var lastRowID int64
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			var candidates []rowItem
			var bookIDs []string
			scannedCount, err := func() (int, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT rowid, book_id, source_version
FROM book_thumbnails
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, bookVersionMigrationChunkSize)
				if err != nil {
					return 0, fmt.Errorf("scan book_thumbnails: %w", err)
				}
				defer rows.Close()
				scanned := 0
				for rows.Next() {
					var r rowItem
					if err := rows.Scan(&r.rowID, &r.bookID, &r.sourceVersion); err != nil {
						return 0, err
					}
					scanned++
					lastRowID = r.rowID
					if r.bookID != "" && derivedBookVersionNeedsCheck(r.sourceVersion, hasUnionLibs, now) {
						candidates = append(candidates, r)
						bookIDs = append(bookIDs, r.bookID)
					}
				}
				return scanned, rows.Err()
			}()
			if err != nil {
				return nil, 0, err
			}
			if scannedCount == 0 {
				break
			}

			if len(candidates) > 0 {
				booksByID, err := loadUpgradeBookVerRowsByIDs(ctx, conn, bookIDs)
				if err != nil {
					return nil, 0, fmt.Errorf("load books for book_thumbnails: %w", err)
				}
				var updates []rowUpdate
				var chunkPending []pendingBookVersion
				for _, r := range candidates {
					b, ok := booksByID[r.bookID]
					if !ok {
						continue
					}
					newVer, changed := canonicalizeDerivedBookVersion(r.sourceVersion, b, isUnionLib[b.libraryID], now)
					if !changed {
						continue
					}
					updates = append(updates, rowUpdate{rowID: r.rowID, newVer: newVer})
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: r.sourceVersion})
					recordChanged(b.id, r.sourceVersion)
				}
				if len(updates) > 0 {
					if err := func() error {
						mtx, err := beginConnTx(ctx, conn)
						if err != nil {
							return err
						}
						defer mtx.Rollback()
						stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE book_thumbnails SET source_version=? WHERE rowid=?`)
						if err != nil {
							return err
						}
						defer stmt.Close()
						for _, u := range updates {
							if _, err := stmt.ExecContext(ctx, u.newVer, u.rowID); err != nil {
								return fmt.Errorf("update book_thumbnails rowid %d: %w", u.rowID, err)
							}
						}
						_ = stmt.Close()
						if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
							return err
						}
						return mtx.Commit()
					}(); err != nil {
						return nil, 0, err
					}
				}
			}
			processed += int64(scannedCount)
			reportProgress(subStageAlignBookThumbnails)
			if scannedCount < bookVersionMigrationChunkSize {
				break
			}
		}
	}

	// 3. zip_indexes (covering summary index cursor + Go in-memory pre-filter so
	// unchanged rows never touch books or rewrite index_json overflow pages).
	{
		reportProgress(subStageAlignZipIndexes)
		type rowItem struct {
			bookID  string
			version string
		}
		type rowUpdate struct {
			bookID string
			newVer string
		}
		var lastBookID string
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			var candidates []rowItem
			var bookIDs []string
			scannedCount, err := func() (int, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT book_id, version
FROM zip_indexes INDEXED BY idx_zip_indexes_summary
WHERE book_id > ?
ORDER BY book_id ASC
LIMIT ?`, lastBookID, bookVersionMigrationChunkSize)
				if err != nil {
					return 0, fmt.Errorf("scan zip_indexes: %w", err)
				}
				defer rows.Close()
				scanned := 0
				for rows.Next() {
					var r rowItem
					if err := rows.Scan(&r.bookID, &r.version); err != nil {
						return 0, err
					}
					scanned++
					lastBookID = r.bookID
					if r.bookID != "" && derivedBookVersionNeedsCheck(r.version, hasUnionLibs, now) {
						candidates = append(candidates, r)
						bookIDs = append(bookIDs, r.bookID)
					}
				}
				return scanned, rows.Err()
			}()
			if err != nil {
				return nil, 0, err
			}
			if scannedCount == 0 {
				break
			}

			if len(candidates) > 0 {
				booksByID, err := loadUpgradeBookVerRowsByIDs(ctx, conn, bookIDs)
				if err != nil {
					return nil, 0, fmt.Errorf("load books for zip_indexes: %w", err)
				}
				var updates []rowUpdate
				var chunkPending []pendingBookVersion
				for _, r := range candidates {
					b, ok := booksByID[r.bookID]
					if !ok {
						continue
					}
					newVer, changed := canonicalizeDerivedBookVersion(r.version, b, isUnionLib[b.libraryID], now)
					if !changed {
						continue
					}
					updates = append(updates, rowUpdate{bookID: r.bookID, newVer: newVer})
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: r.version})
					recordChanged(b.id, r.version)
				}
				if len(updates) > 0 {
					if err := func() error {
						mtx, err := beginConnTx(ctx, conn)
						if err != nil {
							return err
						}
						defer mtx.Rollback()
						stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE zip_indexes SET version=? WHERE book_id=?`)
						if err != nil {
							return err
						}
						defer stmt.Close()
						for _, u := range updates {
							if _, err := stmt.ExecContext(ctx, u.newVer, u.bookID); err != nil {
								return fmt.Errorf("update zip_indexes book %s: %w", u.bookID, err)
							}
						}
						_ = stmt.Close()
						if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
							return err
						}
						return mtx.Commit()
					}(); err != nil {
						return nil, 0, err
					}
				}
			}
			processed += int64(scannedCount)
			reportProgress(subStageAlignZipIndexes)
			if scannedCount < bookVersionMigrationChunkSize {
				break
			}
		}
	}

	// 4. book_metadata.comicinfo_version (rowid cursor + Go in-memory pre-filter).
	{
		reportProgress(subStageAlignBookMetadata)
		type rowItem struct {
			rowID            int64
			bookID           string
			comicinfoVersion string
		}
		type rowUpdate struct {
			rowID  int64
			newVer string
		}
		var lastRowID int64
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			var candidates []rowItem
			var bookIDs []string
			scannedCount, err := func() (int, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT rowid, book_id, comicinfo_version
FROM book_metadata
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, lastRowID, bookVersionMigrationChunkSize)
				if err != nil {
					return 0, fmt.Errorf("scan book_metadata: %w", err)
				}
				defer rows.Close()
				scanned := 0
				for rows.Next() {
					var r rowItem
					if err := rows.Scan(&r.rowID, &r.bookID, &r.comicinfoVersion); err != nil {
						return 0, err
					}
					scanned++
					lastRowID = r.rowID
					if r.bookID != "" && derivedBookVersionNeedsCheck(r.comicinfoVersion, hasUnionLibs, now) {
						candidates = append(candidates, r)
						bookIDs = append(bookIDs, r.bookID)
					}
				}
				return scanned, rows.Err()
			}()
			if err != nil {
				return nil, 0, err
			}
			if scannedCount == 0 {
				break
			}

			if len(candidates) > 0 {
				booksByID, err := loadUpgradeBookVerRowsByIDs(ctx, conn, bookIDs)
				if err != nil {
					return nil, 0, fmt.Errorf("load books for book_metadata: %w", err)
				}
				var updates []rowUpdate
				var chunkPending []pendingBookVersion
				for _, r := range candidates {
					b, ok := booksByID[r.bookID]
					if !ok {
						continue
					}
					newVer, changed := canonicalizeDerivedBookVersion(r.comicinfoVersion, b, isUnionLib[b.libraryID], now)
					if !changed {
						continue
					}
					updates = append(updates, rowUpdate{rowID: r.rowID, newVer: newVer})
					chunkPending = append(chunkPending, pendingBookVersion{bookID: b.id, oldVer: r.comicinfoVersion})
					recordChanged(b.id, r.comicinfoVersion)
				}
				if len(updates) > 0 {
					if err := func() error {
						mtx, err := beginConnTx(ctx, conn)
						if err != nil {
							return err
						}
						defer mtx.Rollback()
						stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE book_metadata SET comicinfo_version=? WHERE rowid=?`)
						if err != nil {
							return err
						}
						defer stmt.Close()
						for _, u := range updates {
							if _, err := stmt.ExecContext(ctx, u.newVer, u.rowID); err != nil {
								return fmt.Errorf("update book_metadata rowid %d: %w", u.rowID, err)
							}
						}
						_ = stmt.Close()
						if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
							return err
						}
						return mtx.Commit()
					}(); err != nil {
						return nil, 0, err
					}
				}
			}
			processed += int64(scannedCount)
			reportProgress(subStageAlignBookMetadata)
			if scannedCount < bookVersionMigrationChunkSize {
				break
			}
		}
	}

	// 5. books.epub_layout_version (partial index idx_books_epub_state_nonempty + Go pre-filter).
	{
		reportProgress(subStageAlignEPUBLayout)
		type rowItem struct {
			book              upgradeBookVerRow
			epubLayoutVersion string
		}
		type rowUpdate struct {
			bookID string
			newVer string
		}
		var lastBookID string
		for {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			var candidates []rowItem
			scannedCount, err := func() (int, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT id, library_id, file_id, name, size, sha1, file_modified_at, epub_layout_version
FROM books INDEXED BY idx_books_epub_state_nonempty
WHERE (epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>'') AND id > ?
ORDER BY id ASC
LIMIT ?`, lastBookID, bookVersionMigrationChunkSize)
				if err != nil {
					return 0, fmt.Errorf("scan books epub_layout_version: %w", err)
				}
				defer rows.Close()
				scanned := 0
				for rows.Next() {
					var r rowItem
					if err := rows.Scan(
						&r.book.id, &r.book.libraryID, &r.book.fileID, &r.book.name,
						&r.book.size, &r.book.sha1, &r.book.fileModifiedAt, &r.epubLayoutVersion,
					); err != nil {
						return 0, err
					}
					scanned++
					lastBookID = r.book.id
					if derivedBookVersionNeedsCheck(r.epubLayoutVersion, hasUnionLibs, now) {
						candidates = append(candidates, r)
					}
				}
				return scanned, rows.Err()
			}()
			if err != nil {
				return nil, 0, err
			}
			if scannedCount == 0 {
				break
			}

			var updates []rowUpdate
			var chunkPending []pendingBookVersion
			for _, r := range candidates {
				newVer, changed := canonicalizeDerivedBookVersion(r.epubLayoutVersion, r.book, isUnionLib[r.book.libraryID], now)
				if !changed {
					continue
				}
				updates = append(updates, rowUpdate{bookID: r.book.id, newVer: newVer})
				chunkPending = append(chunkPending, pendingBookVersion{bookID: r.book.id, oldVer: r.epubLayoutVersion})
				recordChanged(r.book.id, r.epubLayoutVersion)
			}
			if len(updates) > 0 {
				if err := func() error {
					mtx, err := beginConnTx(ctx, conn)
					if err != nil {
						return err
					}
					defer mtx.Rollback()
					stmt, err := mtx.tx.PrepareContext(ctx, `UPDATE books SET epub_layout_version=? WHERE id=?`)
					if err != nil {
						return err
					}
					defer stmt.Close()
					for _, u := range updates {
						if _, err := stmt.ExecContext(ctx, u.newVer, u.bookID); err != nil {
							return fmt.Errorf("update books epub_layout_version %s: %w", u.bookID, err)
						}
					}
					_ = stmt.Close()
					if err := insertPendingBookVersionsTx(ctx, mtx.tx, chunkPending); err != nil {
						return err
					}
					return mtx.Commit()
				}(); err != nil {
					return nil, 0, err
				}
			}
			processed += int64(scannedCount)
			reportProgress(subStageAlignEPUBLayout)
			if scannedCount < bookVersionMigrationChunkSize {
				break
			}
		}
	}

	// 5b. Propagate changed physical-source versions to winning union virtual books
	// that have no rows of their own in the 5 derived tables (Path 3 v4.7.1 -> v4.7.2).
	// Uses idx_union_book_sources_src + PK prefix seek (zero SCAN / zero TEMP B-TREE).
	if len(unionLibIDs) > 0 && len(changedOldVers) > 0 {
		sourceIDs := make([]string, 0, len(changedOldVers))
		for bookID := range changedOldVers {
			sourceIDs = append(sourceIDs, bookID)
		}
		slices.Sort(sourceIDs)

		type winPair struct {
			sourceBookID string
			unionBookID  string
		}
		var winPairs []winPair
		var neededBookIDs []string
		for _, chunk := range chunkStrings(sourceIDs, sqlInChunkSize) {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			if err := func() error {
				rows, err := conn.QueryContext(ctx, ExpandInPlaceholders(`
SELECT ubs.source_book_id, ubs.union_book_id
FROM union_book_sources ubs INDEXED BY idx_union_book_sources_src
WHERE ubs.source_book_id IN (?...)
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources w
    WHERE w.union_book_id = ubs.union_book_id AND w.priority < ubs.priority
  )`, len(chunk)), args...)
				if err != nil {
					return fmt.Errorf("lookup winning union books: %w", err)
				}
				defer rows.Close()
				for rows.Next() {
					var p winPair
					if err := rows.Scan(&p.sourceBookID, &p.unionBookID); err != nil {
						return err
					}
					if _, already := changedOldVers[p.unionBookID]; already {
						continue
					}
					winPairs = append(winPairs, p)
					neededBookIDs = append(neededBookIDs, p.sourceBookID, p.unionBookID)
				}
				return rows.Err()
			}(); err != nil {
				return nil, 0, err
			}
		}

		if len(winPairs) > 0 {
			booksByID, err := loadUpgradeBookVerRowsByIDs(ctx, conn, neededBookIDs)
			if err != nil {
				return nil, 0, fmt.Errorf("load books for union version propagation: %w", err)
			}
			var unionPending []pendingBookVersion
			for _, p := range winPairs {
				if _, already := changedOldVers[p.unionBookID]; already {
					continue
				}
				srcBook, okSrc := booksByID[p.sourceBookID]
				ub, okUB := booksByID[p.unionBookID]
				if !okSrc || !okUB || !isUnionLib[ub.libraryID] {
					continue
				}
				srcOldVer := changedOldVers[p.sourceBookID]
				srcPrefix := fmt.Sprintf("%s:%s:%d:%s:", srcBook.fileID, archiveBookFormat(srcBook.name), srcBook.size, srcBook.sha1)
				if !strings.HasPrefix(srcOldVer, srcPrefix) {
					continue
				}
				oldMod := srcOldVer[len(srcPrefix):]
				oldUnionVer := unionBookArchiveVersion(ub.fileID, ub.name, ub.size, ub.sha1, nullableString(oldMod))
				curUnionVer := unionBookArchiveVersion(ub.fileID, ub.name, ub.size, ub.sha1, ub.fileModifiedAt)
				if oldUnionVer == curUnionVer {
					continue
				}
				recordChanged(ub.id, oldUnionVer)
				unionPending = append(unionPending, pendingBookVersion{bookID: ub.id, oldVer: oldUnionVer})
			}
			for start := 0; start < len(unionPending); start += bookVersionMigrationChunkSize {
				if err := ctx.Err(); err != nil {
					return nil, 0, err
				}
				end := min(start+bookVersionMigrationChunkSize, len(unionPending))
				mtx, err := beginConnTx(ctx, conn)
				if err != nil {
					return nil, 0, err
				}
				if err := insertPendingBookVersionsTx(ctx, mtx.tx, unionPending[start:end]); err != nil {
					mtx.Rollback()
					return nil, 0, err
				}
				if err := mtx.Commit(); err != nil {
					return nil, 0, err
				}
			}
		}
	}

	// 6. Resurrect missing union virtual book zip_indexes from physical sources
	// (bulk_mode=1 is already held across the entire derived-version pass).
	unionZipCopied := 0
	for _, unionLibID := range unionLibIDs {
		if err := ctx.Err(); err != nil {
			return nil, unionZipCopied, err
		}
		mtx, err := beginConnTx(ctx, conn)
		if err != nil {
			return nil, unionZipCopied, err
		}
		copied, err := syncUnionZipIndexesTx(ctx, mtx.tx, unionLibID, func() error { return nil })
		if err != nil {
			mtx.Rollback()
			return nil, unionZipCopied, fmt.Errorf("sync union zip_indexes for %s: %w", unionLibID, err)
		}
		if err := mtx.Commit(); err != nil {
			return nil, unionZipCopied, err
		}
		unionZipCopied += copied
	}

	// Cleanly exit bulk_mode=0 (bump progress once iff union zip_indexes were inserted; never bump catalog).
	if unionZipCopied > 0 {
		if _, err := conn.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0, progress=progress+1 WHERE id=1`); err != nil {
			return nil, unionZipCopied, fmt.Errorf("exit bulk_mode for derived versions: %w", err)
		}
	} else {
		if _, err := conn.ExecContext(ctx, `UPDATE shelf_revision SET bulk_mode=0 WHERE id=1`); err != nil {
			return nil, unionZipCopied, fmt.Errorf("exit bulk_mode for derived versions: %w", err)
		}
	}
	bulkCleared = true
	return changedOldVers, unionZipCopied, nil
}

func (s *Store) runBookVersionV2Upgrade(ctx context.Context, preRecordedOldVers map[string]string) error {
	return s.runBookVersionV2UpgradeWithProgress(ctx, preRecordedOldVers, nil)
}

func (s *Store) runBookVersionV2UpgradeWithProgress(ctx context.Context, preRecordedOldVers map[string]string, onProgress func(subStage string, processed int64)) error {
	now := time.Now().UTC()

	var changedOldVers map[string]string
	var unionZipCopied int
	// Run 5-table derived-version alignment on an isolated ephemeral heavy-task
	// connection with dynamic cache_size on large DBs (>= 4 MiB) and bulk_mode=1.
	if err := s.withHeavyTaskConnIfLarge(ctx, heavyTaskConnOptions{}, func(conn *sql.Conn) error {
		var err error
		changedOldVers, unionZipCopied, err = migrateBookDerivedVersionsWithStats(ctx, conn, now, preRecordedOldVers, onProgress)
		if err != nil {
			return err
		}
		pending, err := loadPendingBookVersions(ctx, conn)
		if err != nil {
			return err
		}
		if changedOldVers == nil {
			changedOldVers = make(map[string]string, len(pending))
		}
		for bookID, oldVer := range pending {
			if _, exists := changedOldVers[bookID]; !exists {
				changedOldVers[bookID] = oldVer
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if unionZipCopied > 0 {
		s.invalidateArchiveIndexStats()
	}

	// Invoke registered post-migration hook only after heavy conn and all SQLite write
	// transactions are closed so the hook may open its own Store.WithTx safely.
	if hook := s.bookVersionMigrationHook(); hook != nil {
		if err := hook(ctx, changedOldVers); err != nil {
			return fmt.Errorf("book version migration hook: %w", err)
		}
	}

	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS book_version_v2_pending`); err != nil {
			return err
		}
		return upsertSetting(ctx, tx, bookVersionV2SettingKey, "1", nowText())
	})
}
