package database

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

func TestKoboMigrationPreservesOrganization(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "upgrade.db")
	store, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "fixture-admin", t.Name()+"-fixture"); err != nil {
		t.Fatal(err)
	}
	col, err := store.CreateCollection(ctx, "Old collection", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, err := store.CreateReadList(ctx, "Old list", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
UPDATE collections SET rowid=42 WHERE id=?;
DROP INDEX idx_collections_kobo;
DROP INDEX idx_readlists_kobo;
ALTER TABLE collections DROP COLUMN kobo_sync;
ALTER TABLE readlists DROP COLUMN kobo_sync;
DROP TABLE kobo_device_dismissed_items;
DROP TABLE kobo_device_entitlements;
DROP TABLE kobo_devices;
DROP TABLE kobo_uploads;
DROP TABLE kobo_comic_page_maps;`, col.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err = Open(file)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.CollectionByID(ctx, col.ID)
		if err != nil || got.KoboSync || got.Name != col.Name {
			t.Fatalf("migrated collection: %+v, %v", got, err)
		}
		gotList, err := store.ReadListByID(ctx, list.ID)
		if err != nil || gotList.KoboSync || gotList.Name != list.Name {
			t.Fatalf("migrated list: %+v, %v", gotList, err)
		}
		var rowid int
		if err := store.DB().QueryRow(`SELECT rowid FROM collections WHERE id=?`, col.ID).Scan(&rowid); err != nil || rowid != 42 {
			t.Fatalf("migrated rowid: %d, %v", rowid, err)
		}
		admin, err := store.UserByID(ctx, PrimaryAdminUserID)
		if err != nil || admin.Username != "fixture-admin" {
			t.Fatalf("migrated admin: %+v, %v", admin, err)
		}
		if maps, err := store.KoboComicPageMaps(ctx, []string{"fixture-cache-key"}); err != nil || len(maps) != 0 {
			t.Fatalf("migrated Kobo page map table: %v", err)
		}
		if counts, err := store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID); err != nil || len(counts) != 0 {
			t.Fatalf("migrated Kobo dismissed table: %+v, %v", counts, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKoboOrganizationVisibilityAndDeviceIsolation(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	for _, library := range []Library{
		{ID: "visible", Name: "Visible", RootCID: "visible", Enabled: true},
		{ID: "hidden", Name: "Hidden", RootCID: "hidden"},
	} {
		if err := store.UpsertLibrary(ctx, library); err != nil {
			t.Fatal(err)
		}
	}
	for _, series := range []struct{ id, library string }{{"allowed", "visible"}, {"adult", "visible"}, {"hidden", "hidden"}} {
		insertCatalogSeries(t, store, series.library, series.id, series.id, []catalogBookTime{{}, {}})
	}
	owner, err := store.CreateUser(ctx, CreateUserInput{Username: "fixture-owner", Password: t.Name() + "-owner", AllowedLibraryIDs: []string{"visible"}, AllowNSFW: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateUser(ctx, CreateUserInput{Username: "fixture-other", Password: t.Name() + "-other"})
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx, otherCtx := WithUserScope(ctx, owner.Scope()), WithUserScope(ctx, other.Scope())
	col, err := store.CreateCollection(ownerCtx, "Kobo series", false, []string{"allowed", "adult"})
	if err != nil || col.KoboSync {
		t.Fatalf("create collection: %+v, %v", col, err)
	}
	list, err := store.CreateReadList(ownerCtx, "Kobo volumes", "", false, []string{"allowed-book-a"})
	if err != nil || list.KoboSync {
		t.Fatalf("create readlist: %+v, %v", list, err)
	}
	adult, err := store.SeriesByID(ctx, "adult")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyScrapedMetadata(ctx, adult, ScrapedMetadata{SubjectID: 5, Title: "Fixture", IsNSFW: true}); err != nil {
		t.Fatal(err)
	}
	// A previously visible member can be hidden or lose authorization later.
	if _, err := store.DB().Exec(`INSERT INTO collection_series(collection_id,series_id,position) VALUES(?,'hidden',3)`, col.ID); err != nil {
		t.Fatal(err)
	}
	assertBooks := func(user string, n int) {
		t.Helper()
		books, err := store.ListKoboSyncedBooksByUser(ctx, user)
		if err != nil || len(books) != n {
			t.Fatalf("Kobo books: %+v, %v, want %d", books, err, n)
		}
	}
	assertBooks(owner.ID, 0)
	on, off := true, false
	if _, err := store.UpdateCollection(otherCtx, col.ID, nil, nil, nil, &on); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign collection update: %v", err)
	}
	if col, err := store.UpdateCollection(ownerCtx, col.ID, nil, nil, nil, &on); err != nil || !col.KoboSync {
		t.Fatalf("toggle collection: %+v, %v", col, err)
	}
	if list, err := store.UpdateReadList(ownerCtx, list.ID, nil, nil, nil, nil, &on); err != nil || !list.KoboSync {
		t.Fatalf("toggle readlist: %+v, %v", list, err)
	}
	collections, _, err := store.ListCollections(ownerCtx, "", nil, 0, 20, false, "")
	if err != nil || len(collections) != 1 || !collections[0].KoboSync {
		t.Fatalf("list collections: %+v, %v", collections, err)
	}
	lists, _, err := store.ListReadLists(ownerCtx, "", nil, 0, 20, false, "")
	if err != nil || len(lists) != 1 || !lists[0].KoboSync {
		t.Fatalf("list readlists: %+v, %v", lists, err)
	}
	assertBooks(owner.ID, 2)
	assertBooks(other.ID, 0)
	if _, err := store.ListKoboSyncedBooksByUser(otherCtx, owner.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign selection: %v", err)
	}
	if _, err := store.SetUserShowNSFW(ctx, owner.ID, true); err != nil {
		t.Fatal(err)
	}
	assertBooks(owner.ID, 4)
	if _, err := store.UpdateCollection(ownerCtx, col.ID, nil, nil, nil, &off); err != nil {
		t.Fatal(err)
	}
	assertBooks(owner.ID, 1)
	empty := []string{}
	if _, err := store.UpdateUser(ctx, owner.ID, UpdateUserInput{AllowedLibraryIDs: &empty}); err != nil {
		t.Fatal(err)
	}
	assertBooks(owner.ID, 0)

	device, err := store.CreateKoboDevice(ownerCtx, "Fixture reader", "fixture-digest", "fixture")
	if err != nil || device.ModelID != "" || device.ReadingDirection != "RTL" || device.SpreadMode != "split" ||
		!device.CropMargins || device.Gamma != 1 || device.SyncPointJSON != "{}" {
		t.Fatalf("device defaults: %+v, %v", device, err)
	}
	if _, err := store.KoboDeviceByID(otherCtx, device.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign device read: %v", err)
	}
	if _, err := store.UpdateKoboDevice(otherCtx, device); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign device update: %v", err)
	}
	device.ModelID = "kobo_sage"
	device, err = store.UpdateKoboDevice(ownerCtx, device)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordKoboDetectedModel(ownerCtx, device.ID, "Kobo Libra 2"); err != nil {
		t.Fatal(err)
	}
	detected, err := store.KoboDeviceByTokenHash(ctx, "fixture-digest")
	if err != nil || detected.ModelID != "kobo_sage" || detected.DetectedModel != "Kobo Libra 2" ||
		detected.DetectedAt <= 0 || device.UpdatedAt != detected.UpdatedAt {
		t.Fatalf("detected device: %+v, %v", detected, err)
	}
}

func TestKoboUploadProgressEntitlementsAndUserCleanup(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "uploads.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	owner, err := store.CreateUser(ctx, CreateUserInput{Username: "fixture-reader", Password: t.Name() + "-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	scoped := WithUserScope(ctx, owner.Scope())
	d, err := store.CreateKoboDevice(scoped, "Fixture reader", "fixture-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	input := KoboUpload{TargetDeviceID: d.ID, Filename: "fiction.epub", FilePath: "fixture.epub", Title: "Fiction", SizeBytes: 123, ConvertToKepub: true}
	if _, err := store.CreateKoboUpload(ctx, input); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign upload target: %v", err)
	}
	u, err := store.CreateKoboUpload(scoped, input)
	if err != nil || !u.ConvertToKepub || u.ReadingStateJSON != "{}" {
		t.Fatalf("upload: %+v, %v", u, err)
	}
	if _, err := store.KoboUploadByID(ctx, u.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign upload read: %v", err)
	}
	if n, err := store.UserKoboUploadBytes(scoped); err != nil || n != 123 {
		t.Fatalf("quota bytes: %d, %v", n, err)
	}
	if changed, err := store.UpdateKoboUploadProgress(scoped, u.ID, 100, true, `{"location":2}`, 20); err != nil || !changed {
		t.Fatalf("fresh progress: %t, %v", changed, err)
	}
	if changed, err := store.UpdateKoboUploadProgress(scoped, u.ID, 1, false, "{}", 19); err != nil || changed {
		t.Fatalf("stale progress: %t, %v", changed, err)
	}
	d.UnreadOnly = true
	if _, err := store.UpdateKoboDevice(scoped, d); err != nil {
		t.Fatal(err)
	}
	if items, err := store.ListKoboUploadsForDevice(scoped, d.ID); err != nil || len(items) != 0 {
		t.Fatalf("unread-only uploads: %+v, %v", items, err)
	}
	entitlement := KoboEntitlement{ItemType: "upload", ItemID: u.ID, Revision: "first"}
	if err := store.CommitKoboSync(scoped, d.ID, "{}", `{"step":1}`, 1, []KoboEntitlement{entitlement}, false); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitKoboSync(scoped, d.ID, "{}", `{"step":2}`, 2, nil, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale sync commit: %v", err)
	}
	if err := store.SoftDeleteKoboUpload(scoped, u.ID); err != nil {
		t.Fatal(err)
	}
	if items, err := store.ListKoboUploads(scoped); err != nil || len(items) != 0 {
		t.Fatalf("deleted upload listed: %+v, %v", items, err)
	}
	if err := store.HardDeleteKoboUpload(scoped, u.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("hard-deleted before sync removal: %v", err)
	}
	entitlement.IsRemoved = true
	if err := store.CommitKoboSync(scoped, d.ID, `{"step":1}`, `{"step":2}`, 2, []KoboEntitlement{entitlement}, false); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListKoboEntitlements(scoped, d.ID)
	if err != nil || len(rows) != 1 || !rows[0].IsRemoved || rows[0].UpdatedAt != 2 {
		t.Fatalf("persisted removal: %+v, %v", rows, err)
	}
	if err := store.HardDeleteKoboUpload(scoped, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateKoboUpload(scoped, input); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteUser(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"kobo_devices", "kobo_device_entitlements", "kobo_uploads"} {
		var n int
		if err := store.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("after user deletion, %s has %d rows, %v", table, n, err)
		}
	}
}

func TestKoboSeriesMetaByIDsChunkedDedupeAndFallback(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "series_meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()

	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	empty, err := store.KoboSeriesMetaByIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty query = %+v, %v", empty, err)
	}

	// Seed 520 series (> sqlInChunkSize=500) to verify chunked IN batching with zero N+1.
	const total = 520
	if _, err := store.DB().ExecContext(ctx, `
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < ?)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
SELECT printf('s-%03d',n),'lib1',printf('cid-%03d',n),printf('Folder Series %03d',n),printf('Folder Series %03d',n),1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM seq`, total); err != nil {
		t.Fatal(err)
	}
	// s-001: full scraped metadata with duplicate author names across roles and extra whitespace.
	// s-002: whitespace-only metadata title -> must fall back to series.name; malformed authors_json ignored safely.
	// s-003: no series_metadata row -> must fall back to series.name.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,authors_json,summary,language,updated_at) VALUES
('s-001','  Scraped Title 001  ','[{"name":" Author A ","role":"writer"},{"name":"Author A","role":"penciller"},{"name":"   ","role":"editor"},{"name":"Author B","role":"artist"},{"name":"Author A","role":"inker"}]','  A great manga summary.  ',' ja ','2026-01-01T00:00:00Z'),
('s-002','   ','not-valid-json','Summary 2','zh','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	ids := make([]string, 0, total+3)
	ids = append(ids, "", "s-001", "s-missing")
	for i := 1; i <= total; i++ {
		ids = append(ids, fmt.Sprintf("s-%03d", i))
	}
	metas, err := store.KoboSeriesMetaByIDs(ctx, ids)
	if err != nil {
		t.Fatalf("KoboSeriesMetaByIDs: %v", err)
	}
	if len(metas) != total {
		t.Fatalf("got %d series meta rows, want %d", len(metas), total)
	}
	m1 := metas["s-001"]
	if m1.SeriesID != "s-001" || m1.Title != "Scraped Title 001" ||
		!slices.Equal(m1.Authors, []string{"Author A", "Author B"}) ||
		m1.Summary != "A great manga summary." || m1.Language != "ja" {
		t.Fatalf("unexpected s-001 meta: %+v", m1)
	}
	m2 := metas["s-002"]
	if m2.Title != "Folder Series 002" || len(m2.Authors) != 0 || m2.Summary != "Summary 2" || m2.Language != "zh" {
		t.Fatalf("unexpected s-002 meta: %+v", m2)
	}
	m3 := metas["s-003"]
	if m3.Title != "Folder Series 003" || len(m3.Authors) != 0 || m3.Summary != "" || m3.Language != "" {
		t.Fatalf("unexpected s-003 meta: %+v", m3)
	}
	mLast := metas[fmt.Sprintf("s-%03d", total)]
	if mLast.Title != fmt.Sprintf("Folder Series %03d", total) {
		t.Fatalf("unexpected last chunked series meta: %+v", mLast)
	}
}

func TestListKoboSyncedBooksOrderedForDeviceAndDisplayTitle(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-ordered.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := t.Context()
	owner, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kobo-order-owner", Password: t.Name() + "-fixture", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := WithUserScope(ctx, owner.Scope())
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Create 3 series where alphabetical ID order (s-a < s-b < s-c) differs from collection position order!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-a','lib1','s-a','Series A','Series A',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('s-b','lib1','s-b','Series B','Series B',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('s-c','lib1','s-c','OneShot Name','OneShot Name',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b-a1','s-a','lib1','a1.cbz','','Vol 1.cbz',100,'',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b-a2','s-a','lib1','a2.cbz','','Vol 2.cbz',100,'',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b-b1','s-b','lib1','b1.cbz','','Vol 1.cbz',100,'',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b-b2','s-b','lib1','b2.cbz','','Vol 2.cbz',100,'',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('b-c1','s-c','lib1','c1.cbz','','OneShot Name',100,'',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan');
INSERT INTO series_metadata(series_id,title,updated_at) VALUES
('s-a','Alpha Series','2026-01-01T00:00:00Z');
INSERT INTO book_metadata(book_id,title,updated_at) VALUES
('b-a1','Chapter One','2026-01-01T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}

	device, err := store.CreateKoboDevice(ownerCtx, "Libra", "order-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	on := true
	// Collection puts s-b at position 0, s-a at position 1!
	col, err := store.CreateCollection(ownerCtx, "ColOrder", true, []string{"s-b", "s-a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateCollection(ownerCtx, col.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	// Readlist puts b-a2 at position 0, b-c1 at position 1 (note b-a2 is ALSO in collection -> must appear once at readlist position 0!).
	rl, err := store.CreateReadList(ownerCtx, "ReadOrder", "", true, []string{"b-a2", "b-c1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateReadList(ownerCtx, rl.ID, nil, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}

	ordered, err := store.ListKoboSyncedBooksOrderedForDevice(ownerCtx, device.ID)
	if err != nil {
		t.Fatalf("ListKoboSyncedBooksOrderedForDevice: %v", err)
	}
	gotIDs := make([]string, 0, len(ordered))
	for _, b := range ordered {
		gotIDs = append(gotIDs, b.ID)
	}
	wantIDs := []string{"b-a2", "b-c1", "b-b1", "b-b2", "b-a1"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("ordered Kobo books = %v, want %v", gotIDs, wantIDs)
	}

	// Verify KoboBookDisplayTitleByID metadata priority and deduplication.
	t1, err := store.KoboBookDisplayTitleByID(ctx, "b-a1")
	if err != nil {
		t.Fatalf("KoboBookDisplayTitleByID(b-a1): %v", err)
	}
	if t1.BookTitle != "Chapter One" || t1.SeriesTitle != "Alpha Series" || t1.DisplayTitle != "Alpha Series · Chapter One" {
		t.Fatalf("b-a1 display title = %+v", t1)
	}
	t2, err := store.KoboBookDisplayTitleByID(ctx, "b-b1")
	if err != nil {
		t.Fatalf("KoboBookDisplayTitleByID(b-b1): %v", err)
	}
	if t2.BookTitle != "Vol 1.cbz" || t2.SeriesTitle != "Series B" || t2.DisplayTitle != "Series B · Vol 1.cbz" {
		t.Fatalf("b-b1 display title = %+v", t2)
	}
	t3, err := store.KoboBookDisplayTitleByID(ctx, "b-c1")
	if err != nil {
		t.Fatalf("KoboBookDisplayTitleByID(b-c1): %v", err)
	}
	if t3.DisplayTitle != "OneShot Name" {
		t.Fatalf("b-c1 duplicate series/book title must not repeat: %+v", t3)
	}

	// Verify LatestArchivePasswordUpdatedAt returns zero when empty and non-zero after binding.
	tsEmpty, err := store.LatestArchivePasswordUpdatedAt(ctx)
	if err != nil || !tsEmpty.IsZero() {
		t.Fatalf("LatestArchivePasswordUpdatedAt(empty) = (%v, %v), want zero", tsEmpty, err)
	}
	if err := store.SaveArchivePasswordBinding(ctx, Book{ID: "b-a1", SeriesID: "s-a", LibraryID: "lib1"}, "pw-123"); err != nil {
		t.Fatal(err)
	}
	tsAfter, err := store.LatestArchivePasswordUpdatedAt(ctx)
	if err != nil || tsAfter.IsZero() {
		t.Fatalf("LatestArchivePasswordUpdatedAt(bound) = (%v, %v), want non-zero", tsAfter, err)
	}
}

func TestListKoboSyncedBooksOrderedMultiListNoInterleaveOrCrossPair(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-ordered-multilist.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := t.Context()
	owner, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kobo-multi-owner", Password: t.Name() + "-fixture", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := WithUserScope(ctx, owner.Scope())
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-rl','lib1','s-rl','RL Series','RL Series',4,?,?,'scan'),
('s-c1','lib1','s-c1','Col1 Only','Col1 Only',2,?,?,'scan'),
('s-cs','lib1','s-cs','Col Shared','Col Shared',1,?,?,'scan'),
('s-c2','lib1','s-c2','Col2 Only','Col2 Only',2,?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b-r1a','s-rl','lib1','r1a.cbz','','r1a.cbz',100,'',1,?,?,'scan'),
('b-r1b','s-rl','lib1','r1b.cbz','','r1b.cbz',100,'',2,?,?,'scan'),
('b-rsh','s-rl','lib1','rsh.cbz','','rsh.cbz',100,'',3,?,?,'scan'),
('b-r2b','s-rl','lib1','r2b.cbz','','r2b.cbz',100,'',4,?,?,'scan'),
('b-c1a','s-c1','lib1','c1a.cbz','','c1a.cbz',100,'',1,?,?,'scan'),
('b-c1b','s-c1','lib1','c1b.cbz','','c1b.cbz',100,'',2,?,?,'scan'),
('b-csh','s-cs','lib1','csh.cbz','','csh.cbz',100,'',1,?,?,'scan'),
('b-c2a','s-c2','lib1','c2a.cbz','','c2a.cbz',100,'',1,?,?,'scan'),
('b-c2b','s-c2','lib1','c2b.cbz','','c2b.cbz',100,'',2,?,?,'scan');`,
		now, now, now, now, now, now, now, now,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	device, err := store.CreateKoboDevice(ownerCtx, "LibraMulti", "multi-digest", "")
	if err != nil {
		t.Fatal(err)
	}
	// Insert explicit deterministic IDs for two readlists and two collections:
	// rl_1 = [b-r1a@0, b-r1b@1, b-rsh@2]
	// rl_2 = [b-rsh@0, b-r2b@1]
	// Under old MIN(list_pos)/MIN(list_id), b-rsh got cross-paired to (rl_1, pos=0) and rl_1/rl_2 interleaved.
	// With ROW_NUMBER() OVER (PARTITION BY id ORDER BY priority_rank, list_id, list_pos, id),
	// rl_1 finishes completely [b-r1a, b-r1b, b-rsh], then rl_2 [b-r2b]!
	//
	// col_1 = [s-c1@0, s-cs@1]
	// col_2 = [s-cs@0, s-c2@1]
	// col_1 finishes completely [b-c1a, b-c1b, b-csh], then col_2 [b-c2a, b-c2b]!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES
('rl_1',?,'RL 1','',1,1,?,?),
('rl_2',?,'RL 2','',1,1,?,?);
INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
('rl_1','b-r1a',0),('rl_1','b-r1b',1),('rl_1','b-rsh',2),
('rl_2','b-rsh',0),('rl_2','b-r2b',1);
INSERT INTO collections(id,user_id,name,ordered,kobo_sync,created_at,updated_at) VALUES
('col_1',?,'Col 1',1,1,?,?),
('col_2',?,'Col 2',1,1,?,?);
INSERT INTO collection_series(collection_id,series_id,position) VALUES
('col_1','s-c1',0),('col_1','s-cs',1),
('col_2','s-cs',0),('col_2','s-c2',1);`,
		owner.ID, now, now, owner.ID, now, now,
		owner.ID, now, now, owner.ID, now, now); err != nil {
		t.Fatal(err)
	}

	ordered, err := store.ListKoboSyncedBooksOrderedForDevice(ownerCtx, device.ID)
	if err != nil {
		t.Fatalf("ListKoboSyncedBooksOrderedForDevice: %v", err)
	}
	gotIDs := make([]string, 0, len(ordered))
	for _, b := range ordered {
		gotIDs = append(gotIDs, b.ID)
	}
	wantIDs := []string{
		"b-r1a", "b-r1b", "b-rsh", // rl_1 complete (b-rsh stays at pos=2, not cross-paired to pos=0)
		"b-r2b",                   // rl_2 remaining (no pos=0,0,1,1 interleaving)
		"b-c1a", "b-c1b", "b-csh", // col_1 complete (s-cs stays at pos=1, not cross-paired to pos=0)
		"b-c2a", "b-c2b", // col_2 remaining
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("ordered multi-list Kobo books = %v, want %v", gotIDs, wantIDs)
	}

	// Rev441-P2-1: Mark b-r1a (readlist) and b-c1a (collection) as completed, and b-r1b as in-progress (completed=0).
	// Device has unread_only=0:
	//   - ListKoboSyncedBooksForDevice & ListKoboSyncedBooksOrderedForDevice MUST STILL include completed books!
	//   - ListKoboSyncedUnreadBooksOrderedForDevice pushes unread filter into SQL and skips completed books while keeping in-progress & unread in priority order!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES
(?,'b-r1a','s-rl',1,20,?),
(?,'b-r1b','s-rl',0,5,?),
(?,'b-c1a','s-c1',1,20,?)`,
		owner.ID, now, owner.ID, now, owner.ID, now); err != nil {
		t.Fatal(err)
	}

	allForDevice, err := store.ListKoboSyncedBooksForDevice(ownerCtx, device.ID)
	if err != nil {
		t.Fatalf("ListKoboSyncedBooksForDevice: %v", err)
	}
	if len(allForDevice) != len(wantIDs) {
		t.Fatalf("unread_only=0 ListKoboSyncedBooksForDevice returned %d books, want %d (must keep read books)", len(allForDevice), len(wantIDs))
	}
	orderedAll, err := store.ListKoboSyncedBooksOrderedForDevice(ownerCtx, device.ID)
	if err != nil {
		t.Fatalf("ListKoboSyncedBooksOrderedForDevice(unread_only=0): %v", err)
	}
	if len(orderedAll) != len(wantIDs) {
		t.Fatalf("unread_only=0 ListKoboSyncedBooksOrderedForDevice returned %d books, want %d", len(orderedAll), len(wantIDs))
	}

	unreadOrdered, err := store.ListKoboSyncedUnreadBooksOrderedForDevice(ownerCtx, device.ID)
	if err != nil {
		t.Fatalf("ListKoboSyncedUnreadBooksOrderedForDevice: %v", err)
	}
	gotUnreadIDs := make([]string, 0, len(unreadOrdered))
	for _, b := range unreadOrdered {
		gotUnreadIDs = append(gotUnreadIDs, b.ID)
	}
	wantUnreadIDs := []string{
		"b-r1b", "b-rsh",
		"b-r2b",
		"b-c1b", "b-csh",
		"b-c2a", "b-c2b",
	}
	if !slices.Equal(gotUnreadIDs, wantUnreadIDs) {
		t.Fatalf("ListKoboSyncedUnreadBooksOrderedForDevice = %v, want %v", gotUnreadIDs, wantUnreadIDs)
	}
}

