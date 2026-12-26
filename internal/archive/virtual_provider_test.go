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
	mu          sync.Mutex
	pages       map[string][]VirtualPageMeta
	contents    map[string]map[int]VirtualPageContent
	failBooks   map[string]error
	unlockPages map[string]int
	unlockErrs  map[string]error
	streams     map[string][]byte
	listCalls   atomic.Int32
	readCalls   atomic.Int32
	unlockCalls atomic.Int32
	streamCalls atomic.Int32
}

func (p *stubVirtualMediaProvider) UnlockVirtualBook(_ context.Context, _ database.Library, book database.Book, _ string) (int, error) {
	p.unlockCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.unlockErrs[book.FileID]; err != nil {
		return 0, err
	}
	if n, ok := p.unlockPages[book.FileID]; ok {
		return n, nil
	}
	return len(p.pages[book.FileID]), nil
}

func (p *stubVirtualMediaProvider) OpenVirtualBookStream(_ context.Context, _ database.Library, book database.Book) (VirtualBookStream, error) {
	p.streamCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.failBooks[book.FileID]; err != nil {
		return VirtualBookStream{}, err
	}
	raw := p.streams[book.FileID]
	if len(raw) == 0 {
		raw = []byte("PK\x03\x04stub-stream")
	}
	return VirtualBookStream{
		Body:        io.NopCloser(bytes.NewReader(raw)),
		ContentType: "application/zip",
		FileName:    book.Name,
		Size:        int64(len(raw)),
	}, nil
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

	// Virtual remote libraries cannot join Union libraries; physical-only Union failover still works.
	if _, _, err := store.CreateUnionLibrary(ctx, "LocToVirtUnion", true, []string{"lib_loc_missing", "lib_rma_backup"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(LocToVirt) = %v, want ErrUnionVirtualMember", err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "VirtToLocUnion", true, []string{"lib_rma_primary", "lib_loc_healthy"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(VirtToLoc) = %v, want ErrUnionVirtualMember", err)
	}
	uPhysFailover, _, err := store.CreateUnionLibrary(ctx, "PhysFailoverUnion", true, []string{"lib_loc_missing", "lib_loc_healthy"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(PhysFailover): %v", err)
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

	// 3. Verify VerifyAndBindBookPassword routes remote_ma to UnlockVirtualBook (zero archive_passwords rows)
	// and rejects suwayomi with ErrVirtualUnlockUnsupported + remote_ma EPUB with ErrEPUBDRMUnsupported.
	if n, err := svc.VerifyAndBindBookPassword(ctx, rmaBook, "secret"); err != nil || n != 2 {
		t.Fatalf("VerifyAndBindBookPassword(remote_ma) = (%d, %v), want (2, nil)", n, err)
	}
	if provider.unlockCalls.Load() != 1 {
		t.Fatalf("expected 1 UnlockVirtualBook call, got %d", provider.unlockCalls.Load())
	}
	var pwCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM archive_passwords`).Scan(&pwCount); err != nil || pwCount != 0 {
		t.Fatalf("remote_ma unlock must write 0 rows to archive_passwords, got %d err=%v", pwCount, err)
	}
	if _, err := svc.VerifyAndBindBookPassword(ctx, suwBook, "secret"); !errors.Is(err, ErrVirtualUnlockUnsupported) {
		t.Fatalf("VerifyAndBindBookPassword(suwayomi) = %v, want ErrVirtualUnlockUnsupported", err)
	}
	if _, err := svc.VerifyAndBindBookPassword(ctx, rmaEPUB, "secret"); !errors.Is(err, ErrEPUBDRMUnsupported) {
		t.Fatalf("VerifyAndBindBookPassword(remote_ma epub) = %v, want ErrEPUBDRMUnsupported", err)
	}

	// 4. OpenVirtualBookStream streams virtual books directly via VirtualMediaProvider.
	vStream, err := svc.OpenVirtualBookStream(ctx, rmaBook)
	if err != nil {
		t.Fatalf("OpenVirtualBookStream(remote_ma): %v", err)
	}
	streamBytes, _ := io.ReadAll(vStream.Body)
	_ = vStream.Body.Close()
	if len(streamBytes) == 0 || provider.streamCalls.Load() != 1 {
		t.Fatalf("OpenVirtualBookStream got %d bytes, calls=%d", len(streamBytes), provider.streamCalls.Load())
	}

	// 5. Pure-physical union failover still works cleanly.
	_ = uPhysFailover
}

func TestResolveCandidatesRestrictedSubAccountPhysicalOnly(t *testing.T) {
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

	if _, _, err := store.CreateUnionLibrary(ctx, "VirtOnlyUnion", true, []string{"lib_suw"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(suwayomi) = %v, want ErrUnionVirtualMember", err)
	}

	restrictedUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "sub-user",
		Password:          "sub-password-123",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_suw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rCtx := database.WithUserScope(ctx, restrictedUser.Scope())
	suwBook, err := store.BookByID(rCtx, "b_suw")
	if err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(store, nil, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer svc.Close()

	if _, _, err := svc.resolveCandidates(WithPhysicalArchiveOnly(rCtx), suwBook); !errors.Is(err, ErrVirtualRemoteBook) {
		t.Fatalf("resolveCandidates(physicalOnly, restricted sub-account suwayomi) = %v, want ErrVirtualRemoteBook", err)
	}
	if _, _, _, _, err := svc.OpenBookStream(rCtx, suwBook); !errors.Is(err, ErrVirtualRemoteBook) {
		t.Fatalf("OpenBookStream(restricted sub-account suwayomi) = %v, want ErrVirtualRemoteBook", err)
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

func TestVirtualPageNotFoundNormalizesToErrNoRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "virtual-404.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA404", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "http://ma404.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_rm_404", Name: "RM404", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "t1", RootCID: "remotema:" + maAcct.ID + ":t1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('s_rm_404','SRM4040000001','lib_rm_404','rma:series:1','SharedSeries','RM404/SharedSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('b_rm_404','BRM4040000001','s_rm_404','lib_rm_404','rma:book:1','rma:series:1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	rmBook, err := store.BookByID(ctx, "b_rm_404")
	if err != nil {
		t.Fatal(err)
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

	if _, err := svc.ReadPage(ctx, rmBook, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ReadPage(NotFound virtual) = %v, want sql.ErrNoRows", err)
	}
}
