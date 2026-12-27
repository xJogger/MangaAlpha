//go:build linux

package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/app"
)

func TestCheckUpdateJSON(t *testing.T) {
	t.Run("unstarted instance returns error", func(t *testing.T) {
		inst := &Instance{}
		for _, force := range []bool{false, true} {
			got, err := inst.CheckUpdateJSON(force)
			if err == nil {
				t.Fatalf("CheckUpdateJSON(force=%v): expected error for unstarted instance, got json=%q", force, got)
			}
			if got != "" {
				t.Fatalf("CheckUpdateJSON(force=%v): expected empty json on error, got %q", force, got)
			}
		}
	})

	dataDir := t.TempDir()
	srv, err := app.New(context.Background(), app.Options{
		Host:    "127.0.0.1",
		Port:    0,
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	t.Cleanup(func() {
		_ = srv.Close()
	})

	inst := &Instance{app: srv, dataDir: dataDir}
	inst.SetAppVersion("v4.10.0")

	t.Run("force=false returns current status JSON", func(t *testing.T) {
		raw, err := inst.CheckUpdateJSON(false)
		if err != nil {
			t.Fatalf("CheckUpdateJSON(false) unexpected error: %v", err)
		}
		var dto struct {
			CurrentVersion string `json:"currentVersion"`
		}
		if err := json.Unmarshal([]byte(raw), &dto); err != nil {
			t.Fatalf("CheckUpdateJSON(false) returned invalid JSON %q: %v", raw, err)
		}
		if dto.CurrentVersion != "v4.10.0" {
			t.Fatalf("currentVersion = %q, want v4.10.0", dto.CurrentVersion)
		}
	})

	t.Run("force=true propagates untrusted mirror error", func(t *testing.T) {
		srv.Updater().SetAllowLoopbackTestURLs(false)
		srv.Updater().SetMirrorLatestURL("https://untrusted.example.invalid/latest.json")

		got, err := inst.CheckUpdateJSON(true)
		if err == nil {
			t.Fatalf("CheckUpdateJSON(true) swallowed CheckNow error; got json=%q", got)
		}
		if got != "" {
			t.Fatalf("CheckUpdateJSON(true) expected empty json on error, got %q", got)
		}
	})

	t.Run("force=true propagates invalid release tag error from local mirror", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tagName":"not-a-valid-release"}`))
		}))
		t.Cleanup(ts.Close)

		srv.Updater().SetAllowLoopbackTestURLs(true)
		srv.Updater().SetMirrorLatestURL(ts.URL + "/latest.json")

		got, err := inst.CheckUpdateJSON(true)
		if err == nil {
			t.Fatalf("CheckUpdateJSON(true) swallowed invalid tag error; got json=%q", got)
		}
		if got != "" {
			t.Fatalf("CheckUpdateJSON(true) expected empty json on error, got %q", got)
		}
	})

	t.Run("force=true succeeds when mirror reports up-to-date release", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tagName":"v4.10.0","publishedAt":"2026-12-27T00:00:00Z"}`))
		}))
		t.Cleanup(ts.Close)

		srv.Updater().SetAllowLoopbackTestURLs(true)
		srv.Updater().SetMirrorLatestURL(ts.URL + "/latest.json")

		raw, err := inst.CheckUpdateJSON(true)
		if err != nil {
			t.Fatalf("CheckUpdateJSON(true) unexpected error: %v", err)
		}
		var dto struct {
			CurrentVersion string `json:"currentVersion"`
			LatestVersion  string `json:"latestVersion"`
			HasUpdate      bool   `json:"hasUpdate"`
		}
		if err := json.Unmarshal([]byte(raw), &dto); err != nil {
			t.Fatalf("CheckUpdateJSON(true) returned invalid JSON %q: %v", raw, err)
		}
		if dto.LatestVersion != "v4.10.0" || dto.HasUpdate {
			t.Fatalf("unexpected update status: %+v", dto)
		}
	})
}
