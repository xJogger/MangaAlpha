package remotemountmock_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
)

func openTestEnv(t *testing.T) (*database.Store, *cache.Manager) {
	t.Helper()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "remotemountmock.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	return store, cacheMgr
}

func assertDecodablePNG(t *testing.T, data []byte, wantW, wantH int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("png.Decode failed: %v (len=%d)", err, len(data))
	}
	b := img.Bounds()
	if wantW > 0 && b.Dx() != wantW {
		t.Fatalf("png width = %d, want %d", b.Dx(), wantW)
	}
	if wantH > 0 && b.Dy() != wantH {
		t.Fatalf("png height = %d, want %d", b.Dy(), wantH)
	}
}

func assertNoSensitiveHeaders(t *testing.T, headers []http.Header) {
	t.Helper()
	if len(headers) == 0 {
		t.Fatal("expected at least one off-origin request header record")
	}
	sensitive := []string{"Authorization", "X-API-Key", "Cookie", "Proxy-Authorization"}
	for idx, h := range headers {
		for _, name := range sensitive {
			if val := h.Get(name); val != "" {
				t.Fatalf("off-origin request #%d leaked sensitive header %s=%q", idx, name, val)
			}
		}
	}
}

func TestDualMockTrapGuardSyncAndOnDemandRead(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)
	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}

	trap := remotemountmock.NewRemotePageFetchTrapGuard()
	maMock := remotemountmock.NewMockUpstreamMangaAlpha(t, trap)
	maMock.SetAPIKey("ma-test-api-key")
	maMock.SetSnapshotPageSize(1) // Force multi-page full & delta snapshots.
	maMock.SetPageDimensions(64, 96)

	age16 := 16
	maMock.AddLibrary(remotemountmock.MALibrary{
		ID:           "UP_LIB_1",
		Name:         "Upstream Comics",
		ProviderType: "local",
	})
	maMock.AddSeries("UP_LIB_1", remotemountmock.MASeries{
		ID:            "S1",
		Name:          "Alpha Chronicles",
		RelativePath:  "Upstream Comics/Alpha Chronicles",
		CoverRevision: "rev1",
		UpdatedAt:     "2026-12-20T00:00:00Z",
		Metadata: &remotemountmock.MASeriesMetadata{
			Title:        "Alpha Chronicles",
			Summary:      "Remote metadata summary",
			Status:       "ONGOING",
			Publisher:    "MockPress",
			Language:     "ja",
			AgeRating:    &age16,
			BgmSubjectID: 9001,
			Genres:       []string{"Action"},
			Tags:         []string{"Mecha"},
			Authors:      []remotemountmock.MAAuthor{{Name: "Creator One", Role: "writer"}},
		},
		Books: []remotemountmock.MABook{
			{
				ID:              "B1",
				Name:            "Vol.01.cbz",
				Size:            8192,
				SHA1:            "sha-b1",
				NumberSort:      1,
				PageCount:       0, // Cold book: requires /pages or /manifest when opened.
				ActualPageCount: 4,
				FileModifiedAt:  "2026-12-20T00:00:00Z",
			},
		},
	})
	maMock.AddSeries("UP_LIB_1", remotemountmock.MASeries{
		ID:           "S2",
		Name:         "Beta Saga",
		RelativePath: "Upstream Comics/Beta Saga",
		UpdatedAt:    "2026-12-21T00:00:00Z",
		Books: []remotemountmock.MABook{
			{
				ID:             "B2",
				Name:           "Vol.01.cbz",
				Size:           4096,
				SHA1:           "sha-b2",
				NumberSort:     1,
				PageCount:      12,
				FileModifiedAt: "2026-12-21T00:00:00Z",
			},
		},
	})

	suwMock := remotemountmock.NewMockSuwayomiServer(t, trap)
	suwMock.SetAuthMode("simple_login", "suwuser", "suwpass")
	suwMock.SetPageDimensions(80, 120)
	suwMock.AddCategory(remotemountmock.SuwayomiCategory{ID: 7, Name: "Weekly", Default: false})
	suwMock.AddManga(remotemountmock.SuwayomiManga{
		ID:          42,
		CategoryIDs: []int{7},
		Title:       "Serialized Hit",
		Author:      "Story Writer",
		Artist:      "Line Artist",
		Description: "Weekly serialization",
		Genre:       []string{"Adventure"},
		Status:      "ONGOING",
		Chapters: []remotemountmock.SuwayomiChapter{
			{
				ID:            1001,
				Name:          "150",
				ChapterNumber: 150,
				Scanlator:     "汉化组A",
				PageCount:     5,
				SourceOrder:   1,
				UploadDate:    1700000100000,
			},
			{
				ID:              1002,
				Name:            "Ch.150",
				ChapterNumber:   150,
				Scanlator:       "汉化组B",
				PageCount:       0, // Cold chapter: must NOT trigger fetchChapterPages during sync.
				ActualPageCount: 3,
				SourceOrder:     2,
				UploadDate:      1700000200000,
			},
		},
	})

	// Verify /api/v1/instance-identity GET & HEAD contract.
	idResp, err := http.Get(maMock.URL() + "/api/v1/instance-identity") //nolint:gosec,noctx // test loopback mock URL
	if err != nil {
		t.Fatalf("GET /api/v1/instance-identity: %v", err)
	}
	var idPayload struct {
		InstanceID    string `json:"instanceId"`
		Product       string `json:"product"`
		MountProtocol int    `json:"mountProtocol"`
	}
	if err := json.NewDecoder(idResp.Body).Decode(&idPayload); err != nil {
		_ = idResp.Body.Close()
		t.Fatalf("decode instance-identity: %v", err)
	}
	_ = idResp.Body.Close()
	if idResp.StatusCode != http.StatusOK || idPayload.InstanceID != maMock.InstanceID() ||
		idPayload.Product != "MangaAlpha" || idPayload.MountProtocol != 1 ||
		idResp.Header.Get(remotemount.HeaderMAInstanceID) != maMock.InstanceID() {
		t.Fatalf("unexpected instance-identity response: status=%d payload=%+v header=%q",
			idResp.StatusCode, idPayload, idResp.Header.Get(remotemount.HeaderMAInstanceID))
	}
	headResp, err := http.Head(maMock.URL() + "/api/v1/instance-identity") //nolint:gosec,noctx // test loopback mock URL
	if err != nil {
		t.Fatalf("HEAD /api/v1/instance-identity: %v", err)
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || headResp.Header.Get(remotemount.HeaderMAInstanceID) != maMock.InstanceID() {
		t.Fatalf("HEAD /api/v1/instance-identity status=%d header=%q",
			headResp.StatusCode, headResp.Header.Get(remotemount.HeaderMAInstanceID))
	}

	mgr := remotemount.New(store, cacheMgr, slog.Default(), remotemount.WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	acctMA, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Mock MA",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       maMock.URL(),
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        "ma-test-api-key",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(MA): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_ma_dual",
		Name:            "MAShelf",
		ProviderType:    database.ProviderRemoteMA,
		RemoteAccountID: acctMA.ID,
		RemoteTargetID:  "UP_LIB_1",
		RootCID:         "remotema:" + acctMA.ID + ":UP_LIB_1",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(MA): %v", err)
	}

	acctSuw, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Mock Suwayomi",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       suwMock.URL(),
		AuthMode:      database.RemoteAuthModeSimpleLogin,
		Username:      "suwuser",
		Secret:        "suwpass",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(Suw): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_suw_dual",
		Name:            "SuwShelf",
		ProviderType:    database.ProviderSuwayomi,
		RemoteAccountID: acctSuw.ID,
		RemoteTargetID:  "category:7",
		RootCID:         "suwayomi:" + acctSuw.ID + ":category:7",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(Suw): %v", err)
	}

	libMA, err := store.LibraryBasic(ctx, "lib_ma_dual")
	if err != nil {
		t.Fatalf("LibraryBasic(MA): %v", err)
	}
	libSuw, err := store.LibraryBasic(ctx, "lib_suw_dual")
	if err != nil {
		t.Fatalf("LibraryBasic(Suw): %v", err)
	}

	// Phase 1: ARM trap and run full paginated sync, unchanged sync, delta sync, empty-root fault, and covers.
	trap.Arm()
	if !trap.IsArmed() {
		t.Fatal("expected trap to be armed")
	}

	targetsMA, err := mgr.ListTargets(ctx, acctMA)
	if err != nil || len(targetsMA) != 1 || targetsMA[0].ID != "UP_LIB_1" || targetsMA[0].SeriesCount != 2 {
		t.Fatalf("ListTargets(MA) = %+v err=%v", targetsMA, err)
	}
	if maMock.LastMountChain() != localID {
		t.Fatalf("LastMountChain = %q, want %q", maMock.LastMountChain(), localID)
	}
	if maMock.LastRequestHeaders().Get("X-API-Key") != "ma-test-api-key" {
		t.Fatalf("LastRequestHeaders X-API-Key = %q", maMock.LastRequestHeaders().Get("X-API-Key"))
	}

	countsMA, err := mgr.SyncLibrary(ctx, libMA)
	if err != nil || countsMA.Series != 2 || countsMA.Books != 2 {
		t.Fatalf("SyncLibrary(MA full) = %+v err=%v, want {2,2}", countsMA, err)
	}

	// Unchanged sync uses rev cursor and skips writes.
	libMA, _ = store.LibraryBasic(ctx, libMA.ID)
	countsUnchanged, err := mgr.SyncLibrary(ctx, libMA)
	if err != nil || countsUnchanged.Series != 2 || countsUnchanged.Books != 2 {
		t.Fatalf("SyncLibrary(MA unchanged) = %+v err=%v", countsUnchanged, err)
	}

	// Incremental delta: add book B3 to S1, update metadata, delete S2.
	maMock.AddBook("UP_LIB_1", "S1", remotemountmock.MABook{
		ID:             "B3",
		Name:           "Vol.02.cbz",
		Size:           9216,
		SHA1:           "sha-b3",
		NumberSort:     2,
		PageCount:      10,
		FileModifiedAt: "2026-12-22T00:00:00Z",
	})
	maMock.SetSeriesMetadata("UP_LIB_1", "S1", &remotemountmock.MASeriesMetadata{
		Title:     "Alpha Chronicles Revised",
		Summary:   "Updated summary",
		Status:    "ENDED",
		Publisher: "MockPress",
	})
	maMock.DeleteSeries("UP_LIB_1", "S2")

	countsDelta, err := mgr.SyncLibrary(ctx, libMA)
	if err != nil || countsDelta.Series != 1 || countsDelta.Books != 2 {
		t.Fatalf("SyncLibrary(MA delta) = %+v err=%v, want {1,2}", countsDelta, err)
	}

	// UD-01 empty-root fault injection on remote_ma must be rejected without wiping mirror.
	maMock.SetEmptySnapshotFault("UP_LIB_1", true)
	if _, err := mgr.SyncLibrary(ctx, libMA); !errors.Is(err, remotemount.ErrRemoteEmptyCatalog) {
		t.Fatalf("MA empty snapshot err = %v, want ErrRemoteEmptyCatalog", err)
	}
	maMock.SetEmptySnapshotFault("UP_LIB_1", false)

	// Suwayomi sync + multi-scanlator coexistence + empty-root fault protection.
	targetsSuw, err := mgr.ListTargets(ctx, acctSuw)
	if err != nil || len(targetsSuw) != 2 || targetsSuw[1].ID != "category:7" {
		t.Fatalf("ListTargets(Suw) = %+v err=%v", targetsSuw, err)
	}
	countsSuw, err := mgr.SyncLibrary(ctx, libSuw)
	if err != nil || countsSuw.Series != 1 || countsSuw.Books != 2 {
		t.Fatalf("SyncLibrary(Suw) = %+v err=%v, want {1,2}", countsSuw, err)
	}

	suwMock.SetEmptyCatalogFault(true)
	if _, err := mgr.SyncLibrary(ctx, libSuw); !errors.Is(err, remotemount.ErrRemoteEmptyCatalog) {
		t.Fatalf("Suwayomi empty catalog err = %v, want ErrRemoteEmptyCatalog", err)
	}
	suwMock.SetEmptyCatalogFault(false)

	// Cover fetch with ETag -> 304 works while trap is armed and increments CoverFetchHits only.
	covMA, err := mgr.FetchVirtualCover(ctx, libMA, "series", remotemount.PrefixRMASeries+"S1", "")
	if err != nil || covMA.NotModified || covMA.ETag == "" {
		t.Fatalf("FetchVirtualCover(MA initial) = %+v err=%v", covMA, err)
	}
	assertDecodablePNG(t, covMA.Data, 64, 96)

	covMA304, err := mgr.FetchVirtualCover(ctx, libMA, "series", remotemount.PrefixRMASeries+"S1", covMA.ETag)
	if err != nil || !covMA304.NotModified || covMA304.ETag != covMA.ETag {
		t.Fatalf("FetchVirtualCover(MA 304) = %+v err=%v", covMA304, err)
	}
	covSuw, err := mgr.FetchVirtualCover(ctx, libSuw, "series", remotemount.PrefixSuwayomiSeries+"42", "")
	if err != nil || covSuw.NotModified {
		t.Fatalf("FetchVirtualCover(Suw) = %+v err=%v", covSuw, err)
	}
	assertDecodablePNG(t, covSuw.Data, 64, 96)
	if trap.CoverFetchHits() != 3 {
		t.Fatalf("CoverFetchHits = %d, want 3", trap.CoverFetchHits())
	}

	// Zero page/manifest/fetchChapterPages hits across all cold operations!
	trap.AssertZeroPageFetches(t)

	// Lookup synced books for trap self-proof and disarmed read tests.
	loadBook := func(libID, fileID string) database.Book {
		t.Helper()
		var id string
		if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, libID, fileID).Scan(&id); err != nil {
			t.Fatalf("lookup book (%s, %s): %v", libID, fileID, err)
		}
		b, err := store.BookByIDAny(ctx, id)
		if err != nil {
			t.Fatalf("BookByIDAny(%s): %v", id, err)
		}
		return b
	}
	bookMAB1 := loadBook(libMA.ID, remotemount.PrefixRMABook+"B1")
	bookSuwChA := loadBook(libSuw.ID, remotemount.PrefixSuwayomiBook+"1001")
	bookSuwChB := loadBook(libSuw.ID, remotemount.PrefixSuwayomiBook+"1002")

	if bookSuwChA.Name != "[汉化组A] 150.cbz" || bookSuwChB.Name != "[汉化组B] Ch.150.cbz" {
		t.Fatalf("multi-scanlator chapter names = (%q, %q)", bookSuwChA.Name, bookSuwChB.Name)
	}

	// Phase 2: Positive self-proof while trap is ARMED -> ReadVirtualPage & ListVirtualPages MUST be caught!
	if _, err := mgr.ReadVirtualPage(ctx, libMA, bookMAB1, 1); err == nil {
		t.Fatal("expected armed trap to block remote_ma ReadVirtualPage")
	}
	if _, err := mgr.ListVirtualPages(ctx, libMA, bookMAB1); err == nil {
		t.Fatal("expected armed trap to block remote_ma ListVirtualPages")
	}
	if _, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChB, 1); err == nil {
		t.Fatal("expected armed trap to block suwayomi cold fetchChapterPages")
	}
	if _, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChA, 1); err == nil {
		t.Fatal("expected armed trap to block suwayomi direct REST page fetch")
	}
	if trap.PageFetchHits() != 1 || trap.ManifestHits() != 1 ||
		trap.FetchChapterPagesHits() != 1 || trap.SuwayomiPageImageHits() != 1 ||
		len(trap.Violations()) != 4 {
		t.Fatalf("armed self-proof counts = page:%d manifest:%d fetchCh:%d suwPage:%d violations:%d, want (1,1,1,1,4)",
			trap.PageFetchHits(), trap.ManifestHits(), trap.FetchChapterPagesHits(), trap.SuwayomiPageImageHits(), len(trap.Violations()))
	}

	// Phase 3: DISARM trap, reset counters, verify full real reading, /manifest fallback, 302 header stripping & cache hit.
	trap.Disarm()
	trap.ResetCounts()
	trap.AssertZeroPageFetches(t)

	// Force /pages 404 -> fallback to /manifest.
	maMock.SetPagesEndpointStatus(http.StatusNotFound)
	maPages, err := mgr.ListVirtualPages(ctx, libMA, bookMAB1)
	if err != nil || len(maPages) != 4 {
		t.Fatalf("ListVirtualPages(MA /manifest fallback) = len:%d err=%v, want 4", len(maPages), err)
	}
	if trap.ManifestHits() != 2 { // 1 hit to /pages (404) + 1 hit to /manifest (200)
		t.Fatalf("ManifestHits after /pages->/manifest fallback = %d, want 2", trap.ManifestHits())
	}

	// Enable off-origin 302 redirect on remote_ma page fetch and verify sensitive auth headers are stripped.
	maMock.SetOffOriginPageRedirect(true)
	pageMA, err := mgr.ReadVirtualPage(ctx, libMA, bookMAB1, 1)
	if err != nil {
		t.Fatalf("ReadVirtualPage(MA with 302): %v", err)
	}
	if pageMA.MediaType != "image/png" {
		t.Fatalf("pageMA.MediaType = %q, want image/png", pageMA.MediaType)
	}
	assertDecodablePNG(t, pageMA.Data, 64, 96)
	assertNoSensitiveHeaders(t, maMock.OffOriginReceivedHeaders())
	if trap.PageFetchHits() != 1 {
		t.Fatalf("PageFetchHits = %d, want 1", trap.PageFetchHits())
	}

	// Verify off-origin 302 also strips Authorization: Bearer on a distinct page.
	maMock.SetAPIKey("")
	maMock.SetBearerToken("ma-test-bearer-token")
	acctMABearer, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		ID:            acctMA.ID,
		Name:          acctMA.Name,
		Kind:          acctMA.Kind,
		BaseURL:       acctMA.BaseURL,
		AuthMode:      database.RemoteAuthModeBearer,
		Secret:        "ma-test-bearer-token",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("switch MA account to bearer: %v", err)
	}
	_ = acctMABearer
	pageMA2, err := mgr.ReadVirtualPage(ctx, libMA, bookMAB1, 2)
	if err != nil {
		t.Fatalf("ReadVirtualPage(MA bearer 302): %v", err)
	}
	assertDecodablePNG(t, pageMA2.Data, 64, 96)
	offHeaders := maMock.OffOriginReceivedHeaders()
	if len(offHeaders) != 2 {
		t.Fatalf("OffOriginReceivedHeaders len = %d, want 2", len(offHeaders))
	}
	assertNoSensitiveHeaders(t, offHeaders)
	// Restore API Key mode for subsequent loop/cycle assertions.
	maMock.SetBearerToken("")
	maMock.SetAPIKey("ma-test-api-key")
	acctMA, err = store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		ID:            acctMA.ID,
		Name:          acctMA.Name,
		Kind:          acctMA.Kind,
		BaseURL:       acctMA.BaseURL,
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        "ma-test-api-key",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("restore MA account to api_key: %v", err)
	}

	// Suwayomi cold chapter (pageCount=0) lazily calls fetchChapterPages once, then fetches page via off-origin 302 with Cookie stripped.
	suwMock.SetOffOriginPageRedirect(true)
	pageSuw, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChB, 1)
	if err != nil {
		t.Fatalf("ReadVirtualPage(Suw cold with 302): %v", err)
	}
	if pageSuw.MediaType != "image/png" {
		t.Fatalf("pageSuw.MediaType = %q, want image/png", pageSuw.MediaType)
	}
	assertDecodablePNG(t, pageSuw.Data, 80, 120)
	assertNoSensitiveHeaders(t, suwMock.OffOriginReceivedHeaders())
	if trap.FetchChapterPagesHits() != 1 || trap.SuwayomiPageImageHits() != 1 {
		t.Fatalf("Suwayomi lazy read counts = fetchCh:%d pageImg:%d, want (1,1)",
			trap.FetchChapterPagesHits(), trap.SuwayomiPageImageHits())
	}

	// Second read hits cache.TypeRange with zero additional upstream fetches.
	pageSuwCached, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChB, 1)
	if err != nil || !bytes.Equal(pageSuwCached.Data, pageSuw.Data) {
		t.Fatalf("ReadVirtualPage(Suw cached) err=%v", err)
	}
	if trap.FetchChapterPagesHits() != 1 || trap.SuwayomiPageImageHits() != 1 {
		t.Fatalf("cached read should not hit upstream, got fetchCh:%d pageImg:%d",
			trap.FetchChapterPagesHits(), trap.SuwayomiPageImageHits())
	}

	// Fault injection: truncated PNG & 424/429/503 fail cleanly without caching corrupt data.
	suwMock.SetOffOriginPageRedirect(false)
	for _, tc := range []struct {
		fault   string
		wantErr error
	}{
		{"truncated_png", remotemount.ErrInvalidRemoteImage},
		{"html_error", remotemount.ErrInvalidRemoteImage},
		{"http_424", remotemount.ErrTransientUpstream},
		{"http_429", remotemount.ErrTransientUpstream},
		{"http_503", remotemount.ErrTransientUpstream},
	} {
		suwMock.SetPageFault(tc.fault)
		if _, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChB, 2); !errors.Is(err, tc.wantErr) {
			t.Fatalf("Suwayomi fault %q err = %v, want %v", tc.fault, err, tc.wantErr)
		}
	}
	suwMock.SetPageFault("")
	pageSuw2, err := mgr.ReadVirtualPage(ctx, libSuw, bookSuwChB, 2)
	if err != nil {
		t.Fatalf("ReadVirtualPage(Suw page 2 after recovery): %v", err)
	}
	assertDecodablePNG(t, pageSuw2.Data, 80, 120)

	// Mount-chain cycle detection and self-mount loop hard rejection.
	maMock.SetMountChainCheck(localID)
	if _, err := mgr.ListTargets(ctx, acctMA); !errors.Is(err, remotemount.ErrMountCycleDetected) {
		t.Fatalf("mount chain cycle err = %v, want ErrMountCycleDetected", err)
	}
	maMock.SetMountChainCheck("")
	maMock.SetInstanceID(localID)
	if _, err := mgr.ListTargets(ctx, acctMA); !errors.Is(err, remotemount.ErrSelfMountLoop) {
		t.Fatalf("self-mount err = %v, want ErrSelfMountLoop", err)
	}
}

