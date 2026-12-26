package remotemount

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testutil/remotemountmock"
)

func TestSuwayomiSingleChapterDeleteSurvivingSeriesUD03(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, nil)
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "All", Default: true})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 501, CategoryIDs: []int{1}, Title: "SurvivingManga", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 5001, Name: "Ch.001", ChapterNumber: 1, SourceOrder: 1, PageCount: 10},
			{ID: 5002, Name: "Ch.002", ChapterNumber: 2, SourceOrder: 2, PageCount: 12},
		},
	})

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "SuwDel", Kind: database.RemoteAccountKindSuwayomi, BaseURL: mockSuw.URL(),
		AuthMode: database.RemoteAuthModeNone, RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_suw_chdel", Name: "SuwChDel", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: acct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + acct.ID + ":all", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	if counts, err := mgr.SyncLibrary(ctx, lib); err != nil || counts.Series != 1 || counts.Books != 2 {
		t.Fatalf("initial sync = %+v err=%v, want (1, 2)", counts, err)
	}

	// Attach reading progress on Ch.002 before deleting ONLY Ch.002 while Ch.001 survives.
	var ch2ID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, lib.ID, PrefixSuwayomiBook+"5002").Scan(&ch2ID); err != nil {
		t.Fatal(err)
	}
	ch2, err := store.BookByID(ctx, ch2ID)
	if err != nil {
		t.Fatal(err)
	}
	p6 := 6
	doneFalse := false
	if err := store.UpdateBookReadProgress(ctx, ch2, &doneFalse, &p6); err != nil {
		t.Fatalf("UpdateBookReadProgress: %v", err)
	}

	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 501, CategoryIDs: []int{1}, Title: "SurvivingManga", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 5001, Name: "Ch.001", ChapterNumber: 1, SourceOrder: 1, PageCount: 10},
		},
	})
	if counts, err := mgr.SyncLibrary(ctx, lib); err != nil || counts.Series != 1 || counts.Books != 1 {
		t.Fatalf("after deleting 1 chapter sync = %+v err=%v, want (1, 1)", counts, err)
	}

	var booksCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT books_count FROM series WHERE library_id=?`, lib.ID).Scan(&booksCount); err != nil || booksCount != 1 {
		t.Fatalf("series.books_count = %d (err=%v), want 1", booksCount, err)
	}
	var ch2Remaining int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE id=?`, ch2ID).Scan(&ch2Remaining); err != nil || ch2Remaining != 0 {
		t.Fatalf("deleted chapter still exists: count=%d err=%v", ch2Remaining, err)
	}
	retList, err := store.ListRetainedRecords(ctx, "", 0, 20)
	if err != nil || retList.Total != 1 || retList.Items[0].Record.RecordKind != database.RetainedKindBook {
		t.Fatalf("expected 1 retained UD-03 book record for deleted chapter, got total=%d items=%+v err=%v", retList.Total, retList.Items, err)
	}
}

