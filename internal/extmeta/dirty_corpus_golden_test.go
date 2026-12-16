package extmeta

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type dirtyGoldenCorpus struct {
	SchemaVersion   string               `json:"schemaVersion"`
	Description     string               `json:"description"`
	GalleryFixtures []dirtyGalleryRow    `json:"galleryFixtures"`
	BangumiFixtures []dirtyBangumiRecord `json:"bangumiFixtures"`
	Cases           []dirtyGoldenCase    `json:"cases"`
}

type dirtyGalleryRow struct {
	GID      int64    `json:"gid"`
	Token    string   `json:"token"`
	Title    string   `json:"title"`
	TitleJPN string   `json:"titleJpn"`
	Category string   `json:"category"`
	Thumb    string   `json:"thumb"`
	Rating   float64  `json:"rating"`
	Expunged int      `json:"expunged"`
	Removed  int      `json:"removed"`
	Replaced int      `json:"replaced"`
	RootGID  int64    `json:"rootGid"`
	Tags     []string `json:"tags"`
}

type dirtyBangumiRecord struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	NameCN    string  `json:"nameCn"`
	Platform  int     `json:"platform"`
	Series    bool    `json:"series"`
	Score     float64 `json:"score"`
	Rank      int     `json:"rank"`
	Author    string  `json:"author"`
	Publisher string  `json:"publisher"`
	Volumes   int     `json:"volumes"`
}

type dirtyMicroSim struct {
	TitleSpan  string `json:"titleSpan"`
	AltSpan    string `json:"altSpan"`
	AuthorSpan string `json:"authorSpan"`
}

type dirtyGoldenCase struct {
	ID                       string         `json:"id"`
	Category                 string         `json:"category"`
	Description              string         `json:"description"`
	Pipeline                 string         `json:"pipeline"`
	FolderName               string         `json:"folderName"`
	RelativePath             string         `json:"relativePath"`
	MicroSimulation          *dirtyMicroSim `json:"microSimulation,omitempty"`
	ExpectedGid              string         `json:"expectedGid"`
	ExpectedUnmatched        bool           `json:"expectedUnmatched"`
	ExpectedBangumiSubjectID int64          `json:"expectedBangumiSubjectId"`
	ExpectedManualTopGid     string         `json:"expectedManualTopGid"`
	ExpectedReason           string         `json:"expectedReason"`
}

func loadDirtyGoldenCorpus(t *testing.T) dirtyGoldenCorpus {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "dirty_folder_golden.json"))
	if err != nil {
		t.Fatalf("read dirty_folder_golden.json: %v", err)
	}
	var corpus dirtyGoldenCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatalf("unmarshal dirty_folder_golden.json: %v", err)
	}
	return corpus
}

func buildDirtyCorpusGalleryDB(t *testing.T, path string, rows []dirtyGalleryRow) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open gallery sqlite: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close gallery sqlite: %v", err)
		}
	}()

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
`)

	tagIDs := make(map[string]int64)
	var nextTagID int64 = 1
	for _, r := range rows {
		cat := strings.TrimSpace(r.Category)
		if cat == "" {
			cat = "Non-H"
		}
		if !strings.EqualFold(cat, "Non-H") {
			t.Fatalf("all-ages compliance violation: fixture gid=%d has category=%q, want Non-H", r.GID, cat)
		}
		if _, err := db.Exec(`
INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			r.GID, r.Token, r.Title, r.TitleJPN, cat, r.Thumb, r.Rating,
			r.Expunged, r.Removed, r.Replaced, r.RootGID,
		); err != nil {
			t.Fatalf("insert gallery gid=%d: %v", r.GID, err)
		}
		for _, tagName := range r.Tags {
			tid, ok := tagIDs[tagName]
			if !ok {
				tid = nextTagID
				nextTagID++
				tagIDs[tagName] = tid
				if _, err := db.Exec(`INSERT INTO tag(id,name) VALUES(?,?)`, tid, tagName); err != nil {
					t.Fatalf("insert tag %q: %v", tagName, err)
				}
			}
			if _, err := db.Exec(`INSERT OR IGNORE INTO gid_tid(gid,tid) VALUES(?,?)`, r.GID, tid); err != nil {
				t.Fatalf("insert gid_tid (%d,%d): %v", r.GID, tid, err)
			}
		}
	}
}

