package database

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func seedPageFavBook(
	t *testing.T,
	store *Store,
	libID, seriesID, seriesName, bookID, fileName string,
	size int64,
	sha1Hex string,
	numberSort float64,
	pageCount int,
) (seriesPub, bookPub string) {
	t.Helper()
	ctx := t.Context()
	now := "2026-12-28T01:00:00Z"
	seriesPub = id.NewTSID()
	bookPub = id.NewTSID()
	if _, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series(id, short_id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,?)`,
		seriesID, seriesPub, libID, "cid_"+seriesID, seriesName, seriesName, now, now, "scan-1"); err != nil {
		t.Fatalf("seed series %s: %v", seriesID, err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id, short_id, series_id, library_id, file_id, parent_cid, name, size, sha1, pick_code, number_sort, created_at, updated_at, seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,'',?,?,?,?)`,
		bookID, bookPub, seriesID, libID, libID+"/"+seriesID+"/"+fileName, "cid_"+seriesID, fileName, size, sha1Hex, numberSort, now, now, "scan-1"); err != nil {
		t.Fatalf("seed book %s: %v", bookID, err)
	}
	if pageCount > 0 {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id, version, page_count, index_json, created_at, updated_at)
VALUES(?, 'v1', ?, '[]', ?, ?)
ON CONFLICT(book_id) DO UPDATE SET page_count=excluded.page_count, updated_at=excluded.updated_at`, bookID, pageCount, now, now); err != nil {
			t.Fatalf("seed zip_indexes %s: %v", bookID, err)
		}
	}
	return seriesPub, bookPub
}

func TestPageFavoritesCRUDIsolationAndNSFW(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "pf-crud.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Main", ProviderType: ProviderLocal, RootCID: "local:lib1", RootPath: "/tmp/lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ser1Pub, book1Pub := seedPageFavBook(t, store, "lib1", "ser1", "Frieren_100%Special", "book1", "vol01.cbz", 1024, "aaa1", 1, 20)
	seedPageFavBook(t, store, "lib1", "ser2", "AdultSeries", "book2", "r18_01.cbz", 2048, "bbb2", 1, 20)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, title, is_nsfw, updated_at) VALUES('ser2', 'AdultSeries', 1, '2026-12-28T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	// Create full-page favorite + idempotency check.
	f1, created, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID:           "userA",
		BookID:           "book1",
		SeriesID:         "ser1",
		PageNumber:       5,
		CropX:            0,
		CropY:            0,
		CropW:            1,
		CropH:            1,
		SeriesTitle:      "Frieren_100%Special",
		BookTitle:        "Vol 01",
		BookNumberLabel:  "1",
		OriginalFileName: "vol01.cbz",
		ContentSHA256:    "sha_a",
		ImageRelPath:     "originals/sh/sha_a.jpg",
		ThumbRelPath:     "thumbs/sh/sha_a.jpg",
		MimeType:         "image/jpeg",
		Width:            1200,
		Height:           1800,
		ByteSize:         5000,
		CreatedAt:        time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC),
	})
	if err != nil || !created || len(f1.ID) != 13 {
		t.Fatalf("CreatePageFavorite #1 = (%+v, created=%v, err=%v)", f1, created, err)
	}
	f1Dup, createdDup, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID:        "userA",
		BookID:        "book1",
		SeriesID:      "ser1",
		PageNumber:    5,
		CropX:         0,
		CropY:         0,
		CropW:         1,
		CropH:         1,
		ContentSHA256: "sha_a",
		ImageRelPath:  "originals/sh/sha_a.jpg",
		ThumbRelPath:  "thumbs/sh/sha_a.jpg",
		MimeType:      "image/jpeg",
	})
	if err != nil || createdDup || f1Dup.ID != f1.ID {
		t.Fatalf("CreatePageFavorite dup = (%+v, created=%v, err=%v), want existing %s", f1Dup, createdDup, err, f1.ID)
	}

	// NSFW favorite for userA + shared content_sha256 favorite for userB.
	fNSFW, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID:        "userA",
		BookID:        "book2",
		SeriesID:      "ser2",
		PageNumber:    3,
		CropW:         1,
		CropH:         1,
		SeriesTitle:   "AdultSeries",
		BookTitle:     "R18 Vol 01",
		IsNSFW:        true,
		ContentSHA256: "sha_nsfw",
		ImageRelPath:  "originals/sn/sha_nsfw.jpg",
		ThumbRelPath:  "thumbs/sn/sha_nsfw.jpg",
		MimeType:      "image/jpeg",
		CreatedAt:     time.Date(2026, 12, 28, 1, 1, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	fB, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID:        "userB",
		BookID:        "book1",
		SeriesID:      "ser1",
		PageNumber:    5,
		CropW:         1,
		CropH:         1,
		SeriesTitle:   "Frieren_100%Special",
		BookTitle:     "Vol 01",
		ContentSHA256: "sha_a",
		ImageRelPath:  "originals/sh/sha_a.jpg",
		ThumbRelPath:  "thumbs/sh/sha_a.jpg",
		MimeType:      "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}

	// User isolation: userB cannot Get or Delete userA's favorite.
	if _, err := store.GetPageFavoriteByID(ctx, "userB", f1.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("userB GetPageFavoriteByID(userA) = %v, want sql.ErrNoRows", err)
	}
	if deleted, _, _, err := store.DeletePageFavoriteByID(ctx, "userB", f1.ID); err != nil || deleted {
		t.Fatalf("userB DeletePageFavoriteByID(userA) = (%v, %v), want false", deleted, err)
	}

	// NSFW filter: userA with ShowNSFW=false hides fNSFW; with ShowNSFW=true sees both.
	ctxAHide := WithUserScope(ctx, UserScope{UserID: "userA", AllLibraries: true, AllowNSFW: true, ShowNSFW: false})
	items, total, err := store.ListPageFavorites(ctxAHide, PageFavoriteQuery{Size: 48})
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != f1.ID {
		t.Fatalf("ListPageFavorites(!ShowNSFW) = (%d, total=%d, err=%v), want 1 (%s)", len(items), total, err, f1.ID)
	}
	if !items[0].SourceAvailable || items[0].BookPublicID != book1Pub || items[0].SeriesPublicID != ser1Pub {
		t.Fatalf("unexpected live enrichment: %+v (want book=%s series=%s)", items[0], book1Pub, ser1Pub)
	}

	ctxAShow := WithUserScope(ctx, UserScope{UserID: "userA", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	itemsShow, totalShow, err := store.ListPageFavorites(ctxAShow, PageFavoriteQuery{Size: 48})
	if err != nil || totalShow != 2 || len(itemsShow) != 2 || itemsShow[0].ID != fNSFW.ID {
		t.Fatalf("ListPageFavorites(ShowNSFW) = (%d, total=%d, err=%v), want 2 with newest %s first", len(itemsShow), totalShow, err, fNSFW.ID)
	}

	// Search with SQL LIKE wildcards must match literally (no wildcard match on "100%").
	searchItems, searchTotal, err := store.ListPageFavorites(ctxAShow, PageFavoriteQuery{Search: "100%Special"})
	if err != nil || searchTotal != 1 || len(searchItems) != 1 || searchItems[0].ID != f1.ID {
		t.Fatalf("LIKE escaped search = (%d, total=%d, err=%v), want 1", len(searchItems), searchTotal, err)
	}
	// Public short_id seriesId filter.
	serItems, serTotal, err := store.ListPageFavorites(ctxAShow, PageFavoriteQuery{SeriesID: ser1Pub})
	if err != nil || serTotal != 1 || len(serItems) != 1 || serItems[0].ID != f1.ID {
		t.Fatalf("seriesId public short_id filter = (%d, total=%d, err=%v), want 1", len(serItems), serTotal, err)
	}

	// Refcount fail-closed: deleting userA's f1 keeps shared sha_a asset alive while userB still holds fB.
	delA, orphanImgA, orphanThumbA, err := store.DeletePageFavoriteByID(ctx, "userA", f1.ID)
	if err != nil || !delA || orphanImgA != "" || orphanThumbA != "" {
		t.Fatalf("Delete(userA shared) = (%v, %q, %q, %v), want empty orphans", delA, orphanImgA, orphanThumbA, err)
	}
	// Deleting userB's fB drops global refcount to 0 -> returns both orphan paths.
	delB, orphanImgB, orphanThumbB, err := store.DeletePageFavoriteByBookPage(ctx, "userB", "book1", 5, [4]float64{0, 0, 1, 1})
	if err != nil || !delB || orphanImgB != fB.ImageRelPath || orphanThumbB != fB.ThumbRelPath {
		t.Fatalf("Delete(userB last ref) = (%v, %q, %q, %v), want (%q, %q)", delB, orphanImgB, orphanThumbB, err, fB.ImageRelPath, fB.ThumbRelPath)
	}
}

func TestPageFavoritesDetachSurvivesDeletionAndAutoReassociates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "pf-reassoc.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-old", Name: "Old", ProviderType: ProviderLocal, RootCID: "local:old", RootPath: "/tmp/old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedPageFavBook(t, store, "lib-old", "s-fp", "FPSeries", "b-fp", "fp_vol1.cbz", 9999, "deadbeef01", 1, 20)
	seedPageFavBook(t, store, "lib-old", "s-bgm", "OldBgmName", "b-bgm", "old_scan_v2.cbz", 8888, "oldsha2", 2, 30)
	seedPageFavBook(t, store, "lib-old", "s-ext", "OldExtName", "b-ext", "ext_v3.cbz", 7777, "oldsha3", 3, 25)
	seedPageFavBook(t, store, "lib-old", "s-short", "ShortPageSeries", "b-short", "short_v1.cbz", 6666, "oldsha4", 1, 40)

	favFP, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u1", BookID: "b-fp", SeriesID: "s-fp", PageNumber: 7, CropW: 1, CropH: 1,
		SeriesTitle: "FPSeries", BookTitle: "Vol 1", BookNumberLabel: "1", OriginalFileName: "fp_vol1.cbz",
		BookContentFingerprint: "sha1:deadbeef01:size:9999",
		ContentSHA256:          "c1", ImageRelPath: "originals/c1/c1.jpg", ThumbRelPath: "thumbs/c1/c1.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	favBGM, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u1", BookID: "b-bgm", SeriesID: "s-bgm", PageNumber: 12, CropW: 1, CropH: 1,
		SeriesTitle: "OldBgmName", BookTitle: "Vol 2", BookNumberLabel: "2", BgmSubjectID: 54321,
		OriginalFileName: "old_scan_v2.cbz", BookContentFingerprint: "sha1:oldsha2:size:8888",
		ContentSHA256: "c2", ImageRelPath: "originals/c2/c2.jpg", ThumbRelPath: "thumbs/c2/c2.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	favExt, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u1", BookID: "b-ext", SeriesID: "s-ext", PageNumber: 10, CropW: 1, CropH: 1,
		SeriesTitle: "OldExtName", BookTitle: "Vol 3", BookNumberLabel: "3", ExtSourceID: "src1", ExtEntryID: "ext-entry-900",
		OriginalFileName: "ext_v3.cbz",
		ContentSHA256:    "c3", ImageRelPath: "originals/c3/c3.jpg", ThumbRelPath: "thumbs/c3/c3.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	favShort, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u1", BookID: "b-short", SeriesID: "s-short", PageNumber: 35, CropW: 1, CropH: 1,
		SeriesTitle: "ShortPageSeries", BookTitle: "Vol 1", BookNumberLabel: "1", OriginalFileName: "short_v1.cbz",
		ContentSHA256: "c4", ImageRelPath: "originals/c4/c4.jpg", ThumbRelPath: "thumbs/c4/c4.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delete the entire library -> favorites MUST survive with book_id=NULL & sourceAvailable=false.
	if err := store.DeleteLibraryWithOptions(ctx, "lib-old", DeleteLibraryOptions{RetainUserRecords: false}); err != nil {
		t.Fatalf("DeleteLibraryWithOptions: %v", err)
	}
	ctxU1 := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true})
	detachedItems, detachedTotal, err := store.ListPageFavorites(ctxU1, PageFavoriteQuery{Size: 48})
	if err != nil || detachedTotal != 4 || len(detachedItems) != 4 {
		t.Fatalf("after DeleteLibrary favorites = (%d, total=%d, err=%v), want 4 preserved", len(detachedItems), detachedTotal, err)
	}
	for _, it := range detachedItems {
		if it.BookID != "" || it.SeriesID != "" || it.SourceAvailable {
			t.Fatalf("detached favorite still linked: %+v", it)
		}
	}

	// Add a new library with replacement volumes:
	// 1) Tier 1 exact fingerprint match (different series/book ID and name)
	// 2) Tier 2a HD wash with same bgm_subject_id + volume number 2 (new filename & SHA1)
	// 3) Tier 2b same ext_entry_id + volume filename
	// 4) Short replacement with only 10 pages (< favShort.PageNumber=35) -> MUST NOT reassociate!
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-new", Name: "New", ProviderType: ProviderLocal, RootCID: "local:new", RootPath: "/tmp/new", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedPageFavBook(t, store, "lib-new", "s-fp-new", "RenamedFPSeries", "b-fp-new", "completely_renamed.cbz", 9999, "DEADBEEF01", 9, 20)
	seedPageFavBook(t, store, "lib-new", "s-bgm-new", "HD BGM Title", "b-bgm-new", "hd_remaster_02.cbz", 55555, "newsha2", 2, 32)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, bgm_subject_id, title, updated_at) VALUES('s-bgm-new', 54321, 'HD BGM Title', '2026-12-28T02:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	seedPageFavBook(t, store, "lib-new", "s-ext-new", "Ext Reloaded", "b-ext-new", "ext_v3.cbz", 44444, "newsha3", 3, 25)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, ext_source_id, ext_entry_id, title, updated_at) VALUES('s-ext-new', 'src1', 'ext-entry-900', 'Ext Reloaded', '2026-12-28T02:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	seedPageFavBook(t, store, "lib-new", "s-short-new", "ShortPageSeries", "b-short-new", "short_v1.cbz", 3333, "newsha4", 1, 10)

	rebound, err := store.ReassociatePageFavorites(ctx)
	if err != nil {
		t.Fatalf("ReassociatePageFavorites: %v", err)
	}
	if rebound != 3 {
		t.Fatalf("ReassociatePageFavorites rebound = %d, want 3 (short 10-page book must stay detached)", rebound)
	}

	checkBound := func(favID, wantBook, wantSeries string) {
		t.Helper()
		got, err := store.GetPageFavoriteByID(ctx, "u1", favID)
		if err != nil {
			t.Fatalf("GetPageFavoriteByID(%s): %v", favID, err)
		}
		if got.BookID != wantBook || got.SeriesID != wantSeries {
			t.Fatalf("fav %s bound to (%q, %q), want (%q, %q)", favID, got.BookID, got.SeriesID, wantBook, wantSeries)
		}
	}
	checkBound(favFP.ID, "b-fp-new", "s-fp-new")
	checkBound(favBGM.ID, "b-bgm-new", "s-bgm-new")
	checkBound(favExt.ID, "b-ext-new", "s-ext-new")
	checkBound(favShort.ID, "", "")
}

func TestPageFavoritesQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "pf-plans.db")
	store, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-q", Name: "Q", ProviderType: ProviderLocal, RootCID: "local:q", RootPath: "/tmp/q", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedPageFavBook(t, store, "lib-q", "ser-q", "PlanSeries", "book-q", "vol01.cbz", 4096, "abcd1234", 1, 20)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id, bgm_subject_id, ext_source_id, ext_entry_id, title, updated_at)
VALUES('ser-q', 77777, 'srcq', 'extq-1', 'PlanSeries', '2026-12-28T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	favLive, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u-q", BookID: "book-q", SeriesID: "ser-q", PageNumber: 1, CropW: 1, CropH: 1,
		SeriesTitle: "PlanSeries", BookTitle: "Vol 1", BookNumberLabel: "1", BgmSubjectID: 77777, ExtEntryID: "extq-1",
		OriginalFileName: "vol01.cbz", BookContentFingerprint: "sha1:abcd1234:size:4096",
		ContentSHA256: "q1", ImageRelPath: "originals/q1/q1.jpg", ThumbRelPath: "thumbs/q1/q1.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Create a detached row to exercise ReassociatePageFavorites query plans across Tier 1 & Tier 2.
	if _, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: "u-q", PageNumber: 2, CropW: 1, CropH: 1,
		SeriesTitle: "NoSuchSeries", BookTitle: "Vol 9", BookNumberLabel: "9", BgmSubjectID: 88888, ExtSourceID: "srcq", ExtEntryID: "ext-miss",
		OriginalFileName: "missing.cbz", BookContentFingerprint: "sha1:0000:size:999",
		ContentSHA256: "q2", ImageRelPath: "originals/q2/q2.jpg", ThumbRelPath: "thumbs/q2/q2.jpg", MimeType: "image/jpeg",
	}); err != nil {
		t.Fatal(err)
	}

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	cfg.LargeTables = append(cfg.LargeTables, "user_page_favorites", "series_source_bindings")
	tr := testsqlplan.NewSession(t, cfg)
	defer tr.Close()

	uCtx := WithUserScope(ctx, UserScope{UserID: "u-q", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	if _, _, err := store.FindPageFavoriteBySlot(uCtx, "u-q", "book-q", 1, [4]float64{0, 0, 1, 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListBookPageFavorites(uCtx, "u-q", "book-q"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ListPageFavorites(uCtx, PageFavoriteQuery{Size: 48}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ListPageFavorites(uCtx, PageFavoriteQuery{Size: 48, SeriesID: "ser-q"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ListPageFavorites(uCtx, PageFavoriteQuery{Size: 48, Search: "Plan"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.HasPageFavoriteAssetRef(uCtx, favLive.ImageRelPath, favLive.ThumbRelPath); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReassociatePageFavorites(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.DeletePageFavoriteByID(uCtx, "u-q", favLive.ID); err != nil {
		t.Fatal(err)
	}

	tr.AssertNoViolations(t)
	if tr.Count() == 0 {
		t.Fatal("expected captured SQL statements")
	}

	// Double-check ensurePageFavoritesSchema is a fast no-op on already migrated DB.
	if err := ensurePageFavoritesSchema(store.DB()); err != nil {
		t.Fatalf("idempotent ensurePageFavoritesSchema: %v", err)
	}
	var tableName string
	if err := store.DB().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='user_page_favorites'`).Scan(&tableName); err != nil || !strings.EqualFold(tableName, "user_page_favorites") {
		t.Fatalf("user_page_favorites missing after migration: %q err=%v", tableName, err)
	}
}

