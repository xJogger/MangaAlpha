package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBooksPageCountCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "book-count.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"a", "b", "c"} {
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: id, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	seedV33Book(t, s, "a", "regular", "regular-1")
	seedV33Book(t, s, "a", "regular", "regular-2")
	seedV33Book(t, s, "b", "adult", "adult-1")
	seedV33Book(t, s, "b", "single", "single-1")
	seedV33Book(t, s, "c", "denied", "denied-1")
	execV33(t, s, "INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('adult',1,'')")

	newUser := func(name string, hidden []string, show bool) User {
		t.Helper()
		u, err := s.CreateUser(ctx, CreateUserInput{
			Username: name, Password: "test-password", AllowedLibraryIDs: []string{"a", "b"}, AllowNSFW: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetUserPreferences(ctx, u.ID, &show, &hidden); err != nil {
			t.Fatal(err)
		}
		u, err = s.UserByID(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	hiddenB := newUser("hidden-b", []string{"b"}, false)
	hiddenA := newUser("hidden-a", []string{"a"}, false)
	showAdult := newUser("show-adult", []string{"a"}, true)

	check := func(ctx context.Context, q BookQuery, want int64, wantItems int) {
		t.Helper()
		items, total, err := s.BooksPage(ctx, q)
		if err != nil || total != want || len(items) != wantItems {
			t.Fatalf("user %s query %+v: total=%d items=%d err=%v, want %d/%d",
				UserIDFromContext(ctx), q, total, len(items), err, want, wantItems)
		}
	}
	bCtx := WithUserScope(ctx, hiddenB.Scope())
	aCtx := WithUserScope(ctx, hiddenA.Scope())
	adultCtx := WithUserScope(ctx, showAdult.Scope())
	check(bCtx, BookQuery{Size: 1}, 2, 1)
	check(bCtx, BookQuery{Size: 1}, 2, 1)

	// A sentinel in the warmed entry proves the next page reads the cached count.
	const key = `books-count:[["a"],true,null]`
	s.shelf.mu.Lock()
	entry, found := s.shelf.items[key]
	if found {
		s.shelf.items[key] = shelfCacheEntry{entry.revision, int64(13)}
	}
	s.shelf.mu.Unlock()
	if !found {
		t.Fatal("BooksPage did not cache the resolved count")
	}
	check(bCtx, BookQuery{Size: 2, Page: 1, Sort: "name,desc"}, 13, 0)
	s.shelf.mu.Lock()
	s.shelf.items[key] = entry
	s.shelf.mu.Unlock()

	check(aCtx, BookQuery{}, 1, 1)
	check(adultCtx, BookQuery{}, 2, 2)
	check(bCtx, BookQuery{LibraryIDs: []string{"b", "c"}}, 1, 1)
	check(bCtx, BookQuery{LibraryIDs: []string{"c"}}, 0, 0)
	check(WithUserScope(ctx, UserScope{UserID: "no-libraries"}), BookQuery{}, 0, 0)
	check(adultCtx, BookQuery{LibraryIDs: []string{"b", "a", "b"}}, 4, 4)
	check(adultCtx, BookQuery{LibraryIDs: []string{"a", "b"}}, 4, 4)
	yes, no := true, false
	onlyOneShot := BookQuery{OneShot: &yes}
	regularOnly := BookQuery{OneShot: &no}
	check(aCtx, onlyOneShot, 0, 0)
	check(aCtx, regularOnly, 1, 1)

	seedV33Book(t, s, "a", "regular", "regular-3")
	check(bCtx, BookQuery{}, 3, 3)
	execV33(t, s, "DELETE FROM books WHERE id='regular-3'")
	check(bCtx, BookQuery{}, 2, 2)
	execV33(t, s, "UPDATE series_metadata SET is_nsfw=0 WHERE series_id='adult'")
	check(aCtx, BookQuery{}, 2, 2)
	execV33(t, s, "UPDATE series_metadata SET is_nsfw=1 WHERE series_id='adult'")
	check(aCtx, BookQuery{}, 1, 1)
	if err := s.SetSeriesOneShotOverride(ctx, "single", true); err != nil {
		t.Fatal(err)
	}
	check(aCtx, onlyOneShot, 1, 1)
	check(aCtx, regularOnly, 0, 0)
	seedV33Book(t, s, "b", "single", "single-2")
	check(aCtx, onlyOneShot, 0, 0)
	check(aCtx, regularOnly, 2, 2)
	execV33(t, s, "DELETE FROM books WHERE id='single-2'")
	check(aCtx, onlyOneShot, 1, 1)
	if err := s.SetSeriesOneShotOverride(ctx, "single", false); err != nil {
		t.Fatal(err)
	}
	check(aCtx, onlyOneShot, 0, 0)

	// A reader bypasses both lookup and population while a bulk revision is active.
	check(bCtx, BookQuery{}, 2, 2)
	execV33(t, s, "UPDATE shelf_revision SET bulk_mode=1 WHERE id=1")
	execV33(t, s, "DELETE FROM books WHERE id='regular-1'")
	check(bCtx, BookQuery{}, 1, 1)
	s.shelf.mu.Lock()
	cachedDuringBulk := s.shelf.items[key].value
	s.shelf.mu.Unlock()
	if cachedDuringBulk != int64(2) {
		t.Fatalf("bulk read replaced cached total with %v", cachedDuringBulk)
	}
	execV33(t, s, "UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1")
	check(bCtx, BookQuery{}, 1, 1)
	canceled, cancel := context.WithCancel(bCtx)
	cancel()
	if _, _, err := s.BooksPage(canceled, BookQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled BooksPage: %v", err)
	}
}

func TestUserShowNSFWShelfRevisionMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "preferences.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, s, "lib", "sfw", "sfw-1")
	seedV33Book(t, s, "lib", "nsfw", "nsfw-1")
	execV33(t, s, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('nsfw',1,'')`)

	userA, err := s.CreateUser(ctx, CreateUserInput{Username: "reader-a", Password: "test-password", AllLibraries: true, AllowNSFW: true})
	if err != nil {
		t.Fatal(err)
	}
	userB, err := s.CreateUser(ctx, CreateUserInput{Username: "reader-b", Password: "test-password", AllLibraries: true, AllowNSFW: true})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an older database that still carries deprecated preference triggers.
	execV33(t, s, `CREATE TRIGGER fk115_shelf_users_show_nsfw_update
AFTER UPDATE OF show_nsfw, allow_nsfw ON users
WHEN OLD.show_nsfw IS NOT NEW.show_nsfw OR OLD.allow_nsfw IS NOT NEW.allow_nsfw
BEGIN
  UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1;
END`)
	for range 2 {
		if err := applyMigrations(s.db); err != nil {
			t.Fatal(err)
		}
	}
	var legacyTrigger int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='fk115_shelf_users_show_nsfw_update'`).Scan(&legacyTrigger); err != nil || legacyTrigger != 0 {
		t.Fatalf("deprecated trigger still present: count=%d err=%v", legacyTrigger, err)
	}

	// Warm both users' shelf caches.
	ctxA0 := WithUserScope(ctx, userA.Scope())
	ctxB := WithUserScope(ctx, userB.Scope())
	if _, n, err := s.SeriesPage(ctxA0, SeriesQuery{Size: 20}); err != nil || n != 1 {
		t.Fatalf("userA initial series = %d, %v", n, err)
	}
	if _, n, err := s.SeriesPage(ctxB, SeriesQuery{Size: 20}); err != nil || n != 1 {
		t.Fatalf("userB initial series = %d, %v", n, err)
	}
	// Put a sentinel into userB's cached series page to prove userA's preference toggle does not blow it away.
	keyB := `series:["","",20]|v=` + s.VisibilityCacheKey(ctxB)
	s.shelf.mu.Lock()
	entryB, okB := s.shelf.items[keyB]
	if okB {
		s.shelf.items[keyB] = shelfCacheEntry{entryB.revision, seriesPageResult{total: 77}}
	}
	s.shelf.mu.Unlock()
	if !okB {
		t.Fatalf("expected cached series page for userB (%q)", keyB)
	}

	revision := func() int64 {
		t.Helper()
		rev, err := s.shelfRevision(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		return rev.catalog
	}
	before := revision()
	if _, err := s.SetUserShowNSFW(ctx, userA.ID, true); err != nil {
		t.Fatal(err)
	}
	if after := revision(); after != before {
		t.Fatalf("per-user NSFW toggle bumped global catalog revision %d -> %d", before, after)
	}
	// Toggling userA immediately sees NSFW series via its new VisibilityCacheKey.
	updatedA, err := s.UserByID(ctx, userA.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctxA1 := WithUserScope(ctx, updatedA.Scope())
	if _, n, err := s.SeriesPage(ctxA1, SeriesQuery{Size: 20}); err != nil || n != 2 {
		t.Fatalf("userA after enabling show_nsfw = %d, %v, want 2", n, err)
	}
	// userB's cached sentinel must still be intact (not invalidated by userA's toggle).
	if _, n, err := s.SeriesPage(ctxB, SeriesQuery{Size: 20}); err != nil || n != 77 {
		t.Fatalf("userB cache was unexpectedly invalidated: got total=%d err=%v, want sentinel 77", n, err)
	}
	// Restore the real entry for the shared visibility key before verifying userA toggling back off.
	s.shelf.mu.Lock()
	s.shelf.items[keyB] = entryB
	s.shelf.mu.Unlock()
	// Toggling back off immediately hides NSFW again.
	if _, err := s.SetUserShowNSFW(ctx, userA.ID, false); err != nil {
		t.Fatal(err)
	}
	updatedA2, err := s.UserByID(ctx, userA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, n, err := s.SeriesPage(WithUserScope(ctx, updatedA2.Scope()), SeriesQuery{Size: 20}); err != nil || n != 1 {
		t.Fatalf("userA after disabling show_nsfw = %d, %v, want 1", n, err)
	}
	// Unscoped global settings.show_nsfw toggle must also immediately take effect without bumping catalog.
	beforeGlobal := revision()
	if err := s.SetSetting(ctx, "show_nsfw", "true"); err != nil {
		t.Fatal(err)
	}
	if afterGlobal := revision(); afterGlobal != beforeGlobal {
		t.Fatalf("global settings.show_nsfw bumped catalog revision %d -> %d", beforeGlobal, afterGlobal)
	}
	if _, n, err := s.SeriesPage(ctx, SeriesQuery{Size: 20}); err != nil || n != 2 {
		t.Fatalf("unscoped global show_nsfw=true series = %d, %v, want 2", n, err)
	}
	if err := s.SetSetting(ctx, "show_nsfw", "false"); err != nil {
		t.Fatal(err)
	}
	if _, n, err := s.SeriesPage(ctx, SeriesQuery{Size: 20}); err != nil || n != 1 {
		t.Fatalf("unscoped global show_nsfw=false series = %d, %v, want 1", n, err)
	}
}

func TestShelfCacheGroupingRankAndCatalogVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "shelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a := Library{ID: "local", Name: "Local", ProviderType: ProviderLocal, RootPath: "/fixture", Enabled: true}
	b := Library{ID: "remote", Name: "Remote", RootCID: "fixture", Enabled: true}
	for _, lib := range []Library{a, b} {
		if err := s.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	insertCatalogSeries(t, s, a.ID, "a-anchor", "Anchor", []catalogBookTime{{modified: "2023-01-01T00:00:00Z"}})
	insertCatalogSeries(t, s, b.ID, "b-edition", "Edition", []catalogBookTime{{modified: "2025-01-01T00:00:00Z"}})
	insertCatalogSeries(t, s, a.ID, "c-ranked", "Ranked", []catalogBookTime{{modified: "2024-01-01T00:00:00Z"}})
	insertCatalogSeries(t, s, a.ID, "d-unknown", "Unknown", []catalogBookTime{{modified: "2022-01-01T00:00:00Z"}})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.DB().Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_rank,updated_at)
VALUES ('a-anchor',100,NULL,''),('b-edition',100,1,''),('c-ranked',200,20,'')`)
	check := func(q SeriesQuery, total int64, want ...string) {
		t.Helper()
		items, n, err := s.SeriesPage(ctx, q)
		got := make([]string, 0, len(items))
		for _, item := range items {
			got = append(got, item.ID)
		}
		if err != nil || n != total || !reflect.DeepEqual(got, want) {
			t.Fatalf("query %+v: total %d items %v err %v; want total %d, items %v", q, n, got, err, total, want)
		}
	}
	q := SeriesQuery{Size: 36, Sort: "bgmRank,asc", GroupBangumi: true}
	check(q, 3, "a-anchor", "c-ranked", "d-unknown")
	check(q, 3, "a-anchor", "c-ranked", "d-unknown") // cache hit
	date := SeriesQuery{Size: 36, Sort: "lastModifiedDate,desc", GroupBangumi: true}
	check(date, 3, "a-anchor", "c-ranked", "d-unknown")
	check(SeriesQuery{Size: 1, Page: 1, Sort: q.Sort, GroupBangumi: true}, 3, "c-ranked")
	check(SeriesQuery{Size: 36, Sort: q.Sort}, 4, "b-edition", "c-ranked", "a-anchor", "d-unknown")
	check(SeriesQuery{Size: 36, Sort: q.Sort, GroupBangumi: true, LibraryIDs: []string{b.ID}}, 1, "b-edition")

	// Hidden versions must stop contributing to sorting without exposing the hidden row.
	b.Enabled = false
	if err := s.UpsertLibrary(ctx, b); err != nil {
		t.Fatal(err)
	}
	check(q, 3, "c-ranked", "a-anchor", "d-unknown")
	check(date, 3, "c-ranked", "a-anchor", "d-unknown")

	exec(`UPDATE series_metadata SET is_nsfw=1 WHERE series_id='c-ranked'`)
	check(q, 2, "a-anchor", "d-unknown")
	if err := s.SetSetting(ctx, "show_nsfw", "true"); err != nil {
		t.Fatal(err)
	}
	check(q, 3, "c-ranked", "a-anchor", "d-unknown")
}

func TestGroupBangumiPrefersMostBooksAndUnionTieBreak(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "group_most_books.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	unionLib := Library{ID: "lib-union", Name: "AAA Union", ProviderType: ProviderUnion, RootCID: "union:lib-union", Enabled: true}
	normalLib := Library{ID: "lib-normal", Name: "ZZZ Normal", ProviderType: ProviderLocal, RootCID: "local:/fixture", RootPath: "/fixture", Enabled: true}
	for _, lib := range []Library{unionLib, normalLib} {
		if err := s.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Same bgm_subject_id=500: normal library has MORE books (3 vs 1) -> must beat union library.
	insertCatalogSeries(t, s, unionLib.ID, "a-union-short", "Short Union", []catalogBookTime{
		{modified: "2025-05-01T00:00:00Z"},
	})
	insertCatalogSeries(t, s, normalLib.ID, "z-normal-full", "Full Normal", []catalogBookTime{
		{modified: "2024-01-01T00:00:00Z"},
		{modified: "2024-01-02T00:00:00Z"},
		{modified: "2024-01-03T00:00:00Z"},
	})

	// Same bgm_subject_id=600: equal book counts (2 vs 2) -> union library wins tie-break.
	insertCatalogSeries(t, s, normalLib.ID, "a-normal-tie", "Tie Normal", []catalogBookTime{
		{modified: "2024-02-01T00:00:00Z"},
		{modified: "2024-02-02T00:00:00Z"},
	})
	insertCatalogSeries(t, s, unionLib.ID, "z-union-tie", "Tie Union", []catalogBookTime{
		{modified: "2024-03-01T00:00:00Z"},
		{modified: "2024-03-02T00:00:00Z"},
	})

	if _, err := s.DB().Exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_rank,updated_at) VALUES
		('a-union-short',500,5,''),
		('z-normal-full',500,NULL,''),
		('a-normal-tie',600,20,''),
		('z-union-tie',600,20,'')`); err != nil {
		t.Fatal(err)
	}

	items, total, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "bgmRank,asc", GroupBangumi: true})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("total=%d len=%d, want 2", total, len(items))
	}
	// Group 500 still gets group-level bgm_rank=5 from a-union-short, but picks z-normal-full (3 books).
	if items[0].ID != "z-normal-full" || items[0].BooksCount != 3 {
		t.Fatalf("items[0] = %s (books=%d), want z-normal-full (books=3)", items[0].ID, items[0].BooksCount)
	}
	// Group 600 tie-breaks 2 vs 2 to union edition z-union-tie.
	if items[1].ID != "z-union-tie" || items[1].BooksCount != 2 {
		t.Fatalf("items[1] = %s (books=%d), want z-union-tie (books=2)", items[1].ID, items[1].BooksCount)
	}

	// Bangumi lookup must follow the exact same order (books_count DESC, then union).
	matches500, err := s.LookupSeriesByBangumiSubject(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches500) != 2 || matches500[0].SeriesID != "z-normal-full" || matches500[1].SeriesID != "a-union-short" {
		t.Fatalf("LookupSeriesByBangumiSubject(500) = %+v, want z-normal-full first", matches500)
	}
	matches600, err := s.LookupSeriesByBangumiSubject(ctx, 600)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches600) != 2 || matches600[0].SeriesID != "z-union-tie" || matches600[1].SeriesID != "a-normal-tie" {
		t.Fatalf("LookupSeriesByBangumiSubject(600) = %+v, want z-union-tie first", matches600)
	}
}

