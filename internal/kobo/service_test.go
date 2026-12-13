package kobo

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	readercache "github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestKoboServiceSyncRemovalsAndExplicitConversion(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := store.CreateUser(ctx, database.CreateUserInput{Username: "fixture-owner", Password: t.Name() + "-fixture", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())
	if err := store.UpsertLibrary(ctx, database.Library{ID: "library", Name: "Fixture", ProviderType: database.ProviderLocal, RootPath: dir, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	input := zip.NewWriter(&raw)
	page, err := input.Create("1.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(page, image.NewGray(image.Rect(0, 0, 60, 90))); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('series','library','series','Fixture','','','','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book','series','library','book.cbz','','book.cbz',?,'',1,'','','scan');`, raw.Len()); err != nil {
		t.Fatal(err)
	}
	pages, err := readercache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(store, nil, pages, slog.Default())
	defer archives.Close()
	service, err := NewService(ctx, dir, store, archives)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if service.Cache.dir != filepath.Join(dir, "kobo-cache") || service.UploadsDir != filepath.Join(dir, "kobo-uploads") ||
		service.Queue.Status().QPS != DefaultConversionQPS {
		t.Fatal("invalid Kobo service defaults")
	}
	device, err := store.CreateKoboDevice(ctx, "Fixture device", "fixture-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	device.UnreadOnly = true
	if _, err := store.UpdateKoboDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	collection, err := store.CreateCollection(ctx, "Fixture collection", false, []string{"series"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnqueueSyncedBooks(ctx, device.ID); err != nil {
		t.Fatal(err)
	}
	if status := service.Queue.Status(); status.ActiveJob != nil || len(status.QueuedJobs) != 0 {
		t.Fatalf("unselected book queued: %+v", status)
	}
	upload, err := store.CreateKoboUpload(ctx, database.KoboUpload{Filename: "text.epub", Title: "Fixture", FilePath: "text.epub"})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := store.UpdateCollection(ctx, collection.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	// The selected archive does not exist yet. Sync planning is metadata-only.
	plan, err := service.PlanSync(ctx, device.ID)
	if err != nil || len(plan.Changes) != 2 || len(plan.Books) != 1 || len(plan.Uploads) != 1 {
		t.Fatalf("initial sync: %+v, %v", plan, err)
	}
	if err := store.CommitKoboSync(ctx, device.ID, plan.PreviousPoint, `{"point":1}`, 1, plan.Changes, false); err != nil {
		t.Fatal(err)
	}
	if changed, err := service.PlanSync(ctx, device.ID); err != nil || len(changed.Changes) != 0 {
		t.Fatalf("unchanged sync: %+v, %v", changed, err)
	}
	if err := store.UpdateBookReadProgress(ctx, plan.Books[0], &on, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.SoftDeleteKoboUpload(ctx, upload.ID); err != nil {
		t.Fatal(err)
	}
	plan, err = service.PlanSync(ctx, device.ID)
	if err != nil || len(plan.Changes) != 2 || !plan.Changes[0].IsRemoved || !plan.Changes[1].IsRemoved {
		t.Fatalf("sync removals for completed comic and deleted upload: %+v, %v", plan, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "book.cbz"), raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := store.UpdateCollection(ctx, collection.ID, nil, nil, nil, &off); err != nil {
		t.Fatal(err)
	}
	converted, err := service.EnsureComic(ctx, device.ID, "book")
	if err != nil {
		t.Fatal(err)
	}
	if z := openTestEPUB(t, converted); len(z.File) != 7 {
		t.Fatalf("expected 7 entries in explicitly requested comic, got %d", len(z.File))
	}
	for _, id := range []string{"unknown-device", device.ID} {
		foreignCtx := database.WithUserScope(ctx, database.UserScope{UserID: "other"})
		if _, err := service.EnsureComic(foreignCtx, id, "book"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("foreign device cache access: %v", err)
		}
	}
	if stats, err := pages.Stats(ctx); err != nil || stats[1].Files != 0 {
		t.Fatalf("Kobo conversion wrote online reader page cache: %+v, %v", stats, err)
	}
}

func TestKoboSeriesMetadataSyncRefreshPreservesCacheKeyAndEmbedsOPF(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := store.CreateUser(ctx, database.CreateUserInput{Username: "fixture-owner", Password: t.Name() + "-fixture", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())
	if err := store.UpsertLibrary(ctx, database.Library{ID: "library", Name: "Fixture", ProviderType: database.ProviderLocal, RootPath: dir, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	input := zip.NewWriter(&raw)
	page, err := input.Create("1.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(page, image.NewGray(image.Rect(0, 0, 60, 90))); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vol1.cbz"), raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','library','s1','Folder Title','','','','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','library','vol1.cbz','','Vol 1.cbz',?,'',1,'','','scan');`, raw.Len()); err != nil {
		t.Fatal(err)
	}

	pages, err := readercache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(store, nil, pages, slog.Default())
	defer archives.Close()
	service, err := NewService(ctx, dir, store, archives)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	device, err := store.CreateKoboDevice(ctx, "Libra", "meta-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	col, err := store.CreateCollection(ctx, "Synced", false, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}

	// Verify ComicCacheKey differs across split vs keep (v2 cache versioning).
	bookBefore, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	keySplit := ComicCacheKey(bookBefore, device)
	keepDev := device
	keepDev.SpreadMode = "keep"
	if keyKeep := ComicCacheKey(bookBefore, keepDev); keyKeep.Revision == keySplit.Revision {
		t.Fatal("split vs keep devices must produce distinct ComicCacheKey revisions")
	}

	// Initial PlanSync picks up folder fallback SeriesMeta.
	plan1, err := service.PlanSync(ctx, device.ID)
	if err != nil || len(plan1.Changes) != 1 || plan1.SeriesMeta["s1"].Title != "Folder Title" {
		t.Fatalf("initial plan: %+v, %v", plan1, err)
	}
	if err := store.CommitKoboSync(ctx, device.ID, plan1.PreviousPoint, `{"step":1}`, 1, plan1.Changes, false); err != nil {
		t.Fatal(err)
	}
	if unchanged, err := service.PlanSync(ctx, device.ID); err != nil || len(unchanged.Changes) != 0 {
		t.Fatalf("expected no delta after commit, got %+v, %v", unchanged.Changes, err)
	}

	// Update series_metadata (title, duplicate authors, summary, language) -> triggers PlanSync content change
	// WITHOUT invalidating ComicCacheKey!
	if _, err := store.DB().Exec(`
INSERT INTO series_metadata(series_id,title,authors_json,summary,language,updated_at)
VALUES('s1','Scraped Title','[{"name":"Author A","role":"writer"},{"name":"Author A","role":"artist"},{"name":"Author B","role":"assistant"}]','Series synopsis','ja','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	bookAfter, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if ComicCacheKey(bookAfter, device) != keySplit {
		t.Fatal("updating series_metadata must NOT change ComicCacheKey")
	}
	plan2, err := service.PlanSync(ctx, device.ID)
	if err != nil || len(plan2.Changes) != 1 || plan2.StateOnly["comic:b1"] {
		t.Fatalf("series_metadata update must emit non-state-only sync change: changes=%+v stateOnly=%+v err=%v", plan2.Changes, plan2.StateOnly, err)
	}
	if sm := plan2.SeriesMeta["s1"]; sm.Title != "Scraped Title" || sm.Language != "ja" || sm.Summary != "Series synopsis" {
		t.Fatalf("unexpected refreshed SeriesMeta: %+v", sm)
	}

	// EnsureComic embeds deduplicated authors and language into the generated .kepub.epub OPF.
	converted, err := service.EnsureComic(ctx, device.ID, "b1")
	if err != nil {
		t.Fatalf("EnsureComic: %v", err)
	}
	z := openTestEPUB(t, converted)
	opf := entryText(t, z, "OEBPS/content.opf")
	for _, want := range []string{
		`prefix="rendition: http://www.idpf.org/vocab/rendition/#"`,
		`<dc:creator>Author A, Author B</dc:creator>`,
		`<dc:language>ja</dc:language>`,
	} {
		if !strings.Contains(opf, want) {
			t.Fatalf("generated OPF missing %q:\n%s", want, opf)
		}
	}

	// Verify ComicDownloadFormat across all catalog book variants.
	for _, tc := range []struct {
		name string
		book database.Book
		want string
	}{
		{"cbz comic", database.Book{Name: "vol1.cbz"}, "EPUB3FL"},
		{"pdf comic", database.Book{Name: "vol1.pdf"}, "EPUB3FL"},
		{"comic epub", database.Book{Name: "manga.epub", EPUBLayout: database.EPUBLayoutComic}, "EPUB3FL"},
		{"comic kepub", database.Book{Name: "manga.kepub.epub", EPUBLayout: database.EPUBLayoutComic}, "EPUB3FL"},
		{"reflow kepub", database.Book{Name: "novel.kepub.epub", EPUBLayout: database.EPUBLayoutReflow}, "KEPUB"},
		{"unknown kepub", database.Book{Name: "novel.kepub.epub", EPUBLayout: database.EPUBLayoutUnknown}, "KEPUB"},
		{"reflow epub", database.Book{Name: "novel.epub", EPUBLayout: database.EPUBLayoutReflow}, "EPUB3"},
		{"unknown epub", database.Book{Name: "novel.epub"}, "EPUB3"},
	} {
		if got := ComicDownloadFormat(tc.book); got != tc.want {
			t.Errorf("ComicDownloadFormat(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestKoboSlidingWindowOrderedAndFailedCooldown(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "kobo-cooldown.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "cooldown-owner", Password: t.Name() + "-fixture", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Local", ProviderType: database.ProviderLocal, RootPath: dir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	var validBuf bytes.Buffer
	zw := zip.NewWriter(&validBuf)
	p, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(p, image.NewGray(image.Rect(0, 0, 40, 60))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	validCBZ := validBuf.Bytes()
	corruptCBZ := []byte("not-a-valid-zip-archive")

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-alpha','lib1','s-alpha','Alpha','Alpha',11,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('s-zeta','lib1','s-zeta','Zeta','Zeta',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`); err != nil {
		t.Fatal(err)
	}

	insertBook := func(id, seriesID, fileName string, raw []byte, sortNum float64) database.Book {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, fileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`,
			id, seriesID, "lib1", fileName, seriesID, fileName, len(raw), sortNum); err != nil {
			t.Fatal(err)
		}
		b, err := store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// b-bad is corrupt (position 0 in readlist); s-zeta/b-zeta is position 0 in collection (beats s-alpha despite SeriesID).
	badBook := insertBook("b-bad", "s-alpha", "bad.cbz", corruptCBZ, 0)
	zetaBook := insertBook("b-zeta", "s-zeta", "zeta.cbz", validCBZ, 1)
	alphaBooks := make([]database.Book, 10)
	for i := range 10 {
		alphaBooks[i] = insertBook(fmt.Sprintf("b-a%02d", i+1), "s-alpha", fmt.Sprintf("a%02d.cbz", i+1), validCBZ, float64(i+1))
	}

	pages, err := readercache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(store, nil, pages, slog.Default())
	defer archives.Close()
	service, err := NewService(ctx, dir, store, archives)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Queue.SetQPS(1000); err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	service.nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}

	device, err := store.CreateKoboDevice(ctx, "Cooldown Kobo", "cooldown-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	on := true
	rl, err := store.CreateReadList(ctx, "Priority RL", "", true, []string{badBook.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateReadList(ctx, rl.ID, nil, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	// Collection puts s-zeta BEFORE s-alpha!
	col, err := store.CreateCollection(ctx, "Priority Col", true, []string{"s-zeta", "s-alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}

	waitIdle := func(wantCompleted, wantFailed uint64) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			st := service.Queue.Status()
			if st.CompletedCount >= wantCompleted && st.FailedCount >= wantFailed && st.ActiveJob == nil && len(st.QueuedJobs) == 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for completed>=%d failed>=%d; status=%+v", wantCompleted, wantFailed, service.Queue.Status())
	}

	// Pass 1: window selects 10 items = [b-bad, b-zeta, b-a01..b-a08]. b-bad fails (ErrInvalidZIP) -> enters 1h cooldown!
	enq1 := service.EnqueueSyncedWindowForDevice(ctx, device.ID)
	if enq1 != 10 {
		t.Fatalf("pass 1 enqueued = %d, want 10", enq1)
	}
	waitIdle(9, 1)

	badKey := ComicCacheKey(badBook, device)
	if !service.isInFailedCooldown(badKey) {
		t.Fatalf("corrupt book %s must enter 1h failedCooldown after non-explicit failure", badBook.ID)
	}
	if !service.Cache.Has(ComicCacheKey(zetaBook, device)) {
		t.Fatalf("collection position-0 book b-zeta must be prioritized before s-alpha")
	}
	if service.Cache.Has(ComicCacheKey(alphaBooks[8], device)) {
		t.Fatalf("b-a09 was outside first 10-book window before b-bad entered cooldown")
	}

	// Pass 2: b-bad is skipped (NOT counted in windowCount/totalBytes!) -> window advances to include b-a09 (10th healthy comic)!
	// b-bad must NOT be retried while in cooldown!
	enq2 := service.EnqueueSyncedWindowForDevice(ctx, device.ID)
	if enq2 != 1 {
		t.Fatalf("pass 2 enqueued = %d, want 1 (only b-a09; b-bad skipped without consuming window slot)", enq2)
	}
	waitIdle(10, 1)
	if !service.Cache.Has(ComicCacheKey(alphaBooks[8], device)) {
		t.Fatalf("b-a09 must be preconverted once b-bad is skipped by cooldown")
	}
	if st := service.Queue.Status(); st.FailedCount != 1 {
		t.Fatalf("b-bad was retried during cooldown: failedCount=%d, want 1", st.FailedCount)
	}

	// Verify explicit conversion (EnsureComic) bypasses cooldown and clears cooldown upon success!
	if err := os.WriteFile(filepath.Join(dir, "bad.cbz"), validCBZ, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnsureComic(ctx, device.ID, badBook.ID); err != nil {
		t.Fatalf("explicit EnsureComic must bypass cooldown after file fixed: %v", err)
	}
	if service.isInFailedCooldown(badKey) {
		t.Fatalf("successful explicit conversion must clear cooldown for %s", badBook.ID)
	}

	// Verify ErrCacheTooLarge enters cooldown on non-explicit failure, while context.Canceled does NOT!
	oversizedKey := CacheKey{BookID: "b-huge", ProfileHash: "p", Revision: "r"}
	if hard, _ := classifyPreconvertHardError(ErrCacheTooLarge); !hard {
		t.Fatal("ErrCacheTooLarge must be classified as hard error")
	}
	if hard, _ := classifyPreconvertHardError(context.Canceled); hard {
		t.Fatal("context.Canceled must NOT be classified as hard error")
	}
	service.recordFailedCooldown(oversizedKey, false)
	if !service.isInFailedCooldown(oversizedKey) {
		t.Fatal("oversizedKey should be in cooldown immediately")
	}
	clockMu.Lock()
	fakeNow = fakeNow.Add(failedCooldownDuration + time.Second)
	clockMu.Unlock()
	if service.isInFailedCooldown(oversizedKey) {
		t.Fatal("cooldown entry must expire after 1 hour")
	}

	// Verify password-error cooldown is automatically invalidated when archive password is updated in DB.
	pwKey := CacheKey{BookID: alphaBooks[9].ID, ProfileHash: ProfileHash(device), Revision: "pw-rev"}
	clockMu.Lock()
	fakeNow = time.Now().UTC().Add(-2 * time.Second)
	clockMu.Unlock()
	service.recordFailedCooldown(pwKey, true)
	if !service.isInFailedCooldown(pwKey) {
		t.Fatal("password error key should be in cooldown")
	}
	if err := store.SaveArchivePasswordBinding(ctx, alphaBooks[9], "unlocked-secret"); err != nil {
		t.Fatal(err)
	}
	service.pruneAndInvalidateCooldowns(ctx)
	if service.isInFailedCooldown(pwKey) {
		t.Fatal("updating archive password must invalidate password-error cooldown entry")
	}

	// Verify 2048 max entry cap evicts oldest entries cleanly without unbounded growth.
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxFailedCooldownEntries + 25 {
		clockMu.Lock()
		fakeNow = base.Add(time.Duration(i) * time.Millisecond)
		clockMu.Unlock()
		service.recordFailedCooldown(CacheKey{BookID: fmt.Sprintf("cap-%04d", i), ProfileHash: "p", Revision: "r"}, false)
	}
	service.cooldownMu.Lock()
	gotLen := len(service.failedCooldown)
	_, oldestPresent := service.failedCooldown[CacheKey{BookID: "cap-0000", ProfileHash: "p", Revision: "r"}]
	service.cooldownMu.Unlock()
	if gotLen != maxFailedCooldownEntries {
		t.Fatalf("failedCooldown size = %d, want capped at %d", gotLen, maxFailedCooldownEntries)
	}
	if oldestPresent {
		t.Fatal("oldest cooldown entry cap-0000 should have been evicted when exceeding 2048 cap")
	}

	// P2-4: ErrComicHasNoPages sentinel is returned by convertComicToKepub on empty archives
	// and matched via errors.Is (including wrapped errors) in classifyPreconvertHardError.
	var emptyOut bytes.Buffer
	noPagesErr := convertComicToKepub(ctx, &emptyOut, ComicMeta{ID: "empty-comic", Title: "Empty"}, device,
		func(ctx context.Context, _ func(context.Context) error, _ func(archive.ConversionPage) error) error {
			return nil
		},
		func(context.Context) error { return nil },
		nil,
	)
	if !errors.Is(noPagesErr, ErrComicHasNoPages) {
		t.Fatalf("convertComicToKepub(0 pages) err = %v, want ErrComicHasNoPages", noPagesErr)
	}
	if hard, pwErr := classifyPreconvertHardError(fmt.Errorf("wrapped empty: %w", ErrComicHasNoPages)); !hard || pwErr {
		t.Fatalf("classifyPreconvertHardError(wrapped ErrComicHasNoPages) = (%v, %v), want (true, false)", hard, pwErr)
	}

	// P2-4: Explicit EnqueueComics clears all cooldown entries for the book across profiles.
	altProfileKey := CacheKey{BookID: alphaBooks[0].ID, ProfileHash: "other-device-profile", Revision: "rev-other"}
	curProfileKey := ComicCacheKey(alphaBooks[0], device)
	clockMu.Lock()
	fakeNow = time.Now().UTC()
	clockMu.Unlock()
	service.recordFailedCooldown(altProfileKey, true)
	service.recordFailedCooldown(curProfileKey, false)
	if !service.isInFailedCooldown(altProfileKey) || !service.isInFailedCooldown(curProfileKey) {
		t.Fatal("expected both cooldown keys for alphaBooks[0] to be active")
	}
	if n, err := service.EnqueueComics(ctx, device.ID, []database.Book{alphaBooks[0]}, true); err != nil || n != 1 {
		t.Fatalf("explicit EnqueueComics = (%d, %v), want (1, nil)", n, err)
	}
	if service.isInFailedCooldown(altProfileKey) || service.isInFailedCooldown(curProfileKey) {
		t.Fatal("explicit EnqueueComics must clear book cooldown across all device profiles via ClearBookCooldown")
	}
}
