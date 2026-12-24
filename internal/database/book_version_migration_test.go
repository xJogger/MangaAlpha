package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

func TestCanonicalizeDerivedBookVersionAndFiveTableMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// 1. Direct unit tests for canonicalizeDerivedBookVersion covering Windows drive letters,
	// nanosecond truncation, abnormal (<1971 / >now+24h) times, union backfill, and negative
	// protection against genuine file replacements.
	winBook := upgradeBookVerRow{
		id:             "b_win_nano",
		libraryID:      "l_local",
		fileID:         `local:C:\Manga\a.cbz`,
		name:           "a.cbz",
		size:           8192,
		sha1:           "deadbeef01",
		fileModifiedAt: sql.NullString{String: "2024-05-01T12:34:56.789Z", Valid: true},
	}
	wantWinVer := `local:C:\Manga\a.cbz:zip:8192:deadbeef01:2024-05-01T12:34:56.789Z`

	// Sub-millisecond truncation (Windows drive letter + colons in path & timestamp).
	got, ok := canonicalizeDerivedBookVersion(
		`local:C:\Manga\a.cbz:zip:8192:deadbeef01:2024-05-01T12:34:56.789123456Z`,
		winBook, false, now,
	)
	if !ok || got != wantWinVer {
		t.Fatalf("windows nano truncation = (%q, %v), want (%q, true)", got, ok, wantWinVer)
	}

	// Trailing-zero millisecond normalization (.000123Z -> .000Z -> RFC3339Nano strips .000).
	winZeroMS := winBook
	winZeroMS.fileModifiedAt = sql.NullString{String: "2024-05-01T12:34:56.000Z", Valid: true}
	wantWinZeroVer := `local:C:\Manga\a.cbz:zip:8192:deadbeef01:2024-05-01T12:34:56Z`
	got, ok = canonicalizeDerivedBookVersion(
		`local:C:\Manga\a.cbz:zip:8192:deadbeef01:2024-05-01T12:34:56.000987654Z`,
		winZeroMS, false, now,
	)
	if !ok || got != wantWinZeroVer {
		t.Fatalf("zero-ms truncation = (%q, %v), want (%q, true)", got, ok, wantWinZeroVer)
	}

	// Already canonical -> no-op.
	if got, ok := canonicalizeDerivedBookVersion(wantWinVer, winBook, false, now); ok || got != "" {
		t.Fatalf("already canonical should not change: (%q, %v)", got, ok)
	}

	// Abnormal pre-1971 and future timestamps sanitized to NULL.
	nullBook := winBook
	nullBook.fileModifiedAt = sql.NullString{}
	wantNullVer := `local:C:\Manga\a.cbz:zip:8192:deadbeef01:`
	for _, badTS := range []string{"1970-01-01T00:00:00Z", "0001-01-01T00:00:00Z", "2099-05-01T00:00:00Z"} {
		got, ok := canonicalizeDerivedBookVersion(wantNullVer+badTS, nullBook, false, now)
		if !ok || got != wantNullVer {
			t.Fatalf("abnormal timestamp %q = (%q, %v), want (%q, true)", badTS, got, ok, wantNullVer)
		}
	}

	// Genuine replacement: same size & sha1, different valid timestamp -> MUST NOT be rewritten!
	for _, isUnion := range []bool{false, true} {
		got, ok := canonicalizeDerivedBookVersion(
			`local:C:\Manga\a.cbz:zip:8192:deadbeef01:2024-04-01T09:00:00Z`,
			winBook, isUnion, now,
		)
		if ok || got != "" {
			t.Fatalf("genuine replaced file (isUnion=%v) must not be modified: (%q, %v)", isUnion, got, ok)
		}
	}

	// Different size / sha1 / format / file_id -> MUST NOT be rewritten!
	for _, stale := range []string{
		`local:C:\Manga\a.cbz:zip:9999:deadbeef01:2024-05-01T12:34:56.789123456Z`,
		`local:C:\Manga\a.cbz:zip:8192:other_sha1:2024-05-01T12:34:56.789123456Z`,
		`local:C:\Manga\a.cbz:rar:8192:deadbeef01:2024-05-01T12:34:56.789123456Z`,
		`local:D:\Manga\a.cbz:zip:8192:deadbeef01:2024-05-01T12:34:56.789123456Z`,
	} {
		if got, ok := canonicalizeDerivedBookVersion(stale, winBook, true, now); ok || got != "" {
			t.Fatalf("mismatched prefix %q must not be modified: (%q, %v)", stale, got, ok)
		}
	}

	// Union virtual book Condition B: empty or invalid oldMod backfilled with source valid timestamp.
	unionBook := upgradeBookVerRow{
		id:             "b_union",
		libraryID:      "l_union",
		fileID:         `union:C:\Manga\u.cbz`,
		name:           "u.cbz",
		size:           4096,
		sha1:           "",
		fileModifiedAt: sql.NullString{String: "2024-05-01T12:34:56.000Z", Valid: true},
	}
	wantUnionVer := `union:C:\Manga\u.cbz:zip:4096::2024-05-01T12:34:56Z`
	for _, oldUnion := range []string{
		`union:C:\Manga\u.cbz:zip:4096::`,
		`union:C:\Manga\u.cbz:zip:4096::1970-01-01T00:00:00Z`,
	} {
		got, ok := canonicalizeDerivedBookVersion(oldUnion, unionBook, true, now)
		if !ok || got != wantUnionVer {
			t.Fatalf("union backfill %q = (%q, %v), want (%q, true)", oldUnion, got, ok, wantUnionVer)
		}
		// Physical book with empty/invalid oldMod and non-empty targetMod MUST NOT match Condition B.
		if gotPhys, okPhys := canonicalizeDerivedBookVersion(oldUnion, unionBook, false, now); okPhys || gotPhys != "" {
			t.Fatalf("physical book must not match Condition B for %q: (%q, %v)", oldUnion, gotPhys, okPhys)
		}
	}

	// 2. End-to-end 5-table migration test on SQLite covering:
	//    - Windows drive letter + nanosecond timestamp across ALL 5 tables
	//    - Abnormal (<1971) timestamp sanitized to NULL
	//    - Same-size different valid timestamp genuine replacement untouched in ALL 5 tables
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "five-tables.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_win", Name: "WinLib", ProviderType: ProviderLocal, RootCID: `local:C:\Manga`, RootPath: `C:\Manga`, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	const ts = "2025-01-01T00:00:00.000Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_nano',     '00000000000S1', 'l_win', 'c1', 'Nano Series',     'nano',     2, ?, ?, 'scan'),
  ('s_badtime',  '00000000000S2', 'l_win', 'c2', 'BadTime Series',  'badtime',  1, ?, ?, 'scan'),
  ('s_replaced', '00000000000S3', 'l_win', 'c3', 'Replaced Series', 'replaced', 2, ?, ?, 'scan');

INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id,epub_layout,epub_layout_version,reading_dir_hint) VALUES
  ('b_nano_cbz',  '00000000000B1', 's_nano',     'l_win', 'local:C:\Manga\a.cbz',  'c1', 'a.cbz',  8192, '', 'sha1a', '2024-05-01T12:34:56.789Z', 1, ?, ?, 'scan', '',      '', ''),
  ('b_nano_epub', '00000000000B2', 's_nano',     'l_win', 'local:C:\Manga\a.epub', 'c1', 'a.epub', 4096, '', 'sha1e', '2024-05-01T12:34:56.789Z', 2, ?, ?, 'scan', 'comic', 'local:C:\Manga\a.epub:epub:4096:sha1e:2024-05-01T12:34:56.789123456Z', 'rtl'),
  ('b_bad_cbz',   '00000000000B3', 's_badtime',  'l_win', 'local:C:\Manga\b.cbz',  'c2', 'b.cbz',  2048, '', 'sha1b', NULL,                       1, ?, ?, 'scan', '',      '', ''),
  ('b_rep_cbz',   '00000000000B4', 's_replaced', 'l_win', 'local:C:\Manga\r.cbz',  'c3', 'r.cbz',  8192, '', 'sha1r', '2024-06-01T00:00:00.000Z', 1, ?, ?, 'scan', '',      '', ''),
  ('b_rep_epub',  '00000000000B5', 's_replaced', 'l_win', 'local:C:\Manga\r.epub', 'c3', 'r.epub', 4096, '', 'sha1x', '2024-06-01T00:00:00.000Z', 2, ?, ?, 'scan', 'comic', 'local:C:\Manga\r.epub:epub:4096:sha1x:2024-04-01T00:00:00Z', 'rtl');

INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('s_nano',     'b_nano_cbz', 'local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789123456Z', 's1.jpg', 'image/jpeg', 100, 150, 512, ?, ?),
  ('s_badtime',  'b_bad_cbz',  'local:C:\Manga\b.cbz:zip:2048:sha1b:1970-01-01T00:00:00Z',           's2.jpg', 'image/jpeg', 100, 150, 512, ?, ?),
  ('s_replaced', 'b_rep_cbz',  'local:C:\Manga\r.cbz:zip:8192:sha1r:2024-04-01T00:00:00Z',           's3.jpg', 'image/jpeg', 100, 150, 512, ?, ?);

INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('b_nano_cbz', 'local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789123456Z', 'b1.jpg', 'image/jpeg', 100, 150, 512, ?, ?),
  ('b_bad_cbz',  'local:C:\Manga\b.cbz:zip:2048:sha1b:1969-12-31T23:59:59Z',           'b2.jpg', 'image/jpeg', 100, 150, 512, ?, ?),
  ('b_rep_cbz',  'local:C:\Manga\r.cbz:zip:8192:sha1r:2024-04-01T00:00:00Z',           'b3.jpg', 'image/jpeg', 100, 150, 512, ?, ?);

INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_nano_cbz', 'local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789123456Z', 24, '[]', ?, ?),
  ('b_bad_cbz',  'local:C:\Manga\b.cbz:zip:2048:sha1b:0001-01-01T00:00:00Z',           12, '[]', ?, ?),
  ('b_rep_cbz',  'local:C:\Manga\r.cbz:zip:8192:sha1r:2024-04-01T00:00:00Z',           18, '[]', ?, ?);

INSERT INTO book_metadata(book_id,title,comicinfo_version,comicinfo_status,updated_at) VALUES
  ('b_nano_cbz', 'Nano Vol',     'local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789123456Z', 'parsed', ?),
  ('b_bad_cbz',  'BadTime Vol',  'local:C:\Manga\b.cbz:zip:2048:sha1b:1970-01-01T00:00:00Z',           'absent', ?),
  ('b_rep_cbz',  'Replaced Vol', 'local:C:\Manga\r.cbz:zip:8192:sha1r:2024-04-01T00:00:00Z',           'parsed', ?),
  ('b_nano_epub','Empty CI',     '',                                                                   '',       ?);
