package ingest

import (
	"os"
	"path/filepath"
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
