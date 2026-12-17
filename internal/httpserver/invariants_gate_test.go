package httpserver

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func TestInvariantReadOnlyEndpointsNeverBumpShelfCatalog(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	ownerUser, _, err := f.store.UserByUsername(ctx, owner)
	if err != nil {
		t.Fatalf("UserByUsername(%q): %v", owner, err)
	}

	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": makeTestPNGBytes(t, 30, 80, 150),
		"002.png": makeTestPNGBytes(t, 90, 140, 200),
	})
	var archiveReads atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		archiveReads.Add(1)
		http.ServeContent(w, r, "remote.cbz", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(dav.Close)

	acct, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name:          "InvariantWD",
			BaseURL:       dav.URL,
			RatePerSecond: 100,
		},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []database.Library{
		{
			ID: "phys-standalone", Name: "Standalone WebDAV", ProviderType: database.ProviderWebDAV,
			WebDAVAccountID: acct.ID, RootCID: "webdav:phys-standalone", RootPath: "/standalone", Enabled: true,
		},
		{
			ID: "phys-member", Name: "Union Member WebDAV", ProviderType: database.ProviderWebDAV,
			WebDAVAccountID: acct.ID, RootCID: "webdav:phys-member", RootPath: "/member", Enabled: true,
		},
	} {
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-phys','phys-standalone','s-phys','Physical Series','Physical Series',1,?,?,'scan'),
      ('s-member','phys-member','s-member','Union Series','Union Series',1,?,?,'scan')`,
		now, now, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-phys','s-phys','phys-standalone','/Physical Series/01.cbz','s-phys','','01.cbz',?,1,?,?,'scan'),
      ('b-member','s-member','phys-member','/Union Series/01.cbz','s-member','','01.cbz',?,1,?,?,'scan')`,
		len(cbzBytes), now, now, len(cbzBytes), now, now)

	// Cold Bangumi series covers (bgm_cover_path is empty so first request triggers download & cache).
	f.sql(`INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_cover_url,bgm_cover_path,is_nsfw,updated_at)
VALUES('s-phys',100001,'https://lain.bgm.tv/pic/cover/l/00/10/100001.jpg','',0,?),
      ('s-member',100002,'https://lain.bgm.tv/pic/cover/l/00/10/100002.jpg','',0,?)`,
		now, now)

	if _, err := f.store.UpsertMetadataSource(ctx, database.MetadataSource{
		ID: "ext-gate", Kind: "offline_sqlite", Name: "Gate Catalog", Enabled: true, Ready: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{
		{
			BookID: "b-phys", SourceID: "ext-gate", EntryID: "phys-vol-1", RankOrder: 1,
			CoverKind: database.CoverKindHTTPURL, CoverRef: "https://covers.example.invalid/phys-vol-1.png",
			NSFWKnown: true,
		},
		{
			BookID: "b-member", SourceID: "ext-gate", EntryID: "union-vol-1", RankOrder: 1,
			CoverKind: database.CoverKindHTTPURL, CoverRef: "https://covers.example.invalid/union-vol-1.png",
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	var bgmCoverFetches atomic.Int32
	var bookCoverFetches atomic.Int32
	seriesCoverPNG := makeTestPNGBytes(t, 40, 100, 190)
	bookCoverPNG := makeTestPNGBytes(t, 160, 90, 50)
	f.server.thumbs.SetPublicBangumiCoverFetcher(func(_ context.Context, _ string, _ int64) ([]byte, error) {
		bgmCoverFetches.Add(1)
		return seriesCoverPNG, nil
	})
	f.server.thumbs.SetBookExternalCoverFetcher(func(_ context.Context, _, _, _, _ string) ([]byte, string, error) {
		bookCoverFetches.Add(1)
		return bookCoverPNG, "image/png", nil
	})

	unionLib, _, err := f.store.CreateUnionLibrary(ctx, "Union Gate Library", true, []string{"phys-member"})
	if err != nil {
		t.Fatal(err)
	}
	var unionSeriesID, unionBookID string
	if err := f.store.DB().QueryRowContext(ctx,
		`SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID,
	).Scan(&unionSeriesID); err != nil {
		t.Fatalf("find union series: %v", err)
	}
	if err := f.store.DB().QueryRowContext(ctx,
		`SELECT id FROM books WHERE series_id=? LIMIT 1`, unionSeriesID,
	).Scan(&unionBookID); err != nil {
		t.Fatalf("find union book: %v", err)
	}

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Gate Kobo Sync", "seriesIds": []string{"s-phys", unionSeriesID}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]any{"koboSync": true}, 204)
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Gate Kobo"})

	readCatalogRev := func() int64 {
		t.Helper()
		var catalog int64
		if err := f.store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalog); err != nil {
			t.Fatalf("query shelf_revision.catalog: %v", err)
		}
		return catalog
	}

	initialCatalog := readCatalogRev()
	if n := archiveReads.Load(); n != 0 {
		t.Fatalf("setup unexpectedly read archive %d times", n)
	}

	type checkCase struct {
		name   string
		method string
		path   string
		auth   string
	}
	scopedQuery := "?u=" + ownerUser.ID + "&v=1&defer=1"
	cases := []checkCase{
		{"physical series cold bgm thumbnail", http.MethodGet, "/api/v1/series/s-phys/thumbnail" + scopedQuery, owner},
		{"union series cold bgm thumbnail", http.MethodGet, "/api/v1/series/" + unionSeriesID + "/thumbnail" + scopedQuery, owner},
		{"physical book cold candidate thumbnail", http.MethodGet, "/api/v1/books/b-phys/thumbnail" + scopedQuery, owner},
		{"union book cold candidate thumbnail", http.MethodGet, "/api/v1/books/" + unionBookID + "/thumbnail" + scopedQuery, owner},
		{"bookshelf series list", http.MethodGet, "/admin/api/bookshelf/series", owner},
		{"physical series detail", http.MethodGet, "/admin/api/series/s-phys/detail", owner},
		{"union series detail", http.MethodGet, "/admin/api/series/" + unionSeriesID + "/detail", owner},
		{"kobo library sync", http.MethodGet, devicePath + "/v1/library/sync", ""},
		{"kobo head physical book download", http.MethodHead, devicePath + "/v1/books/comic:b-phys/download", ""},
		{"kobo head union book download", http.MethodHead, devicePath + "/v1/books/comic:" + unionBookID + "/download", ""},
	}

	for _, tc := range cases {
		rec := f.request(tc.method, tc.path, tc.auth, nil, nil, http.StatusOK)
		if tc.method == http.MethodGet && rec.Body.Len() == 0 {
			t.Fatalf("%s returned empty body", tc.name)
		}
		if got := readCatalogRev(); got != initialCatalog {
			t.Fatalf("%s (%s %s) bumped shelf_revision.catalog from %d to %d",
				tc.name, tc.method, tc.path, initialCatalog, got)
		}
		if reads := archiveReads.Load(); reads != 0 {
			t.Fatalf("%s (%s %s) implicitly read archive bytes (%d reads), want 0",
				tc.name, tc.method, tc.path, reads)
		}
	}

	if bgmCoverFetches.Load() < 2 {
		t.Fatalf("expected cold Bangumi cover fetcher to execute for both physical and union series, got %d", bgmCoverFetches.Load())
	}
	if bookCoverFetches.Load() < 2 {
		t.Fatalf("expected cold book cover candidate fetcher to execute for both physical and union books, got %d", bookCoverFetches.Load())
	}
	qStatus := f.server.kobo.Queue.Status()
	if len(qStatus.QueuedJobs) != 0 || qStatus.ActiveJob != nil || qStatus.CompletedCount != 0 || qStatus.FailedCount != 0 {
		t.Fatalf("read-only Kobo sync/HEAD unexpectedly triggered conversion queue: %+v", qStatus)
	}
}

func TestInvariantSourceChokePoints(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	countFileLines := func(path string) int {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if text == "" {
			return 0
		}
		text = strings.TrimSuffix(text, "\n")
		return strings.Count(text, "\n") + 1
	}

	// 1. Root AGENTS.md must stay compact (<= 150 lines).
	agentsPath := filepath.Join(repoRoot, "AGENTS.md")
	if lines := countFileLines(agentsPath); lines > 150 {
		t.Fatalf("root AGENTS.md has %d lines, limit is 150", lines)
	}

	// 2. Monolithic static/ui/app.js must not exist; static/ui/src/*.js must be non-empty and each <= 3500 lines.
	legacyAppJS := filepath.Join(repoRoot, "internal", "httpserver", "static", "ui", "app.js")
	if _, err := os.Stat(legacyAppJS); err == nil {
		t.Fatalf("legacy monolithic %s must not exist", legacyAppJS)
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat %s: %v", legacyAppJS, err)
	}

	uiSrcDir := filepath.Join(repoRoot, "internal", "httpserver", "static", "ui", "src")
	entries, err := os.ReadDir(uiSrcDir)
	if err != nil {
		t.Fatalf("read %s: %v", uiSrcDir, err)
	}
	jsCount := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		jsCount++
		p := filepath.Join(uiSrcDir, entry.Name())
		if lines := countFileLines(p); lines > 3500 {
			t.Fatalf("UI module %s has %d lines, limit is 3500", entry.Name(), lines)
		}
	}
	if jsCount == 0 {
		t.Fatalf("expected non-empty modular JS files in %s", uiSrcDir)
	}

	// 3. Kobo read-only endpoints (kobo_sync.go, koboMetadata, koboGetState, koboThumbnail,
	//    and the HEAD branch of koboDownload) must never invoke conversion, auto-preconversion,
	//    or implicit archive-unpacking entry points (Rev44-P2-6).
	forbiddenKoboReadOnlyCalls := []string{
		"EnqueueComics",
		"EnqueueSyncedBooks",
		"EnqueueSyncedWindow",
		"EnqueueSyncedWindowForUser",
		"EnqueueSyncedWindowForDevice",
		"TriggerSyncedWindow",
		"TriggerSyncedWindowForUser",
		"TriggerSyncedWindowForDevice",
		"triggerKoboAutoPreconvert",
		"triggerKoboAutoPreconvertForUser",
		"triggerKoboAutoPreconvertForDevice",
		"EnsureComic",
		"VisitConversionPages",
		"ListPages",
		"GetPage",
	}
	forbiddenKoboCallSet := make(map[string]struct{}, len(forbiddenKoboReadOnlyCalls))
	for _, name := range forbiddenKoboReadOnlyCalls {
		forbiddenKoboCallSet[name] = struct{}{}
	}
	checkNoForbiddenKoboASTCalls := func(fileLabel, scopeLabel string, node ast.Node) {
		t.Helper()
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if _, banned := forbiddenKoboCallSet[x.Sel.Name]; banned {
					t.Fatalf("%s (%s) must not reference forbidden conversion/unpack symbol %q (§5.1/§5.4)", fileLabel, scopeLabel, x.Sel.Name)
				}
			case *ast.Ident:
				if _, banned := forbiddenKoboCallSet[x.Name]; banned {
					t.Fatalf("%s (%s) must not reference forbidden conversion/unpack symbol %q (§5.1/§5.4)", fileLabel, scopeLabel, x.Name)
				}
			}
			return true
		})
	}
	parseGoAST := func(relPath string) (*token.FileSet, *ast.File, []byte) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(relPath))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", full, err)
		}
		return fset, fileAST, raw
	}
	findFuncDecl := func(fileAST *ast.File, funcName string) *ast.FuncDecl {
		for _, decl := range fileAST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && fn.Name.Name == funcName && fn.Body != nil {
				return fn
			}
		}
		return nil
	}

	_, koboSyncAST, koboSyncRaw := parseGoAST("internal/httpserver/kobo_sync.go")
	koboSyncSrc := string(koboSyncRaw)
	for _, forbidden := range []string{
		"EnqueueComics",
		"EnqueueSyncedBooks",
		"EnqueueSyncedWindow",
		"TriggerSyncedWindow",
		"triggerKoboAutoPreconvert",
		"EnsureComic",
		"VisitConversionPages",
	} {
		if strings.Contains(koboSyncSrc, forbidden) {
			t.Fatalf("kobo_sync.go must not reference %s during read-only library/sync", forbidden)
		}
	}
	if fn := findFuncDecl(koboSyncAST, "koboSync"); fn == nil {
		t.Fatalf("kobo_sync.go: koboSync handler not found")
	} else {
		checkNoForbiddenKoboASTCalls("internal/httpserver/kobo_sync.go", "koboSync", fn.Body)
	}

	// 3b. kobo.go must delegate ComicCacheKey to internal/kobo (single source of truth),
	// register 404 static paths, Reading Services stubs, and OIDC stubs before koboFallbackOK,
	// and keep all read-only Kobo handlers (koboMetadata, koboThumbnail, koboDownload HEAD branch)
	// plus kobo_state.go:koboGetState free of background preconversion / implicit unpack calls.
	koboFset, koboAST, koboRaw := parseGoAST("internal/httpserver/kobo.go")
	koboSrc := string(koboRaw)
	if strings.Contains(koboSrc, "func koboComicCacheKey(") {
		t.Fatalf("kobo.go must use kobo.ComicCacheKey instead of duplicating koboComicCacheKey")
	}
	for _, roName := range []string{"koboMetadata", "koboThumbnail"} {
		fn := findFuncDecl(koboAST, roName)
		if fn == nil {
			t.Fatalf("internal/httpserver/kobo.go: %s handler not found", roName)
		}
		checkNoForbiddenKoboASTCalls("internal/httpserver/kobo.go", roName, fn.Body)
	}
	_, koboStateAST, _ := parseGoAST("internal/httpserver/kobo_state.go")
	if fn := findFuncDecl(koboStateAST, "koboGetState"); fn == nil {
		t.Fatalf("internal/httpserver/kobo_state.go: koboGetState handler not found")
	} else {
		checkNoForbiddenKoboASTCalls("internal/httpserver/kobo_state.go", "koboGetState", fn.Body)
	}
	koboDownloadFn := findFuncDecl(koboAST, "koboDownload")
	if koboDownloadFn == nil {
		t.Fatalf("internal/httpserver/kobo.go: koboDownload handler not found")
	}
	var headIfStmt *ast.IfStmt
	var ensureComicPos token.Pos
	ast.Inspect(koboDownloadFn.Body, func(n ast.Node) bool {
		if ifStmt, ok := n.(*ast.IfStmt); ok && headIfStmt == nil {
			if bin, ok := ifStmt.Cond.(*ast.BinaryExpr); ok && bin.Op == token.EQL {
				condStart := koboFset.Position(ifStmt.Cond.Pos()).Offset
				condEnd := koboFset.Position(ifStmt.Cond.End()).Offset
				if condStart >= 0 && condEnd > condStart && condEnd <= len(koboRaw) {
					condText := strings.ReplaceAll(string(koboRaw[condStart:condEnd]), " ", "")
					if condText == "r.Method==http.MethodHead" || condText == "http.MethodHead==r.Method" {
						headIfStmt = ifStmt
					}
				}
			}
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "EnsureComic" && !ensureComicPos.IsValid() {
			ensureComicPos = sel.Pos()
		}
		return true
	})
	if headIfStmt == nil {
		t.Fatalf("internal/httpserver/kobo.go: koboDownload missing r.Method == http.MethodHead read-only guard")
	}
	checkNoForbiddenKoboASTCalls("internal/httpserver/kobo.go", "koboDownload[HEAD]", headIfStmt.Body)
	if len(headIfStmt.Body.List) == 0 {
		t.Fatalf("internal/httpserver/kobo.go: koboDownload HEAD branch must not be empty")
	}
	if _, endsWithReturn := headIfStmt.Body.List[len(headIfStmt.Body.List)-1].(*ast.ReturnStmt); !endsWithReturn {
		t.Fatalf("internal/httpserver/kobo.go: koboDownload HEAD branch must unconditionally return before comic conversion")
	}
	if !ensureComicPos.IsValid() || headIfStmt.End() >= ensureComicPos {
		t.Fatalf("internal/httpserver/kobo.go: koboDownload HEAD branch must execute and return before EnsureComic")
	}
	fallbackIdx := strings.Index(koboSrc, `r.HandleFunc("/*", s.koboFallbackOK)`)
	if fallbackIdx < 0 {
		t.Fatalf("kobo.go missing koboFallbackOK catch-all registration")
	}
	for _, wantBeforeFallback := range []string{
		`r.HandleFunc("/ereader"`,
		`r.HandleFunc("/userguide"`,
		`r.HandleFunc("/dictionaries"`,
		`r.HandleFunc("/api/v1/ReadingSessions"`,
		`r.Get("/.well-known/openid-configuration"`,
	} {
		idx := strings.Index(koboSrc, wantBeforeFallback)
		if idx < 0 || idx > fallbackIdx {
			t.Fatalf("kobo.go must register %s before koboFallbackOK", wantBeforeFallback)
		}
	}

	// 4. Non-test production Go files under internal/ (except internal/database/tx.go)
	// must route main-DB write transactions through Store.WithTx instead of calling .DB().BeginTx(.
	internalDir := filepath.Join(repoRoot, "internal")
	var directBeginTxHits []string
	if err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "internal/database/tx.go" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), ".DB().BeginTx(") {
			directBeginTxHits = append(directBeginTxHits, relSlash)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", internalDir, err)
	}
	if len(directBeginTxHits) > 0 {
		t.Fatalf("production files must use Store.WithTx instead of .DB().BeginTx(: %s", strings.Join(directBeginTxHits, ", "))
	}

	// 5. §5.8 PDFium WASM process-wide wazero.CompilationCache lifecycle contract:
	//    internal/archive/pdf_render.go must attach sharedPDFCompilationCache() in init()
	//    and pdfRenderer.close() must never close the shared compilation cache.
	pdfRenderPath := filepath.Join(repoRoot, "internal", "archive", "pdf_render.go")
	pdfRenderRaw, err := os.ReadFile(pdfRenderPath)
	if err != nil {
		t.Fatalf("read %s: %v", pdfRenderPath, err)
	}
	pdfRenderSrc := string(pdfRenderRaw)
	for _, want := range []string{
		"wazero.NewCompilationCache()",
		"WithCompilationCache(sharedPDFCompilationCache())",
	} {
		if !strings.Contains(pdfRenderSrc, want) {
			t.Fatalf("internal/archive/pdf_render.go must contain %q (§5.8)", want)
		}
	}
	pdfFset := token.NewFileSet()
	pdfAST, err := parser.ParseFile(pdfFset, pdfRenderPath, pdfRenderRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", pdfRenderPath, err)
	}
	foundPDFClose := false
	for _, decl := range pdfAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "close" || fn.Recv == nil || fn.Body == nil {
			continue
		}
		foundPDFClose = true
		start := pdfFset.Position(fn.Body.Pos()).Offset
		end := pdfFset.Position(fn.Body.End()).Offset
		if start >= 0 && end > start && end <= len(pdfRenderRaw) {
			closeBody := string(pdfRenderRaw[start:end])
			if strings.Contains(closeBody, "pdfCompilationCache") || strings.Contains(closeBody, "sharedPDFCompilationCache") {
				t.Fatalf("internal/archive/pdf_render.go pdfRenderer.close() must never close the shared wazero.CompilationCache (§5.8)")
			}
		}
	}
	if !foundPDFClose {
		t.Fatalf("internal/archive/pdf_render.go: pdfRenderer.close() not found")
	}

	// 6. §5.8 Production Go files (excluding internal/database/testopen.go) must never call OpenTestStore.
	var openTestStoreHits []string
	for _, dirName := range []string{"internal", "cmd", "mobile"} {
		dirPath := filepath.Join(repoRoot, dirName)
		if _, err := os.Stat(dirPath); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(dirPath, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if relSlash == "internal/database/testopen.go" {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(raw), "OpenTestStore") {
				openTestStoreHits = append(openTestStoreHits, relSlash)
			}
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", dirPath, err)
		}
	}
	if len(openTestStoreHits) > 0 {
		t.Fatalf("production files must never call database.OpenTestStore: %s", strings.Join(openTestStoreHits, ", "))
	}
}

func TestInvariantsFeedbackAndIngestGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	listProdGoFiles := func(dir string) []string {
		t.Helper()
		var files []string
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
		if len(files) == 0 {
			t.Fatalf("expected non-empty production Go files in %s", dir)
		}
		return files
	}

	// 1. internal/httpserver/feedback_admin.go must never use ParseMultipartForm
	// (Android gomobile cannot spill multipart temp files into /tmp).
	feedbackAdminPath := filepath.Join(repoRoot, "internal", "httpserver", "feedback_admin.go")
	feedbackAdminRaw, err := os.ReadFile(feedbackAdminPath)
	if err != nil {
		t.Fatalf("read %s: %v", feedbackAdminPath, err)
	}
	if strings.Contains(string(feedbackAdminRaw), "ParseMultipartForm") {
		t.Fatalf("internal/httpserver/feedback_admin.go must not contain ParseMultipartForm")
	}
	fset := token.NewFileSet()
	feedbackAdminAST, err := parser.ParseFile(fset, feedbackAdminPath, feedbackAdminRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", feedbackAdminPath, err)
	}
	ast.Inspect(feedbackAdminAST, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == "ParseMultipartForm" {
			t.Fatalf("internal/httpserver/feedback_admin.go must not reference ParseMultipartForm")
		}
		return true
	})

	// 2. Non-test Go files in internal/feedback/ must never call os.Getenv or os.LookupEnv
	// (prevent container env tampering from hijacking the locked feedback endpoint).
	feedbackFiles := listProdGoFiles(filepath.Join(repoRoot, "internal", "feedback"))
	for _, path := range feedbackFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(raw)
		if strings.Contains(src, "os.Getenv") || strings.Contains(src, "os.LookupEnv") {
			t.Fatalf("%s must not call os.Getenv or os.LookupEnv", path)
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		osAliases := map[string]bool{}
		hasDotOS := false
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil || unquoted != "os" {
				continue
			}
			if imp.Name == nil {
				osAliases["os"] = true
			} else if imp.Name.Name == "." {
				hasDotOS = true
			} else if imp.Name.Name != "_" {
				osAliases[imp.Name.Name] = true
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && osAliases[x.Name] && (node.Sel.Name == "Getenv" || node.Sel.Name == "LookupEnv") {
					t.Fatalf("%s must not call %s.%s", path, x.Name, node.Sel.Name)
				}
			case *ast.Ident:
				if hasDotOS && (node.Name == "Getenv" || node.Name == "LookupEnv") {
					t.Fatalf("%s must not call os.%s via dot-import", path, node.Name)
				}
			}
			return true
		})
	}

	// 3. Non-test Go files in internal/ingest/ must never import internal/extmeta
	// (preserve one-way SeriesScraper interface decoupling).
	ingestFiles := listProdGoFiles(filepath.Join(repoRoot, "internal", "ingest"))
	for _, path := range ingestFiles {
		fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", path, err)
		}
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if unquoted == "github.com/xJogger/fake-komga-115/internal/extmeta" || strings.HasSuffix(unquoted, "/internal/extmeta") {
				t.Fatalf("%s must not import %s", path, unquoted)
			}
		}
	}

	// 4. internal/ingest/, internal/database/scoped_refresh.go, and internal/database/union_scoped.go
	// must never invoke .DB().BeginTx( directly (all write transactions must go through Store.WithTx).
	beginTxTargets := append([]string(nil), ingestFiles...)
	beginTxTargets = append(beginTxTargets,
		filepath.Join(repoRoot, "internal", "database", "scoped_refresh.go"),
		filepath.Join(repoRoot, "internal", "database", "union_scoped.go"),
	)
	for _, path := range beginTxTargets {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(raw), ".DB().BeginTx(") {
			t.Fatalf("%s must not call .DB().BeginTx( directly; use Store.WithTx", path)
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "BeginTx" {
				return true
			}
			innerCall, ok := sel.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			if innerSel, ok := innerCall.Fun.(*ast.SelectorExpr); ok && innerSel.Sel.Name == "DB" {
				t.Fatalf("%s must not call .DB().BeginTx( directly; use Store.WithTx", path)
			}
			return true
		})
	}

	// 5. internal/diagnostics/diagnostics.go reFeedbackCode must NOT use leading/trailing \b
	// word boundaries so underscore/symbol-concatenated MAFB codes (e.g. _MAFB-..._) are redacted.
	diagPath := filepath.Join(repoRoot, "internal", "diagnostics", "diagnostics.go")
	diagRaw, err := os.ReadFile(diagPath)
	if err != nil {
		t.Fatalf("read %s: %v", diagPath, err)
	}
	diagAST, err := parser.ParseFile(fset, diagPath, diagRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", diagPath, err)
	}
	foundReFeedbackCode := false
	foundReFeedbackCodeCompact := false
	ast.Inspect(diagAST, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "reFeedbackCode" && name.Name != "reFeedbackCodeCompact" {
				continue
			}
			if i >= len(spec.Values) {
				t.Fatalf("%s: %s has no initializer", diagPath, name.Name)
			}
			call, ok := spec.Values[i].(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				t.Fatalf("%s: %s must initialize via regexp.MustCompile(pattern)", diagPath, name.Name)
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s: %s pattern must be a string literal", diagPath, name.Name)
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s pattern: %v", diagPath, name.Name, err)
			}
			if strings.Contains(pattern, `\b`) {
				t.Fatalf("%s: %s must not contain \\b word boundaries (breaks _MAFB-..._ redaction): %q", diagPath, name.Name, pattern)
			}
			if name.Name == "reFeedbackCode" {
				foundReFeedbackCode = true
			} else {
				foundReFeedbackCodeCompact = true
			}
		}
		return true
	})
	if !foundReFeedbackCode || !foundReFeedbackCodeCompact {
		t.Fatalf("%s: expected both reFeedbackCode (%v) and reFeedbackCodeCompact (%v)", diagPath, foundReFeedbackCode, foundReFeedbackCodeCompact)
	}

	// 6. Union NSFW propagation in internal/database/union.go and internal/database/union_scoped.go
	// must call enableBulk() before executing both the UPDATE and fallback INSERT stub writes.
	extractFuncSource := func(path, funcName string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		localFset := token.NewFileSet()
		fileAST, err := parser.ParseFile(localFset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != funcName || fn.Body == nil {
				continue
			}
			start := localFset.Position(fn.Body.Pos()).Offset
			end := localFset.Position(fn.Body.End()).Offset
			if start >= 0 && end > start && end <= len(raw) {
				return string(raw[start:end])
			}
		}
		t.Fatalf("%s: function %s not found", path, funcName)
		return ""
	}
	checkUnionNSFWBulkGuard := func(relPath, funcName string) {
		t.Helper()
		body := extractFuncSource(filepath.Join(repoRoot, relPath), funcName)
		checkWriteGuarded := func(guardToken, writeToken string) {
			t.Helper()
			guardIdx := strings.Index(body, guardToken)
			if guardIdx < 0 {
				t.Fatalf("%s (%s): missing NSFW pre-check token %q", relPath, funcName, guardToken)
			}
			writeIdx := strings.Index(body[guardIdx:], writeToken)
			if writeIdx < 0 {
				t.Fatalf("%s (%s): missing NSFW write %q after %q", relPath, funcName, writeToken, guardToken)
			}
			between := body[guardIdx : guardIdx+writeIdx]
			if !strings.Contains(between, "enableBulk()") {
				t.Fatalf("%s (%s): must invoke enableBulk() between %q and %q to prevent per-row shelf_revision trigger storms",
					relPath, funcName, guardToken, writeToken)
			}
		}
		checkWriteGuarded("if hasNSFWUpdate != 0", "UPDATE series_metadata SET is_nsfw=1")
		checkWriteGuarded("if hasNSFWStub != 0", "INSERT OR IGNORE INTO series_metadata(series_id, is_nsfw")
	}
	checkUnionNSFWBulkGuard("internal/database/union.go", "inheritUnionMetadataForSeriesTxWithNSFW")
	checkUnionNSFWBulkGuard("internal/database/union_scoped.go", "inheritUnionMetadataScopedTx")

	// 7. internal/ingest/providers.go collect115Dirs must guard recursive disappearance deletion
	// with off-by-one-safe MaxRecursiveDirs truncation tracking and enforceDepthCap differentiation.
	providersPath := filepath.Join(repoRoot, "internal", "ingest", "providers.go")
	providersRaw, err := os.ReadFile(providersPath)
	if err != nil {
		t.Fatalf("read %s: %v", providersPath, err)
	}
	providersSrc := string(providersRaw)
	collect115Body := extractFuncSource(providersPath, "collect115Dirs")
	for _, want := range []string{
		"len(out)+1+len(queue) >= MaxRecursiveDirs",
		"truncated = true",
		"if entry.recursive && !truncated",
		"existing115ParentCIDsForFullRel(ctx, lib.ID, startRelPath, true, true)",
	} {
		if !strings.Contains(collect115Body, want) {
			t.Fatalf("internal/ingest/providers.go (collect115Dirs): missing recursive truncation/diff guard %q", want)
		}
	}
	for _, want := range []string{
		"existingParentCIDsInLocalScope(ctx context.Context, libraryID, relDir string, recursive, enforceDepthCap bool)",
		"existing115ParentCIDsForFullRel(ctx context.Context, libraryID, fullRel string, recursive, enforceDepthCap bool)",
		"if !enforceDepthCap ||",
		"if enforceDepthCap {",
	} {
		if !strings.Contains(providersSrc, want) {
			t.Fatalf("internal/ingest/providers.go: missing enforceDepthCap contract %q", want)
		}
	}

	// 8. Frontend FEEDBACK_CATEGORIES in 90-cover-loader-and-init.js must align 1:1 with
	// backend Category constants in internal/feedback/service.go (zero dead options such as 'feature').
	feedbackSvcPath := filepath.Join(repoRoot, "internal", "feedback", "service.go")
	feedbackSvcAST, err := parser.ParseFile(fset, feedbackSvcPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", feedbackSvcPath, err)
	}
	backendCats := map[string]bool{}
	for _, decl := range feedbackSvcAST.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			typeIdent, ok := vs.Type.(*ast.Ident)
			if !ok || typeIdent.Name != "Category" {
				continue
			}
			for i := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: unquote Category const: %v", feedbackSvcPath, err)
				}
				backendCats[val] = true
			}
		}
	}
	if len(backendCats) == 0 {
		t.Fatalf("%s: failed to extract backend Category constants", feedbackSvcPath)
	}

	uiFeedbackPath := filepath.Join(repoRoot, "internal", "httpserver", "static", "ui", "src", "90-cover-loader-and-init.js")
	uiFeedbackRaw, err := os.ReadFile(uiFeedbackPath)
	if err != nil {
		t.Fatalf("read %s: %v", uiFeedbackPath, err)
	}
	reCatsBlock := regexp.MustCompile(`const\s+FEEDBACK_CATEGORIES\s*=\s*\[([\s\S]*?)\];`)
	catsMatch := reCatsBlock.FindSubmatch(uiFeedbackRaw)
	if len(catsMatch) < 2 {
		t.Fatalf("%s: failed to locate const FEEDBACK_CATEGORIES = [...]", uiFeedbackPath)
	}
	reCatEntry := regexp.MustCompile(`\[\s*'([^']+)'\s*,`)
	entryMatches := reCatEntry.FindAllSubmatch(catsMatch[1], -1)
	if len(entryMatches) == 0 {
		t.Fatalf("%s: FEEDBACK_CATEGORIES contains no entries", uiFeedbackPath)
	}
	frontendCats := map[string]bool{}
	for _, m := range entryMatches {
		cat := string(m[1])
		if cat == "feature" {
			t.Fatalf("%s: FEEDBACK_CATEGORIES must not include dead option 'feature'", uiFeedbackPath)
		}
		if frontendCats[cat] {
			t.Fatalf("%s: duplicate category %q in FEEDBACK_CATEGORIES", uiFeedbackPath, cat)
		}
		frontendCats[cat] = true
	}
	if len(frontendCats) != len(backendCats) {
		t.Fatalf("FEEDBACK_CATEGORIES count mismatch: frontend=%v backend=%v", frontendCats, backendCats)
	}
	for cat := range backendCats {
		if !frontendCats[cat] {
			t.Fatalf("FEEDBACK_CATEGORIES missing backend category %q (frontend=%v, backend=%v)", cat, frontendCats, backendCats)
		}
	}
	for cat := range frontendCats {
		if !backendCats[cat] {
			t.Fatalf("FEEDBACK_CATEGORIES has unsupported category %q not in backend (frontend=%v, backend=%v)", cat, frontendCats, backendCats)
		}
	}
}

func TestInvariantsRollupAndDiagnosticsGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Scan ALL internal/**/*.go files: forbid INSERT OR REPLACE INTO / REPLACE INTO on the 4 rollup-tracked tables.
	forbiddenReplaceRe := regexp.MustCompile("(?is)\\b(?:INSERT\\s+OR\\s+REPLACE|REPLACE)\\s+INTO\\s+(?:[\"'`\\[]?main[\"'`\\]]?\\.)?[\"'`\\[]?(zip_indexes|series_thumbnails|book_download_stats|cache_entries)\\b")
	internalDir := filepath.Join(repoRoot, "internal")
	fset := token.NewFileSet()
	var replaceHits []string
	if err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			return err
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if forbiddenReplaceRe.MatchString(val) {
				pos := fset.Position(lit.Pos())
				replaceHits = append(replaceHits, relSlash+":"+strconv.Itoa(pos.Line))
			}
			return true
		})
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", internalDir, err)
	}
	if len(replaceHits) > 0 {
		t.Fatalf("INSERT OR REPLACE / REPLACE INTO on rollup-tracked tables is forbidden (use ON CONFLICT DO UPDATE): %s", strings.Join(replaceHits, ", "))
	}

	// 2. Static source assertion on server.go writeDBErrorMessage:
	//    - 499 REQUEST_CANCELED returns before logging or recording diagnostics (§5.3)
	//    - 504 REQUEST_TIMEOUT logs Warn and records LevelWarn diagnostics event
	//    - 500 DATABASE_ERROR logs Error and records LevelError diagnostics event with sqliteCode and sanitized Detail
	serverPath := filepath.Join(repoRoot, "internal", "httpserver", "server.go")
	serverRaw, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatalf("read %s: %v", serverPath, err)
	}
	serverAST, err := parser.ParseFile(fset, serverPath, serverRaw, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", serverPath, err)
	}
	var writeDBBody string
	for _, decl := range serverAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "writeDBErrorMessage" || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Body.Pos()).Offset
		end := fset.Position(fn.Body.End()).Offset
		if start >= 0 && end > start && end <= len(serverRaw) {
			writeDBBody = string(serverRaw[start:end])
		}
	}
	if writeDBBody == "" {
		t.Fatal("server.go: writeDBErrorMessage not found")
	}
	cancelIdx := strings.Index(writeDBBody, `"REQUEST_CANCELED"`)
	timeoutIdx := strings.Index(writeDBBody, `"REQUEST_TIMEOUT"`)
	dbErrIdx := strings.Index(writeDBBody, `"DATABASE_ERROR"`)
	if cancelIdx < 0 || timeoutIdx <= cancelIdx || dbErrIdx <= timeoutIdx {
		t.Fatalf("writeDBErrorMessage must handle REQUEST_CANCELED before REQUEST_TIMEOUT before DATABASE_ERROR")
	}
	for _, want := range []string{
		`s.logger.Warn("database query timeout"`,
		`diagnostics.LevelWarn`,
		`Code:      "REQUEST_TIMEOUT"`,
		`diagnostics.LevelError`,
		`Code:      "DATABASE_ERROR"`,
		`database.SQLiteErrorCode(err)`,
		`redactRequestLogPath(r)`,
	} {
		if !strings.Contains(writeDBBody, want) {
			t.Fatalf("server.go writeDBErrorMessage missing required diagnostics/logging contract %q", want)
		}
	}
	if strings.Contains(writeDBBody, "err.Error()") {
		t.Fatal("server.go writeDBErrorMessage must never pass raw unsanitized err.Error() into diagnostics Detail")
	}

	// 3. Runtime verification of writeDBErrorMessage for 499 / 504 / 500 with real diagnostics.Recorder.
	f := newKoboHTTPFixture(t)
	diagRec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	f.server.WithDiagnostics(diagRec)

	// 499 REQUEST_CANCELED -> 0 diagnostic events (§5.3).
	rec499 := httptest.NewRecorder()
	req499 := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	f.server.writeDBErrorMessage(rec499, req499, context.Canceled, "")
	if rec499.Code != 499 {
		t.Fatalf("canceled status = %d, want 499", rec499.Code)
	}
	if got := diagRec.Recent(20); len(got) != 0 {
		t.Fatalf("499 REQUEST_CANCELED must not emit diagnostic events, got %+v", got)
	}

	// 504 REQUEST_TIMEOUT -> LevelWarn with method & matched chi route pattern.
	rec504 := httptest.NewRecorder()
	req504 := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	rctx504 := chi.NewRouteContext()
	rctx504.RoutePatterns = []string{"/admin/api/status"}
	req504 = req504.WithContext(context.WithValue(req504.Context(), chi.RouteCtxKey, rctx504))
	f.server.writeDBErrorMessage(rec504, req504, context.DeadlineExceeded, "")
	if rec504.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout status = %d, want 504", rec504.Code)
	}

	// 500 DATABASE_ERROR -> LevelError with sqliteCode != 0 and no raw err.Error() leak in Detail.
	_, sqlErr := f.store.DB().Exec(`INSERT INTO global_stats_rollup(id) VALUES(2)`)
	if sqlErr == nil || database.SQLiteErrorCode(sqlErr) == 0 {
		t.Fatalf("expected real SQLite constraint error, got %v (code=%d)", sqlErr, database.SQLiteErrorCode(sqlErr))
	}
	rec500 := httptest.NewRecorder()
	req500 := httptest.NewRequest(http.MethodGet, "/kobo/secret-token-123/v1/library/sync", nil)
	f.server.writeDBErrorMessage(rec500, req500, sqlErr, "")
	if rec500.Code != http.StatusInternalServerError {
		t.Fatalf("db error status = %d, want 500", rec500.Code)
	}

	events := diagRec.Recent(20)
	if len(events) != 2 {
		t.Fatalf("expected 2 diagnostic events (504 + 500), got %d: %+v", len(events), events)
	}
	if events[0].Level != diagnostics.LevelWarn || events[0].Code != "REQUEST_TIMEOUT" ||
		events[0].Status != 504 || events[0].Stage != "db_query" || events[0].Action != "timeout" ||
		events[0].Meta["method"] != "GET" || events[0].Meta["route"] != "/admin/api/status" {
		t.Fatalf("unexpected 504 diagnostic event: %+v", events[0])
	}
	if events[1].Level != diagnostics.LevelError || events[1].Code != "DATABASE_ERROR" ||
		events[1].Status != 500 || events[1].Stage != "db_query" ||
		events[1].Detail != "internal database error" ||
		strings.Contains(events[1].Detail, "CHECK") ||
		events[1].Meta["route"] != "/kobo/{token}" ||
		events[1].Meta["sqliteCode"] == float64(0) || events[1].Meta["sqliteCode"] == 0 {
		t.Fatalf("unexpected 500 diagnostic event: %+v", events[1])
	}
}

