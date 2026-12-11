package database

import (
	"errors"
	"testing"
)

func TestPatchSeriesMetadataDemotesAutomaticNSFWVolumes(t *testing.T) {
	t.Parallel()
	for _, lock := range []bool{false, true} {
		name := "unlocked"
		if lock {
			name = "locked"
		}
		t.Run(name, func(t *testing.T) {
			s := openR1AStore(t)
			ctx := t.Context()
			r1aLibrary(t, s, "catalog", true)
			seedV33Book(t, s, "catalog", "work", "restricted")
			seedV33Book(t, s, "catalog", "work", "general")
			r1aExec(t, s, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at) VALUES ('work',100,1,'');
INSERT INTO book_metadata(book_id,title,summary,summary_lock,release_date,isbn,bgm_subject_id,bgm_is_nsfw,bgm_cover_url,bgm_cover_path,match_origin,ext_source_id,ext_entry_id,custom_cover_path)
VALUES ('restricted','Adult projection','Locked summary',1,'2020-01-01','fixture-isbn',101,1,'https://covers.example/adult','old.jpg','auto','external','entry','custom.jpg'),
       ('general','General projection','',0,'','',102,0,'https://covers.example/general','','auto','','','');
INSERT INTO book_source_bindings(book_id,source_id,entry_id,match_origin,updated_at) VALUES
 ('restricted','bangumi','101','auto',''), ('restricted','external','entry','auto',''), ('general','bangumi','102','auto','');
INSERT INTO book_cover_candidates(book_id,source_id,entry_id,cover_kind,cover_ref,is_nsfw,updated_at) VALUES
 ('restricted','bangumi','101','bangumi','https://covers.example/adult',1,''),
 ('restricted','external','entry','http_url','https://covers.example/external',0,''),
 ('general','bangumi','102','bangumi','https://covers.example/general',0,'');
`)
			series, err := s.SeriesByIDAny(ctx, "work", false)
			if err != nil {
				t.Fatal(err)
			}
			safe := false
			meta, err := s.PatchSeriesMetadata(ctx, series, SeriesMetadataPatch{IsNSFW: &safe, NSFWLock: &lock})
			if err != nil || meta.IsNSFW || meta.NSFWLock != lock {
				t.Fatalf("series = %+v, err = %v", meta, err)
			}
			bm, _, err := s.BookMetadataByID(ctx, "restricted")
			if err != nil || bm.BgmSubjectID != 0 || bm.BgmIsNSFW || bm.BgmCoverURL != "" || bm.BgmCoverPath != "" ||
				bm.Title != "" || bm.ReleaseDate != "" || bm.ISBN != "" || bm.Summary != "Locked summary" || !bm.SummaryLock ||
				bm.ExtEntryID != "entry" || bm.CustomCoverPath != "custom.jpg" {
				t.Fatalf("cleaned book = %+v, err = %v", bm, err)
			}
			bindings, err := s.ListBookSourceBindings(ctx, "restricted")
			if err != nil || len(bindings) != 1 || bindings[0].SourceID != "external" {
				t.Fatalf("remaining bindings = %+v, err = %v", bindings, err)
			}
			covers, err := s.ListBookCoverCandidates(ctx, "restricted")
			if err != nil || len(covers) != 1 || covers[0].SourceID != "external" {
				t.Fatalf("remaining covers = %+v, err = %v", covers, err)
			}
			general, _, err := s.BookMetadataByID(ctx, "general")
			if err != nil || general.BgmSubjectID != 102 || general.Title != "General projection" {
				t.Fatalf("general volume changed = %+v, err = %v", general, err)
			}
		})
	}
}

func TestPatchSeriesMetadataConflictsWithExplicitNSFWVolume(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"manual", "agent"} {
		t.Run(origin, func(t *testing.T) {
			s := openR1AStore(t)
			ctx := t.Context()
			r1aLibrary(t, s, "catalog", true)
			seedV33Book(t, s, "catalog", "work", "explicit")
			seedV33Book(t, s, "catalog", "work", "automatic")
			r1aExec(t, s, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at) VALUES ('work',100,1,'');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin) VALUES
 ('explicit',101,1,?), ('automatic',102,1,'auto');
`, origin)
			series, err := s.SeriesByIDAny(ctx, "work", false)
			if err != nil {
				t.Fatal(err)
			}
			safe, lock := false, true
			if _, err := s.PatchSeriesMetadata(ctx, series, SeriesMetadataPatch{IsNSFW: &safe, NSFWLock: &lock}); !errors.Is(err, ErrBookBangumiNSFWConflict) {
				t.Fatalf("expected NSFW conflict, got %v", err)
			}
			meta, err := s.SeriesMetadataByID(ctx, series)
			if err != nil || !meta.IsNSFW || meta.NSFWLock {
				t.Fatalf("classification changed despite conflict = %+v, err = %v", meta, err)
			}
			automatic, _, err := s.BookMetadataByID(ctx, "automatic")
			if err != nil || automatic.BgmSubjectID != 102 {
				t.Fatalf("automatic binding changed despite conflict = %+v, err = %v", automatic, err)
			}
		})
	}
}

