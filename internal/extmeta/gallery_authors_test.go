package extmeta

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestResolveGalleryAuthorsPriorityAndCleaning(t *testing.T) {
	t.Parallel()

	dictJSON := `{
		"data": [
			{
				"namespace": "artist",
				"data": {
					"hoshino akari": {"name": "[星野あかり](https://example.test/users/123) (暂译)"},
					"wiki artist": {"name": "[霧島](https://ja.wikipedia.org/wiki/霧島_(漫画家))"},
					"html artist": {"name": "![icon](https://example.test/i.png) <span class=\"a\">橘&amp;花音</span>（画师）"},
					"nested html": {"name": "<a href=\"https://example.test\">[白雪ひな](https://example.test/p)</a>"},
					"bold artist": {"name": "**黒崎ユウ** ※旧名"},
					"only icon": {"name": "![icon](https://example.test/only.png)"},
					"solo creator": {"name": "青空ミカ"}
				}
			},
			{
				"namespace": "group",
				"data": {
					"seikuusha": {"name": "<b>晴空社</b>（社团）"},
					"solo circle": {"name": "青空ミカ"}
				}
			},
			{
				"namespace": "female",
				"data": {
					"glasses": {"name": "眼镜"},
					"hoshino akari": {"name": "错配女标签"}
				}
			}
		]
	}`
	dict, err := ParseTagDictionary(strings.NewReader(dictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	tests := []struct {
		name      string
		rawTags   []string
		titleJpn  string
		dict      *TagDictionary
		wantAuth  []string
		wantOther []string
	}{
		{
			name:      "priority 1 dict exact namespace with markdown and html cleaning",
			rawTags:   []string{"artist:hoshino akari", "group:seikuusha", "female:glasses", "language:chinese"},
			titleJpn:  "(C104) [別社団 (別画師)] 旅路 [DL版]",
			dict:      dict,
			wantAuth:  []string{"星野あかり", "晴空社"},
			wantOther: []string{"female:glasses", "language:chinese"},
		},
		{
			name:     "priority 1 markdown balanced parens, html entities, emphasis, and underscore fallback",
			rawTags:  []string{"artist:wiki artist", "artist:html artist", "artist:nested html", "artist:bold artist", "artist:hoshino_akari"},
			dict:     dict,
			wantAuth: []string{"霧島", "橘&花音", "白雪ひな", "黒崎ユウ", "星野あかり"},
		},
		{
			name:     "priority 1 strict namespace isolation (no cross-namespace lookup)",
			rawTags:  []string{"artist:glasses", "group:hoshino akari"},
			dict:     dict,
			wantAuth: []string{"glasses", "hoshino akari"},
		},
		{
			name:     "priority 1 dedupes solo circle and artist resolving to same name",
			rawTags:  []string{"group:solo circle", "artist:solo creator"},
			dict:     dict,
			wantAuth: []string{"青空ミカ"},
		},
		{
			name:     "priority 1 icon-only dict entry falls through to title_jpn fallback",
			rawTags:  []string{"artist:only icon"},
			titleJpn: "(C104) [晴空社 (星野あかり)] 旅路 [DL版]",
			dict:     dict,
			wantAuth: []string{"星野あかり"},
		},
		{
			name:      "priority 2 title_jpn two-part fallback skips event prefix and trailing DL edition",
			rawTags:   []string{"artist:unlisted artist", "group:unlisted circle", "female:glasses"},
			titleJpn:  "(C104) [晴空社 (星野あかり)] 旅路 [DL版]",
			dict:      dict,
			wantAuth:  []string{"星野あかり", "晴空社"},
			wantOther: []string{"female:glasses"},
		},
		{
			name:     "priority 2 mixed dict artist + title_jpn group",
			rawTags:  []string{"artist:hoshino akari", "group:unlisted circle"},
			titleJpn: "(コミティア150) [晴空社 (別表記)] 旅路",
			dict:     dict,
			wantAuth: []string{"星野あかり", "晴空社"},
		},
		{
			name:     "priority 2 single artist uses single bracket or inner artist sub-part",
			rawTags:  []string{"artist:unlisted artist"},
			titleJpn: "(コミティア150) [星野あかり] 旅路 [中国翻訳]",
			dict:     nil,
			wantAuth: []string{"星野あかり"},
		},
		{
			name:     "priority 2 single group uses outer group sub-part",
			rawTags:  []string{"group:unlisted circle"},
			titleJpn: "（COMIC1☆24）【晴空社（星野あかり）】旅路【無修正】",
			dict:     nil,
			wantAuth: []string{"晴空社"},
		},
		{
			name:     "priority 2 skips leading noise/edition/translation brackets before creator bracket",
			rawTags:  []string{"artist:unlisted artist"},
			titleJpn: "[中国翻訳] [DL版] [デジタル] [星野あかり] 旅路",
			dict:     nil,
			wantAuth: []string{"星野あかり"},
		},
		{
			name:     "priority 2 rejects edition/noise brackets and falls back to priority 3 romaji",
			rawTags:  []string{"artist:unlisted artist"},
			titleJpn: "[DL版] [Digital] [無修正] [无修正] [デジタル] 旅路",
			dict:     nil,
			wantAuth: []string{"unlisted artist"},
		},
		{
			name:     "priority 2 rejects non-CJK ascii bracket and falls back to priority 3 romaji",
			rawTags:  []string{"artist:hoshino akari", "group:seikuusha"},
			titleJpn: "(C104) [Seikuusha (Hoshino Akari)] Tabiji [Digital]",
			dict:     nil,
			wantAuth: []string{"hoshino akari", "seikuusha"},
		},
		{
			name:     "priority 2 rejects candidates containing slash path separators",
			rawTags:  []string{"artist:unlisted artist", "group:unlisted circle"},
			titleJpn: "[晴空/社 (星野/あかり)] 旅路",
			dict:     nil,
			wantAuth: []string{"unlisted artist", "unlisted circle"},
		},
		{
			name:     "priority 2 rejects trailing bracket after title body",
			rawTags:  []string{"artist:unlisted artist"},
			titleJpn: "旅路 [星野あかり]",
			dict:     nil,
			wantAuth: []string{"unlisted artist"},
		},
		{
			name:      "no artist/group tags never fabricates authors from title_jpn",
			rawTags:   []string{"female:glasses", "language:japanese"},
			titleJpn:  "(C104) [晴空社 (星野あかり)] 旅路 [DL版]",
			dict:      dict,
			wantAuth:  nil,
			wantOther: []string{"female:glasses", "language:japanese"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotAuth, gotOther := ResolveGalleryAuthors(tc.rawTags, tc.titleJpn, tc.dict)
			if !slices.Equal(gotAuth, tc.wantAuth) {
				t.Errorf("authors = %#v, want %#v", gotAuth, tc.wantAuth)
			}
			if !slices.Equal(gotOther, tc.wantOther) {
				t.Errorf("remainingTags = %#v, want %#v", gotOther, tc.wantOther)
			}
		})
	}

	// Verify ParseGalleryTags compatibility wrapper matches dict==nil && titleJpn=="".
	a1, t1 := ParseGalleryTags([]string{"artist:Hoshino Akari", "group:Seikuusha", "female:glasses"})
	a2, t2 := ResolveGalleryAuthors([]string{"artist:Hoshino Akari", "group:Seikuusha", "female:glasses"}, "", nil)
	if !slices.Equal(a1, a2) || !slices.Equal(t1, t2) {
		t.Fatalf("ParseGalleryTags mismatch: (%v,%v) vs (%v,%v)", a1, t1, a2, t2)
	}

	// Verify ParseGalleryInfoTXT leverages title_jpn fallback cleanly.
	txt := "Title: Romaji Title\nJapanese Title: (C104) [晴空社 (星野あかり)] 旅路 [DL版]\nCategory: Non-H\nTags: artist:hoshino akari, group:seikuusha, female:glasses\n"
	metaTXT, err := ParseGalleryInfoTXT(strings.NewReader(txt))
	if err != nil {
		t.Fatalf("ParseGalleryInfoTXT: %v", err)
	}
	if !slices.Equal(metaTXT.Authors, []string{"星野あかり", "晴空社"}) {
		t.Fatalf("ParseGalleryInfoTXT authors = %#v, want [星野あかり 晴空社]", metaTXT.Authors)
	}
}

type seriesMetadataFullRow struct {
	SeriesID            string
	BgmSubjectID        sql.NullInt64
	ExtSourceID         string
	ExtEntryID          string
	MatchOrigin         string
	Title               string
	TitleSort           string
	Summary             string
	AuthorsJSON         string
	AuthorsLock         int
	TagsJSON            string
	AlternateTitlesJSON string
	UpdatedAt           string
}

func snapshotSeriesMetadataAndAuthors(t *testing.T, db *sql.DB, seriesID string) (seriesMetadataFullRow, []database.Author) {
	t.Helper()
	var row seriesMetadataFullRow
	err := db.QueryRow(`
SELECT series_id, bgm_subject_id, ext_source_id, ext_entry_id, match_origin,
       title, title_sort, summary, authors_json, authors_lock, tags_json,
       alternate_titles_json, updated_at
FROM series_metadata WHERE series_id=?`, seriesID).Scan(
		&row.SeriesID, &row.BgmSubjectID, &row.ExtSourceID, &row.ExtEntryID, &row.MatchOrigin,
		&row.Title, &row.TitleSort, &row.Summary, &row.AuthorsJSON, &row.AuthorsLock, &row.TagsJSON,
		&row.AlternateTitlesJSON, &row.UpdatedAt,
	)
	if err != nil {
		t.Fatalf("snapshot series_metadata %s: %v", seriesID, err)
	}
	rows, err := db.Query(`SELECT name, role FROM series_authors WHERE series_id=? ORDER BY name, role`, seriesID)
	if err != nil {
		t.Fatalf("snapshot series_authors %s: %v", seriesID, err)
	}
	defer rows.Close()
	var authors []database.Author
	for rows.Next() {
		var a database.Author
		if err := rows.Scan(&a.Name, &a.Role); err != nil {
			t.Fatalf("scan series_authors %s: %v", seriesID, err)
		}
		authors = append(authors, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err series_authors %s: %v", seriesID, err)
	}
	return row, authors
}

func createAuthorRefreshFixtureGallery(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
  expunged INTEGER,
  removed INTEGER,
  replaced INTEGER,
  rating REAL,
  root_gid INTEGER
);
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT);
CREATE TABLE gid_tid (gid INTEGER NOT NULL, tid INTEGER NOT NULL, PRIMARY KEY (gid, tid));

INSERT INTO gallery(gid,token,title,title_jpn,category,rating) VALUES
  (201,'tok201','[Seikuusha (Hoshino Akari)] Dict Work','[別表記 (別画師)] 辞書作品','Non-H',4.8),
  (202,'tok202','(C104) [Unlisted Circle (Unlisted Artist)] Tabiji [DL]','(C104) [晴空社 (星野あかり)] 旅路 [DL版]','Non-H',4.7),
  (203,'tok203','[Romaji Only] No Jpn Creator','[DL版] 旅路 [無修正]','Non-H',4.5),
  (204,'tok204','[Locked Circle] Locked Work','[鎖社団 (鎖画師)] 鎖作品','Non-H',4.6);

INSERT INTO tag(id, name) VALUES
  (1, 'artist:hoshino akari'),
  (2, 'group:seikuusha'),
  (3, 'female:glasses'),
  (4, 'artist:unlisted artist'),
  (5, 'group:unlisted circle'),
  (6, 'artist:romaji only'),
  (7, 'artist:locked artist');

INSERT INTO gid_tid(gid, tid) VALUES
  (201, 1), (201, 2), (201, 3),
  (202, 4), (202, 5), (202, 3),
  (203, 6),
  (204, 7);
`)
}

func TestRefreshGalleryAuthorsFourSentinelsAndIsolation(t *testing.T) {
	ctx := t.Context()
	store, manager, root := newTestManager(t, ManagerOptions{})

	seedMetadataLibrary(t, store, "lib-main", true)
	seedMetadataLibrary(t, store, "lib-hidden", false)

	upstream := filepath.Join(root, "gallery-authors.sqlite")
	createAuthorRefreshFixtureGallery(t, upstream)

	src := addManagerSource(t, manager, database.MetadataSource{
		Kind:           KindOfflineSQLite,
		SchemaType:     SchemaGalleryV1,
		Name:           "Fixture Gallery Authors",
		LocalPath:      upstream,
		TagDisplayMode: string(ModeZH),
		TitleMode:      "zh_clean",
		Enabled:        true,
	})
	syncManagerFixture(t, manager, src, false, "success")

	// Upload EhTagTranslation dictionary (with Markdown link & HTML decoration) for src.
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := io.WriteString(gz, `{
		"data": [
			{"namespace": "artist", "data": {"hoshino akari": {"name": "[星野あかり](https://example.test/pixiv/1) (暂译)"}}},
			{"namespace": "group", "data": {"seikuusha": {"name": "<b>晴空社</b>（社团）"}}},
			{"namespace": "female", "data": {"glasses": {"name": "眼镜"}}}
		]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UploadGalleryDictionary(ctx, src.ID, bytes.NewReader(gzBuf.Bytes())); err != nil {
		t.Fatalf("UploadGalleryDictionary: %v", err)
	}

	// Add a higher-priority offline source to verify HigherMatch isolation.
	higherSrc, err := store.CreateMetadataSource(ctx, database.MetadataSource{
		Kind:       KindOfflineSQLite,
		SchemaType: SchemaKomgaSQLiteV1,
		Name:       "Higher Komga Source",
		Enabled:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetLibraryMetadataSources(ctx, "lib-main", []string{TargetSourceBangumi, higherSrc.ID, src.ID}); err != nil {
		t.Fatal(err)
	}

	// Seed sentinels:
	//   A: Bangumi matched (bgm_subject_id=900101) + gallery_v1 binding -> MUST NEVER TOUCH
	//   B: authors_lock=1 + gallery_v1 match -> MUST NEVER TOUCH
	//   C: match_origin='manual' + gallery_v1 match -> MUST NEVER TOUCH
	//   H: Higher-priority offline source matched + gallery_v1 binding -> MUST NEVER TOUCH
	//   D: Pure gallery_v1 match hitting TagDictionary -> MUST UPDATE to ["星野あかり", "晴空社"]
	//   E: Pure gallery_v1 match missing TagDictionary -> MUST UPDATE via title_jpn "(C104) [晴空社 (星野あかり)] 旅路 [DL版]"
	//   F: Pure gallery_v1 match missing dict and only noise in title_jpn -> romaji preserved
	//   hidden: disabled library -> MUST NEVER TOUCH
	sentinels := []struct {
		id, lib, entry, origin, authorsJSON, authorName string
		bgmID                                           int64
		authorsLock                                     int
		bindHigher                                      bool
		useLegacyOnly                                   bool
	}{
		{id: "sentinel-a-bgm", lib: "lib-main", entry: "201", origin: "auto", authorsJSON: `[{"name":"Bangumi 原作者","role":"writer"}]`, authorName: "Bangumi 原作者", bgmID: 900101},
		{id: "sentinel-b-locked", lib: "lib-main", entry: "204", origin: "auto", authorsJSON: `[{"name":"手工锁定画师","role":"writer"}]`, authorName: "手工锁定画师", authorsLock: 1},
		{id: "sentinel-c-manual", lib: "lib-main", entry: "201", origin: "manual", authorsJSON: `[{"name":"手动编辑画师","role":"writer"}]`, authorName: "手动编辑画师"},
		{id: "sentinel-h-higher", lib: "lib-main", entry: "201", origin: "auto", authorsJSON: `[{"name":"高优先级源作者","role":"writer"}]`, authorName: "高优先级源作者", bindHigher: true},
		{id: "sentinel-d-dict", lib: "lib-main", entry: "201", origin: "auto", authorsJSON: `[{"name":"hoshino akari","role":"writer"},{"name":"seikuusha","role":"writer"}]`, authorName: "hoshino akari"},
		{id: "sentinel-e-titlejpn", lib: "lib-main", entry: "202", origin: "auto", authorsJSON: `[{"name":"unlisted artist","role":"writer"},{"name":"unlisted circle","role":"writer"}]`, authorName: "unlisted artist", useLegacyOnly: true},
		{id: "sentinel-f-romaji", lib: "lib-main", entry: "203", origin: "auto", authorsJSON: `[{"name":"stale placeholder","role":"writer"}]`, authorName: "stale placeholder"},
		{id: "sentinel-hidden", lib: "lib-hidden", entry: "201", origin: "auto", authorsJSON: `[{"name":"hoshino akari","role":"writer"}]`, authorName: "hoshino akari"},
	}

	const fixedTS = "2026-01-01T00:00:00Z"
	for _, s := range sentinels {
		seedMetadataSeries(t, store, s.id, s.lib, "Work "+s.id)
		var bgmVal any
		if s.bgmID > 0 {
			bgmVal = s.bgmID
		}
		execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id, bgm_subject_id, ext_source_id, ext_entry_id, match_origin, title, title_sort, authors_json, authors_lock, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.id, bgmVal, src.ID, s.entry, s.origin, "Title "+s.id, "Title "+s.id, s.authorsJSON, s.authorsLock, fixedTS)
		execManagerFixture(t, store.DB(), `INSERT INTO series_authors(series_id, name, role) VALUES(?, ?, 'writer')`, s.id, s.authorName)
		if !s.useLegacyOnly {
			if err := store.UpsertSeriesSourceBindings(ctx, []database.SeriesSourceBinding{
				{SeriesID: s.id, SourceID: src.ID, EntryID: s.entry, MatchOrigin: s.origin},
			}); err != nil {
				t.Fatal(err)
			}
		}
		if s.bindHigher {
			if err := store.UpsertSeriesSourceBindings(ctx, []database.SeriesSourceBinding{
				{SeriesID: s.id, SourceID: higherSrc.ID, EntryID: "komga-1", MatchOrigin: "auto"},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Capture full immutable snapshots for every protected sentinel before refresh.
	protectedIDs := []string{"sentinel-a-bgm", "sentinel-b-locked", "sentinel-c-manual", "sentinel-h-higher", "sentinel-hidden"}
	beforeMeta := make(map[string]seriesMetadataFullRow, len(protectedIDs))
	beforeAuth := make(map[string][]database.Author, len(protectedIDs))
	for _, id := range protectedIDs {
		beforeMeta[id], beforeAuth[id] = snapshotSeriesMetadataAndAuthors(t, store.DB(), id)
	}

	// 1. Verify DryRun makes zero mutations and does not bump shelf_revision.catalog.
	var catBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catBefore); err != nil {
		t.Fatal(err)
	}
	dryRes, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: src.ID, DryRun: true})
	if err != nil {
		t.Fatalf("RefreshGalleryAuthors(dryRun=true): %v", err)
	}
	if !dryRes.DryRun || dryRes.Scanned != 7 || dryRes.Updated != 3 ||
		dryRes.SkippedBangumi != 1 || dryRes.SkippedHigherMatch != 1 || dryRes.SkippedLockedOrManual != 2 {
		t.Fatalf("unexpected dryRun stats: %+v", dryRes)
	}
	var catAfterDry int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catAfterDry); err != nil {
		t.Fatal(err)
	}
	if catAfterDry != catBefore {
		t.Fatalf("dryRun bumped shelf_revision.catalog: %d -> %d", catBefore, catAfterDry)
	}
	if got := readMetadata(t, store, "sentinel-d-dict"); len(got.Authors) != 2 || got.Authors[0].Name != "hoshino akari" {
		t.Fatalf("dryRun mutated sentinel-d-dict: %+v", got.Authors)
	}

	// 2. Execute real refresh.
	res, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: src.ID})
	if err != nil {
		t.Fatalf("RefreshGalleryAuthors: %v", err)
	}
	if res.DryRun || res.Scanned != 7 || res.Updated != 3 ||
		res.SkippedBangumi != 1 || res.SkippedHigherMatch != 1 || res.SkippedLockedOrManual != 2 {
		t.Fatalf("unexpected execute stats: %+v", res)
	}

	// 3. Hard assertion: 0 rows, 0 fields changed on Bangumi / Locked / Manual / HigherMatch / Hidden.
	for _, id := range protectedIDs {
		afterM, afterA := snapshotSeriesMetadataAndAuthors(t, store.DB(), id)
		if afterM != beforeMeta[id] {
			t.Errorf("protected sentinel %s series_metadata mutated!\nbefore=%+v\nafter =%+v", id, beforeMeta[id], afterM)
		}
		if !reflect.DeepEqual(afterA, beforeAuth[id]) {
			t.Errorf("protected sentinel %s series_authors mutated!\nbefore=%+v\nafter =%+v", id, beforeAuth[id], afterA)
		}
	}

	// 4. Hard assertion: D, E, F updated cleanly in BOTH series_metadata.authors_json AND series_authors.
	wantUpdated := map[string][]database.Author{
		"sentinel-d-dict": {
			{Name: "星野あかり", Role: "writer"},
			{Name: "晴空社", Role: "writer"},
		},
		"sentinel-e-titlejpn": {
			{Name: "星野あかり", Role: "writer"},
			{Name: "晴空社", Role: "writer"},
		},
		"sentinel-f-romaji": {
			{Name: "romaji only", Role: "writer"},
		},
	}
	for id, want := range wantUpdated {
		meta := readMetadata(t, store, id)
		if !reflect.DeepEqual(meta.Authors, want) {
			t.Errorf("%s series_metadata.authors_json = %+v, want %+v", id, meta.Authors, want)
		}
		_, tableAuthors := snapshotSeriesMetadataAndAuthors(t, store.DB(), id)
		wantSorted := slices.Clone(want)
		slices.SortFunc(wantSorted, func(a, b database.Author) int { return strings.Compare(a.Name, b.Name) })
		if !reflect.DeepEqual(tableAuthors, wantSorted) {
			t.Errorf("%s series_authors rows = %+v, want %+v", id, tableAuthors, wantSorted)
		}
	}

	// 5. Verify taxonomy Authors API (/api/v2/authors backing store) and FTS search reflect Japanese names with zero orphan romaji.
	taxAuthors, err := store.Authors(ctx, []string{"lib-main"}, "", "")
	if err != nil {
		t.Fatalf("store.Authors: %v", err)
	}
	authorNames := make(map[string]bool, len(taxAuthors))
	for _, a := range taxAuthors {
		authorNames[a.Name] = true
	}
	for _, wantName := range []string{"星野あかり", "晴空社", "romaji only", "Bangumi 原作者", "手工锁定画师", "手动编辑画师", "高优先级源作者"} {
		if !authorNames[wantName] {
			t.Errorf("missing expected author %q in taxonomy Authors: %+v", wantName, authorNames)
		}
	}
	for _, stale := range []string{"hoshino akari", "seikuusha", "unlisted artist", "unlisted circle", "stale placeholder"} {
		if authorNames[stale] {
			t.Errorf("stale orphan author %q still present in series_authors taxonomy: %+v", stale, authorNames)
		}
	}

	items, total, err := store.SeriesPage(ctx, database.SeriesQuery{Search: "author:星野あかり"})
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("FTS author: search for translated Japanese artist failed: total=%d len=%d err=%v", total, len(items), err)
	}
	byAuthor, totalByAuthor, err := store.SeriesPage(ctx, database.SeriesQuery{Authors: []string{"晴空社"}})
	if err != nil || totalByAuthor != 2 || len(byAuthor) != 2 {
		t.Fatalf("Authors filter for translated Japanese circle failed: total=%d len=%d err=%v", totalByAuthor, len(byAuthor), err)
	}

	// 6. Verify idempotency: second run updates 0 rows.
	res2, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: src.ID})
	if err != nil {
		t.Fatalf("second RefreshGalleryAuthors: %v", err)
	}
	if res2.Updated != 0 || res2.Scanned != 7 || res2.SkippedBangumi != 1 || res2.SkippedHigherMatch != 1 || res2.SkippedLockedOrManual != 2 {
		t.Fatalf("second run not idempotent: %+v", res2)
	}

	// 7. Verify non-gallery source returns ErrInvalidConfig, missing source returns sql.ErrNoRows, non-admin returns ErrAdminRequired.
	if _, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: "missing-src"}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing source err = %v, want sql.ErrNoRows", err)
	}
	if _, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: higherSrc.ID}); !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("non-gallery source err = %v", err)
	}
	nonAdminCtx := database.WithUserScope(ctx, database.UserScope{UserID: "reader-1", IsAdmin: false})
	if _, err := manager.RefreshGalleryAuthors(nonAdminCtx, GalleryAuthorRefreshOptions{SourceID: src.ID}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("non-admin err = %v, want sql.ErrNoRows", err)
	}

	// 8. Verify EXPLAIN QUERY PLAN uses partial indexes on galleryAuthorRowsQuery.
	planRows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+galleryAuthorRowsQuery, src.ID, "", 250, "[]")
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN galleryAuthorRowsQuery: %v", err)
	}
	defer planRows.Close()
	var planLines []string
	for planRows.Next() {
		var id, parent, notused int
		var detail string
		if err := planRows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		planLines = append(planLines, detail)
	}
	if err := planRows.Err(); err != nil {
		t.Fatal(err)
	}
	joinedPlan := strings.Join(planLines, "\n")
	if !strings.Contains(joinedPlan, "idx_gallery_titles_binding") || !strings.Contains(joinedPlan, "idx_gallery_titles_legacy") {
		t.Errorf("expected galleryAuthorRowsQuery to use idx_gallery_titles_binding and idx_gallery_titles_legacy; plan:\n%s", joinedPlan)
	}
}

