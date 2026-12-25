package fswatch

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

type stubLibraryStore struct {
	mu   sync.Mutex
	libs []database.Library
}

func (s *stubLibraryStore) LibrariesBasic(_ context.Context, _ bool) ([]database.Library, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]database.Library, len(s.libs))
	copy(out, s.libs)
	return out, nil
}

func (s *stubLibraryStore) set(libs []database.Library) {
	s.mu.Lock()
	s.libs = libs
	s.mu.Unlock()
}

type stubIngestNotifier struct {
	mu   sync.Mutex
	reqs []ingest.NotifyRequest
	ch   chan ingest.NotifyRequest
}

func (n *stubIngestNotifier) Notify(_ context.Context, req ingest.NotifyRequest) (ingest.NotifyReceipt, error) {
	n.mu.Lock()
	n.reqs = append(n.reqs, req)
	n.mu.Unlock()
	select {
	case n.ch <- req:
	default:
	}
	return ingest.NotifyReceipt{IngestID: "ing_test", Status: ingest.StatusQueued}, nil
}

type fakeWatcher struct {
	mu     sync.Mutex
	cb     WatcherCallbacks
	active bool
	closed bool
}

func (w *fakeWatcher) Start(_ context.Context) error {
	w.mu.Lock()
	w.active = true
	w.mu.Unlock()
	return nil
}

func (w *fakeWatcher) Close() error {
	w.mu.Lock()
	w.active = false
	w.closed = true
	w.mu.Unlock()
	return nil
}

func (w *fakeWatcher) Stats() WatcherStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WatcherStats{Active: w.active, WatchCount: 1}
}

func TestManagerSyncStartStopAndMountProbeGuard(t *testing.T) {
	t.Parallel()
	dir1 := t.TempDir()
	dir2 := t.TempDir()

	store := &stubLibraryStore{
		libs: []database.Library{
			{ID: "lib-ok", Name: "OK", ProviderType: database.ProviderLocal, RootPath: dir1, Enabled: true, WatchEnabled: true},
			{ID: "lib-smb", Name: "SMB", ProviderType: database.ProviderLocal, RootPath: dir2, Enabled: true, WatchEnabled: true},
			{ID: "lib-off", Name: "Off", ProviderType: database.ProviderLocal, RootPath: dir1, Enabled: true, WatchEnabled: false},
		},
	}
	notifier := &stubIngestNotifier{ch: make(chan ingest.NotifyRequest, 8)}

	var createdMu sync.Mutex
	created := make(map[string]*fakeWatcher)
	enableProbe := false
	mgr := NewManager(store, notifier, nil, ManagerOptions{
		Coalescer: CoalescerOptions{
			QuietWindow: 20 * time.Millisecond,
			MaxWindow:   60 * time.Millisecond,
		},
		EnableStabilityProbe: &enableProbe,
		ProbeFunc: func(rootPath string) localfs.MountProbeResult {
			if rootPath == dir2 {
				return localfs.MountProbeResult{
					Kind:           localfs.MountKindNetworkSMB,
					WatchSupported: false,
					Reason:         "SMB 不支持本地监听",
				}
			}
			return localfs.MountProbeResult{
				Kind:           localfs.MountKindLocalNative,
				FSType:         "ext4",
				ResolvedRoot:   rootPath,
				WatchSupported: true,
			}
		},
		WatcherFactory: func(libraryID, _, _ string, cb WatcherCallbacks, _ *slog.Logger) (Watcher, error) {
			fw := &fakeWatcher{cb: cb}
			createdMu.Lock()
			created[libraryID] = fw
			createdMu.Unlock()
			return fw, nil
		},
	})
	defer mgr.Close()

	if err := mgr.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	statuses := mgr.Statuses()
	if !statuses["lib-ok"].Active || statuses["lib-ok"].Degraded {
		t.Fatalf("lib-ok status = %+v, want active", statuses["lib-ok"])
	}
	if statuses["lib-smb"].Active || !statuses["lib-smb"].Degraded {
		t.Fatalf("lib-smb status = %+v, want degraded/inactive", statuses["lib-smb"])
	}
	if _, exists := statuses["lib-off"]; exists {
		t.Fatalf("lib-off should not have watch status: %+v", statuses["lib-off"])
	}

	// Emit an event from lib-ok and verify it reaches ingest.Coordinator with source="local_watch".
	createdMu.Lock()
	fw := created["lib-ok"]
	createdMu.Unlock()
	fw.cb.OnEvent(Event{RelPath: "MangaA/Vol01.cbz", Op: OpModify})

	select {
	case req := <-notifier.ch:
		if req.Source != "local_watch" || req.LibraryID != "lib-ok" || len(req.Paths) != 1 || req.Paths[0] != "MangaA" {
			t.Fatalf("unexpected notify request: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for manager to dispatch ingest notify")
	}

	// Disabling library in DB and re-syncing stops the watcher cleanly.
	store.set([]database.Library{
		{ID: "lib-ok", Name: "OK", ProviderType: database.ProviderLocal, RootPath: dir1, Enabled: false, WatchEnabled: true},
	})
	if err := mgr.Sync(context.Background()); err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	fw.mu.Lock()
	closed := fw.closed
	fw.mu.Unlock()
	if !closed {
		t.Fatal("expected watcher for disabled library to be closed on Sync")
	}
}

type countingFakeWatcher struct {
	mu       sync.Mutex
	active   bool
	closed   bool
	closeFn  func()
	startDly time.Duration
}

func (w *countingFakeWatcher) Start(_ context.Context) error {
	if w.startDly > 0 {
		time.Sleep(w.startDly)
	}
	w.mu.Lock()
	w.active = true
	w.mu.Unlock()
	return nil
}

func (w *countingFakeWatcher) Close() error {
	w.mu.Lock()
	already := w.closed
	w.active = false
	w.closed = true
	w.mu.Unlock()
	if !already && w.closeFn != nil {
		w.closeFn()
	}
	return nil
}

func (w *countingFakeWatcher) Stats() WatcherStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WatcherStats{Active: w.active, WatchCount: 1}
}

