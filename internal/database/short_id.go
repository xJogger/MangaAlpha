package database

// INVARIANT(§2.8, §2.9)

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func (s *Store) indexExistsContext(ctx context.Context, name string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name=?)`, name,
	).Scan(&exists)
	return exists != 0, err
}

func (s *Store) tableExistsContext(ctx context.Context, name string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, name,
	).Scan(&exists)
	return exists != 0, err
}

func (s *Store) maxRawTSIDInTable(ctx context.Context, table string) (string, error) {
	ok, err := s.tableExistsContext(ctx, table)
	if err != nil || !ok {
		return "", err
	}
	var maxID string
	//nolint:gosec // G202: table is an internal static allowlist literal ("kobo_uploads"|"book_virtual_chapters")
	err = s.db.QueryRowContext(ctx,
		`SELECT id FROM `+table+` WHERE id >= '0' AND id <= 'FZZZZZZZZZZZZ' AND length(id) = 13 ORDER BY id DESC LIMIT 1`,
	).Scan(&maxID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return maxID, nil
}

// SeedTSIDFloor advances the process-global TSID generator floor above the
// highest persisted 13-character TSID across all TSID-bearing tables so a
// backwards wall-clock jump after restart can never collide with existing IDs.
func (s *Store) SeedTSIDFloor(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	tables := []struct {
		table string
		index string
	}{
		{"libraries", "idx_libraries_short_id"},
		{"series", "idx_series_short_id"},
		{"books", "idx_books_short_id"},
		{"collections", "idx_collections_short_id"},
		{"readlists", "idx_readlists_short_id"},
	}
	maxIDs := make([]string, 0, len(tables)+4)
	for _, t := range tables {
		ok, err := s.indexExistsContext(ctx, t.index)
		if err != nil {
			return err
		}
		if !ok {
			// Skip when deferred startup upgrade has not yet built the partial index;
			// RunStartupUpgrade calls SeedTSIDFloor immediately after building it.
			continue
		}
		var maxShortID string
		// Partial index seek (O(log N)) requires short_id <> '' matching the index predicate.
		err = s.db.QueryRowContext(ctx,
			`SELECT short_id FROM `+t.table+` INDEXED BY `+t.index+` WHERE short_id <> '' AND length(short_id) = 13 ORDER BY short_id DESC LIMIT 1`,
		).Scan(&maxShortID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if maxShortID != "" {
			maxIDs = append(maxIDs, maxShortID)
		}
	}
	for _, rawTable := range []string{"kobo_uploads", "book_virtual_chapters"} {
		maxID, err := s.maxRawTSIDInTable(ctx, rawTable)
		if err != nil {
			return err
		}
		if maxID != "" {
			maxIDs = append(maxIDs, maxID)
		}
	}
	prefixedTables := []struct {
		table  string
		prefix string
	}{
		{"users", "u_"},
		{"kobo_devices", "kobo_"},
		{"metadata_sources", "msrc_"},
	}
	for _, pt := range prefixedTables {
		ok, err := s.tableExistsContext(ctx, pt.table)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		var maxPrefixedID string
		lo := pt.prefix + "0"
		hi := pt.prefix + "FZZZZZZZZZZZZ"
		wantLen := len(pt.prefix) + 13
		err = s.db.QueryRowContext(ctx,
			`SELECT id FROM `+pt.table+` WHERE id BETWEEN ? AND ? AND length(id) = ? ORDER BY id DESC LIMIT 1`,
			lo, hi, wantLen,
		).Scan(&maxPrefixedID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if stripped := strings.TrimPrefix(maxPrefixedID, pt.prefix); len(stripped) == 13 && stripped != maxPrefixedID {
			maxIDs = append(maxIDs, stripped)
		}
	}
	if len(maxIDs) > 0 {
		id.SeedTSIDFloorFromStrings(maxIDs...)
	}
	return nil
}

func (s *Store) resolveShortIDOnly(ctx context.Context, q catalogQuerier, table, indexName, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", sql.ErrNoRows
	}
	norm, ok := id.NormalizeIncomingTSID(trimmed)
	if !ok {
		return "", sql.ErrNoRows
	}
	var internalID string
	if !s.isStartupUpgradePending() {
		// Always pair `short_id <> ''` with `INDEXED BY idx_<table>_short_id` so SQLite uses
		// the partial unique index even without sqlite_stat1 (testsqlplan R1/R2/R3).
		err := q.QueryRowContext(ctx,
			`SELECT id FROM `+table+` INDEXED BY `+indexName+` WHERE short_id=? AND short_id <> ''`,
			norm,
		).Scan(&internalID)
		if err == nil {
			return internalID, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if norm != trimmed {
		err := q.QueryRowContext(ctx, `SELECT id FROM `+table+` WHERE id=?`, norm).Scan(&internalID)
		if err == nil {
			return internalID, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	return "", sql.ErrNoRows
}

func (s *Store) resolveEntityID(ctx context.Context, table, indexName, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", sql.ErrNoRows
	}
	var internalID string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM `+table+` WHERE id=?`, trimmed).Scan(&internalID)
	if err == nil {
		return internalID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return s.resolveShortIDOnly(ctx, s.db, table, indexName, trimmed)
}

