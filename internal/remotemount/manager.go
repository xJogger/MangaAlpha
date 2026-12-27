// Remote mount lifecycle manager: zero startup I/O, pinned-origin clients, and bounded Close().

package remotemount

// INVARIANT(§5.1, §5.15)

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

type accountConnSpec struct {
	kind          string
	baseURL       string
	authMode      string
	username      string
	secret        string
	insecureTLS   bool
	ratePerSecond float64
}

type mediaFlight struct {
	done    chan struct{}
	val     any
	err     error
	waiters int
	cancel  context.CancelFunc
	promote func()
	lowPrio bool
}

type accountRuntime struct {
	spec          accountConnSpec
	controlClient *http.Client
	streamClient  *http.Client
	mediaClient   *http.Client
	limiter       *netlimit.DualChannelLimiter
	pageSem       chan struct{}
	sf            singleflight.Group

	mediaSFMu    sync.Mutex
	mediaFlights map[string]*mediaFlight

	unlockMu         sync.Mutex
	unlockTimestamps []time.Time

	authMu        sync.Mutex
	sessionCookie string
	bearerToken   string
	refreshToken  string
	bearerExpiry  time.Time
}

func (rt *accountRuntime) allowUnlockAttempt(now time.Time, maxPerMinute int) bool {
	if maxPerMinute <= 0 {
		maxPerMinute = DefaultUnlockRateLimitPerMinute
	}
	cutoff := now.Add(-time.Minute)
	rt.unlockMu.Lock()
	defer rt.unlockMu.Unlock()
	kept := rt.unlockTimestamps[:0]
	for _, ts := range rt.unlockTimestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxPerMinute {
		rt.unlockTimestamps = kept
		return false
	}
	rt.unlockTimestamps = append(kept, now)
	return true
}

func (rt *accountRuntime) closeIdle() {
	if rt == nil {
		return
	}
	if rt.controlClient != nil {
		rt.controlClient.CloseIdleConnections()
	}
	if rt.streamClient != nil {
		rt.streamClient.CloseIdleConnections()
	}
	if rt.mediaClient != nil {
		rt.mediaClient.CloseIdleConnections()
	}
}

func (rt *accountRuntime) waitRate(ctx context.Context) error {
	if rt == nil || rt.limiter == nil {
		return ctx.Err()
	}
	return rt.limiter.Wait(ctx)
}

