package database

// INVARIANT(§2.5, §2.8, §2.9)

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/txguard"
	"modernc.org/sqlite"
)

// ErrSearchIndexUnavailable is returned instead of falling back to unindexed
// full-table scans when FTS5 is unexpectedly unavailable, corrupted, or has an
// undrained backlog above the inline sync limit.
var ErrSearchIndexUnavailable = errors.New("search index is temporarily unavailable; please retry shortly")

const (
	searchFTSSeriesVersionKey = "search_fts_series_version"
	searchFTSBooksVersionKey  = "search_fts_books_version"
	searchFTSSeriesAnchorKey  = "search_fts_series_anchor"
	searchFTSBooksAnchorKey   = "search_fts_books_anchor"
	currentSearchFTSVersion   = "v4"

	searchFTSSeriesBatchSize = 2000
	searchFTSBooksBatchSize  = 5000
	searchFTSDrainBatchSize  = 2000
	searchFTSSyncInlineLimit = 500
)

var registerCJKSQLFuncsOnce sync.Once

func registerCJKSQLFunctions() {
	registerCJKSQLFuncsOnce.Do(func() {
		// Runtime-only deterministic helpers (never referenced in persistent SQLite triggers
		// so external sqlite3 tools remain 100% compatible with the database file).
		_ = sqlite.RegisterDeterministicScalarFunction(
			"cjk_key",
			1,
			func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				if len(args) == 0 || args[0] == nil {
					return "", nil
				}
				return cjk.SearchKey(driverValueToString(args[0])), nil
			},
		)
		_ = sqlite.RegisterDeterministicScalarFunction(
			"cjk_contains",
			2,
			func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				if len(args) < 2 || args[0] == nil || args[1] == nil {
					return int64(0), nil
				}
				needle := driverValueToString(args[1])
				if needle == "" {
					return int64(0), nil
				}
				haystack := cjk.SearchKey(driverValueToString(args[0]))
				if haystack == "" {
					return int64(0), nil
				}
				if strings.Contains(haystack, needle) {
					return int64(1), nil
				}
				return int64(0), nil
			},
		)
		_ = sqlite.RegisterDeterministicScalarFunction(
			"cjk_equals_any",
			2,
			func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				if len(args) < 2 || args[0] == nil || args[1] == nil {
					return int64(0), nil
				}
				packed := driverValueToString(args[1])
				if packed == "" {
					return int64(0), nil
				}
				key := cjk.SearchKey(driverValueToString(args[0]))
				if matchPackedFoldedKeys(packed, key) {
					return int64(1), nil
				}
				return int64(0), nil
			},
		)
		_ = sqlite.RegisterDeterministicScalarFunction(
			"norm_release_date",
			1,
			func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				if len(args) == 0 || args[0] == nil {
					return nil, nil
				}
				if norm, ok := normalizeReleaseDate(driverValueToString(args[0])); ok {
					return norm, nil
				}
				return nil, nil
			},
		)
	})
}

func matchPackedFoldedKeys(packed, needle string) bool {
	if needle == "" || packed == "" {
		return false
	}
	for len(packed) > 0 {
		var token string
		if idx := strings.IndexByte(packed, '\x1f'); idx >= 0 {
			token = packed[:idx]
			packed = packed[idx+1:]
		} else {
			token = packed
			packed = ""
		}
		if token == needle {
			return true
		}
	}
	return false
}

func driverValueToString(v driver.Value) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

