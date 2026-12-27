package netguard

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sequencedIPResolver struct {
	mu      sync.Mutex
	results [][]net.IPAddr
	calls   int
}

func (r *sequencedIPResolver) LookupIPAddr(_ context.Context, _ string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := r.calls
	r.calls++
	if len(r.results) == 0 {
		return nil, nil
	}
	if idx >= len(r.results) {
		idx = len(r.results) - 1
	}
	return r.results[idx], nil
}

type hostMapResolver struct {
	mu    sync.Mutex
	hosts map[string][]net.IPAddr
}

func (r *hostMapResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if addrs, ok := r.hosts[strings.ToLower(host)]; ok {
		return addrs, nil
	}
	return nil, errors.New("unexpected DNS lookup for " + host)
}

func makeIPAddrs(ips ...string) []net.IPAddr {
	out := make([]net.IPAddr, 0, len(ips))
	for _, raw := range ips {
		addr := netip.MustParseAddr(raw)
		out = append(out, net.IPAddr{IP: addr.AsSlice(), Zone: addr.Zone()})
	}
	return out
}

func TestNormalizeOriginAndSameOrigin(t *testing.T) {
	t.Parallel()

	t.Run("NormalizeOrigin_valid", func(t *testing.T) {
		cases := []struct {
			raw        string
			wantScheme string
			wantHost   string
			wantPort   string
		}{
			{"http://Example.COM/api", "http", "example.com", "80"},
			{"https://Example.COM./api", "https", "example.com", "443"},
			{"http://example.com:080/v1", "http", "example.com", "80"},
			{"https://example.com:8443/v1", "https", "example.com", "8443"},
			{"http://127.0.0.1:25600/api", "http", "127.0.0.1", "25600"},
			{"http://[0:0:0:0:0:0:0:1]:25600/api", "http", "::1", "25600"},
			{"https://[FC00:0000::1]/api", "https", "fc00::1", "443"},
		}
		for _, tc := range cases {
			scheme, host, port, err := NormalizeOrigin(tc.raw)
			if err != nil {
				t.Fatalf("NormalizeOrigin(%q) unexpected err: %v", tc.raw, err)
			}
			if scheme != tc.wantScheme || host != tc.wantHost || port != tc.wantPort {
				t.Errorf("NormalizeOrigin(%q) = (%q,%q,%q), want (%q,%q,%q)",
					tc.raw, scheme, host, port, tc.wantScheme, tc.wantHost, tc.wantPort)
			}
		}
	})

	t.Run("NormalizeOrigin_invalid", func(t *testing.T) {
		invalid := []string{
			"",
			"   ",
			"ftp://example.com/file",
			"file:///etc/passwd",
			"http://",
			"http:///only-path",
			"http://.:80/",
			"http://user:pass@example.com/",
			"http://example.com:0/",
			"http://example.com:65536/",
			"http://example.com:99999/",
			"http://example.com:abc/",
		}
		for _, raw := range invalid {
			if _, _, _, err := NormalizeOrigin(raw); !errors.Is(err, ErrInvalidURL) {
				t.Errorf("NormalizeOrigin(%q) err = %v, want ErrInvalidURL", raw, err)
			}
		}
	})

	t.Run("SameOrigin", func(t *testing.T) {
		mustURL := func(raw string) *url.URL {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", raw, err)
			}
			return u
		}

		if SameOrigin(nil, mustURL("https://example.com")) || SameOrigin(mustURL("https://example.com"), nil) {
			t.Fatal("SameOrigin with nil must return false")
		}
		if !SameOrigin(mustURL("HTTPS://Example.COM:443/a?x=1"), mustURL("https://example.com./b")) {
			t.Fatal("expected canonical HTTPS default-port URLs to match")
		}
		if !SameOrigin(mustURL("http://[::1]:8080/a"), mustURL("http://[0:0:0:0:0:0:0:1]:8080/b")) {
			t.Fatal("expected canonical IPv6 loopback URLs to match")
		}
		if SameOrigin(mustURL("https://example.com:8443/a"), mustURL("http://example.com:8443/a")) {
			t.Fatal("https vs http must not be same origin")
		}
		if SameOrigin(mustURL("http://127.0.0.1:8080/a"), mustURL("http://127.0.0.1:8081/a")) {
			t.Fatal("different ports must not be same origin")
		}
		if SameOrigin(mustURL("http://127.0.0.1:8080/a"), mustURL("http://[::ffff:127.0.0.1]:8080/a")) {
			t.Fatal("IPv4 and IPv4-mapped IPv6 must not be treated as same origin")
		}
		if SameOrigin(mustURL("https://user:pass@example.com/a"), mustURL("https://example.com/a")) {
			t.Fatal("URL with embedded credentials must not match")
		}
	})
}

