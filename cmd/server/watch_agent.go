package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

const (
	watchAgentHeartbeatInterval = 15 * time.Second
	watchAgentHealthMaxAge      = 60 * time.Second
	watchAgentMaxRetryQueue     = 2000
)

var defaultWatchAgentBackoffs = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	60 * time.Second,
}

type watchTarget struct {
	LibraryID string
	RootPath  string
}

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed != "" {
		*m = append(*m, trimmed)
	}
	return nil
}

func isWatchAgentInvocation(args []string, getenv func(string) string) bool {
	if len(args) > 1 && args[1] == "watch-agent" {
		return true
	}
	if getenv != nil && strings.EqualFold(strings.TrimSpace(getenv("FK115_MODE")), "watch-agent") {
		return true
	}
	return false
}

func watchAgentArgs(args []string) []string {
	if len(args) > 1 && args[1] == "watch-agent" {
		return args[2:]
	}
	if len(args) > 1 {
		return args[1:]
	}
	return nil
}

func parseWatchTarget(spec string) (watchTarget, error) {
	spec = strings.TrimSpace(spec)
	idx := strings.IndexByte(spec, ':')
	if idx <= 0 || idx >= len(spec)-1 {
		return watchTarget{}, fmt.Errorf("无效的 --watch 参数 %q，格式必须为 <libraryID>:<rootPath>", spec)
	}
	libID := strings.TrimSpace(spec[:idx])
	root := strings.TrimSpace(spec[idx+1:])
	if libID == "" || root == "" {
		return watchTarget{}, fmt.Errorf("无效的 --watch 参数 %q，libraryID 与 rootPath 均不能为空", spec)
	}
	return watchTarget{LibraryID: libID, RootPath: root}, nil
}

func parseWatchAgentTargets(flagSpecs []string, getenv func(string) string) ([]watchTarget, error) {
	var rawSpecs []string
	rawSpecs = append(rawSpecs, flagSpecs...)
	if len(rawSpecs) == 0 && getenv != nil {
		if envTargets := strings.TrimSpace(getenv("FK115_WATCH_TARGETS")); envTargets != "" {
			for _, part := range strings.Split(envTargets, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					rawSpecs = append(rawSpecs, trimmed)
				}
			}
		}
	}
	targets := make([]watchTarget, 0, len(rawSpecs))
	for _, spec := range rawSpecs {
		t, err := parseWatchTarget(spec)
		if err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 && getenv != nil {
		libID := strings.TrimSpace(getenv("FK115_WATCH_LIBRARY_ID"))
		root := strings.TrimSpace(getenv("FK115_WATCH_ROOT"))
		if libID != "" || root != "" {
			if libID == "" || root == "" {
				return nil, errors.New("环境变量 FK115_WATCH_LIBRARY_ID 与 FK115_WATCH_ROOT 必须同时配置")
			}
			targets = append(targets, watchTarget{LibraryID: libID, RootPath: root})
		}
	}
	return targets, nil
}

func validateWatchAgentServerURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("缺少主站地址：请通过 --server 或 FK115_WATCH_SERVER 指定")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("无效的主站地址 %q：%w", trimmed, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("主站地址必须为合法的 http/https URL：%q", trimmed)
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func checkWatchAgentHeartbeat(heartbeatFile string, maxAge time.Duration, now time.Time) error {
	info, err := os.Stat(heartbeatFile)
	if err != nil {
		return fmt.Errorf("watch-agent heartbeat missing: %w", err)
	}
	age := now.Sub(info.ModTime())
	if age > maxAge {
		return fmt.Errorf("watch-agent heartbeat stale (%s > %s)", age.Round(time.Second), maxAge)
	}
	return nil
}

func touchWatchAgentHeartbeat(heartbeatFile string) error {
	if strings.TrimSpace(heartbeatFile) == "" {
		return nil
	}
	if dir := filepath.Dir(heartbeatFile); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	payload := []byte(fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339)))
	return os.WriteFile(heartbeatFile, payload, 0o600)
}

func watchAgentFallbackErrorLogCandidates(localAppData, exePath string) []string {
	candidates := make([]string, 0, 3)
	if trimmed := strings.TrimSpace(localAppData); trimmed != "" {
		candidates = append(candidates, filepath.Join(trimmed, "fake-komga-115", "watch-agent-error.log"))
	}
	if trimmedExe := strings.TrimSpace(exePath); trimmedExe != "" {
		if dir := filepath.Dir(trimmedExe); dir != "" && dir != "." {
			candidates = append(candidates, filepath.Join(dir, "watch-agent-error.log"))
		}
	}
	candidates = append(candidates, "watch-agent-error.log")
	return candidates
}