func ensureSearchFTSTables(db *sql.DB) error {
	// If an older dev schema had contentfull FTS5 or TEXT dirty queue, migrate cleanly.
	var dirtyHasRowID bool
	if ok, _ := tableExists(db, "search_fts_dirty"); ok {
		dirtyHasRowID, _ = columnExists(db, "search_fts_dirty", "row_id")
		if !dirtyHasRowID {
			_, _ = db.Exec(`
DROP TRIGGER IF EXISTS trg_sfts_series_ai;
DROP TRIGGER IF EXISTS trg_sfts_series_au;
DROP TRIGGER IF EXISTS trg_sfts_series_ad;
DROP TRIGGER IF EXISTS trg_sfts_meta_ai;
DROP TRIGGER IF EXISTS trg_sfts_meta_au;
DROP TRIGGER IF EXISTS trg_sfts_meta_ad;
DROP TRIGGER IF EXISTS trg_sfts_tags_ai;
DROP TRIGGER IF EXISTS trg_sfts_tags_ad;
DROP TRIGGER IF EXISTS trg_sfts_book_tags_ai;
DROP TRIGGER IF EXISTS trg_sfts_book_tags_ad;
DROP TRIGGER IF EXISTS trg_sfts_genres_ai;
DROP TRIGGER IF EXISTS trg_sfts_genres_ad;
DROP TRIGGER IF EXISTS trg_sfts_authors_ai;
DROP TRIGGER IF EXISTS trg_sfts_authors_ad;
DROP TRIGGER IF EXISTS trg_sfts_books_ai;
DROP TRIGGER IF EXISTS trg_sfts_books_au;
DROP TRIGGER IF EXISTS trg_sfts_books_ad;
DROP TRIGGER IF EXISTS trg_sfts_book_metadata_ai;
DROP TRIGGER IF EXISTS trg_sfts_book_metadata_au;
DROP TRIGGER IF EXISTS trg_sfts_book_metadata_ad;
DROP TABLE IF EXISTS series_search_fts;
DROP TABLE IF EXISTS books_search_fts;
DROP TABLE IF EXISTS series_search_docs;
DROP TABLE IF EXISTS book_search_docs;
DROP TABLE IF EXISTS search_fts_dirty;
`)
		}
	}

	// Upgrade unguarded UPDATE triggers (without WHEN OLD.x IS NOT NEW.x) so unchanged
	// scanner upserts and rank-only Bangumi backfills never re-enqueue unchanged rows.
	var trgDef string
	if err := db.QueryRow(`SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='trigger' AND name='trg_sfts_books_au'`).Scan(&trgDef); err == nil &&
		trgDef != "" && !strings.Contains(strings.ToUpper(trgDef), "WHEN OLD.") {
		_, _ = db.Exec(`
DROP TRIGGER IF EXISTS trg_sfts_series_au;
DROP TRIGGER IF EXISTS trg_sfts_meta_au;
DROP TRIGGER IF EXISTS trg_sfts_books_au;
`)
	}

	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS search_fts_dirty (
  kind TEXT NOT NULL,
  row_id INTEGER NOT NULL,
  gen INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (kind, row_id)
) WITHOUT ROWID;

CREATE VIRTUAL TABLE IF NOT EXISTS series_search_fts USING fts5(
  name_fts,
  title_fts,
  alt_fts,
  publisher_fts,
  tags_fts,
  genres_fts,
  authors_fts,
  content='',
  contentless_delete=1,
  tokenize='unicode61 remove_diacritics 2'
);

CREATE VIRTUAL TABLE IF NOT EXISTS books_search_fts USING fts5(
  name_fts,
  content='',
  contentless_delete=1,
  tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS trg_sfts_series_ai AFTER INSERT ON series BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('s', NEW.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_series_au AFTER UPDATE OF name, library_id ON series
WHEN OLD.name IS NOT NEW.name OR OLD.library_id IS NOT NEW.library_id BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('s', NEW.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_series_ad AFTER DELETE ON series BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('s', OLD.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_meta_ai AFTER INSERT ON series_metadata BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_meta_au AFTER UPDATE OF title, publisher, alternate_titles_json ON series_metadata
WHEN OLD.title IS NOT NEW.title OR OLD.publisher IS NOT NEW.publisher OR OLD.alternate_titles_json IS NOT NEW.alternate_titles_json BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_meta_ad AFTER DELETE ON series_metadata BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = OLD.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_tags_ai AFTER INSERT ON series_tags BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_tags_ad AFTER DELETE ON series_tags BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = OLD.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_genres_ai AFTER INSERT ON series_genres BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_genres_ad AFTER DELETE ON series_genres BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = OLD.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_authors_ai AFTER INSERT ON series_authors BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_authors_ad AFTER DELETE ON series_authors BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen)
  SELECT 's', s.rowid, 1 FROM series s WHERE s.id = OLD.series_id
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_books_ai AFTER INSERT ON books BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('b', NEW.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_books_au AFTER UPDATE OF name, library_id ON books
WHEN OLD.name IS NOT NEW.name OR OLD.library_id IS NOT NEW.library_id BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('b', NEW.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_books_ad AFTER DELETE ON books BEGIN
  INSERT INTO search_fts_dirty(kind, row_id, gen) VALUES('b', OLD.rowid, 1)
  ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_book_metadata_ai AFTER INSERT ON book_metadata BEGIN
  INSERT INTO search_fts_dirty(kind,row_id,gen)
  SELECT 'b',b.rowid,1 FROM books b WHERE b.id=NEW.book_id
  ON CONFLICT(kind,row_id) DO UPDATE SET gen=gen+1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_book_metadata_au AFTER UPDATE OF title,summary,tags_json,authors_json ON book_metadata
WHEN (OLD.title,OLD.summary,OLD.tags_json,OLD.authors_json) IS NOT (NEW.title,NEW.summary,NEW.tags_json,NEW.authors_json) BEGIN
  INSERT INTO search_fts_dirty(kind,row_id,gen)
  SELECT 'b',b.rowid,1 FROM books b WHERE b.id=NEW.book_id
  ON CONFLICT(kind,row_id) DO UPDATE SET gen=gen+1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sfts_book_metadata_ad AFTER DELETE ON book_metadata BEGIN
  INSERT INTO search_fts_dirty(kind,row_id,gen)
  SELECT 'b',b.rowid,1 FROM books b WHERE b.id=OLD.book_id
  ON CONFLICT(kind,row_id) DO UPDATE SET gen=gen+1;
END;
`)
	return err
}

type ftsRowAnchor struct {
	RowID int64  `json:"r"`
	ID    string `json:"id"`
}

func (s *Store) saveRowAnchors(ctx context.Context, table, settingKey string) {
	//nolint:gosec // G202: table is an internal static literal ("series"|"books")
	rows, err := s.db.QueryContext(ctx,
		`SELECT rowid, id FROM `+table+` ORDER BY rowid DESC LIMIT 3`)
	if err != nil {
		return
	}
	defer rows.Close()
	var anchors []ftsRowAnchor
	for rows.Next() {
		var a ftsRowAnchor
		if err := rows.Scan(&a.RowID, &a.ID); err == nil {
			anchors = append(anchors, a)
		}
	}
	if err := rows.Err(); err != nil {
		return
	}
	raw, _ := json.Marshal(anchors)
	_ = s.SetSetting(ctx, settingKey, string(raw))
}

// rowAnchorsShifted detects whether an external VACUUM renumbered implicit
// rowids on table while the process was stopped.
func (s *Store) rowAnchorsShifted(ctx context.Context, table, settingKey string) bool {
	raw, err := s.GetSetting(ctx, settingKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return false
	}
	var anchors []ftsRowAnchor
	if err := json.Unmarshal([]byte(raw), &anchors); err != nil {
		return false
	}
	for _, a := range anchors {
		var curRowID int64
		err := s.db.QueryRowContext(ctx, `SELECT rowid FROM `+table+` WHERE id=?`, a.ID).Scan(&curRowID)
		if err == nil && curRowID != a.RowID {
			return true
		}
	}
	return false
}

// searchFTSUpgradeState reports whether series_search_fts or books_search_fts
// need a full rebuild due to lagging version, shifted rowid anchors after an
// external VACUUM, or a missing/empty FTS5 index on a non-empty base table.
// Empty base tables do not require a rebuild.
func (s *Store) searchFTSUpgradeState(ctx context.Context) (needSeries, needBooks bool, err error) {
	if s == nil || s.db == nil {
		return false, false, nil
	}
	seriesVer, err := s.GetSetting(ctx, searchFTSSeriesVersionKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	booksVer, err := s.GetSetting(ctx, searchFTSBooksVersionKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	seriesTblOK, err := tableExists(s.db, "series_search_fts")
	if err != nil {
		return false, false, err
	}
	booksTblOK, err := tableExists(s.db, "books_search_fts")
	if err != nil {
		return false, false, err
	}

	needSeries = !seriesTblOK || seriesVer != currentSearchFTSVersion || s.rowAnchorsShifted(ctx, "series", searchFTSSeriesAnchorKey)
	needBooks = !booksTblOK || booksVer != currentSearchFTSVersion || s.rowAnchorsShifted(ctx, "books", searchFTSBooksAnchorKey)

	if needSeries {
		var hasSeries int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series LIMIT 1)`).Scan(&hasSeries); err != nil {
			return false, false, err
		}
		if hasSeries == 0 {
			needSeries = false
		}
	} else {
		missing, mErr := s.searchFTSIndexEmptyForNonEmptyTable(ctx, "series", "series_search_fts_docsize", "s")
		if mErr != nil {
			return false, false, mErr
		}
		needSeries = missing
	}

	if needBooks {
		var hasBooks int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM books LIMIT 1)`).Scan(&hasBooks); err != nil {
			return false, false, err
		}
		if hasBooks == 0 {
			needBooks = false
		}
	} else {
		missing, mErr := s.searchFTSIndexEmptyForNonEmptyTable(ctx, "books", "books_search_fts_docsize", "b")
		if mErr != nil {
			return false, false, mErr
		}
		needBooks = missing
	}
	return needSeries, needBooks, nil
}

func (s *Store) searchFTSIndexEmptyForNonEmptyTable(ctx context.Context, baseTable, docsizeTable, kind string) (bool, error) {
	var hasDoc int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+docsizeTable+` LIMIT 1)`).Scan(&hasDoc); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return true, nil
	}
	if hasDoc != 0 {
		return false, nil
	}
	var hasBase int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+baseTable+` LIMIT 1)`).Scan(&hasBase); err != nil {
		return false, err
	}
	if hasBase == 0 {
		return false, nil
	}
	var hasDirty int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM search_fts_dirty WHERE kind=? LIMIT 1)`, kind).Scan(&hasDirty); err != nil {
		return false, err
	}
	return hasDirty == 0, nil
}

