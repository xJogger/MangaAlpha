package extmeta

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestLibraryExportDualLayerCoversPreferOriginalsWithLegacyFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, manager, dataDir := newTestManager(t, ManagerOptions{})

	// Prepare distinct cover bytes for each tier and path so we can verify exact selection.
	seriesOrigPNG := makeExportTestPNG(t, 10, 200, 30)
	seriesLegacyJPG := makeExportTestJPEG(t, 200, 10, 10)
	bookOrigPNG := makeExportTestPNG(t, 30, 60, 220)
	bookLegacyJPG := makeExportTestJPEG(t, 220, 180, 10)
	bgmLargeJPG := makeExportTestJPEG(t, 180, 30, 180)
	bgmCommonPNG := makeExportTestPNG(t, 40, 170, 170)
	bgmLegacyJPG := makeExportTestJPEG(t, 120, 120, 120)

	// 1. Series & book originals directories (v4.12 dual-layer masters).
	origSeriesDir := filepath.Join(dataDir, "thumbnails", "originals", "series")
	legacySeriesDir := filepath.Join(dataDir, "thumbnails", "series")
	origBooksDir := filepath.Join(dataDir, "thumbnails", "originals", "books")
	legacyBooksDir := filepath.Join(dataDir, "book-thumbnails")
	bgmOrigDir := filepath.Join(dataDir, "thumbnails", "bangumi", "originals")
	bgmLegacyDir := filepath.Join(dataDir, "thumbnails", "bangumi")

	for _, dir := range []string{origSeriesDir, legacySeriesDir, origBooksDir, legacyBooksDir, bgmOrigDir, bgmLegacyDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// s_orig_only: only exists under thumbnails/originals/series/ (no legacy flat file).
	if err := os.WriteFile(filepath.Join(origSeriesDir, "s_orig_only.png"), seriesOrigPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	// s_both: both originals/ and legacy exist -> originals MUST win.
	if err := os.WriteFile(filepath.Join(origSeriesDir, "s_both.png"), seriesOrigPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacySeriesDir, "s_both.png"), seriesLegacyJPG, 0o600); err != nil {
		t.Fatal(err)
	}
	// s_legacy_only: only exists under legacy thumbnails/series/ -> fallback MUST work.
	if err := os.WriteFile(filepath.Join(legacySeriesDir, "s_legacy.jpg"), seriesLegacyJPG, 0o600); err != nil {
		t.Fatal(err)
	}
	// b_orig_only: only exists under thumbnails/originals/books/ (no legacy book-thumbnails/ file).
	if err := os.WriteFile(filepath.Join(origBooksDir, "b_orig_only.png"), bookOrigPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	// b_legacy_only: only exists under legacy book-thumbnails/.
	if err := os.WriteFile(filepath.Join(legacyBooksDir, "b_legacy.jpg"), bookLegacyJPG, 0o600); err != nil {
		t.Fatal(err)
	}
	// Bangumi covers:
	// - subject 8001: has large.jpg, common.png, and legacy flat -> large.jpg MUST win.
	// - subject 8002: has common.png only (no flat) -> common.png MUST work.
	// - subject 8003: legacy flat only -> legacy flat MUST work.
	if err := os.WriteFile(filepath.Join(bgmOrigDir, "bgm_8001.large.jpg"), bgmLargeJPG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bgmOrigDir, "bgm_8001.common.png"), bgmCommonPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bgmLegacyDir, "bgm_8001.jpg"), bgmLegacyJPG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bgmOrigDir, "bgm_8002.common.png"), bgmCommonPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bgmLegacyDir, "bgm_8003.jpg"), bgmLegacyJPG, 0o600); err != nil {
		t.Fatal(err)
	}

	now := "2026-12-30T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_dl','DualLayerLib','root_dl','local','',1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_orig_only','lib_dl','c1','SeriesOrigOnly','SeriesOrigOnly',1,?,?,'scan1'),
  ('s_both','lib_dl','c2','SeriesBoth','SeriesBoth',1,?,?,'scan1'),
  ('s_legacy','lib_dl','c3','SeriesLegacy','SeriesLegacy',1,?,?,'scan1'),
  ('s_book_fb','lib_dl','c4','SeriesBookFallback','SeriesBookFallback',1,?,?,'scan1'),
  ('s_bgm_large','lib_dl','c5','SeriesBgmLarge','SeriesBgmLarge',1,?,?,'scan1'),
  ('s_bgm_common','lib_dl','c6','SeriesBgmCommon','SeriesBgmCommon',1,?,?,'scan1'),
  ('s_bgm_legacy','lib_dl','c7','SeriesBgmLegacy','SeriesBgmLegacy',1,?,?,'scan1');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_orig_only','s_orig_only','lib_dl','f1','c1','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_both','s_both','lib_dl','f2','c2','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_legacy','s_legacy','lib_dl','f3','c3','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_fb','s_book_fb','lib_dl','f4','c4','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_bgm1','s_bgm_large','lib_dl','f5','c5','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_bgm2','s_bgm_common','lib_dl','f6','c6','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_bgm3','s_bgm_legacy','lib_dl','f7','c7','Vol01.cbz',100,'',1,?,?,'scan1');

