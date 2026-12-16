package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	cb fswatch.WatcherCallbacks
}

func (w *fakeAgentWatcher) Start(_ context.Context) error { return nil }
func (w *fakeAgentWatcher) Close() error                  { return nil }
func (w *fakeAgentWatcher) Stats() fswatch.WatcherStats {
	return fswatch.WatcherStats{Active: true, WatchCount: 1}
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
