package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

func TestWatchAgentInvocationDetection(t *testing.T) {
	t.Parallel()
	noEnv := func(string) string { return "" }
	modeEnv := func(k string) string {
		if k == "FK115_MODE" {
			return "WATCH-AGENT"
		}
		return ""
	}
	if !isWatchAgentInvocation([]string{"fake-komga-115", "watch-agent", "--healthcheck"}, noEnv) {
		t.Fatal("expected subcommand watch-agent to trigger early branch")
	}
	if got := watchAgentArgs([]string{"fake-komga-115", "watch-agent", "--healthcheck"}); len(got) != 1 || got[0] != "--healthcheck" {
		t.Fatalf("watchAgentArgs(subcommand) = %v", got)
	}
	if !isWatchAgentInvocation([]string{"fake-komga-115", "--server", "http://127.0.0.1:25600"}, modeEnv) {
		t.Fatal("expected FK115_MODE=watch-agent to trigger early branch")
	}
	if got := watchAgentArgs([]string{"fake-komga-115", "--server", "http://127.0.0.1:25600"}); len(got) != 2 || got[0] != "--server" {
		t.Fatalf("watchAgentArgs(env) = %v", got)
	}
	if isWatchAgentInvocation([]string{"fake-komga-115", "--port", "25600"}, noEnv) {
		t.Fatal("normal server args must not trigger watch-agent")
	}
}

func TestParseWatchAgentTargets(t *testing.T) {
	t.Parallel()
	// Repeatable --watch including Windows drive letter path (split on FIRST ':').
	targets, err := parseWatchAgentTargets([]string{`libA:/mnt/manga`, `libB:D:\Comics`}, nil)
	if err != nil {
		t.Fatalf("parseWatchAgentTargets flags: %v", err)
	}
	if len(targets) != 2 || targets[0].LibraryID != "libA" || targets[0].RootPath != "/mnt/manga" ||
		targets[1].LibraryID != "libB" || targets[1].RootPath != `D:\Comics` {
		t.Fatalf("unexpected targets: %+v", targets)
	}

	// Comma-separated FK115_WATCH_TARGETS.
	targets, err = parseWatchAgentTargets(nil, func(k string) string {
		if k == "FK115_WATCH_TARGETS" {
			return "lib1:/a, lib2:/b"
		}
		return ""
	})
	if err != nil || len(targets) != 2 || targets[1].LibraryID != "lib2" || targets[1].RootPath != "/b" {
		t.Fatalf("env targets = %+v err=%v", targets, err)
	}

	// Single-library env shorthand.
	targets, err = parseWatchAgentTargets(nil, func(k string) string {
		switch k {
		case "FK115_WATCH_LIBRARY_ID":
			return "libSingle"
		case "FK115_WATCH_ROOT":
			return "/single"
		default:
			return ""
		}
	})
	if err != nil || len(targets) != 1 || targets[0].LibraryID != "libSingle" || targets[0].RootPath != "/single" {
		t.Fatalf("single env shorthand = %+v err=%v", targets, err)
	}

	// Invalid spec rejected.
	if _, err := parseWatchAgentTargets([]string{"missing-colon"}, nil); err == nil {
		t.Fatal("expected error for invalid target spec")
	}
}

func TestWatchAgentMountProbeRejection(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	code := runWatchAgentWithContext(context.Background(), []string{
		"--server", "http://127.0.0.1:25600",
		"--api-key", "test-key",
		"--watch", "lib1:/mnt/smb",
	}, nil, watchAgentDeps{
		stdout:     &bytes.Buffer{},
		stderr:     &stderr,
		hasConsole: true,
		probeFn: func(string) localfs.MountProbeResult {
			return localfs.MountProbeResult{
				Kind:           localfs.MountKindNetworkSMB,
				WatchSupported: false,
				Reason:         "SMB 网络共享不支持本地监听",
			}
		},
	})
	if code == 0 {
		t.Fatal("expected non-zero exit code for unsupported mount")
	}
	if !strings.Contains(stderr.String(), "不支持实时监听") {
		t.Fatalf("expected Chinese error message, got: %s", stderr.String())
	}
}

