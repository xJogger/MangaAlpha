package app

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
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
	if resp, err := http.Get("http://" + addr + "/health"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected listener to be closed after App.Close()")
	}
}

func TestAppWiresKoboFirstPageThumbnailHook(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	libRoot := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	a, err := New(ctx, Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "kobowire",
		InitialAdminPassword: "KoboWirePassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Errorf("app.Close: %v", err)
		}
	})

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 32, 48))
	for y := range 48 {
		for x := range 32 {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 180, B: 90, A: 255})
		}
	}
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(pngBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libRoot, "vol1.cbz"), cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "app-klib", Name: "App Kobo Lib", ProviderType: database.ProviderLocal, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('app-ks','app-klib','app-ks','App Kobo Series','',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('app-kb','app-ks','app-klib','vol1.cbz','app-ks','','Vol01.cbz',?,1,?,?,'scan')`,
		cbzBuf.Len(), now, now); err != nil {
		t.Fatal(err)
	}
	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	dev, err := a.store.CreateKoboDevice(adminCtx, "App Kobo Device", "test-token-hash-wire", "test")
	if err != nil {
		t.Fatal(err)
	}
	book, err := a.store.BookByID(adminCtx, "app-kb")
	if err != nil {
		t.Fatal(err)
	}
	if has, err := a.thumbs.HasBookThumbnail(adminCtx, book); err != nil || has {
		t.Fatalf("expected no book_thumbnail before EnsureComic, got (%v, %v)", has, err)
	}
	if _, err := a.Kobo.EnsureComic(adminCtx, dev.ID, book.ID); err != nil {
		t.Fatalf("EnsureComic: %v", err)
	}
	if has, err := a.thumbs.HasBookThumbnail(adminCtx, book); err != nil || !has {
		t.Fatalf("expected app-wired Kobo first-page hook to write book_thumbnails, got (%v, %v)", has, err)
	}
}

func TestAppWiresRemoteMountLifecycleAndZeroLeak(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	a, err := New(context.Background(), Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "rmwireadmin",
		InitialAdminPassword: "RemoteWirePassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if a.remoteMount == nil {
		_ = a.Close()
		t.Fatal("expected App.remoteMount manager to be initialized")
	}

	// Verify remote-accounts admin route and targets 404 handling are live on rawHandler.
	reqList := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/admin/api/remote-accounts", nil)
	reqList.SetBasicAuth("rmwireadmin", "RemoteWirePassword123!")
	recList := httptest.NewRecorder()
	a.rawHandler.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		_ = a.Close()
		t.Fatalf("GET /admin/api/remote-accounts status=%d body=%s", recList.Code, recList.Body.String())
	}
	reqTargets := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/admin/api/remote-accounts/rm_missing/targets", nil)
	reqTargets.SetBasicAuth("rmwireadmin", "RemoteWirePassword123!")
	recTargets := httptest.NewRecorder()
	a.rawHandler.ServeHTTP(recTargets, reqTargets)
	if recTargets.Code != http.StatusNotFound {
		_ = a.Close()
		t.Fatalf("GET /admin/api/remote-accounts/rm_missing/targets status=%d body=%s", recTargets.Code, recTargets.Body.String())
	}

	errCh, err := a.Start()
	if err != nil {
		_ = a.Close()
		t.Fatalf("app.Start: %v", err)
	}
	closeStart := time.Now()
	if err := a.Close(); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= 3*time.Second {
		t.Fatalf("app.Close took %v, expected clean fast teardown", elapsed)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("app.Start exited with error: %v", err)
	}
}

func TestAppWiresScanCompletionToMountSSELibraryChanged(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	libRoot := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	a, err := New(ctx, Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "sseappadmin",
		InitialAdminPassword: "SSEAppPassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Errorf("app.Close: %v", err)
		}
	})

	// Seed a real CBZ inside a local library.
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	seriesDir := filepath.Join(libRoot, "AppSSESeries")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(pngBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "app-sse-lib", Name: "AppSSELib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	lib, err := a.store.LibraryBasic(ctx, "app-sse-lib")
	if err != nil {
		t.Fatal(err)
	}
	apiKey, _, err := a.store.CreateAPIKey(ctx, "app-sse-key")
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(a.rawHandler)
	t.Cleanup(ts.Close)

	// R3-5: upstream allow_downstream_mount defaults to false and must reject /mount/*/events with 403.
	disabledReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/mount/libraries/"+lib.PublicID()+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	disabledReq.Header.Set("X-API-Key", apiKey)
	disabledResp, err := http.DefaultClient.Do(disabledReq)
	if err != nil {
		t.Fatalf("connect disabled /events: %v", err)
	}
	_ = disabledResp.Body.Close()
	if disabledResp.StatusCode != http.StatusForbidden {
		t.Fatalf("default disabled /events status = %d, want 403", disabledResp.StatusCode)
	}
	if err := a.store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	streamCtx, cancelStream := context.WithTimeout(ctx, 8*time.Second)
	defer cancelStream()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/mount/libraries/"+lib.PublicID()+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect /events: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	if first, rErr := reader.ReadString('\n'); rErr != nil || !strings.HasPrefix(first, ": connected") {
		t.Fatalf("expected ': connected', got %q err=%v", first, rErr)
	}
	_, _ = reader.ReadString('\n')

	// Trigger a real scan on App's scanner -> app.go completion listener MUST emit LibraryChanged!
	if _, err := a.scanner.StartLibrary(ctx, lib.ID, "manual"); err != nil {
		t.Fatalf("StartLibrary: %v", err)
	}

	var evName string
	for {
		line, rErr := reader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("read SSE event: %v", rErr)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ":") {
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "event: "); ok {
			evName = strings.TrimSpace(after)
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "data: "); ok {
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &payload); err != nil {
				t.Fatalf("decode SSE payload: %v", err)
			}
			if evName == "LibraryChanged" && payload["libraryId"] == lib.PublicID() {
				if rev, ok := payload["catalogRevision"].(float64); !ok || rev <= 0 {
					t.Fatalf("LibraryChanged missing positive catalogRevision: %+v", payload)
				}
				return
			}
		}
	}
}
