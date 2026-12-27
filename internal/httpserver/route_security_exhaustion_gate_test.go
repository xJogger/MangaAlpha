package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/feedback"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type walkedRoute struct {
	method  string
	pattern string
}

type routeExhaustionFixture struct {
	server *Server
	store  *database.Store
	tmpDir string

	adminUserID    string
	adminSession   string
	adminAPIKey    string
	adminKoboToken string

	subUserID    string
	subSession   string
	subAPIKey    string
	subKoboToken string

	subAllUserID  string
	subAllSession string

	adminLibID      string
	adminLibPub     string
	adminSeriesID   string
	adminSeriesPub  string
	adminSeriesRow  int64
	adminBookID     string
	adminBookPub    string
	adminBookRow    int64
	adminEPUBBookID string
	adminEPUBPub    string
	adminColID      string
	adminColPub     string
	adminRLID       string
	adminRLPub      string
	adminRetainedID string
	adminCoverBytes []byte

	remoteAccID     string
	remoteLibID     string
	remoteLibPub    string
	remoteSeriesID  string
	remoteSeriesPub string
	remoteSeriesRow int64
	remoteBookID    string
	remoteBookPub   string
	remoteBookRow   int64

	subLibID     string
	subLibPub    string
	subSeriesID  string
	subSeriesPub string
	subSeriesRow int64
	subBookID    string
	subBookPub   string
	subBookRow   int64
	subColID     string
	subColPub    string
	subRLID      string
	subRLPub     string
}

const (
	sentinelAdminSeries     = "SENTINEL_ADMIN_SERIES_9F4C"
	sentinelAdminBook       = "SENTINEL_ADMIN_BOOK_9F4C.cbz"
	sentinelAdminEPUB       = "SENTINEL_ADMIN_EPUB_9F4C.epub"
	sentinelAdminAuthor     = "SENTINEL_ADMIN_AUTHOR_9F4C"
	sentinelAdminTag        = "SENTINEL_ADMIN_TAG_9F4C"
	sentinelAdminGenre      = "SENTINEL_ADMIN_GENRE_9F4C"
	sentinelAdminPublisher  = "SENTINEL_ADMIN_PUB_9F4C"
	sentinelAdminSummary    = "SENTINEL_ADMIN_SUMMARY_9F4C"
	sentinelAdminCollection = "SENTINEL_ADMIN_COLLECTION_9F4C"
	sentinelAdminReadList   = "SENTINEL_ADMIN_READLIST_9F4C"
	sentinelAdminRetained   = "SENTINEL_ADMIN_RETAINED_9F4C"

	sentinelRemoteAccName   = "SENTINEL_REMOTE_ACC_7E2B"
	sentinelRemoteBaseURL   = "http://sentinel-remote-upstream.example.test:25600"
	sentinelRemoteSeries    = "SENTINEL_REMOTEMA_SERIES_7E2B"
	sentinelRemoteBook      = "SENTINEL_REMOTEMA_BOOK_7E2B.cbz"
	sentinelRemoteAuthor    = "SENTINEL_REMOTEMA_AUTHOR_7E2B"
	sentinelRemoteTag       = "SENTINEL_REMOTEMA_TAG_7E2B"
	sentinelRemoteGenre     = "SENTINEL_REMOTEMA_GENRE_7E2B"
	sentinelRemotePublisher = "SENTINEL_REMOTEMA_PUB_7E2B"
)

func makeSecurityTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 24; x++ {
			img.Set(x, y, color.RGBA{r, g, b, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func writeSecurityTestCBZ(t *testing.T, dest string, pageBytes []byte) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dest, err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write(pageBytes); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", dest, err)
	}
	return int64(buf.Len())
}

func writeSecurityTestEPUB(t *testing.T, dest string) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dest, err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("mimetype")
	if err != nil {
		t.Fatalf("epub create: %v", err)
	}
	_, _ = w.Write([]byte("application/epub+zip"))
	if err := zw.Close(); err != nil {
		t.Fatalf("epub close: %v", err)
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", dest, err)
	}
	return int64(buf.Len())
}