INSERT INTO series_metadata(series_id,title,bgm_subject_id,updated_at) VALUES
  ('s_orig_only','OrigOnlyTitle',0,?),
  ('s_both','BothTitle',0,?),
  ('s_legacy','LegacyTitle',0,?),
  ('s_book_fb','BookFallbackTitle',0,?),
  ('s_bgm_large','BgmLargeTitle',8001,?),
  ('s_bgm_common','BgmCommonTitle',8002,?),
  ('s_bgm_legacy','BgmLegacyTitle',8003,?);

INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('s_orig_only','b_orig_only','v1','s_orig_only.png','image/png',16,24,100,?,?),
  ('s_both','b_both','v1','s_both.png','image/png',16,24,100,?,?),
  ('s_legacy','b_legacy','v1','s_legacy.jpg','image/jpeg',16,24,100,?,?);

INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('b_orig_only','v1','b_orig_only.png','image/png',16,24,100,?,?),
  ('b_legacy','v1','b_legacy.jpg','image/jpeg',16,24,100,?,?),
  ('b_fb','v1','b_orig_only.png','image/png',16,24,100,?,?);
`,
		now, now,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now,
		now, now, now, now, now, now, now,
		now, now, now, now, now, now,
		now, now, now, now, now, now,
	); err != nil {
		t.Fatal(err)
	}

	destPath := filepath.Join(t.TempDir(), "dual-layer-export.sqlite")
	stats, err := manager.ExportLibraryToSQLite(ctx, destPath, LibraryExportOptions{
		LibraryIDs: []string{"lib_dl"},
		CoverMode:  ExportCoverModeAll,
	})
	if err != nil {
		t.Fatalf("ExportLibraryToSQLite: %v", err)
	}
	if stats.SeriesCount != 7 {
		t.Fatalf("SeriesCount = %d, want 7", stats.SeriesCount)
	}
	// 7 series covers + 3 book covers (b_orig_only, b_legacy, b_fb) = 10 covers total.
	if stats.CoverCount != 10 {
		t.Fatalf("CoverCount = %d, want 10 (no missing dual-layer covers)", stats.CoverCount)
	}

	db, err := sql.Open("sqlite", destPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	wantSeriesCovers := map[string][]byte{
		"OrigOnlyTitle":     seriesOrigPNG,
		"BothTitle":         seriesOrigPNG,
		"LegacyTitle":       seriesLegacyJPG,
		"BookFallbackTitle": bookOrigPNG,
		"BgmLargeTitle":     bgmLargeJPG,
		"BgmCommonTitle":    bgmCommonPNG,
		"BgmLegacyTitle":    bgmLegacyJPG,
	}
	for title, wantBytes := range wantSeriesCovers {
		var got []byte
		if err := db.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title=?`, title).Scan(&got); err != nil {
			t.Fatalf("query series cover for %q: %v", title, err)
		}
		if !bytes.Equal(got, wantBytes) {
			t.Fatalf("series %q cover mismatch: got %d bytes, want %d bytes", title, len(got), len(wantBytes))
		}
	}

	wantBookCovers := map[string][]byte{
		"OrigOnlyTitle":     bookOrigPNG,
		"LegacyTitle":       bookLegacyJPG,
		"BookFallbackTitle": bookOrigPNG,
	}
	for seriesTitle, wantBytes := range wantBookCovers {
		var got []byte
		if err := db.QueryRowContext(ctx, `
SELECT b.cover_blob
FROM books b JOIN entries e ON e.id = b.series_entry_id
WHERE e.title = ?`, seriesTitle).Scan(&got); err != nil {
			t.Fatalf("query book cover for %q: %v", seriesTitle, err)
		}
		if !bytes.Equal(got, wantBytes) {
			t.Fatalf("book cover in %q mismatch: got %d bytes, want %d bytes", seriesTitle, len(got), len(wantBytes))
		}
	}
}
