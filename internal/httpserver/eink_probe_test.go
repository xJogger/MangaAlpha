package httpserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

func TestPostEinkProbeAuthCSRFSizeLimitAndExport(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader",
		Password: v33TestPassword,
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := diagnostics.New(dir, false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(store, oneonefive.New(store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: dir}, logger).WithDiagnostics(rec)
	handler := srv.Handler()

	serve := func(req *http.Request, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != wantStatus {
			t.Fatalf("%s %s: status=%d want %d, body=%s", req.Method, req.URL.Path, w.Code, wantStatus, w.Body.String())
		}
		return w
	}
	doBasic := func(user, method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user != "" {
			req.SetBasicAuth(user, v33TestPassword)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		return serve(req, wantStatus)
	}

	// 1. Unauthenticated caller must receive 401.
	doBasic("", http.MethodPost, "/api/v1/eink/probe", `{"deviceId":"d1","report":"ok"}`, http.StatusUnauthorized)

	// 2. Cross-origin CSRF attempt with authenticated user must receive 403.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://bookshelf.local/api/v1/eink/probe", strings.NewReader(`{"deviceId":"d1","report":"ok"}`))
	csrfReq.SetBasicAuth("reader", v33TestPassword)
	csrfReq.Header.Set("Origin", "https://evil.example")
	serve(csrfReq, http.StatusForbidden)

	// 3. Missing required fields return 400.
	doBasic("reader", http.MethodPost, "/api/v1/eink/probe", `{"deviceId":"","report":"abc"}`, http.StatusBadRequest)
	doBasic("reader", http.MethodPost, "/api/v1/eink/probe", `{"deviceId":"dev1","report":"   "}`, http.StatusBadRequest)

	// 4. Body exceeding 64 KiB is rejected with 413 PAYLOAD_TOO_LARGE.
	oversized := `{"deviceId":"dev-big","label":"Big","report":"` + strings.Repeat("x", 65*1024) + `"}`
	overRec := doBasic("reader", http.MethodPost, "/api/v1/eink/probe", oversized, http.StatusRequestEntityTooLarge)
	if !strings.Contains(overRec.Body.String(), "PAYLOAD_TOO_LARGE") {
		t.Fatalf("unexpected oversized response: %s", overRec.Body.String())
	}

	// 5. Regular non-admin logged-in user can submit a valid multiline probe with same-origin header.
	payload := map[string]string{
		"deviceId": "boox-leaf-3",
		"label":    "BOOX Leaf3",
		"report":   "vendor=Onyx\nmode=A2\nleak=https://user:pass@nas.local/secret token=abc123456\nline=final",
	}
	rawPayload, _ := json.Marshal(payload)
	sameOriginReq := httptest.NewRequest(http.MethodPost, "http://bookshelf.local/api/v1/eink/probe", strings.NewReader(string(rawPayload)))
	sameOriginReq.SetBasicAuth("reader", v33TestPassword)
	sameOriginReq.Header.Set("Origin", "http://bookshelf.local")
	sameOriginReq.Header.Set("Content-Type", "application/json")
	okRec := serve(sameOriginReq, http.StatusOK)
	var okBody map[string]bool
	if err := json.Unmarshal(okRec.Body.Bytes(), &okBody); err != nil || !okBody["ok"] {
		t.Fatalf("unexpected probe response: %s", okRec.Body.String())
	}

	// 6. Admin diagnostics status and export reflect the sanitized E-Ink probe.
	diagStatusRec := doBasic("owner", http.MethodGet, "/admin/api/diagnostics", "", http.StatusOK)
	var diagPayload struct {
		Status diagnostics.Status `json:"status"`
	}
	if err := json.Unmarshal(diagStatusRec.Body.Bytes(), &diagPayload); err != nil {
		t.Fatal(err)
	}
	if !diagPayload.Status.HasEinkProbe {
		t.Fatalf("expected hasEinkProbe=true, got %+v", diagPayload.Status)
	}

	exportRec := doBasic("owner", http.MethodGet, "/admin/api/diagnostics/export", "", http.StatusOK)
	exported := exportRec.Body.String()
	for _, want := range []string{"## E-Ink Hardware Probe", "boox-leaf-3", "BOOX Leaf3", "vendor=Onyx\nmode=A2"} {
		if !strings.Contains(exported, want) {
			t.Fatalf("diagnostics export missing %q:\n%s", want, exported)
		}
	}
	for _, leaked := range []string{"user:pass", "nas.local", "abc123456"} {
		if strings.Contains(exported, leaked) {
			t.Fatalf("diagnostics export leaked %q:\n%s", leaked, exported)
		}
	}

	// 7. Admin DELETE /admin/api/diagnostics clears E-Ink probe too.
	doBasic("owner", http.MethodDelete, "/admin/api/diagnostics", "", http.StatusNoContent)
	if rec.Status().HasEinkProbe {
		t.Fatal("expected HasEinkProbe=false after DELETE /admin/api/diagnostics")
	}
}

func TestEinkProbeRedactsTailscalePublicLinkLocalAndPreservesEscapedVersions(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	rec, err := diagnostics.New(dir, false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(store, oneonefive.New(store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: dir}, logger).WithDiagnostics(rec)
	handler := srv.Handler()

	payload := map[string]string{
		"deviceId": "hanvon-n10-pro",
		"label":    "Hanvon N10 Pro",
		"report": strings.Join([]string{
			"[DEVICE_FINGERPRINT]",
			"DISPLAY=Hanvon-v1.2.3.4-4.38.23171",
			"FINGERPRINT=Hanvon/N10Pro:11/4.38.12345.1/20250101",
			"[FILTERED_PROPS]",
			"tailscale=100.88.12.34:25600",
			"public=203.0.113.42:25600",
			"bare_public=203.0.113.42",
			"linklocal=169.254.1.2",
		}, "\n"),
	}
	rawPayload, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "http://bookshelf.local/api/v1/eink/probe", strings.NewReader(string(rawPayload)))
	req.SetBasicAuth("owner", v33TestPassword)
	req.Header.Set("Origin", "http://bookshelf.local")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/eink/probe status=%d body=%s", w.Code, w.Body.String())
	}

	expReq := httptest.NewRequest(http.MethodGet, "http://bookshelf.local/admin/api/diagnostics/export", nil)
	expReq.SetBasicAuth("owner", v33TestPassword)
	expW := httptest.NewRecorder()
	handler.ServeHTTP(expW, expReq)
	if expW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/diagnostics/export status=%d body=%s", expW.Code, expW.Body.String())
	}
	exported := expW.Body.String()

	for _, leaked := range []string{"100.88.12.34", "203.0.113.42", "169.254.1.2", ":25600"} {
		if strings.Contains(exported, leaked) {
			t.Fatalf("diagnostics export leaked %q:\n%s", leaked, exported)
		}
	}
	for _, preserved := range []string{
		"DISPLAY=Hanvon-v1.2.3.4-4.38.23171",
		"FINGERPRINT=Hanvon/N10Pro:11/4.38.12345.1/20250101",
		"tailscale=[redacted-ip]",
		"public=[redacted-ip]",
		"bare_public=[redacted-ip]",
		"linklocal=[redacted-ip]",
	} {
		if !strings.Contains(exported, preserved) {
			t.Fatalf("diagnostics export missing expected line %q:\n%s", preserved, exported)
		}
	}
}
