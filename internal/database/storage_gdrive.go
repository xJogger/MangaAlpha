// Google Drive account storage, library Rclone Crypt secret persistence, and
// lazy read-path book size calibration (which avoids incrementing shelf_revision.catalog).
// INVARIANT(§1.1, §2.8)

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/providercap"
)

// ErrGDriveAccountInUse indicates that one or more libraries still reference a Google Drive account.
var ErrGDriveAccountInUse = errors.New("gdrive account is in use by one or more libraries")

// ErrGDriveAccountNotFound indicates that the referenced Google Drive account does not exist.
var ErrGDriveAccountNotFound = errors.New("gdrive account not found")

// GDriveAccountInUseError carries the human-readable list of libraries referencing a Google Drive account.
type GDriveAccountInUseError struct {
	Libraries []string
}

func (e *GDriveAccountInUseError) Error() string {
	if e == nil || len(e.Libraries) == 0 {
		return ErrGDriveAccountInUse.Error()
	}
	return fmt.Sprintf("cannot delete Google Drive account while libraries still use it: %s", strings.Join(e.Libraries, ", "))
}

func (e *GDriveAccountInUseError) Unwrap() error {
	return ErrGDriveAccountInUse
}

func normalizeGDriveAuthMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case GDriveAuthModeTokenJSON:
		return GDriveAuthModeTokenJSON
	default:
		return GDriveAuthModeOAuth
	}
}

func extractTokenExpiry(tokenJSON string) string {
	trimmed := strings.TrimSpace(tokenJSON)
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Expiry string `json:"expiry"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Expiry)
}

func (s *Store) GDriveAccounts(ctx context.Context) ([]GDriveAccount, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id,name,auth_mode,email,client_id,client_secret,token_json,team_drive_id,rate_per_second,use_proxy,created_at,updated_at
FROM gdrive_accounts ORDER BY name COLLATE NOCASE,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GDriveAccount, 0)
	for rows.Next() {
		var (
			item         GDriveAccount
			clientSecret string
			tokenJSON    string
			useProxyInt  int
		)
		if err := rows.Scan(
			&item.ID, &item.Name, &item.AuthMode, &item.Email, &item.ClientID,
			&clientSecret, &tokenJSON, &item.TeamDriveID, &item.RatePerSecond,
			&useProxyInt, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		item.AuthMode = normalizeGDriveAuthMode(item.AuthMode)
		item.HasClientSecret = strings.TrimSpace(clientSecret) != ""
		item.HasToken = strings.TrimSpace(tokenJSON) != ""
		item.TokenExpiry = extractTokenExpiry(tokenJSON)
		item.UseProxy = useProxyInt != 0
		if item.RatePerSecond <= 0 {
			item.RatePerSecond = 8
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) GDriveAccount(ctx context.Context, id string) (GDriveAccount, error) {
	sec, err := s.GDriveAccountSecret(ctx, id)
	if err != nil {
		return GDriveAccount{}, err
	}
	return sec.GDriveAccount, nil
}

func (s *Store) GDriveAccountSecret(ctx context.Context, id string) (GDriveAccountSecret, error) {
	var (
		item        GDriveAccountSecret
		useProxyInt int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id,name,auth_mode,email,client_id,client_secret,token_json,team_drive_id,rate_per_second,use_proxy,created_at,updated_at
FROM gdrive_accounts WHERE id=?`, strings.TrimSpace(id)).Scan(
		&item.ID, &item.Name, &item.AuthMode, &item.Email, &item.ClientID,
		&item.ClientSecret, &item.TokenJSON, &item.TeamDriveID, &item.RatePerSecond,
		&useProxyInt, &item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		return GDriveAccountSecret{}, err
	}
	item.AuthMode = normalizeGDriveAuthMode(item.AuthMode)
	item.HasClientSecret = strings.TrimSpace(item.ClientSecret) != ""
	item.HasToken = strings.TrimSpace(item.TokenJSON) != ""
	item.TokenExpiry = extractTokenExpiry(item.TokenJSON)
	item.UseProxy = useProxyInt != 0
	if item.RatePerSecond <= 0 {
		item.RatePerSecond = 8
	}
	return item, nil
}

