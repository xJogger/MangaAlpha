package extmeta

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestGalleryV451P01SubtitleFragmentsIsolatedFromPrimaryCoreKeys(t *testing.T) {
	// 1. Bracketed titles across all ParseSeriesName punctuation separators must keep
	//    only the full primary title in primaryCoreKeys (never colon/dash/slash fragments).
	for _, raw := range []string{
		"[星光社 (青空)] 苍穹幻想物语: 远方星辰 [中国語、日本語] [DL版]",
		"[星光社 (青空)] 苍穹幻想物语：远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语 - 远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语 / 远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语 — 远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语 ─ 远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语_远方星辰 [DL版]",
		"[星光社 (青空)] 苍穹幻想物语~远方星辰 [DL版]",
	} {
		parsed := bangumi.ParseSeriesHybrid(raw, "")
		titles := append([]string{raw}, parsed.Candidates...)
		plan := buildSidecarSearchPlan(titles, nil, true, []string{raw})
		wantPrimary := cjk.ExactTitleKey("苍穹幻想物语远方星辰")
		if !slices.Contains(plan.primaryCoreKeys, wantPrimary) {
			t.Fatalf("raw=%q missing full primary core %q in %v", raw, wantPrimary, plan.primaryCoreKeys)
		}
		for _, badFrag := range []string{"苍穹幻想物语", "远方星辰", "日本语", "中国语"} {
			fk := cjk.ExactTitleKey(badFrag)
			if slices.Contains(plan.primaryCoreKeys, fk) {
				t.Errorf("raw=%q leaked secondary/noise fragment %q into primaryCoreKeys: %v", raw, fk, plan.primaryCoreKeys)
			}
		}
		// Secondary fragments remain available in queryCoreKeys for fallback recall.
		if !slices.Contains(plan.queryCoreKeys, cjk.ExactTitleKey("苍穹幻想物语")) {
			t.Errorf("raw=%q lost secondary recall fragment in queryCoreKeys: %v", raw, plan.queryCoreKeys)
		}
	}

	// 2. Unbracketed bare title with colon keeps only the full title in primaryCoreKeys,
	//    while unbracketed bare magazine & bilingual '|' titles keep all authoritative cores.
	{
		bare := "苍穹幻想物语: 远方星辰"
		parsed := bangumi.ParseSeriesHybrid(bare, "")
		plan := buildSidecarSearchPlan(append([]string{bare}, parsed.Candidates...), nil, true, []string{bare})
		if !slices.Equal(plan.primaryCoreKeys, []string{cjk.ExactTitleKey("苍穹幻想物语远方星辰")}) {
			t.Fatalf("bare colon primaryCoreKeys = %v, want only full title", plan.primaryCoreKeys)
		}
	}
	{
		mag := "COMIC STAR #80"
		plan := buildSidecarSearchPlan([]string{mag}, nil, true, []string{mag})
		if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("COMIC STAR #80")) {
			t.Fatalf("bare magazine primaryCoreKeys = %v", plan.primaryCoreKeys)
		}
	}
	{
		bilingual := "Starlight | 星光"
		plan := buildSidecarSearchPlan([]string{bilingual}, nil, true, []string{bilingual})
		for _, want := range []string{"Starlight | 星光", "Starlight", "星光"} {
			if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey(want)) {
				t.Fatalf("bilingual primaryCoreKeys missing %q: %v", want, plan.primaryCoreKeys)
			}
		}
	}

	// 3. End-to-end auto-scrape: full match (0.99) is never vetoed by an unrelated
	//    authorless short entry matching only the colon prefix; also covers all 3 regressions
	//    (generic subfolder fallback, ComicInfo.xml embedded title, bare + bilingual titles).
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "v451-p01.sqlite")
	db, err := sql.Open("sqlite", upstream)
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
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (1001, 't1', '[Circle Starlight (Aozora)] Sky Fantasy: Distant Stars [Chinese] [Digital]', '[星光社 (青空)] 苍穹幻想物语: 远方星辰 [中国翻訳] [DL版]', 'Non-H', 4.6, 0,0,0,0),
  (1002, 't2', 'Sky Fantasy [Digital]', '苍穹幻想物语 [DL版]', 'Non-H', 4.9, 0,0,0,0),
  (1003, 't3', '[Circle Starlight (Aozora)] Star Journey Chronicle [Digital]', '[星光社 (青空)] 星辰旅途物语 [DL版]', 'Non-H', 4.7, 0,0,0,0),
  (1004, 't4', 'COMIC STAR #80 [Digital]', 'COMIC STAR #80 [DL版]', 'Non-H', 4.8, 0,0,0,0),
  (1005, 't5', '[Circle Horizon] Starlight | 星光 [Digital]', '[地平线社] Starlight | 星光 [DL版]', 'Non-H', 4.7, 0,0,0,0),
  (1006, 't6', 'Unrelated Short Prefix [Digital]', '独立短前篇 [DL版]', 'Non-H', 4.9, 0,0,0,0);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "V451 P01 Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	// Main P0-1 case: bracketed title with colon subtitle + multi-language tag.
	seedMetadataSeries(t, store, "s-colon", "lib", "[星光社 (青空)] 苍穹幻想物语: 远方星辰 [中国語、日本語] [DL版]")
	// Regression 1: generic subfolder fallback ("单行本" under parent series folder).
	seedMetadataSeries(t, store, "s-subfolder", "lib", "单行本")
	execManagerFixture(t, store.DB(), `UPDATE series SET relative_path=? WHERE id='s-subfolder'`, "图库/[星光社 (青空)] 苍穹幻想物语: 远方星辰 [DL版]/单行本")
	// Regression 2: opaque folder resolved via cached ComicInfo.xml Series/Title.
	seedMetadataSeries(t, store, "s-comicinfo", "lib", "[星光社] 归档目录01")
	seedWave2BBook(t, store, "b-comicinfo", "s-comicinfo", "lib", "01.cbz", 1)
	if err := store.UpsertBookScrapedMetadata(ctx, "b-comicinfo", database.BookScrapedMetadata{
		Title:       "星辰旅途物语",
		Authors:     []database.Author{{Name: "青空", Role: "writer"}},
		MatchOrigin: "auto",
	}); err != nil {
		t.Fatal(err)
	}
	// Regression 3: bare magazine & bare bilingual '|' titles.
	seedMetadataSeries(t, store, "s-bare-mag", "lib", "COMIC STAR #80")
	seedMetadataSeries(t, store, "s-bilingual", "lib", "Starlight | 星光")
	// Negative guard: when full title is absent, short colon-prefix entry #1006 MUST NOT false-bind.
	seedMetadataSeries(t, store, "s-absent-full", "lib", "[星光社 (青空)] 独立短前篇: 不存在的续章 [DL版]")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 5 || run.Unmatched != 1 {
		t.Fatalf("P0-1 scrape run = %+v, want matched=5 unmatched=1", run)
	}
	for sid, want := range map[string]string{
		"s-colon":       "1001",
		"s-subfolder":   "1001",
		"s-comicinfo":   "1003",
		"s-bare-mag":    "1004",
		"s-bilingual":   "1005",
		"s-absent-full": "",
	} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != want {
			t.Errorf("%s bound %q, want %q", sid, got, want)
		}
	}
}