func writeWatchAgentFallbackErrorLogToCandidates(msg string, candidates []string) string {
	if msg == "" {
		return ""
	}
	line := fmt.Sprintf("%s %s\n", time.Now().Format(time.RFC3339), msg)
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if dir := filepath.Dir(candidate); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				continue
			}
		}
		if f, err := os.OpenFile(candidate, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
			return candidate
		}
	}
	return ""
}

func isWatchAgentWatcherUnhealthy(st fswatch.WatcherStats) bool {
	return st.Degraded || (!st.Active && !st.Initializing)
}

// watchAgentNoRedirect disables automatic 3xx redirects so watch-agent never leaks
// Authorization credentials across redirect hops. INVARIANT(§5.8, §5.15)
func watchAgentNoRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

type watchAgentDeps struct {
	probeFn           func(string) localfs.MountProbeResult
	watcherFactory    fswatch.WatcherFactory
	httpClient        *http.Client
	coalescerOpts     fswatch.CoalescerOptions
	retryBackoffs     []time.Duration
	heartbeatInterval time.Duration
	stdout            io.Writer
	stderr            io.Writer
	hasConsole        bool
	enableStability   *bool
}

func runWatchAgent(args []string, getenv func(string) string) int {
	stdout, stderr, hasConsole, cleanupConsole := attachWatchAgentConsole()
	defer cleanupConsole()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runWatchAgentWithContext(ctx, args, getenv, watchAgentDeps{
		stdout:     stdout,
		stderr:     stderr,
		hasConsole: hasConsole,
	})
}

