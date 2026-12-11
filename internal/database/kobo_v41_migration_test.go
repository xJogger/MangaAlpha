package database

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestKoboV41MigrationOfflineCompatDefaultOnOnce(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "kobo-v41.db")
	store, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	// Fresh DB starts with kobo_offline_compat_enabled="true" and marker="1".
	if got, err := store.GetSetting(ctx, "kobo_offline_compat_enabled"); err != nil || got != "true" {
		t.Fatalf("fresh kobo_offline_compat_enabled = %q, err=%v; want true", got, err)
	}
	if marker, err := store.GetSetting(ctx, koboOfflineCompatDefaultOnMigrationKey); err != nil || marker != "1" {
		t.Fatalf("migration marker = %q, err=%v; want 1", marker, err)
	}

	// Simulate a pre-v4.1 database where admin previously saved settings with "false"
	// and the v4.1 one-time migration marker does not exist yet.
	if err := store.SetSetting(ctx, "kobo_offline_compat_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM settings WHERE key=?`, koboOfflineCompatDefaultOnMigrationKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening runs ensureKoboV41Migration and upgrades "false" -> "true" once.
	store, err = Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetSetting(ctx, "kobo_offline_compat_enabled"); err != nil || got != "true" {
		t.Fatalf("post-upgrade kobo_offline_compat_enabled = %q, err=%v; want true", got, err)
	}
	if marker, err := store.GetSetting(ctx, koboOfflineCompatDefaultOnMigrationKey); err != nil || marker != "1" {
		t.Fatalf("post-upgrade marker = %q, err=%v; want 1", marker, err)
	}

	// Admin manually turns offline compat back off after upgrading.
	if err := store.SetSetting(ctx, "kobo_offline_compat_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Subsequent restarts must preserve the admin's explicit "false" choice.
	store, err = Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got, err := store.GetSetting(ctx, "kobo_offline_compat_enabled"); err != nil || got != "false" {
		t.Fatalf("after restart kobo_offline_compat_enabled = %q, err=%v; want false", got, err)
	}
}

func TestKoboV41MigrationDeviceFormatVersionAndAliases(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "kobo-v41-alias.db")
	store, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	user, err := store.CreateUser(ctx, CreateUserInput{Username: "kobo-owner", Password: t.Name() + "-pw", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib1", "s1", "Series 1", []catalogBookTime{{}})

	// Simulate pre-v4.1 schema: legacy device without id_format_version and without kobo_item_aliases table.
	if _, err := store.DB().ExecContext(ctx, `
DROP TABLE kobo_item_aliases;
ALTER TABLE kobo_devices DROP COLUMN id_format_version;
INSERT INTO kobo_devices(id,user_id,name,token_hash,token_preview,created_at,updated_at)
VALUES('legacy-dev',?,'Legacy Kobo','legacy-hash','legacy',1,1);`, user.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Migration must NOT eagerly scan books into kobo_item_aliases.
	var aliasCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_item_aliases`).Scan(&aliasCount); err != nil || aliasCount != 0 {
		t.Fatalf("expected 0 eager aliases after migration, got %d (err=%v)", aliasCount, err)
	}

	scoped := WithUserScope(ctx, user.Scope())
	legacy, err := store.KoboDeviceByID(scoped, "legacy-dev")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.IDFormatVersion != KoboDeviceFormatVersionV1 {
		t.Fatalf("legacy device id_format_version = %d, want %d", legacy.IDFormatVersion, KoboDeviceFormatVersionV1)
	}

	fresh, err := store.CreateKoboDevice(scoped, "New Kobo", "new-hash", "newtok")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.IDFormatVersion != KoboDeviceFormatVersionV2 {
		t.Fatalf("new device id_format_version = %d, want %d", fresh.IDFormatVersion, KoboDeviceFormatVersionV2)
	}

	// Deterministic 32-char lowercase hex alias ID without colons.
	aliasHexRe := regexp.MustCompile(`^[0-9a-f]{32}$`)
	comicAlias := KoboAliasID("comic", "s1-book-a")
	uploadAlias := KoboAliasID("upload", "up:with:colon")
	for _, id := range []string{comicAlias, uploadAlias} {
		if len(id) != 32 || len(id) > 36 || strings.Contains(id, ":") || !aliasHexRe.MatchString(id) {
			t.Fatalf("invalid alias ID format: %q", id)
		}
	}
	if comicAlias != KoboAliasID("comic", "s1-book-a") {
		t.Fatal("alias ID is not deterministic")
	}
	if comicAlias == KoboAliasID("upload", "s1-book-a") {
		t.Fatal("alias ID collided across item types")
	}

	// Idempotent lazy registration and lookup.
	batch := []KoboItemAlias{
		{ItemType: "comic", ItemID: "s1-book-a"},
		{ItemType: "upload", ItemID: "up:with:colon"},
		{ItemType: "comic", ItemID: "s1-book-a"},
	}
	for range 2 {
		if err := store.EnsureKoboItemAliases(ctx, batch); err != nil {
			t.Fatalf("EnsureKoboItemAliases: %v", err)
		}
	}
	itemType, itemID, found, err := store.LookupKoboItemAlias(ctx, comicAlias)
	if err != nil || !found || itemType != "comic" || itemID != "s1-book-a" {
		t.Fatalf("LookupKoboItemAlias(comic) = (%q, %q, %t, %v)", itemType, itemID, found, err)
	}
	itemType, itemID, found, err = store.LookupKoboItemAlias(ctx, uploadAlias)
	if err != nil || !found || itemType != "upload" || itemID != "up:with:colon" {
		t.Fatalf("LookupKoboItemAlias(upload) = (%q, %q, %t, %v)", itemType, itemID, found, err)
	}
	if _, _, found, err := store.LookupKoboItemAlias(ctx, "deadbeef"); err != nil || found {
		t.Fatalf("expected missing alias lookup to return found=false, got found=%t err=%v", found, err)
	}

	// CommitKoboSyncWithFormatVersion with resetExisting=true updates id_format_version
	// atomically while preserving kobo_item_aliases.
	if err := store.CommitKoboSyncWithFormatVersion(scoped, legacy.ID, "{}", `{"cursor":"c1"}`, 10, []KoboEntitlement{
		{DeviceID: legacy.ID, ItemType: "comic", ItemID: "s1-book-a", Revision: "rev1"},
	}, true, KoboDeviceFormatVersionV2); err != nil {
		t.Fatalf("CommitKoboSyncWithFormatVersion: %v", err)
	}
	upgraded, err := store.KoboDeviceByID(scoped, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.IDFormatVersion != KoboDeviceFormatVersionV2 {
		t.Fatalf("upgraded device id_format_version = %d, want %d", upgraded.IDFormatVersion, KoboDeviceFormatVersionV2)
	}
	// Resetting sync point again must never clear kobo_item_aliases.
	if err := store.CommitKoboSync(scoped, legacy.ID, `{"cursor":"c1"}`, `{"cursor":"c2"}`, 11, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := store.LookupKoboItemAlias(ctx, comicAlias); err != nil || !found {
		t.Fatalf("sync reset cleared kobo_item_aliases: found=%t err=%v", found, err)
	}
	if _, _, found, err := store.LookupKoboItemAlias(ctx, uploadAlias); err != nil || !found {
		t.Fatalf("sync reset cleared upload alias: found=%t err=%v", found, err)
	}
}