func TestAdminCacheStatsMergesPageAndPDFPageRollup(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()

	if cache.TypePDFPage != "pdf-pages" {
		t.Fatalf("cache.TypePDFPage = %q, want %q", cache.TypePDFPage, "pdf-pages")
	}

	// Write real cache entries for range, page, and pdf-pages (TypePDFPage) so
	// cache_entries triggers populate cache_stats_rollup with production cache_type values.
	for _, item := range []struct {
		cacheType string
		key       string
		size      int
	}{
		{cache.TypeRange, "range:1", 100},
		{cache.TypeRange, "range:2", 250},
		{cache.TypePage, "page:1", 400},
		{cache.TypePDFPage, "pdf:1", 500},
		{cache.TypePDFPage, "pdf:2", 600},
	} {
		if err := f.server.cache.Put(ctx, item.cacheType, item.key, bytes.Repeat([]byte("x"), item.size), 1<<20); err != nil {
			t.Fatalf("cache.Put(%s, %s): %v", item.cacheType, item.key, err)
		}
	}

	rec := f.request(http.MethodGet, "/admin/api/cache", "fixture-owner", nil, nil, http.StatusOK)
	payload := koboTestDecode[struct {
		Entries []database.CacheStats `json:"entries"`
	}](t, rec)

	byType := make(map[string]database.CacheStats, len(payload.Entries))
	for _, entry := range payload.Entries {
		byType[entry.Type] = entry
	}
	if len(payload.Entries) != 2 {
		t.Fatalf("GET /admin/api/cache entries len = %d (%+v), want 2", len(payload.Entries), payload.Entries)
	}
	gotRange, ok := byType[cache.TypeRange]
	if !ok || gotRange.Files != 2 || gotRange.Bytes != 350 {
		t.Fatalf("range entry = %+v (present=%v), want files=2 bytes=350", gotRange, ok)
	}
	gotPage, ok := byType[cache.TypePage]
	if !ok || gotPage.Files != 3 || gotPage.Bytes != 1500 {
		t.Fatalf("page entry (merged page+pdf-pages) = %+v (present=%v), want files=3 bytes=1500", gotPage, ok)
	}
}

func TestInvariantPrivateAuthVaryStaticGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	fset := token.NewFileSet()
	komgaPath := filepath.Join(repoRoot, "internal", "httpserver", "komga.go")
	komgaAST, err := parser.ParseFile(fset, komgaPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", komgaPath, err)
	}

	// 1. Assert writeKomgaPageImage and writeKomgaCover both call writePrivateAuthVary.
	requiredCallers := map[string]bool{
		"writeKomgaPageImage": false,
		"writeKomgaCover":     false,
	}
	foundHelper := false
	for _, decl := range komgaAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if fn.Name.Name == "writePrivateAuthVary" {
			foundHelper = true
			continue
		}
		if _, wanted := requiredCallers[fn.Name.Name]; !wanted {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "writePrivateAuthVary" {
				requiredCallers[fn.Name.Name] = true
				return false
			}
			return true
		})
	}
	if !foundHelper {
		t.Fatalf("%s: writePrivateAuthVary helper not found", komgaPath)
	}
	for fnName, called := range requiredCallers {
		if !called {
			t.Fatalf("%s: %s must call writePrivateAuthVary (§3.6)", komgaPath, fnName)
		}
	}

	// 2. Forbid hardcoded Vary headers containing Authorization anywhere in internal/httpserver/*.go
	//    (excluding *_test.go) outside the body of writePrivateAuthVary.
	httpDir := filepath.Join(repoRoot, "internal", "httpserver")
	entries, err := os.ReadDir(httpDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", httpDir, err)
	}
	exprContainsAuth := func(expr ast.Expr) bool {
		found := false
		ast.Inspect(expr, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err == nil && strings.Contains(strings.ToLower(val), "authorization") {
				found = true
				return false
			}
			return true
		})
		return found
	}
	isVaryStringLit := func(expr ast.Expr) bool {
		lit, ok := expr.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		val, err := strconv.Unquote(lit.Value)
		return err == nil && strings.EqualFold(strings.TrimSpace(val), "vary")
	}

	var violations []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		filePath := filepath.Join(httpDir, entry.Name())
		fileAST, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		var exemptStart, exemptEnd token.Pos
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == "writePrivateAuthVary" && fn.Body != nil {
				exemptStart, exemptEnd = fn.Body.Pos(), fn.Body.End()
			}
		}
		inExempt := func(pos token.Pos) bool {
			return exemptStart.IsValid() && pos >= exemptStart && pos <= exemptEnd
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				if inExempt(node.Pos()) || len(node.Args) < 2 {
					return true
				}
				sel, ok := node.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
					return true
				}
				if isVaryStringLit(node.Args[0]) && exprContainsAuth(node.Args[1]) {
					pos := fset.Position(node.Pos())
					violations = append(violations, entry.Name()+":"+strconv.Itoa(pos.Line))
				}
			case *ast.KeyValueExpr:
				if inExempt(node.Pos()) {
					return true
				}
				if isVaryStringLit(node.Key) && exprContainsAuth(node.Value) {
					pos := fset.Position(node.Pos())
					violations = append(violations, entry.Name()+":"+strconv.Itoa(pos.Line))
				}
			}
			return true
		})
	}
	if len(violations) > 0 {
		t.Fatalf("hardcoded Vary header containing Authorization outside writePrivateAuthVary (§3.6): %s", strings.Join(violations, ", "))
	}

	// 3. Assert invariants ledger documents section ### 3.6.
	invariantsText := readAllInvariantsDocs(t)
	if !strings.Contains(invariantsText, "### 3.6") {
		t.Fatalf("invariants ledger must contain ### 3.6 section for writePrivateAuthVary invariant")
	}
}

