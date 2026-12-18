package httpserver

import (
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	authFailThreshold   = 10
	authFailWindow      = 5 * time.Minute
	authBaseBlock       = 30 * time.Second
	authMaxBlock        = 5 * time.Minute
	authLimiterMaxHosts = 4096
)

var defaultTrustedProxyCIDRs = []string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
}

var cloudflareTrustedProxyCIDRs = []string{
	// Official Cloudflare IPv4 ranges
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
	// Official Cloudflare IPv6 ranges
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
}

type trustedProxyChecker struct {
	prefixes           []netip.Prefix
	cloudflarePreset   bool
	cloudflarePrefixes []netip.Prefix
}

func parseTrustedProxyPrefixes(items []string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(items))
	for _, item := range items {
		if pfx, err := netip.ParsePrefix(item); err == nil {
			prefixes = append(prefixes, pfx.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(item); err == nil {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes
}

func newTrustedProxyChecker(raw string) *trustedProxyChecker {
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") || strings.EqualFold(raw, "false") {
		return &trustedProxyChecker{}
	}
	var items []string
	var cloudflarePreset bool
	if raw == "" {
		items = defaultTrustedProxyCIDRs
	} else {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			switch strings.ToLower(p) {
			case "default", "private":
				items = append(items, defaultTrustedProxyCIDRs...)
			case "cloudflare":
				cloudflarePreset = true
				items = append(items, cloudflareTrustedProxyCIDRs...)
			default:
				items = append(items, p)
			}
		}
	}
	return &trustedProxyChecker{
		prefixes:           parseTrustedProxyPrefixes(items),
		cloudflarePreset:   cloudflarePreset,
		cloudflarePrefixes: parseTrustedProxyPrefixes(cloudflareTrustedProxyCIDRs),
	}
}

func (c *trustedProxyChecker) isTrustedAddr(addr netip.Addr) bool {
	if c == nil || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, pfx := range c.prefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func (c *trustedProxyChecker) isCloudflareTrusted(remoteAddr netip.Addr) bool {
	if !c.isTrustedAddr(remoteAddr) {
		return false
	}
	if c.cloudflarePreset {
		return true
	}
	remoteAddr = remoteAddr.Unmap()
	for _, pfx := range c.cloudflarePrefixes {
		if pfx.Contains(remoteAddr) {
			return true
		}
	}
	return false
}

func parseRemoteAddrIP(remoteAddr string) (netip.Addr, bool) {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if remoteAddr == "" {
		return netip.Addr{}, false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if zone := strings.IndexByte(host, '%'); zone >= 0 {
		host = host[:zone]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func (c *trustedProxyChecker) isTrustedRequest(r *http.Request) bool {
	if c == nil || r == nil {
		return false
	}
	addr, ok := parseRemoteAddrIP(r.RemoteAddr)
	return ok && c.isTrustedAddr(addr)
}

func parseSingleHeaderIP(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, ", \t\r\n") {
		return netip.Addr{}, false
	}
	raw = strings.Trim(raw, "[]")
	if zone := strings.IndexByte(raw, '%'); zone >= 0 {
		raw = raw[:zone]
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func (c *trustedProxyChecker) clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	peerAddr, peerOK := parseRemoteAddrIP(r.RemoteAddr)
	if !peerOK {
		return strings.TrimSpace(r.RemoteAddr)
	}
	if !c.isTrustedAddr(peerAddr) {
		return peerAddr.String()
	}
	var firstXFF netip.Addr
	var hasFirstXFF bool
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		// Walk right-to-left and stop at the rightmost non-trusted proxy IP.
		for i := len(parts) - 1; i >= 0; i-- {
			if addr, ok := parseRemoteAddrIP(parts[i]); ok {
				if !c.isTrustedAddr(addr) {
					return addr.String()
				}
			}
		}
		for _, part := range parts {
			if addr, ok := parseRemoteAddrIP(part); ok {
				firstXFF = addr
				hasFirstXFF = true
				break
			}
		}
	}
	if c.isCloudflareTrusted(peerAddr) {
		if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
			if addr, ok := parseSingleHeaderIP(cfIP); ok && !c.isTrustedAddr(addr) {
				return addr.String()
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, ok := parseRemoteAddrIP(xri); ok {
			return addr.String()
		}
	}
	if hasFirstXFF {
		return firstXFF.String()
	}
	return peerAddr.String()
}

func (s *Server) isHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if s == nil || s.trustedProxies == nil {
		return false
	}
	peerAddr, ok := parseRemoteAddrIP(r.RemoteAddr)
	if !ok || !s.trustedProxies.isTrustedAddr(peerAddr) {
		return false
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	if strings.EqualFold(proto, "https") {
		return true
	}
	if !s.trustedProxies.isCloudflareTrusted(peerAddr) {
		return false
	}
	return isCFVisitorHTTPS(r.Header.Get("CF-Visitor"))
}

func isCFVisitorHTTPS(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 256 {
		return false
	}
	var visitor struct {
		Scheme string `json:"scheme"`
	}
	if err := json.Unmarshal([]byte(raw), &visitor); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(visitor.Scheme), "https")
}

// --- Auth Brute-Force Rate Limiter ---

type authFailRecord struct {
	failures    int
	windowStart time.Time
	blockedTil  time.Time
	lastSeen    time.Time
}

type authRateLimiter struct {
	mu        sync.Mutex
	entries   map[string]*authFailRecord
	ipEntries map[string]*authFailRecord
	nowFunc   func() time.Time
}

func newAuthRateLimiter() *authRateLimiter {
	return &authRateLimiter{
		entries:   make(map[string]*authFailRecord),
		ipEntries: make(map[string]*authFailRecord),
		nowFunc:   time.Now,
	}
}

func (l *authRateLimiter) now() time.Time {
	if l != nil && l.nowFunc != nil {
		return l.nowFunc()
	}
	return time.Now()
}

func (l *authRateLimiter) allowInMap(m map[string]*authFailRecord, key string, now time.Time) (bool, time.Duration) {
	if key == "" {
		return true, 0
	}
	rec, ok := m[key]
	if !ok {
		return true, 0
	}
	if rec.blockedTil.After(now) {
		return false, rec.blockedTil.Sub(now)
	}
	if now.Sub(rec.windowStart) > authFailWindow && now.Sub(rec.lastSeen) > authFailWindow {
		delete(m, key)
	}
	return true, 0
}

func (l *authRateLimiter) recordFailureInMap(m map[string]*authFailRecord, key string, now time.Time, threshold int) {
	if key == "" {
		return
	}
	if len(m) >= authLimiterMaxHosts {
		for k, v := range m {
			if now.After(v.blockedTil) && now.Sub(v.lastSeen) > authFailWindow {
				delete(m, k)
			}
		}
		if len(m) >= authLimiterMaxHosts {
			// Evict oldest non-blocked entries only so active lockouts are never wiped by key flooding. INVARIANT(§5.14)
			for k, v := range m {
				if !v.blockedTil.After(now) {
					delete(m, k)
					if len(m) < authLimiterMaxHosts*3/4 {
						break
					}
				}
			}
		}
	}
	rec, ok := m[key]
	if !ok || (now.Sub(rec.windowStart) > authFailWindow && now.After(rec.blockedTil)) {
		rec = &authFailRecord{windowStart: now}
		m[key] = rec
	}
	rec.failures++
	rec.lastSeen = now
	if rec.failures >= threshold {
		shift := rec.failures - threshold
		if shift > 4 {
			shift = 4
		}
		blockDur := authBaseBlock << shift
		if blockDur > authMaxBlock {
			blockDur = authMaxBlock
		}
		rec.blockedTil = now.Add(blockDur)
	}
}

// Allow reports whether clientKey may attempt authentication; when false it returns retryAfter.
func (l *authRateLimiter) Allow(clientKey string) (bool, time.Duration) {
	if l == nil || clientKey == "" {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.allowInMap(l.entries, clientKey, now)
}

// AllowAccount enforces both the per-IP backstop (20 failures) and per-(IP, username) limit (5 failures).
func (l *authRateLimiter) AllowAccount(clientIP, username string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if ok, retry := l.allowInMap(l.ipEntries, clientIP, now); !ok {
		return false, retry
	}
	return l.allowInMap(l.entries, authRateLimitKey(clientIP, username), now)
}

// RecordFailure records a failed authentication attempt for clientKey.
func (l *authRateLimiter) RecordFailure(clientKey string) {
	if l == nil || clientKey == "" {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordFailureInMap(l.entries, clientKey, now, authFailThreshold)
}

// RecordAccountFailure increments both the per-(IP, username) counter and the per-IP backstop.
func (l *authRateLimiter) RecordAccountFailure(clientIP, username string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordFailureInMap(l.entries, authRateLimitKey(clientIP, username), now, authFailThreshold)
	l.recordFailureInMap(l.ipEntries, clientIP, now, authFailThreshold*4)
}

// RecordSuccess clears any accumulated failure history for clientKey.
func (l *authRateLimiter) RecordSuccess(clientKey string) {
	if l == nil || clientKey == "" {
		return
	}
	l.mu.Lock()
	delete(l.entries, clientKey)
	l.mu.Unlock()
}

// RecordAccountSuccess clears only the exact (clientIP, username) bucket without resetting other accounts or the IP backstop.
func (l *authRateLimiter) RecordAccountSuccess(clientIP, username string) {
	l.RecordSuccess(authRateLimitKey(clientIP, username))
}

func writeRateLimited(w http.ResponseWriter, retryAfter time.Duration) {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, http.StatusTooManyRequests, "TOO_MANY_REQUESTS",
		fmt.Sprintf("登录失败次数过多，请在 %d 秒后重试。", secs))
}

// --- Security Headers Middleware ---

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if h.Get("X-Content-Type-Options") == "" {
			h.Set("X-Content-Type-Options", "nosniff")
		}
		if h.Get("X-Frame-Options") == "" {
			h.Set("X-Frame-Options", "SAMEORIGIN")
		}
		if h.Get("Referrer-Policy") == "" {
			h.Set("Referrer-Policy", "same-origin")
		}
		next.ServeHTTP(w, r)
	})
}

type defaultCacheControlWriter struct {
	http.ResponseWriter
	cacheControl string
	wroteHeader  bool
}

func (w *defaultCacheControlWriter) applyDefault() {
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", w.cacheControl)
	}
}

func (w *defaultCacheControlWriter) WriteHeader(status int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.applyDefault()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *defaultCacheControlWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.applyDefault()
	}
	return w.ResponseWriter.Write(p)
}

