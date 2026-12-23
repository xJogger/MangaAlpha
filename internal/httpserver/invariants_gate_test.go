package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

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

	// 8. Frontend FEEDBACK_CATEGORIES in 45-admin-settings-users.js must align 1:1 with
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

	uiFeedbackPath := filepath.Join(repoRoot, "internal", "httpserver", "static", "ui", "src", "45-admin-settings-users.js")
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

	// 2. §5.12 Self-updater 3-tier discovery isolation, zero-PII UA & zero Windows system proxy reading:
	updaterSrc := readRel("internal/updater/updater.go")
	for _, want := range []string{
		`DefaultMirrorLatestURL        = "https://malpha.cc/releases/latest.json"`,
		`func isAllowedMirrorURL(`,
		`func isAllowedUpdateURL(`,
		`func (s *Service) userAgent() string`,
		`func releaseTagAPIURL(`,
	} {
		if !strings.Contains(updaterSrc, want) {
			t.Fatalf("internal/updater/updater.go missing §5.12 contract %q", want)
		}
	}
	for _, forbidden := range []string{"golang.org/x/sys/windows/registry", "Internet Settings", "WinHttpGetIEProxyConfigForCurrentUser", "ProxyFromEnvironment", "MangaAlpha-Updater/"} {
		if strings.Contains(updaterSrc, forbidden) {
			t.Fatalf("internal/updater/updater.go must not contain forbidden pattern %q (§5.12)", forbidden)
		}
	}
	// Ensure malpha.cc is never added into allowedUpdateHosts or isAllowedUpdateURL download host whitelist.
	fset := token.NewFileSet()
	updAST, err := parser.ParseFile(fset, filepath.Join(repoRoot, "internal", "updater", "updater.go"), updaterSrc, 0)
	if err != nil {
		t.Fatalf("parse updater.go: %v", err)
	}
	for _, decl := range updAST.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if name.Name != "allowedUpdateHosts" {
						continue
					}
					start := fset.Position(vs.Pos()).Offset
					end := fset.Position(vs.End()).Offset
					if start >= 0 && end > start && end <= len(updaterSrc) {
						if strings.Contains(strings.ToLower(updaterSrc[start:end]), "malpha.cc") {
							t.Fatal("allowedUpdateHosts must never whitelist malpha.cc for binary/checksum downloads (§5.12)")
						}
					}
				}
			}
			continue
		}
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

	// 7. Invariants ledger must document §5.11, §5.12, §5.13, and §6.9 sections.
	invText := readAllInvariantsDocs(t)
	for _, needle := range []string{"### 5.11", "### 5.12", "### 5.13", "### 6.9"} {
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

const (
	invariantBulletMaxBytes      = 1350
	invariantBulletLimitGuidance = "invariant bullet exceeds 1350 bytes: keep cross-module redlines in telegraphic form with source function pointers, and leave local step-by-step details in source comments (or split distinct fault domains)"
)

var historicalBaselineSections = []string{
	"1.1", "1.2", "1.3", "1.4",
	"2.1", "2.2", "2.3", "2.4", "2.5", "2.6", "2.7", "2.8", "2.9",
	"3.1", "3.2", "3.3", "3.4", "3.5", "3.6", "3.7",
	"4.1", "4.2", "4.3", "4.4",
	"5.1", "5.2", "5.3", "5.4", "5.5", "5.6", "5.7", "5.8", "5.9", "5.10", "5.11", "5.12", "5.13", "5.14", "5.15", "5.16",
	"6.1", "6.2", "6.3", "6.4", "6.5", "6.6", "6.7", "6.8", "6.9", "6.10", "6.11", "6.12", "6.13", "6.14", "6.15",
}

var (
	reBulletFenceOpen      = regexp.MustCompile(`^\s*(` + "```+" + `|~~~+)`)
	reBulletStart          = regexp.MustCompile(`^\s*-\s+`)
	reBulletThematicBreak  = regexp.MustCompile(`^\s*(?:(?:-\s*){3,}|(?:_\s*){3,}|(?:\*\s*){3,})$`)
	reBulletStopLine       = regexp.MustCompile(`^(?:\s*$|\s*#|\s*(?:` + "```" + `|~~~)|\s*-\s+|\s*\d+[.)]\s+|\s*\||\s*>|\s*(?:---+|\*\*\*+|___+)\s*$)`)
	reOverviewShardLink    = regexp.MustCompile(`invariants/([A-Za-z0-9._-]+\.md)`)
	reOverviewSecRangeExpr = regexp.MustCompile(`§(\d+)\.(\d+)(?:\s*~\s*§(\d+)\.(\d+))?`)
	reLeftoverSecToken     = regexp.MustCompile(`§|\b\d+\.\d+\b`)
	reMarkdownTableSep     = regexp.MustCompile(`^\|[\s:|-]+\|$`)
	reStrictSectionID      = regexp.MustCompile(`^\d+\.\d+$`)
)

type invariantBulletViolation struct {
	File    string
	Line    int
	Bytes   int
	Snippet string
}

func checkInvariantBulletLengths(fileLabel, content string, maxBytes int) (int, int, []invariantBulletViolation) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	maxFound := 0
	maxLine := 0
	var violations []invariantBulletViolation

	for i := 0; i < len(lines); {
		line := lines[i]
		if !inFence {
			if fm := reBulletFenceOpen.FindStringSubmatch(line); fm != nil {
				inFence = true
				fenceChar = fm[1][0]
				fenceLen = len(fm[1])
				i++
				continue
			}
		} else {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= fenceLen && strings.Trim(trimmed, string(fenceChar)) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			i++
			continue
		}

		if reBulletStart.MatchString(line) && !reBulletThematicBreak.MatchString(line) {
			j := i + 1
			for j < len(lines) && !reBulletStopLine.MatchString(lines[j]) && !reBulletThematicBreak.MatchString(lines[j]) {
				j++
			}
			chunk := strings.Join(lines[i:j], "\n")
			byteLen := len(chunk)
			if byteLen > maxFound {
				maxFound = byteLen
				maxLine = i + 1
			}
			if byteLen > maxBytes {
				violations = append(violations, invariantBulletViolation{
					File:    fileLabel,
					Line:    i + 1,
					Bytes:   byteLen,
					Snippet: truncateCommentSnippet(strings.TrimSpace(chunk), 96),
				})
			}
			i = j
			continue
		}
		i++
	}
	return maxFound, maxLine, violations
}

func splitMarkdownTableRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func parseOverviewRoutingTableSections(overviewText string) (map[string]string, []string) {
	lines := strings.Split(strings.ReplaceAll(overviewText, "\r\n", "\n"), "\n")
	registered := make(map[string]string)
	var errs []string
	rowCount := 0

	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") || reMarkdownTableSep.MatchString(trimmed) {
			continue
		}
		cols := splitMarkdownTableRow(trimmed)
		if len(cols) < 3 {
			continue
		}
		linkMatch := reOverviewShardLink.FindStringSubmatch(cols[0])
		if linkMatch == nil {
			continue
		}
		rowCount++
		shardName := linkMatch[1]
		col2 := cols[1]
		matches := reOverviewSecRangeExpr.FindAllStringSubmatch(col2, -1)
		if len(matches) == 0 {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d routing row for %s declares no §X.Y sections in column 2 (%q)", idx+1, shardName, col2))
			continue
		}
		remainder := reOverviewSecRangeExpr.ReplaceAllString(col2, "")
		if bad := reLeftoverSecToken.FindString(remainder); bad != "" {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d routing row for %s has unparsed section token %q in column 2 (%q)", idx+1, shardName, bad, col2))
		}
		for _, m := range matches {
			major1, _ := strconv.Atoi(m[1])
			minor1, _ := strconv.Atoi(m[2])
			major2, minor2 := major1, minor1
			if m[3] != "" {
				major2, _ = strconv.Atoi(m[3])
				minor2, _ = strconv.Atoi(m[4])
				if major1 != major2 || minor2 < minor1 {
					errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d invalid section range §%s.%s ~ §%s.%s for %s", idx+1, m[1], m[2], m[3], m[4], shardName))
					continue
				}
			}
			for minor := minor1; minor <= minor2; minor++ {
				secID := fmt.Sprintf("%d.%d", major1, minor)
				if prev, dup := registered[secID]; dup {
					errs = append(errs, fmt.Sprintf("docs/INVARIANTS.md:%d duplicate routing table registration for §%s (already assigned to %s, repeated in %s)", idx+1, secID, prev, shardName))
					continue
				}
				registered[secID] = shardName
			}
		}
	}
	if rowCount == 0 {
		errs = append(errs, "docs/INVARIANTS.md routing table defines zero shard rows linking to invariants/*.md")
	}
	return registered, errs
}

