package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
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
	if !createdAcct.HasToken || createdAcct.AuthMode != database.GDriveAuthModeTokenJSON {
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
}
