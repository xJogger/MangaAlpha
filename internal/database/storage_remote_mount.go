package database

// INVARIANT(§2.8)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const SettingInstanceIdentityID = "instance_identity_id"

// ErrRemoteAccountInUse indicates that one or more libraries still reference a remote account.
var ErrRemoteAccountInUse = errors.New("remote account is in use by one or more libraries")

// ErrRemoteAccountNotFound indicates that the referenced remote account does not exist.
var ErrRemoteAccountNotFound = errors.New("remote account not found")

// ErrRemoteAccountKindMismatch indicates that a remote account's kind does not match the library provider.
var ErrRemoteAccountKindMismatch = errors.New("remote account kind does not match library provider")

// ErrInvalidRemoteAccountKind indicates an unsupported remote account kind.
var ErrInvalidRemoteAccountKind = errors.New("remote account kind must be 'mangaalpha' or 'suwayomi'")

// ErrCryptUnsupportedProvider indicates Rclone Crypt is only supported on physical archive libraries.
var ErrCryptUnsupportedProvider = errors.New("rclone crypt is only supported for physical archive libraries")

// ErrRemoteMountRegroupUnsupported indicates One-Shot folder regrouping is unsupported for remote mount libraries.
var ErrRemoteMountRegroupUnsupported = errors.New("one-shot directory regrouping is not supported for remote mount libraries")

// RemoteAccountInUseError carries the human-readable list of libraries referencing a remote account.
type RemoteAccountInUseError struct {
	Libraries []string
}

func (e *RemoteAccountInUseError) Error() string {
	if e == nil || len(e.Libraries) == 0 {
		return ErrRemoteAccountInUse.Error()
	}
	return fmt.Sprintf("cannot delete remote account while libraries still use it: %s", strings.Join(e.Libraries, ", "))
}

func (e *RemoteAccountInUseError) Unwrap() error {
	return ErrRemoteAccountInUse
}

// NormalizeRemoteAccountKind validates and normalizes a remote mount account kind.
func NormalizeRemoteAccountKind(kind string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case RemoteAccountKindMangaAlpha:
		return RemoteAccountKindMangaAlpha, true
	case RemoteAccountKindSuwayomi:
		return RemoteAccountKindSuwayomi, true
	default:
		return "", false
	}
}

// NormalizeRemoteAuthMode validates and normalizes a remote mount authentication mode.
func NormalizeRemoteAuthMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", RemoteAuthModeAPIKey:
		return RemoteAuthModeAPIKey, true
	case RemoteAuthModeNone:
		return RemoteAuthModeNone, true
	case RemoteAuthModeBasic:
		return RemoteAuthModeBasic, true
	case RemoteAuthModeBearer:
		return RemoteAuthModeBearer, true
	case RemoteAuthModeSimpleLogin:
		return RemoteAuthModeSimpleLogin, true
	default:
		return "", false
	}
}

// RemoteAccountKindMatchesProvider reports whether a remote account kind is valid for a library provider.
func RemoteAccountKindMatchesProvider(kind, provider string) bool {
	normKind, ok := NormalizeRemoteAccountKind(kind)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderRemoteMA:
		return normKind == RemoteAccountKindMangaAlpha
	case ProviderSuwayomi:
		return normKind == RemoteAccountKindSuwayomi
	default:
		return false
	}
}

