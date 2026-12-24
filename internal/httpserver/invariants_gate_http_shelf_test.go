package httpserver

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		{"bookshelf tags top20", http.MethodGet, "/admin/api/bookshelf/tags", owner},
		{"bookshelf genres", http.MethodGet, "/admin/api/bookshelf/genres", owner},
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
	httpDir := filepath.Join(repoRoot, "internal", "httpserver")

	// 1. Assert writeKomgaPageImage, writeKomgaCover (komga.go) and writeEinkOffloadPageResponse,
	//    serveKomgaEinkPageHead (eink_offload.go) all call writePrivateAuthVary.
	requiredCallers := map[string]struct {
		file   string
		called bool
	}{
		"writeKomgaPageImage":          {file: "komga.go"},
		"writeKomgaCover":              {file: "komga.go"},
		"writeEinkOffloadPageResponse": {file: "eink_offload.go"},
		"serveKomgaEinkPageHead":       {file: "eink_offload.go"},
	}
	foundHelper := false
	for _, fileName := range []string{"komga.go", "eink_offload.go"} {
		filePath := filepath.Join(httpDir, fileName)
		fileAST, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fileName == "komga.go" && fn.Name.Name == "writePrivateAuthVary" {
				foundHelper = true
				continue
			}
			req, wanted := requiredCallers[fn.Name.Name]
			if !wanted || req.file != fileName {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "writePrivateAuthVary" {
					req.called = true
					requiredCallers[fn.Name.Name] = req
					return false
				}
				return true
			})
		}
	}
	if !foundHelper {
		t.Fatalf("%s: writePrivateAuthVary helper not found", filepath.Join(httpDir, "komga.go"))
	}
	for fnName, req := range requiredCallers {
		if !req.called {
			t.Fatalf("%s: %s must call writePrivateAuthVary (§3.6)", filepath.Join(httpDir, req.file), fnName)
		}
	}

	// 2. Forbid hardcoded Vary headers containing Authorization anywhere in internal/httpserver/*.go
	//    (excluding *_test.go) outside the body of writePrivateAuthVary.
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

	// 4. All four book-thumbnail handlers (komgaBookThumbnail, opdsKomgaBookThumbnail,
	//    opdsSuwayomiChapterThumbnail, koboThumbnail) and two page-thumbnail / HEAD
	//    handlers (komgaBookPageThumbnail, komgaPageImageHead) are checked over the
	//    full-package transitive call graph of internal/httpserver/*.go so no same-package
	//    helper (package function or method) can bypass series-cover or zero-unpack bans.
	_, _, opdsRaw := parseRelAST("internal/httpserver/opds.go")
	var httpserverProdFiles []string
	if err := filepath.WalkDir(filepath.Join(repoRoot, "internal", "httpserver"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		httpserverProdFiles = append(httpserverProdFiles, path)
		return nil
	}); err != nil {
		t.Fatalf("walk internal/httpserver: %v", err)
	}
	if len(httpserverProdFiles) == 0 {
		t.Fatal("expected non-empty production Go files in internal/httpserver")
	}
	httpserverGraph := buildPackageCallGraphFromFiles(t, httpserverProdFiles)
	for _, tc := range []struct {
		handler          string
		requiredBookCall string
	}{
		{handler: "komgaBookThumbnail", requiredBookCall: "GetBookCoverForThumbnail"},
		{handler: "opdsKomgaBookThumbnail", requiredBookCall: "GetBookCover"},
		{handler: "opdsSuwayomiChapterThumbnail", requiredBookCall: "GetBookCover"},
		{handler: "koboThumbnail", requiredBookCall: "GetBookCover"},
		{handler: "komgaBookPageThumbnail", requiredBookCall: ""},
		{handler: "komgaPageImageHead", requiredBookCall: ""},
	} {
		if err := httpserverGraph.verifyBookThumbOrPageHeadHandler("Server."+tc.handler, tc.requiredBookCall); err != nil {
			t.Fatalf("%v (§5.14)", err)
		}
	}
	if !strings.Contains(string(opdsRaw), `r.Get("/series/{seriesID}/chapter/{chapterID}/thumbnail", s.opdsSuwayomiChapterThumbnail)`) {
		t.Fatal("internal/httpserver/opds.go: suwayomiOPDSRoutes must register /series/{seriesID}/chapter/{chapterID}/thumbnail")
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

	// 7. Invariants ledger must document §2.6, §5.6, §5.8, §5.14, and §6.1 sections.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{
		"### 2.6",
		"### 5.6",
		"### 5.8",
		"### 5.14",
		"### 6.1",
	} {
		if !strings.Contains(invText, needle) {
			t.Fatalf("docs/INVARIANTS.md missing required invariant documentation %q", needle)
		}
	}
}