func (rt *accountRuntime) acquirePageSlot(ctx context.Context) (func(), error) {
	if rt == nil || rt.pageSem == nil {
		return func() {}, ctx.Err()
	}
	select {
	case rt.pageSem <- struct{}{}:
		return func() { <-rt.pageSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type accountWatcher struct {
	kind     string
	spec     accountConnSpec
	libIDs   []string
	targetID map[string]string
	cancel   context.CancelFunc
}

func accountConnSpecForAccount(acct database.RemoteAccount) accountConnSpec {
	ratePerSec := acct.RatePerSecond
	if ratePerSec <= 0 || math.IsNaN(ratePerSec) || math.IsInf(ratePerSec, 0) {
		ratePerSec = 6
	}
	return accountConnSpec{
		kind:          acct.Kind,
		baseURL:       strings.TrimRight(strings.TrimSpace(acct.BaseURL), "/"),
		authMode:      acct.AuthMode,
		username:      acct.Username,
		secret:        acct.Secret,
		insecureTLS:   acct.InsecureTLS,
		ratePerSecond: ratePerSec,
	}
}

type cachedVirtualPage struct {
	page       VirtualPage
	remotePath string
}

// Manager coordinates remote_ma and suwayomi catalog synchronization, background watchers,
// and on-demand virtual page/cover/stream retrieval.
type Manager struct {
	store    *database.Store
	cacheMgr *cache.Manager
	logger   *slog.Logger
	cfg      managerConfig

	lifeMu     sync.Mutex
	rootCtx    context.Context
	rootCancel context.CancelFunc
	started    bool
	closed     bool
	refreshCh  chan struct{}
	watchers   map[string]*accountWatcher
	wg         sync.WaitGroup

	rtMu     sync.Mutex
	runtimes map[string]*accountRuntime

	syncMu    sync.Mutex
	libLocks  map[string]*sync.Mutex
	suwLastTS map[string]int64

	metaCacheMu     sync.RWMutex
	pageListCache   map[string][]cachedVirtualPage
	suwThumbCache   map[string]string
	seriesCoverRevs map[string]string
}

// New constructs a Manager without performing any network I/O or spawning background goroutines.
func New(store *database.Store, cacheMgr *cache.Manager, logger *slog.Logger, opts ...Option) *Manager {
	cfg := defaultManagerConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	rootCtx, rootCancel := context.WithCancel(context.Background())
	return &Manager{
		store:           store,
		cacheMgr:        cacheMgr,
		logger:          logger,
		cfg:             cfg,
		rootCtx:         rootCtx,
		rootCancel:      rootCancel,
		refreshCh:       make(chan struct{}, 1),
		watchers:        make(map[string]*accountWatcher),
		runtimes:        make(map[string]*accountRuntime),
		libLocks:        make(map[string]*sync.Mutex),
		suwLastTS:       make(map[string]int64),
		pageListCache:   make(map[string][]cachedVirtualPage),
		suwThumbCache:   make(map[string]string),
		seriesCoverRevs: make(map[string]string),
	}
}

// Start schedules background account watchers bound to ctx after the configured startup delay.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.lifeMu.Lock()
	if m.started || m.closed {
		m.lifeMu.Unlock()
		return
	}
	m.started = true
	rootCtx := m.rootCtx
	rootCancel := m.rootCancel
	m.wg.Add(2)
	m.lifeMu.Unlock()

	// Propagate parent context cancellation into m.rootCtx without spawning a dangling watcher.
	go func() {
		defer m.wg.Done()
		select {
		case <-ctx.Done():
			rootCancel()
		case <-rootCtx.Done():
		}
	}()

	go m.runCoordinator(rootCtx)
}

// RefreshWatchers asks the background coordinator to reconcile active account watchers immediately.
func (m *Manager) RefreshWatchers() {
	if m == nil {
		return
	}
	select {
	case m.refreshCh <- struct{}{}:
	default:
	}
}

// Close cancels all active watchers, SSE connections, pollers, and in-flight streams,
// waiting until every background goroutine exits cleanly.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.lifeMu.Lock()
	if !m.closed {
		m.closed = true
		m.rootCancel()
		for _, w := range m.watchers {
			if w != nil && w.cancel != nil {
				w.cancel()
			}
		}
		clear(m.watchers)
	}
	m.lifeMu.Unlock()

	m.rtMu.Lock()
	for _, rt := range m.runtimes {
		rt.closeIdle()
	}
	clear(m.runtimes)
	m.rtMu.Unlock()

	m.wg.Wait()
	return nil
}

func (m *Manager) runCoordinator(ctx context.Context) {
	defer m.wg.Done()
	if m.cfg.startupDelay > 0 {
		timer := time.NewTimer(m.cfg.startupDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return
	}
	m.reconcileWatchers(ctx)

	reconcileTick := time.NewTicker(time.Minute)
	defer reconcileTick.Stop()
	for {
		select {
		case <-ctx.Done():
			m.stopAllWatchers()
			return
		case <-m.refreshCh:
			m.reconcileWatchers(ctx)
		case <-reconcileTick.C:
			m.reconcileWatchers(ctx)
		}
	}
}

func (m *Manager) stopAllWatchers() {
	m.lifeMu.Lock()
	for id, w := range m.watchers {
		if w != nil && w.cancel != nil {
			w.cancel()
		}
		delete(m.watchers, id)
	}
	m.lifeMu.Unlock()
}

func (m *Manager) reconcileWatchers(ctx context.Context) {
	if m.store == nil || ctx.Err() != nil {
		return
	}
	libs, err := m.store.LibrariesBasic(ctx, true)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Warn("load libraries for remote watchers", "error", err)
		}
		return
	}

	type desiredGroup struct {
		kind      string
		libs      []database.Library
		libIDs    []string
		targetMap map[string]string
	}
	desired := make(map[string]*desiredGroup)
	for _, lib := range libs {
		if !lib.Enabled || !lib.IsRemoteMount() {
			continue
		}
		acctID := strings.TrimSpace(lib.RemoteAccountID)
		targetID := strings.TrimSpace(lib.RemoteTargetID)
		if acctID == "" || targetID == "" {
			continue
		}
		kind := database.RemoteAccountKindMangaAlpha
		if lib.EffectiveProvider() == database.ProviderSuwayomi {
			kind = database.RemoteAccountKindSuwayomi
		}
		grp, ok := desired[acctID]
		if !ok {
			grp = &desiredGroup{kind: kind, targetMap: make(map[string]string)}
			desired[acctID] = grp
		}
		grp.libs = append(grp.libs, lib)
		grp.libIDs = append(grp.libIDs, lib.ID)
		grp.targetMap[lib.ID] = targetID
	}
	for _, grp := range desired {
		slices.Sort(grp.libIDs)
	}

	desiredSpecs := make(map[string]accountConnSpec, len(desired))
	for acctID := range desired {
		acct, loadErr := m.store.RemoteAccountSecret(ctx, acctID)
		if loadErr != nil {
			continue
		}
		desiredSpecs[acctID] = accountConnSpecForAccount(acct)
	}

	m.lifeMu.Lock()
	if m.closed || ctx.Err() != nil {
		m.lifeMu.Unlock()
		return
	}

	// Stop watchers for accounts with zero enabled remote libraries, changed credentials/URL, or changed library sets.
	for acctID, existing := range m.watchers {
		grp, ok := desired[acctID]
		wantSpec, hasSpec := desiredSpecs[acctID]
		if !ok || !hasSpec || existing.kind != grp.kind || existing.spec != wantSpec ||
			!slices.Equal(existing.libIDs, grp.libIDs) || !stringMapEqual(existing.targetID, grp.targetMap) {
			if existing.cancel != nil {
				existing.cancel()
			}
			delete(m.watchers, acctID)
		}
	}

	// Start watchers for active accounts.
	for acctID, grp := range desired {
		wantSpec, hasSpec := desiredSpecs[acctID]
		if !hasSpec {
			continue
		}
		if _, running := m.watchers[acctID]; running {
			continue
		}
		watchCtx, watchCancel := context.WithCancel(ctx)
		m.watchers[acctID] = &accountWatcher{
			kind:     grp.kind,
			spec:     wantSpec,
			libIDs:   slices.Clone(grp.libIDs),
			targetID: cloneStringMap(grp.targetMap),
			cancel:   watchCancel,
		}
		libsCopy := slices.Clone(grp.libs)
		switch grp.kind {
		case database.RemoteAccountKindMangaAlpha:
			for _, lib := range libsCopy {
				m.wg.Add(1)
				go m.runRemoteMASSEWatcher(watchCtx, acctID, lib)
			}
		case database.RemoteAccountKindSuwayomi:
			m.wg.Add(1)
			go m.runSuwayomiPollWatcher(watchCtx, acctID, libsCopy)
		}
	}
	m.lifeMu.Unlock()

	// Evict and close idle pools for accounts removed, disabled, or reconfigured.
	var staleRuntimes []*accountRuntime
	m.rtMu.Lock()
	for acctID, rt := range m.runtimes {
		wantSpec, active := desiredSpecs[acctID]
		if !active || rt == nil || rt.spec != wantSpec {
			if rt != nil {
				staleRuntimes = append(staleRuntimes, rt)
			}
			delete(m.runtimes, acctID)
		}
	}
	m.rtMu.Unlock()
	for _, rt := range staleRuntimes {
		rt.closeIdle()
	}
}