func TestPinnedOriginClientPrivateLANPolicy(t *testing.T) {
	t.Parallel()

	dialSentinel := errors.New("fixture dial reached")

	privateLANTargets := []struct {
		name     string
		baseURL  string
		wantDial string
	}{
		{"rfc1918_10", "http://10.0.0.1:25600", "10.0.0.1:25600"},
		{"rfc1918_172", "http://172.16.0.1:25600", "172.16.0.1:25600"},
		{"rfc1918_192", "http://192.168.1.10:25600", "192.168.1.10:25600"},
		{"cgnat_100_64", "http://100.64.0.1:25600", "100.64.0.1:25600"},
		{"ipv6_ula_fc00", "http://[fc00::1]:25600", "[fc00::1]:25600"},
		{"ipv6_ula_fd00", "http://[fd12:3456:789a::1]:25600", "[fd12:3456:789a::1]:25600"},
	}

	t.Run("blocked_when_allowPrivateLAN_false", func(t *testing.T) {
		for _, tc := range privateLANTargets {
			if _, err := NewPinnedOriginClient(tc.baseURL, 5*time.Second, WithAllowPrivateLAN(false)); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("%s (%s): got %v, want ErrSSRFBlocked", tc.name, tc.baseURL, err)
			}
			// Default without option must also block.
			if _, err := NewPinnedOriginClient(tc.baseURL, 5*time.Second); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("%s default (%s): got %v, want ErrSSRFBlocked", tc.name, tc.baseURL, err)
			}
		}
		for _, lanHost := range []string{"http://nas:25600", "http://nas.local:25600", "http://suwayomi.lan:4567"} {
			if _, err := NewPinnedOriginClient(lanHost, 5*time.Second); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("default LAN host %q: got %v, want ErrSSRFBlocked", lanHost, err)
			}
		}
	})

	t.Run("allowed_when_allowPrivateLAN_true", func(t *testing.T) {
		for _, tc := range privateLANTargets {
			dialer := &recordingDialer{err: dialSentinel}
			resolver := &stubIPResolver{err: errors.New("unexpected DNS lookup for literal IP")}
			client, err := newPinnedOriginClient(
				tc.baseURL,
				5*time.Second,
				applyClientOptions([]ClientOption{WithAllowPrivateLAN(true)}),
				dialer,
				resolver,
			)
			if err != nil {
				t.Fatalf("%s (%s): NewPinnedOriginClient unexpected err: %v", tc.name, tc.baseURL, err)
			}
			defer client.CloseIdleConnections()

			resp, doErr := client.Get(tc.baseURL + "/api/v1/instance-identity")
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(doErr, dialSentinel) {
				t.Fatalf("%s: Get err = %v, want dialSentinel", tc.name, doErr)
			}
			if got := dialer.snapshot(); !slices.Equal(got, []string{tc.wantDial}) {
				t.Fatalf("%s: dialed %v, want [%s]", tc.name, got, tc.wantDial)
			}
			if resolver.calls.Load() != 0 {
				t.Fatalf("%s: expected 0 DNS lookups for literal IP, got %d", tc.name, resolver.calls.Load())
			}
		}
	})

	t.Run("lan_hostname_resolving_to_private_lan_allowed_only_when_enabled", func(t *testing.T) {
		for _, tc := range []struct {
			baseURL string
			ip      string
			want    string
		}{
			{"http://nas.local:25600", "192.168.1.10", "192.168.1.10:25600"},
			{"http://suwayomi:4567", "10.0.0.1", "10.0.0.1:4567"},
			{"https://tailscale.example.test", "100.64.0.1", "100.64.0.1:443"},
			{"http://ula.example.test:8080", "fc00::1", "[fc00::1]:8080"},
		} {
			dialer := &recordingDialer{err: dialSentinel}
			resolver := &stubIPResolver{addrs: makeIPAddrs(tc.ip)}
			client, err := newPinnedOriginClient(
				tc.baseURL,
				5*time.Second,
				applyClientOptions([]ClientOption{WithAllowPrivateLAN(true)}),
				dialer,
				resolver,
			)
			if err != nil {
				t.Fatalf("%s: unexpected constructor err: %v", tc.baseURL, err)
			}
			resp, doErr := client.Get(tc.baseURL + "/health")
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(doErr, dialSentinel) {
				t.Fatalf("%s: err = %v, want dialSentinel", tc.baseURL, doErr)
			}
			if got := dialer.snapshot(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("%s: dialed %v, want [%s]", tc.baseURL, got, tc.want)
			}
		}

		// Public domain resolving to private IP must be blocked when allowPrivateLAN=false.
		dialer := &recordingDialer{err: dialSentinel}
		resolver := &stubIPResolver{addrs: makeIPAddrs("10.0.0.1")}
		client, err := newPinnedOriginClient(
			"https://manga.example.test",
			5*time.Second,
			applyClientOptions([]ClientOption{WithAllowPrivateLAN(false)}),
			dialer,
			resolver,
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		resp, doErr := client.Get("https://manga.example.test/health")
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(doErr, ErrSSRFBlocked) {
			t.Fatalf("public domain resolving to 10.0.0.1 with allowPrivateLAN=false: got %v, want ErrSSRFBlocked", doErr)
		}
		if len(dialer.snapshot()) != 0 {
			t.Fatalf("unexpected dial attempts: %v", dialer.snapshot())
		}
	})
}