func importDirtyCorpusBangumiArchive(t *testing.T, store *database.Store, bgm *bangumi.Service, root string, subjects []dirtyBangumiRecord) {
	t.Helper()
	var lines strings.Builder
	for _, s := range subjects {
		infobox := fmt.Sprintf("{{Infobox animanga/Manga\n|中文名=%s\n|作者=%s\n|出版社=%s\n|册数=%d\n|结束=2024-12-01\n}}",
			s.NameCN, s.Author, s.Publisher, s.Volumes)
		rec := map[string]any{
			"id":       s.ID,
			"type":     1,
			"platform": s.Platform,
			"name":     s.Name,
			"name_cn":  s.NameCN,
			"series":   s.Series,
			"summary":  "虚构全年龄测试作品简介",
			"score":    s.Score,
			"rank":     s.Rank,
			"nsfw":     false,
			"infobox":  infobox,
			"tags":     []map[string]any{{"name": "全年龄", "count": 10}, {"name": "日常", "count": 8}},
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal bangumi subject %d: %v", s.ID, err)
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}

	var raw bytes.Buffer
	zw := zip.NewWriter(&raw)
	for _, entry := range []struct{ name, body string }{
		{"subject.jsonlines", lines.String()},
		{"subject-relations.jsonlines", ""},
	} {
		w, err := zw.Create(entry.name)
		if err != nil {
			t.Fatalf("zip create %s: %v", entry.name, err)
		}
		if _, err := w.Write([]byte(entry.body)); err != nil {
			t.Fatalf("zip write %s: %v", entry.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	zipPath := filepath.Join(root, "dirty-corpus-bangumi.zip")
	if err := os.WriteFile(zipPath, raw.Bytes(), 0o600); err != nil {
		t.Fatalf("write bangumi zip: %v", err)
	}
	if err := bgm.ImportArchiveZip(t.Context(), zipPath, "dirty-corpus-bangumi.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("ImportArchiveZip: %v", err)
	}
	waitBangumiArchiveBooksSynced(t, store)
}

func TestDirtyCorpusGolden(t *testing.T) {
	corpus := loadDirtyGoldenCorpus(t)

	// 1. Validate corpus volume, schema completeness, and 8-category coverage.
	if len(corpus.Cases) < 100 {
		t.Fatalf("dirty corpus case count = %d, want >= 100", len(corpus.Cases))
	}
	requiredCategories := []string{
		"subtitle_short_prefix_interference",
		"multilang_comma_noise_tags",
		"unpaired_vs_paired_brackets",
		"dual_circle_artist_phonetic",
		"doujin_ood_reject_bangumi",
		"magazine_issue_alignment_and_isolation",
		"inactive_expunged_removed_isolation",
		"nested_ntfs_collision_bilingual",
	}
	catCounts := make(map[string]int, len(requiredCategories))
	seenIDs := make(map[string]bool, len(corpus.Cases))
	for _, tc := range corpus.Cases {
		if tc.ID == "" || seenIDs[tc.ID] {
			t.Fatalf("invalid or duplicate case id: %q", tc.ID)
		}
		seenIDs[tc.ID] = true
		if tc.FolderName == "" || tc.ExpectedReason == "" {
			t.Fatalf("case %s missing folderName or expectedReason", tc.ID)
		}
		catCounts[tc.Category]++
	}
	for _, cat := range requiredCategories {
		if catCounts[cat] < 10 {
			t.Fatalf("category %q has %d cases, want >= 10", cat, catCounts[cat])
		}
	}

	// Verify embedded MASM v2 + MASM-CE v2 cross-encoder is active in this test run.
	defaultEng := bangumi.DefaultMicroEngine()
	if defaultEng == nil {
		t.Fatal("bangumi.DefaultMicroEngine() = nil, want embedded MASM v2 engine")
	}
	if !defaultEng.HasCrossEncoder() {
		t.Fatal("bangumi.DefaultMicroEngine().HasCrossEncoder() = false, want MASM-CE v2 active")
	}

	// 2. Stand up real Manager + real gallery_v1 Sidecar + real Bangumi offline archive.
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	bgm, err := bangumi.NewService(store, filepath.Join(root, "bangumi"), nil)
	if err != nil {
		t.Fatalf("bangumi.NewService: %v", err)
	}
	t.Cleanup(func() {
		m.Close()
		bgm.Close()
	})
	m.bangumi = bgm
	importDirtyCorpusBangumiArchive(t, store, bgm, root, corpus.BangumiFixtures)

	galleryPath := filepath.Join(root, "dirty-corpus-gallery.sqlite")
	buildDirtyCorpusGalleryDB(t, galleryPath, corpus.GalleryFixtures)
	gallerySrc := addManagerSource(t, m, database.MetadataSource{
		Kind:           KindOfflineSQLite,
		Name:           "Dirty Corpus Gallery V1",
		LocalPath:      galleryPath,
		SchemaType:     SchemaGalleryV1,
		TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, gallerySrc, false, "success")

	// Partition cases into:
	//  - standard gallery_v1 cases (real embedded DefaultMicroEngine)
	//  - Bangumi + gallery_v1 chain / OOD guard cases (real embedded MASM-CE v2 + Bangumi offline archive)
	//  - synthetic microSimulation cases (deterministic orphan half-bracket micro spans through full Manager pipeline)
	var galleryCases, chainCases, microCases []dirtyGoldenCase
	for _, tc := range corpus.Cases {
		switch {
		case tc.MicroSimulation != nil:
			microCases = append(microCases, tc)
		case tc.Pipeline == "bangumi_ood_guard" || tc.Pipeline == "chain_bangumi_gallery":
			chainCases = append(chainCases, tc)
		case tc.Pipeline == "gallery_v1":
			galleryCases = append(galleryCases, tc)
		default:
			t.Fatalf("case %s has unsupported pipeline %q", tc.ID, tc.Pipeline)
		}
	}

	seedCaseSeries := func(libID string, tc dirtyGoldenCase) string {
		sid := "s-" + tc.ID
		seedMetadataSeries(t, store, sid, libID, tc.FolderName)
		if tc.RelativePath != "" {
			execManagerFixture(t, store.DB(), `UPDATE series SET relative_path=? WHERE id=?`, tc.RelativePath, sid)
		}
		return sid
	}

	// 3. End-to-end batch run for standard gallery_v1 cases (real Head A -> sidecar -> selectGalleryMatch).
	t.Run("gallery_v1_end_to_end", func(t *testing.T) {
		seedMetadataLibrary(t, store, "lib-gallery", true)
		if _, err := m.SetLibrarySources(ctx, "lib-gallery", []string{gallerySrc.ID}); err != nil {
			t.Fatal(err)
		}
		wantMatched, wantUnmatched := 0, 0
		for _, tc := range galleryCases {
			seedCaseSeries("lib-gallery", tc)
			if tc.ExpectedUnmatched {
				wantUnmatched++
			} else {
				wantMatched++
			}
		}

		run := runChainFixture(t, m, "lib-gallery", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Failed != 0 || run.TotalSeries != len(galleryCases) {
			t.Fatalf("gallery_v1 scrape run unexpected: %+v (want total=%d)", run, len(galleryCases))
		}

		for _, tc := range galleryCases {
			sid := "s-" + tc.ID
			meta := readMetadata(t, store, sid)
			if tc.ExpectedUnmatched {
				if meta.ExtEntryID != "" {
					t.Errorf("[%s/%s] (%s) folder=%q: falsely bound gid=%q, want unmatched (reason=%s)",
						tc.Category, tc.ID, tc.Description, tc.FolderName, meta.ExtEntryID, tc.ExpectedReason)
				}
			} else if meta.ExtEntryID != tc.ExpectedGid {
				parsed := bangumi.ParseSeriesHybrid(tc.FolderName, tc.RelativePath)
				plan := buildSidecarSearchPlan(append([]string{tc.FolderName}, parsed.Candidates...), parsed.Authors, true, []string{tc.FolderName})
				m.mu.RLock()
				sc := m.sidecars[gallerySrc.ID]
				m.mu.RUnlock()
				dbgHits, _ := sc.searchWithPlanForAutoMatch(ctx, append([]string{tc.FolderName}, parsed.Candidates...), parsed.Authors, []string{tc.FolderName}, 5, false)
				t.Errorf("[%s/%s] (%s) folder=%q: bound gid=%q, want %q (reason=%s) | parsed=%+v plan.primary=%v plan.authors=%v hits=%+v",
					tc.Category, tc.ID, tc.Description, tc.FolderName, meta.ExtEntryID, tc.ExpectedGid, tc.ExpectedReason,
					parsed, plan.primaryCoreKeys, plan.authorRaw, dbgHits)
			}

			if tc.ExpectedManualTopGid != "" {
				res, err := m.SearchCandidates(ctx, sid, gallerySrc.ID, "")
				if err != nil {
					t.Errorf("[%s/%s] SearchCandidates error: %v", tc.Category, tc.ID, err)
					continue
				}
				cands, _ := res.Candidates.([]*Entry)
				if len(cands) == 0 || cands[0].EntryID != tc.ExpectedManualTopGid {
					gotIDs := make([]string, 0, len(cands))
					for _, c := range cands {
						gotIDs = append(gotIDs, c.EntryID)
					}
					t.Errorf("[%s/%s] manual SearchCandidates top=%v, want top1=%q (reason=%s)",
						tc.Category, tc.ID, gotIDs, tc.ExpectedManualTopGid, tc.ExpectedReason)
				}
			}
		}
		if run.Matched != wantMatched || run.Unmatched != wantUnmatched {
			t.Errorf("gallery_v1 aggregate counts: matched=%d unmatched=%d, want matched=%d unmatched=%d",
				run.Matched, run.Unmatched, wantMatched, wantUnmatched)
		}
	})

	// 4. End-to-end Bangumi OOD guard + cross-chain [Bangumi, gallery_v1] with real MASM-CE v2.
	t.Run("bangumi_ood_and_cross_chain_masm_ce_v2", func(t *testing.T) {
		seedMetadataLibrary(t, store, "lib-chain", true)
		if _, err := m.SetLibrarySources(ctx, "lib-chain", []string{TargetSourceBangumi, gallerySrc.ID}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range chainCases {
			seedCaseSeries("lib-chain", tc)
		}

		// 4a. Direct real OfflineMatchDetailed (Head A + Archive FTS/Exact + Head B + Slow MASM-CE v2).
		for _, tc := range chainCases {
			sid := "s-" + tc.ID
			series, err := store.SeriesByIDAny(ctx, sid, false)
			if err != nil {
				t.Fatalf("[%s] SeriesByIDAny: %v", tc.ID, err)
			}
			outcome, err := bgm.OfflineMatchDetailed(ctx, series)
			if err != nil {
				t.Fatalf("[%s] OfflineMatchDetailed: %v", tc.ID, err)
			}
			if tc.ExpectedBangumiSubjectID == 0 {
				if !bangumi.HasExplicitDoujinOODMarker(tc.FolderName) {
					t.Errorf("[%s] expected HasExplicitDoujinOODMarker(%q)=true", tc.ID, tc.FolderName)
				}
				if outcome.Decision == bangumi.MatchDecisionMatched {
					t.Errorf("[%s/%s] Bangumi OOD guard FAILED: folder=%q falsely matched commercial subject %d (conf=%.3f, reason=%s)",
						tc.Category, tc.ID, tc.FolderName, outcome.Metadata.SubjectID, outcome.BestConfidence, tc.ExpectedReason)
				}
			} else {
				if outcome.Decision != bangumi.MatchDecisionMatched || outcome.Metadata.SubjectID != tc.ExpectedBangumiSubjectID {
					t.Errorf("[%s/%s] Bangumi control FAILED: folder=%q got decision=%s subject=%d (conf=%.3f), want matched subject=%d",
						tc.Category, tc.ID, tc.FolderName, outcome.Decision, outcome.Metadata.SubjectID, outcome.BestConfidence, tc.ExpectedBangumiSubjectID)
				}
			}
		}

		// 4b. Full Manager chain scrape [Bangumi, gallery_v1] verifying Bangumi OOD veto + gallery_v1 fallback.
		run := runChainFixture(t, m, "lib-chain", bangumi.ScrapeModeForce, nil)
		if run.Status != "success" || run.Failed != 0 || run.TotalSeries != len(chainCases) {
			t.Fatalf("chain scrape run unexpected: %+v", run)
		}
		for _, tc := range chainCases {
			sid := "s-" + tc.ID
			meta := readMetadata(t, store, sid)
			var gotBgm int64
			if meta.BgmSubjectID != nil {
				gotBgm = *meta.BgmSubjectID
			}
			if gotBgm != tc.ExpectedBangumiSubjectID {
				t.Errorf("[%s/%s] persisted BgmSubjectID=%d, want %d (folder=%q, reason=%s)",
					tc.Category, tc.ID, gotBgm, tc.ExpectedBangumiSubjectID, tc.FolderName, tc.ExpectedReason)
			}
			if tc.ExpectedGid != "" {
				if meta.ExtEntryID != tc.ExpectedGid {
					t.Errorf("[%s/%s] downstream gallery_v1 ExtEntryID=%q, want %q (folder=%q)",
						tc.Category, tc.ID, meta.ExtEntryID, tc.ExpectedGid, tc.FolderName)
				}
			} else if tc.ExpectedUnmatched {
				if meta.ExtEntryID != "" || gotBgm != 0 {
					t.Errorf("[%s/%s] expected fully unmatched, got bgm=%d ext=%q (folder=%q)",
						tc.Category, tc.ID, gotBgm, meta.ExtEntryID, tc.FolderName)
				}
			}
		}
	})

	// 5. End-to-end microSimulation cases: synthetic Head A emitting orphan edge half-brackets
	//    fed through real enrichGalleryPartsWithMicro -> buildSidecarSearchPlan -> Manager scrape.
	t.Run("micro_orphan_half_brackets_end_to_end", func(t *testing.T) {
		for _, tc := range microCases {
			t.Run(tc.ID, func(t *testing.T) {
				runeTags := make(map[rune]int)
				for _, r := range tc.MicroSimulation.TitleSpan {
					runeTags[r] = bangumi.MicroTagBTitle
				}
				for _, r := range tc.MicroSimulation.AltSpan {
					if _, exists := runeTags[r]; !exists {
						runeTags[r] = bangumi.MicroTagBAlt
					}
				}
				for _, r := range tc.MicroSimulation.AuthorSpan {
					if _, exists := runeTags[r]; !exists {
						runeTags[r] = bangumi.MicroTagBAuthor
					}
				}
				eng := buildExtMetaTestMicroEngine(t, runeTags)
				restore := bangumi.SetDefaultMicroEngineForTest(eng)
				defer restore()

				// Verify Head A -> enrichGalleryPartsWithMicro keeps paired brackets intact and drops orphan noise.
				mp, ok := enrichGalleryPartsWithMicro(tc.FolderName)
				if tc.MicroSimulation.TitleSpan != "" && !ok {
					t.Fatalf("[%s] enrichGalleryPartsWithMicro(%q) returned ok=false", tc.ID, tc.FolderName)
				}
				if tc.MicroSimulation.AltSpan != "" && len(mp.altTitles) != 0 {
					t.Fatalf("[%s] orphan noise altSpan=%q leaked into mp.altTitles=%v", tc.ID, tc.MicroSimulation.AltSpan, mp.altTitles)
				}
				wantCleanedTitle := stripUnpairedEdgeBrackets(tc.MicroSimulation.TitleSpan)
				if wantCleanedTitle != "" && !slices.Contains(mp.titles, wantCleanedTitle) {
					t.Fatalf("[%s] cleaned micro title %q missing from mp.titles=%v", tc.ID, wantCleanedTitle, mp.titles)
				}

				libID := "lib-micro-" + tc.ID
				seedMetadataLibrary(t, store, libID, true)
				if _, err := m.SetLibrarySources(ctx, libID, []string{gallerySrc.ID}); err != nil {
					t.Fatal(err)
				}
				sid := seedCaseSeries(libID, tc)
				run := runChainFixture(t, m, libID, bangumi.ScrapeModeForce, nil)
				if run.Status != "success" || run.Failed != 0 {
					t.Fatalf("[%s] micro scrape run failed: %+v", tc.ID, run)
				}
				meta := readMetadata(t, store, sid)
				if tc.ExpectedUnmatched {
					if meta.ExtEntryID != "" {
						t.Errorf("[%s/%s] folder=%q: falsely bound gid=%q, want unmatched (reason=%s)",
							tc.Category, tc.ID, tc.FolderName, meta.ExtEntryID, tc.ExpectedReason)
					}
				} else if meta.ExtEntryID != tc.ExpectedGid {
					t.Errorf("[%s/%s] folder=%q: bound gid=%q, want %q (reason=%s)",
						tc.Category, tc.ID, tc.FolderName, meta.ExtEntryID, tc.ExpectedGid, tc.ExpectedReason)
				}
			})
		}
	})

	t.Logf("dirty corpus golden verified: total=%d categories=%v", len(corpus.Cases), catCounts)
}
