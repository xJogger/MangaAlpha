package extmeta

// INVARIANT(§5.1, §5.5)

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

// ErrLibraryExportInProgress is returned when a concurrent library metadata export
// or library-to-source conversion is already running on this Manager.
var ErrLibraryExportInProgress = errors.New("library metadata export already in progress")

const (
	ExportCoverModeAll        = "all_covers"
	ExportCoverModeSeriesOnly = "series_only"
	ExportCoverModeNone       = "none"

	exportSeriesBatchSize = 100
	exportCommitEvery     = 50
)

// LibraryExportOptions controls how physical libraries are exported into a
// standalone mangaalpha_meta_v2 SQLite database (100% zero archive unpacking).
type LibraryExportOptions struct {
	LibraryIDs             []string
	CoverMode              string
	IncludeReadingProgress bool
	ProgressUserID         string
}

// LibraryExportStats summarizes the contents written to an exported library SQLite DB.
type LibraryExportStats struct {
	SeriesCount       int64  `json:"seriesCount"`
	BookCount         int64  `json:"bookCount"`
	CoverCount        int64  `json:"coverCount"`
	ProgressCount     int64  `json:"progressCount"`
	SkippedBlankCount int64  `json:"skippedBlankCount"`
	FileSize          int64  `json:"fileSize"`
	SHA256            string `json:"sha256"`
}

// ConvertLibrarySourceOptions controls one-click export + local offline source registration.
type ConvertLibrarySourceOptions struct {
	LibraryExportOptions
	SourceName       string
	PinToTop         bool
	TargetLibraryIDs []string
}

// ConvertLibrarySourceResult describes a newly created local offline metadata source
// generated from existing library scraping results.
type ConvertLibrarySourceResult struct {
	SourceID      string     `json:"sourceId"`
	SourceName    string     `json:"sourceName"`
	SeriesCount   int64      `json:"seriesCount"`
	BookCount     int64      `json:"bookCount"`
	CoverCount    int64      `json:"coverCount"`
	ProgressCount int64      `json:"progressCount"`
	PinnedToTop   bool       `json:"pinnedToTop"`
	Source        SourceView `json:"source"`
}

// NormalizeExportCoverMode validates and normalizes cover export mode.
func NormalizeExportCoverMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return ExportCoverModeAll, nil
	}
	switch mode {
	case ExportCoverModeAll, ExportCoverModeSeriesOnly, ExportCoverModeNone:
		return mode, nil
	default:
		return "", fmt.Errorf("%w: unsupported coverMode %q", ErrInvalidConfig, raw)
	}
}

func (m *Manager) tryAcquireLibraryExport() (func(), bool) {
	// Atomic single-flight export guard prevents overlapping multi-GB temp SQLite builds.
	if !m.exportInProgress.CompareAndSwap(false, true) {
		return nil, false
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			m.exportInProgress.Store(false)
		})
	}, true
}

// ExportLibraryToSQLite streams scraped/curated metadata, pre-cached disk covers,
// and optional reading progress from eligible enabled physical libraries (strictly
// excluding hidden and virtual union libraries) into a standalone mangaalpha_meta_v2
// SQLite file at destPath.
//
// Zero-unpack guarantee: this method ONLY reads from main SQLite metadata tables and
// already-cached cover files on disk; it NEVER opens any comic archive or performs any
// remote HTTP fetch.
func (m *Manager) ExportLibraryToSQLite(
	ctx context.Context,
	destPath string,
	opts LibraryExportOptions,
) (LibraryExportStats, error) {
	if m == nil || m.store == nil {
		return LibraryExportStats{}, ErrUnavailable
	}
	coverMode, err := NormalizeExportCoverMode(opts.CoverMode)
	if err != nil {
		return LibraryExportStats{}, err
	}
	destPath = strings.TrimSpace(destPath)
	if destPath == "" {
		return LibraryExportStats{}, ErrInvalidConfig
	}
	release, ok := m.tryAcquireLibraryExport()
	if !ok {
		return LibraryExportStats{}, ErrLibraryExportInProgress
	}
	defer release()
	return m.exportLibraryToSQLiteLocked(ctx, destPath, coverMode, opts)
}

