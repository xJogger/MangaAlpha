package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func seedCanaryOriginalsProbeDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := "2026-06-01T12:00:00Z"
	stmts := []string{
		`CREATE TABLE libraries(id TEXT PRIMARY KEY, name TEXT, enabled INTEGER DEFAULT 1, provider_type TEXT DEFAULT 'local');`,
		`CREATE TABLE series(id TEXT PRIMARY KEY, short_id TEXT DEFAULT '', library_id TEXT, cid TEXT, name TEXT);`,
		`CREATE TABLE books(id TEXT PRIMARY KEY, short_id TEXT DEFAULT '', series_id TEXT, library_id TEXT, file_id TEXT, name TEXT, size INTEGER, sha1 TEXT, file_modified_at TEXT, number_sort REAL, number_sort_override REAL);`,
		`CREATE TABLE series_thumbnails(series_id TEXT PRIMARY KEY, source_book_id TEXT, source_version TEXT, path TEXT, media_type TEXT, width INTEGER, height INTEGER, size INTEGER, generation_duration_ns INTEGER, created_at TEXT, updated_at TEXT);`,
		`CREATE TABLE book_thumbnails(book_id TEXT PRIMARY KEY, source_version TEXT, path TEXT, media_type TEXT, width INTEGER, height INTEGER, size INTEGER, generation_duration_ns INTEGER, created_at TEXT, updated_at TEXT);`,
		`INSERT INTO libraries(id, name, enabled) VALUES('lib1', 'Local', 1);`,
		`INSERT INTO series(id, short_id, library_id, cid, name) VALUES('s_orig', '0S00000000001', 'lib1', 'c1', 'OrigSeries'), ('s_leg', '0S00000000002', 'lib1', 'c2', 'LegacySeries');`,
		`INSERT INTO books(id, short_id, series_id, library_id, file_id, name, size, sha1, file_modified_at, number_sort)
		 VALUES('b_orig', '0B00000000001', 's_orig', 'lib1', 'local:/orig/01.cbz', '01.cbz', 1024, 'sha1', '` + now + `', 1),
		       ('b_leg',  '0B00000000002', 's_leg',  'lib1', 'local:/leg/01.cbz',  '01.cbz', 2048, 'sha2', '` + now + `', 1);`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("seed stmt %q: %v", s, err)
		}
	}
	verOrig := canaryBookVersion(canaryBookRow{
		libraryID: "lib1", fileID: "local:/orig/01.cbz", name: "01.cbz", size: 1024, sha1: "sha1",
		fileModifiedAt: sql.NullString{String: now, Valid: true},
	})
	verLeg := canaryBookVersion(canaryBookRow{
		libraryID: "lib1", fileID: "local:/leg/01.cbz", name: "01.cbz", size: 2048, sha1: "sha2",
		fileModifiedAt: sql.NullString{String: now, Valid: true},
	})
	if _, err := db.Exec(`
INSERT INTO series_thumbnails VALUES
  ('s_orig','b_orig',?,'s_orig.jpg','image/jpeg',800,1200,100,1,'`+now+`','`+now+`'),
  ('s_leg','b_leg',?,'s_leg.jpg','image/jpeg',300,450,100,1,'`+now+`','`+now+`');
INSERT INTO book_thumbnails VALUES
  ('b_orig',?,'b_orig.jpg','image/jpeg',800,1200,100,1,'`+now+`','`+now+`'),
  ('b_leg',?,'b_leg.jpg','image/jpeg',300,450,100,1,'`+now+`','`+now+`');`,
		verOrig, verLeg, verOrig, verLeg); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestCanaryPrepPrefersOriginalsDirsAndFallsBackToLegacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	db := seedCanaryOriginalsProbeDB(t, filepath.Join(srcDir, mainDBFilename))

	origSeriesPNG, err := makeDeterministicProbePNG("orig-series")
	if err != nil {
		t.Fatal(err)
	}
	legacySeriesPNG, err := makeDeterministicProbePNG("legacy-series")
	if err != nil {
		t.Fatal(err)
	}
	origBookPNG, err := makeDeterministicProbePNG("orig-book")
	if err != nil {
		t.Fatal(err)
	}
	legacyBookPNG, err := makeDeterministicProbePNG("legacy-book")
	if err != nil {
		t.Fatal(err)
	}

	writeFile := func(rel string, data []byte) {
		t.Helper()
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// s_orig & b_orig have BOTH originals/ and legacy files -> originals/ MUST win.
	writeFile(seriesOrigThumbsRelDir+"/s_orig.jpg", origSeriesPNG)
	writeFile(seriesThumbsRelDir+"/s_orig.jpg", legacySeriesPNG)
	writeFile(bookOrigThumbsRelDir+"/b_orig.jpg", origBookPNG)
	writeFile(bookThumbsRelDir+"/b_orig.jpg", legacyBookPNG)
	// s_leg & b_leg exist ONLY in legacy flat dirs -> legacy fallback MUST succeed.
	writeFile(seriesThumbsRelDir+"/s_leg.jpg", legacySeriesPNG)
	writeFile(bookThumbsRelDir+"/b_leg.jpg", legacyBookPNG)

	sampled, skips, err := sampleRealThumbnails(ctx, db, srcDir, dstDir, time.Now().UTC())
	if err != nil {
		t.Fatalf("sampleRealThumbnails: %v (skips=%v)", err, skips)
	}
	byID := make(map[string]sampledThumbnailInfo, len(sampled))
	for _, item := range sampled {
		byID[item.Kind+":"+item.InternalID] = item
	}
	if len(byID) != 4 {
		t.Fatalf("sampled count = %d, want 4 (%+v)", len(byID), sampled)
	}

	want := map[string]struct {
		relPath string
		sha     string
	}{
		"series:s_orig": {seriesOrigThumbsRelDir + "/s_orig.jpg", sha256HexBytes(origSeriesPNG)},
		"series:s_leg":  {seriesThumbsRelDir + "/s_leg.jpg", sha256HexBytes(legacySeriesPNG)},
		"book:b_orig":   {bookOrigThumbsRelDir + "/b_orig.jpg", sha256HexBytes(origBookPNG)},
		"book:b_leg":    {bookThumbsRelDir + "/b_leg.jpg", sha256HexBytes(legacyBookPNG)},
	}
	for k, w := range want {
		got, ok := byID[k]
		if !ok {
			t.Fatalf("missing sampled entry %s", k)
		}
		if got.RelPath != w.relPath || got.ExpectedSHA256 != w.sha {
			t.Fatalf("%s: got (rel=%q sha=%s), want (rel=%q sha=%s)", k, got.RelPath, got.ExpectedSHA256, w.relPath, w.sha)
		}
		if _, err := os.Stat(filepath.Join(dstDir, filepath.FromSlash(w.relPath))); err != nil {
			t.Fatalf("%s copied file missing at %s: %v", k, w.relPath, err)
		}
	}

	// Verify findThumbInSrcDir prefers originals/ over legacy flat dirs.
	foundSeries, _ := findThumbInSrcDir(srcDir, "series", "s_orig.jpg", "s_orig")
	if destRelDirForMatchedThumb("series", foundSeries) != seriesOrigThumbsRelDir {
		t.Fatalf("findThumbInSrcDir(series, s_orig.jpg) = %q, want originals/series", foundSeries)
	}
	foundBook, _ := findThumbInSrcDir(srcDir, "book", "b_orig.jpg", "b_orig")
	if destRelDirForMatchedThumb("book", foundBook) != bookOrigThumbsRelDir {
		t.Fatalf("findThumbInSrcDir(book, b_orig.jpg) = %q, want originals/books", foundBook)
	}

	// Verify discoverUpgradedThumbnailProbes also resolves originals/ + legacy seamlessly.
	resolved, failures := discoverUpgradedThumbnailProbes(ctx, dstDir, db, true)
	if len(failures) != 0 || len(resolved) != 4 {
		t.Fatalf("discoverUpgradedThumbnailProbes: resolved=%d failures=%v", len(resolved), failures)
	}
	resByID := make(map[string]resolvedSampledThumbnail, len(resolved))
	for _, r := range resolved {
		resByID[r.Kind+":"+r.InternalID] = r
	}
	for k, w := range want {
		got := resByID[k]
		if got.RelPath != w.relPath || got.ExpectedSHA256 != w.sha {
			t.Fatalf("discover %s: got (rel=%q sha=%s), want (rel=%q sha=%s)", k, got.RelPath, got.ExpectedSHA256, w.relPath, w.sha)
		}
	}
}
