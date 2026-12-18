package httpserver

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

func buildLargeMetadataZstFixture(t *testing.T, title string, minBytes int) []byte {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "chunked.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	padding := make([]byte, minBytes)
	if _, err := rand.Read(padding); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT);
INSERT INTO meta VALUES ('schema', 'mangaalpha_meta_v2');
CREATE TABLE entries (
 id TEXT PRIMARY KEY, title TEXT, title_alt TEXT, authors TEXT, summary TEXT, tags TEXT,
 category TEXT, cover_url TEXT, rating REAL, is_nsfw INTEGER, updated_at INTEGER, extra_json TEXT, cover_blob BLOB
);
CREATE TABLE _padding (data BLOB);
`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO entries VALUES ('e1', ?, '', '["Author"]', 'Summary', '[]', 'Manga', '', 8.5, 0, 1, '{}', NULL)`, title); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO _padding VALUES (?)`, padding); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if out.Len() < minBytes {
		t.Fatalf("zst fixture len=%d, want >= %d", out.Len(), minBytes)
	}
	return out.Bytes()
}

func buildLargeEPUBFixture(t *testing.T, minBytes int) []byte {
	t.Helper()
	padding := make([]byte, minBytes)
	if _, err := rand.Read(padding); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := []struct {
		name  string
		data  []byte
		store bool
	}{
		{"mimetype", []byte("application/epub+zip"), true},
		{"META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`), false},
		{"book.opf", []byte(`<package xmlns:dc="http://purl.org/dc/elements/1.1/"><metadata><dc:title>Chunked Novel</dc:title><dc:creator>Chunk Author</dc:creator><dc:language>en</dc:language></metadata><manifest><item id="text" href="chapter.xhtml" media-type="application/xhtml+xml"/><item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/></manifest><spine><itemref idref="text"/></spine></package>`), false},
		{"chapter.xhtml", []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chunked</title></head><body><p>Chunked EPUB chapter text.</p></body></html>`), false},
		{"cover.png", koboFixturePNG(t), false},
		{"assets/padding.bin", padding, true},
	}
	for _, entry := range entries {
		hdr := &zip.FileHeader{Name: entry.name}
		if entry.store {
			hdr.Method = zip.Store
		} else {
			hdr.Method = zip.Deflate
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() < minBytes {
		t.Fatalf("epub fixture len=%d, want >= %d", buf.Len(), minBytes)
	}
	return buf.Bytes()
}

func TestMetadataChunkedUploadFullLifecycle(t *testing.T) {
	t.Parallel()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	admin1Key, _, err := store.CreateAPIKey(ctx, "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "admin2", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET role=? WHERE id=?`, database.RoleAdmin, admin2.ID); err != nil {
		t.Fatal(err)
	}
	admin2Key, _, err := store.CreateAPIKeyForUser(ctx, admin2.ID, "admin-2")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "reader", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	readerKey, _, err := store.CreateAPIKeyForUser(ctx, reader.ID, "reader")
	if err != nil {
		t.Fatal(err)
	}

	covers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: srv.runtime.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := extmeta.NewManager(store, bgm, covers, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	srv.chunkUploadStore().nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	handler := srv.Handler()
	doReq := func(method, target, apiKey, contentType string, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, body)
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	doJSON := func(method, target, apiKey string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
		return doReq(method, target, apiKey, "application/json", body)
	}

	dict, err := store.UpsertMetadataSource(ctx, database.MetadataSource{
		Kind: extmeta.KindTagDictionary, Name: "Chunk Dict", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	zstPayload := buildLargeMetadataZstFixture(t, "Chunked ZST Entry", 2*1024*1024+128*1024)
	chunkSize := int64(1 << 20)

	// 1. Non-admin blocked 403.
	if rec := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", readerKey, map[string]any{
		"filename": "gallery.db.zst", "totalBytes": len(zstPayload),
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("reader init status = %d, want 403", rec.Code)
	}

	// 2. Oversized totalBytes rejected 413 at init.
	if rec := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "huge.db.zst", "totalBytes": maxMetadataUploadFileBytes + 1,
	}); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "UPLOAD_TOO_LARGE") {
		t.Fatalf("oversized init = %d %s", rec.Code, rec.Body.String())
	}

	// 3. Default chunkBytes falls back to 20 MiB when omitted/<=0.
	defInit := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "default.db.zst", "totalBytes": 1024, "chunkBytes": 0,
	})
	if defInit.Code != http.StatusCreated {
		t.Fatalf("default init status = %d %s", defInit.Code, defInit.Body.String())
	}
	var defResp struct {
		UploadID   string `json:"uploadId"`
		ChunkBytes int64  `json:"chunkBytes"`
	}
	if err := json.Unmarshal(defInit.Body.Bytes(), &defResp); err != nil {
		t.Fatal(err)
	}
	if defResp.ChunkBytes != defaultChunkUploadBytes {
		t.Fatalf("default chunkBytes = %d, want %d", defResp.ChunkBytes, defaultChunkUploadBytes)
	}
	// DELETE cleans up and is idempotent.
	if rec := doReq(http.MethodDelete, "/admin/api/metadata/sources/upload/"+defResp.UploadID, admin1Key, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("abort status = %d, want 204", rec.Code)
	}
	if rec := doReq(http.MethodDelete, "/admin/api/metadata/sources/upload/"+defResp.UploadID, admin1Key, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("idempotent abort status = %d, want 204", rec.Code)
	}

	// 4. Full multi-part upload lifecycle with retry, out-of-order 409, cross-user 404, and complete.
	initRec := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "gallery.sqlite.zst", "totalBytes": len(zstPayload), "chunkBytes": chunkSize,
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("init status = %d %s", initRec.Code, initRec.Body.String())
	}
	var initResp struct {
		UploadID   string `json:"uploadId"`
		ChunkBytes int64  `json:"chunkBytes"`
	}
	if err := json.Unmarshal(initRec.Body.Bytes(), &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.UploadID == "" || initResp.ChunkBytes != chunkSize {
		t.Fatalf("unexpected initResp: %+v", initResp)
	}
	partURL := func(idx int) string {
		return fmt.Sprintf("/admin/api/metadata/sources/upload/%s/parts/%d", initResp.UploadID, idx)
	}
	completeURL := "/admin/api/metadata/sources/upload/" + initResp.UploadID + "/complete"

	// Out-of-order part 1 before part 0 -> 409 UPLOAD_OFFSET_MISMATCH.
	if rec := doReq(http.MethodPut, partURL(1), admin1Key, "application/octet-stream", bytes.NewReader(zstPayload[chunkSize:2*chunkSize])); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "UPLOAD_OFFSET_MISMATCH") {
		t.Fatalf("out-of-order part 1 = %d %s", rec.Code, rec.Body.String())
	}

	// Upload part 0 with bogus bytes first, then retry part 0 with real bytes (idempotent overwrite).
	bogus := bytes.Repeat([]byte("X"), int(chunkSize))
	if rec := doReq(http.MethodPut, partURL(0), admin1Key, "application/octet-stream", bytes.NewReader(bogus)); rec.Code != http.StatusOK {
		t.Fatalf("initial part 0 = %d %s", rec.Code, rec.Body.String())
	}
	p0Retry := doReq(http.MethodPut, partURL(0), admin1Key, "application/octet-stream", bytes.NewReader(zstPayload[:chunkSize]))
	if p0Retry.Code != http.StatusOK {
		t.Fatalf("retry part 0 = %d %s", p0Retry.Code, p0Retry.Body.String())
	}

	// Cross-user isolation: another admin gets 404 on PUT / complete / DELETE and cannot touch admin1's session.
	if rec := doReq(http.MethodPut, partURL(1), admin2Key, "application/octet-stream", bytes.NewReader(zstPayload[chunkSize:2*chunkSize])); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user PUT status = %d, want 404", rec.Code)
	}
	if rec := doJSON(http.MethodPost, completeURL, admin2Key, map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user complete status = %d, want 404", rec.Code)
	}
	if rec := doReq(http.MethodDelete, "/admin/api/metadata/sources/upload/"+initResp.UploadID, admin2Key, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user DELETE status = %d, want 404", rec.Code)
	}

	// Upload part 1, then retry part 1 again to verify truncate+seek idempotency.
	if rec := doReq(http.MethodPut, partURL(1), admin1Key, "application/octet-stream", bytes.NewReader(zstPayload[chunkSize:2*chunkSize])); rec.Code != http.StatusOK {
		t.Fatalf("part 1 = %d %s", rec.Code, rec.Body.String())
	}
	p1Retry := doReq(http.MethodPut, partURL(1), admin1Key, "application/octet-stream", bytes.NewReader(zstPayload[chunkSize:2*chunkSize]))
	if p1Retry.Code != http.StatusOK {
		t.Fatalf("retry part 1 = %d %s", p1Retry.Code, p1Retry.Body.String())
	}
	var p1Resp struct {
		UploadID      string `json:"uploadId"`
		PartIndex     int    `json:"partIndex"`
		ReceivedBytes int64  `json:"receivedBytes"`
	}
	if err := json.Unmarshal(p1Retry.Body.Bytes(), &p1Resp); err != nil {
		t.Fatal(err)
	}
	if p1Resp.UploadID != initResp.UploadID || p1Resp.PartIndex != 1 || p1Resp.ReceivedBytes != 2*chunkSize {
		t.Fatalf("unexpected part 1 retry response: %+v", p1Resp)
	}

	// Premature complete -> 409 UPLOAD_INCOMPLETE (session remains usable).
	if rec := doJSON(http.MethodPost, completeURL, admin1Key, map[string]any{"name": "Incomplete"}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "UPLOAD_INCOMPLETE") {
		t.Fatalf("premature complete = %d %s", rec.Code, rec.Body.String())
	}

	// Wrong final part size rejected 400 without corrupting offset.
	tail := zstPayload[2*chunkSize:]
	if rec := doReq(http.MethodPut, partURL(2), admin1Key, "application/octet-stream", bytes.NewReader(tail[:len(tail)-1])); rec.Code != http.StatusBadRequest {
		t.Fatalf("short final part = %d %s", rec.Code, rec.Body.String())
	}

	// Upload exact final part.
	p2Rec := doReq(http.MethodPut, partURL(2), admin1Key, "application/octet-stream", bytes.NewReader(tail))
	if p2Rec.Code != http.StatusOK {
		t.Fatalf("final part = %d %s", p2Rec.Code, p2Rec.Body.String())
	}
	var p2Resp struct {
		ReceivedBytes int64 `json:"receivedBytes"`
	}
	if err := json.Unmarshal(p2Rec.Body.Bytes(), &p2Resp); err != nil {
		t.Fatal(err)
	}
	if p2Resp.ReceivedBytes != int64(len(zstPayload)) {
		t.Fatalf("final receivedBytes = %d, want %d", p2Resp.ReceivedBytes, len(zstPayload))
	}

	// Complete import (with string bool values and tagDictSourceId).
	compRec := doJSON(http.MethodPost, completeURL, admin1Key, map[string]any{
		"name":            "Chunked ZST Source",
		"description":     "Uploaded via chunks",
		"enabled":         "true",
		"importCovers":    "false",
		"tagDictSourceId": dict.ID,
		"tagDisplayMode":  "bilingual",
	})
	if compRec.Code != http.StatusCreated {
		t.Fatalf("complete status = %d, want 201: %s", compRec.Code, compRec.Body.String())
	}
	created := decodeMetadataFixture[extmeta.SourceView](t, compRec)
	if created.ID == "" || !created.Ready || created.EntryCount != 1 || created.ImportCovers || created.TagDictSourceID != dict.ID || created.TagDisplayMode != "bilingual" {
		t.Fatalf("unexpected created source view: %+v", created)
	}
	tempDir := srv.metadataUploadTempDir()
	if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
		t.Fatalf("tempDir after complete = %v, err = %v", entries, err)
	}

	// 5. Replace existing source via query ?sourceId=... and explicit empty tagDictSourceId clears binding -> 200 OK.
	zstPayload2 := buildLargeMetadataZstFixture(t, "Chunked Replaced Entry", 128*1024)
	init2 := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "replace.sqlite.zst", "totalBytes": len(zstPayload2),
	})
	if init2.Code != http.StatusCreated {
		t.Fatalf("replace init = %d %s", init2.Code, init2.Body.String())
	}
	var init2Resp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(init2.Body.Bytes(), &init2Resp)
	if rec := doReq(http.MethodPut, "/admin/api/metadata/sources/upload/"+init2Resp.UploadID+"/parts/0", admin1Key, "application/octet-stream", bytes.NewReader(zstPayload2)); rec.Code != http.StatusOK {
		t.Fatalf("replace part 0 = %d %s", rec.Code, rec.Body.String())
	}
	replaceComp := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/"+init2Resp.UploadID+"/complete?sourceId="+created.ID, admin1Key, map[string]any{
		"sourceId":        "",
		"tagDictSourceId": "",
		"importCovers":    true,
	})
	if replaceComp.Code != http.StatusOK {
		t.Fatalf("replace complete = %d, want 200: %s", replaceComp.Code, replaceComp.Body.String())
	}
	replaced := decodeMetadataFixture[extmeta.SourceView](t, replaceComp)
	if replaced.ID != created.ID || replaced.TagDictSourceID != "" || !replaced.ImportCovers {
		t.Fatalf("unexpected replaced source view: %+v", replaced)
	}

	// 6. 6-hour expiration cleanup (both in-memory expired session and orphaned on-disk dir).
	expInit := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "stale.sqlite.zst", "totalBytes": 4096,
	})
	if expInit.Code != http.StatusCreated {
		t.Fatalf("expInit = %d", expInit.Code)
	}
	var expResp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(expInit.Body.Bytes(), &expResp)
	expDir := filepath.Join(tempDir, chunkUploadSessionPrefix+expResp.UploadID)
	if _, err := os.Stat(expDir); err != nil {
		t.Fatalf("expected session dir %s to exist: %v", expDir, err)
	}
	orphanDir := filepath.Join(tempDir, chunkUploadSessionPrefix+"00000000000000000000000000000000")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-7 * time.Hour)
	if err := os.Chtimes(orphanDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	advanceClock(6*time.Hour + time.Minute)

	// New init sweeps expired in-memory and orphaned on-disk sessions.
	freshInit := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", admin1Key, map[string]any{
		"filename": "fresh.sqlite.zst", "totalBytes": 4096,
	})
	if freshInit.Code != http.StatusCreated {
		t.Fatalf("freshInit = %d %s", freshInit.Code, freshInit.Body.String())
	}
	var freshResp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(freshInit.Body.Bytes(), &freshResp)
	if _, err := os.Stat(expDir); !os.IsNotExist(err) {
		t.Fatalf("expired session dir still exists: %v", err)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("orphaned stale session dir still exists: %v", err)
	}
	if rec := doReq(http.MethodPut, "/admin/api/metadata/sources/upload/"+expResp.UploadID+"/parts/0", admin1Key, "application/octet-stream", bytes.NewReader(make([]byte, 4096))); rec.Code != http.StatusNotFound {
		t.Fatalf("PUT to expired session = %d, want 404", rec.Code)
	}

	// 7. Startup CleanupMetadataUploads removes active .fk115-upload-session-* dirs too.
	freshDir := filepath.Join(tempDir, chunkUploadSessionPrefix+freshResp.UploadID)
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("freshDir missing before startup cleanup: %v", err)
	}
	if err := srv.CleanupMetadataUploads(); err != nil {
		t.Fatalf("CleanupMetadataUploads: %v", err)
	}
	if _, err := os.Stat(freshDir); !os.IsNotExist(err) {
		t.Fatalf("freshDir survived CleanupMetadataUploads: %v", err)
	}
}

