package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestBookshelfVersionsAndMergedSelectionPreferMostBooks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "bookshelf_versions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "admin", "password123"); err != nil {
		t.Fatal(err)
	}

	unionLib := database.Library{ID: "lib_union", Name: "AAA Union", ProviderType: database.ProviderUnion, RootCID: "union:lib_union", Enabled: true}
	localLib := database.Library{ID: "lib_local", Name: "BBB Local", ProviderType: database.ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true}
	remoteLib := database.Library{ID: "lib_remote", Name: "CCC Remote", ProviderType: database.Provider115, RootCID: "cid_remote", Enabled: true}
	for _, lib := range []database.Library{unionLib, localLib, remoteLib} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	seedSeries := func(libID, seriesID, name string, count int) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES (?,?,?,?,?,?,?,'scan1')`,
			seriesID, libID, seriesID, name, name, now, now); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < count; i++ {
			bookID := seriesID + "_b_" + string(rune('a'+i))
			if _, err := store.DB().ExecContext(ctx,
				`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES (?,?,?,?,?,?,1024,'pk',?,?,?,'scan1')`,
				bookID, seriesID, libID, bookID, seriesID, bookID+".cbz", float64(i+1), now, now); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_sort,updated_at) VALUES (?,?,?,?,?)`,
			seriesID, 4242, "Unified Work", "Unified Work", now); err != nil {
			t.Fatal(err)
		}
	}

	seedSeries(unionLib.ID, "s_union_2", "Edition Union 2v", 2)
	seedSeries(localLib.ID, "s_local_2", "Edition Local 2v", 2)
	seedSeries(remoteLib.ID, "s_remote_5", "Edition Remote 5v", 5)

	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doAuthGet := func(path string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", "password123")
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Merged bookshelf series selects the 5-book edition.
	resp := doAuthGet("/admin/api/bookshelf/series?merge_bangumi=1&size=20")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("merged bookshelf status = %d", resp.StatusCode)
	}
	var page struct {
		TotalElements int `json:"totalElements"`
		Content       []struct {
			ID         string `json:"id"`
			BooksCount int    `json:"booksCount"`
		} `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.TotalElements != 1 || len(page.Content) != 1 || page.Content[0].ID != "s_remote_5" || page.Content[0].BooksCount != 5 {
		t.Fatalf("unexpected merged bookshelf result: %+v", page)
	}

	// 2. Multi-version panel endpoint sorts by booksCount DESC, then union library first.
	vResp := doAuthGet("/admin/api/bookshelf/versions/s_local_2")
	defer vResp.Body.Close()
	if vResp.StatusCode != http.StatusOK {
		t.Fatalf("versions status = %d", vResp.StatusCode)
	}
	var vBody struct {
		Versions []struct {
			ID         string `json:"id"`
			BooksCount int    `json:"booksCount"`
		} `json:"versions"`
	}
	if err := json.NewDecoder(vResp.Body).Decode(&vBody); err != nil {
		t.Fatal(err)
	}
	if len(vBody.Versions) != 3 {
		t.Fatalf("expected 3 versions, got %+v", vBody.Versions)
	}
	wantOrder := []string{"s_remote_5", "s_union_2", "s_local_2"}
	for i, wantID := range wantOrder {
		if vBody.Versions[i].ID != wantID {
			t.Fatalf("versions[%d] = %+v, want %s (full=%+v)", i, vBody.Versions[i], wantID, vBody.Versions)
		}
	}

	// 3. /bgm/{subjectID} redirects to the 5-book edition.
	jResp := doAuthGet("/bgm/4242")
	defer jResp.Body.Close()
	if jResp.StatusCode != http.StatusFound || jResp.Header.Get("Location") != "/series/s_remote_5?versions=1" {
		t.Fatalf("/bgm/4242 status=%d loc=%q, want 302 /series/s_remote_5?versions=1", jResp.StatusCode, jResp.Header.Get("Location"))
	}

	// 4. EffectiveOneShot (one_shot_override=1 & books_count=1) skips multi-version merging.
	seedSeries(localLib.ID, "s_override_1", "Override Single", 1)
	if err := store.SetSeriesOneShotOverride(ctx, "s_override_1", true); err != nil {
		t.Fatal(err)
	}
	vOverrideResp := doAuthGet("/admin/api/bookshelf/versions/s_override_1")
	defer vOverrideResp.Body.Close()
	if vOverrideResp.StatusCode != http.StatusOK {
		t.Fatalf("override versions status = %d", vOverrideResp.StatusCode)
	}
	var vOverrideBody struct {
		Versions []struct {
			ID string `json:"id"`
		} `json:"versions"`
	}
	if err := json.NewDecoder(vOverrideResp.Body).Decode(&vOverrideBody); err != nil {
		t.Fatal(err)
	}
	if len(vOverrideBody.Versions) != 0 {
		t.Fatalf("effective one-shot should return 0 versions, got %+v", vOverrideBody.Versions)
	}
	vListResp := doAuthGet("/admin/api/bookshelf/versions/s_local_2")
	defer vListResp.Body.Close()
	var vListBody struct {
		Versions []struct {
			ID string `json:"id"`
		} `json:"versions"`
	}
	if err := json.NewDecoder(vListResp.Body).Decode(&vListBody); err != nil {
		t.Fatal(err)
	}
	for _, item := range vListBody.Versions {
		if item.ID == "s_override_1" {
			t.Fatalf("effective one-shot s_override_1 leaked into multi-version list: %+v", vListBody.Versions)
		}
	}

	hiddenLib := database.Library{ID: "lib_hidden", Name: "Hidden", RootCID: "cid_hidden"}
	if err := store.UpsertLibrary(ctx, hiddenLib); err != nil {
		t.Fatal(err)
	}
	seedSeries(hiddenLib.ID, "s_hidden", "Hidden edition", 2)
	seedSeries(localLib.ID, "s_adult", "NSFW edition", 2)
	seedSeries(localLib.ID, "s_unrelated", "Another work", 2)
	if _, err := store.DB().ExecContext(ctx, `
UPDATE series_metadata SET is_nsfw=1 WHERE series_id='s_adult';
UPDATE series_metadata SET bgm_subject_id=4243 WHERE series_id='s_unrelated';
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
 ('admin','s_local_2_b_b','s_local_2',4,0,'2026-06-11T00:00:00Z'),
 ('admin','s_remote_5_b_a','s_remote_5',7,1,'2026-06-11T00:00:00Z'),
 ('other','s_union_2_b_a','s_union_2',9,0,'2026-06-12T00:00:00Z'),
 ('admin','s_hidden_b_a','s_hidden',9,0,'2026-06-12T00:00:00Z'),
 ('admin','s_adult_b_a','s_adult',9,0,'2026-06-12T00:00:00Z'),
 ('admin','s_unrelated_b_a','s_unrelated',9,0,'2026-06-12T00:00:00Z'),
 ('admin','s_override_1_b_a','s_override_1',9,0,'2026-06-12T00:00:00Z');
`); err != nil {
		t.Fatal(err)
	}
	type lastRead struct {
		SeriesID  string `json:"seriesId"`
		BookID    string `json:"bookId"`
		Page      int    `json:"page"`
		Completed bool   `json:"completed"`
	}
	for _, tc := range []struct {
		query string
		ids   []string
		last  *lastRead
	}{
		{ids: wantOrder, last: &lastRead{SeriesID: "s_local_2", BookID: "s_local_2_b_b", Page: 4}},
		{query: "?library_id=lib_local", ids: []string{"s_local_2"}},
	} {
		resp := doAuthGet("/admin/api/bookshelf/versions/s_local_2" + tc.query)
		var body struct {
			Versions []struct{ ID string }
			LastRead *lastRead
		}
		err := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("versions%s status = %d, decode error = %v", tc.query, resp.StatusCode, err)
		}
		ids := make([]string, 0, len(body.Versions))
		for _, version := range body.Versions {
			ids = append(ids, version.ID)
		}
		if !slices.Equal(ids, tc.ids) {
			t.Errorf("versions%s = %v, want %v", tc.query, ids, tc.ids)
		}
		if (body.LastRead == nil) != (tc.last == nil) || body.LastRead != nil && *body.LastRead != *tc.last {
			t.Errorf("versions%s lastRead = %+v, want %+v", tc.query, body.LastRead, tc.last)
		}
	}

	t.Run("lastRead rechecks stale version IDs", func(t *testing.T) {
		reader, err := store.CreateUser(ctx, database.CreateUserInput{
			Username: "reader", Password: "fixture-password",
			AllowedLibraryIDs: []string{localLib.ID, remoteLib.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
 (?, 's_local_2_b_a', 's_local_2', 4, 0, '2026-06-12T00:00:00Z'),
 (?, 's_remote_5_b_a', 's_remote_5', 7, 1, '2026-06-11T00:00:00Z')`, reader.ID, reader.ID); err != nil {
			t.Fatal(err)
		}

		args := []any{`["s_local_2","s_remote_5"]`, reader.ID, localLib.ID, remoteLib.ID}
		query := bookshelfVersionsLastReadQuery(2, false, false)
		for _, tc := range []struct {
			name   string
			change string
			args   []any
		}{
			{name: "disabled library", change: "UPDATE libraries SET enabled=0 WHERE id=?", args: []any{localLib.ID}},
			{name: "union member", change: "INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES (?,?,0,?)", args: []any{unionLib.ID, localLib.ID, now}},
			{name: "NSFW series", change: "UPDATE series_metadata SET is_nsfw=1 WHERE series_id='s_local_2'"},
			{name: "personally hidden library", change: "INSERT INTO user_hidden_libraries(user_id,library_id,created_at) VALUES (?,?,?)", args: []any{reader.ID, localLib.ID, now}},
			{name: "revoked library access", change: "DELETE FROM user_library_access WHERE user_id=? AND library_id=?", args: []any{reader.ID, localLib.ID}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tx, err := store.DB().BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				check := func(want lastRead) {
					t.Helper()
					var got lastRead
					err := tx.QueryRowContext(ctx, query, args...).Scan(&got.SeriesID, &got.BookID, &got.Page, &got.Completed)
					if err != nil || got != want {
						t.Fatalf("lastRead = %+v, err = %v, want %+v", got, err, want)
					}
				}
				check(lastRead{SeriesID: "s_local_2", BookID: "s_local_2_b_a", Page: 4})
				if _, err := tx.ExecContext(ctx, tc.change, tc.args...); err != nil {
					t.Fatal(err)
				}
				check(lastRead{SeriesID: "s_remote_5", BookID: "s_remote_5_b_a", Page: 7, Completed: true})
			})
		}
	})
}

