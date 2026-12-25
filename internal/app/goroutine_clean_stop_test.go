package app

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
)

const internalModulePrefix = "github.com/xJogger/fake-komga-115/internal/"

func collectLiveInternalGoroutines(excludeSubstr string) []string {
	buf := make([]byte, 256<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, len(buf)*2)
	}
	blocks := strings.Split(strings.TrimSpace(string(buf)), "\n\n")
	var leaked []string
	for _, blk := range blocks {
		if excludeSubstr != "" && strings.Contains(blk, excludeSubstr) {
			continue
		}
		if strings.Contains(blk, internalModulePrefix) {
			leaked = append(leaked, blk)
		}
	}
	return leaked
}

func buildTestStopCBZ(t *testing.T) ([]byte, []archive.PageEntry) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := make([]archive.PageEntry, 0, 5)
	for i := 1; i <= 5; i++ {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		img.SetRGBA(0, 0, color.RGBA{R: uint8(i * 40), G: 120, B: 200, A: 255})
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img); err != nil {
			t.Fatalf("png.Encode: %v", err)
		}
		raw := make([]byte, 32<<10)
		copy(raw, pngBuf.Bytes())
		name := fmt.Sprintf("%03d.png", i)
		hdr := &zip.FileHeader{
			Name:               name,
			Method:             zip.Store,
			CRC32:              crc32.ChecksumIEEE(raw),
			CompressedSize64:   uint64(len(raw)),
			UncompressedSize64: uint64(len(raw)),
		}
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			t.Fatalf("CreateRaw: %v", err)
		}
		if _, err := w.Write(raw); err != nil {
			t.Fatalf("Write: %v", err)
		}
		entries = append(entries, archive.PageEntry{
			Number:           i,
			Name:             name,
			Format:           "zip",
			ArchiveIndex:     i,
			CompressedSize:   uint64(len(raw)),
			UncompressedSize: uint64(len(raw)),
			Method:           zip.Store,
			MimeType:         "image/png",
			CRC32:            crc32.ChecksumIEEE(raw),
		})
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	return buf.Bytes(), entries
}

