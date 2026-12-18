package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func TestAdminSweepPrefsAndLibrariesSweepHTTP(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "sweep-http.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", v33TestPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader", Password: v33TestPassword, AllLibraries: true,
	}); err != nil {
		t.Fatal(err)
	}

	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": makeTestPNGBytes(t, 40, 120, 200),
	})
	var remoteReads atomic.Int32
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteReads.Add(1)
		http.ServeContent(w, r, "01.cbz", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(davSrv.Close)

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "HTTPDAV", BaseURL: davSrv.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	writeCBZFile := func(dst string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, cbzBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	saDir := filepath.Join(dir, "Standalone")
	writeCBZFile(filepath.Join(saDir, "SoloSeries", "01.cbz"))
	uLocalDir := filepath.Join(dir, "UnionLocal")
	writeCBZFile(filepath.Join(uLocalDir, "LocalUnionSeries", "01.cbz"))

	for _, lib := range []database.Library{
		{ID: "lib-sa", Name: "Standalone Local", ProviderType: database.ProviderLocal, RootCID: "local:" + saDir, RootPath: saDir, Enabled: true},
		{ID: "lib-u-local", Name: "Union Local", ProviderType: database.ProviderLocal, RootCID: "local:" + uLocalDir, RootPath: uLocalDir, Enabled: true},
		{ID: "lib-u-remote", Name: "Union Remote", ProviderType: database.ProviderWebDAV, WebDAVAccountID: acct.ID, RootCID: "webdav:lib-u-remote", RootPath: "/remote", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-rem','lib-u-remote','s-rem','RemoteUnionSeries','Union Remote/RemoteUnionSeries',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES('b-rem','s-rem','lib-u-remote','/remote/RemoteUnionSeries/01.cbz','s-rem','','01.cbz',?,1,?,?,?,?, 'scan')`,
		len(cbzBytes), now, now, now, now); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Union", true, []string{"lib-u-local", "lib-u-remote"})
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)
	bgmSvc, err := bangumi.NewService(store, filepath.Join(dir, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	pipeMgr := pipeline.New(store, scanMgr, bgmSvc, coverMgr, logger)
	t.Cleanup(pipeMgr.Close)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, bgmSvc).
		WithPipeline(pipeMgr)

	doReq := func(user, method, path string, body any, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.SetBasicAuth(user, v33TestPassword)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s (user=%s): status=%d want %d body=%s", method, path, user, rec.Code, wantStatus, rec.Body.String())
		}
		return rec
	}

	// 1. Non-admin gets 403 on all sweep endpoints.
	doReq("reader", http.MethodGet, "/admin/api/sweep-prefs", nil, http.StatusForbidden)
	doReq("reader", http.MethodPut, "/admin/api/libraries/lib-sa/sweep-pref", map[string]any{"remembered": true}, http.StatusForbidden)
	doReq("reader", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{"libraryIds": []string{"lib-sa"}}, http.StatusForbidden)

	// 2. Capture shelf_revision.catalog before GET/PUT sweep-prefs (must stay unchanged).
	var catalogBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogBefore); err != nil {
		t.Fatal(err)
	}

	// GET empty sweep-prefs.
	emptyRec := doReq("owner", http.MethodGet, "/admin/api/sweep-prefs", nil, http.StatusOK)
	var listResp struct {
		Prefs map[string]database.LibrarySweepPref `json:"prefs"`
	}
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Prefs) != 0 {
		t.Fatalf("expected empty sweep prefs initially, got %+v", listResp.Prefs)
	}

	// Configure a schedule on unionLib so we can assert complete decoupling.
	doReq("owner", http.MethodPut, "/admin/api/libraries/"+unionLib.ID+"/schedule", map[string]any{
		"enabled": true, "frequency": "daily", "timeOfDay": "02:30",
		"scanMemberLibraryIds": []string{"lib-u-remote"}, "autoBangumi": true, "autoCoverLimit": 0,
	}, http.StatusOK)

	// Validation checks on PUT /sweep-pref.
	doReq("owner", http.MethodPut, "/admin/api/libraries/missing-lib/sweep-pref", map[string]any{"remembered": true}, http.StatusNotFound)
	doReq("owner", http.MethodPut, "/admin/api/libraries/lib-u-local/sweep-pref", map[string]any{"remembered": true}, http.StatusBadRequest)
	doReq("owner", http.MethodPut, "/admin/api/libraries/lib-sa/sweep-pref", map[string]any{
		"remembered": true, "extractRemoteCover": true, "remoteCoverLimit": 0,
	}, http.StatusBadRequest)

	// Save sweep-pref on lib-sa via PUT.
	putRec := doReq("owner", http.MethodPut, "/admin/api/libraries/lib-sa/sweep-pref", map[string]any{
		"remembered": true, "extractLocalCover": true, "extractRemoteCover": false, "remoteCoverLimit": 5,
	}, http.StatusOK)
	var savedSA database.LibrarySweepPref
	if err := json.Unmarshal(putRec.Body.Bytes(), &savedSA); err != nil {
		t.Fatal(err)
	}
	if !savedSA.Remembered || !savedSA.ExtractLocalCover || savedSA.RemoteCoverLimit != 5 {
		t.Fatalf("unexpected PUT sweep-pref response: %+v", savedSA)
	}

	var catalogAfterPrefs int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogAfterPrefs); err != nil {
		t.Fatal(err)
	}
	if catalogAfterPrefs != catalogBefore {
		t.Fatalf("GET/PUT sweep-prefs bumped shelf_revision.catalog: %d -> %d", catalogBefore, catalogAfterPrefs)
	}

	waitRuns := func(runIDs []string) []database.PipelineRun {
		t.Helper()
		out := make([]database.PipelineRun, len(runIDs))
		deadline := time.Now().Add(15 * time.Second)
		for i, id := range runIDs {
			for {
				run, err := pipeMgr.Run(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if run.Status != "queued" && run.Status != "running" {
					out[i] = run
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("pipeline %s timed out: %+v", id, run)
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
		return out
	}

	// 3. Single mixed-union sweep with remember=true and ONLY local cover extraction:
	// must remember pref, leave schedule untouched, extract local cover, and touch remote WebDAV 0 times!
	sweepRec1 := doReq("owner", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{
		"libraryIds": []string{unionLib.ID},
		"overrides": map[string]any{
			unionLib.ID: map[string]any{
				"scanMemberLibraryIds": []string{"lib-u-local"},
				"extractLocalCover":    true,
				"extractRemoteCover":   false,
				"remoteCoverLimit":     5,
			},
		},
		"remember": true,
	}, http.StatusAccepted)
	var sweepResp1 struct {
		Started       int                                  `json:"started"`
		AlreadyQueued int                                  `json:"alreadyQueued"`
		Failed        int                                  `json:"failed"`
		RunIDs        []string                             `json:"runIds"`
		Prefs         map[string]database.LibrarySweepPref `json:"prefs"`
	}
	if err := json.Unmarshal(sweepRec1.Body.Bytes(), &sweepResp1); err != nil {
		t.Fatal(err)
	}
	if sweepResp1.Started != 1 || sweepResp1.Failed != 0 || len(sweepResp1.RunIDs) != 1 {
		t.Fatalf("unexpected sweepResp1: %+v", sweepResp1)
	}
	localUnionPubID, err := store.PublicLibraryID(ctx, "lib-u-local")
	if err != nil {
		t.Fatal(err)
	}
	if uPref := sweepResp1.Prefs[unionLib.PublicID()]; !uPref.Remembered || !uPref.ExtractLocalCover || uPref.ExtractRemoteCover ||
		len(uPref.ScanMemberLibraryIDs) != 1 || uPref.ScanMemberLibraryIDs[0] != localUnionPubID {
		t.Fatalf("expected remembered union sweep pref in response, got %+v", uPref)
	}
	done1 := waitRuns(sweepResp1.RunIDs)
	if done1[0].Status != "success" || done1[0].TriggerType != "sweep" || done1[0].CoverRunID == "" ||
		!strings.Contains(done1[0].Summary, "补封面生成 1") {
		t.Fatalf("unexpected mixed union sweep run: %+v", done1[0])
	}
	if reads := remoteReads.Load(); reads != 0 {
		t.Fatalf("local-only union HTTP sweep touched remote WebDAV %d times, want 0", reads)
	}

	// Verify union schedule remained intact!
	sched, err := store.LibrarySchedule(ctx, unionLib.ID)
	if err != nil || len(sched.ScanMemberLibraryIDs) != 1 || sched.ScanMemberLibraryIDs[0] != "lib-u-remote" || sched.TimeOfDay != "02:30" {
		t.Fatalf("library_schedules unexpectedly changed: %+v, err=%v", sched, err)
	}

	// 4. Batch sweep with useSaved=true + duplicate alreadyQueued check.
	// Submit both lib-sa and unionLib together, then immediately submit lib-sa again while queued/running.
	sweepRec2 := doReq("owner", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{
		"libraryIds": []string{"lib-sa", unionLib.ID},
		"useSaved":   true,
	}, http.StatusAccepted)
	var sweepResp2 struct {
		Started       int      `json:"started"`
		AlreadyQueued int      `json:"alreadyQueued"`
		Failed        int      `json:"failed"`
		RunIDs        []string `json:"runIds"`
	}
	if err := json.Unmarshal(sweepRec2.Body.Bytes(), &sweepResp2); err != nil {
		t.Fatal(err)
	}
	if sweepResp2.Started != 2 || sweepResp2.Failed != 0 || len(sweepResp2.RunIDs) != 2 {
		t.Fatalf("unexpected batch sweepResp2: %+v", sweepResp2)
	}
	// Duplicate submission for the second queued library (unionLib is guaranteed queued while lib-sa runs first on single worker).
	dupRec := doReq("owner", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{
		"libraryIds": []string{unionLib.ID},
		"useSaved":   true,
	}, http.StatusAccepted)
	var dupResp struct {
		Started       int `json:"started"`
		AlreadyQueued int `json:"alreadyQueued"`
		Failed        int `json:"failed"`
	}
	if err := json.Unmarshal(dupRec.Body.Bytes(), &dupResp); err != nil {
		t.Fatal(err)
	}
	if dupResp.AlreadyQueued != 1 || dupResp.Started != 0 {
		t.Fatalf("expected alreadyQueued=1 for duplicate sweep, got %+v", dupResp)
	}
	done2 := waitRuns(sweepResp2.RunIDs)
	for _, r := range done2 {
		if r.Status != "success" {
			t.Fatalf("batch sweep run failed: %+v", r)
		}
	}

	// 5. Sub-library sweep triggers sub-library scan + parent union refresh.
	subRec := doReq("owner", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{
		"libraryIds": []string{"lib-u-local"},
		"useSaved":   true,
	}, http.StatusAccepted)
	var subResp struct {
		Started int      `json:"started"`
		RunIDs  []string `json:"runIds"`
	}
	if err := json.Unmarshal(subRec.Body.Bytes(), &subResp); err != nil {
		t.Fatal(err)
	}
	if subResp.Started != 1 || len(subResp.RunIDs) != 1 {
		t.Fatalf("unexpected sub-library sweep response: %+v", subResp)
	}
	subDone := waitRuns(subResp.RunIDs)
	if subDone[0].Status != "success" || !strings.Contains(subDone[0].Summary, "已刷新所属联合库") {
		t.Fatalf("unexpected sub-library sweep completion: %+v", subDone[0])
	}
}
