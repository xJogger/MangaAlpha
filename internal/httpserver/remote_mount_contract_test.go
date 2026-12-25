package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

type contractArchiveAdapter struct {
	mgr *remotemount.Manager
}

func (a *contractArchiveAdapter) ListVirtualPages(ctx context.Context, lib database.Library, book database.Book) ([]archive.VirtualPageMeta, error) {
	pages, err := a.mgr.ListVirtualPages(ctx, lib, book)
	if err != nil {
		return nil, err
	}
	out := make([]archive.VirtualPageMeta, len(pages))
	for i, p := range pages {
		out[i] = archive.VirtualPageMeta{
			Index: p.Index, Name: p.Name, MediaType: p.MediaType, Width: p.Width, Height: p.Height,
		}
	}
	return out, nil
}

func (a *contractArchiveAdapter) ReadVirtualPage(ctx context.Context, lib database.Library, book database.Book, pageNum int) (archive.VirtualPageContent, error) {
	data, err := a.mgr.ReadVirtualPage(ctx, lib, book, pageNum)
	if err != nil {
		return archive.VirtualPageContent{}, err
	}
	return archive.VirtualPageContent{Data: data.Data, MediaType: data.MediaType, FileName: data.FileName}, nil
}

type contractThumbAdapter struct {
	mgr *remotemount.Manager
}

func (a *contractThumbAdapter) FetchVirtualCover(ctx context.Context, lib database.Library, seriesOrBook, remoteID, ifNoneMatch string) (thumbnail.VirtualCoverResult, error) {
	res, err := a.mgr.FetchVirtualCover(ctx, lib, seriesOrBook, remoteID, ifNoneMatch)
	if err != nil {
		return thumbnail.VirtualCoverResult{}, err
	}
	return thumbnail.VirtualCoverResult{
		Data: res.Data, ContentType: res.ContentType, ETag: res.ETag, NotModified: res.NotModified,
	}, nil
}

func writeContractCBZ(t *testing.T, dstPath string, seed byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dstPath, err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write(remotemountmock.MakeValidPNG(64, 96, seed)); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dstPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write cbz %s: %v", dstPath, err)
	}
}