func TestBookBangumiSourceRankSkipsDisabledBuiltin(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	seedV33Book(t, s, "catalog", "work", "book")
	for _, source := range []MetadataSource{
		{ID: "bangumi", Kind: "bangumi_archive", Name: "Built-in"},
		{ID: "other-archive", Kind: "bangumi_archive", Name: "Other", Enabled: true, Ready: true},
	} {
		if _, err := s.UpsertMetadataSource(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetLibraryMetadataSources(ctx, "catalog", []string{"bangumi", "other-archive"}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES ('work',100,'')`)
	book, err := s.BookByID(ctx, "book")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetBookBangumiBinding(ctx, book, 100, BookScrapedMetadata{BgmSubjectID: 101, BgmCoverURL: "https://covers.example/volume", MatchOrigin: "manual"}); err != nil {
		t.Fatal(err)
	}
	candidates, err := s.ListBookCoverCandidates(ctx, book.ID)
	if err != nil || len(candidates) != 1 || candidates[0].SourceID != "other-archive" || candidates[0].RankOrder != 1 {
		t.Fatalf("candidates = %+v, err = %v", candidates, err)
	}
}

func TestSetBookBangumiBindingPreservesExistingTitle(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	cases := []struct {
		id, title, comicInfo, extEntry string
		manual                         bool
	}{
		{id: "manual-title", title: "Manual title", manual: true},
		{id: "empty-title", manual: true},
		{id: "comicinfo-title", title: "ComicInfo title", comicInfo: "parsed"},
		{id: "imported-title", title: "Imported title", extEntry: "external-entry"},
	}
	for _, tc := range cases {
		seedV33Book(t, s, "catalog", "work", tc.id)
	}
	r1aExec(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES ('work',100,'')`)
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			r1aExec(t, s, `
INSERT INTO book_metadata(book_id,title,comicinfo_status,ext_entry_id,summary,release_date,isbn,bgm_subject_id,bgm_cover_path)
VALUES(?,?,?,?,'Old summary','1999-09-09','old-isbn',105,'old.jpg')`, tc.id, tc.title, tc.comicInfo, tc.extEntry)
			if tc.manual {
				if err := s.PatchBookMetadata(ctx, tc.id, BookMetadataPatch{Title: &tc.title}); err != nil {
					t.Fatal(err)
				}
			}
			book, err := s.BookByID(ctx, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			const coverURL = "https://covers.example/new"
			if err := s.SetBookBangumiBinding(ctx, book, 100, BookScrapedMetadata{
				Title: "Bangumi title", BgmSubjectID: 101, MatchOrigin: "manual", BgmCoverURL: coverURL,
				Summary: "New summary", ReleaseDate: "2020-01-01", ISBN: "new-isbn",
			}); err != nil {
				t.Fatal(err)
			}
			m, found, err := s.BookMetadataByID(ctx, book.ID)
			if err != nil || !found || m.TitleLock || !m.HasTitle() || m.Title != tc.title ||
				m.ComicInfoStatus != tc.comicInfo || m.ExtEntryID != tc.extEntry ||
				m.Summary != "New summary" || m.ReleaseDate != "2020-01-01" || m.ISBN != "new-isbn" ||
				m.BgmSubjectID != 101 || m.BgmCoverURL != coverURL || m.BgmCoverPath != "" {
				t.Fatalf("binding metadata = %+v, found = %t, err = %v", m, found, err)
			}
		})
	}
}

