package netguard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/txguard"
)

type stubIPResolver struct {
	addrs []net.IPAddr
	err   error
	calls atomic.Int32
}

func (s *stubIPResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	s.calls.Add(1)
	return s.addrs, s.err
}

type recordingDialer struct {
	mu        sync.Mutex
	addresses []string
	err       error
}

func (d *recordingDialer) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addresses = append(d.addresses, addr)
	d.mu.Unlock()
	return nil, d.err
}

func (d *recordingDialer) snapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.addresses)
}

func TestNonCanonicalIPv4BlockedAcrossAllPaths(t *testing.T) {
	t.Parallel()

	nonCanonicalHosts := []string{
		"127.1",
		"127.0.1",
		"0177.0.0.1",
		"0177.0.0.01",
		"0x7f.0.0.1",
		"0X7F.0x0.0.1",
		"0x7f.0x0.0x0.0x1",
		"2130706433",
		"0x7f000001",
		"0X7F000001",
		"127.000.0.1",
		"0000127.0.0.1",
		"0x7f.1",
		"127.0x0.1",
		"127.1.",
		"127.0.0.1..",
		"example.123",
		"1.2.3.4.5",
		"0",
	}

	allowedURLs := []string{
		"https://115.com/catalog",
		"https://360.cn/catalog",
		"https://1.1.1.1/dns-query",
		"https://93.184.216.34/index.json",
		"https://123.example.test/data",
	}

	t.Run("ValidateExternalURL_and_AllowLoopback", func(t *testing.T) {
		for _, host := range nonCanonicalHosts {
			raw := "http://" + host + "/probe"
			if err := ValidateExternalURL(raw); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("ValidateExternalURL(%q) = %v, want ErrSSRFBlocked", raw, err)
			}
			// Even with allowLoopback=true, non-canonical IPv4 literals must be blocked.
			if err := ValidateExternalURLAllowLoopback(raw); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("ValidateExternalURLAllowLoopback(%q) = %v, want ErrSSRFBlocked", raw, err)
			}
		}
		for _, raw := range allowedURLs {
			if err := ValidateExternalURL(raw); err != nil {
				t.Errorf("ValidateExternalURL(%q) unexpected error: %v", raw, err)
			}
		}
		if err := ValidateExternalURLAllowLoopback("http://127.0.0.1:8080/ok"); err != nil {
			t.Errorf("ValidateExternalURLAllowLoopback(127.0.0.1) unexpected error: %v", err)
		}
	})

	t.Run("DirectClient", func(t *testing.T) {
		client := NewSafeHTTPClient("", 5*time.Second)
		defer client.CloseIdleConnections()
		for _, host := range nonCanonicalHosts {
			req, err := http.NewRequest(http.MethodGet, "http://"+host+"/probe", nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", host, err)
			}
			resp, doErr := client.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			if !errors.Is(doErr, ErrSSRFBlocked) {
				t.Errorf("direct client host %q: got %v, want ErrSSRFBlocked", host, doErr)
			}
		}
	})

	t.Run("MakeSafeDialContext_direct_and_allowLoopback", func(t *testing.T) {
		for _, allowLoopback := range []bool{false, true} {
			dialer := &recordingDialer{err: errors.New("unexpected dial")}
			resolver := &stubIPResolver{err: errors.New("unexpected DNS lookup")}
			dial := MakeSafeDialContext(dialer, resolver, allowLoopback)
			for _, host := range nonCanonicalHosts {
				if _, err := dial(t.Context(), "tcp", net.JoinHostPort(host, "80")); !errors.Is(err, ErrSSRFBlocked) {
					t.Errorf("allowLoopback=%v host %q: got %v, want ErrSSRFBlocked", allowLoopback, host, err)
				}
			}
			if got := resolver.calls.Load(); got != 0 {
				t.Errorf("allowLoopback=%v: expected 0 DNS lookups for non-canonical literals, got %d", allowLoopback, got)
			}
			if addrs := dialer.snapshot(); len(addrs) != 0 {
				t.Errorf("allowLoopback=%v: unexpected dials %v", allowLoopback, addrs)
			}
		}
	})

	t.Run("ProxyClient", func(t *testing.T) {
		var proxyHits atomic.Int32
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer proxy.Close()

		client := NewSafeHTTPClient(proxy.URL, 5*time.Second)
		defer client.CloseIdleConnections()

		for _, host := range nonCanonicalHosts {
			resp, err := client.Get("http://" + host + "/probe")
			if resp != nil {
				resp.Body.Close()
			}
			if !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("proxy client host %q: got %v, want ErrSSRFBlocked", host, err)
			}
		}
		if hits := proxyHits.Load(); hits != 0 {
			t.Fatalf("proxy received %d blocked requests", hits)
		}

		for _, raw := range []string{"http://115.com/ok", "http://360.cn/ok", "http://1.1.1.1/ok"} {
			resp, err := client.Get(raw)
			if err != nil {
				t.Fatalf("proxy client allowed %q failed: %v", raw, err)
			}
			resp.Body.Close()
		}
		if hits := proxyHits.Load(); hits != 3 {
			t.Fatalf("expected 3 allowed proxy requests, got %d", hits)
		}
	})

	t.Run("RedirectToNonCanonicalIPv4BlockedEvenWithAllowLoopback", func(t *testing.T) {
		redirectTargets := []string{
			"http://127.1/secret",
			"http://127.0.1/secret",
			"http://0177.0.0.1/secret",
			"http://0x7f.0.0.1/secret",
			"http://2130706433/secret",
			"http://0x7f000001/secret",
			"http://127.000.0.1/secret",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			target := r.URL.Query().Get("to")
			http.Redirect(w, r, target, http.StatusFound)
		}))
		defer srv.Close()

		client := NewSafeHTTPClientWithOptions("", 5*time.Second, WithAllowLoopbackForTest(true))
		defer client.CloseIdleConnections()

		for _, target := range redirectTargets {
			resp, err := client.Get(srv.URL + "/redir?to=" + target)
			if resp != nil {
				resp.Body.Close()
			}
			if !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("redirect to %q: got %v, want ErrSSRFBlocked", target, err)
			}
		}
	})
}

