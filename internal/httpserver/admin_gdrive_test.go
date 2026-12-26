package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rclone/rclone/fs/config/obscure"

	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
)

func TestAdminGDriveAccountsAndLibraryCryptAPI(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "http-gdrive.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{Username: "reader", Password: "ReaderPass123!", AllLibraries: true}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Mock Google OAuth token exchange + /about + /files
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "oauth-exchanged-access-secret",
				"refresh_token": "oauth-exchanged-refresh-secret",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		case strings.HasSuffix(r.URL.Path, "/about"):
			_, _ = w.Write([]byte(`{"user":{"emailAddress":"drive-owner@example.invalid"}}`))
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"files":[{"id":"folder-comics","name":"Comics","mimeType":"application/vnd.google-apps.folder"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	gdMgr := gdrive.NewManager(store, gdrive.WithEndpointsForTest(
		mockGoogle.URL+"/drive/v3",
		mockGoogle.URL+"/oauth2/auth",
		mockGoogle.URL+"/oauth2/v4/token",
		"",
		false,
	))
	defer gdMgr.Close()

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil).WithGDrive(gdMgr)
	handler := srv.Handler()

	// Log in as admin to obtain session cookie for CSRF + OAuth state binding.
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"admin","password":"AdminPass123!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://example.test")
	loginReq.Host = "example.test"
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	doAdmin := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Host = "example.test"
		req.Header.Set("Origin", "http://example.test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-FK115-User-Id", database.PrimaryAdminUserID)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Non-admin must receive 403 on Google Drive admin routes.
	userReq := httptest.NewRequest(http.MethodGet, "/admin/api/gdrive-accounts", nil)
	userReq.Host = "example.test"
	userReq.SetBasicAuth("reader", "ReaderPass123!")
	userRec := httptest.NewRecorder()
	handler.ServeHTTP(userRec, userReq)
	if userRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", userRec.Code)
	}

	// Mode B: Create Google Drive account via pasted rclone authorize Token JSON.
	rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts", map[string]any{
		"name":      "Rclone Paste Drive",
		"authMode":  "token_json",
		"tokenJson": `{"access_token":"SUPER_SECRET_ACCESS","refresh_token":"SUPER_SECRET_REFRESH","token_type":"Bearer","expiry":"2030-01-01T00:00:00Z"}`,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token_json gdrive account status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SUPER_SECRET_") {
		t.Fatalf("API response leaked token secret: %s", rec.Body.String())
	}
	var createdAcct database.GDriveAccount
	if err := json.Unmarshal(rec.Body.Bytes(), &createdAcct); err != nil {
		t.Fatalf("decode account: %v", err)
	}
	if !createdAcct.HasToken || createdAcct.AuthMode != database.GDriveAuthModeTokenJSON || !createdAcct.UseProxy {
		t.Fatalf("unexpected created account: %+v", createdAcct)
	}

	// Test connection & folder browse
	testRec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{"id": createdAcct.ID})
	if testRec.Code != http.StatusOK || !strings.Contains(testRec.Body.String(), "drive-owner@example.invalid") {
		t.Fatalf("test gdrive account failed: status=%d body=%s", testRec.Code, testRec.Body.String())
	}
	foldersRec := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/"+createdAcct.ID+"/folders?parentId=root", nil)
	if foldersRec.Code != http.StatusOK || !strings.Contains(foldersRec.Body.String(), "folder-comics") {
		t.Fatalf("list gdrive folders failed: status=%d body=%s", foldersRec.Code, foldersRec.Body.String())
	}

	// Mode A: Self-hosted OAuth start + CSRF state-bound callback.
	startRec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/oauth/start", map[string]any{
		"name":         "Self-Hosted OAuth Drive",
		"clientId":     "my-client-id.apps.googleusercontent.com",
		"clientSecret": "SUPER_SECRET_CLIENT",
	})
	if startRec.Code != http.StatusOK {
		t.Fatalf("oauth start failed: status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		AuthorizeURL string `json:"authorizeUrl"`
		State        string `json:"state"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil || startResp.State == "" {
		t.Fatalf("decode oauth start: %v body=%s", err, startRec.Body.String())
	}
	if !strings.Contains(startResp.AuthorizeURL, url.QueryEscape(gdrive.DefaultScope)) {
		t.Fatalf("authorizeUrl missing drive.readonly scope: %s", startResp.AuthorizeURL)
	}

	// Callback with wrong state must fail with 400.
	badCb := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/oauth/callback?state=invalid&code=abc", nil)
	if badCb.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid oauth state, got %d", badCb.Code)
	}
	// Callback with matching admin session + valid state must persist account and hide secrets.
	goodCb := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/oauth/callback?state="+url.QueryEscape(startResp.State)+"&code=valid-auth-code", nil)
	if goodCb.Code != http.StatusOK || strings.Contains(goodCb.Body.String(), "SUPER_SECRET_CLIENT") || strings.Contains(goodCb.Body.String(), "oauth-exchanged-") {
		t.Fatalf("oauth callback failed or leaked secret: status=%d body=%s", goodCb.Code, goodCb.Body.String())
	}

	// Create a Google Drive library with OpenList ___Obfuscated___ + base64 Crypt config.
	obsPW, _ := obscure.Obscure("my-openlist-password")
	libRec := doAdmin(http.MethodPost, "/admin/api/libraries", map[string]any{
		"name":            "GD Crypt Comics",
		"providerType":    "gdrive",
		"gdriveAccountId": createdAcct.ID,
		"rootFolderId":    "folder-comics",
		"rootPath":        "/Comics",
		"crypt": map[string]any{
			"enabled":                 true,
			"password":                cryptwrap.OpenListObfuscatedPrefix + obsPW,
			"password2":               "my-salt-secret",
			"filenameEncryption":      "standard",
			"directoryNameEncryption": true,
			"filenameEncoding":        "base64",
		},
	})
	if libRec.Code != http.StatusCreated {
		t.Fatalf("create gdrive+crypt library status=%d body=%s", libRec.Code, libRec.Body.String())
	}
	if strings.Contains(libRec.Body.String(), "my-openlist-password") || strings.Contains(libRec.Body.String(), "my-salt-secret") || strings.Contains(libRec.Body.String(), obsPW) {
		t.Fatalf("create library response leaked crypt password: %s", libRec.Body.String())
	}
	var createdLib database.Library
	if err := json.Unmarshal(libRec.Body.Bytes(), &createdLib); err != nil {
		t.Fatalf("decode library: %v", err)
	}
	if !createdLib.CryptEnabled || !createdLib.HasCryptPassword || !createdLib.HasCryptPassword2 || createdLib.CryptFilenameEncoding != "base64" {
		t.Fatalf("unexpected crypt metadata on created library: %+v", createdLib)
	}

	// Updating library name without re-sending crypt password must preserve existing obscured password.
	updRec := doAdmin(http.MethodPut, "/admin/api/libraries/"+createdLib.ID, map[string]any{
		"name": "GD Crypt Comics Renamed",
		"crypt": map[string]any{
			"enabled":                 true,
			"filenameEncryption":      "standard",
			"directoryNameEncryption": true,
			"filenameEncoding":        "base64",
		},
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update gdrive+crypt library status=%d body=%s", updRec.Code, updRec.Body.String())
	}
	sec, err := store.LibraryCryptSecret(ctx, createdLib.ID)
	if err != nil || sec.Password != obsPW || sec.Password2 == "" {
		t.Fatalf("expected preserved obscured crypt passwords, got %+v err=%v", sec, err)
	}

	// P2-2: Editing encrypted library with clearPassword2:true MUST clear stored password2 while preserving primary password.
	clearRec := doAdmin(http.MethodPut, "/admin/api/libraries/"+createdLib.ID, map[string]any{
		"name": "GD Crypt Comics Renamed",
		"crypt": map[string]any{
			"enabled":                 true,
			"clearPassword2":          true,
			"filenameEncryption":      "standard",
			"directoryNameEncryption": true,
			"filenameEncoding":        "base64",
		},
	})
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clearPassword2 update status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	sec, err = store.LibraryCryptSecret(ctx, createdLib.ID)
	if err != nil || sec.Password != obsPW || sec.Password2 != "" {
		t.Fatalf("expected password2 cleared and primary preserved, got %+v err=%v", sec, err)
	}

	// Re-add password2, then update primary password + clearPassword2:true -> primary updated, password2 stays empty.
	setPW2Rec := doAdmin(http.MethodPut, "/admin/api/libraries/"+createdLib.ID, map[string]any{
		"name": "GD Crypt Comics Renamed",
		"crypt": map[string]any{
			"enabled":                 true,
			"password2":               "second-salt-secret",
			"filenameEncryption":      "standard",
			"directoryNameEncryption": true,
			"filenameEncoding":        "base64",
		},
	})
	if setPW2Rec.Code != http.StatusOK {
		t.Fatalf("re-set password2 status=%d body=%s", setPW2Rec.Code, setPW2Rec.Body.String())
	}
	rotRec := doAdmin(http.MethodPut, "/admin/api/libraries/"+createdLib.ID, map[string]any{
		"name": "GD Crypt Comics Renamed",
		"crypt": map[string]any{
			"enabled":                 true,
			"password":                "rotated-primary-pw",
			"clearPassword2":          true,
			"filenameEncryption":      "standard",
			"directoryNameEncryption": true,
			"filenameEncoding":        "base64",
		},
	})
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate primary + clearPassword2 status=%d body=%s", rotRec.Code, rotRec.Body.String())
	}
	sec, err = store.LibraryCryptSecret(ctx, createdLib.ID)
	if err != nil || sec.Password == "" || sec.Password == obsPW || sec.Password2 != "" {
		t.Fatalf("expected primary rotated and password2 cleared, got %+v err=%v", sec, err)
	}

	// P0-1: Local library with crypt.enabled=true MUST reject watchEnabled=true and auto-clear watch_enabled when enabling crypt.
	localDir := t.TempDir()
	badLocalWatch := doAdmin(http.MethodPost, "/admin/api/libraries", map[string]any{
		"name":         "Bad Local Crypt Watch",
		"providerType": "local",
		"rootPath":     localDir,
		"watchEnabled": true,
		"crypt": map[string]any{
			"enabled":  true,
			"password": "local-crypt-password",
		},
	})
	if badLocalWatch.Code != http.StatusBadRequest || !strings.Contains(badLocalWatch.Body.String(), "WATCH_UNSUPPORTED_CRYPT") {
		t.Fatalf("expected 400 WATCH_UNSUPPORTED_CRYPT on create, got %d body=%s", badLocalWatch.Code, badLocalWatch.Body.String())
	}

	okLocal := doAdmin(http.MethodPost, "/admin/api/libraries", map[string]any{
		"name":         "Local Toggle Crypt",
		"providerType": "local",
		"rootPath":     localDir,
	})
	if okLocal.Code != http.StatusCreated {
		t.Fatalf("create local library status=%d body=%s", okLocal.Code, okLocal.Body.String())
	}
	var localLib database.Library
	if err := json.Unmarshal(okLocal.Body.Bytes(), &localLib); err != nil {
		t.Fatal(err)
	}
	// Force watch_enabled=1 in DB (independent of host mount probe) then enable crypt -> must auto-clear watch_enabled=0.
	if err := store.SetLibraryWatchEnabled(ctx, localLib.ID, true); err != nil {
		t.Fatalf("SetLibraryWatchEnabled: %v", err)
	}
	enCryptRec := doAdmin(http.MethodPut, "/admin/api/libraries/"+localLib.ID, map[string]any{
		"name": "Local Toggle Crypt",
		"crypt": map[string]any{
			"enabled":  true,
			"password": "local-crypt-password",
		},
	})
	if enCryptRec.Code != http.StatusOK {
		t.Fatalf("enable crypt on watched local lib status=%d body=%s", enCryptRec.Code, enCryptRec.Body.String())
	}
	refLocal, err := store.Library(ctx, localLib.ID)
	if err != nil || !refLocal.CryptEnabled || refLocal.WatchEnabled {
		t.Fatalf("expected CryptEnabled=true WatchEnabled=false after enabling crypt, got %+v err=%v", refLocal, err)
	}
	reWatchRec := doAdmin(http.MethodPut, "/admin/api/libraries/"+localLib.ID, map[string]any{
		"name":         "Local Toggle Crypt",
		"watchEnabled": true,
	})
	if reWatchRec.Code != http.StatusBadRequest || !strings.Contains(reWatchRec.Body.String(), "WATCH_UNSUPPORTED_CRYPT") {
		t.Fatalf("expected 400 WATCH_UNSUPPORTED_CRYPT enabling watch on crypt lib, got %d body=%s", reWatchRec.Code, reWatchRec.Body.String())
	}
}

func TestAdminGDriveAccountUseProxyAPI(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "http-gdrive-proxy.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}

	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "oauth-tok-1",
				"refresh_token": "oauth-ref-1",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		case strings.HasSuffix(r.URL.Path, "/about"):
			_, _ = w.Write([]byte(`{"user":{"emailAddress":"proxy-admin@example.invalid"}}`))
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"files":[{"id":"folder-1","name":"Comics","mimeType":"application/vnd.google-apps.folder"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	var proxyHits atomic.Int32
	fwdTransport := &http.Transport{Proxy: nil}
	t.Cleanup(fwdTransport.CloseIdleConnections)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		outReq := r.Clone(r.Context())
		outReq.RequestURI = ""
		resp, err := fwdTransport.RoundTrip(outReq)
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
	defer proxySrv.Close()

	gdMgr := gdrive.NewManager(
		store,
		gdrive.WithProxyURLProvider(func() string { return proxySrv.URL }),
		gdrive.WithEndpointsForTest(
			mockGoogle.URL+"/drive/v3",
			mockGoogle.URL+"/oauth2/auth",
			mockGoogle.URL+"/oauth2/v4/token",
			"",
			false,
		),
	)
	defer gdMgr.Close()

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil).WithGDrive(gdMgr)
	handler := srv.Handler()

	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"admin","password":"AdminPass123!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://example.test")
	loginReq.Host = "example.test"
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	doAdmin := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Host = "example.test"
		req.Header.Set("Origin", "http://example.test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-FK115-User-Id", database.PrimaryAdminUserID)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	validTok := `{"access_token":"valid-access","refresh_token":"valid-refresh","token_type":"Bearer","expiry":"2030-01-01T00:00:00Z"}`

	// 1. Create omitting useProxy -> defaults to true (1A).
	recDef := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts", map[string]any{
		"name":      "Default Proxy Drive",
		"authMode":  "token_json",
		"tokenJson": validTok,
	})
	if recDef.Code != http.StatusCreated {
		t.Fatalf("create default drive status=%d body=%s", recDef.Code, recDef.Body.String())
	}
	var acctDef database.GDriveAccount
	if err := json.Unmarshal(recDef.Body.Bytes(), &acctDef); err != nil || !acctDef.UseProxy {
		t.Fatalf("expected default useProxy=true, got %+v err=%v", acctDef, err)
	}

	// 2. Create with explicit useProxy=false -> persists 0 and returns false.
	recOff := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts", map[string]any{
		"name":      "Direct Drive",
		"authMode":  "token_json",
		"tokenJson": validTok,
		"useProxy":  false,
	})
	if recOff.Code != http.StatusCreated {
		t.Fatalf("create direct drive status=%d body=%s", recOff.Code, recOff.Body.String())
	}
	var acctOff database.GDriveAccount
	if err := json.Unmarshal(recOff.Body.Bytes(), &acctOff); err != nil || acctOff.UseProxy {
		t.Fatalf("expected explicit useProxy=false, got %+v err=%v", acctOff, err)
	}

	// GET /admin/api/gdrive-accounts stays a top-level JSON array containing useProxy.
	listRec := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list gdrive accounts status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listed []database.GDriveAccount
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil || len(listed) != 2 {
		t.Fatalf("expected top-level array len=2, got len=%d err=%v body=%s", len(listed), err, listRec.Body.String())
	}

	// 3. Edit omitting useProxy preserves false; editing useProxy=true/false toggles live behavior.
	updKeep := doAdmin(http.MethodPut, "/admin/api/gdrive-accounts/"+acctOff.ID, map[string]any{
		"name": "Direct Drive Renamed",
	})
	if updKeep.Code != http.StatusOK {
		t.Fatalf("update keep useProxy status=%d body=%s", updKeep.Code, updKeep.Body.String())
	}
	var kept database.GDriveAccount
	if err := json.Unmarshal(updKeep.Body.Bytes(), &kept); err != nil || kept.UseProxy {
		t.Fatalf("expected omitted useProxy on PUT to keep false, got %+v err=%v", kept, err)
	}

	hits := proxyHits.Load()
	if rec := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/"+acctOff.ID+"/folders?parentId=root", nil); rec.Code != http.StatusOK {
		t.Fatalf("direct folders failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("direct account ListFolders hit proxy: %d -> %d", hits, proxyHits.Load())
	}

	updOn := doAdmin(http.MethodPut, "/admin/api/gdrive-accounts/"+acctOff.ID, map[string]any{
		"name":     "Direct Drive Renamed",
		"useProxy": true,
	})
	if updOn.Code != http.StatusOK {
		t.Fatalf("update useProxy=true status=%d body=%s", updOn.Code, updOn.Body.String())
	}
	var toggledOn database.GDriveAccount
	if err := json.Unmarshal(updOn.Body.Bytes(), &toggledOn); err != nil || !toggledOn.UseProxy {
		t.Fatalf("expected useProxy=true after PUT, got %+v err=%v", toggledOn, err)
	}
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/"+acctOff.ID+"/folders?parentId=root", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxied folders failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() <= hits {
		t.Fatalf("proxied account ListFolders bypassed proxy")
	}

	updOff := doAdmin(http.MethodPut, "/admin/api/gdrive-accounts/"+acctOff.ID, map[string]any{
		"name":     "Direct Drive Renamed",
		"useProxy": false,
	})
	if updOff.Code != http.StatusOK {
		t.Fatalf("update useProxy=false status=%d body=%s", updOff.Code, updOff.Body.String())
	}

	// 4. TestConnection endpoint respects unsaved/saved/override useProxy.
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"tokenJson": validTok,
		"useProxy":  false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test unsaved direct failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("unsaved test with useProxy=false hit proxy: %d -> %d", hits, proxyHits.Load())
	}

	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"tokenJson": validTok,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test unsaved default failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() <= hits {
		t.Fatalf("unsaved test omitting useProxy should default to true and hit proxy")
	}

	// Saved proxied account overridden to useProxy=false in modal -> 0 proxy hits.
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"id":       acctDef.ID,
		"useProxy": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test saved override false failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("saved test with useProxy=false override hit proxy: %d -> %d", hits, proxyHits.Load())
	}

	// Saved direct account tested without override -> 0 proxy hits; with override true -> hits proxy.
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"id": acctOff.ID,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test saved direct failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("saved direct account test hit proxy: %d -> %d", hits, proxyHits.Load())
	}
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"id":        acctOff.ID,
		"tokenJson": validTok,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test saved direct with pasted tokenJson failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("saved direct test with pasted tokenJson & omitted useProxy must inherit false: %d -> %d", hits, proxyHits.Load())
	}
	hits = proxyHits.Load()
	if rec := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/test", map[string]any{
		"id":       acctOff.ID,
		"useProxy": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("test saved direct override true failed: %d %s", rec.Code, rec.Body.String())
	}
	if proxyHits.Load() <= hits {
		t.Fatalf("saved direct test with useProxy=true override bypassed proxy")
	}

	// 5. OAuth start/callback carries useProxy into ExchangeAuthCode, ProbeUserEmail, and DB persistence.
	startDirect := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/oauth/start", map[string]any{
		"name":         "OAuth Direct Drive",
		"clientId":     "oauth-cid-1",
		"clientSecret": "oauth-sec-1",
		"useProxy":     false,
	})
	if startDirect.Code != http.StatusOK {
		t.Fatalf("oauth start direct failed: %d %s", startDirect.Code, startDirect.Body.String())
	}
	var startDirectResp struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(startDirect.Body.Bytes(), &startDirectResp); err != nil || startDirectResp.State == "" {
		t.Fatalf("decode oauth start direct: %v", err)
	}
	hits = proxyHits.Load()
	cbDirect := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/oauth/callback?state="+url.QueryEscape(startDirectResp.State)+"&code=auth-code-1", nil)
	if cbDirect.Code != http.StatusOK {
		t.Fatalf("oauth callback direct failed: %d %s", cbDirect.Code, cbDirect.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("oauth callback with useProxy=false hit proxy: %d -> %d", hits, proxyHits.Load())
	}
	allAccts, err := store.GDriveAccounts(ctx)
	if err != nil {
		t.Fatalf("GDriveAccounts: %v", err)
	}
	var oauthDirectAcct database.GDriveAccount
	for _, a := range allAccts {
		if a.Name == "OAuth Direct Drive" {
			oauthDirectAcct = a
			break
		}
	}
	if oauthDirectAcct.ID == "" || oauthDirectAcct.UseProxy {
		t.Fatalf("expected persisted OAuth Direct Drive with useProxy=false, got %+v", oauthDirectAcct)
	}

	// Re-auth existing useProxy=false account omitting useProxy -> inherits false (0 proxy hits).
	startInherit := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/oauth/start", map[string]any{
		"accountId": oauthDirectAcct.ID,
	})
	if startInherit.Code != http.StatusOK {
		t.Fatalf("oauth start inherit failed: %d %s", startInherit.Code, startInherit.Body.String())
	}
	var startInheritResp struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(startInherit.Body.Bytes(), &startInheritResp)
	hits = proxyHits.Load()
	cbInherit := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/oauth/callback?state="+url.QueryEscape(startInheritResp.State)+"&code=auth-code-2", nil)
	if cbInherit.Code != http.StatusOK {
		t.Fatalf("oauth callback inherit failed: %d %s", cbInherit.Code, cbInherit.Body.String())
	}
	if proxyHits.Load() != hits {
		t.Fatalf("oauth re-auth inheriting useProxy=false hit proxy: %d -> %d", hits, proxyHits.Load())
	}
	afterInherit, err := store.GDriveAccount(ctx, oauthDirectAcct.ID)
	if err != nil || afterInherit.UseProxy {
		t.Fatalf("expected re-auth to preserve useProxy=false, got %+v err=%v", afterInherit, err)
	}

	// Re-auth existing account overriding useProxy=true -> hits proxy (/token + /about) and persists true.
	startOverrideOn := doAdmin(http.MethodPost, "/admin/api/gdrive-accounts/oauth/start", map[string]any{
		"accountId": oauthDirectAcct.ID,
		"useProxy":  true,
	})
	if startOverrideOn.Code != http.StatusOK {
		t.Fatalf("oauth start override true failed: %d %s", startOverrideOn.Code, startOverrideOn.Body.String())
	}
	var startOverrideOnResp struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(startOverrideOn.Body.Bytes(), &startOverrideOnResp)
	hits = proxyHits.Load()
	cbOverrideOn := doAdmin(http.MethodGet, "/admin/api/gdrive-accounts/oauth/callback?state="+url.QueryEscape(startOverrideOnResp.State)+"&code=auth-code-3", nil)
	if cbOverrideOn.Code != http.StatusOK {
		t.Fatalf("oauth callback override true failed: %d %s", cbOverrideOn.Code, cbOverrideOn.Body.String())
	}
	if got := proxyHits.Load() - hits; got < 2 {
		t.Fatalf("expected >= 2 proxy hits (/token + /about) on oauth useProxy=true, got %d", got)
	}
	afterOn, err := store.GDriveAccount(ctx, oauthDirectAcct.ID)
	if err != nil || !afterOn.UseProxy {
		t.Fatalf("expected re-auth override to persist useProxy=true, got %+v err=%v", afterOn, err)
	}
}