func TestKoboSendChunkedUploadFullLifecycle(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	const other = "fixture-other"
	ctx := t.Context()

	if _, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: other, Password: koboFixturePassword, AllLibraries: true,
	}); err != nil {
		t.Fatal(err)
	}
	ownerDevicePath, ownerDeviceID := f.createDevice(owner, map[string]any{"name": "Owner Kobo"})
	_, otherDeviceID := f.createDevice(other, map[string]any{"name": "Other Kobo"})

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	f.server.chunkUploadStore().nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	epubBytes := buildLargeEPUBFixture(t, 2*1024*1024+64*1024)
	chunkSize := int64(1 << 20)

	// 1. Invalid filename rejected 400.
	f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "not-an-epub.pdf", "totalBytes": len(epubBytes),
	}, http.StatusBadRequest)

	// 2. Foreign targetDeviceId rejected 404 at init.
	f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "book.epub", "totalBytes": len(epubBytes), "targetDeviceId": otherDeviceID,
	}, http.StatusNotFound)

	// 3. Single-book max size enforced at init -> 413 KOBO_BOOK_TOO_LARGE.
	if err := f.store.SetSetting(ctx, "kobo_upload_max_book_mib", "1"); err != nil {
		t.Fatal(err)
	}
	tooLarge := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "book.epub", "totalBytes": len(epubBytes),
	}, http.StatusRequestEntityTooLarge)
	if !strings.Contains(tooLarge.Body.String(), "KOBO_BOOK_TOO_LARGE") {
		t.Fatalf("expected KOBO_BOOK_TOO_LARGE, got %s", tooLarge.Body.String())
	}
	if err := f.store.SetSetting(ctx, "kobo_upload_max_book_mib", "200"); err != nil {
		t.Fatal(err)
	}

	// 4. Quota enforced at init -> 413 KOBO_QUOTA_EXCEEDED.
	if err := f.store.SetSetting(ctx, "kobo_upload_user_quota_gib", "1"); err != nil {
		t.Fatal(err)
	}
	f.sql(`INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at)
VALUES('fill-quota',?,'old.epub','Old','old',?,1,1)`, database.PrimaryAdminUserID, koboGiB-1024)
	overQuota := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "book.epub", "totalBytes": len(epubBytes),
	}, http.StatusRequestEntityTooLarge)
	if !strings.Contains(overQuota.Body.String(), "KOBO_QUOTA_EXCEEDED") {
		t.Fatalf("expected KOBO_QUOTA_EXCEEDED, got %s", overQuota.Body.String())
	}
	f.sql(`DELETE FROM kobo_uploads WHERE id='fill-quota'`)

	// 5. Full multi-part upload with out-of-order 409, idempotent retry, cross-user 404, and KePub conversion.
	initRec := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "novel.epub", "totalBytes": len(epubBytes), "chunkBytes": chunkSize,
		"convertToKepub": false, "targetDeviceId": "",
	}, http.StatusCreated)
	initResp := koboTestDecode[struct {
		UploadID   string `json:"uploadId"`
		ChunkBytes int64  `json:"chunkBytes"`
	}](t, initRec)
	if initResp.UploadID == "" || initResp.ChunkBytes != chunkSize {
		t.Fatalf("unexpected kobo init response: %+v", initResp)
	}
	partPath := func(idx int) string {
		return fmt.Sprintf("/admin/api/kobo-send/upload/%s/parts/%d", initResp.UploadID, idx)
	}
	completePath := "/admin/api/kobo-send/upload/" + initResp.UploadID + "/complete"

	// Out-of-order -> 409.
	f.request("PUT", partPath(1), owner, bytes.NewReader(epubBytes[chunkSize:2*chunkSize]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusConflict)

	// Part 0 write + idempotent retry.
	f.request("PUT", partPath(0), owner, bytes.NewReader(bytes.Repeat([]byte("Z"), int(chunkSize))),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)
	f.request("PUT", partPath(0), owner, bytes.NewReader(epubBytes[:chunkSize]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)

	// Cross-user isolation -> 404.
	f.request("PUT", partPath(1), other, bytes.NewReader(epubBytes[chunkSize:2*chunkSize]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusNotFound)
	f.jsonRequest("POST", completePath, other, map[string]any{}, http.StatusNotFound)
	f.request("DELETE", "/admin/api/kobo-send/upload/"+initResp.UploadID, other, nil, nil, http.StatusNotFound)

	// Part 1 + retry + Part 2.
	f.request("PUT", partPath(1), owner, bytes.NewReader(epubBytes[chunkSize:2*chunkSize]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)
	p1Retry := f.request("PUT", partPath(1), owner, bytes.NewReader(epubBytes[chunkSize:2*chunkSize]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)
	if !strings.Contains(p1Retry.Body.String(), `"receivedBytes":`+strconv.FormatInt(2*chunkSize, 10)) {
		t.Fatalf("unexpected part 1 retry body: %s", p1Retry.Body.String())
	}
	f.request("PUT", partPath(2), owner, bytes.NewReader(epubBytes[2*chunkSize:]),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)

	// Complete overriding convertToKepub=true and targetDeviceId=ownerDeviceID.
	doneRec := f.jsonRequest("POST", completePath, owner, map[string]any{
		"convertToKepub": true,
		"targetDeviceId": ownerDeviceID,
	}, http.StatusCreated)
	done := koboTestDecode[struct {
		ID             string `json:"id"`
		Title          string `json:"title"`
		IsKepub        bool   `json:"isKepub"`
		HasCover       bool   `json:"hasCover"`
		TargetDeviceID string `json:"targetDeviceId"`
	}](t, doneRec)
	if done.ID == "" || done.Title != "Chunked Novel" || !done.IsKepub || !done.HasCover || done.TargetDeviceID != ownerDeviceID {
		t.Fatalf("unexpected kobo complete DTO: %+v", done)
	}
	if entries, err := os.ReadDir(f.server.koboUploadTempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("kobo temp dir not clean after complete: %v, %v", entries, err)
	}
	// Verify converted KePub is served via Kobo download endpoint.
	dl := f.request("GET", ownerDevicePath+"/v1/books/upload:"+done.ID+"/download", "", nil, nil, http.StatusOK)
	if !strings.Contains(dl.Header().Get("Content-Disposition"), ".kepub.epub") || dl.Body.Len() == 0 {
		t.Fatalf("unexpected kobo download: headers=%v len=%d", dl.Header(), dl.Body.Len())
	}

	// 6. Quota & single-book double-check at complete!
	smallEPUB := koboFixtureEPUB(t)
	initQuota := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "race-quota.epub", "totalBytes": len(smallEPUB),
	}, http.StatusCreated)
	idQuota := koboTestDecode[struct {
		UploadID string `json:"uploadId"`
	}](t, initQuota).UploadID
	f.request("PUT", "/admin/api/kobo-send/upload/"+idQuota+"/parts/0", owner, bytes.NewReader(smallEPUB),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)
	// Consume quota before complete.
	f.sql(`INSERT INTO kobo_uploads(id,user_id,filename,title,file_path,size_bytes,created_at,updated_at)
VALUES('fill-at-complete',?,'old.epub','Old','old',?,1,1)`, database.PrimaryAdminUserID, koboGiB)
	qFail := f.request("POST", "/admin/api/kobo-send/upload/"+idQuota+"/complete", owner, nil, nil, http.StatusRequestEntityTooLarge)
	if !strings.Contains(qFail.Body.String(), "KOBO_QUOTA_EXCEEDED") {
		t.Fatalf("expected KOBO_QUOTA_EXCEEDED at complete, got %s", qFail.Body.String())
	}
	if entries, err := os.ReadDir(f.server.koboUploadTempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("temp dir leaked after complete quota rejection: %v, %v", entries, err)
	}
	f.sql(`DELETE FROM kobo_uploads WHERE id='fill-at-complete'`)

	// Lower max book size before complete.
	initMax := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "race-max.epub", "totalBytes": len(epubBytes), "chunkBytes": 4 << 20,
	}, http.StatusCreated)
	idMax := koboTestDecode[struct {
		UploadID string `json:"uploadId"`
	}](t, initMax).UploadID
	f.request("PUT", "/admin/api/kobo-send/upload/"+idMax+"/parts/0", owner, bytes.NewReader(epubBytes),
		map[string]string{"Content-Type": "application/octet-stream"}, http.StatusOK)
	if err := f.store.SetSetting(ctx, "kobo_upload_max_book_mib", "1"); err != nil {
		t.Fatal(err)
	}
	mFail := f.jsonRequest("POST", "/admin/api/kobo-send/upload/"+idMax+"/complete", owner, map[string]any{}, http.StatusRequestEntityTooLarge)
	if !strings.Contains(mFail.Body.String(), "KOBO_BOOK_TOO_LARGE") {
		t.Fatalf("expected KOBO_BOOK_TOO_LARGE at complete, got %s", mFail.Body.String())
	}
	if entries, err := os.ReadDir(f.server.koboUploadTempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("temp dir leaked after complete max-book rejection: %v, %v", entries, err)
	}
	if err := f.store.SetSetting(ctx, "kobo_upload_max_book_mib", "200"); err != nil {
		t.Fatal(err)
	}

	// 7. DELETE cleanup + idempotent 204 + 6h expiry sweep.
	initDel := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "abort.epub", "totalBytes": len(smallEPUB),
	}, http.StatusCreated)
	idDel := koboTestDecode[struct {
		UploadID string `json:"uploadId"`
	}](t, initDel).UploadID
	f.request("DELETE", "/admin/api/kobo-send/upload/"+idDel, owner, nil, nil, http.StatusNoContent)
	f.request("DELETE", "/admin/api/kobo-send/upload/"+idDel, owner, nil, nil, http.StatusNoContent)
	if entries, err := os.ReadDir(f.server.koboUploadTempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("temp dir not empty after DELETE: %v, %v", entries, err)
	}

	initExp := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "expire.epub", "totalBytes": len(smallEPUB),
	}, http.StatusCreated)
	idExp := koboTestDecode[struct {
		UploadID string `json:"uploadId"`
	}](t, initExp).UploadID
	clockMu.Lock()
	now = now.Add(6*time.Hour + time.Minute)
	clockMu.Unlock()
	initFresh := f.jsonRequest("POST", "/admin/api/kobo-send/upload/init", owner, map[string]any{
		"filename": "fresh.epub", "totalBytes": len(smallEPUB),
	}, http.StatusCreated)
	idFresh := koboTestDecode[struct {
		UploadID string `json:"uploadId"`
	}](t, initFresh).UploadID
	if _, err := os.Stat(filepath.Join(f.server.koboUploadTempDir(), chunkUploadSessionPrefix+idExp)); !os.IsNotExist(err) {
		t.Fatalf("expired kobo session dir still exists: %v", err)
	}
	f.request("DELETE", "/admin/api/kobo-send/upload/"+idFresh, owner, nil, nil, http.StatusNoContent)
}