func (s *Store) UpsertGDriveAccount(
	ctx context.Context,
	item GDriveAccountSecret,
	keepExistingSecrets bool,
) (GDriveAccount, error) {
	id := strings.TrimSpace(item.ID)
	if id == "" {
		generated, err := randomHexID(12)
		if err != nil {
			return GDriveAccount{}, err
		}
		id = "gd_" + generated
	}
	clientSecret := strings.TrimSpace(item.ClientSecret)
	tokenJSON := strings.TrimSpace(item.TokenJSON)
	email := strings.TrimSpace(item.Email)
	if keepExistingSecrets {
		if existing, err := s.GDriveAccountSecret(ctx, id); err == nil {
			if clientSecret == "" {
				clientSecret = existing.ClientSecret
			}
			if tokenJSON == "" {
				tokenJSON = existing.TokenJSON
			}
			if email == "" {
				email = existing.Email
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return GDriveAccount{}, err
		}
	}
	rate := item.RatePerSecond
	if rate <= 0 {
		rate = 8
	}
	useProxyInt := 0
	if item.UseProxy {
		useProxyInt = 1
	}
	now := nowText()
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO gdrive_accounts(
 id,name,auth_mode,email,client_id,client_secret,token_json,team_drive_id,rate_per_second,use_proxy,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
 name=excluded.name,
 auth_mode=excluded.auth_mode,
 email=excluded.email,
 client_id=excluded.client_id,
 client_secret=excluded.client_secret,
 token_json=excluded.token_json,
 team_drive_id=excluded.team_drive_id,
 rate_per_second=excluded.rate_per_second,
 use_proxy=excluded.use_proxy,
 updated_at=excluded.updated_at`,
			id,
			strings.TrimSpace(item.Name),
			normalizeGDriveAuthMode(item.AuthMode),
			email,
			strings.TrimSpace(item.ClientID),
			clientSecret,
			tokenJSON,
			strings.TrimSpace(item.TeamDriveID),
			rate,
			useProxyInt,
			now,
			now,
		)
		return err
	})
	if err != nil {
		return GDriveAccount{}, err
	}
	return s.GDriveAccount(ctx, id)
}

// UpdateGDriveAccountToken atomically persists refreshed OAuth2 token JSON (and optional email)
// for a Google Drive account without disturbing other credentials or shelf revisions.
func (s *Store) UpdateGDriveAccountToken(ctx context.Context, id, tokenJSON, email string) error {
	id = strings.TrimSpace(id)
	tokenJSON = strings.TrimSpace(tokenJSON)
	if id == "" || tokenJSON == "" {
		return errors.New("gdrive account id and token json are required")
	}
	now := nowText()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE gdrive_accounts
SET token_json=?,
    email=CASE WHEN ?<>'' THEN ? ELSE email END,
    updated_at=?
WHERE id=?`, tokenJSON, strings.TrimSpace(email), strings.TrimSpace(email), now, id)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return ErrGDriveAccountNotFound
		}
		return nil
	})
}

func (s *Store) DeleteGDriveAccount(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT l.name, l.enabled,
       coalesce((SELECT group_concat(ul2.name, ' / ')
                 FROM union_layers ul
                 JOIN libraries ul2 ON ul2.id = ul.union_library_id
                 WHERE ul.member_library_id = l.id), '')
FROM libraries l
WHERE l.provider_type='gdrive' AND l.gdrive_account_id=?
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
			return &GDriveAccountInUseError{Libraries: using}
		}

		res, err := tx.ExecContext(ctx, `DELETE FROM gdrive_accounts WHERE id=?`, id)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// LibraryCryptSecret returns the stored obscured Rclone Crypt settings for a library.
