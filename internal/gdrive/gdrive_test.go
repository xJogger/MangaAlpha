package gdrive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"golang.org/x/text/unicode/norm"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestParseAndValidateTokenJSON(t *testing.T) {
	wrapped := "Paste the following into your remote machine --->\n" +
		`{"access_token":"ya29.test-access","token_type":"Bearer","refresh_token":"1//test-refresh","expiry":"2030-01-01T00:00:00Z"}` +
		"\n<---End paste"
	tok, canonical, err := ParseAndValidateTokenJSON(wrapped)
	if err != nil {
		t.Fatalf("ParseAndValidateTokenJSON: %v", err)
	}
	if tok.AccessToken != "ya29.test-access" || tok.RefreshToken != "1//test-refresh" {
		t.Fatalf("unexpected token: %+v", tok)
	}
	if !strings.Contains(canonical, `"token_type":"Bearer"`) {
		t.Fatalf("unexpected canonical JSON: %s", canonical)
	}

	// Malformed input must not echo secret payloads in error message.
	_, _, err = ParseAndValidateTokenJSON(`{"access_token": 123, "secret":"TOPSECRET_VALUE"}`)
	if err == nil {
		t.Fatal("expected error for malformed token JSON")
	}
	if strings.Contains(err.Error(), "TOPSECRET_VALUE") {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestDualChannelLimiter_HighPriorityPreemptsLow(t *testing.T) {
	lim := NewDualChannelLimiter(10)
	// Drain initial burst so WaitHigh holds the highWaiters flag briefly.
	for i := 0; i < 12; i++ {
		if err := lim.WaitLow(context.Background()); err != nil {
			t.Fatalf("drain WaitLow: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var order []string
	var mu sync.Mutex
	record := func(tag string) {
		mu.Lock()
		order = append(order, tag)
		mu.Unlock()
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.WaitHigh(ctx); err != nil {
			t.Errorf("WaitHigh: %v", err)
			return
		}
		record("high")
	}()
	// Wait until WaitHigh is actively registered.
	deadline := time.Now().Add(time.Second)
	for lim.HighWaiters() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.WaitLow(ctx); err != nil {
			t.Errorf("WaitLow: %v", err)
			return
		}
		record("low")
	}()
	wg.Wait()

	if len(order) != 2 || order[0] != "high" {
		t.Fatalf("expected high priority before low, got %v", order)
	}
}

// startConnectProxy creates a local HTTP CONNECT tunnel forwarding HTTPS targets
// (such as www.googleapis.com:443) to targetAddr so rclone/backend/drive ListR can be
// tested offline against an httptest.NewTLSServer without modifying global transports.
func startConnectProxy(t *testing.T, targetAddr string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		up, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(up, clientConn)
			_ = up.Close()
		}()
		go func() {
			_, _ = io.Copy(clientConn, up)
			_ = clientConn.Close()
		}()
	}))
}

