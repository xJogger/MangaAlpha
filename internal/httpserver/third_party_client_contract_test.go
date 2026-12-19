package httpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const thirdPartyContractPassword = "ContractTestPass123!"

// byteReadTrap wraps a WebDAV httptest.Server serving valid comic/ebook archives
// while acting as a deterministic, -race-safe Go-layer Byte-Read Trap.
// Whenever a trapped path is touched while armed, it records the full violation
// (HTTP method, path, Range header, stack) and increments the atomic hit counter.
type byteReadTrap struct {
	server *httptest.Server

	armed      atomic.Bool
	totalHits  atomic.Int64
	mu         sync.Mutex
	files      map[string][]byte
	pathHits   map[string]int64
	violations []string
}

func newByteReadTrap(t *testing.T, files map[string][]byte) *byteReadTrap {
	t.Helper()
	trap := &byteReadTrap{
		files:    make(map[string][]byte, len(files)),
		pathHits: make(map[string]int64, len(files)),
	}
	for k, v := range files {
		trap.files[k] = bytes.Clone(v)
	}
	trap.armed.Store(true)
	trap.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trap.totalHits.Add(1)
		trap.mu.Lock()
		trap.pathHits[r.URL.Path]++
		if trap.armed.Load() {
			trap.violations = append(trap.violations, fmt.Sprintf(
				"method=%s path=%s range=%q\n%s",
				r.Method, r.URL.Path, r.Header.Get("Range"), string(debug.Stack()),
			))
		}
		payload, ok := trap.files[r.URL.Path]
		trap.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(payload))
	}))
	t.Cleanup(trap.server.Close)
	return trap
}

func (tr *byteReadTrap) arm()    { tr.armed.Store(true) }
func (tr *byteReadTrap) disarm() { tr.armed.Store(false) }

func (tr *byteReadTrap) hits() int64 { return tr.totalHits.Load() }

func (tr *byteReadTrap) hitsFor(path string) int64 {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.pathHits[path]
}

func (tr *byteReadTrap) assertZeroReads(t *testing.T, stage string) {
	t.Helper()
	tr.mu.Lock()
	v := slices.Clone(tr.violations)
	tr.mu.Unlock()
	if tr.hits() != 0 || len(v) != 0 {
		t.Fatalf("BYTE-READ TRAP TRIGGERED during %s: hits=%d violations=%v", stage, tr.hits(), v)
	}
}

func (tr *byteReadTrap) assertZeroPathReads(t *testing.T, path, stage string) {
	t.Helper()
	if got := tr.hitsFor(path); got != 0 {
		t.Fatalf("BYTE-READ TRAP TRIGGERED for %s during %s: hits=%d", path, stage, got)
	}
}

type thirdPartyContractFixture struct {
	t      *testing.T
	dir    string
	store  *database.Store
	server *Server
	thumbs *thumbnail.Service
	kobo   *kobo.Service
	diag   *diagnostics.Recorder
	logBuf *syncBuffer
	trap   *byteReadTrap
	wdAcct database.WebDAVAccount
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newThirdPartyContractFixture(t *testing.T, trapFiles map[string][]byte) *thirdPartyContractFixture {
	t.Helper()
	dir := t.TempDir()
	ctx := t.Context()

	store, err := database.OpenTestStore(t, filepath.Join(dir, "contract.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.ClaimAdmin(ctx, "owner", thirdPartyContractPassword); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if err := store.SetSetting(ctx, kobo.SettingAutoPreconvertEnabled, "false"); err != nil {
		t.Fatalf("disable kobo auto preconvert: %v", err)
	}

	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	diagRec, err := diagnostics.New(filepath.Join(dir, "diag"), true)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	client115 := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	archSvc := archive.NewServiceWithWebDAV(store, client115, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)

	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)

	koboSvc, err := kobo.NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatalf("kobo.NewService: %v", err)
	}
	t.Cleanup(koboSvc.Close)

	srv := New(store, client115, nil, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, nil).
		WithKobo(koboSvc).
		WithDiagnostics(diagRec)
	t.Cleanup(srv.CloseSSE)

	var trap *byteReadTrap
	var wdAcct database.WebDAVAccount
	if len(trapFiles) > 0 {
		trap = newByteReadTrap(t, trapFiles)
		wdAcct, err = store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
			WebDAVAccount: database.WebDAVAccount{
				Name:          "ContractTrapDAV",
				BaseURL:       trap.server.URL,
				RatePerSecond: 100,
			},
		}, false)
		if err != nil {
			t.Fatalf("UpsertWebDAVAccount: %v", err)
		}
	}
	t.Cleanup(wdMgr.Close)

	return &thirdPartyContractFixture{
		t:      t,
		dir:    dir,
		store:  store,
		server: srv,
		thumbs: thumbSvc,
		kobo:   koboSvc,
		diag:   diagRec,
		logBuf: logBuf,
		trap:   trap,
		wdAcct: wdAcct,
	}
}

func (f *thirdPartyContractFixture) execSQL(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.DB().ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatalf("execSQL(%s): %v", query, err)
	}
}

func (f *thirdPartyContractFixture) countTableWhere(table, where string, args ...any) int {
	f.t.Helper()
	q := "SELECT count(*) FROM " + table
	if where != "" {
		q += " WHERE " + where
	}
	var n int
	if err := f.store.DB().QueryRowContext(f.t.Context(), q, args...).Scan(&n); err != nil {
		f.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func (f *thirdPartyContractFixture) serve(method, target, user, pass string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, target, body)
	req.Host = "bookshelf.example.test"
	req.RemoteAddr = "127.0.0.1:43210"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, req)
	return w
}

func (f *thirdPartyContractFixture) seedTrapWebDAVLibrary(libID, name, rootPath string) {
	f.t.Helper()
	if err := f.store.UpsertLibrary(f.t.Context(), database.Library{
		ID:              libID,
		Name:            name,
		ProviderType:    database.ProviderWebDAV,
		WebDAVAccountID: f.wdAcct.ID,
		RootCID:         "webdav:" + libID,
		RootPath:        rootPath,
		Enabled:         true,
	}); err != nil {
		f.t.Fatalf("UpsertLibrary(%s): %v", libID, err)
	}
}

func (f *thirdPartyContractFixture) seedSeriesBook(libID, seriesID, seriesName, bookID, bookName, fileID string, size int) {
	f.t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.execSQL(`
INSERT OR IGNORE INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`, seriesID, libID, "cid-"+seriesID, seriesName, seriesName, now, now)
	f.execSQL(`
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',1,?,?,'scan')`, bookID, seriesID, libID, fileID, "cid-"+seriesID, bookName, size, now, now)
	f.execSQL(`UPDATE series SET books_count=(SELECT count(*) FROM books WHERE series_id=?) WHERE id=?`, seriesID, seriesID)
}

func makeContractCBZ(t *testing.T, pages int) []byte {
	t.Helper()
	entries := make(map[string][]byte, pages)
	for i := 1; i <= pages; i++ {
		entries[fmt.Sprintf("%03d.png", i)] = makeTestPNGBytes(t, uint8(30*i), 110, 200)
	}
	return makeCBZBytes(t, entries)
}

// ============================================================================
// Suite 1: KMReader Stateful Auth Singleflight, Session Slot Reuse & API Keys
// ============================================================================

func TestThirdPartyClientKMReaderAuthSingleflightAndAPIKeys(t *testing.T) {
	t.Parallel()
	f := newThirdPartyContractFixture(t, nil)
	handler := f.server.Handler()

	// 1. Cold-start concurrent Basic Auth from 16 goroutines with same account + device UA:
	//    password verification & implicit session mint coalesce via singleflight ->
	//    every goroutine gets 200 OK with the EXACT SAME X-Auth-Token, and auth_sessions has 1 row.
	const workers = 16
	const uaPad = "KMReader/2.1 (iPad; iPadOS 18.0)"
	const devPad = "kmreader-ipad-slot-1"

	tokens := make([]string, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
			req.RemoteAddr = "10.10.0.11:50000"
			req.SetBasicAuth("owner", thirdPartyContractPassword)
			req.Header.Set("User-Agent", uaPad)
			req.Header.Set("X-FK115-Device-Id", devPad)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				errs[idx] = fmt.Errorf("worker %d status=%d body=%s", idx, w.Code, w.Body.String())
				return
			}
			tokens[idx] = w.Header().Get("X-Auth-Token")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
		if tokens[i] == "" {
			t.Fatalf("worker %d returned empty X-Auth-Token", i)
		}
		if tokens[i] != tokens[0] {
			t.Fatalf("concurrent Basic Auth minted divergent tokens: worker[0]=%q vs worker[%d]=%q", tokens[0], i, tokens[i])
		}
	}
	tokPad := tokens[0]
	if n := f.countTableWhere("auth_sessions", ""); n != 1 {
		t.Fatalf("expected strictly 1 auth_sessions row after %d concurrent cold Basic Auth calls, got %d", workers, n)
	}

	// 2. 20 sequential requests from the same device reuse the exact same slot (auth_sessions stays 1).
	for i := range 20 {
		var w *httptest.ResponseRecorder
		switch i % 3 {
		case 0:
			// Basic Auth with empty X-Auth-Token (KMReader polling style)
			w = f.serve(http.MethodGet, "/api/v2/users/me", "owner", thirdPartyContractPassword, nil, map[string]string{
				"User-Agent":        uaPad,
				"X-FK115-Device-Id": devPad,
				"X-Auth-Token":      "",
			})
		case 1:
			// X-Auth-Token reuse
			w = f.serve(http.MethodGet, "/api/v2/users/me", "", "", nil, map[string]string{
				"User-Agent":        uaPad,
				"X-FK115-Device-Id": devPad,
				"X-Auth-Token":      tokPad,
			})
		default:
			// Cookie reuse with remember-me echoes active session token without adding auth_sessions rows
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
			req.Header.Set("User-Agent", uaPad)
			req.Header.Set("X-FK115-Device-Id", devPad)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tokPad})
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, req)
		}
		if w.Code != http.StatusOK {
			t.Fatalf("sequential iter %d status=%d body=%s", i, w.Code, w.Body.String())
		}
		if got := w.Header().Get("X-Auth-Token"); got != tokPad {
			t.Fatalf("sequential iter %d X-Auth-Token=%q, want reused %q", i, got, tokPad)
		}
	}
	if n := f.countTableWhere("auth_sessions", ""); n != 1 {
		t.Fatalf("auth_sessions grew during 20 same-device requests: got %d, want strictly 1", n)
	}

	// 3. Another device UA gets an independent session slot without evicting the first device.
	const uaPhone = "KMReader/2.1 (iPhone; iOS 18.0)"
	wPhone := f.serve(http.MethodGet, "/api/v2/users/me", "owner", thirdPartyContractPassword, nil, map[string]string{
		"User-Agent":        uaPhone,
		"X-FK115-Device-Id": "kmreader-iphone-slot-2",
	})
	if wPhone.Code != http.StatusOK {
		t.Fatalf("second device /users/me status=%d body=%s", wPhone.Code, wPhone.Body.String())
	}
	tokPhone := wPhone.Header().Get("X-Auth-Token")
	if tokPhone == "" || tokPhone == tokPad {
		t.Fatalf("second device got invalid or colliding token: phone=%q pad=%q", tokPhone, tokPad)
	}
	if n := f.countTableWhere("auth_sessions", ""); n != 2 {
		t.Fatalf("expected 2 independent auth_sessions rows, got %d", n)
	}
	for label, tok := range map[string]string{"iPad": tokPad, "iPhone": tokPhone} {
		wCheck := f.serve(http.MethodGet, "/api/v1/libraries", "", "", nil, map[string]string{"X-Auth-Token": tok})
		if wCheck.Code != http.StatusOK {
			t.Fatalf("device %s token was unexpectedly evicted: status=%d body=%s", label, wCheck.Code, wCheck.Body.String())
		}
	}

	// 4. Apple re-login creates two API Keys with identical comment: both succeed (201 Created) and coexist.
	type apiKeyResp struct {
		ID      string `json:"id"`
		Key     string `json:"key"`
		Comment string `json:"comment"`
	}
	createSameCommentKey := func(attempt int) apiKeyResp {
		t.Helper()
		w := f.serve(http.MethodPost, "/api/v2/users/me/api-keys", "owner", thirdPartyContractPassword,
			strings.NewReader(`{"comment":"KMReader Apple ReLogin"}`),
			map[string]string{"Content-Type": "application/json", "User-Agent": uaPad},
		)
		if w.Code != http.StatusCreated {
			t.Fatalf("attempt %d POST /api/v2/users/me/api-keys status=%d body=%s, want 201", attempt, w.Code, w.Body.String())
		}
		var out apiKeyResp
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal key %d: %v", attempt, err)
		}
		if out.ID == "" || !strings.HasPrefix(out.Key, "fk115_") || out.Comment != "KMReader Apple ReLogin" {
			t.Fatalf("unexpected api key payload #%d: %+v", attempt, out)
		}
		return out
	}
	key1 := createSameCommentKey(1)
	key2 := createSameCommentKey(2)
	if key1.ID == key2.ID || key1.Key == key2.Key {
		t.Fatalf("duplicate-comment API keys must have distinct IDs and keys: k1=%+v k2=%+v", key1, key2)
	}
	for label, rawKey := range map[string]string{"key1": key1.Key, "key2": key2.Key} {
		w := f.serve(http.MethodGet, "/api/v2/users/me", "", "", nil, map[string]string{"X-API-Key": rawKey})
		if w.Code != http.StatusOK {
			t.Fatalf("%s failed to authenticate after coexistence check: status=%d body=%s", label, w.Code, w.Body.String())
		}
	}
	wList := f.serve(http.MethodGet, "/api/v2/users/me/api-keys", "", "", nil, map[string]string{"X-Auth-Token": tokPad})
	if wList.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/users/me/api-keys status=%d", wList.Code)
	}
	var listed []apiKeyResp
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 {
		t.Fatalf("expected 2 coexisting API keys, got %d: %+v", len(listed), listed)
	}
	if strings.Contains(wList.Body.String(), key1.Key) || strings.Contains(wList.Body.String(), key2.Key) {
		t.Fatal("GET /api/v2/users/me/api-keys leaked plaintext API key")
	}
}

