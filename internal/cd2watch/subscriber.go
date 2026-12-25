package cd2watch

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	DefaultIdleProbeInterval = 5 * time.Minute
	DefaultIdleProbeTimeout  = 10 * time.Second
)

var defaultReconnectBackoffs = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
	5 * time.Minute,
}

// ConfigStore abstracts database config/token/library lookups for Subscriber.
type ConfigStore interface {
	GetCD2WatchConfig(ctx context.Context) (database.CD2WatchConfig, error)
	GetCD2WatchToken(ctx context.Context) (string, error)
	LibrariesBasic(ctx context.Context, enabledOnly bool) ([]database.Library, error)
}

// IngestNotifier dispatches coalesced refreshes into ingest.Coordinator.
type IngestNotifier interface {
	Notify(ctx context.Context, req ingest.NotifyRequest) (ingest.NotifyReceipt, error)
}

// SubscriberOptions tunes idle keepalive probing, reconnect backoff, and coalescer windows.
type SubscriberOptions struct {
	IdleProbeInterval time.Duration
	IdleProbeTimeout  time.Duration
	ReconnectBackoffs []time.Duration
	Coalescer         fswatch.CoalescerOptions
}

// SubscriberStatus summarizes the sanitized live status of the CloudDrive2 PushMessage subscriber.
type SubscriberStatus struct {
	State          string `json:"state"` // disabled, connecting, connected, reconnecting, error
	Enabled        bool   `json:"enabled"`
	Connected      bool   `json:"connected"`
	BaseURL        string `json:"baseUrl,omitempty"`
	MappingsCount  int    `json:"mappingsCount"`
	LastEventAt    string `json:"lastEventAt,omitempty"`
	EventsReceived int64  `json:"eventsReceived"`
	LastProbeAt    string `json:"lastProbeAt,omitempty"`
	LastError      string `json:"lastError,omitempty"`
	ReconnectCount int    `json:"reconnectCount"`
}

// Subscriber maintains a persistent gRPC-Web PushMessage stream against CloudDrive2,
// runs 5-minute idle sideband GetSystemInfo keepalive probes, and feeds matched events
// through the unified fswatch.EventCoalescer into ingest.Coordinator.
type Subscriber struct {
	store             ConfigStore
	notifier          IngestNotifier
	logger            *slog.Logger
	idleProbeInterval time.Duration
	idleProbeTimeout  time.Duration
	reconnectBackoffs []time.Duration
	coalescer         *fswatch.EventCoalescer

	// reloadMu serializes Reload and Close so overlapping reloads never leak orphan stream generations.
	// Strict lock order: reloadMu -> mu (never acquire reloadMu while holding mu). INVARIANT(§2.6)
	reloadMu sync.Mutex

	mu          sync.Mutex
	closed      bool
	genCancel   context.CancelFunc
	genDone     chan struct{}
	status      SubscriberStatus
	libCache    map[string]database.Library
	libCachedAt time.Time
}

// NewSubscriber constructs a CloudDrive2 PushMessage subscriber (call Start to activate).
func NewSubscriber(store ConfigStore, notifier IngestNotifier, logger *slog.Logger, opts SubscriberOptions) *Subscriber {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.IdleProbeInterval <= 0 {
		opts.IdleProbeInterval = DefaultIdleProbeInterval
	}
	if opts.IdleProbeTimeout <= 0 {
		opts.IdleProbeTimeout = DefaultIdleProbeTimeout
	}
	backoffs := opts.ReconnectBackoffs
	if len(backoffs) == 0 {
		backoffs = defaultReconnectBackoffs
	}
	sub := &Subscriber{
		store:             store,
		notifier:          notifier,
		logger:            logger,
		idleProbeInterval: opts.IdleProbeInterval,
		idleProbeTimeout:  opts.IdleProbeTimeout,
		reconnectBackoffs: backoffs,
		status:            SubscriberStatus{State: "disabled"},
		libCache:          make(map[string]database.Library),
	}
	sub.coalescer = fswatch.NewEventCoalescer(sub.dispatchBatch, opts.Coalescer)
	return sub
}

