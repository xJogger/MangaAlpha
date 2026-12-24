package httpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type openAPISubsetDoc struct {
	Paths      map[string]openAPIPathContract `json:"paths"`
	Components struct {
		Schemas map[string]openAPISchema `json:"schemas"`
	} `json:"components"`
}

type openAPIPathContract struct {
	Implemented    bool          `json:"implemented"`
	ExpectedStatus int           `json:"expectedStatus"`
	Notes          string        `json:"notes"`
	ResponseSchema openAPISchema `json:"responseSchema"`
}

type openAPISchema struct {
	Ref           string                   `json:"$ref"`
	Type          string                   `json:"type"`
	Nullable      bool                     `json:"nullable"`
	IsPageWrapper bool                     `json:"isPageWrapper"`
	Enum          []string                 `json:"enum"`
	Required      []string                 `json:"required"`
	Properties    map[string]openAPISchema `json:"properties"`
	Items         *openAPISchema           `json:"items"`
}

func loadKomgaOpenAPISubset(t *testing.T) openAPISubsetDoc {
	t.Helper()
	path := filepath.Join("..", "..", "tests", "fixtures", "komga-openapi-subset.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc openAPISubsetDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return doc
}

func (doc openAPISubsetDoc) resolve(schema openAPISchema) (openAPISchema, error) {
	if schema.Ref == "" {
		return schema, nil
	}
	const prefix = "#/components/schemas/"
	if !strings.HasPrefix(schema.Ref, prefix) {
		return openAPISchema{}, fmt.Errorf("unsupported $ref %q", schema.Ref)
	}
	name := strings.TrimPrefix(schema.Ref, prefix)
	target, ok := doc.Components.Schemas[name]
	if !ok {
		return openAPISchema{}, fmt.Errorf("unresolved $ref %q", schema.Ref)
	}
	if schema.Nullable {
		target.Nullable = true
	}
	return target, nil
}

func (doc openAPISubsetDoc) validateValue(val any, schema openAPISchema, path string) []string {
	resolved, err := doc.resolve(schema)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", path, err)}
	}
	if val == nil {
		if resolved.Nullable {
			return nil
		}
		return []string{fmt.Sprintf("%s: got JSON null for non-nullable type %q", path, resolved.Type)}
	}
	var errs []string
	switch resolved.Type {
	case "object":
		obj, ok := val.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: expected object, got %T", path, val)}
		}
		for _, req := range resolved.Required {
			if _, exists := obj[req]; !exists {
				errs = append(errs, fmt.Sprintf("%s: missing required field %q", path, req))
			}
		}
		for prop, propSchema := range resolved.Properties {
			if propVal, exists := obj[prop]; exists {
				errs = append(errs, doc.validateValue(propVal, propSchema, path+"."+prop)...)
			}
		}
		if resolved.IsPageWrapper {
			errs = append(errs, validatePageWrapperInvariants(obj, path)...)
		}
	case "array":
		arr, ok := val.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: expected array, got %T", path, val)}
		}
		if resolved.Items != nil {
			for i, elem := range arr {
				errs = append(errs, doc.validateValue(elem, *resolved.Items, fmt.Sprintf("%s[%d]", path, i))...)
			}
		}
	case "string":
		s, ok := val.(string)
		if !ok {
			return []string{fmt.Sprintf("%s: expected string, got %T", path, val)}
		}
		if len(resolved.Enum) > 0 && !slices.Contains(resolved.Enum, s) {
			errs = append(errs, fmt.Sprintf("%s: value %q not in enum %v", path, s, resolved.Enum))
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return []string{fmt.Sprintf("%s: expected boolean, got %T", path, val)}
		}
	case "integer":
		f, ok := val.(float64)
		if !ok || math.Trunc(f) != f {
			return []string{fmt.Sprintf("%s: expected integer, got %T (%v)", path, val, val)}
		}
	case "number":
		if _, ok := val.(float64); !ok {
			return []string{fmt.Sprintf("%s: expected number, got %T", path, val)}
		}
	default:
		errs = append(errs, fmt.Sprintf("%s: unknown schema type %q", path, resolved.Type))
	}
	return errs
}

