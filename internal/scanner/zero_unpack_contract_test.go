package scanner_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/unpacktrap"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const zeroUnpackTestPassword = "ZeroUnpackPass123!"

func buildZeroUnpackPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 24; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func buildZeroUnpackCBZ(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 1; i <= 2; i++ {
		w, err := zw.CreateHeader(&zip.FileHeader{
			Name:   fmt.Sprintf("%03d.png", i),
			Method: zip.Store,
		})
		if err != nil {
			t.Fatalf("zip CreateHeader: %v", err)
		}
		if _, err := w.Write(buildZeroUnpackPNG(t, r+uint8(i*10), g, b)); err != nil {
			t.Fatalf("zip Write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	return buf.Bytes()
}

func buildSyntheticAllAgesBangumiZip(t *testing.T, zipPath string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addFile := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	addFile("subject.jsonlines", strings.Join([]string{
		`{"id":900101,"type":1,"platform":1001,"name":"Starlight Voyage","name_cn":"星尘航海录","infobox":"{{Infobox animanga/Manga\n|中文名= 星尘航海录\n|出版社= 晴空文库\n|册数= 6\n}}","summary":"架空星海冒险全年龄测试作品","nsfw":false,"tags":[{"name":"冒险","count":30}],"meta_tags":["奇幻"],"score":8.6,"rank":120,"date":"2024-03-01","series":true}`,
		`{"id":900102,"type":1,"platform":1001,"name":"Breeze Botanical Journal","name_cn":"微风植物志","infobox":"{{Infobox animanga/Manga\n|中文名= 微风植物志\n|出版社= 晴空文库\n|册数= 4\n}}","summary":"架空植物手账全年龄测试作品","nsfw":false,"tags":[{"name":"日常","count":25}],"meta_tags":["治愈"],"score":8.2,"rank":260,"date":"2024-06-01","series":true}`,
		`{"id":900103,"type":1,"platform":1001,"name":"Azure Workshop Chronicle","name_cn":"青空工坊纪事","infobox":"{{Infobox animanga/Manga\n|中文名= 青空工坊纪事\n|出版社= 晨风书房\n|册数= 5\n}}","summary":"架空木工手作全年龄测试作品","nsfw":false,"tags":[{"name":"日常","count":20}],"meta_tags":["生活"],"score":8.1,"rank":310,"date":"2024-08-01","series":true}`,
		`{"id":900104,"type":1,"platform":1001,"name":"Cloudtop Observatory","name_cn":"云端天文台","infobox":"{{Infobox animanga/Manga\n|中文名= 云端天文台\n|出版社= 晨风书房\n|册数= 3\n}}","summary":"架空观星物语全年龄测试作品","nsfw":false,"tags":[{"name":"科幻","count":18}],"meta_tags":["奇幻"],"score":8.3,"rank":220,"date":"2025-01-01","series":true}`,
	}, "\n")+"\n")
	addFile("subject-relations.jsonlines", "")
	addFile("subject-persons.jsonlines", "")
	addFile("person.jsonlines", "")
	if err := zw.Close(); err != nil {
		t.Fatalf("close bangumi zip: %v", err)
	}
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write bangumi zip: %v", err)
	}
}

func buildSyntheticAllAgesExtmetaSource(t *testing.T, ctx context.Context, store *database.Store, dir string) database.MetadataSource {
	t.Helper()
	upstreamPath := filepath.Join(dir, "extmeta-upstream.sqlite")
	sidecarPath := filepath.Join(dir, "extmeta-sidecar.db")

	db, err := sql.Open("sqlite", upstreamPath)
	if err != nil {
		t.Fatalf("open extmeta upstream: %v", err)
	}
	_, err = db.ExecContext(ctx, `
CREATE TABLE gallery (
  gid INTEGER PRIMARY KEY,
  token TEXT,
  title TEXT,
  title_jpn TEXT,
  category TEXT,
  thumb TEXT,
  uploader TEXT,
  posted INTEGER,
  filecount INTEGER,
  filesize INTEGER,
  expunged INTEGER DEFAULT 0,
  removed INTEGER DEFAULT 0,
  replaced INTEGER DEFAULT 0,
  rating REAL DEFAULT 4.5,
  root_gid INTEGER DEFAULT 0
);
INSERT INTO gallery(gid, token, title, title_jpn, category, thumb, uploader, posted, filecount, filesize) VALUES
  (70001, 'tok1', 'Breeze Botanical Journal', '微风植物志', 'Non-H', '', 'fixture', 1710000000, 32, 102400),
  (70002, 'tok2', 'Azure Workshop Chronicle', '青空工坊纪事', 'Non-H', '', 'fixture', 1710000100, 40, 204800),
  (70003, 'tok3', 'Cloudtop Observatory', '云端天文台', 'Non-H', '', 'fixture', 1710000200, 28, 153600);
`)
	_ = db.Close()
	if err != nil {
		t.Fatalf("seed extmeta upstream: %v", err)
	}
	if err := extmeta.BuildSidecarIndex(ctx, upstreamPath, sidecarPath, extmeta.SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	src, err := store.UpsertMetadataSource(ctx, database.MetadataSource{
		ID:          "ext-zero-unpack-fixture",
		SourceKey:   "ext-zero-unpack-fixture",
		Kind:        extmeta.KindOfflineSQLite,
		SchemaType:  extmeta.SchemaGalleryV1,
		Name:        "All-Ages Offline Gallery Fixture",
		LocalPath:   upstreamPath,
		SidecarPath: sidecarPath,
		NSFWRule:    "auto",
		Enabled:     true,
		Ready:       true,
		EntryCount:  3,
	})
	if err != nil {
		t.Fatalf("UpsertMetadataSource: %v", err)
	}
	return src
}

func waitScanRunDone(t *testing.T, ctx context.Context, scanMgr *scanner.Manager, runID string) database.ScanRun {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err := scanMgr.Run(ctx, runID)
		if err == nil && (run.Status == "success" || run.Status == "failed" || run.Status == "canceled") {
			return run
		}
		time.Sleep(20 * time.Millisecond)
	}
	run, _ := scanMgr.Run(ctx, runID)
	t.Fatalf("timed out waiting for scan run %s (last=%+v)", runID, run)
	return run
}

func waitBangumiBatchDone(t *testing.T, ctx context.Context, svc *bangumi.Service, runID string) database.BangumiScrapeRun {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err := svc.Run(ctx, runID)
		if err == nil && (run.Status == "success" || run.Status == "failed" || run.Status == "canceled") {
			return run
		}
		time.Sleep(20 * time.Millisecond)
	}
	run, _ := svc.Run(ctx, runID)
	t.Fatalf("timed out waiting for bangumi batch %s (last=%+v)", runID, run)
	return run
}

func waitExtmetaScrapeDone(t *testing.T, ctx context.Context, mgr *extmeta.Manager, runID string) extmeta.ScrapeRun {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err := mgr.ScrapeRunByID(ctx, runID)
		if err == nil && (run.Status == "success" || run.Status == "failed" || run.Status == "canceled") {
			return run
		}
		time.Sleep(20 * time.Millisecond)
	}
	run, _ := mgr.ScrapeRunByID(ctx, runID)
	t.Fatalf("timed out waiting for extmeta scrape %s (last=%+v)", runID, run)
	return run
}