func (m *Manager) exportLibraryToSQLiteLocked(
	ctx context.Context,
	destPath string,
	coverMode string,
	opts LibraryExportOptions,
) (LibraryExportStats, error) {
	m.mu.RLock()
	hook := m.exportHookForTest
	m.mu.RUnlock()
	if hook != nil {
		hook(ctx)
		if err := ctx.Err(); err != nil {
			return LibraryExportStats{}, err
		}
	}

	libIDs, err := m.resolveExportPhysicalLibraries(ctx, opts.LibraryIDs)
	if err != nil {
		return LibraryExportStats{}, err
	}

	var progressUserID, progressOwnerUsername string
	if opts.IncludeReadingProgress {
		progressUserID = strings.TrimSpace(opts.ProgressUserID)
		if progressUserID == "" {
			if sc, ok := database.UserScopeFromContext(ctx); ok && strings.TrimSpace(sc.UserID) != "" {
				progressUserID = strings.TrimSpace(sc.UserID)
			}
		}
		if progressUserID == "" {
			progressUserID = database.PrimaryAdminUserID
		}
		if u, uErr := m.store.UserByID(ctx, progressUserID); uErr == nil {
			progressOwnerUsername = strings.TrimSpace(u.Username)
		}
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return LibraryExportStats{}, err
	}
	_ = os.Remove(destPath)
	_ = os.Remove(destPath + "-wal")
	_ = os.Remove(destPath + "-shm")

	outDB, err := openExtmetaSQLite(database.SQLiteFileURI(destPath, ""))
	if err != nil {
		return LibraryExportStats{}, fmt.Errorf("create export sqlite: %w", err)
	}
	outDB.SetMaxOpenConns(1)
	outDB.SetMaxIdleConns(1)
	closed := false
	cleanupOnErr := true
	var stats LibraryExportStats
	defer func() {
		if !closed {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = outDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = outDB.Close()
		}
		_ = os.Remove(destPath + "-wal")
		_ = os.Remove(destPath + "-shm")
		if cleanupOnErr {
			_ = os.Remove(destPath)
		}
		if stats.SeriesCount >= 1000 || stats.CoverCount >= 200 {
			debug.FreeOSMemory()
		}
	}()

	if err := initExportMetaV2Schema(ctx, outDB, coverMode, opts.IncludeReadingProgress); err != nil {
		return LibraryExportStats{}, err
	}
	if opts.IncludeReadingProgress {
		if err := writeExportProgressOwnerMeta(ctx, outDB, progressUserID, progressOwnerUsername); err != nil {
			return LibraryExportStats{}, err
		}
	}

	var tx *sql.Tx
	var entryStmt, bookStmt, progStmt *sql.Stmt
	inTxCount := 0

	beginBatch := func() error {
		var err error
		tx, err = outDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		//nolint:sqlclosecheck // closed by commitBatch/rollbackBatch + defer rollbackBatch
		entryStmt, err = tx.PrepareContext(ctx, `
INSERT INTO entries(
  id, orig_name, title, title_alt, title_sort, alt_titles_json,
  authors, summary, tags, genres_json, category, status,
  publisher, language, release_date, total_book_count, age_rating,
  reading_direction, links_json, sharing_labels_json,
  cover_url, cover_blob, rating, is_nsfw, updated_at, extra_json
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		//nolint:sqlclosecheck // closed by commitBatch/rollbackBatch + defer rollbackBatch
		bookStmt, err = tx.PrepareContext(ctx, `
INSERT INTO books(
  series_entry_id, book_key, file_name, number, number_sort,
  title, summary, release_date, authors_json, tags_json,
  isbn, links_json, page_count, cover_url, cover_blob
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		if opts.IncludeReadingProgress {
			//nolint:sqlclosecheck // closed by commitBatch/rollbackBatch + defer rollbackBatch
			progStmt, err = tx.PrepareContext(ctx, `
INSERT INTO book_progress(
  entry_id, book_key, book_name, book_number, page, completed, updated_at
) VALUES(?,?,?,?,?,?,?)`)
			if err != nil {
				return err
			}
		}
		inTxCount = 0
		return nil
	}

	commitBatch := func() error {
		if entryStmt != nil {
			_ = entryStmt.Close()
			entryStmt = nil
		}
		if bookStmt != nil {
			_ = bookStmt.Close()
			bookStmt = nil
		}
		if progStmt != nil {
			_ = progStmt.Close()
			progStmt = nil
		}
		if tx != nil {
			err := tx.Commit()
			tx = nil
			return err
		}
		return nil
	}

	rollbackBatch := func() {
		if entryStmt != nil {
			_ = entryStmt.Close()
			entryStmt = nil
		}
		if bookStmt != nil {
			_ = bookStmt.Close()
			bookStmt = nil
		}
		if progStmt != nil {
			_ = progStmt.Close()
			progStmt = nil
		}
		if tx != nil {
			_ = tx.Rollback()
			tx = nil
		}
	}

	defer rollbackBatch()
	if err := beginBatch(); err != nil {
		return LibraryExportStats{}, err
	}

	var seq int64
	for _, libID := range libIDs {
		var cursorName string
		var cursorRowID int64
		hasCursor := false
		for {
			if err := ctx.Err(); err != nil {
				rollbackBatch()
				return LibraryExportStats{}, err
			}
			seriesBatch, err := m.fetchExportSeriesBatch(ctx, libID, cursorName, cursorRowID, hasCursor, exportSeriesBatchSize)
			if err != nil {
				rollbackBatch()
				return LibraryExportStats{}, err
			}
			if len(seriesBatch) == 0 {
				break
			}
			for _, s := range seriesBatch {
				cursorName = s.Name
				cursorRowID = s.RowID
				hasCursor = true

				if err := ctx.Err(); err != nil {
					rollbackBatch()
					return LibraryExportStats{}, err
				}

				sm, hasSM, err := m.loadExportSeriesMeta(ctx, s.ID)
				if err != nil {
					rollbackBatch()
					return LibraryExportStats{}, err
				}
				books, err := m.loadExportSeriesBooks(ctx, s.ID)
				if err != nil {
					rollbackBatch()
					return LibraryExportStats{}, err
				}

				var progByBook map[string]database.BookReadProgressExportRow
				if opts.IncludeReadingProgress && len(books) > 0 {
					bookIDs := make([]string, len(books))
					for i, b := range books {
						bookIDs[i] = b.ID
					}
					progByBook, err = m.store.BookReadProgressesForUser(ctx, progressUserID, bookIDs)
					if err != nil {
						rollbackBatch()
						return LibraryExportStats{}, err
					}
				}

				var seriesCover []byte
				if coverMode != ExportCoverModeNone {
					seriesCover = m.readExportSeriesCover(ctx, s, sm, books)
				}

				// Inspect whether books have metadata, progress, or (when all_covers) disk covers.
				hasBookMeta := false
				for _, b := range books {
					if b.hasUsefulMeta() {
						hasBookMeta = true
						break
					}
				}
				hasSeriesMeta := hasSM && sm.hasUsefulMeta()
				hasProgress := opts.IncludeReadingProgress && len(progByBook) > 0
				hasSeriesCover := len(seriesCover) > 0

				var bookCovers [][]byte
				hasAnyBookCover := false
				if coverMode == ExportCoverModeAll && len(books) > 0 {
					bookCovers = make([][]byte, len(books))
					// Only pre-probe book covers now when needed for blank-series check;
					// otherwise read each book cover lazily right before its INSERT to keep
					// peak memory strictly O(1) cover blob at a time.
					if !hasSeriesMeta && !hasBookMeta && !hasSeriesCover && !hasProgress {
						for i, b := range books {
							if blob := m.readExportBookCover(ctx, b); len(blob) > 0 {
								bookCovers[i] = blob
								hasAnyBookCover = true
								break
							}
						}
					}
				}

				if !hasSeriesMeta && !hasBookMeta && !hasSeriesCover && !hasAnyBookCover && !hasProgress {
					stats.SkippedBlankCount++
					continue
				}

				seq++
				entryID := fmt.Sprintf("s_%06d", seq)
				origName := cleanExportBasename(s.Name)
				title := strings.TrimSpace(sm.Title)
				if title == "" {
					title = origName
				}

				// Ensure all 3 match keys are preserved cleanly:
				// 1) orig_name (also surfaced in title_alt when different from scraped title)
				// 2) scraped title + alternate titles (alt_titles_json)
				// 3) distinctive single-volume filenames (written into `books`)
				titleAlt := ""
				if origName != "" && !strings.EqualFold(origName, title) {
					titleAlt = origName
				} else if len(sm.AlternateTitles) > 0 {
					titleAlt = strings.TrimSpace(sm.AlternateTitles[0].Title)
				}

				altTitles := make([]KomgaAlternateTitle, 0, len(sm.AlternateTitles)+1)
				seenAlt := make(map[string]struct{}, len(sm.AlternateTitles)+1)
				addAlt := func(label, val string) {
					val = strings.TrimSpace(val)
					label = strings.TrimSpace(label)
					if val == "" || strings.EqualFold(val, title) {
						return
					}
					k := strings.ToLower(label) + "\x00" + strings.ToLower(val)
					if _, dup := seenAlt[k]; dup {
						return
					}
					seenAlt[k] = struct{}{}
					altTitles = append(altTitles, KomgaAlternateTitle{Label: label, Title: val})
				}
				if origName != "" && !strings.EqualFold(origName, title) {
					addAlt("orig", origName)
				}
				for _, at := range sm.AlternateTitles {
					addAlt(at.Label, at.Title)
				}
				altTitlesJSON := mustMarshalJSON(altTitles, "[]")

				authorsJSON := mustMarshalJSON(sm.Authors, "[]")
				tagsJSON := mustMarshalJSON(sm.Tags, "[]")
				genresJSON := mustMarshalJSON(sm.Genres, "[]")
				category := ""
				if len(sm.Genres) > 0 {
					category = strings.Join(sm.Genres, ", ")
				}
				linksJSON := mustMarshalJSON(sanitizeExportLinks(sm.Links), "[]")
				sharingJSON := mustMarshalJSON(sm.SharingLabels, "[]")

				var totalBookCountVal any
				if sm.TotalBookCount != nil && *sm.TotalBookCount > 0 {
					totalBookCountVal = *sm.TotalBookCount
				}
				var ageRatingVal any
				if sm.AgeRating != nil {
					ageRatingVal = *sm.AgeRating
				}
				var seriesCoverBlob any
				if len(seriesCover) > 0 {
					seriesCoverBlob = seriesCover
					stats.CoverCount++
				}
				rating := 0.0
				if sm.BgmScore != nil && *sm.BgmScore > 0 {
					rating = *sm.BgmScore
				}
				nsfwInt := 0
				if sm.IsNSFW {
					nsfwInt = 1
				}
				var updatedUnix int64
				if !sm.UpdatedAt.IsZero() {
					updatedUnix = sm.UpdatedAt.Unix()
				} else {
					updatedUnix = time.Now().UTC().Unix()
				}

				if _, err := entryStmt.ExecContext(
					ctx,
					entryID,
					origName,
					title,
					titleAlt,
					strings.TrimSpace(sm.TitleSort),
					altTitlesJSON,
					authorsJSON,
					strings.TrimSpace(sm.Summary),
					tagsJSON,
					genresJSON,
					category,
					strings.TrimSpace(sm.Status),
					strings.TrimSpace(sm.Publisher),
					strings.TrimSpace(sm.Language),
					strings.TrimSpace(sm.ReleaseDate),
					totalBookCountVal,
					ageRatingVal,
					strings.TrimSpace(sm.ReadingDirection),
					linksJSON,
					sharingJSON,
					"", // never leak upstream/local cover URLs
					seriesCoverBlob,
					rating,
					nsfwInt,
					updatedUnix,
					"{}",
				); err != nil {
					rollbackBatch()
					return LibraryExportStats{}, fmt.Errorf("insert exported entry: %w", err)
				}
				// Release series cover slice immediately after write.
				seriesCover = nil
				stats.SeriesCount++

				usedKeys := make(map[string]int, len(books))
				for i, b := range books {
					fileName := cleanExportBasename(b.Name)
					bookKey := fileName
					if bookKey == "" {
						bookKey = fmt.Sprintf("b_%04d", i+1)
					}
					if cnt := usedKeys[strings.ToLower(bookKey)]; cnt > 0 {
						bookKey = fmt.Sprintf("%s#%d", bookKey, cnt+1)
					}
					usedKeys[strings.ToLower(bookKey)]++

					var bCover []byte
					if coverMode == ExportCoverModeAll {
						if i < len(bookCovers) && len(bookCovers[i]) > 0 {
							bCover = bookCovers[i]
							bookCovers[i] = nil
						} else {
							bCover = m.readExportBookCover(ctx, b)
						}
					}
					var bookCoverBlob any
					if len(bCover) > 0 {
						bookCoverBlob = bCover
						stats.CoverCount++
					}
					var numSortVal any
					if b.MetaNumberSort != nil {
						numSortVal = *b.MetaNumberSort
					} else if b.NumberSort > 0 {
						numSortVal = b.NumberSort
					}
					bookNum := strings.TrimSpace(b.MetaNumber)
					if bookNum == "" && b.NumberSort > 0 {
						bookNum = strconv.FormatFloat(b.NumberSort, 'f', -1, 64)
					}
					if _, err := bookStmt.ExecContext(
						ctx,
						entryID,
						bookKey,
						fileName,
						bookNum,
						numSortVal,
						strings.TrimSpace(b.MetaTitle),
						strings.TrimSpace(b.MetaSummary),
						strings.TrimSpace(b.MetaReleaseDate),
						mustMarshalJSON(b.MetaAuthors, "[]"),
						mustMarshalJSON(b.MetaTags, "[]"),
						strings.TrimSpace(b.MetaISBN),
						mustMarshalJSON(sanitizeExportLinks(b.MetaLinks), "[]"),
						b.PageCount,
						"",
						bookCoverBlob,
					); err != nil {
						rollbackBatch()
						return LibraryExportStats{}, fmt.Errorf("insert exported book: %w", err)
					}
					bCover = nil
					stats.BookCount++

					if opts.IncludeReadingProgress && progStmt != nil {
						if prog, ok := progByBook[b.ID]; ok && (prog.Completed || prog.Page > 0) {
							compInt := 0
							if prog.Completed {
								compInt = 1
							}
							if _, err := progStmt.ExecContext(
								ctx,
								entryID,
								bookKey,
								fileName,
								bookNum,
								prog.Page,
								compInt,
								prog.UpdatedAt,
							); err != nil {
								rollbackBatch()
								return LibraryExportStats{}, fmt.Errorf("insert exported progress: %w", err)
							}
							stats.ProgressCount++
						}
					}
				}

				inTxCount++
				if inTxCount >= exportCommitEvery {
					if err := commitBatch(); err != nil {
						rollbackBatch()
						return LibraryExportStats{}, err
					}
					if err := beginBatch(); err != nil {
						rollbackBatch()
						return LibraryExportStats{}, err
					}
				}
			}
			if len(seriesBatch) < exportSeriesBatchSize {
				break
			}
		}
	}

	if err := commitBatch(); err != nil {
		rollbackBatch()
		return LibraryExportStats{}, err
	}

	if _, err := outDB.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS idx_books_series_entry_id ON books(series_entry_id);
PRAGMA journal_mode = DELETE;`); err != nil {
		return LibraryExportStats{}, fmt.Errorf("finalize exported sqlite: %w", err)
	}
	if opts.IncludeReadingProgress {
		if _, err := outDB.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_book_progress_entry ON book_progress(entry_id);`); err != nil {
			return LibraryExportStats{}, fmt.Errorf("create progress index: %w", err)
		}
	}

	shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = outDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
	shrinkCancel()
	closed = true
	if err := outDB.Close(); err != nil {
		return LibraryExportStats{}, err
	}
	if err := os.Chmod(destPath, 0o600); err != nil {
		return LibraryExportStats{}, err
	}

	fi, err := os.Stat(destPath)
	if err != nil {
		return LibraryExportStats{}, err
	}
	sum, err := sha256File(destPath)
	if err != nil {
		return LibraryExportStats{}, err
	}
	stats.FileSize = fi.Size()
	stats.SHA256 = sum
	cleanupOnErr = false
	return stats, nil
}