func runWatchAgentWithContext(ctx context.Context, args []string, getenv func(string) string, deps watchAgentDeps) int {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	stdout := deps.stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := deps.stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	fs := flag.NewFlagSet("watch-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)

	defaultHeartbeat := strings.TrimSpace(getenv("FK115_WATCH_HEARTBEAT_FILE"))
	if defaultHeartbeat == "" {
		defaultHeartbeat = defaultWatchAgentHeartbeatFile()
	}

	var (
		serverURL     = fs.String("server", strings.TrimSpace(getenv("FK115_WATCH_SERVER")), "MangaAlpha server base URL")
		apiKey        = fs.String("api-key", strings.TrimSpace(getenv("FK115_WATCH_API_KEY")), "Admin API key for /api/agent/v1/libraries/{id}/ingest")
		logFile       = fs.String("log-file", strings.TrimSpace(getenv("FK115_WATCH_LOG_FILE")), "optional log file path")
		healthcheck   = fs.Bool("healthcheck", false, "verify heartbeat file freshness and exit")
		heartbeatFile = fs.String("heartbeat-file", defaultHeartbeat, "heartbeat file path")
		watchSpecs    multiStringFlag
	)
	fs.Var(&watchSpecs, "watch", "watch target in <libraryID>:<rootPath> format (repeatable)")

	if err := fs.Parse(args); err != nil {
		if !deps.hasConsole && strings.TrimSpace(*logFile) == "" {
			writeWatchAgentFallbackErrorLog("watch-agent 参数解析失败: " + err.Error())
		}
		return 2
	}

	if *healthcheck {
		if err := checkWatchAgentHeartbeat(*heartbeatFile, watchAgentHealthMaxAge, time.Now()); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}

	var logWriter io.Writer = stdout
	var closeLogFile func()
	if trimmedLog := strings.TrimSpace(*logFile); trimmedLog != "" {
		if dir := filepath.Dir(trimmedLog); dir != "" && dir != "." {
			_ = os.MkdirAll(dir, 0o755)
		}
		f, err := os.OpenFile(trimmedLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			msg := fmt.Sprintf("无法打开日志文件 %s: %v", trimmedLog, err)
			_, _ = fmt.Fprintln(stderr, msg)
			if !deps.hasConsole {
				writeWatchAgentFallbackErrorLog(msg)
			}
			return 1
		}
		closeLogFile = func() { _ = f.Close() }
		defer closeLogFile()
		if deps.hasConsole {
			logWriter = io.MultiWriter(stdout, f)
		} else {
			logWriter = f
		}
	}
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelInfo}))

	failStartup := func(msg string) int {
		_, _ = fmt.Fprintln(stderr, msg)
		if strings.TrimSpace(*logFile) != "" {
			logger.Error(msg)
		} else if !deps.hasConsole {
			writeWatchAgentFallbackErrorLog(msg)
		}
		return 1
	}

	cleanServer, err := validateWatchAgentServerURL(*serverURL)
	if err != nil {
		return failStartup(err.Error())
	}
	cleanKey := strings.TrimSpace(*apiKey)
	if cleanKey == "" {
		return failStartup("缺少管理员 API Key：请通过 --api-key 或 FK115_WATCH_API_KEY 指定")
	}
	targets, err := parseWatchAgentTargets(watchSpecs, getenv)
	if err != nil {
		return failStartup(err.Error())
	}
	if len(targets) == 0 {
		return failStartup("至少需要配置一个监听目标：请使用 --watch <libraryID>:<rootPath> 或 FK115_WATCH_TARGETS")
	}

	probeFn := deps.probeFn
	if probeFn == nil {
		probeFn = localfs.ProbeMount
	}
	watcherFactory := deps.watcherFactory
	if watcherFactory == nil {
		watcherFactory = fswatch.NewWatcher
	}

	// Probe every configured root upfront; refuse unsupported mounts loudly.
	probedTargets := make([]watchTarget, 0, len(targets))
	libRoots := make(map[string]string, len(targets))
	for _, t := range targets {
		probe := probeFn(t.RootPath)
		if !probe.WatchSupported {
			reason := probe.Reason
			if reason == "" {
				reason = "当前挂载类型不支持本地实时监听。"
			}
			return failStartup(fmt.Sprintf("监听目录 %s（书库 %s）不支持实时监听：%s", t.RootPath, t.LibraryID, reason))
		}
		cleanRoot := probe.ResolvedRoot
		if cleanRoot == "" {
			cleanRoot = filepath.Clean(t.RootPath)
		}
		if probe.WatchCaveat != "" {
			logger.Warn("watch target caveat", "library_id", t.LibraryID, "kind", probe.Kind, "caveat", probe.WatchCaveat)
		}
		probedTargets = append(probedTargets, watchTarget{LibraryID: t.LibraryID, RootPath: cleanRoot})
		libRoots[t.LibraryID] = cleanRoot
	}

	client := deps.httpClient
	if client == nil {
		client = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: watchAgentNoRedirect,
		}
	} else if client.CheckRedirect == nil {
		cloned := *client
		cloned.CheckRedirect = watchAgentNoRedirect
		client = &cloned
	}
	sender := newWatchAgentSender(cleanServer, cleanKey, client, deps.retryBackoffs, logger)
	defer sender.Close()

	cOpts := deps.coalescerOpts
	useStability := runtime.GOOS == "windows"
	if deps.enableStability != nil {
		useStability = *deps.enableStability
	}
	if useStability && cOpts.StabilityProbe == nil {
		recency := cOpts.QuietWindow / 2
		if recency <= 0 {
			recency = fswatch.DefaultQuietWindow / 2
		}
		if recency > time.Second {
			recency = time.Second
		}
		tracker := fswatch.NewLocalStabilityTracker(recency, cOpts.NowFunc)
		cOpts.StabilityProbe = func(probeCtx context.Context, libraryID, relDir string) bool {
			root := libRoots[libraryID]
			if root == "" {
				return false
			}
			return tracker.ProbeDir(probeCtx, root, relDir)
		}
	}

	coalescer := fswatch.NewEventCoalescer(func(_ context.Context, libraryID string, relDirs []string, recursive bool) {
		sender.Enqueue(libraryID, relDirs, recursive)
	}, cOpts)
	defer coalescer.Close()

	hbPath := strings.TrimSpace(*heartbeatFile)
	var (
		watchersMu sync.Mutex
		watchers   = make([]fswatch.Watcher, 0, len(probedTargets))
		hbMu       sync.Mutex
		hbRemoved  bool
	)
	checkWatchersHealth := func() (healthy bool, reason string) {
		watchersMu.Lock()
		snap := slices.Clone(watchers)
		watchersMu.Unlock()
		for _, w := range snap {
			st := w.Stats()
			if isWatchAgentWatcherUnhealthy(st) {
				if st.LastError != "" {
					return false, st.LastError
				}
				return false, "watcher is no longer active"
			}
		}
		return true, ""
	}
	removeHeartbeatDegraded := func(reason string) {
		hbMu.Lock()
		if hbPath != "" {
			_ = os.Remove(hbPath)
		}
		shouldLog := !hbRemoved
		hbRemoved = true
		hbMu.Unlock()
		if shouldLog {
			logger.Warn("watch-agent watcher degraded; heartbeat removed (process stays alive to avoid restart storm)",
				"reason", diagnostics.SanitizeText(reason))
		}
	}
	refreshOrRemoveHeartbeat := func() {
		healthy, reason := checkWatchersHealth()
		if !healthy {
			removeHeartbeatDegraded(reason)
			return
		}
		hbMu.Lock()
		if hbRemoved || hbPath == "" {
			hbMu.Unlock()
			return
		}
		err := touchWatchAgentHeartbeat(hbPath)
		hbMu.Unlock()
		if err != nil {
			logger.Warn("refresh heartbeat failed", "error", err)
		}
	}
	closeWatchers := func() {
		watchersMu.Lock()
		snap := slices.Clone(watchers)
		watchersMu.Unlock()
		for _, w := range snap {
			_ = w.Close()
		}
	}
	defer closeWatchers()

	for _, t := range probedTargets {
		libID := t.LibraryID
		var selfMu sync.Mutex
		var self fswatch.Watcher
		w, err := watcherFactory(libID, database.ProviderLocal, t.RootPath, fswatch.WatcherCallbacks{
			OnEvent: func(ev fswatch.Event) {
				ev.LibraryID = libID
				ev.ProviderType = database.ProviderLocal
				coalescer.Add(ev)
			},
			OnOverflow: func() {
				coalescer.AddOverflow(libID, database.ProviderLocal)
			},
			OnError: func(wErr error) {
				safeErr := ""
				if wErr != nil {
					safeErr = diagnostics.SanitizeText(wErr.Error())
				}
				logger.Warn("watch-agent watcher error", "library_id", libID, "error", safeErr)
				selfMu.Lock()
				cur := self
				selfMu.Unlock()
				if cur != nil && isWatchAgentWatcherUnhealthy(cur.Stats()) {
					removeHeartbeatDegraded(safeErr)
					return
				}
				if healthy, reason := checkWatchersHealth(); !healthy {
					removeHeartbeatDegraded(reason)
				}
			},
		}, logger)
		if err != nil {
			return failStartup(fmt.Sprintf("创建目录监听失败（书库 %s）：%v", libID, err))
		}
		selfMu.Lock()
		self = w
		selfMu.Unlock()
		if err := w.Start(ctx); err != nil {
			_ = w.Close()
			return failStartup(fmt.Sprintf("启动目录监听失败（书库 %s）：%v", libID, err))
		}
		watchersMu.Lock()
		watchers = append(watchers, w)
		watchersMu.Unlock()
		logger.Info("watch-agent watching target", "library_id", libID, "root", t.RootPath)
	}

	if hbPath != "" {
		defer func() { _ = os.Remove(hbPath) }()
	}
	refreshOrRemoveHeartbeat()

	hbInterval := deps.heartbeatInterval
	if hbInterval <= 0 {
		hbInterval = watchAgentHeartbeatInterval
	}
	hbTicker := time.NewTicker(hbInterval)
	defer hbTicker.Stop()

	logger.Info("mangaalpha watch-agent started", "targets", len(probedTargets))
	for {
		select {
		case <-ctx.Done():
			logger.Info("mangaalpha watch-agent shutting down")
			return 0
		case <-hbTicker.C:
			refreshOrRemoveHeartbeat()
		}
	}
}