func doAuthGET(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "bookshelf.example.test"
	req.RemoteAddr = "127.0.0.1:41234"
	req.SetBasicAuth("owner", zeroUnpackTestPassword)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestZeroUnpackFourSourcesFiveStagesContract(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", zeroUnpackTestPassword); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if err := store.SetSetting(ctx, kobo.SettingAutoPreconvertEnabled, "false"); err != nil {
		t.Fatalf("disable kobo auto preconvert: %v", err)
	}

	guard := unpacktrap.New()

	// Build real valid CBZ fixtures (all fictional all-ages titles).
	localStarCBZ := buildZeroUnpackCBZ(t, 40, 120, 210)
	localBreezeCBZ := buildZeroUnpackCBZ(t, 50, 160, 110)
	localStarVol2CBZ := buildZeroUnpackCBZ(t, 70, 140, 220)
	davStarCBZ := buildZeroUnpackCBZ(t, 120, 80, 200)
	davWorkshopCBZ := buildZeroUnpackCBZ(t, 160, 110, 60)
	davStarVol2CBZ := buildZeroUnpackCBZ(t, 140, 95, 210)
	cloudStarCBZ := buildZeroUnpackCBZ(t, 90, 150, 180)
	cloudObsCBZ := buildZeroUnpackCBZ(t, 110, 130, 200)

	// 1) Local physical library guarded by LocalDiskTrap (chmod 0000 while armed on non-root Unix).
	localRoot := filepath.Join(dir, "local-comics")
	localTrap := unpacktrap.NewLocalDiskTrap(t, guard, localRoot)
	localTrap.WriteArchive("星尘航海录/Vol.01.cbz", localStarCBZ)
	localTrap.WriteArchive("微风植物志/Vol.01.cbz", localBreezeCBZ)

	localLocator := "local:" + localRoot
	localLib := database.Library{
		ID:           id.Library(localLocator),
		Name:         "本地测试书库",
		ProviderType: database.ProviderLocal,
		RootCID:      localLocator,
		RootPath:     localRoot,
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, localLib); err != nil {
		t.Fatalf("UpsertLibrary(local): %v", err)
	}

	// 2) WebDAV physical library guarded by unpacktrap.WebDAVServer.
	davSrv := unpacktrap.NewWebDAVServer(t, guard, "/comics", map[string][]byte{
		"星尘航海录/Vol.01.cbz":  davStarCBZ,
		"青空工坊纪事/Vol.01.cbz": davWorkshopCBZ,
	})
	wdAcct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name:          "ZeroUnpackWebDAV",
			BaseURL:       davSrv.URL(),
			RatePerSecond: 100,
		},
	}, false)
	if err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	davLocator := "webdav:" + wdAcct.ID + ":" + davSrv.RootPath()
	davLib := database.Library{
		ID:              id.Library(davLocator),
		Name:            "WebDAV测试书库",
		ProviderType:    database.ProviderWebDAV,
		WebDAVAccountID: wdAcct.ID,
		RootCID:         davLocator,
		RootPath:        davSrv.RootPath(),
		Enabled:         true,
	}
	if err := store.UpsertLibrary(ctx, davLib); err != nil {
		t.Fatalf("UpsertLibrary(webdav): %v", err)
	}

	// 3) 115 physical library guarded by unpacktrap.OneOneFiveMock (API + direct download trap).
	cloudMock := unpacktrap.NewOneOneFiveMock(t, guard, "1000", "云盘测试书库")
	cloudMock.AddDir("1000", "1001", "星尘航海录")
	cloudMock.AddFile("1001", "f-star-1", "pc-star-1", "Vol.01.cbz", "sha1-star-1", cloudStarCBZ)
	cloudMock.AddDir("1000", "1002", "云端天文台")
	cloudMock.AddFile("1002", "f-obs-1", "pc-obs-1", "Vol.01.cbz", "sha1-obs-1", cloudObsCBZ)

	client115 := cloudMock.NewClient(t, store, logger)
	cloudLib := database.Library{
		ID:           id.Library("1000"),
		Name:         "115测试书库",
		ProviderType: database.Provider115,
		RootCID:      "1000",
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, cloudLib); err != nil {
		t.Fatalf("UpsertLibrary(115): %v", err)
	}

	// Wire full service stack (cache, webdav, archive, thumbnail, scanner, bangumi, extmeta, httpserver).
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	webdavMgr := webdav.NewManager()
	t.Cleanup(webdavMgr.Close)

	archSvc := archive.NewServiceWithWebDAV(store, client115, webdavMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)

	scanMgr := scanner.NewWithWebDAV(store, client115, webdavMgr, logger)
	t.Cleanup(scanMgr.Close)

	bgmSvc, err := bangumi.NewServiceDeferred(store, dir, logger)
	if err != nil {
		t.Fatalf("bangumi.NewServiceDeferred: %v", err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	bgmZip := filepath.Join(dir, "bangumi-fixture.zip")
	buildSyntheticAllAgesBangumiZip(t, bgmZip)
	if err := bgmSvc.ImportArchiveZip(ctx, bgmZip, "bangumi-fixture.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("ImportArchiveZip: %v", err)
	}

	extSrc := buildSyntheticAllAgesExtmetaSource(t, ctx, store, dir)
	extMgr, err := extmeta.NewManager(store, bgmSvc, nil, dir, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}
	t.Cleanup(extMgr.Close)

	srv := httpserver.New(store, client115, scanMgr, cacheMgr, archSvc, thumbSvc, nil, nil, httpserver.RuntimeInfo{DataDir: dir}, logger).
		WithServices(webdavMgr, bgmSvc).
		WithMetadata(extMgr)
	t.Cleanup(srv.Close)

	// =========================================================================
	// Stage 1: Full ScanLibrary (localfs + webdav + 115) + CommitScopedRefresh
	// =========================================================================
	for _, lib := range []database.Library{localLib, davLib, cloudLib} {
		run, err := scanMgr.StartLibrary(ctx, lib.ID, "manual")
		if err != nil {
			t.Fatalf("StartLibrary(%s): %v", lib.ProviderType, err)
		}
		done := waitScanRunDone(t, ctx, scanMgr, run.ID)
		if done.Status != "success" {
			t.Fatalf("scan %s failed: %+v", lib.ProviderType, done)
		}
	}

	// Incremental CommitScopedRefresh adding Vol.02.cbz to localfs & webdav without opening files.
	now := time.Now().UTC()
	localTrap.WriteArchive("星尘航海录/Vol.02.cbz", localStarVol2CBZ)
	localRes, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: localLib.ID,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID:    "星尘航海录",
			DirName:      "星尘航海录",
			RelativePath: filepath.Base(localRoot) + "/星尘航海录",
			ModifiedAt:   now,
			Files: []database.ScopedRefreshFile{
				{FileID: "星尘航海录/Vol.01.cbz", Name: "Vol.01.cbz", Size: int64(len(localStarCBZ)), FileCreatedAt: now, FileModifiedAt: now},
				{FileID: "星尘航海录/Vol.02.cbz", Name: "Vol.02.cbz", Size: int64(len(localStarVol2CBZ)), FileCreatedAt: now, FileModifiedAt: now},
			},
		}},
	})
	if err != nil || !localRes.Changed || localRes.BooksAdded != 1 {
		t.Fatalf("local CommitScopedRefresh = (%+v, %v), want BooksAdded=1", localRes, err)
	}

	davSrv.PutFile("星尘航海录/Vol.02.cbz", davStarVol2CBZ)
	davRes, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: davLib.ID,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID:    "星尘航海录",
			DirName:      "星尘航海录",
			RelativePath: "comics/星尘航海录",
			ModifiedAt:   now,
			Files: []database.ScopedRefreshFile{
				{FileID: "星尘航海录/Vol.01.cbz", Name: "Vol.01.cbz", Size: int64(len(davStarCBZ)), FileCreatedAt: now, FileModifiedAt: now},
				{FileID: "星尘航海录/Vol.02.cbz", Name: "Vol.02.cbz", Size: int64(len(davStarVol2CBZ)), FileCreatedAt: now, FileModifiedAt: now},
			},
		}},
	})
	if err != nil || !davRes.Changed || davRes.BooksAdded != 1 {
		t.Fatalf("webdav CommitScopedRefresh = (%+v, %v), want BooksAdded=1", davRes, err)
	}

	booksAfterScan, totalAfterScan, err := store.BooksPage(ctx, database.BookQuery{Unpaged: true})
	if err != nil || totalAfterScan != 8 || len(booksAfterScan) != 8 {
		t.Fatalf("expected 8 scanned physical books (3 local + 3 webdav + 2 115), got total=%d err=%v", totalAfterScan, err)
	}
	for _, b := range booksAfterScan {
		if b.PageCount != 0 {
			t.Fatalf("stage 1 must leave book cold (page_count=0), got %+v", b)
		}
	}
	guard.AssertZeroHits(t, "stage-1-scan-and-scoped-refresh")

	// =========================================================================
	// Stage 2: Empty-root wipe protection across localfs, webdav, and 115
	// =========================================================================
	// 2a. Local empty root (temporarily relocate subdirectories outside root).
	quarantineDir := filepath.Join(dir, "local-quarantine")
	if err := os.MkdirAll(quarantineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(localRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		if err := os.Rename(filepath.Join(localRoot, de.Name()), filepath.Join(quarantineDir, de.Name())); err != nil {
			t.Fatal(err)
		}
	}
	emptyLocalRun, err := scanMgr.StartLibrary(ctx, localLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(empty local): %v", err)
	}
	emptyLocalDone := waitScanRunDone(t, ctx, scanMgr, emptyLocalRun.ID)
	if emptyLocalDone.Status != "failed" || !strings.Contains(emptyLocalDone.Error, "appears empty") {
		t.Fatalf("expected empty local root scan failure, got %+v", emptyLocalDone)
	}
	// Restore local subdirectories immediately.
	for _, de := range entries {
		if err := os.Rename(filepath.Join(quarantineDir, de.Name()), filepath.Join(localRoot, de.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if _, cnt, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{localLib.ID}, Unpaged: true}); err != nil || cnt != 3 {
		t.Fatalf("local books after empty-root protection = %d (err=%v), want 3", cnt, err)
	}

	// 2b. WebDAV empty root.
	davSrv.SetRootEmpty(true)
	emptyDavRun, err := scanMgr.StartLibrary(ctx, davLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(empty webdav): %v", err)
	}
	emptyDavDone := waitScanRunDone(t, ctx, scanMgr, emptyDavRun.ID)
	davSrv.SetRootEmpty(false)
	if emptyDavDone.Status != "failed" || !strings.Contains(emptyDavDone.Error, "appears empty") {
		t.Fatalf("expected empty webdav root scan failure, got %+v", emptyDavDone)
	}
	if _, cnt, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{davLib.ID}, Unpaged: true}); err != nil || cnt != 3 {
		t.Fatalf("webdav books after empty-root protection = %d (err=%v), want 3", cnt, err)
	}

	// 2c. 115 empty root.
	cloudMock.SetRootEmpty(true)
	emptyCloudRun, err := scanMgr.StartLibrary(ctx, cloudLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(empty 115): %v", err)
	}
	emptyCloudDone := waitScanRunDone(t, ctx, scanMgr, emptyCloudRun.ID)
	cloudMock.SetRootEmpty(false)
	if emptyCloudDone.Status != "failed" || !strings.Contains(emptyCloudDone.Error, "appears empty") {
		t.Fatalf("expected empty 115 root scan failure, got %+v", emptyCloudDone)
	}
	if _, cnt, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{cloudLib.ID}, Unpaged: true}); err != nil || cnt != 2 {
		t.Fatalf("115 books after empty-root protection = %d (err=%v), want 2", cnt, err)
	}
	guard.AssertZeroHits(t, "stage-2-empty-root-protection")

	// =========================================================================
	// Stage 3: Union library creation & RefreshUnionLibrary across all 3 layers
	// =========================================================================
	unionLib, _, err := store.CreateUnionLibrary(ctx, "三源联合测试库", true, []string{localLib.ID, davLib.ID, cloudLib.ID})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	unionStats, err := store.RefreshUnionLibrary(ctx, unionLib.ID)
	if err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}
	// Union collapses the 3 replicas of "星尘航海录" + 3 unique series -> 4 distinct series.
	if unionStats.SeriesCount != 4 || unionStats.BooksCount < 5 {
		t.Fatalf("unexpected union refresh stats: %+v", unionStats)
	}
	guard.AssertZeroHits(t, "stage-3-union-refresh")

	// =========================================================================
	// Stage 4: Offline Bangumi + Extmeta Sidecar batch scrape
	// =========================================================================
	bgmRun, err := bgmSvc.StartBatchWithMode(ctx, unionLib.ID, bangumi.ScrapeModeForce)
	if err != nil {
		t.Fatalf("bangumi StartBatchWithMode: %v", err)
	}
	bgmDone := waitBangumiBatchDone(t, ctx, bgmSvc, bgmRun.ID)
	if bgmDone.Status != "success" || bgmDone.MatchedCount == 0 {
		t.Fatalf("expected bangumi offline batch match > 0, got %+v", bgmDone)
	}

	if _, err := extMgr.SetLibrarySources(ctx, unionLib.ID, []string{extSrc.ID}); err != nil {
		t.Fatalf("SetLibrarySources: %v", err)
	}
	extRun, err := extMgr.StartMultiScrape(ctx, unionLib.ID, bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatalf("extmeta StartMultiScrape: %v", err)
	}
	extDone := waitExtmetaScrapeDone(t, ctx, extMgr, extRun.ID)
	if extDone.Status != "success" || extDone.Matched == 0 {
		t.Fatalf("expected extmeta offline batch match > 0, got %+v", extDone)
	}
	guard.AssertZeroHits(t, "stage-4-offline-bangumi-and-extmeta-scrape")

	// =========================================================================
	// Stage 5: Bookshelf grouped pagination, multi-version detail, OPDS & defer=1 covers
	// =========================================================================
	handler := srv.Handler()

	// 5a. Bookshelf grouped pagination & Komga series list.
	for _, ep := range []string{
		"/api/v1/series?page=0&size=20",
		"/admin/api/bookshelf/series?page=0&size=20&group=1",
	} {
		rec := doAuthGET(t, handler, ep)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ep, rec.Code, rec.Body.String())
		}
	}

	// Pick the multi-source union series ("星尘航海录") and its books.
	unionSeriesList, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(unionSeriesList) == 0 {
		t.Fatalf("SeriesPage(union): len=%d err=%v", len(unionSeriesList), err)
	}
	var starUnionSeries database.Series
	for _, s := range unionSeriesList {
		if s.Name == "星尘航海录" {
			starUnionSeries = s
			break
		}
	}
	if starUnionSeries.ID == "" {
		t.Fatalf("union series 星尘航海录 not found in %+v", unionSeriesList)
	}
	unionBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: starUnionSeries.ID, Unpaged: true})
	if err != nil || len(unionBooks) == 0 {
		t.Fatalf("unionBooks for 星尘航海录: len=%d err=%v", len(unionBooks), err)
	}

	// 5b. Series detail (Komga + rich admin detail).
	for _, ep := range []string{
		"/api/v1/series/" + starUnionSeries.PublicID(),
		"/api/v1/series/" + starUnionSeries.PublicID() + "/books?page=0&size=20",
		"/admin/api/series/" + starUnionSeries.PublicID() + "/detail?booksLimit=60",
	} {
		rec := doAuthGET(t, handler, ep)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ep, rec.Code, rec.Body.String())
		}
	}

	// 5c. OPDS v1.2 feeds (both Komga & Suwayomi entrypoints).
	for _, ep := range []string{
		"/opds/v1.2/catalog",
		"/opds/v1.2/libraries/" + unionLib.PublicID(),
		"/opds/v1.2/series/" + starUnionSeries.PublicID(),
		"/api/opds/v1.2/",
		"/api/opds/v1.2/library/series",
	} {
		rec := doAuthGET(t, handler, ep)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ep, rec.Code, rec.Body.String())
		}
	}

	// 5d. Cold cover requests with defer=1 & placeholder=1.
	for _, ep := range []string{
		"/api/v1/series/" + starUnionSeries.PublicID() + "/thumbnail?u=admin&defer=1&placeholder=1",
		"/api/v1/books/" + unionBooks[0].PublicID() + "/thumbnail?u=admin&defer=1&placeholder=1",
	} {
		rec := doAuthGET(t, handler, ep)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
			t.Fatalf("GET %s status=%d ct=%q", ep, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	// Verify zero zip_indexes rows exist and zero trap hits across ALL 5 stages!
	var idxCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&idxCount); err != nil {
		t.Fatalf("count zip_indexes: %v", err)
	}
	if idxCount != 0 {
		t.Fatalf("expected 0 zip_indexes after 5 cold stages, got %d", idxCount)
	}
	guard.AssertZeroHits(t, "stage-5-http-shelf-detail-opds-cold-cover")

	// =========================================================================
	// Positive Self-Proof (Anti-No-Op):
	// 1) Prove armed trap actually catches & blocks live data-path reads.
	// 2) Disarm trap and prove reading page 1 succeeds across all 4 sources.
	// =========================================================================
	lookupPhysicalBook := func(libID, fileID string) database.Book {
		t.Helper()
		var bid string
		if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? AND file_id=?`, libID, fileID).Scan(&bid); err != nil {
			t.Fatalf("lookup book (%s, %s): %v", libID, fileID, err)
		}
		b, err := store.BookByIDAny(ctx, bid)
		if err != nil {
			t.Fatalf("BookByIDAny(%s): %v", bid, err)
		}
		return b
	}

	localBook := lookupPhysicalBook(localLib.ID, "星尘航海录/Vol.01.cbz")
	davBookTrapProbe := lookupPhysicalBook(davLib.ID, "青空工坊纪事/Vol.01.cbz")
	davBookRead := lookupPhysicalBook(davLib.ID, "星尘航海录/Vol.01.cbz")
	cloudBookTrapProbe := lookupPhysicalBook(cloudLib.ID, "f-obs-1")
	cloudBookRead := lookupPhysicalBook(cloudLib.ID, "f-star-1")

	// Armed probes MUST trigger the physical traps!
	if _, err := archSvc.ReadPage(ctx, davBookTrapProbe, 1); err == nil {
		t.Fatal("armed WebDAV trap failed to block archive ReadPage")
	}
	if guard.ArmedHits() < 1 {
		t.Fatalf("expected ArmedHits >= 1 after armed WebDAV ReadPage, got %d", guard.ArmedHits())
	}
	davArmedHits := guard.ArmedHits()

	if _, err := archSvc.ReadPage(ctx, cloudBookTrapProbe, 1); err == nil {
		t.Fatal("armed 115 trap failed to block archive ReadPage")
	}
	if guard.ArmedHits() <= davArmedHits {
		t.Fatalf("expected ArmedHits to increase after armed 115 ReadPage (before=%d after=%d)", davArmedHits, guard.ArmedHits())
	}

	cloudArmedHits := guard.ArmedHits()
	if _, err := archSvc.ReadPage(ctx, localBook, 1); err == nil {
		t.Fatal("armed localfs OpenBook trap failed to block archive ReadPage")
	}
	if guard.ArmedHits() <= cloudArmedHits || guard.HitsFor(unpacktrap.SourceLocalDisk) == 0 {
		t.Fatalf("expected armed localfs ReadPage to hit localfs.OpenBook trap (armedHits before=%d after=%d localHits=%d)",
			cloudArmedHits, guard.ArmedHits(), guard.HitsFor(unpacktrap.SourceLocalDisk))
	}
	var sawLocalStack bool
	for _, v := range guard.Violations() {
		if v.Source == unpacktrap.SourceLocalDisk && v.Op == "localfs.OpenBook" && strings.Contains(v.Stack, "OpenBook") {
			sawLocalStack = true
			break
		}
	}
	if !sawLocalStack {
		t.Fatalf("expected localfs.OpenBook violation with full Go call stack, got %+v", guard.Violations())
	}

	// Disarm trap and verify genuine page-1 reads succeed across all 4 sources!
	guard.Disarm()
	guard.Reset()
	localTrap.SyncPermissions()

	// Read page 1 from physical local, WebDAV, 115, and union books.
	for _, tc := range []struct {
		name string
		book database.Book
	}{
		{"localfs", localBook},
		{"webdav", davBookRead},
		{"oneonefive", cloudBookRead},
		{"union", unionBooks[0]},
	} {
		page, err := archSvc.ReadPage(ctx, tc.book, 1)
		if err != nil {
			t.Fatalf("disarmed ReadPage(%s, %s): %v", tc.name, tc.book.Name, err)
		}
		if !bytes.HasPrefix(page.Data, []byte("\x89PNG\r\n\x1a\n")) {
			t.Fatalf("disarmed ReadPage(%s) returned non-PNG (%d bytes)", tc.name, len(page.Data))
		}
	}

	// Confirm HTTP page endpoint also returns 200 PNG on union book.
	pageRec := doAuthGET(t, handler, "/api/v1/books/"+unionBooks[0].PublicID()+"/pages/1?u=admin")
	if pageRec.Code != http.StatusOK || !bytes.HasPrefix(pageRec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("GET union page 1 status=%d len=%d", pageRec.Code, pageRec.Body.Len())
	}

	// Confirm localfs, WebDAV & 115 traps actually saw live disarmed traffic (anti-no-op proof).
	if guard.HitsFor(unpacktrap.SourceLocalDisk) == 0 {
		t.Fatalf("expected disarmed localfs read to hit localfs.OpenBook trap, hits=%d", guard.Hits())
	}
	if guard.HitsFor("/comics/星尘航海录/Vol.01.cbz") == 0 {
		t.Fatalf("expected disarmed WebDAV read to hit trapped path, hits=%d", guard.Hits())
	}
	if guard.HitsFor("115:downurl:pc-star-1") == 0 || guard.HitsFor("/download/f-star-1") == 0 {
		t.Fatalf("expected disarmed 115 read to hit trapped DownURL and download path (downurl=%d range=%d)",
			guard.HitsFor("115:downurl:pc-star-1"), guard.HitsFor("/download/f-star-1"))
	}
	guard.AssertZeroViolations(t, "disarmed-reads")

	// Sanity check: confirm union detail JSON exposes valid series data after reads.
	detailRec := doAuthGET(t, handler, "/admin/api/series/"+starUnionSeries.PublicID()+"/detail?booksLimit=60")
	var detailBody map[string]any
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailBody); err != nil || detailBody["series"] == nil {
		t.Fatalf("unexpected series detail JSON: status=%d err=%v", detailRec.Code, err)
	}
}

func TestZeroUnpackLocalDocumentBackendTrap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX duplicated fd DocumentBackend trap runs on unix platforms")
	}
	ctx := t.Context()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(dir, "saf.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	guard := unpacktrap.New()
	backingDir := filepath.Join(dir, "saf-backing")
	// Keep files 0644 on disk; the DocumentBackend.Open() hook itself is the physical trap.
	guard.Disarm()
	localTrap := unpacktrap.NewLocalDiskTrap(t, guard, backingDir)
	localTrap.WriteArchive("星尘航海录/Vol.01.cbz", buildZeroUnpackCBZ(t, 30, 90, 180))
	guard.Arm()

	localfs.SetDocumentBackend(localTrap.DocumentBackend())
	t.Cleanup(func() { localfs.SetDocumentBackend(nil) })

	const safRoot = "content://test.unpacktrap.invalid/tree/comics"
	safLib := database.Library{
		ID:           id.Library("local:" + safRoot),
		Name:         "SAF测试书库",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:" + safRoot,
		RootPath:     safRoot,
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, safLib); err != nil {
		t.Fatalf("UpsertLibrary(saf): %v", err)
	}

	scanMgr := scanner.NewWithWebDAV(store, nil, webdav.NewManager(), logger)
	t.Cleanup(scanMgr.Close)
	run, err := scanMgr.StartLibrary(ctx, safLib.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(saf): %v", err)
	}
	done := waitScanRunDone(t, ctx, scanMgr, run.ID)
	if done.Status != "success" {
		t.Fatalf("SAF scan failed: %+v", done)
	}
	guard.AssertZeroHits(t, "localfs-saf-scan")

	books, total, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{safLib.ID}, Unpaged: true})
	if err != nil || total != 1 || len(books) != 1 {
		t.Fatalf("expected 1 SAF book, got total=%d err=%v", total, err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	archSvc := archive.NewServiceWithWebDAV(store, nil, webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	// Armed OpenBook must fail and record exact Go stack via DocumentBackend.Open.
	if _, err := archSvc.ReadPage(ctx, books[0], 1); err == nil {
		t.Fatal("armed DocumentBackend trap failed to block ReadPage")
	}
	violations := guard.Violations()
	if len(violations) != 1 || !strings.Contains(violations[0].Stack, "OpenBook") {
		t.Fatalf("expected 1 violation with localfs.OpenBook stack, got %d", len(violations))
	}

	// Disarm and prove real page-1 read succeeds through DocumentBackend.Open.
	guard.Disarm()
	guard.Reset()
	page, err := archSvc.ReadPage(ctx, books[0], 1)
	if err != nil {
		t.Fatalf("disarmed SAF ReadPage: %v", err)
	}
	if !bytes.HasPrefix(page.Data, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("disarmed SAF ReadPage returned non-PNG (%d bytes)", len(page.Data))
	}
	if guard.Hits() == 0 {
		t.Fatal("expected disarmed SAF ReadPage to register hit through DocumentBackend.Open")
	}
}
