package extmeta

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func seedGalleryMagazineFixture(t *testing.T, path string, includeChapter bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, db, `
CREATE TABLE gallery (
  gid INTEGER PRIMARY KEY,
  token TEXT,
  title TEXT,
  title_jpn TEXT,
  category TEXT,
  thumb TEXT,
  uploader TEXT,
  posted INTEGER,
  filecount INTEGER,
  filesize INTEGER,
  expunged INTEGER DEFAULT 0,
  removed INTEGER DEFAULT 0,
  replaced INTEGER DEFAULT 0,
  rating REAL DEFAULT 0,
  root_gid INTEGER DEFAULT 0
);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE gid_tid (gid INTEGER NOT NULL, tid INTEGER NOT NULL, PRIMARY KEY (gid, tid));
CREATE TABLE gallery_meta (key TEXT PRIMARY KEY, value TEXT);

-- Whole magazine anthology: high rating, other:anthology, and 5 artist: tags.
INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid) VALUES
  (9001, 'tok-anth', 'COMIC X-EROS #80 [Chinese] [無邪気漢化組] [Decensored]', 'COMIC X-EROS #80 [中国翻訳] [無邪気漢化組] [無修正]', 'Manga', 'https://img.example/9001.jpg', 4.95, 0,0,0,0),
  (9002, 'tok-bavel', 'COMIC BAVEL 2020-07 [Digital]', 'COMIC BAVEL 2020年7月号 [DL版]', 'Manga', 'https://img.example/9002.jpg', 4.85, 0,0,0,0),
  (9003, 'tok-other', '[Other Author] Another Story (COMIC X-EROS #80) [Chinese] [無邪気漢化組] [Decensored]', '[別作者] 別の単話作品 (COMIC X-EROS #80) [無邪気漢化組] [無修正]', 'Manga', 'https://img.example/9003.jpg', 4.70, 0,0,0,0);

INSERT INTO tag(id, name) VALUES
  (1, 'other:anthology'),
  (2, 'artist:alpha'),
  (3, 'artist:beta'),
  (4, 'artist:gamma'),
  (5, 'artist:delta'),
  (6, 'artist:epsilon'),
  (7, 'artist:takaoka motofumi'),
  (8, 'language:chinese'),
  (9, 'other:magazine');

INSERT INTO gid_tid(gid, tid) VALUES
  (9001, 1), (9001, 2), (9001, 3), (9001, 4), (9001, 5), (9001, 6), (9001, 8),
  (9002, 9), (9002, 2), (9002, 3), (9002, 4), (9002, 5);
`)
	if includeChapter {
		execManagerFixture(t, db, `
-- Target single chapter: lower rating than anthology, with author bracket + bilingual '|' title.
INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid) VALUES
  (9101, 'tok-ch-src', '[Takaoka Motofumi] Nurse na Kanojo no XX Kanri | 护士女友的××管理 (COMIC X-EROS #80) [Chinese] [無邪気漢化組] [Decensored]', '[高岡基文] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]', 'Manga', 'https://img.example/9101.jpg', 4.40, 0,0,0,0),
  (9102, 'tok-ch-plain', '[Takaoka Motofumi] Nurse na Kanojo no XX Kanri [Chinese] [無邪気漢化組] [Decensored]', '[高岡基文] ナースな彼女の××管理 [無邪気漢化組] [無修正]', 'Manga', 'https://img.example/9102.jpg', 4.80, 0,0,0,0);
INSERT INTO gid_tid(gid, tid) VALUES
  (9101, 7), (9101, 8),
  (9102, 7), (9102, 8);
`)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestGalleryTwoDigitDateDenoisingAndBilingualSplit(t *testing.T) {
	t.Parallel()
	parts := parseGalleryTitleParts("[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]")
	if len(parts.authors) != 0 {
		t.Fatalf("two-digit date [19.09] leaked into authors: %v", parts.authors)
	}
	if parts.primaryCore != "ナースな彼女の××管理" {
		t.Fatalf("primaryCore = %q, want ナースな彼女の××管理", parts.primaryCore)
	}
	if len(parts.parenContexts) != 1 || parts.parenContexts[0] != "COMIC X-EROS #80" {
		t.Fatalf("parenContexts = %v, want [COMIC X-EROS #80]", parts.parenContexts)
	}

	for _, dateTok := range []string{"19.09", "19-09", "19/09", "19.09.01", "24-12-31"} {
		if !isGalleryTwoDigitDate(dateTok) {
			t.Errorf("expected %q to be recognized as two-digit date", dateTok)
		}
	}
	for _, nonDate := range []string{"1/2", "3/4", "19.9", "19.00", "19.13", "19.09.32", "2019.09"} {
		if isGalleryTwoDigitDate(nonDate) {
			t.Errorf("expected %q NOT to be treated as two-digit date", nonDate)
		}
	}

	bilingual := parseGalleryTitleParts("[Author] Nurse na Kanojo | 护士女友的××管理 (COMIC X-EROS #80) [Chinese]")
	if len(bilingual.primaryParts) != 3 {
		t.Fatalf("expected full + 2 bilingual parts, got %v", bilingual.primaryParts)
	}
	if len(bilingual.parenContexts) != 1 || bilingual.parenContexts[0] != "COMIC X-EROS #80" {
		t.Fatalf("bilingual parenContexts = %v", bilingual.parenContexts)
	}
}

func TestGalleryMagazineSingleChapterVsAnthologyRanking(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "magazine-rank.sqlite")
	seedGalleryMagazineFixture(t, upstream, true)

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Magazine Rank Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	const datedChapter = "[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]"
	const undatedChapter = "ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]"
	const bilingualQuery = "护士女友的××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]"
	const wholeXeros = "COMIC X-EROS #80"
	const wholeBavel = "COMIC BAVEL 2020年7月号"

	seedMetadataSeries(t, store, "s-dated", "lib", datedChapter)
	seedMetadataSeries(t, store, "s-undated", "lib", undatedChapter)
	seedMetadataSeries(t, store, "s-bilingual", "lib", bilingualQuery)
	seedMetadataSeries(t, store, "s-xeros", "lib", wholeXeros)
	seedMetadataSeries(t, store, "s-bavel", "lib", wholeBavel)

	// 1. Manual SearchCandidates for dated & undated single-chapter queries must rank #9101 first
	//    (matching both primaryCore AND parenContext #80 ahead of higher-rated plain #9102 and anthology #9001).
	for _, tc := range []struct {
		seriesID string
		query    string
		wantTop  string
	}{
		{"s-dated", datedChapter, "9101"},
		{"s-dated", "", "9101"},
		{"s-undated", undatedChapter, "9101"},
		{"s-bilingual", bilingualQuery, "9101"},
		{"s-xeros", wholeXeros, "9001"},
		{"s-bavel", wholeBavel, "9002"},
	} {
		res, err := m.SearchCandidates(ctx, tc.seriesID, src.ID, tc.query)
		if err != nil {
			t.Fatalf("SearchCandidates(%s, %q): %v", tc.seriesID, tc.query, err)
		}
		cands := res.Candidates.([]*Entry)
		if len(cands) == 0 || cands[0].EntryID != tc.wantTop {
			gotIDs := make([]string, 0, len(cands))
			for _, c := range cands {
				gotIDs = append(gotIDs, c.EntryID)
			}
			t.Fatalf("SearchCandidates(%s, %q) ranked %v, want #1 = %s", tc.seriesID, tc.query, gotIDs, tc.wantTop)
		}
	}

	// Verify anthology score is suppressed <= 0.45 and single chapter stays >= 0.96.
	m.mu.RLock()
	sidecar := m.sidecars[src.ID]
	m.mu.RUnlock()
	hits, err := sidecar.searchWithPlan(ctx, []string{datedChapter, "ナースな彼女の××管理", "COMIC X-EROS #80"}, nil, []string{datedChapter}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		switch h.EntryID {
		case "9101":
			if h.tier != matchTierCoreExact || h.Score < 0.96 || !h.gallery.parenContextMatched {
				t.Fatalf("expected 9101 to be core exact with parenContextMatched, got %+v (%+v)", h, h.gallery)
			}
		case "9001":
			if h.tier > matchTierFuzzy || h.Score > 0.45 || !h.gallery.isAnthology {
				t.Fatalf("expected anthology 9001 demoted to fuzzy <=0.45, got %+v (%+v)", h, h.gallery)
			}
		case "9003":
			if h.tier > matchTierFuzzy || h.Score > 0.55 {
				t.Fatalf("expected same-magazine other chapter 9003 demoted to fuzzy <=0.55, got %+v (%+v)", h, h.gallery)
			}
		}
	}

	// 2. Auto-scrape must bind single chapters to #9101 and whole magazines to #9001 / #9002.
	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 5 {
		t.Fatalf("auto scrape run = %+v, want 5 matched", run)
	}
	for sid, want := range map[string]string{
		"s-dated":     "9101",
		"s-undated":   "9101",
		"s-bilingual": "9101",
		"s-xeros":     "9001",
		"s-bavel":     "9002",
	} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != want {
			t.Fatalf("%s bound %q, want %q", sid, got, want)
		}
	}
}