func TestWatchAgentHeartbeatHealthcheck(t *testing.T) {
	t.Parallel()
	hbFile := filepath.Join(t.TempDir(), "agent.alive")

	// Missing heartbeat -> exit 1
	if code := runWatchAgentWithContext(context.Background(), []string{"--healthcheck", "--heartbeat-file", hbFile}, nil, watchAgentDeps{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, hasConsole: true,
	}); code != 1 {
		t.Fatalf("missing heartbeat exit=%d, want 1", code)
	}

	// Fresh heartbeat -> exit 0
	if err := touchWatchAgentHeartbeat(hbFile); err != nil {
		t.Fatal(err)
	}
	if code := runWatchAgentWithContext(context.Background(), []string{"--healthcheck", "--heartbeat-file", hbFile}, nil, watchAgentDeps{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, hasConsole: true,
	}); code != 0 {
		t.Fatalf("fresh heartbeat exit=%d, want 0", code)
	}

	// Stale heartbeat (> 60s) -> exit 1
	stale := time.Now().Add(-90 * time.Second)
	if err := os.Chtimes(hbFile, stale, stale); err != nil {
		t.Fatal(err)
	}
	if code := runWatchAgentWithContext(context.Background(), []string{"--healthcheck", "--heartbeat-file", hbFile}, nil, watchAgentDeps{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, hasConsole: true,
	}); code != 1 {
		t.Fatalf("stale heartbeat exit=%d, want 1", code)
	}
}

type fakeAgentWatcher struct {
	mu    sync.Mutex
	cb    fswatch.WatcherCallbacks
	stats fswatch.WatcherStats
}

func (w *fakeAgentWatcher) Start(_ context.Context) error { return nil }
func (w *fakeAgentWatcher) Close() error                  { return nil }
func (w *fakeAgentWatcher) Stats() fswatch.WatcherStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stats.Active && !w.stats.Initializing && !w.stats.Degraded && w.stats.WatchCount == 0 && w.stats.LastError == "" {
		return fswatch.WatcherStats{Active: true, WatchCount: 1}
	}
	return w.stats
}

func (w *fakeAgentWatcher) setStats(st fswatch.WatcherStats) {
	w.mu.Lock()
	w.stats = st
	w.mu.Unlock()
}

