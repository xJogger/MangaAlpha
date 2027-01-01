// Cover size preset narrow enum and atomic preset/epoch/catalog revision mutations.
// INVARIANT(§1.4)

package database

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

const (
	CoverSizePresetKey       = "cover_size_preset"
	CoverPresetEpochKey      = "cover_preset_epoch"
	CoverSizePresetLegacyKey = "cover_size_preset_legacy"
	CoverSizePresetCompact   = "compact"
	CoverSizePresetHD        = "hd"
	CoverSizePresetUHD       = "uhd"

	BangumiCoverTierCommon = "common"
	BangumiCoverTierLarge  = "large"
)

type bangumiCoverTierContextKey struct{}

// WithBangumiCoverTier attaches a Bangumi cover resolution tier hint ("common" or "large")
// to ctx so internal/thumbnail can signal internal/bangumi without importing it.
func WithBangumiCoverTier(ctx context.Context, tier string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.EqualFold(strings.TrimSpace(tier), BangumiCoverTierLarge) {
		return context.WithValue(ctx, bangumiCoverTierContextKey{}, BangumiCoverTierLarge)
	}
	return context.WithValue(ctx, bangumiCoverTierContextKey{}, BangumiCoverTierCommon)
}

// BangumiCoverTierFromContext returns the Bangumi cover tier hint from ctx, defaulting to "common".
func BangumiCoverTierFromContext(ctx context.Context) string {
	if ctx == nil {
		return BangumiCoverTierCommon
	}
	if tier, ok := ctx.Value(bangumiCoverTierContextKey{}).(string); ok && tier == BangumiCoverTierLarge {
		return BangumiCoverTierLarge
	}
	return BangumiCoverTierCommon
}

var ErrInvalidCoverSizePreset = errors.New("cover_size_preset must be compact, hd, or uhd")

// NormalizeCoverSizePreset normalizes raw to the narrow cover size preset enum,
// defaulting any empty or unknown value to CoverSizePresetHD ("hd").
func NormalizeCoverSizePreset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CoverSizePresetCompact:
		return CoverSizePresetCompact
	case CoverSizePresetUHD:
		return CoverSizePresetUHD
	default:
		return CoverSizePresetHD
	}
}

// IsValidCoverSizePreset reports whether raw is an explicitly allowed cover size preset.
func IsValidCoverSizePreset(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CoverSizePresetCompact, CoverSizePresetHD, CoverSizePresetUHD:
		return true
	default:
		return false
	}
}

// ParseCoverPresetEpoch parses a non-negative base-10 epoch counter, defaulting to 0.
func ParseCoverPresetEpoch(raw string) uint64 {
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// IsCoverSizePresetLegacy reports whether rawEpoch denotes the one-time legacy 400px
// upgrade transition state (epoch == 0). Once epoch >= 1, it is always false.
func IsCoverSizePresetLegacy(rawEpoch string) bool {
	return ParseCoverPresetEpoch(rawEpoch) == 0
}

// CoverSizePresetLegacy reports whether the store is still in the legacy 400px
// compatibility transition state (cover_preset_epoch == 0).
func (s *Store) CoverSizePresetLegacy(ctx context.Context) (bool, error) {
	epoch, err := s.CoverPresetEpoch(ctx)
	if err != nil {
		return false, err
	}
	return epoch == 0, nil
}

// EnsureFreshCoverSizePreset initializes cover_size_preset="hd" and cover_preset_epoch="1"
// on a brand-new empty installation (books == 0, no cover preset/epoch settings yet, and no
// legacy flat covers on disk) so new installs start directly in true 600px mode without ever
// showing the legacy 400px transition state. Upgraded databases with existing books or flat
// covers remain at epoch 0 until an administrator explicitly saves a preset.
// hasLegacyFlatCovers is invoked lazily ONLY after O(1) SQLite point checks confirm both
// settings and books are absent so initialized or upgraded stores perform zero startup disk I/O.
func (s *Store) EnsureFreshCoverSizePreset(ctx context.Context, hasLegacyFlatCovers func() bool) (bool, error) {
	if s == nil || s.db == nil {
		return false, nil
	}
	var existingSettings int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM settings WHERE key IN (?, ?)`,
		CoverSizePresetKey, CoverPresetEpochKey,
	).Scan(&existingSettings); err != nil {
		return false, err
	}
	if existingSettings > 0 {
		return false, nil
	}
	var hasBooks bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM books LIMIT 1)`).Scan(&hasBooks); err != nil {
		return false, err
	}
	if hasBooks {
		return false, nil
	}
	if hasLegacyFlatCovers != nil && hasLegacyFlatCovers() {
		return false, nil
	}

	now := nowText()
	var initialized bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var cnt int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM settings WHERE key IN (?, ?)`,
			CoverSizePresetKey, CoverPresetEpochKey,
		).Scan(&cnt); err != nil {
			return err
		}
		if cnt > 0 {
			return nil
		}
		var booksExist bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM books LIMIT 1)`).Scan(&booksExist); err != nil {
			return err
		}
		if booksExist {
			return nil
		}
		if err := upsertSetting(ctx, tx, CoverSizePresetKey, CoverSizePresetHD, now); err != nil {
			return err
		}
		if err := upsertSetting(ctx, tx, CoverPresetEpochKey, "1", now); err != nil {
			return err
		}
		initialized = true
		return nil
	})
	return initialized, err
}