func TestShelfCacheContinueReadingInvalidatedOnCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "shelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	lib := Library{ID: "library", Name: "Library", RootCID: "fixture", Enabled: true}
	if err := s.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, s, lib.ID, "series", "Example", []catalogBookTime{{}, {}})
	q := BookQuery{Size: 8, Sort: "readProgress.readDate,desc", ReadStatus: []string{"IN_PROGRESS"}}
	count := func(n int64) {
		t.Helper()
		rows, total, err := s.BooksPage(ctx, q)
		if err != nil || total != n || int64(len(rows)) != n {
			t.Fatalf("continue reading = %v / %d / %v; want %d", rows, total, err, n)
		}
	}
	count(0)
	book := Book{ID: "series-book-a", SeriesID: "series"}
	page := 3
	complete := false
	if err := s.UpdateBookReadProgress(ctx, book, &complete, &page); err != nil {
		t.Fatal(err)
	}
	count(1)
	complete = true
	if err := s.UpdateBookReadProgress(ctx, book, &complete, &page); err != nil {
		t.Fatal(err)
	}
	count(0)
	complete = false
	if err := s.UpdateBookReadProgress(ctx, book, &complete, &page); err != nil {
		t.Fatal(err)
	}
	count(1)
	lib.Enabled = false
	if err := s.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	count(0)
}