func TestStrictFakeIPOptionAndEnvironmentToggle(t *testing.T) {
	dialSentinel := errors.New("fixture dial reached")

	makeResolver := func(ips ...string) *stubIPResolver {
		r := &stubIPResolver{}
		for _, raw := range ips {
			addr := netip.MustParseAddr(raw)
			r.addrs = append(r.addrs, net.IPAddr{IP: addr.AsSlice(), Zone: addr.Zone()})
		}
		return r
	}

	t.Run("default_env_allows_transparent_proxy_fake_ip", func(t *testing.T) {
		t.Setenv(EnvStrictFakeIP, "")
		for _, tc := range []struct {
			name string
			ips  []string
			want []string
		}{
			{"fake_ipv4", []string{"198.18.0.42"}, []string{"198.18.0.42:443"}},
			{"fake_ipv6", []string{"fc00::1234"}, []string{"[fc00::1234]:443"}},
			{"dual_stack_prefers_ipv4", []string{"fc00::1234", "198.18.0.42"}, []string{"198.18.0.42:443", "[fc00::1234]:443"}},
		} {
			dialer := &recordingDialer{err: dialSentinel}
			dial := MakeSafeDialContext(dialer, makeResolver(tc.ips...), false)
			if _, err := dial(t.Context(), "tcp", "catalog.example.test:443"); !errors.Is(err, dialSentinel) {
				t.Fatalf("%s: err = %v, want dialSentinel", tc.name, err)
			}
			if got := dialer.snapshot(); !slices.Equal(got, tc.want) {
				t.Fatalf("%s: dialed %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("env_strict_fake_ip_blocks_fake_ip_ranges", func(t *testing.T) {
		for _, val := range []string{"1", "true", "TRUE", "Yes", "on", " ON "} {
			t.Setenv(EnvStrictFakeIP, val)
			for _, ips := range [][]string{
				{"198.18.0.42"},
				{"::ffff:198.18.0.42"},
				{"fc00::1234"},
				{"93.184.216.34", "198.18.0.42"},
				{"93.184.216.34", "fc00::1234"},
			} {
				dialer := &recordingDialer{err: dialSentinel}
				dial := MakeSafeDialContext(dialer, makeResolver(ips...), false)
				if _, err := dial(t.Context(), "tcp", "catalog.example.test:443"); !errors.Is(err, ErrSSRFBlocked) {
					t.Fatalf("env=%q ips=%v: got %v, want ErrSSRFBlocked", val, ips, err)
				}
				if got := dialer.snapshot(); len(got) != 0 {
					t.Fatalf("env=%q ips=%v: unexpected dials %v", val, ips, got)
				}
			}

			// Real public IP still succeeds under strict Fake-IP mode.
			pubDialer := &recordingDialer{err: dialSentinel}
			pubDial := MakeSafeDialContext(pubDialer, makeResolver("93.184.216.34"), false)
			if _, err := pubDial(t.Context(), "tcp", "catalog.example.test:443"); !errors.Is(err, dialSentinel) {
				t.Fatalf("env=%q public IP: got %v, want dialSentinel", val, err)
			}
		}
	})

	t.Run("option_injection_overrides_env", func(t *testing.T) {
		t.Setenv(EnvStrictFakeIP, "1")
		// WithStrictFakeIP(false) explicitly permits Fake-IP even when env=1.
		dialerAllow := &recordingDialer{err: dialSentinel}
		dialAllow := MakeSafeDialContext(dialerAllow, makeResolver("198.18.0.42"), false, WithStrictFakeIP(false))
		if _, err := dialAllow(t.Context(), "tcp", "catalog.example.test:443"); !errors.Is(err, dialSentinel) {
			t.Fatalf("WithStrictFakeIP(false): got %v, want dialSentinel", err)
		}

		t.Setenv(EnvStrictFakeIP, "0")
		// WithStrictFakeIP(true) explicitly blocks Fake-IP even when env=0.
		dialerBlock := &recordingDialer{err: dialSentinel}
		dialBlock := MakeSafeDialContext(dialerBlock, makeResolver("fc00::1234"), false, WithStrictFakeIP(true))
		if _, err := dialBlock(t.Context(), "tcp", "catalog.example.test:443"); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("WithStrictFakeIP(true): got %v, want ErrSSRFBlocked", err)
		}
	})
}

func TestNewSafeDownloadClientConfigAndSecurity(t *testing.T) {
	t.Parallel()

	if _, err := NewSafeDownloadClient("ftp://127.0.0.1:8080"); !errors.Is(err, ErrInvalidProxyURL) {
		t.Fatalf("invalid proxy error = %v, want ErrInvalidProxyURL", err)
	}

	client, err := NewSafeDownloadClient("")
	if err != nil {
		t.Fatalf("NewSafeDownloadClient: %v", err)
	}
	defer client.CloseIdleConnections()

	if client.Timeout != 0 {
		t.Fatalf("download client Timeout = %v, want 0", client.Timeout)
	}
	rt, ok := client.Transport.(*SafeRoundTripper)
	if !ok || rt.BaseTransport() == nil {
		t.Fatalf("expected *SafeRoundTripper with non-nil BaseTransport, got %T", client.Transport)
	}
	base := rt.BaseTransport()
	if base.TLSHandshakeTimeout != 15*time.Second || base.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("unexpected timeouts: TLS=%v ResponseHeader=%v", base.TLSHandshakeTimeout, base.ResponseHeaderTimeout)
	}
	if base.MaxIdleConns < 64 || base.MaxIdleConnsPerHost != 16 {
		t.Fatalf("unexpected pool defaults: MaxIdleConns=%d MaxIdleConnsPerHost=%d", base.MaxIdleConns, base.MaxIdleConnsPerHost)
	}
	if resp, err := client.Get("http://0177.0.0.1/catalog.sqlite.zst"); !errors.Is(err, ErrSSRFBlocked) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("expected ErrSSRFBlocked for non-canonical IPv4, got %v", err)
	}

	// Verify redirect header stripping & hop limit on download client.
	var gotAuth atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("stream-ok"))
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/asset", http.StatusFound)
	}))
	defer originSrv.Close()

	dlLoopback, err := NewSafeDownloadClientWithOptions("", WithAllowLoopbackForTest(true))
	if err != nil {
		t.Fatalf("NewSafeDownloadClientWithOptions: %v", err)
	}
	defer dlLoopback.CloseIdleConnections()

	req, _ := http.NewRequest(http.MethodGet, originSrv.URL+"/start", nil)
	req.Header.Set("Authorization", "Bearer test-only-token")
	resp, err := dlLoopback.Do(req)
	if err != nil {
		t.Fatalf("cross-host redirect download failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "stream-ok" {
		t.Fatalf("unexpected body %q", string(body))
	}
	if gotAuth.Load() != "" {
		t.Fatalf("expected Authorization header stripped on cross-host redirect, got %v", gotAuth.Load())
	}
}

