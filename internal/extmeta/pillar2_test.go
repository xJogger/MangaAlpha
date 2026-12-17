package extmeta

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

type stubHappyEyeballsDialer struct {
	mu           sync.Mutex
	ipv6Canceled chan struct{}
	ipv4Addr     string
	dialed       []string
}

func (d *stubHappyEyeballsDialer) DialContext(ctx context.Context, _, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, addr)
	d.mu.Unlock()
	host, _, _ := net.SplitHostPort(addr)
	parsed := netip.MustParseAddr(host)
	if parsed.Is6() {
		// Simulate blackholed IPv6: block until ctx is canceled.
		<-ctx.Done()
		select {
		case <-d.ipv6Canceled:
		default:
			close(d.ipv6Canceled)
		}
		return nil, ctx.Err()
	}
	// Reachable IPv4 succeeds quickly via an in-memory pipe.
	c1, c2 := net.Pipe()
	_ = c2.Close()
	d.mu.Lock()
	d.ipv4Addr = addr
	d.mu.Unlock()
	return c1, nil
}

func TestSafeDialHappyEyeballsBlackholeIPv6FallsBackToIPv4(t *testing.T) {
	resolver := stubIPResolver{
		addrs: []net.IPAddr{
			{IP: net.ParseIP("2606:2800:220:1:248:1893:25c8:1946")},
			{IP: net.ParseIP("93.184.216.34")},
		},
	}
	dialer := &stubHappyEyeballsDialer{ipv6Canceled: make(chan struct{})}
	dial := makeSafeDialContext(dialer, resolver, false)

	started := time.Now()
	conn, err := dial(t.Context(), "tcp", "dual.example.test:443")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Happy Eyeballs dial failed: %v", err)
	}
	_ = conn.Close()

	if elapsed > 1500*time.Millisecond {
		t.Fatalf("Happy Eyeballs fallback took %v, expected ~250ms fast fallback over blackhole IPv6", elapsed)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("fallback started too early (%v), expected RFC 6555 ~250ms head start for preferred family", elapsed)
	}
	select {
	case <-dialer.ipv6Canceled:
	case <-time.After(time.Second):
		t.Fatal("winning IPv4 dial did not cancel blackholed IPv6 goroutine")
	}
	dialer.mu.Lock()
	gotIPv4 := dialer.ipv4Addr
	dialer.mu.Unlock()
	if gotIPv4 != "93.184.216.34:443" {
		t.Fatalf("unexpected winning IPv4 address: %q", gotIPv4)
	}
}

func TestSafeHTTPClientTransportPoolDefaults(t *testing.T) {
	client := NewSafeHTTPClient("", 20*time.Second)
	defer client.CloseIdleConnections()
	rt, ok := client.Transport.(*netguard.SafeRoundTripper)
	if !ok || rt.BaseTransport() == nil {
		t.Fatalf("expected *netguard.SafeRoundTripper wrapping *http.Transport, got %T", client.Transport)
	}
	base := rt.BaseTransport()
	if base.MaxIdleConns < 64 || base.MaxIdleConnsPerHost != 16 || base.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected transport pool config: MaxIdleConns=%d MaxIdleConnsPerHost=%d IdleConnTimeout=%v",
			base.MaxIdleConns, base.MaxIdleConnsPerHost, base.IdleConnTimeout)
	}
}

func TestCoverServiceReusesProxyClientAndIsolatesCallerCancel(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 1, 2, 3, 4}
	started := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		if hits.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return managerResponse(r, http.StatusOK, bytes.NewReader(png)), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})}
	covers, err := NewCoverService(CoverConfig{
		DataDir:        t.TempDir(),
		Client:         client,
		RequestsPerSec: 100,
		Burst:          10,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer covers.CloseIdleConnections()

	// 1. Proxy client pooling: same proxy reuses exact *http.Client; switching proxy replaces it.
	c1 := covers.httpClientForProxy("http://127.0.0.1:18080")
	c2 := covers.httpClientForProxy(" http://127.0.0.1:18080 ")
	if c1 != c2 {
		t.Fatal("expected httpClientForProxy to reuse *http.Client for identical proxy")
	}
	c3 := covers.httpClientForProxy("http://127.0.0.1:18081")
	if c3 == c1 {
		t.Fatal("expected new *http.Client when proxy URL changed")
	}

	// 2. Singleflight DoChan + WithoutCancel: first caller canceling must NOT break coalesced waiter!
	ctx1, cancel1 := context.WithCancel(t.Context())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := covers.GetOrFetch(ctx1, "src", "e1", "https://covers.example.test/c1.png")
		err1Ch <- err
	}()
	<-started

	res2Ch := make(chan CoverData, 1)
	err2Ch := make(chan error, 1)
	go func() {
		data, err := covers.GetOrFetch(t.Context(), "src", "e1", "https://covers.example.test/c1.png")
		res2Ch <- data
		err2Ch <- err
	}()
	time.Sleep(25 * time.Millisecond)

	// Cancel first caller while upstream request is in flight.
	cancel1()
	if err := <-err1Ch; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller expected context.Canceled, got %v", err)
	}

	close(release)
	data2 := <-res2Ch
	err2 := <-err2Ch
	if err2 != nil || !bytes.Equal(data2.Bytes, png) || hits.Load() != 1 {
		t.Fatalf("second coalesced waiter failed after first caller canceled: err=%v len=%d hits=%d", err2, len(data2.Bytes), hits.Load())
	}
	if !strings.HasSuffix(data2.CachePath, ".png") {
		t.Fatalf("unexpected cache path %q", data2.CachePath)
	}
}