func TestClearCacheErrorNormalizationAndRedaction(t *testing.T) {
	f := newKoboHTTPFixture(t)
	diagRec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatalf("diagnostics.New: %v", err)
	}
	f.server.WithDiagnostics(diagRec)

	makeReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/admin/api/cache/thumbnail", nil)
		rctx := chi.NewRouteContext()
		rctx.RoutePatterns = []string{"/admin/api/cache/{cacheType}"}
		return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}

	// 1. context.Canceled -> 499 REQUEST_CANCELED, zero alerts (§5.3).
	rec499 := httptest.NewRecorder()
	f.server.writeCacheClearError(rec499, makeReq(), context.Canceled)
	if rec499.Code != 499 || !strings.Contains(rec499.Body.String(), "REQUEST_CANCELED") {
		t.Fatalf("canceled cache clear = %d %s, want 499 REQUEST_CANCELED", rec499.Code, rec499.Body.String())
	}
	if got := diagRec.Recent(10); len(got) != 0 {
		t.Fatalf("canceled cache clear must not emit diagnostics, got %+v", got)
	}

	// 2. context.DeadlineExceeded -> 504 REQUEST_TIMEOUT + LevelWarn in alerts.
	rec504 := httptest.NewRecorder()
	f.server.writeCacheClearError(rec504, makeReq(), context.DeadlineExceeded)
	if rec504.Code != http.StatusGatewayTimeout || !strings.Contains(rec504.Body.String(), "REQUEST_TIMEOUT") {
		t.Fatalf("timeout cache clear = %d %s, want 504 REQUEST_TIMEOUT", rec504.Code, rec504.Body.String())
	}

	// 3. SQLite error -> 500 DATABASE_ERROR with fixed safe message + LevelError with sqliteCode.
	_, sqlErr := f.store.DB().Exec(`INSERT INTO global_stats_rollup(id) VALUES(2)`)
	if sqlErr == nil || database.SQLiteErrorCode(sqlErr) == 0 {
		t.Fatalf("expected SQLite error, got %v", sqlErr)
	}
	recSQL := httptest.NewRecorder()
	f.server.writeCacheClearError(recSQL, makeReq(), sqlErr)
	if recSQL.Code != http.StatusInternalServerError || !strings.Contains(recSQL.Body.String(), "DATABASE_ERROR") ||
		!strings.Contains(recSQL.Body.String(), "failed to clear cache") || strings.Contains(recSQL.Body.String(), "CHECK") {
		t.Fatalf("sqlite cache clear = %d %s, want sanitized 500 DATABASE_ERROR", recSQL.Code, recSQL.Body.String())
	}

	// 4. Filesystem error -> 500 CACHE_CLEAR_FAILED with fixed safe message, never exposing local path.
	fsErr := &os.PathError{Op: "remove", Path: "/var/private/secret-cache-dir/thumb.webp", Err: os.ErrPermission}
	recFS := httptest.NewRecorder()
	f.server.writeCacheClearError(recFS, makeReq(), fsErr)
	if recFS.Code != http.StatusInternalServerError || !strings.Contains(recFS.Body.String(), "CACHE_CLEAR_FAILED") ||
		!strings.Contains(recFS.Body.String(), "failed to clear cache") {
		t.Fatalf("fs cache clear = %d %s, want 500 CACHE_CLEAR_FAILED", recFS.Code, recFS.Body.String())
	}
	if strings.Contains(recFS.Body.String(), "secret-cache-dir") || strings.Contains(recFS.Body.String(), "permission denied") {
		t.Fatalf("fs cache clear leaked local path or raw err.Error(): %s", recFS.Body.String())
	}

	events := diagRec.Recent(10)
	if len(events) != 3 {
		t.Fatalf("expected 3 diagnostic events (504 + sqlite + fs), got %d: %+v", len(events), events)
	}
	if events[0].Level != diagnostics.LevelWarn || events[0].Code != "REQUEST_TIMEOUT" ||
		events[1].Level != diagnostics.LevelError || events[1].Code != "DATABASE_ERROR" ||
		events[2].Level != diagnostics.LevelError || events[2].Code != "CACHE_CLEAR_FAILED" ||
		events[2].Detail != "failed to clear cache" {
		t.Fatalf("unexpected cache clear diagnostic events: %+v", events)
	}
	if exported := diagRec.ExportText(20); strings.Contains(exported, "secret-cache-dir") {
		t.Fatalf("diagnostics export leaked cache path:\n%s", exported)
	}
}