func TestGroupedShelfPagesMatchLiveQueries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "grouped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"lib-a", "lib-b"} {
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: id, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	execV33(t, s, `WITH RECURSIVE nums(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM nums WHERE n<230)
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id,sort_created_at,sort_modified_at)
SELECT printf('s%03d',n), CASE WHEN n%5=0 THEN 'lib-b' ELSE 'lib-a' END, printf('c%03d',n),
 printf('%s %03d',CASE WHEN n%2=0 THEN 'alpha' ELSE 'Bravo' END,n%15), '', n%13=0, n%7,
 '2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','fixture',
 printf('2026-01-%02d',1+n%25), printf('2026-02-%02d',1+n%17) FROM nums`)
	execV33(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_rank,bgm_score,title_sort,is_nsfw,updated_at)
SELECT id, CASE WHEN substr(id,2)%5=0 THEN substr(id,2)-1 ELSE substr(id,2) END,
 CASE WHEN substr(id,2)%3=0 THEN NULL ELSE substr(id,2)%11 END, substr(id,2)%9,
 CASE WHEN substr(id,2)%7=0 THEN 'bravo' WHEN substr(id,2)%7=1 THEN 'Alpha' ELSE '' END, substr(id,2)%9=0,''
FROM series WHERE substr(id,2)%4<>0`)
	for _, field := range []string{"lastModifiedDate", "createdDate", "bgmRank", "bgmScore", "metadata.titleSort"} {
		for _, direction := range []string{"asc", "desc"} {
			q := SeriesQuery{GroupBangumi: true, Sort: field + "," + direction}
			for _, libs := range [][]string{nil, {"lib-a"}} {
				q.LibraryIDs = libs
				for _, size := range []int{24, 48, 60, 96} {
					q.Size = size
					for _, page := range []int{0, 1, 2, 100} {
						q.Page = page
						got, total, err := s.SeriesPage(ctx, q)
						want, wantTotal, sqlErr := s.querySeriesPage(ctx, q)
						if err != nil || sqlErr != nil || total != wantTotal || !reflect.DeepEqual(got, want) {
							t.Fatalf("sort=%s library=%v size=%d page=%d: cached len/total %d/%d (%v), live %d/%d (%v); identical rows=%v",
								q.Sort, libs, size, page, len(got), total, err, len(want), wantTotal, sqlErr, reflect.DeepEqual(got, want))
						}
					}
				}
			}
		}
	}
	q := SeriesQuery{GroupBangumi: true, Sort: "bgmRank,desc", Search: "Bravo", LibraryIDs: []string{"lib-a"}, Size: 24}
	if rows, total, err := s.SeriesPage(ctx, q); err != nil || len(rows) != 24 || total <= 24 {
		t.Fatalf("filtered first page len/total %d/%d, err=%v", len(rows), total, err)
	} else {
		q.Page = 100
		if rows, n, err := s.SeriesPage(ctx, q); err != nil || len(rows) != 0 || n != total {
			t.Fatalf("filtered out-of-range len/total %d/%d, err=%v, want total %d", len(rows), n, err, total)
		}
	}
}

func TestGroupedShelfVisibilityAndSingleLibraryCounts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "visibility.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"a", "b"} {
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: id, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		insertCatalogSeries(t, s, id, id+"-safe", id+"-safe", []catalogBookTime{{}})
		insertCatalogSeries(t, s, id, id+"-adult", id+"-adult", []catalogBookTime{{}})
	}
	execV33(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at)
VALUES('a-safe',23,0,''),('b-safe',23,0,''),('a-adult',24,1,''),('b-adult',25,1,'')`)
	limited := WithUserScope(ctx, UserScope{UserID: "limited", AllowedLibraryIDs: []string{"b"}})
	hidden := WithUserScope(ctx, UserScope{UserID: "hidden", AllLibraries: true, HiddenLibraries: map[string]struct{}{"a": {}}})
	adult := WithUserScope(ctx, UserScope{UserID: "adult", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	noAccess := WithUserScope(ctx, UserScope{UserID: "none", AllowNSFW: true, ShowNSFW: true})
	deniedNSFW := WithUserScope(ctx, UserScope{UserID: "denied", AllLibraries: true, ShowNSFW: true})
	ratingOff := WithUserScope(ctx, UserScope{UserID: "off", AllLibraries: true, AllowNSFW: true})
	q := SeriesQuery{GroupBangumi: true, Size: 24, Sort: "metadata.titleSort,asc"}
	check := func(ctx context.Context, q SeriesQuery, want ...string) {
		t.Helper()
		rows, total, err := s.SeriesPage(ctx, q)
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if err != nil || !reflect.DeepEqual(ids, want) || total != int64(len(want)) {
			t.Fatalf("scope %s query %+v got %v/%d (%v), want %v", UserIDFromContext(ctx), q, ids, total, err, want)
		}
	}
	for range 2 {
		check(adult, q, "a-adult", "a-safe", "b-adult")
		check(hidden, q, "b-safe")
		check(limited, q, "b-safe")
		check(noAccess, q)
		check(deniedNSFW, q, "a-safe")
		check(ratingOff, q, "a-safe")
	}
	q.LibraryIDs = []string{"a"}
	check(limited, q)
	check(hidden, q, "a-safe") // Explicit access uses authorization even for a personally hidden library.
	q.GroupBangumi = false
	check(adult, q, "a-adult", "a-safe")
	check(deniedNSFW, q, "a-safe")
	q.NSFWMode = "only"
	check(adult, q, "a-adult")
	q.NSFWMode = ""
	q.Page = 1
	for _, tc := range []struct {
		ctx  context.Context
		want int64
	}{{adult, 2}, {deniedNSFW, 1}, {limited, 0}} {
		rows, total, err := s.SeriesPage(tc.ctx, q)
		if err != nil || len(rows) != 0 || total != tc.want {
			t.Fatalf("unmerged scope %s len/total %d/%d (%v), want total %d", UserIDFromContext(tc.ctx), len(rows), total, err, tc.want)
		}
	}
	key := `library-series-count:["user_all:0","a","exclude"]`
	entry, ok := s.shelf.items[key]
	if !ok || entry.value != int64(1) {
		t.Fatalf("single-library count cache entry = %+v, exists=%v", entry, ok)
	}
	insertCatalogSeries(t, s, "a", "a-new", "a-new", []catalogBookTime{{}})
	q.Page = 0
	check(deniedNSFW, q, "a-new", "a-safe")
	if updated := s.shelf.items[key]; updated.revision == entry.revision || updated.value != int64(2) {
		t.Fatalf("single-library count was not refreshed: %+v", updated)
	}
	q.GroupBangumi = true
	check(deniedNSFW, q, "a-new", "a-safe")
}

func TestGroupedShelfLRULimits(t *testing.T) {
	c := groupedShelfCache{}
	rev := shelfRevision{catalog: 1}
	for n := range groupedShelfMaxItems {
		c.put(strconv.Itoa(n), rev, []string{"series"})
	}
	if _, ok := c.get("0", rev); !ok {
		t.Fatal("expected oldest entry to remain at the 32-entry limit")
	}
	c.put("extra", rev, nil)
	if c.order.Len() != groupedShelfMaxItems || c.items["1"] != nil || c.items["0"] == nil {
		t.Fatal("entry limit did not evict the least recently used entry")
	}
	if _, ok := c.get("0", shelfRevision{catalog: 2}); ok {
		t.Fatal("stale revision hit")
	}
	c = groupedShelfCache{}
	big := []string{strings.Repeat("x", groupedShelfMaxBytes/2)}
	c.put("first", rev, big)
	c.put("second", rev, big)
	if c.order.Len() != 1 || c.items["first"] != nil || c.items["second"] == nil || c.bytes > groupedShelfMaxBytes {
		t.Fatalf("byte limit len=%d bytes=%d", c.order.Len(), c.bytes)
	}
	c.put("oversized", rev, []string{strings.Repeat("z", groupedShelfMaxBytes)})
	if c.items["oversized"] != nil || c.items["second"] == nil {
		t.Fatal("oversized entry should leave the bounded cache intact")
	}
}

func TestWarmShelfPreloadsFirst16TopLevelLibraries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "warm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for n := range 18 {
		id := fmt.Sprintf("lib-%02d", n)
		name := fmt.Sprintf("Library %02d", 17-n)
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: name, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	s.warmShelfQueries(ctx, true)
	rev, err := s.shelfRevision(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 18 {
		id := fmt.Sprintf("lib-%02d", n)
		_, groupHit := s.shelf.grouped.get(fmt.Sprintf(`grouped-series:["all:0",%q,"lastmodifieddate,desc"]`, id), rev)
		count, countHit := s.shelf.items[fmt.Sprintf(`library-series-count:["all:0",%q,"exclude"]`, id)]
		if groupHit != (n >= 2) || countHit != (n >= 2) || (countHit && count.revision != rev) {
			t.Fatalf("library %s: grouped=%v, count=%+v/%v", id, groupHit, count, countHit)
		}
	}
	if _, ok := s.shelf.grouped.get(`grouped-series:["all:0","","lastmodifieddate,desc"]`, rev); !ok {
		t.Fatal("all-library grouped browsing was not warmed")
	}
}

func TestShelfCacheDynamicPageSizesAndWarmup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "dynamic-sizes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for n := range 18 {
		id := fmt.Sprintf("lib-%02d", n)
		name := fmt.Sprintf("Library %02d", 17-n)
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: name, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	insertCatalogSeries(t, s, "lib-17", "s1", "Series 1", []catalogBookTime{{modified: "2026-01-01T00:00:00Z"}})
	insertCatalogSeries(t, s, "lib-17", "s2", "Series 2", []catalogBookTime{{modified: "2026-01-02T00:00:00Z"}})

	// Ungrouped first-page queries for any dynamic size in [6, 80] must cache.
	for _, size := range []int{6, 28, 35, 42, 56, 80} {
		q := SeriesQuery{Size: size, Sort: "lastModifiedDate,desc"}
		items, total, err := s.SeriesPage(ctx, q)
		if err != nil || total != 2 || len(items) != 2 {
			t.Fatalf("SeriesPage(size=%d): len=%d total=%d err=%v", size, len(items), total, err)
		}
		key := fmt.Sprintf(`series:["lastmodifieddate,desc","",%d]|v=all:0`, size)
		s.shelf.mu.Lock()
		entry, ok := s.shelf.items[key]
		s.shelf.mu.Unlock()
		if !ok {
			t.Fatalf("expected shelf cache entry for size=%d (key=%s)", size, key)
		}
		// Sentinel verifies the second call returns from cache.
		s.shelf.mu.Lock()
		s.shelf.items[key] = shelfCacheEntry{entry.revision, seriesPageResult{items: items[:1], total: 99}}
		s.shelf.mu.Unlock()
		cachedItems, cachedTotal, err := s.SeriesPage(ctx, q)
		if err != nil || cachedTotal != 99 || len(cachedItems) != 1 {
			t.Fatalf("SeriesPage(size=%d) did not hit shelf cache: len=%d total=%d err=%v", size, len(cachedItems), cachedTotal, err)
		}
		s.shelf.mu.Lock()
		s.shelf.items[key] = entry
		s.shelf.mu.Unlock()
	}

	// Sizes outside [6, 80] bypass shelf cache.
	for _, size := range []int{5, 81} {
		q := SeriesQuery{Size: size, Sort: "lastModifiedDate,desc"}
		if _, _, err := s.SeriesPage(ctx, q); err != nil {
			t.Fatalf("SeriesPage(size=%d): %v", size, err)
		}
		key := fmt.Sprintf(`series:["lastmodifieddate,desc","",%d]|v=all:0`, size)
		s.shelf.mu.Lock()
		_, ok := s.shelf.items[key]
		s.shelf.mu.Unlock()
		if ok {
			t.Fatalf("unexpected shelf cache entry for out-of-range size=%d", size)
		}
	}

	// Clear cache and run full warmShelfQueries across 18 libraries: must warm both
	// Size: 36 and Size: 35 across top 16 libraries + global sorts without evicting.
	s.shelf.mu.Lock()
	clear(s.shelf.items)
	s.shelf.mu.Unlock()

	s.warmShelfQueries(ctx, true)
	rev, err := s.shelfRevision(ctx, false)
	if err != nil {
		t.Fatal(err)
	}

	s.shelf.mu.Lock()
	defer s.shelf.mu.Unlock()
	if len(s.shelf.items) >= 192 {
		t.Fatalf("warmShelfQueries exceeded 192-item cap: got %d", len(s.shelf.items))
	}
	for n := range 18 {
		id := fmt.Sprintf("lib-%02d", n)
		wantWarm := n >= 2
		for _, size := range []int{36, 35} {
			key := fmt.Sprintf(`series:["lastmodifieddate,desc",%q,%d]|v=all:0`, id, size)
			entry, ok := s.shelf.items[key]
			if ok != wantWarm || (ok && entry.revision != rev) {
				t.Fatalf("library %s size=%d: hit=%v revMatch=%v, wantWarm=%v", id, size, ok, ok && entry.revision == rev, wantWarm)
			}
		}
		countKey := fmt.Sprintf(`library-series-count:["all:0",%q,"exclude"]`, id)
		entry, ok := s.shelf.items[countKey]
		if ok != wantWarm || (ok && entry.revision != rev) {
			t.Fatalf("library %s count: hit=%v revMatch=%v, wantWarm=%v", id, ok, ok && entry.revision == rev, wantWarm)
		}
	}
	for _, wantKey := range []string{
		`series:["lastmodifieddate,desc","",36]|v=all:0`,
		`series:["lastmodifieddate,desc","",35]|v=all:0`,
		`series:["bgmrank,asc","",36]|v=all:0`,
		`series:["bgmrank,asc","",35]|v=all:0`,
	} {
		entry, ok := s.shelf.items[wantKey]
		if !ok || entry.revision != rev {
			t.Fatalf("missing or stale global warmup key %s: hit=%v", wantKey, ok)
		}
	}
}

