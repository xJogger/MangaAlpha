package httpserver

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func TestCP2ShortIDBoundaryAndCompatContracts(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	const pass = "CP2BoundaryPass123!"

	store, err := database.OpenTestStore(t, filepath.Join(dir, "cp2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", pass); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, kobo.SettingAutoPreconvertEnabled, "false"); err != nil {
		t.Fatal(err)
	}

	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": makeTestPNGBytes(t, 40, 120, 200),
		"002.png": makeTestPNGBytes(t, 200, 120, 40),
	})
	writeCBZ := func(dst string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, cbzBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var member2Hits atomic.Int32
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		member2Hits.Add(1)
		http.ServeContent(w, r, "01.cbz", time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(davSrv.Close)

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "CP2DAV", BaseURL: davSrv.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	saDir := filepath.Join(dir, "Standalone")
	saBookPath := filepath.Join(saDir, "LegacyWork", "01.cbz")
	writeCBZ(saBookPath)
	m1Dir := filepath.Join(dir, "MemberLocal")
	m1BookPath := filepath.Join(m1Dir, "UnionWork", "01.cbz")
	writeCBZ(m1BookPath)

	// Construct explicit 64-character legacy IDs strictly distinct from 13-char TSIDs.
	makeLegacy64 := func(prefix string) string {
		raw := prefix + "_" + strings.Repeat("x", 64)
		return raw[:64]
	}
	oldLibSA := makeLegacy64("l_legacy_sa")
	oldLibM1 := makeLegacy64("l_legacy_m1")
	oldLibM2 := makeLegacy64("l_legacy_m2")
	oldLibUnion := makeLegacy64("l_legacy_un")

	saShort := internalid.NewTSID()
	m1Short := internalid.NewTSID()
	m2Short := internalid.NewTSID()
	unionShort := internalid.NewTSID()

	for _, lib := range []database.Library{
		{ID: oldLibSA, ShortID: saShort, Name: "CP2 Standalone", ProviderType: database.ProviderLocal, RootCID: "local:" + saDir, RootPath: saDir, Enabled: true},
		{ID: oldLibM1, ShortID: m1Short, Name: "CP2 Member Local", ProviderType: database.ProviderLocal, RootCID: "local:" + m1Dir, RootPath: m1Dir, Enabled: true},
		{ID: oldLibM2, ShortID: m2Short, Name: "CP2 Member WebDAV", ProviderType: database.ProviderWebDAV, WebDAVAccountID: acct.ID, RootCID: "webdav:cp2-m2", RootPath: "/remote", Enabled: true},
		{ID: oldLibUnion, ShortID: unionShort, Name: "CP2 Legacy Union", ProviderType: database.ProviderUnion, RootCID: "union:" + oldLibUnion, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	// Wire legacy union_layers (member1 priority 0, member2 priority 1).
	execSQL(`INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES(?,?,0,?),(?,?,1,?)`,
		oldLibUnion, oldLibM1, now, oldLibUnion, oldLibM2, now)

	// Seed legacy 64-char series & book in standalone library (id != short_id).
	oldSeries64 := makeLegacy64("s_legacy_work")
	seriesShort := internalid.NewTSID()
	oldBook64 := makeLegacy64("b_legacy_vol1")
	bookShort := internalid.NewTSID()

	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,'scan')`, oldSeries64, seriesShort, oldLibSA, "LegacyWork", "LegacyWork", "LegacyWork", now, now)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,'','01.cbz',?,1,?,?,?,?, 'scan')`,
		oldBook64, bookShort, oldSeries64, oldLibSA, "LegacyWork/01.cbz", "LegacyWork", len(cbzBytes), now, now, now, now)

	// Seed a new canonical 13-char TSID book (id == short_id) in standalone library for Kobo split test.
	newBookTSID := internalid.NewTSID()
	newBookPath := filepath.Join(saDir, "LegacyWork", "02.cbz")
	writeCBZ(newBookPath)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,'','02.cbz',?,2,?,?,?,?, 'scan')`,
		newBookTSID, newBookTSID, oldSeries64, oldLibSA, "LegacyWork/02.cbz", "LegacyWork", len(cbzBytes), now, now, now, now)
	execSQL(`UPDATE series SET books_count=2 WHERE id=?`, oldSeries64)

	// Seed a super-long legacy series ID (> 260 chars, containing "token" & "password") for client_settings test.
	longLegacySeriesID := "s_legacy_token_password_" + strings.Repeat("AbCdEfGh1234567890", 16)
	longSeriesShort := internalid.NewTSID()
	if len(longLegacySeriesID) <= maxClientSettingKeyLength {
		t.Fatalf("expected long legacy series ID > %d chars, got %d", maxClientSettingKeyLength, len(longLegacySeriesID))
	}
	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,0,?,?,'scan')`, longLegacySeriesID, longSeriesShort, oldLibSA, "LongPathWork", "LongPathWork", "LongPathWork", now, now)

	// Seed member1 & member2 series/books and materialize legacy union library.
	oldM1Series := makeLegacy64("s_legacy_m1")
	oldM1Book := makeLegacy64("b_legacy_m1")
	oldM2Series := makeLegacy64("s_legacy_m2")
	oldM2Book := makeLegacy64("b_legacy_m2")
	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,'scan')`, oldM1Series, internalid.NewTSID(), oldLibM1, "UnionWork", "UnionWork", "UnionWork", now, now)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,'','01.cbz',?,1,?,?,?,?, 'scan')`,
		oldM1Book, internalid.NewTSID(), oldM1Series, oldLibM1, "UnionWork/01.cbz", "UnionWork", len(cbzBytes), now, now, now, now)
	execSQL(`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1,?,?,'scan')`, oldM2Series, internalid.NewTSID(), oldLibM2, "RemoteWork", "RemoteWork", "RemoteWork", now, now)
	execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,'','01.cbz',?,1,?,?,?,?, 'scan')`,
		oldM2Book, internalid.NewTSID(), oldM2Series, oldLibM2, "/remote/RemoteWork/01.cbz", "RemoteWork", len(cbzBytes), now, now, now, now)

	if _, err := store.RefreshUnionLibrary(ctx, oldLibUnion); err != nil {
		t.Fatalf("RefreshUnionLibrary: %v", err)
	}

	// Seed legacy 64-char collection & readlist (id != short_id).
	oldCol64 := makeLegacy64("col_legacy")
	colShort := internalid.NewTSID()
	oldRL64 := makeLegacy64("rl_legacy")
	rlShort := internalid.NewTSID()
	execSQL(`INSERT INTO collections(id,short_id,user_id,name,ordered,kobo_sync,created_at,updated_at)
