package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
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