func TestShelfRevisionNarrowedTriggers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "narrow-triggers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, s, "lib", "ser1", "book1")
	execV33(t, s, `INSERT INTO series_metadata(series_id,title,updated_at) VALUES('ser1','Init','2026-01-01T00:00:00Z')`)
	execV33(t, s, `INSERT INTO book_metadata(book_id,title,number,authors_json,tags_json,bgm_is_nsfw,explicit_empty,updated_at)
VALUES('book1','Vol 1','1','[]','[]',0,0,'2026-01-01T00:00:00Z')`)

	catRev := func() int64 {
		t.Helper()
		rev, err := s.shelfRevision(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		return rev.catalog
	}

	// Internal cache / detail / layout writes MUST NOT bump shelf_revision.catalog.
	before := catRev()
	if err := s.SetSeriesBgmCoverPath(ctx, "ser1", 0, "/cache/bgm.jpg"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`UPDATE series_metadata SET ext_cover_path='/cache/ext.jpg' WHERE series_id='ser1'`,
		`UPDATE book_metadata SET bgm_cover_path='/cache/b1.jpg', ext_cover_path='/cache/e1.jpg',
			bgm_cover_url='https://example.test/b1.jpg', ext_cover_url='https://example.test/e1.jpg',
			custom_cover_path='/cache/c1.jpg', custom_cover_url='https://example.test/c1.jpg',
			summary='Detail summary', isbn='978-000', links_json='[{"label":"x","url":"https://example.test"}]',
			story_arc='Arc', story_arc_number='1', comicinfo_version='v1', comicinfo_status='parsed',
			title_lock=1, summary_lock=1 WHERE book_id='book1'`,
		`UPDATE books SET size=2048, updated_at='2026-01-02T00:00:00Z',
			epub_layout='fixed', epub_layout_version='v2', reading_dir_hint='RTL' WHERE id='book1'`,
	} {
		execV33(t, s, stmt)
	}
	if after := catRev(); after != before {
		t.Fatalf("internal cache/detail updates bumped catalog revision %d -> %d", before, after)
	}

	// Shelf-visible projection updates MUST still bump shelf_revision.catalog.
	for _, tc := range []struct {
		name string
		stmt string
	}{
		{"book_metadata.title", `UPDATE book_metadata SET title='Vol 1 Revised' WHERE book_id='book1'`},
		{"book_metadata.number", `UPDATE book_metadata SET number='01' WHERE book_id='book1'`},
		{"book_metadata.authors_json", `UPDATE book_metadata SET authors_json='[{"name":"Author","role":"writer"}]' WHERE book_id='book1'`},
		{"book_metadata.tags_json", `UPDATE book_metadata SET tags_json='["action"]' WHERE book_id='book1'`},
		{"book_metadata.bgm_is_nsfw", `UPDATE book_metadata SET bgm_is_nsfw=1 WHERE book_id='book1'`},
		{"book_metadata.explicit_empty", `UPDATE book_metadata SET explicit_empty=1 WHERE book_id='book1'`},
		{"series_metadata.title", `UPDATE series_metadata SET title='Series Revised' WHERE series_id='ser1'`},
		{"books.name", `UPDATE books SET name='book1-renamed.cbz' WHERE id='book1'`},
	} {
		cur := catRev()
		execV33(t, s, tc.stmt)
		if next := catRev(); next != cur+1 {
			t.Fatalf("%s did not bump catalog revision: %d -> %d", tc.name, cur, next)
		}
	}
}