VALUES(?,?,?,?,0,0,?,?)`, oldCol64, colShort, database.PrimaryAdminUserID, "CP2 Legacy Collection", now, now)
	execSQL(`INSERT INTO collection_series(collection_id,series_id,position) VALUES(?,?,0)`, oldCol64, oldSeries64)
	execSQL(`INSERT INTO readlists(id,short_id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at)
VALUES(?,?,?,?,?,1,1,?,?)`, oldRL64, rlShort, database.PrimaryAdminUserID, "CP2 Kobo ReadList", "Mixed legacy+new", now, now)
	execSQL(`INSERT INTO readlist_books(readlist_id,book_id,position) VALUES(?,?,0),(?,?,1)`, oldRL64, oldBook64, oldRL64, newBookTSID)

	// Create restricted user authorized for standalone + union libraries.
	readerUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "cp2reader",
		Password:          pass,
		AllLibraries:      false,
		AllowedLibraryIDs: []string{oldLibSA, oldLibUnion},
		AllowNSFW:         false,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wire full HTTP server with archive, thumbnail, pipeline, extmeta, kobo.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	t.Cleanup(scanMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	coverMgr := thumbnail.NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(coverMgr.Close)
	maintMgr := maintenance.New(store, archSvc, thumbSvc, logger)
	t.Cleanup(maintMgr.Close)
	bgmSvc, err := bangumi.NewService(store, filepath.Join(dir, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bgmSvc.Close() })
	pipeMgr := pipeline.New(store, scanMgr, bgmSvc, coverMgr, logger)
	t.Cleanup(pipeMgr.Close)
	extMetaMgr, err := extmeta.NewManager(store, bgmSvc, nil, dir, logger, extmeta.ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(extMetaMgr.Close)
	koboSvc, err := kobo.NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(koboSvc.Close)

	srv := New(store, client, scanMgr, cacheMgr, archSvc, thumbSvc, coverMgr, maintMgr, RuntimeInfo{
		DataDir: dir, Host: "127.0.0.1", Port: 25600,
	}, logger).WithServices(wdMgr, bgmSvc).WithPipeline(pipeMgr).WithMetadata(extMetaMgr).WithKobo(koboSvc)
	handler := srv.Handler()

	doReq := func(tb *testing.T, user, method, path string, body any, wantStatus int) *httptest.ResponseRecorder {
		tb.Helper()
		var reader io.Reader
		if body != nil {
			switch v := body.(type) {
			case string:
				reader = strings.NewReader(v)
			case []byte:
				reader = bytes.NewReader(v)
			default:
				raw, err := json.Marshal(v)
				if err != nil {
					tb.Fatal(err)
				}
				reader = bytes.NewReader(raw)
			}
		}
		req := httptest.NewRequest(method, path, reader)
		req.Host = "cp2.example.test"
		req.RemoteAddr = "127.0.0.1:25600"
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if wantStatus >= 0 && rec.Code != wantStatus {
			tb.Fatalf("%s %s (user=%s) = %d, want %d: %.500s", method, path, user, rec.Code, wantStatus, rec.Body.String())
		}
		return rec
	}

	tsidRe := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{13}$`)
	assertTSID := func(tb *testing.T, label, val string) {
		tb.Helper()
		if !tsidRe.MatchString(val) {
			tb.Fatalf("%s = %q, want 13-char uppercase TSID", label, val)
		}
	}
	legacyIDs := []string{oldLibSA, oldLibM1, oldLibM2, oldLibUnion, oldSeries64, oldBook64, oldCol64, oldRL64, oldM1Series, oldM1Book, oldM2Series, oldM2Book}
	assertNoLegacyLeak := func(tb *testing.T, label, body string) {
		tb.Helper()
		for _, old := range legacyIDs {
			if strings.Contains(body, old) {
				tb.Fatalf("%s leaked legacy 64-char internal ID %q in body: %.400s", label, old, body)
			}
		}
	}

	// =========================================================================
	// 1. Egress: All 5 entity tables + relational IDs emit 100% 13-char TSIDs.
	// =========================================================================
	t.Run("egress_all_endpoints_emit_13char_tsids", func(t *testing.T) {
		// /api/v1/libraries
		wLibs := doReq(t, "owner", http.MethodGet, "/api/v1/libraries", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /api/v1/libraries", wLibs.Body.String())
		var libs []struct {
			ID          string `json:"id"`
			UnionLayers []struct {
				UnionLibraryID  string `json:"unionLibraryId"`
				MemberLibraryID string `json:"memberLibraryId"`
			} `json:"unionLayers"`
		}
		if err := json.Unmarshal(wLibs.Body.Bytes(), &libs); err != nil {
			t.Fatal(err)
		}
		if len(libs) != 2 {
			t.Fatalf("GET /api/v1/libraries len=%d, want 2", len(libs))
		}
		for _, l := range libs {
			assertTSID(t, "library.id", l.ID)
			for _, layer := range l.UnionLayers {
				assertTSID(t, "unionLayer.unionLibraryId", layer.UnionLibraryID)
				assertTSID(t, "unionLayer.memberLibraryId", layer.MemberLibraryID)
			}
		}

		// /api/v1/series & /admin/api/bookshelf/series
		for _, ep := range []string{"/api/v1/series", "/admin/api/bookshelf/series"} {
			w := doReq(t, "owner", http.MethodGet, ep, nil, http.StatusOK)
			assertNoLegacyLeak(t, "GET "+ep, w.Body.String())
			var page struct {
				Content []struct {
					ID        string `json:"id"`
					LibraryID string `json:"libraryId"`
				} `json:"content"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Content) == 0 {
				t.Fatalf("%s returned empty content", ep)
			}
			for _, s := range page.Content {
				assertTSID(t, ep+".id", s.ID)
				assertTSID(t, ep+".libraryId", s.LibraryID)
			}
		}

		// /api/v1/books & /api/v1/books/latest
		for _, ep := range []string{"/api/v1/books", "/api/v1/books/latest"} {
			w := doReq(t, "owner", http.MethodGet, ep, nil, http.StatusOK)
			assertNoLegacyLeak(t, "GET "+ep, w.Body.String())
			var page struct {
				Content []struct {
					ID        string `json:"id"`
					SeriesID  string `json:"seriesId"`
					LibraryID string `json:"libraryId"`
				} `json:"content"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Content) == 0 {
				t.Fatalf("%s returned empty content", ep)
			}
			for _, b := range page.Content {
				assertTSID(t, ep+".id", b.ID)
				assertTSID(t, ep+".seriesId", b.SeriesID)
				assertTSID(t, ep+".libraryId", b.LibraryID)
			}
		}

		// /api/v1/collections
		wCols := doReq(t, "owner", http.MethodGet, "/api/v1/collections", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /api/v1/collections", wCols.Body.String())
		var colPage struct {
			Content []struct {
				ID        string   `json:"id"`
				SeriesIDs []string `json:"seriesIds"`
			} `json:"content"`
		}
		if err := json.Unmarshal(wCols.Body.Bytes(), &colPage); err != nil {
			t.Fatal(err)
		}
		if len(colPage.Content) != 1 || colPage.Content[0].ID != colShort || len(colPage.Content[0].SeriesIDs) != 1 || colPage.Content[0].SeriesIDs[0] != seriesShort {
			t.Fatalf("GET /api/v1/collections unexpected: %+v", colPage.Content)
		}

		// /api/v1/readlists
		wRLs := doReq(t, "owner", http.MethodGet, "/api/v1/readlists", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /api/v1/readlists", wRLs.Body.String())
		var rlPage struct {
			Content []struct {
				ID      string   `json:"id"`
				BookIDs []string `json:"bookIds"`
			} `json:"content"`
		}
		if err := json.Unmarshal(wRLs.Body.Bytes(), &rlPage); err != nil {
			t.Fatal(err)
		}
		if len(rlPage.Content) != 1 || rlPage.Content[0].ID != rlShort || len(rlPage.Content[0].BookIDs) != 2 {
			t.Fatalf("GET /api/v1/readlists unexpected: %+v", rlPage.Content)
		}
		for _, bid := range rlPage.Content[0].BookIDs {
			assertTSID(t, "readlist.bookIds[]", bid)
		}

		// /opds/v1.2/catalog and child feeds
		for _, opdsPath := range []string{
			"/opds/v1.2/catalog",
			"/opds/v1.2/libraries",
			"/opds/v1.2/series",
			"/opds/v1.2/books/latest",
			"/opds/v1.2/collections",
			"/opds/v1.2/readlists",
		} {
			w := doReq(t, "owner", http.MethodGet, opdsPath, nil, http.StatusOK)
			body := w.Body.String()
			assertNoLegacyLeak(t, "GET "+opdsPath, body)
			var feed struct {
				Entries []struct {
					ID    string `xml:"id"`
					Links []struct {
						Href string `xml:"href,attr"`
					} `xml:"link"`
				} `xml:"entry"`
			}
			if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
				t.Fatalf("unmarshal OPDS %s: %v", opdsPath, err)
			}
			if opdsPath != "/opds/v1.2/catalog" && len(feed.Entries) == 0 {
				t.Fatalf("OPDS %s returned 0 entries", opdsPath)
			}
			if opdsPath == "/opds/v1.2/libraries" || opdsPath == "/opds/v1.2/series" ||
				opdsPath == "/opds/v1.2/collections" || opdsPath == "/opds/v1.2/readlists" ||
				opdsPath == "/opds/v1.2/books/latest" {
				for _, entry := range feed.Entries {
					assertTSID(t, opdsPath+" entry.id", entry.ID)
				}
			}
		}

		// Rich detail map keys & relational IDs + /api/v2/users/me sharedLibrariesIds
		wDetail := doReq(t, "owner", http.MethodGet, "/admin/api/series/"+seriesShort+"/detail", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/series/detail", wDetail.Body.String())
		var detail struct {
			BookExtras map[string]any `json:"bookExtras"`
			Library    struct {
				ID string `json:"id"`
			} `json:"library"`
			StartTarget struct {
				BookID string `json:"bookId"`
			} `json:"startTarget"`
		}
		if err := json.Unmarshal(wDetail.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Library.ID != saShort || detail.StartTarget.BookID != bookShort {
			t.Fatalf("series detail IDs unexpected: lib=%q startBook=%q", detail.Library.ID, detail.StartTarget.BookID)
		}
		if _, ok := detail.BookExtras[bookShort]; !ok {
			t.Fatalf("series detail bookExtras missing TSID key %q: %+v", bookShort, detail.BookExtras)
		}

		// Union series rich detail must also emit 100% 13-char TSIDs across unionSeriesSources & bookExtras[*].unionSources.
		unionSeriesList, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{oldLibUnion}, Size: 10})
		if err != nil || len(unionSeriesList) == 0 {
			t.Fatalf("union SeriesPage = %d err=%v", len(unionSeriesList), err)
		}
		wUnionDetail := doReq(t, "owner", http.MethodGet, "/admin/api/series/"+unionSeriesList[0].PublicID()+"/detail?booksLimit=60&includeMaint=0", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/series/{union}/detail", wUnionDetail.Body.String())
		var unionDetail struct {
			UnionSeriesSources []database.UnionSeriesSource `json:"unionSeriesSources"`
			BookExtras         map[string]struct {
				UnionSources []database.UnionBookSource `json:"unionSources"`
			} `json:"bookExtras"`
		}
		if err := json.Unmarshal(wUnionDetail.Body.Bytes(), &unionDetail); err != nil {
			t.Fatal(err)
		}
		if len(unionDetail.UnionSeriesSources) == 0 || len(unionDetail.BookExtras) == 0 {
			t.Fatalf("union series detail missing union sources: %+v", unionDetail)
		}
		for _, src := range unionDetail.UnionSeriesSources {
			assertTSID(t, "unionSeriesSources.unionSeriesId", src.UnionSeriesID)
			assertTSID(t, "unionSeriesSources.sourceSeriesId", src.SourceSeriesID)
			assertTSID(t, "unionSeriesSources.sourceLibraryId", src.SourceLibraryID)
		}
		for bookPub, ex := range unionDetail.BookExtras {
			assertTSID(t, "unionBookExtras key", bookPub)
			if len(ex.UnionSources) == 0 {
				t.Fatalf("union book %s missing unionSources", bookPub)
			}
			for _, src := range ex.UnionSources {
				assertTSID(t, "unionSources.unionBookId", src.UnionBookID)
				assertTSID(t, "unionSources.sourceBookId", src.SourceBookID)
				assertTSID(t, "unionSources.sourceLibraryId", src.SourceLibraryID)
			}
		}

		wMe := doReq(t, "cp2reader", http.MethodGet, "/api/v2/users/me", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /api/v2/users/me", wMe.Body.String())
		var me struct {
			SharedLibrariesIDs []string `json:"sharedLibrariesIds"`
		}
		if err := json.Unmarshal(wMe.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		if len(me.SharedLibrariesIDs) != 2 {
			t.Fatalf("reader sharedLibrariesIds = %v, want 2 TSIDs", me.SharedLibrariesIDs)
		}
		for _, lid := range me.SharedLibrariesIDs {
			assertTSID(t, "me.sharedLibrariesIds[]", lid)
		}
	})

	// =========================================================================
	// 2. Legacy 64-char ingress, legacy cover cache compatibility & 307 redirects.
	// =========================================================================
	t.Run("legacy_64char_ingress_covers_and_canonical_307", func(t *testing.T) {
		wSeries := doReq(t, "owner", http.MethodGet, "/api/v1/series/"+oldSeries64, nil, http.StatusOK)
		var sDTO map[string]any
		if err := json.Unmarshal(wSeries.Body.Bytes(), &sDTO); err != nil {
			t.Fatal(err)
		}
		if sDTO["id"] != seriesShort || sDTO["libraryId"] != saShort {
			t.Fatalf("GET /api/v1/series/{old64} = id:%v lib:%v, want %s/%s", sDTO["id"], sDTO["libraryId"], seriesShort, saShort)
		}

		// Legacy 64-char book pages
		wPages := doReq(t, "owner", http.MethodGet, "/api/v1/books/"+oldBook64+"/pages", nil, http.StatusOK)
		var pages []map[string]any
		if err := json.Unmarshal(wPages.Body.Bytes(), &pages); err != nil || len(pages) != 2 {
			t.Fatalf("GET /api/v1/books/{old64}/pages = len %d, err=%v", len(pages), err)
		}

		// Seed a cached book thumbnail keyed under internal oldBook64, then verify BOTH old64 and TSID return 200 image/jpeg.
		bookObj, err := store.BookByID(ctx, oldBook64)
		if err != nil {
			t.Fatal(err)
		}
		if err := thumbSvc.GenerateBookThumbnail(ctx, bookObj, makeTestPNGBytes(t, 32, 64, 96)); err != nil {
			t.Fatalf("GenerateBookThumbnail: %v", err)
		}
		for _, thumbID := range []string{oldBook64, bookShort} {
			wThumb := doReq(t, "owner", http.MethodGet, "/api/v1/books/"+thumbID+"/thumbnail", nil, http.StatusOK)
			if !strings.HasPrefix(wThumb.Header().Get("Content-Type"), "image/") || wThumb.Body.Len() == 0 {
				t.Fatalf("GET /api/v1/books/%s/thumbnail unexpected content-type=%q len=%d", thumbID, wThumb.Header().Get("Content-Type"), wThumb.Body.Len())
			}
		}

		// Reader canonical 307 redirect preserves query string; canonical 13-char TSID does NOT reverse-redirect.
		wantReaderTarget := "/reader/series/" + seriesShort + "/book/" + bookShort + "?page=2&incognito=1"
		wRedir := doReq(t, "owner", http.MethodGet, "/reader/series/"+oldSeries64+"/book/"+oldBook64+"?page=2&incognito=1", nil, http.StatusTemporaryRedirect)
		if got := wRedir.Header().Get("Location"); got != wantReaderTarget {
			t.Fatalf("legacy reader redirect Location = %q, want %q", got, wantReaderTarget)
		}
		wLowerRedir := doReq(t, "owner", http.MethodGet, "/reader/series/"+strings.ToLower(seriesShort)+"/book/"+strings.ToLower(bookShort)+"?page=2&incognito=1", nil, http.StatusTemporaryRedirect)
		if got := wLowerRedir.Header().Get("Location"); got != wantReaderTarget {
			t.Fatalf("lowercase TSID reader redirect Location = %q, want %q", got, wantReaderTarget)
		}
		wCanonReader := doReq(t, "owner", http.MethodGet, wantReaderTarget, nil, -1)
		if (wCanonReader.Code != http.StatusOK && wCanonReader.Code != http.StatusServiceUnavailable) || wCanonReader.Header().Get("Location") != "" {
			t.Fatalf("canonical TSID reader route = %d Location=%q, want 200/503 with no redirect", wCanonReader.Code, wCanonReader.Header().Get("Location"))
		}

		// Series HTML route canonical 307 and no reverse redirect.
		wSeriesRedir := doReq(t, "owner", http.MethodGet, "/series/"+oldSeries64+"?tab=books", nil, http.StatusTemporaryRedirect)
		if got := wSeriesRedir.Header().Get("Location"); got != "/series/"+seriesShort+"?tab=books" {
			t.Fatalf("legacy /series/{old64} redirect = %q, want /series/%s?tab=books", got, seriesShort)
		}
		doReq(t, "owner", http.MethodGet, "/series/"+seriesShort+"?tab=books", nil, http.StatusOK)

		// Reflowable EPUB 422 archiveErrorForBook must emit 13-char book.PublicID() in fileDownloadUrl, never legacy b_... ID.
		reflowBytes := makeLightNovelFixtureEPUB(t)
		reflowPath := filepath.Join(saDir, "LegacyWork", "03_reflow.epub")
		if err := os.WriteFile(reflowPath, reflowBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		oldReflowBook64 := makeLegacy64("b_legacy_epub")
		reflowShort := internalid.NewTSID()
		execSQL(`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,file_created_at,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,'','03_reflow.epub',?,3,?,?,?,?, 'scan')`,
			oldReflowBook64, reflowShort, oldSeries64, oldLibSA, "LegacyWork/03_reflow.epub", "LegacyWork", len(reflowBytes), now, now, now, now)
		wantDownloadURL := "/api/v1/books/" + reflowShort + "/file"
		for _, reqID := range []string{oldReflowBook64, reflowShort} {
			wErr := doReq(t, "owner", http.MethodGet, "/api/v1/books/"+reqID+"/pages", nil, http.StatusUnprocessableEntity)
			rawBody := wErr.Body.String()
			assertNoLegacyLeak(t, "422 reflow EPUB /pages ("+reqID+")", rawBody)
			if strings.Contains(rawBody, oldReflowBook64) {
				t.Fatalf("422 reflow EPUB leaked legacy book ID %q in body: %s", oldReflowBook64, rawBody)
			}
			var errPayload map[string]string
			if err := json.Unmarshal(wErr.Body.Bytes(), &errPayload); err != nil {
				t.Fatal(err)
			}
			if errPayload["code"] != "EPUB_REFLOW_UNSUPPORTED" || errPayload["fileDownloadUrl"] != wantDownloadURL {
				t.Fatalf("422 reflow EPUB (%s) = %+v, want code=EPUB_REFLOW_UNSUPPORTED fileDownloadUrl=%q", reqID, errPayload, wantDownloadURL)
			}
		}
	})

	// =========================================================================
	// 3. Full Admin Lifecycle Using ONLY 13-char Short IDs (0 FK 500s!).
	// =========================================================================
	t.Run("admin_full_lifecycle_using_13char_short_ids", func(t *testing.T) {
		// Sweep pref PUT & GET with unionShort and member1Short.
		doReq(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionShort+"/sweep-pref", map[string]any{
			"extractLocalCover":    true,
			"extractRemoteCover":   false,
			"remoteCoverLimit":     0,
			"scanMemberLibraryIds": []string{m1Short},
		}, http.StatusOK)

		wPrefs := doReq(t, "owner", http.MethodGet, "/admin/api/sweep-prefs", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/sweep-prefs", wPrefs.Body.String())
		var prefsBody struct {
			Prefs map[string]database.LibrarySweepPref `json:"prefs"`
		}
		if err := json.Unmarshal(wPrefs.Body.Bytes(), &prefsBody); err != nil {
			t.Fatal(err)
		}
		uPref, ok := prefsBody.Prefs[unionShort]
		if !ok || uPref.LibraryID != unionShort || len(uPref.ScanMemberLibraryIDs) != 1 || uPref.ScanMemberLibraryIDs[0] != m1Short {
			t.Fatalf("GET /admin/api/sweep-prefs unexpected: %+v", prefsBody.Prefs)
		}

		// POST /admin/api/libraries/sweep targeting unionShort & member1Short ONLY (must NOT hit WebDAV member2!).
		member2Hits.Store(0)
		wSweep := doReq(t, "owner", http.MethodPost, "/admin/api/libraries/sweep", map[string]any{
			"libraryIds": []string{unionShort},
			"overrides": map[string]any{
				unionShort: map[string]any{
					"scanMemberLibraryIds": []string{m1Short},
					"extractLocalCover":    true,
					"extractRemoteCover":   false,
				},
			},
			"remember": true,
		}, http.StatusAccepted)
		assertNoLegacyLeak(t, "POST /admin/api/libraries/sweep", wSweep.Body.String())
		var sweepResp struct {
			Started int      `json:"started"`
			RunIDs  []string `json:"runIds"`
		}
		if err := json.Unmarshal(wSweep.Body.Bytes(), &sweepResp); err != nil || sweepResp.Started != 1 || len(sweepResp.RunIDs) != 1 {
			t.Fatalf("unexpected sweep start: %s", wSweep.Body.String())
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			runs, err := store.PipelineRuns(ctx, 20)
			if err != nil {
				t.Fatal(err)
			}
			var found *database.PipelineRun
			for i := range runs {
				if runs[i].ID == sweepResp.RunIDs[0] {
					found = &runs[i]
					break
				}
			}
			if found != nil && found.Status != "queued" && found.Status != "running" {
				if found.Status != "success" {
					t.Fatalf("union sweep failed: %+v", found)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for union sweep run %s", sweepResp.RunIDs[0])
			}
			time.Sleep(20 * time.Millisecond)
		}
		if hits := member2Hits.Load(); hits != 0 {
			t.Fatalf("union sweep filtered to member1Short unexpectedly touched WebDAV member2 %d times", hits)
		}

		// PUT /admin/api/libraries/{unionShort}/schedule & GET /admin/api/schedules
		doReq(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionShort+"/schedule", map[string]any{
			"enabled":              true,
			"frequency":            "daily",
			"timeOfDay":            "03:15",
			"scanMemberLibraryIds": []string{m2Short},
		}, http.StatusOK)
		wSched := doReq(t, "owner", http.MethodGet, "/admin/api/schedules", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/schedules", wSched.Body.String())
		var schedResp struct {
			Schedules map[string]database.LibrarySchedule `json:"schedules"`
		}
		if err := json.Unmarshal(wSched.Body.Bytes(), &schedResp); err != nil {
			t.Fatal(err)
		}
		uSched, ok := schedResp.Schedules[unionShort]
		if !ok || uSched.LibraryID != unionShort || len(uSched.ScanMemberLibraryIDs) != 1 || uSched.ScanMemberLibraryIDs[0] != m2Short {
			t.Fatalf("GET /admin/api/schedules unexpected: %+v", schedResp.Schedules)
		}

		// PUT /admin/api/libraries/{saShort}/metadata-sources & GET /admin/api/metadata/overview
		doReq(t, "owner", http.MethodPut, "/admin/api/libraries/"+saShort+"/metadata-sources", map[string]any{
			"sourceIds": []string{extmeta.TargetSourceBangumi},
		}, http.StatusOK)
		wOverview := doReq(t, "owner", http.MethodGet, "/admin/api/metadata/overview", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/metadata/overview", wOverview.Body.String())
		var ovResp struct {
			LibraryChains      map[string][]database.LibraryMetadataSource   `json:"libraryChains"`
			LibraryChainStates map[string]database.LibraryMetadataChainState `json:"libraryChainStates"`
		}
		if err := json.Unmarshal(wOverview.Body.Bytes(), &ovResp); err != nil {
			t.Fatal(err)
		}
		if chain, ok := ovResp.LibraryChains[saShort]; !ok || len(chain) != 1 || chain[0].LibraryID != saShort {
			t.Fatalf("overview libraryChains missing TSID key %q: %+v", saShort, ovResp.LibraryChains)
		}
		if st, ok := ovResp.LibraryChainStates[saShort]; !ok || st.LibraryID != saShort {
			t.Fatalf("overview libraryChainStates missing TSID key %q: %+v", saShort, ovResp.LibraryChainStates)
		}

		// PUT /admin/api/users/{id} & PUT /admin/api/me/preferences using ONLY 13-char TSIDs (0 FK 500s!)
		wUserUpd := doReq(t, "owner", http.MethodPut, "/admin/api/users/"+readerUser.ID, map[string]any{
			"allLibraries":      false,
			"allowedLibraryIds": []string{saShort, unionShort},
		}, http.StatusOK)
		assertNoLegacyLeak(t, "PUT /admin/api/users/{id}", wUserUpd.Body.String())
		var updatedUser database.User
		if err := json.Unmarshal(wUserUpd.Body.Bytes(), &updatedUser); err != nil {
			t.Fatal(err)
		}
		if len(updatedUser.AllowedLibraryIDs) != 2 {
			t.Fatalf("updated user allowedLibraryIds = %v, want 2", updatedUser.AllowedLibraryIDs)
		}
		for _, lid := range updatedUser.AllowedLibraryIDs {
			assertTSID(t, "updatedUser.allowedLibraryIds[]", lid)
		}

		wMyPref := doReq(t, "cp2reader", http.MethodPut, "/admin/api/me/preferences", map[string]any{
			"hiddenLibraryIds": []string{saShort},
		}, http.StatusOK)
		assertNoLegacyLeak(t, "PUT /admin/api/me/preferences", wMyPref.Body.String())
		var prefOut struct {
			HiddenLibraryIDs []string `json:"hiddenLibraryIds"`
		}
		if err := json.Unmarshal(wMyPref.Body.Bytes(), &prefOut); err != nil {
			t.Fatal(err)
		}
		if len(prefOut.HiddenLibraryIDs) != 1 || prefOut.HiddenLibraryIDs[0] != saShort {
			t.Fatalf("PUT /admin/api/me/preferences hiddenLibraryIds = %v, want [%s]", prefOut.HiddenLibraryIDs, saShort)
		}

		// PUT/GET /admin/api/cd2-watch with 13-char TSID libraryId
		doReq(t, "owner", http.MethodPut, "/admin/api/cd2-watch", map[string]any{
			"enabled": false,
			"baseUrl": "",
			"mappings": []map[string]any{
				{"cd2Prefix": "/115/comics", "libraryId": saShort},
			},
		}, http.StatusOK)
		wCD2 := doReq(t, "owner", http.MethodGet, "/admin/api/cd2-watch", nil, http.StatusOK)
		assertNoLegacyLeak(t, "GET /admin/api/cd2-watch", wCD2.Body.String())
		var cd2Resp struct {
			Mappings []database.CD2WatchMapping `json:"mappings"`
		}
		if err := json.Unmarshal(wCD2.Body.Bytes(), &cd2Resp); err != nil {
			t.Fatal(err)
		}
		if len(cd2Resp.Mappings) != 1 || cd2Resp.Mappings[0].LibraryID != saShort {
			t.Fatalf("GET /admin/api/cd2-watch mappings = %+v, want libraryId=%s", cd2Resp.Mappings, saShort)
		}
		storedCD2, err := store.GetCD2WatchConfig(ctx)
		if err != nil || len(storedCD2.Mappings) != 1 || storedCD2.Mappings[0].LibraryID != oldLibSA {
			t.Fatalf("stored CD2 mapping should persist internal ID %q, got %+v (err=%v)", oldLibSA, storedCD2.Mappings, err)
		}
	})

	// =========================================================================
	// 4. Kobo New/Legacy TSID Split, Zero Aliases for New Books/Uploads, Anti-404 Delete.
	// =========================================================================
	t.Run("kobo_new_vs_legacy_tsid_sync_and_delete", func(t *testing.T) {
		wDev := doReq(t, "owner", http.MethodPost, "/admin/api/me/kobo/devices", map[string]any{"name": "CP2 Kobo"}, http.StatusCreated)
		var devResp struct {
			ID      string `json:"id"`
			SyncURL string `json:"syncUrl"`
		}
		if err := json.Unmarshal(wDev.Body.Bytes(), &devResp); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(devResp.ID, "kobo_") || !internalid.IsCanonicalTSID(strings.TrimPrefix(devResp.ID, "kobo_")) {
			t.Fatalf("new KoboDevice ID = %q, want kobo_<13-char TSID>", devResp.ID)
		}
		syncPrefix := strings.TrimPrefix(devResp.SyncURL, "http://cp2.example.test")

		// Upload a new EPUB -> must mint pure 13-char TSID.
		uploadRec := uploadMultipartEPUB(t, handler, "owner", pass, koboFixtureEPUB(t))
		if uploadRec.Code != http.StatusCreated {
			t.Fatalf("upload EPUB = %d: %s", uploadRec.Code, uploadRec.Body.String())
		}
		var uploadResp struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(uploadRec.Body.Bytes(), &uploadResp); err != nil {
			t.Fatal(err)
		}
		assertTSID(t, "new KoboUpload.id", uploadResp.ID)

		// Sync device: expect 3 items (legacy 64-char comic -> 32-hex alias; new TSID comic -> 13-char TSID; new TSID upload -> 13-char TSID).
		wSync := doReq(t, "", http.MethodGet, syncPrefix+"/v1/library/sync", nil, http.StatusOK)
		var syncEntries []struct {
			NewEntitlement *struct {
				BookEntitlement struct {
					ID string `json:"Id"`
				} `json:"BookEntitlement"`
			} `json:"NewEntitlement"`
		}
		if err := json.Unmarshal(wSync.Body.Bytes(), &syncEntries); err != nil {
			t.Fatal(err)
		}
		gotIDs := make(map[string]bool)
		for _, entry := range syncEntries {
			if entry.NewEntitlement != nil {
				gotIDs[entry.NewEntitlement.BookEntitlement.ID] = true
			}
		}
		legacyComicAlias := database.KoboAliasID("comic", oldBook64)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(legacyComicAlias) {
			t.Fatalf("legacy comic alias = %q, want 32-char lowercase hex", legacyComicAlias)
		}
		for _, want := range []string{legacyComicAlias, newBookTSID, uploadResp.ID} {
			if !gotIDs[want] {
				t.Fatalf("Kobo sync missing entitlement %q; got=%v", want, gotIDs)
			}
		}

		// Verify kobo_item_aliases has ONLY 1 row (the legacy 64-char comic); 0 rows for new TSID comic and new TSID upload!
		var aliasCount int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_item_aliases`).Scan(&aliasCount); err != nil {
			t.Fatal(err)
		}
		if aliasCount != 1 {
			t.Fatalf("kobo_item_aliases count = %d, want 1 (only legacy comic)", aliasCount)
		}

		// Metadata lookup via 13-char TSID works for both new comic and new upload.
		doReq(t, "", http.MethodGet, syncPrefix+"/v1/library/"+newBookTSID+"/metadata", nil, http.StatusOK)
		doReq(t, "", http.MethodGet, syncPrefix+"/v1/library/"+uploadResp.ID+"/metadata", nil, http.StatusOK)

		// On-device DELETE using 13-char TSID succeeds (204) for BOTH new comic and new upload (no 404!).
		doReq(t, "", http.MethodDelete, syncPrefix+"/v1/library/"+newBookTSID, nil, http.StatusNoContent)
		doReq(t, "", http.MethodDelete, syncPrefix+"/v1/library/"+uploadResp.ID, nil, http.StatusNoContent)

		wDismissed := doReq(t, "owner", http.MethodGet, "/admin/api/me/kobo/devices/"+devResp.ID+"/dismissed", nil, http.StatusOK)
		var dismissedResp struct {
			Items []struct {
				ItemType string `json:"itemType"`
				ItemID   string `json:"itemId"`
			} `json:"items"`
		}
		if err := json.Unmarshal(wDismissed.Body.Bytes(), &dismissedResp); err != nil {
			t.Fatal(err)
		}
		if len(dismissedResp.Items) != 2 {
			t.Fatalf("dismissed list count = %d, want 2: %+v", len(dismissedResp.Items), dismissedResp.Items)
		}

		// Restore both dismissed items using their 13-char TSIDs.
		wRestore := doReq(t, "owner", http.MethodPost, "/admin/api/me/kobo/devices/"+devResp.ID+"/dismissed/restore", map[string]any{
			"items": []map[string]string{
				{"itemType": "comic", "itemId": newBookTSID},
				{"itemType": "upload", "itemId": uploadResp.ID},
			},
		}, http.StatusOK)
		var restoreResp struct {
			RestoredCount int `json:"restoredCount"`
		}
		if err := json.Unmarshal(wRestore.Body.Bytes(), &restoreResp); err != nil || restoreResp.RestoredCount != 2 {
			t.Fatalf("dismissed restore = %s, want restoredCount=2", wRestore.Body.String())
		}
	})

	// =========================================================================
	// 5. Runtime client_settings canonicalization, merge, sensitive-word exemption & dual-delete.
	// =========================================================================
	t.Run("runtime_client_settings_merge_and_dual_delete", func(t *testing.T) {
		oldWebKey := "webui.reader.series." + longLegacySeriesID
		oldAndKey := "android.reader.series." + longLegacySeriesID
		oldEinkKey := "android.reader.eink.series." + longLegacySeriesID
		canonWebKey := "webui.reader.series." + longSeriesShort
		canonAndKey := "android.reader.series." + longSeriesShort
		canonEinkKey := "android.reader.eink.series." + longSeriesShort

		for _, k := range []string{canonWebKey, canonAndKey, canonEinkKey} {
			if len(k) > 51 {
				t.Fatalf("canonical key %q length = %d, want <= 51", k, len(k))
			}
		}

		// Seed pre-existing legacy long keys in client_settings (simulating unmigrated client).
		execSQL(`INSERT INTO client_settings(user_id,key,value,allow_unauthenticated,updated_at) VALUES
(?,?,?,0,?),(?,?,?,0,?),(?,?,?,0,?)`,
			database.PrimaryAdminUserID, oldWebKey, `{"legacyOnly":"keep","mode":"OLD"}`, now,
			database.PrimaryAdminUserID, oldAndKey, `{"legacyZoom":1.5,"direction":"ltr"}`, now,
			database.PrimaryAdminUserID, oldEinkKey, `{"contrast":3,"direction":"ltr"}`, now)

		// PATCH using legacy >260-char keys containing "token"/"password" -> canonicalizes, merges & deletes old keys atomically.
		doReq(t, "owner", http.MethodPatch, "/api/v1/client-settings/user", map[string]any{
			oldWebKey:  map[string]any{"changes": map[string]any{"mode": "NEW"}},
			oldAndKey:  map[string]any{"value": map[string]any{"direction": "rtl"}},
			oldEinkKey: map[string]any{"changes": map[string]any{"direction": "rtl"}},
		}, http.StatusNoContent)

		wList := doReq(t, "owner", http.MethodGet, "/api/v1/client-settings/user/list", nil, http.StatusOK)
		var settings map[string]struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(wList.Body.Bytes(), &settings); err != nil {
			t.Fatal(err)
		}
		for _, oldK := range []string{oldWebKey, oldAndKey, oldEinkKey} {
			if _, exists := settings[oldK]; exists {
				t.Fatalf("legacy client_settings key %q was not cleaned up after PATCH", oldK)
			}
		}
		var webVal map[string]string
		if err := json.Unmarshal([]byte(settings[canonWebKey].Value), &webVal); err != nil || webVal["legacyOnly"] != "keep" || webVal["mode"] != "NEW" {
			t.Fatalf("canonical webui setting = %q, want merged legacyOnly=keep + mode=NEW", settings[canonWebKey].Value)
		}
		var andVal map[string]any
		if err := json.Unmarshal([]byte(settings[canonAndKey].Value), &andVal); err != nil || andVal["legacyZoom"] != 1.5 || andVal["direction"] != "rtl" {
			t.Fatalf("canonical android setting = %q, want merged legacyZoom=1.5 + direction=rtl", settings[canonAndKey].Value)
		}
		var einkVal map[string]any
		if err := json.Unmarshal([]byte(settings[canonEinkKey].Value), &einkVal); err != nil || einkVal["contrast"] != float64(3) || einkVal["direction"] != "rtl" {
			t.Fatalf("canonical eink setting = %q, want merged contrast=3 + direction=rtl", settings[canonEinkKey].Value)
		}

		// Re-seed old legacy rows alongside canonical keys and verify DELETE & PATCH(value:null) dual-delete both atomically.
		execSQL(`INSERT INTO client_settings(user_id,key,value,allow_unauthenticated,updated_at) VALUES
(?,?,?,0,?),(?,?,?,0,?)`,
			database.PrimaryAdminUserID, oldWebKey, `{"stale":true}`, now,
			database.PrimaryAdminUserID, oldAndKey, `{"stale":true}`, now)

		doReq(t, "owner", http.MethodDelete, "/api/v1/client-settings/user", []string{canonWebKey}, http.StatusNoContent)
		doReq(t, "owner", http.MethodPatch, "/api/v1/client-settings/user", map[string]any{
			canonAndKey: map[string]any{"value": nil},
		}, http.StatusNoContent)

		var remaining int
		if err := store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM client_settings WHERE user_id=? AND key IN (?,?,?,?)`,
			database.PrimaryAdminUserID, canonWebKey, oldWebKey, canonAndKey, oldAndKey).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Fatalf("expected 0 remaining rows after dual-delete, got %d", remaining)
		}
	})

	// =========================================================================
	// 6. Final Admin DELETE /admin/api/libraries/{shortLibID} (0 FK 500s).
	// =========================================================================
	t.Run("admin_delete_legacy_library_by_short_id", func(t *testing.T) {
		doReq(t, "owner", http.MethodDelete, "/admin/api/libraries/"+saShort, nil, http.StatusNoContent)
		if _, err := store.LibraryBasic(ctx, oldLibSA); err == nil {
			t.Fatalf("expected legacy library %s to be deleted after DELETE by TSID %s", oldLibSA, saShort)
		}
	})
}

func uploadMultipartEPUB(t *testing.T, handler http.Handler, user, pass string, epubData []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	boundary := "cp2-kobo-upload-boundary"
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	fmt.Fprintf(&buf, "Content-Disposition: form-data; name=\"file\"; filename=\"cp2-sample.epub\"\r\n")
	fmt.Fprintf(&buf, "Content-Type: application/epub+zip\r\n\r\n")
	buf.Write(epubData)
	fmt.Fprintf(&buf, "\r\n--%s--\r\n", boundary)

	req := httptest.NewRequest(http.MethodPost, "/admin/api/kobo-send/upload", &buf)
	req.Host = "cp2.example.test"
	req.RemoteAddr = "127.0.0.1:25600"
	req.SetBasicAuth(user, pass)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}
