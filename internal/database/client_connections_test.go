package database

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAuthSessionsDeviceIDAndClientConnectionsMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "legacy-auth-v382.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	admin, err := s.ClaimAdmin(ctx, "owner", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	col, err := s.CreateCollection(ctx, "KeepRowID", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var colRowID int64
	if err := s.db.QueryRowContext(ctx, `SELECT rowid FROM collections WHERE id=?`, col.ID).Scan(&colRowID); err != nil {
		t.Fatal(err)
	}
	rawSess, _, err := s.CreateSessionForUser(ctx, PrimaryAdminUserID, admin.Username, true, "Mozilla/5.0")
	if err != nil {
		t.Fatal(err)
	}
	_, keyRec, err := s.CreateAPIKeyForUser(ctx, PrimaryAdminUserID, "Legacy Key")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a pre-v3.8.2 schema without auth_sessions.device_id and without auth_client_connections.
	if _, err := s.db.ExecContext(ctx, `
CREATE TABLE auth_sessions_legacy (
  token_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL DEFAULT 'admin',
  username TEXT NOT NULL,
  remember INTEGER NOT NULL DEFAULT 0,
  user_agent TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
INSERT INTO auth_sessions_legacy(token_hash,user_id,username,remember,user_agent,created_at,last_seen_at,expires_at)
SELECT token_hash,user_id,username,remember,user_agent,created_at,last_seen_at,expires_at FROM auth_sessions;
DROP TABLE auth_sessions;
ALTER TABLE auth_sessions_legacy RENAME TO auth_sessions;
DROP TABLE auth_client_connections;`); err != nil {
		t.Fatal(err)
	}

	// Re-run applyMigrations twice to confirm idempotency and data preservation.
	for range 2 {
		if err := applyMigrations(s.db); err != nil {
			t.Fatalf("applyMigrations: %v", err)
		}
	}

	var afterRowID int64
	if err := s.db.QueryRowContext(ctx, `SELECT rowid FROM collections WHERE id=?`, col.ID).Scan(&afterRowID); err != nil || afterRowID != colRowID {
		t.Fatalf("collection rowid changed: got %d (%v), want %d", afterRowID, err, colRowID)
	}

	sess, ok, err := s.ValidateSession(ctx, rawSess)
	if err != nil || !ok || sess.DeviceID != "" || sess.Username != admin.Username {
		t.Fatalf("ValidateSession after migration = %+v ok=%v err=%v", sess, ok, err)
	}

	// BindSessionDeviceID ignores empty / invalid values and binds valid device IDs.
	if err := s.BindSessionDeviceID(ctx, "", PrimaryAdminUserID, "dev-0001"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindSessionDeviceID(ctx, rawSess, PrimaryAdminUserID, "bad/id"); err != nil {
		t.Fatal(err)
	}
	sess, ok, err = s.ValidateSession(ctx, rawSess)
	if err != nil || !ok || sess.DeviceID != "" {
		t.Fatalf("invalid device ID should not bind: %+v", sess)
	}
	if err := s.BindSessionDeviceID(ctx, rawSess, PrimaryAdminUserID, "  dev-0001  "); err != nil {
		t.Fatal(err)
	}
	sess, ok, err = s.ValidateSession(ctx, rawSess)
	if err != nil || !ok || sess.DeviceID != "dev-0001" {
		t.Fatalf("ValidateSession bound device = %+v ok=%v err=%v", sess, ok, err)
	}
	sessions, err := s.ListSessionsForUser(ctx, PrimaryAdminUserID, rawSess)
	if err != nil || len(sessions) != 1 || sessions[0].DeviceID != "dev-0001" || !sessions[0].Current {
		t.Fatalf("ListSessionsForUser = %+v err=%v", sessions, err)
	}

	// Cross-user isolation on BindSessionDeviceID & DeleteUserDevice session clearing.
	bob, err := s.CreateUser(ctx, CreateUserInput{Username: "bob", Password: "test-password", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	bobSess, _, err := s.CreateSessionForUser(ctx, bob.ID, bob.Username, true, "Bob Browser")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindSessionDeviceID(ctx, bobSess, PrimaryAdminUserID, "dev-0001"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.ValidateSession(ctx, bobSess); err != nil || !ok || got.DeviceID != "" {
		t.Fatalf("wrong user must not bind bob's session: %+v", got)
	}
	if err := s.BindSessionDeviceID(ctx, bobSess, bob.ID, "dev-0001"); err != nil {
		t.Fatal(err)
	}

	eink := true
	dev, err := s.RegisterUserDevice(ctx, PrimaryAdminUserID, "dev-0001", "Boox", "BooxBrowser/1.0", &eink)
	if err != nil || dev.UserAgent != "BooxBrowser/1.0" {
		t.Fatalf("RegisterUserDevice = %+v err=%v", dev, err)
	}
	renamed := "Boox Note"
	updated, err := s.UpdateUserDevice(ctx, PrimaryAdminUserID, "dev-0001", &renamed, nil)
	if err != nil || updated.UserAgent != "BooxBrowser/1.0" || updated.Label != "Boox Note" {
		t.Fatalf("UpdateUserDevice = %+v err=%v", updated, err)
	}
	listed, err := s.ListUserDevices(ctx, PrimaryAdminUserID, "dev-0001")
	if err != nil || len(listed) != 1 || listed[0].UserAgent != "BooxBrowser/1.0" {
		t.Fatalf("ListUserDevices = %+v err=%v", listed, err)
	}

	if _, err := s.db.ExecContext(ctx, `
CREATE TRIGGER reject_session_unlink BEFORE UPDATE OF device_id ON auth_sessions
WHEN NEW.device_id = '' BEGIN SELECT RAISE(ABORT, 'test unlink failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserDevice(ctx, PrimaryAdminUserID, "dev-0001"); err == nil || !strings.Contains(err.Error(), "test unlink failure") {
		t.Fatalf("DeleteUserDevice should propagate the unlink error, got %v", err)
	}
	if device, err := s.UserDeviceProfile(ctx, PrimaryAdminUserID, "dev-0001"); err != nil || device == nil {
		t.Fatalf("failed session unlink should roll back the device deletion, got %+v err=%v", device, err)
	}
	if got, ok, err := s.ValidateSession(ctx, rawSess); err != nil || !ok || got.DeviceID != "dev-0001" {
		t.Fatalf("failed device deletion changed the session binding: %+v ok=%v err=%v", got, ok, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_session_unlink`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserDevice(ctx, PrimaryAdminUserID, "dev-0001"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserDevice(ctx, PrimaryAdminUserID, "dev-0001"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleting a missing device should return sql.ErrNoRows, got %v", err)
	}
	if got, ok, err := s.ValidateSession(ctx, rawSess); err != nil || !ok || got.DeviceID != "" {
		t.Fatalf("DeleteUserDevice must clear admin session device_id: %+v", got)
	}
	if got, ok, err := s.ValidateSession(ctx, bobSess); err != nil || !ok || got.DeviceID != "dev-0001" {
		t.Fatalf("DeleteUserDevice must not clear bob's session device_id: %+v", got)
	}

	// Verify migrated auth_client_connections works with existing API key.
	if err := s.RecordClientConnection(ctx, PrimaryAdminUserID, "apikey", keyRec.ID, "ua:abc", "Mihon/0.16.5", "komga"); err != nil {
		t.Fatal(err)
	}
	conns, err := s.ListClientConnectionsForUser(ctx, PrimaryAdminUserID)
	if err != nil || len(conns) != 1 || conns[0].APIKeyName != "Legacy Key" || conns[0].APIKeyPrefix != keyRec.KeyPrefix {
		t.Fatalf("ListClientConnectionsForUser after migration = %+v err=%v", conns, err)
	}
}

func TestRecordClientConnectionRetainsNewestPerUser(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "client-connection-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	adminID := PrimaryAdminUserID
	other, err := s.CreateUser(ctx, CreateUserInput{Username: "reader", Password: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordClientConnection(ctx, other.ID, "basic", "", "ua:other", "Other Reader", "opds"); err != nil {
		t.Fatal(err)
	}
	for i := range 65 {
		agent := fmt.Sprintf("Reader/%d", i)
		if err := s.RecordClientConnection(ctx, adminID, "basic", "", "ua:"+agent, agent, "opds"); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := s.db.ExecContext(ctx, `UPDATE auth_client_connections SET last_seen_at='2000-01-01T00:00:00Z' WHERE user_id=?`, adminID); err != nil {
				t.Fatal(err)
			}
		}
	}
	conns, err := s.ListClientConnectionsForUser(ctx, adminID)
	if err != nil || len(conns) != 64 {
		t.Fatalf("connection count = %d, want 64 (err=%v)", len(conns), err)
	}
	for _, conn := range conns {
		if conn.UserAgent == "Reader/0" {
			t.Fatal("oldest connection survived pruning")
		}
	}
	conns, err = s.ListClientConnectionsForUser(ctx, other.ID)
	if err != nil || len(conns) != 1 || conns[0].UserAgent != "Other Reader" {
		t.Fatalf("other user's connections = %+v err=%v", conns, err)
	}
}

func TestRecordClientConnectionRequiresLiveUserAndOwnedKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "client-connection-auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	user, err := s.CreateUser(ctx, CreateUserInput{Username: "reader", Password: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	_, revoked, err := s.CreateAPIKeyForUser(ctx, user.ID, "Revoked key")
	if err != nil {
		t.Fatal(err)
	}
	_, live, err := s.CreateAPIKeyForUser(ctx, user.ID, "Live key")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAPIKeyForUser(ctx, user.ID, revoked.ID); err != nil {
		t.Fatal(err)
	}
	assertSkipped := func(userID, authKind, keyID string) {
		t.Helper()
		if err := s.RecordClientConnection(ctx, userID, authKind, keyID, "ua:test", "Reader", "api"); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM auth_client_connections WHERE user_id=?`, userID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("found %d connection rows after rejected %s recording (err=%v)", count, authKind, err)
		}
	}
	assertSkipped(user.ID, "apikey", revoked.ID)
	assertSkipped(PrimaryAdminUserID, "apikey", live.ID)

	disabled := false
	if _, err := s.UpdateUser(ctx, user.ID, UpdateUserInput{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	assertSkipped(user.ID, "apikey", live.ID)
	assertSkipped(user.ID, "basic", "")
	if err := s.DeleteUser(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	assertSkipped(user.ID, "basic", "")
}

func TestDefaultClientConnectionLabel(t *testing.T) {
	cases := []struct {
		ua       string
		pathKind string
		want     string
	}{
		{"Mozilla/5.0 (Linux; Android 14) FK115Android/3.8.2", "api", "MangaAlpha Android"},
		{"KOReader/2024.07 (Linux; armv7l)", "opds", "KOReader"},
		{"Koharia/1.2.0", "komga", "Koharia"},
		{"Mihon/0.16.5 (Android 14)", "komga", "Mihon"},
		{"Tachimanga/3.4 (iOS)", "komga", "Tachimanga"},
		{"Tachiyomi/0.15.3", "komga", "Tachiyomi"},
		{"Komelia/0.9.0", "komga", "Komelia"},
		{"Panels/3.5.0 (iPhone)", "opds", "Panels"},
		{"Chunky/1.9", "opds", "Chunky"},
		{"YACReader/9.14", "opds", "YACReader"},
		{"CDisplayEx/1.10", "komga", "CDisplayEx"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/128.0.0.0 Safari/537.36", "userscript", "Bangumi 油猴脚本"},
		{"curl/8.6.0", "agent", "AI Agent 客户端"},
		{"Claude-Code/1.0", "api", "AI Agent 客户端"},
		{"Codex-CLI/0.5", "api", "AI Agent 客户端"},
		{"OpenAI-Python/1.0", "api", "AI Agent 客户端"},
		{"Anthropic-SDK/0.25", "api", "AI Agent 客户端"},
		{"curl/8.6.0", "api", "curl 命令行"},
		{"python-requests/2.32.3", "api", "Python 客户端"},
		{"Python/3.12 aiohttp/3.10", "api", "Python 客户端"},
		{"python-httpx/0.27.0", "api", "Python 客户端"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36", "komga", "Windows · Chrome"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36 Edg/128.0.0.0", "komga", "Windows · Edge"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15", "komga", "macOS · Safari"},
		{"Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0", "komga", "Linux · Firefox"},
		{"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Mobile Safari/537.36", "komga", "Android · Chrome"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1", "komga", "iOS · Safari"},
		{"CustomReader/1.0", "opds", "OPDS 阅读器"},
		{"CustomSync/1.0", "komga", "外部客户端"},
		{"", "api", "外部客户端"},
	}
	for _, tc := range cases {
		if got := DefaultClientConnectionLabel(tc.ua, tc.pathKind); got != tc.want {
			t.Errorf("DefaultClientConnectionLabel(%q, %q) = %q, want %q", tc.ua, tc.pathKind, got, tc.want)
		}
	}
}

func TestClientConnectionsStoreLifecycleAndCascade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "client-conns.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	alice, err := s.CreateUser(ctx, CreateUserInput{Username: "alice", Password: "test-password", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.CreateUser(ctx, CreateUserInput{Username: "bob", Password: "test-password", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}

	_, key1, err := s.CreateAPIKeyForUser(ctx, alice.ID, "Mihon Key")
	if err != nil {
		t.Fatal(err)
	}
	_, keyScript, err := s.CreateAPIKeyForUser(ctx, alice.ID, "Bangumi 油猴脚本 (2026-12-05)")
	if err != nil {
		t.Fatal(err)
	}
	_, bobKey, err := s.CreateAPIKeyForUser(ctx, bob.ID, "Bob Key")
	if err != nil {
		t.Fatal(err)
	}

	// Long UTF-8 user-agent must be safely truncated without breaking runes.
	longUA := "Mihon/0.16 " + strings.Repeat("漫", 200)
	if err := s.RecordClientConnection(ctx, alice.ID, "apikey", key1.ID, "dev:phone-01", longUA, "komga"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordClientConnection(ctx, alice.ID, "apikey", keyScript.ID, "ua:script01", "Mozilla/5.0 Chrome/128.0", "userscript"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordClientConnection(ctx, alice.ID, "basic", "", "ua:koreader", "KOReader/2024.07", "opds"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordClientConnection(ctx, bob.ID, "apikey", bobKey.ID, "ua:bob01", "Komelia/0.9", "komga"); err != nil {
		t.Fatal(err)
	}

	aliceConns, err := s.ListClientConnectionsForUser(ctx, alice.ID)
	if err != nil || len(aliceConns) != 3 {
		t.Fatalf("alice connections = %+v err=%v", aliceConns, err)
	}
	var mihonConn, basicConn ClientConnection
	for _, c := range aliceConns {
		if c.APIKeyID == key1.ID {
			mihonConn = c
		}
		if c.AuthKind == "basic" {
			basicConn = c
		}
	}
	if mihonConn.ID == "" || !strings.HasPrefix(mihonConn.ID, "cc_") ||
		mihonConn.APIKeyName != "Mihon Key" || mihonConn.APIKeyPrefix != key1.KeyPrefix ||
		mihonConn.Label != "Mihon" || len(mihonConn.UserAgent) > 512 || !utf8.ValidString(mihonConn.UserAgent) {
		t.Fatalf("unexpected mihonConn: %+v", mihonConn)
	}
	if basicConn.ID == "" || basicConn.Label != "KOReader" || basicConn.APIKeyID != "" || basicConn.LastPathKind != "opds" {
		t.Fatalf("unexpected basicConn: %+v", basicConn)
	}

	// Custom label rename preserves APIKeyName/Prefix and survives reconnects.
	renamed, err := s.UpdateClientConnectionLabel(ctx, alice.ID, mihonConn.ID, "  我的主手机 Mihon  ")
	if err != nil || renamed.Label != "我的主手机 Mihon" || renamed.APIKeyName != "Mihon Key" || renamed.APIKeyPrefix != key1.KeyPrefix {
		t.Fatalf("UpdateClientConnectionLabel = %+v err=%v", renamed, err)
	}
	if err := s.RecordClientConnection(ctx, alice.ID, "apikey", key1.ID, "dev:phone-01", "Mihon/0.17.0", "api"); err != nil {
		t.Fatal(err)
	}
	afterReconnect, err := s.ListClientConnectionsForUser(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	var foundAfter ClientConnection
	for _, c := range afterReconnect {
		if c.ID == mihonConn.ID {
			foundAfter = c
		}
	}
	if foundAfter.Label != "我的主手机 Mihon" || foundAfter.UserAgent != "Mihon/0.17.0" || foundAfter.LastPathKind != "api" {
		t.Fatalf("reconnect overwrote custom label or missed metadata update: %+v", foundAfter)
	}

	// Validation & user isolation on UpdateClientConnectionLabel.
	if _, err := s.UpdateClientConnectionLabel(ctx, alice.ID, mihonConn.ID, strings.Repeat("名", 121)); !errors.Is(err, ErrInvalidDeviceLabel) {
		t.Fatalf("expected ErrInvalidDeviceLabel, got %v", err)
	}
	if _, err := s.UpdateClientConnectionLabel(ctx, bob.ID, mihonConn.ID, "Hijack"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for wrong user, got %v", err)
	}
	reset, err := s.UpdateClientConnectionLabel(ctx, alice.ID, mihonConn.ID, "   ")
	if err != nil || reset.Label != "Mihon" {
		t.Fatalf("blank label should reset to default: %+v err=%v", reset, err)
	}

	// Cascade delete on DeleteAPIKeyForUser.
	if err := s.DeleteAPIKeyForUser(ctx, alice.ID, key1.ID); err != nil {
		t.Fatal(err)
	}
	aliceConns, err = s.ListClientConnectionsForUser(ctx, alice.ID)
	if err != nil || len(aliceConns) != 2 {
		t.Fatalf("expected 2 connections after deleting key1, got %+v err=%v", aliceConns, err)
	}

	// Cascade delete on DeleteAPIKeysByNamePrefixForUser.
	if n, err := s.DeleteAPIKeysByNamePrefixForUser(ctx, alice.ID, "Bangumi 油猴脚本"); err != nil || n != 1 {
		t.Fatalf("DeleteAPIKeysByNamePrefixForUser = %d, %v", n, err)
	}
	aliceConns, err = s.ListClientConnectionsForUser(ctx, alice.ID)
	if err != nil || len(aliceConns) != 1 || aliceConns[0].AuthKind != "basic" {
		t.Fatalf("expected only basic connection after prefix delete, got %+v err=%v", aliceConns, err)
	}

	// Cascade delete on ResetUserPassword and DeleteUser.
	if err := s.ResetUserPassword(ctx, alice.ID, "new-password-123"); err != nil {
		t.Fatal(err)
	}
	aliceConns, err = s.ListClientConnectionsForUser(ctx, alice.ID)
	if err != nil || len(aliceConns) != 0 {
		t.Fatalf("expected 0 connections after ResetUserPassword, got %+v err=%v", aliceConns, err)
	}

	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	var bobRemaining int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM auth_client_connections WHERE user_id=?`, bob.ID).Scan(&bobRemaining); err != nil || bobRemaining != 0 {
		t.Fatalf("expected 0 connections for deleted bob, got %d (%v)", bobRemaining, err)
	}
}

func TestClientConnectionLabelKMReader(t *testing.T) {
	cases := []struct {
		ua   string
		kind string
		want string
	}{
		{"KMReader/1.4.0 (iPhone; iOS 18.0)", "komga", "KMReader"},
		{"kmreader-macos/0.9.2 CFNetwork/1498", "api", "KMReader"},
		{"Mozilla/5.0 KMReader/2.0", "komga", "KMReader"},
	}
	for _, tc := range cases {
		if got := DefaultClientConnectionLabel(tc.ua, tc.kind); got != tc.want {
			t.Fatalf("DefaultClientConnectionLabel(%q, %q) = %q, want %q", tc.ua, tc.kind, got, tc.want)
		}
	}
}
