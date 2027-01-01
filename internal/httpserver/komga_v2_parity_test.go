package httpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

type parityFixture struct {
	srv      *Server
	store    *database.Store
	handler  http.Handler
	colAdmin string
	rlAdmin  string
	rlReader string
}

func setupKomgaParityFixture(t *testing.T) *parityFixture {
	t.Helper()
	srv, store := newKMReaderTestServer(t, true)
	ctx := t.Context()

	// Ensure admin sees NSFW content so admin vs restricted-user isolation is exercised.
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET allow_nsfw=1, show_nsfw=1 WHERE id='admin'`); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib-a", Name: "Library A", ProviderType: database.ProviderLocal, RootCID: "cid-lib-a", RootPath: t.TempDir(), Enabled: true},
		{ID: "lib-b", Name: "Library B", ProviderType: database.ProviderLocal, RootCID: "cid-lib-b", RootPath: t.TempDir(), Enabled: true},
		{ID: "lib-hidden", Name: "Hidden Library", ProviderType: database.ProviderLocal, RootCID: "cid-lib-hidden", RootPath: t.TempDir(), Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	readerUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "reader1",
		Password:          "ReaderPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-a"},
		AllowNSFW:         false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "emptyuser",
		Password:          "EmptyPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: nil,
		AllowNSFW:         false,
	}); err != nil {
		t.Fatal(err)
	}

	type bookSeed struct {
		id, name, releaseDate string
		pageCount             int
		tags                  []string
	}
	type seriesSeed struct {
		id, libID, name, title, titleSort, lang, pub, releaseDate, updatedAt string
		ageRating                                                            *int
		isNSFW                                                               bool
		genres, tags, labels                                                 []string
		authors                                                              [][2]string
		books                                                                []bookSeed
	}
	intPtr := func(v int) *int { return &v }
	seeds := []seriesSeed{
		{
			id: "s-alpha", libID: "lib-a", name: "Alpha Raw", title: "Alpha Story", titleSort: "Alpha Story",
			lang: "en", pub: "Kodansha", releaseDate: "2020-05-01", updatedAt: "2025-01-01T00:00:00Z",
			ageRating: intPtr(12), genres: []string{"Action", "Comedy"}, tags: []string{"Award"}, labels: []string{"Family", "Public"},
			authors: [][2]string{{"Alice", "writer"}, {"Bob", "penciller"}},
			books: []bookSeed{
				{id: "b-alpha-1", name: "Alpha 01.cbz", pageCount: 10, releaseDate: "2020-05-01", tags: []string{"Vol1Tag"}},
				{id: "b-alpha-2", name: "Alpha 02.cbz", pageCount: 12, releaseDate: "2020-06-01", tags: []string{"Vol2Tag"}},
			},
		},
		{
			id: "s-beta", libID: "lib-a", name: "Beta Raw", title: "beta tale", titleSort: "beta tale",
			lang: "ja", pub: "Shueisha", releaseDate: "2022-03-10", updatedAt: "2025-03-01T00:00:00Z",
			ageRating: intPtr(16), genres: []string{"Drama"}, tags: []string{"Classic"}, labels: []string{"Public"},
			authors: [][2]string{{"Alice", "writer"}, {"Takahashi", "inker"}},
			books:   []bookSeed{{id: "b-beta-1", name: "Beta 01.cbz", pageCount: 20, releaseDate: "2022-03-10", tags: []string{"OneshotTag"}}},
		},
		{
			id: "s-cjk", libID: "lib-a", name: "测试漫画", title: "测试漫画", titleSort: "",
			lang: "zh", pub: "Bilibili", releaseDate: "2021-11-11", updatedAt: "2025-02-01T00:00:00Z",
			ageRating: intPtr(7), genres: []string{"Sci-Fi"}, tags: []string{"Web"}, labels: []string{"CJK"},
			authors: [][2]string{{"張三", "writer"}},
			books:   []bookSeed{{id: "b-cjk-1", name: "CJK 01.cbz", pageCount: 0, releaseDate: "2021-11-11"}},
		},
		{
			id: "s-digit", libID: "lib-a", name: "999 Knights", title: "999 Knights", titleSort: "999 Knights",
			lang: "", pub: "", releaseDate: "2019-08-01", updatedAt: "2024-12-01T00:00:00Z",
			books: []bookSeed{{id: "b-digit-1", name: "999 01.cbz", pageCount: 8, releaseDate: "2019-08-01"}},
		},
		{
			id: "s-nsfw", libID: "lib-a", name: "Zebra Secret", title: "Zebra Secret", titleSort: "Zebra Secret",
			lang: "fr", pub: "NSFWPub", releaseDate: "2024-01-01", updatedAt: "2025-04-01T00:00:00Z",
			ageRating: intPtr(18), isNSFW: true, genres: []string{"NSFWGenre"}, tags: []string{"NSFWTag"}, labels: []string{"AdultOnly"},
			authors: [][2]string{{"SecretAuthor", "colorist"}},
			books:   []bookSeed{{id: "b-nsfw-1", name: "Zebra 01.cbz", pageCount: 15, releaseDate: "2024-01-01", tags: []string{"NSFWBookTag"}}},
		},
		{
			id: "s-libb", libID: "lib-b", name: "Mango LibB", title: "Mango LibB", titleSort: "Mango LibB",
			lang: "de", pub: "LibBPub", releaseDate: "2023-07-07", updatedAt: "2025-05-01T00:00:00Z",
			ageRating: intPtr(15), genres: []string{"LibBGenre"}, tags: []string{"LibBTag"}, labels: []string{"LibBLabel"},
			authors: [][2]string{{"LibBAuthor", "letterer"}},
			books:   []bookSeed{{id: "b-libb-1", name: "Mango 01.cbz", pageCount: 6, releaseDate: "2023-07-07"}},
		},
		{
			id: "s-hidden", libID: "lib-hidden", name: "Hidden Series", title: "Hidden Series", titleSort: "Hidden Series",
			lang: "ru", pub: "HiddenPub", releaseDate: "2018-01-01", updatedAt: "2025-06-01T00:00:00Z",
			ageRating: intPtr(99), genres: []string{"HiddenGenre"}, tags: []string{"HiddenTag"}, labels: []string{"HiddenLabel"},
			authors: [][2]string{{"HiddenAuthor", "editor"}},
			books:   []bookSeed{{id: "b-hidden-1", name: "Hidden 01.cbz", pageCount: 5, releaseDate: "2018-01-01"}},
		},
	}

	mustJSON := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, sd := range seeds {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,sort_modified_at,sort_created_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,?,'scan')`, sd.id, sd.libID, sd.id, sd.name, sd.name, len(sd.books), sd.updatedAt, sd.updatedAt, sd.updatedAt, sd.updatedAt); err != nil {
			t.Fatal(err)
		}
		nsfwInt := 0
		if sd.isNSFW {
			nsfwInt = 1
		}
		var ageArg any
		if sd.ageRating != nil {
			ageArg = *sd.ageRating
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,status,title,title_sort,publisher,language,age_rating,genres_json,tags_json,sharing_labels_json,release_date,is_nsfw,updated_at)
VALUES(?,'ONGOING',?,?,?,?,?,?,?,?,?,?,?)`,
			sd.id, sd.title, sd.titleSort, sd.pub, sd.lang, ageArg,
			mustJSON(sd.genres), mustJSON(sd.tags), mustJSON(sd.labels), sd.releaseDate, nsfwInt, sd.updatedAt); err != nil {
			t.Fatal(err)
		}
		for _, g := range sd.genres {
			if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_genres(series_id,genre) VALUES(?,?)`, sd.id, g); err != nil {
				t.Fatal(err)
			}
		}
		for _, tg := range sd.tags {
			if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_tags(series_id,tag) VALUES(?,?)`, sd.id, tg); err != nil {
				t.Fatal(err)
			}
		}
		for _, a := range sd.authors {
			if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_authors(series_id,name,role) VALUES(?,?,?)`, sd.id, a[0], a[1]); err != nil {
				t.Fatal(err)
			}
		}
		for idx, bk := range sd.books {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,100,'',?,?,?,'scan')`, bk.id, sd.id, sd.libID, sd.id+"/"+bk.name, sd.id, bk.name, float64(idx+1), sd.updatedAt, sd.updatedAt); err != nil {
				t.Fatal(err)
			}
			if bk.pageCount > 0 {
				if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?,'v1',?,'[]',?,?)`, bk.id, bk.pageCount, sd.updatedAt, sd.updatedAt); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,tags_json,release_date,updated_at)
