// Package netguard provides pure-stdlib SSRF validation, safe HTTP clients,
// and streaming download stall protection without introducing package init hooks.
package netguard

// INVARIANT(§3.4, §5.8, §5.15)

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/txguard"
)

const (
	defaultHTTPTimeout         = 30 * time.Second
	maxRedirects               = 5
	downloadDialTimeout        = 15 * time.Second
	downloadTLSHandshakeTime   = 15 * time.Second
	downloadResponseHeaderTime = 30 * time.Second

	// DefaultDownloadIdleTimeout is the default inactivity ceiling for streaming downloads.
	DefaultDownloadIdleTimeout = 60 * time.Second

	// EnvStrictFakeIP enables strict SSRF blocking for transparent-proxy Fake-IP ranges
	// (198.18.0.0/15 and fc00::/18) when set to 1, true, yes, or on (case-insensitive).
	EnvStrictFakeIP = "FK115_SSRF_STRICT_FAKE_IP"
)

const (
	defaultHappyEyeballsFallbackDelay = 250 * time.Millisecond
	defaultHappyEyeballsPerIPTimeout  = 4 * time.Second
)

var (
	// ErrSSRFBlocked is returned when a URL or resolved IP points to a non-public or disallowed target.
	ErrSSRFBlocked = errors.New("request blocked by SSRF policy")
	// ErrInvalidURL is returned when a URL uses an unsupported scheme or lacks a valid host.
	ErrInvalidURL = errors.New("invalid URL: only http and https with a host are allowed")
	// ErrInvalidProxyURL is returned when a proxy URL is malformed or uses an unsupported scheme.
	ErrInvalidProxyURL = errors.New("invalid proxy URL: must use http://, https://, socks5://, or socks5h:// with host")
	// ErrTooManyRedirects is returned when HTTP redirects exceed the maximum allowed hops.
	ErrTooManyRedirects = errors.New("stopped after too many redirects")
)

var nonPublicIPv4Prefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "This" network (RFC 1122)
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT / Shared Address Space (RFC 6598)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("192.88.99.0/24"),  // Deprecated 6to4 Relay Anycast (RFC 7526)
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved & limited broadcast
}

var nonPublicIPv6Prefixes = []netip.Prefix{
	netip.MustParsePrefix("::/96"),           // Deprecated IPv4-compatible IPv6 (RFC 4291 §2.5.5.1; ::1 handled earlier by IsLoopback)
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated prefix (RFC 2765 / SIIT)
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known prefix (RFC 6052)
	netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 local-use prefix (RFC 8215)
	netip.MustParsePrefix("100::/64"),        // Discard-only prefix (RFC 6666)
	netip.MustParsePrefix("2001::/32"),       // Teredo tunneling (RFC 4380)
	netip.MustParsePrefix("2001:2::/48"),     // Benchmarking (RFC 5180)
	netip.MustParsePrefix("2001:10::/28"),    // Deprecated ORCHID (RFC 4843)
	netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2 (RFC 7343)
	netip.MustParsePrefix("2001:db8::/32"),   // Documentation (RFC 3849)
	netip.MustParsePrefix("2002::/16"),       // 6to4 tunneling (RFC 3056)
	netip.MustParsePrefix("3fff::/20"),       // Documentation (RFC 9637)
	netip.MustParsePrefix("5f00::/16"),       // SRv6 SIDs (RFC 9602)
	netip.MustParsePrefix("fec0::/10"),       // Deprecated site-local
}

var transparentProxyFakeIPPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("fc00::/18"),
}

type safeClientOptions struct {
	allowLoopbackForTest          bool
	allowLoopback                 bool
	allowPrivateLAN               bool
	insecureSkipVerify            bool
	allowCrossOriginMediaRedirect bool
	strictFakeIP                  *bool
}

// ClientOption customizes safe HTTP client or dialer behavior (primarily for testing).
type ClientOption func(*safeClientOptions)