type agentQueueKey struct {
	libraryID string
	relDir    string
}

type watchAgentSender struct {
	serverURL  string
	apiKey     string
	httpClient *http.Client
	backoffs   []time.Duration
	logger     *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	notify chan struct{}
	wg     sync.WaitGroup
	stop   sync.Once

	mu      sync.Mutex
	queued  map[agentQueueKey]bool // key -> recursive
	order   []agentQueueKey
	attempt int
}

func newWatchAgentSender(serverURL, apiKey string, client *http.Client, backoffs []time.Duration, logger *slog.Logger) *watchAgentSender {
	if len(backoffs) == 0 {
		backoffs = defaultWatchAgentBackoffs
	}
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &watchAgentSender{
		serverURL:  strings.TrimRight(serverURL, "/"),
		apiKey:     apiKey,
		httpClient: client,
		backoffs:   backoffs,
		logger:     logger,
		ctx:        ctx,
		cancel:     cancel,
		notify:     make(chan struct{}, 1),
		queued:     make(map[agentQueueKey]bool),
	}
	s.wg.Add(1)
	go s.run()
	return s
}

func (s *watchAgentSender) Enqueue(libraryID string, relDirs []string, recursive bool) {
	if s == nil || len(relDirs) == 0 || s.ctx.Err() != nil {
		return
	}
	dropped := 0
	s.mu.Lock()
	for _, dir := range relDirs {
		k := agentQueueKey{libraryID: libraryID, relDir: dir}
		if prevRec, exists := s.queued[k]; exists {
			s.queued[k] = prevRec || recursive
			continue
		}
		if len(s.queued) >= watchAgentMaxRetryQueue {
			dropped++
			continue
		}
		s.queued[k] = recursive
		s.order = append(s.order, k)
	}
	s.mu.Unlock()
	if dropped > 0 {
		s.logger.Warn("watch-agent retry queue full (2000 limit); dropped overflow paths",
			"library_id", libraryID, "dropped", dropped)
	}
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *watchAgentSender) Close() {
	if s == nil {
		return
	}
	s.stop.Do(func() {
		s.cancel()
		select {
		case s.notify <- struct{}{}:
		default:
		}
		s.wg.Wait()
	})
}

