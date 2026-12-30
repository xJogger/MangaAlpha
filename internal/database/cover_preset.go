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
	CoverSizePresetKey     = "cover_size_preset"
	CoverPresetEpochKey    = "cover_preset_epoch"
	CoverSizePresetCompact = "compact"
	CoverSizePresetHD      = "hd"
	CoverSizePresetUHD     = "uhd"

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
// and advances shelf_revision.catalog in a single transaction only when the effective
// preset actually changes. Re-saving the same effective preset is a pure no-op (+0 epoch, +0 catalog).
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
		if normalized == prevEffective {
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
