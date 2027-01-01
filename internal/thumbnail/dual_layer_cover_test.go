package thumbnail

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makeSolidJPEG(t *testing.T, w, h, quality int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeNoisyJPEG(t *testing.T, w, h, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8((x*73 ^ y*151 ^ (x * y)) & 0xff)
			img.SetRGBA(x, y, color.RGBA{R: v, G: v * 3, B: v * 7, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode noisy jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeSolidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestDualLayerLocalMasterAndGenerationalPresetSwitch(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// 1. Source image 1800x2400 -> master stored at 1600px/Q92 (1200x1600) in thumbnails/originals/series/,
	//    initial derived stored at hd 600px/Q82 (450x600) in thumbnails/derived/e0/series/.
	largePage := makeSolidJPEG(t, 1800, 2400, 95, color.RGBA{R: 40, G: 110, B: 200, A: 255})
	if err := svc.Generate(ctx, first, largePage); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	meta, ok, err := svc.metadata(ctx, first.SeriesID)
	if err != nil || !ok {
		t.Fatalf("metadata missing: ok=%v err=%v", ok, err)
	}
	masterPath := svc.origSeriesPath(meta.Path)
	masterBytes, err := os.ReadFile(masterPath)
	if err != nil {
		t.Fatalf("read master %s: %v", masterPath, err)
	}
	mCfg, mFmt, err := image.DecodeConfig(bytes.NewReader(masterBytes))
	if err != nil || mFmt != "jpeg" || mCfg.Width != 1200 || mCfg.Height != 1600 {
		t.Fatalf("master image = %s %dx%d err=%v, want jpeg 1200x1600", mFmt, mCfg.Width, mCfg.Height, err)
	}
	st, err := svc.Stats(ctx)
	if err != nil || st.Files != 1 || st.Bytes != int64(len(masterBytes)) {
		t.Fatalf("global_stats_rollup Stats = %+v, want files=1 bytes=%d (err=%v)", st, len(masterBytes), err)
	}
	if dSt := svc.DerivedStats(); dSt.Files != 1 || dSt.Bytes <= 0 {
		t.Fatalf("DerivedStats after Generate = %+v, want files=1 bytes>0", dSt)
	}

	// Verify hd (600) output.
	gotHD, ok, err := svc.Get(ctx, first.SeriesID)
	if err != nil || !ok || gotHD.Width != 450 || gotHD.Height != 600 {
		t.Fatalf("hd Get = %dx%d ok=%v err=%v, want 450x600", gotHD.Width, gotHD.Height, ok, err)
	}

	// 2. Cycle 600 (e0) -> 800 (e1) -> 420 (e2) -> 600 (e3) with concurrent readers (zero ENOENT, zero unpack, master preserved).
	transitions := []struct {
		preset string
		epoch  uint64
		wantW  int
		wantH  int
	}{
		{database.CoverSizePresetUHD, 1, 600, 800},
		{database.CoverSizePresetCompact, 2, 315, 420},
		{database.CoverSizePresetHD, 3, 450, 600},
	}
	for _, tc := range transitions {
		changed, newEpoch, err := store.SetCoverSizePreset(ctx, tc.preset)
		if err != nil || !changed || newEpoch != tc.epoch {
			t.Fatalf("SetCoverSizePreset(%s) = (%v, %d, %v), want (true, %d, nil)", tc.preset, changed, newEpoch, err, tc.epoch)
		}
		svc.ApplyCoverPreset(tc.preset, newEpoch)
		if err := svc.WaitInflight(ctx); err != nil {
			t.Fatalf("WaitInflight: %v", err)
		}

		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for range 8 {
			wg.Go(func() {
				d, ok, gErr := svc.Get(ctx, first.SeriesID)
				if gErr != nil || !ok || d.Width != tc.wantW || d.Height != tc.wantH {
					errCh <- gErr
					if gErr == nil {
						errCh <- os.ErrInvalid
					}
				}
			})
		}
		wg.Wait()
		close(errCh)
		for gErr := range errCh {
			t.Fatalf("preset %s concurrent Get failed: %v", tc.preset, gErr)
		}

		// Master file must remain completely untouched across every switch.
		afterMaster, err := os.ReadFile(masterPath)
		if err != nil || !bytes.Equal(afterMaster, masterBytes) {
			t.Fatalf("master altered after switching to %s: err=%v", tc.preset, err)
		}
		// Only current generation dir should remain under derived/.
		entries, err := os.ReadDir(svc.derivedDir)
		if err != nil {
			t.Fatal(err)
		}
		wantDir := derivedGenerationDirName(tc.epoch, 0)
		for _, e := range entries {
			if e.Name() != wantDir {
				t.Fatalf("stale derived dir %q still present after switching to %s", e.Name(), wantDir)
			}
		}
	}
}

func TestDerivedCacheP23JpegOnlyPassthroughAndNeverUpscale(t *testing.T) {
	ctx := t.Context()
	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// 1. Small JPEG <= 600px and <= 256 KiB -> zero-reencode exact byte passthrough, zero derived file written.
	smallJPG := makeSolidJPEG(t, 400, 570, 80, color.RGBA{R: 100, G: 120, B: 140, A: 255})
	if len(smallJPG) > CoverDerivedPassthroughMax {
		t.Fatalf("test fixture JPEG unexpectedly > 256 KiB: %d", len(smallJPG))
	}
	gotSmallJPG, err := svc.deriveCover(ctx, "bangumi", "small-jpg", smallJPG)
	if err != nil || gotSmallJPG.MediaType != "image/jpeg" || !bytes.Equal(gotSmallJPG.Bytes, smallJPG) {
		t.Fatalf("small JPEG did not pass through verbatim: mt=%q same=%v err=%v", gotSmallJPG.MediaType, bytes.Equal(gotSmallJPG.Bytes, smallJPG), err)
	}
	if svc.DerivedStats().Files != 0 {
		t.Fatalf("small JPEG passthrough should not create derived file: %+v", svc.DerivedStats())
	}

	// 2. Small PNG <= 600px -> MUST convert to JPEG (never passthrough PNG per P2-3) and NEVER upscale.
	smallPNG := makeSolidPNG(t, 120, 180, color.RGBA{R: 200, G: 60, B: 30, A: 255})
	gotPNG, err := svc.deriveCover(ctx, "series", "small-png", smallPNG)
	if err != nil || gotPNG.MediaType != "image/jpeg" || gotPNG.Width != 120 || gotPNG.Height != 180 {
		t.Fatalf("small PNG derive = %q %dx%d err=%v, want image/jpeg 120x180", gotPNG.MediaType, gotPNG.Width, gotPNG.Height, err)
	}
	if bytes.Equal(gotPNG.Bytes, smallPNG) {
		t.Fatal("PNG unexpectedly passed through without JPEG conversion")
	}

	// 3. Heavy JPEG <= 600px but > 256 KiB -> MUST NOT passthrough, MUST re-encode at preset quality without upscaling.
	heavyJPG := makeNoisyJPEG(t, 580, 580, 100)
	if len(heavyJPG) <= CoverDerivedPassthroughMax {
		t.Fatalf("expected noisy 580x580 Q100 JPEG > 256 KiB, got %d", len(heavyJPG))
	}
	gotHeavy, err := svc.deriveCover(ctx, "series", "heavy-jpg", heavyJPG)
	if err != nil || gotHeavy.MediaType != "image/jpeg" || gotHeavy.Width != 580 || gotHeavy.Height != 580 {
		t.Fatalf("heavy JPEG derive = %q %dx%d err=%v, want image/jpeg 580x580", gotHeavy.MediaType, gotHeavy.Width, gotHeavy.Height, err)
	}
	if bytes.Equal(gotHeavy.Bytes, heavyJPG) || len(gotHeavy.Bytes) >= len(heavyJPG) {
		t.Fatalf("heavy JPEG was not re-encoded smaller: got=%d orig=%d", len(gotHeavy.Bytes), len(heavyJPG))
	}
}

func TestBangumiD08StateMachineAndP24PublicCleanup(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,cover_source,updated_at)
VALUES(?,777,0,'bangumi',CURRENT_TIMESTAMP)`, first.SeriesID); err != nil {
		t.Fatal(err)
	}

	legacy420 := makeSolidJPEG(t, 280, 420, 75, color.RGBA{R: 50, G: 50, B: 200, A: 255})
	common400 := makeSolidJPEG(t, 400, 570, 85, color.RGBA{R: 20, G: 180, B: 60, A: 255})
	large1200 := makeSolidJPEG(t, 900, 1200, 92, color.RGBA{R: 220, G: 40, B: 40, A: 255})

	// Seed pre-v4.12 legacy flat bgm_777.jpg + .public on disk.
	legacyFile := filepath.Join(svc.bgmDir, "bgm_777.jpg")
	if err := os.WriteFile(legacyFile, legacy420, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyFile+".public", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var fetchCalls atomic.Int32
	var lastTier atomic.Value
	fetcher := func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		tier := database.BangumiCoverTierFromContext(fctx)
		lastTier.Store(tier)
		fetchCalls.Add(1)
		if tier == database.BangumiCoverTierLarge {
			return large1200, nil
		}
		return common400, nil
	}
	svc.SetBangumiCoverFetcher(fetcher)
	svc.SetPublicBangumiCoverFetcher(fetcher)

	pubCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader", AllowedLibraryIDs: []string{first.LibraryID}, AllowNSFW: false, ShowNSFW: false,
	})

	// 1. Default hd + epoch == 0 MUST serve legacy bgm_777.jpg verbatim with ZERO network calls!
	d0, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || !bytes.Equal(d0.Bytes, legacy420) || fetchCalls.Load() != 0 {
		t.Fatalf("epoch=0 legacy hit: ok=%v same=%v calls=%d err=%v", ok, bytes.Equal(d0.Bytes, legacy420), fetchCalls.Load(), err)
	}

	// 2. Also test cold fetch of another subject 778 in hd (epoch=0): fetches common, writes originals/bgm_778.common.jpg + .public.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET bgm_subject_id=778 WHERE series_id=?`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	dCommon, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 1 || lastTier.Load() != database.BangumiCoverTierCommon {
		t.Fatalf("cold hd fetch: ok=%v calls=%d tier=%v err=%v", ok, fetchCalls.Load(), lastTier.Load(), err)
	}
	// 400x570 common JPEG <= 600px & <= 256 KiB passes through zero-reencode!
	if !bytes.Equal(dCommon.Bytes, common400) {
		t.Fatal("expected 400x570 common JPEG to pass through zero-reencode in hd mode")
	}
	commonMaster := filepath.Join(svc.bgmOrigDir, "bgm_778.common.jpg")
	if _, err := os.Stat(commonMaster + ".public"); err != nil {
		t.Fatalf("expected common .public sidecar: %v", err)
	}

	// 3. Transition legacy hd (epoch=0) -> hd (600, epoch=1): MUST skip common & legacy, fetch large (1A rule),
	//    write originals/bgm_778.large.jpg + .public, AND P2-4 delete old common.* AND common.*.public!
	svc.ApplyCoverPreset(database.CoverSizePresetHD, 1)
	dHD, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 2 || lastTier.Load() != database.BangumiCoverTierLarge {
		t.Fatalf("hd(epoch=1) fetch: ok=%v calls=%d tier=%v err=%v", ok, fetchCalls.Load(), lastTier.Load(), err)
	}
	if dHD.Width != 450 || dHD.Height != 600 {
		t.Fatalf("hd(epoch=1) derived dimensions = %dx%d, want 450x600", dHD.Width, dHD.Height)
	}
	largeMaster := filepath.Join(svc.bgmOrigDir, "bgm_778.large.jpg")
	rawLargeOnDisk, err := os.ReadFile(largeMaster)
	if err != nil || !bytes.Equal(rawLargeOnDisk, large1200) {
		t.Fatalf("large master mismatch: err=%v len=%d want=%d", err, len(rawLargeOnDisk), len(large1200))
	}
	if _, err := os.Stat(largeMaster + ".public"); err != nil {
		t.Fatalf("large .public sidecar missing: %v", err)
	}
	// P2-4: old common master AND its .public sidecar MUST be removed!
	if _, err := os.Stat(commonMaster); !os.IsNotExist(err) {
		t.Fatalf("old common master still exists after hd(epoch=1) large upgrade: err=%v", err)
	}
	if _, err := os.Stat(commonMaster + ".public"); !os.IsNotExist(err) {
		t.Fatalf("P2-4 violation: old common .public sidecar leaked after hd(epoch=1) large upgrade: err=%v", err)
	}

	// Switch to uhd (800, epoch=2): reuses subject 778's large master with ZERO network calls!
	svc.ApplyCoverPreset(database.CoverSizePresetUHD, 2)
	dUHD, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 2 || dUHD.Width != 600 || dUHD.Height != 800 {
		t.Fatalf("uhd reuse of hd large master: ok=%v calls=%d dim=%dx%d err=%v", ok, fetchCalls.Load(), dUHD.Width, dUHD.Height, err)
	}

	// Verify subject 777 in uhd skips legacy bgm_777.jpg AND removes legacy bgm_777.jpg + .public after fetching large!
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET bgm_subject_id=777 WHERE series_id=?`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	d777UHD, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 3 || d777UHD.Height != 800 {
		t.Fatalf("uhd subject 777: ok=%v calls=%d dim=%dx%d err=%v", ok, fetchCalls.Load(), d777UHD.Width, d777UHD.Height, err)
	}
	if _, err := os.Stat(legacyFile); !os.IsNotExist(err) {
		t.Fatalf("legacy bgm_777.jpg still exists after uhd upgrade: err=%v", err)
	}
	if _, err := os.Stat(legacyFile + ".public"); !os.IsNotExist(err) {
		t.Fatalf("legacy bgm_777.jpg.public still exists after uhd upgrade: err=%v", err)
	}

	// 4. Downgrade uhd (800) -> hd (600, epoch=3) and compact (420, epoch=4): MUST reuse large master locally with ZERO network calls!
	svc.ApplyCoverPreset(database.CoverSizePresetHD, 3)
	dDowngradeHD, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 3 || dDowngradeHD.Width != 450 || dDowngradeHD.Height != 600 {
		t.Fatalf("downgrade hd: ok=%v calls=%d dim=%dx%d err=%v", ok, fetchCalls.Load(), dDowngradeHD.Width, dDowngradeHD.Height, err)
	}
	svc.ApplyCoverPreset(database.CoverSizePresetCompact, 4)
	dDowngradeCompact, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 3 || dDowngradeCompact.Width != 315 || dDowngradeCompact.Height != 420 {
		t.Fatalf("downgrade compact: ok=%v calls=%d dim=%dx%d err=%v", ok, fetchCalls.Load(), dDowngradeCompact.Width, dDowngradeCompact.Height, err)
	}
}

func TestClearMethodsProtectBookCoversAndPageFavorites(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Seed protected user assets in book-covers/ and page-favorites/.
	customRaw := makeSolidPNG(t, 200, 300, color.RGBA{R: 180, G: 30, B: 90, A: 255})
	customName, err := svc.SaveBookCustomCover(ctx, first.ID, customRaw)
	if err != nil {
		t.Fatalf("SaveBookCustomCover: %v", err)
	}
	customPath := filepath.Join(dataDir, "book-covers", customName)
	// Confirm book-covers/ holds 100% raw original PNG bytes (zero transcode).
	gotCustomDisk, err := os.ReadFile(customPath)
	if err != nil || !bytes.Equal(gotCustomDisk, customRaw) {
		t.Fatalf("book-covers/ did not store verbatim raw bytes: err=%v len=%d want=%d", err, len(gotCustomDisk), len(customRaw))
	}
	pageFavDir := filepath.Join(dataDir, "page-favorites")
	if err := os.MkdirAll(pageFavDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pageFavPath := filepath.Join(pageFavDir, "fav-asset.jpg")
	if err := os.WriteFile(pageFavPath, []byte("precious-favorite"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Generate series + book + bangumi covers so derived & master caches are populated.
	if err := svc.Generate(ctx, first, makeSolidPNG(t, 900, 1200, color.RGBA{R: 30, G: 120, B: 200, A: 255})); err != nil {
		t.Fatal(err)
	}
	if err := svc.GenerateBookThumbnail(ctx, first, makeSolidPNG(t, 900, 1200, color.RGBA{R: 30, G: 120, B: 200, A: 255})); err != nil {
		t.Fatal(err)
	}
	if svc.DerivedStats().Files < 2 {
		t.Fatalf("expected >= 2 derived files, got %+v", svc.DerivedStats())
	}

	rev0, _ := store.CatalogRevision(ctx)
	// 1. ClearDerived clears derived files, zeroes DerivedStats, bumps catalog, keeps epoch=0, AND keeps masters + protected assets!
	if err := svc.ClearDerived(ctx); err != nil {
		t.Fatalf("ClearDerived: %v", err)
	}
	if svc.DerivedStats().Files != 0 || svc.DerivedStats().Bytes != 0 {
		t.Fatalf("DerivedStats after ClearDerived = %+v, want zero", svc.DerivedStats())
	}
	if rev1, _ := store.CatalogRevision(ctx); rev1 != rev0+1 {
		t.Fatalf("ClearDerived catalog rev = %d, want %d", rev1, rev0+1)
	}
	if ep, _ := store.CoverPresetEpoch(ctx); ep != 0 {
		t.Fatalf("ClearDerived unexpectedly mutated cover_preset_epoch to %d", ep)
	}
	if st, _ := svc.Stats(ctx); st.Files != 1 {
		t.Fatalf("ClearDerived must not delete master series thumbnail, Stats=%+v", st)
	}
	for _, protected := range []string{customPath, pageFavPath} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("ClearDerived deleted protected asset %s: %v", protected, err)
		}
	}

	// 2. Clear and ClearBangumiCovers must also NEVER touch book-covers/ or page-favorites/.
	if err := svc.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if err := svc.ClearBangumiCovers(ctx); err != nil {
		t.Fatalf("ClearBangumiCovers: %v", err)
	}
	for _, protected := range []string{customPath, pageFavPath} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("Clear/ClearBangumiCovers deleted protected asset %s: %v", protected, err)
		}
	}
}

func TestLegacyFlatThumbnailsReturnExactBytesZeroReencode(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	fossilPNG := makeSolidPNG(t, 8, 8, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	ver := archive.BookVersion(first)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(filepath.Join(dataDir, "thumbnails", "series", "fossil_s.png"), fossilPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-thumbnails", "fossil_b.png"), fossilPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at)
VALUES(?,?,?,'fossil_s.png','image/png',8,8,?,1,?,?)`,
		first.SeriesID, first.ID, ver, len(fossilPNG), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at)
VALUES(?,?,'fossil_b.png','image/png',8,8,?,1,?,?)`,
		first.ID, ver, len(fossilPNG), now, now); err != nil {
		t.Fatal(err)
	}

	gotS, ok, err := svc.Get(ctx, first.SeriesID)
	if err != nil || !ok || !bytes.Equal(gotS.Bytes, fossilPNG) {
		t.Fatalf("legacy flat series thumbnail altered: ok=%v same=%v err=%v", ok, bytes.Equal(gotS.Bytes, fossilPNG), err)
	}
	gotB, ok, err := svc.GetBookCover(ctx, first.ID)
	if err != nil || !ok || !bytes.Equal(gotB.Bytes, fossilPNG) {
		t.Fatalf("legacy flat book thumbnail altered: ok=%v same=%v err=%v", ok, bytes.Equal(gotB.Bytes, fossilPNG), err)
	}
}

func makeCBZWithPage(t *testing.T, path string, page []byte) int64 {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(page); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return int64(buf.Len())
}

func waitBatchRunWithTimeout(t *testing.T, manager *BatchManager, runID string, timeout time.Duration) BatchRun {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		run, err := manager.Run(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		switch run.Status {
		case "success", "partial", "failed", "canceled":
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("thumbnail job %s did not finish within %v", runID, timeout)
	return BatchRun{}
}

func TestBatchManagerForceReextractOverwritesOldCachePreservingCustomAndMetadata(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	libRoot := filepath.Join(dataDir, "manga")
	if err := os.MkdirAll(filepath.Join(libRoot, "SeriesA"), 0o700); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(libRoot, "SeriesA", "Vol01.cbz")
	freshPage := makeSolidPNG(t, 1000, 1400, color.RGBA{R: 15, G: 210, B: 45, A: 255})
	cbzSize := makeCBZWithPage(t, cbzPath, freshPage)

	store, err := database.Open(filepath.Join(dataDir, "batch-force.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-force", Name: "LocalForce", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('ser-a','lib-force','cid-a','SeriesA','SeriesA',?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-a','ser-a','lib-force',?,'cid-a','Vol01.cbz',?,'','',?,?,1,?,?,'scan')`,
		filepath.ToSlash(filepath.Join("SeriesA", "Vol01.cbz")), cbzSize, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,bgm_subject_id,match_origin,cover_source,updated_at)
VALUES('ser-a','Kept Title',999,'manual','book',?)`, now); err != nil {
		t.Fatal(err)
	}

	book, err := store.BookByID(ctx, "book-a")
	if err != nil {
		t.Fatal(err)
	}
	caches, err := cache.New(store, filepath.Join(dataDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer caches.Close()
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), caches, logger)
	defer archSvc.Close()
	thumbSvc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer thumbSvc.Close()
	batchMgr := NewBatchManager(store, archSvc, thumbSvc, logger)
	defer batchMgr.Close()

	// Seed an old 200x300 RED legacy flat thumbnail AND a custom book cover.
	oldLegacyRed := makeSolidJPEG(t, 200, 300, 75, color.RGBA{R: 220, G: 20, B: 20, A: 255})
	ver := archive.BookVersion(book)
	legacyName := fileName("ser-a")
	if err := os.WriteFile(filepath.Join(dataDir, "thumbnails", "series", legacyName), oldLegacyRed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,generation_duration_ns,created_at,updated_at)
VALUES('ser-a','book-a',?,?,'image/jpeg',200,300,?,1,?,?)`, ver, legacyName, len(oldLegacyRed), now, now); err != nil {
		t.Fatal(err)
	}
	customRaw := makeSolidPNG(t, 100, 150, color.RGBA{R: 40, G: 40, B: 220, A: 255})
	customName, err := thumbSvc.SaveBookCustomCover(ctx, "book-a", customRaw)
	if err != nil {
		t.Fatal(err)
	}

	// Non-force batch skips because HasValid == true.
	runSkip, err := batchMgr.StartWithOptions(ctx, "lib-force", BatchOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	finSkip := waitBatchRunWithTimeout(t, batchMgr, runSkip.ID, 30*time.Second)
	if finSkip.GeneratedCount != 0 || finSkip.SkippedCount != 1 {
		t.Fatalf("non-force batch should skip existing valid cache: %+v", finSkip)
	}

	// Force batch MUST force mode="force_all", bypass HasValid, discard old red cache, and extract fresh green 1000x1400 master!
	revBefore, _ := store.CatalogRevision(ctx)
	runForce, err := batchMgr.StartWithOptions(ctx, "lib-force", BatchOptions{Force: true, MissingUnbound: true, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if runForce.Mode != "force_all" {
		t.Fatalf("force batch mode = %q, want force_all", runForce.Mode)
	}
	finForce := waitBatchRunWithTimeout(t, batchMgr, runForce.ID, 30*time.Second)
	if finForce.Status != "success" || finForce.GeneratedCount != 1 || finForce.SkippedCount != 0 {
		t.Fatalf("force batch result = %+v, want success generated=1", finForce)
	}
	if revAfter, _ := store.CatalogRevision(ctx); revAfter <= revBefore {
		t.Fatalf("force batch did not bump catalog revision: before=%d after=%d", revBefore, revAfter)
	}

	// Series cover now comes from newly extracted green 1000x1400 master -> 428x600 derived JPEG!
	got, ok, err := thumbSvc.Get(ctx, "ser-a")
	if err != nil || !ok || got.Height != 600 {
		t.Fatalf("re-extracted series cover = %dx%d ok=%v err=%v, want height=600", got.Width, got.Height, ok, err)
	}
	img, _, err := image.Decode(bytes.NewReader(got.Bytes))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(100, 100).RGBA()
	if g <= r || g <= b {
		t.Fatalf("expected re-extracted GREEN cover, got RGB=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// Custom book cover and Bangumi manual binding must be 100% preserved!
	if _, err := os.Stat(filepath.Join(dataDir, "book-covers", customName)); err != nil {
		t.Fatalf("force re-extract touched book-covers/: %v", err)
	}
	var bgmID int64
	var matchOrigin string
	if err := store.DB().QueryRowContext(ctx, `SELECT bgm_subject_id, match_origin FROM series_metadata WHERE series_id='ser-a'`).Scan(&bgmID, &matchOrigin); err != nil || bgmID != 999 || matchOrigin != "manual" {
		t.Fatalf("force re-extract mutated series_metadata: bgm=%d origin=%q err=%v", bgmID, matchOrigin, err)
	}
}

func TestBangumiPrivateLargeDoesNotBlockDowngradedPublicCommonCache(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// nsfw_lock=1 makes knownPublic=false so admin (ShowNSFW=true) downloads a private large master
	// without .public, while public readers (ShowNSFW=false) require publicOnly=true (.public verified).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,nsfw_lock,cover_source,updated_at)
VALUES(?,779,0,1,'bangumi',CURRENT_TIMESTAMP)`, first.SeriesID); err != nil {
		t.Fatal(err)
	}

	privateLarge := makeSolidJPEG(t, 900, 1200, 92, color.RGBA{R: 220, G: 30, B: 30, A: 255})
	publicCommon := makeSolidJPEG(t, 400, 570, 85, color.RGBA{R: 30, G: 190, B: 70, A: 255})

	var fetchCalls atomic.Int32
	fetcher := func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		fetchCalls.Add(1)
		if database.BangumiCoverTierFromContext(fctx) == database.BangumiCoverTierLarge {
			return privateLarge, nil
		}
		return publicCommon, nil
	}
	svc.SetBangumiCoverFetcher(fetcher)
	svc.SetPublicBangumiCoverFetcher(fetcher)

	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
	})
	pubCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader", AllowedLibraryIDs: []string{first.LibraryID}, AllowNSFW: false, ShowNSFW: false,
	})

	// 1. Admin in UHD (epoch=1) fetches private large master (no .public sidecar).
	svc.ApplyCoverPreset(database.CoverSizePresetUHD, 1)
	gotAdminUHD, ok, err := svc.Get(adminCtx, first.SeriesID)
	if err != nil || !ok || gotAdminUHD.Height != 800 || fetchCalls.Load() != 1 {
		t.Fatalf("admin uhd fetch: ok=%v dim=%dx%d calls=%d err=%v", ok, gotAdminUHD.Width, gotAdminUHD.Height, fetchCalls.Load(), err)
	}
	largeMaster := filepath.Join(svc.bgmOrigDir, "bgm_779.large.jpg")
	if _, err := os.Stat(largeMaster); err != nil {
		t.Fatalf("expected private large master on disk: %v", err)
	}
	if _, err := os.Stat(largeMaster + ".public"); !os.IsNotExist(err) {
		t.Fatalf("admin private large master must NOT have .public sidecar: err=%v", err)
	}

	// 2. Downgrade preset to Compact (420, epoch=2) — the common-tier preset under 1A.
	svc.ApplyCoverPreset(database.CoverSizePresetCompact, 2)

	// 3. Public reader first access: private large must NOT be returned; fetches public common (+ .public).
	gotPub1, ok, err := svc.Get(pubCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 2 {
		t.Fatalf("public reader first compact fetch: ok=%v calls=%d err=%v", ok, fetchCalls.Load(), err)
	}
	if gotPub1.Height != 420 || bytes.Equal(gotPub1.Bytes, privateLarge) {
		t.Fatalf("public reader got unexpected bytes (dim=%dx%d len=%d)", gotPub1.Width, gotPub1.Height, len(gotPub1.Bytes))
	}
	commonMaster := filepath.Join(svc.bgmOrigDir, "bgm_779.common.jpg")
	if _, err := os.Stat(commonMaster + ".public"); err != nil {
		t.Fatalf("expected public common .public sidecar: %v", err)
	}

	// 4. Subsequent public reader accesses MUST hit cached public common with ZERO network calls
	//    and NEVER return private large bytes!
	for i := range 3 {
		gotPubN, ok, err := svc.Get(pubCtx, first.SeriesID)
		if err != nil || !ok || fetchCalls.Load() != 2 {
			t.Fatalf("public reader repeat #%d: ok=%v calls=%d (want 2) err=%v", i+1, ok, fetchCalls.Load(), err)
		}
		if !bytes.Equal(gotPubN.Bytes, gotPub1.Bytes) {
			t.Fatalf("public reader repeat #%d did not receive cached public common cover", i+1)
		}
	}

	// 5. Admin in Compact still reuses large master locally with ZERO network calls!
	gotAdminCompact, ok, err := svc.Get(adminCtx, first.SeriesID)
	if err != nil || !ok || fetchCalls.Load() != 2 || gotAdminCompact.Width != 315 || gotAdminCompact.Height != 420 {
		t.Fatalf("admin compact reuse of large master: ok=%v dim=%dx%d calls=%d err=%v", ok, gotAdminCompact.Width, gotAdminCompact.Height, fetchCalls.Load(), err)
	}
}

func TestFreshInstallInitializesEpochOneAndFetchesBangumiLarge(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	store, err := database.Open(filepath.Join(dataDir, "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Fresh blank DB + empty dataDir -> NewWithDataDir initializes hd at epoch 1 (legacy=false).
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if spec := svc.ActiveCoverPreset(); spec.Name != database.CoverSizePresetHD || spec.MaxEdge != 600 {
		t.Fatalf("fresh ActiveCoverPreset = %+v, want hd/600", spec)
	}
	if ep := svc.ActiveCoverPresetEpoch(); ep != 1 {
		t.Fatalf("fresh ActiveCoverPresetEpoch = %d, want 1", ep)
	}
	if leg, err := store.CoverSizePresetLegacy(ctx); err != nil || leg {
		t.Fatalf("fresh CoverSizePresetLegacy = (%v, %v), want (false, nil)", leg, err)
	}

	// Cold Bangumi fetch on fresh install (hd, epoch=1) MUST request large master!
	var gotTier atomic.Value
	large1200 := makeSolidJPEG(t, 900, 1200, 92, color.RGBA{R: 30, G: 110, B: 220, A: 255})
	fetcher := func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		gotTier.Store(database.BangumiCoverTierFromContext(fctx))
		return large1200, nil
	}
	svc.SetBangumiCoverFetcher(fetcher)
	svc.SetPublicBangumiCoverFetcher(fetcher)

	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
	})
	d, err := svc.GetOrFetchBangumiCover(adminCtx, 888, "")
	if err != nil || d.Width != 450 || d.Height != 600 {
		t.Fatalf("fresh hd Bangumi cover = %dx%d err=%v, want 450x600", d.Width, d.Height, err)
	}
	if gotTier.Load() != database.BangumiCoverTierLarge {
		t.Fatalf("fresh hd Bangumi tier = %v, want %q", gotTier.Load(), database.BangumiCoverTierLarge)
	}

	// Verify legacy flat cover file on disk prevents fresh epoch=1 initialization even when books==0.
	legacyDir := t.TempDir()
	legacyStore, err := database.Open(filepath.Join(legacyDir, "legacy-flat.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacyStore.Close()
	if err := os.MkdirAll(filepath.Join(legacyDir, "thumbnails", "series"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "thumbnails", "series", "legacy.jpg"), large1200, 0o600); err != nil {
		t.Fatal(err)
	}
	legacySvc, err := NewWithDataDir(legacyStore, filepath.Join(legacyDir, "thumbnails", "series"), legacyDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer legacySvc.Close()
	if ep := legacySvc.ActiveCoverPresetEpoch(); ep != 0 {
		t.Fatalf("legacy flat disk epoch = %d, want 0", ep)
	}
	if leg, _ := legacyStore.CoverSizePresetLegacy(ctx); !leg {
		t.Fatal("legacy flat disk DB must remain legacy=true")
	}
}

func TestForceGeneratePreservesExistingMasterOnFailureAndRefreshesDerivedOnSuccess(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	origRed := makeSolidJPEG(t, 1200, 1600, 92, color.RGBA{R: 210, G: 20, B: 20, A: 255})
	if err := svc.Generate(ctx, first, origRed); err != nil {
		t.Fatal(err)
	}
	if err := svc.GenerateBookThumbnail(ctx, first, origRed); err != nil {
		t.Fatal(err)
	}

	// Canceled context during force re-extract must NOT destroy existing series or book masters.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := svc.GenerateWithOptions(canceledCtx, first, origRed, true); err == nil {
		t.Fatal("expected error with canceled context on series force generate")
	}
	if err := svc.GenerateBookThumbnailWithOptions(canceledCtx, first, origRed, true); err == nil {
		t.Fatal("expected error with canceled context on book force generate")
	}
	if gotS, ok, err := svc.Get(ctx, first.SeriesID); err != nil || !ok || len(gotS.Bytes) == 0 {
		t.Fatalf("existing series cover lost after failed force generate: ok=%v err=%v", ok, err)
	}
	if gotB, ok, err := svc.GetBookCover(ctx, first.ID); err != nil || !ok || len(gotB.Bytes) == 0 {
		t.Fatalf("existing book cover lost after failed force generate: ok=%v err=%v", ok, err)
	}

	// Successful force re-extract with SAME extension (.jpg) & SAME book version MUST refresh derived cache!
	freshGreen := makeSolidJPEG(t, 1200, 1600, 92, color.RGBA{R: 20, G: 210, B: 40, A: 255})
	if err := svc.GenerateWithOptions(ctx, first, freshGreen, true); err != nil {
		t.Fatalf("series force generate: %v", err)
	}
	if err := svc.GenerateBookThumbnailWithOptions(ctx, first, freshGreen, true); err != nil {
		t.Fatalf("book force generate: %v", err)
	}
	for label, loader := range map[string]func() (Data, bool, error){
		"series": func() (Data, bool, error) { return svc.Get(ctx, first.SeriesID) },
		"book":   func() (Data, bool, error) { return svc.GetBookCover(ctx, first.ID) },
	} {
		got, ok, err := loader()
		if err != nil || !ok {
			t.Fatalf("%s cover after force re-extract: ok=%v err=%v", label, ok, err)
		}
		img, _, err := image.Decode(bytes.NewReader(got.Bytes))
		if err != nil {
			t.Fatalf("decode %s cover: %v", label, err)
		}
		r, g, b, _ := img.At(100, 100).RGBA()
		if g <= r || g <= b {
			t.Fatalf("%s cover still stale after same-ext force re-extract: RGB=(%d,%d,%d)", label, r>>8, g>>8, b>>8)
		}
	}
}

func TestDerivedPersistSkipsStaleGenerationAndCleansResurrectedFile(t *testing.T) {
	ctx := t.Context()
	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Advance active generation from e0 -> e1.
	svc.ApplyCoverPreset(database.CoverSizePresetUHD, 1)
	if err := svc.WaitInflight(ctx); err != nil {
		t.Fatal(err)
	}

	// Attempt to persist into stale generation e0: must not write or resurrect e0 dir, and stats stay 0.
	staleDst := svc.derivedFilePath("e0", "series", "stale-key")
	svc.persistDerivedIfActive("e0", staleDst, makeSolidJPEG(t, 120, 160, 80, color.RGBA{R: 10, G: 20, B: 30, A: 255}))
	if _, err := os.Stat(staleDst); !os.IsNotExist(err) {
		t.Fatalf("stale generation file unexpectedly persisted: %v", err)
	}
	if st := svc.DerivedStats(); st.Files != 0 || st.Bytes != 0 {
		t.Fatalf("DerivedStats polluted by stale generation write: %+v", st)
	}
}

func TestDirHasFlatCoversStreamingBatches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Seed >100 non-image / hidden entries to exercise multiple ReadDir(64) chunks.
	for i := range 90 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("note_%03d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "originals"), 0o700); err != nil {
		t.Fatal(err)
	}
	if dirHasFlatCoverImages(dir) {
		t.Fatal("dirHasFlatCoverImages returned true with no flat cover images")
	}
	if dirHasLegacyFlatBangumiCovers(dir) {
		t.Fatal("dirHasLegacyFlatBangumiCovers returned true with no bgm_<id>.jpg")
	}

	// Add a flat series cover image -> dirHasFlatCoverImages returns true, bangumi check remains false.
	if err := os.WriteFile(filepath.Join(dir, "series_001.jpg"), []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !dirHasFlatCoverImages(dir) {
		t.Fatal("dirHasFlatCoverImages returned false after adding flat jpg")
	}
	if dirHasLegacyFlatBangumiCovers(dir) {
		t.Fatal("dirHasLegacyFlatBangumiCovers matched non-bangumi jpg")
	}

	// Add a legacy bgm_123.jpg -> dirHasLegacyFlatBangumiCovers returns true.
	if err := os.WriteFile(filepath.Join(dir, "bgm_123.jpg"), []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !dirHasLegacyFlatBangumiCovers(dir) {
		t.Fatal("dirHasLegacyFlatBangumiCovers returned false after adding bgm_123.jpg")
	}
}

func TestHasCachedBangumiCoverAlignsWithPresetAndEpoch(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	const subjectID int64 = 55123
	commonImg := makeSolidJPEG(t, 420, 560, 82, color.RGBA{R: 40, G: 80, B: 180, A: 255})
	largeImg := makeSolidJPEG(t, 900, 1200, 90, color.RGBA{R: 20, G: 180, B: 80, A: 255})

	// Bind book to subjectID via book_metadata.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id, bgm_subject_id, bgm_cover_url, bgm_is_nsfw, match_origin, updated_at)
VALUES(?, ?, 'https://bgm.example/c.jpg', 0, 'manual', '2026-06-01T00:00:00Z')`, first.ID, subjectID); err != nil {
		t.Fatal(err)
	}
	meta := database.BookMetadata{BookID: first.ID, BgmSubjectID: subjectID, BgmCoverURL: "https://bgm.example/c.jpg"}

	// Seed legacy flat bgm_<id>.jpg + .public AND common master + .public (NO large master yet).
	legacyPath := filepath.Join(svc.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
	commonPath := svc.bgmMasterFilePath(subjectID, database.BangumiCoverTierCommon, ".jpg")
	if err := os.WriteFile(legacyPath, commonImg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath+".public", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(commonPath, commonImg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(commonPath+".public", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy hd (epoch=0) and compact (epoch=1) accept common/legacy cache.
	svc.ApplyCoverPreset(database.CoverSizePresetHD, 0)
	if !svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("hd epoch=0 must treat common/legacy cache as cached")
	}
	svc.ApplyCoverPreset(database.CoverSizePresetCompact, 1)
	if !svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("compact epoch=1 must treat common master as cached")
	}

	// 2. hd (epoch=1) and uhd (epoch=2) require large master -> common/legacy MUST NOT count as cached.
	svc.ApplyCoverPreset(database.CoverSizePresetUHD, 2)
	if svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("uhd epoch=2 must not treat common/legacy as cached")
	}
	svc.ApplyCoverPreset(database.CoverSizePresetHD, 1)
	if svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("hd epoch=1 must not treat common/legacy as cached")
	}

	// ResolveEffectiveBookCover (cacheOnly) must NOT report "bangumi" when only common/legacy exists at hd epoch=1.
	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	effBefore, err := svc.ResolveEffectiveBookCover(adminCtx, first.ID, nil)
	if err != nil {
		t.Fatalf("ResolveEffectiveBookCover(before large): %v", err)
	}
	if effBefore.Source == "bangumi" {
		t.Fatalf("ResolveEffectiveBookCover reported bangumi before large master existed: %+v", effBefore)
	}

	// CacheBookBangumiCover must fetch large master and report generated=true.
	var fetchCalls atomic.Int32
	fetcher := func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		fetchCalls.Add(1)
		if got := database.BangumiCoverTierFromContext(fctx); got != database.BangumiCoverTierLarge {
			t.Errorf("expected large tier fetch, got %q", got)
		}
		return largeImg, nil
	}
	svc.SetBangumiCoverFetcher(fetcher)
	svc.SetPublicBangumiCoverFetcher(fetcher)

	data1, generated1, err := svc.CacheBookBangumiCover(adminCtx, first.ID, meta, nil, false)
	if err != nil || len(data1.Bytes) == 0 || !generated1 {
		t.Fatalf("CacheBookBangumiCover(first hd epoch=1) = (len=%d, generated=%v, err=%v), want generated=true", len(data1.Bytes), generated1, err)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("fetchCalls = %d, want 1", fetchCalls.Load())
	}

	// Now large master is cached: hasCachedBangumiCover=true, ResolveEffectiveBookCover="bangumi",
	// and second CacheBookBangumiCover reports generated=false with zero network calls.
	if !svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("hd epoch=1 must report cached after large master is installed")
	}
	effAfter, err := svc.ResolveEffectiveBookCover(adminCtx, first.ID, nil)
	if err != nil || effAfter.Source != "bangumi" {
		t.Fatalf("ResolveEffectiveBookCover(after large) = (%+v, %v), want source=bangumi", effAfter, err)
	}
	data2, generated2, err := svc.CacheBookBangumiCover(adminCtx, first.ID, meta, nil, false)
	if err != nil || len(data2.Bytes) == 0 || generated2 {
		t.Fatalf("CacheBookBangumiCover(second hd epoch=1) = (len=%d, generated=%v, err=%v), want generated=false", len(data2.Bytes), generated2, err)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("second CacheBookBangumiCover made extra fetch: %d", fetchCalls.Load())
	}
}

func TestBangumiColdCoverSingleDecodeAndNoLegacyFallback(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Install deterministic decode counter (restored via t.Cleanup).
	var decodeCount atomic.Int32
	origDecode := decodeCoverImageFunc
	decodeCoverImageFunc = func(raw []byte) (image.Image, string, error) {
		decodeCount.Add(1)
		return origDecode(raw)
	}
	t.Cleanup(func() { decodeCoverImageFunc = origDecode })

	const subjectID int64 = 66201
	// 800x1130 JPEG (> hd 600px maxEdge) forces derivation and cannot passthrough.
	largeImg := makeSolidJPEG(t, 800, 1130, 88, color.RGBA{R: 35, G: 110, B: 210, A: 255})
	legacy400 := makeSolidJPEG(t, 400, 560, 82, color.RGBA{R: 180, G: 50, B: 50, A: 255})

	// Seed a legacy flat bgm_<id>.jpg + .public on disk while preset is hd (epoch=1).
	legacyPath := filepath.Join(svc.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
	if err := os.WriteFile(legacyPath, legacy400, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath+".public", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	svc.ApplyCoverPreset(database.CoverSizePresetHD, 1)

	// 2.1B + 2.3B: Bind series to Bangumi subject; zero background fetches occur and
	// resolveBangumiDiskCacheLocked must NOT serve the stale 400px legacy cover under hd epoch=1.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, bgm_subject_id, is_nsfw, cover_source, updated_at)
VALUES(?, ?, 0, 'bangumi', CURRENT_TIMESTAMP)`, first.SeriesID, subjectID); err != nil {
		t.Fatal(err)
	}
	var fetchCalls atomic.Int32
	gate := make(chan struct{})
	fetcher := func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		fetchCalls.Add(1)
		select {
		case <-gate:
			return largeImg, nil
		case <-fctx.Done():
			return nil, fctx.Err()
		}
	}
	svc.SetBangumiCoverFetcher(fetcher)
	svc.SetPublicBangumiCoverFetcher(fetcher)

	if svc.hasCachedBangumiCover(subjectID, true) {
		t.Fatal("2.1B violated: hd epoch=1 must not treat legacy 400px flat file as cached")
	}
	if fetchCalls.Load() != 0 {
		t.Fatalf("2.3B violated: unexpected background network fetch before cover request: %d", fetchCalls.Load())
	}

	// Simulate real shelf ?defer=1 flow: first request returns ErrCoverWarming while background
	// download is in flight; once download finishes, background singleflight installs master AND
	// derives e1 thumbnail using the single already-decoded image.Image; subsequent retry hits
	// derived cache with 0 extra image.Decode calls!
	deferCtx := WithThumbnailBudgetStart(WithThumbnailDefer(ctx, true), time.Now().Add(-2*time.Second))
	_, okWarm, errWarm := svc.GetForThumbnail(deferCtx, first.SeriesID)
	if okWarm || !errors.Is(errWarm, ErrCoverWarming) {
		t.Fatalf("first defer request = (ok=%v, err=%v), want ErrCoverWarming", okWarm, errWarm)
	}
	close(gate)

	// Wait for the background singleflight to complete and retry.
	var data Data
	var ok bool
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, ok, err = svc.GetForThumbnail(ctx, first.SeriesID)
		if err == nil && ok && len(data.Bytes) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cover did not warm in time: ok=%v err=%v", ok, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if data.Width > 600 || data.Height > 600 {
		t.Fatalf("derived hd cover exceeded 600px maxEdge: %dx%d", data.Width, data.Height)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("fetchCalls = %d, want 1", fetchCalls.Load())
	}
	if gotDecodes := decodeCount.Load(); gotDecodes != 1 {
		t.Fatalf("image.Decode count across cold download + defer retry = %d, want exactly 1 (single-decode)", gotDecodes)
	}

	// Third hot request also incurs 0 extra image.Decode calls.
	data2, ok2, err2 := svc.GetForThumbnail(ctx, first.SeriesID)
	if err2 != nil || !ok2 || len(data2.Bytes) == 0 {
		t.Fatalf("hot request failed: ok=%v err=%v", ok2, err2)
	}
	if gotDecodes := decodeCount.Load(); gotDecodes != 1 {
		t.Fatalf("image.Decode count after hot cache hit = %d, want still 1", gotDecodes)
	}

	// Sibling path: persistAndDeriveVirtualCover must also decode only once.
	decodeCount.Store(0)
	vData, vErr := svc.persistAndDeriveVirtualCover(ctx, "remote_series_1", "remote_series_1.jpg", "", 0, largeImg)
	if vErr != nil || len(vData.Bytes) == 0 || vData.Width > 600 || vData.Height > 600 {
		t.Fatalf("persistAndDeriveVirtualCover = (%dx%d, len=%d, err=%v)", vData.Width, vData.Height, len(vData.Bytes), vErr)
	}
	if gotDecodes := decodeCount.Load(); gotDecodes != 1 {
		t.Fatalf("persistAndDeriveVirtualCover image.Decode count = %d, want exactly 1", gotDecodes)
	}
}