// ============================================================================
// Suite 2: KMReader Cover States (404 / 503 Warming / 1x1 PNG / Series Reuse)
//          + All 6 Image/Thumbnail HEAD Endpoints + Byte-Read Trap
// ============================================================================

func TestThirdPartyClientKMReaderCoversHeadAndByteReadTrap(t *testing.T) {
	t.Parallel()
	cbzBytes := makeContractCBZ(t, 2)
	const coldSeriesPath = "/vault/GlassGreenhouse/Vol01.cbz"
	const warmSeriesPath = "/vault/PaperLantern/Vol01.cbz"
	f := newThirdPartyContractFixture(t, map[string][]byte{
		coldSeriesPath: cbzBytes,
		warmSeriesPath: cbzBytes,
	})
	ctx := t.Context()

	f.seedTrapWebDAVLibrary("wd-covers", "Trap Cover Vault", "/vault")
	f.seedSeriesBook("wd-covers", "ser-cold", "GlassGreenhouse", "book-cold", "Vol01.cbz", "/GlassGreenhouse/Vol01.cbz", len(cbzBytes))
	f.seedSeriesBook("wd-covers", "ser-warm", "PaperLantern", "book-warm", "Vol01.cbz", "/PaperLantern/Vol01.cbz", len(cbzBytes))

	col, err := f.store.CreateCollection(ctx, "AllAgesCol", true, []string{"ser-cold"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := f.store.CreateReadList(ctx, "AllAgesRL", "", true, []string{"book-cold"})
	if err != nil {
		t.Fatal(err)
	}

	reqOwner := func(method, target string) *httptest.ResponseRecorder {
		return f.serve(method, target, "owner", thirdPartyContractPassword, nil, map[string]string{
			"User-Agent": "KMReader/2.1",
		})
	}

	// 1. Coverless bare series/book thumbnail -> 404 + Cache-Control: private, no-store (zero unpack!).
	for _, p := range []string{"/api/v1/series/ser-cold/thumbnail", "/api/v1/books/book-cold/thumbnail"} {
		w := reqOwner(http.MethodGet, p)
		if w.Code != http.StatusNotFound ||
			!strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
			w.Header().Get("X-FK115-Cover-Status") != "missing" {
			t.Fatalf("GET %s coverless: status=%d headers=%v", p, w.Code, w.Header())
		}
	}
	f.trap.assertZeroReads(t, "coverless bare series/book thumbnail")

	// 2. ?placeholder=1 -> 200 OK + Cache-Control: private, no-store + 1x1 fully transparent PNG.
	for _, p := range []string{"/api/v1/series/ser-cold/thumbnail?placeholder=1", "/api/v1/books/book-cold/thumbnail?placeholder=1"} {
		w := reqOwner(http.MethodGet, p)
		if w.Code != http.StatusOK ||
			w.Header().Get("Content-Type") != "image/png" ||
			!strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("GET %s placeholder: status=%d headers=%v", p, w.Code, w.Header())
		}
		img, fmtName, err := image.Decode(bytes.NewReader(w.Body.Bytes()))
		if err != nil || fmtName != "png" || img.Bounds().Dx() != 1 || img.Bounds().Dy() != 1 {
			t.Fatalf("GET %s placeholder not 1x1 PNG: fmt=%q bounds=%v err=%v", p, fmtName, img.Bounds(), err)
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0 {
			t.Fatalf("GET %s placeholder pixel alpha=%d, want 0 (transparent)", p, alpha)
		}
	}
	f.trap.assertZeroReads(t, "placeholder=1 transparent 1x1 PNG")

	// 3. External cover warming -> 503 Service Unavailable + Retry-After + X-FK115-Cover-Status: warming.
	f.execSQL(`
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,ext_cover_url,cover_source,updated_at)
VALUES('ser-warm','ext-src-1','ext-entry-1','https://covers.example.test/paper-lantern.jpg','external',CURRENT_TIMESTAMP)`)
	releaseWarm := make(chan struct{})
	defer func() {
		select {
		case <-releaseWarm:
		default:
			close(releaseWarm)
		}
	}()
	warmPNG := makeTestPNGBytes(t, 90, 140, 210)
	f.thumbs.SetExternalCoverFetcher(func(ctx context.Context, _, _, _ string) ([]byte, string, error) {
		select {
		case <-releaseWarm:
			return warmPNG, "image/png", nil
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	})
	wWarm := reqOwner(http.MethodGet, "/api/v1/series/ser-warm/thumbnail?defer=1")
	if wWarm.Code != http.StatusServiceUnavailable ||
		wWarm.Header().Get("Retry-After") == "" ||
		wWarm.Header().Get("X-FK115-Cover-Status") != "warming" ||
		!strings.Contains(wWarm.Header().Get("Cache-Control"), "no-store") ||
		wWarm.Body.Len() != 0 {
		t.Fatalf("warming external cover response: status=%d headers=%v bodyLen=%d", wWarm.Code, wWarm.Header(), wWarm.Body.Len())
	}
	close(releaseWarm)
	// Wait until background warming writes the external cover so cleanup finishes cleanly.
	warmed := false
	lastCode := 0
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		wAfter := reqOwner(http.MethodGet, "/api/v1/series/ser-warm/thumbnail?defer=1")
		lastCode = wAfter.Code
		if wAfter.Code == http.StatusOK {
			warmed = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !warmed {
		t.Fatalf("timed out waiting for ser-warm external cover to settle to 200 OK (last=%d)", lastCode)
	}
	f.trap.assertZeroReads(t, "external cover warming 503 + background finish")

	// 4. All 6 image/thumbnail endpoints HEAD on cold archive: empty body, zero progress, zero byte reads!
	allSixHeadPaths := []string{
		"/api/v1/series/ser-cold/thumbnail",
		"/api/v1/books/book-cold/thumbnail",
		"/api/v1/collections/" + col.ID + "/thumbnail",
		"/api/v1/readlists/" + rl.ID + "/thumbnail",
		"/api/v1/books/book-cold/pages/1",
		"/api/v1/books/book-cold/pages/1/thumbnail",
	}
	for _, p := range allSixHeadPaths {
		w := reqOwner(http.MethodHead, p)
		if w.Body.Len() != 0 {
			t.Fatalf("cold HEAD %s wrote %d body bytes, want 0", p, w.Body.Len())
		}
		if strings.HasSuffix(p, "/pages/1") {
			if w.Code != http.StatusOK {
				t.Fatalf("cold HEAD %s status=%d, want 200", p, w.Code)
			}
		} else if w.Code != http.StatusNotFound {
			t.Fatalf("cold HEAD %s status=%d, want 404", p, w.Code)
		}
	}
	f.trap.assertZeroReads(t, "all 6 HEAD endpoints on cold archive")
	if n := f.countTableWhere("book_read_progress", ""); n != 0 {
		t.Fatalf("HEAD endpoints unexpectedly created book_read_progress rows: %d", n)
	}
	if n := f.countTableWhere("zip_indexes", ""); n != 0 {
		t.Fatalf("cold thumbnail/HEAD endpoints unexpectedly populated zip_indexes: %d", n)
	}

	// 5. Book without own cover MUST NOT borrow owning series' cached cover (zero unpack!):
	//    bare /books/{id}/thumbnail returns 404 missing, ?placeholder=1 returns 1x1 transparent PNG.
	coldBook, err := f.store.BookByID(ctx, "book-cold")
	if err != nil {
		t.Fatal(err)
	}
	var seriesCoverBuf bytes.Buffer
	if err := jpeg.Encode(&seriesCoverBuf, image.NewRGBA(image.Rect(0, 0, 64, 96)), nil); err != nil {
		t.Fatal(err)
	}
	if err := f.thumbs.Generate(ctx, coldBook, seriesCoverBuf.Bytes()); err != nil {
		t.Fatalf("thumbs.Generate: %v", err)
	}
	if n := f.countTableWhere("book_thumbnails", ""); n != 0 {
		t.Fatalf("expected 0 book_thumbnails to prove strict isolation, got %d", n)
	}
	wMissing := reqOwner(http.MethodGet, "/api/v1/books/book-cold/thumbnail")
	if wMissing.Code != http.StatusNotFound || wMissing.Header().Get("X-FK115-Cover-Status") != "missing" {
		t.Fatalf("book without own cover must return 404 missing (never borrow series cover): status=%d headers=%v", wMissing.Code, wMissing.Header())
	}
	wPh := reqOwner(http.MethodGet, "/api/v1/books/book-cold/thumbnail?placeholder=1")
	if wPh.Code != http.StatusOK || wPh.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("book without own cover ?placeholder=1: status=%d headers=%v", wPh.Code, wPh.Header())
	}
	// Repeat HEAD endpoints while only series cover exists: book thumbnail & page thumbnail stay 404.
	for _, p := range allSixHeadPaths {
		w := reqOwner(http.MethodHead, p)
		if w.Body.Len() != 0 {
			t.Fatalf("series-only-cover HEAD %s wrote %d body bytes, want 0", p, w.Body.Len())
		}
		if strings.HasSuffix(p, "/pages/1/thumbnail") || strings.HasSuffix(p, "/books/book-cold/thumbnail") {
			if w.Code != http.StatusNotFound {
				t.Fatalf("series-only-cover HEAD %s status=%d, want 404", p, w.Code)
			}
		} else if w.Code != http.StatusOK {
			t.Fatalf("series-only-cover HEAD %s status=%d, want 200", p, w.Code)
		}
	}
	// Once book's own cached cover exists, GET & HEAD return 200 JPEG with zero unpack!
	if err := f.thumbs.GenerateBookThumbnail(ctx, coldBook, seriesCoverBuf.Bytes()); err != nil {
		t.Fatalf("thumbs.GenerateBookThumbnail: %v", err)
	}
	wOwn := reqOwner(http.MethodGet, "/api/v1/books/book-cold/thumbnail")
	if wOwn.Code != http.StatusOK || wOwn.Header().Get("Content-Type") != "image/jpeg" || wOwn.Body.Len() == 0 {
		t.Fatalf("book thumbnail with own cached cover failed: status=%d headers=%v len=%d", wOwn.Code, wOwn.Header(), wOwn.Body.Len())
	}
	for _, p := range allSixHeadPaths {
		w := reqOwner(http.MethodHead, p)
		if w.Body.Len() != 0 {
			t.Fatalf("warm-cover HEAD %s wrote %d body bytes, want 0", p, w.Body.Len())
		}
		if w.Code != http.StatusOK {
			t.Fatalf("warm-cover HEAD %s status=%d, want 200", p, w.Code)
		}
	}
	f.trap.assertZeroReads(t, "book cover isolation + own cached cover + warm HEAD on all 6 endpoints")
	if n := f.countTableWhere("book_read_progress", ""); n != 0 {
		t.Fatalf("HEAD endpoints wrote book_read_progress: %d", n)
	}
	if n := f.countTableWhere("zip_indexes", ""); n != 0 {
		t.Fatalf("book cover isolation + HEAD populated zip_indexes: %d", n)
	}

	// 6. Trap Self-Test: disarm fail-fast and perform an explicit reader page read;
	//    confirm the Byte-Read Trap genuinely fires (>0 hits) on real reading!
	f.trap.disarm()
	wRealRead := reqOwner(http.MethodGet, "/api/v1/books/book-cold/pages/1")
	if wRealRead.Code != http.StatusOK || wRealRead.Body.Len() == 0 {
		t.Fatalf("explicit reader GET /pages/1 failed: status=%d len=%d", wRealRead.Code, wRealRead.Body.Len())
	}
	if hits := f.trap.hitsFor(coldSeriesPath); hits == 0 {
		t.Fatalf("trap self-test failed: explicit GET /pages/1 recorded 0 hits on %s", coldSeriesPath)
	}
}

// ============================================================================
// Suite 3: KMReader Multi-Field Sort, Dual-User Filter Isolation (complete /
//          ageRating / readDate), PDF mediaProfile & releaseDate Sanitization
// ============================================================================

func TestThirdPartyClientKMReaderMultiSortUserFiltersPDFAndReleaseDate(t *testing.T) {
	t.Parallel()
	cbzBytes := makeContractCBZ(t, 2)
	f := newThirdPartyContractFixture(t, map[string][]byte{
		"/shelf/Alpha/Vol02.pdf": cbzBytes,
		"/shelf/Alpha/Vol01.cbz": cbzBytes,
		"/shelf/Beta/Vol01.cbz":  cbzBytes,
	})
	ctx := t.Context()

	f.seedTrapWebDAVLibrary("lib-a", "AllAges Shelf A", "/shelf")
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-b", Name: "AllAges Shelf B", ProviderType: database.ProviderLocal, RootPath: filepath.Join(f.dir, "lib-b"), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	userA, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "alice", Password: thirdPartyContractPassword, AllLibraries: false, AllowedLibraryIDs: []string{"lib-a"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	userB, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "bob", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetUserShowNSFW(ctx, userB.ID, true); err != nil {
		t.Fatal(err)
	}

	now := "2026-01-10T00:00:00Z"
	f.execSQL(`
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-alpha','lib-a','c1','Alpha Tales','Alpha',2,?,?,'scan'),
('s-beta','lib-a','c2','Beta Sketches','Beta',1,?,?,'scan'),
('s-zero','lib-a','c3','Empty Archive','Empty',0,?,?,'scan'),
('s-restricted','lib-b','c4','Restricted Anthology','Restricted',1,?,?,'scan')`,
		now, now, now, now, now, now, now, now)

	f.execSQL(`
INSERT INTO series_metadata(series_id,title,title_sort,age_rating,total_book_count,is_nsfw,updated_at) VALUES
('s-alpha','Alpha Tales','Alpha Tales',12,2,0,?),
('s-beta','Beta Sketches','Beta Sketches',16,3,0,?),
('s-zero','Empty Archive','Empty Archive',NULL,0,0,?),
('s-restricted','Restricted Anthology','Restricted Anthology',18,1,1,?)`,
		now, now, now, now)

	f.execSQL(`
INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b-alpha-pdf','lib-a','s-alpha','/Alpha/Vol02.pdf','c1','Vol 02.pdf',?,'',2,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z','scan'),
('b-alpha-cbz','lib-a','s-alpha','/Alpha/Vol01.cbz','c1','Vol 01.cbz',?,'',1,'2026-02-03T00:00:00Z','2026-02-03T00:00:00Z','scan'),
('b-beta-cbz','lib-a','s-beta','/Beta/Vol01.cbz','c2','Vol 01.cbz',?,'',1,'2026-02-02T00:00:00Z','2026-02-02T00:00:00Z','scan'),
('b-rest-cbz','lib-b','s-restricted','Restricted/Vol01.cbz','c4','Vol 01.cbz',?,'',1,'2026-02-04T00:00:00Z','2026-02-04T00:00:00Z','scan')`,
		len(cbzBytes), len(cbzBytes), len(cbzBytes), len(cbzBytes))

	// Non-canonical release dates to test strict YYYY-MM-DD / null normalization.
	f.execSQL(`
INSERT INTO book_metadata(book_id,release_date,updated_at) VALUES
('b-alpha-pdf','2021-07',?),
('b-alpha-cbz','2020/02/30',?),
('b-beta-cbz','2023',?)`, now, now, now)
	f.execSQL(`
INSERT INTO series_books_metadata(series_id,release_date,updated_at) VALUES
('s-alpha','2021',?),
('s-beta','not-a-valid-date',?)
ON CONFLICT(series_id) DO UPDATE SET release_date=excluded.release_date`, now, now)

	// Dual-user read progress:
	// - Alice (userA) read s-alpha (b-alpha-pdf) in March 2026 (in-progress).
	// - Bob (userB) completed s-beta (b-beta-cbz) in June 2026 AND s-alpha in July 2026.
	f.execSQL(`
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,read_date,updated_at) VALUES
(?,'b-alpha-pdf','s-alpha',4,0,'2026-03-10T08:00:00Z','2026-03-10T08:00:00Z'),
(?,'b-beta-cbz','s-beta',20,1,'2026-06-15T12:00:00Z','2026-06-15T12:00:00Z'),
(?,'b-alpha-cbz','s-alpha',18,1,'2026-07-20T12:00:00Z','2026-07-20T12:00:00Z')`,
		userA.ID, userB.ID, userB.ID)

	postIDsAs := func(user, endpoint, body string) []string {
		t.Helper()
		w := f.serve(http.MethodPost, endpoint, user, thirdPartyContractPassword, strings.NewReader(body), map[string]string{
			"Content-Type": "application/json",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("%s POST %s status=%d body=%s", user, endpoint, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(page.Content))
		for i, c := range page.Content {
			out[i] = c.ID
		}
		return out
	}

	// 1. Multi-field sort on /api/v1/books and /api/v1/series.
	wMultiBooks := f.serve(http.MethodGet, "/api/v1/books?sort=series,asc&sort=metadata.numberSort,asc", "alice", thirdPartyContractPassword, nil, nil)
	if wMultiBooks.Code != http.StatusOK {
		t.Fatalf("multi-sort /books status=%d body=%s", wMultiBooks.Code, wMultiBooks.Body.String())
	}
	var bookPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(wMultiBooks.Body.Bytes(), &bookPage); err != nil {
		t.Fatal(err)
	}
	gotBooks := make([]string, len(bookPage.Content))
	for i, c := range bookPage.Content {
		gotBooks[i] = c.ID
	}
	if !slices.Equal(gotBooks, []string{"b-alpha-cbz", "b-alpha-pdf", "b-beta-cbz"}) {
		t.Fatalf("multi-sort books = %v, want [b-alpha-cbz b-alpha-pdf b-beta-cbz]", gotBooks)
	}

	wMultiSeries := f.serve(http.MethodGet, "/api/v1/series?sort=booksCount,desc&sort=metadata.titleSort,asc", "alice", thirdPartyContractPassword, nil, nil)
	if wMultiSeries.Code != http.StatusOK {
		t.Fatalf("multi-sort /series status=%d body=%s", wMultiSeries.Code, wMultiSeries.Body.String())
	}
	var serPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(wMultiSeries.Body.Bytes(), &serPage); err != nil {
		t.Fatal(err)
	}
	gotSeries := make([]string, len(serPage.Content))
	for i, c := range serPage.Content {
		gotSeries[i] = c.ID
	}
	if !slices.Equal(gotSeries, []string{"s-alpha", "s-beta", "s-zero"}) {
		t.Fatalf("multi-sort series = %v, want [s-alpha s-beta s-zero]", gotSeries)
	}

	// 2. complete filter (anti-0==0 + per-user library/NSFW scope).
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"complete":{"isTrue":{},"isFalse":null}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice complete=true = %v, want [s-alpha] (excludes 0==0 s-zero and unauthorized s-restricted)", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list?sort=metadata.titleSort,asc", `{"condition":{"complete":{"isTrue":{}}}}`); !slices.Equal(got, []string{"s-alpha", "s-restricted"}) {
		t.Fatalf("bob complete=true = %v, want [s-alpha s-restricted]", got)
	}

	// 3. ageRating filter + null sibling stripping + NSFW isolation.
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"12","isNot":null}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice ageRating=12 = %v, want [s-alpha]", got)
	}
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"18"}}}`); len(got) != 0 {
		t.Fatalf("alice leaked restricted ageRating=18 series: %v", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"18"}}}`); !slices.Equal(got, []string{"s-restricted"}) {
		t.Fatalf("bob ageRating=18 = %v, want [s-restricted]", got)
	}

	// 4. Strict dual-user isolation for readDate & readStatus on both series and books:
	//    Bob's June/July read dates and READ completion MUST NEVER pollute Alice's queries!
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("alice series readDate polluted by bob's progress: %v", got)
	}
	if got := postIDsAs("alice", "/api/v1/books/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("alice books readDate polluted by bob's progress: %v", got)
	}
	if got := postIDsAs("alice", "/api/v1/books/list", `{"condition":{"readStatus":{"operator":"is","value":"READ"}}}`); len(got) != 0 {
		t.Fatalf("alice READ books polluted by bob's completed books: %v", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list?sort=metadata.titleSort,asc", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); !slices.Equal(got, []string{"s-alpha", "s-beta"}) {
		t.Fatalf("bob series readDate after May 2026 = %v, want [s-alpha s-beta]", got)
	}
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"readDate":{"before":"2026-05-01T00:00:00Z"}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice series readDate before May 2026 = %v, want [s-alpha]", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list", `{"condition":{"readDate":{"before":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("bob series readDate polluted by alice's March progress: %v", got)
	}

	// 5. PDF mediaProfile == "PDF", CBZ == "DIVINA", and strict releaseDate sanitization.
	checkBook := func(bookID, wantProfile string, wantDate any) {
		t.Helper()
		w := f.serve(http.MethodGet, "/api/v1/books/"+bookID, "alice", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/%s status=%d", bookID, w.Code)
		}
		var dto struct {
			Media struct {
				MediaProfile string `json:"mediaProfile"`
			} `json:"media"`
			Metadata struct {
				ReleaseDate any `json:"releaseDate"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
			t.Fatal(err)
		}
		if dto.Media.MediaProfile != wantProfile || dto.Metadata.ReleaseDate != wantDate {
			t.Fatalf("book %s: mediaProfile=%q (want %q), releaseDate=%#v (want %#v)",
				bookID, dto.Media.MediaProfile, wantProfile, dto.Metadata.ReleaseDate, wantDate)
		}
	}
	checkBook("b-alpha-pdf", "PDF", "2021-07-01")
	checkBook("b-alpha-cbz", "DIVINA", nil) // "2020/02/30" invalid calendar date -> null
	checkBook("b-beta-cbz", "DIVINA", "2023-01-01")

	checkSeriesRelease := func(seriesID string, wantDate any) {
		t.Helper()
		w := f.serve(http.MethodGet, "/api/v1/series/"+seriesID, "alice", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/series/%s status=%d", seriesID, w.Code)
		}
		var dto struct {
			BooksMetadata struct {
				ReleaseDate any `json:"releaseDate"`
			} `json:"booksMetadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
			t.Fatal(err)
		}
		if dto.BooksMetadata.ReleaseDate != wantDate {
			t.Fatalf("series %s booksMetadata.releaseDate=%#v, want %#v", seriesID, dto.BooksMetadata.ReleaseDate, wantDate)
		}
	}
	checkSeriesRelease("s-alpha", "2021-01-01")
	checkSeriesRelease("s-beta", nil)

	f.trap.assertZeroReads(t, "KMReader multi-sort, filters, PDF profile, and releaseDate sanitization")
}

// ============================================================================
// Suite 4: OPDS v1.2 + PSE & Mihon Zero-Unpack Contracts + Legacy Placeholder
// ============================================================================

func TestThirdPartyClientOPDSAndMihonZeroUnpackContracts(t *testing.T) {
	t.Parallel()
	cbzBytes := makeContractCBZ(t, 2)
	const coldCBZPath = "/opds-vault/WindbellChronicle/Vol01.cbz"
	const coldReadProbePath = "/opds-vault/WindbellChronicle/Vol02.cbz"
	f := newThirdPartyContractFixture(t, map[string][]byte{
		coldCBZPath:       cbzBytes,
		coldReadProbePath: cbzBytes,
	})

	f.seedTrapWebDAVLibrary("wd-opds", "OPDS Trap Library", "/opds-vault")
	f.seedSeriesBook("wd-opds", "ser-opds", "WindbellChronicle", "book-opds-cold", "Vol01.cbz", "/WindbellChronicle/Vol01.cbz", len(cbzBytes))
	f.seedSeriesBook("wd-opds", "ser-opds", "WindbellChronicle", "book-opds-probe", "Vol02.cbz", "/WindbellChronicle/Vol02.cbz", len(cbzBytes))

	reqAs := func(ua, target string) *httptest.ResponseRecorder {
		return f.serve(http.MethodGet, target, "owner", thirdPartyContractPassword, nil, map[string]string{
			"User-Agent": ua,
		})
	}

	// 1. OPDS v1.2 legacy placeholder compatibility on coverless series & book thumbnails:
	//    returns 200 OK legacy grey checkerboard PNG (private, no-store) with ZERO archive reads!
	for _, thumbPath := range []string{
		"/opds/v1.2/series/ser-opds/thumbnail",
		"/opds/v1.2/books/book-opds-cold/thumbnail",
		"/opds/v1.2/books/book-opds-cold/thumbnail/small",
	} {
		w := reqAs("KOReader/2025.04", thumbPath)
		if w.Code != http.StatusOK ||
			w.Header().Get("Content-Type") != "image/png" ||
			!strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("GET %s legacy placeholder: status=%d headers=%v", thumbPath, w.Code, w.Header())
		}
		if !bytes.Equal(w.Body.Bytes(), f.server.placeholder) {
			t.Fatalf("GET %s body did not match legacy OPDS checkerboard placeholder", thumbPath)
		}
	}

	// 2. OPDS v1.2 catalog / series / cold book detail MUST NOT unpack cold archives
	//    and MUST NOT emit non-zero pse:count (cold remote archive exposes explicit /read subsection).
	for _, feedPath := range []string{
		"/opds/v1.2/catalog",
		"/opds/v1.2/series",
		"/opds/v1.2/series/ser-opds",
		"/opds/v1.2/books/book-opds-cold",
	} {
		w := reqAs("KOReader/2025.04", feedPath)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", feedPath, w.Code, w.Body.String())
		}
		body := w.Body.String()
		assertValidXML(t, body)
		if strings.Contains(body, `pse:count="`) && !strings.Contains(body, `pse:count="0"`) {
			t.Fatalf("cold OPDS feed %s unexpectedly exposed non-zero pse:count:\n%s", feedPath, body)
		}
	}
	wColdDetail := reqAs("KOReader/2025.04", "/opds/v1.2/books/book-opds-cold")
	if !strings.Contains(wColdDetail.Body.String(), "/opds/v1.2/books/book-opds-cold/read") {
		t.Fatalf("cold remote OPDS book detail missing /read deferred entry: %s", wColdDetail.Body.String())
	}

	// 3. Mihon Komga browse flow (libraries -> series -> books -> book detail) reports pagesCount=0 and zero byte reads.
	for _, mihonPath := range []string{
		"/api/v1/libraries",
		"/api/v1/series",
		"/api/v1/series/ser-opds/books",
		"/api/v1/books/book-opds-cold",
	} {
		w := reqAs("Mihon/0.16.5", mihonPath)
		if w.Code != http.StatusOK {
			t.Fatalf("Mihon GET %s status=%d body=%s", mihonPath, w.Code, w.Body.String())
		}
	}
	wMihonBook := reqAs("Mihon/0.16.5", "/api/v1/books/book-opds-cold")
	var mihonBookDTO struct {
		Media struct {
			PagesCount int `json:"pagesCount"`
		} `json:"media"`
	}
	if err := json.Unmarshal(wMihonBook.Body.Bytes(), &mihonBookDTO); err != nil {
		t.Fatal(err)
	}
	if mihonBookDTO.Media.PagesCount != 0 {
		t.Fatalf("cold Mihon book pagesCount=%d, want 0 (no implicit unpack)", mihonBookDTO.Media.PagesCount)
	}

	// Verify Byte-Read Trap & zip_indexes are completely untouched across OPDS + Mihon cold browsing!
	f.trap.assertZeroReads(t, "OPDS v1.2 + Mihon cold browsing and legacy thumbnails")
	if n := f.countTableWhere("zip_indexes", ""); n != 0 {
		t.Fatalf("OPDS/Mihon browsing populated zip_indexes: %d", n)
	}

	// 4. Explicit /read on probe volume indexes on demand (fires trap on probe path ONLY, never on cold book!).
	f.trap.disarm()
	wRead := reqAs("KOReader/2025.04", "/opds/v1.2/books/book-opds-probe/read")
	if wRead.Code != http.StatusOK || !strings.Contains(wRead.Body.String(), `pse:count="2"`) {
		t.Fatalf("explicit OPDS /read status=%d body=%s", wRead.Code, wRead.Body.String())
	}
	if f.trap.hitsFor(coldReadProbePath) == 0 {
		t.Fatalf("expected explicit OPDS /read to read %s", coldReadProbePath)
	}
	f.trap.assertZeroPathReads(t, coldCBZPath, "adjacent cold volume remains untouched during probe /read")
}