// WithAllowLoopbackForTest enables canonical loopback targets (127.0.0.1 / ::1)
// for local httptest servers. Non-canonical IPv4 literals remain blocked.
func WithAllowLoopbackForTest(allow bool) ClientOption {
	return func(o *safeClientOptions) {
		o.allowLoopbackForTest = allow
	}
}

// WithStrictFakeIP overrides FK115_SSRF_STRICT_FAKE_IP for this client or dialer.
// When unset, FK115_SSRF_STRICT_FAKE_IP is read on demand.
func WithStrictFakeIP(strict bool) ClientOption {
	return func(o *safeClientOptions) {
		v := strict
		o.strictFakeIP = &v
	}
}

func applyClientOptions(opts []ClientOption) safeClientOptions {
	var cfg safeClientOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

func isStrictFakeIPEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvStrictFakeIP))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func resolveStrictFakeIP(override *bool) bool {
	if override != nil {
		return *override
	}
	return isStrictFakeIPEnv()
}

// NewSafeHTTPClient builds an *http.Client hardened against SSRF attacks.
//
// In direct mode (proxyURL == ""), DialContext resolves every IP for the target
// host before dialing. It skips unspecified DNS placeholders and allows public
// IPs and (unless FK115_SSRF_STRICT_FAKE_IP is enabled) transparent proxy Fake-IP
// ranges in DNS answers. Literal targets must be public in either mode, and
// non-canonical IPv4 literals are always rejected.
//
// When an explicit proxyURL is supplied, only basic scheme/host validation is
// performed on the proxy URL, and every request/redirect URL is checked for
// allowed http/https scheme and safe host/literal IP.
//
// Redirects are limited to at most 5 hops, validated at each hop, and strip
// Authorization, X-API-Key, Cookie, Proxy-Authorization, and X-MA-Mount-Chain
// headers when crossing hosts or downgrading from HTTPS to HTTP.
func NewSafeHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	return newSafeHTTPClient(proxyURL, timeout, safeClientOptions{})
}

// NewSafeHTTPClientWithOptions builds a safe *http.Client with additional options.
func NewSafeHTTPClientWithOptions(proxyURL string, timeout time.Duration, opts ...ClientOption) *http.Client {
	return newSafeHTTPClient(proxyURL, timeout, applyClientOptions(opts))
}

func newSafeHTTPClient(proxyURL string, timeout time.Duration, opts safeClientOptions) *http.Client {
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}

	parsedProxy, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return &http.Client{
			Timeout:   timeout,
			Transport: errRoundTripper{err: err},
		}
	}

	base := buildSafeTransport(parsedProxy, min(timeout, 15*time.Second), 15*time.Second, min(timeout, 30*time.Second), opts)
	rt := &SafeRoundTripper{
		next:                 base,
		allowLoopbackForTest: opts.allowLoopbackForTest,
	}

	return &http.Client{
		Timeout:       timeout,
		Transport:     rt,
		CheckRedirect: safeCheckRedirect(opts.allowLoopbackForTest),
	}
}

// NewSafeDownloadClient builds an SSRF-hardened *http.Client for large streaming
// downloads without an overall http.Client.Timeout ceiling (Timeout == 0).
// Connect (15s), TLS handshake (15s), and response header (30s) phases remain bounded;
// pair response body reads with NewIdleTimeoutReader to guard against stalled streams.
func NewSafeDownloadClient(proxyURL string) (*http.Client, error) {
	return newSafeDownloadClient(proxyURL, safeClientOptions{})
}

// NewSafeDownloadClientWithOptions builds a streaming download client with additional options.
func NewSafeDownloadClientWithOptions(proxyURL string, opts ...ClientOption) (*http.Client, error) {
	return newSafeDownloadClient(proxyURL, applyClientOptions(opts))
}