func TestCreateShelfRevisionsRepairsDriftedTriggers(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "drift.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Replace both an unconditional trigger (libraries_update) and a projected trigger (books_update)
	// with stale definitions, and inject deprecated settings/users triggers.
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS fk115_shelf_libraries_update`,
		`CREATE TRIGGER fk115_shelf_libraries_update AFTER UPDATE ON libraries BEGIN SELECT 1; END`,
		`DROP TRIGGER IF EXISTS fk115_shelf_books_update`,
		`CREATE TRIGGER fk115_shelf_books_update AFTER UPDATE ON books WHEN OLD.size IS NOT NEW.size BEGIN UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1; END`,
		`CREATE TRIGGER fk115_shelf_settings_update AFTER UPDATE ON settings BEGIN UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1; END`,
		`CREATE TRIGGER fk115_shelf_users_show_nsfw_update AFTER UPDATE ON users BEGIN UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1; END`,
	} {
		execV33(t, s, stmt)
	}

	if err := applyMigrations(s.db); err != nil {
		t.Fatal(err)
	}

	for _, obsolete := range []string{"fk115_shelf_settings_update", "fk115_shelf_users_show_nsfw_update"} {
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name=?`, obsolete).Scan(&count); err != nil || count != 0 {
			t.Fatalf("obsolete trigger %s survived migration: count=%d err=%v", obsolete, count, err)
		}
	}
	var libSQL, booksSQL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='fk115_shelf_libraries_update'`).Scan(&libSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(libSQL, "UPDATE shelf_revision SET catalog=catalog+1") {
		t.Fatalf("drifted libraries trigger was not rebuilt: %s", libSQL)
	}
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='fk115_shelf_books_update'`).Scan(&booksSQL); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(booksSQL, "OLD.size") || strings.Contains(booksSQL, "OLD.updated_at") {
		t.Fatalf("drifted books trigger still tracks size/updated_at: %s", booksSQL)
	}
}