func validatePageWrapperInvariants(obj map[string]any, path string) []string {
	var errs []string
	content, ok := obj["content"].([]any)
	if !ok {
		return []string{fmt.Sprintf("%s.content: page content must be a non-null array", path)}
	}
	numElems, okNE := obj["numberOfElements"].(float64)
	totalElems, okTE := obj["totalElements"].(float64)
	totalPages, okTP := obj["totalPages"].(float64)
	size, okSz := obj["size"].(float64)
	number, okNum := obj["number"].(float64)
	empty, okEmp := obj["empty"].(bool)
	first, okFirst := obj["first"].(bool)
	last, okLast := obj["last"].(bool)
	if !okNE || !okTE || !okTP || !okSz || !okNum || !okEmp || !okFirst || !okLast {
		return []string{fmt.Sprintf("%s: incomplete page wrapper metadata fields", path)}
	}
	if int(numElems) != len(content) {
		errs = append(errs, fmt.Sprintf("%s: numberOfElements=%d != len(content)=%d", path, int(numElems), len(content)))
	}
	if empty != (len(content) == 0) {
		errs = append(errs, fmt.Sprintf("%s: empty=%v inconsistent with len(content)=%d", path, empty, len(content)))
	}
	if first != (int(number) == 0) {
		errs = append(errs, fmt.Sprintf("%s: first=%v inconsistent with number=%d", path, first, int(number)))
	}
	wantLast := int(totalPages) == 0 || int(number) >= int(totalPages)-1
	if last != wantLast {
		errs = append(errs, fmt.Sprintf("%s: last=%v inconsistent with number=%d totalPages=%d", path, last, int(number), int(totalPages)))
	}
	if int(totalElems) == 0 && int(totalPages) != 0 {
		errs = append(errs, fmt.Sprintf("%s: totalElements=0 but totalPages=%d", path, int(totalPages)))
	}
	if int(totalElems) > 0 && int(size) > 0 {
		expectedPages := (int(totalElems) + int(size) - 1) / int(size)
		if int(totalPages) != expectedPages {
			errs = append(errs, fmt.Sprintf("%s: totalPages=%d != ceil(%d/%d)=%d", path, int(totalPages), int(totalElems), int(size), expectedPages))
		}
	}
	return errs
}

