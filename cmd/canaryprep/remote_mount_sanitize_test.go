package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestCanaryPrepSanitizesRemoteAccountsAndRegeneratesInstanceIdentity(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const origInstanceID = "11111111-1111-4111-8111-111111111111"
	mainPath := filepath.Join(srcDir, mainDBFilename)
	store, err := database.OpenWithOptions(mainPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("open source store: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO remote_accounts(id, name, kind, base_url, auth_mode, username, secret, remote_instance_id, insecure_tls, rate_per_second, push_progress, created_at, updated_at)
		 VALUES('rm-ma-1', 'Upstream MA', 'mangaalpha', 'https://upstream-ma.example.invalid', 'api_key', 'upstream-user', 'real-api-key-secret', 'upstream-inst-1', 0, 6, 1, '` + now + `', '` + now + `'),
		       ('rm-suw-1', 'Upstream Suwayomi', 'suwayomi', 'http://suwayomi.example.invalid:4567', 'basic', 'suw-user', 'real-suw-password', '', 0, 6, 1, '` + now + `', '` + now + `')`,
		`INSERT INTO settings(key, value, updated_at) VALUES('` + database.SettingInstanceIdentityID + `', '` + origInstanceID + `', '` + now + `')
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			_ = store.Close()
			t.Fatalf("seed statement failed: %v", err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close source store: %v", err)
	}

	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{
		"prepare",
		"--src-data-dir", srcDir,
		"--dst-data-dir", dstDir,
		"--preserve-versions",
	}, &out, &errBuf); err != nil {
		t.Fatalf("prepare failed: %v\nstderr=%s", err, errBuf.String())
	}

	checkDB, err := openReadOnlySQLite(filepath.Join(dstDir, mainDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()

	rows, err := checkDB.QueryContext(ctx, `SELECT id, base_url, username, secret, push_progress FROM remote_accounts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id, baseURL, username, secret string
		var pushProgress int
		if err := rows.Scan(&id, &baseURL, &username, &secret, &pushProgress); err != nil {
			t.Fatal(err)
		}
		count++
		if baseURL != "http://127.0.0.1:1/disabled" || username != "" || secret != "" || pushProgress != 0 {
			t.Fatalf("remote_accounts[%s] not sanitized: base_url=%q username=%q secret=%q push_progress=%d",
				id, baseURL, username, secret, pushProgress)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("expected 2 sanitized remote_accounts rows, got %d", count)
	}

	gotInstID, err := queryKV(ctx, checkDB, "settings", "key", "value", database.SettingInstanceIdentityID)
	if err != nil {
		t.Fatalf("query instance_identity_id: %v", err)
	}
	uuidV4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !uuidV4.MatchString(gotInstID) || gotInstID == origInstanceID {
		t.Fatalf("sandbox instance_identity_id=%q must be a regenerated UUIDv4 distinct from %q", gotInstID, origInstanceID)
	}
}