func parseRetiredInvariantsTable(retiredText string) (map[string]string, []string) {
	lines := strings.Split(strings.ReplaceAll(retiredText, "\r\n", "\n"), "\n")
	retired := make(map[string]string)
	var errs []string
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	sawHeader := false
	sawSeparator := false

	for idx, line := range lines {
		if !inFence {
			if fm := reBulletFenceOpen.FindStringSubmatch(line); fm != nil {
				inFence = true
				fenceChar = fm[1][0]
				fenceLen = len(fm[1])
				continue
			}
		} else {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= fenceLen && strings.Trim(trimmed, string(fenceChar)) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		if reMarkdownTableSep.MatchString(trimmed) {
			if sawHeader {
				sawSeparator = true
			}
			continue
		}
		cols := splitMarkdownTableRow(trimmed)
		if !sawHeader && len(cols) >= 4 && strings.Contains(cols[0], "退役节号") {
			sawHeader = true
			continue
		}
		if !sawSeparator {
			continue
		}
		if len(cols) < 4 {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d malformed retirement row (expected >= 4 columns): %s", idx+1, trimmed))
			continue
		}
		rawID := strings.TrimSpace(strings.Trim(cols[0], "`"))
		rawID = strings.TrimPrefix(rawID, "§")
		if !reStrictSectionID.MatchString(rawID) {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d invalid retired section ID %q (expected §X.Y or X.Y)", idx+1, cols[0]))
			continue
		}
		if _, dup := retired[rawID]; dup {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d duplicate retired section tombstone §%s", idx+1, rawID))
			continue
		}
		reason := strings.TrimSpace(strings.Trim(cols[3], "`"))
		if reason == "" {
			errs = append(errs, fmt.Sprintf("docs/INVARIANTS_RETIRED.md:%d retired section §%s must provide a non-empty retirement reason in column 4", idx+1, rawID))
		}
		retired[rawID] = reason
	}
	if !sawHeader || !sawSeparator {
		errs = append(errs, "docs/INVARIANTS_RETIRED.md missing required retirement tombstone table header (| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |)")
	}
	return retired, errs
}

func isInvariantAnchorOpsScriptFile(relSlash string) bool {
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	if !strings.HasPrefix(relSlash, "scripts/") {
		return false
	}
	wrapped := "/" + relSlash + "/"
	for _, seg := range []string{"/testdata/", "/node_modules/", "/__pycache__/", "/build/"} {
		if strings.Contains(wrapped, seg) {
			return false
		}
	}
	base := filepath.Base(filepath.FromSlash(relSlash))
	lower := strings.ToLower(base)
	if lower == "conftest.py" ||
		strings.HasPrefix(lower, "test_") ||
		strings.Contains(lower, ".test.") ||
		strings.Contains(lower, "_test.") {
		return false
	}
	if relSlash == "scripts/git-hooks/pre-push" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	return ext == ".py" || ext == ".sh"
}

func collectMalformedInvariantAnchorsInCommentText(relPath, text string, malformed *[]string) {
	if malformed == nil {
		return
	}
	for _, fullwidthPrefix := range []string{"INVARIANT（"} {
		if idx := strings.Index(text, fullwidthPrefix); idx >= 0 {
			snippet := strings.TrimSpace(text[idx:])
			if len(snippet) > 80 {
				snippet = snippet[:80]
			}
			*malformed = append(*malformed, fmt.Sprintf("%s: malformed fullwidth INVARIANT anchor (use ASCII parentheses INVARIANT(§X.Y)): %s", relPath, snippet))
		}
	}
	searchFrom := 0
	for {
		idx := strings.Index(text[searchFrom:], "INVARIANT(")
		if idx < 0 {
			break
		}
		pos := searchFrom + idx
		match := reInvariantAnchorStrict.FindString(text[pos:])
		if match == "" {
			snippet := strings.TrimSpace(text[pos:])
			if len(snippet) > 80 {
				snippet = snippet[:80]
			}
			*malformed = append(*malformed, fmt.Sprintf("%s: malformed INVARIANT(...) anchor syntax (expected INVARIANT(§X.Y[, §A.B])): %s", relPath, snippet))
			searchFrom = pos + len("INVARIANT(")
			continue
		}
		searchFrom = pos + len(match)
	}
}

func countInvariantAnchorsInCommentText(text string, counts map[string]int) {
	searchFrom := 0
	for {
		idx := strings.Index(text[searchFrom:], "INVARIANT(")
		if idx < 0 {
			break
		}
		pos := searchFrom + idx
		match := reInvariantAnchorStrict.FindString(text[pos:])
		if match == "" {
			searchFrom = pos + len("INVARIANT(")
			continue
		}
		for _, ref := range reInvariantSectionRef.FindAllStringSubmatch(match, -1) {
			counts[ref[1]]++
		}
		searchFrom = pos + len(match)
	}
}

func countScriptHashCommentInvariantAnchors(relPath string, src []byte) map[string]int {
	counts, _ := countScriptHashCommentInvariantAnchorsWithErrors(relPath, src)
	return counts
}

func countScriptHashCommentInvariantAnchorsWithErrors(relPath string, src []byte) (map[string]int, []string) {
	counts := make(map[string]int)
	var malformed []string
	if len(src) == 0 {
		return counts, nil
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	n := len(text)
	isPython := strings.EqualFold(filepath.Ext(relPath), ".py")

	if isPython {
		for i := 0; i < n; {
			ch := text[i]
			if ch == '"' || ch == '\'' {
				if i+2 < n && text[i+1] == ch && text[i+2] == ch {
					quote := ch
					i += 3
					for i < n {
						if text[i] == '\\' && i+1 < n {
							i += 2
							continue
						}
						if text[i] == quote && i+2 < n && text[i+1] == quote && text[i+2] == quote {
							i += 3
							break
						}
						i++
					}
					continue
				}
				quote := ch
				i++
				for i < n && text[i] != '\n' {
					if text[i] == '\\' && i+1 < n {
						i += 2
						continue
					}
					if text[i] == quote {
						i++
						break
					}
					i++
				}
				continue
			}
			if ch == '#' {
				start := i + 1
				for i < n && text[i] != '\n' {
					i++
				}
				commentText := text[start:i]
				countInvariantAnchorsInCommentText(commentText, counts)
				collectMalformedInvariantAnchorsInCommentText(relPath, commentText, &malformed)
				continue
			}
			i++
		}
		return counts, malformed
	}

	// Shell scripts (.sh, scripts/git-hooks/pre-push): skip '...' and "..." strings,
	// and only treat '#' as a comment starter at line start or after whitespace / shell delimiters.
	for i := 0; i < n; {
		ch := text[i]
		if ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if ch == '\'' {
			i++
			for i < n && text[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		if ch == '"' {
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '#' {
			commentStart := i == 0
			if !commentStart {
				switch text[i-1] {
				case '\n', '\r', ' ', '\t', ';', '|', '&', '(', ')':
					commentStart = true
				}
			}
			if commentStart {
				start := i + 1
				for i < n && text[i] != '\n' {
					i++
				}
				commentText := text[start:i]
				countInvariantAnchorsInCommentText(commentText, counts)
				collectMalformedInvariantAnchorsInCommentText(relPath, commentText, &malformed)
				continue
			}
		}
		i++
	}
	return counts, malformed
}

func collectRepoInvariantRefCounts(repoRoot string) (map[string]int, []string, error) {
	refCounts := make(map[string]int)
	var malformedErrs []string
	for _, rootRel := range invariantAnchorScanRoots {
		absRoot := filepath.Join(repoRoot, filepath.FromSlash(rootRel))
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("required scan root %s does not exist", rootRel)
		}
		err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			wrapped := "/" + relSlash + "/"
			for _, seg := range invariantAnchorSkipPathSegments {
				if strings.Contains(wrapped, seg) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() || !isInvariantAnchorProductionFile(relSlash) {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for secID, n := range countSourceInvariantAnchors(relSlash, raw) {
				refCounts[secID] += n
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}

	scriptsRoot := filepath.Join(repoRoot, "scripts")
	if _, err := os.Stat(scriptsRoot); err == nil {
		err = filepath.WalkDir(scriptsRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "node_modules", "__pycache__", "build":
					return filepath.SkipDir
				}
				return nil
			}
			if !isInvariantAnchorOpsScriptFile(relSlash) {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scriptCounts, scriptMalformed := countScriptHashCommentInvariantAnchorsWithErrors(relSlash, raw)
			for secID, n := range scriptCounts {
				refCounts[secID] += n
			}
			malformedErrs = append(malformedErrs, scriptMalformed...)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return refCounts, malformedErrs, nil
}

func evaluateInvariantsLifecycle(
	overviewText string,
	retiredText string,
	shardSectionOwner map[string]string,
	refCounts map[string]int,
	baselineSections []string,
) []string {
	var errs []string
	registeredActive, routingErrs := parseOverviewRoutingTableSections(overviewText)
	errs = append(errs, routingErrs...)
	retiredReasons, retiredErrs := parseRetiredInvariantsTable(retiredText)
	errs = append(errs, retiredErrs...)

	// Rule A: Active bidirectional exact registration + shard ownership parity.
	actualIDs := make([]string, 0, len(shardSectionOwner))
	for secID := range shardSectionOwner {
		actualIDs = append(actualIDs, secID)
	}
	sort.Strings(actualIDs)
	for _, secID := range actualIDs {
		actualShard := shardSectionOwner[secID]
		regShard, ok := registeredActive[secID]
		if !ok {
			errs = append(errs, fmt.Sprintf("Rule A: shard %s defines ### %s which is not registered in docs/INVARIANTS.md routing table", actualShard, secID))
			continue
		}
		if regShard != actualShard {
			errs = append(errs, fmt.Sprintf("Rule A: section §%s belongs to docs/invariants/%s on disk, but docs/INVARIANTS.md routing table assigns it to %s", secID, actualShard, regShard))
		}
	}
	regIDs := make([]string, 0, len(registeredActive))
	for secID := range registeredActive {
		regIDs = append(regIDs, secID)
	}
	sort.Strings(regIDs)
	for _, secID := range regIDs {
		if _, ok := shardSectionOwner[secID]; !ok {
			errs = append(errs, fmt.Sprintf("Rule A: docs/INVARIANTS.md routing table declares §%s under %s, but no ### %s section exists in docs/invariants/*.md", secID, registeredActive[secID], secID))
		}
	}

	// Rule B: Tombstone disjointness & zero silent deletion of historical baseline sections.
	retiredIDs := make([]string, 0, len(retiredReasons))
	for secID := range retiredReasons {
		retiredIDs = append(retiredIDs, secID)
	}
	sort.Strings(retiredIDs)
	for _, secID := range retiredIDs {
		if shard, active := registeredActive[secID]; active {
			errs = append(errs, fmt.Sprintf("Rule B: section §%s collides between active routing table (%s) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)", secID, shard))
		} else if shard, onDisk := shardSectionOwner[secID]; onDisk {
			errs = append(errs, fmt.Sprintf("Rule B: section §%s collides between active shard (%s) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)", secID, shard))
		}
	}
	seenBaseline := make(map[string]bool, len(baselineSections))
	for _, secID := range baselineSections {
		if seenBaseline[secID] {
			errs = append(errs, fmt.Sprintf("Rule B: duplicate section %q in historicalBaselineSections", secID))
			continue
		}
		seenBaseline[secID] = true
		_, isActive := registeredActive[secID]
		_, isRetired := retiredReasons[secID]
		if !isActive && !isRetired {
			errs = append(errs, fmt.Sprintf("Rule B: historical baseline section §%s vanished without a tombstone; restore it or record its retirement in docs/INVARIANTS_RETIRED.md", secID))
		}
	}

	// Rule C: Live-code bidirectional ref_count GC.
	for _, secID := range regIDs {
		if refCounts[secID] < 1 {
			errs = append(errs, fmt.Sprintf("Rule C: active section §%s (%s) has live ref_count=0; either attach // INVARIANT(§%s) to active source/script code or retire this zombie section to docs/INVARIANTS_RETIRED.md", secID, registeredActive[secID], secID))
		}
	}
	for _, secID := range retiredIDs {
		if n := refCounts[secID]; n > 0 {
			errs = append(errs, fmt.Sprintf("Rule C: retired section §%s still has live code ref_count=%d; remove all remaining INVARIANT(§%s) references before retiring", secID, n, secID))
		}
	}
	refIDs := make([]string, 0, len(refCounts))
	for secID, n := range refCounts {
		if n > 0 {
			refIDs = append(refIDs, secID)
		}
	}
	sort.Strings(refIDs)
	for _, secID := range refIDs {
		_, isActive := registeredActive[secID]
		_, isRetired := retiredReasons[secID]
		if !isActive && !isRetired {
			errs = append(errs, fmt.Sprintf("Rule C: unknown/dangling section §%s has live code ref_count=%d but is neither registered in docs/INVARIANTS.md nor retired in docs/INVARIANTS_RETIRED.md", secID, refCounts[secID]))
		}
	}

	return errs
}

func TestInvariantsShardsSizeAndNoVersionChangelogGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Overview docs/INVARIANTS.md must stay strictly in (0, 24,000] bytes.
	overviewPath := filepath.Join(repoRoot, "docs", "INVARIANTS.md")
	overviewRaw, err := os.ReadFile(overviewPath)
	if err != nil {
		t.Fatalf("read %s: %v", overviewPath, err)
	}
	if len(overviewRaw) == 0 || len(overviewRaw) > 24_000 {
		t.Fatalf("docs/INVARIANTS.md size is %d bytes, must be in (0, 24000]", len(overviewRaw))
	}
	overviewText := strings.ReplaceAll(string(overviewRaw), "\r\n", "\n")

	// 2. Dynamic B-tree loose-leaf shard discovery under docs/invariants/:
	//    - No subdirectories or non-.md files
	//    - At least 7 shards
	//    - Every filename matches ^\d{2}[a-z]?-[a-z0-9-]+\.md$
	//    - Every shard size strictly in (0, 40,000] bytes
	shardNameRe := regexp.MustCompile(`^\d{2}[a-z]?-[a-z0-9-]+\.md$`)
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	entries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	var gotShards []string
	diskShardSet := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == "seals" {
				continue
			}
			t.Fatalf("docs/invariants must not contain subdirectory %q", entry.Name())
		}
		if entry.Name() == "salt-ledger.json" {
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".md") {
			t.Fatalf("docs/invariants must not contain non-.md file %q", entry.Name())
		}
		if !shardNameRe.MatchString(entry.Name()) {
			t.Fatalf("docs/invariants/%s does not match B-tree shard naming pattern ^\\d{2}[a-z]?-[a-z0-9-]+\\.md$", entry.Name())
		}
		gotShards = append(gotShards, entry.Name())
		diskShardSet[entry.Name()] = true
	}
	sort.Strings(gotShards)
	if len(gotShards) < 7 {
		t.Fatalf("docs/invariants shard count = %d (%v), want >= 7", len(gotShards), gotShards)
	}

	// 3. Bidirectional anti-orphan validation between docs/INVARIANTS.md and docs/invariants/*.md.
	linkRe := regexp.MustCompile(`invariants/([A-Za-z0-9._-]+\.md)`)
	linkedShardSet := make(map[string]bool)
	for _, m := range linkRe.FindAllStringSubmatch(overviewText, -1) {
		name := m[1]
		linkedShardSet[name] = true
		if !diskShardSet[name] {
			t.Fatalf("docs/INVARIANTS.md links to missing shard invariants/%s", name)
		}
	}
	for _, name := range gotShards {
		if !strings.Contains(overviewText, "invariants/"+name) || !linkedShardSet[name] {
			t.Fatalf("orphan shard docs/invariants/%s is not linked from docs/INVARIANTS.md via invariants/%s", name, name)
		}
	}

	// 4. Heading version / temporary wave-tag ban with positive & negative self-tests.
	sectionStartRe := regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	anyH3Re := regexp.MustCompile(`^###(?:\s|$)`)
	anyH2OrH3Re := regexp.MustCompile(`^###?\s+`)
	headingForbiddenRe := regexp.MustCompile(`(?i)\bv\d+\.(?:\d+|x)\b|\b(?:Rev\d*(?:-[A-Za-z0-9]+)+|Pro-[A-Za-z]+-\d+|Wave-[0-9A-Za-z-]+|WP\d+)\b`)
	for _, shouldBlock := range []string{
		"### 1.1 v4.x",
		"### 1.1 V4.x",
		"## v4.5",
		"### 2.9 v4.5.2",
		"### 6.9 Rev441-P1-3",
		"### 6.9 Pro-Test-3",
		"### 6.1 Wave-1BF",
		"### 6.13 门禁（WP4）",
	} {
		if !headingForbiddenRe.MatchString(shouldBlock) {
			t.Fatalf("headingForbiddenRe must block versioned/wave heading %q", shouldBlock)
		}
	}
	for _, shouldAllow := range []string{
		"### 5.10 ScrapeEngine v2",
		"### 5.14 gallery_v1",
		"### 3.7 /api/v1/books",
		"### 6.15 W8A32",
		"### 6.7 WebGL2",
		"### 6.14 5A",
	} {
		if headingForbiddenRe.MatchString(shouldAllow) {
			t.Fatalf("headingForbiddenRe unexpectedly matched valid heading %q", shouldAllow)
		}
	}

	// Overview must not accumulate numbered ### X.Y invariant clauses or forbidden version/wave tags,
	// and every bullet item must obey the <= 1,350 B telegraphic carry-on limit.
	for idx, line := range strings.Split(overviewText, "\n") {
		if sectionStartRe.MatchString(line) {
			t.Fatalf("docs/INVARIANTS.md:%d must not embed numbered invariant section %q; place clauses in docs/invariants/*.md", idx+1, line)
		}
		if anyH2OrH3Re.MatchString(line) {
			if match := headingForbiddenRe.FindString(line); match != "" {
				t.Fatalf("docs/INVARIANTS.md:%d heading must not embed version/wave token %q: %s", idx+1, match, line)
			}
		}
	}
	maxBulletBytes, maxBulletLine, overviewBulletViolations := checkInvariantBulletLengths("docs/INVARIANTS.md", overviewText, invariantBulletMaxBytes)
	maxBulletFile := "docs/INVARIANTS.md"
	for _, v := range overviewBulletViolations {
		t.Errorf("%s:%d (%dB > %dB): %s [%s]", v.File, v.Line, v.Bytes, invariantBulletMaxBytes, invariantBulletLimitGuidance, v.Snippet)
	}

	// 5. Per-shard size (<= 40,000 B), preamble & per-section density (<= 8,500 B),
	//    per-bullet byte cap (<= 1,350 B), strict ### X.Y heading syntax, global section uniqueness,
	//    and bidirectional routing-table + live ref_count GC + retired tombstone lifecycle gate.
	sectionBoundaryRe := anyH2OrH3Re
	sectionOwner := make(map[string]string)
	var shardSummary []string
	maxSecID := ""
	maxSecShard := ""
	maxSecBytes := 0

	for _, name := range gotShards {
		p := filepath.Join(shardsDir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if len(raw) == 0 || len(raw) > 40_000 {
			t.Fatalf("docs/invariants/%s size is %d bytes, must be in (0, 40000]", name, len(raw))
		}
		shardSummary = append(shardSummary, fmt.Sprintf("%s=%dB", name, len(raw)))
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		bMax, bLine, bViolations := checkInvariantBulletLengths("docs/invariants/"+name, text, invariantBulletMaxBytes)
		if bMax > maxBulletBytes {
			maxBulletBytes = bMax
			maxBulletLine = bLine
			maxBulletFile = "docs/invariants/" + name
		}
		for _, v := range bViolations {
			t.Errorf("%s:%d (%dB > %dB): %s [%s]", v.File, v.Line, v.Bytes, invariantBulletMaxBytes, invariantBulletLimitGuidance, v.Snippet)
		}
		lines := strings.Split(text, "\n")
		firstSecIdx := -1
		for idx, line := range lines {
			if anyH2OrH3Re.MatchString(line) {
				if match := headingForbiddenRe.FindString(line); match != "" {
					t.Fatalf("docs/invariants/%s:%d heading must not embed version/wave token %q: %s", name, idx+1, match, line)
				}
			}
			if anyH3Re.MatchString(line) {
				if !sectionStartRe.MatchString(line) {
					t.Fatalf("docs/invariants/%s:%d non-standard ### heading must match ^### \\d+\\.\\d+ : %s", name, idx+1, line)
				}
				if firstSecIdx < 0 {
					firstSecIdx = idx
				}
			}
		}
		if firstSecIdx < 0 {
			t.Fatalf("docs/invariants/%s must define at least one ### X.Y section", name)
		}
		preamble := strings.Join(lines[:firstSecIdx], "\n") + "\n"
		if len(preamble) > 8_500 {
			t.Fatalf("docs/invariants/%s preamble before first section is %d bytes, limit is 8500", name, len(preamble))
		}
		for i := 0; i < len(lines); {
			if strings.HasPrefix(lines[i], "## ") || strings.HasPrefix(lines[i], "##\t") {
				j := i + 1
				for j < len(lines) && !sectionBoundaryRe.MatchString(lines[j]) {
					j++
				}
				h2Intro := strings.Join(lines[i:j], "\n")
				if j < len(lines) {
					h2Intro += "\n"
				}
				if len(h2Intro) > 8_500 {
					t.Fatalf("docs/invariants/%s ## intro block at line %d is %d bytes, limit is 8500", name, i+1, len(h2Intro))
				}
				i = j
				continue
			}
			m := sectionStartRe.FindStringSubmatch(lines[i])
			if m == nil {
				i++
				continue
			}
			secID := m[1]
			j := i + 1
			for j < len(lines) && !sectionBoundaryRe.MatchString(lines[j]) {
				j++
			}
			secContent := strings.Join(lines[i:j], "\n")
			if j < len(lines) {
				secContent += "\n"
			}
			secBytes := len(secContent)
			if secBytes > 8_500 {
				t.Fatalf("docs/invariants/%s section ### %s size is %d bytes, limit is 8500", name, secID, secBytes)
			}
			if secBytes > maxSecBytes {
				maxSecBytes = secBytes
				maxSecID = secID
				maxSecShard = name
			}
			if prev, exists := sectionOwner[secID]; exists {
				t.Fatalf("duplicate invariant section ### %s found in both %s and %s", secID, prev, name)
			}
			sectionOwner[secID] = name
			i = j
		}
	}

	retiredPath := filepath.Join(repoRoot, "docs", "INVARIANTS_RETIRED.md")
	retiredRaw, err := os.ReadFile(retiredPath)
	if err != nil {
		t.Fatalf("read %s: %v", retiredPath, err)
	}
	retiredText := strings.ReplaceAll(string(retiredRaw), "\r\n", "\n")

	refCounts, scriptMalformedErrs, err := collectRepoInvariantRefCounts(repoRoot)
	if err != nil {
		t.Fatalf("collect live INVARIANT(§X.Y) ref counts: %v", err)
	}
	for _, msg := range scriptMalformedErrs {
		t.Error(msg)
	}
	lifecycleErrs := evaluateInvariantsLifecycle(overviewText, retiredText, sectionOwner, refCounts, historicalBaselineSections)
	for _, msg := range lifecycleErrs {
		t.Error(msg)
	}
	minRefCount := -1
	minRefSec := ""
	for secID := range sectionOwner {
		c := refCounts[secID]
		if minRefCount < 0 || c < minRefCount || (c == minRefCount && secID < minRefSec) {
			minRefCount = c
			minRefSec = secID
		}
	}
	t.Logf("docs/INVARIANTS.md=%dB; shards(%d): %s; active_sections=%d; largest_sec=§%s (%s, %dB); largest_bullet=%s:%d (%dB <= %dB); min_ref_count=%d (§%s)",
		len(overviewRaw), len(gotShards), strings.Join(shardSummary, ", "), len(sectionOwner), maxSecID, maxSecShard, maxSecBytes, maxBulletFile, maxBulletLine, maxBulletBytes, invariantBulletMaxBytes, minRefCount, minRefSec)

	// 6. Root AGENTS.md (<= 150 lines), all 8 subdirectory AGENTS.md files (<= 55 lines),
	//    and zero broken invariants shard references across all AGENTS.md files.
	countLines := func(rel string, maxLines int) {
		t.Helper()
		p := filepath.Join(repoRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("missing required %s: %v", rel, err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if len(strings.TrimSpace(text)) == 0 {
			t.Fatalf("%s must not be empty", rel)
		}
		text = strings.TrimSuffix(text, "\n")
		lines := strings.Count(text, "\n") + 1
		if lines > maxLines {
			t.Fatalf("%s has %d lines, limit is %d", rel, lines, maxLines)
		}
	}
	countLines("AGENTS.md", 150)
	subdirAgents := []string{
		"internal/database/AGENTS.md",
		"internal/httpserver/AGENTS.md",
		"internal/bangumi/AGENTS.md",
		"internal/extmeta/AGENTS.md",
		"web/reader/AGENTS.md",
		"android/AGENTS.md",
		"android/app/src/main/jni/AGENTS.md",
		"scripts/AGENTS.md",
	}
	for _, rel := range subdirAgents {
		countLines(rel, 55)
	}

	shardBareNameRe := regexp.MustCompile(`\b(\d{2}[a-z]?-[a-z0-9-]+\.md)\b`)
	skipWalkDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"build":        true,
		"vendor":       true,
		"reader_dist":  true,
	}
	agentsFilesChecked := 0
	if err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipWalkDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "AGENTS.md" {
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
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		agentsFilesChecked++
		for _, m := range linkRe.FindAllStringSubmatch(text, -1) {
			shard := m[1]
			if !diskShardSet[shard] {
				t.Fatalf("%s links to missing shard invariants/%s (not found in docs/invariants/)", relSlash, shard)
			}
		}
		for _, m := range shardBareNameRe.FindAllStringSubmatch(text, -1) {
			shard := m[1]
			if !diskShardSet[shard] {
				t.Fatalf("%s references missing shard %s (not found in docs/invariants/)", relSlash, shard)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("walk AGENTS.md files: %v", err)
	}
	if agentsFilesChecked < len(subdirAgents)+1 {
		t.Fatalf("expected at least %d AGENTS.md files checked for shard links, got %d", len(subdirAgents)+1, agentsFilesChecked)
	}
}

func TestInvariantLifecycleAndBulletLimitSelfTest(t *testing.T) {
	baseOverview := strings.Join([]string{
		"| 活页分册 | 覆盖节号 | 核心故障域与契约范围 |",
		"| :--- | :--- | :--- |",
		"| [02-sqlite-tx-and-multi-db-schemas.md](invariants/02-sqlite-tx-and-multi-db-schemas.md) | `§2.1 ~ §2.9` | SQLite |",
		"| [03-union-archive-and-watch.md](invariants/03-union-archive-and-watch.md) | `§4.1 ~ §4.4` | Union |",
	}, "\n")
	emptyRetired := strings.Join([]string{
		"# Retired",
		"| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |",
		"| :--- | :--- | :--- | :--- |",
	}, "\n")
	baseBaseline := []string{"2.1", "2.2", "2.3", "2.4", "2.5", "2.6", "2.7", "2.8", "2.9", "4.1", "4.2", "4.3", "4.4"}
	makeBaseOwners := func() map[string]string {
		m := make(map[string]string)
		for i := 1; i <= 9; i++ {
			m[fmt.Sprintf("2.%d", i)] = "02-sqlite-tx-and-multi-db-schemas.md"
		}
		for i := 1; i <= 4; i++ {
			m[fmt.Sprintf("4.%d", i)] = "03-union-archive-and-watch.md"
		}
		return m
	}
	makeBaseRefs := func() map[string]int {
		m := make(map[string]int)
		for _, id := range baseBaseline {
			m[id] = 2
		}
		return m
	}

	// 1. Bullet > 1350 B is blocked; indented sub-bullets and ordered-list neighbors pass cleanly.
	t.Run("bullet_limit_blocks_overlong_and_allows_nested_and_ordered_neighbors", func(t *testing.T) {
		longBody := strings.Repeat("a", 1347) // len("  - ") + 1347 = 1351 B (> 1350 B)
		doc := strings.Join([]string{
			"### 2.8 Multi-DB",
			"- **契约红线**：",
			"  1. **主库**：",
			"     - short indented bullet A",
			"     - short indented bullet B",
			"  2. **Bangumi**：short ordered item that must terminate previous bullet",
			"  - " + longBody,
			"```markdown",
			"- " + strings.Repeat("z", 1500),
			"```",
		}, "\n")
		maxFound, maxLine, violations := checkInvariantBulletLengths("virtual/02.md", doc, invariantBulletMaxBytes)
		if len(violations) != 1 {
			t.Fatalf("expected exactly 1 bullet violation (ignoring fenced code and short nested items), got %+v", violations)
		}
		if violations[0].Line != 7 || violations[0].Bytes != len("  - "+longBody) || maxFound != violations[0].Bytes || maxLine != 7 {
			t.Fatalf("unexpected violation metadata: %+v (maxFound=%d maxLine=%d)", violations[0], maxFound, maxLine)
		}
		if !strings.Contains(invariantBulletLimitGuidance, "1350 bytes") {
			t.Fatalf("guidance missing 1350 bytes: %s", invariantBulletLimitGuidance)
		}

		// Adjacent ordered lists and indented sub-bullets all <= 1350 B -> 0 violations.
		shortDoc := strings.Join([]string{
			"- **契约红线**：",
			"  1. **主库**：",
			"     - " + strings.Repeat("x", 900),
			"     - " + strings.Repeat("y", 900),
			"  2. **次库**：" + strings.Repeat("w", 900),
			"- **守卫单测**：`a_test.go`",
		}, "\n")
		_, _, okViolations := checkInvariantBulletLengths("virtual/ok.md", shortDoc, invariantBulletMaxBytes)
		if len(okViolations) != 0 {
			t.Fatalf("expected 0 violations for well-formed short bullets next to ordered lists, got %+v", okViolations)
		}
	})

	// 2. Adding a new §2.10 via overview routing table + shard + live ref_count >= 1 passes with zero gate code edits.
	t.Run("adding_new_section_2_10_passes_without_hardcode_update", func(t *testing.T) {
		overview := strings.Replace(baseOverview, "`§2.1 ~ §2.9`", "`§2.1 ~ §2.10`", 1)
		owners := makeBaseOwners()
		owners["2.10"] = "02-sqlite-tx-and-multi-db-schemas.md"
		refs := makeBaseRefs()
		refs["2.10"] = 1
		if errs := evaluateInvariantsLifecycle(overview, emptyRetired, owners, refs, baseBaseline); len(errs) != 0 {
			t.Fatalf("expected new §2.10 to pass lifecycle gate, got %v", errs)
		}

		// Mismatched shard assignment between overview routing table and shard file must be caught.
		owners["2.10"] = "03-union-archive-and-watch.md"
		if errs := evaluateInvariantsLifecycle(overview, emptyRetired, owners, refs, baseBaseline); len(errs) == 0 {
			t.Fatalf("expected shard mismatch for §2.10 to be blocked")
		}
	})

	// 3. Retiring historical §4.3 (ref_count == 0, removed from active shard & routing table, tombstoned with reason) passes.
	t.Run("retiring_historical_section_4_3_with_tombstone_passes", func(t *testing.T) {
		overview := strings.Replace(baseOverview, "`§4.1 ~ §4.4`", "`§4.1 ~ §4.2`、`§4.4`", 1)
		owners := makeBaseOwners()
		delete(owners, "4.3")
		refs := makeBaseRefs()
		refs["4.3"] = 0
		retired := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 / v5.0.0 | 子系统退役，由统一进度服务替代 |\n"
		if errs := evaluateInvariantsLifecycle(overview, retired, owners, refs, baseBaseline); len(errs) != 0 {
			t.Fatalf("expected clean retirement of §4.3 to pass, got %v", errs)
		}
	})

	// 4. Negative checks: silent deletion, retiring with live refs, empty reason, active/retired collision, zombie active section.
	t.Run("negative_lifecycle_violations_blocked", func(t *testing.T) {
		overviewNo43 := strings.Replace(baseOverview, "`§4.1 ~ §4.4`", "`§4.1 ~ §4.2`、`§4.4`", 1)
		ownersNo43 := makeBaseOwners()
		delete(ownersNo43, "4.3")
		refsZero43 := makeBaseRefs()
		refsZero43["4.3"] = 0

		// 4a. Deleting historical §4.3 without tombstone in INVARIANT_RETIRED.md -> blocked.
		errsSilent := evaluateInvariantsLifecycle(overviewNo43, emptyRetired, ownersNo43, refsZero43, baseBaseline)
		if len(errsSilent) == 0 || !strings.Contains(strings.Join(errsSilent, "\n"), "§4.3") {
			t.Fatalf("expected silent deletion of §4.3 without tombstone to be blocked, got %v", errsSilent)
		}

		// 4b. Retiring §4.3 while live code still has ref_count >= 1 -> blocked.
		retired43 := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 | 已移除 |\n"
		refsLive43 := makeBaseRefs()
		refsLive43["4.3"] = 1
		errsLiveRef := evaluateInvariantsLifecycle(overviewNo43, retired43, ownersNo43, refsLive43, baseBaseline)
		if len(errsLiveRef) == 0 || !strings.Contains(strings.Join(errsLiveRef, "\n"), "ref_count=1") {
			t.Fatalf("expected retiring §4.3 with live ref_count=1 to be blocked, got %v", errsLiveRef)
		}

		// 4c. Retiring §4.3 with empty reason column -> blocked.
		retiredEmptyReason := emptyRetired + "\n| `§4.3` | 联合库旧进度合并 | 2026-12-22 |   |\n"
		errsEmptyReason := evaluateInvariantsLifecycle(overviewNo43, retiredEmptyReason, ownersNo43, refsZero43, baseBaseline)
		if len(errsEmptyReason) == 0 || !strings.Contains(strings.Join(errsEmptyReason, "\n"), "non-empty retirement reason") {
			t.Fatalf("expected empty retirement reason to be blocked, got %v", errsEmptyReason)
		}

		// 4d. Overlap/collision between active routing table and retired tombstone -> blocked.
		errsCollide := evaluateInvariantsLifecycle(baseOverview, retired43, makeBaseOwners(), makeBaseRefs(), baseBaseline)
		if len(errsCollide) == 0 || !strings.Contains(strings.Join(errsCollide, "\n"), "collides") {
			t.Fatalf("expected active/retired collision on §4.3 to be blocked, got %v", errsCollide)
		}

		// 4e. Zombie active section with ref_count == 0 -> blocked with retirement/anchor hint.
		errsZombie := evaluateInvariantsLifecycle(baseOverview, emptyRetired, makeBaseOwners(), refsZero43, baseBaseline)
		if len(errsZombie) == 0 || !strings.Contains(strings.Join(errsZombie, "\n"), "INVARIANTS_RETIRED.md") {
			t.Fatalf("expected zombie active section §4.3 (ref_count=0) to be blocked, got %v", errsZombie)
		}

		// 4f. Unknown/dangling section §9.99 referenced in live source/scripts -> blocked.
		refsUnknown := makeBaseRefs()
		refsUnknown["9.99"] = 1
		errsUnknown := evaluateInvariantsLifecycle(baseOverview, emptyRetired, makeBaseOwners(), refsUnknown, baseBaseline)
		if len(errsUnknown) == 0 || !strings.Contains(strings.Join(errsUnknown, "\n"), "unknown/dangling section §9.99") {
			t.Fatalf("expected unknown/dangling section §9.99 to be blocked, got %v", errsUnknown)
		}

		// 4g. Malformed script # comment anchors (missing § or fullwidth parens) -> blocked.
		_, pyMalformed := countScriptHashCommentInvariantAnchorsWithErrors("scripts/bad.py", []byte("# INVARIANT(6.13)\n# INVARIANT（§6.13）\n"))
		if len(pyMalformed) != 2 {
			t.Fatalf("expected 2 malformed script anchor errors, got %v", pyMalformed)
		}
	})

	// 5. Ops script hash comment scanner ignores string literals & regexes while counting real # comments.
	t.Run("script_hash_comment_scanner_ignores_strings", func(t *testing.T) {
		pySrc := []byte(strings.Join([]string{
			`PATTERN = "INVARIANT(§9.1)"`,
			`DOC = """`,
			`# INVARIANT(§9.2)`,
			`"""`,
			`# INVARIANT(§6.13, §6.14): real comment`,
			`x = 'a # INVARIANT(§9.3)'`,
		}, "\n"))
		pyCounts := countScriptHashCommentInvariantAnchors("scripts/sample.py", pySrc)
		if pyCounts["6.13"] != 1 || pyCounts["6.14"] != 1 || len(pyCounts) != 2 {
			t.Fatalf("unexpected Python comment counts: %v", pyCounts)
		}

		shSrc := []byte(strings.Join([]string{
			`echo "foo # INVARIANT(§9.1)"`,
			`echo 'bar # INVARIANT(§9.2)'`,
			`n=${#arr[@]}`,
			`# INVARIANT(§6.13): shell comment`,
			`cmd --ok # INVARIANT(§2.9)`,
		}, "\n"))
		shCounts := countScriptHashCommentInvariantAnchors("scripts/sample.sh", shSrc)
		if shCounts["6.13"] != 1 || shCounts["2.9"] != 1 || len(shCounts) != 2 {
			t.Fatalf("unexpected Shell comment counts: %v", shCounts)
		}
	})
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

func TestInvariantPhase15CrossPackageGates(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	parseRel := func(rel string) (*token.FileSet, *ast.File) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return fset, fileAST
	}

	// #1. §2.5 mobile/bridge.go Start() must invoke prepareSQLiteTemp(...) strictly before app.New(...).
	bridgeFset, bridgeAST := parseRel("mobile/bridge.go")
	appAliases := map[string]bool{}
	for _, imp := range bridgeAST.Imports {
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if unquoted == "github.com/xJogger/fake-komga-115/internal/app" || strings.HasSuffix(unquoted, "/internal/app") {
			if imp.Name == nil {
				appAliases["app"] = true
			} else if imp.Name.Name != "_" {
				appAliases[imp.Name.Name] = true
			}
		}
	}
	if len(appAliases) == 0 {
		appAliases["app"] = true
	}
	var startFn *ast.FuncDecl
	for _, decl := range bridgeAST.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "Start" && fn.Body != nil {
			startFn = fn
			break
		}
	}
	if startFn == nil {
		t.Fatal("mobile/bridge.go: func Start not found")
	}
	tempPos := 0
	appNewPos := 0
	ast.Inspect(startFn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "prepareSQLiteTemp" && tempPos == 0 {
				tempPos = bridgeFset.Position(call.Pos()).Offset
			}
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && appAliases[pkg.Name] && fun.Sel.Name == "New" && appNewPos == 0 {
				appNewPos = bridgeFset.Position(call.Pos()).Offset
			}
		}
		return true
	})
	if !(tempPos > 0 && appNewPos > tempPos) {
		t.Fatalf("mobile/bridge.go func Start must call prepareSQLiteTemp(...) before app.New(...) (§2.5): tempPos=%d, appNewPos=%d", tempPos, appNewPos)
	}

	// #6a. §2.6 internal/httpserver/admin.go: updateLibrary, cancelLibraryJobs, and deleteLibrary
	//      must invoke stopLibraryWatch(...) to release OS directory handles when hiding/disabling/deleting.
	_, adminAST := parseRel("internal/httpserver/admin.go")
	adminFuncs := make(map[string]*ast.FuncDecl)
	for _, decl := range adminAST.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name != nil && fn.Body != nil {
			adminFuncs[fn.Name.Name] = fn
		}
	}
	callsStopLibraryWatchDirectly := func(fn *ast.FuncDecl) bool {
		called := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if fun.Sel.Name == "stopLibraryWatch" {
					called = true
					return false
				}
			case *ast.Ident:
				if fun.Name == "stopLibraryWatch" {
					called = true
					return false
				}
			}
			return true
		})
		return called
	}
	// Verify cancelLibraryJobs and deleteLibrary call stopLibraryWatch directly.
	for _, methodName := range []string{"cancelLibraryJobs", "deleteLibrary"} {
		fn := adminFuncs[methodName]
		if fn == nil {
			t.Fatalf("internal/httpserver/admin.go: method %s not found (§2.6)", methodName)
		}
		if !callsStopLibraryWatchDirectly(fn) {
			t.Fatalf("internal/httpserver/admin.go: %s must call stopLibraryWatch(...) (§2.6)", methodName)
		}
	}
	// Verify updateLibrary invokes stopLibraryWatch directly or via its same-file update helper
	// (excluding cancelLibraryJobs, because disabling watchEnabled on an enabled library must also stop watching).
	updateFn := adminFuncs["updateLibrary"]
	if updateFn == nil {
		t.Fatal("internal/httpserver/admin.go: method updateLibrary not found (§2.6)")
	}
	updateStopsWatch := callsStopLibraryWatchDirectly(updateFn)
	if !updateStopsWatch {
		ast.Inspect(updateFn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name == "cancelLibraryJobs" {
				return true
			}
			if helper := adminFuncs[sel.Sel.Name]; helper != nil && callsStopLibraryWatchDirectly(helper) {
				updateStopsWatch = true
				return false
			}
			return true
		})
	}
	if !updateStopsWatch {
		t.Fatal("internal/httpserver/admin.go: updateLibrary (or its dedicated save helper) must call stopLibraryWatch(...) (§2.6)")
	}

	// #6b. §5.15 internal/cjk/cjk.go: const FTSSeparator must remain locked to "\u2C00".
	_, cjkAST := parseRel("internal/cjk/cjk.go")
	foundFTSSeparator := false
	for _, decl := range cjkAST.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if name.Name != "FTSSeparator" {
					continue
				}
				foundFTSSeparator = true
				if i >= len(vs.Values) {
					t.Fatal("internal/cjk/cjk.go: const FTSSeparator has no initializer (§5.15)")
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("internal/cjk/cjk.go: const FTSSeparator must be a string literal (§5.15), got %T", vs.Values[i])
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("internal/cjk/cjk.go: unquote FTSSeparator: %v", err)
				}
				if val != "\u2C00" {
					t.Fatalf("internal/cjk/cjk.go: const FTSSeparator = %q, must be strictly %q (§5.15)", val, "\u2C00")
				}
			}
		}
	}
	if !foundFTSSeparator {
		t.Fatal("internal/cjk/cjk.go: const FTSSeparator not found (§5.15)")
	}
}

type sourceCommentBlock struct {
	startLine  int
	endLine    int
	isLine     bool
	standalone bool
	text       string
}

func isStandaloneCommentOffsetBytes(src []byte, offset int) bool {
	for i := offset - 1; i >= 0 && src[i] != '\n'; i-- {
		switch src[i] {
		case ' ', '\t', '\r', '\f', '\v':
		default:
			return false
		}
	}
	return true
}

func isStandaloneCommentOffsetString(src string, offset int) bool {
	for i := offset - 1; i >= 0 && src[i] != '\n'; i-- {
		switch src[i] {
		case ' ', '\t', '\r', '\f', '\v':
		default:
			return false
		}
	}
	return true
}

