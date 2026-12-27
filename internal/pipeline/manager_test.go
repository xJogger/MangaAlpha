package pipeline

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makeTinyCBZ(t *testing.T, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{100, 150, 200, 255})
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)

	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("01.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(pngBuf.Bytes())
	_ = zw.Close()
	_ = f.Close()
}

func TestScheduleSlotDueLocalTime(t *testing.T) {
	loc := time.Local
	// Wednesday 2026-11-18 03:02:00 local
	now := time.Date(2026, 11, 18, 3, 2, 0, 0, loc)
	if now.Weekday() != time.Wednesday {
		t.Fatalf("expected Wednesday, got %v", now.Weekday())
	}

	daily := database.LibrarySchedule{
		LibraryID: "l1", Enabled: true, Frequency: "daily", TimeOfDay: "03:00",
	}
	slot, due := ScheduleSlotDue(daily, now)
	if !due || slot != "2026-11-18@03:00" {
		t.Fatalf("daily due=%v slot=%q", due, slot)
	}
	// Idempotent: same slot key must not re-fire
	daily.LastSlotKey = slot
	if _, due2 := ScheduleSlotDue(daily, now); due2 {
		t.Fatalf("expected same slot not to double-fire")
	}
	// Outside 10-minute window must not fire
	if _, dueLate := ScheduleSlotDue(database.LibrarySchedule{
		LibraryID: "l1", Enabled: true, Frequency: "daily", TimeOfDay: "03:00",
	}, time.Date(2026, 11, 18, 3, 15, 0, 0, loc)); dueLate {
		t.Fatalf("expected slot outside 10m window not to fire")
	}
	// Weekly: wrong weekday must not fire, matching Wednesday fires
	weeklyWrong := database.LibrarySchedule{
		LibraryID: "l1", Enabled: true, Frequency: "weekly", Weekday: int(time.Sunday), TimeOfDay: "03:00",
	}
	if _, ok := ScheduleSlotDue(weeklyWrong, now); ok {
		t.Fatalf("weekly wrong weekday should not fire")
	}
	weeklyOK := database.LibrarySchedule{
		LibraryID: "l1", Enabled: true, Frequency: "weekly", Weekday: int(time.Wednesday), TimeOfDay: "03:00",
	}
	wSlot, ok := ScheduleSlotDue(weeklyOK, now)
	if !ok || !strings.Contains(wSlot, "-w3@03:00") {
		t.Fatalf("weekly matching weekday due=%v slot=%q", ok, wSlot)
	}
}