`,
		ts, ts, ts, ts, ts, ts,
		ts, ts, ts, ts, ts, ts, ts, ts, ts, ts,
		ts, ts, ts, ts, ts, ts,
		ts, ts, ts, ts, ts, ts,
		ts, ts, ts, ts, ts, ts,
		ts, ts, ts, ts,
	); err != nil {
		t.Fatalf("seed 5-table fixture: %v", err)
	}

	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	changedOldVers, err := migrateBookDerivedVersions(ctx, conn, now, nil)
	_ = conn.Close()
	if err != nil {
		t.Fatalf("migrateBookDerivedVersions: %v", err)
	}

	const (
		wantNanoCBZ  = `local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789Z`
		wantNanoEPUB = `local:C:\Manga\a.epub:epub:4096:sha1e:2024-05-01T12:34:56.789Z`
		wantBadCBZ   = `local:C:\Manga\b.cbz:zip:2048:sha1b:`
		wantRepCBZ   = `local:C:\Manga\r.cbz:zip:8192:sha1r:2024-04-01T00:00:00Z`
		wantRepEPUB  = `local:C:\Manga\r.epub:epub:4096:sha1x:2024-04-01T00:00:00Z`
	)

	assertScalar := func(query string, arg any, want string) {
		t.Helper()
		var got string
		if err := store.DB().QueryRowContext(ctx, query, arg).Scan(&got); err != nil {
			t.Fatalf("%s (%v): %v", query, arg, err)
		}
		if got != want {
			t.Fatalf("%s (%v) = %q, want %q", query, arg, got, want)
		}
	}

	// Table 1: series_thumbnails
	assertScalar(`SELECT source_version FROM series_thumbnails WHERE series_id=?`, "s_nano", wantNanoCBZ)
	assertScalar(`SELECT source_version FROM series_thumbnails WHERE series_id=?`, "s_badtime", wantBadCBZ)
	assertScalar(`SELECT source_version FROM series_thumbnails WHERE series_id=?`, "s_replaced", wantRepCBZ)

	// Table 2: book_thumbnails
	assertScalar(`SELECT source_version FROM book_thumbnails WHERE book_id=?`, "b_nano_cbz", wantNanoCBZ)
	assertScalar(`SELECT source_version FROM book_thumbnails WHERE book_id=?`, "b_bad_cbz", wantBadCBZ)
	assertScalar(`SELECT source_version FROM book_thumbnails WHERE book_id=?`, "b_rep_cbz", wantRepCBZ)

	// Table 3: zip_indexes
	assertScalar(`SELECT version FROM zip_indexes WHERE book_id=?`, "b_nano_cbz", wantNanoCBZ)
	assertScalar(`SELECT version FROM zip_indexes WHERE book_id=?`, "b_bad_cbz", wantBadCBZ)
	assertScalar(`SELECT version FROM zip_indexes WHERE book_id=?`, "b_rep_cbz", wantRepCBZ)

	// Table 4: book_metadata.comicinfo_version
	assertScalar(`SELECT comicinfo_version FROM book_metadata WHERE book_id=?`, "b_nano_cbz", wantNanoCBZ)
	assertScalar(`SELECT comicinfo_version FROM book_metadata WHERE book_id=?`, "b_bad_cbz", wantBadCBZ)
	assertScalar(`SELECT comicinfo_version FROM book_metadata WHERE book_id=?`, "b_rep_cbz", wantRepCBZ)
	assertScalar(`SELECT comicinfo_version FROM book_metadata WHERE book_id=?`, "b_nano_epub", "")

	// Table 5: books.epub_layout_version
	assertScalar(`SELECT epub_layout_version FROM books WHERE id=?`, "b_nano_epub", wantNanoEPUB)
	assertScalar(`SELECT epub_layout_version FROM books WHERE id=?`, "b_rep_epub", wantRepEPUB)

	// Verify changedOldVers captured the 3 aligned books and excluded genuine replaced books.
	if changedOldVers["b_nano_cbz"] != `local:C:\Manga\a.cbz:zip:8192:sha1a:2024-05-01T12:34:56.789123456Z` {
		t.Fatalf("changedOldVers[b_nano_cbz] = %q", changedOldVers["b_nano_cbz"])
	}
	if changedOldVers["b_nano_epub"] != `local:C:\Manga\a.epub:epub:4096:sha1e:2024-05-01T12:34:56.789123456Z` {
		t.Fatalf("changedOldVers[b_nano_epub] = %q", changedOldVers["b_nano_epub"])
	}
	if _, ok := changedOldVers["b_bad_cbz"]; !ok {
		t.Fatal("changedOldVers missing b_bad_cbz")
	}
	if _, leaked := changedOldVers["b_rep_cbz"]; leaked {
		t.Fatalf("genuine replaced book b_rep_cbz must not appear in changedOldVers: %v", changedOldVers)
	}
	if _, leaked := changedOldVers["b_rep_epub"]; leaked {
		t.Fatalf("genuine replaced book b_rep_epub must not appear in changedOldVers: %v", changedOldVers)
	}
}

func TestBookVersionMigrationQueryPlansNoScanNoTempBTree(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "plan-check.db")

	store, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_a", Name: "PhysA", ProviderType: ProviderLocal, RootCID: "local:a", RootPath: "/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_b", Name: "PhysB", ProviderType: ProviderLocal, RootCID: "local:b", RootPath: "/b", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	const ts = "2025-05-01T00:00:00.000Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_a', '0000000000SA1', 'l_a', 'ca', 'Plan Work', 'plan-work', 2, ?, ?, 's'),
  ('s_b', '0000000000SB1', 'l_b', 'cb', 'Plan Work', 'plan-work', 2, ?, ?, 's');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id,epub_layout,epub_layout_version,reading_dir_hint) VALUES
  ('b_a1', '0000000000BA1', 's_a', 'l_a', 'local:a/1.cbz',  'ca', '1.cbz',  4096, '', 's1', '2024-05-01T12:34:56.123Z', 1, ?, ?, 's', '',      '', ''),
  ('b_a2', '0000000000BA2', 's_a', 'l_a', 'local:a/2.epub', 'ca', '2.epub', 4096, '', 's2', '2024-05-01T12:34:56.123Z', 2, ?, ?, 's', 'comic', 'local:a/2.epub:epub:4096:s2:2024-05-01T12:34:56.123456789Z', 'rtl'),
  ('b_b1', '0000000000BB1', 's_b', 'l_b', 'local:b/1.cbz',  'cb', '1.cbz',  4096, '', 's1', '2024-05-01T12:34:56.123Z', 1, ?, ?, 's', '',      '', '');
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('s_a','b_a1','local:a/1.cbz:zip:4096:s1:2024-05-01T12:34:56.123456789Z','st.jpg','image/jpeg',100,150,512,?,?);
INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES('b_a1','local:a/1.cbz:zip:4096:s1:2024-05-01T12:34:56.123456789Z','bt.jpg','image/jpeg',100,150,512,?,?);
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b_a1','local:a/1.cbz:zip:4096:s1:2024-05-01T12:34:56.123456789Z',20,'[]',?,?);
INSERT INTO book_metadata(book_id,title,comicinfo_version,comicinfo_status,updated_at)
VALUES('b_a1','Vol 1','local:a/1.cbz:zip:4096:s1:2024-05-01T12:34:56.123456789Z','parsed',?);
`, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "UnionPlan", true, []string{"l_a", "l_b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
DELETE FROM zip_indexes WHERE book_id NOT IN ('b_a1');
DELETE FROM settings WHERE key = ?`, bookVersionV2SettingKey); err != nil {
		t.Fatal(err)
	}
	requireNoPlannerStats(t, store)

	// 1. Explicit EXPLAIN QUERY PLAN assertions for every 5-table migration query + Kobo helpers.
	type planCheck struct {
		name        string
		query       string
		args        []any
		mustContain []string
	}
	checks := []planCheck{
		{
			name:        "series_thumbnails_scan",
			query:       `SELECT rowid, source_book_id, source_version FROM series_thumbnails WHERE rowid > ? ORDER BY rowid ASC LIMIT ?`,
			args:        []any{int64(0), 5000},
			mustContain: []string{"SEARCH series_thumbnails USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "series_thumbnails_update",
			query:       `UPDATE series_thumbnails SET source_version=? WHERE rowid=?`,
			args:        []any{"v", int64(1)},
			mustContain: []string{"SEARCH series_thumbnails USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "book_thumbnails_scan",
			query:       `SELECT rowid, book_id, source_version FROM book_thumbnails WHERE rowid > ? ORDER BY rowid ASC LIMIT ?`,
			args:        []any{int64(0), 5000},
			mustContain: []string{"SEARCH book_thumbnails USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "book_thumbnails_update",
			query:       `UPDATE book_thumbnails SET source_version=? WHERE rowid=?`,
			args:        []any{"v", int64(1)},
			mustContain: []string{"SEARCH book_thumbnails USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "zip_indexes_covering_scan",
			query:       `SELECT book_id, version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id > ? ORDER BY book_id ASC LIMIT ?`,
			args:        []any{"", 5000},
			mustContain: []string{"SEARCH zip_indexes USING COVERING INDEX idx_zip_indexes_summary"},
		},
		{
			name:        "zip_indexes_update",
			query:       `UPDATE zip_indexes SET version=? WHERE book_id=?`,
			args:        []any{"v", "b_a1"},
			mustContain: []string{"SEARCH zip_indexes USING INDEX sqlite_autoindex_zip_indexes_1"},
		},
		{
			name:        "book_metadata_scan",
			query:       `SELECT rowid, book_id, comicinfo_version FROM book_metadata WHERE rowid > ? ORDER BY rowid ASC LIMIT ?`,
			args:        []any{int64(0), 5000},
			mustContain: []string{"SEARCH book_metadata USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "book_metadata_update",
			query:       `UPDATE book_metadata SET comicinfo_version=? WHERE rowid=?`,
			args:        []any{"v", int64(1)},
			mustContain: []string{"SEARCH book_metadata USING INTEGER PRIMARY KEY"},
		},
		{
			name:        "books_epub_partial_index_scan",
			query:       `SELECT id, library_id, file_id, name, size, sha1, file_modified_at, epub_layout_version FROM books INDEXED BY idx_books_epub_state_nonempty WHERE (epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>'') AND id > ? ORDER BY id ASC LIMIT ?`,
			args:        []any{"", 5000},
			mustContain: []string{"SEARCH books USING INDEX idx_books_epub_state_nonempty"},
		},
		{
			name:        "books_epub_update",
			query:       `UPDATE books SET epub_layout_version=? WHERE id=?`,
			args:        []any{"v", "b_a2"},
			mustContain: []string{"SEARCH books USING INDEX sqlite_autoindex_books_1"},
		},
		{
			name:        "books_batch_pk_lookup",
			query:       `SELECT id, library_id, file_id, name, size, sha1, file_modified_at FROM books WHERE id IN (?,?)`,
			args:        []any{"b_a1", "b_a2"},
			mustContain: []string{"SEARCH books USING INDEX sqlite_autoindex_books_1"},
		},
		{
			name:        "kobo_comic_entitlements_pk_prefix",
			query:       `SELECT device_id,item_type,item_id,revision,is_removed,updated_at FROM kobo_device_entitlements WHERE device_id=? AND item_type='comic' ORDER BY item_id ASC`,
			args:        []any{"dev1"},
			mustContain: []string{"SEARCH kobo_device_entitlements USING INDEX sqlite_autoindex_kobo_device_entitlements_1"},
		},
		{
			name:        "kobo_books_raw_pk_lookup",
			query:       `SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint FROM books b LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id WHERE b.id IN (?,?)`,
			args:        []any{"b_a1", "b_a2"},
			mustContain: []string{"SEARCH b USING INDEX sqlite_autoindex_books_1", "idx_zip_indexes_summary"},
		},
		{
			name: "union_book_sources_winning_reverse_lookup",
			query: `SELECT ubs.source_book_id, ubs.union_book_id
FROM union_book_sources ubs INDEXED BY idx_union_book_sources_src
WHERE ubs.source_book_id IN (?,?)
  AND NOT EXISTS (
    SELECT 1 FROM union_book_sources w
    WHERE w.union_book_id = ubs.union_book_id AND w.priority < ubs.priority
  )`,
			args:        []any{"b_a1", "b_b1"},
			mustContain: []string{"idx_union_book_sources_src", "SEARCH w USING PRIMARY KEY"},
		},
		{
			name:        "kobo_comic_page_maps_by_book_id",
			query:       `SELECT book_id, cache_key FROM kobo_comic_page_maps WHERE book_id IN (?,?)`,
			args:        []any{"b_a1", "b_a2"},
			mustContain: []string{"idx_kobo_comic_page_maps_book"},
		},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			plan, _ := explainRowsR1A(t, store, tc.query, tc.args...)
			up := strings.ToUpper(plan)
			if strings.Contains(up, "TEMP B-TREE") {
				t.Fatalf("%s used TEMP B-TREE:\n%s", tc.name, plan)
			}
			if strings.Contains(up, "SCAN ") {
				t.Fatalf("%s performed table/index SCAN:\n%s", tc.name, plan)
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(plan, want) {
					t.Fatalf("%s plan missing %q:\n%s", tc.name, want, plan)
				}
			}
		})
	}
	// Verify all 5 countBookDerivedVersionRows queries use covering indexes only
	// (zip_indexes strictly via idx_zip_indexes_summary, books EPUB via partial index).
	countChecks := []planCheck{
		{
			name:        "count_series_thumbnails_covering",
			query:       `SELECT COUNT(*) FROM series_thumbnails`,
			mustContain: []string{"USING COVERING INDEX"},
		},
		{
			name:        "count_book_thumbnails_covering",
			query:       `SELECT COUNT(*) FROM book_thumbnails`,
			mustContain: []string{"USING COVERING INDEX"},
		},
		{
			name:        "count_zip_indexes_summary_covering",
			query:       `SELECT COUNT(*) FROM zip_indexes INDEXED BY idx_zip_indexes_summary`,
			mustContain: []string{"USING COVERING INDEX"},
		},
		{
			name:        "count_book_metadata_covering",
			query:       `SELECT COUNT(*) FROM book_metadata`,
			mustContain: []string{"USING COVERING INDEX"},
		},
		{
			name:        "count_books_epub_partial_covering",
			query:       `SELECT COUNT(*) FROM books INDEXED BY idx_books_epub_state_nonempty WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`,
			mustContain: []string{"USING INDEX idx_books_epub_state_nonempty"},
		},
	}
	for _, tc := range countChecks {
		t.Run(tc.name, func(t *testing.T) {
			plan, planRows := explainRowsR1A(t, store, tc.query, tc.args...)
			if strings.Contains(strings.ToUpper(plan), "TEMP B-TREE") {
				t.Fatalf("%s used TEMP B-TREE:\n%s", tc.name, plan)
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(plan, want) {
					t.Fatalf("%s plan missing %q:\n%s", tc.name, want, plan)
				}
			}
			if violations := testsqlplan.Analyze(tc.query, planRows, mainDBPlanGateConfig()); len(violations) > 0 {
				t.Fatalf("%s violated testsqlplan: %v", tc.name, violations)
			}
		})
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// 2. Run Path 3 (v4.7.1 -> v4.7.2) end-to-end under strict testsqlplan session (ZERO allowlist exemptions!).
	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	tr := testsqlplan.NewSession(t, cfg)

	reopened, err := OpenWithOptions(dbPath, OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, err := reopened.startupUpgradeNeeds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if needsFused || !needsBookVerV2 || needSeriesFTS || needBooksFTS {
		t.Fatalf("Path 3 startupUpgradeNeeds = (fused=%v, bookVerV2=%v, sFTS=%v, bFTS=%v), want (false, true, false, false)",
			needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS)
	}
	if err := reopened.RunStartupUpgrade(ctx, nil); err != nil {
		t.Fatalf("Path 3 RunStartupUpgrade: %v", err)
	}
	tr.AssertNoViolations(t)
	if tr.Count() == 0 {
		t.Fatal("expected captured SQL statements during Path 3 RunStartupUpgrade")
	}
}

func TestBookVersionMigrationFourPathsUnionResurrectionAndHookRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Path 1: Brand-new empty DB immediately writes book_version_v2_ready='1' and NeedsStartupUpgrade==false.
	t.Run("path1_empty_db", func(t *testing.T) {
		store, err := OpenWithOptions(filepath.Join(t.TempDir(), "empty.db"), OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		needs, err := store.NeedsStartupUpgrade(ctx)
		if err != nil || needs {
			t.Fatalf("empty DB NeedsStartupUpgrade = (%v, %v), want (false, nil)", needs, err)
		}
		val, err := store.GetSetting(ctx, bookVersionV2SettingKey)
		if err != nil || val != "1" {
			t.Fatalf("empty DB %s = (%q, %v), want ('1', nil)", bookVersionV2SettingKey, val, err)
		}
	})

	// Path 2: <=v4.6.0 -> v4.7.2 records preRecordedOldVers (even for books with ZERO derived rows),
	// resurrects missing union zip_indexes, invokes hook outside SQLite write tx (allowing WithTx
	// inside hook), and retries cleanly if the hook fails before setting book_version_v2_ready='1'.
	t.Run("path2_v46_fused_union_resurrection_and_hook_retry", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v46.db")
		seedLegacyV46Database(t, dbPath)

		// Enrich the v4.6 fixture with:
		//  - nanosecond mtime on physical source b_phys_a_v1 + zip_indexes row (union b_union_v1 has NO zip_indexes & NULL file_modified_at)
		//  - a PDF book b_pdf_only with nanosecond mtime and ZERO thumbnails/zip_indexes/book_metadata rows
		rawDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rw"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `
UPDATE books SET file_modified_at='2024-02-12T08:09:10.123456789Z' WHERE id='b_phys_a_v1';
UPDATE books SET file_modified_at=NULL WHERE id='b_union_v1';
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, sha1, file_modified_at, number_sort, created_at, updated_at, seen_scan_id)
VALUES('b_pdf_only', 's_solo_win', 'l_solo', 'local:C:\Docs\guide.pdf', 's:win', 'guide.pdf', 12345, '', 'pdfsha', '2024-03-04T05:06:07.654321987Z', 9, '2025-06-01T08:10:00Z', '2025-06-01T08:10:00Z', 's-1');
INSERT INTO zip_indexes(book_id, version, page_count, index_json, index_duration_ns, created_at, updated_at)
VALUES('b_phys_a_v1', 'a:v1:zip:1000::2024-02-12T08:09:10.123456789Z', 32, '[{"name":"1.png"}]', 100, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z');
`); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()

		gate := upgrade.NewGate(nil)
		gate.BeginUpgrade()
		store, err := OpenWithOptions(dbPath, OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
			UpgradeGate:        gate,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		// Attempt 1: Hook inspects preRecordedOldVers, verifies it can execute Store.WithTx
		// without SQLITE_BUSY self-lock, then returns a simulated transient error.
		var hookCalls int
		var attempt1OldVers, attempt2OldVers map[string]string
		simulatedErr := errors.New("simulated hook failure")
		store.SetBookVersionMigrationHook(func(hCtx context.Context, oldVers map[string]string) error {
			hookCalls++
			snapshot := make(map[string]string, len(oldVers))
			for k, v := range oldVers {
				snapshot[k] = v
			}
			if hookCalls == 1 {
				attempt1OldVers = snapshot
			} else if hookCalls == 2 {
				attempt2OldVers = snapshot
			}
			if err := store.WithTx(hCtx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(hCtx, `INSERT INTO settings(key,value,updated_at) VALUES('hook_tx_probe','ok','2026-01-01T00:00:00Z') ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
				return err
			}); err != nil {
				return err
			}
			if hookCalls == 1 {
				return simulatedErr
			}
			return nil
		})

		const (
			wantPDFOldVer   = `local:C:\Docs\guide.pdf:pdf:12345:pdfsha:2024-03-04T05:06:07.654321987Z`
			wantUnionOldVer = "u:v1:zip:1000::"
			wantPhysOldVer  = "a:v1:zip:1000::2024-02-12T08:09:10.123456789Z"
		)

		if err := store.RunStartupUpgrade(ctx, gate); !errors.Is(err, simulatedErr) {
			t.Fatalf("attempt 1 RunStartupUpgrade = %v, want simulatedErr", err)
		}
		if attempt1OldVers["b_pdf_only"] != wantPDFOldVer {
			t.Fatalf("attempt 1 PDF with zero derived rows missing from oldVers: got %q, want %q", attempt1OldVers["b_pdf_only"], wantPDFOldVer)
		}
		if attempt1OldVers["b_union_v1"] != wantUnionOldVer {
			t.Fatalf("attempt 1 union book missing from oldVers: got %q, want %q", attempt1OldVers["b_union_v1"], wantUnionOldVer)
		}
		if attempt1OldVers["b_phys_a_v1"] != wantPhysOldVer {
			t.Fatalf("attempt 1 phys book missing from oldVers: got %q, want %q", attempt1OldVers["b_phys_a_v1"], wantPhysOldVer)
		}
		// book_version_v2_pending must remain persisted until hook succeeds.
		pendingExists, err := tableExists(store.DB(), "book_version_v2_pending")
		if err != nil || !pendingExists {
			t.Fatalf("book_version_v2_pending must exist after failed hook attempt: exists=%v err=%v", pendingExists, err)
		}
		// book_version_v2_ready must NOT be set after hook failure, so Path 3 retries cleanly.
		if val, _ := store.GetSetting(ctx, bookVersionV2SettingKey); val == "1" {
			t.Fatal("book_version_v2_ready must not be persisted when hook returns error")
		}
		if needs, err := store.NeedsStartupUpgrade(ctx); err != nil || !needs {
			t.Fatalf("NeedsStartupUpgrade after failed hook = (%v, %v), want (true, nil)", needs, err)
		}

		// Attempt 2: Retries via Path 3 (short_id_v1_ready & series_sort_keys_v2 already '1') and succeeds!
		// Must STILL deliver complete oldVers for b_pdf_only, b_union_v1, and b_phys_a_v1 from book_version_v2_pending.
		if err := store.RunStartupUpgrade(ctx, gate); err != nil {
			t.Fatalf("attempt 2 RunStartupUpgrade: %v", err)
		}
		if hookCalls != 2 {
			t.Fatalf("hookCalls = %d, want 2", hookCalls)
		}
		if attempt2OldVers["b_pdf_only"] != wantPDFOldVer {
			t.Fatalf("attempt 2 oldVers[b_pdf_only] = %q, want %q", attempt2OldVers["b_pdf_only"], wantPDFOldVer)
		}
		if attempt2OldVers["b_union_v1"] != wantUnionOldVer {
			t.Fatalf("attempt 2 oldVers[b_union_v1] = %q, want %q", attempt2OldVers["b_union_v1"], wantUnionOldVer)
		}
		if attempt2OldVers["b_phys_a_v1"] != wantPhysOldVer {
			t.Fatalf("attempt 2 oldVers[b_phys_a_v1] = %q, want %q", attempt2OldVers["b_phys_a_v1"], wantPhysOldVer)
		}
		if val, err := store.GetSetting(ctx, bookVersionV2SettingKey); err != nil || val != "1" {
			t.Fatalf("%s = (%q, %v), want ('1', nil)", bookVersionV2SettingKey, val, err)
		}
		pendingExistsAfter, err := tableExists(store.DB(), "book_version_v2_pending")
		if err != nil || pendingExistsAfter {
			t.Fatalf("book_version_v2_pending must be dropped after hook success: exists=%v err=%v", pendingExistsAfter, err)
		}

		// Verify physical zip_indexes aligned AND union virtual book zip_indexes resurrected (P1-3)!
		var physVer, unionVer string
		var unionPages int
		if err := store.DB().QueryRowContext(ctx, `SELECT version FROM zip_indexes WHERE book_id='b_phys_a_v1'`).Scan(&physVer); err != nil {
			t.Fatal(err)
		}
		if physVer != "a:v1:zip:1000::2024-02-12T08:09:10.123Z" {
			t.Fatalf("aligned physical zip_indexes.version = %q", physVer)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT version, page_count FROM zip_indexes WHERE book_id='b_union_v1'`).Scan(&unionVer, &unionPages); err != nil {
			t.Fatalf("resurrected union zip_indexes missing: %v", err)
		}
		if unionVer != "u:v1:zip:1000::2024-02-12T08:09:10.123Z" || unionPages != 32 {
			t.Fatalf("resurrected union zip_indexes = (%q, %d), want (u:v1:zip:1000::2024-02-12T08:09:10.123Z, 32)", unionVer, unionPages)
		}
	})

	// Path 3 & Path 4: v4.7.1 -> v4.7.2 skips fused upgrade & FTS rebuild, aligns 5 tables +
	// resurrects union zip_indexes + marks book_version_v2_ready='1'; subsequent restart hits Path 4 (0ms).
	t.Run("path3_v471_fast_upgrade_and_path4_restart", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v471.db")
		seed, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		if err := seed.UpsertLibrary(ctx, Library{ID: "l_p", Name: "P", ProviderType: ProviderLocal, RootCID: "local:p", RootPath: "/p", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		const ts = "2025-05-01T00:00:00.000Z"
		if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_p','0123456789SP1','l_p','cp','V471 Series','v471',1,?,?,'s');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_p','0123456789BP1','s_p','l_p','local:C:\V471\1.cbz','cp','1.cbz',4096,'','sh1','2024-05-01T12:34:56.789Z',1,?,?,'s');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b_p','local:C:\V471\1.cbz:zip:4096:sh1:2024-05-01T12:34:56.789555555Z',15,'[]',?,?);
`, ts, ts, ts, ts, ts, ts); err != nil {
			t.Fatal(err)
		}
		unionLib, _, err := seed.CreateUnionLibrary(ctx, "U471", true, []string{"l_p"})
		if err != nil {
			t.Fatal(err)
		}
		var unionBookID string
		if err := seed.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookID); err != nil {
			t.Fatal(err)
		}
		if err := seed.DrainSearchFTSDirty(ctx); err != nil {
			t.Fatal(err)
		}
		// Simulate v4.7.1 state: short_id_v1_ready='1', series_sort_keys_v2='1', FTS v4 ready,
		// union zip_indexes deleted/stale, book_version_v2_ready absent!
		if _, err := seed.DB().ExecContext(ctx, `DELETE FROM zip_indexes WHERE book_id=?`, unionBookID); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.DB().ExecContext(ctx, `DELETE FROM settings WHERE key=?`, bookVersionV2SettingKey); err != nil {
			t.Fatal(err)
		}
		if err := seed.Close(); err != nil {
			t.Fatal(err)
		}

		// Open deferred and verify Path 3 detection.
		gate := upgrade.NewGate(nil)
		gate.BeginUpgrade()
		store, err := OpenWithOptions(dbPath, OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
			UpgradeGate:        gate,
		})
		if err != nil {
			t.Fatal(err)
		}
		needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS, err := store.startupUpgradeNeeds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if needsFused || !needsBookVerV2 || needSeriesFTS || needBooksFTS {
			t.Fatalf("startupUpgradeNeeds = (%v,%v,%v,%v), want (false,true,false,false)",
				needsFused, needsBookVerV2, needSeriesFTS, needBooksFTS)
		}

		var hookOldVers map[string]string
		store.SetBookVersionMigrationHook(func(_ context.Context, oldVers map[string]string) error {
			hookOldVers = make(map[string]string, len(oldVers))
			for k, v := range oldVers {
				hookOldVers[k] = v
			}
			return nil
		})
		if err := store.RunStartupUpgrade(ctx, gate); err != nil {
			t.Fatalf("Path 3 RunStartupUpgrade: %v", err)
		}
		gate.MarkReady()

		if hookOldVers["b_p"] != `local:C:\V471\1.cbz:zip:4096:sh1:2024-05-01T12:34:56.789555555Z` {
			t.Fatalf("Path 3 hookOldVers[b_p] = %q", hookOldVers["b_p"])
		}
		var unionFileID string
		if err := store.DB().QueryRowContext(ctx, `SELECT file_id FROM books WHERE id=?`, unionBookID).Scan(&unionFileID); err != nil {
			t.Fatal(err)
		}
		wantUnionOldVer := unionFileID + `:zip:4096:sh1:2024-05-01T12:34:56.789555555Z`
		if hookOldVers[unionBookID] != wantUnionOldVer {
			t.Fatalf("Path 3 hookOldVers[unionBookID=%s] = %q, want %q", unionBookID, hookOldVers[unionBookID], wantUnionOldVer)
		}
		if pendingExists, err := tableExists(store.DB(), "book_version_v2_pending"); err != nil || pendingExists {
			t.Fatalf("Path 3 book_version_v2_pending must be dropped on completion: exists=%v err=%v", pendingExists, err)
		}
		var shortAfter, zipVerAfter string
		var unionZipPages int
		if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM books WHERE id='b_p'`).Scan(&shortAfter); err != nil || shortAfter != "0123456789BP1" {
			t.Fatalf("Path 3 must preserve existing short_id: got %q err=%v", shortAfter, err)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT version FROM zip_indexes WHERE book_id='b_p'`).Scan(&zipVerAfter); err != nil || zipVerAfter != `local:C:\V471\1.cbz:zip:4096:sh1:2024-05-01T12:34:56.789Z` {
			t.Fatalf("Path 3 zip_indexes.version = %q err=%v", zipVerAfter, err)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes WHERE book_id=?`, unionBookID).Scan(&unionZipPages); err != nil || unionZipPages != 15 {
			t.Fatalf("Path 3 resurrected union zip_indexes page_count = %d err=%v, want 15", unionZipPages, err)
		}
		var dirty int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirty); err != nil || dirty != 0 {
			t.Fatalf("Path 3 dirtied search_fts_dirty: %d (err=%v)", dirty, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		// Path 4: Subsequent restart sees all 3 flags == '1' -> 0ms direct.
		restarted, err := OpenWithOptions(dbPath, OpenOptions{
			FTSStartDelay:      time.Hour,
			DeferUpgradeToGate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer restarted.Close()
		if needs, err := restarted.NeedsStartupUpgrade(ctx); err != nil || needs {
			t.Fatalf("Path 4 NeedsStartupUpgrade = (%v, %v), want (false, nil)", needs, err)
		}
	})

	// Path 3 multi-layer union check: ONLY the MIN(priority) winning physical source propagates
	// its old timestamp to the union virtual book; a lower-priority non-winning layer must NOT.
	t.Run("path3_union_propagation_only_winning_priority", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v471-prio.db")
		seed, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		for _, lib := range []Library{
			{ID: "l_hi", Name: "Hi", ProviderType: ProviderLocal, RootCID: `local:C:\Hi`, RootPath: "/hi", Enabled: true},
			{ID: "l_lo", Name: "Lo", ProviderType: ProviderLocal, RootCID: `local:C:\Lo`, RootPath: "/lo", Enabled: true},
		} {
			if err := seed.UpsertLibrary(ctx, lib); err != nil {
				t.Fatal(err)
			}
		}
		const ts = "2025-05-01T00:00:00.000Z"
		if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_hi','0123456789SH1','l_hi','chi','Shared','shared',1,?,?,'s'),
  ('s_lo','0123456789SL1','l_lo','clo','Shared','shared',1,?,?,'s');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_hi','0123456789BH1','s_hi','l_hi','local:C:\Hi\1.cbz','chi','1.cbz',4096,'','shhi','2024-06-01T10:00:00.000Z',1,?,?,'s'),
  ('b_lo','0123456789BL1','s_lo','l_lo','local:C:\Lo\1.cbz','clo','1.cbz',4096,'','shlo','2024-05-01T12:34:56.789Z',1,?,?,'s');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b_lo','local:C:\Lo\1.cbz:zip:4096:shlo:2024-05-01T12:34:56.789999999Z',10,'[]',?,?);
`, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts); err != nil {
			t.Fatal(err)
		}
		unionLib, _, err := seed.CreateUnionLibrary(ctx, "UPrio", true, []string{"l_hi", "l_lo"})
		if err != nil {
			t.Fatal(err)
		}
		var unionBookID string
		if err := seed.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookID); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.DB().ExecContext(ctx, `DELETE FROM zip_indexes WHERE book_id=?`, unionBookID); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.DB().ExecContext(ctx, `DELETE FROM settings WHERE key=?`, bookVersionV2SettingKey); err != nil {
			t.Fatal(err)
		}
		if err := seed.DrainSearchFTSDirty(ctx); err != nil {
			t.Fatal(err)
		}
		if err := seed.Close(); err != nil {
			t.Fatal(err)
		}

		store, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour, DeferUpgradeToGate: true})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		var gotOldVers map[string]string
		store.SetBookVersionMigrationHook(func(_ context.Context, oldVers map[string]string) error {
			gotOldVers = oldVers
			return nil
		})
		if err := store.RunStartupUpgrade(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if gotOldVers["b_lo"] == "" {
			t.Fatal("expected non-winning physical book b_lo itself in oldVers")
		}
		if leaked, ok := gotOldVers[unionBookID]; ok {
			t.Fatalf("non-winning layer b_lo must NOT propagate oldVersion to unionBookID %s, got %q", unionBookID, leaked)
		}
	})
}