func TestManagerConcurrentSyncStopLibraryAndCloseNoLeak(t *testing.T) {
	t.Parallel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirDel := t.TempDir()

	store := &stubLibraryStore{
		libs: []database.Library{
			{ID: "lib-a", Name: "A", ProviderType: database.ProviderLocal, RootPath: dirA, Enabled: true, WatchEnabled: true},
			{ID: "lib-b", Name: "B", ProviderType: database.ProviderLocal, RootPath: dirB, Enabled: true, WatchEnabled: true},
			{ID: "lib-del", Name: "Del", ProviderType: database.ProviderLocal, RootPath: dirDel, Enabled: true, WatchEnabled: true},
		},
	}

	var createdCount atomic.Int64
	var closedCount atomic.Int64
	var openCount atomic.Int64

	enableProbe := false
	mgr := NewManager(store, &stubIngestNotifier{ch: make(chan ingest.NotifyRequest, 16)}, nil, ManagerOptions{
		Coalescer: CoalescerOptions{
			QuietWindow: 15 * time.Millisecond,
			MaxWindow:   45 * time.Millisecond,
		},
		EnableStabilityProbe: &enableProbe,
		ProbeFunc: func(rootPath string) localfs.MountProbeResult {
			time.Sleep(time.Millisecond)
			return localfs.MountProbeResult{
				Kind:           localfs.MountKindLocalNative,
				FSType:         "ext4",
				ResolvedRoot:   rootPath,
				WatchSupported: true,
			}
		},
		WatcherFactory: func(_, _, _ string, _ WatcherCallbacks, _ *slog.Logger) (Watcher, error) {
			createdCount.Add(1)
			openCount.Add(1)
			return &countingFakeWatcher{
				startDly: time.Millisecond,
				closeFn: func() {
					closedCount.Add(1)
					openCount.Add(-1)
				},
			}, nil
		},
	})

	// Phase 1: High-concurrency Sync + StopLibrary while deleting lib-del from DB.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				_ = mgr.Sync(context.Background())
				_ = mgr.Statuses()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 6; j++ {
			mgr.StopLibrary("lib-a")
			time.Sleep(time.Millisecond)
		}
	}()
	// Simulate deleteLibrary sequence: StopLibrary -> remove from DB -> StopLibrary again.
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(3 * time.Millisecond)
		mgr.StopLibrary("lib-del")
		store.set([]database.Library{
			{ID: "lib-a", Name: "A", ProviderType: database.ProviderLocal, RootPath: dirA, Enabled: true, WatchEnabled: true},
			{ID: "lib-b", Name: "B", ProviderType: database.ProviderLocal, RootPath: dirB, Enabled: false, WatchEnabled: true},
		})
		mgr.StopLibrary("lib-del")
	}()
	wg.Wait()

	// Final Sync confirms disabled lib-b and deleted lib-del are never resurrected.
	if err := mgr.Sync(context.Background()); err != nil {
		t.Fatalf("final Sync: %v", err)
	}
	st := mgr.Statuses()
	if _, exists := st["lib-del"]; exists {
		t.Fatalf("deleted lib-del was resurrected as ghost watcher: %+v", st["lib-del"])
	}
	if _, exists := st["lib-b"]; exists {
		t.Fatalf("disabled lib-b was resurrected as ghost watcher: %+v", st["lib-b"])
	}
	if !st["lib-a"].Active {
		t.Fatalf("expected lib-a active, got %+v", st["lib-a"])
	}
	if open := openCount.Load(); open != 1 {
		t.Fatalf("expected exactly 1 open watcher (lib-a), got %d (created=%d closed=%d)", open, createdCount.Load(), closedCount.Load())
	}

	// Phase 2: Race Sync + StopLibrary directly against Close().
	var closeWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		closeWG.Add(1)
		go func(idx int) {
			defer closeWG.Done()
			for j := 0; j < 6; j++ {
				if idx%2 == 0 {
					_ = mgr.Sync(context.Background())
				} else {
					mgr.StopLibrary("lib-a")
				}
			}
		}(i)
	}
	time.Sleep(2 * time.Millisecond)
	mgr.Close()
	closeWG.Wait()

	if created, closed, open := createdCount.Load(), closedCount.Load(), openCount.Load(); created == 0 || created != closed || open != 0 {
		t.Fatalf("watcher leak detected after Close: created=%d closed=%d open=%d", created, closed, open)
	}
	if remaining := mgr.Statuses(); len(remaining) != 0 {
		t.Fatalf("expected zero active/failed watchers after Close, got %+v", remaining)
	}
}