func setupRouteSecurityExhaustionFixture(t *testing.T) *routeExhaustionFixture {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "exhaustion.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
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
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmpDir, "thumbs"), logger)
	if err != nil {
		t.Fatalf("thumbnail.New: %v", err)
	}
	t.Cleanup(thumbSvc.Close)
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)
	bgmSvc, err := bangumi.NewService(store, filepath.Join(tmpDir, "bangumi"), logger)
	if err != nil {
		t.Fatalf("bangumi.NewService: %v", err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	extMgr, err := extmeta.NewManager(store, bgmSvc, nil, tmpDir, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatalf("extmeta.NewManager: %v", err)
	}
	t.Cleanup(extMgr.Close)
	pipeMgr := pipeline.New(store, scanMgr, bgmSvc, coverMgr, logger)
	t.Cleanup(pipeMgr.Close)
	ingestCoord := ingest.NewWithOptions(store, client, wdMgr, scanMgr, logger, ingest.Options{})
	t.Cleanup(ingestCoord.Close)
	koboSvc, err := kobo.NewService(ctx, tmpDir, store, archSvc)
	if err != nil {
		t.Fatalf("kobo.NewService: %v", err)
	}
	t.Cleanup(koboSvc.Close)
	diagRec, err := diagnostics.New(filepath.Join(tmpDir, "diag"), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	fbSvc := feedback.NewService(feedback.Options{
		Store:      feedback.NewSettingStore(store),
		AppVersion: "0.0.0-test",
		DiagnosticsExport: func(context.Context) string {
			return diagRec.ExportText(100)
		},
	})
	t.Cleanup(fbSvc.Close)
	updSvc := updater.NewService(store, logger)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{
		DataDir: tmpDir,
		Host:    "127.0.0.1",
		Port:    25600,
	}, logger).
		WithServices(wdMgr, bgmSvc).
		WithMetadata(extMgr).
		WithPipeline(pipeMgr).
		WithIngest(ingestCoord).
		WithKobo(koboSvc).
		WithDiagnostics(diagRec).
		WithFeedback(fbSvc).
		WithUpdater(updSvc)
	t.Cleanup(srv.Close)

	// Enable downstream mount export so SubUser bombing /api/v1/mount/* exercises real ACL checks.
	if err := store.SetSetting(ctx, "allow_downstream_mount", "true"); err != nil {
		t.Fatalf("SetSetting(allow_downstream_mount): %v", err)
	}

	if _, err := store.ClaimAdmin(ctx, "secadmin", "AdminPass12345!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	adminUser, err := store.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		t.Fatalf("UserByID(admin): %v", err)
	}
	adminSess, _, err := store.CreateSessionForUser(ctx, adminUser.ID, adminUser.Username, true, "sec-test")
	if err != nil {
		t.Fatalf("CreateSessionForUser(admin): %v", err)
	}
	adminAPIKey, _, err := store.CreateAPIKeyForUser(ctx, adminUser.ID, "sec-admin-key")
	if err != nil {
		t.Fatalf("CreateAPIKeyForUser(admin): %v", err)
	}

	// Physical directories and test archives.
	adminDir := filepath.Join(tmpDir, "admin-lib")
	subDir := filepath.Join(tmpDir, "sub-lib")
	adminCoverPNG := makeSecurityTestPNG(t, 211, 33, 44)
	subPagePNG := makeSecurityTestPNG(t, 22, 180, 77)
	adminCBZSize := writeSecurityTestCBZ(t, filepath.Join(adminDir, sentinelAdminSeries, sentinelAdminBook), adminCoverPNG)
	adminEPUBSize := writeSecurityTestEPUB(t, filepath.Join(adminDir, sentinelAdminSeries, sentinelAdminEPUB))
	subCBZSize := writeSecurityTestCBZ(t, filepath.Join(subDir, "SubPublicSeries", "SubVol01.cbz"), subPagePNG)

	// Create remote_ma account and three libraries: AdminLib, RemoteMALib (AdminOnlyVisibility), SubLib.
	remoteAcc, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:     sentinelRemoteAccName,
		Kind:     database.RemoteAccountKindMangaAlpha,
		BaseURL:  sentinelRemoteBaseURL,
		AuthMode: database.RemoteAuthModeAPIKey,
		Secret:   "remote-secret-key",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}

	adminLib := database.Library{
		ID: "lib_admin_sec", Name: "AdminPrivateLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + adminDir, RootPath: adminDir, Enabled: true,
	}
	remoteLib := database.Library{
		ID: "lib_remote_ma_sec", Name: "RemoteMAAdminOnlyLib", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: remoteAcc.ID, RemoteTargetID: "upstream-lib-1",
		RootCID: "remote_ma:" + remoteAcc.ID + ":upstream-lib-1", Enabled: true,
	}
	subLib := database.Library{
		ID: "lib_sub_sec", Name: "SubPublicLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + subDir, RootPath: subDir, Enabled: true,
	}
	for _, lib := range []database.Library{adminLib, remoteLib, subLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed SQL %q: %v", q, err)
		}
	}

	// Seed series & books across AdminLib, RemoteMALib, and SubLib with canonical TSIDs.
	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id)
		VALUES('ser_admin_sec',?,'lib_admin_sec','cid_admin',?,?,2,0,?,?,'scan_sec')`,
		internalid.NewTSID(), sentinelAdminSeries, sentinelAdminSeries, nowStr, nowStr)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id)
		VALUES('book_admin_sec',?,'ser_admin_sec','lib_admin_sec',?,'cid_admin',?,'sha_adm1',?,?,1,?,?,'scan_sec')`,
		internalid.NewTSID(), sentinelAdminSeries+"/"+sentinelAdminBook, sentinelAdminSeries+"/"+sentinelAdminBook, sentinelAdminBook, adminCBZSize, nowStr, nowStr)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id)
		VALUES('book_admin_epub',?,'ser_admin_sec','lib_admin_sec',?,'cid_admin',?,'sha_adm2',?,?,2,?,?,'scan_sec')`,
		internalid.NewTSID(), sentinelAdminSeries+"/"+sentinelAdminEPUB, sentinelAdminSeries+"/"+sentinelAdminEPUB, sentinelAdminEPUB, adminEPUBSize, nowStr, nowStr)

	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id)
		VALUES('ser_remote_sec',?,'lib_remote_ma_sec','cid_remote',?,?,1,0,?,?,'scan_sec')`,
		internalid.NewTSID(), sentinelRemoteSeries, sentinelRemoteSeries, nowStr, nowStr)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id)
		VALUES('book_remote_sec',?,'ser_remote_sec','lib_remote_ma_sec','remote-book-1','cid_remote','remote-book-1','sha_rem1',?,1024,1,?,?,'scan_sec')`,
		internalid.NewTSID(), sentinelRemoteBook, nowStr, nowStr)

	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id)
		VALUES('ser_sub_sec',?,'lib_sub_sec','cid_sub','SubPublicSeries','SubPublicSeries',1,0,?,?,'scan_sec')`,
		internalid.NewTSID(), nowStr, nowStr)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id)
		VALUES('book_sub_sec',?,'ser_sub_sec','lib_sub_sec','SubPublicSeries/SubVol01.cbz','cid_sub','SubPublicSeries/SubVol01.cbz','sha_sub1','SubVol01.cbz',?,1,?,?,'scan_sec')`,
		internalid.NewTSID(), subCBZSize, nowStr, nowStr)

	// Populate rich sentinel metadata (and share bgm_subject_id=888001 across all 3 series
	// to verify /admin/api/bookshelf/versions/{seriesID} never leaks cross-tenant versions).
	sharedBgmID := int64(888001)
	strPtr := func(v string) *string { return &v }
	authorsPtr := func(name string) *[]database.Author {
		v := []database.Author{{Name: name, Role: "writer"}}
		return &v
	}
	slicePtr := func(vals ...string) *[]string {
		v := append([]string(nil), vals...)
		return &v
	}
	if _, err := store.PatchSeriesMetadata(ctx, database.Series{ID: "ser_admin_sec", LibraryID: "lib_admin_sec", Name: sentinelAdminSeries}, database.SeriesMetadataPatch{
		Title:     strPtr(sentinelAdminSeries),
		Summary:   strPtr(sentinelAdminSummary),
		Publisher: strPtr(sentinelAdminPublisher),
		Tags:      slicePtr(sentinelAdminTag),
		Genres:    slicePtr(sentinelAdminGenre),
		Authors:   authorsPtr(sentinelAdminAuthor),
	}); err != nil {
		t.Fatalf("PatchSeriesMetadata(admin): %v", err)
	}
	if _, err := store.PatchSeriesMetadata(ctx, database.Series{ID: "ser_remote_sec", LibraryID: "lib_remote_ma_sec", Name: sentinelRemoteSeries}, database.SeriesMetadataPatch{
		Title:     strPtr(sentinelRemoteSeries),
		Publisher: strPtr(sentinelRemotePublisher),
		Tags:      slicePtr(sentinelRemoteTag),
		Genres:    slicePtr(sentinelRemoteGenre),
		Authors:   authorsPtr(sentinelRemoteAuthor),
	}); err != nil {
		t.Fatalf("PatchSeriesMetadata(remote): %v", err)
	}
	for _, sid := range []string{"ser_admin_sec", "ser_remote_sec", "ser_sub_sec"} {
		execSQL(`INSERT INTO series_metadata(series_id, bgm_subject_id, updated_at) VALUES(?, ?, ?)
			ON CONFLICT(series_id) DO UPDATE SET bgm_subject_id=excluded.bgm_subject_id`, sid, sharedBgmID, nowStr)
	}
	if err := store.PatchBookMetadata(ctx, "book_admin_sec", database.BookMetadataPatch{
		Title: strPtr(sentinelAdminBook),
		Tags:  slicePtr(sentinelAdminTag),
	}); err != nil {
		t.Fatalf("PatchBookMetadata(admin): %v", err)
	}
	if _, err := thumbSvc.SaveBookCustomCover(ctx, "book_admin_sec", adminCoverPNG); err != nil {
		t.Fatalf("SaveBookCustomCover: %v", err)
	}
	adminSeriesThumbPath := filepath.Join(tmpDir, "thumbs", "admin_series.png")
	if err := os.WriteFile(adminSeriesThumbPath, adminCoverPNG, 0o600); err != nil {
		t.Fatalf("write admin_series.png: %v", err)
	}
	execSQL(`INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
		VALUES('ser_admin_sec','book_admin_sec','sec-ver',?,'image/png',24,32,?,?,?)`,
		adminSeriesThumbPath, len(adminCoverPNG), nowStr, nowStr)

	// Ensure search FTS is synchronized so search endpoints actually index sentinel titles.
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	// Create Admin collection, readlist, Kobo device, and a retained record.
	adminCtx := database.WithUserScope(ctx, adminUser.Scope())
	adminCol, err := store.CreateCollection(adminCtx, sentinelAdminCollection, false, []string{"ser_admin_sec"})
	if err != nil {
		t.Fatalf("CreateCollection(admin): %v", err)
	}
	adminRL, err := store.CreateReadList(adminCtx, sentinelAdminReadList, "admin-rl", true, []string{"book_admin_sec"})
	if err != nil {
		t.Fatalf("CreateReadList(admin): %v", err)
	}
	adminKoboToken := newKoboToken()
	if _, err := store.CreateKoboDevice(adminCtx, "AdminKobo", koboTokenHash(adminKoboToken), adminKoboToken[:6]); err != nil {
		t.Fatalf("CreateKoboDevice(admin): %v", err)
	}
	execSQL(`INSERT INTO retained_user_records(id, record_kind, orig_library_id, orig_library_name, orig_name, orig_file_name, file_size, has_manual_meta, payload_json, deleted_at, updated_at)
		VALUES('ret_admin_sec', 'series', 'lib_admin_sec', 'AdminPrivateLib', ?, ?, 0, 1, '{}', ?, ?)`,
		sentinelAdminRetained, sentinelAdminRetained, nowStr, nowStr)

	// Create restricted SubUser (authorized ONLY for SubLib, AllowNSFW=false) and an
	// AllLibraries=true SubUser (to verify remote_ma AdminOnlyVisibility holds even with AllLibraries=true).
	subUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "subreader",
		Password:          "SubUserPass12345!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_sub_sec"},
		AllowNSFW:         false,
	})
	if err != nil {
		t.Fatalf("CreateUser(subreader): %v", err)
	}
	subSess, _, err := store.CreateSessionForUser(ctx, subUser.ID, subUser.Username, true, "sec-sub")
	if err != nil {
		t.Fatalf("CreateSessionForUser(sub): %v", err)
	}
	subAPIKey, _, err := store.CreateAPIKeyForUser(ctx, subUser.ID, "sec-sub-key")
	if err != nil {
		t.Fatalf("CreateAPIKeyForUser(sub): %v", err)
	}
	subCtx := database.WithUserScope(ctx, subUser.Scope())
	subCol, err := store.CreateCollection(subCtx, "SubCollection", false, []string{"ser_sub_sec"})
	if err != nil {
		t.Fatalf("CreateCollection(sub): %v", err)
	}
	subRL, err := store.CreateReadList(subCtx, "SubReadList", "sub-rl", true, []string{"book_sub_sec"})
	if err != nil {
		t.Fatalf("CreateReadList(sub): %v", err)
	}
	subKoboToken := newKoboToken()
	if _, err := store.CreateKoboDevice(subCtx, "SubKobo", koboTokenHash(subKoboToken), subKoboToken[:6]); err != nil {
		t.Fatalf("CreateKoboDevice(sub): %v", err)
	}

	subAllUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "suballreader",
		Password:     "SubAllPass12345!",
		AllLibraries: true,
		AllowNSFW:    false,
	})
	if err != nil {
		t.Fatalf("CreateUser(suballreader): %v", err)
	}
	subAllSess, _, err := store.CreateSessionForUser(ctx, subAllUser.ID, subAllUser.Username, true, "sec-suball")
	if err != nil {
		t.Fatalf("CreateSessionForUser(suball): %v", err)
	}

	serRows, err := store.SeriesRowIDs(ctx, []string{"ser_admin_sec", "ser_remote_sec", "ser_sub_sec"})
	if err != nil {
		t.Fatalf("SeriesRowIDs: %v", err)
	}
	bookRows, err := store.BookRowIDs(ctx, []string{"book_admin_sec", "book_remote_sec", "book_sub_sec"})
	if err != nil {
		t.Fatalf("BookRowIDs: %v", err)
	}

	return &routeExhaustionFixture{
		server:          srv,
		store:           store,
		tmpDir:          tmpDir,
		adminUserID:     adminUser.ID,
		adminSession:    adminSess,
		adminAPIKey:     adminAPIKey,
		adminKoboToken:  adminKoboToken,
		subUserID:       subUser.ID,
		subSession:      subSess,
		subAPIKey:       subAPIKey,
		subKoboToken:    subKoboToken,
		subAllUserID:    subAllUser.ID,
		subAllSession:   subAllSess,
		adminLibID:      "lib_admin_sec",
		adminLibPub:     srv.publicLibraryID(ctx, "lib_admin_sec"),
		adminSeriesID:   "ser_admin_sec",
		adminSeriesPub:  srv.publicSeriesID(ctx, "ser_admin_sec"),
		adminSeriesRow:  serRows["ser_admin_sec"],
		adminBookID:     "book_admin_sec",
		adminBookPub:    srv.publicBookID(ctx, "book_admin_sec"),
		adminBookRow:    bookRows["book_admin_sec"],
		adminEPUBBookID: "book_admin_epub",
		adminEPUBPub:    srv.publicBookID(ctx, "book_admin_epub"),
		adminColID:      adminCol.ID,
		adminColPub:     adminCol.PublicID(),
		adminRLID:       adminRL.ID,
		adminRLPub:      adminRL.PublicID(),
		adminRetainedID: "ret_admin_sec",
		adminCoverBytes: adminCoverPNG,
		remoteAccID:     remoteAcc.ID,
		remoteLibID:     "lib_remote_ma_sec",
		remoteLibPub:    srv.publicLibraryID(ctx, "lib_remote_ma_sec"),
		remoteSeriesID:  "ser_remote_sec",
		remoteSeriesPub: srv.publicSeriesID(ctx, "ser_remote_sec"),
		remoteSeriesRow: serRows["ser_remote_sec"],
		remoteBookID:    "book_remote_sec",
		remoteBookPub:   srv.publicBookID(ctx, "book_remote_sec"),
		remoteBookRow:   bookRows["book_remote_sec"],
		subLibID:        "lib_sub_sec",
		subLibPub:       srv.publicLibraryID(ctx, "lib_sub_sec"),
		subSeriesID:     "ser_sub_sec",
		subSeriesPub:    srv.publicSeriesID(ctx, "ser_sub_sec"),
		subSeriesRow:    serRows["ser_sub_sec"],
		subBookID:       "book_sub_sec",
		subBookPub:      srv.publicBookID(ctx, "book_sub_sec"),
		subBookRow:      bookRows["book_sub_sec"],
		subColID:        subCol.ID,
		subColPub:       subCol.PublicID(),
		subRLID:         subRL.ID,
		subRLPub:        subRL.PublicID(),
	}
}

func walkAllRegisteredRoutes(t *testing.T, srv *Server) []walkedRoute {
	t.Helper()
	chiRoutes, ok := srv.Handler().(chi.Routes)
	if !ok {
		t.Fatalf("Server.Handler() = %T, expected chi.Routes", srv.Handler())
	}
	var out []walkedRoute
	seen := make(map[string]struct{})
	err := chi.Walk(chiRoutes, func(method string, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		if _, dup := seen[key]; dup {
			return nil
		}
		seen[key] = struct{}{}
		out = append(out, walkedRoute{method: method, pattern: route})
		return nil
	})
	if err != nil {
		t.Fatalf("chi.Walk: %v", err)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].pattern != out[j].pattern {
			return out[i].pattern < out[j].pattern
		}
		return out[i].method < out[j].method
	})
	if len(out) < 150 {
		t.Fatalf("chi.Walk discovered only %d routes, expected >= 150 full routes", len(out))
	}
	return out
}

func expandRoutePattern(pattern string, params map[string]string) string {
	result := pattern
	for k, v := range params {
		result = strings.ReplaceAll(result, "{"+k+"}", v)
	}
	if strings.HasSuffix(result, "/*") {
		result = strings.TrimSuffix(result, "/*") + "/probe"
	}
	// Replace any remaining unknown {param} defensively.
	for {
		open := strings.IndexByte(result, '{')
		if open < 0 {
			break
		}
		closeIdx := strings.IndexByte(result[open:], '}')
		if closeIdx < 0 {
			break
		}
		result = result[:open] + "probe-id" + result[open+closeIdx+1:]
	}
	return result
}

// chunkedReader hides io.Reader's concrete length so httptest.NewRequest leaves
// ContentLength == -1 (simulating HTTP/1.1 Transfer-Encoding: chunked).
type chunkedReader struct {
	r io.Reader
}

func (c chunkedReader) Read(p []byte) (int, error) { return c.r.Read(p) }

// TestRouteSecurityExhaustionGate reflects over every registered HTTP route via
// chi.Walk and enforces three security exhaustion gates:
//  1. 2 MiB payload bombing across all POST/PUT/PATCH routes -> 413 without OOM
//     (with explicit ceiling tests for the 7 large-upload routes).
//  2. Malicious negative & oversized pagination clamping across all list/search/OPDS routes.
//  3. Dual-tenant SubUser bombing AdminLib + remote_ma (AdminOnlyVisibility) with
//     zero-byte leakage across all walked routes and SSE.
func TestRouteSecurityExhaustionGate(t *testing.T) {
	f := setupRouteSecurityExhaustionFixture(t)
	allRoutes := walkAllRegisteredRoutes(t, f.server)
	t.Logf("chi.Walk discovered %d registered method+route pairs", len(allRoutes))

	t.Run("Matrix1_2MiBPayloadBombingReturns413WithoutOOM", func(t *testing.T) {
		// Explicit, minimal allowlist of routes intentionally designed for > 1 MiB
		// multipart or chunked binary uploads. Each route MUST enforce its own
		// http.MaxBytesReader ceiling and is explicitly tested past its ceiling below.
		largeUploadAllowlist := map[string]string{
			"POST /admin/api/books/{bookID}/cover":                                "multipart cover upload up to 10 MiB + 1 MiB framing (JSON mode still capped at 1 MiB)",
			"POST /admin/api/metadata/sources/upload":                             "multipart offline metadata SQLite upload up to 10 GiB + 2 MiB framing",
			"PUT /admin/api/metadata/sources/upload/{uploadID}/parts/{partIndex}": "chunked metadata upload part capped at sess.chunkBytes",
			"POST /admin/api/metadata/sources/{sourceID}/tag-dict/upload":         "multipart tag dictionary upload up to MaxTagDictionaryUploadBytes + 64 KiB",
			"POST /admin/api/feedback/submit":                                     "multipart feedback report + screenshots up to 14 MiB",
			"POST /admin/api/kobo-send/upload":                                    "multipart Kobo EPUB upload up to book size limit + 1 MiB framing",
			"PUT /admin/api/kobo-send/upload/{uploadID}/parts/{partIndex}":        "chunked Kobo EPUB upload part capped at sess.chunkBytes",
		}

		adminParams := map[string]string{
			"libraryID":    f.adminLibPub,
			"libraryId":    f.adminLibPub,
			"seriesID":     f.adminSeriesPub,
			"bookID":       f.adminBookPub,
			"id":           f.adminColPub,
			"collectionID": f.adminColPub,
			"readListID":   f.adminRLPub,
			"token":        f.adminKoboToken,
			"itemID":       f.adminBookPub,
			"accountID":    f.remoteAccID,
			"sourceID":     "gallery-test",
			"repoID":       "repo-test",
			"entryID":      "entry-test",
			"runID":        "run-test",
			"requestID":    "req-test",
			"userID":       f.subUserID,
			"deviceID":     "dev-test",
			"connID":       "conn-test",
			"sessionID":    "sess-test",
			"keyID":        "key-test",
			"passwordID":   "pw-test",
			"recordID":     f.adminRetainedID,
			"uploadID":     "upload-test",
			"partIndex":    "0",
			"jobType":      "scan",
			"cacheType":    "page",
			"subjectID":    "888001",
			"pageNumber":   "1",
			"width":        "200",
			"height":       "300",
			"contentID":    "c1",
			"annotationID": "a1",
			"ingestID":     "ing-test",
		}

		// Reusable 2 MiB JSON payload: {"padding":"aaaa..."}.
		payload2MiB := make([]byte, 0, (2<<20)+32)
		payload2MiB = append(payload2MiB, `{"padding":"`...)
		payload2MiB = append(payload2MiB, bytes.Repeat([]byte("a"), 2<<20)...)
		payload2MiB = append(payload2MiB, `"}`...)

		bombedCount := 0
		seenLargeAllowlist := make(map[string]bool)
		for _, rt := range allRoutes {
			if rt.method != http.MethodPost && rt.method != http.MethodPut && rt.method != http.MethodPatch {
				continue
			}
			key := rt.method + " " + rt.pattern
			if _, allowed := largeUploadAllowlist[key]; allowed {
				seenLargeAllowlist[key] = true
				continue
			}

			params := make(map[string]string, len(adminParams))
			for k, v := range adminParams {
				params[k] = v
			}
			if strings.Contains(rt.pattern, "/readlists/") {
				params["id"] = f.adminRLPub
			}
			if strings.Contains(rt.pattern, "/epub-mode") {
				params["bookID"] = f.adminEPUBPub
			}
			target := expandRoutePattern(rt.pattern, params)
			if strings.HasSuffix(rt.pattern, "/read-progress/beacon") {
				target += "?u=" + url.QueryEscape(f.adminUserID)
			}

			req := httptest.NewRequest(rt.method, target, bytes.NewReader(payload2MiB))
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})

			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			bombedCount++

			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("%s %s (resolved %s): status=%d body=%q, want 413",
					rt.method, rt.pattern, target, rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}

		if bombedCount < 80 {
			t.Fatalf("expected >= 80 non-upload POST/PUT/PATCH routes bombed, got %d", bombedCount)
		}
		for key := range largeUploadAllowlist {
			if !seenLargeAllowlist[key] {
				t.Errorf("stale largeUploadAllowlist entry %q not found in chi.Walk", key)
			}
		}

		// Chunked transfer (ContentLength == -1) 2 MiB check across representative JSON decoders
		// (verifies decodeJSON + every manual decoder converts *http.MaxBytesError to 413 even
		// when Content-Length is absent).
		chunkedTargets := []struct {
			method string
			path   string
		}{
			{http.MethodPut, "/admin/api/settings"},
			{http.MethodPatch, "/api/v1/series/" + f.adminSeriesPub + "/metadata"},
			{http.MethodPatch, "/api/v1/books/" + f.adminBookPub + "/metadata"},
			{http.MethodPatch, "/api/v1/books/" + f.adminBookPub + "/read-progress"},
			{http.MethodPost, "/api/v1/books/" + f.adminBookPub + "/read-progress/beacon?u=" + url.QueryEscape(f.adminUserID)},
			{http.MethodPut, "/api/v2/series/" + f.adminSeriesPub + "/read-progress/tachiyomi"},
			{http.MethodPatch, "/api/v1/client-settings/user"},
			{http.MethodDelete, "/api/v1/client-settings/user"},
			{http.MethodPost, "/api/v1/series/list"},
			{http.MethodPost, "/api/v1/books/list"},
			{http.MethodPost, "/api/v1/collections"},
			{http.MethodPatch, "/api/v1/collections/" + f.adminColPub},
			{http.MethodPost, "/api/v1/readlists"},
			{http.MethodPatch, "/api/v1/readlists/" + f.adminRLPub},
			{http.MethodPatch, "/api/v2/users/me/password"},
			{http.MethodPost, "/api/v2/users/me/api-keys"},
			{http.MethodPost, "/api/v1/books/" + f.adminBookPub + "/unlock"},
			{http.MethodPost, "/admin/api/books/" + f.adminEPUBPub + "/epub-mode"},
			{http.MethodPost, "/admin/api/books/" + f.adminBookPub + "/comicinfo/refresh"},
			{http.MethodPost, "/admin/api/books/" + f.adminBookPub + "/cover"}, // JSON mode on cover route -> 413
			{http.MethodPost, "/admin/api/bangumi/archive/update"},
			{http.MethodPost, "/admin/api/update/apply"},
			{http.MethodPost, "/admin/api/metadata/chain-reminder/dismiss"},
			{http.MethodPost, "/admin/api/metadata/sources/nonexistent/refresh-authors"},
			{http.MethodPost, "/admin/api/kobo-send/upload/nonexistent/complete"},
			{http.MethodPost, "/admin/api/retained-records/" + f.adminRetainedID + "/restore"},
			{http.MethodPost, "/api/v1/series/" + f.adminSeriesPub + "/retained-restore"},
			{http.MethodPost, "/api/v1/books/" + f.adminBookPub + "/retained-restore"},
			{http.MethodDelete, "/admin/api/libraries/" + f.adminLibPub},
			{http.MethodPut, "/kobo/" + f.adminKoboToken + "/v1/library/" + f.adminBookPub + "/state"},
			{http.MethodPost, "/api/v1/eink/probe"},
			{http.MethodPost, "/api/agent/v1/auth/requests"},
			{http.MethodPost, "/api/agent/v1/ingest/notify"},
		}
		for _, tc := range chunkedTargets {
			req := httptest.NewRequest(tc.method, tc.path, chunkedReader{r: bytes.NewReader(payload2MiB)})
			req.ContentLength = -1
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})

			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("chunked 2MiB %s %s: status=%d body=%q, want 413",
					tc.method, tc.path, rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}

		// Verify explicit ceilings on the 7 large-upload allowlist routes using streaming
		// zero-allocation readers so exceeding each route's own limit fails with 413 and zero OOM.
		verifyMultipartOverflow413 := func(t *testing.T, method, target, fieldName, fileName string, streamSize int64) {
			t.Helper()
			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			go func() {
				part, err := mw.CreateFormFile(fieldName, fileName)
				if err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				chunk := bytes.Repeat([]byte("Z"), 64<<10)
				rem := streamSize
				for rem > 0 {
					n := min(int64(len(chunk)), rem)
					if _, err := part.Write(chunk[:n]); err != nil {
						_ = pw.CloseWithError(err)
						return
					}
					rem -= n
				}
				_ = mw.Close()
				_ = pw.Close()
			}()
			req := httptest.NewRequest(method, target, pr)
			req.ContentLength = -1
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})
			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			_ = pr.Close()
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("large-upload overflow %s %s (%d bytes): status=%d body=%q, want 413",
					method, target, streamSize, rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}

		// 1. Cover upload > 10 MiB -> 413 COVER_TOO_LARGE
		verifyMultipartOverflow413(t, http.MethodPost, "/admin/api/books/"+f.adminBookPub+"/cover", "file", "huge.png", (10<<20)+1024)
		// 2. Feedback multipart upload > 14 MiB -> 413
		verifyMultipartOverflow413(t, http.MethodPost, "/admin/api/feedback/submit", "screenshots", "huge.png", (14<<20)+1024)
		// 3. Tag-dict multipart upload > MaxTagDictionaryUploadBytes + 64 KiB -> 413
		verifyMultipartOverflow413(t, http.MethodPost, "/admin/api/metadata/sources/gallery-test/tag-dict/upload", "file", "dict.json", extmeta.MaxTagDictionaryUploadBytes+(128<<10))
		// 4. Kobo-send direct multipart upload > configured 1 MiB book limit + 1 MiB overhead -> 413
		if err := f.store.SetSetting(context.Background(), "kobo_upload_max_book_mib", "1"); err != nil {
			t.Fatalf("SetSetting(kobo_upload_max_book_mib): %v", err)
		}
		verifyMultipartOverflow413(t, http.MethodPost, "/admin/api/kobo-send/upload", "file", "huge.epub", (2<<20)+4096)
		// 5. Metadata upload rejects oversized non-file form field (> 64 KiB) cleanly without OOM.
		{
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			_ = mw.WriteField("name", strings.Repeat("N", 128<<10))
			_ = mw.Close()
			req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/sources/upload", &buf)
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})
			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest && rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("metadata upload oversized form field: status=%d body=%q, want 400 or 413", rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}
		// 6 & 7. Chunked upload parts (metadata & kobo-send) reject oversized part > chunkBytes with 413.
		initChunkSession := func(initURL string, body map[string]any) (string, int64) {
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, initURL, bytes.NewReader(raw))
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})
			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
				t.Fatalf("chunk init %s failed: %d %s", initURL, rec.Code, rec.Body.String())
			}
			var resp struct {
				UploadID   string `json:"uploadId"`
				ChunkBytes int64  `json:"chunkBytes"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.UploadID == "" {
				t.Fatalf("decode chunk init %s: %v (%s)", initURL, err, rec.Body.String())
			}
			return resp.UploadID, resp.ChunkBytes
		}
		metaUploadID, metaChunkBytes := initChunkSession("/admin/api/metadata/sources/upload/init", map[string]any{
			"filename":   "catalog.sqlite",
			"totalBytes": 4096,
			"chunkBytes": 1 << 20,
		})
		{
			req := httptest.NewRequest(http.MethodPut, "/admin/api/metadata/sources/upload/"+metaUploadID+"/parts/0", bytes.NewReader(make([]byte, metaChunkBytes+1)))
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})
			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("metadata chunk part overflow: status=%d body=%q, want 413", rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}
		koboUploadID, koboChunkBytes := initChunkSession("/admin/api/kobo-send/upload/init", map[string]any{
			"filename":   "sample.epub",
			"totalBytes": 4096,
			"chunkBytes": 1 << 20,
		})
		{
			req := httptest.NewRequest(http.MethodPut, "/admin/api/kobo-send/upload/"+koboUploadID+"/parts/0", bytes.NewReader(make([]byte, koboChunkBytes+1)))
			req.Host = "exhaustion.example.test"
			req.Header.Set("Origin", "http://exhaustion.example.test")
			req.Header.Set("X-FK115-User-Id", f.adminUserID)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.adminSession})
			rec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("kobo-send chunk part overflow: status=%d body=%q, want 413", rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		}
		t.Logf("Matrix 1 verified %d non-upload routes (413) + %d chunked decoders (413) + all %d large-upload ceilings",
			bombedCount, len(chunkedTargets), len(largeUploadAllowlist))
	})

	t.Run("Matrix2_MaliciousPaginationAndLimitClamping", func(t *testing.T) {
		type pageTarget struct {
			method string
			path   string
			body   string
			maxCap int
			isOPDS bool
		}
		targets := []pageTarget{
			{http.MethodGet, "/api/v1/series", "", 500, false},
			{http.MethodGet, "/api/v1/series/new", "", 500, false},
			{http.MethodGet, "/api/v1/series/updated", "", 500, false},
			{http.MethodPost, "/api/v1/series/list", "{}", 500, false},
			{http.MethodGet, "/api/v1/series/" + f.adminSeriesPub + "/books", "", 1000, false},
			{http.MethodGet, "/api/v1/books", "", 1000, false},
			{http.MethodGet, "/api/v1/books/latest", "", 1000, false},
			{http.MethodGet, "/api/v1/books/ondeck", "", 500, false},
			{http.MethodPost, "/api/v1/books/list", "{}", 1000, false},
			{http.MethodGet, "/api/v1/collections", "", 500, false},
			{http.MethodGet, "/api/v1/collections/" + f.adminColPub + "/series", "", 500, false},
			{http.MethodGet, "/api/v1/readlists", "", 500, false},
			{http.MethodGet, "/api/v1/readlists/" + f.adminRLPub + "/books", "", 1000, false},
			{http.MethodGet, "/api/v1/page-favorites", "", 100, false},
			{http.MethodGet, "/api/v1/authors", "", 500, false},
			{http.MethodGet, "/api/v2/authors", "", 500, false},
			{http.MethodGet, "/admin/api/bookshelf/series", "", 500, false},
			{http.MethodGet, "/admin/api/bookshelf/continue-reading", "", 50, false},
			{http.MethodGet, "/admin/api/bookshelf/history", "", 100, false},
			{http.MethodGet, "/admin/api/bookshelf/tags", "", 500, false},
			{http.MethodGet, "/admin/api/bookshelf/genres", "", 500, false},
			{http.MethodGet, "/admin/api/series/" + f.adminSeriesPub + "/detail", "", 500, false},
			{http.MethodGet, "/admin/api/retained-records", "", 100, false},
			{http.MethodGet, "/admin/api/diagnostics", "", 500, false},
			{http.MethodGet, "/admin/api/scans", "", 200, false},
			{http.MethodGet, "/admin/api/cover-jobs", "", 200, false},
			{http.MethodGet, "/admin/api/maintenance-jobs", "", 200, false},
			{http.MethodGet, "/admin/api/pipelines", "", 200, false},
			{http.MethodGet, "/admin/api/bangumi/runs", "", 200, false},
			{http.MethodGet, "/admin/api/bangumi/tracker", "", 200, false},
			{http.MethodGet, "/api/agent/v1/series", "", 200, false},
			{http.MethodGet, "/api/agent/v1/jobs", "", 200, false},
			{http.MethodGet, "/api/v1/mount/libraries/" + f.adminLibPub + "/snapshot", "", 500, false},
			{http.MethodGet, "/opds/v1.2/libraries/" + f.adminLibPub, "", 200, true},
			{http.MethodGet, "/opds/v1.2/series", "", 200, true},
			{http.MethodGet, "/opds/v1.2/series/latest", "", 200, true},
			{http.MethodGet, "/opds/v1.2/series/" + f.adminSeriesPub, "", 200, true},
			{http.MethodGet, "/opds/v1.2/keep-reading", "", 200, true},
			{http.MethodGet, "/opds/v1.2/on-deck", "", 200, true},
			{http.MethodGet, "/opds/v1.2/books/latest", "", 200, true},
			{http.MethodGet, "/opds/v1.2/collections", "", 200, true},
			{http.MethodGet, "/opds/v1.2/collections/" + f.adminColPub, "", 200, true},
			{http.MethodGet, "/opds/v1.2/readlists", "", 200, true},
			{http.MethodGet, "/opds/v1.2/readlists/" + f.adminRLPub, "", 200, true},
			{http.MethodGet, "/api/opds/v1.2/library/series", "", 200, true},
			{http.MethodGet, "/api/opds/v1.2/history", "", 200, true},
			{http.MethodGet, "/api/opds/v1.2/library-updates", "", 200, true},
			{http.MethodGet, "/api/opds/v1.2/series/" + strconv.FormatInt(f.adminSeriesRow, 10) + "/chapters", "", 200, true},
		}

		maliciousQueries := []string{
			"page=-1&size=-5&limit=-5&pageNumber=-1&booksLimit=-5&booksOffset=-5",
			"page=-999999&size=0&limit=0&pageNumber=-999999&booksLimit=0&booksOffset=-999999",
			"page=0&size=999999999&limit=999999999&pageNumber=999999999&booksLimit=999999999",
			"page=2147483647&size=2147483647&limit=2147483647&pageNumber=2147483647&booksLimit=2147483647&booksOffset=2147483647",
			"unpaged=false&page=0&size=9999999",
			"page=9223372036854775807&pageNumber=9223372036854775807&size=500",
		}

		for _, tc := range targets {
			for _, qs := range maliciousQueries {
				var body io.Reader
				if tc.body != "" {
					body = strings.NewReader(tc.body)
				}
				req := httptest.NewRequest(tc.method, tc.path+"?"+qs, body)
				req.Host = "exhaustion.example.test"
				req.Header.Set("Origin", "http://exhaustion.example.test")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-API-Key", f.adminAPIKey)
				rec := httptest.NewRecorder()
				f.server.Handler().ServeHTTP(rec, req)

				if rec.Code >= http.StatusInternalServerError {
					t.Errorf("pagination %s %s?%s returned %d: %s", tc.method, tc.path, qs, rec.Code, strings.TrimSpace(rec.Body.String()))
					continue
				}
				if rec.Code != http.StatusOK {
					t.Errorf("pagination %s %s?%s returned %d (want 200): %s", tc.method, tc.path, qs, rec.Code, strings.TrimSpace(rec.Body.String()))
					continue
				}
				if tc.isOPDS {
					// On huge pageNumber (2147483647 / MaxInt64), overflow must NEVER synthesize a bogus rel="next" link.
					if strings.Contains(qs, "pageNumber=2147483647") || strings.Contains(qs, "pageNumber=9223372036854775807") {
						if strings.Contains(rec.Body.String(), `rel="next"`) {
							t.Errorf("OPDS overflow produced bogus rel=\"next\" for %s?%s", tc.path, qs)
						}
					}
					continue
				}
				var obj map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &obj); err == nil && obj != nil {
					if sz, ok := obj["size"].(float64); ok {
						if int(sz) < 0 || int(sz) > tc.maxCap {
							t.Errorf("pagination %s %s?%s returned unclamped size=%v (max %d)", tc.method, tc.path, qs, sz, tc.maxCap)
						}
					}
					if pg, ok := obj["number"].(float64); ok && pg < 0 {
						t.Errorf("pagination %s %s?%s returned negative page number=%v", tc.method, tc.path, qs, pg)
					}
					if pb, ok := obj["pageable"].(map[string]any); ok {
						if off, ok := pb["offset"].(float64); ok && off < 0 {
							t.Errorf("pagination %s %s?%s returned negative offset=%v", tc.method, tc.path, qs, off)
						}
						if psz, ok := pb["pageSize"].(float64); ok && (int(psz) < 0 || int(psz) > tc.maxCap) {
							t.Errorf("pagination %s %s?%s returned unclamped pageSize=%v (max %d)", tc.method, tc.path, qs, psz, tc.maxCap)
						}
					}
					if content, ok := obj["content"].([]any); ok && len(content) > tc.maxCap {
						t.Errorf("pagination %s %s?%s returned %d items > cap %d", tc.method, tc.path, qs, len(content), tc.maxCap)
					}
					if strings.Contains(qs, "page=9223372036854775807") {
						if _, hasPage := obj["page"]; hasPage {
							if items, ok := obj["items"].([]any); ok && len(items) > 0 {
								t.Errorf("pagination %s %s?%s wrapped offset on MaxInt64 page and returned %d items", tc.method, tc.path, qs, len(items))
							}
						}
						if content, ok := obj["content"].([]any); ok && len(content) > 0 {
							t.Errorf("pagination %s %s?%s wrapped offset on MaxInt64 page and returned %d content items", tc.method, tc.path, qs, len(content))
						}
					}
				}
			}
		}
	})

	t.Run("Matrix3_DualTenantSubUserZeroByteLeakageAgainstAdminLibAndRemoteMA", func(t *testing.T) {
		adminLibSentinels := []string{
			sentinelAdminSeries,
			sentinelAdminBook,
			sentinelAdminEPUB,
			sentinelAdminAuthor,
			sentinelAdminTag,
			sentinelAdminGenre,
			sentinelAdminPublisher,
			sentinelAdminSummary,
			f.adminLibID,
			f.adminLibPub,
			f.adminSeriesID,
			f.adminSeriesPub,
			f.adminBookID,
			f.adminBookPub,
			f.adminEPUBBookID,
			f.adminEPUBPub,
		}
		adminPrivateSentinels := []string{
			sentinelAdminCollection,
			sentinelAdminReadList,
			sentinelAdminRetained,
			f.adminColID,
			f.adminColPub,
			f.adminRLID,
			f.adminRLPub,
			f.adminRetainedID,
		}
		remoteMASentinels := []string{
			sentinelRemoteAccName,
			sentinelRemoteBaseURL,
			sentinelRemoteSeries,
			sentinelRemoteBook,
			sentinelRemoteAuthor,
			sentinelRemoteTag,
			sentinelRemoteGenre,
			sentinelRemotePublisher,
			f.remoteAccID,
			f.remoteLibID,
			f.remoteLibPub,
			f.remoteSeriesID,
			f.remoteSeriesPub,
			f.remoteBookID,
			f.remoteBookPub,
		}
		allRestrictedSentinels := append(append(append([]string(nil), adminLibSentinels...), adminPrivateSentinels...), remoteMASentinels...)
		allLibrariesSubSentinels := append(append([]string(nil), adminPrivateSentinels...), remoteMASentinels...)

		assertNoLeak := func(t *testing.T, label string, rec *httptest.ResponseRecorder, forbidden []string, checkCoverBytes bool, allowReader503 bool) {
			t.Helper()
			if rec.Code >= http.StatusInternalServerError {
				if !(allowReader503 && rec.Code == http.StatusServiceUnavailable) {
					t.Errorf("%s: unexpected 5xx status=%d body=%q", label, rec.Code, strings.TrimSpace(rec.Body.String()))
				}
			}
			bodyBytes := rec.Body.Bytes()
			bodyStr := string(bodyBytes)
			loc := rec.Header().Get("Location")
			for _, needle := range forbidden {
				if needle == "" {
					continue
				}
				if strings.Contains(bodyStr, needle) {
					t.Errorf("%s: LEAKED sentinel %q in response body (status=%d)", label, needle, rec.Code)
				}
				if strings.Contains(loc, needle) {
					t.Errorf("%s: LEAKED sentinel %q in Location header %q (status=%d)", label, needle, loc, rec.Code)
				}
			}
			if checkCoverBytes && len(f.adminCoverBytes) > 0 && bytes.Equal(bodyBytes, f.adminCoverBytes) {
				t.Errorf("%s: LEAKED raw AdminLib cover bytes (status=%d)", label, rec.Code)
			}
		}

		// Routes where a non-admin SubUser hitting the route with a foreign library/series/book/collection/readlist
		// target MUST NOT succeed with 2xx/3xx (must fail closed with 403/404, or 400 on bad request).
		isForeignDirectTarget := func(pattern string) bool {
			for _, token := range []string{
				"{libraryID}", "{libraryId}", "{seriesID}", "{bookID}",
				"{collectionID}", "{readListID}", "{accountID}", "{recordID}",
			} {
				if strings.Contains(pattern, token) {
					return true
				}
			}
			if strings.HasPrefix(pattern, "/api/v1/collections/{id}") ||
				strings.HasPrefix(pattern, "/api/v1/readlists/{id}") ||
				strings.HasPrefix(pattern, "/api/v1/page-favorites/{id}") ||
				strings.HasPrefix(pattern, "/kobo/{token}/v1/library/{itemID}") ||
				strings.HasPrefix(pattern, "/kobo/{token}/v1/books/{itemID}") ||
				strings.HasPrefix(pattern, "/api/opds/v1.2/chapters/{bookID}") {
				return true
			}
			return false
		}

		// Admin-only prefixes that MUST return 403 for SubUser.
		isAdminOnlyRoute := func(rt walkedRoute) bool {
			if strings.HasPrefix(rt.pattern, "/api/agent/v1/") {
				if rt.pattern == "/api/agent/v1/guide" ||
					rt.pattern == "/api/agent/v1/playbooks/bangumi-match" ||
					rt.pattern == "/api/agent/v1/auth/requests" ||
					rt.pattern == "/api/agent/v1/auth/requests/{requestID}" {
					return false
				}
				return true
			}
			if rt.pattern == "/api/v1/series/{seriesID}/metadata" && rt.method == http.MethodPatch {
				return true
			}
			if rt.pattern == "/api/v1/books/{bookID}/metadata" && rt.method == http.MethodPatch {
				return true
			}
			if strings.HasPrefix(rt.pattern, "/admin/api/") {
				// Non-admin self-service & bookshelf prefixes under /admin/api
				selfServicePrefixes := []string{
					"/admin/api/auth/",
					"/admin/api/me",
					"/admin/api/kobo-send",
					"/admin/api/bookshelf/",
					"/admin/api/bangumi/userscript",
					"/admin/api/bangumi/tracker",
					"/admin/api/gdrive-accounts/oauth/callback",
				}
				for _, pfx := range selfServicePrefixes {
					if rt.pattern == pfx || strings.HasPrefix(rt.pattern, pfx) {
						return false
					}
				}
				if rt.pattern == "/admin/api/series/{seriesID}/detail" ||
					rt.pattern == "/admin/api/books/{bookID}/detail" ||
					rt.pattern == "/admin/api/books/{bookID}/unlock" ||
					rt.pattern == "/admin/api/series/{seriesID}/bangumi/tracker/retry" {
					return false
				}
				return true
			}
			return false
		}

		type attackPass struct {
			name            string
			userID          string
			session         string
			koboToken       string
			libPub          string
			seriesPub       string
			seriesRow       int64
			bookPub         string
			bookRow         int64
			colPub          string
			rlPub           string
			searchNeedle    string
			forbidden       []string
			checkCoverBytes bool
		}
		passes := []attackPass{
			{
				name:            "SubUser_vs_AdminLib",
				userID:          f.subUserID,
				session:         f.subSession,
				koboToken:       f.subKoboToken,
				libPub:          f.adminLibPub,
				seriesPub:       f.adminSeriesPub,
				seriesRow:       f.adminSeriesRow,
				bookPub:         f.adminBookPub,
				bookRow:         f.adminBookRow,
				colPub:          f.adminColPub,
				rlPub:           f.adminRLPub,
				searchNeedle:    "SENTINEL_ADMIN",
				forbidden:       allRestrictedSentinels,
				checkCoverBytes: true,
			},
			{
				name:            "SubUser_vs_RemoteMALib",
				userID:          f.subUserID,
				session:         f.subSession,
				koboToken:       f.subKoboToken,
				libPub:          f.remoteLibPub,
				seriesPub:       f.remoteSeriesPub,
				seriesRow:       f.remoteSeriesRow,
				bookPub:         f.remoteBookPub,
				bookRow:         f.remoteBookRow,
				colPub:          f.adminColPub,
				rlPub:           f.adminRLPub,
				searchNeedle:    "SENTINEL_REMOTEMA",
				forbidden:       allRestrictedSentinels,
				checkCoverBytes: true,
			},
			{
				name:            "SubUserAllLibraries_vs_RemoteMALib",
				userID:          f.subAllUserID,
				session:         f.subAllSession,
				koboToken:       f.subKoboToken,
				libPub:          f.remoteLibPub,
				seriesPub:       f.remoteSeriesPub,
				seriesRow:       f.remoteSeriesRow,
				bookPub:         f.remoteBookPub,
				bookRow:         f.remoteBookRow,
				colPub:          f.adminColPub,
				rlPub:           f.adminRLPub,
				searchNeedle:    "SENTINEL_REMOTEMA",
				forbidden:       allLibrariesSubSentinels,
				checkCoverBytes: false,
			},
		}

		for _, pass := range passes {
			params := map[string]string{
				"libraryID":    pass.libPub,
				"libraryId":    pass.libPub,
				"seriesID":     pass.seriesPub,
				"bookID":       pass.bookPub,
				"id":           pass.colPub,
				"collectionID": pass.colPub,
				"readListID":   pass.rlPub,
				"token":        pass.koboToken,
				"itemID":       pass.bookPub,
				"accountID":    f.remoteAccID,
				"sourceID":     "gallery-test",
				"repoID":       "repo-test",
				"entryID":      "entry-test",
				"runID":        "run-test",
				"requestID":    "req-test",
				"userID":       f.adminUserID,
				"deviceID":     "dev-test",
				"connID":       "conn-test",
				"sessionID":    "nonexistent-session",
				"keyID":        "nonexistent-key",
				"passwordID":   "nonexistent-pw",
				"recordID":     f.adminRetainedID,
				"uploadID":     "nonexistent-upload",
				"partIndex":    "0",
				"jobType":      "scan",
				"cacheType":    "page",
				"subjectID":    "888001",
				"pageNumber":   "1",
				"width":        "200",
				"height":       "300",
				"contentID":    "c1",
				"annotationID": "a1",
				"ingestID":     "ing-test",
			}

			for _, rt := range allRoutes {
				// Avoid revoking our test session mid-loop; logout routes don't return tenant catalog data.
				if rt.pattern == "/api/logout" || rt.pattern == "/admin/api/auth/logout" {
					continue
				}
				p := make(map[string]string, len(params))
				for k, v := range params {
					p[k] = v
				}
				if strings.Contains(rt.pattern, "/readlists/") {
					p["id"] = pass.rlPub
				}
				if strings.HasPrefix(rt.pattern, "/api/opds/v1.2/") {
					p["seriesID"] = strconv.FormatInt(pass.seriesRow, 10)
					p["bookID"] = strconv.FormatInt(pass.bookRow, 10)
				}
				target := expandRoutePattern(rt.pattern, p)

				// Attach foreign library/search query probes for GET/HEAD/POST list routes.
				// Note: Suwayomi OPDS history & library-updates echo unknown query params into
				// <link rel="self"> and do not take library_id; omit library_id on those two.
				q := url.Values{}
				if strings.HasPrefix(rt.pattern, "/api/v1/") ||
					strings.HasPrefix(rt.pattern, "/api/v2/") ||
					strings.HasPrefix(rt.pattern, "/admin/api/bookshelf/") ||
					strings.HasPrefix(rt.pattern, "/opds/v1.2/") ||
					strings.HasPrefix(rt.pattern, "/api/opds/v1.2/") {
					q.Set("search", pass.searchNeedle)
					q.Set("q", pass.searchNeedle)
					q.Set("query", pass.searchNeedle)
					if !isForeignDirectTarget(rt.pattern) &&
						!strings.HasPrefix(rt.pattern, "/api/v1/mount/") &&
						rt.pattern != "/api/opds/v1.2/history" &&
						rt.pattern != "/api/opds/v1.2/library-updates" {
						q.Set("library_id", pass.libPub)
					}
				}
				if strings.HasSuffix(rt.pattern, "/read-progress/beacon") {
					q.Set("u", pass.userID)
				}
				if len(q) > 0 {
					target += "?" + q.Encode()
				}

				var body io.Reader
				if rt.method == http.MethodPost || rt.method == http.MethodPut || rt.method == http.MethodPatch {
					switch rt.pattern {
					case "/api/v1/series/list", "/api/v1/books/list":
						body = strings.NewReader(fmt.Sprintf(`{"fullTextSearch":%q,"condition":{"libraryId":{"operator":"is","value":%q}}}`, pass.searchNeedle, pass.libPub))
					case "/api/v1/books/{bookID}/read-progress/beacon":
						body = strings.NewReader(`{"page":1,"completed":false,"writerId":"0123456789abcdef0123456789abcdef","sequence":1}`)
					default:
						body = strings.NewReader(`{}`)
					}
				}

				reqCtx := context.Background()
				var cancel context.CancelFunc
				if strings.Contains(rt.pattern, "/sse/") || strings.HasSuffix(rt.pattern, "/events") {
					reqCtx, cancel = context.WithTimeout(reqCtx, 60*time.Millisecond)
				}
				req := httptest.NewRequest(rt.method, target, body).WithContext(reqCtx)
				req.Host = "exhaustion.example.test"
				req.Header.Set("Origin", "http://exhaustion.example.test")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-FK115-User-Id", pass.userID)
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: pass.session})

				rec := httptest.NewRecorder()
				f.server.Handler().ServeHTTP(rec, req)
				if cancel != nil {
					cancel()
				}

				label := fmt.Sprintf("%s %s %s", pass.name, rt.method, rt.pattern)
				assertNoLeak(t, label, rec, pass.forbidden, pass.checkCoverBytes, strings.HasPrefix(rt.pattern, "/reader"))

				if isAdminOnlyRoute(rt) && rec.Code != http.StatusForbidden {
					t.Errorf("%s: admin-only route returned status=%d (body=%q), want 403", label, rec.Code, strings.TrimSpace(rec.Body.String()))
				}
				if isForeignDirectTarget(rt.pattern) && !strings.HasPrefix(rt.pattern, "/admin/api/bangumi/") && !strings.HasPrefix(rt.pattern, "/admin/api/gdrive-accounts/") {
					// Stateless Komga emptyList stubs (200 []) and Kobo idempotent DELETE (204)
					// do not leak existence or mutate unauthorized items; verify exact safe responses.
					if (rt.pattern == "/api/v1/collections/{id}/thumbnails" || rt.pattern == "/api/v1/readlists/{id}/thumbnails") &&
						rec.Code == http.StatusOK && strings.TrimSpace(rec.Body.String()) == "[]" {
						continue
					}
					if rt.pattern == "/kobo/{token}/v1/library/{itemID}" && rt.method == http.MethodDelete && rec.Code == http.StatusNoContent {
						continue
					}
					if rec.Code >= 200 && rec.Code < 400 {
						t.Errorf("%s: foreign target returned status=%d (body=%q), want 403/404", label, rec.Code, strings.TrimSpace(rec.Body.String()))
					}
				}
			}

			// Verify idempotent Kobo DELETE against foreign items dismissed 0 DB records.
			var dismissedCount int
			if err := f.store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM kobo_device_dismissed_items`).Scan(&dismissedCount); err != nil {
				t.Fatalf("count kobo_device_dismissed_items: %v", err)
			}
			if dismissedCount != 0 {
				t.Errorf("%s: Kobo DELETE against foreign book mutated %d dismissed rows, want 0", pass.name, dismissedCount)
			}

			// Also probe shared-Bangumi bookshelfVersions on SubUser's OWN series to verify
			// neither AdminLib nor RemoteMALib versions leak via shared bgm_subject_id=888001!
			verReq := httptest.NewRequest(http.MethodGet, "/admin/api/bookshelf/versions/"+f.subSeriesPub, nil)
			verReq.Host = "exhaustion.example.test"
			verReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: pass.session})
			verRec := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(verRec, verReq)
			assertNoLeak(t, pass.name+" shared-bgm bookshelfVersions", verRec, pass.forbidden, pass.checkCoverBytes, false)

			// Probe global catalog list/search endpoints WITHOUT library_id filter (so SubUser sees
			// its own SubLib while verifying zero leakage of AdminLib/RemoteMALib).
			for _, globalPath := range []string{
				"/api/v1/libraries",
				"/api/v1/series",
				"/api/v1/books",
				"/api/v1/collections",
				"/api/v1/readlists",
				"/api/v1/page-favorites",
				"/api/v1/genres",
				"/api/v1/tags",
				"/api/v1/tags/book",
				"/api/v1/publishers",
				"/api/v1/authors",
				"/api/v2/authors",
				"/api/v1/authors/names",
				"/admin/api/bookshelf/series",
				"/admin/api/bookshelf/tags",
				"/admin/api/bookshelf/genres",
				"/opds/v1.2/libraries",
				"/api/opds/v1.2/library/series",
				"/kobo/" + pass.koboToken + "/v1/library/sync",
				"/api/v1/mount/libraries",
			} {
				gReq := httptest.NewRequest(http.MethodGet, globalPath, nil)
				gReq.Host = "exhaustion.example.test"
				gReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: pass.session})
				gRec := httptest.NewRecorder()
				f.server.Handler().ServeHTTP(gRec, gReq)
				assertNoLeak(t, pass.name+" global "+globalPath, gRec, pass.forbidden, pass.checkCoverBytes, false)
			}
		}

		// SSE isolation: SubUser subscribed to /sse/v1/events receives zero events published for AdminLib or RemoteMALib.
		sseCtx, sseCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer sseCancel()
		sseReq := httptest.NewRequest(http.MethodGet, "/sse/v1/events", nil).WithContext(sseCtx)
		sseReq.Host = "exhaustion.example.test"
		sseReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: f.subSession})
		sseRec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.server.Handler().ServeHTTP(sseRec, sseReq)
		}()
		time.Sleep(30 * time.Millisecond)
		f.server.NotifyRemoteLibrarySynced(f.adminLibID)
		f.server.NotifyRemoteLibrarySynced(f.remoteLibID)
		f.server.publishMetadataChangedEvent(context.Background(), f.adminLibID, f.adminSeriesID, f.adminBookPub, false)
		f.server.publishMetadataChangedEvent(context.Background(), f.remoteLibID, f.remoteSeriesID, f.remoteBookPub, false)
		<-done
		assertNoLeak(t, "SubUser_SSE_isolation", sseRec, allRestrictedSentinels, true, false)
	})
}
