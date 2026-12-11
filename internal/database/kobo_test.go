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