func TestManager_SyncSkipsCryptEnabledLibraries(t *testing.T) {
	dirPlain := t.TempDir()
	dirCrypt := t.TempDir()
	store := &stubLibraryStore{
		libs: []database.Library{
			{ID: "lib-plain", Name: "Plain", ProviderType: database.ProviderLocal, RootPath: dirPlain, Enabled: true, WatchEnabled: true, CryptEnabled: false},
			{ID: "lib-crypt", Name: "Crypt", ProviderType: database.ProviderLocal, RootPath: dirCrypt, Enabled: true, WatchEnabled: true, CryptEnabled: true},
		},
	}
	enableProbe := false
	mgr := NewManager(store, &stubIngestNotifier{ch: make(chan ingest.NotifyRequest, 4)}, nil, ManagerOptions{
		EnableStabilityProbe: &enableProbe,
		ProbeFunc: func(rootPath string) localfs.MountProbeResult {
			return localfs.MountProbeResult{Kind: localfs.MountKindLocalNative, FSType: "ext4", ResolvedRoot: rootPath, WatchSupported: true}
		},
		WatcherFactory: func(_, _, _ string, _ WatcherCallbacks, _ *slog.Logger) (Watcher, error) {
			return &countingFakeWatcher{}, nil
		},
	})
	defer mgr.Close()

	if err := mgr.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	st := mgr.Statuses()
	if !st["lib-plain"].Active {
		t.Fatalf("expected lib-plain watcher active, got %+v", st["lib-plain"])
	}
	if _, exists := st["lib-crypt"]; exists {
		t.Fatalf("encrypted local library must never start fswatch: %+v", st["lib-crypt"])
	}

	// Toggling CryptEnabled=true on an already watched library must stop its watcher on Sync.
	store.set([]database.Library{
		{ID: "lib-plain", Name: "Plain", ProviderType: database.ProviderLocal, RootPath: dirPlain, Enabled: true, WatchEnabled: true, CryptEnabled: true},
	})
	if err := mgr.Sync(context.Background()); err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if len(mgr.Statuses()) != 0 {
		t.Fatalf("expected watcher stopped after CryptEnabled=true, got %+v", mgr.Statuses())
	}
}
