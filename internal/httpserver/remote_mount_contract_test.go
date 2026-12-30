package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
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
		return archive.VirtualPageContent{}, mapContractRemoteErr(err)
	}
	return archive.VirtualPageContent{Data: data.Data, MediaType: data.MediaType, FileName: data.FileName}, nil
}

func (a *contractArchiveAdapter) UnlockVirtualBook(ctx context.Context, lib database.Library, book database.Book, password string) (int, error) {
	n, err := a.mgr.UnlockVirtualBook(ctx, lib, book, password)
	if err != nil {
		return 0, mapContractRemoteErr(err)
	}
	return n, nil
}

func (a *contractArchiveAdapter) OpenVirtualBookStream(ctx context.Context, lib database.Library, book database.Book) (archive.VirtualBookStream, error) {
	stream, err := a.mgr.OpenVirtualBookStream(ctx, lib, book)
	if err != nil {
		return archive.VirtualBookStream{}, mapContractRemoteErr(err)
	}
	return archive.VirtualBookStream{
		Body:        stream.Body,
		ContentType: stream.ContentType,
		FileName:    stream.FileName,
		Size:        stream.Size,
		ModTime:     stream.ModTime,
	}, nil
}

func mapContractRemoteErr(err error) error {
	switch {
	case errors.Is(err, remotemount.ErrUpstreamPasswordRequired):
		return archive.ErrArchivePasswordRequired
	case errors.Is(err, remotemount.ErrUpstreamPasswordInvalid):
		return archive.ErrArchivePasswordInvalid
	case errors.Is(err, remotemount.ErrUpstreamEPUBUnsupported):
		return archive.ErrEPUBDRMUnsupported
	case errors.Is(err, remotemount.ErrUpstreamUnlockUnsupported):
		return archive.ErrVirtualUnlockUnsupported
	default:
		return err
	}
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
		remotemount.WithUnlockRateLimit(10),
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
		RatePerSecond: 30,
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

	// Stage 3: Verify virtual sources are 100% rejected from Union, and build pure-physical Union [local, gdrive].
	for _, badMembers := range [][]string{
		{localLib.ID, gdriveLib.ID, rmaLib.ID, suwLib.ID},
		{localLib.ID, rmaLib.ID},
		{suwLib.ID},
	} {
		if _, _, err := store.CreateUnionLibrary(adminCtx, "RejectedVirtUnion", true, badMembers); !errors.Is(err, database.ErrUnionVirtualMember) {
			t.Fatalf("CreateUnionLibrary(%v) = %v, want ErrUnionVirtualMember", badMembers, err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(adminCtx, "PhysicalOnlyUnion", true, []string{
		localLib.ID, gdriveLib.ID,
	})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(phys): %v", err)
	}

	rmaSeriesList, _, err := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{rmaLib.ID}, Unpaged: true})
	if err != nil {
		t.Fatalf("SeriesPage(rma): %v", err)
	}
	rmaByName := make(map[string]database.Series, len(rmaSeriesList))
	for _, sr := range rmaSeriesList {
		rmaByName[sr.Name] = sr
	}
	virtSeries := rmaByName["VirtualOnlySeries"]
	incSeries := rmaByName["IncrementalSeries"]
	if virtSeries.ID == "" || incSeries.ID == "" {
		t.Fatalf("missing expected remote_ma series: got keys %+v", rmaByName)
	}

	suwSeriesList, _, err := store.SeriesPage(adminCtx, database.SeriesQuery{LibraryIDs: []string{suwLib.ID}, Unpaged: true})
	if err != nil || len(suwSeriesList) != 1 {
		t.Fatalf("SeriesPage(suw) = %+v err=%v", suwSeriesList, err)
	}
	suwSeries := suwSeriesList[0]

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

	// Create restricted sub-account (unionLib + suwLib) and AllLibraries=true sub-account.
	// Neither sub-account may EVER see admin-only remote_ma; both CAN see suwayomi!
	subUser, err := store.CreateUser(adminCtx, database.CreateUserInput{
		Username:          "subreader",
		Password:          "SubReaderPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{unionLib.ID, suwLib.ID},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatalf("CreateUser subreader: %v", err)
	}
	subAllUser, err := store.CreateUser(adminCtx, database.CreateUserInput{
		Username:     "suball",
		Password:     "SubAllPass123!",
		AllLibraries: true,
		AllowNSFW:    true,
	})
	if err != nil {
		t.Fatalf("CreateUser suball: %v", err)
	}

	// Stage 4: Shelf, detail, HEAD /file (0 upstream fetches), and R3-4 admin-only remote_ma isolation!
	for _, sub := range []struct{ name, pass, uid string }{
		{"subreader", "SubReaderPass123!", subUser.ID},
		{"suball", "SubAllPass123!", subAllUser.ID},
	} {
		// Direct remote_ma series/books/OPDS MUST be hidden (404 / empty) from sub-accounts!
		if rec := doBasicAuthReq(srv, sub.name, sub.pass, sub.uid, http.MethodGet, "/api/v1/series?library_id="+rmaLib.PublicID(), nil); rec.Code != http.StatusOK || decodeJSONMap(t, rec)["totalElements"].(float64) != 0 {
			t.Fatalf("[%s] remote_ma series query leaked rows: status=%d body=%s", sub.name, rec.Code, rec.Body.String())
		}
		if rec := doBasicAuthReq(srv, sub.name, sub.pass, sub.uid, http.MethodGet, "/api/v1/books/"+virtCBZ.PublicID(), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("[%s] GET remote_ma book = %d, want 404", sub.name, rec.Code)
		}
		if rec := doBasicAuthReq(srv, sub.name, sub.pass, sub.uid, http.MethodGet, "/opds/v1.2/series/"+virtSeries.PublicID(), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("[%s] OPDS remote_ma series = %d, want 404", sub.name, rec.Code)
		}
		// Suwayomi series MUST remain accessible to sub-accounts!
		if rec := doBasicAuthReq(srv, sub.name, sub.pass, sub.uid, http.MethodGet, "/api/v1/series?library_id="+suwLib.PublicID(), nil); rec.Code != http.StatusOK || decodeJSONMap(t, rec)["totalElements"].(float64) != 1 {
			t.Fatalf("[%s] suwayomi series query = %d body=%s, want 1", sub.name, rec.Code, rec.Body.String())
		}
	}

	// Admin shelf, detail, Komga endpoints, and HEAD /file on virtual books (armed -> 0 upstream fetches!).
	for _, bk := range []database.Book{virtCBZ, virtEPUB, suwColdCh} {
		headRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID, http.MethodHead, "/api/v1/books/"+bk.PublicID()+"/file", nil)
		if headRec.Code != http.StatusOK {
			t.Fatalf("HEAD /file(%s) = %d body=%s, want 200", bk.Name, headRec.Code, headRec.Body.String())
		}
	}
	if mockMA.FileFetchCount("up-bk-virt-cbz") != 0 || mockMA.FileFetchCount("up-bk-virt-epub") != 0 {
		t.Fatalf("HEAD /file triggered upstream file fetch: cbz=%d epub=%d", mockMA.FileFetchCount("up-bk-virt-cbz"), mockMA.FileFetchCount("up-bk-virt-epub"))
	}
	for _, ep := range []string{
		"/api/v1/series?library_id=" + rmaLib.PublicID(),
		"/admin/api/series/" + virtSeries.PublicID() + "/detail",
		"/admin/api/books/" + virtEPUB.PublicID() + "/detail",
		"/api/v1/series/" + virtSeries.PublicID() + "/books",
		"/api/v1/books/" + virtEPUB.PublicID(),
		"/api/v1/books/" + virtCBZ.PublicID() + "/next",
	} {
		rec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID, http.MethodGet, ep, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin GET %s status=%d body=%s", ep, rec.Code, rec.Body.String())
		}
	}

	// Stage 5: OPDS catalog + Kobo library/sync & HEAD/GET download.
	for _, opdsPath := range []string{
		"/opds/v1.2/libraries/" + unionLib.PublicID(),
		"/opds/v1.2/series/" + suwSeries.PublicID(),
		"/opds/v1.2/books/" + suwColdCh.PublicID(),
	} {
		rec := doBasicAuthReq(srv, "subreader", "SubReaderPass123!", subUser.ID, http.MethodGet, opdsPath, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("subreader OPDS %s status=%d body=%s", opdsPath, rec.Code, rec.Body.String())
		}
	}

	// Create Kobo device + opt-in collection for admin on remote_ma (virtual CBZ + virtual EPUB).
	devRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID, http.MethodPost, "/admin/api/me/kobo/devices", map[string]any{
		"name": "AdminKobo",
	})
	if devRec.Code != http.StatusCreated {
		t.Fatalf("create admin kobo device status=%d body=%s", devRec.Code, devRec.Body.String())
	}
	collRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID, http.MethodPost, "/api/v1/collections", map[string]any{
		"name": "AdminKoboSync", "seriesIds": []string{virtSeries.PublicID()},
	})
	if collRec.Code != http.StatusOK {
		t.Fatalf("create admin collection status=%d body=%s", collRec.Code, collRec.Body.String())
	}
	collID, _ := decodeJSONMap(t, collRec)["id"].(string)
	if pRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID, http.MethodPatch, "/api/v1/collections/"+collID, map[string]any{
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

	// 4. R3-7 GET /api/v1/books/{id}/file streams remote_ma pass-through and suwayomi valid .cbz.
	wantRMAFile := []byte("PK\x03\x04remote-ma-stream-payload")
	mockMA.SetBookFile("up-bk-virt-cbz", "application/zip", wantRMAFile)
	rmaFileRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+virtCBZ.PublicID()+"/file", nil)
	if rmaFileRec.Code != http.StatusOK || !bytes.Equal(rmaFileRec.Body.Bytes(), wantRMAFile) {
		t.Fatalf("GET remote_ma /file = %d len=%d, want 200 len=%d", rmaFileRec.Code, rmaFileRec.Body.Len(), len(wantRMAFile))
	}
	suwFileRec := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodGet, "/api/v1/books/"+suwColdCh.PublicID()+"/file", nil)
	if suwFileRec.Code != http.StatusOK {
		t.Fatalf("GET suwayomi /file = %d body=%s, want 200", suwFileRec.Code, suwFileRec.Body.String())
	}
	suwZR, zErr := zip.NewReader(bytes.NewReader(suwFileRec.Body.Bytes()), int64(suwFileRec.Body.Len()))
	if zErr != nil || len(suwZR.File) != 2 {
		t.Fatalf("GET suwayomi /file did not stream valid 2-page CBZ: err=%v files=%d", zErr, len(suwZR.File))
	}

	// 4b. R3-2 POST /api/v1/books/{id}/unlock proxies password to upstream remote_ma with 0 local archive_passwords writes.
	mockMA.SetBookPassword("up-bk-virt-cbz", "pw-secret-99", 5)
	wrongUnlock := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPost, "/api/v1/books/"+virtCBZ.PublicID()+"/unlock", map[string]any{"password": "wrong"})
	if wrongUnlock.Code != http.StatusUnprocessableEntity || errorCode(t, wrongUnlock) != "ARCHIVE_PASSWORD_INVALID" {
		t.Fatalf("wrong unlock = %d %s, want 422 ARCHIVE_PASSWORD_INVALID", wrongUnlock.Code, wrongUnlock.Body.String())
	}
	okUnlock := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPost, "/api/v1/books/"+virtCBZ.PublicID()+"/unlock", map[string]any{"password": "pw-secret-99"})
	if okUnlock.Code != http.StatusOK || decodeJSONMap(t, okUnlock)["pageCount"].(float64) != 5 {
		t.Fatalf("valid unlock = %d %s, want 200 pageCount=5", okUnlock.Code, okUnlock.Body.String())
	}
	var localPWCount int
	if err := store.DB().QueryRowContext(adminCtx, `SELECT count(*) FROM archive_passwords`).Scan(&localPWCount); err != nil || localPWCount != 0 {
		t.Fatalf("downstream archive_passwords count = %d (err=%v), want 0", localPWCount, err)
	}
	suwUnlock := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPost, "/api/v1/books/"+suwColdCh.PublicID()+"/unlock", map[string]any{"password": "any"})
	if suwUnlock.Code != http.StatusBadRequest || errorCode(t, suwUnlock) != "VIRTUAL_UNLOCK_UNSUPPORTED" {
		t.Fatalf("suwayomi unlock = %d %s, want 400 VIRTUAL_UNLOCK_UNSUPPORTED", suwUnlock.Code, suwUnlock.Body.String())
	}
	epubUnlock := doBasicAuthReq(srv, "admin", "ContractAdminPass123!", database.PrimaryAdminUserID,
		http.MethodPost, "/api/v1/books/"+virtEPUB.PublicID()+"/unlock", map[string]any{"password": "any"})
	if epubUnlock.Code != http.StatusUnprocessableEntity || errorCode(t, epubUnlock) != "EPUB_DRM_UNSUPPORTED" {
		t.Fatalf("remote_ma EPUB unlock = %d %s, want 422 EPUB_DRM_UNSUPPORTED", epubUnlock.Code, epubUnlock.Body.String())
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

	// 8. Lifecycle hygiene: Start + Close exits in < 1s with zero goroutine leak.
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

// TestArchiveErrorForBookModelEmitsPublicEPUBDownloadURL verifies 422 EPUB archive errors
// emit public /file download URLs for both virtual (R3-7 restored) and physical EPUB books.
func TestArchiveErrorForBookModelEmitsPublicEPUBDownloadURL(t *testing.T) {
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
		for _, bk := range []database.Book{virtBook, physBook} {
			rec := httptest.NewRecorder()
			srv.archiveErrorForBookModel(ctx, rec, bk, epubErr)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("EPUB error %v (%s) status=%d, want 422", epubErr, bk.ID, rec.Code)
			}
			wantURL := fmt.Sprintf("/api/v1/books/%s/file", bk.ShortID)
			if got := decodeJSONMap(t, rec)["fileDownloadUrl"]; got != wantURL {
				t.Fatalf("EPUB error %v (%s) fileDownloadUrl=%q, want %q", epubErr, bk.ID, got, wantURL)
			}
		}
	}
}

