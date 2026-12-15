package httpserver

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
	"github.com/xJogger/fake-komga-115/internal/updater/updatertest"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func buildTestServerWithUpdater(t *testing.T, updSvc *updater.Service) (*Server, *database.Store, string) {
	t.Helper()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := database.OpenTestStore(t, filepath.Join(dir, "fake-komga-115.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, _ := cache.New(store, filepath.Join(dir, "cache"))
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	bgmSvc, err := bangumi.NewService(store, filepath.Join(dir, "bgm"), logger)
	if err != nil {
		t.Fatalf("bangumi.NewService: %v", err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	thumbSvc, _ := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, bgmSvc).
		WithUpdater(updSvc)

	setupReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/setup", bytes.NewBufferString(`{"username":"admin","password":"password123"}`))
	setupRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK && setupRec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupRec.Code, setupRec.Body.String())
	}
	if _, err := store.CreateUser(context.Background(), database.CreateUserInput{
		Username:     "reader",
		Password:     "password123",
		AllLibraries: true,
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return srv, store, dir
}

func makeUpdaterArchive(t *testing.T, entry string, executable []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		file, err := zw.Create(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(executable); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: entry, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(executable))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(executable); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelfUpdateHTTPAuthCSRFConflictAnd202(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native server self-update is unavailable")
	}
	binName, extension := "mangaalpha", ".tar.gz"
	if runtime.GOOS == "windows" {
		binName, extension = "mangaalpha.exe", ".zip"
	}
	installDir := t.TempDir()
	curBin := filepath.Join(installDir, binName)
	if err := os.WriteFile(curBin, []byte("v3.4.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := fmt.Sprintf("mangaalpha_v3.5.0_%s_%s", runtime.GOOS, runtime.GOARCH)
	assetName := pkg + extension
	archiveBytes := makeUpdaterArchive(t, pkg+"/"+binName, updatertest.Executable(t, "v3.5.0"))
	sum := sha256.Sum256(archiveBytes)
	sumHex := hex.EncodeToString(sum[:])

	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
		case "/package":
			select {
			case <-release:
				_, _ = w.Write(archiveBytes)
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// Wire updater with a mock server + standalone layout
	tmpDBDir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmpDBDir, "fake-komga-115.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Note: buildTestServerWithUpdater uses its own store; create updater with a store and setDataDir.
	updSvc := updater.NewService(store, nil)
	defer updSvc.Close()
	updSvc.SetDataDir(tmpDBDir)
	updSvc.SetAllowLoopbackTestURLs(true)
	updSvc.SetRestartNotifyDelay(0)
	updSvc.SetCurrentVersion("v3.5.0-local-preview.1")
	updSvc.SetEnvProbe(&updater.EnvProbe{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		ExecutablePath: curBin, Args0: curBin, TempDir: "/nonexistent-tmp",
	})

	srv, _, _ := buildTestServerWithUpdater(t, updSvc)

	callAs := func(user, pass, method, target, body, origin string) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != "" {
			rBody = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rBody)
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Preview build still returns diagnostic layout + db/disk metrics, with selfUpdateSupported=false
	stRec := callAs("admin", "password123", http.MethodGet, "/admin/api/update/status", "", "")
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/update/status code=%d body=%s", stRec.Code, stRec.Body.String())
	}
	var st updater.Status
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.SelfUpdateSupported || st.SelfUpdateLayout != updater.LayoutStandalone || st.DBSizeBytes <= 0 || !st.BackupSpaceKnown {
		t.Fatalf("unexpected diagnostic preview status: %+v", st)
	}

	// 2. Non-admin forbidden
	if rec := callAs("reader", "password123", http.MethodPost, "/admin/api/update/apply", `{"version":"v3.5.0"}`, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", rec.Code)
	}

	// 3. Cross-origin CSRF rejected
	if rec := callAs("admin", "password123", http.MethodPost, "/admin/api/update/apply", `{"version":"v3.5.0"}`, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 CSRF rejection, got %d", rec.Code)
	}

	// 4. Unsupported environment (preview build) rejected with 400
	if rec := callAs("admin", "password123", http.MethodPost, "/admin/api/update/apply", `{"version":"v3.5.0"}`, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for preview build, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Switch to official release v3.4.0 and inject cached release via reflection-free CheckNow endpoint?
	// Let's use an unsupported->supported transition with test release URL via setting update cache JSON!
	updSvc.SetCurrentVersion("v3.4.0")
	cachePayload, _ := json.Marshal(map[string]any{
		"latestVersion": "v3.5.0",
		"releaseUrl":    "https://github.com/xJogger/MangaAlpha/releases/tag/v3.5.0",
		"releaseNotes":  "notes",
		"assetName":     assetName,
		"assetUrl":      ts.URL + "/package",
		"assetSize":     len(archiveBytes),
		"checksumsUrl":  ts.URL + "/SHA256SUMS",
		"checkedAt":     time.Now().UTC().Format(time.RFC3339),
	})
	if err := store.SetSetting(context.Background(), updater.SettingUpdateCacheJSON, string(cachePayload)); err != nil {
		t.Fatal(err)
	}
	// Reload service backed by populated cache
	updSvc2 := updater.NewService(store, nil)
	defer updSvc2.Close()
	updSvc2.SetDataDir(tmpDBDir)
	updSvc2.SetAllowLoopbackTestURLs(true)
	updSvc2.SetRestartNotifyDelay(0)
	updSvc2.SetCurrentVersion("v3.4.0")
	updSvc2.SetEnvProbe(&updater.EnvProbe{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		ExecutablePath: curBin, Args0: curBin, TempDir: "/nonexistent-tmp",
	})
	srv.WithUpdater(updSvc2)

	const applyPath = "/admin/api/update/apply"
	for _, body := range []string{"", "{}", `{"version":""}`, `{"version":"  "}`} {
		rec := callAs("admin", "password123", http.MethodPost, applyPath, body, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_REQUEST") ||
			!strings.Contains(rec.Body.String(), updater.ErrVersionRequired.Error()) {
			t.Fatalf("expected required-version 400 for body %q, got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// 5. Supported environment returns 202 Accepted
	applyRec := callAs("admin", "password123", http.MethodPost, "/admin/api/update/apply", `{"version":"v3.5.0","backupDb":false}`, "")
	if applyRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d body=%s", applyRec.Code, applyRec.Body.String())
	}
	var applySt updater.Status
	if err := json.Unmarshal(applyRec.Body.Bytes(), &applySt); err != nil {
		t.Fatal(err)
	}
	if applySt.SelfUpdateState != updater.SelfUpdateStateDownloading {
		t.Fatalf("expected downloading state in 202 response, got %+v", applySt)
	}

	// 6. Concurrent repeat trigger returns 409 Conflict
	dupRec := callAs("admin", "password123", http.MethodPost, "/admin/api/update/apply", `{"version":"v3.5.0","backupDb":false}`, "")
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate apply, got %d body=%s", dupRec.Code, dupRec.Body.String())
	}

	close(release)
	select {
	case plan := <-updSvc2.RestartCh():
		if plan.TargetVersion != "v3.5.0" {
			t.Fatalf("unexpected plan: %+v", plan)
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("timed out waiting for RestartCh (status=%+v)", updSvc2.Status(context.Background()))
	}
}

func TestCloseSSERejectsNewSubscribers(t *testing.T) {
	server := &Server{sse: newSSEHub()}
	stream, unsubscribe, ok := server.sse.subscribe("admin")
	if !ok {
		t.Fatal("failed to subscribe before shutdown")
	}
	t.Cleanup(unsubscribe)
	checking := make(chan struct{})
	checkDone := make(chan struct{})
	published := make(chan struct{})
	t.Cleanup(func() {
		close(checkDone)
		<-published
	})
	go func() {
		defer close(published)
		server.sse.PublishMatching("LibraryAdded", nil, func(string) bool {
			close(checking)
			<-checkDone
			return true
		})
	}()
	select {
	case <-checking:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE visibility check did not start")
	}
	closed := make(chan struct{})
	go func() {
		server.CloseSSE()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("closing SSE blocked behind a visibility check")
	}
	if _, open := <-stream; open {
		t.Fatal("existing stream remained open")
	}
	if _, _, ok := server.sse.subscribe("admin"); ok {
		t.Fatal("new stream was admitted during shutdown")
	}
}

func TestProxyConnectivityIncludesGitHubReleaseWithoutRedirect(t *testing.T) {
	var redirectFollowed bool
	var probeHits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			probeHits++
			http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/v4.5.0", http.StatusFound)
		case "/xJogger/MangaAlpha/releases/tag/v4.5.0":
			redirectFollowed = true
			w.WriteHeader(http.StatusOK)
		case "/fail":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// 1. Direct probe helper verifies 302 counts as OK and never follows redirect.
	pOK := probeGitHubReleaseConnectivity(t.Context(), "", ts.URL+"/releases/latest")
	if !pOK.OK || pOK.Detail != "HTTP 302" || probeHits != 1 || redirectFollowed {
		t.Fatalf("unexpected 302 probe: %+v hits=%d redirectFollowed=%v", pOK, probeHits, redirectFollowed)
	}
	pFail := probeGitHubReleaseConnectivity(t.Context(), "", ts.URL+"/fail")
	if pFail.OK || pFail.Error != "HTTP 503" {
		t.Fatalf("unexpected 503 probe: %+v", pFail)
	}

	// 2. End-to-end POST /admin/api/bangumi/proxy/test returns githubRelease field alongside api & archive.
	origURL := githubReleaseProbeURL
	githubReleaseProbeURL = ts.URL + "/releases/latest"
	t.Cleanup(func() { githubReleaseProbeURL = origURL })

	srv, _, _ := buildTestServerWithUpdater(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/admin/api/bangumi/proxy/test", strings.NewReader(`{"proxyUrl":"http://127.0.0.1:1"}`))
	req.SetBasicAuth("admin", "password123")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/api/bangumi/proxy/test code=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Direct        bool                   `json:"direct"`
		API           bangumi.EndpointProbe  `json:"api"`
		Archive       bangumi.EndpointProbe  `json:"archive"`
		GitHubRelease *bangumi.EndpointProbe `json:"githubRelease"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode proxy test response: %v", err)
	}
	if body.GitHubRelease == nil || body.GitHubRelease.OK || body.GitHubRelease.Error == "" {
		t.Fatalf("expected structured githubRelease failure against unreachable proxy, got %+v", body.GitHubRelease)
	}
}

func TestDiagArchivePageReadThrottleHTTP(t *testing.T) {
	prevDiag := diagnostics.Default()
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	diagnostics.SetDefault(rec)
	t.Cleanup(func() { diagnostics.SetDefault(prevDiag) })

	srv, store, dataDir := buildTestServerWithUpdater(t, nil)
	srv.WithDiagnostics(rec)

	libRoot := filepath.Join(dataDir, "corrupt-lib")
	if err := os.MkdirAll(filepath.Join(libRoot, "Broken"), 0o700); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(libRoot, "Broken", "bad.cbz")
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-zip-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(t.Context(), database.Library{
		ID: "lib-corrupt", Name: "Corrupt Lib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-broken','lib-corrupt','s-broken','Broken','Broken',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-broken','s-broken','lib-corrupt','Broken/bad.cbz','s-broken','','bad.cbz',20,1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');`); err != nil {
		t.Fatal(err)
	}

	// Simulate flipping through 4 pages of a corrupt archive: diagnostics must throttle to 1 event per (bookId, code).
	for page := 1; page <= 4; page++ {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/books/b-broken/pages/%d", page), nil)
		req.SetBasicAuth("admin", "password123")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("page %d status = %d, want 422 (body=%s)", page, rr.Code, rr.Body.String())
		}
	}

	events := rec.Recent(50)
	archiveErrCount := 0
	for _, ev := range events {
		if ev.Component == "archive" && ev.CorrelationID == "b-broken" && ev.Level == diagnostics.LevelError {
			archiveErrCount++
		}
	}
	if archiveErrCount != 1 {
		t.Fatalf("expected corrupt archive errors throttled to 1 event, got %d: %+v", archiveErrCount, events)
	}
}
