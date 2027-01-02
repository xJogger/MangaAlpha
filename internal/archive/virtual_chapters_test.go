package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makeTinyTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{r, g, b, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func writeTestZIPFile(t *testing.T, dest string, files map[string][]byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %q: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write zip %s: %v", dest, err)
	}
	return int64(buf.Len())
}

func TestAnalyzeVirtualChaptersFromPages(t *testing.T) {
	t.Parallel()

	t.Run("flat_archive_is_single", func(t *testing.T) {
		pages := []PageEntry{
			{Number: 1, Name: "001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "003.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 4, Name: "004.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		res := AnalyzeVirtualChaptersFromPages(pages)
		if res.State != database.VirtualChaptersStateSingle || len(res.Chapters) != 0 {
			t.Fatalf("got %+v, want single with 0 chapters", res)
		}
	})

	t.Run("single_wrapper_folder_is_single", func(t *testing.T) {
		pages := []PageEntry{
			{Number: 1, Name: "Vol01/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "Vol01/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "Vol01/003.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 4, Name: "Vol01/004.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		res := AnalyzeVirtualChaptersFromPages(pages)
		if res.State != database.VirtualChaptersStateSingle || len(res.Chapters) != 0 {
			t.Fatalf("got %+v, want single", res)
		}
	})

	t.Run("multi_subfolder_with_common_ancestor_and_noise_filtered", func(t *testing.T) {
		pages := []PageEntry{
			{Number: 1, Name: "cover.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "__MACOSX/Series/第200话/._001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "Series/cover/001.jpg", Format: formatZIP, MimeType: "image/jpeg"}, // <2 images -> noise
			{Number: 4, Name: "Series/第200话/._001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 5, Name: "Series/第200话/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 6, Name: "Series/第200话/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 7, Name: "Series/第200话/003.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 8, Name: "Series/第201话 决战/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 9, Name: "Series/第201话 决战/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 10, Name: "Series/第202.5话/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 11, Name: "Series/第202.5话/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		res := AnalyzeVirtualChaptersFromPages(pages)
		if res.State != database.VirtualChaptersStateParsed {
			t.Fatalf("state = %q, want parsed", res.State)
		}
		if len(res.Chapters) != 3 {
			t.Fatalf("chapters len = %d (%+v), want 3", len(res.Chapters), res.Chapters)
		}
		want := []struct {
			idx    int
			prefix string
			title  string
			label  string
			sort   float64
			start  int
			count  int
		}{
			{1, "Series/第200话", "第200话", "200", 200, 5, 3},
			{2, "Series/第201话 决战", "第201话 决战", "201", 201, 8, 2},
			{3, "Series/第202.5话", "第202.5话", "202.5", 202.5, 10, 2},
		}
		for i, w := range want {
			got := res.Chapters[i]
			if got.ChapterIndex != w.idx || got.FolderPrefix != w.prefix || got.Title != w.title ||
				got.NumberLabel != w.label || got.NumberSort != w.sort ||
				got.StartPage != w.start || got.PageCount != w.count {
				t.Errorf("chapter[%d] = %+v, want %+v", i, got, w)
			}
		}
	})

	t.Run("non_monotonic_chapter_numbers_fallback_to_chapter_index_sort", func(t *testing.T) {
		pages := []PageEntry{
			{Number: 1, Name: "Vol1_Ch1/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "Vol1_Ch1/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "Vol1_Ch2/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 4, Name: "Vol1_Ch2/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 5, Name: "Vol2_Ch1/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 6, Name: "Vol2_Ch1/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		res := AnalyzeVirtualChaptersFromPages(pages)
		if res.State != database.VirtualChaptersStateParsed || len(res.Chapters) != 3 {
			t.Fatalf("got %+v, want 3 parsed chapters", res)
		}
		for i, ch := range res.Chapters {
			if ch.NumberSort != float64(i+1) {
				t.Errorf("chapter[%d].NumberSort = %v, want %v", i, ch.NumberSort, float64(i+1))
			}
		}
	})

	t.Run("pdf_epub_virtual_formats_always_single", func(t *testing.T) {
		for _, fmtName := range []string{formatPDF, formatEPUB, formatVirtual} {
			pages := []PageEntry{
				{Number: 1, Name: "Ch01/001.jpg", Format: fmtName, MimeType: "image/jpeg"},
				{Number: 2, Name: "Ch01/002.jpg", Format: fmtName, MimeType: "image/jpeg"},
				{Number: 3, Name: "Ch02/001.jpg", Format: fmtName, MimeType: "image/jpeg"},
				{Number: 4, Name: "Ch02/002.jpg", Format: fmtName, MimeType: "image/jpeg"},
			}
			res := AnalyzeVirtualChaptersFromPages(pages)
			if res.State != database.VirtualChaptersStateSingle {
				t.Errorf("format %q returned %q, want single", fmtName, res.State)
			}
		}
	})

	t.Run("interleaved_non_contiguous_folders_rejected", func(t *testing.T) {
		pages := []PageEntry{
			{Number: 1, Name: "Ch01/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "Ch02/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "Ch01/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 4, Name: "Ch02/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		res := AnalyzeVirtualChaptersFromPages(pages)
		if res.State != database.VirtualChaptersStateSingle {
			t.Fatalf("interleaved folders should fall back to single, got %+v", res)
		}
	})
}

func TestCanHaveVirtualChaptersStrictlyExcludesNonZipRar(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want bool
	}{
		{"pack.cbz", true},
		{"pack.zip", true},
		{"pack.cbr", true},
		{"pack.rar", true},
		{"pack.CBZ", true},
		{"doc.pdf", false},
		{"book.epub", false},
		{"book.kepub.epub", false},
		{"unsupported.7z", false},
		{"unsupported.cb7", false},
		{"folder", false},
	}
	for _, tc := range cases {
		if got := CanHaveVirtualChapters(database.Book{Name: tc.name}); got != tc.want {
			t.Errorf("CanHaveVirtualChapters(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestInspectVirtualChaptersRealZIPAndNestedArchiveIgnored(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "vc.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	svc := NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(svc.Close)

	libDir := filepath.Join(tmpDir, "lib")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libDir, RootPath: libDir, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	p1 := makeTinyTestPNG(t, 200, 10, 10)
	p2 := makeTinyTestPNG(t, 10, 200, 10)
	// Nested .cbz/.zip/.rar/.7z files must be strictly ignored (1A / 1C).
	nestedZIP := []byte("PK\x03\x04fake-nested-zip-payload")
	packPath := filepath.Join(libDir, "PackSeries", "200-201.cbz")
	packSize := writeTestZIPFile(t, packPath, map[string][]byte{
		"OnePiece/第200话/001.png": p1,
		"OnePiece/第200话/002.png": p2,
		"OnePiece/第201话/001.png": p2,
		"OnePiece/第201话/002.png": p1,
		"OnePiece/第201话/003.png": p2,
		"OnePiece/nested.cbz":    nestedZIP,
		"OnePiece/nested.rar":    nestedZIP,
		"OnePiece/nested.7z":     nestedZIP,
		"__MACOSX/._junk.png":    p1,
	})
	nestedOnlyPath := filepath.Join(libDir, "PackSeries", "nested_only.zip")
	nestedOnlySize := writeTestZIPFile(t, nestedOnlyPath, map[string][]byte{
		"Ch01/sub1.cbz": nestedZIP,
		"Ch02/sub2.zip": nestedZIP,
		"Ch03/sub3.cbr": nestedZIP,
	})

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','s1','lib1','cid1','PackSeries','PackSeries',2,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES
 ('b1','b1','s1','lib1','PackSeries/200-201.cbz','cid1','200-201.cbz',?,'PackSeries/200-201.cbz','',?,1,?,?,'scan'),
 ('b2','b2','s1','lib1','PackSeries/nested_only.zip','cid1','nested_only.zip',?,'PackSeries/nested_only.zip','',?,2,?,?,'scan')`,
		packSize, nowStr, nowStr, nowStr, nestedOnlySize, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("seed books: %v", err)
	}

	b1, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatalf("BookByID(b1): %v", err)
	}
	res1, err := svc.InspectVirtualChapters(ctx, b1)
	if err != nil {
		t.Fatalf("InspectVirtualChapters(b1): %v", err)
	}
	if res1.State != database.VirtualChaptersStateParsed || len(res1.Chapters) != 2 {
		t.Fatalf("b1 analysis = %+v, want parsed with 2 chapters", res1)
	}
	if res1.Chapters[0].Title != "第200话" || res1.Chapters[0].StartPage != 1 || res1.Chapters[0].PageCount != 2 {
		t.Fatalf("unexpected chapter 0: %+v", res1.Chapters[0])
	}
	if res1.Chapters[1].Title != "第201话" || res1.Chapters[1].StartPage != 3 || res1.Chapters[1].PageCount != 3 {
		t.Fatalf("unexpected chapter 1: %+v", res1.Chapters[1])
	}

	b2, err := store.BookByID(ctx, "b2")
	if err != nil {
		t.Fatalf("BookByID(b2): %v", err)
	}
	res2, err := svc.InspectVirtualChapters(ctx, b2)
	if err != nil {
		t.Fatalf("InspectVirtualChapters(b2): %v", err)
	}
	if res2.State != database.VirtualChaptersStateSingle || len(res2.Chapters) != 0 {
		t.Fatalf("nested-archives-only zip must stay single with 0 chapters (1A), got %+v", res2)
	}
}

func TestVirtualChaptersAppleDoubleInterleavedFallbackAndZeroComicInfo(t *testing.T) {
	t.Run("ignoredEntry_filters_nested_macosx_and_appledouble", func(t *testing.T) {
		for _, junk := range []string{
			"__MACOSX/001.jpg",
			"Ch05/__MACOSX/._Page01.jpg",
			"Series\\Ch05\\__macosx\\001.png",
			"Ch05/._001.jpg",
			"._cover.jpg",
			"Ch05/.DS_Store",
			"Ch05/Thumbs.db",
		} {
			if !ignoredEntry(junk) {
				t.Errorf("ignoredEntry(%q) = false, want true", junk)
			}
		}
		for _, valid := range []string{
			"Ch05/(00)扉页.jpg",
			"Ch05/001.jpg",
			"Series/第01话/page_01.webp",
		} {
			if ignoredEntry(valid) {
				t.Errorf("ignoredEntry(%q) = true, want false", valid)
			}
		}
	})

	t.Run("mid_chapter_gap_or_overlap_falls_back_whole_pack_to_single", func(t *testing.T) {
		// Ch01 has a hole [1, 3, 4] while Ch02 and Ch03 are contiguous -> MUST NOT silently drop Ch01!
		gapped := []PageEntry{
			{Number: 1, Name: "Ch01/(00)cover.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 2, Name: "Ch01/._001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 3, Name: "Ch01/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 4, Name: "Ch01/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 5, Name: "Ch02/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 6, Name: "Ch02/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 7, Name: "Ch03/001.jpg", Format: formatZIP, MimeType: "image/jpeg"},
			{Number: 8, Name: "Ch03/002.jpg", Format: formatZIP, MimeType: "image/jpeg"},
		}
		if res := AnalyzeVirtualChaptersFromPages(gapped); res.State != database.VirtualChaptersStateSingle {
			t.Fatalf("gapped >=2-image chapter should fall back whole pack to single, got %+v", res)
		}
	})

	t.Run("real_zip_with_nested_appledouble_and_comicinfo_parses_cleanly_without_catalog_bump", func(t *testing.T) {
		ctx := context.Background()
		tmpDir := t.TempDir()
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))

		store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "vc_p1.db"))
		if err != nil {
			t.Fatalf("OpenTestStore: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })
		cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
		if err != nil {
			t.Fatalf("cache.New: %v", err)
		}
		t.Cleanup(func() { _ = cacheMgr.Close() })
		svc := NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
		t.Cleanup(svc.Close)

		libDir := filepath.Join(tmpDir, "lib")
		if err := store.UpsertLibrary(ctx, database.Library{
			ID: "lib1", Name: "Local", ProviderType: database.ProviderLocal,
			RootCID: "local:" + libDir, RootPath: libDir, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}

		p1 := makeTinyTestPNG(t, 200, 10, 10)
		p2 := makeTinyTestPNG(t, 10, 200, 10)
		comicInfoXML := []byte(`<ComicInfo><Title>ShouldNotBeCached</Title><Summary>ShouldNotMutate</Summary></ComicInfo>`)
		packPath := filepath.Join(libDir, "PackSeries", "appledouble.cbz")
		packSize := writeTestZIPFile(t, packPath, map[string][]byte{
			"ComicInfo.xml":              comicInfoXML,
			"Ch05/(00)扉页.png":            p1,
			"Ch05/._001.png":             p1,
			"Ch05/__MACOSX/._Page01.png": p1,
			"Ch05/001.png":               p2,
			"Ch05/002.png":               p1,
			"Ch06/001.png":               p2,
			"Ch06/002.png":               p1,
		})
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','s1','lib1','cid1','PackSeries','PackSeries',1,?,?,'scan')`, nowStr, nowStr); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','b1','s1','lib1','PackSeries/appledouble.cbz','cid1','appledouble.cbz',?,'PackSeries/appledouble.cbz','',?,1,?,?,'scan')`,
			packSize, nowStr, nowStr, nowStr); err != nil {
			t.Fatal(err)
		}
		revBefore, err := store.CatalogRevision(ctx)
		if err != nil {
			t.Fatal(err)
		}

		b1, err := store.BookByID(ctx, "b1")
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.InspectVirtualChapters(ctx, b1)
		if err != nil {
			t.Fatalf("InspectVirtualChapters: %v", err)
		}
		if res.State != database.VirtualChaptersStateParsed || len(res.Chapters) != 2 {
			t.Fatalf("analysis = %+v, want parsed with 2 chapters (Ch05+Ch06)", res)
		}
		if res.Chapters[0].Title != "Ch05" || res.Chapters[0].StartPage != 1 || res.Chapters[0].PageCount != 3 {
			t.Fatalf("Ch05 = %+v, want start=1 count=3", res.Chapters[0])
		}
		if res.Chapters[1].Title != "Ch06" || res.Chapters[1].StartPage != 4 || res.Chapters[1].PageCount != 2 {
			t.Fatalf("Ch06 = %+v, want start=4 count=2", res.Chapters[1])
		}

		// Close service to drain any queued async ComicInfo workers and verify 0 ComicInfo extraction & 0 catalog bump.
		svc.Close()
		meta, hasMeta, err := store.BookMetadataByID(ctx, "b1")
		if err != nil {
			t.Fatal(err)
		}
		if hasMeta && meta.Title == "ShouldNotBeCached" {
			t.Fatalf("InspectVirtualChapters leaked ComicInfo extraction into book_metadata: %+v", meta)
		}
		if revAfter, err := store.CatalogRevision(ctx); err != nil || revAfter != revBefore {
			t.Fatalf("InspectVirtualChapters bumped shelf_revision.catalog %d -> %d (err=%v)", revBefore, revAfter, err)
		}
	})
}
