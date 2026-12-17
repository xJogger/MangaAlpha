package httpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func TestRequestLoggerRedactsKoboToken(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := &Server{logger: logger}

	handler := srv.requestLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "unauth") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name     string
		target   string
		wantPath string
		secrets  []string
		status   int
	}{
		{
			name:     "sync endpoint",
			target:   "/kobo/superSecretKoboToken12345/v1/library/sync",
			wantPath: "path=/kobo/{token}/v1/library/sync",
			secrets:  []string{"superSecretKoboToken12345"},
			status:   http.StatusOK,
		},
		{
			name:     "unauthorized init",
			target:   "/kobo/unauthSecretToken98765/v1/initialization",
			wantPath: "path=/kobo/{token}/v1/initialization",
			secrets:  []string{"unauthSecretToken98765"},
			status:   http.StatusUnauthorized,
		},
		{
			name:     "percent-encoded slash inside token",
			target:   "/kobo/partOne%2FpartTwoSecret/v1/books/comic:1/download",
			wantPath: "path=/kobo/{token}/v1/books/comic:1/download",
			secrets:  []string{"partOne", "partTwoSecret"},
			status:   http.StatusOK,
		},
		{
			name:     "bare token segment",
			target:   "/kobo/bareTokenSecretOnly",
			wantPath: "path=/kobo/{token}",
			secrets:  []string{"bareTokenSecretOnly"},
			status:   http.StatusOK,
		},
		{
			name:     "double slash prefix kobo bypass",
			target:   "//kobo/doubleSlashSecret/v1/x",
			wantPath: "path=/kobo/{token}/v1/x",
			secrets:  []string{"doubleSlashSecret"},
			status:   http.StatusOK,
		},
		{
			name:     "multiple repeated slashes kobo bypass",
			target:   "///kobo//multiSlashSecret//v1/library/sync",
			wantPath: "path=/kobo/{token}/v1/library/sync",
			secrets:  []string{"multiSlashSecret"},
			status:   http.StatusOK,
		},
		{
			name:     "dotdot normalized kobo path",
			target:   "/foo/../kobo/dotdotSecret/v1/x",
			wantPath: "path=/kobo/{token}/v1/x",
			secrets:  []string{"dotdotSecret"},
			status:   http.StatusOK,
		},
		{
			name:     "non-kobo route unchanged",
			target:   "/health",
			wantPath: "path=/health",
			status:   http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status=%d want %d", rec.Code, tc.status)
			}
			line := logBuf.String()
			if !strings.Contains(line, tc.wantPath) {
				t.Fatalf("expected log line to contain %q, got:\n%s", tc.wantPath, line)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(line, secret) {
					t.Fatalf("access log leaked raw Kobo token %q:\n%s", secret, line)
				}
			}
		})
	}
}

func TestWriteDBErrorMessageUnmatchedRouteAndKoboRedaction(t *testing.T) {
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	srv := &Server{diag: rec}

	// 1. Unmatched arbitrary path -> Meta["route"] must be "<unmatched>", never raw path.
	reqUnmatched := httptest.NewRequest(http.MethodGet, "/private/secret-manga-title/123", nil)
	srv.writeDBErrorMessage(httptest.NewRecorder(), reqUnmatched, context.DeadlineExceeded, "")

	// 2. Unmatched double-slash Kobo path -> Meta["route"] must be "/kobo/{token}" with zero secret or tail leak.
	reqDoubleKobo := httptest.NewRequest(http.MethodGet, "//kobo/superSecretToken/v1/private-tail", nil)
	srv.writeDBErrorMessage(httptest.NewRecorder(), reqDoubleKobo, context.DeadlineExceeded, "")

	// 3. Matched chi route -> records static RoutePattern.
	reqMatched := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	rctx := chi.NewRouteContext()
	rctx.RoutePatterns = []string{"/admin/api/status"}
	reqMatched = reqMatched.WithContext(context.WithValue(reqMatched.Context(), chi.RouteCtxKey, rctx))
	srv.writeDBErrorMessage(httptest.NewRecorder(), reqMatched, context.DeadlineExceeded, "")

	events := rec.Recent(10)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d: %+v", len(events), events)
	}
	if events[0].Meta["route"] != "<unmatched>" {
		t.Fatalf("unmatched route = %v, want <unmatched>", events[0].Meta["route"])
	}
	if events[1].Meta["route"] != "/kobo/{token}" {
		t.Fatalf("unmatched kobo route = %v, want /kobo/{token}", events[1].Meta["route"])
	}
	if events[2].Meta["route"] != "/admin/api/status" {
		t.Fatalf("matched route = %v, want /admin/api/status", events[2].Meta["route"])
	}
	exported := rec.ExportText(20)
	for _, secret := range []string{"secret-manga-title", "superSecretToken", "private-tail"} {
		if strings.Contains(exported, secret) {
			t.Fatalf("diagnostics leaked %q:\n%s", secret, exported)
		}
	}
}