func TestGalleryV451P02SelectGalleryMatchActiveFilterAndSameTierGuard(t *testing.T) {
	t.Parallel()

	t.Run("expunged tier1 falls back to active tier2 without false conflict", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "1", Score: 0.99, tier: matchTierExactRaw,
				gallery: &galleryMatch{gid: 1, tier: matchTierExactRaw, exactRaw: true, active: false, cores: []string{"skyfantasy"}, authors: []string{"other"}},
			},
			{
				EntryID: "2", Score: 0.96, tier: matchTierCoreIssueExact,
				gallery: &galleryMatch{gid: 2, tier: matchTierCoreIssueExact, active: true, cores: []string{"skyfantasy"}, authors: []string{"aozora"}},
			},
		}
		got, ok := selectGalleryMatch(hits, false)
		if !ok || got.EntryID != "2" {
			t.Fatalf("selectGalleryMatch = (%+v, %v), want active entry 2", got, ok)
		}
	})

	t.Run("expunged conflicting entry is isolated before same-tier check", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "10", Score: 0.99, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 10, tier: matchTierCoreExact, active: true, cores: []string{"skyfantasy"}, authors: []string{"aozora"}},
			},
			{
				EntryID: "11", Score: 0.95, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 11, tier: matchTierCoreExact, active: false, cores: []string{"unrelated"}, authors: []string{"rival"}},
			},
		}
		got, ok := selectGalleryMatch(hits, false)
		if !ok || got.EntryID != "10" {
			t.Fatalf("selectGalleryMatch = (%+v, %v), want active entry 10", got, ok)
		}
	})

	t.Run("lower-tier fuzzy substring never vetoes higher-tier core exact hit", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "20", Score: 0.96, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 20, tier: matchTierCoreExact, active: true, cores: []string{"skyfantasy"}},
			},
			{
				EntryID: "21", Score: 0.955, tier: matchTierFuzzy,
				gallery: &galleryMatch{gid: 21, tier: matchTierFuzzy, active: true, cores: []string{"skyfantasyextra"}},
			},
		}
		got, ok := selectGalleryMatch(hits, false)
		if !ok || got.EntryID != "20" {
			t.Fatalf("selectGalleryMatch = (%+v, %v), want tier3 entry 20", got, ok)
		}
	})

	t.Run("same-tier distinct cores within 0.05 still brake", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "30", Score: 0.99, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 30, tier: matchTierCoreExact, active: true, cores: []string{"alpha"}, authors: []string{"aozora"}},
			},
			{
				EntryID: "31", Score: 0.96, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 31, tier: matchTierCoreExact, active: true, cores: []string{"beta"}},
			},
		}
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("expected same-tier distinct-core brake, got %+v", got)
		}
	})

	t.Run("same-tier conflicting artists still brake", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "40", Score: 0.96, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 40, tier: matchTierCoreExact, active: true, cores: []string{"starry"}, authors: []string{"artistone", "sharedcircle"}, artists: []string{"artistone"}},
			},
			{
				EntryID: "41", Score: 0.96, tier: matchTierCoreExact,
				gallery: &galleryMatch{gid: 41, tier: matchTierCoreExact, active: true, cores: []string{"starry"}, authors: []string{"artisttwo", "sharedcircle"}, artists: []string{"artisttwo"}},
			},
		}
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("expected same-tier conflicting-artist brake, got %+v", got)
		}
	})
}