type zeroByteThenStallReader struct {
	ctx   context.Context
	reads int
}

func (z *zeroByteThenStallReader) Read(_ []byte) (int, error) {
	z.reads++
	if z.reads <= 3 {
		time.Sleep(35 * time.Millisecond)
		return 0, nil
	}
	<-z.ctx.Done()
	return 0, z.ctx.Err()
}

func TestIdleTimeoutReaderSlowStreamStallAndZeroLeak(t *testing.T) {
	t.Parallel()

	t.Run("continuous_slow_stream_exceeding_idle_timeout_succeeds", func(t *testing.T) {
		const (
			chunks      = 6
			chunkDelay  = 45 * time.Millisecond
			idleTimeout = 120 * time.Millisecond
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			for i := range chunks {
				if i > 0 {
					select {
					case <-time.After(chunkDelay):
					case <-r.Context().Done():
						return
					}
				}
				_, _ = w.Write([]byte("chunk-data|"))
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer srv.Close()

		client, err := NewSafeDownloadClientWithOptions("", WithAllowLoopbackForTest(true))
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()

		dlCtx, cancelDL := context.WithCancel(t.Context())
		defer cancelDL()
		req, _ := http.NewRequestWithContext(dlCtx, http.MethodGet, srv.URL+"/slow", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do: %v", err)
		}
		defer resp.Body.Close()

		reader := NewIdleTimeoutReader(resp.Body, idleTimeout, cancelDL)
		defer reader.Close()

		started := time.Now()
		got, err := io.ReadAll(reader)
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("continuous slow stream failed: %v", err)
		}
		want := bytes.Repeat([]byte("chunk-data|"), chunks)
		if !bytes.Equal(got, want) {
			t.Fatalf("body mismatch: got %d bytes, want %d", len(got), len(want))
		}
		if elapsed < idleTimeout {
			t.Fatalf("test setup check: elapsed %v should exceed idleTimeout %v", elapsed, idleTimeout)
		}
	})

	t.Run("stalled_stream_triggers_cancel_and_deadline_exceeded", func(t *testing.T) {
		serverDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(serverDone)
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("initial-bytes"))
			if flusher != nil {
				flusher.Flush()
			}
			// Stall indefinitely until client aborts.
			<-r.Context().Done()
		}))
		defer srv.Close()

		client, err := NewSafeDownloadClientWithOptions("", WithAllowLoopbackForTest(true))
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()

		var cancelCalled atomic.Bool
		dlCtx, rawCancel := context.WithCancel(t.Context())
		cancelDL := func() {
			cancelCalled.Store(true)
			rawCancel()
		}
		defer rawCancel()

		req, _ := http.NewRequestWithContext(dlCtx, http.MethodGet, srv.URL+"/stall", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do: %v", err)
		}
		defer resp.Body.Close()

		reader := NewIdleTimeoutReader(resp.Body, 100*time.Millisecond, cancelDL)
		defer reader.Close()

		started := time.Now()
		_, readErr := io.ReadAll(reader)
		elapsed := time.Since(started)
		if !errors.Is(readErr, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded on stall, got %v", readErr)
		}
		if errors.Is(readErr, context.Canceled) {
			t.Fatalf("stall error must not masquerade as context.Canceled: %v", readErr)
		}
		if !cancelCalled.Load() {
			t.Fatal("expected watchdog to invoke cancel on stall")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("stall took too long to abort: %v", elapsed)
		}
		select {
		case <-serverDone:
		case <-time.After(2 * time.Second):
			t.Fatal("server handler did not observe request cancellation")
		}
	})

	t.Run("zero_byte_reads_do_not_reset_watchdog", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		src := &zeroByteThenStallReader{ctx: ctx}
		reader := NewIdleTimeoutReader(src, 90*time.Millisecond, cancel)
		defer reader.Close()

		buf := make([]byte, 32)
		var finalErr error
		for {
			_, err := reader.Read(buf)
			if err != nil {
				finalErr = err
				break
			}
		}
		if !errors.Is(finalErr, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded for 0-byte spinning reader, got %v", finalErr)
		}
	})

	t.Run("close_stops_timer_idempotently_without_leak", func(t *testing.T) {
		runtime.GC()
		baseline := runtime.NumGoroutine()

		var cancelCount atomic.Int32
		for range 50 {
			reader := NewIdleTimeoutReader(bytes.NewReader([]byte("ok")), 40*time.Millisecond, func() {
				cancelCount.Add(1)
			})
			if err := reader.Close(); err != nil {
				t.Fatalf("first Close: %v", err)
			}
			if err := reader.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
		}

		// Wait past idleTimeout to confirm no closed timer fired.
		time.Sleep(100 * time.Millisecond)
		if got := cancelCount.Load(); got != 0 {
			t.Fatalf("closed timers fired %d times, want 0", got)
		}

		// Also verify default <=0 timeout uses 60s and closes cleanly.
		defaultReader := NewIdleTimeoutReader(bytes.NewReader([]byte("ok")), 0, func() {
			cancelCount.Add(1)
		})
		if err := defaultReader.Close(); err != nil {
			t.Fatalf("default Close: %v", err)
		}
		if runtime.NumGoroutine() > baseline+8 {
			t.Fatalf("unexpected goroutine growth: baseline=%d current=%d", baseline, runtime.NumGoroutine())
		}
	})
}

