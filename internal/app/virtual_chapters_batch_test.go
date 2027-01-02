package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makeBatchTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.SetRGBA(0, 0, color.RGBA{R: r, G: g, B: b, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func writeBatchTestZIP(t *testing.T, dest string, files map[string][]byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dest, err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", dest, err)
	}
	return int64(buf.Len())
}

func waitForBatchDone(t *testing.T, mgr *VirtualChaptersBatchManager, libID string) httpserver.VirtualChaptersBatchStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.LibraryParseStatus(libID)
		if !st.Running && st.FinishedAt != nil {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("batch parse for %s timed out; last=%+v", libID, mgr.LibraryParseStatus(libID))
	return httpserver.VirtualChaptersBatchStatus{}
}

func TestVirtualChaptersBatchManagerLocalAndThrottle(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	libDir := filepath.Join(tmpDir, "books")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "batch.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-local", Name: "Local Batch", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libDir, RootPath: libDir, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	p1 := makeBatchTestPNG(t, 200, 10, 10)
	p2 := makeBatchTestPNG(t, 10, 200, 10)
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-b','serb','lib-local','cid-b','BatchSeries','BatchSeries',8,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatalf("seed series: %v", err)
	}

	// Seed 1 multi-subfolder pack, 6 flat CBZs, and 1 PDF (8 total).
	packSize := writeBatchTestZIP(t, filepath.Join(libDir, "BatchSeries", "pack.cbz"), map[string][]byte{
		"Vol/Ch01/001.png": p1,
		"Vol/Ch01/002.png": p2,
		"Vol/Ch02/001.png": p2,
		"Vol/Ch02/002.png": p1,
		"Vol/Ch03/001.png": p1,
		"Vol/Ch03/002.png": p2,
	})
	seedBook := func(bid, name string, size int64, num float64) {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,'',?,?,?,?,'scan')`,
			bid, id.NewTSID(), "ser-b", "lib-local", "BatchSeries/"+name, "cid-b", name, size, "BatchSeries/"+name, nowStr, num, nowStr, nowStr); err != nil {
			t.Fatalf("seed book %s: %v", bid, err)
		}
	}
	seedBook("b-pack", "pack.cbz", packSize, 1)
	for i := 1; i <= 6; i++ {
		name := fmt.Sprintf("flat-%02d.cbz", i)
		sz := writeBatchTestZIP(t, filepath.Join(libDir, "BatchSeries", name), map[string][]byte{
			"001.png": p1,
			"002.png": p2,
		})
		seedBook(fmt.Sprintf("b-flat-%d", i), name, sz, float64(i+1))
	}
	pdfPath := filepath.Join(libDir, "BatchSeries", "doc.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.4\n"), 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
	seedBook("b-pdf", "doc.pdf", 9, 8)

	type progressEvent struct {
		at     time.Time
		status httpserver.VirtualChaptersBatchStatus
	}
	var (
		evMu   sync.Mutex
		events []progressEvent
	)
	mgr := newVirtualChaptersBatchManager(store, archSvc, logger, func(st httpserver.VirtualChaptersBatchStatus) {
		evMu.Lock()
		events = append(events, progressEvent{at: time.Now(), status: st})
		evMu.Unlock()
	})
	t.Cleanup(mgr.Close)

	initial, err := mgr.StartLibraryParse(ctx, "lib-local", false)
	if err != nil {
		t.Fatalf("StartLibraryParse: %v", err)
	}
	if !initial.Running || initial.Total != 8 {
		t.Fatalf("initial status = %+v, want running=true total=8", initial)
	}

	final := waitForBatchDone(t, mgr, "lib-local")
	if final.Total != 8 || final.Done != 8 || final.ParsedPacks != 1 || final.SingleBooks != 7 || final.Failed != 0 || final.Canceled {
		t.Fatalf("final status = %+v, want total=8 done=8 parsed=1 single=7 failed=0", final)
	}

	// Verify first frame (running=true, done=0) and final completion frame (running=false, done=8)
	// are both emitted, and intermediate throttled frames respect <= 10 Hz (100ms).
	evMu.Lock()
	captured := append([]progressEvent(nil), events...)
	evMu.Unlock()
	if len(captured) < 2 {
		t.Fatalf("expected >= 2 progress frames (first + completion), got %d", len(captured))
	}
	if !captured[0].status.Running || captured[0].status.Done != 0 {
		t.Fatalf("first frame = %+v, want running=true done=0", captured[0].status)
	}
	last := captured[len(captured)-1].status
	if last.Running || last.Done != 8 || last.FinishedAt == nil {
		t.Fatalf("final frame = %+v, want running=false done=8 finishedAt!=nil", last)
	}
	for i := 2; i < len(captured)-1; i++ {
		if gap := captured[i].at.Sub(captured[i-1].at); gap < 80*time.Millisecond {
			t.Fatalf("intermediate progress frame %d exceeded <= 10 Hz throttle (gap=%v)", i, gap)
		}
	}

	// Verify pack chapters persisted and record progress on chapter 1.
	chs, err := store.ListBookVirtualChapters(ctx, "b-pack")
	if err != nil || len(chs) != 3 {
		t.Fatalf("ListBookVirtualChapters = %d err=%v, want 3", len(chs), err)
	}
	vc0, err := store.VirtualChapterByID(ctx, chs[0].ID)
	if err != nil {
		t.Fatalf("VirtualChapterByID: %v", err)
	}
	doneTrue := true
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc0, &doneTrue, nil); err != nil {
		t.Fatalf("UpdateVirtualChapterReadProgressWithResult: %v", err)
	}

	// Second non-force run finds 0 unparsed candidates.
	st2, err := mgr.StartLibraryParse(ctx, "lib-local", false)
	if err != nil {
		t.Fatalf("second non-force StartLibraryParse: %v", err)
	}
	if st2.Total != 0 {
		t.Fatalf("second non-force total = %d, want 0", st2.Total)
	}
	waitForBatchDone(t, mgr, "lib-local")

	// Force re-parse preserves chapter vc_id and reading progress!
	st3, err := mgr.StartLibraryParse(ctx, "lib-local", true)
	if err != nil || st3.Total != 8 {
		t.Fatalf("force StartLibraryParse = %+v err=%v, want total=8", st3, err)
	}
	waitForBatchDone(t, mgr, "lib-local")
	progAfter, ok, err := store.VirtualChapterReadProgress(ctx, chs[0].ID)
	if err != nil || !ok || !progAfter.Completed {
		t.Fatalf("progress lost across batch force re-parse: %+v ok=%v err=%v", progAfter, ok, err)
	}
}

func TestVirtualChaptersBatchHTTPRemoteConfirmRBACAndCleanShutdown(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		hitRangeOnce sync.Once
		hitRangeCh   = make(chan struct{})
		releaseCh    = make(chan struct{})
	)
	slowDAV := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitRangeOnce.Do(func() { close(hitRangeCh) })
		select {
		case <-r.Context().Done():
		case <-releaseCh:
		}
		http.Error(w, "canceled", http.StatusRequestTimeout)
	}))
	t.Cleanup(func() {
		close(releaseCh)
		slowDAV.Close()
	})

	a, err := New(ctx, Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "vcadmin",
		InitialAdminPassword: "AdminPassword123!",
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	// Create a WebDAV account + library with 1 unparsed CBZ.
	if _, err := a.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd-vc-test",
			Name:          "SlowDAV",
			BaseURL:       slowDAV.URL,
			RatePerSecond: 50,
		},
	}, false); err != nil {
		_ = a.Close()
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-dav", Name: "Remote DAV", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: "wd-vc-test", RootCID: "webdav:wd-vc-test:/", RootPath: "/", Enabled: true,
	}); err != nil {
		_ = a.Close()
		t.Fatalf("UpsertLibrary: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-dav','serdav','lib-dav','cid-dav','RemoteSeries','RemoteSeries',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		_ = a.Close()
		t.Fatalf("seed series: %v", err)
	}
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-dav','bdav','ser-dav','lib-dav','RemoteSeries/pack.cbz','cid-dav','pack.cbz',4096,'RemoteSeries/pack.cbz','',?,1,?,?,'scan')`,
		nowStr, nowStr, nowStr); err != nil {
		_ = a.Close()
		t.Fatalf("seed book: %v", err)
	}

	// Non-admin user must receive 403 FORBIDDEN on all library batch parse endpoints.
	if _, err := a.store.CreateUser(ctx, database.CreateUserInput{
		Username: "vcsub", Password: "SubPassword123!",
		AllLibraries: true, AllowNSFW: false,
	}); err != nil {
		_ = a.Close()
		t.Fatalf("CreateUser: %v", err)
	}
	doReq := func(user, pass, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, bytes.NewBufferString(body))
		req.SetBasicAuth(user, pass)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		a.rawHandler.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/libraries/lib-dav/virtual-chapters/parse"},
		{http.MethodGet, "/api/v1/libraries/lib-dav/virtual-chapters/parse-status"},
		{http.MethodDelete, "/api/v1/libraries/lib-dav/virtual-chapters/parse"},
	} {
		rec := doReq("vcsub", "SubPassword123!", tc.method, tc.path, "")
		if rec.Code != http.StatusForbidden {
			_ = a.Close()
			t.Fatalf("non-admin %s %s = %d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Admin without confirmRemoteTraffic=true MUST get 409 REMOTE_TRAFFIC_CONFIRM_REQUIRED.
	rec409 := doReq("vcadmin", "AdminPassword123!", http.MethodPost, "/api/v1/libraries/lib-dav/virtual-chapters/parse", `{}`)
	if rec409.Code != http.StatusConflict {
		_ = a.Close()
		t.Fatalf("remote batch without confirm = %d, want 409 (body=%s)", rec409.Code, rec409.Body.String())
	}
	var errPayload map[string]any
	if err := json.Unmarshal(rec409.Body.Bytes(), &errPayload); err != nil || errPayload["code"] != "REMOTE_TRAFFIC_CONFIRM_REQUIRED" {
		_ = a.Close()
		t.Fatalf("unexpected 409 payload: %s", rec409.Body.String())
	}

	// With confirmRemoteTraffic=true -> 202 Accepted.
	rec202 := doReq("vcadmin", "AdminPassword123!", http.MethodPost, "/api/v1/libraries/lib-dav/virtual-chapters/parse", `{"confirmRemoteTraffic":true}`)
	if rec202.Code != http.StatusAccepted {
		_ = a.Close()
		t.Fatalf("remote batch with confirm = %d, want 202 (body=%s)", rec202.Code, rec202.Body.String())
	}
	select {
	case <-hitRangeCh:
	case <-time.After(5 * time.Second):
		_ = a.Close()
		t.Fatal("timed out waiting for batch worker to reach slow WebDAV")
	}

	// Second concurrent start for same library -> 409 ALREADY_RUNNING.
	recDup := doReq("vcadmin", "AdminPassword123!", http.MethodPost, "/api/v1/libraries/lib-dav/virtual-chapters/parse", `{"confirmRemoteTraffic":true}`)
	if recDup.Code != http.StatusConflict {
		_ = a.Close()
		t.Fatalf("duplicate library batch parse = %d, want 409 (body=%s)", recDup.Code, recDup.Body.String())
	}

	// Status endpoint shows running=true.
	recSt := doReq("vcadmin", "AdminPassword123!", http.MethodGet, "/api/v1/libraries/lib-dav/virtual-chapters/parse-status", "")
	if recSt.Code != http.StatusOK {
		_ = a.Close()
		t.Fatalf("parse-status = %d, want 200", recSt.Code)
	}
	var liveSt httpserver.VirtualChaptersBatchStatus
	if err := json.Unmarshal(recSt.Body.Bytes(), &liveSt); err != nil || !liveSt.Running {
		_ = a.Close()
		t.Fatalf("live parse-status = %+v err=%v, want running=true", liveSt, err)
	}

	// App.Close() while batch job is in flight MUST cancel cleanly without hanging!
	doneClose := make(chan error, 1)
	go func() { doneClose <- a.Close() }()
	select {
	case closeErr := <-doneClose:
		if closeErr != nil {
			t.Fatalf("app.Close with active virtual chapters batch: %v", closeErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("app.Close hung while virtual chapters batch job was active")
	}
	finalSt := a.vcBatch.LibraryParseStatus("lib-dav")
	if finalSt.Running || !finalSt.Canceled {
		t.Fatalf("final status after App.Close = %+v, want running=false canceled=true", finalSt)
	}
}

func TestVirtualChaptersBatchDisabledLibraryAbortAndLowPriority(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	libDir := filepath.Join(tmpDir, "books")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.Open(filepath.Join(tmpDir, "batch_p12.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-race", Name: "Race Lib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libDir, RootPath: libDir, Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	p1 := makeBatchTestPNG(t, 200, 10, 10)
	sz := writeBatchTestZIP(t, filepath.Join(libDir, "S", "pack.cbz"), map[string][]byte{
		"Ch1/001.png": p1, "Ch1/002.png": p1, "Ch2/001.png": p1, "Ch2/002.png": p1,
	})
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-r','sr','lib-race','cid-r','S','S',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-r','br','s-r','lib-race','S/pack.cbz','cid-r','pack.cbz',?,'S/pack.cbz','',?,1,?,?,'scan')`,
		sz, nowStr, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByIDAny(ctx, "b-r")
	if err != nil {
		t.Fatal(err)
	}

	// Verify batch job context is tagged with netlimit.WithLowPriority (§3.4 / §5.17).
	jobCtx, cancel := newVirtualChaptersBatchJobContext()
	defer cancel()
	if !netlimit.IsLowPriority(jobCtx) {
		t.Fatal("newVirtualChaptersBatchJobContext() must tag context with netlimit.WithLowPriority")
	}

	// Simulate the registration-window race: library is disabled before worker starts.
	mgr := newVirtualChaptersBatchManager(store, archSvc, logger, nil)
	t.Cleanup(mgr.Close)
	job := &vcLibraryJob{
		cancel: cancel,
		status: httpserver.VirtualChaptersBatchStatus{Running: true, LibraryID: "lib-race", Total: 1},
	}
	mgr.jobs["lib-race"] = job
	mgr.runLibraryParseJob(jobCtx, job, "lib-race", []database.Book{book}, false)
	st := mgr.LibraryParseStatus("lib-race")
	if st.Running || !st.Canceled || st.Done != 0 {
		t.Fatalf("disabled-library worker status = %+v, want running=false canceled=true done=0", st)
	}
	if refreshed, err := store.BookByIDAny(ctx, "b-r"); err != nil || refreshed.VirtualChaptersState != database.VirtualChaptersStateUnparsed {
		t.Fatalf("disabled library book should remain unparsed, got %+v err=%v", refreshed, err)
	}
}
