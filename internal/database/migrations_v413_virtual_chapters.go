// Constant-default O(1) schema migration for single-archive multi-subfolder virtual chapters.
// INVARIANT(§5.17)

package database

import "database/sql"

const virtualChaptersSchema = `
CREATE TABLE IF NOT EXISTS book_virtual_chapters (
  id TEXT PRIMARY KEY,
  parent_book_id TEXT NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  series_id TEXT NOT NULL,
  library_id TEXT NOT NULL,
  chapter_index INTEGER NOT NULL,
  folder_prefix TEXT NOT NULL,
  title TEXT NOT NULL,
  number_label TEXT NOT NULL DEFAULT '',
  number_sort REAL NOT NULL DEFAULT 0,
  start_page INTEGER NOT NULL,
  page_count INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_book_virtual_chapters_parent_order ON book_virtual_chapters(parent_book_id, chapter_index);
CREATE INDEX IF NOT EXISTS idx_book_virtual_chapters_series ON book_virtual_chapters(series_id, parent_book_id, chapter_index);
CREATE INDEX IF NOT EXISTS idx_book_virtual_chapters_library ON book_virtual_chapters(library_id);

CREATE TABLE IF NOT EXISTS virtual_chapter_progress (
  user_id TEXT NOT NULL,
  chapter_id TEXT NOT NULL REFERENCES book_virtual_chapters(id) ON DELETE CASCADE,
  parent_book_id TEXT NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  page INTEGER NOT NULL DEFAULT 1,
  completed INTEGER NOT NULL DEFAULT 0,
  read_date TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, chapter_id)
);
CREATE INDEX IF NOT EXISTS idx_virtual_chapter_progress_user_parent ON virtual_chapter_progress(user_id, parent_book_id);
CREATE INDEX IF NOT EXISTS idx_virtual_chapter_progress_user_read ON virtual_chapter_progress(user_id, read_date DESC);

CREATE TABLE IF NOT EXISTS virtual_chapter_progress_write_order (
  user_id TEXT NOT NULL,
  chapter_id TEXT NOT NULL REFERENCES book_virtual_chapters(id) ON DELETE CASCADE,
  writer_id TEXT NOT NULL,
  sequence INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, chapter_id, writer_id)
);
CREATE INDEX IF NOT EXISTS idx_vc_progress_order_chapter ON virtual_chapter_progress_write_order(chapter_id);
CREATE INDEX IF NOT EXISTS idx_vc_progress_order_updated ON virtual_chapter_progress_write_order(updated_at);
`

func ensureV413VirtualChaptersSchema(db *sql.DB) error {
	if _, err := db.Exec(virtualChaptersSchema); err != nil {
		return err
	}
	cols := []struct {
		table      string
		column     string
		definition string
	}{
		{"books", "virtual_chapters_state", "TEXT NOT NULL DEFAULT 'unparsed'"},
		{"books", "virtual_chapters_count", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if err := addColumnIfMissing(db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}
	return nil
}
