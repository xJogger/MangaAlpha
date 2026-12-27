package bangumi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func TestArchiveIndexSQLiteSpecialPath(t *testing.T) {
	root := t.TempDir()
	dirName := "漫画 #1 %20 100%"
	if runtime.GOOS != "windows" {
		dirName += "?"
	}
	dir := filepath.Join(root, dirName)
	dump := filepath.Join(root, "fixture.zip")
	writeSyntheticBangumiZip(t, dump)

	index, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	ctx := t.Context()
	if err := index.ImportFromZipFile(ctx, dump, "fixture.zip", "2025-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if !index.Ready() {
		t.Fatal("archive index is not ready after import")
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}

	// Force a local terms upgrade on the next open to cover both URI modes.
	writer, err := sql.Open("sqlite", database.SQLiteFileURI(index.dbPath, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.ExecContext(ctx, "UPDATE meta SET value='0' WHERE key='terms_schema_version'")
	closeErr := writer.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("set old terms version: %v, close: %v", err, closeErr)
	}
	reopened, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !reopened.Ready() {
		t.Fatal("archive index is not ready after reopening")
	}
	subject, found, err := reopened.SubjectByID(ctx, 100)
	if err != nil || !found || subject.Name != "SLAM DUNK" {
		t.Fatalf("subject = %+v, found = %v, err = %v", subject, found, err)
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if err := reopened.WaitForBackgroundTasks(waitCtx); err != nil {
		t.Fatalf("WaitForBackgroundTasks: %v", err)
	}
	var schemaVersion string
	err = reopened.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='terms_schema_version'").Scan(&schemaVersion)
	if err != nil || schemaVersion != currentTermsSchemaVersion {
		t.Fatalf("upgraded terms version = %q, err = %v", schemaVersion, err)
	}
	var queryOnly int
	if err := reopened.db.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
		t.Fatalf("query_only = %d, err = %v", queryOnly, err)
	}
}

func TestArchiveIndexCountMetadata(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "fixture.zip")
	writeSyntheticBangumiZip(t, dump)
	ctx := t.Context()

	open := func() *ArchiveIndex {
		t.Helper()
		index, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = index.Close() })
		return index
	}
	check := func(index *ArchiveIndex, subjects int64, tankobons int) {
		t.Helper()
		if status := index.Status(); !status.Ready || status.SubjectCount != subjects || status.TankobonRelationCount != tankobons {
			t.Fatalf("archive counts = %+v, want %d subjects and %d tankobon relations", status, subjects, tankobons)
		}
	}
	metadata := func(index *ArchiveIndex, key string, want int64) {
		t.Helper()
		var got int64
		if err := index.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", key).Scan(&got); err != nil || got != want {
			t.Fatalf("metadata %s = %d, %v, want %d", key, got, err, want)
		}
	}

	index := open()
	for range 2 {
		if err := index.ImportFromZipFile(ctx, dump, "fixture.zip", "2025-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
		check(index, 5, 1)
		metadata(index, archiveSubjectCountKey, 5)
		metadata(index, archiveTankobonCountKey, 1)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}

	editLocalArchive(t, dir, `
DELETE FROM meta WHERE key='subject_count';
UPDATE meta SET value='-1' WHERE key='tankobon_relation_count';`)
	legacy := open()
	check(legacy, 5, 1)
	if err := legacy.WaitForBackgroundTasks(ctx); err != nil {
		t.Fatalf("WaitForBackgroundTasks(legacy): %v", err)
	}
	metadata(legacy, archiveSubjectCountKey, 5)
	metadata(legacy, archiveTankobonCountKey, 1)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	// Distinct valid values make a startup recount observable.
	editLocalArchive(t, dir, `
UPDATE meta SET value='6' WHERE key='subject_count';
UPDATE meta SET value='0' WHERE key='tankobon_relation_count';`)
	cached := open()
	check(cached, 6, 0)
	if err := cached.Close(); err != nil {
		t.Fatal(err)
	}

	editLocalArchive(t, dir, `
DELETE FROM meta WHERE key IN ('subject_count','tankobon_relation_count');
CREATE TRIGGER fixture_readonly_counts BEFORE INSERT ON meta
WHEN NEW.key IN ('subject_count','tankobon_relation_count')
BEGIN SELECT RAISE(ABORT, 'fixture prevents count backfill'); END;`)
	fallback := open()
	check(fallback, 5, 1)
	if err := fallback.WaitForBackgroundTasks(ctx); err != nil {
		t.Fatalf("WaitForBackgroundTasks(fallback): %v", err)
	}
	check(fallback, 5, 1)
	if err := fallback.Close(); err != nil {
		t.Fatal(err)
	}

	editLocalArchive(t, dir, `
DROP TRIGGER fixture_readonly_counts;
DROP TABLE bgm_subject_relations;`)
	upgraded := open()
	check(upgraded, 5, 0)
	if err := upgraded.WaitForBackgroundTasks(ctx); err != nil {
		t.Fatalf("WaitForBackgroundTasks(upgraded): %v", err)
	}
	check(upgraded, 5, 0)
	metadata(upgraded, archiveSubjectCountKey, 5)
	metadata(upgraded, archiveTankobonCountKey, 0)
}

func TestArchiveCustomSourceSSRFRejection(t *testing.T) {
	blockedURLs := []string{
		"http://10.0.0.1/latest.json",
		"http://172.16.0.1/latest.json",
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1/latest.json",
		"http://[::1]/latest.json",
		"http://localhost/latest.json",
		"http://127.1/latest.json",
		"http://0177.0.0.1/latest.json",
		"http://0x7f000001/latest.json",
		"http://2130706433/latest.json",
	}
	for _, raw := range blockedURLs {
		if _, err := ResolveArchiveSource(ArchiveSourceCustom, raw); !errors.Is(err, netguard.ErrSSRFBlocked) {
			t.Errorf("ResolveArchiveSource(custom, %q) err = %v, want ErrSSRFBlocked", raw, err)
		}
	}

	// Verify runOnlineUpdate rejects both blocked metaURL and blocked browser_download_url
	// even when a custom HTTP client override is supplied.
	idx, err := NewArchiveIndex(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	mockClient := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Path == "/latest.json" {
			_, _ = io.WriteString(w, `{"name":"ssrf.zip","browser_download_url":"http://10.0.0.2/dump.zip","digest":"sha256:`+strings.Repeat("a", 64)+`"}`)
			return w.Result(), nil
		}
		t.Fatalf("unexpected download request to blocked URL: %s", r.URL.String())
		return nil, errors.New("should not download")
	})}

	ctx, _, err := idx.beginOnlineUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.runOnlineUpdate(ctx, true, "http://10.0.0.1/latest.json", mockClient); !errors.Is(err, netguard.ErrSSRFBlocked) {
		t.Fatalf("blocked metaURL err = %v, want ErrSSRFBlocked", err)
	}

	ctx2, _, err := idx.beginOnlineUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.runOnlineUpdate(ctx2, true, "https://archive.example.test/latest.json", mockClient); !errors.Is(err, netguard.ErrSSRFBlocked) {
		t.Fatalf("blocked browser_download_url err = %v, want ErrSSRFBlocked", err)
	}
}

