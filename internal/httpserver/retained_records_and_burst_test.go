package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func newRetainedTestServer(t *testing.T) (*Server, *database.Store, *oneonefive.Client, *extmeta.Manager, *thumbnail.Service, string) {
	t.Helper()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cacheMgr, err := cache.New(store, filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(tmpDir, "thumbnails"), tmpDir, logger)
	if err != nil {
		t.Fatalf("thumbnail.New: %v", err)
	}
	t.Cleanup(thumbSvc.Close)
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)
	bgmSvc, err := bangumi.NewService(store, tmpDir, logger)
	if err != nil {
		t.Fatalf("bangumi.NewService: %v", err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	metaMgr, err := extmeta.NewManager(store, bgmSvc, nil, tmpDir, logger, extmeta.ManagerOptions{
		ImportedCoversDir: filepath.Join(tmpDir, "imported-covers"),
	})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}
	t.Cleanup(metaMgr.Close)
	store.SetImportedCoverCleanup(metaMgr.RemoveUnusedImportedCovers)
	store.SetBookCustomCoverCleanup(thumbSvc.RemoveUnusedBookCustomCovers)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{
		DataDir: tmpDir,
		Host:    "127.0.0.1",
		Port:    25600,
	}, logger).WithServices(wdMgr, bgmSvc).WithMetadata(metaMgr)

	// Setup primary admin account
	if _, err := store.ClaimAdmin(context.Background(), "adminuser", "AdminPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	return srv, store, client, metaMgr, thumbSvc, tmpDir
}