// Start loads current configuration and starts subscribing if enabled.
func (s *Subscriber) Start() {
	if s == nil {
		return
	}
	s.Reload()
}

// Reload cancels any running stream generation and restarts according to the latest DB config.
func (s *Subscriber) Reload() {
	if s == nil || s.store == nil {
		return
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	prevCancel := s.genCancel
	prevDone := s.genDone
	s.genCancel = nil
	s.genDone = nil
	s.libCache = make(map[string]database.Library)
	s.libCachedAt = time.Time{}
	s.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if prevDone != nil {
		<-prevDone
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.genCancel = cancel
	s.genDone = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		s.runGeneration(ctx)
	}()
}

// Close stops the subscriber, cancels active streams, and shuts down the coalescer.
func (s *Subscriber) Close() {
	if s == nil {
		return
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel := s.genCancel
	done := s.genDone
	s.genCancel = nil
	s.genDone = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	s.coalescer.Close()
}

// Status returns a thread-safe sanitized status snapshot.
func (s *Subscriber) Status() SubscriberStatus {
	if s == nil {
		return SubscriberStatus{State: "disabled"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Subscriber) setStatus(fn func(*SubscriberStatus)) {
	s.mu.Lock()
	fn(&s.status)
	s.mu.Unlock()
}

func (s *Subscriber) runGeneration(ctx context.Context) {
	ctx = netlimit.WithLowPriority(ctx)
	cfg, err := s.store.GetCD2WatchConfig(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		safeErr := diagnostics.SanitizeText(err.Error())
		s.setStatus(func(st *SubscriberStatus) {
			*st = SubscriberStatus{State: "error", LastError: safeErr}
		})
		s.logger.Warn("load cd2_watch_config failed", "error", safeErr)
		return
	}
	if !cfg.Enabled || strings.TrimSpace(cfg.BaseURL) == "" {
		s.setStatus(func(st *SubscriberStatus) {
			*st = SubscriberStatus{
				State:         "disabled",
				Enabled:       cfg.Enabled,
				BaseURL:       cfg.BaseURL,
				MappingsCount: len(cfg.Mappings),
			}
		})
		return
	}
	token, err := s.store.GetCD2WatchToken(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		safeErr := diagnostics.SanitizeText(err.Error())
		s.setStatus(func(st *SubscriberStatus) {
			*st = SubscriberStatus{
				State:         "error",
				Enabled:       true,
				BaseURL:       cfg.BaseURL,
				MappingsCount: len(cfg.Mappings),
				LastError:     safeErr,
			}
		})
		return
	}

	client, err := NewClient(cfg.BaseURL, token, cfg.InsecureTLS)
	if err != nil {
		safeErr := diagnostics.SanitizeText(err.Error())
		s.setStatus(func(st *SubscriberStatus) {
			*st = SubscriberStatus{
				State:         "error",
				Enabled:       true,
				BaseURL:       cfg.BaseURL,
				MappingsCount: len(cfg.Mappings),
				LastError:     safeErr,
			}
		})
		return
	}
	defer client.CloseIdleConnections()

	s.setStatus(func(st *SubscriberStatus) {
		*st = SubscriberStatus{
			State:         "connecting",
			Enabled:       true,
			BaseURL:       cfg.BaseURL,
			MappingsCount: len(cfg.Mappings),
		}
	})

	attempt := 0
	for ctx.Err() == nil {
		connectedInAttempt := false
		healthy, streamErr := s.runOneStream(ctx, client, cfg, func() {
			connectedInAttempt = true
			s.setStatus(func(st *SubscriberStatus) {
				st.State = "connected"
				st.Connected = true
				st.LastError = ""
			})
			s.logger.Info("CD2 PushMessage stream connected", "mappings", len(cfg.Mappings))
		})
		if ctx.Err() != nil {
			s.setStatus(func(st *SubscriberStatus) {
				st.Connected = false
			})
			return
		}
		if healthy {
			attempt = 0
		}

		backoff := s.reconnectBackoffs[min(attempt, len(s.reconnectBackoffs)-1)]
		attempt++
		errMsg := "CD2 PushMessage 流已断开，准备重连"
		if streamErr != nil {
			errMsg = diagnostics.SanitizeText(streamErr.Error())
		}
		s.setStatus(func(st *SubscriberStatus) {
			st.State = "reconnecting"
			st.Connected = false
			st.LastError = errMsg
			st.ReconnectCount++
		})
		if connectedInAttempt {
			s.logger.Warn("CD2 PushMessage stream disconnected; reconnecting", "backoff", backoff, "error", errMsg)
		} else {
			s.logger.Warn("CD2 PushMessage connect failed; retrying", "backoff", backoff, "error", errMsg)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Subscriber) runOneStream(
	parentCtx context.Context,
	client *Client,
	cfg database.CD2WatchConfig,
	onConnected func(),
) (bool, error) {
	streamCtx, streamCancel := context.WithCancel(parentCtx)
	defer streamCancel()

	frameCh := make(chan struct{}, 1)
	probeFailed := make(chan error, 1)
	var healthy atomic.Bool
	var connectedAt time.Time

	var probeWG sync.WaitGroup
	startIdleProbe := func() {
		probeWG.Add(1)
		go func() {
			defer probeWG.Done()
			timer := time.NewTimer(s.idleProbeInterval)
			defer timer.Stop()
			for {
				select {
				case <-streamCtx.Done():
					return
				case <-frameCh:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(s.idleProbeInterval)
				case <-timer.C:
					probeCtx, cancel := context.WithTimeout(streamCtx, s.idleProbeTimeout)
					_, err := client.GetSystemInfo(probeCtx)
					cancel()
					if streamCtx.Err() != nil {
						return
					}
					nowStr := time.Now().UTC().Format(time.RFC3339)
					if err != nil {
						select {
						case probeFailed <- err:
						default:
						}
						streamCancel()
						return
					}
					healthy.Store(true)
					s.setStatus(func(st *SubscriberStatus) {
						st.LastProbeAt = nowStr
					})
					timer.Reset(s.idleProbeInterval)
				}
			}
		}()
	}

	var startedProbe sync.Once
	err := client.SubscribePushMessages(streamCtx, func() {
		connectedAt = time.Now()
		if onConnected != nil {
			onConnected()
		}
		startedProbe.Do(startIdleProbe)
	}, func(msg CloudDrivePushMessage) {
		healthy.Store(true)
		select {
		case frameCh <- struct{}{}:
		default:
		}
		s.handlePushMessage(parentCtx, cfg.Mappings, msg)
	})

	streamCancel()
	probeWG.Wait()

	select {
	case pErr := <-probeFailed:
		return healthy.Load(), errors.New("CD2 空闲旁路探活失败，已主动断开死流重连: " + pErr.Error())
	default:
	}
	healthyHold := min(30*time.Second, s.idleProbeInterval)
	if !connectedAt.IsZero() && healthyHold > 0 && time.Since(connectedAt) >= healthyHold {
		healthy.Store(true)
	}
	return healthy.Load(), err
}

func (s *Subscriber) handlePushMessage(ctx context.Context, mappings []database.CD2WatchMapping, msg CloudDrivePushMessage) {
	if msg.MessageType != PushMessageTypeFileSystemChange || msg.FileSystemChange == nil {
		return
	}
	fsc := msg.FileSystemChange
	s.setStatus(func(st *SubscriberStatus) {
		st.LastEventAt = time.Now().UTC().Format(time.RFC3339)
		st.EventsReceived++
	})

	switch fsc.ChangeType {
	case ChangeCreate:
		s.routeChangePath(ctx, mappings, fsc.Path, fswatch.OpCreate, fsc.IsDirectory)
	case ChangeDelete:
		s.routeChangePath(ctx, mappings, fsc.Path, fswatch.OpDelete, fsc.IsDirectory)
	case ChangeModify:
		s.routeChangePath(ctx, mappings, fsc.Path, fswatch.OpModify, fsc.IsDirectory)
	case ChangeRename:
		// Split RENAME into dual events for old path and new path so moves within or across libraries sync cleanly.
		s.routeChangePath(ctx, mappings, fsc.Path, fswatch.OpRename, fsc.IsDirectory)
		s.routeChangePath(ctx, mappings, fsc.NewPath, fswatch.OpRename, fsc.IsDirectory)
	}
}

func (s *Subscriber) routeChangePath(ctx context.Context, mappings []database.CD2WatchMapping, rawPath string, op fswatch.Op, isDir bool) {
	libID, relPath, ok := MatchCD2Path(rawPath, mappings)
	if !ok {
		return
	}
	lib, ok := s.lookupPhysicalLibrary(ctx, libID)
	if !ok {
		return
	}
	s.coalescer.Add(fswatch.Event{
		LibraryID:    lib.ID,
		ProviderType: lib.EffectiveProvider(),
		RelPath:      relPath,
		Op:           op,
		IsDir:        isDir,
	})
}

func (s *Subscriber) lookupPhysicalLibrary(ctx context.Context, libraryID string) (database.Library, bool) {
	now := time.Now()
	s.mu.Lock()
	if !s.libCachedAt.IsZero() && now.Sub(s.libCachedAt) < 15*time.Second {
		lib, ok := s.libCache[libraryID]
		s.mu.Unlock()
		return lib, ok
	}
	s.mu.Unlock()

	libs, err := s.store.LibrariesBasic(ctx, false)
	if err != nil {
		return database.Library{}, false
	}
	cache := make(map[string]database.Library, len(libs))
	for _, lib := range libs {
		// Reject hidden, non-physical (union/remote mount), encrypted, and Google Drive libraries.
		prov := lib.EffectiveProvider()
		if !lib.Enabled || !database.IsPhysicalArchiveProvider(prov) || prov == database.ProviderGDrive || lib.CryptEnabled {
			continue
		}
		cache[lib.ID] = lib
	}

	s.mu.Lock()
	s.libCache = cache
	s.libCachedAt = now
	lib, ok := cache[libraryID]
	s.mu.Unlock()
	return lib, ok
}

func (s *Subscriber) dispatchBatch(ctx context.Context, libraryID string, relDirs []string, recursive bool) {
	if s.notifier == nil || len(relDirs) == 0 || ctx.Err() != nil {
		return
	}
	zeroDelay := 0
	_, err := s.notifier.Notify(netlimit.WithLowPriority(ctx), ingest.NotifyRequest{
		Source:    "clouddrive2",
		LibraryID: libraryID,
		Action:    ingest.ActionRefresh,
		Paths:     relDirs,
		Recursive: recursive,
		DelaySec:  &zeroDelay,
	})
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("cd2watch notify ingest failed",
			"library_id", libraryID, "paths_count", len(relDirs), "recursive", recursive,
			"error", diagnostics.SanitizeText(err.Error()))
	}
}

// NormalizeCD2POSIXPath normalizes a CloudDrive2 event path into a clean POSIX absolute path.
func NormalizeCD2POSIXPath(raw string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return "", false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", false
		}
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	cleaned := path.Clean(s)
	if cleaned == "." {
		cleaned = "/"
	}
	return cleaned, true
}

// MatchCD2Path matches rawPath against mappings by longest normalized cd2Prefix
// and returns (libraryID, libraryRelativePath, true).
func MatchCD2Path(rawPath string, mappings []database.CD2WatchMapping) (libraryID string, relPath string, ok bool) {
	normPath, valid := NormalizeCD2POSIXPath(rawPath)
	if !valid || len(mappings) == 0 {
		return "", "", false
	}

	bestLen := -1
	for _, m := range mappings {
		prefix, pOK := NormalizeCD2POSIXPath(m.CD2Prefix)
		if !pOK || strings.TrimSpace(m.LibraryID) == "" {
			continue
		}
		var rel string
		if prefix == "/" {
			rel = strings.TrimPrefix(normPath, "/")
			if rel == "" {
				rel = "."
			}
		} else if normPath == prefix {
			rel = "."
		} else if strings.HasPrefix(normPath, prefix+"/") {
			rel = strings.TrimPrefix(normPath, prefix+"/")
		} else {
			continue
		}
		if len(prefix) > bestLen {
			bestLen = len(prefix)
			libraryID = strings.TrimSpace(m.LibraryID)
			relPath = rel
			ok = true
		}
	}
	return libraryID, relPath, ok
}