func (s *Store) resolveEntityIDs(ctx context.Context, table, indexName string, rawIDs []string) ([]string, error) {
	if len(rawIDs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(rawIDs))
	cache := make(map[string]string, len(rawIDs))
	for _, raw := range rawIDs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		// Non-TSID strings cannot match any 13-char short_id; preserve verbatim
		// with zero extra SQL queries (either an existing internal PK or unknown
		// fail-closed token). Preserve slice length so downstream batch size
		// limits (e.g. batch-append readlists) still enforce exact input counts.
		if _, isTSID := id.NormalizeIncomingTSID(trimmed); !isTSID {
			out = append(out, trimmed)
			continue
		}
		if resolved, ok := cache[trimmed]; ok {
			out = append(out, resolved)
			continue
		}
		resolved, err := s.resolveEntityID(ctx, table, indexName, trimmed)
		if err == nil {
			cache[trimmed] = resolved
			out = append(out, resolved)
			continue
		}
		if errors.Is(err, sql.ErrNoRows) {
			cache[trimmed] = trimmed
			out = append(out, trimmed)
			continue
		}
		return nil, err
	}
	return out, nil
}

// ResolveLibraryID resolves either an internal primary key or a 13-char TSID
// (case-insensitive) to the library's internal primary key.
func (s *Store) ResolveLibraryID(ctx context.Context, raw string) (string, error) {
	return s.resolveEntityID(ctx, "libraries", "idx_libraries_short_id", raw)
}

// ResolveLibraryIDs resolves a slice of external/internal library IDs to
// internal primary keys. Unknown IDs are preserved verbatim (never dropped) so
// downstream UserScope / intersectLibraryIDs filters always fail closed.
func (s *Store) ResolveLibraryIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	return s.resolveEntityIDs(ctx, "libraries", "idx_libraries_short_id", rawIDs)
}

// ResolveSeriesID resolves an internal series ID or 13-char TSID to the
// series's internal primary key.
func (s *Store) ResolveSeriesID(ctx context.Context, raw string) (string, error) {
	return s.resolveEntityID(ctx, "series", "idx_series_short_id", raw)
}

// ResolveSeriesIDs resolves a slice of external/internal series IDs to internal
// primary keys, preserving unknown IDs verbatim (fail-closed).
func (s *Store) ResolveSeriesIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	return s.resolveEntityIDs(ctx, "series", "idx_series_short_id", rawIDs)
}

// ResolveBookID resolves an internal book ID or 13-char TSID to the book's
// internal primary key.
func (s *Store) ResolveBookID(ctx context.Context, raw string) (string, error) {
	return s.resolveEntityID(ctx, "books", "idx_books_short_id", raw)
}

// ResolveBookIDs resolves a slice of external/internal book IDs to internal
// primary keys, preserving unknown IDs verbatim (fail-closed).
func (s *Store) ResolveBookIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	return s.resolveEntityIDs(ctx, "books", "idx_books_short_id", rawIDs)
}

// ResolveCollectionID resolves an internal collection ID or 13-char TSID to
// the collection's internal primary key.
func (s *Store) ResolveCollectionID(ctx context.Context, raw string) (string, error) {
	return s.resolveEntityID(ctx, "collections", "idx_collections_short_id", raw)
}

// ResolveCollectionIDs resolves a slice of external/internal collection IDs to
// internal primary keys, preserving unknown IDs verbatim (fail-closed).
func (s *Store) ResolveCollectionIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	return s.resolveEntityIDs(ctx, "collections", "idx_collections_short_id", rawIDs)
}

// ResolveReadListID resolves an internal readlist ID or 13-char TSID to the
// readlist's internal primary key.
func (s *Store) ResolveReadListID(ctx context.Context, raw string) (string, error) {
	return s.resolveEntityID(ctx, "readlists", "idx_readlists_short_id", raw)
}

// ResolveReadListIDs resolves a slice of external/internal readlist IDs to
// internal primary keys, preserving unknown IDs verbatim (fail-closed).
func (s *Store) ResolveReadListIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	return s.resolveEntityIDs(ctx, "readlists", "idx_readlists_short_id", rawIDs)
}