func extractGoCommentBlocks(filename string, src []byte) []sourceCommentBlock {
	fset := token.NewFileSet()
	file := fset.AddFile(filename, fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)

	var blocks []sourceCommentBlock
	sawCodeSinceLastComment := false
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.COMMENT {
			sawCodeSinceLastComment = true
			continue
		}
		offset := file.Offset(pos)
		curStandalone := isStandaloneCommentOffsetBytes(src, offset)
		startLine := file.Line(pos)
		endLine := startLine + strings.Count(lit, "\n")
		isLine := strings.HasPrefix(lit, "//")
		if isLine && curStandalone && !sawCodeSinceLastComment && len(blocks) > 0 {
			prev := &blocks[len(blocks)-1]
			if prev.isLine && prev.standalone && startLine == prev.endLine+1 {
				prev.text += "\n" + lit
				prev.endLine = endLine
				sawCodeSinceLastComment = false
				continue
			}
		}
		blocks = append(blocks, sourceCommentBlock{
			startLine:  startLine,
			endLine:    endLine,
			isLine:     isLine,
			standalone: curStandalone,
			text:       lit,
		})
		sawCodeSinceLastComment = false
	}
	return blocks
}

func isASCIIIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
}

func isASCIIIdentPart(b byte) bool {
	return isASCIIIdentStart(b) || (b >= '0' && b <= '9')
}

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isCPPDigitSeparator(src string, quoteIdx int) bool {
	if quoteIdx <= 0 || quoteIdx+1 >= len(src) {
		return false
	}
	if !isASCIIHexDigit(src[quoteIdx-1]) || !isASCIIHexDigit(src[quoteIdx+1]) {
		return false
	}
	j := quoteIdx - 1
	for j > 0 && (isASCIIIdentPart(src[j-1]) || src[j-1] == '\'') {
		j--
	}
	return src[j] >= '0' && src[j] <= '9'
}

func isJSRegexPrefixKeyword(word string) bool {
	switch word {
	case "return", "throw", "case", "delete", "void", "typeof", "yield", "await",
		"in", "instanceof", "of", "new", "else", "do":
		return true
	}
	return false
}

func isJSControlCondKeyword(word string) bool {
	switch word {
	case "if", "while", "for", "with":
		return true
	}
	return false
}

// extractCLikeCommentBlocks extracts real // and /*...*/ comments from JS/TS/TSX/JSX/Kotlin/Java/C++
// sources while strictly skipping string literals (including escaped quotes, JS/TS template
// literals with nested ${...}, Kotlin raw """...""" and ${...}, Java text blocks, C++ raw R"(...)"
// with u8/u/U/L encoding prefixes, C++14 digit separators, JSX closing/self-closing tags, and
// JS/TS regex literals including after control-flow parens). Only consecutive standalone // lines
// with no intervening code tokens are merged into one block.
func extractCLikeCommentBlocks(src string, ext string) []sourceCommentBlock {
	isJSX := ext == ".tsx" || ext == ".jsx"
	isJS := ext == ".js" || ext == ".ts" || isJSX
	isKT := ext == ".kt"
	isJava := ext == ".java"
	isCPP := ext == ".cpp" || ext == ".h"

	type interpFrame struct {
		kind       byte // '`': JS template, '"': Kotlin normal string, 'T': Kotlin triple string
		braceDepth int
	}

	n := len(src)
	i := 0
	line := 1
	regexAllowed := true
	prevWasDot := false
	pendingControlParen := false
	pendingForKeyword := false
	sawCodeSinceLastComment := false
	var parenStack []bool
	var interpStack []interpFrame
	var blocks []sourceCommentBlock

	appendBlock := func(startLine, endLine int, isLine, standalone bool, raw string) {
		if isLine && standalone && !sawCodeSinceLastComment && len(blocks) > 0 {
			prev := &blocks[len(blocks)-1]
			if prev.isLine && prev.standalone && startLine == prev.endLine+1 {
				prev.text += "\n" + raw
				prev.endLine = endLine
				sawCodeSinceLastComment = false
				return
			}
		}
		blocks = append(blocks, sourceCommentBlock{
			startLine:  startLine,
			endLine:    endLine,
			isLine:     isLine,
			standalone: standalone,
			text:       raw,
		})
		sawCodeSinceLastComment = false
	}

	skipEscaped := func() {
		// Called when src[i] == '\\'.
		i++
		if i >= n {
			return
		}
		if src[i] == '\r' && i+1 < n && src[i+1] == '\n' {
			line++
			i += 2
			return
		}
		if src[i] == '\n' {
			line++
			i++
			return
		}
		_, size := utf8.DecodeRuneInString(src[i:])
		if size <= 0 {
			size = 1
		}
		i += size
	}

	scanJSTemplateBody := func() {
		for i < n {
			ch := src[i]
			if ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == '`' {
				i++
				regexAllowed = false
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return
			}
			if ch == '$' && i+1 < n && src[i+1] == '{' {
				i += 2
				interpStack = append(interpStack, interpFrame{kind: '`', braceDepth: 1})
				regexAllowed = true
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return
			}
			if ch == '\n' {
				line++
			}
			i++
		}
	}

	scanKotlinStringBody := func(triple bool) {
		for i < n {
			ch := src[i]
			if !triple && ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == '$' && i+1 < n && src[i+1] == '{' {
				i += 2
				kind := byte('"')
				if triple {
					kind = 'T'
				}
				interpStack = append(interpStack, interpFrame{kind: kind, braceDepth: 1})
				return
			}
			if triple {
				if ch == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
					// In Kotlin raw strings, runs of >3 quotes end on the last 3 quotes.
					for i+3 < n && src[i+3] == '"' {
						i++
					}
					i += 3
					return
				}
			} else {
				if ch == '"' {
					i++
					return
				}
				if ch == '\n' {
					line++
					i++
					return
				}
			}
			if ch == '\n' {
				line++
			}
			i++
		}
	}

	scanQuotedString := func(quote byte) {
		for i < n {
			ch := src[i]
			if ch == '\\' {
				skipEscaped()
				continue
			}
			if ch == quote {
				i++
				return
			}
			if ch == '\n' {
				line++
				i++
				return
			}
			i++
		}
	}

	tryScanCPPRawString := func() bool {
		// Called when isCPP && src[i] == 'R' && i+1 < n && src[i+1] == '"'.
		// Ensure R is not the tail of a regular identifier (allow u8/u/U/L encoding prefixes).
		if i > 0 && isASCIIIdentPart(src[i-1]) {
			prefixOK := false
			if i >= 2 && src[i-2] == 'u' && src[i-1] == '8' && (i == 2 || !isASCIIIdentPart(src[i-3])) {
				prefixOK = true
			} else if (src[i-1] == 'u' || src[i-1] == 'U' || src[i-1] == 'L') && (i == 1 || !isASCIIIdentPart(src[i-2])) {
				prefixOK = true
			}
			if !prefixOK {
				return false
			}
		}
		j := i + 2
		delimStart := j
		for j < n && src[j] != '(' {
			b := src[j]
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == ')' || b == '\\' || j-delimStart > 16 {
				return false
			}
			j++
		}
		if j >= n || src[j] != '(' {
			return false
		}
		delim := src[delimStart:j]
		closing := ")" + delim + `"`
		i = j + 1
		for i < n {
			if strings.HasPrefix(src[i:], closing) {
				i += len(closing)
				return true
			}
			if src[i] == '\n' {
				line++
			}
			i++
		}
		return true
	}

	tryScanJSRegex := func() bool {
		// Called when isJS && regexAllowed && src[i] == '/' (not // or /*).
		j := i + 1
		inClass := false
		for j < n {
			ch := src[j]
			if ch == '\n' || ch == '\r' {
				return false
			}
			if ch == '\\' {
				if j+1 >= n || src[j+1] == '\n' || src[j+1] == '\r' {
					return false
				}
				j += 2
				continue
			}
			if ch == '[' {
				inClass = true
				j++
				continue
			}
			if ch == ']' {
				inClass = false
				j++
				continue
			}
			if ch == '/' && !inClass {
				j++
				for j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z')) {
					j++
				}
				i = j
				regexAllowed = false
				prevWasDot = false
				pendingControlParen = false
				pendingForKeyword = false
				return true
			}
			j++
		}
		return false
	}

	for i < n {
		ch := src[i]

		// Whitespace (does not alter control-paren or comment-merging state)
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\f' || ch == '\v' {
			i++
			continue
		}
		if ch == '\n' {
			line++
			i++
			continue
		}

		// Line comment //
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			start := i
			startLine := line
			standalone := isStandaloneCommentOffsetString(src, start)
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			raw := strings.TrimSuffix(src[start:i], "\r")
			appendBlock(startLine, startLine, true, standalone, raw)
			continue
		}

		// Block comment /* ... */
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			startLine := line
			standalone := isStandaloneCommentOffsetString(src, start)
			i += 2
			for i < n {
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					i += 2
					break
				}
				if src[i] == '\n' {
					line++
				}
				i++
			}
			appendBlock(startLine, line, false, standalone, src[start:i])
			continue
		}

		// JSX closing tag `</Tag>` or fragment `</>` (short-circuit before `<` / JS regex)
		if isJSX && ch == '<' && i+1 < n && src[i+1] == '/' && i+2 < n && (isASCIIIdentStart(src[i+2]) || src[i+2] == '>') {
			sawCodeSinceLastComment = true
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// JSX self-closing tag end `/>` (short-circuit before JS regex)
		if isJSX && ch == '/' && i+1 < n && src[i+1] == '>' {
			sawCodeSinceLastComment = true
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// JS/TS regex literal
		if isJS && ch == '/' && regexAllowed {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			if tryScanJSRegex() {
				continue
			}
			i++
			regexAllowed = true
			prevWasDot = false
			continue
		}

		// Kotlin / Java triple-quoted strings """..."""
		if (isKT || isJava) && ch == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i += 3
			if isKT {
				scanKotlinStringBody(true)
			} else {
				for i < n {
					if src[i] == '\\' {
						skipEscaped()
						continue
					}
					if src[i] == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
						i += 3
						break
					}
					if src[i] == '\n' {
						line++
					}
					i++
				}
			}
			continue
		}

		// Double-quoted strings
		if ch == '"' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i++
			if isKT {
				scanKotlinStringBody(false)
			} else {
				scanQuotedString('"')
				regexAllowed = false
				prevWasDot = false
			}
			continue
		}

		// Single-quoted strings / char literals (skipping C++14 digit separators like 1'000)
		if ch == '\'' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			if isCPP && isCPPDigitSeparator(src, i) {
				i++
				continue
			}
			i++
			scanQuotedString('\'')
			regexAllowed = false
			prevWasDot = false
			continue
		}

		// JS/TS template literal or Kotlin backtick-escaped identifier
		if ch == '`' {
			sawCodeSinceLastComment = true
			pendingControlParen = false
			pendingForKeyword = false
			i++
			if isJS {
				scanJSTemplateBody()
			} else if isKT {
				for i < n && src[i] != '`' && src[i] != '\n' {
					i++
				}
				if i < n && src[i] == '`' {
					i++
				}
			}
			continue
		}

		// Interpolation brace tracking for JS/TS ${...} and Kotlin ${...}
		if ch == '{' {
			sawCodeSinceLastComment = true
			if len(interpStack) > 0 {
				interpStack[len(interpStack)-1].braceDepth++
			}
			i++
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}
		if ch == '}' {
			sawCodeSinceLastComment = true
			i++
			if len(interpStack) > 0 {
				top := &interpStack[len(interpStack)-1]
				top.braceDepth--
				if top.braceDepth == 0 {
					kind := top.kind
					interpStack = interpStack[:len(interpStack)-1]
					switch kind {
					case '`':
						scanJSTemplateBody()
					case '"':
						scanKotlinStringBody(false)
					case 'T':
						scanKotlinStringBody(true)
					}
					continue
				}
			}
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// Identifiers / keywords (C++ raw strings with optional u8/u/U/L prefix; JS/TS regex vs division context)
		if isASCIIIdentStart(ch) {
			sawCodeSinceLastComment = true
			start := i
			i++
			for i < n && isASCIIIdentPart(src[i]) {
				i++
			}
			word := src[start:i]
			if isCPP && i < n && src[i] == '"' && (word == "R" || word == "u8R" || word == "uR" || word == "UR" || word == "LR") {
				saved := i
				i = saved - 1
				if tryScanCPPRawString() {
					regexAllowed = false
					prevWasDot = false
					pendingControlParen = false
					pendingForKeyword = false
					continue
				}
				i = saved
			}
			if !prevWasDot && isJSControlCondKeyword(word) {
				pendingControlParen = true
				pendingForKeyword = word == "for"
				regexAllowed = false
			} else if !prevWasDot && pendingForKeyword && word == "await" {
				pendingControlParen = true
				pendingForKeyword = false
				regexAllowed = false
			} else {
				pendingControlParen = false
				pendingForKeyword = false
				if !prevWasDot && isJSRegexPrefixKeyword(word) {
					regexAllowed = true
				} else {
					regexAllowed = false
				}
			}
			prevWasDot = false
			continue
		}

		// Numeric literals
		if ch >= '0' && ch <= '9' {
			sawCodeSinceLastComment = true
			i++
			for i < n && (isASCIIIdentPart(src[i]) || (isCPP && src[i] == '\'')) {
				i++
			}
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}

		// Operators & punctuation for JS/TS regex heuristic
		sawCodeSinceLastComment = true
		if (ch == '+' && i+1 < n && src[i+1] == '+') || (ch == '-' && i+1 < n && src[i+1] == '-') {
			i += 2
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
			continue
		}
		switch ch {
		case '(':
			if isJS {
				parenStack = append(parenStack, pendingControlParen)
			}
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case ')':
			if isJS && len(parenStack) > 0 {
				regexAllowed = parenStack[len(parenStack)-1]
				parenStack = parenStack[:len(parenStack)-1]
			} else {
				regexAllowed = false
			}
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case ']':
			regexAllowed = false
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		case '.':
			regexAllowed = false
			prevWasDot = true
			pendingControlParen = false
			pendingForKeyword = false
		case '[', ',', ';', ':', '?', '=', '!', '&', '|', '^', '~', '+', '-', '*', '/', '%', '<', '>':
			regexAllowed = true
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		default:
			prevWasDot = false
			pendingControlParen = false
			pendingForKeyword = false
		}
		i++
	}

	return blocks
}

func normalizeCommentBlockText(raw string) string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(text, "/*") {
		text = strings.TrimPrefix(text, "/*")
		text = strings.TrimSuffix(text, "*/")
	}
	lines := strings.Split(text, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "//") {
			s = strings.TrimSpace(strings.TrimLeft(s, "/"))
		} else {
			s = strings.TrimSpace(strings.TrimLeft(s, "*"))
		}
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