func TestCloudflareTrustedProxiesAndHTTPSDetection(t *testing.T) {
	t.Parallel()
	checker := newTrustedProxyChecker("default,cloudflare")

	// Cloudflare IPv4 + IPv6 + default private/loopback are trusted; public visitor IP is not.
	for _, ip := range []string{
		"127.0.0.1:443", "[::1]:443", "10.0.0.5:443", "172.16.1.1:443", "[fc00::1]:443",
		"173.245.48.10:443", "103.21.244.5:443", "104.16.1.2:443", "172.64.10.5:443", "131.0.72.8:443",
		"[2400:cb00::1]:443", "[2606:4700::1]:443", "[2a06:98c0::1]:443", "[2c0f:f248::1]:443",
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = ip
		if !checker.isTrustedRequest(req) {
			t.Fatalf("expected %s to be trusted under default,cloudflare", ip)
		}
	}
	for _, ip := range []string{"198.51.100.42:1234", "203.0.113.7:1234", "[2001:db8::9]:1234"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = ip
		if checker.isTrustedRequest(req) {
			t.Fatalf("expected public IP %s NOT to be trusted", ip)
		}
	}

	// Double-hop Cloudflare Edge -> Nginx 127.0.0.1 extracts real visitor IP from right-to-left XFF.
	r1 := httptest.NewRequest(http.MethodGet, "/", nil)
	r1.RemoteAddr = "127.0.0.1:54321"
	r1.Header.Set("X-Forwarded-For", "203.0.113.99, 198.51.100.42, 172.64.10.5")
	if got := checker.clientIP(r1); got != "198.51.100.42" {
		t.Fatalf("double-hop XFF clientIP = %q, want 198.51.100.42", got)
	}

	// When XFF only contains trusted proxy IP (or is absent), falls back to CF-Connecting-IP.
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.RemoteAddr = "127.0.0.1:54321"
	r2.Header.Set("X-Forwarded-For", "104.16.1.2")
	r2.Header.Set("CF-Connecting-IP", "198.51.100.88")
	r2.Header.Set("X-Real-IP", "104.16.1.2")
	if got := checker.clientIP(r2); got != "198.51.100.88" {
		t.Fatalf("CF-Connecting-IP fallback clientIP = %q, want 198.51.100.88", got)
	}

	// Untrusted direct connection spoofing CF-Connecting-IP / XFF / CF-Visitor must be ignored.
	rSpoof := httptest.NewRequest(http.MethodGet, "/", nil)
	rSpoof.RemoteAddr = "198.51.100.99:55555"
	rSpoof.Header.Set("X-Forwarded-For", "203.0.113.1")
	rSpoof.Header.Set("CF-Connecting-IP", "203.0.113.2")
	rSpoof.Header.Set("X-Real-IP", "203.0.113.3")
	rSpoof.Header.Set("X-Forwarded-Proto", "https")
	rSpoof.Header.Set("CF-Visitor", `{"scheme":"https"}`)
	if got := checker.clientIP(rSpoof); got != "198.51.100.99" {
		t.Fatalf("untrusted direct clientIP = %q, want 198.51.100.99", got)
	}

	// End-to-end HTTP checks for Secure Cookie and koboBaseURL with default,cloudflare.
	srv, store, _ := newV27TestServer(t, "default,cloudflare")
	service, err := kobo.NewService(t.Context(), srv.runtime.DataDir, store, srv.archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	srv.WithKobo(service)
	if _, err := store.ClaimAdmin(t.Context(), "owner", "StrongPassword123!"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	// Create a Kobo device to verify initialization koboBaseURL.
	devReq := httptest.NewRequest(http.MethodPost, "/admin/api/me/kobo/devices", strings.NewReader(`{"name":"CF Kobo"}`))
	devReq.Host = "books.example.test"
	devReq.RemoteAddr = "127.0.0.1:40000"
	devReq.SetBasicAuth("owner", "StrongPassword123!")
	devReq.Header.Set("Content-Type", "application/json")
	devRec := httptest.NewRecorder()
	handler.ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusCreated {
		t.Fatalf("create kobo device = %d %s", devRec.Code, devRec.Body.String())
	}
	var devResp struct {
		SyncURL string `json:"syncUrl"`
	}
	_ = json.Unmarshal(devRec.Body.Bytes(), &devResp)
	koboPrefix := strings.TrimPrefix(devResp.SyncURL, "http://books.example.test")

	checkLoginAndKobo := func(name, remoteAddr string, headers map[string]string, wantHTTPS bool) {
		t.Helper()
		loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login",
			strings.NewReader(`{"username":"owner","password":"StrongPassword123!"}`))
		loginReq.Host = "books.example.test"
		loginReq.RemoteAddr = remoteAddr
		loginReq.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			loginReq.Header.Set(k, v)
		}
		loginRec := httptest.NewRecorder()
		handler.ServeHTTP(loginRec, loginReq)
		if loginRec.Code != http.StatusOK {
			t.Fatalf("%s login status = %d %s", name, loginRec.Code, loginRec.Body.String())
		}
		var foundCookie, cookieSecure bool
		for _, ck := range loginRec.Result().Cookies() {
			if ck.Name == sessionCookieName {
				foundCookie = true
				cookieSecure = ck.Secure
			}
		}
		if !foundCookie || cookieSecure != wantHTTPS {
			t.Fatalf("%s session cookie found=%t secure=%t, want secure=%t", name, foundCookie, cookieSecure, wantHTTPS)
		}

		initReq := httptest.NewRequest(http.MethodGet, koboPrefix+"/v1/initialization", nil)
		initReq.Host = "books.example.test"
		initReq.RemoteAddr = remoteAddr
		for k, v := range headers {
			initReq.Header.Set(k, v)
		}
		initRec := httptest.NewRecorder()
		handler.ServeHTTP(initRec, initReq)
		if initRec.Code != http.StatusOK {
			t.Fatalf("%s kobo init status = %d", name, initRec.Code)
		}
		res := koboTestDecode[map[string]map[string]string](t, initRec)["Resources"]
		wantScheme := "http://"
		if wantHTTPS {
			wantScheme = "https://"
		}
		if !strings.HasPrefix(res["library_sync"], wantScheme+"books.example.test"+koboPrefix) {
			t.Fatalf("%s library_sync = %q, want prefix %sbooks.example.test%s", name, res["library_sync"], wantScheme, koboPrefix)
		}
	}

	// Untrusted origin direct request spoofing CF-Visitor + X-Forwarded-Proto -> rejected (HTTP, Secure=false).
	checkLoginAndKobo("untrusted-spoof", "198.51.100.99:55555", map[string]string{
		"X-Forwarded-Proto": "https",
		"CF-Visitor":        `{"scheme":"https"}`,
	}, false)

	// Trusted loopback proxy forwarding CF-Visitor: {"scheme":"https"} (even if X-Forwarded-Proto is http) -> HTTPS, Secure=true.
	checkLoginAndKobo("trusted-loopback-cf-visitor", "127.0.0.1:41234", map[string]string{
		"X-Forwarded-Proto": "http",
		"CF-Visitor":        `{"scheme":"https"}`,
	}, true)

	// Direct Cloudflare edge IPv4 sending CF-Visitor: {"scheme":"https"} -> HTTPS, Secure=true.
	checkLoginAndKobo("trusted-cloudflare-edge-cf-visitor", "104.16.1.2:41234", map[string]string{
		"CF-Visitor": `{"scheme":"https"}`,
	}, true)

	// Direct Cloudflare edge IPv6 sending uppercase X-Forwarded-Proto: HTTPS -> HTTPS, Secure=true.
	checkLoginAndKobo("trusted-cloudflare-ipv6-xfp", "[2606:4700::1]:41234", map[string]string{
		"X-Forwarded-Proto": "HTTPS",
	}, true)

	// Oversized or malformed CF-Visitor from trusted proxy -> HTTP, Secure=false.
	checkLoginAndKobo("trusted-oversized-cf-visitor", "127.0.0.1:41234", map[string]string{
		"CF-Visitor": `{"scheme":"https","pad":"` + strings.Repeat("a", 260) + `"}`,
	}, false)
	checkLoginAndKobo("trusted-malformed-cf-visitor", "127.0.0.1:41234", map[string]string{
		"CF-Visitor": `{not-json`,
	}, false)

	// Explicit kobo_base_url setting takes precedence over detected protocol.
	if err := store.SetSetting(t.Context(), "kobo_base_url", "https://custom-kobo.example.test"); err != nil {
		t.Fatal(err)
	}
	initReq := httptest.NewRequest(http.MethodGet, koboPrefix+"/v1/initialization", nil)
	initReq.Host = "books.example.test"
	initReq.RemoteAddr = "198.51.100.99:55555"
	initRec := httptest.NewRecorder()
	handler.ServeHTTP(initRec, initReq)
	res := koboTestDecode[map[string]map[string]string](t, initRec)["Resources"]
	if !strings.HasPrefix(res["library_sync"], "https://custom-kobo.example.test"+koboPrefix) {
		t.Fatalf("explicit kobo_base_url not prioritized: %q", res["library_sync"])
	}
}