func (m *Manager) triggerRemoteMASync(ctx context.Context, libraryID string) {
	if ctx.Err() != nil {
		return
	}
	freshLib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil || !freshLib.Enabled {
		return
	}
	if _, syncErr := m.SyncLibrary(ctx, freshLib); syncErr != nil && ctx.Err() == nil && !errors.Is(syncErr, context.Canceled) {
		m.logger.Warn("remote_ma SSE triggered sync failed", "library", libraryID, "error", syncErr)
	}
}

func isSSEHeartbeatEvent(ev maSSEEvent) bool {
	return strings.EqualFold(ev.Event, "ping") || strings.EqualFold(ev.Event, "heartbeat")
}

func (m *Manager) runRemoteMASSEWatcher(ctx context.Context, accountID string, lib database.Library) {
	defer m.wg.Done()
	ctx = netlimit.WithLowPriority(ctx)
	backoff := m.cfg.sseBackoffMin
	if backoff <= 0 {
		backoff = DefaultSSEBackoffMin
	}
	maxBackoff := m.cfg.sseBackoffMax
	if maxBackoff < backoff {
		maxBackoff = backoff
	}

	var (
		lastEventID  string
		hadConnected bool
		needCatchUp  bool
	)

	for ctx.Err() == nil {
		connectedAt := time.Now()
		var connected bool
		nextEventID, streamErr := m.runRemoteMASSEOnce(ctx, accountID, lib, lastEventID, needCatchUp, func() {
			connected = true
		})
		if nextEventID != "" {
			lastEventID = nextEventID
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(streamErr, ErrSelfMountLoop) || errors.Is(streamErr, ErrMountCycleDetected) {
			m.logger.Warn("remote_ma SSE watcher halted on mount loop error", "library", lib.ID, "error", streamErr)
			return
		}
		if connected {
			hadConnected = true
			needCatchUp = lastEventID == ""
		} else if hadConnected {
			needCatchUp = lastEventID == ""
		}
		if time.Since(connectedAt) >= 30*time.Second {
			backoff = m.cfg.sseBackoffMin
		}
		wait := addJitter(backoff)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

type sseSessionState struct {
	delay       time.Duration
	timer       *time.Timer
	ch          <-chan time.Time
	pendingSync bool
	lastEventID string
}

func (s *sseSessionState) stop() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
		s.ch = nil
	}
}

func (s *sseSessionState) arm() {
	s.pendingSync = true
	if s.timer == nil {
		s.timer = time.NewTimer(s.delay)
		s.ch = s.timer.C
		return
	}
	s.timer.Reset(s.delay)
}

func (s *sseSessionState) observeEvent(ev maSSEEvent) {
	if ev.ID != "" {
		s.lastEventID = ev.ID
	}
	if !isSSEHeartbeatEvent(ev) {
		s.arm()
	}
}

func (s *sseSessionState) drainEvents(eventCh <-chan maSSEEvent) {
	for {
		select {
		case ev, ok := <-eventCh:
			if !ok {
				return
			}
			if ev.ID != "" {
				s.lastEventID = ev.ID
			}
			if !isSSEHeartbeatEvent(ev) {
				s.pendingSync = true
			}
		default:
			return
		}
	}
}

func isMountLoopErr(err error) bool {
	return errors.Is(err, ErrSelfMountLoop) || errors.Is(err, ErrMountCycleDetected)
}

func (m *Manager) runRemoteMASSEOnce(
	ctx context.Context,
	accountID string,
	lib database.Library,
	lastEventID string,
	catchUpOnConnect bool,
	onConnected func(),
) (string, error) {
	delay := m.cfg.sseEventDebounce
	if delay <= 0 {
		delay = sseEventSyncDebounce
	}
	st := &sseSessionState{delay: delay, lastEventID: lastEventID}
	defer st.stop()

	connectedCh := make(chan struct{}, 1)
	eventCh := make(chan maSSEEvent, 8)
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- m.streamRemoteMAEvents(streamCtx, accountID, lib.RemoteTargetID, lastEventID, eventCh, func() {
			if onConnected != nil {
				onConnected()
			}
			select {
			case connectedCh <- struct{}{}:
			default:
			}
		})
	}()

	for {
		select {
		case <-ctx.Done():
			streamCancel()
			if err := <-errCh; err != nil {
				return st.lastEventID, err
			}
			return st.lastEventID, ctx.Err()
		case <-connectedCh:
			if catchUpOnConnect {
				catchUpOnConnect = false
				st.arm()
			}
		case ev, ok := <-eventCh:
			if ok {
				st.observeEvent(ev)
			}
		case <-st.ch:
			st.stop()
			st.pendingSync = false
			m.triggerRemoteMASync(ctx, lib.ID)
		case streamErr := <-errCh:
			st.drainEvents(eventCh)
			st.stop()
			if st.pendingSync && ctx.Err() == nil && !isMountLoopErr(streamErr) {
				st.pendingSync = false
				m.triggerRemoteMASync(ctx, lib.ID)
			}
			return st.lastEventID, streamErr
		}
	}
}