func (s *Store) publicEntityID(ctx context.Context, table, internalID string) (string, error) {
	trimmed := strings.TrimSpace(internalID)
	if trimmed == "" {
		return "", nil
	}
	if id.IsCanonicalTSID(trimmed) {
		return trimmed, nil
	}
	var shortID string
	err := s.db.QueryRowContext(ctx, `SELECT short_id FROM `+table+` WHERE id=?`, trimmed).Scan(&shortID)
	if err == nil {
		if shortID != "" {
			return shortID, nil
		}
		return trimmed, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return trimmed, nil
	}
	return "", err
}

func (s *Store) PublicLibraryID(ctx context.Context, internalID string) (string, error) {
	return s.publicEntityID(ctx, "libraries", internalID)
}

func (s *Store) PublicLibraryIDs(ctx context.Context, internalIDs []string) ([]string, error) {
	if len(internalIDs) == 0 {
		return nil, nil
	}
	m, err := s.LibraryPublicIDMap(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(internalIDs))
	for _, raw := range internalIDs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if pub := m[trimmed]; pub != "" {
			out = append(out, pub)
		} else {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func (s *Store) PublicSeriesID(ctx context.Context, internalID string) (string, error) {
	return s.publicEntityID(ctx, "series", internalID)
}

func (s *Store) PublicBookID(ctx context.Context, internalID string) (string, error) {
	return s.publicEntityID(ctx, "books", internalID)
}

func (s *Store) PublicCollectionID(ctx context.Context, internalID string) (string, error) {
	return s.publicEntityID(ctx, "collections", internalID)
}

func (s *Store) PublicReadListID(ctx context.Context, internalID string) (string, error) {
	return s.publicEntityID(ctx, "readlists", internalID)
}

// CanonicalPublicSeriesID idempotently maps either an already-canonical 13-char
// TSID (case-normalized with zero DB queries) or a legacy internal series ID to
// its public 13-char TSID.
func (s *Store) CanonicalPublicSeriesID(ctx context.Context, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if norm, ok := id.NormalizeIncomingTSID(trimmed); ok {
		return norm, nil
	}
	return s.PublicSeriesID(ctx, trimmed)
}

// LibraryPublicIDMap returns a map from internal library ID to public ID
// (short_id when non-empty, otherwise internal ID).
func (s *Store) LibraryPublicIDMap(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, short_id FROM libraries`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var internalID, shortID string
		if err := rows.Scan(&internalID, &shortID); err != nil {
			return nil, err
		}
		out[internalID] = firstNonEmpty(shortID, internalID)
	}
	return out, rows.Err()
}

func (s *Store) entityPublicIDMap(ctx context.Context, table string, ids []string) (map[string]string, error) {
	unique := cleanStringSliceCaseSensitive(ids)
	out := make(map[string]string, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	needQuery := make([]string, 0, len(unique))
	for _, raw := range unique {
		if id.IsCanonicalTSID(raw) {
			out[raw] = raw
			continue
		}
		needQuery = append(needQuery, raw)
	}
	for _, chunk := range chunkStrings(needQuery, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, v := range chunk {
			args[i] = v
		}
		if err := func() error {
			//nolint:gosec // G202: table is an internal entity table constant passed by package-private callers
			query := ExpandInPlaceholders(`SELECT id, short_id FROM `+table+` WHERE id IN (?...)`, len(chunk))
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var internalID, shortID string
				if err := rows.Scan(&internalID, &shortID); err != nil {
					return err
				}
				out[internalID] = firstNonEmpty(shortID, internalID)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SeriesPublicIDMap batch-maps internal series IDs to public IDs.
func (s *Store) SeriesPublicIDMap(ctx context.Context, ids []string) (map[string]string, error) {
	return s.entityPublicIDMap(ctx, "series", ids)
}

// BookPublicIDMap batch-maps internal book IDs to public IDs.
func (s *Store) BookPublicIDMap(ctx context.Context, ids []string) (map[string]string, error) {
	return s.entityPublicIDMap(ctx, "books", ids)
}

// CollectionPublicIDMap batch-maps internal collection IDs to public IDs.
func (s *Store) CollectionPublicIDMap(ctx context.Context, ids []string) (map[string]string, error) {
	return s.entityPublicIDMap(ctx, "collections", ids)
}

// ReadListPublicIDMap batch-maps internal readlist IDs to public IDs.
func (s *Store) ReadListPublicIDMap(ctx context.Context, ids []string) (map[string]string, error) {
	return s.entityPublicIDMap(ctx, "readlists", ids)
}
