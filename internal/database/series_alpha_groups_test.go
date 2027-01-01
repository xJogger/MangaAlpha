package database

import (
	"context"
	"maps"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func TestSeriesAlphabeticalGroupsFilteredAndPlanGate(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	defer restoreDriver()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "alpha-groups.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := t.Context()
	for _, lib := range []Library{
		{ID: "lib-a", Name: "Lib A", ProviderType: ProviderLocal, RootCID: "cid-a", RootPath: dir, Enabled: true},
		{ID: "lib-b", Name: "Lib B", ProviderType: ProviderLocal, RootCID: "cid-b", RootPath: dir, Enabled: true},
		{ID: "lib-off", Name: "Lib Off", ProviderType: ProviderLocal, RootCID: "cid-off", RootPath: dir, Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := "2026-06-01T00:00:00Z"
	type seed struct {
		id, libID, name, title, titleSort, status, genre, releaseDate string
		oneShot, isNSFW                                               int
	}
	seeds := []seed{
		{id: "s-a1", libID: "lib-a", name: "Alpha Raw", title: "Alpha One", titleSort: "Alpha One", status: "ONGOING", genre: "Action", releaseDate: "2020-05-01", oneShot: 0},
		{id: "s-a2", libID: "lib-a", name: "Apex Short", title: "apex short", titleSort: "apex short", status: "ENDED", genre: "Action", releaseDate: "2021-02-01", oneShot: 1},
		{id: "s-b1", libID: "lib-a", name: "Beta Ended", title: "Beta Ended", titleSort: "Beta Ended", status: "ENDED", genre: "Drama", releaseDate: "2022-03-01", oneShot: 0},
		{id: "s-cjk", libID: "lib-a", name: "测试单篇", title: "测试单篇", titleSort: "", status: "ENDED", genre: "Sci-Fi", releaseDate: "2022-08-01", oneShot: 1},
		{id: "s-nsfw", libID: "lib-a", name: "Zebra Adult", title: "Zebra Adult", titleSort: "Zebra Adult", status: "ONGOING", genre: "Action", releaseDate: "2023-01-01", oneShot: 0, isNSFW: 1},
		{id: "s-libb", libID: "lib-b", name: "Mango B", title: "Mango B", titleSort: "Mango B", status: "ONGOING", genre: "Comedy", releaseDate: "2024-01-01", oneShot: 0},
		{id: "s-off", libID: "lib-off", name: "Hidden X", title: "Hidden X", titleSort: "Hidden X", status: "ONGOING", genre: "Action", releaseDate: "2020-01-01", oneShot: 0},
	}
	for _, sd := range seeds {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,?,'scan')`, sd.id, sd.libID, sd.id, sd.name, sd.name, sd.oneShot, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,status,title,title_sort,release_date,is_nsfw,updated_at)
VALUES(?,?,?,?,?,?,?)`, sd.id, sd.status, sd.title, sd.titleSort, sd.releaseDate, sd.isNSFW, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_genres(series_id,genre) VALUES(?,?)`, sd.id, sd.genre); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatal(err)
	}

	adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	safeCtx := WithUserScope(ctx, UserScope{UserID: "reader", AllowedLibraryIDs: []string{"lib-a"}, AllowNSFW: false, ShowNSFW: false})
	hiddenLibCtx := WithUserScope(ctx, UserScope{
		UserID:            "reader-hidden",
		AllowedLibraryIDs: []string{"lib-a", "lib-b"},
		HiddenLibraries:   map[string]struct{}{"lib-a": {}},
	})

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = filepath.ToSlash(dbPath)
	tr := testsqlplan.NewSession(t, cfg)

	trueVal, falseVal := true, false
	cases := []struct {
		name string
		ctx  context.Context
		q    SeriesQuery
		want map[string]int
	}{
		{
			name: "admin unfiltered",
			ctx:  adminCtx,
			q:    SeriesQuery{},
			want: map[string]int{"#": 1, "a": 2, "b": 1, "m": 1, "z": 1},
		},
		{
			name: "safe user excludes nsfw and unauthorized lib",
			ctx:  safeCtx,
			q:    SeriesQuery{},
			want: map[string]int{"#": 1, "a": 2, "b": 1},
		},
		{
			name: "oneshot true filter",
			ctx:  adminCtx,
			q:    SeriesQuery{OneShot: &trueVal},
			want: map[string]int{"#": 1, "a": 1},
		},
		{
			name: "oneshot false filter",
			ctx:  safeCtx,
			q:    SeriesQuery{OneShot: &falseVal},
			want: map[string]int{"a": 1, "b": 1},
		},
		{
			name: "status ENDED filter",
			ctx:  adminCtx,
			q:    SeriesQuery{Statuses: []string{"ENDED"}},
			want: map[string]int{"#": 1, "a": 1, "b": 1},
		},
		{
			name: "status ONGOING filter",
			ctx:  safeCtx,
			q:    SeriesQuery{Statuses: []string{"ONGOING"}},
			want: map[string]int{"a": 1},
		},
		{
			name: "condition genre + releaseDate",
			ctx:  adminCtx,
			q: SeriesQuery{
				Filter: &FilterNode{
					AllOf: []FilterNode{
						{Field: "genre", Op: "is", Value: "Action"},
						{Field: "releasedate", Op: "after", Value: "2020-12-31"},
					},
				},
			},
			want: map[string]int{"a": 1, "z": 1},
		},
		{
			name: "condition oneshot + status",
			ctx:  adminCtx,
			q: SeriesQuery{
				OneShot:  &trueVal,
				Statuses: []string{"ENDED"},
				Filter:   &FilterNode{Field: "genre", Op: "is", Value: "Action"},
			},
			want: map[string]int{"a": 1},
		},
		{
			name: "full text search",
			ctx:  adminCtx,
			q:    SeriesQuery{Search: "Beta"},
			want: map[string]int{"b": 1},
		},
		{
			name: "unscoped excludes personally hidden lib",
			ctx:  hiddenLibCtx,
			q:    SeriesQuery{},
			want: map[string]int{"m": 1},
		},
		{
			name: "explicit library_id accesses authorized personally hidden lib",
			ctx:  hiddenLibCtx,
			q:    SeriesQuery{LibraryIDs: []string{"lib-a"}},
			want: map[string]int{"#": 1, "a": 2, "b": 1},
		},
		{
			name: "explicit disabled library fails closed",
			ctx:  adminCtx,
			q:    SeriesQuery{LibraryIDs: []string{"lib-off"}},
			want: map[string]int{},
		},
	}

	for _, tc := range cases {
		got, err := store.SeriesAlphabeticalGroups(tc.ctx, tc.q)
		if err != nil {
			t.Fatalf("%s: SeriesAlphabeticalGroups error: %v", tc.name, err)
		}
		if !maps.Equal(got, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	tr.AssertNoViolations(t)
}
