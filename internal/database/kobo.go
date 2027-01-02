package database

// INVARIANT(§5.4)

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

const (
	KoboDeviceFormatVersionV1 = 1
	KoboDeviceFormatVersionV2 = 2
)

func koboSyncOption(options []*bool) *bool {
	if len(options) == 0 {
		return nil
	}
	return options[0]
}

type KoboDevice struct {
	ID, UserID, Name, TokenPreview   string
	TokenHash                        string `json:"-"`
	ModelID                          string
	CustomWidth, CustomHeight        int
	IsColor                          bool
	ReadingDirection, SpreadMode     string
	CropMargins                      bool
	Gamma                            float64
	AntiRainbow, UnreadOnly          bool
	Descreen                         int
	DitherMode                       string
	DetectedModel                    string
	DetectedAt                       int64
	SyncPointJSON                    string
	LastSyncAt, CreatedAt, UpdatedAt int64
	IDFormatVersion                  int
}

const koboDeviceColumns = `id,user_id,name,token_hash,token_preview,model_id,custom_width,custom_height,
is_color,reading_direction,spread_mode,crop_margins,gamma,anti_rainbow,descreen,dither_mode,unread_only,
detected_model,detected_at,sync_point_json,last_sync_at,created_at,updated_at,id_format_version`

type koboScanner interface {
	Scan(...any) error
}

func scanKoboDevice(row koboScanner) (d KoboDevice, err error) {
	err = row.Scan(&d.ID, &d.UserID, &d.Name, &d.TokenHash, &d.TokenPreview, &d.ModelID,
		&d.CustomWidth, &d.CustomHeight, &d.IsColor, &d.ReadingDirection, &d.SpreadMode,
		&d.CropMargins, &d.Gamma, &d.AntiRainbow, &d.Descreen, &d.DitherMode, &d.UnreadOnly, &d.DetectedModel,
		&d.DetectedAt, &d.SyncPointJSON, &d.LastSyncAt, &d.CreatedAt, &d.UpdatedAt, &d.IDFormatVersion)
	return
}

func (s *Store) CreateKoboDevice(ctx context.Context, name, tokenHash, tokenPreview string) (KoboDevice, error) {
	name = strings.TrimSpace(name)
	if name == "" || tokenHash == "" {
		return KoboDevice{}, errors.New("Kobo device name and token hash are required")
	}
	now := time.Now().Unix()
	return scanKoboDevice(s.db.QueryRowContext(ctx, `INSERT INTO kobo_devices
(id,user_id,name,token_hash,token_preview,id_format_version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)
RETURNING `+koboDeviceColumns, "kobo_"+id.NewTSID(), UserIDFromContext(ctx), name, tokenHash, tokenPreview, KoboDeviceFormatVersionV2, now, now))
}