func (m *Manager) runSuwayomiPollWatcher(ctx context.Context, accountID string, libs []database.Library) {
	defer m.wg.Done()
	ctx = netlimit.WithLowPriority(ctx)
	interval := m.cfg.suwayomiPollInterval
	if interval <= 0 {
		interval = DefaultSuwayomiPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.pollSuwayomiAccountOnce(ctx, accountID, libs)
		}
	}
}

func (m *Manager) pollSuwayomiAccountOnce(ctx context.Context, accountID string, libs []database.Library) {
	if ctx.Err() != nil {
		return
	}
	acct, rt, err := m.loadAccountRuntime(ctx, accountID)
	if err != nil {
		return
	}
	ts, err := m.suwayomiFetchLastUpdateTimestamp(ctx, acct, rt)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Debug("suwayomi lightweight poll failed", "account", accountID, "error", err)
		}
		return
	}

	m.syncMu.Lock()
	prevTS, hasPrev := m.suwLastTS[accountID]
	changed := !hasPrev || ts == 0 || ts != prevTS
	if ts > 0 {
		m.suwLastTS[accountID] = ts
	}
	m.syncMu.Unlock()

	for _, lib := range libs {
		if ctx.Err() != nil {
			return
		}
		freshLib, lErr := m.store.LibraryBasic(ctx, lib.ID)
		if lErr != nil || !freshLib.Enabled {
			continue
		}
		if !changed && strings.TrimSpace(freshLib.RemoteSyncCursor) != "" {
			continue
		}
		if _, syncErr := m.SyncLibrary(ctx, freshLib); syncErr != nil && ctx.Err() == nil && !errors.Is(syncErr, context.Canceled) {
			m.logger.Warn("suwayomi poll sync failed", "library", freshLib.ID, "error", syncErr)
		}
	}
}