func TestKomgaOpenAPIContract(t *testing.T) {
	t.Parallel()
	doc := loadKomgaOpenAPISubset(t)

	// Guard: fixture must declare all 9 required endpoints plus /pages.
	for _, reqPath := range []string{
		"/api/v1/libraries",
		"/api/v1/series",
		"/api/v1/series/{id}",
		"/api/v1/series/{id}/books",
		"/api/v1/books/{id}",
		"/api/v1/books/{id}/manifest",
		"/api/v1/books/{id}/pages",
		"/api/v1/collections",
		"/api/v1/readlists",
		"/api/v2/authors",
	} {
		if _, ok := doc.Paths[reqPath]; !ok {
			t.Fatalf("komga-openapi-subset.json missing required endpoint %q", reqPath)
		}
	}

	// Negative self-test: validator MUST fail if an array field serializes as null or required field is missing.
	t.Run("ValidatorSelfTest", func(t *testing.T) {
		badSeries := map[string]any{
			"id": "s1", "libraryId": "l1", "name": "Bad", "url": "",
			"created": "2026-01-01T00:00:00Z", "lastModified": "2026-01-01T00:00:00Z", "fileLastModified": "2026-01-01T00:00:00Z",
			"booksCount": float64(1), "booksReadCount": float64(0), "booksUnreadCount": float64(1), "booksInProgressCount": float64(0),
			"metadata": map[string]any{
				"status": "ONGOING", "statusLock": false, "created": "2026-01-01T00:00:00Z", "lastModified": "2026-01-01T00:00:00Z",
				"title": "Bad", "titleLock": false, "titleSort": "Bad", "titleSortLock": false,
				"summary": "", "summaryLock": false, "readingDirection": "", "readingDirectionLock": false,
				"publisher": "", "publisherLock": false, "ageRating": nil, "ageRatingLock": false,
				"language": "", "languageLock": false, "genres": nil, "genresLock": false,
				"tags": nil, "tagsLock": false, "totalBookCount": nil, "totalBookCountLock": false,
				"sharingLabels": []any{}, "sharingLabelsLock": false, "links": []any{}, "linksLock": false,
				"alternateTitles": []any{}, "alternateTitlesLock": false,
			},
			"booksMetadata": map[string]any{
				"authors": nil, "tags": []any{}, "releaseDate": nil,
				"summary": "", "summaryNumber": "", "created": "2026-01-01T00:00:00Z", "lastModified": "2026-01-01T00:00:00Z",
			},
			"deleted": false, "oneshot": false,
		}
		errs := doc.validateValue(badSeries, openAPISchema{Ref: "#/components/schemas/SeriesDto"}, "$")
		if len(errs) < 3 {
			t.Fatalf("expected >= 3 null-array violations (genres, tags, authors), got %v", errs)
		}
	})

	// Spin up full real httpserver with 4 sample classes:
	// 1. Multi-volume series with rich metadata + collection + readlist
	// 2. One-shot single-issue series with empty metadata arrays (verifying [] vs null)
	// 3. Cold unindexed CBZ, EPUB, and PDF books
	// 4. Probed / indexed CBZ, EPUB, and PDF books
	ctx := t.Context()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := database.OpenTestStore(t, filepath.Join(dir, "openapi.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const pass = "OpenAPIContractPass123!"
	if _, err := store.ClaimAdmin(ctx, "owner", pass); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	if err := store.SetSetting(ctx, kobo.SettingAutoPreconvertEnabled, "false"); err != nil {
		t.Fatalf("disable kobo auto preconvert: %v", err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })

	client115 := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	t.Cleanup(wdMgr.Close)
	archSvc := archive.NewServiceWithWebDAV(store, client115, wdMgr, cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := thumbnail.NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatalf("thumbnail.NewWithDataDir: %v", err)
	}
	t.Cleanup(thumbSvc.Close)
	scanMgr := scanner.NewWithWebDAV(store, client115, wdMgr, logger)
	t.Cleanup(scanMgr.Close)

	srv := New(store, client115, scanMgr, cacheMgr, archSvc, thumbSvc, nil, nil, RuntimeInfo{DataDir: dir}, logger).
		WithServices(wdMgr, nil)
	t.Cleanup(srv.Close)

	// Prepare fixture files on disk.
	cbzBytes := makeContractCBZ(t, 2)
	epubBytes := makeComicMangaFixtureEPUB(t, false, false)
	pdfBytes := pdffixture.Blank(2)

	mainRoot := filepath.Join(dir, "main-lib")
	oneshotRoot := filepath.Join(dir, "oneshot-lib")
	writeFixture := func(root, rel string, data []byte) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Sample 1: Multi-volume normal series
	writeFixture(mainRoot, "星海绘本/Vol.01.cbz", cbzBytes)
	writeFixture(mainRoot, "星海绘本/Vol.02.cbz", cbzBytes)
	// Sample 3: Cold unindexed CBZ, EPUB, PDF
	writeFixture(mainRoot, "冷态样本集/Cold01.cbz", cbzBytes)
	writeFixture(mainRoot, "冷态样本集/Cold02.epub", epubBytes)
	writeFixture(mainRoot, "冷态样本集/Cold03.pdf", pdfBytes)
	// Sample 4: Probed / indexed CBZ, EPUB, PDF
	writeFixture(mainRoot, "已探明样本集/Probed01.cbz", cbzBytes)
	writeFixture(mainRoot, "已探明样本集/Probed02.epub", epubBytes)
	writeFixture(mainRoot, "已探明样本集/Probed03.pdf", pdfBytes)
	// Sample 2: One-shot single-issue library (empty metadata arrays!)
	writeFixture(oneshotRoot, "单篇短歌.cbz", cbzBytes)

	mainLib := database.Library{
		ID:           id.Library("local:" + mainRoot),
		Name:         "OpenAPI主漫画库",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:" + mainRoot,
		RootPath:     mainRoot,
		Enabled:      true,
	}
	oneshotLib := database.Library{
		ID:           id.Library("local:" + oneshotRoot),
		Name:         "OpenAPI单篇库",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:" + oneshotRoot,
		RootPath:     oneshotRoot,
		OneShot:      true,
		Enabled:      true,
	}
	for _, lib := range []database.Library{mainLib, oneshotLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.Name, err)
		}
		run, err := scanMgr.StartLibrary(ctx, lib.ID, "manual")
		if err != nil {
			t.Fatalf("StartLibrary(%s): %v", lib.Name, err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := scanMgr.Run(ctx, run.ID)
			if cur.Status == "success" {
				break
			}
			if cur.Status == "failed" {
				t.Fatalf("scan %s failed: %+v", lib.Name, cur)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// Locate seeded series & books.
	allSeries, _, err := store.SeriesPage(ctx, database.SeriesQuery{Unpaged: true})
	if err != nil || len(allSeries) != 4 {
		t.Fatalf("SeriesPage: len=%d err=%v, want 4", len(allSeries), err)
	}
	seriesByName := make(map[string]database.Series, len(allSeries))
	for _, s := range allSeries {
		seriesByName[s.Name] = s
	}
	multiSeries := seriesByName["星海绘本"]
	coldSeries := seriesByName["冷态样本集"]
	probedSeries := seriesByName["已探明样本集"]
	oneshotSeries := seriesByName["单篇短歌"]
	if multiSeries.ID == "" || coldSeries.ID == "" || probedSeries.ID == "" || oneshotSeries.ID == "" {
		t.Fatalf("missing expected series in %v", seriesByName)
	}

	// Populate rich metadata on multiSeries (including authors, tags, genres, links, alternateTitles).
	multiBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: multiSeries.ID, Unpaged: true})
	if err != nil || len(multiBooks) != 2 {
		t.Fatalf("multiBooks: len=%d err=%v", len(multiBooks), err)
	}
	coldBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: coldSeries.ID, Unpaged: true})
	if err != nil || len(coldBooks) != 3 {
		t.Fatalf("coldBooks: len=%d err=%v", len(coldBooks), err)
	}
	probedBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: probedSeries.ID, Unpaged: true})
	if err != nil || len(probedBooks) != 3 {
		t.Fatalf("probedBooks: len=%d err=%v", len(probedBooks), err)
	}
	oneshotBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: oneshotSeries.ID, Unpaged: true})
	if err != nil || len(oneshotBooks) != 1 {
		t.Fatalf("oneshotBooks: len=%d err=%v", len(oneshotBooks), err)
	}

	doReq := func(method, target string, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, body)
		req.Host = "bookshelf.example.test"
		req.RemoteAddr = "127.0.0.1:45555"
		req.SetBasicAuth("owner", pass)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://bookshelf.example.test")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Patch rich metadata on multiSeries (including series authors for /api/v2/authors) + read progress on multiBooks[0].
	patchBody := `{"title":"星海绘本（修订版）","summary":"架空星海绘本合集","publisher":"晴空文库","authors":[{"name":"青空画师","role":"writer"},{"name":"微风上色","role":"colorist"}],"genres":["奇幻","冒险"],"tags":["全年龄","彩绘"],"links":[{"label":"Catalog","url":"https://catalog.example.test/star"}],"alternateTitles":[{"label":"EN","title":"Starlight Picture Book"}]}`
	if rec := doReq(http.MethodPatch, "/api/v1/series/"+multiSeries.PublicID()+"/metadata", strings.NewReader(patchBody)); rec.Code != http.StatusNoContent {
		t.Fatalf("PATCH series metadata status=%d body=%s", rec.Code, rec.Body.String())
	}
	bookMetaPatch := `{"title":"星海绘本 第一卷","authors":[{"name":"青空画师","role":"writer"},{"name":"微风上色","role":"colorist"}],"tags":["首卷"],"links":[{"label":"Notes","url":"https://catalog.example.test/v1"}]}`
	if rec := doReq(http.MethodPatch, "/api/v1/books/"+multiBooks[0].PublicID()+"/metadata", strings.NewReader(bookMetaPatch)); rec.Code != http.StatusNoContent {
		t.Fatalf("PATCH book metadata status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPatch, "/api/v1/books/"+multiBooks[0].PublicID()+"/read-progress", strings.NewReader(`{"page":1,"completed":false}`)); rec.Code != http.StatusNoContent {
		t.Fatalf("PATCH read-progress status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Create populated + empty collections and readlists (to assert both non-empty and empty [] arrays).
	if _, err := store.CreateCollection(ctx, "精选收藏集", true, []string{multiSeries.ID}); err != nil {
		t.Fatalf("CreateCollection(populated): %v", err)
	}
	if _, err := store.CreateCollection(ctx, "空收藏集", false, nil); err != nil {
		t.Fatalf("CreateCollection(empty): %v", err)
	}
	if _, err := store.CreateReadList(ctx, "精选阅读列表", "全年龄阅读单", true, []string{multiBooks[0].ID}); err != nil {
		t.Fatalf("CreateReadList(populated): %v", err)
	}
	if _, err := store.CreateReadList(ctx, "空阅读列表", "", false, nil); err != nil {
		t.Fatalf("CreateReadList(empty): %v", err)
	}

	assertEndpoint := func(contractKey, reqPath string) any {
		t.Helper()
		contract := doc.Paths[contractKey]
		rec := doReq(http.MethodGet, reqPath, nil)
		if rec.Code != contract.ExpectedStatus {
			t.Fatalf("GET %s (contract %s) status=%d want %d body=%s",
				reqPath, contractKey, rec.Code, contract.ExpectedStatus, rec.Body.String())
		}
		var decoded any
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("GET %s invalid JSON: %v\nbody=%s", reqPath, err, rec.Body.String())
		}
		if errs := doc.validateValue(decoded, contract.ResponseSchema, contractKey+"("+reqPath+")"); len(errs) > 0 {
			t.Fatalf("OpenAPI contract mismatch for GET %s:\n  %s\nbody=%s",
				reqPath, strings.Join(errs, "\n  "), rec.Body.String())
		}
		return decoded
	}

	// 1. /api/v1/libraries
	libsRaw := assertEndpoint("/api/v1/libraries", "/api/v1/libraries")
	if len(libsRaw.([]any)) != 2 {
		t.Fatalf("expected 2 libraries, got %d", len(libsRaw.([]any)))
	}

	// 2. /api/v1/series (paged + empty filter result to verify empty page wrapper)
	assertEndpoint("/api/v1/series", "/api/v1/series?page=0&size=20")
	assertEndpoint("/api/v1/series", "/api/v1/series?search=__nonexistent_series_xyz__&page=0&size=20")

	// 3. /api/v1/series/{id} across normal multi-volume & one-shot (empty arrays must be [], not null)
	multiDTO := assertEndpoint("/api/v1/series/{id}", "/api/v1/series/"+multiSeries.PublicID()).(map[string]any)
	if multiDTO["oneshot"] != false {
		t.Fatalf("multiSeries oneshot=%v, want false", multiDTO["oneshot"])
	}
	oneshotDTO := assertEndpoint("/api/v1/series/{id}", "/api/v1/series/"+oneshotSeries.PublicID()).(map[string]any)
	if oneshotDTO["oneshot"] != true {
		t.Fatalf("oneshotSeries oneshot=%v, want true", oneshotDTO["oneshot"])
	}
	// Explicitly assert raw JSON of oneshotSeries has [] (not null) for all array fields.
	oneshotRec := doReq(http.MethodGet, "/api/v1/series/"+oneshotSeries.PublicID(), nil)
	for _, field := range []string{`"tags":[]`, `"genres":[]`, `"links":[]`, `"alternateTitles":[]`, `"sharingLabels":[]`, `"authors":[]`} {
		if !bytes.Contains(oneshotRec.Body.Bytes(), []byte(field)) {
			t.Fatalf("oneshot series JSON missing empty array %s: %s", field, oneshotRec.Body.String())
		}
	}

	// 4. /api/v1/series/{id}/books across normal, one-shot, cold, and probed series
	for _, s := range []database.Series{multiSeries, oneshotSeries, coldSeries, probedSeries} {
		assertEndpoint("/api/v1/series/{id}/books", "/api/v1/series/"+s.PublicID()+"/books?page=0&size=20")
	}

	// 5. /api/v1/books/{id} for cold CBZ / EPUB / PDF (verify cold unindexed state -> pagesCount == 0)
	for _, b := range coldBooks {
		dto := assertEndpoint("/api/v1/books/{id}", "/api/v1/books/"+b.PublicID()).(map[string]any)
		media := dto["media"].(map[string]any)
		if int(media["pagesCount"].(float64)) != 0 {
			t.Fatalf("cold book %s must remain unindexed (pagesCount=0), got %v", b.Name, media["pagesCount"])
		}
		switch {
		case strings.HasSuffix(b.Name, ".pdf"):
			if media["mediaProfile"] != "PDF" {
				t.Fatalf("cold PDF mediaProfile=%v, want PDF", media["mediaProfile"])
			}
		case strings.HasSuffix(b.Name, ".epub"):
			if media["mediaProfile"] != "DIVINA" || media["epubDivinaCompatible"] != true {
				t.Fatalf("cold fixed EPUB media=%v", media)
			}
		}
	}
	// Verify cold books caused zero zip_indexes rows.
	var coldIdx int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&coldIdx); err != nil || coldIdx != 0 {
		t.Fatalf("cold contract checks must leave zip_indexes empty, got count=%d err=%v", coldIdx, err)
	}

	// 6. Probe /api/v1/books/{id}/pages on CBZ, EPUB, and PDF -> validate PageDto & post-probe BookDto!
	for _, b := range probedBooks {
		pages := assertEndpoint("/api/v1/books/{id}/pages", "/api/v1/books/"+b.PublicID()+"/pages").([]any)
		if len(pages) == 0 {
			t.Fatalf("probed book %s returned 0 pages", b.Name)
		}
		dto := assertEndpoint("/api/v1/books/{id}", "/api/v1/books/"+b.PublicID()).(map[string]any)
		media := dto["media"].(map[string]any)
		if int(media["pagesCount"].(float64)) != len(pages) {
			t.Fatalf("probed book %s BookDto.media.pagesCount=%v != len(/pages)=%d", b.Name, media["pagesCount"], len(pages))
		}
	}
	// Also validate BookDto with active readProgress (multiBooks[0]) and empty metadata arrays (oneshotBooks[0]).
	progBookDTO := assertEndpoint("/api/v1/books/{id}", "/api/v1/books/"+multiBooks[0].PublicID()).(map[string]any)
	if progBookDTO["readProgress"] == nil {
		t.Fatalf("expected non-nil readProgress on multiBooks[0]")
	}
	assertEndpoint("/api/v1/books/{id}", "/api/v1/books/"+oneshotBooks[0].PublicID())

	// 7. /api/v1/books/{id}/manifest (documented as unimplemented -> 404 ErrorDto JSON, no 500/HTML)
	assertEndpoint("/api/v1/books/{id}/manifest", "/api/v1/books/"+probedBooks[0].PublicID()+"/manifest")

	// 8. /api/v1/collections (populated + empty collection seriesIds: [] + empty search)
	assertEndpoint("/api/v1/collections", "/api/v1/collections?page=0&size=20")
	assertEndpoint("/api/v1/collections", "/api/v1/collections?search=__nonexistent_col__&page=0&size=20")

	// 9. /api/v1/readlists (populated + empty readlist bookIds: [] + empty search)
	assertEndpoint("/api/v1/readlists", "/api/v1/readlists?page=0&size=20")
	assertEndpoint("/api/v1/readlists", "/api/v1/readlists?search=__nonexistent_rl__&page=0&size=20")

	// 10. /api/v2/authors (populated + empty search)
	authorsPage := assertEndpoint("/api/v2/authors", "/api/v2/authors?page=0&size=20").(map[string]any)
	if len(authorsPage["content"].([]any)) < 2 {
		t.Fatalf("expected >= 2 authors from book metadata, got %v", authorsPage["content"])
	}
	assertEndpoint("/api/v2/authors", "/api/v2/authors?search=__nonexistent_author__&page=0&size=20")
}
