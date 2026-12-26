package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const contractKopluginAPIDir = "../../tests/contracts/koplugin_api"

type kopluginContractManifest struct {
	ContractVersion string `json:"contractVersion"`
	SchemaVersion   string `json:"schemaVersion"`
	KopluginAPI     struct {
		AuthMethods                    []string `json:"authMethods"`
		AllowUnauthenticated           bool     `json:"allowUnauthenticated"`
		Endpoints                      []string `json:"endpoints"`
		CatalogRevisionHeader          string   `json:"catalogRevisionHeader"`
		ReadingDirectionExplicitHeader string   `json:"readingDirectionExplicitHeader"`
		ProgressHeaders                []string `json:"progressHeaders"`
	} `json:"kopluginAPI"`
	RequiredFields map[string][]string `json:"requiredFields"`
	Files          map[string]string   `json:"files"`
}

type kopluginBookshelfGolden struct {
	AuthHeader    string `json:"authHeader"`
	CommonHeaders struct {
		CacheControl                   string `json:"cacheControl"`
		CatalogRevisionHeader          string `json:"catalogRevisionHeader"`
		CatalogRevisionPattern         string `json:"catalogRevisionPattern"`
		ReadingDirectionExplicitHeader string `json:"readingDirectionExplicitHeader"`
	} `json:"commonHeaders"`
	Libraries struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		ItemSample                    map[string]any `json:"itemSample"`
	} `json:"libraries"`
	SeriesPage struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		PageEnvelopeSample            map[string]any `json:"pageEnvelopeSample"`
		ContentSample                 map[string]any `json:"contentSample"`
	} `json:"seriesPage"`
	SeriesDetail struct {
		Endpoint                      string            `json:"endpoint"`
		Method                        string            `json:"method"`
		RequiresCatalogRevisionHeader bool              `json:"requiresCatalogRevisionHeader"`
		RequiredHeaders               map[string]string `json:"requiredHeaders"`
	} `json:"seriesDetail"`
	BooksPage struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		ContentSample                 map[string]any `json:"contentSample"`
		NullableFields                []string       `json:"nullableFields"`
	} `json:"booksPage"`
	BookPages struct {
		Endpoint       string         `json:"endpoint"`
		Method         string         `json:"method"`
		ItemSample     map[string]any `json:"itemSample"`
		NullableFields []string       `json:"nullableFields"`
	} `json:"bookPages"`
	CollectionsPage struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		ContentSample                 map[string]any `json:"contentSample"`
	} `json:"collectionsPage"`
	ReadListsPage struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		ContentSample                 map[string]any `json:"contentSample"`
	} `json:"readlistsPage"`
	ContinueReading struct {
		Endpoint                      string         `json:"endpoint"`
		Method                        string         `json:"method"`
		RequiresCatalogRevisionHeader bool           `json:"requiresCatalogRevisionHeader"`
		ResponseSample                map[string]any `json:"responseSample"`
		ItemSample                    map[string]any `json:"itemSample"`
	} `json:"continueReading"`
}

type kopluginReadProgressCase struct {
	Name                   string            `json:"name"`
	Method                 string            `json:"method"`
	Path                   string            `json:"path"`
	RequestHeaders         map[string]string `json:"requestHeaders,omitempty"`
	RequestBody            map[string]any    `json:"requestBody,omitempty"`
	ExpectedStatus         int               `json:"expectedStatus"`
	ExpectNullBody         bool              `json:"expectNullBody,omitempty"`
	ExpectedPage           *int              `json:"expectedPage,omitempty"`
	ExpectedCompleted      *bool             `json:"expectedCompleted,omitempty"`
	ExpectProgressDTOShape bool              `json:"expectProgressDtoShape,omitempty"`
	ExpectUpdatedAtHeader  *bool             `json:"expectUpdatedAtHeader,omitempty"`
	ExpectStaleHeader      *bool             `json:"expectStaleHeader,omitempty"`
	ExpectedErrorCode      string            `json:"expectedErrorCode,omitempty"`
	RequiredHeaders        map[string]string `json:"requiredHeaders,omitempty"`
}

