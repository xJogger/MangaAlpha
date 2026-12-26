package app

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

type fdSnapshot struct {
	total         int
	allFDs        []string
	archiveFDs    []string
	danglingFDs   []string
	inotifyFDs    int
	tempDirAnyFDs []string
}

func snapshotProcFDs(t *testing.T, watchRoot string, archivePaths []string) fdSnapshot {
	t.Helper()
	runtime.GC()
	runtime.Gosched()
	time.Sleep(25 * time.Millisecond)
	runtime.GC()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	var snap fdSnapshot
	for _, ent := range entries {
		link, lErr := os.Readlink(filepath.Join("/proc/self/fd", ent.Name()))
		if lErr != nil {
			// Skip the directory FD opened by os.ReadDir itself (closed right after ReadDir).
			continue
		}
		if link == "/proc/self/fd" {
			continue
		}
		snap.total++
		snap.allFDs = append(snap.allFDs, ent.Name()+"->"+link)
		if strings.Contains(link, "anon_inode:inotify") {
			snap.inotifyFDs++
		}
		for _, archPath := range archivePaths {
			if archPath != "" && strings.HasPrefix(link, archPath) {
				snap.archiveFDs = append(snap.archiveFDs, link)
			}
		}
		if watchRoot != "" && strings.Contains(link, watchRoot) {
			snap.tempDirAnyFDs = append(snap.tempDirAnyFDs, link)
			if strings.Contains(link, "(deleted)") ||
				strings.Contains(link, ".sync-") ||
				strings.Contains(link, ".staging") {
				snap.danglingFDs = append(snap.danglingFDs, link)
			}
		}
	}
	return snap
}

func makeThreePageTestCBZ(t *testing.T) ([]byte, [][]byte) {
	t.Helper()
	colors := []color.RGBA{
		{R: 200, G: 40, B: 40, A: 255},
		{R: 40, G: 200, B: 40, A: 255},
		{R: 40, G: 40, B: 200, A: 255},
	}
	var (
		buf   bytes.Buffer
		pages = make([][]byte, 0, len(colors))
	)
	zw := zip.NewWriter(&buf)
	for i, c := range colors {
		img := image.NewRGBA(image.Rect(0, 0, 32, 32))
		for y := range 32 {
			for x := range 32 {
				img.SetRGBA(x, y, c)
			}
		}
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img); err != nil {
			t.Fatalf("png.Encode: %v", err)
		}
		w, err := zw.Create(fmt.Sprintf("%03d.png", i+1))
		if err != nil {
			t.Fatalf("zip.Create: %v", err)
		}
		if _, err := w.Write(pngBuf.Bytes()); err != nil {
			t.Fatalf("zip.Write: %v", err)
		}
		pages = append(pages, pngBuf.Bytes())
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	return buf.Bytes(), pages
}

func createMinimalGalleryUpstreamSQLite(t *testing.T, dbPath string, posted int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open gallery sqlite: %v", err)
	}
	defer db.Close()
	schema := `
CREATE TABLE IF NOT EXISTS gallery (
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
);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("init gallery schema: %v", err)
	}
	if _, err := db.Exec(`
