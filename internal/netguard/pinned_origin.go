package netguard

// INVARIANT(§3.4, §5.15)

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/txguard"
)

const maxPinnedOriginRedirects = 3

// ErrCrossOriginRedirectBlocked is returned when a pinned-origin HTTP client
// blocks a cross-origin redirect or off-origin request (scheme, host, or effective port mismatch).
var ErrCrossOriginRedirectBlocked = errors.New("cross-origin redirect blocked by pinned origin policy")

var privateLANPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),     // RFC 1918
	netip.MustParsePrefix("172.16.0.0/12"),  // RFC 1918
	netip.MustParsePrefix("192.168.0.0/16"), // RFC 1918
	netip.MustParsePrefix("100.64.0.0/10"),  // RFC 6598 CGNAT (Tailscale/WireGuard)
	netip.MustParsePrefix("fc00::/7"),       // RFC 4193 IPv6 ULA
}

var cloudMetadataPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),     // IPv4 link-local / cloud IMDS
	netip.MustParsePrefix("fe80::/10"),          // IPv6 link-local
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud IMDS (inside CGNAT)
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IMDSv2 IPv6 (inside ULA)
	netip.MustParsePrefix("::ffff:0:0:0/96"),    // RFC 2765 IPv4-translated prefix
}

// WithAllowPrivateLAN permits admin-configured private LAN ranges (RFC 1918,
// CGNAT 100.64.0.0/10, and IPv6 ULA fc00::/7) and LAN hostnames on the pinned
// baseOrigin of NewPinnedOriginClient. Link-local/metadata ranges (169.254.0.0/16,
// fe80::/10), unspecified/broadcast/multicast/reserved ranges, loopback (unless
// explicitly enabled), and non-canonical IPv4 literals remain unconditionally blocked.
// Off-origin redirects always revert to strict public SSRF validation.
func WithAllowPrivateLAN(allow bool) ClientOption {
	return func(o *safeClientOptions) {
		o.allowPrivateLAN = allow
	}
}

// WithAllowLoopback permits canonical loopback targets (127.0.0.0/8, ::1, and
// localhost) strictly on the pinned baseOrigin of NewPinnedOriginClient for
// explicit same-host multi-port deployments. Non-canonical IPv4 literals and
// IPv4-mapped IPv6 literals remain blocked, and off-origin redirects revoke
// loopback permission.
func WithAllowLoopback(allow bool) ClientOption {
	return func(o *safeClientOptions) {
		o.allowLoopback = allow
	}
}

// WithInsecureSkipVerify disables TLS certificate verification strictly on the
// pinned baseOrigin of NewPinnedOriginClient (for self-signed LAN HTTPS servers).
// Off-origin media redirects always enforce standard TLS verification.
func WithInsecureSkipVerify(skip bool) ClientOption {
	return func(o *safeClientOptions) {
		o.insecureSkipVerify = skip
	}
}

// WithAllowCrossOriginMediaRedirect permits NewPinnedOriginClient (for media/cover
// streams) to follow up to 3 cross-origin redirects while stripping sensitive auth
// and topology headers (Authorization, X-API-Key, Cookie, Proxy-Authorization,
// X-MA-Mount-Chain) and switching off-origin hops to strict public SSRF and TLS
// validation.
// When false (default), any redirect leaving baseOrigin fails with ErrCrossOriginRedirectBlocked.
func WithAllowCrossOriginMediaRedirect(allow bool) ClientOption {
	return func(o *safeClientOptions) {
		o.allowCrossOriginMediaRedirect = allow
	}
}

type normalizedOrigin struct {
	scheme string
	host   string
	port   string
}

func (o normalizedOrigin) String() string {
	return o.scheme + "://" + net.JoinHostPort(o.host, o.port)
}

// NormalizeOrigin parses and canonicalizes an http/https URL into its normalized
// (scheme, host, effectivePort) tuple. It rejects unsupported schemes, empty hosts,
// embedded credentials, and out-of-range or non-numeric ports.
func NormalizeOrigin(rawURL string) (scheme, host, port string, err error) {
	u, err := ValidateHTTPURL(rawURL)
	if err != nil {
		return "", "", "", err
	}
	origin, err := normalizeOriginFromURL(u)
	if err != nil {
		return "", "", "", err
	}
	return origin.scheme, origin.host, origin.port, nil
}