// ============================================================================
// Suite 5: Kobo Stateful Sync -> Idempotent DELETE 204 -> Full Resync Anti-Zombie
//          -> Selective Collection Unblock -> Secret Token Zero-Leak Diagnostics
// ============================================================================

func TestThirdPartyClientKoboSyncDismissUnblockAndTokenRedaction(t *testing.T) {
	t.Parallel()
	cbzBytes := makeContractCBZ(t, 2)
	const pathBook1 = "/kobo-vault/StarryHarbor/Vol01.cbz"
	const pathBook2 = "/kobo-vault/CloudStation/Vol01.cbz"
	f := newThirdPartyContractFixture(t, map[string][]byte{
		pathBook1: cbzBytes,
		pathBook2: cbzBytes,
	})

	f.seedTrapWebDAVLibrary("wd-kobo", "Kobo Trap Vault", "/kobo-vault")
	f.seedSeriesBook("wd-kobo", "kser-1", "StarryHarbor", "kbook-1", "Vol01.cbz", "/StarryHarbor/Vol01.cbz", len(cbzBytes))
	f.seedSeriesBook("wd-kobo", "kser-2", "CloudStation", "kbook-2", "Vol01.cbz", "/CloudStation/Vol01.cbz", len(cbzBytes))

	ownerJSON := func(method, target string, payload any, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		w := f.serve(method, target, "owner", thirdPartyContractPassword, body, map[string]string{
			"Content-Type": "application/json",
		})
		if w.Code != wantStatus {
			t.Fatalf("%s %s status=%d want %d body=%s", method, target, w.Code, wantStatus, w.Body.String())
		}
		return w
	}

	// Create primary koboSync collection containing BOTH series.
	var col1 struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ownerJSON(http.MethodPost, "/api/v1/collections", map[string]any{
		"name":      "Kobo Sync Primary",
		"seriesIds": []string{"kser-1", "kser-2"},
	}, http.StatusOK).Body.Bytes(), &col1); err != nil {
		t.Fatal(err)
	}
	ownerJSON(http.MethodPatch, "/api/v1/collections/"+col1.ID, map[string]any{"koboSync": true}, http.StatusNoContent)

	// Create Kobo Device A & Device B and capture Device A's raw secret token from syncUrl.
	createDevice := func(name string) (devPath, devID, rawToken string) {
		t.Helper()
		var resp struct {
			ID      string `json:"id"`
			SyncURL string `json:"syncUrl"`
		}
		if err := json.Unmarshal(ownerJSON(http.MethodPost, "/admin/api/me/kobo/devices", map[string]any{
			"name": name,
		}, http.StatusCreated).Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(resp.SyncURL)
		if err != nil {
			t.Fatalf("parse syncUrl %q: %v", resp.SyncURL, err)
		}
		trimmed := strings.TrimPrefix(u.Path, "/kobo/")
		tok, _, _ := strings.Cut(trimmed, "/")
		if tok == "" {
			t.Fatalf("failed to extract token from syncUrl %q", resp.SyncURL)
		}
		return u.Path, resp.ID, tok
	}
	devAPath, devAID, secretTokenA := createDevice("Kobo Clara A")
	devBPath, _, _ := createDevice("Kobo Libra B")

	type koboSyncEntry struct {
		NewEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
		ChangedEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"ChangedEntitlement"`
	}
	doKoboSync := func(devPath, cursor string) ([]koboSyncEntry, string) {
		t.Helper()
		hdrs := map[string]string{}
		if cursor != "" {
			hdrs["x-kobo-synctoken"] = cursor
		}
		w := f.serve(http.MethodGet, devPath+"/v1/library/sync", "", "", nil, hdrs)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s/v1/library/sync status=%d body=%s", devPath, w.Code, w.Body.String())
		}
		var entries []koboSyncEntry
		if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil {
			t.Fatalf("decode sync entries: %v", err)
		}
		return entries, w.Header().Get("x-kobo-synctoken")
	}

	alias1 := database.KoboAliasID("comic", "kbook-1")
	alias2 := database.KoboAliasID("comic", "kbook-2")

	// 1. Initial sync delivers both books + cold HEAD /download -> ZERO unpack / ZERO queue jobs!
	initA, tokA := doKoboSync(devAPath, "")
	if len(initA) != 2 {
		t.Fatalf("devA initial sync delivered %d items, want 2: %+v", len(initA), initA)
	}
	initB, tokB := doKoboSync(devBPath, "")
	if len(initB) != 2 {
		t.Fatalf("devB initial sync delivered %d items, want 2", len(initB))
	}
	wHeadDL := f.serve(http.MethodHead, devAPath+"/v1/books/"+alias1+"/download", "", "", nil, nil)
	if wHeadDL.Code != http.StatusOK || wHeadDL.Body.Len() != 0 {
		t.Fatalf("cold Kobo HEAD /download status=%d bodyLen=%d", wHeadDL.Code, wHeadDL.Body.Len())
	}
	f.trap.assertZeroReads(t, "Kobo initial sync + cold HEAD /download")
	if q := f.kobo.Queue.Status(); len(q.QueuedJobs) != 0 || q.ActiveJob != nil || q.CompletedCount != 0 {
		t.Fatalf("Kobo sync/HEAD unexpectedly enqueued conversion jobs: %+v", q)
	}

	// 2. Device-side DELETE /v1/library/{RevisionId} returns idempotent 204 even on repeated/unknown deletes.
	for _, reqPath := range []string{
		devAPath + "/v1/library/" + alias1,
		devAPath + "/v1/library/" + alias1, // repeat delete -> still 204!
		devAPath + "/v1/library/" + alias2,
		devAPath + "/v1/library/" + alias2, // repeat delete -> still 204!
		devAPath + "/v1/library/nonexistent-revision-id",
	} {
		wDel := f.serve(http.MethodDelete, reqPath, "", "", nil, nil)
		if wDel.Code != http.StatusNoContent {
			t.Fatalf("DELETE %s status=%d, want idempotent 204", reqPath, wDel.Code)
		}
	}

	// Next incremental sync commits removals for both alias1 and alias2 on devA; devB is unaffected.
	remA, tokA := doKoboSync(devAPath, tokA)
	if len(remA) != 2 {
		t.Fatalf("devA post-delete sync len=%d, want 2 ChangedEntitlement removals: %+v", len(remA), remA)
	}
	for _, e := range remA {
		if e.ChangedEntitlement == nil || !e.ChangedEntitlement.BookEntitlement.IsRemoved {
			t.Fatalf("expected ChangedEntitlement(IsRemoved=true), got %+v", e)
		}
	}
	if deltaB, _ := doKoboSync(devBPath, tokB); len(deltaB) != 0 {
		t.Fatalf("devB unexpectedly affected by devA deletes: %+v", deltaB)
	}

	// 3. Full re-sync anti-zombie (foreign token degrade full sync + profile change): neither dismissed book resurrects!
	ownerJSON(http.MethodPatch, "/admin/api/me/kobo/devices/"+devAID, map[string]any{"gamma": 1.35}, http.StatusOK)
	foreignToken := base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"contract-foreign-tok"}}`))
	fullResyncA, tokA := doKoboSync(devAPath, foreignToken)
	if len(fullResyncA) != 0 {
		t.Fatalf("full re-sync resurrected dismissed books on devA: %+v", fullResyncA)
	}
	f.trap.assertZeroReads(t, "Kobo DELETE + full re-sync anti-zombie")

	// 4. Adding kser-1 to a NEW collection and enabling koboSync auto-unblocks ONLY kbook-1,
	//    leaving kbook-2 dismissed on devA without resurrection!
	var col2 struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ownerJSON(http.MethodPost, "/api/v1/collections", map[string]any{
		"name":      "Kobo Re-Sync Unblock Col",
		"seriesIds": []string{"kser-1"},
	}, http.StatusOK).Body.Bytes(), &col2); err != nil {
		t.Fatal(err)
	}
	ownerJSON(http.MethodPatch, "/api/v1/collections/"+col2.ID, map[string]any{"koboSync": true}, http.StatusNoContent)

	unblockA, _ := doKoboSync(devAPath, tokA)
	if len(unblockA) != 1 || unblockA[0].NewEntitlement == nil || unblockA[0].NewEntitlement.BookEntitlement.ID != alias1 {
		t.Fatalf("expected selective unblock of ONLY %s (leaving %s dismissed), got %+v", alias1, alias2, unblockA)
	}
	f.trap.assertZeroReads(t, "Kobo selective collection unblock sync")

	// 5. Trigger abnormal status codes on /kobo/{secret-token}/... and strongly assert
	//    100% ZERO raw secret-token plaintext leakage in diagnostics events, export text, and access logs!
	const invalidSecretToken = "ContractKoboInvalidSecretToken998877"
	abnormalCalls := []struct {
		method     string
		target     string
		user       string
		pass       string
		body       string
		wantStatus int
	}{
		{http.MethodGet, devAPath + "/v1/library/missing-book-item/metadata", "", "", "", http.StatusNotFound},
		{http.MethodGet, devAPath + "/dictionaries/private-dict-probe", "", "", "", http.StatusNotFound},
		{http.MethodGet, "//kobo/" + secretTokenA + "/v1/double-slash-probe", "owner", thirdPartyContractPassword, "", http.StatusNotFound},
		{http.MethodGet, "//kobo/" + secretTokenA + "/v1/unauth-double-slash", "", "", "", http.StatusTemporaryRedirect},
		{http.MethodPut, devAPath + "/v1/library/" + alias1 + "/state", "", "", "{malformed-json", http.StatusBadRequest},
		{http.MethodGet, "/kobo/" + invalidSecretToken + "/v1/library/sync", "", "", "", http.StatusUnauthorized},
	}
	for _, call := range abnormalCalls {
		var rdr io.Reader
		if call.body != "" {
			rdr = strings.NewReader(call.body)
		}
		w := f.serve(call.method, call.target, call.user, call.pass, rdr, map[string]string{"Content-Type": "application/json"})
		if w.Code != call.wantStatus {
			t.Fatalf("abnormal Kobo call %s %s status=%d, want %d", call.method, call.target, w.Code, call.wantStatus)
		}
	}

	// Fetch diagnostics JSON API & export text endpoint through real HTTP admin routes.
	wDiagJSON := ownerJSON(http.MethodGet, "/admin/api/diagnostics?limit=200", nil, http.StatusOK)
	wDiagExport := f.serve(http.MethodGet, "/admin/api/diagnostics/export", "owner", thirdPartyContractPassword, nil, nil)
	if wDiagExport.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/diagnostics/export status=%d body=%s", wDiagExport.Code, wDiagExport.Body.String())
	}

	// Verify diagnostic events were actually recorded (non-vacuous check).
	events := f.diag.Recent(200)
	hasKoboStatusEvent := false
	for _, ev := range events {
		if ev.Stage == "http_status" && strings.Contains(fmt.Sprint(ev.Meta["route"]), "/kobo/{token}") {
			hasKoboStatusEvent = true
			break
		}
	}
	if !hasKoboStatusEvent {
		t.Fatalf("expected recorded http_status diagnostics event with redacted /kobo/{token} route, got %+v", events)
	}

	// Strongly assert 0 plaintext token leakage across JSON diagnostics, exported text report, and slog access logs,
	// and assert unmatched Kobo probe tails are also collapsed to /kobo/{token} in diagnostics surfaces.
	diagSurfaces := map[string]string{
		"diagnostics_json_api":   wDiagJSON.Body.String(),
		"diagnostics_export_txt": wDiagExport.Body.String(),
		"diagnostics_direct_txt": f.diag.ExportText(200),
	}
	allSurfaces := map[string]string{
		"diagnostics_json_api":   diagSurfaces["diagnostics_json_api"],
		"diagnostics_export_txt": diagSurfaces["diagnostics_export_txt"],
		"diagnostics_direct_txt": diagSurfaces["diagnostics_direct_txt"],
		"server_access_logs":     f.logBuf.String(),
	}
	for surface, content := range allSurfaces {
		for _, tok := range []string{secretTokenA, invalidSecretToken} {
			if strings.Contains(content, tok) {
				t.Fatalf("PRIVACY LEAK in %s: found raw Kobo secret token %q\n--- payload ---\n%s", surface, tok, content)
			}
		}
	}
	for surface, content := range diagSurfaces {
		for _, tail := range []string{"private-dict-probe", "double-slash-probe"} {
			if strings.Contains(content, tail) {
				t.Fatalf("DIAGNOSTICS ROUTE REDACTION LEAK in %s: found raw unmatched tail %q\n--- payload ---\n%s", surface, tail, content)
			}
		}
	}
}