type kopluginReadProgressGolden struct {
	Endpoints struct {
		GetReadProgress    string `json:"getReadProgress"`
		PatchReadProgress  string `json:"patchReadProgress"`
		DeleteReadProgress string `json:"deleteReadProgress"`
		NextBook           string `json:"nextBook"`
		PreviousBook       string `json:"previousBook"`
	} `json:"endpoints"`
	Headers struct {
		OrderHeader             string `json:"orderHeader"`
		OrderPattern            string `json:"orderPattern"`
		BaselineUpdatedAtHeader string `json:"baselineUpdatedAtHeader"`
		ClientUpdatedAtHeader   string `json:"clientUpdatedAtHeader"`
		UpdatedAtResponseHeader string `json:"updatedAtResponseHeader"`
		StaleResponseHeader     string `json:"staleResponseHeader"`
	} `json:"headers"`
	ErrorEnvelope struct {
		CodeField    string `json:"codeField"`
		MessageField string `json:"messageField"`
	} `json:"errorEnvelope"`
	ProgressDTOSample map[string]any             `json:"progressDtoSample"`
	Cases             []kopluginReadProgressCase `json:"cases"`
}

func readKopluginContractFile(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join(contractKopluginAPIDir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read koplugin_api fixture %s: %v", p, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("koplugin_api fixture %s must end with trailing newline", name)
	}
	return raw
}

// assertJSONSuperset verifies that actual contains every field in expectedSample with
// matching JSON value kinds (object/array/string/number/bool), while permitting extra
// forward-compatible fields on actual.
func assertJSONSuperset(t *testing.T, label, path string, actual, expectedSample any) {
	t.Helper()
	display := path
	if display == "" {
		display = "<root>"
	}
	switch want := expectedSample.(type) {
	case map[string]any:
		gotMap, ok := actual.(map[string]any)
		if !ok {
			t.Fatalf("%s %s: got %T, want JSON object", label, display, actual)
		}
		keys := make([]string, 0, len(want))
		for k := range want {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val, exists := gotMap[k]
			if !exists {
				t.Fatalf("%s %s: missing required contract field %q", label, display, k)
			}
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			assertJSONSuperset(t, label, childPath, val, want[k])
		}
	case []any:
		if _, ok := actual.([]any); !ok {
			t.Fatalf("%s %s: got %T, want JSON array", label, display, actual)
		}
	default:
		if want == nil {
			return
		}
		if actual == nil {
			t.Fatalf("%s %s: got null, want %T", label, display, want)
		}
		if reflect.TypeOf(actual) != reflect.TypeOf(want) {
			t.Fatalf("%s %s: type mismatch got=%T (%v) want=%T", label, display, actual, actual, want)
		}
	}
}

func assertJSONFieldKeysExist(t *testing.T, label string, obj map[string]any, dottedPaths []string) {
	t.Helper()
	for _, dotPath := range dottedPaths {
		parts := strings.Split(dotPath, ".")
		var cur any = obj
		for i, part := range parts {
			m, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s: field %q parent %q is not a JSON object", label, dotPath, strings.Join(parts[:i], "."))
			}
			val, exists := m[part]
			if !exists {
				t.Fatalf("%s: missing nullable contract key %q", label, dotPath)
			}
			cur = val
		}
	}
}