func TestLoadShelfCachedNoDiscardSnowballAndCancel(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "flight.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 1. Mid-flight revision bump: must return computed snapshot without discarding/re-running,
	// and must skip writing the stale-revision result into the cache.
	var calls atomic.Int32
	val, err := shelfCachedByKey(ctx, s, "mid-flight-key", false, func(fnCtx context.Context) (string, error) {
		calls.Add(1)
		if _, err := s.db.ExecContext(fnCtx, `UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`); err != nil {
			return "", err
		}
		return "fresh-snapshot", nil
	})
	if err != nil || val != "fresh-snapshot" {
		t.Fatalf("shelfCachedByKey = %q, %v; want fresh-snapshot", val, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader ran %d times on mid-flight revision bump, want 1", got)
	}
	s.shelf.mu.Lock()
	_, cached := s.shelf.items["mid-flight-key"]
	s.shelf.mu.Unlock()
	if cached {
		t.Fatal("stale-revision result must not be written into shelf cache")
	}

	// 2. Canceling the sole waiter must cancel the flight's calcCtx instead of stranding a 30s query.
	started := make(chan struct{})
	calcCanceled := make(chan struct{})
	reqCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := shelfCachedByKey(reqCtx, s, "cancel-key", false, func(fnCtx context.Context) (string, error) {
			close(started)
			<-fnCtx.Done()
			close(calcCanceled)
			return "", fnCtx.Err()
		})
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled caller err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller did not return after cancel")
	}
	select {
	case <-calcCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("sole waiter cancellation did not cancel underlying flight context")
	}
}