func TestV452Wave1BHardeningContracts(t *testing.T) {
	t.Parallel()

	t.Run("union_secondary_cache_candidates_filtered_by_format_and_size", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		now := time.Now().UTC().Format(time.RFC3339Nano)

		for _, lib := range []database.Library{
			{ID: "uc-l1", Name: "L1", ProviderType: database.ProviderLocal, RootCID: "local:/l1", RootPath: "/l1", Enabled: true},
			{ID: "uc-l2", Name: "L2", ProviderType: database.ProviderLocal, RootCID: "local:/l2", RootPath: "/l2", Enabled: true},
			{ID: "uc-l3", Name: "L3", ProviderType: database.ProviderLocal, RootCID: "local:/l3", RootPath: "/l3", Enabled: true},
			{ID: "uc-l4", Name: "L4", ProviderType: database.ProviderLocal, RootCID: "local:/l4", RootPath: "/l4", Enabled: true},
			{ID: "uc-u", Name: "Union", ProviderType: database.ProviderUnion, RootCID: "union:uc-u", Enabled: true},
		} {
			if err := f.store.UpsertLibrary(ctx, lib); err != nil {
				t.Fatal(err)
			}
		}
		f.execSQL(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('uc-s1','uc-l1','c1','Work','Work',1,?,?,'scan'),
('uc-s2','uc-l2','c2','Work','Work',1,?,?,'scan'),
('uc-s3','uc-l3','c3','Work','Work',1,?,?,'scan'),
('uc-s4','uc-l4','c4','Work','Work',1,?,?,'scan'),
('uc-su','uc-u','cu','Work','Work',1,?,?,'scan')`, now, now, now, now, now, now, now, now, now, now)

		// Case A: CBZ union book (size=5000) backed by:
		//   prio 0: active CBZ (size=5000) -> ALWAYS kept
		//   prio 1: secondary CBZ same size (5000) -> KEPT
		//   prio 2: secondary CBZ different size (4000) -> EXCLUDED
		//   prio 3: secondary PDF same size (5000) -> EXCLUDED (PDF != CBZ)
		f.execSQL(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('uc-u-cbz','uc-su','uc-u','u1','cu','Vol01.cbz',5000,'',1,?,?,'scan'),
('uc-b1','uc-s1','uc-l1','f1','c1','Vol01.cbz',5000,'',1,?,?,'scan'),
('uc-b2','uc-s2','uc-l2','f2','c2','Vol01.cbz',5000,'',1,?,?,'scan'),
('uc-b3','uc-s3','uc-l3','f3','c3','Vol01.cbz',4000,'',1,?,?,'scan'),
('uc-b4','uc-s4','uc-l4','f4','c4','Vol01.pdf',5000,'',1,?,?,'scan')`,
			now, now, now, now, now, now, now, now, now, now)
		f.execSQL(`INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size) VALUES
('uc-u-cbz',0,'uc-b1','uc-l1',5000),
('uc-u-cbz',1,'uc-b2','uc-l2',5000),
('uc-u-cbz',2,'uc-b3','uc-l3',4000),
('uc-u-cbz',3,'uc-b4','uc-l4',5000)`)

		cands := f.server.bookCacheCandidates(ctx, database.Book{ID: "uc-u-cbz", Name: "Vol01.cbz", Size: 5000})
		gotIDs := make([]string, len(cands))
		for i, c := range cands {
			gotIDs[i] = c.ID
		}
		if !slices.Equal(gotIDs, []string{"uc-u-cbz", "uc-b1", "uc-b2"}) {
			t.Fatalf("CBZ bookCacheCandidates = %v, want [uc-u-cbz uc-b1 uc-b2]", gotIDs)
		}

		// Case B: EPUB union book (size=5000): idx==0 kept, idx==1 same-size EPUB MUST be excluded!
		f.execSQL(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('uc-u-epub','uc-su','uc-u','ue','cu','Vol01.epub',5000,'',2,?,?,'scan'),
('uc-e1','uc-s1','uc-l1','fe1','c1','Vol01.epub',5000,'',2,?,?,'scan'),
('uc-e2','uc-s2','uc-l2','fe2','c2','Vol01.epub',5000,'',2,?,?,'scan')`, now, now, now, now, now, now)
		f.execSQL(`INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size) VALUES
('uc-u-epub',0,'uc-e1','uc-l1',5000),
('uc-u-epub',1,'uc-e2','uc-l2',5000)`)

		epubCands := f.server.bookCacheCandidates(ctx, database.Book{ID: "uc-u-epub", Name: "Vol01.epub", Size: 5000})
		gotEPUB := make([]string, len(epubCands))
		for i, c := range epubCands {
			gotEPUB[i] = c.ID
		}
		if !slices.Equal(gotEPUB, []string{"uc-u-epub", "uc-e1"}) {
			t.Fatalf("EPUB bookCacheCandidates = %v, want [uc-u-epub uc-e1]", gotEPUB)
		}
	})

	t.Run("komgaMe_and_authMiddleware_return_401_on_ErrInvalidCredentials", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()

		user, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "rotate-user", Password: thirdPartyContractPassword, AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Warm VerifyUserPasswordWithHash cache with current password hash.
		if _, _, ok, err := f.store.VerifyUserPasswordWithHash(ctx, "rotate-user", thirdPartyContractPassword); err != nil || !ok {
			t.Fatalf("warm verify failed: ok=%v err=%v", ok, err)
		}
		// Simulate concurrent password rotation in DB right between authenticateRequest and issueBasicSessionToken.
		f.execSQL(`UPDATE users SET password_hash='rotated-hash-in-db' WHERE id=?`, user.ID)

		// 1. /api/v2/users/me (komgaMe) must return 401 UNAUTHORIZED (NOT 500!).
		wMe := f.serve(http.MethodGet, "/api/v2/users/me", "rotate-user", thirdPartyContractPassword, nil, nil)
		if wMe.Code != http.StatusUnauthorized || !strings.Contains(wMe.Body.String(), "UNAUTHORIZED") {
			t.Fatalf("komgaMe with rotated password status=%d body=%s, want 401 UNAUTHORIZED", wMe.Code, wMe.Body.String())
		}

		// 2. Stale X-Auth-Token + Basic fallback on /api/v1/libraries (authMiddleware) must ALSO return 401 UNAUTHORIZED (NOT 200/500!).
		wLib := f.serve(http.MethodGet, "/api/v1/libraries", "rotate-user", thirdPartyContractPassword, nil, map[string]string{
			"X-Auth-Token": "expired-token-xyz",
		})
		if wLib.Code != http.StatusUnauthorized || !strings.Contains(wLib.Body.String(), "UNAUTHORIZED") {
			t.Fatalf("authMiddleware stale token self-heal with rotated password status=%d body=%s, want 401 UNAUTHORIZED", wLib.Code, wLib.Body.String())
		}
	})

	t.Run("komgaBookThumbnail_db_error_logging_and_cancel_silence", func(t *testing.T) {
		// 1. Unexpected BookByID DB error (when s.thumbs == nil) -> 500 via writeDBError.
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "bt-lib", Name: "BT", ProviderType: database.ProviderLocal, RootCID: "local:/bt", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("bt-lib", "bt-ser", "BTSeries", "bt-book", "Vol01.cbz", "/BTSeries/Vol01.cbz", 128)
		// Drop zip_indexes so BookByID fails with an unexpected non-ErrNoRows DB error.
		f.execSQL(`DROP TABLE zip_indexes`)

		// 1a. With s.thumbs != nil: GetBookCoverForThumbnail encounters the DB error -> logs ERROR "book thumbnail" and falls back cleanly (404 missing).
		f.logBuf.mu.Lock()
		f.logBuf.buf.Reset()
		f.logBuf.mu.Unlock()
		wThumbErr := f.serve(http.MethodGet, "/api/v1/books/bt-book/thumbnail", "owner", thirdPartyContractPassword, nil, nil)
		if wThumbErr.Code != http.StatusNotFound {
			t.Fatalf("komgaBookThumbnail unexpected thumb error fallback status=%d, want 404", wThumbErr.Code)
		}
		if !strings.Contains(f.logBuf.String(), `msg="book thumbnail"`) {
			t.Fatalf("expected ERROR log 'book thumbnail' on unexpected thumbnail error, got logs:\n%s", f.logBuf.String())
		}

		// 1b. With s.thumbs == nil: BookByID unexpected DB error -> 500 DATABASE_ERROR via writeDBError.
		f.server.thumbs = nil
		wErr := f.serve(http.MethodGet, "/api/v1/books/bt-book/thumbnail", "owner", thirdPartyContractPassword, nil, nil)
		if wErr.Code != http.StatusInternalServerError {
			t.Fatalf("komgaBookThumbnail unexpected BookByID DB error status=%d body=%s, want 500", wErr.Code, wErr.Body.String())
		}

		// 2. Canceled context must stay silent (§5.3: 499, ZERO "book thumbnail" error logs).
		f2 := newThirdPartyContractFixture(t, nil)
		f2.logBuf.mu.Lock()
		f2.logBuf.buf.Reset()
		f2.logBuf.mu.Unlock()
		_ = f2.store.Close()
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("bookID", "any-book")
		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		reqCancel := httptest.NewRequest(http.MethodGet, "/api/v1/books/any-book/thumbnail", nil).WithContext(
			context.WithValue(cancelCtx, chi.RouteCtxKey, rctx),
		)
		wCancel := httptest.NewRecorder()
		f2.server.komgaBookThumbnail(wCancel, reqCancel)
		if wCancel.Code != 499 {
			t.Fatalf("canceled komgaBookThumbnail status=%d, want 499", wCancel.Code)
		}
		if strings.Contains(f2.logBuf.String(), `msg="book thumbnail"`) {
			t.Fatalf("canceled komgaBookThumbnail must NOT emit ERROR log:\n%s", f2.logBuf.String())
		}
	})

	t.Run("media_endpoints_skip_basic_self_heal_cookies_and_downgrade_cache_with_set_cookie", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		root := t.TempDir()
		cbzBytes := makeContractCBZ(t, 2)
		if err := os.MkdirAll(filepath.Join(root, "MediaWork"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "MediaWork", "Vol01.cbz"), cbzBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "med-lib", Name: "MediaLib", ProviderType: database.ProviderLocal, RootCID: "local:" + root, RootPath: root, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("med-lib", "med-ser", "MediaWork", "med-book", "Vol01.cbz", "MediaWork/Vol01.cbz", len(cbzBytes))

		// 1. Expired X-Auth-Token + Basic fallback on image/media endpoints must NOT emit Set-Cookie!
		for _, mediaPath := range []string{
			"/api/v1/books/med-book/thumbnail",
			"/api/v1/series/med-ser/thumbnail",
			"/api/v1/books/med-book/pages/1",
			"/api/v1/books/med-book/pages/1/raw",
			"/api/v1/books/med-book/file",
		} {
			w := f.serve(http.MethodGet, mediaPath, "owner", thirdPartyContractPassword, nil, map[string]string{
				"X-Auth-Token": "expired-token-media-test",
			})
			if w.Code != http.StatusOK && w.Code != http.StatusNotFound {
				t.Fatalf("GET %s with stale token + Basic status=%d body=%s", mediaPath, w.Code, w.Body.String())
			}
			if cookies := w.Header().Values("Set-Cookie"); len(cookies) != 0 {
				t.Fatalf("media endpoint %s unexpectedly emitted Set-Cookie on Basic fallback: %v", mediaPath, cookies)
			}
		}

		// 2. When a session refresh DOES emit Set-Cookie on a cacheable page image or cover,
		//    Cache-Control MUST downgrade to private, no-store (never emitting max-age!).
		rawTok, _, err := f.store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Browser/1")
		if err != nil {
			t.Fatal(err)
		}
		backdateSession := func() {
			t.Helper()
			oldSeen := time.Now().UTC().Add(-15 * time.Minute).Format(time.RFC3339Nano)
			// Hash matching auth.go sha256Hex via direct DB update on all admin sessions.
			f.execSQL(`UPDATE auth_sessions SET last_seen_at=? WHERE user_id=?`, oldSeen, database.PrimaryAdminUserID)
		}

		// 2a. Page image with ?u=<userId> during session cookie refresh -> Set-Cookie present, NO max-age!
		backdateSession()
		reqPage := httptest.NewRequest(http.MethodGet, "/api/v1/books/med-book/pages/1?u="+database.PrimaryAdminUserID, nil)
		reqPage.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawTok})
		wPage := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(wPage, reqPage)
		if wPage.Code != http.StatusOK {
			t.Fatalf("GET page image during session refresh status=%d body=%s", wPage.Code, wPage.Body.String())
		}
		if len(wPage.Header().Values("Set-Cookie")) == 0 {
			t.Fatal("expected session refresh to emit Set-Cookie on page image request")
		}
		if cc := wPage.Header().Get("Cache-Control"); strings.Contains(cc, "max-age") || cc != "private, no-store" {
			t.Fatalf("page image with Set-Cookie had Cache-Control=%q, want private, no-store (no max-age)", cc)
		}

		// 2b. Cover thumbnail with ?u=<userId>&v=1 during session cookie refresh -> Set-Cookie present, NO max-age!
		// Ensure show_nsfw=0 so cover would normally emit max-age=86400.
		f.execSQL(`UPDATE users SET show_nsfw=0 WHERE id=?`, database.PrimaryAdminUserID)
		wCov := httptest.NewRecorder()
		wCov.Header().Add("Set-Cookie", "fk115_session=refreshed; Path=/; HttpOnly")
		reqCov := httptest.NewRequest(http.MethodGet, "/api/v1/series/med-ser/thumbnail?u="+database.PrimaryAdminUserID+"&v=1", nil)
		reqCov = reqCov.WithContext(withPrincipalContext(reqCov.Context(), authPrincipal{
			UserID: database.PrimaryAdminUserID, Username: "owner", Role: database.RoleAdmin, IsAdmin: true, Method: "session",
		}))
		f.server.writeKomgaCover(wCov, reqCov, thumbnail.Data{Bytes: []byte("cover-bytes"), MediaType: "image/jpeg"})
		if cc := wCov.Header().Get("Cache-Control"); strings.Contains(cc, "max-age") || cc != "private, no-store" {
			t.Fatalf("cover response with Set-Cookie had Cache-Control=%q, want private, no-store (no max-age)", cc)
		}
	})

	t.Run("komgaBookPage_wires_filters_Filter_and_serves_books", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "kb-lib", Name: "KBLib", ProviderType: database.ProviderLocal, RootCID: "local:/kb", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("kb-lib", "kb-ser", "KBWork", "kb-b1", "Vol01.cbz", "/KBWork/Vol01.cbz", 128)
		w := f.serve(http.MethodGet, "/api/v1/books?sort=fileSize,desc&sort=metadata.numberSort,asc", "owner", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"kb-b1"`) {
			t.Fatalf("GET /api/v1/books status=%d body=%s", w.Code, w.Body.String())
		}
		wSer := f.serve(http.MethodGet, "/api/v1/series/kb-ser/books", "owner", thirdPartyContractPassword, nil, nil)
		if wSer.Code != http.StatusOK || !strings.Contains(wSer.Body.String(), `"kb-b1"`) {
			t.Fatalf("GET /api/v1/series/kb-ser/books status=%d body=%s", wSer.Code, wSer.Body.String())
		}
	})
}