VALUES(?,?,?,?,?)`, bk.id, strings.TrimSuffix(bk.name, ".cbz"), mustJSON(bk.tags), bk.releaseDate, sd.updatedAt); err != nil {
				t.Fatal(err)
			}
			for _, btg := range bk.tags {
				if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_book_tags(series_id,tag) VALUES(?,?)`, sd.id, btg); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	adminCtx := database.WithUserScope(ctx, database.UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	col, err := store.CreateCollection(adminCtx, "Admin Picks", true, []string{"s-alpha", "s-cjk"})
	if err != nil {
		t.Fatal(err)
	}
	rlAdmin, err := store.CreateReadList(adminCtx, "Admin ReadList", "", true, []string{"b-alpha-1", "b-alpha-2", "b-beta-1"})
	if err != nil {
		t.Fatal(err)
	}
	readerCtx := database.WithUserScope(ctx, database.UserScope{UserID: readerUser.ID, AllowedLibraryIDs: []string{"lib-a"}})
	rlReader, err := store.CreateReadList(readerCtx, "Reader ReadList", "", true, []string{"b-alpha-1", "b-beta-1"})
	if err != nil {
		t.Fatal(err)
	}

	return &parityFixture{
		srv:      srv,
		store:    store,
		handler:  srv.Handler(),
		colAdmin: col.ID,
		rlAdmin:  rlAdmin.ID,
		rlReader: rlReader.ID,
	}
}