func truncateCommentSnippet(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

var (
	reInvariantAnchorStrict = regexp.MustCompile(`^INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)`)
	reInvariantSectionRef   = regexp.MustCompile(`§(\d+\.\d+)`)
	highRiskCommentPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bhas\s+no\s+index\b|\bunindexed\s+correlated\b|correlated\s+(?:EXISTS\s+)?subquer(?:y|ies)|\bfull[- ]table\s+(?:FTS5\s+)?integrity-check\b|无索引|没有索引|degrades\s+to\s+O\(|\bO\(N\s*[*x×]\s*M\)`),
		regexp.MustCompile(`(?i)\b(?:strict|global|fixed)\s+lock\s+order\b|\block\s+order\s*:|全局锁序|严格(?:全局)?锁序|加锁顺序`),
		regexp.MustCompile(`(?i)\bMUST\s+NEVER\s+be\s+(?:added|serialized|persisted|exposed)\b|\bmust\s+NEVER\s+import\b|\bmust\s+NOT\s+feed\s+uncolored\b|严禁(?:反向)?导入|严禁(?:加入|写入)明文|严禁在启动主线程`),
		regexp.MustCompile(`(?i)PRAGMA\s+temp_store_directory|PRAGMA\s+foreign_keys\s*=\s*OFF|symmetrically\s+quantized\s+into\s*\[-127,\s*127\]|unlock\s+immediately\s+before\s+heavy\s+inference|\bimmutable=1\b.{0,100}\bunloadSource\b|\bunloadSource\b.{0,100}\bimmutable=1\b`),
	}
)

var (
	invariantAnchorScanRoots = []string{
		"cmd",
		"internal",
		"mobile",
		"web/reader/host",
		"android/app/src/main",
		"android/app/src/standard",
		"android/app/src/eink",
	}
	invariantAnchorAllowedExts = map[string]bool{
		".go":   true,
		".ts":   true,
		".tsx":  true,
		".js":   true,
		".kt":   true,
		".java": true,
		".cpp":  true,
		".h":    true,
	}
	invariantAnchorSkipPathSegments = []string{
		"/testdata/",
		"/build/",
		"/node_modules/",
		"/static/reader/",
		"/static/reader_dist/",
	}
	invariantAnchorSkipExactFiles = map[string]bool{
		"internal/httpserver/static/ui/app.js":         true,
		"android/app/src/main/jni/stb_image_resize2.h": true,
	}
)

func isInvariantAnchorProductionFile(relSlash string) bool {
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	inRoot := false
	for _, root := range invariantAnchorScanRoots {
		if strings.HasPrefix(relSlash, root+"/") {
			inRoot = true
			break
		}
	}
	if !inRoot {
		return false
	}
	wrapped := "/" + relSlash + "/"
	for _, seg := range invariantAnchorSkipPathSegments {
		if strings.Contains(wrapped, seg) {
			return false
		}
	}
	name := filepath.Base(filepath.FromSlash(relSlash))
	if strings.HasSuffix(name, "_test.go") ||
		strings.HasSuffix(name, ".test.js") ||
		strings.HasSuffix(name, ".test.ts") ||
		strings.HasSuffix(name, ".test.cjs") {
		return false
	}
	if invariantAnchorSkipExactFiles[relSlash] {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	return invariantAnchorAllowedExts[ext]
}

func extractSourceCommentBlocks(relPath string, src []byte) []sourceCommentBlock {
	if len(src) == 0 {
		return nil
	}
	ext := strings.ToLower(filepath.Ext(relPath))
	if ext == ".go" {
		return extractGoCommentBlocks(relPath, src)
	}
	return extractCLikeCommentBlocks(string(src), ext)
}

func countSourceInvariantAnchors(relPath string, src []byte) map[string]int {
	counts := make(map[string]int)
	for _, blk := range extractSourceCommentBlocks(relPath, src) {
		norm := normalizeCommentBlockText(blk.text)
		if norm == "" {
			continue
		}
		searchFrom := 0
		for {
			idx := strings.Index(norm[searchFrom:], "INVARIANT(")
			if idx < 0 {
				break
			}
			pos := searchFrom + idx
			match := reInvariantAnchorStrict.FindString(norm[pos:])
			if match == "" {
				searchFrom = pos + len("INVARIANT(")
				continue
			}
			for _, ref := range reInvariantSectionRef.FindAllStringSubmatch(match, -1) {
				counts[ref[1]]++
			}
			searchFrom = pos + len(match)
		}
	}
	return counts
}

func validateSourceCommentAnchors(relPath string, src []byte, validSections map[string]bool) (int, []string) {
	return validateSourceCommentAnchorsWithOptions(relPath, src, validSections, false)
}

func validateSourceCommentAnchorsWithOptions(relPath string, src []byte, validSections map[string]bool, isPassSealed bool) (int, []string) {
	blocks := extractSourceCommentBlocks(relPath, src)

	anchoredBlocks := 0
	var errs []string
	for _, blk := range blocks {
		norm := normalizeCommentBlockText(blk.text)
		if norm == "" {
			continue
		}

		blockHasValidAnchor := false
		blockHasAnchorError := false

		if strings.Contains(norm, "INVARIANT（") {
			blockHasAnchorError = true
			errs = append(errs, fmt.Sprintf("%s:%d invalid INVARIANT anchor uses fullwidth parenthesis: %s",
				relPath, blk.startLine, truncateCommentSnippet(norm, 160)))
		}

		searchFrom := 0
		for {
			idx := strings.Index(norm[searchFrom:], "INVARIANT(")
			if idx < 0 {
				break
			}
			pos := searchFrom + idx
			match := reInvariantAnchorStrict.FindString(norm[pos:])
			if match == "" {
				blockHasAnchorError = true
				errs = append(errs, fmt.Sprintf("%s:%d malformed INVARIANT(...) anchor syntax (expected INVARIANT(§X.Y[, §A.B])): %s",
					relPath, blk.startLine, truncateCommentSnippet(norm[pos:], 120)))
				searchFrom = pos + len("INVARIANT(")
				continue
			}
			if isPassSealed {
				blockHasAnchorError = true
				errs = append(errs, fmt.Sprintf("%s:%d file is covered by a pass seal and must not contain %s (mutual exclusion)",
					relPath, blk.startLine, match))
				searchFrom = pos + len(match)
				continue
			}
			allRefsValid := true
			for _, ref := range reInvariantSectionRef.FindAllStringSubmatch(match, -1) {
				secID := ref[1]
				if !validSections[secID] {
					allRefsValid = false
					blockHasAnchorError = true
					errs = append(errs, fmt.Sprintf("%s:%d INVARIANT anchor %s references non-existent section §%s not found in docs/invariants/*.md",
						relPath, blk.startLine, match, secID))
				}
			}
			if allRefsValid {
				blockHasValidAnchor = true
			}
			searchFrom = pos + len(match)
		}

		if blockHasValidAnchor && !blockHasAnchorError {
			anchoredBlocks++
			continue
		}
		if blockHasAnchorError {
			continue
		}

		for _, pat := range highRiskCommentPatterns {
			if pat.MatchString(norm) {
				errs = append(errs, fmt.Sprintf("%s:%d high-risk cross-module comment must register in docs/invariants/ and carry INVARIANT(§X.Y): %s",
					relPath, blk.startLine, truncateCommentSnippet(norm, 180)))
				break
			}
		}
	}
	return anchoredBlocks, errs
}

func TestInvariantSourceCommentAnchorsGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// 1. Collect all real ### X.Y section IDs from docs/invariants/*.md.
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	shardEntries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	sectionStartRe := regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	validSections := make(map[string]bool)
	for _, entry := range shardEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(shardsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read shard %s: %v", entry.Name(), err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		for _, line := range strings.Split(text, "\n") {
			if m := sectionStartRe.FindStringSubmatch(line); m != nil {
				validSections[m[1]] = true
			}
		}
	}
	if len(validSections) == 0 {
		t.Fatalf("expected non-empty sections in docs/invariants/*.md, got 0")
	}

	// 2. Built-in in-memory positive & negative self-tests for both Go and C-like lexers.
	selfTestCases := []struct {
		name          string
		relPath       string
		src           string
		wantAnchored  int
		wantErr       bool
		wantErrSubstr string
	}{
		{
			name:         "go unanchored high-risk comment blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// Table foo has no index on bar_id\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go anchored high-risk comment allowed",
			relPath:      "virtual/sample.go",
			src:          "package p\n// Table foo has no index on bar_id\n// INVARIANT(§2.8)\nfunc f() {}\n",
			wantAnchored: 1,
			wantErr:      false,
		},
		{
			name:          "go trailing anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\ntype S struct {\n\tFieldA int // safe INVARIANT(§2.6)\n\tFieldB int // Table bar has no index\n}\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:4",
		},
		{
			name:          "go standalone anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\n// INVARIANT(§2.1)\nfunc f() { foo() } // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:3",
		},
		{
			name:          "go trailing anchor does not exempt next line standalone high-risk comment",
			relPath:       "virtual/sample.go",
			src:           "package p\nfunc f() { foo() } // INVARIANT(§2.1)\n// Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.go:3",
		},
		{
			name:         "go bad anchor syntax missing section sign blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(2.8)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go bad anchor chinese comma blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(§2.8，§5.16)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go non-existent section blocked",
			relPath:      "virtual/sample.go",
			src:          "package p\n// INVARIANT(§9.99)\nfunc f() {}\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "go string literals never misparsed as comments",
			relPath:      "virtual/sample.go",
			src:          "package p\nconst a = \"https://example.com // has no index\"\nconst b = `https://example.com // strict lock order`\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:         "ts unanchored high-risk comment blocked",
			relPath:      "virtual/sample.ts",
			src:          "// Table foo has no index on bar_id\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "ts anchored high-risk comment allowed",
			relPath:      "virtual/sample.ts",
			src:          "// Table foo has no index on bar_id\n// INVARIANT(§2.8)\nexport const x = 1;\n",
			wantAnchored: 1,
			wantErr:      false,
		},
		{
			name:          "ts trailing anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "const fieldA = 1; // safe INVARIANT(§2.6)\nconst fieldB = 2; // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "ts standalone anchor does not exempt next line trailing high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "// INVARIANT(§2.1)\nfoo(); // Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "ts trailing anchor does not exempt next line standalone high-risk comment",
			relPath:       "virtual/sample.ts",
			src:           "foo(); // INVARIANT(§2.1)\n// Table bar has no index\n",
			wantAnchored:  1,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:         "ts bad anchor syntax missing section sign blocked",
			relPath:      "virtual/sample.ts",
			src:          "/* INVARIANT(2.8) */\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "ts non-existent section blocked",
			relPath:      "virtual/sample.ts",
			src:          "// INVARIANT(§9.99)\nexport const x = 1;\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "js strings templates and regexes never misparsed as comments",
			relPath:      "virtual/sample.js",
			src:          "const a = \"https://example.com // has no index\";\nconst b = `https://example.com // strict lock order`;\nconst c = `nested ${foo(`inner // has no index`)} // strict lock order`;\nconst re = /https?:\\/\\/has no index/i;\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:          "tsx self-closing tag trailing high-risk comment blocked",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <Comp prop={x} /> // Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:1",
		},
		{
			name:          "tsx closing tag before template literal does not swallow following high-risk comment",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <div><span>a</span> <a href={`/b/${id}`}>c</a></div>;\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:2",
		},
		{
			name:          "tsx fragment closing tag does not swallow following high-risk comment",
			relPath:       "virtual/sample.tsx",
			src:           "export const C = () => <><span>a</span></> // Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.tsx:1",
		},
		{
			name:          "ts control-flow if paren followed by regex with backtick does not swallow following comment",
			relPath:       "virtual/sample.ts",
			src:           "if (cond) /`/.test(s);\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.ts:2",
		},
		{
			name:          "js control-flow while paren with nested parens followed by regex with backtick",
			relPath:       "virtual/sample.js",
			src:           "while ((a + b) / 2 > 0) /`/.test(s);\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.js:2",
		},
		{
			name:         "kotlin unanchored high-risk comment blocked",
			relPath:      "virtual/Sample.kt",
			src:          "/* Table foo has no index on bar_id */\nval x = 1\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "kotlin raw triple-quoted and interpolated strings never misparsed",
			relPath:      "virtual/Sample.kt",
			src:          "val a = \"\"\"https://example.com // has no index\"\"\"\nval b = \"prefix ${m[\"k // strict lock order\"]} // has no index\"\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:         "cpp unanchored high-risk comment blocked",
			relPath:      "virtual/sample.cpp",
			src:          "// Table foo has no index on bar_id\nint f() { return 0; }\n",
			wantAnchored: 0,
			wantErr:      true,
		},
		{
			name:         "cpp raw strings with encoding prefixes and digit separators never misparsed",
			relPath:      "virtual/sample.cpp",
			src:          "const char* a = \"https://example.com // has no index\";\nconst char* b = R\"(https://example.com // strict lock order)\";\nconst char* c = u8R\"(// Table foo has no index)\";\nconst char16_t* d = uR\"delim(// Table foo has no index)delim\";\nconst char32_t* e = UR\"(// strict lock order)\";\nconst wchar_t* f = LR\"(// has no index)\";\nint n = 1'000;\n",
			wantAnchored: 0,
			wantErr:      false,
		},
		{
			name:          "cpp u8R raw string followed by real high-risk comment still blocked",
			relPath:       "virtual/sample.cpp",
			src:           "const char* s = u8R\"(// Table foo has no index)\";\n// Table foo has no index\n",
			wantAnchored:  0,
			wantErr:       true,
			wantErrSubstr: "virtual/sample.cpp:2",
		},
	}
	for _, tc := range selfTestCases {
		gotAnchored, gotErrs := validateSourceCommentAnchors(tc.relPath, []byte(tc.src), validSections)
		if tc.wantErr && len(gotErrs) == 0 {
			t.Fatalf("self-test %q: expected error, got none (anchored=%d)", tc.name, gotAnchored)
		}
		if !tc.wantErr && len(gotErrs) > 0 {
			t.Fatalf("self-test %q: unexpected errors: %v", tc.name, gotErrs)
		}
		if tc.wantErrSubstr != "" {
			matched := false
			for _, msg := range gotErrs {
				if strings.Contains(msg, tc.wantErrSubstr) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("self-test %q: expected error containing %q, got %v", tc.name, tc.wantErrSubstr, gotErrs)
			}
		}
		if gotAnchored != tc.wantAnchored {
			t.Fatalf("self-test %q: anchored=%d, want %d (errs=%v)", tc.name, gotAnchored, tc.wantAnchored, gotErrs)
		}
	}

	// 3. Scan production source tree across Go, TS/TSX/JS, Kotlin/Java, and C/C++.
	//    Pass seals NEVER exempt files from high-risk comment detection (preventing re-seal
	//    laundering); they only enforce mutual exclusion against INVARIANT(§X.Y) anchors.
	passSealResult := verifyPassSeals(repoRoot)
	totalAnchored := 0
	scannedFiles := 0
	passSealedFiles := 0
	for _, rootRel := range invariantAnchorScanRoots {
		absRoot := filepath.Join(repoRoot, filepath.FromSlash(rootRel))
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			t.Fatalf("required scan root %s does not exist", rootRel)
		}
		err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			wrapped := "/" + relSlash + "/"
			for _, seg := range invariantAnchorSkipPathSegments {
				if strings.Contains(wrapped, seg) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() {
				return nil
			}
			if !isInvariantAnchorProductionFile(relSlash) {
				return nil
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scannedFiles++
			isPassSealed := isCoveredByVerifiedPassSeal(relSlash, passSealResult.ValidSeals)
			if isPassSealed {
				passSealedFiles++
			}
			anchored, errs := validateSourceCommentAnchorsWithOptions(relSlash, raw, validSections, isPassSealed)
			totalAnchored += anchored
			for _, msg := range errs {
				t.Error(msg)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", rootRel, err)
		}
	}

	t.Logf("TestInvariantSourceCommentAnchorsGate: scanned %d production files (%d pass-sealed), verified %d valid INVARIANT(§X.Y) comment blocks",
		scannedFiles, passSealedFiles, totalAnchored)
	if totalAnchored < 80 {
		t.Fatalf("expected >= 80 valid INVARIANT(§X.Y) anchored comment blocks across production sources, got %d", totalAnchored)
	}
}

type invariantSectionRecord struct {
	Shard    string
	NormBody string
}

var (
	reManualSectionStart = regexp.MustCompile(`^###\s+(\d+\.\d+)\s+`)
	reManualAnyH2OrH3    = regexp.MustCompile(`^###?\s+`)
)

func normalizeInvariantSectionBody(raw string) string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func parseInvariantManualSections(shardFiles map[string]string) map[string]invariantSectionRecord {
	shards := make([]string, 0, len(shardFiles))
	for name := range shardFiles {
		shards = append(shards, name)
	}
	sort.Strings(shards)

	sections := make(map[string]invariantSectionRecord)
	for _, name := range shards {
		text := strings.ReplaceAll(shardFiles[name], "\r\n", "\n")
		lines := strings.Split(text, "\n")
		for i := 0; i < len(lines); {
			m := reManualSectionStart.FindStringSubmatch(lines[i])
			if m == nil {
				i++
				continue
			}
			secID := m[1]
			j := i + 1
			for j < len(lines) && !reManualAnyH2OrH3.MatchString(lines[j]) {
				j++
			}
			sections[secID] = invariantSectionRecord{
				Shard:    name,
				NormBody: normalizeInvariantSectionBody(strings.Join(lines[i:j], "\n")),
			}
			i = j
		}
	}
	return sections
}

type diffAnchorSourceChange struct {
	OldPath    string
	Path       string
	OldContent []byte
	NewContent []byte
}

type diffAnchorSyncViolation struct {
	SectionID   string
	Shard       string
	TotalDelta  int
	TriggerInfo []string
}

func evaluateDiffNewAnchorsSyncManual(
	changes []diffAnchorSourceChange,
	baseManualShards map[string]string,
	currManualShards map[string]string,
) ([]string, []diffAnchorSyncViolation) {
	type fileDelta struct {
		path  string
		delta int
	}
	addedBySection := make(map[string][]fileDelta)

	for _, ch := range changes {
		currPath := strings.TrimPrefix(filepath.ToSlash(ch.Path), "./")
		if !isInvariantAnchorProductionFile(currPath) {
			continue
		}
		oldPath := currPath
		if ch.OldPath != "" {
			oldPath = strings.TrimPrefix(filepath.ToSlash(ch.OldPath), "./")
		}
		oldCounts := countSourceInvariantAnchors(oldPath, ch.OldContent)
		newCounts := countSourceInvariantAnchors(currPath, ch.NewContent)
		for secID, newN := range newCounts {
			if delta := newN - oldCounts[secID]; delta > 0 {
				addedBySection[secID] = append(addedBySection[secID], fileDelta{
					path:  currPath,
					delta: delta,
				})
			}
		}
	}

	if len(addedBySection) == 0 {
		return nil, nil
	}

	baseSections := parseInvariantManualSections(baseManualShards)
	currSections := parseInvariantManualSections(currManualShards)

	secIDs := make([]string, 0, len(addedBySection))
	for secID := range addedBySection {
		secIDs = append(secIDs, secID)
	}
	sort.Strings(secIDs)

	var violations []diffAnchorSyncViolation
	for _, secID := range secIDs {
		currRec, okCurr := currSections[secID]
		baseRec, okBase := baseSections[secID]
		if okCurr && (!okBase || currRec.NormBody != baseRec.NormBody) {
			continue
		}
		deltas := addedBySection[secID]
		sort.Slice(deltas, func(i, j int) bool {
			return deltas[i].path < deltas[j].path
		})
		totalDelta := 0
		triggers := make([]string, 0, len(deltas))
		for _, fd := range deltas {
			totalDelta += fd.delta
			triggers = append(triggers, fmt.Sprintf("%s (+%d)", fd.path, fd.delta))
		}
		violations = append(violations, diffAnchorSyncViolation{
			SectionID:   secID,
			Shard:       currRec.Shard,
			TotalDelta:  totalDelta,
			TriggerInfo: triggers,
		})
	}
	return secIDs, violations
}

type gitDiffNameStatusEntry struct {
	Status  string
	OldPath string
	NewPath string
}

func parseGitDiffNameStatusZ(raw []byte) ([]gitDiffNameStatusEntry, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	raw = bytes.TrimSuffix(raw, []byte{0})
	parts := bytes.Split(raw, []byte{0})
	var out []gitDiffNameStatusEntry
	for i := 0; i < len(parts); {
		status := string(parts[i])
		if status == "" {
			i++
			continue
		}
		code := status[0]
		if code == 'R' || code == 'C' {
			if i+2 >= len(parts) {
				return nil, fmt.Errorf("malformed git diff -z rename/copy entry for status %q", status)
			}
			oldPath := string(parts[i+1])
			if code == 'C' {
				oldPath = ""
			}
			out = append(out, gitDiffNameStatusEntry{
				Status:  status,
				OldPath: oldPath,
				NewPath: string(parts[i+2]),
			})
			i += 3
			continue
		}
		if i+1 >= len(parts) {
			return nil, fmt.Errorf("malformed git diff -z entry for status %q", status)
		}
		p := string(parts[i+1])
		oldPath := p
		if code == 'A' {
			oldPath = ""
		}
		out = append(out, gitDiffNameStatusEntry{
			Status:  status,
			OldPath: oldPath,
			NewPath: p,
		})
		i += 2
	}
	return out, nil
}

func candidateDiffBaseRefs(githubBaseRef string) []string {
	seen := make(map[string]bool, 4)
	refs := make([]string, 0, 4)
	add := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	if baseRef := strings.TrimSpace(githubBaseRef); baseRef != "" {
		if strings.HasPrefix(baseRef, "origin/") || strings.HasPrefix(baseRef, "refs/") {
			add(baseRef)
		} else {
			add("origin/" + baseRef)
			add(baseRef)
		}
	}
	add("origin/main")
	add("main")
	return refs
}

func runGitBytes(repoRoot string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-C", repoRoot, "-c", "core.quotePath=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func TestInvariantDiffNewAnchorsSyncManualGateSelfTest(t *testing.T) {
	baseShards := map[string]string{
		"01-shelf-http-and-auth.md":            "# Shard 01\n\n### 3.4 Outbound transport\n- **Contract**: pool transport.\n",
		"02-sqlite-tx-and-multi-db-schemas.md": "# Shard 02\n\n### 2.2 Optional cache writes\n- **Contract**: wrap hot paths.\n\n### 2.6 Scoped refresh\n- **Contract**: lock order.\n\n### 2.8 Multi-DB schemas\n- **Contract**: no unindexed subqueries.\n",
		"03-union-archive-and-watch.md":        "# Shard 03\n\n### 5.1 Zero unpack\n- **Contract**: never unpack on scan.\n",
	}

	// Case 1: Net-new §2.8 (and multi-section §2.2) anchor with manual unchanged (even with CRLF/trailing spaces) -> MUST fail.
	t.Run("case1_net_new_anchor_without_manual_update_blocked", func(t *testing.T) {
		currShards := map[string]string{
			"02-sqlite-tx-and-multi-db-schemas.md": strings.ReplaceAll(baseShards["02-sqlite-tx-and-multi-db-schemas.md"], "\n", "  \r\n") + "\r\n",
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "internal/database/query.go",
				Path:       "internal/database/query.go",
				OldContent: []byte("package database\nfunc f() {}\n"),
				NewContent: []byte("package database\n// Avoid unindexed scan. INVARIANT(§2.2, §2.8)\nfunc f() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 2 || netAdded[0] != "2.2" || netAdded[1] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.2 2.8]", netAdded)
		}
		if len(violations) != 2 {
			t.Fatalf("violations=%+v, want 2 violations for §2.2 and §2.8", violations)
		}
		v := violations[1]
		if v.SectionID != "2.8" || v.Shard != "02-sqlite-tx-and-multi-db-schemas.md" || v.TotalDelta != 1 {
			t.Fatalf("unexpected violation: %+v", v)
		}
		if len(v.TriggerInfo) != 1 || v.TriggerInfo[0] != "internal/database/query.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", v.TriggerInfo)
		}
	})

	// Case 2: Net-new §2.8 anchor with manual §2.8 substantively updated -> MUST pass.
	t.Run("case2_net_new_anchor_with_manual_update_allowed", func(t *testing.T) {
		currShards := map[string]string{
			"02-sqlite-tx-and-multi-db-schemas.md": strings.Replace(
				baseShards["02-sqlite-tx-and-multi-db-schemas.md"],
				"no unindexed subqueries.",
				"no unindexed subqueries; query.go enforces index coverage.",
				1,
			),
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "internal/database/query.go",
				Path:       "internal/database/query.go",
				OldContent: []byte("package database\nfunc f() {}\n"),
				NewContent: []byte("package database\n// Avoid unindexed scan. INVARIANT(§2.8)\nfunc f() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 1 || netAdded[0] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.8]", netAdded)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations when §2.8 manual body updated, got %+v", violations)
		}
	})

	// Case 3: Same-file relocation of existing anchor (count unchanged) or net decrease -> zero false positives.
	t.Run("case3_moved_or_removed_anchor_zero_false_positives", func(t *testing.T) {
		changes := []diffAnchorSourceChange{
			{
				OldPath: "internal/ingest/coordinator.go",
				Path:    "internal/ingest/coordinator.go",
				OldContent: []byte(
					"package ingest\n// Keep lock order. INVARIANT(§2.6)\nfunc a() {}\n" +
						"// Cache hot path 1. INVARIANT(§2.2)\n// Cache hot path 2. INVARIANT(§2.2)\nfunc b() {}\n",
				),
				NewContent: []byte(
					"package ingest\nfunc a() {}\n\n\t// Moved and indented. INVARIANT(§2.6)\n" +
						"// Cache hot path 1. INVARIANT(§2.2)\nfunc b() {}\n",
				),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
		if len(netAdded) != 0 || len(violations) != 0 {
			t.Fatalf("expected netAdded=[] and 0 violations for moved/removed anchors, got netAdded=%v violations=%+v",
				netAdded, violations)
		}
	})

	// Case 4: Added production file adds §3.4 while only unrelated §2.6 is edited -> MUST catch §3.4;
	//         meanwhile string literals containing INVARIANT(§5.1) and *_test.go files -> zero false positives.
	t.Run("case4_unrelated_section_update_and_string_literal_isolation", func(t *testing.T) {
		currShards := map[string]string{
			"01-shelf-http-and-auth.md": baseShards["01-shelf-http-and-auth.md"],
			"02-sqlite-tx-and-multi-db-schemas.md": strings.Replace(
				baseShards["02-sqlite-tx-and-multi-db-schemas.md"],
				"lock order.",
				"lock order updated for unrelated reason.",
				1,
			),
			"03-union-archive-and-watch.md": baseShards["03-union-archive-and-watch.md"],
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    "",
				Path:       "internal/oneonefive/retry.go",
				OldContent: nil,
				NewContent: []byte("package oneonefive\n// Budget guard. INVARIANT(§3.4)\nfunc retry() {}\n"),
			},
			{
				OldPath:    "internal/scanner/manager.go",
				Path:       "internal/scanner/manager.go",
				OldContent: []byte("package scanner\nfunc s() {}\n"),
				NewContent: []byte("package scanner\nconst msg = \"// INVARIANT(§5.1)\"\nconst raw = `INVARIANT(§5.1)`\nfunc s() {}\n"),
			},
			{
				OldPath:    "web/reader/host/KomgaHostBridge.ts",
				Path:       "web/reader/host/KomgaHostBridge.ts",
				OldContent: []byte("export const x = 1;\n"),
				NewContent: []byte("export const a = '// INVARIANT(§5.1)';\nexport const b = `INVARIANT(§5.1)`;\n"),
			},
			{
				OldPath:    "",
				Path:       "internal/scanner/manager_test.go",
				OldContent: nil,
				NewContent: []byte("package scanner\n// Real comment in test file INVARIANT(§5.1)\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, currShards)
		if len(netAdded) != 1 || netAdded[0] != "3.4" {
			t.Fatalf("netAdded=%v, want [3.4] (only §3.4; string literals and *_test.go must be ignored)", netAdded)
		}
		if len(violations) != 1 {
			t.Fatalf("violations=%+v, want exactly 1 violation for §3.4", violations)
		}
		v := violations[0]
		if v.SectionID != "3.4" || v.Shard != "01-shelf-http-and-auth.md" || v.TotalDelta != 1 {
			t.Fatalf("unexpected violation: %+v", v)
		}
		if len(v.TriggerInfo) != 1 || v.TriggerInfo[0] != "internal/oneonefive/retry.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", v.TriggerInfo)
		}
	})

	// Case 5: Copied production file (Cxxx) keeps original file intact, so anchors in the new copy count as net-new (+delta).
	t.Run("case5_copied_file_with_existing_anchor_counted_as_net_new", func(t *testing.T) {
		raw := []byte("C095\x00internal/database/query.go\x00internal/database/query_copy.go\x00")
		entries, err := parseGitDiffNameStatusZ(raw)
		if err != nil {
			t.Fatalf("parseGitDiffNameStatusZ: %v", err)
		}
		if len(entries) != 1 || entries[0].OldPath != "" || entries[0].NewPath != "internal/database/query_copy.go" {
			t.Fatalf("expected C095 copy to clear OldPath, got %+v", entries)
		}
		changes := []diffAnchorSourceChange{
			{
				OldPath:    entries[0].OldPath,
				Path:       entries[0].NewPath,
				OldContent: nil,
				NewContent: []byte("package database\n// Copied unindexed guard. INVARIANT(§2.8)\nfunc copyFn() {}\n"),
			},
		}
		netAdded, violations := evaluateDiffNewAnchorsSyncManual(changes, baseShards, baseShards)
		if len(netAdded) != 1 || netAdded[0] != "2.8" {
			t.Fatalf("netAdded=%v, want [2.8]", netAdded)
		}
		if len(violations) != 1 || violations[0].SectionID != "2.8" || violations[0].TotalDelta != 1 {
			t.Fatalf("expected 1 violation for copied §2.8 anchor, got %+v", violations)
		}
		if len(violations[0].TriggerInfo) != 1 || violations[0].TriggerInfo[0] != "internal/database/query_copy.go (+1)" {
			t.Fatalf("unexpected trigger info: %+v", violations[0].TriggerInfo)
		}
	})

	// Bonus sanity check on NUL-delimited git diff parser for M/A/R/C entries.
	t.Run("parse_git_diff_name_status_z", func(t *testing.T) {
		raw := []byte("M\x00internal/a.go\x00A\x00internal/b.go\x00R100\x00internal/old.go\x00internal/new.go\x00C095\x00internal/src.go\x00internal/dst.go\x00")
		got, err := parseGitDiffNameStatusZ(raw)
		if err != nil {
			t.Fatalf("parseGitDiffNameStatusZ: %v", err)
		}
		if len(got) != 4 {
			t.Fatalf("len=%d, want 4: %+v", len(got), got)
		}
		if got[0].OldPath != "internal/a.go" || got[0].NewPath != "internal/a.go" ||
			got[1].OldPath != "" || got[1].NewPath != "internal/b.go" ||
			got[2].OldPath != "internal/old.go" || got[2].NewPath != "internal/new.go" ||
			got[3].OldPath != "" || got[3].NewPath != "internal/dst.go" {
			t.Fatalf("unexpected parsed diff entries: %+v", got)
		}
	})

	t.Run("candidate_diff_base_refs", func(t *testing.T) {
		if got := strings.Join(candidateDiffBaseRefs(""), ","); got != "origin/main,main" {
			t.Fatalf("empty GITHUB_BASE_REF -> %q, want origin/main,main", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("main"), ","); got != "origin/main,main" {
			t.Fatalf("main GITHUB_BASE_REF -> %q, want origin/main,main", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("release/v4.6"), ","); got != "origin/release/v4.6,release/v4.6,origin/main,main" {
			t.Fatalf("release branch GITHUB_BASE_REF -> %q", got)
		}
		if got := strings.Join(candidateDiffBaseRefs("origin/release/v4.6"), ","); got != "origin/release/v4.6,origin/main,main" {
			t.Fatalf("origin-prefixed GITHUB_BASE_REF -> %q", got)
		}
	})
}

func TestInvariantDiffNewAnchorsSyncManualGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".git")); err != nil {
		t.Skip("no .git directory")
	}

	// 1. Resolve <base> via git merge-base HEAD <ref> (preferring GITHUB_BASE_REF, then origin/main, then main).
	baseRefs := candidateDiffBaseRefs(os.Getenv("GITHUB_BASE_REF"))
	var baseSHA string
	var lastErr error
	for _, ref := range baseRefs {
		out, err := runGitBytes(repoRoot, "merge-base", "HEAD", ref)
		if err == nil {
			baseSHA = strings.TrimSpace(string(out))
			if baseSHA != "" {
				break
			}
		} else {
			lastErr = err
		}
	}
	if baseSHA == "" {
		t.Skipf("cannot resolve git merge-base against %v (shallow clone or detached history): %v", baseRefs, lastErr)
	}

	// 2. Collect all changed production source files from <base> to current working tree
	//    (committed + staged + unstaged + untracked). Use -M (renames) without -C (copies)
	//    so copied files with existing anchors are counted as net-new additions.
	diffOut, err := runGitBytes(repoRoot, "diff", "-z", "--name-status", "-M", "--diff-filter=ACMRT", baseSHA)
	if err != nil {
		t.Fatalf("collect git diff against %s: %v", baseSHA, err)
	}
	diffEntries, err := parseGitDiffNameStatusZ(diffOut)
	if err != nil {
		t.Fatalf("parse git diff output: %v", err)
	}

	untrackedOut, err := runGitBytes(repoRoot, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		t.Fatalf("collect untracked files: %v", err)
	}

	seenNewPaths := make(map[string]bool, len(diffEntries))
	var changes []diffAnchorSourceChange
	addChange := func(oldPath, newPath string) {
		newSlash := strings.TrimPrefix(filepath.ToSlash(newPath), "./")
		if seenNewPaths[newSlash] || !isInvariantAnchorProductionFile(newSlash) {
			return
		}
		seenNewPaths[newSlash] = true

		absNew := filepath.Join(repoRoot, filepath.FromSlash(newSlash))
		fi, err := os.Stat(absNew)
		if err != nil || fi.IsDir() {
			return
		}
		newBytes, err := os.ReadFile(absNew)
		if err != nil {
			t.Fatalf("read changed production file %s: %v", newSlash, err)
		}

		var oldBytes []byte
		oldSlash := strings.TrimPrefix(filepath.ToSlash(oldPath), "./")
		if oldSlash != "" && isInvariantAnchorProductionFile(oldSlash) {
			oldBytes, err = runGitBytes(repoRoot, "show", baseSHA+":"+oldSlash)
			if err != nil {
				t.Fatalf("git show %s:%s: %v", baseSHA, oldSlash, err)
			}
		} else {
			oldSlash = ""
		}

		changes = append(changes, diffAnchorSourceChange{
			OldPath:    oldSlash,
			Path:       newSlash,
			OldContent: oldBytes,
			NewContent: newBytes,
		})
	}

	for _, entry := range diffEntries {
		addChange(entry.OldPath, entry.NewPath)
	}
	if len(untrackedOut) > 0 {
		for _, rawPath := range bytes.Split(bytes.TrimSuffix(untrackedOut, []byte{0}), []byte{0}) {
			if len(rawPath) == 0 {
				continue
			}
			addChange("", string(rawPath))
		}
	}

	// 3. Load docs/invariants/*.md at <base> and in current working tree.
	baseManualShards := make(map[string]string)
	baseTreeOut, err := runGitBytes(repoRoot, "ls-tree", "-z", "--name-only", baseSHA, "--", "docs/invariants/")
	if err != nil {
		t.Fatalf("list docs/invariants at %s: %v", baseSHA, err)
	}
	if len(baseTreeOut) > 0 {
		for _, rawRel := range bytes.Split(bytes.TrimSuffix(baseTreeOut, []byte{0}), []byte{0}) {
			rel := string(rawRel)
			if rel == "" || !strings.HasSuffix(rel, ".md") {
				continue
			}
			content, err := runGitBytes(repoRoot, "show", baseSHA+":"+rel)
			if err != nil {
				t.Fatalf("git show %s:%s: %v", baseSHA, rel, err)
			}
			baseManualShards[filepath.Base(filepath.FromSlash(rel))] = string(content)
		}
	}

	currManualShards := make(map[string]string)
	shardsDir := filepath.Join(repoRoot, "docs", "invariants")
	shardEntries, err := os.ReadDir(shardsDir)
	if err != nil {
		t.Fatalf("read %s: %v", shardsDir, err)
	}
	for _, entry := range shardEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(shardsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read docs/invariants/%s: %v", entry.Name(), err)
		}
		currManualShards[entry.Name()] = string(raw)
	}

	netAddedIDs, violations := evaluateDiffNewAnchorsSyncManual(changes, baseManualShards, currManualShards)
	for _, v := range violations {
		manualTarget := "docs/invariants/" + v.Shard + "#§" + v.SectionID
		if v.Shard == "" {
			manualTarget = "docs/invariants/*.md (missing section §" + v.SectionID + ")"
		}
		t.Errorf("net-new INVARIANT(§%s) anchor(s) (+%d) in [%s] require synchronizing %s against merge-base %s",
			v.SectionID, v.TotalDelta, strings.Join(v.TriggerInfo, ", "), manualTarget, baseSHA[:min(12, len(baseSHA))])
	}
	t.Logf("TestInvariantDiffNewAnchorsSyncManualGate: base=%s changed_prod_files=%d net_added_anchor_sections=%d (%v) violations=%d",
		baseSHA[:min(12, len(baseSHA))], len(changes), len(netAddedIDs), netAddedIDs, len(violations))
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

// ---------------------------------------------------------------------------
// Pass Fingerprint Seals Gate (docs/invariants/seals/*.json)
// ---------------------------------------------------------------------------

const (
	passSealSchemaVersion = 1
	stalePassSealGuidance = "生产代码已变更导致 pass 铅封崩断：若新引入跨层契约请执行 unseal 并挂 // INVARIANT(§X.Y) 入册；若确认仍为自解释无暗坑代码请重跑 seal 刷新铅封"
)

var (
	passSealExcludedDirNames = map[string]bool{
		"node_modules": true,
		"__pycache__":  true,
		"testdata":     true,
		"tests":        true,
		"test":         true,
		"__tests__":    true,
		"androidTest":  true,
		"updatertest":  true,
		"reader_dist":  true,
		"dist":         true,
		"build":        true,
	}
	passSealExcludedTestSuffixesLower = []string{
		"_test.go",
		".test.js",
		".test.jsx",
		".test.cjs",
		".test.mjs",
		".test.ts",
		".test.tsx",
		".spec.js",
		".spec.jsx",
		".spec.cjs",
		".spec.mjs",
		".spec.ts",
		".spec.tsx",
		".e2e.py",
		".e2e.js",
		".e2e.ts",
		"test.kt",
		"tests.kt",
		"test.java",
		"tests.java",
		"_test.cpp",
		"_test.cc",
		"_test.c",
		"_test.py",
		"_test.sh",
		".pyc",
		".pyo",
	}
	perfunctoryReasonWords = map[string]bool{
		"ok":          true,
		"pass":        true,
		"todo":        true,
		"test":        true,
		"none":        true,
		"wip":         true,
		"fixme":       true,
		"n/a":         true,
		"na":          true,
		"skip":        true,
		"ignore":      true,
		"tbd":         true,
		"placeholder": true,
		"lgtm":        true,
		"good":        true,
		"fine":        true,
		"yes":         true,
		"no":          true,
		"temp":        true,
		"tmp":         true,
	}
	rePassSealSHA256          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	rePassSealInvariantAnchor = regexp.MustCompile(`INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)`)
	reReasonTokenSplit        = regexp.MustCompile(`[\s\-_.:,;!?/\\|()\[\]{}'"]+`)
	reWindowsDrivePrefix      = regexp.MustCompile(`^[A-Za-z]:`)
)

type passSealEntry struct {
	FileCount  int    `json:"file_count"`
	Kind       string `json:"kind"`
	ProdSHA256 string `json:"prod_sha256"`
	Reason     string `json:"reason"`
	Shard      string `json:"-"`
}

type passSealShardFile struct {
	SchemaVersion int                      `json:"schema_version"`
	Seals         map[string]passSealEntry `json:"seals"`
}

type passSealVerifyError struct {
	Code    string
	Target  string
	Shard   string
	Message string
}

type passSealVerifyResult struct {
	ShardCount int
	SealCount  int
	ValidSeals map[string]passSealEntry
	Errors     []passSealVerifyError
}

type passSealPathError struct {
	Code    string
	Message string
}

func (e *passSealPathError) Error() string {
	return e.Message
}

func normalizePassSealRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("target path must be a non-empty repo-relative path")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || reWindowsDrivePrefix.MatchString(trimmed) {
		return "", fmt.Errorf("target path must be repo-relative, got %q", raw)
	}
	s := strings.ReplaceAll(trimmed, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimRight(s, "/")
	if s == "" || s == "." {
		return "", fmt.Errorf("target path must be a non-empty repo-relative path")
	}
	if strings.HasPrefix(s, "/") || reWindowsDrivePrefix.MatchString(s) {
		return "", fmt.Errorf("target path must be repo-relative, got %q", raw)
	}
	rawParts := strings.Split(s, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == "" {
			continue
		}
		if p == "." || p == ".." {
			return "", fmt.Errorf("target path must not contain '.' or '..': %q", raw)
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("target path must be non-empty")
	}
	return strings.Join(parts, "/"), nil
}

func passSealHasExcludedDirSegment(relPosix string) bool {
	if relPosix == "" {
		return false
	}
	parts := strings.Split(relPosix, "/")
	for i, seg := range parts {
		if strings.HasPrefix(seg, ".") {
			return true
		}
		if passSealExcludedDirNames[seg] {
			return true
		}
		if i > 0 && parts[i-1] == "src" && (strings.HasPrefix(seg, "test") || strings.HasPrefix(seg, "androidTest")) {
			return true
		}
	}
	return false
}

func passSealIsExcludedTestFilename(base string) bool {
	if strings.HasPrefix(base, ".") {
		return true
	}
	lower := strings.ToLower(base)
	if lower == "conftest.py" {
		return true
	}
	if strings.HasPrefix(lower, "test_") && strings.HasSuffix(lower, ".py") {
		return true
	}
	for _, suf := range passSealExcludedTestSuffixesLower {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func passSealIsProdFileRel(relPosix string) bool {
	if relPosix == "" {
		return false
	}
	idx := strings.LastIndexByte(relPosix, '/')
	base := relPosix
	parent := ""
	if idx >= 0 {
		parent = relPosix[:idx]
		base = relPosix[idx+1:]
	}
	if passSealIsExcludedTestFilename(base) {
		return false
	}
	if parent != "" && passSealHasExcludedDirSegment(parent) {
		return false
	}
	return true
}

func expectedPassSealShardName(targetRel, kind string) (string, error) {
	switch kind {
	case "dir":
		return strings.ReplaceAll(targetRel, "/", "__") + ".json", nil
	case "file":
		idx := strings.LastIndexByte(targetRel, '/')
		if idx < 0 {
			return "_root.json", nil
		}
		parent := targetRel[:idx]
		return strings.ReplaceAll(parent, "/", "__") + ".json", nil
	default:
		return "", fmt.Errorf("invalid seal kind %q", kind)
	}
}

func validateReasonText(reason string, minRunes int) string {
	trimmed := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(trimmed); n < minRunes {
		return fmt.Sprintf("reason must be at least %d characters (got %d)", minRunes, n)
	}
	lower := strings.ToLower(trimmed)
	if perfunctoryReasonWords[lower] {
		return fmt.Sprintf("reason must not be perfunctory placeholder %q", trimmed)
	}
	rawToks := reReasonTokenSplit.Split(lower, -1)
	var toks []string
	for _, tok := range rawToks {
		if tok != "" {
			toks = append(toks, tok)
		}
	}
	if len(toks) == 0 {
		return "reason must contain meaningful text"
	}
	allPerfunctory := true
	for _, tok := range toks {
		if !perfunctoryReasonWords[tok] {
			allPerfunctory = false
			break
		}
	}
	if allPerfunctory {
		return fmt.Sprintf("reason must not consist solely of perfunctory words: %q", trimmed)
	}
	return ""
}

func passSealTargetsOverlap(a, b string) bool {
	if a == b {
		return false
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func resolveRealRepoRoot(repoRoot string) (string, error) {
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	return filepath.Clean(realRoot), nil
}

func pathWithinRealRoot(realRoot, targetPath string) error {
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("resolve abs path %q: %v", targetPath, err)}
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("resolve realpath %q: %v", targetPath, err)}
	}
	rel, err := filepath.Rel(realRoot, filepath.Clean(realPath))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("path %q resolves outside repository root", targetPath)}
	}
	return nil
}

func validatePassSealTargetOnDisk(repoRoot, targetRel string) (string, fs.FileInfo, string, error) {
	realRoot, err := resolveRealRepoRoot(repoRoot)
	if err != nil {
		return "", nil, "", &passSealPathError{Code: "IO_ERROR", Message: fmt.Sprintf("resolve repo root: %v", err)}
	}
	cur := repoRoot
	parts := strings.Split(targetRel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		lfi, lerr := os.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return "", nil, "", &passSealPathError{Code: "MISSING_TARGET", Message: fmt.Sprintf("sealed target %q does not exist", targetRel)}
			}
			return "", nil, "", &passSealPathError{Code: "IO_ERROR", Message: lerr.Error()}
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			relLink := strings.Join(parts[:i+1], "/")
			return "", nil, "", &passSealPathError{
				Code:    "SYMLINK_FORBIDDEN",
				Message: fmt.Sprintf("symlink is forbidden in sealed target path: %q", relLink),
			}
		}
		if i == len(parts)-1 {
			if err := pathWithinRealRoot(realRoot, cur); err != nil {
				return "", nil, "", err
			}
			return cur, lfi, realRoot, nil
		}
	}
	return "", nil, "", &passSealPathError{Code: "INVALID_TARGET", Message: fmt.Sprintf("empty target %q", targetRel)}
}

