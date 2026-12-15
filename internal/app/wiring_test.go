package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/feedback"
)

func TestAppWiresFeedbackServiceAndIngestScraper(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	a, err := New(context.Background(), Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "wireadmin",
		InitialAdminPassword: "WiringPassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Errorf("app.Close: %v", err)
		}
	})

	if a.feedback == nil {
		t.Fatal("expected App.feedback service to be initialized")
	}
	if a.ingest == nil {
		t.Fatal("expected App.ingest coordinator to be initialized")
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/admin/api/feedback/status", nil)
	req.SetBasicAuth("wireadmin", "WiringPassword123!")
	rec := httptest.NewRecorder()
	a.rawHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/feedback/status: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var st feedback.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode feedback status: %v", err)
	}
	if st.Bound || st.PortalURL != feedback.DefaultPortalURL {
		t.Fatalf("unexpected initial feedback status: %+v", st)
	}
}

func TestAppCloseWithoutShutdownStopsActiveListener(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	a, err := New(context.Background(), Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "closeadmin",
		InitialAdminPassword: "ClosePassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start: %v", err)
	}
	addr := a.ListenAddr()

	// Confirm activeSrv is registered and accepting connections.
	resp, err := http.Get("http://" + addr + "/health")
	if err != nil {
		_ = a.Close()
		t.Fatalf("GET /health before Close: %v", err)
	}
	_ = resp.Body.Close()

	// Confirm startup listening diagnostic event carries buildinfo.Version.
	foundStartupVer := false
	for _, ev := range a.diag.Recent(20) {
		if ev.Component == "app" && ev.Stage == "startup" && ev.Action == "listening" && ev.Meta["version"] == buildinfo.Version {
			foundStartupVer = true
			break
		}
	}
	if !foundStartupVer {
		t.Fatalf("expected app startup listening diagnostic to include version=%q, got %+v", buildinfo.Version, a.diag.Recent(20))
	}

	// Call Close directly WITHOUT calling Shutdown first; closeResources must stop activeSrv cleanly.
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close without Shutdown: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("app.Start exited with error: %v", err)
	}
	if _, err := http.Get("http://" + addr + "/health"); err == nil {
		t.Fatal("expected listener to be closed after App.Close()")
	}
}