func TestGalleryMagazineNegativeGuardRejectsAnthologyWhenChapterAbsent(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "magazine-absent.sqlite")
	seedGalleryMagazineFixture(t, upstream, false)

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Magazine Absent Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-dated-miss", "lib", "[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]")
	seedMetadataSeries(t, store, "s-undated-miss", "lib", "ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]")
	seedMetadataSeries(t, store, "s-whole-mag", "lib", "COMIC X-EROS #80")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 1 || run.Unmatched != 2 {
		t.Fatalf("negative guard scrape = %+v, want matched=1 unmatched=2", run)
	}
	for _, sid := range []string{"s-dated-miss", "s-undated-miss"} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != "" {
			t.Fatalf("%s falsely bound to %q when single chapter is absent", sid, got)
		}
	}
	if got := readMetadata(t, store, "s-whole-mag").ExtEntryID; got != "9001" {
		t.Fatalf("whole magazine s-whole-mag bound %q, want 9001", got)
	}
}

func TestGalleryScoreWorksWithoutTagTablesFixture(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "minimal-no-tags.sqlite")
	db, err := sql.Open("sqlite", upstream)
	if err != nil {
		t.Fatal(err)
	}
	// Minimal fixture lacking gid_tid and tag tables entirely.
	execManagerFixture(t, db, `
CREATE TABLE gallery (
  gid INTEGER PRIMARY KEY,
  token TEXT,
  title TEXT,
  title_jpn TEXT,
  category TEXT,
  thumb TEXT,
  uploader TEXT,
  posted INTEGER,
  filecount INTEGER,
  filesize INTEGER,
  expunged INTEGER DEFAULT 0,
  removed INTEGER DEFAULT 0,
  replaced INTEGER DEFAULT 0,
  rating REAL DEFAULT 0,
  root_gid INTEGER DEFAULT 0
);
INSERT INTO gallery(gid,token,title,title_jpn,category,rating) VALUES
  (8001, 't1', 'COMIC X-EROS #80 [Digital]', 'COMIC X-EROS #80 [DL版]', 'Manga', 4.9),
  (8002, 't2', '[Author] Nurse Story (COMIC X-EROS #80) [Chinese]', '[作者] ナースな彼女の××管理 (COMIC X-EROS #80) [中国翻訳]', 'Manga', 4.2);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Minimal Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1,
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-ch", "lib", "[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組]")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 1 {
		t.Fatalf("minimal fixture scrape = %+v", run)
	}
	if got := readMetadata(t, store, "s-ch").ExtEntryID; got != "8002" {
		t.Fatalf("minimal fixture bound %q, want 8002", got)
	}
}
