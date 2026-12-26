// Authenticated loopback-only direct-dial relay for rclone/backend/drive.
// Upstream rclone/fs/fshttp.NewTransportCustom unconditionally falls back to
// http.ProxyFromEnvironment when ci.HTTPProxy == ""; routing direct (useProxy=false)
// rclone calls through this loopback relay isolates ListR/NewFs from host
// HTTP_PROXY/HTTPS_PROXY/RCLONE_HTTP_PROXY variables.
// INVARIANT(§3.4)
package gdrive

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

type directBypassProxy struct {
	proxyURL         string
	expectedAuth     string
	directTargetAddr string
	allowLoopback    bool

	closeCtx    context.Context
	closeCancel context.CancelFunc

	listener  net.Listener
	server    *http.Server
	transport *http.Transport
	dialCtx   func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

func newDirectBypassProxy(parentCtx context.Context, directTargetAddr string, allowLoopback bool) (*directBypassProxy, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if err := parentCtx.Err(); err != nil {
		return nil, err
	}
	var secretBytes [16]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return nil, err
	}
	secret := hex.EncodeToString(secretBytes[:])
	expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("direct:"+secret))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	closeCtx, closeCancel := context.WithCancel(parentCtx)
	baseDialer := &net.Dialer{
		Timeout:   rcloneConnectTimeout,
		KeepAlive: 30 * time.Second,
	}
	safeDial := netguard.MakeSafeDialContext(baseDialer, net.DefaultResolver, allowLoopback)

	p := &directBypassProxy{
		proxyURL:         "http://direct:" + secret + "@" + ln.Addr().String(),
		expectedAuth:     expectedAuth,
		directTargetAddr: strings.TrimSpace(directTargetAddr),
		allowLoopback:    allowLoopback,
		closeCtx:         closeCtx,
		closeCancel:      closeCancel,
		listener:         ln,
		dialCtx:          safeDial,
		conns:            make(map[net.Conn]struct{}),
	}
	p.transport = &http.Transport{
		Proxy:                 nil,
		DialContext:           safeDial,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   rcloneConnectTimeout,
		ResponseHeaderTimeout: rcloneIOTimeout,
	}
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: rcloneConnectTimeout,
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

func (p *directBypassProxy) URL() string {
	if p == nil {
		return ""
	}
	return p.proxyURL
}

func (p *directBypassProxy) registerRelay(c1, c2 net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.conns[c1] = struct{}{}
	p.conns[c2] = struct{}{}
	p.wg.Add(1)
	return true
}

func (p *directBypassProxy) untrackConns(c1, c2 net.Conn) {
	p.mu.Lock()
	delete(p.conns, c1)
	delete(p.conns, c2)
	p.mu.Unlock()
}

func (p *directBypassProxy) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	active := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		active = append(active, c)
	}
	clear(p.conns)
	p.mu.Unlock()

	p.closeCancel()
	_ = p.server.Close()
	for _, c := range active {
		_ = c.Close()
	}
	p.transport.CloseIdleConnections()
	p.wg.Wait()
}

func (p *directBypassProxy) authorized(r *http.Request) bool {
	got := r.Header.Get("Proxy-Authorization")
	return len(got) == len(p.expectedAuth) &&
		subtle.ConstantTimeCompare([]byte(got), []byte(p.expectedAuth)) == 1
}

func (p *directBypassProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="gdrive-direct"`)
		http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *directBypassProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}

	dialCtx, cancel := context.WithTimeout(r.Context(), rcloneConnectTimeout)
	stopParent := context.AfterFunc(p.closeCtx, cancel)
	defer stopParent()
	defer cancel()

	var (
		up  net.Conn
		err error
	)
	if p.directTargetAddr != "" {
		up, err = (&net.Dialer{Timeout: rcloneConnectTimeout, KeepAlive: 30 * time.Second}).
			DialContext(dialCtx, "tcp", p.directTargetAddr)
	} else {
		up, err = p.dialCtx(dialCtx, "tcp", r.Host)
	}
	if err != nil {
		http.Error(w, "direct connect failed", http.StatusBadGateway)
		return
	}

	clientConn, _, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if !p.registerRelay(clientConn, up) {
		_ = clientConn.Close()
		_ = up.Close()
		return
	}

	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		p.untrackConns(clientConn, up)
		_ = clientConn.Close()
		_ = up.Close()
		p.wg.Done()
		return
	}

	var relayWG sync.WaitGroup
	relayWG.Add(2)
	go func() {
		defer relayWG.Done()
		_, _ = io.Copy(up, clientConn)
		_ = up.Close()
	}()
	go func() {
		defer relayWG.Done()
		_, _ = io.Copy(clientConn, up)
		_ = clientConn.Close()
	}()

	go func() {
		defer p.wg.Done()
		relayWG.Wait()
		p.untrackConns(clientConn, up)
		_ = clientConn.Close()
		_ = up.Close()
	}()
}

func (p *directBypassProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	reqCtx, cancel := context.WithCancel(r.Context())
	stopParent := context.AfterFunc(p.closeCtx, cancel)
	defer stopParent()
	defer cancel()

	outReq := r.Clone(reqCtx)
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Del("Proxy-Connection")

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		http.Error(w, "direct forward failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