// NewUUIDv4 generates a random RFC 4122 version 4 UUID string.
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// InstanceIdentityID returns this server's persistent random UUIDv4 instance identity,
// atomically generating and storing one on first query with concurrent idempotency.
func (s *Store) InstanceIdentityID(ctx context.Context) (string, error) {
	var existing string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, SettingInstanceIdentityID).Scan(&existing)
	if err == nil && strings.TrimSpace(existing) != "" {
		return strings.TrimSpace(existing), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}

	candidate, err := NewUUIDv4()
	if err != nil {
		return "", err
	}
	var resolved string
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := nowText()
		if _, execErr := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO settings(key,value,updated_at) VALUES(?,?,?)`,
			SettingInstanceIdentityID, candidate, now); execErr != nil {
			return execErr
		}
		if qErr := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, SettingInstanceIdentityID).Scan(&resolved); qErr != nil {
			return qErr
		}
		resolved = strings.TrimSpace(resolved)
		if resolved == "" {
			if _, updErr := tx.ExecContext(ctx, `UPDATE settings SET value=?,updated_at=? WHERE key=?`,
				candidate, now, SettingInstanceIdentityID); updErr != nil {
				return updErr
			}
			resolved = candidate
		}
		return nil
	}); err != nil {
		return "", err
	}
	return resolved, nil
}

func (s *Store) RemoteAccounts(ctx context.Context) ([]RemoteAccount, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id,name,kind,base_url,auth_mode,username,secret,remote_instance_id,
       insecure_tls,rate_per_second,push_progress,created_at,updated_at
FROM remote_accounts ORDER BY name COLLATE NOCASE,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RemoteAccount, 0)
	for rows.Next() {
		var (
			item        RemoteAccount
			secret      string
			insecureInt int
			pushProgInt int
		)
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Kind, &item.BaseURL, &item.AuthMode, &item.Username,
			&secret, &item.RemoteInstanceID, &insecureInt, &item.RatePerSecond, &pushProgInt,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if normAuth, ok := NormalizeRemoteAuthMode(item.AuthMode); ok {
			item.AuthMode = normAuth
		}
		item.HasSecret = strings.TrimSpace(secret) != ""
		item.Secret = ""
		item.InsecureTLS = insecureInt != 0
		item.PushProgress = pushProgInt != 0
		if item.RatePerSecond <= 0 {
			item.RatePerSecond = 6
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) RemoteAccount(ctx context.Context, id string) (RemoteAccount, error) {
	item, err := s.RemoteAccountSecret(ctx, id)
	if err != nil {
		return RemoteAccount{}, err
	}
	item.Secret = ""
	return item, nil
}

func (s *Store) RemoteAccountSecret(ctx context.Context, id string) (RemoteAccount, error) {
	var (
		item        RemoteAccount
		insecureInt int
		pushProgInt int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id,name,kind,base_url,auth_mode,username,secret,remote_instance_id,
       insecure_tls,rate_per_second,push_progress,created_at,updated_at
FROM remote_accounts WHERE id=?`, strings.TrimSpace(id)).Scan(
		&item.ID, &item.Name, &item.Kind, &item.BaseURL, &item.AuthMode, &item.Username,
		&item.Secret, &item.RemoteInstanceID, &insecureInt, &item.RatePerSecond, &pushProgInt,
		&item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		return RemoteAccount{}, err
	}
	if normAuth, ok := NormalizeRemoteAuthMode(item.AuthMode); ok {
		item.AuthMode = normAuth
	}
	item.HasSecret = strings.TrimSpace(item.Secret) != ""
	item.InsecureTLS = insecureInt != 0
	item.PushProgress = pushProgInt != 0
	if item.RatePerSecond <= 0 {
		item.RatePerSecond = 6
	}
	return item, nil
}