func TestCDNCacheControlIsolationAndStaticETag(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := f.store.UpsertLibrary(t.Context(), database.Library{
		ID: "lib1", Name: "Library One", ProviderType: database.ProviderLocal, RootPath: t.TempDir(), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES('s1','lib1','c1','Series 1','s1',1,?,?, 'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES('b1','s1','lib1','f1','c1','Vol 1.cbz',100,'',1,?,?, 'scan')`, now, now); err != nil {
		t.Fatal(err)
	}

	req := func(method, target string, authed bool, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		if authed {
			r.SetBasicAuth("owner", v33TestPassword)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		return w
	}

	// 1. Authenticated API JSON routes default to Cache-Control: private, no-store.
	for _, p := range []string{
		"/api/v1/libraries",
		"/api/v1/series",
		"/admin/api/status",
		"/api/agent/v1/manifest",
	} {
		rec := req(http.MethodGet, p, true, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", p, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want %q", p, cc, "private, no-store")
		}
	}

	// 2. Existing explicit Cache-Control values must be preserved (not overwritten by fallback middleware).
	lsRec := req(http.MethodGet, "/api/v1/books/b1/load-status", true, nil)
	if lsRec.Code != http.StatusOK || lsRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("load-status code=%d Cache-Control=%q, want no-store", lsRec.Code, lsRec.Header().Get("Cache-Control"))
	}
	for _, osPath := range []string{"/opds/v1.2/search", "/api/opds/v1.2/search"} {
		osRec := req(http.MethodGet, osPath, true, nil)
		if osRec.Code != http.StatusOK || osRec.Header().Get("Cache-Control") != "public, max-age=3600" {
			t.Fatalf("GET %s code=%d Cache-Control=%q, want public, max-age=3600", osPath, osRec.Code, osRec.Header().Get("Cache-Control"))
		}
	}
	healthRec := req(http.MethodGet, "/health", false, nil)
	if healthRec.Code != http.StatusOK || healthRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/health code=%d Cache-Control=%q, want no-store", healthRec.Code, healthRec.Header().Get("Cache-Control"))
	}

	// 3. OPDS XML feeds return Cache-Control: private, no-store.
	for _, opdsPath := range []string{"/opds/v1.2/catalog", "/api/opds/v1.2/"} {
		rec := req(http.MethodGet, opdsPath, true, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("GET %s code=%d Cache-Control=%q, want private, no-store", opdsPath, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}

	// 4. SPA HTML entrypoints return Cache-Control: private, no-cache and support ETag 304.
	for _, spaPath := range []string{"/", "/libraries", "/admin"} {
		first := req(http.MethodGet, spaPath, true, nil)
		if first.Code != http.StatusOK || first.Header().Get("Cache-Control") != "private, no-cache" || first.Header().Get("ETag") == "" {
			t.Fatalf("GET %s code=%d headers=%v", spaPath, first.Code, first.Header())
		}
		notMod := req(http.MethodGet, spaPath, true, map[string]string{"If-None-Match": first.Header().Get("ETag")})
		if notMod.Code != http.StatusNotModified || notMod.Header().Get("Cache-Control") != "private, no-cache" || notMod.Body.Len() != 0 {
			t.Fatalf("304 %s code=%d headers=%v len=%d", spaPath, notMod.Code, notMod.Header(), notMod.Body.Len())
		}
	}

	// 5. SSE event stream sends Cache-Control: private, no-cache, no-transform and still flushes through middleware.
	// Also verify defaultCacheControlWriter.Flush() sets default Cache-Control even before Write/WriteHeader.
	{
		var flushedHeader string
		base := &flushCaptureWriter{ResponseRecorder: httptest.NewRecorder(), onFlush: func(h http.Header) {
			flushedHeader = h.Get("Cache-Control")
		}}
		wrapped := defaultAPICacheControlMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
		}))
		wrapped.ServeHTTP(base, httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
		if flushedHeader != "private, no-store" {
			t.Fatalf("Flush() Cache-Control before Write = %q, want private, no-store", flushedHeader)
		}
	}

	ts := httptest.NewServer(f.handler)
	defer ts.Close()
	sseCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/sse/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.SetBasicAuth("owner", v33TestPassword)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	if sseResp.StatusCode != http.StatusOK || sseResp.Header.Get("Cache-Control") != "private, no-cache, no-transform" {
		sseResp.Body.Close()
		t.Fatalf("SSE status=%d Cache-Control=%q", sseResp.StatusCode, sseResp.Header.Get("Cache-Control"))
	}
	line, err := bufio.NewReader(sseResp.Body).ReadString('\n')
	sseResp.Body.Close()
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("SSE initial flush line=%q err=%v", line, err)
	}

	// 6. /favicon.ico and /assets/web.css emit ETag and return 304 Not Modified on If-None-Match.
	for _, tc := range []struct {
		path      string
		wantCache string
		wantCT    string
		gzippable bool
	}{
		{"/favicon.ico", "public, max-age=86400", "image/png", false},
		{"/assets/web.css", "public, max-age=3600", "text/css; charset=utf-8", true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			first := req(http.MethodGet, tc.path, false, nil)
			if first.Code != http.StatusOK || first.Header().Get("Cache-Control") != tc.wantCache || first.Header().Get("Content-Type") != tc.wantCT {
				t.Fatalf("GET %s code=%d headers=%v", tc.path, first.Code, first.Header())
			}
			etag := first.Header().Get("ETag")
			if etag == "" || strings.HasPrefix(etag, "W/") {
				t.Fatalf("GET %s expected strong ETag, got %q", tc.path, etag)
			}
			notMod := req(http.MethodGet, tc.path, false, map[string]string{"If-None-Match": etag})
			if notMod.Code != http.StatusNotModified || notMod.Body.Len() != 0 || notMod.Header().Get("ETag") != etag || notMod.Header().Get("Cache-Control") != tc.wantCache {
				t.Fatalf("304 %s code=%d len=%d headers=%v", tc.path, notMod.Code, notMod.Body.Len(), notMod.Header())
			}
			headRec := req(http.MethodHead, tc.path, false, nil)
			if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("ETag") != etag || headRec.Header().Get("Cache-Control") != tc.wantCache {
				t.Fatalf("HEAD %s code=%d len=%d headers=%v", tc.path, headRec.Code, headRec.Body.Len(), headRec.Header())
			}
			if tc.gzippable {
				gz := req(http.MethodGet, tc.path, false, map[string]string{"Accept-Encoding": "gzip"})
				if gz.Code != http.StatusOK || gz.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(gz.Header().Get("ETag"), "W/") {
					t.Fatalf("gzip GET %s code=%d headers=%v", tc.path, gz.Code, gz.Header())
				}
				gz304 := req(http.MethodGet, tc.path, false, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": gz.Header().Get("ETag")})
				if gz304.Code != http.StatusNotModified || gz304.Body.Len() != 0 {
					t.Fatalf("gzip 304 %s code=%d len=%d", tc.path, gz304.Code, gz304.Body.Len())
				}
			}
		})
	}
}

