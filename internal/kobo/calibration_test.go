package kobo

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
	"sync/atomic"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	readercache "github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func TestEnsureComicCalibratesZeroSizeBookStableCacheKeyAndCover(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo_cal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-cal-owner", Password: t.Name() + "-pw", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_kobo_cal", Name: "KoboCalLib", ProviderType: database.ProviderLocal, RootPath: dir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 48, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 48; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 180, B: 90, A: 255})
		}
	}
	if err := png.Encode(w, img); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(dir, "cal_vol.cbz")
	if err := os.WriteFile(cbzPath, cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed the book with Size=0 and need_size_calibration=1 (pre-calibration state).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_kobo_cal','lib_kobo_cal','s_kobo_cal','KoboCalSeries','KoboCalLib/KoboCalSeries',1,'','','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_kobo_cal','s_kobo_cal','lib_kobo_cal','cal_vol.cbz','s_kobo_cal','cal_vol.cbz',0,0,1,'',?,1,'','','scan');`,
		fixturetime.NanosecondTimestamp(0)); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cm, err := readercache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()
	archives := archive.NewService(store, nil, cm, logger)
	defer archives.Close()

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer thumbSvc.Close()

	svc, err := NewService(ctx, dir, store, archives)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	var hookCalls atomic.Int32
	var hookSawSize atomic.Int64
	svc.SetFirstPageThumbnailHook(func(hookCtx context.Context, book database.Book, page1 []byte) {
		hookCalls.Add(1)
		hookSawSize.Store(book.Size)
		_ = thumbSvc.GenerateBookThumbnail(hookCtx, book, page1)
		_ = thumbSvc.Generate(hookCtx, book, page1)
	})

	device, err := store.CreateKoboDevice(ctx, "KoboCalDevice", "kobo-cal-digest", "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. First EnsureComic must calibrate book.Size BEFORE computing ComicCacheKey.
	path1, err := svc.EnsureComic(ctx, device.ID, "b_kobo_cal")
	if err != nil || path1 == "" {
		t.Fatalf("first EnsureComic failed: path=%q err=%v", path1, err)
	}

	calibrated, err := store.BookByID(ctx, "b_kobo_cal")
	if err != nil {
		t.Fatal(err)
	}
	if calibrated.Size != int64(cbzBuf.Len()) || calibrated.NeedSizeCalibration {
		t.Fatalf("book not calibrated in DB: size=%d want=%d needCal=%v", calibrated.Size, cbzBuf.Len(), calibrated.NeedSizeCalibration)
	}
	stableKey := ComicCacheKey(calibrated, device)
	if !svc.Cache.Has(stableKey) {
		t.Fatalf("expected KePub artifact stored under calibrated ComicCacheKey %+v", stableKey)
	}
	if hookCalls.Load() != 1 || hookSawSize.Load() != int64(cbzBuf.Len()) {
		t.Fatalf("firstPageHook calls=%d size=%d, want 1 and %d", hookCalls.Load(), hookSawSize.Load(), cbzBuf.Len())
	}
	if ok, err := thumbSvc.HasBookThumbnail(ctx, calibrated); err != nil || !ok {
		t.Fatalf("expected book thumbnail persisted by firstPageHook, ok=%v err=%v", ok, err)
	}
	if ok, err := thumbSvc.HasValid(ctx, "s_kobo_cal"); err != nil || !ok {
		t.Fatalf("expected series thumbnail persisted by firstPageHook, ok=%v err=%v", ok, err)
	}

	// 2. Second EnsureComic MUST hit the exact calibrated cache key with zero reconversion!
	completedBefore := svc.Queue.Status().CompletedCount
	path2, err := svc.EnsureComic(ctx, device.ID, "b_kobo_cal")
	if err != nil || path2 != path1 {
		t.Fatalf("second EnsureComic = (%q, %v), want cache hit %q", path2, err, path1)
	}
	if svc.Queue.Status().CompletedCount != completedBefore {
		t.Fatalf("second EnsureComic triggered redundant reconversion: %d -> %d", completedBefore, svc.Queue.Status().CompletedCount)
	}
	if hookCalls.Load() != 1 {
		t.Fatalf("second EnsureComic should hit cache without re-running hook: calls=%d", hookCalls.Load())
	}
}