// TestDualRealServersNSFWConsistencyZeroUpstreamPageProgressAndMutualUnionCycle exercises two real
// in-process httpserver.Server instances wired end-to-end (real SQLite, archive, thumbnail, remotemount):
//  1. Upstream admin has users.show_nsfw=0 (allow_nsfw=1) and exports an NSFW series -> downstream
//     fetches cover (200), /pages (200), /pages/1 (200 valid PNG), and pushes read progress (204),
//     while upstream users.show_nsfw stays 0 and upstream book_page_progress stays 0 rows;
//     downstream /pages/99 returns 404 NOT_FOUND; non-AllowNSFW upstream user still gets 404.
//  2. Mutual A(Union->B) <-> B(Union->A) read-page immediately returns 400 REMOTE_MOUNT_CYCLE_DETECTED
//     with zero deadlock via multi-hop X-MA-Mount-Chain passthrough.
func TestDualRealServersNSFWConsistencyZeroUpstreamPageProgressAndMutualUnionCycle(t *testing.T) {
	ctx := t.Context()

	type realNode struct {
		dir      string
		store    *database.Store
		cacheMgr *cache.Manager
		rmMgr    *remotemount.Manager
		archSvc  *archive.Service
		thumbs   *thumbnail.Service
		srv      *Server
		ts       *httptest.Server
		adminKey string
	}
	newNode := func(name string) *realNode {
		t.Helper()
		dir := t.TempDir()
		store, err := database.Open(filepath.Join(dir, name+".db"))
		if err != nil {
			t.Fatalf("open %s db: %v", name, err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
			t.Fatalf("claim %s admin: %v", name, err)
		}
		if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
			t.Fatalf("enable allow_downstream_mount on %s: %v", name, err)
		}
		adminKey, _, err := store.CreateAPIKey(ctx, name+"-key")
		if err != nil {
			t.Fatalf("create %s api key: %v", name, err)
		}
		cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatalf("cache %s: %v", name, err)
		}
		t.Cleanup(func() { _ = cacheMgr.Close() })
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		rmMgr := remotemount.New(store, cacheMgr, logger, remotemount.WithAllowLoopbackForTest(true))
		t.Cleanup(func() { _ = rmMgr.Close() })
		scanMgr := scanner.New(store, nil, logger)
		scanMgr.SetRemoteMountSyncer(rmMgr)
		t.Cleanup(scanMgr.Close)
		archSvc := archive.NewService(store, nil, cacheMgr, logger).WithVirtualMediaProvider(&contractArchiveAdapter{mgr: rmMgr})
		t.Cleanup(archSvc.Close)
		thumbs, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
		if err != nil {
			t.Fatalf("thumbs %s: %v", name, err)
		}
		thumbs.WithVirtualCoverFetcher(&contractThumbAdapter{mgr: rmMgr})
		t.Cleanup(thumbs.Close)
		srv := New(store, nil, scanMgr, cacheMgr, archSvc, thumbs, nil, nil, RuntimeInfo{DataDir: dir}, logger).WithRemoteMount(rmMgr)
		srv.remoteMountAllowLoopbackForTest = true
		t.Cleanup(srv.Close)
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		return &realNode{
			dir: dir, store: store, cacheMgr: cacheMgr, rmMgr: rmMgr,
			archSvc: archSvc, thumbs: thumbs, srv: srv, ts: ts, adminKey: adminKey,
		}
	}

	nodeA := newNode("nodeA")
	nodeB := newNode("nodeB")

	// Seed a real physical CBZ + NSFW series on Server B; ensure Server B's admin has show_nsfw=0 in DB!
	if _, err := nodeB.store.DB().ExecContext(ctx, `UPDATE users SET allow_nsfw=1, show_nsfw=0 WHERE id='admin'`); err != nil {
		t.Fatal(err)
	}
	bRoot := filepath.Join(nodeB.dir, "phys-b")
	writeContractCBZ(t, filepath.Join(bRoot, "SecretNSFW", "Vol01.cbz"), 0x5A)
	bLib := database.Library{
		ID: "lib_b_phys", Name: "BPhys", ProviderType: database.ProviderLocal,
		RootCID: "local:" + bRoot, RootPath: bRoot, Enabled: true,
	}
	if err := nodeB.store.UpsertLibrary(ctx, bLib); err != nil {
		t.Fatal(err)
	}
	bScanRun, err := nodeB.srv.scanner.StartLibrary(ctx, bLib.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if fin := waitContractScanRun(t, ctx, nodeB.srv.scanner, bScanRun.ID); fin.Status != "success" {
		t.Fatalf("nodeB scan status=%s err=%s", fin.Status, fin.Error)
	}
	var bSeriesID, bBookID string
	if err := nodeB.store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, bLib.ID).Scan(&bSeriesID); err != nil {
		t.Fatal(err)
	}
	if err := nodeB.store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE series_id=?`, bSeriesID).Scan(&bBookID); err != nil {
		t.Fatal(err)
	}
	// Mark series NSFW and generate a real thumbnail on Server B.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := nodeB.store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES(?,'NSFW Secret Series',1,?)
ON CONFLICT(series_id) DO UPDATE SET title=excluded.title,is_nsfw=1`, bSeriesID, now); err != nil {
		t.Fatal(err)
	}
	bBookModel, err := nodeB.store.BookByID(database.WithUserScope(ctx, database.UserScope{
		UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	}), bBookID)
	if err != nil {
		t.Fatal(err)
	}
	if err := nodeB.thumbs.GenerateWithOptions(ctx, bBookModel, remotemountmock.MakeValidPNG(64, 96, 0x33), true); err != nil {
		t.Fatalf("generate nodeB cover: %v", err)
	}
	bLibFresh, err := nodeB.store.LibraryBasic(ctx, bLib.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Node A mounts Node B via remote_ma and enables show_nsfw=1 for admin A.
	if _, err := nodeA.store.DB().ExecContext(ctx, `UPDATE users SET allow_nsfw=1, show_nsfw=1 WHERE id='admin'`); err != nil {
		t.Fatal(err)
	}
	acctAtoB, err := nodeA.store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MountB", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: nodeB.ts.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: nodeB.adminKey,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	libAfromB := database.Library{
		ID: "lib_a_from_b", Name: "FromB", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acctAtoB.ID, RemoteTargetID: bLibFresh.PublicID(),
		RootCID: "remotema:" + acctAtoB.ID + ":" + bLibFresh.PublicID(), Enabled: true,
	}
	if err := nodeA.store.UpsertLibrary(ctx, libAfromB); err != nil {
		t.Fatal(err)
	}
	if counts, err := nodeA.rmMgr.SyncLibrary(ctx, libAfromB); err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("nodeA SyncLibrary(from nodeB) = %+v err=%v", counts, err)
	}

	var aSeriesShort, aBookShort string
	if err := nodeA.store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE library_id=?`, libAfromB.ID).Scan(&aSeriesShort); err != nil {
		t.Fatal(err)
	}
	if err := nodeA.store.DB().QueryRowContext(ctx, `SELECT short_id FROM books WHERE library_id=?`, libAfromB.ID).Scan(&aBookShort); err != nil {
		t.Fatal(err)
	}

	// 1a. Downstream fetches NSFW series cover -> 200 OK image/* (even though nodeB admin has show_nsfw=0!).
	covRec := doMountAPIReq(nodeA.srv, http.MethodGet, "/api/v1/series/"+aSeriesShort+"/thumbnail", nodeA.adminKey, nil)
	if covRec.Code != http.StatusOK || !strings.HasPrefix(covRec.Header().Get("Content-Type"), "image/") {
		t.Fatalf("nodeA NSFW series cover = %d ct=%q body=%s", covRec.Code, covRec.Header().Get("Content-Type"), covRec.Body.String())
	}

	// 1b. Downstream lists pages -> 200 OK (1 page).
	pagesRec := doMountAPIReq(nodeA.srv, http.MethodGet, "/api/v1/books/"+aBookShort+"/pages", nodeA.adminKey, nil)
	if pagesRec.Code != http.StatusOK {
		t.Fatalf("nodeA /pages = %d body=%s", pagesRec.Code, pagesRec.Body.String())
	}

	// 1c. Downstream reads page 1 -> 200 OK valid PNG.
	p1Rec := doMountAPIReq(nodeA.srv, http.MethodGet, "/api/v1/books/"+aBookShort+"/pages/1", nodeA.adminKey, nil)
	if p1Rec.Code != http.StatusOK {
		t.Fatalf("nodeA /pages/1 = %d body=%s", p1Rec.Code, p1Rec.Body.String())
	}
	if _, err := png.DecodeConfig(bytes.NewReader(p1Rec.Body.Bytes())); err != nil {
		t.Fatalf("nodeA /pages/1 did not return valid PNG: %v", err)
	}

	// 1d. Upstream Server B users.show_nsfw MUST remain 0 AND book_page_progress MUST have 0 rows!
	var bShowNSFW int
	if err := nodeB.store.DB().QueryRowContext(ctx, `SELECT show_nsfw FROM users WHERE id='admin'`).Scan(&bShowNSFW); err != nil || bShowNSFW != 0 {
		t.Fatalf("nodeB admin show_nsfw mutated to %d (err=%v), want 0", bShowNSFW, err)
	}
	var bPageProgRows int
	if err := nodeB.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_page_progress`).Scan(&bPageProgRows); err != nil || bPageProgRows != 0 {
		t.Fatalf("nodeB book_page_progress polluted with %d rows (err=%v), want 0", bPageProgRows, err)
	}

	// 1e. Out-of-bounds page 99 on Node A returns 404 NOT_FOUND (not 502!).
	p99Rec := doMountAPIReq(nodeA.srv, http.MethodGet, "/api/v1/books/"+aBookShort+"/pages/99", nodeA.adminKey, nil)
	if p99Rec.Code != http.StatusNotFound {
		t.Fatalf("nodeA /pages/99 = %d body=%s, want 404", p99Rec.Code, p99Rec.Body.String())
	}

	// 1f. Mount-chained GET /file on NSFW book while nodeB show_nsfw=0 returns 200 OK!
	fileRec := doMountAPIReq(nodeA.srv, http.MethodGet, "/api/v1/books/"+aBookShort+"/file", nodeA.adminKey, nil)
	if fileRec.Code != http.StatusOK || fileRec.Body.Len() == 0 {
		t.Fatalf("nodeA NSFW /file proxy = %d len=%d, want 200 non-empty", fileRec.Code, fileRec.Body.Len())
	}

	// 1g. Non-AllowNSFW user on Node B (even with can_mount=1 & X-MA-Mount-Chain) MUST still get 404 on NSFW cover/page!
	safeUser, err := nodeB.store.CreateUser(ctx, database.CreateUserInput{
		Username: "safe-mounter", Password: "SafePassword123!",
		AllLibraries: false, AllowedLibraryIDs: []string{bLib.ID}, MountableLibraryIDs: []string{bLib.ID}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	safeKey, _, err := nodeB.store.CreateAPIKey(database.WithUserScope(ctx, safeUser.Scope()), "safe-mounter-key")
	if err != nil {
		t.Fatal(err)
	}
	var bSeriesShort string
	_ = nodeB.store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE id=?`, bSeriesID).Scan(&bSeriesShort)
	safeCovRec := doMountAPIReq(nodeB.srv, http.MethodGet, "/api/v1/series/"+bSeriesShort+"/thumbnail", safeKey, map[string]string{
		HeaderMAMountChain: "downstream-node-a",
	})
	if safeCovRec.Code != http.StatusNotFound {
		t.Fatalf("non-AllowNSFW user got %d on NSFW thumbnail with X-MA-Mount-Chain, want 404", safeCovRec.Code)
	}
	safePageRec := doMountAPIReq(nodeB.srv, http.MethodGet, "/api/v1/books/"+bBookModel.PublicID()+"/pages/1", safeKey, map[string]string{
		HeaderMAMountChain: "downstream-node-a",
	})
	if safePageRec.Code != http.StatusNotFound {
		t.Fatalf("non-AllowNSFW user got %d on NSFW page with X-MA-Mount-Chain, want 404", safePageRec.Code)
	}

	// 2. Real mutual A(remote_ma -> B) <-> B(remote_ma -> A) cycle detection: zero deadlock, HTTP 400 REMOTE_MOUNT_CYCLE_DETECTED!
	acctBtoA, err := nodeB.store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MountA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: nodeA.ts.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: nodeA.adminKey,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	libACyc := database.Library{
		ID: "lib_a_cyc_mem", Name: "ACycMem", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acctAtoB.ID, RemoteTargetID: "target_b",
		RootCID: "remotema:" + acctAtoB.ID + ":target_b", Enabled: true,
	}
	libBCyc := database.Library{
		ID: "lib_b_cyc_mem", Name: "BCycMem", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acctBtoA.ID, RemoteTargetID: "target_a",
		RootCID: "remotema:" + acctBtoA.ID + ":target_a", Enabled: true,
	}
	if err := nodeA.store.UpsertLibrary(ctx, libACyc); err != nil {
		t.Fatal(err)
	}
	if err := nodeB.store.UpsertLibrary(ctx, libBCyc); err != nil {
		t.Fatal(err)
	}

	// Seed mutual virtual books pointing to each other across nodes A and B.
	for _, seed := range []struct {
		st        *database.Store
		libID     string
		seriesID  string
		seriesSID string
		bookID    string
		bookSID   string
		targetBK  string
	}{
		{nodeA.store, libACyc.ID, "s_cyc_a", "0SRCYCA000001", "b_cyc_a", "0BKCYCA000001", "0BKCYCB000001"},
		{nodeB.store, libBCyc.ID, "s_cyc_b", "0SRCYCB000001", "b_cyc_b", "0BKCYCB000001", "0BKCYCA000001"},
	} {
		if _, err := seed.st.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,'cyc')`,
			seed.seriesID, seed.seriesSID, seed.libID, "rma:series:cyc", "CycleSeries", "Mem/CycleSeries", now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.st.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,100,?,'sha',1,?,?,'cyc')`,
			seed.bookID, seed.bookSID, seed.seriesID, seed.libID,
			remotemount.PrefixRMABook+seed.targetBK, "rma:series:cyc", "01.cbz", seed.targetBK, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.st.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?,'v1',1,'[]',?,?)`, seed.bookID, now, now); err != nil {
			t.Fatal(err)
		}
	}

	// Read page 1 from Node A over real HTTP with a tight 5s timeout:
	// Node B's mountChainMiddleware enforces 1-Hop physical-only on the data plane and rejects
	// re-exporting a remote_ma book with 403 MOUNT_FORBIDDEN BEFORE any 2nd hop back to Node A
	// (zero recursion, zero deadlock; Node A fails closed promptly with 502 REMOTE_READ_FAILED).
	cycCtx, cycCancel := context.WithTimeout(ctx, 5*time.Second)
	defer cycCancel()
	cycReq, err := http.NewRequestWithContext(cycCtx, http.MethodGet, nodeA.ts.URL+"/api/v1/books/0BKCYCA000001/pages/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	cycReq.Header.Set("X-API-Key", nodeA.adminKey)
	cycResp, err := http.DefaultClient.Do(cycReq)
	if err != nil {
		t.Fatalf("mutual A<->B cycle HTTP request failed: %v", err)
	}
	defer cycResp.Body.Close()
	cycBody, _ := io.ReadAll(cycResp.Body)
	if cycResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("mutual A<->B re-export guard status = %d body=%s, want 502 REMOTE_READ_FAILED (stopped at hop-1 403 MOUNT_FORBIDDEN)", cycResp.StatusCode, string(cycBody))
	}
	var cycErr map[string]any
	if err := json.Unmarshal(cycBody, &cycErr); err != nil || cycErr["error"] != "REMOTE_READ_FAILED" {
		t.Fatalf("mutual A<->B re-export guard body = %s, want error=REMOTE_READ_FAILED", string(cycBody))
	}

	// Verify directly on Node B's data plane that:
	//   (a) X-MA-Mount-Chain cycle & >3-hop validation runs FIRST -> 400 REMOTE_MOUNT_CYCLE_DETECTED;
	//   (b) valid 1-hop chain targeting a remote_ma book is blocked -> 403 MOUNT_FORBIDDEN.
	nodeBInstID, err := nodeB.store.InstanceIdentityID(ctx)
	if err != nil || nodeBInstID == "" {
		t.Fatalf("nodeB InstanceIdentityID: %q err=%v", nodeBInstID, err)
	}
	for _, tc := range []struct {
		name     string
		path     string
		chain    string
		wantCode int
		wantErr  string
	}{
		{"self_cycle_on_remote_ma_data_plane", "/api/v1/books/0BKCYCB000001/pages/1", nodeBInstID, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED"},
		{"hop_limit_on_physical_data_plane", "/api/v1/books/" + bBookModel.PublicID() + "/pages/1", "hop1,hop2,hop3,hop4", http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED"},
		{"one_hop_reexport_remote_ma_forbidden", "/api/v1/books/0BKCYCB000001/pages/1", "peer-a", http.StatusForbidden, "MOUNT_FORBIDDEN"},
	} {
		rec := doMountAPIReq(nodeB.srv, http.MethodGet, tc.path, nodeB.adminKey, map[string]string{
			HeaderMAMountChain: tc.chain,
		})
		if rec.Code != tc.wantCode || errorCode(t, rec) != tc.wantErr {
			t.Fatalf("%s: got %d/%s (body=%s), want %d/%s", tc.name, rec.Code, errorCode(t, rec), rec.Body.String(), tc.wantCode, tc.wantErr)
		}
	}
}

// TestDualRealServersRealTimeSSESyncOnScannerAndUnionRefresh exercises real-time SSE
// incremental sync between two real in-process httpserver.Server instances:
//  1. Upstream runs a real scanner.Manager scan adding a new book to a physical library ->
//     NotifyRemoteLibrarySynced broadcasts LibraryChanged -> downstream's live remote_ma
//     SSE watcher debounces and automatically syncs the new book into SQLite.
//  2. Upstream's physical library is also a member of an upstream union library mounted by
//     downstream -> scanning the physical member triggers scanner's automatic union_refresh
//     -> completion listener broadcasts LibraryChanged for the parent union -> downstream's
//     union mount automatically syncs the new book via SSE with zero manual SyncLibrary call.
func TestDualRealServersRealTimeSSESyncOnScannerAndUnionRefresh(t *testing.T) {
	ctx := t.Context()

	type realNode struct {
		dir      string
		store    *database.Store
		cacheMgr *cache.Manager
		rmMgr    *remotemount.Manager
		scanMgr  *scanner.Manager
		srv      *Server
		ts       *httptest.Server
		adminKey string
	}
	newNode := func(name string) *realNode {
		t.Helper()
		dir := t.TempDir()
		store, err := database.Open(filepath.Join(dir, name+".db"))
		if err != nil {
			t.Fatalf("open %s db: %v", name, err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
			t.Fatalf("claim %s admin: %v", name, err)
		}
		if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
			t.Fatalf("enable allow_downstream_mount on %s: %v", name, err)
		}
		adminKey, _, err := store.CreateAPIKey(ctx, name+"-key")
		if err != nil {
			t.Fatalf("create %s api key: %v", name, err)
		}
		cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
		if err != nil {
			t.Fatalf("cache %s: %v", name, err)
		}
		t.Cleanup(func() { _ = cacheMgr.Close() })
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		rmMgr := remotemount.New(store, cacheMgr, logger,
			remotemount.WithAllowLoopbackForTest(true),
			remotemount.WithStartupDelay(5*time.Millisecond),
			remotemount.WithSSEBackoff(20*time.Millisecond, 100*time.Millisecond),
		)
		t.Cleanup(func() { _ = rmMgr.Close() })
		scanMgr := scanner.New(store, nil, logger)
		scanMgr.SetRemoteMountSyncer(rmMgr)
		t.Cleanup(scanMgr.Close)
		archSvc := archive.NewService(store, nil, cacheMgr, logger).WithVirtualMediaProvider(&contractArchiveAdapter{mgr: rmMgr})
		t.Cleanup(archSvc.Close)
		thumbs, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
		if err != nil {
			t.Fatalf("thumbs %s: %v", name, err)
		}
		thumbs.WithVirtualCoverFetcher(&contractThumbAdapter{mgr: rmMgr})
		t.Cleanup(thumbs.Close)
		srv := New(store, nil, scanMgr, cacheMgr, archSvc, thumbs, nil, nil, RuntimeInfo{DataDir: dir}, logger).WithRemoteMount(rmMgr)
		srv.remoteMountAllowLoopbackForTest = true
		t.Cleanup(srv.Close)
		// Mirror app.go completion wiring so physical scans and union_refresh runs emit LibraryChanged SSE.
		scanMgr.AddCompletionListener(func(libraryID, _, _, status string) {
			if status == "success" {
				srv.NotifyRemoteLibrarySynced(libraryID)
			}
		})
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		return &realNode{
			dir: dir, store: store, cacheMgr: cacheMgr, rmMgr: rmMgr,
			scanMgr: scanMgr, srv: srv, ts: ts, adminKey: adminKey,
		}
	}

	upstream := newNode("upstream-sse")
	downstream := newNode("downstream-sse")

	// Seed upstream standalone physical library (for direct physical scan test)
	// AND a separate member library wrapped in an upstream union library (for union refresh test).
	physRoot := filepath.Join(upstream.dir, "phys-direct")
	writeContractCBZ(t, filepath.Join(physRoot, "DirectSeriesA", "Vol01.cbz"), 0x11)
	upPhysLib := database.Library{
		ID: "up_phys_direct", Name: "UpDirect", ProviderType: database.ProviderLocal,
		RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true,
	}
	if err := upstream.store.UpsertLibrary(ctx, upPhysLib); err != nil {
		t.Fatal(err)
	}

	memberRoot := filepath.Join(upstream.dir, "phys-union-member")
	writeContractCBZ(t, filepath.Join(memberRoot, "UnionSeriesA", "Vol01.cbz"), 0x22)
	upMemberLib := database.Library{
		ID: "up_phys_member", Name: "UpMember", ProviderType: database.ProviderLocal,
		RootCID: "local:" + memberRoot, RootPath: memberRoot, Enabled: true,
	}
	if err := upstream.store.UpsertLibrary(ctx, upMemberLib); err != nil {
		t.Fatal(err)
	}
	for _, libID := range []string{upPhysLib.ID, upMemberLib.ID} {
		run, err := upstream.scanMgr.StartLibrary(ctx, libID, "manual")
		if err != nil {
			t.Fatalf("initial upstream scan %s: %v", libID, err)
		}
		if fin := waitContractScanRun(t, ctx, upstream.scanMgr, run.ID); fin.Status != "success" {
			t.Fatalf("initial upstream scan %s status=%s err=%s", libID, fin.Status, fin.Error)
		}
	}
	upUnionLib, _, err := upstream.store.CreateUnionLibrary(ctx, "UpUnion", true, []string{upMemberLib.ID})
	if err != nil {
		t.Fatalf("CreateUnionLibrary on upstream: %v", err)
	}
	upPhysFresh, err := upstream.store.LibraryBasic(ctx, upPhysLib.ID)
	if err != nil {
		t.Fatal(err)
	}
	upUnionFresh, err := upstream.store.LibraryBasic(ctx, upUnionLib.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Downstream configures remote account pointing at upstream:
	// - mounting physical library (upPhysLib) MUST succeed and sync via real-time SSE;
	// - mounting upstream union library (upUnionLib) MUST fail with HTTP 403 (1-Hop physical-only invariant).
	acct, err := downstream.store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "UpReal", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: upstream.ts.URL,
		AuthMode: database.RemoteAuthModeAPIKey, Secret: upstream.adminKey, RatePerSecond: 50,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	downDirectLib := database.Library{
		ID: "down_direct", Name: "MirrorDirect", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: upPhysFresh.PublicID(),
		RootCID: "remotema:" + acct.ID + ":" + upPhysFresh.PublicID(), Enabled: true,
	}
	downUnionLib := database.Library{
		ID: "down_union", Name: "MirrorUnion", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acct.ID, RemoteTargetID: upUnionFresh.PublicID(),
		RootCID: "remotema:" + acct.ID + ":" + upUnionFresh.PublicID(), Enabled: true,
	}
	if err := downstream.store.UpsertLibrary(ctx, downDirectLib); err != nil {
		t.Fatal(err)
	}
	if counts, err := downstream.rmMgr.SyncLibrary(ctx, downDirectLib); err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("initial downstream SyncLibrary(%s) = %+v err=%v", downDirectLib.ID, counts, err)
	}
	if _, err := downstream.rmMgr.SyncLibrary(ctx, downUnionLib); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected SyncLibrary(upstream union) to be rejected with HTTP 403 (1-Hop physical-only), got err=%v", err)
	}

	// Start downstream SSE watcher and wait until SSE subscription is live on upstream.
	bgCtx, bgCancel := context.WithCancel(ctx)
	t.Cleanup(bgCancel)
	downstream.rmMgr.Start(bgCtx)

	sseDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(sseDeadline) {
		upstream.srv.sse.mu.Lock()
		n := len(upstream.srv.sse.clients)
		upstream.srv.sse.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	upstream.srv.sse.mu.Lock()
	liveClients := len(upstream.srv.sse.clients)
	upstream.srv.sse.mu.Unlock()
	if liveClients < 1 {
		t.Fatalf("expected >=1 live downstream SSE client on upstream, got %d", liveClients)
	}

	// 1. Add a new book to upstream physical library and run real scanner.Manager scan.
	writeContractCBZ(t, filepath.Join(physRoot, "DirectSeriesB", "Vol01.cbz"), 0x33)
	runDirect, err := upstream.scanMgr.StartLibrary(ctx, upPhysLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(upPhysLib): %v", err)
	}
	if fin := waitContractScanRun(t, ctx, upstream.scanMgr, runDirect.ID); fin.Status != "success" {
		t.Fatalf("upPhysLib scan status=%s err=%s", fin.Status, fin.Error)
	}

	// 2. Add a new book to upstream union member library and scan it (scanner auto-schedules local union_refresh).
	writeContractCBZ(t, filepath.Join(memberRoot, "UnionSeriesB", "Vol01.cbz"), 0x44)
	runMember, err := upstream.scanMgr.StartLibrary(ctx, upMemberLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(upMemberLib): %v", err)
	}
	if fin := waitContractScanRun(t, ctx, upstream.scanMgr, runMember.ID); fin.Status != "success" {
		t.Fatalf("upMemberLib scan status=%s err=%s", fin.Status, fin.Error)
	}

	// Assert downstream automatically receives LibraryChanged SSE event and persists the newly scanned book
	// for the physical direct mount, and upstream union refreshes locally.
	waitBooks := func(store *database.Store, libID string, wantBooks int) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			var cnt int
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, libID).Scan(&cnt); err == nil && cnt == wantBooks {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		var got int
		_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, libID).Scan(&got)
		t.Fatalf("library %s timed out waiting for %d books (got %d)", libID, wantBooks, got)
	}
	waitBooks(downstream.store, downDirectLib.ID, 2)
	waitBooks(upstream.store, upUnionLib.ID, 2)
}

