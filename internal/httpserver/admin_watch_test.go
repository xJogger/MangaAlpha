package httpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cd2watch"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

func TestAdminLocalFSProbeAndLibraryWatchEnabled(t *testing.T) {
	t.Parallel()
	srv, store, coord, _, handler, adminKey, readerKey := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 20 * time.Millisecond,
	})
	fsMgr := fswatch.NewManager(store, coord, nil, fswatch.ManagerOptions{})
	t.Cleanup(fsMgr.Close)
	srv.WithFSWatch(fsMgr)

	// Non-admin user must receive 403 Forbidden.
	rec := doIngestHTTP(t, handler, readerKey, http.MethodPost, "/admin/api/localfs/probe", `{"path":"."}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin probe status=%d, want 403", rec.Code)
	}

	// Admin probes real temp dir.
	rootDir := t.TempDir()
	bodyBytes, _ := json.Marshal(map[string]any{"path": rootDir})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/admin/api/localfs/probe", string(bodyBytes))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin probe status=%d body=%s", rec.Code, rec.Body.String())
	}
	var probeRes localfs.MountProbeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &probeRes); err != nil {
		t.Fatalf("unmarshal probe result: %v", err)
	}
	if probeRes.ResolvedRoot == "" {
		t.Fatalf("expected ResolvedRoot in probe result: %+v", probeRes)
	}

	// Creating 115 library with watchEnabled=true must fail with 400.
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/admin/api/libraries",
		`{"name":"Cloud","providerType":"115","rootCid":"100","watchEnabled":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("115 library watchEnabled=true status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// Creating local library with watchEnabled toggled according to host probe support.
	createPayload, _ := json.Marshal(map[string]any{
		"name":         "LocalWatchLib",
		"providerType": "local",
		"rootPath":     rootDir,
		"watchEnabled": probeRes.WatchSupported,
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/admin/api/libraries", string(createPayload))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create local library status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created database.Library
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created library: %v", err)
	}
	if created.WatchEnabled != probeRes.WatchSupported {
		t.Fatalf("created.WatchEnabled=%v, want %v", created.WatchEnabled, probeRes.WatchSupported)
	}

	// Toggle watchEnabled off via PUT /admin/api/libraries/{id}.
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/libraries/"+created.ID, `{"watchEnabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update watchEnabled=false status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated libraryUpdateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal updated library: %v", err)
	}
	if updated.WatchEnabled {
		t.Fatal("expected watchEnabled=false after PUT update")
	}

	// On Linux/Windows local temp dir (when supported), toggling back on succeeds.
	if probeRes.WatchSupported && runtime.GOOS != "darwin" {
		rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/libraries/"+created.ID, `{"watchEnabled":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("update watchEnabled=true status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
}

func TestAdminCD2WatchEndpointsTokenSeparationAndTestProxyGuard(t *testing.T) {
	t.Parallel()
	srv, store, coord, _, handler, adminKey, readerKey := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 20 * time.Millisecond,
	})
	cd2Sub := cd2watch.NewSubscriber(store, coord, nil, cd2watch.SubscriberOptions{
		ReconnectBackoffs: []time.Duration{50 * time.Millisecond},
	})
	t.Cleanup(cd2Sub.Close)
	srv.WithCD2Watch(cd2Sub)

	const secretToken = "cd2-api-secret-xyz"
	mockCD2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretToken {
			w.Header().Set("Grpc-Status", "16")
			w.Header().Set("Grpc-Message", "bad token")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/grpc-web+proto")
		switch r.URL.Path {
		case "/clouddrive.CloudDriveFileSrv/GetSystemInfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cd2watch.EncodeGRPCWebFrame(cd2watch.EncodeSystemInfo(cd2watch.CloudDriveSystemInfo{
				IsLogin: true, UserName: "cd2admin", SystemReady: true, SystemMessage: "ok",
			})))
			_, _ = w.Write(cd2watch.EncodeGRPCWebTrailers(map[string]string{"grpc-status": "0"}))
		case "/clouddrive.CloudDriveFileSrv/GetMountPoints":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cd2watch.EncodeGRPCWebFrame(cd2watch.EncodeMountPointsResult([]cd2watch.MountPoint{
				{MountPoint: "/CloudNAS/115", SourceDir: "/115/Manga", IsMounted: true, Name: "115"},
			})))
			_, _ = w.Write(cd2watch.EncodeGRPCWebTrailers(map[string]string{"grpc-status": "0"}))
		default:
			w.WriteHeader(http.StatusOK)
			<-r.Context().Done()
		}
	}))
	defer mockCD2.Close()

	// Non-admin user must get 403 on all cd2-watch endpoints.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/admin/api/cd2-watch", ""},
		{http.MethodPut, "/admin/api/cd2-watch", `{"enabled":false}`},
		{http.MethodPost, "/admin/api/cd2-watch/test", `{"baseUrl":"http://127.0.0.1:19798"}`},
	} {
		rec := doIngestHTTP(t, handler, readerKey, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s status=%d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Create one physical 115 library and one union library.
	ctx := t.Context()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-phys-115", Name: "115 Phys", ProviderType: database.Provider115, RootCID: "1234", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionTarget", true, []string{"lib-phys-115"})
	if err != nil {
		t.Fatal(err)
	}

	// Mapping directly to union library MUST be rejected with 400.
	badMappingBody, _ := json.Marshal(map[string]any{
		"enabled": false,
		"baseUrl": mockCD2.URL,
		"mappings": []map[string]string{
			{"cd2Prefix": "/115/Manga", "libraryId": unionLib.ID},
		},
	})
	rec := doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(badMappingBody))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("union mapping status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// Save valid config + token.
	putBody, _ := json.Marshal(map[string]any{
		"enabled": false,
		"baseUrl": mockCD2.URL,
		"token":   secretToken,
		"mappings": []map[string]string{
			{"cd2Prefix": "/115/Manga", "libraryId": "lib-phys-115"},
		},
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(putBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /admin/api/cd2-watch status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretToken) {
		t.Fatalf("PUT response leaked secret token: %s", rec.Body.String())
	}

	// GET /admin/api/cd2-watch returns hasToken=true without leaking plaintext.
	rec = doIngestHTTP(t, handler, adminKey, http.MethodGet, "/admin/api/cd2-watch", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), secretToken) {
		t.Fatalf("GET /admin/api/cd2-watch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var gotCfg cd2WatchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &gotCfg); err != nil {
		t.Fatalf("unmarshal cd2-watch: %v", err)
	}
	if !gotCfg.HasToken || gotCfg.BaseURL != mockCD2.URL || len(gotCfg.Mappings) != 1 {
		t.Fatalf("unexpected GET cd2-watch payload: %+v", gotCfg)
	}

	// GET /admin/api/settings must NEVER leak cd2_watch_token_secret or token value.
	settingsRec := doIngestHTTP(t, handler, adminKey, http.MethodGet, "/admin/api/settings", "")
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/settings status=%d", settingsRec.Code)
	}
	if strings.Contains(settingsRec.Body.String(), secretToken) ||
		strings.Contains(settingsRec.Body.String(), database.SettingCD2WatchTokenSecret) {
		t.Fatalf("GET /admin/api/settings leaked CD2 token secret: %s", settingsRec.Body.String())
	}

	// POST /admin/api/cd2-watch/test reuses stored token for same host and returns systemInfo + mountPoints.
	testBody, _ := json.Marshal(map[string]any{"baseUrl": mockCD2.URL})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/admin/api/cd2-watch/test", string(testBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/api/cd2-watch/test status=%d body=%s", rec.Code, rec.Body.String())
	}
	var testResp struct {
		Status      string                        `json:"status"`
		SystemInfo  cd2watch.CloudDriveSystemInfo `json:"systemInfo"`
		MountPoints []cd2watch.MountPoint         `json:"mountPoints"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &testResp); err != nil {
		t.Fatalf("unmarshal test response: %v", err)
	}
	if testResp.Status != "ok" || !testResp.SystemInfo.IsLogin || testResp.SystemInfo.UserName != "cd2admin" || len(testResp.MountPoints) != 1 {
		t.Fatalf("unexpected CD2 test response: %+v", testResp)
	}

	// Changing host without supplying token must return 400 TOKEN_REQUIRED (prevents credential exfiltration).
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPost, "/admin/api/cd2-watch/test",
		`{"baseUrl":"http://127.0.0.1:19999"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "TOKEN_REQUIRED") {
		t.Fatalf("changed host test status=%d body=%s, want 400 TOKEN_REQUIRED", rec.Code, rec.Body.String())
	}

	// Explicit clearToken=true removes the secret token.
	clearBody, _ := json.Marshal(map[string]any{
		"enabled":    false,
		"baseUrl":    mockCD2.URL,
		"clearToken": true,
		"mappings":   []map[string]string{},
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(clearBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("clearToken PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &gotCfg); err != nil {
		t.Fatal(err)
	}
	if gotCfg.HasToken {
		t.Fatal("expected hasToken=false after clearToken=true")
	}
}

func TestAdminCD2WatchPutCrossHostTokenGuardAndClearURL(t *testing.T) {
	t.Parallel()
	srv, store, coord, _, handler, adminKey, _ := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 20 * time.Millisecond,
	})
	cd2Sub := cd2watch.NewSubscriber(store, coord, nil, cd2watch.SubscriberOptions{
		ReconnectBackoffs: []time.Duration{50 * time.Millisecond},
	})
	t.Cleanup(cd2Sub.Close)
	srv.WithCD2Watch(cd2Sub)

	const origURL = "http://127.0.0.1:19798"
	const otherURL = "http://127.0.0.1:19999"
	const secretToken = "cd2-cross-host-guard-secret"

	// Save initial config + token.
	initBody, _ := json.Marshal(map[string]any{
		"enabled":  false,
		"baseUrl":  origURL,
		"token":    secretToken,
		"mappings": []map[string]string{},
	})
	rec := doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(initBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("initial PUT status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Changing baseUrl while omitting or leaving token blank MUST return 400 TOKEN_REQUIRED
	// for both enabled=false and enabled=true, without mutating stored config or token.
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{
			name: "disabled omitted token",
			body: map[string]any{"enabled": false, "baseUrl": otherURL, "mappings": []map[string]string{}},
		},
		{
			name: "disabled empty token",
			body: map[string]any{"enabled": false, "baseUrl": otherURL, "token": "", "mappings": []map[string]string{}},
		},
		{
			name: "enabled omitted token",
			body: map[string]any{"enabled": true, "baseUrl": otherURL, "mappings": []map[string]string{}},
		},
		{
			name: "enabled whitespace token",
			body: map[string]any{"enabled": true, "baseUrl": otherURL, "token": "   ", "mappings": []map[string]string{}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.body)
			r := doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(raw))
			if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "TOKEN_REQUIRED") {
				t.Fatalf("PUT %s status=%d body=%s, want 400 TOKEN_REQUIRED", tc.name, r.Code, r.Body.String())
			}
			cfg, err := store.GetCD2WatchConfig(t.Context())
			if err != nil {
				t.Fatalf("GetCD2WatchConfig: %v", err)
			}
			if cfg.BaseURL != origURL || cfg.Enabled {
				t.Fatalf("rejected PUT mutated config: %+v, want baseUrl=%q enabled=false", cfg, origURL)
			}
			tok, err := store.GetCD2WatchToken(t.Context())
			if err != nil {
				t.Fatalf("GetCD2WatchToken: %v", err)
			}
			if tok != secretToken {
				t.Fatalf("rejected PUT mutated token: got %q", tok)
			}
		})
	}

	// Same scheme+host with omitted token keeps existing token intact.
	sameHostBody, _ := json.Marshal(map[string]any{
		"enabled":  false,
		"baseUrl":  origURL + "/",
		"mappings": []map[string]string{},
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(sameHostBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("same-host PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp cd2WatchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.HasToken {
		t.Fatal("same-host PUT unexpectedly cleared token")
	}

	// Clearing baseUrl to "" with omitted token and clearToken=false MUST automatically clear the saved token.
	clearURLBody, _ := json.Marshal(map[string]any{
		"enabled":    false,
		"baseUrl":    "",
		"clearToken": false,
		"mappings":   []map[string]string{},
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(clearURLBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear baseUrl PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.HasToken || resp.BaseURL != "" {
		t.Fatalf("expected hasToken=false and empty baseUrl after clearing baseUrl, got %+v", resp)
	}
	hasTok, err := store.HasCD2WatchToken(t.Context())
	if err != nil {
		t.Fatalf("HasCD2WatchToken: %v", err)
	}
	if hasTok {
		t.Fatal("expected stored token deleted when baseUrl was cleared")
	}

	// Once token is cleared, pointing to a new host without token succeeds with hasToken=false (zero residual token).
	newHostBody, _ := json.Marshal(map[string]any{
		"enabled":  false,
		"baseUrl":  otherURL,
		"mappings": []map[string]string{},
	})
	rec = doIngestHTTP(t, handler, adminKey, http.MethodPut, "/admin/api/cd2-watch", string(newHostBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("new host PUT after clear status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.HasToken || resp.BaseURL != otherURL {
		t.Fatalf("unexpected response after re-pointing host: %+v", resp)
	}
}

type stubAdminWatchWatcher struct {
	stats fswatch.WatcherStats
}

func (w *stubAdminWatchWatcher) Start(_ context.Context) error { return nil }
func (w *stubAdminWatchWatcher) Close() error                  { return nil }
func (w *stubAdminWatchWatcher) Stats() fswatch.WatcherStats   { return w.stats }

func TestAdminWatchListLibrariesIncludesWatchStatus(t *testing.T) {
	t.Parallel()
	srv, store, coord, _, handler, adminKey, _ := setupAgentIngestFixture(t, ingest.Options{
		DelayUnit:          time.Millisecond,
		MinAggregateWindow: 5 * time.Millisecond,
		MaxAggregateWindow: 20 * time.Millisecond,
	})
	dirActive := t.TempDir()
	dirInit := t.TempDir()
	dirDegraded := t.TempDir()
	dirOff := t.TempDir()

	ctx := t.Context()
	for _, lib := range []database.Library{
		{ID: "lib-w-active", Name: "ActiveWatch", ProviderType: database.ProviderLocal, RootCID: "local:a", RootPath: dirActive, Enabled: true, WatchEnabled: true},
		{ID: "lib-w-init", Name: "InitWatch", ProviderType: database.ProviderLocal, RootCID: "local:i", RootPath: dirInit, Enabled: true, WatchEnabled: true},
		{ID: "lib-w-degraded", Name: "DegradedWatch", ProviderType: database.ProviderLocal, RootCID: "local:d", RootPath: dirDegraded, Enabled: true, WatchEnabled: true},
		{ID: "lib-w-off", Name: "NoWatch", ProviderType: database.ProviderLocal, RootCID: "local:o", RootPath: dirOff, Enabled: true, WatchEnabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	disableProbe := false
	fsMgr := fswatch.NewManager(store, coord, nil, fswatch.ManagerOptions{
		EnableStabilityProbe: &disableProbe,
		ProbeFunc: func(root string) localfs.MountProbeResult {
			return localfs.MountProbeResult{Kind: localfs.MountKindLocalNative, FSType: "ext4", ResolvedRoot: root, WatchSupported: true}
		},
		WatcherFactory: func(libraryID, _, _ string, _ fswatch.WatcherCallbacks, _ *slog.Logger) (fswatch.Watcher, error) {
			switch libraryID {
			case "lib-w-active":
				return &stubAdminWatchWatcher{stats: fswatch.WatcherStats{Active: true, WatchCount: 42, WatchLimit: 524288}}, nil
			case "lib-w-init":
				return &stubAdminWatchWatcher{stats: fswatch.WatcherStats{Active: true, Initializing: true, WatchCount: 7}}, nil
			case "lib-w-degraded":
				return &stubAdminWatchWatcher{stats: fswatch.WatcherStats{Active: false, Degraded: true, LastError: "INOTIFY_ENOSPC limit reached"}}, nil
			default:
				return &stubAdminWatchWatcher{stats: fswatch.WatcherStats{Active: true}}, nil
			}
		},
	})
	t.Cleanup(fsMgr.Close)
	if err := fsMgr.Sync(ctx); err != nil {
		t.Fatalf("fsMgr.Sync: %v", err)
	}
	srv.WithFSWatch(fsMgr)

	rec := doIngestHTTP(t, handler, adminKey, http.MethodGet, "/admin/api/libraries", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/libraries status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rows []adminLibraryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("unmarshal admin libraries response: %v", err)
	}
	byID := make(map[string]adminLibraryResponse, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}

	pubOf := func(internalID string) string {
		t.Helper()
		pub, err := store.PublicLibraryID(ctx, internalID)
		if err != nil {
			t.Fatal(err)
		}
		return pub
	}
	if st := byID[pubOf("lib-w-active")].WatchStatus; st == nil || !st.Active || st.Degraded || st.Initializing || st.WatchCount != 42 || st.WatchLimit != 524288 {
		t.Fatalf("unexpected lib-w-active watchStatus: %+v", st)
	}
	if st := byID[pubOf("lib-w-init")].WatchStatus; st == nil || !st.Initializing || st.Degraded || st.WatchCount != 7 {
		t.Fatalf("unexpected lib-w-init watchStatus: %+v", st)
	}
	if st := byID[pubOf("lib-w-degraded")].WatchStatus; st == nil || !st.Degraded || !strings.Contains(st.LastError, "INOTIFY_ENOSPC") {
		t.Fatalf("unexpected lib-w-degraded watchStatus: %+v", st)
	}
	if st := byID[pubOf("lib-w-off")].WatchStatus; st != nil {
		t.Fatalf("expected watchStatus omitted for unwatched library, got %+v", st)
	}
}
