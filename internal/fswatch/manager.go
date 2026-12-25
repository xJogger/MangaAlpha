package fswatch

// INVARIANT(§2.6)

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

// LibraryStore reads physical library metadata needed to reconcile active watchers.
type LibraryStore interface {
	LibrariesBasic(ctx context.Context, enabledOnly bool) ([]database.Library, error)
}

// IngestNotifier dispatches coalesced directory refreshes to the ingest coordinator.
type IngestNotifier interface {
	Notify(ctx context.Context, req ingest.NotifyRequest) (ingest.NotifyReceipt, error)
}

// WatcherFactory constructs a platform Watcher for a local library root (injectable for tests).
type WatcherFactory func(libraryID, providerType, rootPath string, cb WatcherCallbacks, logger *slog.Logger) (Watcher, error)

// ManagerOptions customizes timing and hooks on Manager.
type ManagerOptions struct {
	Coalescer            CoalescerOptions
	ProbeFunc            func(rootPath string) localfs.MountProbeResult
	WatcherFactory       WatcherFactory
	EnableStabilityProbe *bool
}

// LibraryWatchStatus summarizes the live filesystem-watch state for a local library.
type LibraryWatchStatus struct {
	LibraryID    string                   `json:"libraryId"`
	RootPath     string                   `json:"rootPath"`
	Active       bool                     `json:"active"`
	Initializing bool                     `json:"initializing"`
	WatchCount   int                      `json:"watchCount"`
	WatchLimit   int                      `json:"watchLimit,omitempty"`
	Degraded     bool                     `json:"degraded"`
	LastError    string                   `json:"lastError,omitempty"`
	LastEventAt  string                   `json:"lastEventAt,omitempty"`
	Probe        localfs.MountProbeResult `json:"probe"`
}

type managedWatcher struct {
	libraryID   string
	rootPath    string
	watcher     Watcher
	probe       localfs.MountProbeResult
	lastEventAt time.Time
	lastError   string
}

// Manager coordinates native OS watchers for all enabled local libraries with watch_enabled=1
// and routes their filtered events through the shared EventCoalescer into ingest.Coordinator.
type Manager struct {
	store          LibraryStore
	notifier       IngestNotifier
	logger         *slog.Logger
	probeFn        func(string) localfs.MountProbeResult
	watcherFactory WatcherFactory
	stability      *LocalStabilityTracker
	coalescer      *EventCoalescer

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	stop   sync.Once

	// syncMu serializes Sync, StopLibrary, and Close.
	// Strict lock order: syncMu -> mu (never acquire syncMu while holding mu). INVARIANT(§2.6)
	syncMu  sync.Mutex
	mu      sync.Mutex
	active  map[string]*managedWatcher
	failed  map[string]LibraryWatchStatus
	libRoot map[string]string
}

// NewManager creates a local filesystem watch manager (call Start/Sync to begin watching).
func NewManager(store LibraryStore, notifier IngestNotifier, logger *slog.Logger, opts ManagerOptions) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	probeFn := opts.ProbeFunc
	if probeFn == nil {
		probeFn = localfs.ProbeMount
	}
	factory := opts.WatcherFactory
	if factory == nil {
		factory = NewWatcher
	}
	useStability := runtime.GOOS == "windows"
	if opts.EnableStabilityProbe != nil {
		useStability = *opts.EnableStabilityProbe
	}

	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		store:          store,
		notifier:       notifier,
		logger:         logger,
		probeFn:        probeFn,
		watcherFactory: factory,
		ctx:            ctx,
		cancel:         cancel,
		active:         make(map[string]*managedWatcher),
		failed:         make(map[string]LibraryWatchStatus),
		libRoot:        make(map[string]string),
	}

	cOpts := opts.Coalescer
	if useStability && cOpts.StabilityProbe == nil {
		recency := cOpts.QuietWindow / 2
		if recency <= 0 {
			recency = DefaultQuietWindow / 2
		}
		if recency > time.Second {
			recency = time.Second
		}
		m.stability = NewLocalStabilityTracker(recency, cOpts.NowFunc)
		cOpts.StabilityProbe = func(probeCtx context.Context, libraryID, relDir string) bool {
			m.mu.Lock()
			root := m.libRoot[libraryID]
			m.mu.Unlock()
			if root == "" {
				return false
			}
			return m.stability.ProbeDir(probeCtx, root, relDir)
		}
	}
	m.coalescer = NewEventCoalescer(m.dispatchBatch, cOpts)
	return m
}

// Start asynchronously reconciles all watch-enabled local libraries so HTTP startup is never blocked.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		syncCtx := m.ctx
		if ctx != nil && ctx.Err() != nil {
			return
		}
		if err := m.Sync(syncCtx); err != nil && m.ctx.Err() == nil {
			m.logger.Warn("initial fswatch sync failed", "error", diagnostics.SanitizeText(err.Error()))
		}
	}()
}

