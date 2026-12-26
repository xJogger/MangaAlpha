package database

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func TestGDriveAccountAndLibraryCryptCRUD(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "gdrive.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	acct, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{
			Name:          "Personal Drive",
			AuthMode:      GDriveAuthModeOAuth,
			Email:         "reader@example.invalid",
			ClientID:      "client-123.apps.googleusercontent.com",
			RatePerSecond: 12,
		},
		ClientSecret: "secret-xyz",
		TokenJSON:    `{"access_token":"tok1","refresh_token":"ref1","token_type":"Bearer","expiry":"2026-12-31T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount: %v", err)
	}
	if !acct.HasClientSecret || !acct.HasToken || acct.TokenExpiry != "2026-12-31T00:00:00Z" {
		t.Fatalf("unexpected sanitized account: %+v", acct)
	}

	// Updating without secrets preserves existing client_secret & token_json.
	updated, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{
			ID:            acct.ID,
			Name:          "Personal Drive Renamed",
			AuthMode:      GDriveAuthModeOAuth,
			ClientID:      "client-123.apps.googleusercontent.com",
			RatePerSecond: 10,
		},
	}, true)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount keepSecrets: %v", err)
	}
	if !updated.HasClientSecret || !updated.HasToken || updated.Name != "Personal Drive Renamed" {
		t.Fatalf("keepExistingSecrets failed: %+v", updated)
	}

	// Atomic token refresh writeback.
	if err := store.UpdateGDriveAccountToken(ctx, acct.ID, `{"access_token":"tok2","refresh_token":"ref1","expiry":"2027-01-01T00:00:00Z"}`, "updated@example.invalid"); err != nil {
		t.Fatalf("UpdateGDriveAccountToken: %v", err)
	}
	sec, err := store.GDriveAccountSecret(ctx, acct.ID)
	if err != nil {
		t.Fatalf("GDriveAccountSecret: %v", err)
	}
	if sec.TokenExpiry != "2027-01-01T00:00:00Z" || sec.Email != "updated@example.invalid" || sec.ClientSecret != "secret-xyz" {
		t.Fatalf("unexpected secret after token update: %+v", sec)
	}

	// Creating a Google Drive library requires an existing gdrive account.
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_bad",
		Name:            "Bad GD",
		ProviderType:    ProviderGDrive,
		GDriveAccountID: "gd_missing",
		RootCID:         "gdrive:gd_missing:/",
		RootPath:        "/",
		Enabled:         true,
	}); !errors.Is(err, ErrGDriveAccountNotFound) {
		t.Fatalf("expected ErrGDriveAccountNotFound, got %v", err)
	}

	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_gd",
		Name:            "GD Manga",
		ProviderType:    ProviderGDrive,
		GDriveAccountID: acct.ID,
		RootCID:         "gdrive:" + acct.ID + ":/Comics",
		RootPath:        "/Comics",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary gdrive: %v", err)
	}

	// Persist Rclone Crypt config and verify DTO redaction.
	if err := store.UpdateLibraryCryptSecret(ctx, "lib_gd", LibraryCryptSecret{
		Enabled:                 true,
		Password:                "obscured-pw-1",
		Password2:               "obscured-pw-2",
		FilenameEncryption:      "standard",
		DirectoryNameEncryption: true,
		FilenameEncoding:        "base64",
		EncryptedSuffix:         ".bin",
	}, false); err != nil {
		t.Fatalf("UpdateLibraryCryptSecret: %v", err)
	}

	lib, err := store.Library(ctx, "lib_gd")
	if err != nil {
		t.Fatalf("Library: %v", err)
	}
	if lib.ProviderType != ProviderGDrive || lib.GDriveAccountID != acct.ID || lib.GDriveAccountName != "Personal Drive Renamed" {
		t.Fatalf("unexpected library provider metadata: %+v", lib)
	}
	if !lib.CryptEnabled || !lib.HasCryptPassword || !lib.HasCryptPassword2 || lib.CryptFilenameEncoding != "base64" || !lib.CryptDirectoryNameEncryption {
		t.Fatalf("unexpected library crypt metadata: %+v", lib)
	}

	// Account deletion must fail while referenced by a library.
	if err := store.DeleteGDriveAccount(ctx, acct.ID); !errors.Is(err, ErrGDriveAccountInUse) {
		t.Fatalf("expected ErrGDriveAccountInUse, got %v", err)
	}

	// CalibrateBookSize must NOT bump shelf_revision.catalog.
	revBefore, err := store.shelfRevision(ctx, false)
	if err != nil {
		t.Fatalf("shelfRevision before: %v", err)
	}
	now := nowText()
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES('ser_gd','SERGD00000001','lib_gd','cid1','Series1','Series1',0,?,?,'scan1')`, now, now); err != nil {
		t.Fatalf("insert series: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book_gd','BOOKGD0000001','ser_gd','lib_gd','file123','cid1','Vol01.cbz',0,0,1,'','file123','',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatalf("insert book: %v", err)
	}
	revAfterInsert, err := store.shelfRevision(ctx, false)
	if err != nil {
		t.Fatalf("shelfRevision after insert: %v", err)
	}
	if revAfterInsert.catalog <= revBefore.catalog {
		t.Fatalf("expected catalog revision bump on insert: before=%d after=%d", revBefore.catalog, revAfterInsert.catalog)
	}

	if err := store.CalibrateBookSize(ctx, "book_gd", 4096, 4144, "rk-abc"); err != nil {
		t.Fatalf("CalibrateBookSize: %v", err)
	}
	revAfterCal, err := store.shelfRevision(ctx, false)
	if err != nil {
		t.Fatalf("shelfRevision after calibrate: %v", err)
	}
	if revAfterCal.catalog != revAfterInsert.catalog {
		t.Fatalf("CalibrateBookSize must not bump shelf_revision.catalog: before=%d after=%d", revAfterInsert.catalog, revAfterCal.catalog)
	}
	gotBook, err := store.BookByID(ctx, "book_gd")
	if err != nil {
		t.Fatalf("BookByID: %v", err)
	}
	if gotBook.Size != 4096 || gotBook.RawSize != 4144 || gotBook.NeedSizeCalibration || gotBook.ResourceKey != "rk-abc" {
		t.Fatalf("unexpected calibrated book: %+v", gotBook)
	}

	// Remove library then delete account cleanly.
	if err := store.DeleteLibraryWithOptions(ctx, "lib_gd", DeleteLibraryOptions{RetainUserRecords: false}); err != nil {
		t.Fatalf("DeleteLibraryWithOptions: %v", err)
	}
	if err := store.DeleteGDriveAccount(ctx, acct.ID); err != nil {
		t.Fatalf("DeleteGDriveAccount: %v", err)
	}
	if _, err := store.GDriveAccount(ctx, acct.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows after delete, got %v", err)
	}
}