func TestThirdPartyClientCSRFAndAuthThreeStageContracts(t *testing.T) {
	t.Parallel()

	t.Run("csrf_ipv6_default_ports_trusted_xfh_and_readonly_search_boundary", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		f.server.trustedProxies = newTrustedProxyChecker("127.0.0.1/32")
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "csrf-lib", Name: "CSRFLib", ProviderType: database.ProviderLocal, RootCID: "local:/csrf", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("csrf-lib", "csrf-ser", "CSRFWork", "csrf-book", "Vol01.cbz", "/CSRFWork/Vol01.cbz", 128)

		sessionTok, _, err := f.store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Browser/1")
		if err != nil {
			t.Fatal(err)
		}
		handler := f.server.Handler()

		send := func(method, target, remoteAddr, host, body string, headers map[string]string) *httptest.ResponseRecorder {
			t.Helper()
			var rdr io.Reader
			if body != "" {
				rdr = strings.NewReader(body)
			}
			req := httptest.NewRequest(method, target, rdr)
			if remoteAddr != "" {
				req.RemoteAddr = remoteAddr
			}
			if host != "" {
				req.Host = host
			}
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionTok})
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}

		// 1. IPv6 RFC 5952 normalization on write endpoint: [2001:0db8::1]:8080 matches [2001:db8::1]:8080.
		wIPv6 := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "198.51.100.9:4000", "[2001:db8::1]:8080", `{"page":1,"completed":false}`, map[string]string{
			"Origin":       "http://[2001:0db8::1]:8080",
			"Content-Type": "application/json",
		})
		if wIPv6.Code != http.StatusNoContent {
			t.Fatalf("IPv6 RFC 5952 Origin write status=%d body=%s, want 204", wIPv6.Code, wIPv6.Body.String())
		}

		// 2. Scheme-aware default port stripping + trusted X-Forwarded-Host first-hop matching.
		wTrustedXFH := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "127.0.0.1:4001", "internal-upstream:8080", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "https://[2001:0db8::1]:443",
			"X-Forwarded-Proto": "https",
			"X-Forwarded-Host":  "[2001:db8::1], internal-upstream:8080",
			"Content-Type":      "application/json",
		})
		if wTrustedXFH.Code != http.StatusNoContent {
			t.Fatalf("trusted X-Forwarded-Host + default :443 strip status=%d body=%s, want 204", wTrustedXFH.Code, wTrustedXFH.Body.String())
		}

		// 3. Untrusted peer spoofing X-Forwarded-Host MUST be rejected (403).
		wUntrustedXFH := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "198.51.100.9:4002", "internal-upstream:8080", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "https://pub.example",
			"X-Forwarded-Proto": "https",
			"X-Forwarded-Host":  "pub.example",
			"Content-Type":      "application/json",
		})
		if wUntrustedXFH.Code != http.StatusForbidden {
			t.Fatalf("untrusted X-Forwarded-Host status=%d body=%s, want 403", wUntrustedXFH.Code, wUntrustedXFH.Body.String())
		}

		// 4. Default port mismatch by scheme: Origin http://comics.example:443 vs Host comics.example (https) -> 403.
		wSchemePortMismatch := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "127.0.0.1:4003", "comics.example", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "http://comics.example:443",
			"X-Forwarded-Proto": "https",
			"Content-Type":      "application/json",
		})
		if wSchemePortMismatch.Code != http.StatusForbidden {
			t.Fatalf("http:443 vs https default host status=%d body=%s, want 403", wSchemePortMismatch.Code, wSchemePortMismatch.Body.String())
		}

		// 5. Read-only Komga search paths: POST /api/v1/series/list and /api/v1/books/list.
		for _, searchPath := range []string{"/api/v1/series/list", "/api/v1/books/list"} {
			// 5a. Origin-less pure-Referer JSON client behind unconfigured reverse proxy (host mismatch) -> ALLOWED (200).
			wOK := send(http.MethodPost, searchPath, "198.51.100.9:4010", "internal.local:8080", `{}`, map[string]string{
				"Referer":      "https://comics.example/browse",
				"Content-Type": "application/json; charset=utf-8",
			})
			if wOK.Code != http.StatusOK {
				t.Fatalf("POST %s pure-Referer JSON status=%d body=%s, want 200", searchPath, wOK.Code, wOK.Body.String())
			}

			// 5b. Sec-Fetch-Site: cross-site -> REJECTED (403).
			wCrossSite := send(http.MethodPost, searchPath, "198.51.100.9:4011", "internal.local:8080", `{}`, map[string]string{
				"Sec-Fetch-Site": "cross-site",
				"Content-Type":   "application/json",
			})
			if wCrossSite.Code != http.StatusForbidden {
				t.Fatalf("POST %s Sec-Fetch-Site: cross-site status=%d, want 403", searchPath, wCrossSite.Code)
			}

			// 5c. Origin: null -> REJECTED (403).
			wNullOrigin := send(http.MethodPost, searchPath, "198.51.100.9:4012", "internal.local:8080", `{}`, map[string]string{
				"Origin":       "null",
				"Content-Type": "application/json",
			})
			if wNullOrigin.Code != http.StatusForbidden {
				t.Fatalf("POST %s Origin: null status=%d, want 403", searchPath, wNullOrigin.Code)
			}

			// 5d. Cross-origin Origin -> REJECTED (403).
			wEvilOrigin := send(http.MethodPost, searchPath, "198.51.100.9:4013", "internal.local:8080", `{}`, map[string]string{
				"Origin":       "https://evil.example",
				"Content-Type": "application/json",
			})
			if wEvilOrigin.Code != http.StatusForbidden {
				t.Fatalf("POST %s cross-origin Origin status=%d, want 403", searchPath, wEvilOrigin.Code)
			}

			// 5e. Simple HTML form content types (anti-CSRF slow-query amplification) -> REJECTED (403).
			for _, badCT := range []string{
				"application/x-www-form-urlencoded",
				"multipart/form-data; boundary=xyz",
				"text/plain",
			} {
				wForm := send(http.MethodPost, searchPath, "198.51.100.9:4014", "internal.local:8080", `{}`, map[string]string{
					"Referer":      "https://comics.example/browse",
					"Content-Type": badCT,
				})
				if wForm.Code != http.StatusForbidden {
					t.Fatalf("POST %s simple form Content-Type=%q status=%d, want 403", searchPath, badCT, wForm.Code)
				}
			}
		}

		// 6. State-changing write endpoints remain STRICTLY zero-relaxed against mismatched Referer.
		for _, tc := range []struct {
			method, path, body string
		}{
			{http.MethodPost, "/api/v1/collections", `{"name":"Sneaky","ordered":false,"seriesIds":["csrf-ser"]}`},
			{http.MethodPatch, "/api/v1/books/csrf-book/read-progress", `{"page":1,"completed":true}`},
		} {
			wWrite := send(tc.method, tc.path, "198.51.100.9:4020", "internal.local:8080", tc.body, map[string]string{
				"Referer":      "https://comics.example/browse",
				"Content-Type": "application/json",
			})
			if wWrite.Code != http.StatusForbidden {
				t.Fatalf("state-changing %s %s with mismatched Referer status=%d, want 403", tc.method, tc.path, wWrite.Code)
			}
		}
	})

	t.Run("three_stage_auth_api_key_same_account_fast_path_and_cross_account_override", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		root := t.TempDir()
		cbzBytes := makeContractCBZ(t, 2)
		if err := os.MkdirAll(filepath.Join(root, "AuthWork"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "AuthWork", "Vol01.cbz"), cbzBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "auth-lib", Name: "AuthLib", ProviderType: database.ProviderLocal, RootCID: "local:" + root, RootPath: root, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("auth-lib", "auth-ser", "AuthWork", "auth-book", "Vol01.cbz", "AuthWork/Vol01.cbz", len(cbzBytes))

		userB, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "readerB", Password: thirdPartyContractPassword, AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ownerSess, _, err := f.store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Browser/1")
		if err != nil {
			t.Fatal(err)
		}
		apiKeyRaw, _, err := f.store.CreateAPIKeyForUser(ctx, userB.ID, "client-key")
		if err != nil {
			t.Fatal(err)
		}
		handler := f.server.Handler()

		// Stage 1a: Invalid X-API-Key / Bearer MUST fail closed (401) even when a valid owner session cookie is attached.
		for _, hdr := range []map[string]string{
			{"X-API-Key": "definitely-invalid-key"},
			{"Authorization": "Bearer definitely-invalid-bearer"},
		} {
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("invalid API key %v with valid cookie status=%d body=%s, want 401 fail-closed", hdr, rec.Code, rec.Body.String())
			}
		}

		// Stage 1b: Valid X-API-Key takes precedence over owner cookie, returns userB, emits ZERO Set-Cookie, and login/set-cookie rejects with 403.
		reqAPIKey := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
		reqAPIKey.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqAPIKey.Header.Set("X-API-Key", apiKeyRaw)
		recAPIKey := httptest.NewRecorder()
		handler.ServeHTTP(recAPIKey, reqAPIKey)
		if recAPIKey.Code != http.StatusOK || !strings.Contains(recAPIKey.Body.String(), `"readerB"`) {
			t.Fatalf("valid X-API-Key status=%d body=%s, want 200 readerB", recAPIKey.Code, recAPIKey.Body.String())
		}
		if len(recAPIKey.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("API key auth must never emit Set-Cookie: %v", recAPIKey.Header().Values("Set-Cookie"))
		}
		reqSetCookieAPIKey := httptest.NewRequest(http.MethodGet, "/api/v1/login/set-cookie", nil)
		reqSetCookieAPIKey.Header.Set("X-API-Key", apiKeyRaw)
		recSetCookieAPIKey := httptest.NewRecorder()
		handler.ServeHTTP(recSetCookieAPIKey, reqSetCookieAPIKey)
		if recSetCookieAPIKey.Code != http.StatusForbidden {
			t.Fatalf("GET /api/v1/login/set-cookie via API key status=%d, want 403", recSetCookieAPIKey.Code)
		}

		// Stage 2: Same-account Session fast path (case-insensitive username match with Basic header).
		// Sending a bogus Basic password proves Stage 2 returns O(1) without hashing or touching authLimiter,
		// without emitting Set-Cookie, and without downgrading remember_me=1!
		reqFast := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqFast.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: ownerSess})
		reqFast.SetBasicAuth("OWNER", "wrong-password-skipped-by-fast-path")
		recFast := httptest.NewRecorder()
		handler.ServeHTTP(recFast, reqFast)
		if recFast.Code != http.StatusOK {
			t.Fatalf("same-account Session+Basic fast path status=%d body=%s, want 200", recFast.Code, recFast.Body.String())
		}
		if len(recFast.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("same-account Session fast path must not rewrite Set-Cookie: %v", recFast.Header().Values("Set-Cookie"))
		}
		var rememberFlag int
		if err := f.store.DB().QueryRowContext(ctx, `SELECT remember FROM auth_sessions WHERE user_id=?`, database.PrimaryAdminUserID).Scan(&rememberFlag); err != nil || rememberFlag != 1 {
			t.Fatalf("owner remember session downgraded: flag=%d err=%v", rememberFlag, err)
		}

		// Stage 3a: Cross-account Basic with wrong password skips stale owner cookie and fails closed (401).
		reqCrossBad := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqCrossBad.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqCrossBad.SetBasicAuth("readerB", "wrong-password")
		recCrossBad := httptest.NewRecorder()
		handler.ServeHTTP(recCrossBad, reqCrossBad)
		if recCrossBad.Code != http.StatusUnauthorized {
			t.Fatalf("cross-account Basic bad password with valid owner cookie status=%d, want 401 fail-closed", recCrossBad.Code)
		}

		// Stage 3b: Cross-account Basic with valid credentials on non-media Komga API skips owner cookie,
		// executes as readerB, and auto-issues remember=0 KOMGA-SESSION + fk115_session cookies overwriting stale cookie.
		reqCrossOK := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqCrossOK.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqCrossOK.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: ownerSess})
		reqCrossOK.SetBasicAuth("readerB", thirdPartyContractPassword)
		recCrossOK := httptest.NewRecorder()
		handler.ServeHTTP(recCrossOK, reqCrossOK)
		if recCrossOK.Code != http.StatusOK {
			t.Fatalf("cross-account Basic valid status=%d body=%s, want 200", recCrossOK.Code, recCrossOK.Body.String())
		}
		newTok := recCrossOK.Header().Get("X-Auth-Token")
		if newTok == "" || newTok == ownerSess {
			t.Fatalf("expected auto-issued X-Auth-Token for readerB, got %q", newTok)
		}
		var hasKomgaCookie, hasFKCookie bool
		for _, c := range recCrossOK.Result().Cookies() {
			if c.Name == komgaSessionCookieName && c.Value == newTok {
				hasKomgaCookie = true
			}
			if c.Name == sessionCookieName && c.Value == newTok {
				hasFKCookie = true
			}
		}
		if !hasKomgaCookie || !hasFKCookie {
			t.Fatalf("expected both KOMGA-SESSION and fk115_session cookies overwriting stale cookie, got %v", recCrossOK.Header().Values("Set-Cookie"))
		}
		var userBRemember int
		if err := f.store.DB().QueryRowContext(ctx, `SELECT remember FROM auth_sessions WHERE user_id=?`, userB.ID).Scan(&userBRemember); err != nil || userBRemember != 0 {
			t.Fatalf("auto-issued Basic session must land in remember=0 pool, got remember=%d err=%v", userBRemember, err)
		}
		// Verify the newly minted cookie authenticates as readerB (NOT owner).
		reqMeB := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
		reqMeB.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: newTok})
		recMeB := httptest.NewRecorder()
		handler.ServeHTTP(recMeB, reqMeB)
		if recMeB.Code != http.StatusOK || !strings.Contains(recMeB.Body.String(), `"readerB"`) {
			t.Fatalf("auto-issued cookie /api/v2/users/me status=%d body=%s, want readerB", recMeB.Code, recMeB.Body.String())
		}

		// Stage 3c: Media endpoints with Basic Auth NEVER emit Set-Cookie (preserving 24h caching contract).
		userC, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "mediaBasicUser", Password: thirdPartyContractPassword, AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = userC
		for _, mediaPath := range []string{
			"/api/v1/books/auth-book/thumbnail",
			"/api/v1/books/auth-book/pages/1",
			"/api/v1/books/auth-book/file",
		} {
			wMedia := f.serve(http.MethodGet, mediaPath, "mediaBasicUser", thirdPartyContractPassword, nil, nil)
			if wMedia.Code != http.StatusOK && wMedia.Code != http.StatusNotFound {
				t.Fatalf("GET %s Basic status=%d body=%s", mediaPath, wMedia.Code, wMedia.Body.String())
			}
			if len(wMedia.Header().Values("Set-Cookie")) != 0 {
				t.Fatalf("media endpoint %s emitted Set-Cookie on Basic auth: %v", mediaPath, wMedia.Header().Values("Set-Cookie"))
			}
		}
	})
}