func (f *parityFixture) do(t *testing.T, method, path, user, pass string, body any, headers ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			rdr = strings.NewReader(v)
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(raw)
		}
	}
	req := httptest.NewRequest(method, path, rdr)
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range headers {
		req.Header.Set(h[0], h[1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func (f *parityFixture) catalogRevision(t *testing.T) int64 {
	t.Helper()
	var rev int64
	if err := f.store.DB().QueryRow(`SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func decodePageStrings(t *testing.T, w *httptest.ResponseRecorder) ([]string, map[string]any) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var obj map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &obj); err != nil {
		t.Fatalf("decode page JSON: %v body=%s", err, w.Body.String())
	}
	if errs := validatePageWrapperInvariants(obj, "$"); len(errs) > 0 {
		t.Fatalf("page wrapper invariant violations: %v", errs)
	}
	rawContent := obj["content"].([]any)
	out := make([]string, len(rawContent))
	for i, item := range rawContent {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("content[%d] want string, got %T (%v)", i, item, item)
		}
		out[i] = s
	}
	return out, obj
}

func TestKomgaParitySeriesLatest(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)
	revBefore := fx.catalogRevision(t)

	// Admin sees all enabled libraries ordered by lastModifiedDate,desc (never hidden).
	w := fx.do(t, http.MethodGet, "/api/v1/series/latest?page=0&size=2", "admin", "AdminPass123!", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /series/latest status=%d body=%s", w.Code, w.Body.String())
	}
	var pageObj map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &pageObj); err != nil {
		t.Fatal(err)
	}
	if errs := validatePageWrapperInvariants(pageObj, "$"); len(errs) > 0 {
		t.Fatalf("page invariants: %v", errs)
	}
	var page struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
		TotalElements int `json:"totalElements"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 6 || len(page.Content) != 2 || page.Content[0].ID != "s-libb" || page.Content[1].ID != "s-nsfw" {
		t.Fatalf("unexpected admin latest page0: total=%d content=%+v", page.TotalElements, page.Content)
	}

	// Unpaged with library_id filter + deleted=true empty.
	wUnpaged := fx.do(t, http.MethodGet, "/api/v1/series/latest?unpaged=true&library_id=lib-a", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wUnpaged.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 5 || len(page.Content) != 5 {
		t.Fatalf("unexpected lib-a unpaged latest: total=%d len=%d", page.TotalElements, len(page.Content))
	}
	wDel := fx.do(t, http.MethodGet, "/api/v1/series/latest?deleted=true", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wDel.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 0 || len(page.Content) != 0 {
		t.Fatalf("deleted=true must return empty page, got %+v", page)
	}

	// Restricted user sees only lib-a non-NSFW series; empty-whitelist user fails closed.
	wReader := fx.do(t, http.MethodGet, "/api/v1/series/latest?unpaged=true", "reader1", "ReaderPass123!", nil)
	if err := json.Unmarshal(wReader.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	gotIDs := make([]string, len(page.Content))
	for i, c := range page.Content {
		gotIDs[i] = c.ID
	}
	if want := []string{"s-beta", "s-cjk", "s-alpha", "s-digit"}; !slices.Equal(gotIDs, want) {
		t.Fatalf("reader1 latest=%v, want %v", gotIDs, want)
	}
	wEmpty := fx.do(t, http.MethodGet, "/api/v1/series/latest", "emptyuser", "EmptyPass123!", nil)
	if err := json.Unmarshal(wEmpty.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 0 {
		t.Fatalf("emptyuser must fail closed, got total=%d", page.TotalElements)
	}
	if fx.catalogRevision(t) != revBefore {
		t.Fatalf("read-only /series/latest bumped catalog revision")
	}
}

func TestKomgaParityAlphabeticalGroups(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)
	revBefore := fx.catalogRevision(t)

	decodeGroups := func(w *httptest.ResponseRecorder) []komgaGroupCountDTO {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if strings.TrimSpace(w.Body.String()) == "null" {
			t.Fatalf("alphabetical-groups must never return null")
		}
		var out []komgaGroupCountDTO
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode groups: %v body=%s", err, w.Body.String())
		}
		return out
	}

	// Admin GET (fast SQL path): # (s-cjk + s-digit), a, b, m, z; hidden excluded.
	gotAdmin := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups", "admin", "AdminPass123!", nil))
	wantAdmin := []komgaGroupCountDTO{{Group: "#", Count: 2}, {Group: "a", Count: 1}, {Group: "b", Count: 1}, {Group: "m", Count: 1}, {Group: "z", Count: 1}}
	if !slices.Equal(gotAdmin, wantAdmin) {
		t.Fatalf("admin groups=%+v, want %+v", gotAdmin, wantAdmin)
	}

	// Restricted reader1 GET: excludes lib-b (m) and NSFW (z).
	gotReader := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups", "reader1", "ReaderPass123!", nil))
	wantReader := []komgaGroupCountDTO{{Group: "#", Count: 2}, {Group: "a", Count: 1}, {Group: "b", Count: 1}}
	if !slices.Equal(gotReader, wantReader) {
		t.Fatalf("reader1 groups=%+v, want %+v", gotReader, wantReader)
	}

	// Empty whitelist returns [] not null.
	if gotEmpty := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups", "emptyuser", "EmptyPass123!", nil)); len(gotEmpty) != 0 {
		t.Fatalf("emptyuser groups=%+v, want empty", gotEmpty)
	}

	// Legacy GET filters: collection_id, genre, release_year, sharing_label, invalid release_year.
	gotCol := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups?collection_id="+fx.colAdmin, "admin", "AdminPass123!", nil))
	if !slices.Equal(gotCol, []komgaGroupCountDTO{{Group: "#", Count: 1}, {Group: "a", Count: 1}}) {
		t.Fatalf("collection groups=%+v", gotCol)
	}
	gotYear := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups?release_year=2020", "admin", "AdminPass123!", nil))
	if !slices.Equal(gotYear, []komgaGroupCountDTO{{Group: "a", Count: 1}}) {
		t.Fatalf("release_year=2020 groups=%+v", gotYear)
	}
	gotBadYear := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups?release_year=abc", "admin", "AdminPass123!", nil))
	if len(gotBadYear) != 0 {
		t.Fatalf("invalid release_year should return empty, got %+v", gotBadYear)
	}
	gotLabel := decodeGroups(fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups?sharing_label=Public", "admin", "AdminPass123!", nil))
	if !slices.Equal(gotLabel, []komgaGroupCountDTO{{Group: "a", Count: 1}, {Group: "b", Count: 1}}) {
		t.Fatalf("sharing_label=Public groups=%+v", gotLabel)
	}

	// POST /api/v1/series/list/alphabetical-groups with condition + fullTextSearch + isolation.
	gotPostAll := decodeGroups(fx.do(t, http.MethodPost, "/api/v1/series/list/alphabetical-groups", "admin", "AdminPass123!", map[string]any{}))
	if !slices.Equal(gotPostAll, wantAdmin) {
		t.Fatalf("POST empty condition groups=%+v, want %+v", gotPostAll, wantAdmin)
	}
	gotPostCond := decodeGroups(fx.do(t, http.MethodPost, "/api/v1/series/list/alphabetical-groups", "admin", "AdminPass123!", map[string]any{
		"condition": map[string]any{"genre": map[string]any{"operator": "is", "value": "Action"}},
	}))
	if !slices.Equal(gotPostCond, []komgaGroupCountDTO{{Group: "a", Count: 1}}) {
		t.Fatalf("POST genre condition groups=%+v", gotPostCond)
	}
	gotPostSearch := decodeGroups(fx.do(t, http.MethodPost, "/api/v1/series/list/alphabetical-groups", "admin", "AdminPass123!", map[string]any{
		"fullTextSearch": "beta",
	}))
	if !slices.Equal(gotPostSearch, []komgaGroupCountDTO{{Group: "b", Count: 1}}) {
		t.Fatalf("POST fullTextSearch groups=%+v", gotPostSearch)
	}
	gotPostForbiddenLib := decodeGroups(fx.do(t, http.MethodPost, "/api/v1/series/list/alphabetical-groups", "reader1", "ReaderPass123!", map[string]any{
		"condition": map[string]any{"libraryId": map[string]any{"operator": "is", "value": "lib-b"}},
	}))
	if len(gotPostForbiddenLib) != 0 {
		t.Fatalf("reader1 filtering unauthorized lib-b must return empty, got %+v", gotPostForbiddenLib)
	}
	if fx.catalogRevision(t) != revBefore {
		t.Fatalf("read-only alphabetical-groups bumped catalog revision")
	}
}

func TestKomgaParityReleaseDatesAndReferentialV2(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)
	revBefore := fx.catalogRevision(t)

	decodeList := func(w *httptest.ResponseRecorder) []string {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if strings.TrimSpace(w.Body.String()) == "null" {
			t.Fatalf("list endpoint returned null")
		}
		var out []string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode list: %v body=%s", err, w.Body.String())
		}
		return out
	}

	// Group 3: v1 release-dates + v2 release-years.
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/series/release-dates", "admin", "AdminPass123!", nil)); !slices.Equal(got, []string{"2019", "2020", "2021", "2022", "2023", "2024"}) {
		t.Fatalf("admin v1 release-dates=%v", got)
	}
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/series/release-dates", "reader1", "ReaderPass123!", nil)); !slices.Equal(got, []string{"2019", "2020", "2021", "2022"}) {
		t.Fatalf("reader1 v1 release-dates=%v", got)
	}
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/series/release-dates?collection_id="+fx.colAdmin, "admin", "AdminPass123!", nil)); !slices.Equal(got, []string{"2020", "2021"}) {
		t.Fatalf("admin collection release-dates=%v", got)
	}
	// Cross-user collection isolation: reader1 passing admin's collection_id must see [].
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/series/release-dates?collection_id="+fx.colAdmin, "reader1", "ReaderPass123!", nil)); len(got) != 0 {
		t.Fatalf("reader1 passing admin collection_id leaked %v", got)
	}
	gotYearsP0, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/series/release-years?page=0&size=2", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotYearsP0, []string{"2019", "2020"}) {
		t.Fatalf("v2 release-years page0=%v", gotYearsP0)
	}
	gotYearsEmpty, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/series/release-years", "emptyuser", "EmptyPass123!", nil))
	if len(gotYearsEmpty) != 0 {
		t.Fatalf("emptyuser v2 release-years=%v", gotYearsEmpty)
	}

	// Group 4: v1 upgrades (languages, authors/roles, sharing-labels) + all v2 referential endpoints.
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/languages", "reader1", "ReaderPass123!", nil)); !slices.Equal(got, []string{"en", "ja", "zh"}) {
		t.Fatalf("reader1 v1 languages=%v", got)
	}
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/sharing-labels", "reader1", "ReaderPass123!", nil)); !slices.Equal(got, []string{"CJK", "Family", "Public"}) {
		t.Fatalf("reader1 v1 sharing-labels=%v", got)
	}
	if got := decodeList(fx.do(t, http.MethodGet, "/api/v1/authors/roles", "reader1", "ReaderPass123!", nil)); !slices.Equal(got, []string{"inker", "penciller", "writer"}) {
		t.Fatalf("reader1 v1 authors/roles=%v", got)
	}

	gotGenres, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/genres?search=act&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotGenres, []string{"Action"}) {
		t.Fatalf("v2 genres search=act=%v", gotGenres)
	}
	gotPubs, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/publishers?collection_id="+fx.colAdmin, "admin", "AdminPass123!", nil))
	if !slices.Equal(gotPubs, []string{"Bilibili", "Kodansha"}) {
		t.Fatalf("v2 publishers collection=%v", gotPubs)
	}
	gotLangs, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/languages?search=J", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotLangs, []string{"ja"}) {
		t.Fatalf("v2 languages search=J=%v", gotLangs)
	}
	gotLabels, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/sharing-labels?search=pub", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotLabels, []string{"Public"}) {
		t.Fatalf("v2 sharing-labels search=pub=%v", gotLabels)
	}

	// v2 tags: SERIES vs BOOK vs BOTH + readlist_id + invalid include=400.
	gotTagsSeries, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/tags?include=SERIES&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotTagsSeries, []string{"Award", "Classic", "Web"}) {
		t.Fatalf("v2 tags include=SERIES=%v", gotTagsSeries)
	}
	gotTagsBookRL, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/tags?include=BOOK&readlist_id="+fx.rlReader, "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotTagsBookRL, []string{"OneshotTag", "Vol1Tag"}) {
		t.Fatalf("v2 tags include=BOOK readlist=%v", gotTagsBookRL)
	}
	if wBadInc := fx.do(t, http.MethodGet, "/api/v2/tags?include=INVALID", "admin", "AdminPass123!", nil); wBadInc.Code != http.StatusBadRequest {
		t.Fatalf("invalid include want 400, got %d", wBadInc.Code)
	}

	// v2 age-ratings: MUST be PageInteger (JSON integers sorted numerically: 7, 12, 16).
	wAges := fx.do(t, http.MethodGet, "/api/v2/age-ratings?unpaged=true", "reader1", "ReaderPass123!", nil)
	if wAges.Code != http.StatusOK {
		t.Fatalf("v2 age-ratings status=%d body=%s", wAges.Code, wAges.Body.String())
	}
	var agePageObj map[string]any
	if err := json.Unmarshal(wAges.Body.Bytes(), &agePageObj); err != nil {
		t.Fatal(err)
	}
	if errs := validatePageWrapperInvariants(agePageObj, "$"); len(errs) > 0 {
		t.Fatalf("v2 age-ratings page invariants: %v", errs)
	}
	var agePage struct {
		Content []int `json:"content"`
	}
	if err := json.Unmarshal(wAges.Body.Bytes(), &agePage); err != nil {
		t.Fatalf("v2 age-ratings content must decode as []int, err=%v body=%s", err, wAges.Body.String())
	}
	if !slices.Equal(agePage.Content, []int{7, 12, 16}) {
		t.Fatalf("reader1 v2 age-ratings=%v, want [7 12 16]", agePage.Content)
	}

	// v2 authors/names (role, series_id, CJK simplified->traditional search) + v2 authors/roles.
	gotAuthRole, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/names?role=writer&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotAuthRole, []string{"Alice", "張三"}) {
		t.Fatalf("v2 authors/names role=writer=%v", gotAuthRole)
	}
	gotAuthCJK, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/names?search=张&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotAuthCJK, []string{"張三"}) {
		t.Fatalf("v2 authors/names CJK folding search=张 got %v, want [張三]", gotAuthCJK)
	}
	gotAuthSeries, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/names?series_id=s-alpha", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotAuthSeries, []string{"Alice", "Bob"}) {
		t.Fatalf("v2 authors/names series_id=s-alpha=%v", gotAuthSeries)
	}
	gotRolesV2, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/roles?series_id=s-beta", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotRolesV2, []string{"inker", "writer"}) {
		t.Fatalf("v2 authors/roles series_id=s-beta=%v", gotRolesV2)
	}

	if fx.catalogRevision(t) != revBefore {
		t.Fatalf("read-only v1/v2 referential endpoints bumped catalog revision")
	}
}