func (s *watchAgentSender) takeNextBatch() (libraryID string, relDirs []string, recursive bool, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queued) == 0 {
		s.order = s.order[:0]
		return "", nil, false, false
	}
	// Compact stale keys in order slice and pick first live entry's (libraryID, recursive) group.
	liveOrder := s.order[:0]
	var targetLib string
	var targetRec bool
	for _, k := range s.order {
		rec, exists := s.queued[k]
		if !exists {
			continue
		}
		if targetLib == "" {
			targetLib = k.libraryID
			targetRec = rec
		}
		if k.libraryID == targetLib && rec == targetRec && len(relDirs) < ingest.MaxPathsPerReq {
			relDirs = append(relDirs, k.relDir)
			delete(s.queued, k)
			continue
		}
		liveOrder = append(liveOrder, k)
	}
	s.order = liveOrder
	if len(relDirs) == 0 {
		return "", nil, false, false
	}
	slices.Sort(relDirs)
	return targetLib, relDirs, targetRec, true
}

func (s *watchAgentSender) requeueFront(libraryID string, relDirs []string, recursive bool) {
	s.mu.Lock()
	prepended := make([]agentQueueKey, 0, len(relDirs))
	for _, dir := range relDirs {
		k := agentQueueKey{libraryID: libraryID, relDir: dir}
		if prevRec, exists := s.queued[k]; exists {
			s.queued[k] = prevRec || recursive
			continue
		}
		if len(s.queued) >= watchAgentMaxRetryQueue {
			break
		}
		s.queued[k] = recursive
		prepended = append(prepended, k)
	}
	if len(prepended) > 0 {
		s.order = append(prepended, s.order...)
	}
	s.mu.Unlock()
}

func (s *watchAgentSender) run() {
	defer s.wg.Done()
	for s.ctx.Err() == nil {
		libID, relDirs, recursive, ok := s.takeNextBatch()
		if !ok {
			select {
			case <-s.ctx.Done():
				return
			case <-s.notify:
			}
			continue
		}
		retryable, err := s.postIngest(s.ctx, libID, relDirs, recursive)
		if err == nil {
			s.attempt = 0
			continue
		}
		if s.ctx.Err() != nil {
			return
		}
		safeErr := diagnostics.SanitizeText(err.Error())
		if !retryable {
			s.logger.Error("watch-agent ingest rejected by server (non-retryable)",
				"library_id", libID, "paths", len(relDirs), "error", safeErr)
			continue
		}
		s.requeueFront(libID, relDirs, recursive)
		backoff := s.backoffs[min(s.attempt, len(s.backoffs)-1)]
		s.attempt++
		s.logger.Warn("watch-agent ingest delivery failed; retrying with backoff",
			"library_id", libID, "paths", len(relDirs), "backoff", backoff, "error", safeErr)
		timer := time.NewTimer(backoff)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *watchAgentSender) postIngest(ctx context.Context, libraryID string, relDirs []string, recursive bool) (retryable bool, err error) {
	zeroDelay := 0
	body, err := json.Marshal(ingest.NotifyRequest{
		Source:    "watch-agent",
		Action:    ingest.ActionRefresh,
		Paths:     relDirs,
		Recursive: recursive,
		DelaySec:  &zeroDelay,
	})
	if err != nil {
		return false, err
	}
	endpoint := s.serverURL + "/api/agent/v1/libraries/" + url.PathEscape(libraryID) + "/ingest"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.apiKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, fmt.Errorf("主站返回 HTTP %d 重定向，已拒绝自动跳转以防 API Key 泄露；请核对 --server 地址协议（如改用 https://）与端口", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return true, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return false, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
}