type pkgCallSelectorRef struct {
	selName      string
	isThumbsRecv bool
	recvHint     string
}

type pkgCallNode struct {
	key       string
	file      string
	decl      *ast.FuncDecl
	edges     map[string]struct{}
	selectors []pkgCallSelectorRef
	idents    []string
}

type pkgCallGraph struct {
	nodes      map[string]*pkgCallNode
	pkgFuncs   map[string]string
	localTypes map[string]bool
	retTypes   map[string]string
}

func unwrapASTTypeName(expr ast.Expr) string {
	for expr != nil {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
	return ""
}

func buildPackageCallGraphFromFiles(t *testing.T, paths []string) *pkgCallGraph {
	t.Helper()
	type parsedFile struct {
		name string
		ast  *ast.File
	}
	files := make([]parsedFile, 0, len(paths))
	for _, path := range paths {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		files = append(files, parsedFile{name: filepath.ToSlash(path), ast: fileAST})
	}
	parsedMap := make(map[string]*ast.File, len(files))
	for _, pf := range files {
		parsedMap[pf.name] = pf.ast
	}
	return buildPackageCallGraphFromASTs(parsedMap)
}

func buildPackageCallGraphFromASTs(files map[string]*ast.File) *pkgCallGraph {
	g := &pkgCallGraph{
		nodes:      make(map[string]*pkgCallNode),
		pkgFuncs:   make(map[string]string),
		localTypes: make(map[string]bool),
		retTypes:   make(map[string]string),
	}

	// Pass 1: collect all local type names and function/method declarations.
	for _, fileAST := range files {
		for _, decl := range fileAST.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name != nil {
						g.localTypes[ts.Name.Name] = true
					}
				}
			}
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && len(fn.Recv.List) > 0 {
				if rt := unwrapASTTypeName(fn.Recv.List[0].Type); rt != "" {
					g.localTypes[rt] = true
				}
			}
		}
	}
	for fileName, fileAST := range files {
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name == nil || fn.Body == nil {
				continue
			}
			var key string
			if fn.Recv == nil || len(fn.Recv.List) == 0 {
				key = "func:" + fn.Name.Name
				g.pkgFuncs[fn.Name.Name] = key
			} else {
				rt := unwrapASTTypeName(fn.Recv.List[0].Type)
				if rt == "" {
					continue
				}
				key = "method:" + rt + "." + fn.Name.Name
			}
			g.nodes[key] = &pkgCallNode{
				key:   key,
				file:  fileName,
				decl:  fn,
				edges: make(map[string]struct{}),
			}
			if fn.Type != nil && fn.Type.Results != nil {
				for _, res := range fn.Type.Results.List {
					if rt := unwrapASTTypeName(res.Type); rt != "" && g.localTypes[rt] {
						g.retTypes[key] = rt
						break
					}
				}
			}
		}
	}

	// Pass 2: analyze each function/method body to extract typed identifiers,
	// direct same-package call edges, and all selector/identifier references.
	for _, node := range g.nodes {
		fn := node.decl
		typedVars := make(map[string]string)
		localVars := make(map[string]bool)

		registerFields := func(fl *ast.FieldList) {
			if fl == nil {
				return
			}
			for _, field := range fl.List {
				ft := unwrapASTTypeName(field.Type)
				for _, name := range field.Names {
					localVars[name.Name] = true
					if ft != "" && g.localTypes[ft] {
						typedVars[name.Name] = ft
					}
				}
			}
		}
		registerFields(fn.Recv)
		if fn.Type != nil {
			registerFields(fn.Type.Params)
			registerFields(fn.Type.Results)
		}

		resolveExprType := func(expr ast.Expr) string {
			switch e := expr.(type) {
			case *ast.Ident:
				return typedVars[e.Name]
			case *ast.UnaryExpr:
				if cl, ok := e.X.(*ast.CompositeLit); ok {
					if t := unwrapASTTypeName(cl.Type); g.localTypes[t] {
						return t
					}
				}
			case *ast.CompositeLit:
				if t := unwrapASTTypeName(e.Type); g.localTypes[t] {
					return t
				}
			case *ast.CallExpr:
				switch fun := e.Fun.(type) {
				case *ast.Ident:
					if target, ok := g.pkgFuncs[fun.Name]; ok {
						return g.retTypes[target]
					}
				case *ast.SelectorExpr:
					if xi, ok := fun.X.(*ast.Ident); ok {
						if t := typedVars[xi.Name]; t != "" {
							return g.retTypes["method:"+t+"."+fun.Sel.Name]
						}
					}
				}
			}
			return ""
		}

		// Pre-scan local variable declarations / short assignments for local types and shadowing.
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch stmt := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range stmt.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name == "_" {
						continue
					}
					if stmt.Tok == token.DEFINE {
						localVars[id.Name] = true
					}
					var rhs ast.Expr
					if len(stmt.Rhs) == len(stmt.Lhs) {
						rhs = stmt.Rhs[i]
					} else if len(stmt.Rhs) == 1 && i == 0 {
						rhs = stmt.Rhs[0]
					}
					if rhs != nil {
						if t := resolveExprType(rhs); t != "" {
							typedVars[id.Name] = t
						}
					}
				}
			case *ast.ValueSpec:
				specType := unwrapASTTypeName(stmt.Type)
				for i, name := range stmt.Names {
					if name.Name == "_" {
						continue
					}
					localVars[name.Name] = true
					if specType != "" && g.localTypes[specType] {
						typedVars[name.Name] = specType
					} else if i < len(stmt.Values) {
						if t := resolveExprType(stmt.Values[i]); t != "" {
							typedVars[name.Name] = t
						}
					}
				}
			case *ast.FuncLit:
				if stmt.Type != nil {
					registerFields(stmt.Type.Params)
					registerFields(stmt.Type.Results)
				}
			}
			return true
		})

		// Walk body with parent stack so selector field names, struct literal keys, and LHS
		// definitions are not misclassified as package-level identifier references.
		var stack []ast.Node
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if n == nil {
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				return false
			}
			var parent ast.Node
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, n)

			switch cur := n.(type) {
			case *ast.SelectorExpr:
				ref := pkgCallSelectorRef{selName: cur.Sel.Name}
				switch x := cur.X.(type) {
				case *ast.SelectorExpr:
					ref.recvHint = x.Sel.Name
					if x.Sel.Name == "thumbs" {
						ref.isThumbsRecv = true
					}
				case *ast.Ident:
					ref.recvHint = x.Name
					if strings.Contains(strings.ToLower(x.Name), "thumb") {
						ref.isThumbsRecv = true
					}
					if t := typedVars[x.Name]; t != "" {
						target := "method:" + t + "." + cur.Sel.Name
						if _, exists := g.nodes[target]; exists {
							node.edges[target] = struct{}{}
						}
					}
				default:
					if t := resolveExprType(cur.X); t != "" {
						target := "method:" + t + "." + cur.Sel.Name
						if _, exists := g.nodes[target]; exists {
							node.edges[target] = struct{}{}
						}
					}
				}
				node.selectors = append(node.selectors, ref)
			case *ast.Ident:
				if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == cur {
					return true
				}
				if kv, ok := parent.(*ast.KeyValueExpr); ok && kv.Key == cur {
					return true
				}
				if _, ok := parent.(*ast.Field); ok {
					return true
				}
				if assign, ok := parent.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE {
					for _, lhs := range assign.Lhs {
						if lhs == cur {
							return true
						}
					}
				}
				if vs, ok := parent.(*ast.ValueSpec); ok {
					for _, name := range vs.Names {
						if name == cur {
							return true
						}
					}
				}
				if !localVars[cur.Name] {
					node.idents = append(node.idents, cur.Name)
					if target, ok := g.pkgFuncs[cur.Name]; ok {
						node.edges[target] = struct{}{}
					}
				}
			}
			return true
		})
	}

	return g
}