func TestSuwayomiAuthModesBearerRefreshAndSimpleRelogin(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	suwMock := remotemountmock.NewMockSuwayomiServer(t, nil)
	suwMock.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "Default", Default: true})

	mgr := remotemount.New(store, cacheMgr, slog.Default(), remotemount.WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	// 1. Bearer JWT login + expiry -> automatic refreshToken.
	suwMock.SetAuthMode("bearer", "jwt-reader", "jwt-pass")
	acctBearer, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "JWT Suw",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       suwMock.URL(),
		AuthMode:      database.RemoteAuthModeBearer,
		Username:      "jwt-reader",
		Secret:        "jwt-pass",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(bearer): %v", err)
	}
	if _, err := mgr.ListTargets(ctx, acctBearer); err != nil {
		t.Fatalf("ListTargets(bearer initial): %v", err)
	}
	suwMock.ExpireBearerAccessToken()
	if _, err := mgr.ListTargets(ctx, acctBearer); err != nil {
		t.Fatalf("ListTargets(bearer after expiry refresh): %v", err)
	}
	if suwMock.LoginHits() != 1 || suwMock.RefreshTokenHits() != 1 {
		t.Fatalf("bearer auth hits = login:%d refresh:%d, want (1,1)", suwMock.LoginHits(), suwMock.RefreshTokenHits())
	}

	// 2. Simple login cookie invalidation -> automatic relogin.
	suwMock.SetAuthMode("simple_login", "cookie-reader", "cookie-pass")
	acctSimple, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Simple Suw",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       suwMock.URL(),
		AuthMode:      database.RemoteAuthModeSimpleLogin,
		Username:      "cookie-reader",
		Secret:        "cookie-pass",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(simple): %v", err)
	}
	if _, err := mgr.ListTargets(ctx, acctSimple); err != nil {
		t.Fatalf("ListTargets(simple initial): %v", err)
	}
	suwMock.InvalidateSimpleLoginSession()
	if _, err := mgr.ListTargets(ctx, acctSimple); err != nil {
		t.Fatalf("ListTargets(simple relogin): %v", err)
	}
	if suwMock.LoginHits() != 3 { // 1 JWT login + 2 simple_login posts
		t.Fatalf("total login hits = %d, want 3", suwMock.LoginHits())
	}

	// 3. HTTP Basic auth.
	suwMock.SetAuthMode("basic", "basic-reader", "basic-pass")
	acctBasic, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Basic Suw",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       suwMock.URL(),
		AuthMode:      database.RemoteAuthModeBasic,
		Username:      "basic-reader",
		Secret:        "basic-pass",
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(basic): %v", err)
	}
	if _, err := mgr.ListTargets(ctx, acctBasic); err != nil {
		t.Fatalf("ListTargets(basic): %v", err)
	}
}

