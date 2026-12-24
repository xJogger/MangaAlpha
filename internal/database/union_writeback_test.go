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

func TestUnionWritebackManualAgentUnmatchedNSFWAndDirtyFieldCleanup(t *testing.T) {
	t.Parallel()

	t.Run("manual_and_agent_nsfw_sync_and_dirty_reset", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-nsfw-dirty.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Work", "b_a1", "Vol 01.cbz", 1024)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/Work", "b_b1", "Vol 01.cbz", 2048)

		oldBgmID := int64(11111)
		oldAge := 12
		// Seed stale auto-matched metadata on both physical series.
		// s_a also locks Publisher; s_b locks NSFW=false.
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:         "s_a",
			BgmSubjectID:     &oldBgmID,
			ScrapeStatus:     ScrapeStatusMatched,
			ScrapeConfidence: 0.7,
			MatchOrigin:      "auto",
			CoverSource:      CoverSourceAuto,
			Title:            "自动误匹配旧标题A",
			TitleSort:        "old-title-a",
			Summary:          "自动误匹配旧简介A",
			Publisher:        "物理A独立锁定社",
			PublisherLock:    true,
			AgeRating:        &oldAge,
			Genres:           []string{"旧类型"},
			Tags:             []string{"旧标签"},
			Authors:          []Author{{Name: "旧作者", Role: "writer"}},
			IsNSFW:           false,
			NSFWLock:         false,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET title_source_projection='bangumi' || char(10) || '自动误匹配旧标题A' WHERE series_id='s_a'`); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:         "s_b",
			BgmSubjectID:     &oldBgmID,
			ScrapeStatus:     ScrapeStatusMatched,
			ScrapeConfidence: 0.7,
			MatchOrigin:      "auto",
			CoverSource:      CoverSourceAuto,
			Title:            "自动误匹配旧标题B",
			Summary:          "自动误匹配旧简介B",
			Publisher:        "旧出版社B",
			AgeRating:        &oldAge,
			Genres:           []string{"旧类型B"},
			Tags:             []string{"旧标签B"},
			Authors:          []Author{{Name: "旧作者B", Role: "writer"}},
			IsNSFW:           false,
			NSFWLock:         true,
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionNSFW", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		uSeries := uSeriesList[0]

		// Manually bind union series to an R18 entry with nsfw_lock=0 and sparse fields.
		r18BgmID := int64(88888)
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:         uSeries.ID,
			BgmSubjectID:     &r18BgmID,
			ScrapeStatus:     ScrapeStatusMatched,
			ScrapeConfidence: 1.0,
			MatchOrigin:      "manual",
			CoverSource:      CoverSourceAuto,
			Title:            "R18手工新标题",
			IsNSFW:           true,
			NSFWLock:         false,
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatal(err)
		}

		// Verify s_a: NSFW synced despite nsfw_lock=0, stale unlocked fields cleared, locked Publisher preserved.
		nsfwAdminCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		sA, err := store.SeriesByID(nsfwAdminCtx, "s_a")
		if err != nil {
			t.Fatal(err)
		}
		smA, err := store.SeriesMetadataByID(nsfwAdminCtx, sA)
		if err != nil {
			t.Fatal(err)
		}
		if smA.MatchOrigin != "manual" || smA.BgmSubjectID == nil || *smA.BgmSubjectID != r18BgmID {
			t.Fatalf("s_a manual match not written back: %+v", smA)
		}
		if !smA.IsNSFW || smA.NSFWLock {
			t.Fatalf("s_a expected IsNSFW=true NSFWLock=false, got IsNSFW=%v NSFWLock=%v", smA.IsNSFW, smA.NSFWLock)
		}
		if smA.Title != "R18手工新标题" || smA.Summary != "" || smA.AgeRating != nil ||
			len(smA.Genres) != 0 || len(smA.Tags) != 0 || len(smA.Authors) != 0 {
			t.Fatalf("s_a stale dirty fields were not cleared: %+v", smA)
		}
		if !smA.PublisherLock || smA.Publisher != "物理A独立锁定社" {
			t.Fatalf("s_a independent PublisherLock was not preserved: %+v", smA)
		}
		var projA string
		if err := store.DB().QueryRowContext(ctx, `SELECT title_source_projection FROM series_metadata WHERE series_id='s_a'`).Scan(&projA); err != nil {
			t.Fatal(err)
		}
		if projA != "" {
			t.Fatalf("s_a title_source_projection = %q, want empty", projA)
		}
		var genreCnt, tagCnt, authorCnt int
		_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_genres WHERE series_id='s_a'`).Scan(&genreCnt)
		_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_tags WHERE series_id='s_a'`).Scan(&tagCnt)
		_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series_authors WHERE series_id='s_a'`).Scan(&authorCnt)
		if genreCnt != 0 || tagCnt != 0 || authorCnt != 0 {
			t.Fatalf("s_a taxonomy rows not cleared: genres=%d tags=%d authors=%d", genreCnt, tagCnt, authorCnt)
		}

		// Restricted user with allow_nsfw=0 must NOT see s_a!
		sfwUser, err := store.CreateUser(ctx, CreateUserInput{
			Username: "sfw_child", Password: "TestPassword!2026", AllLibraries: true, AllowNSFW: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		sfwCtx := WithUserScope(ctx, sfwUser.Scope())
		visibleToSFW, _, err := store.SeriesPage(sfwCtx, SeriesQuery{LibraryIDs: []string{"lib_a"}, Size: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(visibleToSFW) != 0 {
			t.Fatalf("R18 series leaked to allow_nsfw=0 user after writeback: %+v", visibleToSFW)
		}

		// Verify s_b: independent NSFWLock=true (IsNSFW=false) preserved while stale unlocked fields cleared.
		sB, err := store.SeriesByID(nsfwAdminCtx, "s_b")
		if err != nil {
			t.Fatal(err)
		}
		smB, err := store.SeriesMetadataByID(nsfwAdminCtx, sB)
		if err != nil {
			t.Fatal(err)
		}
		if !smB.NSFWLock || smB.IsNSFW {
			t.Fatalf("s_b independent NSFWLock was overwritten: IsNSFW=%v NSFWLock=%v", smB.IsNSFW, smB.NSFWLock)
		}
		if smB.Summary != "" || smB.Publisher != "" || smB.AgeRating != nil || len(smB.Tags) != 0 {
			t.Fatalf("s_b stale unlocked fields were not cleared: %+v", smB)
		}
	})

	t.Run("agent_ext_rebind_syncs_nsfw_and_clears_stale_fields", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-agent-nsfw.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		if err := store.UpsertLibrary(ctx, Library{
			ID: "lib_a", Name: "Lib A", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/AgentWork", "b_a1", "Vol 01.cbz", 1024)
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     "s_a",
			ExtSourceID:  "src_old",
			ExtEntryID:   "entry_old",
			ScrapeStatus: ScrapeStatusMatched,
			MatchOrigin:  "auto",
			Summary:      "旧自动简介",
			Tags:         []string{"旧标签"},
			IsNSFW:       false,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionAgent", true, []string{"lib_a"})
		if err != nil {
			t.Fatal(err)
		}
		uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     uSeriesList[0].ID,
			ExtSourceID:  "src_new",
			ExtEntryID:   "entry_r18",
			ScrapeStatus: ScrapeStatusMatched,
			MatchOrigin:  "agent",
			Title:        "Agent R18",
			IsNSFW:       true,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatal(err)
		}

		nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		sA, err := store.SeriesByID(nsfwCtx, "s_a")
		if err != nil {
			t.Fatal(err)
		}
		smA, err := store.SeriesMetadataByID(nsfwCtx, sA)
		if err != nil {
			t.Fatal(err)
		}
		if smA.MatchOrigin != "agent" || smA.ExtSourceID != "src_new" || smA.ExtEntryID != "entry_r18" ||
			!smA.IsNSFW || smA.Summary != "" || len(smA.Tags) != 0 {
			t.Fatalf("s_a agent writeback mismatch: %+v", smA)
		}
	})

	t.Run("manual_unmatched_clears_binding_covers_and_dirty_fields", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-unmatched.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_auto_cov", "RootA/DirName", "b_a1", "Vol 01.cbz", 1024)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_locked_cov", "RootB/DirName", "b_b1", "Vol 01.cbz", 2048)

		oldBgmID := int64(33333)
		oldAge := 18
		for _, tc := range []struct {
			id          string
			coverSource string
			summaryLock bool
			summary     string
		}{
			{id: "s_auto_cov", coverSource: CoverSourceAuto, summaryLock: false, summary: "误匹配简介"},
			{id: "s_locked_cov", coverSource: CoverSourceBangumi, summaryLock: true, summary: "保留锁定简介"},
		} {
			if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
				SeriesID:         tc.id,
				BgmSubjectID:     &oldBgmID,
				ExtSourceID:      "ext-old",
				ExtEntryID:       "entry-old",
				BgmCoverURL:      "https://example.invalid/bgm.jpg",
				BgmCoverPath:     "bgm.jpg",
				ExtCoverURL:      "https://example.invalid/ext.jpg",
				ExtCoverPath:     "ext.jpg",
				ScrapeStatus:     ScrapeStatusMatched,
				ScrapeConfidence: 0.85,
				MatchOrigin:      "auto",
				CoverSource:      tc.coverSource,
				Title:            "误匹配标题",
				Summary:          tc.summary,
				SummaryLock:      tc.summaryLock,
				Publisher:        "误匹配出版社",
				AgeRating:        &oldAge,
				Tags:             []string{"误标签"},
				IsNSFW:           true,
				NSFWLock:         false,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET title_source_projection='bangumi' || char(10) || '误匹配标题' WHERE series_id IN ('s_auto_cov','s_locked_cov')`); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionUnmatch", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(nsfwCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		// Mark union series as manual_unmatched.
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     uSeriesList[0].ID,
			MatchOrigin:  "manual_unmatched",
			ScrapeStatus: ScrapeStatusUnmatched,
			IsNSFW:       false,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatal(err)
		}

		// s_auto_cov: bindings, auto covers, dirty fields, and projection cleared;
		// unlocked src.IsNSFW=false MUST NOT downgrade existing physical IsNSFW=true (P2-1 monotonic guard).
		sAuto, err := store.SeriesByID(nsfwCtx, "s_auto_cov")
		if err != nil {
			t.Fatal(err)
		}
		smAuto, err := store.SeriesMetadataByID(nsfwCtx, sAuto)
		if err != nil {
			t.Fatal(err)
		}
		if smAuto.MatchOrigin != "manual_unmatched" || smAuto.ScrapeStatus != ScrapeStatusUnmatched ||
			smAuto.BgmSubjectID != nil || smAuto.ExtSourceID != "" || smAuto.ExtEntryID != "" ||
			smAuto.BgmCoverURL != "" || smAuto.BgmCoverPath != "" || smAuto.ExtCoverURL != "" || smAuto.ExtCoverPath != "" ||
			!smAuto.IsNSFW || smAuto.NSFWLock || smAuto.Summary != "" || smAuto.Publisher != "" || smAuto.AgeRating != nil ||
			len(smAuto.Tags) != 0 || smAuto.Title != "DirName" {
			t.Fatalf("s_auto_cov manual_unmatched writeback mismatch: %+v", smAuto)
		}
		var projAuto string
		if err := store.DB().QueryRowContext(ctx, `SELECT title_source_projection FROM series_metadata WHERE series_id='s_auto_cov'`).Scan(&projAuto); err != nil {
			t.Fatal(err)
		}
		if projAuto != "" {
			t.Fatalf("s_auto_cov title_source_projection = %q, want empty", projAuto)
		}

		// s_locked_cov: bindings & unlocked fields cleared, but explicit CoverSource & locked Summary preserved.
		sLocked, err := store.SeriesByID(nsfwCtx, "s_locked_cov")
		if err != nil {
			t.Fatal(err)
		}
		smLocked, err := store.SeriesMetadataByID(nsfwCtx, sLocked)
		if err != nil {
			t.Fatal(err)
		}
		if smLocked.MatchOrigin != "manual_unmatched" || smLocked.ScrapeStatus != ScrapeStatusUnmatched ||
			smLocked.BgmSubjectID != nil || smLocked.ExtSourceID != "" || smLocked.ExtEntryID != "" ||
			smLocked.Publisher != "" || len(smLocked.Tags) != 0 {
			t.Fatalf("s_locked_cov unmatched clearing mismatch: %+v", smLocked)
		}
		if smLocked.CoverSource != CoverSourceBangumi || smLocked.BgmCoverURL != "https://example.invalid/bgm.jpg" || smLocked.BgmCoverPath != "bgm.jpg" {
			t.Fatalf("s_locked_cov explicit cover was erroneously cleared: %+v", smLocked)
		}
		if !smLocked.SummaryLock || smLocked.Summary != "保留锁定简介" {
			t.Fatalf("s_locked_cov locked summary was erroneously cleared: %+v", smLocked)
		}
	})

	t.Run("unlocked_nsfw_writeback_is_monotonic_and_locked_downgrade_applies", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-nsfw-monotonic.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_mono", "RootA/PathR18", "b_mono", "Vol 01.cbz", 1024)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_lock", "RootB/ExplicitSFW", "b_lock", "Vol 01.cbz", 1024)

		// Both physical series are flagged is_nsfw=1 (unlocked, e.g. path keyword detection).
		for _, sid := range []string{"s_mono", "s_lock"} {
			if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
				SeriesID:    sid,
				MatchOrigin: "auto",
				IsNSFW:      true,
				NSFWLock:    false,
			}); err != nil {
				t.Fatal(err)
			}
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionMonotonic", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(nsfwCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 2 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		var uMono, uLock Series
		for _, s := range uSeriesList {
			if s.Name == "PathR18" {
				uMono = s
			} else if s.Name == "ExplicitSFW" {
				uLock = s
			}
		}
		newBgmA := int64(55001)
		// Unlocked IsNSFW=false on union MUST NOT clear physical IsNSFW=true!
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     uMono.ID,
			BgmSubjectID: &newBgmA,
			ScrapeStatus: ScrapeStatusMatched,
			MatchOrigin:  "manual",
			Title:        "手工匹配未锁NSFW",
			IsNSFW:       false,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}
		newBgmB := int64(55002)
		// Explicitly locked NSFWLock=true + IsNSFW=false on union MUST apply!
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     uLock.ID,
			BgmSubjectID: &newBgmB,
			ScrapeStatus: ScrapeStatusMatched,
			MatchOrigin:  "manual",
			Title:        "手工锁定非NSFW",
			IsNSFW:       false,
			NSFWLock:     true,
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatal(err)
		}

		sMono, err := store.SeriesByID(nsfwCtx, "s_mono")
		if err != nil {
			t.Fatal(err)
		}
		smMono, err := store.SeriesMetadataByID(nsfwCtx, sMono)
		if err != nil {
			t.Fatal(err)
		}
		if smMono.MatchOrigin != "manual" || !smMono.IsNSFW || smMono.NSFWLock {
			t.Fatalf("s_mono unlocked union IsNSFW=false must NOT downgrade physical IsNSFW=true: %+v", smMono)
		}

		sLock, err := store.SeriesByID(nsfwCtx, "s_lock")
		if err != nil {
			t.Fatal(err)
		}
		smLock, err := store.SeriesMetadataByID(nsfwCtx, sLock)
		if err != nil {
			t.Fatal(err)
		}
		if smLock.MatchOrigin != "manual" || smLock.IsNSFW || !smLock.NSFWLock {
			t.Fatalf("s_lock locked union NSFWLock=true IsNSFW=false must apply: %+v", smLock)
		}
	})
}

func TestUnionWritebackCollectionReadListUserLibraryIsolationAndDeterministicOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-col-rl-perm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, id := range []string{"lib_other", "lib_top", "lib_low"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_pre", "Other/Pre", "b_pre", "Pre.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_post", "Other/Post", "b_post", "Post.cbz", 100)
	// Deliberately give top-priority layer a lexicographically LARGER ID than lower layer to verify layer priority ordering.
	wbInsertPhysicalSeriesAndBook(t, store, "lib_top", "s_z_top", "Top/Shared", "b_z_top", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_low", "s_a_low", "Low/Shared", "b_a_low", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionPerm", true, []string{"lib_top", "lib_low"})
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

	userPartial, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_top_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID, "lib_top"},
	})
	if err != nil {
		t.Fatal(err)
	}
	userUnionOnly, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_union_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	userRevoked, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_revoked",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	partialCtx := WithUserScope(ctx, userPartial.Scope())
	unionOnlyCtx := WithUserScope(ctx, userUnionOnly.Scope())
	revokedCtx := WithUserScope(ctx, userRevoked.Scope())

	adminCol, err := store.CreateCollection(adminCtx, "AdminCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	adminRL, err := store.CreateReadList(adminCtx, "AdminRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	partialCol, err := store.CreateCollection(partialCtx, "PartialCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	partialRL, err := store.CreateReadList(partialCtx, "PartialRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyCol, err := store.CreateCollection(unionOnlyCtx, "UnionOnlyCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyRL, err := store.CreateReadList(unionOnlyCtx, "UnionOnlyRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	revokedCol, err := store.CreateCollection(revokedCtx, "RevokedCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	revokedRL, err := store.CreateReadList(revokedCtx, "RevokedRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}

	// Revoke userRevoked's access to unionLib BEFORE dissolution (neither physical nor union access).
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=? AND library_id=?`, userRevoked.ID, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	// Dissolve union library -> writeback must enforce per-owner library permissions & compact 0..N-1 positions.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	queryColPositions := func(colID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx,
			`SELECT series_id, position FROM collection_series WHERE collection_id=? ORDER BY position ASC, series_id ASC`, colID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var id string
			var p int
			if err := rows.Scan(&id, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}
	queryRLPositions := func(rlID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx,
			`SELECT book_id, position FROM readlist_books WHERE readlist_id=? ORDER BY position ASC, book_id ASC`, rlID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var id string
			var p int
			if err := rows.Scan(&id, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}

	// 1. Admin gets both physical copies in union layer priority order (lib_top before lib_low), positions 0..3.
	gotAdminCol, err := store.CollectionByID(adminCtx, adminCol.ID)
	if err != nil || gotAdminCol.Filtered || !slices.Equal(gotAdminCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) {
		t.Fatalf("admin collection = %+v err=%v", gotAdminCol, err)
	}
	if ids, pos := queryColPositions(adminCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("admin collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotAdminRL, err := store.ReadListByID(adminCtx, adminRL.ID)
	if err != nil || gotAdminRL.Filtered || !slices.Equal(gotAdminRL.BookIDs, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) {
		t.Fatalf("admin readlist = %+v err=%v", gotAdminRL, err)
	}
	if ids, pos := queryRLPositions(adminRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("admin readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 2. Partial user gets ONLY authorized lib_top copy (no unauthorized lib_low row, Filtered=false), positions 0..2.
	gotPartialCol, err := store.CollectionByID(partialCtx, partialCol.ID)
	if err != nil || gotPartialCol.Filtered || !slices.Equal(gotPartialCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_post"}) {
		t.Fatalf("partial collection = %+v err=%v", gotPartialCol, err)
	}
	if ids, pos := queryColPositions(partialCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("partial collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotPartialRL, err := store.ReadListByID(partialCtx, partialRL.ID)
	if err != nil || gotPartialRL.Filtered || !slices.Equal(gotPartialRL.BookIDs, []string{"b_pre", "b_z_top", "b_post"}) {
		t.Fatalf("partial readlist = %+v err=%v", gotPartialRL, err)
	}
	if ids, pos := queryRLPositions(partialRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("partial readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 3. Union-only user (P1-2 lossless contract): had access to unionLib but no direct
	//    grants on hidden physical member libraries. Dissolution MUST write back to physical
	//    sources losslessly; read paths hide them until admin grants physical library access.
	gotUnionOnlyCol, err := store.CollectionByID(unionOnlyCtx, unionOnlyCol.ID)
	if err != nil || !gotUnionOnlyCol.Filtered || !slices.Equal(gotUnionOnlyCol.SeriesIDs, []string{"s_pre", "s_post"}) {
		t.Fatalf("union-only collection before physical grant = %+v err=%v", gotUnionOnlyCol, err)
	}
	if ids, pos := queryColPositions(unionOnlyCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("union-only collection raw rows lost on dissolve: ids=%v pos=%v", ids, pos)
	}
	gotUnionOnlyRL, err := store.ReadListByID(unionOnlyCtx, unionOnlyRL.ID)
	if err != nil || !gotUnionOnlyRL.Filtered || !slices.Equal(gotUnionOnlyRL.BookIDs, []string{"b_pre", "b_post"}) {
		t.Fatalf("union-only readlist before physical grant = %+v err=%v", gotUnionOnlyRL, err)
	}
	if ids, pos := queryRLPositions(unionOnlyRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("union-only readlist raw rows lost on dissolve: ids=%v pos=%v", ids, pos)
	}
	// Once admin grants lib_top to userUnionOnly, the written-back series & book immediately reappear!
	unionOnlyGrantedCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other", "lib_top"},
	})
	restoredUnionOnlyCol, err := store.CollectionByID(unionOnlyGrantedCtx, unionOnlyCol.ID)
	if err != nil || !slices.Equal(restoredUnionOnlyCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_post"}) {
		t.Fatalf("union-only collection after granting lib_top = %+v err=%v", restoredUnionOnlyCol, err)
	}
	restoredUnionOnlyRL, err := store.ReadListByID(unionOnlyGrantedCtx, unionOnlyRL.ID)
	if err != nil || !slices.Equal(restoredUnionOnlyRL.BookIDs, []string{"b_pre", "b_z_top", "b_post"}) {
		t.Fatalf("union-only readlist after granting lib_top = %+v err=%v", restoredUnionOnlyRL, err)
	}

	// 3b. User with NEITHER physical source permission NOR union library permission skips writeback.
	revokedReadCtx := WithUserScope(ctx, UserScope{
		UserID:            userRevoked.ID,
		AllowedLibraryIDs: []string{"lib_other"},
	})
	gotRevokedCol, err := store.CollectionByID(revokedReadCtx, revokedCol.ID)
	if err != nil || gotRevokedCol.Filtered || !slices.Equal(gotRevokedCol.SeriesIDs, []string{"s_pre", "s_post"}) {
		t.Fatalf("revoked collection = %+v err=%v", gotRevokedCol, err)
	}
	if ids, pos := queryColPositions(revokedCol.ID); !slices.Equal(ids, []string{"s_pre", "s_post"}) || len(pos) != 2 || pos[0] >= pos[1] {
		t.Fatalf("revoked collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotRevokedRL, err := store.ReadListByID(revokedReadCtx, revokedRL.ID)
	if err != nil || gotRevokedRL.Filtered || !slices.Equal(gotRevokedRL.BookIDs, []string{"b_pre", "b_post"}) {
		t.Fatalf("revoked readlist = %+v err=%v", gotRevokedRL, err)
	}
	if ids, pos := queryRLPositions(revokedRL.ID); !slices.Equal(ids, []string{"b_pre", "b_post"}) || len(pos) != 2 || pos[0] >= pos[1] {
		t.Fatalf("revoked readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 4. Verify collections.go deterministic secondary tie-break (series_id ASC / book_id ASC) when positions tie.
	if _, err := store.DB().ExecContext(ctx, `UPDATE collection_series SET position=5 WHERE collection_id=? AND series_id IN ('s_z_top','s_a_low')`, adminCol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE readlist_books SET position=5 WHERE readlist_id=? AND book_id IN ('b_z_top','b_a_low')`, adminRL.ID); err != nil {
		t.Fatal(err)
	}
	tieCol, err := store.CollectionByID(adminCtx, adminCol.ID)
	if err != nil {
		t.Fatal(err)
	}
	idxA := slices.Index(tieCol.SeriesIDs, "s_a_low")
	idxZ := slices.Index(tieCol.SeriesIDs, "s_z_top")
	if idxA < 0 || idxZ < 0 || idxA > idxZ {
		t.Fatalf("expected deterministic tie-break s_a_low before s_z_top, got %v", tieCol.SeriesIDs)
	}
	tieRL, err := store.ReadListByID(adminCtx, adminRL.ID)
	if err != nil {
		t.Fatal(err)
	}
	idxBA := slices.Index(tieRL.BookIDs, "b_a_low")
	idxBZ := slices.Index(tieRL.BookIDs, "b_z_top")
	if idxBA < 0 || idxBZ < 0 || idxBA > idxBZ {
		t.Fatalf("expected deterministic tie-break b_a_low before b_z_top, got %v", tieRL.BookIDs)
	}

	// 5. Departing layer writeback (UpdateUnionLibrary removes lib_top while union survives on lib_low):
	//    admin gets s_z_top/b_z_top right after surviving union item with compact 0..3 positions,
	//    while restricted user without lib_top access stays Filtered=false with 0..2 positions.
	unionLib2, _, err := store.CreateUnionLibrary(ctx, "UnionDepart", true, []string{"lib_top", "lib_low"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries2List, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib2.ID}, Size: 10})
	if err != nil || len(uSeries2List) != 1 {
		t.Fatalf("union2 series: len=%d err=%v", len(uSeries2List), err)
	}
	uBooks2, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeries2List[0].ID, Unpaged: true})
	if err != nil || len(uBooks2) != 1 {
		t.Fatalf("union2 books: len=%d err=%v", len(uBooks2), err)
	}
	uSeries2, uBook2 := uSeries2List[0], uBooks2[0]

	userNoTop, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_no_top",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib2.ID, "lib_low"},
	})
	if err != nil {
		t.Fatal(err)
	}
	noTopCtx := WithUserScope(ctx, userNoTop.Scope())

	depAdminCol, err := store.CreateCollection(adminCtx, "DepAdminCol", true, []string{"s_pre", uSeries2.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	depAdminRL, err := store.CreateReadList(adminCtx, "DepAdminRL", "", true, []string{"b_pre", uBook2.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	depNoTopCol, err := store.CreateCollection(noTopCtx, "DepNoTopCol", true, []string{"s_pre", uSeries2.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	depNoTopRL, err := store.CreateReadList(noTopCtx, "DepNoTopRL", "", true, []string{"b_pre", uBook2.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib2.ID, nil, nil, []string{"lib_low"}); err != nil {
		t.Fatal(err)
	}

	gotDepAdminCol, err := store.CollectionByID(adminCtx, depAdminCol.ID)
	if err != nil || gotDepAdminCol.Filtered || !slices.Equal(gotDepAdminCol.SeriesIDs, []string{"s_pre", uSeries2.ID, "s_z_top", "s_post"}) {
		t.Fatalf("departing admin collection = %+v err=%v", gotDepAdminCol, err)
	}
	if ids, pos := queryColPositions(depAdminCol.ID); !slices.Equal(ids, []string{"s_pre", uSeries2.ID, "s_z_top", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("departing admin collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotDepAdminRL, err := store.ReadListByID(adminCtx, depAdminRL.ID)
	if err != nil || gotDepAdminRL.Filtered || !slices.Equal(gotDepAdminRL.BookIDs, []string{"b_pre", uBook2.ID, "b_z_top", "b_post"}) {
		t.Fatalf("departing admin readlist = %+v err=%v", gotDepAdminRL, err)
	}
	if ids, pos := queryRLPositions(depAdminRL.ID); !slices.Equal(ids, []string{"b_pre", uBook2.ID, "b_z_top", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("departing admin readlist raw rows ids=%v pos=%v", ids, pos)
	}

	gotDepNoTopCol, err := store.CollectionByID(noTopCtx, depNoTopCol.ID)
	if err != nil || gotDepNoTopCol.Filtered || !slices.Equal(gotDepNoTopCol.SeriesIDs, []string{"s_pre", uSeries2.ID, "s_post"}) {
		t.Fatalf("departing no-top collection = %+v err=%v", gotDepNoTopCol, err)
	}
	if ids, pos := queryColPositions(depNoTopCol.ID); !slices.Equal(ids, []string{"s_pre", uSeries2.ID, "s_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("departing no-top collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotDepNoTopRL, err := store.ReadListByID(noTopCtx, depNoTopRL.ID)
	if err != nil || gotDepNoTopRL.Filtered || !slices.Equal(gotDepNoTopRL.BookIDs, []string{"b_pre", uBook2.ID, "b_post"}) {
		t.Fatalf("departing no-top readlist = %+v err=%v", gotDepNoTopRL, err)
	}
	if ids, pos := queryRLPositions(depNoTopRL.ID); !slices.Equal(ids, []string{"b_pre", uBook2.ID, "b_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("departing no-top readlist raw rows ids=%v pos=%v", ids, pos)
	}
}

func TestUnionWritebackVolumeR18NSFWMetadataAndBangumiCover(t *testing.T) {
	t.Parallel()

	t.Run("remove_member_and_delete_union_elevates_series_nsfw_and_preserves_unlocked_fields_and_cover", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-vol-r18.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/VolumeR18Work", "b_a1", "Vol 01.cbz", 2048)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/VolumeR18Work", "b_b1", "Vol 01.cbz", 1024)

		// s_a has auto series_metadata (is_nsfw=0, nsfw_lock=0) + stale unlocked auto book metadata & cover.
		// s_b intentionally has NO series_metadata row at all (verifies stub creation on writeback).
		parentBgm := int64(70001)
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     "s_a",
			BgmSubjectID: &parentBgm,
			ScrapeStatus: ScrapeStatusMatched,
			MatchOrigin:  "auto",
			Title:        "普通系列自动标题",
			IsNSFW:       false,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertBookScrapedMetadata(ctx, "b_a1", BookScrapedMetadata{
			BgmSubjectID: 70010,
			BgmCoverURL:  "https://example.invalid/old-auto-vol.jpg",
			Summary:      "旧自动卷简介",
			ReleaseDate:  "2019-01-01",
			ISBN:         "978-0-0000-0000-0",
			MatchOrigin:  "auto",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertBookCoverCandidates(ctx, []BookCoverCandidate{
			{
				BookID:        "b_a1",
				SourceID:      "bangumi_archive_old",
				SeriesEntryID: "70001",
				EntryID:       "70010",
				CoverKind:     CoverKindBangumi,
				CoverRef:      "https://example.invalid/old-auto-vol.jpg",
				RankOrder:     0,
				NSFWKnown:     true,
			},
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionVolR18", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(adminCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		uBooks, _, err := store.BooksPage(adminCtx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
		if err != nil || len(uBooks) != 1 {
			t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
		}
		uBook := uBooks[0]

		// Manually bind the union volume to an R18 Bangumi volume subject (unlocked Summary/ReleaseDate/ISBN + bangumi cover).
		if err := store.SetBookBangumiBinding(adminCtx, uBook, parentBgm, BookScrapedMetadata{
			BgmSubjectID: 99180,
			BgmCoverURL:  "https://example.invalid/vol-r18-cover.jpg",
			BgmIsNSFW:    true,
			Summary:      "R18单册手工简介",
			ReleaseDate:  "2026-03-15",
			ISBN:         "978-4-9999-1111-1",
			MatchOrigin:  "manual",
		}); err != nil {
			t.Fatalf("SetBookBangumiBinding: %v", err)
		}

		sfwUser, err := store.CreateUser(ctx, CreateUserInput{
			Username: "sfw_vol_r18", Password: "TestPassword!2026", AllLibraries: true, AllowNSFW: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		sfwCtx := WithUserScope(ctx, sfwUser.Scope())

		// 1. Remove lib_a from the union while keeping lib_b -> departing writeback to s_a / b_a1.
		if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_b"}); err != nil {
			t.Fatalf("UpdateUnionLibrary remove lib_a: %v", err)
		}
		// 2. Delete union library -> full delete writeback to s_b / b_b1 (where s_b had NO series_metadata row).
		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary: %v", err)
		}

		for _, tc := range []struct {
			libID    string
			seriesID string
			bookID   string
		}{
			{libID: "lib_a", seriesID: "s_a", bookID: "b_a1"},
			{libID: "lib_b", seriesID: "s_b", bookID: "b_b1"},
		} {
			ps, err := store.SeriesByID(adminCtx, tc.seriesID)
			if err != nil {
				t.Fatalf("SeriesByID(%s): %v", tc.seriesID, err)
			}
			sm, err := store.SeriesMetadataByID(adminCtx, ps)
			if err != nil {
				t.Fatalf("SeriesMetadataByID(%s): %v", tc.seriesID, err)
			}
			if !sm.IsNSFW || sm.NSFWLock {
				t.Fatalf("%s expected IsNSFW=true NSFWLock=false, got IsNSFW=%v NSFWLock=%v", tc.seriesID, sm.IsNSFW, sm.NSFWLock)
			}
			visibleToSFW, _, err := store.SeriesPage(sfwCtx, SeriesQuery{LibraryIDs: []string{tc.libID}, Size: 10})
			if err != nil {
				t.Fatalf("SeriesPage(sfw, %s): %v", tc.libID, err)
			}
			if len(visibleToSFW) != 0 {
				t.Fatalf("R18 series %s leaked to allow_nsfw=0 user: %+v", tc.seriesID, visibleToSFW)
			}

			bm, ok, err := store.BookMetadataByID(ctx, tc.bookID)
			if err != nil || !ok {
				t.Fatalf("BookMetadataByID(%s): ok=%v err=%v", tc.bookID, ok, err)
			}
			if bm.MatchOrigin != "manual" || bm.BgmSubjectID != 99180 || !bm.BgmIsNSFW ||
				bm.Summary != "R18单册手工简介" || bm.SummaryLock ||
				bm.ReleaseDate != "2026-03-15" || bm.ReleaseDateLock ||
				bm.ISBN != "978-4-9999-1111-1" || bm.ISBNLock {
				t.Fatalf("%s unlocked manual volume metadata mismatch: %+v", tc.bookID, bm)
			}
			covers, err := store.ListBookCoverCandidates(ctx, tc.bookID)
			if err != nil {
				t.Fatalf("ListBookCoverCandidates(%s): %v", tc.bookID, err)
			}
			foundBgmCover := false
			for _, c := range covers {
				if c.CoverKind == CoverKindBangumi && c.CoverRef == "https://example.invalid/vol-r18-cover.jpg" && c.IsNSFW {
					foundBgmCover = true
				}
				if c.CoverRef == "https://example.invalid/old-auto-vol.jpg" {
					t.Fatalf("%s retained stale auto bangumi cover candidate: %+v", tc.bookID, covers)
				}
			}
			if !foundBgmCover {
				t.Fatalf("%s missing written-back bangumi cover candidate: %+v", tc.bookID, covers)
			}
		}
	})

	t.Run("book_only_nsfw_writeback_respects_nsfw_lock_and_book_locks", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-vol-lock.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_free", "lib_lock"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_free", "s_free", "Free/Work", "b_free1", "Vol 01.cbz", 2048)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_lock", "s_lock", "Lock/Work", "b_lock1", "Vol 01.cbz", 1024)

		parentBgm := int64(71001)
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     "s_lock",
			BgmSubjectID: &parentBgm,
			MatchOrigin:  "auto",
			IsNSFW:       false,
			NSFWLock:     true, // physical series explicitly locked non-NSFW
		}); err != nil {
			t.Fatal(err)
		}
		lockedSum := "物理锁定简介"
		yes := true
		if err := store.PatchBookMetadata(ctx, "b_lock1", BookMetadataPatch{
			Summary:     &lockedSum,
			SummaryLock: &yes,
		}); err != nil {
			t.Fatal(err)
		}
		// Give s_free auto parent subject without series_metadata is_nsfw; union inherits s_free first.
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID:     "s_free",
			BgmSubjectID: &parentBgm,
			MatchOrigin:  "auto",
			IsNSFW:       false,
			NSFWLock:     false,
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionVolLock", true, []string{"lib_free", "lib_lock"})
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(adminCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		// Remove series_metadata row on s_free to test book-level stub insertion when union series_metadata has is_nsfw=0.
		uBooks, _, err := store.BooksPage(adminCtx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
		if err != nil || len(uBooks) != 1 {
			t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
		}
		if err := store.SetBookBangumiBinding(adminCtx, uBooks[0], parentBgm, BookScrapedMetadata{
			BgmSubjectID: 99181,
			BgmCoverURL:  "https://example.invalid/vol-r18-lock.jpg",
			BgmIsNSFW:    true,
			Summary:      "新R18简介",
			ReleaseDate:  "2026-04-01",
			ISBN:         "978-4-9999-2222-2",
			MatchOrigin:  "manual",
		}); err != nil {
			t.Fatalf("SetBookBangumiBinding: %v", err)
		}
		// Force union series_metadata.is_nsfw=0 and delete s_free series_metadata to specifically exercise
		// writebackUnionBookMappingsTx's own physical series_metadata stub + elevation path!
		if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET is_nsfw=0 WHERE series_id=?`, uSeriesList[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM series_metadata WHERE series_id='s_free'`); err != nil {
			t.Fatal(err)
		}

		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary: %v", err)
		}

		// s_free must have been stub-created and elevated to is_nsfw=1 by writebackUnionBookMappingsTx!
		sFree, err := store.SeriesByID(adminCtx, "s_free")
		if err != nil {
			t.Fatal(err)
		}
		smFree, err := store.SeriesMetadataByID(adminCtx, sFree)
		if err != nil {
			t.Fatal(err)
		}
		if !smFree.IsNSFW || smFree.NSFWLock {
			t.Fatalf("s_free expected book-level NSFW elevation (IsNSFW=true, NSFWLock=false), got %+v", smFree)
		}

		// s_lock had nsfw_lock=1, is_nsfw=0 -> MUST remain non-NSFW!
		sLock, err := store.SeriesByID(adminCtx, "s_lock")
		if err != nil {
			t.Fatal(err)
		}
		smLock, err := store.SeriesMetadataByID(adminCtx, sLock)
		if err != nil {
			t.Fatal(err)
		}
		if smLock.IsNSFW || !smLock.NSFWLock {
			t.Fatalf("s_lock nsfw_lock=1 must not be overwritten: %+v", smLock)
		}
		// b_lock1 kept its locked summary while receiving unlocked ReleaseDate & ISBN!
		bmLock, ok, err := store.BookMetadataByID(ctx, "b_lock1")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_lock1): ok=%v err=%v", ok, err)
		}
		if !bmLock.SummaryLock || bmLock.Summary != "物理锁定简介" || bmLock.ReleaseDate != "2026-04-01" || bmLock.ISBN != "978-4-9999-2222-2" {
			t.Fatalf("b_lock1 locked/unlocked writeback mismatch: %+v", bmLock)
		}
	})

	t.Run("manual_unmatched_clears_unlocked_book_fields_and_preserves_locked", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-vol-unmatched.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/UnmatchWork", "b_a1", "Vol 01.cbz", 2048)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/UnmatchWork", "b_b1", "Vol 01.cbz", 1024)

		for _, bid := range []string{"b_a1", "b_b1"} {
			if err := store.UpsertBookScrapedMetadata(ctx, bid, BookScrapedMetadata{
				Title:        "旧误匹配卷标题",
				Summary:      "旧误匹配卷简介",
				ReleaseDate:  "2018-02-02",
				ISBN:         "978-0-9999-0000-0",
				BgmSubjectID: 55555,
				BgmCoverURL:  "https://example.invalid/old-bgm.jpg",
				BgmIsNSFW:    true,
				ExtSourceID:  "ext-old",
				ExtEntryID:   "ext-vol-55",
				ExtCoverURL:  "https://example.invalid/old-ext.jpg",
				MatchOrigin:  "auto",
			}); err != nil {
				t.Fatal(err)
			}
		}
		keepSum := "保留锁定卷简介"
		yes := true
		if err := store.PatchBookMetadata(ctx, "b_b1", BookMetadataPatch{
			Summary:     &keepSum,
			SummaryLock: &yes,
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionVolUnmatch", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(adminCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		uBooks, _, err := store.BooksPage(adminCtx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
		if err != nil || len(uBooks) != 1 {
			t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
		}
		if err := store.SetBookBangumiBinding(adminCtx, uBooks[0], 0, BookScrapedMetadata{}); err != nil {
			t.Fatalf("SetBookBangumiBinding(unbind): %v", err)
		}
		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary: %v", err)
		}

		bmA, ok, err := store.BookMetadataByID(ctx, "b_a1")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_a1): ok=%v err=%v", ok, err)
		}
		if bmA.MatchOrigin != BookMatchManualUnmatched || bmA.BgmSubjectID != 0 || bmA.BgmIsNSFW ||
			bmA.ExtSourceID != "" || bmA.ExtEntryID != "" ||
			bmA.BgmCoverURL != "" || bmA.ExtCoverURL != "" ||
			bmA.Title != "" || bmA.Summary != "" || bmA.ReleaseDate != "" || bmA.ISBN != "" {
			t.Fatalf("b_a1 manual_unmatched failed to clear stale unlocked fields: %+v", bmA)
		}

		bmB, ok, err := store.BookMetadataByID(ctx, "b_b1")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_b1): ok=%v err=%v", ok, err)
		}
		if bmB.MatchOrigin != BookMatchManualUnmatched || bmB.BgmSubjectID != 0 ||
			bmB.Title != "" || bmB.ReleaseDate != "" || bmB.ISBN != "" ||
			!bmB.SummaryLock || bmB.Summary != "保留锁定卷简介" {
			t.Fatalf("b_b1 manual_unmatched lock preservation mismatch: %+v", bmB)
		}
	})
}

func TestUnionWritebackStaggeredSplitPreservesUnionOnlyUserCollectionsAndReadLists(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-staggered-union-only.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, id := range []string{"lib_other", "lib_top", "lib_low"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_other", "Other/Keep", "b_other", "Keep.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_top", "s_top", "Top/Shared", "b_top", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_low", "s_low", "Low/Shared", "b_low", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionStaggeredSplit", true, []string{"lib_top", "lib_low"})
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

	// Restricted user has access ONLY to lib_other and unionLib (zero direct access to lib_top or lib_low).
	userUnionOnly, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "staggered_union_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyCtx := WithUserScope(ctx, userUnionOnly.Scope())

	col, err := store.CreateCollection(unionOnlyCtx, "UnionOnlySplitCol", true, []string{"s_other", uSeries.ID})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(unionOnlyCtx, "UnionOnlySplitRL", "", true, []string{"b_other", uBook.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Remove upper physical layer lib_top while union survives on lib_low.
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_low"}); err != nil {
		t.Fatalf("UpdateUnionLibrary remove lib_top: %v", err)
	}

	// Before granting lib_top, userUnionOnly MUST NOT see s_top or b_top anywhere!
	midCol, err := store.CollectionByID(unionOnlyCtx, col.ID)
	if err != nil || !midCol.Filtered || !slices.Equal(midCol.SeriesIDs, []string{"s_other", uSeries.ID}) {
		t.Fatalf("mid-split collection leaked unauthorized lib_top: %+v err=%v", midCol, err)
	}
	midRL, err := store.ReadListByID(unionOnlyCtx, rl.ID)
	if err != nil || !midRL.Filtered || !slices.Equal(midRL.BookIDs, []string{"b_other", uBook.ID}) {
		t.Fatalf("mid-split readlist leaked unauthorized lib_top: %+v err=%v", midRL, err)
	}
	if _, err := store.SeriesByID(unionOnlyCtx, "s_top"); err == nil {
		t.Fatal("userUnionOnly must NOT access s_top before grant")
	}
	if _, err := store.BookByID(unionOnlyCtx, "b_top"); err == nil {
		t.Fatal("userUnionOnly must NOT access b_top before grant")
	}

	// Step 2: Dissolve union library completely.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}
	preGrantCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other"},
	})
	preCol, err := store.CollectionByID(preGrantCtx, col.ID)
	if err != nil || !preCol.Filtered || !slices.Equal(preCol.SeriesIDs, []string{"s_other"}) {
		t.Fatalf("post-dissolve pre-grant collection = %+v err=%v", preCol, err)
	}
	preRL, err := store.ReadListByID(preGrantCtx, rl.ID)
	if err != nil || !preRL.Filtered || !slices.Equal(preRL.BookIDs, []string{"b_other"}) {
		t.Fatalf("post-dissolve pre-grant readlist = %+v err=%v", preRL, err)
	}

	// Step 3: Admin later grants ONLY lib_top to userUnionOnly -> original s_top & b_top mappings must survive!
	topGrantedCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other", "lib_top"},
	})
	gotCol, err := store.CollectionByID(topGrantedCtx, col.ID)
	if err != nil || !slices.Equal(gotCol.SeriesIDs, []string{"s_other", "s_top"}) {
		t.Fatalf("after granting lib_top, collection = %+v err=%v, want [s_other s_top]", gotCol, err)
	}
	gotRL, err := store.ReadListByID(topGrantedCtx, rl.ID)
	if err != nil || !slices.Equal(gotRL.BookIDs, []string{"b_other", "b_top"}) {
		t.Fatalf("after granting lib_top, readlist = %+v err=%v, want [b_other b_top]", gotRL, err)
	}
}

func TestUnionWritebackVolumeParsedComicInfoPreservation(t *testing.T) {
	t.Parallel()

	t.Run("manual_unmatched_non_nsfw_preserves_parsed_comicinfo_and_clears_unparsed", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-ci-unmatch-sfw.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_top", "lib_ci"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_top", "s_top", "Top/CIWork", "b_plain", "Vol 01.cbz", 2048)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_ci", "s_ci", "CI/CIWork", "b_ci", "Vol 01.cbz", 1024)

		// Top layer b_plain has NO ComicInfo and stale auto Bangumi metadata (non-NSFW).
		if err := store.UpsertBookScrapedMetadata(ctx, "b_plain", BookScrapedMetadata{
			Title:        "旧自动卷标题",
			Summary:      "旧自动卷简介",
			ReleaseDate:  "2018-01-01",
			ISBN:         "978-0-0000-0000-0",
			BgmSubjectID: 51001,
			BgmCoverURL:  "https://example.invalid/old-auto.jpg",
			MatchOrigin:  "auto",
		}); err != nil {
			t.Fatal(err)
		}
		// Lower layer b_ci has parsed ComicInfo.xml metadata + non-NSFW auto Bangumi subject.
		if err := store.BackfillBookComicInfo(ctx, "b_ci", BookScrapedMetadata{
			Title:            "ComicInfo 标题",
			Summary:          "ComicInfo 简介",
			Number:           "1",
			ReleaseDate:      "2020-05-01",
			ISBN:             "978-4-1111-2222-3",
			Authors:          []Author{{Name: "原作A", Role: "writer"}},
			Tags:             []string{"标签A"},
			ComicInfoVersion: "v1",
			ComicInfoStatus:  "parsed",
		}, true); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertBookScrapedMetadata(ctx, "b_ci", BookScrapedMetadata{
			BgmSubjectID: 51001,
			BgmCoverURL:  "https://example.invalid/old-auto.jpg",
			MatchOrigin:  "auto",
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionCIUnmatch", true, []string{"lib_top", "lib_ci"})
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(adminCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		uBooks, _, err := store.BooksPage(adminCtx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
		if err != nil || len(uBooks) != 1 {
			t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
		}

		if err := store.SetBookBangumiBinding(adminCtx, uBooks[0], 0, BookScrapedMetadata{}); err != nil {
			t.Fatalf("SetBookBangumiBinding(unbind): %v", err)
		}
		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary: %v", err)
		}

		// b_ci MUST keep its parsed ComicInfo.xml fields while clearing Bangumi binding!
		bmCI, ok, err := store.BookMetadataByID(ctx, "b_ci")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_ci): ok=%v err=%v", ok, err)
		}
		if bmCI.MatchOrigin != BookMatchManualUnmatched || bmCI.BgmSubjectID != 0 || bmCI.BgmCoverURL != "" ||
			bmCI.ComicInfoStatus != "parsed" ||
			bmCI.Title != "ComicInfo 标题" || bmCI.Summary != "ComicInfo 简介" ||
			bmCI.ReleaseDate != "2020-05-01" || bmCI.ISBN != "978-4-1111-2222-3" ||
			bmCI.Number != "1" || len(bmCI.Authors) != 1 || len(bmCI.Tags) != 1 {
			t.Fatalf("b_ci non-NSFW manual_unmatched erased parsed ComicInfo fields: %+v", bmCI)
		}

		// b_plain has no parsed ComicInfo -> stale unlocked auto fields MUST still be cleared!
		bmPlain, ok, err := store.BookMetadataByID(ctx, "b_plain")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_plain): ok=%v err=%v", ok, err)
		}
		if bmPlain.MatchOrigin != BookMatchManualUnmatched || bmPlain.BgmSubjectID != 0 || bmPlain.BgmCoverURL != "" ||
			bmPlain.Title != "" || bmPlain.Summary != "" || bmPlain.ReleaseDate != "" || bmPlain.ISBN != "" {
			t.Fatalf("b_plain unparsed manual_unmatched retained stale auto fields: %+v", bmPlain)
		}
	})

	t.Run("manual_unmatched_r18_still_clears_unlocked_details_even_with_parsed_comicinfo", func(t *testing.T) {
		ctx := t.Context()
		store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-ci-unmatch-r18.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		for _, id := range []string{"lib_a", "lib_b"} {
			if err := store.UpsertLibrary(ctx, Library{
				ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "A/R18CIWork", "b_r18", "Vol 01.cbz", 2048)
		wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "B/R18CIWork", "b_r18_lock", "Vol 01.cbz", 1024)

		for _, bid := range []string{"b_r18", "b_r18_lock"} {
			if err := store.BackfillBookComicInfo(ctx, bid, BookScrapedMetadata{
				Title:            "ComicInfo 原标题",
				Summary:          "R18 旧简介",
				ReleaseDate:      "2021-06-06",
				ISBN:             "978-4-9999-8888-7",
				ComicInfoVersion: "v1",
				ComicInfoStatus:  "parsed",
			}, true); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertBookScrapedMetadata(ctx, bid, BookScrapedMetadata{
				BgmSubjectID: 61001,
				BgmCoverURL:  "https://example.invalid/r18.jpg",
				BgmIsNSFW:    true,
				MatchOrigin:  "auto",
			}); err != nil {
				t.Fatal(err)
			}
		}
		lockedSum := "手动锁定安全简介"
		yes := true
		if err := store.PatchBookMetadata(ctx, "b_r18_lock", BookMetadataPatch{
			Summary:     &lockedSum,
			SummaryLock: &yes,
		}); err != nil {
			t.Fatal(err)
		}

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionR18CIUnmatch", true, []string{"lib_a", "lib_b"})
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
		uSeriesList, _, err := store.SeriesPage(adminCtx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
		if err != nil || len(uSeriesList) != 1 {
			t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
		}
		uBooks, _, err := store.BooksPage(adminCtx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
		if err != nil || len(uBooks) != 1 {
			t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
		}

		if err := store.SetBookBangumiBinding(adminCtx, uBooks[0], 0, BookScrapedMetadata{}); err != nil {
			t.Fatalf("SetBookBangumiBinding(unbind): %v", err)
		}
		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary: %v", err)
		}

		bmR18, ok, err := store.BookMetadataByID(ctx, "b_r18")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_r18): ok=%v err=%v", ok, err)
		}
		if bmR18.MatchOrigin != BookMatchManualUnmatched || bmR18.BgmSubjectID != 0 || bmR18.BgmIsNSFW ||
			bmR18.Title != "ComicInfo 原标题" || bmR18.Summary != "" || bmR18.ReleaseDate != "" || bmR18.ISBN != "" {
			t.Fatalf("b_r18 manual_unmatched failed to clear unlocked R18 details: %+v", bmR18)
		}

		bmLocked, ok, err := store.BookMetadataByID(ctx, "b_r18_lock")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b_r18_lock): ok=%v err=%v", ok, err)
		}
		if bmLocked.MatchOrigin != BookMatchManualUnmatched || bmLocked.BgmIsNSFW ||
			!bmLocked.SummaryLock || bmLocked.Summary != "手动锁定安全简介" ||
			bmLocked.ReleaseDate != "" || bmLocked.ISBN != "" {
			t.Fatalf("b_r18_lock manual_unmatched lock/clear mismatch: %+v", bmLocked)
		}
	})

	t.Run("manual_same_binding_preserves_parsed_comicinfo_while_rebind_clears_stale", func(t *testing.T) {
		// Same binding (!bindingChanged) with empty union Summary/ISBN must keep physical parsed ComicInfo values
		// while still applying non-empty union ReleaseDate.
		dstSame := BookMetadata{
			BookID:          "b_same",
			ComicInfoStatus: "parsed",
			MatchOrigin:     "auto",
			BgmSubjectID:    80001,
			Title:           "CI 标题",
			Summary:         "CI 简介",
			ReleaseDate:     "2020-05-01",
			ISBN:            "978-4-1111-2222-3",
		}
		srcSame := BookMetadata{
			BookID:       "u_same",
			MatchOrigin:  "manual",
			BgmSubjectID: 80001,
			Summary:      "",
			ReleaseDate:  "2022-02-02",
			ISBN:         "",
		}
		if !mergeUnionBookMetadataWriteback(&dstSame, srcSame) {
			t.Fatal("expected same-binding manual writeback to report changed=true")
		}
		if dstSame.MatchOrigin != "manual" || dstSame.BgmSubjectID != 80001 ||
			dstSame.Summary != "CI 简介" || dstSame.ReleaseDate != "2022-02-02" || dstSame.ISBN != "978-4-1111-2222-3" {
			t.Fatalf("same-binding manual writeback erased parsed ComicInfo: %+v", dstSame)
		}

		// Rebinding (bindingChanged == true) to a new subject MUST clear stale unlocked fields before applying new values.
		dstRebind := BookMetadata{
			BookID:          "b_rebind",
			ComicInfoStatus: "parsed",
			MatchOrigin:     "auto",
			BgmSubjectID:    80001,
			Title:           "CI 标题",
			Summary:         "旧误匹配简介",
			ReleaseDate:     "2018-01-01",
			ISBN:            "978-0-0000-0000-0",
		}
		srcRebind := BookMetadata{
			BookID:       "u_rebind",
			MatchOrigin:  "manual",
			BgmSubjectID: 80002,
			Summary:      "新条目简介",
			ReleaseDate:  "",
			ISBN:         "978-4-2222-3333-4",
		}
		if !mergeUnionBookMetadataWriteback(&dstRebind, srcRebind) {
			t.Fatal("expected rebind manual writeback to report changed=true")
		}
		if dstRebind.MatchOrigin != "manual" || dstRebind.BgmSubjectID != 80002 ||
			dstRebind.Title != "CI 标题" ||
			dstRebind.Summary != "新条目简介" || dstRebind.ReleaseDate != "" || dstRebind.ISBN != "978-4-2222-3333-4" {
			t.Fatalf("rebind manual writeback mismatch: %+v", dstRebind)
		}

		// Non-NSFW manual_unmatched with non-empty parsed src fills empty unlocked fields on dst.
		dstEmptyCI := BookMetadata{
			BookID:          "b_empty_ci",
			ComicInfoStatus: "parsed",
			MatchOrigin:     "auto",
			BgmSubjectID:    80001,
			Summary:         "",
			ReleaseDate:     "2020-05-01",
			ISBN:            "",
		}
		srcParsedUnmatch := BookMetadata{
			BookID:          "u_parsed_unmatch",
			ComicInfoStatus: "parsed",
			MatchOrigin:     BookMatchManualUnmatched,
			Summary:         "联合保留非空简介",
			ReleaseDate:     "2021-01-01",
			ISBN:            "978-4-3333-4444-5",
		}
		if !mergeUnionBookMetadataWriteback(&dstEmptyCI, srcParsedUnmatch) {
			t.Fatal("expected manual_unmatched writeback to report changed=true")
		}
		if dstEmptyCI.MatchOrigin != BookMatchManualUnmatched || dstEmptyCI.BgmSubjectID != 0 ||
			dstEmptyCI.Summary != "联合保留非空简介" || dstEmptyCI.ReleaseDate != "2020-05-01" || dstEmptyCI.ISBN != "978-4-3333-4444-5" {
			t.Fatalf("manual_unmatched non-empty parsed merge mismatch: %+v", dstEmptyCI)
		}
	})
}

func TestUnionWritebackKoboDismissedOwnerLibraryPermissionThreeBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-kobo-dismissed-perms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "kd_phys_a", Name: "PhysA", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "kd_phys_b", Name: "PhysB", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "kd_phys_a", "kd_sa", "RootA/Shared", "kd_ba", "Vol 01.cbz", 128)
	wbInsertPhysicalSeriesAndBook(t, store, "kd_phys_b", "kd_sb", "RootB/Shared", "kd_bb", "Vol 01.cbz", 128)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "KoboDismissUnion", true, []string{"kd_phys_a", "kd_phys_b"})
	if err != nil {
		t.Fatal(err)
	}
	var uBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='kd_ba'`).Scan(&uBookID); err != nil {
		t.Fatal(err)
	}

	// Create 3 non-admin users representing the 3 permission branches of §4.4:
	//  - partialUser: direct access to kd_phys_a ONLY (not kd_phys_b) + unionLib
	//  - unionOnlyUser: access to unionLib ONLY (neither kd_phys_a nor kd_phys_b)
	//  - noAccessUser: empty library allowlist (neither unionLib nor physical libs)
	partialUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_partial", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{"kd_phys_a", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_union_only", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	noAccessUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_no_access", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}

	mkDevice := func(u User, token string) KoboDevice {
		t.Helper()
		dev, err := store.CreateKoboDevice(WithUserScope(ctx, u.Scope()), u.Username+"-kobo", token, token[:4])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at) VALUES(?,'comic',?,5000)`,
			dev.ID, uBookID,
		); err != nil {
			t.Fatal(err)
		}
		return dev
	}
	devPartial := mkDevice(partialUser, "tok_partial_1111")
	devUnionOnly := mkDevice(unionOnlyUser, "tok_uniononly_2222")
	devNoAccess := mkDevice(noAccessUser, "tok_noaccess_3333")

	dismissedFor := func(deviceID string) []string {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, `SELECT item_id FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' ORDER BY item_id ASC`, deviceID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Step 1: Staggered removal of unauthorized layer kd_phys_b (keeping kd_phys_a in union).
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"kd_phys_a"}); err != nil {
		t.Fatal(err)
	}
	// partialUser has direct access to retained kd_phys_a -> must NOT write dismissed item into unauthorized departing kd_phys_b!
	if got := dismissedFor(devPartial.ID); !slices.Equal(got, []string{uBookID}) {
		t.Fatalf("partialUser after removing unauthorized kd_phys_b = %v, want [%s]", got, uBookID)
	}
	// unionOnlyUser has no direct access to either physical layer -> lossless writeback to departing kd_phys_b while retaining union row!
	wantUnionOnlyStep1 := []string{"kd_bb", uBookID}
	slices.Sort(wantUnionOnlyStep1)
	if got := dismissedFor(devUnionOnly.ID); !slices.Equal(got, wantUnionOnlyStep1) {
		t.Fatalf("unionOnlyUser after removing kd_phys_b = %v, want %v", got, wantUnionOnlyStep1)
	}
	// noAccessUser has neither permission -> must NOT write dismissed item to kd_phys_b!
	if got := dismissedFor(devNoAccess.ID); !slices.Equal(got, []string{uBookID}) {
		t.Fatalf("noAccessUser after removing kd_phys_b = %v, want [%s]", got, uBookID)
	}

	// Step 2: Dissolve union library completely (DeleteLibrary).
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	// partialUser: writes back ONLY to authorized kd_phys_a (kd_ba), never kd_bb!
	if got := dismissedFor(devPartial.ID); !slices.Equal(got, []string{"kd_ba"}) {
		t.Fatalf("partialUser after union dissolve = %v, want [kd_ba]", got)
	}
	// unionOnlyUser: lossless writeback to kd_ba as well (already had kd_bb from step 1)!
	if got := dismissedFor(devUnionOnly.ID); !slices.Equal(got, []string{"kd_ba", "kd_bb"}) {
		t.Fatalf("unionOnlyUser after union dissolve = %v, want [kd_ba kd_bb]", got)
	}
	// noAccessUser: writes back NOTHING (and stale union row deleted)!
	if got := dismissedFor(devNoAccess.ID); len(got) != 0 {
		t.Fatalf("noAccessUser after union dissolve = %v, want empty", got)
	}
}
