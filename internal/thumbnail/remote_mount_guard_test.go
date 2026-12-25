package thumbnail

import (
	"archive/zip"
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

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountSkipsBatchCoverExtraction(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "thumb-remote-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_rma','SRMA000000001','lib_rma','c1','RmaSeries','RMA/RmaSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw','SSUW000000001','lib_suw','c1','SuwSeries','SUW/SuwSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_loc','SLOC000000001','lib_loc','c1','LocSeries','Local/LocSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_rma','BRMA000000001','s_rma','lib_rma','rma:1','c1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw','BSUW000000001','s_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_loc','BLOC000000001','s_loc','lib_loc','LocSeries/Vol01.cbz','c1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	mgr := newBatchManager(store, func(ctx context.Context, seriesID string) (bool, error) {
		calls.Add(1)
		return true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer mgr.Close()

	// Standalone remote_ma and suwayomi libraries select zero series across all batch modes.
	for _, libID := range []string{"lib_rma", "lib_suw"} {
		if cnt, err := mgr.selectedCount(ctx, libID, true, 0); err != nil || cnt != 0 {
			t.Fatalf("selectedCount(%s) = %d err=%v, want 0", libID, cnt, err)
		}
		if list, err := mgr.selectSeries(ctx, libID, true, 0); err != nil || len(list) != 0 {
			t.Fatalf("selectSeries(%s) = %v err=%v, want empty", libID, list, err)
		}
		if list, err := mgr.selectMissingUnbound(ctx, libID, true, 0); err != nil || len(list) != 0 {
			t.Fatalf("selectMissingUnbound(%s) = %v err=%v, want empty", libID, list, err)
		}
		if list, err := mgr.selectMissingUnboundFiltered(ctx, libID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: true, RemoteAll: true}); err != nil || len(list) != 0 {
			t.Fatalf("selectMissingUnboundFiltered(%s) = %v err=%v, want empty", libID, list, err)
		}
	}

	// Mixed union (remote_ma + local): selectMissingUnboundFiltered must skip the remote_ma-only series and keep only the local series.
	unionLib, _, err := store.CreateUnionLibrary(ctx, "MixUnion", true, []string{"lib_rma", "lib_loc"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := mgr.selectMissingUnboundFiltered(ctx, unionLib.ID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: true, RemoteAll: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "LocSeries" {
		t.Fatalf("union selectMissingUnboundFiltered = %+v, want only LocSeries", list)
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected ensure calls = %d", calls.Load())
	}
}

type trapVirtualMediaProvider struct {
	listCalls atomic.Int32
	readCalls atomic.Int32
}

func (p *trapVirtualMediaProvider) ListVirtualPages(context.Context, database.Library, database.Book) ([]archive.VirtualPageMeta, error) {
	p.listCalls.Add(1)
	return nil, errors.New("unexpected ListVirtualPages during physical cover batch")
}

func (p *trapVirtualMediaProvider) ReadVirtualPage(context.Context, database.Library, database.Book, int) (archive.VirtualPageContent, error) {
	p.readCalls.Add(1)
	return archive.VirtualPageContent{}, errors.New("unexpected ReadVirtualPage during physical cover batch")
}

type stubVirtualCoverFetcher struct {
	mu      sync.Mutex
	covers  map[string]VirtualCoverResult
	errs    map[string]error
	gate    chan struct{}
	entered chan struct{}
	calls   atomic.Int32
	history []string
}

func (f *stubVirtualCoverFetcher) FetchVirtualCover(ctx context.Context, lib database.Library, seriesOrBook, remoteID, _ string) (VirtualCoverResult, error) {
	f.calls.Add(1)
	key := lib.EffectiveProvider() + "|" + seriesOrBook + "|" + remoteID
	f.mu.Lock()
	f.history = append(f.history, key)
	gate := f.gate
	entered := f.entered
	f.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return VirtualCoverResult{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[key]; err != nil {
		return VirtualCoverResult{}, err
	}
	if res, ok := f.covers[key]; ok {
		return res, nil
	}
	return VirtualCoverResult{}, errors.New("cover not found: " + key)
}

func makeCoverPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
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

func writeSinglePageCBZ(t *testing.T, dst string, page []byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(page); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return int64(buf.Len())
}

func waitBatchRunDone(t *testing.T, ctx context.Context, mgr *BatchManager, runID string) BatchRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := mgr.Run(ctx, runID)
		if err != nil {
			t.Fatalf("mgr.Run(%s): %v", runID, err)
		}
		if run.Status == "success" || run.Status == "partial" || run.Status == "failed" || run.Status == "canceled" {
			return run
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("batch run %s did not finish in time", runID)
	return BatchRun{}
}

func TestMixedUnionBatchLimitExcludesVirtualSeriesAndNeverCallsVirtualMedia(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "batch-mixed-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	localRoot := t.TempDir()
	cbzSize := writeSinglePageCBZ(t, filepath.Join(localRoot, "LocalPhysical", "Vol01.cbz"), makeCoverPNG(t, 40, 180, 90))

	for _, lib := range []database.Library{
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true},
		{ID: "lib_suw", Name: "Suw", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Give the Suwayomi virtual series a NEWER sort_modified_at so any unfiltered LIMIT 1 query
	// would wrongly pick it ahead of LocalPhysical and starve the physical quota!
	older := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)
	newer := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,sort_modified_at,seen_scan_id) VALUES
 ('s_loc','SLOC000000001','lib_loc','c1','LocalPhysical','Local/LocalPhysical',0,1,?,?,?,'s1'),
 ('s_suw','SSUW000000001','lib_suw','suwayomi:manga:99','SuwayomiNewer','Suw/SuwayomiNewer',0,1,?,?,?,'s1')`,
		older, older, older, newer, newer, newer); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
 ('b_loc','BLOC000000001','s_loc','lib_loc','LocalPhysical/Vol01.cbz','c1','Vol01.cbz',?,'','',1,?,?,'s1'),
 ('b_suw','BSUW000000001','s_suw','lib_suw','suwayomi:ch:99','suwayomi:manga:99','Ch01.cbz',0,'','',1,?,?,'s1')`,
		cbzSize, older, older, newer, newer); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "LocPlusSuw", true, []string{"lib_loc", "lib_suw"})
	if err != nil {
		t.Fatal(err)
	}
	// Ensure SuwayomiNewer stays strictly newer in sort_modified_at on the materialized union series too.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series SET sort_modified_at='9999-12-31T00:00:00Z' WHERE library_id=? AND name='SuwayomiNewer'`, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	trap := &trapVirtualMediaProvider{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	archSvc := archive.NewService(store, nil, cacheMgr, logger).WithVirtualMediaProvider(trap)
	defer archSvc.Close()

	thumbSvc, err := New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer thumbSvc.Close()

	mgr := NewBatchManager(store, archSvc, thumbSvc, logger)
	defer mgr.Close()

	// selectedCount, selectSeries(limit=1), and selectMissingUnbound(limit=1) must exclude SuwayomiNewer!
	if cnt, err := mgr.selectedCount(ctx, unionLib.ID, true, 0); err != nil || cnt != 1 {
		t.Fatalf("selectedCount(union) = %d err=%v, want 1", cnt, err)
	}
	if list, err := mgr.selectSeries(ctx, unionLib.ID, false, 1); err != nil || len(list) != 1 || list[0].Name != "LocalPhysical" {
		t.Fatalf("selectSeries(union, limit=1) = %+v err=%v, want [LocalPhysical]", list, err)
	}
	if list, err := mgr.selectMissingUnbound(ctx, unionLib.ID, false, 1); err != nil || len(list) != 1 || list[0].Name != "LocalPhysical" {
		t.Fatalf("selectMissingUnbound(union, limit=1) = %+v err=%v, want [LocalPhysical]", list, err)
	}

	// StartMissingUnbound(limit=1) extracts LocalPhysical cleanly with zero VirtualMediaProvider calls.
	run1, err := mgr.StartMissingUnbound(ctx, unionLib.ID, false, 1)
	if err != nil {
		t.Fatalf("StartMissingUnbound: %v", err)
	}
	done1 := waitBatchRunDone(t, ctx, mgr, run1.ID)
	if done1.Status != "success" || done1.TotalSeries != 1 || done1.GeneratedCount != 1 {
		t.Fatalf("StartMissingUnbound result = %+v, want status=success total=1 generated=1", done1)
	}

	// Clear thumbnails and verify Start(limit=1) also targets ONLY LocalPhysical.
	if err := thumbSvc.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	run2, err := mgr.Start(ctx, unionLib.ID, false, 1)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	done2 := waitBatchRunDone(t, ctx, mgr, run2.ID)
	if done2.Status != "success" || done2.TotalSeries != 1 || done2.GeneratedCount != 1 {
		t.Fatalf("Start(limit=1) result = %+v, want status=success total=1 generated=1", done2)
	}
	if trap.listCalls.Load() != 0 || trap.readCalls.Load() != 0 {
		t.Fatalf("batch cover extraction called VirtualMediaProvider: list=%d read=%d, want 0/0",
			trap.listCalls.Load(), trap.readCalls.Load())
	}
}

func TestVirtualCoverFetcherDeferFastBailAndDiskCache(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "virtual-cover.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	localRoot := t.TempDir()
	for _, lib := range []database.Library{
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_loc", Name: "LOC", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true},
		{ID: "lib_suw_mix", Name: "SUWMix", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "cat:1", RootCID: "suwayomi:" + suwAcct.ID + ":cat:1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_rma','SRMA000000001','lib_rma','rma:series:SER1','RMASeries','RMA/RMASeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw','SSUW000000001','lib_suw','suwayomi:manga:77','SuwSeries','SUW/SuwSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw_fail','SSUWF00000002','lib_suw','suwayomi:manga:88','SuwFail','SUW/SuwFail',0,1,'` + now + `','` + now + `','s1'),
		 ('s_loc_mix','SLOCM00000001','lib_loc','c1','HybridTitle','LOC/HybridTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw_mix','SSUWM00000001','lib_suw_mix','suwayomi:manga:99','HybridTitle','SUWMix/HybridTitle',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_rma','BRMA000000001','s_rma','lib_rma','rma:book:BK1','rma:series:SER1','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw','BSUW000000001','s_suw','lib_suw','suwayomi:ch:7701','suwayomi:manga:77','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_loc_mix','BLOCM00000001','s_loc_mix','lib_loc','HybridTitle/Vol01.cbz','c1','Vol01.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw_mix','BSUWM00000001','s_suw_mix','lib_suw_mix','suwayomi:ch:9901','suwayomi:manga:99','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	uLib, _, err := store.CreateUnionLibrary(ctx, "HybridCoverUnion", true, []string{"lib_loc", "lib_suw_mix"})
	if err != nil {
		t.Fatal(err)
	}

	pngBytes := makeCoverPNG(t, 210, 60, 40)
	gate := make(chan struct{})
	entered := make(chan struct{}, 4)
	fetcher := &stubVirtualCoverFetcher{
		covers: map[string]VirtualCoverResult{
			"remote_ma|series|rma:series:SER1":  {Data: pngBytes, ContentType: "image/png"},
			"remote_ma|book|rma:book:BK1":       {Data: pngBytes, ContentType: "image/png"},
			"suwayomi|series|suwayomi:manga:77": {Data: pngBytes, ContentType: "image/png"},
			"suwayomi|series|suwayomi:manga:99": {Data: pngBytes, ContentType: "image/png"},
		},
		errs: map[string]error{
			"suwayomi|series|suwayomi:manga:88": errors.New("upstream 503"),
		},
		gate:    gate,
		entered: entered,
	}

	thumbSvc, err := New(store, filepath.Join(dir, "thumbs"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer thumbSvc.Close()
	thumbSvc.WithVirtualCoverFetcher(fetcher)

	// 1. Cold cover with defer=true MUST NOT block foreground on FetchVirtualCover: returns ErrCoverWarming immediately!
	started := time.Now()
	if _, ok, err := thumbSvc.GetForThumbnail(WithThumbnailDefer(ctx, true), "s_rma"); !errors.Is(err, ErrCoverWarming) || ok {
		t.Fatalf("GetForThumbnail(defer=true, cold) = (ok=%v, err=%v), want (false, ErrCoverWarming)", ok, err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("GetForThumbnail(defer=true, cold) blocked foreground for %s", elapsed)
	}

	// Release background warm gate and wait for background cache write to complete.
	close(gate)
	if err := thumbSvc.WaitInflight(ctx); err != nil {
		t.Fatalf("WaitInflight: %v", err)
	}
	if fetcher.calls.Load() != 1 {
		t.Fatalf("expected 1 background warm call, got %d", fetcher.calls.Load())
	}

	// Subsequent defer=true request hits disk cache immediately with ZERO new upstream calls!
	data, ok, err := thumbSvc.GetForThumbnail(WithThumbnailDefer(ctx, true), "s_rma")
	if err != nil || !ok || len(data.Bytes) == 0 || data.MediaType != "image/jpeg" {
		t.Fatalf("GetForThumbnail(defer=true, warm) = (ok=%v len=%d mime=%q err=%v)", ok, len(data.Bytes), data.MediaType, err)
	}
	if fetcher.calls.Load() != 1 {
		t.Fatalf("warm disk cache hit should not call upstream again, calls=%d", fetcher.calls.Load())
	}

	// 2. ResolveEffectiveBookCover (cacheOnly=true) on cold book makes ZERO upstream calls.
	callsBefore := fetcher.calls.Load()
	effCold, err := thumbSvc.ResolveEffectiveBookCover(ctx, "b_rma", nil)
	if err != nil || effCold.Source != "placeholder" {
		t.Fatalf("ResolveEffectiveBookCover(cold) = %+v err=%v, want placeholder", effCold, err)
	}
	if fetcher.calls.Load() != callsBefore {
		t.Fatalf("ResolveEffectiveBookCover(cacheOnly) triggered upstream fetch")
	}

	// 3. Non-defer mode fetches remote_ma book cover synchronously, caches to disk, and serves warm hits locally.
	bookData, ok, err := thumbSvc.GetBookCoverForThumbnail(WithThumbnailDefer(ctx, false), "b_rma")
	if err != nil || !ok || len(bookData.Bytes) == 0 {
		t.Fatalf("GetBookCoverForThumbnail(remote_ma, defer=false) = (ok=%v len=%d err=%v)", ok, len(bookData.Bytes), err)
	}
	effWarm, err := thumbSvc.ResolveEffectiveBookCover(ctx, "b_rma", nil)
	if err != nil || effWarm.Source != "remote" {
		t.Fatalf("ResolveEffectiveBookCover(warm) = %+v err=%v, want remote", effWarm, err)
	}

	// 4. Suwayomi chapter book cover falls back to parent manga series CID and shares disk cache with series cover!
	callsBefore = fetcher.calls.Load()
	suwChData, ok, err := thumbSvc.GetBookCoverForThumbnail(WithThumbnailDefer(ctx, false), "b_suw")
	if err != nil || !ok || len(suwChData.Bytes) == 0 {
		t.Fatalf("GetBookCoverForThumbnail(suwayomi chapter) = (ok=%v len=%d err=%v)", ok, len(suwChData.Bytes), err)
	}
	suwSerData, ok, err := thumbSvc.GetForThumbnail(WithThumbnailDefer(ctx, false), "s_suw")
	if err != nil || !ok || len(suwSerData.Bytes) == 0 {
		t.Fatalf("GetForThumbnail(suwayomi series) = (ok=%v len=%d err=%v)", ok, len(suwSerData.Bytes), err)
	}
	if fetcher.calls.Load() != callsBefore+1 {
		t.Fatalf("suwayomi chapter and series should share cached manga cover (expected 1 fetch, got %d)", fetcher.calls.Load()-callsBefore)
	}

	// 5. Mixed Union([local (no cached thumb), suwayomi]): proxies suwayomi backing series cover cleanly!
	uSeries, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{uLib.ID}, Unpaged: true})
	if err != nil || len(uSeries) != 1 {
		t.Fatalf("SeriesPage(uLib) = %+v err=%v", uSeries, err)
	}
	uData, ok, err := thumbSvc.GetForThumbnail(WithThumbnailDefer(ctx, false), uSeries[0].ID)
	if err != nil || !ok || len(uData.Bytes) == 0 {
		t.Fatalf("GetForThumbnail(mixed union fallback to suwayomi) = (ok=%v len=%d err=%v)", ok, len(uData.Bytes), err)
	}

	// 6. Transient upstream error returns (false, nil) without poisoning disk cache.
	if failData, ok, err := thumbSvc.GetForThumbnail(WithThumbnailDefer(ctx, false), "s_suw_fail"); err != nil || ok || len(failData.Bytes) != 0 {
		t.Fatalf("GetForThumbnail(upstream failure) = (ok=%v len=%d err=%v), want (false, 0, nil)", ok, len(failData.Bytes), err)
	}
	failDiskPath := filepath.Join(thumbSvc.remoteCoverDir, virtualCoverFileName("lib_suw", "series", "suwayomi:manga:88"))
	if _, statErr := os.Stat(failDiskPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("transient upstream error must not write disk cache file, stat err=%v", statErr)
	}
}