func TestThirdPartyClientTaxonomyAndBookTagsContracts(t *testing.T) {
	t.Parallel()
	f := newThirdPartyContractFixture(t, nil)
	ctx := t.Context()

	for _, lib := range []database.Library{
		{ID: "tax-a", Name: "TaxA", ProviderType: database.ProviderLocal, RootCID: "local:/taxa", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-b", Name: "TaxB", ProviderType: database.ProviderLocal, RootCID: "local:/taxb", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-hidden-personal", Name: "TaxPersonalHidden", ProviderType: database.ProviderLocal, RootCID: "local:/taxph", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-disabled", Name: "TaxDisabled", ProviderType: database.ProviderLocal, RootCID: "local:/taxdis", RootPath: t.TempDir(), Enabled: false},
	} {
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	f.seedSeriesBook("tax-a", "s-a1", "WorkA", "b-a1", "Vol01.cbz", "/WorkA/Vol01.cbz", 100)
	f.seedSeriesBook("tax-b", "s-b1", "WorkB", "b-b1", "Vol01.cbz", "/WorkB/Vol01.cbz", 100)
	f.seedSeriesBook("tax-b", "s-nsfw", "WorkNSFW", "b-nsfw", "Vol01.cbz", "/WorkNSFW/Vol01.cbz", 100)
	f.seedSeriesBook("tax-hidden-personal", "s-ph", "WorkPH", "b-ph", "Vol01.cbz", "/WorkPH/Vol01.cbz", 100)
	f.seedSeriesBook("tax-disabled", "s-dis", "WorkDis", "b-dis", "Vol01.cbz", "/WorkDis/Vol01.cbz", 100)

	// Series tags vs book tags (including ASCII case-fold duplicate "Action"/"action" and Unicode Kelvin sign U+212A vs "k").
	f.execSQL(`INSERT INTO series_metadata(series_id,is_nsfw,publisher,tags_json,genres_json,updated_at) VALUES
('s-a1',0,'PubA','["Action","Beta","k-tag"]','["SciFi"]','2026-01-01T00:00:00Z'),
('s-b1',0,'PubB','["Drama"]','["Slice"]','2026-01-01T00:00:00Z'),
('s-nsfw',1,'PubNSFW','["nsfw-series-tag"]','["AdultGenre"]','2026-01-01T00:00:00Z'),
('s-ph',0,'PubPH','["ph-series-tag"]','[]','2026-01-01T00:00:00Z'),
('s-dis',0,'PubDis','["dis-series-tag"]','[]','2026-01-01T00:00:00Z')`)
	f.execSQL(`INSERT INTO series_tags SELECT series_id,value FROM series_metadata,json_each(tags_json)`)
	f.execSQL(`INSERT INTO series_genres SELECT series_id,value FROM series_metadata,json_each(genres_json)`)
	f.execSQL(`INSERT INTO series_authors(series_id,name,role) VALUES
('s-a1','Alice Writer','writer'),
('s-b1','Bob Artist','penciller'),
('s-nsfw','NSFW Author','writer')`)

	// Book tags populate series_book_tags via book_metadata trigger.
	kelvinTag := "\u212A-tag"
	f.execSQL(`INSERT INTO book_metadata(book_id,title,tags_json) VALUES
('b-a1','Vol 1',?),
('b-b1','Vol 1','["b-only-tag","ReadListShared"]'),
('b-nsfw','Vol 1','["nsfw-book-tag"]'),
('b-ph','Vol 1','["ph-book-tag"]'),
('b-dis','Vol 1','["dis-book-tag"]')`, fmt.Sprintf(`["action","alpha",%q]`, kelvinTag))

	// Create SFW user with tax-hidden-personal hidden in personal preferences, and an NSFW-enabled admin.
	sfwUser, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "sfwTaxUser", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetUserPreferences(ctx, sfwUser.ID, nil, &[]string{"tax-hidden-personal"}); err != nil {
		t.Fatal(err)
	}
	// Owner readlist containing both SFW and NSFW books + sfwUser private readlist.
	f.execSQL(`INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES
('rl-sfw',?,'SFW List','',1,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
('rl-owner',?,'Owner List','',1,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, sfwUser.ID, database.PrimaryAdminUserID)
	f.execSQL(`INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
('rl-sfw','b-a1',0),('rl-sfw','b-b1',1),('rl-sfw','b-nsfw',2),
('rl-owner','b-b1',0),('rl-owner','b-nsfw',1)`)

	decodeList := func(t *testing.T, w *httptest.ResponseRecorder) []string {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", w.Code, w.Body.String())
		}
		var out []string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode string list: %v body=%s", err, w.Body.String())
		}
		return out
	}

	// 1. GET /api/v1/tags: splits series_tags + series_book_tags, ASCII-folds "Action"/"action" together,
	//    preserves BOTH "k-tag" and U+212A "K-tag" (NOT strings.EqualFold!), and filters NSFW & personal-hidden libs.
	gotTags := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	actionMatches := 0
	for _, tg := range gotTags {
		if strings.EqualFold(tg, "action") {
			actionMatches++
		}
	}
	if actionMatches != 1 {
		t.Fatalf("GET /api/v1/tags expected 1 ASCII-deduped Action/action entry, got %v", gotTags)
	}
	if !slices.Contains(gotTags, "k-tag") || !slices.Contains(gotTags, kelvinTag) {
		t.Fatalf("GET /api/v1/tags must use pure ASCII folding (keeping both k-tag and U+212A), got %v", gotTags)
	}
	if !slices.Contains(gotTags, "alpha") || !slices.Contains(gotTags, "Beta") || !slices.Contains(gotTags, "b-only-tag") {
		t.Fatalf("GET /api/v1/tags missing merged tags: %v", gotTags)
	}
	for _, forbidden := range []string{"nsfw-series-tag", "nsfw-book-tag", "ph-series-tag", "ph-book-tag", "dis-series-tag", "dis-book-tag"} {
		if slices.Contains(gotTags, forbidden) {
			t.Fatalf("GET /api/v1/tags leaked %q to SFW/hidden user: %v", forbidden, gotTags)
		}
	}

	// 2. GET /api/v1/tags/book: global, library_id (normalized order cache reuse), series_id (DirectSeriesAccess), readlist_id.
	bookTagsGlobal := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(bookTagsGlobal, "action") || !slices.Contains(bookTagsGlobal, "b-only-tag") || slices.Contains(bookTagsGlobal, "nsfw-book-tag") {
		t.Fatalf("GET /api/v1/tags/book (SFW global) = %v", bookTagsGlobal)
	}
	bookTagsLibA := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-a", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(bookTagsLibA, "action") || slices.Contains(bookTagsLibA, "b-only-tag") {
		t.Fatalf("GET /api/v1/tags/book?library_id=tax-a = %v", bookTagsLibA)
	}
	// Multi-library parameter order normalization hits identical results & pinned cache.
	btAB := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-a&library_id=tax-b", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	btBA := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-b&library_id=tax-a", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Equal(btAB, btBA) {
		t.Fatalf("library_id order changed book tags: %v vs %v", btAB, btBA)
	}
	// ?series_id= direct access on personally hidden library succeeds, while NSFW / disabled series fail closed empty.
	btSeriesPH := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-ph", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Equal(btSeriesPH, []string{"ph-book-tag"}) {
		t.Fatalf("GET /api/v1/tags/book?series_id=s-ph = %v, want [ph-book-tag]", btSeriesPH)
	}
	btSeriesNSFW := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-nsfw", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btSeriesNSFW) != 0 {
		t.Fatalf("SFW user saw NSFW series book tags: %v", btSeriesNSFW)
	}
	btSeriesDis := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-dis", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btSeriesDis) != 0 {
		t.Fatalf("disabled series leaked book tags: %v", btSeriesDis)
	}
	// ?readlist_id= returns only visible books' tags (hiding NSFW book for SFW user; other user's readlist returns []).
	btRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-sfw", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(btRL, "ReadListShared") || !slices.Contains(btRL, "alpha") || slices.Contains(btRL, "nsfw-book-tag") {
		t.Fatalf("GET /api/v1/tags/book?readlist_id=rl-sfw = %v", btRL)
	}
	btOtherRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-owner", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btOtherRL) != 0 {
		t.Fatalf("other user's readlist leaked book tags: %v", btOtherRL)
	}
	// Owner with show_nsfw=1 sees NSFW book tags in own readlist.
	f.execSQL(`UPDATE users SET show_nsfw=1 WHERE id=?`, database.PrimaryAdminUserID)
	btOwnerRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-owner", "owner", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(btOwnerRL, "nsfw-book-tag") || !slices.Contains(btOwnerRL, "ReadListShared") {
		t.Fatalf("owner NSFW readlist book tags = %v", btOwnerRL)
	}

	// 3. Negative and overflow page parameters MUST NEVER panic (including /api/v1/authors).
	for _, target := range []string{
		"/api/v1/authors?page=-1&size=10",
		"/api/v1/authors?page=-999999&size=0",
		"/api/v1/authors?page=999999999999999999&size=50",
		"/api/v1/authors?unpaged=FALSE&page=-2&size=-5",
		"/api/v1/series?page=-5&size=0",
		"/api/v1/books?page=-5&size=0",
		"/api/v1/collections?page=-2&size=0",
		"/api/v1/readlists?page=-2&size=0",
	} {
		w := f.serve(http.MethodGet, target, "owner", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s, want 200", target, w.Code, w.Body.String())
		}
	}

	// 4. Safety caps: genres<=500, tags<=1000, publishers<=1000, v2/authors?unpaged=true<=2000.
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<510)
INSERT OR IGNORE INTO series_genres(series_id,genre) SELECT 's-a1',printf('cap-genre-%04d',i) FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT OR IGNORE INTO series_tags(series_id,tag) SELECT 's-a1',printf('cap-tag-%04d',i) FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
SELECT printf('pub-cap-%04d',i),'tax-a',printf('pc-%04d',i),printf('PubCap %04d',i),printf('PubCap %04d',i),0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT INTO series_metadata(series_id,is_nsfw,publisher,updated_at)
SELECT printf('pub-cap-%04d',i),0,printf('CapPub-%04d',i),'2026-01-01T00:00:00Z' FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2010)
INSERT OR IGNORE INTO series_authors(series_id,name,role) SELECT 's-a1',printf('CapAuthor-%04d',i),'writer' FROM n`)
	f.execSQL(`UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`)

	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/genres", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 500 {
		t.Fatalf("GET /api/v1/genres len=%d, want cap 500", len(got))
	}
	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 1000 {
		t.Fatalf("GET /api/v1/tags len=%d, want cap 1000", len(got))
	}
	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/publishers", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 1000 {
		t.Fatalf("GET /api/v1/publishers len=%d, want cap 1000", len(got))
	}
	wAuthorsV2 := f.serve(http.MethodGet, "/api/v2/authors?unpaged=TRUE", "owner", thirdPartyContractPassword, nil, nil)
	if wAuthorsV2.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/authors?unpaged=TRUE status=%d body=%s", wAuthorsV2.Code, wAuthorsV2.Body.String())
	}
	var authorsV2Page struct {
		Content       []map[string]any `json:"content"`
		TotalElements int              `json:"totalElements"`
	}
	if err := json.Unmarshal(wAuthorsV2.Body.Bytes(), &authorsV2Page); err != nil {
		t.Fatal(err)
	}
	if len(authorsV2Page.Content) != 2000 || authorsV2Page.TotalElements != 2000 {
		t.Fatalf("GET /api/v2/authors?unpaged=TRUE len=%d total=%d, want 2000/2000", len(authorsV2Page.Content), authorsV2Page.TotalElements)
	}
}