// Sync reconciles active watchers against the current database library list.
func (m *Manager) Sync(ctx context.Context) error {
	if m == nil || m.store == nil {
		return nil
	}
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	if m.ctx.Err() != nil {
		return nil
	}
	if ctx == nil {
		ctx = m.ctx
	}
	libs, err := m.store.LibrariesBasic(ctx, false)
	if err != nil {
		return err
	}
	if m.ctx.Err() != nil {
		return nil
	}

	desired := make(map[string]database.Library)
	for _, lib := range libs {
		if lib.Enabled && lib.IsPhysicalArchive() && lib.EffectiveProvider() == database.ProviderLocal && lib.WatchEnabled && !lib.CryptEnabled && strings.TrimSpace(lib.RootPath) != "" {
			desired[lib.ID] = lib
		}
	}

	// 1. Stop watchers that are no longer desired or whose root path changed.
	var toClose []Watcher
	var clearedRoots []string
	var canceledIDs []string
	m.mu.Lock()
	for libID, mw := range m.active {
		lib, ok := desired[libID]
		if !ok {
			toClose = append(toClose, mw.watcher)
			clearedRoots = append(clearedRoots, mw.rootPath)
			canceledIDs = append(canceledIDs, libID)
			delete(m.active, libID)
			delete(m.libRoot, libID)
			continue
		}
		cleanDesired := filepath.Clean(strings.TrimSpace(lib.RootPath))
		stats := mw.watcher.Stats()
		if mw.rootPath != cleanDesired || stats.Degraded {
			toClose = append(toClose, mw.watcher)
			clearedRoots = append(clearedRoots, mw.rootPath)
			canceledIDs = append(canceledIDs, libID)
			delete(m.active, libID)
			delete(m.libRoot, libID)
		}
	}
	for libID := range m.failed {
		if _, ok := desired[libID]; !ok {
			delete(m.failed, libID)
		}
	}
	m.mu.Unlock()

	for _, libID := range canceledIDs {
		m.coalescer.CancelLibrary(libID)
	}
	for _, w := range toClose {
		_ = w.Close()
	}
	for _, r := range clearedRoots {
		m.stability.ClearPrefix(r)
	}

	// 2. Start watchers for desired libraries not currently active.
	for _, lib := range desired {
		if m.ctx.Err() != nil {
			return m.ctx.Err()
		}
		m.mu.Lock()
		_, alreadyActive := m.active[lib.ID]
		m.mu.Unlock()
		if alreadyActive {
			continue
		}

		cleanRoot := filepath.Clean(strings.TrimSpace(lib.RootPath))
		probe := m.probeFn(cleanRoot)
		if !probe.WatchSupported {
			reason := probe.Reason
			if reason == "" {
				reason = "当前挂载类型不支持本地实时监听。"
			}
			m.logger.Warn("skipping local fswatch for unsupported mount",
				"library_id", lib.ID, "mount_kind", probe.Kind, "fs_type", probe.FSType, "reason", reason)
			m.mu.Lock()
			m.failed[lib.ID] = LibraryWatchStatus{
				LibraryID: lib.ID,
				RootPath:  cleanRoot,
				Degraded:  true,
				LastError: reason,
				Probe:     probe,
			}
			m.mu.Unlock()
			continue
		}

		libID := lib.ID
		watcher, err := m.watcherFactory(libID, database.ProviderLocal, cleanRoot, WatcherCallbacks{
			OnEvent: func(ev Event) {
				m.onWatcherEvent(libID, ev)
			},
			OnOverflow: func() {
				m.onWatcherOverflow(libID)
			},
			OnError: func(wErr error) {
				m.onWatcherError(libID, wErr)
			},
		}, m.logger)
		if err != nil {
			safeErr := diagnostics.SanitizeText(err.Error())
			m.logger.Warn("create local watcher failed", "library_id", libID, "error", safeErr)
			m.mu.Lock()
			m.failed[libID] = LibraryWatchStatus{
				LibraryID: libID,
				RootPath:  cleanRoot,
				Degraded:  true,
				LastError: safeErr,
				Probe:     probe,
			}
			m.mu.Unlock()
			continue
		}
		if err := watcher.Start(m.ctx); err != nil {
			_ = watcher.Close()
			safeErr := diagnostics.SanitizeText(err.Error())
			m.logger.Warn("start local watcher failed", "library_id", libID, "error", safeErr)
			m.mu.Lock()
			m.failed[libID] = LibraryWatchStatus{
				LibraryID: libID,
				RootPath:  cleanRoot,
				Degraded:  true,
				LastError: safeErr,
				Probe:     probe,
			}
			m.mu.Unlock()
			continue
		}

		var replacedWatcher Watcher
		m.mu.Lock()
		if m.ctx.Err() != nil {
			m.mu.Unlock()
			_ = watcher.Close()
			return m.ctx.Err()
		}
		if prev, exists := m.active[libID]; exists && prev != nil {
			replacedWatcher = prev.watcher
		}
		delete(m.failed, libID)
		m.active[libID] = &managedWatcher{
			libraryID: libID,
			rootPath:  cleanRoot,
			watcher:   watcher,
			probe:     probe,
		}
		m.libRoot[libID] = cleanRoot
		m.mu.Unlock()
		if replacedWatcher != nil {
			_ = replacedWatcher.Close()
		}

		m.logger.Info("local filesystem watcher started",
			"library_id", libID, "mount_kind", probe.Kind, "fs_type", probe.FSType)
	}
	return nil
}