func TestUnsetNSFWBookBangumiBindingClearsUnlockedLegacyFields(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	seedV33Book(t, s, "catalog", "work", "book")
	r1aExec(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at) VALUES ('work',100,1,'')`)
	r1aExec(t, s, `
INSERT INTO book_metadata(book_id,title,summary,summary_lock,release_date,isbn,bgm_subject_id,bgm_is_nsfw,bgm_cover_url,match_origin)
VALUES ('book','Legacy adult title','Locked summary',1,'2020-01-01','old-isbn',101,1,'https://covers.example/adult','agent')`)
	book, err := s.BookByIDAny(ctx, "book")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetBookBangumiBinding(ctx, book, 0, BookScrapedMetadata{}); err != nil {
		t.Fatal(err)
	}
	m, found, err := s.BookMetadataByID(ctx, book.ID)
	if err != nil || !found || m.HasTitle() || m.Summary != "Locked summary" || !m.SummaryLock ||
		m.ReleaseDate != "" || m.ISBN != "" || m.BgmSubjectID != 0 || m.BgmIsNSFW || m.BgmCoverURL != "" ||
		m.MatchOrigin != BookMatchManualUnmatched {
		t.Fatalf("metadata after unbind = %+v, found = %t, err = %v", m, found, err)
	}
}

func TestBangumiBookRematchPreservesTitle(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	seedV33Book(t, s, "catalog", "work", "book")
	r1aExec(t, s, `
INSERT INTO series_metadata(series_id,bgm_subject_id,match_origin,updated_at) VALUES ('work',100,'auto','');
INSERT INTO book_metadata(book_id,title,comicinfo_status,match_origin) VALUES ('book','ComicInfo title','parsed','auto');`)
	series, err := s.SeriesByID(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ApplyMetadataChain(WithAutomaticMetadata(ctx), series, ChainSeriesMatch{
		Metadata: ScrapedMetadata{SubjectID: 100, MatchOrigin: "auto"},
		Replace:  true,
		Books: []ChainBookMatch{{
			BookID: "book", Metadata: BookScrapedMetadata{BgmSubjectID: 101, Summary: "New summary", MatchOrigin: "auto"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	m, found, err := s.BookMetadataByID(ctx, "book")
	if err != nil || !found || m.Title != "ComicInfo title" || m.Summary != "New summary" || m.BgmSubjectID != 101 {
		t.Fatalf("rematched metadata = %+v, found = %t, err = %v", m, found, err)
	}
}

func TestBookBangumiRebindClearsOnlySourceOwnedAdultTitle(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	for _, tc := range []struct {
		id, status      string
		lock, manual    bool
		replacementNSFW bool
	}{
		{id: "legacy"},
		{id: "legacy-to-adult", replacementNSFW: true},
		{id: "locked", lock: true},
		{id: "manual", manual: true},
		{id: "comicinfo", status: "parsed"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			seedV33Book(t, s, "catalog", tc.id, tc.id+"-book")
			r1aExec(t, s, `INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at) VALUES (?,100,1,'')`, tc.id)
			book, err := s.BookByIDAny(ctx, tc.id+"-book")
			if err != nil {
				t.Fatal(err)
			}
			title := "Existing volume title"
			r1aExec(t, s, `