func TestPinnedOriginClientAlwaysBlockedAddressesAndNonCanonicalLiterals(t *testing.T) {
	t.Parallel()

	alwaysBlockedURLs := []string{
		// Cloud metadata & link-local (IPv4, IPv6, IPv4-mapped IPv6, scoped IPv6)
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[::ffff:a9fe:a9fe]/latest/meta-data/",
		"http://[fe80::1]/",
		"http://[fe80::1%25eth0]/",
		"http://[::1%25lo]:8080/",
		"http://[::ffff:127.0.0.1%25eth0]/",
		"http://[2606:2800:220:1:248:1893:25c8:1946%25eth0]/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://metadata.goog/",
		// 6to4, NAT64, Teredo, IPv4-compatible, IPv4-translated, CGNAT IPv4-mapped
		"http://[2002:7f00:0001::1]/",
		"http://[2002:c0a8:0101::1]/",
		"http://[2002:0a00:0001::1]/",
		"http://[64:ff9b::127.0.0.1]/",
		"http://[64:ff9b::10.0.0.1]/",
		"http://[64:ff9b::169.254.169.254]/",
		"http://[64:ff9b:1::10.0.0.1]/",
		"http://[2001::1]/",
		"http://[::127.0.0.1]/",
		"http://[::ffff:0:127.0.0.1]/",
		"http://[::ffff:100.64.0.1]/",
		"http://[::ffff:6440:1]/",
		// Unspecified, broadcast, multicast, reserved, documentation
		"http://0.0.0.0/",
		"http://0.1.2.3/",
		"http://[::]/",
		"http://[::ffff:0.0.0.0]/",
		"http://224.0.0.1/",
		"http://[ff02::1]/",
		"http://240.0.0.1/",
		"http://255.255.255.255/",
		"http://192.0.2.1/",
		"http://198.51.100.1/",
		"http://203.0.113.1/",
		"http://[2001:db8::1]/",
		"http://[fec0::1]/",
		// IPv4-mapped IPv6 loopback literal (blocked even when loopback enabled)
		"http://[::ffff:127.0.0.1]:25600/",
		// Non-canonical IPv4 literals (octal, decimal, hex, shortened, extra dots)
		"http://0177.0.0.1/",
		"http://2130706433/",
		"http://0x7f000001/",
		"http://0X7F000001/",
		"http://127.1/",
		"http://127.0.1/",
		"http://012.0.0.1/",
		"http://0xa9fea9fe/",
		"http://2852039166/",
		"http://127.0.0.1../",
		"http://0/",
	}

	t.Run("literal_URLs_blocked_even_with_allowPrivateLAN_and_allowLoopback", func(t *testing.T) {
		for _, raw := range alwaysBlockedURLs {
			if _, err := NewPinnedOriginClient(raw, 5*time.Second, WithAllowPrivateLAN(true)); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("allowPrivateLAN=true URL %q: got %v, want ErrSSRFBlocked", raw, err)
			}
			if _, err := NewPinnedOriginClient(raw, 5*time.Second, WithAllowPrivateLAN(true), WithAllowLoopback(true)); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("allowPrivateLAN+allowLoopback URL %q: got %v, want ErrSSRFBlocked", raw, err)
			}
			if _, err := NewPinnedOriginClient(raw, 5*time.Second, WithAllowPrivateLAN(true), WithAllowLoopbackForTest(true)); !errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("allowPrivateLAN+allowLoopbackForTest URL %q: got %v, want ErrSSRFBlocked", raw, err)
			}
		}
	})

	t.Run("DNS_resolving_to_metadata_or_disallowed_blocked_even_with_allowPrivateLAN", func(t *testing.T) {
		dialSentinel := errors.New("unexpected dial reached")
		disallowedDNS := [][]string{
			{"169.254.169.254"},
			{"::ffff:169.254.169.254"},
			{"fe80::1"},
			{"0.0.0.0"},
			{"::"},
			{"0.1.2.3"},
			{"127.0.0.1"},
			{"::ffff:127.0.0.1"},
			{"::1"},
			{"224.0.0.1"},
			{"240.0.0.1"},
			{"192.0.2.1"},
			{"100.100.100.200"},
			{"fd00:ec2::254"},
			{"fe80::1%eth0"},
			{"::1%lo"},
			{"2606:2800:220:1:248:1893:25c8:1946%eth0"},
			{"2002:7f00:0001::1"},
			{"2002:c0a8:0101::1"},
			{"2002:0a00:0001::1"},
			{"64:ff9b::127.0.0.1"},
			{"64:ff9b::10.0.0.1"},
			{"64:ff9b::169.254.169.254"},
			{"64:ff9b:1::10.0.0.1"},
			{"2001::1"},
			{"::127.0.0.1"},
			{"::ffff:0:127.0.0.1"},
			// Mixed valid LAN + metadata IP must fail closed without dialing anything.
			{"10.0.0.1", "169.254.169.254"},
			{"192.168.1.10", "127.0.0.1"},
		}
		for _, ips := range disallowedDNS {
			dialer := &recordingDialer{err: dialSentinel}
			resolver := &stubIPResolver{addrs: makeIPAddrs(ips...)}
			client, err := newPinnedOriginClient(
				"http://nas.local:25600",
				5*time.Second,
				applyClientOptions([]ClientOption{WithAllowPrivateLAN(true)}),
				dialer,
				resolver,
			)
			if err != nil {
				t.Fatalf("ips=%v constructor err: %v", ips, err)
			}
			resp, doErr := client.Get("http://nas.local:25600/api")
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(doErr, ErrSSRFBlocked) {
				t.Errorf("DNS ips=%v: got %v, want ErrSSRFBlocked", ips, doErr)
			}
			if got := dialer.snapshot(); len(got) != 0 {
				t.Errorf("DNS ips=%v: unexpectedly dialed %v", ips, got)
			}
		}
	})

	t.Run("DNS_rebinding_from_LAN_to_metadata_blocked_on_second_dial", func(t *testing.T) {
		dialSentinel := errors.New("dial reached")
		dialer := &recordingDialer{err: dialSentinel}
		resolver := &sequencedIPResolver{
			results: [][]net.IPAddr{
				makeIPAddrs("10.0.0.1"),
				makeIPAddrs("169.254.169.254"),
			},
		}
		client, err := newPinnedOriginClient(
			"http://rebind.local:8080",
			5*time.Second,
			applyClientOptions([]ClientOption{WithAllowPrivateLAN(true)}),
			dialer,
			resolver,
		)
		if err != nil {
			t.Fatalf("constructor err: %v", err)
		}

		// First attempt resolves to 10.0.0.1 and reaches dialer.
		resp1, err1 := client.Get("http://rebind.local:8080/step1")
		if resp1 != nil {
			_ = resp1.Body.Close()
		}
		if !errors.Is(err1, dialSentinel) {
			t.Fatalf("first call err = %v, want dialSentinel", err1)
		}

		// Second attempt rebinds DNS to 169.254.169.254 and must be blocked before dialing.
		resp2, err2 := client.Get("http://rebind.local:8080/step2")
		if resp2 != nil {
			_ = resp2.Body.Close()
		}
		if !errors.Is(err2, ErrSSRFBlocked) {
			t.Fatalf("second (rebound) call err = %v, want ErrSSRFBlocked", err2)
		}
		if got := dialer.snapshot(); !slices.Equal(got, []string{"10.0.0.1:8080"}) {
			t.Fatalf("dialed %v, want only [10.0.0.1:8080]", got)
		}
	})
}