func TestArchiveDigestPolicyOfficialChineseAndCustom(t *testing.T) {
	dumpDir := t.TempDir()
	dumpPath := filepath.Join(dumpDir, "fixture.zip")
	writeSyntheticBangumiZip(t, dumpPath)
	dumpBytes, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(dumpBytes)
	validDigest := "sha256:" + hex.EncodeToString(sum[:])

	runWith := func(t *testing.T, metaURL, digest string, logger *slog.Logger) (int, error) {
		t.Helper()
		idx, err := NewArchiveIndex(t.TempDir(), logger)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()
		downloads := 0
		client := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if strings.HasSuffix(r.URL.Path, "latest.json") {
				_ = json.NewEncoder(w).Encode(latestDumpMeta{
					Name:               "fictional-dump.zip",
					BrowserDownloadURL: "https://archive.example.test/fictional-dump.zip",
					CreatedAt:          "2026-01-01T00:00:00Z",
					Digest:             digest,
					Size:               int64(len(dumpBytes)),
				})
				return w.Result(), nil
			}
			downloads++
			_, _ = w.Write(dumpBytes)
			return w.Result(), nil
		})}
		ctx, _, err := idx.beginOnlineUpdate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return downloads, idx.runOnlineUpdate(ctx, true, metaURL, client)
	}

	// 1. Official & Chinese sources MUST reject empty digest before downloading.
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"official", OfficialArchiveMetaURL},
		{"chinese", ChineseArchiveMetaURL},
	} {
		t.Run(tc.name+"_empty_digest_rejected", func(t *testing.T) {
			dl, err := runWith(t, tc.url, "", nil)
			if err == nil {
				t.Fatalf("%s source accepted empty digest", tc.name)
			}
			if dl != 0 {
				t.Fatalf("%s source downloaded archive despite missing digest (downloads=%d)", tc.name, dl)
			}
		})
	}

	// 2. Custom source allows empty digest with Warn log + diagnostics event.
	t.Run("custom_empty_digest_allowed_with_warn", func(t *testing.T) {
		rec, err := diagnostics.New(t.TempDir(), true)
		if err != nil {
			t.Fatal(err)
		}
		prevDiag := diagnostics.Default()
		diagnostics.SetDefault(rec)
		t.Cleanup(func() { diagnostics.SetDefault(prevDiag) })

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		dl, err := runWith(t, "https://mirror.example.test/latest.json", "", logger)
		if err != nil {
			t.Fatalf("custom source empty digest failed: %v", err)
		}
		if dl != 1 {
			t.Fatalf("downloads = %d, want 1", dl)
		}
		if !strings.Contains(logBuf.String(), "sha256") {
			t.Fatalf("expected warn log mentioning sha256, got %q", logBuf.String())
		}
		_, events := rec.Snapshot(50)
		foundWarn := false
		for _, ev := range events {
			if ev.Component == "bangumi" && ev.Stage == "bangumi_archive" && ev.Action == "digest_missing_custom" && ev.Level == diagnostics.LevelWarn {
				foundWarn = true
				break
			}
		}
		if !foundWarn {
			t.Fatalf("expected diagnostics Warn event digest_missing_custom, got %+v", events)
		}
	})

	// 3. Malformed digest MUST be rejected before downloading on ANY source (including custom).
	for _, bad := range []string{
		"md5:0123456789abcdef",
		"sha256:abcd",
		"sha256:" + strings.Repeat("z", 64),
	} {
		t.Run("custom_malformed_digest_"+bad[:min(12, len(bad))], func(t *testing.T) {
			dl, err := runWith(t, "https://mirror.example.test/latest.json", bad, nil)
			if err == nil || dl != 0 {
				t.Fatalf("malformed digest %q: err=%v downloads=%d, want error and 0 downloads", bad, err, dl)
			}
		})
	}

	// 4. Valid-format mismatched digest MUST be rejected after download.
	t.Run("custom_mismatched_digest_rejected", func(t *testing.T) {
		wrong := "sha256:" + strings.Repeat("0", 64)
		if wrong == validDigest {
			wrong = "sha256:" + strings.Repeat("1", 64)
		}
		dl, err := runWith(t, "https://mirror.example.test/latest.json", wrong, nil)
		if err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") || dl != 1 {
			t.Fatalf("mismatched digest: err=%v downloads=%d, want SHA256 mismatch after 1 download", err, dl)
		}
	})

	// 5. Official source with valid digest succeeds.
	t.Run("official_valid_digest_passes", func(t *testing.T) {
		dl, err := runWith(t, OfficialArchiveMetaURL, validDigest, nil)
		if err != nil || dl != 1 {
			t.Fatalf("official valid digest failed: err=%v downloads=%d", err, dl)
		}
	})
}

func TestArchiveDownloadSizeLimitAndTempCleanup(t *testing.T) {
	prevMax := maxArchiveDownloadBytes
	maxArchiveDownloadBytes = 256
	t.Cleanup(func() { maxArchiveDownloadBytes = prevMax })

	// 1. Pre-check rejects meta.Size > maxArchiveDownloadBytes before download.
	dir1 := t.TempDir()
	idx1, err := NewArchiveIndex(dir1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx1.Close()
	dlCalls := 0
	client1 := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.HasSuffix(r.URL.Path, "latest.json") {
			_ = json.NewEncoder(w).Encode(latestDumpMeta{
				Name:               "huge.zip",
				BrowserDownloadURL: "https://archive.example.test/huge.zip",
				Size:               1024,
			})
			return w.Result(), nil
		}
		dlCalls++
		return w.Result(), nil
	})}
	ctx1, _, err := idx1.beginOnlineUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx1.runOnlineUpdate(ctx1, true, "https://archive.example.test/latest.json", client1); err == nil || dlCalls != 0 {
		t.Fatalf("meta.Size pre-check: err=%v dlCalls=%d, want error and 0 downloads", err, dlCalls)
	}

	// 2. Streaming download cap aborts and cleans up temp file when server omits size/Content-Length.
	dir2 := t.TempDir()
	idx2, err := NewArchiveIndex(dir2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx2.Close()
	client2 := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "latest.json") {
			w := httptest.NewRecorder()
			_ = json.NewEncoder(w).Encode(latestDumpMeta{
				Name:               "stream-huge.zip",
				BrowserDownloadURL: "https://archive.example.test/stream-huge.zip",
				Size:               0,
			})
			return w.Result(), nil
		}
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: -1,
			Body:          io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("A"), 1024))),
		}, nil
	})}
	ctx2, _, err := idx2.beginOnlineUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx2.runOnlineUpdate(ctx2, true, "https://archive.example.test/latest.json", client2); err == nil || !strings.Contains(err.Error(), "exceeded limit") {
		t.Fatalf("streaming limit err = %v, want exceeded limit", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir2, ".bangumi-dump-download.zip")); !os.IsNotExist(statErr) {
		t.Fatalf("expected temp zip cleaned up, statErr=%v", statErr)
	}
}