// CoverSizePreset returns the active normalized cover size preset (default "hd").
func (s *Store) CoverSizePreset(ctx context.Context) (string, error) {
	raw, err := s.GetSetting(ctx, CoverSizePresetKey)
	if errors.Is(err, sql.ErrNoRows) {
		return CoverSizePresetHD, nil
	}
	if err != nil {
		return CoverSizePresetHD, err
	}
	return NormalizeCoverSizePreset(raw), nil
}

// CoverPresetEpoch returns the monotonic cover preset change epoch (default 0).
func (s *Store) CoverPresetEpoch(ctx context.Context) (uint64, error) {
	raw, err := s.GetSetting(ctx, CoverPresetEpochKey)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return ParseCoverPresetEpoch(raw), nil
}

// SetCoverSizePreset atomically updates cover_size_preset, increments cover_preset_epoch,
// and advances shelf_revision.catalog in a single transaction whenever the effective preset
// changes OR when transitioning out of the legacy epoch==0 compatibility state (even if the
// chosen preset is "hd"). Once epoch >= 1, re-saving the same effective preset is a pure no-op.
func (s *Store) SetCoverSizePreset(ctx context.Context, preset string) (bool, uint64, error) {
	if !IsValidCoverSizePreset(preset) {
		return false, 0, ErrInvalidCoverSizePreset
	}
	normalized := NormalizeCoverSizePreset(preset)
	now := nowText()
	var (
		changed  bool
		newEpoch uint64
	)
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var rawPrev string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, CoverSizePresetKey).Scan(&rawPrev); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var rawEpoch string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, CoverPresetEpochKey).Scan(&rawEpoch); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		prevEffective := NormalizeCoverSizePreset(rawPrev)
		curEpoch := ParseCoverPresetEpoch(rawEpoch)
		if curEpoch > 0 && normalized == prevEffective {
			changed = false
			newEpoch = curEpoch
			return nil
		}
		nextEpoch := curEpoch + 1
		if err := upsertSetting(ctx, tx, CoverSizePresetKey, normalized, now); err != nil {
			return err
		}
		if err := upsertSetting(ctx, tx, CoverPresetEpochKey, strconv.FormatUint(nextEpoch, 10), now); err != nil {
			return err
		}
		if err := bumpCatalogRevisionTx(ctx, tx); err != nil {
			return err
		}
		changed = true
		newEpoch = nextEpoch
		return nil
	})
	if err != nil {
		return false, 0, err
	}
	return changed, newEpoch, nil
}
