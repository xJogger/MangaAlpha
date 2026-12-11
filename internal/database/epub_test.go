package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestEPUBFilenameHelpers(t *testing.T) {
	if !IsEPUBFileName("book.epub") || !IsEPUBFileName("book.EPUB") || !IsEPUBFileName("book.kepub.epub") || IsEPUBFileName("book.cbz") {
		t.Fatalf("unexpected IsEPUBFileName results")
	}
	if !IsKEPUBFileName("book.kepub.epub") || !IsKEPUBFileName("book.KEPUB.EPUB") || !IsKEPUBFileName("book.kepub") || IsKEPUBFileName("book.epub") {
		t.Fatalf("unexpected IsKEPUBFileName results")
	}
	cases := map[string]string{
		"Light Novel Vol.1.kepub.epub": "Light Novel Vol.1",
		"Light Novel Vol.1.KEPUB.EPUB": "Light Novel Vol.1",
		"Manga Vol.2.epub":             "Manga Vol.2",
		"Manga Vol.3.CBZ":              "Manga Vol.3",
		"Volume 4.pdf":                 "Volume 4",
		"NoExt":                        "NoExt",
		".epub":                        ".epub",
	}
	for in, want := range cases {
		if got := StripArchiveExt(in); got != want {
			t.Fatalf("StripArchiveExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEPUBBooksColumnsMigrationAndState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.sqlite")

	// Simulate an older database whose books table predates EPUB narrow columns.
	rawDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = rawDB.Exec(`
CREATE TABLE libraries (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  root_cid TEXT NOT NULL UNIQUE,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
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
);
CREATE TABLE books (
  id TEXT PRIMARY KEY,
  series_id TEXT NOT NULL,
  library_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  parent_cid TEXT NOT NULL,
  name TEXT NOT NULL,
  size INTEGER NOT NULL,
  pick_code TEXT NOT NULL,
  sha1 TEXT NOT NULL DEFAULT '',
  file_created_at TEXT,
  file_modified_at TEXT,
  number_sort REAL NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  seen_scan_id TEXT NOT NULL,
  UNIQUE(library_id, file_id)
);
INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at) VALUES('lib1','Lib','root',1,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES('s1','lib1','c1','Series','Lib/Series',?,?,'scan1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','lib1','f1','c1','Novel.epub',4096,'pk1',1,?,?,'scan1');
`, now, now, now, now, now, now)
	if err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy DB failed: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	book, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatalf("BookByID after migration: %v", err)
	}
	if book.EPUBModeOverride != "" || book.EPUBLayout != "" || book.EPUBLayoutVersion != "" || book.ReadingDirHint != "" {
		t.Fatalf("expected empty default EPUB columns, got %+v", book)
	}

	if err := store.RecordBookEPUBState(ctx, "b1", "v1", EPUBLayoutReflow, "rtl", EPUBModeAuto); err != nil {
		t.Fatalf("RecordBookEPUBState: %v", err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, "b1", "v1", `{"v":1,"format":"epub","layout":"reflow"}`, 0, time.Millisecond); err != nil {
		t.Fatalf("RecordArchiveIndexBuild: %v", err)
	}
	book, err = store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if book.EPUBLayout != EPUBLayoutReflow || book.EPUBLayoutVersion != "v1" || book.ReadingDirHint != "rtl" {
		t.Fatalf("unexpected persisted EPUB state: %+v", book)
	}

	if err := store.SetBookEPUBModeOverride(ctx, "b1", EPUBModeForceImages); err != nil {
		t.Fatalf("SetBookEPUBModeOverride: %v", err)
	}
	book, err = store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if book.EPUBModeOverride != EPUBModeForceImages || book.EPUBLayout != "" || book.EPUBLayoutVersion != "" {
		t.Fatalf("expected override set and stale layout cleared, got %+v", book)
	}
	if _, ok, err := store.ArchiveIndexRaw(ctx, "b1"); err != nil || ok {
		t.Fatalf("expected zip_indexes cleared on mode override change, ok=%v err=%v", ok, err)
	}
}

func TestUnionRefreshSkipsEPUBZipIndexCopy(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union-epub.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	libA := Library{ID: "lib-a", Name: "Layer A"}
	libB := Library{ID: "lib-b", Name: "Layer B"}
	for _, lib := range []Library{libA, libB} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, lib.ID, lib.Name, "local:"+lib.ID, filepath.Join(t.TempDir(), lib.ID), now, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		libID, sID, bID, name string
	}{
		{libA.ID, "sa", "ba-epub", "Vol01.epub"},
		{libB.ID, "sb", "bb-epub", "Vol01.epub"},
		{libA.ID, "sa", "ba-cbz", "Vol02.cbz"},
		{libB.ID, "sb", "bb-cbz", "Vol02.cbz"},
	} {
		_, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'scan1')`, item.sID, item.libID, "work", "Work", "Root/Work", now, now)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,12345,'',1,?,?,'scan1')`, item.bID, item.sID, item.libID, "Work/"+item.name, "work", item.name, now, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Seed cached indexes on Layer B for both the EPUB and the CBZ with identical sizes.
	if err := store.RecordArchiveIndexBuild(ctx, "bb-epub", "v-epub", `{"v":1,"format":"epub","layout":"comic"}`, 20, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, "bb-cbz", "v-cbz", `[{"number":1}]`, 12, time.Millisecond); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{libA.ID, libB.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	books, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil {
		t.Fatal(err)
	}
	var epubBook, cbzBook Book
	for _, b := range books {
		if IsEPUBFileName(b.Name) {
			epubBook = b
		} else {
			cbzBook = b
		}
	}
	if epubBook.ID == "" || cbzBook.ID == "" {
		t.Fatalf("expected both EPUB and CBZ union books, got %+v", books)
	}
	// CBZ inherits summary count cleanly; EPUB must NOT copy '[]' placeholder summary by size alone.
	if raw, ok, err := store.ArchiveIndexRaw(ctx, epubBook.ID); err != nil || ok {
		t.Fatalf("union EPUB must not copy placeholder zip_indexes row, got ok=%v raw=%q err=%v", ok, raw, err)
	}
	if _, ok, err := store.ArchiveIndexRaw(ctx, cbzBook.ID); err != nil || !ok || cbzBook.PageCount != 12 {
		t.Fatalf("expected union CBZ to inherit page_count=12, got ok=%v pages=%d err=%v", ok, cbzBook.PageCount, err)
	}
}

func TestSetBookEPUBModeOverrideClosureAcrossSharedMemberUnions(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union-closure.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for _, lib := range []struct{ id, provider string }{
		{"lib-s1", ProviderLocal},
		{"lib-s2", ProviderLocal},
		{"lib-s3", ProviderLocal},
		{"lib-uA", ProviderUnion},
		{"lib-uB", ProviderUnion},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,?,?,?,1,?,?)`, lib.id, lib.id, lib.provider, lib.provider+":"+lib.id, filepath.Join(t.TempDir(), lib.id), now, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []struct{ id, sid, lid string }{
		{"b-s1", "s-s1", "lib-s1"},
		{"b-s2", "s-s2", "lib-s2"},
		{"b-s3", "s-s3", "lib-s3"},
		{"b-uA", "s-uA", "lib-uA"},
		{"b-uB", "s-uB", "lib-uB"},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,'Work','Work','Root/Work',1,?,?,'scan1')`, b.sid, b.lid, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,epub_layout,epub_layout_version,reading_dir_hint,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,'Work/Vol01.epub','Work','Vol01.epub',1024,'',1,'reflow','v1','ltr',?,?,'scan1')`, b.id, b.sid, b.lid, now, now); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordArchiveIndexBuild(ctx, b.id, "v1", `{"v":1,"format":"epub","layout":"reflow"}`, 0, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	// Union A shares physical source b-s1 with Union B; each also has its own secondary source.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size) VALUES
 ('b-uA',0,'b-s1','lib-s1',1024),
 ('b-uA',1,'b-s2','lib-s2',1024),
 ('b-uB',0,'b-s1','lib-s1',1024),
 ('b-uB',1,'b-s3','lib-s3',1024)`); err != nil {
		t.Fatal(err)
	}

	if err := store.SetBookEPUBModeOverride(ctx, "b-uA", EPUBModeForceImages); err != nil {
		t.Fatalf("SetBookEPUBModeOverride(b-uA, force_images): %v", err)
	}
	allIDs := []string{"b-uA", "b-uB", "b-s1", "b-s2", "b-s3"}
	for _, bid := range allIDs {
		got, err := store.BookByIDAny(ctx, bid)
		if err != nil {
			t.Fatalf("BookByIDAny(%s): %v", bid, err)
		}
		if got.EPUBModeOverride != EPUBModeForceImages || got.EPUBLayout != "" || got.EPUBLayoutVersion != "" || got.ReadingDirHint != "" {
			t.Fatalf("book %s not synced after closure switch to force_images: %+v", bid, got)
		}
		if _, ok, err := store.ArchiveIndexRaw(ctx, bid); err != nil || ok {
			t.Fatalf("book %s zip_indexes not cleared: ok=%v err=%v", bid, ok, err)
		}
	}

	if err := store.SetBookEPUBModeOverride(ctx, "b-uB", EPUBModeAuto); err != nil {
		t.Fatalf("SetBookEPUBModeOverride(b-uB, auto): %v", err)
	}
	for _, bid := range allIDs {
		got, err := store.BookByIDAny(ctx, bid)
		if err != nil {
			t.Fatalf("BookByIDAny(%s): %v", bid, err)
		}
		if got.EPUBModeOverride != "" {
			t.Fatalf("book %s expected auto('') override after reset, got %q", bid, got.EPUBModeOverride)
		}
	}
}