func (s *Store) UpsertRemoteAccount(
	ctx context.Context,
	item RemoteAccount,
	keepExistingSecret bool,
) (RemoteAccount, error) {
	kind, ok := NormalizeRemoteAccountKind(item.Kind)
	if !ok {
		return RemoteAccount{}, ErrInvalidRemoteAccountKind
	}
	authMode, ok := NormalizeRemoteAuthMode(item.AuthMode)
	if !ok {
		return RemoteAccount{}, fmt.Errorf("unsupported remote auth mode: %q", item.AuthMode)
	}
	id := strings.TrimSpace(item.ID)
	if id == "" {
		generated, err := randomHexID(12)
		if err != nil {
			return RemoteAccount{}, err
		}
		id = "rm_" + generated
	}
	baseURL := strings.TrimRight(strings.TrimSpace(item.BaseURL), "/")
	secret := item.Secret
	instanceID := strings.TrimSpace(item.RemoteInstanceID)
	if keepExistingSecret || instanceID == "" {
		if existing, err := s.RemoteAccountSecret(ctx, id); err == nil {
			if keepExistingSecret && secret == "" {
				secret = existing.Secret
			}
			if instanceID == "" && existing.BaseURL == baseURL && existing.Kind == kind {
				instanceID = existing.RemoteInstanceID
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return RemoteAccount{}, err
		}
	}
	rate := item.RatePerSecond
	if rate <= 0 {
		rate = 6
	}
	insecureInt := 0
	if item.InsecureTLS {
		insecureInt = 1
	}
	pushProgInt := 0
	if item.PushProgress && kind == RemoteAccountKindMangaAlpha {
		pushProgInt = 1
	}
	now := nowText()
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO remote_accounts(
 id,name,kind,base_url,auth_mode,username,secret,remote_instance_id,
 insecure_tls,rate_per_second,push_progress,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
 name=excluded.name,
 kind=excluded.kind,
 base_url=excluded.base_url,
 auth_mode=excluded.auth_mode,
 username=excluded.username,
 secret=excluded.secret,
 remote_instance_id=excluded.remote_instance_id,
 insecure_tls=excluded.insecure_tls,
 rate_per_second=excluded.rate_per_second,
 push_progress=excluded.push_progress,
 updated_at=excluded.updated_at`,
			id,
			strings.TrimSpace(item.Name),
			kind,
			baseURL,
			authMode,
			strings.TrimSpace(item.Username),
			secret,
			instanceID,
			insecureInt,
			rate,
			pushProgInt,
			now,
			now,
		)
		return err
	})
	if err != nil {
		return RemoteAccount{}, err
	}
	return s.RemoteAccount(ctx, id)
}

func (s *Store) UpdateRemoteAccountInstanceID(ctx context.Context, id, instanceID string) error {
	id = strings.TrimSpace(id)
	instanceID = strings.TrimSpace(instanceID)
	if id == "" {
		return ErrRemoteAccountNotFound
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE remote_accounts
SET remote_instance_id=?, updated_at=?
WHERE id=?`, instanceID, nowText(), id)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return ErrRemoteAccountNotFound
		}
		return nil
	})
}

