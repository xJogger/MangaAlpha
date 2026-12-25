package gdrive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	for lim.highWaiters.Load() == 0 && time.Now().Before(deadline) {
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