func TestThirdPartyClientLibraryDTOPaginationV2FilterAndColdPagesSSE(t *testing.T) {
	t.Parallel()

	t.Run("komga_library_dto_20_official_fields", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "dto-lib", Name: "DTOLib", ProviderType: database.ProviderLocal, RootCID: "local:/dto", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}

		checkDTO := func(t *testing.T, dto map[string]any) {
			t.Helper()
			boolExpect := map[string]bool{
				"unavailable":                       false,
				"scanForceModifiedTime":             false,
				"scanOnStartup":                     false,
				"scanCbx":                           true,
				"scanPdf":                           true,
				"scanEpub":                          true,
				"repairExtensions":                  false,
				"convertToCbz":                      false,
				"emptyTrashAfterScan":               false,
				"hashFiles":                         false,
				"hashPages":                         false,
				"hashKoreader":                      false,
				"analyzeDimensions":                 false,
				"importComicInfoSeriesAppendVolume": false,
				"importMylarSeries":                 false,
				"importLocalArtwork":                false,
				"importBarcodeIsbn":                 false,
			}
			for field, want := range boolExpect {
				got, ok := dto[field].(bool)
				if !ok || got != want {
					t.Fatalf("komgaLibraryDTO[%q] = %#v (ok=%v), want %v", field, dto[field], ok, want)
				}
			}
			if dto["scanInterval"] != "DISABLED" {
				t.Fatalf("komgaLibraryDTO[scanInterval] = %#v, want DISABLED", dto["scanInterval"])
			}
			if dto["seriesCover"] != "FIRST" {
				t.Fatalf("komgaLibraryDTO[seriesCover] = %#v, want FIRST", dto["seriesCover"])
			}
			excl, ok := dto["scanDirectoryExclusions"].([]any)
			if !ok || len(excl) != 0 {
				t.Fatalf("komgaLibraryDTO[scanDirectoryExclusions] = %#v, want []", dto["scanDirectoryExclusions"])
			}
		}

		wList := f.serve(http.MethodGet, "/api/v1/libraries", "owner", thirdPartyContractPassword, nil, nil)
		if wList.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/libraries status=%d", wList.Code)
		}
		var libs []map[string]any
		if err := json.Unmarshal(wList.Body.Bytes(), &libs); err != nil || len(libs) != 1 {
			t.Fatalf("decode libraries len=%d err=%v", len(libs), err)
		}
		checkDTO(t, libs[0])

		wOne := f.serve(http.MethodGet, "/api/v1/libraries/dto-lib", "owner", thirdPartyContractPassword, nil, nil)
		if wOne.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/libraries/dto-lib status=%d", wOne.Code)
		}
		var one map[string]any
		if err := json.Unmarshal(wOne.Body.Bytes(), &one); err != nil {
			t.Fatal(err)
		}
		checkDTO(t, one)
	})

	t.Run("unified_page_size_clamping_size_2000_no_truncation_and_unpaged_case", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "pg-lib", Name: "PageLib", ProviderType: database.ProviderLocal, RootCID: "local:/pg", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<505)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
