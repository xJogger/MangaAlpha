package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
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

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type stubVirtualMediaProvider struct {
	mu        sync.Mutex
	pages     map[string][]VirtualPageMeta
	contents  map[string]map[int]VirtualPageContent
	failBooks map[string]error
	listCalls atomic.Int32
	readCalls atomic.Int32
}

func (p *stubVirtualMediaProvider) ListVirtualPages(_ context.Context, _ database.Library, book database.Book) ([]VirtualPageMeta, error) {
	p.listCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.failBooks[book.ID]; err != nil {
		return nil, err
	}
	if err := p.failBooks[book.FileID]; err != nil {
		return nil, err
	}
	if list, ok := p.pages[book.FileID]; ok {
		return list, nil
	}
	return p.pages[book.ID], nil
}

func (p *stubVirtualMediaProvider) ReadVirtualPage(_ context.Context, _ database.Library, book database.Book, pageNum int) (VirtualPageContent, error) {
	p.readCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.failBooks[book.ID]; err != nil {
		return VirtualPageContent{}, err
	}
	if err := p.failBooks[book.FileID]; err != nil {
		return VirtualPageContent{}, err
	}
	if byPage, ok := p.contents[book.FileID]; ok {
		if c, ok := byPage[pageNum]; ok {
			return c, nil
		}
	}
	if byPage, ok := p.contents[book.ID]; ok {
		if c, ok := byPage[pageNum]; ok {
			return c, nil
		}
	}
	return VirtualPageContent{}, sql.ErrNoRows
}

func makeTestPNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func writeTestCBZ(t *testing.T, path string, pages map[string][]byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range pages {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return int64(buf.Len())
}

func TestVirtualMediaProviderListReadGuardsAndFailover(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "virtual-provider.db"))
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

	localMissingRoot := t.TempDir()
	localHealthyRoot := t.TempDir()
	localPNG := makeTestPNGBytes(t, 10, 200, 30)
	virtualPNG1 := makeTestPNGBytes(t, 200, 10, 30)
	virtualPNG2 := makeTestPNGBytes(t, 30, 10, 200)
	healthySize := writeTestCBZ(t, filepath.Join(localHealthyRoot, "FailoverTitle", "Vol01.cbz"), map[string][]byte{
		"001.png": localPNG,
	})

	for _, lib := range []database.Library{
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_loc_missing", Name: "LocMissing", ProviderType: database.ProviderLocal, RootCID: "local:" + localMissingRoot, RootPath: localMissingRoot, Enabled: true},
		{ID: "lib_loc_healthy", Name: "LocHealthy", ProviderType: database.ProviderLocal, RootCID: "local:" + localHealthyRoot, RootPath: localHealthyRoot, Enabled: true},
		{ID: "lib_rma_backup", Name: "RMABackup", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L2", RootCID: "remotema:" + maAcct.ID + ":L2", Enabled: true},
		{ID: "lib_rma_primary", Name: "RMAPrimary", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L3", RootCID: "remotema:" + maAcct.ID + ":L3", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_rma','SERRMA0000001','lib_rma','rma:series:1','DirectRMA','RMA/DirectRMA',0,2,'` + now + `','` + now + `','s1'),
		 ('ser_suw','SERSUW0000001','lib_suw','suwayomi:manga:42','DirectSuw','SUW/DirectSuw',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_lmiss','SERLMISS00001','lib_loc_missing','c1','MissingLocalTitle','LocMissing/MissingLocalTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_rmabak','SERRMABAK0001','lib_rma_backup','rma:series:2','MissingLocalTitle','RMABackup/MissingLocalTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_rmapri','SERRMAPRI0001','lib_rma_primary','rma:series:3','FailoverTitle','RMAPrimary/FailoverTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_lhlth','SERLHLTH00001','lib_loc_healthy','c2','FailoverTitle','LocHealthy/FailoverTitle',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_rma_cbz','BKRMACBZ00001','ser_rma','lib_rma','rma:book:10','rma:series:1','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk_rma_epub','BKRMAEPUB0002','ser_rma','lib_rma','rma:book:11','rma:series:1','Comic.epub',0,'','',2,'` + now + `','` + now + `','s1'),
		 ('bk_suw_ch','BKSUWCH000001','ser_suw','lib_suw','suwayomi:ch:101','suwayomi:manga:42','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk_lmiss','BKLMISS000001','ser_lmiss','lib_loc_missing','MissingLocalTitle/Vol01.cbz','c1','Vol01.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk_rmabak','BKRMABAK00001','ser_rmabak','lib_rma_backup','rma:book:20','rma:series:2','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk_rmapri','BKRMAPRI00001','ser_rmapri','lib_rma_primary','rma:book:30','rma:series:3','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed stmt: %v", err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk_lhlth','BKLHLTH000001','ser_lhlth','lib_loc_healthy','FailoverTitle/Vol01.cbz','c2','Vol01.cbz',?,'','',1,?,?,'s1')`,
		healthySize, now, now); err != nil {
		t.Fatal(err)
	}

	// Union 1: [local_missing (#1), rma_backup (#2)] -> local fails (missing file), must fail over to virtual remote_ma!
	uLocToVirt, _, err := store.CreateUnionLibrary(ctx, "LocToVirtUnion", true, []string{"lib_loc_missing", "lib_rma_backup"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(LocToVirt): %v", err)
	}
	// Union 2: [rma_primary (#1), local_healthy (#2)] -> remote_ma fails, must fail over to physical local CBZ!
	uVirtToLoc, _, err := store.CreateUnionLibrary(ctx, "VirtToLocUnion", true, []string{"lib_rma_primary", "lib_loc_healthy"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(VirtToLoc): %v", err)
	}

	provider := &stubVirtualMediaProvider{
		pages: map[string][]VirtualPageMeta{
			"rma:book:10": {
				{Index: 1, Name: "001.png", MediaType: "image/png", Width: 800, Height: 1200},
				{Index: 2, Name: "002.png", MediaType: "image/png", Width: 800, Height: 1200},
			},
			"rma:book:11": {
				{Index: 1, Name: "001.png", MediaType: "image/png", Width: 600, Height: 900},
			},
			"suwayomi:ch:101": {
				{Index: 1, Name: "0001.png", MediaType: "image/png"},
			},
			"rma:book:20": {
				{Index: 1, Name: "001.png", MediaType: "image/png", Width: 1000, Height: 1400},
			},
		},
		contents: map[string]map[int]VirtualPageContent{
			"rma:book:10": {
				1: {Data: virtualPNG1, MediaType: "image/png", FileName: "001.png"},
				2: {Data: virtualPNG2, MediaType: "image/png", FileName: "002.png"},
			},
			"rma:book:11": {
				1: {Data: virtualPNG1, MediaType: "image/png", FileName: "001.png"},
			},
			"suwayomi:ch:101": {
				1: {Data: virtualPNG2, MediaType: "image/png", FileName: "0001.png"},
			},
			"rma:book:20": {
				1: {Data: virtualPNG1, MediaType: "image/png", FileName: "001.png"},
			},
		},
		failBooks: map[string]error{
			"rma:book:30": errors.New("upstream remote_ma temporarily unavailable"),
		},
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(store, nil, cacheMgr, logger).WithVirtualMediaProvider(provider)
	defer svc.Close()

	// 1. Direct virtual books: ListPages + ReadPage + VisitConversionPages (including virtual .epub book!).
	rmaBook, err := store.BookByID(ctx, "bk_rma_cbz")
	if err != nil {
		t.Fatal(err)
	}
	pages, err := svc.ListPages(ctx, rmaBook)
	if err != nil || len(pages) != 2 || pages[0].Number != 1 || pages[0].Width != 800 || pages[0].Height != 1200 || pages[0].MimeType != "image/png" {
		t.Fatalf("ListPages(bk_rma_cbz) = %+v err=%v", pages, err)
	}
	p2, err := svc.ReadPage(ctx, rmaBook, 2)
	if err != nil || p2.TotalPages != 2 || !bytes.Equal(p2.Data, virtualPNG2) || p2.Entry.MimeType != "image/png" {
		t.Fatalf("ReadPage(bk_rma_cbz, 2) = (total=%d mime=%q len=%d) err=%v", p2.TotalPages, p2.Entry.MimeType, len(p2.Data), err)
	}
	if _, err := svc.ReadPage(ctx, rmaBook, 3); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ReadPage(out-of-range) = %v, want sql.ErrNoRows", err)
	}

	// Virtual book with .epub extension still renders pages through VirtualMediaProvider,
	// while ReadEPUBCover strictly blocks it with ErrVirtualRemoteBook and zero provider calls!
	rmaEPUB, err := store.BookByID(ctx, "bk_rma_epub")
	if err != nil {
		t.Fatal(err)
	}
	epubPages, err := svc.ListPages(ctx, rmaEPUB)
	if err != nil || len(epubPages) != 1 {
		t.Fatalf("ListPages(virtual epub) = %+v err=%v", epubPages, err)
	}

	suwBook, err := store.BookByID(ctx, "bk_suw_ch")
	if err != nil {
		t.Fatal(err)
	}
	var converted [][]byte
	if err := svc.VisitConversionPages(ctx, suwBook, 1200, func(context.Context) error { return nil }, func(cp ConversionPage) error {
		converted = append(converted, cp.Data)
		return nil
	}); err != nil || len(converted) != 1 || !bytes.Equal(converted[0], virtualPNG2) {
		t.Fatalf("VisitConversionPages(suwayomi) len=%d err=%v", len(converted), err)
	}

	// 2. Strict physical-only / local-only guards MUST NEVER invoke VirtualMediaProvider!
	provider.listCalls.Store(0)
	provider.readCalls.Store(0)
	for _, b := range []database.Book{rmaBook, rmaEPUB, suwBook} {
		if _, err := svc.ListPages(WithPhysicalArchiveOnly(ctx), b); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("ListPages(physicalOnly, %s) = %v, want ErrVirtualRemoteBook", b.ID, err)
		}
		if _, err := svc.ReadPage(WithPhysicalArchiveOnly(ctx), b, 1); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("ReadPage(physicalOnly, %s) = %v, want ErrVirtualRemoteBook", b.ID, err)
		}
		if _, err := svc.ListPages(WithLocalReplicaOnly(ctx), b); !errors.Is(err, ErrLocalReplicaUnavailable) {
			t.Fatalf("ListPages(localOnly, %s) = %v, want ErrLocalReplicaUnavailable", b.ID, err)
		}
		if _, err := svc.ReadPage(WithLocalReplicaOnly(ctx), b, 1); !errors.Is(err, ErrLocalReplicaUnavailable) {
			t.Fatalf("ReadPage(localOnly, %s) = %v, want ErrLocalReplicaUnavailable", b.ID, err)
		}
		if _, _, _, _, err := svc.OpenBookStream(ctx, b); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("OpenBookStream(%s) = %v, want ErrVirtualRemoteBook", b.ID, err)
		}
		if status, parsed, err := svc.ExtractBookComicInfoWithOptions(ctx, b, true); err != nil || parsed || status != ComicInfoSkippedUnsupported {
			t.Fatalf("ExtractBookComicInfoWithOptions(%s) = (%q,%v,%v)", b.ID, status, parsed, err)
		}
	}
	if _, err := svc.ReadEPUBCover(ctx, rmaEPUB); !errors.Is(err, ErrVirtualRemoteBook) {
		t.Fatalf("ReadEPUBCover(virtual epub) = %v, want ErrVirtualRemoteBook", err)
	}
	if provider.listCalls.Load() != 0 || provider.readCalls.Load() != 0 {
		t.Fatalf("physical/local guards invoked VirtualMediaProvider: list=%d read=%d, want 0/0",
			provider.listCalls.Load(), provider.readCalls.Load())
	}

	// 3a. Mixed Union [local_missing (#1), remote_ma (#2)]: local missing on disk seamlessly fails over to remote_ma!
	locToVirtBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{uLocToVirt.ID}, Unpaged: true})
	if err != nil || len(locToVirtBooks) != 1 {
		t.Fatalf("BooksPage(uLocToVirt) = %+v err=%v", locToVirtBooks, err)
	}
	uBook1 := locToVirtBooks[0]
	uPages1, err := svc.ListPages(ctx, uBook1)
	if err != nil || len(uPages1) != 1 || uPages1[0].Width != 1000 {
		t.Fatalf("ListPages(Union local->remote_ma failover) = %+v err=%v", uPages1, err)
	}
	uRead1, err := svc.ReadPage(ctx, uBook1, 1)
	if err != nil || !bytes.Equal(uRead1.Data, virtualPNG1) || uRead1.TotalPages != 1 {
		t.Fatalf("ReadPage(Union local->remote_ma failover) = (total=%d len=%d) err=%v", uRead1.TotalPages, len(uRead1.Data), err)
	}
	// Under WithLocalReplicaOnly, the same union book MUST fail closed (never touch remote_ma!).
	provider.listCalls.Store(0)
	provider.readCalls.Store(0)
	if _, err := svc.ReadPage(WithLocalReplicaOnly(ctx), uBook1, 1); err == nil {
		t.Fatalf("ReadPage(WithLocalReplicaOnly, missing local + remote_ma) unexpectedly succeeded")
	}
	if provider.listCalls.Load() != 0 || provider.readCalls.Load() != 0 {
		t.Fatalf("WithLocalReplicaOnly leaked into VirtualMediaProvider: list=%d read=%d", provider.listCalls.Load(), provider.readCalls.Load())
	}

	// 3b. Mixed Union [remote_ma (#1 failing), local_healthy (#2)]: remote_ma failure seamlessly fails over to local CBZ!
	virtToLocBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{uVirtToLoc.ID}, Unpaged: true})
	if err != nil || len(virtToLocBooks) != 1 {
		t.Fatalf("BooksPage(uVirtToLoc) = %+v err=%v", virtToLocBooks, err)
	}
	uBook2 := virtToLocBooks[0]
	uRead2, err := svc.ReadPage(ctx, uBook2, 1)
	if err != nil || !bytes.Equal(uRead2.Data, localPNG) || uRead2.TotalPages != 1 {
		t.Fatalf("ReadPage(Union remote_ma->local failover) = (total=%d len=%d) err=%v", uRead2.TotalPages, len(uRead2.Data), err)
	}
}

func TestResolveCandidatesRestrictedSubAccountReturnsErrVirtualRemoteBook(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "restricted-union-resolve.db"))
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
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_suw','SSUW000000001','lib_suw','suwayomi:manga:1','SuwManga','SUW/SuwManga',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_suw','BSUW000000001','s_suw','lib_suw','suwayomi:ch:1','suwayomi:manga:1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	uLib, _, err := store.CreateUnionLibrary(ctx, "VirtOnlyUnion", true, []string{"lib_suw"})
	if err != nil {
		t.Fatal(err)
	}
	uBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{uLib.ID}, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("BooksPage(uLib) = %+v err=%v", uBooks, err)
	}

	// Simulate empty union_book_sources (e.g. member library temporarily disabled) while the union
	// still owns a suwayomi layer; restricted sub-account (AllLibraries=false) gets pruned UnionLayers
	// from LibraryBasic, so resolveCandidates must consult UnionLibraryLayerProviders and still return
	// ErrVirtualRemoteBook instead of degrading to sql.ErrNoRows!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_suw'`); err != nil {
		t.Fatal(err)
	}

	restrictedUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "sub-user",
		Password:          "sub-password-123",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{uLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	rCtx := database.WithUserScope(ctx, restrictedUser.Scope())

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(store, nil, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer svc.Close()

	if _, _, err := svc.resolveCandidates(WithPhysicalArchiveOnly(rCtx), uBooks[0]); !errors.Is(err, ErrVirtualRemoteBook) {
		t.Fatalf("resolveCandidates(physicalOnly, restricted sub-account) = %v, want ErrVirtualRemoteBook", err)
	}
	if _, _, _, _, err := svc.OpenBookStream(rCtx, uBooks[0]); !errors.Is(err, ErrVirtualRemoteBook) {
		t.Fatalf("OpenBookStream(restricted sub-account) = %v, want ErrVirtualRemoteBook", err)
	}
}

type stubNotFoundErr struct{}

func (stubNotFoundErr) Error() string  { return "virtual page not found" }
func (stubNotFoundErr) NotFound() bool { return true }

func TestVolumeIndexPrefetcherSkipsVirtualBooksZeroUpstreamCalls(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "prefetch-virtual.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.SetSetting(ctx, "volume_index_prefetch_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "volume_index_prefetch_remaining_pages", "10"); err != nil {
		t.Fatal(err)
	}

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "SuwPref", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw-pref.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_suw_pref", Name: "SuwPref", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_pref','SPREF00000001','lib_suw_pref','suwayomi:manga:9','PrefManga','SuwPref/PrefManga',0,2,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_pref_1','BPREF00000001','s_pref','lib_suw_pref','suwayomi:ch:1','suwayomi:manga:9','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		       ('b_pref_2','BPREF00000002','s_pref','lib_suw_pref','suwayomi:ch:2','suwayomi:manga:9','Ch02.cbz',0,'','',2,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	vp := &stubVirtualMediaProvider{}
	svc := NewService(store, nil, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil))).WithVirtualMediaProvider(vp)
	defer svc.Close()

	b1, err := store.BookByID(ctx, "b_pref_1")
	if err != nil {
		t.Fatal(err)
	}
	// Run prefetch synchronously via worker + wait for pending map to drain.
	svc.PrefetchNextVolumeIndex(b1, 10, 10)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.volumePrefetch.mu.Lock()
		pendingLen := len(svc.volumePrefetch.pending)
		svc.volumePrefetch.mu.Unlock()
		if pendingLen == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if vp.listCalls.Load() != 0 || vp.readCalls.Load() != 0 {
		t.Fatalf("VolumeIndexPrefetcher invoked VirtualMediaProvider: list=%d read=%d, want 0/0",
			vp.listCalls.Load(), vp.readCalls.Load())
	}
}

