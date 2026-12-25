package scanner_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/text/unicode/norm"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/unpacktrap"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func TestZeroUnpackFiveSourcesAndCryptMatrixContract(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(dir, "five-sources.db"))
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

	// Fictional all-ages Japanese series title with dakuten/handakuten to verify NFD -> NFC
	// convergence across encrypted Google Drive (macOS NFD) and unencrypted localfs (NFC).
	nfcTitle := norm.NFC.String("ぱぴぷぺぽ星海録")
	nfdTitle := norm.NFD.String("ぱぴぷぺぽ星海録")
	if nfcTitle == nfdTitle {
		t.Fatalf("test invariant broken: expected NFD != NFC for %q", nfcTitle)
	}

	plainLocalCBZ := buildZeroUnpackCBZ(t, 45, 110, 210)
	cryptLocalCBZ := buildZeroUnpackCBZ(t, 65, 145, 195)
	cryptWebDAVCBZ := buildZeroUnpackCBZ(t, 120, 95, 185)
	crypt115CBZ := buildZeroUnpackCBZ(t, 150, 80, 120)
	cryptGDriveCBZ := buildZeroUnpackCBZ(t, 85, 165, 115)

	// OpenList-style password (___Obfuscated___ prefix + base64 filename encoding).
	obsOpenListPW, err := obscure.Obscure("openlist-crypt-secret")
	if err != nil {
		t.Fatalf("obscure: %v", err)
	}
	openListCfgInput := cryptwrap.Config{
		Enabled:                 true,
		Password:                cryptwrap.OpenListObfuscatedPrefix + obsOpenListPW,
		Password2:               "openlist-salt-2026",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase64,
		EncryptedSuffix:         ".bin",
	}
	// Standard rclone base32 config.
	rcloneBase32Input := cryptwrap.Config{
		Enabled:                 true,
		Password:                "rclone-base32-secret",
		Password2:               "rclone-base32-salt",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase32,
		EncryptedSuffix:         ".bin",
	}

	// 1. Unencrypted LocalFS (NFC)
	localPlainTrap := unpacktrap.NewLocalDiskTrap(t, guard, filepath.Join(dir, "local-plain"))
	localPlainTrap.WriteArchive(nfcTitle+"/Vol.01.cbz", plainLocalCBZ)

	// 2. Encrypted LocalFS (OpenList base64 + ___Obfuscated___)
	encLocalFiles, openListNormCfg := unpacktrap.EncryptFixtureTreeWithRcloneCrypt(t, openListCfgInput, false, map[string][]byte{
		"微风植物志/Vol.01.cbz": cryptLocalCBZ,
	})
	localCryptTrap := unpacktrap.NewLocalDiskTrap(t, guard, filepath.Join(dir, "local-crypt"))
	for encRel, data := range encLocalFiles {
		localCryptTrap.WriteArchive(encRel, data)
	}

	// 3. Encrypted WebDAV (base32) with rawSize=0 virtual cold mount on PROPFIND!
	encDAVFiles, base32NormCfg := unpacktrap.EncryptFixtureTreeWithRcloneCrypt(t, rcloneBase32Input, false, map[string][]byte{
		"青空工坊纪事/Vol.01.cbz": cryptWebDAVCBZ,
	})
	var encDAVZeroRel string
	for rel := range encDAVFiles {
		encDAVZeroRel = rel
	}
	davTrap := unpacktrap.NewWebDAVServer(t, guard, "/encdav", encDAVFiles)
	davTrap.SetZeroSizePaths(encDAVZeroRel)

	// 4. Encrypted 115 (OpenList base64 + ___Obfuscated___)
	enc115Files, _ := unpacktrap.EncryptFixtureTreeWithRcloneCrypt(t, openListCfgInput, false, map[string][]byte{
		"云端天文台/Vol.01.cbz": crypt115CBZ,
	})
	var enc115DirName, enc115FileName string
	var enc115Bytes []byte
	for rel, data := range enc115Files {
		enc115DirName = path.Dir(rel)
		enc115FileName = path.Base(rel)
		enc115Bytes = data
	}
	mock115 := unpacktrap.NewOneOneFiveMock(t, guard, "115-enc-root", "115EncRoot")
	mock115.AddDir("115-enc-root", "cid-enc-1", enc115DirName)
	mock115.AddFile("cid-enc-1", "f-enc-1", "pc-enc-1", enc115FileName, "SHA1ENC1", enc115Bytes)
	client115 := mock115.NewClient(t, store, logger)

	// 5. Encrypted Google Drive (base32, NFD directory name + shortcut + native GDoc skipped)
	encGDFiles, _ := unpacktrap.EncryptFixtureTreeWithRcloneCrypt(t, rcloneBase32Input, false, map[string][]byte{
		nfdTitle + "/Vol.01.cbz": cryptGDriveCBZ,
	})
	var gdFixtures []unpacktrap.GDriveFileFixture
	for encRel, data := range encGDFiles {
		gdFixtures = append(gdFixtures, unpacktrap.GDriveFileFixture{
			RelPath:     encRel,
			FileID:      "gd-real-target-1",
			ResourceKey: "rk-five-source-1",
			AsShortcut:  true,
			Data:        data,
		})
	}
	gdMock := unpacktrap.NewGDriveMock(t, guard, gdFixtures, true)
	gdMgr := gdrive.NewManager(store, gdMock.ManagerOption())
	t.Cleanup(gdMgr.Close)

	// Configure accounts & libraries.
	wdAcct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "EncDAV", BaseURL: davTrap.URL(), RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	gdAcct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			Name:          "EncGDrive",
			AuthMode:      database.GDriveAuthModeTokenJSON,
			RatePerSecond: 100,
		},
		TokenJSON: `{"access_token":"mock-gd-access-token","token_type":"Bearer","refresh_token":"mock-ref","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount: %v", err)
	}

	saveCrypt := func(libID string, cfg cryptwrap.Config) {
		t.Helper()
		if err := store.UpdateLibraryCryptSecret(ctx, libID, database.LibraryCryptSecret{
			Enabled:                 cfg.Enabled,
			Password:                cfg.Password,
			Password2:               cfg.Password2,
			FilenameEncryption:      cfg.FilenameEncryption,
			DirectoryNameEncryption: cfg.DirectoryNameEncryption,
			FilenameEncoding:        cfg.FilenameEncoding,
			EncryptedSuffix:         cfg.EncryptedSuffix,
		}, false); err != nil {
			t.Fatalf("UpdateLibraryCryptSecret(%s): %v", libID, err)
		}
	}

	libLocalPlain := database.Library{
		ID: id.NewTSID(), Name: "本地明文库", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localPlainTrap.RootDir(), RootPath: localPlainTrap.RootDir(), Enabled: true,
	}
	libLocalCrypt := database.Library{
		ID: id.NewTSID(), Name: "本地加密库", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localCryptTrap.RootDir(), RootPath: localCryptTrap.RootDir(), Enabled: true,
	}
	libWebDAVCrypt := database.Library{
		ID: id.NewTSID(), Name: "WebDAV冷挂载加密库", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: wdAcct.ID, RootCID: "webdav:" + wdAcct.ID + ":" + davTrap.RootPath(), RootPath: davTrap.RootPath(), Enabled: true,
	}
	lib115Crypt := database.Library{
		ID: id.NewTSID(), Name: "115加密库", ProviderType: database.Provider115,
		RootCID: "115-enc-root", Enabled: true,
	}
	libGDriveCrypt := database.Library{
		ID: id.NewTSID(), Name: "GDrive快捷方式加密库", ProviderType: database.ProviderGDrive,
		GDriveAccountID: gdAcct.ID, RootCID: "gdrive:" + gdAcct.ID + ":/", RootPath: "/", Enabled: true,
	}
	for _, lib := range []database.Library{libLocalPlain, libLocalCrypt, libWebDAVCrypt, lib115Crypt, libGDriveCrypt} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.Name, err)
		}
	}
	saveCrypt(libLocalCrypt.ID, openListNormCfg)
	saveCrypt(libWebDAVCrypt.ID, base32NormCfg)
	saveCrypt(lib115Crypt.ID, openListNormCfg)
	saveCrypt(libGDriveCrypt.ID, base32NormCfg)

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	wdMgr := webdav.NewManager()
	t.Cleanup(wdMgr.Close)
	scanMgr := scanner.NewWithWebDAV(store, client115, wdMgr, logger).WithGDrive(gdMgr)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client115, wdMgr, cacheMgr, logger).WithGDrive(gdMgr)
	t.Cleanup(archSvc.Close)

	bgmZip := filepath.Join(dir, "bangumi-fixture.zip")
	buildSyntheticAllAgesBangumiZip(t, bgmZip)
	bgmSvc, err := bangumi.NewServiceDeferred(store, dir, logger)
	if err != nil {
		t.Fatalf("bangumi.NewServiceDeferred: %v", err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	if err := bgmSvc.ImportArchiveZip(ctx, bgmZip, "bangumi-fixture.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("ImportArchiveZip: %v", err)
	}
	extSrc := buildSyntheticAllAgesExtmetaSource(t, ctx, store, dir)
	extMgr, err := extmeta.NewManager(store, bgmSvc, nil, dir, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}
	t.Cleanup(extMgr.Close)

	// Stage 1: Full scan across all 5 physical libraries (mix of plain + base32 + OpenList base64 + rawSize=0 + GDrive shortcut).
	for _, lib := range []database.Library{libLocalPlain, libLocalCrypt, libWebDAVCrypt, lib115Crypt, libGDriveCrypt} {
		run, err := scanMgr.StartLibrary(ctx, lib.ID, "manual")
		if err != nil {
			t.Fatalf("StartLibrary(%s): %v", lib.Name, err)
		}
		done := waitScanRunDone(t, ctx, scanMgr, run.ID)
		if done.Status != "success" || done.BooksSeen != 1 {
			t.Fatalf("scan %s failed: %+v", lib.Name, done)
		}
	}
	// Capture physical books before enrolling into union library (member libraries are hidden from BooksPage).
	localCryptBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{libLocalCrypt.ID}, Unpaged: true})
	if err != nil || len(localCryptBooks) != 1 {
		t.Fatalf("load localCryptBooks: len=%d err=%v", len(localCryptBooks), err)
	}
	cloud115Books, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{lib115Crypt.ID}, Unpaged: true})
	if err != nil || len(cloud115Books) != 1 {
		t.Fatalf("load cloud115Books: len=%d err=%v", len(cloud115Books), err)
	}
	// Verify WebDAV rawSize=0 sample safely ingested with NeedSizeCalibration=true and Size=0 (zero bytes read).
	davBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{libWebDAVCrypt.ID}, Unpaged: true})
	if err != nil || len(davBooks) != 1 {
		t.Fatalf("load davBooks: len=%d err=%v", len(davBooks), err)
	}
	if davBooks[0].Size != 0 || !davBooks[0].NeedSizeCalibration || davBooks[0].Name != "Vol.01.cbz" {
		t.Fatalf("expected rawSize=0 WebDAV book calibrated=false Size=0 Name=Vol.01.cbz, got %+v", davBooks[0])
	}
	// Verify GDrive shortcut was dereferenced to real target fileId and NFD path normalized to NFC.
	gdBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{libGDriveCrypt.ID}, Unpaged: true})
	if err != nil || len(gdBooks) != 1 {
		t.Fatalf("load gdBooks: len=%d err=%v", len(gdBooks), err)
	}
	if gdBooks[0].FileID != "gd-real-target-1" {
		t.Fatalf("expected dereferenced GDrive FileID=gd-real-target-1, got %q", gdBooks[0].FileID)
	}

	// Incremental CommitScopedRefresh on unencrypted localfs must also remain zero-unpack.
	if _, err := store.CommitScopedRefresh(ctx, database.ScopedRefreshRequest{
		LibraryID: libLocalPlain.ID,
		Dirs: []database.ScopedRefreshDir{{
			ParentCID:    nfcTitle,
			DirName:      nfcTitle,
			RelativePath: path.Join(filepath.Base(localPlainTrap.RootDir()), nfcTitle),
			ModifiedAt:   time.Now().UTC(),
			Files: []database.ScopedRefreshFile{{
				FileID:         nfcTitle + "/Vol.01.cbz",
				Name:           "Vol.01.cbz",
				Size:           int64(len(plainLocalCBZ)),
				FileModifiedAt: time.Now().UTC(),
			}},
		}},
	}); err != nil {
		t.Fatalf("CommitScopedRefresh: %v", err)
	}
	guard.AssertZeroHits(t, "stage-1-five-source-scan-and-scoped-refresh")

	// Stage 2: Empty-root wipe protection on GDrive and WebDAV.
	gdMock.SetRootEmpty(true)
	gdEmptyRun, err := scanMgr.StartLibrary(ctx, libGDriveCrypt.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(gdrive empty): %v", err)
	}
	if done := waitScanRunDone(t, ctx, scanMgr, gdEmptyRun.ID); done.Status != "failed" {
		t.Fatalf("expected GDrive empty-root protection failure, got %+v", done)
	}
	gdMock.SetRootEmpty(false)

	davTrap.SetRootEmpty(true)
	davEmptyRun, err := scanMgr.StartLibrary(ctx, libWebDAVCrypt.ID, "manual")
	if err != nil {
		t.Fatalf("StartLibrary(webdav empty): %v", err)
	}
	if done := waitScanRunDone(t, ctx, scanMgr, davEmptyRun.ID); done.Status != "failed" {
		t.Fatalf("expected WebDAV empty-root protection failure, got %+v", done)
	}
	davTrap.SetRootEmpty(false)
	guard.AssertZeroHits(t, "stage-2-empty-root-protection")

	// Stage 3: Mixed Union Library (unencrypted local NFC + encrypted GDrive NFD->NFC + encrypted WebDAV + encrypted local + encrypted 115).
	// NFD-encrypted GDrive series MUST merge with NFC local series into ONE union series!
	unionLib, _, err := store.CreateUnionLibrary(ctx, "五源混合联合库", true, []string{
		libGDriveCrypt.ID, libLocalPlain.ID, libWebDAVCrypt.ID, libLocalCrypt.ID, lib115Crypt.ID,
	})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}
	unionSeries, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 50})
	if err != nil {
		t.Fatalf("SeriesPage union: %v", err)
	}
	// 5 physical books across 4 distinct series (GDrive NFD + Local NFC merged into 1!).
	if len(unionSeries) != 4 {
		t.Fatalf("expected 4 merged union series (NFD GDrive + NFC Local merged into 1), got %d: %+v", len(unionSeries), unionSeries)
	}
	var mergedSeries database.Series
	for _, s := range unionSeries {
		if s.Name == nfcTitle {
			mergedSeries = s
			break
		}
	}
	if mergedSeries.ID == "" {
		t.Fatalf("NFC merged series %q not found in union series", nfcTitle)
	}
	unionBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: mergedSeries.ID, Unpaged: true})
	if err != nil || len(unionBooks) != 1 {
		t.Fatalf("expected 1 merged union book for %q, got %d err=%v", nfcTitle, len(unionBooks), err)
	}
	srcBooks, _, err := store.UnionBookSourceBooks(ctx, unionBooks[0].ID)
	if err != nil || len(srcBooks) != 2 {
		t.Fatalf("expected 2 backing physical sources (GDrive NFD->NFC + Local NFC), got %d err=%v", len(srcBooks), err)
	}
	guard.AssertZeroHits(t, "stage-3-union-nfd-to-nfc-merge")

	// Stage 4: Offline Bangumi + Extmeta Sidecar scraping.
	bgmRun, err := bgmSvc.StartBatchWithMode(ctx, unionLib.ID, bangumi.ScrapeModeForce)
	if err != nil {
		t.Fatalf("StartBatchWithMode bgm: %v", err)
	}
	waitBangumiBatchDone(t, ctx, bgmSvc, bgmRun.ID)

	if _, err := extMgr.SetLibrarySources(ctx, unionLib.ID, []string{extSrc.ID}); err != nil {
		t.Fatalf("SetLibrarySources: %v", err)
	}
	extRun, err := extMgr.StartMultiScrape(ctx, unionLib.ID, bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatalf("StartMultiScrape extmeta: %v", err)
	}
	waitExtmetaScrapeDone(t, ctx, extMgr, extRun.ID)
	guard.AssertZeroHits(t, "stage-4-offline-scrape")

	// Stage 5: Shelf browse + detail + OPDS + Kobo HEAD + cold defer=1 thumbnail.
	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)
	koboSvc, err := kobo.NewService(ctx, filepath.Join(dir, "kobo"), store, archSvc)
	if err != nil {
		t.Fatalf("kobo.NewService: %v", err)
	}
	t.Cleanup(koboSvc.Close)
	srv := httpserver.New(store, client115, scanMgr, cacheMgr, archSvc, thumbSvc, nil, nil, httpserver.RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, bgmSvc).WithGDrive(gdMgr).WithMetadata(extMgr).WithKobo(koboSvc)
	t.Cleanup(srv.Close)
	handler := srv.Handler()

	// Create Kobo device & test HEAD /kobo/{token}/v1/books/{id}/download zero-unpack!
	koboToken := "kobo-zero-unpack-test-token-5sources"
	sum := sha256.Sum256([]byte(koboToken))
	if _, err := store.CreateKoboDevice(ctx, "ZeroUnpackKobo", hex.EncodeToString(sum[:]), "kobo...5src"); err != nil {
		t.Fatalf("CreateKoboDevice: %v", err)
	}

	for _, ep := range []string{
		"/api/v1/series?page=0&size=20",
		"/api/v1/series/" + mergedSeries.PublicID(),
		"/api/v1/books/" + unionBooks[0].PublicID(),
		"/opds/v1.2/catalog",
		"/api/v1/series/" + mergedSeries.PublicID() + "/thumbnail?u=admin&defer=1&placeholder=1",
		"/api/v1/books/" + unionBooks[0].PublicID() + "/thumbnail?u=admin&defer=1&placeholder=1",
	} {
		rec := doAuthGET(t, handler, ep)
		if rec.Code >= 500 {
			t.Fatalf("GET %s returned unexpected %d", ep, rec.Code)
		}
	}
	headReq := httptest.NewRequest(http.MethodHead, "/kobo/"+koboToken+"/v1/books/"+unionBooks[0].PublicID()+"/download", nil)
	headReq.Host = "bookshelf.example.test"
	headReq.RemoteAddr = "127.0.0.1:41234"
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	if headRec.Code >= 500 {
		t.Fatalf("Kobo HEAD returned unexpected %d", headRec.Code)
	}

	guard.AssertZeroHits(t, "stage-5-browse-opds-kobo-head-thumbs")
	var zipIdxCount int64
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&zipIdxCount); err != nil {
		t.Fatalf("count zip_indexes: %v", err)
	}
	if zipIdxCount != 0 {
		t.Fatalf("expected 0 zip_indexes rows during cold stages, got %d", zipIdxCount)
	}

	// Armed trap self-proof: explicit ReadPage on GDrive and encrypted WebDAV MUST be blocked!
	if _, err := archSvc.ReadPage(ctx, gdBooks[0], 1); err == nil {
		t.Fatal("armed trap failed to block GDrive ReadPage")
	}
	if _, err := archSvc.ReadPage(ctx, davBooks[0], 1); err == nil {
		t.Fatal("armed trap failed to block encrypted WebDAV ReadPage")
	}
	if guard.HitsFor(unpacktrap.SourceGDrive) == 0 || guard.HitsFor(unpacktrap.SourceWebDAV) == 0 {
		t.Fatalf("expected armed hits on gdrive and webdav, got gdrive=%d webdav=%d",
			guard.HitsFor(unpacktrap.SourceGDrive), guard.HitsFor(unpacktrap.SourceWebDAV))
	}

	// Disarm traps and verify real page-1 PNG decryption across ALL 5 sources + rawSize=0 calibration!
	guard.Disarm()
	guard.Reset()
	localPlainTrap.SyncPermissions()
	localCryptTrap.SyncPermissions()

	for _, tc := range []struct {
		label string
		book  database.Book
	}{
		{"crypt-localfs-openlist-base64", localCryptBooks[0]},
		{"crypt-webdav-rawsize0-calibrate", davBooks[0]},
		{"crypt-115-openlist-base64", cloud115Books[0]},
		{"crypt-gdrive-shortcut-base32", gdBooks[0]},
		{"union-mixed-5-sources", unionBooks[0]},
	} {
		page, err := archSvc.ReadPage(ctx, tc.book, 1)
		if err != nil {
			t.Fatalf("disarmed ReadPage(%s): %v", tc.label, err)
		}
		if !bytes.HasPrefix(page.Data, []byte("\x89PNG\r\n\x1a\n")) {
			t.Fatalf("disarmed ReadPage(%s) returned non-PNG (%d bytes)", tc.label, len(page.Data))
		}
	}

	// Verify WebDAV rawSize=0 book is now calibrated in SQLite!
	calDavBook, err := store.BookByIDAny(ctx, davBooks[0].ID)
	if err != nil {
		t.Fatalf("BookByIDIncludeHidden(dav): %v", err)
	}
	if calDavBook.Size != int64(len(cryptWebDAVCBZ)) || calDavBook.RawSize <= cryptwrap.RcloneCryptHeaderBytes || calDavBook.NeedSizeCalibration {
		t.Fatalf("expected calibrated WebDAV book Size=%d RawSize>32 NeedCal=false, got %+v", len(cryptWebDAVCBZ), calDavBook)
	}

	// Verify ciphertext-only disk cache invariant: Range disk cache MUST contain ciphertext blocks
	// and MUST NOT contain plaintext PNG or ZIP magic headers!
	rangeCacheDir := filepath.Join(dir, "cache", "range")
	var cachedFiles int
	pngMagic := []byte("\x89PNG\r\n\x1a\n")
	zipMagic := []byte("PK\x03\x04")
	if err := filepath.WalkDir(rangeCacheDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if len(raw) == 0 {
			return nil
		}
		cachedFiles++
		if bytes.Contains(raw, pngMagic) || bytes.Contains(raw, zipMagic) {
			t.Fatalf("PLAINTEXT LEAK IN RANGE DISK CACHE %s: contains PNG or ZIP magic!", p)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk range cache: %v", err)
	}
	if cachedFiles == 0 {
		t.Fatalf("expected cached ciphertext range blocks in %s, found 0", rangeCacheDir)
	}
	if guard.HitsFor(unpacktrap.SourceGDrive) == 0 {
		t.Fatalf("expected disarmed GDrive traffic to hit trap")
	}
	guard.AssertZeroViolations(t, "disarmed-five-source-crypt-reads")
}