func TestV451HTTPStatusDiagnosticsExemptionsAndRedaction(t *testing.T) {
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := &Server{logger: logger, diag: rec}

	r := chi.NewRouter()
	r.Use(srv.requestLogger)
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		r.Get("/unauth", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
		r.Get("/canceled", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(499) })
		r.Get("/warming", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-FK115-Cover-Status", "warming")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		r.Get("/missing-cover", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-FK115-Cover-Status", "missing")
			w.WriteHeader(http.StatusNotFound)
		})
		r.Get("/db-timeout", func(w http.ResponseWriter, req *http.Request) {
			srv.writeDBErrorMessage(w, req, context.DeadlineExceeded, "")
		})
		r.Get("/bad-req", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
		r.Get("/boom", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
		r.Get("/series/{seriesID}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	})
	r.Get("/admin/api/not-scoped", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })

	do := func(method, target string) {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}

	// Exempt / out-of-scope calls must emit ZERO http_status events.
	do(http.MethodGet, "/api/v1/ok")
	do(http.MethodGet, "/api/v1/unauth")
	do(http.MethodGet, "/api/v1/canceled")
	do(http.MethodGet, "/api/v1/warming")
	do(http.MethodGet, "/api/v1/missing-cover")
	do(http.MethodGet, "/admin/api/not-scoped")
	if events := rec.Recent(50); len(events) != 0 {
		t.Fatalf("exempt/out-of-scope requests unexpectedly emitted events: %+v", events)
	}

	// writeDBErrorMessage 504 records ONLY db_query, NOT a duplicate http_status event.
	do(http.MethodGet, "/api/v1/db-timeout")
	if events := rec.Recent(50); len(events) != 1 || events[0].Stage != "db_query" {
		t.Fatalf("expected single db_query event without http_status duplicate, got %+v", events)
	}

	// Matched 400 (repeated -> throttled to 1), matched 502 (LevelError), matched 404 (uses chi RoutePattern).
	do(http.MethodGet, "/api/v1/bad-req")
	do(http.MethodGet, "/api/v1/bad-req")
	do(http.MethodGet, "/api/v1/boom")
	do(http.MethodGet, "/api/v1/series/SecretSeriesName123")

	// Unmatched 404/405 paths:
	// - /api/v1/* & /api/v2/* normalize digits, UUID, long hex, and any segment NOT in
	//   knownKomgaAPISegments to {id}/{seg} (preventing lowercase username leakage and preserving
	//   60s throttle cardinality).
	// - /kobo/* redacts to /kobo/{token}.
	// - /opds/* stays <unmatched>.
	do(http.MethodGet, "/api/v1/books/12345/SecretMangaTitle/550e8400-e29b-41d4-a716-446655440000/deadbeef1234/unknown-action")
	do(http.MethodPost, "/api/v2/users/98765/PrivateName/check")
	do(http.MethodGet, "/kobo/superSecretKoboToken/v1/private-endpoint")
	do(http.MethodGet, "/opds/v1.2/SecretOpdsTitle/99")
	// Distinct lowercase usernames/paths under /api/v2/users/* must all collapse to /api/v2/users/{seg}/{seg}
	// and be coalesced into ONE throttled http_status event within the 60s window!
	do(http.MethodGet, "/api/v2/users/alice/profile")
	do(http.MethodGet, "/api/v2/users/bob/secret-tab")
	do(http.MethodGet, "/api/v2/users/charlie/other-action")

	events := rec.Recent(50)
	var httpEvents []diagnostics.Event
	for _, ev := range events {
		if ev.Stage == "http_status" {
			httpEvents = append(httpEvents, ev)
		}
	}
	if len(httpEvents) != 8 {
		t.Fatalf("expected 8 http_status events (throttled duplicate /bad-req and collapsed lowercase usernames), got %d: %+v", len(httpEvents), httpEvents)
	}
	wantRoutes := []struct {
		level  string
		status int
		route  string
	}{
		{diagnostics.LevelWarn, 400, "/api/v1/bad-req"},
		{diagnostics.LevelError, 502, "/api/v1/boom"},
		{diagnostics.LevelWarn, 404, "/api/v1/series/{seriesID}"},
		{diagnostics.LevelWarn, 404, "/api/v1/books/{id}/{seg}/{id}/{id}/{seg}"},
		{diagnostics.LevelWarn, 404, "/api/v2/users/{id}/{seg}/{seg}"},
		{diagnostics.LevelWarn, 404, "/kobo/{token}"},
		{diagnostics.LevelWarn, 404, "<unmatched>"},
		{diagnostics.LevelWarn, 404, "/api/v2/users/{seg}/{seg}"},
	}
	for i, want := range wantRoutes {
		got := httpEvents[i]
		if got.Level != want.level || got.Status != want.status || got.Meta["route"] != want.route {
			t.Fatalf("httpEvent[%d] = level=%s status=%d route=%v, want level=%s status=%d route=%s",
				i, got.Level, got.Status, got.Meta["route"], want.level, want.status, want.route)
		}
	}
	exported := rec.ExportText(50)
	for _, secret := range []string{
		"SecretSeriesName123", "SecretMangaTitle", "PrivateName",
		"superSecretKoboToken", "private-endpoint", "SecretOpdsTitle",
		"550e8400", "deadbeef1234",
		"unknown-action", "alice", "bob", "charlie", "secret-tab", "other-action",
	} {
		if strings.Contains(exported, secret) {
			t.Fatalf("http_status diagnostics leaked %q:\n%s", secret, exported)
		}
	}
}