func TestPinnedOriginClientLoopbackPolicy(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("loopback-ok"))
	}))
	defer srv.Close()

	// Default blocks loopback, and WithAllowPrivateLAN(true) alone still blocks loopback.
	for _, tc := range []struct {
		name string
		url  string
		opts []ClientOption
	}{
		{"default_ipv4_loopback", srv.URL, nil},
		{"private_lan_still_blocks_ipv4_loopback", srv.URL, []ClientOption{WithAllowPrivateLAN(true)}},
		{"private_lan_still_blocks_ipv6_loopback", "http://[::1]:25600", []ClientOption{WithAllowPrivateLAN(true)}},
		{"private_lan_still_blocks_localhost", "http://localhost:25600", []ClientOption{WithAllowPrivateLAN(true)}},
		{"private_lan_still_blocks_sub_localhost", "http://api.localhost:25600", []ClientOption{WithAllowPrivateLAN(true)}},
	} {
		if _, err := NewPinnedOriginClient(tc.url, 5*time.Second, tc.opts...); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("%s (%s): got %v, want ErrSSRFBlocked", tc.name, tc.url, err)
		}
	}

	// Both WithAllowLoopbackForTest(true) and WithAllowLoopback(true) allow canonical loopback httptest.
	for _, tc := range []struct {
		name string
		opt  ClientOption
	}{
		{"WithAllowLoopbackForTest", WithAllowLoopbackForTest(true)},
		{"WithAllowLoopback", WithAllowLoopback(true)},
	} {
		client, err := NewPinnedOriginClient(srv.URL, 5*time.Second, tc.opt)
		if err != nil {
			t.Fatalf("%s: constructor err: %v", tc.name, err)
		}
		defer client.CloseIdleConnections()

		resp, err := client.Get(srv.URL + "/ping")
		if err != nil {
			t.Fatalf("%s: Get err: %v", tc.name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "loopback-ok" {
			t.Fatalf("%s: body = %q, want loopback-ok", tc.name, string(body))
		}
	}
}

func TestPinnedOriginClientControlPlaneRedirects(t *testing.T) {
	t.Parallel()

	var otherHits atomic.Int32
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer otherSrv.Close()

	var originSrv *httptest.Server
	originSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same-origin":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			w.Header().Set("X-Seen-Auth", r.Header.Get("Authorization"))
			w.Header().Set("X-Seen-Key", r.Header.Get("X-API-Key"))
			w.Header().Set("X-Seen-Chain", r.Header.Get("X-MA-Mount-Chain"))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("same-origin-ok"))
		case "/cross-port":
			http.Redirect(w, r, otherSrv.URL+"/steal", http.StatusFound)
		case "/cross-host":
			http.Redirect(w, r, "http://other.example.test/steal", http.StatusFound)
		case "/hop":
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			if n <= 0 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("done"))
				return
			}
			http.Redirect(w, r, originSrv.URL+"/hop?n="+strconv.Itoa(n-1), http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer originSrv.Close()

	client, err := NewPinnedOriginClient(originSrv.URL, 5*time.Second, WithAllowLoopbackForTest(true))
	if err != nil {
		t.Fatalf("constructor err: %v", err)
	}
	defer client.CloseIdleConnections()

	// 1. Same-origin redirect succeeds and retains auth headers.
	req, err := http.NewRequest(http.MethodGet, originSrv.URL+"/same-origin", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer same-origin-token")
	req.Header.Set("X-API-Key", "same-origin-key")
	req.Header.Set("X-MA-Mount-Chain", "inst-a,inst-b")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "same-origin-ok" {
		t.Fatalf("body = %q, want same-origin-ok", string(body))
	}
	if resp.Header.Get("X-Seen-Auth") != "Bearer same-origin-token" ||
		resp.Header.Get("X-Seen-Key") != "same-origin-key" ||
		resp.Header.Get("X-Seen-Chain") != "inst-a,inst-b" {
		t.Fatalf("same-origin redirect unexpectedly altered headers: auth=%q key=%q chain=%q",
			resp.Header.Get("X-Seen-Auth"), resp.Header.Get("X-Seen-Key"), resp.Header.Get("X-Seen-Chain"))
	}

	// 2. Same-origin up to 3 redirects succeeds; 4 redirects returns ErrTooManyRedirects.
	resp3, err := client.Get(originSrv.URL + "/hop?n=3")
	if err != nil {
		t.Fatalf("3 same-origin redirects failed: %v", err)
	}
	_ = resp3.Body.Close()

	resp4, err := client.Get(originSrv.URL + "/hop?n=4")
	if resp4 != nil {
		_ = resp4.Body.Close()
	}
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("4 same-origin redirects: got %v, want ErrTooManyRedirects", err)
	}

	// 3. Cross-port and cross-host 302 redirects return ErrCrossOriginRedirectBlocked.
	for _, path := range []string{"/cross-port", "/cross-host"} {
		resp, err := client.Get(originSrv.URL + path)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrCrossOriginRedirectBlocked) {
			t.Errorf("%s: got %v, want ErrCrossOriginRedirectBlocked", path, err)
		}
	}
	if otherHits.Load() != 0 {
		t.Fatalf("otherSrv received %d requests after blocked cross-port redirect", otherHits.Load())
	}

	// 4. Direct off-origin request through control-plane client is also blocked.
	respDirect, err := client.Get(otherSrv.URL + "/direct")
	if respDirect != nil {
		_ = respDirect.Body.Close()
	}
	if !errors.Is(err, ErrCrossOriginRedirectBlocked) {
		t.Fatalf("direct off-origin request: got %v, want ErrCrossOriginRedirectBlocked", err)
	}

	// 5. HTTPS -> HTTP downgrade redirect (same host:port AND different port) returns ErrCrossOriginRedirectBlocked.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade-same-hostport":
			u, _ := url.Parse("http://" + r.Host + "/plain")
			http.Redirect(w, r, u.String(), http.StatusFound)
		case "/downgrade-other-port":
			http.Redirect(w, r, otherSrv.URL+"/plain", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer tlsSrv.Close()

	tlsClient, err := NewPinnedOriginClient(
		tlsSrv.URL,
		5*time.Second,
		WithAllowLoopbackForTest(true),
		WithInsecureSkipVerify(true),
	)
	if err != nil {
		t.Fatalf("tlsClient constructor err: %v", err)
	}
	defer tlsClient.CloseIdleConnections()

	for _, path := range []string{"/downgrade-same-hostport", "/downgrade-other-port"} {
		resp, err := tlsClient.Get(tlsSrv.URL + path)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrCrossOriginRedirectBlocked) {
			t.Errorf("HTTPS->HTTP %s: got %v, want ErrCrossOriginRedirectBlocked", path, err)
		}
	}
}