func (s *Store) ListKoboDevices(ctx context.Context) ([]KoboDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+koboDeviceColumns+` FROM kobo_devices WHERE user_id=? ORDER BY id`, UserIDFromContext(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var devices []KoboDevice
	for rows.Next() {
		device, err := scanKoboDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

// ListAllKoboDevices returns all Kobo devices across all users via primary-key
// order for internal startup migration hooks.
func (s *Store) ListAllKoboDevices(ctx context.Context) ([]KoboDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+koboDeviceColumns+` FROM kobo_devices ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var devices []KoboDevice
	for rows.Next() {
		device, err := scanKoboDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

func (s *Store) KoboDeviceByID(ctx context.Context, id string) (KoboDevice, error) {
	return scanKoboDevice(s.db.QueryRowContext(ctx, `SELECT `+koboDeviceColumns+` FROM kobo_devices WHERE user_id=? AND id=?`, UserIDFromContext(ctx), id))
}

// KoboDeviceByTokenHash is the authentication lookup. Disabled users cannot sync.
func (s *Store) KoboDeviceByTokenHash(ctx context.Context, hash string) (KoboDevice, error) {
	return scanKoboDevice(s.db.QueryRowContext(ctx, `SELECT `+koboDeviceColumns+` FROM kobo_devices
WHERE token_hash=? AND EXISTS (SELECT 1 FROM users u WHERE u.id=kobo_devices.user_id AND u.enabled=1)`, hash))
}

func (s *Store) UpdateKoboDevice(ctx context.Context, d KoboDevice) (KoboDevice, error) {
	d.Name = strings.TrimSpace(d.Name)
	d.DitherMode = strings.ToLower(strings.TrimSpace(d.DitherMode))
	if d.DitherMode == "" {
		d.DitherMode = "none"
	}
	if d.Name == "" || d.CustomWidth < 0 || d.CustomHeight < 0 || d.Gamma <= 0 || math.IsNaN(d.Gamma) || math.IsInf(d.Gamma, 0) ||
		d.Descreen < 0 || d.Descreen > 100 ||
		(d.DitherMode != "none" && d.DitherMode != "floyd16" && d.DitherMode != "bayer16") {
		return KoboDevice{}, errors.New("invalid Kobo device settings")
	}
	return scanKoboDevice(s.db.QueryRowContext(ctx, `UPDATE kobo_devices SET
name=?,model_id=?,custom_width=?,custom_height=?,is_color=?,reading_direction=?,spread_mode=?,
crop_margins=?,gamma=?,anti_rainbow=?,descreen=?,dither_mode=?,unread_only=?,updated_at=? WHERE user_id=? AND id=?
RETURNING `+koboDeviceColumns, d.Name, d.ModelID, d.CustomWidth, d.CustomHeight, d.IsColor,
		d.ReadingDirection, d.SpreadMode, d.CropMargins, d.Gamma, d.AntiRainbow, d.Descreen, d.DitherMode, d.UnreadOnly,
		time.Now().Unix(), UserIDFromContext(ctx), d.ID))
}

func (s *Store) DeleteKoboDevice(ctx context.Context, id string) error {
	return koboAffected(s.db.ExecContext(ctx, `DELETE FROM kobo_devices WHERE user_id=? AND id=?`, UserIDFromContext(ctx), id))
}

// RecordKoboDetectedModel accepts an authenticated device ID.
func (s *Store) RecordKoboDetectedModel(ctx context.Context, deviceID, rawModel string) error {
	query := `UPDATE kobo_devices SET detected_model=?,detected_at=? WHERE id=?`
	args := []any{rawModel, time.Now().Unix(), deviceID}
	if scope, ok := UserScopeFromContext(ctx); ok {
		query += ` AND user_id=?`
		args = append(args, scope.UserID)
	}
	return koboAffected(s.db.ExecContext(ctx, query, args...))
}

func (s *Store) UpdateKoboDeviceSyncPoint(ctx context.Context, deviceID, syncPointJSON string, at int64) error {
	if !json.Valid([]byte(syncPointJSON)) {
		return errors.New("invalid Kobo sync point JSON")
	}
	return koboAffected(s.db.ExecContext(ctx, `UPDATE kobo_devices SET sync_point_json=?,last_sync_at=?
WHERE user_id=? AND id=? AND last_sync_at<=?`, syncPointJSON, at, UserIDFromContext(ctx), deviceID, at))
}

func koboAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

type KoboUpload struct {
	ID, UserID, TargetDeviceID                  string
	Filename, Title, Authors, Summary, Language string
	// Upload paths are relative to the managed upload root. Legacy rows may be absolute.
	FilePath, KepubPath, CoverPath              string
	SizeBytes                                   int64
	IsKepub, ConvertToKepub                     bool
	ProgressPercent                             float64
	Completed                                   bool
	ReadingStateJSON                            string
	LastReadAt, DeletedAt, CreatedAt, UpdatedAt int64
}

// DownloadPath returns the stored path for the preferred download variant.
func (u KoboUpload) DownloadPath() string {
	if u.KepubPath != "" {
		return u.KepubPath
	}
	return u.FilePath
}

const koboUploadColumns = `id,user_id,target_device_id,filename,title,authors,summary,language,
file_path,kepub_path,cover_path,size_bytes,is_kepub,convert_to_kepub,progress_percent,completed,
reading_state_json,last_read_at,deleted_at,created_at,updated_at`

func scanKoboUpload(row koboScanner) (u KoboUpload, err error) {
	err = row.Scan(&u.ID, &u.UserID, &u.TargetDeviceID, &u.Filename, &u.Title, &u.Authors,
		&u.Summary, &u.Language, &u.FilePath, &u.KepubPath, &u.CoverPath, &u.SizeBytes, &u.IsKepub,
		&u.ConvertToKepub, &u.ProgressPercent, &u.Completed, &u.ReadingStateJSON,
		&u.LastReadAt, &u.DeletedAt, &u.CreatedAt, &u.UpdatedAt)
	return
}

func (s *Store) CreateKoboUpload(ctx context.Context, u KoboUpload) (KoboUpload, error) {
	if u.ID == "" {
		u.ID = id.NewTSID()
	}
	userID := UserIDFromContext(ctx)
	now := time.Now().Unix()
	return scanKoboUpload(s.db.QueryRowContext(ctx, `INSERT INTO kobo_uploads
(id,user_id,target_device_id,filename,title,authors,summary,language,file_path,kepub_path,cover_path,
size_bytes,is_kepub,convert_to_kepub,created_at,updated_at)
SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?
WHERE ?='' OR EXISTS (SELECT 1 FROM kobo_devices WHERE user_id=? AND id=?)
RETURNING `+koboUploadColumns, u.ID, userID, u.TargetDeviceID, u.Filename, u.Title,
		u.Authors, u.Summary, u.Language, u.FilePath, u.KepubPath, u.CoverPath, u.SizeBytes,
		u.IsKepub, u.ConvertToKepub, now, now, u.TargetDeviceID, userID, u.TargetDeviceID))
}

func (s *Store) KoboUploadByID(ctx context.Context, id string) (KoboUpload, error) {
	return scanKoboUpload(s.db.QueryRowContext(ctx, `SELECT `+koboUploadColumns+` FROM kobo_uploads WHERE user_id=? AND id=?`, UserIDFromContext(ctx), id))
}

func (s *Store) ListKoboUploads(ctx context.Context) ([]KoboUpload, error) {
	return s.queryKoboUploads(ctx, `user_id=? AND deleted_at=0`, UserIDFromContext(ctx))
}

func (s *Store) ListKoboUploadsForDevice(ctx context.Context, deviceID string) ([]KoboUpload, error) {
	return s.queryKoboUploads(ctx, `user_id=? AND deleted_at=0 AND EXISTS (
SELECT 1 FROM kobo_devices d JOIN users u ON u.id=d.user_id AND u.enabled=1
WHERE d.user_id=kobo_uploads.user_id AND d.id=? AND (target_device_id='' OR target_device_id=d.id)
AND (d.unread_only=0 OR completed=0)
AND NOT EXISTS (
  SELECT 1 FROM kobo_device_dismissed_items dm
  WHERE dm.device_id=d.id AND dm.item_type='upload' AND dm.item_id=kobo_uploads.id
))`, UserIDFromContext(ctx), deviceID)
}

func (s *Store) queryKoboUploads(ctx context.Context, predicate string, args ...any) ([]KoboUpload, error) {
	//nolint:gosec // G202: predicate is an internal static SQL fragment from package callers; values are bound
	rows, err := s.db.QueryContext(ctx, `SELECT `+koboUploadColumns+` FROM kobo_uploads WHERE `+predicate+` ORDER BY created_at,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uploads []KoboUpload
	for rows.Next() {
		upload, err := scanKoboUpload(rows)
		if err != nil {
			return nil, err
		}
		uploads = append(uploads, upload)
	}
	return uploads, rows.Err()
}

func (s *Store) UserKoboUploadBytes(ctx context.Context) (int64, error) {
	var bytes int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes),0) FROM kobo_uploads WHERE user_id=? AND deleted_at=0`, UserIDFromContext(ctx)).Scan(&bytes)
	return bytes, err
}

func (s *Store) UpdateKoboUploadProgress(ctx context.Context, id string, percent float64, completed bool, state string, lastReadAt int64) (bool, error) {
	if !(percent >= 0 && percent <= 100) || lastReadAt <= 0 || !json.Valid([]byte(state)) {
		return false, errors.New("invalid Kobo reading progress")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE kobo_uploads SET progress_percent=?,completed=?,reading_state_json=?,last_read_at=?,updated_at=?
WHERE user_id=? AND id=? AND deleted_at=0 AND last_read_at<?`,
		percent, completed, state, lastReadAt, time.Now().Unix(), UserIDFromContext(ctx), id, lastReadAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

func (s *Store) SoftDeleteKoboUpload(ctx context.Context, id string) error {
	now := time.Now().Unix()
	return koboAffected(s.db.ExecContext(ctx, `UPDATE kobo_uploads SET deleted_at=?,updated_at=?
WHERE user_id=? AND id=? AND deleted_at=0`, now, now, UserIDFromContext(ctx), id))
}

// HardDeleteKoboUpload drops a soft-deleted record after all devices that saw it
// have recorded its removal. The caller owns cleanup of the associated files.
func (s *Store) HardDeleteKoboUpload(ctx context.Context, id string) error {
	return koboAffected(s.db.ExecContext(ctx, `DELETE FROM kobo_uploads WHERE user_id=? AND id=? AND deleted_at>0
AND NOT EXISTS (SELECT 1 FROM kobo_devices d JOIN kobo_device_entitlements e ON e.device_id=d.id
WHERE d.user_id=kobo_uploads.user_id AND e.item_type='upload' AND e.item_id=kobo_uploads.id AND e.is_removed=0)`, UserIDFromContext(ctx), id))
}

type KoboEntitlement struct {
	DeviceID, ItemType, ItemID, Revision string
	IsRemoved                            bool
	UpdatedAt                            int64
}

type KoboItemAlias struct {
	AliasID  string
	ItemType string
	ItemID   string
}

// KoboAliasID returns a deterministic, FAT32-safe ID with no colons so Kobo
// devices can store `.kobo/kepub/<aliasID>` safely. Canonical 13-character
// uppercase TSIDs are returned verbatim (0 rows in kobo_item_aliases); legacy
// IDs continue using their deterministic 32-character lowercase hex hash.
func KoboAliasID(itemType, itemID string) string {
	if id.IsCanonicalTSID(itemID) {
		return itemID
	}
	sum := sha256.Sum256([]byte("kobo-v2:" + itemType + ":" + itemID))
	return hex.EncodeToString(sum[:16])
}

// EnsureKoboItemAliases lazily registers deterministic short alias IDs for the
// given legacy items without scanning the catalog upfront. Canonical 13-char
// TSIDs are skipped (0 rows written). Existing aliases are kept intact and
// never cleared on device sync point resets.
func (s *Store) EnsureKoboItemAliases(ctx context.Context, items []KoboItemAlias) error {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	normalized := make([]KoboItemAlias, 0, len(items))
	for _, item := range items {
		if (item.ItemType != "comic" && item.ItemType != "upload") || item.ItemID == "" {
			continue
		}
		if id.IsCanonicalTSID(item.ItemID) {
			continue
		}
		alias := item.AliasID
		if alias == "" {
			alias = KoboAliasID(item.ItemType, item.ItemID)
		}
		if _, dup := seen[alias]; dup {
			continue
		}
		seen[alias] = struct{}{}
		normalized = append(normalized, KoboItemAlias{
			AliasID:  alias,
			ItemType: item.ItemType,
			ItemID:   item.ItemID,
		})
	}
	if len(normalized) == 0 {
		return nil
	}

	// Fast read check to avoid opening a write transaction when all aliases already exist.
	const chunkSize = 500
	existing := make(map[string]struct{}, len(normalized))
	for start := 0; start < len(normalized); start += chunkSize {
		end := min(start+chunkSize, len(normalized))
		ids := make([]string, 0, end-start)
		for _, item := range normalized[start:end] {
			ids = append(ids, item.AliasID)
		}
		rawIDs, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, `SELECT alias_id FROM kobo_item_aliases WHERE alias_id IN (SELECT value FROM json_each(?))`, string(rawIDs))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				existing[id] = struct{}{}
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}

	var missing []KoboItemAlias
	for _, item := range normalized {
		if _, ok := existing[item.AliasID]; !ok {
			missing = append(missing, item)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	now := time.Now().Unix()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO kobo_item_aliases(alias_id,item_type,item_id,created_at) VALUES(?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, item := range missing {
			if _, err := stmt.ExecContext(ctx, item.AliasID, item.ItemType, item.ItemID, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) LookupKoboItemAlias(ctx context.Context, aliasID string) (itemType, itemID string, found bool, err error) {
	if aliasID == "" {
		return "", "", false, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT item_type,item_id FROM kobo_item_aliases WHERE alias_id=?`, aliasID).Scan(&itemType, &itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return itemType, itemID, true, nil
}

func (s *Store) KoboComicPageMaps(ctx context.Context, cacheKeys []string) (map[string][]int, error) {
	keys, err := json.Marshal(cacheKeys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT cache_key,page_map_json FROM kobo_comic_page_maps
WHERE cache_key IN (SELECT value FROM json_each(?))`, string(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	maps := make(map[string][]int)
	for rows.Next() {
		var key string
		var data []byte
		if err := rows.Scan(&key, &data); err != nil {
			return maps, err
		}
		var pages []int
		if json.Unmarshal(data, &pages) == nil {
			maps[key] = pages
		}
	}
	return maps, rows.Err()
}

func (s *Store) SaveKoboComicPageMap(ctx context.Context, cacheKey, bookID string, pages []int) error {
	data, err := json.Marshal(pages)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO kobo_comic_page_maps(cache_key,book_id,page_map_json,updated_at)
VALUES(?,?,?,?) ON CONFLICT(cache_key) DO UPDATE SET page_map_json=excluded.page_map_json,updated_at=excluded.updated_at`,
		cacheKey, bookID, string(data), time.Now().Unix())
	return err
}

// ListKoboComicPageMapCacheKeysByBookIDs batch-loads (book_id -> []cache_key)
// rows from kobo_comic_page_maps via idx_kobo_comic_page_maps_book (zero table scan)
// for startup book-version cache migration on devices without committed entitlements yet.
func (s *Store) ListKoboComicPageMapCacheKeysByBookIDs(ctx context.Context, bookIDs []string) (map[string][]string, error) {
	unique := cleanStringSliceCaseSensitive(bookIDs)
	if s == nil || s.db == nil || len(unique) == 0 {
		return nil, nil
	}
	var hasAny int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_comic_page_maps LIMIT 1)`).Scan(&hasAny); err != nil {
		return nil, err
	}
	if hasAny == 0 {
		return nil, nil
	}
	out := make(map[string][]string)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT book_id, cache_key
FROM kobo_comic_page_maps
WHERE book_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid, cacheKey string
				if err := rows.Scan(&bid, &cacheKey); err != nil {
					return err
				}
				out[bid] = append(out[bid], cacheKey)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) ListKoboEntitlements(ctx context.Context, deviceID string) ([]KoboEntitlement, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.device_id,e.item_type,e.item_id,e.revision,e.is_removed,e.updated_at
FROM kobo_device_entitlements e JOIN kobo_devices d ON d.id=e.device_id
WHERE d.user_id=? AND d.id=? ORDER BY e.item_type,e.item_id`, UserIDFromContext(ctx), deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []KoboEntitlement
	for rows.Next() {
		var e KoboEntitlement
		if err := rows.Scan(&e.DeviceID, &e.ItemType, &e.ItemID, &e.Revision, &e.IsRemoved, &e.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ListKoboComicEntitlementsForDevice returns all comic entitlements for deviceID
// via the composite primary-key prefix (device_id, item_type) for internal startup
// migration hooks.
func (s *Store) ListKoboComicEntitlementsForDevice(ctx context.Context, deviceID string) ([]KoboEntitlement, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id,item_type,item_id,revision,is_removed,updated_at
FROM kobo_device_entitlements
WHERE device_id=? AND item_type='comic'
ORDER BY item_id ASC`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []KoboEntitlement
	for rows.Next() {
		var e KoboEntitlement
		if err := rows.Scan(&e.DeviceID, &e.ItemType, &e.ItemID, &e.Revision, &e.IsRemoved, &e.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// BooksByIDsRaw batch-loads raw Book records by primary key without UserScope,
// NSFW, or library-enabled filtering for internal startup migration hooks.
func (s *Store) BooksByIDsRaw(ctx context.Context, ids []string) (map[string]Book, error) {
	out := make(map[string]Book, len(ids))
	unique := cleanStringSliceCaseSensitive(ids)
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		query := ExpandInPlaceholders(`
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.id IN (?...)`, len(args))
		items, err := func() ([]Book, error) {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			return scanBookRows(rows)
		}()
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			out[item.ID] = item
		}
	}
	return out, nil
}

// CommitKoboSync atomically records the delivered delta and advances its sync
// point. Concurrent syncs based on an older point must rebuild their delta.
func (s *Store) CommitKoboSync(ctx context.Context, deviceID, previousPoint, nextPoint string, at int64, changes []KoboEntitlement, resetExisting bool, pendingRemovals ...string) error {
	return s.CommitKoboSyncWithFormatVersion(ctx, deviceID, previousPoint, nextPoint, at, changes, resetExisting, 0, pendingRemovals...)
}

// CommitKoboSyncWithFormatVersion commits a sync checkpoint and optionally
// updates kobo_devices.id_format_version atomically within the same transaction.
// Resetting device entitlements never clears kobo_item_aliases.
func (s *Store) CommitKoboSyncWithFormatVersion(ctx context.Context, deviceID, previousPoint, nextPoint string, at int64, changes []KoboEntitlement, resetExisting bool, idFormatVersion int, pendingRemovals ...string) error {
	if previousPoint == nextPoint || !json.Valid([]byte(nextPoint)) {
		return errors.New("invalid next Kobo sync point")
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if idFormatVersion > 0 {
		err = koboAffected(tx.ExecContext(ctx, `UPDATE kobo_devices SET sync_point_json=?,last_sync_at=?,id_format_version=?
WHERE user_id=? AND id=? AND sync_point_json=? AND last_sync_at<=?`,
			nextPoint, at, idFormatVersion, UserIDFromContext(ctx), deviceID, previousPoint, at))
	} else {
		err = koboAffected(tx.ExecContext(ctx, `UPDATE kobo_devices SET sync_point_json=?,last_sync_at=?
WHERE user_id=? AND id=? AND sync_point_json=? AND last_sync_at<=?`,
			nextPoint, at, UserIDFromContext(ctx), deviceID, previousPoint, at))
	}
	if err != nil {
		return err
	}
	if resetExisting {
		// Keep any removals beyond the first page visible to the next diff.
		keep, err := json.Marshal(pendingRemovals)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kobo_device_entitlements WHERE device_id=?
AND (item_type || ':' || item_id) NOT IN (SELECT value FROM json_each(?) WHERE type='text')`,
			deviceID, string(keep)); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at)
VALUES(?,?,?,?,?,?) ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
revision=excluded.revision,is_removed=excluded.is_removed,updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range changes {
		if e.ItemID == "" || (e.DeviceID != "" && e.DeviceID != deviceID) {
			return errors.New("invalid Kobo entitlement")
		}
		if _, err := stmt.ExecContext(ctx, deviceID, e.ItemType, e.ItemID, e.Revision, e.IsRemoved, at); err != nil {
			return err
		}
	}
	return mtx.Commit()
}

// ListKoboSyncedBooksByUser returns only current, opted-in catalog metadata.
// A scoped caller can query only its own user. Background callers pass the
// device owner's ID explicitly. No archive is opened.
func (s *Store) ListKoboSyncedBooksByUser(ctx context.Context, userID string) ([]Book, error) {
	return s.listKoboSyncedBooks(ctx, userID, "", "", false, false)
}

func (s *Store) ListKoboSyncedBooksForDevice(ctx context.Context, deviceID string) ([]Book, error) {
	if deviceID == "" {
		return nil, sql.ErrNoRows
	}
	return s.listKoboSyncedBooks(ctx, UserIDFromContext(ctx), deviceID, "", false, false)
}

// ListKoboSyncedBooksOrderedForDevice returns synced books for a device ordered by
// user curation priority: readlists first (priority_rank=0, r.id ASC, rb.position ASC), then
// collections (priority_rank=1, c.id ASC, cs.position ASC, b.effective_number_sort ASC, b.id ASC).
// Each book is bound to its single highest-priority (priority_rank, list_id, list_pos)
// tuple via ROW_NUMBER() so multiple lists never interleave or cross-pair list_id/list_pos.
// No archive bytes are read.
func (s *Store) ListKoboSyncedBooksOrderedForDevice(ctx context.Context, deviceID string) ([]Book, error) {
	if deviceID == "" {
		return nil, sql.ErrNoRows
	}
	return s.listKoboSyncedBooks(ctx, UserIDFromContext(ctx), deviceID, "", true, false)
}

// ListKoboSyncedUnreadBooksOrderedForDevice returns unread synced books for a device
// in the same curation priority order as ListKoboSyncedBooksOrderedForDevice, pushing
// the unread filter (NOT EXISTS completed=1) into SQL even when device.unread_only=0
// so background sliding-window preconversion never materializes thousands of read books.
// No archive bytes are read.
func (s *Store) ListKoboSyncedUnreadBooksOrderedForDevice(ctx context.Context, deviceID string) ([]Book, error) {
	if deviceID == "" {
		return nil, sql.ErrNoRows
	}
	return s.listKoboSyncedBooks(ctx, UserIDFromContext(ctx), deviceID, "", true, true)
}

func (s *Store) listKoboSyncedBooks(ctx context.Context, userID, deviceID, bookID string, ordered, forceUnreadOnly bool) ([]Book, error) {
	scope, scoped := UserScopeFromContext(ctx)
	if scoped && scope.UserID != userID {
		return nil, sql.ErrNoRows
	}
	var query string
	var args []any
	if ordered {
		query = `WITH opted_raw AS (
SELECT rb.book_id AS id, 0 AS priority_rank, r.id AS list_id, rb.position AS list_pos
FROM readlists r JOIN readlist_books rb ON rb.readlist_id=r.id
WHERE r.user_id=? AND r.kobo_sync=1`
		args = append(args, userID)
		if bookID != "" {
			query += ` AND rb.book_id=?`
			args = append(args, bookID)
		}
		if forceUnreadOnly {
			query += ` AND NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=rb.book_id AND p.completed=1)`
			args = append(args, userID)
		}
		query += `
UNION ALL
SELECT b.id AS id, 1 AS priority_rank, c.id AS list_id, cs.position AS list_pos
FROM collections c JOIN collection_series cs ON cs.collection_id=c.id
JOIN books b ON b.series_id=cs.series_id
WHERE c.user_id=? AND c.kobo_sync=1`
		args = append(args, userID)
		if bookID != "" {
			query += ` AND b.id=?`
			args = append(args, bookID)
		}
		if forceUnreadOnly {
			query += ` AND NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id AND p.completed=1)`
			args = append(args, userID)
		}
		query += `
),
opted_ranked AS (
SELECT id, priority_rank, list_id, list_pos,
  ROW_NUMBER() OVER (
    PARTITION BY id
    ORDER BY priority_rank ASC, list_id ASC, list_pos ASC, id ASC
  ) AS rn
FROM opted_raw
),
opted_books AS (
SELECT id, priority_rank, list_id, list_pos
FROM opted_ranked
WHERE rn=1
)`
	} else {
		query = `WITH opted_books AS (
SELECT b.id FROM collections c JOIN collection_series cs ON cs.collection_id=c.id
JOIN books b ON b.series_id=cs.series_id WHERE c.user_id=? AND c.kobo_sync=1`
		args = append(args, userID)
		if bookID != "" {
			query += ` AND b.id=?`
			args = append(args, bookID)
		}
		if forceUnreadOnly {
			query += ` AND NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id AND p.completed=1)`
			args = append(args, userID)
		}
		query += `
UNION
SELECT rb.book_id FROM readlists r JOIN readlist_books rb ON rb.readlist_id=r.id
WHERE r.user_id=? AND r.kobo_sync=1`
		args = append(args, userID)
		if bookID != "" {
			query += ` AND rb.book_id=?`
			args = append(args, bookID)
		}
		if forceUnreadOnly {
			query += ` AND NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=rb.book_id AND p.completed=1)`
			args = append(args, userID)
		}
		query += `
)`
	}
	query += `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,COALESCE(z.page_count,0),
b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM opted_books o JOIN books b ON b.id=o.id
JOIN libraries l ON l.id=b.library_id AND l.enabled=1
JOIN users u ON u.id=? AND u.enabled=1
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
AND NOT EXISTS (SELECT 1 FROM user_hidden_libraries h WHERE h.user_id=u.id AND h.library_id=l.id)
AND (u.role='admin' OR lower(trim(coalesce(l.provider_type,'')))<>'remote_ma')
AND (u.all_libraries=1 OR u.role='admin' OR EXISTS (
  SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id))
AND (u.show_nsfw=1 AND (u.allow_nsfw=1 OR u.role='admin') OR NOT EXISTS (
  SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1))
AND NOT (
  lower(trim(b.name)) LIKE '%.epub'
  AND lower(trim(coalesce(l.provider_type,''))) IN ('remote_ma','suwayomi')
)`
	args = append(args, userID)
	if scoped && !scope.EffectiveShowNSFW() {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1)`
	}
	if deviceID != "" {
		if forceUnreadOnly {
			query += ` AND EXISTS (SELECT 1 FROM kobo_devices d WHERE d.id=? AND d.user_id=u.id)`
		} else {
			query += ` AND EXISTS (SELECT 1 FROM kobo_devices d WHERE d.id=? AND d.user_id=u.id
AND (d.unread_only=0 OR NOT EXISTS (
  SELECT 1 FROM book_read_progress p WHERE p.user_id=u.id AND p.book_id=b.id AND p.completed=1)))`
		}
		args = append(args, deviceID)
		query += ` AND NOT EXISTS (
  SELECT 1 FROM kobo_device_dismissed_items dm
  WHERE dm.device_id=? AND dm.item_type='comic' AND dm.item_id=b.id)`
		args = append(args, deviceID)
	}
	orderClause := ` ORDER BY b.id`
	if ordered {
		orderClause = ` ORDER BY o.priority_rank ASC,
  o.list_id ASC,
  o.list_pos ASC,
  b.effective_number_sort ASC,
  b.name COLLATE NOCASE ASC,
  b.id ASC`
	}
	rows, err := s.db.QueryContext(ctx, query+orderClause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	books, err := scanBookRows(rows)
	if scoped {
		out := books[:0]
		for _, b := range books {
			if scope.DisplaysLibrary(b.LibraryID) {
				out = append(out, b)
			}
		}
		books = out
	}
	return books, err
}

func (s *Store) KoboSyncedBookForDevice(ctx context.Context, deviceID, bookID string) (Book, error) {
	if deviceID == "" || bookID == "" {
		return Book{}, sql.ErrNoRows
	}
	books, err := s.listKoboSyncedBooks(ctx, UserIDFromContext(ctx), deviceID, bookID, false, false)
	if err != nil {
		return Book{}, err
	}
	if len(books) == 0 {
		return Book{}, sql.ErrNoRows
	}
	return books[0], nil
}

// KoboBookDisplayTitle holds lightweight human-readable titles for Kobo queue display.
type KoboBookDisplayTitle struct {
	BookTitle    string
	SeriesTitle  string
	DisplayTitle string
}

// KoboBookDisplayTitleByID resolves a single book's display title and series title
// via primary-key lookups without touching zip_indexes or archive bytes.
func (s *Store) KoboBookDisplayTitleByID(ctx context.Context, bookID string) (KoboBookDisplayTitle, error) {
	bookID = strings.TrimSpace(bookID)
	if bookID == "" {
		return KoboBookDisplayTitle{}, sql.ErrNoRows
	}
	var bookName, bookMetaTitle, seriesName, seriesMetaTitle string
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(b.name,''), COALESCE(bm.title,''), COALESCE(s.name,''), COALESCE(sm.title,'')
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id=b.id
LEFT JOIN series s ON s.id=b.series_id
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE b.id=?`, bookID).Scan(&bookName, &bookMetaTitle, &seriesName, &seriesMetaTitle)
	if err != nil {
		return KoboBookDisplayTitle{}, err
	}
	bookTitle := strings.TrimSpace(bookMetaTitle)
	if bookTitle == "" {
		bookTitle = strings.TrimSpace(bookName)
	}
	seriesTitle := strings.TrimSpace(seriesMetaTitle)
	if seriesTitle == "" {
		seriesTitle = strings.TrimSpace(seriesName)
	}
	displayTitle := bookTitle
	switch {
	case seriesTitle != "" && bookTitle != "":
		if strings.EqualFold(seriesTitle, bookTitle) {
			displayTitle = bookTitle
		} else {
			displayTitle = seriesTitle + " · " + bookTitle
		}
	case seriesTitle != "":
		displayTitle = seriesTitle
	}
	return KoboBookDisplayTitle{
		BookTitle:    bookTitle,
		SeriesTitle:  seriesTitle,
		DisplayTitle: displayTitle,
	}, nil
}

// LatestArchivePasswordUpdatedAt returns the latest archive_passwords.updated_at
// timestamp via idx_archive_passwords_updated (O(1) index seek), or zero time if empty.
func (s *Store) LatestArchivePasswordUpdatedAt(ctx context.Context) (time.Time, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM archive_passwords ORDER BY updated_at DESC LIMIT 1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	parsed, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if parseErr != nil {
		parsed, parseErr = time.Parse(time.RFC3339, strings.TrimSpace(raw))
		if parseErr != nil {
			return time.Time{}, nil
		}
	}
	return parsed.UTC(), nil
}

// KoboSeriesMeta holds series-level display metadata surfaced to Kobo clients
// without touching any comic archive bytes.
type KoboSeriesMeta struct {
	SeriesID string
	Title    string
	Authors  []string
	Summary  string
	Language string
}

// KoboSeriesMetaByIDs batch-loads series display titles, deduplicated authors,
// summaries, and languages for the requested series IDs via chunked IN queries.
func (s *Store) KoboSeriesMetaByIDs(ctx context.Context, seriesIDs []string) (map[string]KoboSeriesMeta, error) {
	out := make(map[string]KoboSeriesMeta)
	unique := cleanStringSliceCaseSensitive(seriesIDs)
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		query := ExpandInPlaceholders(`SELECT s.id,s.name,COALESCE(sm.title,''),COALESCE(sm.authors_json,'[]'),COALESCE(sm.summary,''),COALESCE(sm.language,'')
FROM series s LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.id IN (?...)`, len(chunk))
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var seriesID, seriesName, metaTitle, authorsJSON, summary, language string
				if err := rows.Scan(&seriesID, &seriesName, &metaTitle, &authorsJSON, &summary, &language); err != nil {
					return err
				}
				title := strings.TrimSpace(metaTitle)
				if title == "" {
					title = strings.TrimSpace(seriesName)
				}
				var parsedAuthors []Author
				_ = json.Unmarshal([]byte(authorsJSON), &parsedAuthors)
				var authors []string
				if len(parsedAuthors) > 0 {
					seen := make(map[string]struct{}, len(parsedAuthors))
					authors = make([]string, 0, len(parsedAuthors))
					for _, a := range parsedAuthors {
						name := strings.TrimSpace(a.Name)
						if name == "" {
							continue
						}
						if _, dup := seen[name]; dup {
							continue
						}
						seen[name] = struct{}{}
						authors = append(authors, name)
					}
				}
				out[seriesID] = KoboSeriesMeta{
					SeriesID: seriesID,
					Title:    title,
					Authors:  authors,
					Summary:  strings.TrimSpace(summary),
					Language: strings.TrimSpace(language),
				}
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// KoboDismissedItemRef identifies a dismissed comic or upload item for a Kobo device.
type KoboDismissedItemRef struct {
	ItemType string `json:"itemType"`
	ItemID   string `json:"itemId"`
}

// KoboDismissedItem describes an effective dismissed item shown in account management.
type KoboDismissedItem struct {
	ItemType    string `json:"itemType"`
	ItemID      string `json:"itemId"`
	Title       string `json:"title"`
	SeriesTitle string `json:"seriesTitle"`
	DismissedAt int64  `json:"dismissedAt"`
}

func normalizeKoboDismissedRefs(items []KoboDismissedItemRef) []KoboDismissedItemRef {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[KoboDismissedItemRef]struct{}, len(items))
	out := make([]KoboDismissedItemRef, 0, len(items))
	for _, item := range items {
		item.ItemType = strings.TrimSpace(item.ItemType)
		item.ItemID = strings.TrimSpace(item.ItemID)
		if (item.ItemType != "comic" && item.ItemType != "upload") || item.ItemID == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// ResolveKoboDeletableComic resolves a comic book ID that a Kobo device is attempting
// to delete from the device. Unlike BookByID, it bypasses libraries.enabled=1, user
// show_nsfw, and personal HiddenLibraries so deleting a book while a library is
// temporarily disabled/hidden or NSFW view is toggled off still records a dismissal and
// prevents zombie resurrection on future syncs.
//
// Fail-closed authorization requires either:
//  1. (scope.AllowsLibrary(targetLibID) && (!isNSFW || scope.AllowNSFW)), OR
//  2. (deviceID, 'comic', targetBookID) (or mapped rawBookID) already exists in
//     kobo_device_entitlements for this user's device.
func (s *Store) ResolveKoboDeletableComic(ctx context.Context, deviceID, rawBookID string) (string, error) {
	deviceID = strings.TrimSpace(deviceID)
	rawBookID = strings.TrimSpace(rawBookID)
	if deviceID == "" || rawBookID == "" {
		return "", sql.ErrNoRows
	}
	userID := UserIDFromContext(ctx)
	scope, scoped := UserScopeFromContext(ctx)
	if scoped && scope.UserID != userID {
		return "", sql.ErrNoRows
	}

	var devExists bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM kobo_devices WHERE id=? AND user_id=?)`,
		deviceID, userID,
	).Scan(&devExists); err != nil {
		return "", err
	}
	if !devExists {
		return "", sql.ErrNoRows
	}

	var (
		targetBookID   string
		targetLibID    string
		targetProvider string
		isNSFW         int
		isMember       int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT b.id, b.library_id, coalesce(l.provider_type,''),
       COALESCE((SELECT sm.is_nsfw FROM series_metadata sm WHERE sm.series_id=b.series_id), 0),
       EXISTS(SELECT 1 FROM union_layers ul WHERE ul.member_library_id=b.library_id)
FROM books b
LEFT JOIN libraries l ON l.id=b.library_id
WHERE b.id=?`, rawBookID).Scan(&targetBookID, &targetLibID, &targetProvider, &isNSFW, &isMember)
	if errors.Is(err, sql.ErrNoRows) {
		if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "books", "idx_books_short_id", rawBookID); rErr == nil && resolved != rawBookID {
			rawBookID = resolved
			err = s.db.QueryRowContext(ctx, `
SELECT b.id, b.library_id, coalesce(l.provider_type,''),
       COALESCE((SELECT sm.is_nsfw FROM series_metadata sm WHERE sm.series_id=b.series_id), 0),
       EXISTS(SELECT 1 FROM union_layers ul WHERE ul.member_library_id=b.library_id)
FROM books b
LEFT JOIN libraries l ON l.id=b.library_id
WHERE b.id=?`, rawBookID).Scan(&targetBookID, &targetLibID, &targetProvider, &isNSFW, &isMember)
		}
	}
	if err != nil {
		return "", err
	}

	// Physical member libraries are hidden behind their owning union library on Kobo sync.
	// Map via union_book_sources without requiring the union library to be enabled=1.
	if isMember != 0 {
		var unionBookID, unionLibID, unionProvider string
		var unionNSFW int
		uErr := s.db.QueryRowContext(ctx, `
SELECT ub.id, ub.library_id, coalesce(ul.provider_type,''),
       COALESCE((SELECT sm.is_nsfw FROM series_metadata sm WHERE sm.series_id=ub.series_id), 0)
FROM union_book_sources ubs
JOIN books ub ON ub.id=ubs.union_book_id
LEFT JOIN libraries ul ON ul.id=ub.library_id
WHERE ubs.source_book_id=?
ORDER BY ub.id ASC
LIMIT 1`, rawBookID).Scan(&unionBookID, &unionLibID, &unionProvider, &unionNSFW)
		if uErr == nil && unionBookID != "" {
			targetBookID = unionBookID
			targetLibID = unionLibID
			targetProvider = unionProvider
			isNSFW = unionNSFW
		} else if uErr != nil && !errors.Is(uErr, sql.ErrNoRows) {
			return "", uErr
		}
	}

	if !scoped || (scope.AllowsLibraryWithProvider(targetLibID, targetProvider) && (isNSFW == 0 || scope.AllowNSFW)) {
		return targetBookID, nil
	}

	var entitled bool
	err = s.db.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM kobo_device_entitlements e
  WHERE e.device_id=? AND e.item_type='comic' AND (e.item_id=? OR e.item_id=?)
)`, deviceID, targetBookID, rawBookID).Scan(&entitled)
	if err != nil {
		return "", err
	}
	if entitled {
		return targetBookID, nil
	}
	return "", sql.ErrNoRows
}

// DismissKoboDeviceItems records per-device removals initiated from a Kobo e-reader
// without mutating kobo_device_entitlements so CommitKoboSyncWithFormatVersion stays
// the single sync writer.
func (s *Store) DismissKoboDeviceItems(ctx context.Context, deviceID string, items []KoboDismissedItemRef) (int, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return 0, sql.ErrNoRows
	}
	userID := UserIDFromContext(ctx)
	if scope, scoped := UserScopeFromContext(ctx); scoped && scope.UserID != userID {
		return 0, sql.ErrNoRows
	}
	normalized := normalizeKoboDismissedRefs(items)
	written := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_devices WHERE id=? AND user_id=?)`, deviceID, userID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return sql.ErrNoRows
		}
		if len(normalized) == 0 {
			return nil
		}
		now := time.Now().Unix()
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
VALUES(?,?,?,?)
ON CONFLICT(device_id,item_type,item_id) DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, item := range normalized {
			res, err := stmt.ExecContext(ctx, deviceID, item.ItemType, item.ItemID, now)
			if err != nil {
				return err
			}
			if affected, _ := res.RowsAffected(); affected > 0 {
				written++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// RestoreKoboDeviceDismissedItems deletes dismissed rows for deviceID (all visible rows
// when restoreAll is true, or the specified visible items otherwise) and atomically marks
// any matching non-removed kobo_device_entitlements row is_removed=1 so a device that
// lost network after DELETE still receives a fresh NewEntitlement on its next incremental sync.
func (s *Store) RestoreKoboDeviceDismissedItems(ctx context.Context, deviceID string, restoreAll bool, items []KoboDismissedItemRef) (int, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return 0, sql.ErrNoRows
	}
	userID := UserIDFromContext(ctx)
	scope, scoped := UserScopeFromContext(ctx)
	if scoped && scope.UserID != userID {
		return 0, sql.ErrNoRows
	}
	requested := normalizeKoboDismissedRefs(items)
	if !restoreAll && len(requested) == 0 {
		return 0, nil
	}

	restoredCount := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_devices WHERE id=? AND user_id=?)`, deviceID, userID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return sql.ErrNoRows
		}

		rows, err := tx.QueryContext(ctx, `
SELECT dm.item_type, dm.item_id,
       COALESCE(b.id,''), COALESCE(b.library_id,''),
       CASE WHEN b.id IS NOT NULL
             AND l.enabled=1
             AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
             AND NOT EXISTS (SELECT 1 FROM user_hidden_libraries h WHERE h.user_id=u.id AND h.library_id=l.id)
             AND (u.role='admin' OR lower(trim(coalesce(l.provider_type,'')))<>'remote_ma')
             AND (u.all_libraries=1 OR u.role='admin' OR EXISTS (
               SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id))
             AND (u.show_nsfw=1 AND (u.allow_nsfw=1 OR u.role='admin') OR COALESCE(sm.is_nsfw,0)=0)
            THEN 1 ELSE 0 END AS comic_visible,
       COALESCE(sm.is_nsfw,0) AS comic_nsfw,
       CASE WHEN ku.id IS NOT NULL AND ku.deleted_at=0
             AND (ku.target_device_id='' OR ku.target_device_id=d.id)
            THEN 1 ELSE 0 END AS upload_visible
FROM kobo_device_dismissed_items dm
JOIN kobo_devices d ON d.id=dm.device_id AND d.user_id=?
JOIN users u ON u.id=d.user_id AND u.enabled=1
LEFT JOIN books b ON dm.item_type='comic' AND b.id=dm.item_id
LEFT JOIN libraries l ON l.id=b.library_id
LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
LEFT JOIN kobo_uploads ku ON dm.item_type='upload' AND ku.id=dm.item_id AND ku.user_id=d.user_id
WHERE dm.device_id=?`, userID, deviceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var visible, orphans []KoboDismissedItemRef
		visibleSet := make(map[KoboDismissedItemRef]struct{})
		for rows.Next() {
			var ref KoboDismissedItemRef
			var bookID, libID string
			var comicVisible, comicNSFW, uploadVisible int
			if err := rows.Scan(&ref.ItemType, &ref.ItemID, &bookID, &libID, &comicVisible, &comicNSFW, &uploadVisible); err != nil {
				return err
			}
			switch ref.ItemType {
			case "comic":
				if bookID == "" {
					orphans = append(orphans, ref)
					continue
				}
				if comicVisible == 1 && (!scoped || (scope.DisplaysLibrary(libID) && (scope.EffectiveShowNSFW() || comicNSFW == 0))) {
					visible = append(visible, ref)
					visibleSet[ref] = struct{}{}
				}
			case "upload":
				if uploadVisible == 1 {
					visible = append(visible, ref)
					visibleSet[ref] = struct{}{}
				} else {
					orphans = append(orphans, ref)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()

		var toDelete []KoboDismissedItemRef
		if restoreAll {
			toDelete = make([]KoboDismissedItemRef, 0, len(visible)+len(orphans))
			toDelete = append(toDelete, visible...)
			toDelete = append(toDelete, orphans...)
			restoredCount = len(visible)
		} else {
			toDelete = make([]KoboDismissedItemRef, 0, len(requested))
			for _, ref := range requested {
				if _, ok := visibleSet[ref]; ok {
					toDelete = append(toDelete, ref)
					restoredCount++
				}
			}
		}
		if len(toDelete) == 0 {
			return nil
		}

		delStmt, err := tx.PrepareContext(ctx, `DELETE FROM kobo_device_dismissed_items WHERE device_id=? AND item_type=? AND item_id=?`)
		if err != nil {
			return err
		}
		defer delStmt.Close()
		updStmt, err := tx.PrepareContext(ctx, `UPDATE kobo_device_entitlements SET is_removed=1 WHERE device_id=? AND item_type=? AND item_id=? AND is_removed=0`)
		if err != nil {
			return err
		}
		defer updStmt.Close()
		for _, ref := range toDelete {
			if _, err := delStmt.ExecContext(ctx, deviceID, ref.ItemType, ref.ItemID); err != nil {
				return err
			}
			if _, err := updStmt.ExecContext(ctx, deviceID, ref.ItemType, ref.ItemID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return restoredCount, nil
}

// KoboDeviceDismissedCounts returns the effective dismissed count for every Kobo device
// belonging to userID in a single batch query (zero N+1, filtering deleted/hidden/unauthorized items).
func (s *Store) KoboDeviceDismissedCounts(ctx context.Context, userID string) (map[string]int, error) {
	if userID == "" {
		userID = UserIDFromContext(ctx)
	}
	scope, scoped := UserScopeFromContext(ctx)
	if scoped && scope.UserID != userID {
		return nil, sql.ErrNoRows
	}
	comicQuery := `
SELECT dm.device_id, b.library_id, COUNT(*)
FROM kobo_devices d
JOIN users u ON u.id=d.user_id AND u.enabled=1
JOIN kobo_device_dismissed_items dm ON dm.device_id=d.id AND dm.item_type='comic'
JOIN books b ON b.id=dm.item_id
JOIN libraries l ON l.id=b.library_id AND l.enabled=1
WHERE d.user_id=?
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
  AND NOT EXISTS (SELECT 1 FROM user_hidden_libraries h WHERE h.user_id=u.id AND h.library_id=l.id)
  AND (u.role='admin' OR lower(trim(coalesce(l.provider_type,'')))<>'remote_ma')
  AND (u.all_libraries=1 OR u.role='admin' OR EXISTS (
    SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id))
  AND (u.show_nsfw=1 AND (u.allow_nsfw=1 OR u.role='admin') OR NOT EXISTS (
    SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1))`
	if scoped && !scope.EffectiveShowNSFW() {
		comicQuery += `
  AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1)`
	}
	comicQuery += `
GROUP BY dm.device_id, b.library_id
UNION ALL
SELECT dm.device_id, '', COUNT(*)
FROM kobo_devices d
JOIN users u ON u.id=d.user_id AND u.enabled=1
JOIN kobo_device_dismissed_items dm ON dm.device_id=d.id AND dm.item_type='upload'
JOIN kobo_uploads ku ON ku.id=dm.item_id AND ku.user_id=d.user_id AND ku.deleted_at=0
  AND (ku.target_device_id='' OR ku.target_device_id=d.id)
WHERE d.user_id=?
GROUP BY dm.device_id`

	rows, err := s.db.QueryContext(ctx, comicQuery, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var devID, libID string
		var cnt int
		if err := rows.Scan(&devID, &libID, &cnt); err != nil {
			return nil, err
		}
		if libID != "" && scoped && !scope.DisplaysLibrary(libID) {
			continue
		}
		counts[devID] += cnt
	}
	return counts, rows.Err()
}

// ListKoboDeviceDismissedItems lists currently effective dismissed comics and uploads
// for a single Kobo device ordered by dismissed_at DESC, without reading zip_indexes or archives.
func (s *Store) ListKoboDeviceDismissedItems(ctx context.Context, userID, deviceID string) ([]KoboDismissedItem, error) {
	if userID == "" {
		userID = UserIDFromContext(ctx)
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, sql.ErrNoRows
	}
	scope, scoped := UserScopeFromContext(ctx)
	if scoped && scope.UserID != userID {
		return nil, sql.ErrNoRows
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kobo_devices WHERE id=? AND user_id=?)`, deviceID, userID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, sql.ErrNoRows
	}

	comicWhere := `
  AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
  AND NOT EXISTS (SELECT 1 FROM user_hidden_libraries h WHERE h.user_id=u.id AND h.library_id=l.id)
  AND (u.role='admin' OR lower(trim(coalesce(l.provider_type,'')))<>'remote_ma')
  AND (u.all_libraries=1 OR u.role='admin' OR EXISTS (
    SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id))
  AND (u.show_nsfw=1 AND (u.allow_nsfw=1 OR u.role='admin') OR COALESCE(sm.is_nsfw,0)=0)`
	if scoped && !scope.EffectiveShowNSFW() {
		comicWhere += ` AND COALESCE(sm.is_nsfw,0)=0`
	}

	query := `
SELECT item_type, item_id, library_id, primary_title, fallback_name, series_meta_title, series_name, dismissed_at
FROM (
  SELECT 'comic' AS item_type,
         dm.item_id AS item_id,
         b.library_id AS library_id,
         COALESCE(bm.title,'') AS primary_title,
         COALESCE(b.name,'') AS fallback_name,
         COALESCE(sm.title,'') AS series_meta_title,
         COALESCE(s.name,'') AS series_name,
         dm.dismissed_at AS dismissed_at
  FROM kobo_device_dismissed_items dm
  JOIN kobo_devices d ON d.id=dm.device_id AND d.user_id=?
  JOIN users u ON u.id=d.user_id AND u.enabled=1
  JOIN books b ON b.id=dm.item_id
  JOIN series s ON s.id=b.series_id
  JOIN libraries l ON l.id=b.library_id AND l.enabled=1
  LEFT JOIN book_metadata bm ON bm.book_id=b.id
  LEFT JOIN series_metadata sm ON sm.series_id=b.series_id
  WHERE dm.device_id=? AND dm.item_type='comic'` + comicWhere + `
  UNION ALL
  SELECT 'upload' AS item_type,
         dm.item_id AS item_id,
         '' AS library_id,
         COALESCE(ku.title,'') AS primary_title,
         COALESCE(ku.filename,'') AS fallback_name,
         '' AS series_meta_title,
         '' AS series_name,
         dm.dismissed_at AS dismissed_at
  FROM kobo_device_dismissed_items dm
  JOIN kobo_devices d ON d.id=dm.device_id AND d.user_id=?
  JOIN users u ON u.id=d.user_id AND u.enabled=1
  JOIN kobo_uploads ku ON ku.id=dm.item_id AND ku.user_id=d.user_id AND ku.deleted_at=0
    AND (ku.target_device_id='' OR ku.target_device_id=d.id)
  WHERE dm.device_id=? AND dm.item_type='upload'
)
ORDER BY dismissed_at DESC, item_type ASC, item_id ASC`

	rows, err := s.db.QueryContext(ctx, query, userID, deviceID, userID, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]KoboDismissedItem, 0)
	for rows.Next() {
		var item KoboDismissedItem
		var libID, primaryTitle, fallbackName, seriesMetaTitle, seriesName string
		if err := rows.Scan(&item.ItemType, &item.ItemID, &libID, &primaryTitle, &fallbackName, &seriesMetaTitle, &seriesName, &item.DismissedAt); err != nil {
			return nil, err
		}
		if item.ItemType == "comic" && scoped && !scope.DisplaysLibrary(libID) {
			continue
		}
		title := strings.TrimSpace(primaryTitle)
		if title == "" {
			title = strings.TrimSpace(StripArchiveExt(strings.TrimSpace(fallbackName)))
		}
		if title == "" {
			title = strings.TrimSpace(fallbackName)
		}
		seriesTitle := strings.TrimSpace(seriesMetaTitle)
		if seriesTitle == "" {
			seriesTitle = strings.TrimSpace(seriesName)
		}
		item.Title = title
		item.SeriesTitle = seriesTitle
		items = append(items, item)
	}
	return items, rows.Err()
}

// unblockKoboDismissedBooksTx removes comic dismissals across all Kobo devices owned by
// userID for the specified bookIDs and flips any corresponding non-removed entitlement
// rows to is_removed=1 so incremental syncs always deliver NewEntitlement.
func unblockKoboDismissedBooksTx(ctx context.Context, tx *sql.Tx, userID string, bookIDs []string) error {
	unique := cleanStringSliceCaseSensitive(bookIDs)
	if userID == "" || len(unique) == 0 {
		return nil
	}
	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM kobo_device_dismissed_items dm
  JOIN kobo_devices d ON d.id=dm.device_id
  WHERE d.user_id=? AND dm.item_type='comic'
)`, userID).Scan(&hasDismissed); err != nil {
		return err
	}
	if hasDismissed == 0 {
		return nil
	}
	type removedPair struct{ deviceID, itemID string }
	var removed []removedPair
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, 1+len(chunk))
		args = append(args, userID)
		for _, bid := range chunk {
			args = append(args, bid)
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`
DELETE FROM kobo_device_dismissed_items
WHERE item_type='comic'
  AND device_id IN (SELECT id FROM kobo_devices WHERE user_id=?)
  AND item_id IN (?...)
RETURNING device_id, item_id`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var pair removedPair
				if err := rows.Scan(&pair.deviceID, &pair.itemID); err != nil {
					return err
				}
				removed = append(removed, pair)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	if len(removed) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
UPDATE kobo_device_entitlements SET is_removed=1
WHERE device_id=? AND item_type='comic' AND item_id=? AND is_removed=0`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, pair := range removed {
		if _, err := stmt.ExecContext(ctx, pair.deviceID, pair.itemID); err != nil {
			return err
		}
	}
	return nil
}

// unblockKoboDismissedSeriesTx removes comic dismissals for all books belonging to
// seriesIDs across all Kobo devices owned by userID.
func unblockKoboDismissedSeriesTx(ctx context.Context, tx *sql.Tx, userID string, seriesIDs []string) error {
	unique := cleanStringSliceCaseSensitive(seriesIDs)
	if userID == "" || len(unique) == 0 {
		return nil
	}
	var hasDismissed int
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM kobo_device_dismissed_items dm
  JOIN kobo_devices d ON d.id=dm.device_id
  WHERE d.user_id=? AND dm.item_type='comic'
)`, userID).Scan(&hasDismissed); err != nil {
		return err
	}
	if hasDismissed == 0 {
		return nil
	}
	var bookIDs []string
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		if err := func() error {
			rows, err := tx.QueryContext(ctx, ExpandInPlaceholders(`SELECT id FROM books WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var bid string
				if err := rows.Scan(&bid); err != nil {
					return err
				}
				bookIDs = append(bookIDs, bid)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	return unblockKoboDismissedBooksTx(ctx, tx, userID, bookIDs)
}
