package webdav

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func TestWebDAVPropfindAndRange(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "reader" || pass != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			if r.URL.Path == "/dav/" || r.URL.Path == "/dav" {
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat>
  </D:response>
  <D:response>
    <D:href>/dav/%E6%BC%AB%E7%94%BB/</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat>
  </D:response>
</D:multistatus>`))
				return
			}
			if r.URL.Path == "/dav/漫画/" {
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/%E6%BC%AB%E7%94%BB/</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat>
  </D:response>
  <D:response>
    <D:href>/dav/%E6%BC%AB%E7%94%BB/%5BAuthor%5D%20Vol.01%20%231.cbz</D:href>
    <D:propstat>
      <D:status>HTTP/1.1 200 OK</D:status>
      <D:prop>
        <D:resourcetype/>
        <D:getcontentlength>62</D:getcontentlength>
        <D:getetag>"etag-v1"</D:getetag>
        <D:getlastmodified>Wed, 18 Nov 2026 02:00:00 GMT</D:getlastmodified>
      </D:prop>
    </D:propstat>
  </D:response>
</D:multistatus>`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case http.MethodGet:
			if r.URL.Path != "/dav/漫画/[Author] Vol.01 #1.cbz" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.SplitN(rng, "-", 2)
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	mgr := NewManager()
	mgr.allowLoopbackForTest = true
	account := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_test",
			BaseURL:       server.URL + "/dav",
			Username:      "reader",
			RatePerSecond: 100,
		},
		Password: "secret",
	}
	ctx := t.Context()
	if err := mgr.TestConnection(ctx, account); err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	entries, err := mgr.ListDirectory(ctx, account, "/漫画", "/漫画")
	if err != nil {
		t.Fatalf("ListDirectory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "[Author] Vol.01 #1.cbz" || entries[0].ETag != "etag-v1" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	chunk, err := mgr.FetchRange(ctx, account, "/漫画", "[Author] Vol.01 #1.cbz", 10, 19)
	if err != nil {
		t.Fatalf("FetchRange: %v", err)
	}
	if string(chunk) != "abcdefghij" {
		t.Fatalf("chunk=%q, want abcdefghij", string(chunk))
	}
}

func TestWebDAVRetryStatAndRedirect(t *testing.T) {
	payload := []byte("0123456789abcdefghij")
	// Separate target server to verify cross-host redirect strips Authorization while keeping Range.
	cdnServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("Authorization header leaked on cross-host redirect")
		}
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		parts := strings.SplitN(rng, "-", 2)
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		if end >= len(payload) {
			end = len(payload) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer cdnServer.Close()

	var propfindCalls, rangeCalls int
	davServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			propfindCalls++
			if propfindCalls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/vol.cbz</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype/><D:getcontentlength>20</D:getcontentlength></D:prop></D:propstat>
  </D:response>
</D:multistatus>`))
		case http.MethodHead:
			// Simulate server omitting Content-Length on HEAD to force PROPFIND Depth: 0 fallback.
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodGet:
			rangeCalls++
			if rangeCalls == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			http.Redirect(w, r, cdnServer.URL+"/blob", http.StatusFound)
		}
	}))
	defer davServer.Close()

	mgr := NewManager()
	mgr.allowLoopbackForTest = true
	account := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_retry",
			BaseURL:       davServer.URL + "/dav",
			Username:      "reader",
			RatePerSecond: 100,
		},
		Password: "secret",
	}
	ctx := t.Context()

	size, err := mgr.StatFileSize(ctx, account, "/", "vol.cbz")
	if err != nil {
		t.Fatalf("StatFileSize: %v", err)
	}
	if size != 20 || propfindCalls != 2 {
		t.Fatalf("size=%d propfindCalls=%d, want 20 and 2", size, propfindCalls)
	}

	// Request slightly past EOF to also test Content-Range tail short-read tolerance.
	got, err := mgr.FetchRange(ctx, account, "/", "vol.cbz", 15, 25)
	if err != nil {
		t.Fatalf("FetchRange with retry+redirect: %v", err)
	}
	if string(got) != "fghij" || rangeCalls != 2 {
		t.Fatalf("got=%q rangeCalls=%d, want fghij and 2", string(got), rangeCalls)
	}
}

func TestManagerEphemeralTestConnectionDoesNotLeakClientsAndUsesExpandedPool(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response></d:multistatus>`))
	}))
	defer srv.Close()

	mgr := NewManager()
	defer mgr.Close()

	// 1. Ephemeral account (ID == "") must NOT be retained in m.clients.
	ephemeral := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{BaseURL: srv.URL, RatePerSecond: 100},
	}
	if err := mgr.TestConnection(t.Context(), ephemeral); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	mgr.mu.Lock()
	count := len(mgr.clients)
	mgr.mu.Unlock()
	if count != 0 {
		t.Fatalf("ephemeral TestConnection leaked %d entries in m.clients", count)
	}

	// 2. Saved account (ID != "") is pooled with MaxIdleConnsPerHost=16 and cleaned up on RemoveAccount.
	saved := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{ID: "wd_saved", BaseURL: srv.URL, RatePerSecond: 100, UpdatedAt: "v1"},
	}
	if err := mgr.TestConnection(t.Context(), saved); err != nil {
		t.Fatalf("saved TestConnection failed: %v", err)
	}
	mgr.mu.Lock()
	rt := mgr.clients["wd_saved"]
	mgr.mu.Unlock()
	if rt == nil {
		t.Fatal("saved account runtime was not cached")
	}
	var tr *http.Transport
	if provider, ok := rt.http.Transport.(interface{ BaseTransport() *http.Transport }); ok {
		tr = provider.BaseTransport()
	} else if direct, ok := rt.http.Transport.(*http.Transport); ok {
		tr = direct
	}
	if tr == nil || tr.MaxIdleConns < 64 || tr.MaxIdleConnsPerHost != 16 {
		t.Fatalf("unexpected WebDAV transport pool: tr=%v", tr)
	}
	mgr.RemoveAccount("wd_saved")
	mgr.mu.Lock()
	remaining := len(mgr.clients)
	mgr.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("RemoveAccount left %d clients", remaining)
	}
}

