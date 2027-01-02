package database

import (
	"path/filepath"
	"slices"
	"testing"
)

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
