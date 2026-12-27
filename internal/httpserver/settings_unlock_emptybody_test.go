package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func TestAdminAndAgentSettingsUnifiedValidationAndHotReload(t *testing.T) {
	t.Parallel()

	srv, store, client, _, _, _ := newRetainedTestServer(t)
	ctx := t.Context()

	koboSvc, err := kobo.NewService(ctx, t.TempDir(), store, srv.archive)
	if err != nil {
		t.Fatalf("kobo.NewService: %v", err)
	}
	t.Cleanup(koboSvc.Close)
	srv.WithKobo(koboSvc)

	doRaw := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("adminuser", "AdminPass123!")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Host = "example.com"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Both Admin PUT and Agent PATCH reject fractional/overflow numbers on integer fields
	//    and invalid/out-of-range api_rate_per_second values.
	invalidPayloads := []string{
		`{"page_prefetch_count":0.5}`,
		`{"page_prefetch_count":1.5}`,
		`{"page_prefetch_count":1e30}`,
		`{"range_cache_max_bytes":1.5}`,
		`{"page_cache_max_bytes":-1}`,
		`{"api_rate_burst":3.5}`,
		`{"api_rate_burst":1e30}`,
		`{"volume_index_prefetch_remaining_pages":0}`,
		`{"volume_index_prefetch_remaining_pages":101}`,
		`{"volume_index_prefetch_remaining_pages":1.5}`,
		`{"api_rate_per_second":"abc"}`,
		`{"api_rate_per_second":"NaN"}`,
		`{"api_rate_per_second":"Inf"}`,
		`{"api_rate_per_second":"-Inf"}`,
		`{"api_rate_per_second":0}`,
		`{"api_rate_per_second":-1}`,
		`{"api_rate_per_second":1e-15}`,
		`{"api_rate_per_second":0.049}`,
		`{"api_rate_per_second":1000.1}`,
		`{"api_rate_per_second":true}`,
		`{"api_rate_per_second":null}`,
		`{"kobo_cache_max_gib":1.5}`,
		`{"kobo_cache_max_gib":0}`,
	}
	for _, body := range invalidPayloads {
		for _, ep := range []struct{ method, path string }{
			{http.MethodPut, "/admin/api/settings"},
			{http.MethodPatch, "/api/agent/v1/settings"},
		} {
			rec := doRaw(ep.method, ep.path, body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_SETTING") {
				t.Errorf("%s %s body=%s => %d %s, want 400 INVALID_SETTING", ep.method, ep.path, body, rec.Code, rec.Body.String())
			}
		}
	}

	// 2. Both endpoints accept valid finite api_rate_per_second [0.05, 1000] and hot-reload limiter.
	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   string
	}{
		{http.MethodPut, "/admin/api/settings", `{"api_rate_per_second":0.05,"api_rate_burst":4}`, "0.05"},
		{http.MethodPatch, "/api/agent/v1/settings", `{"api_rate_per_second":1.5,"api_rate_burst":7}`, "1.5"},
		{http.MethodPut, "/admin/api/settings", `{"api_rate_per_second":"1000"}`, "1000"},
	} {
		rec := doRaw(tc.method, tc.path, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s %s => %d %s", tc.method, tc.path, tc.body, rec.Code, rec.Body.String())
		}
		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["api_rate_per_second"] != tc.want {
			t.Fatalf("%s %s api_rate_per_second=%q, want %q", tc.method, tc.path, resp["api_rate_per_second"], tc.want)
		}
	}
	if got := client.LimiterBurst(); got != 7 {
		t.Fatalf("after hot reload LimiterBurst() = %d, want 7", got)
	}

	// 3. Agent PATCH updating page_cache_max_bytes & range_cache_max_bytes immediately triggers cache.EnforceLimit.
	if err := srv.cache.Put(ctx, cache.TypePage, "agent-page-1", bytes.Repeat([]byte("p"), 512), 1024*1024); err != nil {
		t.Fatalf("cache.Put(page 1): %v", err)
	}
	if err := srv.cache.Put(ctx, cache.TypePage, "agent-page-2", bytes.Repeat([]byte("q"), 512), 1024*1024); err != nil {
		t.Fatalf("cache.Put(page 2): %v", err)
	}
	if err := srv.cache.Put(ctx, cache.TypeRange, "agent-range-1", bytes.Repeat([]byte("r"), 512), 1024*1024); err != nil {
		t.Fatalf("cache.Put(range 1): %v", err)
	}
	if err := srv.cache.Put(ctx, cache.TypeRange, "agent-range-2", bytes.Repeat([]byte("s"), 512), 1024*1024); err != nil {
		t.Fatalf("cache.Put(range 2): %v", err)
	}
	recEvict := doRaw(http.MethodPatch, "/api/agent/v1/settings", `{"page_cache_max_bytes":600,"range_cache_max_bytes":600,"kobo_convert_qps":3.5,"kobo_cache_max_gib":2}`)
	if recEvict.Code != http.StatusOK {
		t.Fatalf("agent PATCH cache/kobo hot reload => %d %s", recEvict.Code, recEvict.Body.String())
	}
	stats, err := srv.cache.Stats(ctx)
	if err != nil {
		t.Fatalf("cache.Stats: %v", err)
	}
	for _, st := range stats {
		if st.Bytes > 600 || st.Files != 1 {
			t.Fatalf("expected immediate cache eviction to <=600B (1 file) for %s after agent PATCH, got %+v", st.Type, st)
		}
	}
	if gotQPS := koboSvc.Queue.Status().QPS; gotQPS != 3.5 {
		t.Fatalf("agent PATCH kobo_convert_qps did not hot-reload: got %v, want 3.5", gotQPS)
	}
}