type flushCaptureWriter struct {
	*httptest.ResponseRecorder
	onFlush func(http.Header)
}

func (w *flushCaptureWriter) Flush() {
	if w.onFlush != nil {
		w.onFlush(w.Header())
	}
	w.ResponseRecorder.Flush()
}

func TestChunkedUploadSessionPoolIsolationAndPendingQuota(t *testing.T) {
	t.Parallel()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	user1, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "user1", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	user1Key, _, err := store.CreateAPIKeyForUser(ctx, user1.ID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	user2, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "user2", Password: "FixturePassword123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	user2Key, _, err := store.CreateAPIKeyForUser(ctx, user2.ID, "u2")
	if err != nil {
		t.Fatal(err)
	}

	covers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: srv.runtime.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := extmeta.NewManager(store, bgm, covers, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)

	koboSvc, err := kobo.NewService(ctx, srv.runtime.DataDir, store, srv.archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)
	srv.WithKobo(koboSvc)

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	srv.chunkUploadStore().nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	t.Cleanup(func() {
		srv.chunkUploadStore().mu.Lock()
		for id, sess := range srv.chunkUploadStore().sessions {
			delete(srv.chunkUploadStore().sessions, id)
			_ = os.RemoveAll(sess.dir)
		}
		srv.chunkUploadStore().mu.Unlock()
	})

	handler := srv.Handler()
	doJSON := func(method, target, apiKey string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, target, body)
		req.Header.Set("X-API-Key", apiKey)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// (a) Per-user Kobo session limit (6) isolates other Kobo users and Admin metadata pool.
	u1Sessions := make([]string, 0, maxKoboChunkSessionsPerUser)
	for i := 0; i < maxKoboChunkSessionsPerUser; i++ {
		rec := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
			"filename": fmt.Sprintf("u1-%d.epub", i), "totalBytes": 4096,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("user1 kobo init #%d = %d %s", i, rec.Code, rec.Body.String())
		}
		var resp struct {
			UploadID string `json:"uploadId"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		u1Sessions = append(u1Sessions, resp.UploadID)
	}

	// 7th Kobo init for user1 -> 429 UPLOAD_TOO_MANY_SESSIONS.
	recLimit := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
		"filename": "u1-over.epub", "totalBytes": 4096,
	})
	if recLimit.Code != http.StatusTooManyRequests || !strings.Contains(recLimit.Body.String(), "UPLOAD_TOO_MANY_SESSIONS") {
		t.Fatalf("user1 7th kobo init = %d %s, want 429 UPLOAD_TOO_MANY_SESSIONS", recLimit.Code, recLimit.Body.String())
	}

	// Another normal user's Kobo init still succeeds.
	recU2 := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user2Key, map[string]any{
		"filename": "u2-ok.epub", "totalBytes": 4096,
	})
	if recU2.Code != http.StatusCreated {
		t.Fatalf("user2 kobo init while user1 full = %d %s", recU2.Code, recU2.Body.String())
	}
	var u2Resp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(recU2.Body.Bytes(), &u2Resp)
	doJSON(http.MethodDelete, "/admin/api/kobo-send/upload/"+u2Resp.UploadID, user2Key, nil)

	// Admin metadata init still succeeds (up to 4 per-user metadata sessions), and 5th returns 429 UPLOAD_TOO_MANY_SESSIONS.
	metaSessions := make([]string, 0, maxMetadataChunkSessionsPerUser)
	for i := 0; i < maxMetadataChunkSessionsPerUser; i++ {
		rec := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", adminKey, map[string]any{
			"filename": fmt.Sprintf("meta-%d.sqlite.zst", i), "totalBytes": 4096,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("admin metadata init #%d = %d %s", i, rec.Code, rec.Body.String())
		}
		var resp struct {
			UploadID string `json:"uploadId"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		metaSessions = append(metaSessions, resp.UploadID)
	}
	recMetaLimit := doJSON(http.MethodPost, "/admin/api/metadata/sources/upload/init", adminKey, map[string]any{
		"filename": "meta-over.sqlite.zst", "totalBytes": 4096,
	})
	if recMetaLimit.Code != http.StatusTooManyRequests || !strings.Contains(recMetaLimit.Body.String(), "UPLOAD_TOO_MANY_SESSIONS") {
		t.Fatalf("admin 5th metadata init = %d %s, want 429 UPLOAD_TOO_MANY_SESSIONS", recMetaLimit.Code, recMetaLimit.Body.String())
	}
	// Admin Kobo init is still isolated from admin metadata pool.
	recAdminKobo := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", adminKey, map[string]any{
		"filename": "admin-ok.epub", "totalBytes": 4096,
	})
	if recAdminKobo.Code != http.StatusCreated {
		t.Fatalf("admin kobo init while metadata full = %d %s", recAdminKobo.Code, recAdminKobo.Body.String())
	}
	var akResp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(recAdminKobo.Body.Bytes(), &akResp)
	doJSON(http.MethodDelete, "/admin/api/kobo-send/upload/"+akResp.UploadID, adminKey, nil)

	// Clean up user1 and metadata sessions.
	for _, id := range u1Sessions {
		doJSON(http.MethodDelete, "/admin/api/kobo-send/upload/"+id, user1Key, nil)
	}
	for _, id := range metaSessions {
		doJSON(http.MethodDelete, "/admin/api/metadata/sources/upload/"+id, adminKey, nil)
	}

	// (b) In-flight Kobo chunked sessions reserve totalBytes against user quota, including under concurrent /init.
	if err := store.SetSetting(ctx, "kobo_upload_user_quota_gib", "1"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "kobo_upload_max_book_mib", "600"); err != nil {
		t.Fatal(err)
	}

	r1 := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
		"filename": "big1.epub", "totalBytes": 600 * koboMiB,
	})
	if r1.Code != http.StatusCreated {
		t.Fatalf("first 600 MiB init = %d %s", r1.Code, r1.Body.String())
	}
	var r1Resp struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(r1.Body.Bytes(), &r1Resp)

	// Second 500 MiB init would reach 1100 MiB > 1 GiB -> 413 KOBO_QUOTA_EXCEEDED.
	r2 := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
		"filename": "big2.epub", "totalBytes": 500 * koboMiB,
	})
	if r2.Code != http.StatusRequestEntityTooLarge || !strings.Contains(r2.Body.String(), "KOBO_QUOTA_EXCEEDED") {
		t.Fatalf("second 500 MiB init = %d %s, want 413 KOBO_QUOTA_EXCEEDED", r2.Code, r2.Body.String())
	}

	// Aborting the first session frees pending quota so 500 MiB now succeeds.
	doJSON(http.MethodDelete, "/admin/api/kobo-send/upload/"+r1Resp.UploadID, user1Key, nil)
	r3 := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
		"filename": "big2-retry.epub", "totalBytes": 500 * koboMiB,
	})
	if r3.Code != http.StatusCreated {
		t.Fatalf("500 MiB init after abort = %d %s", r3.Code, r3.Body.String())
	}

	// Expired in-flight session is evicted and no longer consumes quota.
	clockMu.Lock()
	now = now.Add(chunkUploadSessionTTL + time.Minute)
	clockMu.Unlock()
	rAfterExpire := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user1Key, map[string]any{
		"filename": "after-expire.epub", "totalBytes": 600 * koboMiB,
	})
	if rAfterExpire.Code != http.StatusCreated {
		t.Fatalf("600 MiB init after expiry = %d %s", rAfterExpire.Code, rAfterExpire.Body.String())
	}

	// Concurrent /init burst for user2: 6 goroutines each requesting 350 MiB against 1 GiB quota -> at most 2 succeed.
	const workers = 6
	results := make(chan int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := doJSON(http.MethodPost, "/admin/api/kobo-send/upload/init", user2Key, map[string]any{
				"filename": fmt.Sprintf("race-%d.epub", idx), "totalBytes": 350 * koboMiB,
			})
			results <- rec.Code
		}(i)
	}
	wg.Wait()
	close(results)
	var createdCount, quotaCount int
	for code := range results {
		switch code {
		case http.StatusCreated:
			createdCount++
		case http.StatusRequestEntityTooLarge:
			quotaCount++
		default:
			t.Fatalf("unexpected concurrent /init status %d", code)
		}
	}
	if createdCount != 2 || quotaCount != workers-2 {
		t.Fatalf("concurrent /init results: created=%d quotaRejected=%d, want 2 and %d", createdCount, quotaCount, workers-2)
	}
}