func TestBookshelfVersionsQueryPlans(t *testing.T) {
	t.Parallel()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "versions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var stats int
	err = store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name='sqlite_stat1'").Scan(&stats)
	if err != nil || stats != 0 {
		t.Fatalf("expected a fresh database without sqlite_stat1, got %d, %v", stats, err)
	}

	explain := func(query string, args ...any) string {
		t.Helper()
		rows, err := store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(plan, "\n")
	}
	for _, plan := range []string{
		explain(bookshelfVersionsQuery(1, false, false), 4242, "library-a"),
		explain(bookshelfVersionsQuery(2, false, false), 4242, "library-a", "library-b"),
		explain(bookshelfVersionsQuery(2, false, true), 4242, "library-a", "library-b", "library-a"),
	} {
		if !strings.Contains(plan, "idx_series_metadata_bgm_id (bgm_subject_id=?)") || strings.Contains(plan, "idx_series_metadata_nsfw") {
			t.Errorf("unexpected version lookup plan:\n%s", plan)
		}
	}
	plan := explain(bookshelfVersionsLastReadQuery(2, false, false), `["series-a","series-b"]`, "admin", "library-a", "library-b")
	if !strings.Contains(plan, "idx_books_series_") || !strings.Contains(plan, "(user_id=? AND book_id=?)") ||
		strings.Contains(plan, "idx_book_read_progress_updated") {
		t.Errorf("unexpected lastRead plan:\n%s", plan)
	}
}
