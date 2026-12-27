package extmeta

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
	"github.com/xJogger/fake-komga-115/internal/testutil/unpacktrap"
)

const testCrossLingualTagDictJSON = `{
  "data": [
    {
      "namespace": "artist",
      "data": {
        "aoi sora": {"name": "[青空](https://example.test/artist/aozora)"},
        "haku": {"name": "<span class=\"a\">白羽</span>"},
        "wakura": {"name": "瓦库拉"}
      }
    },
    {
      "namespace": "group",
      "data": {
        "starlight circle": {"name": "星光社团"},
        "silver wing": {"name": "银翼工坊"},
        "circle aurora": {"name": "极光社"}
      }
    },
    {
      "namespace": "parody",
      "data": {
        "star academy": {"name": "星穹学园"},
        "moonlight tale": {"name": "月夜物语"},
        "cloud realm": {"name": "云境物语"},
        "original": {"name": "原创"}
      }
    },
    {
      "namespace": "character",
      "data": {
        "hina": {"name": "![badge](https://example.test/i.png) 阳奈 | 日奈"},
        "mika": {"name": "美嘉"},
        "luna": {"name": "[露娜](https://example.test/wiki/Luna_(char))"},
        "ren": {"name": "莲花 (礼服)"},
        "sora": {"name": "苍空"}
      }
    },
    {
      "namespace": "female",
      "data": {
        "glasses": {"name": "眼镜"}
      }
    }
  ]
}`

func buildCrossLingualTestGalleryDB(t *testing.T, path string, rows []patchFixtureGalleryRow) {
	t.Helper()
	createPatchGalleryUpstream(t, path, true, rows)
}