func TestWebDAVCanceledContextSuppressesErrorDiagnostic(t *testing.T) {
	prev := diagnostics.Default()
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics.SetDefault(rec)
	t.Cleanup(func() { diagnostics.SetDefault(prev) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer srv.Close()

	mgr := NewManager()
	defer mgr.Close()
	account := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{ID: "wd_cancel", BaseURL: srv.URL, RatePerSecond: 100},
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := mgr.FetchRange(canceledCtx, account, "/", "vol.cbz", 0, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	for _, ev := range rec.Recent(100) {
		if ev.Level == diagnostics.LevelError && ev.Component == "webdav" {
			t.Fatalf("context.Canceled must NOT emit webdav LevelError diagnostic: %+v", ev)
		}
	}
}

func TestWebDAVFetchRangeBlocksCrossOriginSSRFAndTLSLeak(t *testing.T) {
	t.Parallel()

	var secretHits atomic.Int32
	secretSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secretHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("internal-secret"))
	}))
	defer secretSrv.Close()

	var redirectTarget atomic.Value
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.Load().(string), http.StatusFound)
	}))
	defer davSrv.Close()

	mgr := NewManager()
	defer mgr.Close()
	account := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_ssrf",
			BaseURL:       davSrv.URL + "/dav",
			Username:      "reader",
			RatePerSecond: 100,
		},
		Password: "secret",
	}

	// 1. 302 -> http://127.0.0.1:<secret_port>/ MUST be blocked with ErrSSRFBlocked and 0 hits.
	redirectTarget.Store(secretSrv.URL + "/secret")
	if _, err := mgr.FetchRange(t.Context(), account, "/", "book.cbz", 0, 15); !errors.Is(err, netguard.ErrSSRFBlocked) {
		t.Fatalf("302->127.0.0.1 err = %v, want netguard.ErrSSRFBlocked", err)
	}
	if hits := secretHits.Load(); hits != 0 {
		t.Fatalf("secret loopback port received %d hits, want 0", hits)
	}

	// 2. 302 -> http://169.254.169.254/ MUST be blocked with ErrSSRFBlocked.
	redirectTarget.Store("http://169.254.169.254/latest/meta-data/")
	if _, err := mgr.FetchRange(t.Context(), account, "/", "book.cbz", 0, 15); !errors.Is(err, netguard.ErrSSRFBlocked) {
		t.Fatalf("302->169.254.169.254 err = %v, want netguard.ErrSSRFBlocked", err)
	}

	// 3. InsecureTLS=true applies ONLY to pinned same-origin WebDAV, NEVER off-origin HTTPS CDN redirects.
	var offOriginTLSHits atomic.Int32
	offOriginTLSSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		offOriginTLSHits.Add(1)
		w.Header().Set("Content-Range", "bytes 0-3/4")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("leak"))
	}))
	defer offOriginTLSSrv.Close()

	originTLSSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response></d:multistatus>`))
		case http.MethodGet:
			if r.URL.Path == "/dav/same.cbz" {
				w.Header().Set("Content-Range", "bytes 0-3/4")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("good"))
				return
			}
			http.Redirect(w, r, offOriginTLSSrv.URL+"/cdn.cbz", http.StatusFound)
		}
	}))
	defer originTLSSrv.Close()

	tlsMgr := NewManager()
	tlsMgr.allowLoopbackForTest = true // allow reaching off-origin loopback to specifically exercise TLS verification
	defer tlsMgr.Close()

	tlsAcct := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_tls",
			BaseURL:       originTLSSrv.URL + "/dav",
			InsecureTLS:   true,
			RatePerSecond: 100,
		},
	}
	// Same-origin self-signed HTTPS works when InsecureTLS=true.
	got, err := tlsMgr.FetchRange(t.Context(), tlsAcct, "/", "same.cbz", 0, 3)
	if err != nil || string(got) != "good" {
		t.Fatalf("same-origin self-signed FetchRange = (%q, %v), want (\"good\", nil)", string(got), err)
	}
	// Off-origin self-signed HTTPS redirect MUST fail certificate verification.
	if _, err := tlsMgr.FetchRange(t.Context(), tlsAcct, "/", "redirect.cbz", 0, 3); err == nil {
		t.Fatal("expected off-origin self-signed HTTPS redirect to fail TLS verification")
	} else if !strings.Contains(strings.ToLower(err.Error()), "x509:") && !strings.Contains(strings.ToLower(err.Error()), "tls:") {
		t.Fatalf("expected TLS/x509 certificate error on off-origin HTTPS redirect, got %v", err)
	}
	if hits := offOriginTLSHits.Load(); hits != 0 {
		t.Fatalf("off-origin self-signed TLS server was hit %d times, want 0", hits)
	}
}

func TestParseWebDAVTimeSingleDigitAndZeroFallback(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"", "   ", "not-a-valid-date", "2026-99-99"} {
		if got := parseWebDAVTime(raw); !got.IsZero() {
			t.Errorf("parseWebDAVTime(%q) = %v, want zero time.Time{}", raw, got)
		}
	}

	want := time.Date(2006, time.January, 2, 15, 4, 5, 0, time.UTC)
	for _, raw := range []string{
		"Mon, 02 Jan 2006 15:04:05 GMT",
		"Mon, 2 Jan 2006 15:04:05 GMT",
		"Mon, 2 Jan 2006 15:04:05 UTC",
		"Mon, 2 Jan 2006 15:04:05 +0000",
		"Mon,  2 Jan 2006 15:04:05 GMT",
		"Mon,  2 Jan 2006 15:04:05 +0000",
		"2006-01-02T15:04:05Z",
	} {
		got := parseWebDAVTime(raw)
		if !got.Equal(want) {
			t.Errorf("parseWebDAVTime(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestWebDAVFetchRangeContentRangeValidationAndOverflowGuard(t *testing.T) {
	t.Parallel()

	var serverHits atomic.Int32
	var respHeader atomic.Value
	var respBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		serverHits.Add(1)
		if hdr, ok := respHeader.Load().(string); ok && hdr != "" {
			w.Header().Set("Content-Range", hdr)
		}
		w.WriteHeader(http.StatusPartialContent)
		if body, ok := respBody.Load().(string); ok {
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()

	mgr := NewManager()
	defer mgr.Close()
	acct := database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_cr",
			BaseURL:       srv.URL + "/dav",
			RatePerSecond: 100,
		},
	}

	// 1. Overflow bounds MUST fail before issuing any HTTP request.
	for _, tc := range []struct{ start, end int64 }{
		{0, math.MaxInt64},
		{0, math.MaxInt64 - 1},
		{1, math.MaxInt64},
		{-1, 10},
		{10, 5},
	} {
		if _, err := mgr.FetchRange(t.Context(), acct, "/", "vol.cbz", tc.start, tc.end); err == nil {
			t.Errorf("FetchRange(%d, %d) expected invalid range error, got nil", tc.start, tc.end)
		}
	}
	if hits := serverHits.Load(); hits != 0 {
		t.Fatalf("overflow/invalid bounds sent %d HTTP requests, want 0", hits)
	}

	// 2. Malformed or mismatched 206 Content-Range headers MUST be rejected.
	badCases := []struct {
		name   string
		header string
		body   string
	}{
		{"missing_header", "", "0123456789"},
		{"garbage_header", "items 10-19/100", "0123456789"},
		{"shifted_start", "bytes 0-9/100", "0123456789"},
		{"inverted_range", "bytes 19-10/100", "0123456789"},
		{"exceeds_req_end", "bytes 10-25/100", "0123456789012345"},
		{"end_ge_total", "bytes 10-19/15", "0123456789"},
		{"midfile_short_range", "bytes 10-14/100", "01234"},
		{"body_shorter_than_cr", "bytes 10-19/100", "01234"},
		{"body_longer_than_cr", "bytes 10-19/100", "0123456789X"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			respHeader.Store(tc.header)
			respBody.Store(tc.body)
			if _, err := mgr.FetchRange(t.Context(), acct, "/", "vol.cbz", 10, 19); err == nil {
				t.Fatalf("expected error for Content-Range %q body %q, got nil", tc.header, tc.body)
			}
		})
	}

	// 3. Valid unknown-total "*" and exact/tail Content-Range succeed.
	respHeader.Store("bytes 10-19/*")
	respBody.Store("abcdefghij")
	got, err := mgr.FetchRange(t.Context(), acct, "/", "vol.cbz", 10, 19)
	if err != nil || string(got) != "abcdefghij" {
		t.Fatalf("valid wildcard Content-Range = (%q, %v), want (\"abcdefghij\", nil)", string(got), err)
	}
}