func TestPipelineSkipWithoutBangumiOfflineDBAbortOnEmptyMountAndUnionSelectedMembers(t *testing.T) {
	tmp := t.TempDir()
	topDir := filepath.Join(tmp, "TopLocal")
	bottomDir := filepath.Join(tmp, "BottomBackup")
	makeTinyCBZ(t, filepath.Join(topDir, "Manga1", "Vol 01.cbz"))
	makeTinyCBZ(t, filepath.Join(bottomDir, "Manga1", "Vol 02.cbz"))

	store, err := database.Open(filepath.Join(tmp, "pipe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_top", Name: "本地上层", ProviderType: database.ProviderLocal,
		RootCID: "local:" + topDir, RootPath: topDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_bot", Name: "备份下层", ProviderType: database.ProviderLocal,
		RootCID: "local:" + bottomDir, RootPath: bottomDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	defer scanMgr.Close()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	defer archSvc.Close()
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmp, "thumbs", "series"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	defer coverMgr.Close()
	bgmSvc, err := bangumi.NewService(store, filepath.Join(tmp, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer bgmSvc.Close()

	pipeMgr := New(store, scanMgr, bgmSvc, coverMgr, logger)
	pipeMgr.pollInterval = 25 * time.Millisecond
	defer pipeMgr.Close()

	waitPipe := func(runID string) database.PipelineRun {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			cur, err := pipeMgr.Run(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if cur.Status != "queued" && cur.Status != "running" {
				return cur
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatalf("pipeline %s timed out", runID)
		return database.PipelineRun{}
	}

	// 1. Standalone physical library with AutoBangumi=true & AutoCoverLimit=5, but NO Bangumi offline DB:
	// must complete scan, SKIP Bangumi scrape, and STILL execute Stage 4 cover extraction!
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: "lib_top", Enabled: true, Frequency: "daily", TimeOfDay: "03:00",
		AutoBangumi: true, AutoCoverLimit: 5,
	}); err != nil {
		t.Fatal(err)
	}
	run1, err := pipeMgr.Start(ctx, "lib_top", "manual")
	if err != nil {
		t.Fatal(err)
	}
	done1 := waitPipe(run1.ID)
	if done1.Status != "success" || done1.BangumiRunID != "" || done1.CoverRunID == "" ||
		!strings.Contains(done1.Summary, "已跳过增量刮削") || !strings.Contains(done1.Summary, "补封面生成 1") {
		t.Fatalf("expected success skipping bangumi but running explicit cover extraction without offline DB, got %+v", done1)
	}
	if st, _ := thumbSvc.Stats(ctx); st.Files != 1 {
		t.Fatalf("expected 1 cover generated when AutoCoverLimit=5 even without Bangumi offline DB, got %d", st.Files)
	}

	// 2. Empty mount protection: wipe topDir entries -> pipeline scan fails -> pipeline aborts cleanly
	if err := os.RemoveAll(filepath.Join(topDir, "Manga1")); err != nil {
		t.Fatal(err)
	}
	run2, err := pipeMgr.Start(ctx, "lib_top", "manual")
	if err != nil {
		t.Fatal(err)
	}
	done2 := waitPipe(run2.ID)
	if done2.Status != "failed" || done2.Stage != "scan" || !strings.Contains(done2.Error, "empty") {
		t.Fatalf("expected pipeline abort on empty-mount scan failure, got %+v", done2)
	}

	// Restore topDir + scan bottomDir once, then create Union Library selecting ONLY lib_top in schedule!
	makeTinyCBZ(t, filepath.Join(topDir, "Manga1", "Vol 01.cbz"))
	makeTinyCBZ(t, filepath.Join(topDir, "Manga1", "Vol 03.cbz"))
	if sRun, err := scanMgr.StartLibrary(ctx, "lib_bot", "manual"); err != nil {
		t.Fatal(err)
	} else {
		for {
			cur, _ := scanMgr.Run(ctx, sRun.ID)
			if cur.Status == "success" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "主联合库", true, []string{"lib_top", "lib_bot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: unionLib.ID, Enabled: true, Frequency: "daily", TimeOfDay: "04:00",
		ScanMemberLibraryIDs: []string{"lib_top"}, // ONLY scan top local layer!
		AutoBangumi:          true,
		AutoCoverLimit:       0,
	}); err != nil {
		t.Fatal(err)
	}

	meta, err := extmeta.NewManager(store, bgmSvc, nil, tmp, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer meta.Close()
	pipeMgr.SetMetadataManager(meta)
	run3, err := pipeMgr.Start(ctx, unionLib.ID, "scheduled")
	if err != nil {
		t.Fatal(err)
	}
	done3 := waitPipe(run3.ID)
	if done3.Status != "success" || len(done3.ScanRunIDs) != 1 || done3.BangumiRunID != "" || done3.CoverRunID != "" ||
		!strings.Contains(done3.Summary, "无已就绪离线元数据索引，已跳过增量刮削") {
		t.Fatalf("expected union pipeline scanning ONLY 1 selected sub-library, got %+v", done3)
	}
	// Verify Vol 03 from topDir + Vol 02 from bottomDir + Vol 01 from topDir are all present (3 vols total!)
	uBooks, total, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || total != 3 || len(uBooks) != 3 {
		t.Fatalf("expected 3 books in union library after pipeline refresh, err=%v total=%d len=%d", err, total, len(uBooks))
	}
}

func TestPipelineScrapesWithOnlyExternalOfflineSource(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	mangaDir := filepath.Join(tmp, "Manga")
	makeTinyCBZ(t, filepath.Join(mangaDir, "Blue River", "Vol 01.cbz"))
	makeTinyCBZ(t, filepath.Join(mangaDir, "Unknown Work", "Vol 01.cbz"))
	store, err := database.Open(filepath.Join(tmp, "catalog.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	lib := database.Library{
		ID: "local", Name: "Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + mangaDir, RootPath: mangaDir, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: lib.ID, Enabled: true, Frequency: "daily", TimeOfDay: "04:00",
		AutoBangumi: true, AutoCoverLimit: 5,
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := oneonefive.New(store, logger)
	webdavMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, webdavMgr, logger)
	defer scanMgr.Close()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archiveSvc := archive.NewServiceWithWebDAV(store, client, webdavMgr, cacheMgr, logger)
	defer archiveSvc.Close()
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmp, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archiveSvc, thumbSvc, logger)
	defer coverMgr.Close()
	bgm, err := bangumi.NewService(store, filepath.Join(tmp, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer bgm.Close()
	meta, err := extmeta.NewManager(store, bgm, nil, tmp, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer meta.Close()

	sourcePath := filepath.Join(tmp, "external.sqlite")
	upstream, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = upstream.Exec(`
CREATE TABLE entries (
 id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT,
 category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER, extra_json TEXT
);
INSERT INTO entries(id,title,cover_url,is_nsfw)
VALUES('101','Blue River','https://covers.example.test/101.png',0)`)
	closeErr := upstream.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create external metadata fixture: %v, close: %v", err, closeErr)
	}
	src, err := meta.AddCustomSource(ctx, database.MetadataSource{
		Kind: extmeta.KindOfflineSQLite, Name: "Offline catalog", LocalPath: sourcePath, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meta.StartSourceSync(ctx, src.ID, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		sync := meta.Syncs()[0]
		if sync.CompletedAt != "" {
			if sync.Status != "success" {
				t.Fatalf("external source sync = %+v", sync)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("external source sync did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := meta.SetLibrarySources(ctx, lib.ID, []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	if bgm.ArchiveStatus().Ready {
		t.Fatal("fixture should have no Bangumi archive")
	}
	pipeline := New(store, scanMgr, bgm, coverMgr, logger)
	pipeline.SetMetadataManager(meta)
	defer pipeline.Close()
	run, err := pipeline.Start(ctx, lib.ID, "scheduled")
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		run, err = pipeline.Run(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.CompletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pipeline did not finish: %+v", run)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run.Status != "success" || !strings.HasPrefix(run.BangumiRunID, "ext_") || run.CoverRunID == "" ||
		!strings.Contains(run.Summary, "多源刮削命中 1 / 未命中 1") {
		t.Fatalf("external source pipeline = %+v", run)
	}
	scrape, err := meta.ScrapeRunByID(ctx, run.BangumiRunID)
	if err != nil || scrape.Matched != 1 || scrape.Unmatched != 1 || scrape.AllowOnline ||
		scrape.Mode != bangumi.ScrapeModeIncremental {
		t.Fatalf("pipeline scrape = %+v, err = %v", scrape, err)
	}
	cover, err := coverMgr.Run(ctx, run.CoverRunID)
	if err != nil || cover.TotalSeries != 1 || cover.GeneratedCount != 1 {
		t.Fatalf("pipeline cover = %+v, err = %v", cover, err)
	}
}

func TestPipelineJoinsManualMemberScanAndQueuedUnionRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "pipeline.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	makeLocal := func(id string) database.Library {
		lib := database.Library{ID: id, Name: id, ProviderType: database.ProviderLocal,
			RootCID: id, RootPath: t.TempDir(), Enabled: true}
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		return lib
	}
	blocker, member := makeLocal("blocker"), makeLocal("member")
	makeTinyCBZ(t, filepath.Join(member.RootPath, "Work", "01.cbz"))
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{member.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: union.ID, TimeOfDay: "03:00", ScanMemberLibraryIDs: []string{member.ID},
	}); err != nil {
		t.Fatal(err)
	}

	scans := scanner.New(store, nil, logger)
	defer scans.Close()
	pipelines := New(store, scans, nil, nil, logger)
	defer pipelines.Close()
	// Stop the worker at two completion boundaries so the pipeline sees the
	// existing manual run first and the automatically queued refresh next.
	blockerDone, memberDone := make(chan struct{}), make(chan struct{})
	allowMember, allowRefresh := make(chan struct{}), make(chan struct{})
	defer cancel() // Unblock the completion listener before closing the managers.
	scans.AddCompletionListener(func(libraryID, _, trigger, _ string) {
		if trigger != "manual" {
			return
		}
		switch libraryID {
		case blocker.ID:
			close(blockerDone)
			select {
			case <-allowMember:
			case <-ctx.Done():
			}
		case member.ID:
			close(memberDone)
			select {
			case <-allowRefresh:
			case <-ctx.Done():
			}
		}
	})
	await := func(gate <-chan struct{}) {
		t.Helper()
		select {
		case <-gate:
		case <-ctx.Done():
			t.Fatal("scan completion gate was not reached")
		}
	}

	if _, err := scans.StartLibrary(ctx, blocker.ID, "manual"); err != nil {
		t.Fatal(err)
	}
	await(blockerDone)
	manual, err := scans.StartLibrary(ctx, member.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	pipeline, err := pipelines.Start(ctx, union.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	waitPipeline := func(stage, status string, ready func(database.PipelineRun) bool) database.PipelineRun {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			run, err := pipelines.Run(ctx, pipeline.ID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Stage == stage && run.Status == status && (ready == nil || ready(run)) {
				return run
			}
			if run.Status == "failed" || run.Status == "canceled" {
				t.Fatalf("pipeline stopped early: %+v", run)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("pipeline did not reach %s/%s: %+v", stage, status, run)
			case <-ticker.C:
			}
		}
	}
	if pipeline.ProviderType != database.ProviderUnion {
		t.Fatalf("pipeline source = %+v", pipeline)
	}
	// Wait until the pipeline actually attaches to the queued manual scan before releasing the blocker.
	waitPipeline("scan", "running", func(run database.PipelineRun) bool {
		return len(run.ScanRunIDs) == 1 && run.ScanRunIDs[0] == manual.ID
	})
	close(allowMember)
	await(memberDone)
	waiting := waitPipeline("union_refresh", "running", nil)
	if len(waiting.ScanRunIDs) != 1 || waiting.ScanRunIDs[0] != manual.ID {
		t.Fatalf("pipeline did not reuse manual scan: %+v", waiting)
	}
	refreshID := scans.ActiveOrQueuedRunID(union.ID)
	refresh, err := scans.Run(ctx, refreshID)
	if err != nil || refresh.Status != "queued" || refresh.TriggerType != "union_refresh" {
		t.Fatalf("union refresh did not wait on the scanner queue: %+v, %v", refresh, err)
	}
	_, count, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{union.ID}, Unpaged: true})
	if err != nil || count != 0 {
		t.Fatalf("union materialized while scanner was blocked: count=%d err=%v", count, err)
	}
	close(allowRefresh)
	done := waitPipeline("done", "success", nil)
	if done.ProviderType != database.ProviderUnion || !strings.Contains(done.Summary, "联合库合并 1 部/1 册") {
		t.Fatalf("pipeline result = %+v", done)
	}
	runs, err := pipelines.Runs(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].ProviderType != database.ProviderUnion {
		t.Fatalf("pipeline history = %+v, %v", runs, err)
	}
	runsInScanner, err := scans.Runs(ctx, 10)
	if err != nil || len(runsInScanner) != 3 {
		t.Fatalf("expected blocker, manual scan and one union refresh, got %+v, %v", runsInScanner, err)
	}
}

func TestPipelineStartSweepIndependentOfScheduleMixedCoverAndNoOfflineSource(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()

	// Build a valid CBZ payload in memory for the mock WebDAV server.
	cbzPath := filepath.Join(tmp, "sample.cbz")
	makeTinyCBZ(t, cbzPath)
	cbzBytes, err := os.ReadFile(cbzPath)
	if err != nil {
		t.Fatal(err)
	}

	var remoteReads atomic.Int32
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteReads.Add(1)
		http.ServeContent(w, r, "01.cbz", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	defer davSrv.Close()

	store, err := database.Open(filepath.Join(tmp, "sweep.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "SweepDAV", BaseURL: davSrv.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	standaloneDir := filepath.Join(tmp, "StandaloneLocal")
	makeTinyCBZ(t, filepath.Join(standaloneDir, "SoloWork", "Vol 01.cbz"))

	unionLocalDir := filepath.Join(tmp, "UnionLocal")
	makeTinyCBZ(t, filepath.Join(unionLocalDir, "LocalHero", "Vol 01.cbz"))

	for _, lib := range []database.Library{
		{ID: "sa-local", Name: "Standalone Local", ProviderType: database.ProviderLocal, RootCID: "local:" + standaloneDir, RootPath: standaloneDir, Enabled: true},
		{ID: "u-local", Name: "Union Local Layer", ProviderType: database.ProviderLocal, RootCID: "local:" + unionLocalDir, RootPath: unionLocalDir, Enabled: true},
		{ID: "u-remote", Name: "Union Remote Layer", ProviderType: database.ProviderWebDAV, WebDAVAccountID: acct.ID, RootCID: "webdav:u-remote", RootPath: "/remote", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-populate two remote series in u-remote (without touching WebDAV during scan).
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, item := range []struct {
		sid, name, bid, file, mod string
	}{
		{"s-rem-1", "RemoteNew", "b-rem-1", "/remote/RemoteNew/01.cbz", "2026-04-01T00:00:00Z"},
		{"s-rem-2", "RemoteOld", "b-rem-2", "/remote/RemoteOld/01.cbz", "2025-01-01T00:00:00Z"},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'u-remote',?,?,?,1,?,?,'scan')`,
			item.sid, item.sid, item.name, "Union Remote Layer/"+item.name, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,'u-remote',?,?,'','01.cbz',?,1,?,?,?,?, 'scan')`,
			item.bid, item.sid, item.file, item.sid, len(cbzBytes), item.mod, item.mod, now, now); err != nil {
			t.Fatal(err)
		}
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Sweep Union", true, []string{"u-local", "u-remote"})
	if err != nil {
		t.Fatal(err)
	}

	// Configure a conflicting schedule on both libraries to prove StartSweep ignores library_schedules.
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: "sa-local", Enabled: true, Frequency: "daily", TimeOfDay: "03:00",
		AutoBangumi: false, AutoCoverLimit: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID: unionLib.ID, Enabled: true, Frequency: "daily", TimeOfDay: "03:00",
		ScanMemberLibraryIDs: []string{"u-remote"}, AutoBangumi: false, AutoCoverLimit: 0,
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	defer scanMgr.Close()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	defer archSvc.Close()
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmp, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	defer coverMgr.Close()
	bgmSvc, err := bangumi.NewService(store, filepath.Join(tmp, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer bgmSvc.Close()
	meta, err := extmeta.NewManager(store, bgmSvc, nil, tmp, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer meta.Close()

	pipeMgr := New(store, scanMgr, bgmSvc, coverMgr, logger)
	pipeMgr.SetMetadataManager(meta)
	pipeMgr.pollInterval = 20 * time.Millisecond
	defer pipeMgr.Close()

	waitPipe := func(runID string) database.PipelineRun {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			cur, err := pipeMgr.Run(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if cur.Status != "queued" && cur.Status != "running" {
				return cur
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("pipeline %s timed out", runID)
		return database.PipelineRun{}
	}

	// 1. Standalone local library with ONLY ExtractRemoteCover=true:
	// must skip Stage 4 (no empty cover job!) and ignore schedule's AutoCoverLimit=50.
	r1, err := pipeMgr.StartSweep(ctx, "sa-local", SweepOptions{
		AutoScrape:         true,
		ExtractLocalCover:  false,
		ExtractRemoteCover: true,
		RemoteCoverLimit:   5,
	})
	if err != nil {
		t.Fatal(err)
	}
	d1 := waitPipe(r1.ID)
	if d1.TriggerType != "sweep" || d1.Status != "success" || d1.CoverRunID != "" ||
		!strings.Contains(d1.Summary, "无已就绪离线元数据索引，已跳过增量刮削") {
		t.Fatalf("standalone remote-only sweep = %+v", d1)
	}

	// 2. Standalone local library with ExtractLocalCover=true and NO offline metadata index:
	// must skip scrape AND still execute cover extraction for SoloWork!
	r2, err := pipeMgr.StartSweep(ctx, "sa-local", SweepOptions{
		AutoScrape:        true,
		ExtractLocalCover: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2 := waitPipe(r2.ID)
	if d2.Status != "success" || d2.CoverRunID == "" || !strings.Contains(d2.Summary, "补封面生成 1") {
		t.Fatalf("standalone local sweep without offline index = %+v", d2)
	}

	// 3. Mixed union library sweep: scan ONLY u-local (ignoring schedule's u-remote),
	// ExtractLocalCover=true, ExtractRemoteCover=false -> extracts LocalHero cover with ZERO remote reads!
	r3, err := pipeMgr.StartSweep(ctx, unionLib.ID, SweepOptions{
		ScanMemberLibraryIDs: []string{"u-local"},
		AutoScrape:           true,
		ExtractLocalCover:    true,
		ExtractRemoteCover:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	d3 := waitPipe(r3.ID)
	if d3.Status != "success" || len(d3.ScanRunIDs) != 1 || d3.CoverRunID == "" || !strings.Contains(d3.Summary, "补封面生成 1") {
		t.Fatalf("mixed union local-only sweep = %+v", d3)
	}
	if reads := remoteReads.Load(); reads != 0 {
		t.Fatalf("local-only union sweep touched remote WebDAV server %d times, want 0", reads)
	}

	// 4. Mixed union library sweep with ExtractRemoteCover=true, RemoteCoverLimit=1:
	// scans 0 sub-libraries (refreshes union), extracts exactly 1 remote series cover!
	r4, err := pipeMgr.StartSweep(ctx, unionLib.ID, SweepOptions{
		ScanMemberLibraryIDs: nil,
		AutoScrape:           true,
		ExtractLocalCover:    false,
		ExtractRemoteCover:   true,
		RemoteCoverLimit:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	d4 := waitPipe(r4.ID)
	if d4.Status != "success" || len(d4.ScanRunIDs) != 0 || d4.CoverRunID == "" || !strings.Contains(d4.Summary, "补封面生成 1") {
		t.Fatalf("mixed union remote limit=1 sweep = %+v", d4)
	}
	cRun4, err := coverMgr.Run(ctx, d4.CoverRunID)
	if err != nil || cRun4.TotalSeries != 1 || cRun4.GeneratedCount != 1 {
		t.Fatalf("expected cover run total=1 generated=1 for remote cap 1, got %+v, err=%v", cRun4, err)
	}
	if remoteReads.Load() == 0 {
		t.Fatal("expected remote WebDAV read when ExtractRemoteCover=true")
	}

	// Verify union schedule remained completely unchanged!
	schedAfter, err := store.LibrarySchedule(ctx, unionLib.ID)
	if err != nil || len(schedAfter.ScanMemberLibraryIDs) != 1 || schedAfter.ScanMemberLibraryIDs[0] != "u-remote" || schedAfter.AutoCoverLimit != 0 {
		t.Fatalf("library_schedules unexpectedly altered by StartSweep: %+v, err=%v", schedAfter, err)
	}
}

func TestPipelineManagerDeferredSchedulerGateAndClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "pipe-deferred.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. Close without ever starting scheduler exits cleanly and late StartScheduler is a no-op.
	m1 := NewDeferred(store, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if m1.SchedulerStarted() {
		t.Fatal("NewDeferred must not start scheduler before StartScheduler")
	}
	m1.Close()
	m1.StartScheduler()
	if m1.SchedulerStarted() {
		t.Fatal("StartScheduler after Close must be a no-op")
	}

	// 2. StartScheduler launches once (idempotent) and Close drains cleanly.
	m2 := NewDeferred(store, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if m2.SchedulerStarted() {
		t.Fatal("expected SchedulerStarted() == false initially")
	}
	m2.StartScheduler()
	m2.StartScheduler()
	if !m2.SchedulerStarted() {
		t.Fatal("expected SchedulerStarted() == true after StartScheduler")
	}
	m2.Close()
}

func TestPipelineEnabledPhysicalMemberWithHiddenUnionParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "pipe-hidden-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	root := filepath.Join(dir, "local-member")
	makeTinyCBZ(t, filepath.Join(root, "SoloSeries", "Vol01.cbz"))
	member := database.Library{
		ID: "phys-1", Name: "Physical", ProviderType: database.ProviderLocal,
		RootCID: "local:" + root, RootPath: root, Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, member); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertLibrarySchedule(ctx, database.LibrarySchedule{
		LibraryID:      member.ID,
		Enabled:        true,
		Frequency:      "daily",
		TimeOfDay:      "03:00",
		AutoBangumi:    true,
		AutoCoverLimit: -1,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Disabled Union", false, []string{member.ID})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &disabled, nil); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	scanMgr := scanner.New(store, nil, logger)
	defer scanMgr.Close()
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cacheMgr.Close()
	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	defer archSvc.Close()
	thumbSvc, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	defer coverMgr.Close()
	bgmSvc, err := bangumi.NewService(store, filepath.Join(dir, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer bgmSvc.Close()
	metaMgr, err := extmeta.NewManager(store, bgmSvc, nil, dir, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer metaMgr.Close()

	// Mount real extmeta.Manager + thumbnail.BatchManager so falling through to Stage 3/4
	// on a union member library would hit topLevelLibraryFilter and fail/partial.
	pipeMgr := NewDeferred(store, scanMgr, bgmSvc, coverMgr, logger)
	pipeMgr.SetMetadataManager(metaMgr)
	pipeMgr.pollInterval = 20 * time.Millisecond
	defer pipeMgr.Close()

	run, err := pipeMgr.Start(ctx, member.ID, "manual")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var finalRun database.PipelineRun
	for time.Now().Before(deadline) {
		got, err := pipeMgr.Run(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != "queued" && got.Status != "running" {
			finalRun = got
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalRun.Status != "success" || finalRun.Stage != "done" || finalRun.BangumiRunID != "" || finalRun.CoverRunID != "" {
		t.Fatalf("pipeline on member with hidden parent union = %+v, want status=success stage=done with 0 member scrape/cover runs", finalRun)
	}

	// Re-enabling the parent union (false -> true) MUST refresh the union so the book scanned while disabled is immediately visible.
	reenable := true
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, &reenable, nil); err != nil {
		t.Fatalf("re-enable union library: %v", err)
	}
	uSeries, totalSeries, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || totalSeries != 1 || len(uSeries) != 1 || uSeries[0].BooksCount != 1 {
		t.Fatalf("union series after false->true re-enable = (%+v, total=%d, err=%v), want 1 series with 1 book", uSeries, totalSeries, err)
	}
}

func TestPipelineEnqueueHonorsContextAndCloseCancelsQueuedRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "pipe-queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, id := range []string{"lib-q1", "lib-q2"} {
		libRoot := filepath.Join(dir, id)
		if err := os.MkdirAll(libRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertLibrary(ctx, database.Library{
			ID: id, Name: id, ProviderType: database.ProviderLocal,
			RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Build a manager with a 1-slot channel and no worker running to deterministically test
	// both ctx.Done() on full channel and Close() draining queued rows.
	mCtx, mCancel := context.WithCancel(context.Background())
	m := &Manager{
		store:   store,
		ctx:     mCtx,
		cancel:  mCancel,
		jobs:    make(chan pipelineJob, 1),
		queued:  make(map[string]string),
		nowFunc: time.Now,
	}

	r1, err := m.Start(ctx, "lib-q1", "manual")
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}

	shortCtx, shortCancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer shortCancel()
	if _, err := m.Start(shortCtx, "lib-q2", "manual"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("full-queue Start err = %v, want DeadlineExceeded", err)
	}
	// Second enqueue's aborted DB row must be canceled, not left queued.
	runs, err := m.Runs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.LibraryID == "lib-q2" && r.Status != "canceled" {
			t.Fatalf("aborted enqueue left lib-q2 in status %q, want canceled", r.Status)
		}
	}

	// Close() must transition remaining queued run r1 to canceled.
	m.Close()
	got1, err := m.Run(ctx, r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Status != "canceled" || got1.CompletedAt == nil || *got1.CompletedAt == "" {
		t.Fatalf("Close() left queued run in status %q completedAt=%v, want canceled", got1.Status, got1.CompletedAt)
	}
}