func TestKoboDismissedItemsFilterCountsRestoreAndScopeIsolation(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-dismiss.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()

	for _, lib := range []Library{
		{ID: "lib-vis", Name: "Visible", RootCID: "lib-vis", Enabled: true},
		{ID: "lib-other", Name: "Other", RootCID: "lib-other", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	insertCatalogSeries(t, store, "lib-vis", "ser-1", "Series One", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib-vis", "ser-nsfw", "Adult Series", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib-other", "ser-other", "Other Lib Series", []catalogBookTime{{}})

	if adult, err := store.SeriesByID(ctx, "ser-nsfw"); err != nil {
		t.Fatal(err)
	} else if _, err := store.ApplyScrapedMetadata(ctx, adult, ScrapedMetadata{SubjectID: 901, Title: "Adult Series", IsNSFW: true}); err != nil {
		t.Fatal(err)
	}

	owner, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kobo-dismiss-owner", Password: t.Name() + "-owner",
		AllowedLibraryIDs: []string{"lib-vis"}, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kobo-dismiss-other", Password: t.Name() + "-other",
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := WithUserScope(ctx, owner.Scope())
	otherCtx := WithUserScope(ctx, other.Scope())

	devA, err := store.CreateKoboDevice(ownerCtx, "Kobo A", "hash-dismiss-a", "hash-a")
	if err != nil {
		t.Fatal(err)
	}
	devB, err := store.CreateKoboDevice(ownerCtx, "Kobo B", "hash-dismiss-b", "hash-b")
	if err != nil {
		t.Fatal(err)
	}

	on := true
	if _, err := store.CreateCollection(ownerCtx, "Synced Col", true, []string{"ser-1", "ser-nsfw"}, &on); err != nil {
		t.Fatal(err)
	}
	up1, err := store.CreateKoboUpload(ownerCtx, KoboUpload{
		Filename: "novel.epub", Title: "My Novel", FilePath: "novel.epub", SizeBytes: 128,
	})
	if err != nil {
		t.Fatal(err)
	}
	upOrphan, err := store.CreateKoboUpload(ownerCtx, KoboUpload{
		Filename: "gone.epub", Title: "Gone Novel", FilePath: "gone.epub", SizeBytes: 64,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Foreign user cannot dismiss, count, list, or restore owner's device.
	if _, err := store.DismissKoboDeviceItems(otherCtx, devA.ID, []KoboDismissedItemRef{{ItemType: "comic", ItemID: "ser-1-book-a"}}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign DismissKoboDeviceItems = %v, want ErrNoRows", err)
	}
	if _, err := store.KoboDeviceDismissedCounts(otherCtx, owner.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign KoboDeviceDismissedCounts = %v, want ErrNoRows", err)
	}
	if _, err := store.ListKoboDeviceDismissedItems(otherCtx, owner.ID, devA.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign ListKoboDeviceDismissedItems = %v, want ErrNoRows", err)
	}
	if _, err := store.RestoreKoboDeviceDismissedItems(otherCtx, devA.ID, true, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign RestoreKoboDeviceDismissedItems = %v, want ErrNoRows", err)
	}

	// Record initial entitlements (is_removed=0) to verify weak-network restore flipping.
	if err := store.CommitKoboSync(ownerCtx, devA.ID, devA.SyncPointJSON, `{"cursor":"c1"}`, 100, []KoboEntitlement{
		{DeviceID: devA.ID, ItemType: "comic", ItemID: "ser-1-book-a", Revision: "rev1"},
		{DeviceID: devA.ID, ItemType: "comic", ItemID: "ser-1-book-b", Revision: "rev1"},
		{DeviceID: devA.ID, ItemType: "upload", ItemID: up1.ID, Revision: "rev1"},
	}, false); err != nil {
		t.Fatal(err)
	}

	// Dismiss book-a, nsfw book, unauthorized-library book, up1, upOrphan, and a nonexistent orphan book on devA.
	written, err := store.DismissKoboDeviceItems(ownerCtx, devA.ID, []KoboDismissedItemRef{
		{ItemType: "comic", ItemID: "ser-1-book-a"},
		{ItemType: "comic", ItemID: "ser-nsfw-book-a"},
		{ItemType: "comic", ItemID: "ser-other-book-a"},
		{ItemType: "comic", ItemID: "deleted-orphan-book"},
		{ItemType: "upload", ItemID: up1.ID},
		{ItemType: "upload", ItemID: upOrphan.ID},
	})
	if err != nil || written != 6 {
		t.Fatalf("DismissKoboDeviceItems = (%d, %v), want (6, nil)", written, err)
	}
	// Duplicate dismiss must be idempotent: keep original dismissed_at and return written == 0.
	if _, err := store.DB().ExecContext(ctx, `
UPDATE kobo_device_dismissed_items SET dismissed_at=12345
WHERE device_id=? AND item_type='comic' AND item_id='ser-1-book-a'`, devA.ID); err != nil {
		t.Fatal(err)
	}
	dupWritten, err := store.DismissKoboDeviceItems(ownerCtx, devA.ID, []KoboDismissedItemRef{
		{ItemType: "comic", ItemID: "ser-1-book-a"},
		{ItemType: "upload", ItemID: up1.ID},
	})
	if err != nil || dupWritten != 0 {
		t.Fatalf("duplicate DismissKoboDeviceItems = (%d, %v), want (0, nil)", dupWritten, err)
	}
	var keptTS int64
	if err := store.DB().QueryRowContext(ctx, `
SELECT dismissed_at FROM kobo_device_dismissed_items
WHERE device_id=? AND item_type='comic' AND item_id='ser-1-book-a'`, devA.ID).Scan(&keptTS); err != nil || keptTS != 12345 {
		t.Fatalf("duplicate DismissKoboDeviceItems mutated dismissed_at = %d (err=%v), want 12345", keptTS, err)
	}
	// Soft-delete upOrphan so it becomes an orphan upload row.
	if err := store.SoftDeleteKoboUpload(ownerCtx, upOrphan.ID); err != nil {
		t.Fatal(err)
	}

	// Device A sync lists & unread sliding window must skip ser-1-book-a and up1; Device B must stay unaffected.
	booksA, err := store.ListKoboSyncedBooksForDevice(ownerCtx, devA.ID)
	if err != nil || len(booksA) != 1 || booksA[0].ID != "ser-1-book-b" {
		t.Fatalf("devA ListKoboSyncedBooksForDevice = %+v (err=%v), want [ser-1-book-b]", booksA, err)
	}
	unreadA, err := store.ListKoboSyncedUnreadBooksOrderedForDevice(ownerCtx, devA.ID)
	if err != nil || len(unreadA) != 1 || unreadA[0].ID != "ser-1-book-b" {
		t.Fatalf("devA ListKoboSyncedUnreadBooksOrderedForDevice = %+v (err=%v), want [ser-1-book-b]", unreadA, err)
	}
	if _, err := store.KoboSyncedBookForDevice(ownerCtx, devA.ID, "ser-1-book-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("devA KoboSyncedBookForDevice(dismissed) = %v, want ErrNoRows", err)
	}
	uploadsA, err := store.ListKoboUploadsForDevice(ownerCtx, devA.ID)
	if err != nil || len(uploadsA) != 0 {
		t.Fatalf("devA ListKoboUploadsForDevice = %+v (err=%v), want []", uploadsA, err)
	}

	booksB, err := store.ListKoboSyncedBooksForDevice(ownerCtx, devB.ID)
	if err != nil || len(booksB) != 2 {
		t.Fatalf("devB ListKoboSyncedBooksForDevice = %d (err=%v), want 2", len(booksB), err)
	}
	uploadsB, err := store.ListKoboUploadsForDevice(ownerCtx, devB.ID)
	if err != nil || len(uploadsB) != 1 || uploadsB[0].ID != up1.ID {
		t.Fatalf("devB ListKoboUploadsForDevice = %+v (err=%v), want [%s]", uploadsB, err, up1.ID)
	}

	// Counts & List must only show the 2 effective visible items (ser-1-book-a + up1), filtering orphans, unauthorized lib, and NSFW (show_nsfw=0).
	counts, err := store.KoboDeviceDismissedCounts(ownerCtx, owner.ID)
	if err != nil || counts[devA.ID] != 2 || counts[devB.ID] != 0 {
		t.Fatalf("KoboDeviceDismissedCounts = %+v (err=%v), want devA=2 devB=0", counts, err)
	}
	listA, err := store.ListKoboDeviceDismissedItems(ownerCtx, owner.ID, devA.ID)
	if err != nil || len(listA) != 2 {
		t.Fatalf("ListKoboDeviceDismissedItems = %+v (err=%v), want 2 items", listA, err)
	}
	// Turning show_nsfw=1 surfaces ser-nsfw-book-a (still hides lib-other & orphans).
	if _, err := store.SetUserShowNSFW(ctx, owner.ID, true); err != nil {
		t.Fatal(err)
	}
	nsfwScope := owner.Scope()
	nsfwScope.ShowNSFW = true
	ownerNSFWCtx := WithUserScope(ctx, nsfwScope)
	countsNSFW, err := store.KoboDeviceDismissedCounts(ownerNSFWCtx, owner.ID)
	if err != nil || countsNSFW[devA.ID] != 3 {
		t.Fatalf("KoboDeviceDismissedCounts(show_nsfw=1) = %+v (err=%v), want devA=3", countsNSFW, err)
	}
	// Switch back to show_nsfw=0 before single restore test.
	if _, err := store.SetUserShowNSFW(ctx, owner.ID, false); err != nil {
		t.Fatal(err)
	}

	// Weak-network single restore: deletes dismissed row AND flips kobo_device_entitlements.is_removed 0 -> 1.
	restored, err := store.RestoreKoboDeviceDismissedItems(ownerCtx, devA.ID, false, []KoboDismissedItemRef{
		{ItemType: "comic", ItemID: "ser-1-book-a"},
		{ItemType: "comic", ItemID: "deleted-orphan-book"},
	})
	if err != nil || restored != 1 {
		t.Fatalf("single RestoreKoboDeviceDismissedItems = (%d, %v), want (1, nil)", restored, err)
	}
	ents, err := store.ListKoboEntitlements(ownerCtx, devA.ID)
	if err != nil {
		t.Fatal(err)
	}
	entRemoved := map[string]bool{}
	for _, e := range ents {
		entRemoved[e.ItemType+":"+e.ItemID] = e.IsRemoved
	}
	if !entRemoved["comic:ser-1-book-a"] {
		t.Fatalf("expected weak-network restore to flip comic:ser-1-book-a is_removed=true, got %+v", entRemoved)
	}
	if entRemoved["upload:"+up1.ID] {
		t.Fatalf("untouched upload entitlement must stay is_removed=false, got %+v", entRemoved)
	}

	// Restore all (with show_nsfw=0): restores remaining visible upload (1) and cleans deleted orphans, flipping upload entitlement is_removed=true.
	restoredAll, err := store.RestoreKoboDeviceDismissedItems(ownerCtx, devA.ID, true, nil)
	if err != nil || restoredAll != 1 {
		t.Fatalf("all RestoreKoboDeviceDismissedItems = (%d, %v), want (1, nil)", restoredAll, err)
	}
	ents, err = store.ListKoboEntitlements(ownerCtx, devA.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.ItemType == "upload" && e.ItemID == up1.ID && !e.IsRemoved {
			t.Fatalf("expected restore-all to flip upload:%s is_removed=true", up1.ID)
		}
	}
	countsAfter, err := store.KoboDeviceDismissedCounts(ownerCtx, owner.ID)
	if err != nil || countsAfter[devA.ID] != 0 {
		t.Fatalf("KoboDeviceDismissedCounts after restore-all = %+v (err=%v), want 0", countsAfter, err)
	}
	// Re-dismissing a restored item must count as a fresh write (written == 1).
	reWritten, err := store.DismissKoboDeviceItems(ownerCtx, devA.ID, []KoboDismissedItemRef{
		{ItemType: "comic", ItemID: "ser-1-book-a"},
	})
	if err != nil || reWritten != 1 {
		t.Fatalf("re-dismiss after restore = (%d, %v), want (1, nil)", reWritten, err)
	}
}

func TestKoboDismissedAutoUnblockListsAndPreserveExisting(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-unblock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "admin-unblock", t.Name()+"-admin"); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib1", "s1", "Series 1", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib1", "s2", "Series 2", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib1", "s3", "Series 3", []catalogBookTime{{}})

	devA, err := store.CreateKoboDevice(ctx, "Dev A", "hash-unblock-a", "unb-a")
	if err != nil {
		t.Fatal(err)
	}
	devB, err := store.CreateKoboDevice(ctx, "Dev B", "hash-unblock-b", "unb-b")
	if err != nil {
		t.Fatal(err)
	}

	on := true
	col, err := store.CreateCollection(ctx, "Main Sync", true, []string{"s1", "s2"}, &on)
	if err != nil || !col.KoboSync {
		t.Fatalf("CreateCollection(koboSync=true): %+v, %v", col, err)
	}
	// Seed active entitlements on BOTH devices.
	for _, dev := range []KoboDevice{devA, devB} {
		if err := store.CommitKoboSync(ctx, dev.ID, dev.SyncPointJSON, `{"cursor":"c1"}`, 100, []KoboEntitlement{
			{DeviceID: dev.ID, ItemType: "comic", ItemID: "s1-book-a", Revision: "r1"},
			{DeviceID: dev.ID, ItemType: "comic", ItemID: "s1-book-b", Revision: "r1"},
			{DeviceID: dev.ID, ItemType: "comic", ItemID: "s2-book-a", Revision: "r1"},
		}, false); err != nil {
			t.Fatal(err)
		}
	}

	// Dismiss s1-book-a ONLY on devA.
	if _, err := store.DismissKoboDeviceItems(ctx, devA.ID, []KoboDismissedItemRef{{ItemType: "comic", ItemID: "s1-book-a"}}); err != nil {
		t.Fatal(err)
	}

	// 1. Removing s2 from col (while keeping s1) MUST NOT unblock s1-book-a!
	onlyS1 := []string{"s1"}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, &onlyS1); err != nil {
		t.Fatal(err)
	}
	counts, err := store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID)
	if err != nil || counts[devA.ID] != 1 {
		t.Fatalf("removing unrelated s2 must preserve s1-book-a dismissal, got counts=%+v err=%v", counts, err)
	}

	// 2. Adding s3 to col MUST NOT unblock existing s1-book-a!
	s1AndS3 := []string{"s1", "s3"}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, &s1AndS3); err != nil {
		t.Fatal(err)
	}
	counts, err = store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID)
	if err != nil || counts[devA.ID] != 1 {
		t.Fatalf("adding unrelated s3 must preserve s1-book-a dismissal, got counts=%+v err=%v", counts, err)
	}

	// 3. Removing s1 then re-adding s1 MUST auto-unblock s1-book-a AND flip is_removed=1 ONLY on devA (not devB!).
	onlyS3 := []string{"s3"}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, &onlyS3); err != nil {
		t.Fatal(err)
	}
	readdS1 := []string{"s3", "s1"}
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, &readdS1); err != nil {
		t.Fatal(err)
	}
	counts, err = store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID)
	if err != nil || counts[devA.ID] != 0 {
		t.Fatalf("re-adding s1 must auto-unblock s1-book-a, got counts=%+v err=%v", counts, err)
	}
	entsA, _ := store.ListKoboEntitlements(ctx, devA.ID)
	entsB, _ := store.ListKoboEntitlements(ctx, devB.ID)
	for _, e := range entsA {
		if e.ItemID == "s1-book-a" && !e.IsRemoved {
			t.Fatalf("devA entitlement for auto-unblocked s1-book-a must flip is_removed=true")
		}
	}
	for _, e := range entsB {
		if e.ItemID == "s1-book-a" && e.IsRemoved {
			t.Fatalf("devB (never dismissed) entitlement must remain is_removed=false")
		}
	}

	// 4. Toggling another collection kobo_sync 0 -> 1 unblocks all its series books.
	col2, err := store.CreateCollection(ctx, "Second Col", false, []string{"s2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DismissKoboDeviceItems(ctx, devA.ID, []KoboDismissedItemRef{{ItemType: "comic", ItemID: "s2-book-a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateCollection(ctx, col2.ID, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	counts, err = store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID)
	if err != nil || counts[devA.ID] != 0 {
		t.Fatalf("toggling col2 kobo_sync 0->1 must unblock s2-book-a, got counts=%+v err=%v", counts, err)
	}

	// 5. ReadList AppendBooksToReadLists: already-present book stays dismissed, newly appended book is unblocked.
	rl, err := store.CreateReadList(ctx, "Sync RL", "", true, []string{"s1-book-a"}, &on)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DismissKoboDeviceItems(ctx, devA.ID, []KoboDismissedItemRef{
		{ItemType: "comic", ItemID: "s1-book-a"},
		{ItemType: "comic", ItemID: "s1-book-b"},
	}); err != nil {
		t.Fatal(err)
	}
	appended, err := store.AppendBooksToReadLists(ctx, []string{rl.ID}, []string{"s1-book-a", "s1-book-b"})
	if err != nil || len(appended) != 1 || appended[0].AddedCount != 1 || appended[0].SkippedCount != 1 {
		t.Fatalf("AppendBooksToReadLists = %+v (err=%v)", appended, err)
	}
	listAfterAppend, err := store.ListKoboDeviceDismissedItems(ctx, PrimaryAdminUserID, devA.ID)
	if err != nil || len(listAfterAppend) != 1 || listAfterAppend[0].ItemID != "s1-book-a" {
		t.Fatalf("AppendBooksToReadLists must only unblock newly added s1-book-b, got dismissed=%+v err=%v", listAfterAppend, err)
	}

	// 6. ReadList kobo_sync 0 -> 1 unblocks its books.
	rl2, err := store.CreateReadList(ctx, "Off RL", "", true, []string{"s1-book-a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateReadList(ctx, rl2.ID, nil, nil, nil, nil, &on); err != nil {
		t.Fatal(err)
	}
	counts, err = store.KoboDeviceDismissedCounts(ctx, PrimaryAdminUserID)
	if err != nil || counts[devA.ID] != 0 {
		t.Fatalf("toggling rl2 kobo_sync 0->1 must unblock s1-book-a, got counts=%+v err=%v", counts, err)
	}
}

func TestKoboDismissedUnionMigrationScopedAndWriteback(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-union-dismiss.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "admin-union", t.Name()+"-admin"); err != nil {
		t.Fatal(err)
	}

	for _, lib := range []Library{
		{ID: "phys-a", Name: "Phys A", RootCID: "phys-a", Enabled: true},
		{ID: "phys-b", Name: "Phys B", RootCID: "phys-b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	insertCatalogSeries(t, store, "phys-a", "sa-work", "Shared Work", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "phys-a", "sa-other", "Other Work", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "phys-b", "sb-work", "Shared Work", []catalogBookTime{{}})
	if _, err := store.DB().ExecContext(ctx, `
UPDATE series SET relative_path='RootA/shared-work' WHERE id='sa-work';
UPDATE series SET relative_path='RootA/other-work' WHERE id='sa-other';
UPDATE series SET relative_path='RootB/shared-work' WHERE id='sb-work';
UPDATE books SET name='Vol 01.cbz' WHERE id IN ('sa-work-book-a','sb-work-book-a');
UPDATE books SET name='Vol 02.cbz' WHERE id='sa-work-book-b';`); err != nil {
		t.Fatal(err)
	}

	dev, err := store.CreateKoboDevice(ctx, "Union Kobo", "hash-union-kobo", "uni-k")
	if err != nil {
		t.Fatal(err)
	}

	// Dismiss physical duplicates at different timestamps (sb newer than sa) before union creation.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at) VALUES
(?,'comic','sa-work-book-a',1000),
(?,'comic','sb-work-book-a',2500)`, dev.ID, dev.ID); err != nil {
		t.Fatal(err)
	}

	// 1. Full union creation/refresh migrates physical dismissed rows to union_book_id keeping newer timestamp and cleaning source rows.
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Kobo Lib", true, []string{"phys-a", "phys-b"})
	if err != nil {
		t.Fatal(err)
	}
	var uBook1, uBook2 string
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='sa-work-book-a'`).Scan(&uBook1); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='sa-work-book-b'`).Scan(&uBook2); err != nil {
		t.Fatal(err)
	}
	dismissedMap := func() map[string]int64 {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, `SELECT item_id, dismissed_at FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic'`, dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]int64{}
		for rows.Next() {
			var id string
			var ts int64
			if err := rows.Scan(&id, &ts); err != nil {
				t.Fatal(err)
			}
			out[id] = ts
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := dismissedMap()
	if len(got) != 1 || got[uBook1] != 2500 {
		t.Fatalf("after CreateUnionLibrary dismissed = %+v, want {%s: 2500}", got, uBook1)
	}

	// 2. Scoped refresh (RefreshUnionSeriesKeys) also migrates physical dismissed rows to union_book_id.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at) VALUES(?,'comic','sa-work-book-b',3000)`, dev.ID); err != nil {
		t.Fatal(err)
	}
	scopedRes, err := store.RefreshUnionSeriesKeys(ctx, unionLib.ID, []string{"shared-work"})
	if err != nil {
		t.Fatal(err)
	}
	if scopedRes.FellBackToFull {
		t.Fatalf("expected PK-driven scoped refresh, but FellBackToFull=true")
	}
	got = dismissedMap()
	if len(got) != 2 || got[uBook1] != 2500 || got[uBook2] != 3000 {
		t.Fatalf("after RefreshUnionSeriesKeys dismissed = %+v, want {%s: 2500, %s: 3000}", got, uBook1, uBook2)
	}

	// 3. Removing layer phys-a from union (departing layer):
	//    - uBook1 survives on phys-b -> writes back to sa-work-book-a AND retains uBook1!
	//    - uBook2 had only phys-a -> deleted from union, writes back to sa-work-book-b and cleans obsolete uBook2!
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"phys-b"}); err != nil {
		t.Fatal(err)
	}
	got = dismissedMap()
	if got["sa-work-book-a"] != 2500 || got["sa-work-book-b"] != 3000 || got[uBook1] != 2500 {
		t.Fatalf("after removing phys-a dismissed = %+v, want sa-work-book-a=2500 sa-work-book-b=3000 %s=2500", got, uBook1)
	}
	if _, stale := got[uBook2]; stale {
		t.Fatalf("deleted union book %s must not retain stale dismissed row: %+v", uBook2, got)
	}

	// 4. Dissolving the union library (DeleteLibrary) writes remaining uBook1 back to sb-work-book-a and cleans uBook1.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	got = dismissedMap()
	if len(got) != 3 || got["sa-work-book-a"] != 2500 || got["sa-work-book-b"] != 3000 || got["sb-work-book-a"] != 2500 {
		t.Fatalf("after DeleteLibrary(union) dismissed = %+v, want physical books preserved and union row removed", got)
	}
}

