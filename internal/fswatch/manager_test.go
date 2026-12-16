package fswatch

import (
	"context"
	"log/slog"
	"sync"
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
