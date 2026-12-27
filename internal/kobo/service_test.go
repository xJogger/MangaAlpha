package kobo

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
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
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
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
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book','series','library','book.cbz','','book.cbz',?,'',?,1,'','','scan');`, raw.Len(), fixturetime.NanosecondTimestamp(0)); err != nil {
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
	fixturetime.ApplyRealisticFileMtime(t, filepath.Join(dir, "book.cbz"), 0)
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
	vol1Path := filepath.Join(dir, "vol1.cbz")
	if err := os.WriteFile(vol1Path, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	vol1Mod := fixturetime.ApplyRealisticFileMtime(t, vol1Path, 0)
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','library','s1','Folder Title','','','','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','library','vol1.cbz','','Vol 1.cbz',?,'',?,1,'','','scan');`, raw.Len(), vol1Mod.Format(time.RFC3339Nano)); err != nil {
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

	bookSeq := 0
	insertBook := func(id, seriesID, fileName string, raw []byte, sortNum float64) database.Book {
		t.Helper()
		target := filepath.Join(dir, fileName)
		if err := os.WriteFile(target, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		mod := fixturetime.ApplyRealisticFileMtime(t, target, bookSeq)
		bookSeq++
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',?,?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`,
			id, seriesID, "lib1", fileName, seriesID, fileName, len(raw), mod.Format(time.RFC3339Nano), sortNum); err != nil {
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

func TestKoboConvertCapturesFirstPageForImageAndPDFAndReadCachedCover(t *testing.T) {
	ctx := t.Context()
	device := database.KoboDevice{ID: "dev-cover", ModelID: "custom", CustomWidth: 200, CustomHeight: 300, IsColor: true, SpreadMode: "keep", Gamma: 1}

	// 1. Image page (len(page.Data) > 0): copies original page 1 bytes.
	var imgBuf bytes.Buffer
	srcImg := image.NewRGBA(image.Rect(0, 0, 24, 36))
	for y := range 36 {
		for x := range 24 {
			srcImg.SetRGBA(x, y, color.RGBA{R: 30, G: 190, B: 60, A: 255})
		}
	}
	if err := png.Encode(&imgBuf, srcImg); err != nil {
		t.Fatal(err)
	}
	origPage1 := imgBuf.Bytes()
	var capturedImg []byte
	var epubOut bytes.Buffer
	if err := convertComicToKepubWithFirstPage(ctx, &epubOut, ComicMeta{ID: "img-1", Title: "Img"}, device,
		func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
			if err := beforePage(ctx); err != nil {
				return err
			}
			return visit(archive.ConversionPage{Data: origPage1})
		}, nil, nil, func(b []byte) { capturedImg = b },
	); err != nil {
		t.Fatalf("convertComicToKepubWithFirstPage(image): %v", err)
	}
	if !bytes.Equal(capturedImg, origPage1) {
		t.Fatalf("captured image page 1 len=%d, want exact copy len=%d", len(capturedImg), len(origPage1))
	}

	// 2. Rendered PDF page (len(page.Data) == 0, page.Rendered != nil): captures first encoded JPEG bytes.
	var capturedPDF []byte
	var pdfOut bytes.Buffer
	if err := convertComicToKepubWithFirstPage(ctx, &pdfOut, ComicMeta{ID: "pdf-1", Title: "PDF"}, device,
		func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
			if err := beforePage(ctx); err != nil {
				return err
			}
			return visit(archive.ConversionPage{Rendered: srcImg})
		}, nil, nil, func(b []byte) { capturedPDF = b },
	); err != nil {
		t.Fatalf("convertComicToKepubWithFirstPage(pdf): %v", err)
	}
	if len(capturedPDF) == 0 {
		t.Fatal("expected captured JPEG bytes for rendered PDF page 1")
	}
	if _, err := jpeg.Decode(bytes.NewReader(capturedPDF)); err != nil {
		t.Fatalf("captured PDF page 1 is not valid JPEG: %v", err)
	}

	// 2b. Grayscale Kobo (IsColor=false) with rendered color PDF: captured onFirstPage MUST preserve
	//     original full color src instead of polluting global book_thumbnails with grayscale output.
	bwDevice := database.KoboDevice{ID: "dev-bw", ModelID: "kobo_clara_bw", IsColor: false, SpreadMode: "keep", Gamma: 1}
	var capturedBWPDF []byte
	var bwOut bytes.Buffer
	if err := convertComicToKepubWithFirstPage(ctx, &bwOut, ComicMeta{ID: "pdf-bw", Title: "PDF BW"}, bwDevice,
		func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
			if err := beforePage(ctx); err != nil {
				return err
			}
			return visit(archive.ConversionPage{Rendered: srcImg})
		}, nil, nil, func(b []byte) { capturedBWPDF = b },
	); err != nil {
		t.Fatalf("convertComicToKepubWithFirstPage(pdf-bw): %v", err)
	}
	bwDec, err := jpeg.Decode(bytes.NewReader(capturedBWPDF))
	if err != nil {
		t.Fatalf("decode capturedBWPDF: %v", err)
	}
	r, g, b, _ := bwDec.At(12, 18).RGBA()
	if g <= r+0x4000 || g <= b+0x4000 {
		t.Fatalf("grayscale Kobo rendered PDF must capture original full-color src, got pixel RGBA=(%#x,%#x,%#x)", r, g, b)
	}

	// 2c. Color Kobo with SpreadMode="split" on wide rendered spread (240x120, left red / right blue):
	//     captured onFirstPage MUST preserve full unsplit 240x120 color src, not a half-spread page.
	spreadDevice := database.KoboDevice{ID: "dev-split", ModelID: "custom", CustomWidth: 200, CustomHeight: 300, IsColor: true, SpreadMode: "split", ReadingDirection: "LTR", Gamma: 1}
	wideImg := image.NewRGBA(image.Rect(0, 0, 240, 120))
	for y := range 120 {
		for x := range 240 {
			if x < 120 {
				wideImg.SetRGBA(x, y, color.RGBA{R: 220, G: 30, B: 30, A: 255})
			} else {
				wideImg.SetRGBA(x, y, color.RGBA{R: 30, G: 30, B: 220, A: 255})
			}
		}
	}
	var capturedSpread []byte
	var spreadOut bytes.Buffer
	if err := convertComicToKepubWithFirstPage(ctx, &spreadOut, ComicMeta{ID: "pdf-split", Title: "Spread"}, spreadDevice,
		func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
			if err := beforePage(ctx); err != nil {
				return err
			}
			return visit(archive.ConversionPage{Rendered: wideImg})
		}, nil, nil, func(b []byte) { capturedSpread = b },
	); err != nil {
		t.Fatalf("convertComicToKepubWithFirstPage(spread): %v", err)
	}
	spreadDec, err := jpeg.Decode(bytes.NewReader(capturedSpread))
	if err != nil {
		t.Fatalf("decode capturedSpread: %v", err)
	}
	if spreadDec.Bounds().Dx() != 240 || spreadDec.Bounds().Dy() != 120 {
		t.Fatalf("captured spread bounds = %v, want full unsplit 240x120", spreadDec.Bounds())
	}
	lr, lg, lb, _ := spreadDec.At(40, 60).RGBA()
	rr, rg, rb, _ := spreadDec.At(200, 60).RGBA()
	if lr <= lb+0x4000 || rb <= rr+0x4000 {
		t.Fatalf("captured spread lost original colors: left=(%#x,%#x,%#x) right=(%#x,%#x,%#x)", lr, lg, lb, rr, rg, rb)
	}

	// 2d. Oversized raw image (len(page.Data) > maxCapturedFirstPageBytes) on grayscale Kobo:
	//     falls back to encoding original full-color src instead of grayscale KePub output.
	oversized := make([]byte, len(origPage1)+maxCapturedFirstPageBytes+1)
	copy(oversized, origPage1)
	var capturedOversized []byte
	var oversizedOut bytes.Buffer
	if err := convertComicToKepubWithFirstPage(ctx, &oversizedOut, ComicMeta{ID: "img-big", Title: "Big"}, bwDevice,
		func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
			if err := beforePage(ctx); err != nil {
				return err
			}
			return visit(archive.ConversionPage{Data: oversized})
		}, nil, nil, func(b []byte) { capturedOversized = b },
	); err != nil {
		t.Fatalf("convertComicToKepubWithFirstPage(oversized): %v", err)
	}
	bigDec, err := jpeg.Decode(bytes.NewReader(capturedOversized))
	if err != nil {
		t.Fatalf("decode capturedOversized: %v", err)
	}
	br, bg, bb, _ := bigDec.At(12, 18).RGBA()
	if bg <= br+0x4000 || bg <= bb+0x4000 {
		t.Fatalf("oversized raw image on grayscale Kobo must capture original full-color src, got (%#x,%#x,%#x)", br, bg, bb)
	}

	// 3. ReadCachedComicCover reads OEBPS/images/1.jpg from kobo-cache without source archive,
	//    skips EPUB books, and returns false on cache miss.
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "kobo-cache")
	c, err := NewCache(cacheDir, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{Cache: c}
	comicBook := database.Book{ID: "comic-cached", Name: "Vol01.cbz", Size: 123}
	if data, ok := svc.ReadCachedComicCover(comicBook, device); ok || len(data) != 0 {
		t.Fatalf("expected cache miss before writing KePub, got ok=%v len=%d", ok, len(data))
	}
	if _, err := c.Write(ctx, ComicCacheKey(comicBook, device), func(w io.Writer) error {
		_, err := w.Write(epubOut.Bytes())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cover, ok := svc.ReadCachedComicCover(comicBook, device)
	if !ok || len(cover) == 0 {
		t.Fatalf("ReadCachedComicCover hit=(%v, %d), want (true, >0)", ok, len(cover))
	}
	if _, err := jpeg.Decode(bytes.NewReader(cover)); err != nil {
		t.Fatalf("ReadCachedComicCover returned invalid JPEG: %v", err)
	}
	epubBook := database.Book{ID: "epub-book", Name: "Novel.epub", Size: 123}
	if data, ok := svc.ReadCachedComicCover(epubBook, device); ok || len(data) != 0 {
		t.Fatalf("ReadCachedComicCover must skip EPUB books, got ok=%v len=%d", ok, len(data))
	}
}

func TestKoboSlidingWindowUnreadPushdownAndExplicitCoalesceSuppressesCooldown(t *testing.T) {
	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "kobo-p2-1-2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	user, err := store.CreateUser(t.Context(), database.CreateUserInput{
		Username: "kobo-p2-owner", Password: t.Name() + "-pw", AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := database.WithUserScope(t.Context(), user.Scope())

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-kobo-p2", Name: "Kobo P2", ProviderType: database.ProviderLocal, RootCID: "local:" + dir, RootPath: dir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-p2','lib-kobo-p2','s-p2','P2 Series','P2 Series',15,?,?,'s1')`, now, now); err != nil {
		t.Fatal(err)
	}

	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	zf, err := zw.Create("1.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(zf, image.NewGray(image.Rect(0, 0, 40, 60))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	validCBZ := cbzBuf.Bytes()
	bookSeq := 0
	addBook := func(id, filename string, num float64, payload []byte) database.Book {
		t.Helper()
		full := filepath.Join(dir, filename)
		if err := os.WriteFile(full, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		mod := fixturetime.ApplyRealisticFileMtime(t, full, bookSeq)
		bookSeq++
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s-p2','lib-kobo-p2',?,'s-p2',?,?,'',?,?,?,?,'s1')`,
			id, filename, filename, len(payload), mod.Format(time.RFC3339Nano), num, now, now); err != nil {
			t.Fatal(err)
		}
		b, err := store.BookByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// Books 1..3 are already completed; books 4..14 are unread (11 unread books); book 15 is corrupt for coalesce test.
	var books []database.Book
	for i := 1; i <= 14; i++ {
		b := addBook(fmt.Sprintf("b-p2-%02d", i), fmt.Sprintf("p2-%02d.cbz", i), float64(i), validCBZ)
		books = append(books, b)
		if i <= 3 {
			done := true
			if err := store.UpdateBookReadProgress(ctx, b, &done, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	corruptBook := addBook("b-p2-corrupt", "p2-corrupt.cbz", 15, []byte("not-a-zip"))

	device, err := store.CreateKoboDevice(ctx, "Kobo Unread0", "hash-p2", "p2...")
	if err != nil {
		t.Fatal(err)
	}
	if device.UnreadOnly {
		t.Fatal("expected default device.UnreadOnly == false")
	}

	on := true
	col, err := store.CreateCollection(ctx, "P2 Col", true, []string{"s-p2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}

	pages, err := readercache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archives := archive.NewService(store, nil, pages, slog.Default())
	defer archives.Close()
	service, err := NewService(ctx, t.TempDir(), store, archives)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Queue.SetQPS(100); err != nil {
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

	// 1. Rev441-P2-1: With unread_only=0, sliding window skips completed books 1..3 via SQL pushdown
	//    and pre-converts the first 10 unread books (books 4..13), leaving book 14 outside the window.
	enq := service.EnqueueSyncedWindowForDevice(ctx, device.ID)
	if enq != AutoPreconvertWindowSize {
		t.Fatalf("EnqueueSyncedWindowForDevice enqueued = %d, want %d", enq, AutoPreconvertWindowSize)
	}
	waitIdle(10, 0)
	for i := 0; i < 3; i++ {
		if service.Cache.Has(ComicCacheKey(books[i], device)) {
			t.Fatalf("completed book %s must be skipped by sliding window even when unread_only=0", books[i].ID)
		}
	}
	for i := 3; i < 13; i++ {
		if !service.Cache.Has(ComicCacheKey(books[i], device)) {
			t.Fatalf("unread window book %s must be preconverted", books[i].ID)
		}
	}
	if service.Cache.Has(ComicCacheKey(books[13], device)) {
		t.Fatalf("book %s (11th unread) should stay outside 10-book window", books[13].ID)
	}

	// 2. Rev441-P2-2: Queue a blocking job, then enqueue corruptBook as non-explicit background preconvert,
	//    then coalesce an explicit EnqueueComics(..., explicit=true) onto that same CacheKey before it runs.
	//    When corruptBook fails with ErrInvalidZIP, failedCooldown MUST NOT be recorded!
	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})
	if err := service.Queue.Enqueue(Job{
		Key: CacheKey{BookID: "blocker-p2", ProfileHash: "p", Revision: "r"},
		Convert: func(ctx context.Context, w io.Writer, _ func(context.Context) error) error {
			close(blockerStarted)
			<-releaseBlocker
			_, err := io.WriteString(w, "ok")
			return err
		},
	}); err != nil {
		t.Fatal(err)
	}
	<-blockerStarted

	corruptKey := ComicCacheKey(corruptBook, device)
	if _, err := service.EnqueueComics(ctx, device.ID, []database.Book{corruptBook}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueComics(ctx, device.ID, []database.Book{corruptBook}, true); err != nil {
		t.Fatal(err)
	}
	close(releaseBlocker)
	waitIdle(11, 1)

	if service.isInFailedCooldown(corruptKey) {
		t.Fatalf("corruptBook %s coalesced with explicit request must NOT enter 1h failedCooldown", corruptBook.ID)
	}
}

func TestKoboSameUserRestrictedScopeIntersection(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "kobo-scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,enabled,created_at,updated_at) VALUES
 ('lib-a','LibA','0','local',1,?,?),
 ('lib-b','LibB','1','local',1,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES
 ('ser-a','lib-a','ca','SeriesA','SeriesA',?,?,'scan'),
 ('ser-b','lib-b','cb','SeriesB','SeriesB',?,?,'scan');
INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('ser-a',1,?);
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
 ('book-a','ser-a','lib-a','fa','ca','A01.cbz',10,'',1,?,?,'scan'),
 ('book-b','ser-b','lib-b','fb','cb','B01.cbz',10,'',1,?,?,'scan');`,
		now, now, now, now, now, now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "kobo-scope-owner",
		Password:     t.Name() + "-pass",
		AllLibraries: true,
		AllowNSFW:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET show_nsfw=1 WHERE id=?`, user.ID); err != nil {
		t.Fatal(err)
	}
	user.ShowNSFW = true
	userCtx := database.WithUserScope(ctx, user.Scope())
	device, err := store.CreateKoboDevice(userCtx, "MyKobo", "scope-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ctx, t.TempDir(), store, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Call deviceContext with a narrower same-user scope (only lib-b allowed, ShowNSFW=false).
	narrowCtx := database.WithUserScope(ctx, database.UserScope{
		UserID:            user.ID,
		AllowedLibraryIDs: []string{"lib-b"},
		AllowNSFW:         true,
		ShowNSFW:          false,
	})
	effectiveCtx, _, err := svc.deviceContext(narrowCtx, device.ID)
	if err != nil {
		t.Fatalf("deviceContext: %v", err)
	}
	effScope, ok := database.UserScopeFromContext(effectiveCtx)
	if !ok {
		t.Fatal("missing effective UserScope")
	}
	if effScope.ShowNSFW {
		t.Fatal("same-user restricted ShowNSFW=false escalated to true")
	}
	if effScope.AllowsLibrary("lib-a") || !effScope.AllowsLibrary("lib-b") {
		t.Fatalf("same-user restricted library whitelist not intersected: %+v", effScope.AllowedLibraryIDs)
	}
	if _, err := svc.EnsureComic(narrowCtx, device.ID, "book-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("EnsureComic for restricted lib-a/NSFW book err = %v, want sql.ErrNoRows", err)
	}
}