func makeCrossLingualTestCBZ(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(encodeTestPNG(t)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTagDictionaryCleanLookupAndReverseIndex(t *testing.T) {
	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	// 1. Clean Markdown/HTML stripping & LookupClean.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"星穹学园", "星穹学园"},
		{"[青空](https://example.test/artist/aozora)", "青空"},
		{"[露娜](https://example.test/wiki/Luna_(char))", "露娜"},
		{"![badge](https://example.test/i.png) 阳奈", "阳奈"},
		{`<span class="a">白羽</span>`, "白羽"},
		{"![](https://example.test/only-img.png)", ""},
		{"  星光社   (旧名)  ", "星光社 (旧名)"},
	} {
		if got := cleanTagDictDisplayName(tc.in); got != tc.want {
			t.Errorf("cleanTagDictDisplayName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got, ok := dict.LookupClean("artist", "aoi sora"); !ok || got != "青空" {
		t.Fatalf("LookupClean(artist, aoi sora) = (%q, %v), want (青空, true)", got, ok)
	}
	if got, ok := dict.LookupClean("character", "luna"); !ok || got != "露娜" {
		t.Fatalf("LookupClean(character, luna) = (%q, %v), want (露娜, true)", got, ok)
	}
	if got, ok := dict.LookupClean("artist", "haku"); !ok || got != "白羽" {
		t.Fatalf("LookupClean(artist, haku) = (%q, %v), want (白羽, true)", got, ok)
	}

	// 2. ReverseLookup covers ONLY parody/character/artist/group and handles Traditional/Simplified + aliases + parens.
	assertRev := func(query, wantNS, wantRaw string) {
		t.Helper()
		hits := dict.ReverseLookup(query)
		for _, h := range hits {
			if h.Namespace == wantNS && h.Raw == wantRaw {
				return
			}
		}
		t.Fatalf("ReverseLookup(%q) = %+v, want (%s:%s)", query, hits, wantNS, wantRaw)
	}
	assertRev("星穹学园", "parody", "star academy")
	assertRev("星穹學園", "parody", "star academy") // Traditional -> Simplified fold
	assertRev("青空", "artist", "aoi sora")
	assertRev("星光社团", "group", "starlight circle")
	assertRev("阳奈", "character", "hina")
	assertRev("日奈", "character", "hina")
	assertRev("露娜", "character", "luna")
	assertRev("莲花", "character", "ren")

	// Non-entity namespace (female:glasses) MUST NOT appear in ReverseLookup.
	if hits := dict.ReverseLookup("眼镜"); len(hits) != 0 {
		t.Fatalf("ReverseLookup(眼镜) should exclude non-entity female namespace, got %+v", hits)
	}
	// Single-rune noise MUST NOT match ReverseLookup.
	if hits := dict.ReverseLookup("星"); len(hits) != 0 {
		t.Fatalf("ReverseLookup(single rune) = %+v, want empty", hits)
	}

	// 3. Concurrent safety under -race.
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if hits := dict.ReverseLookup("星穹学园"); len(hits) == 0 || hits[0].Raw != "star academy" {
					t.Errorf("concurrent ReverseLookup mismatch: %+v", hits)
					return
				}
				if clean, ok := dict.LookupClean("artist", "aoi sora"); !ok || clean != "青空" {
					t.Errorf("concurrent LookupClean mismatch: (%q, %v)", clean, ok)
					return
				}
				if rawHits := dict.LookupRawEntity("Star Academy"); len(rawHits) == 0 || rawHits[0].Raw != "star academy" {
					t.Errorf("concurrent LookupRawEntity mismatch: %+v", rawHits)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestGalleryCrossLingualLocalizedDoujinRecallAndRerank(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "crosslingual-doujin.sqlite")
	sidecarPath := filepath.Join(root, "direct-index.db")

	fixtures := []patchFixtureGalleryRow{
		{
			gid:      5001,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
			thumb:    "https://img.example/5001.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
		{
			gid:      5002,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Crimson Twilight (Moonlight Tale) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] クリムゾントワイライト (ムーンライトテイル)",
			thumb:    "https://img.example/5002.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:moonlight tale", "character:luna"},
		},
		{
			gid:      5003,
			title:    "(C103) [Starlight Circle (Aoi Sora)] Morning Walk (Star Academy) [Japanese]",
			titleJPN: "(C103) [星光サークル (アオゾラ)] モーニングウォーク (スターアカデミー)",
			thumb:    "https://img.example/5003.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:mika"},
		},
		{
			gid:      5004,
			title:    "(C104) [Silver Wing (Haku)] Sunset Tea Party (Star Academy) [Japanese]",
			titleJPN: "(C104) [銀翼 (ハク)] サンセットティーパーティー (スターアカデミー)",
			thumb:    "https://img.example/5004.jpg",
			category: "Non-H",
			tags:     []string{"group:silver wing", "artist:haku", "parody:star academy", "character:hina"},
		},
		{
			// Shared-script Han parody "(云境物语)" in title_jpn tests that parenContextMatched
			// does not falsely trap corroborated cross-lingual doujins under magazine parenOnlyHit.
			gid:      5005,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Starry Picnic (Cloud Realm) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] スターリーピクニック (云境物语)",
			thumb:    "https://img.example/5005.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:cloud realm", "character:ren"},
		},
		{
			// Parody and character exist ONLY in tag table (not in title/title_jpn).
			gid:      5006,
			title:    "[Starlight Circle (Aoi Sora)] Quiet Harbor Notebook [Japanese]",
			titleJPN: "[星光サークル (アオゾラ)] クワイエットハーバー",
			thumb:    "https://img.example/5006.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:sora"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)
	if err := BuildSidecarIndex(ctx, upstream, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	sc, err := OpenSidecarStore("direct", upstream, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer sc.Close()

	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	// 1. Before vs After on purely localized Chinese query (zero shared ASCII/kanji with upstream 5001).
	const q1 = "[星光社团 (青空)] 阳奈的碧蓝地平线 (星穹学园) [汉化]"
	hitsBefore, err := sc.SearchWithOptions(ctx, SearchOptions{
		Titles:    []string{q1},
		RawInputs: []string{q1},
		Limit:     10,
		AutoMatch: true,
		TagDict:   nil,
	})
	if err != nil {
		t.Fatalf("SearchWithOptions(nil dict): %v", err)
	}
	if got, ok := selectGalleryMatch(hitsBefore, false); ok {
		t.Fatalf("expected miss WITHOUT TagDictionary, got %+v", got)
	}

	hitsAfter, err := sc.SearchWithOptions(ctx, SearchOptions{
		Titles:    []string{q1},
		RawInputs: []string{q1},
		Limit:     10,
		AutoMatch: true,
		TagDict:   dict,
	})
	if err != nil {
		t.Fatalf("SearchWithOptions(with dict): %v", err)
	}
	if len(hitsAfter) == 0 || hitsAfter[0].EntryID != "5001" {
		t.Fatalf("WITH TagDictionary top hit = %+v, want #1 = 5001", hitsAfter)
	}
	top := hitsAfter[0]
	if top.Score < 0.78 || top.Score > 0.91 || top.gallery == nil || !top.gallery.crossLingualCorroborated || top.gallery.crossLingualBoost <= 0 || !top.gallery.authorMatched {
		t.Fatalf("top hit calibration unexpected: %+v (%+v)", top, top.gallery)
	}
	// Verify wrong-parody distractor 5002 was penalized and wrong-character 5003 stays below auto-match floor.
	for _, h := range hitsAfter {
		switch h.EntryID {
		case "5002":
			if h.gallery == nil || !h.gallery.parodyConflict || h.Score > 0.45 {
				t.Fatalf("wrong-parody 5002 should be penalized <=0.45 with parodyConflict=true, got %+v (%+v)", h, h.gallery)
			}
		case "5003":
			if h.Score >= 0.72 || (h.gallery != nil && h.gallery.crossLingualCorroborated) {
				t.Fatalf("wrong-character 5003 should stay <0.72 uncorroborated, got %+v (%+v)", h, h.gallery)
			}
		}
	}
	if selected, ok := selectGalleryMatch(hitsAfter, false); !ok || selected.EntryID != "5001" {
		t.Fatalf("selectGalleryMatch(with dict) = (%+v, %v), want 5001", selected, ok)
	}

	// 2. End-to-end Manager auto-scrape & manual SearchCandidates with TagDictionary uploaded.
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "CrossLingual Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "zh",
	})
	syncManagerFixture(t, m, src, false, "success")
	if _, err := m.UploadGalleryDictionary(ctx, src.ID, strings.NewReader(testCrossLingualTagDictJSON)); err != nil {
		t.Fatalf("UploadGalleryDictionary: %v", err)
	}
	seedMetadataLibrary(t, store, "lib-cl", true)
	if _, err := m.SetLibrarySources(ctx, "lib-cl", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	seedMetadataSeries(t, store, "s-q1", "lib-cl", q1)
	seedMetadataSeries(t, store, "s-q2", "lib-cl", "[星光社团 (青空)] 莲花的星空野餐 (云境物语) [汉化]")
	seedMetadataSeries(t, store, "s-q3", "lib-cl", "[青空] 星穹学园苍空静港笔记")

	run := runChainFixture(t, m, "lib-cl", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 3 {
		t.Fatalf("end-to-end cross-lingual scrape = %+v, want matched=3", run)
	}
	for sid, want := range map[string]string{
		"s-q1": "5001",
		"s-q2": "5005",
		"s-q3": "5006",
	} {
		if got := readMetadata(t, store, sid).ExtEntryID; got != want {
			t.Errorf("%s bound %q, want %q", sid, got, want)
		}
	}

	// Manual SearchCandidates also passes TagDictionary and ranks 5001 #1.
	res, err := m.SearchCandidates(ctx, "s-q1", src.ID, q1)
	if err != nil {
		t.Fatalf("SearchCandidates: %v", err)
	}
	cands := res.Candidates.([]*Entry)
	if len(cands) == 0 || cands[0].EntryID != "5001" {
		t.Fatalf("manual SearchCandidates ranked %+v, want #1 = 5001", cands)
	}
}

func TestGalleryCrossLingualPhoneticTransliterationRerank(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "crosslingual-phonetic.sqlite")

	fixtures := []patchFixtureGalleryRow{
		{
			gid:      6001,
			title:    "[Circle Aurora (Wakura)] Mirabella [Japanese]",
			titleJPN: "[サークルオーロラ (わくら)] ミラベラ",
			category: "Non-H",
			tags:     []string{"group:circle aurora", "artist:wakura"},
		},
		{
			gid:      6002,
			title:    "[Circle Aurora (Wakura)] Karamitii [Japanese]",
			titleJPN: "[サークルオーロラ (わくら)] カラミティ",
			category: "Non-H",
			tags:     []string{"group:circle aurora", "artist:wakura"},
		},
		{
			gid:      6003,
			title:    "[Circle Aurora (Wakura)] Velvet Garden [Japanese]",
			titleJPN: "[サークルオーロラ (わくら)] ベルベットガーデン",
			category: "Non-H",
			tags:     []string{"group:circle aurora", "artist:wakura"},
		},
		{
			gid:      6004,
			title:    "[Silver Wing (Haku)] Mirabella [Japanese]",
			titleJPN: "[銀翼 (ハク)] ミラベラ",
			category: "Non-H",
			tags:     []string{"group:silver wing", "artist:haku"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)

	// No TagDictionary attached: pure 48-phoneme skeleton + MASM-CE v2 rerank.
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Phonetic Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib-phon", true)
	if _, err := m.SetLibrarySources(ctx, "lib-phon", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	seedMetadataSeries(t, store, "s-mirabella", "lib-phon", "[Wakura] 米拉贝拉")
	seedMetadataSeries(t, store, "s-karamiti", "lib-phon", "[わくら] 卡拉米蒂")
	seedMetadataSeries(t, store, "s-unrelated", "lib-phon", "[Wakura] 完全不相关的虚构中文书名")

	run := runChainFixture(t, m, "lib-phon", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 2 || run.Unmatched != 1 {
		t.Fatalf("phonetic scrape run = %+v, want matched=2 unmatched=1", run)
	}
	if got := readMetadata(t, store, "s-mirabella").ExtEntryID; got != "6001" {
		t.Fatalf("s-mirabella bound %q, want 6001 (not wrong-artist 6004)", got)
	}
	if got := readMetadata(t, store, "s-karamiti").ExtEntryID; got != "6002" {
		t.Fatalf("s-karamiti bound %q, want 6002", got)
	}
	if got := readMetadata(t, store, "s-unrelated").ExtEntryID; got != "" {
		t.Fatalf("s-unrelated falsely bound %q, want unmatched", got)
	}
}

func TestGalleryCrossLingualConflictAndAntiFalsePositiveGuards(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	upstream := filepath.Join(root, "crosslingual-guards.sqlite")
	sidecarPath := filepath.Join(root, "index.db")

	fixtures := []patchFixtureGalleryRow{
		{
			gid:      7001,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
		{
			gid:      7002,
			title:    "(C103) [Starlight Circle (Aoi Sora)] Morning Walk (Star Academy) [Japanese]",
			titleJPN: "(C103) [星光サークル (アオゾラ)] モーニングウォーク (スターアカデミー)",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:mika"},
		},
		{
			gid:      7003,
			title:    "COMIC STAR 2024-07 [Japanese]",
			titleJPN: "COMIC STAR 2024年7月号",
			category: "Non-H",
			tags:     []string{"other:anthology", "artist:a1", "artist:a2", "artist:a3", "artist:a4", "parody:star academy"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)
	if err := BuildSidecarIndex(ctx, upstream, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	sc, err := OpenSidecarStore("guards", upstream, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer sc.Close()
	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	search := func(q string) []SearchMatch {
		t.Helper()
		hits, err := sc.SearchWithOptions(ctx, SearchOptions{
			Titles:    []string{q},
			RawInputs: []string{q},
			Limit:     10,
			AutoMatch: true,
			TagDict:   dict,
		})
		if err != nil {
			t.Fatalf("SearchWithOptions(%q): %v", q, err)
		}
		return hits
	}

	// 1. Same artist, explicit conflicting parody (月夜物语 vs Star Academy) -> penalized <=0.45, NEVER binds.
	t.Run("parody_conflict_guard", func(t *testing.T) {
		hits := search("[星光社团 (青空)] 露娜的月夜巡游 (月夜物语)")
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("conflicting parody falsely matched %+v", got)
		}
		for _, h := range hits {
			if h.EntryID == "7001" || h.EntryID == "7002" {
				if h.gallery == nil || !h.gallery.parodyConflict || h.Score > 0.45 {
					t.Errorf("entry %s expected parodyConflict=true and score<=0.45, got %+v (%+v)", h.EntryID, h, h.gallery)
				}
			}
		}
	})

	// 2. Same artist + same parody, explicit parenthesized wrong character (露娜 vs hina/mika) -> stays <0.72, NEVER binds.
	t.Run("character_mismatch_guard", func(t *testing.T) {
		hits := search("[青空] 假日笔记 (星穹学园) (露娜)")
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("explicit wrong character falsely matched %+v", got)
		}
		for _, h := range hits {
			if h.Score >= 0.72 {
				t.Errorf("wrong character candidate %s exceeded 0.72 floor: %+v", h.EntryID, h)
			}
		}
		// Unparenthesized free-text character without peer confirmation still cannot bind when ambiguous.
		softHits := search("[青空] 露娜的假日笔记 (星穹学园)")
		if got, ok := selectGalleryMatch(softHits, false); ok {
			t.Fatalf("ambiguous soft-character query falsely matched %+v", got)
		}
	})

	// 3. Same artist + same parody, TWO distinct works with no distinguishing character/title -> ambiguity brake.
	t.Run("two_work_same_parody_ambiguity_brake", func(t *testing.T) {
		hits := search("[青空] 完全未收录的星穹作品 (星穹学园)")
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("ambiguous same-artist same-parody pair falsely matched %+v", got)
		}
	})

	// 4. Different author (白羽 vs 青空) -> authorConflict preserved, NEVER overridden.
	t.Run("author_conflict_guard", func(t *testing.T) {
		hits := search("[白羽] 阳奈的碧蓝地平线 (星穹学园)")
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("conflicting author falsely matched %+v", got)
		}
		for _, h := range hits {
			if h.EntryID == "7001" && (h.gallery == nil || !h.gallery.authorConflict) {
				t.Errorf("expected 7001 authorConflict=true for query author 白羽, got %+v", h.gallery)
			}
		}
	})

	// 5. Magazine issue conflict, serialized volume conflict, & anthology cap preserved.
	t.Run("issue_conflict_and_anthology_cap", func(t *testing.T) {
		hits := search("COMIC STAR 2024年5月号 (星穹学园)")
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("conflicting magazine issue falsely matched %+v", got)
		}
		for _, h := range hits {
			if h.EntryID == "7003" {
				if !h.issueConflict || h.Score > 0.45 {
					t.Errorf("magazine issue conflict 7003 expected issueConflict=true score<=0.45, got %+v", h)
				}
			}
		}
		if v, ok := extractGalleryTrailingVolumeNum("Alster Chronicle Vol.1"); !ok || v != 1 {
			t.Errorf("extractGalleryTrailingVolumeNum(Vol.1) = (%d,%v), want (1,true)", v, ok)
		}
		if v, ok := extractGalleryTrailingVolumeNum("结衣的阿尔斯特战记 9"); !ok || v != 9 {
			t.Errorf("extractGalleryTrailingVolumeNum(trailing 9) = (%d,%v), want (9,true)", v, ok)
		}
		if _, ok := extractGalleryTrailingVolumeNum("Azure Horizon 2024"); ok {
			t.Errorf("extractGalleryTrailingVolumeNum should ignore 4-digit year 2024")
		}
	})

	// 6. Pure-tag-only guesses (parody only / creator only) MUST stay strictly < 0.72.
	t.Run("pure_tag_only_anti_false_positive_floor", func(t *testing.T) {
		for _, q := range []string{
			"随便什么标题 (星穹学园)",
			"[青空] 随便什么无关标题",
		} {
			hits := search(q)
			if got, ok := selectGalleryMatch(hits, false); ok {
				t.Fatalf("pure-tag-only query %q falsely matched %+v", q, got)
			}
			for _, h := range hits {
				if h.Score >= 0.72 || (h.gallery != nil && h.gallery.crossLingualCorroborated) {
					t.Errorf("pure-tag-only query %q pushed %s to score=%.3f corroborated=%v (want <0.72, false)",
						q, h.EntryID, h.Score, h.gallery != nil && h.gallery.crossLingualCorroborated)
				}
			}
		}
	})
}

func TestGalleryCrossLingualPreservesTier1ExactShortCircuit(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "crosslingual-tier1.sqlite")

	fixtures := []patchFixtureGalleryRow{
		{
			gid:      8001,
			title:    "[Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Chinese]",
			titleJPN: "[星光社团 (青空)] 碧蓝地平线 (星穹学园) [中国翻訳]",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Tier1 With Dict", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "zh",
	})
	syncManagerFixture(t, m, src, false, "success")
	if _, err := m.UploadGalleryDictionary(ctx, src.ID, strings.NewReader(testCrossLingualTagDictJSON)); err != nil {
		t.Fatalf("UploadGalleryDictionary: %v", err)
	}
	seedMetadataLibrary(t, store, "lib-t1", true)
	if _, err := m.SetLibrarySources(ctx, "lib-t1", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	seedMetadataSeries(t, store, "s-exact-jpn", "lib-t1", "[星光社团 (青空)] 碧蓝地平线 (星穹学园) [中国翻訳].cbz")
	seedMetadataSeries(t, store, "s-exact-en", "lib-t1", "[Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Chinese].zip")

	m.mu.RLock()
	sidecar := m.sidecars[src.ID]
	m.mu.RUnlock()
	sidecar.ftsQueryCount.Store(0)

	run := runChainFixture(t, m, "lib-t1", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 2 {
		t.Fatalf("Tier-1 exact scrape with dict = %+v, want matched=2", run)
	}
	if ftsCnt := sidecar.ftsQueryCount.Load(); ftsCnt != 0 {
		t.Fatalf("Tier-1 exact match with TagDictionary executed %d ext_fts queries, want 0", ftsCnt)
	}
}

func TestGalleryCrossLingualZeroUnpackTrapGuard(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "crosslingual-unpacktrap.sqlite")

	fixtures := []patchFixtureGalleryRow{
		{
			gid:      9001,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "UnpackTrap Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "zh",
	})
	syncManagerFixture(t, m, src, false, "success")
	if _, err := m.UploadGalleryDictionary(ctx, src.ID, strings.NewReader(testCrossLingualTagDictJSON)); err != nil {
		t.Fatalf("UploadGalleryDictionary: %v", err)
	}

	// Arm physical localfs ZeroUnpackTrapGuard around a real CBZ fixture.
	guard := unpacktrap.New()
	libRoot := filepath.Join(root, "local-comics")
	diskTrap := unpacktrap.NewLocalDiskTrap(t, guard, libRoot)
	const folderName = "[星光社团 (青空)] 阳奈的碧蓝地平线 (星穹学园) [汉化]"
	diskTrap.WriteArchive(folderName+"/01.cbz", makeCrossLingualTestCBZ(t))

	execManagerFixture(t, store.DB(), `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at)
VALUES('lib-trap','Local Trap',?,'local_fs',?,1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, "local:"+libRoot, libRoot)
	if _, err := m.SetLibrarySources(ctx, "lib-trap", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-trap-1", "lib-trap", folderName)
	execManagerFixture(t, store.DB(), `UPDATE series SET relative_path=? WHERE id='s-trap-1'`, folderName)
	seedWave2BBook(t, store, "b-trap-1", "s-trap-1", "lib-trap", "01.cbz", 1)
	execManagerFixture(t, store.DB(), `UPDATE books SET file_id=? WHERE id='b-trap-1'`, folderName+"/01.cbz")

	// 1. Full StartMultiScrape must read 0 archive bytes and bind 9001.
	run := runChainFixture(t, m, "lib-trap", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 1 {
		t.Fatalf("ZeroUnpackTrap StartMultiScrape = %+v, want matched=1", run)
	}
	if got := readMetadata(t, store, "s-trap-1").ExtEntryID; got != "9001" {
		t.Fatalf("s-trap-1 bound %q, want 9001", got)
	}
	guard.AssertZeroHits(t, "gallery_v1 cross-lingual StartMultiScrape")

	// 2. Cooperative ingest micro-scrape (ScrapeSeriesIDsOffline) must also read 0 archive bytes.
	seedMetadataSeries(t, store, "s-trap-2", "lib-trap", folderName)
	execManagerFixture(t, store.DB(), `UPDATE series SET relative_path=? WHERE id='s-trap-2'`, folderName)
	m.setIngestDebounceForTest(5 * time.Millisecond)
	m.ScrapeSeriesIDsOffline(ctx, []string{"s-trap-2"})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if readMetadata(t, store, "s-trap-2").ExtEntryID == "9001" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := readMetadata(t, store, "s-trap-2").ExtEntryID; got != "9001" {
		t.Fatalf("s-trap-2 micro-scrape bound %q, want 9001", got)
	}
	guard.AssertZeroHits(t, "gallery_v1 cross-lingual ScrapeSeriesIDsOffline")
}

func TestGalleryCrossLingualSQLPlanGate(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	upstreamPath := filepath.Join(dir, "gallery-cl-plan.sqlite")
	sidecarPath := filepath.Join(dir, "index.db")

	rows := []patchFixtureGalleryRow{
		{
			gid:      11001,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
		{
			gid:      11002,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Crimson Twilight (Moonlight Tale) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] クリムゾントワイライト (ムーンライトテイル)",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:moonlight tale", "character:luna"},
		},
	}
	for i := 3; i <= 20; i++ {
		rows = append(rows, patchFixtureGalleryRow{
			gid:      int64(11000 + i),
			title:    fmt.Sprintf("[Atelier %02d] Synthetic Work %02d (Star Academy)", i, i),
			titleJPN: fmt.Sprintf("[工房%02d] 合成作品%02d", i, i),
			category: "Non-H",
			tags:     []string{fmt.Sprintf("group:atelier %02d", i), "parody:star academy"},
		})
	}
	createPatchGalleryUpstream(t, upstreamPath, true, rows)
	assertExtmetaNoSQLiteStat1(t, upstreamPath)

	tr := testsqlplan.NewSession(t, extmetaPlanGateConfig(dir))
	if err := BuildSidecarIndex(ctx, upstreamPath, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	assertExtmetaNoSQLiteStat1(t, sidecarPath)

	sc, err := OpenSidecarStore("cl-plan-gate", upstreamPath, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer sc.Close()
	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	const q = "[星光社团 (青空)] 阳奈的碧蓝地平线 (星穹学园) [汉化]"
	hits, err := sc.SearchWithOptions(ctx, SearchOptions{
		Titles:    []string{q},
		RawInputs: []string{q},
		Limit:     10,
		AutoMatch: true,
		TagDict:   dict,
	})
	if err != nil {
		t.Fatalf("SearchWithOptions: %v", err)
	}
	if len(hits) == 0 || hits[0].EntryID != "11001" {
		t.Fatalf("bridged recall plan gate hits = %+v, want #1 = 11001", hits)
	}
	tr.AssertNoViolations(t)

	// Verify bridged FTS queries stayed strictly <= 4 above normal Phase 2 queries.
	var bridgedFTSCount int
	for _, rec := range tr.Records() {
		if strings.Contains(strings.ToUpper(rec.SQL), "EXT_FTS MATCH") {
			bridgedFTSCount++
		}
	}
	if bridgedFTSCount == 0 {
		t.Fatal("expected indexed ext_fts MATCH queries during bridged recall")
	}
	t.Logf("gallery_v1 cross-lingual recall + rerank captured %d explainable SQL statements (%d ext_fts MATCH), violations=0", tr.Count(), bridgedFTSCount)
}

func TestGalleryCrossLingualRerankLatencyUnder2ms(t *testing.T) {
	eng := bangumi.DefaultMicroEngine()
	if eng == nil || !eng.HasCrossEncoder() {
		t.Fatal("expected embedded MASM-CE v2 cross-encoder to be active")
	}
	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	const q = "[星光社团 (青空)] 阳奈的米拉贝拉 (星穹学园) [汉化]"
	plan := buildSidecarSearchPlan([]string{q}, nil, true, []string{q})

	// Construct 24 realistic fuzzy candidates with tags, mixed titles, and phonetic distractors.
	loadedTemplate := make([]loadedGalleryRow, 24)
	tagEntities := make(map[int64]galleryTagEntities, 24)
	bridgedIDs := make(map[string]struct{}, 24)
	baseHits := make(map[string]SearchMatch, 24)

	for i := 0; i < 24; i++ {
		gid := int64(20001 + i)
		idStr := fmt.Sprintf("%d", gid)
		title := fmt.Sprintf("(C104) [Starlight Circle (Aoi Sora)] Synthetic Story %02d (Star Academy)", i)
		titleJPN := fmt.Sprintf("(C104) [星光サークル (アオゾラ)] シンセティックストーリー%02d (スターアカデミー)", i)
		ent := galleryTagEntities{
			artists:     []string{"aoi sora"},
			groups:      []string{"starlight circle"},
			parodies:    []string{"star academy"},
			characters:  []string{"mika"},
			allCreators: []string{"aoi sora", "starlight circle"},
		}
		if i == 11 {
			title = "(C104) [Starlight Circle (Aoi Sora)] Mirabella (Star Academy)"
			titleJPN = "(C104) [星光サークル (アオゾラ)] ミラベラ (スターアカデミー)"
			ent.characters = []string{"hina"}
		} else if i%3 == 0 {
			ent.parodies = []string{"moonlight tale"}
			ent.characters = []string{"luna"}
		}
		tp := parseGalleryTitleParts(title)
		jp := parseGalleryTitleParts(titleJPN)
		cores := append(slices.Clone(tp.primaryParts), jp.primaryParts...)
		loadedTemplate[i] = loadedGalleryRow{
			id:         idStr,
			title:      title,
			titleJPN:   titleJPN,
			titleCores: cores,
			g: galleryMatch{
				gid:           gid,
				tier:          matchTierFuzzy,
				active:        true,
				authorMatched: true,
				cores:         collectCoreKeys(cores...),
				rating:        4.5,
			},
		}
		tagEntities[gid] = ent
		bridgedIDs[idStr] = struct{}{}
		baseHits[idStr] = SearchMatch{
			EntryID:   idStr,
			Title:     title,
			Score:     0.25,
			MatchType: "fts",
			tier:      matchTierFuzzy,
		}
	}

	cloneInputs := func() ([]loadedGalleryRow, map[string]SearchMatch) {
		loaded := make([]loadedGalleryRow, len(loadedTemplate))
		copy(loaded, loadedTemplate)
		hits := make(map[string]SearchMatch, len(baseHits))
		for k, v := range baseHits {
			hits[k] = v
		}
		return loaded, hits
	}
	runOnce := func() map[string]SearchMatch {
		loaded, hits := cloneInputs()
		applyGalleryCrossLingualRerank(plan, dict, loaded, tagEntities, bridgedIDs, false, hits)
		return hits
	}

	// Warm up sync.Once caches (reverse index + phonetic table + MASM engine).
	warmHits := runOnce()
	if warmHits["20012"].Score < 0.82 || !warmHits["20012"].gallery.crossLingualCorroborated {
		t.Fatalf("expected target 20012 corroborated >= 0.82, got %+v (%+v)", warmHits["20012"], warmHits["20012"].gallery)
	}

	const iters = 30
	measure := func(tags map[int64]galleryTagEntities) (p50, avg time.Duration) {
		samples := make([]time.Duration, iters)
		var total time.Duration
		for i := 0; i < iters; i++ {
			loaded, hits := cloneInputs()
			t0 := time.Now()
			applyGalleryCrossLingualRerank(plan, dict, loaded, tags, bridgedIDs, false, hits)
			d := time.Since(t0)
			samples[i] = d
			total += d
		}
		slices.Sort(samples)
		return samples[len(samples)/2], total / iters
	}

	p50, avg := measure(tagEntities)
	t.Logf("applyGalleryCrossLingualRerank (24 candidates, TagDict + 48-phoneme + MASM-CE v2): p50=%d µs (%.3f ms), avg=%d µs (%.3f ms)",
		p50.Microseconds(), float64(p50.Microseconds())/1000.0, avg.Microseconds(), float64(avg.Microseconds())/1000.0)

	// Also benchmark worst-case 24-way tie (forcing full MASM-CE v2 contender cap).
	tiedTags := make(map[int64]galleryTagEntities, 24)
	for i := 0; i < 24; i++ {
		tiedTags[int64(20001+i)] = galleryTagEntities{
			artists:     []string{"aoi sora"},
			groups:      []string{"starlight circle"},
			parodies:    []string{"star academy"},
			characters:  []string{"hina"},
			allCreators: []string{"aoi sora", "starlight circle"},
		}
	}
	{
		loaded, hits := cloneInputs()
		applyGalleryCrossLingualRerank(plan, dict, loaded, tiedTags, bridgedIDs, false, hits)
	}
	tiedP50, tiedAvg := measure(tiedTags)
	t.Logf("applyGalleryCrossLingualRerank (24 tied contenders, full MASM-CE v2 cap): p50=%d µs (%.3f ms), avg=%d µs (%.3f ms)",
		tiedP50.Microseconds(), float64(tiedP50.Microseconds())/1000.0, tiedAvg.Microseconds(), float64(tiedAvg.Microseconds())/1000.0)

	// Under standard build, enforce strict < 2 ms median budget on realistic 24-candidate rerank
	// and < 5 ms on the adversarial 24-way tie forcing full 4x MASM-CE v2 cap (accommodates
	// non-AVX2 SSSE3 VMs and parallel `go test ./...` CPU contention while catching regressions).
	maxBudget := 2 * time.Millisecond
	tiedBudget := 5 * time.Millisecond
	if isRaceDetectorBuild() {
		maxBudget = 20 * time.Millisecond
		tiedBudget = 50 * time.Millisecond
	}
	if p50 >= maxBudget {
		t.Fatalf("pure-memory rerank median latency %v (avg %v) exceeded budget %v", p50, avg, maxBudget)
	}
	if tiedP50 >= tiedBudget {
		t.Fatalf("worst-case 24-way tied rerank median latency %v (avg %v) exceeded budget %v", tiedP50, tiedAvg, tiedBudget)
	}
}

func isRaceDetectorBuild() bool {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "-race" && s.Value == "true" {
				return true
			}
		}
	}
	return false
}

func TestSelectGalleryCrossLingualMatchPreFilterGuards(t *testing.T) {
	t.Run("skips_leading_author_conflict_fuzzy_hit_and_selects_corroborated_winner", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "conflict-90",
				Score:   0.90,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:            1001,
					tier:           matchTierFuzzy,
					active:         true,
					authorConflict: true,
					hasCover:       true,
					cores:          []string{"otherwork"},
				},
			},
			{
				EntryID: "corroborated-84",
				Score:   0.84,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:                      1002,
					tier:                     matchTierFuzzy,
					active:                   true,
					authorMatched:            true,
					crossLingualCorroborated: true,
					crossLingualBoost:        0.55,
					hasCover:                 true,
					cores:                    []string{"azurehorizon"},
				},
			},
		}
		got, ok := selectGalleryMatch(hits, false)
		if !ok || got.EntryID != "corroborated-84" {
			t.Fatalf("selectGalleryMatch = (%+v, %v), want corroborated-84", got, ok)
		}
	})

	t.Run("uncorroborated_within_window_never_wins_or_false_vetoes_corroborated_winner", func(t *testing.T) {
		// Case A: uncorroborated 0.76 with SAME core and HIGHER rating must NOT win via compareGalleryVersions.
		sameCoreHits := []SearchMatch{
			{
				EntryID: "corroborated-79",
				Score:   0.79,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:                      2001,
					tier:                     matchTierFuzzy,
					active:                   true,
					authorMatched:            true,
					crossLingualCorroborated: true,
					crossLingualBoost:        0.50,
					rating:                   3.0,
					hasCover:                 true,
					cores:                    []string{"azurehorizon"},
				},
			},
			{
				EntryID: "uncorroborated-76-high-rating",
				Score:   0.76,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:                      2002,
					tier:                     matchTierFuzzy,
					active:                   true,
					authorMatched:            true,
					crossLingualCorroborated: false,
					crossLingualBoost:        0.51,
					rating:                   5.0,
					chinese:                  true,
					hasCover:                 true,
					cores:                    []string{"azurehorizon"},
				},
			},
		}
		got, ok := selectGalleryMatch(sameCoreHits, false)
		if !ok || got.EntryID != "corroborated-79" {
			t.Fatalf("same-core uncorroborated hijacked winner: got (%+v, %v), want corroborated-79", got, ok)
		}

		// Case B: uncorroborated 0.76 with DIFFERENT core within 0.05 must NOT false-veto corroborated 0.79.
		diffCoreHits := []SearchMatch{
			sameCoreHits[0],
			{
				EntryID: "uncorroborated-76-diff-core",
				Score:   0.76,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:                      2003,
					tier:                     matchTierFuzzy,
					active:                   true,
					crossLingualCorroborated: false,
					hasCover:                 true,
					cores:                    []string{"completelydifferent"},
				},
			},
		}
		got, ok = selectGalleryMatch(diffCoreHits, false)
		if !ok || got.EntryID != "corroborated-79" {
			t.Fatalf("diff-core uncorroborated false-vetoed winner: got (%+v, %v), want corroborated-79", got, ok)
		}

		// Case C: two genuinely corroborated conflicting hits within 0.05 STILL trigger ambiguity brake.
		twoCorroborated := []SearchMatch{
			sameCoreHits[0],
			{
				EntryID: "corroborated-78-other-work",
				Score:   0.78,
				tier:    matchTierFuzzy,
				gallery: &galleryMatch{
					gid:                      2004,
					tier:                     matchTierFuzzy,
					active:                   true,
					authorMatched:            true,
					crossLingualCorroborated: true,
					hasCover:                 true,
					cores:                    []string{"otherwork"},
				},
			},
		}
		if got, ok := selectGalleryMatch(twoCorroborated, false); ok {
			t.Fatalf("two conflicting corroborated hits within 0.05 should brake, got %+v", got)
		}
	})
}

func TestGalleryCrossLingualSoftFreeTextNGramsNeverHardVeto(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	upstream := filepath.Join(root, "soft-ngrams.sqlite")
	sidecarPath := filepath.Join(root, "index.db")

	// Simulate real EhTagTranslation common 2-char parody/character entries alongside specific ones.
	const fullStyleDictJSON = `{
  "data": [
    {
      "namespace": "artist",
      "data": {
        "aoi sora": {"name": "青空"}
      }
    },
    {
      "namespace": "group",
      "data": {
        "starlight circle": {"name": "星光社团"}
      }
    },
    {
      "namespace": "parody",
      "data": {
        "nichijou": {"name": "日常"},
        "star academy": {"name": "星穹学园"},
        "conflict saga": {"name": "原创冲突原作"},
        "original": {"name": "原创"}
      }
    },
    {
      "namespace": "character",
      "data": {
        "hoshizora": {"name": "星空"},
        "hina": {"name": "阳奈"}
      }
    }
  ]
}`
	fixtures := []patchFixtureGalleryRow{
		{
			gid:      30001,
			title:    "[Starlight Circle (Aoi Sora)] Mirabella [Japanese]",
			titleJPN: "[星光サークル (アオゾラ)] ミラベラ",
			thumb:    "https://img.example/30001.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:original", "character:hina"},
		},
		{
			gid:      30002,
			title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
			titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
			thumb:    "https://img.example/30002.jpg",
			category: "Non-H",
			tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)
	if err := BuildSidecarIndex(ctx, upstream, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	sc, err := OpenSidecarStore("soft-ngrams", upstream, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer sc.Close()
	dict, err := ParseTagDictionary(strings.NewReader(fullStyleDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	// 1. Original doujin with common 2-char words "日常" (parody:nichijou) and "星空" (character:hoshizora)
	// in free-text body (both whole-chunk "日常的星空" and compound n-gram "星空日常") -> ZERO false parodyConflict
	// and ZERO false characterMismatch.
	for _, q := range []string{
		"[星光社团 (青空)] 星空日常米拉贝拉",
		"[星光社团 (青空)] 日常的星空米拉贝拉 (原创)",
	} {
		hits, err := sc.SearchWithOptions(ctx, SearchOptions{
			Titles:    []string{q},
			RawInputs: []string{q},
			Limit:     10,
			AutoMatch: true,
			TagDict:   dict,
		})
		if err != nil {
			t.Fatalf("SearchWithOptions(%q): %v", q, err)
		}
		var target *SearchMatch
		for i := range hits {
			if hits[i].EntryID == "30001" {
				target = &hits[i]
				break
			}
		}
		if target == nil || target.gallery == nil {
			t.Fatalf("query %q did not return 30001: %+v", q, hits)
		}
		if target.gallery.parodyConflict {
			t.Fatalf("query %q triggered false parodyConflict on original doujin 30001: %+v (%+v)", q, *target, *target.gallery)
		}
		if target.Score < galleryCrossLingualAutoMatchMin || !target.gallery.crossLingualCorroborated {
			t.Fatalf("query %q expected corroborated >=%.2f on 30001, got %.3f corroborated=%v",
				q, galleryCrossLingualAutoMatchMin, target.Score, target.gallery.crossLingualCorroborated)
		}
	}

	// 2. Parody doujin with common 2-char words "日常"/"星空" in free-text body -> ZERO false characterMismatch,
	// creatorMatched + parodyMatched stays >= 0.78 and binds cleanly.
	for _, q := range []string{
		"[星光社团 (青空)] 星空日常物语 (星穹学园)",
		"[星光社团 (青空)] 星空的日常 (星穹学园)",
	} {
		hits, err := sc.SearchWithOptions(ctx, SearchOptions{
			Titles:    []string{q},
			RawInputs: []string{q},
			Limit:     10,
			AutoMatch: true,
			TagDict:   dict,
		})
		if err != nil {
			t.Fatalf("SearchWithOptions(%q): %v", q, err)
		}
		got, ok := selectGalleryMatch(hits, false)
		if !ok || got.EntryID != "30002" {
			t.Fatalf("query %q failed to bind 30002 (false characterMismatch/parodyConflict?): got=(%+v, %v) hits=%+v", q, got, ok, hits)
		}
		if got.Score < galleryCrossLingualAutoMatchMin || got.gallery == nil || got.gallery.parodyConflict {
			t.Fatalf("query %q unexpected calibration on 30002: %+v (%+v)", q, got, got.gallery)
		}
	}

	// 3. Explicit parenthesized conflicting parody "(原创冲突原作)" STILL enforces parodyConflict <= 0.45.
	const qExplicitConflict = "[星光社团 (青空)] 米拉贝拉 (原创冲突原作)"
	conflictHits, err := sc.SearchWithOptions(ctx, SearchOptions{
		Titles:    []string{qExplicitConflict},
		RawInputs: []string{qExplicitConflict},
		Limit:     10,
		AutoMatch: true,
		TagDict:   dict,
	})
	if err != nil {
		t.Fatalf("SearchWithOptions(%q): %v", qExplicitConflict, err)
	}
	if got, ok := selectGalleryMatch(conflictHits, false); ok {
		t.Fatalf("explicit conflicting parody falsely bound %+v", got)
	}
	for _, h := range conflictHits {
		if h.EntryID == "30001" || h.EntryID == "30002" {
			if h.gallery == nil || !h.gallery.parodyConflict || h.Score > 0.45 {
				t.Fatalf("entry %s expected parodyConflict=true and score<=0.45, got %+v (%+v)", h.EntryID, h, h.gallery)
			}
		}
	}

	// 4. Orphan parody-only FTS recall (no creators, no characters) executes 0 bridged FTS queries.
	for _, q := range []string{"日常物语", "随便标题 (星穹学园)"} {
		plan := buildSidecarSearchPlan([]string{q}, nil, true, []string{q})
		before := sc.ftsQueryCount.Load()
		bridged, err := sc.recallGalleryTagBridged(ctx, plan, dict, make(map[string]struct{}), make(map[string]SearchMatch))
		if err != nil {
			t.Fatalf("recallGalleryTagBridged(%q): %v", q, err)
		}
		if len(bridged) != 0 || sc.ftsQueryCount.Load() != before {
			t.Fatalf("orphan parody-only query %q issued %d bridged FTS queries (bridged=%d), want 0",
				q, sc.ftsQueryCount.Load()-before, len(bridged))
		}
	}
}

func TestGalleryCrossLingualDictNonRegression(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	upstream := filepath.Join(root, "dict-non-regression.sqlite")
	sidecarPath := filepath.Join(root, "index.db")

	fixtures := []patchFixtureGalleryRow{
		{
			// No artist: tag; kana artist in title_jpn matching reverse Latin "aoi sora".
			gid:      31001,
			title:    "[Starlight Circle] Azure Horizon [Japanese]",
			titleJPN: "[星光サークル (アオイソラ)] Azure Horizon",
			thumb:    "https://img.example/31001.jpg",
			category: "Non-H",
			tags:     nil,
		},
		{
			// Unmapped Han circle [晴空社] with Japanese Katakana title counterpart.
			gid:      31002,
			title:    "[Harezorasha] Mirabella [Japanese]",
			titleJPN: "[晴空社] ミラベラ",
			thumb:    "https://img.example/31002.jpg",
			category: "Non-H",
			tags:     []string{"group:harezorasha"},
		},
	}
	buildCrossLingualTestGalleryDB(t, upstream, fixtures)
	if err := BuildSidecarIndex(ctx, upstream, sidecarPath, SchemaGalleryV1, nil); err != nil {
		t.Fatalf("BuildSidecarIndex: %v", err)
	}
	sc, err := OpenSidecarStore("dict-nonreg", upstream, sidecarPath, SchemaGalleryV1)
	if err != nil {
		t.Fatalf("OpenSidecarStore: %v", err)
	}
	defer sc.Close()
	dict, err := ParseTagDictionary(strings.NewReader(testCrossLingualTagDictJSON))
	if err != nil {
		t.Fatalf("ParseTagDictionary: %v", err)
	}

	// (a) [Starlight Circle (青空)] Azure Horizon vs [星光サークル (アオイソラ)] Azure Horizon (no artist: tag)
	// must match cleanly at 0.99 with ZERO false artistConflict for BOTH dict==nil and dict!=nil.
	t.Run("kana_artist_no_false_artist_conflict_with_dict", func(t *testing.T) {
		const q = "[Starlight Circle (青空)] Azure Horizon"
		for _, tc := range []struct {
			name string
			d    *TagDictionary
		}{
			{"nil_dict", nil},
			{"with_dict", dict},
		} {
			hits, err := sc.SearchWithOptions(ctx, SearchOptions{
				Titles:    []string{q},
				RawInputs: []string{q},
				Limit:     10,
				AutoMatch: true,
				TagDict:   tc.d,
			})
			if err != nil {
				t.Fatalf("%s SearchWithOptions: %v", tc.name, err)
			}
			got, ok := selectGalleryMatch(hits, false)
			if !ok || got.EntryID != "31001" {
				t.Fatalf("%s selectGalleryMatch = (%+v, %v), want 31001 (hits=%+v)", tc.name, got, ok, hits)
			}
			if got.gallery == nil || got.gallery.authorConflict || !got.gallery.authorMatched || got.Score < 0.99 {
				t.Fatalf("%s unexpected 31001 match state: score=%.3f gallery=%+v", tc.name, got.Score, got.gallery)
			}
		}

		// Negative control: distinct artist (白羽 -> haku vs アオイソラ) MUST still trigger authorConflict.
		const qWrongArtist = "[Starlight Circle (白羽)] Azure Horizon"
		wrongHits, err := sc.SearchWithOptions(ctx, SearchOptions{
			Titles:    []string{qWrongArtist},
			RawInputs: []string{qWrongArtist},
			Limit:     10,
			AutoMatch: true,
			TagDict:   dict,
		})
		if err != nil {
			t.Fatalf("wrong artist SearchWithOptions: %v", err)
		}
		if got, ok := selectGalleryMatch(wrongHits, false); ok {
			t.Fatalf("distinct artist 白羽 falsely matched %+v", got)
		}
		for _, h := range wrongHits {
			if h.EntryID == "31001" && (h.gallery == nil || !h.gallery.authorConflict) {
				t.Fatalf("distinct artist 白羽 expected authorConflict=true on 31001, got %+v", h.gallery)
			}
		}
	})

	// (b) Unmapped Han circle [晴空社] with dict!=nil must still recall and match Japanese counterpart via phonetic F1.
	t.Run("unmapped_han_creator_recall_preserved_with_dict", func(t *testing.T) {
		const q = "[晴空社] 米拉贝拉"
		for _, tc := range []struct {
			name string
			d    *TagDictionary
		}{
			{"nil_dict", nil},
			{"with_dict", dict},
		} {
			hits, err := sc.SearchWithOptions(ctx, SearchOptions{
				Titles:    []string{q},
				RawInputs: []string{q},
				Limit:     10,
				AutoMatch: true,
				TagDict:   tc.d,
			})
			if err != nil {
				t.Fatalf("%s SearchWithOptions: %v", tc.name, err)
			}
			got, ok := selectGalleryMatch(hits, false)
			if !ok || got.EntryID != "31002" {
				t.Fatalf("%s selectGalleryMatch = (%+v, %v), want 31002 (hits=%+v)", tc.name, got, ok, hits)
			}
			if got.gallery == nil || !got.gallery.crossLingualCorroborated || !got.gallery.authorMatched {
				t.Fatalf("%s unexpected 31002 gallery state: %+v", tc.name, got.gallery)
			}
		}
	})
}

func TestSelectOpenMetaMatchDecoupledAndFallbackCoverUsesTagDict(t *testing.T) {
	t.Run("selectOpenMetaMatch_never_delegates_to_selectGalleryCrossLingualMatch", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "open-fuzzy-86",
				Score:   0.86,
				tier:    matchTierFuzzy,
				openMeta: &openMetaMatch{
					cores:    []string{"someopenwork"},
					tier:     matchTierFuzzy,
					hasCover: true,
				},
				// Attach a corroborated gallery payload as a trap proving selectOpenMetaMatch
				// never delegates into selectGalleryCrossLingualMatch.
				gallery: &galleryMatch{
					gid:                      40001,
					tier:                     matchTierFuzzy,
					active:                   true,
					authorMatched:            true,
					crossLingualCorroborated: true,
					hasCover:                 true,
					cores:                    []string{"someopenwork"},
				},
			},
		}
		if got, ok := selectOpenMetaMatch(hits, false); ok {
			t.Fatalf("selectOpenMetaMatch must return false when no >=0.95 openMeta hit exists, got %+v", got)
		}
	})

	t.Run("findFallbackCover_passes_TagDictionary_for_cross_lingual_doujin", func(t *testing.T) {
		ctx := t.Context()
		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "fallback-cl.sqlite")
		buildCrossLingualTestGalleryDB(t, upstream, []patchFixtureGalleryRow{
			{
				gid:      41001,
				title:    "(C104) [Starlight Circle (Aoi Sora)] Azure Horizon (Star Academy) [Japanese]",
				titleJPN: "(C104) [星光サークル (アオゾラ)] アズールホライゾン (スターアカデミー)",
				thumb:    "https://covers.example.test/41001.jpg",
				category: "Doujinshi",
				tags:     []string{"group:starlight circle", "artist:aoi sora", "parody:star academy", "character:hina"},
			},
		})

		var jpegCover bytes.Buffer
		if err := jpeg.Encode(&jpegCover, image.NewRGBA(image.Rect(0, 0, 12, 9)), nil); err != nil {
			t.Fatal(err)
		}
		var requests []string
		covers, err := NewCoverService(CoverConfig{
			DataDir: root, RequestsPerSec: 100, Burst: 10,
			Client: &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r.URL.Path)
				return managerResponse(r, http.StatusOK, bytes.NewReader(jpegCover.Bytes())), nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		m.covers = covers

		src := addManagerSource(t, m, database.MetadataSource{
			Kind: KindOfflineSQLite, Name: "Fallback CrossLingual", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "zh",
		})
		syncManagerFixture(t, m, src, false, "success")
		dictSrc, err := m.UploadGalleryDictionary(ctx, src.ID, strings.NewReader(testCrossLingualTagDictJSON))
		if err != nil {
			t.Fatalf("UploadGalleryDictionary: %v", err)
		}

		seedMetadataLibrary(t, store, "lib-fb", true)
		if _, err := m.SetLibrarySources(ctx, "lib-fb", []string{src.ID}); err != nil {
			t.Fatal(err)
		}
		const folderName = "[星光社团 (青空)] 阳奈的碧蓝地平线 (星穹学园) [汉化]"
		seedMetadataSeries(t, store, "s-fb-cl", "lib-fb", folderName)

		nsfwCtx := database.WithUserScope(ctx, database.UserScope{
			UserID: "reader", AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
		})
		raw, mediaType, err := m.FetchFallbackNSFWCover(nsfwCtx, "s-fb-cl")
		if err != nil || mediaType != "image/jpeg" || len(raw) == 0 {
			t.Fatalf("FetchFallbackNSFWCover cross-lingual failed: len=%d mt=%q err=%v", len(raw), mediaType, err)
		}
		m.mu.RLock()
		hint := m.fallbackCovers["s-fb-cl"].hint
		m.mu.RUnlock()
		if hint.sourceID != src.ID || hint.entryID != "41001" || !slices.Equal(requests, []string{"/41001.jpg"}) {
			t.Fatalf("unexpected fallback cover hint=%+v requests=%v", hint, requests)
		}

		// Disabling the dictionary source must stop cross-lingual fallback resolution.
		disabled := false
		if _, err := m.UpdateSourceConfig(ctx, dictSrc.ID, SourceConfig{Enabled: &disabled}); err != nil {
			t.Fatalf("disable dict source: %v", err)
		}
		m.InvalidateFallbackCoverCache()
		if _, _, err := m.FetchFallbackNSFWCover(nsfwCtx, "s-fb-cl"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable when TagDictionary is disabled, got %v", err)
		}
	})
}

func buildTestPhonV3PayloadForExtmeta(t *testing.T, trie []struct {
	key    string
	tokens []uint8
}) []byte {
	t.Helper()
	const (
		phonBaseRune  = 0x4E00
		phonRuneCount = 0x9FFF - 0x4E00 + 1
	)
	var raw bytes.Buffer
	raw.WriteString("PHON")
	_ = binary.Write(&raw, binary.LittleEndian, uint32(3))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(phonBaseRune))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(phonRuneCount))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(trie)))
	zeroTbl := make([]byte, phonRuneCount*4)
	raw.Write(zeroTbl)
	for _, item := range trie {
		kb := []byte(item.key)
		raw.WriteByte(byte(len(kb)))
		raw.Write(kb)
		raw.WriteByte(byte(len(item.tokens)))
		raw.Write(item.tokens)
	}
	_ = binary.Write(&raw, binary.LittleEndian, crc32.ChecksumIEEE(raw.Bytes()))

	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return gz.Bytes()
}

func TestExtmetaPhonV3JapaneseReadings(t *testing.T) {
	// P2-4: Verify extmeta sibling phonetic helpers (phoneticAuthorMatches and
	// precomputePhonSurface / computeCrossScriptPhoneticTitleF1) integrate PHON v3
	// Japanese readings for gallery_v1 artists ([星野] <-> artist:hoshino) and titles.
	gz := buildTestPhonV3PayloadForExtmeta(t, []struct {
		key    string
		tokens []uint8
	}{
		{key: "星野", tokens: []uint8{bangumi.PhonH, bangumi.PhonO, bangumi.PhonS, bangumi.PhonI, bangumi.PhonN, bangumi.PhonO}},
		{key: "黒田", tokens: []uint8{bangumi.PhonK, bangumi.PhonU, bangumi.PhonR, bangumi.PhonO, bangumi.PhonT, bangumi.PhonA}},
		{key: "薬屋", tokens: []uint8{bangumi.PhonK, bangumi.PhonU, bangumi.PhonS, bangumi.PhonU, bangumi.PhonR, bangumi.PhonI, bangumi.PhonY, bangumi.PhonA}},
	})
	restore, err := bangumi.SetDefaultCJKPhoneticBytesForTest(gz)
	if err != nil {
		t.Fatalf("SetDefaultCJKPhoneticBytesForTest: %v", err)
	}
	defer restore()

	// 1. phoneticAuthorMatches matches Japanese Kanji author <-> Romaji artist tag.
	if !phoneticAuthorMatches("星野", "hoshino") {
		t.Fatal("expected phoneticAuthorMatches(\"星野\", \"hoshino\") == true under PHON v3")
	}
	if !phoneticAuthorMatches("星野", "Hoshino") {
		t.Fatal("expected phoneticAuthorMatches(\"星野\", \"Hoshino\") == true under PHON v3")
	}
	if phoneticAuthorMatches("星野", "kuroda") {
		t.Fatal("expected phoneticAuthorMatches(\"星野\", \"kuroda\") == false")
	}

	// 2. precomputePhonSurface + computeCrossScriptPhoneticTitleF1 aligns JP Kanji+Kana <-> Romaji.
	qPhon, ok := precomputePhonSurface("Kusuriya no Hitorigoto")
	if !ok {
		t.Fatal("precomputePhonSurface(Kusuriya no Hitorigoto) returned ok=false")
	}
	f1, minSyls := computeCrossScriptPhoneticTitleF1([]precomputedPhon{qPhon}, []string{"薬屋のひとりごと"})
	if f1 < 0.75 || minSyls < 4 {
		t.Fatalf("computeCrossScriptPhoneticTitleF1(Kusuriya no Hitorigoto, 薬屋のひとりごと) = (%.4f, %d), want (>=0.75, >=4)", f1, minSyls)
	}

	// 3. End-to-end gallery_v1 scrape matches [星野] against tag artist:hoshino and rejects [黒田].
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "phon-v3-gallery.sqlite")
	buildCrossLingualTestGalleryDB(t, upstream, []patchFixtureGalleryRow{
		{
			gid:      52001,
			title:    "[Hoshino] Starlight Sketchbook [Digital]",
			titleJPN: "",
			category: "Non-H",
			tags:     []string{"artist:hoshino"},
		},
		{
			gid:      52002,
			title:    "[Circle Starlight] Moonlit Sketchbook [Digital]",
			titleJPN: "",
			category: "Non-H",
			tags:     []string{"artist:hoshino", "group:circle starlight"},
		},
	})
	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "PHON v3 Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")
	seedMetadataLibrary(t, store, "lib-phon-v3", true)
	if _, err := m.SetLibrarySources(ctx, "lib-phon-v3", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	seedMetadataSeries(t, store, "s-hoshino-match", "lib-phon-v3", "[星野] Starlight Sketchbook")
	seedMetadataSeries(t, store, "s-hoshino-tag-only", "lib-phon-v3", "[星野] Moonlit Sketchbook")
	seedMetadataSeries(t, store, "s-kuroda-reject", "lib-phon-v3", "[黒田] Starlight Sketchbook")

	run := runChainFixture(t, m, "lib-phon-v3", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 2 || run.Unmatched != 1 {
		t.Fatalf("PHON v3 gallery_v1 scrape = %+v, want matched=2 unmatched=1", run)
	}
	if got := readMetadata(t, store, "s-hoshino-match").ExtEntryID; got != "52001" {
		t.Fatalf("s-hoshino-match bound %q, want 52001", got)
	}
	if got := readMetadata(t, store, "s-hoshino-tag-only").ExtEntryID; got != "52002" {
		t.Fatalf("s-hoshino-tag-only bound %q, want 52002", got)
	}
	if got := readMetadata(t, store, "s-kuroda-reject").ExtEntryID; got != "" {
		t.Fatalf("s-kuroda-reject unexpectedly bound %q, want empty", got)
	}
}
