package extmeta

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func importIngestBangumiFixture(t *testing.T, store *database.Store, bgm *bangumi.Service, root string) {
	t.Helper()
	var raw bytes.Buffer
	zw := zip.NewWriter(&raw)
	fixtures := []struct{ name, body string }{
		{"subject.jsonlines", `{"id":100,"type":1,"platform":1001,"name":"Aria Official","name_cn":"水星领航员","series":true,"summary":"Bangumi desc","score":8.8,"rank":20,"nsfw":false}
{"id":101,"type":1,"platform":1001,"name":"Aria Official (1)","name_cn":"水星领航员 (1)","summary":"Vol 1 summary","date":"2002-10-10","nsfw":false}
{"id":102,"type":1,"platform":1001,"name":"Aria Official (2)","name_cn":"水星领航员 (2)","summary":"Vol 2 summary","date":"2003-03-10","nsfw":false}
{"id":200,"type":1,"platform":1001,"name":"Silver Compass","name_cn":"银色罗盘","series":true,"summary":"Compass desc","nsfw":false}`},
		{"subject-relations.jsonlines", `{"subject_id":100,"related_subject_id":101,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":102,"relation_type":1003,"order":2}`},
	}
	for _, f := range fixtures {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(w, f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(root, "ingest-bgm.zip")
	if err := os.WriteFile(zipPath, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bgm.ImportArchiveZip(t.Context(), zipPath, "ingest-bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	waitBangumiArchiveBooksSynced(t, store)
}

func TestIngestMicroScrapeOfflineProtectsManualAndAlignsNewVolumeWithoutScrapeRuns(t *testing.T) {
	ctx := t.Context()
	var onlineCalls atomic.Int32
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		onlineCalls.Add(1)
		return nil, fmt.Errorf("unexpected online request %s during offline micro-scrape", r.URL.String())
	})}
	store, m, root := newTestManager(t, ManagerOptions{HTTPClient: client})
	m.setIngestDebounceForTest(30 * time.Millisecond)

	bgm, err := bangumi.NewService(store, filepath.Join(root, "bangumi"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close(); bgm.Close() })
	m.bangumi = bgm
	importIngestBangumiFixture(t, store, bgm, root)

	// Register an online source as well to prove micro-scrape strictly enforces allowOnline=false.
	addManagerSource(t, m, database.MetadataSource{
		Name: "Online Source", Kind: KindOfflineSQLite, OnlineEnabled: true, OnlineAPIURL: "https://source.example.test/suggest",
	})

	seedMetadataLibrary(t, store, "lib", true)
	seedMetadataLibrary(t, store, "hidden", false)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{TargetSourceBangumi}); err != nil {
		t.Fatal(err)
	}

	// 1. Unbound auto series (with locked title) -> should bind subject 200 while preserving locked title.
	seedMetadataSeries(t, store, "s-new", "lib", "Silver Compass")
	execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id,title,title_lock,scrape_status,updated_at)
VALUES('s-new','My Locked Title',1,'none','')`)

	// 2. Unbound manual/agent protected series -> must NEVER be overwritten.
	seedMetadataSeries(t, store, "s-manual-protect", "lib", "Silver Compass")
	seedMetadataSeries(t, store, "s-agent-protect", "lib", "Silver Compass")
	execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id,title,match_origin,scrape_status,updated_at)
VALUES('s-manual-protect','Manual Kept','manual','unmatched',''),
      ('s-agent-protect','Agent Kept','agent','unmatched','')`)

	// 3. Already-bound manual series with existing manual Vol.01 and newly ingested unbound Vol.02!
	seedMetadataSeries(t, store, "s-bound", "lib", "Aria Official")
	execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,match_origin,scrape_status,updated_at)