func newSafeDownloadClient(proxyURL string, opts safeClientOptions) (*http.Client, error) {
	parsedProxy, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return nil, err
	}

	base := buildSafeTransport(parsedProxy, downloadDialTimeout, downloadTLSHandshakeTime, downloadResponseHeaderTime, opts)
	rt := &SafeRoundTripper{
		next:                 base,
		allowLoopbackForTest: opts.allowLoopbackForTest,
	}

	return &http.Client{
		Timeout:       0,
		Transport:     rt,
		CheckRedirect: safeCheckRedirect(opts.allowLoopbackForTest),
	}, nil
}

func cloneDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		return dt.Clone()
	}
	return &http.Transport{}
}

func buildSafeTransport(
	parsedProxy *url.URL,
	dialTimeout, tlsHandshakeTimeout, responseHeaderTimeout time.Duration,
	opts safeClientOptions,
) *http.Transport {
	base := cloneDefaultTransport()
	base.TLSHandshakeTimeout = tlsHandshakeTimeout
	base.ResponseHeaderTimeout = responseHeaderTimeout
	base.MaxIdleConns = 64
	base.MaxIdleConnsPerHost = 16
	base.IdleConnTimeout = 90 * time.Second

	if parsedProxy != nil {
		base.Proxy = http.ProxyURL(parsedProxy)
	} else {
		base.Proxy = nil
		dialer := &net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}
		base.DialContext = makeSafeDialContext(dialer, net.DefaultResolver, opts)
	}
	return base
}

func safeCheckRedirect(allowLoopback bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("%w (max %d)", ErrTooManyRedirects, maxRedirects)
		}
		if err := validateTargetURL(req.URL, allowLoopback); err != nil {
			return err
		}
		if ShouldStripRedirectHeaders(req, via) {
			stripSensitiveRedirectHeaders(req.Header)
		}
		return nil
	}
}

type errRoundTripper struct {
	err error
}

func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, e.err
}

// SafeRoundTripper validates each outbound request URL against SSRF rules before
// delegating to the underlying pooled *http.Transport.
type SafeRoundTripper struct {
	next                 *http.Transport
	allowLoopbackForTest bool
}

// RoundTrip validates req.URL and delegates to the underlying transport.
func (s *SafeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, ErrInvalidURL
	}
	txguard.AssertNoMainDBTx(req.Context(), "netguard.SafeRoundTripper.RoundTrip")
	if err := validateTargetURL(req.URL, s.allowLoopbackForTest); err != nil {
		return nil, err
	}
	return s.next.RoundTrip(req)
}

// CloseIdleConnections closes idle connections on the underlying transport.
func (s *SafeRoundTripper) CloseIdleConnections() {
	if s.next != nil {
		s.next.CloseIdleConnections()
	}
}

// BaseTransport returns the underlying pooled *http.Transport for inspection or diagnostics.
func (s *SafeRoundTripper) BaseTransport() *http.Transport {
	if s == nil {
		return nil
	}
	return s.next
}

// ValidateProxyURL checks that raw (when non-empty) uses an allowed proxy scheme with a host.
func ValidateProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, ErrInvalidProxyURL
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, ErrInvalidProxyURL
	}
}

// ValidateExternalURL checks that raw is a public HTTP/HTTPS URL safe against
// literal private/loopback/internal host and non-canonical IPv4 SSRF.
func ValidateExternalURL(raw string) error {
	u, err := ValidateHTTPURL(raw)
	if err != nil {
		return err
	}
	if u.User != nil {
		return ErrInvalidURL
	}
	return validateTargetURL(u, false)
}

// ValidateExternalURLAllowLoopback validates raw like ValidateExternalURL while
// permitting canonical loopback literals (127.0.0.1 / ::1) for local tests.
// Non-canonical IPv4 literals remain rejected.
func ValidateExternalURLAllowLoopback(raw string) error {
	u, err := ValidateHTTPURL(raw)
	if err != nil {
		return err
	}
	if u.User != nil {
		return ErrInvalidURL
	}
	return validateTargetURL(u, true)
}