// ConvertLibraryToSource exports eligible physical libraries into a mangaalpha_meta_v2
// SQLite database, builds its sidecar index, registers it atomically as an enabled local
// offline_sqlite metadata source, and (when PinToTop is true) pins it to priority #1.
func (m *Manager) ConvertLibraryToSource(
	ctx context.Context,
	opts ConvertLibrarySourceOptions,
) (ConvertLibrarySourceResult, error) {
	if m == nil || m.store == nil {
		return ConvertLibrarySourceResult{}, ErrUnavailable
	}
	coverMode, err := NormalizeExportCoverMode(opts.CoverMode)
	if err != nil {
		return ConvertLibrarySourceResult{}, err
	}
	opts.CoverMode = coverMode

	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return ConvertLibrarySourceResult{}, ErrUnavailable
	}

	release, ok := m.tryAcquireLibraryExport()
	if !ok {
		return ConvertLibrarySourceResult{}, ErrLibraryExportInProgress
	}
	defer release()

	staging, err := os.MkdirTemp(m.root, ".export-src-")
	if err != nil {
		return ConvertLibrarySourceResult{}, err
	}
	defer os.RemoveAll(staging)

	upstream := filepath.Join(staging, "upstream.sqlite")
	stats, err := m.exportLibraryToSQLiteLocked(ctx, upstream, coverMode, opts.LibraryExportOptions)
	if err != nil {
		return ConvertLibrarySourceResult{}, err
	}

	indexPath := filepath.Join(staging, "index.db")
	if err := BuildSidecarIndex(ctx, upstream, indexPath, SchemaMangaAlphaMetaV2, nil); err != nil {
		return ConvertLibrarySourceResult{}, err
	}

	sourceID := "msrc_" + id.NewTSID()
	sourceName := strings.TrimSpace(opts.SourceName)
	if sourceName == "" {
		sourceName = "书库刮削离线源 " + time.Now().Format("2006-01-02 15:04")
	}

	now := timestamp()
	src := database.MetadataSource{
		ID:               sourceID,
		Kind:             KindOfflineSQLite,
		SchemaType:       SchemaMangaAlphaMetaV2,
		Name:             sourceName,
		Description:      "由现有书库刮削成果导出的本地离线元数据源",
		SidecarPath:      m.indexPath(sourceID),
		TagDisplayMode:   "zh",
		AutoUpdate:       "manual",
		ImportCovers:     coverMode != ExportCoverModeNone,
		ImportCoversAuto: false,
		Enabled:          true,
		Ready:            true,
		EntryCount:       stats.SeriesCount,
		FileSize:         stats.FileSize,
		LocalSHA256:      stats.SHA256,
		LastCheckedAt:    now,
		LastUpdatedAt:    now,
	}

	files := map[string]string{
		m.sqlitePath(sourceID): upstream,
		src.SidecarPath:        indexPath,
	}

	var saved database.MetadataSource
	if err := m.publishSource(ctx, src, database.MetadataSource{}, staging, files, func() error {
		var upsertErr error
		saved, upsertErr = m.store.UpsertMetadataSource(ctx, src)
		return upsertErr
	}); err != nil {
		return ConvertLibrarySourceResult{}, err
	}

	pinned := false
	if opts.PinToTop {
		if err := m.store.PinMetadataSourceToTop(ctx, saved.ID, opts.TargetLibraryIDs); err != nil {
			return ConvertLibrarySourceResult{}, err
		}
		pinned = true
	}

	return ConvertLibrarySourceResult{
		SourceID:      saved.ID,
		SourceName:    saved.Name,
		SeriesCount:   stats.SeriesCount,
		BookCount:     stats.BookCount,
		CoverCount:    stats.CoverCount,
		ProgressCount: stats.ProgressCount,
		PinnedToTop:   pinned,
		Source:        m.SourceView(ctx, saved),
	}, nil
}