VALUES('s-bound',100,'Manual Aria Title',1,'manual','matched','')`)
	seedWave2BBook(t, store, "b-vol1-manual", "s-bound", "lib", "Aria Official Vol.01.cbz", 1)
	seedWave2BBook(t, store, "b-vol2-new", "s-bound", "lib", "Aria Official Vol.02.cbz", 2)
	execManagerFixture(t, store.DB(), `
INSERT INTO book_metadata(book_id,bgm_subject_id,summary,match_origin)
VALUES('b-vol1-manual',999,'Keep Manual Vol 1','manual');
INSERT INTO book_metadata(book_id,title,title_lock,match_origin)
VALUES('b-vol2-new','Locked Vol 2 Title',1,'');`)

	// 4. Hidden library series -> must be ignored.
	seedMetadataSeries(t, store, "s-hidden", "hidden", "Silver Compass")

	// 5. Unmatched series -> stays offline, no HTTP call, marks unmatched.
	seedMetadataSeries(t, store, "s-unknown", "lib", "Completely Nonexistent Work XYZ")

	// Coalesce multiple calls within the debounce window.
	m.ScrapeSeriesIDsOffline(ctx, []string{"s-new", "s-manual-protect"})
	m.ScrapeSeriesIDsOffline(ctx, []string{"s-agent-protect", "s-bound", "s-hidden", "s-unknown", "s-new"})

	// Canceled caller ctx must be ignored.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	m.ScrapeSeriesIDsOffline(canceledCtx, []string{"s-ignored-cancel"})

	waitForManager(t, func() bool {
		metaNew := readMetadata(t, store, "s-new")
		bm2, ok2, _ := store.BookMetadataByID(ctx, "b-vol2-new")
		metaUnk := readMetadata(t, store, "s-unknown")
		return metaNew.BgmSubjectID != nil && *metaNew.BgmSubjectID == 200 &&
			ok2 && bm2.BgmSubjectID == 102 &&
			metaUnk.ScrapeStatus == database.ScrapeStatusUnmatched
	})

	// Verify locked title preserved on s-new.
	metaNew := readMetadata(t, store, "s-new")
	if metaNew.Title != "My Locked Title" || !metaNew.TitleLock || metaNew.Summary != "Compass desc" {
		t.Fatalf("s-new metadata = %+v", metaNew)
	}
	// Verify manual & agent protected unbound series untouched.
	for _, tc := range []struct{ id, title, origin string }{
		{"s-manual-protect", "Manual Kept", "manual"},
		{"s-agent-protect", "Agent Kept", "agent"},
	} {
		meta := readMetadata(t, store, tc.id)
		if meta.BgmSubjectID != nil && *meta.BgmSubjectID != 0 || meta.Title != tc.title || meta.MatchOrigin != tc.origin {
			t.Fatalf("%s protection violated: %+v", tc.id, meta)
		}
	}
	// Verify already-bound series metadata untouched, manual Vol.01 untouched, new Vol.02 aligned with title_lock preserved!
	metaBound := readMetadata(t, store, "s-bound")
	if metaBound.Title != "Manual Aria Title" || metaBound.MatchOrigin != "manual" {
		t.Fatalf("s-bound series metadata altered: %+v", metaBound)
	}
	bm1, ok1, err := store.BookMetadataByID(ctx, "b-vol1-manual")
	if err != nil || !ok1 || bm1.BgmSubjectID != 999 || bm1.Summary != "Keep Manual Vol 1" || bm1.MatchOrigin != "manual" {
		t.Fatalf("manual vol 1 altered: %+v (%v, %v)", bm1, ok1, err)
	}
	bm2, ok2, err := store.BookMetadataByID(ctx, "b-vol2-new")
	if err != nil || !ok2 || bm2.BgmSubjectID != 102 || bm2.Title != "Locked Vol 2 Title" || bm2.Summary != "Vol 2 summary" {
		t.Fatalf("new vol 2 alignment = %+v (%v, %v)", bm2, ok2, err)
	}
	bindings2, err := store.ListBookSourceBindings(ctx, "b-vol2-new")
	if err != nil || len(bindings2) != 1 || bindings2[0].EntryID != "102" {
		t.Fatalf("new vol 2 bindings = %+v (%v)", bindings2, err)
	}
	covers2, err := store.ListBookCoverCandidates(ctx, "b-vol2-new")
	if err != nil || len(covers2) != 1 || covers2[0].EntryID != "102" {
		t.Fatalf("new vol 2 covers = %+v (%v)", covers2, err)
	}
	// Hidden library untouched.
	if metaHid := readMetadata(t, store, "s-hidden"); metaHid.BgmSubjectID != nil && *metaHid.BgmSubjectID != 0 {
		t.Fatalf("hidden library series scraped: %+v", metaHid)
	}
	// Zero online HTTP calls and zero bangumi_scrape_runs rows!
	if got := onlineCalls.Load(); got != 0 {
		t.Fatalf("offline micro-scrape made %d online HTTP calls", got)
	}
	var runCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM bangumi_scrape_runs`).Scan(&runCount); err != nil || runCount != 0 {
		t.Fatalf("micro-scrape wrote %d rows to bangumi_scrape_runs (err=%v)", runCount, err)
	}
}