func TestGalleryV451P03MultiLanguageNoiseAndMicroUnpairedBrackets(t *testing.T) {
	// 1. classifyReleaseModifier covers Japanese/English/Korean variants & Ideographic comma lists.
	for _, tc := range []struct {
		in       string
		wantMods []string
		wantPure bool
	}{
		{"日本語", []string{"lang:ja"}, true},
		{"日本语", []string{"lang:ja"}, true},
		{"日语", []string{"lang:ja"}, true},
		{"日文", []string{"lang:ja"}, true},
		{"英語", []string{"lang:en"}, true},
		{"英文", []string{"lang:en"}, true},
		{"韓国語", []string{"lang:ko"}, true},
		{"韩语", []string{"lang:ko"}, true},
		{"韩文", []string{"lang:ko"}, true},
		{"中国語、日本語", []string{"lang:zh", "lang:ja"}, true},
		{"Chinese, Japanese / Digital", []string{"lang:zh", "lang:ja", "ed:digital"}, true},
		{"春、夏", nil, false},
		{"星光、中文", []string{"lang:zh"}, false},
	} {
		mods, pure := classifyReleaseModifier(tc.in)
		if pure != tc.wantPure || !slices.Equal(mods, tc.wantMods) {
			t.Errorf("classifyReleaseModifier(%q) = (%v, %v), want (%v, %v)", tc.in, mods, pure, tc.wantMods, tc.wantPure)
		}
	}

	rawMods := extractReleaseModifiers("[星光社 (青空)] 苍穹幻想物语 [中国語、日本語] [DL版]")
	for _, want := range []string{"lang:zh", "lang:ja", "ed:digital"} {
		if _, ok := rawMods[want]; !ok {
			t.Errorf("extractReleaseModifiers missing %q in %+v", want, rawMods)
		}
	}
	for k := range rawMods {
		if k == "tag:中国语日本语" {
			t.Errorf("pure multi-language bracket leaked as custom tag: %+v", rawMods)
		}
	}

	// 2. stripUnpairedEdgeBrackets strips only orphan edge brackets while preserving paired brackets.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"日本語]", "日本語"},
		{"[中国語", "中国語"},
		{"苍穹物语 (前篇)", "苍穹物语 (前篇)"},
		{"苍穹物语 (前篇))", "苍穹物语 (前篇)"},
		{"(苍穹物语 (前篇)", "苍穹物语 (前篇)"},
		{"[前篇] 苍穹物语", "[前篇] 苍穹物语"},
		{"]星光物语[", "星光物语"},
	} {
		if got := stripUnpairedEdgeBrackets(tc.in); got != tc.want {
			t.Errorf("stripUnpairedEdgeBrackets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// 3. Micro engine outputting orphan-bracket noise slices ("日本語]", "中国語、日本語]")
	//    or noise-bracket fragments ("星月" from "[星月汉化组]") must be filtered out,
	//    while valid paired-paren titles ("苍穹物语 (前篇)") survive intact.
	t.Run("micro orphan-bracket Japanese noise stripped and filtered while paired parens survive", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "苍穹物语 (前篇)" {
			runeTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "日本語]" {
			runeTags[r] = bangumi.MicroTagBAlt
		}
		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		sample := "[星光社 (青空)] 苍穹物语 (前篇) [中文、日本語] [DL版]"
		mp, ok := enrichGalleryPartsWithMicro(sample)
		if !ok {
			t.Fatal("expected enrichGalleryPartsWithMicro to return ok=true for valid title")
		}
		if !slices.Contains(mp.titles, "苍穹物语 (前篇)") {
			t.Fatalf("valid paired-paren micro title lost: %+v", mp)
		}
		if len(mp.altTitles) != 0 {
			t.Fatalf("noise fragment leaked into micro altTitles: %v", mp.altTitles)
		}
		plan := buildSidecarSearchPlan([]string{sample}, nil, true, []string{sample})
		if slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("日本語")) {
			t.Fatalf("noise language fragment leaked into primaryCoreKeys: %v", plan.primaryCoreKeys)
		}
	})

	t.Run("micro orphan-bracket multi-language noise and scanlator slice filtered", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "星辰旅途 (前篇)" {
			runeTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "中国語、日本語]月夜" {
			runeTags[r] = bangumi.MicroTagBAlt
		}
		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		sample := "[星光社 (青空)] 星辰旅途 (前篇) [中国語、日本語] [月夜汉化组] [DL版]"
		mp, ok := enrichGalleryPartsWithMicro(sample)
		if !ok {
			t.Fatal("expected enrichGalleryPartsWithMicro to return ok=true")
		}
		if !slices.Contains(mp.titles, "星辰旅途 (前篇)") {
			t.Fatalf("valid paired-paren micro title lost: %+v", mp)
		}
		if len(mp.altTitles) != 0 {
			t.Fatalf("multi-lang or scanlator noise fragment leaked into altTitles: %v", mp.altTitles)
		}
	})
}