func TestRunBookVersionV2UpgradeZeroUpdatesForAlignedAndWholeSecondZipIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("all_aligned_and_whole_second_triggers_zero_zip_updates", func(t *testing.T) {
		store, err := Open(filepath.Join(t.TempDir(), "zero-updates.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		if err := store.UpsertLibrary(ctx, Library{
			ID: "l_115", Name: "Cloud115", ProviderType: Provider115, RootCID: "115:root", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		const ts = "2025-05-01T00:00:00.000Z"
		bigPayload := `["` + strings.Repeat("p", 32<<10) + `"]`
		if _, err := store.DB().ExecContext(ctx, `
CREATE TABLE _zip_update_log (book_id TEXT NOT NULL);
CREATE TRIGGER trg_test_zip_update_log AFTER UPDATE ON zip_indexes BEGIN
  INSERT INTO _zip_update_log(book_id) VALUES(NEW.book_id);
END;
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','0123456789ZS1','l_115','c1','WholeSec','wholesec',3,?,?,'s');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_sec', '0123456789ZB1','s1','l_115','115:f1','c1','01.cbz',4096,'','sha1a','2024-05-01T12:34:56.000Z',1,?,?,'s'),
  ('b_ms',  '0123456789ZB2','s1','l_115','115:f2','c1','02.cbz',4096,'','sha1b','2024-05-01T12:34:56.789Z',2,?,?,'s'),
  ('b_rep', '0123456789ZB3','s1','l_115','115:f3','c1','03.cbz',4096,'','sha1c','2024-06-01T00:00:00.000Z',3,?,?,'s');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_sec', '115:f1:zip:4096:sha1a:2024-05-01T12:34:56Z',     10, ?, ?, ?),
  ('b_ms',  '115:f2:zip:4096:sha1b:2024-05-01T12:34:56.789Z', 12, ?, ?, ?),
  ('b_rep', '115:f3:zip:4096:sha1c:2024-04-01T00:00:00Z',     14, ?, ?, ?);
DELETE FROM settings WHERE key = ?;
`, ts, ts, ts, ts, ts, ts, ts, ts, bigPayload, ts, ts, bigPayload, ts, ts, bigPayload, ts, ts, bookVersionV2SettingKey); err != nil {
			t.Fatalf("seed zero-update fixture: %v", err)
		}

		if err := store.runBookVersionV2Upgrade(ctx, nil); err != nil {
			t.Fatalf("runBookVersionV2Upgrade: %v", err)
		}

		var updatedCount int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM _zip_update_log`).Scan(&updatedCount); err != nil {
			t.Fatal(err)
		}
		if updatedCount != 0 {
			t.Fatalf("expected 0 zip_indexes UPDATEs for whole-second and already-aligned rows, got %d", updatedCount)
		}
		var bulkMode int
		if err := store.DB().QueryRowContext(ctx, `SELECT bulk_mode FROM shelf_revision WHERE id=1`).Scan(&bulkMode); err != nil || bulkMode != 0 {
			t.Fatalf("shelf_revision.bulk_mode = %d (err=%v), want 0", bulkMode, err)
		}
		assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)
	})

	t.Run("mixed_updates_only_subms_and_abnormal_rows", func(t *testing.T) {
		store, err := Open(filepath.Join(t.TempDir(), "mixed-updates.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		if err := store.UpsertLibrary(ctx, Library{
			ID: "l_loc", Name: "LocalLib", ProviderType: ProviderLocal, RootCID: "local:/manga", RootPath: "/manga", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		const ts = "2025-05-01T00:00:00.000Z"
		if _, err := store.DB().ExecContext(ctx, `
CREATE TABLE _zip_update_log (book_id TEXT NOT NULL);
CREATE TRIGGER trg_test_zip_update_log AFTER UPDATE ON zip_indexes BEGIN
  INSERT INTO _zip_update_log(book_id) VALUES(NEW.book_id);
END;
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','0123456789MS1','l_loc','c1','Mixed','mixed',4,?,?,'s');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_sec',   '0123456789MB1','s1','l_loc','local:/manga/1.cbz','c1','1.cbz',4096,'','s1','2024-05-01T12:34:56.000Z',1,?,?,'s'),
  ('b_align', '0123456789MB2','s1','l_loc','local:/manga/2.cbz','c1','2.cbz',4096,'','s2','2024-05-01T12:34:56.789Z',2,?,?,'s'),
  ('b_nano',  '0123456789MB3','s1','l_loc','local:/manga/3.cbz','c1','3.cbz',4096,'','s3','2024-05-01T12:34:56.789Z',3,?,?,'s'),
  ('b_epoch', '0123456789MB4','s1','l_loc','local:/manga/4.cbz','c1','4.cbz',4096,'','s4',NULL,                      4,?,?,'s');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_sec',   'local:/manga/1.cbz:zip:4096:s1:2024-05-01T12:34:56Z',          10,'[]',?,?),
  ('b_align', 'local:/manga/2.cbz:zip:4096:s2:2024-05-01T12:34:56.789Z',      10,'[]',?,?),
  ('b_nano',  'local:/manga/3.cbz:zip:4096:s3:2024-05-01T12:34:56.789123456Z',10,'[]',?,?),
  ('b_epoch', 'local:/manga/4.cbz:zip:4096:s4:1970-01-01T00:00:00Z',          10,'[]',?,?);
DELETE FROM settings WHERE key = ?;
`, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, bookVersionV2SettingKey); err != nil {
			t.Fatalf("seed mixed fixture: %v", err)
		}

		if err := store.runBookVersionV2Upgrade(ctx, nil); err != nil {
			t.Fatalf("runBookVersionV2Upgrade: %v", err)
		}

		rows, err := store.DB().QueryContext(ctx, `SELECT book_id FROM _zip_update_log ORDER BY book_id ASC`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var updated []string
		for rows.Next() {
			var bid string
			if err := rows.Scan(&bid); err != nil {
				t.Fatal(err)
			}
			updated = append(updated, bid)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		wantUpdated := []string{"b_epoch", "b_nano"}
		if strings.Join(updated, ",") != strings.Join(wantUpdated, ",") {
			t.Fatalf("updated zip_indexes book_ids = %v, want %v (whole-second/aligned rows must trigger 0 UPDATEs)", updated, wantUpdated)
		}

		var gotNano, gotEpoch string
		if err := store.DB().QueryRowContext(ctx, `SELECT version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id='b_nano'`).Scan(&gotNano); err != nil {
			t.Fatal(err)
		}
		if gotNano != "local:/manga/3.cbz:zip:4096:s3:2024-05-01T12:34:56.789Z" {
			t.Fatalf("migrated b_nano version = %q", gotNano)
		}
		if err := store.DB().QueryRowContext(ctx, `SELECT version FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id='b_epoch'`).Scan(&gotEpoch); err != nil {
			t.Fatal(err)
		}
		if gotEpoch != "local:/manga/4.cbz:zip:4096:s4:" {
			t.Fatalf("migrated b_epoch version = %q", gotEpoch)
		}
		assertAllPooledConnectionsDefaultCacheSize(t, ctx, store)
	})
}

func TestSyncUnionZipIndexesReverseLookupQueryPlanAndPriority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union-zip-rev.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "l_top", Name: "Top", ProviderType: ProviderLocal, RootCID: "local:/top", RootPath: "/top", Enabled: true},
		{ID: "l_bot", Name: "Bot", ProviderType: ProviderLocal, RootCID: "local:/bot", RootPath: "/bot", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	const ts = "2025-05-01T00:00:00.000Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_top','0123456789UT1','l_top','ct','Shared','shared',2,?,?,'s'),
  ('s_bot','0123456789UB1','l_bot','cb','Shared','shared',2,?,?,'s');
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_top_cbz', '0123456789T01','s_top','l_top','local:/top/1.cbz', 'ct','1.cbz', 4096,'','sh1','2024-05-01T00:00:00.000Z',1,?,?,'s'),
  ('b_top_epub','0123456789T02','s_top','l_top','local:/top/2.epub','ct','2.epub',4096,'','sh2','2024-05-01T00:00:00.000Z',2,?,?,'s'),
  ('b_bot_cbz', '0123456789B01','s_bot','l_bot','local:/bot/1.cbz', 'cb','1.cbz', 4096,'','sh1','2024-05-01T00:00:00.000Z',1,?,?,'s'),
  ('b_bot_epub','0123456789B02','s_bot','l_bot','local:/bot/2.epub','cb','2.epub',4096,'','sh2','2024-05-01T00:00:00.000Z',2,?,?,'s');
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES
  ('b_top_cbz', 'local:/top/1.cbz:zip:4096:sh1:2024-05-01T00:00:00Z',  11,'["top"]',?,?),
  ('b_bot_cbz', 'local:/bot/1.cbz:zip:4096:sh1:2024-05-01T00:00:00Z',  99,'["bot"]',?,?),
  ('b_top_epub','local:/top/2.epub:epub:4096:sh2:2024-05-01T00:00:00Z',22,'["epub"]',?,?);
`, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionRev", true, []string{"l_top", "l_bot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM zip_indexes WHERE book_id IN (SELECT id FROM books WHERE library_id=?)`, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	requireNoPlannerStats(t, store)

	// 1. Assert EXPLAIN QUERY PLAN drives from zip_indexes covering index -> idx_union_book_sources_src
	//    with zero books full-table scan and zero TEMP B-TREE.
	const revSQL = `
SELECT ub.id, ub.file_id, ub.name, ub.size, ub.sha1, ub.file_modified_at,
       ubs.source_book_id, ubs.priority,
       z.page_count, z.index_duration_ns, z.created_at, z.updated_at
FROM zip_indexes z INDEXED BY idx_zip_indexes_summary
CROSS JOIN union_book_sources ubs INDEXED BY idx_union_book_sources_src ON ubs.source_book_id=z.book_id
CROSS JOIN books ub ON ub.id=ubs.union_book_id
LEFT JOIN zip_indexes uz INDEXED BY idx_zip_indexes_summary ON uz.book_id=ub.id
WHERE ub.library_id=? AND ubs.source_size=ub.size AND uz.book_id IS NULL`
	plan, planRows := explainRowsR1A(t, store, revSQL, unionLib.ID)
	for _, want := range []string{
		"SCAN z USING COVERING INDEX idx_zip_indexes_summary",
		"SEARCH ubs USING INDEX idx_union_book_sources_src (source_book_id=?)",
		"SEARCH ub USING INDEX sqlite_autoindex_books_1 (id=?)",
		"SEARCH uz USING COVERING INDEX idx_zip_indexes_summary (book_id=?)",
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("reverse lookup query plan missing %q:\n%s", want, plan)
		}
	}
	if strings.Contains(strings.ToUpper(plan), "TEMP B-TREE") {
		t.Fatalf("reverse lookup query plan must not use TEMP B-TREE:\n%s", plan)
	}
	if violations := testsqlplan.Analyze(revSQL, planRows, mainDBPlanGateConfig()); len(violations) > 0 {
		t.Fatalf("reverse lookup query plan violated testsqlplan: %v", violations)
	}

	// 2. Execute syncUnionZipIndexesTx: Layer 0 (b_top_cbz, page_count=11) must beat
	//    Layer 1 (b_bot_cbz, page_count=99), and EPUB must NOT be copied across replicas.
	var copied int
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		copied, err = syncUnionZipIndexesTx(ctx, tx, unionLib.ID, func() error { return nil })
		return err
	}); err != nil {
		t.Fatalf("syncUnionZipIndexesTx: %v", err)
	}
	if copied != 1 {
		t.Fatalf("syncUnionZipIndexesTx copied = %d, want 1 (only non-EPUB CBZ)", copied)
	}
	var unionPageCount int
	var unionIndexJSON string
	if err := store.DB().QueryRowContext(ctx, `
SELECT z.page_count, z.index_json
FROM books b
JOIN zip_indexes z ON z.book_id=b.id
WHERE b.library_id=? AND b.name='1.cbz'`, unionLib.ID).Scan(&unionPageCount, &unionIndexJSON); err != nil {
		t.Fatalf("query inherited union cbz zip_indexes: %v", err)
	}
	if unionPageCount != 11 || unionIndexJSON != `["top"]` {
		t.Fatalf("inherited union zip_indexes = (%d, %q), want (11, [\"top\"]) from winning layer", unionPageCount, unionIndexJSON)
	}
	var epubZipCount int
	if err := store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM books b
JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.library_id=? AND b.name='2.epub'`, unionLib.ID).Scan(&epubZipCount); err != nil {
		t.Fatal(err)
	}
	if epubZipCount != 0 {
		t.Fatalf("EPUB zip_indexes must not be copied across replicas, got %d", epubZipCount)
	}
}

func TestRunBookVersionV2UpgradeRealRowProgressAndSubStages(t *testing.T) {
	ctx := t.Context()
	prevChunk := bookVersionMigrationChunkSize
	bookVersionMigrationChunkSize = 2
	t.Cleanup(func() { bookVersionMigrationChunkSize = prevChunk })

	dbPath := filepath.Join(t.TempDir(), "real-progress.db")
	seed, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.UpsertLibrary(ctx, Library{
		ID: "l_prog", Name: "ProgLib", ProviderType: ProviderLocal, RootCID: "local:/prog", RootPath: "/prog", Enabled: true,
	}); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	const ts = "2025-05-01T00:00:00.000Z"
	// Seed 3 series_thumbnails + 4 book_thumbnails + 5 zip_indexes + 3 book_metadata + 3 epub books = 18 rows.
	for i := 1; i <= 5; i++ {
		sid := fmt.Sprintf("s_p%d", i)
		bid := fmt.Sprintf("b_p%d", i)
		if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,'s')`,
			sid, fmt.Sprintf("0123456789PS%d", i), "l_prog", fmt.Sprintf("c%d", i), fmt.Sprintf("Prog %d", i), fmt.Sprintf("prog-%d", i), ts, ts); err != nil {
			_ = seed.Close()
			t.Fatal(err)
		}
		epubLayout, epubVer, dirHint := "", "", ""
		name := fmt.Sprintf("%d.cbz", i)
		if i <= 3 {
			name = fmt.Sprintf("%d.epub", i)
			epubLayout = "comic"
			epubVer = fmt.Sprintf("local:/prog/%d.epub:epub:4096:s%d:2024-05-01T12:34:56.789123456Z", i, i)
			dirHint = "rtl"
		}
		if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id,epub_layout,epub_layout_version,reading_dir_hint)
VALUES(?,?,?,?,?,?,?,4096,'',?,'2024-05-01T12:34:56.789Z',1,?,?,'s',?,?,?)`,
			bid, fmt.Sprintf("0123456789PB%d", i), sid, "l_prog",
			fmt.Sprintf("local:/prog/%s", name), fmt.Sprintf("c%d", i), name, fmt.Sprintf("s%d", i),
			ts, ts, epubLayout, epubVer, dirHint); err != nil {
			_ = seed.Close()
			t.Fatal(err)
		}
		if i <= 3 {
			if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES(?,?,?,'st.jpg','image/jpeg',100,150,512,?,?)`,
				sid, bid, fmt.Sprintf("local:/prog/%s:zip:4096:s%d:2024-05-01T12:34:56.789123456Z", name, i), ts, ts); err != nil {
				_ = seed.Close()
				t.Fatal(err)
			}
		}
		if i <= 4 {
			if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
VALUES(?,?,'bt.jpg','image/jpeg',100,150,512,?,?)`,
				bid, fmt.Sprintf("local:/prog/%s:zip:4096:s%d:2024-05-01T12:34:56.789123456Z", name, i), ts, ts); err != nil {
				_ = seed.Close()
				t.Fatal(err)
			}
		}
		if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?,?,10,'[]',?,?)`,
			bid, fmt.Sprintf("local:/prog/%s:zip:4096:s%d:2024-05-01T12:34:56.789123456Z", name, i), ts, ts); err != nil {
			_ = seed.Close()
			t.Fatal(err)
		}
		if i <= 3 {
			if _, err := seed.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,comicinfo_version,comicinfo_status,updated_at)
VALUES(?,?,?,'parsed',?)`,
				bid, fmt.Sprintf("Vol %d", i), fmt.Sprintf("local:/prog/%s:zip:4096:s%d:2024-05-01T12:34:56.789123456Z", name, i), ts); err != nil {
				_ = seed.Close()
				t.Fatal(err)
			}
		}
	}
	if err := seed.DrainSearchFTSDirty(ctx); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.DB().ExecContext(ctx, `DELETE FROM settings WHERE key=?`, bookVersionV2SettingKey); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. Direct progress callback verification: multi-chunk monotonic progress across all 5 Chinese sub-stages.
	store, err := OpenWithOptions(dbPath, OpenOptions{
		FTSStartDelay:      time.Hour,
		DeferUpgradeToGate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	expectedTotal := int64(3 + 4 + 5 + 3 + 3) // 18 rows
	gotCount, err := store.countBookDerivedVersionRows(ctx)
	if err != nil || gotCount != expectedTotal {
		t.Fatalf("countBookDerivedVersionRows = (%d, %v), want (%d, nil)", gotCount, err, expectedTotal)
	}

	type progressEvent struct {
		subStage  string
		processed int64
	}
	var events []progressEvent
	if err := store.runBookVersionV2UpgradeWithProgress(ctx, nil, func(subStage string, processed int64) {
		events = append(events, progressEvent{subStage: subStage, processed: processed})
	}); err != nil {
		t.Fatalf("runBookVersionV2UpgradeWithProgress: %v", err)
	}

	if len(events) < 10 {
		t.Fatalf("expected multi-chunk progress callbacks (>=10 with chunkSize=2 over 18 rows), got %d: %+v", len(events), events)
	}
	var seenStages []string
	var prev int64 = -1
	for _, ev := range events {
		if ev.processed < prev {
			t.Fatalf("progress regressed from %d to %d at %q", prev, ev.processed, ev.subStage)
		}
		prev = ev.processed
		if len(seenStages) == 0 || seenStages[len(seenStages)-1] != ev.subStage {
			seenStages = append(seenStages, ev.subStage)
		}
	}
	if prev != expectedTotal {
		t.Fatalf("final processed rows = %d, want %d", prev, expectedTotal)
	}
	wantStages := []string{
		subStageAlignSeriesThumbnails,
		subStageAlignBookThumbnails,
		subStageAlignZipIndexes,
		subStageAlignBookMetadata,
		subStageAlignEPUBLayout,
	}
	if !slices.Equal(seenStages, wantStages) {
		t.Fatalf("seen sub-stages = %v, want %v", seenStages, wantStages)
	}

	// 2. Full RunStartupUpgrade(ctx, gate) reports real rowsTotal == 18 (NOT 1).
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM settings WHERE key=?`, bookVersionV2SettingKey); err != nil {
		t.Fatal(err)
	}
	gate := upgrade.NewGate(nil)
	gate.BeginUpgrade()
	if err := store.RunStartupUpgrade(ctx, gate); err != nil {
		t.Fatalf("RunStartupUpgrade: %v", err)
	}
	snap := gate.Snapshot()
	if snap.RowsTotal != expectedTotal || snap.RowsDone != expectedTotal {
		t.Fatalf("gate snapshot after Path 3 RunStartupUpgrade = rows %d/%d, want %d/%d",
			snap.RowsDone, snap.RowsTotal, expectedTotal, expectedTotal)
	}
	gate.MarkReady()
}