func isForbiddenSeriesBorrowName(name string) bool {
	switch name {
	case "GetForThumbnail",
		"serveSeriesThumbOrPlaceholder",
		"serveKomgaSeriesThumb",
		"komgaSeriesThumbnail",
		"opdsKomgaSeriesThumbnail",
		"opdsSuwayomiSeriesThumbnail":
		return true
	}
	return strings.HasPrefix(name, "serveSeriesThumb")
}

func isForbiddenArchiveUnpackName(name string) bool {
	switch name {
	case "EnsureComic",
		"ListPages",
		"listPagesDetached",
		"GetPage",
		"ReadPage",
		"VisitConversionPages",
		"OpenBook",
		"OpenBookStream",
		"ReadEPUBCover":
		return true
	}
	return false
}

func (g *pkgCallGraph) verifyBookThumbOrPageHeadHandler(methodName, requiredBookCall string) error {
	startKey := "method:" + methodName
	if _, ok := g.nodes[startKey]; !ok {
		return fmt.Errorf("%s not found in package call graph", methodName)
	}

	type queueItem struct {
		key  string
		path []string
	}
	visited := map[string]bool{startKey: true}
	queue := []queueItem{{key: startKey, path: []string{methodName}}}
	calledRequired := false

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		node := g.nodes[cur.key]
		if node == nil {
			continue
		}
		chain := strings.Join(cur.path, " -> ")

		for _, sel := range node.selectors {
			if requiredBookCall != "" && sel.selName == requiredBookCall {
				calledRequired = true
			}
			if isForbiddenSeriesBorrowName(sel.selName) {
				return fmt.Errorf("%s must not reach series-cover symbol %s() (call path: %s)", methodName, sel.selName, chain)
			}
			if sel.selName == "Get" && sel.isThumbsRecv {
				return fmt.Errorf("%s must not reach %s.Get() to borrow series cover (call path: %s)", methodName, sel.recvHint, chain)
			}
			if isForbiddenArchiveUnpackName(sel.selName) {
				return fmt.Errorf("%s must not reach archive-unpacking symbol %s() (call path: %s)", methodName, sel.selName, chain)
			}
		}
		for _, idName := range node.idents {
			if requiredBookCall != "" && idName == requiredBookCall {
				calledRequired = true
			}
			if isForbiddenSeriesBorrowName(idName) {
				return fmt.Errorf("%s must not reach series-cover function %s() (call path: %s)", methodName, idName, chain)
			}
			if isForbiddenArchiveUnpackName(idName) {
				return fmt.Errorf("%s must not reach archive-unpacking function %s() (call path: %s)", methodName, idName, chain)
			}
		}

		nextKeys := make([]string, 0, len(node.edges))
		for k := range node.edges {
			nextKeys = append(nextKeys, k)
		}
		sort.Strings(nextKeys)
		for _, nk := range nextKeys {
			if visited[nk] {
				continue
			}
			visited[nk] = true
			display := strings.TrimPrefix(strings.TrimPrefix(nk, "method:"), "func:")
			nextPath := append(append([]string(nil), cur.path...), display)
			queue = append(queue, queueItem{key: nk, path: nextPath})
		}
	}

	if requiredBookCall != "" && !calledRequired {
		return fmt.Errorf("%s must reach %s() in its transitive call graph", methodName, requiredBookCall)
	}
	return nil
}