// StopLibrary immediately closes any active watcher for libraryID and drops pending coalesced events.
// Calling this synchronously before deleting or hiding a library guarantees Windows handles are released immediately.
func (m *Manager) StopLibrary(libraryID string) {
	if m == nil {
		return
	}
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return
	}
	m.syncMu.Lock()
	defer m.syncMu.Unlock()

	m.mu.Lock()
	mw := m.active[libraryID]
	delete(m.active, libraryID)
	delete(m.failed, libraryID)
	root := m.libRoot[libraryID]
	delete(m.libRoot, libraryID)
	m.mu.Unlock()

	m.coalescer.CancelLibrary(libraryID)
	if mw != nil {
		_ = mw.watcher.Close()
	}
	if root != "" {
		m.stability.ClearPrefix(root)
	}
}

// Statuses returns a thread-safe snapshot of active and degraded watchers keyed by library ID.
func (m *Manager) Statuses() map[string]LibraryWatchStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]LibraryWatchStatus, len(m.active)+len(m.failed))
	for libID, st := range m.failed {
		out[libID] = st
	}
	for libID, mw := range m.active {
		stats := mw.watcher.Stats()
		st := LibraryWatchStatus{
			LibraryID:    libID,
			RootPath:     mw.rootPath,
			Active:       stats.Active,
			Initializing: stats.Initializing,
			WatchCount:   stats.WatchCount,
			WatchLimit:   stats.WatchLimit,
			Degraded:     stats.Degraded,
			LastError:    stats.LastError,
			Probe:        mw.probe,
		}
		if st.LastError == "" && mw.lastError != "" {
			st.LastError = mw.lastError
		}
		if st.LastError != "" {
			st.LastError = diagnostics.SanitizeText(st.LastError)
		}
		if !mw.lastEventAt.IsZero() {
			st.LastEventAt = mw.lastEventAt.UTC().Format(time.RFC3339)
		}
		out[libID] = st
	}
	return out
}

// Close stops all OS watchers, closes the event coalescer, and waits for background goroutines.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.stop.Do(func() {
		m.cancel()
		m.syncMu.Lock()
		m.mu.Lock()
		watchers := make([]Watcher, 0, len(m.active))
		for _, mw := range m.active {
			watchers = append(watchers, mw.watcher)
		}
		clear(m.active)
		clear(m.libRoot)
		m.mu.Unlock()

		for _, w := range watchers {
			_ = w.Close()
		}
		m.syncMu.Unlock()

		m.coalescer.Close()
		m.wg.Wait()
	})
}

func (m *Manager) onWatcherEvent(libraryID string, ev Event) {
	ev.LibraryID = libraryID
	if ev.ProviderType == "" {
		ev.ProviderType = database.ProviderLocal
	}
	if m.coalescer.Add(ev) {
		m.mu.Lock()
		if mw, ok := m.active[libraryID]; ok {
			mw.lastEventAt = time.Now().UTC()
		}
		m.mu.Unlock()
	}
}

func (m *Manager) onWatcherOverflow(libraryID string) {
	m.mu.Lock()
	if mw, ok := m.active[libraryID]; ok {
		mw.lastEventAt = time.Now().UTC()
	}
	m.mu.Unlock()
	m.coalescer.AddOverflow(libraryID, database.ProviderLocal)
}

func (m *Manager) onWatcherError(libraryID string, err error) {
	if err == nil {
		return
	}
	safeErr := diagnostics.SanitizeText(err.Error())
	m.mu.Lock()
	if mw, ok := m.active[libraryID]; ok {
		mw.lastError = safeErr
	}
	m.mu.Unlock()
}

func (m *Manager) dispatchBatch(ctx context.Context, libraryID string, relDirs []string, recursive bool) {
	if m.notifier == nil || len(relDirs) == 0 || ctx.Err() != nil {
		return
	}
	zeroDelay := 0
	_, err := m.notifier.Notify(ctx, ingest.NotifyRequest{
		Source:    "local_watch",
		LibraryID: libraryID,
		Action:    ingest.ActionRefresh,
		Paths:     relDirs,
		Recursive: recursive,
		DelaySec:  &zeroDelay,
	})
	if err != nil && ctx.Err() == nil {
		m.logger.Warn("fswatch notify ingest failed",
			"library_id", libraryID, "paths_count", len(relDirs), "recursive", recursive,
			"error", diagnostics.SanitizeText(err.Error()))
	}
}