func TestPinnedOriginClientCrossOriginMediaRedirects(t *testing.T) {
	t.Parallel()

	type seenHeaders struct {
		auth       string
		apiKey     string
		cookie     string
		proxyAuth  string
		mountChain string
	}
	var (
		mu       sync.Mutex
		hop1Seen seenHeaders
		hop2Seen seenHeaders
	)

	var cdn2 *httptest.Server
	cdn2 = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hop2Seen = seenHeaders{
			auth:       r.Header.Get("Authorization"),
			apiKey:     r.Header.Get("X-API-Key"),
			cookie:     r.Header.Get("Cookie"),
			proxyAuth:  r.Header.Get("Proxy-Authorization"),
			mountChain: r.Header.Get("X-MA-Mount-Chain"),
		}
		mu.Unlock()

		switch r.URL.Path {
		case "/image.png":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("media-bytes"))
		case "/bounce":
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		case "/hop":
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			if n <= 0 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("hop-done"))
				return
			}
			http.Redirect(w, r, cdn2.URL+"/hop?n="+strconv.Itoa(n-1), http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cdn2.Close()

	cdn1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hop1Seen = seenHeaders{
			auth:       r.Header.Get("Authorization"),
			apiKey:     r.Header.Get("X-API-Key"),
			cookie:     r.Header.Get("Cookie"),
			proxyAuth:  r.Header.Get("Proxy-Authorization"),
			mountChain: r.Header.Get("X-MA-Mount-Chain"),
		}
		mu.Unlock()
		http.Redirect(w, r, cdn2.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer cdn1.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-cdn-chain":
			http.Redirect(w, r, cdn1.URL+"/image.png", http.StatusFound)
		case "/to-target":
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		case "/to-hops":
			// 1st hop goes originSrv -> cdn2, then cdn2 redirects n more times.
			http.Redirect(w, r, cdn2.URL+"/hop?n="+r.URL.Query().Get("n"), http.StatusFound)
		case "/internal-admin":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("secret-admin"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer originSrv.Close()

	// 1. Cross-origin media redirect strips all 4 sensitive headers across every hop.
	mediaClient, err := NewPinnedOriginClient(
		originSrv.URL,
		0, // also exercises streaming timeout == 0 mode
		WithAllowPrivateLAN(true),
		WithAllowLoopbackForTest(true),
		WithAllowCrossOriginMediaRedirect(true),
	)
	if err != nil {
		t.Fatalf("mediaClient constructor err: %v", err)
	}
	defer mediaClient.CloseIdleConnections()

	if mediaClient.Timeout != 0 {
		t.Fatalf("streaming mode Timeout = %v, want 0", mediaClient.Timeout)
	}
	rt, ok := mediaClient.Transport.(*pinnedOriginRoundTripper)
	if !ok || rt.originTransport == nil || rt.offOriginTransport == nil {
		t.Fatalf("expected *pinnedOriginRoundTripper with both transports, got %T", mediaClient.Transport)
	}
	if rt.originTransport.TLSHandshakeTimeout != downloadTLSHandshakeTime ||
		rt.originTransport.ResponseHeaderTimeout != downloadResponseHeaderTime ||
		rt.originTransport.MaxIdleConnsPerHost < 16 {
		t.Fatalf("unexpected streaming transport defaults: TLS=%v Header=%v MaxIdlePerHost=%d",
			rt.originTransport.TLSHandshakeTimeout,
			rt.originTransport.ResponseHeaderTimeout,
			rt.originTransport.MaxIdleConnsPerHost)
	}

	req, err := http.NewRequest(http.MethodGet, originSrv.URL+"/to-cdn-chain", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret-jwt")
	req.Header.Set("X-API-Key", "secret-api-key")
	req.Header.Set("Cookie", "session=secret-cookie")
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	req.Header.Set("X-MA-Mount-Chain", "uuid-node-1,uuid-node-2")

	resp, err := mediaClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin media chain failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "media-bytes" {
		t.Fatalf("body = %q, want media-bytes", string(body))
	}
	mu.Lock()
	h1, h2 := hop1Seen, hop2Seen
	mu.Unlock()
	for label, seen := range map[string]seenHeaders{"hop1": h1, "hop2": h2} {
		if seen.auth != "" || seen.apiKey != "" || seen.cookie != "" || seen.proxyAuth != "" || seen.mountChain != "" {
			t.Fatalf("%s leaked sensitive headers: %+v", label, seen)
		}
	}

	// 2. Redirect cap: 3 total hops succeeds (origin -> cdn2 -> hop1 -> hop2), 4 total hops returns ErrTooManyRedirects.
	resp3, err := mediaClient.Get(originSrv.URL + "/to-hops?n=2")
	if err != nil {
		t.Fatalf("3 total cross-origin redirects failed: %v", err)
	}
	_ = resp3.Body.Close()

	resp4, err := mediaClient.Get(originSrv.URL + "/to-hops?n=3")
	if resp4 != nil {
		_ = resp4.Body.Close()
	}
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("4 total cross-origin redirects: got %v, want ErrTooManyRedirects", err)
	}

	// 3. Leaving baseOrigin revokes private LAN permission and blocks metadata/non-canonical SSRF.
	blockedOffOriginTargets := []string{
		"http://10.0.0.1:25600/secret",
		"http://172.16.0.1:25600/secret",
		"http://192.168.1.10:25600/secret",
		"http://100.64.0.1:25600/secret",
		"http://100.127.255.254:25600/secret",
		"http://[::ffff:100.64.0.1]/secret",
		"http://[::ffff:6440:1]/secret",
		"http://[::1%25lo]:8080/secret",
		"http://[fe80::1%25eth0]/secret",
		"http://[::ffff:127.0.0.1%25eth0]/secret",
		"http://[2002:7f00:0001::1]/secret",
		"http://[2002:c0a8:0101::1]/secret",
		"http://[64:ff9b::127.0.0.1]/secret",
		"http://[64:ff9b:1::10.0.0.1]/secret",
		"http://[2001::1]/secret",
		"http://[::127.0.0.1]/secret",
		"http://[::ffff:0:127.0.0.1]/secret",
		"http://[fc00::1]:25600/secret",
		"http://nas.local:25600/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[fe80::1]/secret",
		"http://0.0.0.0/secret",
		"http://0177.0.0.1/secret",
		"http://2130706433/secret",
		"http://0x7f000001/secret",
		"file:///etc/passwd",
	}
	for _, target := range blockedOffOriginTargets {
		resp, err := mediaClient.Get(originSrv.URL + "/to-target?to=" + url.QueryEscape(target))
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("media redirect to %q: got %v, want ErrSSRFBlocked", target, err)
		}
	}

	// 4. Bounce-back redirect from off-origin CDN back to baseOrigin is blocked.
	bounceURL := cdn2.URL + "/bounce?to=" + url.QueryEscape(originSrv.URL+"/internal-admin")
	respBounce, err := mediaClient.Get(originSrv.URL + "/to-target?to=" + url.QueryEscape(bounceURL))
	if respBounce != nil {
		_ = respBounce.Body.Close()
	}
	if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("bounce-back redirect to baseOrigin: got %v, want ErrSSRFBlocked", err)
	}

	// 5. Production WithAllowLoopback(true) (without WithAllowLoopbackForTest) revokes loopback on cross-origin redirect!
	prodLoopbackClient, err := NewPinnedOriginClient(
		originSrv.URL,
		5*time.Second,
		WithAllowPrivateLAN(true),
		WithAllowLoopback(true),
		WithAllowCrossOriginMediaRedirect(true),
	)
	if err != nil {
		t.Fatalf("prodLoopbackClient constructor err: %v", err)
	}
	defer prodLoopbackClient.CloseIdleConnections()

	respProdCross, err := prodLoopbackClient.Get(originSrv.URL + "/to-target?to=" + url.QueryEscape(cdn2.URL+"/image.png"))
	if respProdCross != nil {
		_ = respProdCross.Body.Close()
	}
	if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("production WithAllowLoopback cross-origin redirect to another loopback port: got %v, want ErrSSRFBlocked", err)
	}
}