func TestInvariantScrapeEngineV2StaticGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Runtime CPUID gate on amd64 INT8 SIMD dispatch (docs/INVARIANTS.md §5.10):
	//    dot_int8_amd64.go must guard AVX2/SSSE3 behind cpu.X86.HasAVX2 / cpu.X86.HasSSSE3.
	dotAmd64Path := filepath.Join(repoRoot, "internal", "bangumi", "dot_int8_amd64.go")
	dotAmd64Raw, err := os.ReadFile(dotAmd64Path)
	if err != nil {
		t.Fatalf("read %s: %v", dotAmd64Path, err)
	}
	dotSrc := string(dotAmd64Raw)
	for _, needle := range []string{`"golang.org/x/sys/cpu"`, "cpu.X86.HasAVX2", "cpu.X86.HasSSSE3", "DotInt8Scalar"} {
		if !strings.Contains(dotSrc, needle) {
			t.Fatalf("%s must contain %s to guard SIMD dispatch on non-AVX2 CPUs", dotAmd64Path, needle)
		}
	}

	// 2. Pure embedded 1B/MASM v2 asset boundary: crosslingual_dict.go, phonetic.go, and
	//    micro_engine.go must use //go:embed and NEVER read external hot-override files or env vars.
	embedTargets := []struct {
		rel      string
		needEmb  bool
		embAsset string
	}{
		{"internal/bangumi/crosslingual_dict.go", true, "//go:embed assets/bgm_crosslingual_v2.bin.gz"},
		{"internal/bangumi/phonetic.go", true, "//go:embed assets/cjk_phonetic_v2.bin.gz"},
		{"internal/bangumi/micro_engine.go", true, "//go:embed assets/scrape_micro_v2.masm"},
		{"internal/bangumi/micro_engine_v2.go", false, ""},
	}
	fset := token.NewFileSet()
	for _, target := range embedTargets {
		full := filepath.Join(repoRoot, filepath.FromSlash(target.rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", target.rel, err)
		}
		src := string(raw)
		if target.needEmb && !strings.Contains(src, target.embAsset) {
			t.Fatalf("%s must embed %s (zero external hot-override files)", target.rel, target.embAsset)
		}
		for _, forbidden := range []string{"os.ReadFile", "os.Open", "os.Getenv", "os.LookupEnv"} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s must not call %s (pure embedded 1B/MASM v2 contract)", target.rel, forbidden)
			}
		}
		fileAST, err := parser.ParseFile(fset, full, raw, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", target.rel, err)
		}
		for _, imp := range fileAST.Imports {
			if unquoted, uErr := strconv.Unquote(imp.Path.Value); uErr == nil && unquoted == "os" {
				t.Fatalf("%s must not import os (pure embedded 1B/MASM v2 contract)", target.rel)
			}
		}
	}

	// 3. Zero GitHub Actions schedule/cron triggers across .github/workflows/*.yml|*.yaml.
	wfDir := filepath.Join(repoRoot, ".github", "workflows")
	if entries, err := os.ReadDir(wfDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yml") && !strings.HasSuffix(e.Name(), ".yaml")) {
				continue
			}
			wfPath := filepath.Join(wfDir, e.Name())
			raw, err := os.ReadFile(wfPath)
			if err != nil {
				t.Fatalf("read %s: %v", wfPath, err)
			}
			for lineNo, line := range strings.Split(string(raw), "\n") {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				lower := strings.ToLower(trimmed)
				if strings.HasPrefix(lower, "schedule:") || strings.HasPrefix(lower, "- cron:") || strings.HasPrefix(lower, "cron:") {
					t.Fatalf("%s:%d must not define schedule/cron triggers in GitHub Actions: %s", wfPath, lineNo+1, trimmed)
				}
			}
		}
	}

	// 4. Invariants ledger must document §5.10 ScrapeEngine v2 contract.
	invText := readAllInvariantsDocs(t)
	if !strings.Contains(invText, "### 5.10") {
		t.Fatalf("invariants ledger must contain ### 5.10 section for ScrapeEngine v2 contract")
	}
}