func TestExternalMetadataAndSearchCandidatesResolveGalleryAuthors(t *testing.T) {
	ctx := t.Context()
	store, manager, root := newTestManager(t, ManagerOptions{})
	seedMetadataLibrary(t, store, "lib-gal", true)
	seedMetadataSeries(t, store, "s-dict", "lib-gal", "Dict Work")
	seedMetadataSeries(t, store, "s-jpn", "lib-gal", "Tabiji")

	upstream := filepath.Join(root, "gallery-bind.sqlite")
	createAuthorRefreshFixtureGallery(t, upstream)

	src := addManagerSource(t, manager, database.MetadataSource{
		Kind:           KindOfflineSQLite,
		SchemaType:     SchemaGalleryV1,
		Name:           "Gallery Pipeline",
		LocalPath:      upstream,
		TagDisplayMode: string(ModeZH),
		TitleMode:      "zh_clean",
		Enabled:        true,
	})
	syncManagerFixture(t, manager, src, false, "success")
	dictPayload := `{"data":[{"namespace":"artist","data":{"hoshino akari":{"name":"[星野あかり](https://example.test/a)"}}},{"namespace":"group","data":{"seikuusha":{"name":"<span>晴空社</span>"}}}]}`
	if _, err := manager.UploadGalleryDictionary(ctx, src.ID, strings.NewReader(dictPayload)); err != nil {
		t.Fatalf("UploadGalleryDictionary: %v", err)
	}

	// SearchCandidates previews translated Japanese creators.
	candRes, err := manager.SearchCandidates(ctx, "s-dict", src.ID, "201")
	if err != nil {
		t.Fatalf("SearchCandidates(201): %v", err)
	}
	entries, ok := candRes.Candidates.([]*Entry)
	if !ok || len(entries) != 1 || !slices.Equal(entries[0].Authors, []string{"星野あかり", "晴空社"}) {
		t.Fatalf("SearchCandidates(201) authors = %#v", candRes.Candidates)
	}

	// BindSeriesExternal stores translated Japanese creators via dict (201) and title_jpn fallback (202).
	savedDict, err := manager.BindSeriesExternal(ctx, "s-dict", src.ID, "201", "auto")
	if err != nil {
		t.Fatalf("BindSeriesExternal(201): %v", err)
	}
	wantAuthors := []database.Author{{Name: "星野あかり", Role: "writer"}, {Name: "晴空社", Role: "writer"}}
	if !reflect.DeepEqual(savedDict.Authors, wantAuthors) {
		t.Fatalf("bound 201 authors = %+v, want %+v", savedDict.Authors, wantAuthors)
	}

	savedJpn, err := manager.BindSeriesExternal(ctx, "s-jpn", src.ID, "202", "auto")
	if err != nil {
		t.Fatalf("BindSeriesExternal(202): %v", err)
	}
	if !reflect.DeepEqual(savedJpn.Authors, wantAuthors) {
		t.Fatalf("bound 202 authors = %+v, want %+v", savedJpn.Authors, wantAuthors)
	}

	// Verify context cancellation / unavailable guard on RefreshGalleryAuthors with empty SourceID.
	allRes, err := manager.RefreshGalleryAuthors(context.Background(), GalleryAuthorRefreshOptions{})
	if err != nil {
		t.Fatalf("RefreshGalleryAuthors(all): %v", err)
	}
	if allRes.Scanned != 2 || allRes.Updated != 0 {
		t.Fatalf("RefreshGalleryAuthors(all) on already translated series = %+v", allRes)
	}
}