func TestPinnedOriginClientOffOriginDNSRevokesPrivateLAN(t *testing.T) {
	t.Parallel()

	// Spin up an httptest origin server on loopback, redirecting to a public-looking hostname
	// whose DNS resolves to a private LAN IP. Off-origin DialContext must reject the private IP.
	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://cdn.example.test/cover.jpg", http.StatusFound)
	}))
	defer originSrv.Close()

	originURL, err := url.Parse(originSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	originAddr := originURL.Host

	realDialer := &net.Dialer{Timeout: 5 * time.Second}
	var privateDialAttempts atomic.Int32
	guardedDialer := dialFunc(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != originAddr {
			privateDialAttempts.Add(1)
			return nil, errors.New("unexpected off-origin dial to " + addr)
		}
		return realDialer.DialContext(ctx, network, addr)
	})
	resolver := &hostMapResolver{
		hosts: map[string][]net.IPAddr{
			"cdn.example.test": makeIPAddrs("10.0.0.5"),
		},
	}

	client, err := newPinnedOriginClient(
		originSrv.URL,
		5*time.Second,
		applyClientOptions([]ClientOption{
			WithAllowPrivateLAN(true),
			WithAllowLoopbackForTest(true),
			WithAllowCrossOriginMediaRedirect(true),
		}),
		guardedDialer,
		resolver,
	)
	if err != nil {
		t.Fatalf("constructor err: %v", err)
	}
	defer client.CloseIdleConnections()

	resp, doErr := client.Get(originSrv.URL + "/cover")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(doErr, ErrSSRFBlocked) {
		t.Fatalf("off-origin DNS resolving to 10.0.0.5: got %v, want ErrSSRFBlocked", doErr)
	}
	if privateDialAttempts.Load() != 0 {
		t.Fatalf("off-origin private IP was dialed %d times", privateDialAttempts.Load())
	}
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f dialFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