func TestNetguardRoundTripBlocksMainDBTxAndStripsMountChainOnCrossHostRedirect(t *testing.T) {
	t.Parallel()

	var seenMu sync.Mutex
	var seenMountChain, seenAPIKey string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMu.Lock()
		seenMountChain = r.Header.Get("X-MA-Mount-Chain")
		seenAPIKey = r.Header.Get("X-API-Key")
		seenMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir" {
			http.Redirect(w, r, targetSrv.URL+"/dest", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer originSrv.Close()

	safeClient := NewSafeHTTPClientWithOptions("", 5*time.Second, WithAllowLoopbackForTest(true))
	defer safeClient.CloseIdleConnections()

	pinnedClient, err := NewPinnedOriginClient(originSrv.URL, 5*time.Second, WithAllowLoopbackForTest(true))
	if err != nil {
		t.Fatalf("NewPinnedOriginClient: %v", err)
	}
	defer pinnedClient.CloseIdleConnections()

	// 1. Both SafeRoundTripper and pinnedOriginRoundTripper panic under txguard.MarkMainDBTx.
	markedCtx := txguard.MarkMainDBTx(context.Background())
	for _, tc := range []struct {
		name   string
		client *http.Client
		want   string
	}{
		{"SafeRoundTripper", safeClient, "txguard violation: netguard.SafeRoundTripper.RoundTrip"},
		{"pinnedOriginRoundTripper", pinnedClient, "txguard violation: netguard.pinnedOriginRoundTripper.RoundTrip"},
	} {
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			req, reqErr := http.NewRequestWithContext(markedCtx, http.MethodGet, originSrv.URL+"/ok", nil)
			if reqErr != nil {
				t.Fatalf("%s: NewRequestWithContext: %v", tc.name, reqErr)
			}
			resp, _ := tc.client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
		}()
		msg, ok := recovered.(string)
		if !ok || !bytes.Contains([]byte(msg), []byte(tc.want)) {
			t.Fatalf("%s: recovered = %T(%v), want panic containing %q", tc.name, recovered, recovered, tc.want)
		}
	}

	// 2. Cross-host redirect through SafeHTTPClient strips X-MA-Mount-Chain and X-API-Key too.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, originSrv.URL+"/redir", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set("X-MA-Mount-Chain", "node-a,node-b")
	req.Header.Set("X-API-Key", "secret-key")
	resp, err := safeClient.Do(req)
	if err != nil {
		t.Fatalf("safeClient cross-host redirect: %v", err)
	}
	_ = resp.Body.Close()
	seenMu.Lock()
	defer seenMu.Unlock()
	if seenMountChain != "" || seenAPIKey != "" {
		t.Fatalf("SafeHTTPClient cross-host redirect leaked headers: mountChain=%q apiKey=%q", seenMountChain, seenAPIKey)
	}
}

