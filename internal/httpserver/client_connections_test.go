package httpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

const clientConnsAPI = "/admin/api/me/client-connections"

func newClientConnTestServer(t *testing.T, claimAdmin bool) (*Server, *database.Store) {
	t.Helper()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if claimAdmin {
		if _, err := store.ClaimAdmin(t.Context(), "owner", v33TestPassword); err != nil {
			t.Fatal(err)
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(store, oneonefive.New(store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{}, logger)
	return srv, store
}

func serveReq(t *testing.T, srv *Server, req *http.Request, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: status=%d, want %d: %s", req.Method, req.URL.String(), rec.Code, wantStatus, rec.Body.String())
	}
	return rec
}

func sessionCookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("missing %s cookie in response", sessionCookieName)
	return nil
}

func TestSessionDeviceIDBindingAndDeviceUserAgentHTTP(t *testing.T) {
	srv, store := newClientConnTestServer(t, false)

	// 1. Initial admin setup binds deviceId from X-FK115-Device-Id onto the newly created session.
	setupReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/setup", strings.NewReader(`{"username":"owner","password":"`+v33TestPassword+`"}`))
	setupReq.Header.Set("X-FK115-Device-Id", "setup-dev-01")
	setupReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0) Chrome/128.0")
	setupRec := serveReq(t, srv, setupReq, http.StatusCreated)
	setupCookie := sessionCookieFrom(t, setupRec)

	sessReq := httptest.NewRequest(http.MethodGet, "/admin/api/auth/sessions", nil)
	sessReq.AddCookie(setupCookie)
	sessions := decodeV33[[]database.AuthSession](t, serveReq(t, srv, sessReq, http.StatusOK))
	if len(sessions) != 1 || sessions[0].DeviceID != "setup-dev-01" {
		t.Fatalf("setup session = %+v, want deviceId=setup-dev-01", sessions)
	}

	// 2. Login with device cookie binds deviceId immediately.
	bob, err := store.CreateUser(t.Context(), database.CreateUserInput{Username: "bob", Password: v33TestPassword, AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	loginWithDev := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"bob","password":"`+v33TestPassword+`","remember":true}`))
	loginWithDev.AddCookie(&http.Cookie{Name: deviceCookieName, Value: "bob-laptop"})
	loginWithDev.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X) Safari/605.1.15")
	bobCookie1 := sessionCookieFrom(t, serveReq(t, srv, loginWithDev, http.StatusOK))

	listBobSess := func(ck *http.Cookie) []database.AuthSession {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/api/auth/sessions", nil)
		req.AddCookie(ck)
		return decodeV33[[]database.AuthSession](t, serveReq(t, srv, req, http.StatusOK))
	}
	bobSessions := listBobSess(bobCookie1)
	if len(bobSessions) != 1 || bobSessions[0].DeviceID != "bob-laptop" {
		t.Fatalf("login-bound session = %+v", bobSessions)
	}

	// 3. Login WITHOUT device ID starts unbound, then POST /admin/api/me/devices/register
	// returns userAgent AND binds the new deviceId onto the active session.
	loginNoDev := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", strings.NewReader(`{"username":"bob","password":"`+v33TestPassword+`","remember":true}`))
	loginNoDev.Header.Set("User-Agent", "BooxBrowser/2.0")
	bobCookie2 := sessionCookieFrom(t, serveReq(t, srv, loginNoDev, http.StatusOK))

	regReq := httptest.NewRequest(http.MethodPost, devicesAPI+"/register", strings.NewReader(`{"deviceId":"bob-boox","label":"Boox Leaf","isEink":true}`))
	regReq.AddCookie(bobCookie2)
	regReq.Header.Set("User-Agent", "BooxBrowser/2.0")
	regDev := decodeV33[database.UserDevice](t, serveReq(t, srv, regReq, http.StatusOK))
	if regDev.DeviceID != "bob-boox" || regDev.UserAgent != "BooxBrowser/2.0" {
		t.Fatalf("registered device = %+v", regDev)
	}

	// Verify GET /admin/api/me/devices and PATCH expose userAgent.
	devListReq := httptest.NewRequest(http.MethodGet, devicesAPI, nil)
	devListReq.AddCookie(bobCookie2)
	devListReq.Header.Set("X-FK115-Device-Id", "bob-boox")
	devList := decodeV33[[]database.UserDevice](t, serveReq(t, srv, devListReq, http.StatusOK))
	if len(devList) != 1 || devList[0].UserAgent != "BooxBrowser/2.0" {
		t.Fatalf("GET /me/devices = %+v", devList)
	}
	patchDevReq := httptest.NewRequest(http.MethodPatch, devicesAPI+"/bob-boox", strings.NewReader(`{"label":"Boox Leaf 2"}`))
	patchDevReq.AddCookie(bobCookie2)
	patchedDev := decodeV33[database.UserDevice](t, serveReq(t, srv, patchDevReq, http.StatusOK))
	if patchedDev.UserAgent != "BooxBrowser/2.0" || patchedDev.Label != "Boox Leaf 2" {
		t.Fatalf("PATCH /me/devices = %+v", patchedDev)
	}

	// Confirm session2 is now bound to bob-boox.
	findCurrent := func(items []database.AuthSession) database.AuthSession {
		for _, item := range items {
			if item.Current {
				return item
			}
		}
		t.Fatalf("current session not found in %+v", items)
		return database.AuthSession{}
	}
	if cur := findCurrent(listBobSess(bobCookie2)); cur.DeviceID != "bob-boox" {
		t.Fatalf("session after device register = %+v, want deviceId=bob-boox", cur)
	}

	// 4. Subsequent authenticated request carrying a new X-FK115-Device-Id re-binds the session.
	meReq := httptest.NewRequest(http.MethodGet, "/admin/api/me", nil)
	meReq.AddCookie(bobCookie1)
	meReq.Header.Set("X-FK115-Device-Id", "bob-desktop-new")
	serveReq(t, srv, meReq, http.StatusOK)
	if cur := findCurrent(listBobSess(bobCookie1)); cur.DeviceID != "bob-desktop-new" {
		t.Fatalf("session after subsequent request with new device header = %+v", cur)
	}

	// 5. Deleting a device clears device_id on the bound session.
	delReq := httptest.NewRequest(http.MethodDelete, devicesAPI+"/bob-boox", nil)
	delReq.AddCookie(bobCookie2)
	delReq.AddCookie(&http.Cookie{Name: deviceCookieName, Value: "bob-boox"})
	serveReq(t, srv, delReq, http.StatusNoContent)

	if cur := findCurrent(listBobSess(bobCookie2)); cur.DeviceID != "" {
		t.Fatalf("session after deleting device must clear deviceId, got %+v", cur)
	}
	_ = bob
}

func TestClientConnectionsTrackingThrottleAndCRUDHTTP(t *testing.T) {
	srv, store := newClientConnTestServer(t, true)
	ctx := t.Context()

	alice, err := store.CreateUser(ctx, database.CreateUserInput{Username: "alice", Password: v33TestPassword, AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(ctx, database.CreateUserInput{Username: "bob", Password: v33TestPassword, AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}

	// Create session cookies for alice and bob so management queries don't generate Basic Auth connection entries.
	aliceSess, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, true, "Alice Web")
	if err != nil {
		t.Fatal(err)
	}
	bobSess, _, err := store.CreateSessionForUser(ctx, bob.ID, bob.Username, true, "Bob Web")
	if err != nil {
		t.Fatal(err)
	}
	adminSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Owner Web")
	if err != nil {
		t.Fatal(err)
	}

	rawKeyKomga, keyKomga, err := store.CreateAPIKeyForUser(ctx, alice.ID, "Mihon Pixel")
	if err != nil {
		t.Fatal(err)
	}
	rawKeyAgent, keyAgent, err := store.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "AI Agent Key")
	if err != nil {
		t.Fatal(err)
	}

	listConns := func(sessToken string) []database.ClientConnection {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, clientConnsAPI, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessToken})
		rec := serveReq(t, srv, req, http.StatusOK)
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("Cache-Control = %q, want private, no-store", cc)
		}
		return decodeV33[[]database.ClientConnection](t, rec)
	}

	// Unauthenticated request rejected.
	serveReq(t, srv, httptest.NewRequest(http.MethodGet, clientConnsAPI, nil), http.StatusUnauthorized)

	// 1. X-API-Key request on Komga API records apikey connection with exact key metadata.
	komgaReq := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
	komgaReq.Header.Set("X-API-Key", rawKeyKomga)
	komgaReq.Header.Set("User-Agent", "Mihon/0.16.5 (Android 14)")
	komgaReq.Header.Set("X-FK115-Device-Id", "pixel-mihon-01")
	serveReq(t, srv, komgaReq, http.StatusOK)

	// 2. HTTP Basic Auth request on OPDS records basic connection.
	opdsReq := httptest.NewRequest(http.MethodGet, "/api/opds/v1.2", nil)
	opdsReq.SetBasicAuth("alice", v33TestPassword)
	opdsReq.Header.Set("User-Agent", "KOReader/2024.07")
	serveReq(t, srv, opdsReq, http.StatusOK)

	// 3. Authorization: Bearer request on Agent API records agent connection for admin.
	agentReq := httptest.NewRequest(http.MethodGet, "/api/agent/v1/overview", nil)
	agentReq.Header.Set("Authorization", "Bearer "+rawKeyAgent)
	agentReq.Header.Set("User-Agent", "curl/8.6.0")
	serveReq(t, srv, agentReq, http.StatusOK)

	adminConns := listConns(adminSess)
	if len(adminConns) != 1 || adminConns[0].AuthKind != "apikey" ||
		adminConns[0].APIKeyID != keyAgent.ID || adminConns[0].APIKeyName != "AI Agent Key" ||
		adminConns[0].APIKeyPrefix != keyAgent.KeyPrefix ||
		adminConns[0].LastPathKind != "agent" || adminConns[0].Label != "AI Agent 客户端" {
		t.Fatalf("admin agent connection = %+v", adminConns)
	}

	aliceConns := listConns(aliceSess)
	if len(aliceConns) != 2 {
		t.Fatalf("expected 2 connections for alice, got %+v", aliceConns)
	}
	var mihonConn, opdsConn database.ClientConnection
	for _, c := range aliceConns {
		switch c.AuthKind {
		case "apikey":
			mihonConn = c
		case "basic":
			opdsConn = c
		}
	}
	if mihonConn.APIKeyID != keyKomga.ID || mihonConn.APIKeyName != "Mihon Pixel" || mihonConn.APIKeyPrefix != keyKomga.KeyPrefix ||
		mihonConn.Label != "Mihon" || mihonConn.LastPathKind != "komga" || mihonConn.UserAgent != "Mihon/0.16.5 (Android 14)" {
		t.Fatalf("unexpected mihonConn: %+v", mihonConn)
	}
	if opdsConn.AuthKind != "basic" || opdsConn.APIKeyID != "" || opdsConn.Label != "KOReader" || opdsConn.LastPathKind != "opds" {
		t.Fatalf("unexpected opdsConn: %+v", opdsConn)
	}

	// Bob must not see or modify Alice's client connections.
	if bobConns := listConns(bobSess); len(bobConns) != 0 {
		t.Fatalf("bob saw alice's connections: %+v", bobConns)
	}
	bobPatch := httptest.NewRequest(http.MethodPatch, clientConnsAPI+"/"+mihonConn.ID, strings.NewReader(`{"label":"Nope"}`))
	bobPatch.AddCookie(&http.Cookie{Name: sessionCookieName, Value: bobSess})
	serveReq(t, srv, bobPatch, http.StatusNotFound)
	bobDel := httptest.NewRequest(http.MethodDelete, clientConnsAPI+"/"+mihonConn.ID, nil)
	bobDel.AddCookie(&http.Cookie{Name: sessionCookieName, Value: bobSess})
	serveReq(t, srv, bobDel, http.StatusNotFound)

	// 4. PATCH rename validation, persistence across subsequent reconnects, and blank reset.
	tooLong := httptest.NewRequest(http.MethodPatch, clientConnsAPI+"/"+mihonConn.ID, strings.NewReader(`{"label":"`+strings.Repeat("字", 121)+`"}`))
	tooLong.AddCookie(&http.Cookie{Name: sessionCookieName, Value: aliceSess})
	tooLongRec := serveReq(t, srv, tooLong, http.StatusBadRequest)
	var errBody struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(tooLongRec.Body.Bytes(), &errBody)
	if errBody.Error != "INVALID_DEVICE_LABEL" {
		t.Fatalf("expected INVALID_DEVICE_LABEL, got %q (%s)", errBody.Error, tooLongRec.Body.String())
	}

	patchReq := httptest.NewRequest(http.MethodPatch, clientConnsAPI+"/"+mihonConn.ID, strings.NewReader(`{"label":"Pixel 8 Mihon"}`))
	patchReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: aliceSess})
	patched := decodeV33[database.ClientConnection](t, serveReq(t, srv, patchReq, http.StatusOK))
	if patched.Label != "Pixel 8 Mihon" || patched.APIKeyName != "Mihon Pixel" || patched.APIKeyPrefix != keyKomga.KeyPrefix {
		t.Fatalf("patched connection = %+v", patched)
	}

	// 5. Verify 5-minute write throttling: backdate last_seen_at in DB, send request -> stays throttled.
	const sentinelTime = "2020-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `UPDATE auth_client_connections SET last_seen_at=? WHERE id=?`, sentinelTime, mihonConn.ID); err != nil {
		t.Fatal(err)
	}
	throttledReq := httptest.NewRequest(http.MethodGet, "/api/v1/series", nil)
	throttledReq.Header.Set("X-API-Key", rawKeyKomga)
	throttledReq.Header.Set("User-Agent", "Mihon/0.16.6 (Android 14)")
	throttledReq.Header.Set("X-FK115-Device-Id", "pixel-mihon-01")
	serveReq(t, srv, throttledReq, http.StatusOK)

	var seenAfterThrottle string
	if err := store.DB().QueryRowContext(ctx, `SELECT last_seen_at FROM auth_client_connections WHERE id=?`, mihonConn.ID).Scan(&seenAfterThrottle); err != nil {
		t.Fatal(err)
	}
	if seenAfterThrottle != sentinelTime {
		t.Fatalf("expected write to be throttled within 5 minutes, last_seen_at changed to %q", seenAfterThrottle)
	}

	// Backdate throttle map entry past 5 minutes -> next request writes and preserves custom label!
	srv.clientConnSeenMu.Lock()
	for k, ts := range srv.clientConnSeen {
		if strings.HasPrefix(k, alice.ID+"\x00apikey\x00"+keyKomga.ID+"\x00") {
			srv.clientConnSeen[k] = ts.Add(-6 * time.Minute)
		}
	}
	srv.clientConnSeenMu.Unlock()

	afterWindowReq := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
	afterWindowReq.Header.Set("X-API-Key", rawKeyKomga)
	afterWindowReq.Header.Set("User-Agent", "Mihon/0.16.6 (Android 14)")
	afterWindowReq.Header.Set("X-FK115-Device-Id", "pixel-mihon-01")
	serveReq(t, srv, afterWindowReq, http.StatusOK)

	for _, c := range listConns(aliceSess) {
		if c.ID == mihonConn.ID {
			if c.LastSeenAt == sentinelTime {
				t.Fatalf("expected last_seen_at refresh after 5-minute window")
			}
			if c.Label != "Pixel 8 Mihon" || c.UserAgent != "Mihon/0.16.6 (Android 14)" {
				t.Fatalf("custom label or UA mismatch after refresh: %+v", c)
			}
		}
	}

	// 6. DELETE clears throttle so the very next request from that client immediately re-records.
	delOPDS := httptest.NewRequest(http.MethodDelete, clientConnsAPI+"/"+opdsConn.ID, nil)
	delOPDS.AddCookie(&http.Cookie{Name: sessionCookieName, Value: aliceSess})
	serveReq(t, srv, delOPDS, http.StatusNoContent)

	if len(listConns(aliceSess)) != 1 {
		t.Fatalf("expected 1 connection after deleting OPDS record")
	}

	opdsReconnect := httptest.NewRequest(http.MethodGet, "/api/opds/v1.2", nil)
	opdsReconnect.SetBasicAuth("alice", v33TestPassword)
	opdsReconnect.Header.Set("User-Agent", "KOReader/2024.07")
	serveReq(t, srv, opdsReconnect, http.StatusOK)

	relisted := listConns(aliceSess)
	if len(relisted) != 2 {
		t.Fatalf("expected immediate re-record after DELETE cleared throttle, got %+v", relisted)
	}

	// 7. Revoking API key via HTTP DELETE automatically cascades & removes its client connections.
	revokeReq := httptest.NewRequest(http.MethodDelete, "/admin/api/auth/api-keys/"+keyKomga.ID, nil)
	revokeReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: aliceSess})
	serveReq(t, srv, revokeReq, http.StatusNoContent)

	afterRevoke := listConns(aliceSess)
	if len(afterRevoke) != 1 || afterRevoke[0].AuthKind != "basic" {
		t.Fatalf("expected API key client connection removed on key revoke, got %+v", afterRevoke)
	}
}

func TestClientConnectionBurstLimitPerAccountHTTP(t *testing.T) {
	srv, store := newClientConnTestServer(t, true)
	ctx := t.Context()
	adminID := database.PrimaryAdminUserID
	adminKey, key, err := store.CreateAPIKeyForUser(ctx, adminID, "Owner client")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateUser(ctx, database.CreateUserInput{Username: "reader", Password: v33TestPassword})
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := store.CreateAPIKeyForUser(ctx, other.ID, "Reader client")
	if err != nil {
		t.Fatal(err)
	}
	visit := func(rawKey, deviceID, userAgent string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		req.Header.Set("X-API-Key", rawKey)
		req.Header.Set("X-FK115-Device-Id", deviceID)
		req.Header.Set("User-Agent", userAgent)
		serveReq(t, srv, req, http.StatusOK)
	}
	assertCount := func(userID string, want int) {
		t.Helper()
		conns, err := store.ListClientConnectionsForUser(ctx, userID)
		if err != nil || len(conns) != want {
			t.Fatalf("connection count = %d, want %d (err=%v)", len(conns), want, err)
		}
	}

	for i := range 18 {
		visit(adminKey, fmt.Sprintf("device-%02d", i), "Reader/1")
	}
	assertCount(adminID, 16)
	visit(otherKey, "device-16", "Reader/1")
	assertCount(other.ID, 1)

	// An existing fingerprint can refresh when its own cooldown ends, even in a full burst window.
	srv.clientConnSeenMu.Lock()
	srv.clientConnSeen[adminID+"\x00apikey\x00"+key.ID+"\x00dev:device-00"] = time.Now().Add(-6 * time.Minute)
	srv.clientConnSeenMu.Unlock()
	visit(adminKey, "device-00", "Reader/2")
	assertCount(adminID, 16)
	var agent string
	if err := store.DB().QueryRowContext(ctx, `SELECT user_agent FROM auth_client_connections WHERE user_id=? AND client_fingerprint='dev:device-00'`, adminID).Scan(&agent); err != nil || agent != "Reader/2" {
		t.Fatalf("existing connection user agent = %q, want Reader/2 (err=%v)", agent, err)
	}

	srv.clientConnSeenMu.Lock()
	window := srv.clientConnNewWindows[adminID]
	window.start = window.start.Add(-6 * time.Minute)
	srv.clientConnNewWindows[adminID] = window
	srv.clientConnSeenMu.Unlock()
	visit(adminKey, "device-16", "Reader/1")
	assertCount(adminID, 17)

	srv.clearClientConnectionThrottleForUser(adminID)
	srv.clientConnSeenMu.Lock()
	_, adminWindowRetained := srv.clientConnNewWindows[adminID]
	_, otherWindowRetained := srv.clientConnNewWindows[other.ID]
	srv.clientConnSeenMu.Unlock()
	if adminWindowRetained || !otherWindowRetained {
		t.Fatalf("clearing admin throttle retained admin window=%v, retained other window=%v", adminWindowRetained, otherWindowRetained)
	}
}

func TestRejectedRequestsLeaveDeviceAndClientConnectionsUntouched(t *testing.T) {
	srv, store := newClientConnTestServer(t, true)
	ctx := t.Context()
	userID := database.PrimaryAdminUserID
	rawSession, _, err := store.CreateSessionForUser(ctx, userID, "owner", true, "Test Browser")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BindSessionDeviceID(ctx, rawSession, userID, "original-device"); err != nil {
		t.Fatal(err)
	}
	rawKey, _, err := store.CreateAPIKeyForUser(ctx, userID, "Test client")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		status int
	}{
		{"session", http.StatusForbidden},
		{"session", http.StatusConflict},
		{"basic", http.StatusForbidden},
		{"basic", http.StatusConflict},
		{"apikey", http.StatusConflict},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.method, tc.status), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, devicesAPI+"/register", nil)
			req.Header.Set("X-FK115-Device-Id", "rejected-device")
			if tc.status == http.StatusForbidden {
				req.Header.Set("Origin", "https://unrelated.example")
			} else {
				req.Header.Set("X-FK115-User-Id", "different-user")
			}
			switch tc.method {
			case "session":
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawSession})
			case "basic":
				req.SetBasicAuth("owner", v33TestPassword)
			case "apikey":
				req.Header.Set("X-API-Key", rawKey)
			}
			serveReq(t, srv, req, tc.status)
			sess, ok, err := store.ValidateSession(t.Context(), rawSession)
			if err != nil || !ok || sess.DeviceID != "original-device" {
				t.Fatalf("session device = %q, want original-device (ok=%v, err=%v)", sess.DeviceID, ok, err)
			}
			conns, err := store.ListClientConnectionsForUser(t.Context(), userID)
			if err != nil || len(conns) != 0 {
				t.Fatalf("connection count after rejection = %d, want 0 (err=%v)", len(conns), err)
			}
		})
	}
}