func TestWatchAgentEndToEndDeliveryRetryAndHeartbeatCleanup(t *testing.T) {
	t.Parallel()
	const apiKey = "agent-secret-api-key"

	var attempts atomic.Int32
	receivedCh := make(chan ingest.NotifyRequest, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/v1/libraries/lib-remote/ingest" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Fail first attempt with 503 to verify bounded backoff retry queue!
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("temporary outage"))
			return
		}
		var req ingest.NotifyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		receivedCh <- req
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ingestId":"ing_1","status":"queued"}`))
	}))
	defer srv.Close()

	rootDir := t.TempDir()
	hbFile := filepath.Join(t.TempDir(), "watch-agent.alive")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var watcherMu sync.Mutex
	var watcher *fakeAgentWatcher
	watcherReady := make(chan struct{})
	disableStability := false

	exitCh := make(chan int, 1)
	go func() {
		exitCh <- runWatchAgentWithContext(ctx, []string{
			"--server", srv.URL,
			"--api-key", apiKey,
			"--watch", "lib-remote:" + rootDir,
			"--heartbeat-file", hbFile,
		}, nil, watchAgentDeps{
			stdout:          &bytes.Buffer{},
			stderr:          &bytes.Buffer{},
			hasConsole:      true,
			enableStability: &disableStability,
			probeFn: func(p string) localfs.MountProbeResult {
				return localfs.MountProbeResult{
					Kind:           localfs.MountKindLocalNative,
					FSType:         "ext4",
					ResolvedRoot:   p,
					WatchSupported: true,
				}
			},
			watcherFactory: func(_, _, _ string, cb fswatch.WatcherCallbacks, _ *slog.Logger) (fswatch.Watcher, error) {
				fw := &fakeAgentWatcher{cb: cb}
				watcherMu.Lock()
				watcher = fw
				watcherMu.Unlock()
				close(watcherReady)
				return fw, nil
			},
			coalescerOpts: fswatch.CoalescerOptions{
				QuietWindow: 20 * time.Millisecond,
				MaxWindow:   50 * time.Millisecond,
			},
			retryBackoffs:     []time.Duration{30 * time.Millisecond, 60 * time.Millisecond},
			heartbeatInterval: 50 * time.Millisecond,
		})
	}()

	select {
	case <-watcherReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch-agent watcher creation")
	}

	// Verify heartbeat file becomes live.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if checkWatchAgentHeartbeat(hbFile, watchAgentHealthMaxAge, time.Now()) == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := checkWatchAgentHeartbeat(hbFile, watchAgentHealthMaxAge, time.Now()); err != nil {
		t.Fatalf("expected fresh heartbeat while agent running: %v", err)
	}

	// Emit a comic event -> first HTTP attempt gets 503 -> retry succeeds on attempt 2!
	watcherMu.Lock()
	fw := watcher
	watcherMu.Unlock()
	fw.cb.OnEvent(fswatch.Event{RelPath: "MangaSeries/Vol01.cbz", Op: fswatch.OpModify})

	select {
	case got := <-receivedCh:
		if got.Source != "watch-agent" || len(got.Paths) != 1 || got.Paths[0] != "MangaSeries" {
			t.Fatalf("unexpected delivered ingest req: %+v", got)
		}
		if attempts.Load() < 2 {
			t.Fatalf("expected >= 2 attempts after 503 retry, got %d", attempts.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for retried watch-agent delivery (attempts=%d)", attempts.Load())
	}

	// Cancel context -> agent exits 0 and removes heartbeat file cleanly.
	cancel()
	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("watch-agent exit code = %d, want 0", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch-agent did not exit after cancel")
	}
	if _, err := os.Stat(hbFile); !os.IsNotExist(err) {
		t.Fatalf("expected heartbeat file cleaned up on exit, stat err=%v", err)
	}
}

func TestWatchAgentRejects3xxRedirectWithoutLeakingAPIKey(t *testing.T) {
	t.Parallel()
	var trapHits atomic.Int32
	trapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer trapSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", trapSrv.URL+"/steal?token_query=secret_leak_check")
		w.WriteHeader(http.StatusPermanentRedirect)
	}))
	defer redirSrv.Close()

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: watchAgentNoRedirect}
	sender := newWatchAgentSender(redirSrv.URL, "top-secret-api-key", client, []time.Duration{10 * time.Millisecond}, nil)
	defer sender.Close()

	retryable, err := sender.postIngest(context.Background(), "lib-1", []string{"SeriesA"}, false)
	if err == nil {
		t.Fatal("expected 308 redirect to return an error")
	}
	if retryable {
		t.Fatalf("3xx redirect should be non-retryable, err=%v", err)
	}
	if !strings.Contains(err.Error(), "308") || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("unexpected 3xx error message: %v", err)
	}
	if strings.Contains(err.Error(), "secret_leak_check") {
		t.Fatalf("3xx error leaked Location query string: %v", err)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("redirect target unexpectedly received %d requests", trapHits.Load())
	}
}