// markEmptySearchFTSVersionsReady persists currentSearchFTSVersion for empty
// tables on brand-new databases so subsequent opens never treat them as legacy.
func (s *Store) markEmptySearchFTSVersionsReady(ctx context.Context) error {
	seriesVer, err := s.GetSetting(ctx, searchFTSSeriesVersionKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if seriesVer != currentSearchFTSVersion {
		var hasSeries int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series LIMIT 1)`).Scan(&hasSeries); err != nil {
			return err
		}
		if hasSeries == 0 {
			if err := s.SetSetting(ctx, searchFTSSeriesVersionKey, currentSearchFTSVersion); err != nil {
				return err
			}
		}
	}
	booksVer, err := s.GetSetting(ctx, searchFTSBooksVersionKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if booksVer != currentSearchFTSVersion {
		var hasBooks int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM books LIMIT 1)`).Scan(&hasBooks); err != nil {
			return err
		}
		if hasBooks == 0 {
			if err := s.SetSetting(ctx, searchFTSBooksVersionKey, currentSearchFTSVersion); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) startSearchFTSWorker() {
	ctx := context.Background()
	_ = s.markEmptySearchFTSVersionsReady(ctx)
	needSeries, needBooks, err := s.searchFTSUpgradeState(ctx)
	if err != nil {
		needSeries, needBooks = !s.fts.seriesReady.Load(), !s.fts.booksReady.Load()
	}

	if !needSeries {
		s.fts.seriesReady.Store(true)
	}
	if !needBooks {
		s.fts.booksReady.Store(true)
	}

	s.fts.wg.Add(1)
	go s.runSearchFTSWorker(needSeries, needBooks)
}

func (s *Store) wakeSearchFTSWorker() {
	if s.fts.wake == nil {
		return
	}
	select {
	case s.fts.wake <- struct{}{}:
	default:
	}
}

func (s *Store) triggerSearchFTSSelfHeal(kind string, cause error) {
	if s == nil {
		return
	}
	if kind == "s" || kind == "all" {
		s.fts.seriesReady.Store(false)
		if s.fts.needHealSeries.CompareAndSwap(false, true) {
			slog.Warn("series FTS5 index unavailable; scheduling async self-heal rebuild", "error", cause)
		}
	}
	if kind == "b" || kind == "all" {
		s.fts.booksReady.Store(false)
		if s.fts.needHealBooks.CompareAndSwap(false, true) {
			slog.Warn("books FTS5 index unavailable; scheduling async self-heal rebuild", "error", cause)
		}
	}
	s.wakeSearchFTSWorker()
}

func isSearchFTSQueryError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "fts5") ||
		strings.Contains(msg, "series_search_fts") ||
		strings.Contains(msg, "books_search_fts") ||
		strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "corrupt")
}