func TestKomgaParityReadListTachiyomiProgress(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)

	getProg := func(rlID, user, pass string) map[string]int {
		t.Helper()
		w := fx.do(t, http.MethodGet, "/api/v1/readlists/"+rlID+"/read-progress/tachiyomi", user, pass, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET readlist tachiyomi status=%d body=%s", w.Code, w.Body.String())
		}
		var out map[string]int
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Initial unread state (3 books).
	p0 := getProg(fx.rlAdmin, "admin", "AdminPass123!")
	if p0["booksCount"] != 3 || p0["booksUnreadCount"] != 3 || p0["booksReadCount"] != 0 || p0["lastReadContinuousIndex"] != 0 {
		t.Fatalf("unexpected initial progress: %+v", p0)
	}

	// 2. Gap test: book 1 completed, book 2 in-progress (page 3), book 3 completed => continuous index must stop at 1.
	for _, step := range []struct {
		bookID string
		body   map[string]any
	}{
		{"b-alpha-1", map[string]any{"completed": true}},
		{"b-alpha-2", map[string]any{"page": 3}},
		{"b-beta-1", map[string]any{"completed": true}},
	} {
		if w := fx.do(t, http.MethodPatch, "/api/v1/books/"+step.bookID+"/read-progress", "admin", "AdminPass123!", step.body); w.Code != http.StatusNoContent {
			t.Fatalf("seed progress %s status=%d", step.bookID, w.Code)
		}
	}
	pGap := getProg(fx.rlAdmin, "admin", "AdminPass123!")
	if pGap["booksReadCount"] != 2 || pGap["booksInProgressCount"] != 1 || pGap["booksUnreadCount"] != 0 || pGap["lastReadContinuousIndex"] != 1 {
		t.Fatalf("unexpected gap progress: %+v", pGap)
	}

	// 3. PUT lastBookRead=2 marks first 2 completed and clears 3rd.
	if w := fx.do(t, http.MethodPut, "/api/v1/readlists/"+fx.rlAdmin+"/read-progress/tachiyomi", "admin", "AdminPass123!", map[string]int{"lastBookRead": 2}); w.Code != http.StatusNoContent {
		t.Fatalf("PUT lastBookRead=2 status=%d body=%s", w.Code, w.Body.String())
	}
	p2 := getProg(fx.rlAdmin, "admin", "AdminPass123!")
	if p2["booksReadCount"] != 2 || p2["booksUnreadCount"] != 1 || p2["booksInProgressCount"] != 0 || p2["lastReadContinuousIndex"] != 2 {
		t.Fatalf("unexpected progress after lastBookRead=2: %+v", p2)
	}

	// 4. PUT lastBookRead=0 clears all.
	if w := fx.do(t, http.MethodPut, "/api/v1/readlists/"+fx.rlAdmin+"/read-progress/tachiyomi", "admin", "AdminPass123!", map[string]int{"lastBookRead": 0}); w.Code != http.StatusNoContent {
		t.Fatalf("PUT lastBookRead=0 status=%d", w.Code)
	}
	pZero := getProg(fx.rlAdmin, "admin", "AdminPass123!")
	if pZero["booksReadCount"] != 0 || pZero["booksUnreadCount"] != 3 || pZero["lastReadContinuousIndex"] != 0 {
		t.Fatalf("unexpected progress after lastBookRead=0: %+v", pZero)
	}

	// 5. Validation errors: missing field, negative, > booksCount.
	for _, bad := range []any{map[string]any{}, map[string]int{"lastBookRead": -1}, map[string]int{"lastBookRead": 4}} {
		if w := fx.do(t, http.MethodPut, "/api/v1/readlists/"+fx.rlAdmin+"/read-progress/tachiyomi", "admin", "AdminPass123!", bad); w.Code != http.StatusBadRequest {
			t.Fatalf("bad body %+v want 400, got %d", bad, w.Code)
		}
	}

	// 6. Cross-user isolation: reader1 cannot read or write admin's readlist, can update own readlist.
	if w := fx.do(t, http.MethodGet, "/api/v1/readlists/"+fx.rlAdmin+"/read-progress/tachiyomi", "reader1", "ReaderPass123!", nil); w.Code != http.StatusNotFound {
		t.Fatalf("reader1 GET admin readlist want 404, got %d", w.Code)
	}
	if w := fx.do(t, http.MethodPut, "/api/v1/readlists/"+fx.rlAdmin+"/read-progress/tachiyomi", "reader1", "ReaderPass123!", map[string]int{"lastBookRead": 1}); w.Code != http.StatusNotFound {
		t.Fatalf("reader1 PUT admin readlist want 404, got %d", w.Code)
	}
	if w := fx.do(t, http.MethodPut, "/api/v1/readlists/"+fx.rlReader+"/read-progress/tachiyomi", "reader1", "ReaderPass123!", map[string]int{"lastBookRead": 1}); w.Code != http.StatusNoContent {
		t.Fatalf("reader1 PUT own readlist want 204, got %d", w.Code)
	}
	if pOwn := getProg(fx.rlReader, "reader1", "ReaderPass123!"); pOwn["booksReadCount"] != 1 || pOwn["lastReadContinuousIndex"] != 1 {
		t.Fatalf("reader1 own readlist progress=%+v", pOwn)
	}
}

