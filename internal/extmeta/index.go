package extmeta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
	_ "modernc.org/sqlite"
)

const sidecarBatchSize = 5000
const komgaIndexVersion = "3"
const openMetaIndexVersion = "2"
const openMetaFileKey = 2
const sidecarCJKIndexVersion = "2"

var thumbSHA1Re = regexp.MustCompile(`(?:^|[/=_-])([0-9a-fA-F]{40})(?:$|[._/?&=-])`)

// SearchMatch represents a fast lookup or title search hit from the sidecar index.
type SearchMatch struct {
	SourceID  string  `json:"sourceId,omitempty"`
	EntryID   string  `json:"entryId"`
	Title     string  `json:"title"`
	Category  string  `json:"category,omitempty"`
	ThumbSHA1 string  `json:"thumbSha1,omitempty"`
	CoverURL  string  `json:"coverUrl,omitempty"`
	IsNSFW    bool    `json:"isNsfw"`
	Score     float64 `json:"score"`
	MatchType string  `json:"matchType"`

	tier              int
	issueConflict     bool
	exactKey          bool
	fileKeyMatchCount int
	normTitle         string
	normAlt           string
	gallery           *galleryMatch
	openMeta          *openMetaMatch
}

// ExtractThumbSHA1 extracts a 40-character lowercase SHA-1 hex digest from a cover URL
// (e.g. "/4c/6a/<40hex>-..."). Returns "" if none is present.
func ExtractThumbSHA1(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if isHex40(s) {
		return strings.ToLower(s)
	}
	m := thumbSHA1Re.FindStringSubmatch(s)
	if len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func isHex40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
			return false
		}
	}
	return true
}

// BuildSidecarIndex opens upstreamDBPath strictly read-only,
// detects or validates schema, and builds a companion FTS5 + SHA-1 sidecar SQLite database
// at sidecarPath via staged atomic replacement.
func BuildSidecarIndex(
	ctx context.Context,
	upstreamDBPath, sidecarPath, schema string,
	onProgress func(indexed int64),
) error {
	if strings.TrimSpace(sidecarPath) == "" {
		return errors.New("sidecarPath must not be empty")
	}

	upDB, err := openKomgaReadOnlySQLite(upstreamDBPath)
	if err != nil {
		return fmt.Errorf("open upstream sqlite: %w", err)
	}
	defer upDB.Close()

	resolvedSchema, err := DetectSchema(ctx, upDB, schema)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(sidecarPath), 0o700); err != nil {
		return err
	}
	stagingPath := sidecarPath + ".staging"
	_ = os.Remove(stagingPath)
	defer os.Remove(stagingPath)

	const (
		sidecarHeavyBuildMinBytes = 4 << 20 // 4 MiB
		sidecarHeavyBuildMinRows  = 1000
	)
	useHeavyCache := false
	if fi, statErr := os.Stat(upstreamDBPath); statErr == nil && fi.Size() >= sidecarHeavyBuildMinBytes {
		useHeavyCache = true
	}

	sideDB, err := openExtmetaSQLite(database.SQLiteFileURI(stagingPath, ""))
	if err != nil {
		return fmt.Errorf("create sidecar sqlite: %w", err)
	}
	sideDB.SetMaxOpenConns(1)
	sideDB.SetMaxIdleConns(1)
	sideClosed := false
	var indexedCount int64
	// Sidecar staging build uses an isolated ephemeral single connection; when source
	// DB >=4 MiB, elevate cache_size via concurrency-shared heavy budget, and release
	// SQLite C-heap pages via FreeOSMemory when >=4 MiB or >=1000 indexed rows. INVARIANT(§2.5)
	defer func() {
		if !sideClosed {
			shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = sideDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
			shrinkCancel()
			_ = sideDB.Close()
		}
		if useHeavyCache || indexedCount >= sidecarHeavyBuildMinRows {
			debug.FreeOSMemory()
		}
	}()

	if useHeavyCache {
		cacheKB, releaseBudget := database.AcquireHeavySQLiteCacheBudget()
		defer releaseBudget()
		if _, err := sideDB.ExecContext(ctx, fmt.Sprintf("PRAGMA cache_size = %d", cacheKB)); err != nil {
			return fmt.Errorf("configure sidecar cache_size: %w", err)
		}
	}
	if _, err := sideDB.ExecContext(ctx, `
PRAGMA journal_mode = MEMORY;
PRAGMA synchronous = OFF;
PRAGMA temp_store = MEMORY;
CREATE TABLE ext_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE ext_entries (
  entry_id TEXT PRIMARY KEY,
  norm_title TEXT NOT NULL,
  norm_alt TEXT NOT NULL,
  raw_title TEXT NOT NULL,
  thumb_sha1 TEXT NOT NULL,
  category TEXT NOT NULL,
  is_nsfw INTEGER NOT NULL
);
CREATE TABLE ext_entry_keys (
  entry_id TEXT NOT NULL,
  norm_key TEXT NOT NULL,
  match_kind INTEGER NOT NULL DEFAULT 0
);
CREATE VIRTUAL TABLE ext_fts USING fts5(
  entry_id UNINDEXED,
  text,
  tokenize='unicode61'
);
`); err != nil {
		return fmt.Errorf("init sidecar schema: %w", err)
	}

	switch resolvedSchema {
	case SchemaMangaAlphaMetaV1, SchemaMangaAlphaMetaV2:
		indexedCount, err = buildSidecarFromMangaAlphaMetaV1(ctx, upDB, sideDB, onProgress)
	case SchemaGalleryV1:
		indexedCount, err = buildSidecarFromGalleryV1(ctx, upDB, sideDB, onProgress)
	case SchemaKomgaSQLiteV1:
		indexedCount, err = buildSidecarFromKomgaSQLiteV1(ctx, upDB, sideDB, onProgress)
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedSchema, resolvedSchema)
	}
	if err != nil {
		return err
	}

	if _, err := sideDB.ExecContext(ctx, `
INSERT INTO ext_meta(key, value) VALUES('schema', ?), ('entry_count', ?), ('cjk_index_version', ?);
CREATE INDEX idx_ext_entries_norm_title ON ext_entries(norm_title);
CREATE INDEX idx_ext_entries_norm_alt ON ext_entries(norm_alt);
CREATE INDEX idx_ext_entries_thumb_sha1 ON ext_entries(thumb_sha1) WHERE thumb_sha1 <> '';
CREATE INDEX idx_ext_entry_keys_norm ON ext_entry_keys(norm_key);
INSERT INTO ext_fts(ext_fts) VALUES('optimize');
PRAGMA journal_mode = DELETE;
`, resolvedSchema, strconv.FormatInt(indexedCount, 10), sidecarCJKIndexVersion); err != nil {
		return fmt.Errorf("finalize sidecar indexes: %w", err)
	}

	shrinkCtx, shrinkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = sideDB.ExecContext(shrinkCtx, `PRAGMA shrink_memory`)
	shrinkCancel()
	sideClosed = true
	if err := sideDB.Close(); err != nil {
		return err
	}
	if err := os.Chmod(stagingPath, 0o600); err != nil {
		return err
	}
	if err := os.Rename(stagingPath, sidecarPath); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(indexedCount)
	}
	return nil
}

type sidecarRow struct {
	entryID   string
	title     string
	titleAlt  string
	coverURL  string
	category  string
	isNSFW    int
	extraKeys []string
	ftsExtra  []string
	komga     *komgaIndexHints
}

func parseFlexibleAuthorNames(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var objs []OpenAuthor
		if json.Unmarshal([]byte(raw), &objs) == nil && len(objs) > 0 {
			names := make([]string, 0, len(objs))
			for _, obj := range objs {
				if name := strings.TrimSpace(obj.Name); name != "" {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				return dedupeStrings(names)
			}
		}
	}
	return parseStringListField(raw)
}