func TestInvariantV45WaveAAndWaveBGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	// 1. §5.11 Kobo device-side dismissed items contract:
	//    kobo.go must register DELETE /v1/library/{itemID}, override delete_entitlement in both modes,
	//    and return 204 (never 404) on missing items in koboDeleteEntitlement.
	koboSrc := readRel("internal/httpserver/kobo.go")
	for _, want := range []string{
		`r.Delete("/v1/library/{itemID}", s.koboDeleteEntitlement)`,
		`resources["delete_entitlement"] = base + "/v1/library/{RevisionId}"`,
		`w.WriteHeader(http.StatusNoContent)`,
	} {
		if !strings.Contains(koboSrc, want) {
			t.Fatalf("internal/httpserver/kobo.go missing §5.11 contract %q", want)
		}
	}
	koboDBSrc := readRel("internal/database/kobo.go")
	if !strings.Contains(koboDBSrc, "ON CONFLICT(device_id,item_type,item_id) DO NOTHING") {
		t.Fatal("internal/database/kobo.go DismissKoboDeviceItems must use ON CONFLICT DO NOTHING (§5.11)")
	}
	regroupSrc := readRel("internal/database/union_regroup.go")
	if !strings.Contains(regroupSrc, "INSERT INTO kobo_device_dismissed_items(") {
		t.Fatal("internal/database/union_regroup.go moveUnionRegroupState must migrate kobo_device_dismissed_items (§5.11)")
	}

	// 2. §5.12 Self-updater 3-tier discovery isolation & zero Windows system proxy reading:
	updaterSrc := readRel("internal/updater/updater.go")
	for _, want := range []string{
		`DefaultMirrorLatestURL        = "https://malpha.cc/releases/latest.json"`,
		`func isAllowedMirrorURL(`,
		`func isAllowedUpdateURL(`,
	} {
		if !strings.Contains(updaterSrc, want) {
			t.Fatalf("internal/updater/updater.go missing §5.12 contract %q", want)
		}
	}
	for _, forbidden := range []string{"golang.org/x/sys/windows/registry", "Internet Settings", "WinHttpGetIEProxyConfigForCurrentUser", "ProxyFromEnvironment"} {
		if strings.Contains(updaterSrc, forbidden) {
			t.Fatalf("internal/updater/updater.go must not read OS/env system proxy via %q (§5.12)", forbidden)
		}
	}
	// Ensure malpha.cc is never added into isAllowedUpdateURL download host whitelist.
	fset := token.NewFileSet()
	updAST, err := parser.ParseFile(fset, filepath.Join(repoRoot, "internal", "updater", "updater.go"), updaterSrc, 0)
	if err != nil {
		t.Fatalf("parse updater.go: %v", err)
	}
	for _, decl := range updAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "isAllowedUpdateURL" || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Body.Pos()).Offset
		end := fset.Position(fn.Body.End()).Offset
		if start >= 0 && end > start && end <= len(updaterSrc) {
			if strings.Contains(strings.ToLower(updaterSrc[start:end]), "malpha.cc") {
				t.Fatal("isAllowedUpdateURL must never whitelist malpha.cc for binary/checksum downloads (§5.12)")
			}
		}
	}

	// 3. §5.13 Sweep prefs & schedules strict decoupling + WithTx + zero REPLACE INTO:
	sweepPrefsSrc := readRel("internal/database/sweep_prefs.go")
	if !strings.Contains(sweepPrefsSrc, "s.WithTx(") || !strings.Contains(sweepPrefsSrc, "ON CONFLICT(library_id) DO UPDATE") {
		t.Fatal("internal/database/sweep_prefs.go must use Store.WithTx and ON CONFLICT DO UPDATE (§5.13)")
	}
	if strings.Contains(sweepPrefsSrc, "library_schedules") || strings.Contains(strings.ToUpper(sweepPrefsSrc), "REPLACE INTO") {
		t.Fatal("internal/database/sweep_prefs.go must remain decoupled from library_schedules and forbid REPLACE INTO (§5.13)")
	}
	schedulesSrc := readRel("internal/database/schedules.go")
	if strings.Contains(schedulesSrc, "library_sweep_prefs") {
		t.Fatal("internal/database/schedules.go must remain decoupled from library_sweep_prefs (§5.13)")
	}

	// 4. §5.13 Mixed union cover extraction filters by first-book winning physical layer provider
	//    and enforces runtime archive.WithLocalReplicaOnly to prevent remote failover:
	batchSrc := readRel("internal/thumbnail/batch.go")
	for _, want := range []string{
		"StartMissingUnboundFiltered(",
		"selectMissingUnboundFiltered(",
		"FROM union_book_sources ubs",
		"INDEXED BY idx_books_series_eff_number",
		"ORDER BY ubs.priority ASC",
		"archive.WithLocalReplicaOnly(",
		"archive.ErrLocalReplicaUnavailable",
	} {
		if !strings.Contains(batchSrc, want) {
			t.Fatalf("internal/thumbnail/batch.go missing §5.13 mixed-union filter contract %q", want)
		}
	}
	archiveSvcSrc := readRel("internal/archive/service.go")
	archiveOpenerSrc := readRel("internal/archive/reader_opener.go")
	if !strings.Contains(archiveSvcSrc, "func WithLocalReplicaOnly(") || !strings.Contains(archiveSvcSrc, "ErrLocalReplicaUnavailable") ||
		!strings.Contains(archiveOpenerSrc, "localReplicaOnlyFromContext(ctx)") {
		t.Fatal("internal/archive must enforce WithLocalReplicaOnly in both resolveCandidates and openBookReaderAtWithSize (§5.13)")
	}

	// 5. §5.13 Pipeline StartSweep is decoupled from library_schedules and offline index absence does not skip Stage 4 covers:
	pipeSrc := readRel("internal/pipeline/manager.go")
	for _, want := range []string{
		"func (m *Manager) StartSweep(",
		"sweepCoverApplicability(",
		"runAndWaitCoverFiltered(",
	} {
		if !strings.Contains(pipeSrc, want) {
			t.Fatalf("internal/pipeline/manager.go missing §5.13 sweep contract %q", want)
		}
	}

	// 6. §6.9 Bubble Worker single-inference timeout stays locked at 6000ms:
	bubbleSvcSrc := readRel("web/reader/host/BubbleDetectionService.ts")
	if !strings.Contains(bubbleSvcSrc, "const STICKER_WORKER_TIMEOUT_MS = 6000;") {
		t.Fatal("web/reader/host/BubbleDetectionService.ts must define STICKER_WORKER_TIMEOUT_MS = 6000 (§6.9)")
	}

	// 7. Invariants ledger must document §5.11, §5.12, §5.13, and STICKER_WORKER_TIMEOUT_MS = 6000.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{"### 5.11", "### 5.12", "### 5.13", "STICKER_WORKER_TIMEOUT_MS = 6000"} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required Wave A/B invariant documentation %q", needle)
		}
	}
}

func TestInvariantV451Gates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}
	parseRelAST := func(rel string) (*token.FileSet, *ast.File, []byte) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return fset, fileAST, raw
	}

	// 1. §5.8 cmd/server/main.go top-level line-1 watch-agent early branch:
	//    The very first statement in main() MUST be `if isWatchAgentInvocation(...) { os.Exit(runWatchAgent(...)) }`.
	mainFset, mainAST, mainRaw := parseRelAST("cmd/server/main.go")
	var mainFn *ast.FuncDecl
	for _, decl := range mainAST.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && fn.Name.Name == "main" && fn.Recv == nil {
			mainFn = fn
			break
		}
	}
	if mainFn == nil || mainFn.Body == nil || len(mainFn.Body.List) == 0 {
		t.Fatal("cmd/server/main.go: main() not found or empty")
	}
	firstStmt, ok := mainFn.Body.List[0].(*ast.IfStmt)
	if !ok {
		t.Fatalf("cmd/server/main.go: first statement of main() must be if isWatchAgentInvocation(...), got %T (§5.8)", mainFn.Body.List[0])
	}
	stmtStart := mainFset.Position(firstStmt.Pos()).Offset
	stmtEnd := mainFset.Position(firstStmt.End()).Offset
	if stmtStart < 0 || stmtEnd <= stmtStart || stmtEnd > len(mainRaw) {
		t.Fatal("cmd/server/main.go: unable to slice first statement")
	}
	firstStmtSrc := string(mainRaw[stmtStart:stmtEnd])
	for _, want := range []string{"isWatchAgentInvocation(", "os.Exit(", "runWatchAgent("} {
		if !strings.Contains(firstStmtSrc, want) {
			t.Fatalf("cmd/server/main.go: first statement of main() must contain %q (§5.8), got:\n%s", want, firstStmtSrc)
		}
	}

	// 2. §5.8 / §5.10 Repository-wide ban on adding new heavy func init() across production Go files.
	//    Only the strict lightweight lookup/CPUID/VFS allowlist may define package init().
	allowedInitFiles := map[string]bool{
		"internal/bangumi/dot_int8_amd64.go": true,
		"internal/cjk/cjk.go":                true,
		"internal/feedback/code.go":          true,
		"mobile/sqlite_vfs_android_amd64.go": true,
	}
	var unexpectedInits []string
	for _, rootDir := range []string{"cmd", "internal", "mobile"} {
		absDir := filepath.Join(repoRoot, rootDir)
		if _, err := os.Stat(absDir); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			fset := token.NewFileSet()
			fileAST, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range fileAST.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "init" {
					if !allowedInitFiles[relSlash] {
						pos := fset.Position(fn.Pos())
						unexpectedInits = append(unexpectedInits, relSlash+":"+strconv.Itoa(pos.Line))
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", absDir, err)
		}
	}
	if len(unexpectedInits) > 0 {
		t.Fatalf("unexpected production func init() declarations violate §5.8/§5.10 zero-heavy-init gate: %s", strings.Join(unexpectedInits, ", "))
	}

	// 3. §5.6 database.CD2WatchConfig must have ZERO Token/Secret fields and secret key must end with _secret.
	_, watchDBAST, watchDBRaw := parseRelAST("internal/database/watch_settings.go")
	watchDBSrc := string(watchDBRaw)
	if !strings.Contains(watchDBSrc, `SettingCD2WatchTokenSecret = "cd2_watch_token_secret"`) {
		t.Fatal("internal/database/watch_settings.go must define SettingCD2WatchTokenSecret = \"cd2_watch_token_secret\" (§5.6)")
	}
	foundCD2Struct := false
	ast.Inspect(watchDBAST, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name == nil || ts.Name.Name != "CD2WatchConfig" {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok || st.Fields == nil {
			return true
		}
		foundCD2Struct = true
		for _, field := range st.Fields.List {
			for _, name := range field.Names {
				lower := strings.ToLower(name.Name)
				if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password") {
					t.Fatalf("database.CD2WatchConfig must NEVER contain secret field %q (§5.6)", name.Name)
				}
			}
			if field.Tag != nil {
				lowerTag := strings.ToLower(field.Tag.Value)
				if strings.Contains(lowerTag, "token") || strings.Contains(lowerTag, "secret") || strings.Contains(lowerTag, "password") {
					t.Fatalf("database.CD2WatchConfig must NEVER expose secret JSON tag %s (§5.6)", field.Tag.Value)
				}
			}
		}
		return false
	})
	if !foundCD2Struct {
		t.Fatal("internal/database/watch_settings.go: type CD2WatchConfig struct not found")
	}

	// 4. §5.14 komgaBookThumbnail must only call GetBookCoverForThumbnail + GetForThumbnail (NEVER thumbs.Get),
	//    and komgaBookPageThumbnail / komgaPageImageHead must stay zero-implicit-unpack.
	_, thumbsAST, _ := parseRelAST("internal/httpserver/komga_thumbnails.go")
	findFunc := func(fileAST *ast.File, name string) *ast.FuncDecl {
		for _, decl := range fileAST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && fn.Name.Name == name && fn.Body != nil {
				return fn
			}
		}
		return nil
	}
	bookThumbFn := findFunc(thumbsAST, "komgaBookThumbnail")
	if bookThumbFn == nil {
		t.Fatal("internal/httpserver/komga_thumbnails.go: komgaBookThumbnail not found")
	}
	calledBookForThumb := false
	calledSeriesForThumb := false
	ast.Inspect(bookThumbFn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "GetBookCoverForThumbnail":
			calledBookForThumb = true
		case "GetForThumbnail":
			calledSeriesForThumb = true
		case "Get":
			if recvSel, ok := sel.X.(*ast.SelectorExpr); ok && recvSel.Sel.Name == "thumbs" {
				t.Fatalf("komgaBookThumbnail must not invoke thumbs.Get() — use GetForThumbnail() (§5.14)")
			}
			if recvIdent, ok := sel.X.(*ast.Ident); ok && strings.Contains(strings.ToLower(recvIdent.Name), "thumb") {
				t.Fatalf("komgaBookThumbnail must not invoke %s.Get() — use GetForThumbnail() (§5.14)", recvIdent.Name)
			}
		case "ListPages", "GetPage", "EnsureComic", "OpenBook":
			t.Fatalf("komgaBookThumbnail must not invoke archive-unpacking method %s() (§5.14)", sel.Sel.Name)
		}
		return true
	})
	if !calledBookForThumb || !calledSeriesForThumb {
		t.Fatalf("komgaBookThumbnail must call both GetBookCoverForThumbnail (%v) and GetForThumbnail (%v) (§5.14)",
			calledBookForThumb, calledSeriesForThumb)
	}
	for _, fnName := range []string{"komgaBookPageThumbnail", "komgaPageImageHead"} {
		fn := findFunc(thumbsAST, fnName)
		if fn == nil {
			t.Fatalf("internal/httpserver/komga_thumbnails.go: %s not found", fnName)
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "ListPages", "GetPage", "EnsureComic", "OpenBook":
					t.Fatalf("%s must stay strictly zero-implicit-unpack; found %s (§5.14)", fnName, sel.Sel.Name)
				}
			}
			return true
		})
	}

	// 5. §2.6 Unified EventCoalescer funnel & bounded readLocalIngestFS timeout slot.
	for _, rel := range []string{"internal/fswatch/manager.go", "internal/cd2watch/subscriber.go"} {
		src := readRel(rel)
		if !strings.Contains(src, "NewEventCoalescer(") {
			t.Fatalf("%s must funnel events through fswatch.NewEventCoalescer (§2.6)", rel)
		}
	}
	providersSrc := readRel("internal/ingest/providers.go")
	for _, want := range []string{"func readLocalIngestFS[", "callLocalCleanRoot(", "callLocalStat(", "callLocalListDirectory("} {
		if !strings.Contains(providersSrc, want) {
			t.Fatalf("internal/ingest/providers.go missing bounded local I/O helper %q (§2.6)", want)
		}
	}

	// 6. §5.6 Unmatched /api/v1/* & /api/v2/* diagnostic path redaction contract.
	serverSrc := readRel("internal/httpserver/server.go")
	for _, want := range []string{"sanitizeUnmatchedKomgaAPIPath(", "diagnosticRouteForHTTPStatus(", `return "<unmatched>"`} {
		if !strings.Contains(serverSrc, want) {
			t.Fatalf("internal/httpserver/server.go missing §5.6 HTTP status diagnostics redaction contract %q", want)
		}
	}

	// 7. Invariants ledger must document v4.5.1 Wave 1/2 contracts across §2.6, §5.6, §5.8, §5.14, and §6.1.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{
		"### 5.14",
		"cd2_watch_token_secret",
		"isWatchAgentInvocation",
		"EventCoalescer",
		"readLocalIngestFS",
		"GetForThumbnail",
		"https://malpha.cc/guide/realtime-watch",
		"img.cover-empty",
	} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required v4.5.1 invariant documentation %q", needle)
		}
	}
}