func TestRefreshUnionLibrarySyncsEPUBModeOverrideAcrossLayers(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "union-mode-sync.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for _, libID := range []string{"lib-top", "lib-low"} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, libID, libID, "local:"+libID, filepath.Join(t.TempDir(), libID), now, now); err != nil {
			t.Fatal(err)
		}
	}
	// Seed only lower layer first with force_images already enabled on the physical book.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-low','lib-low','Work','Work','Root/Work',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,epub_mode_override,created_at,updated_at,seen_scan_id)
VALUES('b-low','s-low','lib-low','Work/Vol01.epub','Work','Vol01.epub',2048,'',1,'force_images',?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionMode", true, []string{"lib-top", "lib-low"})
	if err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(books) != 1 {
		t.Fatalf("union books=%d err=%v", len(books), err)
	}
	uBook := books[0]
	if uBook.EPUBModeOverride != EPUBModeForceImages {
		t.Fatalf("new union book failed to inherit source force_images, got %q", uBook.EPUBModeOverride)
	}

	// Now a new overriding file arrives in the higher-priority layer with default mode ('') and stale auto layout/index.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-top','lib-top','Work','Work','Root/Work',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,epub_mode_override,epub_layout,epub_layout_version,created_at,updated_at,seen_scan_id)
VALUES('b-top','s-top','lib-top','Work/Vol01.epub','Work','Vol01.epub',4096,'',1,'','reflow','v-top',?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, "b-top", "v-top", `{"v":1,"format":"epub","layout":"reflow"}`, 0, time.Millisecond); err != nil {
		t.Fatal(err)
	}

	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	uAfter, err := store.BookByID(ctx, uBook.ID)
	if err != nil {
		t.Fatal(err)
	}
	if uAfter.EPUBModeOverride != EPUBModeForceImages || uAfter.Size != 4096 {
		t.Fatalf("union book should preserve force_images across upper-layer replacement, got %+v", uAfter)
	}
	topAfter, err := store.BookByIDAny(ctx, "b-top")
	if err != nil {
		t.Fatal(err)
	}
	if topAfter.EPUBModeOverride != EPUBModeForceImages || topAfter.EPUBLayout != "" || topAfter.EPUBLayoutVersion != "" {
		t.Fatalf("upper-layer source book not aligned to force_images or stale layout not cleared: %+v", topAfter)
	}
	if _, ok, err := store.ArchiveIndexRaw(ctx, "b-top"); err != nil || ok {
		t.Fatalf("upper-layer stale auto zip_indexes not cleared: ok=%v err=%v", ok, err)
	}
}

