package database

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestSeriesQueryIncludeAllExcludeAndNSFWBoundaries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	for _, lib := range []struct {
		id      string
		enabled bool
	}{
		{"lib-a", true},
		{"lib-b", true},
		{"lib-disabled", false},
	} {
		r1aLibrary(t, store, lib.id, lib.enabled)
	}

	now := "2026-01-01T00:00:00Z"
	seedSeries := func(libID, sid, name string, isNSFW int, ageRating any, genres, seriesTags, bookTags []string, bookNSFW int) {
		t.Helper()
		r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`, sid, libID, sid, name, name, now, now)
		bid := sid + "-b1"
		r1aExec(t, store, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1024,'',1,?,?,'scan')`, bid, sid, libID, bid, sid, "Vol 01.cbz", now, now)
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,title_sort,is_nsfw,age_rating,updated_at)
VALUES(?,?,?,?,?,?)`, sid, name, name, isNSFW, ageRating, now)
		for _, g := range genres {
			r1aExec(t, store, `INSERT INTO series_genres(series_id,genre) VALUES(?,?)`, sid, g)
		}
		for _, tg := range seriesTags {
			r1aExec(t, store, `INSERT INTO series_tags(series_id,tag) VALUES(?,?)`, sid, tg)
		}
		if len(bookTags) > 0 || bookNSFW != 0 {
			r1aExec(t, store, `INSERT INTO book_metadata(book_id,bgm_is_nsfw,updated_at) VALUES(?,?,?)`, bid, bookNSFW, now)
			for _, bt := range bookTags {
				r1aExec(t, store, `INSERT INTO series_book_tags(series_id,tag) VALUES(?,?)`, sid, bt)
			}
		}
	}

	seedSeries("lib-a", "s-safe-both", "Safe Both", 0, 12, []string{"科幻", "冒险"}, []string{"恋爱", "Sci-Fi, Action", "★"}, []string{"校园"}, 0)
	seedSeries("lib-a", "s-safe-one", "Safe One", 0, nil, []string{"科幻"}, []string{"恋爱"}, []string{"机甲"}, 0)
	seedSeries("lib-a", "s-age18", "Age18 NonFlagged", 0, 18, []string{"冒险"}, []string{"热血"}, nil, 0)
	seedSeries("lib-a", "s-book-nsfw", "Book NSFW Volume", 0, nil, []string{"冒险"}, []string{"热血"}, nil, 1)
	seedSeries("lib-a", "s-literal-nsfw-tag", "Literal NSFW Tag", 0, nil, []string{"冒险"}, []string{"NSFW"}, nil, 0)
	seedSeries("lib-a", "s-nsfw", "Flagged NSFW", 1, 18, []string{"科幻"}, []string{"恋爱", "里番专属"}, nil, 0)
	seedSeries("lib-b", "s-lib-b", "Lib B Work", 0, nil, []string{"奇幻"}, []string{"校园"}, nil, 0)
	seedSeries("lib-disabled", "s-disabled", "Disabled Work", 0, nil, []string{"科幻"}, []string{"恋爱"}, nil, 0)

	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	adultCtx := WithUserScope(ctx, UserScope{UserID: "adult", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	safeCtx := WithUserScope(ctx, UserScope{UserID: "safe", AllLibraries: true, AllowNSFW: false, ShowNSFW: false})
	showOffCtx := WithUserScope(ctx, UserScope{UserID: "showoff", AllLibraries: true, AllowNSFW: true, ShowNSFW: false})

	queryIDs := func(c context.Context, q SeriesQuery) []string {
		t.Helper()
		q.Size = 50
		items, total, err := store.SeriesPage(c, q)
		if err != nil {
			t.Fatalf("SeriesPage(%+v): %v", q, err)
		}
		if int64(len(items)) != total {
			t.Fatalf("SeriesPage(%+v) len=%d != total=%d", q, len(items), total)
		}
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.ID
		}
		slices.Sort(out)
		return out
	}

	// Warm unfiltered cache first to guarantee filtered queries never collide with unfiltered shelfCache.
	if got := queryIDs(adultCtx, SeriesQuery{}); !slices.Contains(got, "s-nsfw") || len(got) != 7 {
		t.Fatalf("adult unfiltered = %v, want 7 items including s-nsfw", got)
	}
	if got := queryIDs(safeCtx, SeriesQuery{}); slices.Contains(got, "s-nsfw") || len(got) != 6 {
		t.Fatalf("safe unfiltered = %v, want 6 non-nsfw items", got)
	}

	// 1. Multi-select IncludeAllTags (AND) across series_tags + series_book_tags + Trad->Simp folding + comma tag + pure symbol.
	if got := queryIDs(safeCtx, SeriesQuery{IncludeAllTags: []string{"戀愛", "校園"}}); !slices.Equal(got, []string{"s-safe-both"}) {
		t.Fatalf("IncludeAllTags(戀愛 AND 校園) = %v, want [s-safe-both]", got)
	}
	if got := queryIDs(safeCtx, SeriesQuery{IncludeAllTags: []string{"Sci-Fi, Action", "★"}}); !slices.Equal(got, []string{"s-safe-both"}) {
		t.Fatalf("IncludeAllTags(comma + symbol) = %v, want [s-safe-both]", got)
	}
	if got := queryIDs(safeCtx, SeriesQuery{IncludeAllGenres: []string{"科幻", "冒險"}}); !slices.Equal(got, []string{"s-safe-both"}) {
		t.Fatalf("IncludeAllGenres(科幻 AND 冒險) = %v, want [s-safe-both]", got)
	}

	// 2. ExcludeTags & ExcludeGenres (Trad excludes Simp, excludes book tags, pure symbol, ASCII).
	if got := queryIDs(safeCtx, SeriesQuery{
		IncludeAllTags: []string{"戀愛"},
		ExcludeTags:    []string{"機甲"},
	}); !slices.Equal(got, []string{"s-safe-both"}) {
		t.Fatalf("IncludeAllTags(戀愛) + ExcludeTags(機甲) = %v, want [s-safe-both]", got)
	}
	if got := queryIDs(safeCtx, SeriesQuery{
		IncludeAllTags: []string{"戀愛"},
		ExcludeTags:    []string{"★"},
	}); !slices.Equal(got, []string{"s-safe-one"}) {
		t.Fatalf("IncludeAllTags(戀愛) + ExcludeTags(★) = %v, want [s-safe-one]", got)
	}
	if got := queryIDs(safeCtx, SeriesQuery{
		IncludeAllGenres: []string{"科幻"},
		ExcludeGenres:    []string{"冒險"},
	}); !slices.Equal(got, []string{"s-safe-one"}) {
		t.Fatalf("IncludeAllGenres(科幻) + ExcludeGenres(冒險) = %v, want [s-safe-one]", got)
	}

	// 3. DB-layer defense-in-depth fail-closed NSFW boundaries.
	for name, c := range map[string]context.Context{"allowNsfw=false": safeCtx, "showNsfw=false": showOffCtx} {
		if got := queryIDs(c, SeriesQuery{NSFWMode: "only"}); len(got) != 0 {
			t.Fatalf("%s NSFWMode=only leaked %v", name, got)
		}
		if got := queryIDs(c, SeriesQuery{NSFWMode: "all"}); slices.Contains(got, "s-nsfw") {
			t.Fatalf("%s NSFWMode=all leaked s-nsfw: %v", name, got)
		}
	}
	if got := queryIDs(adultCtx, SeriesQuery{NSFWMode: "only"}); !slices.Equal(got, []string{"s-nsfw"}) {
		t.Fatalf("adult NSFWMode=only = %v, want [s-nsfw]", got)
	}
	if got := queryIDs(adultCtx, SeriesQuery{NSFWMode: "exclude"}); slices.Contains(got, "s-nsfw") || len(got) != 6 {
		t.Fatalf("adult NSFWMode=exclude = %v, want 6 non-nsfw items", got)
	}

	// 4. Strong exclude_tag=nsfw semantics: hides is_nsfw=1, age_rating>=18, book bgm_is_nsfw=1, AND literal NSFW tag.
	gotAfterExcludeNSFW := queryIDs(adultCtx, SeriesQuery{ExcludeTags: []string{"NSFW"}})
	for _, forbidden := range []string{"s-nsfw", "s-age18", "s-book-nsfw", "s-literal-nsfw-tag"} {
		if slices.Contains(gotAfterExcludeNSFW, forbidden) {
			t.Fatalf("ExcludeTags=[NSFW] leaked %s: %v", forbidden, gotAfterExcludeNSFW)
		}
	}
	if !slices.Equal(gotAfterExcludeNSFW, []string{"s-lib-b", "s-safe-both", "s-safe-one"}) {
		t.Fatalf("ExcludeTags=[NSFW] = %v, want [s-lib-b s-safe-both s-safe-one]", gotAfterExcludeNSFW)
	}
	if got := queryIDs(adultCtx, SeriesQuery{NSFWMode: "only", ExcludeTags: []string{"nsfw"}}); len(got) != 0 {
		t.Fatalf("NSFWMode=only + ExcludeTags=[nsfw] must be empty, got %v", got)
	}
	if got := queryIDs(adultCtx, SeriesQuery{ExcludeGenres: []string{"nsfw"}}); slices.Contains(got, "s-nsfw") || slices.Contains(got, "s-age18") || slices.Contains(got, "s-book-nsfw") {
		t.Fatalf("ExcludeGenres=[nsfw] leaked NSFW items: %v", got)
	}

	// 5. Sibling sweep: CollectionSeriesPage enforces the exact same fail-closed NSFW + exclude_tag=nsfw boundaries.
	col, err := store.CreateCollection(safeCtx, "Test Col", false, []string{"s-safe-both", "s-nsfw", "s-age18", "s-book-nsfw"})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if items, total, err := store.CollectionSeriesPage(safeCtx, col.ID, SeriesQuery{NSFWMode: "only", Size: 20}, false); err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("CollectionSeriesPage(safeCtx, only) = (%d/%d, %v), want 0", len(items), total, err)
	}
	if items, total, err := store.CollectionSeriesPage(safeCtx, col.ID, SeriesQuery{NSFWMode: "all", Size: 20}, false); err != nil {
		t.Fatalf("CollectionSeriesPage(safeCtx, all): %v", err)
	} else {
		for _, it := range items {
			if it.ID == "s-nsfw" {
				t.Fatalf("CollectionSeriesPage(safeCtx, all) leaked s-nsfw (total=%d)", total)
			}
		}
	}
	if items, total, err := store.CollectionSeriesPage(safeCtx, col.ID, SeriesQuery{ExcludeTags: []string{"nsfw"}, Size: 20}, false); err != nil || total != 1 || len(items) != 1 || items[0].ID != "s-safe-both" {
		t.Fatalf("CollectionSeriesPage(ExcludeTags=nsfw) = (%v/%d, %v), want [s-safe-both]", items, total, err)
	}
}

func TestBookshelfTaxonomyStatsUnionDedupCasingAndPinnedCache(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	for _, id := range []string{"phys-a", "phys-b", "standalone"} {
		r1aLibrary(t, store, id, true)
	}
	insertCatalogSeries(t, store, "phys-a", "pa-work", "Shared Work", make([]catalogBookTime, 1))
	insertCatalogSeries(t, store, "phys-b", "pb-work", "Shared Work", make([]catalogBookTime, 1))
	r1aExec(t, store, `UPDATE series SET relative_path='shared-work' WHERE id IN ('pa-work','pb-work')`)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Shelf", true, []string{"phys-a", "phys-b"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var unionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatalf("lookup union series: %v", err)
	}

	now := "2026-01-01T00:00:00Z"
	// Seed identical tags on BOTH physical members AND the union series; global view must count 1, not 3!
	for _, sid := range []string{"pa-work", "pb-work", unionSeriesID} {
		r1aExec(t, store, `INSERT OR IGNORE INTO series_tags(series_id,tag) VALUES(?, 'Action'), (?, 'union-only')`, sid, sid)
		r1aExec(t, store, `INSERT OR IGNORE INTO series_book_tags(series_id,tag) VALUES(?, 'action')`, sid) // same series cross-table dedup!
		r1aExec(t, store, `INSERT OR IGNORE INTO series_genres(series_id,genre) VALUES(?, 'Adventure')`, sid)
	}

	// Seed 2 additional standalone series so "Action" appears in 2+1=3 series (casing: "Action" x2, "action" x1 -> display "Action").
	for i, casing := range []string{"Action", "action"} {
		sid := fmt.Sprintf("st-%d", i)
		insertCatalogSeries(t, store, "standalone", sid, sid, make([]catalogBookTime, 1))
		r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES(?,?,0,?)`, sid, sid, now)
		r1aExec(t, store, `INSERT INTO series_tags(series_id,tag) VALUES(?,?)`, sid, casing)
	}

	scopeCtx := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true, AllowNSFW: false, ShowNSFW: false})
	tagsRes, err := store.BookshelfTagStats(scopeCtx, BookshelfTaxonomyQuery{})
	if err != nil {
		t.Fatalf("BookshelfTagStats: %v", err)
	}
	byName := make(map[string]int, len(tagsRes.Items))
	for _, it := range tagsRes.Items {
		byName[it.Name] = it.Count
	}
	if byName["union-only"] != 1 {
		t.Fatalf("union-only count = %d, want 1 (must not double-count union physical members): %+v", byName["union-only"], tagsRes.Items)
	}
	if byName["Action"] != 3 {
		t.Fatalf("Action count = %d, want 3 (deduped across series_tags+series_book_tags, dominant casing preserved): %+v", byName["Action"], tagsRes.Items)
	}

	// Verify global default key is pinned and survives 300 ordinary shelf cache insertions.
	rev, err := store.shelfRevision(scopeCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	store.shelf.mu.Lock()
	for i := 0; i < 300; i++ {
		store.shelf.putItem(fmt.Sprintf("series:churn-%d", i), rev, i)
	}
	pinnedKey := "taxonomy:bookshelf_tags|v=" + store.VisibilityCacheKey(scopeCtx)
	_, stillPinned := store.shelf.pinned[pinnedKey]
	store.shelf.mu.Unlock()
	if !stillPinned {
		t.Fatalf("expected global default key %q to remain pinned after 300 ordinary cache writes", pinnedKey)
	}

	// Direct query for a union physical member library must fail-closed empty.
	memberRes, err := store.BookshelfTagStats(scopeCtx, BookshelfTaxonomyQuery{LibraryIDs: []string{"phys-a"}})
	if err != nil || len(memberRes.Items) != 0 || memberRes.TotalUnique != 0 {
		t.Fatalf("physical union member library leaked tags: %+v, err=%v", memberRes, err)
	}
}