func TestInvariantV452Gates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}
	parseRelAST := func(rel string) (*token.FileSet, *ast.File, []byte) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return fset, fileAST, raw
	}
	listProdGoFiles := func(relDir string) []string {
		t.Helper()
		absDir := filepath.Join(repoRoot, filepath.FromSlash(relDir))
		var files []string
		err := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", relDir, err)
		}
		if len(files) == 0 {
			t.Fatalf("expected non-empty production Go files in %s", relDir)
		}
		return files
	}

	// 1. §5.15 internal/extmeta/sidecar_patch.go (and all production Go files in internal/extmeta/)
	//    must NEVER execute full-table FTS5 'integrity-check' in production (test-only).
	sidecarPatchSrc := readRel("internal/extmeta/sidecar_patch.go")
	if strings.Contains(strings.ToLower(sidecarPatchSrc), "'integrity-check'") {
		t.Fatal("internal/extmeta/sidecar_patch.go must not contain FTS5 'integrity-check' string (§5.15)")
	}
	for _, path := range listProdGoFiles("internal/extmeta") {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			unquoted, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if strings.Contains(strings.ToLower(unquoted), "integrity-check") {
				pos := fset.Position(lit.Pos())
				t.Fatalf("%s:%d must not contain FTS5 integrity-check string literal in production (§5.15)", path, pos.Line)
			}
			return true
		})
	}

	// 2. §5.15 internal/database/union.go and internal/database/union_scoped.go (and NormalizeUnionSeriesPath)
	//    must NEVER reference CanonicalizeUnicode, norm.NFC, norm.NFKC, or internal/cjk.
	for _, rel := range []string{"internal/database/union.go", "internal/database/union_scoped.go"} {
		fset, fileAST, raw := parseRelAST(rel)
		src := string(raw)
		for _, forbidden := range []string{"CanonicalizeUnicode", "norm.NFC", "norm.NFKC", "internal/cjk"} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s must not reference %q (§5.15)", rel, forbidden)
			}
		}
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if strings.HasSuffix(unquoted, "/internal/cjk") || unquoted == "golang.org/x/text/unicode/norm" {
				t.Fatalf("%s must not import %q (§5.15)", rel, unquoted)
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Ident:
				if node.Name == "CanonicalizeUnicode" {
					pos := fset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference CanonicalizeUnicode (§5.15)", rel, pos.Line)
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "CanonicalizeUnicode" || node.Sel.Name == "NFC" || node.Sel.Name == "NFKC" {
					if x, ok := node.X.(*ast.Ident); ok && (x.Name == "norm" || x.Name == "cjk") {
						pos := fset.Position(node.Pos())
						t.Fatalf("%s:%d must not reference %s.%s (§5.15)", rel, pos.Line, x.Name, node.Sel.Name)
					}
				}
			}
			return true
		})
		if rel == "internal/database/union.go" {
			foundNormFn := false
			for _, decl := range fileAST.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name == nil || fn.Name.Name != "NormalizeUnionSeriesPath" || fn.Body == nil {
					continue
				}
				foundNormFn = true
				start := fset.Position(fn.Body.Pos()).Offset
				end := fset.Position(fn.Body.End()).Offset
				if start >= 0 && end > start && end <= len(raw) {
					bodySrc := string(raw[start:end])
					for _, forbidden := range []string{"CanonicalizeUnicode", "norm.NFC", "norm.NFKC", "internal/cjk"} {
						if strings.Contains(bodySrc, forbidden) {
							t.Fatalf("%s NormalizeUnionSeriesPath must not reference %q (§5.15)", rel, forbidden)
						}
					}
				}
			}
			if !foundNormFn {
				t.Fatalf("%s: NormalizeUnionSeriesPath not found", rel)
			}
		}
	}

	// 3. §5.15 Non-test production Go files in internal/cjk/ must NEVER call norm.NFKC or norm.NFKD.
	for _, path := range listProdGoFiles("internal/cjk") {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(raw)
		if strings.Contains(src, "norm.NFKC") || strings.Contains(src, "norm.NFKD") {
			t.Fatalf("%s must not call norm.NFKC or norm.NFKD (§5.15)", path)
		}
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		normAliases := map[string]bool{}
		hasDotNorm := false
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil || unquoted != "golang.org/x/text/unicode/norm" {
				continue
			}
			if imp.Name == nil {
				normAliases["norm"] = true
			} else if imp.Name.Name == "." {
				hasDotNorm = true
			} else if imp.Name.Name != "_" {
				normAliases[imp.Name.Name] = true
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && normAliases[x.Name] && (node.Sel.Name == "NFKC" || node.Sel.Name == "NFKD") {
					pos := fset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference %s.%s (§5.15)", path, pos.Line, x.Name, node.Sel.Name)
				}
			case *ast.Ident:
				if hasDotNorm && (node.Name == "NFKC" || node.Name == "NFKD") {
					pos := fset.Position(node.Pos())
					t.Fatalf("%s:%d must not reference norm.%s via dot-import (§5.15)", path, pos.Line, node.Name)
				}
			}
			return true
		})
	}

	// 4. §5.15 Non-test production Go files in internal/bangumi/ must NEVER import internal/extmeta.
	for _, path := range listProdGoFiles("internal/bangumi") {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", path, err)
		}
		for _, imp := range fileAST.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if unquoted == "github.com/xJogger/fake-komga-115/internal/extmeta" || strings.HasSuffix(unquoted, "/internal/extmeta") {
				t.Fatalf("%s must not import %s (§5.15)", path, unquoted)
			}
		}
	}

	// 5. Invariants ledger must document both §5.15 and §6.15 contracts.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{"### 5.15", "### 6.15"} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required v4.5.2 section %q", needle)
		}
	}

	// 6. §5.15 internal/netguard/ssrf.go and internal/cjk/unicode_norm.go must define ZERO func init().
	for _, rel := range []string{"internal/netguard/ssrf.go", "internal/cjk/unicode_norm.go"} {
		fset, fileAST, _ := parseRelAST(rel)
		for _, decl := range fileAST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "init" {
				pos := fset.Position(fn.Pos())
				t.Fatalf("%s:%d must not define func init() (§5.15)", rel, pos.Line)
			}
		}
	}
}