func TestSSRFIPv6Zone6to4NAT64CGNATTeredoAndReservedBoundaries(t *testing.T) {
	t.Parallel()

	// Valid public IPv4/IPv6 targets that must NOT be false-positived.
	allowedPublicAddrs := []string{
		"93.184.216.34",
		"1.1.1.1",
		"100.63.255.254", // just below CGNAT 100.64.0.0/10
		"100.128.0.1",    // just above CGNAT 100.64.0.0/10
		"2606:2800:220:1:248:1893:25c8:1946",
		"2001:4860:4860::8888",
		"2400:cb00:2048:1::6814:155",
	}
	allowedPublicURLs := []string{
		"https://93.184.216.34/index.json",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/index.json",
		"https://[2001:4860:4860::8888]/dns-query",
		"http://100.63.255.254/ok",
		"http://100.128.0.1/ok",
	}

	// SSRF bypass vectors that must be blocked across URL validation, IsPublicAddr,
	// literal dialing, DNS resolution (rebinding), and HTTP redirects — even when
	// allowLoopback=true (except canonical 127.0.0.1 / ::1 which are verified separately).
	blockedURLsAlways := []string{
		// IPv6 Zone ID (percent-encoded %25 in URL)
		"http://[::1%25lo]:8080/secret",
		"http://[fe80::1%25eth0]/secret",
		"http://[::ffff:127.0.0.1%25eth0]/secret",
		"http://[2606:2800:220:1:248:1893:25c8:1946%25eth0]/secret",
		// 6to4 (2002::/16) embedding loopback, private, and public IPv4
		"http://[2002:7f00:0001::1]/secret",
		"http://[2002:c0a8:0101::1]/secret",
		"http://[2002:0a00:0001::1]/secret",
		"http://[2002:5db8:d822::1]/secret",
		// NAT64 well-known (64:ff9b::/96) and local-use (64:ff9b:1::/48)
		"http://[64:ff9b::127.0.0.1]/secret",
		"http://[64:ff9b::10.0.0.1]/secret",
		"http://[64:ff9b::169.254.169.254]/secret",
		"http://[64:ff9b::93.184.216.34]/secret",
		"http://[64:ff9b:1::10.0.0.1]/secret",
		"http://[64:ff9b:1::127.0.0.1]/secret",
		// CGNAT (100.64.0.0/10) and IPv4-mapped IPv6 forms
		"http://100.64.0.1/secret",
		"http://100.127.255.254/secret",
		"http://[::ffff:100.64.0.1]/secret",
		"http://[::ffff:6440:1]/secret",
		"http://[::ffff:647f:fffe]/secret",
		// Teredo (2001::/32)
		"http://[2001::1]/secret",
		"http://[2001:0:4136:e378:8000:63bf:3fff:fdd2]/secret",
		// IPv4-mapped loopback/metadata, unspecified, IPv4-compatible, IPv4-translated, documentation, trailing dots
		"http://[::ffff:127.0.0.1]/secret",
		"http://[::ffff:169.254.169.254]/secret",
		"http://0.0.0.0/secret",
		"http://[::]/secret",
		"http://[::127.0.0.1]/secret",
		"http://[::10.0.0.1]/secret",
		"http://[::169.254.169.254]/secret",
		"http://[::ffff:0:127.0.0.1]/secret",
		"http://[::ffff:0:169.254.169.254]/secret",
		"http://192.0.2.1/secret",
		"http://192.88.99.1/secret",
		"http://[2001:db8::1]/secret",
		"http://[3fff::1]/secret",
		"http://localhost../secret",
		"http://nas.local../secret",
	}

	// Raw (unencoded) '%' zone IDs fail RFC 6874 URL parsing (ErrInvalidURL) and
	// must also be rejected if constructed directly in a dial target or *url.URL.
	rawZoneURLs := []string{
		"http://[::1%lo]:8080/secret",
		"http://[fe80::1%eth0]/secret",
		"http://[::ffff:127.0.0.1%eth0]/secret",
	}

	blockedParsedAddrsAlways := []string{
		"::1%lo",
		"fe80::1%eth0",
		"::ffff:127.0.0.1%eth0",
		"2606:2800:220:1:248:1893:25c8:1946%eth0",
		"2002:7f00:0001::1",
		"2002:c0a8:0101::1",
		"2002:0a00:0001::1",
		"2002:5db8:d822::1",
		"64:ff9b::127.0.0.1",
		"64:ff9b::10.0.0.1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::10.0.0.1",
		"100.64.0.1",
		"100.127.255.254",
		"::ffff:100.64.0.1",
		"::ffff:6440:1",
		"2001::1",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"0.0.0.0",
		"::",
		"::127.0.0.1",
		"::169.254.169.254",
		"::ffff:0:127.0.0.1",
		"192.0.2.1",
		"192.0.2.25",
		"192.88.99.1",
	}

	t.Run("IsPublicAddr", func(t *testing.T) {
		for _, raw := range allowedPublicAddrs {
			addr := netip.MustParseAddr(raw)
			if !IsPublicAddr(addr, false) || !IsPublicAddr(addr, true) {
				t.Errorf("IsPublicAddr(%q) = false, want true", raw)
			}
		}
		for _, raw := range blockedParsedAddrsAlways {
			addr := netip.MustParseAddr(raw)
			if IsPublicAddr(addr, false) {
				t.Errorf("IsPublicAddr(%q, false) = true, want false", raw)
			}
			if IsPublicAddr(addr, true) {
				t.Errorf("IsPublicAddr(%q, true) = true, want false", raw)
			}
		}
		// Canonical loopbacks still work only when allowLoopback=true.
		for _, raw := range []string{"127.0.0.1", "::1"} {
			addr := netip.MustParseAddr(raw)
			if IsPublicAddr(addr, false) {
				t.Errorf("IsPublicAddr(%q, false) = true, want false", raw)
			}
			if !IsPublicAddr(addr, true) {
				t.Errorf("IsPublicAddr(%q, true) = false, want true", raw)
			}
		}
	})

	t.Run("ValidateExternalURL_and_AllowLoopback", func(t *testing.T) {
		for _, raw := range allowedPublicURLs {
			if err := ValidateExternalURL(raw); err != nil {
				t.Errorf("ValidateExternalURL(%q) unexpected err: %v", raw, err)
			}
		}
		for _, raw := range blockedURLsAlways {
			if err := ValidateExternalURL(raw); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("ValidateExternalURL(%q) = %v, want ErrSSRFBlocked", raw, err)
			}
			if err := ValidateExternalURLAllowLoopback(raw); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("ValidateExternalURLAllowLoopback(%q) = %v, want ErrSSRFBlocked", raw, err)
			}
		}
		for _, raw := range rawZoneURLs {
			if err := ValidateExternalURL(raw); err == nil {
				t.Errorf("ValidateExternalURL(%q) = nil, want rejection", raw)
			}
			if err := ValidateExternalURLAllowLoopback(raw); err == nil {
				t.Errorf("ValidateExternalURLAllowLoopback(%q) = nil, want rejection", raw)
			}
		}
	})

	t.Run("SafeRoundTripper_rejects_raw_percent_zone_in_constructed_URL", func(t *testing.T) {
		client := NewSafeHTTPClientWithOptions("", 5*time.Second, WithAllowLoopbackForTest(true))
		defer client.CloseIdleConnections()
		for _, host := range []string{
			"[::1%lo]:8080",
			"[::1%25lo]:8080",
			"[fe80::1%eth0]:80",
			"[::ffff:127.0.0.1%eth0]:80",
			"[::ffff:127.0.0.1%25eth0]:80",
			"[::1%]:80",
			"[::ffff:127.0.0.1%]:80",
		} {
			req := &http.Request{
				Method: http.MethodGet,
				URL:    &url.URL{Scheme: "http", Host: host, Path: "/probe"},
				Header: make(http.Header),
			}
			resp, err := client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("SafeRoundTripper host %q: got %v, want ErrSSRFBlocked", host, err)
			}
		}
	})

	t.Run("MakeSafeDialContext_literal_and_DNS_rebinding", func(t *testing.T) {
		dialSentinel := errors.New("fixture dial reached")
		for _, allowLoopback := range []bool{false, true} {
			// Literal targets (including raw % and %25 zone forms) must be blocked without DNS.
			literalHosts := append(slices.Clone(blockedParsedAddrsAlways),
				"::1%25lo",
				"::ffff:127.0.0.1%25eth0",
				"fe80::1%25eth0",
				"::1%",
				"::ffff:127.0.0.1%",
			)
			dialer := &recordingDialer{err: dialSentinel}
			resolver := &stubIPResolver{err: errors.New("unexpected DNS lookup")}
			dial := MakeSafeDialContext(dialer, resolver, allowLoopback)
			for _, host := range literalHosts {
				if _, err := dial(t.Context(), "tcp", net.JoinHostPort(host, "8080")); !errors.Is(err, ErrSSRFBlocked) {
					t.Errorf("allowLoopback=%v literal %q: got %v, want ErrSSRFBlocked", allowLoopback, host, err)
				}
			}
			if resolver.calls.Load() != 0 {
				t.Errorf("allowLoopback=%v: expected 0 DNS lookups for blocked literals, got %d", allowLoopback, resolver.calls.Load())
			}
			if got := dialer.snapshot(); len(got) != 0 {
				t.Errorf("allowLoopback=%v: unexpected dials %v", allowLoopback, got)
			}

			// DNS answers containing any blocked address (including mixed public + blocked) must fail closed.
			for _, raw := range blockedParsedAddrsAlways {
				addr := netip.MustParseAddr(raw)
				if addr.Unmap().IsUnspecified() && addr.Zone() == "" {
					// Unspecified DNS placeholders are skipped; test pure unspecified below.
					continue
				}
				if allowLoopback && addr.Is4In6() && addr.Zone() == "" && addr.Unmap().IsLoopback() {
					// In Go's net.IP, a 16-byte IPv4-in-IPv6 slice is indistinguishable from
					// a canonical IPv4 127.0.0.1 returned by LookupIPAddr; literal blocking
					// is verified above and DNS allowLoopback=false blocking is verified here.
					continue
				}
				ipAddrs := []net.IPAddr{
					{IP: netip.MustParseAddr("93.184.216.34").AsSlice()},
					{IP: addr.AsSlice(), Zone: addr.Zone()},
				}
				dnsDialer := &recordingDialer{err: dialSentinel}
				dnsDial := MakeSafeDialContext(dnsDialer, &stubIPResolver{addrs: ipAddrs}, allowLoopback)
				if _, err := dnsDial(t.Context(), "tcp", "rebind.example.test:443"); !errors.Is(err, ErrSSRFBlocked) {
					t.Errorf("allowLoopback=%v DNS mixed %q: got %v, want ErrSSRFBlocked", allowLoopback, raw, err)
				}
				if got := dnsDialer.snapshot(); len(got) != 0 {
					t.Errorf("allowLoopback=%v DNS mixed %q: unexpected dials %v", allowLoopback, raw, got)
				}
			}

			// Valid public IPv4/IPv6 DNS answers succeed.
			for _, pub := range allowedPublicAddrs {
				addr := netip.MustParseAddr(pub)
				pubDialer := &recordingDialer{err: dialSentinel}
				pubDial := MakeSafeDialContext(pubDialer, &stubIPResolver{addrs: []net.IPAddr{{IP: addr.AsSlice()}}}, allowLoopback)
				if _, err := pubDial(t.Context(), "tcp", "public.example.test:443"); !errors.Is(err, dialSentinel) {
					t.Errorf("allowLoopback=%v public DNS %q: got %v, want dialSentinel", allowLoopback, pub, err)
				}
			}
		}
	})
}

