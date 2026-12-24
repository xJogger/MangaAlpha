package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func disableDockerDetectForTest(t *testing.T, inDocker bool) {
	t.Helper()
	orig := detectDockerEnvFn
	detectDockerEnvFn = func() bool { return inDocker }
	t.Cleanup(func() { detectDockerEnvFn = orig })
}

func startHotSwapApp(t *testing.T, dataDir string, port int, managedBy, loopbackToken string, onChanged func(int)) (*App, <-chan error) {
	t.Helper()
	zeroStagger := &StartupStagger{}
	a, err := New(context.Background(), Options{
		Host:                 "127.0.0.1",
		Port:                 port,
		PortManagedBy:        managedBy,
		DataDir:              dataDir,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
		LoopbackToken:        loopbackToken,
		InitialAdminUsername: "admin",
		InitialAdminPassword: "test-password-123",
		OnPortChanged:        onChanged,
		StartupStagger:       zeroStagger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = a.Shutdown(ctx)
		cancel()
		_ = a.Close()
	})
	errCh, err := a.Start()
	if err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	return a, errCh
}

func doBasicJSON(t *testing.T, method, url string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "test-password-123")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s body: %v", method, url, err)
	}
	return resp.StatusCode, raw
}

func TestPortHotSwapSuccessSSEAndPersistence(t *testing.T) {
	disableDockerDetectForTest(t, false)
	dataDir := t.TempDir()
	portA := pickFreePort(t)
	portB := pickFreePort(t)
	for portB == portA {
		portB = pickFreePort(t)
	}

	var callbackPort atomic.Int64
	a, errCh := startHotSwapApp(t, dataDir, portA, "", "", func(p int) {
		callbackPort.Store(int64(p))
	})

	baseA := fmt.Sprintf("http://127.0.0.1:%d", portA)
	baseB := fmt.Sprintf("http://127.0.0.1:%d", portB)

	// 1. Verify initial /admin/api/status and /admin/api/settings metadata.
	stCode, stRaw := doBasicJSON(t, http.MethodGet, baseA+"/admin/api/status", nil)
	if stCode != http.StatusOK {
		t.Fatalf("initial status=%d body=%s", stCode, stRaw)
	}
	var stBody map[string]any
	if err := json.Unmarshal(stRaw, &stBody); err != nil {
		t.Fatal(err)
	}
	if int(stBody["port"].(float64)) != portA || int(stBody["listenPort"].(float64)) != portA ||
		stBody["portManagedBy"] != "" || stBody["portEditable"] != true {
		t.Fatalf("unexpected status port fields: %+v", stBody)
	}

	setCode, setRaw := doBasicJSON(t, http.MethodGet, baseA+"/admin/api/settings", nil)
	if setCode != http.StatusOK {
		t.Fatalf("initial settings=%d body=%s", setCode, setRaw)
	}
	var setBody map[string]string
	if err := json.Unmarshal(setRaw, &setBody); err != nil {
		t.Fatal(err)
	}
	if setBody["listenPort"] != strconv.Itoa(portA) || setBody["listen_port"] != strconv.Itoa(portA) ||
		setBody["portManagedBy"] != "" || setBody["portEditable"] != "true" {
		t.Fatalf("unexpected settings port fields: %+v", setBody)
	}

	// 2. Open an SSE stream on the old port (portA) before hot-swapping.
	oldSSECtx, oldSSECancel := context.WithCancel(context.Background())
	defer oldSSECancel()
	oldSSEReq, _ := http.NewRequestWithContext(oldSSECtx, http.MethodGet, baseA+"/api/v1/sse/v1/events", nil)
	oldSSEReq.SetBasicAuth("admin", "test-password-123")
	oldSSEClient := &http.Client{}
	oldSSEResp, err := oldSSEClient.Do(oldSSEReq)
	if err != nil {
		t.Fatalf("connect old SSE: %v", err)
	}
	defer oldSSEResp.Body.Close()
	oldReader := bufio.NewReader(oldSSEResp.Body)
	firstLine, err := oldReader.ReadString('\n')
	if err != nil || !strings.Contains(firstLine, "connected") {
		t.Fatalf("old SSE initial line=%q err=%v", firstLine, err)
	}
	oldSSEClosed := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, oldReader)
		oldSSEClosed <- err
	}()

	// 3. Hot-swap from portA -> portB via POST /admin/api/system/port.
	swapCode, swapRaw := doBasicJSON(t, http.MethodPost, baseA+"/admin/api/system/port", map[string]int{"port": portB})
	if swapCode != http.StatusOK {
		t.Fatalf("port hot-swap status=%d body=%s", swapCode, swapRaw)
	}
	var swapBody struct {
		Port         int  `json:"port"`
		PreviousPort int  `json:"previousPort"`
		Restarted    bool `json:"restarted"`
	}
	if err := json.Unmarshal(swapRaw, &swapBody); err != nil {
		t.Fatal(err)
	}
	if swapBody.Port != portB || swapBody.PreviousPort != portA || swapBody.Restarted {
		t.Fatalf("unexpected swap response: %+v", swapBody)
	}
	if callbackPort.Load() != int64(portB) {
		t.Fatalf("OnPortChanged callback = %d, want %d", callbackPort.Load(), portB)
	}

	// 4. errCh must NOT fire when the old server is retired.
	select {
	case err, ok := <-errCh:
		t.Fatalf("errCh unexpectedly signaled on hot-swap: ok=%v err=%v", ok, err)
	case <-time.After(100 * time.Millisecond):
	}

	// 5. Same-port request on new port returns 200 idempotently.
	sameCode, sameRaw := doBasicJSON(t, http.MethodPost, baseB+"/admin/api/system/port", map[string]int{"port": portB})
	if sameCode != http.StatusOK {
		t.Fatalf("same-port status=%d body=%s", sameCode, sameRaw)
	}

	// 6. Connect a NEW SSE subscriber on portB and verify it receives live events!
	newSSECtx, newSSECancel := context.WithCancel(context.Background())
	defer newSSECancel()
	newSSEReq, _ := http.NewRequestWithContext(newSSECtx, http.MethodGet, baseB+"/api/v1/sse/v1/events", nil)
	newSSEReq.SetBasicAuth("admin", "test-password-123")
	newSSEResp, err := (&http.Client{}).Do(newSSEReq)
	if err != nil {
		t.Fatalf("connect new SSE on portB: %v", err)
	}
	defer newSSEResp.Body.Close()
	if newSSEResp.StatusCode != http.StatusOK {
		t.Fatalf("new SSE status=%d, want 200", newSSEResp.StatusCode)
	}
	newReader := bufio.NewReader(newSSEResp.Body)
	if line, err := newReader.ReadString('\n'); err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("new SSE initial line=%q err=%v", line, err)
	}

	eventCh := make(chan string, 1)
	go func() {
		for {
			line, err := newReader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.Contains(line, "CollectionAdded") {
				eventCh <- line
				return
			}
		}
	}()

	// Trigger a real SSE publish on portB.
	colCode, colRaw := doBasicJSON(t, http.MethodPost, baseB+"/api/v1/collections", map[string]any{
		"name":      "HotSwapSSECheck",
		"seriesIds": []string{},
	})
	if colCode != http.StatusOK {
		t.Fatalf("create collection on portB status=%d body=%s", colCode, colRaw)
	}
	select {
	case ev := <-eventCh:
		if !strings.Contains(ev, "CollectionAdded") {
			t.Fatalf("unexpected SSE event: %q", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("new SSE subscriber on portB did not receive published CollectionAdded event")
	}

	// 7. Old SSE subscriber on portA must disconnect gracefully after the drain delay (~500ms).
	select {
	case sseErr := <-oldSSEClosed:
		if sseErr != nil {
			t.Logf("old SSE stream closed with: %v", sseErr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("old SSE stream on portA did not close after port hot-swap")
	}

	// 8. Old portA socket must be completely released so another listener can bind it.
	deadline := time.Now().Add(4 * time.Second)
	for {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", portA))
		if err == nil {
			_ = ln.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old port %d remained bound after hot-swap drain: %v", portA, err)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 9. Status and /admin/api/me on portB reflect new port and errCh still hasn't fired.
	stCode2, stRaw2 := doBasicJSON(t, http.MethodGet, baseB+"/admin/api/status", nil)
	if stCode2 != http.StatusOK {
		t.Fatalf("status on portB=%d body=%s", stCode2, stRaw2)
	}
	var stBody2 map[string]any
	if err := json.Unmarshal(stRaw2, &stBody2); err != nil {
		t.Fatal(err)
	}
	if int(stBody2["port"].(float64)) != portB || stBody2["adminUrl"] != baseB {
		t.Fatalf("unexpected status on portB: %+v", stBody2)
	}
	meCode, meRaw := doBasicJSON(t, http.MethodGet, baseB+"/admin/api/me", nil)
	if meCode != http.StatusOK {
		t.Fatalf("GET /admin/api/me on portB=%d body=%s", meCode, meRaw)
	}
	var meBody struct {
		Clients struct {
			LocalURL string   `json:"localUrl"`
			LANURLs  []string `json:"lanUrls"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(meRaw, &meBody); err != nil {
		t.Fatal(err)
	}
	if meBody.Clients.LocalURL != baseB {
		t.Fatalf("/admin/api/me clients.localUrl = %q, want %q", meBody.Clients.LocalURL, baseB)
	}
	if len(meBody.Clients.LANURLs) == 0 || meBody.Clients.LANURLs[0] != baseB {
		t.Fatalf("/admin/api/me clients.lanUrls = %v, want [%q]", meBody.Clients.LANURLs, baseB)
	}
	select {
	case err, ok := <-errCh:
		t.Fatalf("errCh unexpectedly fired after drain: ok=%v err=%v", ok, err)
	default:
	}

	// 10. Shutdown cleanly and verify restart loads persisted listen_port from SQLite.
	newSSECancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := a.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	shutCancel()
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	restarted, err := New(context.Background(), Options{
		Host:           "127.0.0.1",
		Port:           DefaultListenPort,
		DataDir:        dataDir,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupStagger: &StartupStagger{},
	})
	if err != nil {
		t.Fatalf("restarted app.New: %v", err)
	}
	defer restarted.Close()
	if restarted.Port() != portB {
		t.Fatalf("restarted app port = %d, want persisted %d", restarted.Port(), portB)
	}
}

func TestPortHotSwapPortInUseAndInvalidPort(t *testing.T) {
	disableDockerDetectForTest(t, false)
	portA := pickFreePort(t)
	a, _ := startHotSwapApp(t, t.TempDir(), portA, "", "", nil)
	baseA := fmt.Sprintf("http://127.0.0.1:%d", portA)

	// Hold an occupied TCP socket on busyPort.
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyLn.Close()
	busyPort := busyLn.Addr().(*net.TCPAddr).Port

	busyCode, raw := doBasicJSON(t, http.MethodPost, baseA+"/admin/api/system/port", map[string]int{"port": busyPort})
	if busyCode != http.StatusConflict || !strings.Contains(string(raw), "PORT_IN_USE") {
		t.Fatalf("busy port response: status=%d body=%s, want 409 PORT_IN_USE", busyCode, raw)
	}
	// Old port must stay completely intact and serving.
	if a.Port() != portA {
		t.Fatalf("app port mutated on bind failure: got %d want %d", a.Port(), portA)
	}
	hCode, _ := doBasicJSON(t, http.MethodGet, baseA+"/health", nil)
	if hCode != http.StatusOK {
		t.Fatalf("old port health failed after PORT_IN_USE: status=%d", hCode)
	}

	// Out-of-range ports must return 400 INVALID_PORT.
	for _, badPort := range []int{0, 80, 1023, 65536, -1} {
		code, body := doBasicJSON(t, http.MethodPost, baseA+"/admin/api/system/port", map[string]int{"port": badPort})
		if code != http.StatusBadRequest || !strings.Contains(string(body), "INVALID_PORT") {
			t.Fatalf("badPort %d: status=%d body=%s, want 400 INVALID_PORT", badPort, code, body)
		}
	}
}

func TestPortHotSwapManagedLocking(t *testing.T) {
	cases := []struct {
		name          string
		inDocker      bool
		managedByOpt  string
		loopbackToken string
		wantManagedBy string
	}{
		{name: "cli", managedByOpt: "cli", wantManagedBy: "cli"},
		{name: "env", managedByOpt: "env", wantManagedBy: "env"},
		{name: "docker", inDocker: true, wantManagedBy: "docker"},
		{name: "android", loopbackToken: "android-guard-token-123456", wantManagedBy: "android"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			disableDockerDetectForTest(t, tc.inDocker)
			portA := pickFreePort(t)
			portB := pickFreePort(t)
			a, _ := startHotSwapApp(t, t.TempDir(), portA, tc.managedByOpt, tc.loopbackToken, nil)
			baseA := fmt.Sprintf("http://127.0.0.1:%d", portA)

			doReq := func(method, path string, body any) (int, []byte) {
				var reader io.Reader
				if body != nil {
					raw, _ := json.Marshal(body)
					reader = bytes.NewReader(raw)
				}
				req, _ := http.NewRequest(method, baseA+path, reader)
				req.SetBasicAuth("admin", "test-password-123")
				if body != nil {
					req.Header.Set("Content-Type", "application/json")
				}
				if tc.loopbackToken != "" {
					req.AddCookie(&http.Cookie{Name: "fk115_mobile_guard", Value: tc.loopbackToken})
				}
				resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, raw
			}

			stCode, stRaw := doReq(http.MethodGet, "/admin/api/status", nil)
			if stCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", stCode, stRaw)
			}
			var st map[string]any
			_ = json.Unmarshal(stRaw, &st)
			if st["portManagedBy"] != tc.wantManagedBy || st["portEditable"] != false {
				t.Fatalf("status managed fields = (%v, %v), want (%q, false)", st["portManagedBy"], st["portEditable"], tc.wantManagedBy)
			}

			swCode, swRaw := doReq(http.MethodPost, "/admin/api/system/port", map[string]int{"port": portB})
			if swCode != http.StatusConflict || !strings.Contains(string(swRaw), "PORT_MANAGED") {
				t.Fatalf("managed port switch = %d %s, want 409 PORT_MANAGED", swCode, swRaw)
			}
			if a.Port() != portA {
				t.Fatalf("managed app port changed to %d", a.Port())
			}
		})
	}
}

func TestPortHotSwapConcurrentWithShutdownNoListenerLeak(t *testing.T) {
	disableDockerDetectForTest(t, false)
	for iter := range 5 {
		portA := pickFreePort(t)
		portB := pickFreePort(t)
		for portB == portA {
			portB = pickFreePort(t)
		}

		a, err := New(context.Background(), Options{
			Host:           "127.0.0.1",
			Port:           portA,
			DataDir:        t.TempDir(),
			Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
			StartupStagger: &StartupStagger{},
		})
		if err != nil {
			t.Fatalf("iter %d app.New: %v", iter, err)
		}
		a.drainDelay = 150 * time.Millisecond
		if _, err := a.Start(); err != nil {
			_ = a.Close()
			t.Fatalf("iter %d app.Start: %v", iter, err)
		}

		startGate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startGate
			_ = a.SwitchPort(context.Background(), portB)
		}()
		go func() {
			defer wg.Done()
			<-startGate
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = a.Shutdown(ctx)
		}()
		close(startGate)
		wg.Wait()
		if err := a.Close(); err != nil {
			t.Fatalf("iter %d Close: %v", iter, err)
		}

		// Both portA and portB MUST be completely released (zero leaked TCP listeners).
		for _, p := range []int{portA, portB} {
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
			if err != nil {
				t.Fatalf("iter %d port %d leaked listener after concurrent SwitchPort+Shutdown: %v", iter, p, err)
			}
			_ = ln.Close()
		}
	}
}

func TestShutdownDrainsInFlightRequestGracefully(t *testing.T) {
	disableDockerDetectForTest(t, false)
	port := pickFreePort(t)
	a, err := New(context.Background(), Options{
		Host:                 "127.0.0.1",
		Port:                 port,
		DataDir:              t.TempDir(),
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialAdminUsername: "admin",
		InitialAdminPassword: "test-password-123",
		StartupStagger:       &StartupStagger{},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })

	entered := make(chan struct{})
	release := make(chan struct{})
	var reqCtxCanceled atomic.Bool

	origRoutes := a.routes
	a.routes = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__test/slow-write" {
			close(entered)
			select {
			case <-release:
				if r.Context().Err() != nil {
					reqCtxCanceled.Store(true)
					http.Error(w, "context canceled", http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("saved"))
			case <-r.Context().Done():
				reqCtxCanceled.Store(true)
				http.Error(w, "context canceled", http.StatusServiceUnavailable)
			}
			return
		}
		origRoutes.ServeHTTP(w, r)
	})

	if _, err := a.Start(); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	// Open an active SSE stream to verify CloseSSE() still disconnects it without blocking Shutdown.
	sseReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/sse/v1/events", nil)
	sseReq.SetBasicAuth("admin", "test-password-123")
	sseResp, err := (&http.Client{}).Do(sseReq)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer sseResp.Body.Close()
	sseReader := bufio.NewReader(sseResp.Body)
	if line, err := sseReader.ReadString('\n'); err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("SSE initial line=%q err=%v", line, err)
	}
	sseClosed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, sseReader)
		close(sseClosed)
	}()

	// Launch a slow in-flight HTTP request and wait until the handler is active.
	type slowResult struct {
		status int
		body   string
		err    error
	}
	slowResCh := make(chan slowResult, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(baseURL+"/__test/slow-write", "application/json", strings.NewReader(`{"page":42}`))
		if err != nil {
			slowResCh <- slowResult{err: err}
			return
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(resp.Body)
		slowResCh <- slowResult{status: resp.StatusCode, body: string(raw), err: rErr}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("slow request did not reach handler")
	}

	// Start graceful Shutdown while the slow write is in flight.
	shutDone := make(chan error, 1)
	go func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutDone <- a.Shutdown(shutCtx)
	}()

	// SSE stream must disconnect promptly via CloseSSE().
	select {
	case <-sseClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("active SSE stream did not disconnect during App.Shutdown")
	}

	// Shutdown must wait for the slow in-flight request without prematurely canceling its context.
	select {
	case err := <-shutDone:
		t.Fatalf("App.Shutdown returned before in-flight request completed: err=%v", err)
	case res := <-slowResCh:
		t.Fatalf("in-flight request terminated prematurely during Shutdown: %+v (ctxCanceled=%v)", res, reqCtxCanceled.Load())
	case <-time.After(150 * time.Millisecond):
	}
	if reqCtxCanceled.Load() {
		t.Fatal("in-flight request context was canceled before srv.Shutdown finished")
	}

	// Allow the in-flight request to finish and verify 200 OK + clean Shutdown.
	close(release)
	select {
	case res := <-slowResCh:
		if res.err != nil || res.status != http.StatusOK || res.body != "saved" {
			t.Fatalf("slow in-flight response = %+v, want 200 'saved'", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("slow in-flight request did not finish after release")
	}
	if reqCtxCanceled.Load() {
		t.Fatal("in-flight request context was canceled during graceful Shutdown")
	}
	select {
	case err := <-shutDone:
		if err != nil {
			t.Fatalf("App.Shutdown returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("App.Shutdown did not complete after in-flight request finished")
	}
}
