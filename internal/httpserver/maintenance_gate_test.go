package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

// TestUpgradeMaintenanceGateAndHealth covers CP-1 Regression C (HTTP maintenance state machine):
// - While UpgradeMaintenanceGate is active:
//   - GET /health & HEAD /health return 200 OK with status:"ok", upgrading:true, and progress fields.
//   - GET /api/maintenance/status returns 200 OK unauthenticated with the same payload.
//   - Browser HTML requests return 503 with Retry-After: 2, Cache-Control: no-store, smooth JS polling (no meta refresh).
//   - API/OPDS/Kobo/Agent/SSE requests return 503 JSON UPGRADE_MAINTENANCE + Retry-After: 2.
//   - GET /admin/api/settings passes through the maintenance gate to auth middleware (401 unauth, 200 admin).
//
// - Once gate.MarkReady() completes:
//   - GET /health returns upgrading:false.
//   - Browser HTML & API endpoints recover to 200 OK.
func TestUpgradeMaintenanceGateAndHealth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "maint_gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}

	gate := upgrade.NewGate(nil)
	gate.BeginUpgrade()
	gate.RegisterTask("main_db", "主库双键与排序索引升级")
	gate.UpdateSubStageProgress("main_db", "对齐归档索引版本 (3/5)", 12500, 50000, "正在构建两级排序键")

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil).WithUpgradeGate(gate)
	handler := srv.Handler()

	// 1. GET /health -> 200 OK, status="ok", upgrading=true, failed=false, zero version/codename disclosure.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), buildinfo.Version) || strings.Contains(rec.Body.String(), buildinfo.Codename) {
		t.Fatalf("GET /health leaked version/codename: %s", rec.Body.String())
	}
	var healthPayload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &healthPayload); err != nil {
		t.Fatalf("decode /health: %v", err)
	}
	if healthPayload["service"] != "mangaalpha" || healthPayload["status"] != "ok" || healthPayload["upgrading"] != true || healthPayload["failed"] != false {
		t.Fatalf("unexpected /health payload while upgrading: %+v", healthPayload)
	}
	if healthPayload["upgradeTask"] != "主库双键与排序索引升级" || healthPayload["subStage"] != "对齐归档索引版本 (3/5)" || healthPayload["phase"] != "main_db" {
		t.Fatalf("unexpected /health task/subStage/phase: %+v", healthPayload)
	}
	if int(healthPayload["rowsDone"].(float64)) != 12500 || int(healthPayload["rowsTotal"].(float64)) != 50000 || int(healthPayload["upgradePercent"].(float64)) != 25 {
		t.Fatalf("unexpected /health progress numbers: %+v", healthPayload)
	}

	// 2. HEAD /health -> 200 OK with empty body.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/health", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /health status=%d bodyLen=%d, want 200/0", rec.Code, rec.Body.Len())
	}

	// 3. Unauthenticated GET /api/maintenance/status -> 200 OK with same fields.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/maintenance/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/maintenance/status status=%d, want 200", rec.Code)
	}
	var maintPayload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &maintPayload); err != nil {
		t.Fatalf("decode /api/maintenance/status: %v", err)
	}
	if maintPayload["status"] != "ok" || maintPayload["upgrading"] != true || maintPayload["failed"] != false || maintPayload["subStage"] != "对齐归档索引版本 (3/5)" {
		t.Fatalf("unexpected /api/maintenance/status payload: %+v", maintPayload)
	}

	// 4. Browser HTML navigation -> 503 + Retry-After: 2 + Cache-Control: no-store + smooth JS polling (no meta refresh).
	htmlReq := httptest.NewRequest(http.MethodGet, "/", nil)
	htmlReq.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, htmlReq)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET / HTML status=%d, want 503", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "2" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("HTML 503 headers missing Retry-After/no-store: %+v", rec.Header())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("HTML 503 Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	htmlBody := rec.Body.String()
	if strings.Contains(strings.ToLower(htmlBody), `http-equiv="refresh"`) || strings.Contains(strings.ToLower(htmlBody), `http-equiv='refresh'`) {
		t.Fatalf("maintenance HTML must not contain <meta http-equiv=\"refresh\">")
	}
	if strings.Contains(htmlBody, "%!(") {
		t.Fatalf("maintenance HTML has broken fmt.Sprintf verb")
	}
	for _, wantSub := range []string{
		`/api/maintenance/status`,
		`12,500 / 50,000`,
		`25%`,
		`对齐归档索引版本 (3/5)`,
		`clearInterval`,
		`/admin/api/diagnostics/export`,
		`ma-auth-form`,
	} {
		if !strings.Contains(htmlBody, wantSub) {
			t.Fatalf("maintenance HTML missing %q", wantSub)
		}
	}
	if strings.Contains(htmlBody, buildinfo.Version) || strings.Contains(htmlBody, buildinfo.Codename) {
		t.Fatalf("maintenance HTML leaked version/codename")
	}

	// 5. API / OPDS / Kobo / Agent / SSE -> 503 JSON UPGRADE_MAINTENANCE + Retry-After: 2.
	for _, target := range []string{
		"/api/v1/series",
		"/opds/v1.2/catalog",
		"/kobo/test-token/v1/library/sync",
		"/api/agent/v1/manifest",
		"/api/events",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.SetBasicAuth("admin", "AdminPass123!")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s during upgrade status=%d, want 503", target, rec.Code)
		}
		if rec.Header().Get("Retry-After") != "2" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("GET %s 503 headers = %+v", target, rec.Header())
		}
		var errResp struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Error.Code != "UPGRADE_MAINTENANCE" {
			t.Fatalf("GET %s 503 body = %s err=%v", target, rec.Body.String(), err)
		}
	}

	// 6. GET /admin/api/settings passes maintenance gate but remains protected by auth middleware.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/api/settings", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /admin/api/settings during upgrade status=%d, want 401", rec.Code)
	}
	authSettingsReq := httptest.NewRequest(http.MethodGet, "/admin/api/settings", nil)
	authSettingsReq.SetBasicAuth("admin", "AdminPass123!")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, authSettingsReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET /admin/api/settings during upgrade status=%d, want 200, body=%s", rec.Code, rec.Body.String())
	}

	// 7. Complete upgrade -> /health flips to upgrading:false, shelf & API recover to 200 OK.
	gate.FinishTask("main_db", nil)
	gate.MarkReady()

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("post-upgrade GET /health status=%d", rec.Code)
	}
	healthPayload = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &healthPayload); err != nil {
		t.Fatal(err)
	}
	if healthPayload["status"] != "ok" || healthPayload["upgrading"] != false || healthPayload["failed"] != false {
		t.Fatalf("post-upgrade /health payload = %+v, want upgrading:false, failed:false", healthPayload)
	}

	seriesReq := httptest.NewRequest(http.MethodGet, "/api/v1/series", nil)
	seriesReq.SetBasicAuth("admin", "AdminPass123!")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, seriesReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("post-upgrade GET /api/v1/series status=%d, want 200, body=%s", rec.Code, rec.Body.String())
	}
}