func (w *defaultCacheControlWriter) Flush() {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.applyDefault()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *defaultCacheControlWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func defaultAPICacheControlMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAPIRequestPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		cw := &defaultCacheControlWriter{
			ResponseWriter: w,
			cacheControl:   "private, no-store",
		}
		next.ServeHTTP(cw, r)
		if !cw.wroteHeader {
			cw.applyDefault()
		}
	})
}

// --- Same-Origin CSRF Guard (LAN HTTP & Native Client Safe) ---

func isUnsafeHTTPMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isReadOnlyKomgaSearchPath(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/api/v1/series/list" || r.URL.Path == "/api/v1/books/list"
}

func isAllowedReadOnlySearchContentType(r *http.Request) bool {
	if r == nil {
		return false
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(mediaType), "application/json")
}

// checkSameOriginCSRF blocks cross-origin browser state-changing requests while remaining
// 100% compatible with plain LAN HTTP (where browsers omit Sec-Fetch-Site) and native
// Komga clients (Mihon/Koharia/curl) that do not send browser Origin/Referer headers.
// Only strictly read-only Komga search endpoints (POST /api/v1/series/list and /books/list)
// tolerate a Referer-only host/port mismatch from non-browser JSON clients while still
// rejecting cross-site Sec-Fetch-Site, non-same-origin/null Origin, and simple form Content-Types.
// INVARIANT(§5.14)
func (s *Server) checkSameOriginCSRF(r *http.Request) bool {
	if r == nil || !isUnsafeHTTPMethod(r.Method) {
		return true
	}
	if isReadOnlyKomgaSearchPath(r) {
		return s.checkReadOnlyKomgaSearchCSRF(r)
	}
	return s.checkSameOriginBrowserRequest(r)
}

