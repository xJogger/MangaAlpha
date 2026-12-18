package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestBookshelfFiltersExcludeNSFWAndTop20TagsEndpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "bookshelf_filters.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	// Admin has allow_nsfw=1, show_nsfw=1; create two normal users:
	// - bob: allowNsfw=false, showNsfw=false, allLibraries=true
	// - carol: allowNsfw=true, showNsfw=false, allowedLibraries=[libMain] (cannot access libSecret)
	if _, err := store.SetUserShowNSFW(ctx, database.PrimaryAdminUserID, true); err != nil {
		t.Fatal(err)
	}

	libMain := database.Library{ID: "lib_main", Name: "Main Shelf", ProviderType: database.ProviderLocal, RootCID: "local:/main", RootPath: "/main", Enabled: true}
	libSecret := database.Library{ID: "lib_secret", Name: "Secret Shelf", ProviderType: database.ProviderLocal, RootCID: "local:/secret", RootPath: "/secret", Enabled: true}
	libDisabled := database.Library{ID: "lib_disabled", Name: "Disabled Shelf", ProviderType: database.ProviderLocal, RootCID: "local:/disabled", RootPath: "/disabled", Enabled: false}
	libPhysA := database.Library{ID: "lib_phys_a", Name: "Phys A", ProviderType: database.ProviderLocal, RootCID: "local:/phys_a", RootPath: "/phys_a", Enabled: true}
	libPhysB := database.Library{ID: "lib_phys_b", Name: "Phys B", ProviderType: database.ProviderLocal, RootCID: "local:/phys_b", RootPath: "/phys_b", Enabled: true}
	for _, lib := range []database.Library{libMain, libSecret, libDisabled, libPhysA, libPhysB} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Reload libMain to obtain its canonical 13-char TSID short ID.
	libMainRow, err := store.LibraryBasic(ctx, libMain.ID)
	if err != nil {
		t.Fatal(err)
	}
	libMainShortID := libMainRow.PublicID()
	if libMainShortID == "" || libMainShortID == libMain.ID {
		t.Fatalf("expected 13-char short ID for libMain, got %q", libMainShortID)
	}

	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "bob",
		Password:     "BobPass123!",
		AllLibraries: true,
		AllowNSFW:    false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "carol",
		Password:          "CarolPass123!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{libMain.ID},
		AllowNSFW:         true,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	seedSeries := func(libID, sid, name, relPath string, bgmID any, isNSFW int, ageRating any, genres, seriesTags, bookTags []string, bookNSFW int) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`, sid, libID, sid, name, relPath, now, now); err != nil {
			t.Fatal(err)
		}
		bid := sid + "_b1"
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1024,'',1,?,?,'scan')`, bid, sid, libID, bid, sid, "Vol 01.cbz", now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_sort,is_nsfw,age_rating,updated_at)
VALUES(?,?,?,?,?,?,?)`, sid, bgmID, name, name, isNSFW, ageRating, now); err != nil {
			t.Fatal(err)
		}
		for _, g := range genres {
			if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_genres(series_id,genre) VALUES(?,?)`, sid, g); err != nil {
				t.Fatal(err)
			}
		}
		for _, tg := range seriesTags {
			if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES(?,?)`, sid, tg); err != nil {
				t.Fatal(err)
			}
		}
		if len(bookTags) > 0 || bookNSFW != 0 {
			if _, err := store.DB().ExecContext(ctx, `INSERT INTO book_metadata(book_id,bgm_is_nsfw,updated_at) VALUES(?,?,?)`, bid, bookNSFW, now); err != nil {
				t.Fatal(err)
			}
			for _, bt := range bookTags {
				if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO series_book_tags(series_id,tag) VALUES(?,?)`, sid, bt); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// Main catalog fixtures:
	// - s_combo: genres [科幻, 冒险], tags [恋爱, "Sci-Fi, Action"], book_tags [校园]
	// - s_single: genres [科幻], tags [恋爱], book_tags [机甲]
	// - s_nsfw: is_nsfw=1, genres [禁区类型], tags [里番独占]
	// - s_age18: is_nsfw=0, age_rating=18, genres [悬疑], tags [成人向]
	// - s_book_nsfw: is_nsfw=0, book_metadata.bgm_is_nsfw=1, genres [悬疑], tags [单卷限制]
	seedSeries(libMain.ID, "s_combo", "Work Combo", "work-combo", 5001, 0, 12,
		[]string{"科幻", "冒险"}, []string{"恋爱", "Sci-Fi, Action"}, []string{"校园"}, 0)
	seedSeries(libMain.ID, "s_single", "Work Single", "work-single", 5002, 0, 12,
		[]string{"科幻"}, []string{"恋爱"}, []string{"机甲"}, 0)
	seedSeries(libMain.ID, "s_nsfw", "Work Restricted", "work-restricted", 5003, 1, 18,
		[]string{"禁区类型"}, []string{"里番独占"}, nil, 0)
	seedSeries(libMain.ID, "s_age18", "Work Age18", "work-age18", 5004, 0, 18,
		[]string{"悬疑"}, []string{"成人向"}, nil, 0)
	seedSeries(libMain.ID, "s_book_nsfw", "Work BookNSFW", "work-book-nsfw", 5005, 0, nil,
		[]string{"悬疑"}, []string{"单卷限制"}, nil, 1)
	seedSeries(libSecret.ID, "s_secret", "Work Secret", "work-secret", 5006, 0, nil,
		[]string{"秘密类型"}, []string{"秘密标签"}, nil, 0)
	seedSeries(libDisabled.ID, "s_disabled", "Work Disabled", "work-disabled", 5007, 0, nil,
		[]string{"禁用类型"}, []string{"禁用标签"}, nil, 0)

	// Seed 24 ranked tags ("popular-01".."popular-24") + 1 rare Traditional Chinese tag ("校園生活")
	// ranked #25 (count=1) inside libMain so empty-q Top 20 excludes it while ?q=校园 finds it!
	for i := 1; i <= 24; i++ {
		tagName := fmt.Sprintf("pop-%02d", i)
		// Give each popular tag 2 series so all 24 rank ahead of rank-#25 count=1 tags.
		for copyIdx := 0; copyIdx < 2; copyIdx++ {
			sid := fmt.Sprintf("s_pop_%02d_%d", i, copyIdx)
			seedSeries(libMain.ID, sid, "Pop "+sid, sid, nil, 0, nil, nil, []string{tagName}, nil, 0)
		}
	}
	seedSeries(libMain.ID, "s_rare_trad", "Rare Trad Campus", "rare-trad-campus", nil, 0, nil,
		[]string{"校園喜劇"}, []string{"校園生活", "日常校園物語"}, nil, 0)

	// Union library double-count guard: same work exists in phys_a and phys_b, enrolled in unionLib.
	seedSeries(libPhysA.ID, "s_pa_union", "Union Work", "union-work", 6001, 0, nil,
		[]string{"联合类型"}, []string{"联合专属标签"}, []string{"联合专属标签"}, 0)
	seedSeries(libPhysB.ID, "s_pb_union", "Union Work", "union-work", 6001, 0, nil,
		[]string{"联合类型"}, []string{"联合专属标签"}, nil, 0)
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Bookshelf", true, []string{libPhysA.ID, libPhysB.ID})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var unionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatalf("find union series: %v", err)
	}
	// Ensure union series has the materialized tags & genres too.
	if _, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES(?, '联合专属标签');
