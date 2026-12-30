package thumbnail

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

type nsfwStubVirtualCoverFetcher struct {
	hits atomic.Int32
	data []byte
}

func (f *nsfwStubVirtualCoverFetcher) FetchVirtualCover(_ context.Context, _ database.Library, _, _, _ string) (VirtualCoverResult, error) {
	f.hits.Add(1)
	return VirtualCoverResult{
		Data:        f.data,
		ContentType: "image/png",
		ETag:        `"stub-vcover"`,
	}, nil
}

func makeStubCoverPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 180, G: 40, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestVirtualSeriesCoverBlocksNSFWWhenShowNSFWFalse(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "vcover-nsfw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "UpMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://up.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_phys_sf", Name: "PhysSF", ProviderType: database.ProviderLocal, RootCID: "local:" + filepath.Join(dir, "sf"), RootPath: filepath.Join(dir, "sf"), Enabled: true},
		{ID: "lib_rm_nsfw", Name: "RMNSFW", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + maAcct.ID + ":t1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_phys','SPHYS00000001','lib_phys_sf','Shared','Shared','PhysSF/Shared',0,1,'` + now + `','` + now + `','s1'),
		       ('s_rm_nsfw','SRMNSFW000001','lib_rm_nsfw','rma:series:nsfw1','Shared','RMNSFW/Shared',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_phys','BPHYS00000001','s_phys','lib_phys_sf','Shared/01.cbz','Shared','01.cbz',100,'','',1,'` + now + `','` + now + `','s1'),
		       ('b_rm','BRMNSFW000001','s_rm_nsfw','lib_rm_nsfw','rma:book:nsfw1','rma:series:nsfw1','01.cbz',100,'','',1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES('s_rm_nsfw','NSFW Remote',1,'` + now + `')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	// Virtual remote libraries cannot be enrolled into union libraries.
	if _, _, err := store.CreateUnionLibrary(ctx, "MixCoverUnion", true, []string{"lib_phys_sf", "lib_rm_nsfw"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary with virtual remote_ma err = %v, want ErrUnionVirtualMember", err)
	}
	rmSeries, err := store.SeriesByIDAny(ctx, "s_rm_nsfw", true)
	if err != nil {
		t.Fatal(err)
	}

	fetcher := &nsfwStubVirtualCoverFetcher{data: makeStubCoverPNG(t)}
	svc, err := NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	svc.WithVirtualCoverFetcher(fetcher)

	// 1. User with ShowNSFW=false MUST NOT receive the NSFW virtual series cover!
	safeCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "u-safe", AllLibraries: true, AllowNSFW: false, ShowNSFW: false,
	})
	if data, ok, err := svc.getVirtualSeriesCover(safeCtx, rmSeries); err != nil || ok || len(data.Bytes) > 0 {
		t.Fatalf("getVirtualSeriesCover(ShowNSFW=false) = (ok=%v len=%d err=%v), want blocked", ok, len(data.Bytes), err)
	}
	if fetcher.hits.Load() != 0 {
		t.Fatalf("NSFW virtual cover must not even be fetched when ShowNSFW=false, hits=%d", fetcher.hits.Load())
	}

	// 2. Admin with AllowNSFW=true && ShowNSFW=true receives the cover cleanly.
	nsfwCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	data, ok, err := svc.getVirtualSeriesCover(nsfwCtx, rmSeries)
	if err != nil || !ok || len(data.Bytes) == 0 {
		t.Fatalf("getVirtualSeriesCover(ShowNSFW=true) = (ok=%v len=%d err=%v), want cover bytes", ok, len(data.Bytes), err)
	}
	if fetcher.hits.Load() != 1 {
		t.Fatalf("expected 1 virtual cover fetch when ShowNSFW=true, got %d", fetcher.hits.Load())
	}
}

type switchableVirtualCoverFetcher struct {
	mu   sync.Mutex
	data []byte
	err  error
	hits atomic.Int32
}

func (f *switchableVirtualCoverFetcher) FetchVirtualCover(_ context.Context, _ database.Library, _, _, _ string) (VirtualCoverResult, error) {
	f.hits.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return VirtualCoverResult{}, f.err
	}
	return VirtualCoverResult{
		Data:        append([]byte(nil), f.data...),
		ContentType: "image/png",
	}, nil
}

func makeColoredStubPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestInvalidateVirtualCoverRemovesDiskFileAndClearsCooldown(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "vcover-inval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc, err := NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	v1 := makeColoredStubPNG(t, color.RGBA{R: 200, G: 20, B: 20, A: 255})
	v2 := makeColoredStubPNG(t, color.RGBA{R: 20, G: 20, B: 210, A: 255})
	fetcher := &switchableVirtualCoverFetcher{data: v1}
	svc.WithVirtualCoverFetcher(fetcher)

	lib := database.Library{ID: "lib_vc_inval", ProviderType: database.ProviderRemoteMA, Enabled: true}
	remoteID := "rma:series:ser-1"
	base := virtualCoverBaseName(lib.ID, "series", remoteID)
	diskName := virtualCoverFileName(lib.ID, "series", remoteID)
	diskPath := svc.remoteOrigPath(base, ".png")

	// 1. Cold fetch caches v1 on disk.
	d1, ok, err := svc.getVirtualCover(ctx, lib, "series", remoteID, false)
	if err != nil || !ok || len(d1.Bytes) == 0 {
		t.Fatalf("initial getVirtualCover = (ok=%v len=%d err=%v)", ok, len(d1.Bytes), err)
	}
	if _, statErr := os.Stat(diskPath); statErr != nil {
		t.Fatalf("expected cached file at %s: %v", diskPath, statErr)
	}

	// 2. Subsequent call serves from disk cache (no upstream refetch).
	if _, ok2, err2 := svc.getVirtualCover(ctx, lib, "series", remoteID, false); err2 != nil || !ok2 {
		t.Fatalf("cached getVirtualCover = (ok=%v err=%v)", ok2, err2)
	}
	if fetcher.hits.Load() != 1 {
		t.Fatalf("expected 1 upstream fetch before invalidation, got %d", fetcher.hits.Load())
	}

	// 3. Seed failure cooldown too, then invalidate -> both disk file and cooldown must clear!
	svc.recordVirtualCoverFailure(diskName)
	if !svc.isVirtualCoverCoolingDown(diskName) {
		t.Fatal("expected cooldown to be active before InvalidateVirtualCover")
	}
	fetcher.mu.Lock()
	fetcher.data = v2
	fetcher.mu.Unlock()

	svc.InvalidateVirtualCover(lib.ID, "series", remoteID)
	if _, statErr := os.Stat(diskPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected invalidated file to be deleted, stat err=%v", statErr)
	}
	if svc.isVirtualCoverCoolingDown(diskName) {
		t.Fatal("expected InvalidateVirtualCover to clear failure cooldown")
	}

	// 4. Next fetch retrieves fresh v2 bytes.
	d2, ok3, err3 := svc.getVirtualCover(ctx, lib, "series", remoteID, false)
	if err3 != nil || !ok3 || len(d2.Bytes) == 0 {
		t.Fatalf("post-invalidation getVirtualCover = (ok=%v len=%d err=%v)", ok3, len(d2.Bytes), err3)
	}
	if fetcher.hits.Load() != 2 {
		t.Fatalf("expected 2nd upstream fetch after invalidation, got %d", fetcher.hits.Load())
	}
	if bytes.Equal(d1.Bytes, d2.Bytes) {
		t.Fatal("expected refreshed cover bytes to differ from invalidated v1 bytes")
	}
}

type priorityCaptureVirtualCoverFetcher struct {
	data    []byte
	called  chan bool
	lowPrio atomic.Bool
}

func (f *priorityCaptureVirtualCoverFetcher) FetchVirtualCover(ctx context.Context, _ database.Library, _, _, _ string) (VirtualCoverResult, error) {
	isLow := netlimit.IsLowPriority(ctx)
	f.lowPrio.Store(isLow)
	select {
	case f.called <- isLow:
	default:
	}
	return VirtualCoverResult{
		Data:        f.data,
		ContentType: "image/png",
	}, nil
}

func TestScheduleVirtualCoverWarmMarksLowPriority(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "vcover-prio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc, err := NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	fetcher := &priorityCaptureVirtualCoverFetcher{
		data:   makeStubCoverPNG(t),
		called: make(chan bool, 1),
	}
	svc.WithVirtualCoverFetcher(fetcher)

	lib := database.Library{ID: "lib_vc_prio", ProviderType: database.ProviderRemoteMA, Enabled: true}
	// WithThumbnailDefer(ctx, true) schedules background warming via scheduleVirtualCoverWarm and returns ErrCoverWarming.
	if _, ok, err := svc.getVirtualCover(WithThumbnailDefer(ctx, true), lib, "series", "rma:series:prio-1", false); !errors.Is(err, ErrCoverWarming) || ok {
		t.Fatalf("expected ErrCoverWarming for deferred virtual cover miss, got ok=%v err=%v", ok, err)
	}
	select {
	case isLow := <-fetcher.called:
		if !isLow {
			t.Fatal("scheduleVirtualCoverWarm did not mark warmCtx with netlimit.WithLowPriority")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background virtual cover warm fetch")
	}
}