// ListTargets queries mountable upstream libraries (MangaAlpha) or categories (Suwayomi).
func (m *Manager) ListTargets(ctx context.Context, acct database.RemoteAccount) ([]RemoteTarget, error) {
	if m == nil {
		return nil, errors.New("remote mount manager is nil")
	}
	resolved := acct
	if resolved.Secret == "" && resolved.HasSecret && strings.TrimSpace(resolved.ID) != "" && m.store != nil {
		if loaded, err := m.store.RemoteAccountSecret(ctx, resolved.ID); err == nil {
			if resolved.BaseURL == "" || resolved.BaseURL == loaded.BaseURL {
				resolved.Secret = loaded.Secret
			}
			if resolved.Username == "" {
				resolved.Username = loaded.Username
			}
			if resolved.AuthMode == "" {
				resolved.AuthMode = loaded.AuthMode
			}
			if resolved.Kind == "" {
				resolved.Kind = loaded.Kind
			}
		}
	}
	kind, ok := database.NormalizeRemoteAccountKind(resolved.Kind)
	if !ok {
		return nil, database.ErrInvalidRemoteAccountKind
	}
	resolved.Kind = kind
	rt, err := m.runtimeForAccount(resolved)
	if err != nil {
		return nil, err
	}
	// Close ephemeral runtime clients when listing targets for an unsaved account.
	if strings.TrimSpace(resolved.ID) == "" {
		defer rt.closeIdle()
	}

	switch kind {
	case database.RemoteAccountKindMangaAlpha:
		return m.maListLibraries(ctx, resolved, rt)
	case database.RemoteAccountKindSuwayomi:
		return m.suwayomiListTargets(ctx, resolved, rt)
	default:
		return nil, database.ErrInvalidRemoteAccountKind
	}
}