// SameOrigin reports whether a and b share the exact same normalized http/https
// (scheme, host, effectivePort) without embedded URL credentials.
func SameOrigin(a, b *url.URL) bool {
	oa, errA := normalizeOriginFromURL(a)
	if errA != nil {
		return false
	}
	ob, errB := normalizeOriginFromURL(b)
	if errB != nil {
		return false
	}
	return oa == ob
}

func normalizeOriginFromURL(u *url.URL) (normalizedOrigin, error) {
	if u == nil {
		return normalizedOrigin{}, ErrInvalidURL
	}
	if u.User != nil {
		return normalizedOrigin{}, fmt.Errorf("%w: embedded credentials are not allowed", ErrInvalidURL)
	}
	if err := validateURLPort(u); err != nil {
		return normalizedOrigin{}, err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return normalizedOrigin{}, fmt.Errorf("%w: unsupported scheme %q", ErrInvalidURL, u.Scheme)
	}
	rawHost := strings.TrimSpace(u.Hostname())
	if rawHost == "" {
		return normalizedOrigin{}, ErrInvalidURL
	}
	host := strings.TrimSuffix(strings.ToLower(rawHost), ".")
	if host == "" {
		return normalizedOrigin{}, ErrInvalidURL
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		// Canonicalize IPv6 representation without unmapping ::ffff:x.x.x.x into IPv4.
		host = addr.String()
	}

	rawPort := u.Port()
	var port string
	if rawPort != "" {
		if !isAllASCIIDigits(rawPort) {
			return normalizedOrigin{}, fmt.Errorf("%w: invalid port %q", ErrInvalidURL, rawPort)
		}
		n, err := strconv.Atoi(rawPort)
		if err != nil || n < 1 || n > 65535 {
			return normalizedOrigin{}, fmt.Errorf("%w: port out of range %q", ErrInvalidURL, rawPort)
		}
		port = strconv.Itoa(n)
	} else if scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}
	return normalizedOrigin{scheme: scheme, host: host, port: port}, nil
}

