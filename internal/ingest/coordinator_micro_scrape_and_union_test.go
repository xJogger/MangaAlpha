package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
)

func TestCoordinatorLocalLongestPrefixAutoMatchDebounceAndScraper(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	baseDir := t.TempDir()
	parentRoot := filepath.Join(baseDir, "manga")
	subRoot := filepath.Join(parentRoot, "special")
	seriesDir := filepath.Join(subRoot, "SeriesA")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "Vol01.cbz"), []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "lib-parent", Name: "Parent", ProviderType: database.ProviderLocal, RootCID: "local:parent", RootPath: parentRoot, Enabled: true},
		{ID: "lib-sub", Name: "Special", ProviderType: database.ProviderLocal, RootCID: "local:sub", RootPath: subRoot, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	scraper := &fakeScraper{}
	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		MinAggregateWindow: 40 * time.Millisecond,
		MaxAggregateWindow: 150 * time.Millisecond,
		DelayUnit:          25 * time.Millisecond,
	})
	defer coord.Close()
	coord.SetScraper(scraper)

	// Send two rapid notifications omitting libraryId -> should match longer prefix "lib-sub" AND coalesce!
	r1, err := coord.Notify(ctx, NotifyRequest{
		Source:   "rclone",
		Paths:    []string{seriesDir},
		DelaySec: intPtr(2),
	})
	if err != nil {
		t.Fatalf("Notify 1: %v", err)
	}
	if r1.LibraryID != "lib-sub" {
		t.Fatalf("longest prefix matched %q, want lib-sub", r1.LibraryID)
	}
	if strings.Contains(r1.PathsSummary, baseDir) {
		t.Fatalf("PathsSummary leaked absolute host dir: %q", r1.PathsSummary)
	}
	r2, err := coord.Notify(ctx, NotifyRequest{
		Source:   "rclone",
		Paths:    []string{seriesDir},
		DelaySec: intPtr(2),
	})
	if err != nil {
		t.Fatalf("Notify 2: %v", err)
	}

	st1 := waitIngestTerminal(t, coord, r1.IngestID)
	st2 := waitIngestTerminal(t, coord, r2.IngestID)
	if st1.Status != StatusSuccess || st2.Status != StatusSuccess || !st1.ScrapeTriggered {
		t.Fatalf("unexpected statuses: st1=%+v st2=%+v", st1, st2)
	}

	wantSeriesID := mustSeriesIDByCID(t, store, "lib-sub", "SeriesA")
	series, err := store.SeriesByID(ctx, wantSeriesID)
	if err != nil || series.BooksCount != 1 {
		t.Fatalf("expected SeriesA in lib-sub with 1 book: %+v err=%v", series, err)
	}
	if scraped := scraper.allScraped(); !slices.Equal(scraped, []string{wantSeriesID}) {
		t.Fatalf("scraper received %v, want [%s]", scraped, wantSeriesID)
	}
}

func TestCoordinatorUnionSubLibraryRefreshesUnionAndScrapesParent(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "NewManga")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "phys-member", Name: "Member", ProviderType: database.ProviderLocal,
		RootCID: "local:member", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionTop", true, []string{"phys-member"})
	if err != nil {
		t.Fatal(err)
	}

	scraper := &fakeScraper{}
	coord := NewWithOptions(store, nil, nil, nil, nil, Options{})
	defer coord.Close()
	coord.SetScraper(scraper)

	// Directly notifying union library ID MUST fail with ErrUnionNotDirectlyIngestible.
	if _, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: unionLib.ID, Paths: []string{"NewManga"}, DelaySec: intPtr(0),
	}); !errors.Is(err, ErrUnionNotDirectlyIngestible) {
		t.Fatalf("union notify err = %v, want ErrUnionNotDirectlyIngestible", err)
	}

	// Notify omitting libraryId -> auto-matches physical member library -> refreshes union -> scrapes union series!
	rec, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{seriesDir}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatalf("member notify: %v", err)
	}
	st := waitIngestTerminal(t, coord, rec.IngestID)
	if st.Status != StatusSuccess || !st.ScrapeTriggered {
		t.Fatalf("member ingest status = %+v", st)
	}
	wantUnionSeriesID := mustSeriesIDByCID(t, store, unionLib.ID, "NewManga")
	us, err := store.SeriesByID(ctx, wantUnionSeriesID)
	if err != nil || us.BooksCount != 1 {
		t.Fatalf("parent union series not materialized: %+v err=%v", us, err)
	}
	if scraped := scraper.allScraped(); !slices.Equal(scraped, []string{wantUnionSeriesID}) {
		t.Fatalf("expected parent union series [%s] scraped, got %v", wantUnionSeriesID, scraped)
	}
}

