package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
)

// TestUpgradeMaintenanceGateAndHealth covers CP-1 Regression C (HTTP maintenance state machine):
// - While UpgradeMaintenanceGate is active:
//   - GET /health & HEAD /health return 200 OK with status:"ok", upgrading:true, and progress fields.
//   - GET /api/maintenance/status returns 200 OK unauthenticated with the same payload.
//   - Browser HTML requests return 503 with Retry-After: 2, Cache-Control: no-store, and maintenance HTML.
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
	gate.UpdateProgress("main_db", 120, 500, "正在构建两级排序键")

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil).WithUpgradeGate(gate)
	handler := srv.Handler()

	// 1. GET /health -> 200 OK, status="ok", upgrading=true, zero version/codename disclosure.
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
	if healthPayload["service"] != "mangaalpha" || healthPayload["status"] != "ok" || healthPayload["upgrading"] != true {
		t.Fatalf("unexpected /health payload while upgrading: %+v", healthPayload)
	}
	if healthPayload["upgradeTask"] != "主库双键与排序索引升级" || healthPayload["phase"] != "main_db" {
		t.Fatalf("unexpected /health task/phase: %+v", healthPayload)
	}
	if int(healthPayload["rowsDone"].(float64)) != 120 || int(healthPayload["rowsTotal"].(float64)) != 500 || int(healthPayload["upgradePercent"].(float64)) != 24 {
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
	if maintPayload["status"] != "ok" || maintPayload["upgrading"] != true {
		t.Fatalf("unexpected /api/maintenance/status payload: %+v", maintPayload)
	}

	// 4. Browser HTML navigation -> 503 + Retry-After: 2 + Cache-Control: no-store + Chinese HTML card.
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
	for _, wantSub := range []string{`<meta http-equiv="refresh" content="2">`, `/health`, "120 / 500", "24%"} {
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
	if healthPayload["status"] != "ok" || healthPayload["upgrading"] != false {
		t.Fatalf("post-upgrade /health payload = %+v, want upgrading:false", healthPayload)
	}

	seriesReq := httptest.NewRequest(http.MethodGet, "/api/v1/series", nil)
	seriesReq.SetBasicAuth("admin", "AdminPass123!")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, seriesReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("post-upgrade GET /api/v1/series status=%d, want 200, body=%s", rec.Code, rec.Body.String())
	}
}