type trackingTestConn struct {
	net.Conn
	closeOnce sync.Once
	closed    atomic.Bool
	closedCh  chan struct{}
}

func newTrackingTestConn() *trackingTestConn {
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return &trackingTestConn{
		Conn:     c1,
		closedCh: make(chan struct{}),
	}
}

func (c *trackingTestConn) Close() error {
	c.closed.Store(true)
	c.closeOnce.Do(func() { close(c.closedCh) })
	return c.Conn.Close()
}

type funcContextDialer func(ctx context.Context, network, addr string) (net.Conn, error)

func (f funcContextDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

func TestDialHappyEyeballsNoGoroutineOrConnLeakOnRaceAndCancel(t *testing.T) {
	const testFallbackDelay = 5 * time.Millisecond

	addrs := []netip.Addr{
		netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946"),
		netip.MustParseAddr("93.184.216.34"),
	}

	t.Run("late_winner_after_cancel_does_not_leak_goroutine_or_fd", func(t *testing.T) {
		runtime.GC()
		baseline := runtime.NumGoroutine()

		const iterations = 40
		for range iterations {
			lateConn := newTrackingTestConn()
			dialer := funcContextDialer(func(ctx context.Context, _, addr string) (net.Conn, error) {
				host, _, _ := net.SplitHostPort(addr)
				if netip.MustParseAddr(host).Is6() {
					// Wait until IPv4 wins and cancels raceCtx, then still return a valid conn.
					<-ctx.Done()
					return lateConn, nil
				}
				return newTrackingTestConn(), nil
			})
			conn, err := netguard.DialHappyEyeballsWithDelay(t.Context(), dialer, "tcp", "443", addrs, testFallbackDelay)
			if err != nil {
				t.Fatalf("dialHappyEyeballs failed: %v", err)
			}
			_ = conn.Close()
			select {
			case <-lateConn.closedCh:
			case <-time.After(time.Second):
				t.Fatal("late losing connection was not closed")
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for runtime.NumGoroutine() > baseline+8 {
			if time.Now().After(deadline) {
				t.Fatalf("goroutine leak detected: baseline=%d current=%d after %d races",
					baseline, runtime.NumGoroutine(), iterations)
			}
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
	})

	t.Run("simultaneous_both_succeed_closes_loser", func(t *testing.T) {
		v6Conn := newTrackingTestConn()
		v4Conn := newTrackingTestConn()
		bothStarted := make(chan struct{})
		dialer := funcContextDialer(func(_ context.Context, _, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if netip.MustParseAddr(host).Is6() {
				<-bothStarted
				return v6Conn, nil
			}
			close(bothStarted)
			return v4Conn, nil
		})

		winner, err := netguard.DialHappyEyeballsWithDelay(t.Context(), dialer, "tcp", "443", addrs, testFallbackDelay)
		if err != nil {
			t.Fatalf("dialHappyEyeballs failed: %v", err)
		}
		var loser *trackingTestConn
		if winner == v6Conn {
			loser = v4Conn
		} else if winner == v4Conn {
			loser = v6Conn
		} else {
			t.Fatalf("unexpected winner conn %T", winner)
		}
		select {
		case <-loser.closedCh:
		case <-time.After(time.Second):
			t.Fatal("simultaneous losing conn was not closed")
		}
		if winner.(*trackingTestConn).closed.Load() {
			t.Fatal("winning conn was unexpectedly closed")
		}
		_ = winner.Close()
	})

	t.Run("caller_cancel_drains_and_closes_connected_conns", func(t *testing.T) {
		runtime.GC()
		baseline := runtime.NumGoroutine()

		const iterations = 25
		for range iterations {
			ctx, cancel := context.WithCancel(t.Context())
			v6Conn := newTrackingTestConn()
			v4Conn := newTrackingTestConn()
			v6Started := make(chan struct{})
			v4Started := make(chan struct{})
			release := make(chan struct{})
			dialer := funcContextDialer(func(_ context.Context, _, addr string) (net.Conn, error) {
				host, _, _ := net.SplitHostPort(addr)
				if netip.MustParseAddr(host).Is6() {
					close(v6Started)
					<-release
					return v6Conn, nil
				}
				close(v4Started)
				<-release
				return v4Conn, nil
			})

			resCh := make(chan error, 1)
			go func() {
				conn, err := netguard.DialHappyEyeballsWithDelay(ctx, dialer, "tcp", "443", addrs, testFallbackDelay)
				if conn != nil {
					_ = conn.Close()
				}
				resCh <- err
			}()

			<-v6Started
			<-v4Started
			cancel()
			close(release)

			err := <-resCh
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled or nil race winner, got %v", err)
			}
			for name, tc := range map[string]*trackingTestConn{"v6": v6Conn, "v4": v4Conn} {
				select {
				case <-tc.closedCh:
				case <-time.After(time.Second):
					t.Fatalf("%s conn leaked open after caller cancel", name)
				}
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for runtime.NumGoroutine() > baseline+8 {
			if time.Now().After(deadline) {
				t.Fatalf("goroutine leak after cancel: baseline=%d current=%d",
					baseline, runtime.NumGoroutine())
			}
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
	})
}