func TestCoordinatorFullScanRaceParksAndReplaysAfterCompletion(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "DelayedWork")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-race", Name: "RaceLib", ProviderType: database.ProviderLocal,
		RootCID: "local:race", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	scanner := newFakeScanner()
	scanner.setActive("lib-race", "full-scan-1")

	coord := NewWithOptions(store, nil, nil, scanner, nil, Options{})
	defer coord.Close()

	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-race", Paths: []string{"DelayedWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait until parked in waiting_scan.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := coord.GetStatus(ctx, rec.IngestID)
		if err != nil {
			t.Fatal(err)
		}
		if st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stWaiting, _ := coord.GetStatus(ctx, rec.IngestID)
	if stWaiting.Status != StatusWaitingScan || stWaiting.CompletedAt != "" {
		t.Fatalf("expected waiting_scan while full scan active, got %+v", stWaiting)
	}

	// Full scan finishes -> listener must wake and replay parked ingest automatically!
	scanner.complete("lib-race", "full-scan-1", "success")

	stDone := waitIngestTerminal(t, coord, rec.IngestID)
	if stDone.Status != StatusSuccess || stDone.BooksAdded != 1 {
		t.Fatalf("parked ingest did not replay after full scan: %+v", stDone)
	}
}

func TestCoordinatorValidationQueueFullAndCancelLibrary(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-vis", Name: "Vis", ProviderType: database.ProviderLocal,
		RootCID: "local:vis", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-hid", Name: "Hid", ProviderType: database.ProviderLocal,
		RootCID: "local:hid", RootPath: filepath.Join(rootDir, "hid"), Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}

	coord := NewWithOptions(store, nil, nil, nil, nil, Options{
		MaxQueueSize: 2,
	})
	defer coord.Close()

	// Security rejections.
	for _, badPath := range []string{"../escape", "a/../../b", "bad\x00path", "bad\nline"} {
		if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{badPath}}); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("bad path %q err = %v, want ErrInvalidPath", badPath, err)
		}
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"/etc/passwd"}}); !errors.Is(err, ErrPathOutsideLibrary) {
		t.Fatalf("outside path err = %v, want ErrPathOutsideLibrary", err)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-hid", Paths: []string{"S1"}}); !errors.Is(err, ErrLibraryHidden) {
		t.Fatalf("hidden library err = %v, want ErrLibraryHidden", err)
	}

	// > 100 paths rejected.
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("Dir%03d", i)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: tooMany}); !errors.Is(err, ErrTooManyPaths) {
		t.Fatalf(">100 paths err = %v, want ErrTooManyPaths", err)
	}

	// Queue cap = 2 -> 3rd distinct path returns ErrQueueFull.
	rec1, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"D1", "D2"}, DelaySec: intPtr(60)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.Notify(ctx, NotifyRequest{LibraryID: "lib-vis", Paths: []string{"D3"}, DelaySec: intPtr(60)}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("queue full err = %v, want ErrQueueFull", err)
	}

	// CancelLibrary cancels queued jobs and marks ingest log canceled.
	coord.CancelLibrary("lib-vis")
	st := waitIngestTerminal(t, coord, rec1.IngestID)
	if st.Status != StatusCanceled {
		t.Fatalf("CancelLibrary status = %+v, want canceled", st)
	}
}