func TestGalleryV451P14DualCircleArtistTagsAndPhoneticReverification(t *testing.T) {
	// 1. parseGalleryTitleParts preserves BOTH outer circle and inner artist, filtering noise/dates.
	{
		p := parseGalleryTitleParts("[Circle Aurora (Wakura)] Sky Fantasy [DL版]")
		if !slices.Contains(p.authors, cjk.ExactTitleKey("Wakura")) || !slices.Contains(p.authors, cjk.ExactTitleKey("Circle Aurora")) {
			t.Fatalf("dual keys missing for [Circle Aurora (Wakura)]: authors=%v", p.authors)
		}
		if !slices.Equal(p.artists, []string{cjk.ExactTitleKey("Wakura")}) {
			t.Fatalf("specific artists = %v, want [wakura]", p.artists)
		}
	}
	{
		p := parseGalleryTitleParts("[星光社 (青空)] 苍穹幻想物语 [中国語、日本語]")
		if !slices.Contains(p.authors, cjk.ExactTitleKey("青空")) || !slices.Contains(p.authors, cjk.ExactTitleKey("星光社")) {
			t.Fatalf("dual keys missing for [星光社 (青空)]: authors=%v", p.authors)
		}
	}
	{
		pDateOuter := parseGalleryTitleParts("[19.09 (青空)] 苍穹幻想物语")
		if !slices.Equal(pDateOuter.authors, []string{cjk.ExactTitleKey("青空")}) {
			t.Fatalf("2-digit date outer leaked: %v", pDateOuter.authors)
		}
		pDateInner := parseGalleryTitleParts("[星光社 (19.09)] 苍穹幻想物语")
		if !slices.Equal(pDateInner.authors, []string{cjk.ExactTitleKey("星光社")}) {
			t.Fatalf("2-digit date inner leaked: %v", pDateInner.authors)
		}
		pNoiseInner := parseGalleryTitleParts("[星光社 (DL版)] 苍穹幻想物语")
		if !slices.Equal(pNoiseInner.authors, []string{cjk.ExactTitleKey("星光社")}) {
			t.Fatalf("noise inner leaked or dropped outer circle: %v", pNoiseInner.authors)
		}
	}

	// 2. Phonetic gate thresholds: >=4 syllables F1>=0.80, 2..3 syllables exact skeleton, <2 rejected.
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"わくら", "Wakura", true},
		{"ワクラ", "Wakura", true},
		{"はる", "Haru", true},
		{"さくら はるか", "Sakura Haruka", true},
		{"みどりかわ", "Midorikawa", true},
		{"わくら", "Haruka", false},
		{"さくら", "Saku", false},
		{"あ", "A", false},
		{"さくら はるか", "Kurokawa Tsubasa", false},
	} {
		if got := phoneticAuthorMatches(tc.a, tc.b); got != tc.want {
			t.Errorf("phoneticAuthorMatches(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}

	// 3. End-to-end DB matching WITH tag/gid_tid tables.
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "v451-p14-tags.sqlite")
	db, err := sql.Open("sqlite", upstream)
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
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (2001, 't1', '[Circle Aurora (Wakura)] Sky Chronicle [Digital]', '', 'Non-H', 4.6, 0,0,0,0),
  (2002, 't2', '[Circle Aurora (Wakura)] Dawn Horizon [English]', '', 'Non-H', 4.7, 0,0,0,0),
  (2003, 't3', '[星光社] Starlight Melody [Digital]', '', 'Non-H', 4.8, 0,0,0,0),
  (2004, 't4', '[Takahashi Kenzo] Sunset Path [Digital]', '', 'Non-H', 4.5, 0,0,0,0),
  (2005, 't5', '[Shared Circle (Artist Two)] Twin Stars [Digital]', '', 'Non-H', 4.5, 0,0,0,0);
INSERT INTO tag(id, name) VALUES
  (1, 'artist:wakura'),
  (2, 'group:circle aurora'),
  (3, 'artist:takahashi kenzo'),
  (4, 'artist:artist two'),
  (5, 'group:shared circle');
INSERT INTO gid_tid(gid, tid) VALUES
  (2001, 1), (2001, 2),
  (2002, 1), (2002, 2),
  (2003, 1), (2003, 2),
  (2004, 3),
  (2005, 4), (2005, 5);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "V451 P14 Tagged", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	// Positive cases:
	seedMetadataSeries(t, store, "s-circle-only", "lib", "[Circle Aurora] Sky Chronicle")
	seedMetadataSeries(t, store, "s-kana-romaji", "lib", "[わくら] Dawn Horizon")
	seedMetadataSeries(t, store, "s-tag-kana", "lib", "[わくら] Starlight Melody")
	seedMetadataSeries(t, store, "s-tag-latin", "lib", "[Wakura] Starlight Melody")
	seedMetadataSeries(t, store, "s-tag-group", "lib", "[Circle Aurora] Starlight Melody")
	// Negative anti-false-positive guards:
	seedMetadataSeries(t, store, "s-kana-mismatch", "lib", "[はるか] Dawn Horizon")
	seedMetadataSeries(t, store, "s-same-script-close", "lib", "[Takahashi Kenji] Sunset Path")
	seedMetadataSeries(t, store, "s-shared-circle-diff-artist", "lib", "[Shared Circle (Artist One)] Twin Stars")

	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 5 || run.Unmatched != 3 {
		t.Fatalf("P1-4 scrape run = %+v, want matched=5 unmatched=3", run)
	}
	for sid, want := range map[string]string{
		"s-circle-only":               "2001",
		"s-kana-romaji":               "2002",
		"s-tag-kana":                  "2003",
		"s-tag-latin":                 "2003",
		"s-tag-group":                 "2003",
		"s-kana-mismatch":             "",
		"s-same-script-close":         "",
		"s-shared-circle-diff-artist": "",
	} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != want {
			t.Errorf("%s bound %q, want %q", sid, got, want)
		}
	}

	// 4. Minimal DB fixture WITHOUT tag/gid_tid tables remains 100% compatible.
	upstreamMin := filepath.Join(root, "v451-p14-minimal.sqlite")
	dbMin, err := sql.Open("sqlite", upstreamMin)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, dbMin, `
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
  (3001, 'tm1', '[Circle Aurora (Wakura)] Minimal Star [Digital]', '', 'Non-H', 4.6);
`)
	if err := dbMin.Close(); err != nil {
		t.Fatal(err)
	}
	srcMin := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "V451 P14 Minimal", LocalPath: upstreamMin, SchemaType: SchemaGalleryV1,
	})
	syncManagerFixture(t, m, srcMin, false, "success")
	seedMetadataLibrary(t, store, "lib-min", true)
	if _, err := m.SetLibrarySources(ctx, "lib-min", []string{srcMin.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-min-kana", "lib-min", "[わくら] Minimal Star")
	runMin := runChainFixture(t, m, "lib-min", bangumi.ScrapeModeForce, nil)
	if runMin.Status != "success" || runMin.Matched != 1 {
		t.Fatalf("minimal tagless scrape = %+v, want matched=1", runMin)
	}
	if got := readMetadata(t, store, "s-min-kana").ExtEntryID; got != "3001" {
		t.Fatalf("minimal tagless s-min-kana bound %q, want 3001", got)
	}
}

func TestGalleryV451R1P21PeersAuthorConflictPreservesRawSpaces(t *testing.T) {
	// 1. Direct galleryPeersAuthorConflict check: spaced Romaji vs Kana authors & artists
	//    must preserve word boundaries via rawAuthors/rawArtists and not false-conflict.
	t.Run("raw spaced kana and romaji peers do not conflict", func(t *testing.T) {
		// Regression guard: collapsed keys lose the space before 'Y', breaking phonetic equivalence.
		if phoneticAuthorMatches(cjk.ExactTitleKey("Sakura Yui"), cjk.ExactTitleKey("さくら ゆい")) {
			t.Fatal("precondition failed: expected collapsed sakurayui vs さくらゆい to mismatch without space boundary")
		}
		a := &galleryMatch{
			gid: 101, tier: matchTierCoreExact, active: true,
			cores:      []string{cjk.ExactTitleKey("Starlight Sketchbook")},
			authors:    []string{cjk.ExactTitleKey("Sakura Yui")},
			rawAuthors: []string{"Sakura Yui"},
		}
		b := &galleryMatch{
			gid: 102, tier: matchTierCoreExact, active: true,
			cores:      []string{cjk.ExactTitleKey("Starlight Sketchbook")},
			authors:    []string{cjk.ExactTitleKey("さくら ゆい")},
			rawAuthors: []string{"さくら ゆい"},
		}
		if galleryPeersAuthorConflict(a, b) {
			t.Fatal("expected no author conflict between [Sakura Yui] and [さくら ゆい]")
		}

		// Inner artist space-boundary pair: "Sora Yuki" vs "そら ゆき".
		aArtist := &galleryMatch{
			gid: 103, tier: matchTierCoreExact, active: true,
			cores:      []string{cjk.ExactTitleKey("Morning Breeze")},
			artists:    []string{cjk.ExactTitleKey("Sora Yuki")},
			rawArtists: []string{"Sora Yuki"},
		}
		bArtist := &galleryMatch{
			gid: 104, tier: matchTierCoreExact, active: true,
			cores:      []string{cjk.ExactTitleKey("Morning Breeze")},
			artists:    []string{cjk.ExactTitleKey("そら ゆき")},
			rawArtists: []string{"そら ゆき"},
		}
		if galleryPeersAuthorConflict(aArtist, bArtist) {
			t.Fatal("expected no artist conflict between [Sora Yuki] and [そら ゆき] when rawArtists preserve space boundary")
		}

		// Genuinely different authors still conflict.
		c := &galleryMatch{
			gid: 105, tier: matchTierCoreExact, active: true,
			cores:      []string{cjk.ExactTitleKey("Starlight Sketchbook")},
			authors:    []string{cjk.ExactTitleKey("Kurokawa Haru")},
			rawAuthors: []string{"Kurokawa Haru"},
		}
		if !galleryPeersAuthorConflict(a, c) {
			t.Fatal("expected conflict between [Sakura Yui] and [Kurokawa Haru]")
		}
	})

	// 2. End-to-end DB matching: two active entries (root_gid=0) for the same all-ages work
	//    labeled [Sakura Yui] vs [さくら ゆい] (and a tag-backed spaced pair artist:sora yuki vs そら ゆき)
	//    must pass selectGalleryMatch and auto-bind cleanly without peer conflict veto.
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "v451-r1-p21.sqlite")
	db, err := sql.Open("sqlite", upstream)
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
INSERT INTO gallery(gid,token,title,title_jpn,category,rating,expunged,removed,replaced,root_gid) VALUES
  (4001, 't1', '[Sakura Yui] Starlight Sketchbook [English]', '', 'Non-H', 4.6, 0,0,0,0),
  (4002, 't2', '[さくら ゆい] Starlight Sketchbook [Digital]', '', 'Non-H', 4.8, 0,0,0,0),
  (4003, 't3', '[Circle Dawn] Morning Breeze [English]', '', 'Non-H', 4.5, 0,0,0,0),
  (4004, 't4', '[夜明け社 (そら ゆき)] Morning Breeze [Digital]', '', 'Non-H', 4.7, 0,0,0,0);
INSERT INTO tag(id, name) VALUES
  (1, 'artist:sora yuki'),
  (2, 'group:circle dawn');
INSERT INTO gid_tid(gid, tid) VALUES
  (4003, 1), (4003, 2);
`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "V451 R1-P2-1 Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib-r1p21", true)
	if _, err := m.SetLibrarySources(ctx, "lib-r1p21", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	seedMetadataSeries(t, store, "s-sakura-romaji", "lib-r1p21", "[Sakura Yui] Starlight Sketchbook")
	seedMetadataSeries(t, store, "s-sakura-kana", "lib-r1p21", "[さくら ゆい] Starlight Sketchbook")
	seedMetadataSeries(t, store, "s-sora-yuki", "lib-r1p21", "[Sora Yuki] Morning Breeze")

	run := runChainFixture(t, m, "lib-r1p21", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 3 || run.Unmatched != 0 {
		t.Fatalf("R1-P2-1 scrape run = %+v, want matched=3 unmatched=0", run)
	}
	for sid, want := range map[string]string{
		"s-sakura-romaji": "4002", // higher rating among matching peers
		"s-sakura-kana":   "4002",
		"s-sora-yuki":     "4004",
	} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != want {
			t.Errorf("%s bound %q, want %q", sid, got, want)
		}
	}
}