func (s *Server) checkReadOnlyKomgaSearchCSRF(r *http.Request) bool {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		if !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
			return false
		}
	}
	if !isAllowedReadOnlySearchContentType(r) {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return false
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		return s.matchesRequestOriginHost(r, u.Scheme, u.Host)
	}
	return true
}

// checkSameOriginBrowserRequest validates browser same-origin headers (Sec-Fetch-Site,
// Origin, Referer) without exempting GET, while allowing plain LAN HTTP and native
// clients (such as KMReader/Mihon/curl) that do not send browser fetch metadata. INVARIANT(§5.14)
func (s *Server) checkSameOriginBrowserRequest(r *http.Request) bool {
	if r == nil {
		return true
	}
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		if !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return false
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		return s.matchesRequestOriginHost(r, u.Scheme, u.Host)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		u, err := url.Parse(referer)
		if err != nil || u.Host == "" {
			return false
		}
		return s.matchesRequestOriginHost(r, u.Scheme, u.Host)
	}
	return true
}

func (s *Server) requestScheme(r *http.Request) string {
	if s.isHTTPSRequest(r) {
		return "https"
	}
	return "http"
}

func (s *Server) matchesRequestOriginHost(r *http.Request, originScheme, originHost string) bool {
	if r == nil {
		return false
	}
	reqScheme := s.requestScheme(r)
	if sameHostPort(originScheme, originHost, reqScheme, r.Host) {
		return true
	}
	if s != nil && s.trustedProxies != nil && s.trustedProxies.isTrustedRequest(r) {
		if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
			firstHop, _, _ := strings.Cut(xfh, ",")
			if sameHostPort(originScheme, originHost, reqScheme, firstHop) {
				return true
			}
		}
	}
	return false
}

func sameHostPort(originScheme, originHost, reqScheme, reqHost string) bool {
	normOrigin := normalizeHostPort(originScheme, originHost)
	normReq := normalizeHostPort(reqScheme, reqHost)
	return normOrigin != "" && normOrigin == normReq
}

func normalizeHostPort(scheme, hostPort string) string {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	hostPort = strings.ToLower(strings.TrimSpace(hostPort))
	if hostPort == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		// No explicit port (or bare IPv6 literal).
		host = strings.Trim(hostPort, "[]")
		port = ""
	}
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" {
		return ""
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		host = addr.String()
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func sameSchemeAndHost(rawA, rawB string) bool {
	uA, errA := url.Parse(strings.TrimSpace(rawA))
	uB, errB := url.Parse(strings.TrimSpace(rawB))
	if errA != nil || errB != nil || uA.Host == "" || uB.Host == "" {
		return false
	}
	sA := strings.ToLower(uA.Scheme)
	sB := strings.ToLower(uB.Scheme)
	if sA != sB {
		return false
	}
	normA := normalizeHostPort(sA, uA.Host)
	normB := normalizeHostPort(sB, uB.Host)
	return normA != "" && normA == normB
}