func TestManager_ListRecursive_Shortcut_SkipGDocs_RangeAnd401SingleflightRefresh(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer store.Close()

	var (
		refreshCalls atomic.Int32
		mediaCalls   atomic.Int32
		gotRKHeader  atomic.Value
	)
	gotRKHeader.Store("")
	filePayload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ-GDRIVE-PAYLOAD")
	nfdSeriesName := norm.NFD.String("がっこうぐらし")

	apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// OAuth token refresh endpoint
		if strings.HasSuffix(r.URL.Path, "/token") {
			refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "fresh-access-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
			return
		}
		auth := r.Header.Get("Authorization")
		if auth != "Bearer fresh-access-token" && auth != "Bearer initial-valid-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"invalid token"}}`))
			return
		}

		// /about metadata probe
		if strings.HasSuffix(r.URL.Path, "/about") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user":{"emailAddress":"tester@example.invalid"}}`))
			return
		}

		// /files/{id} (either metadata get or alt=media download)
		if strings.Contains(r.URL.Path, "/files/") {
			idPart := r.URL.Path[strings.LastIndex(r.URL.Path, "/files/")+len("/files/"):]
			if r.URL.Query().Get("alt") == "media" {
				mediaCalls.Add(1)
				if auth != "Bearer fresh-access-token" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				gotRKHeader.Store(r.Header.Get("X-Goog-Drive-Resource-Keys"))
				var start, end int64
				if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
					_, _ = fmt.Sscanf(rng, "bytes=%d-%d", &start, &end)
				}
				if end >= int64(len(filePayload)) {
					end = int64(len(filePayload)) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(filePayload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(filePayload[start : end+1])
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch idPart {
			case "root":
				_, _ = w.Write([]byte(`{"id":"root-folder-id","name":"My Drive","mimeType":"application/vnd.google-apps.folder"}`))
			case "real-target-file":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":           "real-target-file",
					"name":         "Vol01.cbz",
					"mimeType":     "application/zip",
					"size":         fmt.Sprintf("%d", len(filePayload)),
					"md5Checksum":  "d41d8cd98f00b204e9800998ecf8427e",
					"modifiedTime": "2026-06-01T12:00:00Z",
					"resourceKey":  "rk-secret-123",
				})
			default:
				http.NotFound(w, r)
			}
			return
		}

		// /files list
		if strings.HasSuffix(r.URL.Path, "/files") {
			q := r.URL.Query().Get("q")
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(q, "'root-folder-id' in parents") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						{
							"id":           "series-dir-1",
							"name":         nfdSeriesName,
							"mimeType":     "application/vnd.google-apps.folder",
							"parents":      []string{"root-folder-id"},
							"modifiedTime": "2026-06-01T12:00:00Z",
						},
					},
				})
				return
			}
			if strings.Contains(q, "'series-dir-1' in parents") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						// Shortcut pointing to real-target-file
						{
							"id":           "shortcut-item-99",
							"name":         "Vol01.cbz",
							"mimeType":     "application/vnd.google-apps.shortcut",
							"parents":      []string{"series-dir-1"},
							"modifiedTime": "2026-06-01T12:00:00Z",
							"shortcutDetails": map[string]any{
								"targetId":       "real-target-file",
								"targetMimeType": "application/zip",
							},
						},
						// Native Google Doc (must be skipped by skip_gdocs="true")
						{
							"id":           "gdoc-ignore",
							"name":         "Notes",
							"mimeType":     "application/vnd.google-apps.document",
							"parents":      []string{"series-dir-1"},
							"modifiedTime": "2026-06-01T12:00:00Z",
						},
					},
				})
				return
			}
			_, _ = w.Write([]byte(`{"files":[]}`))
			return
		}
		http.NotFound(w, r)
	})

	tlsSrv := httptest.NewTLSServer(apiHandler)
	defer tlsSrv.Close()
	httpSrv := httptest.NewServer(apiHandler)
	defer httpSrv.Close()
	proxySrv := startConnectProxy(t, tlsSrv.Listener.Addr().String())
	defer proxySrv.Close()

	acct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name:          "Mock GD",
			AuthMode:      database.GDriveAuthModeOAuth,
			ClientID:      "mock-client-id",
			RatePerSecond: 50,
			UseProxy:      true,
		},
		ClientSecret: "mock-client-secret",
		TokenJSON:    `{"access_token":"initial-valid-token","token_type":"Bearer","refresh_token":"mock-refresh","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount: %v", err)
	}

	mgr := NewManager(store, WithEndpointsForTest(
		httpSrv.URL+"/drive/v3",
		httpSrv.URL+"/oauth2/auth",
		httpSrv.URL+"/oauth2/v4/token",
		proxySrv.URL,
		true,
	))
	defer mgr.Close()

	// 1. Bare drive.Fs ListR scan: must dereference shortcut -> real-target-file,
	// normalize NFD -> NFC, skip Google Docs, and make ZERO alt=media calls.
	var entries []Entry
	if err := mgr.ListRecursive(ctx, acct.ID, "/", "", func(e Entry) error {
		entries = append(entries, e)
		return nil
	}); err != nil {
		t.Fatalf("ListRecursive: %v", err)
	}
	if mediaCalls.Load() != 0 {
		t.Fatalf("ListRecursive triggered %d alt=media calls (must be 0)", mediaCalls.Load())
	}
	var foundFile *Entry
	for i := range entries {
		if entries[i].Name == "Notes" {
			t.Fatalf("skip_gdocs failed: Google Doc leaked into entries: %+v", entries[i])
		}
		if !entries[i].IsDir {
			e := entries[i]
			foundFile = &e
		}
	}
	if foundFile == nil {
		t.Fatalf("expected dereferenced shortcut file, got entries=%+v", entries)
	}
	if foundFile.FileID != "real-target-file" {
		t.Fatalf("expected dereferenced FileID=real-target-file, got %q", foundFile.FileID)
	}
	wantRel := norm.NFC.String("がっこうぐらし/Vol01.cbz")
	if foundFile.RelPath != wantRel || !norm.NFC.IsNormalString(foundFile.RelPath) {
		t.Fatalf("expected NFC RelPath=%q, got %q", wantRel, foundFile.RelPath)
	}
	wantRaw := nfdSeriesName + "/Vol01.cbz"
	if foundFile.RawRelPath != wantRaw {
		t.Fatalf("expected un-normalized RawRelPath=%q, got %q", wantRaw, foundFile.RawRelPath)
	}

	// 2. Concurrent OpenRawRangeByFileID with expired/revoked access token triggers 401 ->
	// singleflight ForceRefresh (exactly 1 refresh HTTP call), persists fresh token to SQLite,
	// and attaches X-Goog-Drive-Resource-Keys.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chunk, rerr := mgr.OpenRawRangeByFileID(ctx, acct.ID, "real-target-file", "rk-secret-123", 10, 25, true)
			if rerr != nil {
				t.Errorf("OpenRawRangeByFileID: %v", rerr)
				return
			}
			want := string(filePayload[10:26])
			if string(chunk) != want {
				t.Errorf("chunk=%q want=%q", string(chunk), want)
			}
		}()
	}
	wg.Wait()

	if refreshCalls.Load() != 1 {
		t.Fatalf("expected singleflight refreshCalls=1, got %d", refreshCalls.Load())
	}
	if gotRKHeader.Load().(string) != "real-target-file/rk-secret-123" {
		t.Fatalf("unexpected X-Goog-Drive-Resource-Keys header: %q", gotRKHeader.Load().(string))
	}
	sec, err := store.GDriveAccountSecret(ctx, acct.ID)
	if err != nil || !strings.Contains(sec.TokenJSON, "fresh-access-token") {
		t.Fatalf("expected refreshed token persisted in SQLite, got %+v err=%v", sec, err)
	}

	// 3. StatFileSize metadata calibration call returns exact rawSize and resourceKey.
	rawSize, rk, err := mgr.StatFileSize(ctx, acct.ID, "real-target-file", "")
	if err != nil {
		t.Fatalf("StatFileSize: %v", err)
	}
	if rawSize != int64(len(filePayload)) || rk != "rk-secret-123" {
		t.Fatalf("StatFileSize=(%d, %q) want=(%d, %q)", rawSize, rk, len(filePayload), "rk-secret-123")
	}

	// 4. Concurrent TestConnection calls on a persisted expired account must reuse TokenStore
	// singleflight (exactly 1 refresh HTTP request, never racing refresh_token).
	expiredToken := `{"access_token":"expired-token","token_type":"Bearer","refresh_token":"mock-refresh","expiry":"2020-01-01T00:00:00Z"}`
	if err := store.UpdateGDriveAccountToken(ctx, acct.ID, expiredToken, ""); err != nil {
		t.Fatalf("UpdateGDriveAccountToken(expired): %v", err)
	}
	mgr.InvalidateAccount(acct.ID)
	storedExpired, err := store.GDriveAccountSecret(ctx, acct.ID)
	if err != nil {
		t.Fatalf("GDriveAccountSecret: %v", err)
	}
	refreshBefore := refreshCalls.Load()
	var testWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		testWG.Add(1)
		go func() {
			defer testWG.Done()
			email, terr := mgr.TestConnection(ctx, storedExpired)
			if terr != nil {
				t.Errorf("TestConnection: %v", terr)
				return
			}
			if email != "tester@example.invalid" {
				t.Errorf("TestConnection email=%q want tester@example.invalid", email)
			}
		}()
	}
	testWG.Wait()
	if got := refreshCalls.Load() - refreshBefore; got != 1 {
		t.Fatalf("expected TestConnection singleflight refresh count=1, got %d", got)
	}
}

// startCountingProxy handles both HTTPS CONNECT tunneling (for rclone/backend/drive)
// and plain HTTP forward proxy requests (for netguard API/Range/OAuth calls) while
// counting hits separately.
func startCountingProxy(t *testing.T, tlsTargetAddr string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var (
		connectHits atomic.Int32
		httpHits    atomic.Int32
	)
	forwardTransport := &http.Transport{Proxy: nil}
	t.Cleanup(forwardTransport.CloseIdleConnections)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connectHits.Add(1)
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			up, err := net.DialTimeout("tcp", tlsTargetAddr, 5*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			clientConn, _, err := hj.Hijack()
			if err != nil {
				_ = up.Close()
				return
			}
			_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			go func() {
				_, _ = io.Copy(up, clientConn)
				_ = up.Close()
			}()
			go func() {
				_, _ = io.Copy(clientConn, up)
				_ = clientConn.Close()
			}()
			return
		}

		httpHits.Add(1)
		outReq := r.Clone(r.Context())
		outReq.RequestURI = ""
		resp, err := forwardTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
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
	}))
	t.Cleanup(srv.Close)
	return srv, &connectHits, &httpHits
}

func TestManager_PerAccountUseProxySplitAndDynamicToggle(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd-proxy-split.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer store.Close()

	filePayload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ-PROXY-SPLIT")
	var rejectToken atomic.Value
	rejectToken.Store("")

	apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/token") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "refreshed-tok",
				"refresh_token": "mock-refresh",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
			return
		}
		auth := r.Header.Get("Authorization")
		if rej := rejectToken.Load().(string); rej != "" && auth == "Bearer "+rej {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"expired"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/about") {
			_, _ = w.Write([]byte(`{"user":{"emailAddress":"proxy-split@example.invalid"}}`))
			return
		}
		if strings.Contains(r.URL.Path, "/files/") {
			idPart := r.URL.Path[strings.LastIndex(r.URL.Path, "/files/")+len("/files/"):]
			if r.URL.Query().Get("alt") == "media" {
				var start, end int64
				if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
					_, _ = fmt.Sscanf(rng, "bytes=%d-%d", &start, &end)
				}
				if end >= int64(len(filePayload)) {
					end = int64(len(filePayload)) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(filePayload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(filePayload[start : end+1])
				return
			}
			if idPart == "root" {
				_, _ = w.Write([]byte(`{"id":"root-id","name":"My Drive","mimeType":"application/vnd.google-apps.folder"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           idPart,
				"name":         "Vol01.cbz",
				"mimeType":     "application/zip",
				"size":         fmt.Sprintf("%d", len(filePayload)),
				"modifiedTime": "2026-06-01T12:00:00Z",
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/files") {
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "'root-id' in parents") || strings.Contains(q, "'root' in parents") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						{
							"id":           "folder-1",
							"name":         "Comics",
							"mimeType":     "application/vnd.google-apps.folder",
							"parents":      []string{"root-id"},
							"modifiedTime": "2026-06-01T12:00:00Z",
						},
					},
				})
				return
			}
			if strings.Contains(q, "'folder-1' in parents") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"files": []map[string]any{
						{
							"id":           "file-1",
							"name":         "Vol01.cbz",
							"mimeType":     "application/zip",
							"size":         fmt.Sprintf("%d", len(filePayload)),
							"parents":      []string{"folder-1"},
							"modifiedTime": "2026-06-01T12:00:00Z",
						},
					},
				})
				return
			}
			_, _ = w.Write([]byte(`{"files":[]}`))
			return
		}
		http.NotFound(w, r)
	})

	tlsSrv := httptest.NewTLSServer(apiHandler)
	defer tlsSrv.Close()
	httpSrv := httptest.NewServer(apiHandler)
	defer httpSrv.Close()

	proxy1, connectHits1, httpHits1 := startCountingProxy(t, tlsSrv.Listener.Addr().String())
	proxy2, connectHits2, httpHits2 := startCountingProxy(t, tlsSrv.Listener.Addr().String())

	var activeProxy atomic.Value
	activeProxy.Store(proxy1.URL)

	mgr := NewManager(
		store,
		WithProxyURLProvider(func() string { return activeProxy.Load().(string) }),
		WithEndpointsForTest(
			httpSrv.URL+"/drive/v3",
			httpSrv.URL+"/oauth2/auth",
			httpSrv.URL+"/oauth2/v4/token",
			"",
			true,
		),
	)
	defer mgr.Close()

	acctProxied, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name:          "Proxied GD",
			AuthMode:      database.GDriveAuthModeOAuth,
			ClientID:      "cid-proxied",
			RatePerSecond: 50,
			UseProxy:      true,
		},
		ClientSecret: "sec-proxied",
		TokenJSON:    `{"access_token":"proxied-tok-1","token_type":"Bearer","refresh_token":"mock-refresh","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount proxied: %v", err)
	}

	acctDirect, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name:          "Direct GD",
			AuthMode:      database.GDriveAuthModeOAuth,
			ClientID:      "cid-direct",
			RatePerSecond: 50,
			UseProxy:      false,
		},
		ClientSecret: "sec-direct",
		TokenJSON:    `{"access_token":"direct-tok-1","token_type":"Bearer","refresh_token":"mock-refresh","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount direct: %v", err)
	}

	// 1. Proxied account (UseProxy=true) MUST route 100% of paths through proxy1.
	var proxiedEntries []Entry
	if err := mgr.ListRecursive(ctx, acctProxied.ID, "/", "", func(e Entry) error {
		proxiedEntries = append(proxiedEntries, e)
		return nil
	}); err != nil {
		t.Fatalf("proxied ListRecursive: %v", err)
	}
	if len(proxiedEntries) == 0 || connectHits1.Load() == 0 {
		t.Fatalf("expected proxied ListRecursive via proxy1: entries=%d connectHits1=%d", len(proxiedEntries), connectHits1.Load())
	}
	mgr.fsMu.Lock()
	fs1 := mgr.fsCache[acctProxied.ID+"||"]
	mgr.fsMu.Unlock()
	if fs1 == nil || !strings.Contains(fs1.sig, "true|"+proxy1.URL) {
		t.Fatalf("expected lazyDriveFs sig to include useProxy=true and proxy1 URL, got %+v", fs1)
	}

	hBefore := httpHits1.Load()
	chunk, err := mgr.OpenRawRangeByFileID(ctx, acctProxied.ID, "file-1", "", 0, 9, true)
	if err != nil || string(chunk) != string(filePayload[:10]) {
		t.Fatalf("proxied OpenRawRangeByFileID: chunk=%q err=%v", string(chunk), err)
	}
	if httpHits1.Load() <= hBefore {
		t.Fatalf("proxied OpenRawRangeByFileID bypassed proxy1")
	}

	hBefore = httpHits1.Load()
	if sz, _, err := mgr.StatFileSize(ctx, acctProxied.ID, "file-1", ""); err != nil || sz != int64(len(filePayload)) {
		t.Fatalf("proxied StatFileSize: sz=%d err=%v", sz, err)
	}
	if httpHits1.Load() <= hBefore {
		t.Fatalf("proxied StatFileSize bypassed proxy1")
	}

	hBefore = httpHits1.Load()
	if _, folders, err := mgr.ListFolders(ctx, acctProxied.ID, "root"); err != nil || len(folders) == 0 {
		t.Fatalf("proxied ListFolders: len=%d err=%v", len(folders), err)
	}
	if httpHits1.Load() <= hBefore {
		t.Fatalf("proxied ListFolders bypassed proxy1")
	}

	hBefore = httpHits1.Load()
	if tok, _, err := mgr.ExchangeAuthCode(ctx, "cid-proxied", "sec-proxied", "http://example.test/cb", "code1", true); err != nil || tok.AccessToken == "" {
		t.Fatalf("proxied ExchangeAuthCode: err=%v", err)
	}
	if httpHits1.Load() <= hBefore {
		t.Fatalf("proxied ExchangeAuthCode bypassed proxy1")
	}

	hBefore = httpHits1.Load()
	if email, err := mgr.ProbeUserEmail(ctx, "refreshed-tok", true); err != nil || email == "" {
		t.Fatalf("proxied ProbeUserEmail: email=%q err=%v", email, err)
	}
	if httpHits1.Load() <= hBefore {
		t.Fatalf("proxied ProbeUserEmail bypassed proxy1")
	}

	// 401 -> TokenStore.ForceRefresh on proxied account MUST route refresh through proxy1.
	rejectToken.Store("proxied-tok-1")
	hBefore = httpHits1.Load()
	if _, err := mgr.OpenRawRangeByFileID(ctx, acctProxied.ID, "file-1", "", 0, 4, true); err != nil {
		t.Fatalf("proxied 401 refresh range read: %v", err)
	}
	// Expect at least 3 proxied HTTP calls: initial 401 + /token refresh + retry 206.
	if got := httpHits1.Load() - hBefore; got < 3 {
		t.Fatalf("expected >= 3 proxied HTTP calls on 401 refresh, got %d", got)
	}
	rejectToken.Store("")

	// 2. Direct account (UseProxy=false) on the SAME Manager MUST have ZERO proxy hits on all paths.
	connectSnap := connectHits1.Load()
	httpSnap := httpHits1.Load()

	if chunk, err := mgr.OpenRawRangeByFileID(ctx, acctDirect.ID, "file-1", "", 10, 19, true); err != nil || string(chunk) != string(filePayload[10:20]) {
		t.Fatalf("direct OpenRawRangeByFileID: chunk=%q err=%v", string(chunk), err)
	}
	if sz, _, err := mgr.StatFileSize(ctx, acctDirect.ID, "file-1", ""); err != nil || sz != int64(len(filePayload)) {
		t.Fatalf("direct StatFileSize: sz=%d err=%v", sz, err)
	}
	if _, folders, err := mgr.ListFolders(ctx, acctDirect.ID, "root"); err != nil || len(folders) == 0 {
		t.Fatalf("direct ListFolders: len=%d err=%v", len(folders), err)
	}
	if tok, _, err := mgr.ExchangeAuthCode(ctx, "cid-direct", "sec-direct", "http://example.test/cb", "code2", false); err != nil || tok.AccessToken == "" {
		t.Fatalf("direct ExchangeAuthCode: err=%v", err)
	}
	if email, err := mgr.ProbeUserEmail(ctx, "refreshed-tok", false); err != nil || email == "" {
		t.Fatalf("direct ProbeUserEmail: email=%q err=%v", email, err)
	}
	directSec, err := store.GDriveAccountSecret(ctx, acctDirect.ID)
	if err != nil {
		t.Fatalf("GDriveAccountSecret(direct): %v", err)
	}
	if email, err := mgr.TestConnection(ctx, directSec); err != nil || email == "" {
		t.Fatalf("direct TestConnection: email=%q err=%v", email, err)
	}
	// Unsaved TestConnection override: persisted acctProxied (UseProxy=true) tested with UseProxy=false MUST go direct.
	proxiedSecOverride, err := store.GDriveAccountSecret(ctx, acctProxied.ID)
	if err != nil {
		t.Fatalf("GDriveAccountSecret(proxied): %v", err)
	}
	proxiedSecOverride.UseProxy = false
	proxiedSecOverride.TokenJSON = `{"access_token":"expired","token_type":"Bearer","refresh_token":"mock-refresh","expiry":"2020-01-01T00:00:00Z"}`
	if email, err := mgr.TestConnection(ctx, proxiedSecOverride); err != nil || email == "" {
		t.Fatalf("override direct TestConnection: email=%q err=%v", email, err)
	}
	// 401 -> TokenStore.ForceRefresh on direct account MUST stay direct (0 proxy hits).
	rejectToken.Store("direct-tok-1")
	if _, err := mgr.OpenRawRangeByFileID(ctx, acctDirect.ID, "file-1", "", 0, 4, true); err != nil {
		t.Fatalf("direct 401 refresh range read: %v", err)
	}
	rejectToken.Store("")

	if fsCfg := fs.GetConfig(mgr.rcloneContext(ctx, false)); fsCfg.HTTPProxy == "" ||
		fsCfg.HTTPProxy == proxy1.URL || !strings.Contains(fsCfg.HTTPProxy, "@127.0.0.1:") {
		t.Fatalf("expected loopback direct-bypass relay in rclone HTTPProxy when useProxy=false, got %q", fsCfg.HTTPProxy)
	}
	if connectHits1.Load() != connectSnap || httpHits1.Load() != httpSnap {
		t.Fatalf("direct account leaked requests to proxy1: connect %d->%d http %d->%d",
			connectSnap, connectHits1.Load(), httpSnap, httpHits1.Load())
	}

	// Verify effectiveProxy(false) returns "" even when rcloneTestProxy AND proxyURLProvider are both set.
	mgrWithTestProxy := NewManager(
		store,
		WithProxyURLProvider(func() string { return proxy1.URL }),
		WithEndpointsForTest(httpSrv.URL+"/drive/v3", httpSrv.URL+"/oauth2/auth", httpSrv.URL+"/oauth2/v4/token", proxy2.URL, true),
	)
	defer mgrWithTestProxy.Close()
	if got := mgrWithTestProxy.effectiveProxy(false); got != "" {
		t.Fatalf("effectiveProxy(false) must be empty even with rcloneTestProxy set, got %q", got)
	}
	if got := mgrWithTestProxy.effectiveProxy(true); got != proxy2.URL {
		t.Fatalf("effectiveProxy(true) expected rcloneTestProxy %q, got %q", proxy2.URL, got)
	}
	if fsCfg := fs.GetConfig(mgrWithTestProxy.rcloneContext(ctx, false)); fsCfg.HTTPProxy == "" ||
		fsCfg.HTTPProxy == proxy1.URL || fsCfg.HTTPProxy == proxy2.URL || !strings.Contains(fsCfg.HTTPProxy, "@127.0.0.1:") {
		t.Fatalf("rcloneContext(false) must use loopback direct relay instead of rcloneTestProxy/proxy1, got %q", fsCfg.HTTPProxy)
	}

	// 3. Dynamic toggle on the same account: true -> false -> true (with proxy1 -> proxy2)
	// immediately switches Range reads and invalidates/rebuilds lazyDriveFs.
	if _, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID:            acctProxied.ID,
			Name:          acctProxied.Name,
			AuthMode:      acctProxied.AuthMode,
			ClientID:      acctProxied.ClientID,
			RatePerSecond: acctProxied.RatePerSecond,
			UseProxy:      false,
		},
	}, true); err != nil {
		t.Fatalf("toggle acctProxied -> false: %v", err)
	}
	httpSnap = httpHits1.Load()
	if chunk, err := mgr.OpenRawRangeByFileID(ctx, acctProxied.ID, "file-1", "", 0, 7, true); err != nil || string(chunk) != string(filePayload[:8]) {
		t.Fatalf("post-toggle-false Range read: chunk=%q err=%v", string(chunk), err)
	}
	if httpHits1.Load() != httpSnap {
		t.Fatalf("toggled-off account still hit proxy1: %d -> %d", httpSnap, httpHits1.Load())
	}

	// Switch global proxy to proxy2 and re-enable UseProxy=true -> lazyDriveFs & Range read MUST rebuild and hit proxy2.
	activeProxy.Store(proxy2.URL)
	if _, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID:            acctProxied.ID,
			Name:          acctProxied.Name,
			AuthMode:      acctProxied.AuthMode,
			ClientID:      acctProxied.ClientID,
			RatePerSecond: acctProxied.RatePerSecond,
			UseProxy:      true,
		},
	}, true); err != nil {
		t.Fatalf("toggle acctProxied -> true: %v", err)
	}
	connectSnap1 := connectHits1.Load()
	httpSnap1 := httpHits1.Load()
	if err := mgr.ListRecursive(ctx, acctProxied.ID, "/", "", func(e Entry) error { return nil }); err != nil {
		t.Fatalf("post-toggle-true ListRecursive: %v", err)
	}
	if connectHits2.Load() == 0 || connectHits1.Load() != connectSnap1 {
		t.Fatalf("expected ListRecursive to rebuild onto proxy2: p1=%d->%d p2=%d", connectSnap1, connectHits1.Load(), connectHits2.Load())
	}
	mgr.fsMu.Lock()
	fs2 := mgr.fsCache[acctProxied.ID+"||"]
	mgr.fsMu.Unlock()
	if fs2 == nil || fs2 == fs1 || !strings.Contains(fs2.sig, "true|"+proxy2.URL) {
		t.Fatalf("expected lazyDriveFs rebuilt with new proxy2 sig, got fs2=%+v (same=%v)", fs2, fs2 == fs1)
	}
	if _, err := mgr.OpenRawRangeByFileID(ctx, acctProxied.ID, "file-1", "", 0, 7, true); err != nil {
		t.Fatalf("post-toggle-true Range read: %v", err)
	}
	if httpHits2.Load() == 0 || httpHits1.Load() != httpSnap1 {
		t.Fatalf("expected Range read via proxy2: p1=%d->%d p2=%d", httpSnap1, httpHits1.Load(), httpHits2.Load())
	}

	// 4. Clearing global scraping proxy falls back cleanly to direct even when UseProxy=true.
	activeProxy.Store("")
	httpSnap2 := httpHits2.Load()
	if _, err := mgr.OpenRawRangeByFileID(ctx, acctProxied.ID, "file-1", "", 0, 7, true); err != nil {
		t.Fatalf("empty scraping proxy Range read: %v", err)
	}
	if httpHits2.Load() != httpSnap2 {
		t.Fatalf("empty scraping proxy should not hit stale proxy2: %d -> %d", httpSnap2, httpHits2.Load())
	}
}