func TestUnlockVirtualBookProxyRateLimitAndZeroLocalPasswords(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	mockMA.SetAPIKey("unlock-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "L1", Name: "LockedShelf", ProviderType: "local"})
	mockMA.AddSeries("L1", remotemountmock.MASeries{
		ID: "S1", Name: "LockedSeries", RelativePath: "LockedShelf/LockedSeries",
		Books: []remotemountmock.MABook{
			{ID: "B_LOCKED", Name: "Vol01.cbz", Size: 2048, NumberSort: 1, PageCount: 0, ActualPageCount: 18},
			{ID: "B_EPUB", Name: "Novel.epub", Size: 4096, NumberSort: 2, PageCount: 0, ActualPageCount: 2},
		},
	})
	mockMA.SetBookPassword("B_LOCKED", "open-sesame", 18)

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, nil)
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "All", Default: true})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 10, CategoryIDs: []int{1}, Title: "SuwTitle", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{{ID: 1001, Name: "Ch.1", ChapterNumber: 1, SourceOrder: 1, PageCount: 2}},
	})

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "LockMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: mockMA.URL(),
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "unlock-key", RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "LockSuw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: mockSuw.URL(),
		AuthMode: database.RemoteAuthModeNone, RatePerSecond: 60,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	rmaLib := database.Library{
		ID: "lib_unlock_ma", Name: "UnlockMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true,
	}
	suwLib := database.Library{
		ID: "lib_unlock_suw", Name: "UnlockSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}
	for _, lib := range []database.Library{rmaLib, suwLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
		WithUnlockRateLimit(10),
	)
	defer func() { _ = mgr.Close() }()

	if _, err := mgr.SyncLibrary(ctx, rmaLib); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SyncLibrary(ctx, suwLib); err != nil {
		t.Fatal(err)
	}

	var lockedBookID, epubBookID, suwBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE file_id=?`, PrefixRMABook+"B_LOCKED").Scan(&lockedBookID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE file_id=?`, PrefixRMABook+"B_EPUB").Scan(&epubBookID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE file_id=?`, PrefixSuwayomiBook+"1001").Scan(&suwBookID); err != nil {
		t.Fatal(err)
	}
	lockedBook, _ := store.BookByID(ctx, lockedBookID)
	epubBook, _ := store.BookByID(ctx, epubBookID)
	suwBook, _ := store.BookByID(ctx, suwBookID)

	// 1. Listing pages before unlock returns ErrUpstreamPasswordRequired.
	if _, err := mgr.ListVirtualPages(ctx, rmaLib, lockedBook); !errors.Is(err, ErrUpstreamPasswordRequired) {
		t.Fatalf("ListVirtualPages(locked) = %v, want ErrUpstreamPasswordRequired", err)
	}
	// 2. Suwayomi and EPUB reject unlock without consuming rate limit.
	if _, err := mgr.UnlockVirtualBook(ctx, suwLib, suwBook, "pw"); !errors.Is(err, ErrUpstreamUnlockUnsupported) {
		t.Fatalf("UnlockVirtualBook(suwayomi) = %v, want ErrUpstreamUnlockUnsupported", err)
	}
	if _, err := mgr.UnlockVirtualBook(ctx, rmaLib, epubBook, "pw"); !errors.Is(err, ErrUpstreamEPUBUnsupported) {
		t.Fatalf("UnlockVirtualBook(epub) = %v, want ErrUpstreamEPUBUnsupported", err)
	}

	// 3. Wrong password returns ErrUpstreamPasswordInvalid (consumes 1 of 10 slots).
	if _, err := mgr.UnlockVirtualBook(ctx, rmaLib, lockedBook, "wrong-pw"); !errors.Is(err, ErrUpstreamPasswordInvalid) {
		t.Fatalf("UnlockVirtualBook(wrong) = %v, want ErrUpstreamPasswordInvalid", err)
	}

	// 4. Right password unlocks upstream, updates downstream zip_indexes.page_count, and writes 0 archive_passwords rows.
	pageCount, err := mgr.UnlockVirtualBook(ctx, rmaLib, lockedBook, "open-sesame")
	if err != nil || pageCount != 18 {
		t.Fatalf("UnlockVirtualBook(correct) = (%d, %v), want (18, nil)", pageCount, err)
	}
	var indexedPages int
	if err := store.DB().QueryRowContext(ctx, `SELECT page_count FROM zip_indexes INDEXED BY idx_zip_indexes_summary WHERE book_id=?`, lockedBook.ID).Scan(&indexedPages); err != nil || indexedPages != 18 {
		t.Fatalf("downstream zip_indexes.page_count = %d (err=%v), want 18", indexedPages, err)
	}
	var pwRows int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM archive_passwords`).Scan(&pwRows); err != nil || pwRows != 0 {
		t.Fatalf("downstream archive_passwords rows = %d (err=%v), want 0", pwRows, err)
	}

	// 5. Remaining 8 calls succeed; 11th call within 1 minute hits ErrUpstreamUnlockRateLimited!
	for i := 0; i < 8; i++ {
		if _, err := mgr.UnlockVirtualBook(ctx, rmaLib, lockedBook, "open-sesame"); err != nil {
			t.Fatalf("unlock attempt #%d unexpected error: %v", i+3, err)
		}
	}
	if _, err := mgr.UnlockVirtualBook(ctx, rmaLib, lockedBook, "open-sesame"); !errors.Is(err, ErrUpstreamUnlockRateLimited) {
		t.Fatalf("11th unlock attempt = %v, want ErrUpstreamUnlockRateLimited", err)
	}
	if got := mockMA.UnlockAttempts("B_LOCKED"); got != 10 {
		t.Fatalf("upstream received %d unlock attempts, want exactly 10", got)
	}
}