func TestAppCloseGoroutineCleanStopUnderFullWorkload(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Slow mock WebDAV server for an in-flight scan (blocks PROPFIND until ctx cancel),
	//    an in-flight pagePrefetcher on a hot indexed book, AND an in-flight cold archive
	//    index build + TypeRange async load (blocks Range GET until ctx cancel).
	var (
		scanEnteredOnce      sync.Once
		scanEntered          = make(chan struct{})
		prefetchEnteredOnce  sync.Once
		prefetchEntered      = make(chan struct{})
		coldIndexEnteredOnce sync.Once
		coldIndexEntered     = make(chan struct{})
	)
	cbzBytes, pageEntries := buildTestStopCBZ(t)
	slowWebDAV := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			// Drain PROPFIND XML body so net/http starts background read and propagates client disconnect to r.Context().
			_, _ = io.Copy(io.Discard, r.Body)
			scanEnteredOnce.Do(func() { close(scanEntered) })
			<-r.Context().Done()
			return
		case http.MethodGet:
			if strings.Contains(r.URL.Path, "ColdSeries") {
				coldIndexEnteredOnce.Do(func() { close(coldIndexEntered) })
			} else {
				prefetchEnteredOnce.Do(func() { close(prefetchEntered) })
			}
			<-r.Context().Done()
			return
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer slowWebDAV.Close()

	// 2. Mock upstream remote_ma SSE server (holds SSE stream open until ctx cancel).
	var (
		rmSSEOnce    sync.Once
		rmSSEEntered = make(chan struct{})
	)
	mockRemoteMA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-MA-Instance-ID", "upstream-remote-ma-stop-probe")
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, ": connected\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			rmSSEOnce.Do(func() { close(rmSSEEntered) })
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"instanceId":"upstream-remote-ma-stop-probe","unchanged":true,"cursor":"c1"}`)
	}))
	defer mockRemoteMA.Close()

	// 3. Mock upstream Suwayomi GraphQL server for background poll watcher.
	var (
		suwPollOnce    sync.Once
		suwPollEntered = make(chan struct{})
	)
	mockSuwayomi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		suwPollOnce.Do(func() { close(suwPollEntered) })
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"lastUpdateTimestamp":{"timestamp":"1700000000"}}}`)
	}))
	defer mockSuwayomi.Close()

	a, err := New(ctx, Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "stopadmin",
		InitialAdminPassword: "StopProbePassword123!",
		StartupStagger: &StartupStagger{
			WarmShelfDelay:          5 * time.Millisecond,
			FTSStartDelay:           5 * time.Millisecond,
			GalleryMaintenanceDelay: 5 * time.Millisecond,
			BangumiAutoUpgradeDelay: 5 * time.Millisecond,
		},
		RemoteMountOptions: []remotemount.Option{
			remotemount.WithAllowLoopbackForTest(true),
			remotemount.WithStartupDelay(5 * time.Millisecond),
			remotemount.WithSuwayomiPollInterval(30 * time.Millisecond),
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = a.Close()
		}
	})

	errCh, err := a.Start()
	if err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	addr := a.ListenAddr()

	// Seed WebDAV account + slow scan library + slow prefetch book.
	if _, err := a.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd-stop-probe",
			Name:          "SlowWD",
			BaseURL:       slowWebDAV.URL,
			RatePerSecond: 50,
		},
	}, false); err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID:              "lib-stop-scan",
		Name:            "SlowScanLib",
		ProviderType:    database.ProviderWebDAV,
		WebDAVAccountID: "wd-stop-probe",
		RootCID:         "webdav:wd-stop-probe:/scan",
		RootPath:        "/scan",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary scan: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID:              "lib-stop-prefetch",
		Name:            "SlowPrefetchLib",
		ProviderType:    database.ProviderWebDAV,
		WebDAVAccountID: "wd-stop-probe",
		RootCID:         "webdav:wd-stop-probe:/pf",
		RootPath:        "/pf",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary prefetch: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s-stop-pf','lib-stop-prefetch','c-pf','PFSeries','SlowPrefetchLib/PFSeries',1,?,?,'scan'),
  ('s-stop-cold','lib-stop-prefetch','c-cold','ColdSeries','SlowPrefetchLib/ColdSeries',1,?,?,'scan')`,
		nowStr, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("insert prefetch/cold series: %v", err)
	}
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b-stop-pf','s-stop-pf','lib-stop-prefetch','PFSeries/Vol01.cbz','c-pf','Vol01.cbz',?,'',1,?,?,'scan'),
  ('b-stop-cold','s-stop-cold','lib-stop-prefetch','ColdSeries/Vol01.cbz','c-cold','Vol01.cbz',?,'',1,?,?,'scan')`,
		len(cbzBytes), nowStr, nowStr, len(cbzBytes), nowStr, nowStr); err != nil {
		t.Fatalf("insert prefetch/cold books: %v", err)
	}
	pfBook, err := a.store.BookByID(ctx, "b-stop-pf")
	if err != nil {
		t.Fatalf("BookByID prefetch: %v", err)
	}
	coldBook, err := a.store.BookByID(ctx, "b-stop-cold")
	if err != nil {
		t.Fatalf("BookByID cold: %v", err)
	}
	encodedIdx, _ := json.Marshal(pageEntries)
	if err := a.store.RecordArchiveIndexBuild(ctx, pfBook.ID, archive.BookVersion(pfBook), string(encodedIdx), len(pageEntries), time.Millisecond); err != nil {
		t.Fatalf("RecordArchiveIndexBuild: %v", err)
	}

	// Seed remote_ma and suwayomi accounts + libraries so background SSE & poll watchers are active.
	rmAcct, err := a.store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		ID:            "rm-stop-ma",
		Name:          "MockMA",
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       mockRemoteMA.URL,
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        "mock-key",
		RatePerSecond: 20,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount ma: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID:               "lib-stop-rma",
		Name:             "RemoteMALib",
		ProviderType:     database.ProviderRemoteMA,
		RootCID:          "remote_ma:" + rmAcct.ID + ":up-lib-1",
		RemoteAccountID:  rmAcct.ID,
		RemoteTargetID:   "up-lib-1",
		RemoteSyncCursor: "c1",
		Enabled:          true,
	}); err != nil {
		t.Fatalf("UpsertLibrary remote_ma: %v", err)
	}
	suwAcct, err := a.store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		ID:            "rm-stop-suw",
		Name:          "MockSuw",
		Kind:          database.RemoteAccountKindSuwayomi,
		BaseURL:       mockSuwayomi.URL,
		AuthMode:      database.RemoteAuthModeNone,
		RatePerSecond: 20,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount suw: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID:               "lib-stop-suw",
		Name:             "SuwayomiLib",
		ProviderType:     database.ProviderSuwayomi,
		RootCID:          "suwayomi:" + suwAcct.ID + ":cat-1",
		RemoteAccountID:  suwAcct.ID,
		RemoteTargetID:   "cat-1",
		RemoteSyncCursor: "ts:1700000000",
		Enabled:          true,
	}); err != nil {
		t.Fatalf("UpsertLibrary suwayomi: %v", err)
	}
	a.remoteMount.RefreshWatchers()

	// Activate 1: In-flight scan.
	if _, err := a.scanner.StartLibrary(ctx, "lib-stop-scan", "manual"); err != nil {
		t.Fatalf("StartLibrary slow scan: %v", err)
	}
	// Activate 2: Open /api/v1/sse/v1/events SSE client against App HTTP listener.
	sseClient := &http.Client{Transport: &http.Transport{}}
	defer sseClient.CloseIdleConnections()
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/v1/sse/v1/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	sseReq.SetBasicAuth("stopadmin", "StopProbePassword123!")
	sseResp, err := sseClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect /api/v1/sse/v1/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status=%d, want 200", sseResp.StatusCode)
	}
	sseClientDone := make(chan struct{})
	go func(body io.Reader) {
		defer close(sseClientDone)
		br := bufio.NewReader(body)
		for {
			if _, rErr := br.ReadString('\n'); rErr != nil {
				return
			}
		}
	}(sseResp.Body)

	// Activate 3: In-flight slow pagePrefetcher (hot book).
	a.archive.Prefetch(pfBook, 1, 3)

	// Activate 4: In-flight cold archive index build + cache.TypeRange async load
	// (no pre-populated zip_indexes row, uncanceled caller context so only App.Close()
	// can abort the detached indexFlights and TypeRange goroutines).
	coldReadDone := make(chan error, 1)
	go func() {
		_, rErr := a.archive.ReadPage(archive.WithoutComicInfoCaching(context.Background()), coldBook, 1)
		coldReadDone <- rErr
	}()

	// Wait until all 5 live workloads are genuinely active before triggering App.Close().
	waitReady := func(name string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("workload %q did not become active in time", name)
		}
	}
	waitReady("in-flight scan", scanEntered)
	waitReady("in-flight pagePrefetcher", prefetchEntered)
	waitReady("in-flight cold index + TypeRange", coldIndexEntered)
	waitReady("remote_ma SSE watcher", rmSSEEntered)
	waitReady("suwayomi poll watcher", suwPollEntered)

	// Trigger App.Close() and enforce strict < 1.0s teardown budget.
	closeStart := time.Now()
	closeErr := a.Close()
	closeElapsed := time.Since(closeStart)
	closed = true
	if closeErr != nil {
		t.Fatalf("App.Close returned error: %v", closeErr)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("App.Start errCh returned error: %v", err)
	}
	select {
	case coldErr := <-coldReadDone:
		if coldErr == nil {
			t.Fatal("cold archive ReadPage unexpectedly succeeded after App.Close()")
		}
	case <-time.After(time.Second):
		t.Fatal("cold archive ReadPage goroutine did not unblock when App.Close() returned")
	}
	select {
	case <-sseClientDone:
	case <-time.After(time.Second):
		t.Fatal("SSE client stream did not close when App.Close() returned")
	}

	// Shut down test mock servers so test-only httptest goroutines exit cleanly too.
	slowWebDAV.Close()
	mockRemoteMA.Close()
	mockSuwayomi.Close()

	// Allow any final defer unwinds from closed HTTP connections a few scheduling slices.
	var leaked []string
	deadline := time.Now().Add(200 * time.Millisecond)
	for {
		runtime.Gosched()
		leaked = collectLiveInternalGoroutines("TestAppCloseGoroutineCleanStopUnderFullWorkload")
		if len(leaked) == 0 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Logf("App.Close() teardown: elapsed=%v (%d ms) remainingInternalGoroutines=%d",
		closeElapsed, closeElapsed.Milliseconds(), len(leaked))

	if closeElapsed >= time.Second {
		t.Fatalf("App.Close() took %v, budget < 1.0s", closeElapsed)
	}
	if len(leaked) != 0 {
		t.Fatalf("found %d surviving internal goroutine(s) after App.Close():\n%s",
			len(leaked), strings.Join(leaked, "\n---\n"))
	}
}