func TestCalibrateBookSize_OptionalCacheWritesSkipsBusyAndSyncsUnion(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "calibrate-union.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	now := nowText()
	for _, lib := range []Library{
		{ID: "lib_p0", Name: "Layer0", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_p1", Name: "Layer1", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
		 VALUES('ser_p0','SERP000000001','lib_p0','s1','SharedSeries','a/SharedSeries',0,'` + now + `','` + now + `','s1'),
		       ('ser_p1','SERP100000001','lib_p1','s1','SharedSeries','b/SharedSeries',0,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('book_p0','BOOKP00000001','ser_p0','lib_p0','SharedSeries/Vol01.cbz','s1','Vol01.cbz',0,0,1,'','',1,'` + now + `','` + now + `','s1'),
		       ('book_p1','BOOKP10000001','ser_p1','lib_p1','SharedSeries/Vol01.cbz','s1','Vol01.cbz',0,0,1,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed %s: %v", q, err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionCal", true, []string{"lib_p0", "lib_p1"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	unionBooks, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(unionBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(unionBooks), err)
	}
	unionBookID := unionBooks[0].ID

	// 1. OptionalCacheWrites(ctx) must bail out within bounded busy grace (~250ms) when SQLite is write-locked.
	extDB, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "mode=rwc&_pragma=busy_timeout(1000)"))
	if err != nil {
		t.Fatalf("open extDB: %v", err)
	}
	defer extDB.Close()
	extConn, err := extDB.Conn(ctx)
	if err != nil {
		t.Fatalf("extDB.Conn: %v", err)
	}
	if _, err := extConn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = extConn.Close()
		t.Fatalf("BEGIN IMMEDIATE: %v", err)
	}
	optCtx := WithOptionalCacheWrites(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	started := time.Now()
	calErr := store.CalibrateBookSize(optCtx, "book_p0", 4096, 4144, "")
	elapsed := time.Since(started)
	_, _ = extConn.ExecContext(ctx, "ROLLBACK")
	_ = extConn.Close()
	if calErr != nil {
		t.Fatalf("CalibrateBookSize with OptionalCacheWrites returned error under SQLITE_BUSY: %v", calErr)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("CalibrateBookSize blocked too long under OptionalCacheWrites: %v", elapsed)
	}

	// 2. Calibrating fallback source (priority 1) while union book size==0 updates union_book_sources.source_size AND union books.size.
	if err := store.CalibrateBookSize(ctx, "book_p1", 3000, 3048, ""); err != nil {
		t.Fatalf("CalibrateBookSize(book_p1): %v", err)
	}
	var srcSize1, unionSize int64
	_ = store.db.QueryRowContext(ctx, `SELECT source_size FROM union_book_sources WHERE source_book_id='book_p1'`).Scan(&srcSize1)
	_ = store.db.QueryRowContext(ctx, `SELECT size FROM books WHERE id=?`, unionBookID).Scan(&unionSize)
	if srcSize1 != 3000 || unionSize != 3000 {
		t.Fatalf("after p1 calibrate: source_size=%d unionSize=%d, want 3000/3000", srcSize1, unionSize)
	}

	// 3. Calibrating winning source (priority 0) updates its source_size AND overwrites union books.size even when union books.size > 0.
	if err := store.CalibrateBookSize(ctx, "book_p0", 4096, 4144, ""); err != nil {
		t.Fatalf("CalibrateBookSize(book_p0): %v", err)
	}
	var srcSize0 int64
	_ = store.db.QueryRowContext(ctx, `SELECT source_size FROM union_book_sources WHERE source_book_id='book_p0'`).Scan(&srcSize0)
	_ = store.db.QueryRowContext(ctx, `SELECT size FROM books WHERE id=?`, unionBookID).Scan(&unionSize)
	if srcSize0 != 4096 || unionSize != 4096 {
		t.Fatalf("after p0 winner calibrate: source_size=%d unionSize=%d, want 4096/4096", srcSize0, unionSize)
	}

	// 4. Subsequent calibration of fallback source (priority 1) updates source_size ONLY and preserves winning union books.size (4096).
	if err := store.CalibrateBookSize(ctx, "book_p1", 3500, 3548, ""); err != nil {
		t.Fatalf("CalibrateBookSize(book_p1 #2): %v", err)
	}
	_ = store.db.QueryRowContext(ctx, `SELECT source_size FROM union_book_sources WHERE source_book_id='book_p1'`).Scan(&srcSize1)
	_ = store.db.QueryRowContext(ctx, `SELECT size FROM books WHERE id=?`, unionBookID).Scan(&unionSize)
	if srcSize1 != 3500 || unionSize != 4096 {
		t.Fatalf("after p1 re-calibrate: source_size=%d unionSize=%d, want 3500/4096", srcSize1, unionSize)
	}
}

func TestColdMountCalibrationInvalidatesOnFingerprintChange(t *testing.T) {
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "cold-mount-fp.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_cold", Name: "ColdDAV", ProviderType: ProviderLocal, RootCID: "local:/cold", RootPath: "/cold", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)

	commitScan := func(runID, sha1 string, mod time.Time) {
		t.Helper()
		modStr := FormatBatchMillis(mod)
		now := nowText()
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES(?,'lib_cold','running','manual',?)`, runID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at)
VALUES(?,'SERCOLD000001','lib_cold','s1','SeriesCold','cold/SeriesCold',0,?,?,?)`, runID, modStr, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at)
VALUES(?,'BOOKCOLD00001','SERCOLD000001','lib_cold','s1/v1.cbz','s1','Vol01.cbz',0,0,1,'','',?,?,?,1,?,?)`, runID, sha1, modStr, modStr, now, now); err != nil {
			t.Fatal(err)
		}
		if err := store.CommitLibraryScan(ctx, "lib_cold", runID); err != nil {
			t.Fatalf("CommitLibraryScan(%s): %v", runID, err)
		}
		_, _ = store.db.ExecContext(ctx, `UPDATE scan_runs SET status='success' WHERE id=?`, runID)
	}

	// 1. Initial cold-mount scan + first-read calibration.
	commitScan("run1", "etag-v1", t1)
	books, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{"lib_cold"}, Unpaged: true})
	if err != nil || len(books) != 1 {
		t.Fatalf("initial books: %d err=%v", len(books), err)
	}
	bookID := books[0].ID
	if err := store.CalibrateBookSize(ctx, bookID, 4096, 4144, ""); err != nil {
		t.Fatal(err)
	}

	// 2. Rescan with identical (file_modified_at, sha1) preserves calibrated size/raw_size!
	commitScan("run2", "etag-v1", t1)
	b, err := store.BookByID(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Size != 4096 || b.RawSize != 4144 || b.NeedSizeCalibration {
		t.Fatalf("unchanged scan must keep calibrated size, got %+v", b)
	}

	// 3. Rescan with updated file_modified_at resets need_size_calibration=1 so next read recalibrates!
	commitScan("run3", "etag-v1", t2)
	b, err = store.BookByID(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Size != 0 || b.RawSize != 0 || !b.NeedSizeCalibration {
		t.Fatalf("mtime-changed scan must reset need_size_calibration=1, got %+v", b)
	}

	// 4. Re-calibrate, then test CommitScopedRefresh: unchanged preserves, changed sha1 resets!
	if err := store.CalibrateBookSize(ctx, bookID, 5000, 5048, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib_cold",
		Dirs: []ScopedRefreshDir{{
			ParentCID: "s1", DirName: "SeriesCold", RelativePath: "cold/SeriesCold", ModifiedAt: t2,
			Files: []ScopedRefreshFile{{
				FileID: "s1/v1.cbz", Name: "Vol01.cbz", Size: 0, RawSize: 0, NeedSizeCalibration: true,
				SHA1: "etag-v1", FileCreatedAt: t2, FileModifiedAt: t2,
			}},
		}},
	}); err != nil {
		t.Fatalf("CommitScopedRefresh unchanged: %v", err)
	}
	b, _ = store.BookByID(ctx, bookID)
	if b.Size != 5000 || b.RawSize != 5048 || b.NeedSizeCalibration {
		t.Fatalf("unchanged scoped refresh must keep calibrated size, got %+v", b)
	}

	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib_cold",
		Dirs: []ScopedRefreshDir{{
			ParentCID: "s1", DirName: "SeriesCold", RelativePath: "cold/SeriesCold", ModifiedAt: t2,
			Files: []ScopedRefreshFile{{
				FileID: "s1/v1.cbz", Name: "Vol01.cbz", Size: 0, RawSize: 0, NeedSizeCalibration: true,
				SHA1: "etag-v2", FileCreatedAt: t2, FileModifiedAt: t2,
			}},
		}},
	}); err != nil {
		t.Fatalf("CommitScopedRefresh sha1-changed: %v", err)
	}
	b, _ = store.BookByID(ctx, bookID)
	if b.Size != 0 || b.RawSize != 0 || !b.NeedSizeCalibration {
		t.Fatalf("sha1-changed scoped refresh must reset need_size_calibration=1, got %+v", b)
	}
}

func TestGDriveAccountUseProxyCRUDAndLegacyMigration(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "gdrive-use-proxy.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// 1. Schema DEFAULT 1: direct SQL insert omitting use_proxy defaults to true.
	now := nowText()
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO gdrive_accounts(id,name,auth_mode,email,client_id,client_secret,token_json,team_drive_id,rate_per_second,created_at,updated_at)
VALUES('gd_default','Default SQL Drive','oauth','','cid-1','sec-1','{"access_token":"t1"}','',8,?,?)`, now, now); err != nil {
		t.Fatalf("raw insert gdrive_accounts: %v", err)
	}
	defAcct, err := store.GDriveAccount(ctx, "gd_default")
	if err != nil {
		t.Fatalf("GDriveAccount(gd_default): %v", err)
	}
	if !defAcct.UseProxy {
		t.Fatalf("expected schema DEFAULT 1 -> UseProxy=true, got %+v", defAcct)
	}

	// 2. Explicit false -> 0 persisted and returned by GDriveAccount, GDriveAccounts, and GDriveAccountSecret.
	directAcct, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{
			Name:          "Direct Drive",
			AuthMode:      GDriveAuthModeOAuth,
			ClientID:      "cid-direct",
			RatePerSecond: 10,
			UseProxy:      false,
		},
		ClientSecret: "sec-direct",
		TokenJSON:    `{"access_token":"tok-direct","refresh_token":"ref-direct"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount(false): %v", err)
	}
	if directAcct.UseProxy {
		t.Fatalf("expected explicit UseProxy=false, got %+v", directAcct)
	}
	var rawUseProxy int
	if err := store.db.QueryRowContext(ctx, `SELECT use_proxy FROM gdrive_accounts WHERE id=?`, directAcct.ID).Scan(&rawUseProxy); err != nil {
		t.Fatalf("select use_proxy: %v", err)
	}
	if rawUseProxy != 0 {
		t.Fatalf("expected raw use_proxy=0, got %d", rawUseProxy)
	}
	list, err := store.GDriveAccounts(ctx)
	if err != nil {
		t.Fatalf("GDriveAccounts: %v", err)
	}
	foundByID := make(map[string]GDriveAccount, len(list))
	for _, a := range list {
		foundByID[a.ID] = a
	}
	if !foundByID["gd_default"].UseProxy || foundByID[directAcct.ID].UseProxy {
		t.Fatalf("unexpected UseProxy in GDriveAccounts list: %+v", list)
	}

	// 3. Toggle false -> true -> false while keeping existing secrets and token updates intact.
	toggledOn, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{
			ID:            directAcct.ID,
			Name:          "Direct Drive",
			AuthMode:      GDriveAuthModeOAuth,
			ClientID:      "cid-direct",
			RatePerSecond: 10,
			UseProxy:      true,
		},
	}, true)
	if err != nil {
		t.Fatalf("toggle false->true: %v", err)
	}
	if !toggledOn.UseProxy || !toggledOn.HasClientSecret || !toggledOn.HasToken {
		t.Fatalf("expected UseProxy=true with preserved secrets, got %+v", toggledOn)
	}
	toggledOff, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{
			ID:            directAcct.ID,
			Name:          "Direct Drive",
			AuthMode:      GDriveAuthModeOAuth,
			ClientID:      "cid-direct",
			RatePerSecond: 10,
			UseProxy:      false,
		},
	}, true)
	if err != nil {
		t.Fatalf("toggle true->false: %v", err)
	}
	if toggledOff.UseProxy || !toggledOff.HasClientSecret || !toggledOff.HasToken {
		t.Fatalf("expected UseProxy=false with preserved secrets, got %+v", toggledOff)
	}
	if err := store.UpdateGDriveAccountToken(ctx, directAcct.ID, `{"access_token":"tok-direct-2","refresh_token":"ref-direct"}`, "direct@example.invalid"); err != nil {
		t.Fatalf("UpdateGDriveAccountToken: %v", err)
	}
	secAfterTok, err := store.GDriveAccountSecret(ctx, directAcct.ID)
	if err != nil {
		t.Fatalf("GDriveAccountSecret: %v", err)
	}
	if secAfterTok.UseProxy || secAfterTok.Email != "direct@example.invalid" {
		t.Fatalf("UpdateGDriveAccountToken must preserve UseProxy=false, got %+v", secAfterTok)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 4. Legacy DB migration: table created without use_proxy column backfills 1 idempotently.
	legacyPath := filepath.Join(t.TempDir(), "legacy-gdrive.db")
	rawDB, err := sql.Open("sqlite", SQLiteFileURI(legacyPath, "mode=rwc"))
	if err != nil {
		t.Fatalf("sql.Open legacy: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE gdrive_accounts (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			auth_mode TEXT NOT NULL DEFAULT 'oauth',
			email TEXT NOT NULL DEFAULT '',
			client_id TEXT NOT NULL DEFAULT '',
			client_secret TEXT NOT NULL DEFAULT '',
			token_json TEXT NOT NULL DEFAULT '',
			team_drive_id TEXT NOT NULL DEFAULT '',
			rate_per_second REAL NOT NULL DEFAULT 8,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE libraries (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE books (id TEXT PRIMARY KEY)`,
		`CREATE TABLE scan_books_staging (id TEXT PRIMARY KEY)`,
		`INSERT INTO gdrive_accounts(id,name,auth_mode,email,client_id,client_secret,token_json,team_drive_id,rate_per_second,created_at,updated_at)
		 VALUES('gd_legacy','Legacy M1 Drive','oauth','legacy@example.invalid','cid','sec','{"access_token":"old"}','',8,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
	} {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed legacy stmt: %v", err)
		}
	}
	if err := ensureV410StorageSchema(rawDB); err != nil {
		_ = rawDB.Close()
		t.Fatalf("ensureV410StorageSchema #1: %v", err)
	}
	hasCol, err := columnExists(rawDB, "gdrive_accounts", "use_proxy")
	if err != nil || !hasCol {
		_ = rawDB.Close()
		t.Fatalf("expected use_proxy column after migration: hasCol=%v err=%v", hasCol, err)
	}
	var legacyUseProxy int
	if err := rawDB.QueryRowContext(ctx, `SELECT use_proxy FROM gdrive_accounts WHERE id='gd_legacy'`).Scan(&legacyUseProxy); err != nil {
		_ = rawDB.Close()
		t.Fatalf("query legacy use_proxy: %v", err)
	}
	if legacyUseProxy != 1 {
		_ = rawDB.Close()
		t.Fatalf("expected legacy account backfilled to use_proxy=1, got %d", legacyUseProxy)
	}
	// Set an explicit 0 row and re-run migration to verify idempotency preserves 0 and 1.
	if _, err := rawDB.ExecContext(ctx, `
INSERT INTO gdrive_accounts(id,name,auth_mode,token_json,use_proxy,created_at,updated_at)
VALUES('gd_legacy_off','Legacy Off','token_json','{"access_token":"x"}',0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert gd_legacy_off: %v", err)
	}
	if err := ensureV410StorageSchema(rawDB); err != nil {
		_ = rawDB.Close()
		t.Fatalf("ensureV410StorageSchema #2: %v", err)
	}
	var offVal int
	if err := rawDB.QueryRowContext(ctx, `SELECT use_proxy FROM gdrive_accounts WHERE id='gd_legacy_off'`).Scan(&offVal); err != nil || offVal != 0 {
		_ = rawDB.Close()
		t.Fatalf("idempotent re-run disturbed use_proxy=0: val=%d err=%v", offVal, err)
	}
	_ = rawDB.Close()
}