func TestOpenVirtualBookStreamRemoteMAAndSuwayomiCBZAndCancelCleanup(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	mockMA := remotemountmock.NewMockUpstreamMangaAlpha(t, nil)
	mockMA.SetAPIKey("stream-key")
	mockMA.AddLibrary(remotemountmock.MALibrary{ID: "L1", Name: "StreamShelf", ProviderType: "local"})
	mockMA.AddSeries("L1", remotemountmock.MASeries{
		ID: "S1", Name: "StreamSeries", RelativePath: "StreamShelf/StreamSeries",
		Books: []remotemountmock.MABook{
			{ID: "B_STREAM", Name: "Vol01.cbz", Size: 25, NumberSort: 1, PageCount: 2},
		},
	})
	wantPayload := []byte("PK\x03\x04exact-upstream-cbz-bytes")
	mockMA.SetBookFile("B_STREAM", "application/vnd.comicbook+zip", wantPayload)

	mockSuw := remotemountmock.NewMockSuwayomiServer(t, nil)
	mockSuw.AddCategory(remotemountmock.SuwayomiCategory{ID: 1, Name: "All", Default: true})
	mockSuw.AddManga(remotemountmock.SuwayomiManga{
		ID: 20, CategoryIDs: []int{1}, Title: "SuwStream", InLibrary: true,
		Chapters: []remotemountmock.SuwayomiChapter{
			{ID: 2001, Name: "Ch.1", ChapterNumber: 1, SourceOrder: 1, PageCount: 3, ActualPageCount: 3},
		},
	})

	maAcct, _ := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "StreamMA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: mockMA.URL(),
		AuthMode: database.RemoteAuthModeAPIKey, Secret: "stream-key", RatePerSecond: 60,
	}, false)
	suwAcct, _ := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "StreamSuw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: mockSuw.URL(),
		AuthMode: database.RemoteAuthModeNone, RatePerSecond: 60,
	}, false)
	rmaLib := database.Library{
		ID: "lib_stream_ma", Name: "StreamMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true,
	}
	suwLib := database.Library{
		ID: "lib_stream_suw", Name: "StreamSuw", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}
	_ = store.UpsertLibrary(ctx, rmaLib)
	_ = store.UpsertLibrary(ctx, suwLib)

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer func() { _ = mgr.Close() }()

	if _, err := mgr.SyncLibrary(ctx, rmaLib); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SyncLibrary(ctx, suwLib); err != nil {
		t.Fatal(err)
	}

	var rmaBookID, suwBookID string
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE file_id=?`, PrefixRMABook+"B_STREAM").Scan(&rmaBookID)
	_ = store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE file_id=?`, PrefixSuwayomiBook+"2001").Scan(&suwBookID)
	rmaBook, _ := store.BookByID(ctx, rmaBookID)
	suwBook, _ := store.BookByID(ctx, suwBookID)

	// 1. remote_ma pass-through stream returns exact upstream bytes.
	maStream, err := mgr.OpenVirtualBookStream(ctx, rmaLib, rmaBook)
	if err != nil {
		t.Fatalf("OpenVirtualBookStream(remote_ma): %v", err)
	}
	gotMA, err := io.ReadAll(maStream.Body)
	_ = maStream.Body.Close()
	if err != nil || !bytes.Equal(gotMA, wantPayload) {
		t.Fatalf("remote_ma stream got %q err=%v, want %q", gotMA, err, wantPayload)
	}

	// 2. suwayomi stream produces a valid zip.Store .cbz containing all 3 pages.
	suwStream, err := mgr.OpenVirtualBookStream(ctx, suwLib, suwBook)
	if err != nil {
		t.Fatalf("OpenVirtualBookStream(suwayomi): %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(suwStream.FileName), ".cbz") || suwStream.Size != -1 {
		t.Fatalf("unexpected suwayomi stream meta: name=%q size=%d", suwStream.FileName, suwStream.Size)
	}
	cbzBytes, err := io.ReadAll(suwStream.Body)
	_ = suwStream.Body.Close()
	if err != nil {
		t.Fatalf("read suwayomi CBZ stream: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(cbzBytes), int64(len(cbzBytes)))
	if err != nil {
		t.Fatalf("invalid suwayomi CBZ archive: %v", err)
	}
	if len(zr.File) != 3 {
		t.Fatalf("suwayomi CBZ entry count = %d, want 3", len(zr.File))
	}
	for i, f := range zr.File {
		if f.Method != zip.Store {
			t.Fatalf("entry %d method=%d, want zip.Store (%d)", i, f.Method, zip.Store)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %d: %v", i, err)
		}
		pageBytes, _ := io.ReadAll(rc)
		_ = rc.Close()
		if _, err := validateRemoteImageData(pageBytes); err != nil {
			t.Fatalf("entry %d invalid image bytes: %v", i, err)
		}
	}

	// 3. Aborting mid-stream closes cleanly with zero goroutine leaks on Manager.Close().
	baseG := runtime.NumGoroutine()
	abortStream, err := mgr.OpenVirtualBookStream(ctx, suwLib, suwBook)
	if err != nil {
		t.Fatalf("OpenVirtualBookStream(abort): %v", err)
	}
	var head [16]byte
	_, _ = abortStream.Body.Read(head[:])
	_ = abortStream.Body.Close()

	closeStart := time.Now()
	if err := mgr.Close(); err != nil {
		t.Fatalf("Manager.Close after aborted CBZ stream: %v", err)
	}
	if time.Since(closeStart) >= time.Second {
		t.Fatalf("Manager.Close stalled after aborted CBZ stream: %v", time.Since(closeStart))
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > baseG+4 && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(15 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > baseG+4 {
		t.Fatalf("goroutine leak after aborted suwayomi CBZ stream: before=%d after=%d", baseG, afterG)
	}
}