func initExportMetaV2Schema(ctx context.Context, db *sql.DB, coverMode string, includeProgress bool) error {
	schemaSQL := `
PRAGMA journal_mode = MEMORY;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
CREATE TABLE meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE entries (
  id TEXT PRIMARY KEY,
  orig_name TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  title_alt TEXT NOT NULL DEFAULT '',
  title_sort TEXT NOT NULL DEFAULT '',
  alt_titles_json TEXT NOT NULL DEFAULT '[]',
  authors TEXT NOT NULL DEFAULT '[]',
  summary TEXT NOT NULL DEFAULT '',
  tags TEXT NOT NULL DEFAULT '[]',
  genres_json TEXT NOT NULL DEFAULT '[]',
  category TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  publisher TEXT NOT NULL DEFAULT '',
  language TEXT NOT NULL DEFAULT '',
  release_date TEXT NOT NULL DEFAULT '',
  total_book_count INTEGER,
  age_rating INTEGER,
  reading_direction TEXT NOT NULL DEFAULT '',
  links_json TEXT NOT NULL DEFAULT '[]',
  sharing_labels_json TEXT NOT NULL DEFAULT '[]',
  cover_url TEXT NOT NULL DEFAULT '',
  cover_blob BLOB,
  rating REAL NOT NULL DEFAULT 0,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  extra_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE books (
  series_entry_id TEXT NOT NULL,
  book_key TEXT NOT NULL,
  file_name TEXT NOT NULL DEFAULT '',
  number TEXT NOT NULL DEFAULT '',
  number_sort REAL,
  title TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  release_date TEXT NOT NULL DEFAULT '',
  authors_json TEXT NOT NULL DEFAULT '[]',
  tags_json TEXT NOT NULL DEFAULT '[]',
  isbn TEXT NOT NULL DEFAULT '',
  links_json TEXT NOT NULL DEFAULT '[]',
  page_count INTEGER NOT NULL DEFAULT 0,
  cover_url TEXT NOT NULL DEFAULT '',
  cover_blob BLOB,
  PRIMARY KEY(series_entry_id, book_key)
);`
	if includeProgress {
		schemaSQL += `
CREATE TABLE book_progress (
  entry_id TEXT NOT NULL,
  book_key TEXT NOT NULL DEFAULT '',
  book_name TEXT NOT NULL,
  book_number TEXT NOT NULL DEFAULT '',
  page INTEGER NOT NULL DEFAULT 0,
  completed INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);`
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("init export schema: %w", err)
	}
	progFlag := "0"
	if includeProgress {
		progFlag = "1"
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES
  ('schema', ?),
  ('exporter', 'mangaalpha'),
  ('created_at', ?),
  ('cover_mode', ?),
  ('include_reading_progress', ?)`,
		SchemaMangaAlphaMetaV2, timestamp(), coverMode, progFlag); err != nil {
		return fmt.Errorf("write export meta: %w", err)
	}
	return nil
}

func writeExportProgressOwnerMeta(ctx context.Context, db *sql.DB, ownerUserID, ownerUsername string) error {
	// Record exporter identity so offline book_progress backfill strictly verifies account
	// ownership and never cross-writes user A's reading progress onto user B.
	if _, err := db.ExecContext(ctx, `
INSERT OR REPLACE INTO meta(key, value) VALUES
  ('progress_owner_user_id', ?),
  ('progress_owner_username', ?)`,
		strings.TrimSpace(ownerUserID), strings.TrimSpace(ownerUsername)); err != nil {
		return fmt.Errorf("write export progress owner meta: %w", err)
	}
	return nil
}

// resolveExportPhysicalLibraries strictly selects enabled physical archive libraries
// (IsPhysicalArchiveProvider: 115, local, webdav, gdrive; excluding union, remote mount,
// hidden libraries enabled=0, and members enrolled under a hidden union library)
// so hidden or virtual mounted content can never leak into exported/pinned offline sources.
func (m *Manager) resolveExportPhysicalLibraries(ctx context.Context, requested []string) ([]string, error) {
	if len(requested) == 0 {
		rows, err := m.store.DB().QueryContext(ctx, `
SELECT l.id, COALESCE(l.provider_type, '')
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id = l.id
LEFT JOIN libraries up ON up.id = ul.union_library_id
WHERE l.enabled = 1
  AND COALESCE(l.provider_type, '') IN ('', ?, ?, ?, ?)
  AND (up.id IS NULL OR up.enabled = 1)
ORDER BY l.id ASC`, database.Provider115, database.ProviderLocal, database.ProviderWebDAV, database.ProviderGDrive)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var libID, providerType string
			if err := rows.Scan(&libID, &providerType); err != nil {
				return nil, err
			}
			if !database.IsPhysicalArchiveProvider((database.Library{ProviderType: providerType}).EffectiveProvider()) {
				continue
			}
			out = append(out, libID)
		}
		return out, rows.Err()
	}

	seen := make(map[string]struct{}, len(requested))
	out := make([]string, 0, len(requested))
	for _, raw := range requested {
		libID := strings.TrimSpace(raw)
		if libID == "" {
			continue
		}
		if _, dup := seen[libID]; dup {
			continue
		}
		seen[libID] = struct{}{}
		var providerType string
		var enabled, parentEnabled int
		err := m.store.DB().QueryRowContext(ctx, `
SELECT COALESCE(l.provider_type, ''), l.enabled, COALESCE(up.enabled, 1)
FROM libraries l
LEFT JOIN union_layers ul ON ul.member_library_id = l.id
LEFT JOIN libraries up ON up.id = ul.union_library_id
WHERE l.id=?`, libID).Scan(&providerType, &enabled, &parentEnabled)
		if err != nil {
			return nil, err
		}
		effProvider := (database.Library{ProviderType: providerType}).EffectiveProvider()
		if !database.IsPhysicalArchiveProvider(effProvider) {
			// Strictly exclude virtual union and remote mount libraries to prevent duplicate/recursive export.
			continue
		}
		if enabled == 0 || parentEnabled == 0 {
			return nil, fmt.Errorf("%w: hidden library cannot be exported", ErrInvalidConfig)
		}
		out = append(out, libID)
	}
	return out, nil
}

type exportSeriesRow struct {
	ID         string
	RowID      int64
	Name       string
	OneShot    bool
	BooksCount int
}

func (m *Manager) fetchExportSeriesBatch(ctx context.Context, libraryID, cursorName string, cursorRowID int64, hasCursor bool, limit int) ([]exportSeriesRow, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if hasCursor {
		rows, err = m.store.DB().QueryContext(ctx, `
SELECT s.id, s.rowid, s.name, s.one_shot, s.books_count
FROM series s
WHERE s.library_id = ? AND (s.name, s.rowid) > (?, ?)
ORDER BY s.name ASC, s.rowid ASC
LIMIT ?`, libraryID, cursorName, cursorRowID, limit)
	} else {
		rows, err = m.store.DB().QueryContext(ctx, `
SELECT s.id, s.rowid, s.name, s.one_shot, s.books_count
FROM series s
WHERE s.library_id = ?
ORDER BY s.name ASC, s.rowid ASC
LIMIT ?`, libraryID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]exportSeriesRow, 0, min(limit, 64))
	for rows.Next() {
		var r exportSeriesRow
		var oneShotInt int
		if err := rows.Scan(&r.ID, &r.RowID, &r.Name, &oneShotInt, &r.BooksCount); err != nil {
			return nil, err
		}
		r.OneShot = oneShotInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

type exportSeriesMeta struct {
	BgmSubjectID     int64
	ScrapeStatus     string
	MatchOrigin      string
	ExtSourceID      string
	ExtEntryID       string
	ExtCoverURL      string
	BgmScore         *float64
	Status           string
	StatusLock       bool
	Title            string
	TitleLock        bool
	TitleSort        string
	Summary          string
	ReadingDirection string
	Publisher        string
	AgeRating        *int
	Language         string
	TotalBookCount   *int
	ReleaseDate      string
	Genres           []string
	Tags             []string
	Authors          []database.Author
	AlternateTitles  []database.AlternateTitle
	Links            []database.Link
	SharingLabels    []string
	IsNSFW           bool
	UpdatedAt        time.Time
}

func (sm exportSeriesMeta) hasUsefulMeta() bool {
	if sm.BgmSubjectID > 0 || sm.ExtEntryID != "" || sm.MatchOrigin != "" || sm.ScrapeStatus == database.ScrapeStatusMatched {
		return true
	}
	if strings.TrimSpace(sm.Title) != "" || sm.TitleLock ||
		strings.TrimSpace(sm.TitleSort) != "" ||
		strings.TrimSpace(sm.Summary) != "" ||
		strings.TrimSpace(sm.Publisher) != "" ||
		strings.TrimSpace(sm.Language) != "" ||
		strings.TrimSpace(sm.ReleaseDate) != "" ||
		strings.TrimSpace(sm.ReadingDirection) != "" ||
		sm.AgeRating != nil ||
		(sm.TotalBookCount != nil && *sm.TotalBookCount > 0) ||
		sm.IsNSFW ||
		sm.StatusLock ||
		(strings.TrimSpace(sm.Status) != "" && !strings.EqualFold(strings.TrimSpace(sm.Status), "ONGOING")) {
		return true
	}
	return len(sm.Authors) > 0 || len(sm.Tags) > 0 || len(sm.Genres) > 0 ||
		len(sm.AlternateTitles) > 0 || len(sm.Links) > 0 || len(sm.SharingLabels) > 0
}

func (m *Manager) loadExportSeriesMeta(ctx context.Context, seriesID string) (exportSeriesMeta, bool, error) {
	var (
		sm                                                          exportSeriesMeta
		bgmID, ageRating, totalBooks                                sql.NullInt64
		bgmScore                                                    sql.NullFloat64
		statusLock, titleLock, isNSFW                               int
		genresJSON, tagsJSON, authorsJSON, altJSON, linksJSON, shJS string
		updatedAtRaw                                                string
	)
	err := m.store.DB().QueryRowContext(ctx, `
SELECT bgm_subject_id, COALESCE(scrape_status,''), COALESCE(match_origin,''),
       COALESCE(ext_source_id,''), COALESCE(ext_entry_id,''), COALESCE(ext_cover_url,''),
       bgm_score, COALESCE(status,''), COALESCE(status_lock,0),
       COALESCE(title,''), COALESCE(title_lock,0), COALESCE(title_sort,''),
       COALESCE(summary,''), COALESCE(reading_direction,''), COALESCE(publisher,''),
       age_rating, COALESCE(language,''), total_book_count, COALESCE(release_date,''),
       COALESCE(genres_json,'[]'), COALESCE(tags_json,'[]'), COALESCE(authors_json,'[]'),
       COALESCE(alternate_titles_json,'[]'), COALESCE(links_json,'[]'), COALESCE(sharing_labels_json,'[]'),
       COALESCE(is_nsfw,0), COALESCE(updated_at,'')
FROM series_metadata
WHERE series_id = ?`, seriesID).Scan(
		&bgmID, &sm.ScrapeStatus, &sm.MatchOrigin,
		&sm.ExtSourceID, &sm.ExtEntryID, &sm.ExtCoverURL,
		&bgmScore, &sm.Status, &statusLock,
		&sm.Title, &titleLock, &sm.TitleSort,
		&sm.Summary, &sm.ReadingDirection, &sm.Publisher,
		&ageRating, &sm.Language, &totalBooks, &sm.ReleaseDate,
		&genresJSON, &tagsJSON, &authorsJSON,
		&altJSON, &linksJSON, &shJS,
		&isNSFW, &updatedAtRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return exportSeriesMeta{}, false, nil
	}
	if err != nil {
		return exportSeriesMeta{}, false, err
	}
	if bgmID.Valid && bgmID.Int64 > 0 {
		sm.BgmSubjectID = bgmID.Int64
	}
	if bgmScore.Valid {
		v := bgmScore.Float64
		sm.BgmScore = &v
	}
	if ageRating.Valid {
		v := int(ageRating.Int64)
		sm.AgeRating = &v
	}
	if totalBooks.Valid && totalBooks.Int64 > 0 {
		v := int(totalBooks.Int64)
		sm.TotalBookCount = &v
	}
	sm.StatusLock = statusLock != 0
	sm.TitleLock = titleLock != 0
	sm.IsNSFW = isNSFW != 0
	_ = json.Unmarshal([]byte(genresJSON), &sm.Genres)
	_ = json.Unmarshal([]byte(tagsJSON), &sm.Tags)
	_ = json.Unmarshal([]byte(authorsJSON), &sm.Authors)
	_ = json.Unmarshal([]byte(altJSON), &sm.AlternateTitles)
	_ = json.Unmarshal([]byte(linksJSON), &sm.Links)
	_ = json.Unmarshal([]byte(shJS), &sm.SharingLabels)
	if t, tErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(updatedAtRaw)); tErr == nil {
		sm.UpdatedAt = t
	}
	return sm, true, nil
}

type exportBookRow struct {
	ID              string
	Name            string
	NumberSort      float64
	PageCount       int
	MetaTitle       string
	MetaSummary     string
	MetaNumber      string
	MetaNumberSort  *float64
	MetaReleaseDate string
	MetaISBN        string
	MetaAuthors     []database.Author
	MetaTags        []string
	MetaLinks       []database.Link
	BgmSubjectID    int64
	ExtSourceID     string
	ExtEntryID      string
	ExtCoverURL     string
	CustomCoverPath string
}

func (b exportBookRow) hasUsefulMeta() bool {
	return b.BgmSubjectID > 0 || b.ExtEntryID != "" ||
		strings.TrimSpace(b.MetaTitle) != "" ||
		strings.TrimSpace(b.MetaSummary) != "" ||
		strings.TrimSpace(b.MetaNumber) != "" ||
		strings.TrimSpace(b.MetaReleaseDate) != "" ||
		strings.TrimSpace(b.MetaISBN) != "" ||
		len(b.MetaAuthors) > 0 || len(b.MetaTags) > 0 || len(b.MetaLinks) > 0
}

func (m *Manager) loadExportSeriesBooks(ctx context.Context, seriesID string) ([]exportBookRow, error) {
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT b.id, b.name, COALESCE(b.effective_number_sort, 0), COALESCE(z.page_count, 0),
       COALESCE(bm.title, ''), COALESCE(bm.summary, ''), COALESCE(bm.number, ''),
       bm.number_sort, COALESCE(bm.release_date, ''), COALESCE(bm.isbn, ''),
       COALESCE(bm.authors_json, '[]'), COALESCE(bm.tags_json, '[]'), COALESCE(bm.links_json, '[]'),
       COALESCE(bm.bgm_subject_id, 0), COALESCE(bm.ext_source_id, ''), COALESCE(bm.ext_entry_id, ''),
       COALESCE(bm.ext_cover_url, ''), COALESCE(bm.custom_cover_path, '')
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id = b.id
LEFT JOIN book_metadata bm ON bm.book_id = b.id
WHERE b.series_id = ?
ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []exportBookRow
	for rows.Next() {
		var (
			r                          exportBookRow
			metaNumSort                sql.NullFloat64
			authorsJS, tagsJS, linksJS string
		)
		if err := rows.Scan(
			&r.ID, &r.Name, &r.NumberSort, &r.PageCount,
			&r.MetaTitle, &r.MetaSummary, &r.MetaNumber,
			&metaNumSort, &r.MetaReleaseDate, &r.MetaISBN,
			&authorsJS, &tagsJS, &linksJS,
			&r.BgmSubjectID, &r.ExtSourceID, &r.ExtEntryID,
			&r.ExtCoverURL, &r.CustomCoverPath,
		); err != nil {
			return nil, err
		}
		if metaNumSort.Valid {
			v := metaNumSort.Float64
			r.MetaNumberSort = &v
		}
		_ = json.Unmarshal([]byte(authorsJS), &r.MetaAuthors)
		_ = json.Unmarshal([]byte(tagsJS), &r.MetaTags)
		_ = json.Unmarshal([]byte(linksJS), &r.MetaLinks)
		out = append(out, r)
	}
	return out, rows.Err()
}

type exportCoverCandidate struct {
	SourceID  string
	EntryID   string
	CoverKind string
	CoverRef  string
}

// readExportSeriesCover strictly reads pre-cached covers on disk in 3-tier priority:
//  1. Custom / imported covers
//  2. Scraped / Bangumi / extmeta disk-cached covers (zero network fetches)
//  3. Local thumbnail cache directory already-extracted covers (zero archive unpacking)
func (m *Manager) readExportSeriesCover(ctx context.Context, s exportSeriesRow, sm exportSeriesMeta, books []exportBookRow) []byte {
	candidates := m.loadSeriesCoverCandidates(ctx, s.ID)

	// Tier 1: Custom / imported covers.
	for _, c := range candidates {
		if c.CoverKind == database.CoverKindImportedFile {
			if raw := m.readImportedCoverBytes(c.CoverRef); len(raw) > 0 {
				return raw
			}
		}
	}
	if (s.OneShot || len(books) == 1) && len(books) > 0 && strings.TrimSpace(books[0].CustomCoverPath) != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.BookCoversDir, filepath.Base(books[0].CustomCoverPath))); len(raw) > 0 {
			return raw
		}
	}

	// Tier 2: Scraped / Bangumi / extmeta disk-cached covers (strictly disk read, zero HTTP).
	for _, c := range candidates {
		switch c.CoverKind {
		case database.CoverKindBangumi:
			if id, err := strconv.ParseInt(strings.TrimSpace(c.EntryID), 10, 64); err == nil && id > 0 {
				if raw := m.readBangumiDiskCover(id); len(raw) > 0 {
					return raw
				}
			}
		case database.CoverKindHTTPURL:
			if data, ok := m.covers.ReadCachedFromDisk(c.SourceID, c.EntryID, c.CoverRef); ok && len(data.Bytes) > 0 && int64(len(data.Bytes)) <= maxSQLiteBlobCoverBytes {
				return data.Bytes
			}
		}
	}
	if sm.BgmSubjectID > 0 {
		if raw := m.readBangumiDiskCover(sm.BgmSubjectID); len(raw) > 0 {
			return raw
		}
	}
	if sm.ExtCoverURL != "" && sm.ExtSourceID != "" && sm.ExtEntryID != "" {
		if data, ok := m.covers.ReadCachedFromDisk(sm.ExtSourceID, sm.ExtEntryID, sm.ExtCoverURL); ok && len(data.Bytes) > 0 && int64(len(data.Bytes)) <= maxSQLiteBlobCoverBytes {
			return data.Bytes
		}
	}

	// Tier 3: Local thumbnail cache directory already-extracted covers.
	var thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(path,'') FROM series_thumbnails WHERE series_id=?`, s.ID).Scan(&thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.SeriesThumbsDir, filepath.Base(thumbPath))); len(raw) > 0 {
			return raw
		}
	}
	if len(books) > 0 {
		var bookThumbPath string
		if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(path,'') FROM book_thumbnails WHERE book_id=?`, books[0].ID).Scan(&bookThumbPath); err == nil && strings.TrimSpace(bookThumbPath) != "" {
			if raw := readValidatedLocalCover(filepath.Join(m.opts.BookThumbsDir, filepath.Base(bookThumbPath))); len(raw) > 0 {
				return raw
			}
		}
	}
	return nil
}

// readExportBookCover strictly reads pre-cached single-volume covers on disk in 3-tier priority.
func (m *Manager) readExportBookCover(ctx context.Context, b exportBookRow) []byte {
	// Tier 1: Custom / imported covers.
	if strings.TrimSpace(b.CustomCoverPath) != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.BookCoversDir, filepath.Base(b.CustomCoverPath))); len(raw) > 0 {
			return raw
		}
	}
	candidates := m.loadBookCoverCandidates(ctx, b.ID)
	for _, c := range candidates {
		if c.CoverKind == database.CoverKindImportedFile {
			if raw := m.readImportedCoverBytes(c.CoverRef); len(raw) > 0 {
				return raw
			}
		}
	}

	// Tier 2: Scraped / Bangumi / extmeta disk-cached covers (strictly disk read, zero HTTP).
	for _, c := range candidates {
		switch c.CoverKind {
		case database.CoverKindBangumi:
			if id, err := strconv.ParseInt(strings.TrimSpace(c.EntryID), 10, 64); err == nil && id > 0 {
				if raw := m.readBangumiDiskCover(id); len(raw) > 0 {
					return raw
				}
			}
		case database.CoverKindHTTPURL:
			if data, ok := m.covers.ReadCachedFromDisk(c.SourceID, c.EntryID, c.CoverRef); ok && len(data.Bytes) > 0 && int64(len(data.Bytes)) <= maxSQLiteBlobCoverBytes {
				return data.Bytes
			}
		}
	}
	if b.BgmSubjectID > 0 {
		if raw := m.readBangumiDiskCover(b.BgmSubjectID); len(raw) > 0 {
			return raw
		}
	}
	if b.ExtCoverURL != "" {
		srcID := firstNonEmpty(b.ExtSourceID, "book-custom")
		entryID := firstNonEmpty(b.ExtEntryID, b.ID)
		if data, ok := m.covers.ReadCachedFromDisk(srcID, entryID, b.ExtCoverURL); ok && len(data.Bytes) > 0 && int64(len(data.Bytes)) <= maxSQLiteBlobCoverBytes {
			return data.Bytes
		}
	}

	// Tier 3: Local thumbnail cache directory already-extracted covers.
	var thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(path,'') FROM book_thumbnails WHERE book_id=?`, b.ID).Scan(&thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.BookThumbsDir, filepath.Base(thumbPath))); len(raw) > 0 {
			return raw
		}
	}
	return nil
}

