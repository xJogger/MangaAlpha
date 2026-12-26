package database

import "database/sql"

func ensureV410RemoteMountSchema(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS remote_accounts (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  kind TEXT NOT NULL,
  base_url TEXT NOT NULL,
  auth_mode TEXT NOT NULL DEFAULT 'api_key',
  username TEXT NOT NULL DEFAULT '',
  secret TEXT NOT NULL DEFAULT '',
  remote_instance_id TEXT NOT NULL DEFAULT '',
  insecure_tls INTEGER NOT NULL DEFAULT 0,
  rate_per_second REAL NOT NULL DEFAULT 6,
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
		{"libraries", "remote_account_id", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "remote_target_id", "TEXT NOT NULL DEFAULT ''"},
		{"libraries", "remote_sync_cursor", "TEXT NOT NULL DEFAULT ''"},
		{"user_library_access", "can_mount", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if err := addColumnIfMissing(db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}

	// Idempotently drop removed push_progress column if present in an older schema.
	// INVARIANT(§2.8)
	if hasPush, err := columnExists(db, "remote_accounts", "push_progress"); err != nil {
		return err
	} else if hasPush {
		if _, err := db.Exec(`ALTER TABLE remote_accounts DROP COLUMN push_progress`); err != nil {
			return err
		}
	}
	return nil
}