// UpdateLibraryRemoteCursor persists the incremental remote sync cursor for a library
// without modifying any column watched by shelfLibraryColumns.
func (s *Store) UpdateLibraryRemoteCursor(ctx context.Context, libraryID, cursor string) error {
	resolvedID := strings.TrimSpace(libraryID)
	if res, err := s.ResolveLibraryID(ctx, resolvedID); err == nil && res != "" {
		resolvedID = res
	}
	if resolvedID == "" {
		return sql.ErrNoRows
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE libraries
SET remote_sync_cursor=?, updated_at=?
WHERE id=?`, strings.TrimSpace(cursor), nowText(), resolvedID)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Store) DeleteRemoteAccount(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT l.name, l.enabled,
       coalesce((SELECT group_concat(ul2.name, ' / ')
                 FROM union_layers ul
                 JOIN libraries ul2 ON ul2.id = ul.union_library_id
                 WHERE ul.member_library_id = l.id), '')
FROM libraries l
WHERE l.remote_account_id=?
ORDER BY l.name COLLATE NOCASE, l.id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var using []string
		for rows.Next() {
			var (
				name       string
				enabled    int
				unionNames string
			)
			if err := rows.Scan(&name, &enabled, &unionNames); err != nil {
				return err
			}
			label := strings.TrimSpace(name)
			if label == "" {
				label = "(未命名书库)"
			}
			var notes []string
			if enabled == 0 {
				notes = append(notes, "已隐藏")
			}
			if strings.TrimSpace(unionNames) != "" {
				notes = append(notes, "联合库「"+strings.TrimSpace(unionNames)+"」子库")
			}
			if len(notes) > 0 {
				label += "（" + strings.Join(notes, "，") + "）"
			}
			using = append(using, label)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(using) > 0 {
			return &RemoteAccountInUseError{Libraries: using}
		}

		res, err := tx.ExecContext(ctx, `DELETE FROM remote_accounts WHERE id=?`, id)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// UnionLayerProviderSummary exposes only a union member library's effective provider
// type and enabled status for internal capability/guard checks without leaking member
// library IDs or paths and without UserScope member-library pruning.
type UnionLayerProviderSummary struct {
	ProviderType string
	Enabled      bool
}

// UnionLibraryLayerProviders returns ordered member provider summaries for unionLibID
// without applying UserScope member-library pruning.
func (s *Store) UnionLibraryLayerProviders(ctx context.Context, unionLibID string) ([]UnionLayerProviderSummary, error) {
	unionLibID = strings.TrimSpace(unionLibID)
	if unionLibID == "" {
		return nil, nil
	}
	out, err := s.unionLibraryLayerProvidersDirect(ctx, unionLibID)
	if err != nil || len(out) > 0 {
		return out, err
	}
	if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "libraries", "idx_libraries_short_id", unionLibID); rErr == nil && resolved != unionLibID {
		return s.unionLibraryLayerProvidersDirect(ctx, resolved)
	}
	return out, nil
}

func (s *Store) unionLibraryLayerProvidersDirect(ctx context.Context, unionLibID string) ([]UnionLayerProviderSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT m.provider_type, m.enabled
FROM union_layers ul
JOIN libraries m ON m.id = ul.member_library_id
WHERE ul.union_library_id = ?
ORDER BY ul.priority ASC`, unionLibID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnionLayerProviderSummary
	for rows.Next() {
		var (
			provider string
			enabled  int
		)
		if err := rows.Scan(&provider, &enabled); err != nil {
			return nil, err
		}
		out = append(out, UnionLayerProviderSummary{
			ProviderType: (Library{ProviderType: provider}).EffectiveProvider(),
			Enabled:      enabled != 0,
		})
	}
	return out, rows.Err()
}

// UnionLibraryLayerProvidersMap batch-resolves member provider summaries for the
// requested union library IDs via chunked IN queries (<= 400 IDs/chunk, zero N+1),
// ordered by priority ascending per union library and never pruned by UserScope.
func (s *Store) UnionLibraryLayerProvidersMap(ctx context.Context, unionLibIDs []string) (map[string][]UnionLayerProviderSummary, error) {
	unique := cleanStringSliceCaseSensitive(unionLibIDs)
	out := make(map[string][]UnionLayerProviderSummary, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, libID := range chunk {
			args[i] = libID
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT ul.union_library_id, m.provider_type, m.enabled
FROM union_layers ul
JOIN libraries m ON m.id = ul.member_library_id
WHERE ul.union_library_id IN (?...)
ORDER BY ul.union_library_id ASC, ul.priority ASC`, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var (
					unionID  string
					provider string
					enabled  int
				)
				if err := rows.Scan(&unionID, &provider, &enabled); err != nil {
					return err
				}
				out[unionID] = append(out[unionID], UnionLayerProviderSummary{
					ProviderType: (Library{ProviderType: provider}).EffectiveProvider(),
					Enabled:      enabled != 0,
				})
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// HasCustomLibraryMetadataSources reports whether libraryID has an explicit
// per-library metadata source chain configured in library_metadata_sources.
func (s *Store) HasCustomLibraryMetadataSources(ctx context.Context, libraryID string) (bool, error) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM library_metadata_sources WHERE library_id=?)`, libraryID).Scan(&exists)
	return exists, err
}

// DeleteRemoteCatalogItemsTx atomically retains non-blank user data (progress, manual/locked
// metadata, collections/readlists, custom/imported covers) before deleting remote catalog
// books and series, and returns truly unreferenced imported_file cover refs for post-commit cleanup.
func (s *Store) DeleteRemoteCatalogItemsTx(
	ctx context.Context,
	tx *sql.Tx,
	libraryID string,
	deleteBookIDs, deleteSeriesIDs []string,
) ([]string, error) {
	seriesIDs := cleanStringSliceCaseSensitive(deleteSeriesIDs)
	bookIDs := cleanStringSliceCaseSensitive(deleteBookIDs)

	if len(seriesIDs) > 0 {
		for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
			args := make([]any, len(chunk))
			for i, sid := range chunk {
				args[i] = sid
			}
			childIDs, err := queryStringColumnTx(ctx, tx,
				ExpandInPlaceholders(`SELECT id FROM books WHERE series_id IN (?...)`, len(chunk)), args...)
			if err != nil {
				return nil, err
			}
			bookIDs = append(bookIDs, childIDs...)
		}
		bookIDs = cleanStringSliceCaseSensitive(bookIDs)
	}
	if len(bookIDs) == 0 && len(seriesIDs) == 0 {
		return nil, nil
	}
	slices.Sort(bookIDs)
	slices.Sort(seriesIDs)

	var libName, libProvider string
	if err := tx.QueryRowContext(ctx, `SELECT name, provider_type FROM libraries WHERE id=?`, libraryID).Scan(&libName, &libProvider); err != nil {
		return nil, err
	}

	var coverRefs []string
	for _, chunk := range chunkStrings(bookIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, bid := range chunk {
			args[i] = bid
		}
		refs, err := queryImportedCoverRefs(ctx, tx, ExpandInPlaceholders(`
SELECT DISTINCT cover_ref FROM book_cover_candidates
WHERE cover_kind='imported_file' AND book_id IN (?...)`, len(chunk)), args...)
		if err != nil {
			return nil, err
		}
		coverRefs = append(coverRefs, refs...)
	}
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, sid := range chunk {
			args[i] = sid
		}
		refs, err := queryImportedCoverRefs(ctx, tx, ExpandInPlaceholders(`
SELECT DISTINCT cover_ref FROM series_cover_candidates
WHERE cover_kind='imported_file' AND series_id IN (?...)`, len(chunk)), args...)
		if err != nil {
			return nil, err
		}
		coverRefs = append(coverRefs, refs...)
	}
	coverRefs = cleanStringSliceCaseSensitive(coverRefs)

	if libProvider != ProviderUnion {
		if len(bookIDs) > 0 {
			retainedBookRefs, err := retainDeletedBooksTx(ctx, tx, libraryID, libName, bookIDs)
			if err != nil {
				return nil, err
			}
			coverRefs = filterExcludedCoverRefs(coverRefs, retainedBookRefs)
		}
		if len(seriesIDs) > 0 {
			retainedSeriesRefs, err := retainDeletedSeriesTx(ctx, tx, libraryID, libName, seriesIDs)
			if err != nil {
				return nil, err
			}
			coverRefs = filterExcludedCoverRefs(coverRefs, retainedSeriesRefs)
		}
	}

	if len(bookIDs) > 0 {
		if err := execChunkedDelete(ctx, tx, `DELETE FROM books WHERE id IN `, bookIDs); err != nil {
			return nil, err
		}
	}
	if len(seriesIDs) > 0 {
		if err := execChunkedDelete(ctx, tx, `DELETE FROM series WHERE id IN `, seriesIDs); err != nil {
			return nil, err
		}
	}

	if len(coverRefs) == 0 {
		return nil, nil
	}
	unused := make([]string, 0, len(coverRefs))
	for _, ref := range coverRefs {
		var stillReferenced bool
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM series_cover_candidates WHERE cover_kind='imported_file' AND cover_ref=?)
    OR EXISTS (SELECT 1 FROM book_cover_candidates WHERE cover_kind='imported_file' AND cover_ref=?)
    OR EXISTS (SELECT 1 FROM retained_cover_refs WHERE cover_kind='imported_file' AND cover_ref=?)`,
			ref, ref, ref).Scan(&stillReferenced); err != nil {
			return nil, err
		}
		if !stillReferenced {
			unused = append(unused, ref)
		}
	}
	return unused, nil
}

// FinalizeRemoteCatalogCommit invalidates derived caches, reclaims unused imported covers,
// and synchronously drains search_fts_dirty after a remote mount catalog transaction commits.
// Callers must invoke this outside WithTx and before broadcasting LibraryChanged SSE.
func (s *Store) FinalizeRemoteCatalogCommit(
	ctx context.Context,
	catalogChanged, zipSummaryChanged bool,
	unusedImportedCovers []string,
) {
	if s == nil {
		return
	}
	if catalogChanged || zipSummaryChanged {
		s.invalidateArchiveIndexStats()
		s.InvalidateGlobalPerformance()
		if len(unusedImportedCovers) > 0 {
			if cleanup := s.importedCoverCleanup(); cleanup != nil {
				cleanup(ctx, unusedImportedCovers)
			}
		}
	}
	if catalogChanged {
		if drainErr := s.DrainSearchFTSDirty(ctx); drainErr != nil {
			s.NotifyBookSearchDirty()
		}
	}
}
