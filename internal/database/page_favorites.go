package database

// INVARIANT(§2.10)

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

const (
	// PageFavoritesMaxPageSize caps /api/v1/page-favorites pagination size (AT-16).
	PageFavoritesMaxPageSize = 100
	pageFavoritesDefaultSize = 48
	pageFavoriteCropEpsilon  = 1e-4
)

const pageFavoritesSchema = `
CREATE TABLE IF NOT EXISTS user_page_favorites (
 id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL,
 book_id TEXT,
 series_id TEXT,
 page_number INTEGER NOT NULL,
 crop_x REAL NOT NULL DEFAULT 0,
 crop_y REAL NOT NULL DEFAULT 0,
 crop_w REAL NOT NULL DEFAULT 1,
 crop_h REAL NOT NULL DEFAULT 1,
 series_title TEXT NOT NULL DEFAULT '',
 book_title TEXT NOT NULL DEFAULT '',
 book_number_label TEXT NOT NULL DEFAULT '',
 bgm_subject_id INTEGER NOT NULL DEFAULT 0,
 ext_source_id TEXT NOT NULL DEFAULT '',
 ext_entry_id TEXT NOT NULL DEFAULT '',
 original_file_name TEXT NOT NULL DEFAULT '',
 book_content_fingerprint TEXT NOT NULL DEFAULT '',
 is_nsfw INTEGER NOT NULL DEFAULT 0,
 content_sha256 TEXT NOT NULL,
 image_rel_path TEXT NOT NULL,
 thumb_rel_path TEXT NOT NULL,
 mime_type TEXT NOT NULL,
 width INTEGER NOT NULL DEFAULT 0,
 height INTEGER NOT NULL DEFAULT 0,
 byte_size INTEGER NOT NULL DEFAULT 0,
 created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_user_created ON user_page_favorites(user_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_user_book_page ON user_page_favorites(user_id, book_id, page_number);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_image_rel ON user_page_favorites(image_rel_path);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_thumb_rel ON user_page_favorites(thumb_rel_path);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_book ON user_page_favorites(book_id);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_series ON user_page_favorites(user_id, series_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_user_page_favorites_detached ON user_page_favorites(created_at DESC, id DESC) WHERE book_id IS NULL;
`

// PageFavorite represents one user-owned saved manga page copy with decoupled source metadata.
type PageFavorite struct {
	ID                     string
	UserID                 string
	BookID                 string
	SeriesID               string
	BookPublicID           string
	SeriesPublicID         string
	PageNumber             int
	CropX                  float64
	CropY                  float64
	CropW                  float64
	CropH                  float64
	SeriesTitle            string
	BookTitle              string
	BookNumberLabel        string
	BgmSubjectID           int64
	ExtSourceID            string
	ExtEntryID             string
	OriginalFileName       string
	BookContentFingerprint string
	IsNSFW                 bool
	ContentSHA256          string
	ImageRelPath           string
	ThumbRelPath           string
	MimeType               string
	Width                  int
	Height                 int
	ByteSize               int64
	SourceAvailable        bool
	CreatedAt              time.Time
}

// PageFavoriteQuery controls /api/v1/page-favorites pagination and filtering.
type PageFavoriteQuery struct {
	Page     int
	Size     int
	Search   string
	SeriesID string
}

// ClampPageFavoritesSize normalizes and caps requested gallery page size.
func ClampPageFavoritesSize(size int) int {
	if size <= 0 {
		return pageFavoritesDefaultSize
	}
	if size > PageFavoritesMaxPageSize {
		return PageFavoritesMaxPageSize
	}
	return size
}

// SetPageFavoriteAssetCleanup registers the post-commit disk cleanup callback invoked
// when DeleteUser drops global asset reference counts to zero (INVARIANT §2.10).
func (s *Store) SetPageFavoriteAssetCleanup(fn func([]string)) {
	s.coverCleanupMu.Lock()
	s.pageFavoriteCleanup = fn
	s.coverCleanupMu.Unlock()
}

func (s *Store) pageFavoriteAssetCleanup() func([]string) {
	s.coverCleanupMu.RLock()
	fn := s.pageFavoriteCleanup
	s.coverCleanupMu.RUnlock()
	return fn
}

func (s *Store) runPageFavoriteAssetCleanup(orphans []string) {
	if len(orphans) == 0 {
		return
	}
	if cleanup := s.pageFavoriteAssetCleanup(); cleanup != nil {
		cleanup(orphans)
	}
}

