package ingest

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

func TestCoordinatorLocalHungIOTimeoutAndNonBlockingClose(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	seriesDir := filepath.Join(root, "HungSeries")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib-hung", Name: "Hung Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	unblock := make(chan struct{})
	defer close(unblock)

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
		LocalIOTimeout:     80 * time.Millisecond,
	})
	coord.localListDirFn = func(_, _ string) ([]localfs.Entry, error) {
		<-unblock
		return nil, nil
	}

	zero := 0
	receipt, err := coord.Notify(ctx, NotifyRequest{
		Source:    "local_watch",
		LibraryID: lib.ID,
		Paths:     []string{"HungSeries"},
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}

	// Must time out cleanly and transition to StatusFailed instead of stalling forever.
	logEntry := waitIngestTerminal(t, coord, receipt.IngestID)
	if logEntry.Status != StatusFailed {
		t.Fatalf("status = %q, want %q (err=%s)", logEntry.Status, StatusFailed, logEntry.Error)
	}

	// Close() must return immediately even though the abandoned goroutine is still blocked.
	closeDone := make(chan struct{})
	go func() {
		coord.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(1 * time.Second):
		t.Fatal("Coordinator.Close() hung on abandoned local IO goroutine")
	}
}

func TestCoordinatorWatchActiveWriteDeferralDoesNotConsumeRetries(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	seriesDir := filepath.Join(root, "GrowingManga")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Temp download file must be ignored.
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol02.cbz.part"), []byte("temp"), 0o644); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(seriesDir, "Vol01.cbz")
	if err := os.WriteFile(cbzPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	lib := database.Library{
		ID: "lib-grow", Name: "Grow Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	// Configure ONLY 1 normal retry delay so we prove 5 growth cycles did NOT consume retryCount!
	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
		RetryDelays:        []time.Duration{10 * time.Millisecond},
		ActiveWriteDelay:   25 * time.Millisecond,
		MaxActiveWriteWait: 5 * time.Second,
	})
	defer coord.Close()

	var listCalls atomic.Int32
	baseTime := time.Now().UTC().Add(-10 * time.Second)
	coord.localListDirFn = func(rootPath, relDir string) ([]localfs.Entry, error) {
		call := listCalls.Add(1)
		// Call 1: 0 bytes; Calls 2..5: growing by 100 bytes each; Call 6+: stable at 400 bytes.
		var size int64
		var mod time.Time
		switch {
		case call == 1:
			size = 0
			mod = baseTime
		case call <= 5:
			size = int64(call-1) * 100
			mod = baseTime.Add(time.Duration(call) * time.Second)
		default:
			size = 400
			mod = baseTime.Add(5 * time.Second)
		}
		return []localfs.Entry{
			{RelPath: "GrowingManga/Vol02.cbz.part", Name: "Vol02.cbz.part", Size: 12, ModifiedAt: mod},
			{RelPath: "GrowingManga/Vol01.cbz", Name: "Vol01.cbz", Size: size, ModifiedAt: mod},
		}, nil
	}

	zero := 0
	receipt, err := coord.Notify(ctx, NotifyRequest{
		Source:    "watch-agent",
		LibraryID: lib.ID,
		Paths:     []string{"GrowingManga"},
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}

	logEntry := waitIngestTerminal(t, coord, receipt.IngestID)
	if logEntry.Status != StatusSuccess {
		t.Fatalf("status = %q, want %q (err=%s, calls=%d)", logEntry.Status, StatusSuccess, logEntry.Error, listCalls.Load())
	}
	if logEntry.BooksAdded != 1 {
		t.Fatalf("booksAdded = %d, want 1 (temp .part file must be skipped)", logEntry.BooksAdded)
	}
	if gotCalls := listCalls.Load(); gotCalls < 6 {
		t.Fatalf("expected >= 6 list calls across 0-byte + growth cycles, got %d", gotCalls)
	}
}

func TestCoordinatorWatchActiveWriteRespectsMaxWaitCap(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	seriesDir := filepath.Join(root, "StuckZero")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	lib := database.Library{
		ID: "lib-stuck-zero", Name: "Stuck Zero", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
		RetryDelays:        []time.Duration{},
		ActiveWriteDelay:   15 * time.Millisecond,
		MaxActiveWriteWait: 60 * time.Millisecond,
	})
	defer coord.Close()

	zero := 0
	receipt, err := coord.Notify(ctx, NotifyRequest{
		Source:    "clouddrive2",
		LibraryID: lib.ID,
		Paths:     []string{"StuckZero"},
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}

	logEntry := waitIngestTerminal(t, coord, receipt.IngestID)
	if logEntry.Status != StatusFailed {
		t.Fatalf("status = %q, want %q after MaxActiveWriteWait cap", logEntry.Status, StatusFailed)
	}
}

func TestCoordinatorWatchDefersFirstSeenFreshlyModifiedFile(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	seriesDir := filepath.Join(root, "FreshCopy")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	lib := database.Library{
		ID: "lib-fresh", Name: "Fresh Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
		RetryDelays:        []time.Duration{10 * time.Millisecond},
		ActiveWriteDelay:   40 * time.Millisecond,
		MaxActiveWriteWait: 5 * time.Second,
	})
	defer coord.Close()

	var listCalls atomic.Int32
	stableMod := time.Now().UTC().Add(-5 * time.Second)
	coord.localListDirFn = func(rootPath, relDir string) ([]localfs.Entry, error) {
		call := listCalls.Add(1)
		// Call 1 sees a non-empty file modified right now (still being copied);
		// Call 2 sees the file grew; Call 3+ sees the file stabilized.
		switch call {
		case 1:
			return []localfs.Entry{{RelPath: "FreshCopy/Vol01.cbz", Name: "Vol01.cbz", Size: 1024, ModifiedAt: time.Now().UTC()}}, nil
		case 2:
			return []localfs.Entry{{RelPath: "FreshCopy/Vol01.cbz", Name: "Vol01.cbz", Size: 4096, ModifiedAt: stableMod}}, nil
		default:
			return []localfs.Entry{{RelPath: "FreshCopy/Vol01.cbz", Name: "Vol01.cbz", Size: 4096, ModifiedAt: stableMod}}, nil
		}
	}

	zero := 0
	receipt, err := coord.Notify(ctx, NotifyRequest{
		Source:    "watch-agent",
		LibraryID: lib.ID,
		Paths:     []string{"FreshCopy"},
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	logEntry := waitIngestTerminal(t, coord, receipt.IngestID)
	if logEntry.Status != StatusSuccess || logEntry.BooksAdded != 1 {
		t.Fatalf("logEntry = %+v", logEntry)
	}
	if got := listCalls.Load(); got < 3 {
		t.Fatalf("expected >= 3 list calls (defer freshly modified first observation + growth), got %d", got)
	}
}

func TestCoordinatorDeleteChildFileWithMissingParentClearsOrphan(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	keepDir := filepath.Join(root, "KeepSeries")
	goneDir := filepath.Join(root, "GoneSeries")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keepDir, "Keep01.cbz"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goneDir, "Vol01.cbz"), []byte("gone"), 0o644); err != nil {
		t.Fatal(err)
	}

	lib := database.Library{
		ID: "lib-del-child", Name: "Del Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
	})
	defer coord.Close()

	zero := 0
	initReceipt, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: lib.ID,
		Paths:     []string{"KeepSeries", "GoneSeries"},
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := waitIngestTerminal(t, coord, initReceipt.IngestID); res.Status != StatusSuccess || res.BooksAdded != 2 {
		t.Fatalf("initial ingest = %+v", res)
	}

	// Remove both parent dir and child file, then notify ONLY the child comic file path.
	if err := os.RemoveAll(goneDir); err != nil {
		t.Fatal(err)
	}
	delReceipt, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: lib.ID,
		Paths:     []string{"GoneSeries/Vol01.cbz"},
		Action:    ActionDelete,
		DelaySec:  &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	delLog := waitIngestTerminal(t, coord, delReceipt.IngestID)
	if delLog.Status != StatusSuccess || delLog.BooksRemoved != 1 {
		t.Fatalf("delete child+parent ingest = %+v, want BooksRemoved=1", delLog)
	}
	var remaining int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM books WHERE library_id=?`, lib.ID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining books = %d, want 1 (orphan must be cleared)", remaining)
	}
}

type captureOfflineScraper struct {
	mu  sync.Mutex
	ids []string
}

func (s *captureOfflineScraper) ScrapeSeriesIDsOffline(_ context.Context, seriesIDs []string) {
	s.mu.Lock()
	s.ids = append(s.ids, seriesIDs...)
	s.mu.Unlock()
}

func (s *captureOfflineScraper) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ids...)
}

func TestCoordinatorHiddenUnionParentRefreshesUnionAndSkipsInvalidMemberScrape(t *testing.T) {
	t.Parallel()
	store := openIngestTestStore(t)
	ctx := t.Context()

	root := t.TempDir()
	seriesDir := filepath.Join(root, "MemberManga")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), []byte("cbz"), 0o644); err != nil {
		t.Fatal(err)
	}

	memberLib := database.Library{
		ID: "lib-phys-member", Name: "Member Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, memberLib); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Hidden Union", false, []string{memberLib.ID})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &disabled, nil); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 15 * time.Millisecond,
	})
	defer coord.Close()
	scraper := &captureOfflineScraper{}
	coord.SetScraper(scraper)

	zero := 0
	triggerScrape := true
	receipt, err := coord.Notify(ctx, NotifyRequest{
		LibraryID:     memberLib.ID,
		Paths:         []string{"MemberManga"},
		DelaySec:      &zero,
		TriggerScrape: &triggerScrape,
	})
	if err != nil {
		t.Fatal(err)
	}
	logEntry := waitIngestTerminal(t, coord, receipt.IngestID)
	if logEntry.Status != StatusSuccess || logEntry.ScrapeTriggered {
		t.Fatalf("ingest with hidden parent union = %+v, want success + scrapeTriggered=false", logEntry)
	}
	if scraped := scraper.snapshot(); len(scraped) != 0 {
		t.Fatalf("hidden parent union must NOT dispatch member or hidden union micro-scrape, got %v", scraped)
	}
	// Hidden union materialized tables MUST stay synchronized with member ingest.
	var unionBooks int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBooks); err != nil {
		t.Fatal(err)
	}
	if unionBooks != 1 {
		t.Fatalf("hidden union library must stay materialized on member ingest, got %d books, want 1", unionBooks)
	}

	// Re-enable union and ingest a second volume -> MUST dispatch union series ID to offline micro-scrape.
	enabled := true
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &enabled, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol02.cbz"), []byte("cbz2"), 0o644); err != nil {
		t.Fatal(err)
	}
	receipt2, err := coord.Notify(ctx, NotifyRequest{
		LibraryID:     memberLib.ID,
		Paths:         []string{"MemberManga"},
		DelaySec:      &zero,
		TriggerScrape: &triggerScrape,
	})
	if err != nil {
		t.Fatal(err)
	}
	logEntry2 := waitIngestTerminal(t, coord, receipt2.IngestID)
	if logEntry2.Status != StatusSuccess || !logEntry2.ScrapeTriggered {
		t.Fatalf("ingest with enabled parent union = %+v, want success + scrapeTriggered=true", logEntry2)
	}
	scraped := scraper.snapshot()
	if len(scraped) != 1 {
		t.Fatalf("expected 1 union series dispatched to micro-scrape, got %v", scraped)
	}
	var scrapedLibID string
	if err := store.DB().QueryRowContext(ctx, `SELECT library_id FROM series WHERE id=?`, scraped[0]).Scan(&scrapedLibID); err != nil || scrapedLibID != unionLib.ID {
		t.Fatalf("scraped series %q belongs to library %q (err=%v), want union %q", scraped[0], scrapedLibID, err, unionLib.ID)
	}
}