func TestCoordinatorStartupSweepsStaleLogsAndCloseCancelsRemaining(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	// Seed stale active logs (as left behind after a crash) plus a completed log before startup.
	for _, entry := range []database.ExternalIngestLog{
		{IngestID: "stale_queued", Status: StatusQueued},
		{IngestID: "stale_running", Status: StatusRunning},
		{IngestID: "stale_retrying", Status: StatusRetrying},
		{IngestID: "stale_waiting", Status: StatusWaitingScan},
		{IngestID: "done_ok", Status: StatusSuccess, CompletedAt: "2026-01-01T00:00:00Z"},
	} {
		if err := store.UpsertExternalIngestLog(ctx, entry); err != nil {
			t.Fatalf("seed %s: %v", entry.IngestID, err)
		}
	}

	rootDir := t.TempDir()
	for _, sub := range []string{"PendingSeries", "ParkedSeries"} {
		d := filepath.Join(rootDir, sub)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-life", Name: "Life", ProviderType: database.ProviderLocal,
		RootCID: "local:life", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	scan := newFakeScanner()
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{})

	// 1. Startup immediately canceled all 4 stale active rows and kept done_ok intact.
	for _, sid := range []string{"stale_queued", "stale_running", "stale_retrying", "stale_waiting"} {
		got, err := store.GetExternalIngestLog(ctx, sid)
		if err != nil {
			t.Fatalf("GetExternalIngestLog(%s): %v", sid, err)
		}
		if got.Status != StatusCanceled || got.Error != "service restarted" || got.CompletedAt == "" {
			t.Fatalf("stale %s not swept on startup: %+v", sid, got)
		}
	}
	if okLog, err := store.GetExternalIngestLog(ctx, "done_ok"); err != nil || okLog.Status != StatusSuccess {
		t.Fatalf("done_ok mutated on startup: %+v err=%v", okLog, err)
	}

	// 2. Create a waiting_scan job AND a delayed pending job, then shut down via Close().
	scan.setActive("lib-life", "scan-run-1")
	rParked, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-life", Paths: []string{"ParkedSeries"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := coord.GetStatus(ctx, rParked.IngestID)
		if st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, _ := coord.GetStatus(ctx, rParked.IngestID); st.Status != StatusWaitingScan {
		t.Fatalf("expected waiting_scan before Close, got %+v", st)
	}

	rPending, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-life", Paths: []string{"PendingSeries"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatal(err)
	}

	coord.Close()

	// Both pending and waiting_scan jobs must be terminal 'canceled' in memory AND DB.
	for _, idVal := range []string{rParked.IngestID, rPending.IngestID} {
		memSt, err := coord.GetStatus(ctx, idVal)
		if err != nil {
			t.Fatalf("GetStatus(%s): %v", idVal, err)
		}
		if memSt.Status != StatusCanceled || memSt.Error != "service shutting down" || memSt.CompletedAt == "" {
			t.Fatalf("in-memory %s after Close = %+v, want canceled/service shutting down", idVal, memSt)
		}
		dbSt, err := store.GetExternalIngestLog(ctx, idVal)
		if err != nil {
			t.Fatalf("DB GetExternalIngestLog(%s): %v", idVal, err)
		}
		if dbSt.Status != StatusCanceled || dbSt.Error != "service shutting down" || dbSt.CompletedAt == "" {
			t.Fatalf("DB %s after Close = %+v, want canceled/service shutting down", idVal, dbSt)
		}
	}

	// Verify zero active logs remain in DB.
	logs, err := store.ListExternalIngestLogs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range logs {
		if isActiveIngestStatus(item.Status) {
			t.Fatalf("found leftover active ingest log after Close: %+v", item)
		}
	}
}

