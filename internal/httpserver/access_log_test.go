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
