package database

import (
	"context"
	"database/sql"
)

func ensureRemoteMountTables(db *sql.DB) error {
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
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS remote_series_cover_revs (
  series_id TEXT PRIMARY KEY,
  cover_rev TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
) WITHOUT ROWID`)
	return err
}

func ensureV410RemoteMountSchema(db *sql.DB) error {
	if err := ensureRemoteMountTables(db); err != nil {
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

	// Idempotently strip legacy M1 non-physical union_layers rows and orphaned virtual
	// source links/catalog rows (R3-3 / R3-4 / INVARIANT(§4.1)).
	type staleUnionLayer struct {
		unionID  string
		memberID string
	}
	var staleLayers []staleUnionLayer
	if err := func() error {
		rows, err := db.Query(`
SELECT ul.union_library_id, ul.member_library_id
FROM union_layers ul
JOIN libraries l ON l.id = ul.member_library_id
WHERE COALESCE(l.provider_type, '') NOT IN ('', '115', 'local', 'webdav', 'gdrive')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item staleUnionLayer
			if scanErr := rows.Scan(&item.unionID, &item.memberID); scanErr != nil {
				return scanErr
			}
			staleLayers = append(staleLayers, item)
		}
		return rows.Err()
	}(); err != nil {
		return err
	}
	if len(staleLayers) == 0 {
		return nil
	}

	mtx, err := beginDBTx(context.Background(), db)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	if _, err := tx.Exec(`UPDATE shelf_revision SET bulk_mode = 1 WHERE id = 1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
DELETE FROM union_layers
WHERE member_library_id IN (
  SELECT id FROM libraries WHERE COALESCE(provider_type, '') NOT IN ('', '115', 'local', 'webdav', 'gdrive')
)`); err != nil {
		return err
	}
	seenMembers := make(map[string]struct{}, len(staleLayers))
	for _, st := range staleLayers {
		if _, dup := seenMembers[st.memberID]; dup {
			continue
		}
		seenMembers[st.memberID] = struct{}{}
		if _, err := tx.Exec(`
DELETE FROM union_book_sources
WHERE source_book_id IN (SELECT id FROM books WHERE library_id = ?)`, st.memberID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
DELETE FROM union_series_sources
WHERE source_series_id IN (SELECT id FROM series WHERE library_id = ?)`, st.memberID); err != nil {
			return err
		}
	}
	seenUnions := make(map[string]struct{}, len(staleLayers))
	for _, st := range staleLayers {
		if _, dup := seenUnions[st.unionID]; dup {
			continue
		}
		seenUnions[st.unionID] = struct{}{}
		if _, err := tx.Exec(`
DELETE FROM books
WHERE library_id = ?
  AND NOT EXISTS (SELECT 1 FROM union_book_sources ubs WHERE ubs.union_book_id = books.id)`, st.unionID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
DELETE FROM series
WHERE library_id = ?
  AND NOT EXISTS (SELECT 1 FROM union_series_sources uss WHERE uss.union_series_id = series.id)`, st.unionID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
UPDATE series
SET books_count = (SELECT count(*) FROM books b WHERE b.series_id = series.id)
WHERE library_id = ?`, st.unionID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE shelf_revision SET bulk_mode = 0, catalog = catalog + 1 WHERE id = 1`); err != nil {
		return err
	}
	return mtx.Commit()
}