func TestRecordBookEPUBStateAndIndexRejectMismatchedMode(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "epub-race-guard.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES('lib1','Lib','local','local:lib1',?,1,?,?)`, t.TempDir(), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','c1','Series','Lib/Series',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','lib1','c1/Novel.epub','c1','Novel.epub',4096,'',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}

	// Admin switches book to force_images while an older auto probe is in flight.
	if err := store.SetBookEPUBModeOverride(ctx, "b1", EPUBModeForceImages); err != nil {
		t.Fatal(err)
	}

	// Stale auto probe writes must be rejected without touching books or zip_indexes.
	written, err := store.RecordEPUBArchiveIndexBuild(ctx, "b1", "v1", `{"v":1,"format":"epub","layout":"reflow","mode":""}`, 0, time.Millisecond, EPUBModeAuto)
	if err != nil || written {
		t.Fatalf("stale auto RecordEPUBArchiveIndexBuild = (written=%v, err=%v), want (false, nil)", written, err)
	}
	if err := store.RecordBookEPUBState(ctx, "b1", "v1", EPUBLayoutReflow, "ltr", EPUBModeAuto); err != nil {
		t.Fatalf("stale auto RecordBookEPUBState err=%v", err)
	}
	b, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if b.EPUBModeOverride != EPUBModeForceImages || b.EPUBLayout != "" || b.EPUBLayoutVersion != "" || b.ReadingDirHint != "" {
		t.Fatalf("stale auto probe overwrote force_images book state: %+v", b)
	}
	if _, ok, err := store.ArchiveIndexRaw(ctx, "b1"); err != nil || ok {
		t.Fatalf("stale auto probe wrote zip_indexes: ok=%v err=%v", ok, err)
	}

	// Matching force_images probe succeeds.
	written, err = store.RecordEPUBArchiveIndexBuild(ctx, "b1", "v1", `{"v":1,"format":"epub","layout":"comic","mode":"force_images"}`, 8, time.Millisecond, EPUBModeForceImages)
	if err != nil || !written {
		t.Fatalf("matching force_images RecordEPUBArchiveIndexBuild = (written=%v, err=%v), want (true, nil)", written, err)
	}
	if err := store.RecordBookEPUBState(ctx, "b1", "v1", EPUBLayoutComic, "ltr", EPUBModeForceImages); err != nil {
		t.Fatalf("matching force_images RecordBookEPUBState err=%v", err)
	}
	b, err = store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if b.EPUBLayout != EPUBLayoutComic || b.EPUBLayoutVersion != "v1" || b.PageCount != 8 {
		t.Fatalf("expected persisted force_images state, got %+v", b)
	}

	// Switching back to auto rejects stale force_images writes too.
	if err := store.SetBookEPUBModeOverride(ctx, "b1", EPUBModeAuto); err != nil {
		t.Fatal(err)
	}
	written, err = store.RecordEPUBArchiveIndexBuild(ctx, "b1", "v1", `{"v":1,"format":"epub","layout":"comic","mode":"force_images"}`, 8, time.Millisecond, EPUBModeForceImages)
	if err != nil || written {
		t.Fatalf("stale force_images write after auto reset = (written=%v, err=%v), want (false, nil)", written, err)
	}
	if err := store.RecordBookEPUBState(ctx, "b1", "v1", EPUBLayoutComic, "ltr", EPUBModeForceImages); err != nil {
		t.Fatal(err)
	}
	b, err = store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if b.EPUBLayout != "" || b.EPUBLayoutVersion != "" {
		t.Fatalf("stale force_images probe overwrote auto book state: %+v", b)
	}
}