INSERT INTO book_metadata(book_id,title,title_lock,comicinfo_status,bgm_subject_id,bgm_is_nsfw,match_origin)
VALUES (?,?,?,?,101,1,'manual')`, book.ID, title, tc.lock, tc.status)
			if tc.manual {
				if err := s.PatchBookMetadata(ctx, book.ID, BookMetadataPatch{Title: &title}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.SetBookBangumiBinding(ctx, book, 100, BookScrapedMetadata{
				BgmSubjectID: 102, BgmIsNSFW: tc.replacementNSFW, MatchOrigin: "manual",
			}); err != nil {
				t.Fatal(err)
			}
			wantTitle := title
			if !tc.lock && !tc.manual && tc.status == "" {
				wantTitle = ""
			}
			m, found, err := s.BookMetadataByID(ctx, book.ID)
			if err != nil || !found || m.Title != wantTitle || m.BgmIsNSFW != tc.replacementNSFW || m.BgmSubjectID != 102 {
				t.Fatalf("metadata after rebind = %+v, found = %t, err = %v", m, found, err)
			}
		})
	}
}

func TestForcedBookRematchClearsOldExternalTitlesAndProtectsOverrides(t *testing.T) {
	t.Parallel()
	s := openR1AStore(t)
	ctx := t.Context()
	r1aLibrary(t, s, "catalog", true)
	const oldTitle = "Existing volume title"
	for _, id := range []string{"bangumi", "removed", "replaced", "locked", "manual", "comicinfo", "manual-binding", "legacy-binding"} {
		seedV33Book(t, s, "catalog", "work", id)
		origin := "auto"
		switch id {
		case "legacy-binding":
			origin = ""
		case "manual-binding":
			origin = "manual"
		}
		r1aExec(t, s, `
INSERT INTO book_metadata(book_id,title,ext_source_id,ext_entry_id,match_origin,bgm_subject_id,title_lock,comicinfo_status)
VALUES (?,?,'old','old-entry',?,?,?,?)`, id, oldTitle, origin,
			map[string]int{"removed": 101}[id], id == "locked", map[string]string{"comicinfo": "parsed"}[id])
	}
	title := oldTitle
	if err := s.PatchBookMetadata(ctx, "manual", BookMetadataPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	series, err := s.SeriesByID(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	newSource := BookScrapedMetadata{Title: "New source title", ExtSourceID: "new", ExtEntryID: "new-entry", MatchOrigin: "auto"}
	if _, _, err := s.ApplyMetadataChain(WithAutomaticMetadata(ctx), series, ChainSeriesMatch{
		Metadata: ScrapedMetadata{SubjectID: 100, MatchOrigin: "auto"},
		Replace:  true,
		Books: []ChainBookMatch{
			{BookID: "bangumi", Metadata: BookScrapedMetadata{BgmSubjectID: 102, MatchOrigin: "auto"}},
			{BookID: "replaced", Metadata: BookScrapedMetadata{ExtSourceID: "new", ExtEntryID: "new-entry", MatchOrigin: "auto"}},
			{BookID: "manual", Metadata: newSource},
			{BookID: "comicinfo", Metadata: newSource},
			{BookID: "manual-binding", Metadata: newSource},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, title, entry string }{
		{"bangumi", "", ""},
		{"removed", "", ""},
		{"replaced", "", "new-entry"},
		{"locked", oldTitle, ""},
		{"manual", oldTitle, "new-entry"},
		{"comicinfo", oldTitle, "new-entry"},
		{"manual-binding", oldTitle, "old-entry"},
		{"legacy-binding", oldTitle, "old-entry"},
	} {
		m, found, err := s.BookMetadataByID(ctx, tc.id)
		if err != nil || !found || m.Title != tc.title || m.ExtEntryID != tc.entry {
			t.Errorf("%s after rematch = %+v, found = %t, err = %v", tc.id, m, found, err)
		}
	}
}