func doAuthHTTP(t *testing.T, handler http.Handler, method, target string, body any, user, pass string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:25600"+target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", "http://127.0.0.1:25600")
	req.SetBasicAuth(user, pass)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestRetainedRecordsHTTPVaultAndDetailIsolation(t *testing.T) {
	ctx := context.Background()
	srv, store, _, _, thumbSvc, tmpDir := newRetainedTestServer(t)

	// Pre-create target libraries so user allowlists reference existing library rows cleanly.
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-new", Name: "NewShelf", RootCID: "r-new", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-other", Name: "OtherShelf", RootCID: "r-other", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-hidden", Name: "HiddenShelf", RootCID: "r-hidden", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	// Create three regular users:
	// - bob: allowed ONLY on lib-new, allow_nsfw=false
	// - carol: all libraries, allow_nsfw=false, zero progress in snapshot
	// - dave: allowed ONLY on lib-other (no access to lib-new)
	bob, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "bob", Password: "BobPassword123!",
		AllLibraries: false, AllowedLibraryIDs: []string{"lib-new"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	carol, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "carol", Password: "CarolPassword123!",
		AllLibraries: true, AllowNSFW: false,
	})
	if err != nil {
		t.Fatalf("create carol: %v", err)
	}
	dave, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "dave", Password: "DavePassword123!",
		AllLibraries: false, AllowedLibraryIDs: []string{"lib-other"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatalf("create dave: %v", err)
	}
	_ = dave

	// Create source library with a rich series, a rich book, an imported cover file on disk, and a custom book cover on disk.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-old", Name: "LegacyShelf", RootCID: "r-old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-old','0000000000S01','lib-old','cid-old','Star Odyssey','LegacyShelf/Star Odyssey',0,1,?,?,?)`, now, now, "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-old','0000000000B01','s-old','lib-old','fid-old','cid-old','Star Vol 01.cbz',4096,'pc-1','sha1-star',1,?,?,?)`, now, now, "seed"); err != nil {
		t.Fatal(err)
	}

	// Write a real imported cover file to disk
	pngBytes := makeTestPNGBytes(t, 30, 140, 220)
	importedRef := fmt.Sprintf("%x.png", sha256.Sum256(pngBytes))
	importedPath, ok := importedcover.Path(filepath.Join(tmpDir, "imported-covers"), importedRef)
	if !ok {
		t.Fatal("invalid imported ref")
	}
	if err := os.MkdirAll(filepath.Dir(importedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(importedPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a real custom book cover via thumbnail.Service
	customCoverName, err := thumbSvc.SaveBookCustomCover(ctx, "b-old", pngBytes)
	if err != nil {
		t.Fatalf("SaveBookCustomCover: %v", err)
	}
	customCoverDiskPath := filepath.Join(tmpDir, "book-covers", customCoverName)
	if _, err := os.Stat(customCoverDiskPath); err != nil {
		t.Fatalf("expected book custom cover on disk: %v", err)
	}

	col, err := store.CreateCollection(ctx, "SciFiFavs", false, []string{"s-old"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "SciFiList", "", true, []string{"b-old"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,summary,summary_lock,match_origin,updated_at)
VALUES('s-old', 88123, '星际奥德赛（精校）', 1, '手工简介内容', 1, 'manual', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{{
		SeriesID: "s-old", SourceID: database.CoverCandidateSourceManual, CoverKind: database.CoverKindImportedFile, CoverRef: importedRef,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
UPDATE book_metadata SET title='星际第一卷', title_lock=1, match_origin='manual', cover_source='custom', updated_at=? WHERE book_id='b-old'`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES
('admin', 'b-old', 's-old', 0, 10, '2026-04-01T10:00:00Z'),
(?, 'b-old', 's-old', 0, 33, '2026-04-01T11:00:00Z')`, bob.ID); err != nil {
		t.Fatal(err)
	}

	// Test invalid retain_user_records query returns 400 without deleting library!
	recBad := doAuthHTTP(t, srv.Handler(), http.MethodDelete, "/admin/api/libraries/lib-old?retain_user_records=maybe", nil, "adminuser", "AdminPass123!", nil)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid retain_user_records status=%d body=%s", recBad.Code, recBad.Body.String())
	}

	// Delete lib-old with default retain_user_records=true via HTTP!
	recDel := doAuthHTTP(t, srv.Handler(), http.MethodDelete, "/admin/api/libraries/lib-old", nil, "adminuser", "AdminPass123!", nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE /admin/api/libraries/lib-old status=%d body=%s", recDel.Code, recDel.Body.String())
	}
	// Disk covers MUST STILL EXIST while retained!
	if _, err := os.Stat(importedPath); err != nil {
		t.Fatalf("imported cover on disk must survive library delete while retained: %v", err)
	}
	if _, err := os.Stat(customCoverDiskPath); err != nil {
		t.Fatalf("book custom cover on disk must survive library delete while retained: %v", err)
	}

	// Non-admin user calling ANY /admin/api/retained-records* MUST get 403!
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/admin/api/retained-records"},
		{http.MethodPost, "/admin/api/retained-records/restore-matched"},
		{http.MethodPost, "/admin/api/retained-records/ret_x/restore"},
		{http.MethodDelete, "/admin/api/retained-records/ret_x"},
		{http.MethodDelete, "/admin/api/retained-records"},
	} {
		rec := doAuthHTTP(t, srv.Handler(), ep.method, ep.path, nil, "bob", "BobPassword123!", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s expected 403, got %d body=%s", ep.method, ep.path, rec.Code, rec.Body.String())
		}
	}

	// Re-scan the series/book into lib-new / lib-hidden under brand-new IDs + TSIDs
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-new','0000000000SN1','lib-new','cid-new','Star Odyssey','NewShelf/Star Odyssey',0,1,?,?,?),
('s-nsfw','0000000000SN2','lib-new','cid-nsfw','Star Odyssey','NewShelf/Star Odyssey NSFW',0,1,?,?,?),
('s-hid','0000000000SN3','lib-hidden','cid-hid','Star Odyssey','HiddenShelf/Star Odyssey',0,1,?,?,?)`,
		now, now, "seed", now, now, "seed", now, now, "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('s-nsfw',1,?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b-new','0000000000BN1','s-new','lib-new','fid-new','cid-new','Star Vol 01.cbz',4096,'pc-2','sha1-star',1,?,?,?),
('b-nsfw','0000000000BN2','s-nsfw','lib-new','fid-nsfw','cid-nsfw','Star Vol 01.cbz',4096,'pc-3','sha1-star',1,?,?,?),
('b-hid','0000000000BN3','s-hid','lib-hidden','fid-hid','cid-hid','Star Vol 01.cbz',4096,'pc-4','sha1-star',1,?,?,?)`,
		now, now, "seed", now, now, "seed", now, now, "seed"); err != nil {
		t.Fatal(err)
	}
	// Seed NEWER progress for admin on b-new so restore must NOT regress admin's page 88!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at)
VALUES('admin', 'b-new', 's-new', 0, 88, '2026-04-09T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	// Admin lists vault records -> sees 2 records, both matched to live targets!
	recList := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/admin/api/retained-records?q=Star&page=0&size=20", nil, "adminuser", "AdminPass123!", nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/retained-records status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Items              []map[string]any `json:"items"`
		Total              int              `json:"total"`
		MatchedCount       int              `json:"matchedCount"`
		MatchedCountApprox bool             `json:"matchedCountApprox"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.Total != 2 || listResp.MatchedCount != 2 || listResp.MatchedCountApprox {
		t.Fatalf("expected total=2 matchedCount=2 matchedCountApprox=false, got %+v", listResp)
	}

	// UserScope fail-closed isolation checks:
	// 1) dave (not allowed lib-new) -> 404 on both series and book endpoints!
	for _, path := range []string{
		"/api/v1/series/0000000000SN1/retained-matches",
		"/api/v1/books/0000000000BN1/retained-matches",
	} {
		rec := doAuthHTTP(t, srv.Handler(), http.MethodGet, path, nil, "dave", "DavePassword123!", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("dave unauthorized %s expected 404, got %d", path, rec.Code)
		}
	}
	// 2) bob on NSFW series/book (allow_nsfw=false) -> 404!
	for _, path := range []string{
		"/api/v1/series/0000000000SN2/retained-matches",
		"/api/v1/books/0000000000BN2/retained-matches",
	} {
		rec := doAuthHTTP(t, srv.Handler(), http.MethodGet, path, nil, "bob", "BobPassword123!", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bob NSFW %s expected 404, got %d", path, rec.Code)
		}
	}
	// 3) Hidden library -> 404 even for admin on Komga detail endpoint!
	recHid := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/api/v1/series/0000000000SN3/retained-matches", nil, "adminuser", "AdminPass123!", nil)
	if recHid.Code != http.StatusNotFound {
		t.Fatalf("hidden library expected 404, got %d", recHid.Code)
	}
	// 4) carol (has library access, but ZERO own progress in snapshot) -> canRestoreOwnProgress=false, records=[], zero leak!
	recCarol := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/api/v1/series/0000000000SN1/retained-matches", nil, "carol", "CarolPassword123!", nil)
	if recCarol.Code != http.StatusOK {
		t.Fatalf("carol GET retained-matches status=%d", recCarol.Code)
	}
	if strings.Contains(recCarol.Body.String(), "LegacyShelf") || strings.Contains(recCarol.Body.String(), "星际奥德赛") || strings.Contains(recCarol.Body.String(), "hasManualMeta") {
		t.Fatalf("carol response leaked admin metadata/library info: %s", recCarol.Body.String())
	}
	var carolBody map[string]any
	_ = json.Unmarshal(recCarol.Body.Bytes(), &carolBody)
	if carolBody["canRestoreOwnProgress"] != false || len(carolBody["records"].([]any)) != 0 {
		t.Fatalf("carol expected empty own progress, got %+v", carolBody)
	}
	_ = carol

	// 5) bob (has own progress page=33) -> sees ONLY own progress, zero admin meta/library info, and restores ONLY own progress!
	recBobMatch := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/api/v1/series/0000000000SN1/retained-matches", nil, "bob", "BobPassword123!", nil)
	if recBobMatch.Code != http.StatusOK {
		t.Fatalf("bob GET retained-matches status=%d body=%s", recBobMatch.Code, recBobMatch.Body.String())
	}
	if strings.Contains(recBobMatch.Body.String(), "LegacyShelf") || strings.Contains(recBobMatch.Body.String(), "hasManualMeta") || strings.Contains(recBobMatch.Body.String(), "collectionCount") {
		t.Fatalf("bob response leaked admin fields: %s", recBobMatch.Body.String())
	}
	var bobMatchBody struct {
		IsAdmin               bool             `json:"isAdmin"`
		CanRestoreOwnProgress bool             `json:"canRestoreOwnProgress"`
		Records               []map[string]any `json:"records"`
	}
	_ = json.Unmarshal(recBobMatch.Body.Bytes(), &bobMatchBody)
	if bobMatchBody.IsAdmin || !bobMatchBody.CanRestoreOwnProgress || len(bobMatchBody.Records) != 1 || bobMatchBody.Records[0]["page"] != float64(33) {
		t.Fatalf("unexpected bob match payload: %+v", bobMatchBody)
	}

	// Bob restores via TSID short ID with X-FK115-User-Id header
	recBobRestore := doAuthHTTP(t, srv.Handler(), http.MethodPost, "/api/v1/series/0000000000SN1/retained-restore", map[string]any{}, "bob", "BobPassword123!", map[string]string{
		"X-FK115-User-Id": bob.ID,
	})
	if recBobRestore.Code != http.StatusOK {
		t.Fatalf("bob POST retained-restore status=%d body=%s", recBobRestore.Code, recBobRestore.Body.String())
	}
	var bobPage int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id=? AND book_id='b-new'`, bob.ID).Scan(&bobPage); err != nil || bobPage != 33 {
		t.Fatalf("bob restored page=%d err=%v, want 33", bobPage, err)
	}
	// Metadata MUST NOT be restored by bob!
	if bm, found, _ := store.BookMetadataByID(ctx, "b-new"); found && bm.Title != "" {
		t.Fatalf("bob must not restore book metadata: %+v", bm)
	}

	// 6) Admin sees full summary on /api/v1/series/0000000000SN1/retained-matches and restores everything!
	recAdmMatch := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/api/v1/series/0000000000SN1/retained-matches", nil, "adminuser", "AdminPass123!", nil)
	if recAdmMatch.Code != http.StatusOK {
		t.Fatalf("admin GET retained-matches status=%d", recAdmMatch.Code)
	}
	var admMatchBody map[string]any
	_ = json.Unmarshal(recAdmMatch.Body.Bytes(), &admMatchBody)
	if admMatchBody["isAdmin"] != true || admMatchBody["canRestore"] != true || admMatchBody["hasManualMeta"] != true || admMatchBody["hasCustomCover"] != true {
		t.Fatalf("unexpected admin match body: %+v", admMatchBody)
	}

	recAdmRestore := doAuthHTTP(t, srv.Handler(), http.MethodPost, "/api/v1/series/0000000000SN1/retained-restore", map[string]any{}, "adminuser", "AdminPass123!", map[string]string{
		"X-FK115-User-Id": database.PrimaryAdminUserID,
	})
	if recAdmRestore.Code != http.StatusOK {
		t.Fatalf("admin POST retained-restore status=%d body=%s", recAdmRestore.Code, recAdmRestore.Body.String())
	}

	// Verify admin's NEWER progress (page=88) was NOT overwritten, while meta + cover + collection + readlist WERE restored!
	var adminPage int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id='admin' AND book_id='b-new'`).Scan(&adminPage); err != nil || adminPage != 88 {
		t.Fatalf("admin newer progress page=%d err=%v, want 88", adminPage, err)
	}
	newS, _ := store.SeriesByID(ctx, "s-new")
	sm, err := store.SeriesMetadataByID(ctx, newS)
	if err != nil || sm.Title != "星际奥德赛（精校）" || !sm.TitleLock {
		t.Fatalf("series metadata not restored: %+v err=%v", sm, err)
	}
	bm, found, err := store.BookMetadataByID(ctx, "b-new")
	if err != nil || !found || bm.Title != "星际第一卷" || bm.CustomCoverPath != customCoverName {
		t.Fatalf("book metadata/custom cover not restored: found=%v %+v err=%v", found, bm, err)
	}
	var colCnt, rlCnt int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s-new'`, col.ID).Scan(&colCnt)
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b-new'`, rl.ID).Scan(&rlCnt)
	if colCnt != 1 || rlCnt != 1 {
		t.Fatalf("collection/readlist not restored: col=%d rl=%d", colCnt, rlCnt)
	}
	// Disk covers MUST STILL EXIST after restore!
	if _, err := os.Stat(importedPath); err != nil {
		t.Fatalf("imported cover deleted after restore: %v", err)
	}
	if _, err := os.Stat(customCoverDiskPath); err != nil {
		t.Fatalf("book custom cover deleted after restore: %v", err)
	}

	// 7) Now delete lib-new with default retain=true, then permanently DELETE from vault -> disk covers MUST be deleted!
	recDel2 := doAuthHTTP(t, srv.Handler(), http.MethodDelete, "/admin/api/libraries/lib-new", nil, "adminuser", "AdminPass123!", nil)
	if recDel2.Code != http.StatusNoContent {
		t.Fatalf("DELETE lib-new status=%d", recDel2.Code)
	}
	if _, err := os.Stat(importedPath); err != nil {
		t.Fatalf("imported cover must remain on disk while retained after lib-new delete: %v", err)
	}
	recClear := doAuthHTTP(t, srv.Handler(), http.MethodDelete, "/admin/api/retained-records", nil, "adminuser", "AdminPass123!", nil)
	if recClear.Code != http.StatusOK {
		t.Fatalf("DELETE /admin/api/retained-records status=%d body=%s", recClear.Code, recClear.Body.String())
	}
	if _, err := os.Stat(importedPath); !os.IsNotExist(err) {
		t.Fatalf("imported cover must be removed after permanent vault clear, err=%v", err)
	}
	if _, err := os.Stat(customCoverDiskPath); !os.IsNotExist(err) {
		t.Fatalf("book custom cover must be removed after permanent vault clear, err=%v", err)
	}

	// 8) Verify DELETE /admin/api/libraries/{id}?retain_user_records=0 writes ZERO retained records!
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib-purge", Name: "PurgeShelf", RootCID: "r-purge", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-purge','0000000000SP1','lib-purge','cid-p','PurgeWork','PurgeShelf/PurgeWork',0,1,?,?,?)`, now, now, "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-purge','0000000000BP1','s-purge','lib-purge','fid-p','cid-p','Purge01.cbz',512,'pc-p','',1,?,?,?)`, now, now, "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at)
VALUES('admin', 'b-purge', 's-purge', 1, 10, ?)`, now); err != nil {
		t.Fatal(err)
	}
	recPurge := doAuthHTTP(t, srv.Handler(), http.MethodDelete, "/admin/api/libraries/lib-purge?retain_user_records=0", nil, "adminuser", "AdminPass123!", nil)
	if recPurge.Code != http.StatusNoContent {
		t.Fatalf("DELETE lib-purge?retain_user_records=0 status=%d", recPurge.Code)
	}
	recAfterPurge := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/admin/api/retained-records", nil, "adminuser", "AdminPass123!", nil)
	var afterPurge struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(recAfterPurge.Body.Bytes(), &afterPurge)
	if afterPurge.Total != 0 {
		t.Fatalf("retain_user_records=0 must store 0 records, got %d", afterPurge.Total)
	}
}

func Test115ApiRateBurstAdminAndAgentSettings(t *testing.T) {
	srv, _, client, _, _, _ := newRetainedTestServer(t)

	// 1. Default setting is "1" and live limiter burst is 1
	recGet := doAuthHTTP(t, srv.Handler(), http.MethodGet, "/admin/api/settings", nil, "adminuser", "AdminPass123!", nil)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/settings status=%d", recGet.Code)
	}
	var settings map[string]any
	if err := json.Unmarshal(recGet.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if settings["api_rate_burst"] != "1" {
		t.Fatalf("default api_rate_burst = %v, want \"1\"", settings["api_rate_burst"])
	}
	if client.LimiterBurst() != 1 {
		t.Fatalf("default LimiterBurst = %d, want 1", client.LimiterBurst())
	}

	// 2. Invalid values rejected with 400 INVALID_SETTING on both admin PUT and agent PATCH
	for _, bad := range []any{"0", "-1", "21", "abc", "3.5", 0, 21, 3.5} {
		recAdmin := doAuthHTTP(t, srv.Handler(), http.MethodPut, "/admin/api/settings", map[string]any{"api_rate_burst": bad}, "adminuser", "AdminPass123!", nil)
		if recAdmin.Code != http.StatusBadRequest || !strings.Contains(recAdmin.Body.String(), "INVALID_SETTING") {
			t.Fatalf("admin PUT api_rate_burst=%v expected 400 INVALID_SETTING, got %d %s", bad, recAdmin.Code, recAdmin.Body.String())
		}
		recAgent := doAuthHTTP(t, srv.Handler(), http.MethodPatch, "/api/agent/v1/settings", map[string]any{"api_rate_burst": bad}, "adminuser", "AdminPass123!", nil)
		if recAgent.Code != http.StatusBadRequest || !strings.Contains(recAgent.Body.String(), "INVALID_SETTING") {
			t.Fatalf("agent PATCH api_rate_burst=%v expected 400 INVALID_SETTING, got %d %s", bad, recAgent.Code, recAgent.Body.String())
		}
	}

	// 3. Valid admin PUT hot-reloads client.LimiterBurst()
	recPut := doAuthHTTP(t, srv.Handler(), http.MethodPut, "/admin/api/settings", map[string]any{"api_rate_burst": "3"}, "adminuser", "AdminPass123!", nil)
	if recPut.Code != http.StatusOK {
		t.Fatalf("admin PUT api_rate_burst=3 status=%d body=%s", recPut.Code, recPut.Body.String())
	}
	if client.LimiterBurst() != 3 {
		t.Fatalf("after admin PUT(3) LimiterBurst() = %d, want 3", client.LimiterBurst())
	}

	// 4. Valid agent PATCH hot-reloads client.LimiterBurst()
	recPatch := doAuthHTTP(t, srv.Handler(), http.MethodPatch, "/api/agent/v1/settings", map[string]any{"api_rate_burst": 20}, "adminuser", "AdminPass123!", nil)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("agent PATCH api_rate_burst=20 status=%d body=%s", recPatch.Code, recPatch.Body.String())
	}
	if client.LimiterBurst() != 20 {
		t.Fatalf("after agent PATCH(20) LimiterBurst() = %d, want 20", client.LimiterBurst())
	}
}
