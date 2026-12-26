// Constant-default O(1) schema migration for Google Drive accounts, transparent Rclone Crypt
// library metadata, and book physical raw_size / need_size_calibration / resource_key columns.
// INVARIANT(§2.8)

package database

import "database/sql"

func ensureV410StorageSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS gdrive_accounts (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  auth_mode TEXT NOT NULL DEFAULT 'oauth',
  email TEXT NOT NULL DEFAULT '',
  client_id TEXT NOT NULL DEFAULT '',
  client_secret TEXT NOT NULL DEFAULT '',
  token_json TEXT NOT NULL DEFAULT '',
  team_drive_id TEXT NOT NULL DEFAULT '',
  rate_per_second REAL NOT NULL DEFAULT 8,
  use_proxy INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`); err != nil {
		return err
	}

	cols := []struct {
		table      string
		column     string
		definition string
	}{
		{"gdrive_accounts", "use_proxy", "INTEGER NOT NULL DEFAULT 1"},
		{"libraries", "gdrive_account_id", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "crypt_enabled", "INTEGER NOT NULL DEFAULT 0"},
		{"libraries", "crypt_password", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "crypt_password2", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "crypt_filename_encryption", "TEXT NOT NULL DEFAULT 'standard'"},
		{"libraries", "crypt_directory_name_encryption", "INTEGER NOT NULL DEFAULT 1"},
		{"libraries", "crypt_filename_encoding", "TEXT NOT NULL DEFAULT 'base32'"},
		{"libraries", "crypt_encrypted_suffix", "TEXT NOT NULL DEFAULT '.bin'"},
		{"books", "raw_size", "INTEGER NOT NULL DEFAULT 0"},
		{"books", "need_size_calibration", "INTEGER NOT NULL DEFAULT 0"},
		{"books", "resource_key", "TEXT NOT NULL DEFAULT ''"},
		{"scan_books_staging", "raw_size", "INTEGER NOT NULL DEFAULT 0"},
		{"scan_books_staging", "need_size_calibration", "INTEGER NOT NULL DEFAULT 0"},
		{"scan_books_staging", "resource_key", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, c := range cols {
		if err := addColumnIfMissing(db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}
	return nil
}