func TestManager_LazyDriveFsDetachedContextSurvivesCancelAndRefreshesToken(t *testing.T) {
	origMargin := tokenExpirySafetyMargin
	tokenExpirySafetyMargin = 10 * time.Second
	t.Cleanup(func() { tokenExpirySafetyMargin = origMargin })

	for _, tc := range []struct {
		name     string
		useProxy bool
	}{
		{name: "use_proxy_true", useProxy: true},
		{name: "use_proxy_false", useProxy: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := database.Open(filepath.Join(t.TempDir(), "gd-lazyfs-ctx.db"))
			if err != nil {
				t.Fatalf("Open store: %v", err)
			}
			defer store.Close()

			// Short-lived initial token: valid for ~1.1s above oauth2's 10s expiryDelta
			// (enough for Round 1 scan + Round 2 ValidToken + Round 2 Page 1), then expires
			// midway through Round 2 so rclone's internal oauthutil.TokenSource MUST refresh
			// using the fsCtx captured when lazyDriveFs constructed the cached *drive.Fs.
			initialExpiry := time.Now().UTC().Add(11*time.Second + 200*time.Millisecond)
			const initialToken = "scan1-short-access-token"
			const refreshedToken = "scan2-rclone-internal-refreshed-token"

			var (
				scanRound              atomic.Int32
				refreshCalls           atomic.Int32
				page2SawRefreshedToken atomic.Bool
			)

			apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/token") {
					refreshCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":  refreshedToken,
						"refresh_token": "mock-refresh-token",
						"token_type":    "Bearer",
						"expires_in":    3600,
					})
					return
				}

				auth := r.Header.Get("Authorization")
				if auth != "Bearer "+initialToken && auth != "Bearer "+refreshedToken {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"code":401,"message":"invalid token"}}`))
					return
				}

				if strings.HasSuffix(r.URL.Path, "/about") {
					_, _ = w.Write([]byte(`{"user":{"emailAddress":"lazyfs@example.invalid"}}`))
					return
				}

				if strings.HasSuffix(r.URL.Path, "/files/root") {
					_, _ = w.Write([]byte(`{"id":"root-id","name":"My Drive","mimeType":"application/vnd.google-apps.folder"}`))
					return
				}

				if strings.HasSuffix(r.URL.Path, "/files") {
					q := r.URL.Query().Get("q")
					if strings.Contains(q, "'root-id' in parents") || strings.Contains(q, "'root' in parents") {
						if scanRound.Load() == 2 {
							if wait := time.Until(initialExpiry.Add(-9800 * time.Millisecond)); wait > 0 {
								time.Sleep(wait)
							}
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"files": []map[string]any{
								{
									"id":           "dir-1",
									"name":         "SeriesA",
									"mimeType":     "application/vnd.google-apps.folder",
									"parents":      []string{"root-id"},
									"modifiedTime": "2026-06-01T12:00:00Z",
								},
							},
						})
						return
					}
					if strings.Contains(q, "'dir-1' in parents") {
						if scanRound.Load() == 2 && auth == "Bearer "+refreshedToken {
							page2SawRefreshedToken.Store(true)
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"files": []map[string]any{
								{
									"id":           "file-vol-1",
									"name":         "Vol01.cbz",
									"mimeType":     "application/zip",
									"size":         "1234",
									"md5Checksum":  "d41d8cd98f00b204e9800998ecf8427e",
									"parents":      []string{"dir-1"},
									"modifiedTime": "2026-06-01T12:00:00Z",
								},
							},
						})
						return
					}
					_, _ = w.Write([]byte(`{"files":[]}`))
					return
				}
				http.NotFound(w, r)
			})

			tlsSrv := httptest.NewTLSServer(apiHandler)
			defer tlsSrv.Close()
			httpSrv := httptest.NewServer(apiHandler)
			defer httpSrv.Close()

			// scrapingProxy models the Metadata Scraping outbound proxy configured in settings.
			scrapingProxy, scrapingConnectHits, scrapingHTTPHits := startCountingProxy(t, tlsSrv.Listener.Addr().String())
			// envPoisonProxy models host environment proxy vars that useProxy=false MUST ignore.
			envPoisonProxy, envConnectHits, envHTTPHits := startCountingProxy(t, tlsSrv.Listener.Addr().String())
			t.Setenv("HTTPS_PROXY", envPoisonProxy.URL)
			t.Setenv("HTTP_PROXY", envPoisonProxy.URL)
			t.Setenv("RCLONE_HTTP_PROXY", envPoisonProxy.URL)

			mgr := NewManager(
				store,
				WithProxyURLProvider(func() string { return scrapingProxy.URL }),
				WithEndpointsForTest(
					httpSrv.URL+"/drive/v3",
					httpSrv.URL+"/oauth2/auth",
					httpSrv.URL+"/oauth2/v4/token",
					"",
					true,
				),
				WithDirectDialTargetForTest(tlsSrv.Listener.Addr().String()),
			)
			defer mgr.Close()

			initTokJSON, err := json.Marshal(map[string]any{
				"access_token":  initialToken,
				"token_type":    "Bearer",
				"refresh_token": "mock-refresh-token",
				"expiry":        initialExpiry.Format(time.RFC3339Nano),
			})
			if err != nil {
				t.Fatalf("marshal initial token: %v", err)
			}

			acct, err := store.UpsertGDriveAccount(t.Context(), database.GDriveAccountSecret{
				GDriveAccount: database.GDriveAccount{
					Name:          "LazyFs " + tc.name,
					AuthMode:      database.GDriveAuthModeOAuth,
					ClientID:      "cid-lazyfs",
					RatePerSecond: 50,
					UseProxy:      tc.useProxy,
				},
				ClientSecret: "sec-lazyfs",
				TokenJSON:    string(initTokJSON),
			}, false)
			if err != nil {
				t.Fatalf("UpsertGDriveAccount: %v", err)
			}

			// Round 1: scan using a cancelable ctx1 and immediately cancel it upon completion.
			scanRound.Store(1)
			ctx1, cancel1 := context.WithCancel(t.Context())
			var round1Files int
			if err := mgr.ListRecursive(ctx1, acct.ID, "/", "", func(e Entry) error {
				if !e.IsDir {
					round1Files++
				}
				return nil
			}); err != nil {
				cancel1()
				t.Fatalf("Round 1 ListRecursive failed: %v", err)
			}
			cancel1()
			if round1Files != 1 {
				t.Fatalf("Round 1 files = %d, want 1", round1Files)
			}
			if refreshCalls.Load() != 0 {
				t.Fatalf("Round 1 should not refresh token yet, refreshCalls=%d", refreshCalls.Load())
			}

			mgr.fsMu.Lock()
			fs1 := mgr.fsCache[acct.ID+"||"]
			mgr.fsMu.Unlock()
			if fs1 == nil {
				t.Fatal("expected lazyDriveFs cache entry after Round 1")
			}

			// Round 2: reuse cached fs1 after ctx1 was canceled, trigger rclone internal token
			// refresh between Page 1 and Page 2, and assert 100% success + proxy policy adherence.
			scanRound.Store(2)
			var round2Files int
			if err := mgr.ListRecursive(t.Context(), acct.ID, "/", "", func(e Entry) error {
				if !e.IsDir {
					round2Files++
				}
				return nil
			}); err != nil {
				t.Fatalf("Round 2 ListRecursive failed (cached drive.Fs poisoned by canceled ctx1?): %v", err)
			}
			if round2Files != 1 {
				t.Fatalf("Round 2 files = %d, want 1", round2Files)
			}

			mgr.fsMu.Lock()
			fs2 := mgr.fsCache[acct.ID+"||"]
			mgr.fsMu.Unlock()
			if fs2 != fs1 {
				t.Fatalf("expected Round 2 to reuse exact cached lazyDriveFs pointer (fs1=%p, fs2=%p)", fs1, fs2)
			}
			if refreshCalls.Load() != 1 {
				t.Fatalf("expected exactly 1 rclone internal token refresh during Round 2, got %d", refreshCalls.Load())
			}
			if !page2SawRefreshedToken.Load() {
				t.Fatal("Round 2 Page 2 did not present rclone's refreshed Bearer token")
			}

			sec, err := store.GDriveAccountSecret(t.Context(), acct.ID)
			if err != nil || !strings.Contains(sec.TokenJSON, refreshedToken) {
				t.Fatalf("expected rclone refreshed token persisted in SQLite, got err=%v token=%q", err, sec.TokenJSON)
			}

			if envConnectHits.Load() != 0 || envHTTPHits.Load() != 0 {
				t.Fatalf("env proxy leaked traffic: connect=%d http=%d (want 0/0)", envConnectHits.Load(), envHTTPHits.Load())
			}
			if tc.useProxy {
				if scrapingConnectHits.Load() == 0 || scrapingHTTPHits.Load() == 0 {
					t.Fatalf("useProxy=true must route Drive API & rclone token refresh through scrapingProxy: connect=%d http=%d",
						scrapingConnectHits.Load(), scrapingHTTPHits.Load())
				}
			} else {
				if scrapingConnectHits.Load() != 0 || scrapingHTTPHits.Load() != 0 {
					t.Fatalf("useProxy=false leaked traffic to scrapingProxy: connect=%d http=%d",
						scrapingConnectHits.Load(), scrapingHTTPHits.Load())
				}
			}
		})
	}
}

func TestManager_UseProxyFalseIsolatesEnvProxyAndCancelsHangingNewFs(t *testing.T) {
	t.Run("isolates_host_env_proxies", func(t *testing.T) {
		store, err := database.Open(filepath.Join(t.TempDir(), "gd-env-iso.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/files/root") {
				_, _ = w.Write([]byte(`{"id":"root-id","name":"My Drive","mimeType":"application/vnd.google-apps.folder"}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/files") {
				q := r.URL.Query().Get("q")
				if strings.Contains(q, "'root-id' in parents") {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"files": []map[string]any{{
							"id":           "f1",
							"name":         "Vol01.cbz",
							"mimeType":     "application/zip",
							"size":         "1024",
							"md5Checksum":  "d41d8cd98f00b204e9800998ecf8427e",
							"parents":      []string{"root-id"},
							"modifiedTime": "2026-06-01T12:00:00Z",
						}},
					})
					return
				}
				_, _ = w.Write([]byte(`{"files":[]}`))
				return
			}
			http.NotFound(w, r)
		})
		tlsSrv := httptest.NewTLSServer(apiHandler)
		defer tlsSrv.Close()
		httpSrv := httptest.NewServer(apiHandler)
		defer httpSrv.Close()

		envProxy, envConnectHits, envHTTPHits := startCountingProxy(t, tlsSrv.Listener.Addr().String())
		t.Setenv("HTTPS_PROXY", envProxy.URL)
		t.Setenv("HTTP_PROXY", envProxy.URL)
		t.Setenv("RCLONE_HTTP_PROXY", envProxy.URL)

		mgr := NewManager(
			store,
			WithEndpointsForTest(httpSrv.URL+"/drive/v3", httpSrv.URL+"/oauth2/auth", httpSrv.URL+"/oauth2/v4/token", "", true),
			WithDirectDialTargetForTest(tlsSrv.Listener.Addr().String()),
		)
		defer mgr.Close()

		acct, err := store.UpsertGDriveAccount(t.Context(), database.GDriveAccountSecret{
			GDriveAccount: database.GDriveAccount{
				Name: "EnvIsoDirect", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 50, UseProxy: false,
			},
			ClientSecret: "sec",
			TokenJSON:    `{"access_token":"tok-direct","token_type":"Bearer","refresh_token":"ref","expiry":"2030-01-01T00:00:00Z"}`,
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		var seen int
		if err := mgr.ListRecursive(t.Context(), acct.ID, "/", "", func(e Entry) error {
			if !e.IsDir {
				seen++
			}
			return nil
		}); err != nil {
			t.Fatalf("ListRecursive(useProxy=false): %v", err)
		}
		if seen != 1 {
			t.Fatalf("expected 1 file, got %d", seen)
		}
		if envConnectHits.Load() != 0 || envHTTPHits.Load() != 0 {
			t.Fatalf("useProxy=false leaked to host env proxy: connect=%d http=%d", envConnectHits.Load(), envHTTPHits.Load())
		}
	})

	for _, mode := range []string{"caller_cancel", "manager_close"} {
		t.Run("hanging_newfs_"+mode, func(t *testing.T) {
			store, err := database.Open(filepath.Join(t.TempDir(), "gd-hang-"+mode+".db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			reqArrived := make(chan struct{}, 1)
			reqCanceled := make(chan struct{}, 1)
			unblock := make(chan struct{})
			defer close(unblock)

			hangSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case reqArrived <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					select {
					case reqCanceled <- struct{}{}:
					default:
					}
				case <-unblock:
				}
			}))
			defer hangSrv.Close()

			mgr := NewManager(
				store,
				WithEndpointsForTest(hangSrv.URL+"/drive/v3", hangSrv.URL+"/oauth2/auth", hangSrv.URL+"/oauth2/v4/token", "", true),
				WithDirectDialTargetForTest(hangSrv.Listener.Addr().String()),
			)
			defer mgr.Close()

			acct, err := store.UpsertGDriveAccount(t.Context(), database.GDriveAccountSecret{
				GDriveAccount: database.GDriveAccount{
					Name: "HangAcct", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 50, UseProxy: false,
				},
				ClientSecret: "sec",
				TokenJSON:    `{"access_token":"tok-hang","token_type":"Bearer","refresh_token":"ref","expiry":"2030-01-01T00:00:00Z"}`,
			}, false)
			if err != nil {
				t.Fatal(err)
			}

			scanCtx, scanCancel := context.WithCancel(t.Context())
			defer scanCancel()
			errCh := make(chan error, 1)
			go func() {
				errCh <- mgr.ListRecursive(scanCtx, acct.ID, "/", "", func(Entry) error { return nil })
			}()

			select {
			case <-reqArrived:
			case <-time.After(3 * time.Second):
				t.Fatal("hanging NewFs never reached mock server")
			}

			started := time.Now()
			if mode == "caller_cancel" {
				scanCancel()
			} else {
				mgr.Close()
			}

			select {
			case gotErr := <-errCh:
				if !errors.Is(gotErr, context.Canceled) {
					t.Fatalf("expected context.Canceled on %s, got %v", mode, gotErr)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatalf("ListRecursive did not abort within 500ms on %s", mode)
			}
			if elapsed := time.Since(started); elapsed >= 500*time.Millisecond {
				t.Fatalf("%s took %v, want < 500ms", mode, elapsed)
			}
			select {
			case <-reqCanceled:
			case <-time.After(500 * time.Millisecond):
				t.Fatalf("underlying NewFs HTTP request was not canceled on %s (goroutine leak risk)", mode)
			}
			// Manager.Close must also complete promptly with zero leaked init goroutines.
			closeStart := time.Now()
			mgr.Close()
			if elapsed := time.Since(closeStart); elapsed >= 500*time.Millisecond {
				t.Fatalf("Manager.Close() after %s took %v, want < 500ms", mode, elapsed)
			}
		})
	}
}

