package kobo

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"errors"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