func TestWatchAgentDegradedWatcherRemovesHeartbeatAndStaysAlive(t *testing.T) {
	t.Parallel()
	rootDir := t.TempDir()
	hbFile := filepath.Join(t.TempDir(), "degraded.alive")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var watcherMu sync.Mutex
	var watcher *fakeAgentWatcher
	watcherReady := make(chan struct{})
	disableStability := false

	exitCh := make(chan int, 1)
	go func() {
		exitCh <- runWatchAgentWithContext(ctx, []string{
			"--server", "http://127.0.0.1:25600",
			"--api-key", "test-key",
			"--watch", "lib-enospc:" + rootDir,
		}, func(k string) string {
			if k == "FK115_WATCH_HEARTBEAT_FILE" {
				return hbFile
			}
			return ""
		}, watchAgentDeps{
			stdout:            &bytes.Buffer{},
			stderr:            &bytes.Buffer{},
			hasConsole:        true,
			enableStability:   &disableStability,
			heartbeatInterval: 30 * time.Millisecond,
			probeFn: func(p string) localfs.MountProbeResult {
				return localfs.MountProbeResult{Kind: localfs.MountKindLocalNative, ResolvedRoot: p, WatchSupported: true}
			},
			watcherFactory: func(_, _, _ string, cb fswatch.WatcherCallbacks, _ *slog.Logger) (fswatch.Watcher, error) {
				fw := &fakeAgentWatcher{cb: cb, stats: fswatch.WatcherStats{Active: true, WatchCount: 3}}
				watcherMu.Lock()
				watcher = fw
				watcherMu.Unlock()
				close(watcherReady)
				return fw, nil
			},
		})
	}()

	select {
	case <-watcherReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watcher creation")
	}

	// Verify heartbeat created via FK115_WATCH_HEARTBEAT_FILE and --healthcheck honors the same env var.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(hbFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	envMap := func(k string) string {
		if k == "FK115_WATCH_HEARTBEAT_FILE" {
			return hbFile
		}
		return ""
	}
	if code := runWatchAgentWithContext(context.Background(), []string{"--healthcheck"}, envMap, watchAgentDeps{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, hasConsole: true,
	}); code != 0 {
		t.Fatalf("healthy --healthcheck via FK115_WATCH_HEARTBEAT_FILE exited %d, want 0", code)
	}

	// Simulate watcher ENOSPC degradation: heartbeat MUST be removed immediately and never recreated,
	// while the process stays alive to prevent Docker restart storms.
	watcherMu.Lock()
	fw := watcher
	watcherMu.Unlock()
	fw.setStats(fswatch.WatcherStats{Active: false, Initializing: false, Degraded: true, LastError: "INOTIFY_ENOSPC"})
	fw.cb.OnError(errors.New("INOTIFY_ENOSPC"))

	if _, err := os.Stat(hbFile); !os.IsNotExist(err) {
		t.Fatalf("expected heartbeat immediately removed on OnError degradation, stat err=%v", err)
	}
	// Wait across multiple heartbeat ticks to verify it is NOT re-created and process stays alive.
	select {
	case code := <-exitCh:
		t.Fatalf("watch-agent exited prematurely on degradation (code=%d); must stay alive to avoid restart storm", code)
	case <-time.After(110 * time.Millisecond):
	}
	if _, err := os.Stat(hbFile); !os.IsNotExist(err) {
		t.Fatalf("heartbeat was unexpectedly re-created while watcher is degraded, stat err=%v", err)
	}
	if code := runWatchAgentWithContext(context.Background(), []string{"--healthcheck"}, envMap, watchAgentDeps{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, hasConsole: true,
	}); code != 1 {
		t.Fatalf("degraded --healthcheck exited %d, want 1", code)
	}

	cancel()
	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("expected clean exit 0 on cancel, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch-agent did not exit after cancel")
	}
}

func TestWatchAgentWindowsFallbackErrorLogCandidates(t *testing.T) {
	t.Parallel()
	localApp := t.TempDir()
	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "mangaalpha.exe")

	candidates := watchAgentFallbackErrorLogCandidates(localApp, exePath)
	wantFirst := filepath.Join(localApp, "fake-komga-115", "watch-agent-error.log")
	wantSecond := filepath.Join(exeDir, "watch-agent-error.log")
	if len(candidates) != 3 || candidates[0] != wantFirst || candidates[1] != wantSecond || candidates[2] != "watch-agent-error.log" {
		t.Fatalf("unexpected fallback candidates: %v", candidates)
	}

	// Primary (%LOCALAPPDATA%\fake-komga-115\watch-agent-error.log) creates parent dir and writes cleanly.
	written := writeWatchAgentFallbackErrorLogToCandidates("startup error 1", candidates)
	if written != wantFirst {
		t.Fatalf("written path = %q, want %q", written, wantFirst)
	}
	raw, err := os.ReadFile(wantFirst)
	if err != nil || !strings.Contains(string(raw), "startup error 1") {
		t.Fatalf("expected log content in %s, err=%v raw=%q", wantFirst, err, string(raw))
	}

	// When %LOCALAPPDATA% cannot be created as a directory (blocked by a regular file), falls back to exeDir!
	blockedFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockedFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallbackCandidates := watchAgentFallbackErrorLogCandidates(blockedFile, exePath)
	written2 := writeWatchAgentFallbackErrorLogToCandidates("fallback to exe dir", fallbackCandidates)
	if written2 != wantSecond {
		t.Fatalf("fallback written path = %q, want %q", written2, wantSecond)
	}
	raw2, err := os.ReadFile(wantSecond)
	if err != nil || !strings.Contains(string(raw2), "fallback to exe dir") {
		t.Fatalf("expected fallback log content in %s, err=%v raw=%q", wantSecond, err, string(raw2))
	}
}