func TestVirtualPageNotFoundNormalizesToErrNoRowsNoBlindUnionFailover(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "virtual-404.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	localDir := filepath.Join(dir, "local-lib")
	localPNG := makeTestPNGBytes(t, 10, 20, 30)
	cbzPath := filepath.Join(localDir, "SharedSeries", "Vol01.cbz")
	cbzSize := writeTestCBZ(t, cbzPath, map[string][]byte{"001.png": localPNG})

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA404", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://ma404.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_rm_404", Name: "RM404", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + maAcct.ID + ":t1", Enabled: true},
		{ID: "lib_loc_404", Name: "LOC404", ProviderType: database.ProviderLocal, RootCID: "local:" + localDir, RootPath: localDir, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_rm_404','SRM4040000001','lib_rm_404','rma:series:1','SharedSeries','RM404/SharedSeries',0,1,'` + now + `','` + now + `','s1'),
		       ('s_loc_404','SLOC404000001','lib_loc_404','SharedSeries','SharedSeries','LOC404/SharedSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_rm_404','BRM4040000001','s_rm_404','lib_rm_404','rma:book:1','rma:series:1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_loc_404','BLOC404000001','s_loc_404','lib_loc_404','SharedSeries/Vol01.cbz','SharedSeries','Vol01.cbz',?,'','',1,?,?,'s1')`, cbzSize, now, now); err != nil {
		t.Fatal(err)
	}
	uLib, _, err := store.CreateUnionLibrary(ctx, "Union404", true, []string{"lib_rm_404", "lib_loc_404"})
	if err != nil {
		t.Fatal(err)
	}
	uBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{uLib.ID}, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("BooksPage(Union404): %+v err=%v", uBooks, err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	vp := &stubVirtualMediaProvider{
		pages: map[string][]VirtualPageMeta{
			"rma:book:1": {{Index: 1, Name: "0001.png", MediaType: "image/png"}},
		},
		failBooks: map[string]error{
			"rma:book:1": stubNotFoundErr{},
		},
	}
	svc := NewService(store, nil, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil))).WithVirtualMediaProvider(vp)
	defer svc.Close()

	// Out-of-bounds / NotFound on primary remote_ma replica must normalize to sql.ErrNoRows
	// and NOT fall over to the local replica (which would have returned localPNG for page 1!).
	if _, err := svc.ReadPage(ctx, uBooks[0], 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ReadPage(NotFound virtual primary) = %v, want sql.ErrNoRows (no blind union failover)", err)
	}
}