func collectPassSealProdFilesInDir(repoRoot, dirRel string) ([]string, error) {
	if passSealHasExcludedDirSegment(dirRel) {
		return nil, nil
	}
	absDir, fi, realRoot, err := validatePassSealTargetOnDisk(repoRoot, dirRel)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, nil
	}
	var out []string
	var walk func(curAbs, curRel string) error
	walk = func(curAbs, curRel string) error {
		entries, err := os.ReadDir(curAbs)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			childAbs := filepath.Join(curAbs, entry.Name())
			childRel := curRel + "/" + entry.Name()
			lfi, lerr := os.Lstat(childAbs)
			if lerr != nil {
				return lerr
			}
			if lfi.Mode()&os.ModeSymlink != 0 {
				return &passSealPathError{
					Code:    "SYMLINK_FORBIDDEN",
					Message: fmt.Sprintf("symlink is forbidden inside sealed directory %q: %q", dirRel, childRel),
				}
			}
			if lfi.IsDir() {
				if passSealHasExcludedDirSegment(childRel) {
					continue
				}
				if err := walk(childAbs, childRel); err != nil {
					return err
				}
				continue
			}
			if lfi.Mode().IsRegular() {
				if err := pathWithinRealRoot(realRoot, childAbs); err != nil {
					return err
				}
				if passSealIsProdFileRel(childRel) {
					out = append(out, childRel)
				}
			}
		}
		return nil
	}
	if err := walk(absDir, dirRel); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func computePassSealTargetFingerprint(repoRoot, targetRel, kind string) (string, int, []string, error) {
	absTarget, fi, _, err := validatePassSealTargetOnDisk(repoRoot, targetRel)
	if err != nil {
		return "", 0, nil, err
	}
	switch kind {
	case "file":
		if !fi.Mode().IsRegular() {
			return "", 0, nil, fmt.Errorf("target %q is not a regular file", targetRel)
		}
		if !passSealIsProdFileRel(targetRel) {
			return "", 0, nil, fmt.Errorf("target %q is not a non-test production file", targetRel)
		}
		raw, err := os.ReadFile(absTarget)
		if err != nil {
			return "", 0, nil, err
		}
		norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(norm)
		return hex.EncodeToString(sum[:]), 1, []string{targetRel}, nil
	case "dir":
		if !fi.IsDir() {
			return "", 0, nil, fmt.Errorf("target %q is not a directory", targetRel)
		}
		if passSealHasExcludedDirSegment(targetRel) {
			return "", 0, nil, fmt.Errorf("target directory %q is excluded", targetRel)
		}
		files, err := collectPassSealProdFilesInDir(repoRoot, targetRel)
		if err != nil {
			return "", 0, nil, err
		}
		if len(files) == 0 {
			return "", 0, nil, fmt.Errorf("target directory %q contains zero non-test production files", targetRel)
		}
		prefix := targetRel + "/"
		type relPair struct {
			inDir  string
			inRepo string
		}
		pairs := make([]relPair, 0, len(files))
		for _, relPosix := range files {
			pairs = append(pairs, relPair{
				inDir:  strings.TrimPrefix(relPosix, prefix),
				inRepo: relPosix,
			})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].inDir < pairs[j].inDir })
		h := sha256.New()
		nul := []byte{0}
		sortedRepoFiles := make([]string, 0, len(pairs))
		for _, pair := range pairs {
			raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(pair.inRepo)))
			if err != nil {
				return "", 0, nil, err
			}
			norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
			h.Write([]byte(pair.inDir))
			h.Write(nul)
			h.Write(norm)
			h.Write(nul)
			sortedRepoFiles = append(sortedRepoFiles, pair.inRepo)
		}
		return hex.EncodeToString(h.Sum(nil)), len(pairs), sortedRepoFiles, nil
	default:
		return "", 0, nil, fmt.Errorf("unsupported seal kind %q", kind)
	}
}

func verifyPassSeals(repoRoot string) passSealVerifyResult {
	res := passSealVerifyResult{
		ValidSeals: make(map[string]passSealEntry),
	}
	sealsDir := filepath.Join(repoRoot, "docs", "invariants", "seals")
	entries, err := os.ReadDir(sealsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return res
		}
		res.Errors = append(res.Errors, passSealVerifyError{
			Code:    "IO_ERROR",
			Message: fmt.Sprintf("read %s: %v", sealsDir, err),
		})
		return res
	}

	var shardNames []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			shardNames = append(shardNames, entry.Name())
		}
	}
	sort.Strings(shardNames)
	res.ShardCount = len(shardNames)

	addErr := func(code, target, shard, msg string) {
		res.Errors = append(res.Errors, passSealVerifyError{
			Code:    code,
			Target:  target,
			Shard:   shard,
			Message: msg,
		})
	}

	type loadedEntry struct {
		shard  string
		target string
		entry  passSealEntry
	}
	seenTargets := make(map[string]string)
	var loaded []loadedEntry

	for _, shardName := range shardNames {
		raw, err := os.ReadFile(filepath.Join(sealsDir, shardName))
		if err != nil {
			addErr("IO_ERROR", "", shardName, err.Error())
			continue
		}
		var shard passSealShardFile
		if err := json.Unmarshal(raw, &shard); err != nil {
			addErr("INVALID_SCHEMA", "", shardName, fmt.Sprintf("invalid JSON: %v", err))
			continue
		}
		if shard.SchemaVersion != passSealSchemaVersion {
			addErr("INVALID_SCHEMA", "", shardName, fmt.Sprintf("schema_version must be %d, got %d", passSealSchemaVersion, shard.SchemaVersion))
			continue
		}
		if len(shard.Seals) == 0 {
			addErr("INVALID_SCHEMA", "", shardName, "seals must be a non-empty JSON object")
			continue
		}
		keys := make([]string, 0, len(shard.Seals))
		for k := range shard.Seals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rawTarget := range keys {
			normTarget, err := normalizePassSealRelPath(rawTarget)
			if err != nil {
				addErr("INVALID_SCHEMA", rawTarget, shardName, err.Error())
				continue
			}
			if normTarget != rawTarget {
				addErr("INVALID_SCHEMA", rawTarget, shardName, fmt.Sprintf("target key must be normalized POSIX path %q", normTarget))
				continue
			}
			if prevShard, dup := seenTargets[normTarget]; dup {
				addErr("DUPLICATE_TARGET", normTarget, shardName, fmt.Sprintf("duplicate seal target already defined in %s", prevShard))
				continue
			}
			seenTargets[normTarget] = shardName
			loaded = append(loaded, loadedEntry{
				shard:  shardName,
				target: normTarget,
				entry:  shard.Seals[rawTarget],
			})
		}
	}
	res.SealCount = len(loaded)

	overlapped := make(map[string]bool)
	sortedTargets := make([]string, 0, len(seenTargets))
	for target := range seenTargets {
		sortedTargets = append(sortedTargets, target)
	}
	sort.Strings(sortedTargets)
	for i := 0; i < len(sortedTargets); i++ {
		for j := i + 1; j < len(sortedTargets); j++ {
			if passSealTargetsOverlap(sortedTargets[i], sortedTargets[j]) {
				overlapped[sortedTargets[i]] = true
				overlapped[sortedTargets[j]] = true
				addErr("OVERLAPPING_SEALS", sortedTargets[j], seenTargets[sortedTargets[j]],
					fmt.Sprintf("overlapping seal targets: %q (%s) and %q (%s)",
						sortedTargets[i], seenTargets[sortedTargets[i]], sortedTargets[j], seenTargets[sortedTargets[j]]))
			}
		}
	}

	for _, item := range loaded {
		entryOK := !overlapped[item.target]
		e := item.entry
		if e.Kind != "dir" && e.Kind != "file" {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("kind must be 'dir' or 'file', got %q", e.Kind))
			continue
		}
		wantShard, _ := expectedPassSealShardName(item.target, e.Kind)
		if item.shard != wantShard {
			entryOK = false
			addErr("SHARD_MISMATCH", item.target, item.shard,
				fmt.Sprintf("target %q (%s) must live in shard %q, found in %q", item.target, e.Kind, wantShard, item.shard))
		}
		if rErr := validateReasonText(e.Reason, 8); rErr != "" {
			entryOK = false
			addErr("INVALID_REASON", item.target, item.shard, rErr)
		}
		if !rePassSealSHA256.MatchString(e.ProdSHA256) {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("prod_sha256 must be 64 lowercase hex chars, got %q", e.ProdSHA256))
			continue
		}
		if e.FileCount <= 0 || (e.Kind == "file" && e.FileCount != 1) {
			addErr("INVALID_SCHEMA", item.target, item.shard, fmt.Sprintf("invalid file_count %d for kind %q", e.FileCount, e.Kind))
			continue
		}

		_, fi, _, pathErr := validatePassSealTargetOnDisk(repoRoot, item.target)
		if pathErr != nil {
			if pe, ok := pathErr.(*passSealPathError); ok {
				addErr(pe.Code, item.target, item.shard, pe.Message)
			} else {
				addErr("INVALID_TARGET", item.target, item.shard, pathErr.Error())
			}
			continue
		}
		if e.Kind == "dir" && !fi.IsDir() {
			addErr("KIND_MISMATCH", item.target, item.shard, fmt.Sprintf("sealed target %q declared as dir but is not a directory", item.target))
			continue
		}
		if e.Kind == "file" && fi.IsDir() {
			addErr("KIND_MISMATCH", item.target, item.shard, fmt.Sprintf("sealed target %q declared as file but is a directory", item.target))
			continue
		}

		actualSHA, actualCount, prodFiles, err := computePassSealTargetFingerprint(repoRoot, item.target, e.Kind)
		if err != nil {
			if pe, ok := err.(*passSealPathError); ok {
				addErr(pe.Code, item.target, item.shard, pe.Message)
			} else {
				addErr("NON_PROD_TARGET", item.target, item.shard, err.Error())
			}
			continue
		}

		var anchorHits []string
		for _, relPosix := range prodFiles {
			raw, readErr := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(relPosix)))
			if readErr != nil {
				continue
			}
			if m := rePassSealInvariantAnchor.Find(raw); m != nil {
				anchorHits = append(anchorHits, fmt.Sprintf("%s: %s", relPosix, string(m)))
			}
		}
		if len(anchorHits) > 0 {
			entryOK = false
			addErr("MUTUAL_EXCLUSION", item.target, item.shard,
				fmt.Sprintf("pass 铅封与 INVARIANT(§X.Y) 互斥，请移除铅封或清除锚点: %s", strings.Join(anchorHits, ", ")))
		}

		if actualSHA != e.ProdSHA256 || actualCount != e.FileCount {
			entryOK = false
			addErr("STALE_SEAL", item.target, item.shard,
				fmt.Sprintf("%s (target=%s, recorded=%s[%d], actual=%s[%d])",
					stalePassSealGuidance, item.target, e.ProdSHA256[:12], e.FileCount, actualSHA[:12], actualCount))
			continue
		}

		if entryOK {
			e.Shard = item.shard
			res.ValidSeals[item.target] = e
		}
	}

	return res
}

func isCoveredByVerifiedPassSeal(relSlash string, validSeals map[string]passSealEntry) bool {
	if len(validSeals) == 0 {
		return false
	}
	relSlash = strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	if entry, ok := validSeals[relSlash]; ok && entry.Kind == "file" {
		return true
	}
	for target, entry := range validSeals {
		if entry.Kind == "dir" && strings.HasPrefix(relSlash, target+"/") {
			return true
		}
	}
	return false
}

func TestInvariantPassSealsGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	res := verifyPassSeals(repoRoot)
	for _, e := range res.Errors {
		t.Errorf("pass seal violation [%s] %s (%s): %s", e.Code, e.Shard, e.Target, e.Message)
	}
	if relRoot := filepath.Join("..", ".."); len(verifyPassSeals(relRoot).Errors) != 0 {
		t.Errorf("pass seal verification via relative repoRoot %q failed unexpectedly", relRoot)
	}
	t.Logf("TestInvariantPassSealsGate: verified %d pass seal(s) across %d shard(s) (%d errors)",
		res.SealCount, res.ShardCount, len(res.Errors))
}

