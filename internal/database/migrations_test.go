package database

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

func TestOpenRepairsLegacySeriesProgressIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy-progress-index.db")
	legacy, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	r1aLibrary(t, legacy, "lib", true)
	insertCatalogSeries(t, legacy, "lib", "work", "Work", make([]catalogBookTime, 1))
	r1aExec(t, legacy, `
DROP INDEX idx_book_read_progress_series;
CREATE INDEX idx_book_read_progress_series ON book_read_progress(series_id, completed);
DROP INDEX idx_book_page_progress_series_updated;
CREATE INDEX idx_book_page_progress_series_updated ON book_page_progress(series_id, updated_at DESC);
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, updated_at)
VALUES ('admin', 'work-book-a', 'work', 1, '2026-01-01T00:00:00Z');
INSERT INTO book_page_progress(user_id, book_id, series_id, last_loaded_page, max_loaded_page, page_count, updated_at)
VALUES ('admin', 'work-book-a', 'work', 3, 5, 10, '2026-01-01T00:00:00Z');`)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		store, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		const query = `SELECT count(*) FROM book_read_progress INDEXED BY idx_book_read_progress_series
WHERE user_id=? AND series_id=? AND completed=1`
		requireR1APlan(t, explainR1A(t, store, query, "admin", "work"),
			"USING COVERING INDEX idx_book_read_progress_series (user_id=? AND series_id=? AND completed=?)")
		var count int
		if err := store.db.QueryRowContext(ctx, query, "admin", "work").Scan(&count); err != nil || count != 1 {
			t.Fatalf("migrated progress count = %d, error %v", count, err)
		}
		const pageQuery = `SELECT book_id FROM book_page_progress INDEXED BY idx_book_page_progress_series_updated
WHERE user_id=? AND series_id=? ORDER BY updated_at DESC LIMIT 1`
		requireR1APlan(t, explainR1A(t, store, pageQuery, "admin", "work"),
			"USING INDEX idx_book_page_progress_series_updated (user_id=? AND series_id=?)")
		var bookID string
		if err := store.db.QueryRowContext(ctx, pageQuery, "admin", "work").Scan(&bookID); err != nil || bookID != "work-book-a" {
			t.Fatalf("migrated page progress book_id = %q, error %v", bookID, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenMigratesReadingDirectionOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legacy-direction.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	oldSchema := strings.Replace(schema, "reading_direction TEXT NOT NULL DEFAULT '',", "reading_direction TEXT NOT NULL DEFAULT 'LEFT_TO_RIGHT',", 1)
	oldSchema = strings.Replace(oldSchema, "  reading_direction_inferred INTEGER NOT NULL DEFAULT 0,\n", "", 1)
	if _, err := legacy.Exec(oldSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`
INSERT INTO libraries(id,name,root_cid,provider_type,created_at,updated_at)
VALUES ('member','Member','member','local','',''),('union','Union','union','union','','');
WITH fixtures(id,library_id) AS (VALUES
 ('plain','member'),('japanese','member'),('union-copy','union'),('strip','member'),
 ('western','member'),('locked','member'),('locked-empty','member'),('existing','member'),('ambiguous','member'))
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
SELECT id,library_id,id,id,id,'','','' FROM fixtures;
INSERT INTO union_series_sources(union_series_id,priority,source_series_id,source_library_id)
VALUES ('union-copy',0,'japanese','member');
INSERT INTO series_metadata(series_id,updated_at) VALUES ('plain','');
INSERT INTO series_metadata(series_id,bgm_subject_id,tags_json,genres_json,alternate_titles_json,title,language,updated_at)
VALUES
 ('japanese',42,'[]','[]','[{"label":"原名","title":"なつ"}]','夏日','',''),
 ('union-copy',42,'[]','[]','[{"label":"原名","title":"なつ"}]','夏日','',''),
 ('strip',43,'["国漫"]','["長條"]','[]','','',''),
 ('western',44,'[]','[]','[]','','fr',''),
 ('ambiguous',45,'["日本漫画","美漫"]','[]','[]','','','');
INSERT INTO series_metadata(series_id,bgm_subject_id,reading_direction,reading_direction_lock,tags_json,updated_at)
VALUES ('locked',42,'LEFT_TO_RIGHT',1,'["日漫"]',''),('locked-empty',42,'',1,'["WEBTOON"]',''),
 ('existing',42,'VERTICAL',0,'["日漫"]','');`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	open := func() *Store {
		t.Helper()
		store, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	store := open()
	want := map[string]string{
		"plain": "", "japanese": "RIGHT_TO_LEFT", "union-copy": "RIGHT_TO_LEFT", "strip": "WEBTOON",
		"western": "LEFT_TO_RIGHT", "locked": "LEFT_TO_RIGHT", "locked-empty": "", "existing": "VERTICAL",
		"ambiguous": "",
	}
	check := func() {
		t.Helper()
		for id, direction := range want {
			meta, err := store.SeriesMetadataByID(t.Context(), Series{ID: id})
			if err != nil || meta.ReadingDirection != direction {
				t.Errorf("%s direction = %q, want %q, err = %v", id, meta.ReadingDirection, direction, err)
			}
		}
	}
	check()
	japanese, err := store.SeriesMetadataByID(t.Context(), Series{ID: "japanese"})
	if err != nil || !japanese.readingDirectionInferred {
		t.Fatalf("migrated Bangumi direction lacks inference marker: %v", err)
	}
	execV33(t, store, `UPDATE series_metadata SET reading_direction='LEFT_TO_RIGHT' WHERE series_id='plain'`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open()
	want["plain"] = "LEFT_TO_RIGHT"
	check()
}

func TestOpenMigratesBookProgressWriteOrder(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "progress.db")
	ctx := t.Context()
	openStore := func() *Store {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	s := openStore()
	if _, err := s.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	r1aLibrary(t, s, "catalog", true)
	seedV33Book(t, s, "catalog", "series", "book")
	book := Book{ID: "book", SeriesID: "series"}
	legacyPage, laterPage := 7, 11
	if err := s.UpdateBookReadProgress(ctx, book, nil, &legacyPage); err != nil {
		t.Fatal(err)
	}
	execV33(t, s, "DROP TABLE book_progress_write_order")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openStore()
	check := func(want int) {
		t.Helper()
		got, found, err := s.BookReadProgress(ctx, book.ID)
		if err != nil || !found || got.Page == nil || *got.Page != want {
			t.Fatalf("expected page %d, got %+v, found=%t, err=%v", want, got, found, err)
		}
	}
	check(legacyPage)
	const writer = "fixture-writer"
	if err := s.UpdateBookReadProgress(WithBookProgressOrder(ctx, writer, 2), book, nil, &laterPage); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore()
	for _, sequence := range []int64{1, 2} {
		if err := s.UpdateBookReadProgress(WithBookProgressOrder(ctx, writer, sequence), book, nil, &legacyPage); !errors.Is(err, ErrStaleBookProgressWrite) {
			t.Fatalf("stale PATCH sequence %d: %v", sequence, err)
		}
	}
	check(laterPage)
	if err := s.DeleteBookReadProgress(WithBookProgressOrder(ctx, writer, 1), book.ID); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale DELETE: %v", err)
	}
	if err := s.DeleteBookReadProgress(WithBookProgressOrder(ctx, writer, 3), book.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateBookReadProgress(WithBookProgressOrder(ctx, writer, 2), book, nil, &laterPage); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale PATCH after reset: %v", err)
	}
	if _, found, err := s.BookReadProgress(ctx, book.ID); err != nil || found {
		t.Fatalf("progress after reset: found=%t, err=%v", found, err)
	}
}

func TestOpenClearsLegacyBangumiBookTitlesOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy-book-titles.db")
	openStore := func() *Store {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		s.ftsStopCancel()
		s.ftsWG.Wait()
		return s
	}
	s := openStore()
	r1aLibrary(t, s, "catalog", true)
	r1aExec(t, s, `DELETE FROM settings WHERE key=?`, clearBangumiBookTitlesMigrationKey)
	const oldTitle = "廃止された巻名"
	cases := []struct {
		id, title, origin, extEntry, comicInfo string
		subject                                int64
		locked, manualEdit, clear              bool
	}{
		{id: "automatic", title: oldTitle, origin: "auto", subject: 101, clear: true},
		{id: "legacy", title: oldTitle, subject: 102, clear: true},
		{id: "mapping", title: oldTitle, origin: "mapping", subject: 103, clear: true},
		{id: "locked", title: "Locked title", origin: "auto", subject: 101, locked: true},
		{id: "external", title: "Komga volume title", origin: "auto", subject: 101, extEntry: "komga-1"},
		{id: "comicinfo", title: "ComicInfo volume title", origin: "auto", subject: 101, comicInfo: "parsed"},
		{id: "manual", title: "Manually bound title", origin: "manual", subject: 101},
		{id: "agent", title: "Agent bound title", origin: "agent", subject: 101},
		{id: "unlocked-manual", title: "Manually edited title", origin: "auto", subject: 101, manualEdit: true},
		{id: "explicit-empty", origin: "auto", subject: 101, manualEdit: true},
		{id: "unbound", title: "Standalone title", origin: "auto"},
		{id: "blank", title: "   ", origin: "auto", subject: 101},
	}
	for _, tc := range cases {
		seedV33Book(t, s, "catalog", "work", tc.id)
		r1aExec(t, s, `
INSERT INTO book_metadata(book_id,title,match_origin,ext_entry_id,comicinfo_status,bgm_subject_id,title_lock,summary,bgm_cover_url)
VALUES(?,?,?,?,?,?,?,'Volume details','https://covers.example/volume')`,
			tc.id, tc.title, tc.origin, tc.extEntry, tc.comicInfo, tc.subject, tc.locked)
		if tc.manualEdit {
			if err := s.PatchBookMetadata(ctx, tc.id, BookMetadataPatch{Title: &tc.title}); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertIndexed := func(s *Store, title string, want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM books_search_fts WHERE books_search_fts MATCH ?`,
			cjk.FTSQueryPhrase(title)).Scan(&count); err != nil || count != want {
			t.Fatalf("indexed matches for %q = %d, want %d, err = %v", title, count, want, err)
		}
	}
	if _, err := s.syncDirtySearchFTSKind(ctx, "b", 100); err != nil {
		t.Fatal(err)
	}
	assertIndexed(s, oldTitle, 3)
	assertDirty := func(s *Store, want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM search_fts_dirty WHERE kind='b'`).Scan(&count); err != nil || count != want {
			t.Fatalf("dirty book count = %d, want %d, err = %v", count, want, err)
		}
	}
	r1aExec(t, s, `
CREATE TRIGGER fail_book_title_migration BEFORE INSERT ON settings
WHEN NEW.key='migration_v35_clear_bgm_book_titles_done' BEGIN SELECT RAISE(ABORT,'fixture migration failure'); END`)
	if err := clearLegacyBangumiBookTitles(s.db); err == nil {
		t.Fatal("expected the migration to fail when writing its marker")
	}
	m, _, err := s.BookMetadataByID(ctx, "automatic")
	if err != nil || m.Title != oldTitle {
		t.Fatalf("title changed despite rollback = %+v, err = %v", m, err)
	}
	assertDirty(s, 0)
	r1aExec(t, s, `DROP TRIGGER fail_book_title_migration`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openStore()
	for _, tc := range cases {
		want := tc.title
		if tc.clear {
			want = ""
		}
		m, found, err := s.BookMetadataByID(ctx, tc.id)
		if err != nil || !found || m.Title != want || m.HasTitle() != (want != "" || tc.manualEdit) ||
			m.TitleLock != tc.locked || m.MatchOrigin != tc.origin || m.ExtEntryID != tc.extEntry ||
			m.ComicInfoStatus != tc.comicInfo || m.BgmSubjectID != tc.subject ||
			m.Summary != "Volume details" || m.BgmCoverURL != "https://covers.example/volume" {
			t.Errorf("%s after migration = %+v, want title %q, found = %t, err = %v", tc.id, m, want, found, err)
		}
	}
	if marker, err := s.GetSetting(ctx, clearBangumiBookTitlesMigrationKey); err != nil || marker != "2" {
		t.Fatalf("migration marker = %q, err = %v", marker, err)
	}
	if _, err := s.syncDirtySearchFTSKind(ctx, "b", 100); err != nil {
		t.Fatal(err)
	}
	assertIndexed(s, oldTitle, 0)
	assertIndexed(s, "Komga volume title", 1)
	assertIndexed(s, "Manually edited title", 1)
	r1aExec(t, s, `UPDATE book_metadata SET title='Later title' WHERE book_id='automatic'`)
	r1aExec(t, s, `UPDATE book_metadata SET title='Old mapping title' WHERE book_id='mapping'`)
	r1aExec(t, s, `UPDATE settings SET value='1' WHERE key=?`, clearBangumiBookTitlesMigrationKey)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openStore()
	m, _, err = s.BookMetadataByID(ctx, "automatic")
	if err != nil || m.Title != "Later title" {
		t.Fatalf("migration ran again = %+v, err = %v", m, err)
	}
	if m, _, err := s.BookMetadataByID(ctx, "mapping"); err != nil || m.Title != "" {
		t.Fatalf("mapping title survived upgrade from the old migration marker = %+v, err = %v", m, err)
	}
}

func TestOpenBackfillsLegacyMatchOrigin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legacy-origins.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := store.UpsertLibrary(ctx, Library{ID: "fixture", RootCID: "fixture-root", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	type testRow struct {
		id, lock, extEntry, origin, want string
		subject                          any
		confidence                       float64
	}
	rows := []testRow{
		{id: "manual", subject: 1, confidence: 1, want: "manual"},
		{id: "threshold", subject: 2, confidence: 0.999, want: "manual"},
		{id: "below-threshold", subject: 3, confidence: 0.9989, want: "auto"},
		{id: "automatic", subject: 4, confidence: 0.99, want: "auto"},
		{id: "zero-confidence", subject: 5, want: "auto"},
		{id: "external", subject: 6, confidence: 1, extEntry: "fixture-entry"},
		{id: "unbound", confidence: 1},
		{id: "zero-subject", subject: 0, confidence: 1},
		{id: "negative-subject", subject: -1, confidence: 1},
		{id: "agent", subject: 7, origin: "agent", want: "agent"},
		{id: "mapped", subject: 8, origin: "mapping", want: "mapping"},
		{id: "already-auto", subject: 9, confidence: 1, origin: "auto", want: "auto"},
	}
	for _, column := range []string{
		"status_lock", "title_lock", "title_sort_lock", "summary_lock", "reading_direction_lock",
		"publisher_lock", "age_rating_lock", "language_lock", "total_book_count_lock", "release_date_lock",
		"genres_lock", "tags_lock", "authors_lock", "alternate_titles_lock", "links_lock", "sharing_labels_lock", "nsfw_lock",
	} {
		rows = append(rows, testRow{id: column, lock: column, subject: 10, confidence: 0.99, want: "manual"})
	}
	for _, row := range rows {
		_, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,'fixture',?,?,?,'','','fixture-scan')`, row.id, row.id, row.id, row.id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.DB().Exec(`
INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_confidence,ext_entry_id,match_origin,updated_at)
VALUES(?,?,?,?,?,'')`, row.id, row.subject, row.confidence, row.extEntry, row.origin)
		if err != nil {
			t.Fatal(err)
		}
		if row.lock != "" {
			if _, err := store.DB().Exec(fmt.Sprintf("UPDATE series_metadata SET %s=1 WHERE series_id=?", row.lock), row.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Simulate an existing pre-v4.1 database that has not executed this one-time migration yet.
	if _, err := store.DB().Exec(`DELETE FROM settings WHERE key=?`, legacyMatchOriginMigrationKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		reopened, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			var origin string
			err := reopened.DB().QueryRow("SELECT match_origin FROM series_metadata WHERE series_id=?", row.id).Scan(&origin)
			if err != nil || origin != row.want {
				t.Errorf("pass %d, %s: match_origin = %q, want %q, err = %v", pass, row.id, origin, row.want, err)
			}
		}
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenMigratesLegacyToV2(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE libraries (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 root_cid TEXT NOT NULL UNIQUE,
 enabled INTEGER NOT NULL DEFAULT 1,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 last_scan_started_at TEXT,
 last_scan_completed_at TEXT,
 last_scan_status TEXT NOT NULL DEFAULT 'never',
 last_scan_error TEXT NOT NULL DEFAULT ''
);
INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at)
VALUES('l_MTIzNDU','Legacy115','12345',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
CREATE TABLE series (
 id TEXT PRIMARY KEY,
 library_id TEXT NOT NULL,
 cid TEXT NOT NULL,
 name TEXT NOT NULL,
 relative_path TEXT NOT NULL,
 file_modified_at TEXT,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 seen_scan_id TEXT NOT NULL,
 UNIQUE(library_id, cid)
);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, item := range []struct {
		table  string
		column string
	}{
		{"libraries", "one_shot"},
		{"libraries", "provider_type"},
		{"libraries", "webdav_account_id"},
		{"libraries", "root_path"},
		{"series", "one_shot"},
		{"auth_admin", "password_hash"},
		{"auth_sessions", "token_hash"},
		{"auth_api_keys", "key_hash"},
		{"webdav_accounts", "base_url"},
		{"series_metadata", "bgm_subject_id"},
		{"series_metadata", "is_nsfw"},
		{"series_metadata", "nsfw_lock"},
		{"series_genres", "genre"},
		{"series_tags", "tag"},
		{"series_authors", "name"},
		{"bangumi_scrape_runs", "matched_count"},
		{"book_read_progress", "book_id"},
		{"book_read_progress", "page"},
		{"book_read_progress", "read_date"},
		{"book_page_progress", "last_loaded_page"},
		{"client_settings", "allow_unauthenticated"},
		{"zip_indexes", "index_duration_ns"},
		{"series_thumbnails", "generation_duration_ns"},
		{"book_download_stats", "duration_ns"},
		{"maintenance_runs", "operation"},
	} {
		exists, err := columnExists(store.DB(), item.table, item.column)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("%s.%s was not migrated", item.table, item.column)
		}
	}

	lib, err := store.Library(t.Context(), "l_MTIzNDU")
	if err != nil {
		t.Fatalf("read migrated legacy library: %v", err)
	}
	if lib.ProviderType != Provider115 || lib.RootCID != "12345" {
		t.Fatalf("unexpected migrated library: %+v", lib)
	}
}

func TestOpenMigratesEarlyV2SeriesMetadataWithoutNSFWColumn(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "early-v2.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE libraries (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 provider_type TEXT NOT NULL DEFAULT '115',
 root_cid TEXT NOT NULL UNIQUE,
 webdav_account_id TEXT NOT NULL DEFAULT '',
 root_path TEXT NOT NULL DEFAULT '',
 enabled INTEGER NOT NULL DEFAULT 1,
 one_shot INTEGER NOT NULL DEFAULT 0,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 last_scan_started_at TEXT,
 last_scan_completed_at TEXT,
 last_scan_status TEXT NOT NULL DEFAULT 'never',
 last_scan_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE series (
 id TEXT PRIMARY KEY,
 library_id TEXT NOT NULL,
 cid TEXT NOT NULL,
 name TEXT NOT NULL,
 relative_path TEXT NOT NULL,
 one_shot INTEGER NOT NULL DEFAULT 0,
 file_modified_at TEXT,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 seen_scan_id TEXT NOT NULL,
 UNIQUE(library_id, cid)
);
CREATE TABLE series_metadata (
 series_id TEXT PRIMARY KEY,
 bgm_subject_id INTEGER,
 scrape_status TEXT NOT NULL DEFAULT 'none',
 scrape_confidence REAL NOT NULL DEFAULT 0,
 scrape_synced_at TEXT,
 cover_source TEXT NOT NULL DEFAULT 'auto',
 bgm_cover_url TEXT NOT NULL DEFAULT '',
 bgm_cover_path TEXT NOT NULL DEFAULT '',
 bgm_score REAL,
 status TEXT NOT NULL DEFAULT 'ONGOING',
 status_lock INTEGER NOT NULL DEFAULT 0,
 title TEXT NOT NULL DEFAULT '',
 title_lock INTEGER NOT NULL DEFAULT 0,
 title_sort TEXT NOT NULL DEFAULT '',
 title_sort_lock INTEGER NOT NULL DEFAULT 0,
 summary TEXT NOT NULL DEFAULT '',
 summary_lock INTEGER NOT NULL DEFAULT 0,
 reading_direction TEXT NOT NULL DEFAULT 'LEFT_TO_RIGHT',
 reading_direction_lock INTEGER NOT NULL DEFAULT 0,
 publisher TEXT NOT NULL DEFAULT '',
 publisher_lock INTEGER NOT NULL DEFAULT 0,
 age_rating INTEGER,
 age_rating_lock INTEGER NOT NULL DEFAULT 0,
 language TEXT NOT NULL DEFAULT '',
 language_lock INTEGER NOT NULL DEFAULT 0,
 total_book_count INTEGER,
 total_book_count_lock INTEGER NOT NULL DEFAULT 0,
 release_date TEXT NOT NULL DEFAULT '',
 release_date_lock INTEGER NOT NULL DEFAULT 0,
 genres_json TEXT NOT NULL DEFAULT '[]',
 genres_lock INTEGER NOT NULL DEFAULT 0,
 tags_json TEXT NOT NULL DEFAULT '[]',
 tags_lock INTEGER NOT NULL DEFAULT 0,
 authors_json TEXT NOT NULL DEFAULT '[]',
 authors_lock INTEGER NOT NULL DEFAULT 0,
 alternate_titles_json TEXT NOT NULL DEFAULT '[]',
 alternate_titles_lock INTEGER NOT NULL DEFAULT 0,
 links_json TEXT NOT NULL DEFAULT '[]',
 links_lock INTEGER NOT NULL DEFAULT 0,
 sharing_labels_json TEXT NOT NULL DEFAULT '[]',
 sharing_labels_lock INTEGER NOT NULL DEFAULT 0,
 updated_at TEXT NOT NULL
);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open(early-v2.db) failed: %v", err)
	}
	defer store.Close()

	for _, col := range []string{"is_nsfw", "nsfw_lock"} {
		ok, err := columnExists(store.DB(), "series_metadata", col)
		if err != nil || !ok {
			t.Fatalf("expected series_metadata.%s after migration, ok=%v err=%v", col, ok, err)
		}
	}
}

func TestOpenMigratesSparseBookMetadataAndOneShots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "legacy-books.db")
	old, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.UpsertLibrary(ctx, Library{ID: "legacy", Name: "Legacy", RootCID: "root", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, old, "legacy", "work", "Work", make([]catalogBookTime, 1))
	collection, err := old.CreateCollection(ctx, "Legacy collection", false, []string{"work"})
	if err != nil {
		t.Fatal(err)
	}
	var collectionRowID int64
	if err := old.DB().QueryRowContext(ctx, `SELECT rowid FROM collections WHERE id=?`, collection.ID).Scan(&collectionRowID); err != nil {
		t.Fatal(err)
	}
	dropSeriesBooksMetadataFixture(t, old)
	if _, err := old.DB().ExecContext(ctx, `
DROP INDEX idx_series_effective_oneshot;
DROP TRIGGER IF EXISTS fk115_shelf_series_update;
DROP TRIGGER trg_union_book_metadata_mapping_insert;
DROP TABLE book_metadata;
DROP TABLE book_thumbnails;
ALTER TABLE libraries DROP COLUMN oneshots_directory;
ALTER TABLE series DROP COLUMN one_shot_override;
`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		store, err := Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		lib, err := store.LibraryBasic(ctx, "legacy")
		if err != nil || lib.OneshotsDirectory != "" {
			t.Fatalf("legacy library = %+v, %v", lib, err)
		}
		series, err := store.SeriesByID(ctx, "work")
		if err != nil || series.OneShotOverride || series.BooksCount != 1 {
			t.Fatalf("legacy series = %+v, %v", series, err)
		}
		if _, ok, err := store.BookMetadataByID(ctx, "work-book-a"); err != nil || ok {
			t.Fatalf("migration backfilled book metadata: found=%t, err=%v", ok, err)
		}
		var thumbnails, indexes int
		if err := store.DB().QueryRowContext(ctx, `
SELECT (SELECT count(*) FROM book_thumbnails), (SELECT count(*) FROM sqlite_master
 WHERE type='index' AND name IN ('idx_book_metadata_bgm','idx_book_metadata_ext'))`).Scan(&thumbnails, &indexes); err != nil || thumbnails != 0 || indexes != 2 {
			t.Fatalf("migration thumbnails=%d indexes=%d err=%v", thumbnails, indexes, err)
		}
		migrated, err := store.CollectionByRowID(ctx, collectionRowID)
		if err != nil || migrated.ID != collection.ID || len(migrated.SeriesIDs) != 1 || migrated.SeriesIDs[0] != "work" {
			t.Fatalf("legacy collection = %+v, %v", migrated, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTrackerEpisodeColumnsUpgradeAndReopen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "tracker-upgrade.db")
	open := func() *Store {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	s := open()
	r1aLibrary(t, s, "catalog", true)
	seedV33Book(t, s, "catalog", "work", "book")
	r1aExec(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES('work',101,?)`, nowText())
	if err := s.UpsertBangumiTrackerRecord(ctx, BangumiTrackerRecord{BgmSubjectID: 101, SeriesID: "work", Status: "synced", RemoteVolStatus: 2}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, s, `ALTER TABLE bangumi_tracker_records DROP COLUMN remote_ep_status`)
	r1aExec(t, s, `ALTER TABLE bangumi_tracker_records DROP COLUMN last_local_ep`)
	r1aExec(t, s, `ALTER TABLE series_metadata DROP COLUMN total_episode_count`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	rec, ok, err := s.BangumiTrackerRecordBySubject(ctx, 101)
	if err != nil || !ok || rec.RemoteVolStatus != 2 || rec.RemoteEpStatus != 0 || rec.LastLocalEp != 0 {
		t.Fatalf("upgraded legacy tracker record = %+v, %v, %v", rec, ok, err)
	}
	series, err := s.SeriesByID(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := s.SeriesMetadataByID(ctx, series)
	if err != nil || meta.TotalEpisodeCount != nil {
		t.Fatalf("upgraded legacy episode count = %v, %v", meta.TotalEpisodeCount, err)
	}

	rec.RemoteEpStatus, rec.LastLocalEp = 22, 20
	if err := s.UpsertBangumiTrackerRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	count := 50
	if _, err := s.ApplyScrapedMetadata(ctx, series, ScrapedMetadata{SubjectID: 101, TotalEpisodeCount: &count}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyScrapedMetadata(ctx, series, ScrapedMetadata{SubjectID: 101, Summary: "Refresh without chapter count"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	rec, ok, err = s.BangumiTrackerRecordBySubject(ctx, 101)
	if err != nil || !ok || rec.RemoteVolStatus != 2 || rec.RemoteEpStatus != 22 || rec.LastLocalEp != 20 {
		t.Fatalf("tracker record after reopening = %+v, %v, %v", rec, ok, err)
	}
	meta, err = s.SeriesMetadataByID(ctx, series)
	if err != nil || meta.TotalEpisodeCount == nil || *meta.TotalEpisodeCount != count {
		t.Fatalf("episode count after partial refresh and reopening = %+v, %v", meta, err)
	}
}

func TestLowBandwidthMigrationPreservesExistingUsers(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	if _, err := s.ClaimAdmin(ctx, "existing-owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	user, err := s.CreateUser(ctx, CreateUserInput{Username: "existing-reader", Password: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("ALTER TABLE users DROP COLUMN low_bandwidth_mode"); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(s.db); err != nil {
		t.Fatal(err)
	}
	for id, name := range map[string]string{PrimaryAdminUserID: "existing-owner", user.ID: user.Username} {
		u, err := s.UserByID(ctx, id)
		if err != nil || u.Username != name {
			t.Fatalf("user %s after upgrade: %+v, %v", id, u, err)
		}
		mode, policy, err := s.UserLowBandwidth(ctx, id)
		if err != nil || mode != nil || policy != "off" {
			t.Fatalf("new preference defaults: mode=%v policy=%q err=%v", mode, policy, err)
		}
	}
	mode := false
	if _, err := s.UpdateUserPreferences(ctx, user.ID, nil, nil, &mode, false); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(s.db); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.UserLowBandwidth(ctx, user.ID)
	if err != nil || got == nil || *got {
		t.Fatalf("explicit false after repeat migration: %v, %v", got, err)
	}
}

func TestOpenSingleConnMigrationCacheSizePoolRestored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cache-size-pool.db")
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	store, err := OpenWithLogger(path, logger)
	if err != nil {
		t.Fatalf("OpenWithLogger: %v", err)
	}
	defer store.Close()

	logs := logBuf.String()
	for _, want := range []string{"open_sqlite", "schema_and_migrations", "database migration complete", "database ready", "duration_ms"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("startup logs missing %q:\n%s", want, logs)
		}
	}

	// Acquire all 8 pooled connections simultaneously so SQLite opens every slot in the pool
	// and verify none retain the temporary migration cache_size (-65536).
	const poolSize = 8
	conns := make([]*sql.Conn, 0, poolSize)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for i := range poolSize {
		c, err := store.DB().Conn(ctx)
		if err != nil {
			t.Fatalf("acquire conn %d: %v", i, err)
		}
		conns = append(conns, c)
		var cacheSize int
		if err := c.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil {
			t.Fatalf("query PRAGMA cache_size on conn %d: %v", i, err)
		}
		if cacheSize != defaultSQLiteCacheSizeKB {
			t.Fatalf("conn %d PRAGMA cache_size = %d, want %d", i, cacheSize, defaultSQLiteCacheSizeKB)
		}
	}
}

func TestOpenWithFTSStartDelayClosesPromptly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fts-delay.db")
	store, err := OpenWithOptions(path, OpenOptions{FTSStartDelay: 10 * time.Second})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	started := time.Now()
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Close waited %v for delayed FTS worker; want immediate cancellation", elapsed)
	}
}

func TestBackfillLegacyMatchOriginZeroWriteOnSecondOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy-origin-once.db")

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := store.GetSetting(ctx, legacyMatchOriginMigrationKey)
	if err != nil || marker != "1" {
		t.Fatalf("migration marker after first open = %q, err = %v", marker, err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", RootCID: "r1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s-later','lib1','c-later','Later','Later','','','scan');
INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_confidence,ext_entry_id,match_origin,updated_at)
VALUES('s-later',42,1.0,'','','');
CREATE TRIGGER forbid_legacy_origin_update BEFORE UPDATE OF match_origin ON series_metadata
BEGIN
  SELECT RAISE(ABORT, 'backfillLegacyMatchOrigin must not write on subsequent opens');
END;
CREATE TRIGGER forbid_legacy_origin_marker_write BEFORE UPDATE ON settings
WHEN NEW.key='migration_v41_legacy_match_origin_done'
BEGIN
  SELECT RAISE(ABORT, 'backfillLegacyMatchOrigin marker must not be rewritten');
END;`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening must skip backfillLegacyMatchOrigin completely without triggering any write.
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("second Open unexpectedly wrote during backfillLegacyMatchOrigin: %v", err)
	}
	defer reopened.Close()

	var origin string
	if err := reopened.DB().QueryRow(`SELECT match_origin FROM series_metadata WHERE series_id='s-later'`).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		t.Fatalf("second open unexpectedly backfilled match_origin=%q", origin)
	}

	// Ultimate zero-write-transaction proof: running backfillLegacyMatchOrigin on a read-only
	// SQLite connection must return nil without even opening a write transaction.
	roDSN := SQLiteFileURI(path, "mode=ro&_pragma=busy_timeout(5000)")
	roDB, err := sql.Open("sqlite", roDSN)
	if err != nil {
		t.Fatalf("open read-only sqlite: %v", err)
	}
	defer roDB.Close()
	if err := backfillLegacyMatchOrigin(roDB); err != nil {
		t.Fatalf("backfillLegacyMatchOrigin attempted a write on read-only DB after marker was set: %v", err)
	}

	// Verify helper handles restore failure gracefully by reopening cleanly.
	closedDB, err := sql.Open("sqlite", SQLiteFileURI(path, "_pragma=cache_size(-16384)"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closedDB.Close()
	recovered, err := restoreMigrationCacheSize(closedDB, SQLiteFileURI(path, "_pragma=cache_size(-16384)"))
	if err != nil {
		t.Fatalf("restoreMigrationCacheSize fallback reopen failed: %v", err)
	}
	defer recovered.Close()
	var recoveredCache int
	if err := recovered.QueryRowContext(context.Background(), "PRAGMA cache_size").Scan(&recoveredCache); err != nil || recoveredCache != defaultSQLiteCacheSizeKB {
		t.Fatalf("recovered PRAGMA cache_size = %d, err = %v", recoveredCache, err)
	}
}
