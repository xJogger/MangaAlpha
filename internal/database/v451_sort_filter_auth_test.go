package database

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestV451AgeRatingsCacheAndScoping(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "age.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib1", Name: "Lib 1", RootCID: "r1", Enabled: true},
		{ID: "lib2", Name: "Lib 2", RootCID: "r2", Enabled: true},
		{ID: "lib-hidden", Name: "Hidden", RootCID: "r3", Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := nowText()
	for _, row := range []struct {
		id, lib, name string
		age           any
		nsfw          int
	}{
		{"s1", "lib1", "Series 1", 12, 0},
		{"s2", "lib1", "Series 2", 18, 1},
		{"s3", "lib1", "Series 3", 6, 0},
		{"s4", "lib1", "Series 4", nil, 0},
		{"s5", "lib2", "Series 5", 16, 0},
		{"s6", "lib-hidden", "Series 6", 99, 0},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`, row.id, row.lib, row.id, row.name, row.name, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,age_rating,is_nsfw,updated_at) VALUES(?,?,?,?)`, row.id, row.age, row.nsfw, now); err != nil {
			t.Fatal(err)
		}
	}

	adminSafe := WithUserScope(ctx, User{ID: PrimaryAdminUserID, Role: RoleAdmin, AllLibraries: true, AllowNSFW: true, ShowNSFW: false}.Scope())
	adminNSFW := WithUserScope(ctx, User{ID: PrimaryAdminUserID, Role: RoleAdmin, AllLibraries: true, AllowNSFW: true, ShowNSFW: true}.Scope())
	userLib1 := WithUserScope(ctx, User{ID: "usr_lib1", Role: RoleUser, AllLibraries: false, AllowedLibraryIDs: []string{"lib1"}, AllowNSFW: false, ShowNSFW: false}.Scope())
	userEmpty := WithUserScope(ctx, User{ID: "usr_empty", Role: RoleUser, AllLibraries: false, AllowedLibraryIDs: []string{}}.Scope())

	// Hidden lib 99 and NSFW 18 excluded when ShowNSFW=false; numeric ascending order.
	gotSafe, err := store.AgeRatings(adminSafe, nil)
	if err != nil || !slices.Equal(gotSafe, []string{"6", "12", "16"}) {
		t.Fatalf("adminSafe AgeRatings = %v (err=%v), want [6 12 16]", gotSafe, err)
	}
	gotNSFW, err := store.AgeRatings(adminNSFW, nil)
	if err != nil || !slices.Equal(gotNSFW, []string{"6", "12", "16", "18"}) {
		t.Fatalf("adminNSFW AgeRatings = %v (err=%v), want [6 12 16 18]", gotNSFW, err)
	}
	gotLib1, err := store.AgeRatings(userLib1, nil)
	if err != nil || !slices.Equal(gotLib1, []string{"6", "12"}) {
		t.Fatalf("userLib1 AgeRatings = %v (err=%v), want [6 12]", gotLib1, err)
	}
	gotEmpty, err := store.AgeRatings(userEmpty, nil)
	if err != nil || len(gotEmpty) != 0 {
		t.Fatalf("userEmpty AgeRatings must fail closed, got %v (err=%v)", gotEmpty, err)
	}

	// Verify shelfCache invalidation when age_rating is patched via PatchSeriesMetadata (catalog revision bumps).
	var revBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}
	age15 := 15
	if _, err := store.PatchSeriesMetadata(adminSafe, Series{ID: "s4", LibraryID: "lib1", Name: "Series 4"}, SeriesMetadataPatch{AgeRating: &age15}); err != nil {
		t.Fatal(err)
	}
	var revAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if revAfter <= revBefore {
		t.Fatalf("patching age_rating did not bump shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}
	gotAfter, err := store.AgeRatings(adminSafe, nil)
	if err != nil || !slices.Equal(gotAfter, []string{"6", "12", "15", "16"}) {
		t.Fatalf("adminSafe AgeRatings after patch = %v (err=%v), want [6 12 15 16]", gotAfter, err)
	}
}

func TestV451DeleteClientSettingsNoCatalogBump(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()

	ctxA := WithUserScope(ctx, User{ID: "user-a", Role: RoleUser, AllLibraries: true}.Scope())
	ctxB := WithUserScope(ctx, User{ID: "user-b", Role: RoleUser, AllLibraries: true}.Scope())

	if err := store.UpsertClientSetting(ctxA, "kmreader.theme", "dark", false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertClientSetting(ctxA, "kmreader.layout", "grid", false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertClientSetting(ctxA, "kmreader.keep", "yes", false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertClientSetting(ctxB, "kmreader.theme", "light", false); err != nil {
		t.Fatal(err)
	}

	var revBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteClientSettings(ctxA, []string{"kmreader.theme", "kmreader.layout", "kmreader.nonexistent"}); err != nil {
		t.Fatal(err)
	}
	var revAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("DeleteClientSettings bumped shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}

	gotA, err := store.ClientSettings(ctxA)
	if err != nil || len(gotA) != 1 || gotA["kmreader.keep"].Value != "yes" {
		t.Fatalf("user-a settings after batch delete = %+v (err=%v)", gotA, err)
	}
	gotB, err := store.ClientSettings(ctxB)
	if err != nil || len(gotB) != 1 || gotB["kmreader.theme"].Value != "light" {
		t.Fatalf("user-b settings were affected by user-a delete = %+v (err=%v)", gotB, err)
	}
}

func TestV451MultiFieldSortAndExtendedFilters(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "sortfilter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "r1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := nowText()
	// Insert 4 series:
	// - s-complete: books_count=2, total_book_count=2, age_rating=18, release=2023-05-01
	// - s-incomplete: books_count=1, total_book_count=3, age_rating=12, release=2021-01-01
	// - s-zero-zero: books_count=0, total_book_count=0 (must NEVER match complete=isTrue!)
	// - s-null-total: books_count=0, total_book_count=NULL (must NEVER match complete=isTrue!)
	seriesRows := []struct {
		id, name, titleSort, release string
		booksCount                   int
		totalBookCount, ageRating    any
	}{
		{"s-complete", "Alpha", "Alpha", "2023-05-01", 2, 2, 18},
		{"s-incomplete", "Beta", "Beta", "2021-01-01", 1, 3, 12},
		{"s-zero-zero", "Gamma", "Gamma", "", 0, 0, nil},
		{"s-null-total", "Delta", "Delta", "", 0, nil, nil},
	}
	for _, sr := range seriesRows {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,'scan')`, sr.id, "lib1", sr.id, sr.name, sr.name, sr.booksCount, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,title_sort,age_rating,total_book_count,release_date,updated_at)
VALUES(?,?,?,?,?,?,?)`, sr.id, sr.name, sr.titleSort, sr.ageRating, sr.totalBookCount, sr.release, now); err != nil {
			t.Fatal(err)
		}
		if sr.release != "" {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_books_metadata(series_id,release_date,updated_at) VALUES(?,?,?)`, sr.id, sr.release, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	bookRows := []struct {
		id, seriesID, name string
		numSort            float64
		size               int64
		release            string
	}{
		{"b-a2", "s-complete", "Vol 02.cbz", 2, 2000, "2023-06-01"},
		{"b-a1", "s-complete", "Vol 01.cbz", 1, 5000, "2023-01-01"},
		{"b-b1", "s-incomplete", "Vol 01.cbz", 1, 1000, "2021-02-01"},
	}
	for _, br := range bookRows {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',?,?,?,'scan')`, br.id, "lib1", br.seriesID, br.id, br.seriesID, br.name, br.size, br.numSort, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,release_date,updated_at) VALUES(?,?,?)`, br.id, br.release, now); err != nil {
			t.Fatal(err)
		}
	}

	// Insert per-user book_read_progress for userA and userB to test strict user_id isolation.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,read_date,updated_at) VALUES
('user-a','b-a1','s-complete',5,0,'2026-03-10T10:00:00Z','2026-03-10T10:00:00Z'),
('user-b','b-b1','s-incomplete',10,1,'2026-04-15T10:00:00Z','2026-04-15T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	ctxA := WithUserScope(ctx, User{ID: "user-a", Role: RoleUser, AllLibraries: true}.Scope())
	ctxB := WithUserScope(ctx, User{ID: "user-b", Role: RoleUser, AllLibraries: true}.Scope())

	// 1. Multi-field sort on BooksPage: series,asc + metadata.numberSort,asc
	books, _, err := store.BooksPage(ctxA, BookQuery{
		Page: 0, Size: 10, Sorts: []string{"series,asc", "metadata.numberSort,asc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotBookIDs := make([]string, len(books))
	for i, b := range books {
		gotBookIDs[i] = b.ID
	}
	if !slices.Equal(gotBookIDs, []string{"b-a1", "b-a2", "b-b1"}) {
		t.Fatalf("books sort=series,asc&metadata.numberSort,asc = %v, want [b-a1 b-a2 b-b1]", gotBookIDs)
	}

	// 2. fileSize,desc sort on BooksPage
	booksBySize, _, err := store.BooksPage(ctxA, BookQuery{
		Page: 0, Size: 10, Sorts: []string{"fileSize,desc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotBookIDs = gotBookIDs[:0]
	for _, b := range booksBySize {
		gotBookIDs = append(gotBookIDs, b.ID)
	}
	if !slices.Equal(gotBookIDs, []string{"b-a1", "b-a2", "b-b1"}) {
		t.Fatalf("books sort=fileSize,desc = %v, want [b-a1 b-a2 b-b1]", gotBookIDs)
	}

	// 3. complete isTrue anti-0==0 iron rule: ONLY s-complete matches; s-zero-zero and s-null-total are excluded.
	seriesIDs := func(qctx context.Context, filter *FilterNode) []string {
		t.Helper()
		items, _, err := store.SeriesPage(qctx, SeriesQuery{Page: 0, Size: 20, Sort: "metadata.titleSort,asc", Filter: filter})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(items))
		for i, s := range items {
			out[i] = s.ID
		}
		return out
	}
	if got := seriesIDs(ctxA, &FilterNode{Field: "complete", Op: "istrue"}); !slices.Equal(got, []string{"s-complete"}) {
		t.Fatalf("complete=isTrue got %v, want [s-complete] (0==0 must NOT match)", got)
	}
	if got := seriesIDs(ctxA, &FilterNode{Field: "complete", Op: "isfalse"}); !slices.Equal(got, []string{"s-incomplete", "s-null-total", "s-zero-zero"}) {
		t.Fatalf("complete=isFalse got %v, want [s-incomplete s-null-total s-zero-zero]", got)
	}

	// 4. ageRating is / isNot / isNull / isNotNull
	if got := seriesIDs(ctxA, &FilterNode{Field: "agerating", Op: "is", Value: "18"}); !slices.Equal(got, []string{"s-complete"}) {
		t.Fatalf("ageRating is 18 = %v, want [s-complete]", got)
	}
	if got := seriesIDs(ctxA, &FilterNode{Field: "agerating", Op: "isnotnull"}); !slices.Equal(got, []string{"s-complete", "s-incomplete"}) {
		t.Fatalf("ageRating isNotNull = %v, want [s-complete s-incomplete]", got)
	}
	if got := seriesIDs(ctxA, &FilterNode{Field: "agerating", Op: "isnull"}); !slices.Equal(got, []string{"s-null-total", "s-zero-zero"}) {
		t.Fatalf("ageRating isNull = %v, want [s-null-total s-zero-zero]", got)
	}

	// 5. readDate strict multi-user isolation on both SeriesPage and BooksPage!
	if got := seriesIDs(ctxA, &FilterNode{Field: "readdate", Op: "isnotnull"}); !slices.Equal(got, []string{"s-complete"}) {
		t.Fatalf("user-a series readDate isNotNull = %v, want [s-complete]", got)
	}
	if got := seriesIDs(ctxB, &FilterNode{Field: "readdate", Op: "isnotnull"}); !slices.Equal(got, []string{"s-incomplete"}) {
		t.Fatalf("user-b series readDate isNotNull = %v, want [s-incomplete]", got)
	}
	if got := seriesIDs(ctxA, &FilterNode{Field: "readdate", Op: "after", Value: "2026-04-01T00:00:00Z"}); len(got) != 0 {
		t.Fatalf("user-a leaked user-b's readDate on series: %v", got)
	}
	bA, _, err := store.BooksPage(ctxA, BookQuery{Page: 0, Size: 20, Filter: &FilterNode{Field: "readdate", Op: "after", Value: "2026-04-01T00:00:00Z"}})
	if err != nil || len(bA) != 0 {
		t.Fatalf("user-a leaked user-b's readDate on books: %+v (err=%v)", bA, err)
	}
	bB, _, err := store.BooksPage(ctxB, BookQuery{Page: 0, Size: 20, Filter: &FilterNode{Field: "readdate", Op: "after", Value: "2026-04-01T00:00:00Z"}})
	if err != nil || len(bB) != 1 || bB[0].ID != "b-b1" {
		t.Fatalf("user-b books readDate after 2026-04-01 = %+v (err=%v), want [b-b1]", bB, err)
	}
}

func TestV451BasicAuthSingleflightAnd2ASessions(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "auth2a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent VerifyUserPasswordWithHash coalesces cleanly via singleflight, and canceled ctx returns Canceled.
	var wg sync.WaitGroup
	hashes := make([]string, 8)
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			u, h, ok, err := store.VerifyUserPasswordWithHash(ctx, "admin", "AdminPass123!")
			if err != nil {
				errs[idx] = err
				return
			}
			if !ok || u.ID != PrimaryAdminUserID || h == "" {
				errs[idx] = fmt.Errorf("unexpected verify result ok=%v user=%+v hashLen=%d", ok, u, len(h))
				return
			}
			hashes[idx] = h
		}(i)
	}
	wg.Wait()
	for i := range 8 {
		if errs[i] != nil {
			t.Fatalf("concurrent verify %d failed: %v", i, errs[i])
		}
		if hashes[i] != hashes[0] {
			t.Fatalf("hash mismatch: %q vs %q", hashes[i], hashes[0])
		}
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, ok, err := store.VerifyUserPasswordWithHash(canceledCtx, "admin", "WrongPass999!"); ok || err != context.Canceled {
		t.Fatalf("canceled VerifyUserPasswordWithHash ok=%v err=%v, want false/context.Canceled", ok, err)
	}

	// 2. 2A GetOrIssueBasicSession: Device A vs Device B get independent rows; same device hits memory cache (0 DB writes).
	tokA1, reusedA1, err := store.GetOrIssueBasicSession(ctx, PrimaryAdminUserID, "admin", "AdminPass123!", hashes[0], "dev:iphone\x00ua:KMReader", "KMReader/1", false)
	if err != nil || reusedA1 || tokA1 == "" {
		t.Fatalf("first Device A issue: tok=%q reused=%v err=%v", tokA1, reusedA1, err)
	}
	tokA2, reusedA2, err := store.GetOrIssueBasicSession(ctx, PrimaryAdminUserID, "admin", "AdminPass123!", hashes[0], "dev:iphone\x00ua:KMReader", "KMReader/1", false)
	if err != nil || !reusedA2 || tokA2 != tokA1 {
		t.Fatalf("second Device A issue should hit cache: tok=%q reused=%v err=%v", tokA2, reusedA2, err)
	}
	tokB1, reusedB1, err := store.GetOrIssueBasicSession(ctx, PrimaryAdminUserID, "admin", "AdminPass123!", hashes[0], "dev:ipad\x00ua:KMReader", "KMReader/1", false)
	if err != nil || reusedB1 || tokB1 == "" || tokB1 == tokA1 {
		t.Fatalf("Device B should get distinct token: tokB=%q tokA=%q reused=%v err=%v", tokB1, tokA1, reusedB1, err)
	}
	// Both Device A and Device B sessions remain valid simultaneously (no mutual eviction!).
	if _, ok, err := store.ValidateSession(ctx, tokA1); err != nil || !ok {
		t.Fatalf("Device A session was evicted by Device B: ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ValidateSession(ctx, tokB1); err != nil || !ok {
		t.Fatalf("Device B session invalid: ok=%v err=%v", ok, err)
	}

	// 3. ValidateSession sliding renewal for remember=0: backdate last_seen_at by 10m and expires_at to +10d -> slides to +30d, keeping remember=0.
	oldLastSeen := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	shortExp := time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at=?, expires_at=? WHERE token_hash=?`, oldLastSeen, shortExp, sha256Hex(tokA1)); err != nil {
		t.Fatal(err)
	}
	sessA, ok, err := store.ValidateSession(ctx, tokA1)
	if err != nil || !ok || !sessA.Refreshed || sessA.Remember {
		t.Fatalf("sliding ValidateSession: ok=%v refreshed=%v remember=%v err=%v", ok, sessA.Refreshed, sessA.Remember, err)
	}
	var newExpStr string
	var newRem int
	if err := store.DB().QueryRowContext(ctx, `SELECT expires_at, remember FROM auth_sessions WHERE token_hash=?`, sha256Hex(tokA1)).Scan(&newExpStr, &newRem); err != nil {
		t.Fatal(err)
	}
	newExp, err := time.Parse(time.RFC3339Nano, newExpStr)
	if err != nil {
		t.Fatal(err)
	}
	if newRem != 0 || newExpStr == PermanentSessionExpiresAt || time.Until(newExp) < 29*24*time.Hour {
		t.Fatalf("expected remember=0 sliding ~30d expiry, got remember=%d expires_at=%q", newRem, newExpStr)
	}

	// 4. Permanent remember=1 session keeps PermanentSessionExpiresAt on refresh.
	tokPerm, _, err := store.GetOrIssueBasicSession(ctx, PrimaryAdminUserID, "admin", "AdminPass123!", hashes[0], "dev:mac\x00ua:KMReader", "KMReader/1", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at=? WHERE token_hash=?`, oldLastSeen, sha256Hex(tokPerm)); err != nil {
		t.Fatal(err)
	}
	sessPerm, ok, err := store.ValidateSession(ctx, tokPerm)
	if err != nil || !ok || !sessPerm.Refreshed || !sessPerm.Remember {
		t.Fatalf("permanent ValidateSession: ok=%v refreshed=%v remember=%v err=%v", ok, sessPerm.Refreshed, sessPerm.Remember, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT expires_at FROM auth_sessions WHERE token_hash=?`, sha256Hex(tokPerm)).Scan(&newExpStr); err != nil {
		t.Fatal(err)
	}
	if newExpStr != PermanentSessionExpiresAt {
		t.Fatalf("permanent session expiry mutated to %q, want %q", newExpStr, PermanentSessionExpiresAt)
	}

	// 5. KickUserSessions clears basicIssuedSessions so subsequent Basic call mints a fresh session.
	if _, err := store.KickUserSessions(ctx, PrimaryAdminUserID); err != nil {
		t.Fatal(err)
	}
	tokA3, reusedA3, err := store.GetOrIssueBasicSession(ctx, PrimaryAdminUserID, "admin", "AdminPass123!", hashes[0], "dev:iphone\x00ua:KMReader", "KMReader/1", false)
	if err != nil || reusedA3 || tokA3 == tokA1 {
		t.Fatalf("post-kick Basic session should mint fresh token: tok=%q reused=%v err=%v", tokA3, reusedA3, err)
	}
}

func TestV452ReadDateSubMillisecondPrecisionAndReleaseDateNormalization(t *testing.T) {
	t.Parallel()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "v452-dates.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()

	if _, err := store.ClaimAdmin(ctx, "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "r1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := nowText()

	// 1. Verify norm_release_date SQL scalar returns SQL NULL on empty, nil, and dirty dates.
	for _, tc := range []struct {
		in      any
		wantVal string
		wantOK  bool
	}{
		{nil, "", false},
		{"", "", false},
		{"   ", "", false},
		{"TBD", "", false},
		{"2023-02-30", "", false},
		{"2023-13-01", "", false},
		{"2023-05-01 garbage", "", false},
		{"2023", "2023-01-01", true},
		{"2023-5", "2023-05-01", true},
		{"2023/2/9", "2023-02-09", true},
		{"2023-5-1", "2023-05-01", true},
		{"2023-06-15T12:34:56.789Z", "2023-06-15", true},
		{"2023-10-01T00:00:00+09:00", "2023-10-01", true},
	} {
		var out sql.NullString
		if err := store.DB().QueryRowContext(ctx, `SELECT norm_release_date(?)`, tc.in).Scan(&out); err != nil {
			t.Fatalf("norm_release_date(%#v): %v", tc.in, err)
		}
		if out.Valid != tc.wantOK || (tc.wantOK && out.String != tc.wantVal) {
			t.Fatalf("norm_release_date(%#v) = (%q, valid=%v), want (%q, valid=%v)",
				tc.in, out.String, out.Valid, tc.wantVal, tc.wantOK)
		}
	}

	// 2. Seed series & books with mixed release dates (including dirty/empty) and sub-ms read_date.
	seriesSeed := []struct {
		id, name, sbmRel, smRel string
	}{
		{"s-year", "YearOnly", "2023", ""},
		{"s-slash", "SlashDate", "2023/2/9", ""},
		{"s-single", "SingleDigit", "2023-5-1", ""},
		{"s-rfc", "RFCDate", "2023-06-15T18:30:00Z", ""},
		{"s-oct", "OctDate", "2023-10-1", ""},
		{"s-dirty", "DirtyDate", "not-a-date", ""},
		{"s-dirty-fallback", "DirtyFallback", "TBD", "2022-8"},
		{"s-empty", "EmptyDate", "", ""},
	}
	for _, s := range seriesSeed {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'lib1',?,?,?,1,?,?,'scan')`, s.id, s.id, s.name, s.name, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,title_sort,release_date,updated_at) VALUES(?,?,?,?,?)`,
			s.id, s.name, s.name, s.smRel, now); err != nil {
			t.Fatal(err)
		}
		bookID := "b-" + s.id
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'lib1',?,?,?,'Vol 01.cbz',1000,'',1,?,?,'scan')`, bookID, s.id, bookID, s.id, now, now); err != nil {
			t.Fatal(err)
		}
		bookRel := s.sbmRel
		if bookRel == "" {
			bookRel = s.smRel
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,release_date,updated_at) VALUES(?,?,?)`, bookID, bookRel, now); err != nil {
			t.Fatal(err)
		}
		// Seed series_books_metadata AFTER book_metadata so trg_series_books_metadata_recompute
		// does not overwrite the dirty/partial test release_date values.
		if s.sbmRel != "" {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_books_metadata(series_id,release_date,updated_at) VALUES(?,?,?)
ON CONFLICT(series_id) DO UPDATE SET release_date=excluded.release_date`,
				s.id, s.sbmRel, now); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Sub-millisecond timestamp whose microseconds (.123900) round UP to .124 in SQLite strftime('%f'),
	// exposing any Go truncation mismatch (.123 vs .124).
	const exactSubMs = "2026-03-10T10:00:00.123900Z"
	const exactSubMsTZ = "2026-03-10T18:00:00.123900+08:00"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,read_date,updated_at)
VALUES('reader','b-s-year','s-year',5,0,?,?)`, exactSubMs, exactSubMs); err != nil {
		t.Fatal(err)
	}

	uCtx := WithUserScope(ctx, User{ID: "reader", Role: RoleUser, AllLibraries: true}.Scope())

	// 2a. readDate precision alignment on SeriesPage & BooksPage (exact is, after, before, isnot).
	for _, tsVal := range []string{exactSubMs, exactSubMsTZ} {
		sIs, _, err := store.SeriesPage(uCtx, SeriesQuery{Size: 20, Filter: &FilterNode{Field: "readdate", Op: "is", Value: tsVal}})
		if err != nil || len(sIs) != 1 || sIs[0].ID != "s-year" {
			t.Fatalf("SeriesPage readDate is %q = %+v (err=%v), want [s-year]", tsVal, sIs, err)
		}
		sAfter, _, err := store.SeriesPage(uCtx, SeriesQuery{Size: 20, Filter: &FilterNode{Field: "readdate", Op: "after", Value: tsVal}})
		if err != nil || len(sAfter) != 0 {
			t.Fatalf("SeriesPage readDate after exact %q = %+v (err=%v), want empty", tsVal, sAfter, err)
		}
		sBefore, _, err := store.SeriesPage(uCtx, SeriesQuery{Size: 20, Filter: &FilterNode{Field: "readdate", Op: "before", Value: tsVal}})
		if err != nil || len(sBefore) != 0 {
			t.Fatalf("SeriesPage readDate before exact %q = %+v (err=%v), want empty", tsVal, sBefore, err)
		}
		bIs, _, err := store.BooksPage(uCtx, BookQuery{Size: 20, Filter: &FilterNode{Field: "readdate", Op: "is", Value: tsVal}})
		if err != nil || len(bIs) != 1 || bIs[0].ID != "b-s-year" {
			t.Fatalf("BooksPage readDate is %q = %+v (err=%v), want [b-s-year]", tsVal, bIs, err)
		}
		bAfter, _, err := store.BooksPage(uCtx, BookQuery{Size: 20, Filter: &FilterNode{Field: "readdate", Op: "after", Value: tsVal}})
		if err != nil || len(bAfter) != 0 {
			t.Fatalf("BooksPage readDate after exact %q = %+v (err=%v), want empty", tsVal, bAfter, err)
		}
	}

	// 2b. SeriesPage releaseDate sorting (ASC and DESC): chronological order with dirty/empty strictly NULLS LAST.
	sAsc, _, err := store.SeriesPage(uCtx, SeriesQuery{Size: 20, Sorts: []string{"booksMetadata.releaseDate,asc"}})
	if err != nil {
		t.Fatal(err)
	}
	gotAsc := make([]string, len(sAsc))
	for i, s := range sAsc {
		gotAsc[i] = s.ID
	}
	wantAsc := []string{"s-dirty-fallback", "s-year", "s-slash", "s-single", "s-rfc", "s-oct", "s-dirty", "s-empty"}
	if !slices.Equal(gotAsc, wantAsc) {
		t.Fatalf("SeriesPage releaseDate ASC = %v, want %v", gotAsc, wantAsc)
	}

	sDesc, _, err := store.SeriesPage(uCtx, SeriesQuery{Size: 20, Sorts: []string{"booksMetadata.releaseDate,desc"}})
	if err != nil {
		t.Fatal(err)
	}
	gotDesc := make([]string, len(sDesc))
	for i, s := range sDesc {
		gotDesc[i] = s.ID
	}
	wantDesc := []string{"s-oct", "s-rfc", "s-single", "s-slash", "s-year", "s-dirty-fallback", "s-dirty", "s-empty"}
	if !slices.Equal(gotDesc, wantDesc) {
		t.Fatalf("SeriesPage releaseDate DESC = %v, want %v", gotDesc, wantDesc)
	}

	// 2c. BooksPage releaseDate sorting (ASC and DESC): chronological order with dirty/empty strictly NULLS LAST.
	bAsc, _, err := store.BooksPage(uCtx, BookQuery{Size: 20, Sorts: []string{"metadata.releaseDate,asc"}})
	if err != nil {
		t.Fatal(err)
	}
	gotBAsc := make([]string, len(bAsc))
	for i, b := range bAsc {
		gotBAsc[i] = b.ID
	}
	wantBAsc := []string{"b-s-year", "b-s-slash", "b-s-single", "b-s-rfc", "b-s-oct", "b-s-dirty", "b-s-dirty-fallback", "b-s-empty"}
	if !slices.Equal(gotBAsc, wantBAsc) {
		t.Fatalf("BooksPage releaseDate ASC = %v, want %v", gotBAsc, wantBAsc)
	}

	// 2d. releaseDate filtering: RHS normalization + dirty rows excluded from after/before/is + invalid val behavior.
	seriesFilterIDs := func(op, val string) []string {
		t.Helper()
		items, _, err := store.SeriesPage(uCtx, SeriesQuery{
			Size:   20,
			Sort:   "metadata.titleSort,asc",
			Filter: &FilterNode{Field: "releasedate", Op: op, Value: val},
		})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(items))
		for i, s := range items {
			out[i] = s.ID
		}
		return out
	}
	if got := seriesFilterIDs("is", "2023/5/1"); !slices.Equal(got, []string{"s-single"}) {
		t.Fatalf("releaseDate is 2023/5/1 = %v, want [s-single]", got)
	}
	if got := seriesFilterIDs("after", "2023-5"); !slices.Equal(got, []string{"s-oct", "s-rfc"}) {
		t.Fatalf("releaseDate after 2023-5 = %v, want [s-oct s-rfc]", got)
	}
	if got := seriesFilterIDs("before", "2023"); !slices.Equal(got, []string{"s-dirty-fallback"}) {
		t.Fatalf("releaseDate before 2023 = %v, want [s-dirty-fallback]", got)
	}
	if got := seriesFilterIDs("isnull", ""); !slices.Equal(got, []string{"s-dirty", "s-empty"}) {
		t.Fatalf("releaseDate isNull = %v, want [s-dirty s-empty]", got)
	}
	// Invalid RHS val: after/before/is return empty ("0"), isnot returns all ("1").
	for _, op := range []string{"after", "before", "is"} {
		if got := seriesFilterIDs(op, "not-a-valid-date"); len(got) != 0 {
			t.Fatalf("releaseDate %s invalid val = %v, want empty", op, got)
		}
	}
	if got := seriesFilterIDs("isnot", "not-a-valid-date"); len(got) != len(seriesSeed) {
		t.Fatalf("releaseDate isnot invalid val count = %d, want %d", len(got), len(seriesSeed))
	}
}