func TestPinnedOriginClientSelfSignedTLSAndOffOriginTLSStrictness(t *testing.T) {
	t.Parallel()

	cdnTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("cdn-tls"))
	}))
	defer cdnTLS.Close()

	originTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/to-cdn-tls" {
			http.Redirect(w, r, cdnTLS.URL+"/img", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("self-signed-ok"))
	}))
	defer originTLS.Close()

	// 1. Default WithInsecureSkipVerify(false) rejects self-signed certificate.
	strictClient, err := NewPinnedOriginClient(originTLS.URL, 5*time.Second, WithAllowLoopbackForTest(true))
	if err != nil {
		t.Fatalf("strictClient constructor err: %v", err)
	}
	defer strictClient.CloseIdleConnections()

	respStrict, strictErr := strictClient.Get(originTLS.URL + "/ping")
	if respStrict != nil {
		_ = respStrict.Body.Close()
	}
	if strictErr == nil {
		t.Fatal("expected TLS verification error for self-signed server when WithInsecureSkipVerify is false")
	}
	var unknownAuthErr x509.UnknownAuthorityError
	if !errors.As(strictErr, &unknownAuthErr) {
		t.Fatalf("expected x509.UnknownAuthorityError, got %T: %v", strictErr, strictErr)
	}

	// 2. WithInsecureSkipVerify(true) connects cleanly to baseOrigin.
	insecureClient, err := NewPinnedOriginClient(
		originTLS.URL,
		5*time.Second,
		WithAllowLoopbackForTest(true),
		WithInsecureSkipVerify(true),
		WithAllowCrossOriginMediaRedirect(true),
	)
	if err != nil {
		t.Fatalf("insecureClient constructor err: %v", err)
	}
	defer insecureClient.CloseIdleConnections()

	respOK, err := insecureClient.Get(originTLS.URL + "/ping")
	if err != nil {
		t.Fatalf("WithInsecureSkipVerify(true) failed: %v", err)
	}
	body, _ := io.ReadAll(respOK.Body)
	_ = respOK.Body.Close()
	if string(body) != "self-signed-ok" {
		t.Fatalf("body = %q, want self-signed-ok", string(body))
	}

	// 3. Off-origin media redirect to another self-signed HTTPS server MUST STILL fail TLS verification!
	respOffTLS, offTLSErr := insecureClient.Get(originTLS.URL + "/to-cdn-tls")
	if respOffTLS != nil {
		_ = respOffTLS.Body.Close()
	}
	if offTLSErr == nil {
		t.Fatal("expected off-origin self-signed TLS redirect to be rejected even when baseOrigin uses WithInsecureSkipVerify(true)")
	}
	var offUnknownAuth x509.UnknownAuthorityError
	if !errors.As(offTLSErr, &offUnknownAuth) {
		t.Fatalf("expected off-origin x509.UnknownAuthorityError, got %T: %v", offTLSErr, offTLSErr)
	}
}