func (s *Store) LibraryCryptSecret(ctx context.Context, libraryID string) (LibraryCryptSecret, error) {
	resolvedID := strings.TrimSpace(libraryID)
	if res, err := s.ResolveLibraryID(ctx, resolvedID); err == nil && res != "" {
		resolvedID = res
	}
	var (
		sec        LibraryCryptSecret
		enabledInt int
		dirEncInt  int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT crypt_enabled,crypt_password,crypt_password2,crypt_filename_encryption,
       crypt_directory_name_encryption,crypt_filename_encoding,crypt_encrypted_suffix
FROM libraries WHERE id=?`, resolvedID).Scan(
		&enabledInt, &sec.Password, &sec.Password2, &sec.FilenameEncryption,
		&dirEncInt, &sec.FilenameEncoding, &sec.EncryptedSuffix,
	)
	if err != nil {
		return LibraryCryptSecret{}, err
	}
	sec.Enabled = enabledInt != 0
	sec.DirectoryNameEncryption = dirEncInt != 0
	return sec, nil
}

// UpdateLibraryCryptSecret persists normalized obscured Rclone Crypt parameters on a library.
func (s *Store) UpdateLibraryCryptSecret(
	ctx context.Context,
	libraryID string,
	sec LibraryCryptSecret,
	keepExistingPasswords bool,
) error {
	resolvedID := strings.TrimSpace(libraryID)
	if res, err := s.ResolveLibraryID(ctx, resolvedID); err == nil && res != "" {
		resolvedID = res
	}
	pw := sec.Password
	pw2 := sec.Password2
	if keepExistingPasswords {
		if existing, err := s.LibraryCryptSecret(ctx, resolvedID); err == nil {
			if pw == "" {
				pw = existing.Password
			}
			if pw2 == "" {
				pw2 = existing.Password2
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	enabledInt := 0
	if sec.Enabled {
		enabledInt = 1
	}
	dirEncInt := 0
	if sec.DirectoryNameEncryption {
		dirEncInt = 1
	}
	fnEnc := strings.TrimSpace(sec.FilenameEncryption)
	if fnEnc == "" {
		fnEnc = "standard"
	}
	fnEncoding := strings.TrimSpace(sec.FilenameEncoding)
	if fnEncoding == "" {
		fnEncoding = "base32"
	}
	suffix := strings.TrimSpace(sec.EncryptedSuffix)
	if suffix == "" {
		suffix = ".bin"
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var provider string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, resolvedID).Scan(&provider); err != nil {
			return err
		}
		if !providercap.Spec(provider).SupportsRcloneCrypt {
			return ErrCryptUnsupportedProvider
		}
		res, err := tx.ExecContext(ctx, `
UPDATE libraries
SET crypt_enabled=?,
    crypt_password=?,
    crypt_password2=?,
    crypt_filename_encryption=?,
    crypt_directory_name_encryption=?,
    crypt_filename_encoding=?,
    crypt_encrypted_suffix=?,
    watch_enabled=CASE WHEN ?<>0 THEN 0 ELSE watch_enabled END,
    updated_at=?
WHERE id=?`,
			enabledInt, pw, pw2, fnEnc, dirEncInt, fnEncoding, suffix, enabledInt, nowText(), resolvedID)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// CalibrateBookSize persists calibrated plaintext size, physical ciphertext raw_size,
// and optional Google Drive resource_key after first-read metadata calibration.
// None of these columns are in shelfBookUpdateTriggerColumns, so shelf_revision.catalog
// stays untouched (INVARIANT §1.1). When OptionalCacheWrites(ctx) is active (page-read hot path),
// the write runs on a single bounded 250ms grace attempt and skips SQLITE_BUSY without blocking.
func (s *Store) CalibrateBookSize(ctx context.Context, bookID string, plainSize, rawSize int64, resourceKey string) error {
	bookID = strings.TrimSpace(bookID)
	if bookID == "" {
		return nil
	}
	resourceKey = strings.TrimSpace(resourceKey)
	applyTx := func(txCtx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(txCtx, `
UPDATE books
SET size=?,
    raw_size=CASE WHEN ?>0 THEN ? ELSE raw_size END,
    need_size_calibration=0,
    resource_key=CASE WHEN ?<>'' THEN ? ELSE resource_key END
WHERE id=?`, plainSize, rawSize, rawSize, resourceKey, resourceKey, bookID); err != nil {
			return err
		}
		if plainSize > 0 {
			if _, err := tx.ExecContext(txCtx, `
UPDATE union_book_sources
SET source_size=?
WHERE source_book_id=?`, plainSize, bookID); err != nil {
				return err
			}
			type unionTarget struct {
				unionBookID string
				isWinner    bool
			}
			targets, err := func() ([]unionTarget, error) {
				rows, qErr := tx.QueryContext(txCtx, `
SELECT ubs.union_book_id,
       NOT EXISTS (
         SELECT 1 FROM union_book_sources w
         WHERE w.union_book_id=ubs.union_book_id AND w.priority<ubs.priority
       )
FROM union_book_sources ubs INDEXED BY idx_union_book_sources_src
WHERE ubs.source_book_id=?`, bookID)
				if qErr != nil {
					return nil, qErr
				}
				defer func() { _ = rows.Close() }()
				var out []unionTarget
				for rows.Next() {
					var t unionTarget
					var winnerInt int
					if scanErr := rows.Scan(&t.unionBookID, &winnerInt); scanErr != nil {
						return nil, scanErr
					}
					t.isWinner = winnerInt != 0
					out = append(out, t)
				}
				if rowsErr := rows.Err(); rowsErr != nil {
					return nil, rowsErr
				}
				return out, nil
			}()
			if err != nil {
				return err
			}

			for _, target := range targets {
				if target.isWinner {
					if _, err := tx.ExecContext(txCtx, `UPDATE books SET size=?,need_size_calibration=0 WHERE id=?`, plainSize, target.unionBookID); err != nil {
						return err
					}
				} else {
					if _, err := tx.ExecContext(txCtx, `UPDATE books SET size=?,need_size_calibration=0 WHERE id=? AND size=0`, plainSize, target.unionBookID); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}

	if OptionalCacheWrites(ctx) {
		writeCtx, cancel := context.WithTimeout(ctx, downloadStatsBusyGrace)
		defer cancel()
		conn, release, err := s.connWithBoundedBusy(writeCtx, downloadStatsBusyGrace)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				return OptionalCacheWriteError(ctx, "calibrate book size", errors.New("sqlite_busy: calibrate book size conn timeout"))
			}
			return OptionalCacheWriteError(ctx, "calibrate book size", err)
		}
		defer release()
		err = withConnTx(writeCtx, conn, func(tx *sql.Tx) error {
			return applyTx(writeCtx, tx)
		})
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				return OptionalCacheWriteError(ctx, "calibrate book size", errors.New("sqlite_busy: calibrate book size busy grace exceeded"))
			}
			return OptionalCacheWriteError(ctx, "calibrate book size", err)
		}
		return nil
	}

	return RetryOnBusyDefault(ctx, func() error {
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			return applyTx(ctx, tx)
		})
	})
}