// ensurePageFavoritesSchema idempotently installs user_page_favorites and its own
// indexes only (< 5ms on 500k-book DBs; never scans or indexes large legacy tables).
func ensurePageFavoritesSchema(db *sql.DB) error {
	ctx := context.Background()
	var installed int
	var hasExtSource int
	if err := db.QueryRowContext(ctx, `
SELECT count(*) FROM sqlite_master
WHERE (type='table' AND name='user_page_favorites')
   OR (type='index' AND name IN (
     'idx_user_page_favorites_user_created',
     'idx_user_page_favorites_user_book_page',
     'idx_user_page_favorites_image_rel',
     'idx_user_page_favorites_thumb_rel',
     'idx_user_page_favorites_book',
     'idx_user_page_favorites_series',
     'idx_user_page_favorites_detached'
   ))`).Scan(&installed); err == nil && installed == 8 {
		if err := db.QueryRowContext(ctx,
			`SELECT count(*) FROM pragma_table_info('user_page_favorites') WHERE name='ext_source_id'`,
		).Scan(&hasExtSource); err == nil && hasExtSource == 1 {
			return nil
		}
	}
	mtx, err := beginDBTx(ctx, db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	if _, err := mtx.tx.ExecContext(ctx, pageFavoritesSchema); err != nil {
		return err
	}
	if err := addColumnIfMissingTx(mtx.tx, "user_page_favorites", "ext_source_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return mtx.Commit()
}

const pageFavoriteSelectCols = `id, user_id, coalesce(book_id,''), coalesce(series_id,''),
 page_number, crop_x, crop_y, crop_w, crop_h,
 series_title, book_title, book_number_label, bgm_subject_id, ext_source_id, ext_entry_id,
 original_file_name, book_content_fingerprint, is_nsfw,
 content_sha256, image_rel_path, thumb_rel_path, mime_type, width, height, byte_size, created_at`

func scanPageFavorite(scanner interface{ Scan(...any) error }) (PageFavorite, error) {
	var f PageFavorite
	var nsfwInt int
	var createdStr string
	err := scanner.Scan(
		&f.ID, &f.UserID, &f.BookID, &f.SeriesID,
		&f.PageNumber, &f.CropX, &f.CropY, &f.CropW, &f.CropH,
		&f.SeriesTitle, &f.BookTitle, &f.BookNumberLabel, &f.BgmSubjectID, &f.ExtSourceID, &f.ExtEntryID,
		&f.OriginalFileName, &f.BookContentFingerprint, &nsfwInt,
		&f.ContentSHA256, &f.ImageRelPath, &f.ThumbRelPath, &f.MimeType, &f.Width, &f.Height, &f.ByteSize, &createdStr,
	)
	if err != nil {
		return PageFavorite{}, err
	}
	f.IsNSFW = nsfwInt != 0
	f.CreatedAt = parseTime(createdStr)
	return f, nil
}

func cropMatches(a [4]float64, f PageFavorite) bool {
	return math.Abs(a[0]-f.CropX) <= pageFavoriteCropEpsilon &&
		math.Abs(a[1]-f.CropY) <= pageFavoriteCropEpsilon &&
		math.Abs(a[2]-f.CropW) <= pageFavoriteCropEpsilon &&
		math.Abs(a[3]-f.CropH) <= pageFavoriteCropEpsilon
}

func nullableNonEmptyString(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

// FindPageFavoriteBySlot looks up an existing favorite for the exact (user, book, page, crop) slot.
func (s *Store) FindPageFavoriteBySlot(
	ctx context.Context,
	userID, bookID string,
	pageNumber int,
	crop [4]float64,
) (PageFavorite, bool, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(bookID) == "" || pageNumber < 1 {
		return PageFavorite{}, false, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE user_id=? AND book_id=? AND page_number=?
ORDER BY created_at ASC, id ASC`, userID, bookID, pageNumber)
	if err != nil {
		return PageFavorite{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanPageFavorite(rows)
		if err != nil {
			return PageFavorite{}, false, err
		}
		if cropMatches(crop, item) {
			return item, true, nil
		}
	}
	return PageFavorite{}, false, rows.Err()
}

// ListBookPageFavorites returns the current user's saved favorites for a single book.
func (s *Store) ListBookPageFavorites(ctx context.Context, userID, bookID string) ([]PageFavorite, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(bookID) == "" {
		return []PageFavorite{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE user_id=? AND book_id=?
ORDER BY page_number ASC, created_at ASC, id ASC`, userID, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PageFavorite, 0)
	for rows.Next() {
		item, err := scanPageFavorite(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CreatePageFavorite atomically inserts a new page favorite or returns an existing
// identical (user_id, book_id, page_number, crop) entry (created=false).
func (s *Store) CreatePageFavorite(ctx context.Context, fav PageFavorite) (PageFavorite, bool, error) {
	var saved PageFavorite
	var created bool
	crop := [4]float64{fav.CropX, fav.CropY, fav.CropW, fav.CropH}
	err := RetryOnBusyDefault(ctx, func() error {
		saved = PageFavorite{}
		created = false
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			if fav.BookID != "" {
				existing, ok, err := findPageFavoriteBySlotTx(ctx, tx, fav.UserID, fav.BookID, fav.PageNumber, crop)
				if err != nil {
					return err
				}
				if ok {
					saved = existing
					created = false
					return nil
				}
			}
			now := time.Now().UTC()
			if fav.ID == "" {
				fav.ID = id.NewTSID()
			}
			if fav.CreatedAt.IsZero() {
				fav.CreatedAt = now
			}
			createdStr := fav.CreatedAt.UTC().Format(time.RFC3339Nano)
			_, err := tx.ExecContext(ctx, `
INSERT INTO user_page_favorites(
 id, user_id, book_id, series_id, page_number,
 crop_x, crop_y, crop_w, crop_h,
 series_title, book_title, book_number_label, bgm_subject_id, ext_source_id, ext_entry_id,
 original_file_name, book_content_fingerprint, is_nsfw,
 content_sha256, image_rel_path, thumb_rel_path, mime_type, width, height, byte_size, created_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				fav.ID, fav.UserID, nullableNonEmptyString(fav.BookID), nullableNonEmptyString(fav.SeriesID), fav.PageNumber,
				fav.CropX, fav.CropY, fav.CropW, fav.CropH,
				fav.SeriesTitle, fav.BookTitle, fav.BookNumberLabel, fav.BgmSubjectID, fav.ExtSourceID, fav.ExtEntryID,
				fav.OriginalFileName, fav.BookContentFingerprint, boolInt(fav.IsNSFW),
				fav.ContentSHA256, fav.ImageRelPath, fav.ThumbRelPath, fav.MimeType, fav.Width, fav.Height, fav.ByteSize, createdStr,
			)
			if err != nil {
				return err
			}
			saved = fav
			created = true
			return nil
		})
	})
	if err != nil {
		return PageFavorite{}, false, err
	}
	return saved, created, nil
}

func findPageFavoriteBySlotTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, bookID string,
	pageNumber int,
	crop [4]float64,
) (PageFavorite, bool, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE user_id=? AND book_id=? AND page_number=?
ORDER BY created_at ASC, id ASC`, userID, bookID, pageNumber)
	if err != nil {
		return PageFavorite{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanPageFavorite(rows)
		if err != nil {
			return PageFavorite{}, false, err
		}
		if cropMatches(crop, item) {
			return item, true, nil
		}
	}
	return PageFavorite{}, false, rows.Err()
}

// GetPageFavoriteByID returns a single favorite strictly owned by userID.
func (s *Store) GetPageFavoriteByID(ctx context.Context, userID, favID string) (PageFavorite, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(favID) == "" {
		return PageFavorite{}, sql.ErrNoRows
	}
	item, err := scanPageFavorite(s.db.QueryRowContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites
WHERE id=? AND user_id=?`, favID, userID))
	if err != nil {
		return PageFavorite{}, err
	}
	return item, nil
}

// HasPageFavoriteAssetRef reports whether any row in user_page_favorites references
// the given image or thumbnail relative path (fail-closed across all users).
func (s *Store) HasPageFavoriteAssetRef(ctx context.Context, imageRel, thumbRel string) (hasImg, hasThumb bool, err error) {
	if imageRel != "" {
		if err = s.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM user_page_favorites WHERE image_rel_path=?)`, imageRel,
		).Scan(&hasImg); err != nil {
			return true, true, err
		}
	}
	if thumbRel != "" {
		if err = s.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM user_page_favorites WHERE thumb_rel_path=?)`, thumbRel,
		).Scan(&hasThumb); err != nil {
			return true, true, err
		}
	}
	return hasImg, hasThumb, nil
}

// DeletePageFavoriteByID atomically deletes favID owned by userID and returns any
// image/thumb relative paths whose global reference count dropped to zero.
func (s *Store) DeletePageFavoriteByID(ctx context.Context, userID, favID string) (deleted bool, orphanImg, orphanThumb string, err error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(favID) == "" {
		return false, "", "", nil
	}
	err = RetryOnBusyDefault(ctx, func() error {
		deleted, orphanImg, orphanThumb = false, "", ""
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			var imgRel, thumbRel string
			err := tx.QueryRowContext(ctx,
				`SELECT image_rel_path, thumb_rel_path FROM user_page_favorites WHERE id=? AND user_id=?`,
				favID, userID,
			).Scan(&imgRel, &thumbRel)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM user_page_favorites WHERE id=? AND user_id=?`, favID, userID)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return nil
			}
			deleted = true
			orphanImg, orphanThumb, err = resolveOrphanPageFavoriteAssetsTx(ctx, tx, imgRel, thumbRel)
			return err
		})
	})
	return deleted, orphanImg, orphanThumb, err
}

// DeletePageFavoriteByBookPage deletes the full-page favorite matching (userID, bookID, pageNumber)
// and returns any unreferenced asset relative paths for physical disk cleanup.
func (s *Store) DeletePageFavoriteByBookPage(
	ctx context.Context,
	userID, bookID string,
	pageNumber int,
	crop [4]float64,
) (deleted bool, orphanImg, orphanThumb string, err error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(bookID) == "" || pageNumber < 1 {
		return false, "", "", nil
	}
	err = RetryOnBusyDefault(ctx, func() error {
		deleted, orphanImg, orphanThumb = false, "", ""
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			existing, ok, err := findPageFavoriteBySlotTx(ctx, tx, userID, bookID, pageNumber, crop)
			if err != nil || !ok {
				return err
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM user_page_favorites WHERE id=? AND user_id=?`, existing.ID, userID)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return nil
			}
			deleted = true
			orphanImg, orphanThumb, err = resolveOrphanPageFavoriteAssetsTx(ctx, tx, existing.ImageRelPath, existing.ThumbRelPath)
			return err
		})
	})
	return deleted, orphanImg, orphanThumb, err
}

func resolveOrphanPageFavoriteAssetsTx(ctx context.Context, tx *sql.Tx, imgRel, thumbRel string) (string, string, error) {
	var orphanImg, orphanThumb string
	if imgRel != "" {
		var stillUsed bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM user_page_favorites WHERE image_rel_path=?)`, imgRel,
		).Scan(&stillUsed); err != nil {
			return "", "", err
		}
		if !stillUsed {
			orphanImg = imgRel
		}
	}
	if thumbRel != "" {
		var stillUsed bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM user_page_favorites WHERE thumb_rel_path=?)`, thumbRel,
		).Scan(&stillUsed); err != nil {
			return "", "", err
		}
		if !stillUsed {
			orphanThumb = thumbRel
		}
	}
	return orphanImg, orphanThumb, nil
}

// ListPageFavorites returns a paginated slice of the caller's page favorites with live
// sourceAvailable / PublicID enrichment using bounded O(K) primary-key lookups.
func (s *Store) ListPageFavorites(ctx context.Context, q PageFavoriteQuery) ([]PageFavorite, int64, error) {
	userID := UserIDFromContext(ctx)
	page := max(0, q.Page)
	size := ClampPageFavoritesSize(q.Size)
	showNSFW := s.ShowNSFW(ctx)

	where := []string{"user_id=?"}
	args := []any{userID}
	if !showNSFW {
		where = append(where, `is_nsfw=0 AND (book_id IS NULL OR NOT EXISTS (
  SELECT 1 FROM books b
  LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
  LEFT JOIN book_metadata bm ON bm.book_id=b.id
  WHERE b.id=user_page_favorites.book_id AND (coalesce(sm.is_nsfw,0)=1 OR coalesce(bm.bgm_is_nsfw,0)=1)
))`)
	}
	if sid := strings.TrimSpace(q.SeriesID); sid != "" {
		resolvedSID := s.resolvePageFavoriteSeriesFilter(ctx, sid)
		where = append(where, "series_id=?")
		args = append(args, resolvedSID)
	}
	if kw := strings.TrimSpace(q.Search); kw != "" {
		escaped := escapeLikePattern(kw)
		like := "%" + escaped + "%"
		where = append(where, `(series_title LIKE ? ESCAPE '\' OR book_title LIKE ? ESCAPE '\' OR original_file_name LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	whereClause := " WHERE " + strings.Join(where, " AND ")

	var total int64
	//nolint:gosec // G202: whereClause consists strictly of static SQL predicates; all values are bound via args.
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM user_page_favorites`+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []PageFavorite{}, 0, nil
	}

	offset := clampedPageOffset(page, size)
	queryArgs := append(append([]any{}, args...), size, offset)
	//nolint:gosec // G202: whereClause consists strictly of static SQL predicates; all values are bound via queryArgs.
	rows, err := s.db.QueryContext(ctx, `
SELECT `+pageFavoriteSelectCols+`
FROM user_page_favorites`+whereClause+`
ORDER BY created_at DESC, id DESC
LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]PageFavorite, 0, size)
	for rows.Next() {
		item, err := scanPageFavorite(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.enrichPageFavoriteSources(ctx, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Store) resolvePageFavoriteSeriesFilter(ctx context.Context, rawID string) string {
	if ser, err := s.SeriesByID(ctx, rawID); err == nil && ser.ID != "" {
		return ser.ID
	}
	if resolved, err := s.resolveShortIDOnly(ctx, s.db, "series", "idx_series_short_id", rawID); err == nil && resolved != "" {
		return resolved
	}
	return rawID
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

type liveFavoriteBookInfo struct {
	bookPublicID         string
	seriesPublicID       string
	libraryID            string
	isNSFW               bool
	virtualChaptersState string
}

// enrichPageFavoriteSources resolves live sourceAvailable and PublicIDs for a single page
// of favorites via one O(K) batch lookup (0 archive/network I/O). For parsed virtual packs,
// maps parent (BookID, absPage) back to the matching (vc.ID, relPage, vc.Title).
func (s *Store) enrichPageFavoriteSources(ctx context.Context, items []PageFavorite) error {
	uniqueBookIDs := collectUniqueFavoriteBookIDs(items)
	if len(uniqueBookIDs) == 0 {
		return nil
	}
	liveMap, err := s.loadLiveFavoriteBookInfoMap(ctx, uniqueBookIDs)
	if err != nil {
		return err
	}
	parsedParentIDs := applyLiveFavoriteSources(ctx, s.ShowNSFW(ctx), items, liveMap)
	return s.mapPageFavoritesToVirtualChapters(ctx, items, parsedParentIDs)
}

func collectUniqueFavoriteBookIDs(items []PageFavorite) []string {
	unique := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item.BookID == "" {
			continue
		}
		if _, ok := seen[item.BookID]; ok {
			continue
		}
		seen[item.BookID] = struct{}{}
		unique = append(unique, item.BookID)
	}
	return unique
}

func (s *Store) loadLiveFavoriteBookInfoMap(ctx context.Context, uniqueBookIDs []string) (map[string]liveFavoriteBookInfo, error) {
	args := make([]any, len(uniqueBookIDs))
	for i, bid := range uniqueBookIDs {
		args[i] = bid
	}
	query := ExpandInPlaceholders(`
SELECT b.id, coalesce(NULLIF(b.short_id,''), b.id),
       coalesce(NULLIF(s.short_id,''), s.id),
       b.library_id,
       CASE WHEN coalesce(sm.is_nsfw,0)=1 OR coalesce(bm.bgm_is_nsfw,0)=1 THEN 1 ELSE 0 END,
       b.virtual_chapters_state
FROM books b
JOIN series s ON s.id=b.series_id
JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
LEFT JOIN book_metadata bm ON bm.book_id=b.id
WHERE b.id IN (?...)
  AND l.enabled=1
  AND NOT EXISTS (
    SELECT 1 FROM union_layers ul JOIN libraries ulib ON ulib.id=ul.union_library_id
    WHERE ul.member_library_id=l.id AND ulib.enabled=1
  )`, len(uniqueBookIDs))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	liveMap := make(map[string]liveFavoriteBookInfo, len(uniqueBookIDs))
	for rows.Next() {
		var bookID, bookPub, seriesPub, libID, vcState string
		var nsfwInt int
		if err := rows.Scan(&bookID, &bookPub, &seriesPub, &libID, &nsfwInt, &vcState); err != nil {
			return nil, err
		}
		liveMap[bookID] = liveFavoriteBookInfo{
			bookPublicID:         bookPub,
			seriesPublicID:       seriesPub,
			libraryID:            libID,
			isNSFW:               nsfwInt != 0,
			virtualChaptersState: vcState,
		}
	}
	return liveMap, rows.Err()
}

func applyLiveFavoriteSources(
	ctx context.Context,
	showNSFW bool,
	items []PageFavorite,
	liveMap map[string]liveFavoriteBookInfo,
) []string {
	scope, scoped := UserScopeFromContext(ctx)
	var parsedParentIDs []string
	seenParsed := make(map[string]struct{})
	for i := range items {
		info, ok := liveMap[items[i].BookID]
		if !ok || (scoped && !scope.AllowsLibrary(info.libraryID)) || (info.isNSFW && !showNSFW) {
			items[i].SourceAvailable = false
			continue
		}
		items[i].SourceAvailable = true
		items[i].BookPublicID = info.bookPublicID
		items[i].SeriesPublicID = info.seriesPublicID
		if NormalizeVirtualChaptersState(info.virtualChaptersState) != VirtualChaptersStateParsed {
			continue
		}
		if _, dup := seenParsed[items[i].BookID]; !dup {
			seenParsed[items[i].BookID] = struct{}{}
			parsedParentIDs = append(parsedParentIDs, items[i].BookID)
		}
	}
	return parsedParentIDs
}

type favVirtualChapterSpan struct {
	id          string
	title       string
	numberLabel string
	startPage   int
	pageCount   int
}

func (s *Store) mapPageFavoritesToVirtualChapters(ctx context.Context, items []PageFavorite, parsedParentIDs []string) error {
	if len(parsedParentIDs) == 0 {
		return nil
	}
	spansByParent, err := s.loadVirtualChapterSpansByParent(ctx, parsedParentIDs)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].SourceAvailable {
			applyVirtualChapterSpanToFavorite(&items[i], spansByParent[items[i].BookID])
		}
	}
	return nil
}

func (s *Store) loadVirtualChapterSpansByParent(ctx context.Context, parsedParentIDs []string) (map[string][]favVirtualChapterSpan, error) {
	spansByParent := make(map[string][]favVirtualChapterSpan, len(parsedParentIDs))
	for _, chunk := range chunkStrings(parsedParentIDs, sqlInChunkSize) {
		if err := s.loadVirtualChapterSpansChunk(ctx, chunk, spansByParent); err != nil {
			return nil, err
		}
	}
	return spansByParent, nil
}

func (s *Store) loadVirtualChapterSpansChunk(
	ctx context.Context,
	chunk []string,
	out map[string][]favVirtualChapterSpan,
) error {
	args := make([]any, len(chunk))
	for i, pid := range chunk {
		args[i] = pid
	}
	rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT id, parent_book_id, title, number_label, start_page, page_count
FROM book_virtual_chapters
WHERE parent_book_id IN (?...)
ORDER BY parent_book_id ASC, chapter_index ASC`, len(chunk)), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var parentID string
		var sp favVirtualChapterSpan
		if err := rows.Scan(&sp.id, &parentID, &sp.title, &sp.numberLabel, &sp.startPage, &sp.pageCount); err != nil {
			return err
		}
		out[parentID] = append(out[parentID], sp)
	}
	return rows.Err()
}

func applyVirtualChapterSpanToFavorite(item *PageFavorite, spans []favVirtualChapterSpan) {
	for _, sp := range spans {
		endPage := sp.startPage + sp.pageCount - 1
		if item.PageNumber < sp.startPage || item.PageNumber > endPage {
			continue
		}
		item.BookPublicID = sp.id
		item.PageNumber = item.PageNumber - sp.startPage + 1
		if strings.TrimSpace(sp.title) != "" {
			item.BookTitle = sp.title
		}
		if strings.TrimSpace(sp.numberLabel) != "" {
			item.BookNumberLabel = sp.numberLabel
		}
		return
	}
}

// deleteLibraryBooksWithFavoriteDetachTx detaches user_page_favorites before deleting all
// books in a removed library so favorites and disk copies always survive library deletion.
func deleteLibraryBooksWithFavoriteDetachTx(ctx context.Context, tx *sql.Tx, libraryID string) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE user_page_favorites
SET book_id=NULL, series_id=NULL
WHERE book_id IN (SELECT id FROM books WHERE library_id=?)`, libraryID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM books WHERE library_id=?`, libraryID)
	return err
}

// deleteRemovedScanBooksTx detaches user_page_favorites for books about to be pruned by
// CommitLibraryScan, then removes those stale books in the same write transaction.
func deleteRemovedScanBooksTx(ctx context.Context, tx *sql.Tx, libraryID, runID string) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE user_page_favorites
SET book_id=NULL, series_id=NULL
WHERE book_id IN (
  SELECT b.id FROM books b
  WHERE b.library_id=?
    AND NOT EXISTS (
      SELECT 1 FROM scan_books_staging t
      WHERE t.run_id=? AND t.library_id=b.library_id AND t.file_id=b.file_id
    )
)`, libraryID, runID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM books WHERE library_id=?
 AND NOT EXISTS (SELECT 1 FROM scan_books_staging t WHERE t.run_id=? AND t.library_id=books.library_id AND t.file_id=books.file_id)`,
		libraryID, runID)
	return err
}

// deleteBooksWithFavoriteDetachTx detaches user_page_favorites for bookIDs before deleting
// the books so user favorites survive scoped refreshes, remote-mount removals, and union rebuilds.
func deleteBooksWithFavoriteDetachTx(ctx context.Context, tx *sql.Tx, bookIDs []string) error {
	if len(bookIDs) == 0 {
		return nil
	}
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders(
			`UPDATE user_page_favorites SET book_id=NULL, series_id=NULL WHERE book_id IN (?...)`, len(chunk),
		), args...); err != nil {
			return err
		}
	}
	return execChunkedDelete(ctx, tx, `DELETE FROM books WHERE id IN `, bookIDs)
}

// IsPageFavoriteEffectiveNSFW checks both the saved is_nsfw snapshot and the live book/series
// NSFW flags (so marking a series NSFW after save takes effect immediately without staleness).
func (s *Store) IsPageFavoriteEffectiveNSFW(ctx context.Context, fav PageFavorite) (bool, error) {
	if fav.IsNSFW {
		return true, nil
	}
	if strings.TrimSpace(fav.BookID) == "" {
		return false, nil
	}
	var liveNSFW int
	err := s.db.QueryRowContext(ctx, `
SELECT CASE WHEN coalesce(sm.is_nsfw,0)=1 OR coalesce(bm.bgm_is_nsfw,0)=1 THEN 1 ELSE 0 END
FROM books b
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
LEFT JOIN book_metadata bm ON bm.book_id=b.id
WHERE b.id=?`, fav.BookID).Scan(&liveNSFW)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return liveNSFW != 0, nil
}

type pageFavoriteAssetPair struct {
	img   string
	thumb string
}

func queryUserPageFavoriteAssetPathsTx(ctx context.Context, tx *sql.Tx, userID string) ([]pageFavoriteAssetPair, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT image_rel_path, thumb_rel_path FROM user_page_favorites WHERE user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []pageFavoriteAssetPair
	for rows.Next() {
		var p pageFavoriteAssetPair
		if err := rows.Scan(&p.img, &p.thumb); err != nil {
			return nil, err
		}
		candidates = append(candidates, p)
	}
	return candidates, rows.Err()
}

// deleteUserPageFavoritesTx removes all user_page_favorites belonging to userID inside
// DeleteUser's transaction and returns any asset paths whose global refcount dropped to 0.
func deleteUserPageFavoritesTx(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	candidates, err := queryUserPageFavoriteAssetPathsTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_page_favorites WHERE user_id=?`, userID); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(candidates)*2)
	orphans := make([]string, 0, len(candidates)*2)
	for _, p := range candidates {
		orphanImg, orphanThumb, err := resolveOrphanPageFavoriteAssetsTx(ctx, tx, p.img, p.thumb)
		if err != nil {
			return nil, err
		}
		for _, rel := range []string{orphanImg, orphanThumb} {
			if rel == "" {
				continue
			}
			if _, ok := seen[rel]; !ok {
				seen[rel] = struct{}{}
				orphans = append(orphans, rel)
			}
		}
	}
	return orphans, nil
}