func TestKopluginAPIContractManifestIntegrityAndZeroPrivacy(t *testing.T) {
	t.Parallel()

	manifestRaw := readKopluginContractFile(t, "schema_manifest.json")
	var manifest kopluginContractManifest
	if err := decodeEinkContractStrictJSON(manifestRaw, &manifest); err != nil {
		t.Fatalf("strict decode schema_manifest.json: %v", err)
	}
	if manifest.ContractVersion != "v1.0" || manifest.SchemaVersion != "1.0" {
		t.Fatalf("unexpected contract/schema version: %q / %q", manifest.ContractVersion, manifest.SchemaVersion)
	}
	if manifest.KopluginAPI.AllowUnauthenticated {
		t.Fatalf("kopluginAPI.allowUnauthenticated must be false")
	}
	if manifest.KopluginAPI.CatalogRevisionHeader != "X-FK115-Catalog-Revision" {
		t.Fatalf("catalogRevisionHeader = %q, want X-FK115-Catalog-Revision", manifest.KopluginAPI.CatalogRevisionHeader)
	}

	entries, err := os.ReadDir(contractKopluginAPIDir)
	if err != nil {
		t.Fatalf("read %s: %v", contractKopluginAPIDir, err)
	}
	var diskGolden []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected subdirectory %q in %s", entry.Name(), contractKopluginAPIDir)
		}
		if strings.HasSuffix(entry.Name(), ".golden.json") {
			diskGolden = append(diskGolden, entry.Name())
		}
	}
	sort.Strings(diskGolden)

	wantGolden := []string{
		"bookshelf_dto.golden.json",
		"read_progress_sync.golden.json",
	}
	if !slices.Equal(diskGolden, wantGolden) {
		t.Fatalf("disk golden files = %v, want %v", diskGolden, wantGolden)
	}
	var manifestGolden []string
	for name := range manifest.Files {
		manifestGolden = append(manifestGolden, name)
	}
	sort.Strings(manifestGolden)
	if !slices.Equal(manifestGolden, wantGolden) {
		t.Fatalf("manifest.files keys = %v, want %v", manifestGolden, wantGolden)
	}

	currentBuildVersion := strings.TrimSpace(buildinfo.Version)
	checkZeroPrivacy := func(name string, raw []byte) {
		t.Helper()
		text := string(raw)
		if currentBuildVersion != "" && strings.Contains(text, currentBuildVersion) {
			t.Fatalf("%s must not hardcode buildinfo.Version (%q)", name, currentBuildVersion)
		}
		for _, forbidden := range []string{"/home/", "192.168.", "MAFB-"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s must not contain sensitive literal %q", name, forbidden)
			}
		}
	}
	checkZeroPrivacy("schema_manifest.json", manifestRaw)

	for _, name := range wantGolden {
		raw := readKopluginContractFile(t, name)
		checkZeroPrivacy(name, raw)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := manifest.Files[name]
		if !reContractLowerHex64.MatchString(wantSHA) {
			t.Fatalf("manifest.files[%q] digest %q must be 64 lowercase hex chars", name, wantSHA)
		}
		if gotSHA != wantSHA {
			t.Fatalf("SHA-256 mismatch for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
		assertEinkContractRequiredPaths(t, name, raw, manifest.RequiredFields[name])
	}
}

func TestKopluginAPIContractEndToEndHTTP(t *testing.T) {
	var manifest kopluginContractManifest
	if err := decodeEinkContractStrictJSON(readKopluginContractFile(t, "schema_manifest.json"), &manifest); err != nil {
		t.Fatalf("decode schema_manifest.json: %v", err)
	}
	var shelfGolden kopluginBookshelfGolden
	if err := decodeEinkContractStrictJSON(readKopluginContractFile(t, "bookshelf_dto.golden.json"), &shelfGolden); err != nil {
		t.Fatalf("decode bookshelf_dto.golden.json: %v", err)
	}
	var progGolden kopluginReadProgressGolden
	if err := decodeEinkContractStrictJSON(readKopluginContractFile(t, "read_progress_sync.golden.json"), &progGolden); err != nil {
		t.Fatalf("decode read_progress_sync.golden.json: %v", err)
	}

	catalogRevRe := regexp.MustCompile(shelfGolden.CommonHeaders.CatalogRevisionPattern)

	srv, store, _, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "koplugin-owner", "KopluginOwner123!"); err != nil {
		t.Fatal(err)
	}
	readerUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "koplugin-reader",
		Password:     "KopluginReader123!",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	apiKey, _, err := store.CreateAPIKeyForUser(ctx, readerUser.ID, "koplugin-contract")
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	// Seed a real local library with 1 series, 2 CBZ books (2 PNG pages each), 1 collection, and 1 readlist.
	libRoot := t.TempDir()
	const (
		libID    = "lib-koplugin"
		seriesID = "s-koplugin"
		book1ID  = "b-koplugin-1"
		book2ID  = "b-koplugin-2"
	)
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: libID, Name: "Contract Local Library", ProviderType: database.ProviderLocal, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,'Contract Series','Contract Series',2,?,?,'scan')`, seriesID, libID, seriesID, now, now); err != nil {
		t.Fatal(err)
	}

	pageImg := image.NewRGBA(image.Rect(0, 0, 64, 96))
	draw.Draw(pageImg, pageImg.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(pageImg, image.Rect(8, 8, 56, 88), image.NewUniform(color.RGBA{R: 40, G: 40, B: 40, A: 255}), image.Point{}, draw.Src)
	rawPNG := makeEinkContractPNG(t, pageImg)

	seedBook := func(bookID, fileName string, sortNum int) {
		t.Helper()
		cbz := makeEinkContractCBZ(t, map[string][]byte{
			"001.png": rawPNG,
			"002.png": rawPNG,
		})
		relPath := filepath.Join("Contract Series", fileName)
		fullPath := filepath.Join(libRoot, relPath)
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, cbz, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'',?,?,?, ?,?,'scan')`,
			bookID, seriesID, libID, filepath.ToSlash(relPath), seriesID, fileName, len(cbz), sortNum, now, now); err != nil {
			t.Fatal(err)
		}
	}
	seedBook(book1ID, "Vol.01.cbz", 1)
	seedBook(book2ID, "Vol.02.cbz", 2)

	readerCtx := database.WithUserScope(ctx, readerUser.Scope())
	if _, err := store.CreateCollection(readerCtx, "Contract Collection", false, []string{seriesID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateReadList(readerCtx, "Contract ReadList", "Summary", true, []string{book1ID, book2ID}); err != nil {
		t.Fatal(err)
	}

	doAPI := func(method, reqPath string, headers map[string]string, body any, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		var bodyReader *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, reqPath, bodyReader)
		if authenticated {
			req.Header.Set(shelfGolden.AuthHeader, apiKey)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	assertCatalogRev := func(t *testing.T, label string, rec *httptest.ResponseRecorder) string {
		t.Helper()
		rev := rec.Header().Get(shelfGolden.CommonHeaders.CatalogRevisionHeader)
		if !catalogRevRe.MatchString(rev) {
			t.Fatalf("%s: %s = %q, want match %s", label, shelfGolden.CommonHeaders.CatalogRevisionHeader, rev, shelfGolden.CommonHeaders.CatalogRevisionPattern)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != shelfGolden.CommonHeaders.CacheControl {
			t.Fatalf("%s: Cache-Control = %q, want %q", label, cc, shelfGolden.CommonHeaders.CacheControl)
		}
		return rev
	}

	var resolvedSeriesPubID, resolvedBook1PubID, resolvedBook2PubID string

	// 1. Unauthenticated access must fail closed with 401 and never emit catalog revision header.
	t.Run("unauthenticated_rejected", func(t *testing.T) {
		for _, ep := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/libraries"},
			{http.MethodGet, "/api/v1/series"},
			{http.MethodGet, "/api/v1/books/" + book1ID + "/read-progress"},
		} {
			rec := doAPI(ep.method, ep.path, nil, nil, false)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauth %s %s status=%d, want 401", ep.method, ep.path, rec.Code)
			}
			if hdr := rec.Header().Get(shelfGolden.CommonHeaders.CatalogRevisionHeader); hdr != "" {
				t.Fatalf("unauth %s %s leaked %s=%q", ep.method, ep.path, shelfGolden.CommonHeaders.CatalogRevisionHeader, hdr)
			}
		}
	})

	// 2. Bookshelf / catalog DTO superset checks across all koplugin endpoints.
	t.Run("bookshelf_dto_superset", func(t *testing.T) {
		// GET /api/v1/libraries
		recLibs := doAPI(http.MethodGet, shelfGolden.Libraries.Endpoint, nil, nil, true)
		if recLibs.Code != http.StatusOK {
			t.Fatalf("GET libraries status=%d body=%s", recLibs.Code, recLibs.Body.String())
		}
		revBefore := assertCatalogRev(t, "libraries", recLibs)
		var libs []any
		if err := json.Unmarshal(recLibs.Body.Bytes(), &libs); err != nil || len(libs) == 0 {
			t.Fatalf("decode libraries failed (len=%d err=%v)", len(libs), err)
		}
		assertJSONSuperset(t, "libraries[0]", "", libs[0], shelfGolden.Libraries.ItemSample)

		// GET /api/v1/series
		recSeries := doAPI(http.MethodGet, shelfGolden.SeriesPage.Endpoint+"?page=0&size=20", nil, nil, true)
		if recSeries.Code != http.StatusOK {
			t.Fatalf("GET series status=%d body=%s", recSeries.Code, recSeries.Body.String())
		}
		revAfterSeries := assertCatalogRev(t, "seriesPage", recSeries)
		if revAfterSeries != revBefore {
			t.Fatalf("read-only GET /api/v1/series mutated catalog revision: %s -> %s", revBefore, revAfterSeries)
		}
		var seriesPage map[string]any
		if err := json.Unmarshal(recSeries.Body.Bytes(), &seriesPage); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "seriesPage", "", seriesPage, shelfGolden.SeriesPage.PageEnvelopeSample)
		content := seriesPage["content"].([]any)
		if len(content) != 1 {
			t.Fatalf("seriesPage content len=%d, want 1", len(content))
		}
		assertJSONSuperset(t, "seriesPage.content[0]", "", content[0], shelfGolden.SeriesPage.ContentSample)
		resolvedSeriesPubID = content[0].(map[string]any)["id"].(string)

		// GET /api/v1/series/{seriesId}
		seriesDetailPath := strings.ReplaceAll(shelfGolden.SeriesDetail.Endpoint, "{seriesId}", resolvedSeriesPubID)
		recSeriesDetail := doAPI(http.MethodGet, seriesDetailPath, nil, nil, true)
		if recSeriesDetail.Code != http.StatusOK {
			t.Fatalf("GET seriesDetail status=%d body=%s", recSeriesDetail.Code, recSeriesDetail.Body.String())
		}
		assertCatalogRev(t, "seriesDetail", recSeriesDetail)
		for hdr, wantVal := range shelfGolden.SeriesDetail.RequiredHeaders {
			if got := recSeriesDetail.Header().Get(hdr); got != wantVal {
				t.Fatalf("seriesDetail header %s = %q, want %q", hdr, got, wantVal)
			}
		}
		var seriesDetail map[string]any
		if err := json.Unmarshal(recSeriesDetail.Body.Bytes(), &seriesDetail); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "seriesDetail", "", seriesDetail, shelfGolden.SeriesPage.ContentSample)

		// GET /api/v1/series/{seriesId}/books
		booksPath := strings.ReplaceAll(shelfGolden.BooksPage.Endpoint, "{seriesId}", resolvedSeriesPubID) + "?page=0&size=20"
		recBooks := doAPI(http.MethodGet, booksPath, nil, nil, true)
		if recBooks.Code != http.StatusOK {
			t.Fatalf("GET series books status=%d body=%s", recBooks.Code, recBooks.Body.String())
		}
		assertCatalogRev(t, "booksPage", recBooks)
		var booksPage map[string]any
		if err := json.Unmarshal(recBooks.Body.Bytes(), &booksPage); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "booksPage", "", booksPage, shelfGolden.SeriesPage.PageEnvelopeSample)
		bookItems := booksPage["content"].([]any)
		if len(bookItems) != 2 {
			t.Fatalf("booksPage content len=%d, want 2", len(bookItems))
		}
		book0 := bookItems[0].(map[string]any)
		book1 := bookItems[1].(map[string]any)
		assertJSONSuperset(t, "booksPage.content[0]", "", book0, shelfGolden.BooksPage.ContentSample)
		assertJSONFieldKeysExist(t, "booksPage.content[0]", book0, shelfGolden.BooksPage.NullableFields)
		resolvedBook1PubID = book0["id"].(string)
		resolvedBook2PubID = book1["id"].(string)

		// GET /api/v1/books/{bookId}
		recBookDetail := doAPI(http.MethodGet, "/api/v1/books/"+resolvedBook1PubID, nil, nil, true)
		if recBookDetail.Code != http.StatusOK {
			t.Fatalf("GET book detail status=%d body=%s", recBookDetail.Code, recBookDetail.Body.String())
		}
		assertCatalogRev(t, "bookDetail", recBookDetail)
		var bookDetail map[string]any
		if err := json.Unmarshal(recBookDetail.Body.Bytes(), &bookDetail); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "bookDetail", "", bookDetail, shelfGolden.BooksPage.ContentSample)

		// GET /api/v1/books/{bookId}/pages
		pagesPath := strings.ReplaceAll(shelfGolden.BookPages.Endpoint, "{bookId}", resolvedBook1PubID)
		recPages := doAPI(http.MethodGet, pagesPath, nil, nil, true)
		if recPages.Code != http.StatusOK {
			t.Fatalf("GET book pages status=%d body=%s", recPages.Code, recPages.Body.String())
		}
		if cc := recPages.Header().Get("Cache-Control"); cc != shelfGolden.CommonHeaders.CacheControl {
			t.Fatalf("bookPages Cache-Control = %q, want %q", cc, shelfGolden.CommonHeaders.CacheControl)
		}
		var pages []any
		if err := json.Unmarshal(recPages.Body.Bytes(), &pages); err != nil || len(pages) != 2 {
			t.Fatalf("decode book pages failed (len=%d err=%v)", len(pages), err)
		}
		page0 := pages[0].(map[string]any)
		assertJSONSuperset(t, "bookPages[0]", "", page0, shelfGolden.BookPages.ItemSample)
		assertJSONFieldKeysExist(t, "bookPages[0]", page0, shelfGolden.BookPages.NullableFields)

		// GET /api/v1/collections
		recCols := doAPI(http.MethodGet, shelfGolden.CollectionsPage.Endpoint+"?page=0&size=20", nil, nil, true)
		if recCols.Code != http.StatusOK {
			t.Fatalf("GET collections status=%d body=%s", recCols.Code, recCols.Body.String())
		}
		assertCatalogRev(t, "collectionsPage", recCols)
		var colsPage map[string]any
		if err := json.Unmarshal(recCols.Body.Bytes(), &colsPage); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "collectionsPage", "", colsPage, shelfGolden.SeriesPage.PageEnvelopeSample)
		colItems := colsPage["content"].([]any)
		if len(colItems) != 1 {
			t.Fatalf("collectionsPage content len=%d, want 1", len(colItems))
		}
		assertJSONSuperset(t, "collectionsPage.content[0]", "", colItems[0], shelfGolden.CollectionsPage.ContentSample)

		// GET /api/v1/readlists
		recRLs := doAPI(http.MethodGet, shelfGolden.ReadListsPage.Endpoint+"?page=0&size=20", nil, nil, true)
		if recRLs.Code != http.StatusOK {
			t.Fatalf("GET readlists status=%d body=%s", recRLs.Code, recRLs.Body.String())
		}
		assertCatalogRev(t, "readlistsPage", recRLs)
		var rlsPage map[string]any
		if err := json.Unmarshal(recRLs.Body.Bytes(), &rlsPage); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "readlistsPage", "", rlsPage, shelfGolden.SeriesPage.PageEnvelopeSample)
		rlItems := rlsPage["content"].([]any)
		if len(rlItems) != 1 {
			t.Fatalf("readlistsPage content len=%d, want 1", len(rlItems))
		}
		assertJSONSuperset(t, "readlistsPage.content[0]", "", rlItems[0], shelfGolden.ReadListsPage.ContentSample)
	})

	// 3. Read-progress sync contract cases (monotonic ordering, stale rejection, validation, delete tombstone, continue-reading & siblings).
	t.Run("read_progress_sync_cases", func(t *testing.T) {
		for _, tc := range progGolden.Cases {
			t.Run(tc.Name, func(t *testing.T) {
				reqPath := strings.ReplaceAll(tc.Path, "{book1}", resolvedBook1PubID)
				reqPath = strings.ReplaceAll(reqPath, "{book2}", resolvedBook2PubID)
				rec := doAPI(tc.Method, reqPath, tc.RequestHeaders, tc.RequestBody, true)
				if rec.Code != tc.ExpectedStatus {
					t.Fatalf("%s %s status=%d, want %d (body=%s)", tc.Method, reqPath, rec.Code, tc.ExpectedStatus, rec.Body.String())
				}
				for hdr, wantVal := range tc.RequiredHeaders {
					if got := rec.Header().Get(hdr); got != wantVal {
						t.Fatalf("header %s = %q, want %q", hdr, got, wantVal)
					}
				}
				if tc.ExpectUpdatedAtHeader != nil {
					got := rec.Header().Get(progGolden.Headers.UpdatedAtResponseHeader)
					if *tc.ExpectUpdatedAtHeader {
						if _, err := time.Parse(time.RFC3339Nano, got); err != nil {
							t.Fatalf("expected valid RFC3339Nano %s header, got %q (%v)", progGolden.Headers.UpdatedAtResponseHeader, got, err)
						}
					} else if got != "" {
						t.Fatalf("unexpected %s header %q", progGolden.Headers.UpdatedAtResponseHeader, got)
					}
				}
				if tc.ExpectStaleHeader != nil {
					got := rec.Header().Get(progGolden.Headers.StaleResponseHeader)
					if *tc.ExpectStaleHeader && got != "1" {
						t.Fatalf("expected %s=1, got %q", progGolden.Headers.StaleResponseHeader, got)
					}
					if !*tc.ExpectStaleHeader && got != "" {
						t.Fatalf("unexpected %s=%q", progGolden.Headers.StaleResponseHeader, got)
					}
				}
				if tc.ExpectNullBody {
					if trimmed := strings.TrimSpace(rec.Body.String()); trimmed != "null" {
						t.Fatalf("expected null body, got %q", trimmed)
					}
				}
				if tc.ExpectProgressDTOShape {
					var dto map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
						t.Fatalf("decode progress DTO: %v (body=%s)", err, rec.Body.String())
					}
					assertJSONSuperset(t, tc.Name, "", dto, progGolden.ProgressDTOSample)
					if tc.ExpectedPage != nil && int(dto["page"].(float64)) != *tc.ExpectedPage {
						t.Fatalf("page = %v, want %d", dto["page"], *tc.ExpectedPage)
					}
					if tc.ExpectedCompleted != nil && dto["completed"].(bool) != *tc.ExpectedCompleted {
						t.Fatalf("completed = %v, want %v", dto["completed"], *tc.ExpectedCompleted)
					}
				}
				if tc.ExpectedErrorCode != "" {
					var errObj map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &errObj); err != nil {
						t.Fatalf("decode error JSON: %v", err)
					}
					if gotCode, _ := errObj[progGolden.ErrorEnvelope.CodeField].(string); gotCode != tc.ExpectedErrorCode {
						t.Fatalf("error code (%s) = %q, want %q (body=%s)", progGolden.ErrorEnvelope.CodeField, gotCode, tc.ExpectedErrorCode, rec.Body.String())
					}
					if msg, _ := errObj[progGolden.ErrorEnvelope.MessageField].(string); strings.TrimSpace(msg) == "" {
						t.Fatalf("error message (%s) must be non-empty (body=%s)", progGolden.ErrorEnvelope.MessageField, rec.Body.String())
					}
				}

				// Immediately after patch_in_progress, verify /admin/api/bookshelf/continue-reading DTO superset!
				if tc.Name == "patch_in_progress" {
					recCR := doAPI(http.MethodGet, shelfGolden.ContinueReading.Endpoint+"?size=8", nil, nil, true)
					if recCR.Code != http.StatusOK {
						t.Fatalf("GET continue-reading status=%d body=%s", recCR.Code, recCR.Body.String())
					}
					assertCatalogRev(t, "continueReading", recCR)
					var cr map[string]any
					if err := json.Unmarshal(recCR.Body.Bytes(), &cr); err != nil {
						t.Fatal(err)
					}
					assertJSONSuperset(t, "continueReading", "", cr, shelfGolden.ContinueReading.ResponseSample)
					items := cr["content"].([]any)
					if len(items) != 1 {
						t.Fatalf("continueReading content len=%d, want 1", len(items))
					}
					item0 := items[0].(map[string]any)
					assertJSONSuperset(t, "continueReading.content[0]", "", item0, shelfGolden.ContinueReading.ItemSample)
					assertJSONSuperset(t, "continueReading.content[0].primary", "", item0["primary"], shelfGolden.BooksPage.ContentSample)
					assertJSONSuperset(t, "continueReading.content[0].primary.readProgress", "", item0["primary"].(map[string]any)["readProgress"], progGolden.ProgressDTOSample)
				}
			})
		}

		// Sibling navigation (/next & /previous)
		nextPath := strings.ReplaceAll(progGolden.Endpoints.NextBook, "{bookId}", resolvedBook1PubID)
		recNext := doAPI(http.MethodGet, nextPath, nil, nil, true)
		if recNext.Code != http.StatusOK {
			t.Fatalf("GET next book status=%d body=%s", recNext.Code, recNext.Body.String())
		}
		var nextDTO map[string]any
		if err := json.Unmarshal(recNext.Body.Bytes(), &nextDTO); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "nextBook", "", nextDTO, shelfGolden.BooksPage.ContentSample)
		if nextDTO["id"] != resolvedBook2PubID {
			t.Fatalf("nextBook.id = %v, want %s", nextDTO["id"], resolvedBook2PubID)
		}

		prevPath := strings.ReplaceAll(progGolden.Endpoints.PreviousBook, "{bookId}", resolvedBook2PubID)
		recPrev := doAPI(http.MethodGet, prevPath, nil, nil, true)
		if recPrev.Code != http.StatusOK {
			t.Fatalf("GET previous book status=%d body=%s", recPrev.Code, recPrev.Body.String())
		}
		var prevDTO map[string]any
		if err := json.Unmarshal(recPrev.Body.Bytes(), &prevDTO); err != nil {
			t.Fatal(err)
		}
		assertJSONSuperset(t, "previousBook", "", prevDTO, shelfGolden.BooksPage.ContentSample)
		if prevDTO["id"] != resolvedBook1PubID {
			t.Fatalf("previousBook.id = %v, want %s", prevDTO["id"], resolvedBook1PubID)
		}

		endNextPath := strings.ReplaceAll(progGolden.Endpoints.NextBook, "{bookId}", resolvedBook2PubID)
		recEnd := doAPI(http.MethodGet, endNextPath, nil, nil, true)
		if recEnd.Code != http.StatusNotFound {
			t.Fatalf("GET next at series end status=%d, want 404", recEnd.Code)
		}
		var endErr map[string]any
		if err := json.Unmarshal(recEnd.Body.Bytes(), &endErr); err != nil || endErr[progGolden.ErrorEnvelope.CodeField] != "NOT_FOUND" {
			t.Fatalf("GET next at series end error = %s, want %s=NOT_FOUND", recEnd.Body.String(), progGolden.ErrorEnvelope.CodeField)
		}
	})

	// Self-test that assertJSONSuperset catches missing fields or scalar type drift.
	t.Run("superset_drift_self_test", func(t *testing.T) {
		sample := map[string]any{"id": "x", "nested": map[string]any{"count": float64(1)}}
		if err := checkJSONSupersetErr("", map[string]any{"id": "x", "extra": true, "nested": map[string]any{"count": float64(2), "extra2": "ok"}}, sample); err != nil {
			t.Fatalf("valid superset rejected: %v", err)
		}
		if err := checkJSONSupersetErr("", map[string]any{"id": "x"}, sample); err == nil {
			t.Fatal("expected missing nested object to fail superset check")
		}
		if err := checkJSONSupersetErr("", map[string]any{"id": "x", "nested": map[string]any{"count": "wrong-type"}}, sample); err == nil {
			t.Fatal("expected scalar type drift to fail superset check")
		}
	})
}

func checkJSONSupersetErr(path string, actual, expectedSample any) error {
	display := path
	if display == "" {
		display = "<root>"
	}
	switch want := expectedSample.(type) {
	case map[string]any:
		gotMap, ok := actual.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: got %T, want object", display, actual)
		}
		for k, v := range want {
			gotVal, exists := gotMap[k]
			if !exists {
				return fmt.Errorf("%s: missing %q", display, k)
			}
			child := k
			if path != "" {
				child = path + "." + k
			}
			if err := checkJSONSupersetErr(child, gotVal, v); err != nil {
				return err
			}
		}
	case []any:
		if _, ok := actual.([]any); !ok {
			return fmt.Errorf("%s: got %T, want array", display, actual)
		}
	default:
		if want == nil {
			return nil
		}
		if actual == nil || reflect.TypeOf(actual) != reflect.TypeOf(want) {
			return fmt.Errorf("%s: type mismatch got=%T want=%T", display, actual, want)
		}
	}
	return nil
}
