package bangumi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestLegacyArchiveAutoUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       string
		wantLegacy bool
		managed    bool
		fail       bool
		delay      time.Duration
	}{
		{name: "v4 same dump upgrades", edit: `UPDATE meta SET value='4' WHERE key='import_format_version'`, wantLegacy: true, managed: true},
		{name: "failed attempt with anonymous legacy dump", edit: `DELETE FROM meta WHERE key IN ('import_format_version','dump_name','dump_created_at','dump_digest')`, wantLegacy: true, fail: true},
		{name: "v5 same dump upgrades", edit: `UPDATE meta SET value='5' WHERE key='import_format_version'`, wantLegacy: true},
		{name: "v6 without offprints", edit: `
DELETE FROM meta WHERE key='tankobon_relation_count';
DELETE FROM bgm_subject_relations`},
		{name: "new installation"},
		{name: "shutdown during delay", edit: `UPDATE meta SET value='4' WHERE key='import_format_version'`, wantLegacy: true, delay: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			store, err := database.Open(filepath.Join(dir, "main.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			dumpPath := filepath.Join(dir, "fixture.zip")
			writeSyntheticBangumiZip(t, dumpPath)
			dump, err := os.ReadFile(dumpPath)
			if err != nil {
				t.Fatal(err)
			}
			dumpSum := sha256.Sum256(dump)
			dumpDigest := "sha256:" + hex.EncodeToString(dumpSum[:])
			if tc.name != "new installation" {
				index, err := NewArchiveIndex(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := index.ImportFromZipFileWithDigest(ctx, dumpPath, "fixture.zip", "2025-01-01T00:00:00Z", dumpDigest); err != nil {
					t.Fatal(err)
				}
				if err := index.Close(); err != nil {
					t.Fatal(err)
				}
				if tc.edit != "" {
					editLocalArchive(t, dir, tc.edit)
				}
			}
			if tc.managed {
				if err := store.SetSetting(ctx, settingArchiveMetadataManaged, "true"); err != nil {
					t.Fatal(err)
				}
			}

			var manifestCalls, downloadCalls atomic.Int32
			newService := func() *Service {
				t.Helper()
				svc, err := NewService(store, dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				svc.archive.SetMetaURL("https://archive.example/latest.json")
				mock := &http.Client{Transport: matchingTransport(func(req *http.Request) (*http.Response, error) {
					var payload []byte
					switch req.URL.Path {
					case "/latest.json":
						manifestCalls.Add(1)
						if tc.fail {
							return nil, errors.New("offline fixture transport")
						}
						payload, _ = json.Marshal(latestDumpMeta{
							Name: "fixture.zip", CreatedAt: "2025-01-01T00:00:00Z",
							BrowserDownloadURL: "https://archive.example/dump.zip",
							Digest:             dumpDigest,
							Size:               int64(len(dump)),
						})
					case "/dump.zip":
						downloadCalls.Add(1)
						payload = dump
					default:
						t.Errorf("unexpected archive request %s", req.URL.Path)
						return nil, errors.New("unexpected archive request")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload))}, nil
				})}
				if tc.managed {
					svc.SetMetadataArchiveClient(func(context.Context) *http.Client { return mock })
				} else {
					svc.archive.clientMu.Lock()
					svc.archive.httpClient = mock
					svc.archive.clientMu.Unlock()
				}
				t.Cleanup(func() { _ = svc.Close() })
				return svc
			}

			svc := newService()
			legacy, signature := svc.archive.NeedsLegacyFormatUpgrade()
			if legacy != tc.wantLegacy || (signature != "") != tc.wantLegacy {
				t.Fatalf("legacy detection = %t, %q", legacy, signature)
			}
			if tc.fail && signature != "legacy:5" {
				t.Fatalf("anonymous legacy signature = %q", signature)
			}
			svc.StartLegacyArchiveAutoUpgrade(tc.delay)
			svc.StartLegacyArchiveAutoUpgrade(tc.delay)
			if tc.delay == 0 {
				svc.archiveWorkers.Wait()
			}
			status := svc.ArchiveStatus()
			if err := svc.Close(); err != nil {
				t.Fatal(err)
			}
			marked, err := store.GetSetting(ctx, settingArchiveLegacyUpgradeAttempt)
			if tc.wantLegacy && tc.delay == 0 {
				if err != nil || marked != signature || manifestCalls.Load() != 1 {
					t.Fatalf("attempt marker = %q, %v, manifest calls = %d", marked, err, manifestCalls.Load())
				}
				if tc.fail {
					if status.LastCheckResult != "failed" || downloadCalls.Load() != 0 {
						t.Fatalf("failed update status = %+v, downloads = %d", status, downloadCalls.Load())
					}
				} else {
					if status.LastCheckResult != "updated" || status.NeedsTankobonReimport || downloadCalls.Load() != 1 {
						t.Fatalf("upgraded status = %+v, downloads = %d", status, downloadCalls.Load())
					}
					// A restored v4 index with the same dump signature must also
					// respect the attempt already recorded in the main database.
					editLocalArchive(t, dir, tc.edit)
				}
			} else if !errors.Is(err, sql.ErrNoRows) || manifestCalls.Load() != 0 || downloadCalls.Load() != 0 {
				t.Fatalf("unexpected marker or request: setting=%q err=%v manifest=%d download=%d", marked, err, manifestCalls.Load(), downloadCalls.Load())
			}

			restarted := newService()
			priorCalls := manifestCalls.Load()
			restarted.StartLegacyArchiveAutoUpgrade(tc.delay)
			if tc.delay == 0 {
				restarted.archiveWorkers.Wait()
			} else if err := restarted.Close(); err != nil {
				t.Fatal(err)
			}
			if manifestCalls.Load() != priorCalls {
				t.Fatalf("restart repeated attempt, manifest calls %d -> %d", priorCalls, manifestCalls.Load())
			}
		})
	}
}

func editLocalArchive(t *testing.T, dir, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "bangumi-archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

type syncedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLocalArchiveUpgradeLogsDurationMS(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dumpPath := filepath.Join(dir, "fixture.zip")
	writeSyntheticBangumiZip(t, dumpPath)

	initial, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.ImportFromZipFileWithDigest(ctx, dumpPath, "fixture.zip", "2025-01-01T00:00:00Z", ""); err != nil {
		t.Fatal(err)
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}

	// Degrade terms_schema_version to trigger local upgrade transaction on reopen.
	editLocalArchive(t, dir, `UPDATE meta SET value='5' WHERE key='terms_schema_version'`)

	var logs syncedLogBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	reopened, err := NewArchiveIndex(dir, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := reopened.WaitForBackgroundTasks(waitCtx); err != nil {
		t.Fatalf("WaitForBackgroundTasks: %v", err)
	}

	var found bool
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if rec["msg"] != "Bangumi offline index upgraded locally" {
			continue
		}
		found = true
		scanMS, ok := rec["scan_ms"].(float64)
		if !ok || scanMS < 0 {
			t.Fatalf("expected scan_ms >= 0, got %v in %s", rec["scan_ms"], line)
		}
		dur, ok := rec["duration_ms"].(float64)
		if !ok || dur < max(1.0, scanMS) {
			t.Fatalf("expected duration_ms >= max(1, scan_ms=%.0f), got %v in %s", scanMS, rec["duration_ms"], line)
		}
	}
	if !found {
		t.Fatalf("expected structured log %q, got:\n%s", "Bangumi offline index upgraded locally", logs.String())
	}
}