func TestSafeCheckRedirectMultiHopZeroHeaderReattachment(t *testing.T) {
	t.Parallel()

	sensitiveHeaders := []string{
		"Authorization",
		"Cookie",
		"X-API-Key",
		"Proxy-Authorization",
		"X-MA-Mount-Chain",
		"X-MangaAlpha-Feedback-Code",
	}

	var mu sync.Mutex
	seenByPath := make(map[string]http.Header)
	record := func(tag string, h http.Header) {
		mu.Lock()
		seenByPath[tag] = h.Clone()
		mu.Unlock()
	}

	var originURL string
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("B:"+r.URL.Path, r.Header)
		switch r.URL.Path {
		case "/1":
			http.Redirect(w, r, "/2", http.StatusFound)
		case "/2":
			w.WriteHeader(http.StatusOK)
		case "/bounce":
			http.Redirect(w, r, originURL+"/landed", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvB.Close()

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("A:"+r.URL.Path, r.Header)
		switch r.URL.Path {
		case "/multi":
			http.Redirect(w, r, srvB.URL+"/1", http.StatusFound)
		case "/bounce-start":
			http.Redirect(w, r, srvB.URL+"/bounce", http.StatusFound)
		case "/same1":
			http.Redirect(w, r, "/same2", http.StatusFound)
		case "/same2", "/landed":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvA.Close()
	originURL = srvA.URL

	client := NewSafeHTTPClientWithOptions("", 5*time.Second, WithAllowLoopbackForTest(true))
	defer client.CloseIdleConnections()

	sendWithAllHeaders := func(rawURL string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", rawURL, err)
		}
		req.Header.Set("Authorization", "Bearer top-secret")
		req.Header.Set("Cookie", "sid=secret-cookie")
		req.Header.Set("X-API-Key", "api-secret-key")
		req.Header.Set("Proxy-Authorization", "Basic cHJveHk6c2VjcmV0")
		req.Header.Set("X-MA-Mount-Chain", "node-1,node-2")
		req.Header.Set("X-MangaAlpha-Feedback-Code", "MAFB23456789ABCDEFGHJKMNPQRS")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do(%q): %v", rawURL, err)
		}
		_ = resp.Body.Close()
	}

	// 1. Multi-hop cross-origin A -> B/1 -> B/2 must NOT re-attach any sensitive header on hop 2.
	sendWithAllHeaders(srvA.URL + "/multi")
	for _, tag := range []string{"B:/1", "B:/2"} {
		mu.Lock()
		hdrs := seenByPath[tag]
		mu.Unlock()
		if hdrs == nil {
			t.Fatalf("missing recorded hop %s", tag)
		}
		for _, name := range sensitiveHeaders {
			if got := hdrs.Get(name); got != "" {
				t.Errorf("hop %s leaked sensitive header %s=%q", tag, name, got)
			}
		}
	}

	// 2. Bounce-back A -> B/bounce -> A/landed must keep sensitive headers stripped after leaving A.
	sendWithAllHeaders(srvA.URL + "/bounce-start")
	mu.Lock()
	landedHdrs := seenByPath["A:/landed"]
	mu.Unlock()
	if landedHdrs == nil {
		t.Fatal("missing recorded hop A:/landed")
	}
	for _, name := range sensitiveHeaders {
		if got := landedHdrs.Get(name); got != "" {
			t.Errorf("bounce-back hop A:/landed leaked sensitive header %s=%q", name, got)
		}
	}

	// 3. Same-origin A/same1 -> A/same2 preserves headers cleanly.
	sendWithAllHeaders(srvA.URL + "/same1")
	mu.Lock()
	sameHdrs := seenByPath["A:/same2"]
	mu.Unlock()
	if sameHdrs == nil || sameHdrs.Get("X-API-Key") != "api-secret-key" || sameHdrs.Get("Authorization") != "Bearer top-secret" {
		t.Fatalf("same-origin redirect unexpectedly stripped headers: %+v", sameHdrs)
	}
}

func TestValidateTargetURLRejectsEmbeddedUserAndInvalidPortOnRedirect(t *testing.T) {
	t.Parallel()

	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()
	targetParsed, err := url.Parse(targetSrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("to"))
		w.WriteHeader(http.StatusFound)
	}))
	defer redirSrv.Close()

	client := NewSafeHTTPClientWithOptions("", 5*time.Second, WithAllowLoopbackForTest(true))
	defer client.CloseIdleConnections()

	cases := []struct {
		name    string
		target  string
		wantErr error
	}{
		{"embedded_user_pass", "http://user:pass@" + targetParsed.Host + "/secret", ErrSSRFBlocked},
		{"embedded_user_only", "http://admin@" + targetParsed.Host + "/secret", ErrSSRFBlocked},
		{"port_zero", "http://127.0.0.1:0/secret", ErrInvalidURL},
		{"port_above_65535", "http://127.0.0.1:65536/secret", ErrInvalidURL},
		{"port_large_overflow", "http://127.0.0.1:999999/secret", ErrInvalidURL},
	}

	for _, tc := range cases {
		t.Run("redirect/"+tc.name, func(t *testing.T) {
			resp, doErr := client.Get(redirSrv.URL + "?to=" + url.QueryEscape(tc.target))
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(doErr, tc.wantErr) {
				t.Fatalf("redirect to %q: got %v, want %v", tc.target, doErr, tc.wantErr)
			}
		})
	}

	// Constructed *url.URL with non-numeric port must also fail in validateTargetURL / SafeRoundTripper.
	if err := validateTargetURL(&url.URL{Scheme: "http", Host: "127.0.0.1:abc", Path: "/secret"}, true); !errors.Is(err, ErrInvalidURL) {
		t.Errorf("validateTargetURL(non-numeric port) = %v, want ErrInvalidURL", err)
	}

	// Direct ValidateExternalURL must also reject invalid ports.
	for _, raw := range []string{"https://example.com:0/x", "https://example.com:65536/x", "https://example.com:99999/x"} {
		if err := ValidateExternalURL(raw); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("ValidateExternalURL(%q) = %v, want ErrInvalidURL", raw, err)
		}
	}
}