func formatURLOrigin(u *url.URL) string {
	if u == nil {
		return "<nil>"
	}
	if o, err := normalizeOriginFromURL(u); err == nil {
		return o.String()
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host
}

// ValidatePinnedOriginURL parses rawURL and validates it against the pinned-origin
// SSRF rules configured by opts (blocking link-local/cloud metadata, non-canonical
// IPv4 literals, embedded credentials, and out-of-range ports).
func ValidatePinnedOriginURL(rawURL string, opts ...ClientOption) (*url.URL, error) {
	u, err := ValidateHTTPURL(rawURL)
	if err != nil {
		return nil, err
	}
	cfg := applyClientOptions(opts)
	if err := validatePinnedTargetURL(u, cfg.allowPrivateLAN, cfg.allowLoopback || cfg.allowLoopbackForTest); err != nil {
		return nil, err
	}
	return u, nil
}

// MakePinnedDialContext constructs an SSRF-checked DialContext pinned to the
// normalized origin of baseURL. It re-validates literal and DNS-resolved IPs at
// dial time (preventing DNS rebinding and blocking link-local/cloud metadata).
func MakePinnedDialContext(
	baseURL string,
	dialer ContextDialer,
	resolver IPResolver,
	opts ...ClientOption,
) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	cfg := applyClientOptions(opts)
	u, err := ValidateHTTPURL(baseURL)
	if err != nil {
		return nil, err
	}
	baseOrigin, err := normalizeOriginFromURL(u)
	if err != nil {
		return nil, err
	}
	effectiveLoopback := cfg.allowLoopback || cfg.allowLoopbackForTest
	if err := validatePinnedTargetURL(u, cfg.allowPrivateLAN, effectiveLoopback); err != nil {
		return nil, err
	}
	if dialer == nil {
		dialer = &net.Dialer{
			Timeout:   downloadDialTimeout,
			KeepAlive: 30 * time.Second,
		}
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	originCopy := baseOrigin
	return makePinnedDialContext(dialer, resolver, &originCopy, cfg.allowPrivateLAN, effectiveLoopback, cfg.strictFakeIP), nil
}

// NewPinnedOriginClient builds an SSRF-hardened *http.Client pinned to the origin
// of baseURL for admin-configured upstream servers (such as remote MangaAlpha or
// Suwayomi instances).
//
// Setting timeout == 0 enables streaming mode with no overall Client.Timeout while
// retaining bounded dial, TLS handshake, and response header timeouts.
//
// Every connection re-validates resolved IPs at dial time and dials the validated
// IP directly (preventing DNS rebinding). Redirects are capped at 3 hops.
func NewPinnedOriginClient(baseURL string, timeout time.Duration, opts ...ClientOption) (*http.Client, error) {
	return newPinnedOriginClient(baseURL, timeout, applyClientOptions(opts), nil, net.DefaultResolver)
}

func newPinnedOriginClient(
	baseURL string,
	timeout time.Duration,
	opts safeClientOptions,
	dialer ContextDialer,
	resolver IPResolver,
) (*http.Client, error) {
	u, err := ValidateHTTPURL(baseURL)
	if err != nil {
		return nil, err
	}
	baseOrigin, err := normalizeOriginFromURL(u)
	if err != nil {
		return nil, err
	}

	effectiveLoopback := opts.allowLoopback || opts.allowLoopbackForTest
	if err := validatePinnedTargetURL(u, opts.allowPrivateLAN, effectiveLoopback); err != nil {
		return nil, err
	}

	if timeout < 0 {
		timeout = 0
	}
	dialTimeout := downloadDialTimeout
	tlsTimeout := downloadTLSHandshakeTime
	headerTimeout := downloadResponseHeaderTime
	if timeout > 0 {
		dialTimeout = min(timeout, downloadDialTimeout)
		tlsTimeout = min(timeout, downloadTLSHandshakeTime)
		headerTimeout = min(timeout, downloadResponseHeaderTime)
	}

	if dialer == nil {
		dialer = &net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}

	originCopy := baseOrigin
	originTransport := buildPinnedTransport(
		tlsTimeout,
		headerTimeout,
		opts.insecureSkipVerify,
		makePinnedDialContext(dialer, resolver, &originCopy, opts.allowPrivateLAN, effectiveLoopback, opts.strictFakeIP),
	)

	var offOriginTransport *http.Transport
	if opts.allowCrossOriginMediaRedirect {
		// Off-origin redirects always enforce strict TLS verification and revoke
		// private LAN / production loopback privileges.
		offOriginTransport = buildPinnedTransport(
			tlsTimeout,
			headerTimeout,
			false,
			makePinnedDialContext(dialer, resolver, nil, false, opts.allowLoopbackForTest, opts.strictFakeIP),
		)
	}

	rt := &pinnedOriginRoundTripper{
		baseOrigin:                    baseOrigin,
		originTransport:               originTransport,
		offOriginTransport:            offOriginTransport,
		allowPrivateLAN:               opts.allowPrivateLAN,
		allowLoopback:                 opts.allowLoopback,
		allowLoopbackForTest:          opts.allowLoopbackForTest,
		allowCrossOriginMediaRedirect: opts.allowCrossOriginMediaRedirect,
	}

	return &http.Client{
		Timeout:       timeout,
		Transport:     rt,
		CheckRedirect: rt.checkRedirect,
	}, nil
}

func buildPinnedTransport(
	tlsHandshakeTimeout, responseHeaderTimeout time.Duration,
	insecureSkipVerify bool,
	dialCtx func(ctx context.Context, network, addr string) (net.Conn, error),
) *http.Transport {
	base := cloneDefaultTransport()
	base.Proxy = nil
	base.TLSHandshakeTimeout = tlsHandshakeTimeout
	base.ResponseHeaderTimeout = responseHeaderTimeout
	base.MaxIdleConns = 64
	base.MaxIdleConnsPerHost = 16
	base.IdleConnTimeout = 90 * time.Second
	base.DialContext = dialCtx
	if insecureSkipVerify {
		if base.TLSClientConfig != nil {
			base.TLSClientConfig = base.TLSClientConfig.Clone()
		} else {
			base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		base.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // explicit opt-in via WithInsecureSkipVerify for LAN self-signed TLS
	} else if base.TLSClientConfig != nil && base.TLSClientConfig.InsecureSkipVerify {
		base.TLSClientConfig = base.TLSClientConfig.Clone()
		base.TLSClientConfig.InsecureSkipVerify = false
	}
	return base
}

type approvedOffOriginRedirectKey struct{}

func isApprovedOffOriginRedirect(ctx context.Context) bool {
	return ctx != nil && ctx.Value(approvedOffOriginRedirectKey{}) == true
}

type pinnedOriginRoundTripper struct {
	baseOrigin                    normalizedOrigin
	originTransport               *http.Transport
	offOriginTransport            *http.Transport
	allowPrivateLAN               bool
	allowLoopback                 bool
	allowLoopbackForTest          bool
	allowCrossOriginMediaRedirect bool
}

func (p *pinnedOriginRoundTripper) effectiveLoopback() bool {
	return p.allowLoopback || p.allowLoopbackForTest
}

func (p *pinnedOriginRoundTripper) isBaseOrigin(u *url.URL) bool {
	o, err := normalizeOriginFromURL(u)
	return err == nil && o == p.baseOrigin
}

func (p *pinnedOriginRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, ErrInvalidURL
	}
	txguard.AssertNoMainDBTx(req.Context(), "netguard.pinnedOriginRoundTripper.RoundTrip")
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrSSRFBlocked, req.URL.Scheme)
	}
	if req.URL.User != nil {
		return nil, fmt.Errorf("%w: embedded credentials are not allowed", ErrSSRFBlocked)
	}
	if p.isBaseOrigin(req.URL) {
		if err := validatePinnedTargetURL(req.URL, p.allowPrivateLAN, p.effectiveLoopback()); err != nil {
			return nil, err
		}
		return p.originTransport.RoundTrip(req)
	}
	if !p.allowCrossOriginMediaRedirect || !isApprovedOffOriginRedirect(req.Context()) {
		return nil, fmt.Errorf("%w: target %s does not match pinned origin %s", ErrCrossOriginRedirectBlocked, formatURLOrigin(req.URL), p.baseOrigin.String())
	}
	if err := validatePinnedTargetURL(req.URL, false, p.allowLoopbackForTest); err != nil {
		return nil, err
	}
	if hasSensitiveRedirectHeader(req.Header) {
		cloned := req.Clone(req.Context())
		stripSensitiveRedirectHeaders(cloned.Header)
		req = cloned
	}
	return p.offOriginTransport.RoundTrip(req)
}