func TestManager_OpenRawRangeByFileID_Rejects200OOMAndTruncated206(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd-range-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var (
		mode         atomic.Value
		bytesWritten atomic.Int64
	)
	mode.Store("200_oversized")
	bigBody := bytes.Repeat([]byte("A"), 512<<10)
	const oversizedStreamBytes int64 = 64 << 20 // exceeds any loopback TCP socket buffer so Write must see RST/EPIPE

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "200_oversized":
			// Omit Content-Length (chunked) and stream up to 64 MiB so even with large
			// kernel loopback buffers the client MUST enforce io.LimitReader(expected+1)
			// and close early instead of draining the stream into memory.
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			chunk := bytes.Repeat([]byte("X"), 64<<10)
			for sent := int64(0); sent < oversizedStreamBytes; {
				if r.Context().Err() != nil {
					return
				}
				n, wErr := w.Write(chunk)
				bytesWritten.Add(int64(n))
				sent += int64(n)
				if flusher != nil {
					flusher.Flush()
				}
				if wErr != nil {
					return
				}
			}
		case "200_with_cl":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bigBody)))
			w.WriteHeader(http.StatusOK)
			n, _ := w.Write(bigBody)
			bytesWritten.Add(int64(n))
		case "206_truncated_known_total":
			// Claim 16-byte range of 100-byte file, but hijack and drop connection after 8 bytes.
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, hErr := hj.Hijack()
			if hErr != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-15/100\r\nContent-Length: 16\r\n\r\n12345678")
			_ = rw.Flush()
		case "206_truncated_unknown_total":
			// Valid HTTP framing (Content-Length matches short body), but body is shorter than requested 16 bytes with total=*.
			w.Header().Set("Content-Range", "bytes 0-7/*")
			w.Header().Set("Content-Length", "8")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("12345678"))
		case "206_clean_tail":
			// Request [90, 105] on a 100-byte file: clean 10-byte tail read MUST succeed.
			w.Header().Set("Content-Range", "bytes 90-99/100")
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("0123456789"))
		}
	}))
	defer srv.Close()

	mgr := NewManager(
		store,
		WithEndpointsForTest(srv.URL+"/drive/v3", srv.URL+"/oauth2/auth", srv.URL+"/oauth2/v4/token", "", true),
	)
	defer mgr.Close()

	acct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name: "RangeGuard", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 100, UseProxy: false,
		},
		ClientSecret: "sec",
		TokenJSON:    `{"access_token":"tok-range","token_type":"Bearer","refresh_token":"ref","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Oversized chunked 200 OK at start=0 -> MUST fail with ErrRangeNotSupported without draining 64 MiB.
	bytesWritten.Store(0)
	mode.Store("200_oversized")
	if _, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 0, 15, true); !errors.Is(err, ErrRangeNotSupported) {
		t.Fatalf("oversized chunked 200 OK err = %v, want ErrRangeNotSupported", err)
	}
	if w := bytesWritten.Load(); w >= oversizedStreamBytes {
		t.Fatalf("client drained full %d-byte 200 OK body instead of stopping at LimitReader(expected+1)", w)
	}

	// 2. 200 OK at start > 0 -> MUST fail immediately with ErrRangeNotSupported.
	mode.Store("200_with_cl")
	if _, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 16, 31, true); !errors.Is(err, ErrRangeNotSupported) {
		t.Fatalf("offset 200 OK err = %v, want ErrRangeNotSupported", err)
	}

	// 3. 206 truncated mid-body (dropped TCP) -> MUST fail, never return partial bytes with nil err.
	mode.Store("206_truncated_known_total")
	if got, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 0, 15, true); err == nil {
		t.Fatalf("truncated 206 unexpectedly succeeded with %d bytes", len(got))
	}

	// 4. 206 short body with unknown total (*) -> MUST fail, never poison cache.
	mode.Store("206_truncated_unknown_total")
	if got, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 0, 15, true); err == nil {
		t.Fatalf("short 206 with unknown total unexpectedly succeeded with %d bytes", len(got))
	}

	// 5. 206 clean tail read (start+len == total) -> MUST succeed.
	mode.Store("206_clean_tail")
	got, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 90, 105, true)
	if err != nil || string(got) != "0123456789" {
		t.Fatalf("clean tail 206 = (%q, %v), want (%q, nil)", string(got), err, "0123456789")
	}

	// 6. MaxInt64 range overflow guard must reject before computing expected+1.
	if _, err := mgr.OpenRawRangeByFileID(ctx, acct.ID, "file-1", "", 0, math.MaxInt64-1, true); err == nil {
		t.Fatal("expected invalid range error for MaxInt64-1")
	}
}

func TestManager_ListFoldersEscapesBackslashAndShortcutTargetResourceKey(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd-folders.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var capturedQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"files": [
				{
					"id": "sc-1",
					"name": "SharedManga",
					"mimeType": "application/vnd.google-apps.shortcut",
					"resourceKey": "shortcut-own-rk",
					"shortcutDetails": {
						"targetId": "target-folder-99",
						"targetMimeType": "application/vnd.google-apps.folder",
						"targetResourceKey": "target-rk-xyz"
					}
				}
			]
		}`))
	}))
	defer srv.Close()

	mgr := NewManager(store, WithEndpointsForTest(srv.URL+"/drive/v3", srv.URL+"/auth", srv.URL+"/token", "", true))
	defer mgr.Close()

	acct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name: "Folders", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 100, UseProxy: false,
		},
		ClientSecret: "sec",
		TokenJSON:    `{"access_token":"tok-ok","token_type":"Bearer","refresh_token":"ref","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	_, items, err := mgr.ListFolders(ctx, acct.ID, `abc\'def`)
	if err != nil {
		t.Fatalf("ListFolders: %v", err)
	}
	if !strings.Contains(capturedQuery, `'abc\\\'def' in parents`) {
		t.Fatalf("query did not escape backslash before quote: %q", capturedQuery)
	}
	if len(items) != 1 || items[0].ID != "target-folder-99" || items[0].ResourceKey != "target-rk-xyz" {
		t.Fatalf("unexpected shortcut folder item: %+v", items)
	}
}