// SyncLibrary dispatches catalog synchronization for a remote_ma or suwayomi library.
func (m *Manager) SyncLibrary(ctx context.Context, lib database.Library) (SyncCounts, error) {
	if m == nil || m.store == nil {
		return SyncCounts{}, errors.New("remote mount manager is not initialized")
	}
	provider := lib.EffectiveProvider()
	if !database.IsRemoteMountProvider(provider) {
		return SyncCounts{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" || strings.TrimSpace(lib.RemoteTargetID) == "" {
		return SyncCounts{}, ErrAccountNotConfigured
	}

	lock := m.librarySyncLock(lib.ID)
	lock.Lock()
	defer lock.Unlock()

	// Reload fresh cursor/name state under the per-library sync lock.
	if fresh, err := m.store.LibraryBasic(ctx, lib.ID); err == nil {
		lib = fresh
	}

	switch provider {
	case database.ProviderRemoteMA:
		return m.syncRemoteMA(ctx, lib)
	case database.ProviderSuwayomi:
		return m.syncSuwayomi(ctx, lib)
	default:
		return SyncCounts{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
}

// SyncRemoteLibrary implements scanner.RemoteMountSyncer without importing internal/scanner.
func (m *Manager) SyncRemoteLibrary(ctx context.Context, lib database.Library) (int, int, error) {
	counts, err := m.SyncLibrary(ctx, lib)
	if err != nil {
		return 0, 0, err
	}
	return counts.Series, counts.Books, nil
}

func (m *Manager) librarySyncLock(libraryID string) *sync.Mutex {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	lk := m.libLocks[libraryID]
	if lk == nil {
		lk = &sync.Mutex{}
		m.libLocks[libraryID] = lk
	}
	return lk
}

func (m *Manager) loadAccountRuntime(ctx context.Context, accountID string) (database.RemoteAccount, *accountRuntime, error) {
	acct, err := m.store.RemoteAccountSecret(ctx, accountID)
	if err != nil {
		return database.RemoteAccount{}, nil, err
	}
	rt, err := m.runtimeForAccount(acct)
	if err != nil {
		return database.RemoteAccount{}, nil, err
	}
	return acct, rt, nil
}

func (m *Manager) baseContext() context.Context {
	if m != nil && m.rootCtx != nil {
		return m.rootCtx
	}
	return context.Background()
}

func (m *Manager) runtimeForAccount(acct database.RemoteAccount) (*accountRuntime, error) {
	spec := accountConnSpecForAccount(acct)
	ratePerSec := spec.ratePerSecond

	acctID := strings.TrimSpace(acct.ID)
	if acctID != "" {
		m.rtMu.Lock()
		if existing := m.runtimes[acctID]; existing != nil && existing.spec == spec {
			m.rtMu.Unlock()
			return existing, nil
		}
		m.rtMu.Unlock()
	}

	baseOpts := []netguard.ClientOption{
		netguard.WithAllowPrivateLAN(true),
		netguard.WithInsecureSkipVerify(acct.InsecureTLS),
	}
	if m.cfg.allowLoopbackForTest {
		baseOpts = append(baseOpts, netguard.WithAllowLoopbackForTest(true))
	}

	controlOpts := append(slices.Clone(baseOpts), netguard.WithAllowCrossOriginMediaRedirect(false))
	controlClient, err := netguard.NewPinnedOriginClient(spec.baseURL, controlHTTPTimeout, controlOpts...)
	if err != nil {
		return nil, err
	}
	streamClient, err := netguard.NewPinnedOriginClient(spec.baseURL, 0, controlOpts...)
	if err != nil {
		controlClient.CloseIdleConnections()
		return nil, err
	}
	mediaOpts := append(slices.Clone(baseOpts), netguard.WithAllowCrossOriginMediaRedirect(true))
	mediaClient, err := netguard.NewPinnedOriginClient(spec.baseURL, 0, mediaOpts...)
	if err != nil {
		controlClient.CloseIdleConnections()
		streamClient.CloseIdleConnections()
		return nil, err
	}

	pageConcurrency := m.cfg.maxPageConcurrency
	if pageConcurrency <= 0 {
		pageConcurrency = DefaultMaxPageConcurrency
	}
	rt := &accountRuntime{
		spec:          spec,
		controlClient: controlClient,
		streamClient:  streamClient,
		mediaClient:   mediaClient,
		limiter:       netlimit.NewDualChannelLimiter(ratePerSec, 0),
		pageSem:       make(chan struct{}, pageConcurrency),
	}

	if acctID != "" {
		m.rtMu.Lock()
		if existing := m.runtimes[acctID]; existing != nil && existing.spec == spec {
			m.rtMu.Unlock()
			rt.closeIdle()
			return existing, nil
		}
		old := m.runtimes[acctID]
		m.runtimes[acctID] = rt
		m.rtMu.Unlock()
		if old != nil {
			old.closeIdle()
		}
	}
	return rt, nil
}

func (m *Manager) rangeCacheMaxBytes(ctx context.Context) int64 {
	if m != nil && m.cfg.hooks.RangeCacheMaxBytes != nil {
		if v := m.cfg.hooks.RangeCacheMaxBytes(ctx); v > 0 {
			return v
		}
	}
	if m != nil && m.store != nil {
		if maxBytes := m.store.Int64Setting(ctx, "range_cache_max_bytes", 0); maxBytes > 0 {
			return maxBytes
		}
	}
	return DefaultRangeCacheMaxBytes
}

func (m *Manager) getCachedVirtualPages(key string) ([]cachedVirtualPage, bool) {
	m.metaCacheMu.RLock()
	items, ok := m.pageListCache[key]
	m.metaCacheMu.RUnlock()
	if !ok || len(items) == 0 {
		return nil, false
	}
	return slices.Clone(items), true
}

func (m *Manager) putCachedVirtualPages(key string, items []cachedVirtualPage) {
	if len(items) == 0 {
		return
	}
	m.metaCacheMu.Lock()
	if len(m.pageListCache) >= maxVirtualPageEntries {
		clear(m.pageListCache)
	}
	m.pageListCache[key] = slices.Clone(items)
	m.metaCacheMu.Unlock()
}

func (m *Manager) deleteCachedVirtualPages(key string) {
	m.metaCacheMu.Lock()
	delete(m.pageListCache, key)
	m.metaCacheMu.Unlock()
}

func (m *Manager) putSuwayomiThumbPath(accountID, mangaID, thumbPath string) {
	thumbPath = strings.TrimSpace(thumbPath)
	if accountID == "" || mangaID == "" || thumbPath == "" {
		return
	}
	key := accountID + "\x00" + mangaID
	m.metaCacheMu.Lock()
	if len(m.suwThumbCache) >= maxVirtualPageEntries*4 {
		clear(m.suwThumbCache)
	}
	m.suwThumbCache[key] = thumbPath
	m.metaCacheMu.Unlock()
}

func (m *Manager) getSuwayomiThumbPath(accountID, mangaID string) string {
	key := accountID + "\x00" + mangaID
	m.metaCacheMu.RLock()
	val := m.suwThumbCache[key]
	m.metaCacheMu.RUnlock()
	return val
}

func (m *Manager) getSeriesCoverRev(libraryID, seriesCID string) (string, bool) {
	key := libraryID + "\x00" + seriesCID
	m.metaCacheMu.RLock()
	rev, ok := m.seriesCoverRevs[key]
	m.metaCacheMu.RUnlock()
	return rev, ok
}

func (m *Manager) applySeriesCoverRevs(libraryID string, updates map[string]string, deletedCIDs []string) {
	if len(updates) == 0 && len(deletedCIDs) == 0 {
		return
	}
	m.metaCacheMu.Lock()
	defer m.metaCacheMu.Unlock()
	if m.seriesCoverRevs == nil {
		m.seriesCoverRevs = make(map[string]string)
	}
	for _, cid := range deletedCIDs {
		delete(m.seriesCoverRevs, libraryID+"\x00"+cid)
	}
	if len(m.seriesCoverRevs)+len(updates) > maxVirtualPageEntries*32 {
		clear(m.seriesCoverRevs)
	}
	for cid, rev := range updates {
		m.seriesCoverRevs[libraryID+"\x00"+cid] = rev
	}
}

func addJitter(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	// Uniform jitter in [0.75 * base, 1.25 * base].
	frac := float64(binary.LittleEndian.Uint64(b[:])%5001) / 10000.0
	return time.Duration(float64(base) * (0.75 + frac))
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