// ValidateHTTPURL parses raw and enforces an http or https URL with a non-empty host.
func ValidateHTTPURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return nil, ErrInvalidURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrInvalidURL, u.Scheme)
	}
	return u, nil
}

func validateURLPort(u *url.URL) error {
	host := u.Host
	var rawPort string
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return fmt.Errorf("%w: malformed IPv6 host %q", ErrInvalidURL, host)
		}
		rest := host[end+1:]
		if rest == "" {
			return nil
		}
		if rest[0] != ':' {
			return fmt.Errorf("%w: malformed host %q", ErrInvalidURL, host)
		}
		rawPort = rest[1:]
	} else if colon := strings.IndexByte(host, ':'); colon >= 0 {
		rawPort = host[colon+1:]
	} else {
		return nil
	}
	if !isAllASCIIDigits(rawPort) {
		return fmt.Errorf("%w: invalid port %q", ErrInvalidURL, rawPort)
	}
	portNum, err := strconv.Atoi(rawPort)
	if err != nil || portNum < 1 || portNum > 65535 {
		return fmt.Errorf("%w: port out of range %q", ErrInvalidURL, rawPort)
	}
	return nil
}

func validateTargetURL(u *url.URL, allowLoopback bool) error {
	if u == nil {
		return ErrInvalidURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: unsupported scheme %q", ErrSSRFBlocked, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("%w: embedded credentials are not allowed", ErrSSRFBlocked)
	}
	if err := validateURLPort(u); err != nil {
		return err
	}
	if u.Hostname() == "" {
		return ErrInvalidURL
	}
	if strings.Contains(u.Host, "%") {
		return fmt.Errorf("%w: IPv6 zone identifier or percent-encoded host is not allowed", ErrSSRFBlocked)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ErrInvalidURL
	}
	if strings.Contains(host, "%") {
		return fmt.Errorf("%w: IPv6 zone identifier is not allowed", ErrSSRFBlocked)
	}
	if strings.HasSuffix(host, ".") {
		return fmt.Errorf("%w: malformed trailing dot host %q", ErrSSRFBlocked, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !IsPublicAddr(addr, allowLoopback) {
			return fmt.Errorf("%w: disallowed IP %s", ErrSSRFBlocked, addr.String())
		}
		return nil
	}
	if isNonCanonicalIPv4Literal(host) {
		return fmt.Errorf("%w: non-canonical IPv4 literal %q", ErrSSRFBlocked, host)
	}
	if !allowLoopback && isDisallowedHostname(host) {
		return fmt.Errorf("%w: disallowed host %q", ErrSSRFBlocked, host)
	}
	return nil
}

// isNonCanonicalIPv4Literal reports whether host looks like a non-canonical IPv4
// literal (such as 127.1, 127.0.1, 0177.0.0.1, 0x7f.0.0.1, 2130706433, 0x7f000001,
// 127.000.0.1) or carries an all-numeric top-level domain. Canonical dotted-quad
// IPv4 addresses (e.g. 1.1.1.1) and normal domains (e.g. 115.com, 360.cn) return false.
func isNonCanonicalIPv4Literal(host string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(host))
	if trimmed == "" {
		return false
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil && addr.Is4() {
		return false
	}
	normalized := strings.TrimRight(trimmed, ".")
	if normalized == "" {
		return false
	}
	parts := strings.Split(normalized, ".")
	if len(parts) == 0 {
		return false
	}
	// RFC 3696 §2 forbids all-numeric top-level domains.
	if isAllASCIIDigits(parts[len(parts)-1]) {
		return true
	}
	if len(parts) <= 4 {
		allInt := true
		for _, p := range parts {
			if !isIPv4IntegerPart(p) {
				allInt = false
				break
			}
		}
		if allInt {
			return true
		}
	}
	return false
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isIPv4IntegerPart(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		if len(s) == 2 {
			return false
		}
		for i := 2; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	return isAllASCIIDigits(s)
}

func isDisallowedHostname(host string) bool {
	host = strings.ToLower(host)
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{"localhost", "local", "internal", "lan", "home.arpa", "localdomain", "in-addr.arpa", "ip6.arpa"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func isTransparentProxyFakeIP(addr netip.Addr) bool {
	return transparentProxyFakeIPPrefixes[0].Contains(addr) || transparentProxyFakeIPPrefixes[1].Contains(addr)
}

// IPResolver abstracts DNS lookup for SSRF-checked dialing and unit testing.
type IPResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// ContextDialer abstracts TCP dialing for SSRF-checked dialing and unit testing.
type ContextDialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// MakeSafeDialContext returns a DialContext function that validates literal IPs,
// rejects non-canonical IPv4 literals and internal hostnames, resolves DNS,
// validates all resolved IPs, and dials via Happy Eyeballs.
func MakeSafeDialContext(
	dialer ContextDialer,
	resolver IPResolver,
	allowLoopback bool,
	opts ...ClientOption,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	cfg := applyClientOptions(opts)
	cfg.allowLoopbackForTest = allowLoopback
	return makeSafeDialContext(dialer, resolver, cfg)
}

func makeSafeDialContext(
	dialer ContextDialer,
	resolver IPResolver,
	opts safeClientOptions,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	allowLoopback := opts.allowLoopbackForTest
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid address %q: %v", ErrSSRFBlocked, addr, err)
		}
		host = strings.TrimSuffix(strings.TrimSpace(host), ".")
		if host == "" {
			return nil, fmt.Errorf("%w: empty host", ErrSSRFBlocked)
		}
		if strings.Contains(host, "%") {
			return nil, fmt.Errorf("%w: scoped IPv6 address with zone identifier is not allowed", ErrSSRFBlocked)
		}
		if strings.HasSuffix(host, ".") {
			return nil, fmt.Errorf("%w: malformed trailing dot host %q", ErrSSRFBlocked, host)
		}

		// Fast path for literal IP addresses (avoids unnecessary DNS calls).
		if parsed, parseErr := netip.ParseAddr(host); parseErr == nil {
			if !IsPublicAddr(parsed, allowLoopback) {
				return nil, fmt.Errorf("%w: disallowed IP %s", ErrSSRFBlocked, parsed.String())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(parsed.Unmap().String(), port))
		}

		if isNonCanonicalIPv4Literal(host) {
			return nil, fmt.Errorf("%w: non-canonical IPv4 literal %q", ErrSSRFBlocked, host)
		}

		if !allowLoopback && isDisallowedHostname(host) {
			return nil, fmt.Errorf("%w: disallowed host %q", ErrSSRFBlocked, host)
		}

		resolved, err := resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("%w: no IP addresses resolved for %q", ErrSSRFBlocked, host)
		}

		allowFakeIP := !resolveStrictFakeIP(opts.strictFakeIP)
		validated := make([]netip.Addr, 0, len(resolved))
		var hasFakeIPv6 bool
		for _, ipAddr := range resolved {
			a, ok := netip.AddrFromSlice(ipAddr.IP)
			if !ok {
				return nil, fmt.Errorf("%w: invalid resolved IP for %q", ErrSSRFBlocked, host)
			}
			if ipAddr.Zone != "" {
				return nil, fmt.Errorf("%w: scoped IPv6 address", ErrSSRFBlocked)
			}
			a = a.Unmap()
			if a.IsUnspecified() {
				continue
			}
			fakeIP := allowFakeIP && isTransparentProxyFakeIP(a)
			if !IsPublicAddr(a, allowLoopback) && !fakeIP {
				return nil, fmt.Errorf("%w: host %q resolved to non-public IP %s", ErrSSRFBlocked, host, a.String())
			}
			if fakeIP && a.Is6() {
				hasFakeIPv6 = true
			}
			validated = append(validated, a)
		}
		if len(validated) == 0 {
			return nil, fmt.Errorf("%w: DNS returned only unspecified addresses", ErrSSRFBlocked)
		}
		if hasFakeIPv6 && len(validated) > 1 {
			// Preserve the relative order within each group and try Fake-IPv6 last.
			fakeIPv6 := transparentProxyFakeIPPrefixes[1]
			slices.SortStableFunc(validated, func(a, b netip.Addr) int {
				if fakeIPv6.Contains(a) == fakeIPv6.Contains(b) {
					return 0
				}
				if fakeIPv6.Contains(a) {
					return 1
				}
				return -1
			})
		}

		return DialHappyEyeballs(ctx, dialer, network, port, validated)
	}
}

// DialHappyEyeballs dials validated IP addresses using RFC 6555-style dual-stack
// racing with the default fallback delay.
func DialHappyEyeballs(
	ctx context.Context,
	dialer ContextDialer,
	network, port string,
	addrs []netip.Addr,
) (net.Conn, error) {
	return DialHappyEyeballsWithDelay(ctx, dialer, network, port, addrs, defaultHappyEyeballsFallbackDelay)
}

// DialHappyEyeballsWithDelay dials validated IP addresses using RFC 6555-style
// dual-stack racing with a configurable fallback delay.
func DialHappyEyeballsWithDelay(
	ctx context.Context,
	dialer ContextDialer,
	network, port string,
	addrs []netip.Addr,
	fallbackDelay time.Duration,
) (net.Conn, error) {
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: no target addresses", ErrSSRFBlocked)
	}
	if len(addrs) == 1 {
		return dialSingleWithBoundedTimeout(ctx, dialer, network, port, addrs[0])
	}

	firstIs6 := addrs[0].Is6()
	var primaries, fallbacks []netip.Addr
	for _, a := range addrs {
		if a.Is6() == firstIs6 {
			primaries = append(primaries, a)
		} else {
			fallbacks = append(fallbacks, a)
		}
	}
	if len(fallbacks) == 0 {
		return dialSerial(ctx, dialer, network, port, primaries)
	}

	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
	}

	raceCtx, cancelRace := context.WithCancel(ctx)
	defer cancelRace()

	results := make(chan dialResult, 2)
	runGroup := func(group []netip.Addr, isPrimary bool) {
		conn, err := dialSerial(raceCtx, dialer, network, port, group)
		if err == nil && raceCtx.Err() != nil {
			_ = conn.Close()
			results <- dialResult{err: raceCtx.Err(), primary: isPrimary}
			return
		}
		results <- dialResult{conn: conn, err: err, primary: isPrimary}
	}

	drainRemaining := func(remaining int) {
		if remaining <= 0 {
			return
		}
		go func() {
			for range remaining {
				other := <-results
				if other.conn != nil {
					_ = other.conn.Close()
				}
			}
		}()
	}

	go runGroup(primaries, true)

	delay := fallbackDelay
	if delay <= 0 {
		delay = defaultHappyEyeballsFallbackDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()

	var primaryErr, fallbackErr error
	pending := 1
	fallbackStarted := false
	startFallback := func() {
		if fallbackStarted {
			return
		}
		fallbackStarted = true
		pending++
		go runGroup(fallbacks, false)
	}

	for pending > 0 {
		var timerCh <-chan time.Time
		if !fallbackStarted {
			timerCh = timer.C
		}
		select {
		case <-ctx.Done():
			cancelRace()
			drainRemaining(pending)
			return nil, ctx.Err()
		case <-timerCh:
			startFallback()
		case res := <-results:
			pending--
			if res.err == nil {
				cancelRace()
				// Drain any concurrent winner from the other goroutine and close it to prevent FD leaks.
				drainRemaining(pending)
				return res.conn, nil
			}
			if res.primary {
				primaryErr = res.err
				if !fallbackStarted {
					timer.Stop()
					startFallback()
				}
			} else {
				fallbackErr = res.err
			}
		}
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fallbackErr
}

func dialSerial(
	ctx context.Context,
	dialer ContextDialer,
	network, port string,
	addrs []netip.Addr,
) (net.Conn, error) {
	var lastErr error
	for _, target := range addrs {
		if ctx.Err() != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ctx.Err()
		}
		conn, err := dialSingleWithBoundedTimeout(ctx, dialer, network, port, target)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func dialSingleWithBoundedTimeout(
	ctx context.Context,
	dialer ContextDialer,
	network, port string,
	target netip.Addr,
) (net.Conn, error) {
	attemptCtx := ctx
	var cancel context.CancelFunc
	if perIP := defaultHappyEyeballsPerIPTimeout; perIP > 0 {
		if deadline, hasDeadline := ctx.Deadline(); !hasDeadline || time.Until(deadline) > perIP {
			attemptCtx, cancel = context.WithTimeout(ctx, perIP)
			defer cancel()
		}
	}
	return dialer.DialContext(attemptCtx, network, net.JoinHostPort(target.String(), port))
}

// IsPublicAddr reports whether addr is a globally routable public IP address
// (optionally permitting canonical loopback addresses 127.0.0.0/8 and ::1 for
// local tests). Scoped IPv6 addresses with zone identifiers, IPv4-mapped IPv6
// loopback literals, tunneling/translation prefixes (6to4, NAT64, Teredo,
// IPv4-compatible, IPv4-translated), CGNAT, and documentation/reserved ranges
// are always rejected.
func IsPublicAddr(addr netip.Addr, allowLoopback bool) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	if addr.Is4In6() && addr.Unmap().IsLoopback() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return false
	}
	if addr.IsLoopback() {
		return allowLoopback
	}
	if addr.Is4() {
		for _, pfx := range nonPublicIPv4Prefixes {
			if pfx.Contains(addr) {
				return false
			}
		}
		return addr.IsGlobalUnicast()
	}
	for _, pfx := range nonPublicIPv6Prefixes {
		if pfx.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast()
}

type idleTimeoutReader struct {
	r           io.Reader
	idleTimeout time.Duration
	cancel      context.CancelFunc

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool
}

// NewIdleTimeoutReader wraps r with a per-read inactivity watchdog.
// Every Read call that advances by n > 0 bytes resets the timer to idleTimeout
// (defaulting to DefaultDownloadIdleTimeout = 60s when idleTimeout <= 0).
// If no bytes arrive before the timer expires, cancel is invoked to abort the
// stalled connection so blocked reads unblock with context.DeadlineExceeded.
// Callers must call Close() to stop the watchdog timer and avoid timer leaks.
func NewIdleTimeoutReader(r io.Reader, idleTimeout time.Duration, cancel context.CancelFunc) io.ReadCloser {
	if idleTimeout <= 0 {
		idleTimeout = DefaultDownloadIdleTimeout
	}
	w := &idleTimeoutReader{
		r:           r,
		idleTimeout: idleTimeout,
		cancel:      cancel,
	}
	w.mu.Lock()
	w.timer = time.AfterFunc(idleTimeout, w.onTimeout)
	w.mu.Unlock()
	return w
}

func (w *idleTimeoutReader) onTimeout() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.timedOut = true
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (w *idleTimeoutReader) Read(p []byte) (int, error) {
	if w.r == nil {
		return 0, io.EOF
	}
	n, err := w.r.Read(p)
	w.mu.Lock()
	timedOut := w.timedOut
	if !w.closed && !timedOut && w.timer != nil {
		if err == io.EOF {
			w.timer.Stop()
		} else if n > 0 {
			w.timer.Reset(w.idleTimeout)
		}
	}
	w.mu.Unlock()
	if err != nil && err != io.EOF && timedOut {
		return n, fmt.Errorf("download stalled: no data received for %s: %w", w.idleTimeout, context.DeadlineExceeded)
	}
	return n, err
}

func (w *idleTimeoutReader) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	timer := w.timer
	w.timer = nil
	w.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	return nil
}