func (p *pinnedOriginRoundTripper) CloseIdleConnections() {
	if p.originTransport != nil {
		p.originTransport.CloseIdleConnections()
	}
	if p.offOriginTransport != nil {
		p.offOriginTransport.CloseIdleConnections()
	}
}

// BaseTransport returns the origin-pinned *http.Transport for pool diagnostics/testing.
func (p *pinnedOriginRoundTripper) BaseTransport() *http.Transport {
	if p == nil {
		return nil
	}
	return p.originTransport
}

func (p *pinnedOriginRoundTripper) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxPinnedOriginRedirects {
		return fmt.Errorf("%w (max %d)", ErrTooManyRedirects, maxPinnedOriginRedirects)
	}
	if req == nil || req.URL == nil {
		return ErrInvalidURL
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: unsupported redirect scheme %q", ErrSSRFBlocked, req.URL.Scheme)
	}
	if req.URL.User != nil {
		return fmt.Errorf("%w: embedded credentials are not allowed", ErrSSRFBlocked)
	}
	if len(via) == 0 || via[0] == nil || !p.isBaseOrigin(via[0].URL) {
		return fmt.Errorf("%w: redirect chain did not originate from pinned origin %s", ErrCrossOriginRedirectBlocked, p.baseOrigin.String())
	}

	targetIsOrigin := p.isBaseOrigin(req.URL)
	hadLeftOrigin := false
	for _, prev := range via {
		if prev != nil && !p.isBaseOrigin(prev.URL) {
			hadLeftOrigin = true
			break
		}
	}

	if !targetIsOrigin || hadLeftOrigin {
		if !p.allowCrossOriginMediaRedirect {
			return fmt.Errorf("%w: redirect to %s leaves pinned origin %s", ErrCrossOriginRedirectBlocked, formatURLOrigin(req.URL), p.baseOrigin.String())
		}
		stripSensitiveRedirectHeaders(req.Header)
		if hadLeftOrigin && targetIsOrigin {
			return fmt.Errorf("%w: redirect back to pinned origin after leaving origin is blocked", ErrSSRFBlocked)
		}
		if err := validatePinnedTargetURL(req.URL, false, p.allowLoopbackForTest); err != nil {
			return err
		}
		*req = *req.WithContext(context.WithValue(req.Context(), approvedOffOriginRedirectKey{}, true))
		return nil
	}

	return validatePinnedTargetURL(req.URL, p.allowPrivateLAN, p.effectiveLoopback())
}

