package thumbnail

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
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

func TestUnionVirtualSeriesCoverBlocksNSFWMemberWhenShowNSFWFalse(t *testing.T) {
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
	uLib, _, err := store.CreateUnionLibrary(ctx, "MixCoverUnion", true, []string{"lib_phys_sf", "lib_rm_nsfw"})
	if err != nil {
		t.Fatal(err)
	}
	// Explicitly lock the union series as non-NSFW (nsfw_lock=1, is_nsfw=0) while the fallback
	// remote member series remains is_nsfw=1, simulating a union cover fallback attempt.
	var unionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, uLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,is_nsfw,nsfw_lock,updated_at) VALUES(?,'Shared',0,1,?)
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=0,nsfw_lock=1`, unionSeriesID, now); err != nil {
		t.Fatal(err)
	}
	unionSeries, err := store.SeriesByIDAny(ctx, unionSeriesID, true)
	if err != nil {
		t.Fatal(err)
	}

	fetcher := &nsfwStubVirtualCoverFetcher{data: makeStubCoverPNG(t)}
	svc, err := NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	svc.WithVirtualCoverFetcher(fetcher)

	// 1. User with ShowNSFW=false MUST NOT receive the NSFW member's virtual cover!
	safeCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "u-safe", AllLibraries: true, AllowNSFW: false, ShowNSFW: false,
	})
	if data, ok, err := svc.getVirtualSeriesCover(safeCtx, unionSeries); err != nil || ok || len(data.Bytes) > 0 {
		t.Fatalf("getVirtualSeriesCover(ShowNSFW=false) = (ok=%v len=%d err=%v), want blocked", ok, len(data.Bytes), err)
	}
	if fetcher.hits.Load() != 0 {
		t.Fatalf("NSFW member virtual cover must not even be fetched when ShowNSFW=false, hits=%d", fetcher.hits.Load())
	}

	// 2. User with AllowNSFW=true && ShowNSFW=true receives the cover cleanly.
	nsfwCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	data, ok, err := svc.getVirtualSeriesCover(nsfwCtx, unionSeries)
	if err != nil || !ok || len(data.Bytes) == 0 {
		t.Fatalf("getVirtualSeriesCover(ShowNSFW=true) = (ok=%v len=%d err=%v), want cover bytes", ok, len(data.Bytes), err)
	}
	if fetcher.hits.Load() != 1 {
		t.Fatalf("expected 1 virtual cover fetch when ShowNSFW=true, got %d", fetcher.hits.Load())
	}
}
