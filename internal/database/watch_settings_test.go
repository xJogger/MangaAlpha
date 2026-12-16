package database

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchSettingsPhysicalKeySeparationAndLibraryWatchEnabled(t *testing.T) {
	t.Parallel()
	// Use Open() directly to verify schema + idempotent watch_enabled migration.
	dbPath := filepath.Join(t.TempDir(), "watch.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx := t.Context()

	// 1. Verify library watch_enabled defaults to false and only allows local libraries.
	localLib := Library{
		ID: "lib-local", Name: "Local", ProviderType: ProviderLocal,
		RootCID: "local:/manga", RootPath: "/manga", Enabled: true, WatchEnabled: true,
	}
	if err := store.UpsertLibrary(ctx, localLib); err != nil {
		t.Fatalf("UpsertLibrary local: %v", err)
	}
	cloudLib := Library{
		ID: "lib-115", Name: "Cloud115", ProviderType: Provider115,
		RootCID: "12345", Enabled: true, WatchEnabled: true, // must be forced false
	}
	if err := store.UpsertLibrary(ctx, cloudLib); err != nil {
		t.Fatalf("UpsertLibrary 115: %v", err)
	}

	gotLocal, err := store.Library(ctx, "lib-local")
	if err != nil || !gotLocal.WatchEnabled {
		t.Fatalf("Library(lib-local) WatchEnabled=%v err=%v, want true", gotLocal.WatchEnabled, err)
	}
	got115, err := store.LibraryBasic(ctx, "lib-115")
	if err != nil || got115.WatchEnabled {
		t.Fatalf("LibraryBasic(lib-115) WatchEnabled=%v err=%v, want false", got115.WatchEnabled, err)
	}
	if err := store.SetLibraryWatchEnabled(ctx, "lib-115", true); err == nil {
		t.Fatal("expected error enabling watch_enabled on 115 library")
	}
	if err := store.SetLibraryWatchEnabled(ctx, "lib-local", false); err != nil {
		t.Fatalf("SetLibraryWatchEnabled(false): %v", err)
	}
	gotLocal, _ = store.LibraryBasic(ctx, "lib-local")
	if gotLocal.WatchEnabled {
		t.Fatal("expected watch_enabled=false after toggle")
	}

	// 2. Verify CD2 watch config and secret token are physically separated in settings table.
	tok := "cd2-super-secret-token-value"
	saved, err := store.SaveCD2WatchConfig(ctx, CD2WatchConfig{
		Enabled:     true,
		BaseURL:     "http://127.0.0.1:19798/",
		InsecureTLS: false,
		Mappings: []CD2WatchMapping{
			{CD2Prefix: "/115/Comics/", LibraryID: "lib-115"},
		},
	}, &tok, false)
	if err != nil {
		t.Fatalf("SaveCD2WatchConfig: %v", err)
	}
	if saved.BaseURL != "http://127.0.0.1:19798" || len(saved.Mappings) != 1 || saved.Mappings[0].CD2Prefix != "/115/Comics" {
		t.Fatalf("unexpected normalized config: %+v", saved)
	}

	// Raw cd2_watch_config JSON must NEVER contain the token.
	rawCfg, err := store.GetSetting(ctx, SettingCD2WatchConfig)
	if err != nil {
		t.Fatalf("GetSetting(cd2_watch_config): %v", err)
	}
	if strings.Contains(rawCfg, tok) {
		t.Fatalf("cd2_watch_config leaked token: %s", rawCfg)
	}

	// Public Settings() map MUST automatically exclude cd2_watch_token_secret.
	allSettings, err := store.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings(): %v", err)
	}
	if _, leaked := allSettings[SettingCD2WatchTokenSecret]; leaked {
		t.Fatalf("Settings() leaked %s!", SettingCD2WatchTokenSecret)
	}
	for k, v := range allSettings {
		if strings.Contains(v, tok) {
			t.Fatalf("Settings()[%q] leaked token!", k)
		}
	}

	// Leaving token empty preserves existing token.
	empty := ""
	if _, err := store.SaveCD2WatchConfig(ctx, saved, &empty, false); err != nil {
		t.Fatalf("SaveCD2WatchConfig keep token: %v", err)
	}
	gotTok, err := store.GetCD2WatchToken(ctx)
	if err != nil || gotTok != tok {
		t.Fatalf("GetCD2WatchToken = %q err=%v, want %q", gotTok, err, tok)
	}

	// clearToken=true explicitly deletes the secret key.
	if _, err := store.SaveCD2WatchConfig(ctx, saved, nil, true); err != nil {
		t.Fatalf("SaveCD2WatchConfig clearToken: %v", err)
	}
	hasTok, err := store.HasCD2WatchToken(ctx)
	if err != nil || hasTok {
		t.Fatalf("HasCD2WatchToken = %v err=%v, want false after clearToken", hasTok, err)
	}
}