func makeSolidColorPNG(t *testing.T, width, height int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode solid png: %v", err)
	}
	return buf.Bytes()
}

func decodeCenterPixelRGBA(t *testing.T, raw []byte) color.RGBA {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode image: %v", err)
	}
	b := img.Bounds()
	cx, cy := (b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2
	r, g, bl, a := img.At(cx, cy).RGBA()
	return color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(bl >> 8), A: uint8(a >> 8)}
}

// TestRemoteMountCoverRevisionChangeInvalidatesVirtualCoverCache verifies that when an upstream
// remote_ma series CoverRevision or Suwayomi manga thumbnailUrl changes, downstream sync
// automatically invalidates the cached remote-covers/<hash>.jpg file so the next /thumbnail
// request fetches the updated cover bytes.
func TestRemoteMountCoverRevisionChangeInvalidatesVirtualCoverCache(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "cover-inval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "admin", "CoverAdminPass123!"); err != nil {
		t.Fatal(err)
	}
	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(tmpDir, "thumbnails", "series"), tmpDir, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(thumbSvc.Close)

	rmMgr := remotemount.New(store, cacheMgr, logger,
		remotemount.WithAllowLoopbackForTest(true),
		remotemount.WithLocalServerHooks(remotemount.LocalServerHooks{
			OnSeriesCoverChanged: func(libraryID, remoteSeriesID string) {
				thumbSvc.InvalidateVirtualCover(libraryID, "series", remoteSeriesID)
			},
		}),
	)
	t.Cleanup(func() { _ = rmMgr.Close() })
	thumbSvc.WithVirtualCoverFetcher(&contractThumbAdapter{mgr: rmMgr})

	scanMgr := scanner.New(store, nil, logger)
	scanMgr.SetRemoteMountSyncer(rmMgr)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewService(store, nil, cacheMgr, logger).WithVirtualMediaProvider(&contractArchiveAdapter{mgr: rmMgr})
	t.Cleanup(archSvc.Close)
	srv := New(store, nil, scanMgr, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: tmpDir}, logger).
		WithRemoteMount(rmMgr)
	srv.remoteMountAllowLoopbackForTest = true
	t.Cleanup(srv.Close)

	redPNG := makeSolidColorPNG(t, 64, 96, color.RGBA{R: 220, G: 25, B: 25, A: 255})
	bluePNG := makeSolidColorPNG(t, 64, 96, color.RGBA{R: 25, G: 40, B: 230, A: 255})

	// Setup MockUpstreamMangaAlpha + MockSuwayomiServer.
	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	mockMA.SetAPIKey("cov-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "cov-lib", Name: "CovLib", ProviderType: "local"})
	mockMA.AddSeries("cov-lib", remotemountmock.MASeries{
		ID:            "ser-cov-1",
		Name:          "CoverSeriesMA",
		RelativePath:  "CovLib/CoverSeriesMA",
		CoverRevision: "rev-red-1",
		Books: []remotemountmock.MABook{
			{ID: "bk-cov-1", Name: "01.cbz", Size: 512, NumberSort: 1, PageCount: 10},
		},
	})
	mockMA.SetSeriesCover("ser-cov-1", `"etag-red"`, redPNG)

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, nil)
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "All", Default: true})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID:           201,
		CategoryIDs:  []int{1},
		Title:        "CoverSeriesSuw",
		ThumbnailURL: "/api/v1/manga/201/thumbnail?v=1",
		InLibrary:    true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 2001, Name: "Ch.01", ChapterNumber: 1, SourceOrder: 1, PageCount: 5},
		},
	})
	mockSuw.SetMangaCover(201, `"etag-suw-red"`, redPNG)

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: mockMA.URL(),
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "cov-key", RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: mockSuw.URL(),
		AuthMode: database.RemoteAuthModeNone, RatePerSecond: 30,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	rmaLib := database.Library{
		ID: "lib_cov_rma", Name: "CovRMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: maAcct.ID, RemoteTargetID: "cov-lib", RootCID: "remotema:" + maAcct.ID + ":cov-lib", Enabled: true,
	}
	suwLib := database.Library{
		ID: "lib_cov_suw", Name: "CovSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}
	for _, lib := range []database.Library{rmaLib, suwLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		if _, err := rmMgr.SyncLibrary(ctx, lib); err != nil {
			t.Fatalf("initial sync %s: %v", lib.ID, err)
		}
	}

	var maSeriesShort, suwSeriesShort string
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE library_id=?`, rmaLib.ID).Scan(&maSeriesShort); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT short_id FROM series WHERE library_id=?`, suwLib.ID).Scan(&suwSeriesShort); err != nil {
		t.Fatal(err)
	}

	// 1. First /thumbnail fetch caches RED cover on disk for both remote_ma and suwayomi.
	for _, tc := range []struct {
		name, shortID string
	}{
		{"remote_ma", maSeriesShort},
		{"suwayomi", suwSeriesShort},
	} {
		rec := doBasicAuthReq(srv, "admin", "CoverAdminPass123!", database.PrimaryAdminUserID,
			http.MethodGet, "/api/v1/series/"+tc.shortID+"/thumbnail", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] initial cover status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		px := decodeCenterPixelRGBA(t, rec.Body.Bytes())
		if px.R < 150 || px.B > 100 {
			t.Fatalf("[%s] expected initial RED cover, got RGBA=%+v", tc.name, px)
		}
	}

	// Verify disk master files exist in remote-covers/originals/.
	remoteCoverDir := filepath.Join(tmpDir, "thumbnails", "remote-covers", "originals")
	entriesBefore, err := os.ReadDir(remoteCoverDir)
	if err != nil || len(entriesBefore) != 2 {
		t.Fatalf("expected 2 cached remote cover originals on disk, got %d err=%v", len(entriesBefore), err)
	}

	// 2. Replace covers upstream with BLUE and advance CoverRevision / ThumbnailURL.
	mockMA.SetSeriesCover("ser-cov-1", `"etag-blue"`, bluePNG)
	mockMA.AddSeries("cov-lib", remotemountmock.MASeries{
		ID:            "ser-cov-1",
		Name:          "CoverSeriesMA",
		RelativePath:  "CovLib/CoverSeriesMA",
		CoverRevision: "rev-blue-2",
		Books: []remotemountmock.MABook{
			{ID: "bk-cov-1", Name: "01.cbz", Size: 512, NumberSort: 1, PageCount: 10},
		},
	})
	mockSuw.SetMangaCover(201, `"etag-suw-blue"`, bluePNG)
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID:           201,
		CategoryIDs:  []int{1},
		Title:        "CoverSeriesSuw",
		ThumbnailURL: "/api/v1/manga/201/thumbnail?v=2",
		InLibrary:    true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 2001, Name: "Ch.01", ChapterNumber: 1, SourceOrder: 1, PageCount: 5},
		},
	})

	// 3. Re-sync downstream -> old remote-covers/<hash>.jpg files MUST be deleted automatically!
	for _, lib := range []database.Library{rmaLib, suwLib} {
		if _, err := rmMgr.SyncLibrary(ctx, lib); err != nil {
			t.Fatalf("second sync %s: %v", lib.ID, err)
		}
	}
	entriesAfterSync, err := os.ReadDir(remoteCoverDir)
	if err != nil || len(entriesAfterSync) != 0 {
		t.Fatalf("expected stale remote covers to be deleted on sync, remaining=%d err=%v", len(entriesAfterSync), err)
	}

	// 4. Next /thumbnail requests fetch and return the NEW BLUE covers!
	for _, tc := range []struct {
		name, shortID string
	}{
		{"remote_ma", maSeriesShort},
		{"suwayomi", suwSeriesShort},
	} {
		rec := doBasicAuthReq(srv, "admin", "CoverAdminPass123!", database.PrimaryAdminUserID,
			http.MethodGet, "/api/v1/series/"+tc.shortID+"/thumbnail", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] refreshed cover status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		px := decodeCenterPixelRGBA(t, rec.Body.Bytes())
		if px.B < 150 || px.R > 100 {
			t.Fatalf("[%s] expected refreshed BLUE cover, got RGBA=%+v", tc.name, px)
		}
	}
}