func TestCoordinatorJobCacheZeroLeakOnEvictionAndActivePreservation(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootA := t.TempDir()
	rootB := t.TempDir()
	for _, d := range []string{filepath.Join(rootA, "WaitWork"), filepath.Join(rootB, "FastWork")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, lib := range []database.Library{
		{ID: "lib-wait", Name: "Wait", ProviderType: database.ProviderLocal, RootCID: "local:wait", RootPath: rootA, Enabled: true},
		{ID: "lib-fast", Name: "Fast", ProviderType: database.ProviderLocal, RootCID: "local:fast", RootPath: rootB, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	scan := newFakeScanner()
	scan.setActive("lib-wait", "run-hold")
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{})
	defer coord.Close()
	coord.mu.Lock()
	coord.maxJobCacheSize = 5
	coord.mu.Unlock()

	// 1. Park a long-running job (first in jobOrder).
	waitRec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-wait", Paths: []string{"WaitWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := coord.GetStatus(ctx, waitRec.IngestID); st.Status == StatusWaitingScan {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Push 12 fast completed jobs past maxJobCacheSize=5.
	for i := range 12 {
		r, err := coord.Notify(ctx, NotifyRequest{
			LibraryID: "lib-fast", Paths: []string{"FastWork"}, DelaySec: intPtr(0), Source: fmt.Sprintf("job-%d", i),
		})
		if err != nil {
			t.Fatalf("fast notify %d: %v", i, err)
		}
		if st := waitIngestTerminal(t, coord, r.IngestID); st.Status != StatusSuccess {
			t.Fatalf("fast job %d status = %+v", i, st)
		}
	}

	// Active job must still be tracked in c.jobs and c.jobOrder; completed excess must have been evicted.
	coord.mu.Lock()
	_, activeStillInJobs := coord.jobs[waitRec.IngestID]
	activeStillInOrder := slices.Contains(coord.jobOrder, waitRec.IngestID)
	jobsWhileActive := len(coord.jobs)
	orderWhileActive := len(coord.jobOrder)
	coord.mu.Unlock()

	if !activeStillInJobs || !activeStillInOrder {
		t.Fatalf("active job lost from cache: inJobs=%v inOrder=%v", activeStillInJobs, activeStillInOrder)
	}
	if jobsWhileActive != 5 || orderWhileActive != 5 {
		t.Fatalf("cache size while 1 active = (jobs=%d, order=%d), want (5, 5)", jobsWhileActive, orderWhileActive)
	}

	// 3. Complete the long-running job and push one more job -> old job must be evicted cleanly with zero leak.
	scan.complete("lib-wait", "run-hold", "success")
	if st := waitIngestTerminal(t, coord, waitRec.IngestID); st.Status != StatusSuccess {
		t.Fatalf("waited job failed: %+v", st)
	}

	rLast, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-fast", Paths: []string{"FastWork"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = waitIngestTerminal(t, coord, rLast.IngestID)

	coord.mu.Lock()
	_, leakedOld := coord.jobs[waitRec.IngestID]
	finalJobsLen := len(coord.jobs)
	finalOrderLen := len(coord.jobOrder)
	coord.mu.Unlock()

	if leakedOld {
		t.Fatalf("completed old job %s leaked in c.jobs after eviction", waitRec.IngestID)
	}
	if finalJobsLen != 5 || finalOrderLen != 5 {
		t.Fatalf("final cache sizes = (jobs=%d, order=%d), want (5, 5)", finalJobsLen, finalOrderLen)
	}
}

func TestCoordinatorScanActiveNoInMemoryRunBacksOffAndFails(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	rootDir := t.TempDir()
	seriesDir := filepath.Join(rootDir, "StuckScan")
	if err := os.MkdirAll(seriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-orphan-scan", Name: "OrphanScan", ProviderType: database.ProviderLocal,
		RootCID: "local:orphan", RootPath: rootDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Insert an orphan active scan_runs row in DB while scanner reports ActiveOrQueuedRunID == "".
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at)
VALUES('orphan-run-1','lib-orphan-scan','running','manual','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	scan := newFakeScanner() // ActiveOrQueuedRunID("lib-orphan-scan") == ""
	coord := NewWithOptions(store, nil, nil, scan, nil, Options{
		RetryDelays: []time.Duration{15 * time.Millisecond, 30 * time.Millisecond, 60 * time.Millisecond},
	})
	defer coord.Close()

	start := time.Now()
	rec, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-orphan-scan", Paths: []string{"StuckScan"}, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}

	st := waitIngestTerminal(t, coord, rec.IngestID)
	elapsed := time.Since(start)
	if st.Status != StatusFailed || !strings.Contains(st.Error, "scan") || st.CompletedAt == "" {
		t.Fatalf("expected bounded failure for orphan scan_runs row, got %+v", st)
	}
	// Backoff sum is 15+30+60=105ms; ensure it actually waited for backoff rather than failing immediately.
	if elapsed < 80*time.Millisecond {
		t.Fatalf("expected increasing backoff retries (>=80ms), completed too quickly in %v", elapsed)
	}
}

func TestCoordinatorRealScannerNotifyCompletedOnExit(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	// Library pointing to a non-existent local root so scanner fails quickly, then confirm
	// completion listener still fires on exit.
	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-real-scan", Name: "RealScan", ProviderType: database.ProviderLocal,
		RootCID: "local:realscan", RootPath: missingRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := scanner.New(store, nil, nil)
	defer mgr.Close()

	doneCh := make(chan string, 1)
	mgr.AddCompletionListener(func(libraryID, _, _, status string) {
		if libraryID == "lib-real-scan" {
			doneCh <- status
		}
	})

	if _, err := mgr.StartLibrary(ctx, "lib-real-scan", "manual"); err != nil {
		t.Fatalf("StartLibrary: %v", err)
	}

	select {
	case status := <-doneCh:
		if status != "failed" {
			t.Fatalf("completion listener status = %q, want failed", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scanner notifyCompleted callback")
	}
}

func TestCoordinatorAutoMatchSkips115RootCIDZero(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	hiddenRoot := filepath.Join(t.TempDir(), "hidden-local")
	if err := os.MkdirAll(hiddenRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{ID: "lib-115-root", Name: "All115", ProviderType: database.Provider115, RootCID: "0", Enabled: true},
		{ID: "lib-115-sub", Name: "Sub115", ProviderType: database.Provider115, RootCID: "100", Enabled: true},
		{ID: "lib-local-hid", Name: "HiddenLocal", ProviderType: database.ProviderLocal, RootCID: "local:hid", RootPath: hiddenRoot, Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	cli := newFake115Client()
	cli.byCID["100"] = oneonefive.FolderDetail{
		ID: "100", Name: "MangaSub", IsDir: true,
		Paths: []oneonefive.PathSegment{{ID: "0", Name: "根目录"}, {ID: "100", Name: "MangaSub"}},
	}

	coord := NewWithOptions(store, cli, nil, nil, nil, Options{})
	defer coord.Close()

	// 1. Unmatched local path omitting libraryId MUST return ErrNoMatchingLibrary (NOT swallowed by cid=0 115 lib!).
	if _, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{"/some/unmatched/local/series"}, DelaySec: intPtr(60),
	}); !errors.Is(err, ErrNoMatchingLibrary) {
		t.Fatalf("unmatched path err = %v, want ErrNoMatchingLibrary", err)
	}

	// 2. Hidden local library path omitting libraryId MUST return ErrLibraryHidden (NOT swallowed by cid=0 115 lib!).
	if _, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{filepath.Join(hiddenRoot, "Work1")}, DelaySec: intPtr(60),
	}); !errors.Is(err, ErrLibraryHidden) {
		t.Fatalf("hidden local path err = %v, want ErrLibraryHidden", err)
	}

	// 3. Non-root 115 library path omitting libraryId still auto-matches lib-115-sub.
	recSub, err := coord.Notify(ctx, NotifyRequest{
		Paths: []string{"/MangaSub/Work1"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatalf("non-root 115 auto-match failed: %v", err)
	}
	if recSub.LibraryID != "lib-115-sub" {
		t.Fatalf("non-root 115 matched %q, want lib-115-sub", recSub.LibraryID)
	}

	// 4. Explicit libraryId pointing to cid=0 115 library still works normally.
	recExplicit, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-115-root", Paths: []string{"/AnyTopFolder/Work2"}, DelaySec: intPtr(60),
	})
	if err != nil {
		t.Fatalf("explicit cid=0 115 library notify failed: %v", err)
	}
	if recExplicit.LibraryID != "lib-115-root" {
		t.Fatalf("explicit cid=0 matched %q, want lib-115-root", recExplicit.LibraryID)
	}
}

type fallbackScanCall struct {
	libraryID string
	trigger   string
	at        time.Time
}

type fakeScanStarter struct {
	*fakeScanner
	startMu sync.Mutex
	calls   []fallbackScanCall
	nextErr error
}

func newFakeScanStarter() *fakeScanStarter {
	return &fakeScanStarter{fakeScanner: newFakeScanner()}
}

func (f *fakeScanStarter) StartLibrary(_ context.Context, libraryID, trigger string) (database.ScanRun, error) {
	f.startMu.Lock()
	defer f.startMu.Unlock()
	f.calls = append(f.calls, fallbackScanCall{libraryID: libraryID, trigger: trigger, at: time.Now()})
	if f.nextErr != nil {
		err := f.nextErr
		f.nextErr = nil
		return database.ScanRun{}, err
	}
	libIDCopy := libraryID
	return database.ScanRun{ID: fmt.Sprintf("scan_%d", len(f.calls)), LibraryID: &libIDCopy, TriggerType: trigger}, nil
}

func (f *fakeScanStarter) snapshotCalls() []fallbackScanCall {
	f.startMu.Lock()
	defer f.startMu.Unlock()
	return slices.Clone(f.calls)
}

func TestCoordinatorTruncatedFallbackScanLeadingTrailingCoalesceAndClose(t *testing.T) {
	ctx := t.Context()
	store := openIngestTestStore(t)

	prevDiag := diagnostics.Default()
	diagRec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics.SetDefault(diagRec)
	t.Cleanup(func() { diagnostics.SetDefault(prevDiag) })

	// 1. 52-dir local library (> MaxRecursiveDirs)
	wideRoot := t.TempDir()
	for i := 1; i <= MaxRecursiveDirs+2; i++ {
		dir := filepath.Join(wideRoot, fmt.Sprintf("S%03d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "01.cbz"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-wide", Name: "Wide52", ProviderType: database.ProviderLocal,
		RootCID: "local:wide", RootPath: wideRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Depth-4 local library (Parent/D1/D2/D3/D4 -> exceeds MaxRecursiveDepth=3)
	deepRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(deepRoot, "D1", "D2", "D3", "D4"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deepRoot, "D1", "D2", "D3", "D4", "deep.cbz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-deep4", Name: "Deep4", ProviderType: database.ProviderLocal,
		RootCID: "local:deep4", RootPath: deepRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	starter := newFakeScanStarter()
	const cooldown = 3 * time.Second
	coord := NewWithOptions(store, nil, nil, starter, nil, Options{
		FallbackScanCooldown: cooldown,
	})
	defer coord.Close()

	// Wave 1 on 52-dir library: commits first 50 dirs, marks partial, records diagnostics warn,
	// and immediately triggers leading StartLibrary("lib-wide", "ingest_fallback").
	r1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-wide", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	st1 := waitIngestTerminal(t, coord, r1.IngestID)
	if st1.Status != StatusPartial || !strings.Contains(st1.Error, "escalated") {
		t.Fatalf("wave 1 status = %+v, want partial with escalation note", st1)
	}
	calls := starter.snapshotCalls()
	if len(calls) != 1 || calls[0].libraryID != "lib-wide" || calls[0].trigger != "ingest_fallback" {
		t.Fatalf("wave 1 fallback calls = %+v, want 1 ingest_fallback for lib-wide", calls)
	}
	rawEvents, err := os.ReadFile(diagRec.EventsPath())
	if err != nil || !strings.Contains(string(rawEvents), "INGEST_RECURSIVE_TRUNCATED") {
		t.Fatalf("expected INGEST_RECURSIVE_TRUNCATED warn event in diagnostics, err=%v content=%s", err, string(rawEvents))
	}

	// Wave 2 & Wave 3 arrive inside cooldown: MUST NOT immediately fire a 2nd scan during cooldown,
	// and MUST coalesce into exactly ONE trailing fallback scan once cooldown expires.
	for wave := 2; wave <= 3; wave++ {
		r, err := coord.Notify(ctx, NotifyRequest{
			LibraryID: "lib-wide", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		st := waitIngestTerminal(t, coord, r.IngestID)
		if st.Status != StatusPartial {
			t.Fatalf("wave %d status = %+v, want partial", wave, st)
		}
	}
	if got := len(starter.snapshotCalls()); got != 1 {
		t.Fatalf("cooldown violation: got %d fallback scans before cooldown expired, want 1", got)
	}

	// Wait for trailing fallback timer to fire after cooldown expires.
	deadline := time.Now().Add(cooldown + 3*time.Second)
	for time.Now().Before(deadline) {
		if len(starter.snapshotCalls()) >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	calls = starter.snapshotCalls()
	if len(calls) != 2 || calls[1].libraryID != "lib-wide" || calls[1].trigger != "ingest_fallback" {
		t.Fatalf("expected trailing fallback scan after cooldown, calls=%+v", calls)
	}
	if gap := calls[1].at.Sub(calls[0].at); gap < cooldown-25*time.Millisecond {
		t.Fatalf("trailing fallback fired too early: gap=%v < cooldown=%v", gap, cooldown)
	}
	// Ensure wave 3 did NOT schedule a duplicate 3rd scan.
	time.Sleep(cooldown + 40*time.Millisecond)
	if got := len(starter.snapshotCalls()); got != 2 {
		t.Fatalf("expected trailing coalesce to fire exactly once (total 2), got %d", got)
	}

	// Depth-4 truncation on lib-deep4 with ErrAlreadyQueued treated as covered + Close() cleans armed trailing timer.
	starter.startMu.Lock()
	starter.nextErr = scanner.ErrAlreadyQueued
	starter.startMu.Unlock()
	rDeep1, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-deep4", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	stDeep1 := waitIngestTerminal(t, coord, rDeep1.IngestID)
	if stDeep1.Status != StatusPartial {
		t.Fatalf("depth-4 wave 1 status = %+v, want partial", stDeep1)
	}
	// Trigger a second depth-4 wave inside cooldown to arm a trailing timer, then Close() immediately.
	rDeep2, err := coord.Notify(ctx, NotifyRequest{
		LibraryID: "lib-deep4", Paths: []string{"."}, Recursive: true, DelaySec: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = waitIngestTerminal(t, coord, rDeep2.IngestID)
	callsBeforeClose := len(starter.snapshotCalls())
	if callsBeforeClose != 3 {
		t.Fatalf("expected 3 total StartLibrary calls (2 wide + 1 deep4), got %d", callsBeforeClose)
	}

	coord.Close()
	coord.mu.Lock()
	remainingTimers := len(coord.fallbackTimers)
	coord.mu.Unlock()
	if remainingTimers != 0 {
		t.Fatalf("Close() leaked %d fallback timers", remainingTimers)
	}
	time.Sleep(cooldown + 50*time.Millisecond)
	if after := len(starter.snapshotCalls()); after != callsBeforeClose {
		t.Fatalf("armed trailing timer fired after Close(): before=%d after=%d", callsBeforeClose, after)
	}
}

func TestCoordinatorFallbackTimerShortCooldownRaceStress(t *testing.T) {
	t.Run("deterministic_1ns_and_1ms_remaining_cooldown", func(t *testing.T) {
		const (
			cooldown = 10 * time.Millisecond
			rounds   = 60
		)
		var clockMu sync.Mutex
		curTime := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curTime
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curTime = curTime.Add(d)
			clockMu.Unlock()
		}

		starter := newFakeScanStarter()
		coord := NewWithOptions(nil, nil, nil, starter, nil, Options{
			FallbackScanCooldown: cooldown,
			NowFunc:              nowFn,
		})
		defer coord.Close()

		expectedCalls := 0
		for round := 0; round < rounds; round++ {
			// Advance past cooldown so the first call fires the leading scan immediately.
			advance(cooldown * 2)
			if ok := coord.scheduleFallbackFullScan("lib-short-race"); !ok {
				t.Fatalf("round %d: leading scheduleFallbackFullScan returned false", round)
			}
			expectedCalls++
			if got := len(starter.snapshotCalls()); got != expectedCalls {
				t.Fatalf("round %d: leading calls = %d, want %d", round, got, expectedCalls)
			}

			// Alternate between 1ns (extreme race window) and 1ms remaining cooldown.
			rem := time.Millisecond
			if round%2 == 0 {
				rem = time.Nanosecond
			}
			advance(cooldown - rem)
			if ok := coord.scheduleFallbackFullScan("lib-short-race"); !ok {
				t.Fatalf("round %d: trailing scheduleFallbackFullScan returned false", round)
			}
			expectedCalls++

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if len(starter.snapshotCalls()) >= expectedCalls {
					break
				}
				time.Sleep(500 * time.Microsecond)
			}
			if got := len(starter.snapshotCalls()); got != expectedCalls {
				coord.mu.Lock()
				stuck := coord.fallbackTimers["lib-short-race"] != nil
				coord.mu.Unlock()
				t.Fatalf("round %d (rem=%v): trailing scan missed; calls=%d want=%d fallbackTimerStuck=%v",
					round, rem, got, expectedCalls, stuck)
			}

			coord.mu.Lock()
			remaining := len(coord.fallbackTimers)
			coord.mu.Unlock()
			if remaining != 0 {
				t.Fatalf("round %d (rem=%v): fallbackTimers not cleared after trailing fire: len=%d", round, rem, remaining)
			}
		}
	})

	t.Run("real_clock_1ms_cooldown_concurrent_stress", func(t *testing.T) {
		starter := newFakeScanStarter()
		coord := NewWithOptions(nil, nil, nil, starter, nil, Options{
			FallbackScanCooldown: time.Millisecond,
		})
		defer coord.Close()

		var wg sync.WaitGroup
		for worker := 0; worker < 4; worker++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 40; i++ {
					coord.scheduleFallbackFullScan("lib-real-1ms")
					time.Sleep(250 * time.Microsecond)
				}
			}()
		}
		wg.Wait()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			coord.mu.Lock()
			rem := len(coord.fallbackTimers)
			coord.mu.Unlock()
			if rem == 0 {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		coord.mu.Lock()
		remaining := len(coord.fallbackTimers)
		coord.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("real-clock 1ms stress left %d stuck fallback timers", remaining)
		}
		if calls := len(starter.snapshotCalls()); calls < 2 {
			t.Fatalf("expected multiple fallback scans during real-clock 1ms stress, got %d", calls)
		}
	})
}

func TestCoordinatorConcurrentNotifyDuringCloseLeavesZeroZombieQueuedLogs(t *testing.T) {
	ctx := t.Context()

	for round := range 5 {
		store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), fmt.Sprintf("ingest-close-%d.db", round)))
		if err != nil {
			t.Fatal(err)
		}

		rootDir := filepath.Join(t.TempDir(), "manga")
		seriesDir := filepath.Join(rootDir, "SeriesRace")
		if err := os.MkdirAll(seriesDir, 0o700); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seriesDir, "01.cbz"), []byte("zip-stub"), 0o600); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}

		libID := fmt.Sprintf("lib-close-race-%d", round)
		if err := store.UpsertLibrary(ctx, database.Library{
			ID:           libID,
			Name:         "Close Race Local",
			ProviderType: database.ProviderLocal,
			RootCID:      "local:" + libID,
			RootPath:     rootDir,
			Enabled:      true,
		}); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}

		coord := NewWithOptions(store, nil, nil, newFakeScanner(), nil, Options{
			MinAggregateWindow: 2 * time.Second,
			MaxAggregateWindow: 5 * time.Second,
			DelayUnit:          100 * time.Millisecond,
		})

		const workers = 8
		var accepted atomic.Int32
		readyToClose := make(chan struct{})
		var readyOnce sync.Once
		var wg sync.WaitGroup

		for w := range workers {
			workerID := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 40 {
					sub := filepath.Join(rootDir, fmt.Sprintf("SeriesRace_%d_%d", workerID, i))
					_, notifyErr := coord.Notify(ctx, NotifyRequest{
						Source:    "watch_local",
						LibraryID: libID,
						Action:    ActionRefresh,
						Paths:     []string{sub},
						DelaySec:  intPtr(10),
					})
					if notifyErr == nil {
						if accepted.Add(1) >= 4 {
							readyOnce.Do(func() { close(readyToClose) })
						}
					} else if errors.Is(notifyErr, context.Canceled) {
						return
					}
				}
			}()
		}

		select {
		case <-readyToClose:
		case <-time.After(3 * time.Second):
		}
		coord.Close()
		wg.Wait()

		if accepted.Load() == 0 {
			_ = store.Close()
			t.Fatalf("round %d: expected at least one accepted Notify call before Close()", round)
		}

		var queuedCount int
		if err := store.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM external_ingest_logs WHERE status = ?`, StatusQueued,
		).Scan(&queuedCount); err != nil {
			_ = store.Close()
			t.Fatalf("round %d: query queued logs: %v", round, err)
		}
		if queuedCount != 0 {
			_ = store.Close()
			t.Fatalf("round %d: found %d zombie status='queued' external_ingest_logs after Close(), want 0", round, queuedCount)
		}

		var activeCount int
		if err := store.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM external_ingest_logs WHERE status IN (?,?,?,?)`,
			StatusQueued, StatusRunning, StatusRetrying, StatusWaitingScan,
		).Scan(&activeCount); err != nil {
			_ = store.Close()
			t.Fatalf("round %d: query active logs: %v", round, err)
		}
		if activeCount != 0 {
			_ = store.Close()
			t.Fatalf("round %d: found %d non-terminal external_ingest_logs after Close(), want 0", round, activeCount)
		}
		_ = store.Close()
	}
}