func TestInvariantPassSealsGateSelfTest(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	cliPath := filepath.Join(repoRoot, "scripts", "manage-invariant-seals.py")
	if _, err := os.Stat(cliPath); err != nil {
		t.Fatalf("missing %s: %v", cliPath, err)
	}

	writeTmp := func(root, rel string, data []byte) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	runCLI := func(tmpRoot string, args ...string) ([]byte, error) {
		fullArgs := append([]string{cliPath}, args...)
		fullArgs = append(fullArgs, "--repo-root", tmpRoot)
		cmd := exec.Command("python3", fullArgs...)
		return cmd.CombinedOutput()
	}

	tmp := t.TempDir()
	writeTmp(tmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(tmp, "cmd/sample/main.go", []byte("package main\r\nfunc main() {}\r\n"))
	writeTmp(tmp, "cmd/sample/util.go", []byte("package main\n// Table foo has no index\nfunc util() int { return 1 }\n"))
	writeTmp(tmp, "internal/solo/pure.go", []byte("package solo\nconst V = 1\n"))

	// 1. Seal dir + file via Python CLI and verify Go computes 100% byte-identical prod_sha256.
	if out, err := runCLI(tmp, "seal", "cmd/sample", "--reason", "纯离线工具目录，零跨层运行时隐藏假设"); err != nil {
		t.Fatalf("python seal dir failed: %v\n%s", err, string(out))
	}
	if out, err := runCLI(tmp, "seal", "internal/solo/pure.go", "--reason", "单文件纯常量模块，无跨层隐藏假设"); err != nil {
		t.Fatalf("python seal file failed: %v\n%s", err, string(out))
	}

	res := verifyPassSeals(tmp)
	if len(res.Errors) != 0 || res.SealCount != 2 || len(res.ValidSeals) != 2 {
		t.Fatalf("expected 2 valid seals matching Python CLI sha256, got count=%d valid=%d errs=%+v",
			res.SealCount, len(res.ValidSeals), res.Errors)
	}

	// Verify pass seals NEVER exempt unanchored high-risk comments (closing the re-seal laundering loophole),
	// while an injected INVARIANT(§2.8) is still rejected under mutual exclusion.
	validSecs := map[string]bool{"2.8": true}
	if !isCoveredByVerifiedPassSeal("cmd/sample/util.go", res.ValidSeals) {
		t.Fatal("expected cmd/sample/util.go to be covered by verified dir seal cmd/sample")
	}
	utilRaw, _ := os.ReadFile(filepath.Join(tmp, "cmd/sample/util.go"))
	if _, errs := validateSourceCommentAnchorsWithOptions("cmd/sample/util.go", utilRaw, validSecs, true); len(errs) == 0 ||
		!strings.Contains(errs[0], "high-risk cross-module comment") {
		t.Fatalf("expected pass-sealed file with unanchored high-risk comment to STILL be caught (never exempted), got %v", errs)
	}
	if _, errs := validateSourceCommentAnchorsWithOptions("cmd/sample/util.go",
		[]byte("package main\n// INVARIANT(§2.8)\nfunc util() {}\n"), validSecs, true); len(errs) == 0 {
		t.Fatal("expected pass-sealed file containing INVARIANT(§2.8) to be rejected")
	}

	// 2. Adding / modifying test files and LF/CRLF flip must NOT break seal.
	writeTmp(tmp, "cmd/sample/main.go", []byte("package main\nfunc main() {}\n"))
	writeTmp(tmp, "cmd/sample/extra_test.go", []byte("package main\n"))
	writeTmp(tmp, "cmd/sample/unit.test.cjs", []byte("// test\n"))
	writeTmp(tmp, "cmd/sample/test_helper.py", []byte("# test\n"))
	writeTmp(tmp, "cmd/sample/conftest.py", []byte("# test\n"))
	writeTmp(tmp, "cmd/sample/helper_test.cpp", []byte("// test\n"))
	writeTmp(tmp, "cmd/sample/src/testEink/Bar.kt", []byte("// test\n"))
	if resAfterTests := verifyPassSeals(tmp); len(resAfterTests.Errors) != 0 {
		t.Fatalf("adding tests or normalizing CRLF/LF must not break seal, got %+v", resAfterTests.Errors)
	}

	// 3. Modifying 1 byte of production code MUST fail with STALE_SEAL and exact Chinese guidance.
	writeTmp(tmp, "internal/solo/pure.go", []byte("package solo\nconst V = 2\n"))
	resBroken := verifyPassSeals(tmp)
	if len(resBroken.Errors) != 1 || resBroken.Errors[0].Code != "STALE_SEAL" ||
		!strings.Contains(resBroken.Errors[0].Message, stalePassSealGuidance) {
		t.Fatalf("expected single STALE_SEAL with Chinese guidance, got %+v", resBroken.Errors)
	}
	if isCoveredByVerifiedPassSeal("internal/solo/pure.go", resBroken.ValidSeals) {
		t.Fatal("broken seal must NOT remain in ValidSeals")
	}

	// 4. Injecting INVARIANT(§2.9) into sealed dir must trigger MUTUAL_EXCLUSION.
	writeTmp(tmp, "cmd/sample/util.go", []byte("package main\n// INVARIANT(§2.9)\nfunc util() int { return 1 }\n"))
	resMutual := verifyPassSeals(tmp)
	foundMutual := false
	for _, e := range resMutual.Errors {
		if e.Code == "MUTUAL_EXCLUSION" && e.Target == "cmd/sample" {
			foundMutual = true
		}
	}
	if !foundMutual {
		t.Fatalf("expected MUTUAL_EXCLUSION for cmd/sample, got %+v", resMutual.Errors)
	}

	// 5. Canonical Golden SHA-256 Vectors (identical across Python, Go, and Node).
	goldenTmp := t.TempDir()
	writeTmp(goldenTmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(goldenTmp, "a.go", []byte("package p\r\nfunc F() {}\r\n"))
	writeTmp(goldenTmp, "pkg/a.go", []byte("package p\r\n"))
	writeTmp(goldenTmp, "pkg/a_test.go", []byte("ignored"))
	writeTmp(goldenTmp, "pkg/sub/b.ts", []byte("export const x = 1\n"))
	writeTmp(goldenTmp, "pkg/sub/b.spec.tsx", []byte("ignored"))
	writeTmp(goldenTmp, "pkg/src/testEink/Foo.kt", []byte("ignored"))

	gotFileSHA, gotFileCnt, _, err := computePassSealTargetFingerprint(goldenTmp, "a.go", "file")
	if err != nil {
		t.Fatalf("golden file vector failed: %v", err)
	}
	const wantFileSHA = "703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1"
	if gotFileSHA != wantFileSHA || gotFileCnt != 1 {
		t.Fatalf("golden file vector mismatch: got %s[%d], want %s[1]", gotFileSHA, gotFileCnt, wantFileSHA)
	}

	gotDirSHA, gotDirCnt, _, err := computePassSealTargetFingerprint(goldenTmp, "pkg", "dir")
	if err != nil {
		t.Fatalf("golden dir vector failed: %v", err)
	}
	const wantDirSHA = "9b37783cdcd15fd2302bc89dd9c96db2a8e8b5b7ae981d5a2653250b080ae886"
	if gotDirSHA != wantDirSHA || gotDirCnt != 2 {
		t.Fatalf("golden dir vector mismatch: got %s[%d], want %s[2]", gotDirSHA, gotDirCnt, wantDirSHA)
	}

	// 6. Path traversal, absolute path, symlink target, and symlink inside sealed directory MUST fail closed.
	for _, badPath := range []string{"../escape.go", "pkg/../pkg/a.go", "/etc/passwd", `\windows\path.go`} {
		if _, err := normalizePassSealRelPath(badPath); err == nil {
			t.Fatalf("expected normalizePassSealRelPath(%q) to fail", badPath)
		}
	}

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.go")
	if err := os.WriteFile(outsideFile, []byte("package outside\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	symTmp := t.TempDir()
	writeTmp(symTmp, "docs/invariants/seals/.gitkeep", nil)
	writeTmp(symTmp, "pkg/real.go", []byte("package pkg\n"))

	targetSym := filepath.Join(symTmp, "pkg", "link.go")
	if err := os.Symlink(outsideFile, targetSym); err != nil {
		t.Fatalf("symlink target: %v", err)
	}
	writeTmp(symTmp, "docs/invariants/seals/pkg.json", []byte(fmt.Sprintf(`{
  "schema_version": 1,
  "seals": {
    "pkg/link.go": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "符号链接目标越界伪造测试样本"
    }
  }
}
`, wantFileSHA)))
	resSymTarget := verifyPassSeals(symTmp)
	if len(resSymTarget.Errors) == 0 || resSymTarget.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink target, got %+v", resSymTarget.Errors)
	}
	_ = os.Remove(targetSym)
	_ = os.Remove(filepath.Join(symTmp, "docs", "invariants", "seals", "pkg.json"))

	// Symlink inside sealed directory (file symlink + dir symlink).
	if out, err := runCLI(symTmp, "seal", "pkg", "--reason", "目录内符号链接拦截测试样本"); err != nil {
		t.Fatalf("seal pkg: %v\n%s", err, string(out))
	}
	innerFileSym := filepath.Join(symTmp, "pkg", "inner_link.go")
	if err := os.Symlink(filepath.Join(symTmp, "pkg", "real.go"), innerFileSym); err != nil {
		t.Fatalf("symlink inner file: %v", err)
	}
	resInnerFile := verifyPassSeals(symTmp)
	if len(resInnerFile.Errors) == 0 || resInnerFile.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink file inside dir, got %+v", resInnerFile.Errors)
	}
	_ = os.Remove(innerFileSym)

	innerDirSym := filepath.Join(symTmp, "pkg", "sub_link")
	if err := os.Symlink(outsideDir, innerDirSym); err != nil {
		t.Fatalf("symlink inner dir: %v", err)
	}
	resInnerDir := verifyPassSeals(symTmp)
	if len(resInnerDir.Errors) == 0 || resInnerDir.Errors[0].Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("expected SYMLINK_FORBIDDEN for symlink dir inside dir, got %+v", resInnerDir.Errors)
	}
	_ = os.Remove(innerDirSym)

	// Forged shard with ../ and absolute path must be rejected in verifyPassSeals.
	writeTmp(symTmp, "docs/invariants/seals/forged.json", []byte(fmt.Sprintf(`{
  "schema_version": 1,
  "seals": {
    "../outside.go": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "路径穿越伪造铅封测试样本"
    },
    "/etc/passwd": {
      "file_count": 1,
      "kind": "file",
      "prod_sha256": "%s",
      "reason": "绝对路径伪造铅封测试样本"
    }
  }
}
`, wantFileSHA, wantFileSHA)))
	resForged := verifyPassSeals(symTmp)
	schemaErrs := 0
	for _, e := range resForged.Errors {
		if e.Code == "INVALID_SCHEMA" {
			schemaErrs++
		}
	}
	if schemaErrs < 2 {
		t.Fatalf("expected >= 2 INVALID_SCHEMA errors for traversal/abs forged targets, got %+v", resForged.Errors)
	}
}

// ---------------------------------------------------------------------------
// Database Field Salt Ledger Gate (docs/invariants/salt-ledger.json)
// ---------------------------------------------------------------------------

type saltVirtualFile struct {
	RelPath string
	PkgPath string
	Src     []byte
}

type sqlTableSchema struct {
	Name       string
	Columns    map[string]bool
	UniqueCols map[string]bool
}

type dbFieldInfo struct {
	Model          string
	Field          string
	Table          string
	Column         string
	IsPrimaryModel bool
	IsUniqueAnchor bool
}

type dbModelSchema struct {
	Name           string
	Table          string
	IsPrimaryModel bool
	Fields         map[string]*dbFieldInfo
}

type saltFieldObservation struct {
	FieldKey           string
	Model              string
	Field              string
	Table              string
	Column             string
	HashOrVersionSink  bool
	SQLUniqueAnchor    bool
	CrossPackageFanout int
	FanoutPackages     []string
	Sinks              []string
}

type saltLedgerFile struct {
	SchemaVersion int               `json:"schema_version"`
	RedSalts      []saltLedgerEntry `json:"red_salts"`
	Exemptions    []saltExemption   `json:"exemptions"`
}

type saltLedgerEntry struct {
	Field         string   `json:"field"`
	DBColumn      string   `json:"db_column"`
	Indicators    []string `json:"indicators"`
	Sinks         []string `json:"sinks,omitempty"`
	DerivedStores []string `json:"derived_stores,omitempty"`
	MutationRule  string   `json:"mutation_rule"`
}

type saltExemption struct {
	Field        string `json:"field"`
	ExemptReason string `json:"exempt_reason"`
}

type saltScanInput struct {
	DDLFiles           []saltVirtualFile
	DatabaseModelFiles []saltVirtualFile
	CodeFiles          []saltVirtualFile
}

var (
	reSQLCreateTable       = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?\s*\(`)
	reSQLCreateUniqueIndex = regexp.MustCompile(`(?i)\bCREATE\s+UNIQUE\s+INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `\[]?[A-Za-z_][A-Za-z0-9_]*["` + "`" + `\]]?\s+ON\s+["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?\s*\(`)
	reSQLTablePKOrUnique   = regexp.MustCompile(`(?i)^(?:CONSTRAINT\s+\S+\s+)?(PRIMARY\s+KEY|UNIQUE)\s*\(`)
	reSQLNonColConstraint  = regexp.MustCompile(`(?i)^(?:CONSTRAINT\b|FOREIGN\s+KEY\b|CHECK\b)`)
	reSQLInlinePKOrUnique  = regexp.MustCompile(`(?i)\b(?:PRIMARY\s+KEY|UNIQUE)\b`)
	reSQLIdent             = regexp.MustCompile(`^["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)["` + "`" + `\]]?`)
	reSaltSinkName         = regexp.MustCompile(`(?i:Version|CacheKey|Fingerprint|Hash|Signature|Revision|ThumbURL)|(?:^|[a-z0-9_])Sig(?:$|[A-Z0-9_])|ETag|(?:^|_)etag(?:$|_)`)
	reSaltNonCtorPrefix    = regexp.MustCompile(`(?i)^(?:List|Get|Load|Save|Record|Update|Upsert|Delete|Clear|Mark|Migrate|Commit|Verify|Create|Evict|Has|Is|Check|Compare|Match|Print|Set|Ensure|Run|Rollback|Insert|Canonicalize|Wait|Inspect|Read|Write|Apply|Lookup|Scan|Query|Find|Sync|Fetch|Resolve|Prepare|Drop|Rebuild|Parse|Decode|Encode|Validate|Normalize|Strip|Format|Open|Close|Start|Stop|Cancel|Handle|Serve|Patch|Post|Put|Remove|Add|Init|Cached|Detect|Extract|Probe|Visit|Plan|Generate|Render|New[A-Z]*Store|ArchiveIndex|KoboDevice|LibraryMetadata|MetadataSource|SeriesMetadata|BookMetadata|Matches)`)
	reSaltIOOrDBCall       = regexp.MustCompile(`(?i)^(?:Exec|Query|Scan|Get|Open|Read|Load|List|Fetch|Lookup|Stat|Has|Delete|Save|Upsert|Update|Insert|Record|Close|Log|Info|Warn|Error|Debug|Printf|Println|Print|Cached|Detect|Extract|Probe|ArchiveIndex|Check|Download)`)
)

var (
	dbPrimaryStructTableAliases = map[string]string{
		"ReadList":          "readlists",
		"APIKey":            "auth_api_keys",
		"ClientConnection":  "auth_client_connections",
		"AdminUser":         "auth_admin",
		"Account":           "provider_accounts",
		"KoboEntitlement":   "kobo_device_entitlements",
		"KoboDismissedItem": "kobo_device_dismissed_items",
		"ArchiveIndexStats": "zip_indexes",
		"DownloadStats":     "book_download_stats",
	}
	dbSecondaryStructTableAliases = map[string]string{
		"ScrapedMetadata": "series_metadata",
		"KoboSeriesMeta":  "series_metadata",
	}
	dbFieldColumnOverrides = map[string]string{
		"AuthSession.ID":                        "token_hash",
		"ScrapedMetadata.SubjectID":             "bgm_subject_id",
		"ScrapedMetadata.Confidence":            "scrape_confidence",
		"ScrapedMetadata.CoverURL":              "bgm_cover_url",
		"ScrapedMetadata.Score":                 "bgm_score",
		"ScrapedMetadata.Rank":                  "bgm_rank",
		"DownloadStats.Duration":                "duration_ns",
		"ArchiveIndexStats.Duration":            "index_duration_ns",
		"LibrarySchedule.ScanMemberLibraryIDs":  "scan_member_ids_json",
		"LibrarySweepPref.ScanMemberLibraryIDs": "scan_member_ids_json",
	}
	stdHashImportPaths = map[string]bool{
		"crypto/sha256": true,
		"crypto/sha1":   true,
		"crypto/md5":    true,
		"hash/crc32":    true,
		"crypto/hmac":   true,
	}
)

func camelToSnakeASCII(s string) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func extractSQLBalancedParens(sqlText string, openIdx int) (string, int, bool) {
	if openIdx < 0 || openIdx >= len(sqlText) || sqlText[openIdx] != '(' {
		return "", -1, false
	}
	depth := 0
	inSingle := false
	for i := openIdx; i < len(sqlText); i++ {
		ch := sqlText[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(sqlText) && sqlText[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 {
				return sqlText[openIdx+1 : i], i, true
			}
		}
	}
	return "", -1, false
}

func splitTopLevelSQLComma(body string) []string {
	var parts []string
	depth := 0
	inSingle := false
	start := 0
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, body[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, body[start:])
	return parts
}

func stripSQLLineComments(sqlText string) string {
	lines := strings.Split(strings.ReplaceAll(sqlText, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "--"); idx >= 0 {
			lines[i] = line[:idx]
		}
	}
	return strings.Join(lines, "\n")
}

func parseSQLColumnList(rawList string) []string {
	var cols []string
	for _, item := range splitTopLevelSQLComma(rawList) {
		item = strings.TrimSpace(item)
		if m := reSQLIdent.FindStringSubmatch(item); m != nil {
			cols = append(cols, strings.ToLower(m[1]))
		}
	}
	return cols
}

func parseSQLiteDDL(files []saltVirtualFile) (map[string]*sqlTableSchema, error) {
	tables := make(map[string]*sqlTableSchema)
	ensureTable := func(name string) *sqlTableSchema {
		name = strings.ToLower(name)
		t, ok := tables[name]
		if !ok {
			t = &sqlTableSchema{
				Name:       name,
				Columns:    make(map[string]bool),
				UniqueCols: make(map[string]bool),
			}
			tables[name] = t
		}
		return t
	}

	// Track tables already defined by earlier authoritative files (e.g. schema.go before migrations.go).
	definedTables := make(map[string]bool)

	for _, vf := range files {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse DDL %s: %w", vf.RelPath, err)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			// Extract addColumnIfMissingTx(tx, "table", "col", ...) and struct-literal column migration slices
			// like {"metadata_sources", "title_mode", "TEXT ..."}.
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "addColumnIfMissingTx" && len(call.Args) >= 3 {
					tLit, ok1 := call.Args[1].(*ast.BasicLit)
					cLit, ok2 := call.Args[2].(*ast.BasicLit)
					if ok1 && ok2 && tLit.Kind == token.STRING && cLit.Kind == token.STRING {
						if tbl, e1 := strconv.Unquote(tLit.Value); e1 == nil {
							if col, e2 := strconv.Unquote(cLit.Value); e2 == nil {
								ensureTable(tbl).Columns[strings.ToLower(col)] = true
							}
						}
					}
				}
			}
			if cl, ok := n.(*ast.CompositeLit); ok && len(cl.Elts) == 3 {
				l0, ok0 := cl.Elts[0].(*ast.BasicLit)
				l1, ok1 := cl.Elts[1].(*ast.BasicLit)
				l2, ok2 := cl.Elts[2].(*ast.BasicLit)
				if ok0 && ok1 && ok2 && l0.Kind == token.STRING && l1.Kind == token.STRING && l2.Kind == token.STRING {
					if tbl, e0 := strconv.Unquote(l0.Value); e0 == nil {
						if col, e1 := strconv.Unquote(l1.Value); e1 == nil {
							if def, e2 := strconv.Unquote(l2.Value); e2 == nil {
								tblLow := strings.ToLower(tbl)
								colLow := strings.ToLower(col)
								upperDef := strings.ToUpper(def)
								if definedTables[tblLow] && reSQLIdent.MatchString(colLow) &&
									(strings.HasPrefix(upperDef, "TEXT") || strings.HasPrefix(upperDef, "INTEGER") || strings.HasPrefix(upperDef, "REAL")) {
									ensureTable(tblLow).Columns[colLow] = true
								}
							}
						}
					}
				}
			}

			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			sqlText, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			clean := stripSQLLineComments(sqlText)

			// 1. CREATE TABLE ...
			for _, loc := range reSQLCreateTable.FindAllStringSubmatchIndex(clean, -1) {
				tblName := strings.ToLower(clean[loc[2]:loc[3]])
				if strings.HasSuffix(tblName, "_v3") || definedTables[tblName] {
					continue
				}
				openParen := loc[1] - 1
				body, _, ok := extractSQLBalancedParens(clean, openParen)
				if !ok {
					continue
				}
				tbl := ensureTable(tblName)
				definedTables[tblName] = true
				for _, clause := range splitTopLevelSQLComma(body) {
					clause = strings.TrimSpace(clause)
					if clause == "" {
						continue
					}
					if m := reSQLTablePKOrUnique.FindStringSubmatchIndex(clause); m != nil {
						if colBody, _, ok := extractSQLBalancedParens(clause, m[1]-1); ok {
							for _, col := range parseSQLColumnList(colBody) {
								tbl.Columns[col] = true
								tbl.UniqueCols[col] = true
							}
						}
						continue
					}
					if reSQLNonColConstraint.MatchString(clause) {
						continue
					}
					m := reSQLIdent.FindStringSubmatchIndex(clause)
					if m == nil {
						continue
					}
					colName := strings.ToLower(clause[m[2]:m[3]])
					tbl.Columns[colName] = true
					rest := clause[m[1]:]
					if reSQLInlinePKOrUnique.MatchString(rest) {
						tbl.UniqueCols[colName] = true
					}
				}
			}

			// 2. CREATE UNIQUE INDEX ...
			for _, loc := range reSQLCreateUniqueIndex.FindAllStringSubmatchIndex(clean, -1) {
				tblName := strings.ToLower(clean[loc[2]:loc[3]])
				if strings.HasSuffix(tblName, "_v3") {
					continue
				}
				openParen := loc[1] - 1
				colBody, _, ok := extractSQLBalancedParens(clean, openParen)
				if !ok {
					continue
				}
				tbl := ensureTable(tblName)
				for _, col := range parseSQLColumnList(colBody) {
					tbl.Columns[col] = true
					tbl.UniqueCols[col] = true
				}
			}
			return true
		})
	}
	return tables, nil
}

func resolveStructTable(structName string, tables map[string]*sqlTableSchema) (tableName string, isPrimary bool, ok bool) {
	if tbl, exists := dbPrimaryStructTableAliases[structName]; exists {
		if _, has := tables[tbl]; has {
			return tbl, true, true
		}
	}
	if tbl, exists := dbSecondaryStructTableAliases[structName]; exists {
		if _, has := tables[tbl]; has {
			return tbl, false, true
		}
	}
	snake := camelToSnakeASCII(structName)
	candidates := []string{snake, snake + "s", snake + "es"}
	if strings.HasSuffix(snake, "y") {
		candidates = append(candidates, strings.TrimSuffix(snake, "y")+"ies")
	}
	for _, cand := range candidates {
		if _, has := tables[cand]; has {
			return cand, true, true
		}
	}
	compact := strings.ToLower(structName)
	for tbl := range tables {
		tblCompact := strings.ReplaceAll(tbl, "_", "")
		if tblCompact == compact || tblCompact == compact+"s" {
			return tbl, true, true
		}
	}
	return "", false, false
}

func resolveStructFieldColumn(modelName, fieldName, jsonName string, tbl *sqlTableSchema) string {
	if ov, ok := dbFieldColumnOverrides[modelName+"."+fieldName]; ok {
		if tbl.Columns[ov] {
			return ov
		}
	}
	snakeField := camelToSnakeASCII(fieldName)
	snakeJSON := ""
	if jsonName != "" {
		snakeJSON = camelToSnakeASCII(jsonName)
	}
	candidates := []string{snakeField, snakeField + "_json"}
	if snakeJSON != "" {
		candidates = append(candidates, snakeJSON, snakeJSON+"_json")
	}
	for _, cand := range candidates {
		if cand != "" && tbl.Columns[cand] {
			return cand
		}
	}
	compactField := strings.ToLower(fieldName)
	for col := range tbl.Columns {
		if strings.ReplaceAll(col, "_", "") == compactField {
			return col
		}
	}
	return ""
}

func parsePersistedDatabaseModels(files []saltVirtualFile, tables map[string]*sqlTableSchema) (map[string]*dbModelSchema, error) {
	models := make(map[string]*dbModelSchema)
	for _, vf := range files {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse model %s: %w", vf.RelPath, err)
		}
		for _, decl := range fileAST.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name == nil || !ast.IsExported(ts.Name.Name) {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				tableName, isPrimary, matched := resolveStructTable(ts.Name.Name, tables)
				if !matched {
					continue
				}
				tbl := tables[tableName]
				m := &dbModelSchema{
					Name:           ts.Name.Name,
					Table:          tableName,
					IsPrimaryModel: isPrimary,
					Fields:         make(map[string]*dbFieldInfo),
				}
				for _, field := range st.Fields.List {
					jsonName := ""
					if field.Tag != nil {
						if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
							tagVal := reflect.StructTag(unq).Get("json")
							if comma := strings.IndexByte(tagVal, ','); comma >= 0 {
								tagVal = tagVal[:comma]
							}
							if tagVal != "" && tagVal != "-" {
								jsonName = tagVal
							}
						}
					}
					for _, name := range field.Names {
						if !ast.IsExported(name.Name) {
							continue
						}
						col := resolveStructFieldColumn(ts.Name.Name, name.Name, jsonName, tbl)
						m.Fields[name.Name] = &dbFieldInfo{
							Model:          ts.Name.Name,
							Field:          name.Name,
							Table:          tableName,
							Column:         col,
							IsPrimaryModel: isPrimary,
							IsUniqueAnchor: isPrimary && col != "" && tbl.UniqueCols[col],
						}
					}
				}
				models[ts.Name.Name] = m
			}
		}
	}
	return models, nil
}

type saltVarType struct {
	Kind        string // "model", "slice_model", "map_model", "local_struct", "slice_local_struct", "map_local_struct", "store"
	Model       string
	LocalStruct string
}

type saltFileImports struct {
	isDBPkg     bool
	dbAliases   map[string]bool
	dotDB       bool
	hashAliases map[string]string // alias -> importPath
	filepathAls map[string]bool
	pkgAliases  map[string]string // alias -> repo-relative pkgPath (e.g. "internal/archive")
}

func inspectSaltFileImports(file *ast.File, pkgPath string) saltFileImports {
	info := saltFileImports{
		isDBPkg:     pkgPath == "internal/database",
		dbAliases:   make(map[string]bool),
		hashAliases: make(map[string]string),
		filepathAls: make(map[string]bool),
		pkgAliases:  make(map[string]string),
	}
	for _, imp := range file.Imports {
		unq, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		} else {
			if idx := strings.LastIndexByte(unq, '/'); idx >= 0 {
				alias = unq[idx+1:]
			} else {
				alias = unq
			}
		}
		if alias == "_" {
			continue
		}
		if unq == "github.com/xJogger/fake-komga-115/internal/database" || strings.HasSuffix(unq, "/internal/database") {
			if alias == "." {
				info.dotDB = true
			} else {
				info.dbAliases[alias] = true
			}
		}
		if stdHashImportPaths[unq] {
			info.hashAliases[alias] = unq
		}
		if unq == "path/filepath" {
			info.filepathAls[alias] = true
		}
		const modPrefix = "github.com/xJogger/fake-komga-115/"
		if strings.HasPrefix(unq, modPrefix) {
			info.pkgAliases[alias] = strings.TrimPrefix(unq, modPrefix)
		}
	}
	return info
}

func resolveSaltASTType(expr ast.Expr, imp saltFileImports, models map[string]*dbModelSchema, localStructs map[string]bool) (saltVarType, bool) {
	if expr == nil {
		return saltVarType{}, false
	}
	switch t := expr.(type) {
	case *ast.StarExpr:
		return resolveSaltASTType(t.X, imp, models, localStructs)
	case *ast.ArrayType:
		elem, ok := resolveSaltASTType(t.Elt, imp, models, localStructs)
		if !ok {
			return saltVarType{}, false
		}
		switch elem.Kind {
		case "model":
			return saltVarType{Kind: "slice_model", Model: elem.Model}, true
		case "local_struct":
			return saltVarType{Kind: "slice_local_struct", LocalStruct: elem.LocalStruct}, true
		}
		return saltVarType{}, false
	case *ast.MapType:
		val, ok := resolveSaltASTType(t.Value, imp, models, localStructs)
		if !ok {
			return saltVarType{}, false
		}
		switch val.Kind {
		case "model":
			return saltVarType{Kind: "map_model", Model: val.Model}, true
		case "local_struct":
			return saltVarType{Kind: "map_local_struct", LocalStruct: val.LocalStruct}, true
		}
		return saltVarType{}, false
	case *ast.SelectorExpr:
		pkgIdent, ok := t.X.(*ast.Ident)
		if !ok {
			return saltVarType{}, false
		}
		if imp.dbAliases[pkgIdent.Name] {
			if t.Sel.Name == "Store" {
				return saltVarType{Kind: "store"}, true
			}
			if _, ok := models[t.Sel.Name]; ok {
				return saltVarType{Kind: "model", Model: t.Sel.Name}, true
			}
		}
		return saltVarType{}, false
	case *ast.Ident:
		if imp.isDBPkg || imp.dotDB {
			if t.Name == "Store" {
				return saltVarType{Kind: "store"}, true
			}
			if _, ok := models[t.Name]; ok {
				return saltVarType{Kind: "model", Model: t.Name}, true
			}
		}
		if localStructs[t.Name] {
			return saltVarType{Kind: "local_struct", LocalStruct: t.Name}, true
		}
		return saltVarType{}, false
	}
	return saltVarType{}, false
}

func isSaltConstructorName(name string) bool {
	if !reSaltSinkName.MatchString(name) {
		return false
	}
	return !reSaltNonCtorPrefix.MatchString(name)
}