INSERT OR REPLACE INTO gallery(gid, token, title, title_jpn, category, thumb, posted, filecount, filesize)
VALUES
  (1001, 'tok1001', 'ZeroSlope Probe Manga', 'ゼロスロープ検証', 'Non-H', 'https://covers.example.invalid/1001.jpg', ?, 24, 1024000),
  (1002, 'tok1002', 'Sidecar Reload Check', 'サイドカー再読込', 'Non-H', 'https://covers.example.invalid/1002.jpg', ?, 18, 820000)`,
		posted, posted+1); err != nil {
		t.Fatalf("seed gallery rows: %v", err)
	}
}

func waitForExtmetaSyncSuccess(t *testing.T, mgr *extmeta.Manager, runID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, run := range mgr.Syncs() {
			if run.ID == runID {
				switch run.Status {
				case "success":
					return
				case "failed", "canceled":
					t.Fatalf("extmeta sync run %s ended with status=%s err=%s", runID, run.Status, run.Error)
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for extmeta sync run %s", runID)
}

func TestResourceFDZeroSlopeAcross20Cycles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("FD zero-slope probe requires Linux /proc/self/fd")
	}

	ctx := context.Background()
	testRoot := t.TempDir()
	dataDir := filepath.Join(testRoot, "data")
	plainRoot := filepath.Join(testRoot, "plain-lib")
	cryptRoot := filepath.Join(testRoot, "crypt-lib")
	watchRoot := filepath.Join(testRoot, "watch-lib")
	upstreamDB := filepath.Join(testRoot, "gallery_upstream.sqlite")

	for _, dir := range []string{
		filepath.Join(plainRoot, "PlainSeries"),
		cryptRoot,
		filepath.Join(watchRoot, "WatchedSeries"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	plainCBZ, pages := makeThreePageTestCBZ(t)
	plainArchivePath := filepath.Join(plainRoot, "PlainSeries", "Vol01.cbz")
	if err := os.WriteFile(plainArchivePath, plainCBZ, 0o600); err != nil {
		t.Fatalf("write plain CBZ: %v", err)
	}

	cryptCfg, err := cryptwrap.ValidateAndNormalizeConfig(cryptwrap.Config{
		Enabled:                 true,
		Password:                "zero-slope-pass",
		Password2:               "zero-slope-salt",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase64,
		EncryptedSuffix:         ".bin",
	}, false)
	if err != nil {
		t.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	dec, err := cryptwrap.NewDecorator(cryptCfg)
	if err != nil {
		t.Fatalf("NewDecorator: %v", err)
	}
	rc, err := dec.Cipher().EncryptData(bytes.NewReader(plainCBZ))
	if err != nil {
		t.Fatalf("EncryptData: %v", err)
	}
	cryptBytes, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll encrypted CBZ: %v", err)
	}
	encRelPath := dec.Cipher().EncryptFileName("CryptSeries/Vol01.cbz")
	cryptArchivePath := filepath.Join(cryptRoot, filepath.FromSlash(encRelPath))
	if err := os.MkdirAll(filepath.Dir(cryptArchivePath), 0o700); err != nil {
		t.Fatalf("mkdir crypt dir: %v", err)
	}
	if err := os.WriteFile(cryptArchivePath, cryptBytes, 0o600); err != nil {
		t.Fatalf("write crypt CBZ: %v", err)
	}

	createMinimalGalleryUpstreamSQLite(t, upstreamDB, 1700000000)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(ctx, Options{
		Host:                 "127.0.0.1",
		Port:                 0,
		DataDir:              dataDir,
		Logger:               logger,
		InitialAdminUsername: "fdadmin",
		InitialAdminPassword: "FDProbePassword123!",
		StartupStagger: &StartupStagger{
			WarmShelfDelay:          time.Hour,
			FTSStartDelay:           time.Hour,
			GalleryMaintenanceDelay: time.Hour,
			BangumiAutoUpgradeDelay: time.Hour,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	// Stop updater.backgroundLoop() immediately so its 15s startup auto-check never dials
	// external malpha.cc/GitHub mid-probe and introduces an unrelated keep-alive TCP socket FD
	// when the 22-cycle run straddles t=15s under parallel `go test ./...` load.
	a.updater.Close()
	closedApp := false
	t.Cleanup(func() {
		if !closedApp {
			_ = a.Close()
		}
	})

	// Seed plain local library, crypt local library, and watched local library.
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "fd-plain-lib", Name: "PlainLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + plainRoot, RootPath: plainRoot, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary plain: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "fd-crypt-lib", Name: "CryptLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + cryptRoot, RootPath: cryptRoot, Enabled: true, CryptEnabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary crypt: %v", err)
	}
	if err := a.store.UpdateLibraryCryptSecret(ctx, "fd-crypt-lib", database.LibraryCryptSecret{
		Enabled:                 cryptCfg.Enabled,
		Password:                cryptCfg.Password,
		Password2:               cryptCfg.Password2,
		FilenameEncryption:      cryptCfg.FilenameEncryption,
		DirectoryNameEncryption: cryptCfg.DirectoryNameEncryption,
		FilenameEncoding:        cryptCfg.FilenameEncoding,
		EncryptedSuffix:         cryptCfg.EncryptedSuffix,
	}, true); err != nil {
		t.Fatalf("UpdateLibraryCryptSecret: %v", err)
	}
	if err := a.store.UpsertLibrary(ctx, database.Library{
		ID: "fd-watch-lib", Name: "WatchLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + watchRoot, RootPath: watchRoot, Enabled: true, WatchEnabled: false,
	}); err != nil {
		t.Fatalf("UpsertLibrary watch: %v", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('fd-s-plain','fd-plain-lib','PlainSeries','PlainSeries','PlainLib/PlainSeries',1,?,?,'scan'),
  ('fd-s-crypt','fd-crypt-lib','CryptSeries','CryptSeries','CryptLib/CryptSeries',1,?,?,'scan')`,
		nowStr, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("insert series: %v", err)
	}
	if _, err := a.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('fd-b-plain','fd-s-plain','fd-plain-lib','PlainSeries/Vol01.cbz','PlainSeries','Vol01.cbz',?,0,'',1,?,?,'scan'),
  ('fd-b-crypt','fd-s-crypt','fd-crypt-lib',?,'CryptSeries','Vol01.cbz',?,?,'',1,?,?,'scan')`,
		len(plainCBZ), nowStr, nowStr, encRelPath, len(plainCBZ), len(cryptBytes), nowStr, nowStr); err != nil {
		t.Fatalf("insert books: %v", err)
	}

	plainBook, err := a.store.BookByID(ctx, "fd-b-plain")
	if err != nil {
		t.Fatalf("BookByID plain: %v", err)
	}
	cryptBook, err := a.store.BookByID(ctx, "fd-b-crypt")
	if err != nil {
		t.Fatalf("BookByID crypt: %v", err)
	}

	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	src, err := a.metadata.AddCustomSource(adminCtx, database.MetadataSource{
		Kind:           extmeta.KindOfflineSQLite,
		SchemaType:     extmeta.SchemaGalleryV1,
		Name:           "FDProbeGallery",
		LocalPath:      upstreamDB,
		TagDisplayMode: string(extmeta.ModeRaw),
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("AddCustomSource: %v", err)
	}

	archivePaths := []string{plainArchivePath, cryptArchivePath}
	const (
		warmupRounds = 2
		probeRounds  = 20
		totalRounds  = warmupRounds + probeRounds
	)

	runCycle := func(round int) {
		// Clear page cache and archive index so every cycle opens real OS file descriptors.
		if err := a.cache.Clear(ctx, cache.TypePage); err != nil {
			t.Fatalf("round %d clear page cache: %v", round, err)
		}
		if _, err := a.store.DB().ExecContext(ctx, `DELETE FROM zip_indexes WHERE book_id IN ('fd-b-plain','fd-b-crypt')`); err != nil {
			t.Fatalf("round %d clear zip_indexes: %v", round, err)
		}

		// 1 & 2. Plaintext CBZ and Rclone Crypt CBZ: read pages 1 & 2, then cancel page 3 mid-read + partial stream open/close.
		for _, book := range []database.Book{plainBook, cryptBook} {
			p1, err := a.archive.ReadPage(archive.WithoutComicInfoCaching(ctx), book, 1)
			if err != nil || !bytes.Equal(p1.Data, pages[0]) {
				t.Fatalf("round %d book %s page 1: err=%v", round, book.ID, err)
			}
			p2, err := a.archive.ReadPage(archive.WithoutComicInfoCaching(ctx), book, 2)
			if err != nil || !bytes.Equal(p2.Data, pages[1]) {
				t.Fatalf("round %d book %s page 2: err=%v", round, book.ID, err)
			}
			// Page 3 cancel path: trigger cancel() at the exact moment localfs.OpenBook
			// opens the archive *os.File (returning nil so os.Open acquires a real FD that
			// mid-read cancellation must 100% release).
			cancelCtx, cancel := context.WithCancel(archive.WithoutComicInfoCaching(ctx))
			var page3Opened atomic.Int32
			restoreObs := localfs.SetOpenBookObserverForTest(func(_, relPath string) error {
				if relPath == book.FileID {
					page3Opened.Add(1)
					cancel()
				}
				return nil
			})
			_, p3Err := a.archive.ReadPage(cancelCtx, book, 3)
			restoreObs()
			cancel()
			if page3Opened.Load() == 0 {
				t.Fatalf("round %d book %s page 3 cancel did not observe localfs.OpenBook", round, book.ID)
			}
			if !errors.Is(p3Err, context.Canceled) {
				t.Fatalf("round %d book %s canceled page 3: got err=%v, want context.Canceled", round, book.ID, p3Err)
			}
			// Exercise OpenBookStream partial read + explicit close on both plaintext and crypt readers.
			rs, _, _, closer, err := a.archive.OpenBookStream(ctx, book)
			if err != nil {
				t.Fatalf("round %d book %s OpenBookStream: %v", round, book.ID, err)
			}
			var hdr [16]byte
			_, _ = io.ReadFull(rs, hdr[:])
			if err := closer.Close(); err != nil {
				t.Fatalf("round %d book %s stream Close: %v", round, book.ID, err)
			}
		}

		// 3. extmeta immutable=1 sidecar hot reload (unloadSource -> atomic rename -> loadSource).
		createMinimalGalleryUpstreamSQLite(t, upstreamDB, 1700000000+int64(round))
		run, err := a.metadata.StartSourceSync(adminCtx, src.ID, true)
		if err != nil {
			t.Fatalf("round %d StartSourceSync: %v", round, err)
		}
		waitForExtmetaSyncSuccess(t, a.metadata, run.ID)
		if _, err := a.metadata.SearchCandidates(adminCtx, "fd-s-plain", src.ID, "ZeroSlope"); err != nil {
			t.Fatalf("round %d SearchCandidates: %v", round, err)
		}

		// 4. fswatch local directory watch start/stop cycle.
		if err := a.store.SetLibraryWatchEnabled(ctx, "fd-watch-lib", true); err != nil {
			t.Fatalf("round %d enable watch: %v", round, err)
		}
		if err := a.fsWatch.Sync(ctx); err != nil {
			t.Fatalf("round %d fsWatch.Sync(on): %v", round, err)
		}
		if err := a.store.SetLibraryWatchEnabled(ctx, "fd-watch-lib", false); err != nil {
			t.Fatalf("round %d disable watch: %v", round, err)
		}
		a.fsWatch.StopLibrary("fd-watch-lib")
	}

	// Drain idle pooled sql.DB connections symmetrically before baseline and final snapshots so
	// database/sql's lazy idle pool warmup (2 -> 3 <= MaxIdleConns=4 under concurrent load) cannot
	// create a false +1 FD delta, while any genuinely leaked rows/tx/conn/archive/sidecar/inotify
	// FD remains open and immediately triggers netDelta > 0.
	drainIdleMainDBPool := func() {
		a.store.DB().SetMaxIdleConns(0)
		a.store.DB().SetMaxIdleConns(4)
	}

	var baselineSnap fdSnapshot
	for round := 1; round <= totalRounds; round++ {
		runCycle(round)
		if round == warmupRounds {
			drainIdleMainDBPool()
			baselineSnap = snapshotProcFDs(t, testRoot, archivePaths)
		}
	}

	drainIdleMainDBPool()
	finalSnap := snapshotProcFDs(t, testRoot, archivePaths)
	netDelta := finalSnap.total - baselineSnap.total
	t.Logf("FD zero-slope probe (K=%d, N=%d): baseline=%d final=%d netDelta=%d archiveFDs=%d danglingFDs=%d inotifyFDs=%d baselineFDs=%v finalFDs=%v",
		warmupRounds, probeRounds, baselineSnap.total, finalSnap.total, netDelta,
		len(finalSnap.archiveFDs), len(finalSnap.danglingFDs), finalSnap.inotifyFDs, baselineSnap.allFDs, finalSnap.allFDs)

	if netDelta > 0 {
		t.Fatalf("FD leak detected across %d cycles: baseline=%d final=%d netDelta=+%d (baselineFDs=%v finalFDs=%v tempDirFDs=%v)",
			probeRounds, baselineSnap.total, finalSnap.total, netDelta, baselineSnap.allFDs, finalSnap.allFDs, finalSnap.tempDirAnyFDs)
	}
	if len(finalSnap.archiveFDs) != 0 {
		t.Fatalf("dangling test archive FDs after cycles: %v", finalSnap.archiveFDs)
	}
	if len(finalSnap.danglingFDs) != 0 {
		t.Fatalf("dangling deleted/temp/sidecar FDs after cycles: %v", finalSnap.danglingFDs)
	}
	if finalSnap.inotifyFDs != 0 {
		t.Fatalf("leaked inotify FDs after StopLibrary: %d", finalSnap.inotifyFDs)
	}

	// Verify DeleteSource + App.Close releases every remaining FD inside testRoot.
	if err := a.metadata.DeleteSource(adminCtx, src.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("App.Close: %v", err)
	}
	closedApp = true

	afterCloseSnap := snapshotProcFDs(t, testRoot, archivePaths)
	if len(afterCloseSnap.tempDirAnyFDs) != 0 {
		t.Fatalf("dangling FDs inside testRoot after App.Close(): %v", afterCloseSnap.tempDirAnyFDs)
	}
}