func TestShelfCachePutItemEvictsStaleBeforeHotAndWarmOrder(t *testing.T) {
	// 1. Stale-revision entries are evicted before current-revision entries.
	var c storeShelfState
	staleRev := shelfRevision{catalog: 1}
	curRev := shelfRevision{catalog: 2}
	for i := range 200 {
		c.putItem(fmt.Sprintf("stale-%03d", i), staleRev, i)
	}
	for i := range shelfCacheMaxItems - 200 {
		c.putItem(fmt.Sprintf("hot-%03d", i), curRev, i)
	}
	c.putItem("hot-new", curRev, 999)
	if len(c.items) != shelfCacheMaxItems-200+1 {
		t.Fatalf("expected all 200 stale items evicted and all hot items kept, len=%d", len(c.items))
	}
	if _, ok := c.getItem("hot-000", curRev); !ok {
		t.Fatal("current-revision hot entry was unexpectedly evicted")
	}

	// 2. When full with current-revision items only, partial LRU eviction preserves recently accessed items
	// and never clears the entire map.
	c = storeShelfState{}
	for i := range shelfCacheMaxItems {
		c.putItem(fmt.Sprintf("k-%03d", i), curRev, i)
	}
	// Touch k-000 so it becomes MRU.
	if _, ok := c.getItem("k-000", curRev); !ok {
		t.Fatal("expected k-000 hit")
	}
	c.putItem("k-overflow", curRev, 999)
	if len(c.items) < shelfCacheMaxItems-shelfCacheMaxItems/8 {
		t.Fatalf("putItem cleared too many items on overflow: len=%d", len(c.items))
	}
	if _, ok := c.getItem("k-000", curRev); !ok {
		t.Fatal("recently touched entry k-000 was evicted")
	}
	if _, ok := c.getItem("k-001", curRev); ok {
		t.Fatal("oldest untouched entry k-001 should have been evicted")
	}

	// 3. warmShelfQueries leaves global lastModifiedDate,desc at the MRU front of groupedShelfCache
	// with slices.Clip applied (cap == len), and aborts immediately when revision changes mid-run.
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "warm-order.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"lib-a", "lib-b"} {
		if err := s.UpsertLibrary(ctx, Library{ID: id, Name: id, RootCID: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		insertCatalogSeries(t, s, id, id+"-s1", id+" Series 1", []catalogBookTime{{modified: "2026-01-01T00:00:00Z"}})
		insertCatalogSeries(t, s, id, id+"-s2", id+" Series 2", []catalogBookTime{{modified: "2026-01-02T00:00:00Z"}})
	}
	s.warmShelfQueries(ctx, true)
	rev, err := s.shelfRevision(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	s.shelf.mu.Lock()
	front := s.shelf.grouped.order.Front()
	var frontKey string
	var frontIDs []string
	if front != nil {
		entry := front.Value.(groupedShelfEntry)
		frontKey = entry.key
		frontIDs = entry.ids
	}
	s.shelf.mu.Unlock()
	const wantFrontKey = `grouped-series:["all:0","","lastmodifieddate,desc"]`
	if frontKey != wantFrontKey {
		t.Fatalf("groupedShelfCache MRU front = %q, want %q", frontKey, wantFrontKey)
	}
	if cap(frontIDs) != len(frontIDs) {
		t.Fatalf("grouped IDs slice not clipped: len=%d cap=%d", len(frontIDs), cap(frontIDs))
	}
	if _, ok := s.shelf.grouped.get(wantFrontKey, rev); !ok {
		t.Fatal("global lastmodifieddate,desc missing from grouped cache after warmup")
	}
}

func TestShelfCacheReverseTitleSortAndAliasNormalization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenTestStore(t, filepath.Join(t.TempDir(), "shelf-sort-alias.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, s, "lib1", "s-alpha", "Alpha", []catalogBookTime{
		{created: "2024-01-01T00:00:00Z", modified: "2024-01-10T00:00:00Z"},
	})
	insertCatalogSeries(t, s, "lib1", "s-zeta", "Zeta", []catalogBookTime{
		{created: "2025-01-01T00:00:00Z", modified: "2025-01-10T00:00:00Z"},
	})

	// 1. metadata.titleSort,desc hits shelf_cache (proves #9 whitelist).
	items, total, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "metadata.titleSort,desc"})
	if err != nil || total != 2 || len(items) != 2 || items[0].ID != "s-zeta" || items[1].ID != "s-alpha" {
		t.Fatalf("metadata.titleSort,desc = %+v total=%d err=%v", items, total, err)
	}
	visKey := s.VisibilityCacheKey(ctx)
	revTitleKey := `series:["metadata.titlesort,desc","",20]|v=` + visKey
	s.shelf.mu.Lock()
	entry, found := s.shelf.items[revTitleKey]
	if found {
		s.shelf.items[revTitleKey] = shelfCacheEntry{entry.revision, seriesPageResult{total: 88}}
	}
	s.shelf.mu.Unlock()
	if !found {
		t.Fatalf("expected metadata.titleSort,desc to populate shelf_cache key %q", revTitleKey)
	}
	if _, gotTotal, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "metadata.titleSort,desc"}); err != nil || gotTotal != 88 {
		t.Fatalf("metadata.titleSort,desc did not hit shelf_cache: total=%d err=%v, want sentinel 88", gotTotal, err)
	}

	// 2. lastModified,desc and lastModifiedDate,desc share the exact same shelf_cache key (no cache key split).
	if _, gotTotal, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "lastModifiedDate,desc"}); err != nil || gotTotal != 2 {
		t.Fatalf("lastModifiedDate,desc warm = %d err=%v", gotTotal, err)
	}
	modKey := `series:["lastmodifieddate,desc","",20]|v=` + visKey
	s.shelf.mu.Lock()
	modEntry, modFound := s.shelf.items[modKey]
	if modFound {
		s.shelf.items[modKey] = shelfCacheEntry{modEntry.revision, seriesPageResult{total: 91}}
	}
	s.shelf.mu.Unlock()
	if !modFound {
		t.Fatalf("expected lastModifiedDate,desc to populate shelf_cache key %q", modKey)
	}
	if _, gotTotal, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "lastModified,desc"}); err != nil || gotTotal != 91 {
		t.Fatalf("lastModified,desc did not share cache entry with lastModifiedDate,desc: total=%d err=%v, want sentinel 91", gotTotal, err)
	}

	// 3. created,desc shares shelf_cache key with createdDate,desc.
	if _, gotTotal, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "createdDate,desc"}); err != nil || gotTotal != 2 {
		t.Fatalf("createdDate,desc warm = %d err=%v", gotTotal, err)
	}
	creKey := `series:["createddate,desc","",20]|v=` + visKey
	s.shelf.mu.Lock()
	creEntry, creFound := s.shelf.items[creKey]
	if creFound {
		s.shelf.items[creKey] = shelfCacheEntry{creEntry.revision, seriesPageResult{total: 92}}
	}
	s.shelf.mu.Unlock()
	if !creFound {
		t.Fatalf("expected createdDate,desc to populate shelf_cache key %q", creKey)
	}
	if _, gotTotal, err := s.SeriesPage(ctx, SeriesQuery{Size: 20, Sort: "created,desc"}); err != nil || gotTotal != 92 {
		t.Fatalf("created,desc did not share cache entry with createdDate,desc: total=%d err=%v, want sentinel 92", gotTotal, err)
	}
}