func TestKomgaParityBookR2Progression(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)

	// 1. No progress yet => 204 No Content.
	if w := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", nil); w.Code != http.StatusNoContent {
		t.Fatalf("initial GET progression want 204, got %d", w.Code)
	}

	// 2. PUT via position with extra Readium fields (must tolerate unknown fields).
	wPut := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", map[string]any{
		"modified": "2026-06-01T12:00:00Z",
		"device":   map[string]string{"id": "dev-1", "name": "Thorium"},
		"locator": map[string]any{
			"href":      "/api/v1/books/b-alpha-1/pages/4",
			"type":      "image/jpeg",
			"title":     "Ch 1",
			"text":      map[string]string{"highlight": "ignored"},
			"locations": map[string]any{"position": 4, "progression": 0.4, "totalProgression": 0.4, "fragments": []string{"page=4"}},
		},
	}, [2]string{"Content-Type", "application/vnd.readium.progression+json"})
	if wPut.Code != http.StatusNoContent {
		t.Fatalf("PUT progression position=4 status=%d body=%s", wPut.Code, wPut.Body.String())
	}

	// 3. GET returns Readium R2Progression JSON and honors Accept: application/vnd.readium.progression+json.
	wGet := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", nil, [2]string{"Accept", "application/vnd.readium.progression+json"})
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET progression status=%d body=%s", wGet.Code, wGet.Body.String())
	}
	if ct := wGet.Header().Get("Content-Type"); ct != "application/vnd.readium.progression+json" {
		t.Fatalf("Content-Type=%q, want application/vnd.readium.progression+json", ct)
	}
	var got struct {
		Modified string            `json:"modified"`
		Device   map[string]string `json:"device"`
		Locator  struct {
			Href      string `json:"href"`
			Type      string `json:"type"`
			Title     string `json:"title"`
			Locations struct {
				Position         int     `json:"position"`
				Progression      float64 `json:"progression"`
				TotalProgression float64 `json:"totalProgression"`
			} `json:"locations"`
		} `json:"locator"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, got.Modified); err != nil {
		t.Fatalf("modified not RFC3339: %q", got.Modified)
	}
	if got.Device["id"] == "" || got.Locator.Type != "image/jpeg" || got.Locator.Title != "Alpha 01" || got.Locator.Locations.Position != 4 || math.Abs(got.Locator.Locations.TotalProgression-0.4) > 1e-6 {
		t.Fatalf("unexpected R2Progression response: %+v", got)
	}

	// 4. PUT via totalProgression (0.7 -> page 7; 1.0 -> completed) and via href fallback.
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", map[string]any{
		"locator": map[string]any{"href": "/chapter/1", "locations": map[string]any{"totalProgression": 0.7}},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("PUT totalProgression=0.7 status=%d", w.Code)
	}
	wGet7 := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wGet7.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Locator.Locations.Position != 7 {
		t.Fatalf("totalProgression=0.7 mapped to page %d, want 7", got.Locator.Locations.Position)
	}
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", map[string]any{
		"locator": map[string]any{"href": "/api/v1/books/b-alpha-1/pages/3?low_bw=1#frag"},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("PUT href fallback status=%d body=%s", w.Code, w.Body.String())
	}
	wGet3 := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wGet3.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Locator.Locations.Position != 3 {
		t.Fatalf("href fallback mapped to page %d, want 3", got.Locator.Locations.Position)
	}
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", map[string]any{
		"locator": map[string]any{"href": "/end", "locations": map[string]any{"totalProgression": 1.0}},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("PUT totalProgression=1.0 status=%d", w.Code)
	}
	wGetDone := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wGetDone.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Locator.Locations.Position != 10 || got.Locator.Locations.TotalProgression != 1.0 {
		t.Fatalf("completed progression=%+v", got.Locator.Locations)
	}

	// 5. Cold unindexed book (pageCount==0): zero implicit unpack (zip_indexes remains 0).
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-cjk-1/progression", "reader1", "ReaderPass123!", map[string]any{
		"locator": map[string]any{"locations": map[string]any{"position": 2}},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("cold book PUT progression status=%d body=%s", w.Code, w.Body.String())
	}
	wCold := fx.do(t, http.MethodGet, "/api/v1/books/b-cjk-1/progression", "reader1", "ReaderPass123!", nil)
	if wCold.Code != http.StatusOK {
		t.Fatalf("cold book GET progression status=%d", wCold.Code)
	}
	var zipRows int
	if err := fx.store.DB().QueryRow(`SELECT count(*) FROM zip_indexes WHERE book_id='b-cjk-1'`).Scan(&zipRows); err != nil {
		t.Fatal(err)
	}
	if zipRows != 0 {
		t.Fatalf("progression endpoint implicitly unpacked cold archive: zip_indexes=%d", zipRows)
	}

	// 6. Validation errors (400) + direct NaN/Inf/1-page-0% unit checks.
	for _, bad := range []any{
		map[string]any{},
		map[string]any{"modified": "not-a-date", "locator": map[string]any{"locations": map[string]any{"position": 1}}},
		map[string]any{"locator": map[string]any{"locations": map[string]any{"position": 0}}},
		map[string]any{"locator": map[string]any{"locations": map[string]any{"position": 11}}},
		map[string]any{"locator": map[string]any{"locations": map[string]any{"totalProgression": 1.5}}},
		map[string]any{"locator": map[string]any{"locations": map[string]any{"progression": -0.1}}},
		map[string]any{"locator": map[string]any{"href": "/no-page-here"}},
	} {
		if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-1/progression", "admin", "AdminPass123!", bad); w.Code != http.StatusBadRequest {
			t.Fatalf("bad progression %+v want 400, got %d", bad, w.Code)
		}
	}
	for _, badFloat := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		v := badFloat
		if _, _, _, err := resolveR2Location(&r2LocationPayload{TotalProgression: &v}, 10); err == nil {
			t.Fatalf("resolveR2Location accepted non-finite float %v", badFloat)
		}
	}
	zero := 0.0
	page1, done1, matched1, err := resolveR2Location(&r2LocationPayload{TotalProgression: &zero}, 1)
	if err != nil || !matched1 || page1 != 1 || done1 == nil || *done1 {
		t.Fatalf("1-page book at 0%% progression got page=%d done=%v matched=%v err=%v", page1, done1, matched1, err)
	}

	// 7. UserScope / NSFW / hidden library isolation => 404.
	for _, bookID := range []string{"b-nsfw-1", "b-libb-1", "b-hidden-1"} {
		if w := fx.do(t, http.MethodGet, "/api/v1/books/"+bookID+"/progression", "reader1", "ReaderPass123!", nil); w.Code != http.StatusNotFound {
			t.Fatalf("reader1 GET %s progression want 404, got %d", bookID, w.Code)
		}
		if w := fx.do(t, http.MethodPut, "/api/v1/books/"+bookID+"/progression", "reader1", "ReaderPass123!", map[string]any{"locator": map[string]any{"locations": map[string]any{"position": 1}}}); w.Code != http.StatusNotFound {
			t.Fatalf("reader1 PUT %s progression want 404, got %d", bookID, w.Code)
		}
	}

	// 8. Stale modified timestamp must return 409 Conflict and preserve newer progress;
	//    newer modified timestamp succeeds with 204 and advances position.
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-2/progression", "admin", "AdminPass123!", map[string]any{
		"modified": time.Now().UTC().Format(time.RFC3339Nano),
		"locator":  map[string]any{"locations": map[string]any{"position": 8}},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("initial b-alpha-2 PUT progression want 204, got %d body=%s", w.Code, w.Body.String())
	}
	staleMod := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)
	wStale := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-2/progression", "admin", "AdminPass123!", map[string]any{
		"modified": staleMod,
		"locator":  map[string]any{"locations": map[string]any{"position": 2}},
	})
	if wStale.Code != http.StatusConflict {
		t.Fatalf("stale modified PUT progression want 409 Conflict, got %d body=%s", wStale.Code, wStale.Body.String())
	}
	if wStale.Header().Get("X-FK115-Progress-Stale") != "1" {
		t.Fatalf("stale 409 missing X-FK115-Progress-Stale=1 header")
	}
	wCheck := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-2/progression", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wCheck.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Locator.Locations.Position != 8 {
		t.Fatalf("stale PUT overwrote position to %d, want 8", got.Locator.Locations.Position)
	}
	newerMod := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339)
	if w := fx.do(t, http.MethodPut, "/api/v1/books/b-alpha-2/progression", "admin", "AdminPass123!", map[string]any{
		"modified": newerMod,
		"locator":  map[string]any{"locations": map[string]any{"position": 9}},
	}); w.Code != http.StatusNoContent {
		t.Fatalf("newer modified PUT progression want 204, got %d body=%s", w.Code, w.Body.String())
	}
	wCheck2 := fx.do(t, http.MethodGet, "/api/v1/books/b-alpha-2/progression", "admin", "AdminPass123!", nil)
	if err := json.Unmarshal(wCheck2.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Locator.Locations.Position != 9 {
		t.Fatalf("newer PUT did not update position: got %d, want 9", got.Locator.Locations.Position)
	}
}

func TestKomgaParityV2SearchPushdownPast5000AndJsonEachMultiID(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)
	ctx := t.Context()

	// Seed 5,020 distinct genres on s-alpha so tail entries sort past parityRefLimit (5000).
	tx, err := fx.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO series_genres(series_id, genre) VALUES('s-alpha', ?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for i := range 5020 {
		if _, err := stmt.ExecContext(ctx, fmt.Sprintf("gen_%05d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tail := range []string{"zzz_tail_5021", "zzz_50%_literal"} {
		if _, err := stmt.ExecContext(ctx, tail); err != nil {
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Search must push LIKE down to SQL BEFORE LIMIT 5000, finding entries past index 5000.
	gotTail, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/genres?search=ZZZ_TAIL_5021&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotTail, []string{"zzz_tail_5021"}) {
		t.Fatalf("v2 genres tail search past 5000 got %v, want [zzz_tail_5021]", gotTail)
	}
	// LIKE wildcard characters (%) must be escaped literally.
	gotEscaped, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/genres?search="+url.QueryEscape("50%")+"&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotEscaped, []string{"zzz_50%_literal"}) {
		t.Fatalf("v2 genres escaped %% search got %v, want [zzz_50%%_literal]", gotEscaped)
	}

	// Multi-ID json_each filters (series_id, collection_id, readlist_id) work with multiple IDs.
	gotMultiSeriesRoles, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/roles?series_id=s-alpha&series_id=s-beta&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotMultiSeriesRoles, []string{"inker", "penciller", "writer"}) {
		t.Fatalf("v2 authors/roles multi series_id got %v", gotMultiSeriesRoles)
	}
	gotMultiSeriesNames, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/names?series_id=s-alpha&series_id=s-cjk&search="+url.QueryEscape("张")+"&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotMultiSeriesNames, []string{"張三"}) {
		t.Fatalf("v2 authors/names multi series_id + CJK search got %v", gotMultiSeriesNames)
	}
}

func TestKomgaParityPersonalHiddenLibraryExplicitAccess(t *testing.T) {
	t.Parallel()
	fx := setupKomgaParityFixture(t)
	ctx := t.Context()

	reader, _, err := fx.store.UserByUsername(ctx, "reader1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.store.SetUserHiddenLibraries(ctx, reader.ID, []string{"lib-a"}); err != nil {
		t.Fatalf("SetUserHiddenLibraries: %v", err)
	}

	// 1. Unscoped requests exclude personally hidden lib-a.
	for _, ep := range []string{
		"/api/v2/genres?unpaged=true",
		"/api/v2/tags?unpaged=true",
		"/api/v2/publishers?unpaged=true",
		"/api/v2/languages?unpaged=true",
		"/api/v2/authors/names?unpaged=true",
	} {
		got, _ := decodePageStrings(t, fx.do(t, http.MethodGet, ep, "reader1", "ReaderPass123!", nil))
		if len(got) != 0 {
			t.Fatalf("unscoped %s leaked personally hidden lib-a: %v", ep, got)
		}
	}
	wAlphaHidden := fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups", "reader1", "ReaderPass123!", nil)
	if wAlphaHidden.Code != http.StatusOK || strings.TrimSpace(wAlphaHidden.Body.String()) != "[]" {
		t.Fatalf("unscoped alphabetical-groups leaked personally hidden lib-a: %d %s", wAlphaHidden.Code, wAlphaHidden.Body.String())
	}

	// 2. Explicit ?library_id=lib-a accesses authorized personally hidden lib-a cleanly.
	gotGenres, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/genres?library_id=lib-a&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotGenres, []string{"Action", "Comedy", "Drama", "Sci-Fi"}) {
		t.Fatalf("explicit library_id=lib-a genres got %v", gotGenres)
	}
	gotTags, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/tags?library_id=lib-a&include=SERIES&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotTags, []string{"Award", "Classic", "Web"}) {
		t.Fatalf("explicit library_id=lib-a tags got %v", gotTags)
	}
	gotPubs, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/publishers?library_id=lib-a&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotPubs, []string{"Bilibili", "Kodansha", "Shueisha"}) {
		t.Fatalf("explicit library_id=lib-a publishers got %v", gotPubs)
	}
	gotAuth, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/authors/names?library_id=lib-a&unpaged=true", "reader1", "ReaderPass123!", nil))
	if !slices.Equal(gotAuth, []string{"Alice", "Bob", "Takahashi", "張三"}) {
		t.Fatalf("explicit library_id=lib-a authors/names got %v", gotAuth)
	}
	wAges := fx.do(t, http.MethodGet, "/api/v2/age-ratings?library_id=lib-a&unpaged=true", "reader1", "ReaderPass123!", nil)
	var agePage struct {
		Content []int `json:"content"`
	}
	if err := json.Unmarshal(wAges.Body.Bytes(), &agePage); err != nil || !slices.Equal(agePage.Content, []int{7, 12, 16}) {
		t.Fatalf("explicit library_id=lib-a age-ratings = %+v err=%v", agePage.Content, err)
	}
	wAlphaExplicit := fx.do(t, http.MethodGet, "/api/v1/series/alphabetical-groups?library_id=lib-a", "reader1", "ReaderPass123!", nil)
	var groups []komgaGroupCountDTO
	if err := json.Unmarshal(wAlphaExplicit.Body.Bytes(), &groups); err != nil || !slices.Equal(groups, []komgaGroupCountDTO{{Group: "#", Count: 2}, {Group: "a", Count: 1}, {Group: "b", Count: 1}}) {
		t.Fatalf("explicit library_id=lib-a alphabetical-groups = %+v err=%v", groups, err)
	}

	// 3. Unauthorized (lib-b) and admin-disabled (lib-hidden) MUST still fail closed even when explicitly requested.
	for _, badLib := range []string{"lib-b", "lib-hidden"} {
		got, _ := decodePageStrings(t, fx.do(t, http.MethodGet, "/api/v2/genres?library_id="+badLib+"&unpaged=true", "reader1", "ReaderPass123!", nil))
		if len(got) != 0 {
			t.Fatalf("explicit forbidden library_id=%s leaked genres: %v", badLib, got)
		}
	}
}