func (s *Store) handleSearchFTSQueryError(usedSeries, usedBooks bool, err error) error {
	if !isSearchFTSQueryError(err) {
		return err
	}
	switch {
	case usedSeries && usedBooks:
		s.triggerSearchFTSSelfHeal("all", err)
	case usedSeries:
		s.triggerSearchFTSSelfHeal("s", err)
	case usedBooks:
		s.triggerSearchFTSSelfHeal("b", err)
	}
	return fmt.Errorf("%w: %v", ErrSearchIndexUnavailable, err)
}

func (s *Store) runSearchFTSWorker(needSeries, needBooks bool) {
	defer s.fts.wg.Done()
	ctx := s.fts.stopCtx
	if gate := s.activeUpgradeGate(); gate != nil && !gate.Ready() {
		if err := gate.WaitReady(ctx); err != nil {
			return
		}
	}

	rebuildPending := func(wantSeries, wantBooks bool) {
		retryBackoff := 2 * time.Second
		for (wantSeries || wantBooks) && ctx.Err() == nil {
			failed := false
			if wantSeries {
				if err := s.rebuildSeriesFTS(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					slog.Warn("rebuild series FTS5 index failed; will retry", "error", err, "backoff", retryBackoff)
					failed = true
				} else {
					s.fts.seriesReady.Store(true)
					wantSeries = false
				}
			}
			if ctx.Err() != nil {
				return
			}
			if wantBooks && !failed {
				if err := s.rebuildBooksFTS(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					slog.Warn("rebuild books FTS5 index failed; will retry", "error", err, "backoff", retryBackoff)
					failed = true
				} else {
					s.fts.booksReady.Store(true)
					wantBooks = false
				}
			}
			if !failed {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-s.fts.wake:
			case <-time.After(retryBackoff):
			}
			if retryBackoff < 30*time.Second {
				retryBackoff = min(retryBackoff*2, 30*time.Second)
			}
		}
	}

	// Re-check readiness after WaitReady in case RunStartupUpgrade already built FTS.
	if needSeries && s.fts.seriesReady.Load() {
		needSeries = false
	}
	if needBooks && s.fts.booksReady.Load() {
		needBooks = false
	}
	rebuildPending(needSeries || s.fts.needHealSeries.Swap(false), needBooks || s.fts.needHealBooks.Swap(false))
	if ctx.Err() != nil {
		return
	}

	s.drainDirtyLoop(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.fts.wake:
			healS := s.fts.needHealSeries.Swap(false)
			healB := s.fts.needHealBooks.Swap(false)
			if healS || healB {
				rebuildPending(healS, healB)
				if ctx.Err() != nil {
					return
				}
			}
			s.drainDirtyLoop(ctx)
		}
	}
}