func (m *Manager) loadSeriesCoverCandidates(ctx context.Context, seriesID string) []exportCoverCandidate {
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT source_id, entry_id, cover_kind, cover_ref
FROM series_cover_candidates
WHERE series_id = ?
ORDER BY (source_id = 'manual') DESC, rank_order ASC, source_id ASC`, seriesID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []exportCoverCandidate
	for rows.Next() {
		var c exportCoverCandidate
		if err := rows.Scan(&c.SourceID, &c.EntryID, &c.CoverKind, &c.CoverRef); err == nil {
			out = append(out, c)
		}
	}
	_ = rows.Err()
	return out
}

func (m *Manager) loadBookCoverCandidates(ctx context.Context, bookID string) []exportCoverCandidate {
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT source_id, entry_id, cover_kind, cover_ref
FROM book_cover_candidates
WHERE book_id = ?
ORDER BY (source_id = 'manual') DESC, rank_order ASC, source_id ASC`, bookID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []exportCoverCandidate
	for rows.Next() {
		var c exportCoverCandidate
		if err := rows.Scan(&c.SourceID, &c.EntryID, &c.CoverKind, &c.CoverRef); err == nil {
			out = append(out, c)
		}
	}
	_ = rows.Err()
	return out
}

func (m *Manager) readImportedCoverBytes(ref string) []byte {
	if strings.TrimSpace(ref) == "" || m.importedCovers == "" {
		return nil
	}
	raw, _, err := importedcover.Read(m.importedCovers, ref)
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if _, _, ok := DetectImageFormat(raw); !ok {
		return nil
	}
	return raw
}