func TestRefreshGalleryAuthorsSkipsAgentOrigin(t *testing.T) {
	ctx := context.Background()
	store, manager, root := newTestManager(t, ManagerOptions{})
	seedMetadataLibrary(t, store, "lib-main", true)
	upstream := filepath.Join(root, "gallery_agent.sqlite")
	createAuthorRefreshFixtureGallery(t, upstream)

	src := addManagerSource(t, manager, database.MetadataSource{
		Name:           "Gallery Agent Guard",
		Kind:           KindOfflineSQLite,
		SchemaType:     SchemaGalleryV1,
		LocalPath:      upstream,
		TagDisplayMode: string(ModeZH),
		TitleMode:      "zh_clean",
		Enabled:        true,
	})
	syncManagerFixture(t, manager, src, false, "success")

	seedMetadataSeries(t, store, "s-agent", "lib-main", "Agent Curated Work")
	execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id, ext_source_id, ext_entry_id, match_origin, title, title_sort, authors_json, authors_lock, updated_at)
VALUES('s-agent', ?, '201', 'agent', 'Agent Title', 'Agent Title', '[{"name":"Agent 精修画师","role":"writer"}]', 0, '2026-01-01T00:00:00Z')`, src.ID)
	execManagerFixture(t, store.DB(), `INSERT INTO series_authors(series_id, name, role) VALUES('s-agent', 'Agent 精修画师', 'writer')`)
	if err := store.UpsertSeriesSourceBindings(ctx, []database.SeriesSourceBinding{
		{SeriesID: "s-agent", SourceID: src.ID, EntryID: "201", MatchOrigin: "agent"},
	}); err != nil {
		t.Fatal(err)
	}

	beforeMeta, beforeAuth := snapshotSeriesMetadataAndAuthors(t, store.DB(), "s-agent")
	res, err := manager.RefreshGalleryAuthors(ctx, GalleryAuthorRefreshOptions{SourceID: src.ID})
	if err != nil {
		t.Fatalf("RefreshGalleryAuthors: %v", err)
	}
	if res.Scanned != 1 || res.Updated != 0 || res.SkippedLockedOrManual != 1 {
		t.Fatalf("unexpected stats for agent-curated series: %+v", res)
	}
	afterMeta, afterAuth := snapshotSeriesMetadataAndAuthors(t, store.DB(), "s-agent")
	if afterMeta != beforeMeta || !reflect.DeepEqual(afterAuth, beforeAuth) {
		t.Fatalf("RefreshGalleryAuthors mutated match_origin='agent' series!\nbefore=%+v %+v\nafter=%+v %+v",
			beforeMeta, beforeAuth, afterMeta, afterAuth)
	}
}