func buildSidecarFromMangaAlphaMetaV1(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	onProgress func(int64),
) (int64, error) {
	if _, err := sideDB.ExecContext(ctx, `INSERT INTO ext_meta(key, value) VALUES('open_meta_index_version', ?)`, openMetaIndexVersion); err != nil {
		return 0, err
	}
	cols, err := tableColumns(ctx, upDB, "entries")
	if err != nil {
		return 0, err
	}
	var total int64
	var lastRowID int64
	hasTitleSort := cols["title_sort"]
	hasAuthors := cols["authors"]
	hasAgeRating := cols["age_rating"]
	hasSharingLabels := cols["sharing_labels_json"]
	hasOrigName := cols["orig_name"]
	hasAltTitles := cols["alt_titles_json"]

	selTitleSort := "''"
	if hasTitleSort {
		selTitleSort = "COALESCE(title_sort,'')"
	}
	selAuthors := "''"
	if hasAuthors {
		selAuthors = "COALESCE(authors,'')"
	}
	selAgeRating := "NULL"
	if hasAgeRating {
		selAgeRating = "age_rating"
	}
	selSharing := "''"
	if hasSharingLabels {
		selSharing = "COALESCE(sharing_labels_json,'')"
	}
	selOrigName := "''"
	if hasOrigName {
		selOrigName = "COALESCE(orig_name,'')"
	}
	selAltTitles := "''"
	if hasAltTitles {
		selAltTitles = "COALESCE(alt_titles_json,'')"
	}
	query := fmt.Sprintf(`
SELECT rowid, COALESCE(id,''), COALESCE(title,''), COALESCE(title_alt,''), COALESCE(cover_url,''), COALESCE(category,''), COALESCE(is_nsfw,0), %s, %s, %s, %s, %s, %s
FROM entries
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, selTitleSort, selAuthors, selAgeRating, selSharing, selOrigName, selAltTitles)

	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch, err := func() ([]sidecarRow, error) {
			rows, err := upDB.QueryContext(ctx, query, lastRowID, sidecarBatchSize)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			batch := make([]sidecarRow, 0, sidecarBatchSize)
			for rows.Next() {
				var rid int64
				var r sidecarRow
				var titleSort, authorsRaw, sharingRaw, origName, altTitlesRaw string
				var ageRating sql.NullInt64
				if err := rows.Scan(&rid, &r.entryID, &r.title, &r.titleAlt, &r.coverURL, &r.category, &r.isNSFW, &titleSort, &authorsRaw, &ageRating, &sharingRaw, &origName, &altTitlesRaw); err != nil {
					return nil, err
				}
				lastRowID = rid
				if strings.TrimSpace(r.entryID) == "" {
					continue
				}
				if r.isNSFW != 0 {
					r.isNSFW = 1
				}
				if ageRating.Valid && ageRating.Int64 >= 18 {
					r.isNSFW = 1
				}
				if sharingRaw != "" {
					for _, label := range parseStringListField(sharingRaw) {
						if isNSFWKeyword(label) {
							r.isNSFW = 1
							break
						}
					}
				}

				if ts := strings.TrimSpace(titleSort); ts != "" {
					r.extraKeys = append(r.extraKeys, ts)
					r.ftsExtra = append(r.ftsExtra, ts)
				}
				if on := strings.TrimSpace(origName); on != "" {
					r.extraKeys = append(r.extraKeys, on)
					r.ftsExtra = append(r.ftsExtra, on)
				}
				for _, at := range parseOpenAlternateTitlesJSON(altTitlesRaw) {
					if t := strings.TrimSpace(at.Title); t != "" {
						r.extraKeys = append(r.extraKeys, t)
						r.ftsExtra = append(r.ftsExtra, t)
					}
				}
				if authors := parseFlexibleAuthorNames(authorsRaw); len(authors) > 0 {
					r.ftsExtra = append(r.ftsExtra, authors...)
				}
				batch = append(batch, r)
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return batch, nil
		}()
		if err != nil {
			return total, err
		}
		if len(batch) == 0 {
			break
		}
		if err := insertSidecarBatch(ctx, sideDB, batch); err != nil {
			return total, err
		}
		total += int64(len(batch))
		if onProgress != nil {
			onProgress(total)
		}
		if len(batch) < sidecarBatchSize {
			break
		}
	}

	// Stream optional upstream `books` table via rowid cursor pagination (zero OFFSET,
	// no reliance on extra upstream indexes) and index non-generic distinctive volume
	// filenames into ext_entry_keys with match_kind=openMetaFileKey so relocated series
	// with renamed folders still match 100%.
	tables, err := listSQLiteTables(ctx, upDB)
	if err != nil {
		return total, err
	}
	if tables["books"] {
		if err := indexOpenMetaBookFileKeys(ctx, upDB, sideDB); err != nil {
			return total, err
		}
	}
	return total, nil
}

func indexOpenMetaBookFileKeys(ctx context.Context, upDB, sideDB *sql.DB) error {
	bookCols, err := tableColumns(ctx, upDB, "books")
	if err != nil {
		return err
	}
	if !bookCols["series_entry_id"] || (!bookCols["file_name"] && !bookCols["book_key"]) {
		return nil
	}
	selFileName := "''"
	if bookCols["file_name"] {
		selFileName = "COALESCE(file_name,'')"
	}
	selBookKey := "''"
	if bookCols["book_key"] {
		selBookKey = "COALESCE(book_key,'')"
	}
	bookQuery := fmt.Sprintf(`
SELECT rowid, COALESCE(series_entry_id,''), %s, %s
FROM books
WHERE rowid > ?
ORDER BY rowid ASC
LIMIT ?`, selFileName, selBookKey)

	type fileKeyRow struct {
		entryID string
		normKey string
	}
	var lastBookRowID int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, rowCount, err := func() ([]fileKeyRow, int, error) {
			rows, err := upDB.QueryContext(ctx, bookQuery, lastBookRowID, sidecarBatchSize)
			if err != nil {
				return nil, 0, err
			}
			defer rows.Close()
			seen := make(map[string]struct{})
			batch := make([]fileKeyRow, 0, sidecarBatchSize)
			rowCount := 0
			for rows.Next() {
				var rid int64
				var entryID, fileName, bookKey string
				if err := rows.Scan(&rid, &entryID, &fileName, &bookKey); err != nil {
					return nil, 0, err
				}
				lastBookRowID = rid
				rowCount++
				entryID = strings.TrimSpace(entryID)
				if entryID == "" {
					continue
				}
				for _, key := range komgaFilenameKeys(fileName, bookKey) {
					dedupeKey := entryID + "\x00" + key
					if _, dup := seen[dedupeKey]; dup {
						continue
					}
					seen[dedupeKey] = struct{}{}
					batch = append(batch, fileKeyRow{entryID: entryID, normKey: key})
				}
			}
			if err := rows.Err(); err != nil {
				return nil, 0, err
			}
			return batch, rowCount, nil
		}()
		if err != nil {
			return err
		}
		if len(batch) > 0 {
			if err := func() error {
				tx, err := sideDB.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback() }()
				stmt, err := tx.PrepareContext(ctx, `INSERT INTO ext_entry_keys(entry_id, norm_key, match_kind) VALUES(?,?,?)`)
				if err != nil {
					return err
				}
				defer stmt.Close()
				for _, item := range batch {
					if _, err := stmt.ExecContext(ctx, item.entryID, item.normKey, openMetaFileKey); err != nil {
						return err
					}
				}
				if err := stmt.Close(); err != nil {
					return err
				}
				return tx.Commit()
			}(); err != nil {
				return err
			}
		}
		if rowCount < sidecarBatchSize {
			break
		}
	}
	return nil
}

func komgaPathTail(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	pathPart := trimmed
	if u, err := url.Parse(trimmed); err == nil && u.Path != "" {
		pathPart = u.Path
	} else if decoded, err := url.PathUnescape(trimmed); err == nil {
		pathPart = decoded
	}
	pathPart = strings.TrimRight(strings.ReplaceAll(pathPart, "\\", "/"), "/")
	if pathPart == "" {
		return ""
	}
	if idx := strings.LastIndexByte(pathPart, '/'); idx >= 0 {
		pathPart = pathPart[idx+1:]
	}
	if decoded, err := url.PathUnescape(pathPart); err == nil {
		pathPart = decoded
	}
	return strings.TrimSpace(pathPart)
}

func buildSidecarFromKomgaSQLiteV1(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	onProgress func(int64),
) (int64, error) {
	info, err := DetectKomgaSchema(ctx, upDB)
	if err != nil {
		return 0, err
	}
	tx, err := upDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	seriesList, err := queryKomgaSeries(ctx, tx, info, "", false, false)
	if err != nil {
		return 0, err
	}
	hints, err := loadKomgaIndexHints(ctx, tx, info, seriesList)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if _, err := sideDB.ExecContext(ctx, `
CREATE TABLE ext_komga_entries (
  entry_id TEXT PRIMARY KEY,
  authors TEXT NOT NULL,
  single_volume INTEGER NOT NULL,
  default_title INTEGER NOT NULL,
  has_cover INTEGER NOT NULL
);
INSERT INTO ext_meta(key, value) VALUES('komga_index_version', ?);
`, komgaIndexVersion); err != nil {
		return 0, err
	}
	var total int64
	batch := make([]sidecarRow, 0, min(len(seriesList), sidecarBatchSize))
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := insertSidecarBatch(ctx, sideDB, batch); err != nil {
			return err
		}
		total += int64(len(batch))
		batch = batch[:0]
		if onProgress != nil {
			onProgress(total)
		}
		return nil
	}

	for i, ks := range seriesList {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		primaryTitle := strings.TrimSpace(ks.Title)
		if primaryTitle == "" {
			primaryTitle = strings.TrimSpace(ks.Name)
		}
		titleAlt := ""
		if name := strings.TrimSpace(ks.Name); name != "" && !strings.EqualFold(name, primaryTitle) {
			titleAlt = name
		} else if len(ks.AlternateTitles) > 0 {
			titleAlt = strings.TrimSpace(ks.AlternateTitles[0].Title)
		}

		hint := hints[i]
		hints[i] = komgaIndexHints{}
		seriesList[i] = KomgaSeriesEntry{}
		fileNames := append([]string{ks.Name, komgaPathTail(ks.URL)}, hint.fileNames...)
		fileNames = slices.DeleteFunc(fileNames, func(name string) bool {
			return len(komgaFilenameKeys(name)) == 0
		})
		titles := append([]string{ks.Title, ks.TitleSort}, hint.titles...)
		if ks.DefaultTitle {
			titles = slices.DeleteFunc(titles, func(title string) bool {
				return komgaGenericFilename.MatchString(cjk.ExactTitleKey(title))
			})
		}
		for _, at := range ks.AlternateTitles {
			titles = append(titles, at.Title)
		}
		var cores []string
		for _, raw := range dedupeStrings(append(slices.Clone(titles), fileNames...)) {
			cores = append(cores, komgaCleanTitleVariants(raw, hint.authors)...)
		}
		hint.titles = dedupeStrings(append(titles, cores...))
		hint.fileNames = dedupeStrings(fileNames)
		for _, raw := range hint.fileNames {
			hint.fileNames = appendUniqueString(hint.fileNames, stripBookArchiveExt(raw))
		}
		ftsExtra := append(slices.Clone(hint.titles), hint.fileNames...)
		ftsExtra = append(ftsExtra, hint.authors...)
		if pub := strings.TrimSpace(ks.Publisher); pub != "" {
			ftsExtra = append(ftsExtra, pub)
		}

		nsfwInt := 0
		if ks.NSFW {
			nsfwInt = 1
		}
		cat := "komga"
		if len(ks.Genres) > 0 {
			cat = strings.Join(ks.Genres, ", ")
		}
		batch = append(batch, sidecarRow{
			entryID:  ks.KomgaSeriesID,
			title:    primaryTitle,
			titleAlt: titleAlt,

			category: cat,
			isNSFW:   nsfwInt,
			ftsExtra: dedupeStrings(ftsExtra),
			komga:    &hint,
		})
		if len(batch) >= sidecarBatchSize {
			if err := flush(); err != nil {
				return total, err
			}
		}
	}
	if err := flush(); err != nil {
		return total, err
	}
	return total, nil
}

func buildSidecarFromGalleryV1(
	ctx context.Context,
	upDB, sideDB *sql.DB,
	onProgress func(int64),
) (int64, error) {
	var total int64
	var lastGID int64 = -1
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch, err := func() ([]sidecarRow, error) {
			rows, err := upDB.QueryContext(ctx, `
SELECT gid, COALESCE(title,''), COALESCE(title_jpn,''), COALESCE(thumb,''), COALESCE(category,'')
FROM gallery
WHERE gid > ?
ORDER BY gid ASC
LIMIT ?`, lastGID, sidecarBatchSize)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			batch := make([]sidecarRow, 0, sidecarBatchSize)
			for rows.Next() {
				var gid int64
				var r sidecarRow
				if err := rows.Scan(&gid, &r.title, &r.titleAlt, &r.coverURL, &r.category); err != nil {
					return nil, err
				}
				lastGID = gid
				r.entryID = strconv.FormatInt(gid, 10)
				if IsGalleryCategoryNSFW(r.category) {
					r.isNSFW = 1
				}
				batch = append(batch, r)
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return batch, nil
		}()
		if err != nil {
			return total, err
		}
		if len(batch) == 0 {
			break
		}
		if err := insertSidecarBatch(ctx, sideDB, batch); err != nil {
			return total, err
		}
		total += int64(len(batch))
		if onProgress != nil {
			onProgress(total)
		}
		if len(batch) < sidecarBatchSize {
			break
		}
	}
	return total, nil
}

func insertSidecarBatch(ctx context.Context, sideDB *sql.DB, batch []sidecarRow) error {
	tx, err := sideDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	entryStmt, err := tx.PrepareContext(ctx, `
INSERT INTO ext_entries(entry_id, norm_title, norm_alt, raw_title, thumb_sha1, category, is_nsfw)
VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer entryStmt.Close()

	keyStmt, err := tx.PrepareContext(ctx, `
INSERT INTO ext_entry_keys(entry_id, norm_key, match_kind) VALUES(?,?,?)`)
	if err != nil {
		return err
	}
	defer keyStmt.Close()

	ftsStmt, err := tx.PrepareContext(ctx, `
INSERT INTO ext_fts(rowid, entry_id, text) VALUES(?, ?, ?)`)
	if err != nil {
		return err
	}
	defer ftsStmt.Close()

	var komgaStmt *sql.Stmt
	if len(batch) > 0 && batch[0].komga != nil {
		komgaStmt, err = tx.PrepareContext(ctx, `
INSERT INTO ext_komga_entries(entry_id, authors, single_volume, default_title, has_cover)
VALUES(?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer komgaStmt.Close()
	}
	for _, r := range batch {
		rawTitle := strings.TrimSpace(r.title)
		if rawTitle == "" {
			rawTitle = strings.TrimSpace(r.titleAlt)
		}
		normTitle := cjk.ExactTitleKey(r.title)
		normAlt := cjk.ExactTitleKey(r.titleAlt)
		thumbSHA1 := ExtractThumbSHA1(r.coverURL)

		res, err := entryStmt.ExecContext(
			ctx,
			r.entryID,
			normTitle,
			normAlt,
			rawTitle,
			thumbSHA1,
			strings.TrimSpace(r.category),
			r.isNSFW,
		)
		if err != nil {
			return err
		}
		entryRowID, err := res.LastInsertId()
		if err != nil {
			return err
		}

		if r.komga != nil {
			h := r.komga
			authors, err := json.Marshal(titleKeys(h.authors))
			if err != nil {
				return err
			}
			if _, err := komgaStmt.ExecContext(ctx, r.entryID, string(authors), h.singleVolume, h.defaultTitle, h.hasCover); err != nil {
				return err
			}
			for kind, keys := range [][]string{titleKeys(h.titles), komgaFilenameKeys(h.fileNames...)} {
				for _, key := range keys {
					if _, err := keyStmt.ExecContext(ctx, r.entryID, key, kind+komgaTitleKey); err != nil {
						return err
					}
				}
			}
		} else if len(r.extraKeys) > 0 {
			seenKeys := make(map[string]struct{}, len(r.extraKeys)+2)
			if normTitle != "" {
				seenKeys[normTitle] = struct{}{}
			}
			if normAlt != "" {
				seenKeys[normAlt] = struct{}{}
			}
			for _, rawKey := range r.extraKeys {
				nk := cjk.ExactTitleKey(rawKey)
				if nk == "" {
					continue
				}
				if _, dup := seenKeys[nk]; dup {
					continue
				}
				seenKeys[nk] = struct{}{}
				if _, err := keyStmt.ExecContext(ctx, r.entryID, nk, 0); err != nil {
					return err
				}
			}
		}

		ftsParts := make([]string, 0, 2+len(r.ftsExtra))
		ftsParts = append(ftsParts, r.title, r.titleAlt)
		ftsParts = append(ftsParts, r.ftsExtra...)
		ftsText := cjk.FTSJoinValues(ftsParts)
		if ftsText != "" {
			if _, err := ftsStmt.ExecContext(ctx, entryRowID, r.entryID, ftsText); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// SidecarStore provides sub-5ms title search and SHA-1 cover lookup via a companion
// SQLite FTS5 index, paired with read-only primary-key lookups against the upstream database.
type SidecarStore struct {
	sourceID            string
	schema              string
	sidecarDB           *sql.DB
	upstreamDB          *sql.DB
	hasKeysTable        bool
	hasKeysMatchKind    bool
	hasGalleryTagTables bool
	checkpointedOnly    bool
	komgaVersion        string
	openMetaVersion     string
	cjkVersion          string
	entryCount          int64
	ftsQueryCount       atomic.Int64
}

// OpenSidecarStore opens the sidecar index and (optionally) the upstream database in strict read-only mode.
func OpenSidecarStore(sourceID, upstreamDBPath, sidecarPath, schema string) (*SidecarStore, error) {
	sideDB, err := openReadOnlySQLite(sidecarPath)
	if err != nil {
		return nil, fmt.Errorf("open sidecar sqlite: %w", err)
	}

	var storedSchema string
	_ = sideDB.QueryRow(`SELECT value FROM ext_meta WHERE key='schema'`).Scan(&storedSchema)

	var upDB *sql.DB
	var checkpointedOnly bool
	var hasGalleryTagTables bool
	if strings.TrimSpace(upstreamDBPath) != "" {
		upDB, checkpointedOnly, err = openKomgaSQLiteSnapshot(upstreamDBPath)
		if err != nil {
			sideDB.Close()
			return nil, fmt.Errorf("open upstream sqlite: %w", err)
		}
		targetSchema := strings.TrimSpace(schema)
		if targetSchema == "" {
			targetSchema = storedSchema
		}
		resolved, detErr := DetectSchema(context.Background(), upDB, targetSchema)
		if detErr != nil {
			upDB.Close()
			sideDB.Close()
			return nil, detErr
		}
		storedSchema = resolved
		if storedSchema == SchemaGalleryV1 {
			if upTables, tErr := listSQLiteTables(context.Background(), upDB); tErr == nil {
				hasGalleryTagTables = upTables["gid_tid"] && upTables["tag"]
			}
		}
	} else if strings.TrimSpace(schema) != "" {
		storedSchema = strings.TrimSpace(schema)
	}

	tables, _ := listSQLiteTables(context.Background(), sideDB)
	hasKeysTable := tables["ext_entry_keys"]
	hasKeysMatchKind := false
	if hasKeysTable {
		var hasKeyRow int
		if err := sideDB.QueryRow(`SELECT 1 FROM ext_entry_keys LIMIT 1`).Scan(&hasKeyRow); err != nil {
			hasKeysTable = false
		} else if keyCols, colErr := tableColumns(context.Background(), sideDB, "ext_entry_keys"); colErr == nil {
			hasKeysMatchKind = keyCols["match_kind"]
		}
	}
	komgaVersion := "1"
	if storedSchema == SchemaKomgaSQLiteV1 {
		_ = sideDB.QueryRow(`SELECT value FROM ext_meta WHERE key='komga_index_version'`).Scan(&komgaVersion)
	}
	openMetaVersion := "1"
	if storedSchema == SchemaMangaAlphaMetaV1 || storedSchema == SchemaMangaAlphaMetaV2 {
		_ = sideDB.QueryRow(`SELECT value FROM ext_meta WHERE key='open_meta_index_version'`).Scan(&openMetaVersion)
	}
	var cjkVersion string
	_ = sideDB.QueryRow(`SELECT value FROM ext_meta WHERE key='cjk_index_version'`).Scan(&cjkVersion)
	var entryCount int64
	var entryCountRaw string
	if sideDB.QueryRow(`SELECT value FROM ext_meta WHERE key='entry_count'`).Scan(&entryCountRaw) == nil {
		if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(entryCountRaw), 10, 64); parseErr == nil && parsed >= 0 {
			entryCount = parsed
		}
	}

	return &SidecarStore{
		sourceID:            strings.TrimSpace(sourceID),
		schema:              storedSchema,
		sidecarDB:           sideDB,
		upstreamDB:          upDB,
		hasKeysTable:        hasKeysTable,
		hasKeysMatchKind:    hasKeysMatchKind,
		hasGalleryTagTables: hasGalleryTagTables,
		checkpointedOnly:    checkpointedOnly,
		komgaVersion:        komgaVersion,
		openMetaVersion:     openMetaVersion,
		cjkVersion:          cjkVersion,
		entryCount:          entryCount,
	}, nil
}

// Schema returns the resolved upstream database schema name.
func (s *SidecarStore) Schema() string {
	return s.schema
}

// KomgaIndexVersion returns the stored index version. Unversioned Komga indexes are v1.
func (s *SidecarStore) KomgaIndexVersion() string {
	return s.komgaVersion
}

// OpenMetaIndexVersion returns the stored open-meta sidecar index version.
func (s *SidecarStore) OpenMetaIndexVersion() string {
	if s == nil {
		return ""
	}
	return s.openMetaVersion
}

// CJKIndexVersion returns the stored CJK/Unicode normalization index version.
// Legacy indexes built before Unicode canonicalization return "".
func (s *SidecarStore) CJKIndexVersion() string {
	if s == nil {
		return ""
	}
	return s.cjkVersion
}

// EntryCount returns the entry count recorded in ext_meta when the sidecar was built.
func (s *SidecarStore) EntryCount() int64 {
	if s == nil {
		return 0
	}
	return s.entryCount
}

// Close closes both the sidecar and upstream read-only SQLite handles.
func (s *SidecarStore) Close() error {
	var errs []error
	if s.sidecarDB != nil {
		if err := s.sidecarDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.upstreamDB != nil {
		if err := s.upstreamDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// LookupByThumbSHA1 performs an indexed lookup by 40-hex SHA-1 cover hash (or URL containing it).
func (s *SidecarStore) LookupByThumbSHA1(ctx context.Context, sha1Hex string) ([]SearchMatch, error) {
	if s == nil || s.sidecarDB == nil {
		return nil, errors.New("sidecar store is not open")
	}
	digest := ExtractThumbSHA1(sha1Hex)
	if digest == "" {
		return nil, nil
	}

	rows, err := s.sidecarDB.QueryContext(ctx, `
SELECT entry_id, raw_title, thumb_sha1, category, is_nsfw
FROM ext_entries WHERE thumb_sha1 = ? ORDER BY entry_id ASC`, digest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SearchMatch
	for rows.Next() {
		var m SearchMatch
		var nsfw int
		if err := rows.Scan(&m.EntryID, &m.Title, &m.ThumbSHA1, &m.Category, &nsfw); err != nil {
			return nil, err
		}
		m.SourceID = s.sourceID
		m.IsNSFW = nsfw != 0
		m.Score = 1.0
		m.MatchType = "thumb_sha1"
		out = append(out, m)
	}
	return out, rows.Err()
}

// SearchByTitle finds entries matching query via normalized exact lookup + FTS5 recall + similarity scoring.
func (s *SidecarStore) SearchByTitle(ctx context.Context, query string, limit int) ([]SearchMatch, error) {
	return s.SearchWithHints(ctx, []string{query}, nil, limit)
}

// SearchWithHints ranks matches across title variants and uses author hints for gallery entries.
func (s *SidecarStore) SearchWithHints(ctx context.Context, titles, authors []string, limit int) ([]SearchMatch, error) {
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 200)
	hits, err := s.searchWithHints(ctx, titles, authors, limit)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, err
}

func (s *SidecarStore) searchWithHints(ctx context.Context, titles, authors []string, limit int) ([]SearchMatch, error) {
	return s.searchWithPlan(ctx, titles, authors, nil, limit)
}

type sidecarSearchOptions struct {
	autoMatch    bool
	requireCover bool
	fileNameKeys []string
	tagDict      *TagDictionary
}

func (s *SidecarStore) searchWithPlan(ctx context.Context, titles, authors, explicitRawInputs []string, limit int) ([]SearchMatch, error) {
	return s.searchWithPlanOpts(ctx, titles, authors, explicitRawInputs, limit, sidecarSearchOptions{})
}

func (s *SidecarStore) searchWithPlanForAutoMatch(ctx context.Context, titles, authors, explicitRawInputs []string, limit int, requireCover bool) ([]SearchMatch, error) {
	return s.searchWithPlanOpts(ctx, titles, authors, explicitRawInputs, limit, sidecarSearchOptions{
		autoMatch:    true,
		requireCover: requireCover,
	})
}

func (s *SidecarStore) searchWithPlanOpts(ctx context.Context, titles, authors, explicitRawInputs []string, limit int, opts sidecarSearchOptions) ([]SearchMatch, error) {
	if s == nil || s.sidecarDB == nil {
		return nil, errors.New("sidecar store is not open")
	}
	gallery := s.schema == SchemaGalleryV1 && s.upstreamDB != nil
	openMeta := s.schema == SchemaMangaAlphaMetaV1 || s.schema == SchemaMangaAlphaMetaV2
	plan := buildSidecarSearchPlan(titles, authors, gallery, explicitRawInputs)
	candidates := make(map[string]SearchMatch)

	// Phase 1: Indexed exact lookups across all planned queries (zero FTS5 scans).
	exactRawTruncated := false
	recalledByQuery := make([]map[string]struct{}, len(plan.orderedQueries))
	for i, query := range plan.orderedQueries {
		recalled, truncated, err := s.recallTitleExact(ctx, query, limit, gallery, plan, candidates)
		if err != nil {
			return nil, err
		}
		recalledByQuery[i] = recalled
		if truncated {
			if nk := cjk.ExactTitleKey(query); nk != "" && plan.exactRawKeys[nk] {
				exactRawTruncated = true
			}
		}
	}

	// Phase 1b: For open-meta sidecars (mangaalpha_meta_v1/v2), recall entries via
	// indexed distinctive single-volume filename keys (match_kind=openMetaFileKey).
	if openMeta && len(opts.fileNameKeys) > 0 && s.hasKeysTable && s.hasKeysMatchKind {
		if err := s.recallOpenMetaFileKeys(ctx, opts.fileNameKeys, limit, plan, candidates); err != nil {
			return nil, err
		}
	}

	// Short-circuit gallery_v1 FTS5 when Phase 1 already resolved an active verbatim Tier 1
	// (exactRaw) match without truncating exact lookup results. Every exactRaw entry in the
	// database matches norm_title or norm_alt of a rawInput query, and selectGalleryMatch
	// (as well as limit==1 top hit) strictly prefers active Tier 1 over any FTS5 candidate.
	if gallery && len(candidates) > 0 && !exactRawTruncated && (opts.autoMatch || limit == 1) {
		hasPotentialExactRaw := false
		for _, hit := range candidates {
			if hit.tier == matchTierExactRaw && !hit.issueConflict {
				hasPotentialExactRaw = true
				break
			}
		}
		if hasPotentialExactRaw {
			if err := s.scoreGalleryMatches(ctx, candidates, plan, opts.tagDict, nil); err != nil {
				return nil, err
			}
			if hasConfirmedGalleryTier1(candidates, opts.requireCover) {
				return finalizeSearchMatches(candidates, gallery), nil
			}
		}
	}

	// Phase 2: FTS5 recall with cross-query expression deduplication and bounded AND fallback.
	seenFTS := make(map[string]struct{})
	queryIsChapterInMagazine := gallery && plan.isChapterInMagazine()
	countNonConflict := func() int {
		n := 0
		for _, c := range candidates {
			if !c.issueConflict {
				n++
			}
		}
		return n
	}
	for i, query := range plan.orderedQueries {
		if gallery && opts.autoMatch && queryIsChapterInMagazine && isParenContextOnlyQuery(query, plan) {
			continue
		}
		supplemental := isSupplementalRecallQuery(query, plan)
		if gallery && supplemental && countNonConflict() >= limit {
			continue
		}
		if err := s.recallTitleFTS(ctx, query, limit, gallery, opts.autoMatch, supplemental, plan, recalledByQuery[i], seenFTS, candidates); err != nil {
			return nil, err
		}
	}

	var bridgedIDs map[string]struct{}
	if gallery {
		var bErr error
		bridgedIDs, bErr = s.recallGalleryTagBridged(ctx, plan, opts.tagDict, seenFTS, candidates)
		if bErr != nil {
			return nil, bErr
		}
	}

	if gallery && len(candidates) > 0 {
		if err := s.scoreGalleryMatches(ctx, candidates, plan, opts.tagDict, bridgedIDs); err != nil {
			return nil, err
		}
	} else if openMeta && len(candidates) > 0 {
		if err := s.scoreOpenMetaMatches(ctx, candidates, plan); err != nil {
			return nil, err
		}
	}
	return finalizeSearchMatches(candidates, gallery), nil
}

func hasConfirmedGalleryTier1(candidates map[string]SearchMatch, requireCover bool) bool {
	for _, hit := range candidates {
		g := hit.gallery
		if g != nil && g.exactRaw && g.active && !g.issueConflict && (!requireCover || g.hasCover) {
			return true
		}
	}
	return false
}

func isSupplementalRecallQuery(query string, plan sidecarSearchPlan) bool {
	nk := cjk.ExactTitleKey(query)
	if nk == "" {
		return false
	}
	raw, exists := plan.allQueryKeys[nk]
	return exists && raw == ""
}

func isParenContextOnlyQuery(query string, plan sidecarSearchPlan) bool {
	nk := cjk.ExactTitleKey(query)
	if nk == "" {
		return false
	}
	if plan.allQueryKeys[nk] != "" {
		return false
	}
	return slices.Contains(plan.parenContextKeys, nk) && !slices.Contains(plan.primaryCoreKeys, nk)
}

func finalizeSearchMatches(candidates map[string]SearchMatch, gallery bool) []SearchMatch {
	hits := make([]SearchMatch, 0, len(candidates))
	for _, hit := range candidates {
		if gallery && hit.gallery == nil {
			continue
		}
		hits = append(hits, hit)
	}
	slices.SortFunc(hits, compareSearchMatches)
	return hits
}

func (s *SidecarStore) addRecallCandidate(
	entryID, rawTitle, thumbSHA1, category string,
	isNSFW int,
	normTitle, normAlt, matchType string,
	exactKey bool,
	normQ string,
	plan sidecarSearchPlan,
	recalled map[string]struct{},
	candidates map[string]SearchMatch,
) SearchMatch {
	recalled[entryID] = struct{}{}
	score := scoreTitleMatch(normQ, normTitle, normAlt)
	if exactKey && score < 0.97 {
		score = 0.97
	}
	if score <= 0 && matchType == "fts" {
		score = 0.25
	}
	tier := matchTierFuzzy
	issueConflict := false
	if plan.hasQueryIssue {
		_, issueConflict = evaluateIssueRelation(plan.queryIssue, true, collectMagazineIssues(rawTitle))
	}
	switch {
	case issueConflict:
		tier = matchTierIssueConflict
		score = min(score, 0.45)
	case (normTitle != "" && plan.exactRawKeys[normTitle]) || (normAlt != "" && plan.exactRawKeys[normAlt]):
		tier = matchTierExactRaw
		score = 1.0
		matchType = "exact"
	case matchType == "exact" || exactKey:
		tier = matchTierCoreExact
	}
	cand := SearchMatch{
		SourceID:      s.sourceID,
		EntryID:       entryID,
		Title:         rawTitle,
		Category:      category,
		ThumbSHA1:     thumbSHA1,
		IsNSFW:        isNSFW != 0,
		Score:         score,
		MatchType:     matchType,
		tier:          tier,
		issueConflict: issueConflict,
		exactKey:      exactKey,
		normTitle:     normTitle,
		normAlt:       normAlt,
	}
	if prev, ok := candidates[entryID]; ok {
		mergedExactKey := prev.exactKey || exactKey
		mergedFileCount := max(prev.fileKeyMatchCount, cand.fileKeyMatchCount)
		if tier < prev.tier || (tier == prev.tier && (score < prev.Score || (score == prev.Score && matchType >= prev.MatchType))) {
			if mergedExactKey != prev.exactKey || mergedFileCount != prev.fileKeyMatchCount {
				prev.exactKey = mergedExactKey
				prev.fileKeyMatchCount = mergedFileCount
				candidates[entryID] = prev
			}
			return cand
		}
		cand.exactKey = mergedExactKey
		cand.fileKeyMatchCount = mergedFileCount
	}
	candidates[entryID] = cand
	return cand
}

func (s *SidecarStore) recallOpenMetaFileKeys(
	ctx context.Context,
	fileNameKeys []string,
	limit int,
	plan sidecarSearchPlan,
	candidates map[string]SearchMatch,
) error {
	if len(fileNameKeys) == 0 || !s.hasKeysTable || !s.hasKeysMatchKind {
		return nil
	}
	if len(fileNameKeys) > 64 {
		fileNameKeys = fileNameKeys[:64]
	}
	keysJSON, err := json.Marshal(fileNameKeys)
	if err != nil {
		return err
	}
	rowLimit := max(limit*8, 120)
	rows, err := s.sidecarDB.QueryContext(ctx, `
SELECT k.entry_id, k.norm_key, e.raw_title, e.thumb_sha1, e.category, e.is_nsfw, e.norm_title, e.norm_alt
FROM ext_entry_keys k
JOIN ext_entries e ON e.entry_id = k.entry_id
WHERE k.norm_key IN (SELECT value FROM json_each(?)) AND k.match_kind = ?
LIMIT ?`, string(keysJSON), openMetaFileKey, rowLimit)
	if err != nil {
		return err
	}
	defer rows.Close()

	type hitMeta struct {
		rawTitle, sha1, cat, nt, na string
		nsfw                        int
		keys                        map[string]struct{}
	}
	byEntry := make(map[string]*hitMeta)
	for rows.Next() {
		var eid, normKey, rawTitle, sha1, cat, nt, na string
		var nsfw int
		if err := rows.Scan(&eid, &normKey, &rawTitle, &sha1, &cat, &nsfw, &nt, &na); err != nil {
			return err
		}
		item := byEntry[eid]
		if item == nil {
			item = &hitMeta{
				rawTitle: rawTitle, sha1: sha1, cat: cat, nt: nt, na: na, nsfw: nsfw,
				keys: make(map[string]struct{}, 4),
			}
			byEntry[eid] = item
		}
		item.keys[normKey] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for eid, item := range byEntry {
		count := len(item.keys)
		score := 0.98
		if count >= 2 {
			score = 0.99
		}
		cand := SearchMatch{
			SourceID:          s.sourceID,
			EntryID:           eid,
			Title:             item.rawTitle,
			Category:          item.cat,
			ThumbSHA1:         item.sha1,
			IsNSFW:            item.nsfw != 0,
			Score:             score,
			MatchType:         "file_key",
			tier:              matchTierCoreExact,
			exactKey:          true,
			fileKeyMatchCount: count,
			normTitle:         item.nt,
			normAlt:           item.na,
		}
		if prev, ok := candidates[eid]; ok {
			prev.fileKeyMatchCount = max(prev.fileKeyMatchCount, count)
			prev.exactKey = true
			if prev.tier < cand.tier {
				prev.tier = cand.tier
			}
			if prev.Score < cand.Score {
				prev.Score = cand.Score
			}
			candidates[eid] = prev
		} else {
			candidates[eid] = cand
		}
	}
	return nil
}

func (s *SidecarStore) recallTitleExact(
	ctx context.Context,
	query string,
	limit int,
	gallery bool,
	plan sidecarSearchPlan,
	candidates map[string]SearchMatch,
) (map[string]struct{}, bool, error) {
	normQ := cjk.ExactTitleKey(query)
	exactLimit := max(limit*2, 40)
	if gallery {
		exactLimit = max(limit*8, 120)
	}

	recalled := make(map[string]struct{})
	truncated := false
	if normQ == "" {
		return recalled, false, nil
	}

	exactRows, err := s.sidecarDB.QueryContext(ctx, `
SELECT entry_id, raw_title, thumb_sha1, category, is_nsfw, norm_title, norm_alt
FROM ext_entries
WHERE norm_title = ? OR norm_alt = ?
LIMIT ?`, normQ, normQ, exactLimit)
	if err != nil {
		return nil, false, err
	}
	defer exactRows.Close()
	rowCount := 0
	for exactRows.Next() {
		var eid, rawTitle, sha1, cat, nt, na string
		var nsfw int
		if err := exactRows.Scan(&eid, &rawTitle, &sha1, &cat, &nsfw, &nt, &na); err != nil {
			return nil, false, err
		}
		rowCount++
		s.addRecallCandidate(eid, rawTitle, sha1, cat, nsfw, nt, na, "exact", false, normQ, plan, recalled, candidates)
	}
	if err := exactRows.Err(); err != nil {
		return nil, false, err
	}
	exactRows.Close()
	if rowCount >= exactLimit {
		truncated = true
	}

	if s.hasKeysTable {
		var (
			keyRows *sql.Rows
			keyErr  error
		)
		if s.hasKeysMatchKind {
			keyRows, keyErr = s.sidecarDB.QueryContext(ctx, `
SELECT DISTINCT e.entry_id, e.raw_title, e.thumb_sha1, e.category, e.is_nsfw, e.norm_title, e.norm_alt
FROM ext_entry_keys k
JOIN ext_entries e ON e.entry_id = k.entry_id
WHERE k.norm_key = ? AND k.match_kind <> ?
LIMIT ?`, normQ, openMetaFileKey, exactLimit)
		} else {
			keyRows, keyErr = s.sidecarDB.QueryContext(ctx, `
SELECT DISTINCT e.entry_id, e.raw_title, e.thumb_sha1, e.category, e.is_nsfw, e.norm_title, e.norm_alt
FROM ext_entry_keys k
JOIN ext_entries e ON e.entry_id = k.entry_id
WHERE k.norm_key = ?
LIMIT ?`, normQ, exactLimit)
		}
		if keyErr != nil {
			return nil, false, keyErr
		}
		keyCount := 0
		for keyRows.Next() {
			var eid, rawTitle, sha1, cat, nt, na string
			var nsfw int
			if err := keyRows.Scan(&eid, &rawTitle, &sha1, &cat, &nsfw, &nt, &na); err != nil {
				keyRows.Close()
				return nil, false, err
			}
			keyCount++
			s.addRecallCandidate(eid, rawTitle, sha1, cat, nsfw, nt, na, "exact", true, normQ, plan, recalled, candidates)
		}
		if err := keyRows.Err(); err != nil {
			keyRows.Close()
			return nil, false, err
		}
		keyRows.Close()
		if keyCount >= exactLimit {
			truncated = true
		}
	}
	return recalled, truncated, nil
}

func (s *SidecarStore) recallTitleFTS(
	ctx context.Context,
	query string,
	limit int,
	gallery, autoMatch, supplemental bool,
	plan sidecarSearchPlan,
	recalled map[string]struct{},
	seenFTS map[string]struct{},
	candidates map[string]SearchMatch,
) error {
	normQ := cjk.ExactTitleKey(query)
	ftsPhrase := cjk.FTSQueryPhrase(query)
	recallBudget := max(limit*4, 40)
	if gallery {
		recallBudget = max(limit*8, 120)
	}
	if recalled == nil {
		recalled = make(map[string]struct{})
	}

	nonConflictRecalled := 0
	for eid := range recalled {
		if c, ok := candidates[eid]; ok && !c.issueConflict {
			nonConflictRecalled++
		}
	}

	runFTS := func(matchExpr string) (int, error) {
		if matchExpr == "" {
			return 0, nil
		}
		if _, dup := seenFTS[matchExpr]; dup {
			return 0, nil
		}
		seenFTS[matchExpr] = struct{}{}
		s.ftsQueryCount.Add(1)
		ftsRows, err := s.sidecarDB.QueryContext(ctx, `
SELECT e.entry_id, e.raw_title, e.thumb_sha1, e.category, e.is_nsfw, e.norm_title, e.norm_alt
FROM ext_fts f
JOIN ext_entries e ON e.entry_id = f.entry_id
WHERE ext_fts MATCH ?
ORDER BY bm25(ext_fts)
LIMIT ?`, matchExpr, recallBudget)
		if err != nil {
			return 0, err
		}
		defer ftsRows.Close()
		highScoreHits := 0
		for ftsRows.Next() {
			var eid, rawTitle, sha1, cat, nt, na string
			var nsfw int
			if err := ftsRows.Scan(&eid, &rawTitle, &sha1, &cat, &nsfw, &nt, &na); err != nil {
				return highScoreHits, err
			}
			_, already := recalled[eid]
			added := s.addRecallCandidate(eid, rawTitle, sha1, cat, nsfw, nt, na, "fts", false, normQ, plan, recalled, candidates)
			if !already && !added.issueConflict {
				nonConflictRecalled++
			}
			if !added.issueConflict && added.Score >= 0.85 {
				highScoreHits++
			}
		}
		return highScoreHits, ftsRows.Err()
	}

	phraseHighHits := 0
	if (gallery || len(recalled) < limit) && ftsPhrase != "" {
		var err error
		phraseHighHits, err = runFTS(ftsPhrase)
		if err != nil {
			return err
		}
	}

	andThreshold := limit
	if gallery && autoMatch {
		andThreshold = min(limit, 8)
	}
	skipAND := (gallery && supplemental) || (gallery && autoMatch && phraseHighHits > 0)
	if !skipAND && nonConflictRecalled < andThreshold {
		if andExpr := buildMultiTermFTSQuery(query); andExpr != "" && andExpr != ftsPhrase {
			if _, err := runFTS(andExpr); err != nil {
				return err
			}
		}
	}

	return nil
}

type galleryMatch struct {
	gid, rootGID             int64
	cores, authors           []string
	rawAuthors               []string
	artists                  []string
	rawArtists               []string
	parenContexts            []string
	issues                   []bangumi.MagazineIssue
	tier                     int
	exactRaw                 bool
	issueMatched             bool
	issueConflict            bool
	parenContextMatched      bool
	isAnthology              bool
	active                   bool
	modifierMatched          int
	modifierExtra            int
	authorMatched            bool
	chinese                  bool
	authorConflict           bool
	parodyConflict           bool
	crossLingualCorroborated bool
	crossLingualBoost        float64
	rating                   float64
	hasCover                 bool
}

type galleryTitleParts struct {
	primaryCore   string
	primaryParts  []string
	parenContexts []string
	authors       []string
	rawAuthors    []string
	artists       []string
	rawArtists    []string
}

var (
	gallerySuffix           = regexp.MustCompile(`(?:\s*(?:\[[^\[\]]*\]|【[^【】]*】|［[^［］]*］))+\s*$`)
	galleryCredit           = regexp.MustCompile(`\[[^\[\]]*?[(（]([^()（）]+)[)）][^\[\]]*\]|【[^【】]*?[(（]([^()（）]+)[)）][^【】]*】|［[^［］]*?[(（]([^()（）]+)[)）][^［］]*］`)
	galleryTwoDigitDateRe   = regexp.MustCompile(`^\d{2}[.\-/](?:0[1-9]|1[0-2])(?:[.\-/](?:0[1-9]|[12]\d|3[01]))?$`)
	gallerySquareBracketRe  = regexp.MustCompile(`\[([^\[\]]*)\]|【([^【】]*)】|［([^［］]*)］`)
	galleryParenGroupRe     = regexp.MustCompile(`\(([^()]+)\)|（([^（）]+)）`)
	galleryAnthologyTitleRe = regexp.MustCompile(`(?i)(?:\bcomic\b.*(?:#\s*\d+|\bvol\.?\s*\d+|\bno\.?\s*\d+|第?\d+号)|\banthology\b|\bcompilation\b|\bmagazine\b|アンソロジー|合集|总集篇|增刊|月号|月刊|周刊|季刊)`)
)

func isGalleryTwoDigitDate(raw string) bool {
	return galleryTwoDigitDateRe.MatchString(strings.TrimSpace(bangumi.ToSimplified(raw)))
}

func isGalleryNoiseParen(raw string) bool {
	t := strings.TrimSpace(bangumi.ToSimplified(raw))
	if t == "" || utf8.RuneCountInString(t) < 2 {
		return true
	}
	if isGalleryTwoDigitDate(t) {
		return true
	}
	if _, pure := classifyReleaseModifier(t); pure {
		return true
	}
	return bangumi.IsNoiseBracket(t)
}

func splitGalleryBilingualParts(core string) []string {
	core = strings.TrimSpace(core)
	if core == "" {
		return nil
	}
	out := []string{core}
	if !strings.ContainsAny(core, "|｜") {
		return out
	}
	seen := map[string]bool{}
	if k := cjk.ExactTitleKey(core); k != "" {
		seen[k] = true
	}
	for _, part := range strings.FieldsFunc(core, func(r rune) bool { return r == '|' || r == '｜' }) {
		part = strings.TrimSpace(part)
		k := cjk.ExactTitleKey(part)
		if part == "" || k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, part)
	}
	return out
}

func galleryParenDerivedKeys(rawParen string) []string {
	keys := collectCoreKeys(rawParen)
	for _, cand := range bangumi.ParseSeriesName(rawParen).Candidates {
		for _, k := range collectCoreKeys(cand) {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	return keys
}

func parseGalleryTitleParts(raw string) galleryTitleParts {
	raw = firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
	if raw == "" {
		return galleryTitleParts{}
	}
	parsed := bangumi.ParseSeriesName(raw)
	if len(parsed.Candidates) == 0 {
		return galleryTitleParts{}
	}
	core := parsed.Candidates[0]
	// Trailing release/language labels can look like author brackets to the folder parser.
	authorRaw := raw
	if trimmed := gallerySuffix.ReplaceAllString(authorRaw, ""); trimmed != authorRaw {
		if prefix := bangumi.ParseSeriesName(trimmed); len(prefix.Candidates) > 0 &&
			cjk.ExactTitleKey(prefix.Candidates[0]) == cjk.ExactTitleKey(core) {
			suffix := authorRaw[len(trimmed):]
			coreKey := cjk.ExactTitleKey(core)
			losesNonSuffixAuthor := false
			for _, a := range parsed.Authors {
				ak := cjk.ExactTitleKey(a)
				if ak == "" || ak == coreKey || strings.Contains(suffix, a) {
					continue
				}
				found := false
				for _, pa := range prefix.Authors {
					if cjk.ExactTitleKey(pa) == ak {
						found = true
						break
					}
				}
				if !found {
					losesNonSuffixAuthor = true
					break
				}
			}
			if !losesNonSuffixAuthor {
				authorRaw, parsed = trimmed, prefix
			}
		}
	}
	filterAuthors := func(vals []string) []string {
		out := make([]string, 0, len(vals))
		for _, a := range vals {
			a = strings.TrimSpace(a)
			if a == "" || isGalleryTwoDigitDate(a) || bangumi.IsNoiseBracket(a) {
				continue
			}
			if _, pure := classifyReleaseModifier(a); pure {
				continue
			}
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
		return out
	}

	// Preserve BOTH the outer circle name and the inner parenthesized artist name
	// in a "[Circle (Artist)]" credit, filtering each through noise/date guards.
	outerAuthors := filterAuthors(parsed.Authors)
	var innerAuthors []string
	for _, m := range galleryCredit.FindAllStringSubmatch(authorRaw, -1) {
		inner := strings.TrimSpace(firstNonEmpty(m[1], m[2], m[3]))
		if inner == "" {
			continue
		}
		innerParsed := bangumi.ParseSeriesName("[" + inner + "] x")
		for _, a := range filterAuthors(innerParsed.Authors) {
			if !slices.Contains(innerAuthors, a) {
				innerAuthors = append(innerAuthors, a)
			}
		}
	}

	filteredAuthors := make([]string, 0, len(innerAuthors)+len(outerAuthors))
	for _, a := range innerAuthors {
		if !slices.Contains(filteredAuthors, a) {
			filteredAuthors = append(filteredAuthors, a)
		}
	}
	for _, a := range outerAuthors {
		if !slices.Contains(filteredAuthors, a) {
			filteredAuthors = append(filteredAuthors, a)
		}
	}

	var parenContexts []string
	outsideSquareRaw := raw
	if strippedCatalog, _, ok := bangumi.StripStructuredCatalogPrefix(raw); ok {
		outsideSquareRaw = strippedCatalog
	}
	outsideSquare := gallerySquareBracketRe.ReplaceAllString(outsideSquareRaw, " ")
	outsideNoParens := strings.TrimSpace(galleryParenGroupRe.ReplaceAllString(outsideSquare, " "))
	if cjk.ExactTitleKey(outsideNoParens) != "" {
		for _, m := range galleryParenGroupRe.FindAllStringSubmatch(outsideSquare, -1) {
			inner := firstNonEmpty(m[1], m[2])
			if inner == "" || isGalleryNoiseParen(inner) {
				continue
			}
			if !slices.Contains(parenContexts, inner) {
				parenContexts = append(parenContexts, inner)
			}
		}
	}

	return galleryTitleParts{
		primaryCore:   core,
		primaryParts:  splitGalleryBilingualParts(core),
		parenContexts: parenContexts,
		authors:       titleKeys(filteredAuthors),
		rawAuthors:    filteredAuthors,
		artists:       titleKeys(innerAuthors),
		rawArtists:    innerAuthors,
	}
}

func parseGalleryTitle(raw string) (core string, authors []string) {
	parts := parseGalleryTitleParts(raw)
	return parts.primaryCore, parts.authors
}

func isGalleryAnthologyTitle(title, titleJPN string, authors []string) bool {
	if len(authors) > 0 {
		return false
	}
	for _, raw := range []string{title, titleJPN} {
		cleaned := firstNonEmpty(StripArchiveExt(raw), strings.TrimSpace(raw))
		if cleaned == "" {
			continue
		}
		outside := strings.TrimSpace(gallerySquareBracketRe.ReplaceAllString(cleaned, " "))
		if outside == "" {
			continue
		}
		if _, ok := bangumi.ExtractMagazineIssue(outside); ok {
			return true
		}
		if galleryAnthologyTitleRe.MatchString(bangumi.ToSimplified(outside)) {
			return true
		}
	}
	return false
}

func galleryParenContextMatches(plan sidecarSearchPlan, candParenKeys, candParenRaw []string, issueMatched bool) bool {
	if len(plan.parenContextKeys) == 0 {
		return false
	}
	if sharesKey(plan.parenContextKeys, candParenKeys) {
		return true
	}
	if plan.hasQueryIssue && issueMatched {
		return true
	}
	for _, qRaw := range plan.parenContextRaw {
		qKey := cjk.SearchKey(qRaw)
		if qKey == "" {
			continue
		}
		for _, cRaw := range candParenRaw {
			cKey := cjk.SearchKey(cRaw)
			if cKey == "" {
				continue
			}
			if searchKeyContainsBounded(cKey, qKey) || searchKeyContainsBounded(qKey, cKey) {
				return true
			}
		}
	}
	return false
}

func searchKeyContainsBounded(haystack, needle string) bool {
	if haystack == "" || needle == "" {
		return false
	}
	idx := strings.Index(haystack, needle)
	if idx < 0 {
		return false
	}
	if idx > 0 {
		prev := haystack[idx-1]
		if (prev >= '0' && prev <= '9') || (prev >= 'a' && prev <= 'z') {
			return false
		}
	}
	end := idx + len(needle)
	if end < len(haystack) {
		next := haystack[end]
		if (next >= '0' && next <= '9') || (next >= 'a' && next <= 'z') {
			return false
		}
	}
	return true
}

func titleKeys(values []string) []string {
	var keys []string
	for _, value := range values {
		if key := cjk.ExactTitleKey(value); key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func sharesKey(a, b []string) bool {
	for _, key := range a {
		if slices.Contains(b, key) {
			return true
		}
	}
	return false
}

func (s *SidecarStore) scoreGalleryMatches(ctx context.Context, hits map[string]SearchMatch, plan sidecarSearchPlan, dict *TagDictionary, bridgedIDs map[string]struct{}) error {
	ids := make([]int64, 0, len(hits))
	for id := range hits {
		if gid, err := strconv.ParseInt(id, 10, 64); err == nil {
			ids = append(ids, gid)
		}
	}
	// Bind the candidate IDs in one parameter to stay within SQLite's variable limit.
	batch, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := s.upstreamDB.QueryContext(ctx, `
SELECT gid, COALESCE(title,''), COALESCE(title_jpn,''), COALESCE(expunged,0),
       COALESCE(removed,0), COALESCE(replaced,0), COALESCE(root_gid,0), COALESCE(rating,0),
       trim(COALESCE(thumb,'')) <> ''
FROM gallery WHERE gid IN (SELECT value FROM json_each(?))`, string(batch))
	if err != nil {
		return err
	}
	defer rows.Close()
	loaded := make([]loadedGalleryRow, 0, len(ids))
	primaryKeys := plan.primaryCoreKeys
	if len(primaryKeys) == 0 {
		primaryKeys = plan.queryCoreKeys
	}
	queryIsChapterInMagazine := plan.isChapterInMagazine()

	for rows.Next() {
		var item loadedGalleryRow
		var expunged, removed, replaced int
		if err := rows.Scan(&item.g.gid, &item.title, &item.titleJPN, &expunged, &removed, &replaced, &item.g.rootGID, &item.g.rating, &item.g.hasCover); err != nil {
			return err
		}
		g := &item.g
		g.active = expunged == 0 && removed == 0 && replaced == 0
		titleParts := parseGalleryTitleParts(item.title)
		jpnParts := parseGalleryTitleParts(item.titleJPN)
		g.chinese = galleryHasChineseMarker(item.title, item.titleJPN) || galleryCoreHasHan(titleParts.primaryCore) || galleryCoreHasHan(jpnParts.primaryCore)
		primaryAll := append(slices.Clone(titleParts.primaryParts), jpnParts.primaryParts...)
		item.titleCores = primaryAll
		g.cores = collectCoreKeys(primaryAll...)
		item.candParenRaw = append(slices.Clone(titleParts.parenContexts), jpnParts.parenContexts...)
		g.parenContexts = collectCoreKeys(item.candParenRaw...)
		g.issues = collectMagazineIssues(item.title, item.titleJPN)
		g.issueMatched, g.issueConflict = evaluateIssueRelation(plan.queryIssue, plan.hasQueryIssue, g.issues)
		g.parenContextMatched = galleryParenContextMatches(plan, g.parenContexts, item.candParenRaw, g.issueMatched)
		g.authors = titleKeys(append(slices.Clone(titleParts.authors), jpnParts.authors...))
		g.artists = titleKeys(append(slices.Clone(titleParts.artists), jpnParts.artists...))
		item.candAuthorRaw = mergeUniqueStrings(titleParts.rawAuthors, jpnParts.rawAuthors)
		item.candArtistRaw = mergeUniqueStrings(titleParts.rawArtists, jpnParts.rawArtists)
		g.rawAuthors = item.candAuthorRaw
		g.rawArtists = item.candArtistRaw
		candMods := extractReleaseModifiers(item.title, item.titleJPN)
		g.modifierMatched, g.modifierExtra = compareModifiers(plan.queryMods, candMods)

		item.id = strconv.FormatInt(g.gid, 10)
		item.rawTitleKey, item.rawAltKey = cjk.ExactTitleKey(item.title), cjk.ExactTitleKey(item.titleJPN)
		g.exactRaw = !g.issueConflict && ((item.rawTitleKey != "" && plan.exactRawKeys[item.rawTitleKey]) || (item.rawAltKey != "" && plan.exactRawKeys[item.rawAltKey]))
		item.primaryHit = sharesKey(primaryKeys, g.cores)
		item.parenOnlyHit = queryIsChapterInMagazine && !item.primaryHit && !g.exactRaw &&
			(sharesKey(plan.parenContextKeys, g.cores) || g.parenContextMatched)
		item.prelimScore = hits[item.id].Score
		loaded = append(loaded, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	// Use cached gid_tid + tag table presence probed once at OpenSidecarStore and
	// batch-check anthology tags, artist counts, and artist:/group:/parody:/character:
	// tags for Top <= 120 candidates (zero sqlite_master re-probing per search).
	anthologyByGID := make(map[int64]bool)
	tagEntitiesByGID := make(map[int64]galleryTagEntities)
	if len(loaded) > 0 && s.hasGalleryTagTables {
		const maxAnthologyProbe = 120
		probeIdx := make([]int, len(loaded))
		for i := range loaded {
			probeIdx[i] = i
		}
		if len(probeIdx) > maxAnthologyProbe {
			slices.SortFunc(probeIdx, func(a, b int) int {
				la, lb := loaded[a], loaded[b]
				rank := func(r loadedGalleryRow) int {
					switch {
					case r.g.exactRaw:
						return 5
					case r.primaryHit:
						return 4
					case len(bridgedIDs) > 0:
						if _, ok := bridgedIDs[r.id]; ok {
							return 3
						}
					}
					if r.parenOnlyHit {
						return 2
					}
					return 1
				}
				if ra, rb := rank(la), rank(lb); ra != rb {
					return rb - ra
				}
				if la.prelimScore != lb.prelimScore {
					if la.prelimScore > lb.prelimScore {
						return -1
					}
					return 1
				}
				if la.g.rating != lb.g.rating {
					if la.g.rating > lb.g.rating {
						return -1
					}
					return 1
				}
				if lb.g.gid > la.g.gid {
					return 1
				}
				if lb.g.gid < la.g.gid {
					return -1
				}
				return 0
			})
			probeIdx = probeIdx[:maxAnthologyProbe]
		}
		probeGIDs := make([]int64, len(probeIdx))
		for i, idx := range probeIdx {
			probeGIDs[i] = loaded[idx].g.gid
		}
		if tagBatch, mErr := json.Marshal(probeGIDs); mErr == nil {
			tagRows, qErr := s.upstreamDB.QueryContext(ctx, `
SELECT gt.gid,
       MAX(CASE WHEN lower(trim(t.name)) IN ('other:anthology','other:compilation','other:magazine') THEN 1 ELSE 0 END),
       SUM(CASE WHEN lower(trim(t.name)) LIKE 'artist:%' THEN 1 ELSE 0 END),
       COALESCE(group_concat(CASE WHEN lower(trim(t.name)) LIKE 'artist:%' OR lower(trim(t.name)) LIKE 'group:%' OR lower(trim(t.name)) LIKE 'parody:%' OR lower(trim(t.name)) LIKE 'character:%' THEN trim(t.name) END, char(31)), '')
FROM gid_tid gt
JOIN tag t ON t.id = gt.tid
WHERE gt.gid IN (SELECT value FROM json_each(?))
GROUP BY gt.gid`, string(tagBatch))
			if qErr != nil {
				return qErr
			}
			defer tagRows.Close()
			for tagRows.Next() {
				var gid int64
				var hasAnthTag, artistCnt int
				var entityTagsRaw string
				if sErr := tagRows.Scan(&gid, &hasAnthTag, &artistCnt, &entityTagsRaw); sErr != nil {
					return sErr
				}
				if hasAnthTag != 0 || artistCnt >= 4 {
					anthologyByGID[gid] = true
				}
				if entityTagsRaw != "" {
					if ent := parseGalleryTagEntities(entityTagsRaw); ent.hasAny() {
						tagEntitiesByGID[gid] = ent
					}
				}
			}
			if rErr := tagRows.Err(); rErr != nil {
				return rErr
			}
			_ = tagRows.Close()
		}
	}

	for i := range loaded {
		item := &loaded[i]
		g := &item.g
		g.isAnthology = anthologyByGID[g.gid] || isGalleryAnthologyTitle(item.title, item.titleJPN, g.authors)
		evaluateGalleryAuthorMatch(plan, g, item.primaryHit, item.candAuthorRaw, item.candArtistRaw, tagEntitiesByGID[g.gid], dict)

		hit := hits[item.id]
		switch {
		case g.issueConflict:
			g.tier = matchTierIssueConflict
			best := bestFuzzyScore(plan, item.rawTitleKey, item.rawAltKey, g.cores)
			if best <= 0 {
				best = 0.25
			}
			hit.Score = min(best, 0.45)
			hit.MatchType = "fts"
		case g.exactRaw:
			g.tier = matchTierExactRaw
			hit.Score = 1.0
			hit.MatchType = "exact"
		case item.primaryHit:
			switch {
			case g.authorMatched:
				hit.Score = 0.99
			case g.authorConflict:
				hit.Score = 0.90
			default:
				hit.Score = 0.96
			}
			switch {
			case g.authorConflict:
				g.tier = matchTierFuzzy
			case g.issueMatched:
				g.tier = matchTierCoreIssueExact
			default:
				g.tier = matchTierCoreExact
			}
			hit.MatchType = "core"
		case item.parenOnlyHit || (queryIsChapterInMagazine && g.isAnthology):
			g.tier = matchTierFuzzy
			best := bestFuzzyScore(plan, item.rawTitleKey, item.rawAltKey, g.cores)
			if best <= 0 {
				best = 0.25
			}
			capScore := 0.55
			if g.isAnthology {
				capScore = 0.45
			}
			hit.Score = min(best, capScore)
			hit.MatchType = "fts"
		default:
			g.tier = matchTierFuzzy
			best := bestFuzzyScore(plan, item.rawTitleKey, item.rawAltKey, g.cores)
			if best <= 0 {
				best = 0.25
			}
			if g.authorConflict && best > 0.90 {
				best = 0.90
			}
			hit.Score = best
			hit.MatchType = "fts"
		}
		if !g.active {
			hit.Score = max(0, hit.Score-0.01)
		}
		hit.tier = g.tier
		hit.issueConflict = g.issueConflict
		gCopy := *g
		hit.gallery = &gCopy
		hits[item.id] = hit
	}
	applyGalleryCrossLingualRerank(plan, dict, loaded, tagEntitiesByGID, bridgedIDs, queryIsChapterInMagazine, hits)
	return nil
}

func appendUniqueFold(dst []string, val string) []string {
	for _, existing := range dst {
		if strings.EqualFold(existing, val) {
			return dst
		}
	}
	return append(dst, val)
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	for _, v := range a {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, v := range b {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

type authorScript uint8

const (
	scriptUnknown authorScript = 0
	scriptLatin   authorScript = 1 << iota
	scriptKana
	scriptHan
	scriptHangul
)

func detectAuthorScript(s string) authorScript {
	var mask authorScript
	for _, r := range s {
		switch {
		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			mask |= scriptLatin
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			mask |= scriptKana
		case unicode.Is(unicode.Han, r):
			mask |= scriptHan
		case unicode.Is(unicode.Hangul, r):
			mask |= scriptHangul
		}
	}
	return mask
}

// authorsAreDirectlyComparable reports whether any (q, c) pair belongs to the same script
// family (where literal mismatch proves distinct creators) or a deterministic Kana<->Latin
// phonetic transliteration pair.
func authorsAreDirectlyComparable(a, b []string) bool {
	for _, x := range a {
		sx := detectAuthorScript(x)
		if sx == scriptUnknown {
			continue
		}
		for _, y := range b {
			sy := detectAuthorScript(y)
			if sy == scriptUnknown {
				continue
			}
			if (sx & sy) != 0 {
				return true
			}
			if (sx == scriptKana && sy == scriptLatin) || (sx == scriptLatin && sy == scriptKana) {
				return true
			}
		}
	}
	return false
}

func collectAuthorPhoneticVariants(raw string) [][]string {
	var out [][]string
	add := func(toks []string) {
		if len(toks) < 2 {
			return
		}
		for _, prev := range out {
			if slices.Equal(prev, toks) {
				return
			}
		}
		out = append(out, toks)
	}
	add(bangumi.PhoneticSkeletonTokens(raw, false))
	if (detectAuthorScript(raw) & scriptHan) != 0 {
		add(bangumi.PhoneticSkeletonTokens(raw, true))
		add(bangumi.PhoneticSkeletonTokensJP(raw, false))
		add(bangumi.PhoneticSkeletonTokensJP(raw, true))
	}
	return out
}

// phoneticAuthorMatches checks cross-script phonetic equivalence across Mandarin,
// Cantonese, and PHON v3 Japanese On/Kun readings with strict anti-false-positive gates:
//   - >= 4 effective syllables on both sides: multiset F1 >= 0.80
//   - 2..3 effective syllables: exact syllable skeleton equality
func phoneticAuthorMatches(a, b string) bool {
	varsA := collectAuthorPhoneticVariants(a)
	varsB := collectAuthorPhoneticVariants(b)
	if len(varsA) == 0 || len(varsB) == 0 {
		return false
	}
	for _, sa := range varsA {
		for _, sb := range varsB {
			if slices.Equal(sa, sb) {
				return true
			}
			if min(len(sa), len(sb)) >= 4 && multisetBagF1(countTokenBag(sa), len(sa), countTokenBag(sb), len(sb)) >= 0.80 {
				return true
			}
		}
	}
	return false
}

func hasCrossScriptPhoneticAuthorMatch(queryRaw, candRaw []string) bool {
	for _, q := range queryRaw {
		qs := detectAuthorScript(q)
		if qs == scriptUnknown {
			continue
		}
		for _, c := range candRaw {
			cs := detectAuthorScript(c)
			if cs == scriptUnknown || (qs&cs) != 0 {
				continue
			}
			if phoneticAuthorMatches(q, c) {
				return true
			}
		}
	}
	return false
}

func evaluateGalleryAuthorMatch(
	plan sidecarSearchPlan,
	g *galleryMatch,
	primaryHit bool,
	candAuthorRaw, candArtistRaw []string,
	tagEntities galleryTagEntities,
	dict *TagDictionary,
) {
	candKeys := g.authors
	candRaw := candAuthorRaw
	candArtistKeys := g.artists
	if !g.isAnthology && len(tagEntities.allCreators) > 0 {
		tagAllKeys := titleKeys(tagEntities.allCreators)
		candKeys = mergeUniqueStrings(candKeys, tagAllKeys)
		candRaw = mergeUniqueStrings(candRaw, tagEntities.allCreators)
		g.authors = candKeys
		g.rawAuthors = candRaw
		if len(tagEntities.artists) > 0 {
			candArtistKeys = mergeUniqueStrings(candArtistKeys, titleKeys(tagEntities.artists))
			candArtistRaw = mergeUniqueStrings(candArtistRaw, tagEntities.artists)
			g.artists = candArtistKeys
			g.rawArtists = candArtistRaw
		}
	}

	if len(plan.authorKeys) == 0 || len(candKeys) == 0 {
		g.authorMatched = false
		g.authorConflict = false
		return
	}

	queryRaw := plan.authorRaw
	if len(queryRaw) == 0 {
		queryRaw = plan.authorKeys
	}
	queryArtistRaw := plan.artistRaw
	if len(queryArtistRaw) == 0 {
		queryArtistRaw = plan.artistKeys
	}

	var dictSig galleryDictAuthorSignals
	if dict != nil && !g.isAnthology {
		dictSig = evaluateGalleryDictAuthorSignals(plan, queryRaw, queryArtistRaw, candKeys, candRaw, candArtistKeys, candArtistRaw, tagEntities, dict)
	}

	// Specific inner artist guard: when BOTH sides specify explicit individual artists
	// (e.g. "[Shared Circle (Artist One)]" vs "[Shared Circle (Artist Two)]"), verify
	// those artists directly so a shared outer circle cannot mask distinct artists.
	if len(plan.artistKeys) > 0 && len(candArtistKeys) > 0 {
		artistLiteral := sharesKey(plan.artistKeys, candArtistKeys)
		artistPhonetic := !artistLiteral && !dictSig.artistMatched && hasCrossScriptPhoneticAuthorMatch(queryArtistRaw, candArtistRaw)
		if artistLiteral || dictSig.artistMatched || artistPhonetic {
			g.authorMatched = true
			g.authorConflict = false
			return
		}
		if dictSig.artistConflict || authorsAreDirectlyComparable(queryArtistRaw, candArtistRaw) {
			g.authorMatched = false
			g.authorConflict = true
			return
		}
	}

	if sharesKey(plan.authorKeys, candKeys) || dictSig.authorMatched {
		g.authorMatched = true
		g.authorConflict = false
		return
	}

	if hasCrossScriptPhoneticAuthorMatch(queryRaw, candRaw) {
		g.authorMatched = true
		g.authorConflict = false
		return
	}

	g.authorMatched = false
	g.authorConflict = true
}

func galleryCoreHasHan(core string) bool {
	if strings.ContainsAny(core, "|｜") {
		return slices.ContainsFunc(strings.FieldsFunc(core, func(r rune) bool { return r == '|' || r == '｜' }), hanWithoutKana)
	}
	return hanWithoutKana(core)
}

func compareGalleryVersions(a, b *galleryMatch) int {
	switch {
	case a.active != b.active:
		if a.active {
			return -1
		}
		return 1
	case a.parodyConflict != b.parodyConflict:
		if !a.parodyConflict {
			return -1
		}
		return 1
	case a.parenContextMatched != b.parenContextMatched:
		if a.parenContextMatched {
			return -1
		}
		return 1
	case a.modifierMatched != b.modifierMatched:
		if a.modifierMatched > b.modifierMatched {
			return -1
		}
		return 1
	case a.modifierExtra != b.modifierExtra:
		if a.modifierExtra < b.modifierExtra {
			return -1
		}
		return 1
	case a.authorMatched != b.authorMatched:
		if a.authorMatched {
			return -1
		}
		return 1
	case a.crossLingualBoost != b.crossLingualBoost:
		if a.crossLingualBoost > b.crossLingualBoost {
			return -1
		}
		return 1
	case a.chinese != b.chinese:
		if a.chinese {
			return -1
		}
		return 1
	case a.rating > b.rating:
		return -1
	case a.rating < b.rating:
		return 1
	case a.gid > b.gid:
		return -1
	case a.gid < b.gid:
		return 1
	default:
		return 0
	}
}

// GetEntry loads the complete metadata record for entryID from the read-only upstream SQLite DB.
func (s *SidecarStore) GetEntry(ctx context.Context, entryID string) (*Entry, error) {
	if s == nil || s.upstreamDB == nil {
		return nil, errors.New("upstream database is not configured")
	}
	if s.schema == SchemaKomgaSQLiteV1 {
		info, err := DetectKomgaSchema(ctx, s.upstreamDB)
		if err != nil {
			return nil, err
		}
		ks, err := readKomgaSeries(ctx, s.upstreamDB, info, strings.TrimSpace(entryID), false, false)
		if err != nil {
			return nil, err
		}
		entry := komgaSeriesToEntry(s.sourceID, ks)
		entry.HasCoverBlob, err = hasKomgaSeriesCover(ctx, s.upstreamDB, info, ks.KomgaSeriesID)
		if err != nil {
			return nil, err
		}
		return entry, nil
	}
	return getEntryFromUpstream(ctx, s.upstreamDB, s.sourceID, s.schema, entryID)
}

func komgaSeriesToEntry(sourceID string, ks *KomgaSeriesEntry) *Entry {
	if ks == nil {
		return nil
	}
	title := strings.TrimSpace(ks.Title)
	if title == "" {
		title = strings.TrimSpace(ks.Name)
	}
	var titleAlt string
	if name := strings.TrimSpace(ks.Name); name != "" && !strings.EqualFold(name, title) {
		titleAlt = name
	} else if len(ks.AlternateTitles) > 0 {
		titleAlt = strings.TrimSpace(ks.AlternateTitles[0].Title)
	}
	authors := make([]string, 0, len(ks.Authors))
	for _, a := range ks.Authors {
		if name := strings.TrimSpace(a.Name); name != "" {
			authors = append(authors, name)
		}
	}
	authors = dedupeStrings(authors)
	links := make([]OpenLink, 0, len(ks.Links))
	for _, l := range ks.Links {
		if strings.TrimSpace(l.URL) != "" {
			links = append(links, OpenLink(l))
		}
	}

	cat := ""
	if len(ks.Genres) > 0 {
		cat = strings.Join(ks.Genres, ", ")
	}
	rawFields := map[string]any{
		"komgaSeriesId": ks.KomgaSeriesID,
		"oneShot":       ks.OneShot,
		"defaultTitle":  ks.DefaultTitle,
		"defaultStatus": ks.DefaultStatus,
	}
	if ks.Name != "" {
		rawFields["name"] = ks.Name
	}
	if ks.URL != "" {
		rawFields["url"] = ks.URL
	}
	if len(ks.Genres) > 0 {
		rawFields["genres"] = ks.Genres
	}
	if len(ks.AlternateTitles) > 0 {
		rawFields["alternateTitles"] = ks.AlternateTitles
	}
	if len(ks.Authors) > 0 {
		rawFields["detailedAuthors"] = ks.Authors
	}
	return &Entry{
		SourceID:         sourceID,
		EntryID:          ks.KomgaSeriesID,
		Title:            title,
		TitleAlt:         titleAlt,
		Authors:          authors,
		Category:         cat,
		Tags:             dedupeStrings(ks.Tags),
		Summary:          strings.TrimSpace(ks.Summary),
		IsNSFW:           ks.NSFW,
		Status:           strings.TrimSpace(ks.Status),
		TitleSort:        strings.TrimSpace(ks.TitleSort),
		Publisher:        strings.TrimSpace(ks.Publisher),
		Language:         strings.TrimSpace(ks.Language),
		ReleaseDate:      strings.TrimSpace(ks.ReleaseDate),
		TotalBookCount:   ks.TotalBookCount,
		AgeRating:        ks.AgeRating,
		ReadingDirection: strings.TrimSpace(ks.ReadingDirection),
		Links:            links,
		SharingLabels:    dedupeStrings(ks.SharingLabels),
		RawFields:        rawFields,
	}
}

func buildMultiTermFTSQuery(query string) string {
	fields := strings.Fields(query)
	if len(fields) <= 1 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if p := cjk.FTSQueryPhrase(f); p != "" {
			parts = append(parts, "("+p+")")
		}
	}
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts, " AND ")
}

func scoreTitleMatch(normQuery, normTitle, normAlt string) float64 {
	if normQuery == "" {
		return 0
	}
	if normTitle == normQuery {
		return 1.0
	}
	if normAlt != "" && normAlt == normQuery {
		return 0.97
	}
	best := scoreNormalizedPair(normQuery, normTitle)
	if normAlt != "" {
		if altScore := scoreNormalizedPair(normQuery, normAlt) * 0.96; altScore > best {
			best = altScore
		}
	}
	return best
}

func scoreNormalizedPair(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1.0
	}
	lenA := utf8.RuneCountInString(a)
	lenB := utf8.RuneCountInString(b)
	ratio := float64(min(lenA, lenB)) / float64(max(lenA, lenB))
	if strings.Contains(b, a) || strings.Contains(a, b) {
		return 0.65 + 0.30*ratio
	}
	dice := runeBigramDice(a, b)
	if dice == 0 {
		return 0
	}
	return 0.25 + 0.65*dice
}

func runeBigramDice(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	if len(ra) == 1 || len(rb) == 1 {
		single, other := ra[0], rb
		if len(ra) != 1 {
			single, other = rb[0], ra
		}
		for _, r := range other {
			if r == single {
				return 2.0 / float64(len(ra)+len(rb))
			}
		}
		return 0
	}

	bgA := make(map[string]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		bgA[string(ra[i:i+2])]++
	}
	var intersection int
	for i := 0; i < len(rb)-1; i++ {
		bg := string(rb[i : i+2])
		if cnt := bgA[bg]; cnt > 0 {
			bgA[bg] = cnt - 1
			intersection++
		}
	}
	return float64(2*intersection) / float64((len(ra)-1)+(len(rb)-1))
}