func isSensitiveRedirectHeaderName(k string) bool {
	return strings.EqualFold(k, "Authorization") ||
		strings.EqualFold(k, "X-API-Key") ||
		strings.EqualFold(k, "Cookie") ||
		strings.EqualFold(k, "Proxy-Authorization") ||
		strings.EqualFold(k, "X-MA-Mount-Chain") ||
		strings.EqualFold(k, "X-MangaAlpha-Feedback-Code")
}

func hasSensitiveRedirectHeader(h http.Header) bool {
	for k := range h {
		if isSensitiveRedirectHeaderName(k) {
			return true
		}
	}
	return false
}

// StripSensitiveRedirectHeaders removes authentication, cookie, proxy-auth,
// feedback-code, and mount-chain headers from h.
func StripSensitiveRedirectHeaders(h http.Header) {
	stripSensitiveRedirectHeaders(h)
}

func stripSensitiveRedirectHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Del("Authorization")
	h.Del("X-API-Key")
	h.Del("Cookie")
	h.Del("Proxy-Authorization")
	h.Del("X-MA-Mount-Chain")
	h.Del("X-MangaAlpha-Feedback-Code")
	for k := range h {
		if isSensitiveRedirectHeaderName(k) {
			delete(h, k)
		}
	}
}

func isHTTPSDowngrade(from, to *url.URL) bool {
	return strings.EqualFold(from.Scheme, "https") && strings.EqualFold(to.Scheme, "http")
}

// ShouldStripRedirectHeaders reports whether sensitive headers must be stripped on
// req given redirect history via. It compares req and every intermediate hop in via
// against via[0] (scheme, host, effective port) and detects any HTTPS->HTTP downgrade,
// preventing Go's net/http from re-attaching headers from via[0] across multi-hop
// redirects such as A -> B/1 -> B/2.
func ShouldStripRedirectHeaders(req *http.Request, via []*http.Request) bool {
	if req == nil || req.URL == nil || len(via) == 0 || via[0] == nil || via[0].URL == nil {
		return true
	}
	origin := via[0].URL
	if !SameOrigin(origin, req.URL) || isHTTPSDowngrade(origin, req.URL) {
		return true
	}
	for _, prev := range via[1:] {
		if prev == nil || prev.URL == nil || !SameOrigin(origin, prev.URL) || isHTTPSDowngrade(origin, prev.URL) {
			return true
		}
	}
	return false
}

func isCloudMetadataOrAlwaysBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return true
	}
	for _, pfx := range cloudMetadataPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func isPrivateLANAddr(addr netip.Addr) bool {
	if isCloudMetadataOrAlwaysBlockedAddr(addr) {
		return false
	}
	addr = addr.Unmap()
	for _, pfx := range privateLANPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func isAllowedPinnedOriginAddr(addr netip.Addr, allowPrivateLAN, allowLoopback bool) bool {
	if isCloudMetadataOrAlwaysBlockedAddr(addr) {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return allowLoopback
	}
	if allowPrivateLAN && isPrivateLANAddr(addr) {
		return true
	}
	return IsPublicAddr(addr, allowLoopback)
}

func isDisallowedPinnedHostname(host string, allowPrivateLAN, allowLoopback bool) bool {
	host = strings.ToLower(host)
	for _, alwaysBlocked := range []string{"in-addr.arpa", "ip6.arpa", "metadata.google.internal", "metadata.goog"} {
		if host == alwaysBlocked || strings.HasSuffix(host, "."+alwaysBlocked) {
			return true
		}
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return !allowLoopback
	}
	if allowPrivateLAN {
		return false
	}
	return isDisallowedHostname(host)
}

func validatePinnedTargetURL(u *url.URL, allowPrivateLAN, allowLoopback bool) error {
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
	if _, err := normalizeOriginFromURL(u); err != nil {
		return err
	}
	rawHost := strings.TrimSpace(u.Hostname())
	if rawHost == "" {
		return ErrInvalidURL
	}
	if strings.Contains(u.Host, "%") || strings.Contains(rawHost, "%") {
		return fmt.Errorf("%w: scoped IPv6 address with zone identifier is not allowed", ErrSSRFBlocked)
	}
	host := strings.TrimSuffix(strings.ToLower(rawHost), ".")
	if host == "" {
		return ErrInvalidURL
	}
	if strings.HasSuffix(host, ".") {
		return fmt.Errorf("%w: malformed trailing dot host %q", ErrSSRFBlocked, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Is4In6() {
			return fmt.Errorf("%w: IPv4-mapped IPv6 literal %s is not allowed", ErrSSRFBlocked, addr.String())
		}
		if !isAllowedPinnedOriginAddr(addr, allowPrivateLAN, allowLoopback) {
			return fmt.Errorf("%w: disallowed IP %s", ErrSSRFBlocked, addr.String())
		}
		return nil
	}
	if isNonCanonicalIPv4Literal(host) {
		return fmt.Errorf("%w: non-canonical IPv4 literal %q", ErrSSRFBlocked, host)
	}
	if isDisallowedPinnedHostname(host, allowPrivateLAN, allowLoopback) {
		return fmt.Errorf("%w: disallowed host %q", ErrSSRFBlocked, host)
	}
	return nil
}

func makePinnedDialContext(
	dialer ContextDialer,
	resolver IPResolver,
	pinnedOrigin *normalizedOrigin,
	allowPrivateLAN bool,
	allowLoopback bool,
	strictFakeIP *bool,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid address %q: %v", ErrSSRFBlocked, addr, err)
		}
		host = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(host)), ".")
		if host == "" {
			return nil, fmt.Errorf("%w: empty host", ErrSSRFBlocked)
		}
		if strings.Contains(host, "%") {
			return nil, fmt.Errorf("%w: scoped IPv6 address with zone identifier is not allowed", ErrSSRFBlocked)
		}
		if strings.HasSuffix(host, ".") {
			return nil, fmt.Errorf("%w: malformed trailing dot host %q", ErrSSRFBlocked, host)
		}
		if !isAllASCIIDigits(port) {
			return nil, fmt.Errorf("%w: invalid port %q", ErrSSRFBlocked, port)
		}
		portNum, portErr := strconv.Atoi(port)
		if portErr != nil || portNum < 1 || portNum > 65535 {
			return nil, fmt.Errorf("%w: port out of range %q", ErrSSRFBlocked, port)
		}
		normPort := strconv.Itoa(portNum)

		if pinnedOrigin != nil {
			checkHost := host
			if parsed, parseErr := netip.ParseAddr(host); parseErr == nil {
				checkHost = parsed.String()
			}
			if checkHost != pinnedOrigin.host || normPort != pinnedOrigin.port {
				return nil, fmt.Errorf("%w: dial target %s does not match pinned origin %s", ErrCrossOriginRedirectBlocked, net.JoinHostPort(host, normPort), pinnedOrigin.String())
			}
		}

		// Fast path for literal IP addresses (avoids unnecessary DNS calls).
		if parsed, parseErr := netip.ParseAddr(host); parseErr == nil {
			if parsed.Is4In6() {
				return nil, fmt.Errorf("%w: IPv4-mapped IPv6 literal %s is not allowed", ErrSSRFBlocked, parsed.String())
			}
			if !isAllowedPinnedOriginAddr(parsed, allowPrivateLAN, allowLoopback) {
				return nil, fmt.Errorf("%w: disallowed IP %s", ErrSSRFBlocked, parsed.String())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(parsed.Unmap().String(), normPort))
		}

		if isNonCanonicalIPv4Literal(host) {
			return nil, fmt.Errorf("%w: non-canonical IPv4 literal %q", ErrSSRFBlocked, host)
		}
		if isDisallowedPinnedHostname(host, allowPrivateLAN, allowLoopback) {
			return nil, fmt.Errorf("%w: disallowed host %q", ErrSSRFBlocked, host)
		}

		resolved, err := resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("%w: no IP addresses resolved for %q", ErrSSRFBlocked, host)
		}

		allowFakeIP := !resolveStrictFakeIP(strictFakeIP)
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
			if !isAllowedPinnedOriginAddr(a, allowPrivateLAN, allowLoopback) && !fakeIP {
				return nil, fmt.Errorf("%w: host %q resolved to disallowed IP %s", ErrSSRFBlocked, host, a.String())
			}
			if fakeIP && a.Is6() && !allowPrivateLAN {
				hasFakeIPv6 = true
			}
			validated = append(validated, a)
		}
		if len(validated) == 0 {
			return nil, fmt.Errorf("%w: DNS returned only unspecified addresses", ErrSSRFBlocked)
		}
		if hasFakeIPv6 && len(validated) > 1 {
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

		return DialHappyEyeballs(ctx, dialer, network, normPort, validated)
	}
}