func TestDefaultProxyRejectsSpoofedCloudflareHeaders(t *testing.T) {
	t.Parallel()
	// Default FK115_TRUSTED_PROXIES="" (and "default"): loopback/private reverse proxy is trusted
	// for standard XFF/XFP, but MUST ignore CF-Connecting-IP and CF-Visitor.
	for _, rawCfg := range []string{"", "default"} {
		t.Run("cfg="+rawCfg, func(t *testing.T) {
			checker := newTrustedProxyChecker(rawCfg)

			for _, peer := range []string{"127.0.0.1:41234", "172.17.0.2:41234"} {
				// Spoofed CF-Connecting-IP must not override X-Real-IP or peer fallback.
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.RemoteAddr = peer
				req.Header.Set("X-Forwarded-For", "127.0.0.1")
				req.Header.Set("CF-Connecting-IP", "203.0.113.55")
				req.Header.Set("X-Real-IP", "198.51.100.20")
				if got := checker.clientIP(req); got != "198.51.100.20" {
					t.Fatalf("peer=%s clientIP with spoofed CF-Connecting-IP = %q, want 198.51.100.20", peer, got)
				}

				reqOnlyCF := httptest.NewRequest(http.MethodGet, "/", nil)
				reqOnlyCF.RemoteAddr = peer
				reqOnlyCF.Header.Set("CF-Connecting-IP", "203.0.113.55")
				wantPeer := strings.Split(peer, ":")[0]
				if got := checker.clientIP(reqOnlyCF); got != wantPeer {
					t.Fatalf("peer=%s clientIP with only spoofed CF-Connecting-IP = %q, want %s", peer, got, wantPeer)
				}
			}
		})
	}

	// End-to-end check on default server (FK115_TRUSTED_PROXIES=""):
	// X-Forwarded-Proto: http + spoofed CF-Visitor: {"scheme":"https"} from 127.0.0.1 -> isHTTPSRequest=false.
	srv, store, _ := newV27TestServer(t, "")
	if _, err := store.ClaimAdmin(t.Context(), "owner", "StrongPassword123!"); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"127.0.0.1:41234", "172.17.0.2:41234"} {
		spoofReq := httptest.NewRequest(http.MethodGet, "/", nil)
		spoofReq.RemoteAddr = peer
		spoofReq.Header.Set("X-Forwarded-Proto", "http")
		spoofReq.Header.Set("CF-Visitor", `{"scheme":"https"}`)
		if srv.isHTTPSRequest(spoofReq) {
			t.Fatalf("default proxy peer=%s accepted spoofed CF-Visitor as HTTPS", peer)
		}

		// Standard reverse proxy / cloudflared sending X-Forwarded-Proto: https still works.
		xfpReq := httptest.NewRequest(http.MethodGet, "/", nil)
		xfpReq.RemoteAddr = peer
		xfpReq.Header.Set("X-Forwarded-Proto", "https")
		if !srv.isHTTPSRequest(xfpReq) {
			t.Fatalf("default proxy peer=%s rejected standard X-Forwarded-Proto: https", peer)
		}
	}

	// Verify Secure cookie is NOT set when default proxy forwards spoofed CF-Visitor over HTTP.
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login",
		strings.NewReader(`{"username":"owner","password":"StrongPassword123!"}`))
	loginReq.Host = "books.example.test"
	loginReq.RemoteAddr = "127.0.0.1:41234"
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("X-Forwarded-Proto", "http")
	loginReq.Header.Set("CF-Visitor", `{"scheme":"https"}`)
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d %s", loginRec.Code, loginRec.Body.String())
	}
	for _, ck := range loginRec.Result().Cookies() {
		if ck.Name == sessionCookieName && ck.Secure {
			t.Fatalf("session cookie unexpectedly marked Secure under default proxy with spoofed CF-Visitor")
		}
	}

	// Explicit Cloudflare CIDR (without cloudflare preset keyword) trusts CF headers only from Cloudflare IPs.
	cfCIDRChecker := newTrustedProxyChecker("104.16.0.0/13")
	rCF := httptest.NewRequest(http.MethodGet, "/", nil)
	rCF.RemoteAddr = "104.16.1.2:443"
	rCF.Header.Set("CF-Connecting-IP", "198.51.100.77")
	if got := cfCIDRChecker.clientIP(rCF); got != "198.51.100.77" {
		t.Fatalf("explicit CF CIDR clientIP = %q, want 198.51.100.77", got)
	}
}

