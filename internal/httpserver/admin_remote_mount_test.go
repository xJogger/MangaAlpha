package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

var reUUIDv4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newRemoteMountTestServer(t *testing.T, allowLoopback bool) (*Server, *database.Store, []*http.Cookie) {
	t.Helper()
	ctx := t.Context()
	tmpDir := t.TempDir()
	store, err := database.Open(filepath.Join(tmpDir, "remote-mount-http.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "reader",
		Password:     "ReaderPass123!",
		AllLibraries: true,
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)

	srv := New(store, nil, nil, cacheMgr, archSvc, nil, nil, nil, RuntimeInfo{}, nil)
	srv.remoteMountAllowLoopbackForTest = allowLoopback

	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"admin","password":"AdminPass123!"}`))
	loginReq.Host = "example.test"
	loginReq.Header.Set("Origin", "http://example.test")
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	return srv, store, loginRec.Result().Cookies()
}

func doRemoteMountAdminReq(srv *Server, cookies []*http.Cookie, method, target string, body any) *httptest.ResponseRecorder {
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.Host = "example.test"
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-FK115-User-Id", database.PrimaryAdminUserID)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON (status=%d body=%q): %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	m := decodeJSONMap(t, rec)
	if v, ok := m["error"].(string); ok && v != "" {
		return v
	}
	if v, ok := m["code"].(string); ok {
		return v
	}
	return ""
}

func TestInstanceIdentityAndMountChainAntiLoop(t *testing.T) {
	srv, _, _ := newRemoteMountTestServer(t, false)
	handler := srv.Handler()

	// 1. Public GET /api/v1/instance-identity returns UUIDv4 + X-MA-Instance-ID header and is idempotent.
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/v1/instance-identity", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/instance-identity status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	body1 := decodeJSONMap(t, rec1)
	instID, _ := body1["instanceId"].(string)
	if !reUUIDv4.MatchString(instID) {
		t.Fatalf("instanceId=%q does not match UUIDv4", instID)
	}
	if gotHdr := rec1.Header().Get(HeaderMAInstanceID); gotHdr != instID {
		t.Fatalf("header %s=%q, want %q", HeaderMAInstanceID, gotHdr, instID)
	}
	if body1["product"] != "MangaAlpha" || body1["mountProtocol"] != float64(1) {
		t.Fatalf("unexpected identity payload: %+v", body1)
	}
	if _, hasVer := body1["version"]; hasVer {
		t.Fatalf("public identity endpoint must not expose version: %+v", body1)
	}

	// Repeated GET and HEAD return the exact same UUIDv4.
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/instance-identity", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get(HeaderMAInstanceID) != instID {
		t.Fatalf("second GET mismatch: status=%d hdr=%q want %q", rec2.Code, rec2.Header().Get(HeaderMAInstanceID), instID)
	}
	recHead := httptest.NewRecorder()
	handler.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "/api/v1/instance-identity", nil))
	if recHead.Code != http.StatusOK || recHead.Header().Get(HeaderMAInstanceID) != instID || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD mismatch: status=%d hdr=%q len=%d", recHead.Code, recHead.Header().Get(HeaderMAInstanceID), recHead.Body.Len())
	}

	// 2. X-MA-Mount-Chain within 3 hops succeeds.
	reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/instance-identity", nil)
	reqOK.Header.Set(HeaderMAMountChain, "hop-1, hop-2, hop-3")
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("3-hop chain expected 200, got %d body=%s", recOK.Code, recOK.Body.String())
	}

	// 3. X-MA-Mount-Chain containing own UUID (including uppercase), duplicate hops, or >3 hops -> 400 REMOTE_MOUNT_CYCLE_DETECTED.
	for _, tc := range []struct {
		name  string
		chain string
	}{
		{"self_uuid", instID},
		{"self_uuid_nested_upper", "hop-a," + strings.ToUpper(instID) + ",hop-b"},
		{"duplicate_hop", "hop-a,hop-b,hop-a"},
		{"exceeds_max_hops", "hop-1,hop-2,hop-3,hop-4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/instance-identity", nil)
			req.Header.Set(HeaderMAMountChain, tc.chain)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("chain %q expected 400, got %d body=%s", tc.chain, rec.Code, rec.Body.String())
			}
			if gotCode := errorCode(t, rec); gotCode != "REMOTE_MOUNT_CYCLE_DETECTED" {
				t.Fatalf("chain %q code=%q, want REMOTE_MOUNT_CYCLE_DETECTED", tc.chain, gotCode)
			}
		})
	}
}

func TestAdminRemoteAccountCRUDAndProbes(t *testing.T) {
	// First verify loopback is blocked when test opt-in is false.
	strictSrv, _, strictCookies := newRemoteMountTestServer(t, false)
	badLoopback := doRemoteMountAdminReq(strictSrv, strictCookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":    "Blocked Loopback",
		"kind":    "mangaalpha",
		"baseUrl": "http://127.0.0.1:25600",
	})
	if badLoopback.Code != http.StatusBadRequest || errorCode(t, badLoopback) != "INVALID_REMOTE_ACCOUNT" {
		t.Fatalf("expected loopback blocked by default, got status=%d body=%s", badLoopback.Code, badLoopback.Body.String())
	}
	badMeta := doRemoteMountAdminReq(strictSrv, strictCookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":    "Blocked IMDS",
		"kind":    "mangaalpha",
		"baseUrl": "http://169.254.169.254",
	})
	if badMeta.Code != http.StatusBadRequest || errorCode(t, badMeta) != "INVALID_REMOTE_ACCOUNT" {
		t.Fatalf("expected IMDS blocked, got status=%d body=%s", badMeta.Code, badMeta.Body.String())
	}

	// Main test server with loopback enabled for httptest servers.
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()
	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}

	// 1. Non-admin RBAC must return 403 on all /admin/api/remote-accounts routes.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/admin/api/remote-accounts"},
		{http.MethodPost, "/admin/api/remote-accounts"},
		{http.MethodPost, "/admin/api/remote-accounts/test"},
		{http.MethodDelete, "/admin/api/remote-accounts/rm_missing"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Host = "example.test"
		req.Header.Set("Origin", "http://example.test")
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("reader", "ReaderPass123!")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s expected 403, got %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Mock independent upstream MangaAlpha server (instance-identity + authenticated /api/v1/series probe).
	const upstreamUUID = "11111111-2222-4333-8444-555555555555"
	const upstreamUUID2 = "99999999-8888-4777-8666-555555555555"
	var gotAPIKey, gotChain string
	var gotBasicUser, gotBasicPass string
	var seriesAuthHits int
	mockUpstreamMA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/instance-identity":
			gotAPIKey = r.Header.Get("X-API-Key")
			gotChain = r.Header.Get(HeaderMAMountChain)
			w.Header().Set(HeaderMAInstanceID, upstreamUUID)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId":    upstreamUUID,
				"product":       "MangaAlpha",
				"mountProtocol": 1,
			})
		case "/api/v1/series":
			seriesAuthHits++
			if k := r.Header.Get("X-API-Key"); k == "TOP_SECRET_MA_KEY" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"content":[]}`))
				return
			}
			if u, p, ok := r.BasicAuth(); ok && u == "ma-basic-user" && p == "ma-basic-pass" {
				gotBasicUser, gotBasicPass = u, p
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"content":[]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockUpstreamMA.Close()

	mockUpstreamMA2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance-identity" {
			w.Header().Set(HeaderMAInstanceID, upstreamUUID2)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"instanceId":    upstreamUUID2,
				"product":       "MangaAlpha",
				"mountProtocol": 1,
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer mockUpstreamMA2.Close()

	// Mock Suwayomi server.
	var suwayomiBasicUser, suwayomiBasicPass string
	mockSuwayomi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/graphql" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != "suwa-user" || p != "suwa-pass-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		suwayomiBasicUser, suwayomiBasicPass = u, p
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"__typename":"Query"}}`))
	}))
	defer mockSuwayomi.Close()

	// Self httptest server wrapping srv.Handler() to test real self-mount detection!
	selfServer := httptest.NewServer(srv.Handler())
	defer selfServer.Close()

	// 3. Reject invalid ratePerSecond & self remoteInstanceId on create.
	badRate := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":          "Bad Rate",
		"kind":          "mangaalpha",
		"baseUrl":       mockUpstreamMA.URL,
		"ratePerSecond": 61,
	})
	if badRate.Code != http.StatusBadRequest || errorCode(t, badRate) != "INVALID_REMOTE_ACCOUNT" {
		t.Fatalf("expected 400 INVALID_REMOTE_ACCOUNT for rate=61, got %d %s", badRate.Code, badRate.Body.String())
	}
	badSelfCreate := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":             "Self Create",
		"kind":             "mangaalpha",
		"baseUrl":          mockUpstreamMA.URL,
		"remoteInstanceId": localID,
	})
	if badSelfCreate.Code != http.StatusBadRequest || errorCode(t, badSelfCreate) != "REMOTE_SELF_MOUNT_LOOP" {
		t.Fatalf("expected 400 REMOTE_SELF_MOUNT_LOOP on self instanceId create, got %d %s", badSelfCreate.Code, badSelfCreate.Body.String())
	}

	// 4. Create MangaAlpha account, ensure secret is never echoed back.
	createRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name":          "Upstream MA",
		"kind":          "mangaalpha",
		"baseUrl":       mockUpstreamMA.URL + "/",
		"authMode":      "api_key",
		"secret":        "TOP_SECRET_MA_KEY",
		"ratePerSecond": 8,
		"pushProgress":  true,
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create MA remote account status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), "TOP_SECRET_MA_KEY") {
		t.Fatalf("create response leaked secret: %s", createRec.Body.String())
	}
	var createdMA database.RemoteAccount
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdMA); err != nil {
		t.Fatalf("decode created MA: %v", err)
	}
	if !createdMA.HasSecret || !createdMA.PushProgress || createdMA.BaseURL != mockUpstreamMA.URL {
		t.Fatalf("unexpected created MA account: %+v", createdMA)
	}

	// 5. Update with empty secret keeps existing secret; changing origin with empty secret returns TOKEN_REQUIRED.
	updRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/remote-accounts/"+createdMA.ID, map[string]any{
		"name":          "Upstream MA Renamed",
		"kind":          "mangaalpha",
		"baseUrl":       mockUpstreamMA.URL,
		"authMode":      "api_key",
		"secret":        "",
		"ratePerSecond": 10,
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update MA status=%d body=%s", updRec.Code, updRec.Body.String())
	}
	loadedSecret, err := store.RemoteAccountSecret(ctx, createdMA.ID)
	if err != nil || loadedSecret.Secret != "TOP_SECRET_MA_KEY" {
		t.Fatalf("expected secret preserved on update, got (%q, %v)", loadedSecret.Secret, err)
	}
	crossOriginUpd := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/remote-accounts/"+createdMA.ID, map[string]any{
		"name":     "Different Origin",
		"kind":     "mangaalpha",
		"baseUrl":  mockSuwayomi.URL,
		"authMode": "api_key",
		"secret":   "",
	})
	if crossOriginUpd.Code != http.StatusBadRequest || errorCode(t, crossOriginUpd) != "TOKEN_REQUIRED" {
		t.Fatalf("expected 400 TOKEN_REQUIRED on cross-origin secret reuse, got %d %s", crossOriginUpd.Code, crossOriginUpd.Body.String())
	}

	// 6. Test connection pointing at SELF server -> 400 REMOTE_SELF_MOUNT_LOOP!
	selfTestRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"kind":     "mangaalpha",
		"baseUrl":  selfServer.URL,
		"authMode": "none",
	})
	if selfTestRec.Code != http.StatusBadRequest || errorCode(t, selfTestRec) != "REMOTE_SELF_MOUNT_LOOP" {
		t.Fatalf("self-mount probe expected 400 REMOTE_SELF_MOUNT_LOOP, got %d %s", selfTestRec.Code, selfTestRec.Body.String())
	}

	// 7. Test connection pointing at independent mock upstream MA -> 200 OK & locks remote_instance_id!
	okTestRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"id": createdMA.ID,
	})
	if okTestRec.Code != http.StatusOK {
		t.Fatalf("upstream MA test expected 200, got %d %s", okTestRec.Code, okTestRec.Body.String())
	}
	okBody := decodeJSONMap(t, okTestRec)
	if okBody["instanceId"] != upstreamUUID || gotAPIKey != "TOP_SECRET_MA_KEY" || gotChain != localID || seriesAuthHits == 0 {
		t.Fatalf("unexpected upstream MA probe result=%+v key=%q chain=%q local=%q seriesAuthHits=%d",
			okBody, gotAPIKey, gotChain, localID, seriesAuthHits)
	}
	reloadedMA, err := store.RemoteAccount(ctx, createdMA.ID)
	if err != nil || reloadedMA.RemoteInstanceID != upstreamUUID {
		t.Fatalf("expected remote_instance_id persisted=%q, got (%q, %v)", upstreamUUID, reloadedMA.RemoteInstanceID, err)
	}

	// 7b. [P2-B2] Invalid API key against upstream MA MUST fail 502 REMOTE_TEST_FAILED (not falsely succeed on public identity)!
	badAuthTest := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"kind":     "mangaalpha",
		"baseUrl":  mockUpstreamMA.URL,
		"authMode": "api_key",
		"secret":   "WRONG_KEY",
	})
	if badAuthTest.Code != http.StatusBadGateway || errorCode(t, badAuthTest) != "REMOTE_TEST_FAILED" {
		t.Fatalf("upstream MA bad api_key expected 502 REMOTE_TEST_FAILED, got %d %s", badAuthTest.Code, badAuthTest.Body.String())
	}
	// authMode == "none" skips /api/v1/series auth probe and succeeds on /api/v1/instance-identity alone.
	prevHits := seriesAuthHits
	noneAuthTest := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"kind":     "mangaalpha",
		"baseUrl":  mockUpstreamMA.URL,
		"authMode": "none",
	})
	if noneAuthTest.Code != http.StatusOK || seriesAuthHits != prevHits {
		t.Fatalf("upstream MA authMode=none expected 200 without /series probe: status=%d hits=%d->%d body=%s",
			noneAuthTest.Code, prevHits, seriesAuthHits, noneAuthTest.Body.String())
	}

	// 7c. [P2-B2] kind=mangaalpha MUST reject authMode=simple_login on create, update, and test!
	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create", http.MethodPost, "/admin/api/remote-accounts", map[string]any{"name": "BadAuth", "kind": "mangaalpha", "baseUrl": mockUpstreamMA.URL, "authMode": "simple_login"}},
		{"update", http.MethodPut, "/admin/api/remote-accounts/" + createdMA.ID, map[string]any{"name": "BadAuth", "kind": "mangaalpha", "baseUrl": mockUpstreamMA.URL, "authMode": "simple_login"}},
		{"test", http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{"kind": "mangaalpha", "baseUrl": mockUpstreamMA.URL, "authMode": "simple_login"}},
	} {
		rec := doRemoteMountAdminReq(srv, cookies, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "INVALID_REMOTE_ACCOUNT" {
			t.Fatalf("mangaalpha simple_login %s expected 400 INVALID_REMOTE_ACCOUNT, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 7d. [P2-B2] testRemoteAccount username fallback is symmetric with secret on sameRemoteOrigin!
	basicCreate := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts", map[string]any{
		"name": "MA Basic", "kind": "mangaalpha", "baseUrl": mockUpstreamMA.URL,
		"authMode": "basic", "username": "ma-basic-user", "secret": "ma-basic-pass",
	})
	if basicCreate.Code != http.StatusCreated {
		t.Fatalf("create basic MA status=%d body=%s", basicCreate.Code, basicCreate.Body.String())
	}
	var basicMA database.RemoteAccount
	_ = json.Unmarshal(basicCreate.Body.Bytes(), &basicMA)
	gotBasicUser, gotBasicPass = "", ""
	sameOriginFallback := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"id": basicMA.ID, "kind": "mangaalpha", "baseUrl": mockUpstreamMA.URL + "/", "authMode": "basic", "username": "", "secret": "",
	})
	if sameOriginFallback.Code != http.StatusOK || gotBasicUser != "ma-basic-user" || gotBasicPass != "ma-basic-pass" {
		t.Fatalf("same-origin username+secret fallback failed: status=%d user=%q pass=%q body=%s",
			sameOriginFallback.Code, gotBasicUser, gotBasicPass, sameOriginFallback.Body.String())
	}
	// Clean up basicMA.
	_ = doRemoteMountAdminReq(srv, cookies, http.MethodDelete, "/admin/api/remote-accounts/"+basicMA.ID, nil)

	// 7e. [P1-4] Changing baseUrl in updateRemoteAccount MUST clear stale remoteInstanceId (even if old ID is resubmitted),
	//     and accept a fresh distinct remoteInstanceId if probed against the new origin!
	staleUpd := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/remote-accounts/"+createdMA.ID, map[string]any{
		"name":             "Switched Origin Stale ID",
		"kind":             "mangaalpha",
		"baseUrl":          mockUpstreamMA2.URL,
		"authMode":         "api_key",
		"secret":           "TOP_SECRET_MA_KEY",
		"remoteInstanceId": upstreamUUID, // stale old server UUID!
	})
	if staleUpd.Code != http.StatusOK {
		t.Fatalf("update baseUrl with stale remoteInstanceId status=%d body=%s", staleUpd.Code, staleUpd.Body.String())
	}
	var afterStale database.RemoteAccount
	_ = json.Unmarshal(staleUpd.Body.Bytes(), &afterStale)
	if afterStale.RemoteInstanceID != "" {
		t.Fatalf("expected stale remoteInstanceId cleared on baseUrl change, got %q", afterStale.RemoteInstanceID)
	}
	// Restore original baseUrl with fresh distinct UUID.
	freshUpd := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/remote-accounts/"+createdMA.ID, map[string]any{
		"name":             "Upstream MA Restored",
		"kind":             "mangaalpha",
		"baseUrl":          mockUpstreamMA.URL,
		"authMode":         "api_key",
		"secret":           "TOP_SECRET_MA_KEY",
		"remoteInstanceId": upstreamUUID,
	})
	if freshUpd.Code != http.StatusOK {
		t.Fatalf("restore original baseUrl status=%d body=%s", freshUpd.Code, freshUpd.Body.String())
	}
	var afterFresh database.RemoteAccount
	_ = json.Unmarshal(freshUpd.Body.Bytes(), &afterFresh)
	if afterFresh.RemoteInstanceID != upstreamUUID {
		t.Fatalf("expected fresh remoteInstanceId=%q preserved, got %q", upstreamUUID, afterFresh.RemoteInstanceID)
	}

	// 8. Test Suwayomi probe (success + 401 failure).
	suwaTestOK := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"kind":     "suwayomi",
		"baseUrl":  mockSuwayomi.URL,
		"authMode": "basic",
		"username": "suwa-user",
		"secret":   "suwa-pass-secret",
	})
	if suwaTestOK.Code != http.StatusOK || suwayomiBasicUser != "suwa-user" || suwayomiBasicPass != "suwa-pass-secret" {
		t.Fatalf("suwayomi test expected 200, got %d %s", suwaTestOK.Code, suwaTestOK.Body.String())
	}
	suwaTestBad := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/remote-accounts/test", map[string]any{
		"kind":     "suwayomi",
		"baseUrl":  mockSuwayomi.URL,
		"authMode": "basic",
		"username": "suwa-user",
		"secret":   "wrong",
	})
	if suwaTestBad.Code != http.StatusBadGateway || errorCode(t, suwaTestBad) != "REMOTE_TEST_FAILED" {
		t.Fatalf("suwayomi bad auth expected 502 REMOTE_TEST_FAILED, got %d %s", suwaTestBad.Code, suwaTestBad.Body.String())
	}

	// 9. DELETE account referenced by a library -> 409 REMOTE_ACCOUNT_IN_USE; deleting library then allows DELETE -> 204.
	libCreateRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/libraries", map[string]any{
		"name":            "Mounted MA Shelf",
		"providerType":    database.ProviderRemoteMA,
		"remoteAccountId": createdMA.ID,
		"remoteTargetId":  "upstream-lib-01",
	})
	if libCreateRec.Code != http.StatusCreated {
		t.Fatalf("create remote_ma library status=%d body=%s", libCreateRec.Code, libCreateRec.Body.String())
	}
	var createdLib database.Library
	if err := json.Unmarshal(libCreateRec.Body.Bytes(), &createdLib); err != nil {
		t.Fatalf("decode created library: %v", err)
	}
	delInUse := doRemoteMountAdminReq(srv, cookies, http.MethodDelete, "/admin/api/remote-accounts/"+createdMA.ID, nil)
	if delInUse.Code != http.StatusConflict || errorCode(t, delInUse) != "REMOTE_ACCOUNT_IN_USE" || !strings.Contains(delInUse.Body.String(), "Mounted MA Shelf") {
		t.Fatalf("delete in-use account expected 409 REMOTE_ACCOUNT_IN_USE mentioning library, got %d %s", delInUse.Code, delInUse.Body.String())
	}
	delLib := doRemoteMountAdminReq(srv, cookies, http.MethodDelete, "/admin/api/libraries/"+createdLib.ID, nil)
	if delLib.Code != http.StatusNoContent {
		t.Fatalf("delete library status=%d body=%s", delLib.Code, delLib.Body.String())
	}
	delOK := doRemoteMountAdminReq(srv, cookies, http.MethodDelete, "/admin/api/remote-accounts/"+createdMA.ID, nil)
	if delOK.Code != http.StatusNoContent {
		t.Fatalf("delete unused account expected 204, got %d %s", delOK.Code, delOK.Body.String())
	}
}

func TestRemoteMountLibraryGuardsBookFileOPDSAndAgent(t *testing.T) {
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:     "MA Upstream",
		Kind:     database.RemoteAccountKindMangaAlpha,
		BaseURL:  "http://10.0.0.10:25600",
		AuthMode: database.RemoteAuthModeAPIKey,
		Secret:   "k1",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount MA: %v", err)
	}
	suwaAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:     "Suwayomi Upstream",
		Kind:     database.RemoteAccountKindSuwayomi,
		BaseURL:  "http://10.0.0.11:4567",
		AuthMode: database.RemoteAuthModeNone,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount Suwayomi: %v", err)
	}

	// 1. createLibrary guards: Crypt, Watch, OneShot, kind mismatch.
	for _, tc := range []struct {
		name     string
		payload  map[string]any
		wantCode string
	}{
		{
			name: "remote_ma_crypt_blocked",
			payload: map[string]any{
				"name": "Bad Crypt", "providerType": database.ProviderRemoteMA,
				"remoteAccountId": maAcct.ID, "remoteTargetId": "lib1",
				"crypt": map[string]any{"enabled": true, "password": "pw"},
			},
			wantCode: "CRYPT_UNSUPPORTED_PROVIDER",
		},
		{
			name: "suwayomi_watch_blocked",
			payload: map[string]any{
				"name": "Bad Watch", "providerType": database.ProviderSuwayomi,
				"remoteAccountId": suwaAcct.ID, "remoteTargetId": "all",
				"watchEnabled": true,
			},
			wantCode: "WATCH_UNSUPPORTED_PROVIDER",
		},
		{
			name: "remote_ma_oneshot_blocked",
			payload: map[string]any{
				"name": "Bad OneShot", "providerType": database.ProviderRemoteMA,
				"remoteAccountId": maAcct.ID, "remoteTargetId": "lib1",
				"oneShot": true,
			},
			wantCode: "REMOTE_MOUNT_REGROUP_UNSUPPORTED",
		},
		{
			name: "provider_account_kind_mismatch",
			payload: map[string]any{
				"name": "Kind Mismatch", "providerType": database.ProviderRemoteMA,
				"remoteAccountId": suwaAcct.ID, "remoteTargetId": "lib1",
			},
			wantCode: "INVALID_REMOTE_ACCOUNT",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/libraries", tc.payload)
			if rec.Code != http.StatusBadRequest || errorCode(t, rec) != tc.wantCode {
				t.Fatalf("%s: got status=%d body=%s, want 400 %s", tc.name, rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}

	// 2. Create valid remote_ma and suwayomi libraries, verify updateLibrary guards.
	createMA := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/libraries", map[string]any{
		"name": "Remote MA Lib", "providerType": database.ProviderRemoteMA,
		"remoteAccountId": maAcct.ID, "remoteTargetId": "pub-lib-1",
	})
	if createMA.Code != http.StatusCreated {
		t.Fatalf("create remote_ma lib status=%d body=%s", createMA.Code, createMA.Body.String())
	}
	var maLib database.Library
	_ = json.Unmarshal(createMA.Body.Bytes(), &maLib)

	for _, tc := range []struct {
		name     string
		payload  map[string]any
		wantCode string
	}{
		{"update_crypt_blocked", map[string]any{"crypt": map[string]any{"enabled": true, "password": "pw"}}, "CRYPT_UNSUPPORTED_PROVIDER"},
		{"update_watch_blocked", map[string]any{"watchEnabled": true}, "WATCH_UNSUPPORTED_PROVIDER"},
		{"update_oneshot_blocked", map[string]any{"oneShot": true}, "REMOTE_MOUNT_REGROUP_UNSUPPORTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/libraries/"+maLib.ID, tc.payload)
			if rec.Code != http.StatusBadRequest || errorCode(t, rec) != tc.wantCode {
				t.Fatalf("%s: got status=%d body=%s, want 400 %s", tc.name, rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}

	// CD2 watch mapping targeting remote_ma library must return 400 WATCH_UNSUPPORTED_PROVIDER.
	cd2Rec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/cd2-watch", map[string]any{
		"enabled": false,
		"mappings": []map[string]string{
			{"cd2Prefix": "/manga", "libraryId": maLib.ID},
		},
	})
	if cd2Rec.Code != http.StatusBadRequest || errorCode(t, cd2Rec) != "WATCH_UNSUPPORTED_PROVIDER" {
		t.Fatalf("cd2 mapping to remote_ma expected 400 WATCH_UNSUPPORTED_PROVIDER, got %d %s", cd2Rec.Code, cd2Rec.Body.String())
	}

	// 3. Seed virtual book (with .epub suffix to test OPDS acquisition suppression!) and local physical EPUB book.
	localRoot := t.TempDir()
	localLib := database.Library{
		ID: "lib-phys-opds", ShortID: "lib-phys-opds", Name: "Local Shelf",
		ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, localLib); err != nil {
		t.Fatalf("UpsertLibrary local: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-rma','ser-rma',?,'rma:s1','Remote Series','Remote MA Lib/Remote Series',1,?,?,'s'),
      ('ser-loc','ser-loc','lib-phys-opds','loc:s1','Local Series','Local Shelf/Local Series',1,?,?,'s')`,
		maLib.ID, now, now, now, now)
	if err != nil {
		t.Fatalf("insert series: %v", err)
	}
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,epub_layout,created_at,updated_at,seen_scan_id)
VALUES('bk-rma','bk-rma','ser-rma',?,'rma:b1','rma:s1','','Vol01.epub',0,1,'comic',?,?,'s'),
      ('bk-loc','bk-loc','ser-loc','lib-phys-opds','/Local Series/Vol01.epub','loc:s1','','Vol01.epub',2048,1,'comic',?,?,'s')`,
		maLib.ID, now, now, now, now)
	if err != nil {
		t.Fatalf("insert books: %v", err)
	}
	rmBook, err := store.BookByID(ctx, "bk-rma")
	if err != nil {
		t.Fatalf("BookByID bk-rma: %v", err)
	}
	locBook, err := store.BookByID(ctx, "bk-loc")
	if err != nil {
		t.Fatalf("BookByID bk-loc: %v", err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, rmBook.ID, archive.BookVersion(rmBook), `[]`, 12, time.Millisecond); err != nil {
		t.Fatalf("RecordArchiveIndexBuild rm: %v", err)
	}
	if err := store.RecordArchiveIndexBuild(ctx, locBook.ID, archive.BookVersion(locBook), `[]`, 12, time.Millisecond); err != nil {
		t.Fatalf("RecordArchiveIndexBuild loc: %v", err)
	}

	// GET and HEAD /api/v1/books/{id}/file on virtual book must return 400 VIRTUAL_BOOK_NO_ARCHIVE_FILE.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := doRemoteMountAdminReq(srv, cookies, method, "/api/v1/books/bk-rma/file", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s /api/v1/books/bk-rma/file expected 400, got %d body=%s", method, rec.Code, rec.Body.String())
		}
		if method == http.MethodGet && errorCode(t, rec) != "VIRTUAL_BOOK_NO_ARCHIVE_FILE" {
			t.Fatalf("GET /file code=%q, want VIRTUAL_BOOK_NO_ARCHIVE_FILE", errorCode(t, rec))
		}
	}

	// OPDS: remote_ma hides whole-file acquisition link while retaining OPDS-PSE stream; local keeps acquisition link.
	opdsRMA := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/opds/v1.2/series/ser-rma", nil)
	if opdsRMA.Code != http.StatusOK {
		t.Fatalf("OPDS remote_ma series status=%d body=%s", opdsRMA.Code, opdsRMA.Body.String())
	}
	opdsRMABody := opdsRMA.Body.String()
	if strings.Contains(opdsRMABody, `rel="http://opds-spec.org/acquisition"`) || strings.Contains(opdsRMABody, `/api/v1/books/bk-rma/file`) {
		t.Fatalf("OPDS for remote_ma must hide whole-file download link: %s", opdsRMABody)
	}
	if !strings.Contains(opdsRMABody, `rel="http://vaemendis.net/opds-pse/stream"`) || !strings.Contains(opdsRMABody, `pse:count="12"`) {
		t.Fatalf("OPDS for remote_ma must keep PSE page stream link: %s", opdsRMABody)
	}

	opdsLoc := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/opds/v1.2/series/ser-loc", nil)
	if opdsLoc.Code != http.StatusOK || !strings.Contains(opdsLoc.Body.String(), `rel="http://opds-spec.org/acquisition"`) {
		t.Fatalf("OPDS for local EPUB must retain acquisition link: status=%d body=%s", opdsLoc.Code, opdsLoc.Body.String())
	}

	// 3b. [P2-B3] seriesRichDetail and bookRichDetail include remoteAccountName and suppress fileDownloadUrl for virtual books!
	serDetRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/admin/api/series/ser-rma/detail", nil)
	if serDetRec.Code != http.StatusOK {
		t.Fatalf("seriesRichDetail(ser-rma) status=%d body=%s", serDetRec.Code, serDetRec.Body.String())
	}
	serDet := decodeJSONMap(t, serDetRec)
	serLib, _ := serDet["library"].(map[string]any)
	if serLib["remoteAccountName"] != "MA Upstream" {
		t.Fatalf("seriesRichDetail library.remoteAccountName = %v, want MA Upstream", serLib["remoteAccountName"])
	}
	if booksAny, ok := serDet["books"].([]any); !ok || len(booksAny) != 1 {
		t.Fatalf("seriesRichDetail books unexpected: %+v", serDet["books"])
	} else if b0, _ := booksAny[0].(map[string]any); b0["fileDownloadUrl"] != "" {
		t.Fatalf("seriesRichDetail virtual EPUB book fileDownloadUrl = %q, want empty", b0["fileDownloadUrl"])
	}

	bkDetRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/admin/api/books/bk-rma/detail", nil)
	if bkDetRec.Code != http.StatusOK {
		t.Fatalf("bookRichDetail(bk-rma) status=%d body=%s", bkDetRec.Code, bkDetRec.Body.String())
	}
	bkDet := decodeJSONMap(t, bkDetRec)
	if bkDet["remoteAccountName"] != "MA Upstream" {
		t.Fatalf("bookRichDetail remoteAccountName = %v, want MA Upstream", bkDet["remoteAccountName"])
	}
	if bkDet["fileDownloadUrl"] != "" {
		t.Fatalf("bookRichDetail virtual EPUB fileDownloadUrl = %q, want empty", bkDet["fileDownloadUrl"])
	}
	if embBook, _ := bkDet["book"].(map[string]any); embBook["fileDownloadUrl"] != "" {
		t.Fatalf("bookRichDetail embedded book.fileDownloadUrl = %q, want empty", embBook["fileDownloadUrl"])
	}

	// 3c. [P1-3] Mixed Union library [remote_ma (#1), local (#2)]:
	//     - VirtualOnly.epub (only in remote_ma) hides OPDS acquisition, clears fileDownloadUrl, and rejects /file with 400
	//     - Both.epub (remote_ma + local) retains OPDS acquisition and fileDownloadUrl!
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-rma-u','ser-rma-u',?,'rma:su','SharedSeries','Remote MA Lib/SharedSeries',2,?,?,'s'),
      ('ser-loc-u','ser-loc-u','lib-phys-opds','loc:su','SharedSeries','Local Shelf/SharedSeries',1,?,?,'s')`,
		maLib.ID, now, now, now, now)
	if err != nil {
		t.Fatalf("insert mixed union series: %v", err)
	}
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,epub_layout,created_at,updated_at,seen_scan_id)
VALUES('bk-rma-u1','bk-rma-u1','ser-rma-u',?,'rma:u1','rma:su','','VirtualOnly.epub',0,1,'comic',?,?,'s'),
      ('bk-rma-u2','bk-rma-u2','ser-rma-u',?,'rma:u2','rma:su','','Both.epub',0,2,'comic',?,?,'s'),
      ('bk-loc-u2','bk-loc-u2','ser-loc-u','lib-phys-opds','/SharedSeries/Both.epub','loc:su','','Both.epub',4096,2,'comic',?,?,'s')`,
		maLib.ID, now, now, maLib.ID, now, now, now, now)
	if err != nil {
		t.Fatalf("insert mixed union books: %v", err)
	}
	mixedUnion, _, err := store.CreateUnionLibrary(ctx, "Mixed OPDS Union", true, []string{maLib.ID, localLib.ID})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(mixed OPDS): %v", err)
	}
	mixedSeriesList, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{mixedUnion.ID}, Unpaged: true})
	if err != nil {
		t.Fatal(err)
	}
	var sharedSeries database.Series
	for _, sr := range mixedSeriesList {
		if sr.Name == "SharedSeries" {
			sharedSeries = sr
			break
		}
	}
	if sharedSeries.ID == "" {
		t.Fatalf("SharedSeries not materialized in mixed union: %+v", mixedSeriesList)
	}
	mixedBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: sharedSeries.ID, Unpaged: true})
	if err != nil || len(mixedBooks) != 2 {
		t.Fatalf("mixed union books = %+v err=%v", mixedBooks, err)
	}
	var virtUnionBook, bothUnionBook database.Book
	for _, b := range mixedBooks {
		if err := store.RecordArchiveIndexBuild(ctx, b.ID, archive.BookVersion(b), `[]`, 10, time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if b.Name == "VirtualOnly.epub" {
			virtUnionBook = b
		} else if b.Name == "Both.epub" {
			bothUnionBook = b
		}
	}

	opdsMixed := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/opds/v1.2/series/"+sharedSeries.PublicID(), nil)
	if opdsMixed.Code != http.StatusOK {
		t.Fatalf("OPDS mixed union series status=%d body=%s", opdsMixed.Code, opdsMixed.Body.String())
	}
	opdsMixedBody := opdsMixed.Body.String()
	if strings.Contains(opdsMixedBody, "/api/v1/books/"+virtUnionBook.PublicID()+"/file") {
		t.Fatalf("OPDS mixed union must hide acquisition link for virtual-only book %s: %s", virtUnionBook.PublicID(), opdsMixedBody)
	}
	if !strings.Contains(opdsMixedBody, "/api/v1/books/"+bothUnionBook.PublicID()+"/file") {
		t.Fatalf("OPDS mixed union must retain acquisition link for physical-backed book %s: %s", bothUnionBook.PublicID(), opdsMixedBody)
	}
	if !strings.Contains(opdsMixedBody, "/opds/v1.2/books/"+virtUnionBook.PublicID()+"/pages/{pageNumber}") {
		t.Fatalf("OPDS mixed union must retain PSE stream for virtual-only book %s: %s", virtUnionBook.PublicID(), opdsMixedBody)
	}

	// Single-book OPDS & /file & bookRichDetail on virtual-only union book
	virtFileRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/api/v1/books/"+virtUnionBook.PublicID()+"/file", nil)
	if virtFileRec.Code != http.StatusBadRequest || errorCode(t, virtFileRec) != "VIRTUAL_BOOK_NO_ARCHIVE_FILE" {
		t.Fatalf("GET /file on virtual-only union book = %d %s, want 400 VIRTUAL_BOOK_NO_ARCHIVE_FILE", virtFileRec.Code, virtFileRec.Body.String())
	}
	virtDetRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/admin/api/books/"+virtUnionBook.PublicID()+"/detail", nil)
	if virtDetRec.Code != http.StatusOK {
		t.Fatalf("bookRichDetail(virtual-only union) status=%d body=%s", virtDetRec.Code, virtDetRec.Body.String())
	}
	virtDet := decodeJSONMap(t, virtDetRec)
	if virtDet["fileDownloadUrl"] != "" {
		t.Fatalf("bookRichDetail virtual-only union book fileDownloadUrl = %q, want empty", virtDet["fileDownloadUrl"])
	}
	bothDetRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/admin/api/books/"+bothUnionBook.PublicID()+"/detail", nil)
	if bothDetRec.Code != http.StatusOK {
		t.Fatalf("bookRichDetail(both union) status=%d body=%s", bothDetRec.Code, bothDetRec.Body.String())
	}
	bothDet := decodeJSONMap(t, bothDetRec)
	if bothDet["fileDownloadUrl"] != "/api/v1/books/"+bothUnionBook.PublicID()+"/file" {
		t.Fatalf("bookRichDetail physical-backed union book fileDownloadUrl = %q, want /api/v1/books/%s/file", bothDet["fileDownloadUrl"], bothUnionBook.PublicID())
	}

	// 4. libraryStorageCaps skips remote mount cover extraction.
	if hasL, hasR := libraryStorageCaps(maLib); hasL || hasR {
		t.Fatalf("libraryStorageCaps(remote_ma) = (%v, %v), want (false, false)", hasL, hasR)
	}
	if hasL, hasR := libraryStorageCaps(database.Library{
		ProviderType: database.ProviderUnion,
		UnionLayers: []database.UnionLayer{
			{ProviderType: database.ProviderLocal},
			{ProviderType: database.ProviderRemoteMA},
		},
	}); !hasL || hasR {
		t.Fatalf("libraryStorageCaps(union[local+remote_ma]) = (%v, %v), want (true, false)", hasL, hasR)
	}
	if hasL, hasR := libraryStorageCaps(
		database.Library{ProviderType: database.ProviderUnion},
		database.UnionLayerProviderSummary{ProviderType: database.ProviderLocal, Enabled: false},
		database.UnionLayerProviderSummary{ProviderType: database.ProviderWebDAV, Enabled: false},
		database.UnionLayerProviderSummary{ProviderType: database.ProviderRemoteMA, Enabled: true},
	); hasL || hasR {
		t.Fatalf("libraryStorageCaps(disabled physical + enabled remote_ma) = (%v, %v), want (false, false)", hasL, hasR)
	}

	// 5. Agent manifest includes remote_ma and suwayomi in providers.
	manifestRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/api/agent/v1/manifest", nil)
	if manifestRec.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/v1/manifest status=%d body=%s", manifestRec.Code, manifestRec.Body.String())
	}
	var manifest struct {
		Providers []string `json:"providers"`
	}
	if err := json.Unmarshal(manifestRec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if !slices.Contains(manifest.Providers, database.ProviderRemoteMA) || !slices.Contains(manifest.Providers, database.ProviderSuwayomi) {
		t.Fatalf("agent manifest providers missing remote_ma/suwayomi: %v", manifest.Providers)
	}
}

func TestUserMountableLibraryIDsAPI(t *testing.T) {
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	libA := database.Library{
		ID: "lib-internal-a", ShortID: "000000000001A", Name: "Phys A",
		ProviderType: database.ProviderLocal, RootCID: "local:" + t.TempDir(), RootPath: t.TempDir(), Enabled: true,
	}
	libB := database.Library{
		ID: "lib-internal-b", ShortID: "000000000001B", Name: "Phys B",
		ProviderType: database.ProviderLocal, RootCID: "local:" + t.TempDir(), RootPath: t.TempDir(), Enabled: true,
	}
	for _, lib := range []database.Library{libA, libB} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary %s: %v", lib.ID, err)
		}
	}

	// 1. Create restricted user passing public ShortIDs for allowedLibraryIds and mountableLibraryIds.
	//    libB is NOT in allowedLibraryIds so it must be ignored (fail-closed).
	createRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/users", map[string]any{
		"username":            "mountuser",
		"password":            "MountPass123!",
		"allLibraries":        false,
		"allowedLibraryIds":   []string{libA.ShortID},
		"mountableLibraryIds": []string{libA.ShortID, libB.ShortID},
		"allowNsfw":           false,
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create user status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created database.User
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created user: %v", err)
	}
	if !slices.Equal(created.AllowedLibraryIDs, []string{libA.ShortID}) {
		t.Fatalf("allowedLibraryIds = %v, want [%s]", created.AllowedLibraryIDs, libA.ShortID)
	}
	if !slices.Equal(created.MountableLibraryIDs, []string{libA.ShortID}) {
		t.Fatalf("mountableLibraryIds = %v, want [%s]", created.MountableLibraryIDs, libA.ShortID)
	}

	// Verify DB UserScope and authPrincipal propagation!
	dbUser, err := store.UserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	principal := principalFromUser(dbUser, "apikey", "", false)
	if !principal.userScope().CanMountLibrary(libA.ID) || principal.userScope().CanMountLibrary(libB.ID) {
		t.Fatalf("authPrincipal.userScope CanMountLibrary mismatch: A=%v B=%v",
			principal.userScope().CanMountLibrary(libA.ID), principal.userScope().CanMountLibrary(libB.ID))
	}

	// 2. Update user to allLibraries=true with explicit mountableLibraryIds=[libB.ShortID].
	updRec := doRemoteMountAdminReq(srv, cookies, http.MethodPut, "/admin/api/users/"+created.ID, map[string]any{
		"allLibraries":        true,
		"mountableLibraryIds": []string{libB.ShortID},
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update user status=%d body=%s", updRec.Code, updRec.Body.String())
	}
	var updated database.User
	if err := json.Unmarshal(updRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated user: %v", err)
	}
	if !updated.AllLibraries || !slices.Equal(updated.MountableLibraryIDs, []string{libB.ShortID}) {
		t.Fatalf("updated user = %+v, want allLibraries=true mountable=[%s]", updated, libB.ShortID)
	}

	// 3. List users returns public mountableLibraryIds.
	listRec := doRemoteMountAdminReq(srv, cookies, http.MethodGet, "/admin/api/users", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list users status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listed []database.User
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode user list: %v", err)
	}
	found := false
	for _, u := range listed {
		if u.ID == created.ID {
			found = true
			if !slices.Equal(u.MountableLibraryIDs, []string{libB.ShortID}) {
				t.Fatalf("listed user mountableLibraryIds = %v, want [%s]", u.MountableLibraryIDs, libB.ShortID)
			}
		}
	}
	if !found {
		t.Fatalf("created user %s not found in GET /admin/api/users", created.ID)
	}
}

func TestUpdateCredentialsReturnsPublicMountableLibraryIDs(t *testing.T) {
	srv, store, cookies := newRemoteMountTestServer(t, true)
	ctx := t.Context()

	libA := database.Library{
		ID: "lib_legacy_cred_a", ShortID: "000000000009A", Name: "Cred Phys A",
		ProviderType: database.ProviderLocal, RootCID: "local:" + t.TempDir(), RootPath: t.TempDir(), Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, libA); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	createRec := doRemoteMountAdminReq(srv, cookies, http.MethodPost, "/admin/api/users", map[string]any{
		"username":            "creduser",
		"password":            "OldCredPass123!",
		"allLibraries":        false,
		"allowedLibraryIds":   []string{libA.ShortID},
		"mountableLibraryIds": []string{libA.ShortID},
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create user status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created database.User
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	// Log in as creduser and call PUT /admin/api/auth/credentials.
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"creduser","password":"OldCredPass123!"}`))
	loginReq.Host = "example.test"
	loginReq.Header.Set("Origin", "http://example.test")
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("creduser login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}

	credReq := httptest.NewRequest(http.MethodPut, "/admin/api/auth/credentials", strings.NewReader(`{"currentPassword":"OldCredPass123!","newPassword":"NewCredPass456!"}`))
	credReq.Host = "example.test"
	credReq.Header.Set("Origin", "http://example.test")
	credReq.Header.Set("Content-Type", "application/json")
	credReq.Header.Set("X-FK115-User-Id", created.ID)
	for _, c := range loginRec.Result().Cookies() {
		credReq.AddCookie(c)
	}
	credRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(credRec, credReq)
	if credRec.Code != http.StatusOK {
		t.Fatalf("PUT /admin/api/auth/credentials status=%d body=%s", credRec.Code, credRec.Body.String())
	}
	var updated database.User
	if err := json.Unmarshal(credRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated credentials user: %v", err)
	}
	if !slices.Equal(updated.AllowedLibraryIDs, []string{libA.ShortID}) {
		t.Fatalf("allowedLibraryIds = %v, want public [%s]", updated.AllowedLibraryIDs, libA.ShortID)
	}
	if !slices.Equal(updated.MountableLibraryIDs, []string{libA.ShortID}) {
		t.Fatalf("mountableLibraryIds = %v, want public [%s]", updated.MountableLibraryIDs, libA.ShortID)
	}
	if strings.Contains(credRec.Body.String(), libA.ID) {
		t.Fatalf("PUT /admin/api/auth/credentials leaked internal library ID %q: %s", libA.ID, credRec.Body.String())
	}
}