func readAllInvariantsDocs(t *testing.T) string {
	t.Helper()
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	overviewPath := filepath.Join(repoRoot, "docs", "INVARIANTS.md")
	overviewRaw, err := os.ReadFile(overviewPath)
	if err != nil {
		t.Fatalf("read %s: %v", overviewPath, err)
	}

	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	entries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	parts := make([]string, 0, 1+len(names))
	parts = append(parts, string(overviewRaw))
	for _, name := range names {
		p := filepath.Join(shardsDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n\n")
}

func TestInvariantsShardsSizeAndNoVersionChangelogGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Overview docs/INVARIANTS.md must stay strictly <= 24,000 bytes.
	overviewPath := filepath.Join(repoRoot, "docs", "INVARIANTS.md")
	overviewRaw, err := os.ReadFile(overviewPath)
	if err != nil {
		t.Fatalf("read %s: %v", overviewPath, err)
	}
	if len(overviewRaw) == 0 || len(overviewRaw) > 24_000 {
		t.Fatalf("docs/INVARIANTS.md size is %d bytes, must be in (0, 24000]", len(overviewRaw))
	}

	// 2. docs/invariants/ must contain the exact 7 shard cards, each <= 42,000 bytes,
	//    and zero version strings ((?i)\bv\d+\.(?:\d+|x)\b) in ## / ### headings.
	wantShards := []string{
		"01-shelf-http-and-auth.md",
		"02-sqlite-tx-and-multi-db-schemas.md",
		"03-union-archive-and-watch.md",
		"04-kobo-feedback-and-ops.md",
		"05-scrape-cjk-extmeta-and-netguard.md",
		"06-webui-eink-and-android-shell.md",
		"07-bubble-ai-and-filters.md",
	}
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	entries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	var gotShards []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("docs/invariants must not contain subdirectory %q", entry.Name())
		}
		gotShards = append(gotShards, entry.Name())
	}
	sort.Strings(gotShards)
	if len(gotShards) != len(wantShards) {
		t.Fatalf("docs/invariants shard count = %d (%v), want exact 7 (%v)", len(gotShards), gotShards, wantShards)
	}
	for i := range wantShards {
		if gotShards[i] != wantShards[i] {
			t.Fatalf("docs/invariants shard[%d] = %q, want %q", i, gotShards[i], wantShards[i])
		}
	}

	headingVersionRe := regexp.MustCompile(`(?i)\bv\d+\.(?:\d+|x)\b`)
	for _, shouldBlock := range []string{"### 1.1 v4.x", "### 1.1 V4.x", "## v4.5", "### 2.9 v4.5.2"} {
		if !headingVersionRe.MatchString(shouldBlock) {
			t.Fatalf("headingVersionRe must block versioned heading %q", shouldBlock)
		}
	}
	for _, shouldAllow := range []string{"### 5.10 ScrapeEngine v2", "### 5.14 gallery_v1", "### 3.7 /api/v1/books"} {
		if headingVersionRe.MatchString(shouldAllow) {
			t.Fatalf("headingVersionRe unexpectedly matched valid heading %q", shouldAllow)
		}
	}
	for _, name := range wantShards {
		p := filepath.Join(shardsDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if len(raw) == 0 || len(raw) > 42_000 {
			t.Fatalf("docs/invariants/%s size is %d bytes, must be in (0, 42000]", name, len(raw))
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		for idx, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") {
				if match := headingVersionRe.FindString(line); match != "" {
					t.Fatalf("docs/invariants/%s:%d heading must not embed version token %q: %s", name, idx+1, match, line)
				}
			}
		}
	}

	// 3. All 7 subdirectory AGENTS.md files must exist and stay <= 55 lines.
	subdirAgents := []string{
		"internal/database/AGENTS.md",
		"internal/httpserver/AGENTS.md",
		"internal/bangumi/AGENTS.md",
		"internal/extmeta/AGENTS.md",
		"web/reader/AGENTS.md",
		"android/AGENTS.md",
		"android/app/src/main/jni/AGENTS.md",
	}
	for _, rel := range subdirAgents {
		p := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("missing required subdirectory %s: %v", rel, err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if len(strings.TrimSpace(text)) == 0 {
			t.Fatalf("%s must not be empty", rel)
		}
		text = strings.TrimSuffix(text, "\n")
		lines := strings.Count(text, "\n") + 1
		if lines > 55 {
			t.Fatalf("%s has %d lines, limit is 55", rel, lines)
		}
	}
}

func TestInvariantsBangumiAndMultiDBLedgerGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	readRel := func(rel string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	// 1. §2.8 five-database ledger shard must preserve heading and key anchors.
	shard02 := readRel("docs/invariants/02-sqlite-tx-and-multi-db-schemas.md")
	for _, needle := range []string{
		"### 2.8",
		"idx_zip_indexes_summary",
		"idx_bgm_subject_relations_rel",
		"preloadChildTankobonIDs",
		"_repair_ids",
		"unloadSource",
	} {
		if !strings.Contains(shard02, needle) {
			t.Fatalf("docs/invariants/02-sqlite-tx-and-multi-db-schemas.md missing §2.8 anchor %q", needle)
		}
	}

	// 2. §5.16 Bangumi async upgrade / lock-order shard must preserve heading and key anchors.
	shard05 := readRel("docs/invariants/05-scrape-cjk-extmeta-and-netguard.md")
	for _, needle := range []string{
		"### 5.16",
		"mountAndScheduleUpgradeIfNeeded",
		"WaitForBackgroundTasks",
		"preloadChildTankobonIDs",
		"ftsReadMu",
	} {
		if !strings.Contains(shard05, needle) {
			t.Fatalf("docs/invariants/05-scrape-cjk-extmeta-and-netguard.md missing §5.16 anchor %q", needle)
		}
	}

	// 3. §5.16 NewArchiveIndex and openExistingIfPresent must mount read-only via
	//    mountAndScheduleUpgradeIfNeeded and NEVER call synchronous upgrade helpers.
	fset := token.NewFileSet()
	archiveIndexPath := filepath.Join(repoRoot, "internal", "bangumi", "archive_index.go")
	archiveIndexAST, err := parser.ParseFile(fset, archiveIndexPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", archiveIndexPath, err)
	}
	forbiddenStartupCalls := map[string]bool{
		"upgradeExistingIndexIfNeeded":  true,
		"executeLocalUpgradeTwoPhase":   true,
		"runLocalArchiveUpgradeWrite":   true,
		"upgradeArchiveTerms":           true,
		"upgradeArchiveRelationsSchema": true,
	}
	checkStartupFn := func(fnName string, wantRecv bool) {
		t.Helper()
		var target *ast.FuncDecl
		for _, decl := range archiveIndexAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name == nil || fn.Name.Name != fnName || fn.Body == nil {
				continue
			}
			if (fn.Recv != nil) == wantRecv {
				target = fn
				break
			}
		}
		if target == nil {
			t.Fatalf("internal/bangumi/archive_index.go: %s not found", fnName)
		}
		calledMount := false
		ast.Inspect(target.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if node.Sel.Name == "mountAndScheduleUpgradeIfNeeded" {
					calledMount = true
				}
				if forbiddenStartupCalls[node.Sel.Name] {
					t.Fatalf("internal/bangumi/archive_index.go: %s must not synchronously call %s (§5.16)", fnName, node.Sel.Name)
				}
			case *ast.Ident:
				if forbiddenStartupCalls[node.Name] {
					t.Fatalf("internal/bangumi/archive_index.go: %s must not synchronously reference %s (§5.16)", fnName, node.Name)
				}
			}
			return true
		})
		if !calledMount {
			t.Fatalf("internal/bangumi/archive_index.go: %s must call mountAndScheduleUpgradeIfNeeded (§5.16)", fnName)
		}
	}
	checkStartupFn("NewArchiveIndex", false)
	checkStartupFn("openExistingIfPresent", true)

	// 4. §2.8 / §5.16 Walk all production Go files in internal/bangumi/ (excluding *_test.go):
	//    - forbid correlated EXISTS(...) subqueries referencing bgm_subject_relations / related_subject_id
	//    - forbid looping single-row DELETE FROM bgm_terms WHERE subject_id = ?
	//    - verify preloadChildTankobonIDs, idx_bgm_subject_relations_rel, _repair_ids, and ftsReadMu remain intact.
	bangumiDir := filepath.Join(repoRoot, "internal", "bangumi")
	entries, err := os.ReadDir(bangumiDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", bangumiDir, err)
	}
	existsSubqueryRe := regexp.MustCompile(`(?i)\bexists\s*\(`)
	singleRowBgmTermsDelRe := regexp.MustCompile(`(?i)delete\s+from\s+bgm_terms\s+where\s+subject_id\s*=`)

	var (
		prodFiles        int
		foundPreloadDecl bool
		preloadCalls     int
		foundRevIdx      bool
		foundRepairIDs   bool
		foundFTSReadMu   bool
	)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		prodFiles++
		filePath := filepath.Join(bangumiDir, entry.Name())
		fileAST, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if node.Name != nil && node.Name.Name == "preloadChildTankobonIDs" {
					foundPreloadDecl = true
				}
			case *ast.CallExpr:
				if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "preloadChildTankobonIDs" {
					preloadCalls++
				}
			case *ast.Ident:
				if node.Name == "ftsReadMu" {
					foundFTSReadMu = true
				}
			case *ast.BasicLit:
				if node.Kind != token.STRING {
					return true
				}
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				lower := strings.ToLower(val)
				if existsSubqueryRe.MatchString(val) &&
					(strings.Contains(lower, "bgm_subject_relations") || strings.Contains(lower, "related_subject_id")) {
					pos := fset.Position(node.Pos())
					t.Fatalf("internal/bangumi/%s:%d must not use correlated EXISTS subquery on bgm_subject_relations/related_subject_id (§2.8/§5.16)",
						entry.Name(), pos.Line)
				}
				if singleRowBgmTermsDelRe.MatchString(val) {
					pos := fset.Position(node.Pos())
					t.Fatalf("internal/bangumi/%s:%d must not delete bgm_terms with single-row subject_id equality (use _repair_ids temp table, §2.8)",
						entry.Name(), pos.Line)
				}
				if strings.Contains(lower, "idx_bgm_subject_relations_rel") {
					foundRevIdx = true
				}
				if strings.Contains(lower, "_repair_ids") {
					foundRepairIDs = true
				}
			}
			return true
		})
	}
	if prodFiles == 0 {
		t.Fatal("expected production Go files in internal/bangumi/")
	}
	if !foundPreloadDecl || preloadCalls < 2 {
		t.Fatalf("internal/bangumi/ must declare preloadChildTankobonIDs (%v) and invoke it across archive & FTS paths (calls=%d, want >=2)",
			foundPreloadDecl, preloadCalls)
	}
	if !foundRevIdx {
		t.Fatal("internal/bangumi/ must retain idx_bgm_subject_relations_rel reverse index (§2.8/§5.16)")
	}
	if !foundRepairIDs {
		t.Fatal("internal/bangumi/ must retain _repair_ids single-pass bgm_terms cleanup (§2.8)")
	}
	if !foundFTSReadMu {
		t.Fatal("internal/bangumi/ must retain ftsReadMu read/write fence (§5.16)")
	}
}