func TestCleanupMetadataUploadsCleansKoboWithoutExtmetaTmp(t *testing.T) {
	t.Parallel()
	srv, store, _ := newV27TestServer(t, "")
	koboSvc, err := kobo.NewService(t.Context(), srv.runtime.DataDir, store, srv.archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)
	srv.WithKobo(koboSvc)

	// Confirm extmeta/tmp does NOT exist.
	if _, err := os.Stat(srv.metadataUploadTempDir()); !os.IsNotExist(err) {
		t.Fatalf("expected extmeta/tmp not to exist before test, err=%v", err)
	}

	staleKoboDir := filepath.Join(srv.koboUploadTempDir(), chunkUploadSessionPrefix+"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err := os.MkdirAll(staleKoboDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleKoboDir, chunkUploadPayloadFilename), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := srv.CleanupMetadataUploads(); err != nil {
		t.Fatalf("CleanupMetadataUploads: %v", err)
	}
	if _, err := os.Stat(staleKoboDir); !os.IsNotExist(err) {
		t.Fatalf("stale kobo temp dir survived CleanupMetadataUploads when extmeta/tmp missing: %v", err)
	}
}

func TestChunkedUploadPartSizeTooLargeAndCompleteRetry(t *testing.T) {
	t.Parallel()
	srv, store, bgm := newV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	adminKey, _, err := store.CreateAPIKey(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}

	covers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: srv.runtime.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := extmeta.NewManager(store, bgm, covers, srv.runtime.DataDir, nil, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)

	koboSvc, err := kobo.NewService(ctx, srv.runtime.DataDir, store, srv.archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)
	srv.WithKobo(koboSvc)

	handler := srv.Handler()
	doReq := func(method, target, contentType string, body io.Reader, streaming bool) *httptest.ResponseRecorder {
		t.Helper()
		var reqBody io.Reader = body
		if streaming && body != nil {
			reqBody = io.NopCloser(body)
		}
		req := httptest.NewRequest(method, target, reqBody)
		if streaming {
			req.ContentLength = -1
		}
		req.Header.Set("X-API-Key", adminKey)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	chunkSize := int64(1 << 20)
	oversized := bytes.Repeat([]byte("A"), int(chunkSize)+1)

	// --- Metadata: 413 explicit & streaming, tail 400 INVALID_CHUNK_SIZE, and /complete 400 retry ---
	zstPayload := buildLargeMetadataZstFixture(t, "Retry Complete Entry", int(chunkSize)+64*1024)
	metaInitBody, _ := json.Marshal(map[string]any{
		"filename": "retry.sqlite.zst", "totalBytes": len(zstPayload), "chunkBytes": chunkSize,
	})
	metaInitRec := doReq(http.MethodPost, "/admin/api/metadata/sources/upload/init", "application/json", bytes.NewReader(metaInitBody), false)
	if metaInitRec.Code != http.StatusCreated {
		t.Fatalf("meta init = %d %s", metaInitRec.Code, metaInitRec.Body.String())
	}
	var metaInit struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(metaInitRec.Body.Bytes(), &metaInit)
	metaPart0 := fmt.Sprintf("/admin/api/metadata/sources/upload/%s/parts/0", metaInit.UploadID)
	metaPart1 := fmt.Sprintf("/admin/api/metadata/sources/upload/%s/parts/1", metaInit.UploadID)
	metaComplete := fmt.Sprintf("/admin/api/metadata/sources/upload/%s/complete", metaInit.UploadID)

	// Explicit Content-Length > chunkBytes -> 413 UPLOAD_TOO_LARGE.
	if rec := doReq(http.MethodPut, metaPart0, "application/octet-stream", bytes.NewReader(oversized), false); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "UPLOAD_TOO_LARGE") {
		t.Fatalf("meta explicit oversized part0 = %d %s, want 413 UPLOAD_TOO_LARGE", rec.Code, rec.Body.String())
	}
	// Streaming (Content-Length = -1) > chunkBytes -> 413 UPLOAD_TOO_LARGE.
	if rec := doReq(http.MethodPut, metaPart0, "application/octet-stream", bytes.NewReader(oversized), true); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "UPLOAD_TOO_LARGE") {
		t.Fatalf("meta streaming oversized part0 = %d %s, want 413 UPLOAD_TOO_LARGE", rec.Code, rec.Body.String())
	}
	// Upload valid part 0.
	if rec := doReq(http.MethodPut, metaPart0, "application/octet-stream", bytes.NewReader(zstPayload[:chunkSize]), false); rec.Code != http.StatusOK {
		t.Fatalf("meta valid part0 = %d %s", rec.Code, rec.Body.String())
	}
	tailMeta := zstPayload[chunkSize:]
	// Tail part streaming > chunkBytes -> 413 UPLOAD_TOO_LARGE.
	if rec := doReq(http.MethodPut, metaPart1, "application/octet-stream", bytes.NewReader(oversized), true); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "UPLOAD_TOO_LARGE") {
		t.Fatalf("meta streaming oversized tail = %d %s, want 413 UPLOAD_TOO_LARGE", rec.Code, rec.Body.String())
	}
	// Tail part longer than expectedLen but <= chunkBytes -> 400 INVALID_CHUNK_SIZE.
	tailTooLong := append(append([]byte(nil), tailMeta...), []byte("extra12345")...)
	if rec := doReq(http.MethodPut, metaPart1, "application/octet-stream", bytes.NewReader(tailTooLong), false); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_CHUNK_SIZE") {
		t.Fatalf("meta long tail = %d %s, want 400 INVALID_CHUNK_SIZE", rec.Code, rec.Body.String())
	}
	// Tail part shorter than expectedLen -> 400 INVALID_CHUNK_SIZE.
	if rec := doReq(http.MethodPut, metaPart1, "application/octet-stream", bytes.NewReader(tailMeta[:len(tailMeta)-1]), false); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_CHUNK_SIZE") {
		t.Fatalf("meta short tail = %d %s, want 400 INVALID_CHUNK_SIZE", rec.Code, rec.Body.String())
	}
	// Upload exact tail part 1.
	if rec := doReq(http.MethodPut, metaPart1, "application/octet-stream", bytes.NewReader(tailMeta), false); rec.Code != http.StatusOK {
		t.Fatalf("meta valid tail = %d %s", rec.Code, rec.Body.String())
	}

	// /complete with malformed JSON -> 400, staged session MUST remain intact.
	if rec := doReq(http.MethodPost, metaComplete, "application/json", strings.NewReader("{bad-json"), false); rec.Code != http.StatusBadRequest {
		t.Fatalf("meta complete bad json = %d %s, want 400", rec.Code, rec.Body.String())
	}
	// /complete with invalid config kind -> 400, staged session MUST remain intact.
	if rec := doReq(http.MethodPost, metaComplete, "application/json", strings.NewReader(`{"kind":"not_supported"}`), false); rec.Code != http.StatusBadRequest {
		t.Fatalf("meta complete bad kind = %d %s, want 400", rec.Code, rec.Body.String())
	}
	// Retry /complete with valid JSON -> 201 Created!
	if rec := doReq(http.MethodPost, metaComplete, "application/json", strings.NewReader(`{"name":"Recovered Meta"}`), false); rec.Code != http.StatusCreated {
		t.Fatalf("meta complete retry after 400 = %d %s, want 201", rec.Code, rec.Body.String())
	}

	// --- Kobo: 413 explicit & streaming, tail 400 INVALID_CHUNK_SIZE, and /complete 400 retry ---
	epubPayload := buildLargeEPUBFixture(t, int(chunkSize)+64*1024)
	koboInitBody, _ := json.Marshal(map[string]any{
		"filename": "retry.epub", "totalBytes": len(epubPayload), "chunkBytes": chunkSize, "convertToKepub": false,
	})
	koboInitRec := doReq(http.MethodPost, "/admin/api/kobo-send/upload/init", "application/json", bytes.NewReader(koboInitBody), false)
	if koboInitRec.Code != http.StatusCreated {
		t.Fatalf("kobo init = %d %s", koboInitRec.Code, koboInitRec.Body.String())
	}
	var koboInit struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.Unmarshal(koboInitRec.Body.Bytes(), &koboInit)
	koboPart0 := fmt.Sprintf("/admin/api/kobo-send/upload/%s/parts/0", koboInit.UploadID)
	koboPart1 := fmt.Sprintf("/admin/api/kobo-send/upload/%s/parts/1", koboInit.UploadID)
	koboComplete := fmt.Sprintf("/admin/api/kobo-send/upload/%s/complete", koboInit.UploadID)

	if rec := doReq(http.MethodPut, koboPart0, "application/octet-stream", bytes.NewReader(oversized), false); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "KOBO_UPLOAD_TOO_LARGE") {
		t.Fatalf("kobo explicit oversized part0 = %d %s, want 413 KOBO_UPLOAD_TOO_LARGE", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, koboPart0, "application/octet-stream", bytes.NewReader(oversized), true); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "KOBO_UPLOAD_TOO_LARGE") {
		t.Fatalf("kobo streaming oversized part0 = %d %s, want 413 KOBO_UPLOAD_TOO_LARGE", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, koboPart0, "application/octet-stream", bytes.NewReader(epubPayload[:chunkSize]), false); rec.Code != http.StatusOK {
		t.Fatalf("kobo valid part0 = %d %s", rec.Code, rec.Body.String())
	}
	tailEpub := epubPayload[chunkSize:]
	tailEpubLong := append(append([]byte(nil), tailEpub...), []byte("extra12345")...)
	if rec := doReq(http.MethodPut, koboPart1, "application/octet-stream", bytes.NewReader(tailEpubLong), true); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_CHUNK_SIZE") {
		t.Fatalf("kobo long tail = %d %s, want 400 INVALID_CHUNK_SIZE", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, koboPart1, "application/octet-stream", bytes.NewReader(tailEpub), false); rec.Code != http.StatusOK {
		t.Fatalf("kobo valid tail = %d %s", rec.Code, rec.Body.String())
	}

	// /complete with malformed JSON or invalid targetDeviceId (>256) -> 400, session preserved for retry.
	if rec := doReq(http.MethodPost, koboComplete, "application/json", strings.NewReader("{bad"), false); rec.Code != http.StatusBadRequest {
		t.Fatalf("kobo complete bad json = %d %s, want 400", rec.Code, rec.Body.String())
	}
	longDevBody, _ := json.Marshal(map[string]any{"targetDeviceId": strings.Repeat("x", 257)})
	if rec := doReq(http.MethodPost, koboComplete, "application/json", bytes.NewReader(longDevBody), false); rec.Code != http.StatusBadRequest {
		t.Fatalf("kobo complete overlong device = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, koboComplete, "application/json", strings.NewReader(`{"convertToKepub":false}`), false); rec.Code != http.StatusCreated {
		t.Fatalf("kobo complete retry after 400 = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func TestChunkUploadStoreJanitorAutoCleanupAndIdleExit(t *testing.T) {
	store := newChunkUploadStore()
	store.sweepInterval = 15 * time.Millisecond

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	store.nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	baseDir := t.TempDir()
	sess := &chunkUploadSession{
		kind:       chunkUploadKindKobo,
		userID:     "u-janitor",
		filename:   "abandoned.epub",
		totalBytes: 4096,
		chunkBytes: minChunkUploadBytes,
	}
	if err := store.create(baseDir, sess); err != nil {
		t.Fatalf("store.create: %v", err)
	}
	if _, err := os.Stat(sess.dir); err != nil {
		t.Fatalf("session dir missing right after create: %v", err)
	}
	store.mu.Lock()
	running := store.janitorRunning
	store.mu.Unlock()
	if !running {
		t.Fatalf("expected janitorRunning=true after create")
	}

	// Advance clock beyond TTL without calling any further store methods.
	clockMu.Lock()
	now = now.Add(chunkUploadSessionTTL + time.Minute)
	clockMu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		active := len(store.sessions)
		stillRunning := store.janitorRunning
		store.mu.Unlock()
		_, statErr := os.Stat(sess.dir)
		if active == 0 && !stillRunning && os.IsNotExist(statErr) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	store.mu.Lock()
	active := len(store.sessions)
	stillRunning := store.janitorRunning
	store.mu.Unlock()
	if active != 0 || stillRunning {
		t.Fatalf("after janitor sweep: active=%d janitorRunning=%t, want 0 and false", active, stillRunning)
	}
	if _, err := os.Stat(sess.dir); !os.IsNotExist(err) {
		t.Fatalf("expired session dir survived janitor sweep: %v", err)
	}

	// Creating another session restarts the janitor cleanly, and discarding lets it exit on idle.
	sess2 := &chunkUploadSession{
		kind:       chunkUploadKindMetadata,
		userID:     "u-admin",
		filename:   "second.sqlite.zst",
		totalBytes: 4096,
		chunkBytes: minChunkUploadBytes,
	}
	if err := store.create(baseDir, sess2); err != nil {
		t.Fatalf("second store.create: %v", err)
	}
	store.mu.Lock()
	restarted := store.janitorRunning
	store.mu.Unlock()
	if !restarted {
		t.Fatalf("expected janitorRunning=true after restart create")
	}
	store.discardSession(sess2)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		stillRunning = store.janitorRunning
		store.mu.Unlock()
		if !stillRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if stillRunning {
		t.Fatalf("janitor did not exit after sessions became empty")
	}
}
