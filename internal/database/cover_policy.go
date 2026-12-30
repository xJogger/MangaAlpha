package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const (
	DefaultCoverPolicyKey       = "default_cover_policy"
	CoverPolicyMetadataFirst    = "metadata_first"
	CoverPolicyLocalFirst       = "local_first"
	EinkServerOffloadEnabledKey = "eink_server_offload_enabled"
	AllowDownstreamMountKey     = "allow_downstream_mount"
)

var ErrInvalidCoverPolicy = errors.New("cover policy must be empty, metadata_first, or local_first")

// NormalizeDefaultCoverPolicy normalizes the global default cover policy.
// Only "local_first" resolves to CoverPolicyLocalFirst; all other values default to CoverPolicyMetadataFirst.
func NormalizeDefaultCoverPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CoverPolicyLocalFirst:
		return CoverPolicyLocalFirst
	default:
		return CoverPolicyMetadataFirst
	}
}

// NormalizeLibraryCoverPolicy normalizes a per-library cover policy override.
// Valid return values are "", CoverPolicyMetadataFirst, or CoverPolicyLocalFirst.
func NormalizeLibraryCoverPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CoverPolicyMetadataFirst:
		return CoverPolicyMetadataFirst
	case CoverPolicyLocalFirst:
		return CoverPolicyLocalFirst
	default:
		return ""
	}
}

// IsValidDefaultCoverPolicy reports whether raw is an accepted global default cover policy.
func IsValidDefaultCoverPolicy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CoverPolicyMetadataFirst, CoverPolicyLocalFirst:
		return true
	default:
		return false
	}
}

// IsValidLibraryCoverPolicy reports whether raw is an accepted per-library cover policy override.
func IsValidLibraryCoverPolicy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", CoverPolicyMetadataFirst, CoverPolicyLocalFirst:
		return true
	default:
		return false
	}
}

// EffectiveCoverPolicy resolves the active cover policy for a library:
// an explicit non-empty library policy ("metadata_first" or "local_first") takes precedence;
// otherwise an empty library policy follows NormalizeDefaultCoverPolicy(globalDefault).
func EffectiveCoverPolicy(libraryPolicy, globalDefault string) string {
	if policy := NormalizeLibraryCoverPolicy(libraryPolicy); policy != "" {
		return policy
	}
	return NormalizeDefaultCoverPolicy(globalDefault)
}

// ParseStrictBoolSetting parses only "true" or "false" (case-insensitive, trimmed).
func ParseStrictBoolSetting(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// NormalizeEinkServerOffloadEnabled normalizes the e-ink server offload switch (default true).
func NormalizeEinkServerOffloadEnabled(raw string) bool {
	if parsed, ok := ParseStrictBoolSetting(raw); ok {
		return parsed
	}
	return true
}

// NormalizeAllowDownstreamMount normalizes the upstream downstream mount gate (default false).
func NormalizeAllowDownstreamMount(raw string) bool {
	if parsed, ok := ParseStrictBoolSetting(raw); ok {
		return parsed
	}
	return false
}

// DefaultCoverPolicy returns the normalized global default cover policy.
func (s *Store) DefaultCoverPolicy(ctx context.Context) (string, error) {
	raw, err := s.GetSetting(ctx, DefaultCoverPolicyKey)
	if errors.Is(err, sql.ErrNoRows) {
		return CoverPolicyMetadataFirst, nil
	}
	if err != nil {
		return CoverPolicyMetadataFirst, err
	}
	return NormalizeDefaultCoverPolicy(raw), nil
}

// EinkServerOffloadEnabled returns whether server-side e-ink image offloading is enabled (default true).
func (s *Store) EinkServerOffloadEnabled(ctx context.Context) (bool, error) {
	raw, err := s.GetSetting(ctx, EinkServerOffloadEnabledKey)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	return NormalizeEinkServerOffloadEnabled(raw), nil
}

// AllowDownstreamMount reports whether upstream /api/v1/mount/* endpoints are enabled (default false).
func (s *Store) AllowDownstreamMount(ctx context.Context) (bool, error) {
	raw, err := s.GetSetting(ctx, AllowDownstreamMountKey)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return NormalizeAllowDownstreamMount(raw), nil
}

// EffectiveLibraryCoverPolicy resolves the active cover policy for libraryID alone
// (using only that library's own libraries.cover_policy row plus the global default,
// never penetrating into physical union member libraries).
func (s *Store) EffectiveLibraryCoverPolicy(ctx context.Context, libraryID string) (string, error) {
	var libPolicy, globalDefault string
	err := s.db.QueryRowContext(ctx, `
SELECT coalesce(l.cover_policy,''), coalesce((SELECT value FROM settings WHERE key=?),'')
FROM libraries l WHERE l.id=?`, DefaultCoverPolicyKey, libraryID).Scan(&libPolicy, &globalDefault)
	if errors.Is(err, sql.ErrNoRows) {
		return s.DefaultCoverPolicy(ctx)
	}
	if err != nil {
		return CoverPolicyMetadataFirst, err
	}
	return EffectiveCoverPolicy(libPolicy, globalDefault), nil
}

func bumpCatalogRevisionTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`)
	return err
}

func (s *Store) setDefaultCoverPolicy(ctx context.Context, value, now string) error {
	normalized := NormalizeDefaultCoverPolicy(value)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var rawPrev string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, DefaultCoverPolicyKey).Scan(&rawPrev); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		prevEffective := NormalizeDefaultCoverPolicy(rawPrev)
		if err := upsertSetting(ctx, tx, DefaultCoverPolicyKey, normalized, now); err != nil {
			return err
		}
		if normalized != prevEffective {
			return bumpCatalogRevisionTx(ctx, tx)
		}
		return nil
	})
}

// BumpCatalogRevision increments shelf_revision.catalog in a transaction so
// shelf caches and client cover cache-busters immediately observe cover policy
// or batch cover updates.
func (s *Store) BumpCatalogRevision(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return bumpCatalogRevisionTx(ctx, tx)
	})
}

// CatalogRevision returns the current monotonic shelf_revision.catalog counter
// (read-only O(1) lookup, never mutating the revision row).
func (s *Store) CatalogRevision(ctx context.Context) (int64, error) {
	var rev int64
	if err := s.db.QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	return rev, nil
}
