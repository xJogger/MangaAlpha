package pagefavorites

import (
	"archive/zip"
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func encodeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeTestGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.White, color.Black}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func writeTestCBZ(t *testing.T, dest string, pages map[string][]byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range pages {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write cbz: %v", err)
	}
	return int64(buf.Len())
}

func TestNormalizeCropValidation(t *testing.T) {
	t.Parallel()
	got, err := NormalizeCrop(nil)
	if err != nil || got != DefaultFullPageCrop {
		t.Fatalf("NormalizeCrop(nil) = (%v, %v), want %v", got, err, DefaultFullPageCrop)
	}
	valid := [4]float64{0.1, 0.2, 0.5, 0.8}
	got, err = NormalizeCrop(&valid)
	if err != nil || got != valid {
		t.Fatalf("NormalizeCrop(valid) = (%v, %v)", got, err)
	}
	// Slight floating-point overshoot within tolerance (1.00005) clamps cleanly.
	nearEdge := [4]float64{0.25, 0.25, 0.75005, 0.75005}
	got, err = NormalizeCrop(&nearEdge)
	if err != nil || got[0]+got[2] > 1.0 || got[1]+got[3] > 1.0 {
		t.Fatalf("NormalizeCrop(nearEdge) = (%v, %v)", got, err)
	}
	badCases := [][4]float64{
		{-0.1, 0, 0.5, 0.5},
		{0, 0, 0, 0.5},
		{0.5, 0.5, 0.6, 0.5},
		{math.NaN(), 0, 1, 1},
		{0, math.Inf(1), 1, 1},
	}
	for _, tc := range badCases {
		c := tc
		if _, err := NormalizeCrop(&c); !errors.Is(err, ErrInvalidCrop) {
			t.Fatalf("NormalizeCrop(%v) err = %v, want ErrInvalidCrop", tc, err)
		}
	}
}

func TestServicePersistDedupOfflineSurvivalAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "svc.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	p1PNG := encodeTestPNG(t, 1280, 1920, color.RGBA{R: 220, G: 80, B: 60, A: 255})
	p2JPG := encodeTestJPEG(t, 800, 600, color.RGBA{R: 40, G: 160, B: 220, A: 255})
	p3GIF := encodeTestGIF(t, 320, 480)
	cbzPath := filepath.Join(tmpDir, "lib", "TestSeries", "Vol01.cbz")
	cbzSize := writeTestCBZ(t, cbzPath, map[string][]byte{
		"001.png": p1PNG,
		"002.jpg": p2JPG,
		"003.gif": p3GIF,
	})

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Local", ProviderType: database.ProviderLocal,
		RootCID: "local:lib1", RootPath: filepath.Join(tmpDir, "lib"), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-28T01:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id, short_id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES('ser1', 's1', 'lib1', 'c1', 'TestSeries', 'TestSeries', 1, ?, ?, 'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, sha1, pick_code, number_sort, created_at, updated_at, seen_scan_id)
VALUES('book1', 'b1', 'ser1', 'lib1', 'TestSeries/Vol01.cbz', 'c1', 'Vol01.cbz', ?, 'abc123', 'TestSeries/Vol01.cbz', 1, ?, ?, 'scan1')`, cbzSize, now, now); err != nil {
		t.Fatal(err)
	}

	svc := New(store, archSvc, tmpDir, logger)
	ctxA := database.WithUserScope(ctx, database.UserScope{UserID: "userA", AllLibraries: true})
	ctxB := database.WithUserScope(ctx, database.UserScope{UserID: "userB", AllLibraries: true})

	// 1. Create page 1 (PNG 1280x1920) -> thumbnail must scale max edge to 640 (426x640).
	favA, createdA, err := svc.Create(ctxA, "book1", 1, nil)
	if err != nil || !createdA {
		t.Fatalf("Create(userA, p1) = (%+v, %v, %v)", favA, createdA, err)
	}
	if favA.MimeType != "image/png" || favA.Width != 1280 || favA.Height != 1920 || favA.ByteSize != int64(len(p1PNG)) {
		t.Fatalf("unexpected saved metadata: %+v", favA)
	}
	// Page 2 (JPEG) and Page 3 (GIF) also succeed.
	if _, created2, err := svc.Create(ctxA, "book1", 2, nil); err != nil || !created2 {
		t.Fatalf("Create(p2 jpeg): created=%v err=%v", created2, err)
	}
	if _, created3, err := svc.Create(ctxA, "book1", 3, nil); err != nil || !created3 {
		t.Fatalf("Create(p3 gif): created=%v err=%v", created3, err)
	}
	// Out of range page 4 fails cleanly.
	if _, _, err := svc.Create(ctxA, "book1", 4, nil); !errors.Is(err, ErrPageOutOfRange) {
		t.Fatalf("Create(p4) err = %v, want ErrPageOutOfRange", err)
	}

	// 2. UserB saves identical page 1 -> dedupes same on-disk SHA-256 original & thumb files.
	favB, createdB, err := svc.Create(ctxB, "book1", 1, nil)
	if err != nil || !createdB {
		t.Fatalf("Create(userB, p1) = (%+v, %v, %v)", favB, createdB, err)
	}
	if favB.ImageRelPath != favA.ImageRelPath || favB.ThumbRelPath != favA.ThumbRelPath {
		t.Fatalf("expected content SHA-256 dedup: A=%s B=%s", favA.ImageRelPath, favB.ImageRelPath)
	}

	// 3. UD-01 Offline survival: delete original CBZ and nil out archive service -> ReadAsset still returns exact bytes!
	if err := os.Remove(cbzPath); err != nil {
		t.Fatal(err)
	}
	offlineSvc := New(store, nil, tmpDir, logger)
	origBytes, origMIME, _, err := offlineSvc.ReadAsset(ctxA, favA.ID, false)
	if err != nil || origMIME != "image/png" || !bytes.Equal(origBytes, p1PNG) {
		t.Fatalf("offline ReadAsset(orig) mime=%q len=%d err=%v", origMIME, len(origBytes), err)
	}
	thumbBytes, thumbMIME, _, err := offlineSvc.ReadAsset(ctxA, favA.ID, true)
	if err != nil || thumbMIME != "image/jpeg" || len(thumbBytes) == 0 {
		t.Fatalf("offline ReadAsset(thumb) mime=%q len=%d err=%v", thumbMIME, len(thumbBytes), err)
	}
	thumbCfg, _, err := image.DecodeConfig(bytes.NewReader(thumbBytes))
	if err != nil || thumbCfg.Height != PageFavoriteThumbMaxEdge || thumbCfg.Width > PageFavoriteThumbMaxEdge {
		t.Fatalf("unexpected thumb dimensions %dx%d (err=%v)", thumbCfg.Width, thumbCfg.Height, err)
	}

	// 4. Shared refcount deletion + concurrent safety: deleting userA keeps file readable by userB;
	//    deleting userB physically removes both original and thumbnail from disk.
	origDiskPath := filepath.Join(svc.RootDir(), filepath.FromSlash(favA.ImageRelPath))
	thumbDiskPath := filepath.Join(svc.RootDir(), filepath.FromSlash(favA.ThumbRelPath))

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = svc.DeleteByID(ctxA, favA.ID)
	}()
	go func() {
		defer wg.Done()
		_, _, _, _ = offlineSvc.ReadAsset(ctxB, favB.ID, false)
	}()
	wg.Wait()

	if _, err := os.Stat(origDiskPath); err != nil {
		t.Fatalf("shared original file removed prematurely while userB holds ref: %v", err)
	}
	if deleted, err := svc.DeleteByID(ctxB, favB.ID); err != nil || !deleted {
		t.Fatalf("DeleteByID(userB) = (%v, %v)", deleted, err)
	}
	if _, err := os.Stat(origDiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan original file still exists after last ref deleted: err=%v", err)
	}
	if _, err := os.Stat(thumbDiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan thumb file still exists after last ref deleted: err=%v", err)
	}

	// 5. Path traversal guard.
	for _, bad := range []string{"../escape.jpg", "/etc/passwd", "originals/../../escape.jpg", ""} {
		if _, err := svc.resolveAssetPath(bad); err == nil {
			t.Fatalf("resolveAssetPath(%q) succeeded, want error", bad)
		}
	}
}
