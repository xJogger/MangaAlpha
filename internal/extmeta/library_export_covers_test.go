package extmeta

import (
	"bytes"
	"database/sql"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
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

type failNetworkRoundTripper struct {
	calls atomic.Int64
}

func (f *failNetworkRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls.Add(1)
	return nil, errors.New("unexpected outbound network fetch during offline export")
}

func makeSizedTestImage(t *testing.T, w, h int, asPNG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / max(1, w)),
				G: uint8((y * 255) / max(1, h)),
				B: uint8(((x + y) * 127) / max(1, w+h)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if asPNG {
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func TestLibraryExportCoverQualityDerivedVsOriginalZeroUnpackZeroNetwork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Verify NormalizeExportCoverQuality enum validation.
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", CoverQualityDerived, false},
		{"derived", CoverQualityDerived, false},
		{"ORIGINAL", CoverQualityOriginal, false},
		{"4k", "", true},
		{"raw", "", true},
	} {
		got, err := NormalizeExportCoverQuality(tc.in)
		if tc.wantErr {
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("NormalizeExportCoverQuality(%q) err=%v, want ErrInvalidConfig", tc.in, err)
			}
		} else if err != nil || got != tc.want {
			t.Fatalf("NormalizeExportCoverQuality(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	netTrap := &failNetworkRoundTripper{}
	store, manager, dataDir := newTestManager(t, ManagerOptions{
		HTTPClient: &http.Client{Transport: netTrap},
	})

	// High-res masters: 1200x1800 PNG local series master, 1000x1500 JPEG custom book cover, 900x1200 JPEG Bangumi large master.
	hiResSeriesMaster := makeSizedTestImage(t, 1200, 1800, true)
	hiResCustomBook := makeSizedTestImage(t, 1000, 1500, false)
	hiResBgmLarge := makeSizedTestImage(t, 900, 1200, false)

	origSeriesDir := filepath.Join(dataDir, "thumbnails", "originals", "series")
	bookCoversDir := filepath.Join(dataDir, "book-covers")
	bgmOrigDir := filepath.Join(dataDir, "thumbnails", "bangumi", "originals")
	for _, dir := range []string{origSeriesDir, bookCoversDir, bgmOrigDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(origSeriesDir, "s_hi.png"), hiResSeriesMaster, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bookCoversDir, "custom_hi.jpg"), hiResCustomBook, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bgmOrigDir, "bgm_9001.large.jpg"), hiResBgmLarge, 0o600); err != nil {
		t.Fatal(err)
	}

	// Point library root at a nonexistent path (zero archive files on disk -> proves zero unpacking).
	missingRoot := filepath.Join(t.TempDir(), "nonexistent-archives")
	now := "2026-12-30T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_q','QualityLib','root_q','local',?,1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_hi_local','lib_q','c1','HiResLocal','HiResLocal',2,?,?,'scan1'),
  ('s_hi_bgm','lib_q','c2','HiResBgm','HiResBgm',1,?,?,'scan1');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_hi_1','s_hi_local','lib_q','f1','c1','Vol01.cbz',100,'',1,?,?,'scan1'),
  ('b_hi_1b','s_hi_local','lib_q','f1b','c1','Vol02.cbz',100,'',2,?,?,'scan1'),
  ('b_hi_2','s_hi_bgm','lib_q','f2','c2','Vol01.cbz',100,'',1,?,?,'scan1');

INSERT INTO series_metadata(series_id,title,bgm_subject_id,updated_at) VALUES
  ('s_hi_local','HiResLocalTitle',0,?),
  ('s_hi_bgm','HiResBgmTitle',9001,?);

INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('s_hi_local','b_hi_1','v1','s_hi.png','image/png',1200,1800,?, ?, ?);

INSERT INTO book_metadata(book_id,title,custom_cover_path,updated_at) VALUES
  ('b_hi_1','Vol 1','custom_hi.jpg',?);
`,
		missingRoot, now, now,
		now, now, now, now,
		now, now, now, now, now, now,
		now, now,
		len(hiResSeriesMaster), now, now,
		now,
	); err != nil {
		t.Fatal(err)
	}

	// 1. coverQuality="original" preserves exact master bytes & full dimensions.
	origDBPath := filepath.Join(t.TempDir(), "export-original.sqlite")
	origStats, err := manager.ExportLibraryToSQLite(ctx, origDBPath, LibraryExportOptions{
		LibraryIDs:   []string{"lib_q"},
		CoverMode:    ExportCoverModeAll,
		CoverQuality: CoverQualityOriginal,
	})
	if err != nil {
		t.Fatalf("ExportLibraryToSQLite(original): %v", err)
	}
	if origStats.CoverCount != 3 {
		t.Fatalf("original CoverCount = %d, want 3", origStats.CoverCount)
	}
	origDB, err := sql.Open("sqlite", origDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer origDB.Close()

	var metaQuality string
	if err := origDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='cover_quality'`).Scan(&metaQuality); err != nil || metaQuality != CoverQualityOriginal {
		t.Fatalf("original meta.cover_quality = %q err=%v, want %q", metaQuality, err, CoverQualityOriginal)
	}
	var gotLocalOrig, gotBgmOrig, gotBookOrig []byte
	if err := origDB.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HiResLocalTitle'`).Scan(&gotLocalOrig); err != nil {
		t.Fatal(err)
	}
	if err := origDB.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HiResBgmTitle'`).Scan(&gotBgmOrig); err != nil {
		t.Fatal(err)
	}
	if err := origDB.QueryRowContext(ctx, `SELECT cover_blob FROM books WHERE title='Vol 1'`).Scan(&gotBookOrig); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLocalOrig, hiResSeriesMaster) {
		t.Fatalf("original local series cover was altered: got %d bytes, want %d", len(gotLocalOrig), len(hiResSeriesMaster))
	}
	if !bytes.Equal(gotBgmOrig, hiResBgmLarge) {
		t.Fatalf("original bangumi cover was altered: got %d bytes, want %d", len(gotBgmOrig), len(hiResBgmLarge))
	}
	if !bytes.Equal(gotBookOrig, hiResCustomBook) {
		t.Fatalf("original custom book cover was altered: got %d bytes, want %d", len(gotBookOrig), len(hiResCustomBook))
	}

	// 2. coverQuality="derived" (default) downscales high-res masters to active hd preset (600px) JPEG <= 1 MiB.
	derivedDBPath := filepath.Join(t.TempDir(), "export-derived.sqlite")
	derivedStats, err := manager.ExportLibraryToSQLite(ctx, derivedDBPath, LibraryExportOptions{
		LibraryIDs: []string{"lib_q"},
		CoverMode:  ExportCoverModeAll,
	})
	if err != nil {
		t.Fatalf("ExportLibraryToSQLite(derived): %v", err)
	}
	if derivedStats.CoverCount != 3 {
		t.Fatalf("derived CoverCount = %d, want 3", derivedStats.CoverCount)
	}
	derivedDB, err := sql.Open("sqlite", derivedDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer derivedDB.Close()

	if err := derivedDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='cover_quality'`).Scan(&metaQuality); err != nil || metaQuality != CoverQualityDerived {
		t.Fatalf("derived meta.cover_quality = %q err=%v, want %q", metaQuality, err, CoverQualityDerived)
	}
	checkDerivedDims := func(label string, blob []byte, wantW, wantH int) {
		t.Helper()
		if int64(len(blob)) == 0 || int64(len(blob)) > maxExportDerivedCoverBytes {
			t.Fatalf("%s derived blob size = %d, want (0, %d]", label, len(blob), maxExportDerivedCoverBytes)
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(blob))
		if err != nil || format != "jpeg" || cfg.Width != wantW || cfg.Height != wantH {
			t.Fatalf("%s derived image = %s %dx%d err=%v, want jpeg %dx%d", label, format, cfg.Width, cfg.Height, err, wantW, wantH)
		}
	}
	var gotLocalDer, gotBgmDer, gotBookDer []byte
	if err := derivedDB.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HiResLocalTitle'`).Scan(&gotLocalDer); err != nil {
		t.Fatal(err)
	}
	if err := derivedDB.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HiResBgmTitle'`).Scan(&gotBgmDer); err != nil {
		t.Fatal(err)
	}
	if err := derivedDB.QueryRowContext(ctx, `SELECT cover_blob FROM books WHERE title='Vol 1'`).Scan(&gotBookDer); err != nil {
		t.Fatal(err)
	}
	checkDerivedDims("local series", gotLocalDer, 400, 600)
	checkDerivedDims("bangumi series", gotBgmDer, 450, 600)
	checkDerivedDims("custom book", gotBookDer, 400, 600)

	// 3. Switching active preset to compact (420px) is respected by coverQuality="derived".
	if _, _, err := store.SetCoverSizePreset(ctx, database.CoverSizePresetCompact); err != nil {
		t.Fatal(err)
	}
	compactDBPath := filepath.Join(t.TempDir(), "export-compact.sqlite")
	if _, err := manager.ExportLibraryToSQLite(ctx, compactDBPath, LibraryExportOptions{
		LibraryIDs:   []string{"lib_q"},
		CoverMode:    ExportCoverModeSeriesOnly,
		CoverQuality: CoverQualityDerived,
	}); err != nil {
		t.Fatalf("ExportLibraryToSQLite(compact derived): %v", err)
	}
	compactDB, err := sql.Open("sqlite", compactDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer compactDB.Close()
	var gotCompactLocal []byte
	if err := compactDB.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HiResLocalTitle'`).Scan(&gotCompactLocal); err != nil {
		t.Fatal(err)
	}
	checkDerivedDims("compact local series", gotCompactLocal, 280, 420)

	// 4. Invalid coverQuality fails closed with ErrInvalidConfig.
	if _, err := manager.ExportLibraryToSQLite(ctx, filepath.Join(t.TempDir(), "bad.sqlite"), LibraryExportOptions{
		CoverQuality: "ultra",
	}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid coverQuality err=%v, want ErrInvalidConfig", err)
	}

	// 5. Prove 0 outbound network requests across all exports.
	if calls := netTrap.calls.Load(); calls != 0 {
		t.Fatalf("expected 0 outbound network fetches during offline export, got %d", calls)
	}
}