func TestIngestMicroScrapeQueuesDuringActiveManualScrapeAndResumes(t *testing.T) {
	ctx := t.Context()
	onlineStarted := make(chan struct{})
	releaseOnline := make(chan struct{})
	client := &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case <-onlineStarted:
		default:
			close(onlineStarted)
		}
		<-releaseOnline
		return managerResponse(r, http.StatusNoContent, bytes.NewReader(nil)), nil
	})}
	store, m, root := newTestManager(t, ManagerOptions{HTTPClient: client})
	m.setIngestDebounceForTest(20 * time.Millisecond)

	path := filepath.Join(root, "gallery.sqlite")
	createManagerGallery(t, path, "Blue River")
	offlineSrc := addManagerSource(t, m, database.MetadataSource{Name: "Catalog", Kind: KindOfflineSQLite, LocalPath: path})
	syncManagerFixture(t, m, offlineSrc, false, "success")
	onlineSrc := addManagerSource(t, m, database.MetadataSource{
		Name: "Online", Kind: KindOfflineSQLite, OnlineEnabled: true, OnlineAPIURL: "https://source.example.test/suggest",
	})

	seedMetadataLibrary(t, store, "lib-manual", true)
	seedMetadataLibrary(t, store, "lib-ingest", true)
	if _, err := m.SetLibrarySources(ctx, "lib-manual", []string{onlineSrc.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetLibrarySources(ctx, "lib-ingest", []string{offlineSrc.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-manual-work", "lib-manual", "Slow Unmatched Work")
	seedMetadataSeries(t, store, "s-ingest-queued", "lib-ingest", "Blue River")

	// Start manual scrape on lib-manual and block it in-flight.
	run, err := m.StartMultiScrape(ctx, "lib-manual", bangumi.ScrapeModeForce, true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-onlineStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("manual scrape did not start")
	}

	// Enqueue micro-scrape while manual scrape is active: must NOT drop ID and must wait!
	m.ScrapeSeriesIDsOffline(ctx, []string{"s-ingest-queued"})
	time.Sleep(80 * time.Millisecond)
	if got := m.pendingIngestCount(); got != 1 {
		t.Fatalf("expected 1 queued ingest series while manual scrape runs, got %d", got)
	}
	if meta := readMetadata(t, store, "s-ingest-queued"); meta.ExtEntryID != "" {
		t.Fatalf("micro-scrape ran while manual scrape was active: %+v", meta)
	}

	// Release manual scrape -> micro-scrape must automatically wake and bind s-ingest-queued!
	close(releaseOnline)
	waitForManager(t, func() bool {
		r, err := m.ScrapeRunByID(ctx, run.ID)
		return err == nil && r.CompletedAt != ""
	})
	waitForManager(t, func() bool {
		return readMetadata(t, store, "s-ingest-queued").ExtEntryID == "101"
	})
}

func TestIngestMicroScrapeYieldsImmediatelyToStartMultiScrapeWithoutErrBusy(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	m.setIngestDebounceForTest(15 * time.Millisecond)

	path := filepath.Join(root, "gallery.sqlite")
	createManagerGallery(t, path, "Blue River")
	src := addManagerSource(t, m, database.MetadataSource{Name: "Catalog", Kind: KindOfflineSQLite, LocalPath: path})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib-ingest", true)
	seedMetadataLibrary(t, store, "lib-admin", true)
	if _, err := m.SetLibrarySources(ctx, "lib-ingest", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetLibrarySources(ctx, "lib-admin", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-1", "lib-ingest", "Blue River")
	seedMetadataSeries(t, store, "s-2", "lib-ingest", "Blue River")
	seedMetadataSeries(t, store, "s-admin", "lib-admin", "Blue River")

	inHook := make(chan struct{})
	var preempted atomic.Bool
	m.setIngestHookForTest(func(hookCtx context.Context, sid string) {
		if sid == "s-1" && preempted.CompareAndSwap(false, true) {
			close(inHook)
			<-hookCtx.Done() // Blocks until StartMultiScrape preempts micro-scrape!
		}
	})

	m.ScrapeSeriesIDsOffline(ctx, []string{"s-1", "s-2"})
	select {
	case <-inHook:
	case <-time.After(5 * time.Second):
		t.Fatal("micro-scrape did not enter processing hook")
	}

	// Admin invokes StartMultiScrape while micro-scrape is actively executing:
	// MUST return nil error (zero ErrBusy!), cancel micro-scrape, requeue s-1 & s-2,
	// complete lib-admin, and then resume micro-scrape to bind s-1 & s-2!
	run, err := m.StartMultiScrape(ctx, "lib-admin", bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatalf("StartMultiScrape blocked or failed during active micro-scrape: %v", err)
	}
	waitForManager(t, func() bool {
		r, err := m.ScrapeRunByID(ctx, run.ID)
		return err == nil && r.CompletedAt != ""
	})
	if meta := readMetadata(t, store, "s-admin"); meta.ExtEntryID != "101" {
		t.Fatalf("admin scrape did not bind s-admin: %+v", meta)
	}

	// Requeued IDs must resume and complete automatically after admin scrape finishes!
	waitForManager(t, func() bool {
		return readMetadata(t, store, "s-1").ExtEntryID == "101" &&
			readMetadata(t, store, "s-2").ExtEntryID == "101"
	})
}

func TestIngestMicroScrapeBoundedCapAndCloseSafety(t *testing.T) {
	ctx := t.Context()
	_, m, _ := newTestManager(t, ManagerOptions{})
	// Hold a long debounce and block via fake manual scrape slot so nothing drains during enqueue test.
	m.setIngestDebounceForTest(time.Hour)
	m.mu.Lock()
	m.scrapeCancel = func() {}
	m.mu.Unlock()

	ids := make([]string, 0, maxPendingIngestSeries+300)
	for i := 0; i < maxPendingIngestSeries+250; i++ {
		ids = append(ids, fmt.Sprintf("series-%04d", i))
	}
	// Include duplicates and blanks.
	ids = append(ids, "", "  ", "series-0001", "series-0002")
	m.ScrapeSeriesIDsOffline(ctx, ids)

	if got := m.pendingIngestCount(); got != maxPendingIngestSeries {
		t.Fatalf("pendingIngestSeries len = %d, want bounded cap %d", got, maxPendingIngestSeries)
	}
	m.mu.Lock()
	m.scrapeCancel = nil
	m.mu.Unlock()
	// Close must cancel debounce timer and wait for ingestWorker goroutine without deadlock or leak.
	m.Close()
	// Enqueuing after Close is a safe no-op.
	m.ScrapeSeriesIDsOffline(ctx, []string{"after-close"})
}