func TestAdminUnlockMountChainAntiLoopAndNSFWElevation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "admin-unlock-mount.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(tmpDir, "thumbs"), tmpDir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)

	srv := New(store, nil, nil, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: tmpDir}, logger)
	t.Cleanup(srv.Close)

	physRoot := filepath.Join(tmpDir, "phys")
	nsfwEncCBZ := filepath.Join(physRoot, "AdultLocked", "Vol01.cbz")
	writeEncryptedCBZForHTTPTest(t, nsfwEncCBZ, "pw-nsfw-999", 2, true)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-phys", Name: "Physical", ProviderType: database.ProviderLocal,
		RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser-nsfw-enc','0SRNSFWENC001','lib-phys','AdultLocked','AdultLocked','Physical/AdultLocked',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES
		 ('ser-nsfw-enc','AdultLocked',1,'` + now + `')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk-nsfw-enc','0BKNSFWENC001','ser-nsfw-enc','lib-phys','AdultLocked/Vol01.cbz','AdultLocked','Vol01.cbz',2048,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed nsfw encrypted book: %v", err)
		}
	}

	// Sub-user with AllowNSFW=true, ShowNSFW=false (default), CanMount=true on lib-phys.
	nsfwMounter, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:            "nsfw-mounter",
		Password:            "NsfwMountPass123!",
		AllowNSFW:           true,
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib-phys"},
		MountableLibraryIDs: []string{"lib-phys"},
	})
	if err != nil {
		t.Fatalf("CreateUser(nsfw-mounter): %v", err)
	}
	nsfwMounterKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, nsfwMounter.Scope()), "nsfw-mounter-key")
	if err != nil {
		t.Fatalf("CreateAPIKey(nsfw-mounter): %v", err)
	}

	// Sub-user with AllowNSFW=false, CanMount=true on lib-phys.
	safeMounter, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:            "safe-mounter",
		Password:            "SafeMountPass123!",
		AllowNSFW:           false,
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib-phys"},
		MountableLibraryIDs: []string{"lib-phys"},
	})
	if err != nil {
		t.Fatalf("CreateUser(safe-mounter): %v", err)
	}
	safeMounterKey, _, err := store.CreateAPIKey(database.WithUserScope(ctx, safeMounter.Scope()), "safe-mounter-key")
	if err != nil {
		t.Fatalf("CreateAPIKey(safe-mounter): %v", err)
	}

	localID, err := store.InstanceIdentityID(ctx)
	if err != nil {
		t.Fatalf("InstanceIdentityID: %v", err)
	}

	const unlockPath = "/admin/api/books/0BKNSFWENC001/unlock"

	// 1. Self-mount loop & >3 hops rejected by mountChainMiddleware on /admin/api/books/{id}/unlock.
	for _, badChain := range []string{localID, "peer-a," + localID, "n1,n2,n3,n4"} {
		rec := doMountAPIJSONReq(srv, http.MethodPost, unlockPath, nsfwMounterKey,
			map[string]any{"password": "pw-nsfw-999"}, map[string]string{HeaderMAMountChain: badChain})
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "REMOTE_MOUNT_CYCLE_DETECTED" {
			t.Fatalf("chain=%q /admin/api unlock = %d/%s body=%s, want 400/REMOTE_MOUNT_CYCLE_DETECTED",
				badChain, rec.Code, errorCode(t, rec), rec.Body.String())
		}
	}

	// 2. allow_downstream_mount=false + X-MA-Mount-Chain fails closed with 403 REMOTE_MOUNT_DISABLED.
	recDisabled := doMountAPIJSONReq(srv, http.MethodPost, unlockPath, nsfwMounterKey,
		map[string]any{"password": "pw-nsfw-999"}, map[string]string{HeaderMAMountChain: "downstream-peer-1"})
	if recDisabled.Code != http.StatusForbidden || errorCode(t, recDisabled) != "REMOTE_MOUNT_DISABLED" {
		t.Fatalf("disabled downstream mount /admin/api unlock = %d/%s, want 403/REMOTE_MOUNT_DISABLED",
			recDisabled.Code, errorCode(t, recDisabled))
	}

	// 3. Enable allow_downstream_mount=true:
	if err := store.SetSetting(ctx, database.AllowDownstreamMountKey, "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}

	// 3a. Without X-MA-Mount-Chain, nsfwMounter (ShowNSFW=false) cannot see NSFW book (404).
	recNoChain := doMountAPIJSONReq(srv, http.MethodPost, unlockPath, nsfwMounterKey,
		map[string]any{"password": "pw-nsfw-999"}, nil)
	if recNoChain.Code != http.StatusNotFound {
		t.Fatalf("without mount chain ShowNSFW=false /admin/api unlock = %d, want 404", recNoChain.Code)
	}

	// 3b. Sub-user with AllowNSFW=false + valid X-MA-Mount-Chain remains blocked from NSFW book (404).
	recSafeUser := doMountAPIJSONReq(srv, http.MethodPost, unlockPath, safeMounterKey,
		map[string]any{"password": "pw-nsfw-999"}, map[string]string{HeaderMAMountChain: "downstream-peer-1"})
	if recSafeUser.Code != http.StatusNotFound {
		t.Fatalf("AllowNSFW=false with mount chain /admin/api unlock = %d body=%s, want 404", recSafeUser.Code, recSafeUser.Body.String())
	}

	// 3c. Sub-user with AllowNSFW=true, ShowNSFW=false, CanMount=true + valid X-MA-Mount-Chain
	//     elevates ShowNSFW for the request and unlocks the encrypted NSFW volume (200 OK).
	recOK := doMountAPIJSONReq(srv, http.MethodPost, unlockPath, nsfwMounterKey,
		map[string]any{"password": "pw-nsfw-999"}, map[string]string{HeaderMAMountChain: "downstream-peer-1"})
	if recOK.Code != http.StatusOK {
		t.Fatalf("AllowNSFW=true ShowNSFW=false with mount chain /admin/api unlock = %d body=%s, want 200", recOK.Code, recOK.Body.String())
	}
	if recOK.Header().Get(HeaderMAInstanceID) != localID {
		t.Fatalf("expected %s=%q header, got %q", HeaderMAInstanceID, localID, recOK.Header().Get(HeaderMAInstanceID))
	}

	// Persisted user show_nsfw must remain false after request elevation.
	reloaded, err := store.UserByID(ctx, nsfwMounter.ID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	if reloaded.ShowNSFW {
		t.Fatal("mount-chain unlock unexpectedly mutated persisted user ShowNSFW to true")
	}
}

func TestOptionalPostBodyChunkedEmptyBodyCompatibility(t *testing.T) {
	t.Parallel()

	srv, store, _, _, _, _ := newRetainedTestServer(t)
	ctx := t.Context()

	metaMgr, err := extmeta.NewManager(store, nil, nil, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)), extmeta.ManagerOptions{})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}
	t.Cleanup(metaMgr.Close)
	srv.WithMetadata(metaMgr)

	adminKey, _, err := store.CreateAPIKey(ctx, "chunked-empty-test")
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	doChunkedEmptyPost := func(path string, auth bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, io.NopCloser(bytes.NewReader(nil)))
		req.ContentLength = -1 // simulate HTTP/2 or HTTP/1.1 Transfer-Encoding: chunked empty body
		if auth {
			req.Header.Set("X-API-Key", adminKey)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /api/agent/v1/auth/requests (agent_auth.go:createAgentAuthRequest)
	recCreate := doChunkedEmptyPost("/api/agent/v1/auth/requests", false)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("chunked empty POST /api/agent/v1/auth/requests = %d body=%s, want 201", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil || created.RequestID == "" {
		t.Fatalf("decode created auth request: %v body=%s", err, recCreate.Body.String())
	}

	// 2. POST /admin/api/agent/auth-requests/{id}/approve (agent_auth.go:approveAdminAgentAuthRequest)
	recApprove := doChunkedEmptyPost("/admin/api/agent/auth-requests/"+created.RequestID+"/approve", true)
	if recApprove.Code != http.StatusOK {
		t.Fatalf("chunked empty POST /admin/api/agent/auth-requests/{id}/approve = %d body=%s, want 200", recApprove.Code, recApprove.Body.String())
	}

	// 3. POST /api/agent/v1/metadata/scrape (agent_extmeta.go:agentStartMetadataScrape)
	recScrape := doChunkedEmptyPost("/api/agent/v1/metadata/scrape", true)
	if recScrape.Code == http.StatusBadRequest && errorCode(t, recScrape) == "INVALID_REQUEST" {
		t.Fatalf("chunked empty POST /api/agent/v1/metadata/scrape rejected empty body: %d %s", recScrape.Code, recScrape.Body.String())
	}

	// 4. POST /admin/api/metadata/sources/{id}/tag-dictionary/sync (extmeta.go:startMetadataTagDictionarySync)
	recTagSync := doChunkedEmptyPost("/admin/api/metadata/sources/nonexistent/tag-dictionary/sync", true)
	if recTagSync.Code == http.StatusBadRequest && errorCode(t, recTagSync) == "INVALID_REQUEST" {
		t.Fatalf("chunked empty POST tag-dictionary/sync rejected empty body: %d %s", recTagSync.Code, recTagSync.Body.String())
	}

	// 5. POST /admin/api/metadata/sources/{id}/sync (extmeta.go:startMetadataSync)
	recSync := doChunkedEmptyPost("/admin/api/metadata/sources/nonexistent/sync", true)
	if recSync.Code == http.StatusBadRequest && errorCode(t, recSync) == "INVALID_REQUEST" {
		t.Fatalf("chunked empty POST metadata source sync rejected empty body: %d %s", recSync.Code, recSync.Body.String())
	}

	// Malformed JSON on chunked request must still fail with 400 INVALID_REQUEST.
	badReq := httptest.NewRequest(http.MethodPost, "/api/agent/v1/auth/requests", io.NopCloser(strings.NewReader(`{"clientName":`)))
	badReq.ContentLength = -1
	badRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest || errorCode(t, badRec) != "INVALID_REQUEST" {
		t.Fatalf("malformed chunked JSON = %d/%s, want 400/INVALID_REQUEST", badRec.Code, errorCode(t, badRec))
	}
}

func TestCreateLibraryAtomicCryptSecretRollback_S01F04(t *testing.T) {
	t.Parallel()

	srv, store, _, _, _, _ := newRetainedTestServer(t)
	ctx := t.Context()

	okDir := t.TempDir()
	failDir := t.TempDir()

	postCreate := func(name, rootPath string) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"name":         name,
			"providerType": "local",
			"rootPath":     rootPath,
			"enabled":      true,
			"crypt": map[string]any{
				"enabled":  true,
				"password": "test-crypt-password-123",
			},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/admin/api/libraries", strings.NewReader(string(payload)))
		req.SetBasicAuth("adminuser", "AdminPass123!")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Host = "example.com"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Simulate failure during the crypt-secret UPDATE phase via SQLite trigger.
	//    Single-transaction UpsertLibraryWithCryptSecret must roll back the INSERT
	//    so zero half-created plaintext enabled=1, crypt_enabled=0 library remains.
	if _, err := store.DB().ExecContext(ctx, `
CREATE TRIGGER test_fail_crypt_update
BEFORE UPDATE OF crypt_password ON libraries
BEGIN
  SELECT RAISE(ABORT, 'simulated crypt secret write failure');
END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	failRec := postCreate("Atomic Fail Crypt", failDir)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when crypt secret update fails, got %d body=%s", failRec.Code, failRec.Body.String())
	}
	libsAfterFail, err := store.Libraries(ctx, true)
	if err != nil {
		t.Fatalf("Libraries after failed create: %v", err)
	}
	for _, lib := range libsAfterFail {
		if lib.Name == "Atomic Fail Crypt" || lib.RootPath == failDir {
			t.Fatalf("half-created library leaked after crypt secret failure: %+v", lib)
		}
	}

	// 2. Drop trigger and verify valid encrypted library creation commits atomically.
	if _, err := store.DB().ExecContext(ctx, `DROP TRIGGER test_fail_crypt_update`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	okRec := postCreate("Atomic OK Crypt", okDir)
	if okRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid crypt library create, got %d body=%s", okRec.Code, okRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created library: %v", err)
	}
	if created.ID == "" {
		t.Fatalf("expected non-empty library id, got body=%s", okRec.Body.String())
	}
	storedLib, err := store.Library(ctx, created.ID)
	if err != nil {
		t.Fatalf("store.Library: %v", err)
	}
	if !storedLib.CryptEnabled {
		t.Fatalf("expected stored library CryptEnabled=true, got %+v", storedLib)
	}
	sec, err := store.LibraryCryptSecret(ctx, created.ID)
	if err != nil {
		t.Fatalf("LibraryCryptSecret: %v", err)
	}
	if !sec.Enabled || sec.Password == "" {
		t.Fatalf("expected persisted crypt secret, got enabled=%v password_empty=%v", sec.Enabled, sec.Password == "")
	}
}