func (m *Manager) readBangumiDiskCover(subjectID int64) []byte {
	if subjectID <= 0 {
		return nil
	}
	baseName := fmt.Sprintf("bgm_%d", subjectID)
	dirs := []string{m.opts.BangumiCoversDir, m.opts.LegacyBgmCoversDir}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		for _, ext := range []string{".jpg", ".webp", ".png"} {
			if raw := readValidatedLocalCover(filepath.Join(dir, baseName+ext)); len(raw) > 0 {
				return raw
			}
		}
	}
	return nil
}

func readValidatedLocalCover(filePath string) []byte {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil
	}
	fi, err := os.Stat(filePath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxSQLiteBlobCoverBytes {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if _, _, ok := DetectImageFormat(raw); !ok {
		return nil
	}
	return raw
}

func cleanExportBasename(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimRight(s, "/")
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSpace(s)
}

func sanitizeExportLinks(links []database.Link) []OpenLink {
	if len(links) == 0 {
		return nil
	}
	out := make([]OpenLink, 0, len(links))
	seen := make(map[string]struct{}, len(links))
	for _, l := range links {
		rawURL := strings.TrimSpace(l.URL)
		if rawURL == "" {
			continue
		}
		u, err := url.Parse(rawURL)
		if err != nil || u.User != nil {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
			continue
		}
		if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
			continue
		}
		if _, dup := seen[rawURL]; dup {
			continue
		}
		seen[rawURL] = struct{}{}
		out = append(out, OpenLink{Label: strings.TrimSpace(l.Label), URL: rawURL})
	}
	return out
}

func mustMarshalJSON(v any, emptyFallback string) string {
	if v == nil {
		return emptyFallback
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return emptyFallback
	}
	return string(raw)
}

func sha256File(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