func waitContractScanRun(t *testing.T, ctx context.Context, scanMgr *scanner.Manager, runID string) database.ScanRun {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		run, err := scanMgr.Run(ctx, runID)
		if err != nil {
			t.Fatalf("scanMgr.Run(%s): %v", runID, err)
		}
		if run.Status == "success" || run.Status == "failed" || run.Status == "canceled" {
			return run
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for scan run %s", runID)
	return database.ScanRun{}
}

func doBasicAuthReq(srv *Server, username, password, userID, method, target string, body any) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.Host = "contract.example.test"
	req.Header.Set("Origin", "http://contract.example.test")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if userID != "" {
		req.Header.Set("X-FK115-User-Id", userID)
	}
	if username != "" {
		req.SetBasicAuth(username, password)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestRemoteMountZeroPageFetchAndUnionFailoverContract exercises the full server stack
// (database + cache + remotemount + scanner + archive + thumbnail + kobo + httpserver)
// against MockUpstreamMangaAlpha and MockSuwayomiServer under RemotePageFetchTrapGuard.
func TestRemoteMountZeroPageFetchAndUnionFailoverContract(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "contract.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "ContractAdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	remoteMountMgr := remotemount.New(store, cacheMgr, logger,
		remotemount.WithAllowLoopbackForTest(true),
		remotemount.WithStartupDelay(10*time.Millisecond),
		remotemount.WithSuwayomiPollInterval(time.Hour),
		remotemount.WithProgressDebounce(30*time.Millisecond),
	)
	t.Cleanup(func() { _ = remoteMountMgr.Close() })

	scanMgr := scanner.New(store, nil, logger)
	scanMgr.SetRemoteMountSyncer(remoteMountMgr)
	t.Cleanup(scanMgr.Close)

	archSvc := archive.NewService(store, nil, cacheMgr, logger).
		WithVirtualMediaProvider(&contractArchiveAdapter{mgr: remoteMountMgr})
	t.Cleanup(archSvc.Close)

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(tmpDir, "thumbnails", "series"), tmpDir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	thumbSvc.WithVirtualCoverFetcher(&contractThumbAdapter{mgr: remoteMountMgr})
	t.Cleanup(thumbSvc.Close)

	koboSvc, err := kobo.NewService(ctx, tmpDir, store, archSvc)
	if err != nil {
		t.Fatalf("kobo.NewService: %v", err)
	}
	t.Cleanup(koboSvc.Close)

	srv := New(store, nil, scanMgr, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: tmpDir}, logger).
		WithKobo(koboSvc).
		WithRemoteMount(remoteMountMgr)
	srv.remoteMountAllowLoopbackForTest = true
	t.Cleanup(srv.Close)

	// Dual mock upstreams sharing a single RemotePageFetchTrapGuard.
	trap := remotemountmock.NewRemotePageFetchTrapGuard()
	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, trap)
	mockMA.SetAPIKey("contract-ma-api-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "up-lib-1", Name: "Upstream Shelf", ProviderType: "local"})
	mockMA.AddSeries("up-lib-1", remotemountmock.MASeries{
		ID:            "up-ser-shared",
		Name:          "SharedManga",
		RelativePath:  "Upstream Shelf/SharedManga",
		CoverRevision: "rev-shared-1",
		Books: []remotemountmock.MABook{
			{ID: "up-bk-shared-1", Name: "Vol01.cbz", Size: 1024, NumberSort: 1, PageCount: 2, ActualPageCount: 2},
		},
	})
	mockMA.AddSeries("up-lib-1", remotemountmock.MASeries{
		ID:            "up-ser-virt",
		Name:          "VirtualOnlySeries",
		RelativePath:  "Upstream Shelf/VirtualOnlySeries",
		CoverRevision: "rev-virt-1",
		Books: []remotemountmock.MABook{
			{ID: "up-bk-virt-cbz", Name: "Vol01.cbz", Size: 2048, NumberSort: 1, PageCount: 0, ActualPageCount: 3},
			{ID: "up-bk-virt-epub", Name: "Vol02.epub", Size: 4096, NumberSort: 2, PageCount: 0, ActualPageCount: 2},
		},
	})
	mockMA.SetSeriesCover("up-ser-shared", `"etag-shared"`, remotemountmock.MakeValidPNG(120, 160, 11))
	mockMA.SetSeriesCover("up-ser-virt", `"etag-virt"`, remotemountmock.MakeValidPNG(120, 160, 12))

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, trap)
	mockSuw.SetAuthMode("basic", "suwauser", "suwapass-fixture")
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "Action"})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID:          101,
		CategoryIDs: []int{1},
		Title:       "WeeklyAdventure",
		Author:      "AuthorA",
		InLibrary:   true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 1001, Name: "Ch.001", ChapterNumber: 1, Scanlator: "ScanA", PageCount: 0, ActualPageCount: 2, SourceOrder: 1},
			{ID: 1002, Name: "Ch.001", ChapterNumber: 1, Scanlator: "ScanB", PageCount: 2, ActualPageCount: 2, SourceOrder: 2},
		},
	})
	mockSuw.SetMangaCover(101, `"etag-suw-101"`, remotemountmock.MakeValidPNG(120, 160, 21))

	// Configure local, gdrive, remote_ma, and suwayomi accounts + libraries.
	localRoot := filepath.Join(tmpDir, "local-lib")
	localCBZPath := filepath.Join(localRoot, "SharedManga", "Vol01.cbz")
	writeContractCBZ(t, localCBZPath, 7)

	localLib := database.Library{
		ID: "lib-local-c", ShortID: "0000000000LC1", Name: "LocalShelf",
		ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}
	if err := store.UpsertLibrary(adminCtx, localLib); err != nil {
		t.Fatalf("UpsertLibrary local: %v", err)
	}
	gdAcct, err := store.UpsertGDriveAccount(adminCtx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{Name: "DummyGD", AuthMode: "token_json"},
		TokenJSON:     `{"access_token":"dummy"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount: %v", err)
	}
	gdriveLib := database.Library{
		ID: "lib-gdrive-c", ShortID: "0000000000GD1", Name: "GDriveShelf",
		ProviderType: database.ProviderGDrive, RootCID: "gdrive:" + gdAcct.ID + ":/", RootPath: "/", GDriveAccountID: gdAcct.ID, Enabled: true,
	}
	if err := store.UpsertLibrary(adminCtx, gdriveLib); err != nil {
		t.Fatalf("UpsertLibrary gdrive: %v", err)
	}

	maAcct, err := store.UpsertRemoteAccount(adminCtx, database.RemoteAccount{
		Name: "UpstreamMA", Kind: database.RemoteAccountKindMangaAlpha,
		BaseURL: mockMA.URL(), AuthMode: database.RemoteAuthModeAPIKey, Secret: "contract-ma-api-key",
		RatePerSecond: 30, PushProgress: true,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount MA: %v", err)
	}
	suwAcct, err := store.UpsertRemoteAccount(adminCtx, database.RemoteAccount{
		Name: "HomeSuwayomi", Kind: database.RemoteAccountKindSuwayomi,
		BaseURL: mockSuw.URL(), AuthMode: database.RemoteAuthModeBasic, Username: "suwauser", Secret: "suwapass-fixture",
		RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount Suwayomi: %v", err)
	}

	rmaLib := database.Library{
		ID: "lib-rma-c", ShortID: "0000000000RM1", Name: "RemoteMAShelf",
		ProviderType: database.ProviderRemoteMA, RootCID: "remotema:" + maAcct.ID + ":up-lib-1",
		RemoteAccountID: maAcct.ID, RemoteTargetID: "up-lib-1", Enabled: true,
	}
	suwLib := database.Library{
		ID: "lib-suw-c", ShortID: "0000000000SW1", Name: "SuwayomiShelf",
		ProviderType: database.ProviderSuwayomi, RootCID: "suwayomi:" + suwAcct.ID + ":category:1",
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "category:1", Enabled: true,
	}
	for _, lib := range []database.Library{rmaLib, suwLib} {
		if err := store.UpsertLibrary(adminCtx, lib); err != nil {
			t.Fatalf("UpsertLibrary %s: %v", lib.ID, err)
		}
	}

	// =========================================================================
	// PART 1: ARMED ZERO-PAGE-FETCH SIX-STAGE CONTRACT
	// =========================================================================
	trap.Arm()

	// Stage 1: Full scan of local, remote_ma, suwayomi + incremental cursor sync on remote_ma.
	for _, libID := range []string{localLib.ID, rmaLib.ID, suwLib.ID} {
		run, err := scanMgr.StartLibrary(adminCtx, libID, "manual")
		if err != nil {
			t.Fatalf("StartLibrary(%s): %v", libID, err)
		}
		done := waitContractScanRun(t, adminCtx, scanMgr, run.ID)
		if done.Status != "success" {
			t.Fatalf("scan %s status=%q error=%q", libID, done.Status, done.Error)
		}
	}
	rmaLoaded, err := store.LibraryBasic(adminCtx, rmaLib.ID)
	if err != nil || strings.TrimSpace(rmaLoaded.RemoteSyncCursor) == "" {
		t.Fatalf("expected non-empty remote_sync_cursor after remote_ma sync, got %q err=%v", rmaLoaded.RemoteSyncCursor, err)
	}
	prevCursor := rmaLoaded.RemoteSyncCursor

	// Incremental cursor sync: add a new series upstream and re-scan.
	mockMA.AddSeries("up-lib-1", remotemountmock.MASeries{
		ID:           "up-ser-inc",
		Name:         "IncrementalSeries",
		RelativePath: "Upstream Shelf/IncrementalSeries",
		Books: []remotemountmock.MABook{
			{ID: "up-bk-inc-1", Name: "Ch01.cbz", Size: 512, NumberSort: 1, PageCount: 2, ActualPageCount: 2},
		},
	})
	incRun, err := scanMgr.StartLibrary(adminCtx, rmaLib.ID, "manual")
	if err != nil {
		t.Fatalf("incremental StartLibrary(rma): %v", err)
	}
	if done := waitContractScanRun(t, adminCtx, scanMgr, incRun.ID); done.Status != "success" {
		t.Fatalf("incremental scan status=%q error=%q", done.Status, done.Error)
	}
	rmaAfterInc, _ := store.LibraryBasic(adminCtx, rmaLib.ID)
	if rmaAfterInc.RemoteSyncCursor == prevCursor {
		t.Fatalf("expected remote_sync_cursor to advance from %q", prevCursor)
	}
	rmaSeriesBeforeFault, _, err := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{rmaLib.ID}, Unpaged: true})
	if err != nil || len(rmaSeriesBeforeFault) != 3 {
		t.Fatalf("expected 3 remote_ma series after incremental sync, got %d err=%v", len(rmaSeriesBeforeFault), err)
	}

	// Stage 2: Empty-root fault (UD-01) must refuse wipe on both remote_ma and suwayomi.
	if err := store.UpdateLibraryRemoteCursor(adminCtx, rmaLib.ID, ""); err != nil {
		t.Fatalf("clear cursor for full empty-root test: %v", err)
	}
	mockMA.SetEmptySnapshotFault("up-lib-1", true)
	mockSuw.SetEmptyCatalogFault(true)
	for _, libID := range []string{rmaLib.ID, suwLib.ID} {
		run, err := scanMgr.StartLibrary(adminCtx, libID, "manual")
		if err != nil {
			t.Fatalf("StartLibrary(%s) under empty fault: %v", libID, err)
		}
		done := waitContractScanRun(t, adminCtx, scanMgr, run.ID)
		if done.Status != "failed" {
			t.Fatalf("expected empty-root fault scan for %s to fail, got status=%q", libID, done.Status)
		}
	}
	rmaSeriesAfterFault, _, _ := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{rmaLib.ID}, Unpaged: true})
	suwSeriesAfterFault, _, _ := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{suwLib.ID}, Unpaged: true})
	if len(rmaSeriesAfterFault) != 3 || len(suwSeriesAfterFault) != 1 {
		t.Fatalf("UD-01 empty-root protection failed: rma=%d (want 3), suw=%d (want 1)", len(rmaSeriesAfterFault), len(suwSeriesAfterFault))
	}
	mockMA.SetEmptySnapshotFault("up-lib-1", false)
	mockSuw.SetEmptyCatalogFault(false)

	// Stage 3: Build 4-layer mixed Union [local, gdrive, remote_ma, suwayomi].
	unionLib, _, err := store.CreateUnionLibrary(adminCtx, "FourLayerMixedUnion", true, []string{
		localLib.ID, gdriveLib.ID, rmaLib.ID, suwLib.ID,
	})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(4-layer): %v", err)
	}
	unionSeriesList, _, err := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil {
		t.Fatalf("SeriesPage(union): %v", err)
	}
	seriesByName := make(map[string]database.Series, len(unionSeriesList))
	for _, sr := range unionSeriesList {
		seriesByName[sr.Name] = sr
	}
	sharedSeries := seriesByName["SharedManga"]
	virtSeries := seriesByName["VirtualOnlySeries"]
	suwSeries := seriesByName["WeeklyAdventure"]
	if sharedSeries.ID == "" || virtSeries.ID == "" || suwSeries.ID == "" {
		t.Fatalf("missing expected union series: got keys %+v", seriesByName)
	}

	sharedBooks, _, err := store.BooksPage(adminCtx, database.BookQuery{SeriesID: sharedSeries.ID, Unpaged: true})
	if err != nil || len(sharedBooks) != 1 {
		t.Fatalf("expected 1 merged book in SharedManga, got %d err=%v", len(sharedBooks), err)
	}
	sharedBook := sharedBooks[0]
	sharedSources, err := store.UnionBookSourcesByIDs(adminCtx, []string{sharedBook.ID})
	if err != nil || len(sharedSources[sharedBook.ID]) != 2 {
		t.Fatalf("expected SharedManga Vol01.cbz to have 2 union sources (local+remote_ma), got %+v err=%v", sharedSources[sharedBook.ID], err)
	}

	virtBooks, _, err := store.BooksPage(adminCtx, database.BookQuery{SeriesID: virtSeries.ID, Unpaged: true})
	if err != nil || len(virtBooks) != 2 {
		t.Fatalf("expected 2 books in VirtualOnlySeries, got %d err=%v", len(virtBooks), err)
	}
	var virtCBZ, virtEPUB database.Book
	for _, b := range virtBooks {
		if strings.HasSuffix(b.Name, ".epub") {
			virtEPUB = b
		} else {
			virtCBZ = b
		}
	}
	if virtCBZ.ID == "" || virtEPUB.ID == "" {
		t.Fatalf("expected Vol01.cbz and Vol02.epub in VirtualOnlySeries, got %+v", virtBooks)
	}

	suwBooks, _, err := store.BooksPage(adminCtx, database.BookQuery{SeriesID: suwSeries.ID, Unpaged: true})
	if err != nil || len(suwBooks) != 2 {
		t.Fatalf("expected 2 multi-scanlator chapters in WeeklyAdventure, got %d err=%v", len(suwBooks), err)
	}
	var suwColdCh database.Book
	for _, b := range suwBooks {
		if b.Size != 0 {
			t.Fatalf("suwayomi virtual chapter %q size=%d, want 0", b.Name, b.Size)
		}
		if strings.Contains(b.Name, "[ScanA]") {
			suwColdCh = b
		}
	}
	if suwColdCh.ID == "" {
		t.Fatalf("expected [ScanA] cold chapter in WeeklyAdventure, got %+v", suwBooks)
	}

	// Create restricted sub-account (AllLibraries=false, ONLY authorized on unionLib).
	subUser, err := store.CreateUser(adminCtx, database.CreateUserInput{
		Username:          "subreader",
		Password:          "SubReaderPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{unionLib.ID},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatalf("CreateUser subreader: %v", err)
	}

	// Stage 4: Shelf, series/book detail, and Komga book/sibling endpoints (admin + restricted sub-account).
	for _, actor := range []struct {
		name, pass, uid string
	}{
		{"admin", "ContractAdminPass123!", database.PrimaryAdminUserID},
		{"subreader", "SubReaderPass123!", subUser.ID},
	} {
		// Shelf series list
		rec := doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/api/v1/series?library_id="+unionLib.PublicID(), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET /api/v1/series status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		// Series rich detail -> virtual EPUB fileDownloadUrl must be empty even for restricted sub-account!
		rec = doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/admin/api/series/"+virtSeries.PublicID()+"/detail", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET series detail status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		serDet := decodeJSONMap(t, rec)
		for _, rawBk := range serDet["books"].([]any) {
			bm := rawBk.(map[string]any)
			if bm["id"] == virtEPUB.PublicID() && bm["fileDownloadUrl"] != "" {
				t.Fatalf("[%s] series detail virtual EPUB fileDownloadUrl=%q, want empty", actor.name, bm["fileDownloadUrl"])
			}
		}
		// Book rich detail
		rec = doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/admin/api/books/"+virtEPUB.PublicID()+"/detail", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET book detail status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		bkDet := decodeJSONMap(t, rec)
		if bkDet["fileDownloadUrl"] != "" {
			t.Fatalf("[%s] book detail virtual EPUB fileDownloadUrl=%q, want empty", actor.name, bkDet["fileDownloadUrl"])
		}
		// Komga /api/v1/series/{id}/books
		rec = doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/api/v1/series/"+virtSeries.PublicID()+"/books", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET komga series books status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		booksPage := decodeJSONMap(t, rec)
		for _, rawBk := range booksPage["content"].([]any) {
			bm := rawBk.(map[string]any)
			if bm["id"] == virtEPUB.PublicID() && bm["fileDownloadUrl"] != "" {
				t.Fatalf("[%s] komga series books virtual EPUB fileDownloadUrl=%q, want empty", actor.name, bm["fileDownloadUrl"])
			}
		}
		// Komga /api/v1/books/{id}
		rec = doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/api/v1/books/"+virtEPUB.PublicID(), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET komga book status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		if got := decodeJSONMap(t, rec)["fileDownloadUrl"]; got != "" {
			t.Fatalf("[%s] komgaBookByID virtual EPUB fileDownloadUrl=%q, want empty", actor.name, got)
		}
		// Komga /api/v1/books/{id}/next (sibling returning virtEPUB)
		rec = doBasicAuthReq(srv, actor.name, actor.pass, actor.uid, http.MethodGet, "/api/v1/books/"+virtCBZ.PublicID()+"/next", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] GET komga next sibling status=%d body=%s", actor.name, rec.Code, rec.Body.String())
		}
		if got := decodeJSONMap(t, rec)["fileDownloadUrl"]; got != "" {
			t.Fatalf("[%s] komgaBookSibling virtual EPUB fileDownloadUrl=%q, want empty", actor.name, got)
		}
	}

	// Stage 5: OPDS catalog + Kobo library/sync & HEAD/GET download (as restricted sub-account).
	for _, opdsPath := range []string{
		"/opds/v1.2/libraries/" + unionLib.PublicID(),
		"/opds/v1.2/series/" + virtSeries.PublicID(),
		"/opds/v1.2/books/" + virtEPUB.PublicID(),
	} {
		rec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID, http.MethodGet, opdsPath, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("subreader OPDS %s status=%d body=%s", opdsPath, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "/api/v1/books/"+virtEPUB.PublicID()+"/file") ||
			strings.Contains(rec.Body.String(), "/api/v1/books/"+virtCBZ.PublicID()+"/file") {
			t.Fatalf("subreader OPDS %s leaked whole-file acquisition link for virtual book: %s", opdsPath, rec.Body.String())
		}
	}

	// Create Kobo device + opt-in collection for restricted sub-account and exercise sync + HEAD + virtual EPUB 404.
	devRec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID, http.MethodPost, "/admin/api/me/kobo/devices", map[string]any{
		"name": "SubKobo",
	})
	if devRec.Code != http.StatusCreated {
		t.Fatalf("create subreader kobo device status=%d body=%s", devRec.Code, devRec.Body.String())
	}
	collRec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID, http.MethodPost, "/api/v1/collections", map[string]any{
		"name": "SubKoboSync", "seriesIds": []string{virtSeries.PublicID()},
	})
	if collRec.Code != http.StatusOK {
		t.Fatalf("create subreader collection status=%d body=%s", collRec.Code, collRec.Body.String())
	}
	collID, _ := decodeJSONMap(t, collRec)["id"].(string)
	if pRec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID, http.MethodPatch, "/api/v1/collections/"+collID, map[string]any{
		"koboSync": true,
	}); pRec.Code != http.StatusNoContent {
		t.Fatalf("enable collection koboSync status=%d body=%s", pRec.Code, pRec.Body.String())
	}
	syncURLStr, _ := decodeJSONMap(t, devRec)["syncUrl"].(string)
	syncURL, err := url.Parse(syncURLStr)
	if err != nil {
		t.Fatalf("parse kobo syncUrl %q: %v", syncURLStr, err)
	}
	koboBase := syncURL.Path

	koboSyncRec := doBasicAuthReq(srv, "", "", "", http.MethodGet, koboBase+"/v1/library/sync", nil)
	if koboSyncRec.Code != http.StatusOK {
		t.Fatalf("kobo library/sync status=%d body=%s", koboSyncRec.Code, koboSyncRec.Body.String())
	}
	virtCBZAlias := database.KoboAliasID("comic", virtCBZ.ID)
	virtEPUBAlias := database.KoboAliasID("comic", virtEPUB.ID)
	koboHeadCBZ := doBasicAuthReq(srv, "", "", "", http.MethodHead, koboBase+"/v1/books/"+virtCBZAlias+"/download", nil)
	if koboHeadCBZ.Code != http.StatusOK {
		t.Fatalf("kobo HEAD virtual CBZ status=%d", koboHeadCBZ.Code)
	}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		koboEpubRec := doBasicAuthReq(srv, "", "", "", method, koboBase+"/v1/books/"+virtEPUBAlias+"/download", nil)
		if koboEpubRec.Code != http.StatusNotFound {
			t.Fatalf("kobo %s virtual EPUB expected 404 (not 503 retry loop), got %d body=%s", method, koboEpubRec.Code, koboEpubRec.Body.String())
		}
	}

	// Stage 6: Cold cover ?defer=1&placeholder=1 returns fast 503 warming fallback (AT-07/§5.14)
	// with Cache-Control: private, no-store and zero page fetches.
	for _, ser := range []database.Series{virtSeries, suwSeries} {
		covRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
			http.MethodGet, "/api/v1/series/"+ser.PublicID()+"/thumbnail?defer=1&placeholder=1&u=admin", nil)
		if covRec.Code != http.StatusServiceUnavailable {
			t.Fatalf("cold defer thumbnail(%s) status=%d want 503 warming fast-fallback body=%s", ser.Name, covRec.Code, covRec.Body.String())
		}
		if cc := covRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("cold warming thumbnail(%s) Cache-Control=%q, want private, no-store", ser.Name, cc)
		}
	}

	// Hard zero-page-fetch assertion across all 6 armed stages!
	trap.AssertZeroPageFetches(t)

	// =========================================================================
	// PART 2: ARMED TRAP SELF-VERIFICATION
	// =========================================================================
	if _, readErr := archSvc.ReadPage(adminCtx, virtCBZ, 1); readErr == nil {
		t.Fatal("expected archSvc.ReadPage on virtual book while trap is armed to fail")
	}
	if len(trap.Violations()) == 0 {
		t.Fatal("expected armed RemotePageFetchTrapGuard to record violation on explicit ReadPage")
	}

	// =========================================================================
	// PART 3: DISARMED FULL END-TO-END VERIFICATION
	// =========================================================================
	trap.Disarm()
	trap.ResetCounts()

	// 1. remote_ma virtual book page read returns valid PNG.
	rmaPageRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+virtCBZ.PublicID()+"/pages/1", nil)
	if rmaPageRec.Code != http.StatusOK {
		t.Fatalf("GET remote_ma page 1 status=%d body=%s", rmaPageRec.Code, rmaPageRec.Body.String())
	}
	if _, err := png.Decode(bytes.NewReader(rmaPageRec.Body.Bytes())); err != nil {
		t.Fatalf("decode remote_ma page 1 PNG: %v", err)
	}

	// 2. Suwayomi cold chapter page read triggers lazy fetchChapterPages and returns valid PNG.
	suwPageRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+suwColdCh.PublicID()+"/pages/1", nil)
	if suwPageRec.Code != http.StatusOK {
		t.Fatalf("GET suwayomi cold page 1 status=%d body=%s", suwPageRec.Code, suwPageRec.Body.String())
	}
	if _, err := png.Decode(bytes.NewReader(suwPageRec.Body.Bytes())); err != nil {
		t.Fatalf("decode suwayomi page 1 PNG: %v", err)
	}
	if trap.FetchChapterPagesHits() == 0 {
		t.Fatal("expected lazy fetchChapterPages hit on first read of cold Suwayomi chapter")
	}

	// 3. E-Ink server offload (?eink=1&w=400&h=600&dither=atkinson16) on virtual remote book returns valid image.
	einkRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+virtCBZ.PublicID()+"/pages/1?eink=1&w=400&h=600&dither=atkinson16&u=admin", nil)
	if einkRec.Code != http.StatusOK {
		t.Fatalf("GET eink offload on virtual book status=%d body=%s", einkRec.Code, einkRec.Body.String())
	}
	if ops := einkRec.Header().Get("X-MA-Applied-Ops"); ops == "" || ops == "none" {
		t.Fatalf("expected active e-ink offload ops on virtual book, got X-MA-Applied-Ops=%q", ops)
	}
	if _, _, err := image.Decode(bytes.NewReader(einkRec.Body.Bytes())); err != nil {
		t.Fatalf("decode e-ink offloaded virtual page image: %v", err)
	}

	// 4. Mixed Union([local, remote_ma]) failover: delete local CBZ on disk -> seamless fallback to remote_ma!
	if err := os.Remove(localCBZPath); err != nil {
		t.Fatalf("remove local CBZ for failover test: %v", err)
	}
	hitsBeforeFailover := trap.PageFetchHits()
	failoverRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+sharedBook.PublicID()+"/pages/1", nil)
	if failoverRec.Code != http.StatusOK {
		t.Fatalf("mixed union failover read page 1 status=%d body=%s", failoverRec.Code, failoverRec.Body.String())
	}
	if _, err := png.Decode(bytes.NewReader(failoverRec.Body.Bytes())); err != nil {
		t.Fatalf("decode failover PNG: %v", err)
	}
	if trap.PageFetchHits() <= hitsBeforeFailover {
		t.Fatalf("expected union failover to fetch from remote_ma upstream (before=%d after=%d)", hitsBeforeFailover, trap.PageFetchHits())
	}

	// 5. Self-mount loop (X-MA-Instance-ID == local) & A <-> B mount-chain cycle (X-MA-Mount-Chain) -> 400!
	localInstID, err := store.InstanceIdentityID(adminCtx)
	if err != nil || localInstID == "" {
		t.Fatalf("InstanceIdentityID: %q err=%v", localInstID, err)
	}
	selfMock := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	selfMock.SetInstanceID(localInstID)
	selfTestRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
			"kind": "mangaalpha", "baseUrl": selfMock.URL(), "authMode": "none",
		})
	if selfTestRec.Code != http.StatusBadRequest || errorCode(t, selfTestRec) != "REMOTE_SELF_MOUNT_LOOP" {
		t.Fatalf("self-mount test = %d/%s, want 400/REMOTE_SELF_MOUNT_LOOP", selfTestRec.Code, selfTestRec.Body.String())
	}

	// A <-> B cycle via upstream rejecting X-MA-Mount-Chain containing localInstID
	mockMA.SetMountChainCheck(localInstID)
	cycleTargetsRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/admin/api/remote-accounts/"+maAcct.ID+"/targets", nil)
	if cycleTargetsRec.Code != http.StatusBadRequest || errorCode(t, cycleTargetsRec) != "REMOTE_MOUNT_CYCLE_DETECTED" {
		t.Fatalf("cycle targets = %d/%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED", cycleTargetsRec.Code, cycleTargetsRec.Body.String())
	}
	mockMA.SetMountChainCheck("")

	// Upstream export endpoint on our server also rejects incoming cycle header.
	reqCycle := httptest.NewRequest(http.MethodGet, "/api/v1/mount/libraries", nil)
	reqCycle.SetBasicAuth("admin", "ContractAdminPass123!")
	reqCycle.Header.Set(HeaderMAMountChain, localInstID)
	recCycle := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCycle, reqCycle)
	if recCycle.Code != http.StatusBadRequest || errorCode(t, recCycle) != "REMOTE_MOUNT_CYCLE_DETECTED" {
		t.Fatalf("GET /api/v1/mount/libraries with self chain = %d/%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED", recCycle.Code, recCycle.Body.String())
	}

	// 6. Cross-origin 302 redirect on media endpoint strips Authorization / X-API-Key / Cookie!
	// Use IncrementalSeries's untouched book so range-cache prefetch from page 1 never masks the 302.
	incSeries := seriesByName["IncrementalSeries"]
	if incSeries.ID == "" {
		t.Fatal("missing IncrementalSeries in union")
	}
	incBooks, _, err := store.BooksPage(adminCtx, database.BookQuery{SeriesID: incSeries.ID, Unpaged: true})
	if err != nil || len(incBooks) != 1 {
		t.Fatalf("IncrementalSeries books = %+v err=%v", incBooks, err)
	}
	mockMA.SetOffOriginPageRedirect(true)
	page2Rec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+incBooks[0].PublicID()+"/pages/1", nil)
	if page2Rec.Code != http.StatusOK {
		t.Fatalf("GET off-origin 302 page 1 status=%d body=%s", page2Rec.Code, page2Rec.Body.String())
	}
	if _, err := png.Decode(bytes.NewReader(page2Rec.Body.Bytes())); err != nil {
		t.Fatalf("decode off-origin 302 page 1 PNG: %v", err)
	}
	offHeaders := mockMA.OffOriginReceivedHeaders()
	if len(offHeaders) == 0 {
		t.Fatal("expected companion off-origin media server to receive redirected page request")
	}
	for i, h := range offHeaders {
		if h.Get("Authorization") != "" || h.Get("X-API-Key") != "" || h.Get("Cookie") != "" {
			t.Fatalf("off-origin redirect[%d] leaked credentials: Authorization=%q X-API-Key=%q Cookie=%q",
				i, h.Get("Authorization"), h.Get("X-API-Key"), h.Get("Cookie"))
		}
	}
	mockMA.SetOffOriginPageRedirect(false)

	// 7. GET /admin/api/remote-accounts/{id}/targets returns targets for both MA and Suwayomi.
	maTargetsRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/admin/api/remote-accounts/"+maAcct.ID+"/targets", nil)
	if maTargetsRec.Code != http.StatusOK {
		t.Fatalf("GET MA targets status=%d body=%s", maTargetsRec.Code, maTargetsRec.Body.String())
	}
	var maTargetsPayload struct {
		Targets []remotemount.RemoteTarget `json:"targets"`
	}
	if err := json.Unmarshal(maTargetsRec.Body.Bytes(), &maTargetsPayload); err != nil {
		t.Fatalf("decode MA targets: %v", err)
	}
	if len(maTargetsPayload.Targets) != 1 || maTargetsPayload.Targets[0].ID != "up-lib-1" {
		t.Fatalf("unexpected MA targets: %+v", maTargetsPayload.Targets)
	}

	suwTargetsRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/admin/api/remote-accounts/"+suwAcct.ID+"/targets", nil)
	if suwTargetsRec.Code != http.StatusOK {
		t.Fatalf("GET Suwayomi targets status=%d body=%s", suwTargetsRec.Code, suwTargetsRec.Body.String())
	}
	var suwTargetsPayload struct {
		Targets []remotemount.RemoteTarget `json:"targets"`
	}
	if err := json.Unmarshal(suwTargetsRec.Body.Bytes(), &suwTargetsPayload); err != nil {
		t.Fatalf("decode Suwayomi targets: %v", err)
	}
	if len(suwTargetsPayload.Targets) < 2 || suwTargetsPayload.Targets[0].ID != "all" || suwTargetsPayload.Targets[1].ID != "category:1" {
		t.Fatalf("unexpected Suwayomi targets: %+v", suwTargetsPayload.Targets)
	}

	// 8. Admin progress pushback (PushProgress=true) pushes to upstream MA; restricted sub-account does NOT!
	subProgRec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID,
		http.MethodPatch, "/api/v1/books/"+sharedBook.PublicID()+"/read-progress", map[string]any{"page": 1, "completed": false})
	if subProgRec.Code != http.StatusNoContent {
		t.Fatalf("subreader PATCH read-progress status=%d body=%s", subProgRec.Code, subProgRec.Body.String())
	}
	time.Sleep(100 * time.Millisecond)
	if pushes := mockMA.ProgressPushes(); len(pushes) != 0 {
		t.Fatalf("non-admin subreader must NOT push reading progress upstream, got %+v", pushes)
	}

	admProgRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPatch, "/api/v1/books/"+sharedBook.PublicID()+"/read-progress", map[string]any{"page": 2, "completed": true})
	if admProgRec.Code != http.StatusNoContent {
		t.Fatalf("admin PATCH read-progress status=%d body=%s", admProgRec.Code, admProgRec.Body.String())
	}
	pushDeadline := time.Now().Add(3 * time.Second)
	for len(mockMA.ProgressPushes()) == 0 && time.Now().Before(pushDeadline) {
		time.Sleep(20 * time.Millisecond)
	}
	pushes := mockMA.ProgressPushes()
	if len(pushes) == 0 || pushes[len(pushes)-1].BookID != "up-bk-shared-1" || !pushes[len(pushes)-1].Completed {
		t.Fatalf("expected admin progress push to up-bk-shared-1 completed=true, got %+v", pushes)
	}

	// 9. Lifecycle hygiene: Start + Close exits in < 1s with zero goroutine leak.
	thumbSvc.Close()
	bgCtx, bgCancel := context.WithCancel(ctx)
	defer bgCancel()
	beforeG := runtime.NumGoroutine()
	remoteMountMgr.Start(bgCtx)
	time.Sleep(80 * time.Millisecond)

	closeStart := time.Now()
	if err := remoteMountMgr.Close(); err != nil {
		t.Fatalf("remoteMountMgr.Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= time.Second {
		t.Fatalf("remoteMountMgr.Close took %v, want < 1s", elapsed)
	}
	// Give runtime/httptest transport idle goroutines a brief moment to unwind.
	leakDeadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > beforeG+4 && time.Now().Before(leakDeadline) {
		runtime.Gosched()
		time.Sleep(15 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > beforeG+4 {
		t.Fatalf("goroutine leak after remoteMountMgr.Close: before=%d after=%d", beforeG, afterG)
	}
}

// TestAdminRemoteAccountP2URLValidationAndSubpathPinning verifies P2-3 URL hygiene
// (rejecting query/fragment/whitespace/control chars and trailing-slash normalization)
// and exact-URL matching before updating existing remote_instance_id.
func TestAdminRemoteAccountP2URLValidationAndSubpathPinning(t *testing.T) {
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/inst-a/api/v1/instance-identity":
			w.Header().Set(HeaderMAInstanceID, "11111111-1111-4111-8111-111111111111")
			writeJSON(w, http.StatusOK, map[string]any{"instanceId": "11111111-1111-4111-8111-111111111111", "product": "MangaAlpha", "mountProtocol": 1})
		case "/inst-b/api/v1/instance-identity":
			w.Header().Set(HeaderMAInstanceID, "22222222-2222-4222-8222-222222222222")
			writeJSON(w, http.StatusOK, map[string]any{"instanceId": "22222222-2222-4222-8222-222222222222", "product": "MangaAlpha", "mountProtocol": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	// 1. Reject query, fragment, trailing ?/#, whitespace, and control chars on create AND test.
	badURLs := []string{
		upstream.URL + "/inst-a?foo=1",
		upstream.URL + "/inst-a?",
		upstream.URL + "/inst-a#frag",
		upstream.URL + "/inst-a#",
		upstream.URL + "/inst a",
		upstream.URL + "/inst-a\n",
		upstream.URL + "/inst-a\x00",
	}
	for _, rawURL := range badURLs {
		recCreate := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
			"name": "BadURL", "kind": "mangaalpha", "baseUrl": rawURL, "authMode": "none",
		})
		if recCreate.Code != http.StatusBadRequest || errorCode(t, recCreate) != "INVALID_REMOTE_ACCOUNT" {
			t.Fatalf("create bad baseUrl %q: got %d/%s, want 400/INVALID_REMOTE_ACCOUNT", rawURL, recCreate.Code, recCreate.Body.String())
		}
		recTest := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
			"kind": "mangaalpha", "baseUrl": rawURL, "authMode": "none",
		})
		if recTest.Code != http.StatusBadRequest || errorCode(t, recTest) != "INVALID_REMOTE_ACCOUNT" {
			t.Fatalf("test bad baseUrl %q: got %d/%s, want 400/INVALID_REMOTE_ACCOUNT", rawURL, recTest.Code, recTest.Body.String())
		}
	}

	// 2. Trailing slashes on path are normalized cleanly on create.
	createRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":             "InstA",
		"kind":             "mangaalpha",
		"baseUrl":          upstream.URL + "/inst-a///",
		"authMode":         "none",
		"remoteInstanceId": "11111111-1111-4111-8111-111111111111",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create InstA status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var acct database.RemoteAccount
	if err := json.Unmarshal(createRec.Body.Bytes(), &acct); err != nil {
		t.Fatalf("decode InstA: %v", err)
	}
	if acct.BaseURL != upstream.URL+"/inst-a" {
		t.Fatalf("normalized baseUrl=%q, want %q", acct.BaseURL, upstream.URL+"/inst-a")
	}

	// 3. Testing a DIFFERENT subpath on the same origin must NOT overwrite acct.RemoteInstanceID!
	probeBRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"id":       acct.ID,
		"kind":     "mangaalpha",
		"baseUrl":  upstream.URL + "/inst-b",
		"authMode": "none",
	})
	if probeBRec.Code != http.StatusOK {
		t.Fatalf("probe /inst-b status=%d body=%s", probeBRec.Code, probeBRec.Body.String())
	}
	reloaded, err := store.RemoteAccount(ctx, acct.ID)
	if err != nil {
		t.Fatalf("reload InstA: %v", err)
	}
	if reloaded.RemoteInstanceID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("testing different subpath on same origin overwrote remoteInstanceId to %q", reloaded.RemoteInstanceID)
	}
}

// TestArchiveErrorForBookModelSuppressesVirtualEPUBDownloadURL verifies P2-1:
// 422 EPUB archive errors never emit fileDownloadUrl for virtual remote books,
// while physical EPUB books continue emitting their public /file download URL.
func TestArchiveErrorForBookModelSuppressesVirtualEPUBDownloadURL(t *testing.T) {
	srv, store, _ := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha,
		BaseURL: "http://10.0.0.5:25600", AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	rmLib := database.Library{
		ID: "lib-rm-err", ShortID: "000000000RME1", Name: "RM Err",
		ProviderType: database.ProviderRemoteMA, RootCID: "remotema:" + maAcct.ID + ":lib1",
		RemoteAccountID: maAcct.ID, RemoteTargetID: "lib1", Enabled: true,
	}
	locLib := database.Library{
		ID: "lib-loc-err", ShortID: "000000000LCE1", Name: "Loc Err",
		ProviderType: database.ProviderLocal, RootCID: "local:" + t.TempDir(), RootPath: t.TempDir(), Enabled: true,
	}
	for _, lib := range []database.Library{rmLib, locLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	virtBook := database.Book{ID: "bk-virt-e", ShortID: "000000000BVE1", LibraryID: rmLib.ID, Name: "Reflow.epub"}
	physBook := database.Book{ID: "bk-phys-e", ShortID: "000000000BPE1", LibraryID: locLib.ID, Name: "Reflow.epub"}

	for _, epubErr := range []error{archive.ErrEPUBReflowUnsupported, archive.ErrEPUBDRMUnsupported, archive.ErrInvalidEPUB} {
		recVirt := httptest.NewRecorder()
		srv.archiveErrorForBookModel(ctx, recVirt, virtBook, epubErr)
		if recVirt.Code != http.StatusUnprocessableEntity {
			t.Fatalf("virtual EPUB error %v status=%d, want 422", epubErr, recVirt.Code)
		}
		if _, hasURL := decodeJSONMap(t, recVirt)["fileDownloadUrl"]; hasURL {
			t.Fatalf("virtual EPUB error %v must omit fileDownloadUrl: %s", epubErr, recVirt.Body.String())
		}

		recPhys := httptest.NewRecorder()
		srv.archiveErrorForBookModel(ctx, recPhys, physBook, epubErr)
		if recPhys.Code != http.StatusUnprocessableEntity {
			t.Fatalf("physical EPUB error %v status=%d, want 422", epubErr, recPhys.Code)
		}
		wantURL := fmt.Sprintf("/api/v1/books/%s/file", physBook.ShortID)
		if got := decodeJSONMap(t, recPhys)["fileDownloadUrl"]; got != wantURL {
			t.Fatalf("physical EPUB error %v fileDownloadUrl=%q, want %q", epubErr, got, wantURL)
		}
	}
}