func TestStreamZipLinesBombAndLineLimits(t *testing.T) {
	makeZip := func(t *testing.T, content []byte) *zip.File {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.CreateHeader(&zip.FileHeader{
			Name:   "subject.jsonlines",
			Method: zip.Deflate,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		return zr.File[0]
	}

	prevEntry := maxArchiveZipEntryBytes
	prevLine := maxArchiveZipLineBytes
	t.Cleanup(func() {
		maxArchiveZipEntryBytes = prevEntry
		maxArchiveZipLineBytes = prevLine
	})

	// 1. Declared uncompressed size exceeds limit -> rejected before reading.
	maxArchiveZipEntryBytes = 512
	maxArchiveZipLineBytes = 1024
	zfBig := makeZip(t, bytes.Repeat([]byte("{\"id\":1}\n"), 100))
	if err := streamZipLines(t.Context(), zfBig, func([]byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("declared oversized entry err = %v, want exceeds limit", err)
	}

	// 2. Spoofed small UncompressedSize header in a DEFLATE zip bomb with actual stream
	//    exceeding maxArchiveZipEntryBytes -> rejected immediately by io.LimitedReader.
	var bombBuf bytes.Buffer
	zwBomb := zip.NewWriter(&bombBuf)
	bw, err := zwBomb.CreateHeader(&zip.FileHeader{Name: "subject.jsonlines", Method: zip.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bw.Write(bytes.Repeat([]byte("{\"id\":1}\n"), 200)); err != nil {
		t.Fatal(err)
	}
	if err := zwBomb.Close(); err != nil {
		t.Fatal(err)
	}
	rawBomb := bombBuf.Bytes()
	cdOff := bytes.Index(rawBomb, []byte{'P', 'K', 1, 2})
	if cdOff < 0 || cdOff+28 > len(rawBomb) {
		t.Fatal("failed to locate central directory header in synthetic zip bomb")
	}
	// Overwrite Central Directory UncompressedSize (offset +24, uint32 LE) with 10 bytes.
	rawBomb[cdOff+24] = 10
	rawBomb[cdOff+25] = 0
	rawBomb[cdOff+26] = 0
	rawBomb[cdOff+27] = 0
	zrBomb, err := zip.NewReader(bytes.NewReader(rawBomb), int64(len(rawBomb)))
	if err != nil {
		t.Fatal(err)
	}
	if zrBomb.File[0].UncompressedSize64 != 10 {
		t.Fatalf("spoofed UncompressedSize64 = %d, want 10", zrBomb.File[0].UncompressedSize64)
	}
	if err := streamZipLines(t.Context(), zrBomb.File[0], func([]byte) error { return nil }); err == nil {
		t.Fatal("expected spoofed oversized zip bomb stream to fail")
	}

	// 2b. Direct LimitedReader overrun check (independent of ZIP header integrity).
	overrun := bytes.Repeat([]byte("{\"id\":1}\n"), 200)
	if err := streamBoundedLines(t.Context(), "subject.jsonlines", bytes.NewReader(overrun), 512, 1024, func([]byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "decompressed size exceeds limit") {
		t.Fatalf("streamBoundedLines overrun err = %v, want decompressed size exceeds limit", err)
	}

	// 3. Single line without newline exceeding maxArchiveZipLineBytes -> rejected cleanly.
	maxArchiveZipEntryBytes = 4096
	maxArchiveZipLineBytes = 128
	zfLongLine := makeZip(t, bytes.Repeat([]byte("X"), 512))
	if err := streamZipLines(t.Context(), zfLongLine, func([]byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "line 1 exceeds limit") {
		t.Fatalf("oversized single line err = %v, want line 1 exceeds limit", err)
	}

	// 4. Valid multi-line file within both limits succeeds.
	var lines int
	zfValid := makeZip(t, []byte("{\"id\":1}\n{\"id\":2}\n"))
	if err := streamZipLines(t.Context(), zfValid, func([]byte) error { lines++; return nil }); err != nil || lines != 2 {
		t.Fatalf("valid zip stream: lines=%d err=%v, want 2 nil", lines, err)
	}
}

func TestArchiveIndexCloseDrainsUpdateAndBlocksReopen(t *testing.T) {
	dir := t.TempDir()
	dumpPath := filepath.Join(dir, "fixture.zip")
	writeSyntheticBangumiZip(t, dumpPath)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFile(t.Context(), dumpPath, "fixture.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	released := make(chan struct{})
	blockingClient := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		close(released)
		return nil, r.Context().Err()
	})}

	updateCtx, _, err := idx.beginOnlineUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var runWG sync.WaitGroup
	runWG.Add(1)
	go func() {
		defer runWG.Done()
		_ = idx.runOnlineUpdate(updateCtx, true, "https://archive.example.test/latest.json", blockingClient)
	}()

	<-entered
	if err := idx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel and drain in-flight runOnlineUpdate")
	}
	runWG.Wait()

	// Closed index must reject new updates and never resurrect via openExistingIfPresent.
	if _, _, err := idx.beginOnlineUpdate(context.Background()); err == nil {
		t.Fatal("expected beginOnlineUpdate after Close to fail")
	}
	idx.openExistingIfPresent()
	idx.mu.RLock()
	dbAfter := idx.db
	ftsAfter := idx.ftsDB
	idx.mu.RUnlock()
	if dbAfter != nil || ftsAfter != nil || idx.Ready() {
		t.Fatalf("openExistingIfPresent resurrected closed ArchiveIndex: db=%v fts=%v ready=%v", dbAfter, ftsAfter, idx.Ready())
	}
}

func TestArchiveIndexIncrementalV5ToV6UnicodeUpgrade(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bangumi-archive.db")

	// Construct a v5 archive containing:
	// - subject 1001: clean NFC title (must remain untouched, verified via sentinel term_key)
	// - subject 1002: NFD voiced kana in name ("ホ\u3099シノカ\u3099クエン") with stale dirty key
	// - subject 1003: halfwidth katakana in name ("ｱｵｿﾞﾗ学園") with stale dirty key
	// - subject 1004: Kangxi radical in alias ("⼀番星物语", U+2F00) with stale dirty key
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	nfdTitle := "ホ\u3099シノカ\u3099クエン"
	hwTitle := "ｱｵｿﾞﾗ学園"
	kangxiAlias := `[{"label":"别名","title":"⼀番星物语"}]`

	_, err = db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES
  ('terms_schema_version','5'),
  ('import_format_version','6'),
  ('dump_name','v5-fictional.zip'),
  ('dump_digest','sha256:1111111111111111111111111111111111111111111111111111111111111111'),
  ('imported_at','2026-01-01T00:00:00Z'),
  ('subject_count','4'),
  ('tankobon_relation_count','0');
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY, platform INTEGER NOT NULL, is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL, name_cn TEXT NOT NULL,
  summary TEXT NOT NULL, publisher TEXT NOT NULL, status TEXT NOT NULL,
  release_date TEXT NOT NULL, total_volumes INTEGER, total_episodes INTEGER,
  score REAL, rank INTEGER NOT NULL, genres_json TEXT NOT NULL, tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL, aliases_json TEXT NOT NULL, isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL, subject_id INTEGER NOT NULL, is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL, relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL, sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id      int64
		name    string
		nameCN  string
		aliases string
	}{
		{1001, "青空物语", "青空物语", "[]"},
		{1002, nfdTitle, "星野学园", "[]"},
		{1003, hwTitle, "苍穹学园", "[]"},
		{1004, "星辰物语", "星辰物语", kangxiAlias},
	} {
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(id,platform,is_series,is_nsfw,name,name_cn,summary,publisher,status,release_date,rank,genres_json,tags_json,authors_json,aliases_json)
VALUES(?,1001,1,0,?,?,'','','ONGOING','2024-01-01',0,'[]','[]','[]',?)`,
			row.id, row.name, row.nameCN, row.aliases); err != nil {
			t.Fatal(err)
		}
	}
	// Seed pre-v6 terms: clean subject gets a sentinel key to prove incremental upgrade did NOT delete all bgm_terms;
	// dirty subjects get stale pre-v6 keys that MUST be removed and replaced with canonical keys.
	if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES
  ('青空物语', 1001, 1),
  ('__v5_clean_sentinel__', 1001, 0),
  ('stale_nfd_key', 1002, 1),
  ('stale_hw_key', 1003, 1),
  ('stale_kangxi_key', 1004, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	if !idx.Ready() {
		t.Fatal("expected archive index immediately ready while v5->v6 upgrade runs asynchronously")
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
		t.Fatalf("WaitForBackgroundTasks: %v", err)
	}

	// 1. Verify schema bumped to "6".
	var ver string
	if err := idx.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='terms_schema_version'`).Scan(&ver); err != nil || ver != "6" {
		t.Fatalf("terms_schema_version = %q err=%v, want 6", ver, err)
	}

	// 2. Clean subject 1001 sentinel survived (proves incremental temp-table path, NOT full DELETE FROM bgm_terms).
	var sentinelCount int
	if err := idx.db.QueryRowContext(ctx, `SELECT count(*) FROM bgm_terms WHERE subject_id=1001 AND term_key='__v5_clean_sentinel__'`).Scan(&sentinelCount); err != nil || sentinelCount != 1 {
		t.Fatalf("clean subject sentinel count = %d err=%v, want 1", sentinelCount, err)
	}

	// 3. Stale dirty keys were deleted and canonical keys were inserted.
	for _, stale := range []string{"stale_nfd_key", "stale_hw_key", "stale_kangxi_key"} {
		var c int
		if err := idx.db.QueryRowContext(ctx, `SELECT count(*) FROM bgm_terms WHERE term_key=?`, stale).Scan(&c); err != nil || c != 0 {
			t.Fatalf("stale key %q still present: count=%d err=%v", stale, c, err)
		}
	}
	for _, want := range []struct {
		key string
		id  int64
	}{
		{NormalizeMatchKey("ボシノガクエン"), 1002},
		{NormalizeMatchKey("アオゾラ学園"), 1003},
		{NormalizeMatchKey("一番星物语"), 1004},
	} {
		var c int
		if err := idx.db.QueryRowContext(ctx, `SELECT count(*) FROM bgm_terms WHERE term_key=? AND subject_id=?`, want.key, want.id).Scan(&c); err != nil || c != 1 {
			t.Fatalf("canonical key %q for subject %d missing: count=%d err=%v", want.key, want.id, c, err)
		}
	}

	// 4. primaryTitleOwners reflects repaired canonical keys cleanly.
	owners := idx.getPrimaryTitleOwners(ctx, idx.db)
	if got := owners[NormalizeMatchKey("ボシノガクエン")]; got != 1002 {
		t.Fatalf("primaryTitleOwners[ボシノガクエン] = %d, want 1002", got)
	}
	if got := owners[NormalizeMatchKey("アオゾラ学園")]; got != 1003 {
		t.Fatalf("primaryTitleOwners[アオゾラ学園] = %d, want 1003", got)
	}

	// 5. Companion FTS builds with |t6| signature.
	idx.mu.RLock()
	ftsSig := idx.ftsSig
	idx.mu.RUnlock()
	if !strings.Contains(ftsSig, "|t6|") {
		t.Fatalf("companion FTS signature = %q, want substring |t6|", ftsSig)
	}
}

func seedV5ArchiveWithRelationsFixture(t *testing.T, dbPath string, extraPairs int) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	totalSubjects := 6 + extraPairs*2
	totalTankobons := 2 + extraPairs
	_, err = db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES
  ('terms_schema_version','5'),
  ('import_format_version','6'),
  ('dump_name','v5-async-fixture.zip'),
  ('dump_digest','sha256:2222222222222222222222222222222222222222222222222222222222222222'),
  ('imported_at','2026-01-01T00:00:00Z'),
  ('subject_count',?),
  ('tankobon_relation_count',?);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY, platform INTEGER NOT NULL, is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL, name_cn TEXT NOT NULL,
  summary TEXT NOT NULL, publisher TEXT NOT NULL, status TEXT NOT NULL,
  release_date TEXT NOT NULL, total_volumes INTEGER, total_episodes INTEGER,
  score REAL, rank INTEGER NOT NULL, genres_json TEXT NOT NULL, tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL, aliases_json TEXT NOT NULL, isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL, subject_id INTEGER NOT NULL, is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL, relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL, sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
`, totalSubjects, totalTankobons)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	insSubj, err := tx.PrepareContext(ctx, `
INSERT INTO bgm_subjects(id,platform,is_series,is_nsfw,name,name_cn,summary,publisher,status,release_date,rank,genres_json,tags_json,authors_json,aliases_json,isbn)
VALUES(?,1001,?,0,?,?,?,?, 'ONGOING','2024-01-01',0,'[]','[]','[]',?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer insSubj.Close()

	baseRows := []struct {
		id       int64
		isSeries int
		name     string
		nameCN   string
		summary  string
		aliases  string
		isbn     string
	}{
		{1001, 1, "青空物语", "青空物语", "干净系列简介", "[]", ""},
		{1002, 1, "ホ\u3099シノカ\u3099クエン", "星野学园", "NFD浊点系列简介", "[]", ""},
		{1003, 1, "ｱｵｿﾞﾗ学園", "苍穹学园", "半角片假名系列简介", "[]", ""},
		{1004, 1, "星辰物语", "星辰物语", "康熙部首别名系列简介", `[{"label":"别名","title":"⼀番星物语"}]`, ""},
		// Child tankobons of 1001; 1011 deliberately includes NFD characters to prove
		// child tankobons are NEVER indexed into bgm_terms during v5->v6 upgrade!
		{1011, 0, "ホ\u3099シノ単行本1", "青空物语 (1)", "第一卷简介", "[]", "978-4-00-001011-1"},
		{1012, 0, "青空物语 (2)", "青空物语 (2)", "第二卷简介", "[]", "978-4-00-001012-8"},
	}
	for _, r := range baseRows {
		if _, err := insSubj.ExecContext(ctx, r.id, r.isSeries, r.name, r.nameCN, r.summary, "测试出版社", r.aliases, r.isbn); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id,relation_type,related_subject_id,sort_order) VALUES
  (1001, 1003, 1011, 1),
  (1001, 1003, 1012, 2);
INSERT INTO bgm_terms(term_key,subject_id,is_primary) VALUES
  ('青空物语', 1001, 1),
  ('__v5_clean_sentinel__', 1001, 0),
  ('stale_nfd_key', 1002, 1),
  ('stale_hw_key', 1003, 1),
  ('stale_kangxi_key', 1004, 0);`); err != nil {
		t.Fatal(err)
	}

	insTerm, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO bgm_terms(term_key,subject_id,is_primary) VALUES(?,?,1)`)
	if err != nil {
		t.Fatal(err)
	}
	defer insTerm.Close()
	insRel, err := tx.PrepareContext(ctx, `INSERT INTO bgm_subject_relations(subject_id,relation_type,related_subject_id,sort_order) VALUES(?,1003,?,1)`)
	if err != nil {
		t.Fatal(err)
	}
	defer insRel.Close()

	for i := 0; i < extraPairs; i++ {
		sid := int64(20000 + i*2)
		cid := sid + 1
		sName := "合成系列" + string(rune('A'+(i%26))) + "_" + strings.Repeat("甲", 1) + "_" + time.Unix(int64(i), 0).UTC().Format("150405")
		if _, err := insSubj.ExecContext(ctx, sid, 1, sName, sName, "简介", "出版社", "[]", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := insSubj.ExecContext(ctx, cid, 0, sName+" (1)", sName+" (1)", "卷简介", "出版社", "[]", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := insTerm.ExecContext(ctx, NormalizeMatchKey(sName), sid); err != nil {
			t.Fatal(err)
		}
		if _, err := insRel.ExecContext(ctx, sid, cid); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestNewArchiveIndexStartupNonBlockingAndAsyncUpgrade(t *testing.T) {
	ctx := t.Context()

	t.Run("v5_async_upgrade_concurrent_reads_and_integrity", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bangumi-archive.db")
		seedV5ArchiveWithRelationsFixture(t, dbPath, 200)

		start := time.Now()
		idx, err := NewArchiveIndex(dir, nil)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("NewArchiveIndex: %v", err)
		}
		defer idx.Close()

		if elapsed >= 100*time.Millisecond {
			t.Fatalf("NewArchiveIndex blocked startup for %v (want < 100ms)", elapsed)
		}
		if st := idx.Status(); !st.Ready || !idx.Ready() {
			t.Fatalf("expected index immediately ready on startup: status=%+v ready=%v", st, idx.Ready())
		}

		// Hammer all read methods concurrently under -race while Phase 1 scan,
		// Phase 2 exclusive hot-swap, and companion FTS build run in the background.
		var wg sync.WaitGroup
		errCh := make(chan error, 16)
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 40; i++ {
					if !idx.Ready() {
						errCh <- errors.New("idx.Ready() flickered to false during async upgrade")
						return
					}
					if hits, err := idx.Search(ctx, ParseSeriesName("青空物语"), false, 5); err != nil || len(hits) == 0 || hits[0].ID != 1001 {
						errCh <- errors.New("concurrent Search(青空物语) failed during async upgrade")
						return
					}
					if cand, ok, err := idx.SubjectByID(ctx, 1001); err != nil || !ok || cand.Name != "青空物语" {
						errCh <- errors.New("concurrent SubjectByID(1001) failed during async upgrade")
						return
					}
					if sum, ok, err := idx.SummaryByID(ctx, 1001); err != nil || !ok || sum != "干净系列简介" {
						errCh <- errors.New("concurrent SummaryByID(1001) failed during async upgrade")
						return
					}
					if vols, ok, err := idx.Tankobons(ctx, 1001); err != nil || !ok || len(vols) != 2 {
						errCh <- errors.New("concurrent Tankobons(1001) failed during async upgrade")
						return
					}
					if cnts, err := idx.CountLinkedTankobonsBatch(ctx, []int64{1001}); err != nil || cnts[1001] != 2 {
						errCh <- errors.New("concurrent CountLinkedTankobonsBatch(1001) failed during async upgrade")
						return
					}
					if rels, ok, err := idx.bookRelations(ctx, 1001, true); err != nil || !ok || len(rels.Tankobons) != 2 {
						errCh <- errors.New("concurrent bookRelations(1001) failed during async upgrade")
						return
					}
					_ = idx.Status()
				}
			}()
		}

		waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Second)
		defer cancelWait()
		if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
			t.Fatalf("WaitForBackgroundTasks: %v", err)
		}
		wg.Wait()
		close(errCh)
		for e := range errCh {
			t.Fatalf("concurrent read failure during async upgrade: %v", e)
		}

		// Verify post-upgrade schema version, reverse covering index, incremental sentinel,
		// repaired Unicode search, child tankobon exclusion, and PRAGMA quick_check.
		roDB, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
		if err != nil {
			t.Fatal(err)
		}
		defer roDB.Close()

		var ver string
		if err := roDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='terms_schema_version'`).Scan(&ver); err != nil || ver != "6" {
			t.Fatalf("terms_schema_version = %q err=%v, want 6", ver, err)
		}
		var revIdxCount int
		if err := roDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_bgm_subject_relations_rel'`).Scan(&revIdxCount); err != nil || revIdxCount != 1 {
			t.Fatalf("idx_bgm_subject_relations_rel count = %d err=%v, want 1", revIdxCount, err)
		}
		var sentinelCount int
		if err := roDB.QueryRowContext(ctx, `SELECT count(*) FROM bgm_terms WHERE subject_id=1001 AND term_key='__v5_clean_sentinel__'`).Scan(&sentinelCount); err != nil || sentinelCount != 1 {
			t.Fatalf("clean sentinel count = %d err=%v, want 1", sentinelCount, err)
		}
		for _, childID := range []int64{1011, 1012} {
			var childTerms int
			if err := roDB.QueryRowContext(ctx, `SELECT count(*) FROM bgm_terms WHERE subject_id=?`, childID).Scan(&childTerms); err != nil || childTerms != 0 {
				t.Fatalf("child tankobon %d leaked into bgm_terms: count=%d err=%v", childID, childTerms, err)
			}
		}
		var quickCheck string
		if err := roDB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&quickCheck); err != nil || quickCheck != "ok" {
			t.Fatalf("PRAGMA quick_check = %q err=%v, want ok", quickCheck, err)
		}

		// Search repaired NFD / halfwidth / Kangxi subjects via public Search API.
		for _, want := range []struct {
			query string
			id    int64
		}{
			{"ボシノガクエン", 1002},
			{"アオゾラ学園", 1003},
			{"一番星物语", 1004},
		} {
			hits, err := idx.Search(ctx, ParseSeriesName(want.query), false, 5)
			if err != nil || len(hits) == 0 || hits[0].ID != want.id {
				t.Fatalf("Search(%q) = %+v err=%v, want top ID %d", want.query, hits, err, want.id)
			}
		}

		if !idx.FTSReady() {
			t.Fatal("expected companion FTS ready after WaitForBackgroundTasks")
		}
	})

	t.Run("v6_missing_reverse_index_async_backfill", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bangumi-archive.db")
		seedV5ArchiveWithRelationsFixture(t, dbPath, 10)
		editLocalArchive(t, dir, `UPDATE meta SET value='6' WHERE key='terms_schema_version'`)

		start := time.Now()
		idx, err := NewArchiveIndex(dir, nil)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()
		if elapsed >= 100*time.Millisecond {
			t.Fatalf("NewArchiveIndex blocked for %v", elapsed)
		}
		if !idx.Ready() {
			t.Fatal("expected index ready immediately")
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
			t.Fatalf("WaitForBackgroundTasks: %v", err)
		}
		var revIdxCount int
		if err := idx.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_bgm_subject_relations_rel'`).Scan(&revIdxCount); err != nil || revIdxCount != 1 {
			t.Fatalf("v6 reverse index backfill failed: count=%d err=%v", revIdxCount, err)
		}
	})

	t.Run("readonly_file_graceful_degradation", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bangumi-archive.db")
		seedV5ArchiveWithRelationsFixture(t, dbPath, 10)
		if err := os.Chmod(dbPath, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dbPath, 0o600) })

		start := time.Now()
		idx, err := NewArchiveIndex(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("NewArchiveIndex on readonly db: %v", err)
		}
		defer idx.Close()
		if elapsed >= 100*time.Millisecond {
			t.Fatalf("NewArchiveIndex on readonly db took %v", elapsed)
		}
		if !idx.Ready() || !idx.Status().Ready {
			t.Fatalf("expected readonly archive ready immediately: ready=%v status=%+v", idx.Ready(), idx.Status())
		}

		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
			t.Fatalf("WaitForBackgroundTasks on readonly db: %v", err)
		}

		// After failed write degradation, a.db MUST be remounted and fully queryable!
		if !idx.Ready() {
			t.Fatal("readonly archive lost Ready() after failed background upgrade")
		}
		if hits, err := idx.Search(ctx, ParseSeriesName("青空物语"), false, 5); err != nil || len(hits) == 0 || hits[0].ID != 1001 {
			t.Fatalf("readonly Search(青空物语) = %+v err=%v", hits, err)
		}
		if cand, ok, err := idx.SubjectByID(ctx, 1001); err != nil || !ok || cand.Name != "青空物语" {
			t.Fatalf("readonly SubjectByID(1001) = %+v ok=%v err=%v", cand, ok, err)
		}
		if sum, ok, err := idx.SummaryByID(ctx, 1001); err != nil || !ok || sum != "干净系列简介" {
			t.Fatalf("readonly SummaryByID(1001) = %q ok=%v err=%v", sum, ok, err)
		}
		if vols, ok, err := idx.Tankobons(ctx, 1001); err != nil || !ok || len(vols) != 2 {
			t.Fatalf("readonly Tankobons(1001) = %+v ok=%v err=%v", vols, ok, err)
		}
	})

	t.Run("explain_query_plan_zero_correlated_and_index_hits", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bangumi-archive.db")
		seedV5ArchiveWithRelationsFixture(t, dbPath, 50)

		explain := func(t *testing.T, db *sql.DB, label, query string, args ...any) string {
			t.Helper()
			rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatalf("EXPLAIN QUERY PLAN [%s]: %v", label, err)
			}
			defer rows.Close()
			var lines []string
			for rows.Next() {
				var id, parent, notUsed int
				var detail string
				if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(lines, " | ")
			if strings.Contains(strings.ToUpper(plan), "CORRELATED") {
				t.Fatalf("[%s] query plan contains CORRELATED subquery: %s", label, plan)
			}
			return plan
		}

		const preloadSQL = `
SELECT r.related_subject_id
FROM bgm_subject_relations r
JOIN bgm_subjects p ON p.id = r.subject_id
WHERE r.relation_type = 1003 AND coalesce(p.is_series, 0) = 1`

		// 1. Before reverse covering index exists (v5 DB during Phase 1): zero CORRELATED!
		db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		beforePlan := explain(t, db, "preloadChildTankobonIDs_pre_index", preloadSQL)
		t.Logf("EXPLAIN preloadChildTankobonIDs (pre-index): %s", beforePlan)

		// 2. Create reverse covering index and verify covering index hit + zero CORRELATED.
		if _, err := db.ExecContext(ctx, createRelReverseIndexSQL); err != nil {
			t.Fatal(err)
		}
		afterPlan := explain(t, db, "preloadChildTankobonIDs_post_index", preloadSQL)
		t.Logf("EXPLAIN preloadChildTankobonIDs (post-index): %s", afterPlan)
		if !strings.Contains(afterPlan, "idx_bgm_subject_relations_rel") {
			t.Fatalf("preloadChildTankobonIDs post-index plan did not hit idx_bgm_subject_relations_rel: %s", afterPlan)
		}

		// 3. Scan subjects query & incremental _repair_ids delete query.
		scanPlan := explain(t, db, "scanTermSources", `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects`)
		t.Logf("EXPLAIN scanTermSources: %s", scanPlan)

		if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE _repair_ids(id INTEGER PRIMARY KEY); INSERT INTO _repair_ids(id) VALUES(1002);`); err != nil {
			t.Fatal(err)
		}
		delPlan := explain(t, db, "incremental_delete_repair_ids", `DELETE FROM bgm_terms WHERE subject_id IN (SELECT id FROM _repair_ids)`)
		t.Logf("EXPLAIN incremental_delete_repair_ids: %s", delPlan)

		// 4. Sibling relation & terms queries.
		relFwdPlan := explain(t, db, "loadArchiveRelatedRows", `
SELECT r.subject_id, r.relation_type, s.id, coalesce(s.name,''), coalesce(s.name_cn,''),
 coalesce(s.release_date,''), coalesce(s.summary,''), coalesce(s.isbn,''),
 r.sort_order, coalesce(s.is_nsfw,0), coalesce(s.is_series,0)
FROM bgm_subject_relations r JOIN bgm_subjects s ON s.id=r.related_subject_id
WHERE r.subject_id IN (?) AND r.relation_type IN (?)
ORDER BY r.subject_id,r.sort_order,r.related_subject_id,r.relation_type`, 1001, 1003)
		t.Logf("EXPLAIN loadArchiveRelatedRows: %s", relFwdPlan)
		if !strings.Contains(relFwdPlan, "SEARCH r USING") {
			t.Fatalf("loadArchiveRelatedRows did not use index search on r: %s", relFwdPlan)
		}

		cntTankPlan := explain(t, db, "CountLinkedTankobonsBatch", `
SELECT r.subject_id, coalesce(c.name,''), coalesce(c.name_cn,'')
FROM bgm_subject_relations r
JOIN bgm_subjects c ON c.id = r.related_subject_id
WHERE r.relation_type = ? AND r.subject_id IN (?)`, 1003, 1001)
		t.Logf("EXPLAIN CountLinkedTankobonsBatch: %s", cntTankPlan)
		if !strings.Contains(cntTankPlan, "SEARCH r USING") {
			t.Fatalf("CountLinkedTankobonsBatch did not use index search on r: %s", cntTankPlan)
		}

		termsExactPlan := explain(t, db, "bgm_terms_exact", `SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key IN (?) LIMIT 120`, "青空物语")
		t.Logf("EXPLAIN bgm_terms_exact: %s", termsExactPlan)
		if !strings.Contains(termsExactPlan, "SEARCH bgm_terms USING") {
			t.Fatalf("bgm_terms exact lookup missed index: %s", termsExactPlan)
		}

		termsPrefixPlan := explain(t, db, "bgm_terms_prefix", `SELECT DISTINCT subject_id FROM bgm_terms WHERE term_key>=? AND term_key<? LIMIT 60`, "青空", "青空\uffff")
		t.Logf("EXPLAIN bgm_terms_prefix: %s", termsPrefixPlan)
		if !strings.Contains(termsPrefixPlan, "SEARCH bgm_terms USING") {
			t.Fatalf("bgm_terms prefix lookup missed index: %s", termsPrefixPlan)
		}

		// 5. Companion FTS bgm_extra_terms & bgm_author_works query plans.
		ftsPath := filepath.Join(dir, ftsCompanionFilename)
		if err := BuildFTSCompanionStandalone(ctx, dbPath, ftsPath); err != nil {
			t.Fatalf("BuildFTSCompanionStandalone: %v", err)
		}
		ftsDB, err := sql.Open("sqlite", database.SQLiteFileURI(ftsPath, "mode=ro&_pragma=query_only(1)"))
		if err != nil {
			t.Fatal(err)
		}
		defer ftsDB.Close()

		extraExactPlan := explain(t, ftsDB, "bgm_extra_terms_exact", `SELECT subject_id, MIN(is_weak) FROM bgm_extra_terms WHERE term_key IN (?) GROUP BY subject_id LIMIT 80`, "青空物语")
		t.Logf("EXPLAIN bgm_extra_terms_exact: %s", extraExactPlan)
		if !strings.Contains(extraExactPlan, "SEARCH bgm_extra_terms USING") {
			t.Fatalf("bgm_extra_terms exact lookup missed index: %s", extraExactPlan)
		}

		extraPrefixPlan := explain(t, ftsDB, "bgm_extra_terms_prefix", `SELECT DISTINCT subject_id FROM bgm_extra_terms WHERE term_key>=? AND term_key<? LIMIT 40`, "青空", "青空\uffff")
		t.Logf("EXPLAIN bgm_extra_terms_prefix: %s", extraPrefixPlan)
		if !strings.Contains(extraPrefixPlan, "SEARCH bgm_extra_terms USING") {
			t.Fatalf("bgm_extra_terms prefix lookup missed index: %s", extraPrefixPlan)
		}

		authorPlan := explain(t, ftsDB, "bgm_author_works_exact", `SELECT DISTINCT subject_id FROM bgm_author_works WHERE author_key IN (?) LIMIT ?`, "作者甲", 120)
		t.Logf("EXPLAIN bgm_author_works_exact: %s", authorPlan)
		if !strings.Contains(authorPlan, "SEARCH bgm_author_works USING") {
			t.Fatalf("bgm_author_works lookup missed index: %s", authorPlan)
		}
	})

	t.Run("close_and_online_update_cancel_async_upgrade_no_deadlock", func(t *testing.T) {
		// 1. Immediate Close() during active async upgrade must never deadlock or race.
		for i := 0; i < 5; i++ {
			dir := t.TempDir()
			seedV5ArchiveWithRelationsFixture(t, filepath.Join(dir, "bangumi-archive.db"), 100)
			idx, err := NewArchiveIndex(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- idx.Close()
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Close iteration %d: %v", i, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("Close iteration %d deadlocked waiting for async upgrade", i)
			}
		}

		// 2. runOnlineUpdate started immediately on a v5 archive must cancel/drain local
		// upgrade without deadlocking and cleanly swap in the new archive.
		dir := t.TempDir()
		seedV5ArchiveWithRelationsFixture(t, filepath.Join(dir, "bangumi-archive.db"), 100)
		dumpPath := filepath.Join(dir, "fresh.zip")
		writeSyntheticBangumiZip(t, dumpPath)
		dumpBytes, err := os.ReadFile(dumpPath)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(dumpBytes)
		validDigest := "sha256:" + hex.EncodeToString(sum[:])

		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()

		mockClient := &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if strings.HasSuffix(r.URL.Path, "latest.json") {
				_ = json.NewEncoder(w).Encode(latestDumpMeta{
					Name:               "fresh-v6.zip",
					BrowserDownloadURL: "https://archive.example.test/fresh-v6.zip",
					CreatedAt:          "2026-06-01T00:00:00Z",
					Digest:             validDigest,
					Size:               int64(len(dumpBytes)),
				})
				return w.Result(), nil
			}
			_, _ = w.Write(dumpBytes)
			return w.Result(), nil
		})}

		updCtx, _, err := idx.beginOnlineUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := idx.runOnlineUpdate(updCtx, true, "https://archive.example.test/latest.json", mockClient); err != nil {
			t.Fatalf("runOnlineUpdate during v5 async upgrade: %v", err)
		}
		if st := idx.Status(); !st.Ready || st.DumpName != "fresh-v6.zip" {
			t.Fatalf("post-update status = %+v, want ready fresh-v6.zip", st)
		}
	})
}

func TestArchiveIndexHasPendingStartupUpgradeTracksCompanionFTS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("v6_missing_companion_fts_and_warm_restart", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bangumi-archive.db")
		seedV5ArchiveWithRelationsFixture(t, dbPath, 15)
		// Upgrade schema & reverse index ahead of time, leaving ONLY companion FTS missing.
		editLocalArchive(t, dir, `
UPDATE meta SET value='6' WHERE key='terms_schema_version';
CREATE INDEX IF NOT EXISTS idx_bgm_subject_relations_rel
 ON bgm_subject_relations(relation_type, related_subject_id, subject_id);`)

		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := idx.WaitStartupUpgrade(waitCtx); err != nil {
			_ = idx.Close()
			t.Fatalf("WaitStartupUpgrade: %v", err)
		}
		if !idx.FTSReady() {
			_ = idx.Close()
			t.Fatal("expected companion FTS ready after WaitStartupUpgrade")
		}
		if idx.HasPendingStartupUpgrade() {
			_ = idx.Close()
			t.Fatal("expected HasPendingStartupUpgrade() == false after WaitStartupUpgrade")
		}
		if err := idx.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// Routine warm restart: companion FTS mounts synchronously with no ftsDoneCh -> HasPendingStartupUpgrade() == false.
		reopened, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if reopened.HasPendingStartupUpgrade() {
			t.Fatal("routine warm restart with up-to-date companion FTS must report HasPendingStartupUpgrade() == false")
		}
		if !reopened.FTSReady() {
			t.Fatal("routine warm restart must mount companion FTS synchronously")
		}
	})

	t.Run("open_fts_channel_keeps_pending_and_blocks_wait", func(t *testing.T) {
		dir := t.TempDir()
		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()

		// Simulate completed/nil upgradeDoneCh with an active companion FTS build channel.
		closedUp := make(chan struct{})
		close(closedUp)
		openFTS := make(chan struct{})
		idx.mu.Lock()
		idx.upgradeDoneCh = closedUp
		idx.ftsDoneCh = openFTS
		idx.mu.Unlock()

		if !idx.HasPendingStartupUpgrade() {
			t.Fatal("expected HasPendingStartupUpgrade() == true while ftsDoneCh is open")
		}
		shortCtx, shortCancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer shortCancel()
		if err := idx.WaitStartupUpgrade(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitStartupUpgrade with open ftsDoneCh = %v, want context.DeadlineExceeded", err)
		}

		go func() {
			time.Sleep(20 * time.Millisecond)
			close(openFTS)
		}()
		waitCtx, waitCancel := context.WithTimeout(ctx, 2*time.Second)
		defer waitCancel()
		if err := idx.WaitStartupUpgrade(waitCtx); err != nil {
			t.Fatalf("WaitStartupUpgrade after closing ftsDoneCh: %v", err)
		}
		if idx.HasPendingStartupUpgrade() {
			t.Fatal("expected HasPendingStartupUpgrade() == false once ftsDoneCh closes")
		}
	})

	t.Run("v5_upgrade_chain_waits_for_companion_fts", func(t *testing.T) {
		dir := t.TempDir()
		seedV5ArchiveWithRelationsFixture(t, filepath.Join(dir, "bangumi-archive.db"), 20)
		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()

		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := idx.WaitStartupUpgrade(waitCtx); err != nil {
			t.Fatalf("WaitStartupUpgrade(v5): %v", err)
		}
		if !idx.FTSReady() {
			t.Fatal("expected companion FTS ready when WaitStartupUpgrade returns after v5 upgrade")
		}
		if idx.HasPendingStartupUpgrade() {
			t.Fatal("expected HasPendingStartupUpgrade() == false after WaitStartupUpgrade returns")
		}
	})
}

func TestServiceDeferredBackgroundLoopsGateAndClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "bgm-deferred.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. Close without ever starting background loops must return cleanly and ignore late StartBackgroundLoops.
	svc1, err := NewServiceDeferred(store, filepath.Join(dir, "bgm1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if svc1.BackgroundLoopsStarted() {
		t.Fatal("NewServiceDeferred must not start background loops before StartBackgroundLoops")
	}
	if err := svc1.Close(); err != nil {
		t.Fatalf("Close before StartBackgroundLoops: %v", err)
	}
	svc1.StartBackgroundLoops()
	if svc1.BackgroundLoopsStarted() {
		t.Fatal("StartBackgroundLoops after Close must be a no-op")
	}

	// 2. StartBackgroundLoops launches loops once (idempotent) and Close drains them cleanly.
	svc2, err := NewServiceDeferred(store, filepath.Join(dir, "bgm2"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if svc2.BackgroundLoopsStarted() {
		t.Fatal("expected BackgroundLoopsStarted() == false initially")
	}
	svc2.StartBackgroundLoops()
	svc2.StartBackgroundLoops()
	if !svc2.BackgroundLoopsStarted() {
		t.Fatal("expected BackgroundLoopsStarted() == true after StartBackgroundLoops")
	}
	if err := svc2.Close(); err != nil {
		t.Fatalf("Close after StartBackgroundLoops: %v", err)
	}
}

type bangumiCaptureLogHandler struct {
	mu      sync.Mutex
	entries []map[string]any
}

func (h *bangumiCaptureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *bangumiCaptureLogHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "sqlite slow query" || r.Level != slog.LevelWarn {
		return nil
	}
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, attrs)
	h.mu.Unlock()
	return nil
}
func (h *bangumiCaptureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *bangumiCaptureLogHandler) WithGroup(string) slog.Handler      { return h }

var bangumiSlowDriverOnce sync.Once

type bangumiDelayDriver struct {
	base  driver.Driver
	delay time.Duration
}

func (d *bangumiDelayDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &bangumiDelayConn{inner: c, delay: d.delay}, nil
}

type bangumiDelayConn struct {
	inner driver.Conn
	delay time.Duration
}

func (c *bangumiDelayConn) Prepare(q string) (driver.Stmt, error) { return c.inner.Prepare(q) }
func (c *bangumiDelayConn) Close() error                          { return c.inner.Close() }
func (c *bangumiDelayConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *bangumiDelayConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.inner.(driver.ConnBeginTx).BeginTx(ctx, opts)
}
func (c *bangumiDelayConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	time.Sleep(c.delay)
	return c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *bangumiDelayConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestArchiveSQLiteSlowQueryLogging(t *testing.T) {
	const driverName = "sqlite-bangumi-slow-test"
	bangumiSlowDriverOnce.Do(func() {
		tmp, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatalf("resolve base sqlite driver: %v", err)
		}
		base := tmp.Driver()
		_ = tmp.Close()
		sql.Register(driverName, &bangumiDelayDriver{base: base, delay: 35 * time.Millisecond})
	})

	handler := &bangumiCaptureLogHandler{}
	restoreDriver := SetTestSQLiteDriver(driverName)
	archiveSQLiteDriverMu.Lock()
	prevThreshold := archiveSlowQueryThreshold
	prevLogger := archiveSlowQueryLogger
	archiveSlowQueryThreshold = 15 * time.Millisecond
	archiveSlowQueryLogger = slog.New(handler)
	archiveSQLiteDriverMu.Unlock()
	t.Cleanup(func() {
		archiveSQLiteDriverMu.Lock()
		archiveSlowQueryThreshold = prevThreshold
		archiveSlowQueryLogger = prevLogger
		archiveSQLiteDriverMu.Unlock()
		restoreDriver()
	})

	db, err := openArchiveSQLite(database.SQLiteFileURI(filepath.Join(t.TempDir(), "bgm-slow.db"), ""))
	if err != nil {
		t.Fatalf("openArchiveSQLite: %v", err)
	}
	defer db.Close()

	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `CREATE TABLE t ("col'x" TEXT, secret TEXT)`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT "col'x" FROM t WHERE secret = 'BgmInlineSecret123!'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	handler.mu.Lock()
	entries := append([]map[string]any(nil), handler.entries...)
	handler.mu.Unlock()
	if len(entries) == 0 {
		t.Fatal("expected bangumi archive SQLite slow query WARN log, got 0")
	}
	for _, attrs := range entries {
		serialized := fmt.Sprint(attrs)
		if strings.Contains(serialized, "BgmInlineSecret123!") {
			t.Fatalf("bangumi slow query log leaked inline secret: %s", serialized)
		}
	}
}