func TestPinnedOriginClientMediaModeBlocksDirectOffOriginHop0(t *testing.T) {
	t.Parallel()

	var externalHits atomic.Int32
	var seenHeadersMu sync.Mutex
	var seenAuth, seenKey, seenCookie, seenProxyAuth, seenMountChain string

	externalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		seenHeadersMu.Lock()
		seenAuth = r.Header.Get("Authorization")
		seenKey = r.Header.Get("X-API-Key")
		seenCookie = r.Header.Get("Cookie")
		seenProxyAuth = r.Header.Get("Proxy-Authorization")
		seenMountChain = r.Header.Get("X-MA-Mount-Chain")
		seenHeadersMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("external-media"))
	}))
	defer externalSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-media" {
			http.Redirect(w, r, externalSrv.URL+"/img.png", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer originSrv.Close()

	mediaClient, err := NewPinnedOriginClient(
		originSrv.URL,
		5*time.Second,
		WithAllowPrivateLAN(true),
		WithAllowLoopbackForTest(true),
		WithAllowCrossOriginMediaRedirect(true),
	)
	if err != nil {
		t.Fatalf("NewPinnedOriginClient: %v", err)
	}
	defer mediaClient.CloseIdleConnections()

	// 1. Direct Hop-0 request to an off-origin URL MUST be rejected with ErrCrossOriginRedirectBlocked
	//    and zero requests must reach the external server (even with media redirects enabled).
	directReq, err := http.NewRequest(http.MethodGet, externalSrv.URL+"/steal", nil)
	if err != nil {
		t.Fatal(err)
	}
	directReq.Header.Set("Authorization", "Bearer top-secret")
	directReq.Header.Set("X-API-Key", "api-key-secret")
	directReq.Header.Set("Cookie", "sid=cookie-secret")
	directReq.Header.Set("Proxy-Authorization", "Basic cHJveHk=")

	respDirect, err := mediaClient.Do(directReq)
	if respDirect != nil {
		_ = respDirect.Body.Close()
	}
	if !errors.Is(err, ErrCrossOriginRedirectBlocked) {
		t.Fatalf("direct off-origin Hop-0 request: got %v, want ErrCrossOriginRedirectBlocked", err)
	}
	if got := externalHits.Load(); got != 0 {
		t.Fatalf("external server received %d requests on blocked direct Hop-0 call, want 0", got)
	}

	// 2. Legitimate 302 redirect originating from baseOrigin MUST succeed and strip all 5 sensitive headers.
	redirReq, err := http.NewRequest(http.MethodGet, originSrv.URL+"/redirect-media", nil)
	if err != nil {
		t.Fatal(err)
	}
	redirReq.Header.Set("Authorization", "Bearer top-secret")
	redirReq.Header.Set("X-API-Key", "api-key-secret")
	redirReq.Header.Set("Cookie", "sid=cookie-secret")
	redirReq.Header.Set("Proxy-Authorization", "Basic cHJveHk=")
	redirReq.Header.Set("X-MA-Mount-Chain", "inst-root,inst-leaf")

	respRedir, err := mediaClient.Do(redirReq)
	if err != nil {
		t.Fatalf("origin -> external 302 redirect failed: %v", err)
	}
	body, _ := io.ReadAll(respRedir.Body)
	_ = respRedir.Body.Close()
	if string(body) != "external-media" {
		t.Fatalf("redirect body = %q, want external-media", string(body))
	}
	if got := externalHits.Load(); got != 1 {
		t.Fatalf("external server hits = %d, want 1", got)
	}
	seenHeadersMu.Lock()
	if seenAuth != "" || seenKey != "" || seenCookie != "" || seenProxyAuth != "" || seenMountChain != "" {
		t.Fatalf("redirect leaked sensitive headers: auth=%q key=%q cookie=%q proxyAuth=%q mountChain=%q",
			seenAuth, seenKey, seenCookie, seenProxyAuth, seenMountChain)
	}
	seenHeadersMu.Unlock()

	// 3. Defense-in-depth: even if RoundTrip receives an approved context with sensitive headers
	//    still present, it strips them on a cloned request without mutating the caller's request.
	rt := mediaClient.Transport.(*pinnedOriginRoundTripper)
	approvedCtx := context.WithValue(context.Background(), approvedOffOriginRedirectKey{}, true)
	rtReq, err := http.NewRequestWithContext(approvedCtx, http.MethodGet, externalSrv.URL+"/img2.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	rtReq.Header.Set("Authorization", "Bearer rt-secret")
	rtReq.Header.Set("X-API-Key", "rt-key")
	rtReq.Header.Set("Cookie", "sid=rt-cookie")
	rtReq.Header.Set("Proxy-Authorization", "Basic cnQ=")
	rtReq.Header.Set("X-MA-Mount-Chain", "inst-rt-1,inst-rt-2")
	respRT, err := rt.RoundTrip(rtReq)
	if err != nil {
		t.Fatalf("RoundTrip with approved context: %v", err)
	}
	_ = respRT.Body.Close()
	seenHeadersMu.Lock()
	if seenAuth != "" || seenKey != "" || seenCookie != "" || seenProxyAuth != "" || seenMountChain != "" {
		t.Fatalf("RoundTrip defense-in-depth leaked sensitive headers: auth=%q key=%q cookie=%q proxyAuth=%q mountChain=%q",
			seenAuth, seenKey, seenCookie, seenProxyAuth, seenMountChain)
	}
	seenHeadersMu.Unlock()
	if rtReq.Header.Get("Authorization") != "Bearer rt-secret" || rtReq.Header.Get("X-MA-Mount-Chain") != "inst-rt-1,inst-rt-2" {
		t.Fatalf("RoundTrip unexpectedly mutated caller request headers")
	}
}

func TestPinnedOriginClientAllowsPublicIPv4AndIPv6(t *testing.T) {
	t.Parallel()

	dialSentinel := errors.New("fixture dial reached")
	for _, tc := range []struct {
		name     string
		baseURL  string
		wantDial string
	}{
		{"public_ipv4", "https://93.184.216.34", "93.184.216.34:443"},
		{"public_ipv6", "https://[2606:2800:220:1:248:1893:25c8:1946]", "[2606:2800:220:1:248:1893:25c8:1946]:443"},
	} {
		dialer := &recordingDialer{err: dialSentinel}
		resolver := &stubIPResolver{err: errors.New("unexpected DNS lookup for literal IP")}
		client, err := newPinnedOriginClient(tc.baseURL, 5*time.Second, safeClientOptions{}, dialer, resolver)
		if err != nil {
			t.Fatalf("%s constructor err: %v", tc.name, err)
		}
		resp, doErr := client.Get(tc.baseURL + "/api/v1/instance-identity")
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(doErr, dialSentinel) {
			t.Fatalf("%s Get err = %v, want dialSentinel", tc.name, doErr)
		}
		if got := dialer.snapshot(); !slices.Equal(got, []string{tc.wantDial}) {
			t.Fatalf("%s dialed %v, want [%s]", tc.name, got, tc.wantDial)
		}
	}
}