func TestMockSSEPollProgressPushAndManagerCloseZeroLeak(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	trap := remotemountmock.NewRemotePageFetchTrapGuard()
	trap.Arm()

	maMock := remotemountmock.NewMockUpstreamMangaAlpha(t, trap)
	maMock.AddLibrary(remotemountmock.MALibrary{ID: "LIVE_LIB", Name: "LiveShelf", ProviderType: "local"})
	maMock.AddSeries("LIVE_LIB", remotemountmock.MASeries{
		ID:   "LIVE_S1",
		Name: "Live Series",
		Books: []remotemountmock.MABook{
			{ID: "LIVE_B1", Name: "Vol.01.cbz", Size: 1024, SHA1: "s1", NumberSort: 1, PageCount: 20},
		},
	})

	suwMock := remotemountmock.NewMockSuwayomiServer(t, trap)
	suwMock.AddManga(remotemountmock.SuwayomiManga{
		ID:    99,
		Title: "Live Serial",
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 9901, Name: "Ch.1", ChapterNumber: 1, PageCount: 10, SourceOrder: 1},
		},
	})

	acctMA, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Live MA",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       maMock.URL(),
		AuthMode:      database.RemoteAuthModeNone,
		RatePerSecond: 60,
		PushProgress:  true,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(MA): %v", err)
	}
	acctSuw, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:          "Live Suw",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       suwMock.URL(),
		AuthMode:      database.RemoteAuthModeNone,
		RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(Suw): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_live_ma", Name: "LiveMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: acctMA.ID, RemoteTargetID: "LIVE_LIB", RootCID: "remotema:" + acctMA.ID + ":LIVE_LIB", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(MA): %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_live_suw", Name: "LiveSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acctSuw.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acctSuw.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(Suw): %v", err)
	}

	maSyncedCh := make(chan remotemount.SyncCounts, 4)
	suwSyncedCh := make(chan remotemount.SyncCounts, 4)

	baseGoroutines := runtime.NumGoroutine()
	mgr := remotemount.New(store, cacheMgr, slog.Default(),
		remotemount.WithAllowLoopbackForTest(true),
		remotemount.WithStartupDelay(10*time.Millisecond),
		remotemount.WithSuwayomiPollInterval(35*time.Millisecond),
		remotemount.WithProgressDebounce(50*time.Millisecond),
		remotemount.WithSSEBackoff(20*time.Millisecond, 100*time.Millisecond),
		remotemount.WithLocalServerHooks(remotemount.LocalServerHooks{
			OnLibrarySynced: func(libID string, counts remotemount.SyncCounts) {
				switch libID {
				case "lib_live_ma":
					select {
					case maSyncedCh <- counts:
					default:
					}
				case "lib_live_suw":
					select {
					case suwSyncedCh <- counts:
					default:
					}
				}
			},
		}),
	)

	libMA, _ := store.LibraryBasic(ctx, "lib_live_ma")
	libSuw, _ := store.LibraryBasic(ctx, "lib_live_suw")
	if _, err := mgr.SyncLibrary(ctx, libMA); err != nil {
		t.Fatalf("initial MA sync: %v", err)
	}
	if _, err := mgr.SyncLibrary(ctx, libSuw); err != nil {
		t.Fatalf("initial Suw sync: %v", err)
	}
	// Drain initial sync callbacks.
	for len(maSyncedCh) > 0 {
		<-maSyncedCh
	}
	for len(suwSyncedCh) > 0 {
		<-suwSyncedCh
	}

	mgr.Start(ctx)
	if !maMock.WaitSSEConnected("LIVE_LIB", 3*time.Second) {
		t.Fatal("timed out waiting for SSE watcher connection")
	}

	// Emit SSE BookAdded after adding book -> live incremental sync.
	maMock.AddBook("LIVE_LIB", "LIVE_S1", remotemountmock.MABook{
		ID: "LIVE_B2", Name: "Vol.02.cbz", Size: 2048, SHA1: "s2", NumberSort: 2, PageCount: 18,
	})
	if n := maMock.EmitSSEEvent("LIVE_LIB", "BookAdded", `{"libraryId":"LIVE_LIB","bookId":"LIVE_B2"}`); n != 1 {
		t.Fatalf("EmitSSEEvent delivered = %d, want 1", n)
	}
	select {
	case counts := <-maSyncedCh:
		if counts.Books != 2 {
			t.Fatalf("SSE synced MA book count = %d, want 2", counts.Books)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE-triggered MA sync")
	}

	// Bump Suwayomi lastUpdateTimestamp after adding chapter -> poll watcher triggers sync.
	suwMock.AddChapter(99, remotemountmock.SuwayomiChapter{
		ID: 9902, Name: "Ch.2", ChapterNumber: 2, PageCount: 0, SourceOrder: 2,
	})
	suwMock.BumpLastUpdateTimestamp()
	select {
	case counts := <-suwSyncedCh:
		if counts.Books != 2 {
			t.Fatalf("poll synced Suwayomi book count = %d, want 2", counts.Books)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for poll-triggered Suwayomi sync")
	}

	// Verify debounced progress push capture.
	mgr.EnqueueProgressPush("admin", libMA, database.Book{
		ID:        "local-bk-1",
		LibraryID: libMA.ID,
		FileID:    remotemount.PrefixRMABook + "LIVE_B1",
	}, 9, false, time.Now().UTC())

	pushDeadline := time.Now().Add(2 * time.Second)
	for len(maMock.ProgressPushes()) == 0 && time.Now().Before(pushDeadline) {
		time.Sleep(15 * time.Millisecond)
	}
	pushes := maMock.ProgressPushes()
	if len(pushes) != 1 || pushes[0].BookID != "LIVE_B1" || pushes[0].Page != 9 || pushes[0].Completed {
		t.Fatalf("unexpected progress pushes: %+v", pushes)
	}

	// Even after SSE sync, poll sync, and progress push, zero page fetches occurred.
	trap.AssertZeroPageFetches(t)

	// Manager.Close() must exit < 1s with zero goroutine leaks.
	closeStart := time.Now()
	if err := mgr.Close(); err != nil {
		t.Fatalf("Manager.Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= time.Second {
		t.Fatalf("Manager.Close took %v, want < 1s", elapsed)
	}

	leakDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(leakDeadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutines did not return near baseline: before=%d after=%d", baseGoroutines, runtime.NumGoroutine())
}

// Verify direct HTTP 418 response body contract from an armed trap guard.
func TestArmedTrapHTTP418BodyContract(t *testing.T) {
	trap := remotemountmock.NewRemotePageFetchTrapGuard()
	trap.Arm()
	maMock := remotemountmock.NewMockUpstreamMangaAlpha(t, trap)
	maMock.AddSeries("L1", remotemountmock.MASeries{
		ID:    "S1",
		Name:  "S1",
		Books: []remotemountmock.MABook{{ID: "B1", Name: "01.cbz", PageCount: 2}},
	})

	resp, err := http.Get(maMock.URL() + "/api/v1/books/B1/pages/1") //nolint:gosec,noctx // test loopback mock URL
	if err != nil {
		t.Fatalf("GET trapped page: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusTeapot)
	}
	if !bytes.Contains(body, []byte("remote page fetch trap armed")) {
		t.Fatalf("unexpected trap body: %q", string(body))
	}
}