func scanDatabaseFieldSalts(input saltScanInput) (map[string]*saltFieldObservation, error) {
	tables, err := parseSQLiteDDL(input.DDLFiles)
	if err != nil {
		return nil, err
	}
	models, err := parsePersistedDatabaseModels(input.DatabaseModelFiles, tables)
	if err != nil {
		return nil, err
	}

	observations := make(map[string]*saltFieldObservation)
	fanoutSet := make(map[string]map[string]bool)
	sinkSet := make(map[string]map[string]bool)

	for _, m := range models {
		for _, f := range m.Fields {
			key := m.Name + "." + f.Field
			observations[key] = &saltFieldObservation{
				FieldKey:        key,
				Model:           m.Name,
				Field:           f.Field,
				Table:           f.Table,
				Column:          f.Column,
				SQLUniqueAnchor: f.IsUniqueAnchor,
			}
			fanoutSet[key] = make(map[string]bool)
			sinkSet[key] = make(map[string]bool)
		}
	}

	type parsedCodeFile struct {
		vf  saltVirtualFile
		ast *ast.File
		imp saltFileImports
	}
	pkgFiles := make(map[string][]*parsedCodeFile)
	pkgLocalStructs := make(map[string]map[string]bool)

	for _, vf := range input.CodeFiles {
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, vf.RelPath, vf.Src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse code %s: %w", vf.RelPath, err)
		}
		pf := &parsedCodeFile{
			vf:  vf,
			ast: fileAST,
			imp: inspectSaltFileImports(fileAST, vf.PkgPath),
		}
		pkgFiles[vf.PkgPath] = append(pkgFiles[vf.PkgPath], pf)
		if pkgLocalStructs[vf.PkgPath] == nil {
			pkgLocalStructs[vf.PkgPath] = make(map[string]bool)
		}
		for _, decl := range fileAST.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name != nil {
						if _, isSt := ts.Type.(*ast.StructType); isSt {
							pkgLocalStructs[vf.PkgPath][ts.Name.Name] = true
						}
					}
				}
			}
		}
	}

	// Pass 1: collect local struct field types and function/method return types per package.
	pkgStructFields := make(map[string]map[string]map[string]saltVarType)
	pkgFuncReturns := make(map[string]map[string][]saltVarType)
	storeMethodReturns := make(map[string][]saltVarType)

	for pkgPath, files := range pkgFiles {
		pkgStructFields[pkgPath] = make(map[string]map[string]saltVarType)
		pkgFuncReturns[pkgPath] = make(map[string][]saltVarType)
		localStructs := pkgLocalStructs[pkgPath]
		for _, pf := range files {
			for _, decl := range pf.ast.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					if d.Tok != token.TYPE {
						continue
					}
					for _, spec := range d.Specs {
						ts, ok := spec.(*ast.TypeSpec)
						if !ok || ts.Name == nil {
							continue
						}
						st, ok := ts.Type.(*ast.StructType)
						if !ok || st.Fields == nil {
							continue
						}
						fm := make(map[string]saltVarType)
						for _, field := range st.Fields.List {
							vt, ok := resolveSaltASTType(field.Type, pf.imp, models, localStructs)
							if !ok {
								continue
							}
							for _, name := range field.Names {
								fm[name.Name] = vt
							}
						}
						if len(fm) > 0 {
							pkgStructFields[pkgPath][ts.Name.Name] = fm
						}
					}
				case *ast.FuncDecl:
					if d.Name == nil || d.Type == nil || d.Type.Results == nil {
						continue
					}
					var rets []saltVarType
					for _, res := range d.Type.Results.List {
						vt, _ := resolveSaltASTType(res.Type, pf.imp, models, localStructs)
						count := len(res.Names)
						if count == 0 {
							count = 1
						}
						for i := 0; i < count; i++ {
							rets = append(rets, vt)
						}
					}
					if d.Recv == nil || len(d.Recv.List) == 0 {
						pkgFuncReturns[pkgPath]["func:"+d.Name.Name] = rets
					} else {
						rt := unwrapASTTypeName(d.Recv.List[0].Type)
						if rt != "" {
							pkgFuncReturns[pkgPath]["method:"+rt+"."+d.Name.Name] = rets
							if pkgPath == "internal/database" && rt == "Store" {
								storeMethodReturns[d.Name.Name] = rets
							}
						}
					}
				}
			}
		}
	}

	// Pass 1b: compute 1~2-hop inter-procedural return-taint summaries for pure helper/constructor functions
	// (e.g. archive.BookVersion(book) -> {Book.FileID, Book.Name, Book.Size, Book.SHA1, Book.FileModifiedAt},
	// kobo.comicTitle(book) -> {Book.Name}, kobo.ComicDownloadFormat(book) -> {Book.Name, Book.EPUBLayout},
	// kobo.ProfileHash(d) -> {KoboDevice.*}).
	funcReturnTaints := make(map[string]map[string]map[string]bool) // pkg -> funcKey -> set of Model.Field
	buildFuncTypeEnv := func(pkgPath string, imp saltFileImports, fn *ast.FuncDecl) map[string]saltVarType {
		localStructs := pkgLocalStructs[pkgPath]
		varTypes := make(map[string]saltVarType)
		regFields := func(fl *ast.FieldList) {
			if fl == nil {
				return
			}
			for _, f := range fl.List {
				vt, ok := resolveSaltASTType(f.Type, imp, models, localStructs)
				if !ok {
					continue
				}
				for _, name := range f.Names {
					varTypes[name.Name] = vt
				}
			}
		}
		regFields(fn.Recv)
		if fn.Type != nil {
			regFields(fn.Type.Params)
			regFields(fn.Type.Results)
		}
		resolveExprVT := func(expr ast.Expr) (saltVarType, bool) {
			if expr == nil {
				return saltVarType{}, false
			}
			switch e := expr.(type) {
			case *ast.Ident:
				vt, ok := varTypes[e.Name]
				return vt, ok
			case *ast.UnaryExpr:
				if e.Op == token.AND {
					if cl, ok := e.X.(*ast.CompositeLit); ok {
						return resolveSaltASTType(cl.Type, imp, models, localStructs)
					}
				}
			case *ast.CompositeLit:
				return resolveSaltASTType(e.Type, imp, models, localStructs)
			case *ast.TypeAssertExpr:
				return resolveSaltASTType(e.Type, imp, models, localStructs)
			case *ast.IndexExpr:
				if xv, ok := varTypes[identName(e.X)]; ok {
					switch xv.Kind {
					case "slice_model", "map_model":
						return saltVarType{Kind: "model", Model: xv.Model}, true
					case "slice_local_struct", "map_local_struct":
						return saltVarType{Kind: "local_struct", LocalStruct: xv.LocalStruct}, true
					}
				}
			case *ast.SelectorExpr:
				if xid, ok := e.X.(*ast.Ident); ok {
					if xv, ok := varTypes[xid.Name]; ok && xv.Kind == "local_struct" {
						if fm := pkgStructFields[pkgPath][xv.LocalStruct]; fm != nil {
							if fvt, ok := fm[e.Sel.Name]; ok {
								return fvt, true
							}
						}
					}
				}
			case *ast.CallExpr:
				rets := resolveCallReturns(e, pkgPath, imp, varTypes, pkgFuncReturns, storeMethodReturns)
				if len(rets) > 0 && rets[0].Kind != "" {
					return rets[0], true
				}
			}
			return saltVarType{}, false
		}

		if fn.Body == nil {
			return varTypes
		}
		for round := 0; round < 2; round++ {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.ValueSpec:
					if vt, ok := resolveSaltASTType(stmt.Type, imp, models, localStructs); ok {
						for _, name := range stmt.Names {
							if name.Name != "_" {
								varTypes[name.Name] = vt
							}
						}
					} else {
						for i, name := range stmt.Names {
							if name.Name == "_" || i >= len(stmt.Values) {
								continue
							}
							if vt, ok := resolveExprVT(stmt.Values[i]); ok {
								varTypes[name.Name] = vt
							}
						}
					}
				case *ast.AssignStmt:
					if len(stmt.Rhs) == 1 && len(stmt.Lhs) >= 1 {
						if call, ok := stmt.Rhs[0].(*ast.CallExpr); ok {
							rets := resolveCallReturns(call, pkgPath, imp, varTypes, pkgFuncReturns, storeMethodReturns)
							for i, lhs := range stmt.Lhs {
								if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && i < len(rets) && rets[i].Kind != "" {
									varTypes[id.Name] = rets[i]
								}
							}
							return true
						}
					}
					for i, lhs := range stmt.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || id.Name == "_" || i >= len(stmt.Rhs) {
							continue
						}
						if vt, ok := resolveExprVT(stmt.Rhs[i]); ok {
							varTypes[id.Name] = vt
						}
					}
				case *ast.RangeStmt:
					var vt saltVarType
					var ok bool
					if id, isID := stmt.X.(*ast.Ident); isID {
						vt, ok = varTypes[id.Name]
					} else {
						vt, ok = resolveExprVT(stmt.X)
					}
					if ok && stmt.Value != nil {
						if vid, ok := stmt.Value.(*ast.Ident); ok && vid.Name != "_" {
							switch vt.Kind {
							case "slice_model", "map_model":
								varTypes[vid.Name] = saltVarType{Kind: "model", Model: vt.Model}
							case "slice_local_struct", "map_local_struct":
								varTypes[vid.Name] = saltVarType{Kind: "local_struct", LocalStruct: vt.LocalStruct}
							}
						}
					}
				case *ast.FuncLit:
					if stmt.Type != nil {
						regFields(stmt.Type.Params)
						regFields(stmt.Type.Results)
					}
				}
				return true
			})
		}
		return varTypes
	}

	resolveModelOfExpr := func(expr ast.Expr, pkgPath string, varTypes map[string]saltVarType) string {
		switch e := expr.(type) {
		case *ast.Ident:
			if vt, ok := varTypes[e.Name]; ok && vt.Kind == "model" {
				return vt.Model
			}
		case *ast.SelectorExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "local_struct" {
					if fm := pkgStructFields[pkgPath][vt.LocalStruct]; fm != nil {
						if fvt, ok := fm[e.Sel.Name]; ok && fvt.Kind == "model" {
							return fvt.Model
						}
					}
				}
			}
		case *ast.IndexExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && (vt.Kind == "slice_model" || vt.Kind == "map_model") {
					return vt.Model
				}
			}
		case *ast.StarExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "model" {
					return vt.Model
				}
			}
		}
		return ""
	}

	isIgnoredTaintVar := func(name string) bool {
		if name == "" || name == "_" || name == "err" || name == "ok" || name == "ctx" {
			return true
		}
		return strings.HasSuffix(name, "Err") || strings.HasSuffix(name, "Error")
	}

	isSameNameVerbatimFieldCopy := func(targetName string, taints map[string]bool) bool {
		if len(taints) != 1 {
			return false
		}
		normTarget := strings.ToLower(strings.ReplaceAll(targetName, "_", ""))
		for fk := range taints {
			parts := strings.SplitN(fk, ".", 2)
			if len(parts) == 2 && strings.ToLower(strings.ReplaceAll(parts[1], "_", "")) == normTarget {
				return true
			}
		}
		return false
	}

	collectExprTaints := func(
		expr ast.Expr,
		pkgPath string,
		imp saltFileImports,
		varTypes map[string]saltVarType,
		varTaints map[string]map[string]bool,
	) map[string]bool {
		out := make(map[string]bool)
		if expr == nil {
			return out
		}
		addAll := func(src map[string]bool) {
			for k := range src {
				out[k] = true
			}
		}
		var walk func(node ast.Node)
		walk = func(node ast.Node) {
			if node == nil {
				return
			}
			switch cur := node.(type) {
			case *ast.SelectorExpr:
				if modelName := resolveModelOfExpr(cur.X, pkgPath, varTypes); modelName != "" {
					if m := models[modelName]; m != nil {
						if _, ok := m.Fields[cur.Sel.Name]; ok {
							out[modelName+"."+cur.Sel.Name] = true
							return
						}
					}
				}
				walk(cur.X)
			case *ast.Ident:
				if t := varTaints[cur.Name]; len(t) > 0 {
					addAll(t)
				}
			case *ast.IndexExpr:
				// Only inspect the container expression, not the lookup key (e.g. seriesMeta[b.SeriesID]).
				walk(cur.X)
			case *ast.CallExpr:
				calleeName := ""
				switch fun := cur.Fun.(type) {
				case *ast.Ident:
					calleeName = fun.Name
					if summary := funcReturnTaints[pkgPath]["func:"+fun.Name]; len(summary) > 0 {
						addAll(summary)
					}
				case *ast.SelectorExpr:
					calleeName = fun.Sel.Name
					if xid, ok := fun.X.(*ast.Ident); ok {
						if targetPkg, ok := imp.pkgAliases[xid.Name]; ok {
							if summary := funcReturnTaints[targetPkg]["func:"+fun.Sel.Name]; len(summary) > 0 {
								addAll(summary)
							}
						}
						if vt, ok := varTypes[xid.Name]; ok && vt.Kind == "local_struct" {
							if summary := funcReturnTaints[pkgPath]["method:"+vt.LocalStruct+"."+fun.Sel.Name]; len(summary) > 0 {
								addAll(summary)
							}
						}
					}
					// Skip DB/IO/cache lookup calls (their return bytes/errors are not direct field derivations).
					if reSaltIOOrDBCall.MatchString(calleeName) {
						return
					}
					if _, isStoreMethod := storeMethodReturns[calleeName]; isStoreMethod {
						return
					}
					walk(fun.X)
				}
				if reSaltIOOrDBCall.MatchString(calleeName) {
					return
				}
				for _, arg := range cur.Args {
					walk(arg)
				}
			default:
				ast.Inspect(cur, func(child ast.Node) bool {
					if child == nil || child == cur {
						return true
					}
					walk(child)
					return false
				})
			}
		}
		walk(expr)
		return out
	}

	propagateLocalTaints := func(
		body *ast.BlockStmt,
		pkgPath string,
		imp saltFileImports,
		varTypes map[string]saltVarType,
	) map[string]map[string]bool {
		varTaints := make(map[string]map[string]bool)
		addTaint := func(name string, src map[string]bool) {
			if isIgnoredTaintVar(name) || len(src) == 0 {
				return
			}
			// Never smear field taints onto a persisted model struct variable itself.
			if vt, ok := varTypes[name]; ok && vt.Kind == "model" {
				return
			}
			if varTaints[name] == nil {
				varTaints[name] = make(map[string]bool)
			}
			for k := range src {
				varTaints[name][k] = true
			}
		}
		if body == nil {
			return varTaints
		}
		for round := 0; round < 3; round++ {
			ast.Inspect(body, func(n ast.Node) bool {
				switch stmt := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range stmt.Lhs {
						var rhs ast.Expr
						if len(stmt.Rhs) == len(stmt.Lhs) {
							rhs = stmt.Rhs[i]
						} else if len(stmt.Rhs) == 1 && i == 0 {
							rhs = stmt.Rhs[0]
						}
						if rhs == nil {
							continue
						}
						taints := collectExprTaints(rhs, pkgPath, imp, varTypes, varTaints)
						switch l := lhs.(type) {
						case *ast.Ident:
							addTaint(l.Name, taints)
						case *ast.SelectorExpr:
							if xid, ok := l.X.(*ast.Ident); ok {
								addTaint(xid.Name, taints)
							}
						case *ast.IndexExpr:
							if xid, ok := l.X.(*ast.Ident); ok {
								addTaint(xid.Name, taints)
							}
						}
					}
				case *ast.ValueSpec:
					for i, name := range stmt.Names {
						if i < len(stmt.Values) {
							addTaint(name.Name, collectExprTaints(stmt.Values[i], pkgPath, imp, varTypes, varTaints))
						}
					}
				}
				return true
			})
		}
		return varTaints
	}

	// Build 2-round return-taint summaries across packages for pure value-derivation helpers
	// (e.g. BookVersion -> bookVersion, ProfileHash, comicTitle, ComicDownloadFormat, uploadContentRevision).
	for round := 0; round < 2; round++ {
		for pkgPath, files := range pkgFiles {
			if funcReturnTaints[pkgPath] == nil {
				funcReturnTaints[pkgPath] = make(map[string]map[string]bool)
			}
			for _, pf := range files {
				for _, decl := range pf.ast.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name == nil || fn.Body == nil || fn.Type == nil || fn.Type.Results == nil {
						continue
					}
					if reSaltNonCtorPrefix.MatchString(fn.Name.Name) || reSaltIOOrDBCall.MatchString(fn.Name.Name) {
						continue
					}
					// Skip functions returning persisted models or errors (not pure value derivations).
					returnsScalarOrKey := true
					for _, res := range fn.Type.Results.List {
						if id, ok := res.Type.(*ast.Ident); ok && id.Name == "error" {
							returnsScalarOrKey = false
							break
						}
						if vt, ok := resolveSaltASTType(res.Type, pf.imp, models, pkgLocalStructs[pkgPath]); ok && (vt.Kind == "model" || vt.Kind == "slice_model" || vt.Kind == "map_model") {
							returnsScalarOrKey = false
							break
						}
					}
					if !returnsScalarOrKey {
						continue
					}
					// Only summarize functions that take at least one persisted database model param.
					hasModelParam := false
					if fn.Type.Params != nil {
						for _, p := range fn.Type.Params.List {
							if vt, ok := resolveSaltASTType(p.Type, pf.imp, models, pkgLocalStructs[pkgPath]); ok && vt.Kind == "model" {
								hasModelParam = true
								break
							}
						}
					}
					if !hasModelParam {
						continue
					}
					varTypes := buildFuncTypeEnv(pkgPath, pf.imp, fn)
					varTaints := propagateLocalTaints(fn.Body, pkgPath, pf.imp, varTypes)
					key := "func:" + fn.Name.Name
					if fn.Recv != nil && len(fn.Recv.List) > 0 {
						if rt := unwrapASTTypeName(fn.Recv.List[0].Type); rt != "" {
							key = "method:" + rt + "." + fn.Name.Name
						}
					}
					retSet := funcReturnTaints[pkgPath][key]
					if retSet == nil {
						retSet = make(map[string]bool)
					}
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						ret, ok := n.(*ast.ReturnStmt)
						if !ok {
							return true
						}
						for _, resExpr := range ret.Results {
							for fk := range collectExprTaints(resExpr, pkgPath, pf.imp, varTypes, varTaints) {
								retSet[fk] = true
							}
						}
						return true
					})
					if len(retSet) > 0 {
						funcReturnTaints[pkgPath][key] = retSet
					}
				}
			}
		}
	}

	// Pass 2: Full scan for Indicator 1 (hash_or_version_sink) and Indicator 3 (cross_package_fanout).
	recordSink := func(fields map[string]bool, sinkLabel string) {
		for fk := range fields {
			obs := observations[fk]
			if obs == nil {
				continue
			}
			obs.HashOrVersionSink = true
			sinkSet[fk][sinkLabel] = true
		}
	}

	for pkgPath, files := range pkgFiles {
		for _, pf := range files {
			for _, decl := range pf.ast.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name == nil || fn.Body == nil {
					continue
				}
				varTypes := buildFuncTypeEnv(pkgPath, pf.imp, fn)
				varTaints := propagateLocalTaints(fn.Body, pkgPath, pf.imp, varTypes)

				// Detect streaming hash.Hash local variables (e.g. h := sha256.New()).
				hashWriters := make(map[string]string)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					as, ok := n.(*ast.AssignStmt)
					if !ok || len(as.Lhs) == 0 || len(as.Rhs) == 0 {
						return true
					}
					for i, lhs := range as.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || i >= len(as.Rhs) {
							continue
						}
						call, ok := as.Rhs[i].(*ast.CallExpr)
						if !ok {
							continue
						}
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
							if xid, ok := sel.X.(*ast.Ident); ok {
								if impPath, isHash := pf.imp.hashAliases[xid.Name]; isHash && strings.HasPrefix(sel.Sel.Name, "New") {
									hashWriters[id.Name] = impPath + "." + sel.Sel.Name
								}
							}
						}
					}
					return true
				})

				// Track LHS-only selector nodes so pure field writes (`b.Name = ...`) aren't counted as reads.
				assignLHSNodes := make(map[ast.Node]bool)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN {
						for _, lhs := range as.Lhs {
							assignLHSNodes[lhs] = true
						}
					}
					return true
				})

				enclosingLabel := pkgPath + "." + fn.Name.Name
				enclosingIsCtor := isSaltConstructorName(fn.Name.Name)

				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch cur := n.(type) {
					case *ast.SelectorExpr:
						if !assignLHSNodes[cur] && pkgPath != "internal/database" {
							if modelName := resolveModelOfExpr(cur.X, pkgPath, varTypes); modelName != "" {
								if m := models[modelName]; m != nil {
									if _, ok := m.Fields[cur.Sel.Name]; ok {
										fanoutSet[modelName+"."+cur.Sel.Name][pkgPath] = true
									}
								}
							}
						}

					case *ast.ReturnStmt:
						if enclosingIsCtor {
							for _, resExpr := range cur.Results {
								taints := collectExprTaints(resExpr, pkgPath, pf.imp, varTypes, varTaints)
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.AssignStmt:
						for i, lhs := range cur.Lhs {
							var rhs ast.Expr
							if len(cur.Rhs) == len(cur.Lhs) {
								rhs = cur.Rhs[i]
							} else if len(cur.Rhs) == 1 && i == 0 {
								rhs = cur.Rhs[0]
							}
							if rhs == nil {
								continue
							}
							if _, isFuncLit := rhs.(*ast.FuncLit); isFuncLit {
								continue
							}
							var targetName string
							switch l := lhs.(type) {
							case *ast.Ident:
								targetName = l.Name
							case *ast.SelectorExpr:
								targetName = l.Sel.Name
							}
							if targetName != "" && reSaltSinkName.MatchString(targetName) {
								taints := collectExprTaints(rhs, pkgPath, pf.imp, varTypes, varTaints)
								if !isSameNameVerbatimFieldCopy(targetName, taints) {
									recordSink(taints, enclosingLabel)
								}
							}
						}

					case *ast.KeyValueExpr:
						if kid, ok := cur.Key.(*ast.Ident); ok && reSaltSinkName.MatchString(kid.Name) {
							taints := collectExprTaints(cur.Value, pkgPath, pf.imp, varTypes, varTaints)
							if !isSameNameVerbatimFieldCopy(kid.Name, taints) {
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.CompositeLit:
						typeName := unwrapASTTypeName(cur.Type)
						if typeName != "" && reSaltSinkName.MatchString(typeName) {
							for _, elt := range cur.Elts {
								valExpr := elt
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									valExpr = kv.Value
								}
								taints := collectExprTaints(valExpr, pkgPath, pf.imp, varTypes, varTaints)
								recordSink(taints, enclosingLabel)
							}
						}

					case *ast.CallExpr:
						collectArgsTaints := func() map[string]bool {
							merged := make(map[string]bool)
							for _, arg := range cur.Args {
								for fk := range collectExprTaints(arg, pkgPath, pf.imp, varTypes, varTaints) {
									merged[fk] = true
								}
							}
							return merged
						}

						switch fun := cur.Fun.(type) {
						case *ast.Ident:
							if fun.Name == "hashRevision" || fun.Name == "sha256Hex" {
								recordSink(collectArgsTaints(), pkgPath+"."+fun.Name)
							} else if isSaltConstructorName(fun.Name) {
								recordSink(collectArgsTaints(), pkgPath+"."+fun.Name)
							}
						case *ast.SelectorExpr:
							if xid, ok := fun.X.(*ast.Ident); ok {
								if impPath, isHash := pf.imp.hashAliases[xid.Name]; isHash {
									recordSink(collectArgsTaints(), impPath+"."+fun.Sel.Name)
									return true
								}
								if pf.imp.filepathAls[xid.Name] && fun.Sel.Name == "Join" {
									recordSink(collectArgsTaints(), enclosingLabel+"[filepath.Join]")
									return true
								}
								if _, isHW := hashWriters[xid.Name]; isHW && fun.Sel.Name == "Write" {
									recordSink(collectArgsTaints(), enclosingLabel)
									return true
								}
								if targetPkg, ok := pf.imp.pkgAliases[xid.Name]; ok && isSaltConstructorName(fun.Sel.Name) {
									recordSink(collectArgsTaints(), targetPkg+"."+fun.Sel.Name)
									return true
								}
							}
							if fun.Sel.Name == "Set" && len(cur.Args) >= 2 {
								if lit, ok := cur.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
									if hdr, err := strconv.Unquote(lit.Value); err == nil && strings.EqualFold(hdr, "ETag") {
										taints := collectExprTaints(cur.Args[1], pkgPath, pf.imp, varTypes, varTaints)
										recordSink(taints, enclosingLabel+"[ETag]")
									}
								}
							} else if isSaltConstructorName(fun.Sel.Name) {
								if _, isStoreMethod := storeMethodReturns[fun.Sel.Name]; !isStoreMethod || fun.Sel.Name == "VisibilityCacheKey" {
									recordSink(collectArgsTaints(), enclosingLabel+"->"+fun.Sel.Name)
								}
							}
						}
					}
					return true
				})
			}
		}
	}

	for fk, obs := range observations {
		for p := range fanoutSet[fk] {
			obs.FanoutPackages = append(obs.FanoutPackages, p)
		}
		sort.Strings(obs.FanoutPackages)
		obs.CrossPackageFanout = len(obs.FanoutPackages)

		for s := range sinkSet[fk] {
			obs.Sinks = append(obs.Sinks, s)
		}
		sort.Strings(obs.Sinks)
	}
	return observations, nil
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func resolveCallReturns(
	call *ast.CallExpr,
	pkgPath string,
	imp saltFileImports,
	varTypes map[string]saltVarType,
	pkgFuncReturns map[string]map[string][]saltVarType,
	storeMethodReturns map[string][]saltVarType,
) []saltVarType {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return pkgFuncReturns[pkgPath]["func:"+fun.Name]
	case *ast.SelectorExpr:
		if xid, ok := fun.X.(*ast.Ident); ok {
			if targetPkg, ok := imp.pkgAliases[xid.Name]; ok {
				return pkgFuncReturns[targetPkg]["func:"+fun.Sel.Name]
			}
			if vt, ok := varTypes[xid.Name]; ok {
				if vt.Kind == "store" {
					return storeMethodReturns[fun.Sel.Name]
				}
				if vt.Kind == "local_struct" {
					return pkgFuncReturns[pkgPath]["method:"+vt.LocalStruct+"."+fun.Sel.Name]
				}
			}
		}
		if sel, ok := fun.X.(*ast.SelectorExpr); ok {
			if strings.EqualFold(sel.Sel.Name, "store") || strings.EqualFold(sel.Sel.Name, "db") {
				if rets := storeMethodReturns[fun.Sel.Name]; len(rets) > 0 {
					return rets
				}
			}
		}
		if rets := storeMethodReturns[fun.Sel.Name]; len(rets) > 0 {
			return rets
		}
	}
	return nil
}

