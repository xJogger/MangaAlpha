package database

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func wbImportedCoverRef(hexChar string) string {
	return strings.Repeat(hexChar, 64) + ".jpg"
}

func wbCreateImportedFile(t *testing.T, root, ref string) string {
	t.Helper()
	p, ok := importedcover.Path(root, ref)
	if !ok {
		t.Fatalf("invalid imported cover ref %q", ref)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("cover-bytes-"+ref[:8]), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func wbInstallCleanupTracker(t *testing.T, store *Store, coverRoot string) *[]string {
	t.Helper()
	var mu sync.Mutex
	var deleted []string
	store.SetImportedCoverCleanup(func(ctx context.Context, refs []string) {
		for _, ref := range refs {
			referenced, err := store.IsImportedCoverRefReferenced(ctx, ref)
			if err != nil {
				t.Errorf("IsImportedCoverRefReferenced(%q): %v", ref, err)
				continue
			}
			if !referenced {
				if p, ok := importedcover.Path(coverRoot, ref); ok {
					_ = os.Remove(p)
				}
				mu.Lock()
				deleted = append(deleted, ref)
				mu.Unlock()
			}
		}
	})
	return &deleted
}

func wbInsertPhysicalSeriesAndBook(t *testing.T, store *Store, libID, seriesID, relPath, bookID, bookName string, size int64) {
	t.Helper()
	now := nowText()
	if _, err := store.DB().ExecContext(t.Context(), `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'sc1')`, seriesID, libID, seriesID, filepath.Base(relPath), relPath, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',1,?,?,'sc1')`, bookID, seriesID, libID, relPath+"/"+bookName, seriesID, bookName, size, now, now); err != nil {
		t.Fatal(err)
	}
}

func wbCurateFullUnionState(
	t *testing.T,
	store *Store,
	ctx context.Context,
	coverRoot string,
	uSeries Series,
	uBook Book,
	seriesCoverRef, bookCoverRef string,
) (Collection, ReadList) {
	t.Helper()
	col, err := store.CreateCollection(ctx, "心血收藏夹-"+uSeries.ID[:8], true, []string{uSeries.ID})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "心血阅读列表-"+uBook.ID[:8], "说明", true, []string{uBook.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSeriesOneShotOverride(ctx, uSeries.ID, true); err != nil {
		t.Fatal(err)
	}

	// Lock all 17 series_metadata fields + manual match + taxonomy.
	bgmID := int64(88001)
	score := 8.9
	rank := 12
	age := 15
	totalBooks := 12
	totalEps := 120
	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
		SeriesID:            uSeries.ID,
		BgmSubjectID:        &bgmID,
		ScrapeStatus:        ScrapeStatusMatched,
		ScrapeConfidence:    1.0,
		ExtSourceID:         "ext-src",
		ExtEntryID:          "ext-entry-88",
		ExtCoverURL:         "https://example.invalid/ext-series.jpg",
		MatchOrigin:         "manual",
		CoverSource:         "external",
		BgmCoverURL:         "https://example.invalid/bgm-series.jpg",
		BgmScore:            &score,
		BgmRank:             &rank,
		Status:              "ENDED",
		StatusLock:          true,
		Title:               "联合手工标题",
		TitleLock:           true,
		TitleSort:           "lianhe-shougong",
		TitleSortLock:       true,
		Summary:             "联合手工简介",
		SummaryLock:         true,
		ReadingDirection:    "RIGHT_TO_LEFT",
		ReadingDirLock:      true,
		Publisher:           "联合出版社",
		PublisherLock:       true,
		AgeRating:           &age,
		AgeRatingLock:       true,
		Language:            "zh",
		LanguageLock:        true,
		TotalBookCount:      &totalBooks,
		TotalBookCountLock:  true,
		TotalEpisodeCount:   &totalEps,
		ReleaseDate:         "2024-05-01",
		ReleaseDateLock:     true,
		Genres:              []string{"科幻", "悬疑"},
		GenresLock:          true,
		Tags:                []string{"神作", "完结"},
		TagsLock:            true,
		Authors:             []Author{{Name: "联合大师", Role: "writer"}},
		AuthorsLock:         true,
		AlternateTitles:     []AlternateTitle{{Label: "原名", Title: "Union Original"}},
		AlternateTitlesLock: true,
		Links:               []WebLink{{Label: "官网", URL: "https://example.invalid/work"}},
		LinksLock:           true,
		SharingLabels:       []string{"精选"},
		SharingLabelsLock:   true,
		IsNSFW:              true,
		NSFWLock:            true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertSeriesSourceBindings(ctx, []SeriesSourceBinding{
		{
			SeriesID:    uSeries.ID,
			SourceID:    "ext-src",
			EntryID:     "ext-entry-88",
			MatchOrigin: "manual",
			Confidence:  1.0,
		},
	}); err != nil {
		t.Fatal(err)
	}
	wbCreateImportedFile(t, coverRoot, seriesCoverRef)
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{
		{
			SeriesID:  uSeries.ID,
			SourceID:  CoverCandidateSourceManual,
			CoverKind: CoverKindImportedFile,
			CoverRef:  seriesCoverRef,
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Curate book_metadata: locked fields + explicit_empty + agent binding + custom cover + imported cover.
	bTitle := "单册手工标题"
	bSummary := "单册手工简介"
	bNum := "01"
	bNumSort := 1.5
	bRelease := "2024-06-01"
	bEmptyISBN := ""
	bAuthors := []Author{{Name: "单册作者", Role: "penciller"}}
	bTags := []string{"限定版"}
	bLinks := []Link{{Label: "条目", URL: "https://example.invalid/book1"}}
	yes := true
	if err := store.PatchBookMetadata(ctx, uBook.ID, BookMetadataPatch{
		Title:           &bTitle,
		TitleLock:       &yes,
		Summary:         &bSummary,
		SummaryLock:     &yes,
		Number:          &bNum,
		NumberLock:      &yes,
		NumberSort:      &bNumSort,
		NumberSortLock:  &yes,
		ReleaseDate:     &bRelease,
		ReleaseDateLock: &yes,
		ISBN:            &bEmptyISBN, // unlocked explicit-empty clear
		Authors:         &bAuthors,
		AuthorsLock:     &yes,
		Tags:            &bTags,
		TagsLock:        &yes,
		Links:           &bLinks,
		LinksLock:       &yes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, uBook.ID, BookScrapedMetadata{
		BgmSubjectID: 99001,
		BgmCoverURL:  "https://example.invalid/bgm-book.jpg",
		ExtSourceID:  "ext-src",
		ExtEntryID:   "ext-book-99",
		MatchOrigin:  "agent",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCustomCover(ctx, uBook.ID, "custom_book_1.jpg", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookSourceBindings(ctx, []BookSourceBinding{
		{
			BookID:        uBook.ID,
			SourceID:      "ext-src",
			SeriesEntryID: "ext-entry-88",
			EntryID:       "ext-book-99",
			MatchOrigin:   "agent",
			Confidence:    0.98,
		},
	}); err != nil {
		t.Fatal(err)
	}
	wbCreateImportedFile(t, coverRoot, bookCoverRef)
	if err := store.UpsertBookCoverCandidates(ctx, []BookCoverCandidate{
		{
			BookID:    uBook.ID,
			SourceID:  CoverCandidateSourceManual,
			CoverKind: CoverKindImportedFile,
			CoverRef:  bookCoverRef,
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	return col, rl
}

func wbAssertPhysicalStatePreserved(
	t *testing.T,
	store *Store,
	ctx context.Context,
	coverRoot string,
	physSeriesID, physBookID string,
	colID, rlID string,
	seriesCoverRef, bookCoverRef string,
) {
	t.Helper()
	nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})

	// Collection & ReadList visible on physical source.
	col, err := store.CollectionByID(nsfwCtx, colID)
	if err != nil || !slices.Contains(col.SeriesIDs, physSeriesID) {
		t.Fatalf("CollectionByID(%s) missing %s: ids=%v err=%v", colID, physSeriesID, col.SeriesIDs, err)
	}
	rl, err := store.ReadListByID(nsfwCtx, rlID)
	if err != nil || !slices.Contains(rl.BookIDs, physBookID) {
		t.Fatalf("ReadListByID(%s) missing %s: ids=%v err=%v", rlID, physBookID, rl.BookIDs, err)
	}

	// Series one_shot_override + locked metadata + manual match + taxonomy + bindings + cover.
	ps, err := store.SeriesByID(nsfwCtx, physSeriesID)
	if err != nil {
		t.Fatalf("SeriesByID(%s): %v", physSeriesID, err)
	}
	if !ps.OneShotOverride {
		t.Fatalf("series %s lost one_shot_override", physSeriesID)
	}
	sm, err := store.SeriesMetadataByID(nsfwCtx, ps)
	if err != nil {
		t.Fatalf("SeriesMetadataByID(%s): %v", physSeriesID, err)
	}
	if !sm.TitleLock || sm.Title != "联合手工标题" || !sm.TitleSortLock || sm.TitleSort != "lianhe-shougong" ||
		!sm.SummaryLock || sm.Summary != "联合手工简介" || !sm.StatusLock || sm.Status != "ENDED" ||
		!sm.ReadingDirLock || sm.ReadingDirection != "RIGHT_TO_LEFT" ||
		!sm.PublisherLock || sm.Publisher != "联合出版社" ||
		!sm.AgeRatingLock || sm.AgeRating == nil || *sm.AgeRating != 15 ||
		!sm.LanguageLock || sm.Language != "zh" ||
		!sm.TotalBookCountLock || sm.TotalBookCount == nil || *sm.TotalBookCount != 12 ||
		!sm.ReleaseDateLock || sm.ReleaseDate != "2024-05-01" ||
		!sm.GenresLock || !slices.Equal(sm.Genres, []string{"科幻", "悬疑"}) ||
		!sm.TagsLock || !slices.Equal(sm.Tags, []string{"神作", "完结"}) ||
		!sm.AuthorsLock || len(sm.Authors) != 1 || sm.Authors[0].Name != "联合大师" ||
		!sm.AlternateTitlesLock || len(sm.AlternateTitles) != 1 ||
		!sm.LinksLock || len(sm.Links) != 1 ||
		!sm.SharingLabelsLock || !slices.Equal(sm.SharingLabels, []string{"精选"}) ||
		!sm.NSFWLock || !sm.IsNSFW {
		t.Fatalf("series %s locked metadata mismatch: %+v", physSeriesID, sm)
	}
	if sm.MatchOrigin != "manual" || sm.BgmSubjectID == nil || *sm.BgmSubjectID != 88001 ||
		sm.ExtSourceID != "ext-src" || sm.ExtEntryID != "ext-entry-88" || sm.CoverSource != "external" {
		t.Fatalf("series %s manual match mismatch: %+v", physSeriesID, sm)
	}
	// Verify taxonomy index tables synced.
	var genreCount, tagCount, authorCount int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_genres WHERE series_id=?`, physSeriesID).Scan(&genreCount)
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_tags WHERE series_id=?`, physSeriesID).Scan(&tagCount)
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_authors WHERE series_id=?`, physSeriesID).Scan(&authorCount)
	if genreCount != 2 || tagCount != 2 || authorCount != 1 {
		t.Fatalf("series %s taxonomy tables not synced: genres=%d tags=%d authors=%d", physSeriesID, genreCount, tagCount, authorCount)
	}
	sBindings, err := store.ListSeriesSourceBindings(ctx, physSeriesID)
	if err != nil || len(sBindings) != 1 || sBindings[0].EntryID != "ext-entry-88" || sBindings[0].MatchOrigin != "manual" {
		t.Fatalf("series %s bindings mismatch: %+v err=%v", physSeriesID, sBindings, err)
	}
	sCovers, err := store.ListSeriesCoverCandidates(ctx, physSeriesID)
	if err != nil || len(sCovers) != 1 || sCovers[0].SourceID != CoverCandidateSourceManual || sCovers[0].CoverRef != seriesCoverRef {
		t.Fatalf("series %s cover candidates mismatch: %+v err=%v", physSeriesID, sCovers, err)
	}
	if p, ok := importedcover.Path(coverRoot, seriesCoverRef); !ok {
		t.Fatal("invalid seriesCoverRef")
	} else if _, err := os.Stat(p); err != nil {
		t.Fatalf("series imported cover file was deleted: %v", err)
	}

	// Book locked metadata + explicit_empty + agent binding + custom cover + imported cover.
	bm, ok, err := store.BookMetadataByID(ctx, physBookID)
	if err != nil || !ok {
		t.Fatalf("BookMetadataByID(%s): ok=%v err=%v", physBookID, ok, err)
	}
	if !bm.TitleLock || bm.Title != "单册手工标题" || !bm.SummaryLock || bm.Summary != "单册手工简介" ||
		!bm.NumberLock || bm.Number != "01" ||
		!bm.NumberSortLock || bm.NumberSort == nil || *bm.NumberSort != 1.5 ||
		!bm.ReleaseDateLock || bm.ReleaseDate != "2024-06-01" ||
		bm.explicitEmpty&bookISBNOverride == 0 ||
		!bm.AuthorsLock || len(bm.Authors) != 1 || bm.Authors[0].Name != "单册作者" ||
		!bm.TagsLock || !slices.Equal(bm.Tags, []string{"限定版"}) ||
		!bm.LinksLock || len(bm.Links) != 1 {
		t.Fatalf("book %s locked metadata mismatch: %+v", physBookID, bm)
	}
	if bm.MatchOrigin != "agent" || bm.BgmSubjectID != 99001 || bm.ExtSourceID != "ext-src" || bm.ExtEntryID != "ext-book-99" ||
		bm.CustomCoverPath != "custom_book_1.jpg" || bm.CoverSource != "custom" {
		t.Fatalf("book %s binding/cover mismatch: %+v", physBookID, bm)
	}
	bBindings, err := store.ListBookSourceBindings(ctx, physBookID)
	if err != nil || len(bBindings) != 1 || bBindings[0].EntryID != "ext-book-99" || bBindings[0].MatchOrigin != "agent" {
		t.Fatalf("book %s bindings mismatch: %+v err=%v", physBookID, bBindings, err)
	}
	bCovers, err := store.ListBookCoverCandidates(ctx, physBookID)
	if err != nil || len(bCovers) != 1 || bCovers[0].SourceID != CoverCandidateSourceManual || bCovers[0].CoverRef != bookCoverRef {
		t.Fatalf("book %s cover candidates mismatch: %+v err=%v", physBookID, bCovers, err)
	}
	if p, ok := importedcover.Path(coverRoot, bookCoverRef); !ok {
		t.Fatal("invalid bookCoverRef")
	} else if _, err := os.Stat(p); err != nil {
		t.Fatalf("book imported cover file was deleted: %v", err)
	}
}

func TestUnionWritebackDisableSingleMemberLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-disable.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_a", Name: "Lib A", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Manga1", "b_a1", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}

	sCoverRef := wbImportedCoverRef("a")
	bCoverRef := wbImportedCoverRef("b")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesList[0], uBooks[0], sCoverRef, bCoverRef)

	// Disable the sole member library and refresh the union (triggers deleteUnionCatalogRows).
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on disable: %v", *deletedRefs)
	}

	// While disabled, physical library must not ghost in visible collections/readlists.
	nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	colWhileDisabled, err := store.CollectionByID(nsfwCtx, col.ID)
	if err != nil || len(colWhileDisabled.SeriesIDs) != 0 || !colWhileDisabled.Filtered {
		t.Fatalf("disabled physical series leaked into visible collection: %+v err=%v", colWhileDisabled, err)
	}

	// Dissolve union and re-enable lib_a -> everything immediately visible!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=1 WHERE id='lib_a'`); err != nil {
		t.Fatal(err)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a", "b_a1", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestUnionWritebackRemoveMemberLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-remove.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	for _, id := range []string{"lib_a", "lib_b"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a_only", "RootA/OnlyA", "b_a_only", "Vol 01.cbz", 1024)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b_only", "RootB/OnlyB", "b_b_only", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 2 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	var uSeriesA Series
	for _, s := range uSeriesList {
		if s.Name == "OnlyA" {
			uSeriesA = s
		}
	}
	uBooksA, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesA.ID, Unpaged: true})
	if err != nil || len(uBooksA) != 1 {
		t.Fatalf("union books A: len=%d err=%v", len(uBooksA), err)
	}

	sCoverRef := wbImportedCoverRef("c")
	bCoverRef := wbImportedCoverRef("d")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesA, uBooksA[0], sCoverRef, bCoverRef)

	// Remove lib_a from the union while keeping lib_b.
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_b"}); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on member removal: %v", *deletedRefs)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a_only", "b_a_only", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestUnionWritebackDeleteUnionLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-delete-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	for _, id := range []string{"lib_a", "lib_b"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Shared", "b_a1", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/Shared", "b_b1", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}

	sCoverRef := wbImportedCoverRef("e")
	bCoverRef := wbImportedCoverRef("f")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesList[0], uBooks[0], sCoverRef, bCoverRef)

	// Delete the entire union library directly -> writeback must preserve state on BOTH physical layers!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on union DeleteLibrary: %v", *deletedRefs)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a", "b_a1", col.ID, rl.ID, sCoverRef, bCoverRef)
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_b", "b_b1", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestUnionWritebackStaggeredDisablePreservesIndependentPhysicalLocks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-staggered.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	for _, id := range []string{"lib_a", "lib_b"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Shared", "b_a1", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/Shared", "b_b1", "Vol 01.cbz", 1024)

	// Give physical lib_a its OWN independent manual locks, manual match, and manual cover BEFORE union creation.
	physBgmID := int64(11111)
	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
		SeriesID:     "s_a",
		BgmSubjectID: &physBgmID,
		ScrapeStatus: ScrapeStatusMatched,
		MatchOrigin:  "manual",
		Title:        "物理A独立锁定标题",
		TitleLock:    true,
		CoverSource:  CoverSourceAuto,
	}); err != nil {
		t.Fatal(err)
	}
	physACoverRef := wbImportedCoverRef("1")
	wbCreateImportedFile(t, coverRoot, physACoverRef)
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{
		{
			SeriesID:  "s_a",
			SourceID:  CoverCandidateSourceManual,
			CoverKind: CoverKindImportedFile,
			CoverRef:  physACoverRef,
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	physBookTitle := "物理单册A独立锁定标题"
	yes := true
	if err := store.PatchBookMetadata(ctx, "b_a1", BookMetadataPatch{
		Title:     &physBookTitle,
		TitleLock: &yes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, "b_a1", BookScrapedMetadata{
		BgmSubjectID: 22222,
		MatchOrigin:  "manual",
	}); err != nil {
		t.Fatal(err)
	}

	// Create union [lib_a, lib_b].
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}
	uSeries, uBook := uSeriesList[0], uBooks[0]

	// On union, edit additional fields + override title/match + add imported ext cover + collection/readlist.
	col, err := store.CreateCollection(ctx, "错位停用收藏夹", true, []string{uSeries.ID})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "错位停用阅读列表", "", true, []string{uBook.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSeriesOneShotOverride(ctx, uSeries.ID, true); err != nil {
		t.Fatal(err)
	}
	unionBgmID := int64(99999)
	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
		SeriesID:      uSeries.ID,
		BgmSubjectID:  &unionBgmID,
		ScrapeStatus:  ScrapeStatusMatched,
		MatchOrigin:   "agent",
		Title:         "联合新标题",
		TitleLock:     true,
		Summary:       "联合锁定简介",
		SummaryLock:   true,
		Publisher:     "联合社",
		PublisherLock: true,
		Genres:        []string{"奇幻"},
		GenresLock:    true,
		Tags:          []string{"史诗"},
		TagsLock:      true,
		Authors:       []Author{{Name: "联合作者", Role: "writer"}},
		AuthorsLock:   true,
		CoverSource:   "external",
	}); err != nil {
		t.Fatal(err)
	}
	unionExtCover := wbImportedCoverRef("2")
	wbCreateImportedFile(t, coverRoot, unionExtCover)
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{
		{
			SeriesID:  uSeries.ID,
			SourceID:  "ext-market",
			CoverKind: CoverKindImportedFile,
			CoverRef:  unionExtCover,
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	uBookTitle := "联合单册标题"
	uBookSummary := "联合单册简介"
	if err := store.PatchBookMetadata(ctx, uBook.ID, BookMetadataPatch{
		Title:       &uBookTitle,
		TitleLock:   &yes,
		Summary:     &uBookSummary,
		SummaryLock: &yes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, uBook.ID, BookScrapedMetadata{
		BgmSubjectID: 77777,
		MatchOrigin:  "agent",
	}); err != nil {
		t.Fatal(err)
	}
	unionBookImpCover := wbImportedCoverRef("3")
	wbCreateImportedFile(t, coverRoot, unionBookImpCover)
	if err := store.UpsertBookCoverCandidates(ctx, []BookCoverCandidate{
		{
			BookID:    uBook.ID,
			SourceID:  "ext-market",
			CoverKind: CoverKindImportedFile,
			CoverRef:  unionBookImpCover,
			NSFWKnown: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Step 1: Disable lib_a first -> union row survives backed by lib_b -> triggers writeUnion*Changes departing writeback!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	// While lib_a is disabled, only uSeries is visible in collection (no ghost duplicate for s_a).
	colMid, err := store.CollectionByID(ctx, col.ID)
	if err != nil || len(colMid.SeriesIDs) != 1 || colMid.SeriesIDs[0] != uSeries.ID {
		t.Fatalf("mid-disable collection = %+v err=%v, want only union series", colMid, err)
	}

	// Step 2: Disable lib_b -> union row is now deleted via deleteUnionCatalogRows -> writes back to lib_b!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted during staggered disable: %v", *deletedRefs)
	}

	// Step 3: Dissolve union and re-enable both lib_a and lib_b.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=1 WHERE id IN ('lib_a','lib_b')`); err != nil {
		t.Fatal(err)
	}

	// Both physical sources must be in Collection & ReadList.
	colFinal, err := store.CollectionByID(ctx, col.ID)
	if err != nil || !slices.Contains(colFinal.SeriesIDs, "s_a") || !slices.Contains(colFinal.SeriesIDs, "s_b") {
		t.Fatalf("final collection missing s_a or s_b: %+v err=%v", colFinal.SeriesIDs, err)
	}
	rlFinal, err := store.ReadListByID(ctx, rl.ID)
	if err != nil || !slices.Contains(rlFinal.BookIDs, "b_a1") || !slices.Contains(rlFinal.BookIDs, "b_b1") {
		t.Fatalf("final readlist missing b_a1 or b_b1: %+v err=%v", rlFinal.BookIDs, err)
	}

	// Verify s_a preserved its OWN independent TitleLock, manual match, and manual cover,
	// while receiving unlocked-on-A fields (Summary, Publisher, Genres/Tags/Authors, one_shot_override, ext cover).
	sA, err := store.SeriesByID(ctx, "s_a")
	if err != nil || !sA.OneShotOverride {
		t.Fatalf("s_a one_shot_override lost: %+v err=%v", sA, err)
	}
	smA, err := store.SeriesMetadataByID(ctx, sA)
	if err != nil {
		t.Fatal(err)
	}
	if smA.Title != "物理A独立锁定标题" || !smA.TitleLock {
		t.Fatalf("s_a independent TitleLock was overwritten: %+v", smA)
	}
	if smA.MatchOrigin != "manual" || smA.BgmSubjectID == nil || *smA.BgmSubjectID != 11111 {
		t.Fatalf("s_a independent manual match was overwritten: %+v", smA)
	}
	if !smA.SummaryLock || smA.Summary != "联合锁定简介" || !smA.PublisherLock || smA.Publisher != "联合社" ||
		!smA.GenresLock || !slices.Equal(smA.Genres, []string{"奇幻"}) {
		t.Fatalf("s_a did not receive union locked non-conflicting fields: %+v", smA)
	}
	sACovers, err := store.ListSeriesCoverCandidates(ctx, "s_a")
	if err != nil {
		t.Fatal(err)
	}
	coverMapA := make(map[string]string, len(sACovers))
	for _, c := range sACovers {
		coverMapA[c.SourceID] = c.CoverRef
	}
	if coverMapA[CoverCandidateSourceManual] != physACoverRef || coverMapA["ext-market"] != unionExtCover {
		t.Fatalf("s_a cover candidates = %+v, want manual=%s and ext-market=%s", coverMapA, physACoverRef, unionExtCover)
	}

	// Verify b_a1 preserved its OWN independent TitleLock & manual match while receiving SummaryLock & ext cover.
	bmA, ok, err := store.BookMetadataByID(ctx, "b_a1")
	if err != nil || !ok {
		t.Fatalf("b_a1 metadata: ok=%v err=%v", ok, err)
	}
	if bmA.Title != "物理单册A独立锁定标题" || !bmA.TitleLock || bmA.MatchOrigin != "manual" || bmA.BgmSubjectID != 22222 {
		t.Fatalf("b_a1 independent lock/match was overwritten: %+v", bmA)
	}
	if !bmA.SummaryLock || bmA.Summary != "联合单册简介" {
		t.Fatalf("b_a1 did not receive union locked summary: %+v", bmA)
	}

	// Verify s_b and b_b1 (which had no prior locks) received ALL union fields.
	sB, err := store.SeriesByID(ctx, "s_b")
	if err != nil || !sB.OneShotOverride {
		t.Fatalf("s_b one_shot_override lost: %+v err=%v", sB, err)
	}
	smB, err := store.SeriesMetadataByID(ctx, sB)
	if err != nil {
		t.Fatal(err)
	}
	if !smB.TitleLock || smB.Title != "联合新标题" || smB.MatchOrigin != "agent" ||
		smB.BgmSubjectID == nil || *smB.BgmSubjectID != 99999 || !smB.SummaryLock || smB.Summary != "联合锁定简介" {
		t.Fatalf("s_b did not receive full union state: %+v", smB)
	}
	bmB, ok, err := store.BookMetadataByID(ctx, "b_b1")
	if err != nil || !ok || !bmB.TitleLock || bmB.Title != "联合单册标题" || !bmB.SummaryLock || bmB.Summary != "联合单册简介" ||
		bmB.MatchOrigin != "agent" || bmB.BgmSubjectID != 77777 {
		t.Fatalf("b_b1 did not receive full union state: ok=%v err=%v bm=%+v", ok, err, bmB)
	}
}

func TestCollectionAndReadListPatchPreservesInvisibleEntries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "patch-preserve.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "lib_vis", Name: "Visible", ProviderType: ProviderLocal, RootCID: "local:/vis", RootPath: "/vis", Enabled: true},
		{ID: "lib_off", Name: "Offline", ProviderType: ProviderLocal, RootCID: "local:/off", RootPath: "/off", Enabled: true},
		{ID: "lib_scope", Name: "OutOfScope", ProviderType: ProviderLocal, RootCID: "local:/scope", RootPath: "/scope", Enabled: true},
		{ID: "lib_member", Name: "UnionMember", ProviderType: ProviderLocal, RootCID: "local:/member", RootPath: "/member", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_v1", "Vis/S1", "b_v1", "V1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_v2", "Vis/S2", "b_v2", "V2.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_nsfw", "Vis/NSFW", "b_nsfw", "N1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_off", "s_off", "Off/S", "b_off", "O1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_scope", "s_scope", "Scope/S", "b_scope", "SC1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_member", "s_mem", "Mem/S", "b_mem", "M1.cbz", 100)

	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{SeriesID: "s_nsfw", IsNSFW: true, NSFWLock: true}); err != nil {
		t.Fatal(err)
	}

	// Create collection & readlist with all 5 initial items while everything is visible to admin.
	adminAllCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	col, err := store.CreateCollection(adminAllCtx, "保护测试收藏夹", true, []string{"s_v1", "s_off", "s_scope", "s_mem", "s_nsfw"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(adminAllCtx, "保护测试阅读列表", "", true, []string{"b_v1", "b_off", "b_scope", "b_mem", "b_nsfw"})
	if err != nil {
		t.Fatal(err)
	}

	// Make 4 items invisible:
	// 1. lib_off disabled
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_off'`); err != nil {
		t.Fatal(err)
	}
	// 2. lib_member enrolled in an active union (re-insert physical membership row to simulate written-back hidden member)
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionMem", true, []string{"lib_member"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO collection_series(collection_id,series_id,position) VALUES(?,'s_mem',99)`, col.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO readlist_books(readlist_id,book_id,position) VALUES(?,'b_mem',99)`, rl.ID); err != nil {
		t.Fatal(err)
	}

	// 3 & 4. Caller context hides lib_scope (via HiddenLibraries) and disables ShowNSFW.
	patchCtx := WithUserScope(ctx, UserScope{
		UserID:          "admin",
		IsAdmin:         true,
		AllLibraries:    true,
		HiddenLibraries: map[string]struct{}{"lib_scope": {}},
		AllowNSFW:       true,
		ShowNSFW:        false,
	})

	// PATCH collection & readlist: replace s_v1 -> s_v2 and b_v1 -> b_v2.
	newSeries := []string{"s_v2"}
	updatedCol, err := store.UpdateCollection(patchCtx, col.ID, nil, nil, &newSeries)
	if err != nil {
		t.Fatal(err)
	}
	if !updatedCol.Filtered || !slices.Equal(updatedCol.SeriesIDs, []string{"s_v2"}) {
		t.Fatalf("updatedCol visible = %+v, want Filtered=true SeriesIDs=[s_v2]", updatedCol)
	}
	newBooks := []string{"b_v2"}
	updatedRL, err := store.UpdateReadList(patchCtx, rl.ID, nil, nil, nil, &newBooks)
	if err != nil {
		t.Fatal(err)
	}
	if !updatedRL.Filtered || !slices.Equal(updatedRL.BookIDs, []string{"b_v2"}) {
		t.Fatalf("updatedRL visible = %+v, want Filtered=true BookIDs=[b_v2]", updatedRL)
	}

	// Re-enable lib_off, dissolve unionLib, and inspect with full admin NSFW context:
	// s_v1/b_v1 must be replaced by s_v2/b_v2, while ALL 4 invisible items MUST survive!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=1 WHERE id='lib_off'`); err != nil {
		t.Fatal(err)
	}
	restoredCol, err := store.CollectionByID(adminAllCtx, col.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(restoredCol.SeriesIDs, "s_v1") {
		t.Fatalf("visible removed s_v1 should not remain: %v", restoredCol.SeriesIDs)
	}
	for _, want := range []string{"s_v2", "s_off", "s_scope", "s_mem", "s_nsfw"} {
		if !slices.Contains(restoredCol.SeriesIDs, want) {
			t.Fatalf("restored collection lost %q: %v", want, restoredCol.SeriesIDs)
		}
	}
	restoredRL, err := store.ReadListByID(adminAllCtx, rl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(restoredRL.BookIDs, "b_v1") {
		t.Fatalf("visible removed b_v1 should not remain: %v", restoredRL.BookIDs)
	}
	for _, want := range []string{"b_v2", "b_off", "b_scope", "b_mem", "b_nsfw"} {
		if !slices.Contains(restoredRL.BookIDs, want) {
			t.Fatalf("restored readlist lost %q: %v", want, restoredRL.BookIDs)
		}
	}
}

func TestClearArchiveIndexesBulkModeAndPartialIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "clear-archive-indexes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib1", Name: "Lib 1", ProviderType: ProviderLocal, RootCID: "local:/l1", RootPath: "/l1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib1", "s1", "Work", make([]catalogBookTime, 10))
	books, _, err := store.BooksPage(ctx, BookQuery{SeriesID: "s1", Unpaged: true})
	if err != nil || len(books) != 10 {
		t.Fatalf("books = %d, err=%v", len(books), err)
	}
	for i, b := range books {
		if err := store.RecordArchiveIndexBuild(ctx, b.ID, "v1", `["p1.jpg"]`, 1, 0); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := store.RecordBookEPUBState(ctx, b.ID, "v1", EPUBLayoutComic, "rtl", EPUBModeAuto); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Verify idx_books_epub_state_nonempty exists and is chosen by SQLite planner.
	plan := explainR1A(t, store, `
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`)
	if !strings.Contains(plan, "idx_books_epub_state_nonempty") {
		t.Fatalf("EPUB reset UPDATE did not hit idx_books_epub_state_nonempty:\n%s", plan)
	}

	var catBefore, progBefore, bulkBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&catBefore, &progBefore, &bulkBefore); err != nil {
		t.Fatal(err)
	}
	if bulkBefore != 0 {
		t.Fatalf("bulk_mode before clear = %d, want 0", bulkBefore)
	}

	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}

	var catAfter, progAfter, bulkAfter, zipCount, epubNonEmpty int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&catAfter, &progAfter, &bulkAfter); err != nil {
		t.Fatal(err)
	}
	if bulkAfter != 0 {
		t.Fatalf("bulk_mode after clear = %d, want 0", bulkAfter)
	}
	if catAfter != catBefore {
		t.Fatalf("shelf_revision.catalog bumped unexpectedly: %d -> %d", catBefore, catAfter)
	}
	if progAfter != progBefore+1 {
		t.Fatalf("shelf_revision.progress = %d -> %d, want single +1 bump (not per-book)", progBefore, progAfter)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT zip_index_count FROM global_stats_rollup WHERE id=1`).Scan(&zipCount); err != nil {
		t.Fatal(err)
	}
	if zipCount != 0 {
		t.Fatalf("global_stats_rollup.zip_index_count = %d, want 0", zipCount)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`).Scan(&epubNonEmpty); err != nil {
		t.Fatal(err)
	}
	if epubNonEmpty != 0 {
		t.Fatalf("remaining non-empty EPUB state rows = %d, want 0", epubNonEmpty)
	}

	// Second ClearArchiveIndexes with 0 affected rows must NOT bump progress or leave bulk_mode=1.
	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var progAfter2, bulkAfter2 int64
	if err := store.DB().QueryRowContext(ctx, `SELECT progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&progAfter2, &bulkAfter2); err != nil {
		t.Fatal(err)
	}
	if bulkAfter2 != 0 || progAfter2 != progAfter {
		t.Fatalf("empty ClearArchiveIndexes: bulk_mode=%d progress=%d (want 0, %d)", bulkAfter2, progAfter2, progAfter)
	}
}

func TestCollectionAndReadListRejectHiddenUnionMemberForNonAdmin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "hidden-union-member-probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "lib_vis", Name: "Visible", ProviderType: ProviderLocal, RootCID: "local:/vis", RootPath: "/vis", Enabled: true},
		{ID: "lib_member", Name: "HiddenMember", ProviderType: ProviderLocal, RootCID: "local:/member", RootPath: "/member", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_vis", "Vis/Work", "b_vis", "V1.cbz", 128)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_member", "s_mem", "Mem/Secret", "b_mem", "M1.cbz", 256)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionTop", true, []string{"lib_member"})
	if err != nil {
		t.Fatal(err)
	}

	userAll, err := store.CreateUser(ctx, CreateUserInput{
		Username: "member_probe_all", Password: "TestPassword!2026", AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	userWhitelist, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "member_probe_wl",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_vis", "lib_member", unionLib.ID},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		scope UserScope
	}{
		{name: "all-libraries", scope: userAll.Scope()},
		{name: "member-whitelist", scope: userWhitelist.Scope()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uCtx := WithUserScope(ctx, tc.scope)

			// Create with hidden union member ID must silently drop it without writing or leaking filtered=true.
			col, err := store.CreateCollection(uCtx, "Col-"+tc.name, true, []string{"s_vis", "s_mem"})
			if err != nil {
				t.Fatal(err)
			}
			if col.Filtered || !slices.Equal(col.SeriesIDs, []string{"s_vis"}) {
				t.Fatalf("CreateCollection = %+v, want Filtered=false SeriesIDs=[s_vis]", col)
			}
			var hiddenSeriesRows int
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s_mem'`, col.ID,
			).Scan(&hiddenSeriesRows); err != nil {
				t.Fatal(err)
			}
			if hiddenSeriesRows != 0 {
				t.Fatalf("CreateCollection wrote %d hidden union member series rows, want 0", hiddenSeriesRows)
			}

			// PATCH/Update passing hidden union member series ID must also silently reject it.
			probeSeries := []string{"s_vis", "s_mem"}
			updatedCol, err := store.UpdateCollection(uCtx, col.ID, nil, nil, &probeSeries)
			if err != nil {
				t.Fatal(err)
			}
			if updatedCol.Filtered || !slices.Equal(updatedCol.SeriesIDs, []string{"s_vis"}) {
				t.Fatalf("UpdateCollection = %+v, want Filtered=false SeriesIDs=[s_vis]", updatedCol)
			}
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s_mem'`, col.ID,
			).Scan(&hiddenSeriesRows); err != nil {
				t.Fatal(err)
			}
			if hiddenSeriesRows != 0 {
				t.Fatalf("UpdateCollection wrote %d hidden union member series rows, want 0", hiddenSeriesRows)
			}

			// Create ReadList with hidden union member book ID must silently drop it without writing or leaking filtered=true.
			rl, err := store.CreateReadList(uCtx, "RL-"+tc.name, "", true, []string{"b_vis", "b_mem"})
			if err != nil {
				t.Fatal(err)
			}
			if rl.Filtered || !slices.Equal(rl.BookIDs, []string{"b_vis"}) {
				t.Fatalf("CreateReadList = %+v, want Filtered=false BookIDs=[b_vis]", rl)
			}
			var hiddenBookRows int
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b_mem'`, rl.ID,
			).Scan(&hiddenBookRows); err != nil {
				t.Fatal(err)
			}
			if hiddenBookRows != 0 {
				t.Fatalf("CreateReadList wrote %d hidden union member book rows, want 0", hiddenBookRows)
			}

			// PATCH/Update passing hidden union member book ID must also silently reject it.
			probeBooks := []string{"b_vis", "b_mem"}
			updatedRL, err := store.UpdateReadList(uCtx, rl.ID, nil, nil, nil, &probeBooks)
			if err != nil {
				t.Fatal(err)
			}
			if updatedRL.Filtered || !slices.Equal(updatedRL.BookIDs, []string{"b_vis"}) {
				t.Fatalf("UpdateReadList = %+v, want Filtered=false BookIDs=[b_vis]", updatedRL)
			}
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b_mem'`, rl.ID,
			).Scan(&hiddenBookRows); err != nil {
				t.Fatal(err)
			}
			if hiddenBookRows != 0 {
				t.Fatalf("UpdateReadList wrote %d hidden union member book rows, want 0", hiddenBookRows)
			}
		})
	}
}