func TestPageFavoritesDeleteUserAndOwnerScopeReassociation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "pf-deluser.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "pfadmin2", "AdminPass12345!"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib-admin", Name: "AdminOnly", ProviderType: ProviderLocal, RootCID: "local:adm", RootPath: "/tmp/adm", Enabled: true},
		{ID: "lib-sub", Name: "SubAllowed", ProviderType: ProviderLocal, RootCID: "local:sub", RootPath: "/tmp/sub", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := store.CreateUser(ctx, CreateUserInput{
		Username: "subreassoc", Password: "SubPass12345!", AllowedLibraryIDs: []string{"lib-sub"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Put an identical fingerprint book ONLY in lib-admin (inaccessible to sub) -> must NOT bind sub's favorite.
	seedPageFavBook(t, store, "lib-admin", "s-adm", "SharedTitle", "b-adm", "vol01.cbz", 7777, "faceb00c", 1, 20)
	subFav, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: sub.ID, PageNumber: 2, CropW: 1, CropH: 1,
		SeriesTitle: "SharedTitle", BookTitle: "Vol 1", BookNumberLabel: "1", OriginalFileName: "vol01.cbz",
		BookContentFingerprint: "sha1:faceb00c:size:7777",
		ContentSHA256:          "sha-sub-only", ImageRelPath: "originals/so/sha-sub-only.jpg", ThumbRelPath: "thumbs/so/sha-sub-only.jpg", MimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.ReassociatePageFavorites(ctx); err != nil || n != 0 {
		t.Fatalf("restricted sub favorite bound to inaccessible admin library: rebound=%d err=%v", n, err)
	}
	// Now seed in lib-sub -> reassociates cleanly!
	seedPageFavBook(t, store, "lib-sub", "s-sub", "SharedTitle", "b-sub", "vol01.cbz", 7777, "faceb00c", 1, 20)
	if n, err := store.ReassociatePageFavorites(ctx); err != nil || n != 1 {
		t.Fatalf("restricted sub favorite did not bind to allowed library: rebound=%d err=%v", n, err)
	}
	bound, err := store.GetPageFavoriteByID(ctx, sub.ID, subFav.ID)
	if err != nil || bound.BookID != "b-sub" {
		t.Fatalf("expected b-sub, got %+v err=%v", bound, err)
	}

	// Shared asset with admin stays intact when DeleteUser(sub) runs; sub-only asset is passed to cleanup hook.
	if _, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: sub.ID, BookID: "b-sub", SeriesID: "s-sub", PageNumber: 3, CropW: 1, CropH: 1,
		ContentSHA256: "sha-shared", ImageRelPath: "originals/sh/sha-shared.jpg", ThumbRelPath: "thumbs/sh/sha-shared.jpg", MimeType: "image/jpeg",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreatePageFavorite(ctx, PageFavorite{
		UserID: PrimaryAdminUserID, BookID: "b-adm", SeriesID: "s-adm", PageNumber: 3, CropW: 1, CropH: 1,
		ContentSHA256: "sha-shared", ImageRelPath: "originals/sh/sha-shared.jpg", ThumbRelPath: "thumbs/sh/sha-shared.jpg", MimeType: "image/jpeg",
	}); err != nil {
		t.Fatal(err)
	}
	var cleaned []string
	store.SetPageFavoriteAssetCleanup(func(rels []string) { cleaned = append(cleaned, rels...) })
	if err := store.DeleteUser(ctx, sub.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	var remSub int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM user_page_favorites WHERE user_id=?`, sub.ID).Scan(&remSub); err != nil || remSub != 0 {
		t.Fatalf("sub favorites remained after DeleteUser: count=%d err=%v", remSub, err)
	}
	cleanedJoined := strings.Join(cleaned, ",")
	if !strings.Contains(cleanedJoined, "sha-sub-only.jpg") || strings.Contains(cleanedJoined, "sha-shared.jpg") {
		t.Fatalf("unexpected DeleteUser orphan cleanup list: %v", cleaned)
	}
}

func TestInvariantPageFavoritesBookDeleteDetachGate(t *testing.T) {
	t.Parallel()
	rawDeleteBooksRe := regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+books\b`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if name == "page_favorites.go" || strings.HasPrefix(name, "migrations_") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		if rawDeleteBooksRe.Match(data) {
			t.Errorf("INVARIANT(§2.10) violation: %s contains raw 'DELETE FROM books' outside page_favorites.go detach helpers", name)
		}
	}
}