func TestBookThumbnailCallGraphTransitiveGateDetectsIndirectBypass(t *testing.T) {
	parseSnippet := func(name, src string) *ast.File {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		return f
	}

	cases := []struct {
		name      string
		src       string
		wantError string
	}{
		{
			name: "indirect_method_helper_calling_OpenBookStream",
			src: `package httpserver
type Server struct{ archive any; thumbs any }
func (s *Server) komgaBookThumbnail() { s.thumbs.GetBookCoverForThumbnail(); s.helperA() }
func (s *Server) helperA() { s.helperB() }
func (s *Server) helperB() { s.archive.OpenBookStream() }`,
			wantError: "OpenBookStream",
		},
		{
			name: "indirect_pkg_func_helper_calling_listPagesDetached",
			src: `package httpserver
type Server struct{ thumbs any }
func (s *Server) komgaBookThumbnail() { s.thumbs.GetBookCoverForThumbnail(); hop(s) }
func hop(srv *Server) { srv.listPagesDetached() }
func (s *Server) listPagesDetached() {}`,
			wantError: "listPagesDetached",
		},
		{
			name: "indirect_helper_calling_ReadEPUBCover",
			src: `package httpserver
type Server struct{ archive any; thumbs any }
func (s *Server) komgaBookThumbnail() { s.thumbs.GetBookCoverForThumbnail(); readWrap(s) }
func readWrap(s *Server) { s.archive.ReadEPUBCover() }`,
			wantError: "ReadEPUBCover",
		},
		{
			name: "indirect_helper_calling_komgaSeriesThumbnail",
			src: `package httpserver
type Server struct{ thumbs any }
func (s *Server) komgaBookThumbnail() { s.thumbs.GetBookCoverForThumbnail(); fallbackCover(s) }
func fallbackCover(s *Server) { s.komgaSeriesThumbnail() }
func (s *Server) komgaSeriesThumbnail() {}`,
			wantError: "komgaSeriesThumbnail",
		},
		{
			name: "indirect_helper_calling_opdsSuwayomiSeriesThumbnail",
			src: `package httpserver
type Server struct{ thumbs any }
func (s *Server) komgaBookThumbnail() { s.thumbs.GetBookCoverForThumbnail(); s.wrap() }
func (s *Server) wrap() { s.opdsSuwayomiSeriesThumbnail() }
func (s *Server) opdsSuwayomiSeriesThumbnail() {}`,
			wantError: "opdsSuwayomiSeriesThumbnail",
		},
		{
			name: "indirect_helper_calling_ReadPage_from_page_head",
			src: `package httpserver
type Server struct{ archive any }
func (s *Server) komgaPageImageHead() { s.sneaky() }
func (s *Server) sneaky() { s.archive.ReadPage() }`,
			wantError: "ReadPage",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := buildPackageCallGraphFromASTs(map[string]*ast.File{
				"synthetic.go": parseSnippet("synthetic.go", tc.src),
			})
			handler := "Server.komgaBookThumbnail"
			req := "GetBookCoverForThumbnail"
			if strings.Contains(tc.name, "page_head") {
				handler = "Server.komgaPageImageHead"
				req = ""
			}
			err := g.verifyBookThumbOrPageHeadHandler(handler, req)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("expected error mentioning %q, got %v", tc.wantError, err)
			}
		})
	}
}
