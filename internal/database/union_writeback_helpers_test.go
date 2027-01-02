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