func reconcileSaltLedger(observations map[string]*saltFieldObservation, ledger saltLedgerFile) []string {
	var errs []string
	if ledger.SchemaVersion != 1 {
		errs = append(errs, fmt.Sprintf("salt-ledger.json schema_version must be 1, got %d", ledger.SchemaVersion))
	}

	flagged := make(map[string]*saltFieldObservation)
	for fk, obs := range observations {
		if obs.HashOrVersionSink || obs.SQLUniqueAnchor {
			flagged[fk] = obs
		}
	}

	validIndicatorNames := map[string]bool{
		"hash_or_version_sink": true,
		"sql_unique_anchor":    true,
		"cross_package_fanout": true,
	}

	seenRed := make(map[string]bool)
	seenExempt := make(map[string]bool)

	for i, entry := range ledger.RedSalts {
		fk := strings.TrimSpace(entry.Field)
		if fk == "" {
			errs = append(errs, fmt.Sprintf("red_salts[%d]: field must be non-empty", i))
			continue
		}
		if seenRed[fk] {
			errs = append(errs, fmt.Sprintf("red_salts: duplicate field %q", fk))
			continue
		}
		seenRed[fk] = true

		obs, isFlagged := flagged[fk]
		if !isFlagged {
			errs = append(errs, fmt.Sprintf("red_salts: stale/dangling entry %q no longer triggers hash_or_version_sink or sql_unique_anchor; remove it from docs/invariants/salt-ledger.json", fk))
			continue
		}
		if strings.TrimSpace(entry.DBColumn) == "" {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: db_column must be non-empty", fk))
		} else if obs.Table != "" && obs.Column != "" {
			wantCol := obs.Table + "." + obs.Column
			if entry.DBColumn != wantCol {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: db_column=%q mismatches schema column %q", fk, entry.DBColumn, wantCol))
			}
		}
		if len(entry.Indicators) == 0 {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: indicators must be non-empty", fk))
		} else {
			claimed := make(map[string]bool, len(entry.Indicators))
			for _, ind := range entry.Indicators {
				if !validIndicatorNames[ind] {
					errs = append(errs, fmt.Sprintf("red_salts[%s]: unknown indicator %q", fk, ind))
					continue
				}
				if claimed[ind] {
					errs = append(errs, fmt.Sprintf("red_salts[%s]: duplicate indicator %q", fk, ind))
					continue
				}
				claimed[ind] = true
			}
			if obs.HashOrVersionSink && !claimed["hash_or_version_sink"] {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: missing scanned indicator hash_or_version_sink (sinks=%v)", fk, obs.Sinks))
			}
			if obs.SQLUniqueAnchor && !claimed["sql_unique_anchor"] {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: missing scanned indicator sql_unique_anchor (%s.%s)", fk, obs.Table, obs.Column))
			}
			if claimed["sql_unique_anchor"] && !obs.SQLUniqueAnchor {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator sql_unique_anchor not backed by PRIMARY KEY / UNIQUE", fk))
			}
			if claimed["hash_or_version_sink"] && !obs.HashOrVersionSink {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator hash_or_version_sink not detected by AST scan", fk))
			}
			if claimed["cross_package_fanout"] && obs.CrossPackageFanout == 0 {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: false indicator cross_package_fanout with 0 external packages", fk))
			}
		}
		if obs.HashOrVersionSink {
			nonEmptySinks := 0
			for _, s := range entry.Sinks {
				if strings.TrimSpace(s) != "" {
					nonEmptySinks++
				}
			}
			if nonEmptySinks == 0 {
				errs = append(errs, fmt.Sprintf("red_salts[%s]: sinks must be non-empty when hash_or_version_sink is true (detected: %v)", fk, obs.Sinks))
			}
		}
		if rErr := validateReasonText(entry.MutationRule, 12); rErr != "" {
			errs = append(errs, fmt.Sprintf("red_salts[%s]: invalid mutation_rule: %s", fk, rErr))
		}
	}

	for i, ex := range ledger.Exemptions {
		fk := strings.TrimSpace(ex.Field)
		if fk == "" {
			errs = append(errs, fmt.Sprintf("exemptions[%d]: field must be non-empty", i))
			continue
		}
		if seenExempt[fk] {
			errs = append(errs, fmt.Sprintf("exemptions: duplicate field %q", fk))
			continue
		}
		if seenRed[fk] {
			errs = append(errs, fmt.Sprintf("salt-ledger.json: field %q cannot appear in both red_salts and exemptions", fk))
			continue
		}
		seenExempt[fk] = true

		if _, isFlagged := flagged[fk]; !isFlagged {
			errs = append(errs, fmt.Sprintf("exemptions: stale/dangling entry %q no longer triggers hash_or_version_sink or sql_unique_anchor; remove it from docs/invariants/salt-ledger.json", fk))
			continue
		}
		if rErr := validateReasonText(ex.ExemptReason, 12); rErr != "" {
			errs = append(errs, fmt.Sprintf("exemptions[%s]: invalid exempt_reason: %s", fk, rErr))
		}
	}

	var missing []string
	for fk := range flagged {
		if !seenRed[fk] && !seenExempt[fk] {
			missing = append(missing, fk)
		}
	}
	sort.Strings(missing)
	for _, fk := range missing {
		obs := flagged[fk]
		var inds []string
		if obs.HashOrVersionSink {
			inds = append(inds, "hash_or_version_sink")
		}
		if obs.SQLUniqueAnchor {
			inds = append(inds, "sql_unique_anchor")
		}
		colDesc := obs.Table + "." + obs.Column
		if obs.Column == "" {
			colDesc = obs.Table + ".<computed>"
		}
		errs = append(errs, fmt.Sprintf(
			"unregistered salt field %s (db_column=%s, indicators=%v, sinks=%v, fanout=%d %v): register in docs/invariants/salt-ledger.json red_salts or exemptions",
			fk, colDesc, inds, obs.Sinks, obs.CrossPackageFanout, obs.FanoutPackages))
	}

	return errs
}

func collectRepoSaltScanInput(t *testing.T, repoRoot string) saltScanInput {
	t.Helper()
	readVF := func(rel, pkg string) saltVirtualFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return saltVirtualFile{RelPath: rel, PkgPath: pkg, Src: raw}
	}

	var in saltScanInput
	for _, ddlRel := range []string{
		"internal/database/schema.go",
		"internal/database/migrations.go",
		"internal/database/migrations_v41_kobo.go",
	} {
		in.DDLFiles = append(in.DDLFiles, readVF(ddlRel, "internal/database"))
	}

	dbEntries, err := os.ReadDir(filepath.Join(repoRoot, "internal", "database"))
	if err != nil {
		t.Fatalf("readdir internal/database: %v", err)
	}
	for _, e := range dbEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		rel := "internal/database/" + e.Name()
		in.DatabaseModelFiles = append(in.DatabaseModelFiles, readVF(rel, "internal/database"))
	}

	for _, rootDir := range []string{"cmd", "internal", "mobile"} {
		absRoot := filepath.Join(repoRoot, rootDir)
		if _, err := os.Stat(absRoot); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			pkgPath := filepath.ToSlash(filepath.Dir(rel))
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			in.CodeFiles = append(in.CodeFiles, saltVirtualFile{
				RelPath: relSlash,
				PkgPath: pkgPath,
				Src:     raw,
			})
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}
	return in
}

func TestInvariantDatabaseFieldSaltLedgerGate(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	scanInput := collectRepoSaltScanInput(t, repoRoot)
	observations, err := scanDatabaseFieldSalts(scanInput)
	if err != nil {
		t.Fatalf("scanDatabaseFieldSalts: %v", err)
	}

	ledgerPath := filepath.Join(repoRoot, "docs", "invariants", "salt-ledger.json")
	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read %s: %v", ledgerPath, err)
	}
	var ledger saltLedgerFile
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatalf("parse %s: %v", ledgerPath, err)
	}

	errs := reconcileSaltLedger(observations, ledger)
	if len(errs) > 0 {
		t.Fatalf("database field salt ledger gate failed with %d violation(s):\n- %s",
			len(errs), strings.Join(errs, "\n- "))
	}

	flaggedCount := 0
	maxFanout := 0
	maxFanoutField := ""
	for fk, obs := range observations {
		if obs.HashOrVersionSink || obs.SQLUniqueAnchor {
			flaggedCount++
		}
		if obs.CrossPackageFanout > maxFanout {
			maxFanout = obs.CrossPackageFanout
			maxFanoutField = fk
		}
	}
	t.Logf("TestInvariantDatabaseFieldSaltLedgerGate: scanned %d persisted fields, flagged=%d, red_salts=%d, exemptions=%d, max_fanout=%s(%d pkgs)",
		len(observations), flaggedCount, len(ledger.RedSalts), len(ledger.Exemptions), maxFanoutField, maxFanout)
}

func TestInvariantDatabaseFieldSaltLedgerGateSelfTest(t *testing.T) {
	ddlSrc := []byte(`package database
const schema = ` + "`" + `
CREATE TABLE books (
  id TEXT PRIMARY KEY,
  short_id TEXT NOT NULL DEFAULT '',
  library_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  size INTEGER NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  UNIQUE(library_id, file_id)
);
CREATE UNIQUE INDEX idx_books_short_id ON books(short_id) WHERE short_id <> '';
` + "`" + `
`)
	modelSrc := []byte(`package database
type Book struct {
	ID        string
	ShortID   string
	LibraryID string
	FileID    string
	Size      int64
	Note      string
}
`)

	baseInput := func(extraCode saltVirtualFile) saltScanInput {
		files := []saltVirtualFile{
			{RelPath: "internal/database/models.go", PkgPath: "internal/database", Src: modelSrc},
		}
		if len(extraCode.Src) > 0 {
			files = append(files, extraCode)
		}
		return saltScanInput{
			DDLFiles:           []saltVirtualFile{{RelPath: "internal/database/schema.go", PkgPath: "internal/database", Src: ddlSrc}},
			DatabaseModelFiles: []saltVirtualFile{{RelPath: "internal/database/models.go", PkgPath: "internal/database", Src: modelSrc}},
			CodeFiles:          files,
		}
	}

	baseRedSalts := []saltLedgerEntry{
		{Field: "Book.ID", DBColumn: "books.id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "books 表主键，所有外键与派生缓存主键均强依赖原值不变。"},
		{Field: "Book.ShortID", DBColumn: "books.short_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "对外公开 13 位 TSID 部分唯一索引键，生成后严禁改写。"},
		{Field: "Book.LibraryID", DBColumn: "books.library_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "与 file_id 组成业务唯一键，变更需迁移书库与联合映射。"},
		{Field: "Book.FileID", DBColumn: "books.file_id", Indicators: []string{"sql_unique_anchor"}, MutationRule: "与 library_id 组成业务唯一键，严禁改写路径/CID 编码规则。"},
	}

	// Case A1: Direct sha256.Sum256 on Book.Size without ledger registration -> MUST block.
	t.Run("caseA_direct_and_2hop_sha256_on_unregistered_Book_Size_blocked", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "direct_arg",
				src: `package demo
import (
	"crypto/sha256"
	"strconv"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func hashBook(b database.Book) [32]byte {
	return sha256.Sum256([]byte(strconv.FormatInt(b.Size, 10)))
}
`,
			},
			{
				name: "two_hop_local_vars",
				src: `package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	sz := b.Size
	key := fmt.Sprintf("%d", sz)
	return sha256.Sum256([]byte(key))
}
`,
			},
		} {
			obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
				RelPath: "internal/demo/hash.go",
				PkgPath: "internal/demo",
				Src:     []byte(tc.src),
			}))
			if err != nil {
				t.Fatalf("%s: scan failed: %v", tc.name, err)
			}
			if !obs["Book.Size"].HashOrVersionSink || obs["Book.Size"].CrossPackageFanout != 1 {
				t.Fatalf("%s: expected Book.Size hash_or_version_sink=true & fanout=1, got %+v", tc.name, obs["Book.Size"])
			}
			errs := reconcileSaltLedger(obs, saltLedgerFile{SchemaVersion: 1, RedSalts: baseRedSalts})
			if len(errs) != 1 || !strings.Contains(errs[0], "unregistered salt field Book.Size") {
				t.Fatalf("%s: expected unregistered Book.Size violation, got %v", tc.name, errs)
			}
		}
	})

	// Case B: Registering Book.Size in red_salts OR valid exemptions -> MUST pass.
	t.Run("caseB_registered_red_salt_or_valid_exemption_passes", func(t *testing.T) {
		obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
			RelPath: "internal/demo/hash.go",
			PkgPath: "internal/demo",
			Src: []byte(`package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	sz := b.Size
	key := fmt.Sprintf("%d", sz)
	return sha256.Sum256([]byte(key))
}
`),
		}))
		if err != nil {
			t.Fatalf("scan failed: %v", err)
		}

		withRed := append(append([]saltLedgerEntry(nil), baseRedSalts...), saltLedgerEntry{
			Field:        "Book.Size",
			DBColumn:     "books.size",
			Indicators:   []string{"hash_or_version_sink"},
			Sinks:        []string{"crypto/sha256.Sum256"},
			MutationRule: "参与摘要计算的文件字节数，严禁截断或改写单位，变更须同步迁移下游缓存。",
		})
		if errs := reconcileSaltLedger(obs, saltLedgerFile{SchemaVersion: 1, RedSalts: withRed}); len(errs) != 0 {
			t.Fatalf("expected 0 errors with red_salts registration, got %v", errs)
		}

		withExempt := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts:      baseRedSalts,
			Exemptions: []saltExemption{
				{Field: "Book.Size", ExemptReason: "仅用于临时内存统计去重，不落盘且不构成任何持久化缓存键。"},
			},
		}
		if errs := reconcileSaltLedger(obs, withExempt); len(errs) != 0 {
			t.Fatalf("expected 0 errors with valid exemption, got %v", errs)
		}
	})

	// Case C: Perfunctory exemption ("ok") and dangling/stale ledger entry -> MUST block.
	t.Run("caseC_perfunctory_exemption_and_dangling_entry_blocked", func(t *testing.T) {
		obs, err := scanDatabaseFieldSalts(baseInput(saltVirtualFile{
			RelPath: "internal/demo/hash.go",
			PkgPath: "internal/demo",
			Src: []byte(`package demo
import (
	"crypto/sha256"
	"fmt"
	"github.com/xJogger/fake-komga-115/internal/database"
)
func computeDigest(b database.Book) [32]byte {
	return sha256.Sum256([]byte(fmt.Sprintf("%d", b.Size)))
}
`),
		}))
		if err != nil {
			t.Fatalf("scan failed: %v", err)
		}

		badExempt := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts:      baseRedSalts,
			Exemptions: []saltExemption{
				{Field: "Book.Size", ExemptReason: "ok"},
			},
		}
		errs := reconcileSaltLedger(obs, badExempt)
		if len(errs) != 1 || !strings.Contains(errs[0], "invalid exempt_reason") {
			t.Fatalf("expected invalid exempt_reason violation, got %v", errs)
		}

		// Dangling old entry Book.Note that is neither unique nor hash sink -> MUST block.
		dangling := saltLedgerFile{
			SchemaVersion: 1,
			RedSalts: append(append([]saltLedgerEntry(nil), baseRedSalts...),
				saltLedgerEntry{
					Field:        "Book.Size",
					DBColumn:     "books.size",
					Indicators:   []string{"hash_or_version_sink"},
					Sinks:        []string{"crypto/sha256.Sum256"},
					MutationRule: "参与摘要计算的文件字节数，严禁截断或改写单位，变更须同步迁移下游缓存。",
				},
				saltLedgerEntry{
					Field:        "Book.Note",
					DBColumn:     "books.note",
					Indicators:   []string{"hash_or_version_sink"},
					Sinks:        []string{"deleted.Sink"},
					MutationRule: "已消亡的旧摘要盐值项，用于验证门禁能捕获悬空登记条目。",
				},
			),
		}
		errsDangling := reconcileSaltLedger(obs, dangling)
		if len(errsDangling) != 1 || !strings.Contains(errsDangling[0], "stale/dangling entry \"Book.Note\"") {
			t.Fatalf("expected dangling Book.Note violation, got %v", errsDangling)
		}
	})
}

var (
	rePragmaCacheSizeSet = regexp.MustCompile(`(?i)\bPRAGMA\s+(?:[a-z_]+\.)?cache_size\s*=\s*([^\s;,'")]+)`)
	reURICacheSizeSet    = regexp.MustCompile(`(?i)_pragma=cache_size\(([^)]+)\)`)
)

func scanPooledCacheSizeViolations(
	fset *token.FileSet,
	relPath string,
	fileAST *ast.File,
	allowFuncs map[string]bool,
) []string {
	var violations []string
	const maxDefaultCacheKB = 16384

	checkStringLiteral := func(funcName string, pos token.Pos, text string) {
		if allowFuncs[funcName] {
			return
		}
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "cache_size") {
			return
		}
		line := fset.Position(pos).Line
		checkArg := func(rawArg string, kind string) {
			arg := strings.TrimSpace(rawArg)
			if arg == "" {
				return
			}
			// Dynamic format verb (e.g. %d/%v) or non-numeric expression outside allowlist.
			if strings.Contains(arg, "%") {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): dynamic %s outside allowlisted ephemeral heavy-task paths: %q",
					relPath, line, funcName, kind, arg,
				))
				return
			}
			val, err := strconv.Atoi(arg)
			if err != nil {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): non-literal %s outside allowlisted ephemeral heavy-task paths: %q",
					relPath, line, funcName, kind, arg,
				))
				return
			}
			absVal := val
			if absVal < 0 {
				absVal = -absVal
			}
			if absVal > maxDefaultCacheKB {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s): %s=%d exceeds resident pool ceiling %d KiB outside allowlisted ephemeral heavy-task paths (§2.5)",
					relPath, line, funcName, kind, val, maxDefaultCacheKB,
				))
			}
		}

		for _, m := range rePragmaCacheSizeSet.FindAllStringSubmatch(text, -1) {
			checkArg(m[1], "PRAGMA cache_size")
		}
		for _, m := range reURICacheSizeSet.FindAllStringSubmatch(text, -1) {
			checkArg(m[1], "_pragma=cache_size")
		}
		// Catch string concatenation like "PRAGMA cache_size = " + var where no value follows '=' inside the literal.
		trimmed := strings.TrimSpace(lower)
		if strings.HasSuffix(trimmed, "cache_size =") || strings.HasSuffix(trimmed, "cache_size=") ||
			strings.HasSuffix(trimmed, "_pragma=cache_size(") {
			violations = append(violations, fmt.Sprintf(
				"%s:%d (%s): concatenated dynamic PRAGMA cache_size outside allowlisted ephemeral heavy-task paths (§2.5)",
				relPath, line, funcName,
			))
		}
	}

	inspectNode := func(funcName string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if val, err := strconv.Unquote(lit.Value); err == nil {
					checkStringLiteral(funcName, lit.Pos(), val)
				}
			}
			return true
		})
	}

	for _, decl := range fileAST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				inspectNode(d.Name.Name, d.Body)
			}
		case *ast.GenDecl:
			inspectNode("<package>", d)
		}
	}
	return violations
}

func TestInvariantNoLargePooledSQLiteCacheSizeGate(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("unable to locate repository root from %s: %v", repoRoot, err)
	}

	// Only isolated ephemeral heavy-task connections (physically destroyed via
	// PRAGMA shrink_memory + Close + debug.FreeOSMemory on exit) may set
	// PRAGMA cache_size above the resident 16 MiB pool ceiling.
	allowedHeavyCacheFuncs := map[string]map[string]bool{
		"internal/database/heavy_conn.go": {
			"withHeavyTaskConn": true,
			"withHeavyTaskDB":   true,
		},
		"internal/bangumi/archive_index.go": {
			"ImportFromZipFileWithDigest": true,
		},
		"internal/bangumi/archive_fts.go": {
			"buildFTSCompanionFile": true,
		},
		"internal/extmeta/index.go": {
			"BuildSidecarIndex": true,
		},
	}

	// 1. Positive & negative AST scanner self-tests.
	t.Run("self_test", func(t *testing.T) {
		parseSample := func(src string) (*token.FileSet, *ast.File) {
			fset := token.NewFileSet()
			fileAST, err := parser.ParseFile(fset, "sample.go", src, 0)
			if err != nil {
				t.Fatalf("parse sample: %v", err)
			}
			return fset, fileAST
		}

		badSamples := []struct {
			name string
			src  string
		}{
			{"literal_128m", `package p; func f() { _ = "PRAGMA cache_size = -131072" }`},
			{"literal_64m_uri", `package p; func f() { _ = "_pragma=cache_size(-65536)" }`},
			{"positive_large", `package p; func f() { _ = "PRAGMA cache_size = 32768" }`},
			{"formatted_dynamic", `package p; func f() { _ = "PRAGMA cache_size = %d" }`},
			{"concat_dynamic", `package p; func f(x string) { _ = "PRAGMA cache_size = " + x }`},
		}
		for _, tc := range badSamples {
			fset, astFile := parseSample(tc.src)
			if v := scanPooledCacheSizeViolations(fset, "internal/database/bad.go", astFile, nil); len(v) == 0 {
				t.Fatalf("expected scanner to reject %s, got 0 violations", tc.name)
			}
		}

		goodSamples := []struct {
			name  string
			src   string
			allow map[string]bool
		}{
			{"default_16m_pragma", `package p; func f() { _ = "PRAGMA cache_size = -16384" }`, nil},
			{"default_16m_uri", `package p; func f() { _ = "_pragma=cache_size(-16384)" }`, nil},
			{"readonly_query", `package p; func f() { _ = "PRAGMA cache_size" }`, nil},
			{"allowlisted_heavy", `package p; func withHeavyTaskConn() { _ = "PRAGMA cache_size = %d" }`, map[string]bool{"withHeavyTaskConn": true}},
		}
		for _, tc := range goodSamples {
			fset, astFile := parseSample(tc.src)
			if v := scanPooledCacheSizeViolations(fset, "internal/database/good.go", astFile, tc.allow); len(v) != 0 {
				t.Fatalf("expected scanner to allow %s, got %v", tc.name, v)
			}
		}
	})

	// 2. Scan all production Go source files across internal/, cmd/server/, and mobile/.
	var violations []string
	for _, rootDir := range []string{"internal", filepath.Join("cmd", "server"), "mobile"} {
		absDir := filepath.Join(repoRoot, rootDir)
		if _, err := os.Stat(absDir); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(absDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			fset := token.NewFileSet()
			fileAST, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return fmt.Errorf("parse %s: %w", relSlash, err)
			}
			violations = append(violations, scanPooledCacheSizeViolations(
				fset, relSlash, fileAST, allowedHeavyCacheFuncs[relSlash],
			)...)
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("pooled SQLite cache_size violations (§2.5):\n%s", strings.Join(violations, "\n"))
	}

	// 3. Verify every allowlisted heavy-task builder physically releases memory via
	//    both PRAGMA shrink_memory and debug.FreeOSMemory().
	for relSlash, funcs := range allowedHeavyCacheFuncs {
		full := filepath.Join(repoRoot, filepath.FromSlash(relSlash))
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			t.Fatalf("parse allowlisted file %s: %v", relSlash, err)
		}
		foundFuncs := make(map[string][]*ast.FuncDecl)
		for _, decl := range fileAST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && funcs[fn.Name.Name] {
				foundFuncs[fn.Name.Name] = append(foundFuncs[fn.Name.Name], fn)
			}
		}
		for fnName := range funcs {
			decls := foundFuncs[fnName]
			if len(decls) == 0 {
				t.Fatalf("allowlisted heavy-task function %s:%s no longer exists", relSlash, fnName)
			}
			// Check the declaration(s) that actually configure PRAGMA cache_size
			// (avoids shadowing package-level withHeavyTaskConn by method (s *Store).withHeavyTaskConn).
			matchedCacheSetter := 0
			for _, fn := range decls {
				setsCache := false
				hasShrink := false
				hasFreeOS := false
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.BasicLit:
						if x.Kind == token.STRING {
							if val, err := strconv.Unquote(x.Value); err == nil {
								low := strings.ToLower(val)
								if strings.Contains(low, "cache_size") {
									setsCache = true
								}
								if strings.Contains(low, "shrink_memory") {
									hasShrink = true
								}
							}
						}
					case *ast.SelectorExpr:
						if x.Sel.Name == "FreeOSMemory" {
							hasFreeOS = true
						}
					}
					return true
				})
				if !setsCache {
					continue
				}
				matchedCacheSetter++
				if !hasShrink || !hasFreeOS {
					t.Fatalf("%s:%s must call both PRAGMA shrink_memory (has=%v) and debug.FreeOSMemory() (has=%v) (§2.5)",
						relSlash, fnName, hasShrink, hasFreeOS)
				}
			}
			if matchedCacheSetter == 0 {
				t.Fatalf("allowlisted heavy-task function %s:%s no longer sets PRAGMA cache_size", relSlash, fnName)
			}
		}
	}
}