func TestUpgradeMaintenanceGateFailureRedCardAndZeroLeak(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dataDir, "maint_failed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	diagRec, err := diagnostics.New(dataDir, false)
	if err != nil {
		t.Fatal(err)
	}

	gate := upgrade.NewGate(nil)
	gate.BeginUpgrade()
	gate.RegisterTask("main_db_upgrade", "升级主数据库索引与短 ID")
	gate.UpdateSubStageProgress("main_db_upgrade", "对齐归档索引版本 (3/5)", 2500, 10000, "aligning")

	rawFailure := errors.New("sqlite error on /var/private/secret/fake-komga-115.db: UPDATE zip_indexes SET version='x' failed")
	gate.FinishTask("main_db_upgrade", rawFailure)
	gate.MarkFailed(rawFailure)

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil).WithDiagnostics(diagRec).WithUpgradeGate(gate)
	handler := srv.Handler()

	// 1. /health and /api/maintenance/status expose failed:true & static errorCode only (zero path/SQL leak).
	for _, ep := range []string{"/health", "/api/maintenance/status"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ep, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200", ep, rec.Code)
		}
		raw := rec.Body.String()
		for _, forbidden := range []string{"/var/private", "fake-komga-115.db", "UPDATE zip_indexes", buildinfo.Version, buildinfo.Codename} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("GET %s leaked %q in body: %s", ep, forbidden, raw)
			}
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %s: %v", ep, err)
		}
		if payload["upgrading"] != false || payload["failed"] != true || payload["errorCode"] != "UPGRADE_FAILED" {
			t.Fatalf("GET %s unexpected payload: %+v", ep, payload)
		}
		if _, leakedErr := payload["error"]; leakedErr {
			t.Fatalf("GET %s must not expose raw error field: %+v", ep, payload)
		}
	}

	// 2. Browser HTML request renders red failure card without <meta refresh>, stopped=true, and zero raw error leak.
	htmlReq := httptest.NewRequest(http.MethodGet, "/", nil)
	htmlReq.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, htmlReq)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET / in failed state status=%d, want 503", rec.Code)
	}
	htmlBody := rec.Body.String()
	if strings.Contains(strings.ToLower(htmlBody), `http-equiv="refresh"`) {
		t.Fatal("failed maintenance HTML must not contain meta refresh")
	}
	for _, wantSub := range []string{`card is-failed`, `UPGRADE_FAILED`, `var stopped=true;`, `ma-auth-form`, `导出升级诊断日志`} {
		if !strings.Contains(htmlBody, wantSub) {
			t.Fatalf("failed maintenance HTML missing %q", wantSub)
		}
	}
	for _, forbidden := range []string{"/var/private", "UPDATE zip_indexes", buildinfo.Version, buildinfo.Codename} {
		if strings.Contains(htmlBody, forbidden) {
			t.Fatalf("failed maintenance HTML leaked %q", forbidden)
		}
	}

	// 3. Business API remains blocked with 503 UPGRADE_FAILED (never lets user into broken shelf).
	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/series", nil)
	apiReq.SetBasicAuth("admin", "AdminPass123!")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, apiReq)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"UPGRADE_FAILED"`) {
		t.Fatalf("API in failed state = %d %s, want 503 UPGRADE_FAILED", rec.Code, rec.Body.String())
	}
}

// TestMaintenanceDiagnosticsExportZeroWriteLockConcurrency proves that while an
// external SQLite connection holds an uncommitted BEGIN IMMEDIATE write lock on
// the main database, maintenance/failed-state GET & POST /admin/api/diagnostics/export
// authenticate via the isolated ReadOnlyAuthDB with zero writes and return within <300ms.
func TestMaintenanceDiagnosticsExportZeroWriteLockConcurrency(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "write_lock_export.db")

	store, err := database.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	subUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader", Password: "ReaderPass123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	adminCookieTok, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "admin", true, "TestBrowser")
	if err != nil {
		t.Fatal(err)
	}
	subCookieTok, _, err := store.CreateSessionForUser(ctx, subUser.ID, subUser.Username, true, "TestBrowser")
	if err != nil {
		t.Fatal(err)
	}
	// Backdate admin session's last_seen_at by 10 days so a regular ValidateSession
	// call would attempt UPDATE auth_sessions and block on the write lock!
	oldSeen := time.Now().UTC().Add(-10 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at=? WHERE user_id=?`, oldSeen, database.PrimaryAdminUserID); err != nil {
		t.Fatal(err)
	}

	var sessionsBefore int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions`).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}

	diagRec, err := diagnostics.New(dataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	diagRec.Record(diagnostics.Event{
		Level:     diagnostics.LevelError,
		Component: "app",
		Stage:     "startup",
		Action:    "upgrade_failed",
		Code:      "DB_ERROR",
		Detail:    "synthetic diagnostic failure record",
	})

	gate := upgrade.NewGate(nil)
	gate.BeginUpgrade()
	gate.RegisterTask("main_db_upgrade", "升级主数据库索引与短 ID")
	gate.UpdateSubStageProgress("main_db_upgrade", "对齐归档索引版本 (3/5)", 100, 1000, "aligning")
	gate.MarkFailed(errors.New("disk full at /tmp/private/upgrade.db"))

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: dataDir}, nil).
		WithDiagnostics(diagRec).
		WithUpgradeGate(gate)
	handler := srv.Handler()

	// Hold an uncommitted BEGIN IMMEDIATE exclusive write lock via an external SQLite handle.
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()

	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("locker BEGIN IMMEDIATE: %v", err)
	}
	defer func() { _ = lockTx.Rollback() }()
	if _, err := lockTx.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES('test_write_lock_holder', '1', '2026-01-01T00:00:00Z')
ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatalf("locker write to acquire WAL write lock: %v", err)
	}
	// Prove the exclusive SQLite write lock is genuinely held right now.
	probe, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(10)"))
	if err != nil {
		t.Fatal(err)
	}
	_, probeErr := probe.ExecContext(ctx, `INSERT OR REPLACE INTO settings(key,value,updated_at) VALUES('probe','1','2026-01-01T00:00:00Z')`)
	_ = probe.Close()
	if probeErr == nil || !strings.Contains(strings.ToLower(probeErr.Error()), "locked") {
		t.Fatalf("expected concurrent writer to hit SQLITE_BUSY while locker holds write lock, got: %v", probeErr)
	}

	// 1. Logged-in admin Cookie GET /admin/api/diagnostics/export -> <300ms, 200 OK, sanitized report.
	t.Run("admin_cookie_get_under_write_lock", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/api/diagnostics/export", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminCookieTok})
		start := time.Now()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		elapsed := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET with admin cookie status=%d body=%s", rec.Code, rec.Body.String())
		}
		if elapsed >= 300*time.Millisecond {
			t.Fatalf("GET with admin cookie took %v, exceeded 300ms write-lock budget", elapsed)
		}
		if !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment;") {
			t.Fatalf("missing attachment Content-Disposition: %q", rec.Header().Get("Content-Disposition"))
		}
		body := rec.Body.String()
		for _, want := range []string{"# MangaAlpha Diagnostic Report", "## Startup Upgrade Gate", "failed=true", "errorCode=UPGRADE_FAILED", "[redacted-path]", "synthetic diagnostic failure record"} {
			if !strings.Contains(body, want) {
				t.Fatalf("exported diagnostics missing %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, "/tmp/private/upgrade.db") {
			t.Fatalf("exported diagnostics leaked raw path:\n%s", body)
		}
	})

	// 2. Logged-in admin Basic Auth GET /admin/api/diagnostics/export -> <300ms, 200 OK.
	t.Run("admin_basic_get_under_write_lock", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/api/diagnostics/export", nil)
		req.SetBasicAuth("admin", "AdminPass123!")
		start := time.Now()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		elapsed := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET with admin Basic status=%d body=%s", rec.Code, rec.Body.String())
		}
		if elapsed >= 300*time.Millisecond {
			t.Fatalf("GET with admin Basic took %v, exceeded 300ms write-lock budget", elapsed)
		}
	})

	// 3. Unauthenticated GET -> 401; non-admin Cookie GET -> 403.
	t.Run("unauth_and_non_admin_get", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/api/diagnostics/export", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET status=%d, want 401", rec.Code)
		}

		subReq := httptest.NewRequest(http.MethodGet, "/admin/api/diagnostics/export", nil)
		subReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: subCookieTok})
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, subReq)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin cookie GET status=%d, want 403", rec.Code)
		}
	})

	// 4. Unauthenticated browser admin credentials POST (JSON & form-urlencoded) -> <300ms, 200 OK, zero Set-Cookie.
	t.Run("admin_post_json_and_form_under_write_lock", func(t *testing.T) {
		// JSON body
		req := httptest.NewRequest(http.MethodPost, "/admin/api/diagnostics/export", bytes.NewBufferString(`{"username":"admin","password":"AdminPass123!"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.10:12345"
		start := time.Now()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		elapsed := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST JSON admin status=%d body=%s", rec.Code, rec.Body.String())
		}
		if elapsed >= 300*time.Millisecond {
			t.Fatalf("POST JSON admin took %v, exceeded 300ms write-lock budget", elapsed)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("POST diagnostics export must not issue session cookies: %+v", rec.Result().Cookies())
		}
		if !strings.Contains(rec.Body.String(), "## Startup Upgrade Gate") {
			t.Fatalf("POST JSON response missing upgrade gate diagnostics:\n%s", rec.Body.String())
		}

		// Form-urlencoded body
		form := url.Values{"username": {"admin"}, "password": {"AdminPass123!"}}
		formReq := httptest.NewRequest(http.MethodPost, "/admin/api/diagnostics/export", strings.NewReader(form.Encode()))
		formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		formReq.RemoteAddr = "198.51.100.11:12345"
		start = time.Now()
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, formReq)
		elapsed = time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST form admin status=%d body=%s", rec.Code, rec.Body.String())
		}
		if elapsed >= 300*time.Millisecond {
			t.Fatalf("POST form admin took %v, exceeded 300ms write-lock budget", elapsed)
		}
	})

	// 5. Cross-origin CSRF rejected (403), wrong password (401), non-admin user (403), repeated failures -> 429.
	t.Run("csrf_wrong_pass_non_admin_and_rate_limit", func(t *testing.T) {
		csrfReq := httptest.NewRequest(http.MethodPost, "http://bookshelf.local/admin/api/diagnostics/export", bytes.NewBufferString(`{"username":"admin","password":"AdminPass123!"}`))
		csrfReq.Header.Set("Content-Type", "application/json")
		csrfReq.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, csrfReq)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross-origin POST status=%d, want 403", rec.Code)
		}

		subReq := httptest.NewRequest(http.MethodPost, "/admin/api/diagnostics/export", bytes.NewBufferString(`{"username":"reader","password":"ReaderPass123!"}`))
		subReq.Header.Set("Content-Type", "application/json")
		subReq.RemoteAddr = "198.51.100.20:12345"
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, subReq)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin POST status=%d, want 403", rec.Code)
		}

		// Trigger brute-force rate limit from an isolated client IP.
		for attempt := 1; attempt <= authFailThreshold; attempt++ {
			badReq := httptest.NewRequest(http.MethodPost, "/admin/api/diagnostics/export", bytes.NewBufferString(`{"username":"admin","password":"WrongPassword!"}`))
			badReq.Header.Set("Content-Type", "application/json")
			badReq.RemoteAddr = "198.51.100.99:54321"
			rec = httptest.NewRecorder()
			handler.ServeHTTP(rec, badReq)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("wrong password attempt %d status=%d, want 401", attempt, rec.Code)
			}
		}
		blockedReq := httptest.NewRequest(http.MethodPost, "/admin/api/diagnostics/export", bytes.NewBufferString(`{"username":"admin","password":"AdminPass123!"}`))
		blockedReq.Header.Set("Content-Type", "application/json")
		blockedReq.RemoteAddr = "198.51.100.99:54321"
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, blockedReq)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("post-threshold POST status=%d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("429 response missing Retry-After header")
		}
	})

	// Release external write lock and verify ZERO auth_sessions rows were added or modified.
	_ = lockTx.Rollback()
	var sessionsAfter int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions`).Scan(&sessionsAfter); err != nil {
		t.Fatal(err)
	}
	if sessionsAfter != sessionsBefore {
		t.Fatalf("auth_sessions count mutated during read-only maintenance export: before=%d after=%d", sessionsBefore, sessionsAfter)
	}
	var seenAfter string
	if err := store.DB().QueryRowContext(ctx, `SELECT last_seen_at FROM auth_sessions WHERE user_id=?`, database.PrimaryAdminUserID).Scan(&seenAfter); err != nil {
		t.Fatal(err)
	}
	if seenAfter != oldSeen {
		t.Fatalf("auth_sessions.last_seen_at was unexpectedly mutated: before=%q after=%q", oldSeen, seenAfter)
	}
}
