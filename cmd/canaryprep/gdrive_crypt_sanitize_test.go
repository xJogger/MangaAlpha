package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestCanaryPrepSanitizesGDriveAccountsAndLibraryCryptSecrets(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	mainPath := filepath.Join(srcDir, mainDBFilename)
	store, err := database.OpenWithOptions(mainPath, database.OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatalf("open source store: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO gdrive_accounts(id, name, auth_mode, email, client_id, client_secret, token_json, team_drive_id, rate_per_second, created_at, updated_at)
		 VALUES('gd-1', 'Remote GD', 'oauth', 'owner-secret@example.invalid', 'gd-client-id-secret', 'gd-client-secret-val', '{"access_token":"gd-tok-secret","refresh_token":"gd-ref-secret"}', '', 8, '` + now + `', '` + now + `')`,
		`INSERT INTO libraries(id, name, provider_type, root_cid, root_path, gdrive_account_id, enabled, crypt_enabled, crypt_password, crypt_password2, created_at, updated_at)
		 VALUES('lib-gd-crypt', 'GD Crypt', 'gdrive', 'gdrive:gd-1:/', '/', 'gd-1', 1, 1, 'obs-crypt-pw-1', 'obs-crypt-pw-2', '` + now + `', '` + now + `')`,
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

	var gdEmail, gdClientID, gdClientSecret, gdTokenJSON string
	if err := checkDB.QueryRowContext(ctx,
		`SELECT email, client_id, client_secret, token_json FROM gdrive_accounts WHERE id = 'gd-1'`,
	).Scan(&gdEmail, &gdClientID, &gdClientSecret, &gdTokenJSON); err != nil {
		t.Fatal(err)
	}
	if gdEmail != "" || gdClientID != "" || gdClientSecret != "" || gdTokenJSON != "" {
		t.Fatalf("gdrive_accounts not sanitized: email=%q client_id=%q client_secret=%q token_json=%q",
			gdEmail, gdClientID, gdClientSecret, gdTokenJSON)
	}

	var cryptPW, cryptPW2 string
	if err := checkDB.QueryRowContext(ctx,
		`SELECT crypt_password, crypt_password2 FROM libraries WHERE id = 'lib-gd-crypt'`,
	).Scan(&cryptPW, &cryptPW2); err != nil {
		t.Fatal(err)
	}
	if cryptPW != "" || cryptPW2 != "" {
		t.Fatalf("libraries crypt passwords not sanitized: pw=%q pw2=%q", cryptPW, cryptPW2)
	}
}