func (s *Store) drainDirtyLoop(ctx context.Context) {
	for ctx.Err() == nil {
		moreS := false
		moreB := false
		busy := false
		if s.fts.seriesReady.Load() {
			n, err := s.syncDirtySearchFTSKind(ctx, "s", searchFTSSeriesBatchSize)
			moreS = err == nil && n >= searchFTSSeriesBatchSize
			busy = IsBusyError(err)
		}
		if ctx.Err() != nil {
			return
		}
		if s.fts.booksReady.Load() {
			n, err := s.syncDirtySearchFTSKind(ctx, "b", searchFTSBooksBatchSize)
			moreB = err == nil && n >= searchFTSBooksBatchSize
			busy = busy || IsBusyError(err)
		}
		if !moreS && !moreB && !busy {
			return
		}
		delay := 5 * time.Millisecond
		if busy {
			delay = 150 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// WaitSearchIndexReady waits until both series and books FTS5 indexes have
// completed initial build and drained pending dirty rows.
func (s *Store) WaitSearchIndexReady(ctx context.Context) error {
	for {
		if s.fts.seriesReady.Load() && s.fts.booksReady.Load() {
			for {
				ns, err := s.syncDirtySearchFTSKind(ctx, "s", searchFTSSeriesBatchSize)
				if err != nil {
					return err
				}
				nb, err := s.syncDirtySearchFTSKind(ctx, "b", searchFTSBooksBatchSize)
				if err != nil {
					return err
				}
				if ns == 0 && nb == 0 {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.fts.stopCtx.Done():
			return s.fts.stopCtx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

// FlushSearchFTSDirtyBatch synchronously drains at most limit pending rows
// (clamped to [1, searchFTSDrainBatchSize]) for kind ("s" or "b") inside a
// single independent short transaction.
//
// Lock-order red line: internal lock order is strictly s.fts.mu -> s.beginTx.
// Callers MUST NOT hold Store.WithTx or any outer mutex (e.g., Store.unionMu
// or extmeta.Manager.mu) when calling this method.
func (s *Store) FlushSearchFTSDirtyBatch(ctx context.Context, kind string, limit int) (int, error) {
	txguard.AssertNoMainDBTx(ctx, "database.Store.FlushSearchFTSDirtyBatch")
	if s == nil || s.db == nil {
		return 0, nil
	}
	if kind != "s" && kind != "b" {
		return 0, fmt.Errorf("invalid search FTS dirty kind %q", kind)
	}
	if limit <= 0 || limit > searchFTSDrainBatchSize {
		limit = searchFTSDrainBatchSize
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.syncDirtySearchFTSKind(ctx, kind, limit)
}

// DrainSearchFTSDirty synchronously drains all pending search_fts_dirty rows
// for both series ("s") and books ("b") in bounded micro-batches (<= 2000 rows
// per short transaction) so concurrent readers are never starved. Returns in
// O(1) when the dirty queue is empty and stops promptly on ctx cancellation.
//
// Lock-order red line: internal lock order is strictly s.fts.mu -> s.beginTx.
// Callers MUST NOT invoke DrainSearchFTSDirty inside Store.WithTx or while
// holding any outer mutex (e.g., Store.unionMu or extmeta.Manager.mu).
func (s *Store) DrainSearchFTSDirty(ctx context.Context) error {
	txguard.AssertNoMainDBTx(ctx, "database.Store.DrainSearchFTSDirty")
	if s == nil || s.db == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var hasAny int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM search_fts_dirty LIMIT 1)`).Scan(&hasAny); err != nil {
		return err
	}
	if hasAny == 0 {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ns, err := s.FlushSearchFTSDirtyBatch(ctx, "s", searchFTSDrainBatchSize)
		if err != nil {
			if IsBusyError(err) && ctx.Err() == nil {
				if !waitDrainRetry(ctx, 50*time.Millisecond) {
					return ctx.Err()
				}
				continue
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		nb, err := s.FlushSearchFTSDirtyBatch(ctx, "b", searchFTSDrainBatchSize)
		if err != nil {
			if IsBusyError(err) && ctx.Err() == nil {
				if !waitDrainRetry(ctx, 50*time.Millisecond) {
					return ctx.Err()
				}
				continue
			}
			return err
		}
		if ns == 0 && nb == 0 {
			return nil
		}
	}
}

func waitDrainRetry(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

// SearchIndexReady reports whether series and books FTS5 indexes are ready.
func (s *Store) SearchIndexReady() (seriesReady, booksReady bool) {
	return s.fts.seriesReady.Load(), s.fts.booksReady.Load()
}

// requireSearchFTSFresh guarantees the requested FTS5 index ("s" or "b") is
// ready and up to date. Small dirty backlogs (1..500 rows, e.g. interactive
// single-item edits) are flushed synchronously inline for immediate visibility.
// If the index is unexpectedly unready or backlogged beyond the inline limit,
// it wakes/schedules async self-heal and returns ErrSearchIndexUnavailable
// rather than falling back to an unindexed full-table scan.
func (s *Store) requireSearchFTSFresh(ctx context.Context, kind string) error {
	if kind == "s" && !s.fts.seriesReady.Load() {
		s.triggerSearchFTSSelfHeal("s", errors.New("series FTS5 index not ready"))
		return ErrSearchIndexUnavailable
	}
	if kind == "b" && !s.fts.booksReady.Load() {
		s.triggerSearchFTSSelfHeal("b", errors.New("books FTS5 index not ready"))
		return ErrSearchIndexUnavailable
	}
	var hasDirty int
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM search_fts_dirty WHERE kind=? LIMIT 1)`, kind).Scan(&hasDirty); err != nil {
		return err
	}
	if hasDirty == 0 {
		return nil
	}
	var dirtyCnt int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM search_fts_dirty WHERE kind=? LIMIT ?)`,
		kind, searchFTSSyncInlineLimit+1).Scan(&dirtyCnt); err != nil {
		return err
	}
	if dirtyCnt > searchFTSSyncInlineLimit {
		s.wakeSearchFTSWorker()
		slog.Warn("search FTS5 dirty backlog exceeds inline sync limit; refusing unindexed fallback scan",
			"kind", kind, "backlog_at_least", dirtyCnt, "limit", searchFTSSyncInlineLimit)
		return ErrSearchIndexUnavailable
	}
	if _, err := s.syncDirtySearchFTSKind(ctx, kind, searchFTSSyncInlineLimit); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isSearchFTSQueryError(err) {
			s.triggerSearchFTSSelfHeal(kind, err)
			return fmt.Errorf("%w: %v", ErrSearchIndexUnavailable, err)
		}
		return err
	}
	return nil
}

// requireSearchFTSFreshPair checks readiness/freshness for series and/or books
// FTS indexes together so if both are unexpectedly unready, both are scheduled
// for async self-heal immediately on the first failing request.
func (s *Store) requireSearchFTSFreshPair(ctx context.Context, needSeries, needBooks bool) error {
	var errS, errB error
	if needSeries {
		errS = s.requireSearchFTSFresh(ctx, "s")
	}
	if needBooks {
		errB = s.requireSearchFTSFresh(ctx, "b")
	}
	if errS != nil {
		return errS
	}
	return errB
}

// ensureSearchFTSFresh reports whether the requested FTS5 index is ready and
// synchronized (retaining compatibility with internal tests).
func (s *Store) ensureSearchFTSFresh(ctx context.Context, kind string) bool {
	return s.requireSearchFTSFresh(ctx, kind) == nil
}

type dirtyRowItem struct {
	rowID int64
	gen   int64
}

type seriesFTSRow struct {
	rowID     int64
	seriesID  string
	name      string
	title     string
	publisher string
	altJSON   string
	tags      []string
	genres    []string
	authors   []string
}

func decodeAlternateTitleTexts(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var items []AlternateTitle
	if err := json.Unmarshal([]byte(raw), &items); err == nil {
		out := make([]string, 0, len(items))
		for _, item := range items {
			if t := strings.TrimSpace(item.Title); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	var plain []string
	if err := json.Unmarshal([]byte(raw), &plain); err == nil {
		return plain
	}
	return nil
}

func (s *Store) rebuildSeriesFTS(ctx context.Context) error {
	return s.rebuildSeriesFTSWithProgress(ctx, nil)
}

func (s *Store) rebuildSeriesFTSWithProgress(ctx context.Context, onBatch func(lastRowID int64)) error {
	// Full FTS5 rebuild runs on an isolated ephemeral heavy-task connection with
	// dynamic cache_size on large DBs (>= 4 MiB) and physically releases memory on exit.
	if err := s.withHeavyTaskConnIfLarge(ctx, heavyTaskConnOptions{}, func(conn *sql.Conn) error {
		s.fts.mu.Lock()
		err := withConnTx(ctx, conn, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO series_search_fts(series_search_fts) VALUES('delete-all')`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM search_fts_dirty WHERE kind='s'`); err != nil {
				return err
			}
			return nil
		})
		s.fts.mu.Unlock()
		if err != nil {
			return err
		}

		beginOnConn := func(txCtx context.Context) (*managedTx, error) {
			return beginConnTx(txCtx, conn)
		}
		var lastRowID int64
		for ctx.Err() == nil {
			batch, err := loadSeriesFTSBatchAfterOn(ctx, conn, lastRowID, searchFTSSeriesBatchSize)
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			lastRowID = batch[len(batch)-1].rowID
			s.fts.mu.Lock()
			err = upsertSeriesFTSRowsOn(ctx, beginOnConn, batch, nil, nil, false)
			s.fts.mu.Unlock()
			if err != nil {
				return err
			}
			if onBatch != nil {
				onBatch(lastRowID)
			}
			if len(batch) < searchFTSSeriesBatchSize {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for ctx.Err() == nil {
			n, err := s.syncDirtySearchFTSKindOn(ctx, conn, beginOnConn, "s", searchFTSSeriesBatchSize)
			if err != nil {
				return err
			}
			if n == 0 {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.fts.mu.Lock()
		_, _ = conn.ExecContext(ctx, `INSERT INTO series_search_fts(series_search_fts) VALUES('optimize')`)
		s.fts.mu.Unlock()
		return nil
	}); err != nil {
		return err
	}
	s.saveRowAnchors(ctx, "series", searchFTSSeriesAnchorKey)
	return s.SetSetting(ctx, searchFTSSeriesVersionKey, currentSearchFTSVersion)
}

func loadSeriesFTSBatchAfterOn(ctx context.Context, q catalogQuerier, lastRowID int64, limit int) ([]seriesFTSRow, error) {
	rows, err := q.QueryContext(ctx, `
SELECT s.rowid, s.id, s.name,
       COALESCE(sm.title,''), COALESCE(sm.publisher,''), COALESCE(sm.alternate_titles_json,'')
FROM series s
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.rowid > ?
ORDER BY s.rowid ASC
LIMIT ?`, lastRowID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]seriesFTSRow, 0, min(limit, 256))
	for rows.Next() {
		var r seriesFTSRow
		if err := rows.Scan(&r.rowID, &r.seriesID, &r.name, &r.title, &r.publisher, &r.altJSON); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	if err := attachSeriesFTSTaxonomiesOn(ctx, q, out); err != nil {
		return nil, err
	}
	return out, nil
}

func loadSeriesFTSByRowIDsOn(ctx context.Context, q catalogQuerier, rowIDs []int64) ([]seriesFTSRow, map[int64]bool, error) {
	if len(rowIDs) == 0 {
		return nil, nil, nil
	}
	present := make(map[int64]bool, len(rowIDs))
	out := make([]seriesFTSRow, 0, len(rowIDs))
	for start := 0; start < len(rowIDs); start += sqlInChunkSize {
		end := min(start+sqlInChunkSize, len(rowIDs))
		chunk := rowIDs[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.rowid, s.id, s.name,
       COALESCE(sm.title,''), COALESCE(sm.publisher,''), COALESCE(sm.alternate_titles_json,'')
FROM series s
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.rowid IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r seriesFTSRow
				if err := rows.Scan(&r.rowID, &r.seriesID, &r.name, &r.title, &r.publisher, &r.altJSON); err != nil {
					return err
				}
				present[r.rowID] = true
				out = append(out, r)
			}
			return rows.Err()
		}(); err != nil {
			return nil, nil, err
		}
	}
	if len(out) > 0 {
		if err := attachSeriesFTSTaxonomiesOn(ctx, q, out); err != nil {
			return nil, nil, err
		}
	}
	return out, present, nil
}

func attachSeriesFTSTaxonomiesOn(ctx context.Context, q catalogQuerier, batch []seriesFTSRow) error {
	idxByID := make(map[string]int, len(batch))
	ids := make([]string, len(batch))
	for i := range batch {
		idxByID[batch[i].seriesID] = i
		ids[i] = batch[i].seriesID
	}
	for _, chunk := range chunkStrings(ids, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			tRows, err := q.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, tag FROM series_tags WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer tRows.Close()
			for tRows.Next() {
				var sid, val string
				if err := tRows.Scan(&sid, &val); err != nil {
					return err
				}
				if idx, ok := idxByID[sid]; ok {
					batch[idx].tags = append(batch[idx].tags, val)
				}
			}
			return tRows.Err()
		}(); err != nil {
			return err
		}

		if err := func() error {
			btRows, err := q.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, tag FROM series_book_tags WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer btRows.Close()
			for btRows.Next() {
				var sid, val string
				if err := btRows.Scan(&sid, &val); err != nil {
					return err
				}
				if idx, ok := idxByID[sid]; ok {
					batch[idx].tags = append(batch[idx].tags, val)
				}
			}
			return btRows.Err()
		}(); err != nil {
			return err
		}

		if err := func() error {
			gRows, err := q.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, genre FROM series_genres WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer gRows.Close()
			for gRows.Next() {
				var sid, val string
				if err := gRows.Scan(&sid, &val); err != nil {
					return err
				}
				if idx, ok := idxByID[sid]; ok {
					batch[idx].genres = append(batch[idx].genres, val)
				}
			}
			return gRows.Err()
		}(); err != nil {
			return err
		}

		if err := func() error {
			aRows, err := q.QueryContext(ctx, ExpandInPlaceholders(`SELECT series_id, name FROM series_authors WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer aRows.Close()
			for aRows.Next() {
				var sid, val string
				if err := aRows.Scan(&sid, &val); err != nil {
					return err
				}
				if idx, ok := idxByID[sid]; ok {
					batch[idx].authors = append(batch[idx].authors, val)
				}
			}
			return aRows.Err()
		}(); err != nil {
			return err
		}
	}
	return nil
}

type bookFTSRow struct {
	rowID                                       int64
	name, title, summary, tagsJSON, authorsJSON string
}

const bookFTSColumns = `b.rowid,b.name,COALESCE(bm.title,''),COALESCE(bm.summary,''),COALESCE(bm.tags_json,'[]'),COALESCE(bm.authors_json,'[]')`

func (r bookFTSRow) indexText() string {
	var tags []string
	var authors []Author
	_ = json.Unmarshal([]byte(r.tagsJSON), &tags)
	_ = json.Unmarshal([]byte(r.authorsJSON), &authors)
	parts := append([]string{r.name, r.title, r.summary}, tags...)
	for _, author := range authors {
		parts = append(parts, author.Name)
	}
	return cjk.FTSIndexText(strings.Join(parts, " "))
}

func (s *Store) rebuildBooksFTS(ctx context.Context) error {
	return s.rebuildBooksFTSWithProgress(ctx, nil)
}

func (s *Store) rebuildBooksFTSWithProgress(ctx context.Context, onBatch func(lastRowID int64)) error {
	// Full FTS5 rebuild runs on an isolated ephemeral heavy-task connection with
	// dynamic cache_size on large DBs (>= 4 MiB) and physically releases memory on exit.
	if err := s.withHeavyTaskConnIfLarge(ctx, heavyTaskConnOptions{}, func(conn *sql.Conn) error {
		s.fts.mu.Lock()
		err := withConnTx(ctx, conn, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO books_search_fts(books_search_fts) VALUES('delete-all')`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM search_fts_dirty WHERE kind='b'`); err != nil {
				return err
			}
			return nil
		})
		s.fts.mu.Unlock()
		if err != nil {
			return err
		}

		beginOnConn := func(txCtx context.Context) (*managedTx, error) {
			return beginConnTx(txCtx, conn)
		}
		var lastRowID int64
		for ctx.Err() == nil {
			batch, err := func() ([]bookFTSRow, error) {
				rows, err := conn.QueryContext(ctx, `
SELECT `+bookFTSColumns+`
FROM books b LEFT JOIN book_metadata bm ON bm.book_id=b.id
WHERE b.rowid > ?
ORDER BY b.rowid ASC
LIMIT ?`, lastRowID, searchFTSBooksBatchSize)
				if err != nil {
					return nil, err
				}
				defer rows.Close()
				batch := make([]bookFTSRow, 0, min(searchFTSBooksBatchSize, 512))
				for rows.Next() {
					var r bookFTSRow
					if err := rows.Scan(&r.rowID, &r.name, &r.title, &r.summary, &r.tagsJSON, &r.authorsJSON); err != nil {
						return nil, err
					}
					batch = append(batch, r)
				}
				return batch, rows.Err()
			}()
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			lastRowID = batch[len(batch)-1].rowID
			s.fts.mu.Lock()
			err = upsertBookFTSRowsOn(ctx, beginOnConn, batch, nil, nil, false)
			s.fts.mu.Unlock()
			if err != nil {
				return err
			}
			if onBatch != nil {
				onBatch(lastRowID)
			}
			if len(batch) < searchFTSBooksBatchSize {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for ctx.Err() == nil {
			n, err := s.syncDirtySearchFTSKindOn(ctx, conn, beginOnConn, "b", searchFTSBooksBatchSize)
			if err != nil {
				return err
			}
			if n == 0 {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.fts.mu.Lock()
		_, _ = conn.ExecContext(ctx, `INSERT INTO books_search_fts(books_search_fts) VALUES('optimize')`)
		s.fts.mu.Unlock()
		return nil
	}); err != nil {
		return err
	}
	s.saveRowAnchors(ctx, "books", searchFTSBooksAnchorKey)
	return s.SetSetting(ctx, searchFTSBooksVersionKey, currentSearchFTSVersion)
}

func loadBooksFTSByRowIDsOn(ctx context.Context, q catalogQuerier, rowIDs []int64) ([]bookFTSRow, map[int64]bool, error) {
	if len(rowIDs) == 0 {
		return nil, nil, nil
	}
	present := make(map[int64]bool, len(rowIDs))
	out := make([]bookFTSRow, 0, len(rowIDs))
	for start := 0; start < len(rowIDs); start += sqlInChunkSize {
		end := min(start+sqlInChunkSize, len(rowIDs))
		chunk := rowIDs[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := q.QueryContext(ctx, ExpandInPlaceholders(`
SELECT `+bookFTSColumns+` FROM books b LEFT JOIN book_metadata bm ON bm.book_id=b.id WHERE b.rowid IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r bookFTSRow
				if err := rows.Scan(&r.rowID, &r.name, &r.title, &r.summary, &r.tagsJSON, &r.authorsJSON); err != nil {
					return err
				}
				present[r.rowID] = true
				out = append(out, r)
			}
			return rows.Err()
		}(); err != nil {
			return nil, nil, err
		}
	}
	return out, present, nil
}

// syncDirtySearchFTSKind reads a snapshot of dirty (row_id, gen) entries, loads
// their latest source state, updates FTS5, and atomically deletes only matching
// (row_id, gen) rows in the same transaction so concurrent writes (which bump
// gen) or transaction rollbacks never lose updates.
func (s *Store) syncDirtySearchFTSKind(ctx context.Context, kind string, limit int) (int, error) {
	return s.syncDirtySearchFTSKindOn(ctx, s.db, s.beginTx, kind, limit)
}

func (s *Store) syncDirtySearchFTSKindOn(
	ctx context.Context,
	q catalogQuerier,
	beginFn func(context.Context) (*managedTx, error),
	kind string,
	limit int,
) (int, error) {
	s.fts.mu.Lock()
	defer s.fts.mu.Unlock()

	rows, err := q.QueryContext(ctx,
		`SELECT row_id, gen FROM search_fts_dirty WHERE kind=? ORDER BY row_id ASC LIMIT ?`, kind, limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var items []dirtyRowItem
	var rowIDs []int64
	for rows.Next() {
		var it dirtyRowItem
		if err := rows.Scan(&it.rowID, &it.gen); err != nil {
			return 0, err
		}
		items = append(items, it)
		rowIDs = append(rowIDs, it.rowID)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	_ = rows.Close()
	if len(items) == 0 {
		return 0, nil
	}

	if kind == "s" {
		loaded, present, err := loadSeriesFTSByRowIDsOn(ctx, q, rowIDs)
		if err != nil {
			return 0, err
		}
		var deleted []int64
		for _, rid := range rowIDs {
			if !present[rid] {
				deleted = append(deleted, rid)
			}
		}
		if err := upsertSeriesFTSRowsOn(ctx, beginFn, loaded, deleted, items, true); err != nil {
			return 0, err
		}
		return len(items), nil
	}

	loaded, present, err := loadBooksFTSByRowIDsOn(ctx, q, rowIDs)
	if err != nil {
		return 0, err
	}
	var deleted []int64
	for _, rid := range rowIDs {
		if !present[rid] {
			deleted = append(deleted, rid)
		}
	}
	if err := upsertBookFTSRowsOn(ctx, beginFn, loaded, deleted, items, true); err != nil {
		return 0, err
	}
	return len(items), nil
}

func upsertSeriesFTSRowsOn(
	ctx context.Context,
	beginFn func(context.Context) (*managedTx, error),
	rows []seriesFTSRow,
	deletedRowIDs []int64,
	clearDirty []dirtyRowItem,
	deleteBeforeInsert bool,
) error {
	mtx, err := beginFn(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var deleteFTSStmt *sql.Stmt
	if deleteBeforeInsert || len(deletedRowIDs) > 0 {
		deleteFTSStmt, err = tx.PrepareContext(ctx, `DELETE FROM series_search_fts WHERE rowid=?`)
		if err != nil {
			return err
		}
		defer deleteFTSStmt.Close()
	}

	insertFTSStmt, err := tx.PrepareContext(ctx, `
INSERT INTO series_search_fts(
  rowid, name_fts, title_fts, alt_fts, publisher_fts, tags_fts, genres_fts, authors_fts
) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insertFTSStmt.Close()

	for _, rid := range deletedRowIDs {
		if _, err := deleteFTSStmt.ExecContext(ctx, rid); err != nil {
			return err
		}
	}

	for _, r := range rows {
		if deleteBeforeInsert {
			if _, err := deleteFTSStmt.ExecContext(ctx, r.rowID); err != nil {
				return err
			}
		}
		if _, err := insertFTSStmt.ExecContext(ctx,
			r.rowID,
			cjk.FTSIndexText(r.name),
			cjk.FTSIndexText(r.title),
			cjk.FTSJoinValues(decodeAlternateTitleTexts(r.altJSON)),
			cjk.FTSIndexText(r.publisher),
			cjk.FTSJoinValues(r.tags),
			cjk.FTSJoinValues(r.genres),
			cjk.FTSJoinValues(r.authors),
		); err != nil {
			return err
		}
	}

	if len(clearDirty) > 0 {
		delDirtyStmt, err := tx.PrepareContext(ctx, `DELETE FROM search_fts_dirty WHERE kind='s' AND row_id=? AND gen=?`)
		if err != nil {
			return err
		}
		defer delDirtyStmt.Close()
		for _, it := range clearDirty {
			if _, err := delDirtyStmt.ExecContext(ctx, it.rowID, it.gen); err != nil {
				return err
			}
		}
	}
	return mtx.Commit()
}

func upsertBookFTSRowsOn(
	ctx context.Context,
	beginFn func(context.Context) (*managedTx, error),
	rows []bookFTSRow,
	deletedRowIDs []int64,
	clearDirty []dirtyRowItem,
	deleteBeforeInsert bool,
) error {
	mtx, err := beginFn(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var deleteFTSStmt *sql.Stmt
	if deleteBeforeInsert || len(deletedRowIDs) > 0 {
		deleteFTSStmt, err = tx.PrepareContext(ctx, `DELETE FROM books_search_fts WHERE rowid=?`)
		if err != nil {
			return err
		}
		defer deleteFTSStmt.Close()
	}

	insertFTSStmt, err := tx.PrepareContext(ctx, `
INSERT INTO books_search_fts(rowid, name_fts) VALUES(?,?)`)
	if err != nil {
		return err
	}
	defer insertFTSStmt.Close()

	for _, rid := range deletedRowIDs {
		if _, err := deleteFTSStmt.ExecContext(ctx, rid); err != nil {
			return err
		}
	}

	for _, r := range rows {
		if deleteBeforeInsert {
			if _, err := deleteFTSStmt.ExecContext(ctx, r.rowID); err != nil {
				return err
			}
		}
		if _, err := insertFTSStmt.ExecContext(ctx, r.rowID, r.indexText()); err != nil {
			return err
		}
	}

	if len(clearDirty) > 0 {
		delDirtyStmt, err := tx.PrepareContext(ctx, `DELETE FROM search_fts_dirty WHERE kind='b' AND row_id=? AND gen=?`)
		if err != nil {
			return err
		}
		defer delDirtyStmt.Close()
		for _, it := range clearDirty {
			if _, err := delDirtyStmt.ExecContext(ctx, it.rowID, it.gen); err != nil {
				return err
			}
		}
	}
	return mtx.Commit()
}

// NotifyBookSearchDirty wakes the search worker after a committed batch of book metadata writes.
func (s *Store) NotifyBookSearchDirty() {
	s.wakeSearchFTSWorker()
}