INSERT OR IGNORE INTO series_book_tags(series_id,tag) VALUES(?, '联合专属标签');
INSERT OR IGNORE INTO series_genres(series_id,genre) VALUES(?, '联合类型');`, unionSeriesID, unionSeriesID, unionSeriesID); err != nil {
		t.Fatal(err)
	}

	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(user, pass, method, path, body string, wantStatus int) []byte {
		t.Helper()
		var req *http.Request
		var err error
		if body != "" {
			req, err = http.NewRequest(method, ts.URL+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req, err = http.NewRequest(method, ts.URL+path, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(user, pass)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatalf("%s %s decode error (status=%d): %v", method, path, resp.StatusCode, err)
		}
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s status=%d, want %d, body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
		}
		return raw
	}

	seriesNames := func(user, pass, path string) []string {
		t.Helper()
		raw := doReq(user, pass, http.MethodGet, path, "", http.StatusOK)
		var page struct {
			Content       []struct{ Name string } `json:"content"`
			TotalElements int64                   `json:"totalElements"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(page.Content))
		for i, c := range page.Content {
			names[i] = c.Name
		}
		slices.Sort(names)
		return names
	}

	readCatalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	revBefore := readCatalogRev()

	// 1. Multi-select include genre_all / tag_all (AND + CJK Trad<->Simp + comma-containing tag) on BOTH /api/v1/series & /admin/api/bookshelf/series.
	for _, base := range []string{"/api/v1/series", "/admin/api/bookshelf/series?merge_bangumi=1"} {
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		// tag_all AND + Trad -> Simp (戀愛 -> 恋爱, 校園 -> 校园 book tag)
		q := url.Values{}
		q.Add("tag_all", "戀愛")
		q.Add("tag_all", "校園")
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Combo"}) {
			t.Fatalf("%s tag_all(戀愛 AND 校園) = %v, want [Work Combo]", base, got)
		}

		// Comma-containing tag_all must NOT be split on comma!
		q = url.Values{}
		q.Add("tag_all", "Sci-Fi, Action")
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Combo"}) {
			t.Fatalf("%s tag_all(Sci-Fi, Action) = %v, want [Work Combo]", base, got)
		}

		// genre_all AND + Trad -> Simp (科幻 AND 冒險)
		q = url.Values{}
		q.Add("genre_all", "科幻")
		q.Add("genre_all", "冒險")
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Combo"}) {
			t.Fatalf("%s genre_all(科幻 AND 冒險) = %v, want [Work Combo]", base, got)
		}

		// Legacy Komga v1 OR semantics on genre/tag preserved 100%.
		q = url.Values{}
		q.Add("tag", "校园")
		q.Add("tag", "机甲")
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Combo", "Work Single"}) {
			t.Fatalf("%s legacy tag OR = %v, want [Work Combo, Work Single]", base, got)
		}

		// 2. Multi-select exclude_tag / exclude_genre (book tag + Trad excludes Simp).
		q = url.Values{}
		q.Add("tag_all", "恋爱")
		q.Add("exclude_tag", "機甲") // Trad excludes Simp book tag "机甲"
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Combo"}) {
			t.Fatalf("%s exclude_tag(機甲) = %v, want [Work Combo]", base, got)
		}

		q = url.Values{}
		q.Add("genre_all", "科幻")
		q.Add("exclude_genre", "冒險") // Trad excludes Simp genre "冒险"
		q.Set("size", "50")
		if got := seriesNames("bob", "BobPass123!", base+sep+q.Encode()); !slices.Equal(got, []string{"Work Single"}) {
			t.Fatalf("%s exclude_genre(冒險) = %v, want [Work Single]", base, got)
		}
	}

	// 2b. POST /api/v1/series/list isNot tag & genre via correlated NOT EXISTS.
	postRaw := doReq("bob", "BobPass123!", http.MethodPost, "/api/v1/series/list?size=50", `{
		"condition": {
			"allOf": [
				{"genre": {"is": "科幻"}},
				{"tag": {"isNot": "機甲"}}
			]
		}
	}`, http.StatusOK)
	var postPage struct {
		Content []struct{ Name string } `json:"content"`
	}
	if err := json.Unmarshal(postRaw, &postPage); err != nil {
		t.Fatal(err)
	}
	if len(postPage.Content) != 1 || postPage.Content[0].Name != "Work Combo" {
		t.Fatalf("POST /api/v1/series/list tag isNot = %+v, want [Work Combo]", postPage.Content)
	}

	// 3. NSFW Fail-Closed Redline (bob: allowNsfw=false; carol: allowNsfw=true, showNsfw=false).
	for _, cred := range []struct{ user, pass string }{
		{"bob", "BobPass123!"},
		{"carol", "CarolPass123!"},
	} {
		// ?nsfw=only / ?nsfw=true -> 0 items
		for _, val := range []string{"only", "true"} {
			if got := seriesNames(cred.user, cred.pass, "/api/v1/series?nsfw="+val+"&size=50"); len(got) != 0 {
				t.Fatalf("%s /api/v1/series?nsfw=%s leaked %v", cred.user, val, got)
			}
			if got := seriesNames(cred.user, cred.pass, "/admin/api/bookshelf/series?nsfw="+val+"&size=50"); len(got) != 0 {
				t.Fatalf("%s /admin/api/bookshelf/series?nsfw=%s leaked %v", cred.user, val, got)
			}
			raw := doReq(cred.user, cred.pass, http.MethodGet, "/admin/api/bookshelf/tags?nsfw="+val, "", http.StatusOK)
			var res database.TaxonomyStatsResult
			if err := json.Unmarshal(raw, &res); err != nil || len(res.Items) != 0 || res.TotalUnique != 0 || res.Truncated {
				t.Fatalf("%s /bookshelf/tags?nsfw=%s = %+v (err=%v), want empty", cred.user, val, res, err)
			}
		}
		// ?nsfw=all -> MUST still exclude NSFW series and NSFW-only tags!
		if got := seriesNames(cred.user, cred.pass, "/api/v1/series?nsfw=all&size=100"); slices.Contains(got, "Work Restricted") {
			t.Fatalf("%s /api/v1/series?nsfw=all leaked NSFW series", cred.user)
		}
		rawTags := doReq(cred.user, cred.pass, http.MethodGet, "/admin/api/bookshelf/tags?nsfw=all&q="+url.QueryEscape("里番"), "", http.StatusOK)
		var tagRes database.TaxonomyStatsResult
		if err := json.Unmarshal(rawTags, &tagRes); err != nil || len(tagRes.Items) != 0 {
			t.Fatalf("%s /bookshelf/tags?nsfw=all leaked NSFW-only tag: %+v", cred.user, tagRes)
		}
		// Invalid ?nsfw= -> 400
		doReq(cred.user, cred.pass, http.MethodGet, "/api/v1/series?nsfw=bogus", "", http.StatusBadRequest)
		doReq(cred.user, cred.pass, http.MethodGet, "/admin/api/bookshelf/tags?nsfw=bogus", "", http.StatusBadRequest)
	}

	// 4. Admin with showNsfw=true: view-level ?nsfw=exclude & ?nsfw=only work WITHOUT changing users.show_nsfw!
	if got := seriesNames("admin", "AdminPass123!", "/api/v1/series?nsfw=only&size=50"); !slices.Equal(got, []string{"Work Restricted"}) {
		t.Fatalf("admin ?nsfw=only = %v, want [Work Restricted]", got)
	}
	if got := seriesNames("admin", "AdminPass123!", "/api/v1/series?nsfw=exclude&size=100"); slices.Contains(got, "Work Restricted") {
		t.Fatalf("admin ?nsfw=exclude leaked Work Restricted")
	}
	adminUser, err := store.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil || !adminUser.ShowNSFW {
		t.Fatalf("view-level ?nsfw= unexpectedly mutated admin users.show_nsfw: %+v, err=%v", adminUser, err)
	}

	// 4b. exclude_tag=NSFW hides is_nsfw=1, age_rating>=18, AND book bgm_is_nsfw=1 even when showNsfw=true!
	afterExcludeNSFW := seriesNames("admin", "AdminPass123!", "/api/v1/series?exclude_tag=NSFW&size=100")
	for _, hidden := range []string{"Work Restricted", "Work Age18", "Work BookNSFW"} {
		if slices.Contains(afterExcludeNSFW, hidden) {
			t.Fatalf("admin exclude_tag=NSFW leaked %q", hidden)
		}
	}
	if !slices.Contains(afterExcludeNSFW, "Work Combo") {
		t.Fatalf("admin exclude_tag=NSFW unexpectedly dropped Work Combo")
	}
	if got := seriesNames("admin", "AdminPass123!", "/api/v1/series?nsfw=only&exclude_tag=nsfw&size=50"); len(got) != 0 {
		t.Fatalf("admin nsfw=only + exclude_tag=nsfw must return 0 items, got %v", got)
	}

	// 5. GET /admin/api/bookshelf/tags & /genres: union anti-double-count, 13-char short library_id, Top 20 & instant CJK search.
	// 5a. Global view: union tag "联合专属标签" MUST have count == 1 (NOT 2 or 3)!
	var unionSearch database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/admin/api/bookshelf/tags?q="+url.QueryEscape("联合专属"), "", http.StatusOK), &unionSearch); err != nil {
		t.Fatal(err)
	}
	if len(unionSearch.Items) != 1 || unionSearch.Items[0].Name != "联合专属标签" || unionSearch.Items[0].Count != 1 {
		t.Fatalf("union global tag stats = %+v, want [{联合专属标签 1}] (no double counting)", unionSearch)
	}
	var unionGenreSearch database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/admin/api/bookshelf/genres?q="+url.QueryEscape("联合"), "", http.StatusOK), &unionGenreSearch); err != nil {
		t.Fatal(err)
	}
	if len(unionGenreSearch.Items) != 1 || unionGenreSearch.Items[0].Count != 1 {
		t.Fatalf("union global genre stats = %+v, want count=1", unionGenreSearch)
	}

	// 5b. Empty q returns Top 20 (truncated=true); rank #25 Traditional tag "校園生活" is NOT in Top 20,
	//     and searching ?q=校园 (Simplified) finds it immediately (and ranks exact/prefix ahead of substring)!
	var top20 database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/admin/api/bookshelf/tags", "", http.StatusOK), &top20); err != nil {
		t.Fatal(err)
	}
	if len(top20.Items) != 20 || !top20.Truncated || top20.TotalUnique < 25 {
		t.Fatalf("global Top 20 tags = len=%d totalUnique=%d truncated=%v", len(top20.Items), top20.TotalUnique, top20.Truncated)
	}
	for _, it := range top20.Items {
		if it.Name == "校園生活" {
			t.Fatalf("rank #25 rare tag 校園生活 unexpectedly appeared in Top 20")
		}
	}

	var cjkSearch database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/admin/api/bookshelf/tags?q="+url.QueryEscape("校园"), "", http.StatusOK), &cjkSearch); err != nil {
		t.Fatal(err)
	}
	// Expected matches in exact > prefix > substring order:
	// 1. "校园" (exact, from s_combo book_tags)
	// 2. "校園生活" (prefix, Trad->Simp)
	// 3. "日常校園物語" (substring, Trad->Simp)
	if len(cjkSearch.Items) != 3 || cjkSearch.TotalUnique != 3 || cjkSearch.Truncated {
		t.Fatalf("CJK tag search ?q=校园 = %+v, want 3 items", cjkSearch)
	}
	if cjkSearch.Items[0].Name != "校园" || cjkSearch.Items[1].Name != "校園生活" || cjkSearch.Items[2].Name != "日常校園物語" {
		t.Fatalf("CJK tag search ranking = %+v, want [校园, 校園生活, 日常校園物語]", cjkSearch.Items)
	}

	// 5c. 13-char short library_id scopes accurately to libMain (excludes libSecret & union tags).
	var libMainTags database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/admin/api/bookshelf/tags?library_id="+url.QueryEscape(libMainShortID)+"&limit=100", "", http.StatusOK), &libMainTags); err != nil {
		t.Fatal(err)
	}
	for _, it := range libMainTags.Items {
		if it.Name == "秘密标签" || it.Name == "联合专属标签" || it.Name == "禁用标签" || it.Name == "里番独占" {
			t.Fatalf("short library_id=%s leaked out-of-scope tag %q", libMainShortID, it.Name)
		}
	}
	if libMainTags.TotalUnique < 25 {
		t.Fatalf("short library_id=%s totalUnique=%d, expected >=25", libMainShortID, libMainTags.TotalUnique)
	}

	// 5d. Unauthorized library (carol requesting libSecret), disabled library, and union physical member fail-closed empty.
	for _, badLib := range []string{libSecret.ID, libDisabled.ID, libPhysA.ID} {
		var emptyRes database.TaxonomyStatsResult
		if err := json.Unmarshal(doReq("carol", "CarolPass123!", http.MethodGet, "/admin/api/bookshelf/tags?library_id="+badLib, "", http.StatusOK), &emptyRes); err != nil {
			t.Fatal(err)
		}
		if len(emptyRes.Items) != 0 || emptyRes.TotalUnique != 0 || emptyRes.Truncated {
			t.Fatalf("carol library_id=%s leaked tags: %+v", badLib, emptyRes)
		}
	}

	// 5e. Admin ?nsfw=only on /bookshelf/tags returns ONLY NSFW tag "里番独占".
	var adminNSFWOnlyTags database.TaxonomyStatsResult
	if err := json.Unmarshal(doReq("admin", "AdminPass123!", http.MethodGet, "/admin/api/bookshelf/tags?nsfw=only", "", http.StatusOK), &adminNSFWOnlyTags); err != nil {
		t.Fatal(err)
	}
	if len(adminNSFWOnlyTags.Items) != 1 || adminNSFWOnlyTags.Items[0].Name != "里番独占" || adminNSFWOnlyTags.Items[0].Count != 1 {
		t.Fatalf("admin /bookshelf/tags?nsfw=only = %+v, want [{里番独占 1}]", adminNSFWOnlyTags)
	}

	// 6. Legacy Komga v1 /api/v1/tags & /api/v1/genres remain plain string[] unchanged!
	var legacyTags []string
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/api/v1/tags", "", http.StatusOK), &legacyTags); err != nil {
		t.Fatalf("GET /api/v1/tags did not return string[]: %v", err)
	}
	if !slices.Contains(legacyTags, "恋爱") || slices.Contains(legacyTags, "里番独占") {
		t.Fatalf("GET /api/v1/tags unexpected content: %v", legacyTags)
	}
	var legacyGenres []string
	if err := json.Unmarshal(doReq("bob", "BobPass123!", http.MethodGet, "/api/v1/genres", "", http.StatusOK), &legacyGenres); err != nil {
		t.Fatalf("GET /api/v1/genres did not return string[]: %v", err)
	}
	if !slices.Contains(legacyGenres, "科幻") || slices.Contains(legacyGenres, "禁区类型") {
		t.Fatalf("GET /api/v1/genres unexpected content: %v", legacyGenres)
	}

	// 7. Read-only GET invariant: shelf_revision.catalog MUST have +0 delta!
	if revAfter := readCatalogRev(); revAfter != revBefore {
		t.Fatalf("read-only filter/taxonomy GETs bumped shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}
}