SELECT printf('pg-s-%03d',i),'pg-lib',printf('c-%03d',i),printf('Series %03d',i),printf('Series %03d',i),0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM n`)
		f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<502)
INSERT INTO collections(id,user_id,name,ordered,kobo_sync,created_at,updated_at)
SELECT printf('pg-c-%03d',i),?,printf('Col %03d',i),0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM n`, database.PrimaryAdminUserID)
		f.execSQL(`INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES
('pg-rl-1',?,'RL 1','',0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
('pg-rl-2',?,'RL 2','',0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, database.PrimaryAdminUserID, database.PrimaryAdminUserID)

		// Series size=2000 must clamp to 500 in BOTH DB and DTO makePage -> last MUST be false, totalPages==2!
		wSer := f.serve(http.MethodGet, "/api/v1/series?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wSer.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/series?size=2000 status=%d", wSer.Code)
		}
		var serPage struct {
			Content       []map[string]any `json:"content"`
			Size          int              `json:"size"`
			TotalElements int              `json:"totalElements"`
			TotalPages    int              `json:"totalPages"`
			Last          bool             `json:"last"`
		}
		if err := json.Unmarshal(wSer.Body.Bytes(), &serPage); err != nil {
			t.Fatal(err)
		}
		if len(serPage.Content) != 500 || serPage.Size != 500 || serPage.TotalElements != 505 || serPage.TotalPages != 2 || serPage.Last {
			t.Fatalf("GET /api/v1/series?size=2000 = len:%d size:%d total:%d pages:%d last:%v, want 500/500/505/2/false",
				len(serPage.Content), serPage.Size, serPage.TotalElements, serPage.TotalPages, serPage.Last)
		}

		// Books size=2000 clamps DTO size to 1000.
		wBooks := f.serve(http.MethodGet, "/api/v1/books?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wBooks.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books?size=2000 status=%d", wBooks.Code)
		}
		var bookPage struct {
			Size int `json:"size"`
		}
		if err := json.Unmarshal(wBooks.Body.Bytes(), &bookPage); err != nil || bookPage.Size != 1000 {
			t.Fatalf("GET /api/v1/books?size=2000 size=%d err=%v, want 1000", bookPage.Size, err)
		}

		// Collections size=2000 clamps to 500 (last: false), and unpaged=TRUE returns all 502.
		wCol := f.serve(http.MethodGet, "/api/v1/collections?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wCol.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/collections?size=2000 status=%d", wCol.Code)
		}
		var colPage struct {
			Content       []map[string]any `json:"content"`
			Size          int              `json:"size"`
			TotalElements int              `json:"totalElements"`
			Last          bool             `json:"last"`
		}
		if err := json.Unmarshal(wCol.Body.Bytes(), &colPage); err != nil {
			t.Fatal(err)
		}
		if len(colPage.Content) != 500 || colPage.Size != 500 || colPage.TotalElements != 502 || colPage.Last {
			t.Fatalf("GET /api/v1/collections?size=2000 = len:%d size:%d total:%d last:%v, want 500/500/502/false",
				len(colPage.Content), colPage.Size, colPage.TotalElements, colPage.Last)
		}
		wColUnpaged := f.serve(http.MethodGet, "/api/v1/collections?unpaged=TRUE", "owner", thirdPartyContractPassword, nil, nil)
		if wColUnpaged.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/collections?unpaged=TRUE status=%d", wColUnpaged.Code)
		}
		var colUnpaged struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(wColUnpaged.Body.Bytes(), &colUnpaged); err != nil || len(colUnpaged.Content) != 502 {
			t.Fatalf("GET /api/v1/collections?unpaged=TRUE len=%d err=%v, want 502", len(colUnpaged.Content), err)
		}
		wRLUnpaged := f.serve(http.MethodGet, "/api/v1/readlists?unpaged=TrUe", "owner", thirdPartyContractPassword, nil, nil)
		if wRLUnpaged.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/readlists?unpaged=TrUe status=%d", wRLUnpaged.Code)
		}
		var rlUnpaged struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(wRLUnpaged.Body.Bytes(), &rlUnpaged); err != nil || len(rlUnpaged.Content) != 2 {
			t.Fatalf("GET /api/v1/readlists?unpaged=TrUe len=%d err=%v, want 2", len(rlUnpaged.Content), err)
		}
	})

	t.Run("books_list_direct_series_access_and_komga_v2_filter_tolerance", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		for _, lib := range []database.Library{
			{ID: "v2-a", Name: "V2A", ProviderType: database.ProviderLocal, RootCID: "local:/v2a", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-b", Name: "V2B", ProviderType: database.ProviderLocal, RootCID: "local:/v2b", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-ph", Name: "V2PH", ProviderType: database.ProviderLocal, RootCID: "local:/v2ph", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-dis", Name: "V2Dis", ProviderType: database.ProviderLocal, RootCID: "local:/v2dis", RootPath: t.TempDir(), Enabled: false},
		} {
			if err := f.store.UpsertLibrary(ctx, lib); err != nil {
				t.Fatal(err)
			}
		}
		f.seedSeriesBook("v2-a", "v2-sa", "WorkA", "v2-ba", "Vol01.cbz", "/WorkA/Vol01.cbz", 128)
		f.seedSeriesBook("v2-b", "v2-sb", "WorkB", "v2-bb", "Vol01.cbz", "/WorkB/Vol01.cbz", 128)
		f.seedSeriesBook("v2-ph", "v2-sph", "WorkPH", "v2-bph", "Vol01.cbz", "/WorkPH/Vol01.cbz", 128)
		f.seedSeriesBook("v2-dis", "v2-sdis", "WorkDis", "v2-bdis", "Vol01.cbz", "/WorkDis/Vol01.cbz", 128)
		f.execSQL(`INSERT INTO series_metadata(series_id,is_nsfw,sharing_labels_json,updated_at) VALUES
('v2-sa',0,'["vip"]','2026-01-01T00:00:00Z'),
('v2-sb',1,'[]','2026-01-01T00:00:00Z')`)

		reader, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "v2Reader", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SetUserPreferences(ctx, reader.ID, nil, &[]string{"v2-ph"}); err != nil {
			t.Fatal(err)
		}

		postList := func(t *testing.T, path, user, body string) []string {
			t.Helper()
			w := f.serve(http.MethodPost, path, user, thirdPartyContractPassword, strings.NewReader(body), map[string]string{
				"Content-Type": "application/json",
			})
			if w.Code != http.StatusOK {
				t.Fatalf("POST %s body=%s status=%d resp=%s", path, body, w.Code, w.Body.String())
			}
			var page struct {
				Content []struct {
					ID string `json:"id"`
				} `json:"content"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, len(page.Content))
			for i, item := range page.Content {
				ids[i] = item.ID
			}
			return ids
		}

		// 1. POST /api/v1/books/list hides personally hidden library globally, but returns it via DirectSeriesAccess when seriesId is set.
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{}`); !slices.Equal(ids, []string{"v2-ba"}) {
			t.Fatalf("global POST /books/list for v2Reader = %v, want [v2-ba]", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sph"}}}`); !slices.Equal(ids, []string{"v2-bph"}) {
			t.Fatalf("DirectSeriesAccess POST /books/list for personally hidden series = %v, want [v2-bph]", ids)
		}
		// Disabled & NSFW series remain fail-closed even with explicit seriesId.
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sdis"}}}`); len(ids) != 0 {
			t.Fatalf("disabled library leaked via POST /books/list: %v", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sb"}}}`); len(ids) != 0 {
			t.Fatalf("NSFW series leaked via POST /books/list to SFW user: %v", ids)
		}

		// 2. Komga v2 anyOf / allOf empty libraryId stripping + union vs intersection.
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"anyOf":[{"libraryId":{"operator":"is","value":""}},{"libraryId":{"operator":"is","value":"v2-a"}}]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("anyOf empty libraryId strip = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[{"libraryId":{"operator":"is","value":""}},{"libraryId":{"operator":"is","value":"v2-a"}}]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("allOf empty libraryId strip = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[{"libraryId":{"operator":"is","value":"v2-a"}},{"libraryId":{"operator":"is","value":"v2-b"}}]}}`); len(ids) != 0 {
			t.Fatalf("disjoint allOf libraryId should be empty, got %v", ids)
		}

		// 3. deleted / oneShot with {"operator":"is","value":false|true} and extended fields (sharingLabel, poster, mediaProfile) in allOf.
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[
			{"libraryId":{"operator":"is","value":"v2-a"}},
			{"deleted":{"operator":"is","value":false}},
			{"oneShot":{"operator":"is","value":false}},
			{"sharingLabel":{"operator":"is","value":"vip"}},
			{"poster":{"operator":"is","value":"GENERATED"}}
		]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("allOf deleted/oneShot/sharingLabel/poster = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"deleted":{"operator":"is","value":true}}}`); len(ids) != 0 {
			t.Fatalf("deleted is true should be empty, got %v", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "owner", `{"condition":{"allOf":[
			{"seriesId":{"operator":"is","value":"v2-sa"}},
			{"deleted":{"operator":"is","value":false}},
			{"mediaProfile":{"operator":"is","value":"DIVINA"}}
		]}}`); !slices.Equal(ids, []string{"v2-ba"}) {
			t.Fatalf("books/list allOf deleted/mediaProfile = %v, want [v2-ba]", ids)
		}
	})

	t.Run("cold_book_pages_emits_book_changed_sse_once_with_user_scope_isolation", func(t *testing.T) {
		cbzBytes := makeContractCBZ(t, 3)
		f := newThirdPartyContractFixture(t, map[string][]byte{
			"/ColdWork/Vol01.cbz": cbzBytes,
		})
		ctx := t.Context()

		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "sse-lib", Name: "SSELib", ProviderType: database.ProviderWebDAV, RootCID: "webdav:/", RootPath: "/", WebDAVAccountID: f.wdAcct.ID, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("sse-lib", "sse-ser", "ColdWork", "sse-book", "Vol01.cbz", "/ColdWork/Vol01.cbz", len(cbzBytes))

		// Restricted user has NO access to sse-lib.
		restricted, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "sseRestricted", Password: thirdPartyContractPassword, AllLibraries: false,
		})
		if err != nil {
			t.Fatal(err)
		}

		ownerCh, unsubOwner, ok := f.server.sse.subscribe(database.PrimaryAdminUserID)
		if !ok {
			t.Fatal("failed to subscribe owner SSE")
		}
		defer unsubOwner()
		restrictedCh, unsubRestricted, ok := f.server.sse.subscribe(restricted.ID)
		if !ok {
			t.Fatal("failed to subscribe restricted SSE")
		}
		defer unsubRestricted()

		// 1. Cold browse MUST do zero archive reads and emit zero BookChanged events.
		wBrowse := f.serve(http.MethodGet, "/api/v1/books/sse-book", "owner", thirdPartyContractPassword, nil, nil)
		if wBrowse.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/sse-book status=%d", wBrowse.Code)
		}
		f.trap.assertZeroReads(t, "cold book detail browse")
		select {
		case ev := <-ownerCh:
			t.Fatalf("unexpected SSE event during cold browse: %+v", ev)
		default:
		}

		// 2. First explicit /pages call indexes the cold book and emits BookChanged to owner ONLY.
		f.trap.disarm()
		wPages1 := f.serve(http.MethodGet, "/api/v1/books/sse-book/pages", "owner", thirdPartyContractPassword, nil, nil)
		if wPages1.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/sse-book/pages status=%d body=%s", wPages1.Code, wPages1.Body.String())
		}
		select {
		case ev := <-ownerCh:
			if ev.Event != "BookChanged" {
				t.Fatalf("SSE event type = %q, want BookChanged", ev.Event)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
				t.Fatal(err)
			}
			sseLibPub, err := f.store.PublicLibraryID(ctx, "sse-lib")
			if err != nil {
				t.Fatal(err)
			}
			if payload["bookId"] != "sse-book" || payload["seriesId"] != "sse-ser" || payload["libraryId"] != sseLibPub {
				t.Fatalf("BookChanged payload = %+v, want sse-book/sse-ser/%s", payload, sseLibPub)
			}
		case <-time.After(time.Second):
			t.Fatal("expected BookChanged SSE event after cold book /pages indexing")
		}
		select {
		case ev := <-restrictedCh:
			t.Fatalf("unauthorized user received BookChanged SSE event: %+v", ev)
		default:
		}

		// 3. Second /pages call on now-warm book MUST NOT duplicate BookChanged SSE.
		wPages2 := f.serve(http.MethodGet, "/api/v1/books/sse-book/pages", "owner", thirdPartyContractPassword, nil, nil)
		if wPages2.Code != http.StatusOK {
			t.Fatalf("second GET /api/v1/books/sse-book/pages status=%d", wPages2.Code)
		}
		select {
		case ev := <-ownerCh:
			t.Fatalf("warm book /pages must not emit duplicate BookChanged SSE: %+v", ev)
		default:
		}
	})
}