func TestResolveKoboDeletableComicBypassesSoftHidesAndEnforcesFailClosed(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "kobo-resolve-del.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "owner", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib-disabled", Name: "Disabled", RootCID: "r-dis", Enabled: false},
		{ID: "lib-hidden", Name: "Hidden", RootCID: "r-hid", Enabled: true},
		{ID: "lib-nsfw", Name: "NSFW", RootCID: "r-nsfw", Enabled: true},
		{ID: "lib-unauth", Name: "Unauth", RootCID: "r-unauth", Enabled: true},
		{ID: "lib-phys-m", Name: "PhysMember", RootCID: "r-pm", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	insertCatalogSeries(t, store, "lib-disabled", "s-dis", "Disabled Work", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib-hidden", "s-hid", "Hidden Work", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib-nsfw", "s-nsfw", "Adult Work", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib-unauth", "s-unauth", "Secret Work", []catalogBookTime{{}})
	insertCatalogSeries(t, store, "lib-phys-m", "s-pm", "Union Work", []catalogBookTime{{}})
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('s-nsfw',1,'2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	// Create union library over lib-phys-m, then disable the union library to verify
	// union mapping does not require union.enabled=1.
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionDel", true, []string{"lib-phys-m"})
	if err != nil {
		t.Fatal(err)
	}
	var unionBookID string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT union_book_id FROM union_book_sources WHERE source_book_id='s-pm-book-a'`,
	).Scan(&unionBookID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id=?`, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	reader, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "reader",
		Password:          "ReaderPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-disabled", "lib-hidden", "lib-nsfw", unionLib.ID},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetUserHiddenLibraries(ctx, reader.ID, []string{"lib-hidden"}); err != nil {
		t.Fatal(err)
	}
	// Reload reader with show_nsfw=false (allow_nsfw=true) and hidden library.
	readerReloaded, err := store.UserByID(ctx, reader.ID)
	if err != nil {
		t.Fatal(err)
	}
	readerScope := readerReloaded.Scope()
	readerScope.ShowNSFW = false
	readerCtx := WithUserScope(ctx, readerScope)

	dev, err := store.CreateKoboDevice(readerCtx, "Reader Kobo", "hash-reader-del", "rd...")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Disabled library, personal HiddenLibraries, and ShowNSFW=false (with AllowNSFW=true) all resolve.
	for _, bookID := range []string{"s-dis-book-a", "s-hid-book-a", "s-nsfw-book-a"} {
		gotID, err := store.ResolveKoboDeletableComic(readerCtx, dev.ID, bookID)
		if err != nil || gotID != bookID {
			t.Fatalf("ResolveKoboDeletableComic(%s) = (%q, %v), want (%q, nil)", bookID, gotID, err, bookID)
		}
	}

	// 2. Physical member source_book_id maps to union_book_id even while union library is disabled=0.
	gotUnion, err := store.ResolveKoboDeletableComic(readerCtx, dev.ID, "s-pm-book-a")
	if err != nil || gotUnion != unionBookID {
		t.Fatalf("ResolveKoboDeletableComic(physical member) = (%q, %v), want (%q, nil)", gotUnion, err, unionBookID)
	}

	// 3. Unauthorized library without entitlement fails closed (sql.ErrNoRows).
	if gotID, err := store.ResolveKoboDeletableComic(readerCtx, dev.ID, "s-unauth-book-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unauthorized comic without entitlement = (%q, %v), want ErrNoRows", gotID, err)
	}

	// 4. NSFW comic for user with AllowNSFW=false without entitlement fails closed (sql.ErrNoRows).
	noNSFWScope := readerScope
	noNSFWScope.AllowNSFW = false
	noNSFWCtx := WithUserScope(ctx, noNSFWScope)
	if gotID, err := store.ResolveKoboDeletableComic(noNSFWCtx, dev.ID, "s-nsfw-book-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("NSFW comic for AllowNSFW=false without entitlement = (%q, %v), want ErrNoRows", gotID, err)
	}

	// 5. Once previously entitled on this device, both unauthorized library and AllowNSFW=false resolve cleanly!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO kobo_device_entitlements(device_id,item_type,item_id,revision,is_removed,updated_at) VALUES
(?,'comic','s-unauth-book-a','h1',0,100),
(?,'comic','s-nsfw-book-a','h2',1,100)`, dev.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if gotID, err := store.ResolveKoboDeletableComic(readerCtx, dev.ID, "s-unauth-book-a"); err != nil || gotID != "s-unauth-book-a" {
		t.Fatalf("entitled unauthorized comic = (%q, %v), want s-unauth-book-a", gotID, err)
	}
	if gotID, err := store.ResolveKoboDeletableComic(noNSFWCtx, dev.ID, "s-nsfw-book-a"); err != nil || gotID != "s-nsfw-book-a" {
		t.Fatalf("entitled NSFW comic with AllowNSFW=false = (%q, %v), want s-nsfw-book-a", gotID, err)
	}

	// 6. Cross-user deviceID fails closed (sql.ErrNoRows).
	ownerCtx := WithUserScope(ctx, User{ID: PrimaryAdminUserID, Role: RoleAdmin, AllLibraries: true, AllowNSFW: true}.Scope())
	if gotID, err := store.ResolveKoboDeletableComic(ownerCtx, dev.ID, "s-dis-book-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-user deviceID = (%q, %v), want ErrNoRows", gotID, err)
	}
}