func TestManager_TestConnectionRetriesOn401AndForceRefreshReusesWhenFailedEmpty(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd-401.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/v4/token":
			refreshCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","token_type":"Bearer","expires_in":3600}`))
		case "/drive/v3/about":
			if r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user":{"emailAddress":"reader@example.com"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewManager(store, WithEndpointsForTest(srv.URL+"/drive/v3", srv.URL+"/oauth2/auth", srv.URL+"/oauth2/v4/token", "", true))
	defer mgr.Close()

	acct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name: "Retry401", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 100, UseProxy: false,
		},
		ClientSecret: "sec",
		TokenJSON:    `{"access_token":"revoked-tok","token_type":"Bearer","refresh_token":"ref-1","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	acctSecret, err := store.GDriveAccountSecret(ctx, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	email, err := mgr.TestConnection(ctx, acctSecret)
	if err != nil {
		t.Fatalf("TestConnection after 401 retry failed: %v", err)
	}
	if email != "reader@example.com" {
		t.Fatalf("email = %q, want reader@example.com", email)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls = %d, want 1", got)
	}

	// Second caller calling ForceRefresh with failedAccessToken == "" must reuse the already-refreshed fresh-tok.
	tok, err := mgr.tokens.ForceRefresh(ctx, acct.ID, "")
	if err != nil {
		t.Fatalf("ForceRefresh with empty failedAccessToken: %v", err)
	}
	if tok.AccessToken != "fresh-tok" {
		t.Fatalf("reused token = %q, want fresh-tok", tok.AccessToken)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refreshCalls after empty-failed ForceRefresh = %d, want 1", got)
	}
}

func TestManager_InvalidateAccountCancelsInflightFsAndTokenRefreshDoesNotChurnSig(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "gd-inv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewManager(store)
	defer mgr.Close()

	// Verify InvalidateAccount cancels and removes matching fsInflight entries.
	flightCtx, flightCancel := context.WithCancel(context.Background())
	flight := &fsInitFlight{done: make(chan struct{}), cancel: flightCancel}
	mgr.fsMu.Lock()
	mgr.fsInflight["acct-1|||sig"] = flight
	mgr.fsMu.Unlock()

	mgr.InvalidateAccount("acct-1")
	if flightCtx.Err() == nil {
		t.Fatal("InvalidateAccount did not cancel matching fsInflight")
	}
	mgr.fsMu.Lock()
	_, stillPresent := mgr.fsInflight["acct-1|||sig"]
	mgr.fsMu.Unlock()
	if stillPresent {
		t.Fatal("InvalidateAccount did not remove matching fsInflight entry")
	}

	// Verify cached lazyDriveFs entry stays valid across account.UpdatedAt changes from token refresh.
	cachedCancelCalled := false
	acct := database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID: "acct-2", ClientID: "cid", TeamDriveID: "td-1", UseProxy: false, UpdatedAt: "2026-01-01T00:00:00Z",
		},
		ClientSecret: "sec-1",
	}
	secretHash := sha256.Sum256([]byte("sec-1"))
	sig := strings.Join([]string{"acct-2", "cid", hex.EncodeToString(secretHash[:]), "td-1", "false", ""}, "|")
	cached := &lazyDriveFs{sig: sig, cancel: func() { cachedCancelCalled = true }}
	mgr.fsMu.Lock()
	mgr.fsCache["acct-2||"] = cached
	mgr.fsMu.Unlock()

	acct.UpdatedAt = "2026-12-27T12:34:56Z"
	got, err := mgr.lazyDriveFs(ctx, acct, "", "")
	if err != nil {
		t.Fatalf("lazyDriveFs with bumped UpdatedAt: %v", err)
	}
	if got != cached || cachedCancelCalled {
		t.Fatalf("lazyDriveFs churned cached Fs on UpdatedAt change (same=%v canceled=%v)", got == cached, cachedCancelCalled)
	}
}
